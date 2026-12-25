package dvr

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// The content types of the files the handler serves, as live's.
const (
	typeM3U8 = "application/vnd.apple.mpegurl"
	typeMPD  = "application/dash+xml"
	typeInit = "video/mp4"
	typeM4S  = "video/iso.segment"
)

const (
	// defaultWriteTimeout bounds writing one response, as live's: a client that stops reading cannot hold a handler
	// and an open file forever.
	defaultWriteTimeout = 10 * time.Second
	// rollingTTL is how long a rolling playlist or MPD is kept (R-DV22).
	rollingTTL = time.Second
	// maxBuilds bounds the playlists and MPDs built at once across the library: an uncached build of a long range
	// over many sealed chunks costs a few hundred ms of a core and tens of MiB (the final review's I-2).
	maxBuilds = 4
)

// errBusy is the 503's text for a request whose context ended while it waited for a build slot.
var errBusy = errors.New("dvr: busy")

// fileKind is the kind of a file under /dvr/{stream}/.
type fileKind int

const (
	fileMaster    fileKind = iota // index.m3u8
	fileRendition                 // v{rank}.m3u8, a0.m3u8
	fileMPD                       // index.mpd
	fileInit                      // init-{track}-{period}.mp4
	filePart                      // {track}-{n}.m4s
)

// fileName is a parsed file name.
type fileName struct {
	kind      fileKind
	rendition string // fileRendition
	track     int    // fileInit, filePart
	n         uint64 // filePart
	period    uint32 // fileInit
}

// parseFile parses a file name the handler serves (R-DV11); ok false for any other. Numbers are canonical decimal
// (live.ParseUint: digits only, no leading zero): a track below 2^31, a period below 2^32, n below 2^64, a rank
// below 2^31.
func parseFile(name string) (fileName, bool) {
	switch {
	case name == "index.m3u8":
		return fileName{kind: fileMaster}, true
	case name == "index.mpd":
		return fileName{kind: fileMPD}, true
	case name == audioRendition+".m3u8":
		return fileName{kind: fileRendition, rendition: audioRendition}, true
	case strings.HasPrefix(name, "init-") && strings.HasSuffix(name, ".mp4"):
		ts, ps, found := strings.Cut(strings.TrimSuffix(strings.TrimPrefix(name, "init-"), ".mp4"), "-")
		track, ok1 := live.ParseUint(ts, 31)
		period, ok2 := live.ParseUint(ps, 32)
		if !found || !ok1 || !ok2 {
			return fileName{}, false
		}
		return fileName{kind: fileInit, track: int(track), period: uint32(period)}, true
	case strings.HasPrefix(name, "v") && strings.HasSuffix(name, ".m3u8"):
		rank := strings.TrimSuffix(name[1:], ".m3u8")
		if _, ok := live.ParseUint(rank, 31); !ok {
			return fileName{}, false
		}
		return fileName{kind: fileRendition, rendition: "v" + rank}, true
	case strings.HasSuffix(name, ".m4s"):
		ts, ns, found := strings.Cut(strings.TrimSuffix(name, ".m4s"), "-")
		track, ok1 := live.ParseUint(ts, 31)
		n, ok2 := live.ParseUint(ns, 64)
		if !found || !ok1 || !ok2 {
			return fileName{}, false
		}
		return fileName{kind: filePart, track: int(track), n: n}, true
	}
	return fileName{}, false
}

// handler serves /dvr/{stream}/{file} from a library.
type handler struct {
	l       *Library
	allow   func(stream, file string) bool
	timeout time.Duration
	mux     *http.ServeMux
	builds  atomic.Uint64 // the cache misses that selected a run to build from (test support: TestPlaylistCache)
	onBuild func()        // test support: called in each build, with its slot held; nil in production
}

// Handler serves /dvr/{stream}/{file} (R-DV11) for every stream allow accepts; allow is asked with the stream and the
// file name before anything is read. It answers 404 for an unknown stream or file and for a request that lists
// nothing, 400 for a bad query, 302 for a range that is not final, and sets the CORS headers the live handler sets.
// The 302's Location is the request's path and its whole query with only from and dur replaced or appended (R-DV11).
// The server registers it on the media mux through M6.4's gate (Task 12).
//
// A playlist or MPD is built from the run selectRun chooses and kept in the library's cache (R-DV22); a response,
// built or kept, notes the span it lists for retention's grace (served). At most maxBuilds builds run at once in a
// library; a request waits for a slot under its own context, and is answered 503 when that context ends first. A segment or init is read from the chunk
// that holds it, at the span its index names, opened without following a link; no request string is ever part of a
// path. A request waits for the recording's open under its own context, and is answered 503 when that context ends
// first. A closed library still answers from what it knew.
func (l *Library) Handler(allow func(stream, file string) bool) http.Handler {
	return newHandler(l, allow, defaultWriteTimeout)
}

// newHandler is Handler with the write deadline of each response; Handler uses 10 s, as live's.
func newHandler(l *Library, allow func(stream, file string) bool, timeout time.Duration) http.Handler {
	h := &handler{l: l, allow: allow, timeout: timeout, mux: http.NewServeMux()}
	h.mux.HandleFunc("GET /dvr/{stream}/{file}", h.get)
	h.mux.HandleFunc("OPTIONS /dvr/{stream}/{file}", func(w http.ResponseWriter, _ *http.Request) {
		hd := w.Header()
		hd.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		hd.Set("Access-Control-Allow-Headers", "Range")
		hd.Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
	})
	return h
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hd := w.Header()
	hd.Set("Access-Control-Allow-Origin", "*")
	hd.Set("Access-Control-Expose-Headers", "Content-Length, Content-Range")
	h.mux.ServeHTTP(w, r)
}

func (h *handler) get(w http.ResponseWriter, r *http.Request) {
	stream, name := r.PathValue("stream"), r.PathValue("file")
	f, ok := parseFile(name)
	if !ok || !spec.ValidName(stream) || !h.allow(stream, name) {
		http.NotFound(w, r)
		return
	}
	var req Request
	switch f.kind {
	case fileMaster, fileRendition, fileMPD:
		var err error
		if req, err = ParseRequest(r.URL.Query()); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
	case fileInit, filePart:
	}
	rec, lang, ok := h.l.recording(stream)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if !wait(r.Context(), rec) {
		http.Error(w, errOpening.Error(), http.StatusServiceUnavailable) // the client is gone, or its context ended
		return
	}
	switch f.kind {
	case fileMaster, fileRendition, fileMPD:
		h.playlist(w, r, rec, stream, name, lang, f, req)
	case fileInit, filePart:
		h.media(w, r, rec, f)
	}
}

// playlist answers a playlist or an MPD.
func (h *handler) playlist(w http.ResponseWriter, r *http.Request, rec *recording, stream, name, lang string, f fileName, req Request) {
	final, redirect, ok := resolve(rec, req)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if redirect {
		w.Header().Set("Location", redirectURL(r.URL, final))
		w.WriteHeader(http.StatusFound)
		return
	}
	ctype := typeM3U8
	if f.kind == fileMPD {
		ctype = typeMPD
	}
	now := h.l.now()
	query := final.Query()
	key := stream + "/" + name + "?" + query + "#" + lang // a stream name, a file name and a query hold neither '?' nor '#' unescaped
	stamped := final.Rolling && f.kind == fileMPD         // its publishTime and UTCTiming are the response's
	if body, span, ok := h.l.bodies.get(key, now); ok {
		rec.served(span, final.Rolling)
		h.writeBody(w, r, ctype, body, stamped, now)
		return
	}
	select {
	case h.l.buildSlots <- struct{}{}:
	case <-r.Context().Done():
		w.Header().Set("Retry-After", "1")
		http.Error(w, errBusy.Error(), http.StatusServiceUnavailable)
		return
	}
	now = h.l.now()
	body, ok := func() ([]byte, bool) {
		defer func() { <-h.l.buildSlots }() // released before the response is written: a slow client holds no slot
		return h.build(rec, f, final, key, query, lang, stamped, now)
	}()
	if !ok {
		http.NotFound(w, r)
		return
	}
	h.writeBody(w, r, ctype, body, stamped, now)
}

// build returns the body of a playlist or an MPD, kept in the library's cache, and notes the span it lists (served);
// ok false when it lists nothing. A body that a request with the same key built while this one waited for its slot is
// taken from the cache. The caller holds a build slot.
func (h *handler) build(rec *recording, f fileName, final Request, key, query, lang string, stamped bool, now time.Time) ([]byte, bool) {
	if body, span, ok := h.l.bodies.get(key, now); ok {
		rec.served(span, final.Rolling)
		return body, true
	}
	h.builds.Add(1)
	if h.onBuild != nil {
		h.onBuild()
	}
	cuts := rec.cutCount()
	first, last, ok := selectRun(rec, final, now)
	if !ok {
		return nil, false
	}
	win, ok := rec.run(first, last)
	if !ok {
		return nil, false
	}
	var body []byte
	switch f.kind {
	case fileMaster:
		body = buildMaster(win, query, lang)
	case fileRendition:
		body = buildRendition(win, f.rendition, !final.Rolling)
	case fileMPD:
		at := now
		if stamped {
			at = mpdStamp
		}
		body = buildMPD(win, final, at, lang)
	case fileInit, filePart:
	}
	if body == nil {
		return nil, false
	}
	span := wallSpan(win)
	rec.served(span, final.Rolling)
	if final.Rolling {
		h.l.bodies.put(key, now, rollingTTL, nil, body, span)
	} else if valid := rec.keeps(first, last, cuts); valid != nil {
		h.l.bodies.put(key, now, 0, valid, body, span)
	}
	return body, true
}

// writeBody answers with a playlist or an MPD; a rolling MPD's (stamped) gets now as its publishTime and UTCTiming.
func (h *handler) writeBody(w http.ResponseWriter, r *http.Request, ctype string, body []byte, stamped bool, now time.Time) {
	if stamped {
		body = stampMPD(body, now)
	}
	h.write(w, r, ctype, body)
}

// media answers an init or a part from the chunk that holds it.
func (h *handler) media(w http.ResponseWriter, r *http.Request, rec *recording, f fileName) {
	var (
		path  string
		sp    span
		ok    bool
		ctype string
	)
	switch f.kind {
	case fileInit:
		path, sp, ok = rec.locateInit(r.Context(), f.track, f.period)
		ctype = typeInit
	case filePart:
		path, sp, ok = rec.locatePart(f.track, f.n)
		ctype = typeM4S
	case fileMaster, fileRendition, fileMPD:
	}
	if !ok {
		http.NotFound(w, r)
		return
	}
	fh, err := h.l.fs.OpenFile(path, os.O_RDONLY|oNoFollow, 0) // never through a planted link (Task 5's review)
	if err != nil {
		http.NotFound(w, r) // deleted since it was located
		return
	}
	defer func() { _ = fh.Close() }() // read only
	if size, err := fileSize(fh); err != nil || sp.Off+sp.Len > size {
		http.NotFound(w, r)
		return
	}
	if !h.deadline(w, live.WriteTimeout(h.timeout, rec.longestSegment())) {
		return
	}
	w.Header().Set("Content-Type", ctype)
	http.ServeContent(w, r, "", time.Time{}, io.NewSectionReader(fh, sp.Off, sp.Len))
}

// write answers with body, honouring HEAD and Range requests, under the write deadline.
func (h *handler) write(w http.ResponseWriter, r *http.Request, ctype string, body []byte) {
	if !h.deadline(w, h.timeout) {
		return
	}
	w.Header().Set("Content-Type", ctype)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// deadline sets the response's write deadline, timeout from now; false when the connection refused it.
func (h *handler) deadline(w http.ResponseWriter, timeout time.Duration) bool {
	err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(timeout))
	return err == nil || errors.Is(err, http.ErrNotSupported)
}

// mpdStamp stands for the response's time in a rolling MPD as it is kept: a kept body is up to 1 s old, and a client
// that sets its clock from UTCTiming would jitter by that much. stampMPD writes the response's time in its place. No
// other time in an MPD is in year 1.
var (
	mpdStamp     = time.Date(1, time.January, 1, 0, 0, 0, 1, time.UTC)
	mpdStampText = []byte(mpdStamp.Format(time.RFC3339Nano))
)

// stampMPD returns a kept rolling MPD with now as its publishTime and its UTCTiming value.
func stampMPD(body []byte, now time.Time) []byte {
	return bytes.ReplaceAll(body, mpdStampText, []byte(now.UTC().Format(time.RFC3339Nano)))
}

// redirectURL returns u with from and dur set as r says and every other query key kept, in its order: the path as
// requested and the raw query with the value of each from and dur key replaced, and dur appended when it has none.
// Every other pair is kept as it was written, so its escaping is unchanged.
func redirectURL(u *url.URL, r Request) string {
	from := "from=" + strconv.FormatInt(r.From.Unix(), 10)
	dur := "dur=" + strconv.FormatInt(int64(r.Dur/time.Second), 10)
	var pairs []string
	hasFrom, hasDur := false, false
	for kv := range strings.SplitSeq(u.RawQuery, "&") {
		if kv == "" {
			continue
		}
		k, _, _ := strings.Cut(kv, "=")
		if key, err := url.QueryUnescape(k); err == nil {
			k = key
		}
		switch k {
		case "from":
			kv, hasFrom = from, true
		case "dur":
			kv, hasDur = dur, true
		}
		pairs = append(pairs, kv)
	}
	if !hasFrom {
		pairs = append(pairs, from)
	}
	if !hasDur {
		pairs = append(pairs, dur)
	}
	return u.EscapedPath() + "?" + strings.Join(pairs, "&")
}
