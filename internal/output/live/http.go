package live

import (
	"bytes"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	dirHLS  = "hls"
	dirCMAF = "cmaf"

	typeTS   = "video/mp2t"
	typeInit = "video/mp4"
	typeM4S  = "video/iso.segment"

	// defaultWriteTimeout bounds writing one response, so a client that
	// stops reading cannot hold a handler and its body forever. WriteTimeout
	// raises it for long segments.
	defaultWriteTimeout = 10 * time.Second
)

// playlistRoute serves one kind of playlist or manifest file in dir.
type playlistRoute struct {
	dir   string
	match func(name string) bool
	// build renders the file from a snapshot that lists at least one
	// segment. ok false means 404.
	build func(p *Packager, s Snapshot, name string) (body []byte, contentType string, ok bool)
}

// playlistRoutes are the playlist and manifest files Handler serves. The HLS
// playlists and the DASH MPD register here.
var playlistRoutes []playlistRoute

// Handler serves the HLS and DASH files of every stream that lookup finds,
// under /live/{stream}/hls/ and /live/{stream}/cmaf/. It answers 404 for an
// unknown stream or file, for a segment or init neither in the window nor in
// its grace after eviction (RFC 8216 §6.2.2; see store), for every
// playlist until the window lists a segment, and for every hls/ file of a
// packager without a TS form (Options.NoTS). Every response allows any
// origin (CORS), and OPTIONS preflights are answered, so browser players on
// another origin can play.
func Handler(lookup func(stream string) (*Packager, bool)) http.Handler {
	return newHandler(lookup, playlistRoutes, defaultWriteTimeout)
}

// newHandler builds the handler; timeout is the write deadline of each
// response.
func newHandler(lookup func(stream string) (*Packager, bool), routes []playlistRoute, timeout time.Duration) http.Handler {
	mux := http.NewServeMux()
	for _, dir := range []string{dirHLS, dirCMAF} {
		mux.HandleFunc("GET /live/{stream}/"+dir+"/{file}", func(w http.ResponseWriter, r *http.Request) {
			p, ok := lookup(r.PathValue("stream"))
			if !ok || p == nil {
				http.NotFound(w, r)
				return
			}
			name := r.PathValue("file")
			if dir == dirHLS && p.noTS {
				http.NotFound(w, r)
				return
			}
			if body, ctype, ok := p.file(dir, name); ok {
				writeBody(w, r, ctype, body, WriteTimeout(timeout, p.LongestSegment()))
				return
			}
			for _, rt := range routes {
				if rt.dir != dir || !rt.match(name) {
					continue
				}
				if s := p.Snapshot(); s.Listed > 0 {
					if body, ctype, ok := rt.build(p, s, name); ok {
						writeBody(w, r, ctype, body, timeout)
						return
					}
				}
				break
			}
			http.NotFound(w, r)
		})
		mux.HandleFunc("OPTIONS /live/{stream}/"+dir+"/{file}", func(w http.ResponseWriter, _ *http.Request) {
			h := w.Header()
			h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
			h.Set("Access-Control-Allow-Headers", "Range")
			h.Set("Access-Control-Max-Age", "86400")
			w.WriteHeader(http.StatusNoContent)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("Access-Control-Expose-Headers", "Content-Length, Content-Range")
		mux.ServeHTTP(w, r)
	})
}

// WriteTimeout returns the write deadline of a file of a stream whose longest
// segment lasts segment, where base is the deadline of segments of up to 5 s:
// a viewer whose link is just fast enough takes a segment's length to read
// it, so a longer segment gets as many times more. The DVR's handler uses it
// too.
func WriteTimeout(base, segment time.Duration) time.Duration {
	const covered = 5 * time.Second
	if segment <= covered {
		return base
	}
	return time.Duration(float64(base) * segment.Seconds() / covered.Seconds())
}

// writeBody answers with body, honouring HEAD and Range requests, under a
// write deadline of timeout from now. No lock is held here.
func writeBody(w http.ResponseWriter, r *http.Request, contentType string, body []byte, timeout time.Duration) {
	err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	w.Header().Set("Content-Type", contentType)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// file returns a segment or init file in the window, or in its grace after
// eviction, by its name in dir.
func (p *Packager) file(dir, name string) ([]byte, string, bool) {
	var (
		body  []byte
		ctype string
	)
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case dir == dirHLS && strings.HasSuffix(name, ".ts"):
		base := strings.TrimSuffix(name, ".ts")
		if strings.Contains(base, "-") {
			if track, seq, ok := parsePair(base, 64); ok {
				body, ctype = p.st.variantTS(int(track), seq), typeTS
			}
		} else if seq, ok := ParseUint(base, 64); ok {
			body, ctype = p.st.segmentTS(seq), typeTS
		}
	case dir == dirCMAF && strings.HasPrefix(name, "init-") && strings.HasSuffix(name, ".mp4"):
		if track, epoch, ok := parsePair(strings.TrimSuffix(strings.TrimPrefix(name, "init-"), ".mp4"), 32); ok {
			body, ctype = p.st.init(int(track), uint32(epoch)), typeInit
		}
	case dir == dirCMAF && strings.HasSuffix(name, ".m4s"):
		if track, n, ok := parsePair(strings.TrimSuffix(name, ".m4s"), 64); ok {
			body, ctype = p.st.part(int(track), n), typeM4S
		}
	}
	return body, ctype, body != nil
}

// parsePair parses "{track}-{b}" with a track below 2^31 and b below 2^bits.
func parsePair(s string, bits int) (track, b uint64, ok bool) {
	ts, bs, found := strings.Cut(s, "-")
	if !found {
		return 0, 0, false
	}
	track, ok1 := ParseUint(ts, 31)
	b, ok2 := ParseUint(bs, bits)
	return track, b, ok1 && ok2
}

// ParseUint parses a canonical decimal number of at most bits bits: digits only, no sign and no leading zero.
// The DVR's handler and query parser use it too.
func ParseUint(s string, bits int) (uint64, bool) {
	v, err := strconv.ParseUint(s, 10, bits)
	if err != nil || strconv.FormatUint(v, 10) != s {
		return 0, false
	}
	return v, true
}
