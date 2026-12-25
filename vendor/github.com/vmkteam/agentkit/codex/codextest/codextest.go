// Package codextest is a fake Codex for tests, made of what real releases
// did, recorded by the live tests of agentkit.
//
// Install puts a script named codex first on PATH that plays back the output
// of a real run of codex exec. A test of code that runs Codex installs one in
// a line and runs the real process — its group, a cancel, the parser — on
// what a real release printed. A record is named by its scenario; agentkit
// keeps the records of one release of Codex, codex.TestedVersion, and a new
// one replaces them. So a test takes what it expects — the tokens, the id of
// the thread — from the record (Load), not from a number written down. The
// scenarios:
//
//   - exec-ok — a turn; exec-default — one on the model of the config, and
//     exec-default-rollout — what the shell of codex.RolloutArgs prints of it;
//   - exec-resume, exec-continue — a continued thread, by its id and the last
//     one; exec-no-session — by an id Codex does not have;
//   - exec-tool, exec-write, exec-mcp — a shell command, a file written, a tool
//     of an MCP server;
//   - exec-readonly, exec-readonly-mcp — a read-only run, and one with an MCP
//     server allowed; exec-isolated; exec-instructions;
//   - exec-bad-model — a model that does not exist; exec-auth — a wrong key,
//     retried to the end; exec-cancel — a turn cancelled mid-way.
//
// Fake.On adds a reply for a word of the arguments: resume for a continued
// run. There is no record of a used-up plan or a rate limit; one is a line:
//
//	fakebin.Install(t, codex.Bin, fakebin.Reply{Exit: 1, Stdout: []byte(
//		`{"type":"turn.failed","error":{"message":"You've hit your usage limit. Try again at 3:04 PM."}}` + "\n")})
//
// NewServer starts a Server, an app-server daemon on a real socket whose
// threads, turns and approvals the test drives, with the messages of a live
// daemon from the app-server records:
//
//	srv := codextest.NewServer(t)
//	c, err := codex.Dial(t.Context(), srv.Socket, codex.ClientOptions{})
//	// … the code under test starts a thread and a turn
//	srv.ApproveCommand(thread, "go test ./...").Reply(t, time.Second) // what the client answered
//	srv.Complete(thread, codextest.Completion{Text: "Done."})
//
// It fails too: Crash, DropClients, Hold. hooks/list and config/batchWrite
// work on the files of its Home, so trust can be tested. LoadAppServer reads
// the records themselves: turn, steer, interrupt, thread, inject, closed,
// subagent, bad-model, command-accept, command-decline, command-stdin,
// file-change, elicitation, permissions, trust.
package codextest

import (
	"embed"
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/internal/record"
	"github.com/vmkteam/agentkit/internal/schema"
)

//go:embed testdata
var records embed.FS

// pack is the records of this package.
var pack = record.Pack{FS: records, Name: "codextest"}

// Fake is the installed fake codex: Calls and Last say what it was run with.
type Fake = fakebin.Bin

// Call is one run of the fake codex: its arguments, stdin and environment.
type Call = fakebin.Call

// Reply is what the fake codex does on a word added by Fake.On: stdout, stderr,
// the exit code, or a hang until SIGTERM.
type Reply = fakebin.Reply

// Record is the output of a real run: its release, scenario, arguments,
// stdout, exit code and the tail of stderr.
type Record = fakebin.Record

// Files are the names of the records of kind: "hook" — PreToolUse-Bash.json,
// Stop.json, … — and "appserver". An empty kind is the
// files of the runs, <scenario>.jsonl and <scenario>.meta.json,
// and the schemas of the release.
func Files(kind string) []string {
	return record.Files(records, kind)
}

// ReadFile reads a record: "hook/Stop.json", "schema.json".
func ReadFile(name string) ([]byte, error) { return pack.ReadFile(name) }

// ErrorKinds are the kinds of CodexErrorInfo in the schema of the release —
// "usageLimitExceeded", "httpConnectionFailed" — as TurnError.Kind of the
// codex package reads them: a string, or the one key of an object.
func ErrorKinds() ([]string, error) {
	data, err := ReadFile("schema.json")
	if err != nil {
		return nil, err
	}
	b, err := schema.Load(data, "#/definitions/", "#/definitions/v2/")
	if err != nil {
		return nil, fmt.Errorf("codextest: the schema: %w", err)
	}
	ref, ok := b.Find("CodexErrorInfo")
	if !ok {
		return nil, errors.New("codextest: no CodexErrorInfo in the schema")
	}
	def, _ := b.Def(ref)

	var kinds []string
	alts, _ := def["anyOf"].([]any)
	for _, a := range alts {
		alt, _ := a.(map[string]any)
		enum, _ := alt["enum"].([]any)
		for _, e := range enum {
			if s, ok := e.(string); ok {
				kinds = append(kinds, s)
			}
		}
		props, _ := alt["properties"].(map[string]any)
		for k := range props {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) == 0 {
		return nil, errors.New("codextest: no kinds of CodexErrorInfo in the schema")
	}
	slices.Sort(kinds)

	return kinds, nil
}

// Load reads the record of a run: "exec-ok".
func Load(name string) (Record, error) { return pack.Load(name) }

// Install puts a fake codex first on PATH for the rest of the test: it plays
// back the record name — "exec-ok" — with its exit code and stderr,
// and answers --version with the record's release. CODEX_HOME is an empty
// directory of the test, so that the rollouts of the machine stay out. The
// test may not run in parallel: PATH is set with t.Setenv.
func Install(t testing.TB, name string) *Fake {
	t.Helper()

	return install(t, name, false)
}

// Hang is Install with a run that does not end by itself: after the record it
// waits for SIGTERM and exits as the record did — 1, as Codex does on a
// cancel.
func Hang(t testing.TB, name string) *Fake {
	t.Helper()

	return install(t, name, true)
}

func install(t testing.TB, name string, hang bool) *Fake {
	t.Helper()
	t.Setenv("CODEX_HOME", t.TempDir())

	return pack.Install(t, "codex", name, hang, func(release string) string { return "codex-cli " + release })
}
