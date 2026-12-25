package opencode

import (
	"cmp"
	"encoding/json"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// The types of the HTTP API v2 of the service, written by hand: what a
// consumer of a live session uses, as 2.5.1 sends it. TestSchema checks them
// against the OpenAPI document of the release; unknown fields are skipped.

// ServerInfo is what GET /api/info says of the service. The name of the
// machine it also says is not kept.
type ServerInfo struct {
	Version string `json:"version"`
	PID     int    `json:"pid"`
}

// ModelRef names a model: of a session, a step, a message.
type ModelRef struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Variant    string `json:"variant,omitempty"` // the effort: "default", "high", …
}

// String is the model as opencode run takes it: provider/model.
func (m ModelRef) String() string { return m.ProviderID + "/" + m.ID }

// Location is the project directory a session lives in.
type Location struct {
	Directory string `json:"directory"`
}

// The outcome of a turn: of a session and of the idle message that ends a
// turn in the history.
const (
	OutcomeSucceeded   = "succeeded"
	OutcomeFailed      = "failed"
	OutcomeInterrupted = "interrupted"
)

// Session is a session of the service.
type Session struct {
	ID          string         `json:"id"`
	ParentID    string         `json:"parentID,omitempty"` // a subagent's session
	Title       string         `json:"title"`
	Agent       string         `json:"agent,omitempty"`
	Model       *ModelRef      `json:"model,omitempty"`   // none: no model chosen yet
	Cost        float64        `json:"cost"`              // as opencode prices the session, accrued
	Tokens      Tokens         `json:"tokens"`            // accrued
	Outcome     string         `json:"outcome,omitempty"` // of its last turn: OutcomeSucceeded, …; empty before one
	Location    Location       `json:"location"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	Permissions []Rule         `json:"permissions,omitempty"`
}

// SessionCreate is a new session. A session with the same ID is returned as
// it is, so a retry is safe; the service checks only the prefix "ses" of an
// ID a client gives. Location is taken from here alone: the directory header
// does not place a new session.
type SessionCreate struct {
	ID          string         `json:"id,omitempty"`
	ParentID    string         `json:"parentID,omitempty"` // a child: at the parent's location, whatever Location says; it reports to the parent
	Title       string         `json:"title,omitempty"`
	Agent       string         `json:"agent,omitempty"`       // empty: the default of the config
	Model       *ModelRef      `json:"model,omitempty"`       // nil: the default of the config
	Location    *Location      `json:"location,omitempty"`    // none: the service's directory, the home of its user
	Metadata    map[string]any `json:"metadata,omitempty"`    // opaque to opencode; a child without its own has the parent's
	Permissions []Rule         `json:"permissions,omitempty"` // after the rules of the agent; a child without its own has the parent's
}

// SessionUpdate changes a session: what is nil stays. Metadata and
// Permissions replace the old ones whole; an empty map clears the metadata,
// an empty list the rules.
type SessionUpdate struct {
	Title       *string        `json:"title,omitempty"`
	Metadata    map[string]any `json:"metadata,omitzero"`
	Permissions []Rule         `json:"permissions,omitzero"`
	Archived    *bool          `json:"archived,omitempty"`
}

// Delivery is when the input reaches the model.
type Delivery string

const (
	// DeliverySteer delivers before the next request to the model, in the
	// middle of a turn too: it waits for the end of the step under way, and
	// after the last step the turn goes on with one more. It is the default.
	DeliverySteer Delivery = "steer"
	// DeliveryQueue waits for the last step of the turn: the turn goes on
	// with it, one execution for both, and NotifyExecutionSucceeded comes once,
	// after the last of the queue.
	DeliveryQueue Delivery = "queue"
)

// Prompt is the input of a person: it starts a turn, or joins the turn under
// way.
type Prompt struct {
	// ID begins with "msg_", or the service refuses it; empty is one of the
	// service's. The same ID again returns the first item, so a retry is safe;
	// in another session, or for a Synthetic, it is refused with 409. The
	// Message of the input has it.
	ID       string         `json:"id,omitempty"`
	Text     string         `json:"text"`
	Metadata map[string]any `json:"metadata,omitempty"` // kept on the message; the model does not see it
	Delivery Delivery       `json:"delivery,omitempty"`
	// Resume false puts the input in the inbox without starting the agent.
	Resume *bool `json:"resume,omitempty"`
}

// Synthetic is input that is not a person's: the model sees it as the
// user's words, the TUI shows Description in its place ("◈ …"), or nothing
// without one.
type Synthetic struct {
	ID          string         `json:"id,omitempty"` // as Prompt.ID
	Text        string         `json:"text"`
	Description string         `json:"description,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	Delivery    Delivery       `json:"delivery,omitempty"`
	Resume      *bool          `json:"resume,omitempty"` // false: in the inbox, without starting the agent
}

// The kinds of input in the inbox of a session.
const (
	InputUser       = "user"
	InputSynthetic  = "synthetic"
	InputCompaction = "compaction"
)

// InboxEntry is an input waiting for the model: in the inbox of a session
// and in the event that put it there.
type InboxEntry struct {
	Type     string       `json:"type"` // InputUser, InputSynthetic, …
	Payload  InboxPayload `json:"payload"`
	Delivery Delivery     `json:"delivery"`
}

// InboxPayload is the text of an input, and what came with it.
type InboxPayload struct {
	Text        string         `json:"text"`
	Description string         `json:"description,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
}

// InboxItem is the input Prompt and Synthetic put in the inbox.
type InboxItem struct {
	ID        string `json:"id"` // the Message it becomes has the same
	SessionID string `json:"sessionID"`
	InboxEntry
}

// The kinds of messages of the history.
const (
	MessageUser       = "user"
	MessageSynthetic  = "synthetic"
	MessageAssistant  = "assistant"
	MessageIdle       = "idle" // ends a turn, with its outcome
	MessageCompaction = "compaction"
)

// Message is a message of the history of a session: of a person, of the
// model, the end of a turn.
type Message struct {
	ID          string        `json:"id"`
	Type        string        `json:"type"`           // MessageUser, MessageAssistant, …
	Text        string        `json:"text,omitempty"` // of a person or a synthetic input
	Description string        `json:"description,omitempty"`
	Agent       string        `json:"agent,omitempty"`
	Model       *ModelRef     `json:"model,omitempty"`
	Content     []MessagePart `json:"content,omitempty"` // of the model
	Finish      string        `json:"finish,omitempty"`  // why the model stopped: "stop", "tool-calls", …
	Cost        float64       `json:"cost,omitempty"`
	Tokens      *Tokens       `json:"tokens,omitempty"`
	Outcome     string        `json:"outcome,omitempty"` // of an idle message
	Error       *Error        `json:"error,omitempty"`   // what its step failed with
}

// The kinds of the parts of a message of the model.
const (
	PartText      = "text"
	PartReasoning = "reasoning"
	PartTool      = "tool"
)

// MessagePart is a part of a message of the model: text, reasoning, a tool.
type MessagePart struct {
	Type string `json:"type"` // PartText, PartReasoning, PartTool
	Text string `json:"text,omitempty"`
	ID   string `json:"id,omitempty"`   // of a tool call
	Name string `json:"name,omitempty"` // of a tool
}

// LastText is the last text the model said in the message.
func (m Message) LastText() string {
	for i := len(m.Content) - 1; i >= 0; i-- {
		if p := m.Content[i]; p.Type == PartText && strings.TrimSpace(p.Text) != "" {
			return p.Text
		}
	}

	return ""
}

// messagesPage is a page of the history: newest first by default.
type messagesPage struct {
	Data   []Message `json:"data"`
	Cursor struct {
		Next *string `json:"next"`
	} `json:"cursor"`
}

// Reply is the answer to a request for permission.
type Reply string

const (
	ReplyOnce Reply = "once"
	// ReplyAlways allows the like of it in the project for good: opencode
	// saves a rule.
	ReplyAlways Reply = "always"
	ReplyReject Reply = "reject"
)

// PermissionRequest is a tool call waiting for a decision: the TUI shows a
// dialog, the first answer decides — of the TUI or of the API.
type PermissionRequest struct {
	ID        string `json:"id"`
	SessionID string `json:"sessionID"`
	Action    string `json:"action"` // the permission the call needs: ActionShell, …
	// Resources are what the call touches: of the shell, each command of a
	// compound one, "echo a && rm b" two, in one request.
	Resources []string `json:"resources"`
	Save      []string `json:"save,omitempty"` // the patterns ReplyAlways would allow, one a resource
	// Message is what the plugin that asked said.
	Message string           `json:"message,omitempty"`
	Source  PermissionSource `json:"source"`
}

// PermissionSource is the tool call that asks.
type PermissionSource struct {
	Type      string `json:"type"` // "tool"
	MessageID string `json:"messageID"`
	ID        string `json:"id"` // of the tool call
}

// PermissionReply answers a request. A reject with a message fails the
// call, and the model reads the message and goes on; a reject without one
// declines the call and interrupts the turn, ReasonUser.
type PermissionReply struct {
	Decision Reply  `json:"decision"`
	Message  string `json:"message,omitempty"` // for the model, with a reject
}

// Model is a model the service offers in a directory. Its answer carries the
// settings of the provider, its key among them; the type keeps none.
type Model struct {
	ID         string `json:"id"`
	ProviderID string `json:"providerID"`
	Name       string `json:"name"`
	Limit      struct {
		Context int `json:"context"`
		Output  int `json:"output"`
	} `json:"limit"`
}

// The states of an MCP server.
const (
	MCPConnected = "connected" // its tools are the model's
	MCPPending   = "pending"
	MCPDisabled  = "disabled"
	MCPFailed    = "failed"     // MCPStatus.Error says why
	MCPNeedsAuth = "needs_auth" // MCPStatus.Error says why
)

// MCPServerState is an MCP server of a directory and its state.
type MCPServerState struct {
	Name   string    `json:"name"`
	Status MCPStatus `json:"status"`
}

// MCPStatus is the state of an MCP server.
type MCPStatus struct {
	Status string `json:"status"`          // MCPConnected, MCPPending, …
	Error  string `json:"error,omitempty"` // why: MCPFailed, MCPNeedsAuth
}

// Skill is a skill the service offers in a directory; its content the type
// does not keep.
type Skill struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	// Path is its SKILL.md, the real path of a skill of a project;
	// skill://<id>/SKILL.md for one of opencode's own.
	Path string `json:"path"`
}

// Builtin tells a skill of opencode's own from one of a directory: its Path
// is skill://<id>/SKILL.md, not a file.
func (s Skill) Builtin() bool {
	return strings.HasPrefix(s.Path, "skill://")
}

// instructionEntry is the value of an entry of the instructions of a
// session.
type instructionEntry struct {
	Value string `json:"value"`
}

// switchModel is the model a session goes on with.
type switchModel struct {
	Model ModelRef `json:"model"`
}

// environment is the environment of the commands of a session.
type environment struct {
	Variables map[string]string `json:"variables"`
}

// interrupted is the answer to an interrupt: false — no turn was under way.
type interrupted struct {
	Interrupted bool `json:"interrupted"`
}

// Notification is an event of the stream of the service. The stream is not
// replayed: what a dropped connection missed is gone, and a reader catches
// up by the history.
type Notification struct {
	ID       string          `json:"id"`
	Type     string          `json:"type"`
	Created  int64           `json:"created"` // Unix milliseconds
	Location *Location       `json:"location,omitempty"`
	Data     json.RawMessage `json:"data"`
}

// Decode reads the data of the event into v.
func (n Notification) Decode(v any) error {
	return parse.Read(n.Data, v)
}

// SessionID is the session the event is of, if it is of one.
func (n Notification) SessionID() string {
	var r struct {
		SessionID string     `json:"sessionID"`
		Form      SessionRef `json:"form"` // form.created has it in its form
	}
	parse.Decode(n.Data, &r) // an event of no session has none

	return cmp.Or(r.SessionID, r.Form.SessionID)
}

// The events of the stream a consumer of a live session reads, each with the
// type its data is for Notification.Decode.
const (
	NotifyServerConnected = "server.connected" // first on a new stream; no data to read

	NotifySessionCreated = "session.created"        // SessionCreated
	NotifySessionDeleted = "session.deleted"        // SessionRef
	NotifyModelSelected  = "session.model.selected" // ModelSelected

	NotifyExecutionStarted     = "session.execution.started"     // SessionRef: a turn began
	NotifyExecutionSucceeded   = "session.execution.succeeded"   // SessionRef
	NotifyExecutionFailed      = "session.execution.failed"      // ExecutionFailed
	NotifyExecutionInterrupted = "session.execution.interrupted" // ExecutionInterrupted
	NotifyIdle                 = "session.idle"                  // SessionRef

	NotifyStepStarted  = "session.step.started"    // StepStarted
	NotifyStepEnded    = "session.step.ended"      // StepEnded
	NotifyStepFailed   = "session.step.failed"     // SessionRef: a refusal or an interrupt; the turn ends next
	NotifyUsageUpdated = "session.usage.updated"   // UsageUpdated: the session's, accrued
	NotifyTextEnded    = "session.text.ended"      // TextEnded
	NotifyRetry        = "session.retry.scheduled" // RetryScheduled

	NotifyToolStarted = "session.tool.input.started" // ToolStarted: the name
	NotifyToolCalled  = "session.tool.called"        // ToolCalled: the input
	NotifyToolSuccess = "session.tool.success"       // ToolEnded
	NotifyToolFailed  = "session.tool.failed"        // ToolEnded with Error

	NotifyInboxEnqueued  = "session.inbox.enqueued"  // InboxEnqueued
	NotifyInboxDelivered = "session.inbox.delivered" // InboxDelivered

	NotifyPermissionAsked   = "permission.asked"   // PermissionRequest
	NotifyPermissionReplied = "permission.replied" // PermissionReplied

	// A question of the model to the person (ActionQuestion): the turn
	// waits for the form; a cancelled one interrupts it. form.replied, the
	// person's answer, is of the schema: no live run has recorded it. The
	// questions of the form have no type here: Notification.SessionID gives
	// the session of each, and Notification.Data is the event as it came.
	NotifyFormCreated   = "form.created"
	NotifyFormReplied   = "form.replied"
	NotifyFormCancelled = "form.cancelled"
)

// SessionRef is the session of an event: every event of a session has it.
type SessionRef struct {
	SessionID string `json:"sessionID"`
}

// SessionCreated is a new session; a subagent's has ParentID.
type SessionCreated struct {
	SessionID string         `json:"sessionID"`
	ParentID  string         `json:"parentID,omitempty"`
	Title     string         `json:"title"`
	Agent     string         `json:"agent,omitempty"`
	Model     *ModelRef      `json:"model,omitempty"`
	Location  Location       `json:"location"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// ModelSelected is the model of a session changed: by a person in the TUI,
// or by Client.SwitchModel. The steps after it name the new model.
type ModelSelected struct {
	SessionID string    `json:"sessionID"`
	Model     ModelRef  `json:"model"`
	Previous  *ModelRef `json:"previous,omitempty"`
}

// ExecutionFailed ends a turn with an error: a refusal of the provider, a
// model that is not there.
type ExecutionFailed struct {
	SessionID string `json:"sessionID"`
	Error     Error  `json:"error"`
}

// Why a turn was interrupted.
const (
	ReasonUser       = "user"
	ReasonShutdown   = "shutdown" // the service stops; after a restart it goes on with the turn
	ReasonSuperseded = "superseded"
	ReasonInactivity = "inactivity" // the service unloaded the directory after long silence
)

// ExecutionInterrupted ends a turn that was stopped.
type ExecutionInterrupted struct {
	SessionID string `json:"sessionID"`
	Reason    string `json:"reason"` // ReasonUser, ReasonShutdown, …
}

// StepStarted is a request to the model: it always names the model, which
// the session may not.
type StepStarted struct {
	SessionID          string   `json:"sessionID"`
	AssistantMessageID string   `json:"assistantMessageID"`
	Agent              string   `json:"agent"`
	Model              ModelRef `json:"model"`
}

// StepEnded is the answer of the model to one request: the tokens of the
// request, which make up the fill of the context.
type StepEnded struct {
	SessionID          string  `json:"sessionID"`
	AssistantMessageID string  `json:"assistantMessageID"`
	Finish             string  `json:"finish"` // "tool-calls" leaves the turn open
	Cost               float64 `json:"cost"`   // as opencode prices the step
	Tokens             Tokens  `json:"tokens"`
}

// UsageUpdated is the cost and tokens of a session so far, as opencode
// prices it: zero for a model without a price.
type UsageUpdated struct {
	SessionID string  `json:"sessionID"`
	Cost      float64 `json:"cost"`
	Tokens    Tokens  `json:"tokens"`
}

// TextEnded is a text of the model, whole.
type TextEnded struct {
	SessionID          string `json:"sessionID"`
	AssistantMessageID string `json:"assistantMessageID"`
	Text               string `json:"text"`
}

// RetryScheduled is a request to the provider that failed and is retried by
// opencode itself: not the end of a turn. The step starts again, with the
// same AssistantMessageID; the provider's 429 and 5xx are retried, a 401
// fails the step and the turn at once.
type RetryScheduled struct {
	SessionID          string `json:"sessionID"`
	AssistantMessageID string `json:"assistantMessageID"`
	Attempt            int    `json:"attempt"` // of the request to come: the first retry is 2
	At                 int64  `json:"at"`      // when it goes, Unix milliseconds
	Error              Error  `json:"error"`
}

// ToolStarted is a tool call the model begins: its name. The ID ties it to
// ToolCalled and ToolEnded.
type ToolStarted struct {
	SessionID string `json:"sessionID"`
	ID        string `json:"id"`
	Name      string `json:"name"`
}

// ToolCalled is the input of a tool call.
type ToolCalled struct {
	SessionID string          `json:"sessionID"`
	ID        string          `json:"id"`
	Input     json.RawMessage `json:"input"`
}

// ToolEnded is the end of a tool call: its output, and the error of a
// failed one — a refused permission among them ("permission.rejected").
type ToolEnded struct {
	SessionID string         `json:"sessionID"`
	ID        string         `json:"id"`
	Content   []ToolContent  `json:"content,omitempty"`
	Metadata  map[string]any `json:"metadata,omitempty"` // of a command: status, exit
	Error     *Error         `json:"error,omitempty"`
}

// ToolContent is a part of the output of a tool.
type ToolContent struct {
	Type string `json:"type"` // "text", "file"
	Text string `json:"text,omitempty"`
}

// InboxEnqueued is an input put in the inbox: of a person, synthetic, of a
// compaction.
type InboxEnqueued struct {
	SessionID string     `json:"sessionID"`
	InboxID   string     `json:"inboxID"`
	Item      InboxEntry `json:"item"`
}

// InboxDelivered is an input that went to the model: the start of a turn,
// or a step of one under way.
type InboxDelivered struct {
	SessionID string `json:"sessionID"`
	InboxID   string `json:"inboxID"`
}

// PermissionReplied is an answer to a request, of the TUI or of the API —
// the event does not say whose.
type PermissionReplied struct {
	SessionID string `json:"sessionID"`
	RequestID string `json:"requestID"`
	Reply     Reply  `json:"reply"`
}
