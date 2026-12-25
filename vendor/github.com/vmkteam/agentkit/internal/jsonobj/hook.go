package jsonobj

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/vmkteam/agentkit/internal/parse"
)

// TypeCommand is the type of a handler that runs a command; the others send
// a prompt to a model, run an agent, call a URL or an MCP tool.
const TypeCommand = "command"

// The keys of the hooks of a file, whose form Claude Code and Codex share —
// the settings of one, hooks.json of the other: under the key hooks, an
// object of events, each a list of groups, each a matcher and a list of
// handlers. The harness package makes and reads the handlers; this one only
// finds them and puts them in place.
const (
	keyHooks   = "hooks"
	keyMatcher = "matcher"
)

// Seconds is d in the whole seconds the files hold, rounded up; zero stays
// zero. What is under a second is refused, not rounded: it is a number without
// its unit, and a hook of one second would pass for one of thirty.
func Seconds(d time.Duration) (int, error) {
	if d != 0 && d < time.Second {
		return 0, fmt.Errorf("%v is under a second", d)
	}

	return int((d + time.Second - 1) / time.Second), nil
}

// Hook is a command hook: its event, the matcher of its group and its
// handler as JSON, with the type and the command.
type Hook struct {
	Event   string
	Matcher string
	Handler json.RawMessage
}

// Hooks are the command hooks of o, event by event and group by group in
// the order of the file. What is not understood is passed over: hooks that
// are no object are none.
func (o *Object) Hooks() []Hook {
	events, err := o.Child(keyHooks)
	if err != nil {
		return nil
	}
	var out []Hook
	for _, event := range events.Keys() {
		raw, _ := events.Get(event)
		groups, _ := readGroups(raw)
		for _, g := range groups {
			for _, h := range g.hooks {
				if _, ok := command(h); ok && g.obj != nil {
					out = append(out, Hook{Event: event, Matcher: g.matcher, Handler: h})
				}
			}
		}
	}

	return out
}

// SetHooks puts hooks in the place of the command hooks of o that own claims,
// as placeHooks does. Each of hooks needs an event and a command own claims:
// one it does not would be added again by each SetHooks. o is left as it was
// on an error.
func (o *Object) SetHooks(own func(command string) bool, hooks []Hook) error {
	if own == nil {
		return errors.New("SetHooks without own: which hooks are the consumer's")
	}
	for _, h := range hooks {
		c, ok := command(h.Handler)
		if h.Event == "" || !ok {
			return fmt.Errorf("a hook without an event or a command: %s %s", h.Event, h.Handler)
		}
		if !own(c) {
			return fmt.Errorf("own does not claim the hook %q", c)
		}
	}
	events, err := o.Child(keyHooks)
	if err != nil {
		return err
	}
	changed, err := placeHooks(events, own, hooks)
	if err != nil {
		return err
	}
	if changed { // else the file stays as it is: a person's empty hooks too
		o.SetChild(keyHooks, events)
	}

	return nil
}

// command is the command of a command handler that has one.
func command(raw json.RawMessage) (string, bool) {
	var h struct {
		Type    string `json:"type"`
		Command string `json:"command"`
	}
	if !Decode(raw, &h) || h.Type != TypeCommand || h.Command == "" {
		return "", false
	}

	return h.Command, true
}

// group is a group of an event; obj is nil for one not understood — no
// object, or hooks that are no list — which stays as it is.
type group struct {
	raw     json.RawMessage
	obj     *Object
	matcher string
	hooks   []json.RawMessage // a hook that goes is nil
	changed bool
	rematch bool // the matcher changed
}

// readGroups are the groups of an event, false when they are no list.
func readGroups(raw json.RawMessage) ([]*group, bool) {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return nil, false
	}
	out := make([]*group, 0, len(list))
	for _, graw := range list {
		g := &group{raw: graw}
		out = append(out, g)
		obj, err := Parse(graw)
		if err != nil {
			continue
		}
		hraw, _ := obj.Get(keyHooks)
		if json.Unmarshal(hraw, &g.hooks) != nil {
			continue
		}
		g.obj = obj
		mraw, _ := obj.Get(keyMatcher)
		_ = json.Unmarshal(mraw, &g.matcher) // another type is none
	}

	return out, true
}

// place is a hook of own in the file: its event, its group and its index there.
type place struct {
	event string
	g     *group
	i     int
}

// event is an event of the file with its groups; none — not a list.
type event struct {
	name   string
	groups []*group
}

// placeHooks puts hooks in the place of the command hooks of events that own
// claims and reports whether events changed. A hook of own that is one of
// hooks — the same event, matcher and handler — stays as it is. One that is
// not takes the place of a hook of its event not there yet — one of its matcher,
// or of any when it is alone in its group, which takes the matcher then — or
// goes when there is none; a group or an event left empty goes with it. A
// hook left over goes to the end of its event, in a group of its own. The
// place matters to Codex, which keys the trust of a hook by it: a changed
// hook of own keeps its key, and the hooks after it keep theirs. Hooks of
// others stay as they were, byte for byte. events is left as it was on an
// error.
func placeHooks(events *Object, own func(command string) bool, hooks []Hook) (bool, error) {
	for _, h := range hooks {
		if raw, ok := events.Get(h.Event); ok {
			if _, isList := readGroups(raw); !isList {
				return false, fmt.Errorf("the hooks of %s are not a list", h.Event)
			}
		}
	}
	all, mine := readEvents(events, own)
	m := newMatch(hooks)
	m.place(mine)

	empty := make(map[string]bool) // the events changed, whether they are left empty
	for _, e := range all {
		if out, changed := e.bytes(); changed {
			events.Set(e.name, parse.Encode(out))
			empty[e.name] = len(out) == 0
		}
	}
	for i, h := range hooks {
		if !m.used[i] {
			addGroup(events, h)
			empty[h.Event] = false
		}
	}
	for event, e := range empty {
		if e {
			events.Del(event)
		}
	}

	return len(empty) > 0, nil
}

// readEvents are the events of the file, and the hooks of own in it.
func readEvents(events *Object, own func(string) bool) ([]event, []place) {
	all := make([]event, 0, events.Len())
	var mine []place
	for _, name := range events.Keys() {
		raw, _ := events.Get(name)
		groups, _ := readGroups(raw)
		all = append(all, event{name, groups})
		for _, g := range groups {
			if g.obj == nil {
				continue
			}
			for i, h := range g.hooks {
				if c, ok := command(h); ok && own(c) {
					mine = append(mine, place{name, g, i})
				}
			}
		}
	}

	return all, mine
}

// place keeps the hooks of own that are among the hooks of m, then puts one
// not used yet in the place of each of the others, or takes it out.
func (m *match) place(mine []place) {
	var gone []place
	for _, p := range mine {
		if !m.take(p.event, p.g.matcher, p.g.hooks[p.i]) {
			gone = append(gone, p)
		}
	}
	for _, p := range gone {
		p.g.changed = true
		i := m.next(p.event, p.g.matcher, len(p.g.hooks) == 1)
		if i < 0 {
			p.g.hooks[p.i] = nil

			continue
		}
		p.g.hooks[p.i] = m.hooks[i].Handler
		if m.hooks[i].Matcher != p.g.matcher {
			p.g.matcher, p.g.rematch = m.hooks[i].Matcher, true
		}
	}
}

// bytes are the groups of the event as they are now, and whether any changed.
func (e event) bytes() ([]json.RawMessage, bool) {
	if !slices.ContainsFunc(e.groups, func(g *group) bool { return g.changed }) {
		return nil, false
	}
	out := make([]json.RawMessage, 0, len(e.groups))
	for _, g := range e.groups {
		if raw, keep := g.bytes(); keep {
			out = append(out, raw)
		}
	}

	return out, true
}

// addGroup adds h at the end of its event, in a group of its own; the event
// is a list or none.
func addGroup(events *Object, h Hook) {
	groups := make([]json.RawMessage, 0, 1)
	if raw, ok := events.Get(h.Event); ok {
		_ = json.Unmarshal(raw, &groups) // a list: placeHooks checked it
	}
	g := New()
	if h.Matcher != "" {
		g.Set(keyMatcher, parse.Encode(h.Matcher))
	}
	g.Set(keyHooks, parse.Encode([]json.RawMessage{h.Handler}))
	events.Set(h.Event, parse.Encode(append(groups, g.Bytes())))
}

// bytes is the group as it is now, false when it is left without hooks.
func (g *group) bytes() (json.RawMessage, bool) {
	if !g.changed {
		return g.raw, true
	}
	kept := slices.DeleteFunc(g.hooks, func(h json.RawMessage) bool { return h == nil })
	if len(kept) == 0 {
		return nil, false
	}
	g.obj.Set(keyHooks, parse.Encode(kept))
	if g.rematch && g.matcher == "" {
		g.obj.Del(keyMatcher)
	} else if g.rematch {
		g.obj.Set(keyMatcher, parse.Encode(g.matcher))
	}

	return g.obj.Bytes(), true
}

// match hands out hooks, each once.
type match struct {
	hooks []Hook
	want  []any // the handlers decoded, to compare by what they say
	used  []bool
}

func newMatch(hooks []Hook) *match {
	m := &match{hooks: hooks, want: make([]any, len(hooks)), used: make([]bool, len(hooks))}
	for i, h := range hooks {
		_ = json.Unmarshal(h.Handler, &m.want[i]) // SetHooks checked it is a command
	}

	return m
}

// take marks the first hook not used yet that is h of event under matcher —
// the same handler by what it says, not by its bytes — and reports whether
// there was one.
func (m *match) take(event, matcher string, h json.RawMessage) bool {
	var have any
	if json.Unmarshal(h, &have) != nil {
		return false
	}
	for i, w := range m.hooks {
		if !m.used[i] && w.Event == event && w.Matcher == matcher && reflect.DeepEqual(have, m.want[i]) {
			m.used[i] = true

			return true
		}
	}

	return false
}

// next marks the first hook not used yet of event and matcher, else, with
// anyMatcher, of event alone. -1 — none.
func (m *match) next(event, matcher string, anyMatcher bool) int {
	pick := func(fits func(Hook) bool) int {
		for i, w := range m.hooks {
			if !m.used[i] && w.Event == event && fits(w) {
				m.used[i] = true

				return i
			}
		}

		return -1
	}
	if i := pick(func(w Hook) bool { return w.Matcher == matcher }); i >= 0 || !anyMatcher {
		return i
	}

	return pick(func(Hook) bool { return true })
}
