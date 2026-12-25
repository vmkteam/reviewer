package claude

import (
	"strconv"

	"github.com/vmkteam/agentkit/internal/proc"
)

// Session is the session of Claude Code that a hook, a command of the model
// or a statusline runs in, as its environment tells.
type Session struct {
	ID         string // CLAUDE_CODE_SESSION_ID; a new one after /clear
	PID        int    // CLAUDE_PID: the process of Claude Code; 0 when not set
	ProjectDir string // CLAUDE_PROJECT_DIR: where the session started; hooks only
}

// SessionFromEnv reads the session out of env, a list of KEY=VALUE —
// os.Environ() in a hook. ok is false without a session id: the process does
// not run under Claude Code.
func SessionFromEnv(env []string) (Session, bool) {
	id, _ := proc.Getenv(env, "CLAUDE_CODE_SESSION_ID")
	if id == "" {
		return Session{}, false
	}
	s := Session{ID: id}
	if v, ok := proc.Getenv(env, "CLAUDE_PID"); ok {
		if pid, err := strconv.Atoi(v); err == nil && pid > 0 { // else not known
			s.PID = pid
		}
	}
	s.ProjectDir, _ = proc.Getenv(env, "CLAUDE_PROJECT_DIR")

	return s, true
}

// SessionVars are the variables Claude Code 2.1.358 sets for its hooks and
// the commands of the model: of its session and process, the token of its
// messaging and the marks of an agent. A process started from a snapshot of
// such an environment would pass for the session, and a harness started there
// would take the token, so a snapshot drops them. CLAUDE_CODE_BRIDGE_SESSION_ID
// (Remote Control) and CLAUDE_ENV_FILE (the hooks of SessionStart) are by the
// documentation. GIT_EDITOR=true is set too, but the name is the user's as
// well: it is not here.
func SessionVars() []string {
	return []string{
		"AI_AGENT",
		"CLAUDECODE",
		"CLAUDE_CODE_BRIDGE_SESSION_ID",
		"CLAUDE_CODE_CHILD_NOTES_DIR",
		"CLAUDE_CODE_CHILD_SESSION",
		"CLAUDE_CODE_ENTRYPOINT",
		"CLAUDE_CODE_EXECPATH",
		"CLAUDE_CODE_MESSAGING_SOCKET",
		"CLAUDE_CODE_MESSAGING_TOKEN",
		"CLAUDE_CODE_SESSION_ATTENDED",
		"CLAUDE_CODE_SESSION_ID",
		"CLAUDE_CODE_STARTER_READS_FOLDER_SETTINGS",
		"CLAUDE_EFFORT",
		"CLAUDE_ENV_FILE",
		"CLAUDE_PID",
		"CLAUDE_PROJECT_DIR",
	}
}
