package codex

import (
	"encoding/json"
	"regexp"
	"strings"
	"time"

	"github.com/vmkteam/agentkit/internal/parse"
)

// The app-server protocol of Codex: JSON-RPC 2.0 over a WebSocket on the unix
// socket of the daemon (Dial). The types are written by hand, only what is
// used, and decode tolerantly; TestSchema checks them against the schema of
// TestedVersion. Only stable methods: a client that does not ask for the
// experimental API keeps working across releases.

// The methods of the client.
const (
	MethodInitialize        = "initialize"
	MethodInitialized       = "initialized" // the client's notification after the answer to initialize
	MethodThreadStart       = "thread/start"
	MethodThreadResume      = "thread/resume"
	MethodThreadUnsubscribe = "thread/unsubscribe"
	MethodThreadLoadedList  = "thread/loaded/list"
	MethodThreadNameSet     = "thread/name/set"
	MethodThreadInjectItems = "thread/inject_items"
	MethodThreadTurnsList   = "thread/turns/list"
	MethodTurnStart         = "turn/start"
	MethodTurnSteer         = "turn/steer"
	MethodTurnInterrupt     = "turn/interrupt"
	MethodHooksList         = "hooks/list"
	MethodConfigBatchWrite  = "config/batchWrite"
)

// The notifications of the daemon that the types here read. thread/started
// and thread/status/changed go to every client of the daemon, the rest to the
// subscribers of the thread.
const (
	NotifyThreadStarted         = "thread/started"
	NotifyThreadStatusChanged   = "thread/status/changed"
	NotifyThreadNameUpdated     = "thread/name/updated"
	NotifyThreadClosed          = "thread/closed"
	NotifyThreadArchived        = "thread/archived"
	NotifyThreadDeleted         = "thread/deleted"
	NotifyTurnStarted           = "turn/started"
	NotifyTurnCompleted         = "turn/completed"
	NotifyItemStarted           = "item/started"
	NotifyItemCompleted         = "item/completed"
	NotifyTokenUsageUpdated     = "thread/tokenUsage/updated"
	NotifyRateLimitsUpdated     = "account/rateLimits/updated"
	NotifyError                 = "error"
	NotifyServerRequestResolved = "serverRequest/resolved"
)

// The requests of the daemon to its clients. An approval goes to every
// subscriber of the thread; the first answer decides, and the others get
// serverRequest/resolved.
const (
	RequestCommandApproval    = "item/commandExecution/requestApproval"
	RequestFileChangeApproval = "item/fileChange/requestApproval"
	// RequestPermissionsApproval is the tool request_permissions: in Codex
	// 0.179 it is under development, and the daemon asks only with the
	// feature request_permissions_tool on.
	RequestPermissionsApproval = "item/permissions/requestApproval"
	RequestElicitation         = "mcpServer/elicitation/request"
	// RequestToolUserInput is a question of the model to a person — the tool
	// request_user_input, which Codex 0.179 gives the model in the plan mode
	// of the TUI. A turn waits for its answer; without a person,
	// Config.NoUserInput takes the tool away.
	RequestToolUserInput = "item/tool/requestUserInput"
)

// DeltaNotifications are the streaming notifications: a client that reads
// whole items opts out of them at initialize (ClientOptions.OptOut) rather
// than read thousands of deltas a turn.
func DeltaNotifications() []string {
	return []string{
		"item/agentMessage/delta", "item/reasoning/textDelta", "item/reasoning/summaryTextDelta",
		"item/reasoning/summaryPartAdded", "item/commandExecution/outputDelta", "item/fileChange/outputDelta",
		"item/fileChange/patchUpdated", "item/mcpToolCall/progress", "item/plan/delta", "command/exec/outputDelta",
		"process/outputDelta", "hook/started", "hook/completed", "mcpServer/startupStatus/updated",
		"turn/diff/updated", "turn/plan/updated",
	}
}

// The states of a thread (ThreadStatus.Type) and the flags of an active one.
const (
	ThreadNotLoaded        = "notLoaded"
	ThreadIdle             = "idle"
	ThreadSystemError      = "systemError"
	ThreadActive           = "active"
	FlagWaitingOnApproval  = "waitingOnApproval"
	FlagWaitingOnUserInput = "waitingOnUserInput"
)

// The states of a turn and of an item.
const (
	TurnCompleted   = "completed"
	TurnInterrupted = "interrupted"
	TurnFailed      = "failed"
	TurnInProgress  = "inProgress"
	ItemCompleted   = "completed"
	ItemFailed      = "failed"
	ItemDeclined    = "declined"
)

// The kinds of items (Item.Type) the types here read.
const (
	ItemUserMessage      = "userMessage"
	ItemAgentMessage     = "agentMessage"
	ItemReasoning        = "reasoning"
	ItemCommandExecution = "commandExecution"
	ItemFileChange       = "fileChange"
	ItemMCPToolCall      = "mcpToolCall"
	ItemWebSearch        = "webSearch"
	ItemSubAgentActivity = "subAgentActivity"
)

// The kinds of a subAgentActivity item (Item.Kind).
const (
	SubAgentStarted     = "started"
	SubAgentInteracted  = "interacted"
	SubAgentInterrupted = "interrupted"
	SubAgentCompleted   = "completed"
)

// PhaseCommentary is the phase of a message the model says on the way, not
// its answer (final_answer).
const PhaseCommentary = "commentary"

// Decision is the answer to an approval of a command or a file change.
type Decision string

const (
	DecisionAccept           Decision = "accept"
	DecisionAcceptForSession Decision = "acceptForSession" // and the like, without asking, until the session ends
	DecisionDecline          Decision = "decline"          // refuses; the turn goes on
	DecisionCancel           Decision = "cancel"           // refuses and interrupts the turn
)

// The elicitation of an MCP server: a form, or an approval of a call of its
// tool, which is a form with _meta.codex_approval_kind.
const (
	ElicitationModeForm       = "form"
	ElicitationPersistSession = "session" // _meta.persist of the answer: approve until the session ends
	ApprovalKindMCPToolCall   = "mcp_tool_call"
)

// ElicitationAction is the answer to an elicitation.
type ElicitationAction string

const (
	ElicitationAccept  ElicitationAction = "accept"
	ElicitationDecline ElicitationAction = "decline"
	ElicitationCancel  ElicitationAction = "cancel"
)

// ApprovalPolicy is when Codex asks a person: of a thread and of the TUI.
type ApprovalPolicy string

const (
	ApprovalNever     ApprovalPolicy = "never"
	ApprovalOnRequest ApprovalPolicy = "on-request" // when the model asks for more than the sandbox gives
)

// ApprovalsReviewer is who answers the approvals of a thread.
type ApprovalsReviewer string

const (
	ReviewerUser ApprovalsReviewer = "user"        // the clients of the thread: RequestCommandApproval and the others
	ReviewerAuto ApprovalsReviewer = "auto_review" // a subagent of Codex: no client is asked
)

// Sandbox is what the commands of a thread may do.
type Sandbox string

const (
	SandboxReadOnly       Sandbox = "read-only"
	SandboxWorkspaceWrite Sandbox = "workspace-write"
	SandboxFullAccess     Sandbox = "danger-full-access"
)

// ClientInfo is who connects: the daemon writes it into the originator of
// the threads the client starts and into its user agent.
type ClientInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// capabilities are what the client asks for at initialize.
type capabilities struct {
	ExperimentalAPI           bool     `json:"experimentalApi"`
	OptOutNotificationMethods []string `json:"optOutNotificationMethods,omitempty"`
}

// initializeParams are the parameters of initialize.
type initializeParams struct {
	ClientInfo   ClientInfo   `json:"clientInfo"`
	Capabilities capabilities `json:"capabilities"`
}

// InitializeResult is the answer to initialize.
type InitializeResult struct {
	UserAgent  string `json:"userAgent"`
	CodexHome  string `json:"codexHome"`
	PlatformOS string `json:"platformOs"`
}

// Thread is a thread of the daemon: a Codex session. SessionID is the root
// of the tree of agents: a subagent has an ID of its own and ParentThreadID.
// Path is the rollout of the thread.
type Thread struct {
	ID             string       `json:"id"`
	SessionID      string       `json:"sessionId"`
	ParentThreadID string       `json:"parentThreadId"`
	Cwd            string       `json:"cwd"`
	Model          string       `json:"model"`
	ModelProvider  string       `json:"modelProvider"`
	Name           string       `json:"name"`
	Path           string       `json:"path"`
	CLIVersion     string       `json:"cliVersion"`
	Status         ThreadStatus `json:"status"`
}

// ThreadStatus is notLoaded, idle, systemError or active, with the flags of
// waiting for a person.
type ThreadStatus struct {
	Type        string   `json:"type"`        // ThreadNotLoaded, ThreadIdle, …
	ActiveFlags []string `json:"activeFlags"` // FlagWaitingOnApproval, FlagWaitingOnUserInput
}

// IsActive tells that a turn is going.
func (s ThreadStatus) IsActive() bool { return s.Type == ThreadActive }

// WaitsHuman tells that the thread waits for a person: an approval or an
// input.
func (s ThreadStatus) WaitsHuman() bool {
	for _, f := range s.ActiveFlags {
		if f == FlagWaitingOnApproval || f == FlagWaitingOnUserInput {
			return true
		}
	}

	return false
}

// Turn is a turn of a thread. In turn/completed Items is the summary of the
// turn: its last answer.
type Turn struct {
	ID     string     `json:"id"`
	Items  []Item     `json:"items"`
	Status string     `json:"status"` // TurnCompleted, TurnFailed, …
	Error  *TurnError `json:"error"`  // of a failed turn
}

// Text is the answer of the turn: the text of its last message of the
// model; none — "".
func (t Turn) Text() string {
	for i := len(t.Items) - 1; i >= 0; i-- {
		if t.Items[i].Type == ItemAgentMessage {
			return t.Items[i].Text
		}
	}

	return ""
}

// Item is an item of a turn (ThreadItem): the fields of the kinds read here
// in one struct; Type tells which are set.
type Item struct {
	Type string `json:"type"` // ItemUserMessage, ItemAgentMessage, …
	ID   string `json:"id"`

	ClientID string     `json:"clientId"` // userMessage: clientUserMessageId of whoever sent it
	Content  UserInputs `json:"content"`  // userMessage

	Text  string `json:"text"`  // agentMessage
	Phase string `json:"phase"` // agentMessage: commentary or final_answer

	Command          string          `json:"command"`          // commandExecution: /bin/zsh -lc '…'
	Cwd              string          `json:"cwd"`              // commandExecution
	CommandActions   []CommandAction `json:"commandActions"`   // commandExecution: the command parsed
	AggregatedOutput string          `json:"aggregatedOutput"` // commandExecution, once it ended
	ExitCode         *int            `json:"exitCode"`         // commandExecution, once it ended
	Status           string          `json:"status"`           // commandExecution, fileChange, mcpToolCall

	Changes []FileUpdateChange `json:"changes"` // fileChange

	Server string `json:"server"` // mcpToolCall
	Tool   string `json:"tool"`   // mcpToolCall

	Kind          string `json:"kind"`          // subAgentActivity: started, interacted, …
	AgentThreadID string `json:"agentThreadId"` // subAgentActivity: the thread of the subagent
	Model         string `json:"model"`         // subAgentActivity: the model of the subagent
}

// The canonical names of the tools of Codex, as its hooks name them (Bash)
// and as a rule of a person would.
const (
	ToolBash       = "Bash"
	ToolApplyPatch = "apply_patch"
	ToolWebSearch  = "web_search"
)

// ToolName is the canonical name of the tool of an item: Bash, apply_patch,
// web_search, mcp__<server>__<tool>; an item that is no tool call — "".
func (i Item) ToolName() string {
	switch i.Type {
	case ItemCommandExecution:
		return ToolBash
	case ItemFileChange:
		return ToolApplyPatch
	case ItemWebSearch:
		return ToolWebSearch
	case ItemMCPToolCall:
		return MCPToolName(i.Server, i.Tool)
	}

	return ""
}

// MCPToolName is a tool of an MCP server as the model sees it:
// mcp__<server>__<tool>; without the tool, mcp__<server>.
func MCPToolName(server, tool string) string {
	if tool == "" {
		return "mcp__" + server
	}

	return "mcp__" + server + "__" + tool
}

// UserText is the text of a message of the user: its text parts, a line
// each.
func (i Item) UserText() string {
	var parts []string
	for _, c := range i.Content {
		if c.Type == inputText && c.Text != "" {
			parts = append(parts, c.Text)
		}
	}

	return strings.Join(parts, "\n")
}

// CommandText is the command for a person to read, without its shell
// (commandExecution); Command is all of it.
func (i Item) CommandText() string { return commandText(i.Command, i.CommandActions) }

// commandText is the one action of the parsed command, or the whole command
// with the wrapper of the shell (/bin/zsh -lc '…').
func commandText(command string, actions []CommandAction) string {
	if len(actions) == 1 && actions[0].Command != "" {
		return actions[0].Command
	}

	return command
}

// Paths are the paths of a file change.
func (i Item) Paths() []string {
	paths := make([]string, 0, len(i.Changes))
	for _, c := range i.Changes {
		paths = append(paths, c.Path)
	}

	return paths
}

// UserInput is a part of the input of a user: the client sends text.
// TextElements are sent as given, [] included; nil is left out, which the
// daemon reads as [] — null it refuses.
type UserInput struct {
	Type         string `json:"type"`
	Text         string `json:"text,omitempty"`
	TextElements []any  `json:"text_elements,omitzero"`
}

// UserInputs is the content of an item: the input of a userMessage. Another
// kind of item has its own content there — the reasoning, strings — and a
// part that is not an input is left out rather than fail the whole item.
type UserInputs []UserInput

// UnmarshalJSON reads the parts that are inputs.
func (u *UserInputs) UnmarshalJSON(b []byte) error {
	var parts []json.RawMessage
	parse.Decode(b, &parts)
	*u = nil
	for _, p := range parts {
		var in UserInput
		if parse.Object(p, &in) {
			*u = append(*u, in)
		}
	}

	return nil
}

// inputText is the kind of a text part of an input and of a message.
const inputText = "text"

// TextInput is the input of a turn of one text.
func TextInput(text string) []UserInput {
	return []UserInput{{Type: inputText, Text: text, TextElements: []any{}}}
}

// CommandAction is a part of a parsed command: read, listFiles, search,
// unknown.
type CommandAction struct {
	Type    string `json:"type"`
	Command string `json:"command"`
}

// FileUpdateChange is a file of a change.
type FileUpdateChange struct {
	Path string `json:"path"`
	Kind any    `json:"kind"` // add, delete or update with a move: a tagged object
}

// UnmarshalJSON reads the error of a turn of the app-server: its message,
// and the kind and HTTP status from codexErrorInfo, which is a string
// ("usageLimitExceeded") or an object of one key, the kind
// ({"httpConnectionFailed": {"httpStatusCode": 502}}). "other" or no info
// leaves the kind and status of the body in the message, as codex exec
// gives them. A form it does not know gives no kind, not an error: one field
// does not lose the notification.
func (e *TurnError) UnmarshalJSON(b []byte) error {
	var w struct {
		Message string          `json:"message"`
		Info    json.RawMessage `json:"codexErrorInfo"`
	}
	parse.Decode(b, &w)
	*e = turnError(w.Message)
	kind, status := errorInfo(w.Info)
	if kind != "" && kind != "other" {
		e.Kind = kind
	}
	if status != 0 {
		e.Status = status
	}

	return nil
}

// errorInfo is the kind and HTTP status of a CodexErrorInfo.
func errorInfo(raw json.RawMessage) (kind string, status int) {
	if json.Unmarshal(raw, &kind) == nil {
		return kind, 0
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || len(m) != 1 {
		return "", 0
	}
	for k, v := range m {
		var detail struct {
			HTTPStatusCode int `json:"httpStatusCode"`
		}
		parse.Decode(v, &detail)
		kind, status = k, detail.HTTPStatusCode
	}

	return kind, status
}

// ErrorNotification is the notification error: the turn failed
// (turn/completed with status failed follows) or Codex retries the request
// itself (WillRetry).
type ErrorNotification struct {
	Error     TurnError `json:"error"`
	WillRetry bool      `json:"willRetry"` // Codex goes on by itself
	ThreadID  string    `json:"threadId"`
	TurnID    string    `json:"turnId"`
}

// TokenUsageUpdated is thread/tokenUsage/updated: the tokens of the thread
// after a request to the model.
type TokenUsageUpdated struct {
	ThreadID   string           `json:"threadId"`
	TurnID     string           `json:"turnId"`
	TokenUsage ThreadTokenUsage `json:"tokenUsage"`
}

// ThreadTokenUsage is the tokens of the thread so far (Total) and of the last
// request to the model (Last), and the context window of the model.
type ThreadTokenUsage struct {
	Total              TokenBreakdown `json:"total"`
	Last               TokenBreakdown `json:"last"`
	ModelContextWindow int            `json:"modelContextWindow"`
}

// contextBaseline is how many tokens of the window the TUI of Codex 0.180.0
// counts as taken from the start — the instructions — and leaves out of its
// indicator of the context.
const contextBaseline = 12000

// ContextUsed is how much of the context window the last request to the
// model took, in percent from 0 to 100, as the TUI of Codex 0.180.0 counts
// it: the tokens of the request, its input with the cache and its output,
// less the baseline of 12000, of the window less the same. The TUI shows
// 100 less this, rounded: "65% left". The window is the one the daemon sends,
// 95% of the model's context, as the TUI's. An unknown window, 0, is 0; a
// window no larger than the baseline is full, as the TUI counts it.
func (u ThreadTokenUsage) ContextUsed() float64 {
	if u.ModelContextWindow <= 0 {
		return 0
	}
	window := u.ModelContextWindow - contextBaseline
	if window <= 0 {
		return 100
	}
	used := max(u.Last.TotalTokens-contextBaseline, 0)

	return min(float64(used)/float64(window)*100, 100)
}

// TokenBreakdown is tokens as the app-server counts them: InputTokens include
// the cache, read and written; OutputTokens include the reasoning.
type TokenBreakdown struct {
	TotalTokens           int `json:"totalTokens"`
	InputTokens           int `json:"inputTokens"`
	CachedInputTokens     int `json:"cachedInputTokens"`
	CacheWriteInputTokens int `json:"cacheWriteInputTokens"`
	OutputTokens          int `json:"outputTokens"`
	ReasoningOutputTokens int `json:"reasoningOutputTokens"`
}

// TokenUsage is the breakdown in the form of codex exec, which the root
// package converts to the shared usage.
func (b TokenBreakdown) TokenUsage() TokenUsage {
	return TokenUsage{
		InputTokens:           b.InputTokens,
		CachedInputTokens:     b.CachedInputTokens,
		CacheWriteInputTokens: b.CacheWriteInputTokens,
		OutputTokens:          b.OutputTokens,
		ReasoningOutputTokens: b.ReasoningOutputTokens,
	}
}

// RateLimitsUpdated is account/rateLimits/updated: the limits of the plan of
// the account after each request to the model. It may be a part of them: what
// it leaves out — a nil window — is as the one before told.
type RateLimitsUpdated struct {
	RateLimits RateLimitSnapshot `json:"rateLimits"`
}

// RateLimitSnapshot is the windows of a limit of the plan: primary (5 hours
// on Plus) and secondary (a week).
type RateLimitSnapshot struct {
	LimitID   string           `json:"limitId"`
	Primary   *RateLimitWindow `json:"primary"`   // nil when Codex tells none
	Secondary *RateLimitWindow `json:"secondary"` // nil when Codex tells none
}

// UsedUpUntil tells whether a window is used up and when it resets, the later
// of two; the zero time with true is a plan used up until a time Codex did not
// tell.
func (s RateLimitSnapshot) UsedUpUntil() (until time.Time, usedUp bool) {
	for _, w := range []*RateLimitWindow{s.Primary, s.Secondary} {
		if w == nil || !w.IsUsedUp() {
			continue
		}
		usedUp = true
		if w.Resets().After(until) {
			until = w.Resets()
		}
	}

	return until, usedUp
}

// RateLimitWindow is a window of a limit: how much of it is used, in percent,
// how long it is and when it resets.
type RateLimitWindow struct {
	UsedPercent        float64 `json:"usedPercent"`
	WindowDurationMins int     `json:"windowDurationMins"`
	ResetsAt           int64   `json:"resetsAt"` // Unix seconds
}

// Resets is when the window resets; unknown — the zero time.
func (w RateLimitWindow) Resets() time.Time {
	if w.ResetsAt <= 0 {
		return time.Time{}
	}

	return time.Unix(w.ResetsAt, 0)
}

// IsUsedUp tells that the window is used up.
func (w RateLimitWindow) IsUsedUp() bool { return w.UsedPercent >= 100 }

// ThreadStarted is thread/started.
type ThreadStarted struct {
	Thread Thread `json:"thread"`
}

// ThreadStatusChanged is thread/status/changed.
type ThreadStatusChanged struct {
	ThreadID string       `json:"threadId"`
	Status   ThreadStatus `json:"status"`
}

// ThreadNameUpdated is thread/name/updated.
type ThreadNameUpdated struct {
	ThreadID   string `json:"threadId"`
	ThreadName string `json:"threadName"`
}

// ThreadEvent is thread/closed, thread/archived and thread/deleted: the
// thread alone.
type ThreadEvent struct {
	ThreadID string `json:"threadId"`
}

// TurnEvent is turn/started and turn/completed.
type TurnEvent struct {
	ThreadID string `json:"threadId"`
	Turn     Turn   `json:"turn"`
}

// ItemEvent is item/started and item/completed.
type ItemEvent struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	Item     Item   `json:"item"`
}

// ServerRequestResolved is serverRequest/resolved: a client of the thread
// answered a request of the daemon.
type ServerRequestResolved struct {
	ThreadID  string          `json:"threadId"`
	RequestID json.RawMessage `json:"requestId"`
}

// CommandKind is what a CommandApproval asks to approve.
type CommandKind string

const (
	CommandRun CommandKind = "command" // to run the command
	// CommandStdin is input to the terminal of a command already running, the
	// one of ItemID: Command is write_stdin with the text.
	CommandStdin CommandKind = "writeStdin"
	// CommandHuman is a checkpoint a person decides at, and no policy; the
	// daemon asks it only a client that says it can.
	CommandHuman CommandKind = "humanCommand"
)

// CommandApproval is item/commandExecution/requestApproval. A client that
// decides by itself checks Kind and Network before Command: they ask for
// something else with the same command.
type CommandApproval struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
	ItemID   string `json:"itemId"`
	// ApprovalID tells apart the requests of one item: a retry outside the
	// sandbox, the parts of a script; the first of an item has none.
	ApprovalID string      `json:"approvalId"`
	Kind       CommandKind `json:"kind"` // empty, from an older daemon, is CommandRun
	// Network is the host the command wants to reach, when that is what is
	// asked: an accept lets it out. It comes from the network proxy a managed
	// config sets up; a command that asks to leave the sandbox for the network
	// is a plain one, and Reason says so.
	Network *NetworkAccess `json:"networkApprovalContext"`
	Command string         `json:"command"` // whole, with its shell; may be empty
	Cwd     string         `json:"cwd"`
	Reason  string         `json:"reason"` // what the model says it needs the command for
	// CommandActions are Codex's best guess at the parts of the command.
	CommandActions []CommandAction `json:"commandActions"`
}

// NetworkAccess is a host a command wants to reach and how: http, https,
// socks5Tcp, socks5Udp.
type NetworkAccess struct {
	Host     string `json:"host"`
	Protocol string `json:"protocol"`
}

// CommandText is the command for a person to read, without its shell. It is
// not to decide by: it may be a part of the command, and Command is all of it.
func (a CommandApproval) CommandText() string { return commandText(a.Command, a.CommandActions) }

// FileChangeApproval is item/fileChange/requestApproval: the paths are in the
// fileChange item of the turn (item/started with the same ItemID).
type FileChangeApproval struct {
	ThreadID  string `json:"threadId"`
	TurnID    string `json:"turnId"`
	ItemID    string `json:"itemId"`
	Reason    string `json:"reason"`
	GrantRoot string `json:"grantRoot"` // writes under it are asked for until the session ends; marked unstable in the schema
}

// PermissionsApproval is item/permissions/requestApproval: the model asks for
// more than the sandbox gives.
type PermissionsApproval struct {
	ThreadID    string          `json:"threadId"`
	TurnID      string          `json:"turnId"`
	ItemID      string          `json:"itemId"`
	Cwd         string          `json:"cwd"`
	Reason      string          `json:"reason"`
	Permissions json.RawMessage `json:"permissions"`
}

// Elicitation is mcpServer/elicitation/request: an MCP server asks for input.
// An approval of a call of its tool is a form with
// _meta.codex_approval_kind = mcp_tool_call.
type Elicitation struct {
	ThreadID   string          `json:"threadId"`
	TurnID     string          `json:"turnId"`
	ServerName string          `json:"serverName"`
	Mode       string          `json:"mode"` // ElicitationModeForm
	Message    string          `json:"message"`
	Meta       ElicitationMeta `json:"_meta"`
}

// ElicitationMeta is the _meta of an approval of a tool call.
type ElicitationMeta struct {
	ApprovalKind string          `json:"codex_approval_kind"` // ApprovalKindMCPToolCall; empty: not an approval
	ToolName     string          `json:"tool_name"`
	ToolParams   json.RawMessage `json:"tool_params"`
}

// IsToolApproval tells an approval of a tool call from a form of the server.
func (e Elicitation) IsToolApproval() bool {
	return e.Mode == ElicitationModeForm && e.Meta.ApprovalKind == ApprovalKindMCPToolCall
}

// elicitationToolRe finds the tool in the text of an approval: Allow the
// docs MCP server to run tool "search"?
var elicitationToolRe = regexp.MustCompile(`run tool "([^"]+)"`)

// ToolName is the tool of an approval: mcp__<server>__<tool>. The tool is
// _meta.tool_name; without it — the one the text names, since _meta has no
// schema; neither — mcp__<server>.
func (e Elicitation) ToolName() string {
	tool := e.Meta.ToolName
	if m := elicitationToolRe.FindStringSubmatch(e.Message); tool == "" && m != nil {
		tool = m[1]
	}

	return MCPToolName(e.ServerName, tool)
}

// ApprovalResponse is the answer to an approval of a command or a file
// change.
type ApprovalResponse struct {
	Decision Decision `json:"decision"`
}

// PermissionsResponse is the answer to an approval of permissions: what of
// PermissionsApproval.Permissions is granted — empty grants nothing — and for
// how long, PermissionsTurn (empty) or PermissionsSession.
type PermissionsResponse struct {
	Permissions      json.RawMessage  `json:"permissions"`
	Scope            PermissionsScope `json:"scope,omitempty"`
	StrictAutoReview *bool            `json:"strictAutoReview,omitempty"`
}

// MarshalJSON sends empty Permissions as {}: the daemon requires an object
// there, and null it would refuse.
func (r PermissionsResponse) MarshalJSON() ([]byte, error) {
	type plain PermissionsResponse
	if len(r.Permissions) == 0 {
		r.Permissions = json.RawMessage(`{}`)
	}

	return json.Marshal(plain(r))
}

// PermissionsScope is how long granted permissions last.
type PermissionsScope string

const (
	PermissionsTurn    PermissionsScope = "turn"
	PermissionsSession PermissionsScope = "session"
)

// ElicitationResponse is the answer to an elicitation: accept (with
// _meta.persist "session", until the session ends), decline or cancel.
type ElicitationResponse struct {
	Action  ElicitationAction `json:"action"`
	Content any               `json:"content"`
	Meta    map[string]any    `json:"_meta,omitempty"`
}

// ThreadStartParams are the parameters of thread/start. Cwd is the project
// and is required: without it the thread would run in the directory of the
// daemon. Give it with its links resolved: Codex takes it as it is, and through
// a link may miss the config and the instructions of the repository, see
// ConfigLayers. Another empty field follows the config of the project; Config
// overrides keys of config.toml for this thread; DeveloperInstructions go
// with every turn.
//
// A client that answers approvals sets ApprovalsReviewer to ReviewerUser. With
// it empty, and nothing about it in the config, Codex 0.180.0 gives the
// approvals of a thread in the sandbox workspace-write on OpenAI's own API to
// ReviewerAuto, and the client is not asked; up to 0.179.0 they came to it. The
// thread keeps its reviewer when it is resumed. A PermissionRequest hook is
// run whoever the reviewer is.
type ThreadStartParams struct {
	Cwd                   string            `json:"cwd"`
	Model                 string            `json:"model,omitempty"`
	ApprovalPolicy        ApprovalPolicy    `json:"approvalPolicy,omitempty"`
	ApprovalsReviewer     ApprovalsReviewer `json:"approvalsReviewer,omitempty"`
	Sandbox               Sandbox           `json:"sandbox,omitempty"`
	DeveloperInstructions string            `json:"developerInstructions,omitempty"`
	Config                map[string]any    `json:"config,omitempty"`
}

// threadResumeParams are the parameters of thread/resume: load a thread or
// join a live one; the connection subscribes to it.
type threadResumeParams struct {
	ThreadID     string `json:"threadId"`
	ExcludeTurns bool   `json:"excludeTurns"`
}

// threadResult is the answer to thread/start and thread/resume.
type threadResult struct {
	Thread Thread `json:"thread"`
}

// threadRef is the parameters of a method of one thread.
type threadRef struct {
	ThreadID string `json:"threadId"`
}

// threadNameSetParams are the parameters of thread/name/set.
type threadNameSetParams struct {
	ThreadID string `json:"threadId"`
	Name     string `json:"name"`
}

// threadInjectItemsParams are the parameters of thread/inject_items: items
// of the Responses API added to the history without a turn.
type threadInjectItemsParams struct {
	ThreadID string `json:"threadId"`
	Items    []any  `json:"items"`
}

// DeveloperMessage is an item of the Responses API for thread/inject_items: a
// message of the developer role, which the model sees in the next turn and
// after a resume.
func DeveloperMessage(text string) any {
	return map[string]any{
		"type": "message", "role": "developer",
		"content": []any{map[string]any{"type": "input_text", "text": text}},
	}
}

// loadedList is the answer to thread/loaded/list.
type loadedList struct {
	Data []string `json:"data"`
}

// turnsListParams are the parameters of thread/turns/list: the last turns of
// a thread, the newest first.
type turnsListParams struct {
	ThreadID string `json:"threadId"`
	Limit    int    `json:"limit"`
}

// turnsList is the answer to thread/turns/list: turns with the summary of
// their items.
type turnsList struct {
	Data []Turn `json:"data"`
}

// TurnStartParams are the parameters of turn/start. ClientUserMessageID marks
// the message, so that a client tells its own messages from those of others.
type TurnStartParams struct {
	ThreadID            string      `json:"threadId"`
	Input               []UserInput `json:"input"`
	ClientUserMessageID string      `json:"clientUserMessageId,omitempty"`
}

// turnResult is the answer to turn/start.
type turnResult struct {
	Turn Turn `json:"turn"`
}

// TurnSteerParams are the parameters of turn/steer: input into the going turn
// ExpectedTurnID.
type TurnSteerParams struct {
	ThreadID            string      `json:"threadId"`
	Input               []UserInput `json:"input"`
	ClientUserMessageID string      `json:"clientUserMessageId,omitempty"`
	ExpectedTurnID      string      `json:"expectedTurnId"`
}

// turnInterruptParams are the parameters of turn/interrupt.
type turnInterruptParams struct {
	ThreadID string `json:"threadId"`
	TurnID   string `json:"turnId"`
}

// hooksListParams are the parameters of hooks/list: the hooks of the projects
// of Cwds.
type hooksListParams struct {
	Cwds []string `json:"cwds"`
}

// hooksList is the answer to hooks/list.
type hooksList struct {
	Data []HooksListEntry `json:"data"`
}

// HooksListEntry is the hooks of one project. The hooks of a project it does
// not trust are not listed.
type HooksListEntry struct {
	Cwd   string         `json:"cwd"`
	Hooks []HookMetadata `json:"hooks"`
	// Warnings tell a hooks file Codex 0.180.0 could not read — "failed to
	// parse hooks config <path>: …" — its hooks left out.
	Warnings []string        `json:"warnings"`
	Errors   []HookErrorInfo `json:"errors"`
}

// HookErrorInfo is an error of hooks/list in a hooks file.
type HookErrorInfo struct {
	Path    string `json:"path"`
	Message string `json:"message"`
}

// HookMetadata is a hook as the daemon knows it. Key is the key of its trust
// (<path of hooks.json>:<event>:<group>:<hook>), CurrentHash what a trust
// records; TrustStatus is trusted, untrusted, modified or managed.
type HookMetadata struct {
	Key           string `json:"key"`
	EventName     string `json:"eventName"`
	Command       string `json:"command"`
	Matcher       string `json:"matcher"`    // empty: every call
	Async         bool   `json:"async"`      // Codex does not wait for it: it cannot stop anything
	TimeoutSec    int    `json:"timeoutSec"` // that of DefaultHookTimeout for a hook without one
	StatusMessage string `json:"statusMessage"`
	Source        string `json:"source"`     // user, project, plugin, …
	SourcePath    string `json:"sourcePath"` // the hooks file
	Enabled       bool   `json:"enabled"`    // false: the person turned it off, and Codex does not run it
	CurrentHash   string `json:"currentHash"`
	TrustStatus   string `json:"trustStatus"` // TrustTrusted, TrustUntrusted, …
}

// mergeUpsert is the merge strategy of a configEdit: a table is merged into
// the one there. The daemon requires one.
const mergeUpsert = "upsert"

// configEdit is an edit of config.toml: a value at a path of keys.
type configEdit struct {
	KeyPath       string `json:"keyPath"`
	Value         any    `json:"value"`
	MergeStrategy string `json:"mergeStrategy"`
}

// configBatchWriteParams are the parameters of config/batchWrite.
type configBatchWriteParams struct {
	Edits            []configEdit `json:"edits"`
	ReloadUserConfig bool         `json:"reloadUserConfig"`
}
