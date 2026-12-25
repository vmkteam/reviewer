// Package claude knows Claude Code: the command line of a one-shot run and
// the stream it prints, the files and hooks of a live session, and a turn in
// its TUI in a tmux window.
//
// What a release of Claude Code changes — a flag, a field, the meaning of a
// field — is fixed here and nowhere else: the package agentkit turns what
// this one reads into the vocabulary it shares with the other harnesses.
//
// # A one-shot run
//
// agentkit.Run is the way to run claude -p; its settings only Claude Code has
// are [Options]. Under it, [Exec] builds the arguments and the environment
// and [Stream] reads the stream-json. Use them alone to run the process
// yourself.
//
// # Hooks
//
// A session on a person's terminal is not a process of yours: Claude Code
// runs your hooks, and each reads its input and may answer. A hook process is
// [ReadHook] on stdin, a decision of yours, and [HookOutput.Write] to stdout:
//
//	in, err := claude.ReadHook(os.Stdin)
//	if err != nil {
//		os.Exit(claude.ExitOK) // fail open: a broken hook must not stop the session
//	}
//
// [HookInput] has the fields of every event; which event sets which is said
// at the field. The exit code 2 means something else at each event: see
// [ExitBlock]. A hook with AsyncRewake runs in the background and wakes the
// model by it.
//
// # Settings
//
// Hooks, the statusline, permissions and variables are keys of a settings
// file the person edits too. [Settings] changes only what you name and keeps
// the rest as it was, the order of keys included:
//
//	path := claude.LocalSettingsPath(project)
//	s, err := claude.ReadSettings(path)
//	if err != nil {
//		return err
//	}
//	mine := func(cmd string) bool { return strings.HasPrefix(cmd, bin+" hook ") }
//	if err = s.SetHooks(mine, hooks); err != nil {
//		return err
//	}
//	changed, err := s.Write(path)
//
// A file someone changed since it was read is [ErrSettingsChanged]: read it
// again and make the change anew. To take what is yours out again, SetHooks
// with no hooks and RemoveStatusLine.
//
// # Statusline
//
// A statusline command reads [ReadStatus]: the cost, the context window, the
// limits of a subscription and when they reset.
//
// # MCP servers
//
// [MCP] registers a server through claude mcp, which holds the lock of the
// config its running sessions write too, and reads the servers back from the
// files.
//
// # The transcript
//
// Claude Code writes a session to the file [TranscriptPath] names. [Tail]
// follows it, [TurnEnded] tells of the lines so far whether the turn is over
// and its answer read, [Answers] gives the answers of the model with their
// usage. The format is not documented:
// fields that a release drops read as empty.
//
// # A turn in the TUI
//
// [Interactive] runs a turn in the TUI in a tmux window that stays: the next
// turn of the session goes into the same window, and a person can attach to
// it to watch, answer or take over. Set it in Options.Interactive of an
// agentkit.Spec and the contract of a run stays the same:
//
//	in := &claude.Interactive{} // the user's tmux server
//	s := agentkit.Spec{Harness: agentkit.Claude, Dir: project, Prompt: "Fix the failing test.",
//		Claude: claude.Options{Interactive: in}}
//	r, err := agentkit.Run(ctx, s)
//	if err != nil {
//		return err
//	}
//	s.Session, s.Prompt = r.Session, "Now run the linter." // the same window
//	r, err = agentkit.Run(ctx, s)
//	// …
//	err = in.Kill(ctx, r.Session)
//
// The turn is read from the transcript, not from the screen. The TUI reports
// no cost, so it is an estimate, without the subagents. A directory Claude
// Code does not trust yet is [ErrNotTrusted], unless Interactive.TrustDir
// says to trust it — for good, and for the person too. Any other dialog in
// place of the input line is [ErrNotReady]: it waits for the person, and
// nothing is typed into it.
//
// # The TUI of a person
//
// [TUI] is the arguments of a session on a person's terminal, and
// [WithoutResume] takes the flags that continue a session off theirs.
//
// # Environment
//
// [ConfigDir], [GlobalConfigPath] and [MCP] take the environment of the
// Claude Code they are about: one run with a CLAUDE_CONFIG_DIR of its own
// keeps its files elsewhere. nil is the environment of this process.
//
// # Versions
//
// The package reads releases from [MinVersion] on and is tested on
// [TestedVersion]. Where a fact was seen on a live release only, the comment
// names the release.
//
// # Tests
//
// The package claudetest plays back recorded runs, has the input of recorded
// hooks and a fake TUI for turns in tmux.
package claude
