package publish

import "github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"

// announcer is a record session that knows its announced SDP, as
// *rtsp.ServerSession does.
type announcer interface {
	Announced() rtsp.Description
}

// Announced returns the session description an RTSP record publisher's
// session announced: p is NewRTP's publisher, or a handle of it, whose
// RecordSource has an Announced method (*rtsp.ServerSession has). A
// publisher of another kind that has the method itself (a test's fake) is
// asked directly. ok is false for any other publisher: the publish://
// reader needs the SDP to read RTP, and the units carry only packets.
func Announced(p Publisher) (desc rtsp.Description, ok bool) {
	if h, isHandle := p.(*handle); isHandle {
		p = h.pub
	}
	switch c := p.(type) {
	case *rtpPub:
		a, isAnnouncer := c.sess.(announcer)
		if !isAnnouncer {
			return rtsp.Description{}, false
		}
		return a.Announced(), true
	case announcer:
		return c.Announced(), true
	}
	return rtsp.Description{}, false
}
