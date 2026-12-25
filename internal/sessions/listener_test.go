package sessions

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// CloseListener ends the connection sessions of one listener, players and
// publishers, with the reason listener_closed, kicks each once, holds
// nobody, and leaves every other listener's sessions and every inferred
// session alone.
func TestCloseListener(t *testing.T) {
	r := &recorder{}
	s, _ := newPublish(t, runBus(t, r))
	secure := func(g Grant) Grant { g.Secure = true; return g }

	var plain, tls, rtsp, pub kickCounter
	a := s.Open(ipGrant(RTMP, 1), Detail{}, plain.kick)
	b := s.Open(secure(ipGrant(RTMP, 2)), Detail{}, tls.kick)
	c := s.Open(ipGrant(RTSP, 3), Detail{}, rtsp.kick)
	g, err := s.AuthorizePublish(pubReq(RTMP, pubStream, "", "192.0.2.9:4000", false))
	require.NoError(t, err)
	p := s.OpenPublish(g, pub.kick)
	hls := inferred(t, s, grant(HLS), "ua")

	assert.Equal(t, 2, s.CloseListener(Listener{Output: RTMP}), "the plain RTMP player and publisher")
	plain.waitOnce(t)
	pub.waitOnce(t)
	assert.Equal(t, ListenerClosed, a.Revoked())
	assert.Equal(t, ListenerClosed, p.Revoked())
	assert.Empty(t, b.Revoked(), "the RTMPS listener's session goes on")
	assert.Empty(t, c.Revoked())
	assert.Empty(t, hls.Revoked())
	assert.Zero(t, tls.n.Load()+rtsp.n.Load())
	assert.Equal(t, uint64(1), s.revokedN[RTMP.index()][revokeIndex(ListenerClosed)].Load(), "a player's is counted, a publisher's is not")
	assert.Nil(t, s.holds.m.Load(), "nobody is held: the viewer may come back on another listener")

	// The output's own end, after the kick, changes nothing.
	a.CloseWith("shutdown")
	// Only the ends count: the recorder holds the session.started events too.
	require.Eventually(t, func() bool { return len(r.of(events.SessionEnded.Type())) >= 2 }, waitFor, time.Millisecond, "want 2 session.ended")
	ended := r.of(events.SessionEnded.Type())
	require.Len(t, ended, 2)
	for _, ev := range ended {
		assert.Equal(t, ListenerClosed, ev.Data.(events.SessionEnd).Reason)
	}

	// Both selects plain and TLS together: an RTSP server's two listeners.
	d := s.Open(secure(ipGrant(RTSP, 4)), Detail{}, nil)
	assert.Equal(t, 2, s.CloseListener(Listener{Output: RTSP, Both: true}))
	assert.Equal(t, ListenerClosed, c.Revoked())
	assert.Equal(t, ListenerClosed, d.Revoked())

	assert.Equal(t, 1, s.CloseListener(Listener{Output: RTMP, TLS: true}))
	assert.Equal(t, ListenerClosed, b.Revoked())
	assert.Zero(t, s.CloseListener(Listener{Output: RTMP, Both: true}), "nothing is left")
	// An inferred session belongs to no connection: it is never ended here.
	assert.Zero(t, s.CloseListener(Listener{Output: HLS, Both: true}))
	_, ok := s.Get(hls.ID())
	assert.True(t, ok)

	var nilSvc *Service
	assert.Zero(t, nilSvc.CloseListener(Listener{Output: RTMP}))
}
