package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
)

// failures returns the EventFailed events reported so far.
func (e *events) failures() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Event
	for _, ev := range e.evs {
		if ev.Kind == EventFailed {
			out = append(out, ev)
		}
	}
	return out
}

// onceOpener opens r once; a second open is a failure of the test's input.
func onceOpener(r ingest.Reader) *opener {
	return &opener{next: func(n int, _ context.Context) (ingest.Reader, error) {
		if n > 0 {
			return nil, errors.New("reopened")
		}
		return r, nil
	}}
}

// An input that delivers into its reader's hold has started. An RTMP session
// keeps its first second of frames (ingest.Holder), so Read returns nothing
// for that second, and longer when the session waits for a keyframe first:
// here the first frame comes out 1.2 s after the open, of an input whose
// timeout_sec is 1. The frames the reader holds are counted when the start
// limit is due, so the input is not failed and reopened in a loop while it
// delivers.
func TestStartLimitCountsHeldFrames(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	const out = 1200 * time.Millisecond
	src := source{marker: 0, gop: idxGOP, phase: int(out / frameDur)}
	r := set.reader(src.frames(out, 4*time.Second)).holds(frameDur, out)
	o := onceOpener(r)
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, byURL{"fake://0": o}, ev, "fake://0")
	opt.Sources = []ingest.Input{{URL: "fake://0", Timeout: time.Second}}
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	stepTo(t, set, 3*time.Second)
	stop()
	assert.Empty(t, ev.failures(), "the input delivers: it is held, not late")
	assert.Equal(t, []int{0}, ev.actives())
	assert.Equal(t, 1, o.count(), "the input was opened once")
	assert.NotEmpty(t, drain(sub))
}

// An input that goes quiet inside its reader's hold fails one stall limit
// after the last frame it delivered, as an input whose frames Read returned
// does: the hold counts as delivery, it does not excuse silence. The failure
// is a stall, since the input had started.
func TestHeldFramesStall(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	// Frames received from 40 ms to 400 ms, and none released: the session
	// never reaches the end of its hold.
	const last = 400 * time.Millisecond
	r := set.reader(nil).holds(frameDur, last+frameDur)
	r.release = time.Hour
	opt := multiOptions(ft, byURL{"fake://0": onceOpener(r)}, ev, "fake://0")
	opt.Sources = []ingest.Input{{URL: "fake://0", Timeout: time.Second}}
	opt.Layout = videoOnly
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	stepTo(t, set, last+defaultSoleStallTimeout-frameDur)
	require.Empty(t, ev.failures(), "within the stall limit of the last frame held")
	stepTo(t, set, last+defaultSoleStallTimeout)
	stop()
	fails := ev.failures()
	require.NotEmpty(t, fails)
	assert.ErrorIs(t, fails[0].Err, errStalled)
	assert.EqualError(t, fails[0].Err, "pipeline: read: no frame within the stall timeout (10s)")
	assert.False(t, fails[0].Active)
	assert.Empty(t, ev.actives(), "no frame came out")
}

// The active input's stall limit counts held frames too. An RTMP listen
// input whose publisher comes back 4.3 s after the last frame holds the new
// session's first second: its first frame comes out 5.3 s after the last
// one, past the 5 s stall limit, of an input that has been delivering for a
// second. It is not failed, and no backup takes over for a reconnect.
func TestStallLimitCountsHeldFrames(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	end := time.Second                             // the first session's last frame is the one before
	back := end - frameDur + 4300*time.Millisecond // the next session's first frame arrives
	out := back + time.Second                      // and its hold ends
	src := source{marker: 0, gop: idxGOP, phase: int(out / frameDur)}
	steps := src.frames(0, end)
	steps = append(steps, step{f: ingest.Frame{Arrival: fakeT0.Add(back)}, err: ingest.ErrDiscontinuity})
	steps = append(steps, src.frames(out, out+3*time.Second)...)
	r := set.reader(steps).holds(back, out)
	backup := &opener{next: func(int, context.Context) (ingest.Reader, error) {
		// Its first frame comes after input 0's, which is active first.
		return set.reader(source{marker: 1, gop: idxGOP}.frames(10*frameDur, time.Minute)), nil
	}}
	opt := multiOptions(ft, byURL{"fake://0": onceOpener(r), "fake://1": backup}, ev, "fake://0", "fake://1")
	opt.Layout = videoOnly
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	stepTo(t, set, out+2*time.Second)
	stop()
	assert.Empty(t, ev.failures(), "the input came back inside its stall limit")
	assert.Equal(t, []int{0}, ev.actives(), "the backup did not take over")
	assert.Zero(t, p.Stats().Switches)
}

// A probe is judged the same way: a pull input above the active one that
// comes back inside a hold is not failed by its start limit, and when its
// source reconnects later, inside a hold again, not by its stall limit. It
// fails back once it has read for the fail-back hold.
func TestProbeLimitsCountHeldFrames(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	up := 3 * time.Second                           // input 0 opens at its first retry after this
	first := 5 * time.Second                        // its first frame comes out; held since it opened
	gone := 6 * time.Second                         // its source leaves
	back := gone - frameDur + 4300*time.Millisecond // and is back, held for a second
	again := back + time.Second
	src := source{marker: 0, gop: idxGOP}
	steps := src.frames(first, gone)
	steps = append(steps, step{f: ingest.Frame{Arrival: fakeT0.Add(back)}, err: ingest.ErrDiscontinuity})
	steps = append(steps, src.frames(again, time.Minute)...)
	var opened time.Duration
	m := byURL{
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if ft.elapsed() < up {
				return nil, errors.New("down")
			}
			if opened != 0 {
				return nil, errors.New("reopened")
			}
			opened = ft.elapsed()
			r := set.reader(steps).holds(opened+frameDur, first)
			for d := back; d < again; d += frameDur {
				r.held = append(r.held, d)
			}
			r.release = again
			// Between the two holds the reader holds nothing.
			r.gaps = [][2]time.Duration{{first, back}}
			return r, nil
		}},
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Sources = []ingest.Input{{URL: "fake://0", Timeout: time.Second}, {URL: "fake://1"}}
	opt.Layout = videoOnly
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	waitActive(t, ev, 1)
	stepTo(t, set, again+defaultFailbackHold+2*time.Second)
	stop()
	require.NotZero(t, opened)
	require.Less(t, opened+time.Second, first, "the first frame comes out after the start limit")
	for _, f := range ev.failures() {
		assert.Contains(t, f.Err.Error(), "down", "input 0 failed only while it was down")
	}
	assert.Equal(t, []int{1, 0}, ev.actives(), "the probe failed back")
}

// An input that goes quiet inside its reader's hold before its start limit
// fails one stall limit after its last held frame, not at its start limit:
// an RTMP session that delivers half a second and hangs is judged as one
// whose frames Read returned. The error names the stall limit, the one that
// ran out.
func TestHeldFramesStallBeforeTheStartLimit(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	const last = 500 * time.Millisecond
	r := set.reader(nil).holds(frameDur, last+frameDur)
	r.release = time.Hour
	opt := multiOptions(ft, byURL{"fake://0": onceOpener(r)}, ev, "fake://0")
	opt.StartTimeout, opt.StallTimeout = 10*time.Second, 4*time.Second
	opt.Layout = videoOnly
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	stepTo(t, set, last+4*time.Second-frameDur)
	require.Empty(t, ev.failures(), "within the stall limit of the last frame held")
	stepTo(t, set, last+4*time.Second)
	stop()
	fails := ev.failures()
	require.NotEmpty(t, fails, "failed one stall limit after the last held frame, before the start limit")
	assert.EqualError(t, fails[0].Err, "pipeline: read: no frame within the stall timeout (4s)")
}

// An input whose reader never holds a frame is judged by its start limit as
// before, and the error names the start limit: polling its hold at stall
// intervals does not fail it early.
func TestHolderWithoutFramesFailsAtTheStartLimit(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	r := set.reader(nil)
	r.release = time.Hour
	opt := multiOptions(ft, byURL{"fake://0": onceOpener(r)}, ev, "fake://0")
	opt.StartTimeout, opt.StallTimeout = 10*time.Second, 4*time.Second
	opt.Layout = videoOnly
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	stepTo(t, set, 10*time.Second-frameDur)
	require.Empty(t, ev.failures(), "inside the start limit")
	stepTo(t, set, 10*time.Second)
	stop()
	fails := ev.failures()
	require.NotEmpty(t, fails)
	assert.ErrorIs(t, fails[0].Err, errNoStart)
	assert.EqualError(t, fails[0].Err, "pipeline: start: no frame within the start timeout (10s)")
}
