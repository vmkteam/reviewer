package agentkit

import "encoding/json"

// EventKind is what an Event reports.
type EventKind string

const (
	// Session: the harness named its session; Event.Session holds the id.
	Session EventKind = "session"
	// Text: the agent said something; Event.Text holds it.
	Text EventKind = "text"
	// Tool: the agent called a tool; Event.Tool and Event.Detail say which and
	// on what, Event.ToolID names the call and Event.Input is its input.
	Tool EventKind = "tool"
	// ToolResult: a tool call ended; Event.ToolID says which, Event.Output
	// what it gave and Event.Failed whether it failed.
	ToolResult EventKind = "tool_result"
	// Spend: the run spent more; Event.Usage and Event.Cost are its totals so
	// far.
	Spend EventKind = "spend"
	// Retry: a transient error the harness retries by itself; Event.Message holds it.
	Retry EventKind = "retry"
)

// Event is the progress of a run as it goes, for a log or a screen. Its Kind
// says which fields are set.
type Event struct {
	Kind    EventKind
	Session string
	Text    string
	Tool    string // the tool's name
	// Detail is a short summary of the tool's input taken from fields safe to
	// show — a path, the start of a command — never the whole input, which may
	// carry file contents or secrets.
	Detail string
	// ToolID names a tool call, to pair a Tool with its ToolResult.
	ToolID string
	// Input is the tool's input in the harness's words: the whole of it, file
	// contents and secrets included — whether to show or keep it is the
	// reader's call.
	Input json.RawMessage
	// Output is what the tool gave back, as text: the same care as Input.
	Output string
	// Failed is a tool call that failed or was refused.
	Failed bool
	// Background is a tool call that runs on after it returned — a subagent,
	// a shell command — and may wake the agent after its turn: Claude Code.
	Background bool
	// Usage and Cost are the run's spending so far; the Result's are the ones
	// to keep. The cost is an estimate by the table where the harness reports
	// it only at the end: Claude Code's, a lower bound too, as an answer's
	// usage is taken as it starts; Codex's, after each turn — without
	// Spec.Model, after the run, when the model is known. opencode's is its
	// own figure for the model of Spec.Model; without it, the Result may
	// price the model the run turned out to have otherwise.
	Usage   Usage
	Cost    Cost
	Message string // Retry: the error
}
