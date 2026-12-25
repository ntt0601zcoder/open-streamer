// Package httpts serves a stream as one continuous MPEG-TS response at
// /live/{stream}/stream.ts.
//
// Each request subscribes to the stream's hub with hub.SubscribeCached, so it
// starts at the cached GOP, and keeps one TS muxer for its life
// (internal/output/tsstream). The response starts after one second of stream
// time has been buffered, so the muxer is built with every track that starts
// together; a track that joins later is added to the program with fresh
// tables. After frames are lost to a slow client the response resumes at a
// keyframe, with fresh tables and the discontinuity indicator. A configured
// track whose codec changes ends the response, and so do a closed
// subscription, a gone client and a write that misses its deadline. Media
// timing comes only from frame timestamps; wallclock sets write deadlines.
//
// With a sessions.Service (HandlerWith) every request of a served stream
// goes through its play gate, and each GET is one session, whose bytes are
// the response's and which a kick ends. The service's player limits hold
// too: a GET over one is 503 with a Retry-After.
package httpts

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/tsstream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
)

const (
	defaultQueue        = 1024
	defaultWriteTimeout = 10 * time.Second
	// prebuffer is the stream time buffered before the response starts.
	prebuffer   = media.ClockRate
	contentType = "video/mp2t"
	// maxTracks bounds track indexes, as in tsstream.
	maxTracks = tsstream.MaxTracks
	// endedLeft is a session's end reason when the client went first.
	endedLeft = "left"
)

// The headers and body of a refusal, as the HLS and DASH gate answers it
// (sessions.Service.HTTP). Each slice is full (len == cap), so a later Add
// copies it rather than writing into another response's header.
var (
	hdrAnyOrigin  = []string{"*"}
	hdrExpose     = []string{"Content-Length, Content-Range"}
	hdrNoStore    = []string{"no-store"}
	hdrText       = []string{"text/plain; charset=utf-8"}
	hdrNoSniff    = []string{"nosniff"}
	hdrRetryAfter = []string{"10"} // seconds
	bodyForbidden = []byte("forbidden\n")
	bodyTooMany   = []byte("too many players\n")
)

// Handler serves /live/{stream}/stream.ts for every stream that lookup
// finds, and 404 otherwise. Each request subscribes with
// hub.SubscribeCached(name, queue) (0 means 1024): a queue of at least the
// given length that always holds the cached GOP.
func Handler(lookup func(stream string) (*hub.Hub, bool), queue int) http.Handler {
	return HandlerWith(lookup, queue, nil, nil)
}

// HandlerWith is Handler with the play gate and session tracking of svc and
// the logger of the warnings (a track that MPEG-TS cannot carry); either may
// be nil. A request is secure when r.TLS is not nil.
//
// A stream lookup does not find is 404 before the gate is asked. A GET or
// HEAD the gate refuses is 403 "forbidden\n" with no-store, and subscribes
// to nothing. An admitted GET over a player limit of svc is 503 "too many
// players\n" with a Retry-After; a HEAD holds no connection and is not
// counted. Each other admitted GET opens a session, which counts the bytes
// written and ends with the response: "left" when the client went first,
// else tsstream's Ended word; a kick ends the response.
func HandlerWith(lookup func(stream string) (*hub.Hub, bool), queue int, svc *sessions.Service, log *slog.Logger) http.Handler {
	return newHandler(lookup, queue, defaultWriteTimeout, svc, log)
}

// handler serves the streams; timeout is the deadline of every write.
type handler struct {
	lookup  func(stream string) (*hub.Hub, bool)
	queue   int
	timeout time.Duration
	svc     *sessions.Service // nil: no gate, no sessions
	log     *slog.Logger
}

func newHandler(lookup func(stream string) (*hub.Hub, bool), queue int, timeout time.Duration, svc *sessions.Service, log *slog.Logger) http.Handler {
	if queue <= 0 {
		queue = defaultQueue
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	h := &handler{lookup: lookup, queue: queue, timeout: timeout, svc: svc, log: log}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /live/{stream}/stream.ts", h.serve)
	return mux
}

func (h *handler) serve(w http.ResponseWriter, r *http.Request) {
	served := r.PathValue("stream")
	hb, ok := h.lookup(served)
	if !ok || hb == nil {
		http.NotFound(w, r)
		return
	}
	var grant sessions.Grant
	if h.svc != nil {
		g, err := h.svc.Authorize(sessions.Request{
			Output:    sessions.HTTPTS,
			Served:    served,
			Query:     sessions.QueryOf(r.URL.RawQuery),
			Remote:    h.svc.ClientIP(r),
			Secure:    r.TLS != nil,
			UserAgent: r.UserAgent(),
			Referer:   r.Referer(),
		})
		if err != nil {
			// A stream that stopped since the lookup is unknown, as the
			// gate's refusal of a name no stream serves does not say.
			if hb, ok := h.lookup(served); !ok || hb == nil {
				http.NotFound(w, r)
				return
			}
			refuse(w, http.StatusForbidden, bodyForbidden)
			return
		}
		grant = g
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodHead {
		return
	}
	seat, err := h.svc.Take(grant) // nil without a service
	if err != nil {
		w.Header()["Retry-After"] = hdrRetryAfter
		refuse(w, http.StatusServiceUnavailable, bodyTooMany)
		return
	}
	defer seat.Free()
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	sess := h.svc.Open(grant, sessions.Detail{}, cancel) // nil without a service
	sink := &sink{w: w, rc: http.NewResponseController(w), sess: sess}
	// Stream ends are not errors worth reporting here: the client is gone or
	// the stream finished, and the response simply stops. The session says
	// why; after a kick CloseWith is a no-op and session.ended says kicked.
	st, err := tsstream.Stream(ctx, hb, "httpts "+r.RemoteAddr, sink,
		tsstream.Options{
			Queue: h.queue, Prebuffer: prebuffer, WriteTimeout: h.timeout,
			Logger: h.log.With("output", string(sessions.HTTPTS), "stream", served),
		})
	sess.CloseWith(endReason(r.Context(), st.Ended, err))
}

// endReason is a session's end reason: endedLeft when the request's context
// ended and tsstream saw it, or a write failed on the gone client; else
// tsstream's own Ended word. A missed write deadline is a stalled client,
// not a gone one, and stays EndedError although net/http has cancelled the
// request's context by the time the write returns.
func endReason(req context.Context, ended string, err error) string {
	if req.Err() == nil {
		return ended
	}
	switch ended {
	case tsstream.EndedContext:
		return endedLeft
	case tsstream.EndedError:
		if !errors.Is(err, os.ErrDeadlineExceeded) {
			return endedLeft
		}
	}
	return ended
}

// refuse writes a refusal, the gate's 403 or a player limit's 503, with the
// CORS headers of the HLS and DASH gate's refusal, and no caching.
func refuse(w http.ResponseWriter, status int, body []byte) {
	h := w.Header()
	h["Access-Control-Allow-Origin"] = hdrAnyOrigin
	h["Access-Control-Expose-Headers"] = hdrExpose
	h["Cache-Control"] = hdrNoStore
	h["Content-Type"] = hdrText
	h["X-Content-Type-Options"] = hdrNoSniff
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

// sink adapts a response writer to tsstream.Sink; deadlines and flushes the
// writer does not support are no-ops. It counts what it writes to sess,
// which may be nil.
type sink struct {
	w    http.ResponseWriter
	rc   *http.ResponseController
	sess *sessions.Session
}

// Write writes p to the response and counts the bytes written.
func (s *sink) Write(p []byte) (int, error) {
	n, err := s.w.Write(p)
	s.sess.Add(n)
	return n, err //nolint:wrapcheck // Passed through to the client.
}

// SetWriteDeadline sets the response write deadline when the writer supports it.
func (s *sink) SetWriteDeadline(t time.Time) error {
	if err := s.rc.SetWriteDeadline(t); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err //nolint:wrapcheck // Wrapped by tsstream.
	}
	return nil
}

// Flush flushes the response when the writer supports it.
func (s *sink) Flush() error {
	if err := s.rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return err //nolint:wrapcheck // Wrapped by tsstream.
	}
	return nil
}
