package runner

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFindOpenCodeProjectConfig(t *testing.T) {
	// outer/.opencode sits above the git root: opencode stops before it.
	outer := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(outer, ".opencode"), 0o755))
	repo := filepath.Join(outer, "repo")
	sub := filepath.Join(repo, "pkg")
	require.NoError(t, os.MkdirAll(filepath.Join(repo, ".git"), 0o755))
	require.NoError(t, os.MkdirAll(sub, 0o755))

	t.Run("clean checkout", func(t *testing.T) {
		p, err := findOpenCodeProjectConfig(sub)
		require.NoError(t, err)
		assert.Empty(t, p)
	})

	for _, name := range opencodeProjectConfig {
		t.Run(name, func(t *testing.T) {
			p := filepath.Join(repo, name)
			if name == ".opencode" {
				require.NoError(t, os.Mkdir(p, 0o755))
			} else {
				require.NoError(t, os.WriteFile(p, []byte("{}"), 0o644))
			}
			t.Cleanup(func() { _ = os.RemoveAll(p) })

			got, err := findOpenCodeProjectConfig(sub)
			require.NoError(t, err)
			assert.Equal(t, p, got, "found from a subdir up to the git root")
		})
	}

	t.Run("linked worktree root", func(t *testing.T) {
		wt := filepath.Join(outer, "wt")
		require.NoError(t, os.Mkdir(wt, 0o755))
		require.NoError(t, os.WriteFile(filepath.Join(wt, ".git"), []byte("gitdir: /x/.git/worktrees/wt\n"), 0o644))

		p, err := findOpenCodeProjectConfig(wt)
		require.NoError(t, err)
		assert.Empty(t, p, "a .git file ends the walk like a .git dir")
	})
}
