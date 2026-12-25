package opencode

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// EventKind is what an Event reports.
type EventKind string

const (
	EventSession    EventKind = "session"     // the session is known: Event.Session
	EventText       EventKind = "text"        // the agent said something: Event.Text
	EventTool       EventKind = "tool"        // the agent used a tool: Event.Tool, Detail, ToolID, Input
	EventToolResult EventKind = "tool_result" // a tool ended: Event.ToolID, Output, Failed
	EventStep       EventKind = "step"        // a step finished: Event.Tokens and Event.Cost of the step
	EventRetry      EventKind = "retry"       // a request failed and is retried: Event.Message
)

// Event is the progress of a run as Stream reads it. Its Kind says which
// fields are set.
type Event struct {
	Kind    EventKind
	Session string
	Text    string
	Tool    string
	Detail  string // a short summary of what the tool works on
	ToolID  string
	Input   json.RawMessage // the tool's input as opencode has it
	Output  string          // the tool's output, or its error
	Failed  bool
	Tokens  Tokens
	Cost    float64 // as opencode prices the step
	Message string
}

// Tokens are the tokens of a step. Input excludes the cache; Output excludes
// the reasoning.
type Tokens struct {
	Input     int `json:"input"`
	Output    int `json:"output"`
	Reasoning int `json:"reasoning"`
	Cache     struct {
		Read  int `json:"read"`
		Write int `json:"write"`
	} `json:"cache"`
}

// Add is the sum of t and u.
func (t Tokens) Add(u Tokens) Tokens {
	t.Input += u.Input
	t.Output += u.Output
	t.Reasoning += u.Reasoning
	t.Cache.Read += u.Cache.Read
	t.Cache.Write += u.Cache.Write

	return t
}

// Total is all the tokens of a step: its input, the cache read and written,
// its output and reasoning — what the step's request and answer take of the
// context.
func (t Tokens) Total() int {
	return t.Input + t.Cache.Read + t.Cache.Write + t.Output + t.Reasoning
}

// ContextUsed is how much of the context of a model, its Limit.Context, the
// last step took, in percent from 0 to 100, as the TUI of opencode 2.5.1
// counts it: the Total of the step's tokens of the limit. The TUI shows it
// rounded, "4% used". An unknown limit, 0, is 0.
func (t Tokens) ContextUsed(limit int) float64 {
	if limit <= 0 {
		return 0
	}

	return min(float64(max(t.Total(), 0))/float64(limit)*100, 100)
}

// Error is the failure of a run, as its error event says it.
type Error struct {
	Type    string `json:"type"` // provider.quota, provider.auth, provider.no-route, …
	Message string `json:"message"`
	Status  int    `json:"status"` // the HTTP status of the provider's answer
	// RetryAfterMS is when the provider lets the request in again, if it
	// said.
	RetryAfterMS int64 `json:"retryAfterMs"`
}

// Stream reads the JSON events of opencode run line by line. Lines that are
// not JSON or not known are skipped, so a release that adds kinds of events,
// or a run cut off mid-line, reads up to where it is understood. The zero
// value is ready to use. It is of one run and one goroutine.
type Stream struct {
	// OnEvent gets the progress as it is read; nil is none. It is called from
	// Line.
	OnEvent func(Event)
	// Dir is the working directory of the run: paths under it are shown
	// relative to it.
	Dir string

	Session string
	Steps   int     // the steps finished: one model call each
	Tokens  Tokens  // of this run's steps
	Cost    float64 // of this run's steps, as opencode prices them
	Finish  string  // why the last step finished: stop, tool-calls, length, …
	// Error is the failure the run ended on; nil when it did not fail.
	Error *Error

	message string     // the id of the message the last text is of
	texts   []string   // the agent's messages in order, their parts joined by newlines
	base    parse.Base // shows the paths under Dir
}

type line struct {
	Type      string `json:"type"`
	SessionID string `json:"sessionID"`
	Part      struct {
		MessageID string `json:"messageID"`
		ID        string `json:"id"` // a tool call's
		Text      string `json:"text"`
		Tool      string `json:"tool"`
		State     struct {
			Status string          `json:"status"` // completed, error
			Input  json.RawMessage `json:"input"`
			Output string          `json:"output"`
			Error  string          `json:"error"`
		} `json:"state"`
		Reason string  `json:"reason"`
		Cost   float64 `json:"cost"`
		Tokens Tokens  `json:"tokens"`
	} `json:"part"`
	Error   *Error `json:"error"`
	Attempt int    `json:"attempt"`
}

// Line reads one line of stdout, without the newline.
func (s *Stream) Line(b []byte) {
	var l line
	if !parse.Object(b, &l) {
		return
	}
	if s.Session == "" && l.SessionID != "" {
		s.Session = l.SessionID
		s.emit(Event{Kind: EventSession, Session: l.SessionID})
	}

	switch l.Type {
	case "text":
		s.textPart(l.Part.MessageID, l.Part.Text)
	case "tool_use":
		// The call comes when it ended: the call and its result together.
		if p := &l.Part; s.OnEvent != nil && p.Tool != "" {
			s.emit(Event{Kind: EventTool, Tool: p.Tool, Detail: s.detail(p.State.Input), ToolID: p.ID, Input: p.State.Input})
			e := Event{Kind: EventToolResult, ToolID: p.ID, Output: p.State.Output}
			if p.State.Status == "error" {
				e.Output, e.Failed = p.State.Error, true
			}
			s.emit(e)
		}
	case "step_finish":
		s.Steps++
		s.Tokens = s.Tokens.Add(l.Part.Tokens)
		s.Cost += l.Part.Cost
		s.Finish = l.Part.Reason
		s.emit(Event{Kind: EventStep, Tokens: l.Part.Tokens, Cost: l.Part.Cost})
	case "retry":
		msg := "retry"
		if l.Attempt > 0 {
			msg = fmt.Sprintf("retry %d", l.Attempt)
		}
		if l.Error != nil && l.Error.Message != "" {
			msg += ": " + l.Error.Message
		}
		s.emit(Event{Kind: EventRetry, Message: msg})
	case "error":
		s.Error = l.Error
		if l.Error == nil || l.Error.Type == "" && l.Error.Message == "" {
			// A body of a form not known is still a failure, and its text is
			// all there is to tell why.
			s.Error = &Error{Message: "an error event of a form not known: " + short(string(b))}
		}
	}
}

// Text is the agent's last message, not the messages of all its steps
// joined: the ones before it are what it was about to do.
func (s *Stream) Text() string {
	if len(s.texts) == 0 {
		return ""
	}

	return s.texts[len(s.texts)-1]
}

// Texts are the agent's messages in order, the parts of each joined by
// newlines as in Text.
func (s *Stream) Texts() []string {
	return slices.Clone(s.texts)
}

// Completed reports a run whose last step ended the turn, without a failure.
// A step that called tools leaves the turn open: a run killed after it ended
// on what the agent was about to do.
func (s *Stream) Completed() bool {
	return s.Steps > 0 && s.Error == nil && s.Finish != "tool-calls" && s.Finish != ""
}

// short is the start of s, for a message.
func short(s string) string {
	const most = 200
	if r := []rune(s); len(r) > most {
		return string(r[:most])
	}

	return s
}

func (s *Stream) textPart(message, text string) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	if message != "" && message == s.message && len(s.texts) > 0 {
		s.texts[len(s.texts)-1] += "\n" + text
	} else {
		s.message = message
		s.texts = append(s.texts, text)
	}
	s.emit(Event{Kind: EventText, Text: text})
}

// detail is a short summary of a tool's input from the fields that say what
// it works on: a path, a pattern, a URL, the first line of a command.
func (s *Stream) detail(input json.RawMessage) string {
	var in struct {
		FilePath string `json:"filePath"`
		Path     string `json:"path"`
		Pattern  string `json:"pattern"`
		URL      string `json:"url"`
		Command  string `json:"command"`
	}
	if len(input) == 0 || !parse.Decode(input, &in) {
		return ""
	}
	command, _, _ := strings.Cut(strings.TrimSpace(in.Command), "\n")

	// The pattern before the path: a search in the working directory says
	// what it looks for.
	return parse.Detail(s.base.Rel(s.Dir, in.FilePath), in.Pattern, s.base.Rel(s.Dir, in.Path), in.URL, command)
}

func (s *Stream) emit(e Event) {
	if s.OnEvent != nil {
		s.OnEvent(e)
	}
}
