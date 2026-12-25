package agentkit

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	"github.com/vmkteam/agentkit/claude"
	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/parse"
	"github.com/vmkteam/agentkit/internal/proc"
	"github.com/vmkteam/agentkit/opencode"
)

// InstallState is how a harness is installed where it runs.
type InstallState string

const (
	// Tested is a release this module has read the outputs of, or one between
	// the oldest it reads and that.
	Tested InstallState = "tested"
	// Untested is newer than the newest release with recorded outputs: it may
	// have changed a flag or a field this module reads. A harness patches
	// daily, and the whole version is compared, so this is common and no
	// refusal — a reason to run the live tests.
	Untested InstallState = "untested"
	// Outdated is older than the oldest release this module reads right.
	Outdated InstallState = "outdated"
	// Missing is no harness: not found, or no version from it.
	Missing InstallState = "missing"
)

// Install is a harness as found where an Executor runs it.
type Install struct {
	Harness Harness
	// Path is where the binary is on this machine: for Host only, looked up
	// in the PATH of its environment; empty for other places.
	Path    string
	Version string
	State   InstallState
	// Err is why the version is not known when Missing: the binary was not
	// found, failed, or printed no version — or the place could not run it at
	// all: Docker says so with exit 125, the daemon or the image failing.
	Err error
	// Hint is how to install the harness or update it, when it is not found
	// or Outdated: a command for a person to run, not one Check runs. A
	// harness that fails or the place that cannot run it has none: installing
	// would not help.
	Hint string
}

// harnessInfo is what Check needs of a harness package.
type harnessInfo struct {
	bin, min, tested, hint string
	parse                  func(string) (string, error)
	efforts                func() []string
}

func infoOf(h Harness) (harnessInfo, bool) {
	switch h {
	case Claude:
		return harnessInfo{claude.Bin, claude.MinVersion, claude.TestedVersion, claude.InstallHint, claude.ParseVersion, claude.Efforts}, true
	case Codex:
		return harnessInfo{codex.Bin, codex.MinVersion, codex.TestedVersion, codex.InstallHint, codex.ParseVersion, codex.Efforts}, true
	case Opencode:
		return harnessInfo{opencode.Bin, opencode.MinVersion, opencode.TestedVersion, opencode.InstallHint, opencode.ParseVersion, opencode.Efforts}, true
	}

	return harnessInfo{}, false
}

// Check runs the harness's --version where ex runs it — a container has a
// release of its own — and tells where that release stands against the ones
// this module knows. A nil ex is Host{}.
func Check(ctx context.Context, h Harness, ex Executor) Install {
	in := Install{Harness: h, State: Missing}
	hi, ok := infoOf(h)
	if !ok {
		in.Err = fmt.Errorf("agentkit: unknown harness %q", h)

		return in
	}
	if ex == nil {
		ex = Host{}
	}
	if host, ok := hostOf(ex); ok {
		in.Path, _ = proc.Find(host.environ(Cmd{}), hi.bin)
	}

	in.Version, in.Err = installed(ctx, hi, ex)
	in.State = hi.state(in.Version)
	if in.State == Outdated || notFound(in.Err) {
		in.Hint = hi.hint
	}

	return in
}

// notFound tells a run of a binary that is not there: not in the PATH here,
// or exit 127, as a shell and a container say it.
func notFound(err error) bool {
	var ee *ExitError

	return errors.Is(err, exec.ErrNotFound) || errors.As(err, &ee) && ee.Code == 127
}

// installed is the release of the harness where ex runs it.
func installed(ctx context.Context, hi harnessInfo, ex Executor) (string, error) {
	var out proc.Output
	if err := ex.Exec(ctx, Cmd{Bin: hi.bin, Args: []string{"--version"}}, &out); err != nil {
		return "", err
	}

	return hi.parse(out.String())
}

// state is where release v stands against the releases the package knows.
func (hi harnessInfo) state(v string) InstallState {
	switch {
	case v == "":
		return Missing
	case parse.CompareVersions(v, hi.min) < 0:
		return Outdated
	case parse.CompareVersions(v, hi.tested) > 0:
		return Untested
	}

	return Tested
}

// StateOf is where a release of a harness got some other way than Check
// stands: the AppServerVersion of a running Codex daemon (codex.Daemon) — it
// updates itself apart from the CLI unless its config turns that off. v is
// the bare version, 2.5.1 or v2.5.1; Missing for another string or a harness
// not known.
func StateOf(h Harness, v string) InstallState {
	hi, ok := infoOf(h)
	if !ok || !bareVersion.MatchString(v) {
		return Missing
	}

	return hi.state(strings.TrimPrefix(v, "v"))
}

// bareVersion is a version alone, as StateOf takes it.
var bareVersion = regexp.MustCompile(`^v?\d+\.\d+\.\d+$`)

// Efforts are the effort levels of the tested release of a harness; nil for
// a harness not known. Run does not refuse an effort not in them: a newer
// release may know more, and its own refusal is a BadRequest.
func Efforts(h Harness) []string {
	if hi, ok := infoOf(h); ok {
		return hi.efforts()
	}

	return nil
}
