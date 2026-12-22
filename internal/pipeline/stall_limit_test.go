package pipeline

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
)

// The stall limits: 5 s while another input can take over, 10 s for a
// stream with one input.

// pauseAt is when the sources of these tests go silent: their last frame
// arrives one frame before.
const pauseAt = 20 * time.Second

// paused is source 0's frames up to 3 minutes; those made from pauseAt on
// arrive at the end of the pause at once, as a TCP source catches up.
func paused(pause time.Duration) []step {
	steps := source{marker: 0, gop: idxGOP}.frames(0, 3*time.Minute)
	from, to := fakeT0.Add(pauseAt), fakeT0.Add(pauseAt+pause)
	for i, s := range steps {
		if at := s.f.Arrival; !at.Before(from) && at.Before(to) {
			steps[i].f.Arrival = to
		}
	}
	return steps
}

// pausedInput reads paused(pause) on its first open, and live frames on the
// next ones.
func pausedInput(set *timedSet, pause time.Duration) *opener {
	return &opener{next: func(n int, _ context.Context) (ingest.Reader, error) {
		if n == 0 {
			return set.reader(paused(pause)), nil
		}
		return set.reader(source{marker: 0, gop: idxGOP}.frames(set.ft.elapsed(), 3*time.Minute)), nil
	}}
}

// A source that pauses fails when its silence reaches the limit, and not
// before: 5 s with a backup, which then takes over, and 10 s alone. Alone,
// and under the limit, the stream goes on in its epoch with every frame.
func TestStallLimitByInputs(t *testing.T) {
	assert.Equal(t, 5*time.Second, defaultStallTimeout)
	assert.Equal(t, 10*time.Second, defaultSoleStallTimeout)
	for _, tc := range []struct {
		pause  time.Duration
		backup bool
		fails  bool
	}{
		{pause: 4 * time.Second, backup: true},
		{pause: 6 * time.Second, backup: true, fails: true},
		{pause: 9 * time.Second, backup: true, fails: true},
		{pause: 6 * time.Second},
		{pause: 9 * time.Second},
		{pause: 12 * time.Second, fails: true},
	} {
		t.Run(fmt.Sprintf("%v, backup %v", tc.pause, tc.backup), func(t *testing.T) {
			ft, ev := newFakeTime(), newEvents()
			set := &timedSet{ft: ft}
			m := byURL{"fake://0": pausedInput(set, tc.pause), "fake://1": standbyLive(set, 1)}
			urls, limit := []string{"fake://0"}, defaultSoleStallTimeout
			if tc.backup {
				urls, limit = append(urls, "fake://1"), defaultStallTimeout
			}
			_, sub, stop := pinRig(t, set, ev, m, urls...)

			last := pauseAt - frameDur // the last frame's arrival
			stepTo(t, set, last+min(limit, tc.pause)-frameDur)
			require.Empty(t, ev.failures(), "inside the limit")
			stepTo(t, set, pauseAt+tc.pause+time.Second)
			stop()
			ds := drain(sub)
			if !tc.fails {
				assert.Empty(t, ev.failures())
				assert.Equal(t, []int{0}, ev.actives())
				assert.Len(t, epochsOf(ds), 1)
				assert.Len(t, ds, int((pauseAt+tc.pause+time.Second)/frameDur)+1, "every frame, the late ones too")
				return
			}
			fails := ev.failures()
			require.NotEmpty(t, fails)
			require.ErrorIs(t, fails[0].Err, errStalled)
			assert.Contains(t, fails[0].Err.Error(), "("+limit.String()+")")
			assert.True(t, fails[0].Active)
			if tc.backup {
				assert.Equal(t, []int{0, 1}, ev.actives())
			} else {
				assert.Equal(t, []int{0, 0}, ev.actives(), "reopened")
			}
		})
	}
}

// StallTimeout alone sets both limits; SoleStallTimeout sets the one of a
// stream with one input.
func TestStallLimitOptions(t *testing.T) {
	for _, tc := range []struct{ stall, sole, wantStall, wantSole time.Duration }{
		{0, 0, defaultStallTimeout, defaultSoleStallTimeout},
		{time.Second, 0, time.Second, time.Second},
		{0, time.Second, defaultStallTimeout, time.Second},
		{time.Second, time.Minute, time.Second, time.Minute},
	} {
		p := New(hub.New(hub.Options{}), Options{Inputs: []string{"a"}, StallTimeout: tc.stall, SoleStallTimeout: tc.sole})
		assert.Equal(t, tc.wantSole, p.stallLimit())
		p = New(hub.New(hub.Options{}), Options{Inputs: []string{"a", "b"}, StallTimeout: tc.stall, SoleStallTimeout: tc.sole})
		assert.Equal(t, tc.wantStall, p.stallLimit())
	}
}

// An edit that adds the first backup, or takes the last one away, moves the
// limit of the active input, counted from its last frame.
func TestStallLimitFollowsEdit(t *testing.T) {
	last := pauseAt - frameDur
	rig := func(t *testing.T, urls ...string) (*timedSet, *events, *Pipeline, func()) {
		ft, ev := newFakeTime(), newEvents()
		set := &timedSet{ft: ft}
		m := byURL{"fake://0": pausedInput(set, time.Minute), "fake://1": &opener{next: func(int, context.Context) (ingest.Reader, error) {
			if set.ft.elapsed() < pauseAt {
				return nil, errors.New("down")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(set.ft.elapsed(), 3*time.Minute)), nil
		}}}
		p, _, stop := pinRig(t, set, ev, m, urls...)
		stepTo(t, set, pauseAt)
		require.Equal(t, 0, p.Stats().Active)
		return set, ev, p, stop
	}
	stalls := func(ev *events) (n int) {
		for _, e := range ev.failures() {
			if errors.Is(e.Err, errStalled) {
				n++
			}
		}
		return n
	}
	t.Run("a backup added inside its limit", func(t *testing.T) {
		set, ev, p, stop := rig(t, "fake://0")
		stepTo(t, set, last+2*time.Second)
		require.NoError(t, p.SetInputs(t.Context(), []string{"fake://0", "fake://1"}))
		stepTo(t, set, last+defaultStallTimeout-frameDur)
		require.Zero(t, stalls(ev))
		stepTo(t, set, last+defaultStallTimeout+frameDur)
		stop()
		assert.Equal(t, 1, stalls(ev))
		assert.Equal(t, []int{0, 1}, ev.actives())
	})
	t.Run("a backup added past its limit", func(t *testing.T) {
		set, ev, p, stop := rig(t, "fake://0")
		stepTo(t, set, last+7*time.Second)
		require.Zero(t, stalls(ev))
		require.NoError(t, p.SetInputs(t.Context(), []string{"fake://0", "fake://1"}))
		stepTo(t, set, last+7*time.Second+2*frameDur)
		stop()
		assert.Equal(t, 1, stalls(ev), "it takes over at once")
		assert.Equal(t, []int{0, 1}, ev.actives())
	})
	t.Run("the backup taken away", func(t *testing.T) {
		set, ev, p, stop := rig(t, "fake://0", "fake://1")
		stepTo(t, set, last+2*time.Second)
		require.NoError(t, p.SetInputs(t.Context(), []string{"fake://0"}))
		stepTo(t, set, last+defaultSoleStallTimeout-frameDur)
		require.Zero(t, stalls(ev))
		stepTo(t, set, last+defaultSoleStallTimeout)
		stop()
		assert.Equal(t, 1, stalls(ev))
	})
}

// A probe that an edit leaves as the only input is judged by the limit of a
// stream with one input, before it delivers as the active input too.
func TestStallLimitOfProbeLeftAlone(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	var up atomic.Bool
	m := byURL{
		"fake://0": &opener{next: func(int, context.Context) (ingest.Reader, error) {
			if !up.Load() {
				return nil, errors.New("down")
			}
			return set.reader(paused(8 * time.Second)[int((pauseAt-2*time.Second)/frameDur):]), nil
		}},
		"fake://1": liveInput(set, 1),
	}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")
	stepTo(t, set, 5*time.Second)
	require.Equal(t, 1, p.Stats().Active)
	up.Store(true)
	stepTo(t, set, pauseAt-frameDur) // input 0 is a probe, and goes silent
	n := len(ev.failures())
	require.Equal(t, 1, p.Stats().Active)
	require.NoError(t, p.SetInputs(t.Context(), []string{"fake://0"}))
	stepTo(t, set, pauseAt+8*time.Second+time.Second)
	stop()
	assert.Len(t, ev.failures(), n, "silent for 8 s, alone")
	assert.Equal(t, []int{1, 0}, ev.actives())
}

// An edit that adds the first other input gives each open reader the limit of
// a stream with several. A listener that was the only input, and is now below
// the active one, is reported opening once it is quiet for that limit.
func TestStallLimitOfListenerFollowsEdit(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{
		"fake://0":    liveInput(set, 0),
		"passive://1": onceOpener(set.reader(source{marker: 1, gop: idxGOP}.frames(0, 15*time.Second))),
	}
	p, _, stop := pinRig(t, set, ev, m, "passive://1")
	sampleAt := func(at time.Duration) []InputState {
		t.Helper()
		stepTo(t, set, at)
		p.Sample(ft.Now())
		return statesOf(p.InputStats())
	}
	stepTo(t, set, 2*time.Second)
	require.NoError(t, p.SetInputs(t.Context(), []string{"fake://0", "passive://1"}))
	assert.Equal(t, []InputState{InputActive, InputStandby}, sampleAt(14*time.Second), "input 0 took over")
	assert.Equal(t, []InputState{InputActive, InputStandby}, sampleAt(15*time.Second), "its last frame")
	assert.Equal(t, []InputState{InputActive, InputStandby}, sampleAt(15*time.Second+defaultStallTimeout))
	got := sampleAt(15*time.Second + defaultStallTimeout + frameDur)
	stop()
	assert.Equal(t, []InputState{InputActive, InputOpening}, got)
	assert.Equal(t, []int{0, 0}, ev.actives())
}

// The limit of a listener that was a probe follows the edits made while it is
// active too: once it failed and probes again, a gap over the limit of a
// stream with several inputs restarts its hold.
func TestStallLimitOfProbeAfterEdits(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	src := source{marker: 0, gop: idxGOP}
	var steps []step
	for _, sent := range [][2]time.Duration{{2 * time.Second, 8 * time.Second}, {15 * time.Second, 18 * time.Second}, {25 * time.Second, time.Minute}} {
		steps = append(steps, src.frames(sent[0], sent[1])...)
	}
	m := byURL{"passive://0": onceOpener(set.reader(steps)), "fake://1": liveInput(set, 1)}
	both := []string{"passive://0", "fake://1"}
	p, _, stop := pinRig(t, set, ev, m, both...)

	stepTo(t, set, 3*time.Second)
	require.Equal(t, 1, p.Stats().Active, "input 0 probes")
	require.NoError(t, p.SetInputs(t.Context(), both[:1]))
	stepTo(t, set, 5*time.Second)
	require.Equal(t, 0, p.Stats().Active)
	require.NoError(t, p.SetInputs(t.Context(), both))
	stepTo(t, set, 14*time.Second)
	require.Equal(t, 1, p.Stats().Active, "input 0 was silent for 5 s")
	stepTo(t, set, 25*time.Second+defaultFailbackHold-frameDur)
	require.Equal(t, 1, p.Stats().Active, "the gap of 7 s restarted the hold")
	stepTo(t, set, 25*time.Second+defaultFailbackHold+2*time.Second)
	stop()
	assert.Equal(t, []int{1, 0, 1, 0}, ev.actives())
}
