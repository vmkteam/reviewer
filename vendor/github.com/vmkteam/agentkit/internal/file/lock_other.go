//go:build !unix

package file

import "context"

const nonblock = 0

// Lock locks nothing: the locks of files here (LockFileEx) are not in the
// standard library. Two holders at once are possible.
func Lock(ctx context.Context, _ string) (unlock func(), err error) {
	if err = ctx.Err(); err != nil {
		return nil, err
	}

	return func() {}, nil
}
