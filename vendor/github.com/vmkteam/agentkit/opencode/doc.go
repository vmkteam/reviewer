// Package opencode knows opencode: the command line of a one-shot run and the
// JSON it prints, the background service a live session runs in, and the
// plugin that stands for command hooks.
//
// What a release of opencode changes — a flag, an event, the meaning of a
// field — is fixed here and nowhere else: the package agentkit turns what
// this one reads into the vocabulary it shares with the other harnesses.
//
// # A one-shot run
//
// agentkit.Run is the way to run opencode run; its settings only opencode has
// are [Options]. Under it, [Exec] builds the arguments and the config and
// [Stream] reads the JSON. Use them alone to run the process yourself.
//
// [ReadOnly] and Isolated leave the config of the project out: without them
// opencode runs the plugins of the directory it starts in, code of whoever
// wrote the project.
//
// # The service and its client
//
// A live session lives in the background service, opencode serve --service:
// one per user, an HTTP API with a stream of events. The person's TUI is a
// client of it, and so is your code. [StartService] gives the service that
// runs, or starts one; [FindService] only looks:
//
//	ep, err := opencode.StartService(ctx, agentkit.WithoutSessionEnv(os.Environ()), opencode.ServiceOptions{})
//	if err != nil {
//		return err
//	}
//	c := opencode.NewClient(ep, opencode.ClientOptions{})
//	go func() { ended <- c.Events(ctx, handle) }()
//	<-connected // handle got NotifyServerConnected
//	s, err := c.CreateSession(ctx, opencode.SessionCreate{Location: &opencode.Location{Directory: project}})
//	if err != nil {
//		return err
//	}
//	_, err = c.Prompt(ctx, s.ID, opencode.Prompt{Text: prompt})
//
// The stream is open once it gives [NotifyServerConnected], and has none of the
// events before: prompt after it. The example of [NewClient] waits for it and
// for a stream that did not open.
//
// [Client.Events] gives each event as a [Notification]: the constants Notify…
// name them and say the type [Notification.Decode] reads. A turn ends with
// session.execution.succeeded, failed or interrupted. The service sends a
// heartbeat every 15 s, so silence is [ErrStreamSilent].
//
// A stream breaks, and is not replayed. A reader selects on its end too, and
// after a new stream is open asks, in this order, for
// [Client.PermissionRequests], [Client.ActiveSessions] and
// [Client.Messages]: a turn that ended meanwhile is in the history, one of a
// service that was killed has no end anywhere — its session is just not
// active. The example of [Client.Events] does so.
//
// The service loads a directory in the background the first time it sees it:
// the first answers of [Client.MCP], [Client.Skills] and [Client.Models] may
// be empty. [Client.WaitMCP] waits for the servers you name.
//
// [Tokens.ContextUsed] is how full the context is, as the TUI counts it.
//
// # Permissions and questions
//
// A [Rule] allows, asks about or denies the calls of a tool; of the rules
// that match, the last one wins. A call the rules ask about is a
// [PermissionRequest], and [Client.ReplyPermission] answers it; the first
// answer decides, of the TUI or of a client. A reject with a message lets the
// model go on, one without interrupts the turn. A question of the model to
// the person holds the turn too: a session with no one to answer denies
// [ActionQuestion].
//
// # The plugin
//
// opencode has no command hooks. [Plugin] writes a JS plugin into the project
// that runs your commands: Evaluate decides on each call of a tool, MCP names
// servers to add:
//
//	p := opencode.Plugin{Name: "mytool", Evaluate: []string{bin, "guard"}, MCP: []string{bin, "mcp-servers"}}
//	changed, err := p.Write(project)
//	if err == nil && changed {
//		err = c.Reload(ctx) // a running service takes a new plugin file only then
//	}
//
// The guard is a process that reads [ReadPermission] on stdin and prints a
// [PermissionOutput], or nothing. [PermissionInput.Calls] gives the call as a
// hook of Claude Code would get it, so one set of rules serves all three
// harnesses. A guard that fails or is late changes nothing. The plugin keeps
// the agent's tools off its own file; a write through the shell is the
// guard's to deny. [Plugin] says what else a guard does not see. To take it
// out: [RemovePlugin], then Reload.
//
// # The TUI on the service
//
// [OnService] takes off a person's arguments what would take the TUI off the
// service or approve what the guard asks about, and [TUI] builds the command
// line that opens a session of your client:
//
//	kept, dropped, prompt := opencode.OnService(personArgs) // tell the person what was dropped
//	tui := opencode.TUI{Server: ep.URL, Session: s.ID, Prompt: prompt, Extra: kept}
//	cmd := exec.Command(opencode.Bin, tui.Args()...)
//	cmd.Env = append(os.Environ(), opencode.PasswordEnv+"="+ep.Password)
//
// # Versions
//
// The package reads releases from [MinVersion] on and is tested on
// [TestedVersion]. A service of another release is used as it is:
// Endpoint.Version tells it.
//
// # Tests
//
// The package opencodetest plays back recorded runs and has a service on the
// real transport, whose turns and permission requests the test drives.
package opencode
