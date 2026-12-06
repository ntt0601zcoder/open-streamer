package publish

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeClock is the registry's clock.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeTimer is a park timer the test fires.
type fakeTimer struct {
	d       time.Duration
	f       func()
	mu      sync.Mutex
	stopped bool
	fired   bool
}

func (t *fakeTimer) Stop() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.stopped || t.fired {
		return false
	}
	t.stopped = true
	return true
}

func (t *fakeTimer) fire() {
	t.mu.Lock()
	if t.stopped || t.fired {
		t.mu.Unlock()
		return
	}
	t.fired = true
	t.mu.Unlock()
	t.f()
}

type fakeTimers struct {
	mu  sync.Mutex
	all []*fakeTimer
}

// live returns the timers neither stopped nor fired.
func (ft *fakeTimers) live() []*fakeTimer {
	ft.mu.Lock()
	defer ft.mu.Unlock()
	var out []*fakeTimer
	for _, t := range ft.all {
		t.mu.Lock()
		if !t.stopped && !t.fired {
			out = append(out, t)
		}
		t.mu.Unlock()
	}
	return out
}

// only returns the one live timer.
func (ft *fakeTimers) only(t *testing.T) *fakeTimer {
	t.Helper()
	l := ft.live()
	require.Len(t, l, 1)
	return l[0]
}

func testRegistry(t *testing.T) (*Registry, *fakeClock, *fakeTimers) {
	t.Helper()
	clk := &fakeClock{t: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)}
	ft := &fakeTimers{}
	r := NewRegistry(clk.Now)
	r.afterFunc = func(d time.Duration, f func()) stopper {
		ft.mu.Lock()
		defer ft.mu.Unlock()
		tm := &fakeTimer{d: d, f: f}
		ft.all = append(ft.all, tm)
		return tm
	}
	t.Cleanup(r.Close)
	return r, clk, ft
}

// fakePub is a publisher whose last unit the test sets.
type fakePub struct {
	last   atomic.Int64
	done   chan struct{}
	once   sync.Once
	closes atomic.Int32
}

func newFakePub(at time.Time) *fakePub {
	p := &fakePub{done: make(chan struct{})}
	p.last.Store(at.UnixNano())
	return p
}

func (p *fakePub) Protocol() string { return "rtmp" }
func (p *fakePub) Next(ctx context.Context) (Unit, error) {
	select {
	case <-ctx.Done():
		return Unit{}, ctx.Err()
	case <-p.done:
		return Unit{}, io.EOF
	}
}

func (p *fakePub) Close() error {
	p.closes.Add(1)
	p.once.Do(func() { close(p.done) })
	return nil
}
func (p *fakePub) Done() <-chan struct{}       { return p.done }
func (p *fakePub) LastUnit() time.Time         { return time.Unix(0, p.last.Load()) }
func (p *fakePub) Counters() map[string]uint64 { return nil }
func (p *fakePub) sent(at time.Time)           { p.last.Store(at.UnixNano()) }
func (p *fakePub) closed() bool                { return isClosed(p.done) }

func (r *Registry) slotCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.slots)
}

func (r *Registry) liveTimers() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.timers
}

func TestAttachOnce(t *testing.T) {
	r, _, _ := testRegistry(t)
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	_, err = r.Attach("cam", true)
	require.ErrorIs(t, err, ErrAttached)
	a.Close()
	a.Close() // idempotent
	b, err := r.Attach("cam", false)
	require.NoError(t, err)
	b.Close()
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	_, err = b.Next(ctx)
	require.ErrorIs(t, err, ErrClosed)
}

func TestOfferThenAttach(t *testing.T) {
	r, clk, ft := testRegistry(t)
	p := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", p, OfferInfo{Authorized: true}))
	require.Equal(t, ParkTimeout, ft.only(t).d)
	require.True(t, r.Busy("cam"), "parked")
	s, err := r.Attach("cam", true)
	require.NoError(t, err)
	require.Empty(t, ft.live(), "a reader stops the park timer")
	require.Same(t, p, takeNext(t, s))

	s.Close()
	require.False(t, p.closed(), "re-parked")
}

func TestSlotCloseReparks(t *testing.T) {
	r, _, ft := testRegistry(t)
	pc, sc, _ := rtmpPair(t, "app/stream")
	p := NewRTMP(sc)
	t.Cleanup(func() { _ = p.Close() })
	require.NoError(t, pc.WriteMedia(videoSeqMsg(1)))
	require.NoError(t, pc.WriteMedia(frameMsg(1)))
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ha := takeNext(t, a)
	require.NotNil(t, next(t, ha).RTMP)
	require.Equal(t, 1, frameNo(t, next(t, ha)))
	errc := make(chan error, 1)
	go func() {
		_, err := ha.Next(context.Background())
		errc <- err
	}()
	time.Sleep(10 * time.Millisecond) // let Next block; the result does not depend on it
	a.Close()
	select {
	case err := <-errc:
		require.ErrorIs(t, err, ErrClosed)
	case <-time.After(wait):
		t.Fatal("the reader's Next did not return at Close")
	}
	require.Equal(t, ReparkTimeout, ft.only(t).d)
	require.True(t, r.Busy("cam"))
	_, err = ha.Next(context.Background())
	require.ErrorIs(t, err, ErrClosed, "the closed reader takes nothing more")

	require.NoError(t, pc.WriteMedia(frameMsg(2)))
	require.NoError(t, pc.WriteMedia(frameMsg(3)))
	b, err := r.Attach("cam", false)
	require.NoError(t, err)
	hb := takeNext(t, b)
	require.Same(t, p, underlying(hb))
	require.Equal(t, videoSeqMsg(1).Payload, next(t, hb).RTMP.Payload, "the replayed configuration")
	require.Equal(t, 2, frameNo(t, next(t, hb)))
	require.Equal(t, 3, frameNo(t, next(t, hb)))
	select {
	case <-p.Done():
		t.Fatal("the publisher was closed")
	default:
	}
}

func TestSlotCloseNoReader(t *testing.T) {
	r, clk, ft := testRegistry(t)
	var mu sync.Mutex
	var expired []Publisher
	r.OnExpire(func(name string, p Publisher) {
		require.Equal(t, "cam", name)
		mu.Lock()
		expired = append(expired, p)
		mu.Unlock()
	})
	p := newFakePub(clk.Now())
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	require.Same(t, p, takeNext(t, a))
	a.Close()
	tm := ft.only(t)
	require.Equal(t, ReparkTimeout, tm.d)
	require.False(t, p.closed())
	tm.fire()
	require.True(t, p.closed())
	require.Equal(t, 0, r.slotCount())
	tm.fire() // a stale fire does nothing
	mu.Lock()
	require.Equal(t, []Publisher{p}, expired)
	mu.Unlock()

	q := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", q, OfferInfo{}))
	tm = ft.only(t)
	require.Equal(t, ParkTimeout, tm.d)
	tm.fire()
	require.True(t, q.closed())
	mu.Lock()
	require.Equal(t, []Publisher{p, q}, expired)
	mu.Unlock()
	require.Zero(t, r.liveTimers())
}

func TestExpireClosesWithNoReader(t *testing.T) {
	r, _, ft := testRegistry(t)
	f := newFakeRecord()
	p := NewRTP(f)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	ft.only(t).fire()
	<-p.Done()
	_, err := p.Next(context.Background())
	require.ErrorIs(t, err, ErrNoReader)
}

func TestAttachRequiresAuth(t *testing.T) {
	r, clk, _ := testRegistry(t)
	p1 := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", p1, OfferInfo{Authorized: false}))
	s, err := r.Attach("cam", true)
	require.NoError(t, err)
	type res struct {
		p   Publisher
		err error
	}
	ch := make(chan res, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), wait)
		defer cancel()
		p, err := s.Next(ctx)
		ch <- res{p, err}
	}()
	require.Eventually(t, p1.closed, wait, time.Millisecond, "closed instead of taken")
	require.False(t, r.Busy("cam"))
	p2 := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", p2, OfferInfo{Authorized: true, TokenID: "cam-1"}))
	got := <-ch
	require.NoError(t, got.err)
	require.Same(t, p2, got.p)

	// A reader that needs no token takes an unauthorized publisher.
	p3 := newFakePub(clk.Now())
	require.NoError(t, r.Offer("open", p3, OfferInfo{}))
	o, err := r.Attach("open", false)
	require.NoError(t, err)
	require.Same(t, p3, takeNext(t, o))
}

// TestReparkedTokenlessNotAdopted: a tokenless publisher re-parked when a
// runtime stream's reader closed is closed by the configured stream's
// reader, which needs a token.
func TestReparkedTokenlessNotAdopted(t *testing.T) {
	r, clk, _ := testRegistry(t)
	p := newFakePub(clk.Now())
	a, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	require.Same(t, p, takeNext(t, a))
	a.Close()
	b, err := r.Attach("cam", true)
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	_, err = b.Next(ctx)
	require.ErrorIs(t, err, context.DeadlineExceeded)
	require.True(t, p.closed())
}

func TestBusyTakeover(t *testing.T) {
	r, clk, ft := testRegistry(t)
	s, err := r.Attach("cam", false)
	require.NoError(t, err)
	cur := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", cur, OfferInfo{}))
	require.Same(t, cur, takeNext(t, s))

	// Current, sent 1 s ago: refused.
	clk.Add(10 * time.Second)
	cur.sent(clk.Now().Add(-time.Second))
	n1 := newFakePub(clk.Now())
	require.ErrorIs(t, r.Offer("cam", n1, OfferInfo{}), ErrBusy)
	require.True(t, r.Busy("cam"))
	require.False(t, n1.closed(), "the caller closes a refused publisher")

	// Sent 3 s ago: replaced, the old one closed.
	cur.sent(clk.Now().Add(-3 * time.Second))
	require.False(t, r.Busy("cam"))
	n2 := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", n2, OfferInfo{}))
	require.True(t, cur.closed())
	require.Same(t, n2, takeNext(t, s))

	// Re-parked 5 s ago, its pump idle: refused until the park ends.
	s.Close()
	park := ft.only(t)
	clk.Add(5 * time.Second)
	require.True(t, r.Busy("cam"))
	require.ErrorIs(t, r.Offer("cam", newFakePub(clk.Now()), OfferInfo{}), ErrBusy)
	park.fire()
	require.True(t, n2.closed())
	require.False(t, r.Busy("cam"))
	n3 := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", n3, OfferInfo{Authorized: true, TokenID: "cam-1"}))

	// Re-parked with token ID cam-1: an offer with cam-2 or no ID is
	// refused, one with cam-1 replaces it at once.
	s2, err := r.Attach("cam", true)
	require.NoError(t, err)
	require.Same(t, n3, takeNext(t, s2))
	s2.Close()
	require.Equal(t, ReparkTimeout, ft.only(t).d)
	require.ErrorIs(t, r.Offer("cam", newFakePub(clk.Now()), OfferInfo{Authorized: true, TokenID: "cam-2"}), ErrBusy)
	require.ErrorIs(t, r.Offer("cam", newFakePub(clk.Now()), OfferInfo{Authorized: true}), ErrBusy)
	require.ErrorIs(t, r.Offer("cam", newFakePub(clk.Now()), OfferInfo{TokenID: "cam-1"}), ErrBusy, "an unauthorized grant")
	n4 := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", n4, OfferInfo{Authorized: true, TokenID: "cam-1"}))
	require.True(t, n3.closed())
	require.Equal(t, ReparkTimeout, ft.only(t).d, "the rebuild's park goes on")

	// Current with ID cam-1, sent 1 s ago: no replacement by ID.
	s3, err := r.Attach("cam", true)
	require.NoError(t, err)
	require.Same(t, n4, takeNext(t, s3))
	n4.sent(clk.Now().Add(-time.Second))
	n5 := newFakePub(clk.Now())
	require.ErrorIs(t, r.Offer("cam", n5, OfferInfo{Authorized: true, TokenID: "cam-1"}), ErrBusy)
	require.False(t, n4.closed())

	// A current publisher whose pump ended stops being current.
	_ = n4.Close()
	n6 := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", n6, OfferInfo{Authorized: true}))
	require.Same(t, n6, takeNext(t, s3))
}

func TestRetire(t *testing.T) {
	r, clk, _ := testRegistry(t)
	_, ok := r.LastMedia("cam")
	require.False(t, ok)
	require.False(t, r.Retire("cam", 30*time.Second), "no slot")

	s, err := r.Attach("cam", false)
	require.NoError(t, err)
	p := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	require.Same(t, p, takeNext(t, s))
	clk.Add(time.Minute)
	p.sent(clk.Now().Add(-29 * time.Second))
	last, ok := r.LastMedia("cam")
	require.True(t, ok)
	require.WithinDuration(t, clk.Now().Add(-29*time.Second), last, 0)
	require.False(t, r.Retire("cam", 30*time.Second))
	p.sent(clk.Now().Add(-31 * time.Second))
	require.True(t, r.Retire("cam", 30*time.Second))
	require.True(t, r.Busy("cam"))
	q := newFakePub(clk.Now())
	require.ErrorIs(t, r.Offer("cam", q, OfferInfo{}), ErrBusy)
	require.False(t, q.closed())
	s.Close()
	require.True(t, p.closed(), "closed, not re-parked")
	require.Equal(t, 0, r.slotCount())

	// A parked publisher is never retired.
	old := newFakePub(clk.Now().Add(-time.Hour))
	require.NoError(t, r.Offer("cam2", old, OfferInfo{}))
	clk.Add(time.Minute)
	require.False(t, r.Retire("cam2", 30*time.Second))

	// A slot whose publisher left: its last activity counts.
	s4, err := r.Attach("cam4", false)
	require.NoError(t, err)
	p4 := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam4", p4, OfferInfo{}))
	require.Same(t, p4, takeNext(t, s4))
	_ = p4.Close()
	clk.Add(20 * time.Second)
	last, ok = r.LastMedia("cam4")
	require.True(t, ok)
	require.WithinDuration(t, clk.Now().Add(-20*time.Second), last, 0)
	require.False(t, r.Retire("cam4", 30*time.Second))
	clk.Add(11 * time.Second)
	require.True(t, r.Retire("cam4", 30*time.Second))
}

// Unretire clears Retire's mark: the slot takes offers again and its
// reader's close re-parks rather than closes (final wave M2).
func TestUnretire(t *testing.T) {
	r, clk, _ := testRegistry(t)
	r.Unretire("cam") // no slot: nothing
	s, err := r.Attach("cam", false)
	require.NoError(t, err)
	clk.Add(time.Minute)
	require.True(t, r.Retire("cam", 30*time.Second))
	require.True(t, r.Busy("cam"))
	r.Unretire("cam")
	require.False(t, r.Busy("cam"))
	p := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	require.Same(t, p, takeNext(t, s))
	s.Close()
	require.False(t, p.closed(), "re-parked for the next reader")
	require.Equal(t, 1, r.slotCount())
}

// RetireAbsent makes a retired slot for a name with none, kept until
// Unretire, refusing every offer meanwhile; with a slot it does nothing
// (final wave M3).
func TestRetireAbsent(t *testing.T) {
	r, clk, _ := testRegistry(t)
	require.True(t, r.RetireAbsent("cam"))
	require.Equal(t, 1, r.slotCount(), "kept without reader or publisher")
	require.True(t, r.Busy("cam"))
	q := newFakePub(clk.Now())
	require.ErrorIs(t, r.Offer("cam", q, OfferInfo{}), ErrBusy)
	require.False(t, q.closed(), "the caller closes a refused publisher")
	require.Equal(t, 1, r.slotCount(), "a refused offer does not prune it")
	require.False(t, r.RetireAbsent("cam"), "it has a slot now")
	r.Unretire("cam")
	require.Equal(t, 0, r.slotCount())
	require.False(t, r.Busy("cam"))
	require.NoError(t, r.Offer("cam", q, OfferInfo{}))

	// A name with a slot (an offer came first) is left to Retire.
	require.False(t, r.RetireAbsent("cam"))
	require.NoError(t, r.Offer("cam2", newFakePub(clk.Now()), OfferInfo{}))
	require.False(t, r.RetireAbsent("cam2"))

	// A reader that attaches meanwhile keeps the mark until Unretire; its
	// close then leaves nothing.
	require.True(t, r.RetireAbsent("cam3"))
	s, err := r.Attach("cam3", false)
	require.NoError(t, err)
	require.True(t, r.Busy("cam3"))
	s.Close()
	require.Equal(t, 3, r.slotCount())
	r.Unretire("cam3")
	require.Equal(t, 2, r.slotCount())

	// A closed registry refuses every offer already.
	r.Close()
	require.True(t, r.RetireAbsent("cam4"))
}

func TestSlotRemoved(t *testing.T) {
	r, clk, ft := testRegistry(t)
	s, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.Equal(t, 1, r.slotCount())
	s.Close()
	require.Equal(t, 0, r.slotCount())
	require.False(t, r.Busy("cam"))

	// A parked publisher whose pump ended is dropped and the slot removed.
	p := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", p, OfferInfo{}))
	_ = p.Close()
	require.False(t, r.Busy("cam"))
	require.Equal(t, 0, r.slotCount())
	require.Empty(t, ft.live())
}

func TestOfferAfterClose(t *testing.T) {
	r, clk, _ := testRegistry(t)
	s, err := r.Attach("held", false)
	require.NoError(t, err)
	held := newFakePub(clk.Now())
	require.NoError(t, r.Offer("held", held, OfferInfo{}))
	require.Same(t, held, takeNext(t, s))
	parked := newFakePub(clk.Now())
	require.NoError(t, r.Offer("parked", parked, OfferInfo{}))

	r.Close()
	r.Close()
	require.True(t, parked.closed())
	require.False(t, held.closed(), "the reader's publisher stays its own")
	p := newFakePub(clk.Now())
	require.ErrorIs(t, r.Offer("cam", p, OfferInfo{}), ErrClosed)
	require.False(t, p.closed())
	_, err = r.Attach("cam", false)
	require.ErrorIs(t, err, ErrClosed)
	s.Close()
	require.True(t, held.closed(), "closed, not re-parked")
}

func TestParkTimers(t *testing.T) {
	r := NewRegistry(nil)
	f := newFakeRecord()
	p := NewRTP(f)
	t.Cleanup(func() { _ = p.Close() })
	require.NoError(t, r.Offer("a", p, OfferInfo{}))
	require.NoError(t, r.Offer("b", newFakePub(time.Now()), OfferInfo{}))
	s, err := r.Attach("c", false)
	require.NoError(t, err)
	q := newFakePub(time.Now())
	require.NoError(t, r.Offer("c", q, OfferInfo{}))
	require.Same(t, q, takeNext(t, s))
	s.Close() // re-parked
	require.Equal(t, 3, r.liveTimers())
	r.Close()
	require.Zero(t, r.liveTimers())
	require.True(t, q.closed())
	<-p.Done()
}

// TestSlotNextClosed: a reader's Next waiting for a publisher returns at
// its slot's Close, and at its ctx's end.
func TestSlotNextClosed(t *testing.T) {
	r, _, _ := testRegistry(t)
	s, err := r.Attach("cam", false)
	require.NoError(t, err)
	errc := make(chan error, 1)
	go func() {
		_, err := s.Next(context.Background())
		errc <- err
	}()
	time.Sleep(10 * time.Millisecond)
	s.Close()
	require.ErrorIs(t, <-errc, ErrClosed)

	s, err = r.Attach("cam", false)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = s.Next(ctx)
	require.ErrorIs(t, err, context.Canceled)
}

// TestReparkWhileUntaken: a reader that closes before taking the publisher
// offered to it leaves it parked for ReparkTimeout, as a taken one (the
// rebuild goes on), and a same-ID replacement keeps that park's length.
func TestReparkWhileUntaken(t *testing.T) {
	r, clk, ft := testRegistry(t)
	s, err := r.Attach("cam", false)
	require.NoError(t, err)
	p := newFakePub(clk.Now())
	id := OfferInfo{Authorized: true, TokenID: "cam-1"}
	require.NoError(t, r.Offer("cam", p, id))
	require.Empty(t, ft.live())
	s.Close()
	require.Equal(t, ReparkTimeout, ft.only(t).d)
	q := newFakePub(clk.Now())
	require.NoError(t, r.Offer("cam", q, id))
	require.True(t, p.closed())
	require.Equal(t, ReparkTimeout, ft.only(t).d)
	s2, err := r.Attach("cam", false)
	require.NoError(t, err)
	require.Same(t, q, takeNext(t, s2))

	// A fresh offer's park, and a same-ID replacement of it, are ParkTimeout.
	f := newFakePub(clk.Now())
	require.NoError(t, r.Offer("other", f, id))
	require.Equal(t, ParkTimeout, ft.only(t).d)
	g := newFakePub(clk.Now())
	require.NoError(t, r.Offer("other", g, id))
	require.True(t, f.closed())
	require.Equal(t, ParkTimeout, ft.only(t).d)
}
