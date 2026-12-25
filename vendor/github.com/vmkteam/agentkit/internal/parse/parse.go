// Package parse is what the harness packages share to read what a harness
// prints: decoding that tolerates a release changing the type of a field, the
// detail of a tool call for a log, paths shown relative to the working
// directory, and the version.
package parse

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

// Decode reads what fits: a field of an unexpected type keeps its zero value
// and the rest is read. It is false only for what is not JSON.
func Decode(b []byte, v any) bool {
	err := json.Unmarshal(b, v)
	var typeErr *json.UnmarshalTypeError

	return err == nil || errors.As(err, &typeErr)
}

// Read is Decode for an output read whole: it tells why it could not read
// one, and a value of another kind than v — a list for an object — is no
// output of the form it reads.
func Read(b []byte, v any) error {
	err := json.Unmarshal(b, v)
	var typeErr *json.UnmarshalTypeError
	if errors.As(err, &typeErr) && typeErr.Field != "" { // a field, not the whole
		return nil
	}

	return err
}

// Input reads the JSON object a hook or a statusline gets on stdin into v,
// as Read does, and returns it as it came.
func Input(r io.Reader, v any) (json.RawMessage, error) { return input(r, v, inputMax) }

// inputMax is how long an input may be, in bytes: a hook of a large file has it
// whole, and more than that is not a hook's.
const inputMax = 64 << 20

// input is Input with limit bytes at most.
func input(r io.Reader, v any, limit int64) (json.RawMessage, error) {
	b, err := io.ReadAll(io.LimitReader(r, limit+1))
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("the input is over %d bytes", limit)
	}
	b = bytes.TrimSpace(b)
	switch {
	case err != nil:
	case string(b) == "null": // decodes into anything and says nothing
		err = errors.New("null, not an object")
	default:
		err = Read(b, v)
	}
	if err != nil {
		return nil, err
	}

	return b, nil
}

// Object decodes a line of a stream that is a JSON object; anything else —
// a warning printed among the events, a blank line — is false.
func Object(line []byte, v any) bool {
	line = bytes.TrimSpace(line)

	return len(line) > 0 && line[0] == '{' && Decode(line, v)
}

// detailMax is how long a detail of a tool call may be, in runes.
const detailMax = 120

// Encode is v as JSON on one line without the HTML escapes of json.Marshal:
// a URL keeps its &, a command its &&, as the harness writes them. It is nil
// for what does not encode.
func Encode(v any) json.RawMessage {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if enc.Encode(v) != nil {
		return nil
	}

	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

// Strings are the strings of a list decoded into any, a JSON array or a
// TOML one; the values of other types are left out, nil when none is left.
func Strings(v any) []string {
	list, _ := v.([]any)
	var out []string
	for _, x := range list {
		if s, ok := x.(string); ok {
			out = append(out, s)
		}
	}

	return out
}

// StringMap is the string values of a table decoded into any; the values of
// other types are left out, nil when none is left.
func StringMap(v any) map[string]string {
	m, _ := v.(map[string]any)
	var out map[string]string
	for k, x := range m {
		if s, ok := x.(string); ok {
			if out == nil {
				out = make(map[string]string, len(m))
			}
			out[k] = s
		}
	}

	return out
}

// Write writes v to w as JSON and a new line, without the HTML escaping of
// encoding/json: a command keeps its && as it is.
func Write(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)

	return enc.Encode(v)
}

// Detail is the first value that is not blank, trimmed and cut to 120 runes:
// the field of a tool's input that says best what it works on.
func Detail(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return cut(v, detailMax)
		}
	}

	return ""
}

func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}

	return string([]rune(s)[:n-1]) + "…"
}

// Base shows paths relative to a working directory. A harness may report a
// path through the symlinks of the directory resolved — /private/var for /var
// on macOS — so both are tried; the symlinks are resolved once. The zero
// value is ready to use.
type Base struct {
	resolved string
	done     bool
}

// Rel is path relative to dir when it lies under it, and path as it is
// otherwise: a path from elsewhere, or from another machine's view of the
// directory, stays whole.
func (b *Base) Rel(dir, path string) string {
	if dir == "" || !filepath.IsAbs(path) {
		return path
	}
	if !b.done {
		b.resolved, _ = filepath.EvalSymlinks(dir)
		b.done = true
	}
	for _, d := range []string{dir, b.resolved} {
		if rel, err := filepath.Rel(d, path); d != "" && err == nil && filepath.IsLocal(rel) {
			return rel
		}
	}

	return path
}
