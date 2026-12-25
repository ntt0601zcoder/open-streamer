package sessions

import (
	"context"
	"net/netip"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// t0 is the fake clock's start.
var t0 = time.Date(2026, 11, 30, 10, 0, 0, 0, time.UTC)

const waitFor = 10 * time.Second

// fakeClock is Options.Now for tests.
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

// lookups is Options.Lookup for tests: every name is served unless it
// fails, with the play_auth set for it.
type lookups struct {
	mu       sync.Mutex
	playAuth map[string]bool
	fail     map[string]bool
	asked    map[string]int
}

func newLookups() *lookups {
	return &lookups{playAuth: map[string]bool{}, fail: map[string]bool{}, asked: map[string]int{}}
}

func (l *lookups) lookup(served string) (Info, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.asked[served]++
	if l.fail[served] {
		return Info{}, false
	}
	return Info{Stream: served, PlayAuth: l.playAuth[served]}, true
}

func (l *lookups) setPlayAuth(served string, on bool) {
	l.mu.Lock()
	l.playAuth[served] = on
	l.mu.Unlock()
}

func (l *lookups) setFail(served string, fail bool) {
	l.mu.Lock()
	l.fail[served] = fail
	l.mu.Unlock()
}

// newTest returns a service on a fake clock at t0 and a lookup table.
func newTest(t *testing.T, bus *events.Bus) (*Service, *fakeClock, *lookups) {
	t.Helper()
	clk := &fakeClock{t: t0}
	l := newLookups()
	return New(Options{Lookup: l.lookup, Now: clk.Now, Events: bus}), clk, l
}

// grant is a Grant of cam on out from 192.0.2.1:5000.
func grant(out Output) Grant {
	return Grant{Stream: "cam", Served: "cam", Output: out, Remote: netip.MustParseAddrPort("192.0.2.1:5000")}
}

// ipGrant is a Grant of cam on out from the i-th address of 10.0.0.0/8.
func ipGrant(out Output, i int) Grant {
	g := grant(out)
	g.Remote = netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 4000)
	return g
}

// tokenGrant is g holding a verified token of s's secret in force.
func tokenGrant(s *Service, g Grant, id string, exp time.Time) Grant {
	_, gen := s.settings()
	g.Authorized, g.TokenID, g.Expires, g.gen = true, id, exp, gen
	g.tag = s.tagOf(exp, id)
	return g
}

// keyOf returns the inferred session key of g for a User-Agent.
func keyOf(s *Service, g Grant, ua string) httpKey {
	return httpKey{v: s.viewerOf(g.Served, g.Timeshift, g.Remote.Addr(), ua, g.tag), out: g.Output}
}

// inferred opens the inferred session of g for ua.
func inferred(t *testing.T, s *Service, g Grant, ua string) *Session {
	t.Helper()
	g.Remote = netip.AddrPortFrom(g.Remote.Addr(), 0)
	x := s.openInferred(keyOf(s, g, ua), g)
	require.NotNil(t, x)
	return x
}

// recorder is a bus Handler that keeps every event; while gate is not
// nil it blocks the first session.started on it.
type recorder struct {
	mu      sync.Mutex
	evs     []events.Event
	gate    chan struct{}
	blocked bool
	onEvent func(events.Event)
}

func (r *recorder) handle(ev events.Event, _ []byte) {
	r.mu.Lock()
	gate := r.gate
	first := gate != nil && !r.blocked && ev.Type == events.SessionStarted.Type()
	if first {
		r.blocked = true
	}
	on := r.onEvent
	r.mu.Unlock()
	if first {
		<-gate
	}
	if on != nil {
		on(ev)
	}
	r.mu.Lock()
	r.evs = append(r.evs, ev)
	r.mu.Unlock()
}

func (r *recorder) all() []events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]events.Event(nil), r.evs...)
}

func (r *recorder) of(typ events.Type) []events.Event {
	var out []events.Event
	for _, ev := range r.all() {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// wait waits until the recorder holds n events.
func (r *recorder) wait(t *testing.T, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return len(r.all()) >= n }, waitFor, time.Millisecond, "want %d events", n)
}

// runBus returns a running bus whose handler is r; it stops at the end of
// the test.
func runBus(t *testing.T, r *recorder) *events.Bus {
	t.Helper()
	b := events.New(events.Options{Queue: 1 << 15, Handler: r.handle})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return b
}

// runService runs s.Run with the given tick channels and returns its
// cancel and a channel closed when Run returned.
func runService(t *testing.T, s *Service, clock, sweep chan time.Time) (context.CancelFunc, <-chan struct{}) {
	t.Helper()
	s.ticks = func() (<-chan time.Time, <-chan time.Time, func()) { return clock, sweep, func() {} }
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.Run(ctx)
	}()
	require.Eventually(t, func() bool {
		s.kmu.Lock()
		defer s.kmu.Unlock()
		return s.running
	}, waitFor, time.Millisecond)
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return cancel, done
}

// isRunning reports whether Run has set running.
func isRunning(s *Service) bool {
	s.kmu.Lock()
	defer s.kmu.Unlock()
	return s.running
}

// closedChan reports whether c is closed, without waiting.
func closedChan(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// returnsSoon runs f and fails the test when it does not return within
// waitFor.
func returnsSoon(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(waitFor):
		t.Fatalf("%s did not return", what)
	}
}

// inShard reports whether the session of id is in its shard's map,
// pending or not.
func inShard(s *Service, id string) bool {
	sh, ok := s.shardOfID(id)
	if !ok {
		return false
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	return sh.byID[id] != nil
}

func ua(i int) string { return "player/" + strconv.Itoa(i) }
