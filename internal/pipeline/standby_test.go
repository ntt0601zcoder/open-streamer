package pipeline

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// A file input above the active one is a standby input: a fail-back probe.
// A VOD file always loops, and reports each loop as a discontinuity
// (ingest.ErrLoop). These tests hold the clock and the loops of such an
// input (a clip with a key every second and 1000 bytes a frame) under a live
// backup.

// loopErr is what a looping file input's Read returns at each loop.
var loopErr = ingest.ErrLoop

// clipPad pads each frame of the clip to about 1000 bytes: 200 kbit/s at
// 25 fps.
var clipPad = make([]byte, 1000)

// loopFile is the steps of a file input that plays clip passes times in a
// loop, as a VOD reader returns them: each pass from the clip's first DTS
// again, with loopErr between two passes.
func loopFile(clip []step, passes int) []step {
	var out []step
	for i := range passes {
		if i > 0 {
			out = append(out, step{err: loopErr})
		}
		out = append(out, clip...)
	}
	return out
}

// fileAboveLive runs input 0, a paced file whose Reads return steps and
// whose clip has its keys at whole seconds, and input 1, a live source, with
// FailbackHold hold (0: the default, 10 s). Input 0 is missing at the start
// (its first open fails), so input 1 becomes active at 0 s, and input 0
// reopens at 0.5 s as a probe. gates, when set, are the file reader's. at
// records the fake time of each activation of input 0.
func fileAboveLive(t *testing.T, steps []step, gates map[int]chan struct{}, hold time.Duration) (
	set *timedSet, p *Pipeline, ev *events, at *[]time.Duration,
) {
	t.Helper()
	ft := newFakeTime()
	ev = newEvents()
	set = &timedSet{ft: ft}
	m := byURL{
		"vod://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n == 0 {
				return nil, errors.New("no such file")
			}
			r := newFakeReader(videoOnly, ingest.Spec{Pace: true}, steps, false)
			r.gates = gates
			return r, nil
		}},
		"live://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 1, gop: 25}.frames(0, time.Minute)), nil
		}},
	}
	opt := multiOptions(ft, m, ev, "vod://0", "live://1")
	opt.Layout = videoOnly
	opt.FailbackHold = hold
	at = new([]time.Duration)
	opt.OnEvent = func(e Event) {
		if e.Kind == EventActive && e.Input == 0 {
			*at = append(*at, ft.elapsed()) // the Run goroutine; read after stepTo
		}
		ev.on(e)
	}
	p = set.build(hub.New(hub.Options{}), opt)
	startRun(t, p)
	waitActive(t, ev, 1)
	return set, p, ev, at
}

// clip is the file of these tests: 25 fps, a key every second, from DTS 0,
// over span.
func clip(span time.Duration) []step {
	return source{marker: 0, gop: 25, pad: clipPad}.frames(0, span)
}

// readByNow is how many frames a paced probe that opened at 0.5 s has read
// at elapsed: frame 0 at 0.5 s, the next one with it, a frame ahead, and one
// more each frame duration, loops included.
func readByNow(elapsed time.Duration) int {
	return int((elapsed-500*time.Millisecond)/frameDur) + 2
}

// TestFailbackToShortLoopingFile: input 0 plays a 4 s clip in a loop. A
// loop is no stall, so the hold that started with its first frame at 0.5 s
// runs on across its loops, and input 0 takes over at its first key after
// 10.5 s, with the reason failback: its keys come every second, so by
// 11.5 s.
func TestFailbackToShortLoopingFile(t *testing.T) {
	set, p, ev, at := fileAboveLive(t, loopFile(clip(4*time.Second), 20), nil, 0)

	stepTo(t, set, 10*time.Second)
	require.Equal(t, 1, p.Stats().Active, "no fail-back before the hold of 10 s")
	stepTo(t, set, 13*time.Second)
	require.Equal(t, 0, p.Stats().Active, "input 0 took over")
	require.Equal(t, []int{1, 0}, ev.actives())
	require.Len(t, *at, 1)
	assert.GreaterOrEqual(t, (*at)[0], 10500*time.Millisecond-frameDur, "the fail-back waits out the hold")
	assert.LessOrEqual(t, (*at)[0], 11500*time.Millisecond, "the fail-back is at the first key after the hold")
	ev.mu.Lock()
	defer ev.mu.Unlock()
	var sw Event
	for _, e := range ev.evs {
		if e.Kind == EventActive && e.Input == 0 {
			sw = e
		}
	}
	assert.Equal(t, ReasonFailback, sw.Reason)
	assert.Equal(t, 1, failuresOf(ev.evs, 0), "input 0 failed only at its first open: no loop stalled it")
}

// TestStandbyFileReadAtItsPace: the probe of a paced file reads its frames
// at their own pace, as the active input would, and not as fast as the file
// gives them: by each whole second its frames are the ones due by then, and
// its bitrate is the clip's, about 200 kbit/s.
func TestStandbyFileReadAtItsPace(t *testing.T) {
	set, p, _, _ := fileAboveLive(t, loopFile(clip(4*time.Second), 20), nil, 0)
	frameBits := float64(8 * (3 + len(clipPad)))

	for sec := 1; sec <= 9; sec++ {
		stepTo(t, set, time.Duration(sec)*time.Second)
		p.Sample(set.ft.Now())
		st := p.InputStats()[0]
		require.Equal(t, InputStandby, st.State, "at %d s", sec)
		assert.InDelta(t, readByNow(time.Duration(sec)*time.Second), int(st.Frames), 1, "frames read by %d s", sec)
	}
	st := p.InputStats()[0]
	assert.InDelta(t, 25*frameBits/1000, st.BitrateKbps, 25*frameBits/1000/10,
		"the standby input's bitrate is the clip's")
}

// TestStandbyClipShorterThanPaceSlack: a loop starts the pace again, however
// short the clip. The first DTS of the next pass of a 1 s clip is less than
// paceSlack below the last one, and would otherwise be due at once, and the
// whole pass with it.
func TestStandbyClipShorterThanPaceSlack(t *testing.T) {
	require.Less(t, time.Second, paceSlack)
	set, p, _, _ := fileAboveLive(t, loopFile(clip(time.Second), 40), nil, time.Hour)

	for sec := 1; sec <= 9; sec++ {
		stepTo(t, set, time.Duration(sec)*time.Second)
		assert.InDelta(t, readByNow(time.Duration(sec)*time.Second), int(p.InputStats()[0].Frames), 2, "frames read by %d s", sec)
	}
}

// failuresOf counts the EventFailed of input in among evs.
func failuresOf(evs []Event, in int) int {
	n := 0
	for _, e := range evs {
		if e.Kind == EventFailed && e.Input == in {
			n++
		}
	}
	return n
}

// TestStandbyPaceJumps: a paced probe whose timestamps jump forward does not
// wait for the jump, and one whose timestamps jump back is not read ahead to
// catch up: in both cases its pace starts again at the frame after the jump,
// one frame after the frame before it.
func TestStandbyPaceJumps(t *testing.T) {
	shift := func(steps []step, by time.Duration) []step {
		out := make([]step, len(steps))
		for i, s := range steps {
			s.f.DTS += media.FromDuration(by)
			s.f.PTS += media.FromDuration(by)
			out[i] = s
		}
		return out
	}
	// 2 s of the clip, then 2 s with the timestamps 1 h ahead, then back
	// at 0 for the rest.
	all := clip(time.Minute)
	steps := append(append(slices.Clone(all[:50]), shift(all[50:100], time.Hour)...), all...)
	set, p, ev, _ := fileAboveLive(t, steps, nil, time.Hour) // no fail-back: the probe reads on

	for sec := 1; sec <= 8; sec++ {
		stepTo(t, set, time.Duration(sec)*time.Second)
		st := p.InputStats()[0]
		require.Equal(t, InputStandby, st.State, "at %d s: the probe never stalls", sec)
		assert.InDelta(t, readByNow(time.Duration(sec)*time.Second), int(st.Frames), 1, "frames read by %d s", sec)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	assert.Equal(t, 1, failuresOf(ev.evs, 0), "input 0 failed only at its first open")
}

// TestFailbackHoldRestartsOnBreakNotLoop: a timeline break of a paced file
// that is no loop restarts the hold, as any break does.
func TestFailbackHoldRestartsOnBreakNotLoop(t *testing.T) {
	// 6 s of the clip from 0.5 s, a break at 6.5 s, then the clip: the hold
	// restarts at 6.5 s, and the fail-back is at the first key after 16.5 s,
	// not after 10.5 s.
	steps := append(append(clip(6*time.Second), step{err: ingest.ErrDiscontinuity}), clip(time.Minute)...)
	set, p, ev, at := fileAboveLive(t, steps, nil, 0)

	stepTo(t, set, 16*time.Second)
	require.Equal(t, 1, p.Stats().Active, "the break restarted the hold")
	stepTo(t, set, 18*time.Second)
	require.Equal(t, []int{1, 0}, ev.actives())
	require.Len(t, *at, 1)
	assert.GreaterOrEqual(t, (*at)[0], 16500*time.Millisecond-frameDur, "the hold ran from the break")
	assert.LessOrEqual(t, (*at)[0], 17500*time.Millisecond, "at the first key after the hold")
}

// TestStandbyPaceAfterLag: a paced probe whose reader falls behind, here a
// Read held from 2.5 s to 5.5 s, does not read ahead to catch up once it
// delivers again: its pace starts again at the frame that came late.
func TestStandbyPaceAfterLag(t *testing.T) {
	gate := make(chan struct{})
	set, p, ev, _ := fileAboveLive(t, clip(time.Minute), map[int]chan struct{}{51: gate}, time.Hour)

	stepTo(t, set, 5500*time.Millisecond)
	require.Equal(t, 51, int(p.InputStats()[0].Frames), "frames 0 to 50, read by 2.5 s")
	close(gate)
	for sec := 6; sec <= 9; sec++ {
		stepTo(t, set, time.Duration(sec)*time.Second)
		// Frame 51 at 5.5 s, the next one with it, and one more each frame
		// duration.
		want := 51 + int((time.Duration(sec)*time.Second-5500*time.Millisecond)/frameDur) + 2
		assert.InDelta(t, want, int(p.InputStats()[0].Frames), 1, "frames read by %d s", sec)
	}
	ev.mu.Lock()
	defer ev.mu.Unlock()
	assert.Equal(t, 1, failuresOf(ev.evs, 0), "input 0 failed only at its first open")
}
