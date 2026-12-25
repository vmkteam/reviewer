package runner

import (
	"cmp"
	"context"
	"time"

	"reviewsrv/pkg/db"
	"reviewsrv/pkg/reviewer"

	"github.com/vmkteam/agentkit"
)

// runnerTimeout caps how long a single runner may take. Guards against a hung
// CLI or API stalling a CI job indefinitely when the caller passed a context
// without a deadline.
const runnerTimeout = 30 * time.Minute

// checkTimeout caps a CLI's --version: a CLI that hangs on it would hold the job
// before the run's own timeout starts.
const checkTimeout = time.Minute

// noPriceMsg warns of a run on a model without a price.
const noPriceMsg = "no price for the model: its cost is recorded as 0"

// Runner identifiers used by Config.Runner, ReviewRunner.Name and
// db.ReviewModelInfo.Runner. The CLI ones are agentkit's harness names.
const (
	RunnerClaude   = string(agentkit.Claude)
	RunnerOpenCode = string(agentkit.Opencode)
	RunnerCodex    = string(agentkit.Codex)
)

// Names lists every runner identifier: the closed set a runner name is checked against.
var Names = []string{RunnerClaude, RunnerOpenCode, RunnerCodex, RunnerDirect}

// ReviewRunner abstracts the review LLM run for testability. Name returns a
// stable runner identifier that gets stored alongside model usage in
// db.ReviewModelInfo.
//
// The usage and cost in a Run's result cover that call only, even when it
// resumes a session: callers add results across calls (Step 2 retry).
type ReviewRunner interface {
	Run(ctx context.Context, prompt string) (*Result, error)
	Name() string
	// SetSession switches the runner to resume an existing session on the
	// next Run, reusing the prompt cache. Used by the auto-retry path to send
	// a small Step 2 follow-up without re-billing the full original prompt.
	// agentkit refuses an id that starts with a dash, so an id from elsewhere
	// cannot turn into a flag of the CLI.
	SetSession(sessionID string)
}

// Result is what one run of a runner did. A failed run has one too: its tokens
// and money were spent all the same. The CLI runners take it from agentkit as
// is; the direct runner fills it from its own loop.
type Result struct {
	agentkit.Result
	// Failed is a run the harness or the model failed — not a cancelled or
	// timed-out one. The caller sets it from the run's error
	// (reviewer.RunOutcome): one rule for every runner.
	Failed bool
}

// ToModelInfo converts r to db.ReviewModelInfo. model is the configured model,
// the fallback when the run did not name the one it used. The Runner field is
// left empty; callers set it from the runner that produced r.
func (r *Result) ToModelInfo(model string) db.ReviewModelInfo {
	u := r.Usage
	mi := db.ReviewModelInfo{
		Model:        cmp.Or(r.Model, model),
		InputTokens:  u.Input,
		OutputTokens: u.Output,
		CostUsd:      r.Cost.USD,

		CacheCreationInputTokens: u.CacheWrite,
		CacheReadInputTokens:     u.CachedInput,
		NumTurns:                 r.Turns,
		SessionID:                r.Session,
		DurationAPIMs:            int(r.APIDuration.Milliseconds()),

		DurationTotalMs:          int(r.Duration.Milliseconds()),
		CacheCreate1hInputTokens: u.CacheWrite1h,
		CacheCreate5mInputTokens: u.CacheWrite5m,
		WebSearchRequests:        u.WebSearches,
		WebFetchRequests:         u.WebFetches,
		// Stop is the terminal reason where the run did not complete, the
		// model's stop reason where it did: one field holds both now.
		StopReason: r.Stop,
		IsError:    r.Failed,
	}

	if len(r.Models) > 0 {
		mi.Models = make(map[string]db.ModelUseStats, len(r.Models))
		for name, m := range r.Models {
			mi.Models[name] = db.ModelUseStats{
				InputTokens:              m.Usage.Input,
				OutputTokens:             m.Usage.Output,
				CacheReadInputTokens:     m.Usage.CachedInput,
				CacheCreationInputTokens: m.Usage.CacheWrite,
				CostUsd:                  m.Cost.USD,
			}
		}
	}

	return mi
}

// truncate cuts s to at most maxLen bytes, on a rune boundary, and marks the cut.
func truncate(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return reviewer.ClipUTF8(s, maxLen) + "..."
}
