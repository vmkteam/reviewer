//go:build !unix

package codex

// checkOwner does not tell the owner of a socket here.
func checkOwner(string) error { return nil }
