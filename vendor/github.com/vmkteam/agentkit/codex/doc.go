// Package codex knows Codex: the command line of a one-shot run and the JSONL
// it prints, the app-server daemon a live session runs on, and the config,
// hooks and trust of a project.
//
// What a release of Codex changes — a flag, an event, the meaning of a field
// — is fixed here and nowhere else: the package agentkit turns what this one
// reads into the vocabulary it shares with the other harnesses.
//
// # A one-shot run
//
// agentkit.Run is the way to run codex exec; its settings only Codex has are
// [Options]. Under it, [Exec] builds the arguments and [Stream] reads the
// JSONL. Use them alone to run the process yourself.
//
// # The daemon and its client
//
// A live session is a thread of the app-server daemon: JSON-RPC over a
// WebSocket on a unix socket in CODEX_HOME. The person's TUI, the desktop app
// and your code connect to the same daemon and see the same thread live.
// [StartDaemon] starts it unless it runs and leaves it running; [Dial]
// connects to it, and is [ErrNoSocket] without one:
//
//	home, err := codex.Home(nil)
//	if err != nil {
//		return err
//	}
//	if _, err = codex.StartDaemon(ctx, home, agentkit.WithoutSessionEnv(os.Environ())); err != nil {
//		return err
//	}
//	c, err := codex.Dial(ctx, codex.SocketPath(home), codex.ClientOptions{
//		Info:    codex.ClientInfo{Name: "mytool", Version: "1.0.0"},
//		OptOut:  codex.DeltaNotifications(), // no token-by-token deltas
//		Handler: func(c *codex.Client, m codex.Message) { … }, // in order; it may wait and call c
//	})
//
// [Client.ThreadStart] makes a thread and [Client.TurnStart] gives it a
// prompt. What happens comes to ClientOptions.Handler as a [Message]: the
// constants Notify… name the notifications, the comment of each type says
// which it is the parameters of, and [Message.Decode] reads them. The daemon
// writes to every client subscribed to the thread.
//
// The methods of [Client] cover what the package uses of the protocol;
// [Client.Call] calls any other. The types have the fields the package
// knows, and unknown ones are skipped: a test checks them against the schema
// of [TestedVersion]. A thread the daemon has unloaded is
// [IsThreadNotFound]; [Client.ThreadResume] loads it.
//
// When the daemon goes away, [Client.Done] closes and every call returns
// [ErrClosed]: a loop that waits for messages alone would wait for good. Then
// Dial again, ThreadResume each thread, and ask [Client.LastTurn] what the
// notifications missed would have told. A turn cut off is [TurnInterrupted].
// A disconnected client may also have missed a successful completion. Match
// the turn ID before attributing the result or deciding whether to retry.
//
// # Approvals
//
// A [Message] with an ID is a request and waits for [Client.Respond]: an
// approval of a command ([CommandApproval]), of a file change
// ([FileChangeApproval]), of a tool of an MCP server ([Elicitation]). The
// first client to answer decides, and the others get serverRequest/resolved:
// leave a request that is not for you to the person at the TUI. An approval of
// a command may be of input for a running one or of a host to reach: decide by
// its Kind, Network and Command, not by CommandText.
//
// Codex may review the approvals itself, and then no client is asked: start the
// thread with [ReviewerUser] to get them, see [ThreadStartParams].
//
// # Limits and context
//
// [ThreadTokenUsage.ContextUsed] is how full the context is, as the TUI
// counts it; [RateLimitSnapshot.UsedUpUntil] tells a used-up plan and when it
// takes requests again.
//
// # The TUI on the daemon
//
// The TUI of a person joins the daemon of its CODEX_HOME unless a flag takes
// it to a server of its own. [OnDaemon] takes those flags off the person's
// arguments, and [TUI] builds the command line that continues a thread your
// client holds. codex resume finds a thread on disk: name a new one with
// [Client.ThreadNameSet] first.
//
//	kept, dropped, rest := codex.OnDaemon(personArgs) // tell the person what was dropped
//	tui := codex.TUI{Session: th.ID, Extra: kept, Prompt: strings.Join(rest, " ")}
//	cmd := exec.Command(codex.Bin, tui.Args()...)
//
// # Config
//
// [Config] edits config.toml as text: the keys you name change, comments and
// all the rest stay, and an edit that would mean something else is
// [ErrConfigMerge]. Codex reads the config of each directory up to the root
// of the repository, then the user's and the machine's: [ConfigLayers] lists
// them with their trust, [EffectiveMCPServers] merges their MCP servers and
// [InstructionFiles] lists the AGENTS.md files it reads.
//
// # Hooks and trust
//
// A hook gets the input of a Claude Code hook with a turn id: [ReadHook] and
// [HookOutput.Write]. Codex does not know the decision ask, and a field it
// does not support fails the hook while the call goes on. [HooksFile] puts
// hooks into hooks.json next to the person's own.
//
// Codex loads the .codex of a project only when the user trusts the project,
// and runs a hook only when its content is trusted: one that changed, or
// moved, is untrusted again. [Client.TrustProject] trusts the project, and
// [Client.TrustHooks] only the hooks of your file that are exactly those you
// wrote. In a worktree both are of the main checkout:
//
//	root, err := codex.HooksRoot(project)
//	if err != nil {
//		return err
//	}
//	path := codex.ProjectHooksPath(root)
//	f, err := codex.ReadHooksFile(path)
//	if err != nil {
//		return err
//	}
//	if err = f.SetHooks(mine, hooks); err != nil {
//		return err
//	}
//	if _, err = f.Write(path); err != nil {
//		return err
//	}
//	if _, err = c.TrustProject(ctx, project); err != nil {
//		return err
//	}
//	_, err = c.TrustHooks(ctx, project, path, hooks)
//
// SetHooks with no hooks takes yours away. The comments of TrustProject and
// TrustHooks say how to take the trust back.
//
// # Versions
//
// The package reads releases from [MinVersion] on and is tested on
// [TestedVersion]. The daemon updates itself apart from the CLI:
// [DaemonVersion] tells its release, and [Config.KeepRelease] keeps it.
//
// # Tests
//
// The package codextest plays back recorded runs and has a daemon on a real
// socket, whose threads, turns and approvals the test drives.
package codex
