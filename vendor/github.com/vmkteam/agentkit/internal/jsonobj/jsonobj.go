// Package jsonobj edits a JSON object a person edits too — the settings of
// Claude Code, hooks.json of Codex: its keys keep their order and the values
// not changed keep their bytes. The hooks of both files have one form, and it
// edits them too.
package jsonobj

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/vmkteam/agentkit/internal/file"
	"github.com/vmkteam/agentkit/internal/parse"
)

// null decodes into anything without an error and says nothing: a child that
// is null is an empty one.
const null = "null"

// Object is a JSON object that keeps its keys in order. The zero value is
// not ready: New makes an empty one.
type Object struct {
	keys []string
	vals map[string]json.RawMessage
}

// New is an empty object.
func New() *Object { return &Object{vals: make(map[string]json.RawMessage)} }

// Parse reads a JSON object, its values as they are. A repeated key takes
// the last value at the place of the first, as a harness reads it.
func Parse(data []byte) (*Object, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	t, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if t != json.Delim('{') {
		return nil, errors.New("not a JSON object")
	}
	o := New()
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string) // the decoder gives a key as a string
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		o.Set(key, v)
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("data after the JSON object")
	}

	return o, nil
}

// Decode reads the object raw into v, a pointer to a struct, as parse.Decode
// does, by the names of its fields as they are: encoding/json takes "Command"
// for "command" too, and a file with both would show one and run the other.
func Decode(raw json.RawMessage, v any) bool {
	o, err := Parse(raw)
	if err != nil {
		return false
	}
	names := map[string]bool{}
	t := reflect.TypeOf(v).Elem()
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		names[name] = true
	}
	for _, key := range o.Keys() {
		if !names[key] {
			o.Del(key)
		}
	}

	return parse.Decode(o.Bytes(), v)
}

// File is a file of a JSON object: the object, and the file as it was read.
// The zero value is an empty one.
type File struct {
	root *Object
	read file.Snapshot
}

// NewFile is a file of data: an empty one, or one of spaces, has an empty
// object.
func NewFile(data []byte) (File, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return File{read: file.Snapshot{Data: data}}, nil
	}
	root, err := Parse(data)

	return File{root: root, read: file.Snapshot{Data: data}}, err
}

// ReadFile reads the file at path; a missing one is empty.
func ReadFile(path string) (File, error) {
	read, err := file.Load(path)
	if err != nil {
		return File{}, err
	}
	f, err := NewFile(read.Data)
	if err != nil {
		return File{}, fmt.Errorf("%w (%s)", err, path)
	}
	f.read = read

	return f, nil
}

// Root is the object of the file.
func (f *File) Root() *Object {
	if f.root == nil {
		f.root = New()
	}

	return f.root
}

// Bytes is the file as it is written: Indent of the object, the bytes read
// while nothing changed.
func (f *File) Bytes() []byte { return f.Root().Indent(f.read.Data) }

// Write writes the file to path when it changed, as file.Snapshot.Save.
func (f *File) Write(path string) (bool, error) { return f.read.Save(path, f.Bytes()) }

// Keys are the keys in their order.
func (o *Object) Keys() []string { return slices.Clone(o.keys) }

// Len is the number of keys.
func (o *Object) Len() int { return len(o.keys) }

// Get is the value of key as it came.
func (o *Object) Get(key string) (json.RawMessage, bool) {
	v, ok := o.vals[key]

	return v, ok
}

// Set puts v under key: in place of the old value, or at the end.
func (o *Object) Set(key string, v json.RawMessage) {
	if _, ok := o.vals[key]; !ok {
		o.keys = append(o.keys, key)
	}
	o.vals[key] = v
}

// Del takes key out.
func (o *Object) Del(key string) {
	if _, ok := o.vals[key]; ok {
		delete(o.vals, key)
		o.keys = slices.DeleteFunc(o.keys, func(k string) bool { return k == key })
	}
}

// Child is the object under key: a new one when there is none or it is null,
// and an error when it is something else, which is not to be lost.
func (o *Object) Child(key string) (*Object, error) {
	raw, ok := o.vals[key]
	if !ok || string(raw) == null {
		return New(), nil
	}
	c, err := Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}

	return c, nil
}

// SetChild puts c under key, and takes the key out when c is empty.
func (o *Object) SetChild(key string, c *Object) {
	if c.Len() == 0 {
		o.Del(key)

		return
	}
	o.Set(key, c.Bytes())
}

// Bytes is the object as compact JSON, its values as they came: through
// json.Marshal they would get the HTML escaping.
func (o *Object) Bytes() []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		b.Write(parse.Encode(k))
		b.WriteByte(':')
		b.Write(o.vals[k])
	}
	b.WriteByte('}')

	return b.Bytes()
}

// Indent is the object as Claude Code writes its settings: indented by two
// spaces, with a new line at the end, and without the HTML escaping of
// encoding/json — a command keeps its && as it is. An object that is read
// but for the spaces is read as it is: a file a person indented otherwise
// stays so while nothing in it changes.
func (o *Object) Indent(read []byte) []byte {
	var have, was bytes.Buffer
	_ = json.Compact(&have, o.Bytes()) // the parts are valid JSON
	if json.Compact(&was, read) == nil && bytes.Equal(was.Bytes(), have.Bytes()) {
		return read
	}
	var b bytes.Buffer
	_ = json.Indent(&b, have.Bytes(), "", "  ")
	b.WriteByte('\n')

	return b.Bytes()
}
