package sessions

import (
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// playerOf is a Grant of served on out from remote.
func playerOf(out Output, secure bool, served, remote string) Grant {
	return Grant{Stream: "cam", Served: served, Output: out, Secure: secure, Remote: netip.MustParseAddrPort(remote)}
}

// take takes n seats for g, which must all be given.
func take(t *testing.T, s *Service, g Grant, n int) []*Seat {
	t.Helper()
	out := make([]*Seat, 0, n)
	for i := range n {
		x, err := s.Take(g)
		require.NoError(t, err, "seat %d of %d on %s", i+1, n, g.Output)
		out = append(out, x)
	}
	return out
}

// takeEach takes n seats of served on out, each from an address of its own.
func takeEach(t *testing.T, s *Service, out Output, secure bool, served string, n int) {
	t.Helper()
	for i := range n {
		g := ipGrant(out, i)
		g.Served, g.Secure = served, secure
		take(t, s, g, 1)
	}
}

// full requires that g finds no seat.
func full(t *testing.T, s *Service, g Grant) {
	t.Helper()
	x, err := s.Take(g)
	require.ErrorIs(t, err, ErrLimit)
	require.NotErrorIs(t, err, ErrForbidden, "a limit is not the gate's refusal")
	assert.Nil(t, x)
}

// Without the keys RTMP, RTMPS, RTSP, RTSPS and SRT each admit what they
// admitted in v2.0.0 at least: 256 players of a served name and 64 of an
// address, each listener on its own, a rendition apart from its stream.
func TestLimitsDefaultsPerListener(t *testing.T) {
	type listener struct {
		out    Output
		secure bool
	}
	for _, l := range []listener{{RTMP, false}, {RTMP, true}, {RTSP, false}, {RTSP, true}, {SRT, false}} {
		s, _, _ := newTest(t, nil)
		// Every other listener is as full as it can be for the same name
		// and address: none of it counts here.
		for _, o := range []listener{{RTMP, false}, {RTMP, true}, {RTSP, false}, {RTSP, true}, {SRT, false}, {HTTPTS, false}} {
			if o != l {
				take(t, s, playerOf(o.out, o.secure, "cam", "192.0.2.1:5000"), 64)
			}
		}
		take(t, s, playerOf(l.out, l.secure, "cam", "192.0.2.1:5000"), 64)
		full(t, s, playerOf(l.out, l.secure, "other", "192.0.2.1:5001"))
		takeEach(t, s, l.out, l.secure, "cam", 256-64)
		full(t, s, playerOf(l.out, l.secure, "cam", "192.0.2.2:5000"))
		take(t, s, playerOf(l.out, l.secure, "cam_720", "192.0.2.2:5000"), 1)
	}
}

// Without the keys HTTP-TS has no limit, as in v2.0.0, however many viewers
// share a stream and an address, and its players leave the other outputs'
// whole-server limit alone.
func TestLimitsDefaultsLeaveHTTPTSFree(t *testing.T) {
	s, _, _ := newTest(t, nil)
	take(t, s, playerOf(HTTPTS, false, "cam", "192.0.2.1:0"), DefaultMaxPlayers+1)
	take(t, s, playerOf(RTMP, false, "cam", "192.0.2.1:5000"), 1)
}

// The whole-server default is what the five listeners' 1024 each summed to.
func TestLimitsDefaultWholeServer(t *testing.T) {
	assert.Equal(t, 5*1024, DefaultMaxPlayers)
	s, _, _ := newTest(t, nil)
	s.Configure(Settings{Limits: Limits{PerStream: NoLimit, PerAddress: NoLimit}})
	take(t, s, playerOf(RTMP, false, "cam", "192.0.2.1:5000"), DefaultMaxPlayers-1)
	take(t, s, playerOf(SRT, true, "cam", "192.0.2.1:5000"), 1)
	full(t, s, playerOf(RTSP, false, "cam", "192.0.2.1:5000"))
	take(t, s, playerOf(HTTPTS, false, "cam", "192.0.2.1:0"), 1)
}

// A key that is set holds every output, HTTP-TS included: per stream and
// per address on each listener, over the whole server together.
func TestLimitsSet(t *testing.T) {
	outs := []Output{HTTPTS, RTMP, RTSP, SRT}
	t.Run("per stream", func(t *testing.T) {
		s, _, _ := newTest(t, nil)
		s.Configure(Settings{Limits: Limits{PerStream: 2}})
		for _, out := range outs {
			takeEach(t, s, out, false, "cam", 2)
			full(t, s, playerOf(out, false, "cam", "192.0.2.9:1"))
			take(t, s, playerOf(out, false, "cam_720", "192.0.2.9:1"), 1)
		}
	})
	t.Run("per address", func(t *testing.T) {
		s, _, _ := newTest(t, nil)
		s.Configure(Settings{Limits: Limits{PerAddress: 1}})
		for _, out := range outs {
			take(t, s, playerOf(out, false, "a", "192.0.2.1:1"), 1)
			full(t, s, playerOf(out, false, "b", "192.0.2.1:2"))
			take(t, s, playerOf(out, false, "b", "192.0.2.2:1"), 1)
			// An IPv4-mapped address is its IPv4 one, an IPv6 one its /64.
			full(t, s, playerOf(out, false, "b", "[::ffff:192.0.2.1]:2"))
			take(t, s, playerOf(out, false, "a", "[2001:db8::1]:1"), 1)
			full(t, s, playerOf(out, false, "a", "[2001:db8::2]:1"))
			take(t, s, playerOf(out, false, "a", "[2001:db8:0:1::1]:1"), 1)
		}
	})
	t.Run("whole server", func(t *testing.T) {
		s, _, _ := newTest(t, nil)
		s.Configure(Settings{Limits: Limits{Players: len(outs)}})
		for _, out := range outs {
			takeEach(t, s, out, false, "cam", 1)
		}
		for _, out := range outs {
			full(t, s, playerOf(out, false, "other", "192.0.2.9:1"))
		}
	})
	t.Run("no limit", func(t *testing.T) {
		s, _, _ := newTest(t, nil)
		s.Configure(Settings{Limits: Limits{PerStream: NoLimit, PerAddress: NoLimit, Players: NoLimit}})
		take(t, s, playerOf(RTMP, false, "cam", "192.0.2.1:1"), DefaultMaxPlayers+1)
	})
}

// An SRT listener is one listener, whatever the passphrase.
func TestLimitsSRTIsOneListener(t *testing.T) {
	s, _, _ := newTest(t, nil)
	s.Configure(Settings{Limits: Limits{PerAddress: 1}})
	take(t, s, playerOf(SRT, false, "a", "192.0.2.1:1"), 1)
	full(t, s, playerOf(SRT, true, "b", "192.0.2.1:2"))
}

// Limits apply live: a lower one ends no player and refuses the next until
// enough have left; the players that came before a key was set count.
func TestLimitsLive(t *testing.T) {
	s, _, _ := newTest(t, nil)
	seats := take(t, s, playerOf(HTTPTS, false, "cam", "192.0.2.1:1"), 3)
	x := s.Open(playerOf(HTTPTS, false, "cam", "192.0.2.1:1"), Detail{}, func() { t.Error("a limit ended a player") })
	s.Configure(Settings{Limits: Limits{PerStream: 2}})
	s.Sweep(t0.Add(time.Second))
	assert.Empty(t, x.Revoked())
	full(t, s, playerOf(HTTPTS, false, "cam", "192.0.2.2:1"))
	seats[0].Free()
	seats[0].Free() // idempotent
	full(t, s, playerOf(HTTPTS, false, "cam", "192.0.2.2:1"))
	seats[1].Free()
	take(t, s, playerOf(HTTPTS, false, "cam", "192.0.2.2:1"), 1)
	s.Configure(Settings{})
	take(t, s, playerOf(HTTPTS, false, "cam", "192.0.2.2:1"), 5)
}

// A refused player holds nothing, a freed one leaves nothing behind.
func TestLimitsLeaveNothing(t *testing.T) {
	s, _, _ := newTest(t, nil)
	s.Configure(Settings{Limits: Limits{PerStream: 1}})
	x := take(t, s, playerOf(RTSP, false, "cam", "192.0.2.1:1"), 1)[0]
	for range 3 {
		full(t, s, playerOf(RTSP, false, "cam", "192.0.2.2:1"))
	}
	x.Free()
	assert.Empty(t, s.players.streams)
	assert.Empty(t, s.players.addrs)
	assert.Zero(t, s.players.httpts)
	assert.Zero(t, s.players.others)
}

// HLS, DASH and publishers hold no seat; a nil service gives none, and a
// nil seat frees nothing.
func TestLimitsNotCounted(t *testing.T) {
	s, _, _ := newTest(t, nil)
	s.Configure(Settings{Limits: Limits{PerStream: 1, PerAddress: 1, Players: 1}})
	pub := playerOf(RTMP, false, "cam", "192.0.2.1:1")
	pub.Publish = true
	for _, g := range []Grant{playerOf(HLS, false, "cam", "192.0.2.1:1"), playerOf(DASH, false, "cam", "192.0.2.1:1"), pub} {
		for range 3 {
			x, err := s.Take(g)
			require.NoError(t, err)
			assert.Nil(t, x)
			x.Free()
		}
	}
	var none *Service
	x, err := none.Take(playerOf(RTMP, false, "cam", "192.0.2.1:1"))
	require.NoError(t, err)
	assert.Nil(t, x)
}

// A refusal counts under the reason limit, and its session.refused names
// the limit.
func TestLimitsRefusal(t *testing.T) {
	for _, tc := range []struct {
		set    Limits
		reason string
	}{
		{Limits{PerStream: 1}, "stream_limit"},
		{Limits{PerAddress: 1}, "address_limit"},
		{Limits{Players: 1}, "server_limit"},
	} {
		rec := &recorder{}
		bus := runBus(t, rec)
		s, _, _ := newTest(t, bus)
		s.Configure(Settings{Limits: tc.set})
		g := playerOf(RTMP, false, "cam_720", "192.0.2.1:5000")
		take(t, s, g, 1)
		full(t, s, g)
		assert.Equal(t, uint64(1), refusedCount(s, RTMP, "limit"))
		assert.Equal(t, uint64(1), refusedTotal(s))
		rec.wait(t, 1)
		evs := rec.of(events.SessionRefused.Type())
		require.Len(t, evs, 1)
		assert.Equal(t, "cam", evs[0].Stream)
		assert.Equal(t, events.Refusal{Served: "cam_720", Output: "rtmp", Remote: "192.0.2.1", Reason: tc.reason}, evs[0].Data)
	}
}

// Concurrent players never pass a limit.
func TestLimitsConcurrent(t *testing.T) {
	s, _, _ := newTest(t, nil)
	s.Configure(Settings{Limits: Limits{Players: 10}})
	var (
		wg    sync.WaitGroup
		mu    sync.Mutex
		seats []*Seat
	)
	for i := range 100 {
		wg.Go(func() {
			if x, err := s.Take(ipGrant(RTMP, i)); err == nil {
				mu.Lock()
				seats = append(seats, x)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	assert.Len(t, seats, 10)
	for _, x := range seats {
		wg.Go(x.Free)
	}
	wg.Wait()
	assert.Zero(t, s.players.others)
}
