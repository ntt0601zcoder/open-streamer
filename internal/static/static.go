package static

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Cache-Control values: CacheImmutable for content-hashed names, CacheNone for the rest.
const (
	CacheImmutable = "public, max-age=31536000, immutable"
	CacheNone      = "no-cache"
)

// contentTypes is our own table, so a host's MIME database never changes what is served.
var contentTypes = map[string]string{
	".html":        "text/html; charset=utf-8",
	".js":          "text/javascript; charset=utf-8",
	".mjs":         "text/javascript; charset=utf-8",
	".css":         "text/css; charset=utf-8",
	".json":        "application/json",
	".map":         "application/json",
	".svg":         "image/svg+xml",
	".txt":         "text/plain; charset=utf-8",
	".webmanifest": "application/manifest+json",
	".png":         "image/png",
	".jpg":         "image/jpeg",
	".jpeg":        "image/jpeg",
	".gif":         "image/gif",
	".webp":        "image/webp",
	".avif":        "image/avif",
	".ico":         "image/x-icon",
	".woff":        "font/woff",
	".woff2":       "font/woff2",
	".ttf":         "font/ttf",
	".otf":         "font/otf",
	".wasm":        "application/wasm",
}

// compressible are the extensions R-CN3 gzips.
var compressible = map[string]bool{
	".html": true, ".js": true, ".css": true, ".json": true, ".svg": true, ".txt": true,
}

// SetSecurityHeaders sets R-CN19's headers: csp as Content-Security-Policy, X-Frame-Options DENY,
// Referrer-Policy no-referrer, X-Content-Type-Options nosniff, Cross-Origin-Opener-Policy same-origin.
func SetSecurityHeaders(h http.Header, csp string) {
	h.Set("Content-Security-Policy", csp)
	h.Set("X-Frame-Options", "DENY")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cross-Origin-Opener-Policy", "same-origin")
}

// Path maps the URL path after a prefix to a file name; false for an empty, "." or ".." segment,
// a segment led by ".", a trailing slash, or a path that is not clean.
func Path(rest string) (name string, ok bool) {
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg[0] == '.' {
			return "", false
		}
	}
	name = path.Clean(rest)
	if name != rest || !fs.ValidPath(name) {
		return "", false
	}
	return name, true
}

// Files serves the regular files of an immutable fs.FS: read, hashed and, for text, gzipped once.
type Files struct {
	fsys  fs.FS
	files sync.Map // name -> *file
}

// New returns the Files of fsys, which must not change while they are served.
func New(fsys fs.FS) *Files {
	return &Files{fsys: fsys}
}

// file is one file, as served.
type file struct {
	data   []byte
	etag   string // quoted SHA-256 prefix
	gz     []byte // nil unless compressible
	gzEtag string
	ctype  string
}

// Serve writes name (Content-Type from the package's table, ETag, gzip when accepted, cacheControl);
// false, with nothing written, when name is not a regular file of the FS.
func (f *Files) Serve(w http.ResponseWriter, r *http.Request, name, cacheControl string) bool {
	fl, ok := f.load(name)
	if !ok {
		return false
	}
	hdr := w.Header()
	hdr.Set("Content-Type", fl.ctype)
	hdr.Set("Cache-Control", cacheControl)
	body, etag := fl.data, fl.etag
	if fl.gz != nil {
		hdr.Set("Vary", "Accept-Encoding")
		if acceptsGzip(r.Header.Values("Accept-Encoding")) {
			hdr.Set("Content-Encoding", "gzip")
			body, etag = fl.gz, fl.gzEtag
		}
	}
	hdr.Set("ETag", etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	return true
}

// Read returns name's bytes; false when it is not a regular file.
func (f *Files) Read(name string) ([]byte, bool) {
	fl, ok := f.load(name)
	if !ok {
		return nil, false
	}
	return fl.data, true
}

// load returns the file at name, reading, hashing and gzipping it on first use. A missing file, a
// directory or a read error is not found, and nothing is logged.
func (f *Files) load(name string) (*file, bool) {
	if v, ok := f.files.Load(name); ok {
		return v.(*file), true
	}
	st, err := fs.Stat(f.fsys, name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	data, err := fs.ReadFile(f.fsys, name)
	if err != nil {
		return nil, false
	}
	ext := path.Ext(name)
	fl := &file{data: data, ctype: contentTypes[ext]}
	if fl.ctype == "" {
		fl.ctype = "application/octet-stream"
	}
	sum := sha256.Sum256(data)
	tag := hex.EncodeToString(sum[:8])
	fl.etag = `"` + tag + `"`
	if compressible[ext] {
		var b bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&b, gzip.BestCompression) // a valid level never errors
		_, _ = zw.Write(data)                                  // a bytes.Buffer never fails
		_ = zw.Close()
		fl.gz = b.Bytes()
		fl.gzEtag = `"` + tag + `-gz"`
	}
	v, _ := f.files.LoadOrStore(name, fl)
	return v.(*file), true
}

// acceptsGzip reports whether an Accept-Encoding header lists gzip with a non-zero q.
func acceptsGzip(values []string) bool {
	for _, v := range values {
		for _, part := range strings.Split(v, ",") {
			coding, params, _ := strings.Cut(part, ";")
			if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
				continue
			}
			q := 1.0
			for _, param := range strings.Split(params, ";") {
				k, val, ok := strings.Cut(strings.TrimSpace(param), "=")
				if ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					qv, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
					if err != nil {
						qv = 0
					}
					q = qv
				}
			}
			if q > 0 {
				return true
			}
		}
	}
	return false
}
