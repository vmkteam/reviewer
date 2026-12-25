package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"reviewsrv/pkg/db"
	"reviewsrv/pkg/reviewer"
	"reviewsrv/pkg/reviewer/direct"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vmkteam/agentkit"
	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/claude/claudetest"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/codex/codextest"
	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/opencode"
	"github.com/vmkteam/agentkit/opencode/opencodetest"
)

func newCLIRunner(t *testing.T, h agentkit.Harness, model string) *CLIRunner {
	t.Helper()
	return &CLIRunner{Harness: h, Model: model, Dir: t.TempDir(), Log: slog.New(slog.DiscardHandler)}
}

// sessionLog is the session log a run left in its working dir.
func sessionLog(t *testing.T, r *CLIRunner) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(r.Dir, sessionLogs[r.Harness]))
	require.NoError(t, err)
	return string(data)
}

// readRecord decodes the last line of this type in a record's stream into v: the
// expected numbers come from the record, and a newer agentkit does not break them.
func readRecord(t *testing.T, rec fakebin.Record, typ string, v any) {
	t.Helper()
	var last []byte
	for line := range bytes.Lines(rec.Stdout) {
		var e struct {
			Type string `json:"type"`
		}
		require.NoError(t, json.Unmarshal(line, &e))
		if e.Type == typ {
			last = line
		}
	}
	require.NotEmpty(t, last, "no %s in the record", typ)
	require.NoError(t, json.Unmarshal(last, v))
}

// outcome is the status and reason a run's error reports.
func outcome(err error) [2]string {
	status, reason := reviewer.RunOutcome(err)
	return [2]string{status, reason}
}

// onRecord is an slog handler that calls fn for each record.
type onRecord struct {
	slog.Handler
	mu sync.Mutex
	fn func(slog.Record)
}

func (h *onRecord) Enabled(context.Context, slog.Level) bool { return true }

func (h *onRecord) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.fn(r)
	return nil
}

func TestCLIRunnerClaude(t *testing.T) {
	t.Run("a review: the result, the session log, isolation, the profile's key", func(t *testing.T) {
		t.Setenv(claude.KeyEnv, "")
		t.Setenv(envTrackerToken, "") // a real one would win, and be printed
		t.Setenv(reviewer.EnvGitLabToken, "glpat-secret")
		rec, err := claudetest.Load("exec-ok")
		require.NoError(t, err)
		fake := claudetest.Install(t, "exec-ok")
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		r.Token, r.TrackerToken = "sk-profile", "tracker"

		res, err := r.Run(t.Context(), "Reply with OK.")
		require.NoError(t, err)
		assert.Equal(t, RunnerClaude, r.Name())
		assert.Equal(t, "OK", res.Text)
		assert.Equal(t, "claude-haiku-5-5", res.Model)
		assert.Positive(t, res.Cost.USD)
		assert.Equal(t, agentkit.Reported, res.Cost.Source)
		assert.Equal(t, string(rec.Stdout), sessionLog(t, r), "the stream is kept for the debug bundle")

		call := fake.Last()
		assert.Contains(t, call.Args, "--setting-sources=", "the checkout's settings are not read")
		assert.Contains(t, call.Args, "--disallowedTools=Bash(git push:*),Bash(git commit:*),Bash(ssh:*),Bash(sudo:*),Bash(su:*),Read(**/.env),ScheduleWakeup,CronCreate",
			"nor the user's: the denials there do not apply")
		key, _ := call.Getenv(claude.KeyEnv)
		assert.Equal(t, "sk-profile", key)
		tracker, _ := call.Getenv(envTrackerToken)
		assert.Equal(t, "tracker", tracker)
		_, leaked := call.Getenv(reviewer.EnvGitLabToken)
		assert.False(t, leaked, "reviewctl's own secrets stay out of the agent's env")
	})

	t.Run("the effort and the model of the profile reach the harness", func(t *testing.T) {
		fake := claudetest.Install(t, "exec-ok")
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		r.Effort = "high"
		_, err := r.Run(t.Context(), "Reply with OK.")
		require.NoError(t, err)
		assert.Contains(t, fake.Last().Args, "--effort=high")
		assert.Contains(t, fake.Last().Args, "--model=claude-haiku-5-5")
	})

	t.Run("the operator's key wins over the profile's", func(t *testing.T) {
		t.Setenv(claude.KeyEnv, "sk-env")
		fake := claudetest.Install(t, "exec-ok")
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		r.Token = "sk-profile"
		_, err := r.Run(t.Context(), "Reply with OK.")
		require.NoError(t, err)
		key, _ := fake.Last().Getenv(claude.KeyEnv)
		assert.Equal(t, "sk-env", key)
	})

	t.Run("the session log is not in the checkout while the agent works", func(t *testing.T) {
		claudetest.Install(t, "exec-tool")
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		path := filepath.Join(r.Dir, reviewer.ClaudeSessionLog)
		var tools int
		r.Log = slog.New(&onRecord{fn: func(rec slog.Record) {
			if rec.Message == "claude tool" {
				tools++
				assert.NoFileExists(t, path, "the agent's searches would see it")
			}
		}})
		_, err := r.Run(t.Context(), "Read note.txt.")
		require.NoError(t, err)
		assert.Positive(t, tools)
		assert.FileExists(t, path)
	})

	t.Run("a cancelled run is not a failure, and leaves no empty log", func(t *testing.T) {
		claudetest.Install(t, "exec-ok")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		res, err := r.Run(ctx, "hi")
		require.Error(t, err)
		require.NotNil(t, res)
		assert.Equal(t, [2]string{reviewer.RunStatusCancelled, reviewer.RunReasonCancelled}, outcome(err))
		assert.NoFileExists(t, filepath.Join(r.Dir, reviewer.ClaudeSessionLog))
	})

	t.Run("a run cancelled midway keeps its log and what it spent", func(t *testing.T) {
		claudetest.Hang(t, "exec-cancel")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		r.Log = slog.New(&onRecord{fn: func(rec slog.Record) {
			if rec.Message == "claude tool" {
				cancel()
			}
		}})
		res, err := r.Run(ctx, "hi")
		assert.Equal(t, [2]string{reviewer.RunStatusCancelled, reviewer.RunReasonCancelled}, outcome(err))
		require.NotNil(t, res)
		assert.Positive(t, res.Usage.Output)
		assert.NotEmpty(t, sessionLog(t, r))
	})

	t.Run("a timed-out run", func(t *testing.T) {
		claudetest.Install(t, "exec-ok")
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		_, err := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5").Run(ctx, "hi")
		assert.Equal(t, [2]string{reviewer.RunStatusTimeout, reviewer.RunReasonTimeout}, outcome(err))
	})

	t.Run("the runner's own timeout", func(t *testing.T) {
		claudetest.Hang(t, "exec-cancel")
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		r.Timeout = time.Second
		_, err := r.Run(t.Context(), "hi")
		assert.Equal(t, [2]string{reviewer.RunStatusTimeout, reviewer.RunReasonTimeout}, outcome(err))
	})

	t.Run("the session log does not go through a link of the checkout", func(t *testing.T) {
		claudetest.Install(t, "exec-ok")
		outside := filepath.Join(t.TempDir(), "file")
		require.NoError(t, os.WriteFile(outside, []byte("mine"), 0o600))
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		require.NoError(t, os.Symlink(outside, filepath.Join(r.Dir, reviewer.ClaudeSessionLog)))
		_, err := r.Run(t.Context(), "Reply with OK.")
		require.NoError(t, err, "a log that cannot be written does not fail the review")
		data, err := os.ReadFile(outside)
		require.NoError(t, err)
		assert.Equal(t, "mine", string(data))
	})

	t.Run("failed tool calls are in the log", func(t *testing.T) {
		rec, err := claudetest.Load("exec-readonly")
		require.NoError(t, err)
		want := bytes.Count(rec.Stdout, []byte(`"is_error":true`))
		require.Positive(t, want)
		claudetest.Install(t, "exec-readonly")
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		var got int
		r.Log = slog.New(&onRecord{fn: func(rec slog.Record) {
			if rec.Message != "claude tool error" {
				return
			}
			got++
			assert.Equal(t, slog.LevelWarn, rec.Level)
			rec.Attrs(func(a slog.Attr) bool {
				assert.NotEmpty(t, a.Value.String(), "%s: the call and what it said", a.Key)
				return true
			})
		}})
		_, err = r.Run(t.Context(), "hi")
		require.NoError(t, err)
		assert.Equal(t, want, got)
	})

	t.Run("every result of a run counts", func(t *testing.T) {
		// A background subagent wakes the agent for another turn: two results.
		const model = "claude-haiku-5-5"
		rec, err := claudetest.Load("exec-subagent")
		require.NoError(t, err)
		var (
			results, turns int
			cost           float64
		)
		for line := range bytes.Lines(rec.Stdout) {
			var e struct {
				Type     string `json:"type"`
				NumTurns int    `json:"num_turns"`
				Run      map[string]struct {
					CostUSD float64 `json:"costUSD"`
				} `json:"model_usage_since_last_result"`
			}
			require.NoError(t, json.Unmarshal(line, &e))
			if e.Type != "result" {
				continue
			}
			results++
			turns += e.NumTurns
			for _, m := range e.Run {
				cost += m.CostUSD
			}
		}
		require.Greater(t, results, 1)

		claudetest.Install(t, "exec-subagent")
		res, err := newCLIRunner(t, agentkit.Claude, model).Run(t.Context(), "review")
		require.NoError(t, err)
		assert.Equal(t, turns, res.Turns)
		assert.InDelta(t, cost, res.Cost.USD, 1e-9)
	})

	t.Run("a resumed session is billed for itself, not for the session", func(t *testing.T) {
		const model = "claude-haiku-5-5"
		rec, err := claudetest.Load("exec-resume")
		require.NoError(t, err)
		var last struct {
			SessionID    string  `json:"session_id"`
			TotalCostUSD float64 `json:"total_cost_usd"` // the whole session's
			Run          map[string]struct {
				CostUSD float64 `json:"costUSD"`
			} `json:"model_usage_since_last_result"`
		}
		readRecord(t, rec, "result", &last)
		require.Positive(t, last.Run[model].CostUSD)
		require.Less(t, last.Run[model].CostUSD, last.TotalCostUSD)

		fake := claudetest.Install(t, "exec-resume")
		r := newCLIRunner(t, agentkit.Claude, model)
		r.ContinueSession = true
		r.SetSession(last.SessionID)
		res, err := r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.Equal(t, "7", res.Text)
		assert.InDelta(t, last.Run[model].CostUSD, res.Cost.USD, 1e-9)
		assert.Contains(t, fake.Last().Args, "--resume="+last.SessionID)
		assert.NotContains(t, fake.Last().Args, "--continue", "the explicit id wins")
		assert.Positive(t, res.APIDuration)

		// The record again as the retry of the same session: Claude Code counts
		// the API time of the session whole, and none of it is new.
		r.SetSession(last.SessionID)
		retry, err := r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.Zero(t, retry.APIDuration)
	})

	t.Run("continue the latest session of the dir", func(t *testing.T) {
		fake := claudetest.Install(t, "exec-continue")
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		r.ContinueSession = true
		_, err := r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.Contains(t, fake.Last().Args, "--continue")
	})

	t.Run("a Step 2 retry appends to the session log", func(t *testing.T) {
		first, err := claudetest.Load("exec-ok")
		require.NoError(t, err)
		second, err := claudetest.Load("exec-resume")
		require.NoError(t, err)
		r := newCLIRunner(t, agentkit.Claude, "claude-haiku-5-5")
		claudetest.Install(t, "exec-ok")
		_, err = r.Run(t.Context(), "Reply with OK.")
		require.NoError(t, err)
		claudetest.Install(t, "exec-resume")
		r.SetSession("3269a78f-eb11-46c1-8db3-a399ecb49db1")
		_, err = r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.Equal(t, string(first.Stdout)+string(second.Stdout), sessionLog(t, r))
	})
}

func TestCLIRunnerFailures(t *testing.T) {
	tests := []struct {
		name    string
		install func(t *testing.T)
		harness agentkit.Harness
		model   string
		reason  string
	}{
		{"claude: no login", func(t *testing.T) { claudetest.Install(t, "exec-auth") }, agentkit.Claude, "claude-haiku-5-5", reviewer.RunReasonAuth},
		{"codex: no login", func(t *testing.T) { codextest.Install(t, "exec-auth") }, agentkit.Codex, "gpt-6-luna", reviewer.RunReasonAuth},
		{"opencode: no login", func(t *testing.T) { opencodetest.Install(t, "run-auth") }, agentkit.Opencode, "", reviewer.RunReasonAuth},
		{"claude: no such model", func(t *testing.T) { claudetest.Install(t, "exec-bad-model") }, agentkit.Claude, "claude-nonexistent-9", reviewer.RunReasonOther},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.install(t)
			r := newCLIRunner(t, tt.harness, tt.model)
			res, err := r.Run(t.Context(), "hi")
			require.Error(t, err)
			require.NotNil(t, res, "a failed run has its result: it may have spent")
			assert.Equal(t, [2]string{reviewer.RunStatusFailed, tt.reason}, outcome(err))
			assert.False(t, strings.HasPrefix(err.Error(), r.Name()+": "+r.Name()+":"), "the harness is named once: %v", err)
		})
	}
}

func TestCLIRunnerCodex(t *testing.T) {
	t.Run("a resumed thread less what the runner's earlier runs of it spent", func(t *testing.T) {
		t.Setenv(codex.KeyEnv, "")
		rec, err := codextest.Load("exec-resume")
		require.NoError(t, err)
		var started struct {
			ThreadID string `json:"thread_id"`
		}
		readRecord(t, rec, "thread.started", &started)
		var turn struct {
			Usage struct {
				Input  int `json:"input_tokens"` // the cached ones included
				Cached int `json:"cached_input_tokens"`
				Output int `json:"output_tokens"`
			} `json:"usage"`
		}
		readRecord(t, rec, "turn.completed", &turn)
		thread, u := started.ThreadID, turn.Usage

		fake := codextest.Install(t, "exec-resume")
		r := newCLIRunner(t, agentkit.Codex, "gpt-6-luna")
		r.Token = "sk-profile"
		r.SetSession(thread)

		// The first run knows nothing of the thread: its whole count is billed.
		first, err := r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.Equal(t, agentkit.Usage{Input: u.Input - u.Cached, CachedInput: u.Cached, Output: u.Output}, first.Usage)
		assert.Equal(t, thread, r.session)
		assert.Equal(t, first.Usage, r.spent.Usage)

		// The retry of the same thread: the count is the same, the run spent nothing new.
		r.SetSession(thread)
		retry, err := r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.Equal(t, agentkit.Usage{}, retry.Usage)
		assert.Equal(t, first.Usage, r.spent.Usage, "the runs of the thread add up")

		key, _ := fake.Last().Getenv(codex.KeyEnv)
		assert.Equal(t, "sk-profile", key, "codex exec reads its key from there")
		assert.NotContains(t, fake.Last().Args, "--ignore-user-config", "codex keeps the operator's config")
		assert.NotEmpty(t, sessionLog(t, r))
	})

	t.Run("a second run with --continue is of the runner's own thread", func(t *testing.T) {
		// The judge's retry: the thread's count is whole again.
		fake := codextest.Install(t, "exec-resume")
		r := newCLIRunner(t, agentkit.Codex, "gpt-6-luna")
		r.ContinueSession = true
		first, err := r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.Contains(t, fake.Last().Args, "--last")
		require.Positive(t, first.Usage.Total())

		second, err := r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.NotContains(t, fake.Last().Args, "--last")
		assert.Contains(t, fake.Last().Args, first.Session)
		assert.Zero(t, second.Usage.Total(), "nothing new was spent")
	})

	t.Run("a run stopped before its count is not on a model without a price", func(t *testing.T) {
		codextest.Hang(t, "exec-cancel")
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := newCLIRunner(t, agentkit.Codex, "gpt-6-luna")
		var logged []string
		r.Log = slog.New(&onRecord{fn: func(rec slog.Record) {
			logged = append(logged, rec.Message)
			if rec.Message == "codex tool" {
				cancel()
			}
		}})
		res, err := r.Run(ctx, "hi")
		assert.Equal(t, [2]string{reviewer.RunStatusCancelled, reviewer.RunReasonCancelled}, outcome(err))
		require.NotNil(t, res)
		assert.Equal(t, agentkit.Unknown, res.Cost.Source)
		assert.NotContains(t, logged, noPriceMsg)
		assert.Contains(t, logged, "codex stopped before it told its spending: the cost is recorded as 0")
	})

	t.Run("full access in a container", func(t *testing.T) {
		fake := codextest.Install(t, "exec-ok")
		r := newCLIRunner(t, agentkit.Codex, "gpt-6-luna")
		r.Access = agentkit.Full
		_, err := r.Run(t.Context(), "When does the train arrive?")
		require.NoError(t, err)
		args := fake.Last().Args
		i := slices.Index(args, "--sandbox")
		require.Positive(t, i)
		assert.Equal(t, "danger-full-access", args[i+1])
	})
}

func TestCLIRunnerOpencode(t *testing.T) {
	const model = "opencode/deepseek-v4.1-flash-free"

	t.Run("isolated, no key", func(t *testing.T) {
		t.Setenv(claude.KeyEnv, "")
		t.Setenv(codex.KeyEnv, "")
		fake := opencodetest.Install(t, "run-ok")
		r := newCLIRunner(t, agentkit.Opencode, model)
		r.Token = "sk-profile"
		res, err := r.Run(t.Context(), "Reply with OK.")
		require.NoError(t, err)
		assert.Equal(t, "OK", res.Text)
		call := fake.Last()
		assert.Contains(t, call.Args, "--auto")
		disabled, _ := call.Getenv("OPENCODE_DISABLE_PROJECT_CONFIG")
		assert.Equal(t, "1", disabled)
		for _, key := range []string{claude.KeyEnv, codex.KeyEnv} {
			v, _ := call.Getenv(key)
			assert.Empty(t, v, "opencode reads its own credentials: %s", key)
		}
		assert.NotEmpty(t, sessionLog(t, r))
	})

	t.Run("no auto approval", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok")
		r := newCLIRunner(t, agentkit.Opencode, model)
		r.NoAutoApprove = true
		_, err := r.Run(t.Context(), "Reply with OK.")
		require.NoError(t, err)
		assert.NotContains(t, fake.Last().Args, "--auto")
	})

	t.Run("a resumed session", func(t *testing.T) {
		rec, err := opencodetest.Load("run-resume")
		require.NoError(t, err)
		var step struct {
			SessionID string `json:"sessionID"`
		}
		readRecord(t, rec, "step_finish", &step)
		require.NotEmpty(t, step.SessionID)
		fake := opencodetest.Install(t, "run-resume")
		r := newCLIRunner(t, agentkit.Opencode, model)
		r.SetSession(step.SessionID)
		res, err := r.Run(t.Context(), "What number?")
		require.NoError(t, err)
		assert.Equal(t, step.SessionID, res.Session)
		assert.Positive(t, res.Usage.Total())
		assert.Contains(t, strings.Join(fake.Last().Args, " "), step.SessionID)
	})

	t.Run("a checkout that ships opencode's config is refused", func(t *testing.T) {
		fake := opencodetest.Install(t, "run-ok")
		r := newCLIRunner(t, agentkit.Opencode, model)
		require.NoError(t, os.Mkdir(filepath.Join(r.Dir, ".git"), 0o755))
		require.NoError(t, os.MkdirAll(filepath.Join(r.Dir, ".opencode", "plugin"), 0o755))
		res, err := r.Run(t.Context(), "review")
		require.ErrorContains(t, err, "refusing to run opencode")
		assert.Nil(t, res)
		for _, c := range fake.Calls() {
			assert.Equal(t, []string{"--version"}, c.Args, "only the version is asked")
		}
	})

	t.Run("an opencode older than agentkit supports is refused", func(t *testing.T) {
		bin := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(bin, opencode.Bin), []byte("#!/bin/sh\necho 2.3.0\n"), 0o755))
		t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		_, err := newCLIRunner(t, agentkit.Opencode, model).Run(t.Context(), "review")
		require.ErrorContains(t, err, "refusing to run opencode 2.3.0")
	})

	t.Run("an operator config that is not JSON fails before the start", func(t *testing.T) {
		opencodetest.Install(t, "run-ok")
		t.Setenv(opencode.ConfigEnv, "{ // jsonc\n}")
		res, err := newCLIRunner(t, agentkit.Opencode, model).Run(t.Context(), "Reply with OK.")
		require.ErrorIs(t, err, opencode.ErrConfig)
		assert.Nil(t, res)
	})
}

func TestRunReason(t *testing.T) {
	assert.Equal(t, reviewer.RunReasonAuth, runReason(&agentkit.Failure{Reason: agentkit.Auth}))
	assert.Equal(t, reviewer.RunReasonCancelled, runReason(context.Canceled))
	assert.Equal(t, reviewer.RunReasonTimeout, runReason(context.DeadlineExceeded))
	// A stopped container, with a refusal of the provider left in the stream.
	assert.Equal(t, reviewer.RunReasonCancelled, runReason(fmt.Errorf("%w: %w",
		&agentkit.Failure{Reason: agentkit.Billing}, &agentkit.ExitError{Code: 143, Signal: true})))
}

func TestLogResultOfAUsedUpPlan(t *testing.T) {
	var out bytes.Buffer
	r := newCLIRunner(t, agentkit.Claude, "opus")
	r.Log = slog.New(slog.NewTextHandler(&out, nil))
	reset := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
	err := reviewer.WithRunReason(reviewer.RunReasonBilling, &agentkit.Failure{Reason: agentkit.Quota, ResetAt: reset})
	r.logResult(t.Context(), &Result{}, err)
	assert.Contains(t, out.String(), "reason=billing")
	assert.Contains(t, out.String(), "failure="+string(agentkit.Quota), "wait, not top up")
	assert.Contains(t, out.String(), "resetAt=2026-12-25T18:00:00.000Z")
}

// hungProvider answers nothing until its context is done.
type hungProvider struct{ direct.LLMProvider }

func (hungProvider) Complete(ctx context.Context, _ direct.Request) (direct.Response, error) {
	<-ctx.Done()
	return direct.Response{}, ctx.Err()
}
func (hungProvider) Pricing() agentkit.Price { return agentkit.Price{} }
func (hungProvider) Model() string           { return "m" }

func TestDirectRunnerTimeout(t *testing.T) {
	r := &DirectRunner{Provider: hungProvider{}, Dir: t.TempDir(), Timeout: 100 * time.Millisecond, Log: slog.New(slog.DiscardHandler)}
	_, err := r.Run(t.Context(), "review")
	assert.Equal(t, [2]string{reviewer.RunStatusTimeout, reviewer.RunReasonTimeout}, outcome(err))
}

func TestResultToModelInfo(t *testing.T) {
	usage := agentkit.Usage{Input: 10, CachedInput: 2000, CacheWrite: 300, Output: 40,
		CacheWrite5m: 100, CacheWrite1h: 200, WebSearches: 3, WebFetches: 2}
	r := &Result{Result: agentkit.Result{
		Session:     "s-1",
		Model:       "claude-opus-5-5",
		Turns:       7,
		Usage:       usage,
		Cost:        agentkit.Cost{USD: 1.5, Source: agentkit.Reported},
		Duration:    90 * time.Second,
		APIDuration: 80 * time.Second,
		Stop:        "max_turns",
		Models: map[string]agentkit.ModelUse{
			"claude-opus-5-5":  {Usage: agentkit.Usage{Input: 8, Output: 30}, Cost: agentkit.Cost{USD: 1.4}},
			"claude-haiku-5-5": {Usage: agentkit.Usage{Input: 2, Output: 10, CachedInput: 5, CacheWrite: 7}, Cost: agentkit.Cost{USD: 0.1}},
		},
	}, Failed: true}

	assert.Equal(t, db.ReviewModelInfo{
		Model: "claude-opus-5-5", InputTokens: 10, OutputTokens: 40, CostUsd: 1.5,
		CacheCreationInputTokens: 300, CacheReadInputTokens: 2000, NumTurns: 7, SessionID: "s-1",
		DurationAPIMs: 80000, DurationTotalMs: 90000,
		CacheCreate1hInputTokens: 200, CacheCreate5mInputTokens: 100, WebSearchRequests: 3, WebFetchRequests: 2,
		StopReason: "max_turns", IsError: true,
		Models: map[string]db.ModelUseStats{
			"claude-opus-5-5":  {InputTokens: 8, OutputTokens: 30, CostUsd: 1.4},
			"claude-haiku-5-5": {InputTokens: 2, OutputTokens: 10, CacheReadInputTokens: 5, CacheCreationInputTokens: 7, CostUsd: 0.1},
		},
	}, r.ToModelInfo("opus"))

	assert.Equal(t, "opus", (&Result{}).ToModelInfo("opus").Model, "the configured model when the run named none")
}

func TestDirectResult(t *testing.T) {
	res := &direct.Result{
		Usage:         direct.Usage{InputTokens: 10, OutputTokens: 40, CacheReadTokens: 2000, CacheWriteTokens: 300},
		Rounds:        12,
		StopReason:    "end_turn",
		Model:         "deepseek-flash",
		CostUsd:       0.25,
		DurationAPIMs: 1500,
	}
	usage := agentkit.Usage{Input: 10, CachedInput: 2000, CacheWrite: 300, Output: 40}
	cost := agentkit.Cost{USD: 0.25, Source: agentkit.Estimated}
	assert.Equal(t, &Result{Result: agentkit.Result{
		Model: "deepseek-flash", Turns: 12, Usage: usage, Cost: cost,
		Duration: 3 * time.Second, APIDuration: 1500 * time.Millisecond, Stop: "end_turn",
		Models: map[string]agentkit.ModelUse{"deepseek-flash": {Usage: usage, Cost: cost}},
	}}, directResult(res, 3*time.Second))

	res.CostUsd, res.Model = 0, ""
	r := directResult(res, time.Second)
	assert.Equal(t, agentkit.Unknown, r.Cost.Source, "tokens spent with no price")
	assert.Nil(t, r.Models, "no model, no entry")
}
