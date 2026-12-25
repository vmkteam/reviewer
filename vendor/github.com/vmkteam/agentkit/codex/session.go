package codex

// SessionVars are the variables Codex 0.175.0 sets for the commands of the
// model: of its thread, session, call, sandbox and release. A process started
// from a snapshot of such an environment would pass for the thread, so a
// snapshot drops them. PAGER, GIT_PAGER, GH_PAGER and NO_COLOR are set too,
// but the names are the user's as well: they are not here.
//
// CODEX_SESSION_ID is the thread at the root of the session — a subagent's
// command has the root's — and CODEX_THREAD_ID the thread of the command
// itself. codex resume takes a thread written to sessions: one that
// thread/start made is not there until thread/name/set writes it.
func SessionVars() []string {
	return []string{
		"CODEX_APPLY_PATCH_PRESERVE_LINE_ENDINGS",
		"CODEX_CI",
		"CODEX_SANDBOX",
		"CODEX_SANDBOX_NETWORK_DISABLED",
		"CODEX_SESSION_ID",
		"CODEX_THREAD_ID",
		"CODEX_TOOL_CALL_ID",
		"CODEX_VERSION",
	}
}
