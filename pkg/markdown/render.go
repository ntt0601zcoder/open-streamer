package markdown

import (
	"bytes"
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Options configures Render.
type Options struct {
	// Link rewrites a link or image destination; an error fails Render, with the line.
	// nil keeps destinations as written. Unsafe schemes never reach it.
	Link func(dest string, line int) (string, error)
}

// Heading is one heading of a rendered document.
type Heading struct {
	Level int
	Text  string // plain text
	Code  string // the code span when the whole heading is one, else ""
	ID    string
	Line  int
}

// Link is one link or image destination, as written with whitespace and
// control characters removed and before Options.Link rewrites it.
type Link struct {
	Dest string
	Line int
}

// CodeBlock is one fenced code block: the info string, the body as written
// (each line ending in a newline) and the line of the opening fence.
type CodeBlock struct {
	Info, Body string
	Line       int
}

// Doc is a rendered document.
type Doc struct {
	HTML     []byte
	Headings []Heading
	Links    []Link
	Code     []CodeBlock
	Text     string // plain text of the body, for search
}

// MaxInput is the largest source Render accepts; a larger one is an error.
const MaxInput = 4 << 20

// maxNesting caps block containers (quotes and list items), link brackets
// and parentheses in a link destination. Deeper input is text.
const maxNesting = 32

// Render renders src, a document in the subset the package comment lists,
// to HTML. It is safe for concurrent use.
func Render(src []byte, opt Options) (*Doc, error) {
	p, err := run(src, opt)
	if err != nil {
		return nil, err
	}
	return p.doc, nil
}

// renderSteps renders src and returns the parser's step count: one step per
// byte examined and per delimiter-stack operation.
func renderSteps(src []byte) (int, error) {
	p, err := run(src, Options{})
	if p == nil {
		return 0, err
	}
	return p.steps, err
}

// parser is the state of one Render call; nothing in it is shared.
type parser struct {
	opt   Options
	steps int
	err   error

	root      *block
	stack     []*block // open containers, root first
	depth     int      // quotes and items on the stack
	leaf      *block   // the open paragraph, fence or table, or nil
	prevBlank bool

	out  bytes.Buffer
	text strings.Builder
	doc  *Doc
	ids  map[string]bool
	next map[string]int
}

func run(src []byte, opt Options) (*parser, error) {
	if len(src) > MaxInput {
		return nil, fmt.Errorf("markdown: input of %d bytes is over the %d-byte limit", len(src), MaxInput)
	}
	p := &parser{
		opt:  opt,
		doc:  &Doc{},
		ids:  map[string]bool{},
		next: map[string]int{},
	}
	p.parseBlocks(string(src))
	p.renderBlock(p.root, false)
	if p.err != nil {
		return p, p.err
	}
	p.doc.HTML = p.out.Bytes()
	p.doc.Text = p.text.String()
	return p, nil
}

// fail records the first error, with the source line.
func (p *parser) fail(line int, err error) {
	if p.err == nil {
		p.err = fmt.Errorf("markdown: line %d: %w", line, err)
	}
}

// esc writes s HTML-escaped: & < > " ' become entities and NUL becomes U+FFFD.
func (p *parser) esc(s string) {
	last := 0
	for i := 0; i < len(s); i++ {
		p.steps++
		var r string
		switch s[i] {
		case '&':
			r = "&amp;"
		case '<':
			r = "&lt;"
		case '>':
			r = "&gt;"
		case '"':
			r = "&#34;"
		case '\'':
			r = "&#39;"
		case 0:
			r = "�"
		default:
			continue
		}
		p.out.WriteString(s[last:i])
		p.out.WriteString(r)
		last = i + 1
	}
	p.out.WriteString(s[last:])
}

// attr writes ` name="value"` with value escaped.
func (p *parser) attr(name, value string) {
	p.out.WriteByte(' ')
	p.out.WriteString(name)
	p.out.WriteString(`="`)
	p.esc(value)
	p.out.WriteByte('"')
}

// resolve checks a destination and passes it through Options.Link. It
// reports false when the destination is unsafe, or when the callback failed
// (p.err is then set). A safe destination is recorded in Doc.Links.
func (p *parser) resolve(dest string, line int) (string, bool) {
	d := p.cleanDest(dest)
	if !p.safeDest(d) {
		return "", false
	}
	p.doc.Links = append(p.doc.Links, Link{Dest: d, Line: line})
	if p.opt.Link == nil {
		return d, true
	}
	r, err := p.opt.Link(d, line)
	if err != nil {
		p.fail(line, err)
		return "", false
	}
	r = p.cleanDest(r)
	if !p.safeDest(r) {
		p.fail(line, errUnsafeRewrite)
		return "", false
	}
	return r, true
}

var errUnsafeRewrite = errors.New("the link callback returned an unsafe destination")

// cleanDest removes ASCII whitespace and control characters.
func (p *parser) cleanDest(s string) string {
	p.steps += len(s)
	if strings.IndexFunc(s, isSpaceOrControl) < 0 {
		return s
	}
	return strings.Map(func(r rune) rune {
		if isSpaceOrControl(r) {
			return -1
		}
		return r
	}, s)
}

func isSpaceOrControl(r rune) bool { return r <= ' ' || r == 0x7f }

// safeDest reports whether d is relative (no scheme, not starting with //,
// no backslash) or its scheme is http, https or mailto.
func (p *parser) safeDest(d string) bool {
	p.steps += len(d)
	if strings.HasPrefix(d, "//") || strings.IndexByte(d, '\\') >= 0 {
		return false
	}
	for i := 0; i < len(d); i++ {
		switch d[i] {
		case '/', '?', '#':
			return true
		case ':':
			switch strings.ToLower(d[:i]) {
			case "http", "https", "mailto":
				return true
			}
			return false
		}
	}
	return true
}

// uniqueID returns base, or base-2, base-3, … when base is taken.
func (p *parser) uniqueID(base string) string {
	if base == "" {
		base = "section"
	}
	if !p.ids[base] {
		p.ids[base] = true
		return base
	}
	n := max(p.next[base], 2)
	for {
		p.steps++
		id := base + "-" + strconv.Itoa(n)
		n++
		if !p.ids[id] {
			p.next[base] = n
			p.ids[id] = true
			return id
		}
	}
}

// renderBlock writes b and its children. In a tight list, an item's
// paragraphs have no <p>.
func (p *parser) renderBlock(b *block, tight bool) {
	if p.err != nil {
		return
	}
	switch b.kind {
	case bDoc:
		for _, c := range b.children {
			p.renderBlock(c, false)
		}
	case bQuote:
		p.out.WriteString("<blockquote")
		if class := p.callout(b); class != "" {
			p.attr("class", class)
		}
		p.out.WriteString(">\n")
		for _, c := range b.children {
			p.renderBlock(c, false)
		}
		p.out.WriteString("</blockquote>\n")
	case bList:
		p.renderList(b)
	case bItem:
		p.renderItem(b, tight)
	case bPara:
		p.renderPara(b, tight)
	case bHeading:
		p.renderHeading(b)
	case bFence:
		p.renderFence(b)
	case bTable:
		p.renderTable(b)
	case bRule:
		p.out.WriteString("<hr>\n")
	}
}

// callout returns note, warning or caution for a quote whose first
// paragraph opens with **Note:**, **Warning:** or **Caution:**.
func (p *parser) callout(b *block) string {
	if len(b.children) == 0 || b.children[0].kind != bPara {
		return ""
	}
	first := b.children[0].lines[0].s
	p.steps += min(len(first), 12)
	for _, c := range [...]struct{ prefix, class string }{
		{"**Note:**", "note"}, {"**Warning:**", "warning"}, {"**Caution:**", "caution"},
	} {
		if strings.HasPrefix(first, c.prefix) {
			return c.class
		}
	}
	return ""
}

func (p *parser) renderList(b *block) {
	tag := "ul"
	if b.ordered {
		tag = "ol"
	}
	p.out.WriteString("<" + tag)
	if b.ordered && b.start != 1 {
		p.attr("start", strconv.Itoa(b.start))
	}
	p.out.WriteString(">\n")
	for _, item := range b.children {
		p.renderBlock(item, !b.loose)
	}
	p.out.WriteString("</" + tag + ">\n")
}

func (p *parser) renderItem(b *block, tight bool) {
	p.out.WriteString("<li>")
	for i, c := range b.children {
		if tight && c.kind == bPara {
			p.renderPara(c, true)
			if i < len(b.children)-1 {
				p.out.WriteByte('\n')
			}
			continue
		}
		if i == 0 {
			p.out.WriteByte('\n')
		}
		p.renderBlock(c, false)
	}
	p.out.WriteString("</li>\n")
}

// inlineOf parses lines joined by line endings, trailing spaces dropped.
func (p *parser) inlineOf(lines []srcLine) *inline {
	starts := make([]int, len(lines))
	nums := make([]int, len(lines))
	var sb strings.Builder
	for i, l := range lines {
		if i > 0 {
			sb.WriteByte('\n')
		}
		starts[i], nums[i] = sb.Len(), l.n
		sb.WriteString(p.trimRight(l.s))
	}
	in := p.newInline(sb.String(), starts, nums)
	in.parse()
	return in
}

// addText appends a leaf's plain text to Doc.Text.
func (p *parser) addText(s string) {
	if s == "" {
		return
	}
	p.text.WriteString(s)
	p.text.WriteByte('\n')
}

func (p *parser) renderPara(b *block, tight bool) {
	in := p.inlineOf(b.lines)
	p.addText(in.plain())
	if !tight {
		p.out.WriteString("<p>")
	}
	in.html()
	if !tight {
		p.out.WriteString("</p>\n")
	}
}

func (p *parser) renderHeading(b *block) {
	text, id := b.text, ""
	if i := strings.LastIndex(text, "{#"); i >= 0 && strings.HasSuffix(text, "}") {
		p.steps += len(text) - i
		if cand := text[i+2 : len(text)-1]; validWord(cand) {
			text, id = p.trimRight(text[:i]), cand
		}
	}
	in := p.inlineOf([]srcLine{{text, b.line}})
	plain := in.plain()
	code, _ := in.onlyCode()
	if id == "" {
		p.steps += len(plain)
		id = Slug(plain)
	}
	id = p.uniqueID(id)
	p.doc.Headings = append(p.doc.Headings, Heading{Level: b.level, Text: plain, Code: code, ID: id, Line: b.line})
	p.addText(plain)
	tag := "h" + strconv.Itoa(b.level)
	p.out.WriteString("<" + tag)
	p.attr("id", id)
	p.out.WriteByte('>')
	in.html()
	p.out.WriteString("</" + tag + ">\n")
}

// validWord matches ^[a-z0-9._+-]+$, the rule for fence words and {#id}.
func validWord(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', isDigit(c), c == '.', c == '_', c == '+', c == '-':
		default:
			return false
		}
	}
	return true
}

func (p *parser) renderFence(b *block) {
	var body strings.Builder
	for _, l := range b.lines {
		body.WriteString(l.s)
		body.WriteByte('\n')
	}
	p.steps += body.Len()
	p.doc.Code = append(p.doc.Code, CodeBlock{Info: b.info, Body: body.String(), Line: b.line})
	p.addText(strings.TrimSuffix(body.String(), "\n"))
	p.out.WriteString("<pre><code")
	word := b.info
	if i := strings.IndexAny(word, " \t"); i >= 0 {
		word = word[:i]
	}
	if validWord(word) {
		p.attr("class", "language-"+word)
	}
	p.out.WriteByte('>')
	p.esc(body.String())
	p.out.WriteString("</code></pre>\n")
}

func (p *parser) renderTable(b *block) {
	p.out.WriteString("<table>\n<thead>\n")
	p.renderRow(b, b.header, "th")
	p.out.WriteString("</thead>\n")
	if len(b.lines) > 0 {
		p.out.WriteString("<tbody>\n")
		for _, r := range b.lines {
			p.renderRow(b, r, "td")
		}
		p.out.WriteString("</tbody>\n")
	}
	p.out.WriteString("</table>\n")
}

// renderRow writes one row with exactly the header's cells: a short row is
// padded, a long one cut.
func (p *parser) renderRow(b *block, r srcLine, tag string) {
	cells := p.splitCells(p.trim(r.s))
	p.out.WriteString("<tr>\n")
	var plain []string
	for i, a := range b.align {
		p.steps++
		p.out.WriteString("<" + tag)
		if a != "" {
			p.attr("class", a)
		}
		p.out.WriteByte('>')
		if i < len(cells) {
			in := p.inlineOf([]srcLine{{cells[i], r.n}})
			plain = append(plain, in.plain())
			in.html()
		}
		p.out.WriteString("</" + tag + ">\n")
	}
	p.out.WriteString("</tr>\n")
	p.addText(strings.Join(plain, " "))
}
