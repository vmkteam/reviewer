package opencode

import (
	"path/filepath"
	"strings"
)

// PasswordEnv is the variable that gives a client of the service its
// password: the TUI with Server, and the service itself, which makes a
// password of its own without it.
const PasswordEnv = "OPENCODE_PASSWORD"

// TUI is opencode on a person's terminal: a client of the service, as a
// consumer on the service is, so the two see the same session. Args are its
// arguments; the caller starts the process where the person is. Without
// Server the TUI goes to the service of its environment — by the file of
// ServiceFile — and starts one of its own version when none answers.
type TUI struct {
	// Session is the session to open, with its directory and history. An id
	// the service has not is a new session with that id, in Dir.
	Session string
	// Server is the URL of a service, its password in PasswordEnv.
	Server string
	// Dir is the directory of the TUI: of a new session and of a session
	// list; a session opened keeps its own.
	Dir string
	// Prompt is the text of the person's first message. With Session it
	// waits in the input for the person to send it; without, the TUI sends
	// it in a new session.
	Prompt string
	// Extra are more arguments as they are, after those above: kept of
	// OnService. No prompt among them: opencode fails on a second one.
	Extra []string
}

// The flags of the TUI of opencode 2.5.1 named more than once.
const (
	flagServer   = "--server"
	flagSession  = "--session"
	flagPrompt   = "--prompt"
	flagLogLevel = "--log-level"
)

// Args are the arguments of opencode for the TUI. A flag and its value are
// one argument, --session=ID: a value that starts with "-" stays a value.
// Dir goes last, after --: one that starts with "-" stays a directory.
func (t TUI) Args() []string {
	var args []string
	for _, f := range []struct{ flag, value string }{
		{flagServer, t.Server},
		{flagSession, t.Session},
		{flagPrompt, t.Prompt},
	} {
		if f.value != "" {
			args = append(args, f.flag+"="+f.value)
		}
	}
	args = append(args, t.Extra...)
	if t.Dir != "" {
		args = append(args, "--", t.Dir)
	}

	return args
}

// takesValue tells a flag of opencode 2.5.1 that takes a value.
func takesValue(name string) bool {
	switch name {
	case flagServer, flagSession, "-s", flagPrompt, "-p", flagLogLevel, "--completions":
		return true
	}

	return false
}

// OnService splits args a person gave the TUI of opencode 2.5.1. Its parser
// fails on what it does not know, so a flag kept blindly would not start the
// TUI at all: kept — --log-level with its value and --print-logs, which go to
// TUI.Extra; prompt — the value of --prompt or -p, which goes to TUI.Prompt;
// dropped — the rest. Dropped are the flags that take the TUI off the session
// or the service — --standalone, --server, --session, -s, --continue, -c, and
// --auto, which would approve what the rules and the guard ask the person
// about — with their values; the directory, an argument that is no flag, and
// all after --; and what would fail the TUI: a flag it does not know, short
// flags run together (-sID is -s -I -D to it), a second prompt, a flag
// without its value. A value is joined, --session=x, or the next argument
// unless it starts with "-": opencode takes no such value.
func OnService(args []string) (kept, dropped []string, prompt string) {
	promptGiven := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			return kept, append(dropped, args[i:]...), prompt
		}
		name, value, joined := strings.Cut(a, "=")
		n := 1 // the flag and its value, if it is the next argument
		if !joined && takesValue(name) && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
			value, joined, n = args[i+1], true, 2
		}
		switch {
		case (name == flagPrompt || name == "-p") && joined && !promptGiven:
			prompt, promptGiven = value, true
		case name == flagLogLevel && joined, name == "--print-logs" && !joined:
			kept = append(kept, args[i:i+n]...)
		default:
			dropped = append(dropped, args[i:i+n]...)
		}
		i += n - 1
	}

	return kept, dropped, prompt
}

// SkillDir is the directory of a project's skills, one subdirectory each.
// opencode 2.5.1 reads the skills of a directory from .opencode/skills — and
// .opencode/skill, the old name —, the config's skills of the user
// (UserSkillDir), .agents/skills of the project and of the user, then
// .claude/skills of the project and of the user; of skills of one name, the
// first in this order wins. OPENCODE_DISABLE_CLAUDE_CODE takes off the
// .claude ones.
func SkillDir(project string) string {
	return filepath.Join(project, ".opencode", "skills")
}

// UserSkillDir is the directory of the user's own skills in the environment
// env — KEY=VALUE, nil for this process's: opencode/skills under
// XDG_CONFIG_HOME, or under ~/.config without one. They lose to the skills of
// a project's .opencode, SkillDir and its old name, and win over the rest.
func UserSkillDir(env []string) (string, error) {
	config, err := xdgDir(env, "XDG_CONFIG_HOME", ".config")
	if err != nil {
		return "", err
	}

	return filepath.Join(config, "opencode", "skills"), nil
}
