package runner

import (
	"os"
	"path/filepath"
)

// opencodeProjectConfig lists the entries opencode loads from the working dir
// and its ancestors up to the git root. In a reviewed MR checkout they are
// attacker-controlled and execute code with the job's secrets: .opencode/
// holds plugin/*.ts and a package.json that opencode npm-installs,
// opencode.json(c) declares plugins, MCP commands, formatters and LSP servers.
// agentkit's isolation turns the project config off, but through variables
// opencode has renamed before: refusing such a checkout holds whatever the
// release.
var opencodeProjectConfig = []string{".opencode", "opencode.json", "opencode.jsonc"}

// findOpenCodeProjectConfig returns the first opencodeProjectConfig entry found
// in dir or its ancestors up to the enclosing git root (where opencode stops
// looking), or "" if there is none.
func findOpenCodeProjectConfig(dir string) (string, error) {
	cur, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	for {
		for _, name := range opencodeProjectConfig {
			if p := filepath.Join(cur, name); pathExists(p) {
				return p, nil
			}
		}
		// .git is a dir in a clone and a file in a linked worktree.
		if pathExists(filepath.Join(cur, ".git")) {
			return "", nil
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return "", nil
		}
		cur = parent
	}
}

func pathExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}
