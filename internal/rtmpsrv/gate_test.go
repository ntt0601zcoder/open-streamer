package rtmpsrv

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

// admitCall is one call of gatePlayer.Admit.
type admitCall struct {
	name, query, ua string
	remote          net.Addr
	secure          bool
}

// gatePlayer is a fakePlayer that is also a PlayGate. Admit admits when
// refuse is false, with the grant "grant:<name>:<n>" for its n-th call;
// ServeGranted serves as fakePlayer.Serve does, and also returns when kick
// is closed, as an output whose session was kicked would.
type gatePlayer struct {
	*fakePlayer
	refuse bool
	kick   chan struct{}

	gmu    sync.Mutex
	admits []admitCall
	grants []any // the grants ServeGranted was given
	gnames []string
}

func newGatePlayer(live ...string) *gatePlayer {
	return &gatePlayer{fakePlayer: newFakePlayer(live...), kick: make(chan struct{})}
}

func (g *gatePlayer) Admit(name, query, ua string, remote net.Addr, secure bool) (any, bool) {
	g.gmu.Lock()
	defer g.gmu.Unlock()
	g.admits = append(g.admits, admitCall{name: name, query: query, ua: ua, remote: remote, secure: secure})
	if g.refuse {
		return nil, false
	}
	return "grant:" + name + ":" + strconv.Itoa(len(g.admits)), true
}

func (g *gatePlayer) ServeGranted(ctx context.Context, conn *rtmp.ServerConn, name string, grant any) {
	g.gmu.Lock()
	g.grants = append(g.grants, grant)
	g.gnames = append(g.gnames, name)
	g.gmu.Unlock()
	g.serving.Add(1)
	defer g.serving.Add(-1)
	defer g.ended.Add(1)
	g.served <- conn
	_ = conn.WriteMedia(rtmp.Media{Type: rtmp.MsgAudio, Payload: []byte{0xAF, 0x00, 0x12, 0x10}})
	select {
	case <-ctx.Done():
	case <-conn.Done():
	case <-g.kick:
	}
}

func (g *gatePlayer) admitted() []admitCall {
	g.gmu.Lock()
	defer g.gmu.Unlock()
	return append([]admitCall(nil), g.admits...)
}

func (g *gatePlayer) granted() []any {
	g.gmu.Lock()
	defer g.gmu.Unlock()
	return append([]any(nil), g.grants...)
}

// recordDial is a rtmp.Config whose dialer records the local address of
// each connection it opens, which is the remote address the server sees.
func recordDial(locals chan<- net.Addr) rtmp.Config {
	return rtmp.Config{Dial: func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := new(net.Dialer).DialContext(ctx, network, addr)
		if err == nil {
			locals <- c.LocalAddr()
		}
		return c, err
	}}
}

// mustUnregister calls unregister and fails when it does not return within
// 2 s.
func mustUnregister(t *testing.T, unregister func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		unregister()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("unregister did not return")
	}
}

// A gate that admits: ServeGranted is called with the grant Admit returned
// and Serve is not; Admit sees the client's address, and secure tells an
// RTMPS listener from a plain one. A kick (ServeGranted returning on the
// output's own signal) ends the player: the registry closes its conn and
// frees its slot.
func TestPlayGateAdmit(t *testing.T) {
	t.Run("plain", func(t *testing.T) {
		r := &Registry{}
		addr := heldAddr(t, r)
		g := newGatePlayer()
		mustRegisterPlay(t, r, addr, "live", g, Policy{})
		locals := make(chan net.Addr, 1)
		p := mustPlay(t, "rtmp://"+addr+"/live/s?token=abc", recordDial(locals))
		g.next(t)

		local := <-locals
		admits := g.admitted()
		require.Len(t, admits, 1)
		assert.Equal(t, "s", admits[0].name)
		assert.Equal(t, "token=abc", admits[0].query)
		assert.Equal(t, "LNX 9,0,124,2", admits[0].ua, "the connect's flashVer")
		assert.False(t, admits[0].secure)
		require.NotNil(t, admits[0].remote)
		assert.Equal(t, local.String(), admits[0].remote.String(), "the remote is the client's")
		assert.Equal(t, []any{"grant:s:1"}, g.granted())
		assert.Equal(t, []string{"s"}, g.gnames)
		assert.Empty(t, g.servedNames(), "Serve is not called")
		assert.Equal(t, 1, r.Stats(addr).Players)

		close(g.kick)
		assert.True(t, ended(p, 2*time.Second), "the player was not ended")
		require.Eventually(t, func() bool { return r.Stats(addr).Players == 0 }, 5*time.Second, 5*time.Millisecond)
		assert.Empty(t, r.Stats(addr).StreamPlayers)
	})
	t.Run("tls", func(t *testing.T) {
		ca := tlstest.NewCA(t)
		r := &Registry{}
		addr := heldAddr(t, r)
		g := newGatePlayer()
		mustRegisterPlayTLS(t, r, addr, "live", g, rtmp.Config{}, Policy{}, TLSOptions{Config: ca.Server(t)})
		locals := make(chan net.Addr, 1)
		cfg := recordDial(locals)
		cfg.TLS = ca.Client()
		mustPlay(t, "rtmps://"+addr+"/live/s?token=abc", cfg)
		g.next(t)

		local := <-locals
		admits := g.admitted()
		require.Len(t, admits, 1)
		assert.True(t, admits[0].secure)
		assert.Equal(t, "token=abc", admits[0].query)
		assert.Equal(t, local.String(), admits[0].remote.String(), "the remote is the client's TCP address")
		assert.Equal(t, []any{"grant:s:1"}, g.granted())
		assert.Empty(t, g.servedNames())
	})
}

// A refused play reads exactly as an unknown stream; it moves no counter,
// holds no player slot, and leaves the route's wait group released, so the
// unregister returns.
func TestPlayGateRefuse(t *testing.T) {
	r := &Registry{}
	addr := heldAddr(t, r)
	g := newGatePlayer("s")
	g.refuse = true
	unplay := mustRegisterPlay(t, r, addr, "live", g, Policy{})

	refused := mustNotPlay(t, "rtmp://"+addr+"/live/s?token=bad")
	require.Len(t, g.admitted(), 1, "the gate was asked")
	st := r.Stats(addr)
	for k, v := range st.Counters() {
		assert.Zero(t, v, "%s moved on a refusal", k)
	}
	assert.Zero(t, st.Players)
	assert.Empty(t, st.StreamPlayers)
	waitPrePublish(t, r, addr, 0) // freed once the session ends, after the client has its answer
	assert.Empty(t, g.granted(), "ServeGranted was called")
	assert.Empty(t, g.servedNames(), "Serve was called")

	// The same answer as a stream that is not live (the gate is not asked)
	// and as an app nobody serves.
	unknown := mustNotPlay(t, "rtmp://"+addr+"/live/off")
	noApp := mustNotPlay(t, "rtmp://"+addr+"/other/s")
	var a, b, c *rtmp.StatusError
	require.ErrorAs(t, refused, &a)
	require.ErrorAs(t, unknown, &b)
	require.ErrorAs(t, noApp, &c)
	assert.Equal(t, *b, *a)
	assert.Equal(t, *c, *a)
	assert.Len(t, g.admitted(), 1, "the gate is not asked for a stream that is not live")
	assert.EqualValues(t, 2, r.Stats(addr).RejectedPlayUnknown)

	// Directly: no slot, the registry's usual error.
	l := r.lookup(addr)
	require.NotNil(t, l)
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })
	slot, err := l.admit(c1, rtmp.Request{Play: true, App: "live", Stream: "s", Query: "token=bad"}, "127.0.0.1")
	assert.Nil(t, slot)
	require.ErrorIs(t, err, rtmp.ErrStreamNotAvailable)
	assert.Equal(t, errStreamNotAvailable, err)

	mustUnregister(t, unplay)
	assert.Zero(t, r.Stats(addr).ID)
}

// The query reaches Admit from every place a client can put it: the play
// path, the app, or the app holding the whole path; both are joined with
// "&", app's first. Live and the name never see it.
func TestPlayGateQueryForms(t *testing.T) {
	r := &Registry{}
	addr := heldAddr(t, r)
	g := newGatePlayer()
	mustRegisterPlay(t, r, addr, "live", g, Policy{})
	l := r.lookup(addr)
	require.NotNil(t, l)
	c1, c2 := net.Pipe()
	t.Cleanup(func() { _ = c1.Close(); _ = c2.Close() })

	for _, tc := range []struct {
		req   rtmp.Request
		query string
	}{
		// As a decide that splits nothing would see them.
		{rtmp.Request{Play: true, App: "live", Stream: "s?token=abc"}, "token=abc"},
		{rtmp.Request{Play: true, App: "live?token=abc", Stream: "s"}, "token=abc"},
		{rtmp.Request{Play: true, App: "live/s?token=abc", Stream: ""}, "token=abc"},
		{rtmp.Request{Play: true, App: "live?a=1", Stream: "s?b=2"}, "a=1&b=2"},
		// As rtmp.Accept hands them over: the queries already in Query.
		{rtmp.Request{Play: true, App: "live", Stream: "s", Query: "token=abc"}, "token=abc"},
		{rtmp.Request{Play: true, App: "live/s", Stream: "", Query: "token=abc"}, "token=abc"},
		{rtmp.Request{Play: true, App: "live", Stream: "s", Query: "a=1&b=2"}, "a=1&b=2"},
		// No query at all.
		{rtmp.Request{Play: true, App: "live", Stream: "s"}, ""},
	} {
		before := len(g.admitted())
		slot, err := l.admit(c1, tc.req, "127.0.0.1")
		require.NoError(t, err, "%+v", tc.req)
		assert.Equal(t, "s", slot.name, "%+v", tc.req)
		assert.Equal(t, "live/s", slot.path, "%+v", tc.req)
		admits := g.admitted()
		require.Len(t, admits, before+1, "%+v", tc.req)
		assert.Equal(t, "s", admits[before].name, "%+v", tc.req)
		assert.Equal(t, tc.query, admits[before].query, "%+v", tc.req)
		assert.Equal(t, "grant:s:"+strconv.Itoa(before+1), slot.grant, "the slot carries Admit's grant: %+v", tc.req)
		l.endPlay(slot)
	}
	for _, name := range g.askedFor() {
		assert.Equal(t, "s", name, "Live saw a query")
	}

	// Over the wire, as ffmpeg and GStreamer send it: app "live", play name
	// "s?token=abc".
	before := len(g.admitted())
	mustPlay(t, "rtmp://"+addr+"/live/s?token=abc", rtmp.Config{})
	g.next(t)
	admits := g.admitted()
	require.Len(t, admits, before+1)
	assert.Equal(t, "s", admits[before].name)
	assert.Equal(t, "token=abc", admits[before].query)
	assert.Equal(t, []string{"s"}, g.gnames, "the name ServeGranted gets has no query")
}

// The gate is asked after Live and before the player caps: a stream that
// is not live, and a publish path, never reach Admit; a play the gate admits
// can still be rejected by a cap, as a cap, without ServeGranted.
func TestPlayGateOrder(t *testing.T) {
	r := &Registry{}
	addr := heldAddr(t, r)
	mustRegister(t, r, addr, "live/"+vKey, newFakeSink(), Policy{MaxPlayersPerStream: 1})
	g := newGatePlayer("on", vKey)
	mustRegisterPlay(t, r, addr, "live", g, Policy{})

	mustNotPlay(t, "rtmp://"+addr+"/live/off")
	mustNotPlay(t, "rtmp://"+addr+"/live/"+vKey)
	assert.Empty(t, g.admitted(), "Admit was asked before Live or for a publish path")
	st := r.Stats(addr)
	assert.EqualValues(t, 1, st.RejectedPlayUnknown)
	assert.EqualValues(t, 1, st.RejectedPlayPublishPath)

	mustPlay(t, "rtmp://"+addr+"/live/on", rtmp.Config{})
	g.next(t)
	mustNotPlay(t, "rtmp://"+addr+"/live/on")
	assert.Len(t, g.admitted(), 2, "the second player was asked")
	assert.Len(t, g.granted(), 1, "ServeGranted was called for a capped player")
	st = r.Stats(addr)
	assert.EqualValues(t, 1, st.RejectedPlayCaps)
	assert.Equal(t, 1, st.Players)
}

// A handler that is no PlayGate is served by Serve, as before the gate.
func TestPlayHandlerWithoutGate(t *testing.T) {
	r := &Registry{}
	addr := heldAddr(t, r)
	h := newFakePlayer()
	_, isGate := any(h).(PlayGate)
	require.False(t, isGate)
	mustRegisterPlay(t, r, addr, "live", h, Policy{})
	mustPlay(t, "rtmp://"+addr+"/live/s?token=abc", rtmp.Config{})
	h.next(t)
	assert.Equal(t, []string{"s"}, h.askedFor())
	assert.Equal(t, []string{"s"}, h.servedNames())
	assert.Equal(t, 1, r.Stats(addr).Players)
}

// seatPlayer is a gatePlayer that limits its players itself: it has seats
// seats, or, when it has none to give at all (off), leaves each player to
// the listener's caps.
type seatPlayer struct {
	*gatePlayer
	off   bool
	mu    sync.Mutex
	seats int
	taken []any
	freed int
}

func (p *seatPlayer) TakeSeat(grant any) (func(), bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.taken = append(p.taken, grant)
	if p.off {
		return nil, true
	}
	if p.seats == 0 {
		return nil, false
	}
	p.seats--
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.seats++
		p.freed++
	}, true
}

func (p *seatPlayer) state() (seats, freed int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seats, p.freed
}

// A PlayLimiter's seats hold in place of the listener's caps: a player
// without one is told NetStream.Play.Failed and counted as capped, and a
// seat is freed when its player has ended, before the unregister returns.
func TestPlayLimiter(t *testing.T) {
	r := &Registry{}
	addr := heldAddr(t, r)
	p := &seatPlayer{gatePlayer: newGatePlayer(), seats: 2}
	unplay := mustRegisterPlay(t, r, addr, "live", p, Policy{MaxPlayersPerStream: 1, MaxPlayers: 1, MaxPlayersPerIP: 1})
	c := mustPlay(t, "rtmp://"+addr+"/live/s", rtmp.Config{})
	p.next(t)
	mustPlay(t, "rtmp://"+addr+"/live/s", rtmp.Config{})
	p.next(t)
	assert.Equal(t, 2, r.Stats(addr).Players, "the caps of 1 do not hold")

	_, err := rtmp.Play(t.Context(), "rtmp://"+addr+"/live/s")
	var st *rtmp.StatusError
	require.ErrorAs(t, err, &st)
	assert.Equal(t, "NetStream.Play.Failed", st.Code)
	assert.Equal(t, "too many players", st.Description)
	assert.EqualValues(t, 1, r.Stats(addr).RejectedPlayCaps)
	assert.Equal(t, []any{"grant:s:1", "grant:s:2", "grant:s:3"}, p.taken, "asked with Admit's grant")
	assert.Len(t, p.granted(), 2, "ServeGranted was called for a refused player")

	_ = c.Close()
	require.Eventually(t, func() bool { s, _ := p.state(); return s == 1 }, 5*time.Second, 5*time.Millisecond)
	mustUnregister(t, unplay)
	seats, freed := p.state()
	assert.Equal(t, 2, seats)
	assert.Equal(t, 2, freed)
}

// A player admitted and seated whose exchange then fails frees its seat,
// and one the gate refuses is not asked for a seat.
func TestPlayLimiterNeverPlayed(t *testing.T) {
	r := &Registry{}
	r.accept = func(_ context.Context, c net.Conn, _ rtmp.Config, decide func(rtmp.Request) error) (*rtmp.ServerConn, error) {
		_ = decide(rtmp.Request{Play: true, App: "live", Stream: "s"})
		_ = c.Close()
		return nil, net.ErrClosed
	}
	addr := heldAddr(t, r)
	p := &seatPlayer{gatePlayer: newGatePlayer(), seats: 1}
	mustRegisterPlay(t, r, addr, "live", p, Policy{})
	c, err := new(net.Dialer).DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)
	defer func() { _ = c.Close() }()
	require.Eventually(t, func() bool { s, f := p.state(); return s == 1 && f == 1 }, 5*time.Second, 5*time.Millisecond)
	assert.Zero(t, r.Stats(addr).Players)

	p.gmu.Lock()
	p.refuse = true
	p.gmu.Unlock()
	c2, err := new(net.Dialer).DialContext(t.Context(), "tcp", addr)
	require.NoError(t, err)
	defer func() { _ = c2.Close() }()
	require.Eventually(t, func() bool { return len(p.admitted()) == 2 }, 5*time.Second, 5*time.Millisecond)
	waitPrePublish(t, r, addr, 0)
	_, freed := p.state()
	assert.Equal(t, 1, freed)
}

// A PlayLimiter that gives no seat leaves its players to the caps.
func TestPlayLimiterOff(t *testing.T) {
	r := &Registry{}
	addr := heldAddr(t, r)
	p := &seatPlayer{gatePlayer: newGatePlayer(), off: true}
	mustRegisterPlay(t, r, addr, "live", p, Policy{MaxPlayersPerStream: 1})
	mustPlay(t, "rtmp://"+addr+"/live/s", rtmp.Config{})
	p.next(t)
	mustNotPlay(t, "rtmp://"+addr+"/live/s")
	assert.EqualValues(t, 1, r.Stats(addr).RejectedPlayCaps)
}
