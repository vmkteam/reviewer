package tomledit

import (
	"slices"
	"strconv"
	"strings"
)

// line is a line of the text: raw as it is, and code — without the contents
// of its strings and its comment, where headers, keys and brackets are
// looked for. open — it starts inside a multi-line string; nested — inside a
// value in brackets, a multi-line array or inline table: such a line is no
// header and no key.
type line struct {
	raw, code    string
	open, nested bool
}

// doc is a TOML text as lines.
type doc struct {
	lines []line
	cr    string // "\r" when the text ends its lines with CRLF, for the lines added
}

func newDoc(src string) *doc {
	d := &doc{}
	if strings.Contains(src, "\r\n") {
		d.cr = "\r"
	}
	d.split(src)

	return d
}

// split reads the lines of src. The last line of a text with CRLF gets its CR
// too when it does not end: a line may be added after it. String takes it off
// again.
func (d *doc) split(src string) {
	raw := strings.Split(src, "\n")
	if last := len(raw) - 1; raw[last] != "" {
		raw[last] += d.cr
	}
	d.lines = make([]line, len(raw))
	var ml string
	depth := 0
	for i, l := range raw {
		d.lines[i] = line{raw: l, open: ml != "", nested: depth > 0}
		d.lines[i].code = codeOf(l, &ml)
		depth = max(0, depth+nesting(d.lines[i].code))
	}
}

func (d *doc) String() string {
	raw := make([]string, len(d.lines))
	for i, l := range d.lines {
		raw[i] = l.raw
	}

	return strings.TrimSuffix(strings.Join(raw, "\n"), "\r")
}

// reparse reads the lines anew after a change, which may have moved what
// is nested and what is not.
func (d *doc) reparse() { d.split(d.String()) }

// set puts value at path: the line of the key is replaced, a multi-line
// value whole; a key not there goes after the last key of its table, a table
// not there — to the end of the file. A table at path goes away first: the
// key now holds the value instead.
func (d *doc) set(path []string, value string) {
	if d.removeTable(path) {
		d.reparse()
	}
	table, key := path[:len(path)-1], path[len(path)-1:]
	text := Name(key) + " = " + value + d.cr
	start, end := d.section(table)
	if start < 0 {
		d.appendTable(table, text)

		return
	}
	at, found := start, false
	for i := start; i < end; i++ {
		name := d.keyName(i)
		if name == nil {
			continue
		}
		last := d.valueEnd(i, end)
		if slices.Equal(name, key) {
			// a value on one line keeps its indent and the comment after it
			if i == last {
				raw := strings.TrimSuffix(d.lines[i].raw, "\r")
				text = raw[:len(raw)-len(strings.TrimLeft(raw, " \t"))] + Name(key) + " = " + value + trailing(raw) + d.cr
			}
			d.lines = slices.Replace(d.lines, i, last+1, line{raw: text})

			return
		}
		at, found = last+1, true
	}
	if !found && len(table) == 0 {
		at = d.afterHead(end)
	}
	added := []line{{raw: text}}
	if !found && len(table) == 0 && end < len(d.lines) && d.commentAbove(end) <= at {
		added = append(added, line{raw: d.cr}) // before the first table, a blank line apart
	}
	d.lines = slices.Insert(d.lines, at, added...)
}

// afterHead is where a key goes in a root without keys: after the comment
// that heads the file — the comment lines at its top a blank line or the end
// of the file ends — and its blank lines; 0 when the comment touches the
// first table, which it is about.
func (d *doc) afterHead(end int) int {
	i := 0
	for i < end && d.isComment(i) {
		i++
	}
	j := i
	for j < end && strings.TrimSpace(d.lines[j].raw) == "" {
		j++
	}
	switch {
	case j == len(d.lines):
		return i
	case i == 0 || j == i:
		return 0
	}

	return j
}

// trailing is the comment that ends a line holding a key and its value, with
// the spaces before it; none — "".
func trailing(raw string) string {
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '#':
			j := i
			for j > 0 && (raw[j-1] == ' ' || raw[j-1] == '\t') {
				j--
			}

			return raw[j:]
		case '"', '\'':
			if strings.HasPrefix(raw[i:], `"""`) || strings.HasPrefix(raw[i:], "'''") {
				return "" // a multi-line string, closed on this line or not, is left alone
			}
			if i = closing(raw, i); i < 0 {
				return ""
			}
		}
	}

	return ""
}

// remove removes the key at path, or the table at path with its subtables.
func (d *doc) remove(path []string) {
	if d.removeTable(path) {
		d.reparse()
	}
	table, key := path[:len(path)-1], path[len(path)-1:]
	start, end := d.section(table)
	for i := max(start, 0); start >= 0 && i < end; i++ {
		if slices.Equal(d.keyName(i), key) {
			d.lines = slices.Delete(d.lines, i, d.valueEnd(i, end)+1)

			return
		}
	}
}

// removeTable removes the tables at path and under it, arrays of tables
// included, and tells whether there were any. The comment right above a header
// is about its table: it goes with a table that goes — but for one that heads
// the file — and stays with one that stays.
func (d *doc) removeTable(path []string) bool {
	var heads []int
	for i := range d.lines {
		if _, _, ok := d.header(i); ok {
			heads = append(heads, i)
		}
	}
	drop := make([]bool, len(d.lines))
	removed, last := false, false // last — the last table of the file goes
	for n, i := range heads {
		if name, _, _ := d.header(i); len(name) < len(path) || !slices.Equal(name[:len(path)], path) {
			continue
		}
		end := len(d.lines)
		if n+1 < len(heads) {
			end = d.commentAbove(heads[n+1])
		}
		from := i
		if above := d.commentAbove(i); above > 0 {
			from = above
		}
		for j := from; j < d.tableEnd(i, end); j++ {
			drop[j] = true
		}
		removed, last = true, n+1 == len(heads)
	}
	if !removed {
		return false
	}
	keep := d.lines[:0:0]
	for i, l := range d.lines {
		if !drop[i] {
			keep = append(keep, l)
		}
	}
	d.lines = keep
	if last { // no blank lines left at the end of the file
		d.trimEnd()
		d.lines = append(d.lines, line{})
	}

	return true
}

// tableEnd is where the table of the header at line i ends before line end:
// after its keys, the comment right under them and the blank lines. A comment
// a blank line apart is of no table — a person's, between two.
func (d *doc) tableEnd(i, end int) int {
	blank := func(j int) bool { return strings.TrimSpace(d.lines[j].raw) == "" }
	last := end - 1
	for last > i && (blank(last) || d.isComment(last)) {
		last--
	}
	j := last + 1
	for j < end && d.isComment(j) {
		j++
	}
	for j < end && blank(j) {
		j++
	}

	return j
}

// commentAbove is the first line of the comment right above line i, without
// a blank line between; none — i.
func (d *doc) commentAbove(i int) int {
	for i > 0 && d.isComment(i-1) {
		i--
	}

	return i
}

// isComment tells a line of a comment alone.
func (d *doc) isComment(i int) bool {
	l := d.lines[i]

	return !l.open && !l.nested && strings.HasPrefix(strings.TrimSpace(l.raw), "#")
}

// appendTable adds the table with its first key at the end of the file,
// after a blank line.
func (d *doc) appendTable(table []string, text string) {
	d.trimEnd()
	if len(d.lines) > 0 {
		d.lines = append(d.lines, line{raw: d.cr})
	}
	d.lines = append(d.lines, line{raw: "[" + Name(table) + "]" + d.cr}, line{raw: text}, line{})
}

// trimEnd drops the blank lines at the end.
func (d *doc) trimEnd() {
	for len(d.lines) > 0 && strings.TrimSpace(d.lines[len(d.lines)-1].raw) == "" {
		d.lines = d.lines[:len(d.lines)-1]
	}
}

// section is the lines of the table — [start, end), the header not in it;
// no table — the lines before the first header. A table not there is -1.
func (d *doc) section(table []string) (start, end int) {
	start = -1
	if len(table) == 0 {
		start = 0
	}
	for i := range d.lines {
		name, array, ok := d.header(i)
		switch {
		case !ok:
		case start >= 0:
			return start, i
		case !array && slices.Equal(name, table):
			start = i + 1
		}
	}
	if start < 0 {
		return -1, -1
	}

	return start, len(d.lines)
}

// header is the name of the table whose header is line i and whether it is
// an array of tables; a name it cannot read is nil, still a header.
func (d *doc) header(i int) (name []string, array, ok bool) {
	l := d.lines[i]
	if l.open || l.nested || !strings.HasPrefix(strings.TrimSpace(l.code), "[") {
		return nil, false, false
	}
	raw := strings.TrimSpace(l.raw)
	array = strings.HasPrefix(raw, "[[")
	body := raw[1:]
	if array {
		body = raw[2:]
	}
	if j := outside(body, ']'); j >= 0 {
		name = parseName(body[:j])
	}

	return name, array, true
}

// keyName is the path of the key line i sets; no key line — nil.
func (d *doc) keyName(i int) []string {
	l := d.lines[i]
	raw := strings.TrimSpace(l.raw)
	if l.open || l.nested || raw == "" || raw[0] == '#' || raw[0] == '[' {
		return nil
	}
	eq := outside(raw, '=')
	if eq < 0 {
		return nil
	}

	return parseName(raw[:eq])
}

// valueEnd is the last line of the value of the key at line i: where a
// multi-line array, inline table or string closes.
func (d *doc) valueEnd(i, end int) int {
	_, value, _ := strings.Cut(d.lines[i].code, "=")
	depth := nesting(value)
	for i+1 < end && (depth > 0 || d.lines[i+1].open) {
		i++
		depth += nesting(d.lines[i].code)
	}

	return i
}

func nesting(code string) int {
	return strings.Count(code, "[") + strings.Count(code, "{") - strings.Count(code, "]") - strings.Count(code, "}")
}

// codeOf is a line without the contents of its strings and its comment. ml
// is a multi-line string open from the line before — its quotes, """ or ”' —
// and after this one.
func codeOf(l string, ml *string) string {
	var b strings.Builder
	for i := 0; i < len(l); {
		if *ml != "" {
			j := i
			for j < len(l) && !strings.HasPrefix(l[j:], *ml) {
				if *ml == `"""` && l[j] == '\\' {
					j++
				}
				j++
			}
			if j >= len(l) {
				break
			}
			i = j + len(*ml)
			*ml = ""
			b.WriteString(`""`)

			continue
		}
		switch c := l[i]; {
		case c == '#':
			return b.String()
		case strings.HasPrefix(l[i:], `"""`) || strings.HasPrefix(l[i:], `'''`):
			*ml = l[i : i+3]
			i += 3
		case c == '"' || c == '\'':
			b.WriteString(`""`)
			i = closing(l, i) + 1
			if i == 0 {
				return b.String()
			}
		default:
			b.WriteByte(c)
			i++
		}
	}

	return b.String()
}

// closing is the index of the quote that closes the string opening at i;
// none — -1.
func closing(s string, i int) int {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch {
		case q == '"' && s[j] == '\\':
			j++
		case s[j] == q:
			return j
		}
	}

	return -1
}

// outside is the index of c in s outside of strings; none — -1.
func outside(s string, c byte) int {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case c:
			return i
		case '"', '\'':
			if i = closing(s, i); i < 0 {
				return -1
			}
		}
	}

	return -1
}

// parseName reads a dotted name of a header or a key: bare parts and quoted
// ones, around dots with spaces; no name — nil.
func parseName(s string) []string {
	var parts []string
	i := 0
	for {
		i = skipSpace(s, i)
		if i == len(s) {
			return nil
		}
		var part string
		switch s[i] {
		case '"':
			j := closing(s, i)
			if j < 0 {
				return nil
			}
			p, err := strconv.Unquote(s[i : j+1])
			if err != nil {
				return nil
			}
			part, i = p, j+1
		case '\'':
			j := closing(s, i)
			if j < 0 {
				return nil
			}
			part, i = s[i+1:j], j+1
		default:
			j := i
			for j < len(s) && bare(s[j]) {
				j++
			}
			if j == i {
				return nil
			}
			part, i = s[i:j], j
		}
		parts = append(parts, part)
		i = skipSpace(s, i)
		if i == len(s) {
			return parts
		}
		if s[i] != '.' {
			return nil
		}
		i++
	}
}

func skipSpace(s string, i int) int {
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		i++
	}

	return i
}

// Bare tells a key TOML takes without quotes: letters, digits, _ and -.
func Bare(key string) bool {
	for i := range len(key) {
		if !bare(key[i]) {
			return false
		}
	}

	return key != ""
}

func bare(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}
