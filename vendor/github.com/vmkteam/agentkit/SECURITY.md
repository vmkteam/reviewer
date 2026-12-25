# Security

## Reporting a vulnerability

Report it privately: the **Security** tab of the repository, **Report a
vulnerability**. Please do not open a public issue for it. Say what an attacker
controls, what they get, and the versions of agentkit and of the harness; a
small program that shows it helps most.

Fixes go into the latest release: there are no maintained branches while the
version is `v0.x`.

## What agentkit takes care of

agentkit starts coding agents, and an agent runs commands. These are its
promises, and a way around one is a vulnerability:

- **`Access: ReadOnly`** gives the agent no way to change a file or to run a
  command that does, and runs no code of the project — its hooks, its plugins —
  but what a person trusted Codex to run. Codex has a shell that writes nothing,
  and reads outside the working directory too. Only the caller opens more: by
  `claude.Options.AllowedTools`, `opencode.Options.Permission`,
  `MCPServer.Allow`.
- **No shell in between.** What a caller passes — a prompt, a session, a path —
  is never read as a flag or a line of a shell.
- **Secrets stay out of the process list** when they are passed as documented:
  in `Env`, and in a header as `${NAME}`. With `agentkit.Docker` the variables
  its client reads itself — `PATH`, `HOME`, `DOCKER_HOST` and the like — do go
  in arguments, and `DOCKER_CUSTOM_HEADERS`, which would be a secret there, is
  refused.
- **A prompt goes to the harness it is for**, on macOS and Linux: not to a pane
  of a person, a socket of another user, a server that took the port of the
  opencode service.
- **Files are written with care**: new ones for their owner alone, none through
  a link out of the repository.
- **Input that is not trusted** — the output of a harness, the files of a
  project — is read within bounds.

## What it does not

- **`Write` and `Full` approve everything.** Claude Code and opencode have no
  sandbox of their own then: the boundary is where you run them. `Docker` is one
  for a run you do not trust.
- **`Isolated` is not a sandbox.** It keeps the configuration of the project and
  the machine away from the run — not all of it: Codex loads skills and the
  user's `AGENTS.md`, opencode the user's config — and not the run away from the
  machine.
- **A guard may be bypassed.** A hook or a plugin that decides on tool calls
  fails open: when it crashes or runs out of time, the harness decides without
  it.
- **Instructions are in the arguments** of Claude Code and Codex: anyone on the
  machine can list them.
- A flaw of a harness itself is for its authors.
