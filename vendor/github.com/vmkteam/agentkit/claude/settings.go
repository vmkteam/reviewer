package claude

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"time"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/jsonobj"
	"github.com/vmkteam/agentkit/internal/parse"
)

// UserSettingsPath is the settings file of a person's own, under the config
// directory: the least specific of the three.
func UserSettingsPath(config string) string { return filepath.Join(config, "settings.json") }

// ProjectSettingsPath is the settings file of a project, kept in git.
func ProjectSettingsPath(project string) string {
	return filepath.Join(project, ".claude", "settings.json")
}

// LocalSettingsPath is the settings file of a project on this machine only,
// the most specific: a place for the hooks and the env of a consumer.
func LocalSettingsPath(project string) string {
	return filepath.Join(project, ".claude", "settings.local.json")
}

// Settings is a settings file of Claude Code as a whole. A person edits it
// too, so what Settings does not change stays as it was: the keys it does not
// know and the order of all of them. The zero value is empty settings: a file
// to change is read with ReadSettings first.
type Settings struct {
	file jsonobj.File
}

// ErrSettingsChanged is a settings file that changed after ReadSettings read
// it — Claude Code writes the approvals of a person into the local settings.
// Read it again and make the change anew.
var ErrSettingsChanged = errors.New("claude: the settings file changed since it was read")

// ErrOutsideRepository is a file of a project that is a link out of its git
// repository: the link may have come with the repository, and a write would go
// to a file of someone's. A worktree may link to the main checkout.
var ErrOutsideRepository = errors.New("claude: the file is a link out of its repository")

// Hook is a command hook in the settings.
type Hook struct {
	Event HookEvent
	// Matcher picks what the hook runs at: tool names or a regular expression
	// of them for the tool events, a notification type, a source; empty is
	// every one.
	Matcher string
	// Command is a line for the shell, not a program and its arguments: a
	// path with a space goes in quotes, && and a variable work.
	Command string
	// Timeout is how long the hook may run: whole seconds in the settings,
	// rounded up. Zero is Claude Code's default; under a second is an error
	// of SetHooks — a number without its unit, 30 for 30*time.Second.
	Timeout time.Duration
	// Async runs the hook in the background; AsyncRewake also wakes the model
	// when it exits with ExitBlock.
	Async       bool
	AsyncRewake bool
}

// StatusLine is the statusline command of the settings.
type StatusLine struct {
	Command string // a line for the shell, as Hook.Command
	Padding int    // extra columns around it
	// RefreshInterval is the time between runs besides the events, in whole
	// seconds as Hook.Timeout; zero is on events only, under a second an
	// error of SetStatusLine.
	RefreshInterval time.Duration
}

// Permissions are rules of the permission system: Bash(git diff:*), Read,
// mcp__server__tool.
type Permissions struct {
	Allow []string
	Deny  []string
	Ask   []string
}

// ReadSettings reads the settings file at path. A missing or empty file is
// empty settings, so a project without one gets one on Write.
func ReadSettings(path string) (*Settings, error) {
	f, err := jsonobj.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("claude: the settings: %w", err)
	}

	return &Settings{file: f}, nil
}

// Write writes the settings to path through a temporary file, so Claude Code
// never reads half of them, and only when they changed: it watches its
// settings and reloads them on a change. It reports whether the file
// changed, and refuses with ErrSettingsChanged a file ReadSettings read that
// someone wrote since. A link is followed, but not out of the repository:
// ErrOutsideRepository. An old file keeps its mode — one others may read
// stays so, which matters before SetEnv puts a secret in; a new one is 0600.
func (s *Settings) Write(path string) (bool, error) {
	changed, err := s.file.Write(path)

	return changed, file.Wrap(err, "claude: the settings", path, ErrSettingsChanged, ErrOutsideRepository)
}

// hookEntry is a hook as the settings hold it.
type hookEntry struct {
	Type        string `json:"type"`
	Command     string `json:"command,omitempty"`
	Timeout     int    `json:"timeout,omitempty"`
	Async       bool   `json:"async,omitempty"`
	AsyncRewake bool   `json:"asyncRewake,omitempty"`
}

// Hooks are the command hooks of the settings, event by event and group by
// group in the order of the file.
func (s *Settings) Hooks() []Hook {
	read := s.file.Root().Hooks()
	out := make([]Hook, 0, len(read))
	for _, c := range read {
		var h hookEntry
		_ = jsonobj.Decode(c.Handler, &h) // Read read the command of it
		out = append(out, Hook{Event: HookEvent(c.Event), Matcher: c.Matcher, Command: h.Command,
			Timeout: time.Duration(h.Timeout) * time.Second, Async: h.Async, AsyncRewake: h.AsyncRewake})
	}

	return out
}

// SetHooks puts hooks in place of the consumer's own: a command hook whose
// command own claims and that is not one of hooks takes the place of a new
// one of its event, or goes — also from events hooks no longer have — and an
// event left without groups goes; one of hooks already there stays in its
// place, and one left over goes to the end of its event, in a group of its
// own. Hooks of others stay where they were. own must claim hooks too: one
// it does not would be added again by each SetHooks. No hooks at all take the
// consumer's own out: SetHooks(own, nil). Nothing changes on an error.
func (s *Settings) SetHooks(own func(command string) bool, hs []Hook) error {
	want := make([]jsonobj.Hook, 0, len(hs))
	for _, h := range hs {
		timeout, err := jsonobj.Seconds(h.Timeout)
		if err != nil {
			return fmt.Errorf("claude: the timeout of the hook %s %q: %w", h.Event, h.Command, err)
		}
		want = append(want, jsonobj.Hook{Event: string(h.Event), Matcher: h.Matcher, Handler: parse.Encode(hookEntry{
			Type: jsonobj.TypeCommand, Command: h.Command, Timeout: timeout, Async: h.Async, AsyncRewake: h.AsyncRewake})})
	}
	if err := s.file.Root().SetHooks(own, want); err != nil {
		return fmt.Errorf("claude: the settings: %w", err)
	}

	return nil
}

// StatusLine is the statusline command of the settings; false when there is
// none. A padding or an interval of another type than a number reads as zero:
// the statusline is still the person's.
func (s *Settings) StatusLine() (StatusLine, bool) {
	var l struct {
		Type            string `json:"type"`
		Command         string `json:"command"`
		Padding         int    `json:"padding"`
		RefreshInterval int    `json:"refreshInterval"`
	}
	raw, ok := s.file.Root().Get("statusLine")
	if !ok || !jsonobj.Decode(raw, &l) || l.Type != jsonobj.TypeCommand || l.Command == "" {
		return StatusLine{}, false
	}

	return StatusLine{Command: l.Command, Padding: l.Padding, RefreshInterval: time.Duration(l.RefreshInterval) * time.Second}, true
}

// SetStatusLine makes l the statusline. Padding and RefreshInterval of zero
// take the keys out; the keys of the statusline it does not know — whether
// to hide the vim mode — stay.
func (s *Settings) SetStatusLine(l StatusLine) error {
	if l.Command == "" {
		return errors.New("claude: a statusline without a command")
	}
	refresh, err := jsonobj.Seconds(l.RefreshInterval)
	if err != nil {
		return fmt.Errorf("claude: the refresh interval of the statusline: %w", err)
	}
	o, err := s.file.Root().Child("statusLine")
	if err != nil {
		return fmt.Errorf("claude: the settings: %w", err)
	}
	o.Set("type", parse.Encode(jsonobj.TypeCommand))
	o.Set("command", parse.Encode(l.Command))
	for _, kv := range []struct {
		key string
		v   int
	}{{"padding", l.Padding}, {"refreshInterval", refresh}} {
		if kv.v == 0 {
			o.Del(kv.key)
		} else {
			o.Set(kv.key, parse.Encode(kv.v))
		}
	}
	s.file.Root().SetChild("statusLine", o)

	return nil
}

// RemoveStatusLine takes the statusline out. Whether it is the consumer's own
// to take out is the consumer's to tell by StatusLine.
func (s *Settings) RemoveStatusLine() { s.file.Root().Del("statusLine") }

// SetEnv sets the variables Claude Code gives its session and everything it
// starts; the others stay. A new variable goes after the old ones, in the
// order of names.
func (s *Settings) SetEnv(env map[string]string) error {
	if len(env) == 0 {
		return nil
	}
	o, err := s.file.Root().Child("env")
	if err != nil {
		return fmt.Errorf("claude: the settings: %w", err)
	}
	for _, k := range slices.Sorted(maps.Keys(env)) {
		o.Set(k, parse.Encode(env[k]))
	}
	s.file.Root().SetChild("env", o)

	return nil
}

// Env is the variables of the settings, nil when there are none. A value
// that is not a string — a mistake in a file a person edits — is left out,
// as Claude Code does not set it either.
func (s *Settings) Env() map[string]string {
	return parse.StringMap(s.value("env"))
}

// Permissions is the rules of the settings in their order. A list that is
// not a list, and a rule that is not a string, are left out: the rules that
// can be read are still the rules.
func (s *Settings) Permissions() Permissions {
	lists, _ := s.value("permissions").(map[string]any)

	return Permissions{Allow: parse.Strings(lists["allow"]), Deny: parse.Strings(lists["deny"]), Ask: parse.Strings(lists["ask"])}
}

// value is the key of the settings decoded into any, nil when it is not
// there.
func (s *Settings) value(key string) any {
	raw, _ := s.file.Root().Get(key)
	var v any
	_ = json.Unmarshal(raw, &v) // a value of the object is JSON; none leaves nil

	return v
}

// CrossSessionAccept is the value of crossSessionInbound that takes the
// message of another session of the machine without asking. Without it a
// message from a session of another kind of permission mode — bypass and the
// modes that ask — waits for a person to approve it in a dialog, with a
// Notification permission_prompt. Taken, it comes as a UserPromptSubmit of
// a <cross-session-message> with the sender's from-mode (2.1.346, live).
const CrossSessionAccept = "accept"

// CrossSessionInbound is the value of crossSessionInbound, false when the
// key is not there or is not a string.
func (s *Settings) CrossSessionInbound() (string, bool) {
	v, ok := s.value(crossSessionKey).(string)

	return v, ok
}

// SetCrossSessionInbound sets crossSessionInbound; empty takes the key out.
// Whether the value there was the consumer's own to take out is the
// consumer's to tell by CrossSessionInbound.
func (s *Settings) SetCrossSessionInbound(v string) {
	if v == "" {
		s.file.Root().Del(crossSessionKey)

		return
	}
	s.file.Root().Set(crossSessionKey, parse.Encode(v))
}

const crossSessionKey = "crossSessionInbound"

// AddPermissions adds the rules not there yet to the end of their lists; the
// rules there and the other keys of the permissions stay.
func (s *Settings) AddPermissions(p Permissions) error {
	if len(p.Allow)+len(p.Deny)+len(p.Ask) == 0 {
		return nil
	}
	o, err := s.file.Root().Child("permissions")
	if err != nil {
		return fmt.Errorf("claude: the settings: %w", err)
	}
	for _, l := range []struct {
		key   string
		rules []string
	}{{"allow", p.Allow}, {"deny", p.Deny}, {"ask", p.Ask}} {
		if len(l.rules) == 0 {
			continue
		}
		var list []string
		if raw, ok := o.Get(l.key); ok && string(raw) != jsonNull {
			if err := json.Unmarshal(raw, &list); err != nil {
				return fmt.Errorf("claude: permissions.%s is not a list of rules: %w", l.key, err)
			}
		}
		n := len(list)
		for _, r := range l.rules {
			if !slices.Contains(list, r) {
				list = append(list, r)
			}
		}
		if len(list) > n {
			o.Set(l.key, parse.Encode(list))
		}
	}
	s.file.Root().SetChild("permissions", o)

	return nil
}
