package codextest

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// codeInvalidRequest is how the daemon answers a call it cannot serve: a
// method it does not know, a thread it does not have.
const codeInvalidRequest = -32600

// The paths of the fields of the messages the test daemon changes.
const (
	keyThreadID = "threadId"
	keyTurnID   = "turnId"
	keyTurn     = "turn.id"
	keyRootTurn = "turn.rootTurnId"
	keyItem     = "item.id"
	keyItemID   = "itemId"
	keyCwd      = "cwd"
	keyType     = "type"
	keyData     = "data"
)

// The states of a thread, of a turn and of an item, as the daemon writes
// them; the codex package has them too, but this one may not import it.
const (
	threadIdle            = "idle"
	threadActive          = "active"
	threadNotLoaded       = "notLoaded"
	threadSystemError     = "systemError"
	flagWaitingOnApproval = "waitingOnApproval"

	turnCompleted   = "completed"
	turnInterrupted = "interrupted"
	turnFailed      = "failed"

	itemCompleted = "completed"

	subAgentStarted   = "started"
	subAgentCompleted = "completed"
)

// Server is a test app-server daemon: the transport is real — WebSocket over
// a unix socket, JSON-RPC 2.0 — and the threads, turns and requests are what
// the test makes them. The messages are those of a live Codex, from the
// app-server records of the newest release that has them, with the ids and
// what the test sets changed; their order is the order of the live daemon:
// the answer to turn/start before turn/started, idle before turn/completed.
// What the test does to a turn — Complete, Command, the approvals, SubAgent —
// waits for the events of its start, which go after the answer to the call; a
// thread without a turn going fails the test.
type Server struct {
	// Home is the CODEX_HOME of the daemon; Socket — its socket in Home, as
	// codex.SocketPath has it, a link to the socket itself in /tmp.
	Home   string
	Socket string

	t    testing.TB
	sock string
	msgs messages

	// cfgMu keeps the edits of config.toml whole: a read, a change, a write.
	cfgMu sync.Mutex

	mu      sync.Mutex
	told    *sync.Cond // the events of a thread went: thread.telling
	hs      *http.Server
	conns   map[*conn]struct{}
	threads map[string]*thread
	calls   []call
	held    map[string][]heldCall
	reqs    map[int64]*Request
	reqSeq  int64
}

// call is a call or a notification of a client: its method and params.
type call struct {
	method string
	params json.RawMessage
}

// heldCall is a call the daemon does not answer yet (Hold).
type heldCall struct {
	c   *conn
	id  json.RawMessage
	raw json.RawMessage
}

type thread struct {
	id, cwd, name string
	model         string // of thread/start; empty — of the records
	loaded        bool
	saved         bool      // on disk: a thread without a name or a turn is not
	closed        bool      // the daemon closed it: thread/resume says idle
	failed        bool      // the last turn failed: systemError until the next
	telling       int       // the calls answered whose events are still going out
	turn          string    // the turn going; empty — idle
	root          string    // the root of the turn going: itself, the turn of the parent of a subagent
	parent        string    // the thread whose model spawned this one, a subagent's
	last          *lastTurn // the last turn that ended: thread/turns/list
	subs          map[*conn]struct{}
}

// lastTurn is a turn that ended, for thread/turns/list.
type lastTurn struct {
	id, root string
	Completion
}

// Request is a request of the daemon to the clients of a thread — an
// approval: the first answer decides, the daemon drops the others.
type Request struct {
	ID       int64
	Method   string
	ThreadID string
	TurnID   string
	ItemID   string

	answer chan json.RawMessage
	done   bool // answered: by a client or in the TUI; or its turn ended
}

type conn struct {
	ws   *websocket.Conn
	wmu  sync.Mutex
	done chan struct{} // closed when its serving ends
	out  []string      // the notifications it does not want: optOutNotificationMethods
}

// NewServer starts a daemon on a fresh CODEX_HOME; it stops at the end of the
// test.
func NewServer(t testing.TB) *Server {
	t.Helper()
	msgs, err := loadMessages()
	if err != nil {
		t.Fatal(err)
	}
	// The socket goes into a short directory: a path of t.TempDir() on macOS
	// is longer than the 104 bytes of a unix socket address.
	dir, err := os.MkdirTemp("/tmp", "cx") //nolint:usetesting // see above
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	s := &Server{
		Home: home, Socket: filepath.Join(home, "app-server-control", "app-server-control.sock"),
		t: t, sock: filepath.Join(dir, "s.sock"), msgs: msgs,
		conns: map[*conn]struct{}{}, threads: map[string]*thread{}, held: map[string][]heldCall{}, reqs: map[int64]*Request{},
	}
	s.told = sync.NewCond(&s.mu)
	if err = os.MkdirAll(filepath.Dir(s.Socket), 0o700); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(s.sock, s.Socket); err != nil {
		t.Fatal(err)
	}
	if err = s.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		s.Crash()
		_ = os.RemoveAll(dir)
	})

	return s
}

// Start starts the daemon on its socket; after Crash — again, with the
// threads still on "disk".
func (s *Server) Start() error {
	_ = os.Remove(s.sock)
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "unix", s.sock)
	if err != nil {
		return fmt.Errorf("codextest: %w", err)
	}
	hs := &http.Server{ReadHeaderTimeout: time.Second}
	hs.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { s.serveWS(hs, w, r) })
	s.mu.Lock()
	s.hs = hs
	s.mu.Unlock()
	go func() { _ = hs.Serve(ln) }()

	return nil
}

// Crash is the daemon killed: the connections break, the threads are
// unloaded, the turns going end without an end, the requests are gone. A
// thread nobody named or gave a turn is gone too: Codex writes it to disk with
// the first of them. It returns once the serving of the connections ended.
func (s *Server) Crash() {
	s.mu.Lock()
	hs, conns := s.hs, s.conns
	s.hs, s.conns, s.reqs = nil, map[*conn]struct{}{}, map[int64]*Request{}
	for id, th := range s.threads {
		if !th.saved {
			delete(s.threads, id)
		}
		if th.turn != "" {
			th.last = &lastTurn{id: th.turn, root: th.root, Completion: Completion{Status: turnInterrupted}}
		}
		th.loaded, th.closed, th.subs, th.turn, th.root = false, false, map[*conn]struct{}{}, "", ""
	}
	s.mu.Unlock()

	if hs != nil {
		_ = hs.Close()
	}
	for c := range conns {
		_ = c.ws.Close()
	}
	for c := range conns {
		<-c.done
	}
}

// DropClients breaks the connections of the clients; the daemon lives on,
// and so do its threads and turns.
func (s *Server) DropClients() {
	s.mu.Lock()
	conns := slices.Collect(maps.Keys(s.conns))
	s.mu.Unlock()
	for _, c := range conns {
		_ = c.ws.Close()
	}
}

// Clients is how many clients are connected.
func (s *Server) Clients() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.conns)
}

var upgrader = websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}

// serveWS serves a connection of the daemon hs; one that comes after a
// crash is closed.
func (s *Server) serveWS(hs *http.Server, w http.ResponseWriter, r *http.Request) {
	ws, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	c := &conn{ws: ws, done: make(chan struct{})}
	defer close(c.done)
	s.mu.Lock()
	if s.hs != hs {
		s.mu.Unlock()
		_ = ws.Close()

		return
	}
	s.conns[c] = struct{}{}
	s.mu.Unlock()
	defer s.drop(c)

	for {
		_, data, err := ws.ReadMessage()
		if err != nil {
			return
		}
		var m struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if json.Unmarshal(data, &m) != nil {
			continue
		}
		switch {
		case m.Method != "" && len(m.ID) > 0:
			s.handle(c, m.ID, m.Method, m.Params)
		case m.Method != "":
			s.record(m.Method, m.Params) // initialized
		case len(m.ID) > 0:
			res := m.Result
			if len(m.Error) > 0 {
				res = json.RawMessage(`{"error":` + string(m.Error) + `}`)
			}
			s.answer(m.ID, res)
		}
	}
}

// drop is a client gone: its subscriptions go with it.
func (s *Server) drop(c *conn) {
	s.mu.Lock()
	defer s.mu.Unlock()

	delete(s.conns, c)
	for _, th := range s.threads {
		delete(th.subs, c)
	}
	_ = c.ws.Close()
}

func (s *Server) record(method string, params json.RawMessage) {
	s.mu.Lock()
	s.calls = append(s.calls, call{method: method, params: params})
	s.mu.Unlock()
}

// Calls are the params of the calls and notifications of the clients to
// method, in order.
func (s *Server) Calls(method string) []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()

	var out []json.RawMessage
	for _, c := range s.calls {
		if c.method == method {
			out = append(out, c.params)
		}
	}

	return out
}

// Hold makes the daemon answer no call of method until Release: it hangs,
// or falls in the middle of an answer.
func (s *Server) Hold(method string) {
	s.mu.Lock()
	if s.held[method] == nil {
		s.held[method] = []heldCall{}
	}
	s.mu.Unlock()
}

// Release answers the calls of method held so far, and the next ones at once.
func (s *Server) Release(method string) {
	s.mu.Lock()
	calls := s.held[method]
	delete(s.held, method)
	s.mu.Unlock()
	for _, h := range calls {
		s.reply(h.c, h.id, method, h.raw)
	}
}

func (s *Server) handle(c *conn, id json.RawMessage, method string, raw json.RawMessage) {
	s.record(method, raw)
	s.mu.Lock()
	held, ok := s.held[method]
	if ok {
		s.held[method] = append(held, heldCall{c: c, id: id, raw: raw})
	}
	s.mu.Unlock()
	if !ok {
		s.reply(c, id, method, raw)
	}
}

// rpcError is an error the daemon answers a call with.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// params are the fields of the calls the daemon reads.
type params struct {
	ThreadID            string `json:"threadId"`
	TurnID              string `json:"turnId"`
	Cwd                 string `json:"cwd"`
	Model               string `json:"model"`
	Name                string `json:"name"`
	ClientUserMessageID string `json:"clientUserMessageId"`
	ExpectedTurnID      string `json:"expectedTurnId"`
	Input               []struct {
		Text string `json:"text"`
	} `json:"input"`
	Cwds         []string     `json:"cwds"`  // hooks/list
	Edits        []configEdit `json:"edits"` // config/batchWrite
	Capabilities struct {
		OptOut []string `json:"optOutNotificationMethods"`
	} `json:"capabilities"` // initialize
}

// arrayOf is the field of the params of method that is an array and no null;
// none — "".
func arrayOf(method string) string {
	switch method {
	case "turn/start", methodSteer:
		return "input"
	case methodInject:
		return "items"
	case "hooks/list":
		return "cwds"
	}

	return ""
}

// isNull tells params whose field is null.
func isNull(params json.RawMessage, field string) bool {
	var m map[string]json.RawMessage

	return json.Unmarshal(params, &m) == nil && string(m[field]) == "null"
}

func (p params) text() string {
	if len(p.Input) == 0 {
		return ""
	}

	return p.Input[0].Text
}

// outcome is how the daemon answers a call: a result or an error, and the
// events the call causes, which go after the answer.
type outcome struct {
	result any
	rerr   *rpcError
	after  func()
}

// reply answers a call; the events the call causes — of turn/start — go
// after the answer, as the live daemon sends them.
func (s *Server) reply(c *conn, id json.RawMessage, method string, raw json.RawMessage) {
	var p params
	_ = json.Unmarshal(raw, &p)

	var o outcome
	switch field := arrayOf(method); {
	case field != "" && isNull(raw, field):
		o.rerr = &rpcError{Code: codeInvalidRequest, Message: "Invalid request: " + field + ": invalid type: null, expected a sequence"}
	case method == "initialize":
		s.mu.Lock()
		c.out = p.Capabilities.OptOut
		s.mu.Unlock()
		o.result = s.result(method, map[string]any{"codexHome": s.Home})
	case strings.HasPrefix(method, "thread/"):
		o = s.threadCall(c, method, p)
	case strings.HasPrefix(method, "turn/"):
		o = s.turnCall(method, p)
	case method == "hooks/list":
		o.result, o.rerr = s.hooksList(p.Cwds)
	case method == "config/batchWrite":
		o.result, o.rerr = s.batchWrite(p.Edits)
	default:
		o.rerr = unknownMethod(method)
	}

	resp := map[string]any{"id": id}
	if o.rerr != nil {
		resp["error"] = o.rerr
	} else {
		resp["result"] = o.result
	}
	s.send(c, resp)
	if o.after != nil && o.rerr == nil {
		o.after()
	}
}

func unknownMethod(method string) *rpcError {
	return &rpcError{Code: codeInvalidRequest, Message: "Invalid request: unknown variant `" + method + "`"}
}

// The methods named more than once here.
const (
	methodSteer  = "turn/steer"
	methodInject = "thread/inject_items"
)

// lacks is what 0.180.0 answers the call method of a thread it does not have:
// one it never had or lost, and for the calls of a live thread one not loaded.
func (s *Server) lacks(method, id string) *rpcError {
	s.mu.Lock()
	th := s.threads[id]
	loaded := th != nil && th.loaded
	s.mu.Unlock()
	var text string
	switch method {
	case methodInject, methodSteer, "turn/interrupt":
		if !loaded {
			text = "thread not found: "
		}
	case "thread/name/set":
		if th == nil {
			text = "no rollout found for thread id "
		}
	case "thread/turns/list":
		if th == nil {
			text = "thread not loaded: "
		}
	}
	if text == "" {
		return nil
	}

	return &rpcError{Code: codeInvalidRequest, Message: text + id}
}

func (s *Server) threadCall(c *conn, method string, p params) outcome {
	var o outcome
	if o.rerr = s.lacks(method, p.ThreadID); o.rerr != nil {
		return o
	}
	switch method {
	case "thread/start":
		th := s.addThread(&thread{id: newID(7), cwd: p.Cwd, model: p.Model, loaded: true}, c)
		info := s.threadJSON(th)
		o.result = s.threadResult(method, info)
		o.after = func() { s.broadcast("thread/started", map[string]any{"thread": info}) }
	case "thread/resume":
		var info map[string]any
		if info, o.rerr = s.resume(c, p.ThreadID); o.rerr == nil {
			o.result = s.threadResult(method, info)
		}
	case "thread/unsubscribe":
		s.withThread(p.ThreadID, func(th *thread) { delete(th.subs, c) })
		o.result = s.result(method, nil)
	case "thread/loaded/list":
		o.result = s.result(method, map[string]any{keyData: s.loaded()})
	case "thread/turns/list":
		o.result = s.result(method, map[string]any{keyData: s.turns(p.ThreadID)})
	case "thread/name/set":
		s.withThread(p.ThreadID, func(th *thread) { th.name, th.saved = p.Name, true })
		o.result = s.result(method, nil)
		o.after = func() {
			s.emit(p.ThreadID, "thread/name/updated", map[string]any{keyThreadID: p.ThreadID, "threadName": p.Name})
		}
	case methodInject:
		s.withThread(p.ThreadID, func(th *thread) { th.saved = true })
		o.result = s.result(method, nil)
	default:
		o.rerr = unknownMethod(method)
	}

	return o
}

// turnCall serves the methods of a turn. The refusals of turn/steer and
// turn/interrupt of a turn that is not going are not in the records: their
// texts are made up.
func (s *Server) turnCall(method string, p params) outcome {
	var o outcome
	if o.rerr = s.lacks(method, p.ThreadID); o.rerr != nil {
		return o
	}
	switch method {
	case "turn/start":
		var turn string
		var started bool
		if turn, started, o.rerr = s.beginTurn(p.ThreadID); o.rerr == nil {
			o.result = s.result(method, map[string]any{keyTurn: turn, keyRootTurn: turn})
			o.after = func() { s.turnEvents(p.ThreadID, turn, started, p.text(), p.ClientUserMessageID) }
		}
	case methodSteer:
		if s.steerTurn(p.ThreadID, p.ExpectedTurnID) {
			o.result = s.result(method, map[string]any{keyTurnID: p.ExpectedTurnID})
			o.after = func() { s.turnEvents(p.ThreadID, p.ExpectedTurnID, false, p.text(), p.ClientUserMessageID) }
		} else {
			o.rerr = &rpcError{Code: codeInvalidRequest, Message: "no active turn to steer"}
		}
	case "turn/interrupt":
		if cur := s.Turn(p.ThreadID); cur == "" || cur != p.TurnID {
			o.rerr = &rpcError{Code: codeInvalidRequest, Message: "no active turn to interrupt"}
		} else {
			o.result = s.result(method, nil)
			o.after = func() { s.complete(p.ThreadID, cur, Completion{Status: turnInterrupted}) } // the test may have ended it first
		}
	default:
		o.rerr = unknownMethod(method)
	}

	return o
}

// result is the result of the answer to method in the records, with set; a
// release whose records lack it fails the test.
func (s *Server) result(method string, set map[string]any) any {
	m, err := s.msgs.message("result "+method, set)
	if err != nil {
		s.t.Errorf("%v", err)

		return nil
	}

	return m["result"]
}

// threadResult is the answer to thread/start or thread/resume: the thread
// and the settings it runs with.
func (s *Server) threadResult(method string, info map[string]any) any {
	cwd := info[keyCwd]

	return s.result(method, map[string]any{"thread": info, keyCwd: cwd, "runtimeWorkspaceRoots": []any{cwd}, "model": info["model"]})
}

func (s *Server) withThread(id string, fn func(th *thread)) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if th := s.threads[id]; th != nil {
		fn(th)
	}
}

// AddThread is the thread id on "disk", not loaded: one the TUI started, one
// a one-shot run wrote to the same CODEX_HOME, or one that outlived a daemon.
// The daemon has one thread of an id: a second fails the test.
func (s *Server) AddThread(id string) {
	s.mu.Lock()
	_, ok := s.threads[id]
	s.mu.Unlock()
	if ok {
		s.t.Errorf("codextest: thread %s is there already", id)

		return
	}
	s.addThread(&thread{id: id, cwd: "/tmp/project", saved: true}, nil)
}

// addThread adds th, subscribed by sub unless it is nil.
func (s *Server) addThread(th *thread, sub *conn) *thread {
	s.mu.Lock()
	defer s.mu.Unlock()

	th.subs = map[*conn]struct{}{}
	if sub != nil {
		th.subs[sub] = struct{}{}
	}
	s.threads[th.id] = th

	return th
}

// resume loads the thread id for the client c. A thread the daemon closed
// goes idle before the answer; one it loads the first time, from disk, says
// nothing — as the records have it.
func (s *Server) resume(c *conn, id string) (map[string]any, *rpcError) {
	s.mu.Lock()
	th := s.threads[id]
	var closed bool
	if th != nil {
		closed = th.closed && !th.loaded
		th.loaded, th.closed = true, false
		th.subs[c] = struct{}{}
	}
	s.mu.Unlock()
	if th == nil {
		return nil, &rpcError{Code: codeInvalidRequest, Message: "no rollout found for thread id " + id}
	}
	if closed {
		s.status(id, threadIdle)
	}

	return s.threadJSON(th), nil
}

// threadJSON is a thread as thread/started of the records has it.
func (s *Server) threadJSON(th *thread) map[string]any {
	s.mu.Lock()
	status := map[string]any{keyType: threadIdle}
	switch {
	case !th.loaded:
		status = map[string]any{keyType: threadNotLoaded}
	case th.turn != "":
		status = map[string]any{keyType: threadActive, "activeFlags": s.flags(th.id)}
	case th.failed:
		status = map[string]any{keyType: threadSystemError}
	}
	var name any
	if th.name != "" {
		name = th.name
	}
	set := map[string]any{
		"thread.id": th.id, "thread.sessionId": th.id, "thread.cwd": th.cwd, "thread.status": status, "thread.name": name,
		"thread.path":                                 filepath.Join(s.Home, "sessions", "rollout-"+th.id+".jsonl"),
		"thread.environments.0.cwd":                   th.cwd,
		"thread.environments.0.runtimeWorkspaceRoots": []any{th.cwd},
	}
	if th.model != "" {
		set["thread.model"] = th.model
	}
	s.mu.Unlock()

	info, err := s.msgs.part("thread/started", "params.thread", set)
	if err != nil {
		s.t.Errorf("%v", err)
	}
	m, _ := info.(map[string]any)

	return m
}

// turns is thread/turns/list: the last turn of the thread that ended.
func (s *Server) turns(id string) []any {
	s.mu.Lock()
	var last *lastTurn
	if th := s.threads[id]; th != nil {
		last = th.last
	}
	s.mu.Unlock()
	if last == nil {
		return []any{}
	}
	m, err := s.completion(id, last.id, last.root, last.Completion)
	if err != nil {
		s.t.Errorf("%v", err)

		return []any{}
	}
	p, _ := m["params"].(map[string]any)

	return []any{p["turn"]}
}

func (s *Server) loaded() []any {
	s.mu.Lock()
	defer s.mu.Unlock()

	ids := []any{}
	for id, th := range s.threads {
		if th.loaded {
			ids = append(ids, id)
		}
	}

	return ids
}

// Loaded reports a thread loaded in the daemon.
func (s *Server) Loaded(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.threads[id] != nil && s.threads[id].loaded
}

// Subscribers is how many clients are subscribed to a thread.
func (s *Server) Subscribers(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()

	if th := s.threads[id]; th != nil {
		return len(th.subs)
	}

	return 0
}

// Turn is the turn of a thread going; empty — the thread is idle.
func (s *Server) Turn(id string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	if th := s.threads[id]; th != nil {
		return th.turn
	}

	return ""
}

// Unload is Close without a word, as a client that was away when the daemon
// closed the thread sees it: turn/start answers "thread not found" until
// thread/resume loads it.
func (s *Server) Unload(id string) {
	s.withThread(id, func(th *thread) { th.loaded, th.closed, th.subs = false, true, map[*conn]struct{}{} })
}

// Close is the daemon closing a loaded thread nobody subscribes to, as it
// does thread_unload_delay_secs after the last subscriber left: notLoaded and
// thread/closed to every client, subscribed or not. turn/start answers
// "thread not found" until thread/resume loads it again, idle before the
// answer. A thread unknown, not loaded, with a subscriber or a turn going
// fails the test: the daemon does not close it.
func (s *Server) Close(id string) {
	s.mu.Lock()
	th := s.threads[id]
	var why string
	switch {
	case th == nil:
		why = "is unknown"
	case !th.loaded:
		why = "is not loaded"
	case len(th.subs) > 0:
		why = "has subscribers"
	case th.turn != "":
		why = "has turn " + th.turn + " going"
	default:
		th.loaded, th.closed = false, true
	}
	s.mu.Unlock()
	if why != "" {
		s.t.Errorf("codextest: close: thread %s %s", id, why)

		return
	}
	s.status(id, threadNotLoaded)
	s.broadcast("thread/closed", map[string]any{keyThreadID: id})
}

// SubAgent is the model of the turn going of thread id spawning a subagent:
// the item of the start in the thread, and the thread of the subagent with a
// turn begun whose root is the turn of the thread. The clients of the thread
// hear the thread of the subagent too. Complete of the turn of the subagent
// puts the item of the end around its turn/completed; the end of a subagent
// interrupted or failed is not in the records — the thread hears nothing. It
// returns the thread of the subagent; a thread without a turn going fails
// the test.
//
// The order is that of the record; the live daemon may put the item of the
// start around the subagent going idle.
func (s *Server) SubAgent(id string) string {
	turn := s.going(id, "a subagent")
	if turn == "" {
		return ""
	}
	s.mu.Lock()
	th := s.threads[id]
	sub := &thread{
		id: newID(7), cwd: th.cwd, model: th.model, loaded: true, saved: true, turn: newID(7), root: turn, parent: id,
		subs: maps.Clone(th.subs),
	}
	s.threads[sub.id] = sub
	s.mu.Unlock()

	set := map[string]any{
		keyThreadID: id, keyTurnID: turn, keyItem: "call_" + strings.ReplaceAll(newID(4), "-", ""),
		"item.kind": subAgentStarted, "item.agentThreadId": sub.id,
	}
	if sub.model != "" {
		set["item.model"] = sub.model
	}
	s.emit(id, "item/started subAgentActivity", set)
	s.emit(id, "item/completed subAgentActivity", set)
	s.status(sub.id, threadIdle)
	s.status(sub.id, threadActive)
	s.emit(sub.id, "turn/started", map[string]any{keyThreadID: sub.id, keyTurn: sub.turn, keyRootTurn: turn})

	return sub.id
}

// subAgentDone is the item of the end of the subagent of thread sub in the
// turn root of its parent that spawned it.
func subAgentDone(parent, root, sub, subTurn string) map[string]any {
	return map[string]any{
		keyThreadID: parent, keyTurnID: root, keyItem: "subagent-completed-" + subTurn,
		"item.kind": subAgentCompleted, "item.agentThreadId": sub, "item.model": nil, "item.reasoningEffort": nil,
	}
}

// HumanTurn is a human writing in the TUI: a turn with a clientId, or input
// into the turn going. It returns the id of the turn; a thread not loaded
// fails the test.
func (s *Server) HumanTurn(id, text string) string {
	turn, started, err := s.beginTurn(id)
	if err != nil {
		s.t.Errorf("codextest: a human turn: %s", err.Message)

		return ""
	}
	s.turnEvents(id, turn, started, text, newID(4))

	return turn
}

// going is the turn of thread id going, once the events of its start and of
// the input into it went out; none fails the test, as what cannot be.
func (s *Server) going(id, what string) string {
	s.mu.Lock()
	defer s.mu.Unlock()

	th := s.threads[id]
	for th != nil && th.telling > 0 {
		s.told.Wait()
	}
	if th == nil || th.turn == "" {
		s.t.Errorf("codextest: %s: thread %s has no turn going", what, id)

		return ""
	}

	return th.turn
}

// steerTurn is input into the turn going of thread id; false — turn is not it.
func (s *Server) steerTurn(id, turn string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	th := s.threads[id]
	if th == nil || turn == "" || th.turn != turn {
		return false
	}
	th.telling++

	return true
}

// beginTurn is turn/start: a new turn on an idle thread, input into the
// turn going otherwise. turnEvents follow it.
func (s *Server) beginTurn(id string) (turn string, started bool, err *rpcError) {
	s.mu.Lock()
	defer s.mu.Unlock()

	th := s.threads[id]
	if th == nil || !th.loaded {
		return "", false, &rpcError{Code: codeInvalidRequest, Message: "thread not found: " + id}
	}
	if th.turn == "" {
		th.turn, th.failed, started = newID(7), false, true
		th.root = th.turn
	}
	th.saved = true
	th.telling++

	return th.turn, started, nil
}

// turnEvents are the events of a turn begun — active, turn/started — and the
// message of the user; without started, of the input into one going.
func (s *Server) turnEvents(id, turn string, started bool, text, clientID string) {
	defer s.withThread(id, func(th *thread) {
		th.telling--
		s.told.Broadcast()
	})
	if started {
		s.active(id)
		s.emit(id, "turn/started", map[string]any{keyThreadID: id, keyTurn: turn, keyRootTurn: turn})
	}
	s.userMessage(id, turn, text, clientID)
}

func (s *Server) userMessage(id, turn, text, clientID string) {
	var client any
	if clientID != "" {
		client = clientID
	}
	set := map[string]any{keyThreadID: id, keyTurnID: turn, keyItem: newID(7), "item.clientId": client, "item.content.0.text": text}
	s.emit(id, "item/started userMessage", set)
	s.emit(id, "item/completed userMessage", set)
}

// Completion is how a turn ends.
type Completion struct {
	// Status is codex.TurnCompleted (empty), codex.TurnInterrupted or
	// codex.TurnFailed.
	Status string
	Text   string // the last answer of the model
	// ErrorInfo is the codexErrorInfo of a failed turn — "usageLimitExceeded"
	// or {"httpConnectionFailed": {"httpStatusCode": 502}} as JSON has it —
	// and ErrorMessage its text.
	ErrorInfo    any
	ErrorMessage string
}

// Complete ends the turn of a thread going in the order of the live daemon:
// the answer of the model, idle, turn/completed; a failed turn — systemError,
// error and turn/completed. A subagent that completed its turn tells its
// parent: the item of the end starts before idle and completes after. The
// requests of the turn end with it, serverRequest/resolved after the end: an
// answer that comes later is dropped.
func (s *Server) Complete(id string, o Completion) {
	if turn := s.going(id, "complete"); turn != "" {
		s.complete(id, turn, o)
	}
}

// complete is Complete of the turn of thread id, unless it ended already.
func (s *Server) complete(id, turn string, o Completion) {
	s.mu.Lock()
	th := s.threads[id]
	for th != nil && th.telling > 0 {
		s.told.Wait()
	}
	if th == nil || th.turn != turn {
		s.mu.Unlock()

		return
	}
	root := th.root
	var open []*Request // resolved after the end of the turn, as on 0.180.0
	for _, n := range slices.Sorted(maps.Keys(s.reqs)) {
		if r := s.reqs[n]; !r.done && r.ThreadID == id {
			r.done, open = true, append(open, r)
		}
	}
	parent := th.parent
	var done map[string]any
	if parent != "" && (o.Status == "" || o.Status == turnCompleted) {
		done = subAgentDone(parent, root, id, turn)
	}
	th.turn, th.root, th.failed, th.last = "", "", o.Status == turnFailed, &lastTurn{id: turn, root: root, Completion: o}
	s.mu.Unlock()

	if o.Text != "" {
		set := map[string]any{keyThreadID: id, keyTurnID: turn, keyItem: "msg_" + strings.ReplaceAll(newID(7), "-", ""), "item.text": o.Text}
		s.emit(id, "item/started agentMessage", set)
		s.emit(id, "item/completed agentMessage", set)
	}
	if done != nil {
		s.emit(parent, "item/started subAgentActivity", done)
	}
	if o.Status == turnFailed {
		s.status(id, threadSystemError)
		s.emit(id, "error", map[string]any{
			keyThreadID: id, keyTurnID: turn, "willRetry": false,
			"error.codexErrorInfo": o.ErrorInfo, "error.message": o.ErrorMessage,
		})
	} else {
		s.status(id, threadIdle)
	}
	m, err := s.completion(id, turn, root, o)
	if err != nil {
		s.t.Errorf("%v", err)

		return
	}
	s.toThread(id, m)
	for _, r := range open {
		s.emitResolved(r)
	}
	if done != nil {
		s.emit(parent, "item/completed subAgentActivity", done)
	}
}

// completion is turn/completed of the turn of thread id with its root turn.
func (s *Server) completion(id, turn, root string, o Completion) (map[string]any, error) {
	set := map[string]any{keyThreadID: id, keyTurn: turn, keyRootTurn: root}
	key := "turn/completed " + turnCompleted
	switch o.Status {
	case turnInterrupted:
		key = "turn/completed " + turnInterrupted
	case turnFailed:
		key = "turn/completed " + turnFailed
		set["turn.error.codexErrorInfo"], set["turn.error.message"] = o.ErrorInfo, o.ErrorMessage
	default:
		items := []any{}
		if o.Text != "" {
			msg, err := s.msgs.part("item/completed agentMessage", "params.item", map[string]any{"item.text": o.Text})
			if err != nil {
				return nil, err
			}
			items = append(items, msg)
		}
		set["turn.items"] = items
	}

	return s.msgs.message(key, set)
}

// ErrorRetry is an error Codex retries by itself: error with willRetry.
func (s *Server) ErrorRetry(id string) {
	turn := s.going(id, "an error")
	if turn == "" {
		return
	}
	s.emit(id, "error", map[string]any{
		keyThreadID: id, keyTurnID: turn, "willRetry": true,
		"error.codexErrorInfo": map[string]any{"responseStreamDisconnected": map[string]any{"httpStatusCode": nil}},
		"error.message":        "Reconnecting... 1/5",
	})
}

// TokenUsage is the tokens of a thread: the last request — last of a window
// of window, the thread so far — total.
func (s *Server) TokenUsage(id string, last, total, window int) {
	s.emit(id, "thread/tokenUsage/updated", map[string]any{
		keyThreadID: id, keyTurnID: s.Turn(id), "tokenUsage.last.totalTokens": last, "tokenUsage.total.totalTokens": total,
		"tokenUsage.total.inputTokens": total, "tokenUsage.total.cachedInputTokens": 0, "tokenUsage.total.outputTokens": 0,
		"tokenUsage.modelContextWindow": window,
	})
}

// RateLimits is the limits of the plan: the 5-hour window used up to used
// percent, reset at resetsAt, Unix seconds.
func (s *Server) RateLimits(used float64, resetsAt int64) {
	s.broadcast("account/rateLimits/updated", map[string]any{"rateLimits.primary.usedPercent": used, "rateLimits.primary.resetsAt": resetsAt})
}

// Command is the model starting a command in the turn going. It returns the
// id of the item.
func (s *Server) Command(id, command string) string {
	if s.going(id, "a command") == "" {
		return ""
	}
	item := "exec-" + newID(4)
	s.emit(id, "item/started commandExecution", s.commandSet(id, item, command))

	return item
}

// CommandDone ends the command item: codex.ItemCompleted, with exit code 0,
// or codex.ItemDeclined.
func (s *Server) CommandDone(id, item, command, status string) {
	set := s.commandSet(id, item, command)
	set["item.status"] = status
	if status == itemCompleted {
		set["item.exitCode"] = 0
	}
	s.emit(id, "item/completed commandExecution", set)
}

func (s *Server) commandSet(id, item, command string) map[string]any {
	s.mu.Lock()
	var cwd any
	var turn string
	if th := s.threads[id]; th != nil {
		cwd, turn = th.cwd, th.turn
	}
	s.mu.Unlock()

	return map[string]any{
		keyThreadID: id, keyTurnID: turn, keyItem: item, "item.cwd": cwd, "item.exitCode": nil,
		"item.command": "/bin/zsh -lc '" + command + "'", "item.commandActions.0.command": command,
	}
}

// status is a thread changing state: thread/status/changed to every client.
func (s *Server) status(id, status string) {
	s.broadcast("thread/status/changed", map[string]any{keyThreadID: id, "status": map[string]any{keyType: status}})
}

// active is the thread active, waiting on approval while a request of it is
// not answered.
func (s *Server) active(id string) {
	s.mu.Lock()
	flags := s.flags(id)
	s.mu.Unlock()
	s.broadcast("thread/status/changed", map[string]any{keyThreadID: id, "status": map[string]any{keyType: threadActive, "activeFlags": flags}})
}

// flags are the activeFlags of the thread id. s.mu is held.
func (s *Server) flags(id string) []any {
	for _, r := range s.reqs {
		if r.ThreadID == id && !r.done {
			return []any{flagWaitingOnApproval}
		}
	}

	return []any{}
}

// Idle is the thread going idle without turn/completed: thread/status/changed
// to every client. A thread with a turn going — a subagent's too — ends it
// with Complete: Idle fails the test.
func (s *Server) Idle(id string) {
	if turn := s.Turn(id); turn != "" {
		s.t.Errorf("codextest: thread %s has turn %s going", id, turn)

		return
	}
	s.status(id, threadIdle)
}

// ApproveCommand is the model asking to approve a command in the turn
// going: the command starts, the request goes to the clients of the thread,
// the thread waits on approval.
func (s *Server) ApproveCommand(id, command string) *Request {
	r := s.request(id, "item/commandExecution/requestApproval")
	if r.TurnID == "" {
		return r
	}
	r.ItemID = s.Command(id, command)
	s.active(id)
	set := s.commandSet(id, r.ItemID, command)
	words := strings.Fields(command)
	s.emitRequest(r, map[string]any{
		keyThreadID: id, keyTurnID: r.TurnID, keyItemID: r.ItemID, keyCwd: set["item.cwd"], "reason": nil,
		keyCommand: set["item.command"], "commandActions.0.command": command, "proposedExecpolicyAmendment": words,
		"availableDecisions": []any{"accept", map[string]any{"acceptWithExecpolicyAmendment": map[string]any{"execpolicy_amendment": words}}, "cancel"},
	})

	return r
}

// ApproveInput is an approval of input to a command that runs in a terminal:
// text for the item of a command the turn started, ItemID of its approval or
// what Command returned. The daemon asks for it as for a command, of the kind
// codex.CommandStdin, with an id of its own.
func (s *Server) ApproveInput(id, item, text string) *Request {
	r := s.request(id, "item/commandExecution/requestApproval")
	if r.TurnID == "" {
		return r
	}
	r.ItemID = item
	s.active(id)
	command := "write_stdin --session-id 1 '" + text + "'"
	s.emitTemplate(r, r.Method+" writeStdin", map[string]any{
		keyThreadID: id, keyTurnID: r.TurnID, keyItemID: item, "approvalId": "exec-" + newID(4),
		keyCommand: command, "commandActions.0.command": command,
	})

	return r
}

// ApproveFileChange is the model asking to approve the change of a file at
// path in the turn going.
func (s *Server) ApproveFileChange(id, path string) *Request {
	r := s.request(id, "item/fileChange/requestApproval")
	if r.TurnID == "" {
		return r
	}
	r.ItemID = "exec-" + newID(4)
	s.emit(id, "item/started fileChange", map[string]any{keyThreadID: id, keyTurnID: r.TurnID, keyItem: r.ItemID, "item.changes.0.path": path})
	s.active(id)
	s.emitRequest(r, map[string]any{keyThreadID: id, keyTurnID: r.TurnID, keyItemID: r.ItemID})

	return r
}

// ApprovePermissions is the model asking for network access in the turn
// going with the tool request_permissions — under development in Codex 0.179,
// there only with its feature request_permissions_tool on: the request goes
// to the clients of the thread, the thread waits on approval. No item starts
// for it.
func (s *Server) ApprovePermissions(id string) *Request {
	r := s.request(id, "item/permissions/requestApproval")
	if r.TurnID == "" {
		return r
	}
	r.ItemID = "exec-" + newID(4)
	var cwd any
	s.withThread(id, func(th *thread) { cwd = th.cwd })
	s.active(id)
	s.emitRequest(r, map[string]any{keyThreadID: id, keyTurnID: r.TurnID, keyItemID: r.ItemID, keyCwd: cwd})

	return r
}

// Elicit is the MCP server asking to approve a call of its tool, as Codex
// does for a server whose tools are to be approved.
func (s *Server) Elicit(id, server, tool string) *Request {
	r := s.request(id, "mcpServer/elicitation/request")
	if r.TurnID == "" {
		return r
	}
	r.ItemID = "exec-" + newID(4)
	s.emit(id, "item/started mcpToolCall", map[string]any{keyThreadID: id, keyTurnID: r.TurnID, keyItem: r.ItemID, "item.server": server, "item.tool": tool})
	s.active(id)
	s.emitRequest(r, map[string]any{
		keyThreadID: id, keyTurnID: r.TurnID, "serverName": server, "_meta.tool_name": tool,
		"message": fmt.Sprintf("Allow the %s MCP server to run tool %q?", server, tool),
	})

	return r
}

// request is a request of the turn of thread id going; without one it fails
// the test, and the request, without a TurnID, goes to nobody.
func (s *Server) request(id, method string) *Request {
	r := &Request{Method: method, ThreadID: id, TurnID: s.going(id, method), answer: make(chan json.RawMessage, 1)}
	if r.TurnID == "" {
		return r
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	r.ID = s.reqSeq
	s.reqSeq++
	s.reqs[r.ID] = r

	return r
}

// answer is the answer of a client to a request: the first decides
// (serverRequest/resolved to the clients of the thread), the daemon drops a
// later one.
func (s *Server) answer(id, result json.RawMessage) {
	n, err := strconv.ParseInt(string(id), 10, 64)
	if err != nil {
		return
	}
	s.mu.Lock()
	r := s.reqs[n]
	if r == nil || r.done {
		s.mu.Unlock()

		return
	}
	r.done = true
	s.mu.Unlock()

	s.resolved(r) // before the test gets the answer and ends the turn
	r.answer <- result
}

func (s *Server) resolved(r *Request) {
	s.emitResolved(r)
	s.active(r.ThreadID)
}

func (s *Server) emitResolved(r *Request) {
	s.emit(r.ThreadID, "serverRequest/resolved", map[string]any{keyThreadID: r.ThreadID, "requestId": r.ID})
}

// AnswerInTUI is a human answering in the TUI first: serverRequest/resolved,
// and the daemon drops the answer of a client after it.
func (s *Server) AnswerInTUI(r *Request) {
	s.mu.Lock()
	if r.done {
		s.mu.Unlock()

		return
	}
	r.done = true
	s.mu.Unlock()
	s.resolved(r)
}

// Reply is the first answer of a client to the request — its result, or
// {"error": …} for an error; none in timeout fails the test.
func (r *Request) Reply(t testing.TB, timeout time.Duration) json.RawMessage {
	t.Helper()
	select {
	case res := <-r.answer:
		return res
	case <-time.After(timeout):
		t.Fatalf("codextest: no answer to %s %d in %s", r.Method, r.ID, timeout)

		return nil
	}
}

// Replied is the answer of a client to the request, if there is one.
func (r *Request) Replied() (json.RawMessage, bool) {
	select {
	case res := <-r.answer:
		return res, true
	default:
		return nil, false
	}
}

// emit sends the message key of the records with set to the clients of the
// thread id.
func (s *Server) emit(id, key string, set map[string]any) {
	m, err := s.msgs.message(key, set)
	if err != nil {
		s.t.Errorf("%v", err)

		return
	}
	s.toThread(id, m)
}

// emitRequest sends the request r: its message with set and the id of r.
func (s *Server) emitRequest(r *Request, set map[string]any) { s.emitTemplate(r, r.Method, set) }

// emitTemplate is emitRequest from the template key.
func (s *Server) emitTemplate(r *Request, key string, set map[string]any) {
	m, err := s.msgs.message(key, set)
	if err != nil {
		s.t.Errorf("%v", err)

		return
	}
	m["id"] = r.ID
	s.toThread(r.ThreadID, m)
}

func (s *Server) toThread(id string, m map[string]any) {
	s.mu.Lock()
	var to []*conn
	if th := s.threads[id]; th != nil {
		to = slices.Collect(maps.Keys(th.subs))
	}
	s.mu.Unlock()

	for _, c := range to {
		if method, _ := m["method"].(string); !s.optedOut(c, method) {
			s.send(c, m)
		}
	}
}

// optedOut tells a notification the client c asked at initialize not to get.
func (s *Server) optedOut(c *conn, method string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Contains(c.out, method)
}

// broadcast sends the message key with set to every client: thread/started,
// the states of threads, the limits.
func (s *Server) broadcast(key string, set map[string]any) {
	m, err := s.msgs.message(key, set)
	if err != nil {
		s.t.Errorf("%v", err)

		return
	}
	b, err := json.Marshal(m)
	if err != nil {
		s.t.Errorf("codextest: %v", err)

		return
	}
	method, _ := m["method"].(string)
	s.sendAll(b, func(c *conn) bool { return !s.optedOut(c, method) })
}

func (s *Server) send(c *conn, m any) {
	b, err := json.Marshal(m)
	if err != nil {
		s.t.Errorf("codextest: %v", err)

		return
	}
	c.write(b)
}

// write sends a message to a client; a client gone loses it, as with the
// daemon.
func (c *conn) write(b []byte) {
	c.wmu.Lock()
	defer c.wmu.Unlock()
	_ = c.ws.WriteMessage(websocket.TextMessage, b)
}

// SendRaw sends data as it is to every client: broken JSON, a method
// nobody knows, an answer to a call nobody made.
func (s *Server) SendRaw(data string) { s.sendAll([]byte(data), func(*conn) bool { return true }) }

// sendAll sends b to the clients that want it.
func (s *Server) sendAll(b []byte, want func(c *conn) bool) {
	s.mu.Lock()
	to := slices.Collect(maps.Keys(s.conns))
	s.mu.Unlock()

	for _, c := range to {
		if want(c) {
			c.write(b)
		}
	}
}

// newID is a UUID of version v: 7 as the ids of the threads and turns of
// Codex, time first; 4 as the clientId of the TUI.
func newID(v int) string {
	ms := uint64(time.Now().UnixMilli()) //nolint:gosec // a time after 1970

	return fmt.Sprintf("%08x-%04x-%x%03x-%04x-%012x",
		uint32(ms>>16), uint16(ms), v, rand.N(0x1000), 0x8000|rand.N(0x4000), rand.N(uint64(1)<<48)) //nolint:gosec // an id of a test
}
