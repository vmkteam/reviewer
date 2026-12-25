package claude

import (
	"fmt"

	"github.com/vmkteam/agentkit/internal/parse"
)

// Bin is the name of the Claude Code binary.
const Bin = "claude"

// InstallHint is how to install Claude Code or update it: its native
// installer.
const InstallHint = "curl -fsSL https://claude.ai/install.sh | bash"

// KeyEnv is the variable Claude Code takes an API key from, over its login.
const KeyEnv = "ANTHROPIC_API_KEY"

const (
	// MinVersion is the oldest release this package reads right: from 2.1.280
	// a continued session reports its cost as a whole, which the cost of a run
	// is taken back from.
	MinVersion = "2.1.280"
	// TestedVersion is the newest release with recorded outputs in claudetest.
	TestedVersion = "2.1.358"
)

// ParseVersion reads the version from the output of claude --version:
// "2.1.358 (Claude Code)".
func ParseVersion(out string) (string, error) {
	v, err := parse.Version(out)
	if err != nil {
		return "", fmt.Errorf("claude: %w", err)
	}

	return v, nil
}

// Efforts are the effort levels of the tested release, lowest first.
func Efforts() []string {
	return []string{"low", "medium", "high", "xhigh", "max"}
}
