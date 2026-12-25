package agentkit

import (
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/opencode"
)

// SessionVars are the variables the three harnesses set for their hooks and
// the commands of the model, of each harness's session and process — see
// claude.SessionVars, codex.SessionVars, opencode.SessionVars. Sorted, once
// each.
func SessionVars() []string {
	vars := slices.Concat(claude.SessionVars(), codex.SessionVars(), opencode.SessionVars())
	slices.Sort(vars)

	return slices.Compact(vars)
}

// WithoutSessionEnv is env without SessionVars: what a snapshot of the
// environment of a hook or a command of the model keeps to start a process
// later — a harness among them — that must not pass for the session or take
// its messaging token. The user's settings, a key, CLAUDE_CONFIG_DIR stay.
func WithoutSessionEnv(env []string) []string {
	vars := SessionVars()

	return slices.DeleteFunc(slices.Clone(env), func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		_, found := slices.BinarySearch(vars, k)

		return found
	})
}
