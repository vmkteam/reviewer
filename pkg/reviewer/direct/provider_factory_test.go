package direct

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vmkteam/agentkit"
)

func TestNewProviderPricing(t *testing.T) {
	price := func(cfg ProviderConfig) agentkit.Price {
		t.Helper()
		cfg.APIKey = "k"
		p, err := NewProvider(cfg)
		require.NoError(t, err)
		return p.Pricing()
	}

	want, ok := agentkit.PriceOf("claude-haiku-5-5")
	require.True(t, ok)
	require.Equal(t, want, price(ProviderConfig{Provider: ProviderAnthropic, Model: "claude-haiku-5-5"}))
	require.Positive(t, want.LongAbove, "its rate for long prompts comes along")

	require.Zero(t, price(ProviderConfig{Provider: ProviderAnthropic, Model: "claude-nonexistent-9"}), "no guess by the family")
	own := agentkit.Price{Input: 7}
	require.Equal(t, own, price(ProviderConfig{Provider: ProviderOpenAICompat, Model: "local", Pricing: own}))
}

func TestNewProviderUnknownAndAnthropic(t *testing.T) {
	// anthropic now builds a native provider.
	p, err := NewProvider(ProviderConfig{Provider: "anthropic", Model: "claude-opus-4-8", APIKey: "k"})
	require.NoError(t, err)
	require.Equal(t, "claude-opus-4-8", p.Model())

	_, err = NewProvider(ProviderConfig{Provider: "bogus", Model: "m", APIKey: "k"})
	require.ErrorContains(t, err, "unknown provider")
}

func TestNewProviderValidatesConfig(t *testing.T) {
	// deepseek with empty model -> error from the underlying openai provider.
	_, err := NewProvider(ProviderConfig{Provider: "deepseek", Model: "", APIKey: "k"})
	require.ErrorContains(t, err, "model is required")

	// Missing API key -> error.
	_, err = NewProvider(ProviderConfig{Provider: "deepseek", Model: "deepseek-chat", APIKey: ""})
	require.ErrorContains(t, err, "API key is required")
}
