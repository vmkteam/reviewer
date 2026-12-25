# agentkit

[![Linter Status](https://github.com/vmkteam/agentkit/actions/workflows/golangci-lint.yml/badge.svg?branch=master)](https://github.com/vmkteam/agentkit/actions)
[![Go Reference](https://pkg.go.dev/badge/github.com/vmkteam/agentkit.svg)](https://pkg.go.dev/github.com/vmkteam/agentkit)

Driving coding-agent harnesses — Claude Code, Codex, opencode — from Go code: a
one-shot run without a terminal, the live session of a person, the harness
configuration of a project, tmux and docker, and one vocabulary for usage, cost
and failures across the three.

```
go get github.com/vmkteam/agentkit
```

Go 1.26. Dependencies: the standard library, `gorilla/websocket` for the
Codex app-server and `BurntSushi/toml` to check edits of `config.toml`.

**Status: v0.x.** Everything below works and is tested on recorded output of
real harnesses; the API may still change between minor versions.

## A one-shot run

```go
r, err := agentkit.Run(ctx, agentkit.Spec{
	Harness:  agentkit.Codex,    // Claude, Codex, Opencode
	Dir:      checkout,
	Prompt:   "Review this change and list the bugs you find.\n\n" + diff,
	Access:   agentkit.ReadOnly, // no edits; Write (default), Full
	Isolated: true,              // no config, memory or MCP of the project and the machine
	Timeout:  20 * time.Minute,
	OnEvent:  func(e agentkit.Event) { log.Println(e.Kind, e.Tool, e.Detail, e.Text) },
})
var f *agentkit.Failure
switch {
case err == nil:
	fmt.Println(r.Text, r.Usage.Total(), r.Cost.USD, r.Cost.Source)
case errors.As(err, &f) && !f.ResetAt.IsZero():
	log.Println("wait until", f.ResetAt) // a used-up plan or a rate limit
default:
	log.Println(agentkit.ReasonOf(err), err) // cancelled, timeout, billing, auth, …
}
```

The same `Spec` runs any of the three; where one of them differs — the shell and
the skills Codex keeps here — is in
[a table](docs/capabilities.md#how-a-harness-carries-out-a-spec). `r.Session`
continues the session, and `agentkit.Docker` runs it in a container.

A run can stop on what it spends:
[the example](https://pkg.go.dev/github.com/vmkteam/agentkit#example-Run-Budget)
compares each `Spend` event, a running total, with a limit. `r.Cost` is there
after a cancel too, `Unknown` when the harness had not told anything yet.

## Why

A harness ships every week, and any release may rename a flag, a field or the
meaning of a field. Code that drives a harness ends up copied between services,
and a fix for a new release reaches some copies and not others. Here the
knowledge of a harness lives in one place: live tests against the installed
binary and a check against the published schema catch a release that breaks
it, and the fix reaches every consumer with one `go get -u`.

## Where this sits

Use agentkit when your Go service needs to run a coding agent, track the cost
of each run and work with the same sessions and project settings as a developer
in the terminal. It drives installed CLIs and their local services.

Other Go libraries fit other jobs better, such as taking the first answer from
several agents or sharing a conversation across CLIs:
[a comparison](docs/compare.md).

For a common protocol between editors and agents, see
[ACP](https://github.com/agentclientprotocol/agent-client-protocol) and
[its Go SDK](https://github.com/coder/acp-go-sdk). For a single harness, see
the [Claude Agent SDK](https://github.com/anthropics/claude-agent-sdk-python)
or the [Codex SDK](https://github.com/openai/codex/tree/main/sdk/typescript).

## Packages

| Package | What it does |
|---|---|
| [`agentkit`](https://pkg.go.dev/github.com/vmkteam/agentkit) | A one-shot run of any harness — `Run`, `Check`, `Login` —, where it runs — `Host`, `Docker` — and the shared vocabulary: `Usage`, `Cost`, `Price`, `Failure` |
| [`claude`](https://pkg.go.dev/github.com/vmkteam/agentkit/claude) | Claude Code: hooks, statusline, transcript, `settings*.json`, MCP servers; a turn in its TUI in tmux |
| [`codex`](https://pkg.go.dev/github.com/vmkteam/agentkit/codex) | Codex: the app-server daemon and its client, `config.toml` and its layers, hooks and their trust, the TUI on the daemon |
| [`opencode`](https://pkg.go.dev/github.com/vmkteam/agentkit/opencode) | opencode: the background service and its client, permissions, a plugin that guards tool calls and adds MCP servers |
| [`tmux`](https://pkg.go.dev/github.com/vmkteam/agentkit/tmux) | A tmux server: sessions and windows with options and an environment of their own, pasting, keys, the text of a pane |
| `claude/claudetest`, `codex/codextest`, `opencode/opencodetest` | A fake harness on PATH that plays back recorded output; a Codex daemon and an opencode service on the real transport; a fake TUI of Claude Code |
| `fakebin`, `tmux/tmuxtest` | A fake binary for a program of your own; a tmux server of a test's own |

Each package begins with a guide and has examples that run as tests. What each
harness can do, how it carries out a `Spec` and what it cannot is in
[docs/capabilities.md](docs/capabilities.md).

Dependencies run strictly downward: the root imports the harness packages and
translates their types; a harness package knows neither the root nor the other
harnesses.

## Versions and platforms

| | Oldest supported | Tested |
|---|---|---|
| Claude Code | 2.1.280 | 2.1.358 |
| Codex | 0.175.0 | 0.180.0 |
| opencode | 2.5.1 | 2.5.1 |

A newer release usually works; `agentkit.Check` tells which case yours is.

Tested on macOS and Linux. The module builds for Windows and has not run there:
[the limits](docs/capabilities.md#limits) say what differs.

## Development

```bash
make test        # recorded output, fake binaries, test servers; no keys needed
make lint
make test-live H=claude RECORD=1   # the installed harness, by hand: spends tokens, writes the records
make schema      # the parts of the Codex and opencode schemas the types use
make prices      # the price table, from LiteLLM's list
```

Live tests run real harnesses on cheap models. How to bring agentkit to a new
release of one, and the rules of the code, are in
[CONTRIBUTING.md](CONTRIBUTING.md); a vulnerability goes to
[SECURITY.md](SECURITY.md).

## License

MIT, see [LICENSE](LICENSE).
