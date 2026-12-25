package claude

import (
	"slices"
	"strings"
)

// TUI is Claude Code on a person's terminal: the interactive session, not -p.
// Args are its arguments; the caller starts the process where the person is.
type TUI struct {
	Name       string // --name: the display name of the session
	Background bool   // --bg: start the session in the background
	// PermissionMode is --permission-mode: default, acceptEdits, plan, auto,
	// dontAsk, bypassPermissions; empty is the settings'.
	PermissionMode string
	Session        string // --resume: a session to continue; wins over Continue
	Continue       bool   // --continue: the latest session of the directory
	// Extra are more arguments as they are, after those above.
	Extra []string
	// Prompt is the first message, after --: a prompt that starts with "-"
	// stays a prompt.
	Prompt string
}

// Args are the arguments of claude for the session. A flag and its value are
// one argument, as in Exec: a list flag takes the arguments after it.
func (t TUI) Args() []string {
	var args []string
	if t.Background {
		args = append(args, "--bg")
	}
	if t.PermissionMode != "" {
		args = append(args, "--permission-mode="+t.PermissionMode)
	}
	if t.Name != "" {
		args = append(args, "--name="+t.Name)
	}
	switch {
	case t.Session != "":
		args = append(args, "--resume="+t.Session)
	case t.Continue:
		args = append(args, "--continue")
	}
	args = append(args, t.Extra...)
	if t.Prompt != "" {
		args = append(args, "--", t.Prompt)
	}

	return args
}

// WithoutResume is args without the flags of Claude Code 2.1.358 that
// continue a session: -c, --continue and --fork-session; -r, --resume,
// --from-pr and --teleport with the value they may have; --session-id,
// --resume-session-at and --rewind-files with theirs — the last two need
// --resume. A value may be joined, as --resume=id or -rid, and -c may be in a
// group of short flags, as -cw. The value of another flag stays, whatever it
// starts with: --append-system-prompt "-c is a flag". The arguments after --
// stay. A session started again from a person's arguments must not pick up
// the one they came from.
func WithoutResume(args []string) []string {
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		name, _, joined := strings.Cut(a, "=")
		optional := false // a flag dropped takes the next argument if it is a value
		switch {
		case a == "--":
			return append(out, args[i:]...)
		case a == "--continue" || a == "--fork-session":
		case name == "--resume" || name == "--from-pr" || name == "--teleport":
			optional = !joined
		case name == "--session-id" || name == "--resume-session-at" || name == "--rewind-files":
			if !joined {
				i++
			}
		case slices.Contains(longWithValue, a) && i+1 < len(args):
			out = append(out, a, args[i+1])
			i++
		case isShortGroup(a):
			var kept string
			kept, optional = withoutResumeShort(a)
			if kept != "" {
				out = append(out, kept)
			}
		default:
			out = append(out, a)
		}
		// Claude Code takes an optional value unless the next argument is a
		// flag; a lone "-" is a value.
		if optional && i+1 < len(args) && (args[i+1] == "-" || !strings.HasPrefix(args[i+1], "-")) {
			i++
		}
	}

	return out
}

// longWithValue are the long flags of 2.1.358 for a session that always take
// the next argument, even one that starts with "-".
var longWithValue = []string{
	"--add-dir", "--agent", "--agents", "--allowed-tools", "--allowedTools", "--append-system-prompt",
	"--append-system-prompt-file", "--autocompact", "--betas", "--debug-file", "--disallowed-tools", "--disallowedTools", "--effort", "--environment",
	"--fallback-model", "--file", "--input-format", "--json-schema", "--max-budget-usd", "--max-turns", "--mcp-config",
	"--model", "--name", "--output-format", "--permission-mode", "--permission-prompt-tool", "--permission-prompts",
	"--plugin-dir", "--plugin-url", "--remote-control-session-name-prefix", "--setting-sources", "--settings", "--system-prompt", "--system-prompt-file",
	"--system-prompt-snapshot", "--tools",
}

// The short flags of 2.1.358: those that take a value besides -r — in a
// group, such a flag takes the rest of it — and those that take none.
const (
	shortWithValue = "dnw"
	shortAlone     = "chpv"
)

// isShortGroup tells a group of short flags, as -c, -rid or -cw, from another
// argument that starts with "-": "- Be brief" is a text.
func isShortGroup(a string) bool {
	group, ok := strings.CutPrefix(a, "-")
	if !ok || group == "" {
		return false
	}
	flags := strings.TrimLeft(group, shortAlone)

	return flags == "" || flags[0] == 'r' || strings.IndexByte(shortWithValue, flags[0]) >= 0
}

// withoutResumeShort is a group of short flags without -c and -r: what stays
// of it, empty for nothing, and whether -r ends the group and so may take
// the next argument.
func withoutResumeShort(group string) (string, bool) {
	kept, next := []byte{'-'}, false
group:
	for i := 1; i < len(group); i++ {
		switch c := group[i]; {
		case c == 'c':
		case c == 'r': // the rest of the group is its value
			next = i == len(group)-1

			break group
		case strings.IndexByte(shortWithValue, c) >= 0:
			kept = append(kept, group[i:]...)

			break group
		default:
			kept = append(kept, c)
		}
	}
	if len(kept) == 1 {
		return "", next
	}

	return string(kept), next
}
