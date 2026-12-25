package codex

import (
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/tomledit"
)

// UserConfigPath is config.toml of a CODEX_HOME: the config of a person.
func UserConfigPath(home string) string { return filepath.Join(home, "config.toml") }

// ProjectConfigPath is the config of a project, which git may keep; Codex
// reads it in a project it trusts.
func ProjectConfigPath(project string) string {
	return filepath.Join(project, ".codex", "config.toml")
}

var (
	// ErrConfigChanged is a config file that changed after ReadConfig read
	// it — Codex writes the trust of projects and hooks into config.toml.
	// Read it again and make the change anew.
	ErrConfigChanged = errors.New("codex: the config file changed since it was read")
	// ErrConfigMerge is a change the config cannot take as it is written:
	// the table of the key is an inline table or dotted keys. A person
	// edits it by hand.
	ErrConfigMerge = errors.New("codex: the change does not fit the config as written")
)

// Config is a config.toml of Codex as text. A person edits it too, so it is
// changed as text: only the keys named, with the comments and the order of
// the rest as they were. The zero value is an empty config: a file to change
// is read with ReadConfig first.
type Config struct {
	text string
	// value is the text parsed, nil until Value needs it after a change.
	value map[string]any
	// read is the file read: Write refuses one someone wrote since.
	read file.Snapshot
}

// ReadConfig reads the config at path. A missing file is an empty config, so
// a project without one gets one on Write.
func ReadConfig(path string) (*Config, error) {
	read, err := file.Load(path)
	if err != nil {
		return nil, fmt.Errorf("codex: the config: %w", err)
	}
	c, err := parseConfig(read.Data)
	if err != nil {
		return nil, fmt.Errorf("%w (%s)", err, path)
	}
	c.read = read

	return c, nil
}

// parseConfig reads a config from data.
func parseConfig(data []byte) (*Config, error) {
	v, err := tomledit.Parse(string(data))
	if err != nil {
		return nil, fmt.Errorf("codex: the config: %w", err)
	}

	return &Config{text: string(data), value: v, read: file.Snapshot{Data: data}}, nil
}

// bytes is the config as it is written.
func (c *Config) bytes() []byte { return []byte(c.text) }

// Write writes the config to path through a temporary file, so Codex never
// reads half of it, and only when it changed. It reports whether the file
// changed, and refuses with ErrConfigChanged a file ReadConfig read that
// someone wrote since. A link is followed, but not out of the repository:
// ErrOutsideRepository. An old file keeps its mode, a new one is 0600.
func (c *Config) Write(path string) (bool, error) {
	changed, err := c.read.Save(path, c.bytes())

	return changed, file.Wrap(err, "codex: the config", path, ErrConfigChanged, ErrOutsideRepository)
}

// Value is the value at the path of keys — a string, a bool, an int64, a
// []any, a map[string]any for a table; none — nil. The value is shared with
// the config: it is not to be changed.
func (c *Config) Value(key ...string) any {
	if c.value == nil {
		c.value, _ = tomledit.Parse(c.text) // the text is TOML: parseConfig and every change check it
	}

	return tomledit.Get(c.value, key...)
}

// Set puts value at the path of keys: a string, a bool, an int, a []string or
// a map[string]string, which goes as an inline table. A table there goes
// away with its subtables: the key holds the value instead.
func (c *Config) Set(key []string, value any) error {
	v, err := tomledit.Literal(value)
	if err != nil {
		return fmt.Errorf("codex: %s: %w", strings.Join(key, "."), err)
	}

	return c.apply(tomledit.Edit{Path: key, Value: v})
}

// KeepRelease keeps Codex at the release installed. The daemon updates
// itself apart from the CLI and restarts — a daemon of 0.175.0 was 0.177.4
// minutes later — unless features.daemon_updates is false; the TUI offers an
// update at its start unless check_for_update_on_startup is false. A release
// newer than the tested one is Untested to agentkit.StateOf.
func (c *Config) KeepRelease() error {
	return c.apply(
		tomledit.Edit{Path: []string{"features", "daemon_updates"}, Value: tomlFalse},
		tomledit.Edit{Path: []string{"check_for_update_on_startup"}, Value: tomlFalse},
	)
}

// tomlFalse is false as TOML writes it.
const tomlFalse = "false"

// NoUserInput takes the tool request_user_input from the model: its question
// (RequestToolUserInput) holds the turn until a person answers, and a
// session without a person at the TUI would wait for good. Codex 0.179 has
// the tool in the plan mode of the TUI, and in the default mode under the
// feature default_mode_request_user_input, where the model asks in a message
// and waits; the key takes it away from both.
func (c *Config) NoUserInput() error {
	return c.Set([]string{"tools", "experimental_request_user_input", "enabled"}, false)
}

// Unset removes the key at the path of keys, or the table there with its
// subtables; none — nothing changes.
func (c *Config) Unset(key ...string) error {
	return c.apply(tomledit.Edit{Path: key})
}

// apply makes the edits all, or none of them.
func (c *Config) apply(edits ...tomledit.Edit) error {
	for _, e := range edits {
		if len(e.Path) == 0 || slices.Contains(e.Path, "") {
			return fmt.Errorf("codex: a key of the config with an empty part: %q", e.Path)
		}
	}
	out, err := tomledit.Apply(c.text, edits...)
	if errors.Is(err, tomledit.ErrMerge) {
		return fmt.Errorf("%w: %s: %w", ErrConfigMerge, tomledit.Name(common(edits)), err)
	}
	if err != nil {
		return fmt.Errorf("codex: the config: %w", err)
	}
	c.text, c.value = out, nil

	return nil
}

// common is the path the keys of edits share: the table of a server whose
// keys change, or the key of one edit.
func common(edits []tomledit.Edit) []string {
	path := edits[0].Path
	for _, e := range edits[1:] {
		n := 0
		for n < len(path) && n < len(e.Path) && path[n] == e.Path[n] {
			n++
		}
		path = path[:n]
	}

	return path
}

// ToolsApproval is how the calls of the tools of an MCP server are approved.
// Codex takes auto and writes too.
type ToolsApproval string

const (
	ToolsApprove ToolsApproval = "approve" // without a question
	ToolsPrompt  ToolsApproval = "prompt"  // a person is asked
)

// MCPServerConfig is an MCP server in config.toml, the table
// mcp_servers.<name>: one Codex starts, with Command, or one over
// streamable HTTP, with URL.
type MCPServerConfig struct {
	Command string
	Args    []string
	Env     map[string]string

	URL         string
	HTTPHeaders map[string]string // sent as they are
	// EnvHTTPHeaders are headers with the variable each is read from, in the
	// environment of Codex; BearerTokenEnvVar is the variable of the token of
	// Authorization: the file holds no secret.
	EnvHTTPHeaders    map[string]string
	BearerTokenEnvVar string
	// HTTPHeadersHelper is a shell command whose output, a JSON object, Codex
	// sends as headers too; it runs with a cleared environment.
	HTTPHeadersHelper string

	ToolsApproval ToolsApproval // empty: as Codex decides
}

// mcpField is a key of a server table and the field of MCPServerConfig it
// is: a *string, *[]string or *map[string]string.
type mcpField struct {
	key   string
	field any
}

// fields are the keys of the server SetMCPServer owns, as Codex names them.
func (s *MCPServerConfig) fields() []mcpField {
	return []mcpField{
		{"command", &s.Command}, {"args", &s.Args}, {"env", &s.Env},
		{"url", &s.URL}, {"http_headers", &s.HTTPHeaders}, {"env_http_headers", &s.EnvHTTPHeaders},
		{"bearer_token_env_var", &s.BearerTokenEnvVar}, {"http_headers_helper", &s.HTTPHeadersHelper},
		{"default_tools_approval_mode", (*string)(&s.ToolsApproval)},
	}
}

// transportKeys are the keys of a server over HTTP, or of one Codex starts:
// Codex 0.179 does not load a config whose server has a key of the other.
func transportKeys(http bool) []string {
	if http {
		return []string{"url", "http_headers", "http_headers_helper", "bearer_token", "bearer_token_env_var", "env_http_headers", "oauth_resource"}
	}

	return []string{"command", "args", "env", "env_vars", "cwd"}
}

// SetMCPServer makes the server name as s says: the keys of
// MCPServerConfig are set, or removed when empty, and so are the keys of the
// other transport — cwd of a server that now has a URL — which Codex does not
// take together; the other keys of the server — its timeouts, tool lists —
// stay. To change a server a person wrote, start from its config of
// EffectiveMCPServers. A name is a bare TOML key, as Codex takes it;
// a server is one with Command or one with URL. Nothing is changed on an
// error.
func (c *Config) SetMCPServer(name string, s MCPServerConfig) error {
	if !tomledit.Bare(name) {
		return fmt.Errorf("%w: the server name %q is not a bare TOML key", ErrMCP, name)
	}
	if (s.Command == "") == (s.URL == "") {
		return fmt.Errorf("%w: %s: a server has a command or a URL", ErrMCP, name)
	}
	var edits []tomledit.Edit
	owned := map[string]bool{}
	for _, f := range s.fields() {
		owned[f.key] = true
		e := tomledit.Edit{Path: []string{mcpServers, name, f.key}}
		if v := reflect.ValueOf(f.field).Elem(); !v.IsZero() && v.Len() > 0 {
			lit, err := tomledit.Literal(v.Interface())
			if err != nil {
				return fmt.Errorf("codex: %s: %w", name, err)
			}
			e.Value = lit
		}
		edits = append(edits, e)
	}
	for _, key := range transportKeys(s.Command != "") {
		if !owned[key] {
			edits = append(edits, tomledit.Edit{Path: []string{mcpServers, name, key}})
		}
	}

	return c.apply(edits...)
}

// RemoveMCPServer removes the server name with its subtables; none —
// nothing changes.
func (c *Config) RemoveMCPServer(name string) error {
	return c.Unset(mcpServers, name)
}

// mcpServers is the table of the MCP servers in config.toml.
const mcpServers = "mcp_servers"
