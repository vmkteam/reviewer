package claude

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"

	"github.com/vmkteam/agentkit/internal/parse"
)

// HookEvent is an event Claude Code calls hooks at: the key of the hooks in
// the settings and hook_event_name of their input.
type HookEvent string

// The events of Claude Code 2.1.358. A PermissionRequest hook runs when a
// permission dialog opens and may answer for the person; an answer in the
// terminal comes first: No sends the hook SIGTERM, Yes leaves it running to
// its timeout or the exit of the TUI, past /clear (live) — a hook that waits
// for an answer elsewhere is not told of a Yes.
const (
	HookSessionStart         HookEvent = "SessionStart"
	HookSetup                HookEvent = "Setup"
	HookUserPromptSubmit     HookEvent = "UserPromptSubmit"
	HookUserPromptExpansion  HookEvent = "UserPromptExpansion"
	HookPreSkillShellCommand HookEvent = "PreSkillShellCommand"
	HookPreToolUse           HookEvent = "PreToolUse"
	HookPermissionRequest    HookEvent = "PermissionRequest"
	HookPermissionDenied     HookEvent = "PermissionDenied"
	HookPostToolUse          HookEvent = "PostToolUse"
	HookPostToolUseFailure   HookEvent = "PostToolUseFailure"
	HookPostToolBatch        HookEvent = "PostToolBatch"
	HookNotification         HookEvent = "Notification"
	HookMessageDisplay       HookEvent = "MessageDisplay"
	HookSubagentStart        HookEvent = "SubagentStart"
	HookSubagentStop         HookEvent = "SubagentStop"
	HookTaskCreated          HookEvent = "TaskCreated"
	HookTaskCompleted        HookEvent = "TaskCompleted"
	HookStop                 HookEvent = "Stop"
	HookStopFailure          HookEvent = "StopFailure"
	HookInterrupt            HookEvent = "Interrupt"
	HookTeammateIdle         HookEvent = "TeammateIdle"
	HookInstructionsLoaded   HookEvent = "InstructionsLoaded"
	HookConfigChange         HookEvent = "ConfigChange"
	HookCwdChanged           HookEvent = "CwdChanged"
	HookDirectoryAdded       HookEvent = "DirectoryAdded"
	HookFileChanged          HookEvent = "FileChanged"
	HookWorktreeCreate       HookEvent = "WorktreeCreate"
	HookWorktreeRemove       HookEvent = "WorktreeRemove"
	HookPreCompact           HookEvent = "PreCompact"
	HookPostCompact          HookEvent = "PostCompact"
	HookPreModelSwitch       HookEvent = "PreModelSwitch"
	HookPostModelSwitch      HookEvent = "PostModelSwitch"
	HookElicitation          HookEvent = "Elicitation"
	HookElicitationResult    HookEvent = "ElicitationResult"
	HookSessionEnd           HookEvent = "SessionEnd"
)

// HookEvents are the events of the release, in the order of its
// documentation.
func HookEvents() []HookEvent {
	return []HookEvent{
		HookSessionStart, HookSetup, HookUserPromptSubmit, HookUserPromptExpansion, HookPreSkillShellCommand,
		HookPreToolUse, HookPermissionRequest, HookPermissionDenied, HookPostToolUse, HookPostToolUseFailure,
		HookPostToolBatch, HookNotification, HookMessageDisplay, HookSubagentStart, HookSubagentStop,
		HookTaskCreated, HookTaskCompleted, HookStop, HookStopFailure, HookInterrupt, HookTeammateIdle,
		HookInstructionsLoaded, HookConfigChange, HookCwdChanged, HookDirectoryAdded, HookFileChanged,
		HookWorktreeCreate, HookWorktreeRemove, HookPreCompact, HookPostCompact, HookPreModelSwitch,
		HookPostModelSwitch, HookElicitation, HookElicitationResult, HookSessionEnd,
	}
}

// The exit codes a hook means something by. Any other code is an error that
// blocks nothing, unless the hook is set to block on a failure.
const (
	ExitOK = 0 // stdout, if any, is read as a HookOutput
	// ExitBlock stops what the event is about, with stderr as the reason, at
	// PreToolUse, PostToolBatch, UserPromptSubmit, UserPromptExpansion,
	// PreSkillShellCommand, Stop, SubagentStop, TeammateIdle, TaskCreated,
	// TaskCompleted, ConfigChange, PreCompact, PreModelSwitch, Elicitation,
	// ElicitationResult, WorktreeCreate and WorktreeRemove — the last two
	// fail on any code but 0.
	//
	// It stops nothing at the others. At PostToolUse and PostToolUseFailure
	// stderr goes to the model; at SessionStart, SubagentStart, SessionEnd,
	// CwdChanged, FileChanged, PostCompact and PostModelSwitch the person
	// sees it; at the rest it goes nowhere. A PermissionRequest decides by
	// its HookOutput only.
	//
	// Of a hook with AsyncRewake it wakes the model at events where it stops
	// nothing — seen at SessionStart, Stop and StopFailure (2.1.346, live): a
	// turn whose prompt is a <task-notification> with stderr in it.
	ExitBlock = 2
)

// HookInput is what a hook reads on stdin: the fields of every event and
// those of the events here, each set at its own event. Raw is the input as it
// came, for the fields of the other events.
type HookInput struct {
	Event          HookEvent `json:"hook_event_name"`
	SessionID      string    `json:"session_id"`
	PromptID       string    `json:"prompt_id"` // the turn's; none before one: SessionStart but of compact, a Notification of a held message
	TranscriptPath string    `json:"transcript_path"`
	Cwd            string    `json:"cwd"`
	ScratchpadDir  string    `json:"scratchpad_dir"`
	PermissionMode string    `json:"permission_mode"` // default, plan, acceptEdits, auto, dontAsk, bypassPermissions
	Effort         struct {
		Level string `json:"level"` // low, medium, high, xhigh, max
	} `json:"effort"`
	// Model is a string where it is given — the tool events, Stop,
	// StopFailure, Interrupt, SubagentStop, SessionStart of a TUI's start and
	// of compact — and missing at others: SessionStart of -p, of clear and of
	// resume, UserPromptSubmit, Notification, the compact events, SessionEnd
	// (2.1.346, live). An object is the statusline's form.
	Model         ModelName `json:"model"`
	ContextWindow struct {
		Size int `json:"context_window_size"`
	} `json:"context_window"`
	AgentID   string `json:"agent_id"`   // in a subagent, of its events and tools
	AgentType string `json:"agent_type"` // general-purpose, …; with --agent too

	Source       string `json:"source"` // SessionStart: startup, resume, clear, compact, fork; Interrupt: user
	SessionTitle string `json:"session_title"`
	Prompt       string `json:"prompt"` // UserPromptSubmit

	// The tool events: PreToolUse, PermissionRequest (no ToolUseID),
	// PermissionDenied, PostToolUse, PostToolUseFailure.
	ToolName     string          `json:"tool_name"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolUseID    string          `json:"tool_use_id"`
	ToolResponse json.RawMessage `json:"tool_response"` // PostToolUse: the tool's own object
	DurationMS   int             `json:"duration_ms"`
	MCPServer    *struct {
		Name   string `json:"name"`
		Source string `json:"source"`
	} `json:"mcp_server"` // of an MCP tool
	PermissionSuggestions []PermissionUpdate `json:"permission_suggestions"` // PermissionRequest
	IsInterrupt           bool               `json:"is_interrupt"`           // PostToolUseFailure
	ToolCalls             []ToolCall         `json:"tool_calls"`             // PostToolBatch

	// Error is what failed: the tool's error at PostToolUseFailure, the kind
	// at StopFailure — rate_limit, authentication_failed, billing_error,
	// invalid_request, model_not_found, server_error, max_output_tokens,
	// unknown, …
	Error        string `json:"error"`
	ErrorDetails string `json:"error_details"` // StopFailure: the API's text

	// Reason is why: SessionEnd — clear, resume, logout, prompt_input_exit,
	// other; PermissionDenied — the denial's; Interrupt — stop,
	// permission_denied (No in a permission dialog; via, not read here, says
	// where: terminal), rewind, other.
	Reason string `json:"reason"`

	Message          string `json:"message"`           // Notification
	Title            string `json:"title"`             // Notification
	NotificationType string `json:"notification_type"` // permission_prompt, idle_prompt, agent_needs_input, …

	// Stop and SubagentStop.
	StopHookActive       bool             `json:"stop_hook_active"`       // the stop goes on from a hook's block
	LastAssistantMessage string           `json:"last_assistant_message"` // StopFailure: the API error
	BackgroundTasks      []BackgroundTask `json:"background_tasks"`       // what still runs: it may wake the agent
	AgentTranscriptPath  string           `json:"agent_transcript_path"`  // SubagentStop

	Trigger            string `json:"trigger"`             // PreCompact, PostCompact: manual, auto
	CustomInstructions string `json:"custom_instructions"` // PreCompact
	CompactSummary     string `json:"compact_summary"`     // PostCompact

	OldCwd string `json:"old_cwd"` // CwdChanged
	NewCwd string `json:"new_cwd"` // CwdChanged

	Raw json.RawMessage `json:"-"`
}

// ModelName is a model as Claude Code names it in a hook or a statusline:
// a string, or an object with an id and a name to show.
type ModelName struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
}

// UnmarshalJSON takes a string as the id, an object as it is; anything else
// leaves the name empty.
func (m *ModelName) UnmarshalJSON(b []byte) error {
	var id string
	if json.Unmarshal(b, &id) == nil {
		*m = ModelName{ID: id}

		return nil
	}
	type plain ModelName
	var p plain
	if parse.Decode(b, &p) {
		*m = ModelName(p)
	}

	return nil
}

// ToolCall is a call of a batch at PostToolBatch, with its response.
type ToolCall struct {
	ToolName     string          `json:"tool_name"`
	ToolInput    json.RawMessage `json:"tool_input"`
	ToolUseID    string          `json:"tool_use_id"`
	ToolResponse json.RawMessage `json:"tool_response"` // the text the model got
}

// BackgroundTask is what still runs at a stop: a shell command, a subagent,
// a monitor, a workflow, a teammate, an MCP task.
type BackgroundTask struct {
	ID          string `json:"id"`
	Type        string `json:"type"` // shell, subagent, monitor, workflow, teammate, cloud session, MCP task
	Status      string `json:"status"`
	Description string `json:"description"`
	Command     string `json:"command"`    // shell, monitor
	AgentType   string `json:"agent_type"` // subagent
}

// PermissionUpdate is a change of the permissions: one Claude Code suggests
// at a PermissionRequest, or one a hook gives with its allow.
type PermissionUpdate struct {
	// Type is addRules, replaceRules, removeRules (with Rules and Behavior),
	// setMode (with Mode), addDirectories, removeDirectories (with
	// Directories).
	Type        string             `json:"type"`
	Rules       []PermissionRule   `json:"rules,omitempty"`
	Behavior    PermissionBehavior `json:"behavior,omitempty"` // allow, deny, ask
	Mode        string             `json:"mode,omitempty"`
	Directories []string           `json:"directories,omitempty"`
	// Destination is where the change goes: session, localSettings,
	// projectSettings, userSettings.
	Destination string `json:"destination"`
}

// PermissionRule is a rule of the permissions: a tool, and what of it —
// "Bash" and "git log:*".
type PermissionRule struct {
	ToolName    string `json:"toolName"`
	RuleContent string `json:"ruleContent,omitempty"`
}

// SessionRules are the rules of suggestions for this session only: what a
// person approved once. A setMode or a change of directories is broader than
// the call they saw, and a rule written to a settings file outlives the
// session, so only addRules go, with the session as their destination.
func SessionRules(suggestions []PermissionUpdate) []PermissionUpdate {
	var out []PermissionUpdate
	for _, s := range suggestions {
		if s.Type != "addRules" || len(s.Rules) == 0 {
			continue
		}
		s.Rules = slices.Clone(s.Rules)
		s.Destination = "session"
		out = append(out, s)
	}

	return out
}

// ReadHook reads the input of a hook — os.Stdin — tolerantly: a field of
// another type is left empty and the rest is read.
func ReadHook(r io.Reader) (HookInput, error) {
	var in HookInput
	raw, err := readInput(r, "hook", &in)
	if err != nil {
		return HookInput{}, err
	}
	in.Raw = raw

	return in, nil
}

// jsonNull decodes into anything without an error and says nothing.
const jsonNull = "null"

// readInput reads the JSON object a hook or a statusline gets on stdin into
// v, tolerantly, and returns it as it came.
func readInput(r io.Reader, what string, v any) (json.RawMessage, error) {
	raw, err := parse.Input(r, v)
	if err != nil {
		return nil, fmt.Errorf("claude: the %s input: %w", what, err)
	}

	return raw, nil
}

// DecisionBlock is HookOutput.Decision: stop what the event is about.
const DecisionBlock = "block"

// PermissionBehavior is what is decided of a call: by a hook in
// HookSpecific.PermissionDecision, at a permission dialog in
// HookPermission.Behavior — allow or deny there —, by the rules of a
// PermissionUpdate.
type PermissionBehavior string

const (
	PermissionAllow PermissionBehavior = "allow"
	PermissionDeny  PermissionBehavior = "deny"
	PermissionAsk   PermissionBehavior = "ask"   // the person is asked
	PermissionDefer PermissionBehavior = "defer" // PermissionDecision only: left to the caller of -p; a single call of the turn
)

// HookOutput is what a hook prints on stdout with exit code 0.
type HookOutput struct {
	// Continue false ends the turn, with StopReason shown to the person; it
	// does not block a PreToolUse alone.
	Continue       *bool  `json:"continue,omitempty"`
	StopReason     string `json:"stopReason,omitempty"`
	SuppressOutput bool   `json:"suppressOutput,omitempty"`
	SystemMessage  string `json:"systemMessage,omitempty"` // a warning shown to the person
	// Decision DecisionBlock, with Reason, stops what the event is about at
	// UserPromptSubmit, Stop, SubagentStop, ConfigChange, PreCompact and a
	// few more. After a tool — PostToolUse, PostToolUseFailure, PostToolBatch
	// — the tool has run: the reason goes to the model next to its result.
	Decision string        `json:"decision,omitempty"`
	Reason   string        `json:"reason,omitempty"`
	Specific *HookSpecific `json:"hookSpecificOutput,omitempty"`
}

// HookSpecific is the part of a HookOutput of one event; Event must be the
// event the hook runs at.
type HookSpecific struct {
	Event HookEvent `json:"hookEventName"`
	// PermissionDecision is PreToolUse's: allow, deny, ask or defer; of
	// several hooks deny wins, then defer, ask, allow.
	PermissionDecision       PermissionBehavior `json:"permissionDecision,omitempty"`
	PermissionDecisionReason string             `json:"permissionDecisionReason,omitempty"`
	// UpdatedInput replaces the whole input of the tool: PreToolUse.
	UpdatedInput json.RawMessage `json:"updatedInput,omitempty"`
	// AdditionalContext goes to the model: SessionStart, UserPromptSubmit,
	// PreToolUse, PostToolUse, PostToolBatch, SubagentStart, Stop, …
	AdditionalContext string `json:"additionalContext,omitempty"`
	SessionTitle      string `json:"sessionTitle,omitempty"` // SessionStart, UserPromptSubmit
	// Decision is PermissionRequest's: exit code 2 is no decision there.
	Decision *HookPermission `json:"decision,omitempty"`
	Retry    bool            `json:"retry,omitempty"` // PermissionDenied: the model may try again
	// UpdatedToolOutput replaces what the tool gave, built-in or MCP: PostToolUse.
	UpdatedToolOutput json.RawMessage `json:"updatedToolOutput,omitempty"`
}

// HookPermission is the decision of a PermissionRequest.
type HookPermission struct {
	Behavior PermissionBehavior `json:"behavior"` // allow or deny
	// UpdatedInput and UpdatedPermissions go with an allow: SessionRules
	// keeps the approval to the session.
	UpdatedInput       json.RawMessage    `json:"updatedInput,omitempty"`
	UpdatedPermissions []PermissionUpdate `json:"updatedPermissions,omitempty"`
	// Message and Interrupt go with a deny: why, and whether the turn stops.
	Message   string `json:"message,omitempty"`
	Interrupt bool   `json:"interrupt,omitempty"`
}

// Write prints the output as one line of JSON, with no HTML escapes: a
// command keeps its && in a reason.
func (o HookOutput) Write(w io.Writer) error {
	if err := parse.Write(w, o); err != nil {
		return fmt.Errorf("claude: the hook output: %w", err)
	}

	return nil
}
