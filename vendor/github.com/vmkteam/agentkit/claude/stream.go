package claude

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// EventKind is what an Event reports.
type EventKind string

const (
	EventSession    EventKind = "session"     // the session is known: Event.Session
	EventText       EventKind = "text"        // the agent said something: Event.Text
	EventTool       EventKind = "tool"        // the agent called a tool: Event.Tool, Detail, ToolID, Input, Background
	EventToolResult EventKind = "tool_result" // a tool call ended: Event.ToolID, Output, Failed, Background
	EventAnswer     EventKind = "answer"      // an API answer, new or with new usage: Event.Answer
	EventRetry      EventKind = "retry"       // an API call failed and is retried: Event.Message
)

// Event is the progress of a run as Stream reads it. Its Kind says which
// fields are set.
type Event struct {
	Kind    EventKind
	Session string
	Text    string
	Tool    string
	Detail  string // ToolDetail of the input, its path relative to Stream.Dir
	ToolID  string
	Input   json.RawMessage // the whole input of the tool
	Output  string          // the text of a tool's result
	Failed  bool
	// Background is a call that runs on after it returned: a subagent or a
	// shell command started in the background.
	Background bool
	Answer     Message
	Message    string
}

// Usage is the token count of an API call or of a run, in the words of the
// Anthropic API. InputTokens excludes the cache.
type Usage struct {
	InputTokens              int `json:"input_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	OutputTokensDetails      struct {
		ThinkingTokens int `json:"thinking_tokens"` // part of OutputTokens
	} `json:"output_tokens_details"`
	CacheCreation CacheCreation `json:"cache_creation"`
	ServerToolUse ServerToolUse `json:"server_tool_use"`
}

// CacheCreation is CacheCreationInputTokens by how long the cache keeps them.
type CacheCreation struct {
	Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
	Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens"`
}

// ServerToolUse counts the requests to the API's server tools, billed apart
// from the tokens.
type ServerToolUse struct {
	WebSearchRequests int `json:"web_search_requests"`
	WebFetchRequests  int `json:"web_fetch_requests"`
}

// Add is the sum of u and v.
func (u Usage) Add(v Usage) Usage {
	u.InputTokens += v.InputTokens
	u.CacheCreationInputTokens += v.CacheCreationInputTokens
	u.CacheReadInputTokens += v.CacheReadInputTokens
	u.OutputTokens += v.OutputTokens
	u.OutputTokensDetails.ThinkingTokens += v.OutputTokensDetails.ThinkingTokens
	u.CacheCreation.Ephemeral5mInputTokens += v.CacheCreation.Ephemeral5mInputTokens
	u.CacheCreation.Ephemeral1hInputTokens += v.CacheCreation.Ephemeral1hInputTokens
	u.ServerToolUse.WebSearchRequests += v.ServerToolUse.WebSearchRequests
	u.ServerToolUse.WebFetchRequests += v.ServerToolUse.WebFetchRequests

	return u
}

// ModelUsage is the usage of one model in a result: modelUsage and
// model_usage_since_last_result.
type ModelUsage struct {
	InputTokens              int `json:"inputTokens"`
	OutputTokens             int `json:"outputTokens"`
	CacheReadInputTokens     int `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int `json:"cacheCreationInputTokens"`
	ThinkingTokens           int `json:"thinkingTokens"`
	// The parts of CacheCreationInputTokens by how long the cache keeps them.
	CacheCreation5mInputTokens int     `json:"cacheCreationEphemeral5mInputTokens"`
	CacheCreation1hInputTokens int     `json:"cacheCreationEphemeral1hInputTokens"`
	WebSearchRequests          int     `json:"webSearchRequests"` // no web fetches: the result's Usage has them
	CostUSD                    float64 `json:"costUSD"`
	// CanonicalModel is the model's id where the key is an alias.
	CanonicalModel string `json:"canonicalModel"`
}

// Usage is m in the words of the API.
func (m ModelUsage) Usage() Usage {
	u := Usage{
		InputTokens:              m.InputTokens,
		CacheCreationInputTokens: m.CacheCreationInputTokens,
		CacheReadInputTokens:     m.CacheReadInputTokens,
		OutputTokens:             m.OutputTokens,
		CacheCreation: CacheCreation{
			Ephemeral5mInputTokens: m.CacheCreation5mInputTokens,
			Ephemeral1hInputTokens: m.CacheCreation1hInputTokens,
		},
		ServerToolUse: ServerToolUse{WebSearchRequests: m.WebSearchRequests},
	}
	u.OutputTokensDetails.ThinkingTokens = m.ThinkingTokens

	return u
}

// Result is the last line of a run.
type Result struct {
	Subtype   string   `json:"subtype"` // success, or error_max_turns, error_during_execution, …
	IsError   bool     `json:"is_error"`
	Text      string   `json:"result"`
	Errors    []string `json:"errors"` // the failure of an error_* subtype, in words
	SessionID string   `json:"session_id"`
	NumTurns  int      `json:"num_turns"`
	// DurationAPIMS is the time in API calls of the session so far: its
	// earlier processes too, when it is continued.
	DurationAPIMS int `json:"duration_api_ms"`
	// TotalCostUSD is the process's so far, and the session's from 2.1.280
	// when it is continued.
	TotalCostUSD float64 `json:"total_cost_usd"`
	// Usage is the main loop of this turn only: no subagents, no compaction.
	Usage Usage `json:"usage"`
	// ModelUsage is by model, subagents included, as TotalCostUSD counts.
	ModelUsage map[string]ModelUsage `json:"modelUsage"`
	// ModelUsageSinceLastResult is the usage and cost since the previous
	// result of the same process: summed over the results, it is what the
	// process spent, whatever the session spent before it. Claude Code marks
	// it internal; it is read under a live test.
	ModelUsageSinceLastResult map[string]ModelUsage `json:"model_usage_since_last_result"`
	APIErrorStatus            int                   `json:"api_error_status"` // the HTTP status of the call that ended the turn
	APIErrorType              string                `json:"api_error_type"`   // error.type of its body: invalid_request_error, …
	StopReason                string                `json:"stop_reason"`
	// TerminalReason is why the loop ended: completed, max_turns,
	// prompt_too_long, budget_exhausted, api_error, …
	TerminalReason string `json:"terminal_reason"`
	// StartupFailureReason is why the run did not start:
	// resume_target_not_found, …
	StartupFailureReason string `json:"startup_failure_reason"`
}

// NoSession reports whether the run did not start because the session to
// resume is not there: startup_failure_reason says so, and errors in words,
// which is all a release without the field has.
func (r *Result) NoSession() bool {
	return r.StartupFailureReason == "resume_target_not_found" ||
		slices.ContainsFunc(r.Errors, func(e string) bool { return strings.HasPrefix(e, "No conversation found with session ID") })
}

// RateLimit is the last rate_limit_event of a run.
type RateLimit struct {
	Status   string `json:"status"`        // allowed, allowed_warning, rejected
	ResetsAt int64  `json:"resetsAt"`      // unix seconds; zero is unknown
	Type     string `json:"rateLimitType"` // the window: five_hour, seven_day, …
}

// APIError is the synthetic message Claude Code writes for an API call that
// failed for good: its text is the failure, not the agent's.
type APIError struct {
	Kind    string // rate_limit, authentication_failed, invalid_request, …
	Status  int    // of HTTP; zero is unknown
	Type    string // error.type of the response body
	Message string
}

// Stream reads the stream-json of claude -p line by line. Lines that are not
// JSON or not known are skipped, so a release that adds kinds of lines, or a
// run cut off mid-line, reads up to where it is understood. The zero value is
// ready to use. It is of one run and one goroutine.
type Stream struct {
	// Dir is the working directory of the run: paths under it are shown
	// relative to it in Event.Detail. Empty leaves them whole.
	Dir string
	// OnEvent gets the progress as it is read; nil is none. It is called from
	// Line.
	OnEvent func(Event)

	Session string // the session id, from the first line that has one
	Model   string // the model of the session, from system/init or the first answer of a transcript
	Version string // claude_code_version, from system/init

	// Results are the result lines in order: one for each turn of the agent.
	// A run has more than one when a background task — a subagent, a shell
	// command — wakes the agent after its turn ended; none when the process
	// ended before its first.
	Results []Result
	// APIError is the last failed API call of the turn; nil when none failed
	// for good.
	APIError *APIError
	// RateLimit is the last rate limit Claude Code reported.
	RateLimit *RateLimit

	texts      []string        // the main loop's messages, the text blocks of each joined
	textOf     string          // the id of the message texts ends with
	answers    answers         // the API answers in the order they came
	background map[string]bool // the tool calls started in the background, by id
	base       parse.Base      // shows the paths under Dir

	open    bool // the main loop went on after the last result
	told    int  // how many of the texts the last result came after
	settled int  // how many of the answers the last result came after
}

// Message is what one API answer cost: Claude Code repeats its usage on the
// line of each content block, so a message counts once, by its id. The usage
// is the one at the start of the message — the output of a long answer is
// mostly missing from it.
type Message struct {
	ID    string
	Model string
	Usage Usage
}

type line struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	SessionID string `json:"session_id"`

	// system/init
	Model   string `json:"model"`
	Version string `json:"claude_code_version"`

	// system/api_retry
	Attempt     int    `json:"attempt"`
	MaxRetries  int    `json:"max_retries"`
	ErrorStatus int    `json:"error_status"`
	Error       string `json:"error"` // also the kind of a synthetic assistant message

	// a synthetic assistant message of a transcript
	IsAPIErrorMessage bool `json:"isApiErrorMessage"`

	// assistant
	Message struct {
		ID      string `json:"id"`
		Model   string `json:"model"`
		Content []struct {
			Type  string          `json:"type"`
			Text  string          `json:"text"`
			Name  string          `json:"name"`
			ID    string          `json:"id"`
			Input json.RawMessage `json:"input"`

			// tool_result, in a user line
			ToolUseID string          `json:"tool_use_id"`
			Content   json.RawMessage `json:"content"` // a string or blocks
			IsError   bool            `json:"is_error"`
		} `json:"content"`
		Usage Usage `json:"usage"`
	} `json:"message"`
	ParentToolUseID string `json:"parent_tool_use_id"`
	// ToolUseResult is the structured result of the tool a user line answers:
	// an object, blocks or a string.
	ToolUseResult  json.RawMessage `json:"tool_use_result"`
	APIErrorStatus int             `json:"api_error_status"`
	APIErrorType   string          `json:"api_error_type"`

	// rate_limit_event
	RateLimitInfo *RateLimit `json:"rate_limit_info"`
}

// synthetic is the model of a message Claude Code wrote itself.
const synthetic = "<synthetic>"

// failedCall reports whether a message of model, with the fields of a
// failure, is the synthetic one of an API call that failed for good: Claude
// Code writes its own messages for other things too, and a failed call is
// the one that says so — by its kind, its status, its type, or the flag of
// a transcript.
func failedCall(model, kind string, status int, typ string, apiError bool) bool {
	return model == synthetic && (kind != "" || status != 0 || typ != "" || apiError)
}

// The types of the lines of a stream and of a transcript that carry messages.
const (
	lineAssistant = "assistant"
	lineUser      = "user"
)

// textBlock is the type of a content block of text, in a message or a tool
// result.
const textBlock = "text"

// Line reads one line of stdout, without the newline.
func (s *Stream) Line(b []byte) {
	var l line
	if parse.Object(b, &l) {
		s.read(&l, b)
	}
}

// Entry reads a line of a transcript as a line of the stream: the messages
// of the two are of one form, and only the fields of the session, of a
// failed call and of a tool's structured result are named apart. A
// transcript has no result lines, so Results stay empty; Model is that of the
// first answer. A subagent's lines are in transcripts of their own and are
// skipped here.
func (s *Stream) Entry(e Entry) {
	var l line
	if e.IsSidechain || !parse.Object(e.Raw, &l) {
		return
	}
	l.SessionID = e.SessionID
	l.APIErrorStatus, l.APIErrorType = e.APIErrorStatus, e.APIErrorType
	l.ToolUseResult = e.ToolUseResult
	if s.Model == "" && l.Type == lineAssistant && l.Message.Model != synthetic {
		s.Model = l.Message.Model
	}
	s.read(&l, e.Raw)
}

// read takes in a line decoded from b.
func (s *Stream) read(l *line, b []byte) {
	if s.Session == "" && l.SessionID != "" {
		s.Session = l.SessionID
		s.emit(Event{Kind: EventSession, Session: l.SessionID})
	}

	switch l.Type {
	case "system":
		s.system(l)
	case lineAssistant:
		s.assistant(l)
	case lineUser:
		s.goesOn(l)
		s.user(l)
	case "rate_limit_event":
		if l.RateLimitInfo != nil {
			s.RateLimit = l.RateLimitInfo
		}
	case "result":
		var r Result
		if parse.Object(b, &r) {
			s.Results = append(s.Results, r)
			s.open, s.settled, s.told = false, len(s.answers.list), len(s.texts)
		}
	}
}

// Last is the last result: how the run ended. Nil when there was none.
func (s *Stream) Last() *Result {
	if len(s.Results) == 0 {
		return nil
	}

	return &s.Results[len(s.Results)-1]
}

// Completed reports whether the turn of the agent came to its end: a result
// came, and the main loop said nothing after it. A background task may wake
// the agent after a result, and a process that ends then leaves a turn with
// no result of its own: Last is of the turn before. A transcript has no
// results and is never completed here.
func (s *Stream) Completed() bool {
	return len(s.Results) > 0 && !s.open
}

// goesOn opens the turn at a line of the main loop: the first one after a
// result is of a new turn, which a failed call before it did not fail.
func (s *Stream) goesOn(l *line) {
	if s.open || l.ParentToolUseID != "" {
		return
	}
	s.open = true
	if len(s.Results) > 0 {
		s.APIError = nil
	}
}

// Pending are the API answers read since the last result, or all of them
// without one: what the run spent that no result counts. A background
// subagent's are among them, also of a Completed run.
func (s *Stream) Pending() []Message {
	return slices.Clone(s.answers.list[s.settled:])
}

// Text is the agent's last text: the last result's, or of the last message
// when none came after it — the run ended before a result, or in a turn begun
// after one. A failed API call is not the agent's text.
func (s *Stream) Text() string {
	if r := s.Last(); r != nil && !r.IsError && r.Text != "" && len(s.texts) <= s.told {
		return r.Text
	}

	if len(s.texts) == 0 {
		return ""
	}

	return s.texts[len(s.texts)-1]
}

// Texts are the messages of the main loop in order, the text blocks of each
// joined by newlines: what the agent said along the way, the last one
// included.
func (s *Stream) Texts() []string {
	return slices.Clone(s.texts)
}

// Stop is why the run stopped: the terminal reason when the loop ended on
// something other than the model's turn — an API error, the turn limit —
// and the model's stop reason otherwise. A failed call has the stop reason
// of the synthetic message, which says nothing.
func (r *Result) Stop() string {
	if r.TerminalReason != "" && r.TerminalReason != "completed" {
		return r.TerminalReason
	}
	if r.StopReason != "" {
		return r.StopReason
	}

	return r.Subtype
}

// Messages are the API answers read so far, each once, in the order they
// came — the main loop's and its subagents' — what a run spent when it has
// no result. It is a lower bound: the output is as each answer started.
func (s *Stream) Messages() []Message {
	return slices.Clone(s.answers.list)
}

func (s *Stream) system(l *line) {
	switch l.Subtype {
	case "init": // of each turn, one a background task started too
		s.Model, s.Version = l.Model, l.Version
		s.goesOn(l)
	case "api_retry":
		if s.OnEvent == nil {
			return
		}
		msg := "API error"
		if l.Error != "" {
			msg += ": " + l.Error
		}
		if l.ErrorStatus != 0 {
			msg += " (status " + strconv.Itoa(l.ErrorStatus) + ")"
		}
		if l.Attempt > 0 {
			msg += ", retry " + strconv.Itoa(l.Attempt)
			if l.MaxRetries > 0 {
				msg += " of " + strconv.Itoa(l.MaxRetries)
			}
		}
		s.emit(Event{Kind: EventRetry, Message: msg})
	}
}

func (s *Stream) assistant(l *line) {
	m := &l.Message
	if m.Model == synthetic && !failedCall(m.Model, l.Error, l.APIErrorStatus, l.APIErrorType, l.IsAPIErrorMessage) {
		return
	}
	s.goesOn(l)
	if m.Model == synthetic {
		e := &APIError{Kind: l.Error, Status: l.APIErrorStatus, Type: l.APIErrorType}
		for _, c := range m.Content {
			if c.Type == textBlock {
				e.Message = strings.TrimSpace(c.Text)
			}
		}
		s.APIError = e

		return
	}

	s.answer(m.ID, m.Model, m.Usage)

	for _, c := range m.Content {
		switch c.Type {
		case textBlock:
			text := strings.TrimSpace(c.Text)
			if text == "" {
				continue
			}
			if l.ParentToolUseID == "" { // a subagent's text is not the answer
				s.addText(m.ID, text)
			}
			s.emit(Event{Kind: EventText, Text: text})
		case "tool_use":
			if c.Name == "" || s.OnEvent == nil { // the input may be a whole file: read it only for a reader
				continue
			}
			bg := inBackground(c.Input)
			if bg && c.ID != "" { // for its result, which only a reader is told of too
				if s.background == nil {
					s.background = make(map[string]bool)
				}
				s.background[c.ID] = true
			}
			s.emit(Event{Kind: EventTool, Tool: c.Name, Detail: toolDetail(c.Input, s.rel), ToolID: c.ID, Input: c.Input, Background: bg})
		}
	}
}

// answer counts an API answer and tells a reader of a new one or of new
// usage.
func (s *Stream) answer(id, model string, usage Usage) {
	a := Message{ID: id, Model: model, Usage: usage}
	if id != "" && s.answers.add(a) {
		s.emit(Event{Kind: EventAnswer, Answer: a})
	}
}

// answers count each API answer once by its id, at its last usage: Claude
// Code repeats the usage on the line of each content block, in the stream
// and in the transcript.
type answers struct {
	list []Message
	byID map[string]int // the index of an answer in list
}

// add reports whether m is a new answer or brings new usage.
func (a *answers) add(m Message) bool {
	if i, ok := a.byID[m.ID]; ok {
		if a.list[i].Usage == m.Usage {
			return false
		}
		a.list[i].Usage = m.Usage

		return true
	}
	if a.byID == nil {
		a.byID = make(map[string]int)
	}
	a.byID[m.ID] = len(a.list)
	a.list = append(a.list, m)

	return true
}

// addText adds a text block of the main loop: to the message it belongs to,
// or as a message of its own.
func (s *Stream) addText(message, text string) {
	if message != "" && message == s.textOf && len(s.texts) > 0 {
		s.texts[len(s.texts)-1] += "\n" + text

		return
	}
	s.textOf = message
	s.texts = append(s.texts, text)
}

// user reads the results of tool calls a user line carries.
func (s *Stream) user(l *line) {
	if s.OnEvent == nil { // a result may be a whole file: read it only for a reader
		return
	}
	var results int
	for _, c := range l.Message.Content {
		if c.Type == "tool_result" {
			results++
		}
	}
	for _, c := range l.Message.Content {
		if c.Type != "tool_result" {
			continue
		}
		// The structured result is of the line, so it speaks for a lone call.
		bg := s.background[c.ToolUseID] || results == 1 && launchedAsync(l.ToolUseResult)
		s.emit(Event{Kind: EventToolResult, ToolID: c.ToolUseID, Output: resultText(c.Content), Failed: c.IsError, Background: bg})
	}
}

// inBackground reports a tool input that asks to run in the background.
func inBackground(input json.RawMessage) bool {
	var in struct {
		RunInBackground bool `json:"run_in_background"`
	}

	return len(input) > 0 && parse.Decode(input, &in) && in.RunInBackground
}

// launchedAsync reports a structured result of a call that went on in the
// background: a subagent Claude Code started async.
func launchedAsync(result json.RawMessage) bool {
	var r struct {
		IsAsync bool `json:"isAsync"`
	}

	return len(result) > 0 && result[0] == '{' && parse.Decode(result, &r) && r.IsAsync
}

// resultText is the text of a tool result: a string as is, the text blocks
// of a list joined by newlines; images and references say nothing as text.
func resultText(content json.RawMessage) string {
	var text string
	if json.Unmarshal(content, &text) == nil { // strictly: a list is no string
		return text
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if !parse.Decode(content, &blocks) {
		return ""
	}
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		if b.Type == textBlock && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}

	return strings.Join(parts, "\n")
}

// rel is path relative to Dir, when it lies under it.
func (s *Stream) rel(path string) string { return s.base.Rel(s.Dir, path) }

func (s *Stream) emit(e Event) {
	if s.OnEvent != nil {
		s.OnEvent(e)
	}
}

// ToolDetail is a short summary of a tool's input for a log: the path, the
// pattern, the URL, the first line of the command or the kind of subagent
// with its task's description — fields that say what the tool works on.
// Nothing else is taken: the rest of an input may hold file contents or
// secrets. Paths are as the model gave them: absolute, mostly.
func ToolDetail(input json.RawMessage) string {
	return toolDetail(input, func(path string) string { return path })
}

// toolDetail is ToolDetail with the paths shown by rel.
func toolDetail(input json.RawMessage, rel func(path string) string) string {
	// Into a map: a field of a struct takes a key in any case, and
	// {"command": …, "Command": …} would show what the tool does not run.
	var in map[string]json.RawMessage
	if json.Unmarshal(input, &in) != nil {
		return ""
	}
	field := func(key string) string {
		var v string
		_ = json.Unmarshal(in[key], &v) // none, or of another type: empty

		return strings.TrimSpace(v)
	}
	command, _, _ := strings.Cut(field("command"), "\n")
	subagent := field("subagent_type")
	if desc := field("description"); subagent != "" && desc != "" {
		subagent += ": " + desc
	}

	// The pattern before the path: a search in "." says what it looks for.
	return parse.Detail(rel(field("file_path")), field("pattern"), rel(field("path")), field("url"), command, subagent)
}

var (
	// longContext is the suffix Claude Code puts on a model with a 1M context.
	longContext = regexp.MustCompile(`\[[^\]]*\]$`)
	// vertexVersion is the version of a model on Vertex, a snapshot or its
	// default: claude-sonnet-4-5@20250929, claude-opus-4-6@default.
	vertexVersion = regexp.MustCompile(`@(?:\d{8}|default)$`)
	// bedrock is a model on Bedrock, its region or group of them first:
	// us.anthropic.claude-sonnet-4-5-20250929-v1:0, us-gov.anthropic.….
	bedrock = regexp.MustCompile(`^(?:[a-z]+(?:-[a-z]+)*\.)?anthropic\.(.+?)(?:-v\d+(?::\d+)?)?$`)
)

// ModelID is a model id as the Anthropic API names it, for a price: without
// the context suffix Claude Code adds ("[1m]"), the version of Vertex and the
// region and version of Bedrock. The date of a snapshot stays.
func ModelID(model string) string {
	id := strings.TrimSpace(longContext.ReplaceAllString(strings.TrimSpace(model), ""))
	id = vertexVersion.ReplaceAllString(id, "")
	if m := bedrock.FindStringSubmatch(id); m != nil {
		id = m[1]
	}

	return id
}

// apiErrorRe is the status Claude Code writes in the text of a failed call:
// "API Error: 400 {…}".
var apiErrorRe = regexp.MustCompile(`(?i)\bAPI Error:\s*([45]\d\d)\b`)

// APIErrorStatus is the HTTP status in the text of a failed API call, or zero.
// The last one wins: the text ends with the call that failed for good.
func APIErrorStatus(text string) int {
	m := apiErrorRe.FindAllStringSubmatch(text, -1)
	if m == nil {
		return 0
	}
	status, _ := strconv.Atoi(m[len(m)-1][1])

	return status
}
