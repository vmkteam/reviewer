package direct

import (
	"cmp"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/vmkteam/agentkit"
)

// Provider ids accepted by NewProvider for the direct runner; the empty
// provider id defaults to DeepSeek.
const (
	ProviderDeepSeek     = "deepseek"
	ProviderOpenAI       = "openai"
	ProviderOpenAICompat = "openai-compat"
	ProviderAnthropic    = "anthropic"
)

// validProviders is the set of explicit (non-empty) provider ids NewProvider
// accepts. Defined next to the switch below so the two can't drift, and reused
// by IsValidProvider so the VT admin validates against this single source.
var validProviders = map[string]bool{
	ProviderDeepSeek:     true,
	ProviderOpenAI:       true,
	ProviderOpenAICompat: true,
	ProviderAnthropic:    true,
}

// IsValidProvider reports whether name is an explicit provider id that
// NewProvider accepts (case-insensitive, matching NewProvider). The empty
// default is intentionally excluded — callers validating a user-entered value
// should treat "" as "unset", not as a valid provider.
func IsValidProvider(name string) bool {
	return validProviders[strings.ToLower(name)]
}

// DefaultCompactAt returns the history-compaction threshold suited to a
// provider's context window. Anthropic's 1M-token models defer compaction
// nearly to the end of a review — compacting mid-run rewrites the whole prompt
// cache; other providers keep the conservative Options default (returned 0 means
// "use DefaultOptions"). Lives next to NewProvider so
// provider-capability knowledge stays in one place.
func DefaultCompactAt(provider string) int {
	if strings.EqualFold(provider, ProviderAnthropic) {
		return CompactAtLargeContext
	}
	return 0
}

// ProviderConfig selects and configures an LLM backend.
type ProviderConfig struct {
	Provider    string // "deepseek" (default) | "openai" | "openai-compat" | "anthropic"
	Model       string
	BaseURL     string
	APIKey      string
	Temperature float32
	Pricing     agentkit.Price // optional override; falls back to agentkit's table at the start of the run
}

// NewProvider builds an LLMProvider from cfg.
func NewProvider(cfg ProviderConfig) (LLMProvider, error) {
	pricing := cfg.Pricing
	if pricing == (agentkit.Price{}) {
		// Priced at run start: DeepSeek's peak/off-peak rate is picked once, so a
		// run straddling a window boundary is billed at its starting rate.
		// A model agentkit has no price for keeps the zero one: its cost is unknown.
		pricing, _ = agentkit.PriceAt(cfg.Model, time.Now())
	}
	oc := OpenAIConfig{APIKey: cfg.APIKey, BaseURL: cfg.BaseURL, Model: cfg.Model, Pricing: pricing, Temperature: cfg.Temperature}
	provider := strings.ToLower(cfg.Provider)
	switch provider {
	case "", ProviderDeepSeek:
		oc.BaseURL = cmp.Or(oc.BaseURL, "https://api.deepseek.com")
		oc.MaxTokens, oc.PassEffort = deepseekMaxTokens, true
		return NewOpenAIProvider(oc)
	case ProviderOpenAI, ProviderOpenAICompat:
		// OpenAI itself goes through the Responses API: GPT-6 tool use with
		// reasoning needs it, and chat completions rejects max_tokens on gpt-5+.
		// A custom base URL (Azure, LiteLLM and other proxies) may only speak
		// chat completions, so it keeps that protocol, like openai-compat, and
		// gets no effort (SendsEffort).
		if provider == ProviderOpenAI && isOpenAIEndpoint(cfg.BaseURL) {
			return NewResponsesProvider(oc)
		}
		return NewOpenAIProvider(oc)
	case ProviderAnthropic:
		// effort flows through Request.Effort (from DirectRunner.Effort).
		return NewAnthropicProvider(AnthropicConfig{APIKey: cfg.APIKey, BaseURL: cfg.BaseURL, Model: cfg.Model, Pricing: pricing})
	default:
		return nil, fmt.Errorf("unknown provider %q", cfg.Provider)
	}
}

// SendsEffort reports whether the provider NewProvider builds for these settings
// passes a reasoning effort on: an OpenAI-compatible endpoint may reject the
// field, and OpenAI behind a proxy is one.
func SendsEffort(provider, baseURL string) bool {
	switch strings.ToLower(provider) {
	case ProviderOpenAICompat:
		return false
	case ProviderOpenAI:
		return isOpenAIEndpoint(baseURL)
	}
	return true
}

// isOpenAIEndpoint reports whether baseURL is OpenAI's own API (the default when
// empty) rather than a proxy that may not implement the Responses API.
func isOpenAIEndpoint(baseURL string) bool {
	if baseURL == "" {
		return true
	}
	u, err := url.Parse(baseURL)
	return err == nil && strings.EqualFold(u.Hostname(), "api.openai.com")
}

// deepseekMaxTokens is the DeepSeek per-response output cap. Thinking tokens
// count against max_tokens, and the API's own defaults are 64K in thinking mode
// and 128K at reasoning_effort "max" — the shared 8K default would cut reasoning.
const deepseekMaxTokens = 128 * 1024
