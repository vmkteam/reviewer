package agentkit

import "time"

// Usage is the tokens of a run, and the requests to server tools where the
// harness counts them. Input excludes the cache: Codex counts cached tokens
// inside input_tokens and Claude Code does not, so the converters bring both
// to this one meaning, and a Price applies to every field as is.
type Usage struct {
	Input       int // not read from the cache and not written to it
	CachedInput int // read from the cache
	CacheWrite  int // written to the cache
	Output      int
	Reasoning   int // part of Output, kept for the record

	// CacheWrite5m and CacheWrite1h are CacheWrite by how long the cache keeps
	// it, where the harness tells — Claude Code: an hour is written at a
	// higher price. Both are zero where it does not.
	CacheWrite5m int
	CacheWrite1h int
	// WebSearches and WebFetches are requests to the provider's server tools,
	// billed apart from the tokens: Claude Code.
	WebSearches int
	WebFetches  int
}

// Add returns the sum of u and v.
func (u Usage) Add(v Usage) Usage {
	return Usage{
		Input:       u.Input + v.Input,
		CachedInput: u.CachedInput + v.CachedInput,
		CacheWrite:  u.CacheWrite + v.CacheWrite,
		Output:      u.Output + v.Output,
		Reasoning:   u.Reasoning + v.Reasoning,

		CacheWrite5m: u.CacheWrite5m + v.CacheWrite5m,
		CacheWrite1h: u.CacheWrite1h + v.CacheWrite1h,
		WebSearches:  u.WebSearches + v.WebSearches,
		WebFetches:   u.WebFetches + v.WebFetches,
	}
}

// Sub returns u minus v, field by field and never below zero. It takes the
// cumulative count of a session back to one run. A count that went down means
// the harness started over or changed what it counts; the run then spent the
// new count, not zero, and telling that case apart is the caller's. Sub only
// keeps a negative token count from spreading into the sums.
func (u Usage) Sub(v Usage) Usage {
	return Usage{
		Input:       max(u.Input-v.Input, 0),
		CachedInput: max(u.CachedInput-v.CachedInput, 0),
		CacheWrite:  max(u.CacheWrite-v.CacheWrite, 0),
		Output:      max(u.Output-v.Output, 0),
		Reasoning:   max(u.Reasoning-v.Reasoning, 0),

		CacheWrite5m: max(u.CacheWrite5m-v.CacheWrite5m, 0),
		CacheWrite1h: max(u.CacheWrite1h-v.CacheWrite1h, 0),
		WebSearches:  max(u.WebSearches-v.WebSearches, 0),
		WebFetches:   max(u.WebFetches-v.WebFetches, 0),
	}
}

// since is u with spent taken off — the cumulative count of a session back to
// one run — unless the count is under spent: it started over, and all of it
// is the run's.
func (u Usage) since(spent Usage) Usage {
	if u.Total() < spent.Total() {
		return u
	}

	return u.Sub(spent)
}

// Total is every token the model read or wrote. Reasoning and the parts of
// CacheWrite are not added again; requests to server tools are not tokens.
func (u Usage) Total() int {
	return u.Input + u.CachedInput + u.CacheWrite + u.Output
}

// CostSource says where the number in a Cost came from.
type CostSource string

const (
	// Reported is the harness's own figure.
	Reported CostSource = "reported"
	// Estimated is the usage priced by the table here: the harness gave
	// tokens only, or a zero.
	Estimated CostSource = "estimated"
	// Unknown means the model is not in the price table, or the run was
	// stopped before the harness told what it spent. USD is zero, and that zero
	// is not a free run.
	Unknown CostSource = "unknown"
)

// Cost is the money a run spent, in USD.
type Cost struct {
	USD    float64
	Source CostSource
	// Raw is the figure as the harness gave it, before the cumulative count of
	// a continued session was taken back to this run.
	Raw float64
}

// Spent is what earlier runs of a session have already accounted for. A
// continued run subtracts it where the harness reports the session as a whole.
// Keep USD between runs as it is, to six digits at least: rounded to cents, it
// is not what the harness counts from.
type Spent struct {
	Usage       Usage
	USD         float64
	APIDuration time.Duration
}

// ModelUse is what one model of a run used and cost. The cost says where it
// came from as the run's does: a zero of an Unknown is not a free model.
type ModelUse struct {
	Usage Usage
	Cost  Cost
}
