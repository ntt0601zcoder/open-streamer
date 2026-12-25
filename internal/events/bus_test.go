package events

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
)

const waitFor = 5 * time.Second

func TestPublishNeverBlocks(t *testing.T) {
	b := New(Options{Queue: 8})
	for range 10000 {
		StreamStarted.Publish(b, "cam1", None{})
	}
	assert.Equal(t, Stats{Published: 10000, Dropped: 9992}, b.Stats())

	var nilBus *Bus
	StreamStarted.Publish(nilBus, "cam1", None{}) // a no-op

	StreamStarted.Publish(b, "Bad Name", None{})
	assert.Equal(t, Stats{Published: 10000, Dropped: 9993}, b.Stats())

	seq := b.seq
	ev := WebhookTest.Detached(b, "", Test{Target: "a"})
	assert.Equal(t, uint64(0), ev.Seq)
	assert.Equal(t, seq, b.seq, "a detached event takes no seq")
	assert.Equal(t, Stats{Published: 10001, Dropped: 9993}, b.Stats())
	assert.Equal(t, uint64(1), b.published[WebhookTest.idx].Load())
	assert.Equal(t, uint64(10000), b.published[StreamStarted.idx].Load())
}

func TestBusOrderAndDrops(t *testing.T) {
	t.Run("order", func(t *testing.T) {
		rec := &recorder{}
		b := New(Options{Handler: rec.handle})
		runBus(t, b)
		var wg sync.WaitGroup
		for g := range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := range 125 {
					InputActive.Publish(b, "cam1", Input{Input: g*1000 + i})
				}
			}()
		}
		wg.Wait()
		require.Eventually(t, func() bool { return len(rec.seqs()) == 1000 }, waitFor, time.Millisecond)
		for i, s := range rec.seqs() {
			require.Equal(t, uint64(i+1), s)
		}
		assert.Equal(t, Stats{Published: 1000}, b.Stats())
	})

	t.Run("drops", func(t *testing.T) {
		rec := &recorder{}
		entered := make(chan uint64, 1)
		release := make(chan struct{})
		b := New(Options{Queue: 4, Handler: func(ev Event, body []byte) {
			if ev.Seq == 1 {
				entered <- ev.Seq
				<-release
			}
			rec.handle(ev, body)
		}})
		runBus(t, b)
		StreamStarted.Publish(b, "cam1", None{})
		select {
		case <-entered: // the handler holds event 1; the queue is empty
		case <-time.After(waitFor):
			t.Fatal("the handler never got event 1")
		}
		for range 10 {
			StreamStarted.Publish(b, "cam1", None{}) // 2..5 queued, 6..11 dropped
		}
		assert.Equal(t, Stats{Published: 11, Dropped: 6}, b.Stats())
		close(release)
		require.Eventually(t, func() bool { return len(rec.seqs()) == 5 }, waitFor, time.Millisecond)
		StreamStopped.Publish(b, "cam1", None{}) // seq 12, the queue empty again
		require.Eventually(t, func() bool { return len(rec.seqs()) == 6 }, waitFor, time.Millisecond)
		assert.Equal(t, []uint64{1, 2, 3, 4, 5, 12}, rec.seqs())
	})
}

func TestPublishBeforeRun(t *testing.T) {
	rec := &recorder{}
	b := New(Options{Handler: rec.handle})
	StreamCreated.Publish(b, "cam1", Created{})
	StreamStarted.Publish(b, "cam1", None{})
	StreamStopped.Publish(b, "cam1", None{})
	runBus(t, b)
	require.Eventually(t, func() bool { return len(rec.seqs()) == 3 }, waitFor, time.Millisecond)
	evs, _ := rec.snapshot()
	assert.Equal(t, []Type{"stream.created", "stream.started", "stream.stopped"},
		[]Type{evs[0].Type, evs[1].Type, evs[2].Type})
	assert.Equal(t, []uint64{1, 2, 3}, rec.seqs())
}

func TestPublishAfterRun(t *testing.T) {
	rec := &recorder{}
	b := New(Options{Handler: rec.handle})
	stop := runBus(t, b)
	stop()
	StreamStarted.Publish(b, "cam1", None{})
	assert.Equal(t, Stats{Dropped: 1}, b.Stats())
	assert.Empty(t, rec.seqs())

	// Run is once: a second call returns at once.
	b.Run(context.Background())
}

func TestRunDrains(t *testing.T) {
	rec := &recorder{}
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	b := New(Options{Handler: func(ev Event, body []byte) {
		if ev.Seq == 1 {
			entered <- struct{}{}
			<-release
		}
		rec.handle(ev, body)
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		b.Run(ctx)
	}()
	for range 50 {
		StreamStarted.Publish(b, "cam1", None{})
	}
	select {
	case <-entered:
	case <-time.After(waitFor):
		t.Fatal("the handler never got event 1")
	}
	cancel()
	close(release)
	select {
	case <-done:
	case <-time.After(waitFor):
		t.Fatal("Run did not return")
	}
	assert.Len(t, rec.seqs(), 50)
}

func TestNilHandler(t *testing.T) {
	b := New(Options{})
	StreamStarted.Publish(b, "cam1", None{})
	stop := runBus(t, b)
	stop()
	assert.Equal(t, Stats{Published: 1}, b.Stats())
	assert.Empty(t, b.ch)
}

func TestBusCollect(t *testing.T) {
	b := New(Options{Queue: 1})
	StreamStarted.Publish(b, "cam1", None{})
	StreamStarted.Publish(b, "cam1", None{}) // the queue is full: dropped
	InputFailed.Publish(b, "Bad Name", InputFailure{})

	var r metrics.Registry
	r.Register(b.Collect)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err, rec.Body.String())

	n := 0
	for _, s := range samples {
		if s.Name == "openstreamer_events_published_total" {
			n++
			assert.Equal(t, "counter", s.Type)
		}
	}
	assert.Equal(t, len(Types()), n)
	for _, in := range Types() {
		v, ok := metricstest.Find(samples, "openstreamer_events_published_total", "type", string(in.Type))
		require.True(t, ok, in.Type)
		want := 0.0
		if in.Type == StreamStarted.Type() {
			want = 2
		}
		assert.Equal(t, want, v, in.Type)
	}
	v, ok := metricstest.Find(samples, "openstreamer_events_dropped_total")
	require.True(t, ok)
	assert.Equal(t, 2.0, v)
}

func TestSlicesOwned(t *testing.T) {
	// Every declared data type that holds a slice copies it (owner).
	ownerType := reflect.TypeFor[owner]()
	regMu.RLock()
	entries := append([]entry(nil), registry...)
	regMu.RUnlock()
	for _, e := range entries {
		if holdsSlice(e.data) {
			assert.True(t, e.data.Implements(ownerType), "%s (%s) holds a slice and has no owned method", e.typ, e.data)
		}
	}

	// A nil slice encodes as [].
	rec := &recorder{}
	b := New(Options{Handler: rec.handle})
	ConfigApplied.Publish(b, "", Applied{Source: "api", ETag: `"x"`})
	TLSReloaded.Publish(b, "", Cert{NotAfter: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)})
	runBus(t, b)
	require.Eventually(t, func() bool { return len(rec.seqs()) == 2 }, waitFor, time.Millisecond)
	_, bodies := rec.snapshot()
	assert.Contains(t, bodies[0], `"restart_required":[]`)
	assert.Contains(t, bodies[1], `"names":[]`)
	d := ConfigApplied.Detached(b, "", Applied{})
	body, err := Encode(d)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"restart_required":[]`)
	d = ConfigApplied.Detached(nil, "", Applied{})
	body, err = Encode(d)
	require.NoError(t, err)
	assert.Contains(t, string(body), `"restart_required":[]`)
}

// holdsSlice reports whether t holds a slice anywhere.
func holdsSlice(t reflect.Type) bool {
	switch t.Kind() { //nolint:exhaustive // only containers matter
	case reflect.Slice:
		return true
	case reflect.Struct:
		for i := range t.NumField() {
			if holdsSlice(t.Field(i).Type) {
				return true
			}
		}
	}
	return false
}

func TestPublishCopiesSlices(t *testing.T) {
	// The caller reuses its slices at once while the bus encodes; -race
	// finds a shared one, and the bodies keep what was published.
	rec := &recorder{}
	b := New(Options{Handler: rec.handle})
	runBus(t, b)
	keys := []string{"server.http", "server.tls"}
	names := []string{"a.example", "b.example"}
	for i := range 200 {
		keys[0], names[1] = "server.http", "b.example"
		ConfigApplied.Publish(b, "", Applied{Source: "file", RestartRequired: keys})
		TLSReloaded.Publish(b, "", Cert{Names: names})
		keys[0] = "changed-" + strconv.Itoa(i)
		names[1] = "changed-" + strconv.Itoa(i)
	}
	require.Eventually(t, func() bool { return len(rec.seqs()) == 400 }, waitFor, time.Millisecond)
	_, bodies := rec.snapshot()
	for i, body := range bodies {
		assert.NotContains(t, body, "changed-", i)
	}
	assert.Contains(t, bodies[0], `"restart_required":["server.http","server.tls"]`)
	assert.Contains(t, bodies[1], `"names":["a.example","b.example"]`)
}

func TestZeroKind(t *testing.T) {
	rec := &recorder{}
	b := New(Options{Handler: rec.handle})
	var zero Kind[None]
	zero.Publish(b, "cam1", None{})
	assert.Equal(t, Stats{Dropped: 1}, b.Stats())
	assert.Equal(t, Event{}, zero.Detached(b, "", None{}))
	assert.Equal(t, Stats{Dropped: 2}, b.Stats())
	assert.Equal(t, Event{}, zero.Detached(nil, "", None{}))
	zero.Publish(nil, "cam1", None{})
	assert.Equal(t, uint64(0), b.seq)
	stop := runBus(t, b)
	stop()
	assert.Empty(t, rec.seqs())
}
