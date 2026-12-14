package static

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

var (
	testCSS = []byte(strings.Repeat("body{margin:0}\n", 200))
	testPNG = []byte("\x89PNG\r\n\x1a\nnot really")
)

func testFS() fstest.MapFS {
	return fstest.MapFS{
		"a/style.css":   {Data: testCSS},
		"a/logo.png":    {Data: testPNG},
		"a/data.bin":    {Data: []byte{0, 1, 2}},
		"a/sub/x.js":    {Data: []byte("x")},
		"index.html":    {Data: []byte("<!doctype html><p>i</p>")},
		"unreadable.js": {Data: []byte("u")},
	}
}

// brokenFS lists a file it cannot read.
type brokenFS struct{ fstest.MapFS }

func (f brokenFS) Open(name string) (fs.File, error) {
	if name == "unreadable.js" {
		return nil, fs.ErrPermission
	}
	return f.MapFS.Open(name)
}

func (f brokenFS) ReadFile(name string) ([]byte, error) {
	if name == "unreadable.js" {
		return nil, fs.ErrPermission
	}
	return f.MapFS.ReadFile(name)
}

func serve(t *testing.T, f *Files, method, name string, hdr map[string]string) (*httptest.ResponseRecorder, bool) {
	t.Helper()
	r := httptest.NewRequestWithContext(context.Background(), method, "/x/"+name, nil)
	for k, v := range hdr {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	ok := f.Serve(w, r, name, CacheNone)
	return w, ok
}

func TestPath(t *testing.T) {
	for _, rest := range []string{"a/b.js", "index.html", "a/b/c.css", "a.b/c..d"} {
		name, ok := Path(rest)
		require.True(t, ok, rest)
		require.Equal(t, rest, name)
	}
	for _, rest := range []string{
		"", ".", "..", "a/", "./a", "a/./b", "a/../b", "../a", "a//b", "/a",
		".vite/x", "a/.git", ".gitkeep", "a/.hidden.js", "a/b/",
	} {
		name, ok := Path(rest)
		require.False(t, ok, rest)
		require.Empty(t, name, rest)
	}
}

func TestServeTextGzip(t *testing.T) {
	f := New(testFS())
	w, ok := serve(t, f, http.MethodGet, "a/style.css", nil)
	require.True(t, ok)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "text/css; charset=utf-8", w.Header().Get("Content-Type"))
	require.Equal(t, CacheNone, w.Header().Get("Cache-Control"))
	require.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
	require.Empty(t, w.Header().Get("Content-Encoding"))
	require.Equal(t, testCSS, w.Body.Bytes())
	plainTag := w.Header().Get("ETag")
	require.Regexp(t, `^"[0-9a-f]{16}"$`, plainTag)

	w, ok = serve(t, f, http.MethodGet, "a/style.css", map[string]string{"Accept-Encoding": "gzip"})
	require.True(t, ok)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "gzip", w.Header().Get("Content-Encoding"))
	require.Equal(t, "Accept-Encoding", w.Header().Get("Vary"))
	gzTag := w.Header().Get("ETag")
	require.True(t, strings.HasSuffix(gzTag, `-gz"`), gzTag)
	require.Equal(t, strings.TrimSuffix(plainTag, `"`)+`-gz"`, gzTag)
	require.Less(t, w.Body.Len(), len(testCSS))
	zr, err := gzip.NewReader(bytes.NewReader(w.Body.Bytes()))
	require.NoError(t, err)
	got, err := io.ReadAll(zr)
	require.NoError(t, err)
	require.Equal(t, testCSS, got)

	// The cache-control value is the caller's.
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/x/a/style.css", nil)
	w = httptest.NewRecorder()
	require.True(t, f.Serve(w, r, "a/style.css", CacheImmutable))
	require.Equal(t, "public, max-age=31536000, immutable", w.Header().Get("Cache-Control"))
}

func TestServeETag304(t *testing.T) {
	f := New(testFS())
	w, _ := serve(t, f, http.MethodGet, "a/style.css", nil)
	plainTag := w.Header().Get("ETag")
	w, _ = serve(t, f, http.MethodGet, "a/style.css", map[string]string{"Accept-Encoding": "gzip"})
	gzTag := w.Header().Get("ETag")

	w, ok := serve(t, f, http.MethodGet, "a/style.css", map[string]string{"If-None-Match": plainTag})
	require.True(t, ok)
	require.Equal(t, http.StatusNotModified, w.Code)
	require.Empty(t, w.Body.Bytes())
	w, _ = serve(t, f, http.MethodGet, "a/style.css", map[string]string{"If-None-Match": gzTag, "Accept-Encoding": "gzip"})
	require.Equal(t, http.StatusNotModified, w.Code)
	require.Empty(t, w.Body.Bytes())
	w, _ = serve(t, f, http.MethodGet, "a/style.css", map[string]string{"If-None-Match": plainTag, "Accept-Encoding": "gzip"})
	require.Equal(t, http.StatusOK, w.Code, "the plain tag does not match the gzip form")

	w, ok = serve(t, f, http.MethodHead, "a/style.css", map[string]string{"Accept-Encoding": "gzip"})
	require.True(t, ok)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "gzip", w.Header().Get("Content-Encoding"))
	require.Equal(t, gzTag, w.Header().Get("ETag"))
	require.Equal(t, "text/css; charset=utf-8", w.Header().Get("Content-Type"))
	require.Empty(t, w.Body.Bytes())
}

func TestServeBinary(t *testing.T) {
	f := New(testFS())
	w, ok := serve(t, f, http.MethodGet, "a/logo.png", map[string]string{"Accept-Encoding": "gzip"})
	require.True(t, ok)
	require.Equal(t, http.StatusOK, w.Code)
	require.Equal(t, "image/png", w.Header().Get("Content-Type"))
	require.Empty(t, w.Header().Get("Content-Encoding"))
	require.Empty(t, w.Header().Get("Vary"))
	require.Regexp(t, `^"[0-9a-f]{16}"$`, w.Header().Get("ETag"))
	require.Equal(t, testPNG, w.Body.Bytes())

	w, ok = serve(t, f, http.MethodGet, "a/data.bin", map[string]string{"Accept-Encoding": "gzip"})
	require.True(t, ok)
	require.Equal(t, "application/octet-stream", w.Header().Get("Content-Type"))
	require.Empty(t, w.Header().Get("Content-Encoding"))
	require.Equal(t, []byte{0, 1, 2}, w.Body.Bytes())

	// The table is the package's own, whatever the host's MIME database says.
	for name, ct := range map[string]string{
		"f.html": "text/html; charset=utf-8", "f.js": "text/javascript; charset=utf-8",
		"f.mjs": "text/javascript; charset=utf-8", "f.json": "application/json",
		"f.map": "application/json", "f.svg": "image/svg+xml", "f.txt": "text/plain; charset=utf-8",
		"f.webmanifest": "application/manifest+json", "f.jpg": "image/jpeg", "f.jpeg": "image/jpeg",
		"f.gif": "image/gif", "f.webp": "image/webp", "f.avif": "image/avif", "f.ico": "image/x-icon",
		"f.woff": "font/woff", "f.woff2": "font/woff2", "f.ttf": "font/ttf", "f.otf": "font/otf",
		"f.wasm": "application/wasm", "f.md": "application/octet-stream", "noext": "application/octet-stream",
	} {
		w, ok := serve(t, New(fstest.MapFS{name: {Data: []byte("x")}}), http.MethodGet, name, nil)
		require.True(t, ok, name)
		require.Equal(t, ct, w.Header().Get("Content-Type"), name)
	}
}

func TestServeMissing(t *testing.T) {
	f := New(brokenFS{testFS()})
	for _, name := range []string{"nope.js", "a", "a/sub", "unreadable.js", "a/../index.html", ""} {
		w, ok := serve(t, f, http.MethodGet, name, map[string]string{"Accept-Encoding": "gzip"})
		require.False(t, ok, name)
		require.Empty(t, w.Header(), name)
		require.Empty(t, w.Body.Bytes(), name)
		require.False(t, w.Flushed, name)
		require.Equal(t, http.StatusOK, w.Code, name) // the recorder's default: nothing was written
	}
}

func TestRead(t *testing.T) {
	f := New(brokenFS{testFS()})
	b, ok := f.Read("a/style.css")
	require.True(t, ok)
	require.Equal(t, testCSS, b)
	for _, name := range []string{"nope.js", "a", "unreadable.js"} {
		b, ok := f.Read(name)
		require.False(t, ok, name)
		require.Nil(t, b, name)
	}
}

func TestServeConcurrent(t *testing.T) {
	f := New(testFS())
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/x/a/style.css", nil)
			r.Header.Set("Accept-Encoding", "gzip")
			w := httptest.NewRecorder()
			if !f.Serve(w, r, "a/style.css", CacheNone) || w.Header().Get("Content-Encoding") != "gzip" {
				t.Errorf("code %d, encoding %q", w.Code, w.Header().Get("Content-Encoding"))
			}
		})
	}
	wg.Wait()
}

// TestAcceptsGzip copies the q-value rows of the console's TestHandlerAsset (C28) into a unit table.
func TestAcceptsGzip(t *testing.T) {
	for _, ae := range []string{"gzip;q=0", "gzip; q=0.000", "gzip;q=abc", "identity", "gzipx", ""} {
		require.False(t, acceptsGzip([]string{ae}), ae)
	}
	for _, ae := range []string{"br, gzip;q=0.8", "GZIP", "deflate, gzip", "gzip;q=1.0", "x-y, gzip ; q=0.5", "gzip"} {
		require.True(t, acceptsGzip([]string{ae}), ae)
	}
	require.False(t, acceptsGzip(nil))
	require.True(t, acceptsGzip([]string{"identity", "gzip"}), "a second header line counts")
}

func TestSecurityHeaders(t *testing.T) {
	const csp = "default-src 'none'"
	h := http.Header{}
	SetSecurityHeaders(h, csp)
	require.Equal(t, http.Header{
		"Content-Security-Policy":    {csp},
		"X-Frame-Options":            {"DENY"},
		"Referrer-Policy":            {"no-referrer"},
		"X-Content-Type-Options":     {"nosniff"},
		"Cross-Origin-Opener-Policy": {"same-origin"},
	}, h)

	// A second call replaces, never appends.
	SetSecurityHeaders(h, "default-src 'self'")
	require.Equal(t, []string{"default-src 'self'"}, h.Values("Content-Security-Policy"))
	require.Len(t, h, 5)
}
