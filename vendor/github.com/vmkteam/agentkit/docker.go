package agentkit

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/vmkteam/agentkit/codex"
	"github.com/vmkteam/agentkit/internal/proc"
)

// Docker runs a harness process in a container of its own, removed after the
// run: the container is the boundary of what the agent can reach. The image,
// its network and other containers of the task — a database, a browser — are
// the caller's; Docker knows how to start a harness in one. Codex runs without
// the seccomp profile of docker, under which its own sandbox does not start.
type Docker struct {
	Image   string
	Network string // empty is the default network of docker
	// User is uid:gid: files the agent writes in the working directory stay
	// the host user's. Claude Code refuses to bypass permissions as root.
	User string
	// Agents is a volume of harness binaries, mounted read-only at /agents: a
	// Cmd.Bin without a path runs as /agents/<bin>. Empty is the binaries of
	// the image, on its PATH. EnsureAgents fills it from an image.
	Agents string
	// Home is a host path or a volume mounted as the agent's HOME, writable:
	// the sessions, caches and logs of the harness. What an agent leaves there
	// — a config, a plugin — the next run with the same Home loads: agents
	// that must not reach each other have a Home each.
	Home string
	// Mounts are "src:dst[:ro]", mounted after Home: a login file read-only
	// over the writable HOME.
	Mounts []string
	// Volumes are "volume:path": caches of dependencies.
	Volumes []string
}

const (
	dockerBin  = "docker"
	dockerWork = "/work"
	dockerHome = "/home/agent"
)

// ErrContainerCleanup is in the error of a cancelled run whose container could
// not be confirmed gone: the daemon does not answer, or the container does not
// go. The error names it; look at it before the working directory is used again.
// A container that only read the model's name after the run is not told of.
var ErrContainerCleanup = errors.New("agentkit: docker: container removal unconfirmed")

// dockerStop is how long a cancelled container gets between SIGTERM and
// SIGKILL: the grace of Host, for the harness to finish its transcript.
var dockerStop = strconv.Itoa(int(proc.WaitDelay.Seconds()))

// Exec runs c in a new container. Cmd.Dir is mounted as /work and is the
// working directory; without one the image's own is. The variables of Cmd.Env
// go as -e KEY without a value, which docker takes from the environment of its
// client: no secret is in the arguments of docker run, which anyone on the
// machine can list. The variables the client itself reads — PATH, HOME,
// DOCKER_HOST — go there with their values, and DOCKER_CUSTOM_HEADERS, which is
// both the client's and a secret, is an error. Of the host environment only the
// time zone goes in besides. A done ctx stops the container by name, and Exec
// returns once it is gone, or with ErrContainerCleanup: without a name a cancel
// would stop the client and leave the container running.
func (d Docker) Exec(ctx context.Context, c Cmd, stdout io.Writer) error {
	if d.Image == "" {
		return errors.New("agentkit: docker: no image")
	}
	if err := ctx.Err(); err != nil { // no container to start, none to stop
		return fmt.Errorf("%s: %w", dockerBin, err)
	}
	name := containerName()
	args, clientEnv, err := d.args(name, c)
	if err != nil {
		return err
	}

	return runContainer(ctx, name, d.Image, Cmd{Bin: dockerBin, Args: args, Env: clientEnv, Stdin: c.Stdin}, stdout)
}

func containerName() string { return "agentkit-" + strings.ToLower(rand.Text()) }

// runContainer runs c, a docker run of image with --rm and --name name, and
// leaves no container behind when ctx is done.
//
// The client is not stopped with ctx, as a process of Host is: one gone in the
// middle of its request leaves the daemon creating a container — for seconds,
// when volumes are filled from the image — that nobody waits for, starts or
// removes. So the container is stopped, and the client ends with it. The price
// is a harness that starts after the cancel, for the moment until it is stopped.
func runContainer(ctx context.Context, name, image string, c Cmd, stdout io.Writer) error {
	client, leave := context.WithCancel(context.WithoutCancel(ctx))
	defer leave()
	ended := make(chan struct{})
	exited := sync.OnceFunc(func() { close(ended) })
	var cancelled bool // a cancel reached the run: read after stopped
	stopped := make(chan error, 1)
	stop := context.AfterFunc(ctx, func() {
		select {
		case <-ended: // by itself, and its output is still being read
			stopped <- nil
		default:
			cancelled = true
			stopped <- stopContainer(name, image, ended, leave)
		}
	})
	// The client runs on this host: its process group, its exit code, the tail
	// of its stderr. -i makes it pass stdin, and --init makes the harness get
	// the signals.
	err := Host{}.exec(client, c, stdout, exited)
	exited() // one that did not start too
	if stop() {
		return err
	}
	cleanup := <-stopped
	if !cancelled {
		return err
	}
	// Of the end of the client only its exit says something: the rest is of
	// leaving it.
	var ee *ExitError
	if errors.As(err, &ee) {
		err = fmt.Errorf("%s: %w: %w", dockerBin, ctx.Err(), ee)
	} else {
		err = fmt.Errorf("%s: %w", dockerBin, ctx.Err())
	}
	if cleanup != nil {
		return errors.Join(err, cleanupError(name, cleanup))
	}

	return err
}

// cleanupError is ErrContainerCleanup of the container name. Its cause is in
// words, not wrapped: the deadline of the cleanup in the chain would make a
// Timeout of the caller's cancel in ReasonOf.
func cleanupError(name string, cause error) error {
	return fmt.Errorf("%w: %s: %s", ErrContainerCleanup, name, cause.Error())
}

// clientKeys configure the docker client itself — where docker is, its
// config and context, the daemon it talks to: such a variable of the run goes
// to the container with its value in the arguments, and the client keeps its
// own. None of them is a secret; one the client reads that is — a login in
// DOCKER_AUTH_CONFIG — is not here, and goes to the client too.
var clientKeys = []string{
	"PATH", "HOME", "DOCKER_HOST", "DOCKER_CONTEXT", "DOCKER_CONFIG", "DOCKER_CERT_PATH", "DOCKER_TLS",
	"DOCKER_TLS_VERIFY", "DOCKER_API_VERSION", "DOCKER_DEFAULT_PLATFORM", "DOCKER_CONTENT_TRUST",
	"DOCKER_CONTENT_TRUST_SERVER", "DOCKER_HIDE_LEGACY_COMMANDS",
}

// customHeaders is the variable with headers of the client's requests to the
// daemon, a token among them. There is no way to pass it on: with its value it
// is a secret in the arguments, and by its name alone the client takes the
// headers for its own.
const customHeaders = "DOCKER_CUSTOM_HEADERS"

// args are the arguments of docker run for c, and the variables the client
// gets over its own environment: the values of the -e KEY without one.
func (d Docker) args(name string, c Cmd) (args, clientEnv []string, err error) {
	args = []string{"run", "--rm", "-i", "--init", "--name", name}
	if d.User != "" {
		args = append(args, "--user", d.User)
	}
	if filepath.Base(c.Bin) == codex.Bin {
		// Its sandbox, bubblewrap, cannot create a user namespace under the
		// default seccomp profile; the container is the boundary instead.
		args = append(args, "--security-opt", "seccomp=unconfined")
	}
	if c.Dir != "" {
		dir, err := filepath.Abs(c.Dir)
		if err != nil {
			return nil, nil, fmt.Errorf("agentkit: docker: %w", err)
		}
		// --mount, not -v: a colon in the path would split -v. The source is
		// a CSV field in quotes, which takes a comma too.
		src := `"source=` + strings.ReplaceAll(dir, `"`, `""`) + `"`
		args = append(args, "--mount", "type=bind,"+src+",target="+dockerWork, "-w", dockerWork)
	}
	if d.Agents != "" {
		args = append(args, "-v", d.Agents+":/agents:ro")
	}
	// Home before Mounts: docker mounts from parent to child, and a file
	// mounted read-only into HOME must lie over the writable HOME.
	if d.Home != "" {
		args = append(args, "-v", d.Home+":"+dockerHome, "-e", "HOME="+dockerHome)
	}
	for _, m := range d.Mounts {
		args = append(args, "-v", m)
	}
	for _, v := range d.Volumes {
		args = append(args, "-v", v)
	}
	if d.Network != "" {
		args = append(args, "--network", d.Network)
	}
	var keys []string
	for _, kv := range c.Env {
		k, _, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			continue
		}
		if k == customHeaders {
			return nil, nil, errors.New("agentkit: docker: " + customHeaders + " cannot be passed to a container")
		}
		if slices.Contains(clientKeys, k) {
			args = append(args, "-e", kv)

			continue
		}
		clientEnv = append(clientEnv, kv)
		if !slices.Contains(keys, k) {
			keys = append(keys, k)
			args = append(args, "-e", k)
		}
	}
	// A harness prints the time a limit lifts in the zone of its machine:
	// the host's, for the reader of the message.
	if tz := hostZone(); tz != "" && !slices.Contains(keys, "TZ") {
		args = append(args, "-e", "TZ="+tz)
	}

	bin := c.Bin
	if d.Agents != "" && !strings.Contains(bin, "/") {
		bin = "/agents/" + bin
	}

	return append(append(args, d.Image, bin), c.Args...), clientEnv, nil
}

// dockerTries is how many times in a row docker gives an answer that may be a
// mistake — an error, nothing there yet — before it is taken for the truth.
const dockerTries = 5

// stopContainer stops the container name of image and returns once it is gone;
// ended is closed when the client of the run has, and leave ends it. The
// context is of its own: the run's is done by now.
//
// docker stop gives the harness its time to finish, and is not enough: to a
// container created and not started yet it answers with success and does
// nothing, and --rm removes only one that ran. So what is still there is
// removed by force. docker is asked what is there, rather than its errors read:
// their words are of a release. Nothing there counts once the client has ended,
// or the container was seen: until then it may still be created.
func stopContainer(name, image string, ended <-chan struct{}, leave func()) (err error) {
	ctx, cancel := context.WithTimeout(context.Background(), proc.WaitDelay+10*time.Second)
	defer cancel()
	defer func() {
		if err != nil {
			leave()
		} else { // it ends with its container, the last output passed on
			time.AfterFunc(proc.WaitDelay, leave)
		}
	}()

	var stopErr, rmErr error
	var seen, left bool
	var failed, absent, empty int // in a row
	for {
		gone := false
		select {
		case <-ended: // looked at first: nothing is created after it
			gone = true
		default:
		}
		var id proc.Output
		lsErr := docker(ctx, &id, "container", "ls", "--all", "--quiet", "--filter", "name="+name)
		if lsErr == nil {
			failed = 0
		} else if failed++; failed == dockerTries {
			return errors.Join(stopErr, rmErr, lsErr)
		}
		switch {
		case lsErr != nil || id.String() != "":
			seen = seen || lsErr == nil
			// -t is the name of the flag on every release: --time became
			// --timeout. The anonymous volumes go with the container, as with
			// --rm.
			stopErr = docker(ctx, io.Discard, "stop", "-t", dockerStop, name)
			rmErr = docker(ctx, io.Discard, "rm", "--force", "--volumes", name)
		case seen, gone && !left, empty == dockerTries:
			return nil
		case gone:
			empty++ // it was ended here: maybe in the middle of its request
		case docker(ctx, io.Discard, "image", "inspect", image) == nil:
			absent = 0 // the client is about to have its container
		default:
			// Still pulling the image, for minutes, and has asked for no
			// container.
			if absent++; absent == 2 {
				left = true
				leave()
			}
		}
		if !dockerPause(ctx) {
			return errors.Join(stopErr, rmErr, ctx.Err())
		}
	}
}

func docker(ctx context.Context, stdout io.Writer, args ...string) error {
	return Host{}.Exec(ctx, Cmd{Bin: dockerBin, Args: args}, stdout)
}

// dockerPause waits before docker is asked again; false once ctx is done.
func dockerPause(ctx context.Context) bool {
	select {
	case <-ctx.Done():
		return false
	case <-time.After(100 * time.Millisecond):
		return true
	}
}

// hostZone is the name of the zone of this process — Europe/Moscow: TZ, as
// time.Local takes it, else the link of /etc/localtime; empty when that is not
// a link into a zoneinfo tree.
func hostZone() string {
	if tz, ok := os.LookupEnv("TZ"); ok {
		return cmp.Or(strings.TrimPrefix(tz, ":"), "UTC") // an empty TZ is UTC
	}
	target, err := os.Readlink("/etc/localtime")
	if err != nil {
		return ""
	}
	_, zone, ok := strings.Cut(filepath.ToSlash(target), "zoneinfo/")
	if !ok {
		return ""
	}

	return zone
}

// agentsMarker is the file in a volume of agents that holds the ID of the
// image it was filled from.
const agentsMarker = ".agentkit-image"

// volumeName is a name of a docker volume: a path is not one.
var volumeName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

// EnsureAgents fills the volume with the binaries of harnesses from /agents of
// the image, unless the volume was filled from this very image: its marker
// holds the image's ID. A rebuilt image has a new ID, and the volume is
// emptied and filled again — so call it when the service starts, not while
// runs use the volume. The image must be on this machine (it is not pulled)
// and have a shell and cp; it fills as root, whatever its user.
func EnsureAgents(ctx context.Context, volume, image string) error {
	if !volumeName.MatchString(volume) {
		// A path would be bound and emptied: the volume is wiped before a fill.
		return fmt.Errorf("agentkit: ensure agents: %q is not a volume name", volume)
	}
	var id proc.Output
	inspect := Cmd{Bin: dockerBin, Args: []string{"image", "inspect", "--format", "{{.Id}}", image}}
	if err := (Host{}).Exec(ctx, inspect, &id); err != nil {
		return fmt.Errorf("agentkit: ensure agents: %w", err)
	}

	// One container reads the marker and fills the volume if it is not this
	// image's; the ID goes in as an argument of sh, not into the script. The
	// marker is written last: a fill cut short is filled again.
	script := `[ "$(cat /dst/` + agentsMarker + ` 2>/dev/null)" = "$1" ] && exit 0
find /dst -mindepth 1 -delete && cp -a /agents/. /dst/ && printf '%s\n' "$1" > /dst/` + agentsMarker
	name := containerName()
	fill := Cmd{Bin: dockerBin, Args: []string{"run", "--rm", "--init", "--name", name, "--user", "0:0", "--entrypoint", "sh",
		"--mount", "type=volume,source=" + volume + ",target=/dst", image,
		"-c", script, "sh", strings.TrimSpace(id.String())}}
	if err := runContainer(ctx, name, image, fill, io.Discard); err != nil {
		return fmt.Errorf("agentkit: ensure agents: fill %s: %w", volume, err)
	}

	return nil
}
