package codex

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"
)

// HookEvent is an event Codex calls hooks at: the key of the hooks in
// hooks.json and hook_event_name of their input. The app-server names it in
// camel case: preToolUse.
type HookEvent string

// The events of Codex 0.180.
const (
	HookPreModelRequest   HookEvent = "PreModelRequest"
	HookPostModelRequest  HookEvent = "PostModelRequest"
	HookPreToolUse        HookEvent = "PreToolUse"
	HookPermissionRequest HookEvent = "PermissionRequest"
	HookPostToolUse       HookEvent = "PostToolUse"
	HookPreCompact        HookEvent = "PreCompact"
	HookPostCompact       HookEvent = "PostCompact"
	HookSessionStart      HookEvent = "SessionStart"
	HookSessionEnd        HookEvent = "SessionEnd"
	HookUserPromptSubmit  HookEvent = "UserPromptSubmit"
	HookSubagentStart     HookEvent = "SubagentStart"
	HookSubagentStop      HookEvent = "SubagentStop"
	HookStop              HookEvent = "Stop"
	HookInterrupt         HookEvent = "Interrupt"
)

// appServer is the event as the app-server names it — HookMetadata.EventName:
// preToolUse.
func (e HookEvent) appServer() string {
	if e == "" {
		return ""
	}

	return strings.ToLower(string(e[:1])) + string(e[1:])
}

// HookEvents are the events of the release, in the order of its schema.
func HookEvents() []HookEvent {
	return []HookEvent{
		HookPreModelRequest, HookPostModelRequest, HookPreToolUse, HookPermissionRequest, HookPostToolUse,
		HookPreCompact, HookPostCompact, HookSessionStart, HookSessionEnd, HookUserPromptSubmit,
		HookSubagentStart, HookSubagentStop, HookStop, HookInterrupt,
	}
}

// The exit codes a hook means something by. Any other code fails the hook:
// Codex shows the failure and stops nothing.
const (
	ExitOK = 0 // stdout, if any, is read as a HookOutput
	// ExitBlock stops what the event is about, with stderr as the reason: the
	// call at PreToolUse, the approval at PermissionRequest, the prompt at
	// UserPromptSubmit. At Stop and SubagentStop the agent goes on, with
	// stderr as its next prompt; at PostToolUse nothing is stopped, and
	// stderr goes to the model next to the result of the call. At the other
	// events, and with nothing on stderr, the hook has failed.
	ExitBlock = 2
)

// HookInput is what a hook reads on stdin: the fields of every event and
// those of the events here, each set at its own event. Raw is the input as it
// came, for the fields of later versions. A hook gets none of the CODEX_*
// variables the commands of the model get.
type HookInput struct {
	Event HookEvent `json:"hook_event_name"`
	// SessionID is the thread of the session — of the root agent in a
	// subagent too; TurnID is the turn's, none at SessionStart and
	// SessionEnd.
	SessionID string `json:"session_id"`
	TurnID    string `json:"turn_id"`
	// TranscriptPath is the rollout file of the thread — of the subagent at
	// its own events; none for a thread kept in memory only.
	TranscriptPath string `json:"transcript_path"`
	Cwd            string `json:"cwd"`
	Model          string `json:"model"`           // none at SessionEnd
	PermissionMode string `json:"permission_mode"` // default, acceptEdits, plan, dontAsk, bypassPermissions
	// AgentID and AgentType are the subagent's (its thread and its role:
	// default, …) at SubagentStart, SubagentStop and the events in it.
	AgentID   string `json:"agent_id"`
	AgentType string `json:"agent_type"`

	Source string `json:"source"` // SessionStart: startup, resume, clear, compact, fork
	Prompt string `json:"prompt"` // UserPromptSubmit

	// The tool events: PreToolUse, PermissionRequest (no ToolUseID),
	// PostToolUse. ToolName is Bash for a shell command; a tool of Codex is
	// named with its namespace stuck on: collaborationspawn_agent.
	ToolName     string          `json:"tool_name"`
	ToolInput    json.RawMessage `json:"tool_input"`    // Bash: command; PermissionRequest: and the description of the approval
	ToolUseID    string          `json:"tool_use_id"`   // the call's
	ToolResponse json.RawMessage `json:"tool_response"` // PostToolUse: the text the model got, as a JSON string
	// ReviewOnly is a PreToolUse of a recorded review: nothing runs and no
	// PostToolUse follows — a hook that decides may still decide, one that
	// keeps a log of what ran is not to.
	ReviewOnly bool `json:"review_only"`
	// ParentToolUseID is the call of the shell command an apply_patch came
	// in, when Codex takes the patch out of it; WorkspaceCwd is the
	// directory of the session before the command's workdir or cd then.
	ParentToolUseID string `json:"parent_tool_use_id"`
	WorkspaceCwd    string `json:"workspace_cwd"`
	// ToolTargetIsRemote tells whether the target of the call is on another
	// file system — an MCP server's for apply_patch — which the hook is not
	// to read locally; nil — unknown.
	ToolTargetIsRemote *bool `json:"tool_target_is_remote"`

	// Stop and SubagentStop.
	StopHookActive       bool   `json:"stop_hook_active"` // the stop goes on from a hook's block
	LastAssistantMessage string `json:"last_assistant_message"`
	AgentTranscriptPath  string `json:"agent_transcript_path"` // SubagentStop: the subagent's rollout

	Trigger string `json:"trigger"` // PreCompact, PostCompact: manual, auto
	Reason  string `json:"reason"`  // SessionEnd: other

	// The requests to the model: PreModelRequest, PostModelRequest.
	ThreadID      string `json:"thread_id"`      // of the agent that asks — a subagent's in one
	Kind          string `json:"kind"`           // sampling, …
	RequestID     string `json:"request_id"`     // the same at the pair
	AttemptNumber int    `json:"attempt_number"` // from 1; a retry is the next
	// The answer: PostModelRequest. Error is null when the request went
	// through.
	Status     string          `json:"status"` // completed, …
	Error      json.RawMessage `json:"error"`
	ResponseID string          `json:"response_id"`
	TokenUsage *TokenUsage     `json:"token_usage"`

	Raw json.RawMessage `json:"-"`
}

// ReadHook reads the input of a hook — os.Stdin — tolerantly: a field of
// another type is left empty and the rest is read.
func ReadHook(r io.Reader) (HookInput, error) {
	var in HookInput
	raw, err := parse.Input(r, &in)
	if err != nil {
		return HookInput{}, fmt.Errorf("codex: the hook input: %w", err)
	}
	in.Raw = raw

	return in, nil
}

// DecisionBlock is HookOutput.Decision: stop what the event is about.
const DecisionBlock = "block"

// PermissionBehavior is what a hook decides of a call or of an approval.
type PermissionBehavior string

const (
	PermissionAllow PermissionBehavior = "allow" // HookPermission only
	PermissionDeny  PermissionBehavior = "deny"
)

// HookOutput is what a hook prints on stdout with exit code 0. Codex checks
// it against what the event supports: an unsupported field — say Continue
// false or SuppressOutput at PreToolUse, or a decision ask — fails the hook,
// and a failed hook stops nothing.
type HookOutput struct {
	// Continue false ends the turn, with StopReason shown to the person; not
	// at PreToolUse and PermissionRequest.
	Continue       *bool  `json:"continue,omitempty"`
	StopReason     string `json:"stopReason,omitempty"`
	SuppressOutput bool   `json:"suppressOutput,omitempty"` // not at the tool events
	SystemMessage  string `json:"systemMessage,omitempty"`  // a warning shown to the person
	// Decision DecisionBlock, with Reason, stops what the event is about at
	// UserPromptSubmit, Stop and SubagentStop (the agent goes on with Reason
	// as its prompt) and PreToolUse. At PostToolUse the tool has run: the
	// reason goes to the model. A Reason without a Decision fails the hook.
	Decision string        `json:"decision,omitempty"`
	Reason   string        `json:"reason,omitempty"`
	Specific *HookSpecific `json:"hookSpecificOutput,omitempty"`
}

// HookSpecific is the part of a HookOutput of one event; Event must be the
// event the hook runs at.
type HookSpecific struct {
	Event HookEvent `json:"hookEventName"`
	// PermissionDecision is PreToolUse's: deny, with a reason that is not
	// empty — it goes to the model. Codex 0.175 does not take ask: the hook
	// fails and the call goes on, so a hook that would ask a person waits
	// for them itself and answers deny or nothing.
	PermissionDecision       PermissionBehavior `json:"permissionDecision,omitempty"`
	PermissionDecisionReason string             `json:"permissionDecisionReason,omitempty"`
	// AdditionalContext goes to the model: SessionStart, UserPromptSubmit,
	// PreToolUse, PostToolUse, SubagentStart.
	AdditionalContext string `json:"additionalContext,omitempty"`
	// Decision is PermissionRequest's: it answers the approval in place of a
	// person.
	Decision *HookPermission `json:"decision,omitempty"`
}

// HookPermission is the decision of a PermissionRequest.
type HookPermission struct {
	Behavior PermissionBehavior `json:"behavior"`
	Message  string             `json:"message,omitempty"` // why, with a deny
}

// Write prints the output as one line of JSON, with no HTML escapes: a
// command keeps its && in a reason.
func (o HookOutput) Write(w io.Writer) error {
	if err := parse.Write(w, o); err != nil {
		return fmt.Errorf("codex: the hook output: %w", err)
	}

	return nil
}
