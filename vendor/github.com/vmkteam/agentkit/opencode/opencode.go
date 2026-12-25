package opencode

import (
	"fmt"

	"github.com/vmkteam/agentkit/internal/parse"
)

// Bin is the name of the opencode binary.
const Bin = "opencode"

// InstallHint is how to install opencode or update it: its own installer,
// on macOS and Linux alike.
const InstallHint = "curl -fsSL https://opencode.ai/install | bash"

// standalone runs a private server for the command, with the environment of
// this process: without it the command goes to the background service if one
// is up — of whatever version, with the service's environment.
const standalone = "--standalone"

const (
	// MinVersion is the oldest release this package runs right. The service,
	// the plugin and the TUI are checked on 2.5.1 alone, and a one-shot run
	// takes the same floor: before 2.4.3 the working directory was PWD, not
	// the process's, and --dir was still there.
	MinVersion = "2.5.1"
	// TestedVersion is the newest release with recorded outputs in
	// opencodetest.
	TestedVersion = "2.5.1"
)

// ParseVersion reads the version from the output of opencode --version:
// "opencode v2.5.1".
func ParseVersion(out string) (string, error) {
	v, err := parse.Version(out)
	if err != nil {
		return "", fmt.Errorf("opencode: %w", err)
	}

	return v, nil
}

// Efforts are the variants opencode gives most models with reasoning, lowest
// first. A model has its own set: a variant it lacks fails before the call,
// as provider.no-route.
func Efforts() []string {
	return []string{"low", "medium", "high", "max"}
}
