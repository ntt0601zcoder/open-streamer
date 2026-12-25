package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
)

// returns runs fn in a goroutine and fails unless it returns.
func returns(t *testing.T, what string, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	require.Eventually(t, func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	}, waitFor, time.Millisecond, "%s did not return", what)
}

func TestHandleFilters(t *testing.T) {
	sinks := map[string]*seamSink{}
	for _, n := range []string{"a", "b", "c", "d", "e", "f"} {
		sinks[n] = newSeamSink(nil)
	}
	s, _ := newTestService(t, Options{})
	s.sinkSeam = func(t Target) sink { return sinks[t.Name] }
	s.Apply(Config{Targets: []Target{
		{Name: "a", URL: "http://h/a", Events: []string{"input.*"}, Streams: []string{"cam"}},
		{Name: "b", URL: "http://h/b", Events: []string{"stream.created"}},
		{Name: "c", URL: "http://h/c"},
		{Name: "d", URL: "http://h/d", Disabled: true},
		{Name: "e", URL: "http://h/e", Events: []string{"*"}, Streams: []string{"cam"}},
		{Name: "f", URL: "http://h/f", ExceptStreams: []string{"cam", "gone"}},
	}})

	send := func(seq uint64, typ events.Type, stream string) string {
		ev, body := mkEvent(t, seq, typ, stream)
		s.Handle(ev, body)
		return string(body)
	}
	e1 := send(1, events.InputFailed.Type(), "cam")
	e2 := send(2, events.InputFailed.Type(), "other")
	e3 := send(3, events.StreamCreated.Type(), "cam")
	e4 := send(4, events.ServerStopping.Type(), "")
	send(5, events.WebhookTest.Type(), "") // only through Test

	want := map[string][]string{
		"a": {e1},
		"b": {e3},
		"c": {e1, e2, e3, e4},
		"e": {e1, e3, e4},
		"f": {e2, e4},
	}
	for name, w := range want {
		require.Eventually(t, func() bool { return len(sinks[name].received()) == len(w) }, waitFor, time.Millisecond, name)
		assert.Equal(t, w, sinks[name].received(), name)
	}
	assert.Empty(t, sinks["d"].received())
	waitMetric(t, s, 4, "openstreamer_webhook_delivered_total", "target", "c")

	t.Run("a full queue and a blocked sink do not hold Handle", func(t *testing.T) {
		block := make(chan struct{})
		k := newSeamSink(block)
		s, _ := newTestService(t, Options{})
		s.sinkSeam = func(Target) sink { return k }
		s.Apply(Config{Targets: []Target{{Name: "c", URL: "http://h/c", Queue: 2}}})
		handleN(t, s, 1, 1)
		waitEntered(t, k.entered)

		evs := make([]events.Event, 20)
		bodies := make([][]byte, 20)
		for i := range evs {
			evs[i], bodies[i] = mkEvent(t, uint64(i+2), events.InputFailed.Type(), "cam")
		}
		returns(t, "Handle", func() {
			for i := range evs {
				s.Handle(evs[i], bodies[i])
			}
		})
		assert.Equal(t, 19.0, metric(t, s, "openstreamer_webhook_dropped_total", "target", "c", "reason", "overflow"))
		assert.Equal(t, 2, statusOf(t, s, "c").Queued)
		close(block)
	})
}

func TestSessionKindsAreOptIn(t *testing.T) {
	cases := []struct {
		events               []string
		stream, session, end bool
	}{
		{events: nil, stream: true},
		{events: []string{"*"}, stream: true},
		{events: []string{"session.*"}, session: true, end: true},
		{events: []string{"*", "session.ended"}, stream: true, end: true},
		{events: []string{"*", "session.*"}, stream: true, session: true, end: true},
		{events: []string{"session.started"}, session: true},
	}
	for _, c := range cases {
		tg := Target{Name: "a", URL: "http://h/a", Events: c.events}
		for typ, want := range map[events.Type]bool{
			events.StreamStarted.Type():  c.stream,
			events.SessionStarted.Type(): c.session,
			events.SessionEnded.Type():   c.end,
		} {
			ev := events.Event{Type: typ, Stream: "cam"}
			assert.Equal(t, want, tg.matches(&ev), "%v %s", c.events, typ)
		}
	}

	// Through Handle: a target without a filter is handed stream.started
	// and no session event; one that asked for session.* is handed both.
	sinks := map[string]*seamSink{"all": newSeamSink(nil), "sess": newSeamSink(nil)}
	s, _ := newTestService(t, Options{})
	s.sinkSeam = func(t Target) sink { return sinks[t.Name] }
	s.Apply(Config{Targets: []Target{
		{Name: "all", URL: "http://h/all"},
		{Name: "sess", URL: "http://h/sess", Events: []string{"session.*"}},
	}})
	send := func(seq uint64, typ events.Type) string {
		ev, body := mkEvent(t, seq, typ, "cam")
		s.Handle(ev, body)
		return string(body)
	}
	e1 := send(1, events.SessionStarted.Type())
	e2 := send(2, events.StreamStarted.Type())
	e3 := send(3, events.SessionEnded.Type())
	require.Eventually(t, func() bool { return len(sinks["sess"].received()) == 2 }, waitFor, time.Millisecond)
	require.Eventually(t, func() bool { return len(sinks["all"].received()) == 1 }, waitFor, time.Millisecond)
	assert.Equal(t, []string{e1, e3}, sinks["sess"].received())
	assert.Equal(t, []string{e2}, sinks["all"].received())
}

func TestApplyCarriesQueue(t *testing.T) {
	s, fa := newTestService(t, Options{})
	dead, _ := closedURL(t, "/x")
	s.Apply(Config{Targets: []Target{{Name: "ops", URL: dead, Queue: 10}}})
	bodies := handleN(t, s, 1, 10)
	fa.await(t, time.Second, 1) // a failure, then the backoff
	assert.Equal(t, 10, statusOf(t, s, "ops").Queued)
	assert.Equal(t, 1.0, metric(t, s, "openstreamer_webhook_failures_total", "target", "ops", "reason", "transport"))

	r := newReceiver(t, false)
	live := Config{Targets: []Target{{
		Name: "ops", URL: r.url(), Queue: 10,
		Secret: "a-new-secret-0123456789", Headers: map[string]string{"X-New": "yes"},
	}}}
	s.Apply(live)
	waitMetric(t, s, 10, "openstreamer_webhook_delivered_total", "target", "ops")
	assert.Equal(t, bodies, r.events(t), "the queued events, in order")
	for _, rq := range r.requests() {
		assert.Equal(t, "yes", rq.header.Get("X-New"))
		ts := rq.header.Get("X-OpenStreamer-Timestamp")
		assert.Equal(t, sign("a-new-secret-0123456789", ts, rq.body), rq.header.Get("X-OpenStreamer-Signature"))
	}
	assert.Equal(t, 1.0, metric(t, s, "openstreamer_webhook_failures_total", "target", "ops", "reason", "transport"),
		"the counters are the name's")

	t.Run("nothing changed keeps the worker", func(t *testing.T) {
		conns := r.conns.Load()
		s.Apply(live)
		handleN(t, s, 11, 1)
		waitMetric(t, s, 11, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Equal(t, conns, r.conns.Load(), "no new connection")
	})

	t.Run("an edit of except_streams keeps the queue", func(t *testing.T) {
		s, fa := newTestService(t, Options{})
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: dead}}})
		held := handleN(t, s, 1, 3)
		fa.await(t, time.Second, 1)
		stream := func(seq uint64, name string) []byte {
			ev, body := mkEvent(t, seq, events.InputFailed.Type(), name)
			s.Handle(ev, body)
			return body
		}
		r := newReceiver(t, false)
		except := []string{"cam"}
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: r.url(), ExceptStreams: except}}})
		except[0] = "other" // the service keeps a copy
		stream(4, "cam")
		want := append(held, stream(5, "other"))
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: r.url()}}})
		want = append(want, stream(6, "cam"))
		waitMetric(t, s, 5, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Equal(t, want, r.events(t), "what was queued before the edits, and what each filter passed")
	})

	t.Run("removed", func(t *testing.T) {
		r.status.Store(503)
		handleN(t, s, 12, 3)
		waitMetric(t, s, 1, "openstreamer_webhook_failures_total", "target", "ops", "reason", "status_5xx")
		e := entryOf(s, "ops")
		old := s.snap.Load()
		s.Apply(Config{})
		assert.EqualValues(t, 3, e.c.dropped[DropRemoved].Load())
		_, text := scrape(t, s)
		assert.NotContains(t, text, `target="ops"`)
		assert.Empty(t, s.Status())

		// A Handle still holding the old snapshot.
		cur := s.snap.Swap(old)
		handleN(t, s, 15, 1)
		s.snap.Store(cur)
		assert.EqualValues(t, 4, e.c.dropped[DropRemoved].Load())
	})

	t.Run("a smaller queue drops the oldest", func(t *testing.T) {
		s, fa := newTestService(t, Options{})
		s.Apply(Config{Targets: []Target{{Name: "small", URL: dead, Queue: 10}}})
		handleN(t, s, 1, 10)
		fa.await(t, time.Second, 1)
		s.Apply(Config{Targets: []Target{{Name: "small", URL: dead, Queue: 4}}})
		assert.Equal(t, 6.0, metric(t, s, "openstreamer_webhook_dropped_total", "target", "small", "reason", "overflow"))
		assert.Equal(t, 4, statusOf(t, s, "small").Queued)
	})

	t.Run("disabled drops as removed", func(t *testing.T) {
		s, fa := newTestService(t, Options{})
		s.Apply(Config{Targets: []Target{{Name: "x", URL: dead}}})
		handleN(t, s, 1, 2)
		fa.await(t, time.Second, 1)
		e := entryOf(s, "x")
		s.Apply(Config{Targets: []Target{{Name: "x", URL: dead, Disabled: true}}})
		assert.EqualValues(t, 2, e.c.dropped[DropRemoved].Load())
		assert.Equal(t, Status{Name: "x", Kind: "http", Target: Origin(dead), Disabled: true}, statusOf(t, s, "x"))
	})
}

func TestApplyDoesNotWaitForSink(t *testing.T) {
	block := make(chan struct{})
	var mu sync.Mutex
	var sinks []*seamSink
	s, _ := newTestService(t, Options{})
	s.sinkSeam = func(Target) sink {
		k := newSeamSink(block)
		mu.Lock()
		sinks = append(sinks, k)
		mu.Unlock()
		return k
	}
	sinkAt := func(i int) *seamSink {
		mu.Lock()
		defer mu.Unlock()
		return sinks[i]
	}
	s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/a"}}})
	handleN(t, s, 1, 1)
	waitEntered(t, sinkAt(0).entered)
	e := entryOf(s, "ops")

	returns(t, "Apply changing the target", func() {
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/b"}}})
	})
	waitEntered(t, sinkAt(1).entered) // the next generation takes the pinned head
	returns(t, "Apply removing the target", func() { s.Apply(Config{}) })
	returns(t, "Status", func() { _ = s.Status() })
	returns(t, "Collect", func() {
		var w metrics.Writer
		s.Collect(&w)
	})
	assert.Equal(t, sinkAt(0).received(), sinkAt(1).received(), "the same head")
	assert.EqualValues(t, 1, e.c.dropped[DropRemoved].Load())

	close(block) // the stale workers ack late
	<-sinkAt(0).closed
	<-sinkAt(1).closed
	assert.Zero(t, e.c.delivered.Load())
	for i := range e.c.failures {
		assert.Zero(t, e.c.failures[i].Load())
	}
	assert.EqualValues(t, 1, e.c.dropped[DropRemoved].Load())
	assert.Nil(t, e.c.lastDelivered.Load())

	t.Run("a late failure changes nothing", func(t *testing.T) {
		block := make(chan struct{})
		k := newSeamSink(block)
		k.result = &failure{reason: ReasonStatus5xx, err: errors.New("status 500")}
		s, _ := newTestService(t, Options{})
		s.sinkSeam = func(Target) sink { return k }
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/a"}}})
		handleN(t, s, 1, 1)
		waitEntered(t, k.entered)
		e := entryOf(s, "ops")
		block2 := make(chan struct{})
		defer close(block2)
		s.sinkSeam = func(Target) sink { return newSeamSink(block2) }
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/b"}}})
		close(block)
		<-k.closed
		for i := range e.c.failures {
			assert.Zero(t, e.c.failures[i].Load())
		}
		assert.Nil(t, e.c.lastErr.Load())
	})
}

// heldLog is a slog.Handler that holds the drop log line until release is
// closed, after it sends on entered; other lines pass.
type heldLog struct {
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

// free releases the held lines; it may be called more than once.
func (h *heldLog) free() { h.once.Do(func() { close(h.release) }) }

func newHeldLog() *heldLog {
	return &heldLog{entered: make(chan struct{}, 16), release: make(chan struct{})}
}

func (h *heldLog) Enabled(context.Context, slog.Level) bool { return true }

func (h *heldLog) Handle(_ context.Context, r slog.Record) error {
	if r.Message == "webhook: events dropped" {
		h.entered <- struct{}{}
		<-h.release
	}
	return nil
}

func (h *heldLog) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *heldLog) WithGroup(string) slog.Handler      { return h }

// The drop log line of Apply and of Run's stop is written after
// Service.mu is released: with the line held in the log sink, Test, which
// takes Service.mu, still returns.
func TestDropLoggedAfterUnlock(t *testing.T) {
	ev, _ := mkEvent(t, 9, events.WebhookTest.Type(), "")
	t.Run("Apply", func(t *testing.T) {
		h := newHeldLog()
		defer h.free() // also on a failure, so nothing is left held
		block := make(chan struct{})
		defer close(block)
		s, _ := newTestService(t, Options{Logger: slog.New(h)})
		s.sinkSeam = func(Target) sink { return newSeamSink(block) }
		other := Target{Name: "other", URL: "http://h/o"}
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/a"}, other}})
		handleN(t, s, 1, 1)
		e := entryOf(s, "ops")
		applied := make(chan struct{})
		go func() {
			defer close(applied)
			s.Apply(Config{Targets: []Target{other}}) // ops's held event is dropped as removed
		}()
		waitEntered(t, h.entered)
		returns(t, "Test while the drop line is held", func() { _ = s.Test("other", ev) })
		assert.EqualValues(t, 1, e.c.dropped[DropRemoved].Load(), "counted before the line is written")
		h.free()
		<-applied
	})
	t.Run("Run's stop", func(t *testing.T) {
		h := newHeldLog()
		defer h.free() // also on a failure, so nothing is left held
		block := make(chan struct{})
		defer close(block)
		fa := &fakeAfter{}
		s := New(Options{After: fa.After, ShutdownWait: 7 * time.Second, Logger: slog.New(h)})
		s.sinkSeam = func(Target) sink { return newSeamSink(block) }
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/a"}}})
		handleN(t, s, 1, 1)
		ctx, cancel := context.WithCancel(context.Background())
		ran := make(chan struct{})
		go func() {
			defer close(ran)
			s.Run(ctx)
		}()
		cancel()
		fa.fire(fa.await(t, 7*time.Second, 1))
		waitEntered(t, h.entered)
		var err error
		returns(t, "Test while the drop line is held", func() { err = s.Test("ops", ev) })
		require.ErrorIs(t, err, ErrNoTarget)
		h.free()
		<-ran
	})
}

func TestShutdownBudget(t *testing.T) {
	t.Run("blocked sinks", func(t *testing.T) {
		block := make(chan struct{})
		defer close(block)
		fa := &fakeAfter{}
		s := New(Options{After: fa.After, ShutdownWait: 7 * time.Second})
		sinks := map[string]*seamSink{"a": newSeamSink(block), "b": newSeamSink(block)}
		s.sinkSeam = func(t Target) sink { return sinks[t.Name] }
		s.Apply(Config{Targets: []Target{{Name: "a", URL: "http://h/a"}, {Name: "b", URL: "http://h/b"}}})
		handleN(t, s, 1, 3)
		waitEntered(t, sinks["a"].entered)
		waitEntered(t, sinks["b"].entered)

		ctx, cancel := context.WithCancel(context.Background())
		ran := make(chan struct{})
		go func() {
			s.Run(ctx)
			close(ran)
		}()
		cancel()
		budget := fa.await(t, 7*time.Second, 1)
		fa.fire(budget)
		select {
		case <-ran:
		case <-time.After(waitFor):
			t.Fatal("Run did not return at the budget's end")
		}
		for _, n := range []string{"a", "b"} {
			assert.Equal(t, 3.0, metric(t, s, "openstreamer_webhook_dropped_total", "target", n, "reason", "shutdown"), n)
			assert.Zero(t, statusOf(t, s, n).Queued)
		}
		select {
		case <-sinks["a"].closed:
			t.Fatal("the sink was released")
		default:
		}
		// Later calls change nothing and start nothing.
		s.Apply(Config{Targets: []Target{{Name: "c", URL: "http://h/c"}}})
		assert.Len(t, s.Status(), 2)
		s.Run(context.Background()) // a second Run returns at once
		ev, _ := mkEvent(t, 9, events.WebhookTest.Type(), "")
		require.ErrorIs(t, s.Test("a", ev), ErrNoTarget, "dropped after the stop: no 202")
		assert.Equal(t, 4.0, metric(t, s, "openstreamer_webhook_dropped_total", "target", "a", "reason", "shutdown"))
	})

	t.Run("a live receiver gets what is queued", func(t *testing.T) {
		r := newReceiver(t, true)
		fa := &fakeAfter{}
		s := New(Options{After: fa.After})
		s.Apply(Config{Targets: []Target{{Name: "a", URL: r.url()}}})
		bodies := handleN(t, s, 1, 3)
		waitEntered(t, r.entered) // the first attempt is held

		ctx, cancel := context.WithCancel(context.Background())
		ran := make(chan struct{})
		go func() {
			s.Run(ctx)
			close(ran)
		}()
		cancel()
		fa.await(t, defaultShutdownWait, 1)
		r.release() // the attempt in flight was not cancelled by the stop
		select {
		case <-ran:
		case <-time.After(waitFor):
			t.Fatal("Run did not return when the queue was empty")
		}
		assert.Equal(t, bodies, r.events(t))
		assert.Equal(t, 3.0, metric(t, s, "openstreamer_webhook_delivered_total", "target", "a"))
		assert.Equal(t, 0.0, metric(t, s, "openstreamer_webhook_dropped_total", "target", "a", "reason", "shutdown"))
	})

	t.Run("a failure in the stop mode ends the worker", func(t *testing.T) {
		dead, _ := closedURL(t, "/")
		fa := &fakeAfter{}
		s := New(Options{After: fa.After})
		s.Apply(Config{Targets: []Target{{Name: "a", URL: dead}}})
		handleN(t, s, 1, 2)
		fa.await(t, time.Second, 1) // in the backoff
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		s.Run(ctx) // the worker retries once, fails and returns: no budget fired
		assert.Equal(t, 2.0, metric(t, s, "openstreamer_webhook_dropped_total", "target", "a", "reason", "shutdown"))
		assert.Equal(t, 2.0, metric(t, s, "openstreamer_webhook_failures_total", "target", "a", "reason", "transport"))
	})
}

// TestBatchWaitOnEmptyArrival pins R-W12's step 2: an event that finds
// the queue empty waits batch_wait; one that finds it holding events does
// not, though the worker is busy when it comes.
func TestBatchWaitOnEmptyArrival(t *testing.T) {
	const bw = 3 * time.Second
	block := make(chan struct{})
	k := newSeamSink(block)
	k.wait = bw
	s, fa := newTestService(t, Options{})
	s.sinkSeam = func(Target) sink { return k }
	s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/"}}})
	bodies := handleN(t, s, 1, 1) // finds the queue empty
	fa.fire(fa.await(t, bw, 1))
	waitEntered(t, k.entered) // event 1 in flight, the queue not empty
	bodies = append(bodies, handleN(t, s, 2, 1)...)
	close(block)
	waitMetric(t, s, 2, "openstreamer_webhook_delivered_total", "target", "ops")
	assert.Equal(t, 1, fa.count(bw), "event 2 found the queue holding event 1")
	assert.Equal(t, []string{string(bodies[0]), string(bodies[1])}, k.received())

	// After the delivery the queue is empty again: the next event waits.
	handleN(t, s, 3, 1)
	fa.fire(fa.await(t, bw, 2))
	waitMetric(t, s, 3, "openstreamer_webhook_delivered_total", "target", "ops")
}

func TestServiceTest(t *testing.T) {
	r := newReceiver(t, false)
	s, _ := newTestService(t, Options{})
	s.Apply(Config{Targets: []Target{
		{Name: "ops", URL: r.url(), Events: []string{"stream.created"}},
		{Name: "off", URL: r.url(), Disabled: true},
	}})
	ev := events.WebhookTest.Detached(nil, "", events.Test{Target: "ops"})
	require.NoError(t, s.Test("ops", ev))
	waitMetric(t, s, 1, "openstreamer_webhook_delivered_total", "target", "ops")
	got := r.events(t)
	require.Len(t, got, 1)
	assert.Contains(t, string(got[0]), `"type":"webhook.test"`)

	require.ErrorIs(t, s.Test("nope", ev), ErrNoTarget)
	require.ErrorIs(t, s.Test("off", ev), ErrNoTarget)
	bad := ev
	bad.Time = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	require.Error(t, s.Test("ops", bad))

	t.Run("dropped at once is an error", func(t *testing.T) {
		block := make(chan struct{})
		defer close(block)
		k := newSeamSink(block)
		s, _ := newTestService(t, Options{})
		s.sinkSeam = func(Target) sink { return k }
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/", Queue: 1}}})
		handleN(t, s, 1, 1)
		waitEntered(t, k.entered) // the one queued event is in flight
		err := s.Test("ops", ev)
		require.Error(t, err)
		require.NotErrorIs(t, err, ErrNoTarget)
		assert.Equal(t, 1.0, metric(t, s, "openstreamer_webhook_dropped_total", "target", "ops", "reason", "overflow"))
	})

	t.Run("removed by a racing Apply", func(t *testing.T) {
		s, _ := newTestService(t, Options{})
		s.sinkSeam = func(Target) sink { return newSeamSink(nil) }
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: "http://h/"}}})
		e := entryOf(s, "ops")
		s.Apply(Config{})
		s.mu.Lock()
		s.entries = map[string]*entry{"ops": e} // the lookup ran before the removal
		s.mu.Unlock()
		require.ErrorIs(t, s.Test("ops", ev), ErrNoTarget)
		assert.EqualValues(t, 1, e.c.dropped[DropRemoved].Load())
		s.mu.Lock()
		s.entries = map[string]*entry{}
		s.mu.Unlock()
	})
}

// TestStaleWorkerPassesTheWakeup is I1: a stale worker that takes the
// wakeup token meant for the next generation passes it on when it returns.
func TestStaleWorkerPassesTheWakeup(t *testing.T) {
	s := New(Options{After: (&fakeAfter{}).After})
	hold2 := make(chan struct{})
	in1, in2 := make(chan struct{}, 10), make(chan struct{}, 10)
	s.waitHook = func(gen uint64) {
		switch gen {
		case 1:
			in1 <- struct{}{}
		case 2:
			in2 <- struct{}{}
			<-hold2 // W2 checked the queue empty and is not yet waiting
		}
	}
	e := &entry{q: newQueue(10), c: &counters{}}
	gen1 := e.q.bump()
	k1, k2 := newSeamSink(nil), newSeamSink(nil)
	done1, done2 := make(chan struct{}), make(chan struct{})
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer func() {
		cancel2()
		<-done2
	}()
	tg := Target{Name: "ops", URL: "http://h/"}

	go s.work(context.Background(), tg, "", e, k1, gen1, done1) // W1, about to wait on an empty queue
	waitEntered(t, in1)
	gen2 := e.q.bump() // W1 is stale from here on
	go s.work(ctx2, tg, "", e, k2, gen2, done2)
	waitEntered(t, in2)

	_, body := mkEvent(t, 1, events.InputFailed.Type(), "cam")
	_, queued, _ := e.q.push(body) // the token is W1's to take: W2 is held
	require.True(t, queued)
	select {
	case <-done1: // W1 took the token, failed to pin as stale and returned
	case <-time.After(waitFor):
		t.Fatal("the stale worker did not return")
	}
	assert.Empty(t, k1.received())

	close(hold2)
	require.Eventually(t, func() bool { return len(k2.received()) == 1 }, waitFor, time.Millisecond,
		"the next generation was not woken")
}

// syncBuffer is a log sink safe for the workers' goroutines.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (w *syncBuffer) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *syncBuffer) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

func TestNoSecretInStatusOrLog(t *testing.T) {
	var logs syncBuffer
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	s, fa := newTestService(t, Options{Logger: log})
	_, addr := closedURL(t, "")
	target := func(base string) Target {
		u := strings.Replace(base, "http://", "http://u:PWSECRET@", 1)
		return Target{
			Name: "ops", URL: u + "/services/PATHSECRET?token=TKSECRET",
			Secret: "HMACSECRET-0123456789", Headers: map[string]string{"X-Api-Key": "HDRSECRET"},
		}
	}
	s.Apply(Config{Targets: []Target{target("http://" + addr)}})
	handleN(t, s, 1, 1)
	fa.await(t, time.Second, 1)
	st := statusOf(t, s, "ops")
	assert.Equal(t, "http://"+addr, st.Target)
	assert.Contains(t, st.LastError, "connection refused")

	r := newReceiver(t, false)
	r.echo = true
	r.status.Store(500)
	s.Apply(Config{Targets: []Target{target(r.srv.URL)}})
	waitMetric(t, s, 1, "openstreamer_webhook_failures_total", "target", "ops", "reason", "status_5xx")
	require.NotEmpty(t, r.requests())
	assert.Equal(t, "HDRSECRET", r.requests()[0].header.Get("X-Api-Key"), "the wire carries the header")

	st = statusOf(t, s, "ops")
	assert.Equal(t, r.srv.URL, st.Target)
	assert.Equal(t, "status 500", st.LastError)
	r.status.Store(200)
	fa.fire(fa.await(t, time.Second, 2))
	waitMetric(t, s, 1, "openstreamer_webhook_delivered_total", "target", "ops")
	statusJSON, err := json.Marshal(s.Status())
	require.NoError(t, err)
	_, metricsText := scrape(t, s)
	// Each line is written after the counter the test waited on moved.
	for _, line := range []string{"webhook: target failing", "webhook: target recovered"} {
		require.Eventually(t, func() bool { return strings.Contains(logs.String(), line) }, waitFor, time.Millisecond, line)
	}
	for _, secret := range []string{"PWSECRET", "PATHSECRET", "TKSECRET", "HMACSECRET", "HDRSECRET"} {
		assert.NotContains(t, string(statusJSON), secret)
		assert.NotContains(t, logs.String(), secret)
		assert.NotContains(t, metricsText, secret)
	}
}

func TestCollect(t *testing.T) {
	r := newReceiver(t, false)
	s, _ := newTestService(t, Options{})
	s.Apply(Config{Targets: []Target{
		{Name: "ops", URL: r.url()},
		{Name: "off", URL: r.url(), Disabled: true},
		{Name: "audit.log", URL: r.url()},
	}})
	handleN(t, s, 1, 2)
	waitMetric(t, s, 2, "openstreamer_webhook_delivered_total", "target", "ops")
	waitMetric(t, s, 2, "openstreamer_webhook_delivered_total", "target", "audit.log")
	samples, _ := scrape(t, s)
	for _, name := range []string{"ops", "audit.log"} {
		_, ok := findSample(samples, "openstreamer_webhook_delivered_total", name, "")
		assert.True(t, ok, name)
		for i := range numReasons {
			v, ok := findSample(samples, "openstreamer_webhook_failures_total", name, Reason(i).String())
			assert.True(t, ok, "%s %s", name, Reason(i))
			assert.Zero(t, v)
		}
		for i := range numDrops {
			v, ok := findSample(samples, "openstreamer_webhook_dropped_total", name, Drop(i).String())
			assert.True(t, ok, "%s %s", name, Drop(i))
			assert.Zero(t, v)
		}
		v, ok := findSample(samples, "openstreamer_webhook_queued", name, "")
		assert.True(t, ok)
		assert.Zero(t, v)
	}
	for _, x := range samples {
		assert.NotEqual(t, "off", x.Labels["target"])
		switch x.Name {
		case "openstreamer_webhook_delivered_total", "openstreamer_webhook_failures_total", "openstreamer_webhook_dropped_total":
			assert.Equal(t, "counter", x.Type)
		case "openstreamer_webhook_queued":
			assert.Equal(t, "gauge", x.Type)
		default:
			t.Errorf("unexpected family %s", x.Name)
		}
	}
	assert.Len(t, samples, 2*(1+numReasons+numDrops+1))
}

func findSample(samples []metricstest.Sample, name, target, reason string) (float64, bool) {
	n := 0
	var v float64
	for _, x := range samples {
		if x.Name == name && x.Labels["target"] == target && x.Labels["reason"] == reason {
			n++
			v = x.Value
		}
	}
	return v, n == 1
}

func TestInternals(t *testing.T) {
	t.Run("errText unwraps every url.Error", func(t *testing.T) {
		inner := &url.Error{Op: "Get", URL: "http://h/PATHSECRET", Err: errors.New("boom")}
		outer := &url.Error{Op: "Post", URL: "http://h/OTHERSECRET", Err: fmt.Errorf("wrapped: %w", inner)}
		got := errText(fmt.Errorf("webhook: %w", outer))
		assert.Equal(t, "webhook: wrapped: boom", got)
		assert.Equal(t, "webhook: unknown error", errText(fmt.Errorf("webhook: %w", &url.Error{Op: "Get", URL: "http://h/S"})))
		assert.Empty(t, errText(nil))
		joinedErr := errors.Join(
			&url.Error{Op: "Post", URL: "http://h/AAASECRET", Err: errors.New("one")},
			fmt.Errorf("w: %w", &url.Error{Op: "Post", URL: "http://h/BBBSECRET", Err: errors.New("two")}),
		)
		assert.Equal(t, "one\nw: two", errText(fmt.Errorf("webhook: %w", joinedErr))[len("webhook: "):])
		assert.NotContains(t, errText(errors.New("x rtsp://u:pw@h/a")), ":pw@", "scrubbed")
	})
	t.Run("failure", func(t *testing.T) {
		f := asFailure(errors.New("plain"))
		assert.Equal(t, ReasonTransport, f.reason)
		f = asFailure(&failure{reason: Reason(200), permanent: true, err: errors.New("x")})
		assert.Equal(t, ReasonTransport, f.reason)
		assert.True(t, f.permanent)
		assert.ErrorContains(t, f.Unwrap(), "x")
	})
	t.Run("names", func(t *testing.T) {
		assert.Equal(t, "unknown", Reason(99).String())
		assert.Equal(t, "unknown", Drop(99).String())
		assert.Equal(t, "file", ReasonFile.String())
		assert.Equal(t, "shutdown", DropShutdown.String())
	})
	t.Run("file targets", func(t *testing.T) {
		ft := Target{Name: "f", File: "/srv/hooks/sub/events.jsonl"} // lexical only: shown touches no file
		assert.Equal(t, "sub/events.jsonl", shown(&ft, "/srv/hooks"))
		assert.Equal(t, "events.jsonl", shown(&ft, "/srv/other"), "outside the root: no host path")
		assert.Equal(t, "events.jsonl", shown(&ft, ""))

		base := t.TempDir()
		hooks, other := filepath.Join(base, "missing"), filepath.Join(base, "new") // neither exists
		ft = Target{Name: "f", File: filepath.Join(hooks, "sub", "events.jsonl")}
		k := newSink(ft, New(Options{}), hooks)
		var f *failure
		require.ErrorAs(t, k.deliver(context.Background(), nil), &f)
		assert.Equal(t, ReasonFile, f.reason)
		assert.Equal(t, 1000, k.batchMax())
		assert.Zero(t, k.batchWait())
		k.close()

		s, fa := newTestService(t, Options{})
		s.Apply(Config{FileRoot: hooks, Targets: []Target{ft}})
		handleN(t, s, 1, 1)
		fa.await(t, time.Second, 1)
		st := statusOf(t, s, "f")
		assert.Equal(t, "file", st.Kind)
		assert.Equal(t, "sub/events.jsonl", st.Target)
		assert.NotContains(t, st.LastError, base)
		e := entryOf(s, "f")
		s.Apply(Config{FileRoot: hooks, Targets: []Target{ft}})
		assert.Same(t, e, entryOf(s, "f"))
		s.Apply(Config{FileRoot: other, Targets: []Target{ft}}) // a new root restarts a file target's worker
		assert.Same(t, e, entryOf(s, "f"))
		fa.await(t, time.Second, 2)
		assert.NoDirExists(t, hooks)
		assert.NoDirExists(t, other)
	})
	t.Run("duplicate names: the first wins", func(t *testing.T) {
		s, _ := newTestService(t, Options{})
		s.Apply(Config{Targets: []Target{{Name: "x", URL: "http://a/"}, {Name: "x", URL: "http://b/"}}})
		require.Len(t, s.Status(), 1)
		assert.Equal(t, "http://a", s.Status()[0].Target)
	})
	t.Run("defaults", func(t *testing.T) {
		s := New(Options{MinBackoff: time.Minute, MaxBackoff: time.Second})
		assert.Equal(t, time.Minute, s.opt.MaxBackoff)
		assert.Equal(t, defaultShutdownWait, s.opt.ShutdownWait)
		assert.Equal(t, "openstreamer/", s.userAgent())
		tg := Target{}
		assert.Equal(t, defaultQueue, tg.queueSize())
	})
}
