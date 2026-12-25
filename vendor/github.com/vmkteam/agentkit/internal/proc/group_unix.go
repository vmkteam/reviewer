//go:build unix

package proc

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func setGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return signalGroup(cmd, syscall.SIGTERM) }
}

func killGroup(cmd *exec.Cmd) error { return Kill(cmd) }

// Detach makes cmd start in a session of its own: a service that outlives
// this process, out of reach of the hangup of its terminal and of a signal to
// its group, a Ctrl-C. The group of cmd is its pid, and Stop reaches it all.
func Detach(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

// Stop sends SIGTERM to the group of a cmd started by Detach or Command; a
// group already gone is os.ErrProcessDone.
func Stop(cmd *exec.Cmd) error {
	return signalGroup(cmd, syscall.SIGTERM)
}

// Kill sends SIGKILL to the group of a cmd started by Detach or Command: what
// outlived Stop. A group already gone is os.ErrProcessDone.
func Kill(cmd *exec.Cmd) error {
	return signalGroup(cmd, syscall.SIGKILL)
}

// signalGroup signals the process group of a started cmd. A group already gone
// is os.ErrProcessDone, which exec.Cmd.Cancel takes for "exited on its own".
func signalGroup(cmd *exec.Cmd, sig syscall.Signal) error {
	if cmd.Process == nil {
		return os.ErrProcessDone
	}
	err := syscall.Kill(-cmd.Process.Pid, sig)
	if errors.Is(err, syscall.ESRCH) {
		return os.ErrProcessDone
	}

	return err
}

func exitCode(ee *exec.ExitError) int {
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return 128 + int(ws.Signal())
	}

	return ee.ExitCode()
}

// LookPath finds bin in path, the PATH of the environment the process will get
// rather than the PATH of this process, which os/exec searches. A relative
// directory in the list is skipped: os/exec refuses one too (exec.ErrDot).
func LookPath(bin, path string) (string, error) {
	for _, dir := range filepath.SplitList(path) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, bin)
		if fi, err := os.Stat(p); err == nil && fi.Mode().IsRegular() && fi.Mode()&0o111 != 0 {
			return p, nil
		}
	}

	return "", &exec.Error{Name: bin, Err: exec.ErrNotFound}
}

// Refused tells that nobody listens at the address of a dial. Another failure
// of one — no permission for the network, no descriptor or port left — says
// nothing of who is there.
func Refused(err error) bool { return errors.Is(err, syscall.ECONNREFUSED) }
