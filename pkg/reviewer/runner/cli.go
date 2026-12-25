package runner

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"reviewsrv/pkg/reviewer"

	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/opencode"
)

// Compile-time assertion that CLIRunner satisfies ReviewRunner.
var _ ReviewRunner = (*CLIRunner)(nil)

// CLIRunner runs a review through the CLI of a coding agent — Claude Code,
// Codex or opencode — with agentkit: one turn of the harness to its end. The
// flags, the stream, the cost and the failures of each harness are agentkit's;
// what is the reviewer's stays here: the credentials, the CI environment, the
// session log for the debug bundle, the run reasons.
type CLIRunner struct {
	Harness agentkit.Harness
	Model   string
	Effort  string // the harness's reasoning level; empty is the model's default
	Dir     string
	// Access is what the agent may do; empty is Write. Full runs Codex
	// without its sandbox, inside containers where bubblewrap cannot start.
	Access agentkit.Access
	// SessionID resumes a session on the next Run, reusing the prompt cache;
	// ContinueSession continues the latest session of Dir when there is no id.
	SessionID       string
	ContinueSession bool
	// NoAutoApprove makes opencode reject what its permission config asks
	// about instead of approving it (--auto).
	NoAutoApprove bool
	// Token is the runner-profile API key, injected as the harness's key
	// variable (see credEnv). opencode reads its own stored credentials.
	Token string
	// TrackerToken is injected as REVIEW_TRACKER_TOKEN (see credEnv): the
	// prompt's tracker section references it instead of the real secret. The
	// default Codex sandbox blocks the network, so there it matters with Full
	// access only.
	TrackerToken string
	Log          *slog.Logger

	// session and spent are the session of the last run and what its runs
	// spent: resuming it takes that off where the harness counts a session
	// whole, so a Step 2 retry is billed for itself.
	session string
	spent   agentkit.Spent
	// install is the harness as Check found it, once per runner.
	install *agentkit.Install
	// logged is set once the session log was written: a later run of the
	// runner — the Step 2 retry — appends to it.
	logged bool
}

// sessionLogs are the files a CLI runner keeps the stream of its harness in.
var sessionLogs = map[agentkit.Harness]string{
	agentkit.Claude:   reviewer.ClaudeSessionLog,
	agentkit.Codex:    reviewer.CodexSessionLog,
	agentkit.Opencode: reviewer.OpencodeSessionLog,
}

// Name implements ReviewRunner.
func (r *CLIRunner) Name() string { return string(r.Harness) }

// SetSession implements ReviewRunner: the explicit id wins over ContinueSession.
func (r *CLIRunner) SetSession(sessionID string) {
	r.SessionID = sessionID
	r.ContinueSession = false
}

// Run implements ReviewRunner.
func (r *CLIRunner) Run(ctx context.Context, prompt string) (*Result, error) {
	env := reviewer.ChildEnv()
	if env == nil { // a nil Host.Env is this process's whole env, secrets included
		env = []string{}
	}
	host := agentkit.Host{Env: env}
	if err := r.preflight(ctx, host); err != nil {
		return nil, err
	}

	// The stream is held in memory and written after the run: a log growing
	// in the checkout would show up in the agent's own searches.
	var out bytes.Buffer
	spec := agentkit.Spec{
		Harness:  r.Harness,
		Dir:      r.Dir,
		Prompt:   prompt,
		Model:    r.Model,
		Effort:   r.Effort,
		Access:   r.Access,
		Session:  r.SessionID,
		Continue: r.ContinueSession && r.SessionID == "",
		// The working dir is the reviewed MR checkout: its settings, hooks,
		// MCP servers, memory and plugins are attacker-controlled and would
		// run with the job's secrets. Codex reads no project config in an
		// untrusted dir; it keeps the operator's config.toml and the
		// project's AGENTS.md, as it always did.
		Isolated: r.Harness != agentkit.Codex,
		Timeout:  runnerTimeout,
		OnEvent:  func(e agentkit.Event) { r.logEvent(ctx, e) },
		Stdout:   &out,
		Env:      r.env(),
		// The CI environment without reviewctl's own secrets: the agent and
		// every command it runs see it.
		Exec:     host,
		Opencode: opencode.Options{NoAutoApprove: r.NoAutoApprove},
	}
	if r.SessionID != "" && r.SessionID == r.session {
		spec.Spent = r.spent
	}
	r.Log.InfoContext(ctx, "running "+r.Name(), "dir", r.Dir, "promptLen", len(prompt), "model", r.Model, "effort", r.Effort,
		"access", cmp.Or(spec.Access, agentkit.Write), "isolated", spec.Isolated, "sessionId", spec.Session, "continue", spec.Continue)

	res, err := agentkit.Run(ctx, spec)
	r.saveOutput(ctx, out.Bytes())
	if res == nil { // a spec agentkit refused before the start
		return nil, err
	}
	r.remember(res)
	if err != nil {
		err = reviewer.WithRunReason(runReason(err), err)
	}

	result := &Result{Result: *res}
	r.logResult(ctx, result, err)
	return result, err
}

// preflight checks the harness before it runs on the checkout: its version
// once per runner, and for opencode the checkout itself.
func (r *CLIRunner) preflight(ctx context.Context, ex agentkit.Executor) error {
	name := r.Name()
	if r.install == nil {
		checkCtx, cancel := context.WithTimeout(ctx, checkTimeout)
		in := agentkit.Check(checkCtx, r.Harness, ex)
		cancel()
		r.install = &in
		switch in.State {
		case agentkit.Untested:
			r.Log.InfoContext(ctx, name+" is newer than agentkit was tested on", "version", in.Version)
		case agentkit.Outdated:
			r.Log.WarnContext(ctx, name+" is older than agentkit supports", "version", in.Version)
		case agentkit.Missing: // the run says why, if it does not start either
			r.Log.WarnContext(ctx, "cannot tell the version of "+name, "err", in.Err)
		case agentkit.Tested:
		}
	}
	if r.Harness != agentkit.Opencode {
		return nil
	}

	// opencode's isolation rests on variables it has renamed before, and was
	// checked live on its releases from opencode.MinVersion: refuse an older
	// one, and a checkout that ships plugins or commands whatever the release.
	if r.install.State == agentkit.Outdated {
		return fmt.Errorf("refusing to run opencode %s: older than %s, whose isolation from the checkout is checked; update opencode or review with the claude or codex runner",
			r.install.Version, opencode.MinVersion)
	}
	cfgPath, err := findOpenCodeProjectConfig(r.Dir)
	if err != nil {
		return fmt.Errorf("check opencode project config: %w", err)
	}
	if cfgPath != "" {
		return fmt.Errorf("refusing to run opencode: the checkout ships %s, and opencode would execute its plugins and commands with this job's secrets; review this repository with the claude or codex runner", cfgPath)
	}
	return nil
}

// env is what the run adds to the CI environment: the key of the profile and
// the tracker token, each only where the environment has none.
func (r *CLIRunner) env() []string {
	var env []string
	switch r.Harness {
	case agentkit.Claude:
		env = credEnv(claude.KeyEnv, r.Token)
	case agentkit.Codex:
		env = credEnv(codex.KeyEnv, r.Token)
	case agentkit.Opencode:
	}
	return append(env, credEnv(envTrackerToken, r.TrackerToken)...)
}

// remember keeps the session of a run and what its runs spent so far.
func (r *CLIRunner) remember(res *agentkit.Result) {
	if res.Session == "" {
		return
	}
	var spent agentkit.Spent
	if res.Session == r.session {
		spent = r.spent
	}
	r.session, r.spent = res.Session, spent.Add(res)
}

// saveOutput writes the stream of a run into the session log: the first run
// of the runner starts it, a later one — the Step 2 retry — appends, so the
// pass that explains a failure stays. An empty stream writes nothing.
// Best-effort: a log that cannot be written must not fail the review.
func (r *CLIRunner) saveOutput(ctx context.Context, data []byte) {
	if len(data) == 0 {
		return
	}
	path := filepath.Join(r.Dir, sessionLogs[r.Harness])
	flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if r.logged {
		flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(path, flag, 0o644)
	if err == nil {
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	if err != nil {
		r.Log.WarnContext(ctx, "cannot write the session log", "path", path, "err", err)
		return
	}
	r.logged = true
}

// logEvent surfaces the progress of a run to the runner log as it streams.
func (r *CLIRunner) logEvent(ctx context.Context, e agentkit.Event) {
	name := r.Name()
	switch e.Kind {
	case agentkit.Tool:
		r.Log.InfoContext(ctx, name+" tool", "tool", e.Tool, "detail", e.Detail) // agentkit keeps it short
	case agentkit.Retry:
		r.Log.WarnContext(ctx, name+" retry", "err", truncate(e.Message, 300))
	case agentkit.Session:
		r.Log.DebugContext(ctx, name+" session", "sessionId", e.Session)
	case agentkit.Text, agentkit.ToolResult, agentkit.Spend: // the session log holds them, the result the spending
	}
}

// logResult logs what a run did and how it ended. A failure is an error of the
// run; a cancel or a timeout is not.
func (r *CLIRunner) logResult(ctx context.Context, res *Result, err error) {
	name := r.Name()
	status, reason := reviewer.RunOutcome(err)
	u := res.Usage
	r.Log.InfoContext(ctx, name+" result",
		"model", res.Model,
		"duration", res.Duration.Round(time.Second),
		"cost", res.Cost.USD,
		"costSource", res.Cost.Source,
		"turns", res.Turns,
		"inputTokens", u.Input,
		"outputTokens", u.Output,
		"cacheRead", u.CachedInput,
		"cacheCreate1h", u.CacheWrite1h,
		"cacheCreate5m", u.CacheWrite5m,
		"webFetch", u.WebFetches,
		"webSearch", u.WebSearches,
		// The resolved ids: a CLI alias (-m opus) says nothing about the model.
		"models", strings.Join(slices.Sorted(maps.Keys(res.Models)), ","),
		"stopReason", res.Stop,
		"sessionId", res.Session,
		"status", status,
	)
	if res.Cost.Source == agentkit.Unknown && res.Model != "" {
		r.Log.WarnContext(ctx, noPriceMsg, "model", res.Model)
	}
	switch status {
	case reviewer.RunStatusFailed:
		r.Log.ErrorContext(ctx, name+" run failed", "reason", reason, "err", truncate(err.Error(), 2000))
	case reviewer.RunStatusCancelled, reviewer.RunStatusTimeout:
		r.Log.InfoContext(ctx, name+" run stopped", "status", status, "err", truncate(err.Error(), 500))
	}
}

// runReason is the RunReason of a failed run.
func runReason(err error) string {
	return reviewer.RunReasonOf(agentkit.ReasonOf(err))
}

// envTrackerToken aliases the canonical reviewer const so the
// $REVIEW_TRACKER_TOKEN reference in assembled prompts and the env injected
// here can never drift.
const envTrackerToken = reviewer.EnvTrackerToken

// credEnv returns the single credential env entry (VAR=token) to inject into a
// runner subprocess, or nil when the token is empty or VAR is already set in the
// ambient environment — the operator's env wins, the profile token is a fallback.
// Injecting per-process instead of os.Setenv lets concurrent panel members run
// with different tokens without racing on the shared process env.
func credEnv(varName, token string) []string {
	if token == "" || os.Getenv(varName) != "" {
		return nil
	}
	return []string{varName + "=" + token}
}
