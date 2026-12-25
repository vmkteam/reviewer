package tmux

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
)

// placeholder is the command of a new window until its options are set: the
// real one comes with respawn-pane.
var placeholder = []string{"sleep", "2147483647"}

// errNoCmd is the error of a window without a command: respawn-pane without
// one would run the placeholder again.
var errNoCmd = errors.New("tmux: no command for the window")

// Session is a session of the server.
type Session struct {
	Name string
	// Options is the values of the options asked for; unset is empty.
	Options map[string]string
}

// SessionSpec is a new session: detached, its first window runs Cmd.
type SessionSpec struct {
	// Name is the name of the session: without ":", ".", "\" and control
	// characters, which tmux rewrites, and not starting with "$", which tmux
	// takes for a session id.
	Name string
	// Window is the name of the first window; empty is what tmux names it.
	Window string
	// Dir is the directory of the first window; empty is that of the process.
	// One that is not there is an error: tmux would take the home directory.
	Dir string
	// Width and Height are the size of the windows until a client attaches;
	// zero is tmux's default-size.
	Width, Height int
	// Options is the options of the session; destroy-unattached is off before
	// them, whatever the user's config says, so the session lives without a
	// client.
	Options []Option
	// PaneOptions is the options of the pane of the first window, as
	// Client.Start sets them: its mark, remain-on-exit.
	PaneOptions []Option
	// Env is the environment of the windows of the session, KEY=VALUE as
	// exec.Cmd.Env; of duplicate keys the last wins. Nil is the environment
	// of the server — that of whatever process started it, secrets of others
	// too. Otherwise the windows get Env alone, PATH too, and what tmux sets
	// for a pane itself: TERM, TMUX, TMUX_PANE, SHELL, PWD and the like. The
	// values go to tmux on stdin, not in its argv.
	Env []string
	// Cmd is the command of the first window, a list of arguments run
	// without a shell; one argument is a program too, not a line for the
	// shell.
	Cmd []string
	// Launcher is the command that runs tmux, should this one start the
	// server: systemd-run --user --scope keeps the server out of the
	// consumer's service. Nil runs tmux as is.
	Launcher []string
}

// Sessions is the sessions of the server and the values of options of each.
// No server is ErrNoServer.
func (c *Client) Sessions(ctx context.Context, options ...string) ([]Session, error) {
	out, err := c.run(ctx, "list-sessions", "-F", format(nil, options, "#{session_name}"))
	if err != nil {
		return nil, err
	}

	var ss []Session
	for _, f := range fields(out, len(options)+1) {
		ss = append(ss, Session{Name: f[len(options)], Options: optionValues(options, f)})
	}

	return ss, nil
}

// HasSession reports whether the server has the session name; no server has
// none.
func (c *Client) HasSession(ctx context.Context, name string) (bool, error) {
	ss, err := c.Sessions(ctx)
	if errors.Is(err, ErrNoServer) {
		return false, nil
	} else if err != nil {
		return false, err
	}

	return slices.ContainsFunc(ss, func(s Session) bool { return s.Name == name }), nil
}

// NewSession makes the session s and returns the id of the pane of its first
// window. The window is made with a placeholder, in one tmux command with
// the options of the session and, for Env, a read of the environment of the
// server; then the environment goes in, and the options of the pane and Cmd
// by respawn-pane. A session of the name is ErrExists. A session that failed
// half way, or whose ctx is done meanwhile, is killed by its id: it is the
// one this call made.
func (c *Client) NewSession(ctx context.Context, s SessionSpec) (string, error) {
	if err := checkName(s.Name); err != nil {
		return "", err
	}
	if len(s.Cmd) == 0 {
		return "", errNoCmd
	}
	if err := checkDir(s.Dir); err != nil {
		return "", err
	}

	create := []string{"new-session", "-d", "-P", "-F", "#{session_id}\t#{pane_id}", "-s", lit(text(s.Name))}
	if s.Window != "" {
		create = append(create, "-n", lit(text(s.Window)))
	}
	if s.Dir != "" {
		create = append(create, "-c", lit(text(s.Dir)))
	}
	if s.Width > 0 {
		create = append(create, "-x", strconv.Itoa(s.Width))
	}
	if s.Height > 0 {
		create = append(create, "-y", strconv.Itoa(s.Height))
	}
	cmds := [][]string{append(create, placeholder...), sessionOption(exact(s.Name), Option{"destroy-unattached", "off"})}
	for _, o := range s.Options {
		cmds = append(cmds, sessionOption(exact(s.Name), o))
	}
	if s.Env != nil {
		cmds = append(cmds, showEnvironment(exact(s.Name))...)
	}

	out, err := c.create(ctx, call{launcher: s.Launcher}, join(cmds...))
	made, environ, _ := strings.Cut(out, "\n")
	id, pane, ok := strings.Cut(made, "\t")
	if !ok { // tmux made no session
		if has, _ := c.HasSession(ctx, s.Name); has {
			return "", fmt.Errorf("%w: %s", ErrExists, s.Name)
		} else if err == nil {
			err = fmt.Errorf("tmux new-session: no ids in %q", made)
		}

		return "", err
	}
	if err == nil && s.Env != nil {
		err = c.source(ctx, call{}, envScript(id, environ, s.Env))
	}
	if err == nil {
		err = c.Start(ctx, pane, s.Dir, s.PaneOptions, s.Cmd)
	}
	if err != nil {
		c.cleanup(ctx, "kill-session", "-t", id)

		return "", err
	}

	return pane, nil
}

// SetEnv makes env, KEY=VALUE, the environment of the windows the session
// starts from now on, as SessionSpec.Env. Nil drops what the session set,
// and its windows get the server's environment.
func (c *Client) SetEnv(ctx context.Context, session string, env []string) error {
	shown := showEnvironment(exact(session))
	if env == nil {
		shown = shown[1:]
	}
	out, err := c.run(ctx, join(shown...)...)
	if err != nil {
		return err
	}
	if env != nil {
		return c.source(ctx, call{}, envScript(exact(session), out, env))
	}

	var b strings.Builder
	for _, name := range names(out) {
		writeLine(&b, "set-environment", "-t", exact(session), "-u", "--", name)
	}

	return c.source(ctx, call{}, b.String())
}

// envScript is the tmux commands that make env the whole environment of the
// session target: environ is the variables of the server and of the
// session, as show-environment prints them. A variable not in env is removed
// with -r: -u would unset it in the session alone, and the server's would
// come through.
func envScript(target, environ string, env []string) string {
	want := make(map[string]string, len(env))
	for _, kv := range env {
		if k, v, ok := strings.Cut(kv, "="); ok && k != "" {
			want[k] = v
		}
	}

	var b strings.Builder
	for _, name := range names(environ) {
		if _, ok := want[name]; !ok {
			writeLine(&b, "set-environment", "-t", target, "-r", "--", name)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		writeLine(&b, "set-environment", "-t", target, "--", k, want[k])
	}

	return b.String()
}

// source runs the tmux commands of script, a command file, read from stdin:
// values of the environment and commands go so, not in argv, which anyone on
// the machine can list. tmux says what is wrong with a command file on
// stdout.
func (c *Client) source(ctx context.Context, o call, script string) error {
	if script == "" {
		return nil
	}
	o.stdin = strings.NewReader(script)
	out, err := c.command(ctx, o, []string{"source-file", "-"})
	if said := strings.TrimSpace(out); err != nil && said != "" {
		return fmt.Errorf("%w: %s", err, said)
	}

	return err
}

// writeLine writes a command of a tmux command file on a line of its own: it
// runs whatever became of the ones before it.
func writeLine(b *strings.Builder, args ...string) {
	writeCommand(b, args...)
	b.WriteByte('\n')
}

// writeCommand writes a command of a tmux command file: the arguments as
// they are, each in double quotes.
func writeCommand(b *strings.Builder, args ...string) {
	for i, a := range args {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(quote(a))
	}
}

// quote is a in double quotes of a tmux command file, as it is: tmux expands
// $VAR and ~ there, and ends the line at a newline, so \, ", $ and ~ go
// after a backslash, and control characters as octal escapes. So does the
// byte 0xff, which tmux takes for the end of the file. Formats, "%if" and
// braces stay text in quotes.
func quote(a string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(a) {
		switch ch := a[i]; {
		case ch == '\\', ch == '"', ch == '$', ch == '~':
			b.WriteByte('\\')
			b.WriteByte(ch)
		case ch < ' ', ch == 0x7f, ch == 0xff:
			fmt.Fprintf(&b, `\%03o`, ch)
		default:
			b.WriteByte(ch)
		}
	}
	b.WriteByte('"')

	return b.String()
}

// showEnvironment is the commands that print the variables of the server and
// of the session target.
func showEnvironment(target string) [][]string {
	return [][]string{{"show-environment", "-g"}, {"show-environment", "-t", target}}
}

func sessionOption(target string, o Option) []string {
	return []string{"set-option", "-t", target, o.Name, lit(o.Value)}
}

// names is the names of the variables show-environment printed, once each:
// "NAME=value", or "-NAME" for one removed.
func names(environ string) []string {
	var out []string
	for line := range strings.SplitSeq(environ, "\n") {
		if name, _, _ := strings.Cut(strings.TrimPrefix(line, "-"), "="); name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}

	return out
}

// KillSession kills the session name, by its whole name, with its windows:
// their processes get SIGHUP.
func (c *Client) KillSession(ctx context.Context, name string) error {
	_, err := c.run(ctx, "kill-session", "-t", exact(name))

	return err
}

// KillSessions kills the sessions whose names start with prefix and returns
// their names; no server has none. A session gone on its own meanwhile is not
// an error.
func (c *Client) KillSessions(ctx context.Context, prefix string) ([]string, error) {
	if prefix == "" {
		return nil, errors.New("tmux: kill sessions: empty prefix")
	}
	ss, err := c.Sessions(ctx)
	if errors.Is(err, ErrNoServer) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}

	var killed []string
	var errs []error
	for _, s := range ss {
		if !strings.HasPrefix(s.Name, prefix) {
			continue
		}
		if err = c.KillSession(ctx, s.Name); err == nil {
			killed = append(killed, s.Name)
		} else if !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrNoServer) { // the server exits with its last session
			errs = append(errs, err)
		}
	}

	return killed, errors.Join(errs...)
}

// KillServer kills the server with all its sessions.
func (c *Client) KillServer(ctx context.Context) error {
	_, err := c.run(ctx, "kill-server")

	return err
}
