package docs_test

// The line scanner of the docs tests, and the helpers every docs/*_test.go
// file shares (M6c's C1 and C2). The scanner reads Markdown as pkg/markdown
// does, as far as the checks need: a fence opens with three or more
// backticks (a "~~~" line is no fence, TestFencesHaveLanguage refuses it),
// and a heading is "#" to "####" followed by a space, after at most three
// spaces. Everything here reads the sources, never the built HTML.
//
// Other test files of package docs_test name their own top-level
// identifiers by their topic (config…, metric…, event…, cli…, pkg…,
// release…), so that two tasks never declare the same name.

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
)

// page is one Markdown page of the site, or a lint fixture.
type page struct {
	path  string         // relative to docs/ (or to a fixture's root), e.g. "how-to/enable-tls.md"
	front map[string]any // the front matter: title, description, type, weight, audience, stub, edit, version, date
	lines []string       // body lines after the front matter
	first int            // the file's line number of lines[0], counted from 1
}

// lineNo is the file's line number of p.lines[i].
func (p page) lineNo(i int) int { return p.first + i }

// heading is a "#" to "####" heading outside fences. text is the code
// span's content when the whole heading is one code span (code is then the
// same), and otherwise the heading's plain text (plain); an explicit
// "{#id}" at its end is left out of both. line is the file's line number.
type heading struct {
	level      int
	text, code string
	line       int
}

// fence is a fenced code block: its info string (trimmed), its body (the
// lines between the fences, without block-quote markers and the opening
// fence's indentation, joined by "\n"), the file's line number of its
// opening fence, its indentation, and whether the page ends before a
// closing fence.
type fence struct {
	info, body string
	line       int
	indent     int // the opening fence's indentation, a tab counting 4
	unclosed   bool
}

// table is a pipe table outside fences: a header row, a delimiter row and
// its body rows. under holds the texts (as heading.text) of the headings
// that enclose it, outermost first: a table below "## a" and "### b" has
// under ["a", "b"]. header and rows are cells, trimmed, with "\|" read as
// "|" and nothing else changed (a cell "`-name`" keeps its backticks).
// line is the file's line number of the header row.
type table struct {
	under  []string
	header []string
	rows   [][]string
	line   int
}

// numbered is one line of text with the file's line number it came from.
type numbered struct {
	line int
	text string
}

// parsePage splits data into front matter and body. A page that does not
// start with a "---" line has no front matter (front is nil); one whose
// front matter is not closed, or is not a YAML mapping, is an error.
func parsePage(rel string, data []byte) (page, error) {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.TrimSuffix(text, "\n")
	lines := strings.Split(text, "\n")
	p := page{path: rel, lines: lines, first: 1}
	if len(lines) == 0 || lines[0] != "---" {
		return p, nil
	}
	end := slices.Index(lines[1:], "---")
	if end < 0 {
		return page{}, errors.New("the front matter is not closed by a --- line")
	}
	end++
	front := map[string]any{}
	dec := yaml.NewDecoder(strings.NewReader(strings.Join(lines[1:end], "\n")))
	if err := dec.Decode(&front); err != nil && !errors.Is(err, io.EOF) {
		return page{}, errors.New("the front matter is not a YAML mapping: " + err.Error())
	}
	p.front = front
	p.lines = lines[end+1:]
	p.first = end + 2
	return p, nil
}

// readPages parses every .md file of fsys, sorted by path.
func readPages(t *testing.T, fsys fs.FS) []page {
	t.Helper()
	var out []page
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(name, ".md") {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		p, err := parsePage(name, data)
		if err != nil {
			return errors.New(name + ": " + err.Error())
		}
		out = append(out, p)
		return nil
	})
	if err != nil {
		t.Fatalf("read pages: %v", err)
	}
	return out
}

// loadPages returns every .md page of docs.Source().
func loadPages(t *testing.T) []page {
	t.Helper()
	return readPages(t, docs.Source())
}

// pageAt returns the page at rel, relative to docs/, from docs.Source().
func pageAt(t *testing.T, rel string) page {
	t.Helper()
	data, err := fs.ReadFile(docs.Source(), rel)
	if err != nil {
		t.Fatalf("page %s: %v", rel, err)
	}
	p, err := parsePage(rel, data)
	if err != nil {
		t.Fatalf("page %s: %v", rel, err)
	}
	return p
}

// repoRoot is the repository's root directory: the tests of package docs
// run in docs/.
func repoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("repository root: %v", err)
	}
	return root
}

// fenceOpenRE is an opening fence: three or more backticks and an info
// string that holds no backtick, after any indentation.
var fenceOpenRE = regexp.MustCompile("^([ \t]*)(`{3,})([^`]*)$")

// The roles of a body line in scanFences' result.
const (
	outside   = iota // not part of a fence
	fenceLine        // an opening or a closing fence
	codeLine         // a line inside a fence
)

// quoteRE is the block-quote markers at the start of a line.
var quoteRE = regexp.MustCompile(`^(?:[ \t]*>[ \t]?)+`)

// unquote removes the block-quote markers at the start of line, so that a
// fence inside a call-out is read as the fence pkg/markdown renders.
func unquote(line string) string { return quoteRE.ReplaceAllString(line, "") }

// scanFences returns p's fences, and each body line's role: outside,
// fenceLine or codeLine. A fence is found after any block-quote markers;
// the lines of a fence opened in a block quote lose theirs too.
func scanFences(p page) ([]fence, []int) {
	in := make([]int, len(p.lines))
	var out []fence
	for i := 0; i < len(p.lines); i++ {
		open := unquote(p.lines[i])
		m := fenceOpenRE.FindStringSubmatch(open)
		if m == nil {
			continue
		}
		// Only a fence opened in a block quote loses the quote markers of
		// its lines: in any other fence, "> x" is code.
		strip := func(l string) string { return l }
		if open != p.lines[i] {
			strip = unquote
		}
		indent, ticks := width(m[1]), len(m[2])
		f := fence{info: strings.TrimSpace(m[3]), line: p.lineNo(i), indent: indent, unclosed: true}
		in[i] = fenceLine
		var body []string
		j := i + 1
		for ; j < len(p.lines); j++ {
			in[j] = codeLine
			l := strip(p.lines[j])
			if closes(l, ticks) {
				in[j] = fenceLine
				f.unclosed = false
				break
			}
			body = append(body, dedent(l, indent))
		}
		f.body = strings.Join(body, "\n")
		out = append(out, f)
		i = j
	}
	return out, in
}

// width is the width of the indentation s, a tab counting 4.
func width(s string) int {
	return len(s) + 3*strings.Count(s, "\t")
}

// closes reports whether line closes a fence opened with ticks backticks:
// only backticks, at least as many, and spaces.
func closes(line string, ticks int) bool {
	s := strings.TrimSpace(line)
	return len(s) >= ticks && strings.Trim(s, "`") == ""
}

// dedent removes up to n leading spaces from line.
func dedent(line string, n int) string {
	for i := 0; i < n && strings.HasPrefix(line, " "); i++ {
		line = line[1:]
	}
	return line
}

// fences returns p's fenced code blocks.
func fences(p page) []fence {
	f, _ := scanFences(p)
	return f
}

// proseLines returns the body lines outside fences with their line
// numbers, inline code removed (stripCode).
func proseLines(p page) []numbered {
	_, in := scanFences(p)
	var out []numbered
	for i, l := range p.lines {
		if in[i] == outside {
			out = append(out, numbered{p.lineNo(i), stripCode(l)})
		}
	}
	return out
}

// prose returns the body lines outside fences, inline code removed.
func prose(p page) []string {
	lines := proseLines(p)
	out := make([]string, 0, len(lines))
	for _, l := range lines {
		out = append(out, l.text)
	}
	return out
}

// span is a code span of a line: its byte range, backticks included, and
// its content.
type span struct {
	start, end int
	content    string
}

// codeSpans returns the code spans of line, as CommonMark reads them on one
// line: a run of n backticks opens a span that the next run of exactly n
// closes; a backslash outside code escapes the next character; an opening
// run that is never closed is literal text. The content loses one leading
// and one trailing space when it has both and is not only spaces.
func codeSpans(line string) []span {
	var out []span
	for i := 0; i < len(line); {
		switch line[i] {
		case '\\':
			i += 2
			continue
		case '`':
		default:
			i++
			continue
		}
		n := run(line, i)
		end := -1
		for j := i + n; j < len(line); {
			if line[j] != '`' {
				j++
				continue
			}
			m := run(line, j)
			if m == n {
				end = j
				break
			}
			j += m
		}
		if end < 0 {
			i += n
			continue
		}
		c := line[i+n : end]
		if len(c) >= 2 && c[0] == ' ' && c[len(c)-1] == ' ' && strings.Trim(c, " ") != "" {
			c = c[1 : len(c)-1]
		}
		out = append(out, span{start: i, end: end + n, content: c})
		i = end + n
	}
	return out
}

// run is the length of the run of backticks at line[i:].
func run(line string, i int) int {
	n := 0
	for i+n < len(line) && line[i+n] == '`' {
		n++
	}
	return n
}

// stripCode removes the code spans of line.
func stripCode(line string) string {
	spans := codeSpans(line)
	if len(spans) == 0 {
		return line
	}
	var b strings.Builder
	last := 0
	for _, s := range spans {
		b.WriteString(line[last:s.start])
		last = s.end
	}
	b.WriteString(line[last:])
	return b.String()
}

// spans returns the contents of the code spans of s, in order: the values
// of a table cell such as "`hls`, `dash`".
func spans(s string) []string {
	list := codeSpans(s)
	out := make([]string, 0, len(list))
	for _, c := range list {
		out = append(out, c.content)
	}
	return out
}

var (
	headingRE = regexp.MustCompile(`^ {0,3}(#{1,4})[ \t]+(.*?)[ \t]*$`)
	idRE      = regexp.MustCompile(`[ \t]*\{#[a-z0-9._+-]+\}$`)
	linkRE    = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	escapeRE  = regexp.MustCompile(`^\\[!-/:-@\[-` + "`" + `{-~]$`)
)

// headings returns p's headings outside fences.
func headings(p page) []heading {
	_, in := scanFences(p)
	var out []heading
	for i, l := range p.lines {
		if in[i] != outside {
			continue
		}
		m := headingRE.FindStringSubmatch(l)
		if m == nil || m[2] == "" {
			continue
		}
		raw := idRE.ReplaceAllString(m[2], "")
		h := heading{level: len(m[1]), line: p.lineNo(i)}
		if s := codeSpans(raw); len(s) == 1 && s[0].start == 0 && s[0].end == len(raw) {
			h.code, h.text = s[0].content, s[0].content
		} else {
			h.text = plain(raw)
		}
		out = append(out, h)
	}
	return out
}

// plain is the text of inline Markdown s: code spans as their content,
// links and images as their text, emphasis markers and backslash escapes
// removed.
func plain(s string) string {
	var b strings.Builder
	last := 0
	for _, c := range codeSpans(s) {
		b.WriteString(plainText(s[last:c.start]))
		b.WriteString(c.content)
		last = c.end
	}
	b.WriteString(plainText(s[last:]))
	return strings.TrimSpace(b.String())
}

// plainText is plain for text that holds no code span.
func plainText(s string) string {
	s = linkRE.ReplaceAllString(s, "$1")
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && escapeRE.MatchString(s[i:i+2]):
			b.WriteByte(s[i+1])
			i++
		case s[i] == '*':
		default:
			b.WriteByte(s[i])
		}
	}
	return b.String()
}

// delimRE is a table's delimiter row.
var delimRE = regexp.MustCompile(`^\|?[ \t]*:?-+:?[ \t]*(\|[ \t]*:?-+:?[ \t]*)*\|?$`)

// tables returns p's pipe tables outside fences, in order. A table is a
// line starting with "|" (after spaces) followed by a delimiter row; its
// body is the lines that follow and start with "|".
func tables(p page) []table {
	_, in := scanFences(p)
	type level struct {
		n    int
		text string
	}
	var stack []level
	heads := map[int]heading{}
	for _, h := range headings(p) {
		heads[h.line] = h
	}
	var out []table
	for i := 0; i < len(p.lines); i++ {
		if in[i] != outside {
			continue
		}
		if h, ok := heads[p.lineNo(i)]; ok {
			for len(stack) > 0 && stack[len(stack)-1].n >= h.level {
				stack = stack[:len(stack)-1]
			}
			stack = append(stack, level{h.level, h.text})
			continue
		}
		row := strings.TrimSpace(p.lines[i])
		if !strings.HasPrefix(row, "|") || i+1 >= len(p.lines) || in[i+1] != outside || !delimRE.MatchString(strings.TrimSpace(p.lines[i+1])) {
			continue
		}
		t := table{header: cells(row), line: p.lineNo(i)}
		for _, s := range stack {
			t.under = append(t.under, s.text)
		}
		j := i + 2
		for ; j < len(p.lines) && in[j] == outside; j++ {
			r := strings.TrimSpace(p.lines[j])
			if !strings.HasPrefix(r, "|") {
				break
			}
			t.rows = append(t.rows, cells(r))
		}
		out = append(out, t)
		i = j - 1
	}
	return out
}

// cells splits a table row on the pipes that no backslash escapes, without
// the leading and trailing pipe; each cell is trimmed, with "\|" read as
// "|".
func cells(row string) []string {
	row = strings.TrimPrefix(row, "|")
	if strings.HasSuffix(row, "|") && !strings.HasSuffix(row, `\|`) {
		row = row[:len(row)-1]
	}
	var out []string
	var b strings.Builder
	for i := 0; i < len(row); i++ {
		switch {
		case row[i] == '\\' && i+1 < len(row) && row[i+1] == '|':
			b.WriteByte('|')
			i++
		case row[i] == '|':
			out = append(out, strings.TrimSpace(b.String()))
			b.Reset()
		default:
			b.WriteByte(row[i])
		}
	}
	return append(out, strings.TrimSpace(b.String()))
}

// rows returns the body rows (the header and delimiter rows excluded) of
// every table of p that has a heading with the text under anywhere among
// those enclosing it, at every place that heading occurs: rows(p, "Query
// options") reads the tables below each "#### Query options", and
// rows(p, "openstreamer") reads those of "## `openstreamer`" and of its
// "###" subsections.
func rows(p page, under string) [][]string {
	var out [][]string
	for _, t := range tables(p) {
		if slices.Contains(t.under, under) {
			out = append(out, t.rows...)
		}
	}
	return out
}

// entries returns p's reference entries: the "###" headings whose whole
// text is one code span, as the code → its line. An entry that appears
// twice fails the test.
func entries(t testing.TB, p page) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, h := range headings(p) {
		if h.level != 3 || h.code == "" {
			continue
		}
		if first, ok := out[h.code]; ok {
			t.Errorf("%s:%d: the entry %q appears twice (first at line %d)", p.path, h.line, h.code, first)
			continue
		}
		out[h.code] = h.line
	}
	return out
}

// isGenerated reports whether p is generated (its front matter sets edit).
func isGenerated(p page) bool {
	s, _ := p.front["edit"].(string)
	return s != ""
}

// isStub reports whether p's front matter sets stub: true.
func isStub(p page) bool {
	b, _ := p.front["stub"].(bool)
	return b
}

// pageDir is the directory of p's path, for resolving its relative links.
func pageDir(p page) string { return path.Dir(p.path) }

// readFixture reads a file under docs/testdata.
func readFixture(t *testing.T, rel string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", filepath.FromSlash(rel)))
	if err != nil {
		t.Fatalf("fixture %s: %v", rel, err)
	}
	return bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
}

// scanSample is the page TestScanner reads.
const scanSample = `---
title: Sample
description: A sample.
type: reference
---

# Title text

Intro with ` + "`code`" + ` and a [link](x.md).

## ` + "`openstreamer`" + `

| Flag | Meaning |
|---|---|
| ` + "`-config`" + ` | The file \| a pipe. |

### ` + "`openstreamer hash-password`" + `

| Flag | Meaning |
| --- | --- |
| ` + "`-x`" + ` | Sub. |

#### Query options

| Key | Meaning |
|---|---|
| ` + "`a`" + ` | One. |

` + "```" + `sh
## not a heading
| not | a table |
|---|---|
` + "```" + `

## Other **bold** [text](y.md) {#other}

#### Query options

| Key | Meaning |
|---|---|
| ` + "`b`" + ` | Two. |

### ` + "`dup`" + `

### ` + "`dup`" + `

##### too deep

  ` + "```" + `yaml other
  a: 1
  ` + "```" + `
`

// recorder is a testing.TB that keeps its errors.
type recorder struct {
	testing.TB
	errs []string
}

func (r *recorder) Helper() {}

func (r *recorder) Errorf(format string, a ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, a...))
}

func TestScanner(t *testing.T) {
	p, err := parsePage("reference/sample.md", []byte(scanSample))
	if err != nil {
		t.Fatal(err)
	}
	if p.front["title"] != "Sample" || p.first != 6 || p.lines[0] != "" {
		t.Errorf("front matter or body: %v, first %d", p.front, p.first)
	}

	hs := headings(p)
	got := make([]string, 0, len(hs))
	for _, h := range hs {
		got = append(got, fmt.Sprintf("%d %q %q %d", h.level, h.text, h.code, h.line))
	}
	want := []string{
		`1 "Title text" "" 7`,
		`2 "openstreamer" "openstreamer" 11`,
		`3 "openstreamer hash-password" "openstreamer hash-password" 17`,
		`4 "Query options" "" 23`,
		`2 "Other bold text" "" 35`,
		`4 "Query options" "" 37`,
		`3 "dup" "dup" 43`,
		`3 "dup" "dup" 45`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("headings:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	got = nil
	for _, tb := range tables(p) {
		got = append(got, fmt.Sprintf("%q %q %q %d", tb.under, tb.header, tb.rows, tb.line))
	}
	want = []string{
		`["Title text" "openstreamer"] ["Flag" "Meaning"] [["` + "`-config`" + `" "The file | a pipe."]] 13`,
		`["Title text" "openstreamer" "openstreamer hash-password"] ["Flag" "Meaning"] [["` + "`-x`" + `" "Sub."]] 19`,
		`["Title text" "openstreamer" "openstreamer hash-password" "Query options"] ["Key" "Meaning"] [["` + "`a`" + `" "One."]] 25`,
		`["Title text" "Other bold text" "Query options"] ["Key" "Meaning"] [["` + "`b`" + `" "Two."]] 39`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("tables:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	firsts := func(under string) []string {
		list := rows(p, under)
		out := make([]string, 0, len(list))
		for _, r := range list {
			out = append(out, r[0])
		}
		return out
	}
	if got := firsts("openstreamer"); !slices.Equal(got, []string{"`-config`", "`-x`", "`a`"}) {
		t.Errorf("rows under openstreamer, its subsections included: %q", got)
	}
	if got := firsts("Query options"); !slices.Equal(got, []string{"`a`", "`b`"}) {
		t.Errorf("rows under every Query options: %q", got)
	}
	if got := firsts("missing"); len(got) != 0 {
		t.Errorf("rows under a missing heading: %q", got)
	}

	rec := &recorder{TB: t}
	e := entries(rec, p)
	if len(e) != 2 || e["openstreamer hash-password"] != 17 || e["dup"] != 43 {
		t.Errorf("entries: %v", e)
	}
	if len(rec.errs) != 1 || !strings.Contains(rec.errs[0], `"dup" appears twice (first at line 43)`) {
		t.Errorf("entries' errors: %q", rec.errs)
	}

	f := fences(p)
	if len(f) != 2 || f[0].info != "sh" || f[0].line != 29 || f[0].body != "## not a heading\n| not | a table |\n|---|---|" ||
		f[1].info != "yaml other" || f[1].body != "a: 1" || f[1].unclosed {
		t.Errorf("fences: %+v", f)
	}
	q, err := parsePage("how-to/q.md", []byte("> **Note:** run:\n>\n> ```sh\n>   make build\n> ```\nafter\n"))
	if err != nil {
		t.Fatal(err)
	}
	if qf := fences(q); len(qf) != 1 || qf[0].info != "sh" || qf[0].body != "  make build" || qf[0].unclosed || qf[0].line != 3 {
		t.Errorf("a fence in a block quote: %+v", qf)
	}
	if got := prose(q); !slices.Equal(got, []string{"> **Note:** run:", ">", "after"}) {
		t.Errorf("prose around a quoted fence: %q", got)
	}
	plainFence, err := parsePage("how-to/r.md", []byte("```text\n> quoted output\n```\n"))
	if err != nil {
		t.Fatal(err)
	}
	if pf := fences(plainFence); len(pf) != 1 || pf[0].body != "> quoted output" {
		t.Errorf("a fence outside a quote keeps its > lines: %+v", pf)
	}
	for _, l := range prose(p) {
		if strings.Contains(l, "`") || strings.Contains(l, "not a heading") {
			t.Errorf("prose holds code: %q", l)
		}
	}
	if !isStub(page{front: map[string]any{"stub": true}}) || isGenerated(p) || pageDir(p) != "reference" {
		t.Error("isStub, isGenerated or pageDir")
	}
	if got := spans("`a`, ``b ` c``, \\`d and `e"); !slices.Equal(got, []string{"a", "b ` c"}) {
		t.Errorf("spans: %q", got)
	}
	if got := plain("**Bold** and *em* \\* [link](x.md) `code`"); got != "Bold and em * link code" {
		t.Errorf("plain: %q", got)
	}
	if root := repoRoot(t); filepath.Base(root) == "docs" {
		t.Errorf("repoRoot: %s", root)
	}
	if pageAt(t, "how-to/_index.md").front["type"] != "landing" {
		t.Error("pageAt(how-to/_index.md)")
	}
}
