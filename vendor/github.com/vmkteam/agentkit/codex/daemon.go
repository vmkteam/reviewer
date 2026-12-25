package codex

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/parse"
	"github.com/vmkteam/agentkit/internal/proc"
)

// HomeEnv is the variable of the directory Codex keeps its state in: login,
// config, threads, the daemon.
const HomeEnv = "CODEX_HOME"

// The states of the daemon, as codex app-server daemon reports them.
const (
	DaemonStarted        = "started"
	DaemonAlreadyRunning = "alreadyRunning"
	DaemonRunning        = "running"
	DaemonNotRunning     = "notRunning"
)

// The commands of codex app-server daemon. There is no stop: the daemon is
// shared, and a client does not stop it under the others.
const (
	daemonStart   = "start"
	daemonVersion = "version"
)

const (
	socketWait = 10 * time.Second
	stderrTail = 500 // bytes: the error of codex, not its log
)

// Daemon is the shared app-server of a CODEX_HOME as codex app-server daemon
// reports it. The TUI, the desktop app and the clients of agentkit meet on it:
// a thread one of them starts the others see live.
type Daemon struct {
	Status string `json:"status"`     // DaemonStarted, DaemonRunning, …
	PID    int    `json:"pid"`        // of a daemon started now
	Socket string `json:"socketPath"` // the link in CODEX_HOME, as SocketPath
	// CLIVersion is of the codex that asked; AppServerVersion — of the
	// daemon running, which its updater moves on by itself;
	// ManagedVersion — of the copy of Codex the daemon runs from.
	CLIVersion       string `json:"cliVersion"`
	AppServerVersion string `json:"appServerVersion"`
	ManagedVersion   string `json:"managedCodexVersion"`
}

// IsRunning reports a daemon that is up.
func (d Daemon) IsRunning() bool {
	return d.Status == DaemonStarted || d.Status == DaemonAlreadyRunning || d.Status == DaemonRunning
}

// Home is the CODEX_HOME of the environment env, .codex in its home directory
// without one. A nil env is this process's; for a Codex run with another — a
// Host with its Env — give that one.
func Home(env []string) (string, error) {
	home, err := proc.Dir(env, HomeEnv, ".codex")
	if err != nil {
		return "", fmt.Errorf("codex: %w", err)
	}

	return home, nil
}

// SocketPath is the socket of the daemon of home: a link to the socket itself
// in /tmp, since a path in home may be longer than a unix socket allows.
func SocketPath(home string) string {
	return filepath.Join(home, "app-server-control", "app-server-control.sock")
}

// StartDaemon starts the daemon of home unless it runs, and waits until its
// socket takes a connection: ErrNoSocket if it does not. The daemon lives on
// after the call and after this process, with env — KEY=VALUE, nil for the
// environment of this process — as its own: the PATH, the keys and the proxy
// of the turns it runs. Its directory is home, so that it holds no directory
// of a project. The analytics of the daemon are as config.toml of home says:
// codex starts it with them on by default.
func StartDaemon(ctx context.Context, home string, env []string) (Daemon, error) {
	home, err := filepath.Abs(home)
	if err != nil {
		return Daemon{}, fmt.Errorf("codex: %w", err)
	}
	if err = os.MkdirAll(home, 0o700); err != nil {
		return Daemon{}, fmt.Errorf("codex: %w", err)
	}
	d, err := daemon(ctx, home, env, daemonStart)
	if err != nil {
		return d, err
	}

	return d, waitSocket(ctx, SocketPath(home))
}

// DaemonVersion is the state of the daemon of home and its versions; env is
// as StartDaemon takes it. A daemon that does not run is DaemonNotRunning.
func DaemonVersion(ctx context.Context, home string, env []string) (Daemon, error) {
	home, err := filepath.Abs(home)
	if err != nil {
		return Daemon{}, fmt.Errorf("codex: %w", err)
	}
	d, err := daemon(ctx, home, env, daemonVersion)
	var de *DaemonError
	// version asks the daemon over its socket, and without a daemon it fails
	// to connect instead of reporting a state, as stop does.
	if errors.As(err, &de) && strings.Contains(de.Stderr, "failed to connect") {
		return Daemon{Status: DaemonNotRunning, Socket: SocketPath(home)}, nil
	}

	return d, err
}

// DaemonError is a codex app-server daemon command that failed.
type DaemonError struct {
	Command string
	Stderr  string // the tail, without a Rust backtrace
	Err     error  // how it ended; the error of the ctx too, when that stopped it
}

func (e *DaemonError) Error() string {
	return fmt.Sprintf("codex app-server daemon %s: %v: %s", e.Command, e.Err, e.Stderr)
}

func (e *DaemonError) Unwrap() error { return e.Err }

// daemon runs codex app-server daemon command with home, an absolute path,
// as CODEX_HOME. It does not go through internal/proc: a started daemon stays
// in the process group of start, and killing the group after start, as proc
// does, would kill the daemon. The output goes to files, not to pipes: the
// daemon inherits them, and a pipe would hold start until the daemon ends and
// break the writes of the daemon after start.
func daemon(ctx context.Context, home string, env []string, command string) (Daemon, error) {
	if env == nil {
		env = os.Environ()
	}
	env = append(slices.Clip(env), HomeEnv+"="+home)
	bin, err := proc.Find(env, Bin)
	if err != nil {
		return Daemon{}, fmt.Errorf("codex: %w", err)
	}
	stdout, err := os.CreateTemp("", "agentkit-codex-daemon-*")
	if err != nil {
		return Daemon{}, fmt.Errorf("codex: %w", err)
	}
	defer closeTemp(stdout)
	stderr, err := os.CreateTemp("", "agentkit-codex-daemon-*")
	if err != nil {
		return Daemon{}, fmt.Errorf("codex: %w", err)
	}
	defer closeTemp(stderr)

	cmd := exec.CommandContext(ctx, bin, "app-server", "daemon", command)
	cmd.Env, cmd.Stdout, cmd.Stderr = env, stdout, stderr
	if command == daemonStart {
		cmd.Dir = home // the directory of the daemon; the others need not be in home, which may not be there
	}
	if err = cmd.Run(); err != nil {
		if ctx.Err() != nil { // killed: a cancel, not a failure of codex
			err = fmt.Errorf("%w: %w", ctx.Err(), err)
		}
		// The backtrace of RUST_BACKTRACE comes after the error and is longer
		// than the tail.
		b, _ := file.ReadExisting(stderr.Name())
		b, _, _ = bytes.Cut(b, []byte("\nStack backtrace:"))
		tail := proc.NewTail(stderrTail)
		_, _ = tail.Write(b)

		return Daemon{}, &DaemonError{Command: command, Stderr: tail.String(), Err: err}
	}
	out, err := file.ReadExisting(stdout.Name())
	if err != nil {
		return Daemon{}, fmt.Errorf("codex: the output of daemon %s: %w", command, err)
	}

	return parseDaemon(out)
}

// closeTemp closes and removes a temporary file; a daemon that holds it
// writes on into a file nobody sees.
func closeTemp(f *os.File) {
	_ = f.Close()
	_ = os.Remove(f.Name())
}

// parseDaemon takes the state from the output of a daemon command: the last
// JSON line with a status. The lines before it are the stages of a start.
func parseDaemon(out []byte) (Daemon, error) {
	lines := bytes.Split(bytes.TrimSpace(out), []byte("\n"))
	for i := len(lines) - 1; i >= 0; i-- {
		var d Daemon
		if parse.Object(lines[i], &d) && d.Status != "" {
			return d, nil
		}
	}

	return Daemon{}, fmt.Errorf("codex: no state of the daemon in %q", out)
}

// waitSocket waits until the socket behind the link at path takes a
// connection: the file of a socket outlives a daemon killed.
func waitSocket(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, socketWait)
	defer cancel()

	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if dialable(ctx, path) {
			return nil
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: %s: %w", ErrNoSocket, path, ctx.Err())
		case <-tick.C:
		}
	}
}

// dialable tells that the socket at path takes a connection. The link is
// followed first: its path may be longer than a unix socket allows.
func dialable(ctx context.Context, path string) bool {
	sock, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		return false
	}
	_ = conn.Close()

	return true
}
