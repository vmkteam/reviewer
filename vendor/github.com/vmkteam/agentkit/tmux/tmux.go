package tmux

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/vmkteam/agentkit/internal/proc"
)

// Bin is the name of the tmux binary.
const Bin = "tmux"

// MinVersion is the oldest tmux the package is checked on.
const MinVersion = "3.4"

var (
	// ErrNoServer is the error of a command when the tmux server is not
	// running.
	ErrNoServer = errors.New("tmux: no server running")
	// ErrNotFound is the error of a command whose session, window or pane is
	// not there.
	ErrNotFound = errors.New("tmux: not found")
	// ErrExists is the error of NewSession when a session of the name is
	// there.
	ErrExists = errors.New("tmux: session exists")
)

// errFork is tmux that could not start a process in a pane. macOS says
// "Device not configured" now and then to a terminal opened right after
// another was closed, as respawn-pane does: a moment later it opens.
var errFork = errors.New("no process in the pane")

// createTimeout bounds the command bounds the commands that undo a half-made session or
// window: they run after the caller's context is done, and a hung server
// must not hang the caller.
const cleanupTimeout = 5 * time.Second

// createTimeout bounds the command that makes a session or a window: it runs
// to its end whatever the caller's context does. The first one starts the
// server, through a launcher too.
const createTimeout = 15 * time.Second

// Client is a tmux server. The zero value is the user's server: the one $TMUX
// names inside tmux, the default socket outside. It keeps no state, each
// method runs tmux: it is safe for concurrent use.
type Client struct {
	// Socket is the name of a server's own socket (tmux -L); empty is the
	// user's server.
	Socket string
	// Config is the config file a new server reads (tmux -f); empty is the
	// user's config.
	Config string
}

// Option is a tmux option of a session or a pane; a user option is named with
// "@", and one tmux has for windows only goes to the window of the pane. A
// value with a tab or a newline does not read back right.
type Option struct{ Name, Value string }

// Version is the version of tmux on PATH: "3.8", "3.2a", "next-3.6".
func Version(ctx context.Context) (string, error) {
	out, err := exec.CommandContext(ctx, Bin, "-V").Output()
	if err != nil {
		return "", fmt.Errorf("tmux -V: %w", err)
	}
	_, v, _ := strings.Cut(strings.TrimSpace(string(out)), " ")

	return v, nil
}

// AtLeast reports whether version v of tmux is minimum or newer, by major
// and minor: a letter of a fix ("3.2a"), a pre-release ("3.0-rc5") and the
// prefix of a development build ("next-3.6") do not count. A version that
// does not parse — a build from source, the tmux of OpenBSD, numbered by its
// release — passes.
func AtLeast(v, minimum string) bool {
	a, b, ok := parseVersion(v)
	ma, mb, _ := parseVersion(minimum)

	return !ok || a > ma || a == ma && b >= mb
}

func parseVersion(s string) (int, int, bool) {
	s, _, _ = strings.Cut(strings.TrimPrefix(s, "next-"), "-")
	major, minor, _ := strings.Cut(s, ".")
	minor = strings.TrimRightFunc(minor, func(r rune) bool { return r < '0' || r > '9' })
	a, errA := strconv.Atoi(major)
	b, errB := strconv.Atoi(minor)

	return a, b, errA == nil && errB == nil
}

// call is how tmux runs, besides its arguments.
type call struct {
	launcher []string  // the command that runs tmux, should it start the server
	stdin    io.Reader // what tmux reads for "-"
	// noPath runs tmux without PATH: tmux gives a pane it starts the PATH of
	// the command that asked for it, when that is not of an attached client,
	// over the environment of the session.
	noPath bool
}

// global is the flags of tmux before a command. -u is UTF-8 whatever the
// locale: without it, under a launchd agent, tmux puts "_" for the tabs of a
// -F format, and the fields do not split.
func (c *Client) global() []string {
	args := []string{"-u"}
	if c.Socket != "" {
		args = append(args, "-L", c.Socket)
	}
	if c.Config != "" {
		args = append(args, "-f", c.Config)
	}

	return args
}

// run runs a tmux command, or several joined by ";".
func (c *Client) run(ctx context.Context, args ...string) (string, error) {
	return c.command(ctx, call{}, args)
}

// command runs tmux with args. The error carries what tmux said: no server is
// ErrNoServer, no session, window or pane is ErrNotFound. The output comes
// with an error too: commands before the one that failed printed it.
func (c *Client) command(ctx context.Context, o call, args []string) (string, error) {
	argv := slices.Concat(o.launcher, []string{Bin}, c.global(), args)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...) //nolint:gosec // tmux or the consumer's launcher, arguments as a list, no shell
	if o.noPath {
		cmd.Env = slices.DeleteFunc(os.Environ(), func(kv string) bool { return strings.HasPrefix(kv, "PATH=") })
	}
	var stdout, stderr proc.Output
	cmd.Stdin, cmd.Stdout, cmd.Stderr = o.stdin, &stdout, &stderr
	err := cmd.Run()
	if err == nil {
		return stdout.String(), nil
	}

	msg := strings.TrimSpace(stderr.String())
	switch {
	case ctx.Err() != nil:
		err = fmt.Errorf("tmux %s: %w", args[0], ctx.Err())
	case noServer(msg):
		err = fmt.Errorf("%w: %s", ErrNoServer, msg)
	case notFound(msg):
		err = fmt.Errorf("tmux %s: %w: %s", args[0], ErrNotFound, msg)
	case strings.Contains(msg, "fork failed: "):
		err = fmt.Errorf("tmux %s: %w: %s", args[0], errFork, msg)
	default:
		err = fmt.Errorf("tmux %s: %w: %s", args[0], err, msg)
	}

	return stdout.String(), err
}

// noServer tells no server from what tmux says: no socket file, or one no
// server listens on. A socket of someone else's is a refusal, not no server.
func noServer(msg string) bool {
	return strings.HasPrefix(msg, "no server running") ||
		strings.HasPrefix(msg, "error connecting to") && (strings.Contains(msg, "No such file") || strings.Contains(msg, "Connection refused"))
}

// notFound tells a missing target from what tmux says (tmux 3.8).
func notFound(msg string) bool {
	for _, p := range []string{"can't find session", "can't find window", "can't find pane", "no such session", "no such window", "no such pane"} {
		if strings.HasPrefix(msg, p) {
			return true
		}
	}

	return false
}

// create runs a command that makes a session or a window and prints its id.
// It is not stopped by a done ctx: a client killed once the server made what
// it was told to would leave a session nobody knows the id of, its name taken
// for good. A ctx done meanwhile is the error, and the output comes with it
// for the caller to undo.
func (c *Client) create(ctx context.Context, o call, args []string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("tmux %s: %w", args[0], err)
	}
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), createTimeout)
	defer cancel()
	out, err := c.command(cctx, o, args)
	switch {
	case ctx.Err() != nil:
		err = fmt.Errorf("tmux %s: %w", args[0], ctx.Err())
	case cctx.Err() != nil: // not the caller's deadline: say it in words
		err = fmt.Errorf("tmux %s: no answer in %v", args[0], createTimeout)
	}

	return out, err
}

// checkDir refuses a directory that is not one: tmux starts the command in
// the home directory then, and says nothing. Empty is none given.
func checkDir(dir string) error {
	if dir == "" {
		return nil
	}
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("tmux: the directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("tmux: %s is not a directory", dir)
	}

	return nil
}

// cleanup runs a command that undoes what a failed call made, after the
// caller's context may be done.
func (c *Client) cleanup(ctx context.Context, args ...string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	_, _ = c.run(ctx, args...)
}

// join puts commands into one tmux run: tmux takes a ";" argument for the end
// of a command.
func join(cmds ...[]string) []string {
	var args []string
	for _, c := range cmds {
		if len(args) > 0 {
			args = append(args, ";")
		}
		args = append(args, c...)
	}

	return args
}

// lit is an argument for tmux as it is: tmux takes a ";" at the end of an
// argument for the end of a command, and "\;" for a ";".
func lit(a string) string {
	if strings.HasSuffix(a, ";") {
		return a[:len(a)-1] + `\;`
	}

	return a
}

// text is a name or a directory for tmux as it is: tmux expands formats in
// them, and "a#{session_name}" would be another name; "##" is a "#". But a
// run of "#" before a "[" is the start of a style, which tmux leaves as it
// is, doubled or not.
func text(a string) string {
	return hashes.ReplaceAllStringFunc(a, func(run string) string {
		if strings.HasSuffix(run, "[") {
			return run
		}

		return run + run
	})
}

// hashes is a run of "#" with the "[" after it, if any.
var hashes = regexp.MustCompile(`#+\[?`)

// exact is the target of the session name, by its whole name: without "=" tmux
// takes a session whose name starts with name too (agent → agent-notes of
// the user), and set-option does not take "=name" without ":".
func exact(name string) string { return "=" + name + ":" }

// checkName refuses a session name that would not be found by its name:
// tmux turns ":" and "." into "_" and writes "\" and control characters
// escaped, and takes a name that starts with "$" for a session id — someone
// else's session.
func checkName(name string) error {
	bad := name == "" || strings.HasPrefix(name, "$") || !utf8.ValidString(name) ||
		strings.ContainsAny(name, `:.\`) || strings.ContainsFunc(name, unicode.IsControl)
	if bad {
		return fmt.Errorf("tmux: session name %q: want one without ':', '.', '\\', control characters and a leading '$'", name)
	}

	return nil
}

// fields is the lines of a -F output, n fields each: the last field is the
// rest of the line, so a free text goes last.
func fields(out string, n int) [][]string {
	var rows [][]string
	for line := range strings.SplitSeq(strings.TrimRight(out, "\n"), "\n") {
		if f := strings.SplitN(line, "\t", n); len(f) == n {
			rows = append(rows, f)
		}
	}

	return rows
}

// format is the -F format of the fields, then the options, then last: the
// fields joined by tabs.
func format(fields, options []string, last string) string {
	f := slices.Clone(fields)
	for _, o := range options {
		f = append(f, "#{"+o+"}")
	}

	return strings.Join(append(f, last), "\t")
}

// optionValues is the options by name from their fields.
func optionValues(options, values []string) map[string]string {
	if len(options) == 0 {
		return nil
	}
	m := make(map[string]string, len(options))
	for i, o := range options {
		m[o] = values[i]
	}

	return m
}
