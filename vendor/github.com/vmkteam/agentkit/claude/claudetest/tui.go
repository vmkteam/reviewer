package claudetest

import (
	"bytes"
	"fmt"
	"path"
	"regexp"
	"strconv"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/fakebin"
)

// TUITurn is what the fake TUI does with a prompt once it wrote the prompt's
// line into the transcript.
type TUITurn struct {
	// Lines are lines of a transcript to write after the prompt's: the rest
	// of a recorded turn. The session id in them becomes the session's.
	Lines []byte
	// Hang waits for Escape after the lines, then writes the line of an
	// interrupt.
	Hang bool
	// Exit ends the TUI with the code after the lines; zero keeps it on.
	Exit int
	// Ignore leaves the prompt in the input line: the transcript gets
	// nothing, as from a TUI that did not take it.
	Ignore bool
	// Queued takes the prompt into a turn that goes already — a background
	// task woke the agent: the prompt waits in the queue for QueuedFor, its
	// line is the attachment of a queued prompt, and Lines are the rest of
	// that turn.
	Queued    bool
	QueuedFor time.Duration
}

// TUI is a fake Claude Code on a terminal, for a test of a turn in a tmux
// window: it draws the last prompt, the input line with what is in it and
// the footer of the permission mode, takes a bracketed paste, Enter, and
// Ctrl-C, which clears the input line, and writes the transcript where Claude
// Code would — <config>/projects/<the directory as a name>/<session>.jsonl,
// the session of --session-id or --resume: lines of its state, the prompt,
// the turn, and a line of its state after it. A --resume without the
// transcript exits, as Claude Code does.
type TUI struct {
	// Turns are what it does with each prompt, in order; past the last, the
	// last again.
	Turns []TUITurn
	// AskTrust asks whether to trust the directory, until a yes for it. The
	// menu starts on "No, exit"; Enter there exits.
	AskTrust bool
	// Dialog is a screen to draw at the start in place of the input line,
	// until Enter answers it: a question the code under test does not know.
	Dialog string
	// DropEnters drops the first Enters, as a TUI does before it is ready.
	DropEnters int
}

// InstallTUI puts the fake TUI first on PATH as claude for the rest of the
// test; its calls are recorded as Install's. CLAUDE_CONFIG_DIR is a directory
// of the test's own from then on, or the transcripts would go into the
// ~/.claude of whoever runs it: a test that wants another one sets it after,
// or in the environment of the turn. A directory name is made of the path as
// Claude Code makes it for an ASCII path under 200 characters. The test may
// not run in parallel: the variables are set with t.Setenv.
func InstallTUI(t testing.TB, tui TUI) *Fake {
	t.Helper()
	b := fakebin.InstallScript(t, "claude", tuiScript)
	t.Setenv("CLAUDE_CONFIG_DIR", t.TempDir())
	for i, turn := range tui.Turns {
		dir := path.Join("turn", strconv.Itoa(i+1))
		b.Write(path.Join(dir, "lines"), withSession(turn.Lines))
		if turn.Hang {
			b.Write(path.Join(dir, "hang"), nil)
		}
		if turn.Exit != 0 {
			b.Write(path.Join(dir, "exit"), []byte(strconv.Itoa(turn.Exit)))
		}
		if turn.Ignore {
			b.Write(path.Join(dir, "ignore"), nil)
		}
		if turn.Queued {
			b.Write(path.Join(dir, "queued"), []byte(strconv.FormatFloat(turn.QueuedFor.Seconds(), 'f', 3, 64)))
		}
	}
	b.Write("turns", []byte(strconv.Itoa(len(tui.Turns))))
	b.Write("drop-enters", []byte(strconv.Itoa(tui.DropEnters)))
	if tui.AskTrust {
		b.Write("ask-trust", nil)
	}
	if tui.Dialog != "" {
		b.Write("dialog", []byte(tui.Dialog))
	}

	return b
}

// RecordedTurn is a turn of a record of a live TUI — "interactive-ok" is
// transcript/interactive-ok.jsonl — for the fake: its lines after the prompt.
func RecordedTurn(name string) (TUITurn, error) {
	data, err := ReadFile("transcript/" + name + ".jsonl")
	if err != nil {
		return TUITurn{}, err
	}
	_, rest, ok := bytes.Cut(data, []byte(`"turnOrigin":"human"`))
	if !ok {
		return TUITurn{}, fmt.Errorf("claudetest: %s: no prompt", name)
	}
	_, rest, _ = bytes.Cut(rest, []byte("\n"))

	return TUITurn{Lines: rest}, nil
}

var sessionRe = regexp.MustCompile(`"sessionId":"([^"]+)"`)

// withSession puts the placeholder the script replaces for the session id of
// the lines.
func withSession(lines []byte) []byte {
	m := sessionRe.FindSubmatch(lines)
	if m == nil {
		return lines
	}

	return bytes.ReplaceAll(lines, m[1], []byte("@SESSION@"))
}

// tuiScript is the fake TUI after the header of fakebin: $d is its
// directory, $c that of the call. Keys come raw, what came at once read as
// hex: Enter is 0d, Escape 1b, Ctrl-C 03, a paste 1b5b3230307e …
// 1b5b3230317e, with the newlines of its text as CR. The input line is
// $c/prompt, the last prompt $c/last.
const tuiScript = `sid=
resume=
for a in "$@"; do
	case $a in
	--session-id=*) sid=${a#--session-id=} ;;
	--resume=*) sid=${a#--resume=}; resume=1 ;;
	esac
done
cwd=$(pwd -P)
project=$(printf '%s' "$cwd" | LC_ALL=C sed 's/[^a-zA-Z0-9]/-/g')
tdir="${CLAUDE_CONFIG_DIR:-$HOME/.claude}/projects/$project"
file="$tdir/$sid.jsonl"
if [ -n "$resume" ] && [ ! -f "$file" ]; then
	echo "No conversation found with session ID: $sid"
	exit 1
fi
stty -icanon -isig -echo -icrnl -ixon min 1 time 0

key() {
	dd bs=4096 count=1 2>/dev/null > "$c/in"
	od -An -tx1 "$c/in" | tr -d ' \n'
}
now() { date -u +%Y-%m-%dT%H:%M:%S.000Z; }
json() { sed -e 's/\\/\\\\/g' -e 's/"/\\"/g' | awk 'NR > 1 { printf "\\n" } { gsub(/\t/, "\\t"); printf "%s", $0 }'; }

if [ -f "$d/ask-trust" ] && ! grep -qxF "$cwd" "$d/trusted" 2>/dev/null; then
	yes=
	while :; do
		printf '\033[2J\033[H Do you trust the files in this folder?\n\n %s\n\n' "$cwd"
		if [ -n "$yes" ]; then
			printf ' ❯ 1. Yes, I trust this folder\n   2. No, exit\n'
		else
			printf '   1. Yes, I trust this folder\n ❯ 2. No, exit\n'
		fi
		case $(key) in
		1b5b41|1b5b42) if [ -n "$yes" ]; then yes=; else yes=1; fi ;;
		0d) [ -n "$yes" ] || exit 1; echo "$cwd" >> "$d/trusted"; break ;;
		esac
	done
fi

if [ -f "$d/dialog" ]; then
	printf '\033[2J\033[H'
	cat "$d/dialog"
	while [ "$(key)" != 0d ]; do :; done
	: > "$d/dialog-answered"
fi

draw() {
	printf '\033[2J\033[H fake Claude Code %s\n\n' "$sid"
	if [ -s "$c/last" ]; then printf '❯ '; cat "$c/last"; printf '\n\n'; fi
	printf '────────\n❯ '
	sed '2,$s/^/  /' "$c/prompt"
	printf '\n────────\n  ⏵⏵ bypass permissions on\n'
}

answer() {
	mkdir -p "$tdir"
	printf '{"type":"permission-mode","permissionMode":"bypassPermissions","sessionId":"%s"}\n{"type":"file-history-snapshot","messageId":"prompt-%s-%s","snapshot":{},"isSnapshotUpdate":false}\n' \
		"$sid" "$$" "$n" >> "$file"
	line='{"type":"user","message":{"role":"user","content":"%s"},"uuid":"prompt-%s-%s","sessionId":"%s","turnOrigin":"human","promptSource":"typed","timestamp":"%s","cwd":"%s"}\n'
	if [ -f "$1/queued" ]; then
		queue='{"type":"queue-operation","operation":"%s","content":"%s","sessionId":"%s","timestamp":"%s"}\n'
		printf "$queue" enqueue "$(json < "$c/prompt")" "$sid" "$(now)" >> "$file"
		sleep "$(cat "$1/queued")"
		printf "$queue" remove "$(json < "$c/prompt")" "$sid" "$(now)" >> "$file"
		line='{"type":"attachment","attachment":{"type":"queued_command","prompt":"%s","commandMode":"prompt","origin":{"kind":"human"}},"uuid":"prompt-%s-%s","sessionId":"%s","timestamp":"%s","cwd":"%s"}\n'
	fi
	printf "$line" "$(json < "$c/prompt")" "$$" "$n" "$sid" "$(now)" "$(printf '%s' "$cwd" | json)" >> "$file"
	[ -f "$1/lines" ] && sed "s/@SESSION@/$sid/g" "$1/lines" >> "$file"
	if [ -f "$1/hang" ]; then
		while [ "$(key)" != 1b ]; do :; done
		printf '{"type":"user","message":{"role":"user","content":[{"type":"text","text":"[Request interrupted by user]"}]},"sessionId":"%s","timestamp":"%s"}\n' \
			"$sid" "$(now)" >> "$file"
	fi
	if [ -f "$1/exit" ]; then
		echo "fake claude: exit $(cat "$1/exit")"
		exit "$(cat "$1/exit")"
	fi
	printf '{"type":"last-prompt","lastPrompt":"","sessionId":"%s"}\n' "$sid" >> "$file"
}

printf '\033[?2004h'
drops=$(cat "$d/drop-enters")
last=$(cat "$d/turns")
n=0
paste=
: > "$c/prompt"
draw
while :; do
	h=$(key)
	if [ -n "$paste" ] || [ "${h#1b5b3230307e}" != "$h" ]; then
		size=$(wc -c < "$c/in" | tr -d ' ')
		from=6
		[ -z "$paste" ] || from=0
		count=$((size - from))
		paste=1
		case $h in *1b5b3230317e) count=$((count - 6)); paste= ;; esac
		dd if="$c/in" bs=1 skip=$from count=$count 2>/dev/null | tr '\r' '\n' >> "$c/prompt"
		[ -n "$paste" ] || draw
		continue
	fi
	case $h in
	0d)
		if [ "$drops" -gt 0 ]; then drops=$((drops - 1)); continue; fi
		[ -s "$c/prompt" ] || continue
		n=$((n + 1))
		t=$n
		[ "$t" -le "$last" ] || t=$last
		[ -f "$d/turn/$t/ignore" ] && continue
		answer "$d/turn/$t"
		mv "$c/prompt" "$c/last"
		: > "$c/prompt"
		draw
		;;
	03) : > "$c/prompt"; draw ;;
	1b) ;;
	*) cat "$c/in" >> "$c/prompt" ;;
	esac
done
`
