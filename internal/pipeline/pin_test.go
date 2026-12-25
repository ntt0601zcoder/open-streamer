package pipeline

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// activate calls p.Activate, which must not fail, and returns already.
func activate(t *testing.T, p *Pipeline, in int) bool {
	t.Helper()
	already, err := p.Activate(timeout(t), in)
	require.NoError(t, err)
	return already
}

// activeEvents returns the EventActive events, in order.
func (e *events) activeEvents() []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Event
	for _, ev := range e.evs {
		if ev.Kind == EventActive {
			out = append(out, ev)
		}
	}
	return out
}

// downInput is an input whose every open fails with err.
func downInput(err error) *opener {
	return &opener{next: func(int, context.Context) (ingest.Reader, error) { return nil, err }}
}

// noKeys is a source whose frames are never keys within a test.
var noKeys = source{marker: 1, gop: 1 << 16, phase: 1 << 15}

// checkSwitch checks the hub after one switch from marker from to marker
// to at source index at: two epochs, the second starting with the key at,
// every frame of each from its input, the second's indexes consecutive.
func checkSwitch(t *testing.T, ds []hub.Delivery, from, to byte, at int) {
	t.Helper()
	assert.Nil(t, conform.CheckFrames(frames(ds), conform.FrameOptions{}))
	epochs := byEpoch(ds)
	require.Len(t, epochs, 2, "the switch is one epoch")
	for _, f := range epochs[0] {
		require.Equal(t, from, f.Data[0][0], "the first epoch is the old input's")
	}
	second := epochs[1]
	require.NotEmpty(t, second)
	assert.True(t, second[0].Key, "the new epoch starts with a key")
	assert.Equal(t, at, frameIdx(second[0]), "the switch is at the key")
	for i, f := range second {
		require.Equal(t, to, f.Data[0][0], "the new epoch is the new input's")
		require.Equal(t, at+i, frameIdx(f), "no frame lost or repeated")
	}
}

// checkOneInput checks that the hub has one epoch of marker's frames, with
// consecutive indexes: the active input played on without a gap.
func checkOneInput(t *testing.T, ds []hub.Delivery, marker byte) {
	t.Helper()
	epochs := byEpoch(ds)
	require.Len(t, epochs, 1, "no switch")
	for i, f := range epochs[0] {
		require.Equal(t, marker, f.Data[0][0])
		require.Equal(t, frameIdx(epochs[0][0])+i, frameIdx(f), "no gap")
	}
}

// pinRig builds a video-only pipeline of the inputs of m by priority urls,
// with passive URLs ("passive…") parsed as such, and runs it.
func pinRig(t *testing.T, set *timedSet, ev *events, m byURL, urls ...string) (*Pipeline, *hub.Sub, func()) {
	t.Helper()
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(set.ft, m, ev, urls...)
	opt.Parse = passiveParse
	opt.Layout = videoOnly
	p := set.build(h, opt)
	return p, sub, startRun(t, p)
}

func TestActivateLowerInput(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{"fake://0": liveInput(set, 0), "fake://1": standbyLive(set, 1)}
	p, sub, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")

	waitActive(t, ev, 0)
	stepTo(t, set, 2*time.Second)
	assert.False(t, activate(t, p, 1))
	assert.Equal(t, 1, p.Pinned())
	// Input 1 reopens at 2 s, at index 50: its next key is index 60, at 2.4 s.
	stepTo(t, set, 2*time.Second+DefaultStallTimeout)
	require.Equal(t, 1, p.Stats().Active)
	evs := ev.activeEvents()
	require.Len(t, evs, 2)
	assert.Equal(t, Event{Kind: EventActive, Input: 1, Switched: true, Previous: 0, Reason: ReasonManual}, evs[1])
	assert.Equal(t, 1, p.Pinned())

	// Input 0 stays healthy, but it is never probed: no fail-back.
	stepTo(t, set, 2400*time.Millisecond+defaultFailbackHold+time.Second)
	assert.Equal(t, 1, p.Stats().Active, "no fail-back while pinned")
	assert.Equal(t, 1, p.Pinned())
	assert.Equal(t, 1, m["fake://0"].count(), "input 0 is not reopened")
	assert.True(t, m["fake://0"].allClosed(), "no attempt of input 0 is open")
	stop()
	assert.Equal(t, []int{0, 1}, ev.actives())
	checkSwitch(t, drain(sub), 0, 1, 60)
}

// probeAbove is input 0 down until 3 s, reopened at 3.5 s and delivering
// from 5 s (its key at 6 s, index 150), and input 1 active from 0 s.
func probeAbove(t *testing.T) (*timedSet, *events, *Pipeline, *hub.Sub, func()) {
	t.Helper()
	set, ev, p, sub, _, stop := probeAboveM(t)
	return set, ev, p, sub, stop
}

// probeAboveM is probeAbove, with its inputs.
func probeAboveM(t *testing.T) (*timedSet, *events, *Pipeline, *hub.Sub, byURL, func()) {
	t.Helper()
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{
		"fake://0": {next: func(int, context.Context) (ingest.Reader, error) {
			if ft.elapsed() < 3*time.Second {
				return nil, errors.New("down")
			}
			return set.reader(source{marker: 0, gop: idxGOP}.frames(5*time.Second, time.Minute)), nil
		}},
		"fake://1": onceOpener(set.reader(source{marker: 1, gop: idxGOP}.frames(0, time.Minute))),
	}
	p, sub, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")
	waitActive(t, ev, 1)
	return set, ev, p, sub, m, stop
}

func TestActivateHigherProbeSkipsHold(t *testing.T) {
	set, ev, p, sub, stop := probeAbove(t)
	stepTo(t, set, 5500*time.Millisecond)
	assert.False(t, activate(t, p, 0))
	stepTo(t, set, 6*time.Second-frameDur)
	assert.Equal(t, 1, p.Stats().Active)
	stepTo(t, set, 6*time.Second)
	assert.Equal(t, 0, p.Stats().Active, "at the probe's first key, long before FailbackHold")
	evs := ev.activeEvents()
	require.Len(t, evs, 2)
	assert.Equal(t, Event{Kind: EventActive, Input: 0, Switched: true, Previous: 1, Reason: ReasonManual}, evs[1])
	assert.Equal(t, -1, p.Pinned(), "input 0 active: nothing ranks above it")
	stop()
	checkFailback(t, drain(sub), 1, 150)
}

func TestActivateZeroClearsPin(t *testing.T) {
	set, _, p, _, stop := probeAbove(t)
	stepTo(t, set, 5500*time.Millisecond)
	assert.False(t, activate(t, p, 0))
	assert.Equal(t, 0, p.Pinned(), "pinned until it is active")
	stepTo(t, set, 6200*time.Millisecond)
	require.Equal(t, 0, p.Stats().Active)
	assert.Equal(t, -1, p.Pinned())
	assert.True(t, activate(t, p, 0))
	assert.Equal(t, -1, p.Pinned())
	stop()
}

func TestActivateActiveIsNoop(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{"fake://0": downInput(errors.New("down")), "fake://1": liveInput(set, 1)}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")

	waitActive(t, ev, 1)
	stepTo(t, set, 2*time.Second)
	opens, n := m["fake://0"].count(), len(ev.kinds())
	require.Equal(t, 3, opens, "input 0 is probed: opens at 0, 0.5 and 1.5 s")
	assert.True(t, activate(t, p, 1))
	assert.Equal(t, 1, p.Pinned())
	stepTo(t, set, 20*time.Second)
	assert.Len(t, ev.kinds(), n, "no event")
	assert.Equal(t, opens, m["fake://0"].count(), "the input above the pinned one is not probed")
	stop()
}

func TestActivatePinnedFailsResumesFailover(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	down, dropped := errors.New("down"), errors.New("dropped")
	src := func(marker byte) source { return source{marker: marker, gop: idxGOP} }
	never := func() (ingest.Reader, error) { return newFakeReader(videoOnly, ingest.Spec{}, nil, false), nil }
	m := byURL{
		// Live; stopped when input 1 takes over; then live from 3 s to 16 s;
		// then live.
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n == 1 {
				return set.reader(append(src(0).frames(ft.elapsed(), 16*time.Second), failAt(16*time.Second, dropped))), nil
			}
			return set.reader(src(0).frames(ft.elapsed(), 3*time.Minute)), nil
		}},
		// Never at start-up; pinned at 1 s and live until 3 s; down once;
		// then live.
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			switch n {
			case 0:
				return never()
			case 1:
				return set.reader(append(src(1).frames(ft.elapsed(), 3*time.Second), failAt(3*time.Second, dropped))), nil
			case 2:
				return nil, down
			}
			return set.reader(src(1).frames(ft.elapsed(), 3*time.Minute)), nil
		}},
		"fake://2": standbyLive(set, 2),
	}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1", "fake://2")

	waitActive(t, ev, 0)
	stepTo(t, set, time.Second)
	assert.False(t, activate(t, p, 1))
	stepTo(t, set, 2*time.Second)
	require.Equal(t, 1, p.Stats().Active)
	require.Equal(t, 1, p.Pinned())

	// Input 1 fails at 3 s: the pin clears and input 0 takes over.
	stepTo(t, set, 3*time.Second)
	assert.Equal(t, 0, p.Stats().Active)
	assert.Equal(t, -1, p.Pinned())

	// Input 0 fails at 16 s; input 1 fails its try, input 2 takes over. Then
	// inputs 0 and 1 are healthy probes from 16.5 s and 17 s: the fail-back
	// goes to input 0, the highest, at its key at 27.6 s.
	stepTo(t, set, 29*time.Second)
	stop()
	got := ev.activeEvents()
	want := []Event{
		{Kind: EventActive, Input: 0},
		{Kind: EventActive, Input: 1, Switched: true, Previous: 0, Reason: ReasonManual},
		{Kind: EventActive, Input: 0, Switched: true, Previous: 1, Reason: ReasonFailover},
		{Kind: EventActive, Input: 2, Switched: true, Previous: 0, Reason: ReasonFailover},
		{Kind: EventActive, Input: 0, Switched: true, Previous: 2, Reason: ReasonFailback},
	}
	assert.Equal(t, want, got)
}

// Review Focus 1: a manual switch to a pull input that never delivers.
func TestActivateDeadInputKeepsActive(t *testing.T) {
	refused := errors.New("refused")
	for _, tc := range []struct {
		name string
		open func(set *timedSet) *opener
		want string
	}{
		{"open fails", func(*timedSet) *opener { return downInput(refused) }, "pipeline: open: refused"},
		{"open hangs", func(set *timedSet) *opener { return (&ctxOpener{}).opener(set) }, "pipeline: start: no frame within the start timeout (10s)"},
		{"no frame", func(*timedSet) *opener { return hangInput() }, "pipeline: start: no frame within the start timeout (10s)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ft, ev := newFakeTime(), newEvents()
			set := &timedSet{ft: ft}
			m := byURL{"fake://0": liveInput(set, 0), "fake://1": tc.open(set)}
			p, sub, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")

			waitActive(t, ev, 0)
			stepTo(t, set, time.Second)
			before, opens := len(ev.failuresOf(1)), m["fake://1"].count()
			assert.False(t, activate(t, p, 1))
			if tc.name != "open fails" {
				// Its own start limit, from its open at 1 s.
				stepTo(t, set, 11*time.Second-frameDur)
				assert.Len(t, ev.failuresOf(1), before, "no failure before the start limit")
				assert.Equal(t, 1, p.Pinned())
				stepTo(t, set, 11*time.Second)
			} else {
				stepTo(t, set, time.Second)
			}
			f := ev.failuresOf(1)
			require.Len(t, f, before+1)
			require.EqualError(t, f[before].Err, tc.want)
			assert.False(t, f[before].Active)
			assert.Equal(t, -1, p.Pinned())
			assert.Equal(t, InputIdle, p.InputStats()[1].State, "below the active input it is not retried")
			assert.Equal(t, opens+1, m["fake://1"].count())

			stepTo(t, set, 20*time.Second)
			assert.Equal(t, opens+1, m["fake://1"].count(), "not reopened below the active input")
			assert.Equal(t, InputIdle, p.InputStats()[1].State)
			assert.Equal(t, 0, p.Stats().Active)
			stop()
			assert.Equal(t, []int{0}, ev.actives(), "no activation")
			checkOneInput(t, drain(sub), 0)
		})
	}
}

// Review Focus 1: a manual switch to a listener without a publisher.
func TestActivatePassiveNoPublisherClears(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{"fake://0": liveInput(set, 0), "passive://1": hangInput()}
	p, sub, stop := pinRig(t, set, ev, m, "fake://0", "passive://1")

	waitActive(t, ev, 0)
	stepTo(t, set, time.Second)
	assert.False(t, activate(t, p, 1))
	// Past the start limit a pull input would have: a listener below the
	// active input has none.
	stepTo(t, set, 11*time.Second+frameDur)
	assert.Equal(t, 1, p.Pinned())
	assert.Empty(t, ev.failuresOf(1))
	stepTo(t, set, 16*time.Second-frameDur)
	assert.Equal(t, 1, p.Pinned())
	assert.Empty(t, ev.failuresOf(1))
	assert.Equal(t, 1, m["passive://1"].count(), "the listener is never restarted")
	r := m["passive://1"].reader(0)
	assert.False(t, r.isClosed())

	// The switch deadline: 10 s + 5 s from the request.
	stepTo(t, set, 16*time.Second)
	f := ev.failuresOf(1)
	require.Len(t, f, 1)
	require.EqualError(t, f[0].Err, "pipeline: switch: no key frame within 15s")
	assert.Equal(t, -1, p.Pinned())
	assert.Equal(t, 0, p.Stats().Active)
	assert.Equal(t, InputOpening, p.InputStats()[1].State, "still listening")
	assert.False(t, r.isClosed())
	assert.Equal(t, 1, m["passive://1"].count())
	stop()
	assert.Equal(t, []int{0}, ev.actives())
	checkOneInput(t, drain(sub), 0)
}

func TestActivatePinNoKeyClears(t *testing.T) {
	for _, passive := range []bool{false, true} {
		name := map[bool]string{false: "pull", true: "passive"}[passive]
		t.Run(name, func(t *testing.T) {
			ft, ev := newFakeTime(), newEvents()
			set := &timedSet{ft: ft}
			url := "fake://1"
			m := byURL{"fake://0": liveInput(set, 0)}
			if passive {
				url = "passive://1"
				m[url] = onceOpener(set.reader(noKeys.frames(500*time.Millisecond, time.Minute)))
			} else {
				m[url] = standby(videoOnly, func(int) (ingest.Reader, error) {
					return set.reader(noKeys.frames(ft.elapsed(), time.Minute)), nil
				})
			}
			p, sub, stop := pinRig(t, set, ev, m, "fake://0", url)

			waitActive(t, ev, 0)
			stepTo(t, set, time.Second)
			opens := m[url].count()
			assert.False(t, activate(t, p, 1))
			stepTo(t, set, 16*time.Second-frameDur)
			assert.Empty(t, ev.failuresOf(1))
			assert.Equal(t, 1, p.Pinned())
			assert.Equal(t, InputStandby, p.InputStats()[1].State, "delivering, waiting for its key")
			stepTo(t, set, 16*time.Second)
			f := ev.failuresOf(1)
			require.Len(t, f, 1)
			require.EqualError(t, f[0].Err, "pipeline: switch: no key frame within 15s")
			assert.Equal(t, -1, p.Pinned())
			if passive {
				stepTo(t, set, 16200*time.Millisecond)
				assert.Equal(t, InputStandby, p.InputStats()[1].State, "listening, its frames flow")
				assert.Equal(t, opens, m[url].count())
			} else {
				assert.Equal(t, InputIdle, p.InputStats()[1].State, "below the active input it is not retried")
				stepTo(t, set, 20*time.Second)
				assert.Equal(t, opens+1, m[url].count(), "not reopened below the active input")
			}
			assert.Equal(t, 0, p.Stats().Active)
			stop()
			assert.Equal(t, []int{0}, ev.actives())
			checkOneInput(t, drain(sub), 0)
		})
	}
}

func TestActivatePendingPinUndisturbed(t *testing.T) {
	for _, passive := range []bool{false, true} {
		name := map[bool]string{false: "pull", true: "passive"}[passive]
		t.Run(name, func(t *testing.T) {
			ft, ev := newFakeTime(), newEvents()
			set := &timedSet{ft: ft}
			down, dropped := errors.New("down"), errors.New("dropped")
			src := func(marker byte) source { return source{marker: marker, gop: idxGOP} }
			// Input 2 delivers from 5 s: its key at 6 s, index 150.
			late := func() ingest.Reader { return set.reader(src(2).frames(5*time.Second, time.Minute)) }
			url2 := "fake://2"
			m := byURL{
				// Active until it fails at 1 s; then down.
				"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
					if n == 0 {
						return set.reader(append(src(0).frames(0, time.Second), failAt(time.Second, dropped))), nil
					}
					return nil, down
				}},
				// Never at start-up; down at the search; then live.
				"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
					switch n {
					case 0:
						return newFakeReader(videoOnly, ingest.Spec{}, nil, false), nil
					case 1:
						return nil, down
					}
					return set.reader(src(1).frames(ft.elapsed(), time.Minute)), nil
				}},
				"fake://3": downInput(down),
			}
			// The passive variant checks that the activation of input 1 leaves
			// the pinned listener open and never restarts it. It holds no
			// frame then: the frames a probe holds from before its next key
			// are dropped at that key, where the pinned input switches with
			// that key alone (failback), so whether the activation kept them
			// cannot change what the hub gets; activate exempts the pending
			// pin's listener from resetProbe all the same.
			if passive {
				url2 = "passive://2"
				m[url2] = &opener{next: func(n int, _ context.Context) (ingest.Reader, error) {
					if n > 0 {
						return nil, errors.New("reopened")
					}
					return late(), nil
				}}
			} else {
				// Never at start-up; down at the search; pinned: late.
				m[url2] = &opener{next: func(n int, _ context.Context) (ingest.Reader, error) {
					switch n {
					case 0:
						return newFakeReader(videoOnly, ingest.Spec{}, nil, false), nil
					case 1:
						return nil, down
					case 2:
						return late(), nil
					}
					return nil, errors.New("reopened")
				}}
			}
			p, sub, stop := pinRig(t, set, ev, m, "fake://0", "fake://1", url2)

			waitActive(t, ev, 0)
			stepTo(t, set, time.Second) // input 0 fails, and the search finds none
			require.Equal(t, -1, p.Stats().Active)
			assert.False(t, activate(t, p, 2))
			stepTo(t, set, 1200*time.Millisecond)
			opens := m[url2].count()
			r2 := m[url2].lastTimed(t)

			// Input 1 reopens at 1.5 s and becomes active first.
			stepTo(t, set, 2*time.Second)
			require.Equal(t, 1, p.Stats().Active)
			evs := ev.activeEvents()
			require.Len(t, evs, 2)
			assert.Equal(t, Event{Kind: EventActive, Input: 1, Switched: true, Previous: 0, Reason: ReasonFailover}, evs[1])
			assert.Equal(t, 2, p.Pinned(), "the pin is still pending")
			assert.False(t, r2.isClosed(), "the pinned attempt below the new active input runs on")
			assert.Equal(t, opens, m[url2].count(), "no reconnect")

			if !passive {
				// An edit that leaves the pinned input below the active one.
				require.NoError(t, p.SetInputs(timeout(t), []string{"fake://0", "fake://1", url2, "fake://3"}))
				assert.Equal(t, 2, p.Pinned())
				stepTo(t, set, 3*time.Second)
				assert.False(t, r2.isClosed(), "the edit left the pinned attempt running")
			}

			stepTo(t, set, 6*time.Second-frameDur)
			assert.Equal(t, 1, p.Stats().Active)
			stepTo(t, set, 6*time.Second)
			assert.Equal(t, 2, p.Stats().Active)
			evs = ev.activeEvents()
			require.Len(t, evs, 3)
			assert.Equal(t, Event{Kind: EventActive, Input: 2, Switched: true, Previous: 1, Reason: ReasonManual}, evs[2])
			assert.Equal(t, opens, m[url2].count(), "the same attempt switched")
			assert.Same(t, r2, m[url2].lastTimed(t))
			stop()
			ds := drain(sub)
			epochs := byEpoch(ds)
			require.Len(t, epochs, 3)
			last := epochs[2]
			assert.True(t, last[0].Key)
			assert.Equal(t, 150, frameIdx(last[0]))
			for i, f := range last {
				require.Equal(t, byte(2), f.Data[0][0])
				require.Equal(t, 150+i, frameIdx(f))
			}
		})
	}
}

func TestActivateMovesPendingPin(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{"fake://0": liveInput(set, 0), "fake://1": standbyLive(set, 1), "fake://2": hangInput()}
	p, sub, stop := pinRig(t, set, ev, m, "fake://0", "fake://1", "fake://2")

	waitActive(t, ev, 0)
	stepTo(t, set, time.Second)
	assert.False(t, activate(t, p, 2))
	stepTo(t, set, time.Second)
	require.Equal(t, 2, m["fake://2"].count())
	require.Equal(t, InputOpening, p.InputStats()[2].State)
	assert.False(t, activate(t, p, 1))
	assert.Equal(t, 1, p.Pinned())
	assert.True(t, m["fake://2"].allClosed(), "the old pin's attempt below the active input is stopped")

	stepTo(t, set, 3*time.Second)
	assert.Equal(t, 1, p.Stats().Active)
	assert.Equal(t, 2, m["fake://2"].count(), "the old pin is not reopened")
	evs := ev.activeEvents()
	require.Len(t, evs, 2)
	assert.Equal(t, Event{Kind: EventActive, Input: 1, Switched: true, Previous: 0, Reason: ReasonManual}, evs[1])
	stop()
	checkSwitch(t, drain(sub), 0, 1, 30)
}

// Review Focus 7: a pinned active input while an input above it waits out a
// backoff.
func TestPinnedActiveNoRetrySpin(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	dropped := errors.New("dropped")
	key := media.Frame{Track: 0, Config: videoCfg, Key: true, Data: [][]byte{{1, 0, 0}}}
	m := byURL{
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n == 0 {
				return set.reader(append(source{marker: 0, gop: idxGOP}.frames(0, time.Second), failAt(time.Second, dropped))), nil
			}
			return nil, errors.New("down")
		}},
		// One frame, then quiet under a stall limit of an hour: no timer of
		// its own while the test steps.
		"fake://1": standby(videoOnly, func(int) (ingest.Reader, error) {
			steps := []step{{f: ingest.Frame{Frame: key, Arrival: ft.Now()}}}
			return newFakeReader(videoOnly, ingest.Spec{StallTimeout: time.Hour}, steps, false), nil
		}),
		"fake://2": hangInput(),
	}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1", "fake://2")

	waitActive(t, ev, 0)
	stepTo(t, set, time.Second)
	require.Equal(t, 1, p.Stats().Active)
	require.Equal(t, InputBackoff, p.InputStats()[0].State)
	assert.True(t, activate(t, p, 1))
	assert.Equal(t, InputIdle, p.InputStats()[0].State, "not retried while the pin holds")
	stepTo(t, set, time.Second)
	drainCalls := func() int {
		n := 0
		for {
			select {
			case <-ft.calls:
				n++
			default:
				return n
			}
		}
	}
	drainCalls()
	// Input 0's retry was due at 1.5 s.
	for step := 1; step <= 31; step++ {
		ft.Advance(time.Second)
		set.settle(t, []*Pipeline{p})
		assert.LessOrEqual(t, drainCalls(), 1, "After calls at step %d", step)
	}
	assert.Equal(t, 1, m["fake://0"].count(), "input 0 is never reopened")
	assert.Equal(t, InputIdle, p.InputStats()[0].State)
	assert.Equal(t, 1, p.Stats().Active)
	stop()
}

// An input above the pinned active one that still waits out its backoff is
// retried again once the pin moves to another input: idle while the pin
// holds, then backoff, until it reopens.
func TestPinMovedRetriesInputAbove(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{
		// Down at 0, 0.5 and 1.5 s: it then waits until 3.5 s.
		"fake://0": downInput(errors.New("down")),
		"fake://1": liveInput(set, 1),
		"fake://2": hangInput(),
	}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1", "fake://2")

	waitActive(t, ev, 1)
	stepTo(t, set, 2*time.Second)
	require.Equal(t, 3, m["fake://0"].count())
	require.Equal(t, []InputState{InputBackoff, InputActive, InputIdle}, statesOf(p.InputStats()))
	assert.True(t, activate(t, p, 1))
	assert.Equal(t, []InputState{InputIdle, InputActive, InputIdle}, statesOf(p.InputStats()))
	assert.False(t, activate(t, p, 2))
	stepTo(t, set, 3*time.Second)
	assert.Equal(t, []InputState{InputBackoff, InputActive, InputOpening}, statesOf(p.InputStats()), "a probe again")
	assert.Equal(t, 3, m["fake://0"].count())
	stepTo(t, set, 3600*time.Millisecond)
	assert.Equal(t, 4, m["fake://0"].count(), "retried at 3.5 s")
	stop()
}

func TestActivatePassiveInput(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{
		"fake://0":    liveInput(set, 0),
		"passive://1": onceOpener(set.reader(source{marker: 1, gop: idxGOP}.frames(500*time.Millisecond, time.Minute))),
	}
	p, sub, stop := pinRig(t, set, ev, m, "fake://0", "passive://1")

	waitActive(t, ev, 0)
	stepTo(t, set, time.Second)
	assert.False(t, activate(t, p, 1))
	stepTo(t, set, 2*time.Second)
	assert.Equal(t, 1, p.Stats().Active)
	evs := ev.activeEvents()
	require.Len(t, evs, 2)
	assert.Equal(t, Event{Kind: EventActive, Input: 1, Switched: true, Previous: 0, Reason: ReasonManual}, evs[1])
	assert.Equal(t, 1, m["passive://1"].count())
	stop()
	checkSwitch(t, drain(sub), 0, 1, 30)
}

func TestActivateBadIndex(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{"fake://0": liveInput(set, 0), "fake://1": standbyLive(set, 1)}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")

	waitActive(t, ev, 0)
	for _, in := range []int{-1, 2} {
		_, err := p.Activate(timeout(t), in)
		require.ErrorIs(t, err, ErrNoInput, "input %d", in)
	}
	assert.Equal(t, -1, p.Pinned())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := p.Activate(ctx, 1)
	require.ErrorIs(t, err, context.Canceled)
	stop()
	_, err = p.Activate(timeout(t), 1)
	require.ErrorIs(t, err, ErrNotRunning)
}

func TestPinFollowsSetSources(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{"fake://0": liveInput(set, 0), "fake://1": hangInput()}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")

	waitActive(t, ev, 0)
	stepTo(t, set, time.Second)
	assert.False(t, activate(t, p, 1))
	setInputs(t, p, "fake://1", "fake://0")
	assert.Equal(t, 0, p.Pinned(), "the pin follows its input")
	stepTo(t, set, 2*time.Second)
	setInputs(t, p, "fake://0")
	assert.Equal(t, -1, p.Pinned(), "the pinned input is gone")
	stop()
}

func TestSwitchReasons(t *testing.T) {
	t.Run("failover and failback", func(t *testing.T) {
		ft, ev := newFakeTime(), newEvents()
		set := &timedSet{ft: ft}
		dropped := errors.New("dropped")
		src0 := source{marker: 0, gop: idxGOP}
		m := byURL{
			// Active until 1 s; down until 3 s; then reopened at 4.5 s and
			// delivering from 5 s: its key after the hold is index 390.
			"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
				switch {
				case n == 0:
					return set.reader(append(src0.frames(0, time.Second), failAt(time.Second, dropped))), nil
				case ft.elapsed() < 3*time.Second:
					return nil, errors.New("down")
				}
				return set.reader(src0.frames(5*time.Second, time.Minute)), nil
			}},
			"fake://1": standbyLive(set, 1),
		}
		_, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")
		waitActive(t, ev, 0)
		stepTo(t, set, 16*time.Second)
		stop()
		assert.Equal(t, []Event{
			{Kind: EventActive, Input: 0},
			{Kind: EventActive, Input: 1, Switched: true, Previous: 0, Reason: ReasonFailover},
			{Kind: EventActive, Input: 0, Switched: true, Previous: 1, Reason: ReasonFailback},
		}, ev.activeEvents())
	})
	t.Run("edit", func(t *testing.T) {
		ft, ev := newFakeTime(), newEvents()
		set := &timedSet{ft: ft}
		m := byURL{"fake://0": liveInput(set, 0), "fake://1": standbyLive(set, 1)}
		p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")
		waitActive(t, ev, 0)
		stepTo(t, set, time.Second)
		setInputs(t, p, "fake://1")
		stepTo(t, set, 1200*time.Millisecond)
		stop()
		assert.Equal(t, []Event{
			{Kind: EventActive, Input: 0},
			{Kind: EventActive, Input: 0, Switched: true, Previous: -1, Reason: ReasonEdit},
		}, ev.activeEvents())
	})
}

func TestManualActivationWithoutSwitch(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	dropped := errors.New("dropped")
	m := byURL{
		"fake://0": downInput(errors.New("down")),
		// Active until 1 s; down at its retry at 1.5 s; then live.
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			switch n {
			case 0:
				return set.reader(append(source{marker: 1, gop: idxGOP}.frames(0, time.Second), failAt(time.Second, dropped))), nil
			case 1:
				return nil, errors.New("down")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(ft.elapsed(), time.Minute)), nil
		}},
	}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")

	waitActive(t, ev, 1)
	stepTo(t, set, 2*time.Second)
	require.Equal(t, -1, p.Stats().Active)
	assert.False(t, activate(t, p, 1))
	stepTo(t, set, 2200*time.Millisecond)
	require.Equal(t, 1, p.Stats().Active)
	stop()
	evs := ev.activeEvents()
	require.Len(t, evs, 2)
	assert.Equal(t, Event{Kind: EventActive, Input: 1}, evs[1], "the input active last: input.active, no reason")
}

// A listener above the pinned active input is no probe: its frames are
// dropped, so it never fails back, however long it delivers; it keeps
// listening, and activating it switches at its next key.
func TestActivatePassiveAboveStaysPinned(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	// The publisher of input 0 delivers from 2 s: a probe would fail back at
	// its first key after FailbackHold, index 300 at 12 s.
	m := byURL{
		"passive://0": onceOpener(set.reader(source{marker: 0, gop: idxGOP}.frames(2*time.Second, time.Minute))),
		"fake://1":    liveInput(set, 1),
	}
	p, sub, stop := pinRig(t, set, ev, m, "passive://0", "fake://1")

	waitActive(t, ev, 1)
	stepTo(t, set, time.Second)
	assert.True(t, activate(t, p, 1))
	assert.Equal(t, 1, p.Pinned())

	stepTo(t, set, 2*time.Second+defaultFailbackHold+2*time.Second)
	assert.Equal(t, 1, p.Stats().Active, "no fail-back while pinned")
	assert.Equal(t, 1, p.Pinned())
	assert.Equal(t, InputStandby, p.InputStats()[0].State, "delivering, not probed")
	assert.Empty(t, ev.failuresOf(0))
	assert.Equal(t, 1, m["passive://0"].count(), "the listener is never restarted")
	assert.False(t, m["passive://0"].firstTimed().isClosed())

	// Pinned in turn, it switches at its next key, index 360 at 14.4 s.
	assert.False(t, activate(t, p, 0))
	stepTo(t, set, 14400*time.Millisecond-frameDur)
	assert.Equal(t, 1, p.Stats().Active)
	stepTo(t, set, 14400*time.Millisecond)
	assert.Equal(t, 0, p.Stats().Active)
	assert.Equal(t, -1, p.Pinned())
	evs := ev.activeEvents()
	require.Len(t, evs, 2)
	assert.Equal(t, Event{Kind: EventActive, Input: 0, Switched: true, Previous: 1, Reason: ReasonManual}, evs[1])
	stop()
	checkSwitch(t, drain(sub), 1, 0, 360)
}

// Pinning the active input stops a pull probe above it at once: it is
// neither read nor reopened while the pin holds.
func TestActivateActiveStopsProbeAbove(t *testing.T) {
	set, _, p, _, m, stop := probeAboveM(t)
	stepTo(t, set, 5500*time.Millisecond)
	opens := m["fake://0"].count()
	require.False(t, m["fake://0"].allClosed(), "input 0 probes, reading since 5 s")
	require.Equal(t, InputStandby, p.InputStats()[0].State)
	assert.True(t, activate(t, p, 1))
	assert.True(t, m["fake://0"].allClosed(), "the probe above the pinned input is stopped")
	assert.Equal(t, InputIdle, p.InputStats()[0].State)
	stepTo(t, set, 20*time.Second)
	assert.Equal(t, 1, p.Stats().Active)
	assert.Equal(t, opens, m["fake://0"].count(), "not reopened while the pin holds")
	stop()
}

// A failover search does not wait for a pending pin: it tries the other
// pull inputs beside it, and the pin stays pending.
func TestActivateSearchBesidePendingPin(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	dropped := errors.New("dropped")
	m := byURL{
		// Active until it fails at 3 s; then down.
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n == 0 {
				return set.reader(append(source{marker: 0, gop: idxGOP}.frames(0, 3*time.Second), failAt(3*time.Second, dropped))), nil
			}
			return nil, errors.New("down")
		}},
		"fake://1": standbyLive(set, 1),
		"fake://2": hangInput(),
	}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1", "fake://2")

	waitActive(t, ev, 0)
	stepTo(t, set, time.Second)
	assert.False(t, activate(t, p, 2))
	stepTo(t, set, time.Second)
	require.Equal(t, 2, m["fake://2"].count(), "the pinned input opens at once")

	// Input 0 fails at 3 s: the search opens input 1 at once, beside the
	// pinned attempt, and it takes over.
	stepTo(t, set, 3200*time.Millisecond)
	require.Equal(t, 1, p.Stats().Active)
	evs := ev.activeEvents()
	require.Len(t, evs, 2)
	assert.Equal(t, Event{Kind: EventActive, Input: 1, Switched: true, Previous: 0, Reason: ReasonFailover}, evs[1])
	assert.Equal(t, 2, p.Pinned(), "the pin is still pending")
	assert.False(t, m["fake://2"].allClosed(), "the pinned attempt runs on")

	// The pinned input's start limit, from its open at 1 s.
	stepTo(t, set, 11*time.Second)
	f := ev.failuresOf(2)
	require.NotEmpty(t, f)
	require.EqualError(t, f[len(f)-1].Err, "pipeline: start: no frame within the start timeout (10s)")
	assert.Equal(t, -1, p.Pinned())
	assert.Equal(t, 1, p.Stats().Active)
	stop()
}

// An edit that moves the pinned active input to the top clears the pin,
// as an activation of input 0 does: nothing ranks above it.
func TestPinClearsWhenEditTopsIt(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{"fake://0": liveInput(set, 0), "fake://1": standbyLive(set, 1)}
	p, _, stop := pinRig(t, set, ev, m, "fake://0", "fake://1")

	waitActive(t, ev, 0)
	stepTo(t, set, time.Second)
	assert.False(t, activate(t, p, 1))
	stepTo(t, set, 2*time.Second)
	require.Equal(t, 1, p.Stats().Active)
	require.Equal(t, 1, p.Pinned())
	setInputs(t, p, "fake://1", "fake://0")
	assert.Equal(t, 0, p.Stats().Active)
	assert.Equal(t, -1, p.Pinned(), "input 0 is active: no pin")
	assert.True(t, activate(t, p, 0))
	assert.Equal(t, -1, p.Pinned())
	stop()
}
