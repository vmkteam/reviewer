# Contributing

Bug reports, records of a new release of a harness and pull requests are
welcome. For a new feature open an issue first: the library stays small, and
takes what a program that drives a harness needs today.

A vulnerability is reported privately: [SECURITY.md](SECURITY.md).

## Development

```bash
make test        # recorded output, fake binaries, test servers; no keys needed
make test-race
make lint        # golangci-lint, make tools installs it
```

The tests start real processes: they need a unix with `tmux` 3.4 or newer and
`git`; without them, and without `node` for the plugin of opencode, some are
skipped.

## Rules

- **What is known of a harness is in its package.** Flags, fields and quirks of
  a release belong to `claude`, `codex` or `opencode`; the root translates them
  into the shared types and knows no versions. A harness package imports neither
  the root nor another harness: `depguard` checks it.
- **The types of the protocols are written by hand**, only what is used, and are
  read tolerantly: a release that changes the type of a field must not break the
  rest. `TestSchema` checks them against the schema of the tested release.
- **Tests have no mocks.** They run real processes, fake binaries that play back
  recorded output, and test servers on the real transport. A fix comes with a
  test that fails without it. `testify`, table-driven where there are cases.
- **No panics, no global state, no logger** in the library; errors are wrapped
  with `%w` and told apart with `errors.Is` and `errors.As`.
- **Dependencies**: the standard library, `gorilla/websocket`,
  `BurntSushi/toml`, and `testify` in tests. A new one needs a reason that
  outweighs it.
- **Comments say why**, in English. The reference is the go doc; what belongs to
  no single package, tables and limits, is in
  [docs/capabilities.md](docs/capabilities.md).

## A new release of a harness

A harness ships every week. To bring agentkit to a new release:

1. Install it.
2. Run its live tests and record its output:

   ```bash
   make test-live H=claude RECORD=1               # claude -p
   make test-live H=claude-session RECORD=1       # hooks, statusline, transcript
   make test-live H=claude-interactive RECORD=1   # turns in the TUI, in tmux
   ```

   and `codex`, `codex-session`, `opencode`, `opencode-session` for the others.
   They run the installed harness on cheap models with your login or your key,
   and **spend tokens**; a test that needs a login or a key skips itself
   without one. Inside a session of Claude Code unset its `CLAUDECODE`
   and `CLAUDE_CODE_*` variables first.
3. `make schema` brings the parts of the Codex and opencode schemas the types
   use, `make prices` the price table.
4. `make test` shows what changed. Fix the parsing and the flags, raise
   `TestedVersion` — the tables in README and `docs/capabilities.md` follow, a
   test compares them — and `MinVersion` when the older release cannot be read
   any more. The records of the release before go: the repository keeps one.

## Records

The records in `testdata` are the output of real harnesses. The live tests
sanitize them — paths, ids of accounts, tokens — but look at a new one before you
commit it: no home directory, no name of a machine, a person or a private
project, no key.

```bash
make names NAMES=<file>   # your own list of names, one a line, kept out of the repository
gitleaks dir .
```

`make names` looks through the tree, the history, the messages, the branches and
the tags.
