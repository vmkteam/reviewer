package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"time"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/jsonobj"
	"github.com/vmkteam/agentkit/internal/parse"
)

// UserHooksPath is the hooks file of a person's own, in CODEX_HOME: its
// hooks run in every directory. config.toml may hold hooks too, under
// [hooks].
func UserHooksPath(home string) string { return filepath.Join(home, "hooks.json") }

// ProjectHooksPath is the hooks file of a project. Codex reads it only in a
// project it trusts, and runs a hook of it only once the person trusted
// that hook.
func ProjectHooksPath(project string) string {
	return filepath.Join(project, ".codex", "hooks.json")
}

// Hook is a command hook of a hooks file.
type Hook struct {
	Event HookEvent
	// Matcher picks the tools the hook runs at, a regular expression of
	// their names — Bash; empty is every one, and every time at the events
	// that are not about a tool.
	Matcher string
	// Command is a line of the user's shell, not a path: && and quotes work
	// in it, and a path with a space needs them.
	Command string
	// Timeout is in whole seconds in the file, rounded up; zero is
	// DefaultHookTimeout, and one under a second an error: a number written
	// without its unit.
	Timeout       time.Duration
	StatusMessage string // shown while the hook runs
}

// DefaultHookTimeout is the timeout of a hook without one.
const DefaultHookTimeout = 600 * time.Second

// HooksFile is a hooks file of Codex — hooks.json — as a whole. A person
// edits it too, so what HooksFile does not change stays as it was: the hooks
// of others, the keys it does not know and the order of all of them. The
// zero value is an empty file: one to change is read with ReadHooksFile.
type HooksFile struct {
	file jsonobj.File
}

// ErrHooksChanged is a hooks file that changed after ReadHooksFile read it.
// Read it again and make the change anew.
var ErrHooksChanged = errors.New("codex: the hooks file changed since it was read")

// ErrOutsideRepository is a file of a project that is a link out of its git
// repository: the link may have come with the repository, and a write would go
// to a file of someone's. A worktree may link to the main checkout.
var ErrOutsideRepository = errors.New("codex: the file is a link out of its repository")

// ReadHooksFile reads the hooks file at path. A missing or empty file is an
// empty one, so a project without one gets one on Write.
func ReadHooksFile(path string) (*HooksFile, error) {
	f, err := jsonobj.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("codex: the hooks file: %w", err)
	}

	return &HooksFile{file: f}, nil
}

// Write writes the file to path through a temporary file, so Codex never
// reads half of it, and only when it changed. It reports whether the file
// changed, and refuses with ErrHooksChanged a file ReadHooksFile read that
// someone wrote since. A link is followed, but not out of the repository:
// ErrOutsideRepository. An old file keeps its mode, a new one is 0600.
func (f *HooksFile) Write(path string) (bool, error) {
	changed, err := f.file.Write(path)

	return changed, file.Wrap(err, "codex: the hooks file", path, ErrHooksChanged, ErrOutsideRepository)
}

// hookEntry is a hook as the file holds it.
type hookEntry struct {
	Type          string `json:"type"`
	Command       string `json:"command,omitempty"`
	Timeout       int    `json:"timeout,omitempty"`
	StatusMessage string `json:"statusMessage,omitempty"`
}

// Hooks are the command hooks of the file, event by event and group by group
// in the order of the file.
func (f *HooksFile) Hooks() []Hook {
	read := f.file.Root().Hooks()
	out := make([]Hook, 0, len(read))
	for _, c := range read {
		var h hookEntry
		_ = jsonobj.Decode(c.Handler, &h) // Read read the command of it
		out = append(out, Hook{Event: HookEvent(c.Event), Matcher: c.Matcher, Command: h.Command,
			Timeout: time.Duration(h.Timeout) * time.Second, StatusMessage: h.StatusMessage})
	}

	return out
}

// holdsOnly tells whether each command hook of the file with the event, the
// matcher and the command of w has nothing else to it but what a Hook holds:
// onFailure and commandWindows of a hook hooks/list does not tell.
func (f *HooksFile) holdsOnly(w Hook) bool {
	for _, c := range f.file.Root().Hooks() {
		var h hookEntry
		_ = jsonobj.Decode(c.Handler, &h) // Read read the command of it
		if HookEvent(c.Event) != w.Event || c.Matcher != w.Matcher || h.Command != w.Command {
			continue
		}
		whole := json.NewDecoder(bytes.NewReader(c.Handler))
		whole.DisallowUnknownFields()
		if whole.Decode(&h) != nil {
			return false
		}
	}

	return true
}

// SetHooks puts hooks in place of the consumer's own. Codex keys the trust of
// a hook by its place — the event, the group, the hook in it — so a hook of
// the consumer's that is one of hooks stays where it is; one that is not
// takes the place of a new one of its event — of its matcher, or of any when
// it is alone in its group — and keeps its key, to be trusted again as
// modified; one with no new one to take its place goes, and the hooks after
// it move up and need the trust of the person again. A new one left over
// goes to the end of its event, in a group of its own; a group or an event
// left empty goes. Hooks of others stay as they were. No hooks takes all of
// the consumer's away. own must claim hooks too: one it does not would be
// added again by each SetHooks. Nothing changes on an error.
func (f *HooksFile) SetHooks(own func(command string) bool, hs []Hook) error {
	want := make([]jsonobj.Hook, 0, len(hs))
	for _, h := range hs {
		timeout, err := jsonobj.Seconds(h.Timeout)
		if err != nil {
			return fmt.Errorf("codex: the timeout of the hook %s %q: %w", h.Event, h.Command, err)
		}
		want = append(want, jsonobj.Hook{Event: string(h.Event), Matcher: h.Matcher, Handler: parse.Encode(hookEntry{
			Type: jsonobj.TypeCommand, Command: h.Command, Timeout: timeout, StatusMessage: h.StatusMessage})})
	}
	if err := f.file.Root().SetHooks(own, want); err != nil {
		return fmt.Errorf("codex: the hooks file: %w", err)
	}

	return nil
}
