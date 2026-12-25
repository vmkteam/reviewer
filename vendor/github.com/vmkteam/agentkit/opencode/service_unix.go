//go:build unix

package opencode

import (
	"errors"
	"syscall"
)

// checkOwner tells whether pid is a live process of this user: errGone for
// none, errForeign for one that takes no signal — another user's by now, or a
// sandbox lets none be sent.
func checkOwner(pid int) error {
	if pid <= 0 {
		return errGone
	}
	switch err := syscall.Kill(pid, 0); {
	case err == nil:
		return nil
	case errors.Is(err, syscall.EPERM):
		return errForeign
	}

	return errGone
}
