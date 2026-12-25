package opencode

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/proc"
)

// The instruction files opencode 2.5.1 reads in a directory: AGENTS.md, or
// CLAUDE.md without it.
const (
	InstructionFile       = "AGENTS.md"
	ClaudeInstructionFile = "CLAUDE.md"
)

// The switches of opencode 2.5.1 that take files of the project off when
// one of them is 1 or true: projectSwitches all of them and the rest of the
// config of the project, as Exec does under Isolated and ReadOnly, the name
// 2.5.1 reads and the older one; claudeSwitches CLAUDE.md, the first of them
// the skills of .claude too, as Exec does under Isolated.
var (
	projectSwitches = []string{"OPENCODE_CONFIG_PROJECT_DISABLE", "OPENCODE_DISABLE_PROJECT_CONFIG"}
	claudeSwitches  = []string{"OPENCODE_DISABLE_CLAUDE_CODE", "OPENCODE_DISABLE_CLAUDE_CODE_PROMPT"}
)

// on reports whether one of keys is 1 or true, in any case, in env.
func on(env, keys []string) bool {
	return slices.ContainsFunc(keys, func(key string) bool {
		v, _ := proc.Getenv(env, key)

		return v == "1" || strings.EqualFold(v, "true")
	})
}

// InstructionFiles are the instruction files of the project opencode 2.5.1
// reads for a session in dir, the root first: of each directory from the
// root of its git checkout — dir alone outside git — down to dir,
// InstructionFile, or ClaudeInstructionFile without it. In the environment
// env — KEY=VALUE, nil for this process's — a switch set to 1 or true, in
// any case, takes files off: OPENCODE_CONFIG_PROJECT_DISABLE or
// OPENCODE_DISABLE_PROJECT_CONFIG all of them, as Exec sets under Isolated
// and ReadOnly, and
// OPENCODE_DISABLE_CLAUDE_CODE or OPENCODE_DISABLE_CLAUDE_CODE_PROMPT
// CLAUDE.md. Links in dir are resolved, as in the working directory of
// opencode. The instructions of the user, opencode/AGENTS.md of its
// config directory or ~/.claude/CLAUDE.md without it, and the instructions
// of the config are not among them.
func InstructionFiles(dir string, env []string) ([]string, error) {
	if env == nil {
		env = os.Environ()
	}
	// opencode walks its working directory, which is the real path.
	dir, err := file.Real(dir)
	if err != nil {
		return nil, fmt.Errorf("opencode: %w", err)
	}
	if on(env, projectSwitches) {
		return nil, nil
	}
	names := []string{InstructionFile, ClaudeInstructionFile}
	if on(env, claudeSwitches) {
		names = names[:1]
	}
	root, ok := file.GitRoot(dir)
	if !ok {
		root = dir
	}

	return file.FirstOf(dir, root, names), nil
}
