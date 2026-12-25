package rtmpplay

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/rtmpsrv"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

var _ rtmpsrv.PlayLimiter = (*Server)(nil)

var testSecret = []byte("0123456789abcdef-rtmpplay-secret")

// recordLocal dials a player and keeps its local address.
func recordLocal(local *atomic.Value) func(ctx context.Context, network, addr string) (net.Conn, error) {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, addr)
		if err == nil {
			local.Store(c.LocalAddr().String())
		}
		return c, err
	}
}

// sessionMetric returns one series of the service's own metrics.
func sessionMetric(t *testing.T, svc *sessions.Service, name string, labels ...string) float64 {
	t.Helper()
	var reg metrics.Registry
	reg.Register(svc.Collect)
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err)
	v, ok := metricstest.Find(samples, name, labels...)
	require.True(t, ok, "%s %v", name, labels)
	return v
}

func refusedRTMP(t *testing.T, svc *sessions.Service, reason string) float64 {
	t.Helper()
	return sessionMetric(t, svc, "openstreamer_play_refused_total", "output", "rtmp", "reason", reason)
}

// liveFeed feeds e's hub until stop is called or the test ends, and waits
// until it is live.
func liveFeed(t *testing.T, e *env, speed float64) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := feed(ctx, e.h, looped(t, "h264_aac.ts", 4), speed)
	var once sync.Once
	stop = func() { once.Do(func() { cancel(); <-done }) }
	t.Cleanup(stop)
	require.Eventually(t, func() bool { return e.srv.Live("s") }, waitFor, time.Millisecond)
	return stop
}

// written counts the messages the server wrote with WriteMedia: all but
// the |RtmpSampleAccess the conn sends when the play starts.
func written(msgs []rtmp.Media) int {
	n := 0
	for _, m := range msgs {
		if m.Type == rtmp.MsgDataAMF0 {
			if vals, err := rtmp.DecodeAMF0(m.Payload); err == nil && len(vals) > 0 && vals[0] == "|RtmpSampleAccess" {
				continue
			}
		}
		n++
	}
	return n
}

// leave closes c once it has read every message the server wrote, so the
// server sees the player leave (a FIN), not a failed write (an RST of
// unread data). The hub must have stopped being fed, and the server must
// have written to c; got is what c read so far, |RtmpSampleAccess included.
func leave(t *testing.T, e *env, c *rtmp.ClientConn, got []rtmp.Media) {
	t.Helper()
	var total uint64
	require.Eventually(t, func() bool {
		m := e.srv.Stats().Messages
		idle := m > 0 && m == total // it has written, then stopped
		total = m
		return idle
	}, waitFor, 200*time.Millisecond, "the server is idle")
	if n := written(got); uint64(n) < total {
		r := wait(t, collect(c, func(m []rtmp.Media) bool { return uint64(n+written(m)) >= total }))
		require.NoError(t, r.err)
	}
	require.NoError(t, c.Close())
}

// onlyRecord waits for the service's one record.
func onlyRecord(t *testing.T, svc *sessions.Service) sessions.Record {
	t.Helper()
	var rec sessions.Record
	require.Eventually(t, func() bool {
		recs, total := svc.List(sessions.Filter{})
		if total != 1 {
			return false
		}
		rec = recs[0]
		return true
	}, waitFor, time.Millisecond, "one session")
	return rec
}

// A player has one record while it plays, with its address and the bytes
// written growing; when it leaves the record is gone and the end is "left".
func TestRTMPSessionLifecycle(t *testing.T) {
	svc := sessions.New(sessions.Options{})
	e := start(t, Options{Sessions: svc}, nil)
	stop := liveFeed(t, e, 2)

	var local atomic.Value
	c := play(t, e.url, rtmp.Config{Dial: recordLocal(&local)})
	r := wait(t, collect(c, func(m []rtmp.Media) bool { return len(m) >= 20 }))
	require.NoError(t, r.err)

	rec := onlyRecord(t, svc)
	assert.Equal(t, sessions.RTMP, rec.Output)
	assert.Equal(t, "s", rec.Stream)
	assert.Equal(t, "s", rec.Served)
	assert.Equal(t, local.Load(), rec.Remote, "the player's ip:port")
	assert.False(t, rec.Authorized)
	assert.False(t, rec.Secure)
	require.Eventually(t, func() bool {
		x, ok := svc.Get(rec.ID)
		return ok && x.Bytes > 0
	}, waitFor, time.Millisecond, "bytes counted")
	first, _ := svc.Get(rec.ID)

	r2 := wait(t, collect(c, func(m []rtmp.Media) bool { return len(m) >= 20 }))
	require.NoError(t, r2.err)
	require.Eventually(t, func() bool {
		x, ok := svc.Get(rec.ID)
		return ok && x.Bytes > first.Bytes
	}, waitFor, time.Millisecond, "bytes growing")
	live, started := svc.Totals(sessions.RTMP)
	assert.Equal(t, 1, live)
	assert.Equal(t, uint64(1), started)

	stop()
	leave(t, e, c, append(r.msgs, r2.msgs...))
	require.Eventually(t, func() bool { return e.srv.Stats().EndedLeft == 1 }, waitFor, time.Millisecond)
	_, ok := svc.Get(rec.ID)
	assert.False(t, ok, "the record is gone")
	_, total := svc.List(sessions.Filter{})
	assert.Zero(t, total)
	st := e.srv.Stats()
	assert.Zero(t, st.EndedRevoked)
	assert.Zero(t, st.Players)
}

// With play_auth, Admit refuses a play without a token and counts it
// "missing"; a good token is admitted, and its session is authorized with
// the token's ID.
func TestRTMPGate(t *testing.T) {
	svc := sessions.New(sessions.Options{Lookup: func(served string) (sessions.Info, bool) {
		return sessions.Info{PlayAuth: true}, served == "s"
	}})
	svc.Configure(sessions.Settings{Secret: testSecret})
	e := start(t, Options{Sessions: svc}, nil)
	gop, _ := firstGOP(looped(t, "h264_aac.ts", 1))
	for _, f := range gop {
		e.h.Write(f)
	}
	remote := &net.TCPAddr{IP: net.IPv4(192, 0, 2, 7), Port: 5000}

	g, ok := e.srv.Admit("s", "", "", remote, false)
	assert.False(t, ok)
	assert.Nil(t, g)
	assert.InDelta(t, 1.0, refusedRTMP(t, svc, "missing"), 0)

	mustNotPlay(t, e.url)
	assert.InDelta(t, 2.0, refusedRTMP(t, svc, "missing"), 0)
	mustNotPlay(t, e.url+"?token=bad")
	assert.InDelta(t, 1.0, refusedRTMP(t, svc, "invalid"), 0)

	tok, _, err := svc.Mint(token.Play, "s", time.Hour, "tid-1")
	require.NoError(t, err)
	g, ok = e.srv.Admit("s", "a=1&token="+url.QueryEscape(tok), "", remote, true)
	require.True(t, ok)
	grant, isGrant := g.(sessions.Grant)
	require.True(t, isGrant, "the grant is a sessions.Grant value")
	assert.True(t, grant.Authorized)
	assert.Equal(t, "tid-1", grant.TokenID)
	assert.True(t, grant.Secure)
	assert.Equal(t, sessions.RTMP, grant.Output)
	assert.Equal(t, "192.0.2.7:5000", grant.Remote.String())

	c := play(t, e.url+"?token="+url.QueryEscape(tok), rtmp.Config{})
	rec := onlyRecord(t, svc)
	assert.True(t, rec.Authorized)
	assert.Equal(t, "tid-1", rec.TokenID)
	assert.NotNil(t, rec.TokenExpiresAt)
	assert.False(t, rec.Secure)
	assert.NotContains(t, fmt.Sprintf("%+v", rec), tok, "no token text in the record")
	leave(t, e, c, nil)
	require.Eventually(t, func() bool { return e.srv.Stats().EndedLeft == 1 }, waitFor, time.Millisecond)
}

// A kick returns at once, and the player's connection closes within 1 s,
// counted as revoked only.
func TestRTMPKick(t *testing.T) {
	svc := sessions.New(sessions.Options{})
	e := start(t, Options{Sessions: svc}, nil)
	liveFeed(t, e, 2)
	c := play(t, e.url, rtmp.Config{})
	msgs := collect(c, nil)
	rec := onlyRecord(t, svc)

	at := time.Now()
	require.True(t, svc.Kick(rec.ID))
	assert.Less(t, time.Since(at), 100*time.Millisecond, "Kick returns at once")
	select {
	case r := <-msgs:
		require.Error(t, r.err)
		assert.NotEmpty(t, r.msgs, "it played before the kick")
	case <-time.After(time.Second - time.Since(at)):
		t.Fatal("the connection did not close within 1 s of the kick")
	}

	require.Eventually(t, func() bool { return e.srv.Stats().EndedRevoked == 1 }, waitFor, time.Millisecond)
	st := e.srv.Stats()
	assert.Zero(t, st.Players)
	assert.Zero(t, st.EndedLeft)
	assert.Zero(t, st.EndedShutdown)
	assert.Zero(t, st.EndedDeadline)
	assert.Zero(t, st.EndedWriteError)
	assert.Zero(t, st.EndedCodecChange)
	assert.Zero(t, st.EndedHubClosed)
	assert.InDelta(t, 1.0, sessionMetric(t, svc, "openstreamer_sessions_revoked_total", "output", "rtmp", "reason", "kicked"), 0)
	_, total := svc.List(sessions.Filter{})
	assert.Zero(t, total)
	assert.Empty(t, e.h.Stats(), "unsubscribed")
}

// The stream going away between Admit and ServeGranted ends the player with
// end of stream before it plays, and opens no record.
func TestRTMPStreamGoneAfterAdmit(t *testing.T) {
	var gone atomic.Bool
	svc := sessions.New(sessions.Options{Lookup: func(string) (sessions.Info, bool) {
		gone.Store(true) // asked by Admit, after Live
		return sessions.Info{}, true
	}})
	h := hub.New(hub.Options{})
	t.Cleanup(h.Close)
	srv := New(func(name string) (*hub.Hub, bool) {
		if name == "s" && !gone.Load() {
			return h, true
		}
		return nil, false
	}, Options{Sessions: svc})
	reg := &rtmpsrv.Registry{}
	addr := freeAddr(t)
	unregister, err := reg.RegisterPlay(addr, "live", srv, rtmp.Config{}, rtmpsrv.Policy{})
	require.NoError(t, err)
	t.Cleanup(unregister)
	gop, _ := firstGOP(looped(t, "h264_aac.ts", 1))
	for _, f := range gop {
		h.Write(f)
	}

	c := play(t, "rtmp://"+addr+"/live/s", rtmp.Config{})
	r := wait(t, collect(c, nil))
	require.ErrorIs(t, r.err, io.EOF, "end of stream")
	assert.Zero(t, written(r.msgs), "nothing played")
	require.True(t, gone.Load())
	_, total := svc.List(sessions.Filter{})
	assert.Zero(t, total)
	_, started := svc.Totals(sessions.RTMP)
	assert.Zero(t, started, "no record was opened")
	assert.Zero(t, srv.Stats().PlayersStarted)
	assert.Empty(t, h.Stats(), "never subscribed")
}

// Without Sessions, Admit admits everything with a nil grant and
// ServeGranted is Serve.
func TestRTMPWithoutSessions(t *testing.T) {
	e := start(t, Options{}, nil)
	for _, name := range []string{"s", "nope", ""} {
		g, ok := e.srv.Admit(name, "token=x", "", nil, false)
		assert.True(t, ok, name)
		assert.Nil(t, g, name)
	}
	gop, _ := firstGOP(looped(t, "h264_aac.ts", 1))
	for _, f := range gop {
		e.h.Write(f)
	}
	c := play(t, e.url, rtmp.Config{})
	r := wait(t, collect(c, func(m []rtmp.Media) bool { return len(m) >= 10 }))
	require.NoError(t, r.err)
	check(t, r.msgs)
	leave(t, e, c, r.msgs)
	require.Eventually(t, func() bool { return e.srv.Stats().EndedLeft == 1 }, waitFor, time.Millisecond)
	st := e.srv.Stats()
	assert.Equal(t, uint64(1), st.PlayersStarted)
	assert.Zero(t, st.EndedRevoked)
}

// The service's player limits hold in place of the registry's caps: a
// player over one is told NetStream.Play.Failed and counted as limit; one
// that left gives its seat back.
func TestRTMPPlayerLimit(t *testing.T) {
	svc := sessions.New(sessions.Options{})
	svc.Configure(sessions.Settings{Limits: sessions.Limits{PerAddress: 1}})
	e := start(t, Options{Sessions: svc}, nil)
	liveFeed(t, e, 2)
	c := play(t, e.url, rtmp.Config{})
	onlyRecord(t, svc)

	_, err := rtmp.Play(t.Context(), e.url)
	var st *rtmp.StatusError
	require.ErrorAs(t, err, &st)
	assert.Equal(t, "NetStream.Play.Failed", st.Code)
	assert.InDelta(t, 1.0, refusedRTMP(t, svc, "limit"), 0)
	assert.Equal(t, 1, e.srv.Stats().Players)

	_ = c.Close()
	g := sessions.Grant{Served: "s", Output: sessions.RTMP, Remote: sessions.RemoteOf(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})}
	require.Eventually(t, func() bool {
		seat, err := svc.Take(g)
		seat.Free()
		return err == nil
	}, waitFor, time.Millisecond, "the seat is free")
}

// Without Sessions, or for a foreign grant, no seat is given.
func TestRTMPTakeSeatNone(t *testing.T) {
	for _, s := range []*Server{New(nil, Options{}), New(nil, Options{Sessions: sessions.New(sessions.Options{})})} {
		free, ok := s.TakeSeat(nil)
		assert.True(t, ok)
		assert.Nil(t, free)
	}
	free, ok := New(nil, Options{}).TakeSeat(sessions.Grant{Output: sessions.RTMP})
	assert.True(t, ok)
	assert.Nil(t, free)
}
