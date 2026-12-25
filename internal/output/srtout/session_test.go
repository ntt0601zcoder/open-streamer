package srtout

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// tokenSecret is the sessions service's token secret in these tests.
var tokenSecret = []byte("srtout-test-secret-0123456789abc")

// eventLog runs an events bus and records what it hands its handler.
type eventLog struct {
	bus    *events.Bus
	cancel context.CancelFunc
	done   chan struct{}

	mu  sync.Mutex
	evs []events.Event
}

// runEvents returns a running eventLog; it stops at the end of the test.
func runEvents(t *testing.T) *eventLog {
	t.Helper()
	l := &eventLog{done: make(chan struct{})}
	l.bus = events.New(events.Options{Queue: 1 << 12, Handler: func(ev events.Event, _ []byte) {
		l.mu.Lock()
		l.evs = append(l.evs, ev)
		l.mu.Unlock()
	}})
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel = cancel
	go func() {
		defer close(l.done)
		l.bus.Run(ctx)
	}()
	t.Cleanup(l.stop)
	return l
}

// stop stops the bus, which first hands every queued event to the
// handler; it is idempotent.
func (l *eventLog) stop() {
	l.cancel()
	<-l.done
}

// ends stops the bus and returns the session.ended events it handed over.
func (l *eventLog) ends() []events.SessionEnd {
	l.stop()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []events.SessionEnd
	for _, ev := range l.evs {
		if ev.Type == events.SessionEnded.Type() {
			out = append(out, ev.Data.(events.SessionEnd))
		}
	}
	return out
}

// newSessions returns a sessions service with the token secret, whose
// lookup serves every name, with play_auth for those in playAuth, and the
// log of its events.
func newSessions(t *testing.T, playAuth ...string) (*sessions.Service, *eventLog) {
	t.Helper()
	log := runEvents(t)
	auth := map[string]bool{}
	for _, n := range playAuth {
		auth[n] = true
	}
	svc := sessions.New(sessions.Options{
		Lookup: func(served string) (sessions.Info, bool) {
			return sessions.Info{Stream: served, PlayAuth: auth[served]}, true
		},
		Events: log.bus,
	})
	svc.Configure(sessions.Settings{Secret: tokenSecret})
	return svc, log
}

// mint returns a play token of stream.
func mint(t *testing.T, svc *sessions.Service, stream string) string {
	t.Helper()
	text, _, err := svc.Mint(token.Play, stream, time.Hour, "")
	require.NoError(t, err)
	return text
}

// refusedOf is openstreamer_play_refused_total{output="srt",reason}.
func refusedOf(t *testing.T, svc *sessions.Service, reason string) float64 {
	t.Helper()
	var reg metrics.Registry
	reg.Register(svc.Collect)
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code)
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err)
	v, ok := metricstest.Find(samples, "openstreamer_play_refused_total", "output", "srt", "reason", reason)
	require.True(t, ok, reason)
	return v
}

// records returns the service's SRT sessions.
func records(svc *sessions.Service) []sessions.Record {
	recs, _ := svc.List(sessions.Filter{Output: sessions.SRT})
	return recs
}

// oneRecord waits for the service to hold exactly one SRT session and
// returns it.
func oneRecord(t *testing.T, svc *sessions.Service) sessions.Record {
	t.Helper()
	var recs []sessions.Record
	require.Eventually(t, func() bool { recs = records(svc); return len(recs) == 1 }, waitFor, time.Millisecond, "one session")
	return recs[0]
}

// readChunks reads n gosrt packets from c and returns their bytes.
func readChunks(t *testing.T, c srt.Conn, n int) int {
	t.Helper()
	buf := make([]byte, 2048)
	total := 0
	for range n {
		k, err := c.Read(buf)
		require.NoError(t, err)
		total += k
	}
	return total
}

// feeding feeds rest to h at 4 times real time until the test ends.
func feeding(t *testing.T, h *hub.Hub, rest []media.Frame) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := feed(ctx, h, rest, 4)
	t.Cleanup(func() {
		cancel()
		<-done
	})
}

// endedSum is the sum of the Ended counters.
func endedSum(st Stats) uint64 {
	return st.EndedStalled + st.EndedGone + st.EndedCodecChange + st.EndedHubClosed + st.EndedShutdown + st.EndedError + st.EndedRevoked
}

// The resource ends at its first "?", in both forms and with or without
// Options.Sessions (frozen exception 7); the query after it is the gate's.
func TestStreamIDToken(t *testing.T) {
	for id, want := range map[string]struct {
		res, query string
		ok         bool
	}{
		"live/s":                         {"live/s", "", true},
		"live/s?token=T":                 {"live/s", "token=T", true},
		"#!::r=live/s?token=T,m=request": {"live/s", "token=T", true},
		"#!::m=request,r=live/s?token=T": {"live/s", "token=T", true},
		"#!::r=live/s,m=publish":         {"", "", false},
		"#!::r=live/s?token=T,m=publish": {"", "", false},
		"live/s?":                        {"live/s", "", true},
		"live/s?x=1&token=T":             {"live/s", "x=1&token=T", true},
		"live/s?a?b":                     {"live/s", "a?b", true},
		"?token=T":                       {"", "token=T", true},
	} {
		res, query, ok := parseStreamID(id)
		assert.Equal(t, want.ok, ok, "%q", id)
		if want.ok {
			assert.Equal(t, want.res, res, "%q", id)
			assert.Equal(t, want.query, query, "%q", id)
		}
	}

	t.Run("sessions nil", func(t *testing.T) {
		e := start(t, Options{})
		frames := looped(t, "h264_aac.ts", 8)
		gop, rest := splitAtKey(frames, 2)
		for _, f := range gop {
			e.h.Write(f)
		}
		feeding(t, e.h, rest)
		for _, id := range []string{"live/s?x=1", "live/s?", "#!::r=live/s?token=junk,m=request"} {
			readSome(t, e.addr, id, nil)
		}
		_, err := dial(e.addr, "live/s/x?token=T", nil)
		require.Error(t, err)
		st := e.srv.Stats()
		assert.Equal(t, uint64(1), st.RejectedUnknown)
		assert.Equal(t, st.Rejected, rejectedSum(st))
	})

	t.Run("sessions", func(t *testing.T) {
		svc, _ := newSessions(t, "s")
		h, rest := liveHub(t, 8)
		v := newViews()
		v.set("s", h, "")
		srv, addr := serveSecure(t, Options{Secure: v.Secure, Sessions: svc}, nil)
		feeding(t, h, rest)
		tok := mint(t, svc, "s")
		readSome(t, addr, "live/s?token="+tok, nil)
		readSome(t, addr, "#!::r=live/s?token="+tok+",m=request", nil)
		readSome(t, addr, "#!::r=live/s?x=1&token="+tok, nil)
		assert.Zero(t, srv.Stats().Rejected)
	})
}

// A served caller is one session from its admission to its end, with its
// address, its passphrase's Secure and the bytes queued for it.
func TestSRTSessionLifecycle(t *testing.T) {
	for _, tc := range []struct{ name, pass string }{{"plain", ""}, {"passphrase", lockedPass}} {
		t.Run(tc.name, func(t *testing.T) {
			svc, log := newSessions(t)
			h, rest := liveHub(t, 8)
			v := newViews()
			v.set("s", h, tc.pass)
			srv, addr := serveSecure(t, Options{Secure: v.Secure, Sessions: svc}, nil)
			feeding(t, h, rest)
			var mod func(*srt.Config)
			if tc.pass != "" {
				mod = withPass(tc.pass, raceLatency(time.Second))
			} else {
				mod = raceLatency(time.Second)
			}
			c, err := dial(addr, "live/s", mod)
			require.NoError(t, err)
			defer c.Close()
			read := readChunks(t, c, 100)

			r := oneRecord(t, svc)
			assert.Equal(t, sessions.SRT, r.Output)
			assert.Equal(t, "s", r.Stream)
			assert.Equal(t, "s", r.Served)
			assert.Equal(t, c.LocalAddr().String(), r.Remote)
			assert.Equal(t, tc.pass != "", r.Secure)
			assert.False(t, r.Authorized)
			assert.Empty(t, r.TokenID)
			assert.GreaterOrEqual(t, r.Bytes, uint64(read), "the bytes queued cover the bytes read")
			assert.Zero(t, r.Bytes%mpegts.PacketSize, "whole TS packets")

			read += readChunks(t, c, 100)
			require.Eventually(t, func() bool {
				recs := records(svc)
				return len(recs) == 1 && recs[0].Bytes >= uint64(read) && recs[0].Bytes > r.Bytes
			}, waitFor, time.Millisecond, "the bytes grow")

			_ = c.Close()
			require.Eventually(t, func() bool { return len(records(svc)) == 0 }, waitFor, time.Millisecond, "the record is gone")
			waitStats(t, srv, func(s Stats) bool { return s.Conns == 0 }, "connection ended")
			st := srv.Stats()
			assert.Equal(t, uint64(1), st.EndedGone)
			assert.Zero(t, st.EndedRevoked)
			ends := log.ends()
			require.Len(t, ends, 1)
			assert.Equal(t, "gone", ends[0].Reason)
			assert.Equal(t, r.ID, ends[0].ID)
			assert.Positive(t, ends[0].Bytes)
		})
	}
}

// With play_auth, a caller without a token that verifies is refused with
// REJX_UNAUTHORIZED before its passphrase is checked, counted by the
// sessions service only; a good token plays.
func TestSRTGate(t *testing.T) {
	svc, _ := newSessions(t, "s", "open")
	h, rest := liveHub(t, 8)
	open, openRest := liveHub(t, 8)
	v := newViews()
	v.set("s", h, lockedPass)
	v.set("open", open, "")
	rej := newRejections()
	srv, addr := serveSecure(t, Options{Secure: v.Secure, Sessions: svc}, func(s *Server) { s.request = rej.wrap })
	feeding(t, h, rest)
	feeding(t, open, openRest)
	tok := mint(t, svc, "s")
	other := mint(t, svc, "open")

	refused := func(id string, mod func(*srt.Config), reason srt.RejectionReason) {
		t.Helper()
		_, err := dial(addr, id, mod)
		require.Error(t, err, id)
		assert.Contains(t, err.Error(), "connection rejected", id)
		assert.Equal(t, []srt.RejectionReason{reason}, rej.of(id), id)
	}

	refused("live/s", nil, srt.REJX_UNAUTHORIZED)
	assert.InDelta(t, 1.0, refusedOf(t, svc, "missing"), 0)
	assert.Equal(t, Stats{}, srv.Stats(), "no field of Stats moved")

	// The gate comes before the passphrase: a wrong one is never checked.
	refused("#!::r=live/s,x=1", withPass(wrongPass), srt.REJX_UNAUTHORIZED)
	assert.InDelta(t, 2.0, refusedOf(t, svc, "missing"), 0)
	refused("live/s?token="+other, withPass(lockedPass), srt.REJX_UNAUTHORIZED)
	refused("live/s?token=junk", withPass(lockedPass), srt.REJX_UNAUTHORIZED)
	assert.InDelta(t, 2.0, refusedOf(t, svc, "invalid"), 0)
	refused("live/open", nil, srt.REJX_UNAUTHORIZED)
	assert.InDelta(t, 3.0, refusedOf(t, svc, "missing"), 0)
	assert.Equal(t, Stats{}, srv.Stats(), "no field of Stats moved, RejectedSecret included")
	assert.Empty(t, records(svc))

	// A good token and the right passphrase play; a good token is still
	// asked for the passphrase.
	readSome(t, addr, "live/s?token="+tok, withPass(lockedPass))
	readSome(t, addr, "live/open?token="+other, nil)
	refused("#!::r=live/s?token="+tok+",x=2", nil, srt.REJ_UNSECURE)
	refused("#!::r=live/s?token="+tok+",x=3", withPass(wrongPass), srt.REJ_BADSECRET)
	st := srv.Stats()
	assert.Equal(t, uint64(2), st.RejectedSecret)
	assert.Equal(t, uint64(2), st.Rejected)

	// An unknown stream is refused before the gate.
	refused("live/nope", nil, srt.REJ_RESOURCE)
	st = srv.Stats()
	assert.Equal(t, uint64(1), st.RejectedUnknown)
	assert.Equal(t, st.Rejected, rejectedSum(st))
	assert.InDelta(t, 3.0, refusedOf(t, svc, "missing"), 0)
	assert.InDelta(t, 2.0, refusedOf(t, svc, "invalid"), 0)
}

// A kick ends the caller's connection at once, counted as revoked, and the
// service holds the viewer.
func TestSRTKick(t *testing.T) {
	svc, log := newSessions(t)
	h, rest := liveHub(t, 8)
	v := newViews()
	v.set("s", h, "")
	rej := newRejections()
	srv, addr := serveSecure(t, Options{Secure: v.Secure, Sessions: svc}, func(s *Server) { s.request = rej.wrap })
	feeding(t, h, rest)
	c, err := dial(addr, "live/s", raceLatency(time.Second))
	require.NoError(t, err)
	defer c.Close()
	readChunks(t, c, 20)
	r := oneRecord(t, svc)

	ch := receive(c, nil, nil)
	kicked := time.Now()
	require.True(t, svc.Kick(r.ID))
	select {
	case got := <-ch:
		require.Error(t, got.err)
		assert.Less(t, time.Since(kicked), 2*time.Second)
	case <-time.After(2 * time.Second):
		t.Fatal("the caller's read did not fail within 2 s")
	}
	waitStats(t, srv, func(s Stats) bool { return s.Conns == 0 }, "connection ended")
	st := srv.Stats()
	assert.Equal(t, uint64(1), st.EndedRevoked)
	assert.Equal(t, uint64(1), endedSum(st))
	assert.Empty(t, records(svc))

	// The viewer is held: its next request is refused.
	_, err = dial(addr, "#!::r=live/s,x=1", nil)
	require.Error(t, err)
	assert.Equal(t, []srt.RejectionReason{srt.REJX_UNAUTHORIZED}, rej.of("#!::r=live/s,x=1"))
	assert.InDelta(t, 1.0, refusedOf(t, svc, "held"), 0)
	assert.Zero(t, srv.Stats().Rejected)

	ends := log.ends()
	require.Len(t, ends, 1)
	assert.Equal(t, sessions.Kicked, ends[0].Reason)
}

// A kick and a passphrase revocation of one connection count one end, and
// close its record once, whichever comes first.
func TestSRTKickAndRekey(t *testing.T) {
	// paused stops a connection before it subscribes; then is called
	// when its stream has ended.
	type paused struct {
		at      chan struct{}
		release chan struct{}
		then    func()
	}
	setup := func(p *paused) func(*Server) {
		return func(s *Server) {
			s.serving = func(bool) func() {
				p.at <- struct{}{}
				<-p.release
				return p.then
			}
		}
	}
	// rekey changes the passphrase of s as a reattach does.
	rekey := func(v *views, h *hub.Hub) {
		v.set("s", h, otherPass)
		h.Refuse("srt ")
		h.Refuse()
	}
	check := func(t *testing.T, srv *Server, svc *sessions.Service, log *eventLog) Stats {
		t.Helper()
		waitStats(t, srv, func(s Stats) bool { return s.Conns == 0 }, "connection ended")
		st := srv.Stats()
		assert.Equal(t, uint64(1), endedSum(st), "one end: %+v", st)
		assert.Equal(t, uint64(1), st.EndedRevoked+st.EndedHubClosed, "%+v", st)
		assert.Empty(t, records(svc))
		ends := log.ends()
		require.Len(t, ends, 1, "closed once")
		assert.Equal(t, sessions.Kicked, ends[0].Reason)
		return st
	}

	t.Run("kick first", func(t *testing.T) {
		svc, log := newSessions(t)
		h := audioHub(t)
		v := newViews()
		v.set("s", h, lockedPass)
		p := &paused{at: make(chan struct{}, 1), release: make(chan struct{})}
		srv, addr := serveSecure(t, Options{Secure: v.Secure, Sessions: svc}, setup(p))
		c, err := dial(addr, "live/s", withPass(lockedPass))
		require.NoError(t, err)
		defer c.Close()
		<-p.at
		r := oneRecord(t, svc)
		require.True(t, svc.Kick(r.ID))
		rekey(v, h)
		close(p.release)
		got := waitCapture(t, receive(c, nil, nil))
		require.Error(t, got.err)
		st := check(t, srv, svc, log)
		assert.Equal(t, uint64(1), st.EndedRevoked, "the kick counts, though the hub ended the stream")
	})

	t.Run("revocation first", func(t *testing.T) {
		// The passphrase's errRevoked is the context's first cause; the
		// kick comes after the stream ended, before the end is classified,
		// and the service's revoke is the end that counts.
		svc, log := newSessions(t)
		h := audioHub(t)
		v := newViews()
		v.set("s", h, lockedPass)
		var id string
		p := &paused{at: make(chan struct{}, 1), release: make(chan struct{})}
		p.then = func() { assert.True(t, svc.Kick(id)) }
		srv, addr := serveSecure(t, Options{Secure: v.Secure, Sessions: svc}, setup(p))
		c, err := dial(addr, "live/s", withPass(lockedPass))
		require.NoError(t, err)
		defer c.Close()
		<-p.at
		id = oneRecord(t, svc).ID
		rekey(v, h)
		close(p.release)
		got := waitCapture(t, receive(c, nil, nil))
		require.Error(t, got.err)
		st := check(t, srv, svc, log)
		assert.Equal(t, uint64(1), st.EndedRevoked, "the revoke counts, as sessions_revoked_total does")
	})

	t.Run("while streaming", func(t *testing.T) {
		svc, log := newSessions(t)
		h, rest := liveHub(t, 8)
		v := newViews()
		v.set("s", h, lockedPass)
		srv, addr := serveSecure(t, Options{Secure: v.Secure, Sessions: svc}, nil)
		feeding(t, h, rest)
		c, err := dial(addr, "live/s", withPass(lockedPass, raceLatency(time.Second)))
		require.NoError(t, err)
		defer c.Close()
		readChunks(t, c, 20)
		r := oneRecord(t, svc)
		ch := receive(c, nil, nil)
		var both sync.WaitGroup
		both.Go(func() { assert.True(t, svc.Kick(r.ID)) })
		both.Go(func() { rekey(v, h) })
		both.Wait()
		got := waitCapture(t, ch)
		require.Error(t, got.err)
		check(t, srv, svc, log)
	})
}

// Without Options.Sessions nothing of the gate or the sessions applies: a
// stream ID's query is ignored and no end is counted as revoked.
func TestSRTWithoutSessions(t *testing.T) {
	svc, log := newSessions(t, "s")
	h, rest := liveHub(t, 8)
	v := newViews()
	v.set("s", h, lockedPass)
	srv, addr := serveSecure(t, Options{Secure: v.Secure}, nil)
	feeding(t, h, rest)
	readSome(t, addr, "live/s", withPass(lockedPass))
	readSome(t, addr, "live/s?token=junk", withPass(lockedPass))
	_, err := dial(addr, "live/s", nil)
	require.Error(t, err)
	waitStats(t, srv, func(s Stats) bool { return s.Conns == 0 && endedSum(s) == 2 }, "both ended")
	st := srv.Stats()
	assert.Zero(t, st.EndedRevoked)
	assert.Equal(t, uint64(2), st.EndedGone)
	assert.Equal(t, uint64(1), st.RejectedSecret)
	assert.Equal(t, st.Rejected, rejectedSum(st))
	for _, reason := range []string{"missing", "invalid", "expired", "held"} {
		assert.Zero(t, refusedOf(t, svc, reason), reason)
	}
	assert.Empty(t, records(svc))
	assert.Empty(t, log.ends())
}

// The service's player limits hold in place of the caps of Options, after
// the passphrase: a caller over one is refused as overloaded, counted by
// the service and as caps, and a caller that left gives its seat back.
func TestSRTPlayerLimit(t *testing.T) {
	svc, _ := newSessions(t)
	svc.Configure(sessions.Settings{Limits: sessions.Limits{PerStream: 2}})
	h, rest := liveHub(t, 8)
	v := newViews()
	v.set("s", h, lockedPass)
	rej := newRejections()
	srv, addr := serveSecure(t, Options{Secure: v.Secure, Sessions: svc, MaxPerStream: 1, MaxPerListener: 1, MaxPerIP: 1},
		func(s *Server) { s.request = rej.wrap })
	feeding(t, h, rest)
	a, err := dial(addr, "live/s", withPass(lockedPass))
	require.NoError(t, err)
	defer a.Close()
	b, err := dial(addr, "live/s", withPass(lockedPass))
	require.NoError(t, err, "the caps of 1 do not hold")
	defer b.Close()

	_, err = dial(addr, "#!::r=live/s,x=1", withPass(wrongPass))
	require.Error(t, err)
	assert.Equal(t, []srt.RejectionReason{srt.REJ_BADSECRET}, rej.of("#!::r=live/s,x=1"), "the passphrase comes first")
	assert.Zero(t, refusedOf(t, svc, "limit"))
	_, err = dial(addr, "#!::r=live/s,x=2", withPass(lockedPass))
	require.Error(t, err)
	n := len(rej.of("#!::r=live/s,x=2"))
	assert.Contains(t, rej.of("#!::r=live/s,x=2"), srt.REJX_OVERLOAD)
	assert.InDelta(t, float64(n), refusedOf(t, svc, "limit"), 0)
	assert.Equal(t, uint64(n), srv.Stats().RejectedCaps)
	assert.Equal(t, uint64(2), srv.Stats().Conns)

	_ = a.Close()
	waitStats(t, srv, func(s Stats) bool { return s.Conns == 1 }, "slot freed")
	c, err := dial(addr, "#!::r=live/s,x=3", withPass(lockedPass))
	require.NoError(t, err)
	_ = c.Close()
}

// A play request answered after its server closed, as when an edit replaces
// the listener, gives its seat back: the sessions service outlives the
// server, and a seat kept would count against the stream for good.
func TestSRTPlayAfterCloseFreesSeat(t *testing.T) {
	svc, _ := newSessions(t)
	svc.Configure(sessions.Settings{Limits: sessions.Limits{PerStream: 1}})
	h, _ := liveHub(t, 8)
	v := newViews()
	v.set("s", h, "")
	srv := New(nil, Options{Secure: v.Secure, Sessions: svc})
	require.NoError(t, srv.Close())
	var checks atomic.Int64
	for range 2 { // the limit is one seat
		var reason srt.RejectionReason
		srv.answer(fakeReq{addr: &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5000}, id: "live/s", checks: &checks, reason: &reason})
		assert.Equal(t, srt.REJ_RESOURCE, reason)
	}
	assert.Zero(t, refusedOf(t, svc, "limit"))
	assert.Empty(t, records(svc))
	assert.Equal(t, Stats{}, srv.Stats())
}
