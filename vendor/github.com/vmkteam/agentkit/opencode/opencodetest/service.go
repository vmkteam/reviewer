package opencodetest

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vmkteam/agentkit/internal/record"
)

// The words of the service the test service writes; the opencode package has
// them too, but this one may not import it.
const (
	basicUser = "opencode"
	dirHeader = "X-Opencode-Directory"

	idSession = "ses" // what an id of a session begins with
	idMessage = "msg_"

	inputUser      = "user"
	inputSynthetic = "synthetic"
	deliverySteer  = "steer"
	deliveryQueue  = "queue"

	replyOnce      = "once"
	replyAlways    = "always"
	replyReject    = "reject"
	reasonUser     = "user"
	errInterrupted = "tool.execution" // the error of a tool call an interrupt stops
	errAborted     = "aborted"

	outcomeSucceeded   = "succeeded"
	outcomeCompleted   = "completed" // of a subagent, to its parent
	outcomeFailed      = "failed"
	outcomeInterrupted = "interrupted"

	toolShell    = "shell"
	toolSubagent = "subagent"
	agentBuild   = "build"
	stepFailed   = "session.step.failed"

	infoPath    = "/api/info"
	orderNewest = "desc"
	orderOldest = "asc"
)

// The fields of the events and answers the service sets.
const (
	keyData      = "data"
	keyText      = "text"
	keyStep      = "assistantMessageID"
	keyDirectory = "directory"
	keyCreated   = "created"
	keyStatus    = "status"
	keyMetadata  = "metadata"
	keyError     = "error"
	keyTime      = "time"
	keyTokens    = "tokens"
	keyAgent     = "agent"
	keySessionID = "sessionID"
	keyExecuted  = "executed"
	keyLocation  = "location"
	keyType      = "type"
	keyMessage   = "message"
	keyModel     = "model"
	keyName      = "name"
	keyContent   = "content"
	keyCost      = "cost"
	keyParentID  = "parentID"
	keyRules     = "permissions"
	keyTitle     = "title"
	keyRawFinish = "rawFinish"
	partText     = "text" // a part of the content of a message or a tool
)

// A page of the history: how many messages it holds by default and at most.
const (
	defaultPageSize = 50
	maxPageSize     = 200
)

// templateKeys are the templates the service sends: a release whose records
// lack one cannot play it.
var templateKeys = []string{
	"server.connected", "session.created", "session.renamed", "session.metadata.updated", "session.deleted",
	"session.inbox.enqueued", "session.inbox.delivered",
	"session.execution.started", "session.execution.succeeded", "session.execution.failed", "session.execution.interrupted",
	"session.step.started", "session.step.ended", "session.step.failed", "session.usage.updated", "session.retry.scheduled",
	"session.model.selected",
	"session.text.started", "session.text.delta", "session.text.ended",
	"session.tool.input.started", "session.tool.input.ended", "session.tool.called", "session.tool.success", "session.tool.failed",
	"permission.asked", "permission.replied",
	"POST /api/session 200", "GET /api/model 200", "message user", "message assistant", "message idle",
	"SessionNotFoundError", "PermissionNotFoundError",
}

// missing are the templates the service sends that tm has not.
func (tm templates) missing() []string {
	var out []string
	for _, k := range templateKeys {
		if _, ok := tm.Templates[k]; !ok {
			out = append(out, k)
		}
	}

	return out
}

// Service is a test service of opencode: the transport is real — HTTP on a
// port of loopback with the Basic login, the stream of events over SSE —
// and the sessions, turns and requests for permission are what the test
// makes them. The events and answers are those of a live service, from the
// records of the service of the newest release that has them, with the ids
// and what the test sets changed; their order is the order of the live
// service: the answer to a prompt, then the inbox, the turn, the step.
type Service struct {
	// URL and Password are where the service is and its login, as the
	// service.json of a live one says; Version is the release of the
	// records.
	URL      string
	Password string
	Version  string
	// Dir is the directory of the service: of a session made without a
	// location.
	Dir string

	t    testing.TB
	tm   templates
	addr string

	mu       sync.Mutex
	hs       *http.Server
	streams  map[*stream]struct{}
	sessions map[string]*session
	requests map[string]*Request
	calls    []WireCall
	mcp      []any
	skills   []any
	cold     map[string]map[string]int // the directories not loaded: the calls of each catalog so far
	pageSize int
	seq      int  // of the ids it makes
	stopping bool // Pause: the service is stopping
}

// stream is a client reading the events.
type stream struct {
	events chan []byte
	drop   chan struct{} // closed to break it
	once   sync.Once
}

func (st *stream) close() { st.once.Do(func() { close(st.drop) }) }

// session is a session of the service.
type session struct {
	id, dir string
	info    map[string]any // as GET /api/session/{id} answers it
	seq     int            // of its durable events

	items        map[string]map[string]any // the inputs by id, as their call answered
	inbox        []inboxItem               // waiting for the model
	wake         bool                      // an input of the inbox asked for a turn
	turn         bool
	step         string            // the assistant message of the step going
	content      []any             // of the step going: its texts and tools
	tool         string            // the tool call going
	tools        map[string]string // the names of the tool calls by id
	tokens       Tokens            // accrued
	cost         float64
	history      []map[string]any // oldest first
	instructions map[string]string
	env          map[string]string // of PUT environment; nil — none put
	attempt      int               // of the request of the step going
	noRoute      string            // the message the next turn fails with, before a step
	lastText     string            // of the model, in the turn going
	subagent     string            // the description of the task of a subagent's session
}

// inboxItem is an input waiting in the inbox.
type inboxItem struct {
	id, typ, text, description string
	metadata                   any
	delivery                   string
}

// Tokens are the tokens of a step of the model, or of a session accrued:
// opencode.Tokens written flat, for a test to give them in a line. This
// package may not import opencode, whose tests use it.
type Tokens struct {
	Input, Output, Reasoning, CacheRead, CacheWrite int
}

func (t Tokens) add(u Tokens) Tokens {
	return Tokens{t.Input + u.Input, t.Output + u.Output, t.Reasoning + u.Reasoning, t.CacheRead + u.CacheRead, t.CacheWrite + u.CacheWrite}
}

func (t Tokens) json() map[string]any {
	return map[string]any{
		"input": t.Input, "output": t.Output, "reasoning": t.Reasoning,
		"cache": map[string]any{"read": t.CacheRead, "write": t.CacheWrite},
	}
}

// Permission is what a tool call asks for: Action over Resources, in the
// words of the rules of the service — "shell" over a command, "read" or "edit"
// over a path, the name of an MCP tool over "*", as the live 2.5.1 asks.
type Permission struct {
	Action    string
	Resources []string
	// Tool is the name of the tool that calls, empty for Action — as with a
	// tool of an MCP server; Input is what it is called with.
	Tool  string
	Input map[string]any
	// Message is what the plugin that asked said.
	Message string
}

// Request is a request for permission of a tool call: the first answer — of
// a client or of the TUI — decides, a later one gets 404.
type Request struct {
	ID        string
	SessionID string
	Permission

	call   string // the id of the tool call that asks
	answer chan Answer
	done   bool
}

// Answer is the answer to a request.
type Answer struct {
	Decision string `json:"decision"`
	Message  string `json:"message,omitempty"`
}

// Reply is the answer of a client to the request; none in timeout fails the
// test.
func (r *Request) Reply(t testing.TB, timeout time.Duration) Answer {
	t.Helper()
	select {
	case a := <-r.answer:
		return a
	case <-time.After(timeout):
		t.Fatalf("opencodetest: no answer to %s in %s", r.ID, timeout)

		return Answer{}
	}
}

// Replied is the answer of a client to the request, if there is one.
func (r *Request) Replied() (Answer, bool) {
	select {
	case a := <-r.answer:
		return a, true
	default:
		return Answer{}, false
	}
}

// Completion is how a step the model ends its work with ends: its text, and
// the tokens and cost of the step, which the message of the history has too.
type Completion struct {
	Text   string
	Tokens Tokens
	Cost   float64
}

// NewService starts a test service; it stops at the end of the test.
func NewService(t testing.TB) *Service {
	t.Helper()
	tm, err := loadTemplates()
	version := record.Release(records, serviceDir)
	if err != nil {
		t.Fatal(err)
	}
	if m := tm.missing(); len(m) > 0 {
		t.Fatalf("opencodetest: the records of the service of %s lack %v", version, m)
	}
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("opencodetest: %v", err)
	}
	s := &Service{
		URL: "http://" + ln.Addr().String(), Password: "test-password", Version: version, Dir: t.TempDir(),
		t: t, tm: tm, addr: ln.Addr().String(),
		streams: map[*stream]struct{}{}, sessions: map[string]*session{}, requests: map[string]*Request{},
		mcp: []any{}, cold: map[string]map[string]int{}, pageSize: defaultPageSize,
	}
	s.serve(ln)
	t.Cleanup(s.Crash)

	return s
}

// Start starts the service again after Crash, on its address, with the
// sessions it had.
func (s *Service) Start() error {
	ln, err := (&net.ListenConfig{}).Listen(context.Background(), "tcp", s.addr)
	if err != nil {
		return fmt.Errorf("opencodetest: %w", err)
	}
	s.mu.Lock()
	s.stopping = false
	s.mu.Unlock()
	s.serve(ln)

	return nil
}

func (s *Service) serve(ln net.Listener) {
	mux := http.NewServeMux()
	for pattern, h := range map[string]func(r *http.Request, body []byte) reply{
		"GET " + infoPath:                                               s.info,
		"POST /api/session":                                             s.createSession,
		"GET /api/session/active":                                       s.active,
		"GET /api/session/{id}":                                         s.ofSession(s.getSession),
		"PATCH /api/session/{id}":                                       s.ofSession(s.updateSession),
		"DELETE /api/session/{id}":                                      s.ofSession(s.deleteSession),
		"POST /api/session/{id}/prompt":                                 s.ofSession(s.input(inputUser)),
		"POST /api/session/{id}/synthetic":                              s.ofSession(s.input(inputSynthetic)),
		"POST /api/session/{id}/interrupt":                              s.ofSession(s.interrupt),
		"POST /api/session/{id}/model":                                  s.ofSession(s.switchModel),
		"PUT /api/session/{id}/environment":                             s.ofSession(s.putEnvironment),
		"GET /api/session/{id}/message":                                 s.ofSession(s.messages),
		"GET /api/permission/request":                                   s.pending,
		"GET /api/model":                                                s.models,
		"GET /api/mcp":                                                  s.mcpServers,
		"GET /api/skill":                                                s.skillList,
		"POST /api/session/{id}/permission/{requestID}/reply":           s.answerRequest,
		"PUT /api/experimental/session/{id}/instructions/entries/{key}": s.ofSession(s.putInstruction),
		"POST /api/location/reload":                                     s.reload,
	} {
		mux.Handle(pattern, s.handle(h))
	}
	mux.HandleFunc("GET /api/event", s.events)

	hs := &http.Server{Handler: s.auth(mux), ReadHeaderTimeout: time.Second}
	s.mu.Lock()
	s.hs = hs
	s.mu.Unlock()
	go func() { _ = hs.Serve(ln) }()
}

// Crash is the service killed: the streams break, the turns going end
// without an end, the requests are gone. The sessions stay, as on disk.
func (s *Service) Crash() {
	s.mu.Lock()
	hs := s.hs
	s.hs, s.requests = nil, map[string]*Request{}
	for _, sess := range s.sessions {
		sess.turn, sess.wake, sess.step, sess.tool, sess.content = false, false, "", "", nil
	}
	s.mu.Unlock()
	if hs != nil {
		_ = hs.Close()
	}
	s.DropStreams()
}

// DropStreams breaks the streams of events; the service lives on, and so do
// its turns.
func (s *Service) DropStreams() {
	s.mu.Lock()
	streams := slices.Collect(maps.Keys(s.streams))
	s.mu.Unlock()
	for _, st := range streams {
		st.close()
	}
}

// Pause is the service stopping, as a live one is while a command of a turn
// holds it (2.5.1): the streams break, and until Resume or Start a stream and
// every call is refused with 503 {"code":"service_stopping"} — but for the
// info of the service, which it gives with 503: opencode.FindService says
// ErrServiceBusy. The events of the time between are lost to the clients, as
// they are to the clients of a live service.
func (s *Service) Pause() {
	s.mu.Lock()
	s.stopping = true
	s.mu.Unlock()
	s.DropStreams()
}

// Resume ends Pause: the service takes streams again.
func (s *Service) Resume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stopping = false
}

// Streams is how many streams of events are open.
func (s *Service) Streams() int {
	s.mu.Lock()
	defer s.mu.Unlock()

	return len(s.streams)
}

// Heartbeat sends the comment the service sends every 15 seconds to every
// stream.
func (s *Service) Heartbeat() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.send(frame(": ", []byte("heartbeat")))
}

// Calls are the calls of the clients so far, in order; the stream of events
// is not one.
func (s *Service) Calls() []WireCall {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.calls)
}

// WriteServiceFile writes the service.json of the service into the state
// directory state — XDG_STATE_HOME — as a live service does, and gives its
// path.
func (s *Service) WriteServiceFile(state string) string {
	s.t.Helper()
	file := filepath.Join(state, "opencode", "service.json")
	data, err := json.Marshal(map[string]any{"version": s.Version, "url": s.URL, "pid": os.Getpid(), "password": s.Password})
	if err == nil {
		err = os.MkdirAll(filepath.Dir(file), 0o700)
	}
	if err == nil {
		err = os.WriteFile(file, data, 0o600)
	}
	if err != nil {
		s.t.Fatalf("opencodetest: %v", err)
	}

	return file
}

// SetPageSize is how many messages a page of the history holds when the
// client does not say.
func (s *Service) SetPageSize(n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pageSize = n
}

// AddMCP is an MCP server of the service: status is "connected", "failed",
// "disabled"…, errText the reason of a failed one.
func (s *Service) AddMCP(name, status, errText string) {
	st := map[string]any{keyStatus: status}
	if errText != "" {
		st[keyError] = errText
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mcp = append(s.mcp, map[string]any{keyName: name, keyStatus: st})
}

// AddSkill adds a skill the service offers in every directory: its SKILL.md
// at path.
func (s *Service) AddSkill(id, name, description, path string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.skills = append(s.skills, map[string]any{"id": id, keyName: name, "description": description, "path": path, keyContent: ""})
}

// Cold makes dir a directory the service has not loaded, as a live one
// answers for it (2.5.1) and as every directory is after a reload: the first
// answer of each of its catalogs — the MCP
// servers, the skills, the models — is empty, as the live service loads the
// directory in the background; then the MCP servers are pending at the next
// call, and as AddMCP set them from the call after.
func (s *Service) Cold(dir string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cold[dir] = map[string]int{}
}

// coldCall counts a call of catalog of the directory of r, and gives how
// many there were with it if the directory is cold; 0 — it is not.
func (s *Service) coldCall(r *http.Request, catalog string) int {
	calls := s.cold[cmp.Or(dirOf(r), s.Dir)]
	if calls == nil {
		return 0
	}
	calls[catalog]++

	return calls[catalog]
}

// Environment is the environment a client put for the commands of the
// session id, if one did.
func (s *Service) Environment(id string) (map[string]string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[id]; sess != nil && sess.env != nil {
		return maps.Clone(sess.env), true
	}

	return nil, false
}

// AddSession is a session made elsewhere — in the TUI — in dir, and gives
// its id.
func (s *Service) AddSession(dir string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess, created := s.newSession(map[string]any{keyLocation: map[string]any{keyDirectory: dir}})
	if sess == nil {
		return ""
	}
	created()

	return sess.id
}

// Active tells that the session id has a turn going.
func (s *Service) Active(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()

	return s.sessions[id] != nil && s.sessions[id].turn
}

// Instruction is the entry key of the instructions of the session id.
func (s *Service) Instruction(id, key string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if sess := s.sessions[id]; sess != nil {
		v, ok := sess.instructions[key]

		return v, ok
	}

	return "", false
}

// HumanPrompt is a person writing in the TUI: the input starts a turn, or
// goes to the model after the step going. It gives the id of the input.
func (s *Service) HumanPrompt(id, text string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	if sess == nil {
		s.t.Errorf("opencodetest: no session %s", id)

		return ""
	}
	item := inboxItem{id: s.newID("msg"), typ: inputUser, text: text, delivery: deliverySteer}
	s.enqueue(sess, item, true)

	return item.id
}

// Text is the model writing text in the step going.
func (s *Service) Text(id, text string) {
	s.inTurn(id, func(sess *session) { s.text(sess, text) })
}

func (s *Service) text(sess *session, text string) {
	sess.lastText = text
	data := map[string]any{keyStep: sess.step, "ordinal": 0}
	s.emit(sess, "session.text.started", data)
	s.emit(sess, "session.text.delta", with(data, "delta", text))
	s.emit(sess, "session.text.ended", with(data, keyText, text))
	sess.content = append(sess.content, map[string]any{keyType: partText, keyText: text})
}

// Command is the model calling the shell in the step going; it gives the id
// of the tool call.
func (s *Service) Command(id, command string) string {
	return s.Tool(id, toolShell, shellInput(command))
}

// Tool is the model calling the tool name with input in the step going — a
// tool of opencode or of an MCP server, by its name in opencode; it gives the
// id of the tool call.
func (s *Service) Tool(id, name string, input map[string]any) string {
	var tool string
	s.inTurn(id, func(sess *session) { tool = s.tool(sess, name, input) })

	return tool
}

func shellInput(command string) map[string]any { return map[string]any{"command": command} }

func (s *Service) tool(sess *session, name string, input map[string]any) string {
	tool := "call-" + s.newID("")
	// The test may change its map later; the history is read under the lock.
	input = maps.Clone(input)
	if input == nil {
		input = map[string]any{}
	}
	sess.tools[tool] = name
	text, _ := json.Marshal(input)
	data := map[string]any{keyStep: sess.step, "id": tool}
	s.emit(sess, "session.tool.input.started", with(data, keyName, name))
	s.emit(sess, "session.tool.input.ended", with(data, keyText, string(text)))
	s.emit(sess, "session.tool.called", with(with(data, "input", input), keyExecuted, false))
	sess.tool = tool
	sess.content = append(sess.content, map[string]any{
		keyType: "tool", "id": tool, keyName: name, keyExecuted: false, "state": map[string]any{keyStatus: "running", "input": input},
	})

	return tool
}

// ToolDone ends the tool call tool of the session id well, with output. The
// metadata of the call — its exit code — is the shell's; the records have no
// other tool's, so other calls end without it.
func (s *Service) ToolDone(id, tool, output string) {
	s.inTurn(id, func(sess *session) { s.toolDone(sess, tool, output) })
}

func (s *Service) toolDone(sess *session, tool, output string) {
	var meta any = removed{}
	if sess.tools[tool] == toolShell {
		meta = map[string]any{keyStatus: "completed", "truncated": false, "exit": 0}
	}
	s.emit(sess, "session.tool.success", map[string]any{
		keyStep: sess.step, "id": tool, keyContent: []any{map[string]any{keyType: partText, keyText: output}},
		keyMetadata: meta,
	})
	if sess.tool == tool {
		sess.tool = ""
	}
}

// toolFailed fails the tool call tool of the step going: errType and msg are
// its error, for the model to read. Only an interrupted shell is recorded
// with metadata — of its output file — so the other failures have none.
func (s *Service) toolFailed(sess *session, tool, errType, msg string) {
	data := map[string]any{
		keyStep: sess.step, "id": tool, keyExecuted: false,
		keyError: map[string]any{keyType: errType, keyMessage: msg},
	}
	if errType != errInterrupted || sess.tools[tool] != toolShell {
		data[keyMetadata] = removed{}
	}
	s.emit(sess, "session.tool.failed", data)
	if sess.tool == tool {
		sess.tool = ""
	}
}

// Step ends the step going for the tools it called — the turn goes on with
// the next one, which gets the inputs steered into the turn — with its tokens
// and cost.
func (s *Service) Step(id string, tokens Tokens, cost float64) {
	s.inTurn(id, func(sess *session) {
		s.endStep(sess, "tool-calls", tokens, cost)
		s.deliver(sess, sess.steered())
		s.startStep(sess)
	})
}

// Complete is the model ending its work: its text, the last step, the usage,
// the end of the turn. An input the model has not got yet — steered into the
// turn meanwhile, or the next of the queue — keeps the turn going with a step
// for it, as in a live one, and the turn ends with the next Complete.
func (s *Service) Complete(id string, c Completion) {
	s.inTurn(id, func(sess *session) {
		if c.Text != "" {
			s.text(sess, c.Text)
		}
		s.endStep(sess, "stop", c.Tokens, c.Cost)
		in := sess.steered()
		if len(in) == 0 && sess.wake {
			in = sess.inbox[:min(1, len(sess.inbox))]
		}
		if len(in) > 0 {
			s.deliver(sess, in)
			s.startStep(sess)

			return
		}
		s.endTurn(sess, "session.execution.succeeded", nil, outcomeSucceeded)
	})
}

// Fail ends the turn going with an error of the provider, as the live
// service does for one it does not retry — a 401: the step fails, then the
// turn. errType is the type of the error, "provider.auth", "provider.quota"…
func (s *Service) Fail(id, errType, message string) {
	s.inTurn(id, func(sess *session) {
		e := map[string]any{keyType: errType, keyMessage: message}
		s.emit(sess, stepFailed, map[string]any{keyStep: sess.step, keyError: e, keyTokens: removed{}, keyRawFinish: removed{}, keyCost: removed{}})
		s.assistantMessage(sess, keyError, map[string]any{keyError: e, keyTokens: removed{}, keyCost: removed{}})
		s.failTurn(sess, errType, message)
	})
}

// failTurn ends the turn going with an error of the provider.
func (s *Service) failTurn(sess *session, errType, message string) {
	s.endTurn(sess, "session.execution.failed", map[string]any{keyError: map[string]any{keyType: errType, keyMessage: message}}, outcomeFailed)
}

// NoRoute fails the next turn of the session id before its first step, with
// provider.no-route and message, as the live service fails a turn whose
// model it cannot route: "Model unavailable: <provider>/<model>". The
// turn has no step and names no model.
func (s *Service) NoRoute(id, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	if sess == nil {
		s.t.Errorf("opencodetest: no session %s", id)

		return
	}
	sess.noRoute = message
}

// Retry is a request of the step going that the provider failed and
// opencode retries by itself: the retry of the attempt to come, then the
// same step started again. errType is of the error — "provider.rate-limit"
// for a 429, "provider.internal" for a 5xx —, status the provider's.
func (s *Service) Retry(id, errType, message string, status int) {
	s.inTurn(id, func(sess *session) {
		sess.attempt++
		s.emit(sess, "session.retry.scheduled", map[string]any{
			keyStep: sess.step, "attempt": sess.attempt, "at": time.Now().Add(time.Second).UnixMilli(),
			keyError: map[string]any{keyType: errType, keyMessage: message, keyStatus: status},
		})
		s.stepStarted(sess)
	})
}

// SubAgent is the model of the session id calling a subagent in the step
// going, as the live service runs one (2.5.1): the call of the tool subagent
// ends at once — the subagent works in the background — and a session of
// the subagent starts, its parent id, agent agent, title description, the
// rules and the model of id, with a turn on prompt. It gives the id of the
// subagent's session: the test goes on with its turn. When that turn
// completes, the session id gets the subagent's last text as a synthetic
// input, <background-result …>, which starts a turn. A turn of the subagent
// that fails or is interrupted sends nothing: the records have none.
func (s *Service) SubAgent(id, agent, description, prompt string) string {
	var child string
	s.inTurn(id, func(sess *session) {
		tool := s.tool(sess, toolSubagent, map[string]any{keyAgent: agent, "description": description, "prompt": prompt})
		in := map[string]any{
			keyParentID: sess.id, keyAgent: agent, keyTitle: description, keyModel: s.model(sess),
		}
		sub, created := s.newSession(in)
		if sub == nil {
			return
		}
		child, sub.subagent = sub.id, description
		created()
		s.enqueue(sub, inboxItem{id: s.newID("msg"), typ: inputUser, text: subagentPrompt + prompt, delivery: deliverySteer}, false)
		s.toolDone(sess, tool, fmt.Sprintf(subagentStarted, sub.id))
		s.beginTurn(sub)
	})

	return child
}

// The texts of opencode 2.5.1 about a subagent: to the subagent before its
// task, to the model that called it, and its result to that model.
const (
	subagentPrompt  = "You are a subagent spawned by another session.\n"
	subagentStarted = "The subagent is working in the background (sessionID: %s). You will receive a <background-result kind=\"subagent\"> message when it goes idle, and again after each later round of work.\n" +
		"DO NOT sleep, poll, proactively check on its progress, or duplicate this subagent's work.\n" +
		"Work on non-overlapping tasks, or briefly tell the user what you launched and end your response.\n" +
		"To send it follow-ups or change its instructions while it runs, call subagent again with this sessionID."
	subagentResult = "<background-result kind=\"subagent\" sessionID=\"%s\" state=\"" + outcomeCompleted + "\" description=\"%s\">\n%s\n</background-result>"
)

// subagentDone gives the parent of the subagent's session sess the result
// of its turn.
func (s *Service) subagentDone(sess *session) {
	parentID, _ := sess.info[keyParentID].(string)
	parent := s.sessions[parentID]
	if parent == nil {
		return
	}
	agent, _ := sess.info[keyAgent].(string)
	if agent != "" {
		agent = strings.ToUpper(agent[:1]) + agent[1:] // the records name general General
	}
	s.enqueue(parent, inboxItem{
		id: s.newID("msg"), typ: inputSynthetic, delivery: deliverySteer,
		text: fmt.Sprintf(subagentResult, sess.id, sess.subagent, sess.lastText), description: sess.subagent,
		metadata: map[string]any{"source": toolSubagent, "childID": sess.id, keyAgent: agent, "state": outcomeCompleted},
	}, true)
}

// Ask is the model calling the shell with command under a rule that asks:
// the tool call starts and waits for the answer to the request. A compound
// command asks with a resource for each of its commands: AskTool.
func (s *Service) Ask(id, command string) *Request {
	return s.AskTool(id, Permission{Action: toolShell, Resources: []string{command}, Input: shellInput(command)})
}

// AskTool is the model calling a tool under a rule — of the config or of a
// plugin — that asks: the tool call starts and waits for the answer to the
// request.
func (s *Service) AskTool(id string, p Permission) *Request {
	r := &Request{SessionID: id, Permission: p, answer: make(chan Answer, 1)}
	s.inTurn(id, func(sess *session) {
		r.ID, r.call = s.newID("per"), s.tool(sess, cmp.Or(p.Tool, p.Action), p.Input)
		s.requests[r.ID] = r
		// The event is made of a recorded request of the shell: what this
		// one has not must not come from that one.
		data := s.requestJSON(r, sess)
		for _, k := range []string{"save", keyMessage} {
			if _, ok := data[k]; !ok {
				data[k] = removed{}
			}
		}
		s.emit(sess, "permission.asked", data)
	})

	return r
}

// AnswerInTUI is a person answering the request in the TUI first: the
// answer of a client after it gets 404.
func (s *Service) AnswerInTUI(r *Request, decision string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.settle(r) {
		s.decided(r, Answer{Decision: decision})
	}
}

// settle takes the first answer to r: the request is gone. It tells that
// this one is the first.
func (s *Service) settle(r *Request) bool {
	if r.done || s.requests[r.ID] != r {
		return false
	}
	r.done = true
	delete(s.requests, r.ID)

	return true
}

// decided are the events of the answer a to r: an allow lets the turn go
// on; a reject with a message fails the tool call, the message for the
// model to read; a reject without one declines the call and stops the turn.
func (s *Service) decided(r *Request, a Answer) {
	sess := s.sessions[r.SessionID]
	if sess == nil {
		return
	}
	s.emit(sess, "permission.replied", map[string]any{"requestID": r.ID, "reply": a.Decision})
	if a.Decision != replyReject || !sess.turn {
		return
	}
	if a.Message != "" {
		s.toolFailed(sess, r.call, "permission.rejected", a.Message)

		return
	}
	s.halt(sess, r.call, reasonUser, errAborted, "The user declined this tool call")
}

// inTurn runs fn, under the lock, on the session id with a turn going; the
// test fails without one.
func (s *Service) inTurn(id string, fn func(*session)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sess := s.sessions[id]
	if sess == nil || !sess.turn {
		s.t.Errorf("opencodetest: no turn going in %s", id)

		return
	}
	fn(sess)
}

// sessionHandler is a handler of a call of a session: the session of the id
// of its path.
type sessionHandler func(sess *session, r *http.Request, body []byte) reply

// ofSession is h on the session of the path of a call; a session not there
// is SessionNotFoundError.
func (s *Service) ofSession(h sessionHandler) func(*http.Request, []byte) reply {
	return func(r *http.Request, body []byte) reply {
		id := r.PathValue("id")
		sess := s.sessions[id]
		if sess == nil {
			return s.noSession(id)
		}

		return h(sess, r, body)
	}
}

// dropRequests forgets the requests of sess: a late answer is not found.
func (s *Service) dropRequests(sess *session) {
	maps.DeleteFunc(s.requests, func(_ string, r *Request) bool { return r.SessionID == sess.id })
}

// reply is what a handler answers: the status, the body — JSON, nil for
// none — and the events to send after the answer.
type reply struct {
	status int
	body   any
	after  func()
}

// handle records a call and answers it; the events of the call go out after
// the answer, as the live service sends them.
func (s *Service) handle(h func(r *http.Request, body []byte) reply) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		c := WireCall{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Dir: dirOf(r)}
		if json.Valid(body) {
			c.Body = body
		}
		// The answer is encoded under the lock: its maps are of the sessions,
		// which the next call and the test change.
		s.mu.Lock()
		s.calls = append(s.calls, c)
		rp := reply{status: http.StatusServiceUnavailable, body: stoppingBody}
		if !s.stopping || r.URL.Path == infoPath {
			rp = h(r, body)
		}
		var out []byte
		if rp.body != nil {
			var err error
			if out, err = json.Marshal(rp.body); err != nil {
				s.t.Errorf("opencodetest: %v", err)
				rp.status, out = http.StatusInternalServerError, nil
			}
		}
		s.mu.Unlock()

		if out != nil {
			w.Header().Set("Content-Type", "application/json")
		}
		w.WriteHeader(rp.status)
		_, _ = w.Write(out)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		if rp.after != nil {
			s.mu.Lock()
			rp.after()
			s.mu.Unlock()
		}
	})
}

// stoppingBody is the answer of a service that is stopping.
var stoppingBody = map[string]any{"code": "service_stopping"}

// auth lets in the calls with the Basic login of the service.
func (s *Service) auth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, ok := r.BasicAuth(); !ok || u != basicUser || p != s.Password {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"_tag":"UnauthorizedError","message":"Unauthorized"}`))

			return
		}
		next.ServeHTTP(w, r)
	})
}

// events serves a stream: server.connected first, then the events of every
// session, until the client goes or the stream is dropped.
func (s *Service) events(w http.ResponseWriter, r *http.Request) {
	f, _ := w.(http.Flusher)
	st := &stream{events: make(chan []byte, 4096), drop: make(chan struct{})}
	s.mu.Lock()
	if s.hs == nil {
		s.mu.Unlock()

		return
	}
	if s.stopping {
		s.mu.Unlock()
		w.Header().Set("Retry-After", "1")
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(stoppingBody)

		return
	}
	connected, err := s.tm.object("server.connected", map[string]any{"id": s.newID("evt"), "data.stream": s.newID("")})
	if err == nil {
		s.streams[st] = struct{}{}
	}
	s.mu.Unlock()
	if err != nil {
		s.t.Errorf("%v", err)
		w.WriteHeader(http.StatusInternalServerError)

		return
	}
	defer func() {
		s.mu.Lock()
		delete(s.streams, st)
		s.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	first, _ := json.Marshal(connected)
	write := func(frame []byte) bool {
		if _, err := w.Write(frame); err != nil {
			return false
		}
		if f != nil {
			f.Flush()
		}

		return true
	}
	if !write(frame("data: ", first)) {
		return
	}
	for {
		select {
		case fr := <-st.events:
			if !write(fr) {
				return
			}
		case <-st.drop:
			return
		case <-r.Context().Done():
			return
		}
	}
}

// frame is the frame of SSE of a line: an event, "data: " and its JSON, or a
// comment, ": " and its text.
func frame(prefix string, line []byte) []byte {
	return fmt.Appendf(nil, "%s%s\n\n", prefix, line)
}

// send puts a frame on every stream, the same slice: a stream only writes
// it. A stream too slow to take it is dropped, as a client that does not
// read.
func (s *Service) send(fr []byte) {
	for st := range s.streams {
		select {
		case st.events <- fr:
		default:
			st.close()
		}
	}
}

// removed is the value of a field of data that emit takes out of the
// template: what the recorded event had and this one has not.
type removed struct{}

// emit sends the event typ of the session sess with the fields of data,
// paths of dots under data, changed.
func (s *Service) emit(sess *session, typ string, data map[string]any) {
	set := map[string]any{"id": s.newID("evt"), keyCreated: time.Now().UnixMilli()}
	var drop []string
	for k, v := range data {
		if v == (removed{}) {
			drop = append(drop, k)

			continue
		}
		set["data."+k] = v
	}
	m, err := s.tm.object(typ, set)
	if err != nil {
		s.t.Errorf("%v", err)

		return
	}
	if d, ok := m[keyData].(map[string]any); ok {
		for _, k := range drop {
			delete(d, k)
		}
		if sess != nil {
			d[keySessionID] = sess.id
		}
	}
	if sess != nil {
		if _, ok := m[keyLocation]; ok {
			m[keyLocation] = map[string]any{keyDirectory: sess.dir}
		}
		if d, ok := m["durable"].(map[string]any); ok {
			sess.seq++
			d["aggregateID"], d["seq"] = sess.id, sess.seq
		}
	}
	line, err := json.Marshal(m)
	if err != nil {
		s.t.Errorf("opencodetest: %v", err)

		return
	}
	s.send(frame("data: ", line))
}

// with is a copy of m with k set to v.
func with(m map[string]any, k string, v any) map[string]any {
	c := maps.Clone(m)
	c[k] = v

	return c
}

// newID is an id of the service: prefix_ and a number that grows, as the
// ids of opencode sort by time. An empty prefix gives the number alone.
func (s *Service) newID(prefix string) string {
	s.seq++
	id := fmt.Sprintf("%012x%014d", time.Now().UnixMilli(), s.seq)
	if prefix == "" {
		return id
	}

	return prefix + "_" + id
}

func (s *Service) noSession(id string) reply {
	return s.notFound("SessionNotFoundError", map[string]any{keySessionID: id, keyMessage: "Session not found: " + id})
}

// notFound is the error tag of the records with the fields of set.
func (s *Service) notFound(tag string, set map[string]any) reply {
	m, err := s.tm.object(tag, set)
	if err != nil {
		return failed(err)
	}

	return reply{status: http.StatusNotFound, body: m}
}

// failed is the answer of a template the records lack.
func failed(err error) reply {
	return reply{status: http.StatusInternalServerError, body: map[string]any{keyMessage: err.Error()}}
}

// bad is the refusal of a call the schema of the service does not take.
func bad(err error) reply {
	return refusal(http.StatusBadRequest, "InvalidRequestError", err.Error())
}

func refusal(status int, tag, message string) reply {
	return reply{status: status, body: map[string]any{"_tag": tag, keyMessage: message}}
}

func (s *Service) info(*http.Request, []byte) reply {
	status := http.StatusOK
	if s.stopping {
		status = http.StatusServiceUnavailable
	}

	return reply{status: status, body: map[string]any{"version": s.Version, "pid": os.Getpid()}}
}

func (s *Service) createSession(_ *http.Request, body []byte) reply {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return bad(err)
	}
	id, _ := in["id"].(string)
	switch {
	case id != "" && !strings.HasPrefix(id, idSession):
		return bad(fmt.Errorf("an id of a session begins with %q: %s", idSession, id))
	case id != "" && s.sessions[id] != nil:
		return reply{status: http.StatusOK, body: map[string]any{keyData: s.sessions[id].info}}
	}
	if parent, _ := in[keyParentID].(string); parent != "" && s.sessions[parent] == nil {
		return s.noSession(parent)
	}
	sess, created := s.newSession(in)
	if sess == nil {
		return reply{status: http.StatusInternalServerError}
	}

	return reply{status: http.StatusOK, body: map[string]any{keyData: sess.info}, after: created}
}

// newSession makes a session of in — the body of a create — and gives the
// sending of its session.created. A child is at the location of its parent,
// and takes the metadata and the rules of the parent for those it has not.
func (s *Service) newSession(in map[string]any) (*session, func()) {
	id, _ := in["id"].(string)
	if id == "" {
		id = s.newID(idSession)
	}
	dir := s.Dir
	if loc, ok := in[keyLocation].(map[string]any); ok {
		if d, _ := loc[keyDirectory].(string); d != "" {
			dir = d
		}
	}
	parentID, _ := in[keyParentID].(string)
	if parent := s.sessions[parentID]; parent != nil {
		dir, in = parent.dir, maps.Clone(in)
		for _, k := range []string{keyMetadata, keyRules} {
			if v, ok := parent.info[k]; ok && in[k] == nil {
				in[k] = v
			}
		}
	}
	tm, err := s.tm.object("POST /api/session 200", nil)
	if err != nil {
		s.t.Errorf("%v", err)

		return nil, nil
	}
	info, _ := tm[keyData].(map[string]any)
	delete(info, "subpath") // the path of the recorded directory
	now := time.Now().UnixMilli()
	info["id"], info[keyLocation], info[keyTime] = id, map[string]any{keyDirectory: dir}, map[string]any{keyCreated: now, "updated": now}
	if t, _ := in[keyTitle].(string); t != "" {
		info[keyTitle] = t
	}
	copied := []string{keyModel, keyParentID, keyAgent, keyMetadata, keyRules}
	for _, k := range copied {
		if v, ok := in[k]; ok {
			info[k] = v
		}
	}
	sess := &session{id: id, dir: dir, info: info, items: map[string]map[string]any{}, tools: map[string]string{}, instructions: map[string]string{}}
	s.sessions[id] = sess

	return sess, func() {
		data := map[string]any{keyLocation: map[string]any{keyDirectory: dir}, keyTitle: info[keyTitle], "subpath": removed{}}
		for _, k := range copied {
			data[k] = removed{}
			if v, ok := info[k]; ok {
				data[k] = v
			}
		}
		s.emit(sess, "session.created", data)
	}
}

func (s *Service) getSession(sess *session, _ *http.Request, _ []byte) reply {
	return reply{status: http.StatusOK, body: map[string]any{keyData: sess.info}}
}

func (s *Service) updateSession(sess *session, _ *http.Request, body []byte) reply {
	var in map[string]any
	if err := json.Unmarshal(body, &in); err != nil {
		return bad(err)
	}
	for _, k := range []string{keyRules, "archived"} {
		if v, ok := in[k]; ok {
			sess.info[k] = v
		}
	}
	title, renamed := in[keyTitle].(string)
	meta, changed := in[keyMetadata]
	if renamed {
		sess.info[keyTitle] = title
	}
	if changed {
		sess.info[keyMetadata] = meta
	}

	return reply{status: http.StatusNoContent, after: func() {
		if renamed {
			s.emit(sess, "session.renamed", map[string]any{keyTitle: title})
		}
		if changed {
			s.emit(sess, "session.metadata.updated", map[string]any{keyMetadata: meta})
		}
	}}
}

// deleteSession deletes a session with its children: the turn going of each
// is interrupted, and a parent goes before its children.
func (s *Service) deleteSession(sess *session, _ *http.Request, _ []byte) reply {
	gone := []*session{sess}
	for i := 0; i < len(gone); i++ {
		delete(s.sessions, gone[i].id)
		for _, id := range slices.Sorted(maps.Keys(s.sessions)) {
			if s.sessions[id].info[keyParentID] == gone[i].id {
				gone = append(gone, s.sessions[id])
			}
		}
	}

	return reply{status: http.StatusNoContent, after: func() {
		for _, sess := range gone {
			if sess.turn {
				s.stop(sess, reasonUser)
			}
			s.dropRequests(sess)
			s.emit(sess, "session.deleted", nil)
		}
	}}
}

func (s *Service) active(*http.Request, []byte) reply {
	data := map[string]any{}
	for id, sess := range s.sessions {
		if sess.turn {
			data[id] = map[string]any{keyType: "running"}
		}
	}

	return reply{status: http.StatusOK, body: map[string]any{keyData: data}}
}

// input is the handler of a prompt or a synthetic input, of typ: it goes
// into the inbox, and starts a turn unless one is going or the client asks to
// wait.
func (s *Service) input(typ string) sessionHandler {
	return func(sess *session, _ *http.Request, body []byte) reply {
		return s.inputOf(sess, typ, body)
	}
}

func (s *Service) inputOf(sess *session, typ string, body []byte) reply {
	var in struct {
		ID          string `json:"id"`
		Text        string `json:"text"`
		Description string `json:"description"`
		Metadata    any    `json:"metadata"`
		Delivery    string `json:"delivery"`
		Resume      *bool  `json:"resume"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return bad(err)
	}
	switch in.Delivery {
	case "":
		in.Delivery = deliverySteer
	case deliverySteer, deliveryQueue:
	default:
		return bad(fmt.Errorf("a delivery %q", in.Delivery))
	}
	if in.ID == "" {
		in.ID = s.newID("msg")
	} else if !strings.HasPrefix(in.ID, idMessage) {
		return bad(fmt.Errorf("an id of an input begins with %q: %s", idMessage, in.ID))
	}
	for _, other := range s.sessions {
		item := other.items[in.ID]
		switch {
		case item == nil:
		case other != sess, item[keyType] != typ:
			return refusal(http.StatusConflict, "ConflictError", "Input ID is taken: "+in.ID)
		default:
			return reply{status: http.StatusOK, body: map[string]any{keyData: item}}
		}
	}
	it := inboxItem{id: in.ID, typ: typ, text: in.Text, description: in.Description, metadata: in.Metadata, delivery: in.Delivery}
	answer := map[string]any{
		"id": it.id, keySessionID: sess.id, keyTime: map[string]any{keyCreated: time.Now().UnixMilli()},
		keyType: typ, "payload": it.payload(), "delivery": it.delivery,
	}
	sess.items[it.id] = answer
	resume := in.Resume == nil || *in.Resume

	return reply{status: http.StatusOK, body: map[string]any{keyData: answer}, after: func() { s.enqueue(sess, it, resume) }}
}

func (it inboxItem) payload() map[string]any {
	p := map[string]any{keyText: it.text}
	if it.description != "" {
		p["description"] = it.description
	}
	if it.metadata != nil {
		p[keyMetadata] = it.metadata
	}

	return p
}

// enqueue puts an input into the inbox; resume starts a turn with it. In a
// turn going it waits: a steered one for the end of the step, a queued one
// for the last step.
func (s *Service) enqueue(sess *session, it inboxItem, resume bool) {
	s.emit(sess, "session.inbox.enqueued", map[string]any{
		"inboxID": it.id, "item": map[string]any{keyType: it.typ, "payload": it.payload(), "delivery": it.delivery},
	})
	sess.inbox = append(sess.inbox, it)
	if !resume {
		return
	}
	sess.wake = true
	if !sess.turn {
		s.beginTurn(sess)
	}
}

// steered are the inputs of the inbox for the next request to the model.
func (sess *session) steered() []inboxItem {
	var in []inboxItem
	for _, it := range sess.inbox {
		if it.delivery != deliveryQueue {
			in = append(in, it)
		}
	}

	return in
}

// beginTurn starts a turn with the inbox: the turn, the inputs delivered —
// those steered, or without any the first of the queue —, the first step.
func (s *Service) beginTurn(sess *session) {
	sess.turn, sess.lastText = true, ""
	s.emit(sess, "session.execution.started", nil)
	in := sess.steered()
	if len(in) == 0 {
		in = sess.inbox[:min(1, len(sess.inbox))]
	}
	s.deliver(sess, in)
	if msg := sess.noRoute; msg != "" {
		sess.noRoute = ""
		s.failTurn(sess, "provider.no-route", msg)

		return
	}
	s.startStep(sess)
}

// deliver gives the model the inputs in of the inbox: they go into the
// history.
func (s *Service) deliver(sess *session, in []inboxItem) {
	left := slices.DeleteFunc(slices.Clone(sess.inbox), func(it inboxItem) bool {
		return slices.ContainsFunc(in, func(d inboxItem) bool { return d.id == it.id })
	})
	for _, it := range in {
		s.emit(sess, "session.inbox.delivered", map[string]any{"inboxID": it.id})
		m, err := s.tm.object("message user", map[string]any{"id": it.id, keyTime: map[string]any{keyCreated: time.Now().UnixMilli()}, keyText: it.text, keyType: it.typ})
		if err != nil {
			s.t.Errorf("%v", err)

			continue
		}
		if it.description != "" {
			m["description"] = it.description
		}
		delete(m, keyMetadata) // of the recorded one
		if it.metadata != nil {
			m[keyMetadata] = it.metadata
		}
		sess.history = append(sess.history, m)
	}
	sess.inbox = left
}

func (s *Service) model(sess *session) map[string]any {
	m := map[string]any{"variant": "default"}
	if ref, ok := sess.info[keyModel].(map[string]any); ok {
		m["id"], m["providerID"] = ref["id"], ref["providerID"]
	}

	return m
}

// agentOf is the agent of the steps of sess: a subagent's, or build.
func agentOf(sess *session) string {
	agent, _ := sess.info[keyAgent].(string)

	return cmp.Or(agent, agentBuild)
}

func (s *Service) startStep(sess *session) {
	sess.step, sess.content, sess.attempt = s.newID("msg"), nil, 1
	s.stepStarted(sess)
}

// stepStarted is the request of the step going: a new step, or one the
// provider failed, again.
func (s *Service) stepStarted(sess *session) {
	s.emit(sess, "session.step.started", map[string]any{
		keyAgent: agentOf(sess), keyModel: s.model(sess), keyStep: sess.step, "started": time.Now().UnixMilli(),
	})
}

// endStep ends the step going: its message goes into the history, its
// usage into the session's.
func (s *Service) endStep(sess *session, finish string, tokens Tokens, cost float64) {
	s.emit(sess, "session.step.ended", map[string]any{
		keyStep: sess.step, "finish": finish, keyRawFinish: finish, keyTokens: tokens.json(), keyCost: cost,
	})
	s.addUsage(sess, tokens, cost)
	s.assistantMessage(sess, finish, map[string]any{keyTokens: tokens.json(), keyCost: cost})
}

func (s *Service) addUsage(sess *session, tokens Tokens, cost float64) {
	sess.tokens, sess.cost = sess.tokens.add(tokens), sess.cost+cost
	sess.info[keyTokens], sess.info[keyCost] = sess.tokens.json(), sess.cost
	s.emit(sess, "session.usage.updated", map[string]any{keyCost: sess.cost, keyTokens: sess.tokens.json()})
}

// assistantMessage puts the step going, ended, into the history, with what
// its end says: the tokens and the cost of a good one, the error of a failed.
func (s *Service) assistantMessage(sess *session, finish string, end map[string]any) {
	now := time.Now().UnixMilli()
	m, err := s.tm.object("message assistant", map[string]any{
		"id": sess.step, keyAgent: agentOf(sess), keyModel: s.model(sess), "finish": finish, keyRawFinish: finish,
		keyContent: append([]any{}, sess.content...), keyTime: map[string]any{keyCreated: now, "completed": now},
	})
	if err != nil {
		s.t.Errorf("%v", err)

		return
	}
	for k, v := range end {
		if v == (removed{}) {
			delete(m, k)
		} else {
			m[k] = v
		}
	}
	sess.history = append(sess.history, m)
	sess.step, sess.content = "", nil
}

// endTurn ends the turn going with the event typ and the outcome of the
// session; an input left in the inbox starts the next turn, unless this one
// was interrupted: then it waits for the next input that starts one.
func (s *Service) endTurn(sess *session, typ string, data map[string]any, outcome string) {
	s.emit(sess, typ, data)
	sess.turn, sess.tool = false, ""
	sess.info["outcome"] = outcome
	m, err := s.tm.object("message idle", map[string]any{"id": s.newID("msg"), "outcome": outcome, keyTime: map[string]any{keyCreated: time.Now().UnixMilli()}})
	if err != nil {
		s.t.Errorf("%v", err)
	} else {
		sess.history = append(sess.history, m)
	}
	if outcome == outcomeSucceeded && sess.subagent != "" {
		s.subagentDone(sess)
	}
	sess.wake = sess.wake && outcome != outcomeInterrupted && len(sess.inbox) > 0
	if sess.wake {
		s.beginTurn(sess)
	}
}

// interrupt stops the turn going at the call of a client.
func (s *Service) interrupt(sess *session, _ *http.Request, _ []byte) reply {
	if !sess.turn {
		return reply{status: http.StatusOK, body: map[string]any{"interrupted": false}}
	}

	return reply{status: http.StatusOK, body: map[string]any{"interrupted": true}, after: func() {
		if sess.turn {
			s.stop(sess, reasonUser)
		}
	}}
}

// Interrupt is the service stopping the turn going on its own, for reason:
// "shutdown" or "inactivity" of the schema. The events are those of the
// recorded interrupt by a client — no record has the service stop a turn
// itself — with the reason changed.
func (s *Service) Interrupt(id, reason string) {
	s.inTurn(id, func(sess *session) { s.stop(sess, reason) })
}

// stop ends the turn going as the live service does: the tool call going
// fails, then the step, then the turn.
func (s *Service) stop(sess *session, reason string) {
	s.halt(sess, sess.tool, reason, errInterrupted, "Command interrupted by the user before it started.")
}

// halt is stop with the tool call tool, if any, failing with errType and
// msg.
func (s *Service) halt(sess *session, tool, reason, errType, msg string) {
	if tool != "" {
		s.toolFailed(sess, tool, errType, msg)
	}
	s.dropRequests(sess)
	e, none := map[string]any{keyType: errAborted, keyMessage: "Step interrupted"}, Tokens{}.json()
	s.emit(sess, stepFailed, map[string]any{keyStep: sess.step, keyError: e, keyTokens: none})
	s.addUsage(sess, Tokens{}, 0)
	s.assistantMessage(sess, keyError, map[string]any{keyError: e, keyTokens: none, keyCost: 0})
	s.endTurn(sess, "session.execution.interrupted", map[string]any{"reason": reason}, outcomeInterrupted)
}

// messages is a page of the history, newest first unless the client asks for
// the oldest: the cursor keeps the order, and is refused with one. As in the
// live service, the last page with messages has a cursor too, and the page
// after it is empty without one.
func (s *Service) messages(sess *session, r *http.Request, _ []byte) reply {
	q := r.URL.Query()
	size, order, from := s.pageSize, cmp.Or(q.Get("order"), orderNewest), 0
	if l := q.Get("limit"); l != "" {
		n, err := strconv.Atoi(l)
		if err != nil || n < 1 || n > maxPageSize {
			return bad(fmt.Errorf("a limit of 1 to %d, not %q", maxPageSize, l))
		}
		size = n
	}
	if c := q.Get("cursor"); c != "" {
		if q.Has("order") {
			return refusal(http.StatusBadRequest, "InvalidCursorError", "Cursor cannot be combined with order")
		}
		raw, err := base64.RawURLEncoding.DecodeString(c)
		of, at, _ := strings.Cut(string(raw), " ")
		if err == nil {
			from, err = strconv.Atoi(at)
		}
		if err != nil {
			return refusal(http.StatusBadRequest, "InvalidCursorError", "Invalid cursor")
		}
		order = of
	}
	if order != orderNewest && order != orderOldest {
		return bad(fmt.Errorf("an order %q", order))
	}

	list := slices.Clone(sess.history)
	if typ := q.Get("type"); typ != "" {
		list = slices.DeleteFunc(list, func(m map[string]any) bool { return m[keyType] != typ })
	}
	if order == orderNewest {
		slices.Reverse(list)
	}
	page := []map[string]any{}
	var next any
	if from < len(list) {
		to := min(from+size, len(list))
		page = list[from:to]
		next = base64.RawURLEncoding.EncodeToString([]byte(order + " " + strconv.Itoa(to)))
	}

	return reply{status: http.StatusOK, body: map[string]any{keyData: page, "cursor": map[string]any{"previous": nil, "next": next}}}
}

func (s *Service) requestJSON(r *Request, sess *session) map[string]any {
	m := map[string]any{
		"id": r.ID, keySessionID: r.SessionID, "action": r.Action, "resources": append([]string{}, r.Resources...),
		"source": map[string]any{keyType: "tool", "messageID": sess.step, "id": r.call},
	}
	// "Always" would allow the first word of each command; the records have
	// the patterns of the shell only.
	if r.Action == toolShell {
		save := make([]any, 0, len(r.Resources))
		for _, c := range r.Resources {
			word, _, _ := strings.Cut(c, " ")
			save = append(save, word+" *")
		}
		m["save"] = save
	}
	if r.Message != "" {
		m[keyMessage] = r.Message
	}

	return m
}

// pending are the requests of the sessions in the directory of the call: of
// the service's own, for a call without one.
func (s *Service) pending(r *http.Request, _ []byte) reply {
	dir := cmp.Or(dirOf(r), s.Dir)
	data := []any{}
	for _, id := range slices.Sorted(maps.Keys(s.requests)) {
		req := s.requests[id]
		if sess := s.sessions[req.SessionID]; sess != nil && sess.dir == dir {
			data = append(data, s.requestJSON(req, sess))
		}
	}

	return reply{status: http.StatusOK, body: map[string]any{keyLocation: s.location(r), keyData: data}}
}

func (s *Service) answerRequest(r *http.Request, body []byte) reply {
	var a Answer
	if err := json.Unmarshal(body, &a); err != nil {
		return bad(err)
	}
	if !slices.Contains([]string{replyOnce, replyAlways, replyReject}, a.Decision) {
		return bad(fmt.Errorf("a decision %q", a.Decision))
	}
	req := s.requests[r.PathValue("requestID")]
	if req == nil || req.SessionID != r.PathValue("id") || !s.settle(req) {
		id := r.PathValue("requestID")

		return s.notFound("PermissionNotFoundError", map[string]any{"requestID": id, keyMessage: "Permission request not found: " + id})
	}
	// The answer reaches Reply after the events of the decision: a test that
	// drives the turn after Reply finds it decided. The first answer only:
	// settle took the request.
	return reply{status: http.StatusNoContent, after: func() {
		s.decided(req, a)
		req.answer <- a
	}}
}

// switchModel sets the model of a session; its next step goes to it.
func (s *Service) switchModel(sess *session, _ *http.Request, body []byte) reply {
	var in struct {
		Model map[string]any `json:"model"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.Model == nil {
		return bad(fmt.Errorf("no model: %s", body))
	}
	var previous any = removed{}
	if _, ok := sess.info[keyModel].(map[string]any); ok {
		previous = s.model(sess)
	}
	sess.info[keyModel] = in.Model

	return reply{status: http.StatusNoContent, after: func() {
		s.emit(sess, "session.model.selected", map[string]any{keyModel: in.Model, "previous": previous})
	}}
}

// putEnvironment sets the environment of the commands of a session.
func (s *Service) putEnvironment(sess *session, _ *http.Request, body []byte) reply {
	var in struct {
		Variables map[string]string `json:"variables"`
	}
	if err := json.Unmarshal(body, &in); err != nil || in.Variables == nil {
		return bad(fmt.Errorf("no variables: %s", body))
	}
	sess.env = in.Variables

	return reply{status: http.StatusNoContent}
}

func (s *Service) putInstruction(sess *session, r *http.Request, body []byte) reply {
	var in struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return bad(err)
	}
	sess.instructions[r.PathValue("key")] = in.Value

	return reply{status: http.StatusNoContent}
}

// reload loads every directory anew, as Cold says, and cancels what waits for
// a person: the call that asked fails, and its turn goes on. The test service
// loads no plugins.
func (s *Service) reload(*http.Request, []byte) reply {
	s.cold[s.Dir] = map[string]int{}
	for _, sess := range s.sessions {
		s.cold[sess.dir] = map[string]int{}
	}
	for _, c := range s.calls {
		if c.Dir != "" {
			s.cold[c.Dir] = map[string]int{}
		}
	}
	waiting := slices.SortedFunc(maps.Values(s.requests), func(a, b *Request) int { return cmp.Compare(a.ID, b.ID) })
	clear(s.requests)

	return reply{status: http.StatusNoContent, after: func() {
		for _, r := range waiting {
			if sess := s.sessions[r.SessionID]; sess != nil && sess.turn {
				s.toolFailed(sess, r.call, errAborted, "Interaction cancelled because the location shut down")
			}
		}
	}}
}

// location is the directory of a call of a directory: its header, or the
// directory of the service.
func (s *Service) location(r *http.Request) map[string]any {
	return map[string]any{keyDirectory: cmp.Or(dirOf(r), s.Dir)}
}

// dirOf is the directory of the header of r. The service URL-decodes it: a
// client escapes a path, raw UTF-8 would not come through.
func dirOf(r *http.Request) string {
	h := r.Header.Get(dirHeader)
	if dir, err := url.PathUnescape(h); err == nil {
		return dir
	}

	return h
}

func (s *Service) models(r *http.Request, _ []byte) reply {
	set := map[string]any{keyLocation: s.location(r)}
	if s.coldCall(r, "model") == 1 {
		set[keyData] = []any{}
	}
	m, err := s.tm.object("GET /api/model 200", set)
	if err != nil {
		return failed(err)
	}

	return reply{status: http.StatusOK, body: m}
}

func (s *Service) mcpServers(r *http.Request, _ []byte) reply {
	servers := slices.Clone(s.mcp)
	switch s.coldCall(r, "mcp") {
	case 1:
		servers = []any{}
	case 2:
		for i, sv := range servers {
			m, _ := sv.(map[string]any)
			servers[i] = with(m, keyStatus, map[string]any{keyStatus: "pending"})
		}
	}

	return reply{status: http.StatusOK, body: map[string]any{keyLocation: s.location(r), keyData: servers}}
}

func (s *Service) skillList(r *http.Request, _ []byte) reply {
	skills := slices.Clone(s.skills)
	if s.coldCall(r, "skill") == 1 {
		skills = []any{}
	}

	return reply{status: http.StatusOK, body: map[string]any{keyLocation: s.location(r), keyData: skills}}
}
