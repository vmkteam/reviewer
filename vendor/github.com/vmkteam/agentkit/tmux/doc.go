// Package tmux drives a tmux server: sessions and windows with options, the
// environment of their processes, pasting and keys, the text of a pane, and
// the arguments to watch a window. It knows no harnesses.
//
//	c := &tmux.Client{} // the user's server: a person can attach and watch
//	pane, err := c.NewSession(ctx, tmux.SessionSpec{
//		Name: "agent-1", Dir: dir, Width: 220, Height: 50,
//		PaneOptions: []tmux.Option{{Name: "remain-on-exit", Value: "on"}},
//		Env:         env,
//		Cmd:         []string{"my-program"},
//	})
//	if err != nil {
//		return err
//	}
//	err = c.Paste(ctx, pane, text)     // its lines stay one message
//	time.Sleep(600 * time.Millisecond) // a key right after a paste may read as part of it
//	err = c.SendKeys(ctx, pane, "Enter")
//
// The package is written against the user's own config and against a person
// who attaches.
//
// # Names and ids
//
// Panes are found by id and by their options, not by the index or the name of
// a window: users have base-index 1, and programs rename their windows. A session is taken by
// its whole name, where tmux alone would take "agent" for "agent-notes" too;
// a name tmux would rewrite or read as an id is refused.
//
// [Client.NewSession] and [Client.NewWindow] return the id of the pane, and
// input and the text of the screen go by it: a person may split the window,
// and a window target is whichever pane is active — a prompt would land in
// their shell. To find the pane later, mark it with an option of its own —
// SessionSpec.PaneOptions — and look for the mark among [Client.Panes]: the
// first pane of a window may be the person's.
//
// # Options and a command that dies
//
// The options of a session go in the same tmux command that makes it: a
// destroy-unattached of the user would kill a detached session before a
// command of its own. A pane starts with a placeholder and gets its options
// before its command, so one that dies at once stays under remain-on-exit,
// its exit code in Pane.Status and its last words for [Reason].
//
// # The environment
//
// A tmux server hands a new session its own environment: that of whatever
// process started the server, with the secrets of other services. With
// SessionSpec.Env the windows get that list alone, and tmux adds only what it
// sets for a pane — TERM, TMUX, TMUX_PANE, SHELL, PWD. A nil Env is the
// environment of the server. The values go to tmux on stdin, not in
// arguments. [Client.SetEnv] does the same for windows started later. TMUX
// stays: a process in a window can drive the server, as any process of the
// user can.
//
// # Arguments
//
// A command is a list of arguments and never a line for the shell. tmux
// reads formats in names and directories and takes a ";" at the end of an
// argument for the end of a command: both are escaped, so a directory named
// "a#{session_name};" is that directory; one that is not there is an error,
// where tmux would start in the home directory. [Client.Paste] drops the escape
// character: a prompt with the end of a paste in it would reach the program
// as keys.
//
// # Errors
//
// [ErrNoServer] is a server that does not run, [ErrNotFound] a session, a
// window or a pane that is not there, [ErrExists] a session of the name; of
// two calls of NewSession at once one gets it. Without tmux every call is
// exec.ErrNotFound. tmux [MinVersion] or later is needed.
//
// The package tmuxtest gives a test a server of its own.
package tmux
