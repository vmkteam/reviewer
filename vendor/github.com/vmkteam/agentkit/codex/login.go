package codex

import "strings"

// LoginStatusArgs are the arguments that tell whether Codex is logged in: exit 0
// with a login, 1 without. How it is logged in Codex says on stderr only —
// "Logged in using ChatGPT", "API key configured" — which an Executor keeps
// for a failure alone. A key in KeyEnv, which exec runs with, it does not
// count.
func LoginStatusArgs() []string {
	return []string{"login", "status"}
}

// NotLoggedIn reports whether the stderr of the failed command of
// LoginStatusArgs says there is no login, and not that the command itself failed.
func NotLoggedIn(stderr string) bool {
	return strings.Contains(stderr, "Not logged in")
}
