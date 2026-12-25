//go:build unix

package codex

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// checkOwner is nil for a socket at path only this user, or root, could have
// put there: the socket and its directory are theirs, and nobody else may
// write to the directory — but for a sticky one, /tmp, where a file is
// replaced by its owner alone.
func checkOwner(path string) error {
	for _, p := range []string{path, filepath.Dir(path)} {
		info, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %w", ErrNoSocket, err)
		}
		if err != nil {
			return fmt.Errorf("codex: the socket: %w", err)
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok && st.Uid != 0 && int(st.Uid) != os.Geteuid() {
			return fmt.Errorf("%w: %s is of the user %d", ErrForeignSocket, p, st.Uid)
		}
		if info.IsDir() && info.Mode().Perm()&0o022 != 0 && info.Mode()&fs.ModeSticky == 0 {
			return fmt.Errorf("%w: others may write to %s", ErrForeignSocket, p)
		}
	}

	return nil
}
