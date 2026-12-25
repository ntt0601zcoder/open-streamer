package docsite

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"html"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/static"
)

// --- The fixture source ---

const testSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10"><rect width="10" height="10"/></svg>` + "\n"

var testPNG = []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR")

// md is a page: its front matter between two --- lines, then its body.
func md(front, body string) *fstest.MapFile {
	return &fstest.MapFile{Data: []byte("---\n" + front + "\n---\n" + body)}
}

// xBody is how-to/x.md's body. Its front matter has three lines, so the body's first line is line 6.
const xBody = `
## B

See [the config](../reference/config.md#a), [an entry](../reference/config.md#server.api.docs) and [B](#b).

![A diagram](img/a.svg)

- [Y](y.md), [the section](_index.md), [home](../index.md), [itself](x.md)
- [the picture](img/a.svg), [the document](../reference/openapi.json)
- <https://example.net/a> and [outside](https://example.net/b?c=d#e)

### Deeper

#### Deepest
`

// testSource is a small site: a home page, three sections, an image and three release pages.
func testSource() fstest.MapFS {
	return fstest.MapFS{
		"index.md": md("title: Home page\ndescription: Where the site starts.\ntype: landing",
			"\nStart with [X](how-to/x.md), or stay [here](index.md).\n"),
		"how-to/_index.md": md("title: How-to guides\ndescription: One task each.\ntype: landing\nweight: 30", "\nGuides.\n"),
		"how-to/x.md":      md("title: Do X\ndescription: Does X.\ntype: how-to", xBody),
		"how-to/y.md": md("title: Do Y\ndescription: Does Y.\ntype: how-to\naudience: [operators, developers]\nstub: true",
			"\nThis page is not written yet.\n"),
		"how-to/img/a.svg":    {Data: []byte(testSVG)},
		"how-to/img/b.png":    {Data: testPNG},
		"reference/_index.md": md("title: Reference\ndescription: Every key.\ntype: landing\nweight: 50", "\nFacts.\n"),
		"reference/config.md": md("title: Config file\ndescription: Every key of the file.\ntype: reference",
			"\n## A\n\nText about keys.\n\n### `server.api.docs`\n\nAn entry.\n"),
		"releases/_index.md":     md("title: Release notes\ndescription: What changed.\ntype: landing\nweight: 70", "\nNotes.\n"),
		"releases/unreleased.md": md("title: Unreleased\ndescription: Not released yet.\ntype: release\nversion: unreleased", "\nNothing.\n"),
		"releases/v2.0.0.md": md("title: v2.0.0\ndescription: The first release.\ntype: release\nversion: v2.0.0\ndate: 2026-12-01",
			"\n## Highlights\n\nIt runs.\n"),
		"releases/v2.1.0.md": md("title: v2.1.0\ndescription: The second release.\ntype: release\nversion: v2.1.0\ndate: \"2027-01-15\"",
			"\n## Highlights\n\nIt runs faster.\n"),
	}
}

var testExtra = map[string][]byte{"reference/openapi.json": []byte(`{"openapi":"3.1.0"}` + "\n")}

func embedded() Options { return Options{Mode: ModeEmbedded, Extra: testExtra} }

func pages(version string) Options {
	return Options{Mode: ModePages, Version: version, Extra: testExtra}
}

func build(t *testing.T, src fs.FS, opt Options) *Site {
	t.Helper()
	site, err := Build(src, opt)
	require.NoError(t, err)
	return site
}

// read returns the file name of the site.
func read(t *testing.T, site fs.FS, name string) string {
	t.Helper()
	data, err := fs.ReadFile(site, name)
	require.NoError(t, err, name)
	return string(data)
}

// fileNames lists every file of the site, sorted.
func fileNames(t *testing.T, site fs.FS) []string {
	t.Helper()
	var out []string
	require.NoError(t, fs.WalkDir(site, ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, name)
		}
		return err
	}))
	return out
}

// htmlNames are the .html files of the site.
func htmlNames(t *testing.T, site fs.FS) []string {
	t.Helper()
	return slices.DeleteFunc(fileNames(t, site), func(n string) bool { return !strings.HasSuffix(n, ".html") })
}

// between returns the text of s from the first open to the close that follows it, both included.
func between(t *testing.T, s, open, closing string) string {
	t.Helper()
	i := strings.Index(s, open)
	require.GreaterOrEqual(t, i, 0, "no %s", open)
	j := strings.Index(s[i:], closing)
	require.GreaterOrEqual(t, j, 0, "no %s after %s", closing, open)
	return s[i : i+j+len(closing)]
}

func mainOf(t *testing.T, page string) string { return between(t, page, "<main", "</main>") }

var (
	tagRE  = regexp.MustCompile(`<([a-zA-Z][a-zA-Z0-9]*)\b([^>]*)>`)
	attrRE = regexp.MustCompile(`\s([a-zA-Z][a-zA-Z0-9:-]*)(?:="([^"]*)")?`)
)

// attr is one attribute of one tag of a page.
type attr struct{ tag, name, value string }

// attrs lists every attribute of every tag of page, with values unescaped.
func attrs(page string) []attr {
	var out []attr
	for _, tag := range tagRE.FindAllStringSubmatch(page, -1) {
		for _, a := range attrRE.FindAllStringSubmatch(tag[2], -1) {
			out = append(out, attr{strings.ToLower(tag[1]), strings.ToLower(a[1]), html.UnescapeString(a[2])})
		}
	}
	return out
}

// links are the values of the href, src and srcset attributes of page, in order. The site's srcset
// values each hold one address and no descriptor.
func links(page string) []string {
	var out []string
	for _, a := range attrs(page) {
		if a.name == "href" || a.name == "src" || a.name == "srcset" {
			out = append(out, a.value)
		}
	}
	return out
}

// --- The tests of the brief ---

func TestBuildLayout(t *testing.T) {
	want := []string{
		"how-to/img/a.svg",
		"how-to/img/b.png",
		"how-to/index.html",
		"how-to/x/index.html",
		"how-to/y/index.html",
		"index.html",
		"reference/config/index.html",
		"reference/index.html",
		"reference/openapi.json",
		"releases/index.html",
		"releases/unreleased/index.html",
		"releases/v2.0.0/index.html",
		"releases/v2.1.0/index.html",
		"search-index.json",
		"search/index.html",
		"sitemap/index.html",
	}
	assetRE := regexp.MustCompile(`^(assets/[a-z0-9-]+)\.([0-9a-f]{8})(\.[a-z]+)$`)
	wantAssets := map[string]string{"assets/site.css": string(siteCSS), "assets/site.js": string(siteJS)}
	for name, file := range logoSources {
		wantAssets["assets/"+name] = logoFile(t, file)
	}
	for _, c := range []struct {
		name string
		opt  Options
		more []string
	}{
		{"embedded", embedded(), []string{"404.html"}},
		{"pages", pages("v2.1.0"), nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := build(t, testSource(), c.opt)
			var got, assets []string
			for _, name := range fileNames(t, site) {
				if strings.HasPrefix(name, "assets/") {
					assets = append(assets, name)
					continue
				}
				got = append(got, name)
			}
			slices.Sort(got)
			wantAll := append(slices.Clone(want), c.more...)
			slices.Sort(wantAll)
			require.Equal(t, wantAll, got)

			gotAssets := map[string]string{}
			for _, name := range assets {
				m := assetRE.FindStringSubmatch(name)
				require.NotNil(t, m, name)
				data := read(t, site, name)
				sum := sha256.Sum256([]byte(data))
				require.Equal(t, hex.EncodeToString(sum[:4]), m[2], "%s is not named by its content", name)
				gotAssets[m[1]+m[3]] = data
			}
			require.Len(t, assets, len(wantAssets))
			// Not require.Equal: it would print the images.
			require.True(t, maps.Equal(wantAssets, gotAssets), "the assets are not the style sheet, the script and the logo's files")

			// Every page loads the stylesheet by its hashed name; only the search page loads the script.
			for _, name := range htmlNames(t, site) {
				page := read(t, site, name)
				require.Contains(t, page, `<link rel="stylesheet" href="`, name)
				require.Equal(t, name == "search/index.html", strings.Contains(page, "<script"), name)
			}
			require.Equal(t, testSVG, read(t, site, "how-to/img/a.svg"))
			require.Equal(t, string(testPNG), read(t, site, "how-to/img/b.png"))
			require.Equal(t, string(testExtra["reference/openapi.json"]), read(t, site, "reference/openapi.json"))

			// Main: the title, the description and the content.
			x := mainOf(t, read(t, site, "how-to/x/index.html"))
			require.Contains(t, x, "<h1>Do X</h1>")
			require.Contains(t, x, `<p class="lead">Does X.</p>`)
			require.Contains(t, x, `<h2 id="b">B</h2>`)
			// The header and the footer.
			page := read(t, site, "how-to/x/index.html")
			require.Contains(t, between(t, page, "<header", "</header>"), `<a class="brand" href="../../"><picture>`)
			require.Contains(t, between(t, page, "<header", "</header>"), "</picture>Open Streamer</a>")
			require.Contains(t, between(t, page, "<header", "</header>"), `<form class="search" action="../../search/" method="get"`)
			require.Contains(t, between(t, page, "<footer", "</footer>"), "MIT License")
			require.Contains(t, page, "<title>Do X · Open Streamer documentation</title>")
		})
	}
}

// logoSources maps each file of the logo the site carries, by its name without the hash, to its
// original under docs/logo.
var logoSources = map[string]string{
	"favicon.svg":                 "favicon/favicon.svg",
	"mark-small-light.svg":        "favicon/mark-small-light.svg",
	"mark-small-dark.svg":         "favicon/mark-small-dark.svg",
	"mark-animated-light-96.webp": "animated/mark-animated-light-96.webp",
	"mark-animated-dark-96.webp":  "animated/mark-animated-dark-96.webp",
}

// logoFile reads a file of docs/logo, the originals of the logo.
func logoFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "docs", "logo", filepath.FromSlash(name)))
	require.NoError(t, err)
	return string(data)
}

// TestBuildLogo holds the header's mark and the tab's icon, on every page of both modes: the file
// each theme and motion setting gets, and that the site has it, whole and with an image's type.
func TestBuildLogo(t *testing.T) {
	// The first source that matches wins, so the two of reduced motion come first.
	pictureRE := regexp.MustCompile(`^<a class="brand" href="[^"]+"><picture>` +
		`<source media="\(prefers-reduced-motion: reduce\) and \(prefers-color-scheme: dark\)" srcset="([^"]+)">` +
		`<source media="\(prefers-reduced-motion: reduce\)" srcset="([^"]+)">` +
		`<source media="\(prefers-color-scheme: dark\)" srcset="([^"]+)">` +
		`<img src="([^"]+)" width="32" height="32" alt=""></picture>Open Streamer</a>$`)
	order := []string{"mark-small-dark.svg", "mark-small-light.svg", "mark-animated-dark-96.webp", "mark-animated-light-96.webp"}
	iconRE := regexp.MustCompile(`<link rel="icon" href="([^"]+)" type="image/svg\+xml">`)
	types := map[string]string{".svg": "image/svg+xml", ".webp": "image/webp"}
	for _, opt := range []Options{embedded(), pages("dev"), pages("v2.1.0")} {
		site := build(t, testSource(), opt)
		h := handlerOf(site)
		check := func(page, link, original string) {
			t.Helper()
			name, ok := strings.CutPrefix(link, EmbeddedRoot)
			if !ok {
				require.NotEqual(t, "404.html", page, "%s is not under %s", link, EmbeddedRoot)
				require.False(t, strings.HasPrefix(link, "/"), "%s: %s", page, link)
				name = path.Join(path.Dir(page), link)
			}
			require.True(t, logoFile(t, logoSources[original]) == read(t, site, name), "%s: %s is not docs/logo's %s", page, link, original)
			w := request(t, h, http.MethodGet, EmbeddedRoot+name)
			require.Equal(t, http.StatusOK, w.Code, name)
			require.Equal(t, types[path.Ext(name)], w.Header().Get("Content-Type"), name)
		}
		for _, name := range htmlNames(t, site) {
			page := read(t, site, name)
			header := between(t, page, "<header", "</header>")
			start := strings.Index(header, `<a class="brand"`)
			require.GreaterOrEqual(t, start, 0, name)
			brand := header[start:]
			m := pictureRE.FindStringSubmatch(brand[:strings.Index(brand, "</a>")+len("</a>")])
			require.NotNil(t, m, "%s: %s", name, brand)
			for i, original := range order {
				check(name, m[i+1], original)
			}
			icons := iconRE.FindAllStringSubmatch(page, -1)
			require.Len(t, icons, 1, name)
			check(name, icons[0][1], "favicon.svg")
		}
	}
}

func TestBuild404RootAbsolute(t *testing.T) {
	site := build(t, testSource(), embedded())
	page := read(t, site, "404.html")
	require.Contains(t, mainOf(t, page), "<h1>Page not found</h1>")
	n := 0
	for _, a := range attrs(page) {
		if a.name != "href" && a.name != "src" && a.name != "srcset" && a.name != "action" {
			continue
		}
		n++
		if strings.Contains(a.value, ":") {
			// C12: only a link to the published site carries a scheme.
			require.Equal(t, "a", a.tag, a.value)
			require.True(t, strings.HasPrefix(a.value, DefaultPagesURL), "%s leaves the server", a.value)
			continue
		}
		require.True(t, strings.HasPrefix(a.value, EmbeddedRoot), "%s %s=%q is not under %s", a.tag, a.name, a.value, EmbeddedRoot)
		require.NotContains(t, a.value, "..")
	}
	require.Greater(t, n, 10)
	for _, want := range []string{`href="/docs/"`, `href="/docs/how-to/x/"`, `action="/docs/search/"`, `href="/docs/sitemap/"`} {
		require.Contains(t, page, want)
	}
	require.Regexp(t, `<link rel="stylesheet" href="/docs/assets/site\.[0-9a-f]{8}\.css">`, page)
	require.NotContains(t, page, "Edit this page")
}

func TestBuildRewritesLinks(t *testing.T) {
	for _, opt := range []Options{embedded(), pages("dev")} {
		site := build(t, testSource(), opt)
		x := mainOf(t, read(t, site, "how-to/x/index.html"))
		for _, want := range []string{
			`<a href="../../reference/config/#a">the config</a>`,
			`<a href="../../reference/config/#server.api.docs">an entry</a>`,
			`<a href="#b">B</a>`,
			`<img src="../img/a.svg" alt="A diagram">`,
			`<a href="../y/">Y</a>`,
			`<a href="../">the section</a>`,
			`<a href="../../">home</a>`,
			`<a href="./">itself</a>`,
			`<a href="../img/a.svg">the picture</a>`,
			`<a href="../../reference/openapi.json">the document</a>`,
			`<a href="https://example.net/a">https://example.net/a</a>`,
			`<a href="https://example.net/b?c=d#e">outside</a>`,
		} {
			require.Contains(t, x, want)
		}
		home := mainOf(t, read(t, site, "index.html"))
		require.Contains(t, home, `<a href="how-to/x/">X</a>`)
		require.Contains(t, home, `<a href="./">here</a>`)
		require.Equal(t, testSVG, read(t, site, "how-to/img/a.svg"))

		// A path may open with ./ and climb with ../; an https address may hold a port, a user and an
		// IPv6 host, and its scheme is https in any case, as it is to pkg/markdown and to a browser.
		src, _ := plus("how-to/x.md", "[dot](./y.md), [dot up](./../reference/config.md#a), [port](https://example.net:8443/a), "+
			"[v6](https://[2001:db8::1]/a), [ip](https://192.0.2.1/), [upper](https://Example.NET/A), [quote](https://example.net/it's), "+
			"[scheme](HTTPS://example.net/a), [mixed](hTTps://example.net/b), <HTTPS://example.net/c>")
		x = mainOf(t, read(t, build(t, src, opt), "how-to/x/index.html"))
		for _, want := range []string{
			`<a href="../y/">dot</a>`,
			`<a href="../../reference/config/#a">dot up</a>`,
			`<a href="https://example.net:8443/a">port</a>`,
			`<a href="https://[2001:db8::1]/a">v6</a>`,
			`<a href="https://192.0.2.1/">ip</a>`,
			`<a href="https://Example.NET/A">upper</a>`,
			`<a href="https://example.net/it&#39;s">quote</a>`,
			`<a href="HTTPS://example.net/a">scheme</a>`,
			`<a href="hTTps://example.net/b">mixed</a>`,
			`<a href="HTTPS://example.net/c">HTTPS://example.net/c</a>`,
		} {
			require.Contains(t, x, want)
		}
	}
}

// fullSVG is an SVG file that uses what the site allows: the declaration, a comment, a style with
// a media query and a CDATA section, markers and gradients by "#id", xlink, tabs and CRLF line ends.
const fullSVG = `<?xml version="1.0" encoding="UTF-8" standalone="no"?>
<!-- The pipeline. -->
<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" version="1.1"
	viewBox="0 0 200 80" width="200" height="80" role="img" aria-labelledby="t" xml:lang="en">
	<title id="t">The pipeline</title>
	<desc>An input, the hub and an output.</desc>
	<style type="text/css"><![CDATA[
		.box { fill: #fff; stroke: #333; }
		text { font-family: "Segoe UI", sans-serif; font-size: 10px; }
		@media (prefers-color-scheme: dark) { .box { fill: #222; stroke: #ddd; } }
		.arrow { marker-end: url(#head); }
	]]></style>
	<defs>
		<marker id="head" markerWidth="6" markerHeight="6" refX="5" refY="3" orient="auto">
			<path d="M0,0 L6,3 L0,6 z"/>
		</marker>
		<linearGradient id="shade" x1="0" y1="0" x2="0" y2="1" gradientUnits="objectBoundingBox">
			<stop offset="0" stop-color="#eee"/><stop offset="1" stop-color="#ccc" stop-opacity="0.5"/>
		</linearGradient>
		<clipPath id="clip"><rect width="200" height="80"/></clipPath>
		<symbol id="node" viewBox="0 0 10 10"><circle cx="5" cy="5" r="4"/></symbol>
	</defs>
	<g clip-path="url(#clip)" transform="translate(0 0)">
		<rect class="box" x="10" y="20" width="50" height="30" rx="4" fill="url(#shade)" style="stroke-width: 1.5"/>
		<text x="35" y="38" text-anchor="middle" xml:space="preserve">A &amp; B &lt;in&gt;</text>
		<line class="arrow" x1="60" y1="35" x2="110" y2="35" stroke="#333" stroke-dasharray="4 2" marker-end="url( '#head' )"/>
		<use href="#node" x="120" y="30" width="10" height="10"/>
		<use xlink:href="#node" x="140" y="30" width="10" height="10"/>
		<ellipse cx="170" cy="35" rx="12" ry="8" opacity="0.8"/>
		<polyline points="0,0 5,5" fill="none"/><polygon points="0,0 5,5 0,5"/>
		<text><tspan dx="1" dy="1" font-weight="bold">out</tspan></text>
	</g>
</svg>
`

func TestBuildSVG(t *testing.T) {
	for name, data := range map[string]string{
		"full":                  fullSVG,
		"CRLF":                  strings.ReplaceAll(fullSVG, "\n", "\r\n"),
		"single quotes":         "<?xml version='1.0' encoding='utf-8'?>\n" + testSVG,
		"no encoding":           "<?xml version=\"1.0\"?>\n" + testSVG,
		"no declaration":        testSVG,
		"a comment in a style":  `<svg xmlns="http://www.w3.org/2000/svg"><style>rect{}<!-- c -->circle{}</style></svg>`,
		"text beyond ASCII":     `<svg xmlns="http://www.w3.org/2000/svg"><text>café → 日本</text></svg>`,
		"a comment at the ends": "<!-- a -->\n" + testSVG + "<!-- b -->\n",
		// What a start tag may look like: a quote of the other kind in a value, white space around
		// "=", before ">" and "/>", and line ends between the attributes.
		"start tags": "<svg xmlns=\"http://www.w3.org/2000/svg\"\n\tviewBox = '0 0 10 10' >" +
			"<g\n><rect aria-label='say \"x\"=' x=\"1\"\r\n\ty\t=\n\"2\" /><text aria-label=\"it's='a'b\">a</text><g/><g /></g></svg>\n",
		// The same name on two elements, and a plain href beside an xlink:href, are two attributes.
		"names that only look repeated": `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink">` +
			`<g id="a" lang="en" xml:lang="en"><use href="#a" xlink:href="#a"/><rect x="1"/><rect x="1"/></g></svg>`,
		// White space of XML around the root, and any other space inside it.
		"spaces": "\r\n\t <!-- a --> \n<svg xmlns=\"http://www.w3.org/2000/svg\"> \u00a0\u2028\u3000<text>a\u0085b</text><!-- \u2029 --></svg>\t\r\n ",
		// A CSS function that names the file's own "#id" loads nothing, whichever function it is.
		"functions that stay inside": `<svg xmlns="http://www.w3.org/2000/svg"><style>rect{fill:url(#a);stroke:src("#a");mask:image( '#a' )}</style></svg>`,
	} {
		t.Run(name, func(t *testing.T) {
			src := testSource()
			src["how-to/img/a.svg"] = &fstest.MapFile{Data: []byte(data)}
			require.Equal(t, data, read(t, build(t, src, embedded()), "how-to/img/a.svg"))
		})
	}
}

// TestSpacedAttrs holds spacedAttrs to start tags alone: it is handed what the parser has read, and
// it refuses any other shape instead of trusting that.
func TestSpacedAttrs(t *testing.T) {
	for _, tag := range []string{
		`<g>`, `<g/>`, `<g >`, `<g />`, "<g\n\t>", `<g a="1">`, `<g a='1' b="2"/>`, `<g a = "1" b='"' >`, "<g a\n=\r\n'>'\tb=\"/>\"/>",
	} {
		require.True(t, spacedAttrs([]byte(tag)), tag)
	}
	for _, tag := range []string{
		``, `g>`, `<g`, `<g a="1"`, `<g a="1"b="2">`, `<g a='1'b='2'/>`, `<g a="1" b>`, `<g a="1" b >`, `<g a="1" b=>`, `<g a=1>`, `<g a="1>`, `<g a="1" ="2">`,
		`<g a="1"/ >`, `<g a="1">x`, `<g/a="1">`,
	} {
		require.False(t, spacedAttrs([]byte(tag)), tag)
	}
}

// plus returns the source with text appended to the page name as a paragraph of its own, and that paragraph's line.
func plus(name, text string) (fstest.MapFS, int) {
	src := testSource()
	data := src[name].Data
	src[name] = &fstest.MapFile{Data: append(slices.Clone(data), "\n"+text+"\n"...)}
	return src, bytes.Count(data, []byte("\n")) + 2
}

// onDisk writes src under a temporary directory and returns it as a file system, with the directory.
func onDisk(t *testing.T, src fstest.MapFS) (fs.FS, string) {
	t.Helper()
	dir := t.TempDir()
	for name, f := range src {
		full := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
		require.NoError(t, os.WriteFile(full, f.Data, 0o644))
	}
	return os.DirFS(dir), dir
}

func TestBuildRefuses(t *testing.T) {
	type refusal struct {
		name string
		src  func() fstest.MapFS
		want string // the page, the line and a part of the rule
	}
	// line appends a paragraph to how-to/x.md and expects the error at its line.
	line := func(name, text, rule string) refusal {
		src, n := plus("how-to/x.md", text)
		return refusal{name, func() fstest.MapFS { return src }, "how-to/x.md:" + strconv.Itoa(n) + ": " + rule}
	}
	// file adds or replaces one file.
	file := func(name, path, data, want string) refusal {
		return refusal{name, func() fstest.MapFS {
			src := testSource()
			src[path] = &fstest.MapFile{Data: []byte(data)}
			return src
		}, want}
	}
	// front replaces a page's front matter.
	front := func(name, path, fm, want string) refusal {
		return refusal{name, func() fstest.MapFS {
			src := testSource()
			src[path] = md(fm, "\nText.\n")
			return src
		}, want}
	}
	// svgAt is an SVG file whose body opens on line 2, with a fault on the line n.
	svgAt := func(name, body string, n int, want string) refusal {
		return file(name, "how-to/img/bad.svg", "<svg xmlns=\"http://www.w3.org/2000/svg\">\n"+body+"\n</svg>\n",
			"how-to/img/bad.svg:"+strconv.Itoa(n)+": "+want)
	}
	svg := func(name, body, want string) refusal { return svgAt(name, body, 2, want) }
	cases := []refusal{
		// The brief's list.
		front("no title", "how-to/x.md", "description: Does X.\ntype: how-to", "how-to/x.md:1: front matter title is missing"),
		front("an empty title", "how-to/x.md", "title: \"  \"\ndescription: Does X.\ntype: how-to", "how-to/x.md:2: front matter title is missing"),
		file("a bad slug", "how-to/Bad_Name.md", "---\ntitle: T\ndescription: D.\ntype: how-to\n---\n", `how-to/Bad_Name.md:1: "Bad_Name.md" is not a slug`),
		file("a bad directory", "how-to/Img/a.svg", testSVG, `how-to/Img/a.svg:1: "Img" is not a slug`),
		front("a type not allowed in its section", "how-to/x.md", "title: T\ndescription: D.\ntype: concept",
			`how-to/x.md:4: type "concept" is not allowed here`),
		front("a section page that is no landing", "how-to/_index.md", "title: T\ndescription: D.\ntype: how-to",
			`how-to/_index.md:4: type "how-to" is not allowed here`),
		line("a link to a missing page", "[a](missing.md)", "no page how-to/missing.md"),
		line("a link to a missing page of another section", "[a](../concepts/a.md)", "no page concepts/a.md"),
		line("a link to a missing anchor", "[a](../reference/config.md#nope)", "the page reference/config.md has no heading with the anchor #nope"),
		line("a link to a missing anchor of the page", "[a](#nope)", "the page has no heading with the anchor #nope"),
		line("an empty anchor", "[a](y.md#)", "the page how-to/y.md has no heading with the anchor #"),
		line("a link outside the sources", "[a](../../internal/x.go)", "the link leaves the site's sources"),
		line("a link to the directory above", "[a](../..)", "the link leaves the site's sources"),
		line("an absolute link", "[a](/docs/x)", "a link must be relative"),
		line("an http link", "[a](http://example.net/)", "an outside link must use https"),
		line("an http autolink", "<http://example.net/>", "an outside link must use https"),
		file("a script file", "how-to/site.js", "x", "how-to/site.js:1: only .md, .svg and .png files belong to the site"),
		file("an HTML file", "how-to/page.html", "<p>x</p>", "how-to/page.html:1: only .md, .svg and .png files belong to the site"),
		file("a .gitkeep", "how-to/.gitkeep", "", "how-to/.gitkeep:1: a dot file has no place in the site"),
		svg("an SVG with a script", "<script>alert(1)</script>", "an SVG file must not hold a script element"),
		svg("an SVG with a script, upper case", "<SCRIPT href=\"#a\"/>", "an SVG file must not hold a script element"),
		svg("an SVG with an event handler", "<rect onload=\"x()\"/>", "an SVG file must not hold an on… attribute"),
		svg("an SVG with a spaced event handler", "<rect\tOnClick = \"x()\"/>", "an SVG file must not hold an on… attribute"),
		svg("an SVG with a javascript link", "<a href=\"#\" data-x=\"JavaScript:x()\"/>", "an SVG file must not hold javascript:"),
		svg("an SVG with foreignObject", "<foreignObject><p>x</p></foreignObject>", "an SVG file must not hold a foreignObject element"),
		front("a release page whose version is not its file name", "releases/v2.0.0.md",
			"title: T\ndescription: D.\ntype: release\nversion: v2.0.1\ndate: 2026-12-01",
			`releases/v2.0.0.md:5: version "v2.0.1" is not the file's name, v2.0.0`),

		// Front matter (C15: the lint's rules, held by Build too).
		file("no front matter", "how-to/x.md", "Text.\n", "how-to/x.md:1: the page must open with a --- front matter block"),
		file("an open front matter", "how-to/x.md", "---\ntitle: T\n", "how-to/x.md:1: the front matter is not closed by a --- line"),
		file("a front matter that is a list", "how-to/x.md", "---\n- a\n---\n", "how-to/x.md:2: the front matter is not a YAML mapping"),
		file("a front matter that is no YAML", "how-to/x.md", "---\ntitle: T\n  description: [\n---\n", "how-to/x.md:"),
		file("an empty front matter", "how-to/x.md", "---\n---\n", "how-to/x.md:1: front matter title is missing"),
		front("an unknown key", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\ntags: [a]", `how-to/x.md:5: front matter key "tags" is not one of`),
		front("a key twice", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\ntitle: U", `how-to/x.md:5: front matter key "title" is set twice`),
		front("no description", "how-to/x.md", "title: T\ntype: how-to", "how-to/x.md:1: front matter description is missing"),
		front("a title that is a list", "how-to/x.md", "title: [a]\ndescription: D.\ntype: how-to", "how-to/x.md:2: front matter title must be text"),
		front("a title that is a number", "how-to/x.md", "title: 5\ndescription: D.\ntype: how-to", "how-to/x.md:2: front matter title must be text"),
		front("no type", "how-to/x.md", "title: T\ndescription: D.", `how-to/x.md:1: type "" is not allowed here`),
		front("a weight that is no integer", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\nweight: heavy", "how-to/x.md:5: weight must be an integer"),
		front("a weight that is hexadecimal", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\nweight: 0x10", "how-to/x.md:5: weight must be an integer"),
		front("an audience that is no list", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\naudience: operators", "how-to/x.md:5: audience must be a non-empty list"),
		front("an empty audience", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\naudience: []", "how-to/x.md:5: audience must be a non-empty list"),
		front("an unknown audience", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\naudience: [operators, admins]", `how-to/x.md:5: audience "admins" is not one of`),
		front("a stub that is no bool", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\nstub: maybe", "how-to/x.md:5: stub must be true or false"),
		front("an edit that is not https", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\nedit: http://example.net/a", "how-to/x.md:5: edit must be an https address"),
		front("an edit whose scheme is in upper case", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\nedit: HTTPS://example.net/a", "how-to/x.md:5: edit must be an https address"),
		front("a version outside releases", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\nversion: v2.0.0", "how-to/x.md:5: only a release page has a version or a date"),
		front("a date outside releases", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\ndate: 2026-12-01", "how-to/x.md:5: only a release page has a version or a date"),
		front("a release page with no version", "releases/v2.0.0.md", "title: T\ndescription: D.\ntype: release\ndate: 2026-12-01", "releases/v2.0.0.md:1: a release page needs a version"),
		front("a release page with no date", "releases/v2.0.0.md", "title: T\ndescription: D.\ntype: release\nversion: v2.0.0", "releases/v2.0.0.md:1: a release page needs a date as YYYY-MM-DD"),
		front("a release page with a bad date", "releases/v2.0.0.md", "title: T\ndescription: D.\ntype: release\nversion: v2.0.0\ndate: 2026-13-01",
			"releases/v2.0.0.md:6: a release page needs a date as YYYY-MM-DD"),
		front("a release page with a date and a time", "releases/v2.0.0.md", "title: T\ndescription: D.\ntype: release\nversion: v2.0.0\ndate: 2026-12-01T10:00:00Z",
			"releases/v2.0.0.md:6: a release page needs a date as YYYY-MM-DD"),
		front("an unreleased page with a date", "releases/unreleased.md", "title: T\ndescription: D.\ntype: release\nversion: unreleased\ndate: 2026-12-01",
			"releases/unreleased.md:6: the unreleased page has no date"),
		front("a release page named by no tag", "releases/notes.md", "title: T\ndescription: D.\ntype: release\nversion: notes\ndate: 2026-12-01",
			`releases/notes.md:5: version "notes" is not a release tag`),

		// The tree.
		file("a page beside the home page", "about.md", "---\ntitle: T\ndescription: D.\ntype: landing\n---\n", "about.md:1: a page is index.md, <section>/_index.md or <section>/<page>.md"),
		file("a page below a page", "how-to/sub/z.md", "---\ntitle: T\ndescription: D.\ntype: how-to\n---\n", "how-to/sub/z.md:1: a page is index.md"),
		file("a section that is not the site's", "extras/_index.md", "---\ntitle: T\ndescription: D.\ntype: landing\n---\n", `extras/_index.md:1: "extras" is not a section of the site`),
		file("a section with no section page", "concepts/a.md", "---\ntitle: T\ndescription: D.\ntype: concept\n---\n", "concepts/_index.md:1: the section has no _index.md page"),
		file("a dot directory", "how-to/.git/a.md", "x", "how-to/.git:1: a dot directory has no place in the site"),
		file("a hidden page", "how-to/.hidden.md", "x", "how-to/.hidden.md:1: a dot file has no place in the site"),
		file("a file that is no PNG", "how-to/img/c.png", "<html>", "how-to/img/c.png:1: the file is not a PNG image"),
		svg("an SVG that links outside", `<image href="https://example.net/a.png"/>`, "an SVG file may only link inside itself"),
		svg("an SVG that links outside, xlink", `<use xlink:href = 'other.svg#a'/>`, "an SVG file may only link inside itself"),
		svg("an SVG that loads a style", `<style>@import url(https://example.net/a.css);</style>`, "an SVG file may only link inside itself"),
		svg("an SVG that loads a style by name", `<style>@import "a.css";</style>`, "an SVG file may only link inside itself"),
		svg("an SVG that loads a picture in a style", `<rect style="fill:url( 'a.png' )"/>`, "an SVG file may only link inside itself"),
		svg("an SVG with a prefixed script", `<svg:script>alert(1)</svg:script>`, "an SVG file must not hold a script element"),
		svg("an SVG with a prefixed foreignObject", `<s:foreignobject/>`, "an SVG file must not hold a foreignObject element"),
		svgAt("an SVG with an event handler that opens a line", "<rect\nonload=\"x()\"/>", 3, "an SVG file must not hold an on… attribute"),
		svgAt("an SVG with an event handler after an empty line", "<rect\n\n  onload=\"x()\"/>", 4, "an SVG file must not hold an on… attribute"),
		svg("an SVG with an event handler over two lines", "<rect onload\n=\"x()\"/>", "an SVG file must not hold an on… attribute"),
		svg("an SVG with a link over two lines", "<a href\n=\n\"other.svg\"/>", "an SVG file may only link inside itself"),
		svgAt("an SVG with two faults", "<rect/>\n<a href=\"b.svg\"/>\n<script/>", 3, "an SVG file may only link inside itself"),
		svg("an SVG with a character reference", `<a to="&#106;avascript:x()"/>`, "an SVG file must not hold a character reference or an entity declaration"),
		svg("an SVG with an entity", `<!ENTITY x "javascript">`, "an SVG file must not hold a character reference or an entity declaration"),
		file("an SVG in UTF-16", "how-to/img/bad.svg", "\xff\xfe<\x00s\x00v\x00g\x00", "how-to/img/bad.svg:1: an SVG file must be UTF-8 text"),
		file("an SVG with a NUL", "how-to/img/bad.svg", "<svg>\x00</svg>", "how-to/img/bad.svg:1: an SVG file must not hold a control character"),
		file("a front matter with a control character", "how-to/x.md", "---\ntitle: \"a\x01\"\n---\n", "how-to/x.md:1: the front matter is not YAML"),
		line("a link with no destination", "[a]()", "the link has no destination"),

		// Links and images.
		line("a mail link", "<mailto:someone@example.net>", "an outside link must use https"),
		line("a link to a directory", "[a](../reference)", "no file reference"),
		line("a link to a file that is not there", "[a](img/none.svg)", "no file how-to/img/none.svg"),
		line("an anchor on a file", "[a](img/a.svg#b)", "only a page has anchors"),
		line("a query on a page", "[a](y.md?b=c)", "no file how-to/y.md?b=c"),
		line("a remote image", "![a](https://example.net/a.png)", "an image must be an .svg or .png file of the site"),
		line("an image that is a page", "![a](y.md)", "an image must be an .svg or .png file of the site"),

		// An https destination with no "//host" is a path of the page's own site to a browser.
		line("https with one slash", "[a](https:/docs/x)", "an outside link must be an https:// address with a host"),
		line("https with a relative path", "[a](https:../../../api/v1/config)", "an outside link must be an https:// address with a host"),
		line("https with a name", "[a](https:foo)", "an outside link must be an https:// address with a host"),
		line("https with no host", "[a](https://)", "an outside link must be an https:// address with a host"),
		line("https with an empty host", "[a](https:///example.net/)", "an outside link must be an https:// address with a host"),
		line("https with a query for a host", "[a](https://?b=c)", "an outside link must be an https:// address with a host"),
		line("an https autolink with no host", "<https:foo>", "an outside link must be an https:// address with a host"),
		line("https in upper case with one slash", "[a](HTTPS:/docs/x)", "an outside link must be an https:// address with a host"),
		line("https in mixed case with a name", "[a](Https:foo)", "an outside link must be an https:// address with a host"),
		line("https in upper case with no host", "<HTTPS://>", "an outside link must be an https:// address with a host"),
		line("http in upper case", "[a](HTTP://example.net/)", "an outside link must use https"),
		line("an https image in upper case", "![a](HTTPS://example.net/a.png)", "an image must be an .svg or .png file of the site"),
		line("an https image with one slash", "![a](https:/docs/img/a.svg)", "an outside link must be an https:// address with a host"),

		// A path that is not written plainly would resolve after cleaning, and build.
		line("a page with a trailing slash", "[a](y.md/)", "the link's path must be plain"),
		line("a directory with its slash", "[a](../reference/)", "the link's path must be plain"),
		line("a page with a trailing dot", "[a](y.md/.)", "the link's path must be plain"),
		line("a page with a trailing slash and an anchor", "[a](../reference/config.md/#a)", "the link's path must be plain"),
		line("a path through a directory and back", "[a](img/../y.md)", "the link's path must be plain"),
		line("a path with two slashes", "[a](img//a.svg)", "the link's path must be plain"),
		line("a path with two slashes after its dot", "[a](.//y.md)", "the link's path must be plain"),
		line("the page's own directory", "[a](./)", "the link's path must be plain"),
		line("an image with a trailing slash", "![a](img/a.svg/)", "the link's path must be plain"),

		// A front matter of more than one YAML document: only the first would be checked.
		front("a front matter with a second document", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\n--- \nweight: heavy",
			"how-to/x.md:5: the front matter must be one YAML document"),
		front("a front matter with a second document on its marker's line", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\n--- {tags: [a]}",
			"how-to/x.md:5: the front matter must be one YAML document"),
		front("a front matter with keys after its end", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\n...\nweight: heavy",
			"how-to/x.md:5: the front matter is not YAML"),
		front("a front matter with a broken second document", "how-to/x.md", "title: T\ndescription: D.\ntype: how-to\n--- \nweight: [",
			"how-to/x.md:"),

		// An SVG file a browser would decode as other markup than Build reads. ISO-2022-JP drops the
		// escape sequence ESC ( B, so "scr", the sequence and "ipt" are "script" there.
		svg("an SVG with a script split by an escape sequence", "<scr\x1b(Bipt>alert(1)</scr\x1b(Bipt>", "an SVG file must not hold a control character"),
		svg("an SVG with an event handler split by an escape sequence", "<rect on\x1b(Bload=\"x()\"/>", "an SVG file must not hold a control character"),
		file("an SVG that declares another encoding", "how-to/img/bad.svg", "<?xml version=\"1.0\" encoding=\"ISO-2022-JP\"?>\n"+testSVG,
			"how-to/img/bad.svg:1: an SVG file's XML declaration must be"),
		file("an SVG in another encoding, with a split script", "how-to/img/bad.svg",
			"<?xml version=\"1.0\" encoding=\"ISO-2022-JP\"?>\n<svg xmlns=\"http://www.w3.org/2000/svg\">\n<scr\x1b(Bipt>alert(1)</scr\x1b(Bipt>\n</svg>\n",
			"how-to/img/bad.svg:3: an SVG file must not hold a control character"),
		file("an SVG that declares another encoding, spaced", "how-to/img/bad.svg", "<?xml version=\"1.0\" encoding = \"ISO-2022-JP\"?>\n"+testSVG,
			"how-to/img/bad.svg:1: an SVG file's XML declaration must be"),
		file("an SVG that declares another encoding, on a second line", "how-to/img/bad.svg", "<?xml version=\"1.0\"\nencoding=\"Shift_JIS\"?>\n"+testSVG,
			"how-to/img/bad.svg:1: an SVG file's XML declaration must be"),
		file("an SVG that declares no version", "how-to/img/bad.svg", "<?xml encoding=\"UTF-8\"?>\n"+testSVG,
			"how-to/img/bad.svg:1: an SVG file's XML declaration must be"),
		file("an SVG whose declaration mixes its quotes", "how-to/img/bad.svg", "<?xml version=\"1.0' encoding='UTF-8\"?>\n"+testSVG,
			"how-to/img/bad.svg:1: an SVG file's XML declaration must be"),
		file("an SVG in XML 1.1", "how-to/img/bad.svg", "<?xml version=\"1.1\"?>\n"+testSVG,
			"how-to/img/bad.svg:1: an SVG file's XML declaration must be"),
		file("an SVG whose declaration is not first", "how-to/img/bad.svg", "\n<?xml version=\"1.0\" encoding=\"ISO-2022-JP\"?>\n"+testSVG,
			"how-to/img/bad.svg:2: an SVG file must not hold a processing instruction"),
		file("an SVG with a byte-order mark", "how-to/img/bad.svg", "\xef\xbb\xbf"+testSVG, "how-to/img/bad.svg:1: an SVG file must be UTF-8 text with no byte-order mark"),
		svg("an SVG with a DEL", "<rect/>\x7f", "an SVG file must not hold a control character"),
		svgAt("an SVG with a form feed", "<rect/>\n\x0c", 3, "an SVG file must not hold a control character"),
		svg("an SVG with a style sheet instruction", `<?xml-stylesheet href="#a"?>`, "an SVG file must not hold a processing instruction"),

		// An SVG file holds only the elements and attributes of the list, in the SVG namespace.
		svg("an SVG that animates a link", `<set attributeName="href" to="https://example.net/"/>`, `an SVG file must not hold the element "set"`),
		svg("an SVG that animates a link, xlink", `<animate attributeName="xlink:href" values="https://example.net/"/>`, `an SVG file must not hold the element "animate"`),
		svg("an SVG with an embed", `<embed src="a.png"/>`, `an SVG file must not hold the element "embed"`),
		svg("an SVG with an image", `<image width="1" height="1"/>`, `an SVG file must not hold the element "image"`),
		svg("an SVG with an XHTML frame", `<h:iframe xmlns:h="http://www.w3.org/1999/xhtml" src="https://example.net/"/>`, `the element "iframe" is not in the SVG namespace`),
		svg("an SVG with an XHTML frame that holds a document", `<h:iframe xmlns:h="http://www.w3.org/1999/xhtml" srcdoc="&lt;script&gt;alert(1)&lt;/script&gt;"/>`,
			`the element "iframe" is not in the SVG namespace`),
		svg("an SVG with an XHTML picture", `<h:img xmlns:h="http://www.w3.org/1999/xhtml" src="https://example.net/a.png"/>`, `the element "img" is not in the SVG namespace`),
		svg("an SVG with an XHTML refresh", `<h:meta xmlns:h="http://www.w3.org/1999/xhtml" http-equiv="refresh" content="0;https://example.net/"/>`,
			`the element "meta" is not in the SVG namespace`),
		svg("an SVG with an XHTML default namespace", `<g xmlns="http://www.w3.org/1999/xhtml"><img src="a.png"/></g>`, `the element "g" is not in the SVG namespace`),
		svg("an SVG with a prefix that is not bound", `<x:rect/>`, `the element "rect" is not in the SVG namespace`),
		file("an SVG with no namespace", "how-to/img/bad.svg", "<svg viewBox=\"0 0 1 1\"/>\n", `how-to/img/bad.svg:1: the element "svg" is not in the SVG namespace`),
		svg("an SVG with an attribute off the list", `<rect data-x="1"/>`, `an SVG file must not hold the attribute "data-x"`),
		svg("an SVG with an attribute off the list, xlink", `<use xmlns:xlink="http://www.w3.org/1999/xlink" xlink:show="new"/>`, `an SVG file must not hold the attribute "xlink:show"`),
		svg("an SVG with a base", `<g xml:base="https://example.net/"/>`, `an SVG file must not hold the attribute "xml:base"`),
		svg("an SVG that binds another prefix", `<g xmlns:h="http://www.w3.org/1999/xhtml"/>`, `an SVG file must not hold the attribute "xmlns:h"`),
		svg("an SVG with an attribute in another namespace", `<rect x:src="a.png"/>`, `the attribute "src" of an SVG file is in a namespace the site does not allow`),
		svg("an SVG whose xlink prefix is another namespace", `<use xmlns:xlink="http://www.w3.org/1999/xhtml" xlink:href="#a"/>`,
			`the attribute "href" of an SVG file is in a namespace the site does not allow`),
		svgAt("an SVG with a bad attribute on a later element", "<g>\n<rect\n width=\"1\"\n data-x=\"1\"/>\n</g>", 3, `an SVG file must not hold the attribute "data-x"`),

		// The CSS of an SVG file: no escape, and no word split by a comment or a CDATA section.
		svg("an SVG with a CSS escape in a url", "<style>rect{fill:\\75rl(a.png)}</style>", "an SVG file must not hold a backslash"),
		svg("an SVG with a CSS escape in an import", "<style>@\\69mport 'a.css';</style>", "an SVG file must not hold a backslash"),
		svg("an SVG with a CSS escape in an attribute", "<rect style=\"fill:\\75rl(a.png)\"/>", "an SVG file must not hold a backslash"),
		svg("an SVG with an image set", `<style>rect{fill:image-set("https://example.net/a.png" 1x)}</style>`, "an SVG file may only link inside itself"),
		svg("an SVG with a src function", `<style>rect{background:src("https://example.net/a.png")}</style>`, "an SVG file may only link inside itself"),
		svg("an SVG with an image function", `<style>rect{background:image("https://example.net/a.png")}</style>`, "an SVG file may only link inside itself"),
		svg("an SVG with an image function and a direction", `<style>rect{background:image(ltr 'a.png')}</style>`, "an SVG file may only link inside itself"),
		svg("an SVG with a src function in an attribute", `<rect style="fill:SRC( a.png )"/>`, "an SVG file may only link inside itself"),
		svg("an SVG with an image function in an attribute", `<rect fill="Image('a.png')"/>`, "an SVG file may only link inside itself"),
		svg("an SVG with a src function split by a comment", `<style>rect{fill:sr<!-- -->c(a.png)}</style>`, "an SVG file may only link inside itself"),
		svg("an SVG with an image function split by a CDATA section", `<style>rect{fill:ima<![CDATA[ge("a.png")]]>}</style>`, "an SVG file may only link inside itself"),
		svg("an SVG with an import split by a CDATA section", `<style>@imp<![CDATA[ort "a.css";]]></style>`, "an SVG file may only link inside itself"),
		svg("an SVG with an import split by a comment", `<style>@imp<!-- -->ort "a.css";</style>`, "an SVG file may only link inside itself"),
		svg("an SVG with a url split by a comment", `<style>rect{fill:ur<!-- -->l(a.png)}</style>`, "an SVG file may only link inside itself"),
		svgAt("an SVG with a url split over a later style", "<style>rect{fill:red}</style>\n<style>\nrect{fill:ur<!--\n-->l(a.png)}</style>", 3, "an SVG file may only link inside itself"),
		svg("an SVG with an element in its style", `<style>rect{}<g/></style>`, "a style element of an SVG file holds text only"),

		// An SVG file is one well-formed svg element. Go's XML reader lets an attribute repeat and two
		// attributes touch; a browser shows a parse error in place of such a picture.
		svg("an SVG with an attribute twice", `<rect x="1" x="2"/>`, `an SVG file must not hold the attribute "x" twice on one element`),
		svg("an SVG with an attribute twice, far apart", `<rect width="1" height="1" fill="none" width="1"/>`, `an SVG file must not hold the attribute "width" twice on one element`),
		svg("an SVG with an xlink attribute twice", `<use xmlns:xlink="http://www.w3.org/1999/xlink" xlink:href="#a" xlink:href="#a"/>`,
			`an SVG file must not hold the attribute "xlink:href" twice on one element`),
		file("an SVG with its namespace twice", "how-to/img/bad.svg", "<svg xmlns=\"http://www.w3.org/2000/svg\" xmlns=\"http://www.w3.org/2000/svg\"/>\n",
			`how-to/img/bad.svg:1: an SVG file must not hold the attribute "xmlns" twice on one element`),
		svgAt("an SVG with an attribute twice on a later element", "<g>\n<rect id=\"a\"/>\n<rect\n id=\"b\"\n id=\"c\"/>\n</g>", 4,
			`an SVG file must not hold the attribute "id" twice on one element`),
		svg("an SVG with two attributes that touch", `<rect x="1"y="2"/>`, "white space must separate the attributes of an SVG element"),
		svg("an SVG with two attributes that touch, single quotes", `<rect x='1'y='2'/>`, "white space must separate the attributes of an SVG element"),
		svg("an SVG with attributes that touch after a quoted quote", `<rect aria-label="it's" x='1'y="2"/>`, "white space must separate the attributes of an SVG element"),
		svg("an SVG with attributes that touch after a spaced one", `<rect x = "1"y = "2"/>`, "white space must separate the attributes of an SVG element"),
		svgAt("an SVG with attributes that touch on a later line", "<g>\n<rect\n x=\"1\"\n y=\"2\"width=\"3\"/>\n</g>", 3, "white space must separate the attributes of an SVG element"),
		svg("an SVG whose xlink prefix is the XML namespace", `<rect xmlns:xlink="http://www.w3.org/XML/1998/namespace"/>`, `an SVG file may bind the prefix xlink to "http://www.w3.org/1999/xlink" only`),
		svg("an SVG whose xlink prefix is the namespace of xmlns", `<g xmlns:xlink="http://www.w3.org/2000/xmlns/"/>`, `an SVG file may bind the prefix xlink to "http://www.w3.org/1999/xlink" only`),
		svg("an SVG that unbinds its xlink prefix", `<use xmlns:xlink="" href="#a"/>`, `an SVG file may bind the prefix xlink to "http://www.w3.org/1999/xlink" only`),
		file("an SVG whose root binds xlink to another namespace", "how-to/img/bad.svg", "<svg xmlns=\"http://www.w3.org/2000/svg\" xmlns:xlink=\"http://www.w3.org/1999/xhtml\"/>\n",
			`how-to/img/bad.svg:1: an SVG file may bind the prefix xlink to "http://www.w3.org/1999/xlink" only`),
		svg("an SVG with U+FFFE in a comment", "<!-- \ufffe -->", "an SVG file must not hold U+FFFE or U+FFFF"),
		svgAt("an SVG with U+FFFF in a comment", "<rect/>\n<!--\n\uffff-->", 4, "an SVG file must not hold U+FFFE or U+FFFF"),
		file("an SVG with a line separator after it", "how-to/img/bad.svg", testSVG+"\u2028\n", "how-to/img/bad.svg:1: an SVG file is one svg element"),
		file("an SVG with a next-line character after it", "how-to/img/bad.svg", "<!-- a -->\n"+testSVG+"\u0085", "how-to/img/bad.svg:2: an SVG file is one svg element"),
		file("an SVG with a wide space before it", "how-to/img/bad.svg", "\u3000"+testSVG, "how-to/img/bad.svg:1: an SVG file is one svg element"),
		file("an SVG with a no-break space before it", "how-to/img/bad.svg", "<?xml version=\"1.0\"?>\n\u00a0\n"+testSVG, "how-to/img/bad.svg:1: an SVG file is one svg element"),
		file("an SVG whose root has attributes that touch", "how-to/img/bad.svg", "<svg xmlns=\"http://www.w3.org/2000/svg\"viewBox=\"0 0 1 1\"/>\n",
			"how-to/img/bad.svg:1: white space must separate the attributes of an SVG element"),
		svgAt("an SVG that is not well formed", "<g>", 3, "an SVG file must be well-formed XML"),
		svg("an SVG with a bare attribute", "<rect width=1/>", "an SVG file must be well-formed XML"),
		svg("an SVG with an unknown entity", "<text>&nbsp;</text>", "an SVG file must be well-formed XML"),
		file("an SVG that is cut short", "how-to/img/bad.svg", "<svg xmlns=\"http://www.w3.org/2000/svg\">\n<g>\n", "how-to/img/bad.svg:3: an SVG file must be well-formed XML"),
		file("an SVG with a DOCTYPE", "how-to/img/bad.svg", "<!DOCTYPE svg PUBLIC \"-//W3C//DTD SVG 1.1//EN\" \"a.dtd\">\n"+testSVG,
			"how-to/img/bad.svg:1: an SVG file must not hold a DOCTYPE or another declaration"),
		file("an SVG whose root is no svg", "how-to/img/bad.svg", "<g xmlns=\"http://www.w3.org/2000/svg\"/>\n", "how-to/img/bad.svg:1: an SVG file is one svg element"),
		file("an SVG with two roots", "how-to/img/bad.svg", testSVG+testSVG, "how-to/img/bad.svg:2: an SVG file is one svg element"),
		file("an SVG with text after it", "how-to/img/bad.svg", testSVG+"text\n", "how-to/img/bad.svg:1: an SVG file is one svg element"),
		file("an SVG with text before it", "how-to/img/bad.svg", "text\n"+testSVG, "how-to/img/bad.svg:1: an SVG file is one svg element"),
		file("an empty SVG", "how-to/img/bad.svg", "", "how-to/img/bad.svg:1: an SVG file is one svg element"),
		file("an SVG that is a comment", "how-to/img/bad.svg", "<!-- nothing -->\n", "how-to/img/bad.svg:1: an SVG file is one svg element"),
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := c.src()
			for _, opt := range []Options{embedded(), pages("dev")} {
				_, err := Build(src, opt)
				require.Error(t, err)
				require.True(t, strings.HasPrefix(err.Error(), "docsite: "), err.Error())
				require.Contains(t, err.Error(), "docsite: "+c.want)
			}
			// The same from a directory: the error names the page, never where the directory is.
			disk, dir := onDisk(t, src)
			_, err := Build(disk, embedded())
			require.Error(t, err)
			require.Contains(t, err.Error(), "docsite: "+c.want)
			require.NotContains(t, err.Error(), dir)
			require.NotContains(t, err.Error(), filepath.Base(dir))
			require.NotContains(t, err.Error(), os.TempDir())
		})
	}

	// Without the faults the fixture builds, from memory and from a directory.
	disk, dir := onDisk(t, testSource())
	build(t, disk, embedded())

	// A link of the file system is no file of the site, whatever it points at.
	if err := os.Symlink(filepath.Join(dir, "how-to", "y.md"), filepath.Join(dir, "how-to", "z.md")); err != nil {
		t.Skipf("no symbolic links here: %v", err)
	}
	_, err := Build(disk, embedded())
	require.EqualError(t, err, "docsite: how-to/z.md:1: only regular files belong to the site")
}

// navLinks are the hrefs of the site navigation of page, in order.
func navLinks(t *testing.T, page string) []string {
	t.Helper()
	return links(between(t, page, `<nav class="sitenav"`, "</nav>"))
}

func TestBuildNav(t *testing.T) {
	src := testSource()
	src["how-to/b.md"] = md("title: Zeta\ndescription: D.\ntype: how-to\nweight: 5", "\nText.\n")
	src["how-to/c.md"] = md("title: Alpha\ndescription: D.\ntype: how-to\nweight: 5", "\nText.\n")
	src["how-to/d.md"] = md("title: First\ndescription: D.\ntype: how-to\nweight: -1", "\nText.\n")
	// A section with the weight of how-to: the title decides.
	src["concepts/_index.md"] = md("title: Concepts\ndescription: D.\ntype: landing\nweight: 30", "\nText.\n")
	src["concepts/a.md"] = md("title: An idea\ndescription: D.\ntype: concept", "\nSee [the config](../reference/config.md).\n")
	site := build(t, src, embedded())

	home := read(t, site, "index.html")
	require.Equal(t, []string{
		"./",
		"concepts/", "concepts/a/",
		"how-to/", "how-to/d/", "how-to/x/", "how-to/y/", "how-to/c/", "how-to/b/",
		"reference/", "reference/config/",
		"releases/", "releases/unreleased/", "releases/v2.0.0/", "releases/v2.1.0/",
	}, navLinks(t, home))
	// The same pages from a page two levels down.
	require.Equal(t, []string{
		"../../",
		"../../concepts/", "../../concepts/a/",
		"../", "../d/", "./", "../y/", "../c/", "../b/",
		"../../reference/", "../../reference/config/",
		"../../releases/", "../../releases/unreleased/", "../../releases/v2.0.0/", "../../releases/v2.1.0/",
	}, navLinks(t, read(t, site, "how-to/x/index.html")))

	nav := between(t, home, `<nav class="sitenav"`, "</nav>")
	require.Contains(t, nav, `<summary>How-to guides</summary>`)
	// A stub page is flagged; a written one is not.
	require.Contains(t, nav, `<a href="how-to/y/">Do Y <span class="tag">stub</span></a>`)
	require.Contains(t, nav, `<a href="how-to/x/">Do X</a>`)
	require.Equal(t, 1, strings.Count(nav, `class="tag"`))
	// The current page is marked, and its section is open.
	require.Contains(t, nav, `<a href="./" aria-current="page">`)
	require.NotContains(t, nav, "<details open>")
	xNav := between(t, read(t, site, "how-to/x/index.html"), `<nav class="sitenav"`, "</nav>")
	require.Contains(t, xNav, `<a href="./" aria-current="page">Do X</a>`)
	require.Equal(t, 1, strings.Count(xNav, "aria-current"))
	require.Equal(t, 1, strings.Count(xNav, "<details open>"))
	require.Contains(t, xNav, "<details open>\n<summary>How-to guides</summary>")

	// The stub banner is in the page, and only there.
	require.Contains(t, mainOf(t, read(t, site, "how-to/y/index.html")), `<p class="stub">`)
	require.NotContains(t, read(t, site, "how-to/x/index.html"), `<p class="stub">`)

	// A section page lists its pages in the same order, with their descriptions.
	section := mainOf(t, read(t, site, "how-to/index.html"))
	require.Equal(t, []string{"d/", "x/", "y/", "c/", "b/"}, links(between(t, section, `<ul class="pages">`, "</ul>")))
	require.Contains(t, section, `<a href="y/">Do Y <span class="tag">stub</span></a>`)
	require.Contains(t, section, "Does X.")
	require.NotContains(t, mainOf(t, home), `<ul class="pages">`)

	// Previous and next follow the navigation.
	pager := func(name string) []string {
		return links(between(t, read(t, site, name), `<nav class="pager"`, "</nav>"))
	}
	require.Equal(t, []string{"concepts/"}, pager("index.html"))
	require.Equal(t, []string{"../d/", "../y/"}, pager("how-to/x/index.html"))
	require.Equal(t, []string{"../concepts/a/", "d/"}, pager("how-to/index.html"))
	require.Equal(t, []string{"../v2.0.0/"}, pager("releases/v2.1.0/index.html"))

	// The sitemap lists every page once.
	sitemap := mainOf(t, read(t, site, "sitemap/index.html"))
	require.Equal(t, []string{
		"../",
		"../concepts/", "../concepts/a/",
		"../how-to/", "../how-to/d/", "../how-to/x/", "../how-to/y/", "../how-to/c/", "../how-to/b/",
		"../reference/", "../reference/config/",
		"../releases/", "../releases/unreleased/", "../releases/v2.0.0/", "../releases/v2.1.0/",
	}, links(sitemap))

	// The right-hand list holds the page's ## and ### headings.
	toc := between(t, read(t, site, "how-to/x/index.html"), `<aside class="toc"`, "</aside>")
	require.Equal(t, []string{"#b", "#deeper"}, links(toc))
	require.NotContains(t, read(t, site, "how-to/y/index.html"), `<aside class="toc"`)
}

func TestBuildNoRemoteResources(t *testing.T) {
	onRE := regexp.MustCompile(`^on`)
	for _, c := range []struct {
		name string
		src  fs.FS
		opt  Options
	}{
		{"the docs, embedded", docs.Source(), Options{Mode: ModeEmbedded, Extra: testExtra}},
		{"the docs, pages", docs.Source(), Options{Mode: ModePages, Extra: testExtra}},
		{"the fixture, embedded", testSource(), embedded()},
		{"the fixture, pages", testSource(), pages("v2.1.0")},
	} {
		t.Run(c.name, func(t *testing.T) {
			site := build(t, c.src, c.opt)
			names := htmlNames(t, site)
			require.NotEmpty(t, names)
			for _, name := range names {
				page := read(t, site, name)
				require.NotContains(t, strings.ToLower(page), "<style", name)
				scripts := 0
				for _, a := range attrs(page) {
					require.NotEqual(t, "style", a.name, "%s: a style attribute on <%s>", name, a.tag)
					require.False(t, onRE.MatchString(a.name), "%s: %s on <%s>", name, a.name, a.tag)
					if a.tag == "script" && a.name == "src" {
						scripts++
					}
					resource := (a.tag == "script" || a.tag == "link" || a.tag == "img") && (a.name == "src" || a.name == "href") ||
						a.name == "srcset"
					if !resource {
						continue
					}
					require.NotEmpty(t, a.value, "%s: <%s>", name, a.tag)
					require.NotContains(t, a.value, ":", "%s: <%s> %s has a scheme", name, a.tag, a.value)
					require.False(t, strings.HasPrefix(a.value, "//"), "%s: <%s> %s", name, a.tag, a.value)
					require.NotContains(t, a.value, `\`, "%s: <%s> %s", name, a.tag, a.value)
					if name == "404.html" {
						require.True(t, strings.HasPrefix(a.value, EmbeddedRoot), "%s: <%s> %s", name, a.tag, a.value)
						continue
					}
					require.False(t, strings.HasPrefix(a.value, "/"), "%s: <%s> %s is not relative", name, a.tag, a.value)
				}
				// Every script element names a file: none is inline.
				require.Equal(t, strings.Count(strings.ToLower(page), "<script"), scripts, name)
			}
		})
	}
}

func TestBuildVersionMenu(t *testing.T) {
	menuOf := func(page string) string { return between(t, page, `<details class="versions">`, "</details>") }

	t.Run("embedded", func(t *testing.T) {
		const version = "v9.8.7-test"
		opt := embedded()
		opt.Version = version
		site := build(t, testSource(), opt)
		for _, name := range fileNames(t, site) {
			require.NotContains(t, read(t, site, name), version, name)
			require.NotContains(t, read(t, site, name), "9.8.7", name)
		}
		for _, name := range []string{"index.html", "how-to/x/index.html", "404.html", "search/index.html"} {
			page := read(t, site, name)
			menu := menuOf(page)
			require.Contains(t, menu, "<summary>This server</summary>", name)
			require.Equal(t, []string{
				DefaultPagesURL + "v2.1.0/", DefaultPagesURL + "v2.0.0/", DefaultPagesURL + "dev/", DefaultPagesURL,
			}, links(menu), name)
			require.NotContains(t, menu, "aria-current")
			require.NotContains(t, page, `class="banner"`, name)
			require.Contains(t, between(t, page, "<footer", "</footer>"), "This server", name)
			// The policy is the server's header, not a tag.
			require.NotContains(t, page, "http-equiv", name)
		}
		require.Contains(t, menuOf(read(t, site, "index.html")), `<a href="`+DefaultPagesURL+`v2.0.0/">v2.0.0</a>`)
		require.Contains(t, menuOf(read(t, site, "index.html")), `<a href="`+DefaultPagesURL+`">All versions</a>`)

		// Another published address, with or without its slash.
		for _, u := range []string{"https://docs.example.net/os", "https://docs.example.net/os/"} {
			opt.PagesURL = u
			site = build(t, testSource(), opt)
			require.Equal(t, []string{
				"https://docs.example.net/os/v2.1.0/", "https://docs.example.net/os/v2.0.0/",
				"https://docs.example.net/os/dev/", "https://docs.example.net/os/",
			}, links(menuOf(read(t, site, "404.html"))))
		}
	})

	t.Run("pages, a release", func(t *testing.T) {
		site := build(t, testSource(), pages("v2.0.0"))
		home := read(t, site, "index.html")
		require.Contains(t, menuOf(home), "<summary>v2.0.0</summary>")
		require.Equal(t, []string{"../v2.1.0/", "../v2.0.0/", "../dev/", "../"}, links(menuOf(home)))
		require.Contains(t, menuOf(home), `<a href="../v2.0.0/" aria-current="true">v2.0.0</a>`)
		require.Equal(t, 1, strings.Count(menuOf(home), "aria-current"))
		deep := read(t, site, "how-to/x/index.html")
		require.Equal(t, []string{"../../../v2.1.0/", "../../../v2.0.0/", "../../../dev/", "../../../"}, links(menuOf(deep)))
		for _, name := range htmlNames(t, site) {
			page := read(t, site, name)
			require.NotContains(t, page, `class="banner"`, name)
			require.NotContains(t, page, "This server", name)
			require.Contains(t, between(t, page, "<footer", "</footer>"), "v2.0.0", name)
			// Pages cannot set a header, so the policy is a tag, the first after the charset.
			require.Contains(t, html.UnescapeString(page),
				"<meta charset=\"utf-8\">\n<meta http-equiv=\"Content-Security-Policy\" content=\""+MetaCSP+"\">", name)
		}
	})

	t.Run("pages, dev", func(t *testing.T) {
		for _, version := range []string{"dev", "", "main"} {
			label := version
			if label == "" {
				label = "dev"
			}
			site := build(t, testSource(), pages(version))
			for _, name := range htmlNames(t, site) {
				page := read(t, site, name)
				header := between(t, page, "<header", "</header>")
				require.Contains(t, menuOf(page), "<summary>"+label+"</summary>", name)
				require.Contains(t, header, `<p class="banner">`, name)
				require.Contains(t, header, "unreleased development docs", name)
				// C13: the banner is in the header, never in the page's content.
				require.NotContains(t, mainOf(t, page), "banner", name)
				require.Contains(t, between(t, page, "<footer", "</footer>"), label, name)
			}
			home := read(t, site, "index.html")
			require.Equal(t, []string{"../v2.1.0/", "../v2.0.0/", "../dev/", "../"}, links(menuOf(home)))
			require.Equal(t, version != "main", strings.Contains(menuOf(home), `<a href="../dev/" aria-current="true">dev</a>`))
		}
	})

	t.Run("no release yet", func(t *testing.T) {
		src := testSource()
		delete(src, "releases/v2.0.0.md")
		delete(src, "releases/v2.1.0.md")
		site := build(t, src, pages("dev"))
		require.Equal(t, []string{"../dev/", "../"}, links(menuOf(read(t, site, "index.html"))))
		site = build(t, src, embedded())
		require.Equal(t, []string{DefaultPagesURL + "dev/", DefaultPagesURL}, links(menuOf(read(t, site, "index.html"))))
	})

	t.Run("newest first", func(t *testing.T) {
		src := testSource()
		for _, v := range []string{"v2.10.0", "v2.9.3", "v10.0.0", "v2.1.0-rc.1", "v2.1.0-rc.10", "v2.1.0-rc.2", "v2.1.0-alpha", "v2.1.0-1"} {
			src["releases/"+v+".md"] = md("title: "+v+"\ndescription: D.\ntype: release\nversion: "+v+"\ndate: 2027-02-01", "\nText.\n")
		}
		site := build(t, src, pages("dev"))
		require.Equal(t, []string{
			"../v10.0.0/", "../v2.10.0/", "../v2.9.3/", "../v2.1.0/", "../v2.1.0-rc.10/", "../v2.1.0-rc.2/", "../v2.1.0-rc.1/",
			"../v2.1.0-alpha/", "../v2.1.0-1/", "../v2.0.0/", "../dev/", "../",
		}, links(menuOf(read(t, site, "index.html"))))
	})
}

func TestSiteJSSafe(t *testing.T) {
	site := build(t, testSource(), embedded())
	var built string
	for _, name := range fileNames(t, site) {
		if strings.HasSuffix(name, ".js") {
			built = read(t, site, name)
		}
	}
	require.NotEmpty(t, built)
	require.Equal(t, string(siteJS), built)
	for _, banned := range []string{"innerHTML", "outerHTML", "insertAdjacentHTML", "eval(", "Function(", "document.write"} {
		require.NotContains(t, built, banned)
	}
	// The style sheet loads nothing either.
	for _, banned := range []string{"@import", "url(", "http:", "https:", "@font-face"} {
		require.NotContains(t, string(siteCSS), banned)
	}
	require.Contains(t, string(siteCSS), "prefers-color-scheme: dark")
}

func TestBuildModesSameContent(t *testing.T) {
	for _, c := range []struct {
		name string
		src  fs.FS
	}{{"the fixture", testSource()}, {"the docs", docs.Source()}} {
		t.Run(c.name, func(t *testing.T) {
			emb := build(t, c.src, Options{Mode: ModeEmbedded, Extra: testExtra})
			pub := build(t, c.src, Options{Mode: ModePages, Extra: testExtra})
			embNames := slices.DeleteFunc(fileNames(t, emb), func(n string) bool { return n == "404.html" })
			require.Equal(t, embNames, fileNames(t, pub))
			require.Contains(t, fileNames(t, emb), "404.html")
			for _, name := range embNames {
				a, b := read(t, emb, name), read(t, pub, name)
				if !strings.HasSuffix(name, ".html") {
					require.Equal(t, a, b, name)
					continue
				}
				require.Equal(t, mainOf(t, a), mainOf(t, b), name)
				require.NotEqual(t, a, b, name) // the menu, the footer and the policy differ
			}
		})
	}
}

func TestBuildDeterministic(t *testing.T) {
	for _, opt := range []Options{embedded(), pages("v2.1.0"), {Mode: ModePages, Extra: testExtra}} {
		for _, src := range []fs.FS{testSource(), docs.Source()} {
			if src == fs.FS(docs.Source()) && opt.Version != "" {
				continue // the docs have no release page yet
			}
			a, b := build(t, src, opt), build(t, src, opt)
			names := fileNames(t, a)
			require.Equal(t, names, fileNames(t, b))
			for _, name := range names {
				require.Equal(t, read(t, a, name), read(t, b, name), name)
			}
			require.Equal(t, a.Size(), b.Size())
		}
	}
}

// indexEntry is one page of search-index.json.
type indexEntry struct {
	Title    string   `json:"title"`
	URL      string   `json:"url"`
	Section  string   `json:"section"`
	Headings []string `json:"headings"`
	Text     string   `json:"text"`
}

func TestBuildSearchIndex(t *testing.T) {
	src := testSource()
	long := strings.Repeat("é", 12000) + " " + strings.Repeat("ü", 12000)
	src["reference/long.md"] = md("title: Long\ndescription: D.\ntype: reference", "\n"+long+"\n")
	for _, opt := range []Options{embedded(), pages("dev")} {
		site := build(t, src, opt)
		raw := read(t, site, "search-index.json")
		var entries []indexEntry
		dec := json.NewDecoder(strings.NewReader(raw))
		dec.DisallowUnknownFields()
		require.NoError(t, dec.Decode(&entries))

		// One entry per page, by its URL relative to the root.
		urls, want := make([]string, 0, len(entries)), make([]string, 0, len(src))
		byURL := map[string]indexEntry{}
		for _, e := range entries {
			urls = append(urls, e.URL)
			byURL[e.URL] = e
			require.False(t, strings.HasPrefix(e.URL, "/"), e.URL)
			require.False(t, strings.HasPrefix(e.URL, "."), e.URL)
			require.NotContains(t, e.URL, ":")
			require.NotEmpty(t, e.Title)
			require.LessOrEqual(t, utf8.RuneCountInString(e.Text), 20000, e.URL)
			require.True(t, utf8.ValidString(e.Text), e.URL)
		}
		for name := range src {
			if !strings.HasSuffix(name, ".md") {
				continue
			}
			u := strings.TrimSuffix(name, ".md") + "/"
			u = strings.TrimSuffix(u, "_index/")
			if name == "index.md" {
				u = ""
			}
			want = append(want, u)
		}
		slices.Sort(urls)
		slices.Sort(want)
		require.Equal(t, want, urls)
		for _, u := range urls {
			if u != "" {
				read(t, site, u+"index.html")
			}
		}

		require.Equal(t, indexEntry{
			Title: "Config file", URL: "reference/config/", Section: "Reference",
			Headings: []string{"A", "server.api.docs"}, Text: "A\nText about keys.\nserver.api.docs\nAn entry.\n",
		}, byURL["reference/config/"])
		require.Equal(t, "Home page", byURL[""].Title)
		require.Empty(t, byURL[""].Section)
		require.Equal(t, []string{}, byURL[""].Headings)
		require.Equal(t, "How-to guides", byURL["how-to/"].Section)
		require.Equal(t, []string{"B", "Deeper", "Deepest"}, byURL["how-to/x/"].Headings)

		// The text is cut at 20000 characters, between two of them.
		text := byURL["reference/long/"].Text
		require.Equal(t, 20000, utf8.RuneCountInString(text))
		require.True(t, strings.HasPrefix(long, text))

		// The search page names the index and the root for the script, and says what to do without one.
		search := read(t, site, "search/index.html")
		main := mainOf(t, search)
		require.Contains(t, main, `data-index="../search-index.json"`)
		require.Contains(t, main, `data-root="../"`)
		require.Contains(t, main, `<form class="search" action="./" method="get"`)
		require.Contains(t, between(t, main, "<noscript>", "</noscript>"), `<a href="../sitemap/">`)
		require.Regexp(t, `<script src="\.\./assets/site\.[0-9a-f]{8}\.js" defer></script>`, search)
		require.NotContains(t, search, "Edit this page")
	}
}

func TestBuildPagesNeedsReleaseNotes(t *testing.T) {
	_, err := Build(testSource(), pages("v9.9.9"))
	require.EqualError(t, err, "docsite: releases/v9.9.9.md:1: the version v9.9.9 has no release page")
	_, err = Build(testSource(), pages("v2.1.0-rc.1"))
	require.EqualError(t, err, "docsite: releases/v2.1.0-rc.1.md:1: the version v2.1.0-rc.1 has no release page")
	for _, version := range []string{"dev", "", "v2.0.0", "v2.1.0"} {
		build(t, testSource(), pages(version))
	}
	// The embedded site has no version, so it asks for no page.
	opt := embedded()
	opt.Version = "v9.9.9"
	build(t, testSource(), opt)
}

func TestBuildEditLinks(t *testing.T) {
	src := testSource()
	src["reference/api.md"] = md("title: API\ndescription: D.\ntype: reference\nedit: https://example.net/src/openapi.json", "\nGenerated.\n")
	editRE := regexp.MustCompile(`<a class="edit" href="([^"]*)">Edit this page</a>`)
	edit := func(site *Site, name string) []string {
		found := editRE.FindAllStringSubmatch(read(t, site, name), -1)
		out := make([]string, 0, len(found))
		for _, a := range found {
			out = append(out, html.UnescapeString(a[1]))
		}
		return out
	}
	for _, opt := range []Options{embedded(), pages("dev")} {
		site := build(t, src, opt)
		require.Equal(t, []string{DefaultEditURL + "how-to/x.md"}, edit(site, "how-to/x/index.html"))
		require.Equal(t, "https://github.com/ntt0601zcoder/open-streamer/edit/main/docs/how-to/_index.md", edit(site, "how-to/index.html")[0])
		require.Equal(t, []string{DefaultEditURL + "index.md"}, edit(site, "index.html"))
		require.Equal(t, []string{DefaultEditURL + "releases/v2.0.0.md"}, edit(site, "releases/v2.0.0/index.html"))
		// The front matter's address wins.
		require.Equal(t, []string{"https://example.net/src/openapi.json"}, edit(site, "reference/api/index.html"))
		// The link is part of the page's content.
		require.Contains(t, mainOf(t, read(t, site, "how-to/x/index.html")), "Edit this page")
		for _, name := range []string{"search/index.html", "sitemap/index.html"} {
			require.Empty(t, edit(site, name), name)
		}

		for _, u := range []string{"https://example.net/edit", "https://example.net/edit/"} {
			opt.EditURL = u
			other := build(t, src, opt)
			require.Equal(t, []string{"https://example.net/edit/how-to/x.md"}, edit(other, "how-to/x/index.html"))
			require.Equal(t, []string{"https://example.net/src/openapi.json"}, edit(other, "reference/api/index.html"))
		}
	}
}

func TestBuildTheDocs(t *testing.T) {
	var sources []string
	require.NoError(t, fs.WalkDir(docs.Source(), ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(name, ".md") {
			sources = append(sources, name)
		}
		return err
	}))
	require.Greater(t, len(sources), 60)
	for _, opt := range []Options{
		{Mode: ModeEmbedded, Extra: testExtra},
		{Mode: ModePages, Extra: testExtra},
		{Mode: ModePages, Version: "dev", Extra: testExtra},
	} {
		site, err := Build(docs.Source(), opt)
		require.NoError(t, err)
		require.Less(t, site.Size(), int64(MaxSize))
		require.Less(t, site.Size(), int64(16<<20))
		require.Greater(t, site.Size(), int64(100<<10))
		t.Logf("%s: %d files, %d bytes", opt.Mode, len(fileNames(t, site)), site.Size())
		// Every page of the sources is a page of the site.
		for _, name := range sources {
			out := strings.TrimSuffix(name, ".md") + "/index.html"
			switch {
			case name == "index.md":
				out = "index.html"
			case strings.HasSuffix(name, "/_index.md"):
				out = strings.TrimSuffix(name, "_index.md") + "index.html"
			}
			require.Contains(t, read(t, site, out), "<main", out)
		}
		require.NoError(t, fstest.TestFS(site, "index.html", "search-index.json", "how-to/enable-tls/index.html"))
	}
}

// --- Beyond the brief ---

func TestPolicies(t *testing.T) {
	require.Equal(t, "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; "+
		"connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'", CSP)
	require.Equal(t, CSP, MetaCSP+"; frame-ancestors 'none'")
	require.Equal(t, "/docs/", EmbeddedRoot)
	require.Equal(t, "https://ntt0601zcoder.github.io/open-streamer/", DefaultPagesURL)
	require.Equal(t, "https://github.com/ntt0601zcoder/open-streamer/edit/main/docs/", DefaultEditURL)
	require.Equal(t, Mode("embedded"), ModeEmbedded)
	require.Equal(t, Mode("pages"), ModePages)
	require.Equal(t, 16<<20, MaxSize)
}

func TestBuildOptions(t *testing.T) {
	for _, c := range []struct {
		name string
		opt  Options
		want string
	}{
		{"no mode", Options{}, "docsite: Options.Mode must be embedded or pages"},
		{"an unknown mode", Options{Mode: "hugo"}, "docsite: Options.Mode must be embedded or pages"},
		{"an http published address", Options{Mode: ModeEmbedded, PagesURL: "http://example.net/"}, "docsite: Options.PagesURL must be an https address"},
		{"a published address whose scheme is in upper case", Options{Mode: ModePages, PagesURL: "HTTPS://example.net/"}, "docsite: Options.PagesURL must be an https address"},
		{"a published address that is a path", Options{Mode: ModePages, PagesURL: "/srv/site/"}, "docsite: Options.PagesURL must be an https address"},
		{"a published address with a query", Options{Mode: ModePages, PagesURL: "https://example.net/?a=b"}, "docsite: Options.PagesURL must be an https address"},
		{"a published address with no host", Options{Mode: ModePages, PagesURL: "https://"}, "docsite: Options.PagesURL must be an https address"},
		{"a script edit address", Options{Mode: ModeEmbedded, EditURL: "javascript:alert(1)"}, "docsite: Options.EditURL must be an https address"},
		{"an edit address with a fragment", Options{Mode: ModeEmbedded, EditURL: "https://example.net/#a"}, "docsite: Options.EditURL must be an https address"},
		{
			"an extra file with an absolute name",
			Options{Mode: ModeEmbedded, Extra: map[string][]byte{"/srv/secret/a.json": nil}},
			"docsite: Options.Extra names a file that is not a relative path of the site",
		},
		{
			"an extra file above the site",
			Options{Mode: ModeEmbedded, Extra: map[string][]byte{"../a.json": nil}},
			"docsite: Options.Extra names a file that is not a relative path of the site",
		},
		{
			"an extra dot file",
			Options{Mode: ModeEmbedded, Extra: map[string][]byte{"reference/.a.json": nil}},
			"docsite: Options.Extra names a file that is not a relative path of the site",
		},
		{
			"an extra file with no name",
			Options{Mode: ModeEmbedded, Extra: map[string][]byte{".": nil}},
			"docsite: Options.Extra names a file that is not a relative path of the site",
		},
		{
			"an extra file that is a page",
			Options{Mode: ModeEmbedded, Extra: map[string][]byte{"how-to/x/index.html": nil}},
			"docsite: Options.Extra: how-to/x/index.html is already a file of the site",
		},
		{
			"an extra file that is a directory",
			Options{Mode: ModeEmbedded, Extra: map[string][]byte{"how-to": nil}},
			"docsite: Options.Extra: how-to is already a directory of the site",
		},
		{
			"an extra file below a file",
			Options{Mode: ModeEmbedded, Extra: map[string][]byte{"index.html/a": nil}},
			"docsite: Options.Extra: index.html is already a file of the site",
		},
		{
			"an extra file that is the 404 page",
			Options{Mode: ModeEmbedded, Extra: map[string][]byte{"404.html": nil}},
			"docsite: Options.Extra: 404.html is already a file of the site",
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.opt.Extra != nil {
				c.opt.Extra["reference/openapi.json"] = testExtra["reference/openapi.json"]
			}
			_, err := Build(testSource(), c.opt)
			require.EqualError(t, err, c.want)
			require.NotContains(t, err.Error(), "secret")
		})
	}

	// The caller's bytes are copied: changing them later does not change the site.
	data := []byte("before")
	site := build(t, testSource(), Options{Mode: ModePages, Extra: map[string][]byte{
		"reference/a.txt": data, "reference/openapi.json": nil,
	}})
	copy(data, "after!")
	require.Equal(t, "before", read(t, site, "reference/a.txt"))
	// Pages has no 404 page of its own, so the name is free there.
	build(t, testSource(), Options{Mode: ModePages, Extra: map[string][]byte{"404.html": nil, "reference/openapi.json": nil}})
}

func TestBuildSizeCap(t *testing.T) {
	big := make([]byte, MaxSize)
	_, err := Build(testSource(), Options{Mode: ModeEmbedded, Extra: map[string][]byte{
		"reference/big.bin": big, "reference/openapi.json": nil,
	}})
	require.EqualError(t, err, "docsite: the built site is over 16 MiB")
}

func TestBuildNameClash(t *testing.T) {
	// A page named like a directory of images: both fit, since the page is how-to/img/index.html.
	src := testSource()
	src["how-to/img.md"] = md("title: Images\ndescription: D.\ntype: how-to", "\nText.\n")
	site := build(t, src, embedded())
	require.Contains(t, fileNames(t, site), "how-to/img/index.html")
	require.Contains(t, fileNames(t, site), "how-to/img/a.svg")

	// An image where a page's directory is a file.
	src = testSource()
	src["how-to/x.svg"] = &fstest.MapFile{Data: []byte(testSVG)}
	build(t, src, embedded())
	src = testSource()
	src["search.png"] = &fstest.MapFile{Data: testPNG}
	build(t, src, embedded())
	src = testSource()
	src["assets/a.png"] = &fstest.MapFile{Data: testPNG}
	build(t, src, embedded())
	src = testSource()
	src["search/index.png"] = &fstest.MapFile{Data: testPNG}
	build(t, src, embedded())
}

// failFS fails to read one name, with an error that holds a host path.
type failFS struct {
	fs.FS
	name string
	dir  bool
}

var errHostPath = errors.New("open /srv/secret/host/path: input/output error")

func (f failFS) Open(name string) (fs.File, error) {
	if name == f.name && !f.dir {
		return nil, errHostPath
	}
	file, err := f.FS.Open(name)
	if err != nil || name != f.name {
		return file, err
	}
	return failDir{file}, nil
}

// failDir is a directory that cannot be listed.
type failDir struct{ fs.File }

func (failDir) ReadDir(int) ([]fs.DirEntry, error) { return nil, errHostPath }

func TestBuildReadErrors(t *testing.T) {
	for _, c := range []struct {
		fsys fs.FS
		want string
	}{
		{failFS{FS: testSource(), name: "how-to/x.md"}, "docsite: how-to/x.md:1: the file cannot be read"},
		{failFS{FS: testSource(), name: "how-to/img/a.svg"}, "docsite: how-to/img/a.svg:1: the file cannot be read"},
		{failFS{FS: testSource(), name: "how-to", dir: true}, "docsite: how-to:1: the directory cannot be read"},
		{failFS{FS: testSource(), name: ".", dir: true}, "docsite: .:1: the directory cannot be read"},
		{failFS{FS: testSource(), name: "."}, "docsite: .:1: the directory cannot be read"},
	} {
		_, err := Build(c.fsys, embedded())
		require.EqualError(t, err, c.want)
		require.NotContains(t, err.Error(), "secret")
		// The cause is kept for errors.Is, out of the text.
		require.ErrorIs(t, err, errHostPath)
	}

	// A page over the renderer's limit names its page, not a size of bytes alone.
	src := testSource()
	src["how-to/x.md"] = md("title: T\ndescription: D.\ntype: how-to", strings.Repeat("word ", 1<<20))
	_, err := Build(src, embedded())
	require.ErrorContains(t, err, "docsite: how-to/x.md:1: ")
	require.ErrorContains(t, err, "limit")

	// An empty source has no home page.
	_, err = Build(fstest.MapFS{}, embedded())
	require.EqualError(t, err, "docsite: index.md:1: the site has no home page")
}

func TestBuildCRLF(t *testing.T) {
	src := testSource()
	for name, f := range src {
		if strings.HasSuffix(name, ".md") {
			src[name] = &fstest.MapFile{Data: bytes.ReplaceAll(f.Data, []byte("\n"), []byte("\r\n"))}
		}
	}
	site := build(t, src, embedded())
	want := build(t, testSource(), embedded())
	for _, name := range htmlNames(t, want) {
		require.Equal(t, read(t, want, name), read(t, site, name), name)
	}
	// A line of a page with CRLF endings is still its line.
	bad, n := plus("how-to/x.md", "[a](missing.md)")
	bad["how-to/x.md"] = &fstest.MapFile{Data: bytes.ReplaceAll(bad["how-to/x.md"].Data, []byte("\n"), []byte("\r\n"))}
	_, err := Build(bad, embedded())
	require.EqualError(t, err, "docsite: how-to/x.md:"+strconv.Itoa(n)+": no page how-to/missing.md")
}

func TestBuildEscapes(t *testing.T) {
	src := testSource()
	src["how-to/x.md"] = md("title: 'A <b>title</b> & \"more\"'\ndescription: 'It''s <i>described</i>.'\ntype: how-to",
		"\n## A <script>alert(1)</script> heading\n\n<img src=x onerror=alert(1)>\n")
	site := build(t, src, pages("<script>alert(2)</script>"))
	page := read(t, site, "how-to/x/index.html")
	require.NotContains(t, page, "<b>")
	require.NotContains(t, page, "<i>")
	require.NotContains(t, page, "<script>alert")
	require.NotContains(t, page, "<img src=x")
	require.Contains(t, page, "<h1>A &lt;b&gt;title&lt;/b&gt; &amp; &#34;more&#34;</h1>")
	require.Contains(t, page, "&lt;script&gt;alert(2)&lt;/script&gt;")
	// The title in the navigation, the sitemap and the search index is text too.
	require.Contains(t, read(t, site, "index.html"), "A &lt;b&gt;title&lt;/b&gt;")
	require.Contains(t, read(t, site, "sitemap/index.html"), "A &lt;b&gt;title&lt;/b&gt;")
	var entries []indexEntry
	require.NoError(t, json.Unmarshal([]byte(read(t, site, "search-index.json")), &entries))
	i := slices.IndexFunc(entries, func(e indexEntry) bool { return e.URL == "how-to/x/" })
	require.Equal(t, `A <b>title</b> & "more"`, entries[i].Title)
}

func TestSiteFS(t *testing.T) {
	site := build(t, testSource(), embedded())
	names := fileNames(t, site)
	require.NoError(t, fstest.TestFS(site, names...))

	var _ fs.ReadFileFS = site
	var _ fs.ReadDirFS = site
	var _ fs.StatFS = site

	// internal/static, which serves the site, reads its files and takes no directory for one.
	served := static.New(site)
	data, ok := served.Read("how-to/x/index.html")
	require.True(t, ok)
	require.Equal(t, read(t, site, "how-to/x/index.html"), string(data))
	_, ok = served.Read("how-to/x")
	require.False(t, ok)
	_, ok = served.Read("how-to/x/nope.html")
	require.False(t, ok)

	// Size is the sum of every file.
	var sum int64
	for _, name := range names {
		st, err := fs.Stat(site, name)
		require.NoError(t, err)
		require.True(t, st.Mode().IsRegular(), name)
		require.Equal(t, fs.FileMode(0o444), st.Mode())
		require.True(t, st.ModTime().IsZero())
		require.Nil(t, st.Sys())
		sum += st.Size()
	}
	require.Equal(t, sum, site.Size())

	// A caller that changes what it read does not change the site.
	a, err := site.ReadFile("index.html")
	require.NoError(t, err)
	want := string(a)
	for i := range a {
		a[i] = 'x'
	}
	require.Equal(t, want, read(t, site, "index.html"))
	f, err := site.Open("index.html")
	require.NoError(t, err)
	got, err := io.ReadAll(f)
	require.NoError(t, err)
	require.Equal(t, want, string(got))
	n, err := f.Read(make([]byte, 1))
	require.Zero(t, n)
	require.Equal(t, io.EOF, err)
	require.NoError(t, f.Close())

	// Directories are listed, sorted, and never read as files.
	st, err := site.Stat("how-to")
	require.NoError(t, err)
	require.True(t, st.IsDir())
	require.Equal(t, "how-to", st.Name())
	require.Equal(t, fs.ModeDir|0o555, st.Mode())
	root, err := site.Stat(".")
	require.NoError(t, err)
	require.Equal(t, ".", root.Name())
	list, err := site.ReadDir("how-to")
	require.NoError(t, err)
	listed := make([]string, 0, len(list))
	for _, e := range list {
		listed = append(listed, e.Name())
		info, err := e.Info()
		require.NoError(t, err)
		require.Equal(t, e.IsDir(), info.IsDir())
		require.Equal(t, e.Type(), info.Mode().Type())
	}
	require.Equal(t, []string{"img", "index.html", "x", "y"}, listed)
	d, err := site.Open("how-to")
	require.NoError(t, err)
	_, err = d.Read(make([]byte, 1))
	require.Error(t, err)
	require.NoError(t, d.Close())
	_, err = site.ReadFile("how-to")
	require.Error(t, err)
	_, err = site.ReadDir("index.html")
	require.Error(t, err)

	for _, name := range []string{"nope.html", "how-to/nope", "index.html/x"} {
		_, err = site.Open(name)
		require.ErrorIs(t, err, fs.ErrNotExist, name)
		_, err = site.ReadFile(name)
		require.ErrorIs(t, err, fs.ErrNotExist, name)
		_, err = site.Stat(name)
		require.ErrorIs(t, err, fs.ErrNotExist, name)
		_, err = site.ReadDir(name)
		require.ErrorIs(t, err, fs.ErrNotExist, name)
	}
	for _, name := range []string{"/index.html", "../index.html", "how-to/", "", "how-to//x"} {
		_, err = site.Open(name)
		require.ErrorIs(t, err, fs.ErrInvalid, name)
		_, err = site.ReadFile(name)
		require.ErrorIs(t, err, fs.ErrInvalid, name)
		_, err = site.Stat(name)
		require.ErrorIs(t, err, fs.ErrInvalid, name)
		_, err = site.ReadDir(name)
		require.ErrorIs(t, err, fs.ErrInvalid, name)
	}
}

func TestRelURL(t *testing.T) {
	for _, c := range []struct{ from, to, want string }{
		{"", "", "./"},
		{"", "how-to/", "how-to/"},
		{"", "how-to/x/", "how-to/x/"},
		{"", "search-index.json", "search-index.json"},
		{"how-to/", "", "../"},
		{"how-to/", "how-to/", "./"},
		{"how-to/", "how-to/x/", "x/"},
		{"how-to/x/", "", "../../"},
		{"how-to/x/", "how-to/", "../"},
		{"how-to/x/", "how-to/x/", "./"},
		{"how-to/x/", "how-to/y/", "../y/"},
		{"how-to/x/", "how-to/img/a.svg", "../img/a.svg"},
		{"how-to/x/", "how-to/x/a.svg", "a.svg"},
		{"how-to/x/", "reference/config/", "../../reference/config/"},
		{"how-to/x/", "assets/site.css", "../../assets/site.css"},
		{"how-to/x/", "../v2.0.0/", "../../../v2.0.0/"},
		{"", "../", "../"},
		{"search/", "search-index.json", "../search-index.json"},
	} {
		require.Equal(t, c.want, relURL(c.from, c.to), "from %q to %q", c.from, c.to)
	}
}

func TestNewerVersion(t *testing.T) {
	// Each tag is newer than the one after it.
	order := []string{
		"v10.0.0", "v2.10.0", "v2.9.0", "v2.1.1", "v2.1.0", "v2.1.0-rc.10", "v2.1.0-rc.2", "v2.1.0-rc.1", "v2.1.0-rc",
		"v2.1.0-beta.1.1", "v2.1.0-beta.1", "v2.1.0-beta", "v2.1.0-alpha", "v2.1.0-10", "v2.1.0-9", "v2.0.0", "v0.0.1",
	}
	for i, a := range order {
		for j, b := range order {
			got := compareVersions(a, b)
			switch {
			case i < j:
				require.Positive(t, got, "%s against %s", a, b)
			case i > j:
				require.Negative(t, got, "%s against %s", a, b)
			default:
				require.Zero(t, got, a)
			}
		}
	}
	// Leading zeros do not change a number; the text then decides, so the order is total.
	require.Positive(t, compareVersions("v2.01.0", "v2.0.9"))
	require.NotZero(t, compareVersions("v2.01.0", "v2.1.0"))
	require.Positive(t, compareVersions("v99999999999999999999999.0.0", "v9999999999999999999999.0.0"))
}
