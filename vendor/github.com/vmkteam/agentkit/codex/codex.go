package codex

import (
	"fmt"

	"github.com/vmkteam/agentkit/internal/parse"
)

// Bin is the name of the Codex binary.
const Bin = "codex"

// InstallHint is how to install Codex or update it.
const InstallHint = "npm install -g @openai/codex"

// KeyEnv is the variable codex exec takes an API key from, over its login.
// OPENAI_API_KEY is not read there: a run with only that fails with 401
// "Missing bearer".
const KeyEnv = "CODEX_API_KEY"

const (
	// MinVersion is the oldest release this package reads right: the flags of
	// isolation and the cache-write and reasoning counts of turn.completed.
	MinVersion = "0.175.0"
	// TestedVersion is the newest release with recorded outputs in codextest.
	TestedVersion = "0.180.0"
)

// ParseVersion reads the version from the output of codex --version:
// "codex-cli 0.180.0".
func ParseVersion(out string) (string, error) {
	v, err := parse.Version(out)
	if err != nil {
		return "", fmt.Errorf("codex: %w", err)
	}

	return v, nil
}

// Efforts are the reasoning efforts of the tested release, lowest first: the
// union over its models — a model may stop short of ultra.
func Efforts() []string {
	return []string{"low", "medium", "high", "xhigh", "max", "ultra"}
}
