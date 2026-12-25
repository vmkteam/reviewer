package agentkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/proc"
)

func runCodex(ctx context.Context, s Spec) (*Result, error) {
	e := codex.Exec{
		Model:        s.Model,
		Effort:       s.Effort,
		Session:      s.Session,
		Continue:     s.Continue,
		Access:       codex.Access(s.Access),
		Instructions: s.Instructions,
		Isolated:     s.Isolated,
		MCP:          mcpServers[codex.MCPServer](s.MCP),
		Telemetry:    s.Telemetry,
		Options:      s.Codex,
	}
	args, err := e.Args()
	if err != nil {
		return nil, fmt.Errorf("agentkit: spec: %w", err)
	}
	c := Cmd{Bin: codex.Bin, Args: args, Env: s.Env, Dir: s.Dir, Stdin: s.Prompt}

	st := &codex.Stream{Dir: s.absDir()}
	start := time.Now()
	// A run without a model runs on the default of Codex, which the stream
	// does not name; it is read from the rollout after the process ends, and
	// the spending of the turn waits for it: a second command while the first
	// still runs could wait on an Executor that runs one at a time.
	var pending *codex.TokenUsage
	if s.OnEvent != nil {
		st.OnEvent = func(e codex.Event) {
			if e.Kind == codex.EventUsage && e.Usage != nil {
				model := cmp.Or(st.Model, s.Model)
				if model == "" {
					u := *e.Usage
					pending = &u

					return
				}
				usage, cost := codexSpend(*e.Usage, st, s, model, start)
				s.OnEvent(Event{Kind: Spend, Usage: usage, Cost: cost})

				return
			}
			s.OnEvent(newCodexEvent(e))
		}
	}
	took, err := s.exec(ctx, c, st.Line)

	m := cmp.Or(st.Model, s.Model)
	if m == "" && st.Usage != nil && st.Session != "" && ctx.Err() == nil {
		m = codexModel(ctx, s.executor(), c, st.Session) // nothing spent, nothing to price: no second command
	}
	if pending != nil {
		usage, cost := codexSpend(*pending, st, s, m, start)
		s.OnEvent(Event{Kind: Spend, Usage: usage, Cost: cost})
	}
	r := codexResult(st, s, m, start)
	r.Duration = took
	var f *Failure
	if e := st.Failure(); e != nil {
		f = FailureFromCodex(*e)
	}
	classify := func(text string) *Failure { return NewFailure(Codex, "", 0, text) }

	err = runError(err, f, st.Completed(), classify)
	var ee *ExitError
	if s.Session != "" && errors.As(err, &ee) && codex.NoSession(ee.Stderr) {
		err = fmt.Errorf("%w: %w", ErrNoSession, err)
	}

	return r, err
}

func newCodexEvent(e codex.Event) Event {
	return Event{
		Kind: EventKind(e.Kind), Session: e.Session, Text: e.Text, Tool: e.Tool, Detail: e.Detail, Message: e.Message,
		ToolID: e.ToolID, Input: e.Input, Output: e.Output, Failed: e.Failed,
	}
}

// UsageFromCodex is the usage of Codex in the shared meaning: its input
// tokens include the cache, read and written, which Input does not.
func UsageFromCodex(u codex.TokenUsage) Usage {
	return Usage{
		Input:       max(u.InputTokens-u.CachedInputTokens-u.CacheWriteInputTokens, 0),
		CachedInput: u.CachedInputTokens,
		CacheWrite:  u.CacheWriteInputTokens,
		Output:      u.OutputTokens,
		Reasoning:   u.ReasoningOutputTokens,
	}
}

// FailureFromCodex classifies a failed turn of Codex: the kind its message
// carries, its status, its text.
func FailureFromCodex(e codex.TurnError) *Failure {
	return NewFailure(Codex, e.Kind, e.Status, e.Message)
}

// codexResult is the Result of a run on model as far as the stream went.
// Codex counts tokens for the whole thread and prices nothing: a continued
// run takes off what the thread had spent, and the cost is an estimate.
func codexResult(st *codex.Stream, s Spec, model string, start time.Time) *Result {
	r := &Result{
		Harness: Codex,
		Session: st.Session,
		Model:   model,
		Text:    st.Text(),
		Texts:   st.Texts(),
		Turns:   st.Turns,
		Stop:    st.Stop(),
	}
	var u codex.TokenUsage
	if st.Usage != nil {
		u = *st.Usage
	}
	r.Usage, r.Cost = codexSpend(u, st, s, model, start)
	r.Models = oneModel(r)

	return r
}

// codexSpend is what the run spent by the thread's total: less what a
// continued thread had spent before, priced by the table at the start. Codex
// reports only the totals of a turn, so a turn of long requests is priced as
// short ones: a lower bound.
func codexSpend(total codex.TokenUsage, st *codex.Stream, s Spec, model string, start time.Time) (Usage, Cost) {
	usage := UsageFromCodex(total)
	if s.continues() && continued(s.Session, st.Session) {
		usage = usage.since(s.Spent.Usage)
	}
	if p, ok := PriceAt(model, start); ok {
		return usage, Cost{USD: p.Cost(usage), Source: Estimated}
	}

	return usage, Cost{Source: Unknown}
}

// codexModel is the model of the thread from its rollout, a second command
// through the same Executor, with the environment and the directory of the
// run: the same CODEX_HOME. Empty when it fails — the model is then unknown,
// which the run is not worse for.
func codexModel(ctx context.Context, ex Executor, run Cmd, thread string) string {
	args, err := codex.RolloutArgs(thread)
	if err != nil {
		return ""
	}
	var out proc.Output
	if lookup(ctx, ex, Cmd{Bin: codex.Shell, Args: args, Env: run.Env, Dir: run.Dir}, &out, lookupTimeout) != nil {
		return ""
	}
	model, _ := codex.RolloutModel(out.Bytes()) // no turn context: no model

	return model
}

// continued reports whether the run went on with the thread asked for, so
// that what was spent before is in its count. A thread asked by its id and
// answered by another is a new one: its count is all this run's. A thread
// asked by name is answered by its id. A count under what was spent is a
// thread started over too — the caller checks that.
func continued(asked, got string) bool {
	return got == "" || got == asked || !codex.IsThread(asked)
}
