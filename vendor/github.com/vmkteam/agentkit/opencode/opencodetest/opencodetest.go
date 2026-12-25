// Package opencodetest is a fake opencode for tests: the outputs of real runs
// of opencode run, recorded by the live tests of agentkit, played back by a
// script named opencode first on PATH. A test of code that runs opencode
// installs one in a line and runs the real process — its group, a cancel,
// the parser, the export of the session — on what a real release printed.
//
// A record is named by its scenario — "run-ok" —; agentkit keeps the records
// of one release of opencode, opencode.TestedVersion, and a new one replaces
// them. So a test takes what it expects — the tokens, the id of the session —
// from the record (Load), not from a number written down. A scenario that
// exported its session has the export as <scenario>-export, which the fake
// plays back for the export command.
//
// The scenarios of runs, each exit 0 but where said:
//
//	run-ok               one short answer
//	run-default          no --model; run-default-export names the model of the config
//	run-tool             a file read, then the answer
//	run-instructions     Exec.Instructions
//	run-isolated         Exec.Isolated: none of the instructions of the project
//	run-continue         --continue
//	run-resume           --session with a session; run-resume-export is the check that it is there
//	run-readonly         ReadOnly: read and grep, no write
//	run-readonly-mcp     ReadOnly with a tool of an MCP server that Allow lets in
//	run-mcp              a tool of an MCP server
//	run-permission       Options.Permission: a command that runs and two that are denied
//	run-noauto           Options.NoAutoApprove: a command rejected
//	run-base-config      a provider of Exec.Config
//	run-worktree         a file written in a git worktree
//	run-auth             exit 1: a wrong key, provider.auth, 401
//	run-billing          exit 1: an empty balance, provider.quota, 402
//	run-bad-model        exit 1: no such model, provider.no-route
//	run-cancel           exit 143: SIGTERM in the middle; for Hang
//	run-no-session       exit 1: only the export, run-no-session-export, of a session that is not there
//	run-session-rules    only the export, run-session-rules-export, of a session with rules of its own: the shell allowed
//
// There is no record of a limit of a plan or of a rate: a test makes one of a
// refusal, with the type and the message changed — "provider.rate-limit",
// "provider.quota" —, and gives it to fakebin.Install.
//
// Fake.On takes a whole argument, and the first that matches wins: a run that
// continues a session has --session as an argument of its own, one that
// continues the latest --continue.
//
// The records of the service, for LoadService: turn, permission-once,
// permission-reject, permission-subcommands, question, interrupt, synthetic,
// subagent, instructions, environment, model-selected, retry, provider-error,
// bad-model. Those of the input of a plugin's commands, for ReadFile:
// plugin/evaluate-shell.json, evaluate-read, evaluate-write, evaluate-mcp.
//
// # The service
//
// NewService starts a Service on the real transport, HTTP with a stream of
// events, whose turns and permission requests the test drives, with the
// answers and events of a live service from its records:
//
//	srv := opencodetest.NewService(t)
//	c := opencode.NewClient(opencode.Endpoint{URL: srv.URL, Password: srv.Password}, opencode.ClientOptions{})
//	// … the code under test makes a session and prompts it
//	srv.Ask(session, "go test ./...").Reply(t, time.Second) // what the client answered
//	srv.Complete(session, opencodetest.Completion{Text: "Done."})
//
// It fails too: Crash, DropStreams, Pause of a service that is stopping, Cold
// of a directory it has not loaded. It refuses what a live one refuses: an id
// of a session without "ses" or of an input without "msg_", a taken id, an
// answer without a decision, a call for the requests of another directory.
package opencodetest

import (
	"embed"
	"testing"

	"github.com/vmkteam/agentkit/fakebin"
	"github.com/vmkteam/agentkit/internal/record"
)

//go:embed testdata
var records embed.FS

// pack is the records of this package.
var pack = record.Pack{FS: records, Name: "opencodetest"}

// Fake is the installed fake opencode: Calls and Last say what it was run
// with.
type Fake = fakebin.Bin

// Call is one run of the fake opencode: its arguments, stdin and environment.
type Call = fakebin.Call

// Reply is what the fake opencode does on a word added by Fake.On: stdout, stderr,
// the exit code, or a hang until SIGTERM.
type Reply = fakebin.Reply

// Record is the output of a real run: its release, scenario, arguments,
// stdout, exit code and the tail of stderr.
type Record = fakebin.Record

// Files are the names of the records of kind: "service", the calls and the
// events of the service, and "plugin", the input the commands of a plugin got
// — evaluate-shell.json, …. An empty kind is the
// files of the runs, <scenario>.jsonl and <scenario>.meta.json, and
// the OpenAPI subset of the release.
func Files(kind string) []string {
	return record.Files(records, kind)
}

// ReadFile reads a record: "plugin/evaluate-shell.json", "openapi.json".
func ReadFile(name string) ([]byte, error) { return pack.ReadFile(name) }

// Load reads the record of a run: "run-ok".
func Load(name string) (Record, error) { return pack.Load(name) }

// Install puts a fake opencode first on PATH for the rest of the test: it
// plays back the record name — "run-ok" — with its exit code and
// stderr, the export of its session if there is one, and answers --version
// with the record's release. The test may not run in parallel: PATH is set
// with t.Setenv.
func Install(t testing.TB, name string) *Fake {
	t.Helper()

	return install(t, name, false)
}

// Hang is Install with a run that does not end by itself: after the record it
// waits for SIGTERM and exits as the record did.
func Hang(t testing.TB, name string) *Fake {
	t.Helper()

	return install(t, name, true)
}

func install(t testing.TB, name string, hang bool) *Fake {
	t.Helper()
	f := pack.Install(t, "opencode", name, hang, func(release string) string { return "opencode v" + release })
	if exp, err := Load(name + "-export"); err == nil {
		f.On("export", exp.Reply())
	}

	return f
}
