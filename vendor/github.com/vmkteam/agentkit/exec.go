package agentkit

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"github.com/vmkteam/agentkit/internal/proc"
)

// stderrTail is how much of stderr an ExitError keeps: enough for the final
// error of a harness, not its stack trace.
const stderrTail = 500

// Cmd is a harness process: what to start, not where. A harness package builds
// it so that one Cmd runs in any environment, which is why:
//
//   - paths in Args are relative to Dir, never absolute: on this host Dir is a
//     directory, in a container it is /work, on another machine it is a path
//     there;
//   - the result is read only from stdout: a file the harness writes next to
//     it cannot be seen from here when the process runs elsewhere;
//   - secrets go in Env, never in Args: anyone on the machine can list argv.
type Cmd struct {
	Bin   string   // a name looked up in the PATH of the environment, or a path in it
	Args  []string // paths relative to Dir
	Env   []string // KEY=VALUE for the harness, over the environment's own
	Dir   string   // the working directory on this host; the environment knows where it is for the process
	Stdin string   // the prompt goes here, not to Args
}

// Executor runs a harness process somewhere: on this host, in a container, on
// another machine. It is the one interface of this module — the harnesses are
// a closed set known here, the places to run them are not.
//
// Exec writes the process's stdout to stdout as it comes, so that a run can be
// followed while it goes, and nothing after it returned. A done ctx stops the
// process together with everything it spawned, giving the harness time to
// finish its transcript; the error of that has ctx.Err() in its chain, whatever
// the process or its client exited with — without it Run takes a timeout for a
// crash. A non-zero exit is an *ExitError.
type Executor interface {
	Exec(ctx context.Context, c Cmd, stdout io.Writer) error
}

// ExitError is a harness process that exited non-zero.
type ExitError struct {
	// Code is what a shell would report: 128+signo for a process killed by a
	// signal.
	Code int
	// Stderr is the tail of stderr: the final error of the harness, for
	// classifying a failure and for a log.
	Stderr string
	// Signal is a stop by SIGTERM or SIGINT, or the exit codes 143 and 130 of a
	// process that handled one: a cancel or a stopped container, not a failure.
	Signal bool
}

func (e *ExitError) Error() string {
	s := "exit status " + strconv.Itoa(e.Code)
	if e.Signal {
		s += " (interrupted)"
	}
	if e.Stderr != "" {
		s += ": " + e.Stderr
	}

	return s
}

// Host runs a harness process on this machine, in a process group of its own:
// a done ctx sends SIGTERM to the group, the process gets SIGKILL five seconds
// later, and whatever it left in the group is killed once it exits. A process
// that starts a session of its own leaves the group and stops only if the
// harness stops it. Windows has no groups here: a done ctx kills the harness
// alone, at once, and what it started goes on. The zero value is ready to use.
type Host struct {
	// Env is the environment of the process before Cmd.Env goes over it; nil is
	// the environment of this process. Everything in it reaches the harness and
	// every command the model runs: a service that keeps a database DSN or cloud
	// keys in its environment passes a filtered list here. Cmd.Bin is looked up
	// in the PATH of the result.
	Env []string
}

// Exec runs c on this machine. A failure caused by a done ctx carries ctx.Err()
// in its chain, so that a cancel or a deadline is not taken for a crash.
func (h Host) Exec(ctx context.Context, c Cmd, stdout io.Writer) error {
	return h.exec(ctx, c, stdout, func() {})
}

// exec is Exec that calls exited once the process has, before the last of its
// output is written.
func (h Host) exec(ctx context.Context, c Cmd, stdout io.Writer, exited func()) error {
	if c.Dir != "" {
		// The start itself would blame the binary: fork/exec …/claude: no such
		// file or directory.
		if info, err := os.Stat(c.Dir); err != nil {
			return fmt.Errorf("%s: the working directory: %w", c.Bin, err)
		} else if !info.IsDir() {
			return fmt.Errorf("%s: the working directory: %s: not a directory", c.Bin, c.Dir)
		}
	}
	cmd := proc.Command(ctx, c.Bin, c.Args...)
	cmd.Dir = c.Dir
	cmd.Stdin = strings.NewReader(c.Stdin)
	cmd.Stdout = stdout
	cmd.Env = h.environ(c)
	if filepath.Base(c.Bin) == c.Bin {
		cmd.Path, cmd.Err = proc.Find(cmd.Env, c.Bin)
	}
	stderr := proc.NewTail(stderrTail)
	cmd.Stderr = stderr
	// Only a cancel that reached the process explains its failure: a process
	// that failed by itself just before the deadline failed for its own reason.
	var cancelled atomic.Bool
	cancel := cmd.Cancel
	cmd.Cancel = func() error {
		cancelled.Store(true)

		return cancel()
	}

	err := proc.RunThen(cmd, exited)
	if err == nil {
		return nil
	}
	if code, ok := proc.Exit(err); ok {
		err = &ExitError{Code: code, Stderr: stderr.String(), Signal: interrupted(code)}
	}
	if cancelled.Load() && !errors.Is(err, ctx.Err()) {
		err = fmt.Errorf("%w: %w", ctx.Err(), err)
	}

	return fmt.Errorf("%s: %w", c.Bin, err)
}

// interrupted reports the exit codes of SIGTERM and SIGINT, 143 and 130: a
// process killed by one, or one that handled it and exited so, as Claude Code
// does. Something outside stopped the process — a cancel, a stopped
// container — it did not fail. SIGKILL (137) is not that: it is the end of the
// grace period or the OOM killer.
func interrupted(code int) bool {
	return code == 143 || code == 130
}

// hostOf is the Host ex is, if it is one: the environment of the harness is
// then this process's to read. Of another Executor — Docker, a wrapper — it is
// not.
func hostOf(ex Executor) (Host, bool) {
	switch h := ex.(type) {
	case Host:
		return h, true
	case *Host:
		if h != nil {
			return *h, true
		}
	}

	return Host{}, false
}

// lookupEnv is key of env — set there, even empty, it is the run's — else
// of the environment of a Host: another Executor's own environment is not
// this process's to read.
func lookupEnv(ex Executor, env []string, key string) string {
	if v, ok := proc.Getenv(env, key); ok {
		return v
	}
	if host, ok := hostOf(ex); ok {
		v, _ := proc.Getenv(host.environ(Cmd{}), key)

		return v
	}

	return ""
}

// environ is the environment of the process: Host.Env or this process's, PWD
// for Dir, then Cmd.Env. The key of a harness goes per process rather than
// into os.Setenv, so parallel runs with different keys do not race on one
// environment. Of duplicate keys os/exec keeps the last, so Cmd.Env wins.
func (h Host) environ(c Cmd) []string {
	env := h.Env
	if env == nil {
		env = os.Environ()
	}
	env = slices.Clip(env) // appending must not write into the caller's array
	if c.Dir != "" {
		if dir, err := filepath.Abs(c.Dir); err == nil {
			env = append(env, "PWD="+dir)
		}
	}

	return append(env, c.Env...)
}
