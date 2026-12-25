package docsite

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/markdown"
)

// buildError is a refusal of Build: the page (or other file) relative to the sources, the line and
// the broken rule. cause is what failed underneath, when something did. It is kept for errors.Is
// and never printed, because a file system's error can hold a host path.
type buildError struct {
	page  string
	line  int
	rule  string
	cause error
}

// Error is "docsite: <page>:<line>: <rule>".
func (e *buildError) Error() string {
	return "docsite: " + e.page + ":" + strconv.Itoa(e.line) + ": " + e.rule
}

// Unwrap is the error underneath, or nil.
func (e *buildError) Unwrap() error { return e.cause }

// refuse is a buildError with a formatted rule.
func refuse(page string, line int, format string, a ...any) error {
	return &buildError{page: page, line: line, rule: fmt.Sprintf(format, a...)}
}

// The rules of the tree (R-DC2, R-DC4). The docs lint holds the same tables (docs/lint_test.go): the
// lint runs without the builder, and the builder on sources the lint has not seen (preflight C15).
var (
	slugRE    = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	releaseRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.]+)?$`)
	dateRE    = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)

	// sectionTypes are the sections of the site and the page types each allows.
	sectionTypes = map[string][]string{
		"getting-started": {"tutorial"},
		"tutorials":       {"tutorial"},
		"how-to":          {"how-to"},
		"concepts":        {"concept"},
		"reference":       {"reference"},
		"contribute":      {"how-to", "concept", "reference"},
		"releases":        {"release"},
	}

	frontKeys = []string{"title", "description", "type", "weight", "audience", "stub", "edit", "version", "date"}
	audiences = []string{"users", "operators", "developers"}
)

const (
	typeLanding = "landing"
	typeRelease = "release"
	unreleased  = "unreleased"
	homeSource  = "index.md"
	indexSource = "_index.md"
)

// frontMatter is a page's front matter.
type frontMatter struct {
	title, description, kind string
	weight                   int
	stub                     bool
	edit, version, date      string
}

// page is one Markdown page of the sources.
type page struct {
	src     string // relative to the sources: "how-to/x.md"
	section string // "how-to"; "" for the home page
	index   bool   // the home page or a section's _index.md
	url     string // relative to the site's root: "how-to/x/", "how-to/" or "" for the home page
	front   frontMatter
	body    []byte // the Markdown after the front matter
	first   int    // the file's line number of the body's first line

	// Pass 1.
	headings []markdown.Heading
	ids      map[string]bool
	text     string
	images   map[int]bool // the n-th destination of the page is an image's

	// Pass 2.
	html []byte
}

// line is the file's line number of the body's line n, as the renderer counts.
func (p *page) line(n int) int { return p.first + n - 1 }

// out is the page's file in the site.
func (p *page) out() string { return p.url + "index.html" }

// source is the sources as read: the pages, sorted by path, and the image files.
type source struct {
	pages  []*page
	byPath map[string]*page
	images map[string][]byte
}

// slugProblem names the element of rel that is not a slug, or returns "". Every directory and the
// file's name without its extension is a slug, except index.md at the top, a section's _index.md and
// a release page, which is named after its tag.
func slugProblem(rel string) string {
	segs := strings.Split(rel, "/")
	for i, s := range segs {
		last := i == len(segs)-1
		name := s
		if last {
			name = strings.TrimSuffix(s, path.Ext(s))
		}
		switch {
		case last && rel == homeSource, last && s == indexSource && i > 0:
		case last && i == 1 && segs[0] == "releases" && path.Ext(s) == ".md" && releaseRE.MatchString(name):
		case !slugRE.MatchString(name):
			return fmt.Sprintf("%q is not a slug (lower-case words joined by single hyphens)", s)
		}
	}
	return ""
}

// readSource reads every file of src. It refuses a file that is not a page or an image, a name
// that is not a slug, a page outside the tree, and a front matter that breaks the rules.
func readSource(src fs.FS) (*source, error) {
	s := &source{byPath: map[string]*page{}, images: map[string][]byte{}}
	err := fs.WalkDir(src, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return &buildError{page: name, line: 1, rule: "the directory cannot be read", cause: err}
		}
		if name == "." {
			return nil
		}
		base := path.Base(name)
		ext := path.Ext(base)
		switch {
		case strings.HasPrefix(base, ".") && d.IsDir():
			return refuse(name, 1, "a dot directory has no place in the site")
		case strings.HasPrefix(base, "."):
			return refuse(name, 1, "a dot file has no place in the site")
		case d.IsDir():
			return nil
		case ext != ".md" && ext != ".svg" && ext != ".png":
			return refuse(name, 1, "only .md, .svg and .png files belong to the site")
		case !d.Type().IsRegular():
			return refuse(name, 1, "only regular files belong to the site")
		}
		if msg := slugProblem(name); msg != "" {
			return refuse(name, 1, "%s", msg)
		}
		data, err := fs.ReadFile(src, name)
		if err != nil {
			return &buildError{page: name, line: 1, rule: "the file cannot be read", cause: err}
		}
		switch ext {
		case ".svg":
			if err := checkSVG(name, data); err != nil {
				return err
			}
			s.images[name] = data
		case ".png":
			if !bytes.HasPrefix(data, []byte("\x89PNG\r\n\x1a\n")) {
				return refuse(name, 1, "the file is not a PNG image")
			}
			s.images[name] = data
		default:
			p, err := readPage(name, data)
			if err != nil {
				return err
			}
			s.pages = append(s.pages, p)
			s.byPath[name] = p
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if s.byPath[homeSource] == nil {
		return nil, refuse(homeSource, 1, "the site has no home page")
	}
	for _, p := range s.pages {
		if index := p.section + "/" + indexSource; p.section != "" && s.byPath[index] == nil {
			return nil, refuse(index, 1, "the section has no _index.md page")
		}
	}
	return s, nil
}

// readPage places the page at name in the tree and reads its front matter.
func readPage(name string, data []byte) (*page, error) {
	p := &page{src: name}
	segs := strings.Split(name, "/")
	switch {
	case name == homeSource:
		p.index = true
	case len(segs) != 2:
		return nil, refuse(name, 1, "a page is index.md, <section>/_index.md or <section>/<page>.md")
	case sectionTypes[segs[0]] == nil:
		return nil, refuse(name, 1, "%q is not a section of the site", segs[0])
	case segs[1] == indexSource:
		p.section, p.index, p.url = segs[0], true, segs[0]+"/"
	default:
		p.section, p.url = segs[0], strings.TrimSuffix(name, ".md")+"/"
	}
	// Line endings are read as the docs lint reads them.
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if lines[0] != "---" {
		return nil, refuse(name, 1, "the page must open with a --- front matter block")
	}
	end := slices.Index(lines[1:], "---")
	if end < 0 {
		return nil, refuse(name, 1, "the front matter is not closed by a --- line")
	}
	end++ // lines[end] is the closing line
	if err := p.readFront(strings.Join(lines[1:end], "\n")); err != nil {
		return nil, err
	}
	p.body = []byte(strings.Join(lines[end+1:], "\n"))
	p.first = end + 2
	return p, nil
}

var yamlLineRE = regexp.MustCompile(`^yaml: line ([0-9]+): (.*)$`)

// frontError is a failure of the YAML decoder as Build's error. The message is yaml's, about the
// page's own text; its line is the block's, one less than the file's.
func (p *page) frontError(err error) error {
	if m := yamlLineRE.FindStringSubmatch(err.Error()); m != nil {
		n, _ := strconv.Atoi(m[1])
		return refuse(p.src, n+1, "the front matter is not YAML: %s", m[2])
	}
	return refuse(p.src, 1, "the front matter is not YAML")
}

// readFront decodes the front matter block strictly: one YAML document, a mapping of the known
// keys, each once, each of its own kind. A node's line in the block is one less than its line in
// the file.
func (p *page) readFront(block string) error {
	// A block may hold more than one document (after a "..." line, or a "--- " line that is not the
	// closing one). Only the first would be checked, so a second one is refused.
	dec := yaml.NewDecoder(strings.NewReader(block))
	var doc, more yaml.Node
	if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
		return p.frontError(err)
	}
	switch err := dec.Decode(&more); {
	case err == nil:
		return refuse(p.src, more.Line+1, "the front matter must be one YAML document")
	case !errors.Is(err, io.EOF):
		return p.frontError(err)
	}
	var pairs []*yaml.Node
	if len(doc.Content) > 0 {
		root := doc.Content[0]
		if root.Kind != yaml.MappingNode {
			return refuse(p.src, root.Line+1, "the front matter is not a YAML mapping")
		}
		pairs = root.Content
	}
	f := &p.front
	texts := map[string]*string{"title": &f.title, "description": &f.description, "type": &f.kind, "edit": &f.edit, "version": &f.version}
	lines := map[string]int{}
	for i := 0; i+1 < len(pairs); i += 2 {
		key, value := pairs[i], pairs[i+1]
		line := key.Line + 1
		switch {
		case !slices.Contains(frontKeys, key.Value):
			return refuse(p.src, line, "front matter key %q is not one of %v", key.Value, frontKeys)
		case lines[key.Value] != 0:
			return refuse(p.src, line, "front matter key %q is set twice", key.Value)
		}
		lines[key.Value] = line
		scalar := value.Kind == yaml.ScalarNode
		switch key.Value {
		case "date":
			// An unquoted date is a YAML timestamp and a quoted one is text: both are the date as written.
			if scalar {
				f.date = value.Value
			}
		case "weight":
			n, err := strconv.Atoi(value.Value)
			if !scalar || value.ShortTag() != "!!int" || err != nil {
				return refuse(p.src, line, "weight must be an integer")
			}
			f.weight = n
		case "stub":
			if !scalar || value.ShortTag() != "!!bool" || value.Decode(&f.stub) != nil {
				return refuse(p.src, line, "stub must be true or false")
			}
		case "audience":
			// The audience is checked and not shown: the home page's paths are written by hand.
			if value.Kind != yaml.SequenceNode || len(value.Content) == 0 {
				return refuse(p.src, line, "audience must be a non-empty list of %v", audiences)
			}
			for _, a := range value.Content {
				if a.Kind != yaml.ScalarNode || !slices.Contains(audiences, a.Value) {
					return refuse(p.src, a.Line+1, "audience %q is not one of %v", a.Value, audiences)
				}
			}
		default: // a text key; an empty value is no text, and checkFront says which key needs one
			switch {
			case scalar && value.ShortTag() == "!!null":
			case scalar && value.ShortTag() == "!!str":
				*texts[key.Value] = value.Value
			default:
				return refuse(p.src, line, "front matter %s must be text", key.Value)
			}
		}
	}
	return p.checkFront(lines)
}

// checkFront holds the front matter to R-DC4. lines has the file's line of each key that is set; a
// rule about a missing key is reported at line 1.
func (p *page) checkFront(lines map[string]int) error {
	at := func(key string) int { return max(lines[key], 1) }
	f := p.front
	if strings.TrimSpace(f.title) == "" {
		return refuse(p.src, at("title"), "front matter title is missing or empty")
	}
	if strings.TrimSpace(f.description) == "" {
		return refuse(p.src, at("description"), "front matter description is missing or empty")
	}
	allowed := sectionTypes[p.section]
	if p.index {
		allowed = []string{typeLanding}
	}
	if !slices.Contains(allowed, f.kind) {
		return refuse(p.src, at("type"), "type %q is not allowed here: want one of %v", f.kind, allowed)
	}
	if lines["edit"] != 0 && !httpsAddress(f.edit) {
		return refuse(p.src, at("edit"), "edit must be an https address")
	}
	if f.kind != typeRelease {
		if lines["version"] != 0 || lines["date"] != 0 {
			return refuse(p.src, max(lines["version"], lines["date"]), "only a release page has a version or a date")
		}
		return nil
	}
	name := strings.TrimSuffix(path.Base(p.src), ".md")
	switch {
	case f.version == "":
		return refuse(p.src, at("version"), "a release page needs a version")
	case f.version != unreleased && !releaseRE.MatchString(f.version):
		return refuse(p.src, at("version"), "version %q is not a release tag, vMAJOR.MINOR.PATCH, or %s", f.version, unreleased)
	case f.version != name:
		return refuse(p.src, at("version"), "version %q is not the file's name, %s", f.version, name)
	case f.version == unreleased && lines["date"] != 0:
		return refuse(p.src, at("date"), "the unreleased page has no date")
	case f.version == unreleased:
		return nil
	}
	if _, err := time.Parse(time.DateOnly, f.date); err != nil || !dateRE.MatchString(f.date) {
		return refuse(p.src, at("date"), "a release page needs a date as YYYY-MM-DD")
	}
	return nil
}

// The rules an SVG file is held to. An SVG file is served from the site's origin and a reader can
// open it on its own, where a published page's policy does not apply, so it must run nothing and
// load nothing. checkSVG holds it to that twice: the file's bytes may not hold what svgRules and
// svgRefRE find, and the document they parse to holds only the elements and attributes of svgElements
// and svgAttrs.
const (
	svgInside   = "an SVG file may only link inside itself, with #id: it loads nothing"
	svgEncoding = "an SVG file must be UTF-8 text with no byte-order mark"
	svgNS       = "http://www.w3.org/2000/svg"
	xlinkNS     = "http://www.w3.org/1999/xlink"
	xmlNS       = "http://www.w3.org/XML/1998/namespace"
)

// svgDeclRE is the one XML declaration an SVG file may open with. A browser decodes the file by the
// encoding its declaration names, and under another encoding the same bytes are other markup (in
// ISO-2022-JP an escape sequence inside a name vanishes), so only UTF-8 may be declared. The form is
// fixed, because a declaration written loosely is not read the same way by every parser.
var svgDeclRE = regexp.MustCompile(`^<\?xml version=(?:"1\.0"|'1\.0')(?: encoding=(?:"(?i:utf-8)"|'(?i:utf-8)'))?(?: standalone=(?:"(?:yes|no)"|'(?:yes|no)'))?\s*\?>`)

// svgRules is the text an SVG file may not hold, anywhere. An element may carry a namespace prefix.
// A character reference or an entity could spell any of these another way, and so could a CSS
// escape, so there is none of them and no backslash.
var svgRules = []struct {
	re   *regexp.Regexp
	rule string
}{
	{regexp.MustCompile(`(?i)<(?:[\w.-]+:)?script`), "an SVG file must not hold a script element"},
	{regexp.MustCompile(`(?i)(?:^|[\s"'/])on[a-z]+\s*=`), "an SVG file must not hold an on… attribute"},
	{regexp.MustCompile(`(?i)javascript:`), "an SVG file must not hold javascript:"},
	{regexp.MustCompile(`(?i)<(?:[\w.-]+:)?foreignObject`), "an SVG file must not hold a foreignObject element"},
	{regexp.MustCompile(`(?i)&#|<!ENTITY`), "an SVG file must not hold a character reference or an entity declaration"},
	{regexp.MustCompile(`\\`), "an SVG file must not hold a backslash"},
	{regexp.MustCompile(`<\?`), "an SVG file must not hold a processing instruction"},
	{regexp.MustCompile(`(?i)@import|image-set\(`), svgInside},
}

// svgRefRE finds what an SVG file refers to: an href (xlink:href too) and a CSS url(), src() or
// image(), the three functions that take an address.
var svgRefRE = regexp.MustCompile(`(?i)(?:href\s*=\s*["']?|(?:url|src|image)\(\s*["']?)([^"')\s>]*)`)

// svgElements are the elements an SVG file may hold: shapes, text, groups and what paints them.
// None of them runs, animates or loads anything.
var svgElements = nameSet(`svg g defs symbol use title desc style
	path rect circle ellipse line polyline polygon text tspan
	marker linearGradient radialGradient stop clipPath mask pattern`)

// svgAttrs are the attributes those elements may carry. An href is held to "#id" by svgRefRE, and so
// is a url(), a src() and an image(). An xmlns that names another namespace puts its elements there,
// and those are refused; an xmlns:xlink is held to the XLink namespace by svgElementProblem.
var svgAttrs = nameSet(`xmlns xmlns:xlink xml:lang xml:space version id class style lang role type media
	aria-hidden aria-label aria-labelledby aria-describedby href xlink:href
	viewBox preserveAspectRatio x y x1 y1 x2 y2 cx cy r rx ry fx fy fr width height d points dx dy rotate
	textLength lengthAdjust pathLength transform gradientTransform patternTransform
	gradientUnits spreadMethod offset stop-color stop-opacity
	clipPathUnits maskUnits maskContentUnits patternUnits patternContentUnits
	markerWidth markerHeight markerUnits refX refY orient marker-start marker-mid marker-end
	fill fill-opacity fill-rule stroke stroke-width stroke-linecap stroke-linejoin stroke-miterlimit
	stroke-dasharray stroke-dashoffset stroke-opacity opacity color display visibility overflow
	clip-path clip-rule mask paint-order vector-effect shape-rendering text-rendering
	font-family font-size font-weight font-style font-variant font-stretch text-anchor text-decoration
	dominant-baseline alignment-baseline baseline-shift letter-spacing word-spacing writing-mode
	direction unicode-bidi`)

// nameSet is the set of the names in list, which white space separates.
func nameSet(list string) map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Fields(list) {
		set[name] = true
	}
	return set
}

// lineAt is the line of data that the byte at offset i is on.
func lineAt(data []byte, i int) int { return 1 + bytes.Count(data[:i], []byte("\n")) }

// svgFault finds the first text in data that svgRules or svgRefRE refuse. It returns where the text
// starts and the rule, or "" for the rule when there is none.
func svgFault(data []byte) (at int, rule string) {
	at = len(data)
	for _, r := range svgRules {
		if loc := r.re.FindIndex(data); loc != nil && loc[0] < at {
			at, rule = loc[0], r.rule
		}
	}
	for _, m := range svgRefRE.FindAllSubmatchIndex(data, -1) {
		if m[0] < at && !bytes.HasPrefix(data[m[2]:m[3]], []byte("#")) {
			at, rule = m[0], svgInside
		}
	}
	return at, rule
}

// checkSVG refuses an SVG file that could run a script or load anything from outside itself. The
// error names the line of the first fault in the file's text, or else of the first element that
// breaks a rule.
func checkSVG(name string, data []byte) error {
	if !utf8.Valid(data) || bytes.HasPrefix(data, []byte("\xef\xbb\xbf")) {
		return refuse(name, 1, "%s", svgEncoding)
	}
	// XML allows no control character but the tab and the line ends. One could hide markup from
	// this check and show it to a parser that reads the bytes another way.
	if i := bytes.IndexFunc(data, func(r rune) bool { return r < 0x20 && r != '\t' && r != '\n' && r != '\r' || r == 0x7f }); i >= 0 {
		return refuse(name, lineAt(data, i), "an SVG file must not hold a control character")
	}
	// Nor does XML allow these two, and encoding/xml does not look for them inside a comment.
	if i := bytes.IndexFunc(data, func(r rune) bool { return r == 0xfffe || r == 0xffff }); i >= 0 {
		return refuse(name, lineAt(data, i), "an SVG file must not hold U+FFFE or U+FFFF")
	}
	decl := svgDeclRE.Find(data)
	if decl == nil && bytes.HasPrefix(data, []byte("<?xml")) {
		return refuse(name, 1, `an SVG file's XML declaration must be <?xml version="1.0" encoding="UTF-8"?>`)
	}
	body := data[len(decl):]
	if at, rule := svgFault(body); rule != "" {
		// A match may open with the white space before an attribute: the fault is on the line after it.
		rest := bytes.TrimLeft(body[at:], " \t\r\n")
		return refuse(name, lineAt(data, len(data)-len(rest)), "%s", rule)
	}
	return checkSVGTree(name, data)
}

// checkSVGTree parses the SVG file at name and refuses a document that is not one svg element
// holding only the elements of svgElements, in the SVG namespace, with the attributes of svgAttrs.
// The text of a style element is checked again as the parser joins it: a comment or a CDATA section
// can split a word that svgFault would have refused in one piece.
//
// encoding/xml reads a start tag more loosely than XML allows: an attribute may repeat, and two
// attributes may touch. A browser shows a parse error in place of such a picture, so both are
// refused here: the first by svgElementProblem, the second by spacedAttrs on the tag as written.
func checkSVGTree(name string, data []byte) error {
	d := xml.NewDecoder(bytes.NewReader(data))
	var (
		depth, roots int
		style        []byte // the text of the open style element; nil outside one
		styleLine    int
	)
	for {
		line, _ := d.InputPos()
		start := d.InputOffset()
		tok, err := d.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			// The parser's message is left out: the line is enough to find the fault.
			var syntax *xml.SyntaxError
			if errors.As(err, &syntax) {
				line = syntax.Line
			}
			return refuse(name, line, "an SVG file must be well-formed XML")
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if msg := svgElementProblem(t, depth, roots, style != nil); msg != "" {
				return refuse(name, line, "%s", msg)
			}
			if !spacedAttrs(data[start:d.InputOffset()]) {
				return refuse(name, line, "white space must separate the attributes of an SVG element")
			}
			if depth == 0 {
				roots++
			}
			depth++
			if t.Name.Local == "style" {
				style, styleLine = []byte{}, line
			}
		case xml.EndElement:
			depth--
			if style != nil {
				if _, rule := svgFault(style); rule != "" {
					return refuse(name, styleLine, "%s", rule)
				}
				style = nil
			}
		case xml.CharData:
			switch {
			// Outside the root XML allows its own white space only, not every space of Unicode.
			case depth == 0 && len(bytes.Trim(t, " \t\r\n")) > 0:
				return refuse(name, line, "an SVG file is one svg element")
			case style != nil:
				style = append(style, t...)
			}
		case xml.Directive:
			return refuse(name, line, "an SVG file must not hold a DOCTYPE or another declaration")
		case xml.Comment, xml.ProcInst:
			// A comment is no content, and the one instruction is the declaration checkSVG has read.
		}
	}
	if roots == 0 {
		return refuse(name, 1, "an SVG file is one svg element")
	}
	return nil
}

// svgElementProblem says why the element t may not open here, or returns "". depth is the number of
// open elements, roots the number of root elements read so far, and inStyle whether a style element
// is open.
func svgElementProblem(t xml.StartElement, depth, roots int, inStyle bool) string {
	switch {
	case t.Name.Space != svgNS:
		return fmt.Sprintf("the element %q is not in the SVG namespace", t.Name.Local)
	case depth == 0 && (roots > 0 || t.Name.Local != "svg"):
		return "an SVG file is one svg element"
	case inStyle:
		return "a style element of an SVG file holds text only"
	case !svgElements[t.Name.Local]:
		return fmt.Sprintf("an SVG file must not hold the element %q", t.Name.Local)
	}
	seen := make(map[string]bool, len(t.Attr))
	xlink := true // whether every xmlns:xlink of the element names the XLink namespace
	for _, a := range t.Attr {
		key := a.Name.Local
		switch a.Name.Space {
		case "":
		case "xmlns":
			key = "xmlns:" + key
			xlink = xlink && a.Value == xlinkNS
		case xlinkNS:
			key = "xlink:" + key
		case xmlNS:
			key = "xml:" + key
		default:
			return fmt.Sprintf("the attribute %q of an SVG file is in a namespace the site does not allow", a.Name.Local)
		}
		if !svgAttrs[key] {
			return fmt.Sprintf("an SVG file must not hold the attribute %q", key)
		}
		if seen[key] {
			return fmt.Sprintf("an SVG file must not hold the attribute %q twice on one element", key)
		}
		seen[key] = true
	}
	// The parser takes any binding. A browser refuses an empty one and one to a namespace XML
	// reserves; the others would only move the xlink attributes out of the list.
	if !xlink {
		return fmt.Sprintf("an SVG file may bind the prefix xlink to %q only", xlinkNS)
	}
	return ""
}

// spacedAttrs reports whether white space comes before every attribute of tag, a start tag as it
// is written, from its "<" to its ">". The parser has read the tag, so it is a name and then
// attributes, each a name, "=" and a quoted value that holds no quote of its own kind; all that is
// left to check is the white space XML requires and the parser does not. A tag of another shape is
// refused.
func spacedAttrs(tag []byte) bool {
	if len(tag) == 0 || tag[0] != '<' {
		return false
	}
	i := 1
	// name moves past a name, which ends at white space or at one of end, and reports whether it
	// held a byte; spaces moves past white space, and reports the same.
	isSpace := func(c byte) bool { return c == ' ' || c == '\t' || c == '\r' || c == '\n' }
	name := func(end string) bool {
		from := i
		for i < len(tag) && !isSpace(tag[i]) && strings.IndexByte(end, tag[i]) < 0 {
			i++
		}
		return i > from
	}
	spaces := func() bool {
		from := i
		for i < len(tag) && isSpace(tag[i]) {
			i++
		}
		return i > from
	}
	name("/>")
	for {
		spaced := spaces()
		if rest := tag[i:]; len(rest) == 1 && rest[0] == '>' || len(rest) == 2 && rest[0] == '/' && rest[1] == '>' {
			return true
		}
		if !spaced || !name("=") {
			return false
		}
		spaces()
		if i >= len(tag) || tag[i] != '=' {
			return false
		}
		i++
		spaces()
		if i >= len(tag) || tag[i] != '"' && tag[i] != '\'' {
			return false
		}
		end := bytes.IndexByte(tag[i+1:], tag[i])
		if end < 0 {
			return false
		}
		i += end + 2
	}
}

// httpsHost reports whether s opens as an https URL with a host: "https://" and then a letter, a
// digit or the bracket of an IPv6 address. The scheme is https in any case, as it is to pkg/markdown
// and to a browser. "https:" without the two slashes, or with no host, is no address: on an https
// page a browser reads "https:x" and "https:/x" as paths of the page's own site.
func httpsHost(s string) bool {
	const prefix = "https://"
	if len(s) <= len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return false
	}
	c := s[len(prefix)]
	return c == '[' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// httpsAddress reports whether s is an address the builder writes into a page for the site itself
// (the edit key, Options.PagesURL and EditURL): written "https://", as the docs lint asks of the
// edit key, with a host and none of the characters that would end an attribute or a line.
func httpsAddress(s string) bool {
	return strings.HasPrefix(s, "https://") && httpsHost(s) && !strings.ContainsAny(s, " \t\r\n\"'<>\\")
}
