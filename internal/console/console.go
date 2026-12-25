package console

import (
	"bytes"
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/static"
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
	return &handler{files: static.New(site), version: version}
}

type handler struct {
	files   *static.Files
	version string // the embedded lock's, for config.json
}

// configDoc is the embedded config.json (R-CN3): no server list.
type configDoc struct {
	Mode    string `json:"mode"`
	Version string `json:"version"`
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	static.SetSecurityHeaders(hdr, csp)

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
		hdr.Set("Cache-Control", static.CacheNone)
		cfg, _ := json.Marshal(configDoc{Mode: "embedded", Version: h.version}) // two strings always marshal
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(cfg))
		return
	}
	name, ok := static.Path(rest)
	if !ok {
		http.NotFound(w, r)
		return
	}
	cache := static.CacheNone
	if strings.HasPrefix(name, "assets/") {
		cache = static.CacheImmutable
	}
	if !h.files.Serve(w, r, name, cache) {
		http.NotFound(w, r)
	}
}
