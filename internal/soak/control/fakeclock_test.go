package control

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// fakeClock is a Clock that moves only when a test moves it. A timer sends
// its own time, but Now is only ever where Advance ends: a goroutine that a
// timer woke on the way reads the end. So a test steps a whole schedule by
// asking BlockUntil that everybody waits, and Next where to go. It is in
// this package, so that tests of both packages reach it: a test in
// control_test takes it by the names below.
type fakeClock struct {
	mu      sync.Mutex
	now     time.Time
	waiting []*fakeTimer
	changed chan struct{} // closed and replaced whenever a timer is added
}

// The same, for the package control_test.
type ForTestFakeClock = fakeClock

var ForTestNewFakeClock = newFakeClock

var _ Clock = (*fakeClock)(nil)

// newFakeClock returns a clock that stands at now.
func newFakeClock(now time.Time) *fakeClock {
	return &fakeClock{now: now, changed: make(chan struct{})}
}

type fakeTimer struct {
	clock *fakeClock
	at    time.Time
	c     chan time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

// NewTimer returns a timer that fires d from now, and at once when d is not
// positive.
func (c *fakeClock) NewTimer(d time.Duration) Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	t := &fakeTimer{clock: c, at: c.now.Add(d), c: make(chan time.Time, 1)}
	if d <= 0 {
		t.c <- c.now
		return t
	}
	c.waiting = append(c.waiting, t)
	close(c.changed)
	c.changed = make(chan struct{})
	return t
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	return sleepOn(ctx, c.NewTimer(d))
}

func (t *fakeTimer) C() <-chan time.Time { return t.c }

func (t *fakeTimer) Stop() bool {
	t.clock.mu.Lock()
	defer t.clock.mu.Unlock()
	i := slices.Index(t.clock.waiting, t)
	if i < 0 {
		return false
	}
	t.clock.waiting = slices.Delete(t.clock.waiting, i, i+1)
	return true
}

// Advance moves the clock by d, and fires on the way the timers that come
// due, in the order of their times. A timer that a woken goroutine makes
// counts from the end of the step, so a test whose goroutines read Now or
// make new timers goes to Next, not past it.
func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	end := c.now.Add(d)
	for {
		i := c.nextLocked()
		if i < 0 || c.waiting[i].at.After(end) {
			break
		}
		t := c.waiting[i]
		c.waiting = slices.Delete(c.waiting, i, i+1)
		t.c <- t.at
	}
	c.now = end
}

// Next is the time of the first timer that waits; false when none does.
func (c *fakeClock) Next() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := c.nextLocked()
	if i < 0 {
		return time.Time{}, false
	}
	return c.waiting[i].at, true
}

// nextLocked is the index of the timer that is due first, of two at one time
// the one made first, and -1 when none waits.
func (c *fakeClock) nextLocked() int {
	first := -1
	for i, t := range c.waiting {
		if first < 0 || t.at.Before(c.waiting[first].at) {
			first = i
		}
	}
	return first
}

// Waiting is how many timers wait, those of Sleep included.
func (c *fakeClock) Waiting() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.waiting)
}

// BlockUntil waits, for 10 s of real time at most, until at least n timers
// wait.
func (c *fakeClock) BlockUntil(t testing.TB, n int) {
	t.Helper()
	late := time.After(10 * time.Second)
	for {
		c.mu.Lock()
		waiting, changed := len(c.waiting), c.changed
		c.mu.Unlock()
		if waiting >= n {
			return
		}
		select {
		case <-changed:
		case <-late:
			t.Fatalf("%d timers wait on the fake clock after 10 s, want %d", waiting, n)
		}
	}
}

func TestFakeClock(t *testing.T) {
	t0 := time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)
	c := newFakeClock(t0)
	require.Equal(t, t0, c.Now())
	_, ok := c.Next()
	require.False(t, ok)

	// Timers fire in the order of their times, each at its own.
	late, early, never := c.NewTimer(3*time.Second), c.NewTimer(time.Second), c.NewTimer(time.Second)
	require.Equal(t, 3, c.Waiting())
	require.True(t, never.Stop())
	require.False(t, never.Stop())
	next, ok := c.Next()
	require.True(t, ok)
	require.Equal(t, t0.Add(time.Second), next)
	c.Advance(2 * time.Second)
	require.Equal(t, t0.Add(2*time.Second), c.Now())
	require.Equal(t, t0.Add(time.Second), <-early.C())
	require.False(t, early.Stop(), "it has fired")
	require.Empty(t, late.C())
	require.Empty(t, never.C())
	c.Advance(time.Second)
	require.Equal(t, t0.Add(3*time.Second), <-late.C())
	now := c.NewTimer(0)
	require.Equal(t, c.Now(), <-now.C())

	// Sleep: a loop of another goroutine, stepped.
	woke := make(chan time.Time)
	go func() {
		for range 3 {
			_ = c.Sleep(context.Background(), time.Minute)
			woke <- c.Now()
		}
	}()
	for i := range 3 {
		c.BlockUntil(t, 1)
		next, ok := c.Next()
		require.True(t, ok)
		c.Advance(next.Sub(c.Now()))
		require.Equal(t, t0.Add(3*time.Second+time.Duration(i+1)*time.Minute), <-woke)
	}

	// A step past a timer: the timer has its own time, and the goroutine that
	// it woke reads the end of the step.
	from := c.Now()
	go func() {
		_ = c.Sleep(context.Background(), 30*time.Second)
		woke <- c.Now()
	}()
	c.BlockUntil(t, 1)
	c.Advance(10 * time.Minute)
	require.Equal(t, from.Add(10*time.Minute), <-woke)

	// A context that ends wakes a sleeper, and leaves no timer.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- c.Sleep(ctx, time.Hour) }()
	c.BlockUntil(t, 1)
	cancel()
	require.ErrorIs(t, <-done, context.Canceled)
	require.Zero(t, c.Waiting())
	require.ErrorIs(t, c.Sleep(ctx, 0), context.Canceled)
}

func TestForTestNames(t *testing.T) {
	c := (*ForTestFakeClock)(ForTestNewFakeClock(time.Unix(0, 0)))
	require.Equal(t, time.Unix(0, 0), c.Now())
}
