package claude

import (
	"bufio"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/vmkteam/agentkit/internal/proc"
	"github.com/vmkteam/agentkit/tmux"
)

var (
	// ErrNotTrusted is a turn in a directory Claude Code asks whether to
	// trust, without Interactive.TrustDir, or with it when the question
	// stayed past Ready. The window stays with the question for a person to
	// answer; the next turn of the session goes on in it.
	ErrNotTrusted = errors.New("claude: the directory is not trusted")
	// ErrNotReady is a TUI that showed no input line within Interactive.Ready:
	// a dialog a person has to answer — whether to resume a long session from
	// its summary — or a screen of a release not known here. Nothing is typed
	// into it, since an Enter would answer the dialog. The window stays; the
	// next turn of the session goes on in it.
	ErrNotReady = errors.New("claude: the TUI shows no input line")
	// ErrNoPane is a window of the session without the pane of Claude Code: a
	// person closed it and left one of their own there. The turn does not go
	// to theirs; Kill closes the window with it, and the next turn makes a new
	// one.
	ErrNoPane = errors.New("claude: the window has no pane of Claude Code")
	// ErrStalled is a prompt that did not reach the transcript within
	// Interactive.Stall: the TUI did not take it, or it went into another
	// conversation — see Interactive. The window stays, the prompt in its
	// input line if it was not taken; the next turn clears it.
	ErrStalled = errors.New("claude: the prompt did not get through")
	// ErrExited is a TUI that exited — at its start or mid-turn; the error
	// carries its exit code and its last words on the screen.
	ErrExited = errors.New("claude: the TUI exited")
	// ErrNoSession is a session to continue that has neither a window nor a
	// transcript in the directory, one of another directory, or one Claude
	// Code did not find.
	ErrNoSession = errors.New("claude: no such session")
)

const (
	defaultPrefix = "claude-"
	defaultWidth  = 220
	defaultHeight = 50
	defaultReady  = 30 * time.Second
	defaultStall  = 2 * time.Minute

	// pollEvery is how often the screen and the transcript are read.
	pollEvery = 200 * time.Millisecond
	// aliveEvery is how often a turn checks that the TUI still runs.
	aliveEvery = time.Second
	// wordsHistory is how many lines of history the last words of a TUI
	// that exited are looked for in, besides its screen.
	wordsHistory = 100
	// keySettle is the pause after the key that clears the input line, for
	// the TUI to redraw it.
	keySettle = 300 * time.Millisecond
	// keyAgain is how long a key in the menu of trust may go without the
	// screen changing before it goes again: one more before the TUI redrew
	// would move the cursor on.
	keyAgain = 2 * time.Second
	// pasteSettle is the pause between the paste and Enter: an Enter that
	// comes with the paste is a new line of the prompt, not its end.
	pasteSettle = 600 * time.Millisecond
	// enterAgain is how long a prompt may take to reach the transcript
	// before Enter goes again: an Enter before the TUI was ready is lost.
	enterAgain = 3 * time.Second
	// interruptWait is how long a cancelled turn waits for the line of the
	// interrupt, so that the result has it.
	interruptWait = 3 * time.Second
)

// The screen of the TUI, on 2.1.358: the choices of the question of trust,
// what the footer of the bypass, accept-edits and auto modes starts with,
// under the input line, the cursor that starts the input line and marks the
// choice of a menu, and the rule over and under the input line.
const (
	trustYes   = "Yes, I trust this folder"
	trustNo    = "No, exit"
	modeFooter = "⏵⏵"
	cursor     = "❯"
	rule       = "─"
)

// transcriptOption is the user option that marks the pane of a session's
// Claude Code: the transcript it writes, which names the config and the
// directory too — but for the ones otherDir tells apart. A pane of another one
// is not this turn's, and a pane without it — a person's split — is not Claude
// Code's.
const transcriptOption = "@agentkit-transcript"

// flagsOption holds flagsLabel of what the window's Claude Code started with:
// a turn with other flags starts it again.
const flagsOption = "@agentkit-flags"

// noConversation is how Claude Code 2.1.358 says that --resume found no
// transcript.
const noConversation = "No conversation found"

// Interactive runs turns of Claude Code in its TUI, in a tmux window that
// outlives them: the next turn of a session goes into the same window, and a
// person can attach to it — to watch, to answer, to take over. A turn is the
// prompt pasted in and the transcript read to the end of the turn; the
// screen is read for the question of trust, for the input line, and for the
// last words of a TUI that exited. The zero value runs on the user's tmux
// server.
//
// The tools that wait for a person, AskUserQuestion and ExitPlanMode, are
// always denied: a question in a window nobody watches would hold the turn.
//
// One turn of a session at a time: the window is not locked, and a second
// prompt pasted mid-turn is queued by the TUI as a person's would be.
//
// A person who types /clear or /resume in the window takes it to another
// session, with a transcript of its own, and the window does not tell: the
// next turn runs there, in that conversation, and is ErrStalled here. Kill
// the window then: the next turn goes on with its session in a new one.
type Interactive struct {
	// Tmux is the server of the windows; nil is the user's own, where tmux
	// attach -t <Prefix><session> finds them.
	Tmux *tmux.Client
	// Prefix names the tmux session of a Claude Code session: Prefix and
	// the session's id. Empty is "claude-". KillAll goes by both.
	Prefix string
	// Width and Height are the size of a new window until a person
	// attaches; zero is 220×50.
	Width, Height int
	// Launcher is the command that runs tmux, should a turn start the
	// server, as tmux.SessionSpec.Launcher: without systemd-run --user
	// --scope a restart of the consumer's service kills the windows with it.
	Launcher []string
	// TrustDir answers yes when Claude Code asks whether to trust the
	// directory. Claude Code keeps the answer for good, and the hooks, MCP
	// servers and settings of the project then run for a person there too,
	// so it is not the default: without it the turn is ErrNotTrusted.
	TrustDir bool
	// Ready is how long a window may take to show its input line; past it
	// the turn is ErrNotReady. Zero is 30 seconds.
	Ready time.Duration
	// Stall is how long a prompt may take to reach the transcript, Enter
	// repeated, before the turn is ErrStalled; one the TUI queued behind a
	// turn that goes has got there. A turn that got in has no
	// limit of its own: a tool may write nothing for long. Zero is 2
	// minutes.
	Stall time.Duration
}

// Turn is a prompt for a session in its window.
type Turn struct {
	// Exec is how the window starts: model, access, instructions, tools,
	// MCP servers. Pass the same Exec on each turn: a live window started
	// with another one, Session aside, is closed as it is — a turn going in
	// it ends — and started again with --resume; the transcript goes on.
	// Session, a UUID, continues a session — in its window while it lives,
	// else in a new one with --resume; empty starts one. Continue and
	// Options.MaxTurns are -p's only.
	Exec Exec
	// Dir is the working directory of the session; empty is the current
	// one. It must exist, and be the one of the session's window.
	Dir string
	// Prompt goes into the input line as a paste. A long one — four lines
	// and more, some 800 characters — reaches the model as a person's long
	// paste does, in <pasted_content> tags. A "!" at its start would switch
	// the TUI to its shell: it goes after a space, as text, as -p takes it.
	// A "/" at its start, after spaces too, is a command of the TUI, which may
	// open a dialog and write nothing: it is refused. Control characters other
	// than a new line and a tab are dropped first.
	Prompt string
	// Environ is the environment of a new window before Env goes over it;
	// nil is this process's. The tmux server's own never reaches the window.
	Environ []string
	// Env is KEY=VALUE over Environ and Exec.Env, under Exec.TelemetryEnv:
	// as for a run of -p. Like Environ it reaches a new window only: a live
	// one keeps the environment it started with.
	Env []string
	// OnEntry gets each line of the turn as Claude Code writes it, the
	// prompt first; nil is none. Stream.Entry reads them as a run's stream.
	OnEntry func(Entry)
}

// TurnResult is what a turn did.
type TurnResult struct {
	// Session is the Claude Code session: Exec.Session of the next turn.
	Session string
	// Window is the tmux session of the window: tmux attach -t Window.
	Window string
	// Pane is the pane of Claude Code in it, "%N", whatever panes a person
	// split off it.
	Pane string
	// Entries are the lines of the turn in the transcript, the prompt first:
	// a user line, or a queued_command attachment when a turn was going — a
	// background task woke the agent — and took the prompt in.
	Entries []Entry
	// Stop is why the turn stopped: the stop reason of the model's last
	// answer (end_turn, max_tokens, …), "interrupted" — by a cancel or a
	// person's Escape — or the kind of a failed API call.
	Stop string
	// Duration is how long the turn took as Claude Code counts it; zero for
	// a turn that did not end with its count — a failed call, an interrupt.
	Duration time.Duration
}

// Run pastes the prompt into the window of the session — started for it,
// when there is none — and waits for the end of the turn in the transcript:
// the line of its duration, a failed API call, an interrupt. A failed call
// is no error here: it is in the lines, as Stream.APIError reads it.
//
// A done ctx interrupts the turn with Escape and returns ctx's error; the
// window stays, as after every turn: Kill closes it. An error before there
// is a window — a Turn that cannot run so, no tmux, no claude in the PATH of
// the window — comes without a result.
func (in Interactive) Run(ctx context.Context, t Turn) (*TurnResult, error) {
	t.Prompt = cleanPrompt(t.Prompt) // before the check: what it looks at is what is pasted
	if err := t.check(); err != nil {
		return nil, err
	}
	dir, err := realDir(cmp.Or(t.Dir, "."))
	if err != nil {
		return nil, err
	}
	env := t.environ()
	config, err := ConfigDir(env)
	if err != nil {
		return nil, err
	}
	session := cmp.Or(t.Exec.Session, newSessionID())
	transcript, err := TranscriptPath(config, dir, session)
	if err != nil {
		return nil, err
	}
	from, err := startDir(transcript)
	if err != nil {
		return nil, err
	}
	if otherDir(from, dir) {
		return nil, fmt.Errorf("%w: %s in %s: it is of %s", ErrNoSession, session, dir, from)
	}

	tm := in.client()
	r := &TurnResult{Session: session, Window: in.prefix() + session}
	if r.Pane, err = in.window(ctx, tm, t, r, dir, env, transcript); err != nil {
		return nil, err
	}
	screen, err := in.ready(ctx, tm, r)
	if err == nil {
		err = clearInput(ctx, tm, r, screen)
	}
	if err != nil {
		return r, err
	}

	return r, in.turn(ctx, tm, t, r, transcript)
}

// Kill closes the windows of the sessions that have one: Claude Code in them
// gets SIGHUP. The transcripts stay, and a later turn goes on with --resume.
// A session that is not a UUID is ErrSessionID.
func (in Interactive) Kill(ctx context.Context, sessions ...string) error {
	tm := in.client()
	var errs []error
	for _, s := range sessions {
		if !sessionIDRe.MatchString(s) {
			errs = append(errs, fmt.Errorf("%w: %q", ErrSessionID, s))

			continue
		}
		err := tm.KillSession(ctx, in.prefix()+s)
		if err != nil && !gone(err) {
			errs = append(errs, err)
		}
	}

	return errors.Join(errs...)
}

// gone tells that there is no window: its session closed, or the server,
// which exits with its last session.
func gone(err error) bool {
	return errors.Is(err, tmux.ErrNotFound) || errors.Is(err, tmux.ErrNoServer)
}

// KillAll closes the windows of Prefix and returns their sessions. A tmux
// session of the prefix whose rest is not a session id is not one of them:
// on the user's server it may be a person's "claude-notes".
func (in Interactive) KillAll(ctx context.Context) ([]string, error) {
	tm := in.client()
	ss, err := tm.Sessions(ctx)
	if errors.Is(err, tmux.ErrNoServer) {
		return nil, nil
	} else if err != nil {
		return nil, fmt.Errorf("claude: the windows: %w", err)
	}

	var killed []string
	var errs []error
	for _, s := range ss {
		id, ok := strings.CutPrefix(s.Name, in.prefix())
		if !ok || !sessionIDRe.MatchString(id) {
			continue
		}
		if err = tm.KillSession(ctx, s.Name); err == nil {
			killed = append(killed, id)
		} else if !gone(err) {
			errs = append(errs, err)
		}
	}

	return killed, errors.Join(errs...)
}

// sessionIDRe is a session id of Claude Code: a UUID.
var sessionIDRe = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

func (in Interactive) client() *tmux.Client {
	if in.Tmux == nil {
		return &tmux.Client{}
	}

	return in.Tmux
}

func (in Interactive) prefix() string { return cmp.Or(in.Prefix, defaultPrefix) }

// check refuses what a window cannot do.
func (t Turn) check() error {
	var errs []error
	if strings.TrimSpace(t.Prompt) == "" {
		errs = append(errs, errors.New("no prompt"))
	}
	if strings.HasPrefix(strings.TrimSpace(t.Prompt), "/") {
		errs = append(errs, errors.New("a prompt that starts with / is a command of the TUI, not a turn"))
	}
	if t.Exec.Continue {
		errs = append(errs, errors.New("continue: the window and the transcript are found by the session's id; give Session"))
	}
	if t.Exec.Options.MaxTurns > 0 {
		errs = append(errs, errors.New("max turns: only -p has them"))
	}
	if err := t.Exec.check(); err != nil {
		errs = append(errs, err)
	}
	if t.Exec.Session != "" && !sessionIDRe.MatchString(t.Exec.Session) {
		errs = append(errs, fmt.Errorf("%w: %q", ErrSessionID, t.Exec.Session))
	}
	if len(errs) > 0 {
		return fmt.Errorf("claude: interactive: %w", errors.Join(errs...))
	}

	return nil
}

// environ is the whole environment of a new window.
func (t Turn) environ() []string {
	base := t.Environ
	if base == nil {
		base = os.Environ()
	}

	return slices.Concat(base, t.Exec.Env(), t.Env, t.Exec.TelemetryEnv())
}

// newSessionID is a random UUID, as Claude Code's session ids are.
func newSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80

	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// window is the pane of the session's Claude Code: the live one, or that of
// a new window, which goes on with the transcript when there is one. A dead
// pane — its Claude Code exited — and one started with other flags close
// their window first. The pane is found by the transcript it was made for,
// among all of the window: a person may have split one off before it, or
// closed it and stayed. One of another directory or config is an error.
func (in Interactive) window(ctx context.Context, tm *tmux.Client, t Turn, r *TurnResult, dir string, env []string, transcript string) (string, error) {
	label := flagsLabel(t.Exec, dir)
	ps, err := tm.Panes(ctx, r.Window, transcriptOption, flagsOption)
	known := err == nil
	switch {
	case gone(err):
	case err != nil:
		return "", fmt.Errorf("claude: the window: %w", err)
	default:
		i := slices.IndexFunc(ps, func(p tmux.Pane) bool { return p.Options[transcriptOption] != "" })
		if i < 0 {
			return "", fmt.Errorf("%w: tmux session %s", ErrNoPane, r.Window)
		}
		if made := ps[i].Options[transcriptOption]; made != transcript {
			return "", fmt.Errorf("claude: the window of the session writes %s, not %s: another directory or config", made, transcript)
		}
		if !ps[i].Dead && ps[i].Options[flagsOption] == label {
			return ps[i].ID, nil
		}
		if err = tm.KillSession(ctx, r.Window); err != nil && !gone(err) {
			return "", fmt.Errorf("claude: the old window: %w", err)
		}
	}

	session := "--session-id=" + r.Session
	switch _, err = os.Stat(transcript); {
	case err == nil:
		session = "--resume=" + r.Session
	case !errors.Is(err, fs.ErrNotExist):
		return "", fmt.Errorf("claude: the transcript: %w", err)
	case t.Exec.Session != "" && !known:
		return "", fmt.Errorf("%w: %s in %s", ErrNoSession, t.Exec.Session, dir)
	}

	v, err := tmux.Version(ctx)
	if err != nil {
		return "", fmt.Errorf("claude: tmux: %w", err)
	}
	if !tmux.AtLeast(v, tmux.MinVersion) {
		return "", fmt.Errorf("claude: tmux %s: %s or newer is needed", v, tmux.MinVersion)
	}
	// Looked up here: a pane whose program is not there dies with nothing to
	// say.
	bin, err := proc.Find(env, Bin)
	if err != nil {
		return "", fmt.Errorf("claude: %w", err)
	}
	pane, err := tm.NewSession(ctx, tmux.SessionSpec{
		Name:   r.Window,
		Window: "claude",
		Dir:    dir,
		Width:  cmp.Or(in.Width, defaultWidth),
		Height: cmp.Or(in.Height, defaultHeight),
		// A Claude Code that exits leaves its last words for the error.
		PaneOptions: []tmux.Option{
			{Name: "remain-on-exit", Value: "on"}, {Name: transcriptOption, Value: transcript}, {Name: flagsOption, Value: label},
		},
		Env:      env,
		Cmd:      append([]string{bin}, t.Exec.flags(session, true)...),
		Launcher: in.Launcher,
	})
	if err != nil {
		return "", fmt.Errorf("claude: the window: %w", err)
	}

	return pane, nil
}

// startDir is the directory a session started in: the first one its transcript
// names. The lines after it follow the model's cd. Empty is a transcript not
// there yet, or one that names none.
func startDir(transcript string) (string, error) {
	f, err := os.Open(transcript)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("claude: the transcript: %w", err)
	}
	defer f.Close()

	for r := bufio.NewReader(f); ; {
		line, err := readLine(r)
		if e, ok := entryOf(line); ok && e.Cwd != "" {
			return e.Cwd, nil
		}
		if errors.Is(err, io.EOF) {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("claude: the transcript: %w", err)
		}
	}
}

// otherDir reports a session of from continued in dir, which is another
// directory by the same name: Claude Code keeps the transcripts of app-a and
// app_a in one place, and would go on with the conversation of one in the
// files of the other. A from by another name says nothing — the model was
// elsewhere by the first line that has one.
func otherDir(from, dir string) bool {
	if from == dir || projectName(from) != projectName(dir) {
		return false
	}
	a, errA := os.Stat(from)
	b, errB := os.Stat(dir)

	return errA != nil || errB != nil || !os.SameFile(a, b)
}

// flagsLabel is the label of how a window of e starts in dir: its flags, the
// session flag aside, the environment e adds — NoMemory and the like are
// variables, not flags — and dir, which the path of a transcript does not tell
// from another: see otherDir. A hash, so that the instructions and the headers
// of the MCP servers stay out of tmux show-options.
func flagsLabel(e Exec, dir string) string {
	start := slices.Concat(e.flags("", true), []string{"--"}, e.Env(), e.TelemetryEnv(), []string{"--", dir})
	sum := sha256.Sum256([]byte(strings.Join(start, "\x00")))

	return hex.EncodeToString(sum[:16])
}

// ready waits for the input line of the TUI and returns the screen with it.
// The question of trust is answered with TrustDir and is ErrNotTrusted
// without it; a TUI that exits is ErrExited, one without an input line past
// Ready ErrNotReady.
func (in Interactive) ready(ctx context.Context, tm *tmux.Client, r *TurnResult) (string, error) {
	deadline := time.Now().Add(cmp.Or(in.Ready, defaultReady))
	var keyed string // the screen the last key of the menu went on
	var keyedAt time.Time
	for {
		if err := alive(ctx, tm, r); err != nil {
			return "", err
		}
		screen, err := tm.Capture(ctx, r.Pane, 0, false)
		if err != nil {
			return "", fmt.Errorf("claude: the screen: %w", err)
		}
		// The input line first: a conversation on the screen may quote the
		// question.
		switch {
		case readyScreen(screen):
			return screen, nil
		case !trustScreen(screen):
			if time.Now().After(deadline) {
				return "", fmt.Errorf("%w; the last line there: %.80q", ErrNotReady, tmux.Reason(screen))
			}
		case !in.TrustDir:
			return "", ErrNotTrusted
		case time.Now().After(deadline):
			return "", fmt.Errorf("%w: the question stayed past Ready", ErrNotTrusted)
		case screen != keyed || time.Since(keyedAt) > keyAgain:
			// The menu starts on "No, exit": Enter only once the cursor is
			// on yes.
			key := "Down"
			if onChoice(screen, trustYes) {
				key = "Enter"
			}
			if err = tm.SendKeys(ctx, r.Pane, key); err != nil {
				return "", fmt.Errorf("claude: trust: %w", err)
			}
			keyed, keyedAt = screen, time.Now()
		}
		if err = sleep(ctx, pollEvery); err != nil {
			return "", err
		}
	}
}

// readyScreen is the input line of the TUI: a line the cursor starts with
// the footer of a permission mode under it, or between two rules, whatever
// the footer — the plan mode a person switched to has another one. A dialog
// has neither.
func readyScreen(screen string) bool {
	lines := strings.Split(screen, "\n")
	i := inputLine(lines)
	if i < 0 {
		return false
	}
	isRule := func(l string) bool { return strings.HasPrefix(l, rule) }

	return slices.ContainsFunc(lines, isFooter) ||
		i > 0 && isRule(lines[i-1]) && slices.ContainsFunc(lines[i+1:], isRule)
}

// isFooter is the line of the footer of a permission mode. The path of a
// directory may hold the same characters, but not start its line with them.
func isFooter(line string) bool {
	return strings.HasPrefix(strings.TrimSpace(line), modeFooter)
}

// inputLine is the index of the last line the cursor starts — those above
// it are prompts of the conversation — or -1.
func inputLine(lines []string) int {
	for i, l := range slices.Backward(lines) {
		if strings.HasPrefix(l, cursor) {
			return i
		}
	}

	return -1
}

// trustScreen is the menu of the question of trust: both its choices, and no
// footer under them.
func trustScreen(screen string) bool {
	return strings.Contains(screen, trustYes) && strings.Contains(screen, trustNo) &&
		!slices.ContainsFunc(strings.Split(screen, "\n"), isFooter)
}

// onChoice reports whether the cursor of a menu on the screen is on the line
// with choice.
func onChoice(screen, choice string) bool {
	for l := range strings.Lines(screen) {
		if strings.Contains(l, cursor) {
			return strings.Contains(l, choice)
		}
	}

	return false
}

// inputText is the text of the input line on a ready screen, to the rule
// under it.
func inputText(screen string) string {
	lines := strings.Split(screen, "\n")
	start := inputLine(lines)
	if start < 0 {
		return ""
	}
	text := []string{strings.TrimPrefix(lines[start], cursor)}
	for _, l := range lines[start+1:] {
		if strings.HasPrefix(l, rule) || isFooter(l) {
			break
		}
		text = append(text, l)
	}

	return strings.TrimSpace(strings.Join(text, "\n"))
}

// clearInput clears text left in the input line — of a prompt that did not
// get through, or a person's — which the prompt would join. Ctrl-C clears
// it; on an empty line it only asks for another to exit, so it goes only for
// text on the screen.
func clearInput(ctx context.Context, tm *tmux.Client, r *TurnResult, screen string) error {
	if inputText(screen) == "" {
		return nil
	}
	if err := tm.SendKeys(ctx, r.Pane, "C-c"); err != nil {
		return fmt.Errorf("claude: the input line: %w", err)
	}
	if err := sleep(ctx, keySettle); err != nil {
		return err
	}
	screen, err := tm.Capture(ctx, r.Pane, 0, false)
	if err != nil {
		return fmt.Errorf("claude: the screen: %w", err)
	}
	if inputText(screen) != "" {
		return errors.New("claude: the input line keeps text that the prompt would join")
	}

	return nil
}

// alive is nil while the pane of the turn runs, ErrExited with the last
// words of the TUI once it is dead or gone; ErrNoSession too when the words
// say --resume found no transcript.
func alive(ctx context.Context, tm *tmux.Client, r *TurnResult) error {
	ps, err := tm.Panes(ctx, r.Window)
	if err != nil && !gone(err) {
		return fmt.Errorf("claude: the window: %w", err)
	}
	i := slices.IndexFunc(ps, func(p tmux.Pane) bool { return p.ID == r.Pane })
	switch {
	case i < 0:
		return fmt.Errorf("%w: the window is gone", ErrExited)
	case !ps[i].Dead:
		return nil
	}
	reason := lastWords(ctx, tm, r.Pane)
	if strings.HasPrefix(reason, noConversation) {
		return fmt.Errorf("%w: %w with %d: %s", ErrNoSession, ErrExited, ps[i].Status, reason)
	}

	return fmt.Errorf("%w with %d: %s", ErrExited, ps[i].Status, reason)
}

// lastWords is why the TUI in the dead pane exited, by its text: tmux writes
// its line of a dead pane at the bottom of the screen, and the last words of
// a TUI that drew little scroll above it, into the history.
func lastWords(ctx context.Context, tm *tmux.Client, pane string) string {
	out, _ := tm.Capture(ctx, pane, wordsHistory, false)

	return tmux.Reason(out)
}

// turn pastes the prompt and reads the transcript on from where it ended to
// the end of the turn.
func (in Interactive) turn(ctx context.Context, tm *tmux.Client, t Turn, r *TurnResult, transcript string) error {
	offset, err := size(transcript)
	if err != nil {
		return err
	}
	prompt := pasted(t.Prompt)
	if err = tm.Paste(ctx, r.Pane, prompt); err != nil {
		return fmt.Errorf("claude: the prompt: %w", err)
	}
	// The prompt is in the input line: it goes, or the next one would be
	// added to it. A cancel from here on interrupts the turn.
	time.Sleep(pasteSettle)
	enter := func() error {
		if kerr := tm.SendKeys(context.WithoutCancel(ctx), r.Pane, "Enter"); kerr != nil {
			return fmt.Errorf("claude: the prompt: %w", kerr)
		}

		return nil
	}
	if err = enter(); err != nil {
		return err
	}

	tl := &turnTail{path: transcript, offset: offset, r: r, onEntry: t.OnEntry, prompt: promptText(prompt)}
	start := time.Now()
	entered, checked := start, start
	stall := cmp.Or(in.Stall, defaultStall)
	for {
		if err = tl.poll(); err != nil || tl.ended {
			return err
		}
		if time.Since(checked) >= aliveEvery {
			checked = time.Now()
			// Not on ctx: a cancel is for the sleep below, which interrupts,
			// not a failed check.
			if err = alive(context.WithoutCancel(ctx), tm, r); err != nil {
				// The TUI may have written the end of the turn and exited
				// since the last poll.
				if perr := tl.poll(); perr != nil || !tl.ended {
					return err
				}

				return nil
			}
		}
		if slices.Contains(tl.waiting, tl.prompt) { // it is taken: the turn that goes comes to it in its time
			start, entered = time.Now(), time.Now()
		} else if !tl.prompted {
			switch {
			case time.Since(start) > stall && tl.other != "":
				return fmt.Errorf("%w: another prompt came instead: %.80q", ErrStalled, tl.other)
			case time.Since(start) > stall:
				return ErrStalled
			case time.Since(entered) > enterAgain:
				if err = enter(); err != nil {
					return err
				}
				entered = time.Now()
			}
		}
		if err = sleep(ctx, pollEvery); err != nil {
			return interrupt(ctx, tm, tl, err)
		}
	}
}

// cleanPrompt is the prompt without the control characters a terminal does
// not take in a text: tmux drops ESC from a paste, and one before a "!" or a
// "/" would hide it from the checks of the start of the prompt.
func cleanPrompt(prompt string) string {
	prompt = strings.NewReplacer("\r\n", "\n", "\r", "\n").Replace(prompt)

	return strings.Map(func(r rune) rune {
		switch {
		case !unicode.IsControl(r), r == '\n', r == '\t':
			return r
		case unicode.IsSpace(r): // a form feed still parts two words
			return ' '
		}

		return -1
	}, prompt)
}

// pasted is the prompt as it goes into the input line. A "!" at its start
// would switch the TUI to its shell — the prompt would run as a command and
// the turn would never come — so it goes after a space, as -p takes it: as
// text.
func pasted(prompt string) string {
	if strings.HasPrefix(prompt, "!") {
		return " " + prompt
	}

	return prompt
}

// interrupt stops a turn whose ctx is done with Escape, and waits a little
// for the line of the interrupt. It returns cause.
func interrupt(ctx context.Context, tm *tmux.Client, tl *turnTail, cause error) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), interruptWait)
	defer cancel()
	if err := tm.SendKeys(ctx, tl.r.Pane, "Escape"); err != nil {
		return fmt.Errorf("%w (the interrupt: %w)", cause, err)
	}
	for !tl.ended {
		if tl.poll() != nil || sleep(ctx, pollEvery) != nil {
			break
		}
	}

	return cause
}

// turnTail reads the lines of a turn from the transcript: from the prompt on,
// to the end of the turn.
type turnTail struct {
	path     string
	offset   int64
	r        *TurnResult
	onEntry  func(Entry)
	prompt   string   // the prompt, as promptText
	other    string   // the text of a person's prompt that came and is not this one
	waiting  []string // the prompts in the queue of a turn that goes, as promptText
	prompted bool     // the prompt's line came
	ended    bool     // the turn's last line came
}

// poll reads the lines written since the last poll.
func (tl *turnTail) poll() error {
	var err error
	tl.offset, err = tailOnce(tl.path, tl.offset, tl.entry)

	return err
}

func (tl *turnTail) entry(e Entry) {
	if tl.ended {
		return
	}
	if !tl.prompted {
		// A prompt that is not this one — one of an earlier turn that got
		// in late, a person's — is the start of another turn.
		text, ok := promptOf(e)
		if !ok {
			tl.queue(e)

			return
		}
		if promptText(text) != tl.prompt {
			tl.other = text

			return
		}
	}
	tl.prompted = true
	tl.r.Entries = append(tl.r.Entries, e)
	if tl.onEntry != nil {
		tl.onEntry(e)
	}
	switch {
	case isTurnDuration(e):
		tl.r.Duration, tl.ended = time.Duration(e.DurationMS)*time.Millisecond, true
	case isInterrupt(e):
		tl.r.Stop, tl.ended = "interrupted", true
	case e.Type == lineAssistant && e.Message != nil && failedCall(e.Message.Model, e.Error, e.APIErrorStatus, e.APIErrorType, e.IsAPIErrorMessage):
		tl.r.Stop, tl.ended = cmp.Or(e.Error, "api_error"), true
	case e.Type == lineAssistant && e.Message != nil && e.Message.Model != synthetic && e.Message.StopReason != "":
		tl.r.Stop = e.Message.StopReason
	}
}

// queue follows the queue of prompts the TUI keeps while a turn goes: enqueue
// adds one, dequeue takes the first for a turn of its own, remove one the turn
// took in. The prompt's own line comes right after either.
func (tl *turnTail) queue(e Entry) {
	switch text := promptText(e.Content); {
	case e.Type != "queue-operation":
	case e.Operation == "enqueue":
		tl.waiting = append(tl.waiting, text)
	case e.Operation == "dequeue" && len(tl.waiting) > 0:
		tl.waiting = tl.waiting[1:]
	case e.Operation == "remove":
		if i := slices.Index(tl.waiting, text); i >= 0 {
			tl.waiting = slices.Delete(tl.waiting, i, i+1)
		}
	}
}

// promptOf is the text of a person's prompt — the one pasted in — and whether
// the line is one: a user line that starts a turn, or the attachment that
// brings a prompt queued mid-turn to the model. The prompts of others (system
// for a background task done) and the lines of tool results are not.
func promptOf(e Entry) (string, bool) {
	if e.IsMeta || e.IsSidechain {
		return "", false
	}
	switch a := e.Attachment; {
	case e.Type == lineUser && e.TurnOrigin == originHuman:
		return e.Message.Text(), true
	case a != nil && a.Type == "queued_command" && !a.IsMeta && a.Origin.Kind == originHuman:
		return resultText(a.Prompt), true
	}

	return "", false
}

// originHuman is who a prompt typed or pasted into the TUI is of.
const originHuman = "human"

// isInterrupt is the user line Claude Code writes for an interrupt: "[Request
// interrupted by user]", "… for tool use]" — not a person's prompt that says
// so.
func isInterrupt(e Entry) bool {
	return e.Type == lineUser && e.TurnOrigin != originHuman && strings.HasPrefix(e.Message.Text(), "[Request interrupted by user")
}

// pastedTag is a tag Claude Code wraps a long paste in for the model:
// <pasted_content id="…"> and its end.
var pastedTag = regexp.MustCompile(`</?pasted_content[^>]*>`)

// promptText is the words of a prompt, to tell the transcript's line of it:
// Claude Code wraps a long paste in pastedTag, turns tabs into spaces and
// trims it.
func promptText(s string) string {
	return strings.Join(strings.Fields(pastedTag.ReplaceAllString(cleanPrompt(s), " ")), " ")
}

// size is the length of the file, zero when it is not there yet.
func size(path string) (int64, error) {
	st, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("claude: the transcript: %w", err)
	}

	return st.Size(), nil
}

// sleep waits d or until ctx is done, with ctx's error.
func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
