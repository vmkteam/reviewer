package codex

import (
	"errors"
	"fmt"
	"regexp"

	"github.com/vmkteam/agentkit/internal/parse"
)

// Shell runs the command of RolloutArgs: a path, so that an Executor that puts
// a bare name under a directory of its binaries — Docker with Agents —
// runs the shell of the image.
const Shell = "/bin/sh"

// ErrThreadID is a thread id that is not a UUID: it would go into a path.
var ErrThreadID = errors.New("codex: not a thread id")

var threadID = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// IsThread reports whether id is the id of a thread, a UUID, and not its
// name: exec resume takes either.
func IsThread(id string) bool {
	return threadID.MatchString(id)
}

// rolloutScript prints the last turn context of the thread $1. Codex keeps a
// thread in $CODEX_HOME/sessions/<year>/<month>/<day>/rollout-<time>-<thread>.jsonl,
// and the context of each turn names its model, which exec --json does not.
// The glob goes by date: the last file is the latest.
const rolloutScript = `last=; for f in "${CODEX_HOME:-$HOME/.codex}"/sessions/*/*/*/rollout-*-"$1".jsonl; do ` +
	`[ -f "$f" ] && last=$f; done; [ -n "$last" ] && grep '"type":"turn_context"' "$last" | tail -n 1`

// RolloutArgs are the arguments of Shell that print the last turn context of the
// thread from its rollout file: the model the turn ran on. The thread goes to
// the script as an argument, never into its text.
func RolloutArgs(thread string) ([]string, error) {
	if !IsThread(thread) {
		return nil, fmt.Errorf("%w: %q", ErrThreadID, thread)
	}

	return []string{"-c", rolloutScript, Shell, thread}, nil
}

// RolloutModel reads the model out of the output of RolloutArgs.
func RolloutModel(out []byte) (string, error) {
	var line struct {
		Type    string `json:"type"`
		Payload struct {
			Model string `json:"model"`
		} `json:"payload"`
	}
	if err := parse.Read(out, &line); err != nil {
		return "", fmt.Errorf("codex: the turn context: %w", err)
	}
	if line.Type != "turn_context" || line.Payload.Model == "" {
		return "", errors.New("codex: no model in the turn context")
	}

	return line.Payload.Model, nil
}
