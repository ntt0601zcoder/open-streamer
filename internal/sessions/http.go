package sessions

import (
	"errors"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

// rewriteWriteTimeout bounds writing a rewritten playlist: the packager's
// own deadline was set on the wrapper's buffer, and the media server has
// no WriteTimeout (R-SE6).
const rewriteWriteTimeout = 10 * time.Second

// Target is what a media HTTP request asks for.
type Target struct {
	Served    string
	Output    Output // HLS or DASH for a playlist, a manifest and a file only one of them has
	Shared    bool   // a cmaf segment or init: HLS and DASH both serve it (Output is ignored; R-SE7)
	Playlist  bool   // a .m3u8 or .mpd: a GET of it opens a session, and it is rewritten under play_auth
	Timeshift bool   // a /dvr/ file: a session of its own (R-SE20)
}

// The headers of the wrapper's own answers. Each slice is full (len ==
// cap), so a later Add copies it rather than writing into another
// response's header.
var (
	hdrAnyOrigin  = []string{"*"}
	hdrExpose     = []string{"Content-Length, Content-Range"} // the packager's
	hdrNoStore    = []string{"no-store"}
	hdrNoReferrer = []string{"no-referrer"}
	hdrText       = []string{"text/plain; charset=utf-8"}
	hdrNoSniff    = []string{"nosniff"}

	bodyForbidden = []byte("forbidden\n")
	bodyNotFound  = []byte("404 page not found\n")
	bodyInternal  = []byte("internal server error\n")
)

// HTTP serves one HLS or DASH request through the gate and the tracker
// (R-SE6, R-SE7), then next. The request is secure when r.TLS is not nil.
// An OPTIONS request, and every request on a nil *Service, goes to next
// untouched.
//
// A name no stream serves (the stream stopped after the route looked) is
// answered 404 without next and counts nothing. A refusal is R-SE9's 403.
// Only a GET is counted, and only when next answered below 400: a GET of a
// playlist opens the viewer's session, any other file adds its bytes to the
// viewer's session (on a Shared file, the one of hls and dash seen last).
func (s *Service) HTTP(w http.ResponseWriter, r *http.Request, t Target, next http.Handler) {
	s.HTTPWith(w, r, t, next, nil)
}

// The reasons HTTPWith's failed is called with.
const (
	RewriteSize     = "size"     // the playlist is larger than the rewriter takes
	RewriteContent  = "content"  // the playlist holds what the rewriter does not rewrite
	RewriteDeadline = "deadline" // no write deadline could be set for the answer
)

// HTTPWith is HTTP with failed, which may be nil, called after the answer
// for each playlist answered 500 because it could not be served with its
// token safely (R-SE6), with RewriteSize, RewriteContent or
// RewriteDeadline. It is given nothing of the request: no URL, query or
// token.
func (s *Service) HTTPWith(w http.ResponseWriter, r *http.Request, t Target, next http.Handler, failed func(why string)) {
	if s == nil || r.Method == http.MethodOptions {
		next.ServeHTTP(w, r)
		return
	}
	remote := s.ClientIP(r)
	out := t.Output
	if t.Shared {
		out = HLS // a token refusal of a shared file counts under hls (R-SE7)
	}
	a, ok := s.admit(t.Served, out, t.Timeshift, r.URL.RawQuery, remote, r.TLS != nil, !t.Shared, r.UserAgent(), r.Referer())
	if !ok {
		answer(w, http.StatusNotFound, bodyNotFound)
		return
	}
	if a.reason != "" {
		s.refuse(a, out)
		answer(w, http.StatusForbidden, bodyForbidden)
		return
	}
	ip := remote.Addr()
	v := s.viewerOf(t.Served, t.Timeshift, ip, r.Header.Get("User-Agent"), a.g.tag)

	// R-SE7's hold rule on a shared file: refused when the viewer is held
	// on either output and has no live session on the other. The holds are
	// read with no lock, and the sessions in the one acquisition of the
	// viewer's shard that also attributes the request.
	var (
		pre    *Session
		looked bool
	)
	if t.Shared && s.holds.m.Load() != nil {
		heldHLS := s.held(s.holdOf(a.g.Stream, HLS, ip, a.g.tag))
		heldDASH := s.held(s.holdOf(a.g.Stream, DASH, ip, a.g.tag))
		if heldHLS || heldDASH {
			h, d := s.pairOf(v)
			if (heldHLS && d == nil) || (heldDASH && h == nil) {
				counted := HLS
				if !heldHLS {
					counted = DASH
				}
				s.refuse(admission{g: a.g, reason: refuseHeld}, counted)
				answer(w, http.StatusForbidden, bodyForbidden)
				return
			}
			pre, looked = lastSeen(h, d), true
		}
	}

	var n, status int
	if t.Playlist && a.token != "" {
		// Under play_auth, or with a token that verifies on an open stream
		// (so its holder plays on when play_auth is turned on), every URI
		// of the playlist carries the request's token.
		var why string
		n, status, why = serveRewritten(w, r, a.token, out == DASH, next)
		if why != "" && failed != nil {
			failed(why)
		}
	} else {
		cw := countWriters.Get().(*countWriter)
		cw.ResponseWriter, cw.status, cw.n = w, 0, 0
		next.ServeHTTP(cw, r)
		n, status = cw.n, cw.status
		cw.ResponseWriter = nil
		countWriters.Put(cw)
	}
	if status == 0 {
		status = http.StatusOK
	}
	if r.Method != http.MethodGet || status >= http.StatusBadRequest {
		return
	}
	var x *Session
	switch {
	case t.Shared:
		if !looked {
			pre = lastSeen(s.pairOf(v))
		}
		x = pre
	case t.Playlist:
		g := a.g
		g.Remote = netip.AddrPortFrom(ip, 0)
		x = s.openInferred(httpKey{v: v, out: out}, g)
		if x == nil {
			return // untracked, past MaxSessions
		}
	default:
		x = s.inferredOf(httpKey{v: v, out: out})
	}
	if x == nil {
		s.unattributedRequest()
		return
	}
	x.Add(n)
}

// answer writes the wrapper's own answer: code with body, the CORS headers
// the packager's answers carry, and no caching.
func answer(w http.ResponseWriter, code int, body []byte) {
	h := w.Header()
	h["Access-Control-Allow-Origin"] = hdrAnyOrigin
	h["Access-Control-Expose-Headers"] = hdrExpose
	h["Cache-Control"] = hdrNoStore
	h["Content-Type"] = hdrText
	h["X-Content-Type-Options"] = hdrNoSniff
	w.WriteHeader(code)
	_, _ = w.Write(body)
}

// serveRewritten serves a playlist with tok on every URI (R-SE6): next
// answers a clone of r without Range and conditional headers into a buffer
// of at most maxRewrite, and a 200 is rewritten and written whole under a
// write deadline of its own, with no-store and no-referrer. Another status
// is passed on with next's headers; a redirect also gets no-store. It
// returns the body bytes written, the status and, for a 500 of its own,
// why.
func serveRewritten(w http.ResponseWriter, r *http.Request, tok string, mpd bool, next http.Handler) (n, status int, why string) {
	r2 := r.Clone(r.Context())
	for k := range r2.Header {
		if k == "Range" || strings.HasPrefix(k, "If-") {
			delete(r2.Header, k)
		}
	}
	b := bufWriters.Get().(*bufWriter)
	defer b.release()
	next.ServeHTTP(b, r2)
	status = b.status
	if status == 0 {
		status = http.StatusOK
	}
	if b.over {
		answer(w, http.StatusInternalServerError, bodyInternal)
		return 0, http.StatusInternalServerError, RewriteSize
	}
	h := w.Header()
	if status != http.StatusOK {
		for k, v := range b.h {
			h[k] = v
		}
		if status >= 300 && status < 400 {
			// A redirect's Location keeps the request's query, token included (a DVR range's 302): no cache keeps
			// it. It gets no Referrer-Policy: a browser applies a redirect's to the request that follows it, and
			// no-referrer would take away the page's Referer, which a policy's allowed_domains needs. No Referer
			// carries the token without it: the request that follows names the page, never the redirected URL,
			// and a DVR range's Location is a path of this server.
			h["Cache-Control"] = hdrNoStore
		}
		w.WriteHeader(status)
		n, _ = w.Write(b.body)
		return n, status, ""
	}
	out := rewriteBufs.Get().(*[]byte)
	defer func() {
		if cap(*out) <= maxPooled {
			rewriteBufs.Put(out)
		}
	}()
	body, err := rewrite(*out, b.body, tok, mpd)
	if err != nil {
		answer(w, http.StatusInternalServerError, bodyInternal)
		return 0, http.StatusInternalServerError, RewriteContent
	}
	*out = body
	// The deadline first: when it cannot be set, the answer is a 500, not
	// next's headers with a length and no body.
	err = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(rewriteWriteTimeout))
	if err != nil && !errors.Is(err, http.ErrNotSupported) {
		answer(w, http.StatusInternalServerError, bodyInternal)
		return 0, http.StatusInternalServerError, RewriteDeadline
	}
	for k, v := range b.h {
		h[k] = v
	}
	h.Del("Accept-Ranges")
	h.Del("Content-Range")
	h.Del("Etag")
	h.Del("Last-Modified")
	h["Cache-Control"] = hdrNoStore
	h["Referrer-Policy"] = hdrNoReferrer
	if r.Method == http.MethodHead {
		h.Del("Content-Length")
	} else {
		h.Set("Content-Length", strconv.Itoa(len(body)))
	}
	w.WriteHeader(http.StatusOK)
	if r.Method == http.MethodHead {
		return 0, http.StatusOK, ""
	}
	n, _ = w.Write(body)
	return n, http.StatusOK, ""
}

// countWriter counts what next writes, and its status. It unwraps to the
// real writer, so http.NewResponseController reaches it.
type countWriter struct {
	http.ResponseWriter
	status int
	n      int
}

var countWriters = sync.Pool{New: func() any { return new(countWriter) }}

// WriteHeader records the first final status.
func (c *countWriter) WriteHeader(code int) {
	if c.status == 0 && code >= http.StatusOK {
		c.status = code
	}
	c.ResponseWriter.WriteHeader(code)
}

// Write counts the bytes written.
func (c *countWriter) Write(p []byte) (int, error) {
	if c.status == 0 {
		c.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(p)
	c.n += n
	return n, err
}

// Flush flushes the real writer, when it can.
func (c *countWriter) Flush() { _ = http.NewResponseController(c.ResponseWriter).Flush() }

// Unwrap returns the real writer.
func (c *countWriter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// maxPooled is the largest buffer the wrapper's pools keep: a rare large
// playlist does not pin its memory.
const maxPooled = 1 << 20

// rewriteBufs are the buffers rewritten playlists are made in.
var rewriteBufs = sync.Pool{New: func() any { return new([]byte) }}

// bufWriter holds next's answer to a playlist the wrapper rewrites. It
// does not unwrap: a deadline next sets is set on nothing.
type bufWriter struct {
	h      http.Header
	status int
	body   []byte
	over   bool
}

var bufWriters = sync.Pool{New: func() any { return &bufWriter{h: http.Header{}} }}

// release resets b and puts it back in its pool. The header's values were
// handed to the response, so only its keys are dropped.
func (b *bufWriter) release() {
	clear(b.h)
	b.status, b.over = 0, false
	if cap(b.body) > maxPooled {
		b.body = nil
	}
	b.body = b.body[:0]
	bufWriters.Put(b)
}

// Header returns the buffered header.
func (b *bufWriter) Header() http.Header { return b.h }

// WriteHeader records the first final status.
func (b *bufWriter) WriteHeader(code int) {
	if b.status == 0 && code >= http.StatusOK {
		b.status = code
	}
}

// Write buffers p, up to maxRewrite in all.
func (b *bufWriter) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	if b.over || len(b.body)+len(p) > maxRewrite {
		b.over = true
		return 0, errRewriteSize
	}
	b.body = append(b.body, p...)
	return len(p), nil
}
