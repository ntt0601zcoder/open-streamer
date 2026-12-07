package pipeline

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
)

// slowGoroutine is the real time the hooks of these tests hold an attempt's
// goroutine where nothing the test can see shows it: far longer than a
// stepTo that does not wait for Run would take.
const slowGoroutine = 2 * time.Millisecond

// TestStepToWaitsForTheSend holds every Read 2 ms after it has returned its
// frame, as far as the test can tell, and before the attempt's goroutine
// sends it to Run: after each stepTo, the frame of that step is in the hub.
func TestStepToWaitsForTheSend(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft, afterRead: func() { time.Sleep(slowGoroutine) }}
	src := source{marker: 0, gop: idxGOP, phase: 1} // frame 1 is a key
	m := byURL{"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
		if n > 0 {
			return nil, errors.New("reopened")
		}
		// Frames 1 to 100, one a step from the first step on.
		return set.reader(src.frames(frameDur, 101*frameDur)), nil
	}}}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "fake://0")
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	got, inHub := 0, 0
	for k := 1; k <= 100; k++ {
		stepTo(t, set, time.Duration(k)*frameDur)
		got += len(drain(sub))
		if got == k {
			inHub++
		}
	}
	stop()
	assert.Equal(t, 100, inHub, "steps after which the hub had that step's frame")
	assert.Equal(t, []int{0}, ev.actives())
}

// TestStepToWaitsForAReadyRead holds every Read 2 ms after it has returned
// and before it leaves inFlight, where a Read counts as blocked in the
// test's code. The reader is not timed: its 50 frames are there whenever Run
// asks, so nothing but the Reads themselves shows that they are still to
// come. After one stepTo, with the time where it was, all of them are in the
// hub.
func TestStepToWaitsForAReadyRead(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft, beforeAck: func() { time.Sleep(slowGoroutine) }}
	steps := source{marker: 0, gop: idxGOP}.frames(0, 2*time.Second)
	m := byURL{"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
		if n > 0 {
			return nil, errors.New("reopened")
		}
		return newFakeReader(videoOnly, ingest.Spec{}, steps, false), nil
	}}}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "fake://0")
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	stepTo(t, set, 0)
	require.Len(t, drain(sub), len(steps), "every frame the reader had ready is in the hub")
	assert.Zero(t, ft.elapsed(), "the time did not move")
	stop()
	assert.Equal(t, []int{0}, ev.actives())
}

// TestStepToWaitsForOpen holds every Open 2 ms after the attempt's goroutine
// has started and before it calls the test's opener: each of the input's
// opens reads the time of the step that made its retry due.
func TestStepToWaitsForOpen(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft, beforeOpen: func() { time.Sleep(slowGoroutine) }}
	var mu sync.Mutex
	var opens []time.Duration
	m := byURL{"fake://0": {next: func(int, context.Context) (ingest.Reader, error) {
		mu.Lock()
		opens = append(opens, ft.elapsed())
		mu.Unlock()
		return nil, errors.New("down")
	}}}
	opt := multiOptions(ft, m, ev, "fake://0")
	opt.Layout = videoOnly
	opt.RetryInterval = time.Second // backoffs of 0.5 s, then 1 s
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	// The open at start-up and 10 retries: each retry is due at the open
	// before plus its backoff, and the step that makes it due is the first
	// at or after that time.
	want := []time.Duration{0}
	for n := 1; n <= 10; n++ {
		backoff := time.Second
		if n == 1 {
			backoff = firstRetry
		}
		due := want[n-1] + backoff
		want = append(want, (due+frameDur-1)/frameDur*frameDur)
	}
	stepTo(t, set, want[10])
	stop()
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, want, opens)
}
