package autopublish

import (
	"net"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// RTMP returns the publish resolver of the RTMP and RTMPS listeners
// (rtmpsrv.Registry.RegisterResolver).
func (s *Service) RTMP() rtmpsrv.PublishResolver { return rtmpResolver{s: s} }

// rtmpResolver is the RTMP adapter: it resolves a publish path to a sink
// of one publisher.
type rtmpResolver struct{ s *Service }

// Resolve resolves path; a refusal is the listener's unknown path. A sink
// the listener drops without an offer (a late Resolve after the
// resolver's unregister, a publisher that failed before the offer) holds
// nothing: a runtime stream it made is idle from its creation and is
// reaped.
func (r rtmpResolver) Resolve(path, query string, remote net.Addr, secure bool) (rtmpsrv.PublishSink, bool) {
	t, err := r.s.Resolve(Request{
		Protocol: sessions.RTMP, Path: path, Query: sessions.QueryOf(query),
		Remote: sessions.RemoteOf(remote), Secure: secure,
	})
	if err != nil {
		return nil, false
	}
	return rtmpSink{s: r.s, t: t}, true
}

// rtmpSink is the sink of one resolved RTMP publisher.
type rtmpSink struct {
	s *Service
	t Ticket
}

// Busy is the slot's Busy, except for a grant with a token ID, which may
// replace a parked publisher of the same ID: the offer decides. The
// listener asks it once per sink and rejects a busy one without an
// offer, so a true answer is counted busy here.
func (k rtmpSink) Busy(time.Time) bool {
	busy := !replaces(k.t.Grant) && k.s.reg.Busy(k.t.Name)
	if busy {
		k.s.sess.CountRefusedPublish(k.t.Grant.Output, refuseBusy)
	}
	return busy
}

// Offer publishes conn's publisher. A refusal closes it and is false;
// the listener then closes conn again, which is harmless.
func (k rtmpSink) Offer(conn *rtmp.ServerConn) bool {
	p := publish.NewRTMP(conn)
	if err := k.s.Publish(k.t, p); err != nil {
		_ = p.Close()
		return false
	}
	return true
}
