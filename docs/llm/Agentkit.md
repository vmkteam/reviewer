# agentkit — Migration Plan

reviewctl is the first consumer of the one-shot run of
[`github.com/vmkteam/agentkit`](https://github.com/vmkteam/agentkit): `agentkit.Run` starts
Claude Code, Codex or opencode once, reads its stream and returns the usage, the
cost and a classified failure. agentkit's API is still `v0.x`.

**Status (2026-12-25):** on a released agentkit (`v0.1.1`), no `replace`. Phases 0–3 are written, the build, lint and
tests are green, `-race` included. The live run on a local stand passed on 2026-12-12 on an earlier agentkit (below); it
is repeated before the merge (phase 4).

What changed in agentkit after that live run and reaches reviewctl without a compile error:

- A used-up plan of Claude Code is `Quota` in more cases (it was `RateLimit`, retried in vain): `billing` in the
  mapping below, not `rate_limit`.
- A synthetic Claude Code message flagged only by `isApiErrorMessage` fails the run.
- A turn cut short after an earlier `result` is an error, not a success with the text before it; its spending is added
  as an estimate, `Cost.Source` is `Estimated`.
- A run stopped before the harness told what it spent has `Cost.Source` `Unknown`, not a zero `Reported`; one whose
  context was done before the start has spent nothing. A continued run of Claude Code on a model it has no price for is
  an estimate instead of a zero.
- opencode's config of a run uses the keys of 2.5.1 (`permissions`, `agents`, `update`); `ReadOnly` leaves the project's
  config out even without `Isolated`.
- An operator's `OPENCODE_CONFIG_CONTENT` whose agent `build` has a field opencode does not take is `ErrConfig` before
  the start, when the run has rules of its own.
- A run of Claude Code whose agent sets itself a wakeup waits for it up to an hour with its answer ready — longer than
  the 30 minutes of a run. `claude.Options.NoBackgroundTasks` takes the wakeups away; not used yet.
- A model that starts with `-` is an error of the spec.

## Goal

The three CLI runners stop building argv, parsing streams and managing process
groups — one runner over `agentkit.Run` replaces them. What is the reviewer's
stays: the review flow, the Step 2 retry, run reasons and their metrics, the
artifacts, the logs, the direct runner.

**Done when:** reviewctl builds on a released agentkit (D-1), `make lint` and
the tests are green, the replaced code is deleted, and a live review on the stand
passed for each CLI runner, a Step 2 retry included.

## What it fixes on the way

| # | Today | With agentkit |
|---|---|---|
| F-1 | A Claude Step 2 retry (`--resume`) counts the first pass twice: in Claude Code 2.1.x `total_cost_usd` and `modelUsage` of a resumed session are the session's totals, and `spendTracker` adds both runs | `Spec.Spent` of the first run is subtracted; each `Result` is that run only |
| F-2 | One `claude -p` may print several `result` lines (a background subagent wakes the agent for another turn); `ParseClaudeResult` keeps the last, the cost of the earlier turns is lost | the cost is the sum of `model_usage_since_last_result` over all of them |
| F-3 | `codex-output.jsonl` is written but missing from `ReviewArtifactFiles` | added |
| F-4 | Failures of Codex and opencode are guessed from text (`ReasonFromMessage`) | structured failures first (Claude's synthetic error message, Codex `turn.failed`, opencode `error` event), the text as a fallback; a subscription limit comes with its reset time |

## Mapping

### Spec

| Today | `agentkit.Spec` |
|---|---|
| `Model`, `Effort`, `Dir` | `Model`, `Effort`, `Dir` |
| `SessionID` / `SetSession` | `Session`; `Spent` — what the previous run of the same session spent (F-1) |
| `ContinueSession` (`--continue`) | `Continue` — added to agentkit (D-5) |
| `runnerTimeout` (30 min) | `Timeout` |
| `reviewer.ChildEnv(...)` | `Exec: agentkit.Host{Env: reviewer.ChildEnv()}` |
| `Token` → `ANTHROPIC_API_KEY` / `OPENAI_API_KEY` (never read by `codex exec`: now `CODEX_API_KEY`, `codex.KeyEnv`), `TrackerToken` → `REVIEW_TRACKER_TOKEN`, operator's env wins (`credEnv`) | `Env`, filled by `credEnv` as today: agentkit's `Spec.Env` wins over the environment, so the "operator's env wins" rule stays the reviewer's |
| Claude: `--permission-mode bypassPermissions` | `Access: agentkit.Write` |
| Claude: `--setting-sources user --strict-mcp-config`, `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` | `Isolated: true` — `--setting-sources=` and `--strict-mcp-config`, auto-memory and CLAUDE.md files off (D-2) |
| Codex: `Sandbox` `workspace-write` / `danger-full-access` | `Access: agentkit.Write` / `agentkit.Full`; `Isolated: false` — `~/.codex/config.toml` and the project's AGENTS.md stay, as today (D-2) |
| opencode: `--auto` when `AllowDangerousPermissions` | `Write`; without `--auto` — an `opencode.Options` mode added to agentkit (D-5) |
| opencode: `OPENCODE_DISABLE_PROJECT_CONFIG=1`, formatter and LSP off merged into the operator's `OPENCODE_CONFIG_CONTENT` | `Isolated: true` — the same switches; the operator's inline config is the base of the run's (A-1); one that is not a JSON object fails the run instead of a warning |
| opencode: refuse a checkout with `.opencode/`, `opencode.json(c)` | kept as defence in depth: under `Isolated` opencode 2.5.1 loads no project plugin (A-4), but the switches are variables opencode has renamed before; a release older than agentkit supports is refused too (`agentkit.Check`) |
| opencode: `--dir` against the main repository of a git worktree | not needed: opencode 2.5.1 keeps the session in the worktree (A-3, agentkit's `run-worktree`) |
| tool calls logged per runner (`logEvent`) | `OnEvent`: `agentkit.Tool` with a short detail, `Retry`, `Session` → the same log lines, one place |
| raw stdout saved as `<runner>-output.json(l)` | `Spec.Stdout` into memory, written after the run (D-4): a log growing in the checkout would show in the agent's searches; the Step 2 retry appends, an empty stream writes nothing |

### Result → `db.ReviewModelInfo`

| `db.ReviewModelInfo` | From |
|---|---|
| `Model` | `Result.Model` — the resolved id, replaces `primaryModelName` |
| `InputTokens`, `CacheReadInputTokens`, `CacheCreationInputTokens`, `OutputTokens` | `Usage.Input` (fresh, as today), `Usage.CachedInput`, `Usage.CacheWrite`, `Usage.Output` |
| `CostUsd` | `Cost.USD`; `Cost.Source == Unknown` (a model without a price) is logged |
| `NumTurns`, `SessionID`, `DurationTotalMs` | `Turns`, `Session`, `Duration` |
| `StopReason` | `Stop` (Claude: `terminal_reason` unless `completed`, else `stop_reason`) |
| `IsError` | a `*agentkit.Failure` in the error |
| `Models` | `Result.Models` (A-2) |
| `CacheCreate1h/5m`, `WebSearch/FetchRequests` | `Usage.CacheWrite1h/5m`, `Usage.WebSearches/WebFetches` (A-2) |
| `DurationAPIMs` | `Result.APIDuration` (A-2) |
| `TerminalReason` | empty: `Stop` holds it when it is not `completed` |

The reviewer keeps its own result type — `runner.Result`, renamed from
`ClaudeResult`, which is no longer Claude's JSON — so the direct runner keeps
filling what only it knows, and `ToModelInfo` stays one converter.

### Failures → `RunReason`

| `agentkit.ReasonOf(err)` | `RunReason` |
|---|---|
| `Billing`, `Quota` | `billing` (a used-up plan was billing before too) |
| `Auth` | `auth` |
| `RateLimit` | `rate_limit` |
| `Overloaded`, `Server` | `api_error` |
| `ContextOverflow`, `Refusal`, `BadRequest`, `Other` | `other` |
| `Cancelled` (a done ctx, or SIGTERM/SIGINT from outside) | `cancelled` |
| `Timeout` | `timeout` (`context.DeadlineExceeded` is in the chain) |

The set of `RunReason` stays closed (Prometheus labels); new reasons are out of
scope.

## Phases

### 0. Dependency

- `require github.com/vmkteam/agentkit` and `go mod vendor` (D-1).

### 1. agentkit changes (in agentkit, with its tests and records)

- **A-1.** opencode: the operator's `OPENCODE_CONFIG_CONTENT` (providers, keys
  by `{env:…}`) is the base of the run's config, agentkit's keys over it. Today
  agentkit replaces it, and an operator configured that way loses the provider.
- **A-2.** In `Result`: usage and cost by model, cache writes by TTL, server tool
  requests, API duration (D-3).
- **A-5.** `Spec.Continue`: the latest session of the working directory —
  Claude `--continue`, Codex `exec resume --last`, opencode `--continue` (D-5).
- **A-6.** opencode without `--auto`: permissions as opencode's config says
  (D-5); what `run` does with an ask without a terminal — by a live record.
- **A-3.** A live check: opencode 2.5.1 in a `git worktree` — does the session
  resolve to the worktree or to the main repository without `--dir`.
- **A-4.** opencode 2.5.1 under `Isolated`: do `.opencode/plugin/*.ts` and the
  plugins of `opencode.json` load. If they do not, the refusal goes; if they do,
  it stays here and agentkit's README warns about it.

### 2. The runner on `agentkit.Run`

- `runner.CLIRunner{Harness, Model, Effort, Access, Dir, Session, Token,
  TrackerToken, Log}` implements `ReviewRunner`; `Name()` is the harness. It
  remembers the session and `Spent` of its last run: `SetSession` with that id
  gets `Spec.Spent` (F-1), another id gets none.
- `runner.Result` and `ToModelInfo` as in the mapping; `reasonOf(err)` as in the
  table; the run's error is wrapped with `WithRunReason`.
- Deleted: `claude.go` (but `credEnv`, `truncate`), `codex.go`, `opencode.go`
  (but the refusal, A-4), `claude_failure.go`, `procgroup*.go`, `runExec`,
  `lineWriter`, `ParseClaudeResult`, `ParseOpenCodeResult`, `testdata/claude_*`
  and their tests — about 1700 lines of code and 900 of tests.
- Tests: `CLIRunner` over agentkit's fake binaries (`claudetest`, `codextest`,
  `opencodetest`: recorded outputs of the tested versions) — the result, the
  artifact file, a failure's reason, a resumed session's spend, a cancel. The
  controller's tests keep their fake `ReviewRunner`.
- `cmd/reviewctl`: `buildRunner` builds `CLIRunner`; `--continue` →
  `Spec.Continue`, `--allow-dangerous-permissions=false` → the opencode mode
  without `--auto`.

### 3. The direct runner

- The direct loop is priced by `agentkit.PriceAt` (D-6): one table, DeepSeek's
  off-peak half included, each round by its own size — a long prompt has its
  own rates (`claude-haiku-5-5` over 100K, GPT over 272K). Against the old table on 45 models the prices agree
  but for ten: agentkit's are exact where the old one guessed by family
  (`claude-haiku-5-5` was priced ten times too high — Claude Code's own report
  of a recorded run matches agentkit's to the cent), and it prices models the
  old one had none for (`gpt-6.1-sol`, `gpt-6.2-sol`, …). `gpt-5.6` /
  `gpt-5.6-sol` were 4/20/0.4/5 here — OpenAI's promotional price, which ran
  at least through 2026-11-21; the list price 5/30/0.5/6.25 from 2026-12-01 is
  agentkit's (checked 2026-12-11 against third-party price trackers; LiteLLM
  regenerated, unchanged).
- The failures of the direct loop are classified by `agentkit.NewFailure`: the
  Anthropic error type or the OpenAI error code, the HTTP status, the text;
  `reviewer.RunReasonOf` maps the reason onto `RunReason` for the CLI runners
  and the direct loop alike. Retries follow `Failure.IsTransient`.
- A model without a price is a warning in the log and costs 0: agentkit does not
  guess by the family.
- Behind a gateway the type of an error says little (`invalid_request_error`
  under a 429 or a 502): the status decides. agentkit does so since `v0.1.1`.
- `ReasonFromMessage`, `IsBillingMessage`, `ReasonForHTTPStatus` and
  `httpStatusRe` are gone: agentkit knows the wording of the providers.

### 4. Live run and merge

- reviewctl on the stand, one MR per CLI runner and one with a Step 2 retry: the
  review uploads, the record's cost matches the provider's, the artifacts are in
  the debug bundle.
- The run is repeated on the released agentkit: it changed after 2026-12-12 what the
  one-shot run reports (the list at the top).
- Tests name agentkit's records without a release (`claudetest.Install(t, "exec-ok")`)
  and read the expected numbers from them, so an update of agentkit does not
  break them.
- The CLIs in the CI images: agentkit `v0.1.x` is tested on Claude Code 2.1.358,
  Codex 0.180.0 and opencode 2.5.1; the oldest it supports are 2.1.280, 0.175.0
  and 2.5.1. An older opencode is refused, the other two are a warning in the log.
- **The base image is released together with reviewctl.** `vmkteam/claude-ci`
  0.2.0 has opencode 1.18.32 (refused) and Codex 0.156.1, and keeps its Claude
  Code settings in `~/.claude/settings.json`, which an isolated run does not
  read (D-2): the `deny` rules for `git push`, `git commit`, `ssh`, `sudo` and
  `.env` would stop working without a word. The next release of the image has
  the tested versions and the settings as Claude Code's managed policy, which
  applies to every run
  ([docker-claude-ci#2](https://github.com/vmkteam/docker-claude-ci/pull/2),
  merged 2026-12-25, not released yet).
  On that image reviewctl up to v0.3.3 fails with opencode, whose 2.x has no
  `--dir`. So: the image, reviewctl right after it, then the CI images are
  rebuilt.

**Local stand, 2026-12-12.** reviewsrv and Postgres from `docker-compose.yml`, a
scratch Go repository with a planted-bug branch, no GitLab (MR comments not
covered). Models as in production; Claude Code 2.1.346 (newer than agentkit's
records, 2.1.326), codex 0.175.0, opencode 2.5.1.

| Run | Outcome | Record vs the harness |
|---|---|---|
| claude, opus, xhigh | uploaded, 5m36s | $1.3413 = `total_cost_usd`; tokens, turns, API duration equal |
| claude, Step 2 retry (project instructions held Step 2 back) | first pass left the skeleton, the resumed pass filled 22 issues, uploaded | $1.3049 = the session's cumulative `total_cost_usd`; the old code would have recorded $2.2545 (F-1); turns 11 + 5, API duration 328786 ms cumulative |
| codex, gpt-6-sol, xhigh | uploaded, 7m22s | $0.3635 = fresh 26793 × 2 + cached 396544 × 0.2 + output 23065 × 10 per 1M; tokens equal `turn.completed` |
| opencode, `opencode/deepseek-v4.1-flash-free` | uploaded, 2m49s | $0 (free model); input, output + reasoning, cache read, 8 steps equal the stream |
| opencode, `deepseek/deepseek-v4-pro`, key without balance | failed in 3s, reason `billing`, no retry | debug bundle uploaded |

Each debug bundle holds the R files, `review.json` and the runner's stream —
`codex-output.jsonl` included (F-3). No run touched a source file, and no tool
call saw the stream file during the run. Under the seed profile (`params` `{}`)
opencode would run without `--auto` unless `--allow-dangerous-permissions` is
passed: the profile's value wins over the flag's default — as before the
migration. The paid opencode run's cost waits for a DeepSeek balance.

## Decisions (confirmed 2026-12-10)

| # | Topic | Decision |
|---|---|---|
| D-1 | Dependency | a released version in `go.mod` since 2026-12-25; while agentkit was not public, a `replace` + `vendor/` |
| D-2 | Isolation | `Isolated` for Claude Code and opencode. Claude Code no longer reads user settings and CLAUDE.md files (an `apiKeyHelper` in `~/.claude/settings.json` stops working — CI uses keys in env). Codex as today: its user config and the project's AGENTS.md stay |
| D-3 | What the UI shows | all of it from agentkit: usage and cost by model, cache writes by TTL, web search/fetch requests, API duration (A-2) |
| D-4 | Raw output artifact | `Spec.Stdout` in agentkit (2026-12-11): a wrapper `Executor` would also get opencode's export and hide the `Host` environment |
| D-6 | DeepSeek off-peak prices (phase 3) | `agentkit.PriceAt(model, t)` (2026-12-11): the window is the provider's, not the reviewer's |
| D-5 | `--continue`, `--allow-dangerous-permissions=false` | both stay, as agentkit modes (A-5, A-6) |
