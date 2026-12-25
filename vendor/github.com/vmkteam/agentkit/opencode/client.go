package opencode

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/vmkteam/agentkit/internal/parse"
)

const (
	// basicUser is the user of the Basic login of a service; the password is
	// the service's own.
	basicUser = "opencode"
	// directoryHeader names the project directory of a call: the models, the
	// MCP servers and the requests of a directory are its own. The service
	// decodes it as a part of a URL: a directory goes escaped, or a non-ASCII
	// name and a % in it would name another.
	directoryHeader = "X-Opencode-Directory"
	// maxBody bounds an answer: the history of a session can be large.
	maxBody = 16 << 20
	// maxError bounds the answer of an error: its text, a page at worst.
	maxError = 4 << 10
	// maxEvent bounds one event of the stream: a text of the model whole.
	maxEvent = 8 << 20
)

// Endpoint is where a service is and how to log in: what its service.json
// says.
type Endpoint struct {
	URL      string `json:"url"`
	Password string `json:"password"`
	PID      int    `json:"pid,omitempty"`
	Version  string `json:"version,omitempty"`
}

// String is the endpoint without its password, for a log. A struct of the
// caller that holds an Endpoint is printed field by field, and as JSON the
// password is there: that is the form of service.json.
func (e Endpoint) String() string {
	return fmt.Sprintf("%s (pid %d, %s)", e.URL, e.PID, e.Version)
}

// GoString is String: %#v prints no password either.
func (e Endpoint) GoString() string { return e.String() }

// LogValue is String for slog, whose JSON handler would write the password.
func (e Endpoint) LogValue() slog.Value { return slog.StringValue(e.String()) }

// ClientOptions tune a Client; the zero value is the defaults.
type ClientOptions struct {
	// HTTP is the client of the calls and the stream: http.DefaultClient if
	// nil. Its Timeout would cut the stream too; the calls have their own.
	HTTP *http.Client
	// CallTimeout bounds a call: 10 s by default, the service answers in
	// milliseconds.
	CallTimeout time.Duration
	// Silence is how long the stream may stay silent before it counts as
	// dropped: 45 s by default, three heartbeats of the service.
	Silence time.Duration
}

// Client calls the HTTP API v2 of a service of opencode. It keeps no state
// but the endpoint: it is safe for concurrent use.
type Client struct {
	url string
	// login signs a request with the password of the service: a function, so
	// that no print of a Client, or of a struct with one, tells the password.
	login func(*http.Request)
	o     ClientOptions
}

// NewClient is a client of the service at ep.
func NewClient(ep Endpoint, o ClientOptions) *Client {
	if o.HTTP == nil {
		o.HTTP = http.DefaultClient
	}
	if o.CallTimeout <= 0 {
		o.CallTimeout = 10 * time.Second
	}
	if o.Silence <= 0 {
		o.Silence = 45 * time.Second
	}

	return &Client{
		url:   strings.TrimRight(ep.URL, "/"),
		login: func(r *http.Request) { r.SetBasicAuth(basicUser, ep.Password) },
		o:     o,
	}
}

// APIError is an answer of the service with an error: its HTTP status, the
// tag of the error and its text.
type APIError struct {
	Status  int
	Tag     string // "SessionNotFoundError", "PermissionNotFoundError", …
	Message string
}

func (e *APIError) Error() string {
	if e.Tag != "" {
		return fmt.Sprintf("opencode: %s: %s (%d)", e.Tag, e.Message, e.Status)
	}

	return fmt.Sprintf("opencode: %s (%d)", e.Message, e.Status)
}

// IsNotFound tells that the session or the request is not there: a request
// for permission someone answered first, a session deleted.
func IsNotFound(err error) bool {
	var e *APIError

	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

// ErrStreamSilent is a stream of events that stayed silent longer than
// ClientOptions.Silence: the service hangs, or the connection is gone.
var ErrStreamSilent = errors.New("opencode: the stream of events went silent")

const infoPath = "/api/info"

// Info is the version and the process of the service.
func (c *Client) Info(ctx context.Context) (ServerInfo, error) {
	var out ServerInfo
	err := c.call(ctx, http.MethodGet, infoPath, "", nil, &out)

	return out, err
}

// CreateSession creates a session, or returns the one with the same ID.
func (c *Client) CreateSession(ctx context.Context, in SessionCreate) (Session, error) {
	var out Session
	err := c.call(ctx, http.MethodPost, "/api/session", "", in, data(&out))

	return out, err
}

// Session is the session id.
func (c *Client) Session(ctx context.Context, id string) (Session, error) {
	var out Session
	err := c.call(ctx, http.MethodGet, sessionPath(id), "", nil, data(&out))

	return out, err
}

// UpdateSession changes the session id: what in leaves nil stays.
func (c *Client) UpdateSession(ctx context.Context, id string, in SessionUpdate) error {
	return c.call(ctx, http.MethodPatch, sessionPath(id), "", in, nil)
}

// DeleteSession deletes the session id with its children.
func (c *Client) DeleteSession(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodDelete, sessionPath(id), "", nil, nil)
}

// ActiveSessions are the sessions with a turn under way, sorted; the rest
// are idle.
func (c *Client) ActiveSessions(ctx context.Context) ([]string, error) {
	var active map[string]json.RawMessage
	if err := c.call(ctx, http.MethodGet, "/api/session/active", "", nil, data(&active)); err != nil {
		return nil, err
	}

	return slices.Sorted(maps.Keys(active)), nil
}

// Prompt puts the input of a person in the session id: it starts a turn or
// joins the one under way.
func (c *Client) Prompt(ctx context.Context, id string, in Prompt) (InboxItem, error) {
	var out InboxItem
	err := c.call(ctx, http.MethodPost, sessionPath(id)+"/prompt", "", in, data(&out))

	return out, err
}

// Synthetic puts input that is not a person's in the session id.
func (c *Client) Synthetic(ctx context.Context, id string, in Synthetic) (InboxItem, error) {
	var out InboxItem
	err := c.call(ctx, http.MethodPost, sessionPath(id)+"/synthetic", "", in, data(&out))

	return out, err
}

// SwitchModel sets the model of the session id: its next step goes to m,
// and the stream tells NotifyModelSelected with the model before.
func (c *Client) SwitchModel(ctx context.Context, id string, m ModelRef) error {
	return c.call(ctx, http.MethodPost, sessionPath(id)+"/model", "", switchModel{Model: m}, nil)
}

// PutEnvironment sets the environment of the commands the model runs in the
// session id. It replaces the service's whole — none of the service's
// variables are left, nil or empty is none —, and opencode adds its own:
// OPENCODE, AGENT, AI_AGENT, OPENCODE_SESSION_ID, OPENCODE_TERMINAL. The
// command runs in the login shell of the user, which still reads the user's
// profile, and takes HOME from the system when vars has none (2.5.1): it is
// not a sandbox of the environment. Without PATH in vars the commands find
// no program but the shell's own.
func (c *Client) PutEnvironment(ctx context.Context, id string, vars map[string]string) error {
	if vars == nil {
		vars = map[string]string{} // the service wants an object
	}

	return c.call(ctx, http.MethodPut, sessionPath(id)+"/environment", "", environment{Variables: vars}, nil)
}

// Interrupt stops the turn of the session id; false — none was under way.
func (c *Client) Interrupt(ctx context.Context, id string) (bool, error) {
	var out interrupted
	err := c.call(ctx, http.MethodPost, sessionPath(id)+"/interrupt", "", nil, &out) // not in {data}

	return out.Interrupted, err
}

// MessagesOptions choose the page of Messages; the zero value is the newest
// messages of any type.
type MessagesOptions struct {
	// Cursor is the next of the page before, empty for the first one. It
	// keeps the order of the first page, and Oldest is not read with it; Type
	// is to be the same on every page.
	Cursor string
	// Limit is how many messages a page has at most, 1 to 200; zero is the
	// default of the service, 50. A page over the 16 MB a client reads is
	// ErrTooLarge: a smaller one goes past it.
	Limit int
	// Oldest starts from the oldest message, not from the newest.
	Oldest bool
	// Type gives the messages of one type: MessageUser, MessageIdle, …
	Type string
}

// Messages is a page of the history of the session id. next is the cursor of
// the following page: the last page with messages has one too, and the page
// after it is empty, with no next. An input still in the inbox is not there.
func (c *Client) Messages(ctx context.Context, id string, o MessagesOptions) (messages []Message, next string, err error) {
	path, query := sessionPath(id)+"/message", url.Values{}
	switch { // the service refuses a cursor with an order
	case o.Cursor != "":
		query.Set("cursor", o.Cursor)
	case o.Oldest:
		query.Set("order", "asc")
	}
	if o.Limit != 0 {
		query.Set("limit", strconv.Itoa(o.Limit))
	}
	if o.Type != "" {
		query.Set("type", o.Type)
	}
	if len(query) > 0 {
		path += "?" + query.Encode()
	}
	var page messagesPage
	if err := c.call(ctx, http.MethodGet, path, "", nil, &page); err != nil {
		return nil, "", err
	}
	if page.Data == nil { // not the empty page that ends the history
		return nil, "", fmt.Errorf("opencode: the messages of %s: %w", id, errNoData)
	}
	if page.Cursor.Next != nil {
		next = *page.Cursor.Next
	}

	return page.Data, next, nil
}

// PutInstruction sets the entry key of the instructions of the session id:
// the model sees it in every request as <context key="…">, and a
// compaction does not squeeze it. The route is experimental in 2.5.1.
func (c *Client) PutInstruction(ctx context.Context, id, key, value string) error {
	path := "/api/experimental/session/" + url.PathEscape(id) + "/instructions/entries/" + url.PathEscape(key)

	return c.call(ctx, http.MethodPut, path, "", instructionEntry{Value: value}, nil)
}

// PermissionRequests are the requests for permission waiting in the project
// directory dir.
func (c *Client) PermissionRequests(ctx context.Context, dir string) ([]PermissionRequest, error) {
	var out []PermissionRequest
	err := c.call(ctx, http.MethodGet, "/api/permission/request", dir, nil, data(&out))

	return out, err
}

// ReplyPermission answers the request requestID of the session sessionID.
// A request answered first, in the TUI or by another client, is IsNotFound.
func (c *Client) ReplyPermission(ctx context.Context, sessionID, requestID string, in PermissionReply) error {
	path := sessionPath(sessionID) + "/permission/" + url.PathEscape(requestID) + "/reply"

	return c.call(ctx, http.MethodPost, path, "", in, nil)
}

// Models are the models the service offers in the project directory dir,
// with the limits of their context. A directory the service has not loaded
// answers none at first, and the whole list a moment later (2.5.1): the
// service loads it in the background and tells no end of it.
func (c *Client) Models(ctx context.Context, dir string) ([]Model, error) {
	var out []Model
	err := c.call(ctx, http.MethodGet, "/api/model", dir, nil, data(&out))

	return out, err
}

// MCP are the MCP servers of the project directory dir and their state. A
// directory the service loads for this call, or after Reload, fills in the
// background: its first answer is empty, then the servers are MCPPending
// until they connect or fail — one that does not answer, until its timeout.
// The service tells no end of the load; WaitMCP waits for servers by name.
func (c *Client) MCP(ctx context.Context, dir string) ([]MCPServerState, error) {
	var out []MCPServerState
	err := c.call(ctx, http.MethodGet, "/api/mcp", dir, nil, data(&out))

	return out, err
}

// mcpPoll is how often WaitMCP asks for the servers.
const mcpPoll = 100 * time.Millisecond

// WaitMCP waits until each of the MCP servers names of the project
// directory dir is listed and not MCPPending, and gives the servers of dir
// then: a directory the service has not loaded answers empty at first (see
// MCP; live 2.5.1 fills it in about 0.1 s). It asks ten times a second until ctx
// is done; then it gives the last answer and an error that names the
// servers not settled. A call that fails otherwise ends the wait with its
// error and the last answer.
func (c *Client) WaitMCP(ctx context.Context, dir string, names ...string) ([]MCPServerState, error) {
	if len(names) == 0 {
		return nil, errors.New("opencode: WaitMCP: no servers to wait for")
	}
	var servers []MCPServerState
	for {
		got, err := c.MCP(ctx, dir)
		switch {
		case err == nil:
			servers = got
		case ctx.Err() == nil:
			return servers, err
		}
		// A call cut by ctx leaves the answer before it, and the select ends.
		waiting := unsettled(servers, names)
		if len(waiting) == 0 {
			return servers, nil
		}
		select {
		case <-ctx.Done():
			return servers, fmt.Errorf("opencode: the MCP servers %s of %s: %w", strings.Join(waiting, ", "), dir, context.Cause(ctx))
		case <-time.After(mcpPoll):
		}
	}
}

// unsettled are the names not among servers, or pending there.
func unsettled(servers []MCPServerState, names []string) []string {
	var out []string
	for _, name := range names {
		i := slices.IndexFunc(servers, func(s MCPServerState) bool { return s.Name == name })
		if i < 0 || servers[i].Status.Status == MCPPending {
			out = append(out, name)
		}
	}

	return out
}

// Skills are the skills of the project directory dir: of skills of one
// name, the one SkillDir tells wins. They are the ones the service has found
// so far: a directory it loads for this call, or after Reload, fills in the
// background, its first answers short, even empty, and the whole list a
// moment later; the service tells no end of it, only skill.updated events.
func (c *Client) Skills(ctx context.Context, dir string) ([]Skill, error) {
	var out []Skill
	err := c.call(ctx, http.MethodGet, "/api/skill", dir, nil, data(&out))

	return out, err
}

// Reload rebuilds every directory the service has loaded: the way to load a
// plugin written since — the service sets a changed one up again by itself,
// but takes no new one. What waits for a person is cancelled: a call waiting
// for a permission fails as aborted, and the turn goes on.
func (c *Client) Reload(ctx context.Context) error {
	return c.call(ctx, http.MethodPost, "/api/location/reload", "", nil, nil)
}

func sessionPath(id string) string { return "/api/session/" + url.PathEscape(id) }

// enveloped is an answer in {"data": …}, as most of the API answers: v is
// what the data is read into.
type enveloped struct{ v any }

// data reads the answer {"data": v}.
func data(v any) any { return enveloped{v} }

// call sends a call: the body as JSON, the answer into out, dir — the project
// directory of a call of a directory. An answer of a call with no out is
// skipped.
func (c *Client) call(ctx context.Context, method, path, dir string, in, out any) error {
	status, raw, err := c.send(ctx, method, path, dir, in)
	switch {
	case err != nil:
		return err
	case status >= http.StatusBadRequest:
		return responseError(status, raw)
	case out == nil:
		return nil
	}
	if err = readAnswer(raw, out); err != nil {
		return fmt.Errorf("opencode: %s %s: %w", method, path, err)
	}

	return nil
}

// errNoData is an answer of the service without what was asked for: taken for
// an empty one, a session created would have no id.
var errNoData = errors.New("an answer without data")

// readAnswer reads an answer into out, or its data into what data(v) names.
func readAnswer(raw []byte, out any) error {
	e, ok := out.(enveloped)
	if !ok {
		return parse.Read(raw, out)
	}
	var a struct {
		Data json.RawMessage `json:"data"`
	}
	if err := parse.Read(raw, &a); err != nil {
		return err
	}
	if len(a.Data) == 0 || string(a.Data) == "null" {
		return fmt.Errorf("%w: %s", errNoData, short(string(raw)))
	}

	return parse.Read(a.Data, e.v)
}

// send sends a call and reads its answer: the status and the body, of an
// error cut to maxError.
func (c *Client) send(ctx context.Context, method, path, dir string, in any) (int, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.o.CallTimeout)
	defer cancel()

	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, nil, fmt.Errorf("opencode: %s %s: %w", method, path, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := c.request(ctx, method, path, dir, body)
	if err != nil {
		return 0, nil, err
	}
	resp, err := c.o.HTTP.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("opencode: %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= http.StatusBadRequest {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxError)) // what came of it tells enough

		return resp.StatusCode, raw, nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	switch {
	case err != nil:
		return 0, nil, fmt.Errorf("opencode: %s %s: %w", method, path, err)
	case len(raw) > maxBody:
		return 0, nil, fmt.Errorf("opencode: %s %s: %w", method, path, ErrTooLarge)
	}

	return resp.StatusCode, raw, nil
}

// ErrTooLarge is an answer longer than a client reads, 16 MB, or an event
// longer than 8 MB.
var ErrTooLarge = errors.New("opencode: the answer is too large")

func (c *Client) request(ctx context.Context, method, path, dir string, body io.Reader) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.url+path, body)
	if err != nil {
		return nil, fmt.Errorf("opencode: %w", err)
	}
	c.login(req)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if dir != "" {
		req.Header.Set(directoryHeader, (&url.URL{Path: dir}).EscapedPath())
	}

	return req, nil
}

// responseError is the error of an answer: {_tag, message} of the service,
// or its text as is, cut.
func responseError(status int, raw []byte) error {
	var e struct {
		Tag     string `json:"_tag"`
		Message string `json:"message"`
	}
	if !parse.Object(raw, &e) || e.Message == "" {
		e.Message = short(strings.TrimSpace(string(raw)))
	}

	return &APIError{Status: status, Tag: e.Tag, Message: e.Message}
}

// Events reads the stream of events of the service: fn gets each event in
// order, on the goroutine of the call. It returns when the stream ends — a
// dropped connection, a restart of the service (io.ErrUnexpectedEOF),
// silence longer than ClientOptions.Silence (ErrStreamSilent), a service
// that does not answer at all included — or ctx is done: fn gets no event
// after a cancel. The time fn takes is not silence. An event that is not JSON
// is skipped; one over 8 MB ends the stream with ErrTooLarge.
//
// The stream is not replayed. A reader reconnects, waits for
// NotifyServerConnected and asks for what it missed: PermissionRequests —
// what waits for an answer —, then ActiveSessions — the turns under way —,
// then Messages of a session not among them. In this order a turn that ends
// in between is not lost: its end is in the history. The turn of a service
// that was killed has no end there, no MessageIdle: that its session is not
// active is all that tells.
//
// A service that stops breaks the streams and answers a new one with
// APIError 503 {"code":"service_stopping"} until it is gone (2.5.1); started
// again, it goes on with the turns it stopped by itself, as a synthetic
// input.
func (c *Client) Events(ctx context.Context, fn func(Notification)) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silent := time.AfterFunc(c.o.Silence, func() { cancel(ErrStreamSilent) })
	defer silent.Stop()

	req, err := c.request(ctx, http.MethodGet, "/api/event", "", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := c.o.HTTP.Do(req)
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			return cause
		}

		return fmt.Errorf("opencode: the stream of events: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxError))

		return responseError(resp.StatusCode, raw)
	}

	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 64<<10), maxEvent)
	var data []byte // of the event being read: its data lines joined
	for sc.Scan() {
		silent.Reset(c.o.Silence)
		line := bytes.TrimSuffix(sc.Bytes(), []byte("\r"))
		if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			if len(data) > 0 {
				data = append(data, '\n')
			}
			data = append(data, bytes.TrimPrefix(rest, []byte(" "))...)
			if len(data) > maxEvent {
				return fmt.Errorf("opencode: the stream of events: %w", ErrTooLarge)
			}

			continue
		}
		if len(line) > 0 || len(data) == 0 {
			continue // a comment — the heartbeat — or a field the client does not use
		}
		var n Notification
		if parse.Object(data, &n) && n.Type != "" {
			if ctx.Err() != nil { // what is left in the buffer is not asked for
				return context.Cause(ctx)
			}
			silent.Stop()
			fn(n)
			silent.Reset(c.o.Silence)
		}
		data = data[:0]
	}
	if cause := context.Cause(ctx); cause != nil {
		return cause
	}
	switch err := sc.Err(); {
	case errors.Is(err, bufio.ErrTooLong):
		return fmt.Errorf("opencode: the stream of events: %w", ErrTooLarge)
	case err != nil:
		return fmt.Errorf("opencode: the stream of events: %w", err)
	}

	return fmt.Errorf("opencode: the stream of events ended: %w", io.ErrUnexpectedEOF)
}
