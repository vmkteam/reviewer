package codex

import (
	"path/filepath"
	"strings"
)

// TUI is Codex on a person's terminal: the interactive session, not exec.
// Args are its arguments; the caller starts the process where the person is,
// with the CODEX_HOME of the daemon. With the shared daemon of that home
// running, the TUI works on it, so a consumer on the daemon sees the turns
// of the person in the thread they share.
type TUI struct {
	// Session is the thread to continue: codex resume. It looks for the
	// thread on disk, where one a client made with ThreadStart is not before
	// its first turn or Client.ThreadNameSet. A thread another client holds
	// on the daemon keeps its model, sandbox and approvals; those below are
	// for a new session or a thread no one holds.
	Session  string
	Model    string         // --model
	Sandbox  Sandbox        // --sandbox
	Approval ApprovalPolicy // --ask-for-approval
	Dir      string         // --cd: the working root of the agent
	// Extra are more arguments as they are, after those above: OnDaemon
	// takes off those that would take the TUI off the shared daemon.
	Extra []string
	// Prompt is the first message, after --: a prompt that starts with "-"
	// stays a prompt.
	Prompt string
}

// The flags of codex that take a value, named here once.
const (
	flagModel    = "--model"
	flagSandbox  = "--sandbox"
	flagApproval = "--ask-for-approval"
	flagDir      = "--cd"
	flagConfig   = "--config"
	flagProfile  = "--profile"
	flagImage    = "--image"
)

// Args are the arguments of codex for the session. A flag and its value are
// one argument, --model=M: a value that starts with "-" stays a value. The
// thread and the prompt go after --: one that starts with "-" stays one.
func (t TUI) Args() []string {
	var args []string
	if t.Session != "" {
		args = append(args, "resume")
	}
	for _, f := range []struct{ flag, value string }{
		{flagModel, t.Model},
		{flagSandbox, string(t.Sandbox)},
		{flagApproval, string(t.Approval)},
		{flagDir, t.Dir},
	} {
		if f.value != "" {
			args = append(args, f.flag+"="+f.value)
		}
	}
	args = append(args, t.Extra...)
	if t.Session == "" && t.Prompt == "" {
		return args
	}
	args = append(args, "--")
	if t.Session != "" {
		args = append(args, t.Session)
	}
	if t.Prompt != "" {
		args = append(args, t.Prompt)
	}

	return args
}

// flagOf tells a long flag of the TUI of Codex 0.180.0: whether it takes the
// TUI off the shared daemon, and whether it takes a value. Off the daemon
// the TUI runs a server of its own, which no consumer of the daemon sees: a
// config of the session (-c, --profile, --strict-config), a local provider
// (--oss), hooks run without trust, no daemon or another server (--remote,
// --cloud with its --env, which Codex refuses alone).
// A feature (--enable, --disable) the daemon has set otherwise makes the TUI
// ask the person whether to run without the daemon or to restart it with the
// feature, which would cut off its other clients.
func flagOf(long string) (off, value bool) {
	switch long {
	case flagConfig, flagProfile, "--enable", "--disable", "--local-provider", "--remote", "--remote-auth-token-env", "--env":
		return true, true
	case "--strict-config", "--oss", "--dangerously-bypass-hook-trust", "--no-daemon", "--cloud":
		return true, false
	case flagModel, flagSandbox, flagApproval, flagDir, "--add-dir", flagImage:
		return false, true
	}

	return false, false
}

// shortFlag is the long name of a short flag of 0.180.0, all of which take a
// value: in -mo3 or -m o3 the value is o3.
func shortFlag(c byte) string {
	switch c {
	case 'c':
		return flagConfig
	case 'p':
		return flagProfile
	case 'm':
		return flagModel
	case 's':
		return flagSandbox
	case 'a':
		return flagApproval
	case 'C':
		return flagDir
	case 'i':
		return flagImage
	}

	return ""
}

// OnDaemon splits args a person gave the TUI of Codex 0.180.0: kept — the
// flags that keep it on the shared daemon, with their values, which go to
// TUI.Extra; dropped — the flags that take it off, with their values; rest —
// the arguments that are no flags and all after --, without it: the words
// of a prompt, which go to TUI.Prompt, since Args puts Extra before its own
// --. Taken off: -c, --config, -p, --profile, --enable, --disable,
// --strict-config, --oss, --local-provider, --dangerously-bypass-hook-trust,
// --no-daemon, --remote, --remote-auth-token-env, --cloud and --env; a value
// may be joined, as --config=x or -cx. The model, the sandbox, approvals,
// --cd, --worktree, --approve-for-me and
// --dangerously-bypass-approvals-and-sandbox keep the TUI on the daemon.
// --image takes all the arguments after it up to a flag, as Codex does: a
// prompt after images goes after --. The environment may take the TUI off the
// daemon too — CODEX_EXEC_SERVER_URL, say: that is the caller's.
func OnDaemon(args []string) (kept, dropped, rest []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		var long string
		var joined bool
		switch {
		case a == "--":
			return kept, dropped, append(rest, args[i+1:]...)
		case strings.HasPrefix(a, "--"):
			long, _, joined = strings.Cut(a, "=")
		case len(a) > 1 && a[0] == '-':
			long, joined = shortFlag(a[1]), len(a) > 2
		default:
			rest = append(rest, a)

			continue
		}
		off, value := flagOf(long)
		n := 1 // the flag and its value, if it is the next argument; -- is never one
		if value && !joined && i+1 < len(args) && args[i+1] != "--" {
			n = 2
		}
		for n > 1 && long == flagImage && i+n < len(args) && !strings.HasPrefix(args[i+n], "-") {
			n++
		}
		if off {
			dropped = append(dropped, args[i:i+n]...)
		} else {
			kept = append(kept, args[i:i+n]...)
		}
		i += n - 1
	}

	return kept, dropped, rest
}

// SkillDir is the directory of a project's skills, one subdirectory each.
// Codex 0.180.0 reads .agents/skills, and .codex/skills, of each directory
// from the root of the repository down to that of the session, trusted or
// not.
func SkillDir(project string) string {
	return filepath.Join(project, ".agents", "skills")
}

// UserSkillDir is the directory of the user's skills in home, a CODEX_HOME:
// where Codex puts the skills it makes and installs. Codex reads
// ~/.agents/skills as well; its own skills are in .system here.
func UserSkillDir(home string) string {
	return filepath.Join(home, "skills")
}
