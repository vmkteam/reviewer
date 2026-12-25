package agentkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/vmkteam/agentkit/internal/proc"
	"github.com/vmkteam/agentkit/opencode"
)

func runOpencode(ctx context.Context, s Spec) (*Result, error) {
	base, runEnv := opencodeConfig(s)
	e := opencode.Exec{
		Model:        s.Model,
		Effort:       s.Effort,
		Session:      s.Session,
		Continue:     s.Continue,
		Access:       opencode.Access(s.Access),
		Instructions: s.Instructions,
		Isolated:     s.Isolated,
		MCP:          mcpServers[opencode.MCPServer](s.MCP),
		Telemetry:    s.Telemetry,
		Config:       base,
		Options:      s.Opencode,
	}
	args, err := e.Args()
	if err != nil {
		return nil, fmt.Errorf("agentkit: spec: %w", err)
	}
	// The run's own over Spec.Env, unlike the other harnesses: a switch of the
	// project's config turned back on there would run its plugins in a ReadOnly
	// run.
	env := slices.Concat(runEnv, e.Env())
	c := Cmd{Bin: opencode.Bin, Args: args, Env: env, Dir: s.Dir, Stdin: e.Prompt(s.Prompt)}
	if s.Session != "" {
		if err = opencodeSession(ctx, s, c); err != nil {
			return nothingSpent(Opencode), err
		}
	}

	st := &opencode.Stream{Dir: s.absDir()}
	start := time.Now()
	if s.OnEvent != nil {
		st.OnEvent = func(e opencode.Event) {
			if e.Kind == opencode.EventStep {
				// The stream has added the step to its sums before it tells.
				usage := UsageFromOpencode(st.Tokens)
				s.OnEvent(Event{Kind: Spend, Usage: usage, Cost: opencodeCost(st.Cost, usage, s.Model, start)})

				return
			}
			s.OnEvent(newOpencodeEvent(e))
		}
	}
	took, err := s.exec(ctx, c, st.Line)

	r := &Result{
		Harness: Opencode,
		Session: st.Session,
		Model:   s.Model,
		Text:    st.Text(),
		Texts:   st.Texts(),
		Turns:   st.Steps,
		Usage:   UsageFromOpencode(st.Tokens),
		Stop:    st.Finish,
	}
	// The events do not name the model; the session does. A run that failed
	// before its first step has spent nothing to price.
	if r.Model == "" && st.Session != "" && (st.Error == nil || st.Steps > 0) && ctx.Err() == nil {
		r.Model = opencodeModel(ctx, s.executor(), c, st.Session)
	}
	r.Duration = took
	r.Cost = opencodeCost(st.Cost, r.Usage, r.Model, start)
	r.Models = oneModel(r)

	var f *Failure
	if st.Error != nil {
		f = FailureFromOpencode(*st.Error)
	}
	classify := func(text string) *Failure { return NewFailure(Opencode, "", 0, text) }

	return r, runError(err, f, st.Completed(), classify)
}

// opencodeConfig is the base of the run's config and Spec.Env without it:
// the opencode.ConfigEnv of Spec.Env, else of the environment of a Host. The
// run sets that variable itself, and a provider described in it would be
// lost. Of another Executor — Docker, a wrapper of Host — the environment is
// not this process's to read: the caller puts the variable in Spec.Env.
func opencodeConfig(s Spec) (string, []string) {
	prefix := opencode.ConfigEnv + "="
	base := lookupEnv(s.executor(), s.Env, opencode.ConfigEnv)

	return base, slices.DeleteFunc(slices.Clone(s.Env), func(kv string) bool { return strings.HasPrefix(kv, prefix) })
}

// opencodeSession checks with its export that the session to continue is
// there: a run with --session makes an empty one under an id it does not
// know, and the earlier conversation is lost without a word. Under ReadOnly
// the session may have no rules of its own: they win over the run's. A check
// that fails otherwise keeps the run from starting too.
func opencodeSession(ctx context.Context, s Spec, run Cmd) error {
	var export proc.Output
	out := io.Discard // a long session is not kept for nothing
	if s.Access == ReadOnly {
		out = &export
	}
	c := Cmd{Bin: opencode.Bin, Args: opencode.ExportArgs(s.Session), Env: run.Env, Dir: run.Dir}
	err := lookup(ctx, s.executor(), c, out, lookupTimeout)
	var ee *ExitError
	if errors.As(err, &ee) && opencode.NoSession(ee.Stderr) {
		return fmt.Errorf("%w: opencode: %s: %w", ErrNoSession, s.Session, err)
	}
	var rules []opencode.Rule
	if err == nil && s.Access == ReadOnly {
		rules, err = opencode.ExportRules(export.Bytes())
	}
	if err == nil && len(rules) > 0 {
		err = opencode.ErrSessionRules
	}
	if err != nil {
		return fmt.Errorf("agentkit: opencode: checking the session %s: %w", s.Session, err)
	}

	return nil
}

// opencodeModel is the model of the session from its export, a second
// command through the same Executor, with the environment and the directory
// of the run: the same data and project. Empty when the export fails — the
// model is then unknown, which the run is not worse for.
func opencodeModel(ctx context.Context, ex Executor, run Cmd, session string) string {
	var out proc.Output
	c := Cmd{Bin: opencode.Bin, Args: opencode.ExportArgs(session), Env: run.Env, Dir: run.Dir}
	if lookup(ctx, ex, c, &out, lookupTimeout) != nil {
		return ""
	}
	model, _ := opencode.ExportModel(out.Bytes()) // not JSON: no model

	return model
}

// opencodeCost is the cost opencode reported for the usage. A zero for tokens
// spent is no price on a model the table prices — opencode could not price
// it — and the table prices it; on a model the table does not know, the zero
// stays: a free model costs that. Without a model at all the zero says
// nothing. DeepSeek's own models are priced by the table at the hour of the
// run whatever opencode says: it takes their prices from models.dev, which
// has the off-peak ones, so its figure is half the bill at peak hours; it
// stays in Raw.
func opencodeCost(reported float64, usage Usage, model string, at time.Time) Cost {
	if usage.Total() > 0 && isDeepSeek(model) {
		if p, ok := PriceAt(model, at); ok {
			return Cost{USD: p.Cost(usage), Source: Estimated, Raw: reported}
		}
	}
	switch {
	case reported > 0 || usage.Total() == 0:
		return Cost{USD: reported, Source: Reported, Raw: reported}
	case model == "":
		return Cost{Source: Unknown}
	}
	if p, ok := PriceAt(model, at); ok && p != (Price{}) {
		return Cost{USD: p.Cost(usage), Source: Estimated}
	}

	return Cost{Source: Reported}
}

func newOpencodeEvent(e opencode.Event) Event {
	return Event{
		Kind: EventKind(e.Kind), Session: e.Session, Text: e.Text, Tool: e.Tool, Detail: e.Detail, Message: e.Message,
		ToolID: e.ToolID, Input: e.Input, Output: e.Output, Failed: e.Failed,
	}
}

// UsageFromOpencode is the usage of opencode in the shared meaning: its
// output does not count the reasoning, which Output does.
func UsageFromOpencode(t opencode.Tokens) Usage {
	return Usage{
		Input:       t.Input,
		CachedInput: t.Cache.Read,
		CacheWrite:  t.Cache.Write,
		Output:      t.Output + t.Reasoning,
		Reasoning:   t.Reasoning,
	}
}

// FailureFromOpencode classifies the error event of opencode. A provider
// that said when to come back makes a quota a used-up plan, not an empty
// balance, and dates it.
func FailureFromOpencode(e opencode.Error) *Failure {
	return failureFromOpencode(e, time.Now())
}

func failureFromOpencode(e opencode.Error, now time.Time) *Failure {
	f := newFailure(Opencode, e.Type, e.Status, e.Message, now)
	if e.RetryAfterMS > 0 {
		if f.Reason == Billing && e.Type == "provider.quota" {
			f.Reason = Quota
		}
		if f.Reason == Quota || f.Reason == RateLimit {
			f.ResetAt = now.Add(time.Duration(e.RetryAfterMS) * time.Millisecond)
		}
	}

	return f
}
