package opencode

import (
	"encoding/json"
	"path/filepath"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// The canonical names ToolName gives the tools of opencode: Claude Code's,
// as a rule of a person names them.
const (
	ToolBash      = "Bash"
	ToolRead      = "Read"
	ToolWrite     = "Write"
	ToolEdit      = "Edit"
	ToolGlob      = "Glob"
	ToolGrep      = "Grep"
	ToolWebFetch  = "WebFetch"
	ToolWebSearch = "WebSearch"
	ToolSkill     = "Skill"
	ToolAgent     = "Agent"           // a subagent
	ToolAskUser   = "AskUserQuestion" // a question to the person
)

// The permissions of the tools of opencode 2.5.1 that ActionTools and Calls
// tell apart: the action of PermissionInput and of a Rule.
const (
	// ActionShell is the permission of the shell. Its rules match each
	// command of a compound one: a rule that denies "rm *" denies
	// "echo ok && rm x" whole, and nothing of it runs (2.5.1).
	ActionShell = "shell"
	ActionRead  = "read"
	// ActionEdit is the permission of each tool that changes files: write,
	// edit and patch, the edit tool of the GPT models.
	ActionEdit     = "edit"
	ActionGlob     = "glob"
	ActionGrep     = "grep"
	ActionWebFetch = "webfetch"
	// ActionQuestion is the permission of the tool that asks the person. In
	// a session of the service it opens a form (the event form.created) and
	// the turn waits for the person's answer; a dismissed form interrupts
	// the turn. A session with no one to answer denies it,
	// Rule{Action: ActionQuestion, Effect: Deny}: the tool is gone from the
	// model, and from the subagents of the session, which take its rules.
	ActionQuestion = "question"
)

// toolNames are the tools of opencode 2.5.1 with a canonical name, by the
// name an event of the service or of a run gives them.
var toolNames = map[string]string{
	"shell":     ToolBash,
	"read":      ToolRead,
	"write":     ToolWrite,
	"edit":      ToolEdit,
	"patch":     ToolEdit, // a patch of several files is an edit of each
	"glob":      ToolGlob,
	"grep":      ToolGrep,
	"webfetch":  ToolWebFetch,
	"websearch": ToolWebSearch,
	"skill":     ToolSkill,
	subagent:    ToolAgent,
	"question":  ToolAskUser,
}

// ToolName is the canonical name of a tool of opencode as an event names it:
// the Tool constants, or mcp__<server>__<tool> for a tool of an MCP server,
// which opencode names <server>_<tool>, when its server is one of servers —
// the longest that fits, a _ may be in a server's name.
// The rest is as it is: execute, which runs the MCP tools in Code Mode, and
// the tools of opencode's own namespaces, such as automation_create.
func ToolName(name string, servers []string) string {
	if canonical, ok := toolNames[name]; ok {
		return canonical
	}
	if server, tool, ok := mcpTool(name, servers); ok {
		return "mcp__" + server + "__" + tool
	}

	return name
}

// ActionTools are the canonical tools a permission of opencode stands for:
// edit is Edit and Write — a call of write, edit or patch; another is its
// ToolName. A rule in the words of Claude Code applies to a call when it
// applies to one of them.
func ActionTools(action string, servers []string) []string {
	if action == ActionEdit {
		return []string{ToolEdit, ToolWrite}
	}

	return []string{ToolName(action, servers)}
}

// Call is a call of a tool in the words of Claude Code: its canonical name
// and the tool_input a hook of Claude Code gets with it, as far as opencode
// tells.
type Call struct {
	Tool  string
	Input json.RawMessage // an object
}

// callKeys are the keys of tool_input of Claude Code the resources of a
// call go to, by its action: a call of opencode may touch several.
var callKeys = map[string]string{
	ActionShell:    "command",
	ActionRead:     filePathKey,
	ActionEdit:     filePathKey,
	ActionGlob:     "pattern",
	ActionGrep:     "pattern",
	ActionWebFetch: "url",
}

// filePathKey is the key of a path, which Calls makes absolute.
const filePathKey = "file_path"

// Calls are the calls of tools in the words of Claude Code a permission of
// opencode stands for — action and resources of a PermissionInput or a
// PermissionRequest: a rule of a person in those words applies to the call
// when it applies to one of them. Each of ActionTools goes with each
// resource: shell is Bash by each command, read is Read and edit is Edit and
// Write by each path, glob and grep are by each pattern, webfetch by each
// URL. Another action, or one without resources, is its tools with the input
// {}. A relative path is made absolute from dir, the directory of the
// session.
func Calls(action string, resources []string, dir string, servers []string) []Call {
	tools := ActionTools(action, servers)
	key, ok := callKeys[action]
	if !ok || len(resources) == 0 {
		calls := make([]Call, len(tools))
		for i, tool := range tools {
			calls[i] = Call{Tool: tool, Input: json.RawMessage(`{}`)}
		}

		return calls
	}
	var calls []Call
	for _, r := range resources {
		if key == filePathKey && r != "" && dir != "" && !filepath.IsAbs(r) {
			r = filepath.Join(dir, r)
		}
		for _, tool := range tools {
			calls = append(calls, Call{Tool: tool, Input: parse.Encode(map[string]string{key: r})})
		}
	}

	return calls
}

// mcpTool splits the name opencode gives a tool of an MCP server,
// <server>_<tool> with the server's name as toolPrefix gives it. Of the
// servers it fits, the longest wins: _ may be in a server's name too.
func mcpTool(name string, servers []string) (server, tool string, ok bool) {
	for _, s := range servers {
		p := toolPrefix(s)
		if rest, found := strings.CutPrefix(name, p+"_"); found && rest != "" && len(p) > len(server) {
			server, tool = p, rest
		}
	}

	return server, tool, server != ""
}
