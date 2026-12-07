package docsite

import (
	"bytes"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/pkg/markdown"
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

// readFront decodes the front matter block strictly: a mapping of the known keys, each once, each
// of its own kind. A node's line in the block is one less than its line in the file.
func (p *page) readFront(block string) error {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(block), &doc); err != nil {
		// The message is yaml's, about the page's own text; its line is the block's.
		if m := yamlLineRE.FindStringSubmatch(err.Error()); m != nil {
			n, _ := strconv.Atoi(m[1])
			return refuse(p.src, n+1, "the front matter is not YAML: %s", m[2])
		}
		return refuse(p.src, 1, "the front matter is not YAML")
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

// svgInside is the rule for anything an SVG file would load.
const svgInside = "an SVG file may only link inside itself, with #id: it loads nothing"

// svgRules is the markup an SVG file may not hold. An SVG file is served from the site's origin and
// a reader can open it on its own, where a published page's policy does not apply, so it must run
// nothing and load nothing. An element may carry a namespace prefix. A character reference or an
// entity could spell any of these another way, so neither is allowed.
var svgRules = []struct {
	re   *regexp.Regexp
	rule string
}{
	{regexp.MustCompile(`(?i)<(?:[\w.-]+:)?script`), "an SVG file must not hold a script element"},
	{regexp.MustCompile(`(?i)(?:^|[\s"'/])on[a-z]+\s*=`), "an SVG file must not hold an on… attribute"},
	{regexp.MustCompile(`(?i)javascript:`), "an SVG file must not hold javascript:"},
	{regexp.MustCompile(`(?i)<(?:[\w.-]+:)?foreignObject`), "an SVG file must not hold a foreignObject element"},
	{regexp.MustCompile(`(?i)&#|<!ENTITY`), "an SVG file must not hold a character reference or an entity declaration"},
	{regexp.MustCompile(`(?i)@import`), svgInside},
}

// svgRefRE finds what an SVG file refers to: an href (xlink:href too) and a CSS url().
var svgRefRE = regexp.MustCompile(`(?i)(?:href\s*=\s*["']?|url\(\s*["']?)([^"')\s>]*)`)

// checkSVG refuses an SVG file that could run a script or load anything from outside itself. The
// error names the line of the first fault.
func checkSVG(name string, data []byte) error {
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return refuse(name, 1, "an SVG file must be UTF-8 text")
	}
	at, rule := len(data), ""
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
	if rule == "" {
		return nil
	}
	// A match may open with the white space before an attribute: the fault is on the line after it.
	rest := bytes.TrimLeft(data[at:], " \t\r\n")
	return refuse(name, 1+bytes.Count(data[:len(data)-len(rest)], []byte("\n")), "%s", rule)
}

// httpsAddress reports whether s is an https URL with a host.
func httpsAddress(s string) bool {
	rest, ok := strings.CutPrefix(s, "https://")
	return ok && rest != "" && rest[0] != '/' && !strings.ContainsAny(s, " \t\r\n\"'<>\\")
}
