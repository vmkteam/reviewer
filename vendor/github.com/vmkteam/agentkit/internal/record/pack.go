package record

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/vmkteam/agentkit/fakebin"
)

// Pack is the records of a test package: its errors begin with the name of
// the package.
type Pack struct {
	FS   fs.FS
	Name string
}

// ReadFile is ReadFile of the pack.
func (p Pack) ReadFile(name string) ([]byte, error) {
	data, err := ReadFile(p.FS, name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p.Name, err)
	}

	return data, nil
}

// Load is Load of the pack.
func (p Pack) Load(name string) (fakebin.Record, error) {
	r, err := Load(p.FS, name)
	if err != nil {
		return fakebin.Record{}, fmt.Errorf("%s: %w", p.Name, err)
	}

	return r, nil
}

// Install installs a fake bin that plays back the record name, with hang
// until SIGTERM, and answers --version as version words the record's release.
func (p Pack) Install(t testing.TB, bin, name string, hang bool, version func(release string) string) *fakebin.Bin {
	t.Helper()
	r, err := p.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	reply := r.Reply()
	reply.Hang = hang

	return fakebin.Install(t, bin, reply).On("--version", fakebin.Reply{Stdout: []byte(version(r.Version) + "\n")})
}

// Streams are the Scenarios of kind with first before the others: a message
// many of them have is taken from it. None is an error.
func (p Pack) Streams(kind, first string) ([]string, error) {
	names := Scenarios(p.FS, kind)
	if len(names) == 0 {
		return nil, fmt.Errorf("%s: no records of %s", p.Name, kind)
	}
	if i := slices.Index(names, first); i > 0 {
		names = slices.Insert(slices.Delete(names, i, i+1), 0, first)
	}

	return names, nil
}

// Templates are recorded messages by a key: what a test server sends is a
// copy of one with its own ids.
type Templates map[string]json.RawMessage

// Add keeps raw under key, unless there is one already or raw is empty.
func (ts Templates) Add(key string, raw json.RawMessage) {
	if _, ok := ts[key]; !ok && len(raw) > 0 {
		ts[key] = raw
	}
}

// Copy is a copy of the template key.
func (ts Templates) Copy(key string) (map[string]any, error) {
	raw, ok := ts[key]
	if !ok {
		return nil, fmt.Errorf("no %q in the records", key)
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber() // the times in milliseconds stay as they are
	var m map[string]any
	if err := d.Decode(&m); err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}

	return m, nil
}

// Set changes the fields of set in m: a key of set is a path of dots —
// "turn.id"; a number in it is an index of an array:
// "item.commandActions.0.command". A path that is not there is made.
func Set(m map[string]any, set map[string]any) error {
	for path, v := range set {
		if err := setPath(m, strings.Split(path, "."), v); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}

	return nil
}

func setPath(node any, keys []string, v any) error {
	k, last := keys[0], len(keys) == 1
	switch n := node.(type) {
	case map[string]any:
		if last {
			n[k] = v

			return nil
		}
		if n[k] == nil {
			n[k] = map[string]any{}
		}

		return setPath(n[k], keys[1:], v)
	case []any:
		i, err := strconv.Atoi(k)
		if err != nil || i < 0 || i >= len(n) {
			return fmt.Errorf("no index %s of %d", k, len(n))
		}
		if last {
			n[i] = v

			return nil
		}

		return setPath(n[i], keys[1:], v)
	}

	return fmt.Errorf("%s is under a value", k)
}
