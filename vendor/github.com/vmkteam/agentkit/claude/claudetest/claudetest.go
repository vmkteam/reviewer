// Package claudetest is a fake Claude Code for tests: the outputs of real runs
// of claude -p, recorded by the live tests of agentkit, played back by a
// script named claude first on PATH. A test of code that runs Claude Code
// installs one in a line and runs the real process — its group, a cancel, the
// parser — on what a real release printed.
//
//	fake := claudetest.Install(t, "exec-ok")
//	r, err := agentkit.Run(t.Context(), spec)
//	// fake.Last() tells how claude was run: its arguments, stdin, environment
//
// The fake answers any call with the record. Fake.On gives another answer to
// a call with a word among its arguments, a flag with its value joined too:
// On("--resume", …) is for a run that continues a session, and
// On("--resume=" + id, …) for one that continues the session id. The first
// word that matches wins.
//
// InstallTUI puts there a fake of the TUI, for a turn in a tmux window.
//
// A record is named by its scenario; agentkit keeps the records of one
// release of Claude Code, claude.TestedVersion, and a new one replaces them.
// So a test takes what it expects — the tokens, the cost, the id of the
// session — from the record (Load), not from a number written down. The
// scenarios are:
//
//   - exec-ok — a turn;
//   - exec-resume, exec-continue — a session continued by its id, the latest
//     one of the directory;
//   - exec-instructions — a turn with Spec.Instructions;
//   - exec-tool — a file read;
//   - exec-subagent — a subagent in the background, and the second turn it
//     woke the agent for;
//   - exec-mcp — a tool of an MCP server;
//   - exec-readonly, exec-readonly-mcp — a read-only run, and one with an MCP
//     server it may call;
//   - exec-isolated — an isolated run in a project with settings of its own;
//   - exec-bad-model — a model that does not exist;
//   - exec-auth — a wrong key;
//   - exec-no-session — a session to continue that is not there;
//   - exec-cancel — a turn cancelled mid-way.
//
// A used-up limit of a subscription has no record: none was met live. The
// example of Load makes one of exec-auth.
//
// A live session has records of its own (Files lists them, ReadFile reads
// one): the input of each hook (hook/<event>.json, a tool's event as
// hook/<event>-<tool>.json), the statusline (status/*.json) and a transcript
// (transcript/*.jsonl; the interactive-* ones are for RecordedTurn).
package claudetest

import (
	"embed"
	"testing"

	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/internal/record"
)

//go:embed testdata
var records embed.FS

// pack is the records of this package.
var pack = record.Pack{FS: records, Name: "claudetest"}

// Fake is the installed fake claude: Calls and Last say what it was run with.
type Fake = fakebin.Bin

// Call is one run of the fake claude: its arguments, stdin and environment.
type Call = fakebin.Call

// Reply is what the fake claude does on a word added by Fake.On: stdout, stderr,
// the exit code, or a hang until SIGTERM.
type Reply = fakebin.Reply

// Record is the output of a real run: its release, scenario, arguments,
// stdout, exit code and the tail of stderr.
type Record = fakebin.Record

// Files are the names of the records of kind: "hook" — PreToolUse-Bash.json,
// Stop.json, … —, "status" and "transcript". An empty kind is the
// files of the runs, <scenario>.jsonl and <scenario>.meta.json.
func Files(kind string) []string {
	return record.Files(records, kind)
}

// ReadFile reads a record: "hook/Stop.json".
func ReadFile(name string) ([]byte, error) { return pack.ReadFile(name) }

// Load reads the record of a run: "exec-ok".
func Load(name string) (Record, error) { return pack.Load(name) }

// Install puts a fake claude first on PATH for the rest of the test: it plays
// back the record name — "exec-ok" — with its exit code and stderr,
// and answers --version with the record's release. The test may not run in
// parallel: PATH is set with t.Setenv.
func Install(t testing.TB, name string) *Fake {
	t.Helper()

	return install(t, name, false)
}

// Hang is Install with a run that does not end by itself: after the record it
// waits for SIGTERM and exits 143, as Claude Code does on a cancel.
func Hang(t testing.TB, name string) *Fake {
	t.Helper()

	return install(t, name, true)
}

func install(t testing.TB, name string, hang bool) *Fake {
	t.Helper()

	return pack.Install(t, "claude", name, hang, func(release string) string { return release + " (Claude Code)" })
}
