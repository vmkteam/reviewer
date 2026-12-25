package codextest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/jsonobj"
	"github.com/vmkteam/agentkit/internal/parse"
	"github.com/vmkteam/agentkit/internal/tomledit"
)

// The trust the test daemon writes and reads, as Codex does: the trust of
// a project and of a hook in config.toml of Home, the hooks in
// .codex/hooks.json of the project.
const (
	trustTrusted   = "trusted"
	trustUntrusted = "untrusted"
	trustModified  = "modified"

	// hookTemplate is the key of the first answer to hooks/list in the
	// records that lists a hook: the template of a hook.
	hookTemplate = "result hooks/list hook"
	// defaultTimeout is the timeout of a hook without one, in seconds.
	defaultTimeout = 600
	// keyCommand is the command of a hook, and the type of a hook that runs one.
	keyCommand = "command"
)

// configEdit is an edit of config/batchWrite.
type configEdit struct {
	KeyPath       string `json:"keyPath"`
	Value         any    `json:"value"`
	MergeStrategy string `json:"mergeStrategy"`
}

// configPath is config.toml of the user of the daemon.
func (s *Server) configPath() string { return filepath.Join(s.Home, "config.toml") }

// readConfig is the text of config.toml of Home; none is empty.
func (s *Server) readConfig() (string, error) {
	b, err := file.Read(s.configPath())

	return string(b), err
}

// batchWrite writes the edits into config.toml of Home: a table of a value
// merges key by key (upsert) or takes the place of the one there (replace).
// Its refusals are not in the records: their texts are made up.
func (s *Server) batchWrite(edits []configEdit) (any, *rpcError) {
	s.cfgMu.Lock()
	defer s.cfgMu.Unlock()
	src, err := s.readConfig()
	if err != nil {
		return nil, &rpcError{Code: codeInvalidRequest, Message: err.Error()}
	}
	var out []tomledit.Edit
	for _, e := range edits {
		path := strings.Split(e.KeyPath, ".")
		if e.MergeStrategy == "replace" {
			out = append(out, tomledit.Edit{Path: path})
		}
		if out, err = leaves(out, path, e.Value); err != nil {
			return nil, &rpcError{Code: codeInvalidRequest, Message: fmt.Sprintf("Invalid request: %s: %v", e.KeyPath, err)}
		}
	}
	if src, err = tomledit.Apply(src, out...); err == nil {
		err = file.Replace(s.configPath(), []byte(src), 0o600) // whole: a reader never sees half of it
	}
	if err != nil {
		return nil, &rpcError{Code: codeInvalidRequest, Message: err.Error()}
	}

	return s.result("config/batchWrite", map[string]any{"filePath": s.configPath()}), nil
}

// leaves are the edits that set each value under path: a table key by key,
// in the order of the keys.
func leaves(out []tomledit.Edit, path []string, v any) ([]tomledit.Edit, error) {
	if m, ok := v.(map[string]any); ok {
		for _, k := range slices.Sorted(maps.Keys(m)) {
			var err error
			if out, err = leaves(out, append(path[:len(path):len(path)], k), m[k]); err != nil {
				return nil, err
			}
		}

		return out, nil
	}
	switch n := v.(type) {
	case float64: // JSON
		if n != math.Trunc(n) {
			return nil, fmt.Errorf("a fraction %v", n)
		}
		v = int64(n)
	case []any:
		list := make([]string, 0, len(n))
		for _, e := range n {
			s, ok := e.(string)
			if !ok {
				return nil, fmt.Errorf("a list of %T", e)
			}
			list = append(list, s)
		}
		v = list
	}
	lit, err := tomledit.Literal(v)
	if err != nil {
		return nil, err
	}

	return append(out, tomledit.Edit{Path: path, Value: lit}), nil
}

// hooksList answers hooks/list: the command hooks of .codex/hooks.json of
// each cwd whose project config.toml of Home trusts, each with the trust
// hooks.state gives it; a file it cannot read is a warning, as Codex 0.180.0
// has it. It is Codex
// simplified: the nearest entry of projects up from cwd decides, git or not,
// and only the hooks.json of cwd itself is read — not of the directories
// above it or of a main repository.
func (s *Server) hooksList(cwds []string) (any, *rpcError) {
	s.cfgMu.Lock()
	src, err := s.readConfig()
	s.cfgMu.Unlock()
	var cfg map[string]any
	if err == nil {
		cfg, err = tomledit.Parse(src)
	}
	if err != nil {
		return nil, &rpcError{Code: codeInvalidRequest, Message: err.Error()}
	}
	data := make([]any, 0, len(cwds))
	for _, cwd := range cwds {
		entry, err := s.msgs.part("result hooks/list", "result.data.0", map[string]any{"data.0.cwd": cwd})
		if err != nil {
			s.t.Errorf("%v", err)

			return nil, nil
		}
		m, ok := entry.(map[string]any)
		if !ok {
			s.t.Errorf("codextest: an entry of hooks/list: %T", entry)

			return nil, nil
		}
		m["hooks"], m["warnings"] = []any{}, []any{}
		if projectTrust(cfg, cwd) == trustTrusted {
			path := filepath.Join(cwd, ".codex", "hooks.json")
			hooks, err := s.hooksOf(cfg, path)
			if err != nil {
				m["warnings"] = []any{"failed to parse hooks config " + path + ": " + err.Error()}
			} else {
				m["hooks"] = hooks
			}
		}
		data = append(data, m)
	}

	return s.result("hooks/list", map[string]any{keyData: data}), nil
}

// projectTrust is the trust_level of the nearest entry of projects up from
// dir, by its path as given or as it really is.
func projectTrust(cfg map[string]any, dir string) string {
	projects, _ := cfg["projects"].(map[string]any)
	for d := dir; ; d = filepath.Dir(d) {
		paths := []string{d}
		if r, err := filepath.EvalSymlinks(d); err == nil && r != d {
			paths = append(paths, r)
		}
		for _, p := range paths {
			if entry, ok := projects[p].(map[string]any); ok {
				level, _ := entry["trust_level"].(string)

				return level
			}
		}
		if filepath.Dir(d) == d {
			return ""
		}
	}
}

// hookGroup is a group of hooks.json.
type hookGroup struct {
	Matcher *string           `json:"matcher"`
	Hooks   []json.RawMessage `json:"hooks"`
}

// hookHandler is what hooks/list tells of a handler of hooks.json.
type hookHandler struct {
	Type          string  `json:"type"`
	Command       string  `json:"command"`
	Async         bool    `json:"async"`
	Timeout       *int    `json:"timeout"`
	StatusMessage *string `json:"statusMessage"`
}

// hooksOf are the command hooks of the hooks file at path as hooks/list
// gives them, from the template of the records; none without the file.
func (s *Server) hooksOf(cfg map[string]any, path string) ([]any, error) {
	f, err := jsonobj.ReadFile(path)
	if err != nil {
		return nil, err
	}
	events, err := f.Root().Child("hooks")
	if err != nil {
		return nil, err
	}
	state, _ := tomledit.Get(cfg, "hooks", "state").(map[string]any)
	out := []any{}
	for _, event := range events.Keys() {
		if event == "" {
			continue // Codex warns of an event it does not know
		}
		raw, _ := events.Get(event)
		var groups []hookGroup
		if err := json.Unmarshal(raw, &groups); err != nil {
			return nil, fmt.Errorf("%s: %w", event, err)
		}
		for g, group := range groups {
			for h, raw := range group.Hooks {
				var handler hookHandler
				if !parse.Decode(raw, &handler) || handler.Type != keyCommand || handler.Command == "" {
					continue
				}
				hook, err := s.hook(hookPlace{path, event, g, h, group.Matcher}, handler, state, len(out))
				if err != nil {
					return nil, err
				}
				out = append(out, hook)
			}
		}
	}

	return out, nil
}

// hookPlace is where a handler is: its file, event, group and index there,
// and the matcher of its group.
type hookPlace struct {
	path, event  string
	group, index int
	matcher      *string
}

// key is the key of the trust of the handler.
func (p hookPlace) key() string {
	return p.path + ":" + snake(p.event) + ":" + strconv.Itoa(p.group) + ":" + strconv.Itoa(p.index)
}

// hook is a command handler as hooks/list gives it; enabled = false of its
// state is a person who turned it off. The hash is the daemon's own, of what
// Codex hashes — the matcher, the command, the timeout and the status message
// — in the form of Codex's.
func (s *Server) hook(p hookPlace, h hookHandler, state map[string]any, order int) (any, error) {
	timeout := defaultTimeout
	if h.Timeout != nil {
		timeout = *h.Timeout
	}
	b, _ := json.Marshal([]any{p.matcher, h.Command, timeout, h.StatusMessage})
	sum := sha256.Sum256(b)
	hash := "sha256:" + hex.EncodeToString(sum[:])
	var status string
	key := p.key()
	entry, _ := state[key].(map[string]any)
	switch trusted, ok := entry["trusted_hash"].(string); {
	case !ok:
		status = trustUntrusted
	case trusted == hash:
		status = trustTrusted
	default:
		status = trustModified
	}
	fields := map[string]any{
		"key": key, "eventName": strings.ToLower(p.event[:1]) + p.event[1:], keyCommand: h.Command, "matcher": p.matcher,
		"timeoutSec": timeout, "statusMessage": h.StatusMessage, "sourcePath": p.path, "currentHash": hash,
		"trustStatus": status, "displayOrder": order, "async": h.Async, "enabled": entry["enabled"] != false,
	}
	over := make(map[string]any, len(fields))
	for k, v := range fields {
		over["data.0.hooks.0."+k] = v
	}

	return s.msgs.part(hookTemplate, "result.data.0.hooks.0", over)
}

// snake is PreToolUse as a key of a hook names it: pre_tool_use.
func snake(s string) string {
	var b strings.Builder
	for i, r := range s {
		if unicode.IsUpper(r) {
			if i > 0 {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
	}

	return b.String()
}
