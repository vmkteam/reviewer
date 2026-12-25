package tmux

import (
	"context"
	"crypto/rand"
	"errors"
	"strconv"
	"strings"
	"time"
)

// Pane is a pane of a session. A window has one at first, the pane its
// command runs in; a person may split more off it, before it too, move it to
// another window or close it. So the pane of a program is found by its id or
// by an option it was made with, not by its place.
type Pane struct {
	// ID is "%N", the pane's for as long as it lives: the target of Start,
	// Paste, SendKeys, SendText and Capture.
	ID string
	// Window is "@N", the id of the window the pane is in now, whatever the
	// window's index and name.
	Window     string
	WindowName string
	// Options is the values of the options asked for; unset is empty. An
	// option of the pane comes before one of the same name of its window, its
	// session and the server.
	Options map[string]string
	// Dead is a pane whose process exited; it stays with remain-on-exit.
	Dead bool
	// Status is the exit code of a dead pane.
	Status int
	// DeadAt is when the pane died.
	DeadAt time.Time
	// PID is the process of the pane: of a live one, its command.
	PID int
}

// WindowSpec is a new window.
type WindowSpec struct {
	// Name is the name of the window; empty is what tmux names it.
	Name string
	// Dir is the directory of the window; empty is that of the session.
	Dir string
	// PaneOptions is the options of the pane of the window, as Start sets
	// them.
	PaneOptions []Option
	// Cmd is the command of the window, as SessionSpec.Cmd.
	Cmd []string
}

// deadLine is the line tmux writes into a dead pane with remain-on-exit.
const deadLine = "Pane is dead ("

// Panes is the panes of the session, window by window, and the values of
// options of each.
func (c *Client) Panes(ctx context.Context, session string, options ...string) ([]Pane, error) {
	first := []string{"#{pane_id}", "#{window_id}", "#{pane_dead}", "#{pane_dead_status}", "#{pane_dead_time}", "#{pane_pid}"}
	out, err := c.run(ctx, "list-panes", "-s", "-t", exact(session), "-F", format(first, options, "#{window_name}"))
	if err != nil {
		return nil, err
	}

	var ps []Pane
	for _, f := range fields(out, len(first)+len(options)+1) {
		p := Pane{ID: f[0], Window: f[1], Dead: f[2] == "1", Options: optionValues(options, f[len(first):]), WindowName: f[len(f)-1]}
		p.Status, _ = strconv.Atoi(f[3])
		p.PID, _ = strconv.Atoi(f[5])
		if sec, err := strconv.ParseInt(f[4], 10, 64); err == nil && sec > 0 {
			p.DeadAt = time.Unix(sec, 0)
		}
		ps = append(ps, p)
	}

	return ps, nil
}

// NewWindow makes the window w in the session, in the background, and
// returns the id of its pane. It is made with a placeholder, then the
// options and Cmd go in by respawn-pane; a window that did not start, or
// whose ctx is done meanwhile, is killed, since one without its options is
// not found.
func (c *Client) NewWindow(ctx context.Context, session string, w WindowSpec) (string, error) {
	if len(w.Cmd) == 0 {
		return "", errNoCmd
	}
	if err := checkDir(w.Dir); err != nil {
		return "", err
	}
	create := []string{"new-window", "-d", "-P", "-F", "#{pane_id}", "-t", exact(session)}
	if w.Name != "" {
		create = append(create, "-n", lit(text(w.Name)))
	}
	if w.Dir != "" {
		create = append(create, "-c", lit(text(w.Dir)))
	}
	out, err := c.create(ctx, call{}, append(create, placeholder...))
	pane := strings.TrimSpace(out)
	if err == nil {
		err = c.Start(ctx, pane, w.Dir, w.PaneOptions, w.Cmd)
	}
	if err != nil {
		if pane != "" {
			c.cleanup(ctx, "kill-window", "-t", pane)
		}

		return "", err
	}

	return pane, nil
}

// Start sets options on the pane target and runs cmd in it in place of what
// ran there (respawn-pane -k), in dir; empty is the directory the pane has.
// The options are of the pane alone: a pane split off it has none of them,
// and it keeps them wherever a person moves it. An option only a window has —
// automatic-rename — goes to its window. A dead pane comes back with its id
// and its options. Cmd is as SessionSpec.Cmd.
//
// The options and cmd go to tmux on stdin: a client takes some 16 KB of
// arguments, and anyone on the machine can list them. It runs tmux without
// PATH, so the pane gets the PATH of its session.
func (c *Client) Start(ctx context.Context, target, dir string, options []Option, cmd []string) error {
	if len(cmd) == 0 {
		return errNoCmd
	}
	if err := checkDir(dir); err != nil {
		return err
	}
	// tmux runs a lone argument with the user's shell as a line of it: one
	// goes as the argument of sh, which runs it as a program.
	if len(cmd) == 1 {
		cmd = []string{"/bin/sh", "-c", `exec "$0"`, cmd[0]}
	}

	// One line: a command that fails keeps the ones after it from running,
	// where a line of its own would not.
	var b strings.Builder
	for _, o := range options {
		writeCommand(&b, "set-option", "-p", "-t", target, o.Name, o.Value)
		b.WriteString(" ; ")
	}
	respawn := []string{"respawn-pane", "-k", "-t", target}
	if dir != "" {
		respawn = append(respawn, "-c", text(dir))
	}
	writeCommand(&b, append(append(respawn, "--"), cmd...)...)

	const tries = 6
	for i := 1; ; i++ {
		err := c.source(ctx, call{noPath: true}, b.String())
		if i == tries || !errors.Is(err, errFork) {
			return err
		}
		select {
		case <-ctx.Done():
			return err
		case <-time.After(time.Duration(i) * 50 * time.Millisecond):
		}
	}
}

// KillWindow kills the window of target, a window or a pane: its processes
// get SIGHUP.
func (c *Client) KillWindow(ctx context.Context, target string) error {
	_, err := c.run(ctx, "kill-window", "-t", target)

	return err
}

// Reason is why a pane died, by its text: the last line that is not empty,
// above the line tmux writes, "Pane is dead (…)".
func Reason(out string) string {
	lines := strings.Split(out, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" && !strings.HasPrefix(l, deadLine) {
			return l
		}
	}

	return ""
}

// Paste pastes text into the pane target as a bracketed paste, should the
// program there have asked for one: the lines of a prompt stay one message.
// It reaches the program in a mode of the pane too.
// A program that has not asked yet — one still starting — takes each line
// as typed, so wait until it is ready. ESC is dropped: "ESC[201~" in the
// text would end the paste, and the rest would reach the program as keys.
// The text goes to tmux on stdin, not in argv: anyone on the machine can
// list argv. An empty text is nothing to paste.
func (c *Client) Paste(ctx context.Context, target, text string) error {
	text = strings.ReplaceAll(text, "\x1b", "")
	if text == "" { // tmux makes no buffer of it
		return nil
	}
	buf := "agentkit-" + rand.Text()
	cmd := join([]string{"load-buffer", "-b", buf, "-"}, []string{"paste-buffer", "-p", "-d", "-b", buf, "-t", target})
	if _, err := c.command(ctx, call{stdin: strings.NewReader(text)}, cmd); err != nil {
		c.cleanup(ctx, "delete-buffer", "-b", buf)

		return err
	}

	return nil
}

// SendKeys sends keys by their tmux names to the program of the pane target:
// Enter, Escape, C-c. A pane in a mode — copy mode of a person scrolling
// back — leaves it first: the mode would take the keys, Escape and Enter
// would only end it.
func (c *Client) SendKeys(ctx context.Context, target string, keys ...string) error {
	args := make([]string, 0, 4+len(keys))
	args = append(args, "send-keys", "-t", target, "--")
	for _, k := range keys {
		args = append(args, lit(k))
	}
	_, err := c.run(ctx, join(leaveMode(target), args)...)

	return err
}

// SendText types text into the pane target, key by key, leaving a mode as
// SendKeys does: a program that tells a paste from typing takes it as typed.
func (c *Client) SendText(ctx context.Context, target, text string) error {
	_, err := c.run(ctx, join(leaveMode(target), []string{"send-keys", "-l", "-t", target, "--", lit(text)})...)

	return err
}

// leaveMode is the command that ends whatever mode the pane target is in; a
// pane in none stays as it is.
func leaveMode(target string) []string { return []string{"copy-mode", "-q", "-t", target} }

// Capture is the text of the pane target: its screen and, above it, history
// lines of its history; a negative history is all of it. Wrapped lines are
// joined. With escapes the text keeps its colours and attributes.
func (c *Client) Capture(ctx context.Context, target string, history int, escapes bool) (string, error) {
	args := []string{"capture-pane", "-p", "-J", "-t", target}
	switch {
	case history < 0:
		args = append(args, "-S", "-")
	case history > 0:
		args = append(args, "-S", "-"+strconv.Itoa(history))
	}
	if escapes {
		args = append(args, "-e")
	}

	return c.run(ctx, args...)
}

// Attach is how AttachCommand attaches.
type Attach struct {
	// ReadOnly is a client that can only watch and does not size the window
	// to itself: a small screen would squeeze the window of whoever works
	// there.
	ReadOnly bool
	// Inside is from within a client of this server: switch-client. The
	// client is the person's own and stays as it was; ReadOnly is not for it.
	Inside bool
	// Hint is a message for the status line of the client, a tmux format
	// ("#{prefix} d to leave"), shown to a read-only client too; empty is
	// none.
	Hint string
}

// hintMs is how long the hint of AttachCommand stays in the status line, in ms.
const hintMs = "10000"

// AttachCommand is the command to watch the pane or window target, tmux and
// its arguments: for a person's terminal, or an exec in place of this process.
func (c *Client) AttachCommand(target string, a Attach) []string {
	args := append([]string{Bin}, c.global()...)
	switch {
	case a.Inside:
		args = append(args, "switch-client", "-t", target)
	case a.ReadOnly:
		args = append(args, "attach-session", "-t", target, "-f", "read-only,ignore-size")
	default:
		args = append(args, "attach-session", "-t", target)
	}
	if a.Hint != "" {
		args = append(args, ";", "display-message", "-d", hintMs, lit(a.Hint))
	}

	return args
}
