package console

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
)

//go:embed all:site console.lock
var embedded embed.FS

// Options configures Handler.
type Options struct {
	Site fs.FS // nil: the embedded site
}

// Site is the embedded site/ as its root.
func Site() fs.FS {
	sub, err := fs.Sub(embedded, "site")
	if err != nil {
		panic("console: site: " + err.Error()) // unreachable: "site" is a valid path
	}
	return sub
}

// prefix is the path the console is served under.
const prefix = "/console/"

// csp is R-CN19's Content-Security-Policy, the same in both modes.
const csp = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' blob: data:; media-src 'self' blob: http: https:; connect-src 'self' http: https:; " +
	"worker-src 'self' blob:; font-src 'self'; manifest-src 'self'; base-uri 'none'; " +
	"form-action 'none'; frame-ancestors 'none'"

const (
	cacheImmutable = "public, max-age=31536000, immutable"
	cacheNone      = "no-cache"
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

// Handler serves "/", "/console" and "/console/..." (R-CN3, R-CN19); the caller routes only those
// paths to it. A site given in opt is read as immutable: each file is read, hashed and, if it is
// text, gzipped once, on first request.
func Handler(opt Options) http.Handler {
	site := opt.Site
	if site == nil {
		site = Site()
	}
	version := "none"
	if l, err := ReadLock(); err == nil {
		version = l.Version
	}
	return &handler{site: site, version: version}
}

type handler struct {
	site    fs.FS
	version string   // the embedded lock's, for config.json
	files   sync.Map // site path -> *file
}

// configDoc is the embedded config.json (R-CN3): no server list.
type configDoc struct {
	Mode    string `json:"mode"`
	Version string `json:"version"`
}

// file is one site file, as served.
type file struct {
	data   []byte
	etag   string // quoted SHA-256 prefix
	gz     []byte // nil unless compressible
	gzEtag string
	ctype  string
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	hdr.Set("Content-Security-Policy", csp)
	hdr.Set("X-Frame-Options", "DENY")
	hdr.Set("Referrer-Policy", "no-referrer")
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Cross-Origin-Opener-Policy", "same-origin")

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		hdr.Set("Allow", "GET, HEAD")
		http.Error(w, "405 method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p := r.URL.Path
	switch {
	case p == "/":
		hdr.Set("Location", prefix)
		w.WriteHeader(http.StatusFound)
		return
	case p == strings.TrimSuffix(prefix, "/"):
		hdr.Set("Location", prefix)
		w.WriteHeader(http.StatusMovedPermanently)
		return
	case !strings.HasPrefix(p, prefix):
		http.NotFound(w, r)
		return
	}
	rest := p[len(prefix):]
	switch rest {
	case "":
		rest = "index.html"
	case "config.json":
		hdr.Set("Content-Type", "application/json")
		hdr.Set("Cache-Control", cacheNone)
		cfg, _ := json.Marshal(configDoc{Mode: "embedded", Version: h.version}) // two strings always marshal
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(cfg))
		return
	}
	name, ok := sitePath(rest)
	if !ok {
		http.NotFound(w, r)
		return
	}
	f, ok := h.load(name)
	if !ok {
		http.NotFound(w, r)
		return
	}
	hdr.Set("Content-Type", f.ctype)
	if strings.HasPrefix(name, "assets/") {
		hdr.Set("Cache-Control", cacheImmutable)
	} else {
		hdr.Set("Cache-Control", cacheNone)
	}
	body, etag := f.data, f.etag
	if f.gz != nil {
		hdr.Set("Vary", "Accept-Encoding")
		if acceptsGzip(r.Header.Values("Accept-Encoding")) {
			hdr.Set("Content-Encoding", "gzip")
			body, etag = f.gz, f.gzEtag
		}
	}
	hdr.Set("ETag", etag)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// sitePath maps the part of the URL path after prefix to a file of the site. It refuses a path
// with an empty, "." or ".." segment, any segment beginning with "." (".vite/", ".gitkeep"), and
// a trailing slash (a directory), so no path leaves the site and no directory is listed.
func sitePath(rest string) (string, bool) {
	for _, seg := range strings.Split(rest, "/") {
		if seg == "" || seg[0] == '.' {
			return "", false
		}
	}
	name := path.Clean(rest)
	if name != rest || !fs.ValidPath(name) {
		return "", false
	}
	return name, true
}

// load returns the site file at name, reading, hashing and gzipping it on first use. A missing
// file, a directory or a read error is not found: the handler logs nothing.
func (h *handler) load(name string) (*file, bool) {
	if v, ok := h.files.Load(name); ok {
		return v.(*file), true
	}
	st, err := fs.Stat(h.site, name)
	if err != nil || !st.Mode().IsRegular() {
		return nil, false
	}
	data, err := fs.ReadFile(h.site, name)
	if err != nil {
		return nil, false
	}
	ext := path.Ext(name)
	f := &file{data: data, ctype: contentTypes[ext]}
	if f.ctype == "" {
		f.ctype = "application/octet-stream"
	}
	sum := sha256.Sum256(data)
	tag := hex.EncodeToString(sum[:8])
	f.etag = `"` + tag + `"`
	if compressible[ext] {
		var b bytes.Buffer
		zw, _ := gzip.NewWriterLevel(&b, gzip.BestCompression) // a valid level never errors
		_, _ = zw.Write(data)                                  // a bytes.Buffer never fails
		_ = zw.Close()
		f.gz = b.Bytes()
		f.gzEtag = `"` + tag + `-gz"`
	}
	v, _ := h.files.LoadOrStore(name, f)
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
					f, err := strconv.ParseFloat(strings.TrimSpace(val), 64)
					if err != nil {
						f = 0
					}
					q = f
				}
			}
			if q > 0 {
				return true
			}
		}
	}
	return false
}
