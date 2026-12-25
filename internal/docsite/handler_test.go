package docsite

import (
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

// --- The handler (R-DC8) ---

// handlerCSP is R-DC8's policy, written out: the header is compared with this text, not with CSP.
const handlerCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; " +
	"connect-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// plain404 is the answer for a missing file of a site that has no 404.html.
const plain404 = "404 page not found\n"

// handlerOf is the Handler of a site that is already built.
func handlerOf(site fs.FS) http.Handler {
	return Handler(func() (fs.FS, error) { return site, nil })
}

// request sends one request to h, with the header pairs hdr, and returns what h wrote.
func request(t *testing.T, h http.Handler, method, target string, hdr ...string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		r.Header.Set(hdr[i], hdr[i+1])
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

// openedFS is a site that records every name the handler asks it for.
type openedFS struct {
	fs.FS
	mu    sync.Mutex
	names []string
}

func (f *openedFS) Open(name string) (fs.File, error) {
	f.mu.Lock()
	f.names = append(f.names, name)
	f.mu.Unlock()
	return f.FS.Open(name)
}

// handSite is a site written by hand, with what no built site holds: dot files and a dot directory.
func handSite() fstest.MapFS {
	return fstest.MapFS{
		"index.html":           {Data: []byte("<!doctype html><title>home</title>")},
		"404.html":             {Data: []byte("<!doctype html><title>not found</title>")},
		"how-to/x/index.html":  {Data: []byte("<!doctype html><title>x</title>")},
		"assets/site.0a1b.css": {Data: []byte("body{margin:0}")},
		".hidden":              {Data: []byte("hidden")},
		".well/index.html":     {Data: []byte("hidden")},
		"how-to/.x/index.html": {Data: []byte("hidden")},
		"how-to/x/.index.html": {Data: []byte("hidden")},
		"example.net/note.txt": {Data: []byte("a directory with no index.html")},
	}
}

func TestHandlerServed(t *testing.T) {
	site := build(t, testSource(), embedded())
	h := handlerOf(site)
	notFound := read(t, site, "404.html")

	for _, c := range []struct{ target, location string }{
		{"/docs", "/docs/"},
		{"/docs?q=x", "/docs/?q=x"},
		{"/docs/how-to/x", "/docs/how-to/x/"},
		{"/docs/how-to", "/docs/how-to/"},
		{"/docs/search?q=two+words&x=%2F", "/docs/search/?q=two+words&x=%2F"},
		{"/docs/releases/v2.1.0", "/docs/releases/v2.1.0/"},
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := request(t, h, method, c.target)
			require.Equal(t, http.StatusMovedPermanently, w.Code, "%s %s", method, c.target)
			require.Equal(t, c.location, w.Header().Get("Location"), "%s %s", method, c.target)
			require.Empty(t, w.Body.String(), "%s %s", method, c.target)
		}
	}

	for _, c := range []struct{ target, file, ctype string }{
		{"/docs/", "index.html", "text/html; charset=utf-8"},
		{"/docs/?q=x", "index.html", "text/html; charset=utf-8"},
		{"/docs/index.html", "index.html", "text/html; charset=utf-8"},
		{"/docs/how-to/", "how-to/index.html", "text/html; charset=utf-8"},
		{"/docs/how-to/x/", "how-to/x/index.html", "text/html; charset=utf-8"},
		{"/docs/how-to/x/index.html", "how-to/x/index.html", "text/html; charset=utf-8"},
		{"/docs/search/", "search/index.html", "text/html; charset=utf-8"},
		{"/docs/how-to/img/a.svg", "how-to/img/a.svg", "image/svg+xml"},
		{"/docs/how-to/img/b.png", "how-to/img/b.png", "image/png"},
		{"/docs/reference/openapi.json", "reference/openapi.json", "application/json"},
		{"/docs/search-index.json", "search-index.json", "application/json"},
	} {
		w := request(t, h, http.MethodGet, c.target)
		require.Equal(t, http.StatusOK, w.Code, c.target)
		require.Equal(t, c.ctype, w.Header().Get("Content-Type"), c.target)
		require.Equal(t, read(t, site, c.file), w.Body.String(), c.target)
		require.Empty(t, w.Header().Get("Location"), c.target)

		head := request(t, h, http.MethodHead, c.target)
		require.Equal(t, http.StatusOK, head.Code, c.target)
		require.Empty(t, head.Body.String(), "HEAD %s has a body", c.target)
		require.Equal(t, w.Header().Get("Content-Length"), head.Header().Get("Content-Length"), c.target)
		require.Equal(t, w.Header().Get("ETag"), head.Header().Get("ETag"), c.target)
	}

	// A missing file, and a directory that has no index.html, with or without its slash, are the
	// site's 404 page: never a listing, never a redirect.
	for _, target := range []string{
		"/docs/nope/", "/docs/nope", "/docs/how-to/nope/", "/docs/how-to/x/nope", "/docs/how-to/img", "/docs/how-to/img/",
		"/docs/assets", "/docs/assets/", "/docs/how-to/x/index.html/", "/docs/index.html/", "/docs/reference/openapi.json/",
		"/docs/how-to/x.md", "/docs/index.md", "/", "/docsx", "/Docs/", "/api/v1/config",
	} {
		w := request(t, h, http.MethodGet, target)
		require.Equal(t, http.StatusNotFound, w.Code, target)
		require.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"), target)
		require.Equal(t, notFound, w.Body.String(), target)
		require.Empty(t, w.Header().Get("Location"), target)

		head := request(t, h, http.MethodHead, target)
		require.Equal(t, http.StatusNotFound, head.Code, target)
		require.Empty(t, head.Body.String(), "HEAD %s has a body", target)
		require.Equal(t, w.Header().Get("Content-Length"), head.Header().Get("Content-Length"), target)
	}

	// A site with no 404.html (a Pages build) answers a missing file in plain text.
	pagesSite := build(t, testSource(), pages("v2.1.0"))
	_, err := fs.Stat(pagesSite, "404.html")
	require.ErrorIs(t, err, fs.ErrNotExist)
	ph := handlerOf(pagesSite)
	require.Equal(t, http.StatusOK, request(t, ph, http.MethodGet, "/docs/how-to/x/").Code)
	for _, target := range []string{"/docs/nope/", "/docs/nope", "/docs/404.html"} {
		w := request(t, ph, http.MethodGet, target)
		require.Equal(t, http.StatusNotFound, w.Code, target)
		require.Equal(t, "text/plain; charset=utf-8", w.Header().Get("Content-Type"), target)
		require.Equal(t, plain404, w.Body.String(), target)
		require.Empty(t, request(t, ph, http.MethodHead, target).Body.String(), target)
	}

	// GET and HEAD only, whatever the path.
	for _, method := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions} {
		for _, target := range []string{"/docs", "/docs/", "/docs/how-to/x/", "/docs/nope", "/docs/../api/v1/config"} {
			w := request(t, h, method, target)
			require.Equal(t, http.StatusMethodNotAllowed, w.Code, "%s %s", method, target)
			require.Equal(t, "GET, HEAD", w.Header().Get("Allow"), "%s %s", method, target)
			require.Equal(t, "405 method not allowed\n", w.Body.String(), "%s %s", method, target)
			require.Empty(t, w.Header().Get("Location"), "%s %s", method, target)
		}
	}
}

func TestHandlerHeaders(t *testing.T) {
	site := build(t, testSource(), embedded())
	h := handlerOf(site)
	failing := Handler(func() (fs.FS, error) { return nil, errors.New("no site") })
	for _, c := range []struct {
		h              http.Handler
		method, target string
		code           int
	}{
		{h, http.MethodGet, "/docs", http.StatusMovedPermanently},
		{h, http.MethodGet, "/docs/", http.StatusOK},
		{h, http.MethodHead, "/docs/how-to/x/", http.StatusOK},
		{h, http.MethodGet, "/docs/how-to/x", http.StatusMovedPermanently},
		{h, http.MethodGet, "/docs/how-to/img/a.svg", http.StatusOK},
		{h, http.MethodGet, "/docs/reference/openapi.json", http.StatusOK},
		{h, http.MethodGet, "/docs/nope/", http.StatusNotFound},
		{h, http.MethodGet, "/docs/../api/v1/config", http.StatusNotFound},
		{h, http.MethodPost, "/docs/", http.StatusMethodNotAllowed},
		{handlerOf(build(t, testSource(), pages(""))), http.MethodGet, "/docs/nope/", http.StatusNotFound},
		{failing, http.MethodGet, "/docs/", http.StatusServiceUnavailable},
	} {
		w := request(t, c.h, c.method, c.target, "Origin", "https://example.net")
		require.Equal(t, c.code, w.Code, "%s %s", c.method, c.target)
		hdr := w.Header()
		require.Equal(t, []string{handlerCSP}, hdr.Values("Content-Security-Policy"), "%s %s", c.method, c.target)
		require.Equal(t, []string{"DENY"}, hdr.Values("X-Frame-Options"), "%s %s", c.method, c.target)
		require.Equal(t, []string{"no-referrer"}, hdr.Values("Referrer-Policy"), "%s %s", c.method, c.target)
		require.Equal(t, []string{"nosniff"}, hdr.Values("X-Content-Type-Options"), "%s %s", c.method, c.target)
		require.Equal(t, []string{"same-origin"}, hdr.Values("Cross-Origin-Opener-Policy"), "%s %s", c.method, c.target)
		// The handler knows nothing of CORS: the docs are read from their own origin only.
		for name := range hdr {
			require.False(t, strings.HasPrefix(name, "Access-Control-"), "%s %s sends %s", c.method, c.target, name)
		}
	}
}

func TestHandlerCaching(t *testing.T) {
	site := build(t, testSource(), embedded())
	h := handlerOf(site)
	var assets []string
	for _, name := range fileNames(t, site) {
		if strings.HasPrefix(name, "assets/") {
			assets = append(assets, name)
		}
	}
	require.Len(t, assets, 2+len(logoSources), "the style sheet, the script and the logo's files")

	// Content-hashed names are cached for ever; every other file is checked each time.
	for _, name := range assets {
		w := request(t, h, http.MethodGet, "/docs/"+name)
		require.Equal(t, http.StatusOK, w.Code, name)
		require.Equal(t, "public, max-age=31536000, immutable", w.Header().Get("Cache-Control"), name)
		require.NotEmpty(t, w.Header().Get("ETag"), name)
	}
	for _, target := range []string{
		"/docs/", "/docs/how-to/x/", "/docs/search/", "/docs/search-index.json", "/docs/reference/openapi.json",
		"/docs/how-to/img/a.svg", "/docs/how-to/img/b.png", "/docs/nope/", "/docs/assets/nope.css", "/docs/assets/",
	} {
		require.Equal(t, "no-cache", request(t, h, http.MethodGet, target).Header().Get("Cache-Control"), target)
	}

	// An ETag, and a 304 for the same one.
	page := read(t, site, "how-to/x/index.html")
	w := request(t, h, http.MethodGet, "/docs/how-to/x/")
	etag := w.Header().Get("ETag")
	require.Regexp(t, `^"[0-9a-f]{16}"$`, etag)
	require.Equal(t, []string{"Accept-Encoding"}, w.Header().Values("Vary"))
	require.Empty(t, w.Header().Get("Content-Encoding"))
	require.Equal(t, page, w.Body.String())
	cached := request(t, h, http.MethodGet, "/docs/how-to/x/", "If-None-Match", etag)
	require.Equal(t, http.StatusNotModified, cached.Code)
	require.Empty(t, cached.Body.String())
	require.Equal(t, etag, cached.Header().Get("ETag"))
	require.Equal(t, http.StatusOK, request(t, h, http.MethodGet, "/docs/how-to/x/", "If-None-Match", `"other"`).Code)

	// gzip when the client takes it, with its own ETag.
	zipped := request(t, h, http.MethodGet, "/docs/how-to/x/", "Accept-Encoding", "gzip, br")
	require.Equal(t, http.StatusOK, zipped.Code)
	require.Equal(t, "gzip", zipped.Header().Get("Content-Encoding"))
	require.Equal(t, []string{"Accept-Encoding"}, zipped.Header().Values("Vary"))
	require.Equal(t, strings.TrimSuffix(etag, `"`)+`-gz"`, zipped.Header().Get("ETag"))
	zr, err := gzip.NewReader(bytes.NewReader(zipped.Body.Bytes()))
	require.NoError(t, err)
	plain, err := io.ReadAll(zr)
	require.NoError(t, err)
	require.Equal(t, page, string(plain))
	require.Less(t, zipped.Body.Len(), len(page))
	require.Equal(t, http.StatusNotModified,
		request(t, h, http.MethodGet, "/docs/how-to/x/", "Accept-Encoding", "gzip", "If-None-Match", zipped.Header().Get("ETag")).Code)
	require.Empty(t, request(t, h, http.MethodGet, "/docs/how-to/x/", "Accept-Encoding", "gzip;q=0").Header().Get("Content-Encoding"))

	// An image that is no text is sent as it is, and does not vary.
	png := request(t, h, http.MethodGet, "/docs/how-to/img/b.png", "Accept-Encoding", "gzip")
	require.Empty(t, png.Header().Get("Content-Encoding"))
	require.Empty(t, png.Header().Values("Vary"))
	require.Equal(t, string(testPNG), png.Body.String())
}

func TestHandlerTraversal(t *testing.T) {
	site := &openedFS{FS: handSite()}
	h := handlerOf(site)
	notFound := read(t, handSite(), "404.html")
	for _, target := range []string{
		// Out of /docs, written plainly and escaped.
		"/docs/../api/v1/config", "/docs/%2e%2e/api/v1/config", "/docs/%2E%2E/api/v1/config", "/docs/..%2fapi", "/docs/..%2Fapi/v1/config",
		"/docs/..", "/docs/../", "/docs/../docs/", "/docs/how-to/../../api/v1/config", "/docs/how-to/x/../../../api/v1/config",
		"/docs/how-to/x/..", "/docs/how-to/x/../", "/docs/how-to/x/../x/", "/docs/...", "/docs/.../",
		// A path that is not clean.
		"/docs/.", "/docs/./", "/docs/./index.html", "/docs/how-to/./x/", "/docs//", "/docs///", "/docs//x", "/docs//index.html",
		"/docs//how-to/x/", "/docs/how-to//x/", "/docs/how-to/x//", "/docs/how-to/x//index.html",
		// Dot files and dot directories, which are files of this site.
		"/docs/.hidden", "/docs/.hidden/", "/docs/.well", "/docs/.well/", "/docs/.well/index.html", "/docs/how-to/.x",
		"/docs/how-to/.x/", "/docs/how-to/.x/index.html", "/docs/how-to/x/.index.html",
		// A directory is never listed.
		"/docs/assets", "/docs/assets/", "/docs/how-to/x/index.html/", "/docs/example.net", "/docs/example.net/",
		// A redirect never names another host.
		"/docs//example.net/", "/docs//example.net", "/docs/%2F%2Fexample.net", "/docs/%2f%2fexample.net/", "/docs/%2Fexample.net",
		"/docs/%5Cexample.net", "/docs/%5C%5Cexample.net/", "/docs/https:%2F%2Fexample.net", "/docs/https:/example.net/",
		// Bytes no file name of a site holds.
		"/docs/how-to/x%00/", "/docs/%00", "/docs/how-to%2Fx%0d%0aLocation:%20https:%2F%2Fexample.net", "/docs/how-to/x%3F", "/docs/%ff",
		// What the caller must never route here.
		"/docsx", "/docs.json", "/Docs/", "/", "/api/v1/config", "//docs/", "/x/docs/",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := request(t, h, method, target)
			require.Equal(t, http.StatusNotFound, w.Code, "%s %s", method, target)
			require.Empty(t, w.Header().Values("Location"), "%s %s", method, target)
			require.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"), "%s %s", method, target)
			if method == http.MethodGet {
				require.Equal(t, notFound, w.Body.String(), target)
			}
		}
	}
	// What the handler asked the site for is always a clean name of the site with no dot-led element:
	// static.Path ran before every read.
	site.mu.Lock()
	names := slices.Clone(site.names)
	site.mu.Unlock()
	require.Contains(t, names, "404.html")
	for _, name := range names {
		require.True(t, fs.ValidPath(name), "%q", name)
		for _, seg := range strings.Split(name, "/") {
			require.False(t, strings.HasPrefix(seg, "."), "the handler asked for %q", name)
		}
	}
	// The site is served all the same.
	require.Equal(t, http.StatusOK, request(t, h, http.MethodGet, "/docs/how-to/x/").Code)
	require.Equal(t, "/docs/how-to/x/", request(t, h, http.MethodGet, "/docs/how-to/x").Header().Get("Location"))
}

// TestHandlerRedirectEscapes: the Location of a directory's redirect is the path escaped, so a
// directory of a site given on disk whose name holds a "?" or a "#" stays a path.
func TestHandlerRedirectEscapes(t *testing.T) {
	h := handlerOf(fstest.MapFS{
		"index.html":       {Data: []byte("home")},
		"a b/index.html":   {Data: []byte("spaced")},
		"q?x=1/index.html": {Data: []byte("query")},
		"f#x/index.html":   {Data: []byte("fragment")},
	})
	for target, location := range map[string]string{
		"/docs/a%20b":          "/docs/a%20b/",
		"/docs/q%3Fx=1":        "/docs/q%3Fx=1/",
		"/docs/f%23x":          "/docs/f%23x/",
		"/docs/a%20b?next=%2F": "/docs/a%20b/?next=%2F",
	} {
		w := request(t, h, http.MethodGet, target)
		require.Equal(t, http.StatusMovedPermanently, w.Code, target)
		require.Equal(t, location, w.Header().Get("Location"), target)
		require.Equal(t, http.StatusOK, request(t, h, http.MethodGet, location).Code, location)
	}
}

func TestHandlerBuildOnce(t *testing.T) {
	site := build(t, testSource(), embedded())
	var calls atomic.Int32
	h := Handler(func() (fs.FS, error) {
		calls.Add(1)
		return site, nil
	})
	// What needs no file of the site does not build it.
	require.Equal(t, http.StatusMovedPermanently, request(t, h, http.MethodGet, "/docs").Code)
	require.Equal(t, http.StatusMethodNotAllowed, request(t, h, http.MethodPost, "/docs/").Code)
	require.Zero(t, calls.Load())

	const n = 20
	start := make(chan struct{})
	codes := make(chan int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			target := "/docs/"
			if i%2 == 1 {
				target = "/docs/nope/"
			}
			codes <- request(t, h, http.MethodGet, target).Code
		}()
	}
	close(start)
	wg.Wait()
	close(codes)
	var ok, missing int
	for code := range codes {
		switch code {
		case http.StatusOK:
			ok++
		case http.StatusNotFound:
			missing++
		}
	}
	require.Equal(t, n/2, ok)
	require.Equal(t, n/2, missing)
	require.EqualValues(t, 1, calls.Load())
	require.Equal(t, http.StatusOK, request(t, h, http.MethodGet, "/docs/how-to/x/").Code)
	require.EqualValues(t, 1, calls.Load())
}

func TestHandlerBuildFailure(t *testing.T) {
	const unbuilt = "the documentation could not be built\n"
	for name, site := range map[string]func() (fs.FS, error){
		"an error": func() (fs.FS, error) { return nil, errHostPath },
		"no site":  func() (fs.FS, error) { return nil, nil },
		"a site and an error": func() (fs.FS, error) {
			return build(t, testSource(), embedded()), errHostPath
		},
	} {
		var calls atomic.Int32
		h := Handler(func() (fs.FS, error) {
			calls.Add(1)
			return site()
		})
		for _, target := range []string{"/docs/", "/docs/how-to/x/", "/docs/how-to/x", "/docs/nope", "/docs/assets/x.css", "/docs/../api/v1/config"} {
			w := request(t, h, http.MethodGet, target)
			require.Equal(t, http.StatusServiceUnavailable, w.Code, "%s: %s", name, target)
			require.Equal(t, "text/plain; charset=utf-8", w.Header().Get("Content-Type"), "%s: %s", name, target)
			require.Equal(t, unbuilt, w.Body.String(), "%s: %s", name, target)
			require.Empty(t, w.Header().Get("Location"), "%s: %s", name, target)
			require.NotContains(t, w.Body.String(), "secret", "%s: %s", name, target)
			require.NotContains(t, w.Body.String(), "input/output", "%s: %s", name, target)
			for _, values := range w.Header() {
				require.NotContains(t, strings.Join(values, "\n"), "secret", "%s: %s", name, target)
			}
			require.Empty(t, request(t, h, http.MethodHead, target).Body.String(), "%s: HEAD %s", name, target)
		}
		// The failure is the process's: the build is not tried again.
		require.EqualValues(t, 1, calls.Load(), name)
		// What needs no file of the site answers as ever.
		require.Equal(t, http.StatusMovedPermanently, request(t, h, http.MethodGet, "/docs").Code, name)
		require.Equal(t, http.StatusMethodNotAllowed, request(t, h, http.MethodPost, "/docs/").Code, name)
		require.EqualValues(t, 1, calls.Load(), name)
	}
}
