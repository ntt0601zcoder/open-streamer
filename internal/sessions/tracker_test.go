package sessions

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
)

var idRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

func TestOpenListClose(t *testing.T) {
	s, _, _ := newTest(t, nil)
	exp := t0.Add(time.Hour)
	opened := make([]*Session, 0, len(Outputs))
	for i, out := range Outputs {
		g := ipGrant(out, i)
		g.Served = "cam_720p"
		g.Secure = i%2 == 0
		g.Timeshift = out == HLS
		if out == RTSP {
			g = tokenGrant(s, g, "tok-1", exp)
		}
		d := Detail{}
		if out == RTSP {
			d = Detail{Transport: "udp", SRTP: true}
		}
		opened = append(opened, s.Open(g, d, nil))
	}
	recs, total := s.List(Filter{})
	require.Len(t, recs, 6)
	assert.Equal(t, 6, total)
	ids := map[string]bool{}
	byID := map[string]Record{}
	for _, r := range recs {
		assert.Regexp(t, idRE, r.ID)
		ids[r.ID] = true
		byID[r.ID] = r
		assert.True(t, r.StartedAt.Equal(t0), r.StartedAt)
		assert.True(t, r.LastSeenAt.Equal(t0), r.LastSeenAt)
	}
	assert.Len(t, ids, 6)
	for i, x := range opened {
		out := Outputs[i]
		r, ok := s.Get(x.ID())
		require.True(t, ok)
		assert.Equal(t, byID[x.ID()], r)
		assert.Equal(t, "cam", r.Stream)
		assert.Equal(t, "cam_720p", r.Served)
		assert.Equal(t, out, r.Output)
		assert.Equal(t, fmt.Sprintf("10.0.0.%d:4000", i), r.Remote)
		assert.Equal(t, i%2 == 0, r.Secure)
		assert.Equal(t, out == HLS, r.Timeshift)
		assert.False(t, r.Inferred)
		assert.Zero(t, r.Bytes)
		if out == RTSP {
			assert.Equal(t, "udp", r.Transport)
			assert.True(t, r.SRTP)
			assert.True(t, r.Authorized)
			assert.Equal(t, "tok-1", r.TokenID)
			require.NotNil(t, r.TokenExpiresAt)
			assert.True(t, r.TokenExpiresAt.Equal(exp))
		} else {
			assert.Empty(t, r.Transport)
			assert.False(t, r.SRTP)
			assert.False(t, r.Authorized)
			assert.Empty(t, r.TokenID)
			assert.Nil(t, r.TokenExpiresAt)
		}
	}
	for _, x := range opened {
		x.Close()
		_, ok := s.Get(x.ID())
		assert.False(t, ok)
	}
	recs, total = s.List(Filter{})
	assert.Empty(t, recs)
	assert.Zero(t, total)
	assert.Empty(t, s.Counts("cam"))

	// An unknown output records nothing.
	g := grant("webrtc")
	assert.Nil(t, s.Open(g, Detail{}, nil))
	assert.Nil(t, s.openInferred(httpKey{out: "webrtc"}, g))
	_, total = s.List(Filter{})
	assert.Zero(t, total)
	_, ok := s.Get("not an id")
	assert.False(t, ok)
	_, ok = s.Get(strings.Repeat("zz", 16))
	assert.False(t, ok)
}

func TestSessionAddAndSeen(t *testing.T) {
	s, clk, _ := newTest(t, nil)
	x := s.Open(grant(RTMP), Detail{}, nil)
	s.Sweep(t0.Add(5 * time.Second))
	clk.Set(t0.Add(9 * time.Second)) // no sweep: the coarse clock stays
	x.Add(100)
	x.Add(100)
	r, ok := s.Get(x.ID())
	require.True(t, ok)
	assert.Equal(t, uint64(200), r.Bytes)
	assert.True(t, r.LastSeenAt.Equal(t0.Add(5*time.Second)), r.LastSeenAt)
	s.Sweep(t0.Add(7 * time.Second)) // no Add: still the last one
	r, _ = s.Get(x.ID())
	assert.True(t, r.LastSeenAt.Equal(t0.Add(5*time.Second)), r.LastSeenAt)
	assert.True(t, r.StartedAt.Equal(t0))
}

func TestSessionCloseOnce(t *testing.T) {
	s, _, _ := newTest(t, nil)
	var below atomic.Bool
	stop := make(chan struct{})
	var mon sync.WaitGroup
	mon.Go(func() {
		for {
			select {
			case <-stop:
				return
			default:
			}
			if n, _ := s.Totals(RTMP); n < 0 {
				below.Store(true)
			}
		}
	})
	for round := range 200 {
		var kicks atomic.Int32
		x := s.Open(ipGrant(RTMP, round), Detail{}, func() { kicks.Add(1) })
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				<-start
				if i%2 == 0 {
					x.Close()
				} else {
					s.Kick(x.ID())
				}
			})
		}
		close(start)
		wg.Wait()
		x.Close()
		if x.Revoked() == Kicked {
			require.Eventually(t, func() bool { return kicks.Load() == 1 }, waitFor, time.Millisecond)
		} else {
			assert.Empty(t, x.Revoked())
		}
		assert.LessOrEqual(t, kicks.Load(), int32(1))
		n, _ := s.Totals(RTMP)
		assert.Zero(t, n)
	}
	close(stop)
	mon.Wait()
	assert.False(t, below.Load(), "the gauge went below 0")
	assert.Empty(t, s.Counts("cam"))
}

func TestNilService(t *testing.T) {
	var s *Service
	x := s.Open(grant(RTMP), Detail{}, nil)
	assert.Nil(t, x)
	x.Add(10)
	x.Close()
	x.CloseWith("left")
	assert.Empty(t, x.Revoked())
	assert.Empty(t, x.ID())
	assert.False(t, s.Kick("x"))
	recs, total := s.List(Filter{})
	assert.Nil(t, recs)
	assert.Zero(t, total)
	_, ok := s.Get("x")
	assert.False(t, ok)
	assert.Empty(t, s.Counts("cam"))
	n, st := s.Totals(RTMP)
	assert.Zero(t, n)
	assert.Zero(t, st)
	s.Collect(&metrics.Writer{})
}

func TestKick(t *testing.T) {
	s, _, _ := newTest(t, nil)
	var kicks atomic.Int32
	x := s.Open(grant(RTMP), Detail{}, func() { kicks.Add(1) })
	assert.False(t, s.held(x.g.hold))
	assert.True(t, s.Kick(x.ID()))
	assert.False(t, s.Kick(x.ID()))
	require.Eventually(t, func() bool { return kicks.Load() == 1 }, waitFor, time.Millisecond)
	assert.Equal(t, Kicked, x.Revoked())
	_, ok := s.Get(x.ID())
	assert.False(t, ok)
	assert.Equal(t, uint64(1), s.revokedN[RTMP.index()][0].Load())

	hold := s.holdOf("cam", RTMP, netip.MustParseAddr("192.0.2.1"), tag{})
	assert.Equal(t, hold, x.g.hold)
	assert.True(t, s.held(hold))
	assert.False(t, s.held(s.holdOf("cam", RTSP, netip.MustParseAddr("192.0.2.1"), tag{})))
	assert.False(t, s.held(s.holdOf("other", RTMP, netip.MustParseAddr("192.0.2.1"), tag{})))
	s.Sweep(t0.Add(59 * time.Second))
	assert.True(t, s.held(hold))
	s.Sweep(t0.Add(60 * time.Second))
	assert.False(t, s.held(hold))
	assert.Nil(t, s.holds.m.Load(), "no hold in force: the map is nil")

	// A kick of an inferred session ends its record.
	y := inferred(t, s, grant(HLS), "vlc")
	assert.True(t, s.Kick(y.ID()))
	assert.Equal(t, Kicked, y.Revoked())
	_, total := s.List(Filter{})
	assert.Zero(t, total)
	assert.Nil(t, s.inferredOf(y.key))
	assert.False(t, s.Kick("nothex"))
	assert.False(t, s.Kick(strings.Repeat("0", 32)))
}

func TestHoldCap(t *testing.T) {
	s, _, _ := newTest(t, nil)
	const n = 5000
	holds := make([]holdKey, n)
	for i := range n {
		x := s.Open(ipGrant(RTMP, i), Detail{}, nil)
		holds[i] = x.g.hold
		require.True(t, s.Kick(x.ID()))
	}
	m := s.holds.m.Load()
	require.NotNil(t, m)
	assert.Len(t, *m, MaxHolds)
	for i, h := range holds {
		assert.Equal(t, i >= n-MaxHolds, s.held(h), i)
	}
	assert.LessOrEqual(t, len(s.holds.order), 2*MaxHolds+16)

	// A key kicked again moves to the newest end.
	x := s.Open(ipGrant(RTMP, n-MaxHolds), Detail{}, nil)
	require.True(t, s.Kick(x.ID()))
	y := s.Open(ipGrant(RTMP, n), Detail{}, nil)
	require.True(t, s.Kick(y.ID()))
	assert.True(t, s.held(holds[n-MaxHolds]))
	assert.False(t, s.held(holds[n-MaxHolds+1]))
	assert.Len(t, *s.holds.m.Load(), MaxHolds)
}

func TestSweepExpires(t *testing.T) {
	s, _, _ := newTest(t, nil)
	s.Configure(Settings{Secret: []byte("0123456789abcdef0123456789abcdef")})
	var kicks atomic.Int32
	x := s.Open(tokenGrant(s, grant(RTMP), "t", t0.Add(10*time.Second)), Detail{}, func() { kicks.Add(1) })
	s.Sweep(t0.Add(9 * time.Second))
	_, ok := s.Get(x.ID())
	assert.True(t, ok)
	s.Sweep(t0.Add(10 * time.Second))
	_, ok = s.Get(x.ID())
	assert.False(t, ok)
	assert.Equal(t, TokenExpired, x.Revoked())
	require.Eventually(t, func() bool { return kicks.Load() == 1 }, waitFor, time.Millisecond)
	assert.Equal(t, uint64(1), s.revokedN[RTMP.index()][1].Load())
	assert.False(t, s.held(x.g.hold), "only a kick holds")
}

func TestSweepRevokesTokenless(t *testing.T) {
	s, _, l := newTest(t, nil)
	x := s.Open(grant(RTSP), Detail{}, nil)
	s.Sweep(t0.Add(time.Second))
	_, ok := s.Get(x.ID())
	require.True(t, ok)
	l.setPlayAuth("cam", true)
	s.Sweep(t0.Add(2 * time.Second))
	_, ok = s.Get(x.ID())
	assert.False(t, ok)
	assert.Equal(t, Auth, x.Revoked())
	assert.Equal(t, uint64(1), s.revokedN[RTSP.index()][2].Load())
}

func TestSweepKeepsTokenOnOpenStream(t *testing.T) {
	s, _, l := newTest(t, nil)
	s.Configure(Settings{Secret: []byte("0123456789abcdef0123456789abcdef")})
	x := s.Open(tokenGrant(s, grant(RTMP), "t", t0.Add(time.Hour)), Detail{}, nil)
	r, _ := s.Get(x.ID())
	assert.True(t, r.Authorized)
	l.setPlayAuth("cam", true)
	for i := range 10 {
		s.Sweep(t0.Add(time.Duration(i+1) * time.Second))
	}
	r, ok := s.Get(x.ID())
	require.True(t, ok)
	assert.True(t, r.Authorized)
	assert.Empty(t, x.Revoked())
}

func TestSweepRevokesOldSecret(t *testing.T) {
	s, _, l := newTest(t, nil)
	l.setPlayAuth("cam", true)
	s.Configure(Settings{Secret: []byte("secret-one-secret-one-secret-one")})
	x := s.Open(tokenGrant(s, grant(SRT), "t", t0.Add(time.Hour)), Detail{}, nil)
	s.Configure(Settings{Secret: []byte("secret-two-secret-two-secret-two")})
	s.Sweep(t0.Add(time.Second))
	assert.Equal(t, Auth, x.Revoked())

	// The same secret and another idle timeout: the same generation.
	y := s.Open(tokenGrant(s, grant(SRT), "t", t0.Add(time.Hour)), Detail{}, nil)
	s.Configure(Settings{Secret: []byte("secret-two-secret-two-secret-two"), IdleTimeout: time.Minute})
	s.Sweep(t0.Add(2 * time.Second))
	_, ok := s.Get(y.ID())
	assert.True(t, ok)

	// On an open stream another secret changes nothing, until play_auth
	// turns on.
	l.setPlayAuth("cam", false)
	s.Configure(Settings{Secret: []byte("secret-333-secret-333-secret-333")})
	s.Sweep(t0.Add(3 * time.Second))
	_, ok = s.Get(y.ID())
	assert.True(t, ok)
	l.setPlayAuth("cam", true)
	s.Sweep(t0.Add(4 * time.Second))
	assert.Equal(t, Auth, y.Revoked())

	// The secret removed: no token is good any more.
	s.Configure(Settings{Secret: []byte("secret-444-secret-444-secret-444")})
	z := s.Open(tokenGrant(s, grant(SRT), "t", t0.Add(time.Hour)), Detail{}, nil)
	s.Configure(Settings{})
	s.Sweep(t0.Add(5 * time.Second))
	assert.Equal(t, Auth, z.Revoked())
}

func TestSweepIdle(t *testing.T) {
	s, _, _ := newTest(t, nil)
	s.Configure(Settings{IdleTimeout: 30 * time.Second})
	x := inferred(t, s, grant(DASH), "ff")
	c := s.Open(grant(HTTPTS), Detail{}, func() { t.Error("an idle reap kicks nothing") })
	s.Sweep(t0.Add(29 * time.Second))
	_, ok := s.Get(x.ID())
	require.True(t, ok)
	s.Sweep(t0.Add(30 * time.Second))
	_, ok = s.Get(x.ID())
	assert.False(t, ok)
	assert.Empty(t, x.Revoked(), "idle is no revoke")
	for i := range numOutputs {
		for j := range revokeReasons {
			assert.Zero(t, s.revokedN[i][j].Load())
		}
	}
	s.Sweep(t0.Add(time.Hour))
	_, ok = s.Get(c.ID())
	assert.True(t, ok, "a connection session is never idle")

	// A touch keeps it; the default is 30 s.
	s.Configure(Settings{})
	y := inferred(t, s, grant(HLS), "ff")
	s.Sweep(t0.Add(time.Hour + 20*time.Second))
	require.Same(t, y, s.inferredOf(y.key))
	s.inferredOf(y.key).Add(10)
	s.Sweep(t0.Add(time.Hour + 49*time.Second))
	_, ok = s.Get(y.ID())
	assert.True(t, ok)
	s.Sweep(t0.Add(time.Hour + 50*time.Second))
	_, ok = s.Get(y.ID())
	assert.False(t, ok)
}

// TestSweepIdleLongSegments: a viewer of long segments asks for nothing for
// about one of them, so two of them bound its idle time when they are longer
// than the idle timeout; also while the stream's lookup fails.
func TestSweepIdleLongSegments(t *testing.T) {
	segment := 20 * time.Second
	ok := true
	s := New(Options{
		Now:    func() time.Time { return t0 },
		Lookup: func(served string) (Info, bool) { return Info{Stream: served, Segment: segment}, ok },
	})
	s.Configure(Settings{IdleTimeout: 30 * time.Second})
	alive := func(x *Session, at time.Duration) bool {
		s.Sweep(t0.Add(at))
		_, found := s.Get(x.ID())
		return found
	}
	x := inferred(t, s, grant(HLS), "ff")
	assert.True(t, alive(x, 30*time.Second))
	ok = false
	assert.True(t, alive(x, 39*time.Second), "between two generations")
	ok = true
	assert.False(t, alive(x, 40*time.Second))

	segment = 10 * time.Second
	s.Sweep(t0)
	x = inferred(t, s, grant(HLS), "ff")
	assert.True(t, alive(x, 29*time.Second))
	assert.False(t, alive(x, 30*time.Second), "the timeout, when it is longer")
}

func TestSweepStreamBetweenGenerations(t *testing.T) {
	s, _, l := newTest(t, nil)
	s.Configure(Settings{IdleTimeout: time.Minute})
	l.setPlayAuth("cam", true)
	inf := inferred(t, s, grant(HLS), "ff")
	conn := s.Open(grant(RTMP), Detail{}, nil)
	l.setPlayAuth("cam", false)
	tokenless := s.Open(grant(RTSP), Detail{}, nil)
	l.setPlayAuth("cam", true)
	inf.Add(5)
	conn.Add(7)
	before, _ := s.List(Filter{})

	l.setFail("cam", true)
	for i := range 5 {
		at := t0.Add(time.Duration(i+1) * time.Second)
		s.Sweep(at)
		inf.Add(0) // the player keeps polling
	}
	after, _ := s.List(Filter{})
	require.Len(t, after, 3)
	for i := range before {
		assert.Equal(t, before[i].ID, after[i].ID)
		assert.Equal(t, before[i].StartedAt, after[i].StartedAt)
		assert.Equal(t, before[i].Bytes, after[i].Bytes)
	}
	assert.Empty(t, tokenless.Revoked())
	l.setFail("cam", false)
	s.Sweep(t0.Add(6 * time.Second))
	assert.Equal(t, Auth, tokenless.Revoked())
	assert.Equal(t, Auth, conn.Revoked(), "a tokenless connection on a play_auth stream")

	// A stream that never comes back: its inferred session ends by idle.
	l.setPlayAuth("gone", true)
	g := grant(DASH)
	g.Stream, g.Served = "gone", "gone"
	gone := inferred(t, s, g, "ff")
	l.setFail("gone", true)
	s.Sweep(t0.Add(65 * time.Second))
	_, ok := s.Get(gone.ID())
	assert.True(t, ok)
	s.Sweep(t0.Add(66 * time.Second))
	_, ok = s.Get(gone.ID())
	assert.False(t, ok)
	assert.Empty(t, gone.Revoked())
}

func TestSweepAsksOncePerName(t *testing.T) {
	s, _, l := newTest(t, nil)
	for i := range 50 {
		s.Open(ipGrant(RTMP, i), Detail{}, nil)
	}
	s.Sweep(t0.Add(time.Second))
	l.mu.Lock()
	defer l.mu.Unlock()
	assert.Equal(t, map[string]int{"cam": 1}, l.asked)
}

func TestEventsRateLimited(t *testing.T) {
	r := &recorder{}
	bus := runBus(t, r)
	s, clk, _ := newTest(t, bus)
	xs := make([]*Session, 0, 1000)
	for i := range 1000 {
		xs = append(xs, inferred(t, s, grant(HLS), ua(i)))
	}
	r.wait(t, EventBurst)
	_, total := s.List(Filter{})
	assert.Equal(t, 1000, total)
	assert.Equal(t, uint64(800), s.suppressed.Load())
	announced := map[string]bool{}
	for _, x := range xs {
		if x.announced {
			announced[x.ID()] = true
		}
	}
	assert.Len(t, announced, EventBurst)
	for _, x := range xs {
		x.Close()
	}
	r.wait(t, 2*EventBurst)
	ends := r.of(events.SessionEnded.Type())
	require.Len(t, ends, EventBurst)
	for _, ev := range ends {
		assert.True(t, announced[ev.Data.(events.SessionEnd).ID])
	}
	assert.Len(t, r.of(events.SessionStarted.Type()), EventBurst)

	// One second later: 50 more.
	clk.Set(t0.Add(time.Second))
	n := 0
	for i := range 60 {
		if inferred(t, s, grant(DASH), ua(i)).announced {
			n++
		}
	}
	assert.Equal(t, EventRate, n)
	assert.Equal(t, uint64(810), s.suppressed.Load())

	// RTMP, RTSP and SRT sessions are not limited (their listeners' caps
	// bound them) and take nothing from the bucket.
	s.events.mu.Lock()
	before := s.events.tokens
	s.events.mu.Unlock()
	for i := range 1000 {
		s.Open(ipGrant(RTMP, i), Detail{}, nil)
	}
	r.wait(t, 2*EventBurst+EventRate+1000)
	assert.Len(t, r.of(events.SessionStarted.Type()), EventBurst+EventRate+1000)
	s.events.mu.Lock()
	assert.InDelta(t, before, s.events.tokens, 1e-9)
	s.events.mu.Unlock()
	assert.Equal(t, uint64(810), s.suppressed.Load())

	// The bucket refills to its burst, never past it.
	clk.Set(t0.Add(time.Hour))
	assert.True(t, s.takeEvent())
	s.events.mu.Lock()
	assert.InDelta(t, float64(EventBurst-1), s.events.tokens, 1e-9)
	s.events.mu.Unlock()
}

// An HTTP-TS session is opened per GET and no listener cap bounds it: a
// client that opens and closes one in a loop gets at most EventBurst +
// EventRate × span of them announced, a pair each, and the rest counted
// suppressed (R-SE18).
func TestEventsRateLimitedHTTPTS(t *testing.T) {
	r := &recorder{}
	bus := runBus(t, r)
	s, clk, _ := newTest(t, bus)
	loop := func(n int) (announced int) {
		for range n {
			x := s.Open(grant(HTTPTS), Detail{}, nil)
			require.NotNil(t, x)
			if x.announced {
				announced++
			}
			x.CloseWith("closed")
		}
		return announced
	}
	assert.Equal(t, EventBurst, loop(1000))
	assert.Equal(t, uint64(1000-EventBurst), s.suppressed.Load())
	clk.Set(t0.Add(2 * time.Second))
	assert.Equal(t, 2*EventRate, loop(1000), "the bucket refilled for 2 s")
	assert.Equal(t, uint64(2000-EventBurst-2*EventRate), s.suppressed.Load())
	want := EventBurst + 2*EventRate
	r.wait(t, 2*want)
	assert.Len(t, r.of(events.SessionStarted.Type()), want)
	assert.Len(t, r.of(events.SessionEnded.Type()), want, "a pair is never split")
	_, total := s.List(Filter{})
	assert.Zero(t, total)
}

func TestEventsOrder(t *testing.T) {
	t.Run("pending", func(t *testing.T) {
		r := &recorder{}
		bus := runBus(t, r)
		s, _, _ := newTest(t, bus)
		var checked atomic.Int32
		s.pendingHook = func(x *Session) {
			promoted := int(checked.Load()) // the opens before this one
			assert.True(t, inShard(s, x.ID()))
			recs, total := s.List(Filter{})
			assert.Equal(t, promoted, total)
			for _, r := range recs {
				assert.NotEqual(t, x.ID(), r.ID)
			}
			_, ok := s.Get(x.ID())
			assert.False(t, ok)
			n := 0
			for _, c := range s.Counts("cam") {
				n += c
			}
			assert.Equal(t, promoted, n)
			assert.False(t, s.Kick(x.ID()))
			s.Sweep(t0.Add(time.Hour))
			assert.True(t, inShard(s, x.ID()), "the sweep reaps no pending entry")
			assert.Equal(t, uint64(promoted), bus.Stats().Published, "its start is not on the bus yet")
			checked.Add(1)
		}
		x := s.Open(grant(RTMP), Detail{}, nil)
		y := inferred(t, s, grant(HLS), "ff")
		assert.Equal(t, int32(2), checked.Load())
		assert.Equal(t, uint64(2), bus.Stats().Published)
		_, total := s.List(Filter{})
		assert.Equal(t, 2, total)
		assert.False(t, x.ended.Load())
		assert.False(t, y.ended.Load())
	})

	t.Run("concurrent kicks", func(t *testing.T) {
		gate := make(chan struct{})
		r := &recorder{gate: gate}
		bus := runBus(t, r)
		s, _, _ := newTest(t, bus)
		done := make(chan struct{})
		var kicker sync.WaitGroup
		kicker.Go(func() {
			for i := 0; ; i++ {
				select {
				case <-done:
					return
				default:
				}
				recs, _ := s.List(Filter{})
				for _, rec := range recs {
					s.Kick(rec.ID)
				}
				s.Sweep(t0.Add(time.Duration(i) * time.Millisecond))
			}
		})
		var openers sync.WaitGroup
		var mu sync.Mutex
		var all []*Session
		for w := range 8 {
			openers.Go(func() {
				for i := range 125 {
					var x *Session
					if i%10 == 0 {
						g := ipGrant(HLS, w)
						g.Remote = netip.AddrPortFrom(g.Remote.Addr(), 0)
						x = s.openInferred(keyOf(s, g, ua(i)), g)
					} else {
						x = s.Open(ipGrant(RTMP, w*1000+i), Detail{}, nil)
					}
					mu.Lock()
					all = append(all, x)
					mu.Unlock()
				}
			})
		}
		openers.Wait()
		close(done)
		kicker.Wait()
		for _, x := range all {
			x.CloseWith("left")
		}
		close(gate)
		announced := 0
		for _, x := range all {
			if x.announced {
				announced++
			}
		}
		require.Len(t, all, 1000)
		r.wait(t, 2*announced)
		starts := map[string]uint64{}
		ends := map[string]uint64{}
		for _, ev := range r.all() {
			switch ev.Type {
			case events.SessionStarted.Type():
				id := ev.Data.(events.Session).ID
				_, dup := starts[id]
				assert.False(t, dup, id)
				starts[id] = ev.Seq
			case events.SessionEnded.Type():
				id := ev.Data.(events.SessionEnd).ID
				_, dup := ends[id]
				assert.False(t, dup, id)
				ends[id] = ev.Seq
			}
		}
		assert.Len(t, starts, announced)
		assert.Len(t, ends, announced)
		for id, end := range ends {
			start, ok := starts[id]
			if assert.True(t, ok, id) {
				assert.Less(t, start, end, id)
			}
		}
	})

	t.Run("concurrent first requests", func(t *testing.T) {
		r := &recorder{}
		bus := runBus(t, r)
		s, _, _ := newTest(t, bus)
		entered := make(chan *Session, 1)
		release := make(chan struct{})
		var once sync.Once
		s.pendingHook = func(x *Session) {
			once.Do(func() {
				entered <- x
				<-release
			})
		}
		g := grant(HLS)
		g.Remote = netip.AddrPortFrom(g.Remote.Addr(), 0)
		key := keyOf(s, g, "ff")
		var returned atomic.Int32
		var wg sync.WaitGroup
		got := make([]*Session, 8)
		for i := range 8 {
			wg.Go(func() {
				x := s.openInferred(key, g)
				x.Add(100)
				got[i] = x
				returned.Add(1)
			})
		}
		pending := <-entered
		require.Eventually(t, func() bool { return returned.Load() == 7 }, waitFor, time.Millisecond)
		_, total := s.List(Filter{})
		assert.Zero(t, total)
		_, ok := s.Get(pending.ID())
		assert.False(t, ok)
		assert.Empty(t, s.Counts("cam"))
		assert.False(t, s.Kick(pending.ID()))
		s.Sweep(t0.Add(time.Hour))
		assert.True(t, inShard(s, pending.ID()))
		close(release)
		wg.Wait()
		for _, x := range got {
			assert.Same(t, pending, x)
		}
		recs, total := s.List(Filter{})
		require.Equal(t, 1, total)
		assert.Equal(t, uint64(800), recs[0].Bytes)
		r.wait(t, 1)
		assert.Len(t, r.of(events.SessionStarted.Type()), 1)
		assert.Equal(t, uint64(1), bus.Stats().Published)
		s.events.mu.Lock()
		assert.InDelta(t, float64(EventBurst-1), s.events.tokens, 1e-9)
		s.events.mu.Unlock()
		assert.Zero(t, s.suppressed.Load())
	})

	t.Run("closed while pending", func(t *testing.T) {
		r := &recorder{}
		bus := runBus(t, r)
		s, _, _ := newTest(t, bus)
		release := make(chan struct{})
		entered := make(chan struct{})
		var once sync.Once
		s.pendingHook = func(*Session) {
			once.Do(func() {
				close(entered)
				<-release
			})
		}
		g := grant(DASH)
		g.Remote = netip.AddrPortFrom(g.Remote.Addr(), 0)
		key := keyOf(s, g, "ff")
		var first *Session
		var wg sync.WaitGroup
		wg.Go(func() { first = s.openInferred(key, g) })
		<-entered
		other := s.openInferred(key, g)
		other.CloseWith("gone")
		other.CloseWith("again")
		close(release)
		wg.Wait()
		assert.Same(t, first, other)
		_, total := s.List(Filter{})
		assert.Zero(t, total)
		assert.Empty(t, s.Counts("cam"))
		n, started := s.Totals(DASH)
		assert.Zero(t, n)
		assert.Zero(t, started)
		assert.Zero(t, s.total.Load())
		r.wait(t, 2)
		ends := r.of(events.SessionEnded.Type())
		require.Len(t, ends, 1)
		assert.Equal(t, "gone", ends[0].Data.(events.SessionEnd).Reason)
		assert.Less(t, r.of(events.SessionStarted.Type())[0].Seq, ends[0].Seq)
	})
}

func TestRunEndsInferredAtShutdown(t *testing.T) {
	r := &recorder{}
	bus := runBus(t, r)
	s, _, _ := newTest(t, bus)
	s.events.mu.Lock()
	s.events.tokens = 2
	s.events.mu.Unlock()
	a := inferred(t, s, grant(HLS), "a")
	b := inferred(t, s, grant(HLS), "b")
	c := inferred(t, s, grant(DASH), "c")
	require.True(t, a.announced)
	require.True(t, b.announced)
	require.False(t, c.announced)
	var kicks atomic.Int32
	conn := s.Open(grant(RTMP), Detail{}, func() { kicks.Add(1) })
	cancel, done := runService(t, s, nil, nil)
	cancel()
	select {
	case <-done:
	case <-time.After(waitFor):
		t.Fatal("Run did not return")
	}
	recs, total := s.List(Filter{})
	assert.Empty(t, recs)
	assert.Zero(t, total)
	r.wait(t, 6)
	ends := r.of(events.SessionEnded.Type())
	require.Len(t, ends, 3)
	got := map[string]string{}
	for _, ev := range ends {
		d := ev.Data.(events.SessionEnd)
		got[d.ID] = d.Reason
	}
	assert.Equal(t, map[string]string{a.ID(): "shutdown", b.ID(): "shutdown", conn.ID(): "shutdown"}, got)
	assert.Zero(t, kicks.Load())
	for _, x := range []*Session{a, b, c, conn} {
		assert.Empty(t, x.Revoked(), "the shutdown pass revokes nothing")
	}
	published := bus.Stats().Published
	conn.CloseWith("hub_closed")
	assert.Equal(t, published, bus.Stats().Published)
	assert.Zero(t, kicks.Load())
	n, _ := s.Totals(RTMP)
	assert.Zero(t, n)
}

func TestEvents(t *testing.T) {
	r := &recorder{}
	var s *Service
	var listed atomic.Int32
	r.onEvent = func(events.Event) {
		s.List(Filter{}) // no shard lock is held while an event is published
		listed.Add(1)
	}
	bus := runBus(t, r)
	s, clk, _ := newTest(t, bus)
	s.Configure(Settings{Secret: []byte("0123456789abcdef0123456789abcdef")})

	g := tokenGrant(s, grant(RTSP), "tid", t0.Add(time.Hour))
	g.Served = "cam_720p"
	g.Secure = true
	x := s.Open(g, Detail{Transport: "tcp", SRTP: true}, nil)
	r.wait(t, 1)
	ev := r.all()[0]
	assert.Equal(t, events.SessionStarted.Type(), ev.Type)
	assert.Equal(t, "cam", ev.Stream)
	rec, _ := s.Get(x.ID())
	assert.Equal(t, events.Session{
		ID: rec.ID, Direction: DirPlay, Served: rec.Served, Output: string(rec.Output), Remote: rec.Remote, Secure: rec.Secure,
		Transport: rec.Transport, SRTP: rec.SRTP, Inferred: rec.Inferred, Timeshift: rec.Timeshift,
		Authorized: rec.Authorized, TokenID: rec.TokenID, TokenExpiresAt: *rec.TokenExpiresAt, StartedAt: rec.StartedAt,
	}, ev.Data)
	x.Add(1000)
	clk.Set(t0.Add(1500 * time.Millisecond))
	x.CloseWith("left")
	r.wait(t, 2)
	end := r.all()[1].Data.(events.SessionEnd)
	assert.Equal(t, "left", end.Reason)
	assert.Equal(t, uint64(1000), end.Bytes)
	assert.Equal(t, int64(1500), end.DurationMS)
	assert.Equal(t, ev.Data, end.Session)
	assert.Equal(t, "cam", r.all()[1].Stream)

	// A kick: kicked, and the output's later close adds nothing.
	y := s.Open(grant(RTMP), Detail{}, nil)
	require.True(t, s.Kick(y.ID()))
	y.CloseWith("write_error")
	r.wait(t, 4)
	assert.Equal(t, Kicked, r.all()[3].Data.(events.SessionEnd).Reason)

	// Close(): closed.
	z := s.Open(grant(SRT), Detail{}, nil)
	z.Close()
	r.wait(t, 6)
	assert.Equal(t, "closed", r.all()[5].Data.(events.SessionEnd).Reason)

	// An inferred session publishes both; its idle reap says idle.
	in := inferred(t, s, grant(HLS), "ff")
	s.Sweep(t0.Add(time.Hour))
	r.wait(t, 8)
	evs := r.all()
	assert.Equal(t, events.SessionStarted.Type(), evs[6].Type)
	assert.True(t, evs[6].Data.(events.Session).Inferred)
	assert.Equal(t, "192.0.2.1", evs[6].Data.(events.Session).Remote)
	idle := evs[7].Data.(events.SessionEnd)
	assert.Equal(t, in.ID(), idle.ID)
	assert.Equal(t, "idle", idle.Reason)
	require.Eventually(t, func() bool { return listed.Load() == 8 }, waitFor, time.Millisecond)
	assert.Len(t, evs, 8)

	// A nil bus publishes nothing and panics nowhere.
	q, _, _ := newTest(t, nil)
	w := q.Open(grant(RTMP), Detail{}, nil)
	w.Close()
	v := inferred(t, q, grant(HLS), "ff")
	assert.True(t, q.Kick(v.ID()))
}

func TestRevokeWithoutRun(t *testing.T) {
	s, _, _ := newTest(t, nil)
	var ran atomic.Int32
	x := s.Open(grant(RTMP), Detail{}, func() { ran.Add(1) })
	require.True(t, s.Kick(x.ID()))
	require.Eventually(t, func() bool { return ran.Load() == 1 }, waitFor, time.Millisecond)
	s.Configure(Settings{Secret: []byte("0123456789abcdef0123456789abcdef")})
	y := s.Open(tokenGrant(s, grant(RTMP), "t", t0.Add(time.Second)), Detail{}, func() { ran.Add(1) })
	s.Sweep(t0.Add(time.Second))
	require.Eventually(t, func() bool { return ran.Load() == 2 }, waitFor, time.Millisecond)
	assert.Equal(t, TokenExpired, y.Revoked())

	// Kicks racing Run's end: no WaitGroup misuse, every kick func of a
	// kicked session runs once, and Run waits for the ones it tracked.
	for round := range 20 {
		s, _, _ := newTest(t, nil)
		release := make(chan struct{})
		var runs [8]atomic.Int32
		xs := make([]*Session, 8)
		for i := range xs {
			xs[i] = s.Open(ipGrant(RTMP, i), Detail{}, func() {
				runs[i].Add(1)
				<-release
			})
		}
		cancel, done := runService(t, s, nil, nil)
		require.True(t, s.Kick(xs[0].ID()), "tracked") // Run waits for this one
		var kicked [8]bool
		kicked[0] = true
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := 1; i < 8; i++ {
			wg.Go(func() {
				<-start
				kicked[i] = s.Kick(xs[i].ID())
			})
		}
		wg.Go(func() {
			<-start
			cancel()
		})
		close(start)
		wg.Wait()
		require.Eventually(t, func() bool { return !isRunning(s) }, waitFor, time.Millisecond)
		assert.False(t, closedChan(done), "round %d: Run returned before a kick it tracked", round)
		close(release)
		select {
		case <-done:
		case <-time.After(waitFor):
			t.Fatal("Run did not return")
		}
		for i := range xs {
			want := int32(0)
			if kicked[i] {
				want = 1
			}
			require.Eventually(t, func() bool { return runs[i].Load() == want }, waitFor, time.Millisecond)
			if kicked[i] {
				assert.Equal(t, Kicked, xs[i].Revoked())
			} else {
				assert.Empty(t, xs[i].Revoked())
			}
		}
	}
}

// A kick's reason is readable as soon as its shard is unlocked: an output
// that ends in that window reads Revoked() == Kicked, so its end counter
// and the service's revoke counter agree. Kick asks the clock for the hold
// after the unlock and before its finish.
func TestKickRevokedBeforeUnlock(t *testing.T) {
	var (
		x    atomic.Pointer[Session]
		read atomic.Pointer[string]
	)
	s := New(Options{Now: func() time.Time {
		if y := x.Load(); y != nil && y.ended.Load() {
			r := y.Revoked()
			read.CompareAndSwap(nil, &r)
		}
		return t0
	}})
	y := s.Open(grant(RTMP), Detail{}, nil)
	x.Store(y)
	require.True(t, s.Kick(y.ID()))
	require.NotNil(t, read.Load(), "the clock was asked after the unlock")
	assert.Equal(t, Kicked, *read.Load())
}

func TestKickBlockedDoesNotStall(t *testing.T) {
	s, clk, _ := newTest(t, nil)
	s.Configure(Settings{Secret: []byte("0123456789abcdef0123456789abcdef")})
	release := make(chan struct{})
	var entered atomic.Int32
	block := func() {
		entered.Add(1)
		<-release
	}
	exp := t0.Add(10 * time.Second)
	for i := range 200 {
		s.Open(tokenGrant(s, ipGrant(RTMP, i), "shared", exp), Detail{}, block)
	}
	live := s.Open(grant(SRT), Detail{}, block)
	later := s.Open(tokenGrant(s, ipGrant(RTSP, 300), "later", t0.Add(20*time.Second)), Detail{}, block)
	clockC := make(chan time.Time)
	cancel, done := runService(t, s, clockC, nil)

	returnsSoon(t, "Sweep", func() { s.Sweep(exp) })
	_, total := s.List(Filter{})
	assert.Equal(t, 2, total)
	require.Eventually(t, func() bool { return entered.Load() == 200 }, waitFor, time.Millisecond)

	// The coarse clock still advances.
	clk.Set(t0.Add(15 * time.Second))
	clockC <- t0
	require.Eventually(t, func() bool {
		live.Add(1)
		r, _ := s.Get(live.ID())
		return r.LastSeenAt.Equal(t0.Add(15 * time.Second))
	}, waitFor, time.Millisecond)

	returnsSoon(t, "the second Sweep", func() { s.Sweep(t0.Add(20 * time.Second)) })
	assert.Equal(t, TokenExpired, later.Revoked())
	returnsSoon(t, "Kick", func() { assert.True(t, s.Kick(live.ID())) })
	require.Eventually(t, func() bool { return entered.Load() == 202 }, waitFor, time.Millisecond)

	cancel()
	require.Eventually(t, func() bool { return !isRunning(s) }, waitFor, time.Millisecond)
	assert.False(t, closedChan(done), "Run returned while its kicks block")
	close(release)
	select {
	case <-done:
	case <-time.After(waitFor):
		t.Fatal("Run did not return")
	}
}

func TestRunTicks(t *testing.T) {
	s, clk, _ := newTest(t, nil)
	s.Configure(Settings{IdleTimeout: time.Second})
	clockC, sweepC := make(chan time.Time), make(chan time.Time)
	_, _ = runService(t, s, clockC, sweepC)
	x := inferred(t, s, grant(HLS), "ff")
	clk.Set(t0.Add(time.Minute))
	sweepC <- t0
	require.Eventually(t, func() bool { _, ok := s.Get(x.ID()); return !ok }, waitFor, time.Millisecond)
	assert.Equal(t, t0.Add(time.Minute).UnixNano(), s.clock.Load())
}

func TestRunDefaultTicks(t *testing.T) {
	s := New(Options{})
	c, w, stop := s.ticks()
	assert.NotNil(t, c)
	assert.NotNil(t, w)
	stop()
	info, ok := s.lookup("anything")
	assert.True(t, ok)
	assert.False(t, info.PlayAuth)
}

func TestTrackerCaps(t *testing.T) {
	s, _, _ := newTest(t, nil)
	g := grant(HLS)
	for i := range MaxSessions {
		key := httpKey{v: viewer{uint64(i), uint64(i) * 7}, out: HLS}
		require.NotNil(t, s.openInferred(key, g))
	}
	assert.Nil(t, s.openInferred(httpKey{v: viewer{1 << 40, 1}, out: HLS}, g))
	assert.Equal(t, uint64(1), s.untracked.Load())
	// A key that has a session still finds it.
	assert.NotNil(t, s.openInferred(httpKey{v: viewer{5, 35}, out: HLS}, g))
	x := s.Open(grant(RTMP), Detail{}, nil)
	_, ok := s.Get(x.ID())
	assert.True(t, ok)
	_, total := s.List(Filter{Limit: 1})
	assert.Equal(t, MaxSessions+1, total)
}

func TestListFilterAndOrder(t *testing.T) {
	s, clk, _ := newTest(t, nil)
	open := func(at time.Duration, stream string, out Output) *Session {
		clk.Set(t0.Add(at))
		g := grant(out)
		g.Stream, g.Served = stream, stream
		return s.Open(g, Detail{}, nil)
	}
	a := open(3*time.Second, "cam", RTMP)
	b := open(1*time.Second, "cam", HTTPTS)
	c := open(2*time.Second, "lobby", RTMP)
	d := open(2*time.Second, "cam", RTMP)
	e := open(5*time.Second, "lobby", SRT)
	ids := func(recs []Record) []string {
		out := make([]string, 0, len(recs))
		for _, r := range recs {
			out = append(out, r.ID)
		}
		return out
	}
	first, second := c.ID(), d.ID()
	if second < first {
		first, second = second, first
	}
	recs, total := s.List(Filter{})
	assert.Equal(t, 5, total)
	assert.Equal(t, []string{b.ID(), first, second, a.ID(), e.ID()}, ids(recs))

	recs, total = s.List(Filter{Stream: "cam"})
	assert.Equal(t, 3, total)
	assert.Equal(t, []string{b.ID(), d.ID(), a.ID()}, ids(recs))
	recs, total = s.List(Filter{Output: RTMP})
	assert.Equal(t, 3, total)
	assert.ElementsMatch(t, []string{a.ID(), c.ID(), d.ID()}, ids(recs))
	recs, total = s.List(Filter{Stream: "lobby", Output: RTMP})
	assert.Equal(t, 1, total)
	assert.Equal(t, []string{c.ID()}, ids(recs))
	recs, total = s.List(Filter{Limit: 2})
	assert.Equal(t, 5, total)
	assert.Equal(t, []string{b.ID(), first}, ids(recs))
	recs, total = s.List(Filter{Stream: "none"})
	assert.Zero(t, total)
	assert.Empty(t, recs)
}

func TestListUnderLoad(t *testing.T) {
	s, _, _ := newTest(t, nil)
	var wg sync.WaitGroup
	var lists sync.WaitGroup
	lists.Go(func() {
		for range 200 {
			recs, total := s.List(Filter{})
			assert.Len(t, recs, total)
			for _, r := range recs {
				assert.Regexp(t, idRE, r.ID)
				assert.Equal(t, r.Stream, r.Served)
				assert.True(t, strings.HasPrefix(r.Stream, "s"), r.Stream)
				assert.GreaterOrEqual(t, r.Output.index(), 0)
				_, err := netip.ParseAddrPort(r.Remote)
				assert.NoError(t, err)
			}
		}
	})
	for w := range 8 {
		wg.Go(func() {
			for i := range 5000 {
				g := ipGrant(Outputs[i%numOutputs], w*5000+i)
				g.Stream = fmt.Sprintf("s%d", w)
				g.Served = g.Stream
				x := s.Open(g, Detail{}, nil)
				x.Add(i)
				x.Close()
			}
		})
	}
	wg.Wait()
	lists.Wait()
	_, total := s.List(Filter{})
	assert.Zero(t, total)
}

func TestCountsAgree(t *testing.T) {
	s, _, l := newTest(t, nil)
	s.Configure(Settings{Secret: []byte("0123456789abcdef0123456789abcdef"), IdleTimeout: 3 * time.Second})
	rng := rand.New(rand.NewPCG(1, 2))
	streams := []string{"a", "b", "c"}
	var live []*Session
	now := t0
	for step := range 10_000 {
		switch rng.IntN(6) {
		case 0, 1:
			g := ipGrant(Outputs[rng.IntN(numOutputs)], step)
			g.Stream = streams[rng.IntN(3)]
			g.Served = g.Stream
			if rng.IntN(3) == 0 {
				g = tokenGrant(s, g, "t", now.Add(time.Duration(rng.IntN(10))*time.Second))
			}
			if g.Output == HLS || g.Output == DASH {
				live = append(live, inferred(t, s, g, ua(rng.IntN(50))))
			} else {
				live = append(live, s.Open(g, Detail{}, nil))
			}
		case 2:
			if len(live) > 0 {
				live[rng.IntN(len(live))].Close()
			}
		case 3:
			if len(live) > 0 {
				s.Kick(live[rng.IntN(len(live))].ID())
			}
		case 4:
			now = now.Add(time.Duration(rng.IntN(1500)) * time.Millisecond)
			l.setPlayAuth(streams[rng.IntN(3)], rng.IntN(4) == 0)
			s.Sweep(now)
		case 5:
			if len(live) > 0 {
				live[rng.IntN(len(live))].Add(rng.IntN(1000))
			}
		}
	}
	recs, total := s.List(Filter{})
	assert.Len(t, recs, total)
	assert.Equal(t, int64(total), s.total.Load())
	byOutput := map[Output]int{}
	byStream := map[string]map[Output]int{}
	for _, r := range recs {
		byOutput[r.Output]++
		if byStream[r.Stream] == nil {
			byStream[r.Stream] = map[Output]int{}
		}
		byStream[r.Stream][r.Output]++
	}
	for _, out := range Outputs {
		n, started := s.Totals(out)
		assert.Equal(t, byOutput[out], n, out)
		assert.GreaterOrEqual(t, started, uint64(n))
	}
	for _, st := range streams {
		want := byStream[st]
		if want == nil {
			want = map[Output]int{}
		}
		assert.Equal(t, want, s.Counts(st), st)
	}
	assert.NotZero(t, total, "the sequence leaves some sessions")
}

func TestShared(t *testing.T) {
	s, _, _ := newTest(t, nil)
	g := grant(HLS)
	g.Remote = netip.AddrPortFrom(g.Remote.Addr(), 0)
	v := s.viewerOf(g.Served, false, g.Remote.Addr(), "ff", tag{})
	// shared is what HTTP does with a shared cmaf/ request: one pairOf,
	// and the bytes to the session seen last.
	shared := func(n int) (Output, bool, bool, bool) {
		h, d := s.pairOf(v)
		x := lastSeen(h, d)
		if x == nil {
			return "", false, h != nil, d != nil
		}
		x.Add(n)
		return x.g.Output, true, h != nil, d != nil
	}
	out, ok, h, d := shared(10)
	assert.Equal(t, [4]any{Output(""), false, false, false}, [4]any{out, ok, h, d})

	hls := s.openInferred(httpKey{v: v, out: HLS}, g)
	out, ok, h, d = shared(10)
	assert.Equal(t, [4]any{HLS, true, true, false}, [4]any{out, ok, h, d})
	s.Sweep(t0.Add(time.Second))
	dash := s.openInferred(httpKey{v: v, out: DASH}, g)
	out, ok, h, d = shared(5)
	assert.Equal(t, [4]any{DASH, true, true, true}, [4]any{out, ok, h, d})
	s.Sweep(t0.Add(2 * time.Second))
	hls.Add(0)
	out, _, _, _ = shared(1)
	assert.Equal(t, HLS, out)
	hr, _ := s.Get(hls.ID())
	dr, _ := s.Get(dash.ID())
	assert.Equal(t, uint64(11), hr.Bytes)
	assert.Equal(t, uint64(5), dr.Bytes)
	assert.Equal(t, DASH, dr.Output)
	assert.True(t, dr.Inferred)
	assert.Equal(t, "192.0.2.1", dr.Remote)

	// One viewer's two sessions share one shard, which the ID names.
	sh, _ := s.shardOf(v)
	sh1, _ := s.shardOfID(hls.ID())
	sh2, _ := s.shardOfID(dash.ID())
	assert.Same(t, sh, sh1)
	assert.Same(t, sh, sh2)
}

func TestKeys(t *testing.T) {
	s, _, _ := newTest(t, nil)
	ip := netip.MustParseAddr("192.0.2.1")
	exp := t0.Add(time.Hour)
	tg := s.tagOf(exp, "id")
	assert.Equal(t, tg, s.tagOf(exp, "id"))
	assert.NotEqual(t, tg, s.tagOf(exp, "id2"))
	assert.NotEqual(t, tg, s.tagOf(exp.Add(time.Second), "id"))
	assert.NotEqual(t, tag{}, tg)

	v := s.viewerOf("cam", false, ip, "ua", tg)
	assert.Equal(t, v, s.viewerOf("cam", false, netip.MustParseAddr("::ffff:192.0.2.1"), "ua", tg), "unmapped")
	for _, other := range []viewer{
		s.viewerOf("cam_720p", false, ip, "ua", tg),
		s.viewerOf("cam", true, ip, "ua", tg),
		s.viewerOf("cam", false, netip.MustParseAddr("192.0.2.2"), "ua", tg),
		s.viewerOf("cam", false, ip, "ua2", tg),
		s.viewerOf("cam", false, ip, "ua", tag{}),
		s.viewerOf("ca", false, ip, "mua", tg), // the lengths keep the fields apart
	} {
		assert.NotEqual(t, v, other)
	}
	h := s.holdOf("cam", HLS, ip, tg)
	assert.NotEqual(t, h, s.holdOf("cam", DASH, ip, tg))
	assert.NotEqual(t, h, s.holdOf("cam", HLS, ip, tag{}))
	assert.NotEqual(t, [2]uint64(h), [2]uint64(v))

	// Another service has other seeds.
	s2, _, _ := newTest(t, nil)
	assert.NotEqual(t, v, s2.viewerOf("cam", false, ip, "ua", tg))
}

func TestHoldIPv6(t *testing.T) {
	s, _, _ := newTest(t, nil)
	open := func(addr string) *Session {
		g := grant(RTMP)
		g.Remote = netip.AddrPortFrom(netip.MustParseAddr(addr), 1)
		return s.Open(g, Detail{}, nil)
	}
	held := func(addr string) bool { return s.held(s.holdOf("cam", RTMP, netip.MustParseAddr(addr), tag{})) }
	require.True(t, s.Kick(open("2001:db8::1").ID()))
	assert.True(t, held("2001:db8::1"))
	assert.True(t, held("2001:db8::2"))
	assert.True(t, held("2001:db8::ffff:1"))
	assert.False(t, held("2001:db8:0:1::1"))
	require.True(t, s.Kick(open("192.0.2.1").ID()))
	assert.True(t, held("192.0.2.1"))
	assert.True(t, held("::ffff:192.0.2.1"))
	assert.False(t, held("192.0.2.2"))
	require.True(t, s.Kick(open("::ffff:198.51.100.7").ID()))
	assert.True(t, held("198.51.100.7"))
}

func TestCollect(t *testing.T) {
	s, _, l := newTest(t, nil)
	s.refused(RTSP, refuseHeld)
	s.refused(RTSP, refuseHeld)
	s.refused(HLS, refuseMissing)
	s.refused(HLS, "nope")
	s.refused("nope", refuseMissing)
	s.unattributedRequest()
	x := s.Open(grant(SRT), Detail{}, nil)
	s.Kick(x.ID())
	l.setPlayAuth("cam", true)
	s.Open(grant(RTMP), Detail{}, nil)
	s.Sweep(t0.Add(time.Second))
	s.events.mu.Lock()
	s.events.tokens = 0
	s.events.mu.Unlock()
	l.setPlayAuth("cam", false)
	inferred(t, s, grant(HLS), "ff")
	s.untracked.Add(3)

	var reg metrics.Registry
	reg.Register(s.Collect)
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err, rec.Body.String())
	for _, x := range samples {
		if x.Name == "openstreamer_publish_sessions" {
			assert.Equal(t, "gauge", x.Type, x.Name)
		} else {
			assert.Equal(t, "counter", x.Type, x.Name)
		}
		assert.NotContains(t, x.Labels, "id")
		assert.NotContains(t, x.Labels, "remote")
	}
	assert.Len(t, samples, numOutputs*len(refuseReasons)+numOutputs*len(revokeReasons)+4+
		numPublish*len(publishRefuseReasons)+2*numPublish)
	find := func(name string, labels ...string) float64 {
		v, ok := metricstest.Find(samples, name, labels...)
		require.True(t, ok, "%s %v", name, labels)
		return v
	}
	assert.InDelta(t, 2.0, find("openstreamer_play_refused_total", "output", "rtsp", "reason", "held"), 0)
	assert.InDelta(t, 1.0, find("openstreamer_play_refused_total", "output", "hls", "reason", "missing"), 0)
	assert.InDelta(t, 0.0, find("openstreamer_play_refused_total", "output", "srt", "reason", "expired"), 0)
	assert.InDelta(t, 1.0, find("openstreamer_sessions_revoked_total", "output", "srt", "reason", "kicked"), 0)
	assert.InDelta(t, 1.0, find("openstreamer_sessions_revoked_total", "output", "rtmp", "reason", "auth"), 0)
	assert.InDelta(t, 0.0, find("openstreamer_sessions_revoked_total", "output", "rtmp", "reason", "token_expired"), 0)
	assert.InDelta(t, 1.0, find("openstreamer_sessions_unattributed_requests_total"), 0)
	assert.InDelta(t, 3.0, find("openstreamer_sessions_untracked_total"), 0)
	assert.InDelta(t, 1.0, find("openstreamer_sessions_events_suppressed_total"), 0)
}

func TestRecordHoldsNoSecret(t *testing.T) {
	forbidden := []string{"Token", "Query", "URL", "UserAgent", "SDP", "Key", "Header", "Referer", "Passphrase", "Secret"}
	for _, typ := range []reflect.Type{reflect.TypeFor[Record](), reflect.TypeFor[Grant](), reflect.TypeFor[Detail]()} {
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			for _, bad := range forbidden {
				assert.NotEqual(t, bad, f.Name, typ)
			}
		}
	}
	g := Grant{Stream: "cam", Served: "cam", Output: HLS, TokenID: "LEAKID", tag: tag{1, 2}}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		assert.Equal(t, "sessions.Grant(cam, hls)", fmt.Sprintf(verb, g), verb)
	}
	assert.Equal(t, "sessions.Grant(cam, hls)", g.LogValue().String())

	s, _, _ := newTest(t, nil)
	x := s.Open(tokenGrant(s, grant(RTSP), "tid", t0.Add(time.Hour)), Detail{Transport: "tcp"}, nil)
	r, _ := s.Get(x.ID())
	b, err := json.Marshal(r)
	require.NoError(t, err)
	var keys map[string]any
	require.NoError(t, json.Unmarshal(b, &keys))
	want := []string{
		"id", "direction", "stream", "served", "output", "remote", "secure", "transport", "authorized", "token_kind",
		"token_id", "token_expires_at", "started_at", "last_seen_at", "bytes",
	}
	got := make([]string, 0, len(keys))
	for k := range keys {
		got = append(got, k)
	}
	assert.ElementsMatch(t, want, got)
}

func TestAddAllocs(t *testing.T) {
	s, _, _ := newTest(t, nil)
	x := s.Open(grant(RTMP), Detail{}, nil)
	assert.Zero(t, testing.AllocsPerRun(1000, func() { x.Add(188) }))
	y := inferred(t, s, grant(HLS), "ff")
	assert.Zero(t, testing.AllocsPerRun(1000, func() { s.inferredOf(y.key).Add(188) }))
	g := grant(HLS)
	assert.Zero(t, testing.AllocsPerRun(1000, func() {
		s.viewerOf(g.Served, false, g.Remote.Addr(), "ff", tag{})
		s.held(holdKey{1, 2})
	}))
}

func TestConfigure(t *testing.T) {
	s, _, _ := newTest(t, nil)
	set, gen := s.settings()
	assert.Zero(t, gen)
	assert.Nil(t, set.Secret)
	secret := []byte("0123456789abcdef0123456789abcdef")
	prox := []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}
	s.Configure(Settings{Secret: secret, IdleTimeout: time.Minute, TrustedProxies: prox, MaxTokenTTL: time.Hour})
	secret[0] = 'X'
	prox[0] = netip.MustParsePrefix("::1/128")
	set, gen = s.settings()
	assert.Equal(t, uint64(1), gen)
	assert.Equal(t, "0123456789abcdef0123456789abcdef", string(set.Secret))
	assert.Equal(t, "10.0.0.0/8", set.TrustedProxies[0].String())
	assert.Equal(t, time.Minute, set.IdleTimeout)
	assert.Equal(t, time.Hour, set.MaxTokenTTL)
	s.Configure(Settings{Secret: []byte("0123456789abcdef0123456789abcdef")})
	_, gen = s.settings()
	assert.Equal(t, uint64(1), gen)
	s.Configure(Settings{})
	_, gen = s.settings()
	assert.Equal(t, uint64(2), gen)
}
