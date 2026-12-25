package codex

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/parse"
	"github.com/vmkteam/agentkit/internal/proc"

	"github.com/gorilla/websocket"
)

const (
	jsonrpcVersion = "2.0"
	writeTimeout   = 10 * time.Second
	initTimeout    = 10 * time.Second // the daemon answers initialize in milliseconds
	maxMessage     = 64 << 20         // bytes: a message over it breaks the connection, whoever is at the other end
	inboxMax       = 64 << 20         // bytes of the messages waiting for the Handler
	messageCost    = 128              // bytes a waiting message takes besides its text

	codeInvalidRequest = -32600 // the daemon answers so to a thread it lacks, too
)

var (
	// ErrClosed is a connection to the daemon that is closed: the daemon went
	// away, a write failed or the client was closed.
	ErrClosed = errors.New("codex: the app-server connection is closed")
	// ErrInboxFull is why a connection closed whose Handler fell 64 MiB
	// behind the daemon: with ErrClosed in the error of Client.Err.
	ErrInboxFull = errors.New("codex: too many messages waiting for the handler")
	// ErrNoSocket is no daemon at its socket: none started, one that was
	// killed and left the file of its socket, one that said it runs and whose
	// socket did not appear. StartDaemon starts it.
	ErrNoSocket = errors.New("codex: no daemon at the socket")
	// ErrForeignSocket is a socket another user owns, or may replace: whoever
	// is there would get the prompts and send the requests to approve.
	ErrForeignSocket = errors.New("codex: the socket is not this user's alone")
)

// errThreadCwd is a thread/start without the project.
var errThreadCwd = errors.New("codex: thread/start without a cwd")

// RPCError is an error the daemon answered a call with.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return fmt.Sprintf("codex app-server: %s (%d)", e.Message, e.Code) }

// IsThreadNotFound tells a thread the daemon does not have: not loaded
// (turn/start) or not on disk (thread/resume of a thread of another server,
// a subagent without records). The protocol has no code of its own for it:
// the daemon says so in the text of an invalid request.
func IsThreadNotFound(err error) bool {
	var e *RPCError
	if !errors.As(err, &e) || e.Code != codeInvalidRequest {
		return false
	}

	return strings.HasPrefix(e.Message, "thread not found") || strings.HasPrefix(e.Message, "no rollout found") ||
		strings.HasPrefix(e.Message, "thread not loaded")
}

// Message is a notification or a request of the daemon. A request has an ID:
// the client answers it with Respond. Decode reads its Params.
type Message struct {
	ID     json.RawMessage
	Method string
	Params json.RawMessage
}

// IsRequest tells a request of the daemon, which waits for an answer.
func (m Message) IsRequest() bool { return len(m.ID) > 0 }

// Decode reads the parameters of the message into v, tolerantly: a field of
// another type is left empty and the rest is read. The comment of each type
// of the protocol says which method it is of.
func (m Message) Decode(v any) error {
	if err := parse.Read(m.Params, v); err != nil {
		return fmt.Errorf("codex: %s: %w", m.Method, err)
	}

	return nil
}

// ClientOptions are who connects and where the messages of the daemon go.
type ClientOptions struct {
	Info ClientInfo
	// OptOut are the notifications the client does not want:
	// DeltaNotifications(), say.
	OptOut []string
	// Handler gets the notifications and requests of the daemon in order, one
	// at a time, from a goroutine of its own, with the client they came to.
	// It may wait, Call and Close: the messages that come meanwhile stay in
	// memory, up to 64 MiB of them; over that the connection closes with
	// ErrInboxFull. The first ones may come before Dial returns. Those read
	// before the connection broke still come after Done closes; after Close
	// none does, but for the one the Handler has. Nil drops them.
	Handler func(*Client, Message)
	// Trace sees every message on the wire, out — from the client, once it
	// is sent: the log of a session, the answers to calls included, which
	// Handler does not get. It runs in the goroutine that sends or reads, so
	// in two at once, and must not use the client: a call would wait for the
	// goroutine it is made from.
	Trace func(out bool, msg []byte)
}

// Client is a connection to the app-server daemon. Its methods are safe for
// concurrent use, in Handler too.
type Client struct {
	conn  *websocket.Conn
	inbox *inbox // the messages for the Handler
	trace func(out bool, msg []byte)
	// Info is the answer to initialize.
	Info InitializeResult

	nextID  atomic.Int64
	writing chan struct{} // holds one: a write to the WebSocket at a time, a channel for a ctx to leave the wait

	mu      sync.Mutex
	pending map[int64]chan reply
	err     error // why it closed; set before done closes

	done chan struct{}
}

type reply struct {
	result json.RawMessage
	err    *RPCError
}

// wire is a JSON-RPC message out.
type wire struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  any             `json:"params,omitempty"`
	Result  any             `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// inbound is a message in: its params and result are read later.
type inbound struct {
	ID     json.RawMessage `json:"id"`
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error  *RPCError       `json:"error"`
}

// Dial connects to the daemon at socket and does initialize → initialized.
// The socket of the daemon is a link to the real one in /tmp, since a path
// in CODEX_HOME may be longer than a unix socket allows: Dial follows it. No
// daemon there is ErrNoSocket. Others may write to /tmp: a socket that is not
// this user's, or in a directory another may write to, is ErrForeignSocket;
// on Windows the owner is not checked.
func Dial(ctx context.Context, socket string, o ClientOptions) (*Client, error) {
	path, err := filepath.EvalSymlinks(socket)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("%w: %w", ErrNoSocket, err)
	case err != nil:
		return nil, fmt.Errorf("codex: the socket: %w", err)
	}
	if err = checkOwner(path); err != nil {
		return nil, err
	}
	d := websocket.Dialer{
		NetDialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var nd net.Dialer

			return nd.DialContext(ctx, "unix", path)
		},
		HandshakeTimeout: writeTimeout,
	}
	conn, resp, err := d.DialContext(ctx, "ws://localhost/", nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	switch {
	case proc.Refused(err): // the file of a socket outlives a daemon killed
		return nil, fmt.Errorf("%w: %w", ErrNoSocket, err)
	case err != nil:
		return nil, fmt.Errorf("codex: dial the app-server: %w", err)
	}
	conn.SetReadLimit(maxMessage)

	c := &Client{
		conn: conn, inbox: newInbox(), trace: o.Trace,
		pending: map[int64]chan reply{}, done: make(chan struct{}), writing: make(chan struct{}, 1),
	}
	if c.trace == nil {
		c.trace = func(bool, []byte) {}
	}
	go c.read()

	// initialize has a deadline: a hung daemon must not hold the client.
	ictx, cancel := context.WithTimeout(ctx, initTimeout)
	defer cancel()
	err = c.Call(ictx, MethodInitialize, initializeParams{
		ClientInfo:   o.Info,
		Capabilities: capabilities{OptOutNotificationMethods: o.OptOut},
	}, &c.Info)
	if err == nil {
		err = c.Notify(MethodInitialized, nil)
	}
	if err != nil {
		c.Close()

		return nil, err
	}
	if o.Handler == nil {
		c.inbox.drop()
	} else {
		go c.inbox.deliver(func(m Message) { o.Handler(c, m) }) // only now: the Handler may read Info
	}

	return c, nil
}

// Done is closed when the connection broke or was closed. What the daemon
// did since, a new connection tells: ThreadResume, then LastTurn — a turn cut
// off by the end of the daemon is TurnInterrupted.
func (c *Client) Done() <-chan struct{} { return c.done }

// Err is why the connection closed: ErrClosed with the cause; nil while it
// lives.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()

	return c.err
}

// Close closes the connection and waits for the reading to end, not for the
// Handler, which gets no more messages.
func (c *Client) Close() {
	c.inbox.drop()
	_ = c.conn.Close()
	<-c.done
}

// inbox passes the messages from the reader of the connection to the Handler
// and never makes the reader wait: a Handler that waits for an answer to a
// call would wait for the reader. So a Handler too far behind is the end of the
// connection, not a pause: dropping messages would leave the client with a
// state of the thread that never was, and nothing would tell it.
type inbox struct {
	mu    sync.Mutex
	more  *sync.Cond // a message came, or the end
	msgs  []Message
	size  int  // bytes of msgs
	ended bool // no more come
}

func newInbox() *inbox {
	q := &inbox{}
	q.more = sync.NewCond(&q.mu)

	return q
}

func (m Message) size() int { return messageCost + len(m.ID) + len(m.Method) + len(m.Params) }

// put adds a message, or is ErrInboxFull; after the end it is lost. An empty
// inbox takes a message of any size: the connection let it through.
func (q *inbox) put(m Message) error {
	q.mu.Lock()
	defer q.mu.Unlock()

	switch {
	case q.ended:
		return nil
	case len(q.msgs) > 0 && q.size+m.size() > inboxMax:
		return ErrInboxFull
	}
	q.size += m.size()
	q.msgs = append(q.msgs, m)
	q.more.Signal()

	return nil
}

// end is the end of the connection: the messages here are still delivered.
func (q *inbox) end() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.ended = true
	q.more.Signal()
}

// drop is end without the messages here.
func (q *inbox) drop() {
	q.mu.Lock()
	defer q.mu.Unlock()

	q.ended, q.msgs, q.size = true, nil, 0
	q.more.Signal()
}

// deliver gives the messages to fn one by one until the end.
func (q *inbox) deliver(fn func(Message)) {
	for {
		q.mu.Lock()
		for len(q.msgs) == 0 && !q.ended {
			q.more.Wait()
		}
		if len(q.msgs) == 0 {
			q.mu.Unlock()

			return
		}
		m := q.msgs[0]
		q.size -= m.size()
		q.msgs[0] = Message{} // its params are not held by the ones after it
		q.msgs = q.msgs[1:]
		q.mu.Unlock()
		fn(m)
	}
}

// read reads messages while the connection lives: answers go to the waiting
// calls, the rest to the inbox. A field of another type is read as zero; a
// message that is not JSON closes the connection: the stream after it cannot
// be trusted.
func (c *Client) read() {
	var err error
	defer func() { c.close(err) }()

	for {
		var data []byte
		if _, data, err = c.conn.ReadMessage(); err != nil {
			return
		}
		c.trace(false, data)
		var m inbound
		if !parse.Decode(data, &m) {
			err = errors.New("a message that is not JSON")

			return
		}

		switch {
		case m.Method != "":
			if err = c.inbox.put(Message{ID: nullable(m.ID), Method: m.Method, Params: m.Params}); err != nil {
				return
			}
		case len(m.ID) > 0:
			c.resolve(m)
		}
	}
}

// nullable is an id: null is no id, a notification.
func nullable(id json.RawMessage) json.RawMessage {
	if string(id) == "null" {
		return nil
	}

	return id
}

// resolve gives an answer to its call; an answer to an id of no call (not of
// this client's form, or too late) is dropped.
func (c *Client) resolve(m inbound) {
	id, err := strconv.ParseInt(string(m.ID), 10, 64)
	if err != nil {
		return
	}
	c.mu.Lock()
	ch := c.pending[id]
	delete(c.pending, id)
	c.mu.Unlock()
	if ch != nil {
		ch <- reply{result: m.Result, err: m.Error}
	}
}

// close is the end of the connection: the waiting calls get ErrClosed.
func (c *Client) close(err error) {
	c.mu.Lock()
	c.err = fmt.Errorf("%w: %w", ErrClosed, err)
	c.pending = nil
	c.mu.Unlock()
	_ = c.conn.Close()
	close(c.done)
	c.inbox.end()
}

// Call calls a method of the daemon; result is what the answer decodes into,
// nil — not decoded. An error the daemon answered is a *RPCError. A ctx done
// while the message waits for its turn to be written takes it back; later it
// leaves the call with the daemon: a turn may have begun.
func (c *Client) Call(ctx context.Context, method string, params, result any) error {
	if err := ctx.Err(); err != nil {
		return err // not sent: the daemon would begin a paid turn nobody waits for
	}
	id := c.nextID.Add(1)
	ch := make(chan reply, 1)
	c.mu.Lock()
	if c.pending == nil {
		err := c.err
		c.mu.Unlock()

		return err
	}
	c.pending[id] = ch
	c.mu.Unlock()

	if err := c.write(ctx, wire{JSONRPC: jsonrpcVersion, ID: json.RawMessage(strconv.FormatInt(id, 10)), Method: method, Params: params}); err != nil {
		c.forget(id)

		return err
	}

	select {
	case r := <-ch:
		return r.decode(method, result)
	case <-c.done:
		// The answer may have come just before the end, and select picks
		// at random among the ready.
		select {
		case r := <-ch:
			return r.decode(method, result)
		default:
			return c.Err()
		}
	case <-ctx.Done():
		c.forget(id)

		return ctx.Err()
	}
}

// decode is the answer to method: its error, or its result read into result.
func (r reply) decode(method string, result any) error {
	switch {
	case r.err != nil:
		return r.err
	case result == nil:
		return nil
	}
	if err := parse.Read(r.result, result); err != nil {
		return fmt.Errorf("codex: the answer to %s: %w", method, err)
	}

	return nil
}

func (c *Client) forget(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

// Notify sends a notification of the client.
func (c *Client) Notify(method string, params any) error {
	return c.write(context.Background(), wire{JSONRPC: jsonrpcVersion, Method: method, Params: params})
}

// Respond answers the request id of the daemon; nil is sent as {}, since an
// answer without a result the daemon ignores. The daemon drops an answer
// that comes after another client's (serverRequest/resolved).
func (c *Client) Respond(id json.RawMessage, result any) error {
	if result == nil {
		result = struct{}{}
	}

	return c.write(context.Background(), wire{JSONRPC: jsonrpcVersion, ID: id, Result: result})
}

// RespondError answers the request id of the daemon with an error: the daemon
// takes it for the answer, a refusal. A request the client does not handle is
// left alone on a daemon a person shares: the first answer decides, and an
// error would take the question from the person at the TUI.
func (c *Client) RespondError(id json.RawMessage, code int, message string) error {
	return c.write(context.Background(), wire{JSONRPC: jsonrpcVersion, ID: id, Error: &RPCError{Code: code, Message: message}})
}

func (c *Client) write(ctx context.Context, m wire) error {
	b, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("codex: encode %s: %w", m.Method, err)
	}
	select {
	case c.writing <- struct{}{}:
		defer func() { <-c.writing }()
	case <-ctx.Done():
	case <-c.done:
	}
	// Asked after the select, which takes any of those ready.
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = c.Err(); err != nil {
		return err
	}
	_ = c.conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	if err = c.conn.WriteMessage(websocket.TextMessage, b); err != nil {
		_ = c.conn.Close() // a WebSocket is broken after a failed write: the reading ends and Done closes

		return fmt.Errorf("%w: write: %w", ErrClosed, err)
	}
	c.trace(true, b)

	return nil
}

// ThreadStart starts a thread in the project p.Cwd; the connection subscribes
// to it.
func (c *Client) ThreadStart(ctx context.Context, p ThreadStartParams) (Thread, error) {
	if p.Cwd == "" {
		return Thread{}, errThreadCwd
	}
	var res threadResult
	err := c.Call(ctx, MethodThreadStart, p, &res)

	return res.Thread, err
}

// ThreadResume loads a thread, or joins a live one, and subscribes the
// connection to it; without the history of turns.
func (c *Client) ThreadResume(ctx context.Context, threadID string) (Thread, error) {
	var res threadResult
	err := c.Call(ctx, MethodThreadResume, threadResumeParams{ThreadID: threadID, ExcludeTurns: true}, &res)

	return res.Thread, err
}

// ThreadUnsubscribe unsubscribes the connection from a thread: an idle thread
// without subscribers the daemon unloads in a minute.
func (c *Client) ThreadUnsubscribe(ctx context.Context, threadID string) error {
	return c.Call(ctx, MethodThreadUnsubscribe, threadRef{ThreadID: threadID}, nil)
}

// ThreadLoadedList is the IDs of the loaded threads.
func (c *Client) ThreadLoadedList(ctx context.Context) ([]string, error) {
	var res loadedList
	err := c.Call(ctx, MethodThreadLoadedList, struct{}{}, &res)

	return res.Data, err
}

// ThreadNameSet names a thread, and writes the name to disk.
func (c *Client) ThreadNameSet(ctx context.Context, threadID, name string) error {
	return c.Call(ctx, MethodThreadNameSet, threadNameSetParams{ThreadID: threadID, Name: name}, nil)
}

// ThreadInjectItems adds items to the history of a thread without a turn:
// DeveloperMessage, say.
func (c *Client) ThreadInjectItems(ctx context.Context, threadID string, items ...any) error {
	return c.Call(ctx, MethodThreadInjectItems, threadInjectItemsParams{ThreadID: threadID, Items: list(items)}, nil)
}

// list is s, never nil: the daemon takes no null for an array.
func list[T any](s []T) []T {
	if s == nil {
		return []T{}
	}

	return s
}

// LastTurn is the last turn of a thread with its summary; no turns — false.
func (c *Client) LastTurn(ctx context.Context, threadID string) (Turn, bool, error) {
	var res turnsList
	if err := c.Call(ctx, MethodThreadTurnsList, turnsListParams{ThreadID: threadID, Limit: 1}, &res); err != nil || len(res.Data) == 0 {
		return Turn{}, false, err
	}

	return res.Data[0], true, nil
}

// TurnStart starts a turn: on an idle thread a new one, while a turn goes —
// input into it.
func (c *Client) TurnStart(ctx context.Context, p TurnStartParams) (Turn, error) {
	p.Input = list(p.Input)
	var res turnResult
	err := c.Call(ctx, MethodTurnStart, p, &res)

	return res.Turn, err
}

// TurnSteer gives input to the going turn p.ExpectedTurnID; another turn going
// — the daemon refuses.
func (c *Client) TurnSteer(ctx context.Context, p TurnSteerParams) error {
	p.Input = list(p.Input)

	return c.Call(ctx, MethodTurnSteer, p, nil)
}

// TurnInterrupt interrupts the turn of a thread, as Esc in the TUI does.
func (c *Client) TurnInterrupt(ctx context.Context, threadID, turnID string) error {
	return c.Call(ctx, MethodTurnInterrupt, turnInterruptParams{ThreadID: threadID, TurnID: turnID}, nil)
}

// HooksList is the hooks of the projects of cwds with their trust. The daemon
// is asked for each directory with its links resolved, and HooksListEntry.Cwd
// is that path: the trust is kept by the paths of the hooks files, and one
// through a link is another. No cwds is the directory of the daemon.
func (c *Client) HooksList(ctx context.Context, cwds ...string) ([]HooksListEntry, error) {
	dirs := make([]string, 0, len(cwds))
	for _, dir := range cwds {
		if path, err := file.Real(dir); err == nil {
			dir = path
		}
		dirs = append(dirs, dir)
	}
	var res hooksList
	err := c.Call(ctx, MethodHooksList, hooksListParams{Cwds: dirs}, &res)

	return res.Data, err
}

// configBatchWrite merges a value into the config.toml of the user at keyPath;
// the loaded threads pick it up at once.
func (c *Client) configBatchWrite(ctx context.Context, keyPath string, value any) error {
	edit := configEdit{KeyPath: keyPath, Value: value, MergeStrategy: mergeUpsert}

	return c.Call(ctx, MethodConfigBatchWrite, configBatchWriteParams{Edits: []configEdit{edit}, ReloadUserConfig: true}, nil)
}
