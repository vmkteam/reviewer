package opencodetest

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/vmkteam/agentkit/internal/record"
)

// serviceDir is the kind of the records of the service: one file a scenario,
// a line a call of the client with its answer or an event of the stream, in
// the order the client saw them.
const serviceDir = "service"

// Wire is one line of a record of the service: a call of the client with
// the status and the answer of the service, or an event of the stream as
// the service sent it.
type Wire struct {
	Call   *WireCall       `json:"call,omitempty"`
	Status int             `json:"status,omitempty"`
	Answer json.RawMessage `json:"answer,omitempty"`
	Event  json.RawMessage `json:"event,omitempty"`
}

// WireCall is a call of a client: Dir is its directory header.
type WireCall struct {
	Method string          `json:"method"`
	Path   string          `json:"path"`
	Query  string          `json:"query,omitempty"`
	Dir    string          `json:"dir,omitempty"`
	Body   json.RawMessage `json:"body,omitempty"`
}

// LoadService reads a record of the service: "turn".
func LoadService(name string) ([]Wire, error) {
	data, err := ReadFile(serviceDir + "/" + name + ".jsonl")
	if err != nil {
		return nil, err
	}
	var out []Wire
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(nil, 16<<20)
	for sc.Scan() {
		var w Wire
		if err = json.Unmarshal(sc.Bytes(), &w); err != nil || (w.Call == nil) == (w.Event == nil) {
			return nil, fmt.Errorf("opencodetest: %s: a line is not a call or an event: %q", name, sc.Bytes())
		}
		out = append(out, w)
	}

	return out, sc.Err()
}

// templates are what the service sent in the records, by what
// it is: the template of each event and answer the test service sends. The
// key of an event is its type; of an answer — the method and the path of its
// call with the status, "POST /api/session 200": the answers sent are of
// paths without ids; of a message of the history — "message <type>"; of an
// error — its tag.
type templates struct{ record.Templates }

// templateScenario is the scenario read first: a key many scenarios share
// takes the template of a plain turn, not of a failure.
const templateScenario = "turn"

// loadTemplates takes the first of each key from the records of the
// service, the plain turn first.
func loadTemplates() (templates, error) {
	scenarios, err := pack.Streams(serviceDir, templateScenario)
	if err != nil {
		return templates{}, err
	}

	tm := templates{record.Templates{}}
	for _, s := range scenarios {
		wires, err := LoadService(s)
		if err != nil {
			return templates{}, err
		}
		for _, w := range wires {
			if w.Event != nil {
				var e struct {
					Type string `json:"type"`
				}
				if err = json.Unmarshal(w.Event, &e); err != nil {
					return templates{}, fmt.Errorf("opencodetest: %s: %w", s, err)
				}
				tm.Add(e.Type, w.Event)

				continue
			}
			var a struct {
				Tag  string            `json:"_tag"`
				Data []json.RawMessage `json:"data"`
			}
			_ = json.Unmarshal(w.Answer, &a) // an answer that is not a list has no messages
			switch {
			case a.Tag != "":
				tm.Add(a.Tag, w.Answer)
			case strings.HasSuffix(w.Call.Path, "/message"):
				for _, m := range a.Data {
					var t struct {
						Type string `json:"type"`
					}
					_ = json.Unmarshal(m, &t)
					tm.Add("message "+t.Type, m)
				}
			}
			tm.Add(w.Call.Method+" "+w.Call.Path+" "+strconv.Itoa(w.Status), w.Answer)
		}
	}

	return tm, nil
}

// object is a copy of the template key with the fields of set changed: a
// key of set is a path of dots from the root of the template — "data.title";
// a number in it is an index of an array. A path that is not there is made.
func (tm templates) object(key string, set map[string]any) (map[string]any, error) {
	m, err := tm.Copy(key)
	if err != nil {
		return nil, fmt.Errorf("opencodetest: %w", err)
	}
	if err = record.Set(m, set); err != nil {
		return nil, fmt.Errorf("opencodetest: %s: %w", key, err)
	}

	return m, nil
}
