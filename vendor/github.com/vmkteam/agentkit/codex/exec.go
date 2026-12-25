package codex

import (
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/tomledit"
)

// Access is what a run may do on the machine: the sandbox of its commands.
type Access string

const (
	ReadOnly Access = "read_only" // read-only: the commands read, write nothing, reach no network
	Write    Access = "write"     // workspace-write: the commands write in the working directory
	// Full is danger-full-access: no sandbox, for where it cannot start —
	// bubblewrap in a container — and the container is the boundary.
	Full Access = "full"
)

// ErrAccess is an Access that is none of the constants: a word of a config
// that must not turn into the right to write.
var ErrAccess = errors.New("codex: unknown access")

// sandbox is the sandbox of the access; empty is Write's.
func (a Access) sandbox() (string, error) {
	switch a {
	case ReadOnly:
		return string(SandboxReadOnly), nil
	case "", Write:
		return string(SandboxWorkspaceWrite), nil
	case Full:
		return string(SandboxFullAccess), nil
	}

	return "", fmt.Errorf("%w: %q", ErrAccess, a)
}

// MCPServer is an MCP server of a run, over streamable HTTP.
type MCPServer struct {
	Name string // a bare TOML key: letters, digits, _ and -
	URL  string
	// Headers are given as is, or refer to the environment of the process,
	// which Codex reads by name: "Bearer ${TOKEN}" for Authorization, or
	// "${VAR}" as the whole value. A variable inside other text Codex cannot
	// expand, and Args refuses it. A value given as is goes into the
	// arguments.
	Headers map[string]string
	// Allow approves the server's tools in a ReadOnly run too: there they
	// prompt, and nobody answers a prompt of exec.
	Allow bool
}

// Options are the settings of Codex that other harnesses do not have.
type Options struct {
	// Network lets the commands of a Write run reach the network; the
	// workspace-write sandbox cuts it off.
	Network bool
}

// Exec is a one-shot run of codex exec: one turn to the end, the prompt on
// stdin, JSONL on stdout.
type Exec struct {
	Model   string
	Effort  string // one of Efforts; empty is the model's default
	Session string // the thread to continue; empty starts a new one
	// Continue continues the latest thread of the working directory, when
	// there is no Session.
	Continue bool
	Access   Access // empty is Write
	// Instructions are added to the instructions of the run as a developer
	// message, after Codex's own: what the agent keeps to for every turn.
	Instructions string
	// Isolated runs on what was passed only: no user config with its MCP
	// servers and profiles, no execpolicy rules, no AGENTS.md of the project,
	// no apps, plugins or hooks. The login stays. Codex has no switch for the
	// rest: AGENTS.md of the user, in CODEX_HOME, and the skills of the user
	// and the project stay.
	Isolated bool
	MCP      []MCPServer
	// Telemetry leaves Codex's analytics, feedback uploads and update checks
	// as its config says; by default the run turns them off over it.
	Telemetry bool
	Options   Options
}

// telemetryOff are the overrides that turn Codex's analytics, feedback and
// update checks off: 0.175.0 has no variables for them. The trailer Codex
// signs commits with is a setting of the account, which a run cannot reach.
var telemetryOff = []string{
	"-c", "analytics.enabled=false",
	"-c", "feedback.enabled=false",
	"-c", "check_for_update_on_startup=false",
}

// ErrMCP is an MCP server Codex cannot take: a name that is no TOML key, a
// header with a variable inside other text.
var ErrMCP = errors.New("codex: an MCP server Codex cannot take")

var (
	envRef = regexp.MustCompile(`\$\{[A-Za-z_][A-Za-z0-9_]*\}`)
	// envValue is a header Codex can read from its environment: a variable
	// as the whole value, or Bearer and a variable.
	envValue = regexp.MustCompile(`^(Bearer )?\$\{([A-Za-z_][A-Za-z0-9_]*)\}$`)
)

// Args are the arguments of the run, without the prompt: it goes to stdin.
//
// A continued thread is exec resume, which takes no --sandbox and no --color:
// the sandbox goes there as a config override, and the thread's id after --,
// so that an id is never read as a flag. -o is never passed: the result is
// read from stdout, where any environment can read it. Overrides are TOML,
// so their strings are quoted. An Access that is none is ErrAccess, a server
// Codex cannot take ErrMCP.
func (e Exec) Args() ([]string, error) {
	sandbox, err := e.Access.sandbox()
	if err != nil {
		return nil, err
	}
	args := []string{"exec", "--json", flagSandbox, sandbox, "--skip-git-repo-check", "--color", "never"}
	if e.Session != "" || e.Continue {
		args = []string{"exec", "resume", "--json", "--skip-git-repo-check", "-c", "sandbox_mode=" + tomledit.String(sandbox)}
	}
	if e.Model != "" {
		args = append(args, flagModel+"="+e.Model)
	}
	if e.Effort != "" {
		// 0.180.0 warns on stderr that --effort is to be used instead: the
		// releases before it do not have the flag.
		args = append(args, "-c", "model_reasoning_effort="+tomledit.String(e.Effort))
	}
	if e.Instructions != "" {
		args = append(args, "-c", "developer_instructions="+tomledit.String(e.Instructions))
	}
	// Nobody answers a prompt of exec: say so, and the model does not ask.
	args = append(args, "-c", `approval_policy="never"`)
	if !e.Telemetry {
		args = append(args, telemetryOff...)
	}
	if e.Options.Network && sandbox == string(SandboxWorkspaceWrite) {
		args = append(args, "-c", "sandbox_workspace_write.network_access=true")
	}

	if e.Isolated {
		// The user config holds the MCP servers and profiles of the machine;
		// AGENTS.md is read apart from it, and only an empty budget for it
		// keeps it out.
		args = append(args, "--ignore-user-config", "--ignore-rules", "-c", "project_doc_max_bytes=0",
			"--disable", "apps", "--disable", "plugins", "--disable", "hooks")
	}

	for _, s := range e.MCP {
		mcp, err := mcpArgs(s, e.Access)
		if err != nil {
			return nil, err
		}
		args = append(args, mcp...)
	}

	switch {
	case e.Session != "":
		return append(args, "--", e.Session, "-"), nil
	case e.Continue:
		return append(args, "--last", "-"), nil
	}

	return append(args, "-"), nil
}

// NoSession reports whether the stderr of a failed exec resume says the
// thread to continue is not there: no rollout of it under CODEX_HOME.
func NoSession(stderr string) bool {
	return strings.Contains(stderr, "no rollout found for thread")
}

// mcpArgs are the overrides of one MCP server. Codex reads a token from its
// environment by the name of the variable: bearer_token_env_var for
// "Bearer ${X}", env_http_headers for a whole "${X}".
//
// A tool of an MCP server asks for approval, which nobody gives in exec: the
// tools of a server the run was given are approved, unless the run is
// read-only and the server does not Allow them — there they prompt, and the
// call is refused, said explicitly so that a server of the user by the same
// name does not approve them.
func mcpArgs(s MCPServer, access Access) ([]string, error) {
	if !tomledit.Bare(s.Name) {
		return nil, fmt.Errorf("%w: the server name %q is not a bare TOML key", ErrMCP, s.Name)
	}
	key := mcpServers + "." + s.Name + "."
	approval := ToolsApprove
	if access == ReadOnly && !s.Allow {
		approval = ToolsPrompt
	}
	args := []string{"-c", key + "url=" + tomledit.String(s.URL), "-c", key + "default_tools_approval_mode=" + tomledit.String(string(approval))}

	literal, fromEnv := map[string]string{}, map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(s.Headers)) {
		value := s.Headers[name]
		m := envValue.FindStringSubmatch(value)
		switch {
		case !envRef.MatchString(value):
			literal[name] = value
		case m != nil && m[1] == "":
			fromEnv[name] = m[2]
		case m != nil && strings.EqualFold(name, "Authorization"):
			args = append(args, "-c", key+"bearer_token_env_var="+tomledit.String(m[2]))
		default:
			return nil, fmt.Errorf("%w: %s of %s: a variable is the whole value or Bearer ${X} of Authorization", ErrMCP, name, s.Name)
		}
	}
	if len(fromEnv) > 0 {
		args = append(args, "-c", key+"env_http_headers="+tomledit.Inline(fromEnv))
	}
	if len(literal) > 0 {
		args = append(args, "-c", key+"http_headers="+tomledit.Inline(literal))
	}

	return args, nil
}
