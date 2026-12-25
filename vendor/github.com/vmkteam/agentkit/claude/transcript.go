package claude

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"slices"
	"time"

	"github.com/vmkteam/agentkit/internal/parse"
)

// Entry is a line of a transcript: a message of the conversation — user,
// assistant, system, attachment — or of the queue of prompts, or of the
// state Claude Code keeps beside them (cost-state, last-prompt, …), which
// Raw carries. The fields here are those of the first kinds; a line has those
// of its own. turnOrigin, the queue and attachment.origin are not documented:
// the live tests keep them in sight.
type Entry struct {
	Type        string `json:"type"`
	Subtype     string `json:"subtype"` // system: stop_hook_summary, …
	UUID        string `json:"uuid"`
	ParentUUID  string `json:"parentUuid"`  // the line it follows; none for the first
	IsSidechain bool   `json:"isSidechain"` // of a subagent
	IsMeta      bool   `json:"isMeta"`      // a message Claude Code added, not the person's
	SessionID   string `json:"sessionId"`
	Timestamp   string `json:"timestamp"` // RFC 3339; Time reads it
	PromptID    string `json:"promptId"`
	// TurnOrigin is who started the turn of a user line: sdk for -p, and
	// others for a person, a peer session, a queued prompt.
	TurnOrigin string        `json:"turnOrigin"`
	Message    *EntryMessage `json:"message"`
	// ToolUseResult is the structured result of the tool a user line
	// answers: an object, blocks or a string.
	ToolUseResult json.RawMessage `json:"toolUseResult"`
	// The failed API call of a synthetic assistant line: the kind Claude
	// Code names it by (model_not_found, rate_limit, …), the HTTP status and
	// error.type of the response body.
	Error             string `json:"error"`
	IsAPIErrorMessage bool   `json:"isApiErrorMessage"`
	APIErrorStatus    int    `json:"apiErrorStatus"`
	APIErrorType      string `json:"apiErrorType"`
	// DurationMS is how long the turn took, of a system/turn_duration line:
	// the line that ends a turn of the TUI; -p writes none.
	DurationMS int `json:"durationMs"`
	// Operation is that of a queue-operation line: enqueue, dequeue, remove;
	// Content is the prompt an enqueue carries.
	Operation  string           `json:"operation"`
	Content    string           `json:"content"`
	Attachment *EntryAttachment `json:"attachment"`
	Cwd        string           `json:"cwd"`
	Version    string           `json:"version"`

	Raw json.RawMessage `json:"-"`
}

// EntryMessage is the message of a user or assistant line. Claude Code
// writes an API answer a line per content block, each with the answer's id
// and its usage so far.
type EntryMessage struct {
	ID    string `json:"id"`
	Model string `json:"model"`
	Role  string `json:"role"`
	// Content is a string — the text of a person's turn — or the blocks:
	// text, tool_use, tool_result, thinking.
	Content    json.RawMessage `json:"content"`
	StopReason string          `json:"stop_reason"` // end_turn, tool_use, max_tokens, …
	Usage      Usage           `json:"usage"`
}

// EntryAttachment is what an attachment line carries: the environment, a
// queued prompt, a reminder of the date.
type EntryAttachment struct {
	Type   string          `json:"type"`   // queued_command, environment, date, …
	Prompt json.RawMessage `json:"prompt"` // queued_command: a string or blocks
	IsMeta bool            `json:"isMeta"`
	Origin struct {
		Kind string `json:"kind"` // who queued it: human, peer, …
	} `json:"origin"`
}

// Time is the timestamp of the line; zero when it has none.
func (e Entry) Time() time.Time {
	t, _ := time.Parse(time.RFC3339Nano, e.Timestamp)

	return t
}

// Text is the text of a message: a string as it is, the text blocks joined by
// newlines.
func (m *EntryMessage) Text() string {
	if m == nil {
		return ""
	}

	return resultText(m.Content)
}

// ReadTranscript reads the lines of a transcript. A line that is not a JSON
// object — the last one cut off as Claude Code writes it — is skipped, and a
// line longer than 64 MiB is an error. To follow a transcript from its start,
// Tail it from offset 0 instead: it gives the same entries.
func ReadTranscript(r io.Reader) ([]Entry, error) {
	var entries []Entry
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, lineMax)
	for sc.Scan() {
		if e, ok := entryOf(sc.Bytes()); ok {
			entries = append(entries, e)
		}
	}
	if err := sc.Err(); err != nil {
		return entries, fmt.Errorf("claude: the transcript: %w", err)
	}

	return entries, nil
}

// lineMax is the longest line of a transcript read: a line holds a whole
// tool result, a file read included.
const lineMax = 64 << 20

func entryOf(line []byte) (Entry, bool) {
	var e Entry
	if !parse.Object(line, &e) {
		return Entry{}, false
	}
	e.Raw = bytes.Clone(bytes.TrimSpace(line))

	return e, true
}

// TurnEnded reports a transcript whose conversation stands at the end of a
// turn: after its last message of the main loop comes the line of the turn's
// duration, which the TUI writes, or that message is an answer that ended
// with end_turn and has its text. Claude Code writes an answer a line per
// block and end_turn on each of them, so the line of the thinking alone is
// not the end: the text comes next. A tool result after it, or a new prompt,
// opens the turn again. A turn that stopped otherwise — a failed API call, an
// interrupt — does not end here: that is for the caller to tell from the
// lines. Nor does an answer of -p without a text, which no line tells the end
// of.
func TurnEnded(entries []Entry) bool {
	for _, e := range slices.Backward(entries) {
		switch {
		case e.IsSidechain:
		case isTurnDuration(e):
			return true
		case e.Message == nil:
		case e.Type == lineAssistant:
			return e.Message.StopReason == "end_turn" && e.Message.Text() != ""
		case e.Type == lineUser:
			return false
		}
	}

	return false
}

// isTurnDuration is the line the TUI ends a turn with.
func isTurnDuration(e Entry) bool {
	return e.Type == "system" && e.Subtype == "turn_duration"
}

// Answers are the API answers of a transcript, each once by its id at its
// last usage, in the order they came — the subagents' in their own
// transcripts. The usage is the one the lines carry: on 2.1.346 the same on
// every line of an answer, unlike the stream's, which is the usage at its
// start.
func Answers(entries []Entry) []Message {
	var a answers
	for _, e := range entries {
		if e.Type == lineAssistant && e.Message != nil && e.Message.ID != "" && e.Message.Model != synthetic {
			a.add(Message{ID: e.Message.ID, Model: e.Message.Model, Usage: e.Message.Usage})
		}
	}

	return a.list
}

// tailEvery is how often Tail looks for new lines: a transcript grows in
// bursts, and a turn takes seconds.
const tailEvery = 200 * time.Millisecond

// Tail reads the transcript at path from offset on as Claude Code writes it,
// and gives fn each line that is a JSON object, a cut-off one once it is
// whole. It waits for the file to appear, and starts over from the top if the
// file gets shorter than offset. It returns at the end of ctx with ctx's
// error, or on an error reading the file — a line longer than 64 MiB, as in
// ReadTranscript — with the offset after the last line it read: a later Tail
// goes on from there.
func Tail(ctx context.Context, path string, offset int64, fn func(Entry)) (int64, error) {
	t := time.NewTicker(tailEvery)
	defer t.Stop()
	for {
		next, err := tailOnce(path, offset, fn)
		offset = next // the lines given before an error count
		if err != nil {
			return offset, err
		}
		select {
		case <-ctx.Done():
			return offset, fmt.Errorf("claude: tail: %w", ctx.Err())
		case <-t.C:
		}
	}
}

// tailOnce reads the whole lines after offset and returns the offset after
// them; a file not there yet is no error.
func tailOnce(path string, offset int64, fn func(Entry)) (int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return offset, nil
	}
	if err != nil {
		return offset, fmt.Errorf("claude: tail: %w", err)
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil {
		return offset, fmt.Errorf("claude: tail: %w", err)
	}
	if st.Size() < offset { // written anew
		offset = 0
	}
	if st.Size() == offset {
		return offset, nil
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return offset, fmt.Errorf("claude: tail: %w", err)
	}
	r := bufio.NewReaderSize(f, 1<<16)
	for {
		line, err := readLine(r)
		if errors.Is(err, io.EOF) { // the rest is not a whole line yet: next time
			return offset, nil
		}
		if err != nil {
			return offset, fmt.Errorf("claude: tail: %w", err)
		}
		offset += int64(len(line))
		if e, ok := entryOf(line); ok {
			fn(e)
		}
	}
}

// readLine reads a line with its newline; io.EOF is one that has none yet,
// bufio.ErrTooLong one over lineMax.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > lineMax {
			return nil, bufio.ErrTooLong
		}
		if line = append(line, part...); !errors.Is(err, bufio.ErrBufferFull) {
			return line, err
		}
	}
}
