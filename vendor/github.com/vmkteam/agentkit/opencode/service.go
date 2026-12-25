package opencode

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/parse"
	"github.com/vmkteam/agentkit/internal/proc"
)

const (
	// serviceFile is the file of the service of the release channel latest,
	// the channel of the released builds; another channel names it
	// service-<channel>.json.
	serviceFile = "service.json"
	// serviceWait bounds a start: the first one in a fresh state directory
	// migrates the database.
	serviceWait = 30 * time.Second
	// probeTimeout bounds the call that tells a live service: it answers in
	// milliseconds, and a hung one is no service to talk to.
	probeTimeout = 3 * time.Second
	serviceTick  = 50 * time.Millisecond // how often a wait looks for the service
	serviceTail  = 500                   // bytes of the output of a start that failed
	// serviceLock, next to the file of the service, makes the starts of the
	// consumers of agentkit take turns.
	serviceLock = "agentkit-service.lock"
)

var (
	// ErrNoService is no service where its file says: no file, or the file of
	// a service that was killed and did not remove it.
	ErrNoService = errors.New("opencode: no service")
	// ErrServiceBusy is a service that is starting or stopping: it takes no
	// calls yet, or no more. StartService waits it out.
	ErrServiceBusy = errors.New("opencode: the service is starting or stopping")
)

var (
	// errExited is a service that ended during its start with no error to tell.
	errExited = errors.New("exited")
	// errGone and errForeign are of the process a file of a service names.
	errGone    = errors.New("no such process")
	errForeign = errors.New("its process takes no signal from this one")
)

// ServiceOptions tune a service StartService starts; the zero value is the
// defaults.
type ServiceOptions struct {
	// Port is the port of a service started; 0 leaves it to opencode: 49374,
	// the port of the channel latest. A service that answers is returned on
	// whatever port it is.
	Port int
}

// ServiceError is a service that did not start: how it ended, or the context
// of the wait, and the tail of its output.
type ServiceError struct {
	Output string
	Err    error
}

func (e *ServiceError) Error() string {
	msg := "opencode: the service did not start"
	if e.Err != nil {
		msg += ": " + e.Err.Error()
	}
	if e.Output != "" {
		msg += ": " + e.Output
	}

	return msg
}

func (e *ServiceError) Unwrap() error { return e.Err }

// ServiceFile is the file in which the service of the environment env —
// KEY=VALUE, nil for the environment of this process — keeps its address,
// password and pid: opencode/service.json under XDG_STATE_HOME, or under
// ~/.local/state without one. A service started in another environment is in
// another file and is another service.
func ServiceFile(env []string) (string, error) {
	state, err := xdgDir(env, "XDG_STATE_HOME", filepath.Join(".local", "state"))
	if err != nil {
		return "", err
	}

	return filepath.Join(state, "opencode", serviceFile), nil
}

// xdgDir is the directory of the XDG variable key in env, nil for this
// process's, or the directory under home it stands for without one.
func xdgDir(env []string, key, underHome string) (string, error) {
	dir, err := proc.Dir(env, key, underHome)
	if err != nil {
		return "", fmt.Errorf("opencode: %w", err)
	}

	return dir, nil
}

// FindService is the service of the environment env, nil for this process's,
// as long as it answers to the password of its file; ErrNoService for no
// file, a process of the file that is gone or another user's, nobody at its
// address or another server there. The process is looked at before the
// password is sent; on Windows it is not, and a server that took the port of
// a killed service gets the password. A service that starts or stops is
// ErrServiceBusy. One that answers with an error, or does not answer in time,
// is that error: a start would replace it.
func FindService(ctx context.Context, env []string) (Endpoint, error) {
	svc, err := ServiceFile(env)
	if err != nil {
		return Endpoint{}, err
	}

	return findService(ctx, svc)
}

// StartService returns the service of the environment env, and starts one
// unless one answers: opencode serve --service replaces a running service,
// with its turns, and a service is shared — the TUI of the user, the clients
// of agentkit. The service started lives on after the call and after this
// process, in a session of its own, with env — KEY=VALUE, nil for the
// environment of this process — as its own: the PATH, the keys and the proxy
// of the commands of its sessions, and OPENCODE_PASSWORD, without which it
// makes a password of its own. Its directory, of a session made without a
// Location, is the user's home: opencode goes there by itself. Its telemetry
// and config are as the config of the user says.
//
// The starts of agentkit take turns under a lock in the state directory: the
// second one finds the service of the first. A start of another program, the
// TUI, does not take the lock, and on Windows there is none: two starts at
// once may take the place of each other there. A service that is starting or
// stopping, whoever started it, is waited for.
//
// A service of another version is used as it is: Endpoint.Version tells it.
// The TUI of 2.5.1 replaces such a service with its own, on the port of its
// settings, not on the old one; opencode run without --standalone does not
// check the version.
func StartService(ctx context.Context, env []string, o ServiceOptions) (Endpoint, error) {
	if env == nil {
		env = os.Environ()
	}
	svc, err := ServiceFile(env)
	if err != nil {
		return Endpoint{}, err
	}
	// The first look is without the lock: a service that answers needs no
	// file of agentkit in the state directory.
	if ep, ferr := settledService(ctx, svc); !errors.Is(ferr, ErrNoService) {
		return ep, ferr
	}
	dir := filepath.Dir(svc)
	if err = os.MkdirAll(dir, 0o700); err != nil { //nolint:gosec // the state directory of the user, by the environment
		return Endpoint{}, fmt.Errorf("opencode: %w", err)
	}
	unlock, err := file.Lock(ctx, filepath.Join(dir, serviceLock))
	if err != nil {
		return Endpoint{}, fmt.Errorf("opencode: the lock of the start: %w", err)
	}
	defer unlock()
	if ep, ferr := settledService(ctx, svc); !errors.Is(ferr, ErrNoService) { // started while this one waited
		return ep, ferr
	}

	return startService(ctx, env, svc, o)
}

// startService starts the service of the file svc and waits for it.
func startService(ctx context.Context, env []string, svc string, o ServiceOptions) (Endpoint, error) {
	dir := filepath.Dir(svc)
	bin, err := proc.Find(env, Bin)
	if err != nil {
		return Endpoint{}, fmt.Errorf("opencode: %w", err)
	}
	// The output goes to a file, not to a pipe: the service would break on
	// writing to a pipe nobody reads after the start. It writes a line there,
	// the logs go to its own files; the file is removed after the start, and
	// the service keeps writing into it unseen.
	out, err := os.CreateTemp("", "agentkit-opencode-service-*")
	if err != nil {
		return Endpoint{}, fmt.Errorf("opencode: %w", err)
	}
	defer func() {
		_ = out.Close()
		_ = os.Remove(out.Name())
	}()

	args := []string{"serve", "--service"}
	if o.Port > 0 {
		args = append(args, "--port", strconv.Itoa(o.Port))
	}
	// Not CommandContext: the context is of the start, the service outlives it.
	cmd := exec.Command(bin, args...) //nolint:gosec,noctx // the binary of opencode from the PATH of env
	cmd.Env, cmd.Dir, cmd.Stdout, cmd.Stderr = env, dir, out, out
	proc.Detach(cmd)
	if err = cmd.Start(); err != nil {
		return Endpoint{}, fmt.Errorf("opencode: %w", err)
	}
	// Wait reaps the service whenever it ends, then closes ended; the
	// goroutine ends with the service.
	ended := make(chan struct{})
	var waitErr error
	go func() {
		waitErr = cmd.Wait()
		close(ended)
	}()

	ep, err := waitService(ctx, svc, ended)
	switch {
	case err == nil:
		return ep, nil
	case errors.Is(err, errExited):
		// The one that did not know of a service of another program, still
		// starting, gives way to it.
		if ep, ferr := settledService(ctx, svc); ferr == nil {
			return ep, nil
		}
		err = cmp.Or(waitErr, err) // read after ended is closed
	default:
		stopService(cmd, ended)
	}
	tail := proc.NewTail(serviceTail)
	if info, serr := out.Stat(); serr == nil { // a section, no Seek: the offset is the service's too
		_, _ = io.Copy(tail, io.NewSectionReader(out, max(0, info.Size()-serviceTail), serviceTail))
	}

	return Endpoint{}, &ServiceError{Output: tail.String(), Err: err}
}

// stopService stops a service whose start was given up, as a cancelled
// command is stopped: SIGTERM to its group, SIGKILL if it outlives
// proc.WaitDelay. A service left running would hold the port, and it may yet
// write its file.
func stopService(cmd *exec.Cmd, ended <-chan struct{}) {
	_ = proc.Stop(cmd)
	t := time.NewTimer(proc.WaitDelay)
	defer t.Stop()
	select {
	case <-ended:
	case <-t.C:
		_ = proc.Kill(cmd)
	}
}

// settledService is findService once the service is neither starting nor
// stopping, as the client of opencode itself waits for it: serve --service
// over such a one would end at once, or take its place.
func settledService(ctx context.Context, svc string) (Endpoint, error) {
	ctx, cancel := context.WithTimeout(ctx, serviceWait)
	defer cancel()

	tick := time.NewTicker(serviceTick)
	defer tick.Stop()
	for {
		ep, err := findService(ctx, svc)
		if !errors.Is(err, ErrServiceBusy) {
			return ep, err
		}
		select {
		case <-ctx.Done():
			return Endpoint{}, fmt.Errorf("%w: %w", err, ctx.Err())
		case <-tick.C:
		}
	}
}

// waitService waits until the service of the file svc answers, the process
// ends — errExited — or the wait runs out. Until the new service writes the
// file, it may be the file of a killed one: nobody answers there, or the new
// service does, on the same port, and refuses the old password. No failure
// ends the wait; the last one goes into the error of a wait run out.
func waitService(ctx context.Context, svc string, ended <-chan struct{}) (Endpoint, error) {
	ctx, cancel := context.WithTimeout(ctx, serviceWait)
	defer cancel()

	tick := time.NewTicker(serviceTick)
	defer tick.Stop()
	var last error
	for {
		ep, err := findService(ctx, svc)
		if err == nil {
			return ep, nil
		}
		if ctx.Err() == nil {
			last = err
		}
		select {
		case <-ended:
			return Endpoint{}, errExited
		case <-ctx.Done():
			if last == nil {
				return Endpoint{}, ctx.Err()
			}

			return Endpoint{}, fmt.Errorf("%w: %w", ctx.Err(), last)
		case <-tick.C:
		}
	}
}

// findService reads the file svc and asks the service there for its info.
//
// Only what tells for sure that no service is there is ErrNoService: no file,
// nobody listening, an answer of another server. A service that refuses the
// password, answers with an error or does not answer in time is a service a
// start would replace, with the turns of its sessions.
//
// The pid of the file is asked first, before the password goes anywhere: the
// port is always the same, and once the service was killed anyone on the
// machine may listen there. A pid that another process of the user has by now
// leaves that chance.
func findService(ctx context.Context, svc string) (Endpoint, error) {
	if err := ctx.Err(); err != nil {
		return Endpoint{}, err
	}
	data, err := file.ReadExisting(svc)
	if errors.Is(err, fs.ErrNotExist) {
		return Endpoint{}, fmt.Errorf("%w: %w", ErrNoService, err)
	} else if err != nil {
		return Endpoint{}, fmt.Errorf("opencode: %w", err)
	}
	var ep Endpoint
	if err = json.Unmarshal(data, &ep); err != nil { // a file being written, too
		return Endpoint{}, fmt.Errorf("%w: %s: %w", ErrNoService, svc, err)
	}
	if ep.URL == "" {
		return Endpoint{}, fmt.Errorf("%w: %s: no url", ErrNoService, svc)
	}
	if err = checkOwner(ep.PID); errors.Is(err, errForeign) {
		if err = listens(ctx, ep.URL); err != nil {
			return Endpoint{}, err
		}

		return Endpoint{}, fmt.Errorf("opencode: %s: somebody answers at %s, and whether it is the service of the file cannot be told: %w", svc, ep.URL, errForeign)
	} else if err != nil {
		return Endpoint{}, fmt.Errorf("%w: %s: its process %d: %w", ErrNoService, svc, ep.PID, err)
	}

	status, raw, err := NewClient(ep, ClientOptions{CallTimeout: probeTimeout}).send(ctx, http.MethodGet, infoPath, "", nil)
	switch {
	case err != nil && ctx.Err() == nil && proc.Refused(err):
		return Endpoint{}, fmt.Errorf("%w at %s: %w", ErrNoService, ep.URL, err)
	case err != nil:
		return Endpoint{}, err
	}

	// A service that starts or stops says who it is, with 503; one whose
	// start failed, with 500. Of the other errors, those with a tag are of
	// opencode, and a 404 is of a release before the call.
	var info ServerInfo
	parse.Decode(raw, &info)
	is := info.Version != "" && info.PID == ep.PID
	switch {
	case is && status == http.StatusOK:
		ep.Version = info.Version

		return ep, nil
	case is && status == http.StatusServiceUnavailable:
		return Endpoint{}, fmt.Errorf("%w: %s", ErrServiceBusy, ep.URL)
	case is && status == http.StatusInternalServerError:
		return Endpoint{}, fmt.Errorf("opencode: the service at %s failed to start: its log says why", ep.URL)
	case status == http.StatusNotFound:
		return Endpoint{}, fmt.Errorf("opencode: the service at %s is of a release before %s: %w", ep.URL, MinVersion, responseError(status, raw))
	case status >= http.StatusBadRequest:
		var ae *APIError
		if err = responseError(status, raw); errors.As(err, &ae) && (ae.Tag != "" || status == http.StatusUnauthorized) {
			return Endpoint{}, err
		}
	}

	return Endpoint{}, fmt.Errorf("%w at %s: another server answers there: %d %s", ErrNoService, ep.URL, status, short(string(raw)))
}

// listens is ErrNoService when nobody listens at the address: asked without
// the password, which is not for whoever does.
func listens(ctx context.Context, address string) error {
	u, err := url.Parse(address)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrNoService, err)
	}
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()
	conn, err := new(net.Dialer).DialContext(ctx, "tcp", u.Host)
	switch {
	case err == nil:
		return conn.Close()
	case proc.Refused(err):
		return fmt.Errorf("%w at %s: %w", ErrNoService, address, err)
	}

	return fmt.Errorf("opencode: the service at %s: %w", address, err)
}
