// Package agentkit runs coding-agent harnesses — Claude Code, Codex and
// opencode — from Go and gives them one vocabulary for usage, cost and
// failures.
//
// Each harness counts tokens its own way, prices them or not, and reports a
// failure in its own words. Here [Usage] is tokens with the cache counted
// apart, [Cost] says where the number came from, and a [Failure] has a
// [Reason] to act on — wait until ResetAt, retry, or give up — without
// knowing which harness said it.
//
// # A one-shot run
//
// [Run] starts a harness without a terminal, gives it the prompt on stdin,
// waits for the end of its turn and reads its stream. A [Spec] says what to
// run: the harness, the directory, the prompt, what the agent may do
// ([Access]), the MCP servers it gets. The [Result] has the answer, the
// session, the usage and the cost of this run:
//
//	r, err := agentkit.Run(ctx, agentkit.Spec{
//		Harness: agentkit.Codex,
//		Dir:     checkout,
//		Prompt:  "Review this change and list the bugs you find.\n\n" + diff,
//		Access:  agentkit.ReadOnly,
//		Timeout: 20 * time.Minute,
//	})
//
// The diff goes in the prompt: under ReadOnly Claude Code and opencode have no
// shell to run git in.
//
// Spec.Session continues a session, and Spec.Continue the latest one of the
// directory. Harnesses report a continued session differently, some of it as
// a whole: Spec.Spent is what the earlier runs accounted for, and [Spent.Add]
// carries it from run to run. Spec.OnEvent follows the run as it goes.
//
// By default a run sends no telemetry of the harness and leaves no signature
// in commits; Spec.Isolated also keeps the configuration of the project and
// the machine away from it. Settings only one harness has are in
// [claude.Options], [codex.Options] and [opencode.Options]. How each harness
// carries out a Spec, and what it cannot do, is in docs/capabilities.md of
// the repository.
//
// # When a run fails
//
// A failure of the harness or of the model is a *[Failure], and the Result
// comes with it: a failed run spent money too. [ReasonOf] gives the [Reason]
// of any error of a run, a cancel and a timeout included:
//
//   - Quota: a subscription is used up; wait until Failure.ResetAt.
//   - RateLimit, Overloaded, Server: try again soon — [Failure.IsTransient].
//   - Billing, Auth: a person has to fix the account.
//   - ContextOverflow: the conversation is too long; start a new session.
//   - Refusal, BadRequest: the same request fails again.
//   - Cancelled, Timeout: the context was done.
//
// A session the harness does not have is [ErrNoSession]: the run did not
// happen. The package does not decide what to do about a failure: retries,
// queues and budgets are the caller's.
//
// [NewFailure] classifies the errors of the Anthropic and OpenAI APIs too,
// for a loop of your own that calls a model directly.
//
// # Usage, cost and prices
//
// Cost.Source tells a figure the harness reported from an estimate by the
// price table and from Unknown, a model the table does not have or a run
// stopped before it told what it spent: that zero is not a free run. [PriceOf] looks a model up by its exact id and does not
// guess by family; [PriceAt] knows the off-peak hours of DeepSeek. The table
// is made from LiteLLM's list, with corrections by hand.
//
// # Before a run
//
// [Check] runs the harness's --version where it will run and tells whether
// this module knows the release; [Login] asks whether it is logged in, with
// the environment a run would have; [Efforts] lists its effort levels.
//
// # Where a harness runs
//
// A harness package knows what to start, a [Cmd]; an [Executor] knows where.
// [Host] runs it on this machine in a process group of its own, so a cancel
// stops the harness with what it started and gives it time to finish its
// transcript. [Docker] runs it in a container of its own, removed after the
// run, with the harness from the image or from a volume [EnsureAgents] fills:
//
//	// Once, when the service starts. The image must be on this machine.
//	if err := agentkit.EnsureAgents(ctx, "agentkit-agents", "agents:latest"); err != nil {
//		return err
//	}
//	box := agentkit.Docker{
//		Image:  "task:latest",      // the tools of the task
//		User:   "1000:1000",        // files in the checkout stay yours
//		Agents: "agentkit-agents",  // the harness binaries
//		Home:   "/srv/agent-home",  // sessions, caches
//	}
//	r, err := agentkit.Run(ctx, agentkit.Spec{Harness: agentkit.Claude, Dir: checkout, Prompt: p, Exec: box,
//		Env: []string{"CLAUDE_CODE_OAUTH_TOKEN=" + token}})
//
// The binaries of the volume run in the image of the task and must suit its
// libc: a glibc harness in an Alpine image exits 127, and Check says Missing.
// Docker runs the container with --init; run a service that starts harnesses
// as PID 1 so too, since a harness leaves children for its init to reap.
//
// Another place — over ssh, in an orchestrator — is an Executor of your own.
// It is the one interface of this module.
//
// # The environment
//
// Everything in the environment of a run reaches the harness and every
// command the model runs. A service with secrets in its own passes a
// filtered list in Host.Env. A process started from inside a session of a
// harness inherits the variables of that session: [WithoutSessionEnv] takes
// them out.
//
// # A live session
//
// The session of a person at a terminal is not a run: your code joins it
// through what the harness offers. The hooks, the statusline and the files of
// Claude Code, and its TUI in tmux, are in the package [claude]; the
// app-server daemon of Codex, its config, hooks and trust in [codex]; the
// service of opencode and its plugins in [opencode]. The converters here —
// [FailureFromCodex], [UsageFromOpencode] and the like — bring what they tell
// into the shared vocabulary.
//
// # Tests
//
// Code that runs a harness is tested without one: the packages claudetest,
// codextest and opencodetest put a fake binary first on PATH that plays back
// what a real release printed.
//
//	fake := claudetest.Install(t, "exec-ok")
//	r, err := agentkit.Run(t.Context(), spec) // a real process, the real parser
//
// # What this package does not do
//
// It calls no model API, keeps no global state and writes no log: progress
// comes as events to a callback, failures come as values. Flags, stream
// formats and the quirks of a release live in the harness packages.
package agentkit
