package agentkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/proc"
	"github.com/vmkteam/agentkit/opencode"
)

// Access is what an agent may do on the machine it runs on. The harness
// package turns it into the harness's own permissions.
type Access string

const (
	// ReadOnly reads and searches: no edits, no commands that change anything,
	// and no code of the project that its config makes the harness run — its
	// hooks, its plugins. Claude Code and opencode have no shell then, so not
	// even git show runs: what the agent is to review goes in the prompt.
	// opencode leaves the project's config off to keep its plugins from
	// running, and its AGENTS.md goes with it: Instructions take its place.
	// A session of opencode with rules of its own is not continued, for they
	// would win, and neither is the latest one, as it is not known which it is:
	// opencode.ErrSessionRules.
	ReadOnly Access = "read_only"
	// Write edits the working directory and runs commands without asking.
	Write Access = "write"
	// Full is Write without the harness's own sandbox, for where the sandbox
	// cannot start — Codex in a container, whose isolation is the container.
	Full Access = "full"
)

// MCPServer is an MCP server of a run, over streamable HTTP.
type MCPServer struct {
	Name string
	URL  string
	// Headers may refer to variables of the run's environment as ${NAME}:
	// "Bearer ${TOKEN}" with TOKEN in Spec.Env keeps the token out of the
	// arguments, which anyone on the machine can list. A value given as is
	// goes into them.
	Headers map[string]string
	// Allow lets a ReadOnly run call the server's tools, which it denies
	// with everything that is not reading. Write and Full call them anyway.
	Allow bool
}

// mcpServers are servers as the package of a harness has them: the same
// struct in each.
func mcpServers[T ~struct {
	Name    string
	URL     string
	Headers map[string]string
	Allow   bool
}](servers []MCPServer) []T {
	out := make([]T, 0, len(servers))
	for _, m := range servers {
		out = append(out, T(m))
	}

	return out
}

// Spec is a one-shot run of a harness without a terminal: one turn to its end.
type Spec struct {
	Harness Harness
	Dir     string // the agent's working directory; empty is the current one
	Prompt  string // goes to stdin, never to the arguments
	Model   string // empty is the harness's default
	Effort  string // a level of the harness; empty is the model's default; opencode needs Model for it
	Access  Access // empty is Write
	// Instructions are what the agent keeps to for the run, apart from the
	// task in Prompt: a role, rules of the answer. Claude Code and Codex add
	// them to the system prompt, and take them in an argument: one that
	// whoever lists the processes of the machine sees, up to 100 KiB long.
	// opencode, which takes no text there, puts them before the prompt in the
	// message.
	Instructions string

	Session string // a session of the harness to continue; empty starts a new one
	// Continue continues the latest session of Dir — the one a person or an
	// earlier run left there —, and starts one when there is none. Not with
	// Session. The sessions of a harness are by directory as it sees it: in
	// Docker every Dir is /work, and with one Home for all projects the latest
	// is of any.
	Continue bool
	// Spent is what earlier runs of the session already accounted for: a
	// harness that reports a continued session as a whole has it subtracted —
	// Codex its tokens, and the cost by them; Claude Code its APIDuration, and
	// in some releases the tokens and the cost. opencode reports the run alone.
	// Pass it with every continued run, Spent.Add of the runs before: which of
	// them count so is not the caller's to know. It is of the session that is
	// continued: with Continue, of the latest one — a session nobody here
	// accounted for is reported whole.
	Spent Spent

	// Isolated runs on what was passed only: no MCP servers, memory, settings
	// or instructions of the project, and of the machine as far as the
	// harness lets — Codex keeps the user's AGENTS.md and the skills of the
	// user and of the project, opencode the user's config. The harness's login
	// stays.
	Isolated bool
	MCP      []MCPServer
	// Telemetry leaves the harness's telemetry, error reports, update checks
	// and sharing of sessions as it is set up. By default the run turns them
	// off over the environment, Env included, and over the user's config.
	Telemetry bool
	// Attribution leaves the harness's signature on commits and pull requests
	// as it is set up: Claude Code's Co-Authored-By. By default the run
	// removes it. Codex signs by a setting of the account, which a run cannot
	// reach; opencode does not sign.
	Attribution bool
	// Timeout ends the run, as a done ctx does; zero is none. A negative one —
	// time.Until of a deadline that has passed — is over before the start.
	Timeout time.Duration
	// OnEvent gets the progress of the run as it goes; nil is none. It is
	// never called concurrently.
	OnEvent func(Event)
	// Stdout gets a copy of what the harness prints, byte for byte as it
	// comes: the stream a failed run leaves for a debug bundle; nil is none.
	// It is the run's own, not of a second command such as opencode's export;
	// of a turn of Claude Code in tmux, the lines of its transcript. A write
	// that fails ends the copy, not the run.
	Stdout io.Writer

	// Env is KEY=VALUE added to the run's environment over the Executor's: the
	// key of a profile, the values of ${NAME} in MCP headers. It goes in
	// Cmd.Env, over what the harness package sets: what was asked for wins.
	// Telemetry and opencode's isolation switches take precedence over Env.
	// opencode's config text, opencode.ConfigEnv, is the base
	// the run puts its config over. Without it there, a Host gives its own —
	// any other Executor, a wrapper of Host too, gives none, so put it here.
	Env []string
	// Exec is where the harness runs; nil is Host{}. A service with secrets in
	// its environment runs it in Host{Env: …} with a filtered list.
	Exec Executor

	// Claude are the settings only Claude Code has. Claude.Interactive runs
	// the turn in the TUI in a tmux window that stays for the next turn and
	// for a person, instead of -p: on Host only, without Continue and
	// MaxTurns, with an estimated cost.
	Claude claude.Options
	// Codex are the settings only Codex has.
	Codex codex.Options
	// Opencode are the settings only opencode has.
	Opencode opencode.Options
}

// ErrNoSession is a Spec.Session the harness does not have: of another
// machine, of a data directory or a container that is gone, a mistyped id.
// The run did not happen; a new session is the way on. The Result is there,
// without a Session, and empty for opencode, which finds out before the
// start. Continue is never it: with no session in the directory, each
// harness starts a new one.
var ErrNoSession = errors.New("agentkit: no such session")

// Result is what a run did. A failed run has one too: its tokens and money
// were spent all the same.
type Result struct {
	Harness Harness
	// Session is the harness's session: Spec.Session continues it.
	Session string
	Model   string // the model's id, not the alias it was asked by
	Text    string // the agent's last message
	// Texts are the agent's messages in order, the last one included: what
	// it said along the way. Claude Code — the main loop's, not a subagent's.
	Texts []string
	// Turns are as the harness counts them: Claude Code its agentic steps,
	// Codex its turns — one a run, opencode its steps — one a model call.
	Turns int
	Usage Usage // of this run: a continued session gives the difference, not the total
	Cost  Cost
	// Models are Usage and Cost by the model's id. Claude Code tells every
	// model of the run, subagents' and compaction's included — but of a
	// continued session without the count of the process, only the run's
	// total under Model; Codex and opencode run one — Model, and none while
	// Model is not known.
	Models map[string]ModelUse
	// Duration is from the start of the process to its end.
	Duration time.Duration
	// APIDuration is the time in calls of the model, where the harness tells:
	// Claude Code. A continued session gives it less Spec.Spent.APIDuration.
	APIDuration time.Duration
	// Stop is why the run stopped, in the harness's words.
	Stop string
}

// oneModel is the Models of a harness that runs one model: Model's, when it
// is known and the run spent something.
func oneModel(r *Result) map[string]ModelUse {
	if r.Model == "" || (r.Usage == Usage{} && r.Cost.USD == 0) {
		return nil
	}

	return map[string]ModelUse{r.Model: {Usage: r.Usage, Cost: r.Cost}}
}

// nothingSpent is the Result of a run that ended before its harness started.
func nothingSpent(h Harness) *Result {
	return &Result{Harness: h, Cost: Cost{Source: Reported}}
}

// Add is s with the run r accounted, for the next run of the same session.
func (s Spent) Add(r *Result) Spent {
	if r == nil {
		return s
	}

	return Spent{Usage: s.Usage.Add(r.Usage), USD: s.USD + r.Cost.USD, APIDuration: s.APIDuration + r.APIDuration}
}

// Run starts the harness and waits for the end of its turn. A failure of the
// harness or the model is a *Failure, and the Result is not nil with it. A
// cancel or the Timeout ends the run with ctx.Err() in the error's chain, so
// ReasonOf tells it from a failure; the Result is not nil then either. An
// error before the start — a wrong Spec — comes without a Result.
func Run(ctx context.Context, s Spec) (*Result, error) {
	if err := s.check(); err != nil {
		return nil, err
	}
	if s.Timeout != 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, s.Timeout)
		defer cancel()
	}
	if err := ctx.Err(); err != nil { // nothing to start, and nothing spent
		return nothingSpent(s.Harness), fmt.Errorf("agentkit: %w", err)
	}
	// Said, not left empty: only a process of this host is in the current
	// directory by itself. A container would run in one of the image, without
	// the project.
	s.Dir = cmp.Or(s.Dir, ".")

	var r *Result
	var err error
	switch s.Harness {
	case Claude:
		r, err = runClaude(ctx, s)
	case Codex:
		r, err = runCodex(ctx, s)
	case Opencode:
		r, err = runOpencode(ctx, s)
	}
	if r != nil && r.Duration > 0 && ctx.Err() != nil && r.Usage == (Usage{}) && r.Cost.USD == 0 {
		// The harness tells what it spent at the end of a call of the model:
		// one stopped before that was paid for all the same.
		r.Cost = Cost{Source: Unknown}
	}

	return r, err
}

// instructionsMax is how long Spec.Instructions may be for a harness that
// takes them in an argument: under Linux's 128 KiB for one, with room for
// the flag and the escapes of TOML.
const instructionsMax = 100 << 10

// check finds what would fail only after the harness started, or not at all.
func (s Spec) check() error {
	var errs []error
	switch s.Harness {
	case Claude, Codex, Opencode:
	default:
		errs = append(errs, fmt.Errorf("unknown harness %q", s.Harness))
	}
	if strings.TrimSpace(s.Prompt) == "" {
		errs = append(errs, errors.New("no prompt"))
	}
	if s.Continue && s.Session != "" {
		errs = append(errs, errors.New("continue and a session: one or the other"))
	}
	// A session or a model from storage or a request must not turn into a flag
	// of the harness: --dangerously-bypass-approvals-and-sandbox, --last.
	if strings.HasPrefix(s.Session, "-") {
		errs = append(errs, fmt.Errorf("session %q: not an id", s.Session))
	}
	if strings.HasPrefix(s.Model, "-") {
		errs = append(errs, fmt.Errorf("model %q: not a name", s.Model))
	}
	if s.Harness != Opencode && len(s.Instructions) > instructionsMax {
		errs = append(errs, fmt.Errorf("instructions: %d bytes, over %d: they go in an argument", len(s.Instructions), instructionsMax))
	}
	switch s.Access {
	case "", ReadOnly, Write, Full:
	default:
		errs = append(errs, fmt.Errorf("unknown access %q", s.Access))
	}
	names := make(map[string]bool, len(s.MCP))
	for _, m := range s.MCP {
		switch {
		case m.Name == "" || m.URL == "":
			errs = append(errs, fmt.Errorf("MCP server %q: a name and a URL are needed", m.Name))
		case names[m.Name]:
			errs = append(errs, fmt.Errorf("MCP server %q: the name is taken", m.Name))
		}
		names[m.Name] = true
	}
	for i, kv := range s.Env {
		if k, _, ok := strings.Cut(kv, "="); !ok || k == "" {
			// Not what it is: it may be a secret passed without its name.
			errs = append(errs, fmt.Errorf("env %d: not KEY=VALUE", i))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("agentkit: spec: %w", errors.Join(errs...))
	}

	return nil
}

// exec runs c where the spec says and hands each line of stdout to line, one
// at a time, whichever goroutine of the Executor writes. A long line is still
// one line — the one with the cost comes after the output of the tools — but
// for one over 64 MiB, which is dropped. A last line cut off by the end of the
// process is handed over too.
func (s Spec) exec(ctx context.Context, c Cmd, line func([]byte)) (time.Duration, error) {
	ex := s.executor()
	w := proc.NewLines(line)
	var out io.Writer = w
	if s.Stdout != nil {
		out = io.MultiWriter(w, &stdoutCopy{w: s.Stdout})
	}

	start := time.Now()
	err := ex.Exec(ctx, c, out)
	w.Flush()

	return time.Since(start), err
}

// lookupTimeout is how long a second command of a run may take — the export
// of an opencode session, the rollout of a Codex thread, a login status: it
// reads what is on disk and prints it, and a stuck one must not hold a run.
const lookupTimeout = 30 * time.Second

// lookup runs c, a second command of a run, through ex with a deadline of its
// own. Past it the error says so in words and does not wrap
// context.DeadlineExceeded: ReasonOf would take it for the caller's Timeout.
func lookup(ctx context.Context, ex Executor, c Cmd, w io.Writer, timeout time.Duration) error {
	lctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	err := ex.Exec(lctx, c, w)
	if err != nil && ctx.Err() == nil && lctx.Err() != nil {
		late := fmt.Errorf("agentkit: %s: no answer in %v", c.Bin, timeout)
		if errors.Is(err, ErrContainerCleanup) {
			return fmt.Errorf("%w: %w: %s", late, ErrContainerCleanup, err.Error())
		}

		return late
	}

	return err
}

// stdoutCopy writes to w until a write fails, and never fails itself: the
// copy is for the record, and a full disk must not end the run. An Executor
// may write from more than one goroutine.
type stdoutCopy struct {
	mu     sync.Mutex
	w      io.Writer
	failed bool
}

func (c *stdoutCopy) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if !c.failed {
		if _, err := c.w.Write(p); err != nil {
			c.failed = true
		}
	}

	return len(p), nil
}

// continues reports whether the run goes on with a session: what was spent
// before may be in the harness's count.
func (s Spec) continues() bool {
	return s.Session != "" || s.Continue
}

// absDir is the working directory of the run as an absolute path, for a
// harness that reports paths in it; empty when it cannot be had — the paths
// are then shown whole.
func (s Spec) absDir() string {
	dir, _ := filepath.Abs(s.Dir)

	return dir
}

// executor is where the spec runs its commands.
func (s Spec) executor() Executor {
	if s.Exec == nil {
		return Host{}
	}

	return s.Exec
}

// runError is the error of a run from what the harness said — f, the failure
// it reported, and finished, whether it reported the end of a turn — and err,
// how its process ended:
//
//   - a reported failure, joined with the process's error, so that the exit
//     code stays in the chain;
//   - a cancel or a deadline: the caller asked for it, and ReasonOf tells it
//     from a failure;
//   - a finished turn is a success whatever the exit code: the answer is
//     there and paid for;
//   - a process that exited well without a word ended too early;
//   - a process that failed without a word is classified by its stderr.
//
// classify is the harness's reading of a failure text.
func runError(err error, f *Failure, finished bool, classify func(text string) *Failure) error {
	var ee *ExitError
	switch {
	case f != nil && err != nil:
		return fmt.Errorf("%w: %w", f, err)
	case f != nil:
		return f
	case err != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		return err
	case finished:
		return nil
	case err == nil:
		return classify("the run ended without a result")
	case errors.As(err, &ee) && !ee.Signal:
		return fmt.Errorf("%w: %w", classify(ee.Stderr), err)
	}

	return err
}
