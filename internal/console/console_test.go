package console

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

const wantCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; media-src 'self' blob: http: https:; connect-src 'self' http: https:; worker-src 'self' blob:; font-src 'self'; manifest-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

var (
	testIndex = []byte("<!doctype html><title>t</title><p>index</p>\n")
	testJS    = []byte(strings.Repeat("console.info('app');\n", 200))
	testPNG   = []byte("\x89PNG\r\n\x1a\nnot really")
)

func testSite() fstest.MapFS {
	return fstest.MapFS{
		"index.html":            {Data: testIndex},
		"assets/app-abc123.js":  {Data: testJS},
		"assets/logo-1.png":     {Data: testPNG},
		"assets/style-9.css":    {Data: []byte("body{}")},
		"favicon.svg":           {Data: []byte("<svg/>")},
		"assets/.hidden.js":     {Data: []byte("hidden")},
		".gitkeep":              {Data: nil},
		".vite/manifest.json":   {Data: []byte(`{"secret":"manifest"}`)},
		"assets/sub/inner.js":   {Data: []byte("inner")},
		"assets/sub/.dot/x.js":  {Data: []byte("dot dir")},
		"assets/data.bin":       {Data: []byte{0, 1, 2}},
		"assets/font-1.woff2":   {Data: []byte("wOF2")},
		"manifest.webmanifest":  {Data: []byte("{}")},
		"assets/app-abc123.map": {Data: []byte("{}")},
	}
}

func do(t *testing.T, h http.Handler, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, target, nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func requireSecurityHeaders(t *testing.T, w *httptest.ResponseRecorder) {
	t.Helper()
	h := w.Header()
	require.Equal(t, wantCSP, h.Get("Content-Security-Policy"))
	require.Equal(t, "DENY", h.Get("X-Frame-Options"))
	require.Equal(t, "no-referrer", h.Get("Referrer-Policy"))
	require.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	require.Equal(t, "same-origin", h.Get("Cross-Origin-Opener-Policy"))
}

func TestHandlerRedirects(t *testing.T) {
	h := Handler(Options{})
	w := do(t, h, http.MethodGet, "/", nil)
	require.Equal(t, http.StatusFound, w.Code)
	require.Equal(t, "/console/", w.Header().Get("Location"))
	requireSecurityHeaders(t, w)

	w = do(t, h, http.MethodGet, "/console", nil)
	require.Equal(t, http.StatusMovedPermanently, w.Code)
	require.Equal(t, "/console/", w.Header().Get("Location"))
	requireSecurityHeaders(t, w)

	w = do(t, h, http.MethodHead, "/", nil)
	require.Equal(t, http.StatusFound, w.Code)
	require.Empty(t, w.Body.Bytes())

	// Any other path reaching the handler is not its own.
	w = do(t, h, http.MethodGet, "/consoles", nil)
	require.Equal(t, http.StatusNotFound, w.Code)
}

func TestHandlerIndex(t *testing.T) {
	for _, site := range []struct {
		name string
		h    http.Handler
		body []byte
	}{
		{"embedded", Handler(Options{}), mustRead(t, "index.html")},
		{"given", Handler(Options{Site: testSite()}), testIndex},
	} {
		t.Run(site.name, func(t *testing.T) {
			for _, target := range []string{"/console/", "/console/index.html"} {
				w := do(t, site.h, http.MethodGet, target, nil)
				require.Equal(t, http.StatusOK, w.Code, target)
				require.Equal(t, "text/html; charset=utf-8", w.Header().Get("Content-Type"))
				require.Equal(t, "no-cache", w.Header().Get("Cache-Control"))
				requireSecurityHeaders(t, w)
				require.Equal(t, site.body, w.Body.Bytes())
				require.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
				require.NotEmpty(t, w.Header().Get("ETag"))
			}
		})
	}
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	r, err := Site().Open(name)
	require.NoError(t, err)
	defer r.Close()
	b, err := io.ReadAll(r)
	require.NoError(t, err)
	return b
}

func TestHandlerAsset(t *testing.T) {
	h := Handler(Options{Site: testSite()})
	const target = "/console/assets/app-abc123.js"

	w := do(t, h, http.MethodGet, target, nil)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "public, max-age=31536000, immutable", w.Header().Get("Cache-Control"))
	require.Equal(t, "text/javascript; charset=utf-8", w.Header().Get("Content-Type"))
	require.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
	require.Empty(t, w.Header().Get("Content-Encoding"))
	require.Equal(t, testJS, w.Body.Bytes())
	plainTag := w.Header().Get("ETag")
	require.Regexp(t, `^"[0-9a-f]{16}"$`, plainTag)
	requireSecurityHeaders(t, w)

	w = do(t, h, http.MethodGet, target, map[string]string{"Accept-Encoding": "br, gzip;q=0.8"})
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "gzip", w.Header().Get("Content-Encoding"))
	require.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
	gzTag := w.Header().Get("ETag")
	require.True(t, strings.HasSuffix(gzTag, `-gz"`), gzTag)
	require.Equal(t, strings.TrimSuffix(plainTag, `"`)+`-gz"`, gzTag)
	require.Less(t, w.Body.Len(), len(testJS))
	zr, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
	require.NoError(t, err)
	got, err := io.ReadAll(zr)
	require.NoError(t, err)
	require.Equal(t, testJS, got)

	// gzip;q=0 refuses it; an identity-only client gets the plain bytes.
	for _, ae := range []string{"gzip;q=0", "gzip; q=0.000", "gzip;q=abc", "identity", "gzipx", ""} {
		w = do(t, h, http.MethodGet, target, map[string]string{"Accept-Encoding": ae})
		require.Empty(t, w.Header().Get("Content-Encoding"), ae)
		require.Equal(t, testJS, w.Body.Bytes(), ae)
	}
	for _, ae := range []string{"GZIP", "deflate, gzip", "gzip;q=1.0", "x-y, gzip ; q=0.5"} {
		w = do(t, h, http.MethodGet, target, map[string]string{"Accept-Encoding": ae})
		require.Equal(t, "gzip", w.Header().Get("Content-Encoding"), ae)
	}

	// Conditional requests, for each form.
	w = do(t, h, http.MethodGet, target, map[string]string{"If-None-Match": plainTag})
	require.Equal(t, http.StatusNotModified, w.Code)
	require.Empty(t, w.Body.Bytes())
	w = do(t, h, http.MethodGet, target, map[string]string{"If-None-Match": gzTag, "Accept-Encoding": "gzip"})
	require.Equal(t, http.StatusNotModified, w.Code)
	w = do(t, h, http.MethodGet, target, map[string]string{"If-None-Match": plainTag, "Accept-Encoding": "gzip"})
	require.Equal(t, http.StatusOK, w.Code, "the plain tag does not match the gzip form")

	// HEAD has the headers and no body.
	w = do(t, h, http.MethodHead, target, map[string]string{"Accept-Encoding": "gzip"})
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "gzip", w.Header().Get("Content-Encoding"))
	require.Empty(t, w.Body.Bytes())

	// A binary file is never compressed and has no Vary.
	w = do(t, h, http.MethodGet, "/console/assets/logo-1.png", map[string]string{"Accept-Encoding": "gzip"})
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "image/png", w.Header().Get("Content-Type"))
	require.Empty(t, w.Header().Get("Content-Encoding"))
	require.Empty(t, w.Header().Get("Vary"))
	require.Equal(t, testPNG, w.Body.Bytes())

	// A file outside assets/ is no-cache; content types come from our own table.
	for target, ct := range map[string]string{
		"/console/favicon.svg":           "image/svg+xml",
		"/console/manifest.webmanifest":  "application/manifest+json",
		"/console/assets/style-9.css":    "text/css; charset=utf-8",
		"/console/assets/data.bin":       "application/octet-stream",
		"/console/assets/font-1.woff2":   "font/woff2",
		"/console/assets/sub/inner.js":   "text/javascript; charset=utf-8",
		"/console/assets/app-abc123.map": "application/json",
	} {
		w = do(t, h, http.MethodGet, target, nil)
		require.Equal(t, http.StatusOK, w.Code, target)
		require.Equal(t, ct, w.Header().Get("Content-Type"), target)
	}
	w = do(t, h, http.MethodGet, "/console/favicon.svg", nil)
	require.Equal(t, "no-cache", w.Header().Get("Cache-Control"))
}

func TestHandlerConcurrentGzip(t *testing.T) {
	h := Handler(Options{Site: testSite()})
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/console/assets/app-abc123.js", nil)
			r.Header.Set("Accept-Encoding", "gzip")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" {
				t.Errorf("code %d, encoding %q", w.Code, w.Header().Get("Content-Encoding"))
			}
		})
	}
	wg.Wait()
}

func require404(t *testing.T, h http.Handler, target string, notBody ...[]byte) {
	t.Helper()
	w := do(t, h, http.MethodGet, target, nil)
	require.Equal(t, http.StatusNotFound, w.Code, target)
	requireSecurityHeaders(t, w)
	for _, b := range notBody {
		require.NotContains(t, w.Body.String(), string(b), target)
	}
}

func TestHandler404ForMissingAsset(t *testing.T) {
	h := Handler(Options{Site: testSite()})
	for _, target := range []string{"/console/assets/nope.js", "/console/nope", "/console/assets/app-abc123.js/"} {
		require404(t, h, target, testIndex)
	}
	he := Handler(Options{})
	require404(t, he, "/console/nope", mustRead(t, "index.html"))
}

func TestHandlerNoListing(t *testing.T) {
	h := Handler(Options{Site: testSite()})
	for _, target := range []string{"/console/assets/", "/console/assets", "/console/assets/sub/", "/console/assets/sub"} {
		require404(t, h, target, []byte("app-abc123"), []byte("inner"))
	}
}

func TestHandlerDotPaths(t *testing.T) {
	h := Handler(Options{Site: testSite()})
	for _, target := range []string{
		"/console/.vite/manifest.json",
		"/console/.vite/",
		"/console/.vite",
		"/console/.gitkeep",
		"/console/assets/.hidden.js",
		"/console/assets/sub/.dot/x.js",
		"/console/./index.html",
		"/console/assets/./app-abc123.js",
		"/console/%2evite/manifest.json",
	} {
		require404(t, h, target, []byte("manifest"), []byte("hidden"), []byte("dot dir"), testIndex)
	}
}

// TestHandlerTraversal sends ".." paths straight to the handler (url.Parse keeps the dot
// segments). It exercises the fs layer as much as the handler: the lock sits outside Site()'s
// root and fs.FS forbids "..", so these rows would 404 even without sitePath's segment guard.
// TestHandlerDotPaths is the test that covers the guard itself.
func TestHandlerTraversal(t *testing.T) {
	lock := mustLockBytes(t)
	h := Handler(Options{})
	for _, target := range []string{
		"/console/../console.lock",
		"/console/%2e%2e/console.lock",
		"/console/..%2fconsole.lock",
		"/console/..%2fx",
		"/console/assets/../../console.lock",
		"/console/assets/..%2f..%2fconsole.lock",
		"/console//console.lock",
		"/console/site/index.html",
		"/console/console.lock",
	} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
		u, err := url.Parse(target)
		require.NoError(t, err, target)
		r.URL = u
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		require.Equal(t, http.StatusNotFound, w.Code, target)
		require.NotContains(t, w.Body.String(), string(lock), target)
		require.NotContains(t, w.Body.String(), "version none", target)
	}
}

func mustLockBytes(t *testing.T) []byte {
	t.Helper()
	l, err := ReadLock()
	require.NoError(t, err)
	return l.Format()
}

func TestHandlerMethods(t *testing.T) {
	h := Handler(Options{Site: testSite()})
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions, "BREW"} {
		for _, target := range []string{"/", "/console", "/console/", "/console/config.json", "/console/assets/app-abc123.js"} {
			w := do(t, h, m, target, nil)
			require.Equal(t, http.StatusMethodNotAllowed, w.Code, m+" "+target)
			require.Equal(t, "GET, HEAD", w.Header().Get("Allow"))
			requireSecurityHeaders(t, w)
		}
	}
}

func TestHandlerConfigJSON(t *testing.T) {
	l, err := ReadLock()
	require.NoError(t, err)
	want, err := json.Marshal(map[string]string{"mode": "embedded", "version": l.Version})
	require.NoError(t, err)

	for _, h := range []http.Handler{Handler(Options{}), Handler(Options{Site: testSite()})} {
		w := do(t, h, http.MethodGet, "/console/config.json", map[string]string{"Accept-Encoding": "gzip"})
		require.Equal(t, http.StatusOK, w.Code)
		require.Equal(t, `{"mode":"embedded","version":"`+l.Version+`"}`, w.Body.String())
		require.JSONEq(t, string(want), w.Body.String())
		require.Equal(t, "application/json", w.Header().Get("Content-Type"))
		require.Equal(t, "no-cache", w.Header().Get("Cache-Control"))
		require.Empty(t, w.Header().Get("Content-Encoding"))
		requireSecurityHeaders(t, w)

		w = do(t, h, http.MethodHead, "/console/config.json", nil)
		require.Equal(t, http.StatusOK, w.Code)
		require.Empty(t, w.Body.Bytes())
	}

	// A config.json in the site never replaces the generated one.
	site := testSite()
	site["config.json"] = &fstest.MapFile{Data: []byte(`{"mode":"standalone"}`)}
	w := do(t, Handler(Options{Site: site}), http.MethodGet, "/console/config.json", nil)
	require.Contains(t, w.Body.String(), `"mode":"embedded"`)
}

// recordHandler is a slog.Handler that keeps every record.
type recordHandler struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.recs = append(h.recs, r)
	return nil
}

func (h *recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordHandler) WithGroup(string) slog.Handler      { return h }

func TestHandlerLogsNothing(t *testing.T) {
	rec := &recordHandler{}
	prev := slog.Default()
	slog.SetDefault(slog.New(rec))
	t.Cleanup(func() { slog.SetDefault(prev) })

	h := Handler(Options{Site: testSite()})
	require404(t, h, "/console/nope")
	require404(t, h, "/console/.vite/manifest.json")
	w := do(t, h, http.MethodPost, "/console/", nil)
	require.Equal(t, http.StatusMethodNotAllowed, w.Code)
	do(t, h, http.MethodGet, "/console/assets/app-abc123.js", map[string]string{"Accept-Encoding": "gzip"})
	do(t, h, http.MethodGet, "/console/broken.js", nil)

	rec.mu.Lock()
	defer rec.mu.Unlock()
	require.Empty(t, rec.recs)
}

// brokenFS lists files it cannot open, so the handler meets a read error.
type brokenFS struct{ fstest.MapFS }

func (f brokenFS) Open(name string) (fs.File, error) {
	if name == "broken.js" {
		return nil, fs.ErrPermission
	}
	return f.MapFS.Open(name)
}

func (f brokenFS) ReadFile(name string) ([]byte, error) {
	if name == "broken.js" {
		return nil, fs.ErrPermission
	}
	return f.MapFS.ReadFile(name)
}

func TestHandlerReadError(t *testing.T) {
	site := testSite()
	site["broken.js"] = &fstest.MapFile{Data: []byte("x")}
	h := Handler(Options{Site: brokenFS{site}})
	w := do(t, h, http.MethodGet, "/console/broken.js", nil)
	require.Equal(t, http.StatusNotFound, w.Code)
	requireSecurityHeaders(t, w)
}
