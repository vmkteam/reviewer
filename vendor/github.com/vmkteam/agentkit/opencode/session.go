package opencode

// SessionVars are the variables opencode 2.5.1 sets for the commands of the
// model: of its session and the marks of an agent, AGENT=1 of any name among
// them. A process started from a snapshot of such an environment would pass
// for the session, so a snapshot drops them.
func SessionVars() []string {
	return []string{
		"AGENT",
		"AI_AGENT",
		"OPENCODE",
		"OPENCODE_SESSION_ID",
		"OPENCODE_TERMINAL",
	}
}
