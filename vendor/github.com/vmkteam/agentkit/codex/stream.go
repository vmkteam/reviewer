package codex

import (
	"cmp"
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// EventKind is what an Event reports.
type EventKind string

const (
	EventSession    EventKind = "session"     // the thread is known: Event.Session
	EventText       EventKind = "text"        // the agent said something: Event.Text
	EventTool       EventKind = "tool"        // the agent used a tool: Event.Tool, Detail, ToolID, Input
	EventToolResult EventKind = "tool_result" // a tool ended: Event.ToolID, Output, Failed
	EventUsage      EventKind = "usage"       // a turn completed: Event.Usage, the thread's total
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
	// Input is the arguments of an MCP call, and the item itself for the
	// other tools: a command, a search, a file change.
	Input   json.RawMessage
	Output  string
	Failed  bool
	Usage   *TokenUsage
	Message string
}

// TokenUsage is the token count of a turn: for the whole thread so far, so
// a continued thread counts its earlier runs too. InputTokens includes the
// cache, read and written.
type TokenUsage struct {
	InputTokens           int `json:"input_tokens"`
	CachedInputTokens     int `json:"cached_input_tokens"`
	CacheWriteInputTokens int `json:"cache_write_input_tokens"`
	OutputTokens          int `json:"output_tokens"`
	ReasoningOutputTokens int `json:"reasoning_output_tokens"`
}

// TurnError is how a turn failed: the message and, where the message carries
// the body of the API's answer, its kind and HTTP status.
type TurnError struct {
	Message string
	Kind    string // error.code or error.type of the body: model_not_found, invalid_request_error, …
	Status  int
}

// Stream reads the JSONL of codex exec line by line. Lines that are not JSON
// or not known are skipped, so a release that adds kinds of events, or a run
// cut off mid-line, reads up to where it is understood. The zero value is
// ready to use. It is of one run and one goroutine.
type Stream struct {
	// OnEvent gets the progress as it is read; nil is none. It is called from
	// Line.
	OnEvent func(Event)
	// Dir is the working directory of the run: the paths of file changes
	// under it, or under the path it resolves to, are shown relative to it.
	// A path from elsewhere — a container's /work — stays whole.
	Dir string

	Session string // the thread id
	Model   string // the model, if the stream names it; 0.180.0 does not
	// Turns are the turns completed by this process.
	Turns int
	// Usage is of the last completed turn: the thread's total.
	Usage *TokenUsage

	texts   []string   // the agent's messages in order
	stop    string     // the event the turn ended on
	failed  *TurnError // turn.failed
	pending *TurnError // the last error event that is no retry, cleared by a completed turn
	base    parse.Base // shows the paths under Dir
}

type item struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Text    string `json:"text"`
	Command string `json:"command"`
	Server  string `json:"server"`
	Tool    string `json:"tool"`
	Query   string `json:"query"`
	Changes []struct {
		Path string `json:"path"`
	} `json:"changes"`
	Status string `json:"status"` // in_progress, completed, failed, declined

	// command_execution
	Output   string `json:"aggregated_output"`
	ExitCode *int   `json:"exit_code"`

	// mcp_tool_call
	Arguments json.RawMessage `json:"arguments"`
	Result    *struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	} `json:"result"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`

	raw json.RawMessage
}

type line struct {
	Type     string          `json:"type"`
	ThreadID string          `json:"thread_id"`
	Model    string          `json:"model"`
	Item     json.RawMessage `json:"item"`
	Usage    *TokenUsage     `json:"usage"`
	Message  string          `json:"message"` // error
	Error    struct {
		Message string `json:"message"`
	} `json:"error"` // turn.failed
}

// Line reads one line of stdout, without the newline.
func (s *Stream) Line(b []byte) {
	var l line
	if !parse.Object(b, &l) {
		return
	}
	if l.Model != "" {
		s.Model = l.Model
	}

	switch l.Type {
	case "thread.started":
		if s.Session == "" && l.ThreadID != "" {
			s.Session = l.ThreadID
			s.emit(Event{Kind: EventSession, Session: l.ThreadID})
		}
	case "item.started", "item.completed":
		it := item{raw: l.Item}
		if !parse.Decode(l.Item, &it) {
			return
		}
		if l.Type == "item.started" {
			s.started(&it)
		} else {
			s.completed(&it)
		}
	case "turn.completed":
		s.Turns++
		s.stop = l.Type
		if l.Usage != nil {
			s.Usage = l.Usage
			s.emit(Event{Kind: EventUsage, Usage: l.Usage})
		}
		s.pending = nil // the errors before it worked out
	case "turn.failed":
		e := turnError(l.Error.Message)
		s.failed, s.stop = &e, l.Type
	case eventError:
		// A retry is no failure: a run cancelled amid its retries was
		// cancelled, not failed.
		if isRetry(l.Message) {
			s.emit(Event{Kind: EventRetry, Message: strings.TrimSpace(l.Message)})

			return
		}
		e := turnError(l.Message)
		s.pending, s.stop = &e, l.Type
	}
}

// eventError is an error of the turn: a retry, or the failure the stream
// ends on.
const eventError = "error"

// Stop is the event the run stopped on, in Codex's words: turn.completed,
// turn.failed, error; empty for a run cut off mid-turn.
func (s *Stream) Stop() string {
	if s.stop == eventError && s.pending == nil {
		return "" // the error was worked out, and no turn ended after it
	}

	return s.stop
}

// Completed reports a turn that ended by itself.
func (s *Stream) Completed() bool {
	return s.Turns > 0 && s.failed == nil
}

// Failure is how the run failed: the failed turn, or an error the stream
// ended on without a turn completing after it. Nil when it did not fail.
func (s *Stream) Failure() *TurnError {
	if s.failed != nil {
		return s.failed
	}

	return s.pending
}

// Text is the agent's last message, not all its messages joined: the ones
// before it are what it was about to do.
func (s *Stream) Text() string {
	if len(s.texts) == 0 {
		return ""
	}

	return s.texts[len(s.texts)-1]
}

// Texts are the agent's messages in order, the last one included.
func (s *Stream) Texts() []string {
	return slices.Clone(s.texts)
}

func (s *Stream) started(it *item) {
	if s.OnEvent == nil { // the details are for a reader only
		return
	}
	e := Event{Kind: EventTool, Tool: it.Type, ToolID: it.ID, Input: it.raw}
	switch it.Type {
	case "command_execution":
		e.Detail = commandDetail(it.Command)
	case "mcp_tool_call":
		e.Detail = strings.Trim(it.Server+"."+it.Tool, ".")
		e.Input = it.Arguments
	case "web_search":
		e.Detail = parse.Detail(it.Query)
	default:
		return
	}
	s.emit(e)
}

func (s *Stream) completed(it *item) {
	switch it.Type {
	case "agent_message":
		if text := strings.TrimSpace(it.Text); text != "" {
			s.texts = append(s.texts, text)
			s.emit(Event{Kind: EventText, Text: text})
		}
	case "file_change":
		// A change comes whole: its start says nothing the end does not.
		for _, c := range it.Changes {
			s.emit(Event{Kind: EventTool, Tool: it.Type, Detail: parse.Detail(s.base.Rel(s.Dir, c.Path)), ToolID: it.ID, Input: it.raw})
		}
		s.emit(Event{Kind: EventToolResult, ToolID: it.ID, Failed: it.failed()})
	case "command_execution", "web_search":
		s.emit(Event{Kind: EventToolResult, ToolID: it.ID, Output: it.Output, Failed: it.failed()})
	case "mcp_tool_call":
		e := Event{Kind: EventToolResult, ToolID: it.ID, Failed: it.failed()}
		if it.Result != nil {
			parts := make([]string, 0, len(it.Result.Content))
			for _, c := range it.Result.Content {
				if c.Type == "text" {
					parts = append(parts, c.Text)
				}
			}
			e.Output = strings.Join(parts, "\n")
		}
		if it.Error != nil && it.Error.Message != "" {
			e.Output, e.Failed = it.Error.Message, true
		}
		s.emit(e)
	}
}

// failed reports an item that failed, was declined or exited non-zero.
func (it *item) failed() bool {
	return it.Status == "failed" || it.Status == "declined" || it.ExitCode != nil && *it.ExitCode != 0
}

func (s *Stream) emit(e Event) {
	if s.OnEvent != nil {
		s.OnEvent(e)
	}
}

// retryRe is a request Codex repeats by itself: "Reconnecting... 2/5",
// "Falling back from WebSockets to HTTPS transport".
var retryRe = regexp.MustCompile(`(?i)^\s*(reconnecting|falling back)\b`)

func isRetry(message string) bool {
	return retryRe.MatchString(message)
}

// turnError reads the failure out of a message: Codex puts the body of the
// API's answer in it as JSON, after a prefix or as is.
func turnError(message string) TurnError {
	e := TurnError{Message: strings.TrimSpace(message)}
	i := strings.IndexByte(message, '{')
	if i < 0 {
		return e
	}
	var body struct {
		Type   string `json:"type"`
		Code   string `json:"code"`
		Status int    `json:"status"`
		Error  *struct {
			Type string `json:"type"`
			Code string `json:"code"`
		} `json:"error"`
	}
	var raw json.RawMessage // the object alone: text may follow it
	if json.NewDecoder(strings.NewReader(message[i:])).Decode(&raw) != nil || !parse.Decode(raw, &body) {
		return e
	}
	if body.Error != nil {
		e.Kind = cmp.Or(body.Error.Code, body.Error.Type)
	}
	e.Kind = cmp.Or(e.Kind, body.Code, body.Type)
	if e.Kind == "error" { // the envelope's type, not the failure's
		e.Kind = ""
	}
	e.Status = body.Status

	return e
}

// shellWrap is the shell Codex runs a command in: /bin/zsh -lc '…'.
var shellWrap = regexp.MustCompile(`(?s)^(?:/\S*/)?(?:ba|z)?sh\s+-l?c\s+(.*)$`)

// commandDetail is a command for a log: without the shell Codex wraps it in,
// its first line, cut to 120 runes.
func commandDetail(command string) string {
	command = strings.TrimSpace(command)
	if m := shellWrap.FindStringSubmatch(command); m != nil {
		command = unquote(m[1])
	}
	first, _, _ := strings.Cut(strings.TrimSpace(command), "\n")

	return parse.Detail(first)
}

// unquote takes the shell quotes off one argument: 'a b' or "a b".
func unquote(s string) string {
	if len(s) >= 2 && (s[0] == '\'' || s[0] == '"') && s[len(s)-1] == s[0] {
		return s[1 : len(s)-1]
	}

	return s
}
