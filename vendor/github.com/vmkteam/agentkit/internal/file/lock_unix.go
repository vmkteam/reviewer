//go:build unix

package file

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"syscall"
	"time"
)

// lockPoll is how often Lock tries a lock held by another: flock has no wait
// a context can cut.
const lockPoll = 20 * time.Millisecond

const nonblock = syscall.O_NONBLOCK

// Lock takes the exclusive lock of the file at path, creating it, and holds it
// until unlock: one holder at a time across processes, and across goroutines
// too — the lock belongs to an open file, and each Lock opens its own. It
// waits for the lock until ctx is done. The lock goes with the process that
// holds it, killed or not; the file stays, since removing it would let a
// second holder lock a file a third no longer sees.
func Lock(ctx context.Context, path string) (unlock func(), err error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	tick := time.NewTicker(lockPoll)
	defer tick.Stop()
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) //nolint:gosec // a descriptor fits an int
		if err == nil {
			return func() { _ = f.Close() }, nil // the close releases the lock
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			_ = f.Close()

			return nil, &fs.PathError{Op: "flock", Path: path, Err: err}
		}
		select {
		case <-ctx.Done():
			_ = f.Close()

			return nil, ctx.Err()
		case <-tick.C:
		}
	}
}
