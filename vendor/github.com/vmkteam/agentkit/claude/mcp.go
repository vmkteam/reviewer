package claude

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/parse"
	"github.com/vmkteam/agentkit/internal/proc"
)

// MCPScope is where Claude Code keeps an MCP server.
type MCPScope string

const (
	// MCPLocal is a project on this machine only: in the global config, under
	// the real path of the project's git root, or of its directory outside git.
	MCPLocal MCPScope = "local"
	// MCPProject is a project, for git: .mcp.json of the directory.
	MCPProject MCPScope = "project"
	// MCPUser is every project of the person: in the global config.
	MCPUser MCPScope = "user"
)

func (s MCPScope) valid() bool { return s == MCPLocal || s == MCPProject || s == MCPUser }

// MCP is a set of MCP servers Claude Code keeps: those of Scope for the
// project in Dir. Env is the environment of that Claude Code, nil for this
// process's: CLAUDE_CONFIG_DIR and HOME there tell its config. For a Claude
// Code run with an environment of its own — a Host with its Env — it is that
// one, or the servers go to the config of another.
type MCP struct {
	Dir   string
	Scope MCPScope
	Env   []string
}

// MCPConfig is an MCP server as Claude Code keeps it: by URL over HTTP or
// SSE, or a command on this machine over stdio.
type MCPConfig struct {
	Type string `json:"type,omitempty"` // http, sse, ws, stdio; none is stdio
	URL  string `json:"url,omitempty"`
	// Headers and Env go to claude mcp in its arguments, which other users of
	// the machine see in ps: a secret goes as ${VAR}, which Claude Code
	// expands at each connection, or through HeadersHelper.
	Headers map[string]string `json:"headers,omitempty"`
	// HeadersHelper is a command that prints headers as a JSON object, run
	// at each connection: a token that changes stays out of the file.
	HeadersHelper string            `json:"headersHelper,omitempty"`
	Command       string            `json:"command,omitempty"`
	Args          []string          `json:"args,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
}

// mcpNotFound is what claude mcp remove says of a name it has not.
const mcpNotFound = "No MCP server named"

// Add puts srv under name, in place of a server there: claude mcp remove,
// then claude mcp add-json. An add claude refuses leaves no server under
// name, so what it would refuse for sure — a URL type without a URL, stdio
// without a command — is refused before the remove. It runs claude on this
// machine, which locks the global config its running sessions write too.
func (m MCP) Add(ctx context.Context, name string, srv MCPConfig) error {
	if err := srv.check(); err != nil {
		return err
	}
	if _, err := m.Remove(ctx, name); err != nil {
		return err
	}
	_, err := m.claude(ctx, "add-json", "-s", string(m.Scope), "--", name, string(parse.Encode(srv)))

	return err
}

// Remove takes the server under name out, and reports whether it was there:
// one that is not is no error.
func (m MCP) Remove(ctx context.Context, name string) (bool, error) {
	if err := m.check(name); err != nil {
		return false, err
	}
	stderr, err := m.claude(ctx, "remove", "-s", string(m.Scope), "--", name)
	if err != nil && strings.Contains(stderr, mcpNotFound) { // a warning may come first
		return false, nil
	}

	return err == nil, err
}

// check refuses what claude mcp would: a scope it has not, and a name of
// other characters than letters, digits, _ and -.
func (m MCP) check(name string) error {
	if !m.Scope.valid() {
		return fmt.Errorf("claude: not an MCP scope: %q", m.Scope)
	}
	if name == "" || notInToolName.MatchString(name) {
		return fmt.Errorf("claude: not an MCP server name: %q", name)
	}

	return nil
}

// check refuses a server Claude Code cannot connect to: a URL type without a
// URL, stdio without a command. A type of a later version passes.
func (srv MCPConfig) check() error {
	switch srv.Type {
	case "http", "sse", "ws":
		if srv.URL == "" {
			return fmt.Errorf("claude: an MCP server of type %s without a URL", srv.Type)
		}
	case "", "stdio":
		if srv.Command == "" {
			return errors.New("claude: an MCP server of stdio without a command")
		}
	}

	return nil
}

// mcpStderrTail is how much of what claude mcp said an error keeps, in bytes.
const mcpStderrTail = 64 << 10

// claude runs claude mcp in Dir with Env, the claude of its PATH, and returns
// its stderr: what it says of a failure.
func (m MCP) claude(ctx context.Context, args ...string) (string, error) {
	env := m.Env
	if env == nil {
		env = os.Environ()
	}
	bin, err := proc.Find(env, Bin)
	if err != nil {
		return "", fmt.Errorf("claude: %w", err)
	}
	cmd := proc.Command(ctx, bin, append([]string{"mcp"}, args...)...)
	cmd.Dir, cmd.Env = m.Dir, slices.Clip(env)
	if dir, aerr := filepath.Abs(m.Dir); aerr == nil {
		cmd.Env = append(cmd.Env, "PWD="+dir) // os/exec sets it only with the environment of this process
	}
	stderr := proc.NewTail(mcpStderrTail)
	cmd.Stderr = stderr
	err = proc.Run(cmd)
	said := stderr.String()
	if err != nil {
		return said, fmt.Errorf("claude mcp %s: %w: %s", args[0], err, said)
	}

	return said, nil
}

// List is the servers by name, read from the files of Claude Code: claude
// mcp get would connect to each. A missing file has none.
func (m MCP) List() (map[string]MCPConfig, error) {
	var cfg struct {
		MCPServers map[string]MCPConfig `json:"mcpServers"`
		Projects   map[string]struct {
			MCPServers map[string]MCPConfig `json:"mcpServers"`
		} `json:"projects"`
	}
	if !m.Scope.valid() {
		return nil, fmt.Errorf("claude: not an MCP scope: %q", m.Scope)
	}
	var path, project string
	var err error
	switch m.Scope {
	case MCPProject:
		path = filepath.Join(m.Dir, ".mcp.json")
	case MCPUser:
		path, err = GlobalConfigPath(m.Env)
	case MCPLocal:
		if path, err = GlobalConfigPath(m.Env); err == nil {
			project, err = projectKey(m.Dir)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("claude: the MCP servers: %w", err)
	}

	data, err := file.Read(path)
	if err == nil && data == nil {
		return map[string]MCPConfig{}, nil
	}
	if err == nil {
		err = parse.Read(data, &cfg)
	}
	if err != nil {
		return nil, fmt.Errorf("claude: the MCP servers of %s: %w", path, err)
	}
	servers := cfg.MCPServers
	if m.Scope == MCPLocal {
		servers = cfg.Projects[project].MCPServers
	}
	if servers == nil {
		servers = map[string]MCPConfig{}
	}

	return servers, nil
}

// Get is the server under name, and whether there is one.
func (m MCP) Get(name string) (MCPConfig, bool, error) {
	servers, err := m.List()
	if err != nil {
		return MCPConfig{}, false, err
	}
	srv, ok := servers[name]

	return srv, ok, nil
}

// projectKey is the key of a project in the global config: the real path of
// the git root of dir — a worktree's own — or of dir outside git.
func projectKey(dir string) (string, error) {
	resolved, err := realDir(dir)
	if err != nil {
		return "", err
	}
	if root, ok := file.GitRoot(resolved); ok {
		return root, nil
	}

	return resolved, nil
}
