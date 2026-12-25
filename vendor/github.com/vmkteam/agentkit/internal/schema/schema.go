// Package schema checks the protocol types of a harness, written by hand,
// against the JSON Schema of a release — or the schemas of its
// OpenAPI document: every field a type decodes is in the schema, with a
// compatible type. A field the schema does not have is
// a typo or a field the release dropped, and a tolerant decoder would read
// it as zero without a word. The schema of a release is large, so the tests
// keep the subset their types use (Subset).
package schema

import (
	"encoding"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
)

// The types of JSON values, as a schema names them.
const (
	typeString  = "string"
	typeBoolean = "boolean"
	typeInteger = "integer"
	typeNumber  = "number"
	typeArray   = "array"
	typeObject  = "object"
	typeNull    = "null"
)

// Bundle is the definitions of a schema by their reference: "Thread" for
// #/definitions/Thread when the root is #/definitions/.
type Bundle struct {
	roots []string
	defs  map[string]map[string]any
	// numbers says that an integer field reads a number: a schema written
	// from TypeScript names every count a number, so an integer field is no
	// mismatch there.
	numbers bool
}

// openAPIRoot is where an OpenAPI document keeps its schemas.
const openAPIRoot = "#/components/schemas/"

// LoadOpenAPI reads the schemas of an OpenAPI document, under
// #/components/schemas/. Its service is written in TypeScript, where a count
// is a number like any other: an integer field reading a number is no
// mismatch, a fraction there would be the service's mistake.
func LoadOpenAPI(data []byte) (*Bundle, error) {
	b, err := Load(data, openAPIRoot)
	if err != nil {
		return nil, err
	}
	b.numbers = true

	return b, nil
}

// Load reads a schema document with its definitions under roots, JSON
// pointers of the groups of definitions ending with a slash:
// "#/definitions/", "#/definitions/v2/", "#/components/schemas/".
func Load(data []byte, roots ...string) (*Bundle, error) {
	var doc map[string]any
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("schema: %w", err)
	}
	b := &Bundle{roots: roots, defs: map[string]map[string]any{}}
	for _, root := range roots {
		group, ok := at(doc, root)
		if !ok {
			continue // a subset may lack a group it did not need
		}
		for name, v := range group {
			if def, ok := v.(map[string]any); ok && !isGroup(root, name, roots) {
				b.defs[root+name] = def
			}
		}
	}
	if len(b.defs) == 0 {
		return nil, fmt.Errorf("schema: no definitions under %v", roots)
	}

	return b, nil
}

// isGroup tells that the entry name under root is a group of its own, such as
// v2 under #/definitions/.
func isGroup(root, name string, roots []string) bool {
	return slices.Contains(roots, root+name+"/")
}

// pointerKeys are the keys of a JSON pointer in a document: "#/a/b/" and
// "#/a/b" are a, b.
func pointerKeys(pointer string) []string {
	return strings.Split(strings.Trim(strings.TrimPrefix(pointer, "#"), "/"), "/")
}

// at is the object at the JSON pointer of a group: "#/a/b/".
func at(doc map[string]any, pointer string) (map[string]any, bool) {
	cur := doc
	for _, key := range pointerKeys(pointer) {
		next, ok := cur[key].(map[string]any)
		if !ok {
			return nil, false
		}
		cur = next
	}

	return cur, true
}

// Find is the reference of the definition name: the first root that has it.
func (b *Bundle) Find(name string) (string, bool) {
	for _, root := range b.roots {
		if _, ok := b.defs[root+name]; ok {
			return root + name, true
		}
	}

	return "", false
}

// Def is the definition of a reference.
func (b *Bundle) Def(ref string) (map[string]any, bool) {
	def, ok := b.defs[ref]

	return def, ok
}

// Subset is a document of the same shape with the definitions of refs and
// all they refer to, keys sorted: the part of a schema the tests keep.
func (b *Bundle) Subset(refs ...string) ([]byte, error) {
	seen := map[string]bool{}
	queue := slices.Clone(refs)
	for len(queue) > 0 {
		ref := queue[0]
		queue = queue[1:]
		if seen[ref] {
			continue
		}
		def, ok := b.defs[ref]
		if !ok {
			return nil, fmt.Errorf("schema: no definition %s", ref)
		}
		seen[ref] = true
		queue = append(queue, refsOf(def)...)
	}

	doc := map[string]any{}
	for ref := range seen {
		put(doc, ref, b.defs[ref])
	}

	return json.MarshalIndent(doc, "", " ")
}

// refsOf is every $ref inside a node.
func refsOf(node any) []string {
	var out []string
	switch n := node.(type) {
	case map[string]any:
		if r, ok := n["$ref"].(string); ok {
			out = append(out, r)
		}
		for _, v := range n {
			out = append(out, refsOf(v)...)
		}
	case []any:
		for _, v := range n {
			out = append(out, refsOf(v)...)
		}
	}

	return out
}

// put sets the definition at its reference in a document.
func put(doc map[string]any, ref string, def map[string]any) {
	keys := pointerKeys(ref)
	cur := doc
	for _, k := range keys[:len(keys)-1] {
		next, ok := cur[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			cur[k] = next
		}
		cur = next
	}
	cur[keys[len(keys)-1]] = def
}

// Check is what does not match between the Go type t and the definitions
// refs: a field the schema lacks, a field of another type. Empty — they
// match. Several refs are a union: one type that reads several messages fits
// when each of its fields is in one of them. A type that decodes itself
// (json.Unmarshaler) is taken as is: its decoding knows the forms the schema
// allows.
func (b *Bundle) Check(t reflect.Type, refs ...string) []string {
	defs := make([]map[string]any, 0, len(refs))
	for _, ref := range refs {
		def, ok := b.defs[ref]
		if !ok {
			return []string{"no definition " + ref}
		}
		defs = append(defs, def)
	}
	if len(defs) == 0 {
		return []string{"no definition to check " + t.String() + " against"}
	}
	c := checker{b: b, seen: map[string]bool{}}
	c.check(t, defs, t.Name())
	slices.Sort(c.problems)

	return c.problems
}

type checker struct {
	b        *Bundle
	seen     map[string]bool // type and schema pairs on the way: recursive types end
	problems []string
}

var (
	unmarshaler     = reflect.TypeFor[json.Unmarshaler]()
	textUnmarshaler = reflect.TypeFor[encoding.TextUnmarshaler]()
	rawMessage      = reflect.TypeFor[json.RawMessage]()
)

// check matches t against the alternatives of a schema node at path.
func (c *checker) check(t reflect.Type, nodes []map[string]any, path string) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	alts := c.alternatives(nodes)
	if len(alts) == 0 || anyType(alts) {
		return
	}
	if t == rawMessage || t.Kind() == reflect.Interface ||
		reflect.PointerTo(t).Implements(unmarshaler) || reflect.PointerTo(t).Implements(textUnmarshaler) {
		return
	}

	key := t.String() + "@" + fmt.Sprint(alts)
	if c.seen[key] {
		return
	}
	c.seen[key] = true

	want := jsonType(t)
	var fit []map[string]any
	for _, a := range alts {
		// A float reads an integer; an integer does not read a fraction,
		// unless the schema names every count a number (LoadOpenAPI).
		if slices.Contains(types(a), want) || want == typeNumber && slices.Contains(types(a), typeInteger) ||
			want == typeInteger && c.b.numbers && slices.Contains(types(a), typeNumber) {
			fit = append(fit, a)
		}
	}
	if len(fit) == 0 {
		c.problems = append(c.problems, fmt.Sprintf("%s: %s, the schema has %s", path, want, strings.Join(allTypes(alts), " or ")))

		return
	}

	switch want {
	case typeObject:
		if t.Kind() == reflect.Map {
			c.check(t.Elem(), additional(fit), path+"[]")

			return
		}
		c.fields(t, fit, path)
	case typeArray:
		var items []map[string]any
		for _, a := range fit {
			if it, ok := a["items"].(map[string]any); ok {
				items = append(items, it)
			}
		}
		c.check(t.Elem(), items, path+"[]")
	}
}

// fields matches the fields of a struct against the properties of the
// object alternatives: a field must be in one of them at least, and fit the
// union of its schemas there.
func (c *checker) fields(t reflect.Type, objects []map[string]any, path string) {
	for i := range t.NumField() {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, ok := jsonName(f)
		if !ok {
			continue
		}
		if f.Anonymous && name == "" {
			c.fields(f.Type, objects, path)

			continue
		}
		var props []map[string]any
		for _, o := range objects {
			switch p := propertiesOf(o)[name].(type) {
			case map[string]any:
				props = append(props, p)
			case bool: // the schema true: any value
				if p {
					props = append(props, map[string]any{})
				}
			}
		}
		if len(props) == 0 {
			if !openObject(objects) {
				c.problems = append(c.problems, fmt.Sprintf("%s.%s: no such property", path, name))
			}

			continue
		}
		c.check(f.Type, props, path+"."+name)
	}
}

// alternatives flattens references, anyOf, oneOf and allOf into the object
// and value schemas a value may match, without null.
func (c *checker) alternatives(nodes []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(nodes))
	for _, n := range nodes {
		out = append(out, c.flatten(n, 0)...)
	}

	return out
}

func (c *checker) flatten(n map[string]any, depth int) []map[string]any {
	if depth > 32 {
		return nil
	}
	if r, ok := n["$ref"].(string); ok {
		def, ok := c.b.defs[r]
		if !ok {
			return nil
		}

		return c.flatten(def, depth+1)
	}
	var out []map[string]any
	for _, k := range []string{"anyOf", "oneOf"} {
		list, _ := n[k].([]any)
		for _, v := range list {
			if m, ok := v.(map[string]any); ok {
				out = append(out, c.flatten(m, depth+1)...)
			}
		}
	}
	if all, ok := n["allOf"].([]any); ok {
		out = append(out, c.intersect(all, depth)...)
	}
	if len(out) > 0 && !hasOwn(n) {
		return out
	}
	if isNull(n) {
		return out
	}

	return append(out, n)
}

// intersect is the alternatives of allOf: one part is itself (a description
// on top of a reference), objects merge their properties.
func (c *checker) intersect(all []any, depth int) []map[string]any {
	var parts []map[string]any
	for _, v := range all {
		if m, ok := v.(map[string]any); ok {
			parts = append(parts, c.flatten(m, depth+1)...)
		}
	}
	if len(parts) < 2 {
		return parts
	}
	merged := map[string]any{}
	for _, part := range parts {
		if !slices.Contains(types(part), typeObject) {
			return parts
		}
		mergeObject(merged, part)
	}

	return []map[string]any{merged}
}

// isNull tells the schema of null alone: {"type": "null"}.
func isNull(n map[string]any) bool {
	switch t := n["type"].(type) {
	case string:
		return t == typeNull
	case []any:
		return len(t) == 1 && t[0] == typeNull
	}

	return false
}

// hasOwn tells that a node with alternatives says something of its own too:
// properties that every alternative shares.
func hasOwn(n map[string]any) bool {
	_, props := n["properties"]
	_, typ := n["type"]

	return props || typ
}

// mergeObject adds the properties of part to merged.
func mergeObject(merged, part map[string]any) {
	props, _ := merged["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		merged["properties"] = props
	}
	for k, v := range propertiesOf(part) {
		props[k] = v
	}
	merged["type"] = typeObject
}

func propertiesOf(n map[string]any) map[string]any {
	p, _ := n["properties"].(map[string]any)

	return p
}

// openObject tells that an object takes any property: no properties listed.
func openObject(objects []map[string]any) bool {
	for _, o := range objects {
		if propertiesOf(o) == nil {
			return true
		}
	}

	return false
}

// additional is the schemas of the values of a map.
func additional(objects []map[string]any) []map[string]any {
	var out []map[string]any
	for _, o := range objects {
		if a, ok := o["additionalProperties"].(map[string]any); ok {
			out = append(out, a)
		}
	}

	return out
}

// anyType tells that one of the alternatives takes any value.
func anyType(alts []map[string]any) bool {
	for _, a := range alts {
		if len(types(a)) == 0 {
			return true
		}
	}

	return false
}

// types is the JSON types a schema node allows, null aside; a node that does
// not say — none.
func types(n map[string]any) []string {
	var out []string
	switch t := n["type"].(type) {
	case string:
		out = append(out, t)
	case []any:
		for _, v := range t {
			if s, ok := v.(string); ok {
				out = append(out, s)
			}
		}
	}
	if len(out) == 0 {
		if _, ok := n["properties"]; ok {
			out = append(out, typeObject)
		} else if enum, ok := n["enum"].([]any); ok && len(enum) > 0 {
			if _, ok := enum[0].(string); ok {
				out = append(out, typeString)
			}
		}
	}

	return slices.DeleteFunc(out, func(s string) bool { return s == typeNull })
}

func allTypes(alts []map[string]any) []string {
	var out []string
	for _, a := range alts {
		for _, t := range types(a) {
			if !slices.Contains(out, t) {
				out = append(out, t)
			}
		}
	}
	slices.Sort(out)

	return out
}

// jsonType is the JSON type a Go type decodes from.
func jsonType(t reflect.Type) string {
	switch t.Kind() { //nolint:exhaustive // the kinds a JSON value decodes into; the rest the checker skips before
	case reflect.String:
		return typeString
	case reflect.Bool:
		return typeBoolean
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return typeInteger
	case reflect.Float32, reflect.Float64:
		return typeNumber
	case reflect.Slice, reflect.Array:
		return typeArray
	case reflect.Map, reflect.Struct:
		return typeObject
	}

	return t.Kind().String()
}

// jsonName is the name of a field in JSON; false — the field is skipped.
// An embedded struct without a name gives "".
func jsonName(f reflect.StructField) (string, bool) {
	tag := f.Tag.Get("json")
	if tag == "-" {
		return "", false
	}
	name, _, _ := strings.Cut(tag, ",")
	switch {
	case name != "":
		return name, true
	case f.Anonymous && f.Type.Kind() == reflect.Struct:
		return "", true
	}

	return f.Name, true
}
