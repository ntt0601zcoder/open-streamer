package autopublish

import (
	"context"
	"errors"

	"github.com/ntt0601zcoder/open-streamer/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtsp"
)

// notFound is an ANNOUNCE refusal answered 404 (rtsp.RecordRefusal): an
// unknown path or a taken name.
type notFound struct{}

// Status is 404.
func (notFound) Status() int { return 404 }

// Announce decides an ANNOUNCE (rtspplay.Options.Announce): its grant is
// the Ticket, which the record session carries to Record. An unknown path
// or a taken name is refused 404; every other refusal 403.
func (s *Service) Announce(req rtsp.AuthRequest) (grant any, ok bool) {
	t, err := s.Resolve(Request{
		Protocol: sessions.RTSP, Path: req.Path, Query: sessions.QueryOf(req.Query),
		Remote: sessions.RemoteOf(req.Remote), Secure: req.TLS,
	})
	switch {
	case err == nil:
		return t, true
	case errors.Is(err, ErrUnknown), errors.Is(err, ErrTaken):
		return notFound{}, false
	default:
		return nil, false
	}
}

// Recorder returns the recorder of the RTSP server's record sessions
// (rtspplay.Options.Record).
func (s *Service) Recorder() rtsp.Recorder { return recorder{s: s} }

// recorder is the RTSP adapter.
type recorder struct{ s *Service }

// Record publishes the record session sess with the Ticket its ANNOUNCE
// was granted, and returns when its publisher ends or ctx does (the
// session ended): the server then ends the session. A session without a
// Ticket, or whose offer is refused, returns at once.
func (r recorder) Record(ctx context.Context, sess *rtsp.ServerSession) {
	t, ok := sess.Grant().(Ticket)
	if !ok {
		return
	}
	p := publish.NewRTP(sess) //nolint:contextcheck // the pump outlives Record: it ends at Close or with the session, and ctx ending closes it below
	if r.s.Publish(t, p) != nil {
		_ = p.Close()
		return
	}
	select {
	case <-p.Done():
	case <-ctx.Done():
		_ = p.Close()
	}
}
