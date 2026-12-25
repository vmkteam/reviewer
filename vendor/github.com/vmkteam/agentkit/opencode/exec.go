package opencode

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/jsonobj"
	"github.com/vmkteam/agentkit/internal/parse"
)

// Access is what a run may do on the machine.
type Access string

const (
	// ReadOnly allows the tools that read and search the working directory,
	// and those of the MCP servers that Allow them, and denies every other, a
	// read outside of the directory among them: --auto approves what is not
	// denied, and the tools of MCP servers, the web and the worktrees would
	// pass.
	//
	// It leaves the config of the project out, as Isolated does: opencode runs
	// the code of its plugins and starts its MCP servers before the model, out
	// of reach of any permission, and has no switch for them alone. The price
	// is the instructions of the project, AGENTS.md, and its opencode.json:
	// give the run what it needs of them in Instructions — InstructionFiles
	// finds the files.
	//
	// The rules a session was made with, by Client.CreateSession, come after
	// those of the run and win: one that allows the shell has it here. So
	// Continue is ErrSessionRules, as which session it takes is not known
	// before the start, and for Session ask ExportRules first, as agentkit.Run
	// does. A session of a run has no rules of its own.
	ReadOnly Access = "read_only"
	// Write approves every permission.
	Write Access = "write"
	// Full is Write: opencode has no sandbox to turn off.
	Full Access = "full"
)

// MCPServer is an MCP server of a run, a remote one.
type MCPServer struct {
	Name string
	URL  string
	// Headers may refer to the environment of the process as ${VAR}: it goes
	// into the config as {env:VAR}, which opencode expands, so the config
	// carries the name of the secret and not its value.
	Headers map[string]string
	// Allow allows the server's tools in a ReadOnly run too, which denies
	// them with the rest. opencode names them <name>_<tool>, the name with
	// what is not a letter, a digit, _ or - as _, and the rule is for that
	// prefix. A server of the run named <name>_x without Allow stays denied;
	// one of the user's config, which a run always has, would have its tools
	// allowed too.
	Allow bool
}

// Rule is a rule of opencode's permissions: Effect for the calls of Action
// that match Pattern. Of the rules that match a call, the last one wins, in
// a run and in a session of the service alike.
type Rule struct {
	// Action is the permission a call needs, or a wildcard over them:
	// ActionShell, ActionRead, ActionEdit — of write, edit and patch alike —,
	// "docs_*" for the tools of the MCP server docs, "*". The words of the
	// older configs are written as what they became: bash as shell, write,
	// patch and apply_patch as edit, task as subagent — opencode would match
	// a rule of theirs with nothing.
	Action string `json:"action"`
	// Pattern is a wildcard over what the call touches — the command of
	// shell, the path of edit; empty is any.
	Pattern string `json:"resource"`
	Effect  Effect `json:"effect"`
}

// anyPattern is the pattern of opencode that matches any call: an empty one
// would match an empty resource alone.
const anyPattern = "*"

// pattern is the pattern of the rule as opencode takes it.
func (r Rule) pattern() string { return cmp.Or(r.Pattern, anyPattern) }

// action is the action of the rule as opencode 2.5.1 names it.
func (r Rule) action() string {
	switch r.Action {
	case "bash":
		return ActionShell
	case "write", "patch", "apply_patch":
		return ActionEdit
	case "task":
		return subagent
	}

	return r.Action
}

// MarshalJSON writes the rule as opencode takes it: any pattern as "*", an
// old name of an action as the new one.
func (r Rule) MarshalJSON() ([]byte, error) {
	type rule Rule // without the methods
	r.Action, r.Pattern = r.action(), r.pattern()

	return json.Marshal(rule(r))
}

// UnmarshalJSON reads a rule of the service: "*" is any pattern, empty, so
// that the rules a session gives back equal the rules it was given, but for an
// old name of an action, which comes back as the new one.
func (r *Rule) UnmarshalJSON(data []byte) error {
	type rule Rule // without the methods
	if err := json.Unmarshal(data, (*rule)(r)); err != nil {
		return err
	}
	if r.Pattern == anyPattern {
		r.Pattern = ""
	}

	return nil
}

// Effect is what a permission decides of a call: a Rule, or the Evaluate
// command of a Plugin.
type Effect string

const (
	Allow Effect = "allow"
	Ask   Effect = "ask" // --auto approves it, NoAutoApprove rejects it
	Deny  Effect = "deny"
)

// Options are the settings of opencode that other harnesses do not have.
type Options struct {
	// Archived creates the session archived, out of the lists of sessions:
	// for scripted runs that should not crowd them.
	Archived bool
	// NoAutoApprove leaves --auto out: what the permission config asks about
	// is rejected, as a run without a terminal cannot ask, where --auto would
	// approve it. It changes asks only, and the defaults of 2.5.1 ask about
	// little: the shell, edits and reads outside the directory are allowed.
	NoAutoApprove bool
	// Permission are rules of the permissions after the run's own — those
	// of ReadOnly —, in this order: the last one that matches wins. They
	// replace the permissions of the base config whole, and lock the agents
	// as ReadOnly does: an agent's own rules come after the global ones and
	// win, so the run goes with the agent build, each agent of the base gets
	// the same rules, and the base's default_agent goes. An agent of the
	// user's config or of the project keeps its own rules, also when the run
	// calls it as a subagent under Write; Isolated and ReadOnly keep the
	// project's agents out.
	//
	// A rule that denies execute, the tool of Code Mode, under Write gives
	// the model the tools behind it as its own (2.5.1): automation_*,
	// classify, generate_*, opencode_*. A rule by their name denies them, but
	// for opencode_worktree_remove, whose permission is edit.
	Permission []Rule
}

// Exec is a one-shot run of opencode run: one turn to the end, the prompt on
// stdin, JSON events on stdout. It always runs a private server
// (--standalone): without it the run goes to the background service if one
// is up — of whatever version, with the environment of the service, not of
// this process.
type Exec struct {
	Model  string // provider/model; empty is the default of the config
	Effort string // the model's variant; needs Model
	// Session is the session to continue; empty starts a new one. A session
	// opencode does not know — from another data directory, another
	// container — is created by that id, empty.
	Session string
	// Continue continues the latest session of the working directory, when
	// there is no Session.
	Continue bool
	Access   Access // empty is Write
	// Instructions are what the agent keeps to for the run. opencode takes
	// no text for its system prompt — the instructions of a config are paths
	// of files, an agent's prompt replaces opencode's own — so Prompt puts
	// them before the prompt in the message: a continued session has them in
	// each turn they were given to.
	Instructions string
	// Isolated runs without the config of the project — opencode.json,
	// .opencode, AGENTS.md — and without what opencode borrows from Claude
	// Code: CLAUDE.md, the skills of .claude. The login and the user's config
	// stay.
	Isolated bool
	MCP      []MCPServer
	// Telemetry leaves the sharing of sessions and the update checks as the
	// config says; by default the run's config turns them off. opencode
	// 2.5.1 has no telemetry of its own and does not sign commits.
	Telemetry bool
	// Config is the base of the run's config, a JSON object: the ConfigEnv
	// of the caller, with its providers. The run's keys replace its own
	// whole — formatter, lsp, mcp of MCP, share and update without
	// Telemetry; under ReadOnly or Options.Permission the permissions,
	// global and of each agent, and default_agent. Its agents go into the run
	// then in the form of 2.5.1, one of the older agent or mode too. The rest
	// stays byte for byte: the order of the keys of an old permission is the
	// order of its rules.
	Config  string
	Options Options
}

// ConfigEnv is the variable opencode reads a config from as text: the run
// sets it, over the caller's — Config takes the caller's in.
const ConfigEnv = "OPENCODE_CONFIG_CONTENT"

// lockedAgent is the agent a run with rules uses, with its permissions
// locked: an agent's rules come after the global ones and win, and a project
// may name another agent as default.
const lockedAgent = "build"

// The keys of a config that name a thing in both of its forms.
const (
	keyMode        = "mode" // the older key of the agents, and the kind of one
	keySteps       = "steps"
	keyHidden      = "hidden"
	keyDescription = "description"
	modePrimary    = "primary"
	subagent       = "subagent" // the action of a call of one, and the mode
)

var (
	// ErrConfig is a base config the run could not put its keys over: not a
	// JSON object, or, under ReadOnly or Options.Permission, one whose agent
	// build has a field opencode does not take — it would skip the agent
	// whole, and the rules of the run with it.
	ErrConfig = errors.New("opencode: a base config the run cannot use")
	// ErrEffort is an effort without a model: the variant is a part of the
	// model's name.
	ErrEffort = errors.New("opencode: an effort needs a model")
	// ErrMCP is an MCP server whose URL or header has a substitution of
	// opencode in it, {file:…} or {env:…}: opencode would put a file or a
	// variable of the machine there. A variable is asked for as ${VAR}.
	ErrMCP = errors.New("opencode: an MCP server with a substitution of opencode")
	// ErrPermission is a Rule without a tool or with an effect opencode does
	// not know.
	ErrPermission = errors.New("opencode: a rule of the permissions opencode cannot take")
	// ErrSessionRules is a ReadOnly run of a session that has, or may have,
	// rules of its own, which win over the run's.
	ErrSessionRules = errors.New("opencode: a read-only run cannot hold a session with rules of its own")
	// ErrAccess is an Access that is none of the constants: taken for Write,
	// a mistyped ReadOnly would open the machine.
	ErrAccess = errors.New("opencode: an unknown access")
)

// substitution is what opencode replaces in its config text.
var substitution = regexp.MustCompile(`\{(?:file|env):`)

// Args are the arguments of the run, without the prompt: it goes to stdin.
// The working directory is the process's: opencode has no --dir.
func (e Exec) Args() ([]string, error) {
	switch e.Access {
	case "", ReadOnly, Write, Full:
	default:
		return nil, fmt.Errorf("%w: %q", ErrAccess, e.Access)
	}
	if e.Access == ReadOnly && e.Continue {
		return nil, fmt.Errorf("%w: which one Continue takes is not known: give Session", ErrSessionRules)
	}
	cfg, err := e.base()
	if err != nil {
		return nil, err
	}
	if e.locked() {
		if _, err = lockAgents(cfg, nil); err != nil {
			return nil, err
		}
	}
	for _, s := range e.MCP {
		for _, v := range append(slices.Collect(maps.Values(s.Headers)), s.URL) {
			if substitution.MatchString(v) {
				return nil, fmt.Errorf("%w: %s", ErrMCP, s.Name)
			}
		}
	}
	for _, r := range e.Options.Permission {
		if r.Action == "" || !slices.Contains([]Effect{Allow, Ask, Deny}, r.Effect) {
			return nil, fmt.Errorf("%w: %+v", ErrPermission, r)
		}
	}

	args := []string{"run", "--format", "json", standalone}
	if !e.Options.NoAutoApprove {
		args = append(args, "--auto")
	}
	if e.Options.Archived {
		args = append(args, "--archived")
	}
	if e.locked() {
		args = append(args, "--agent", lockedAgent)
	}
	switch {
	case e.Effort != "" && e.Model == "":
		return nil, ErrEffort
	case e.Effort != "":
		args = append(args, "--model", e.Model+"#"+e.Effort)
	case e.Model != "":
		args = append(args, "--model", e.Model)
	}
	switch {
	case e.Session != "":
		args = append(args, "--session", e.Session)
	case e.Continue:
		args = append(args, "--continue")
	}

	return args, nil
}

// Env is the environment the run adds over the one it runs in: the config in
// ConfigEnv and the switches of isolation. A Config that Args refuses is
// left out here.
func (e Exec) Env() []string {
	env := []string{ConfigEnv + "=" + e.config()}
	if e.Isolated || e.Access == ReadOnly {
		for _, name := range projectSwitches {
			env = append(env, name+"=1")
		}
	}
	// Not under ReadOnly: the switches of the project take its .claude and
	// .agents with its config, and what is left of Claude Code is the user's
	// own ~/.claude, texts and no code.
	if e.Isolated {
		env = append(env, claudeSwitches[0]+"=1")
	}

	return env
}

// config is the config of the run. Formatters and LSP servers are off: they
// run tools of the project — prettier its JS config, rust-analyzer its
// build.rs — after each edit.
//
// The keys of the run are those of 2.5.1. opencode still reads the older
// ones and turns them into these — but of a key in both forms it takes the
// new one, so an old key would not win over a new one of the base.
func (e Exec) config() string {
	cfg, _ := e.base() // Args refused a base that is not an object
	set := func(key string, v any) { cfg[key] = parse.Encode(v) }
	set("formatter", false)
	set("lsp", false)
	if !e.Telemetry {
		// "auto" would publish every session at a link; "disabled" refuses
		// even a share asked for.
		set("share", "disabled")
		set("update", "disable")
		delete(cfg, "autoupdate")
	}
	if e.locked() {
		rules := parse.Encode(e.rules())
		cfg["agents"], _ = lockAgents(cfg, rules) // Args refused what it does
		cfg["permissions"] = rules
		// The older forms: of the rules, of the agents, of a tool turned off.
		for _, key := range []string{"permission", "tools", keyMode, "default_agent"} {
			delete(cfg, key)
		}
		// Of an agent in both forms opencode takes this one only when it skips
		// the new one, for a field not understood here: nothing is allowed then.
		cfg["agent"] = json.RawMessage(`{"` + lockedAgent + `":{"permission":"deny"}}`)
	}
	if len(e.MCP) > 0 {
		mcp := make(map[string]any, len(e.MCP))
		for _, s := range e.MCP {
			// codemode false gives the model the server's tools as its own:
			// by default opencode keeps them behind execute, to be found by a
			// search, and the stream names the call execute.
			server := map[string]any{"type": "remote", "url": s.URL, "enabled": true, "codemode": false}
			if len(s.Headers) > 0 {
				headers := make(map[string]string, len(s.Headers))
				for k, v := range s.Headers {
					headers[k] = envRef.ReplaceAllString(v, "{env:$1}")
				}
				server["headers"] = headers
			}
			mcp[s.Name] = server
		}
		set("mcp", mcp)
	}

	return string(parse.Encode(cfg))
}

// lockAgents are the agents of the base config cfg with rules as the
// permissions of each, build among them: an agent's own rules come after the
// global ones and win. The rest of an agent, its model and prompt, stays; an
// agent that is not an object, which opencode would refuse, goes. The agents
// of the older keys, agent and mode, are turned into the new form; of an
// agent under several keys opencode takes the last of these. build is the
// agent of the run, on even if the base turned it off; a field of it opencode
// would skip it for is ErrConfig.
func lockAgents(cfg map[string]json.RawMessage, rules json.RawMessage) (json.RawMessage, error) {
	agents := jsonobj.New()
	lock := func(name string, a *jsonobj.Object) {
		a.Set("permissions", rules)
		agents.SetChild(name, a)
	}
	lock(lockedAgent, jsonobj.New())
	for _, key := range []string{"agent", keyMode, "agents"} {
		base, err := jsonobj.Parse(cfg[key])
		if err != nil {
			continue
		}
		for _, name := range base.Keys() {
			a, err := base.Child(name)
			if err != nil {
				continue
			}
			if key != "agents" {
				a = newAgent(a)
			}
			if key == keyMode {
				a.Set(keyMode, parse.Encode(modePrimary))
			}
			if name == lockedAgent {
				a.Del("disabled")
				if err = checkAgent(a); err != nil {
					return nil, fmt.Errorf("%w: the agent %s: %w", ErrConfig, name, err)
				}
			}
			lock(name, a)
		}
	}

	return agents.Bytes(), nil
}

// modelRef is a model as opencode takes it: provider/model, #variant after it.
var modelRef = regexp.MustCompile(`^[^/#]+/[^#]+(?:#[^#]+)?$`)

// checkAgent finds a field of an agent that is not as the schema of 2.5.1 has
// it.
func checkAgent(a *jsonobj.Object) error {
	for _, key := range a.Keys() {
		if raw, _ := a.Get(key); !agentTakes(key, raw) {
			return fmt.Errorf("opencode takes no %s %s", key, raw)
		}
	}

	return nil
}

// agentTakes tells whether raw is a value of the key of an agent.
func agentTakes(key string, raw json.RawMessage) bool {
	text, isText := valueOf[string](raw)
	_, isObject := valueOf[map[string]any](raw)
	switch key {
	case "model":
		return isObject || isText && modelRef.MatchString(text)
	case "system", keyDescription:
		return isText
	case keyMode:
		return slices.Contains([]string{subagent, modePrimary, "all"}, text)
	case keyHidden:
		_, isBool := valueOf[bool](raw)

		return isBool
	case keySteps:
		n, _ := valueOf[int](raw)

		return n > 0
	case "request":
		return isObject
	}

	return true
}

// valueOf is raw as a T; null is none.
func valueOf[T any](raw json.RawMessage) (T, bool) {
	var v *T
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return *new(T), false
	}

	return *v, true
}

// agentKeys are the keys of an agent of the older form by the names 2.5.1
// has for them, empty for a key newAgent reads itself or leaves out: the
// rules, which the lock replaces, and the color of the TUI.
var agentKeys = map[string]string{
	"prompt": "system", keyDescription: keyDescription, keyMode: keyMode, keyHidden: keyHidden,
	keySteps: keySteps, "maxSteps": keySteps, "disable": "disabled",
	"model": "", "variant": "", "options": "", "permission": "", "tools": "", "name": "", "color": "",
}

// oldProviders are the providers 2.5.1 has another name for.
var oldProviders = map[string]string{"azure-cognitive-services": "azure", "google-vertex-anthropic": "google-vertex"}

// newAgent is old, an agent of the older form, in the form of 2.5.1 without
// its rules, as opencode itself turns it: a key it does not know is an option
// of the request to the model.
func newAgent(old *jsonobj.Object) *jsonobj.Object {
	a := jsonobj.New()
	var model, variant string
	raw, _ := old.Get("model")
	parse.Decode(raw, &model)
	raw, _ = old.Get("variant")
	parse.Decode(raw, &variant)
	if provider, id, _ := strings.Cut(model, "/"); modelRef.MatchString(model) {
		if variant != "" && !strings.Contains(id+variant, "#") {
			id += "#" + variant
		}
		a.Set("model", parse.Encode(cmp.Or(oldProviders[provider], provider)+"/"+id))
	}

	body, err := old.Child("options")
	if err != nil {
		body = jsonobj.New()
	}
	for _, key := range old.Keys() {
		v, _ := old.Get(key)
		name, known := agentKeys[key]
		_, steps := old.Get(keySteps)
		switch {
		case !known:
			body.Set(key, v)
		case name == "", key == "maxSteps" && steps:
		default:
			a.Set(name, v)
		}
	}
	request := jsonobj.New()
	request.SetChild("body", body)
	a.SetChild("request", request)

	return a
}

// locked tells a run with rules of its own, ReadOnly or the caller's: its
// agent gets them too.
func (e Exec) locked() bool {
	return e.Access == ReadOnly || len(e.Options.Permission) > 0
}

// rules are the permissions of the run. ReadOnly denies everything but the
// tools that read and search, and the MCP servers allowed: a list of what to
// deny would miss the tools of the next release.
func (e Exec) rules() []Rule {
	var rules []Rule
	if e.Access == ReadOnly {
		rules = append(rules, Rule{Action: "*", Effect: Deny})
		for _, action := range []string{ActionGlob, ActionGrep, "list", ActionRead} {
			rules = append(rules, Rule{Action: action, Effect: Allow})
		}
		rules = append(rules, serverRules(e.MCP)...)
	}

	return append(rules, e.Options.Permission...)
}

// serverRules allow the tools of the servers that Allow them,
// <toolPrefix>_<tool>. The rule of docs matches the tools of docs_admin too,
// so the server of the longer prefix has a rule of its own after that one, a
// deny without Allow; of two servers of one prefix the deny is the last.
func serverRules(servers []MCPServer) []Rule {
	servers = slices.SortedStableFunc(slices.Values(servers), func(a, b MCPServer) int {
		if n := cmp.Compare(len(toolPrefix(a.Name)), len(toolPrefix(b.Name))); n != 0 || a.Allow == b.Allow {
			return n
		}
		if a.Allow {
			return -1
		}

		return 1
	})
	var rules []Rule
	for _, s := range servers {
		prefix := toolPrefix(s.Name) + "_"
		switch {
		case s.Allow:
			rules = append(rules, Rule{Action: prefix + "*", Effect: Allow})
		case slices.ContainsFunc(rules, func(r Rule) bool { return strings.HasPrefix(prefix, strings.TrimSuffix(r.Action, "*")) }):
			rules = append(rules, Rule{Action: prefix + "*", Effect: Deny})
		}
	}

	return rules
}

// notInToolName is what opencode replaces with _ in a tool's name.
var notInToolName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// toolPrefix is the name of an MCP server as the names of its tools begin:
// <prefix>_<tool>.
func toolPrefix(server string) string {
	return notInToolName.ReplaceAllString(server, "_")
}

// Prompt is what goes to stdin: the prompt, after the Instructions.
func (e Exec) Prompt(prompt string) string {
	if e.Instructions == "" {
		return prompt
	}

	return "<instructions>\n" + e.Instructions + "\n</instructions>\n\n" + prompt
}

// base is Config by its keys, the values as they were written; an empty one
// is none. "null" decodes without an error into no map, and is not an object
// either.
func (e Exec) base() (map[string]json.RawMessage, error) {
	cfg := map[string]json.RawMessage{}
	if strings.TrimSpace(e.Config) == "" {
		return cfg, nil
	}
	if err := json.Unmarshal([]byte(e.Config), &cfg); err != nil {
		return map[string]json.RawMessage{}, fmt.Errorf("%w: %w", ErrConfig, err)
	}
	if cfg == nil {
		return map[string]json.RawMessage{}, ErrConfig
	}

	return cfg, nil
}

// envRef is a variable of the environment in a header: ${VAR}.
var envRef = regexp.MustCompile(`\$\{([A-Za-z_][A-Za-z0-9_]*)\}`)
