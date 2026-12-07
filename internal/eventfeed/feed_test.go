package eventfeed

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/events"
	"github.com/ntt0601zcoder/open-streamer/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/internal/metrics/metricstest"
)

const (
	typStarted events.Type = "stream.started"
	typStopped events.Type = "stream.stopped"
	typSession events.Type = "session.started"
)

// ev is the event <boot>-<seq> of type typ.
func ev(boot string, seq int, typ events.Type) events.Event {
	return events.Event{
		Version: events.Version,
		ID:      boot + "-" + strconv.Itoa(seq),
		Seq:     uint64(seq),
		Type:    typ,
	}
}

// body is a stand-in for the event's JSON.
func body(e events.Event) []byte {
	return []byte(`{"id":"` + e.ID + `","type":"` + string(e.Type) + `"}`)
}

// handle hands e and its body to f.
func handle(f *Feed, e events.Event) { f.Handle(e, body(e)) }

// handleRange hands f the events <boot>-1 … <boot>-to.
func handleRange(f *Feed, boot string, to int) {
	for i := 1; i <= to; i++ {
		handle(f, ev(boot, i, typStarted))
	}
}

// all matches every type.
func all(events.Type) bool { return true }

// next is Next under a context that ends after 5 s, so a test that would
// otherwise wait forever fails instead.
func next(t *testing.T, s *Sub) (Frame, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	return s.Next(ctx)
}

// mustNext is next that requires a frame.
func mustNext(t *testing.T, s *Sub) Frame {
	t.Helper()
	fr, ok := next(t, s)
	require.True(t, ok, "Next ended")
	return fr
}

// endsNow requires Next, under a context that never ends, to return false
// within 2 s: the subscription has ended.
func endsNow(t *testing.T, s *Sub) {
	t.Helper()
	done := make(chan bool, 1)
	go func() {
		_, ok := s.Next(context.Background())
		done <- ok
	}()
	select {
	case ok := <-done:
		require.False(t, ok, "Next delivered a frame on an ended subscription")
	case <-time.After(2 * time.Second):
		s.Close() // ends the goroutine above
		t.Fatal("Next waited on an ended subscription")
	}
}

// ids drains n frames and returns their IDs.
func ids(t *testing.T, s *Sub, n int) []string {
	t.Helper()
	out := make([]string, 0, n)
	for range n {
		out = append(out, mustNext(t, s).ID)
	}
	return out
}

// seqIDs is b-from … b-to.
func seqIDs(from, to int) []string {
	out := make([]string, 0, to-from+1)
	for i := from; i <= to; i++ {
		out = append(out, "b-"+strconv.Itoa(i))
	}
	return out
}

// requireReset requires fr to be the reset frame.
func requireReset(t *testing.T, fr Frame) {
	t.Helper()
	require.Equal(t, Frame{ID: "", Type: Reset, Data: []byte("{}")}, fr)
}

func TestFeedDelivers(t *testing.T) {
	f := New()
	defer f.Close()
	s, err := f.Subscribe("ann", all, "")
	require.NoError(t, err)
	defer s.Close()

	in := []events.Event{ev("b", 1, typStarted), ev("b", 2, typStopped), ev("b", 3, typStarted)}
	for _, e := range in {
		handle(f, e)
	}
	for _, e := range in {
		fr := mustNext(t, s)
		assert.Equal(t, Frame{ID: e.ID, Type: e.Type, Data: body(e)}, fr)
	}
}

func TestFeedOwnsData(t *testing.T) {
	f := New()
	defer f.Close()
	s, err := f.Subscribe("ann", all, "")
	require.NoError(t, err)
	defer s.Close()

	e := ev("b", 1, typStarted)
	b := body(e)
	f.Handle(e, b)
	for i := range b {
		b[i] = 'x'
	}
	assert.Equal(t, body(e), mustNext(t, s).Data)
}

func TestFeedMatch(t *testing.T) {
	f := New()
	defer f.Close()
	onlyStopped, err := f.Subscribe("ann", func(t events.Type) bool { return t == typStopped }, "")
	require.NoError(t, err)
	defer onlyStopped.Close()
	nilMatch, err := f.Subscribe("ann", nil, "")
	require.NoError(t, err)
	defer nilMatch.Close()

	handle(f, ev("b", 1, typStarted))
	handle(f, ev("b", 2, typStopped))
	handle(f, ev("b", 3, typSession))
	handle(f, ev("b", 4, typStopped))

	assert.Equal(t, []string{"b-2", "b-4"}, ids(t, onlyStopped, 2))
	assert.Equal(t, seqIDs(1, 4), ids(t, nilMatch, 4), "a nil match takes every event")

	// The replay is filtered by the same match; the reset is not.
	replay, err := f.Subscribe("ann", func(t events.Type) bool { return t == typStopped }, "b-1")
	require.NoError(t, err)
	defer replay.Close()
	handle(f, ev("b", 5, typStopped))
	assert.Equal(t, []string{"b-2", "b-4", "b-5"}, ids(t, replay, 3))

	reset, err := f.Subscribe("ann", func(events.Type) bool { return false }, "c-1")
	require.NoError(t, err)
	defer reset.Close()
	requireReset(t, mustNext(t, reset))
}

func TestFeedNeverBlocks(t *testing.T) {
	f := New()
	defer f.Close()
	s, err := f.Subscribe("ann", all, "")
	require.NoError(t, err)
	defer s.Close()

	start := time.Now()
	handleRange(f, "b", 10000)
	require.Less(t, time.Since(start), time.Second, "10 000 Handles with a sub never read")

	// Cut once its buffer was full: it has ended, and what the buffer held
	// is never delivered, now or after more events.
	endsNow(t, s)
	handleRange(f, "b", 3)
	endsNow(t, s)
	assert.Equal(t, uint64(1), f.overflowCount())
	assert.Equal(t, 0, f.subscriberCount(), "the cut sub is removed")

	// A cut sub's Close is harmless.
	s.Close()
	assert.Equal(t, uint64(1), f.overflowCount())
}

func TestFeedReplay(t *testing.T) {
	// held is a feed that handled b-1 … b-300: its ring holds b-45 … b-300.
	held := func(t *testing.T) *Feed {
		t.Helper()
		f := New()
		t.Cleanup(f.Close)
		handleRange(f, "b", 300)
		return f
	}

	t.Run("older than the ring resets", func(t *testing.T) {
		f := held(t)
		s, err := f.Subscribe("ann", all, "b-10")
		require.NoError(t, err)
		defer s.Close()
		handle(f, ev("b", 301, typStarted))
		requireReset(t, mustNext(t, s))
		assert.Equal(t, "b-301", mustNext(t, s).ID, "live only after the reset")
	})

	for _, tc := range []struct {
		name, lastID string
		want         []string
	}{
		{"the oldest held's predecessor: nothing missed", "b-44", seqIDs(45, 300)},
		{"inside the ring", "b-200", seqIDs(201, 300)},
		{"the newest held", "b-300", nil},
		{"none", "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := held(t)
			s, err := f.Subscribe("ann", all, tc.lastID)
			require.NoError(t, err)
			defer s.Close()
			// A live marker: whatever comes before it is the replay.
			marker := ev("b", 301, typStopped)
			handle(f, marker)
			var got []string
			for {
				fr := mustNext(t, s)
				require.NotEqual(t, Reset, fr.Type, "no reset")
				if fr.ID == marker.ID {
					break
				}
				got = append(got, fr.ID)
			}
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestFeedReplayNoOverflow(t *testing.T) {
	f := New()
	defer f.Close()
	handleRange(f, "b", 300)

	s, err := f.Subscribe("ann", all, "b-44") // a 256-event replay
	require.NoError(t, err)
	defer s.Close()
	handle(f, ev("b", 301, typStarted))

	assert.Equal(t, seqIDs(45, 301), ids(t, s, Ring+1))
	assert.Equal(t, uint64(0), f.overflowCount())
	handle(f, ev("b", 302, typStarted))
	assert.Equal(t, "b-302", mustNext(t, s).ID, "the sub is not ended")
}

func TestFeedOtherBoot(t *testing.T) {
	for _, lastID := range []string{
		// Another boot, no seq, a bad seq, and a seq newer than the newest held (b-10).
		"c-5", "garbage", "b-", "b-x", "-5", "b-+5", "b-11", "b-99999999999999999999", "b-1-2",
	} {
		t.Run(lastID, func(t *testing.T) {
			f := New()
			defer f.Close()
			handleRange(f, "b", 10)
			s, err := f.Subscribe("ann", all, lastID)
			require.NoError(t, err)
			defer s.Close()
			handle(f, ev("b", 100, typStarted))
			requireReset(t, mustNext(t, s))
			assert.Equal(t, "b-100", mustNext(t, s).ID)
		})
	}

	t.Run("nothing held yet", func(t *testing.T) {
		g := New()
		defer g.Close()
		s, err := g.Subscribe("ann", all, "b-5")
		require.NoError(t, err)
		defer s.Close()
		requireReset(t, mustNext(t, s))
	})
}

func TestFeedNewBootStartsTheRing(t *testing.T) {
	f := New()
	defer f.Close()
	handleRange(f, "b", 10)
	handleRange(f, "c", 3)

	s, err := f.Subscribe("ann", all, "b-9")
	require.NoError(t, err)
	defer s.Close()
	requireReset(t, mustNext(t, s))

	s2, err := f.Subscribe("ann", all, "c-1")
	require.NoError(t, err)
	defer s2.Close()
	assert.Equal(t, []string{"c-2", "c-3"}, ids(t, s2, 2))
}

func TestFeedUnstampedEventIsLiveOnly(t *testing.T) {
	f := New()
	defer f.Close()
	s, err := f.Subscribe("ann", all, "")
	require.NoError(t, err)
	defer s.Close()

	handle(f, ev("b", 1, typStarted))
	odd := events.Event{ID: "b-t1", Type: typStarted}
	handle(f, odd)
	handle(f, ev("b", 2, typStarted))
	assert.Equal(t, []string{"b-1", "b-t1", "b-2"}, ids(t, s, 3))

	// It is not held: a replay after b-1 has b-2 only, and its ID resets.
	r, err := f.Subscribe("ann", all, "b-1")
	require.NoError(t, err)
	defer r.Close()
	handle(f, ev("b", 3, typStarted))
	assert.Equal(t, []string{"b-2", "b-3"}, ids(t, r, 2))

	r2, err := f.Subscribe("ann", all, "b-t1")
	require.NoError(t, err)
	defer r2.Close()
	requireReset(t, mustNext(t, r2))
}

func TestFeedLimits(t *testing.T) {
	f := New()
	defer f.Close()

	var subs []*Sub
	for i := range MaxPerUser {
		s, err := f.Subscribe("ann", all, "")
		require.NoError(t, err, i)
		subs = append(subs, s)
	}
	_, err := f.Subscribe("ann", all, "")
	require.ErrorIs(t, err, ErrFull)

	for u := 1; len(subs) < MaxSubs; u++ {
		s, err := f.Subscribe("user"+strconv.Itoa(u), all, "")
		require.NoError(t, err)
		subs = append(subs, s)
	}
	_, err = f.Subscribe("bob", all, "")
	require.ErrorIs(t, err, ErrFull)
	assert.Equal(t, MaxSubs, f.subscriberCount())

	// Close frees a slot, once.
	subs[0].Close()
	subs[0].Close()
	s, err := f.Subscribe("bob", all, "")
	require.NoError(t, err)
	_, err = f.Subscribe("bob", all, "")
	require.ErrorIs(t, err, ErrFull)

	// Ann has a slot again: her count fell with the Close.
	s.Close()
	_, err = f.Subscribe("ann", all, "")
	require.NoError(t, err)
	_, err = f.Subscribe("ann", all, "")
	require.ErrorIs(t, err, ErrFull)
}

func TestFeedOverflowFreesASlot(t *testing.T) {
	f := New()
	defer f.Close()
	subs := make([]*Sub, 0, MaxPerUser)
	for range MaxPerUser {
		s, err := f.Subscribe("ann", all, "")
		require.NoError(t, err)
		subs = append(subs, s)
	}
	handleRange(f, "b", Buffer+1) // every sub overflows
	assert.Equal(t, uint64(MaxPerUser), f.overflowCount())
	s, err := f.Subscribe("ann", all, "")
	require.NoError(t, err)
	s.Close()
	for _, s := range subs {
		s.Close()
	}
}

func TestFeedNextCtx(t *testing.T) {
	t.Run("a cancelled ctx takes no frame", func(t *testing.T) {
		f := New()
		defer f.Close()
		s, err := f.Subscribe("ann", all, "")
		require.NoError(t, err)
		defer s.Close()
		handleRange(f, "b", 3) // three frames buffered

		cancelled, cancel := context.WithCancel(t.Context())
		cancel()
		_, ok := s.Next(cancelled)
		require.False(t, ok)
		assert.Equal(t, "b-1", mustNext(t, s).ID)
	})

	t.Run("after the feed's Close, false within 10 ms", func(t *testing.T) {
		f := New()
		s, err := f.Subscribe("ann", all, "")
		require.NoError(t, err)
		defer s.Close()
		handleRange(f, "b", 3)
		f.Close()
		start := time.Now()
		_, ok := s.Next(context.Background())
		require.False(t, ok)
		assert.Less(t, time.Since(start), 10*time.Millisecond)
	})

	t.Run("the snapshot and the buffer, one frame per live call", func(t *testing.T) {
		f := New()
		defer f.Close()
		handleRange(f, "b", 3)
		s, err := f.Subscribe("ann", all, "b-1") // replays b-2, b-3
		require.NoError(t, err)
		defer s.Close()
		handle(f, ev("b", 4, typStarted))

		ended, cancel := context.WithCancel(t.Context())
		cancel()
		for _, want := range []string{"b-2", "b-3", "b-4"} {
			for range 3 {
				_, ok := s.Next(ended)
				require.False(t, ok)
			}
			assert.Equal(t, want, mustNext(t, s).ID)
		}
	})

	t.Run("a waiting Next ends with its ctx and loses nothing", func(t *testing.T) {
		f := New()
		defer f.Close()
		s, err := f.Subscribe("ann", all, "")
		require.NoError(t, err)
		defer s.Close()
		waiting, stop := context.WithCancel(t.Context())
		got := make(chan bool, 1)
		go func() {
			_, ok := s.Next(waiting)
			got <- ok
		}()
		stop()
		require.False(t, <-got)
		handle(f, ev("b", 1, typStarted))
		assert.Equal(t, "b-1", mustNext(t, s).ID)
	})

	t.Run("a waiting Next wakes on a Handle", func(t *testing.T) {
		f := New()
		defer f.Close()
		s, err := f.Subscribe("ann", all, "")
		require.NoError(t, err)
		defer s.Close()
		woke := make(chan Frame, 1)
		go func() {
			fr, _ := s.Next(context.Background())
			woke <- fr
		}()
		handle(f, ev("b", 1, typStarted))
		select {
		case fr := <-woke:
			assert.Equal(t, "b-1", fr.ID)
		case <-time.After(5 * time.Second):
			t.Fatal("Next did not wake on a Handle")
		}
	})

	t.Run("concurrent Nexts share the frames", func(t *testing.T) {
		f := New()
		defer f.Close()
		handleRange(f, "b", 100)
		s, err := f.Subscribe("ann", all, "b-0") // replays b-1 … b-100
		require.NoError(t, err)
		defer s.Close()
		handle(f, ev("b", 101, typStarted))
		var mu sync.Mutex
		seen := map[string]int{}
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for {
					ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
					fr, ok := s.Next(ctx)
					cancel()
					if !ok {
						return
					}
					mu.Lock()
					seen[fr.ID]++
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		assert.Len(t, seen, 101)
		for id, n := range seen {
			assert.Equal(t, 1, n, id)
		}
	})
}

func TestFeedSubClose(t *testing.T) {
	f := New()
	defer f.Close()
	handleRange(f, "b", 3)
	s, err := f.Subscribe("ann", all, "b-1")
	require.NoError(t, err)
	handle(f, ev("b", 4, typStarted))

	// A Next that waits on a live context ends with Close.
	other, err := f.Subscribe("ann", all, "")
	require.NoError(t, err)
	got := make(chan bool, 1)
	go func() {
		_, ok := other.Next(context.Background())
		got <- ok
	}()
	other.Close()
	select {
	case ok := <-got:
		require.False(t, ok)
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end a waiting Next")
	}

	// Close is final: neither the replay nor the buffer is delivered.
	s.Close()
	endsNow(t, s)
	assert.Equal(t, 0, f.subscriberCount())
	assert.Equal(t, uint64(0), f.overflowCount())
}

func TestFeedClose(t *testing.T) {
	f := New()
	handleRange(f, "b", 3)
	a, err := f.Subscribe("ann", all, "b-1")
	require.NoError(t, err)
	b, err := f.Subscribe("bob", all, "")
	require.NoError(t, err)
	handle(f, ev("b", 4, typStarted))

	waiting, err := f.Subscribe("cat", all, "")
	require.NoError(t, err)
	got := make(chan bool, 1)
	go func() {
		_, ok := waiting.Next(context.Background())
		got <- ok
	}()

	f.Close()
	f.Close()
	select {
	case ok := <-got:
		require.False(t, ok)
	case <-time.After(5 * time.Second):
		t.Fatal("the feed's Close did not end a waiting Next")
	}
	endsNow(t, a)
	endsNow(t, b)
	endsNow(t, waiting)

	_, err = f.Subscribe("ann", all, "")
	require.ErrorIs(t, err, ErrClosed)
	handle(f, ev("b", 5, typStarted)) // a no-op
	assert.Equal(t, 0, f.subscriberCount())
	a.Close()
	b.Close()
	assert.Equal(t, uint64(0), f.overflowCount())
}

func TestFeedCollect(t *testing.T) {
	f := New()
	defer f.Close()
	keep1, err := f.Subscribe("ann", all, "")
	require.NoError(t, err)
	defer keep1.Close()
	cut, err := f.Subscribe("ann", all, "")
	require.NoError(t, err)
	defer cut.Close()

	// keep1 and keep2 read; cut does not and is cut.
	for i := 1; i <= Buffer+1; i++ {
		handle(f, ev("b", i, typStarted))
		mustNext(t, keep1)
	}
	keep2, err := f.Subscribe("bob", all, "")
	require.NoError(t, err)
	defer keep2.Close()

	var r metrics.Registry
	r.Register(f.Collect)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err, rec.Body.String())

	subs, ok := metricstest.Find(samples, "openstreamer_event_feed_subscribers")
	require.True(t, ok)
	assert.Equal(t, 2.0, subs)
	over, ok := metricstest.Find(samples, "openstreamer_event_feed_overflows_total")
	require.True(t, ok)
	assert.Equal(t, 1.0, over)
	for _, s := range samples {
		switch s.Name {
		case "openstreamer_event_feed_subscribers":
			assert.Equal(t, "gauge", s.Type)
		case "openstreamer_event_feed_overflows_total":
			assert.Equal(t, "counter", s.Type)
		default:
			t.Errorf("an unexpected series %s", s.Name)
		}
	}
}

func TestFeedRace(t *testing.T) {
	f := New()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var wg sync.WaitGroup

	// Two publishers.
	for p := range 2 {
		wg.Go(func() {
			for i := 1; ctx.Err() == nil; i++ {
				handle(f, ev("b"+strconv.Itoa(p), i, typStarted))
			}
		})
	}
	// Six readers that subscribe, read a little, and close, resuming where
	// they left off.
	var delivered sync.Map
	for r := range 6 {
		wg.Go(func() {
			user := fmt.Sprintf("u%d", r%3)
			last := ""
			for ctx.Err() == nil {
				s, err := f.Subscribe(user, all, last)
				if err != nil {
					continue // full, or closed at the end
				}
				for range 50 {
					wait, stop := context.WithTimeout(ctx, 50*time.Millisecond)
					fr, ok := s.Next(wait)
					stop()
					if !ok {
						break
					}
					if fr.ID != "" {
						last = fr.ID
						delivered.Store(r, true)
					}
				}
				s.Close()
			}
		})
	}
	require.Eventually(t, func() bool {
		n := 0
		delivered.Range(func(any, any) bool { n++; return true })
		return n == 6
	}, 10*time.Second, 10*time.Millisecond, "every reader got frames")
	f.Close()
	cancel()
	wg.Wait()
	assert.Equal(t, 0, f.subscriberCount())
}
