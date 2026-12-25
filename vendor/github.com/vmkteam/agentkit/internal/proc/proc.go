// Package proc runs a harness process so that a cancel stops all of it: the
// harness and whatever it spawned in its process group — a shell tool, a test
// run, a dev server.
//
// os/exec alone does not do that. A cancelled context kills only the process
// it started, so the children stay running in the caller's process group, and
// a child that holds the output pipes keeps Wait waiting after the harness is
// gone. Here the process starts in a group of its own, a cancel sends SIGTERM
// to the group, and Run kills what is left of the group once the process ends.
// A process that starts a session of its own (setsid) leaves the group and is
// out of reach: it stops only if the harness stops it.
package proc

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// WaitDelay is how long a cancelled process gets between SIGTERM and SIGKILL,
// and how long a process that left the group may keep the output open after
// the run. SIGTERM and not SIGKILL first: a harness writes the rest of its
// transcript on SIGTERM, and a session cut mid-write cannot be resumed.
const WaitDelay = 5 * time.Second

// Command returns the command to run bin with args. Run starts it in a process
// group of its own; when ctx is done, the whole group gets SIGTERM, and the
// process gets SIGKILL WaitDelay later.
func Command(ctx context.Context, bin string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, bin, args...)
	setGroup(cmd)
	cmd.WaitDelay = WaitDelay

	return cmd
}

// Run runs cmd made by Command, kills whatever it left in its group, and
// returns once cmd.Stdout and cmd.Stderr have had all the output. The two are
// different writers, each written from a goroutine of its own.
//
// The output goes through pipes of Run's own, not ones os/exec makes: os/exec
// cuts its pipes WaitDelay after the process exits, so a consumer slower than
// that would lose the end of the output — the line with the cost — and a child
// that holds a pipe would keep a finished run waiting. Here the output is read
// as fast as it comes, into memory while the consumer lags — up to queueMax,
// then the process waits — and the group is killed as soon as the process
// exits; only a process that left the group can still hold a pipe, and it gets
// WaitDelay.
func Run(cmd *exec.Cmd) error { return RunThen(cmd, func() {}) }

// RunThen is Run that calls exited once the process has exited: a slow consumer
// may still have its output to take by then, and Run returns after that. A
// process that did not start has not exited.
func RunThen(cmd *exec.Cmd, exited func()) error { return run(cmd, queueMax, exited) }

// run is RunThen with limit bytes of the output waiting for a consumer at most.
func run(cmd *exec.Cmd, limit int, exited func()) error {
	stdout, err := newOutput(&cmd.Stdout, limit)
	if err != nil {
		return err
	}
	stderr, err := newOutput(&cmd.Stderr, limit)
	if err != nil {
		stdout.abandon()

		return err
	}
	if err = cmd.Start(); err != nil {
		stdout.abandon()
		stderr.abandon()

		return err
	}
	stdout.follow()
	stderr.follow()

	err = finish(cmd, cmd.Wait())
	exited()
	// For a process that left the group and holds a pipe, or both: a channel
	// closed, since a tick of time.After would be of one output only.
	late := make(chan struct{})
	defer time.AfterFunc(cmd.WaitDelay, func() { close(late) }).Stop()
	werr := stdout.finish(late)
	_ = stderr.finish(late)
	if err == nil {
		err = werr
	}

	return err
}

// finish kills what the process left in its group: the WaitDelay escalation of
// os/exec kills only the process itself. A child left holding stdin after cmd
// exited successfully is not an error of cmd.
func finish(cmd *exec.Cmd, err error) error {
	_ = killGroup(cmd)
	if errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}

	return err
}

// output is a pipe from a process to w. A nil one is an output os/exec takes
// as it is: none, or a file.
type output struct {
	w       io.Writer
	pr, pw  *os.File
	q       *queue
	read    chan struct{} // closed once the pipe is read to its end
	written chan error
}

// newOutput puts a pipe in the place of the writer w of a command.
func newOutput(w *io.Writer, limit int) (*output, error) {
	if _, isFile := (*w).(*os.File); *w == nil || isFile {
		return nil, nil //nolint:nilnil // no output to follow
	}
	pr, pw, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	o := &output{w: *w, pr: pr, pw: pw, q: newQueue(limit), read: make(chan struct{}), written: make(chan error, 1)}
	*w = pw

	return o, nil
}

// abandon closes the pipe of a command that did not start.
func (o *output) abandon() {
	if o != nil {
		_ = o.pw.Close()
		_ = o.pr.Close()
	}
}

// follow passes the output of the started process on.
func (o *output) follow() {
	if o == nil {
		return
	}
	_ = o.pw.Close() // the process has its own copy
	go func() {
		_, _ = io.Copy(o.q, o.pr)
		o.q.close()
		close(o.read)
	}()
	go func() { o.written <- o.q.drain(o.w) }()
}

// finish waits until the consumer has had all the output of the process, which
// exited: whoever still holds the pipe has until late.
func (o *output) finish(late <-chan struct{}) error {
	if o == nil {
		return nil
	}
	o.q.unlimit() // what is left is what the pipe holds
	select {
	case <-o.read:
	case <-late:
	}
	_ = o.pr.Close()
	<-o.read

	return <-o.written
}

// queueMax is how much output waits in memory for a slow consumer: a process
// that writes without end must not take all of it.
const queueMax = 64 << 20

// queue passes the output from the reader of the pipe to its consumer: what
// the consumer has not taken yet stays in memory, and the reader waits only
// while that is over limit.
type queue struct {
	mu     sync.Mutex
	moved  *sync.Cond // buf, or what waits on it, changed
	buf    []byte
	limit  int // zero is none
	closed bool
	broken bool // the consumer failed: the rest is dropped
}

func newQueue(limit int) *queue {
	q := &queue{limit: limit}
	q.moved = sync.NewCond(&q.mu)

	return q
}

func (q *queue) Write(p []byte) (int, error) {
	q.mu.Lock()
	defer q.mu.Unlock()

	for !q.broken && q.limit > 0 && len(q.buf) >= q.limit {
		q.moved.Wait()
	}
	if !q.broken {
		q.buf = append(q.buf, p...)
	}
	q.moved.Broadcast()

	return len(p), nil
}

func (q *queue) close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.moved.Broadcast()
}

// unlimit lets the reader go on whatever waits for the consumer.
func (q *queue) unlimit() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.limit = 0
	q.moved.Broadcast()
}

// drain writes the output to w until the queue is closed and empty. The two
// buffers take turns, so a long run does not allocate on every chunk.
func (q *queue) drain(w io.Writer) error {
	var chunk []byte
	for {
		q.mu.Lock()
		for len(q.buf) == 0 && !q.closed {
			q.moved.Wait()
		}
		chunk, q.buf = q.buf, chunk[:0]
		q.moved.Broadcast()
		q.mu.Unlock()

		if len(chunk) == 0 {
			return nil
		}
		if _, err := w.Write(chunk); err != nil {
			q.mu.Lock()
			q.broken, q.buf = true, nil
			q.moved.Broadcast()
			q.mu.Unlock()

			return err
		}
	}
}

// Getenv is the value of key in env, a list of KEY=VALUE: the last one, as
// os/exec and the process take it.
func Getenv(env []string, key string) (string, bool) {
	for _, kv := range slices.Backward(env) {
		if k, v, ok := strings.Cut(kv, "="); ok && k == key {
			return v, true
		}
	}

	return "", false
}

// Find finds bin in the PATH of env, the environment its process will get.
func Find(env []string, bin string) (string, error) {
	path, _ := Getenv(env, "PATH")

	return LookPath(bin, path)
}

// Dir is the directory of a harness in env, nil for this process's: the
// variable key, else underHome in the home directory — HOME of env, or this
// user's without one.
func Dir(env []string, key, underHome string) (string, error) {
	if env == nil {
		env = os.Environ()
	}
	if dir, _ := Getenv(env, key); dir != "" {
		return dir, nil
	}
	home, _ := Getenv(env, "HOME")
	if home == "" {
		var err error
		if home, err = os.UserHomeDir(); err != nil {
			return "", fmt.Errorf("the home directory: %w", err)
		}
	}

	return filepath.Join(home, underHome), nil
}

// Exit is the exit code of a process when err is its failed exit: what a shell
// would report, 128+signo for a process killed by a signal, which os/exec
// reports as -1. ok is false when err is not an exit.
func Exit(err error) (code int, ok bool) {
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return 0, false
	}

	return exitCode(ee), true
}

// lineMax is how long a line Lines keeps: far over any event of a harness. A
// process that writes without a newline must not take all the memory.
const lineMax = 64 << 20

// Lines is an io.Writer that hands each complete line written to it to a
// function, without the newline. The slice is valid only during the call. A
// line over lineMax is dropped, whether it came whole or in parts. Writes may
// come from any goroutine: the function gets one line at a time, never two at
// once.
type Lines struct {
	mu   sync.Mutex
	fn   func(line []byte)
	buf  []byte
	max  int
	skip bool // the line being written outgrew max: the rest of it goes too
}

// NewLines returns a Lines that calls fn for each line.
func NewLines(fn func(line []byte)) *Lines {
	return &Lines{fn: fn, max: lineMax}
}

// Write splits p into lines; a line without a newline waits for the next Write
// or for Flush. Only the new bytes are searched: the buffer before them holds
// no newline.
func (l *Lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	n := len(p)
	for len(p) > 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		if len(line) > l.max-len(l.buf) {
			l.skip, l.buf = true, nil
		}
		if !l.skip {
			l.buf = append(l.buf, line...)
			if complete {
				l.fn(l.buf)
			}
		}
		if complete {
			l.skip, l.buf = false, l.buf[:0]
		}
		p = rest
	}

	return n, nil
}

// Flush hands over the last line if the output did not end with a newline: a
// harness killed mid-line leaves one.
func (l *Lines) Flush() {
	l.mu.Lock()
	defer l.mu.Unlock()

	if len(l.buf) > 0 {
		l.fn(l.buf)
		l.buf = l.buf[:0]
	}
	l.skip = false
}

// outputMax is how much of the output of a command Output keeps.
const outputMax = 64 << 20

// Output is an io.Writer that keeps the whole output of a command that answers
// and exits: a version, an export. One over outputMax fails the write, and the
// command with it: a part of an answer could pass for the whole. The zero
// value is ready to use.
type Output struct {
	buf bytes.Buffer
	max int // zero is outputMax
}

func (o *Output) Write(p []byte) (int, error) {
	if limit := cmp.Or(o.max, outputMax); len(p) > limit-o.buf.Len() {
		return 0, fmt.Errorf("the output is over %d bytes", limit)
	}

	return o.buf.Write(p)
}

func (o *Output) Bytes() []byte  { return o.buf.Bytes() }
func (o *Output) String() string { return o.buf.String() }

// Tail is an io.Writer that keeps the last n bytes written to it: the end of
// stderr is where a harness prints its final error, and the lines before it —
// stack traces, paths — would only mislead a classifier and bloat a log.
type Tail struct {
	n   int
	buf []byte
}

// NewTail returns a Tail that keeps n bytes.
func NewTail(n int) *Tail {
	return &Tail{n: n}
}

func (t *Tail) Write(p []byte) (int, error) {
	if len(p) >= t.n {
		t.buf = append(t.buf[:0], p[len(p)-t.n:]...)

		return len(p), nil
	}
	t.buf = append(t.buf, p...)
	if over := len(t.buf) - t.n; over > 0 {
		t.buf = append(t.buf[:0], t.buf[over:]...)
	}

	return len(p), nil
}

// String is the kept bytes without surrounding space. A cut through the middle
// of a character drops what is left of it.
func (t *Tail) String() string {
	b := t.buf
	for len(b) > 0 && !utf8.RuneStart(b[0]) {
		b = b[1:]
	}

	return strings.TrimSpace(string(b))
}
