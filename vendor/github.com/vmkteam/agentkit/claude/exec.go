package claude

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// Access is what a run may do on the machine.
type Access string

const (
	// ReadOnly reads and searches the working directory: no edits, no shell —
	// git show does not run, so what the agent is to look at besides the
	// files, a diff, goes into the prompt; for a shell, Write with
	// Options.DisallowedTools. The settings of the project are not read, its
	// hooks among them.
	ReadOnly Access = "read_only"
	// Write does anything without asking.
	Write Access = "write"
	// Full is Write: Claude Code has no sandbox to turn off.
	Full Access = "full"
)

// ErrAccess is an Exec with an access Claude Code has none of: a typo of
// ReadOnly would run as Write.
var ErrAccess = errors.New("claude: not an access")

// The built-in tools this package names: the names of hooks' matchers and of
// Options.
const (
	ToolBash            = "Bash"
	ToolPowerShell      = "PowerShell"
	ToolEdit            = "Edit"
	ToolWrite           = "Write"
	ToolNotebookEdit    = "NotebookEdit"
	ToolAskUserQuestion = "AskUserQuestion"
	ToolExitPlanMode    = "ExitPlanMode"
)

// readOnlyDenied are the built-in tools that change files or run commands.
// --restricted keeps the file tools and only denies their use, so the model
// would spend turns trying them; it takes the shells away unless Tools names
// them, and the denial keeps them away even then.
var readOnlyDenied = []string{ToolEdit, ToolWrite, ToolNotebookEdit, ToolBash, ToolPowerShell}

// readOnlyTools are the built-in tools of a read-only run and of its
// subagents, besides those Options.AllowedTools names. A list of what to deny
// would miss the tools of the next release, and dontAsk denies only what would
// ask: on 2.1.353 SendMessage went through — to a session of the machine that
// may write — and ScheduleWakeup, which holds the process for an hour.
var readOnlyTools = []string{"Read", "Glob", "Grep", "Agent", "Skill", "ToolSearch"}

// wakeups are the tools that start the agent again later: -p waits for them.
var wakeups = []string{"ScheduleWakeup", "CronCreate"}

// MCPServer is an MCP server of a run, over streamable HTTP.
type MCPServer struct {
	Name string
	URL  string
	// Headers may refer to the environment of the process: "Bearer ${TOKEN}".
	// Claude Code expands it, so the secret stays out of the arguments; a
	// value given as is goes into them.
	Headers map[string]string
	// Allow lets a ReadOnly run call the server's tools: there whatever is
	// not allowed is denied, as nobody answers a prompt of -p. The rule is
	// mcp__<name>, the name with what is not a letter, a digit, _ or - as _,
	// as Claude Code names the tools.
	Allow bool
}

// Options are the settings of Claude Code that other harnesses do not have.
type Options struct {
	// NoBackgroundTasks keeps the agent from starting shell commands and
	// subagents that outlive its turn, and from setting itself a wakeup: a
	// one-shot run would end with them still running, or wait for them — for
	// a wakeup up to an hour, its answer ready.
	NoBackgroundTasks bool
	// MaxTurns ends the run after so many agentic turns; zero is no limit.
	MaxTurns int
	// Tools are the built-in tools the model gets; nil is the default set —
	// under ReadOnly those that read, and what AllowedTools names — and an
	// empty list is none.
	Tools []string
	// DisallowedTools are denied, by name or by rule: "Bash(git push:*)".
	DisallowedTools []string
	// AllowedTools are allowed without asking, by name or by rule:
	// "WebSearch", "Bash(git log:*)" — for a ReadOnly run, which denies
	// whatever would ask. A denial wins: under ReadOnly the edits and the
	// shell stay denied whatever is allowed; for a shell, Write with
	// DisallowedTools.
	AllowedTools []string
	// NoMemory runs without the auto memory of the project — what the agent
	// noted in earlier sessions and reads at the start — and keeps the rest
	// of the machine's setup, which Isolated drops too.
	NoMemory bool
	// Interactive runs the turn in the TUI in a tmux window instead of -p:
	// the window stays for the next turn of the session and for a person to
	// attach. Exec ignores it.
	Interactive *Interactive
}

// Exec is a one-shot run of claude -p: one turn to the end, the prompt on
// stdin, stream-json on stdout.
type Exec struct {
	Model   string // an alias ("sonnet") or a full id; empty is the default
	Effort  string // one of Efforts; empty is the model's default
	Session string // the session to continue; empty starts a new one
	// Continue continues the latest session of the working directory, when
	// there is no Session.
	Continue bool
	Access   Access // empty is Write
	// Instructions are added to the system prompt of the run, after Claude
	// Code's own: what the agent keeps to for every turn.
	Instructions string
	// Isolated runs on what was passed only: no settings, CLAUDE.md, skills,
	// plugins, hooks or memory of the project or the machine, no MCP servers
	// but MCP. The login stays.
	Isolated bool
	MCP      []MCPServer
	// Telemetry leaves Claude Code's telemetry, error reports, update checks
	// and the rest of its nonessential traffic as its environment says; by
	// default TelemetryEnv turns them off. Its feature settings, downloads of
	// plugins and built-in gh go with them.
	Telemetry bool
	// Attribution leaves the Co-Authored-By trailer of commits and the line
	// under pull requests as the settings say; by default they are empty.
	Attribution bool
	Options     Options
}

// telemetryOff turns off what Claude Code sends besides the calls of the
// model: the umbrella switch, and the ones it stands for, should a release
// rename it. The umbrella also drops the feature settings, plugin downloads
// and the built-in gh, which a run without a terminal does without.
var telemetryOff = []string{
	"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1",
	"DISABLE_TELEMETRY=1",
	"DISABLE_ERROR_REPORTING=1",
	"DISABLE_AUTOUPDATER=1",
	"DISABLE_FEEDBACK_COMMAND=1",
	"DISABLE_BUG_COMMAND=1",
}

// Args are the arguments of the run, without the prompt: it goes to stdin.
//
// The output is stream-json in every case: the final result alone is lost
// when the process fails, and with it the session and the money spent. A flag
// with a value is always one argument, --flag=value: Claude Code takes the
// arguments after a list flag into the list. An Access that is none of the
// constants is ErrAccess.
func (e Exec) Args() ([]string, error) {
	if err := e.check(); err != nil {
		return nil, err
	}
	var session string
	switch {
	case e.Session != "":
		session = "--resume=" + e.Session
	case e.Continue:
		session = "--continue"
	}

	return append([]string{"-p", "--output-format=stream-json", "--verbose"}, e.flags(session, false)...), nil
}

// check refuses what would run as something else.
func (e Exec) check() error {
	switch e.Access {
	case "", ReadOnly, Write, Full:
		return nil
	}

	return fmt.Errorf("%w: %q", ErrAccess, e.Access)
}

// tuiDenied are the tools that wait for a person's answer: in a window
// nobody watches they would hold the turn for good.
var tuiDenied = []string{ToolAskUserQuestion, ToolExitPlanMode}

// flags are the arguments of a one-shot run and of a TUI without what is
// -p's own: session is the flag of the session, if any.
func (e Exec) flags(session string, tui bool) []string {
	var args []string
	if e.Model != "" {
		args = append(args, "--model="+e.Model)
	}
	if e.Effort != "" {
		args = append(args, "--effort="+e.Effort)
	}
	if session != "" {
		args = append(args, session)
	}
	if e.Instructions != "" {
		args = append(args, "--append-system-prompt="+e.Instructions)
	}

	denied := e.Options.DisallowedTools
	if e.Access == ReadOnly {
		// --restricted takes the shell and the code-running tools away and
		// gives Glob and Grep to search with; dontAsk denies whatever would
		// ask: nobody answers a prompt of -p, nor of a window nobody
		// watches.
		args = append(args, "--restricted", "--permission-mode=dontAsk")
		denied = union(readOnlyDenied, denied)
	} else {
		args = append(args, "--permission-mode=bypassPermissions")
	}
	if tui {
		denied = union(denied, tuiDenied)
	}
	if e.Options.NoBackgroundTasks {
		denied = union(denied, wakeups)
	}
	if tools := e.tools(); tools != nil {
		args = append(args, "--tools="+strings.Join(tools, ","))
	}
	if allowed := e.allowed(); len(allowed) > 0 {
		args = append(args, "--allowedTools="+strings.Join(allowed, ","))
	}
	if len(denied) > 0 {
		args = append(args, "--disallowedTools="+strings.Join(denied, ","))
	}
	if e.Options.MaxTurns > 0 {
		args = append(args, "--max-turns="+strconv.Itoa(e.Options.MaxTurns))
	}

	if e.Isolated {
		// No setting sources: no settings files, and with them no CLAUDE.md,
		// skills, plugins or hooks of the user or the project. --safe-mode
		// would also drop the servers of --mcp-config.
		args = append(args, "--setting-sources=")
	}
	if settings := e.settings(tui); settings != "" {
		// Settings of the flag apply with no setting sources too, and over
		// the user's.
		args = append(args, "--settings="+settings)
	}
	// The machine's MCP servers never come along: a run gets those it was
	// given.
	args = append(args, "--strict-mcp-config")
	if len(e.MCP) > 0 {
		args = append(args, "--mcp-config="+mcpConfig(e.MCP))
	}

	return args
}

// settings are the JSON of --settings, empty for none: no signature unless
// Attribution, and for a TUI no warning about bypassing permissions — it asks
// at every start, and its cursor starts on "No, exit".
func (e Exec) settings(tui bool) string {
	s := make(map[string]any)
	if !e.Attribution {
		s["attribution"] = map[string]string{"commit": "", "pr": ""}
		// The key attribution replaced, still read.
		s["includeCoAuthoredBy"] = false
	}
	if tui {
		s["skipDangerousModePermissionPrompt"] = true
	}
	if len(s) == 0 {
		return ""
	}

	return string(parse.Encode(s))
}

// Env is the environment the run adds over the one it runs in.
func (e Exec) Env() []string {
	var env []string
	switch {
	case e.Isolated:
		// Memory and CLAUDE.md are read apart from the settings: say so
		// explicitly, should a release stop tying them to the sources.
		env = append(env, noMemory, "CLAUDE_CODE_DISABLE_CLAUDE_MDS=1")
	case e.Options.NoMemory:
		env = append(env, noMemory)
	}
	if e.Options.NoBackgroundTasks {
		env = append(env, "CLAUDE_CODE_DISABLE_BACKGROUND_TASKS=1")
	}

	return env
}

// noMemory turns the auto memory off.
const noMemory = "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1"

// tools are the built-in tools of the run, nil for Claude Code's own set.
func (e Exec) tools() []string {
	if e.Options.Tools != nil || e.Access != ReadOnly {
		return e.Options.Tools
	}
	tools := slices.Clone(readOnlyTools)
	for _, rule := range e.Options.AllowedTools {
		name, _, _ := strings.Cut(rule, "(")
		if !strings.HasPrefix(name, "mcp__") && !slices.Contains(readOnlyDenied, name) {
			tools = union(tools, []string{name})
		}
	}

	return tools
}

// allowed are AllowedTools and the tools of the servers that Allow them: a
// server's tools are mcp__<name>__<tool>, and its name alone is all of them.
func (e Exec) allowed() []string {
	var servers []string
	for _, s := range e.MCP {
		if s.Allow {
			servers = append(servers, "mcp__"+notInToolName.ReplaceAllString(s.Name, "_"))
		}
	}

	return union(e.Options.AllowedTools, servers)
}

// notInToolName is what Claude Code replaces with _ in the name of a server
// to name its tools: a dot or a comma in it would not match, or would split
// the list of the flag.
var notInToolName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// TelemetryEnv is the environment that turns telemetry off, none with
// Telemetry. Unlike Env it goes over the caller's environment, not under it:
// a variable of the machine must not turn telemetry back on unasked.
func (e Exec) TelemetryEnv() []string {
	if e.Telemetry {
		return nil
	}

	return slices.Clone(telemetryOff)
}

// mcpConfig is the --mcp-config JSON. Header values go as they are: a
// ${VAR} in them is for Claude Code to expand from its environment.
func mcpConfig(servers []MCPServer) string {
	cfg := struct {
		MCPServers map[string]MCPConfig `json:"mcpServers"`
	}{MCPServers: make(map[string]MCPConfig, len(servers))}
	for _, s := range servers {
		cfg.MCPServers[s.Name] = MCPConfig{Type: "http", URL: s.URL, Headers: s.Headers}
	}

	return string(parse.Encode(cfg))
}

// union is a then the items of b not in a.
func union(a, b []string) []string {
	out := slices.Clone(a)
	for _, s := range b {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}

	return out
}
