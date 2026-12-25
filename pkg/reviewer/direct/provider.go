package direct

import (
	"context"

	"github.com/vmkteam/agentkit"
)

// LLMProvider is one backend (Anthropic native, DeepSeek/OpenAI-compatible, …).
// Complete runs a single round: the model sees the system prompt, history and
// tool set, and returns its reply (text + requested tool calls) plus the round's
// token usage.
type LLMProvider interface {
	Complete(ctx context.Context, req Request) (Response, error)
	Model() string
	// Pricing is the price of the model; the zero one when it is not known.
	Pricing() agentkit.Price
}
