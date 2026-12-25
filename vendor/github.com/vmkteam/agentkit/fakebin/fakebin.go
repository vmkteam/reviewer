// Package fakebin puts a fake harness binary first on PATH for a test: a shell
// script that plays back what a real harness printed — stdout, stderr and the
// exit code — and keeps what it was called with, so that a test runs the whole
// way a consumer does: a real process, its group, a cancel, the parser.
//
// The packages claudetest, codextest and opencodetest install one with the
// records of their harness, and On gives it another answer for a call: a
// continued run is "--resume" of claude, "resume" of codex, "--session" of
// opencode. Install is for a program of your own:
//
//	bin := fakebin.Install(t, "mytool", fakebin.Reply{Stdout: []byte("ok\n")}).
//		On("--version", fakebin.Reply{Stdout: []byte("1.0.0\n")})
//	// … the code under test runs mytool
//	bin.Last().Args
package fakebin

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/internal/proc"
)

// Reply is what the fake binary does when called.
type Reply struct {
	Stdout []byte
	Stderr []byte
	Exit   int
	// Hang keeps the process running after the output until it gets SIGTERM,
	// then it exits with Exit, or 143 for none: a turn cut by a cancel or a
	// timeout, ended the way the harness ends it — Claude Code with 143,
	// Codex with 1.
	Hang bool
}

// Call is one run of the fake binary.
type Call struct {
	Args  []string
	Stdin string
	Env   []string // KEY=VALUE as env printed it; a value with a newline is cut
	Dir   string   // the working directory, as pwd -P prints it
	PID   int      // of the fake: a test stops one left hanging by its own signal
}

// Bin is a fake binary installed by Install or InstallScript.
type Bin struct {
	t    testing.TB
	dir  string
	path string
	n    int            // replies added
	word map[string]int // the reply of a word
}

// header records a call in "$c": $d is the directory of the binary, $c of
// the call. Who uses it writes $c/stdin, then calls recorded. The record has
// the whole environment, secrets of the machine too: it is for this user only.
const header = `#!/bin/sh
d=@DIR@
mask=$(umask)
umask 077
mkdir -p "$d/calls"
i=0
while ! mkdir "$d/calls/$i" 2>/dev/null; do i=$((i+1)); done
c="$d/calls/$i"
n=0
for a in "$@"; do printf '%s' "$a" > "$c/arg.$n"; n=$((n+1)); done
env > "$c/env"
pwd -P > "$c/dir"
recorded() { echo $$ > "$c/pid.new"; mv "$c/pid.new" "$c/pid"; umask "$mask"; }
`

// script answers with the first reply whose word is in its arguments, or with
// the default reply 0. A call takes the next free number with mkdir, which is
// atomic, so calls keep their order. Each argument goes to a file of its own:
// arguments are JSON and prompts that may hold any byte but NUL. The pid is
// put there last, whole: a call is recorded once it is there. The replies are
// tried in the order they were added: 10 is after 9.
const script = header + `cat > "$c/stdin"
recorded
r="$d/reply/0"
i=1
while [ -f "$d/reply/$i/word" ]; do
	word=$(cat "$d/reply/$i/word")
	for a in "$@"; do
		case "$a" in
		"$word") r="$d/reply/$i"; break 2;;
		"$word="*) case "$word" in --*) r="$d/reply/$i"; break 2;; esac;;
		esac
	done
	i=$((i+1))
done
if [ -f "$r/hang" ]; then
	c=$(cat "$r/exit"); [ "$c" = 0 ] && c=143
	trap 'exit $c' TERM
fi
cat "$r/stdout"
cat "$r/stderr" >&2
if [ -f "$r/hang" ]; then
	while :; do sleep 1 & wait $!; done
fi
exit $(cat "$r/exit")
`

// Install writes a fake binary called name that answers with r, into a
// directory of its own put first on PATH for the rest of the test. It uses
// t.Setenv, so the test may not run in parallel. On a system without a POSIX
// shell the test is skipped.
func Install(t testing.TB, name string, r Reply) *Bin {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fakebin: a shell script needs a unix")
	}

	b := install(t, name, script)
	b.reply(0, r)
	b.n = 1

	return b
}

// InstallScript is Install of a binary that runs body, a shell script of its
// own, with its call recorded as Install's are, its stdin aside: a program
// on a terminal. In body $d is the directory of the binary — Dir — and $c
// that of the call.
func InstallScript(t testing.TB, name, body string) *Bin {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("fakebin: a shell script needs a unix")
	}

	return install(t, name, header+": > \"$c/stdin\"\nrecorded\n"+body)
}

func install(t testing.TB, name, text string) *Bin {
	t.Helper()
	dir := t.TempDir()
	b := &Bin{t: t, dir: dir, path: filepath.Join(dir, "bin", name), word: map[string]int{}}
	b.mkdir("bin")
	b.mkdir("calls")

	quoted := "'" + strings.ReplaceAll(dir, "'", `'\''`) + "'"
	b.write(b.path, []byte(strings.Replace(text, "@DIR@", quoted, 1)))
	if err := os.Chmod(b.path, 0o755); err != nil { //nolint:gosec // an executable for the test's own process
		t.Fatalf("fakebin: %v", err)
	}
	t.Setenv("PATH", filepath.Dir(b.path)+string(os.PathListSeparator)+os.Getenv("PATH"))

	return b
}

// Dir is the directory of the binary: what a script of InstallScript keeps
// its state in.
func (b *Bin) Dir() string { return b.dir }

// Write writes a file under Dir, its directories made.
func (b *Bin) Write(rel string, data []byte) {
	b.t.Helper()
	b.mkdir(filepath.Dir(rel))
	b.write(filepath.Join(b.dir, rel), data)
}

// On makes the binary answer with r when one of its arguments is word — for
// a second command of the same binary: "--version", "export" — or starts with
// it and "=", for a flag: "--resume" is --resume=<id> too. Of the words that
// match a call the one added first wins; a word added again has the new reply,
// from the next call on.
func (b *Bin) On(word string, r Reply) *Bin {
	b.t.Helper()
	n, ok := b.word[word]
	if !ok {
		n = b.n
		b.n++
		b.word[word] = n
	}
	b.write(filepath.Join(b.reply(n, r), "word"), []byte(word)) // last: a fake running now looks for it

	return b
}

// Path is the fake binary's path.
func (b *Bin) Path() string { return b.path }

// Calls are the runs of the binary so far, in order, up to the first one
// still being recorded: a test may ask while a fake that hangs is running.
func (b *Bin) Calls() []Call {
	b.t.Helper()
	var calls []Call
	for i := 0; ; i++ {
		dir := filepath.Join(b.dir, "calls", strconv.Itoa(i))
		data, err := os.ReadFile(filepath.Join(dir, "pid"))
		if err != nil {
			return calls
		}
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		calls = append(calls, Call{
			PID:   pid,
			Args:  b.args(dir),
			Stdin: string(b.read(filepath.Join(dir, "stdin"))),
			Env:   strings.Split(strings.TrimSuffix(string(b.read(filepath.Join(dir, "env"))), "\n"), "\n"),
			Dir:   strings.TrimSuffix(string(b.read(filepath.Join(dir, "dir"))), "\n"),
		})
	}
}

// Last is the last run of the binary; the test fails if there was none.
func (b *Bin) Last() Call {
	b.t.Helper()
	calls := b.Calls()
	if len(calls) == 0 {
		b.t.Fatalf("fakebin: %s was not called", filepath.Base(b.path))
	}

	return calls[len(calls)-1]
}

// Getenv is the value of key in the environment of the call, the last one as
// a process sees it.
func (c Call) Getenv(key string) (string, bool) {
	return proc.Getenv(c.Env, key)
}

func (b *Bin) args(dir string) []string {
	var args []string
	for i := 0; ; i++ {
		data, err := os.ReadFile(filepath.Join(dir, "arg."+strconv.Itoa(i)))
		if err != nil {
			return args
		}
		args = append(args, string(data))
	}
}

// reply writes reply number n and returns its directory: 0 is the default one.
func (b *Bin) reply(n int, r Reply) string {
	b.t.Helper()
	dir := b.mkdir(filepath.Join("reply", strconv.Itoa(n)))
	b.write(filepath.Join(dir, "stdout"), r.Stdout)
	b.write(filepath.Join(dir, "stderr"), r.Stderr)
	b.write(filepath.Join(dir, "exit"), []byte(strconv.Itoa(r.Exit)))
	hang := filepath.Join(dir, "hang")
	if r.Hang {
		b.write(hang, nil)
	} else if err := os.Remove(hang); err != nil && !errors.Is(err, fs.ErrNotExist) {
		b.t.Fatalf("fakebin: %v", err)
	}

	return dir
}

// mkdir makes the directory rel under Dir and returns its path.
func (b *Bin) mkdir(rel string) string {
	b.t.Helper()
	dir := filepath.Join(b.dir, rel)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		b.t.Fatalf("fakebin: %v", err)
	}

	return dir
}

func (b *Bin) write(path string, data []byte) {
	b.t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		b.t.Fatalf("fakebin: %v", err)
	}
}

func (b *Bin) read(path string) []byte {
	b.t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		b.t.Fatalf("fakebin: %v", err)
	}

	return data
}
