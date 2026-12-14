package markdown

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

type nodeKind uint8

const (
	nText nodeKind = iota
	nCode
	nEmOpen
	nEmClose
	nStrongOpen
	nStrongClose
	nLinkOpen
	nLinkClose
	nImgOpen
	nImgClose
)

// node is one inline item. Nodes form a doubly linked list, so emphasis
// markers are inserted without moving anything, and rendering is a loop.
type node struct {
	kind       nodeKind
	s          string // text, code, or the destination of an opening link or image
	safe       bool   // a link or image whose destination passed the checks
	prev, next int
}

// delim is a run of '*' or '_' on the delimiter stack, itself a linked list
// ordered by index.
type delim struct {
	node            int
	ch              byte
	count, orig     int
	canOpen, canClo bool
	prev, next      int
}

// bracket is an open '[' or '![' on the bracket stack.
type bracket struct {
	node   int
	image  bool
	seq    int // push order; a link opener older than inline.deact is inactive
	bottom int // the delimiter stack's top when pushed
}

// inline parses one leaf block's text. It keeps one delimiter stack and one
// bracket stack, and moves forward only.
type inline struct {
	p      *parser
	s      string
	starts []int // offset of each line in s
	lineNo []int // its source line

	nodes      []node
	head, tail int

	delims       []delim
	dhead, dtail int

	brackets []bracket
	images   int // image openers on the bracket stack
	seq      int
	deact    int

	ticks   map[int][]int // backtick runs by length, in order
	tickPos map[int]int   // the next unread run of each length

	textStart int
	lineIdx   int // the line lineAt last returned; offsets only grow
}

func (p *parser) newInline(s string, starts, lineNo []int) *inline {
	return &inline{p: p, s: s, starts: starts, lineNo: lineNo, head: -1, tail: -1, dhead: -1, dtail: -1}
}

// lineAt returns the source line of offset i. It is called at growing
// offsets only, so it moves one index forward, one step per line passed.
func (in *inline) lineAt(i int) int {
	for in.lineIdx+1 < len(in.starts) && in.starts[in.lineIdx+1] <= i {
		in.p.steps++
		in.lineIdx++
	}
	return in.lineNo[in.lineIdx]
}

func (in *inline) appendNode(n node) int {
	n.prev, n.next = in.tail, -1
	in.nodes = append(in.nodes, n)
	i := len(in.nodes) - 1
	if in.tail >= 0 {
		in.nodes[in.tail].next = i
	} else {
		in.head = i
	}
	in.tail = i
	return i
}

func (in *inline) insertAfter(at int, k nodeKind) {
	in.p.steps++
	next := in.nodes[at].next
	in.nodes = append(in.nodes, node{kind: k, prev: at, next: next})
	i := len(in.nodes) - 1
	in.nodes[at].next = i
	if next >= 0 {
		in.nodes[next].prev = i
	} else {
		in.tail = i
	}
}

func (in *inline) insertBefore(at int, k nodeKind) {
	in.p.steps++
	prev := in.nodes[at].prev
	in.nodes = append(in.nodes, node{kind: k, prev: prev, next: at})
	i := len(in.nodes) - 1
	in.nodes[at].prev = i
	if prev >= 0 {
		in.nodes[prev].next = i
	} else {
		in.head = i
	}
}

func (in *inline) text(s string) int { return in.appendNode(node{kind: nText, s: s}) }

// flush appends the pending text up to end.
func (in *inline) flush(end int) {
	if end > in.textStart {
		in.text(in.s[in.textStart:end])
	}
}

func (in *inline) parse() {
	s := in.s
	i := 0
	for i < len(s) {
		in.p.steps++
		switch s[i] {
		case '\\':
			if i+1 < len(s) && isASCIIPunct(s[i+1]) {
				in.flush(i)
				in.textStart = i + 1
				i += 2
				continue
			}
			i++
		case '`':
			in.flush(i)
			i = in.codeSpan(i)
			in.textStart = i
		case '*', '_':
			in.flush(i)
			i = in.delimRun(i)
			in.textStart = i
		case '[':
			i = in.openBracket(i, false)
		case '!':
			if i+1 < len(s) && s[i+1] == '[' {
				i = in.openBracket(i, true)
			} else {
				i++
			}
		case ']':
			in.flush(i)
			i = in.closeBracket(i)
			in.textStart = i
		case '<':
			i = in.autolink(i)
		default:
			i++
		}
	}
	in.flush(len(s))
	in.emphasis(-1)
}

// codeSpan parses the backtick run at i: a code span when a run of the same
// length follows, else literal backticks.
func (in *inline) codeSpan(i int) int {
	n := in.p.count(in.s[i:], '`')
	end := in.findTicks(n, i+n)
	if end < 0 {
		in.text(in.s[i : i+n])
		return i + n
	}
	code := in.s[i+n : end]
	in.p.steps += len(code)
	code = strings.ReplaceAll(code, "\n", " ")
	if len(code) >= 2 && code[0] == ' ' && code[len(code)-1] == ' ' && strings.Trim(code, " ") != "" {
		code = code[1 : len(code)-1]
	}
	in.appendNode(node{kind: nCode, s: code})
	return end + n
}

// findTicks returns the start of the first run of exactly n backticks at or
// after from, or -1. The runs are indexed once; each length keeps a forward
// position, since from only grows.
func (in *inline) findTicks(n, from int) int {
	if in.ticks == nil {
		in.ticks = map[int][]int{}
		in.tickPos = map[int]int{}
		s := in.s
		for i := 0; i < len(s); {
			in.p.steps++
			if s[i] != '`' {
				i++
				continue
			}
			k := in.p.count(s[i:], '`')
			in.ticks[k] = append(in.ticks[k], i)
			i += k
		}
	}
	runs := in.ticks[n]
	j := in.tickPos[n]
	for j < len(runs) && runs[j] < from {
		in.p.steps++
		j++
	}
	in.tickPos[n] = j
	if j == len(runs) {
		return -1
	}
	return runs[j]
}

// delimRun pushes a run of '*' or '_' that can open or close emphasis.
func (in *inline) delimRun(i int) int {
	s := in.s
	ch := s[i]
	n := in.p.count(s[i:], ch)
	before, after := ' ', ' '
	if i > 0 {
		before, _ = utf8.DecodeLastRuneInString(s[:i])
	}
	if i+n < len(s) {
		after, _ = utf8.DecodeRuneInString(s[i+n:])
	}
	left := !isSpace(after) && (!isPunct(after) || isSpace(before) || isPunct(before))
	right := !isSpace(before) && (!isPunct(before) || isSpace(after) || isPunct(after))
	canOpen, canClose := left, right
	if ch == '_' {
		canOpen = left && (!right || isPunct(before))
		canClose = right && (!left || isPunct(after))
	}
	k := in.text(s[i : i+n])
	if canOpen || canClose {
		in.p.steps++
		in.delims = append(in.delims, delim{
			node: k, ch: ch, count: n, orig: n, canOpen: canOpen, canClo: canClose,
			prev: in.dtail, next: -1,
		})
		d := len(in.delims) - 1
		if in.dtail >= 0 {
			in.delims[in.dtail].next = d
		} else {
			in.dhead = d
		}
		in.dtail = d
	}
	return i + n
}

func (in *inline) unlinkDelim(d int) {
	in.p.steps++
	x := in.delims[d]
	if x.prev >= 0 {
		in.delims[x.prev].next = x.next
	} else {
		in.dhead = x.next
	}
	if x.next >= 0 {
		in.delims[x.next].prev = x.prev
	} else {
		in.dtail = x.prev
	}
}

// emphasis pairs the delimiters above bottom (an index, -1 for all), as
// CommonMark's "process emphasis" does, then removes them.
func (in *inline) emphasis(bottom int) {
	first := -1
	for d := in.dtail; d > bottom; d = in.delims[d].prev {
		in.p.steps++
		first = d
	}
	var openersBottom [2][3][2]int
	for a := range openersBottom {
		for b := range openersBottom[a] {
			openersBottom[a][b] = [2]int{bottom, bottom}
		}
	}
	closer := first
	for closer >= 0 {
		in.p.steps++
		cl := &in.delims[closer]
		if !cl.canClo {
			closer = cl.next
			continue
		}
		ci, oi, co := 0, cl.orig%3, 0
		if cl.ch == '_' {
			ci = 1
		}
		if cl.canOpen {
			co = 1
		}
		lim := openersBottom[ci][oi][co]
		found := -1
		for o := cl.prev; o > lim; o = in.delims[o].prev {
			in.p.steps++
			op := &in.delims[o]
			if op.ch != cl.ch || !op.canOpen {
				continue
			}
			if (cl.canOpen || op.canClo) && (op.orig+cl.orig)%3 == 0 && (op.orig%3 != 0 || cl.orig%3 != 0) {
				continue
			}
			found = o
			break
		}
		if found < 0 {
			openersBottom[ci][oi][co] = max(lim, cl.prev)
			next := cl.next
			if !cl.canOpen {
				in.unlinkDelim(closer)
			}
			closer = next
			continue
		}
		op := &in.delims[found]
		use := 1
		if cl.count >= 2 && op.count >= 2 {
			use = 2
		}
		op.count -= use
		cl.count -= use
		in.nodes[op.node].s = in.nodes[op.node].s[:op.count]
		in.nodes[cl.node].s = in.nodes[cl.node].s[use:]
		if use == 2 {
			in.insertAfter(op.node, nStrongOpen)
			in.insertBefore(cl.node, nStrongClose)
		} else {
			in.insertAfter(op.node, nEmOpen)
			in.insertBefore(cl.node, nEmClose)
		}
		for d := op.next; d != closer; {
			next := in.delims[d].next
			in.unlinkDelim(d)
			d = next
		}
		if op.count == 0 {
			in.unlinkDelim(found)
		}
		if cl.count == 0 {
			next := cl.next
			in.unlinkDelim(closer)
			closer = next
		}
	}
	for in.dtail > bottom {
		in.unlinkDelim(in.dtail)
	}
}

// openBracket pushes '[' or '![' at i; past maxNesting open brackets it is
// text.
func (in *inline) openBracket(i int, image bool) int {
	w := 1
	if image {
		w = 2
	}
	if len(in.brackets) >= maxNesting {
		return i + w
	}
	in.flush(i)
	in.p.steps++
	k := in.text(in.s[i : i+w])
	in.brackets = append(in.brackets, bracket{node: k, image: image, seq: in.seq, bottom: in.dtail})
	if image {
		in.images++
	}
	in.seq++
	in.textStart = i + w
	return i + w
}

// closeBracket handles ']' at i: a link or image when the top opener is
// active and an inline destination follows, else text.
func (in *inline) closeBracket(i int) int {
	if len(in.brackets) == 0 {
		in.text("]")
		return i + 1
	}
	in.p.steps++
	b := in.brackets[len(in.brackets)-1]
	in.brackets = in.brackets[:len(in.brackets)-1]
	if b.image {
		in.images--
	}
	if !b.image && b.seq < in.deact {
		in.text("]")
		return i + 1
	}
	dest, end, ok := in.linkTail(i + 1)
	if !ok {
		in.text("]")
		return i + 1
	}
	href, safe := in.link(dest, i+1, !b.image)
	open, closing := nLinkOpen, nLinkClose
	if b.image {
		open, closing = nImgOpen, nImgClose
	}
	in.nodes[b.node] = node{kind: open, s: href, safe: safe, prev: in.nodes[b.node].prev, next: in.nodes[b.node].next}
	in.appendNode(node{kind: closing, safe: safe})
	in.emphasis(b.bottom)
	if !b.image {
		in.deact = in.seq
	}
	return end
}

// link resolves a destination at offset i. A link inside an image's
// description becomes alt text, so it is neither resolved nor recorded.
func (in *inline) link(dest string, i int, isLink bool) (string, bool) {
	line := in.lineAt(i)
	if isLink && in.images > 0 {
		return "", false
	}
	return in.p.resolve(dest, line)
}

// skipSpace skips spaces, tabs and line endings.
func (in *inline) skipSpace(i int) int {
	for i < len(in.s) && (in.s[i] == ' ' || in.s[i] == '\t' || in.s[i] == '\n') {
		in.p.steps++
		i++
	}
	return i
}

// linkTail parses "(dest)" or "(dest title)" at i. The title is dropped.
func (in *inline) linkTail(i int) (string, int, bool) {
	s := in.s
	if i >= len(s) || s[i] != '(' {
		return "", 0, false
	}
	j := in.skipSpace(i + 1)
	var dest string
	if j < len(s) && s[j] == '<' {
		k := j + 1
		for ; k < len(s); k++ {
			in.p.steps++
			c := s[k]
			if c == '\\' && k+1 < len(s) && isASCIIPunct(s[k+1]) {
				k++
				continue
			}
			if c == '\n' || c == '<' {
				return "", 0, false
			}
			if c == '>' {
				break
			}
		}
		if k >= len(s) {
			return "", 0, false
		}
		dest, j = in.unescape(s[j+1:k]), k+1
	} else {
		depth, k := 0, j
	scan:
		for ; k < len(s); k++ {
			in.p.steps++
			c := s[k]
			switch {
			case c == '\\' && k+1 < len(s) && isASCIIPunct(s[k+1]):
				k++
			case c <= ' ' || c == 0x7f:
				break scan
			case c == '(':
				depth++
				if depth > maxNesting {
					return "", 0, false
				}
			case c == ')':
				if depth == 0 {
					break scan
				}
				depth--
			}
		}
		if depth != 0 {
			return "", 0, false
		}
		dest, j = in.unescape(s[j:k]), k
	}
	k := in.skipSpace(j)
	if k > j && k < len(s) && (s[k] == '"' || s[k] == '\'' || s[k] == '(') {
		end, ok := in.title(k)
		if !ok {
			return "", 0, false
		}
		k = in.skipSpace(end)
	}
	if k < len(s) && s[k] == ')' {
		return dest, k + 1, true
	}
	return "", 0, false
}

// title scans a link title opening at i and returns the offset after it.
func (in *inline) title(i int) (int, bool) {
	s := in.s
	closer := s[i]
	if closer == '(' {
		closer = ')'
	}
	for k := i + 1; k < len(s); k++ {
		in.p.steps++
		c := s[k]
		switch {
		case c == '\\' && k+1 < len(s) && isASCIIPunct(s[k+1]):
			k++
		case c == closer:
			return k + 1, true
		case s[i] == '(' && c == '(':
			return 0, false
		}
	}
	return 0, false
}

// unescape resolves backslash escapes of ASCII punctuation.
func (in *inline) unescape(s string) string {
	in.p.steps += len(s)
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) && isASCIIPunct(s[i+1]) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// autolink parses <scheme:...> at i; anything else, or an unsafe scheme,
// leaves the '<' as text.
func (in *inline) autolink(i int) int {
	s := in.s
	j := i + 1
	for j < len(s) && j-i-1 < 32 && (isAlpha(s[j]) || (j > i+1 && (isDigit(s[j]) || s[j] == '+' || s[j] == '.' || s[j] == '-'))) {
		in.p.steps++
		j++
	}
	if j-i-1 < 2 || j >= len(s) || s[j] != ':' {
		return i + 1
	}
	k := j + 1
	for ; k < len(s); k++ {
		in.p.steps++
		c := s[k]
		if c == '>' {
			break
		}
		if c <= ' ' || c == '<' || c == 0x7f {
			return i + 1
		}
	}
	if k >= len(s) {
		return i + 1
	}
	dest := s[i+1 : k]
	if !in.p.safeDest(in.p.cleanDest(dest)) {
		return i + 1
	}
	in.flush(i)
	href, safe := in.link(dest, i, true)
	in.appendNode(node{kind: nLinkOpen, s: href, safe: safe})
	in.text(dest)
	in.appendNode(node{kind: nLinkClose, safe: safe})
	in.textStart = k + 1
	return k + 1
}

// plain returns the text of the nodes, with line endings as spaces.
func (in *inline) plain() string {
	var b strings.Builder
	for i := in.head; i >= 0; i = in.nodes[i].next {
		in.p.steps++
		n := in.nodes[i]
		if n.kind == nText || n.kind == nCode {
			b.WriteString(n.s)
		}
	}
	in.p.steps += b.Len()
	return strings.ReplaceAll(b.String(), "\n", " ")
}

// onlyCode returns the content of the one code span that makes up the
// whole text, if it does.
func (in *inline) onlyCode() (string, bool) {
	code, found := "", false
	for i := in.head; i >= 0; i = in.nodes[i].next {
		in.p.steps++
		n := in.nodes[i]
		switch {
		case n.kind == nText && n.s == "":
		case n.kind == nCode && !found:
			code, found = n.s, true
		default:
			return "", false
		}
	}
	return code, found
}

// html writes the nodes. An image's content becomes its alt text; an unsafe
// link or image keeps only its text.
func (in *inline) html() {
	p := in.p
	alt, bare := 0, false
	for i := in.head; i >= 0; i = in.nodes[i].next {
		p.steps++
		n := in.nodes[i]
		if alt > 0 {
			switch n.kind {
			case nImgOpen:
				alt++
			case nImgClose:
				alt--
				if alt == 0 && !bare {
					p.out.WriteString(`">`)
				}
			case nText, nCode:
				p.esc(n.s)
			case nEmOpen, nEmClose, nStrongOpen, nStrongClose, nLinkOpen, nLinkClose:
			}
			continue
		}
		switch n.kind {
		case nText:
			p.esc(n.s)
		case nCode:
			p.out.WriteString("<code>")
			p.esc(n.s)
			p.out.WriteString("</code>")
		case nEmOpen:
			p.out.WriteString("<em>")
		case nEmClose:
			p.out.WriteString("</em>")
		case nStrongOpen:
			p.out.WriteString("<strong>")
		case nStrongClose:
			p.out.WriteString("</strong>")
		case nLinkOpen:
			if n.safe {
				p.out.WriteString("<a")
				p.attr("href", n.s)
				p.out.WriteByte('>')
			}
		case nLinkClose:
			if n.safe {
				p.out.WriteString("</a>")
			}
		case nImgOpen:
			alt, bare = 1, !n.safe
			if n.safe {
				p.out.WriteString("<img")
				p.attr("src", n.s)
				p.out.WriteString(` alt="`)
			}
		case nImgClose:
			// Consumed by the alt text above.
		}
	}
}

func isASCIIPunct(c byte) bool {
	return (c >= '!' && c <= '/') || (c >= ':' && c <= '@') || (c >= '[' && c <= '`') || (c >= '{' && c <= '~')
}

func isAlpha(c byte) bool { return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isSpace(r rune) bool { return unicode.IsSpace(r) }

func isPunct(r rune) bool {
	if r < utf8.RuneSelf {
		return isASCIIPunct(byte(r))
	}
	return unicode.IsPunct(r) || unicode.IsSymbol(r)
}
