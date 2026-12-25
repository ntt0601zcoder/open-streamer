package rtspplay

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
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
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtsp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

// t0 is the sessions service's fake clock's start.
var t0 = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

// testSecret is the token secret of the tests' sessions service.
var testSecret = []byte("rtspplay-test-secret-0123456789ab")

// fakeClock is sessions.Options.Now for tests.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	c.t = t
	c.mu.Unlock()
}

// gate is a sessions service on a fake clock serving the stream "s", whose
// play_auth is auth.
type gate struct {
	svc  *sessions.Service
	clk  *fakeClock
	auth atomic.Bool
}

func newGate(t *testing.T, playAuth bool) *gate {
	t.Helper()
	g := &gate{clk: &fakeClock{t: t0}}
	g.auth.Store(playAuth)
	g.svc = sessions.New(sessions.Options{
		Lookup: func(served string) (sessions.Info, bool) {
			if served != "s" {
				return sessions.Info{}, false
			}
			return sessions.Info{Stream: "s", PlayAuth: g.auth.Load()}, true
		},
		Now: g.clk.Now,
	})
	g.svc.Configure(sessions.Settings{Secret: testSecret})
	return g
}

// token mints a play token of "s" with id, living ttl from the fake clock.
func (g *gate) token(t *testing.T, ttl time.Duration, id string) string {
	t.Helper()
	text, _, err := g.svc.Mint(token.Play, "s", ttl, id)
	require.NoError(t, err)
	return text
}

// records returns the service's records.
func (g *gate) records() []sessions.Record {
	recs, _ := g.svc.List(sessions.Filter{})
	return recs
}

// record waits for the service to hold exactly n records and returns the
// last started.
func (g *gate) record(t *testing.T, n int) sessions.Record {
	t.Helper()
	require.Eventually(t, func() bool { return len(g.records()) == n }, waitFor, time.Millisecond, "%d records", n)
	recs := g.records()
	return recs[len(recs)-1]
}

// refused returns openstreamer_play_refused_total of rtsp by reason.
func (g *gate) refused(t *testing.T) map[string]float64 {
	t.Helper()
	var reg metrics.Registry
	reg.Register(g.svc.Collect)
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err)
	out := map[string]float64{}
	for _, r := range []string{"missing", "invalid", "expired", "held"} {
		v, ok := metricstest.Find(samples, "openstreamer_play_refused_total", "output", "rtsp", "reason", r)
		require.True(t, ok, r)
		out[r] = v
	}
	return out
}

// noneRefused is the refusal counters that never moved.
var noneRefused = map[string]float64{"missing": 0, "invalid": 0, "expired": 0, "held": 0}

// serveEnv serves srv, which plays h as live/s, on 127.0.0.1 (and ServeTLS
// with tc when it is set), and closes both at cleanup.
func serveEnv(t *testing.T, srv *Server, h *hub.Hub, tc *tls.Config) *env {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	served := make(chan error, 1)
	if tc != nil {
		go func() { served <- srv.ServeTLS(l, tc) }()
	} else {
		go func() { served <- srv.Serve(l) }()
	}
	if srv.opt.Server.UDPHost != "" && tc == nil {
		require.Eventually(t, func() bool { return srv.UDPPorts()[0] != 0 }, waitFor, time.Millisecond)
	}
	t.Cleanup(func() {
		require.NoError(t, srv.Close())
		select {
		case err := <-served:
			assert.ErrorIs(t, err, rtsp.ErrServerClosed)
		case <-time.After(waitFor):
			t.Error("Serve did not return after Close")
		}
		h.Close()
	})
	addr := l.Addr().String()
	scheme := "rtsp://"
	if tc != nil {
		scheme = "rtsps://"
	}
	return &env{h: h, srv: srv, addr: addr, url: scheme + addr + "/live/s"}
}

// startLive serves a fresh hub as live/s with opt, as start does, and feeds
// it in real time until the test ends; it returns once the hub is live.
func startLive(t *testing.T, opt Options, udp bool) *env {
	t.Helper()
	e := start(t, opt, udp)
	liveFeed(t, e.h)
	return e
}

// liveFeed feeds h in real time until the test ends and waits until it is
// live.
func liveFeed(t *testing.T, h *hub.Hub) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := feed(ctx, h, looped(t, "h264_aac.ts", 20), 1, nil)
	t.Cleanup(func() {
		cancel()
		<-done
	})
	require.Eventually(t, h.Live, waitFor, time.Millisecond)
}

// do sends a request on a raw connection and returns its response,
// whatever its status, skipping interleaved frames before it.
func (c *rawConn) do(t *testing.T, method, u string, h rtsp.Header) *rtsp.Response {
	t.Helper()
	if h == nil {
		h = rtsp.Header{}
	}
	c.cseq++
	req := &rtsp.Request{Method: method, URL: u, Header: h}
	req.Header.Set("CSeq", strconv.Itoa(c.cseq))
	require.NoError(t, req.Write(c))
	_ = c.SetReadDeadline(time.Now().Add(waitFor))
	for {
		b, err := c.br.Peek(4)
		require.NoError(t, err)
		if b[0] != '$' {
			break
		}
		_, err = c.br.Discard(4 + int(binary.BigEndian.Uint16(b[2:])))
		require.NoError(t, err)
	}
	resp, err := rtsp.ReadResponse(c.br, rtsp.Limits{})
	require.NoError(t, err)
	return resp
}

// dialRaw opens a raw RTSP connection to addr, closed at cleanup.
func dialRaw(t *testing.T, addr string, dial func(context.Context, string, string) (net.Conn, error)) *rawConn {
	t.Helper()
	if dial == nil {
		dial = new(net.Dialer).DialContext
	}
	nc, err := dial(context.Background(), "tcp", addr)
	require.NoError(t, err)
	t.Cleanup(func() { _ = nc.Close() })
	return &rawConn{Conn: nc, br: bufio.NewReader(nc)}
}

// setupPlay SETUPs track 0 at trackURL over interleaved TCP and PLAYs it;
// both must be answered 200.
func (c *rawConn) setupPlay(t *testing.T, trackURL, playURL string) {
	t.Helper()
	resp := c.request(t, "SETUP", trackURL, rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1"}})
	sess, err := rtsp.ParseSession(resp.Header.Get("Session"))
	require.NoError(t, err)
	c.sess = sess.ID
	c.request(t, "PLAY", playURL, rtsp.Header{"Session": {sess.ID}})
}

// countByes counts the RTCP packets read that hold a BYE.
func countByes(pkts []rtsp.Packet) int {
	n := 0
	for _, p := range pkts {
		if p.RTCP != nil && bytes.IndexByte(rtcpTypes(p.RTCP), rtcpBye) >= 0 {
			n++
		}
	}
	return n
}

// A TCP player has one record of its own, which grows as it plays and goes
// with its TEARDOWN; a UDP player's record says udp.
func TestRTSPSessionLifecycle(t *testing.T) {
	g := newGate(t, false)
	e := startLive(t, Options{Sessions: g.svc}, true)

	c := play(t, e.url, "tcp", nil)
	pkts := collect(c, nil)
	rec := g.record(t, 1)
	assert.Equal(t, sessions.RTSP, rec.Output)
	assert.Equal(t, "s", rec.Stream)
	assert.Equal(t, "s", rec.Served)
	assert.Equal(t, "tcp", rec.Transport)
	assert.False(t, rec.SRTP)
	assert.False(t, rec.Secure)
	assert.False(t, rec.Authorized)
	host, port, err := net.SplitHostPort(rec.Remote)
	require.NoError(t, err)
	assert.Equal(t, "127.0.0.1", host)
	assert.NotEqual(t, "0", port)
	require.Eventually(t, func() bool { r, _ := g.svc.Get(rec.ID); return r.Bytes > 0 }, waitFor, time.Millisecond)
	b0, _ := g.svc.Get(rec.ID)
	require.Eventually(t, func() bool { r, _ := g.svc.Get(rec.ID); return r.Bytes > b0.Bytes }, waitFor, time.Millisecond,
		"the bytes grow")

	require.NoError(t, c.Close()) // TEARDOWN
	wait(t, pkts)
	require.Eventually(t, func() bool { return len(g.records()) == 0 }, waitFor, time.Millisecond, "the record is gone")
	waitStats(t, e, func(st Stats) bool { return st.EndedTeardown == 1 })
	_, ok := g.svc.Get(rec.ID)
	assert.False(t, ok)

	u := play(t, e.url, "udp", nil)
	pkts = collect(u, nil)
	rec = g.record(t, 1)
	assert.Equal(t, "udp", rec.Transport)
	assert.False(t, rec.SRTP)
	require.NoError(t, u.Close())
	wait(t, pkts)
	require.Eventually(t, func() bool { return len(g.records()) == 0 }, waitFor, time.Millisecond)
	waitStats(t, e, func(st Stats) bool { return st.EndedTeardown == 2 })
	assert.Zero(t, e.srv.Stats().EndedRevoked)
}

// inlineKey matches an SDES key in an SDP.
var inlineKey = regexp.MustCompile(`inline:([A-Za-z0-9+/=]+)`)

// An RTSPS session with SRTP is recorded Secure and SRTP, and its record
// holds nothing of its keys.
func TestRTSPSessionSRTP(t *testing.T) {
	g := newGate(t, false)
	h := hub.New(hub.Options{})
	srv := New(func(name string) (*hub.Hub, bool) { return h, name == "s" },
		Options{Sessions: g.svc, Server: rtsp.ServerConfig{SRTP: true}})
	ca := tlstest.NewCA(t)
	e := serveEnv(t, srv, h, ca.Server(t))
	liveFeed(t, h)

	tc := ca.Client()
	tc.ServerName = "127.0.0.1"
	c := dialRaw(t, e.addr, func(ctx context.Context, network, addr string) (net.Conn, error) {
		return (&tls.Dialer{Config: tc}).DialContext(ctx, network, addr)
	})
	resp := c.request(t, "DESCRIBE", e.url, rtsp.Header{})
	keys := inlineKey.FindAllStringSubmatch(string(resp.Body), -1)
	require.NotEmpty(t, keys, "the SDP carries SDES keys")
	c.setupPlay(t, e.url+"/trackID=0", e.url)
	go func() { _, _ = io.Copy(io.Discard, c.br) }()

	rec := g.record(t, 1)
	assert.True(t, rec.Secure)
	assert.True(t, rec.SRTP)
	assert.Equal(t, "tcp", rec.Transport)
	recs, _ := g.svc.List(sessions.Filter{})
	for _, v := range []any{rec, recs} {
		b, err := json.Marshal(v)
		require.NoError(t, err)
		assert.NotContains(t, string(b), "crypto")
		assert.NotContains(t, string(b), "inline:")
		for _, k := range keys {
			assert.NotContains(t, string(b), k[1])
			raw, err := base64.StdEncoding.DecodeString(k[1])
			require.NoError(t, err)
			assert.False(t, bytes.Contains(b, raw), "the key's bytes")
		}
	}
}

// With play_auth, a DESCRIBE without a token is 403 with no SDP; with one
// it is described.
func TestRTSPGateDescribe(t *testing.T) {
	g := newGate(t, true)
	e := startLive(t, Options{Sessions: g.svc}, false)

	r := describe(t, e.addr, e.url)
	assert.Equal(t, 403, r.StatusCode)
	assert.Empty(t, r.Body, "no SDP")
	assert.Empty(t, r.Header.Get("Content-Base"))
	assert.InDelta(t, 1.0, g.refused(t)["missing"], 0)

	r = describe(t, e.addr, e.url+"?x=1&token="+g.token(t, time.Hour, "viewer-1"))
	assert.Equal(t, 200, r.StatusCode)
	assert.Contains(t, string(r.Body), "m=video")
	assert.NotContains(t, r.Header.Get("Content-Base"), "token", "the Content-Base keeps no query")
	assert.InDelta(t, 1.0, g.refused(t)["missing"], 0)
}

// With play_auth, a SETUP without a DESCRIBE and without a query is 403; a
// SETUP after a DESCRIBE with a token is admitted on that token.
func TestRTSPGateSetup(t *testing.T) {
	g := newGate(t, true)
	e := startLive(t, Options{Sessions: g.svc}, false)

	c := dialRaw(t, e.addr, nil)
	r := c.do(t, "SETUP", e.url+"/trackID=0", rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1"}})
	assert.Equal(t, 403, r.StatusCode)
	assert.Empty(t, r.Header.Get("Session"))
	assert.Equal(t, 0, e.srv.Stats().Server.Sessions)

	tok := g.token(t, time.Hour, "viewer-1")
	c = dialRaw(t, e.addr, nil)
	c.request(t, "DESCRIBE", e.url+"?token="+tok, rtsp.Header{})
	c.setupPlay(t, e.url+"/trackID=0", e.url)
	go func() { _, _ = io.Copy(io.Discard, c.br) }()
	rec := g.record(t, 1)
	assert.True(t, rec.Authorized)
	assert.Equal(t, "viewer-1", rec.TokenID)
	require.NotNil(t, rec.TokenExpiresAt)
	assert.Equal(t, t0.Add(time.Hour).Unix(), rec.TokenExpiresAt.Unix())
	assert.InDelta(t, 1.0, g.refused(t)["missing"], 0)
}

// A token that expires between the DESCRIBE and the SETUP refuses the
// SETUP.
func TestRTSPGateExpiresBetween(t *testing.T) {
	g := newGate(t, true)
	e := startLive(t, Options{Sessions: g.svc}, false)

	c := dialRaw(t, e.addr, nil)
	c.request(t, "DESCRIBE", e.url+"?token="+g.token(t, 10*time.Second, "viewer-1"), rtsp.Header{})
	g.clk.Set(t0.Add(11 * time.Second))
	r := c.do(t, "SETUP", e.url+"/trackID=0", rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1"}})
	assert.Equal(t, 403, r.StatusCode)
	assert.Equal(t, 0, e.srv.Stats().Server.Sessions)
	assert.Empty(t, g.records())
	assert.InDelta(t, 1.0, g.refused(t)["expired"], 0)
}

// A kick returns at once; the player gets a BYE per track and its session
// ends, counted as revoked.
func TestRTSPKick(t *testing.T) {
	g := newGate(t, false)
	e := startLive(t, Options{Sessions: g.svc}, false)

	c := play(t, e.url, "tcp", nil)
	pkts := collect(c, nil)
	rec := g.record(t, 1)
	start := time.Now()
	require.True(t, g.svc.Kick(rec.ID))
	assert.Less(t, time.Since(start), 500*time.Millisecond, "Kick returns at once")
	assert.Empty(t, g.records())

	r := wait(t, pkts)
	require.Error(t, r.err)
	assert.Equal(t, 2, countByes(r.pkts), "a BYE per track")
	waitStats(t, e, func(st Stats) bool { return st.EndedRevoked == 1 && st.Players == 0 })
	st := e.srv.Stats()
	assert.Zero(t, st.EndedLeft+st.EndedShutdown+st.EndedTeardown+st.EndedDeadline+st.EndedWriteError)
	assert.Empty(t, e.h.Stats(), "unsubscribed")
}

// With Sessions set, a well-formed path of no stream and a path outside the
// app are the one 404, and no refusal is counted.
func TestRTSPUnknownPathIs404(t *testing.T) {
	g := newGate(t, true)
	e := startLive(t, Options{Sessions: g.svc}, false)
	ref := start(t, Options{}, false) // HEAD's answer
	want := describe(t, ref.addr, ref.url)
	require.Equal(t, 404, want.StatusCode)

	for _, path := range []string{"live/nope", "tv/s", "live", "live/s/x"} {
		r := describe(t, e.addr, "rtsp://"+e.addr+"/"+path)
		assert.Equal(t, want.StatusCode, r.StatusCode, path)
		assert.Equal(t, want.Reason, r.Reason, path)
		assert.Equal(t, want.Body, r.Body, path)
		assert.Equal(t, want.Header, r.Header, path)
	}
	assert.Equal(t, noneRefused, g.refused(t))
}

// A stream that goes away between SETUP and PLAY is not played and leaves
// no record.
func TestRTSPPlayStreamGone(t *testing.T) {
	g := newGate(t, false)
	h := hub.New(hub.Options{})
	var gone atomic.Bool
	srv := New(func(name string) (*hub.Hub, bool) { return h, name == "s" && !gone.Load() }, Options{Sessions: g.svc})
	e := serveEnv(t, srv, h, nil)
	liveFeed(t, h)

	c := dialRaw(t, e.addr, nil)
	resp := c.request(t, "SETUP", e.url+"/trackID=0", rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1"}})
	sess, err := rtsp.ParseSession(resp.Header.Get("Session"))
	require.NoError(t, err)
	gone.Store(true)
	c.request(t, "PLAY", e.url, rtsp.Header{"Session": {sess.ID}})
	go func() { _, _ = io.Copy(io.Discard, c.br) }()
	waitStats(t, e, func(st Stats) bool { return st.Server.Sessions == 0 })
	assert.Empty(t, g.records())
	assert.Zero(t, e.srv.Stats().PlayersStarted)
	assert.Empty(t, h.Stats(), "never subscribed")
}

// grantless serves a Server's streams from a plain rtsp.Server with no
// Authorize hook: its sessions have no grant.
type grantless struct {
	s      *Server
	played chan time.Duration
}

func (g grantless) Describe(path string) ([]rtsp.TrackDesc, bool) { return g.s.Describe(path) }

func (g grantless) Play(ctx context.Context, ss *rtsp.ServerSession) {
	start := time.Now()
	g.s.Play(ctx, ss)
	g.played <- time.Since(start)
}

// A request the hook finds no stream for is admitted with no grant and
// answered 404 without a lookup, whatever the lookup says later; and a
// session without a sessions.Grant never plays.
func TestRTSPNilGrantNeverPlays(t *testing.T) {
	g := newGate(t, true)
	h := hub.New(hub.Options{})
	var failNext atomic.Bool // the next lookup fails
	srv := New(func(name string) (*hub.Hub, bool) {
		if failNext.CompareAndSwap(true, false) {
			return nil, false
		}
		return h, name == "s"
	}, Options{Sessions: g.svc})
	e := serveEnv(t, srv, h, nil)
	liveFeed(t, h)

	failNext.Store(true)
	r := describe(t, e.addr, e.url)
	assert.False(t, failNext.Load(), "the hook asked")
	assert.Equal(t, 404, r.StatusCode)
	assert.Empty(t, r.Body, "no SDP")

	failNext.Store(true)
	c := dialRaw(t, e.addr, nil)
	r = c.do(t, "SETUP", e.url+"/trackID=0", rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1"}})
	assert.False(t, failNext.Load(), "the hook asked")
	assert.Equal(t, 404, r.StatusCode)
	assert.Empty(t, r.Header.Get("Session"))
	assert.Equal(t, 0, e.srv.Stats().Server.Sessions)
	assert.Empty(t, g.records())
	assert.Equal(t, noneRefused, g.refused(t))

	// White-box: Play of a session whose Grant() is nil returns at once.
	gl := grantless{s: srv, played: make(chan time.Duration, 1)}
	plain := rtsp.NewServer(gl, rtsp.ServerConfig{})
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	served := make(chan error, 1)
	go func() { served <- plain.Serve(l) }()
	defer func() {
		require.NoError(t, plain.Close())
		<-served
	}()
	url := "rtsp://" + l.Addr().String() + "/live/s"
	pc := dialRaw(t, l.Addr().String(), nil)
	pc.setupPlay(t, url+"/trackID=0", url)
	select {
	case d := <-gl.played:
		assert.Less(t, d, 500*time.Millisecond, "Play returned at once")
	case <-time.After(waitFor):
		t.Fatal("Play did not return")
	}
	assert.Empty(t, h.Stats(), "no hub subscription")
	assert.Empty(t, g.records(), "no record")
	assert.Zero(t, srv.Stats().PlayersStarted)
}

// Without Sessions the server has no hook and plays as before.
func TestRTSPWithoutSessions(t *testing.T) {
	e := startLive(t, Options{}, false)
	assert.Nil(t, e.srv.opt.Server.Authorize)

	r := describe(t, e.addr, e.url+"?token=whatever")
	assert.Equal(t, 200, r.StatusCode)
	c := play(t, e.url, "tcp", nil)
	res := wait(t, collect(c, videoAUs(sessionOf(c), 5)))
	require.NoError(t, res.err)
	require.NoError(t, c.Close())
	waitStats(t, e, func(st Stats) bool { return st.EndedTeardown == 1 })
	assert.Zero(t, e.srv.Stats().EndedRevoked)
}

// The service's player limits answer PLAY 503 with a Retry-After, counted
// as limit; the same connection may ask again once a player has left.
func TestRTSPPlayerLimit(t *testing.T) {
	g := newGate(t, false)
	g.svc.Configure(sessions.Settings{Limits: sessions.Limits{PerStream: 1}})
	e := startLive(t, Options{Sessions: g.svc, Server: rtsp.ServerConfig{MaxSessionsPerPath: 1}}, false)
	a := dialRaw(t, e.addr, nil)
	a.setupPlay(t, e.url+"/trackID=0", e.url)
	go func() { _, _ = io.Copy(io.Discard, a.br) }()
	g.record(t, 1)

	b := dialRaw(t, e.addr, nil)
	r := b.request(t, "SETUP", e.url+"/trackID=0", rtsp.Header{"Transport": {"RTP/AVP/TCP;unicast;interleaved=0-1"}})
	sess, err := rtsp.ParseSession(r.Header.Get("Session"))
	require.NoError(t, err)
	r = b.do(t, "PLAY", e.url, rtsp.Header{"Session": {sess.ID}})
	assert.Equal(t, 503, r.StatusCode)
	assert.NotEmpty(t, r.Header.Get("Retry-After"))
	assert.Len(t, g.records(), 1)
	seat, err := g.svc.Take(sessions.Grant{Served: "s", Output: sessions.RTSP})
	require.ErrorIs(t, err, sessions.ErrLimit)
	assert.Nil(t, seat)

	_ = a.Close()
	require.Eventually(t, func() bool { return len(g.records()) == 0 }, waitFor, time.Millisecond)
	deadline := time.Now().Add(waitFor)
	for b.do(t, "PLAY", e.url, rtsp.Header{"Session": {sess.ID}}).StatusCode != 200 {
		require.True(t, time.Now().Before(deadline), "the seat was not given back")
		time.Sleep(5 * time.Millisecond)
	}
}
