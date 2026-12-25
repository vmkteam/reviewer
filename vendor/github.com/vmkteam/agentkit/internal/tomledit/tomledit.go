// Package tomledit edits TOML as text: only the keys named change, and the
// comments, the order and the rest of the file stay as they were. It parses
// only as far as telling headers and keys from strings, multi-line values
// and comments; the result is checked by its meaning — the file must mean
// what it meant, but for the keys edited. An edit that does not fit — its
// table is an inline table or dotted keys — is ErrMerge, not a file spoiled
// quietly.
package tomledit

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/vmkteam/agentkit/internal/parse"

	"github.com/BurntSushi/toml"
)

// ErrMerge is an edit that does not fit the text as written: the table it
// goes to is an inline table or dotted keys. A person edits it by hand.
var ErrMerge = errors.New("the edit does not fit the TOML as written")

// Edit is a change of the key at Path: the tables, then the key.
type Edit struct {
	Path []string
	// Value is a TOML literal, as Literal makes it; empty removes the key, or
	// the table with its subtables.
	Value string
}

// Apply is src after the edits. It fails when src is no TOML, a value is no
// literal, or the result does not mean what src meant with the edits — then
// with ErrMerge.
func Apply(src string, edits ...Edit) (string, error) {
	want, err := Parse(src)
	if err != nil {
		return "", err
	}
	out := src
	for _, e := range edits {
		if len(e.Path) == 0 {
			return "", errors.New("tomledit: an edit without a key")
		}
		if e.Value == "" {
			out = edit(out, func(d *doc) { d.remove(e.Path) })
			want = without(want, e.Path)

			continue
		}
		var v map[string]any
		if v, err = Parse("v = " + e.Value); err != nil {
			return "", fmt.Errorf("tomledit: %s: %w", strings.Join(e.Path, "."), err)
		}
		out = edit(out, func(d *doc) { d.set(e.Path, e.Value) })
		want = withValue(want, e.Path, v["v"])
	}
	got, err := Parse(out)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrMerge, err)
	}
	if !reflect.DeepEqual(meaning(got), meaning(want)) {
		return "", ErrMerge
	}

	return out, nil
}

// Parse is TOML text as a map; a BOM before it is no part of it.
func Parse(src string) (map[string]any, error) {
	v := map[string]any{}
	_, err := toml.Decode(strings.TrimPrefix(src, bom), &v)

	return v, err
}

// Get is the value at the path of keys; none — nil.
func Get(v map[string]any, path ...string) any {
	var cur any = v
	for _, k := range path {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[k]
	}

	return cur
}

// Literal is v as a TOML literal: a string, a bool, an int, a list of
// strings or a map of strings — an inline table.
func Literal(v any) (string, error) {
	switch v := v.(type) {
	case string:
		return String(v), nil
	case bool:
		return strconv.FormatBool(v), nil
	case int:
		return strconv.Itoa(v), nil
	case int64:
		return strconv.FormatInt(v, 10), nil
	case []string:
		q := make([]string, 0, len(v))
		for _, s := range v {
			q = append(q, String(s))
		}

		return "[" + strings.Join(q, ", ") + "]", nil
	case map[string]string:
		return Inline(v), nil
	}

	return "", fmt.Errorf("tomledit: no literal of %T", v)
}

// String is s as a TOML basic string: the escapes of JSON are TOML's, and
// TOML wants DEL escaped too, which JSON leaves as is.
func String(s string) string {
	return strings.ReplaceAll(string(parse.Encode(s)), "\x7f", `\u007f`)
}

// Inline is m as an inline table with quoted keys, in their order.
func Inline(m map[string]string) string {
	pairs := make([]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		pairs = append(pairs, String(k)+" = "+String(m[k]))
	}

	return "{ " + strings.Join(pairs, ", ") + " }"
}

// Name is a path of keys as a header or a key writes it: a part bare when it
// can be, quoted when not.
func Name(path []string) string {
	q := make([]string, 0, len(path))
	for _, p := range path {
		if Bare(p) {
			q = append(q, p)
		} else {
			q = append(q, String(p))
		}
	}

	return strings.Join(q, ".")
}

// bom is the byte order mark some editors put at the start of a file.
const bom = "\ufeff"

// edit runs fn on the lines of src and joins them back, with the BOM and
// the line ends src had.
func edit(src string, fn func(d *doc)) string {
	body, hasBOM := strings.CutPrefix(src, bom)
	d := newDoc(body)
	fn(d)
	out := d.String()
	if hasBOM {
		out = bom + out
	}

	return out
}

// nan is a NaN of a document: NaN is not equal to itself, the documents are
// compared by what they mean.
type nan struct{}

// meaning is v as it is compared: each NaN a nan, and without empty tables,
// which mean nothing — the last table under [a] removed leaves none of a.
func meaning(v any) any {
	switch v := v.(type) {
	case float64:
		if math.IsNaN(v) {
			return nan{}
		}
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			x = meaning(x)
			if m, ok := x.(map[string]any); !ok || len(m) > 0 {
				out[k] = x
			}
		}

		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = meaning(x)
		}

		return out
	case []map[string]any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = meaning(x)
		}

		return out
	}

	return v
}

// without is a copy of m without the key at path; the maps on the path are
// copied, the rest is shared.
func without(m map[string]any, path []string) map[string]any {
	if _, ok := m[path[0]]; !ok {
		return m
	}
	out := maps.Clone(m)
	if len(path) == 1 {
		delete(out, path[0])

		return out
	}
	if sub, ok := out[path[0]].(map[string]any); ok {
		out[path[0]] = without(sub, path[1:])
	}

	return out
}

// withValue is a copy of m with v at path; the maps on the path are copied,
// the rest is shared.
func withValue(m map[string]any, path []string, v any) map[string]any {
	out := maps.Clone(m)
	if out == nil {
		out = map[string]any{}
	}
	if len(path) == 1 {
		out[path[0]] = v

		return out
	}
	sub, _ := out[path[0]].(map[string]any)
	out[path[0]] = withValue(sub, path[1:], v)

	return out
}
