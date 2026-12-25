package agentkit

import (
	"cmp"
	"regexp"
	"strings"
	"time"
)

//go:generate go run ./internal/pricegen -out price_gen.go

// Price is what a model charges, in USD per million tokens. The fields match
// Usage: Input is the tokens neither read from the cache nor written to it.
type Price struct {
	Input       float64
	CachedInput float64
	// CacheWrite is a write the cache keeps for minutes: Anthropic's 5-minute
	// cache, OpenAI's default; OpenAI and DeepSeek bill it as input.
	CacheWrite float64
	// CacheWrite1h is a write the cache keeps for an hour, at a higher price:
	// Anthropic. Zero where the model has no such cache: CacheWrite then.
	CacheWrite1h float64
	Output       float64

	// LongAbove is the prompt of one request in tokens, the cache included,
	// over which the whole request pays Long: Claude Haiku 5.5 over 100K,
	// GPT-5.4 and later over 272K. Zero: one rate for every length.
	LongAbove int
	Long      Rates
}

// Rates are the prices of a request of one size, USD per million tokens of
// each kind.
type Rates struct {
	Input        float64
	CachedInput  float64
	CacheWrite   float64
	CacheWrite1h float64
	Output       float64
}

// Cost is u priced by p at the rates of a short request, in USD. u is a sum
// of requests whose sizes are not known, so for a model with a long-prompt
// rate it is a lower bound; RequestCost prices a request by its size.
// Reasoning is not priced again: it is part of Output.
func (p Price) Cost(u Usage) float64 {
	return p.rates().cost(u)
}

// RequestCost is u priced as one API request: at the long rates when its
// prompt is over LongAbove.
func (p Price) RequestCost(u Usage) float64 {
	if p.LongAbove > 0 && u.Input+u.CachedInput+u.CacheWrite > p.LongAbove {
		return p.Long.cost(u)
	}

	return p.Cost(u)
}

func (p Price) rates() Rates {
	return Rates{Input: p.Input, CachedInput: p.CachedInput, CacheWrite: p.CacheWrite, CacheWrite1h: p.CacheWrite1h, Output: p.Output}
}

// cost prices u: the part of CacheWrite kept an hour at its own rate, where
// the usage tells it and the model has one.
func (r Rates) cost(u Usage) float64 {
	hour := min(u.CacheWrite1h, u.CacheWrite)

	return (float64(u.Input)*r.Input +
		float64(u.CachedInput)*r.CachedInput +
		float64(u.CacheWrite-hour)*r.CacheWrite +
		float64(hour)*cmp.Or(r.CacheWrite1h, r.CacheWrite) +
		float64(u.Output)*r.Output) / 1e6
}

// half is p at half of every rate, the long ones included.
func (p Price) half() Price {
	r := p.rates().half()

	return Price{
		Input: r.Input, CachedInput: r.CachedInput, CacheWrite: r.CacheWrite, CacheWrite1h: r.CacheWrite1h, Output: r.Output,
		LongAbove: p.LongAbove, Long: p.Long.half(),
	}
}

func (r Rates) half() Rates {
	return Rates{Input: r.Input / 2, CachedInput: r.CachedInput / 2, CacheWrite: r.CacheWrite / 2, CacheWrite1h: r.CacheWrite1h / 2, Output: r.Output / 2}
}

// PriceOf is the price of a model: by its exact id, then without the provider
// prefix opencode puts in front of it ("anthropic/claude-sonnet-4-6"), then
// without a date suffix ("claude-haiku-4-5-20251001"). A model not found is
// false and not a guess by its family: the next model of a family may cost
// differently, and an Unknown cost is honest where a wrong one is not.
func PriceOf(model string) (Price, bool) {
	// No id in the table has a slash, so the prefix goes before the first lookup.
	id := strings.TrimSpace(model)
	for _, prefix := range providerPrefixes {
		if rest, ok := strings.CutPrefix(id, prefix); ok {
			id = rest

			break
		}
	}
	if p, ok := priceByID(id); ok {
		return p, true
	}

	return priceByID(dateSuffix.ReplaceAllString(id, ""))
}

// PriceAt is the price of a model at a time: PriceOf, at half its rates for
// a DeepSeek model outside DeepSeek's peak window. The window is 01:00–04:00
// and 06:00–10:00 UTC on weekdays; Chinese public holidays are off-peak too
// but not known here, and a run on one is priced from above. Before
// off-peak rates began (2026-08-16 16:00 UTC) every hour was peak.
func PriceAt(model string, at time.Time) (Price, bool) {
	p, ok := PriceOf(model)
	if !ok || !isDeepSeek(model) || deepseekPeak(at) {
		return p, ok
	}

	return p.half(), true
}

// isDeepSeek reports a model DeepSeek itself serves, by its id with or
// without opencode's provider prefix.
func isDeepSeek(model string) bool {
	id := strings.TrimPrefix(strings.TrimSpace(model), "deepseek/")

	return strings.HasPrefix(id, "deepseek-") || id == "deepseek"
}

// deepseekOffPeakSince is when DeepSeek began to bill off-peak hours at half.
var deepseekOffPeakSince = time.Date(2026, 8, 16, 16, 0, 0, 0, time.UTC)

// deepseekPeak reports whether t is billed at DeepSeek's full rates: in its
// peak window, or before it had off-peak rates.
func deepseekPeak(t time.Time) bool {
	t = t.UTC()
	if t.Before(deepseekOffPeakSince) {
		return true
	}
	if wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday {
		return false
	}
	h := t.Hour()

	return (h >= 1 && h < 4) || (h >= 6 && h < 10)
}

func priceByID(id string) (Price, bool) {
	if p, ok := corrections[id]; ok {
		return p, true
	}
	p, ok := generatedPrices[id]

	return p, ok
}

// providerPrefixes are the providers of the generated table as opencode names
// them in a model id.
var providerPrefixes = []string{"anthropic/", "openai/", "deepseek/"}

// dateSuffix is the snapshot date of a model id: -20251001 or -2026-03-05.
var dateSuffix = regexp.MustCompile(`-(?:\d{8}|\d{4}-\d{2}-\d{2})$`)

// corrections are hand-made over the generated table and win over it; each
// says why.
//
// DeepSeek bills off-peak hours at half its rates: the table has the peak
// rates, and PriceAt halves them by the time.
var corrections = map[string]Price{
	// The legacy names were served and billed as Flash until DeepSeek turned
	// them off on 2026-07-24; LiteLLM still has the rates of the model they
	// used to name, and older runs keep the price they were billed at.
	"deepseek-chat":     {Input: 0.3, CachedInput: 0.006, CacheWrite: 0.3, Output: 1.2},
	"deepseek-reasoner": {Input: 0.3, CachedInput: 0.006, CacheWrite: 0.3, Output: 1.2},
}
