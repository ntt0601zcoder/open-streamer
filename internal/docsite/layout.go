package docsite

import (
	"bytes"
	"fmt"
	"html/template"
)

// siteName is the site's name, in every page's <title>.
const siteName = "Open Streamer documentation"

// layoutText is every page of the site. It writes no inline script, no style attribute and no event
// handler, which the Content-Security-Policy would block (R-DC8), and it loads only the site's own
// style sheet, its logo and, on the search page, its script.
//
// The header's mark is decorative, since the name stands beside it, so its alt is empty. The browser
// takes the first <source> that matches: the still mark for reduced motion, else the animated one,
// each in the system's theme, as the style sheet's palette is.
//
// The page's content comes before the navigation in the document, so a keyboard or a screen reader
// reaches it right after the header; the style sheet puts the navigation on the left. No element
// has an id, so none can collide with a heading's.
//
// <main> holds nothing that depends on the mode: the embedded site and the published one carry the
// same content (the version menu, the banner and the footer are outside it).
const layoutText = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
{{if .MetaCSP}}<meta http-equiv="Content-Security-Policy" content="{{.MetaCSP}}">
{{end}}<meta name="viewport" content="width=device-width, initial-scale=1">
<title>{{.Title}}</title>
<meta name="description" content="{{.Description}}">
<link rel="icon" href="{{.Logo.Icon}}" type="image/svg+xml">
<link rel="stylesheet" href="{{.CSS}}">
{{if .JS}}<script src="{{.JS}}" defer></script>
{{end}}</head>
<body>
<header class="top">
<a class="brand" href="{{.Home}}"><picture>` +
	`<source media="(prefers-reduced-motion: reduce) and (prefers-color-scheme: dark)" srcset="{{.Logo.StillDark}}">` +
	`<source media="(prefers-reduced-motion: reduce)" srcset="{{.Logo.StillLight}}">` +
	`<source media="(prefers-color-scheme: dark)" srcset="{{.Logo.AnimatedDark}}">` +
	`<img src="{{.Logo.AnimatedLight}}" width="32" height="32" alt=""></picture>Open Streamer</a>
<details class="versions">
<summary>{{.Menu.Label}}</summary>
<ul>
{{range .Menu.Entries}}<li><a href="{{.URL}}"{{if .Current}} aria-current="true"{{end}}>{{.Text}}</a></li>
{{end}}</ul>
</details>
<form class="search" action="{{.SearchURL}}" method="get" role="search">
<label><span class="sr">Search the documentation</span><input type="search" name="q" placeholder="Search" autocomplete="off"></label>
<button type="submit">Search</button>
</form>
{{if .Banner}}<p class="banner">You are reading the unreleased development docs. <a href="{{.Versions}}">All versions</a> lists the releases.</p>
{{end}}</header>
<div class="page">
{{with .Page}}<main>
<h1>{{.Title}}</h1>
<p class="lead">{{.Description}}</p>
{{if .Stub}}<p class="stub">This page is a stub: its content is still to be written.</p>
{{end}}<div class="content">
{{.Content}}</div>
{{if .Children}}<ul class="pages">
{{range .Children}}<li><a href="{{.URL}}">{{.Title}}{{if .Stub}} <span class="tag">stub</span>{{end}}</a> <span class="desc">{{.Description}}</span></li>
{{end}}</ul>
{{end}}<p class="source"><a class="edit" href="{{.Edit}}">Edit this page</a></p>
<nav class="pager" aria-label="Previous and next page">
{{with .Prev}}<a class="prev" href="{{.URL}}" rel="prev">{{.Title}}</a>
{{end}}{{with .Next}}<a class="next" href="{{.URL}}" rel="next">{{.Title}}</a>
{{end}}</nav>
</main>
{{if .TOC}}<aside class="toc">
<nav aria-label="On this page">
<p class="label">On this page</p>
<ul>
{{range .TOC}}<li{{if .Sub}} class="sub"{{end}}><a href="{{.URL}}">{{.Text}}</a></li>
{{end}}</ul>
</nav>
</aside>
{{end}}{{end}}{{with .Find}}<main>
<h1>Search</h1>
<form class="search" action="{{.Action}}" method="get" role="search">
<label><span class="sr">Search the documentation</span><input type="search" name="q" autocomplete="off"></label>
<button type="submit">Search</button>
</form>
<noscript><p>Search needs JavaScript. <a href="{{.Sitemap}}">All pages</a> lists every page of the site.</p></noscript>
<p class="status" role="status"></p>
<ol class="results" data-index="{{.Index}}" data-root="{{.Root}}"></ol>
</main>
{{end}}{{with .Sitemap}}<main>
<h1>All pages</h1>
<ul class="pages">
<li><a href="{{.Home.URL}}">{{.Home.Title}}</a> <span class="desc">{{.Home.Description}}</span></li>
</ul>
{{range .Sections}}<h2>{{.Title}}</h2>
<ul class="pages">
{{range .Links}}<li><a href="{{.URL}}">{{.Title}}{{if .Stub}} <span class="tag">stub</span>{{end}}</a> <span class="desc">{{.Description}}</span></li>
{{end}}</ul>
{{end}}</main>
{{end}}{{with .NotFound}}<main>
<h1>Page not found</h1>
<p>This address is not a page of the documentation.</p>
<ul>
<li><a href="{{.Home}}">Home</a></li>
<li><a href="{{.Search}}">Search</a></li>
<li><a href="{{.Sitemap}}">All pages</a></li>
</ul>
</main>
{{end}}<nav class="sitenav" aria-label="Site">
<ul>
<li><a href="{{.NavHome.URL}}"{{if .NavHome.Current}} aria-current="page"{{end}}>Home</a></li>
</ul>
{{range .Nav}}{{if .Open}}<details open>{{else}}<details>{{end}}
<summary>{{.Title}}</summary>
<ul>
{{range .Links}}<li><a href="{{.URL}}"{{if .Current}} aria-current="page"{{end}}>{{.Title}}{{if .Stub}} <span class="tag">stub</span>{{end}}</a></li>
{{end}}</ul>
</details>
{{end}}</nav>
</div>
<footer>
<p>{{.Footer}}</p>
<p>Open Streamer is released under the MIT License.</p>
</footer>
</body>
</html>
`

var layout = template.Must(template.New("layout").Parse(layoutText))

// view is what the layout shows: the frame every page shares, and one of Page, Find, Sitemap and
// NotFound as its content. Every URL in it is ready for the page it is on.
type view struct {
	Title, Description string // the <title> and the description meta tag
	MetaCSP            string // the policy as a meta tag; "" where the server sends the header
	CSS, JS            string // JS is "" except on the search page
	Logo               logoView
	Home, SearchURL    string
	Versions           string // the list of all versions, linked from the banner
	Menu               menu
	Banner             bool
	Footer             string
	NavHome            navLink
	Nav                []navSection

	Page     *pageView
	Find     *findView
	Sitemap  *sitemapView
	NotFound *notFoundView
}

// logoView is the tab's icon and the header's mark, as each theme and motion setting shows it.
type logoView struct{ Icon, AnimatedLight, AnimatedDark, StillLight, StillDark string }

// navLink is a link to a page: in the navigation, a section's list, the sitemap, or a pager.
type navLink struct {
	Title, URL, Description string
	Stub, Current           bool
}

// navSection is one section: its title and its pages, the section page first.
type navSection struct {
	Title string
	Open  bool
	Links []navLink
}

// pageView is a page written in Markdown.
type pageView struct {
	Title, Description string
	Stub               bool
	Content            template.HTML // the renderer's output, which holds only what the subset asks for
	Children           []navLink     // a section page lists its pages
	Edit               string
	Prev, Next         *navLink
	TOC                []tocEntry
}

// tocEntry is a ## heading of the page, or a ### one (Sub).
type tocEntry struct {
	Text, URL string
	Sub       bool
}

// findView is the search page: where its form goes, and what the script needs.
type findView struct{ Action, Sitemap, Index, Root string }

// sitemapView is the list of every page.
type sitemapView struct {
	Home     navLink
	Sections []navSection
}

// notFoundView is the 404 page.
type notFoundView struct{ Home, Search, Sitemap string }

// renderer writes the pages of one build.
type renderer struct {
	opt      *options
	tags     []string          // the releases, newest first
	css, js  string            // the assets' hashed names
	logo     map[string]string // the logo's hashed names, by their names in logoFS
	home     *page
	sections []*section
	flat     []*page // the navigation as one list
}

// overview is what a section's own page is called in the lists under the section's title.
const overview = "Overview"

// frame is the part of the view that every page shares. to maps a path relative to the site's
// root to its URL on the page being written; current is the page being written, or nil.
func (r *renderer) frame(title, description string, to func(string) string, current *page) *view {
	v := &view{
		Title:       title + " · " + siteName,
		Description: description,
		CSS:         to(r.css),
		Logo: logoView{
			Icon:          to(r.logo[logoIcon]),
			AnimatedLight: to(r.logo[logoAnimatedLight]),
			AnimatedDark:  to(r.logo[logoAnimatedDark]),
			StillLight:    to(r.logo[logoStillLight]),
			StillDark:     to(r.logo[logoStillDark]),
		},
		Home:      to(""),
		SearchURL: to("search/"),
		Versions:  to("../"),
		Menu:      r.opt.menu(r.tags, to),
		Banner:    r.opt.banner,
		Footer:    thisServer,
		NavHome:   navLink{URL: to(""), Current: current == r.home},
		Nav:       r.nav(to, current),
	}
	if r.opt.mode == ModePages {
		v.MetaCSP = MetaCSP
		v.Footer = "Version " + r.opt.name
	}
	return v
}

// link is the navigation's link to p.
func link(p *page, to func(string) string, current *page) navLink {
	return navLink{
		Title: p.front.title, URL: to(p.url), Description: p.front.description,
		Stub: p.front.stub, Current: p == current,
	}
}

// nav is the navigation as the page current sees it: its own section is open.
func (r *renderer) nav(to func(string) string, current *page) []navSection {
	out := make([]navSection, 0, len(r.sections))
	for _, sec := range r.sections {
		ns := navSection{Title: sec.index.front.title, Links: make([]navLink, 0, len(sec.pages)+1)}
		first := link(sec.index, to, current)
		first.Title = overview
		ns.Links = append(ns.Links, first)
		for _, p := range sec.pages {
			ns.Links = append(ns.Links, link(p, to, current))
		}
		ns.Open = current != nil && current.section == sec.index.section
		out = append(out, ns)
	}
	return out
}

// execute runs the layout. It fails only on a fault of this package's template.
func execute(v *view) ([]byte, error) {
	var b bytes.Buffer
	if err := layout.Execute(&b, v); err != nil {
		return nil, fmt.Errorf("docsite: layout: %w", err)
	}
	return b.Bytes(), nil
}

// page writes the page p, the i-th of the navigation.
func (r *renderer) page(p *page, i int) ([]byte, error) {
	to := func(target string) string { return relURL(p.url, target) }
	v := r.frame(p.front.title, p.front.description, to, p)
	if p == r.home {
		v.Title = p.front.title
	}
	pv := &pageView{
		Title:       p.front.title,
		Description: p.front.description,
		Stub:        p.front.stub,
		Content:     template.HTML(p.html), // the renderer's output: every text and attribute is escaped there
		Edit:        r.opt.editURL + p.src,
	}
	if p.front.edit != "" {
		pv.Edit = p.front.edit
	}
	if p.index && p.section != "" {
		for _, sec := range r.sections {
			if sec.index != p {
				continue
			}
			for _, child := range sec.pages {
				pv.Children = append(pv.Children, link(child, to, nil))
			}
		}
	}
	if i > 0 {
		prev := link(r.flat[i-1], to, nil)
		pv.Prev = &prev
	}
	if i+1 < len(r.flat) {
		next := link(r.flat[i+1], to, nil)
		pv.Next = &next
	}
	for _, h := range p.headings {
		if h.Level == 2 || h.Level == 3 {
			pv.TOC = append(pv.TOC, tocEntry{Text: h.Text, URL: "#" + h.ID, Sub: h.Level == 3})
		}
	}
	v.Page = pv
	return execute(v)
}

// search writes the search page. Its script reads the index and the root from the result list.
func (r *renderer) search() ([]byte, error) {
	to := func(target string) string { return relURL("search/", target) }
	v := r.frame("Search", "Search the pages of the Open Streamer documentation.", to, nil)
	v.JS = to(r.js)
	v.Find = &findView{Action: to("search/"), Sitemap: to("sitemap/"), Index: to("search-index.json"), Root: to("")}
	return execute(v)
}

// sitemap writes the list of every page, which also serves a reader without JavaScript.
func (r *renderer) sitemap() ([]byte, error) {
	to := func(target string) string { return relURL("sitemap/", target) }
	v := r.frame("All pages", "Every page of the Open Streamer documentation.", to, nil)
	v.Sitemap = &sitemapView{Home: link(r.home, to, nil), Sections: r.nav(to, nil)}
	return execute(v)
}

// notFound writes the embedded site's 404 page. The server answers any missing path with it, at
// any depth, so its links start at EmbeddedRoot.
func (r *renderer) notFound() ([]byte, error) {
	to := func(target string) string { return EmbeddedRoot + target }
	v := r.frame("Page not found", "This address is not a page of the Open Streamer documentation.", to, nil)
	v.NotFound = &notFoundView{Home: to(""), Search: to("search/"), Sitemap: to("sitemap/")}
	return execute(v)
}
