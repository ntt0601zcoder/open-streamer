// Package docsite builds the documentation site (M6c, R-DC1): the Markdown sources of package docs,
// rendered by pkg/markdown into a static site that the server serves under /docs/ and GitHub Pages
// publishes, one directory per version. Both are the same build, so they cannot drift, and no HTML
// is committed.
//
// # The sources
//
// The sources are an fs.FS (docs.Source(), or a directory read through docs.Filter). Build reads
// every file of it and refuses what the site cannot hold:
//
//   - A page is index.md (the home page), <section>/_index.md (a section's page) or
//     <section>/<page>.md, in one of the site's seven sections. Every section has its _index.md.
//   - An image is an .svg or a .png file, anywhere. A PNG file starts with the PNG signature. An
//     SVG file can be opened on its own, where no page's policy applies, so it is held to a list:
//     UTF-8 text with no control character, declared as nothing else; one svg element, well-formed
//     as a browser reads it (no attribute twice on an element, white space between attributes),
//     holding only the static elements the builder lists (shapes, text, groups, markers, gradients,
//     clips and a style), each in the SVG namespace, with only the attributes it lists, which carry
//     no prefix or the xlink: or xml: one; no script, no on… attribute, no javascript:, no
//     foreignObject, no processing instruction, no DOCTYPE, no entity declaration (the five
//     entities of XML itself, such as &amp; and &lt;, are allowed), no character reference and no
//     backslash; and every href and every CSS url(), src() and image() names the file's own "#id",
//     with no @import and no image-set().
//   - No other file, no dot file and no dot directory.
//   - Every directory and file name is a slug, ^[a-z0-9]+(-[a-z0-9]+)*$, except index.md, _index.md
//     and a release page, which is named after its tag.
//
// A page opens with a front matter block, YAML between two --- lines, decoded strictly: one
// document, with only the keys title, description, type, weight, audience, stub, edit, version and
// date, each once and of its kind. The title, the description and a type the section allows are
// required. A release page has a version equal to its file name, and a date unless it is the
// unreleased page. These are the rules of the docs lint (docs/lint_test.go, R-DC4); both hold them
// on purpose, since the lint runs without the builder and the builder reads sources the lint has
// not seen.
//
// # The site
//
// A page at <section>/<page>.md is written to <section>/<page>/index.html, a section's page to
// <section>/index.html and the home page to index.html. Build adds search/index.html,
// sitemap/index.html, search-index.json, the assets, the images at their source paths, the files of
// Options.Extra and, in embedded mode, 404.html.
//
// The assets are this package's own files, each written as assets/<name>.<8 hex of its
// SHA-256>.<extension>:
//
//   - site.css and site.js, the style sheet and the script.
//   - favicon.svg, the tab's icon, which follows the system's theme by itself.
//   - mark-animated-light-96.webp and mark-animated-dark-96.webp, the header's animated mark, and
//     mark-small-light.svg and mark-small-dark.svg, the still one for a reader who asks for reduced
//     motion. A <picture> chooses by the system's settings.
//
// The logo's five are copies of the files of docs/logo, and a test holds them equal.
//
// Every page is rendered twice. Pass 1 collects each page's heading ids. Pass 2 renders with a
// link resolver, which maps a relative .md path to the target's URL relative to the page being
// written and checks an "#id" against the target's headings. A link may also name an image of the
// sources or an Extra file. A link to a missing page, file or anchor, out of the sources, starting
// with a slash, with a path that is not written plainly (a trailing slash, "//", a needless "." or
// ".."), or to an outside address that is not "https://" and a host fails the build, as does an
// image that is not an .svg or .png file of the site. The scheme of an outside address is https in
// any case ("HTTPS://" too), as pkg/markdown and a browser read it, and the address is written to
// the page as the source has it. Every link the builder writes is relative, so one build works
// under /docs/ and under any directory of GitHub Pages; the embedded 404.html alone, which the
// server answers at any depth, links from EmbeddedRoot.
//
// The navigation comes from the front matter: the sections by their section page's weight and
// title, each section's pages by weight and title. The audience key is checked and not shown: the
// home page's three paths are written by hand.
//
// # Search
//
// search-index.json holds one entry per page (R-DC10): its title, its URL relative to the root,
// its section's title, its headings and its plain text, cut at 20,000 characters. The script scores
// the pages in the browser: it lower-cases text and splits it on every character that is no letter
// or digit, dropping tokens of one character; a query term matches a token it is a prefix of; every
// term must match; a match counts 10 in the title, 5 in a heading and 1 in the text; the best 50
// are shown. It builds the results with createElement and textContent only. The header's search box
// is a plain GET form to search/, and without JavaScript that page points at sitemap/.
//
// # The two modes
//
// ModeEmbedded is the server's site. It never says a version (R-DC8: /docs needs no login, and
// the version is the viewer role's to read): the version menu and the footer say "This server",
// Options.Version is ignored, and the menu links the published versions at Options.PagesURL. The
// Content-Security-Policy is the server's header (CSP).
//
// ModePages is one version's directory on GitHub Pages. The menu's label is Options.Version, "dev"
// when empty, and its entries are the sibling directories (../<tag>/). A release tag with no
// release page in the sources fails the build, so a tag cannot publish without notes; any other
// label has no release page, and its pages carry the development banner in the header. The policy
// is a meta tag (MetaCSP, CSP without frame-ancestors, which a meta tag cannot carry).
//
// Each page's <main> element is byte for byte the same in both modes. The pages hold no inline
// script, no style attribute and no event handler, and they load nothing but the site's own style
// sheet, its script (the search page only), its logo and its images.
//
// # Errors
//
// A refusal is "docsite: <page>:<line>: <rule>", with the page relative to the sources. No error
// holds a host path: a file that cannot be read is named relative to the sources and the cause is
// kept out of the text (errors.Is still finds it), and an option that is refused is named, not
// quoted. Build logs nothing and starts no goroutine.
//
// The built Site is an in-memory, read-only fs.FS, at most MaxSize bytes.
//
// # Serving
//
// Handler serves a site under EmbeddedRoot (R-DC8); the server routes /docs to it, and it takes the
// function that builds the site, which it calls once, on the goroutine of the first request that
// needs a file of the site. It takes GET and HEAD only: any other method is a 405 with "Allow: GET,
// HEAD". The routes:
//
//   - /docs is a 301 to /docs/.
//   - /docs/ is index.html, and /docs/<p>/ is <p>/index.html.
//   - /docs/<p> is the file <p>. When there is none and <p>/index.html is a file of the site, it is a
//     301 to /docs/<p>/. A redirect keeps the request's query.
//   - Anything else is a 404 with the body of the site's 404.html, or the plain text "404 page not
//     found" for a site that has none (a ModePages build): a missing file, a directory with no
//     index.html, and a path that internal/static's Path refuses, which is one with an empty, "."
//     or ".." segment or a segment that begins with a dot.
//
// Path runs before any name reaches the site, so no request reads outside it, and a redirect is
// sent only to a directory of the site, so its Location is always a path under /docs/ and never
// another host. No directory is listed.
//
// A file under assets/ has a content-hashed name and is sent with "Cache-Control: public,
// max-age=31536000, immutable"; every other file, and each 404, 405 and 503, is "no-cache". A
// redirect has no Cache-Control. Files carry an ETag and answer
// a matching If-None-Match with a 304, and text is gzipped once and sent so when the client
// accepts it: that is internal/static's Files. Every answer has the headers of
// static.SetSecurityHeaders with CSP.
//
// When the build fails, every request that needs the site is a 503 with the text "the documentation
// could not be built", for the rest of the process: the build is not tried again. The error is
// neither written to the response nor logged; Handler logs nothing at all.
package docsite
