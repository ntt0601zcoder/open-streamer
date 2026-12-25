package docsite

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"errors"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/markdown"
)

// Mode says where a built site is served.
type Mode string

// The two modes. Their pages hold the same content; the version menu, the footer, the 404 page and
// where the Content-Security-Policy is written differ.
const (
	ModeEmbedded Mode = "embedded" // by the server, under EmbeddedRoot
	ModePages    Mode = "pages"    // by GitHub Pages, one directory per version
)

// The defaults of Options.PagesURL and Options.EditURL.
const (
	DefaultPagesURL = "https://ntt0601zcoder.github.io/open-streamer/"
	DefaultEditURL  = "https://github.com/ntt0601zcoder/open-streamer/edit/main/docs/"
)

// EmbeddedRoot is the URL path the server serves the site under; the embedded 404.html links from it.
const EmbeddedRoot = "/docs/"

// CSP is R-DC8's Content-Security-Policy; MetaCSP is it without frame-ancestors, for Pages' <meta http-equiv>.
const (
	CSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
		"connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
	MetaCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
		"connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'"
)

// MaxSize is the most bytes a built site may hold: the server keeps the whole site in memory.
const MaxSize = 16 << 20

// Options configures Build.
type Options struct {
	Mode     Mode
	Version  string            // Pages mode: the menu's label, "" meaning "dev". Embedded mode ignores it (R-DC8).
	Extra    map[string][]byte // copied into the site as is, e.g. "reference/openapi.json"
	PagesURL string            // "" means DefaultPagesURL
	EditURL  string            // "" means DefaultEditURL
}

// options is Options as Build uses them.
type options struct {
	mode              Mode
	name              string // what the menu and the footer call this build
	banner            bool   // the pages say they are the development docs
	pagesURL, editURL string // each ends with a slash
}

// resolveOptions checks opt and fills its defaults.
func resolveOptions(opt Options) (*options, error) {
	o := &options{mode: opt.Mode, pagesURL: opt.PagesURL, editURL: opt.EditURL}
	switch opt.Mode {
	case ModeEmbedded, ModePages:
	default:
		return nil, errors.New("docsite: Options.Mode must be embedded or pages")
	}
	for _, u := range []struct {
		value *string
		def   string
		name  string
	}{{&o.pagesURL, DefaultPagesURL, "PagesURL"}, {&o.editURL, DefaultEditURL, "EditURL"}} {
		if *u.value == "" {
			*u.value = u.def
		}
		// The address is the caller's and is not quoted: a caller's mistake could put anything there.
		if !httpsAddress(*u.value) || strings.ContainsAny(*u.value, "?#") {
			return nil, errors.New("docsite: Options." + u.name + " must be an https address")
		}
		if !strings.HasSuffix(*u.value, "/") {
			*u.value += "/"
		}
	}
	return o, nil
}

//go:embed assets/site.css
var siteCSS []byte

//go:embed assets/site.js
var siteJS []byte

// logoFS holds the logo's files the site uses, copies of docs/logo's, which an embed cannot reach
// from here.
//
//go:embed assets/*.svg assets/*.webp
var logoFS embed.FS

// The files of logoFS: the tab's icon, and the header's mark, animated and, for a reader who asks
// for reduced motion, still.
const (
	logoIcon          = "favicon.svg"
	logoAnimatedLight = "mark-animated-light-96.webp"
	logoAnimatedDark  = "mark-animated-dark-96.webp"
	logoStillLight    = "mark-small-light.svg"
	logoStillDark     = "mark-small-dark.svg"
)

// putLogo adds the logo's files to site and returns their hashed names, by their names in logoFS.
func putLogo(site *Site) (map[string]string, error) {
	names := map[string]string{}
	for _, name := range []string{logoIcon, logoAnimatedLight, logoAnimatedDark, logoStillLight, logoStillDark} {
		data, err := logoFS.ReadFile("assets/" + name)
		if err != nil {
			return nil, errors.New("docsite: the logo's file " + name + " is missing") // a fault of this package
		}
		names[name] = hashedName(name, data)
		site.put(names[name], data)
	}
	return names, nil
}

// hashedName is assets/<name>.<8 hex>.<ext> for the file <name>.<ext>: the name changes with the
// content, so the file may be cached for ever.
func hashedName(file string, data []byte) string {
	sum := sha256.Sum256(data)
	ext := path.Ext(file)
	return "assets/" + strings.TrimSuffix(file, ext) + "." + hex.EncodeToString(sum[:4]) + ext
}

// Build renders src into a static site: index.html, <section>/index.html, <section>/<page>/index.html,
// search/, sitemap/, search-index.json, assets/, the Extra files and src's .svg and .png files, and in
// embedded mode 404.html (Pages has one root 404.html, written by osdocs versions).
// Errors are "docsite: <page>:<line>: <rule>", with the page relative to src.
func Build(src fs.FS, opt Options) (*Site, error) {
	o, err := resolveOptions(opt)
	if err != nil {
		return nil, err
	}
	for name := range opt.Extra {
		if !validExtra(name) {
			// The name is not quoted: one that is no relative path may be a path of the host.
			return nil, errors.New("docsite: Options.Extra names a file that is not a relative path of the site")
		}
	}
	s, err := readSource(src)
	if err != nil {
		return nil, err
	}
	tags := s.releases()
	if err := o.label(opt.Version, tags); err != nil {
		return nil, err
	}
	// Pass 1: every page's headings, so that pass 2 can check a link's anchor on any page.
	for _, p := range s.pages {
		if err := p.scan(); err != nil {
			return nil, err
		}
	}
	// Pass 2: the pages, with their links resolved.
	for _, p := range s.pages {
		if err := s.render(p, opt.Extra); err != nil {
			return nil, err
		}
	}

	site := newSite()
	r := &renderer{opt: o, tags: tags, css: hashedName("site.css", siteCSS), js: hashedName("site.js", siteJS)}
	r.home, r.sections, r.flat = s.navigation()
	site.put(r.css, siteCSS)
	site.put(r.js, siteJS)
	if r.logo, err = putLogo(site); err != nil {
		return nil, err
	}
	for i, p := range r.flat {
		data, err := r.page(p, i)
		if err != nil {
			return nil, err
		}
		site.put(p.out(), data)
	}
	generated := []struct {
		name string
		make func() ([]byte, error)
		skip bool
	}{
		{"search/index.html", r.search, false},
		{"sitemap/index.html", r.sitemap, false},
		{"search-index.json", r.searchIndex, false},
		{"404.html", r.notFound, o.mode != ModeEmbedded},
	}
	for _, g := range generated {
		if g.skip {
			continue
		}
		data, err := g.make()
		if err != nil {
			return nil, err
		}
		site.put(g.name, data)
	}
	for name, data := range s.images {
		site.put(name, data)
	}
	if err := addExtra(site, opt.Extra); err != nil {
		return nil, err
	}
	site.seal()
	if site.Size() > MaxSize {
		return nil, errors.New("docsite: the built site is over 16 MiB")
	}
	return site, nil
}

// addExtra copies the caller's files into the site. Each name is free: neither a file nor a
// directory of the site, nor below a file.
func addExtra(site *Site, extra map[string][]byte) error {
	names := make([]string, 0, len(extra))
	for name := range extra {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		if why := site.taken(name); why != "" {
			return errors.New("docsite: Options.Extra: " + why)
		}
		site.put(name, bytes.Clone(extra[name]))
	}
	return nil
}

// validExtra reports whether name is a relative, clean path with no element led by a dot.
func validExtra(name string) bool {
	if !fs.ValidPath(name) {
		return false
	}
	for _, seg := range strings.Split(name, "/") {
		if strings.HasPrefix(seg, ".") {
			return false
		}
	}
	return true
}

// renderError is the renderer's own refusal of the page (one over its size limit), as Build's error.
func (p *page) renderError(err error) error {
	return &buildError{page: p.src, line: 1, rule: strings.TrimPrefix(err.Error(), "markdown: "), cause: err}
}

// linkMark stands for a destination in pass 1: the n-th link or image of a page is written as
// linkMark followed by n. The renderer passes links and images through one callback, in the same
// order in both passes, so the marks that pass 1 wrote into an <img say which calls of pass 2 are
// images. Text is escaped in the renderer's output, so only an image of the page is an <img there.
const linkMark = "docsite-link-"

// markedImageRE finds the marks of images. It is bound to the exact text pkg/markdown writes for an
// image, `<img src="…"`: if that changed, no destination would count as an image and any file could
// be one. TestBuildRefuses' rows "a remote image" and "an image that is a page" fail then.
var markedImageRE = regexp.MustCompile(`<img src="` + linkMark + `([0-9]+)"`)

// scan is pass 1 for one page: its headings and their ids, its plain text, and which of its
// destinations are images.
func (p *page) scan() error {
	n := 0
	doc, err := markdown.Render(p.body, markdown.Options{Link: func(string, int) (string, error) {
		n++
		return linkMark + strconv.Itoa(n), nil
	}})
	if err != nil {
		return p.renderError(err)
	}
	p.headings, p.text = doc.Headings, doc.Text
	p.ids = make(map[string]bool, len(doc.Headings))
	for _, h := range doc.Headings {
		p.ids[h.ID] = true
	}
	p.images = map[int]bool{}
	for _, m := range markedImageRE.FindAllSubmatch(doc.HTML, -1) {
		i, _ := strconv.Atoi(string(m[1]))
		p.images[i] = true
	}
	return nil
}

// render is pass 2 for one page: it renders the page with every destination resolved. An image
// must resolve to an .svg or .png file of the site.
func (s *source) render(p *page, extra map[string][]byte) error {
	var refusal error
	n := 0
	doc, err := markdown.Render(p.body, markdown.Options{Link: func(dest string, line int) (string, error) {
		n++
		out, rule := s.resolve(p, dest, extra)
		if ext := path.Ext(out); rule == "" && p.images[n] && (scheme(out) != "" || (ext != ".svg" && ext != ".png")) {
			rule = "an image must be an .svg or .png file of the site"
		}
		if rule != "" {
			if refusal == nil {
				refusal = refuse(p.src, p.line(line), "%s", rule)
			}
			return "", errors.New(rule)
		}
		return out, nil
	}})
	if refusal != nil {
		return refusal
	}
	if err != nil {
		return p.renderError(err)
	}
	p.html = doc.HTML
	return nil
}

// scheme is the URL scheme of dest, or "" when it has none.
func scheme(dest string) string {
	for i := 0; i < len(dest); i++ {
		switch dest[i] {
		case '/', '?', '#':
			return ""
		case ':':
			return dest[:i]
		}
	}
	return ""
}

// resolve maps a link or image destination of the page from to the URL the built page uses, or
// returns the rule it breaks. The renderer has dropped every scheme but http, https and mailto.
//
//   - An https address ("https://" and a host; the scheme in any case, as pkg/markdown reads it) is
//     kept as it is written; no other scheme may leave the site.
//   - "#id" must be a heading of the page.
//   - Anything else is a path relative to the page's source file, written plainly: to a page (its
//     .md file, with an optional "#id" that must be one of its headings), to an image of the sources
//     or to an Extra file. It becomes that file's URL relative to the built page, so the site works
//     under any root.
func (s *source) resolve(from *page, dest string, extra map[string][]byte) (out, rule string) {
	if sc := scheme(dest); sc != "" {
		switch {
		case !strings.EqualFold(sc, "https"):
			return "", "an outside link must use https"
		case !httpsHost(dest):
			// "https:x" and "https:/x" are paths of the page's own site to a browser on an https page:
			// they would pass for an outside link and skip every rule below.
			return "", "an outside link must be an https:// address with a host"
		}
		return dest, ""
	}
	if strings.HasPrefix(dest, "/") {
		return "", "a link must be relative: one that starts with / breaks on GitHub Pages"
	}
	target, id, anchored := strings.Cut(dest, "#")
	if target == "" {
		if !anchored {
			return "", "the link has no destination"
		}
		if !from.ids[id] {
			return "", "the page has no heading with the anchor #" + id
		}
		return dest, ""
	}
	// path.Join below cleans the path, so "y.md/" and "a/../y.md" would resolve as y.md does and
	// build, while a browser would not follow the source as written to the same place.
	if path.Clean(target) != strings.TrimPrefix(target, "./") {
		return "", "the link's path must be plain: no trailing /, no // and no . or .. after its start"
	}
	full := path.Join(path.Dir(from.src), target)
	if full == ".." || strings.HasPrefix(full, "../") {
		return "", "the link leaves the site's sources"
	}
	if to := s.byPath[full]; to != nil {
		if anchored && !to.ids[id] {
			return "", "the page " + full + " has no heading with the anchor #" + id
		}
		out = relURL(from.url, to.url)
		if anchored {
			out += "#" + id
		}
		return out, ""
	}
	_, image := s.images[full]
	_, file := extra[full]
	switch {
	case (image || file) && anchored:
		return "", "only a page has anchors"
	case image || file:
		return relURL(from.url, full), ""
	case strings.HasSuffix(full, ".md"):
		return "", "no page " + full
	}
	return "", "no file " + full
}

// relURL is the URL of to as a page in the directory from links it. Both are relative to the
// site's root: from is "" for the root or ends with a slash; to is a file, a directory ending with
// a slash, or "" for the root. The result never starts with a slash, so it holds under any root.
func relURL(from, to string) string {
	var dirs []string
	if from != "" {
		dirs = strings.Split(strings.TrimSuffix(from, "/"), "/")
	}
	segs := strings.Split(to, "/")
	last := len(segs) - 1 // segs[last] is the file's name, or "" for a directory
	n := 0
	for n < len(dirs) && n < last && dirs[n] == segs[n] {
		n++
	}
	out := strings.Repeat("../", len(dirs)-n) + strings.Join(segs[n:], "/")
	if out == "" {
		return "./"
	}
	return out
}

// section is one section of the navigation: its _index.md page and its pages, in order.
type section struct {
	index *page
	pages []*page
}

// byWeight orders two pages by weight, then by title, then by path.
func byWeight(a, b *page) int {
	return cmp.Or(
		cmp.Compare(a.front.weight, b.front.weight),
		cmp.Compare(strings.ToLower(a.front.title), strings.ToLower(b.front.title)),
		cmp.Compare(a.src, b.src),
	)
}

// navigation orders the site: the home page, then the sections by their section page's weight and
// title, each with its pages by weight and title. flat is that order as one list, the section
// page before its pages; previous and next follow it.
func (s *source) navigation() (home *page, sections []*section, flat []*page) {
	bySection := map[string]*section{}
	for _, p := range s.pages {
		if p.section == "" {
			home = p
			continue
		}
		sec := bySection[p.section]
		if sec == nil {
			sec = &section{}
			bySection[p.section] = sec
			sections = append(sections, sec)
		}
		if p.index {
			sec.index = p
			continue
		}
		sec.pages = append(sec.pages, p)
	}
	slices.SortFunc(sections, func(a, b *section) int { return byWeight(a.index, b.index) })
	flat = append(flat, home)
	for _, sec := range sections {
		slices.SortFunc(sec.pages, byWeight)
		flat = append(flat, sec.index)
		flat = append(flat, sec.pages...)
	}
	return home, sections, flat
}
