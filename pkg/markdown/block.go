package markdown

import "strings"

// maxColumns caps a table's columns, so padding short rows stays linear.
const maxColumns = 64

type blockKind uint8

const (
	bDoc blockKind = iota
	bQuote
	bList
	bItem
	bPara
	bHeading
	bFence
	bTable
	bRule
)

type srcLine struct {
	s string
	n int // 1-based source line
}

type block struct {
	kind     blockKind
	children []*block
	line     int

	// bList.
	ordered bool
	delim   byte // '-', '+', '*', '.' or ')'
	start   int
	loose   bool

	// bItem: the columns a continuation line is indented by.
	width int

	// bPara: text lines; bFence: body lines; bTable: body rows.
	lines []srcLine

	// bHeading.
	level int
	text  string

	// bFence.
	info     string
	fenceLen int
	fenceInd int

	// bTable.
	header srcLine
	align  []string
}

// cursor is the rest of a line and the column its first byte sits at, so
// tabs expand to the right stop after container prefixes are removed.
type cursor struct {
	s   string
	col int
}

func (p *parser) parseBlocks(src string) {
	p.root = &block{kind: bDoc}
	p.stack = []*block{p.root}
	n := 0
	for len(src) > 0 {
		n++
		i := strings.IndexByte(src, '\n')
		var line string
		if i < 0 {
			line, src = src, ""
		} else {
			line, src = src[:i], src[i+1:]
		}
		p.steps += len(line) + 1
		line = strings.TrimSuffix(line, "\r")
		p.addLine(line, n)
	}
}

func (p *parser) top() *block { return p.stack[len(p.stack)-1] }

func (p *parser) push(b *block) {
	p.stack = append(p.stack, b)
	if b.kind == bQuote || b.kind == bItem {
		p.depth++
	}
}

// popTo closes the containers from index k on.
func (p *parser) popTo(k int) {
	for len(p.stack) > k {
		p.steps++
		b := p.top()
		if b.kind == bQuote || b.kind == bItem {
			p.depth--
		}
		p.stack = p.stack[:len(p.stack)-1]
	}
}

// closeTo closes the leaf and the containers from index k on, and a list
// left on top without its item.
func (p *parser) closeTo(k int) {
	if k >= len(p.stack) {
		return
	}
	p.leaf = nil
	p.popTo(k)
	for p.top().kind == bList {
		p.popTo(len(p.stack) - 1)
	}
}

// addChild appends b to the top container. A second block in an item after
// a blank line makes the item's list loose.
func (p *parser) addChild(b *block) {
	parent := p.top()
	if parent.kind == bItem && p.prevBlank && len(parent.children) > 0 {
		p.stack[len(p.stack)-2].loose = true
	}
	parent.children = append(parent.children, b)
}

func (p *parser) addLine(raw string, n int) {
	c := cursor{s: raw}
	matched := 1
	for ; matched < len(p.stack); matched++ {
		b := p.stack[matched]
		ok := false
		switch b.kind {
		case bQuote:
			c, ok = p.quoteMarker(c)
		case bList:
			ok = true
		case bItem:
			switch {
			case p.blank(c):
				c, ok = p.strip(c, b.width), true
			case p.indent(c) >= b.width:
				c, ok = p.strip(c, b.width), true
			}
		case bDoc, bPara, bHeading, bFence, bTable, bRule:
			// Never on the stack.
		}
		if !ok {
			break
		}
	}
	all := matched == len(p.stack)

	if all && p.leaf != nil && p.leaf.kind == bFence {
		p.fenceLine(c, n)
		return
	}
	if p.blank(c) {
		p.closeTo(matched)
		p.leaf = nil
		p.prevBlank = true
		return
	}
	if all && p.leaf != nil {
		switch p.leaf.kind {
		case bPara:
			if p.tryTable(c) {
				p.prevBlank = false
				return
			}
		case bTable:
			if !p.startsBlock(c) {
				p.leaf.lines = append(p.leaf.lines, srcLine{p.trim(c.s), n})
				return
			}
		case bDoc, bQuote, bList, bItem, bHeading, bFence, bRule:
			// Not an open leaf, or handled above.
		}
	}

	opened := false
	interrupt := all && p.leaf != nil && p.leaf.kind == bPara
	for p.depth < maxNesting && p.indent(c) < 4 {
		if c2, ok := p.quoteMarker(c); ok {
			p.closeTo(matched)
			p.leaf = nil
			q := &block{kind: bQuote, line: n}
			p.addChild(q)
			p.push(q)
			matched = len(p.stack)
			c, opened, interrupt = c2, true, false
			continue
		}
		if p.isRule(c) {
			break
		}
		m, ok := p.itemMarker(c, interrupt)
		if !ok {
			break
		}
		var list *block
		if prev := p.stack[matched-1]; prev.kind == bList && prev.ordered == m.ordered && prev.delim == m.delim {
			p.leaf = nil
			p.popTo(matched)
			if p.prevBlank && len(prev.children) > 0 {
				prev.loose = true
			}
			list = prev
		} else {
			p.closeTo(matched)
			p.leaf = nil
			list = &block{kind: bList, line: n, ordered: m.ordered, delim: m.delim, start: m.start}
			p.addChild(list)
			p.push(list)
		}
		item := &block{kind: bItem, line: n, width: m.width}
		list.children = append(list.children, item)
		p.push(item)
		matched = len(p.stack)
		c, opened, interrupt = m.content, true, false
	}

	defer func() { p.prevBlank = false }()
	if p.blank(c) {
		// An item or quote marker with nothing after it.
		return
	}
	if level, text, ok := p.heading(c); ok {
		p.closeTo(matched)
		p.leaf = nil
		p.addChild(&block{kind: bHeading, line: n, level: level, text: text})
		return
	}
	if ind, length, info, ok := p.fenceOpen(c); ok {
		p.closeTo(matched)
		f := &block{kind: bFence, line: n, info: info, fenceLen: length, fenceInd: ind}
		p.addChild(f)
		p.leaf = f
		return
	}
	if p.isRule(c) {
		p.closeTo(matched)
		p.leaf = nil
		p.addChild(&block{kind: bRule, line: n})
		return
	}
	text := p.trimLeft(c.s)
	if !opened && p.leaf != nil && p.leaf.kind == bPara {
		// A continuation line, lazy when some container did not match.
		p.leaf.lines = append(p.leaf.lines, srcLine{text, n})
		return
	}
	p.closeTo(matched)
	para := &block{kind: bPara, line: n, lines: []srcLine{{text, n}}}
	p.addChild(para)
	p.leaf = para
}

// fenceLine adds a body line to the open fence, or closes it.
func (p *parser) fenceLine(c cursor, n int) {
	f := p.leaf
	if ind := p.indent(c); ind < 4 {
		s := p.strip(c, ind).s
		k := p.count(s, '`')
		if k >= f.fenceLen && p.blank(cursor{s: s[k:]}) {
			p.leaf = nil
			return
		}
	}
	ind := min(p.indent(c), f.fenceInd)
	f.lines = append(f.lines, srcLine{p.strip(c, ind).s, n})
}

// tryTable turns the open paragraph's last line into a table header when c
// is a delimiter row with as many cells.
func (p *parser) tryTable(c cursor) bool {
	s := p.trim(c.s)
	if strings.IndexByte(s, '|') < 0 {
		return false
	}
	p.steps += len(s)
	cells := p.splitCells(s)
	if len(cells) > maxColumns {
		return false
	}
	align := make([]string, len(cells))
	for i, cell := range cells {
		a, ok := p.delimCell(cell)
		if !ok {
			return false
		}
		align[i] = a
	}
	para := p.leaf
	head := para.lines[len(para.lines)-1]
	if strings.IndexByte(head.s, '|') < 0 || len(p.splitCells(p.trim(head.s))) != len(cells) {
		return false
	}
	para.lines = para.lines[:len(para.lines)-1]
	parent := p.top()
	if len(para.lines) == 0 {
		parent.children = parent.children[:len(parent.children)-1]
	}
	t := &block{kind: bTable, line: head.n, header: head, align: align}
	parent.children = append(parent.children, t)
	p.leaf = t
	return true
}

// delimCell matches :?-+:? and returns the alignment class.
func (p *parser) delimCell(s string) (string, bool) {
	left := strings.HasPrefix(s, ":")
	right := strings.HasSuffix(s, ":")
	core := strings.TrimSuffix(strings.TrimPrefix(s, ":"), ":")
	if core == "" || p.count(core, '-') != len(core) {
		return "", false
	}
	switch {
	case left && right:
		return "center", true
	case left:
		return "left", true
	case right:
		return "right", true
	}
	return "", true
}

// splitCells splits a table row on unescaped pipes, drops one leading and
// one trailing pipe, turns \| into | and trims each cell.
func (p *parser) splitCells(s string) []string {
	s = strings.TrimPrefix(s, "|")
	if strings.HasSuffix(s, "|") && !strings.HasSuffix(s, `\|`) {
		s = s[:len(s)-1]
	}
	var cells []string
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		p.steps++
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == '|':
			b.WriteByte('|')
			i++
		case s[i] == '|':
			cells = append(cells, p.trim(b.String()))
			b.Reset()
		default:
			b.WriteByte(s[i])
		}
	}
	return append(cells, p.trim(b.String()))
}

// startsBlock reports whether c opens a block other than a paragraph.
func (p *parser) startsBlock(c cursor) bool {
	if p.indent(c) >= 4 {
		return false
	}
	if _, ok := p.quoteMarker(c); ok {
		return true
	}
	if _, ok := p.itemMarker(c, false); ok {
		return true
	}
	if _, _, ok := p.heading(c); ok {
		return true
	}
	if _, _, _, ok := p.fenceOpen(c); ok {
		return true
	}
	return p.isRule(c)
}

// indent returns the columns of leading spaces and tabs in c.
func (p *parser) indent(c cursor) int {
	col := c.col
	for i := 0; i < len(c.s); i++ {
		p.steps++
		switch c.s[i] {
		case ' ':
			col++
		case '\t':
			col += 4 - col%4
		default:
			return col - c.col
		}
	}
	return col - c.col
}

// strip removes up to n columns of indentation from c. A tab that crosses
// the boundary leaves its remaining columns as spaces.
func (p *parser) strip(c cursor, n int) cursor {
	col, target := c.col, c.col+n
	i := 0
	for i < len(c.s) && col < target {
		p.steps++
		switch c.s[i] {
		case ' ':
			col++
		case '\t':
			col += 4 - col%4
		default:
			return cursor{s: c.s[i:], col: col}
		}
		i++
	}
	if col > target {
		p.steps += len(c.s) - i
		return cursor{s: strings.Repeat(" ", col-target) + c.s[i:], col: target}
	}
	return cursor{s: c.s[i:], col: col}
}

func (p *parser) blank(c cursor) bool {
	for i := 0; i < len(c.s); i++ {
		p.steps++
		if c.s[i] != ' ' && c.s[i] != '\t' {
			return false
		}
	}
	return true
}

// count returns the length of the run of ch at the start of s.
func (p *parser) count(s string, ch byte) int {
	k := 0
	for k < len(s) && s[k] == ch {
		p.steps++
		k++
	}
	return k
}

func (p *parser) trimLeft(s string) string {
	i := 0
	for i < len(s) && (s[i] == ' ' || s[i] == '\t') {
		p.steps++
		i++
	}
	return s[i:]
}

func (p *parser) trimRight(s string) string {
	i := len(s)
	for i > 0 && (s[i-1] == ' ' || s[i-1] == '\t') {
		p.steps++
		i--
	}
	return s[:i]
}

func (p *parser) trim(s string) string { return p.trimRight(p.trimLeft(s)) }

// quoteMarker matches up to three spaces, '>' and one optional space.
func (p *parser) quoteMarker(c cursor) (cursor, bool) {
	ind := p.indent(c)
	if ind >= 4 {
		return c, false
	}
	c = p.strip(c, ind)
	if c.s == "" || c.s[0] != '>' {
		return c, false
	}
	c = cursor{s: c.s[1:], col: c.col + 1}
	if c.s != "" && (c.s[0] == ' ' || c.s[0] == '\t') {
		c = p.strip(c, 1)
	}
	return c, true
}

type marker struct {
	ordered bool
	delim   byte
	start   int
	width   int
	content cursor
}

// itemMarker matches a list item's marker. When it would interrupt a
// paragraph, an empty item or an ordered one not starting at 1 is text.
func (p *parser) itemMarker(c cursor, interrupt bool) (marker, bool) {
	var m marker
	ind := p.indent(c)
	if ind >= 4 {
		return m, false
	}
	c = p.strip(c, ind)
	s := c.s
	if s == "" {
		return m, false
	}
	mlen := 0
	switch s[0] {
	case '-', '+', '*':
		m.delim, mlen = s[0], 1
	default:
		k := 0
		for k < len(s) && k < 10 && s[k] >= '0' && s[k] <= '9' {
			p.steps++
			m.start = m.start*10 + int(s[k]-'0')
			k++
		}
		if k == 0 || k > 9 || k >= len(s) || (s[k] != '.' && s[k] != ')') {
			return m, false
		}
		m.ordered, m.delim, mlen = true, s[k], k+1
	}
	after := cursor{s: s[mlen:], col: c.col + mlen}
	if after.s != "" && after.s[0] != ' ' && after.s[0] != '\t' {
		return m, false
	}
	empty := p.blank(after)
	if interrupt && (empty || (m.ordered && m.start != 1)) {
		return m, false
	}
	if empty {
		m.width = ind + mlen + 1
		m.content = cursor{col: after.col}
		return m, true
	}
	sp := p.indent(after)
	if sp >= 5 {
		sp = 1
	}
	m.width = ind + mlen + sp
	m.content = p.strip(after, sp)
	return m, true
}

// heading matches an ATX heading of level 1 to 4; levels 5 and 6 are text.
func (p *parser) heading(c cursor) (int, string, bool) {
	ind := p.indent(c)
	if ind >= 4 {
		return 0, "", false
	}
	s := p.strip(c, ind).s
	k := p.count(s, '#')
	if k == 0 || k > 4 || (k < len(s) && s[k] != ' ' && s[k] != '\t') {
		return 0, "", false
	}
	text := p.trim(s[k:])
	// An optional closing sequence of '#'.
	j := len(text)
	for j > 0 && text[j-1] == '#' {
		p.steps++
		j--
	}
	if j == 0 {
		text = ""
	} else if j < len(text) && (text[j-1] == ' ' || text[j-1] == '\t') {
		text = p.trimRight(text[:j])
	}
	return k, text, true
}

// fenceOpen matches an opening ``` fence.
func (p *parser) fenceOpen(c cursor) (int, int, string, bool) {
	ind := p.indent(c)
	if ind >= 4 {
		return 0, 0, "", false
	}
	s := p.strip(c, ind).s
	k := p.count(s, '`')
	if k < 3 {
		return 0, 0, "", false
	}
	p.steps += len(s) - k
	if strings.IndexByte(s[k:], '`') >= 0 {
		return 0, 0, "", false
	}
	return ind, k, p.trim(s[k:]), true
}

// isRule matches a thematic break: three or more of one of -*_ with spaces.
func (p *parser) isRule(c cursor) bool {
	if p.indent(c) >= 4 {
		return false
	}
	s := p.trimLeft(c.s)
	if s == "" || (s[0] != '-' && s[0] != '*' && s[0] != '_') {
		return false
	}
	n := 0
	for i := 0; i < len(s); i++ {
		p.steps++
		switch s[i] {
		case s[0]:
			n++
		case ' ', '\t':
		default:
			return false
		}
	}
	return n >= 3
}
