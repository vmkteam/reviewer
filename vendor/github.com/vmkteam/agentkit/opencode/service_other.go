//go:build !unix

package opencode

// checkOwner takes any process for the user's: there is no signal 0 to ask
// with.
func checkOwner(int) error { return nil }
