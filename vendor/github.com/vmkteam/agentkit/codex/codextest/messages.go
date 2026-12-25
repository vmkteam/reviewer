package codextest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/vmkteam/agentkit/internal/record"
)

// appServerDir is the kind of the app-server records: one file a scenario, a
// line a message of the client or of the server — {"client": …} or
// {"server": …}.
const appServerDir = "appserver"

// Wire is one message of an app-server record: From is "client" or "server".
type Wire struct {
	From    string
	Message json.RawMessage
}

// LoadAppServer reads an app-server record: "turn".
func LoadAppServer(name string) ([]Wire, error) {
	data, err := ReadFile(appServerDir + "/" + name + ".jsonl")
	if err != nil {
		return nil, err
	}
	var out []Wire
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var line map[string]json.RawMessage
		if err = json.Unmarshal(sc.Bytes(), &line); err != nil || len(line) != 1 {
			return nil, fmt.Errorf("codextest: %s: a line is not one message: %q", name, sc.Bytes())
		}
		for from, m := range line {
			out = append(out, Wire{From: from, Message: m})
		}
	}

	return out, sc.Err()
}

// messages are the messages of the server in the records, by
// what they are: the template of each message the test daemon sends. A key
// is the method, with the kind of the item and the state of the turn where
// they differ — "item/started commandExecution", "turn/completed failed" —
// and for an answer "result <method>" or "error <method>".
type messages struct{ record.Templates }

// templateScenario is the scenario read first: a key many scenarios share —
// a thread with its model, a turn — takes the template of a plain turn, not
// of a failure.
const templateScenario = "turn"

// loadMessages takes the first message of each key from the records, the
// plain turn first.
func loadMessages() (messages, error) {
	scenarios, err := pack.Streams(appServerDir, templateScenario)
	if err != nil {
		return messages{}, err
	}

	ms := messages{record.Templates{}}
	for _, s := range scenarios {
		wires, err := LoadAppServer(s)
		if err != nil {
			return messages{}, err
		}
		calls := map[string]string{} // id of a call → its method
		for _, w := range wires {
			var m struct {
				ID     json.RawMessage `json:"id"`
				Method string          `json:"method"`
				Error  json.RawMessage `json:"error"`
			}
			if err = json.Unmarshal(w.Message, &m); err != nil {
				return messages{}, fmt.Errorf("codextest: %s: %w", s, err)
			}
			if w.From == "client" {
				if m.Method != "" && len(m.ID) > 0 {
					calls[string(m.ID)] = m.Method
				}

				continue
			}
			key := messageKey(m.Method, w.Message)
			if m.Method == "" {
				key = "result " + calls[string(m.ID)]
				if len(m.Error) > 0 {
					key = "error " + calls[string(m.ID)]
				}
			}
			ms.Add(key, w.Message)
			if key == "result hooks/list" && listsHook(w.Message) {
				ms.Add(hookTemplate, w.Message)
			}
		}
	}

	return ms, nil
}

// listsHook tells an answer to hooks/list that lists a hook.
func listsHook(raw json.RawMessage) bool {
	var m struct {
		Result struct {
			Data []struct {
				Hooks []json.RawMessage `json:"hooks"`
			} `json:"data"`
		} `json:"result"`
	}

	return json.Unmarshal(raw, &m) == nil && len(m.Result.Data) > 0 && len(m.Result.Data[0].Hooks) > 0
}

// messageKey is the key of a message of the server with method.
func messageKey(method string, raw json.RawMessage) string {
	var p struct {
		Params struct {
			Kind string `json:"kind"`
			Item struct {
				Type string `json:"type"`
			} `json:"item"`
			Turn struct {
				Status string `json:"status"`
			} `json:"turn"`
		} `json:"params"`
	}
	_ = json.Unmarshal(raw, &p)
	switch {
	case strings.HasPrefix(method, "item/") && p.Params.Item.Type != "":
		return method + " " + p.Params.Item.Type
	case method == "turn/completed":
		return method + " " + p.Params.Turn.Status
	case p.Params.Kind != "" && p.Params.Kind != "command":
		return method + " " + p.Params.Kind // an approval of input to a command
	}

	return method
}

// message is a copy of the template key with the fields of set changed: a
// key of set is a path of dots from the params of a message, or from the
// result of an answer — "turn.id"; a number in it is an index of an array:
// "item.commandActions.0.command". A path that is not there is made.
func (ms messages) message(key string, set map[string]any) (map[string]any, error) {
	m, err := ms.Copy(key)
	if err != nil {
		return nil, fmt.Errorf("codextest: %w", err)
	}
	var root map[string]any
	for _, part := range []string{"params", "result", "error"} {
		if root, _ = m[part].(map[string]any); root != nil {
			break
		}
	}
	if err = record.Set(root, set); err != nil {
		return nil, fmt.Errorf("codextest: %s: %w", key, err)
	}

	return m, nil
}

// part is the value at the path p of the template key — the thread of
// thread/started, "result.data.0" — with set changed; a path that is not
// there is an error.
func (ms messages) part(key, p string, set map[string]any) (any, error) {
	m, err := ms.message(key, set)
	if err != nil {
		return nil, err
	}
	var node any = m
	for _, k := range strings.Split(p, ".") {
		switch n := node.(type) {
		case map[string]any:
			node = n[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i < 0 || i >= len(n) {
				return nil, fmt.Errorf("codextest: %s: no %s", key, p)
			}
			node = n[i]
		default:
			node = nil
		}
		if node == nil {
			return nil, fmt.Errorf("codextest: %s: no %s", key, p)
		}
	}

	return node, nil
}
