package control

import (
	"context"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

var caT0 = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

// caMatch is a matcher that runs on a fake clock.
type caMatch struct {
	*Matcher
	t     *testing.T
	clock *fakeClock
	recs  soaktest.Recorder[soak.Record]
}

func caNewMatch(t *testing.T) *caMatch {
	t.Helper()
	x := &caMatch{t: t, clock: newFakeClock(caT0)}
	x.Matcher = NewMatcher(x.clock, x.recs.Record)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- x.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		require.ErrorIs(t, <-done, context.Canceled)
	})
	x.clock.BlockUntil(t, 1)
	return x
}

// to steps the clock to t0+d, every wait of the matcher on the way.
func (x *caMatch) to(d time.Duration) {
	x.t.Helper()
	end := caT0.Add(d)
	for {
		x.clock.BlockUntil(x.t, 1)
		next, _ := x.clock.Next()
		if next.After(end) {
			x.clock.Advance(end.Sub(x.clock.Now()))
			return
		}
		x.clock.Advance(next.Sub(x.clock.Now()))
	}
}

// events are the records so far as events, by Got.
func (x *caMatch) events(got string) []soak.Event {
	x.t.Helper()
	x.clock.BlockUntil(x.t, 1)
	var out []soak.Event
	for _, r := range x.recs.All() {
		require.Equal(x.t, "event", r.Kind)
		require.EqualValues(x.t, "webhook", r.Event.Kind)
		require.Equal(x.t, "webhook-http", r.Event.Row)
		require.Equal(x.t, "delivered", r.Event.Expect)
		if r.Event.Got == got {
			out = append(out, *r.Event)
		}
	}
	return out
}

func (x *caMatch) matched() float64 {
	x.t.Helper()
	sum := 0.0
	for _, e := range x.events("delivered") {
		sum += e.Value
	}
	return sum
}

func TestMatcher(t *testing.T) {
	x := caNewMatch(t)
	x.Fed("boot-1", caT0)
	x.Delivered("boot-1")
	x.Delivered("boot-2")
	x.Fed("boot-2", caT0)
	x.Fed("boot-2", caT0) // a replay
	x.Fed("boot-1", caT0)
	x.Delivered("boot-1") // an answer that was lost
	x.Fed("", caT0)       // no event
	x.Delivered("")
	x.to(time.Minute)
	require.Equal(t, []soak.Event{{
		At: caT0.Add(time.Minute), Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "delivered", Value: 2,
	}}, x.events("delivered"))

	// Never delivered: one record, 120 s after it was fed, with its own time.
	x.to(70 * time.Second)
	own := caT0.Add(65*time.Second + 250*time.Millisecond)
	x.Fed("boot-3", own)
	x.Fed("boot-3", own)
	x.to(189 * time.Second)
	require.Empty(t, x.events("missing"))
	x.to(190 * time.Second)
	missing := x.events("missing")
	require.Len(t, missing, 1)
	require.Equal(t, caT0.Add(190*time.Second), missing[0].At)
	require.InDelta(t, float64(own.UnixMilli())/1000, missing[0].Value, 1e-6)
	require.Len(t, x.events("delivered"), 3, "each minute has its count, one of nothing included")

	// Delivered, and fed 300 s later with its own, old time: a replay after
	// the feed was cut.
	x.Delivered("boot-4")
	x.to(490 * time.Second)
	x.Fed("boot-4", caT0.Add(189*time.Second))
	x.to(15 * time.Minute)
	require.Len(t, x.events("missing"), 1)
	require.InDelta(t, 3, x.matched(), 0)
	require.Len(t, x.events("delivered"), 15)

	for _, r := range x.recs.All() {
		require.NotContains(t, r.Event.Target+r.Event.Got+r.Event.Row, "boot-")
	}
}

func TestMatcherBounded(t *testing.T) {
	x := caNewMatch(t)
	for i := range 10_000 {
		id := "boot-" + strconv.Itoa(i)
		if i%100 == 0 {
			x.Fed("lost-"+id, caT0)
		}
		x.Fed(id, caT0)
		x.Delivered(id)
	}
	require.Len(t, x.fed, 100)
	require.Len(t, x.got, 1024)
	x.to(119 * time.Second)
	x.Fed("late", caT0)
	x.to(120 * time.Second)
	require.Len(t, x.events("missing"), 100)
	x.mu.Lock()
	defer x.mu.Unlock()
	require.Len(t, x.fed, 1)
	require.Len(t, x.got, 1024)
}

// checks are the records so far of the filter of the HTTP target.
func (x *caMatch) checks() []soak.Event {
	x.t.Helper()
	x.clock.BlockUntil(x.t, 1)
	var out []soak.Event
	for _, r := range x.recs.All() {
		if r.Event.Kind == "check" {
			out = append(out, *r.Event)
		}
	}
	return out
}

func TestMatcherLeftOut(t *testing.T) {
	check := func(at time.Duration, got string, value float64) soak.Event {
		return soak.Event{At: caT0.Add(at), Row: "webhook-http", Kind: "check", Expect: "left-out", Got: got, Value: value}
	}
	own := caT0.Add(-1500 * time.Millisecond)
	ownValue := float64(own.UnixMilli()) / 1000

	x := caNewMatch(t)
	x.LeftOut("boot-1", own)
	x.LeftOut("boot-2", own)
	x.LeftOut("boot-1", own) // a replay
	x.LeftOut("", own)       // no event
	x.to(time.Hour - time.Second)
	require.Empty(t, x.checks())
	x.to(time.Hour)
	want := append(make([]soak.Event, 0, 6), check(time.Hour, "left-out", 2))
	require.Equal(t, want, x.checks())

	// An hour with none has no record, and a replay does not count again.
	x.LeftOut("boot-2", own)
	x.to(2*time.Hour + time.Minute)
	require.Equal(t, want, x.checks())

	// Delivered after it was left out, and before: one check each, at once.
	x.LeftOut("boot-3", own)
	x.Delivered("boot-3")
	want = append(want, check(2*time.Hour+time.Minute, "delivered", ownValue))
	require.Equal(t, want, x.checks())
	x.Delivered("boot-4")
	require.Equal(t, want, x.checks(), "no one knows its stream yet")
	x.LeftOut("boot-4", own)
	want = append(want, check(2*time.Hour+time.Minute, "delivered", ownValue))
	require.Equal(t, want, x.checks())
	for _, id := range []string{"boot-3", "boot-4"} {
		x.Delivered(id)
		x.LeftOut(id, own)
	}
	// One that an hour has counted is told of all the same.
	x.Delivered("boot-1")
	want = append(want, check(2*time.Hour+time.Minute, "delivered", ownValue))
	require.Equal(t, want, x.checks())

	// The hour counts only those that were not delivered.
	x.LeftOut("boot-5", own)
	x.to(3 * time.Hour)
	want = append(want, check(3*time.Hour, "left-out", 1))
	require.Equal(t, want, x.checks())

	// Each hour has its own, not one more hour after it.
	x.LeftOut("boot-6", own)
	x.to(4*time.Hour - time.Second)
	require.Equal(t, want, x.checks())
	x.to(4 * time.Hour)
	require.Equal(t, append(want, check(4*time.Hour, "left-out", 1)), x.checks())

	for _, r := range x.recs.All() {
		if r.Event.Kind == "webhook" {
			require.Equal(t, "delivered", r.Event.Got, "never missing")
			require.Zero(t, r.Event.Value, "nor matched")
		}
		require.NotContains(t, r.Event.Target+r.Event.Got+r.Event.Row, "boot-")
	}
}

func TestMatcherLeftOutBounded(t *testing.T) {
	x := caNewMatch(t)
	for i := range 10_000 {
		x.LeftOut("boot-"+strconv.Itoa(i), caT0)
	}
	require.Len(t, x.left, 1024)
	x.to(time.Hour)
	checks := x.checks()
	require.Len(t, checks, 1)
	require.InDelta(t, 10_000, checks[0].Value, 0)
}

func TestHeardWordsAreKnown(t *testing.T) {
	words := soak.Words()
	for _, w := range []string{"event", "webhook", "feed", "delivered", "missing", "bad-signature", feedReset, "scan", "webhooks", "events", "console", "check", "left-out"} {
		require.Contains(t, words, w)
	}
	for _, row := range []string{"webhook-http", "event-feed", "console-tab"} {
		require.True(t, slices.ContainsFunc(soak.Rows(), func(r soak.Row) bool { return r.ID == row }), row)
	}
}
