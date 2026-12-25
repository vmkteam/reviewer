//go:build !unix

package proc

import (
	"errors"
	"net"
	"os"
	"os/exec"
)

// Without process groups a cancel kills the process alone, as os/exec does.
func setGroup(*exec.Cmd) {}

func killGroup(*exec.Cmd) error { return os.ErrProcessDone }

// Detach leaves cmd as it is: without sessions a detached process is one
// that is not waited for.
func Detach(*exec.Cmd) {}

// Stop kills the process of cmd: without groups there is no SIGTERM to send.
func Stop(cmd *exec.Cmd) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}

	return cmd.Process.Kill()
}

// Kill kills the process of cmd, as Stop does here.
func Kill(cmd *exec.Cmd) error { return Stop(cmd) }

func exitCode(ee *exec.ExitError) int { return ee.ExitCode() }

// LookPath finds bin as os/exec does: the rules for executables here (PATHEXT)
// are not worth repeating, so the path of the environment is not used.
func LookPath(bin, _ string) (string, error) {
	return exec.LookPath(bin)
}

// Refused tells a dial that failed, for whatever reason: the errors of the
// network are the system's own here.
func Refused(err error) bool {
	var oe *net.OpError

	return errors.As(err, &oe) && oe.Op == "dial"
}
