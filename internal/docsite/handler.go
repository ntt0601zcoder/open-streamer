package docsite

import (
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/static"
)

// Handler serves a built site under EmbeddedRoot (R-DC8): GET and HEAD, directory URLs, the 404 page,
// caching, gzip, static.SetSecurityHeaders with CSP. site runs once, on the first request that needs
// a file of the site; a failure is 503 for every such request of the process, and its error is neither
// shown nor logged. A missing file is 404 with the site's 404.html, or a plain-text "404 page not
// found" when the site has none. The site is read as immutable.
func Handler(site func() (fs.FS, error)) http.Handler {
	return &handler{site: site}
}

// handler is Handler's: the site, built at most once.
type handler struct {
	site  func() (fs.FS, error)
	once  sync.Once
	files *static.Files // nil once the build has failed
}

// The bodies the handler writes itself, and their type.
const (
	textPlain      = "text/plain; charset=utf-8"
	bodyNotAllowed = "405 method not allowed\n"
	bodyNotFound   = "404 page not found\n"
	bodyUnbuilt    = "the documentation could not be built\n"
)

// built returns the site's files, building the site on the first call, on the caller's goroutine.
// It returns nil when the build failed or gave no site, for good: the build is not tried again.
func (h *handler) built() *static.Files {
	h.once.Do(func() {
		if fsys, err := h.site(); err == nil && fsys != nil {
			h.files = static.New(fsys)
		}
	})
	return h.files
}

// ServeHTTP maps a URL path to a file of the site:
//
//   - EmbeddedRoot without its slash is a 301 to EmbeddedRoot;
//   - EmbeddedRoot is index.html, and <p>/ under it is <p>/index.html;
//   - <p> under it is the file <p>, or a 301 to <p>/ when <p>/index.html is a file of the site;
//   - anything else is the 404 page: a path static.Path refuses (an empty, ".", ".." or dot-led
//     segment), a missing file, a directory with no index.html, a path outside EmbeddedRoot.
//
// static.Path runs before any name reaches the site, so no name leaves it, and a redirect is sent
// only for a directory of the site, so its Location never names another host. A redirect keeps the
// request's query.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	static.SetSecurityHeaders(hdr, CSP)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		hdr.Set("Allow", "GET, HEAD")
		answer(w, r, http.StatusMethodNotAllowed, textPlain, []byte(bodyNotAllowed))
		return
	}
	p := r.URL.Path
	if p == strings.TrimSuffix(EmbeddedRoot, "/") {
		redirect(w, r, EmbeddedRoot)
		return
	}
	files := h.built()
	if files == nil {
		answer(w, r, http.StatusServiceUnavailable, textPlain, []byte(bodyUnbuilt))
		return
	}
	rest, ok := strings.CutPrefix(p, EmbeddedRoot)
	if !ok {
		notFound(w, r, files)
		return
	}
	// A directory's URL ends with a slash, which static.Path refuses: it is cut first, and only one,
	// so "x//" is still refused.
	dir := rest == "" || strings.HasSuffix(rest, "/")
	name := "index.html"
	if rest != "" {
		if name, ok = static.Path(strings.TrimSuffix(rest, "/")); !ok {
			notFound(w, r, files)
			return
		}
		if dir {
			name += "/index.html"
		}
	}
	cache := static.CacheNone
	if strings.HasPrefix(name, "assets/") {
		cache = static.CacheImmutable
	}
	if files.Serve(w, r, name, cache) {
		return
	}
	if !dir {
		if _, ok := files.Read(name + "/index.html"); ok {
			redirect(w, r, EmbeddedRoot+name+"/")
			return
		}
	}
	notFound(w, r, files)
}

// redirect answers 301 to the path to, escaped, with the request's query.
func redirect(w http.ResponseWriter, r *http.Request, to string) {
	location := (&url.URL{Path: to}).EscapedPath()
	if r.URL.RawQuery != "" {
		location += "?" + r.URL.RawQuery
	}
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusMovedPermanently)
}

// notFound answers 404 with the site's 404.html, or in plain text when the site has none.
func notFound(w http.ResponseWriter, r *http.Request, files *static.Files) {
	if page, ok := files.Read("404.html"); ok {
		answer(w, r, http.StatusNotFound, "text/html; charset=utf-8", page)
		return
	}
	answer(w, r, http.StatusNotFound, textPlain, []byte(bodyNotFound))
}

// answer writes a response whose body is the handler's own, never cached, and without the body
// for a HEAD.
func answer(w http.ResponseWriter, r *http.Request, code int, ctype string, body []byte) {
	hdr := w.Header()
	hdr.Set("Content-Type", ctype)
	hdr.Set("Cache-Control", static.CacheNone)
	hdr.Set("Content-Length", strconv.Itoa(len(body)))
	w.WriteHeader(code)
	if r.Method != http.MethodHead {
		_, _ = w.Write(body)
	}
}
