package pipeline

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// statesOf returns the state of each input.
func statesOf(ss []InputStat) []InputState {
	out := make([]InputState, len(ss))
	for i, s := range ss {
		out[i] = s.State
	}
	return out
}

// pollStats calls InputStats in a loop until the test ends, so that -race
// sees every assignment of the inputs beside a reader.
func pollStats(t *testing.T, p *Pipeline) {
	t.Helper()
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
			}
			for _, s := range p.InputStats() {
				_ = s.State
			}
			time.Sleep(50 * time.Microsecond)
		}
	}()
	t.Cleanup(func() {
		close(stop)
		wg.Wait()
	})
}

func TestInputStatesLifecycle(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	down := errors.New("down")
	src0, src1 := source{marker: 0, gop: idxGOP}, source{marker: 1, gop: idxGOP}
	m := byURL{
		// Input 0 delivers from 1 s and fails at 3 s; reopened at 3.5 s as a
		// probe, it delivers from 5 s.
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n == 0 {
				return set.reader(append(src0.frames(time.Second, 3*time.Second), failAt(3*time.Second, down))), nil
			}
			return set.reader(src0.frames(5*time.Second, time.Minute)), nil
		}},
		// Input 1's first open never delivers; its second, the search's,
		// delivers from 3.2 s.
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n == 0 {
				return set.reader(nil), nil
			}
			return set.reader(src1.frames(3200*time.Millisecond, time.Minute)), nil
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Layout = videoOnly
	opt.FailbackHold = 2 * time.Second
	p := set.build(hub.New(hub.Options{}), opt)

	before := p.InputStats()
	assert.Equal(t, []InputState{InputIdle, InputIdle}, statesOf(before), "before Run")
	for _, s := range before {
		assert.NotNil(t, s.Errors)
		assert.Empty(t, s.Errors)
	}
	pollStats(t, p)
	stop := startRun(t, p)

	stepTo(t, set, 500*time.Millisecond)
	assert.Equal(t, []InputState{InputOpening, InputOpening}, statesOf(p.InputStats()), "both open, no frame yet")
	stepTo(t, set, 1500*time.Millisecond)
	assert.Equal(t, []InputState{InputActive, InputIdle}, statesOf(p.InputStats()), "input 0 active, input 1 closed")
	stepTo(t, set, 3040*time.Millisecond)
	assert.Equal(t, []InputState{InputBackoff, InputOpening}, statesOf(p.InputStats()), "input 0 failed, input 1 tried")
	stepTo(t, set, 3400*time.Millisecond)
	assert.Equal(t, []InputState{InputBackoff, InputActive}, statesOf(p.InputStats()))
	stepTo(t, set, 4*time.Second)
	assert.Equal(t, []InputState{InputOpening, InputActive}, statesOf(p.InputStats()), "input 0 reopened as a probe")
	stepTo(t, set, 5500*time.Millisecond)
	assert.Equal(t, []InputState{InputStandby, InputActive}, statesOf(p.InputStats()), "the probe delivers")
	stepTo(t, set, 8*time.Second)
	got := p.InputStats()
	stop()

	assert.Equal(t, []InputState{InputActive, InputIdle}, statesOf(got), "failed back")
	assert.Equal(t, []int{0, 1, 0}, ev.actives())
	require.Len(t, got[0].Errors, 1)
	assert.Contains(t, got[0].Errors[0].Message, "down")
	assert.Equal(t, fakeT0.Add(3*time.Second), got[0].Errors[0].At)
	assert.Empty(t, got[1].Errors)
}

func TestInputStatesPassiveListening(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 0, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
		// The listener's publisher comes at 2 s.
		"passive://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(2*time.Second, time.Minute)), nil
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://0", "passive://1")
	opt.Layout = videoOnly
	opt.Parse = passiveParse
	p := set.build(hub.New(hub.Options{}), opt)
	pollStats(t, p)
	stop := startRun(t, p)

	stepTo(t, set, time.Second)
	assert.Equal(t, []InputState{InputActive, InputOpening}, statesOf(p.InputStats()), "listening, no publisher")
	stepTo(t, set, 2500*time.Millisecond)
	got := p.InputStats()
	stop()
	assert.Equal(t, []InputState{InputActive, InputStandby}, statesOf(got), "delivering below the active input")
	assert.Positive(t, got[1].Frames, "a listener's dropped frames are counted")
}

// failingOpens is a byURL of one input whose open n fails with errs(n),
// recording the time of each open.
func failingOpens(ft *fakeTime, errs func(n int) error) (byURL, func() []time.Time) {
	var mu sync.Mutex
	var at []time.Time
	m := byURL{"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
		mu.Lock()
		at = append(at, ft.Now())
		mu.Unlock()
		return nil, errs(n)
	}}}
	return m, func() []time.Time {
		mu.Lock()
		defer mu.Unlock()
		return append([]time.Time(nil), at...)
	}
}

func TestInputErrorsRing(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m, opens := failingOpens(ft, func(n int) error { return fmt.Errorf("e%d", n) })
	opt := multiOptions(ft, m, ev, "fake://0")
	opt.Layout = videoOnly
	opt.RetryInterval = time.Second // opens at 0, 0.5, then every second
	opt.Scrub = strings.ToUpper
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	stepTo(t, set, 5600*time.Millisecond)
	got := p.InputStats()
	stop()

	at := opens()
	require.Len(t, at, 7, "seven opens, each failed")
	require.Len(t, got[0].Errors, MaxInputErrors, "the last five")
	for i, e := range got[0].Errors {
		n := i + 2
		assert.Equal(t, fmt.Sprintf("PIPELINE: OPEN: E%d", n), e.Message, "oldest first, scrubbed")
		assert.Equal(t, at[n], e.At, "the time of failure %d", n)
	}
	assert.Equal(t, InputBackoff, got[0].State)
}

func TestInputErrorBounded(t *testing.T) {
	const prefix = "pipeline: open: "
	// The text is 2000 bytes, and the mark leaves room for 503 of them; the
	// 3-byte rune "€" takes bytes 501 to 503, so the cut is inside it.
	body := strings.Repeat("a", 501-len(prefix)) + "€"
	body += strings.Repeat("b", 2000-len(prefix)-len(body))
	require.Len(t, prefix+body, 2000)

	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m, _ := failingOpens(ft, func(int) error { return errors.New(body) })
	opt := multiOptions(ft, m, ev, "fake://0")
	opt.Layout = videoOnly
	var mu sync.Mutex
	var given []int
	opt.Scrub = func(s string) string {
		mu.Lock()
		given = append(given, len(s))
		mu.Unlock()
		return s
	}
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)
	stepTo(t, set, 0)
	got := p.InputStats()
	stop()

	require.Len(t, got[0].Errors, 1)
	msg := got[0].Errors[0].Message
	assert.True(t, utf8.ValidString(msg), "valid UTF-8")
	assert.LessOrEqual(t, len(msg), MaxInputErrorBytes, "the mark included")
	assert.True(t, strings.HasSuffix(msg, "… (cut)"))
	assert.Equal(t, prefix+strings.Repeat("a", 501-len(prefix))+"… (cut)", msg, "the cut rune is dropped")
	mu.Lock()
	assert.Equal(t, []int{2000}, given, "Scrub sees the whole text, before the cut")
	mu.Unlock()

	exact := strings.Repeat("x", MaxInputErrorBytes)
	assert.Equal(t, exact, bound(exact), "512 bytes are kept whole")
	cut := bound(exact + "y")
	assert.Equal(t, strings.Repeat("x", MaxInputErrorBytes-len("… (cut)"))+"… (cut)", cut)
	assert.Len(t, cut, MaxInputErrorBytes)
}

// sized returns n video frames of size bytes each, a key every idxGOP.
func sized(n, size int) []step {
	out := idxFrames(0, n, 0, fakeT0)
	for i := range out {
		out[i].f.Data = [][]byte{make([]byte, size)}
	}
	return out
}

// statsWhen polls InputStats until ok holds, for 5 s.
func statsWhen(t *testing.T, p *Pipeline, ok func([]InputStat) bool) []InputStat {
	t.Helper()
	var got []InputStat
	require.Eventually(t, func() bool {
		got = p.InputStats()
		return ok(got)
	}, 5*time.Second, time.Millisecond)
	return got
}

func TestInputCountsAndRate(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	r := newFakeReader(videoOnly, ingest.Spec{}, sized(50, 200), false)
	gate := make(chan struct{})
	r.gates = map[int]chan struct{}{0: gate}
	opt := fakeOptions(ft, one(r), ev)
	opt.Layout = videoOnly
	p := New(hub.New(hub.Options{}), opt)
	startRun(t, p)

	select {
	case <-r.blocked:
	case <-time.After(5 * time.Second):
		t.Fatal("the first Read did not start")
	}
	t1 := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	p.Sample(t1)
	close(gate)
	statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 50 })
	p.Sample(t1.Add(time.Second))
	got := p.InputStats()[0]
	assert.Equal(t, uint64(10000), got.Bytes)
	assert.Equal(t, uint64(50), got.Frames)
	assert.InDelta(t, 80, got.BitrateKbps, 1e-9)
	assert.Equal(t, InputActive, got.State)
}

func TestInputStatsFollowSetSources(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	// a's frames wait until b has failed: an activation before that would
	// close b's open.
	ra := newFakeReader(videoOnly, ingest.Spec{}, sized(20, 100), false)
	gate := make(chan struct{})
	ra.gates = map[int]chan struct{}{0: gate}
	m := byURL{
		"fake://a": one(ra),
		"fake://b": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			return nil, fmt.Errorf("b%d", n)
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://a", "fake://b")
	opt.Layout = videoOnly
	p := New(hub.New(hub.Options{}), opt)
	pollStats(t, p)
	startRun(t, p)
	statsWhen(t, p, func(ss []InputStat) bool { return len(ss[1].Errors) == 1 })
	close(gate)
	statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 20 })

	require.NoError(t, p.SetInputs(timeout(t), []string{"fake://b", "fake://a"}))
	got := p.InputStats()
	require.Len(t, got, 2)
	assert.Equal(t, InputBackoff, got[0].State, "b waits out its backoff")
	assert.Zero(t, got[0].Frames)
	require.Len(t, got[0].Errors, 1)
	assert.Equal(t, "pipeline: open: b0", got[0].Errors[0].Message)
	assert.Equal(t, InputActive, got[1].State, "a stays active")
	assert.Equal(t, uint64(20), got[1].Frames)
	assert.Equal(t, uint64(2000), got[1].Bytes)
	assert.Empty(t, got[1].Errors)
}

// indexed returns each index's IndexBytes and IndexFrames.
func indexed(ss []InputStat) [][2]uint64 {
	out := make([][2]uint64, len(ss))
	for i, s := range ss {
		out[i] = [2]uint64{s.IndexBytes, s.IndexFrames}
	}
	return out
}

// The totals of an index are those of whichever input is there: an edit that
// moves an input neither lowers nor raises them, and only what an input
// delivers at the index adds to them.
func TestInputIndexTotalsAcrossEdits(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	a := newFakeReader(videoOnly, ingest.Spec{}, sized(30, 100), false)
	c := newFakeReader(videoOnly, ingest.Spec{}, sized(8, 10), false)
	// a delivers 20 frames, then the other 10 once gateA is closed; c its 8
	// once gateC is.
	gateA, gateC := make(chan struct{}), make(chan struct{})
	a.gates = map[int]chan struct{}{20: gateA}
	c.gates = map[int]chan struct{}{0: gateC}
	m := byURL{"fake://a": one(a), "passive://b": hangInput(), "passive://c": one(c)}
	opt := multiOptions(ft, m, ev, "fake://a", "passive://b")
	opt.Layout = videoOnly
	opt.Parse = passiveParse
	p := New(hub.New(hub.Options{}), opt)
	startRun(t, p)
	statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 20 })
	assert.Equal(t, [][2]uint64{{2000, 20}, {0, 0}}, indexed(p.InputStats()))

	// c in front: a moves to index 1, with its own totals.
	require.NoError(t, p.SetInputs(timeout(t), []string{"passive://c", "fake://a", "passive://b"}))
	got := p.InputStats()
	assert.Equal(t, [][2]uint64{{2000, 20}, {0, 0}, {0, 0}}, indexed(got), "no index jumps")
	assert.Equal(t, uint64(2000), got[1].Bytes, "the input keeps its own totals")
	close(gateA)
	statsWhen(t, p, func(ss []InputStat) bool { return ss[1].Frames == 30 })
	assert.Equal(t, [][2]uint64{{2000, 20}, {1000, 10}, {0, 0}}, indexed(p.InputStats()), "a adds to index 1")
	close(gateC)
	statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 8 })
	assert.Equal(t, [][2]uint64{{2080, 28}, {1000, 10}, {0, 0}}, indexed(p.InputStats()), "c adds to index 0")

	// One input left, then a second again: index 1 goes on where it was.
	require.NoError(t, p.SetInputs(timeout(t), []string{"fake://a"}))
	assert.Equal(t, [][2]uint64{{2080, 28}}, indexed(p.InputStats()))
	require.NoError(t, p.SetInputs(timeout(t), []string{"fake://a", "passive://b"}))
	assert.Equal(t, [][2]uint64{{2080, 28}, {1000, 10}}, indexed(p.InputStats()))
}

// lossReader is a fake reader that measures loss, behind mu; each Loss
// call signals entered (when set) before it takes mu.
type lossReader struct {
	*fakeReader
	mu             *sync.Mutex
	entered        chan struct{}
	lost, received uint64
	ok             bool
}

func (r *lossReader) Loss() (lost, received uint64, ok bool) {
	if r.entered != nil {
		select {
		case r.entered <- struct{}{}:
		default:
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lost, r.received, r.ok
}

var _ ingest.LossCounter = (*lossReader)(nil)

func TestInputLossFromReader(t *testing.T) {
	t.Run("measured", func(t *testing.T) {
		ft, ev := newFakeTime(), newEvents()
		gate := make(chan struct{})
		fr := newFakeReader(videoOnly, ingest.Spec{}, append(sized(3, 10), step{err: errors.New("gone")}), false)
		fr.gates = map[int]chan struct{}{3: gate}
		var mu sync.Mutex
		r := &lossReader{fakeReader: fr, mu: &mu, lost: 3, received: 1000, ok: true}
		opt := fakeOptions(ft, one(r), ev)
		opt.Layout = videoOnly
		p := New(hub.New(hub.Options{}), opt)
		startRun(t, p)

		got := statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 3 })[0]
		assert.True(t, got.Loss)
		assert.Equal(t, uint64(3), got.Lost)
		assert.Equal(t, uint64(1000), got.Received)

		// Loss is not called under p.mu: with the reader's lock held,
		// InputStats waits in Loss while Sources, which takes p.mu, answers.
		mu.Lock()
		r.entered = make(chan struct{}, 1)
		done := make(chan InputStat, 1)
		go func() { done <- p.InputStats()[0] }()
		select {
		case <-r.entered:
		case <-time.After(5 * time.Second):
			mu.Unlock()
			t.Fatal("InputStats did not call Loss")
		}
		srcs := make(chan int, 1)
		go func() { srcs <- len(p.Sources()) }()
		select {
		case n := <-srcs:
			assert.Equal(t, 1, n)
		case <-time.After(5 * time.Second):
			mu.Unlock()
			t.Fatal("p.mu is held while Loss waits")
		}
		select {
		case <-done:
			t.Fatal("InputStats returned while Loss was blocked")
		default:
		}
		mu.Unlock()
		select {
		case st := <-done:
			assert.True(t, st.Loss)
		case <-time.After(5 * time.Second):
			t.Fatal("InputStats did not return")
		}

		close(gate) // the reader fails
		got = statsWhen(t, p, func(ss []InputStat) bool { return ss[0].State == InputBackoff })[0]
		assert.False(t, got.Loss, "no reader, no loss")
		assert.Zero(t, got.Lost)
		assert.Zero(t, got.Received)
	})
	t.Run("not measured", func(t *testing.T) {
		ft, ev := newFakeTime(), newEvents()
		fr := newFakeReader(videoOnly, ingest.Spec{}, sized(3, 10), false)
		var mu sync.Mutex
		r := &lossReader{fakeReader: fr, mu: &mu}
		opt := fakeOptions(ft, one(r), ev)
		opt.Layout = videoOnly
		p := New(hub.New(hub.Options{}), opt)
		startRun(t, p)
		got := statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 3 })[0]
		assert.False(t, got.Loss, "the reader has no connection that measures")
		assert.Zero(t, got.Lost)
		assert.Zero(t, got.Received)
	})
	t.Run("not a loss counter", func(t *testing.T) {
		ft, ev := newFakeTime(), newEvents()
		fr := newFakeReader(videoOnly, ingest.Spec{}, sized(3, 10), false)
		opt := fakeOptions(ft, one(fr), ev)
		opt.Layout = videoOnly
		p := New(hub.New(hub.Options{}), opt)
		startRun(t, p)
		got := statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 3 })[0]
		assert.False(t, got.Loss)
	})
}

// A frame of a reader track outside the layout still counts: it was read.
func TestInputCountsUnmapped(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	steps := sized(5, 10)
	extra := media.Frame{Track: 1, Config: audioCfg, DTS: 0, PTS: 0, Key: true, Data: [][]byte{make([]byte, 7)}}
	steps = append(steps, step{f: ingest.Frame{Frame: extra, Arrival: fakeT0}})
	r := newFakeReader([]media.Kind{media.KindVideo, media.KindAudio}, ingest.Spec{}, steps, false)
	opt := fakeOptions(ft, one(r), ev)
	opt.Layout = videoOnly
	p := New(hub.New(hub.Options{}), opt)
	startRun(t, p)
	got := statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 6 })[0]
	assert.Equal(t, uint64(57), got.Bytes)
}

// An input added between two samples is measured from the first of them.
func TestInputSampleSeedsAddedInput(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	ra := newFakeReader(videoOnly, ingest.Spec{}, sized(5, 10), false)
	rc := newFakeReader(videoOnly, ingest.Spec{}, sized(10, 100), false)
	m := byURL{"fake://a": one(ra), "passive://c": one(rc)}
	opt := multiOptions(ft, m, ev, "fake://a")
	opt.Layout = videoOnly
	opt.Parse = passiveParse
	p := New(hub.New(hub.Options{}), opt)
	t1 := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	p.Sample(t1.Add(-time.Hour)) // before Run: nothing to sample
	startRun(t, p)
	statsWhen(t, p, func(ss []InputStat) bool { return ss[0].Frames == 5 })
	p.Sample(t1)
	require.NoError(t, p.SetInputs(timeout(t), []string{"fake://a", "passive://c"}))
	statsWhen(t, p, func(ss []InputStat) bool { return ss[1].Frames == 10 })
	p.Sample(t1.Add(time.Second))
	got := p.InputStats()
	assert.InDelta(t, 8, got[1].BitrateKbps, 1e-9, "seeded at the sample before it was added")
	assert.Equal(t, InputStandby, got[1].State)
	assert.Zero(t, got[0].BitrateKbps, "nothing flowed on a in that second")
}

// A listener that delivered below the active input and whose publisher left
// is reported opening once it has been quiet for over its stall limit, as the
// samples saw it, and standby again at its next frame, before any sample.
func TestInputStandbyQuietListener(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 0, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
		// The publisher sends from 2 s to 4 s, leaves, and the next one
		// sends from 12 s; the reader waits in between, as a listener does.
		"passive://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			src := source{marker: 1, gop: idxGOP}
			return set.reader(append(src.frames(2*time.Second, 4*time.Second), src.frames(12*time.Second, time.Minute)...)), nil
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://0", "passive://1")
	opt.Layout = videoOnly
	opt.Parse = passiveParse
	p := set.build(hub.New(hub.Options{}), opt)
	pollStats(t, p)
	stop := startRun(t, p)
	sampleAt := func(at time.Duration) []InputState {
		t.Helper()
		stepTo(t, set, at)
		p.Sample(ft.Now())
		return statesOf(p.InputStats())
	}

	assert.Equal(t, []InputState{InputActive, InputOpening}, sampleAt(time.Second))
	assert.Equal(t, []InputState{InputActive, InputStandby}, sampleAt(3*time.Second))
	// Frames moved between 3 s and 4 s: the 5 s sample saw them, so the
	// quiet runs from 5 s; the stall limit is 5 s.
	assert.Equal(t, []InputState{InputActive, InputStandby}, sampleAt(5*time.Second))
	assert.Equal(t, []InputState{InputActive, InputStandby}, sampleAt(10*time.Second), "quiet for the stall limit, not over it")
	assert.Equal(t, []InputState{InputActive, InputOpening}, sampleAt(10500*time.Millisecond), "the publisher left")
	stepTo(t, set, 12500*time.Millisecond)
	got := p.InputStats()
	stop()
	assert.Equal(t, []InputState{InputActive, InputStandby}, statesOf(got), "the next publisher delivers")
	assert.Equal(t, 1, m["passive://1"].count(), "the listener is never reopened")
}

// At a fail-back, a passive input that was active keeps listening below the
// new active input: standby.
func TestInputStateFailbackKeepsListener(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{
		// Input 0 delivers from 1 s, as a probe above the listener.
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 0, gop: idxGOP}.frames(time.Second, time.Minute)), nil
		}},
		// The listener's publisher sends until 3.5 s, before the fail-back
		// at input 0's key at 3.6 s, so no later frame of it sets the
		// state: the fail-back does.
		"passive://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(0, 3500*time.Millisecond)), nil
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://0", "passive://1")
	opt.Layout = videoOnly
	opt.Parse = passiveParse
	opt.FailbackHold = 2 * time.Second
	p := set.build(hub.New(hub.Options{}), opt)
	pollStats(t, p)
	stop := startRun(t, p)

	stepTo(t, set, 1500*time.Millisecond)
	assert.Equal(t, []InputState{InputStandby, InputActive}, statesOf(p.InputStats()), "input 0 probes")
	stepTo(t, set, 5*time.Second)
	got := p.InputStats()
	stop()
	assert.Equal(t, []int{1, 0}, ev.actives())
	assert.Equal(t, []InputState{InputActive, InputStandby}, statesOf(got), "the old active listener keeps listening")
}

// An active passive input that stalls keeps listening: opening, with the
// stall recorded.
func TestInputStatePassiveStallListens(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	m := byURL{"passive://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
		if n > 0 {
			return nil, errors.New("reopened")
		}
		return set.reader(source{marker: 0, gop: idxGOP}.frames(0, 2*time.Second)), nil
	}}}
	opt := multiOptions(ft, m, ev, "passive://0")
	opt.Layout = videoOnly
	opt.Parse = passiveParse
	p := set.build(hub.New(hub.Options{}), opt)
	pollStats(t, p)
	stop := startRun(t, p)

	stepTo(t, set, time.Second)
	assert.Equal(t, []InputState{InputActive}, statesOf(p.InputStats()))
	stepTo(t, set, 13*time.Second) // the last frame at 1.96 s, the stall limit 10 s
	got := p.InputStats()
	stop()
	assert.Equal(t, []InputState{InputOpening}, statesOf(got), "listening again")
	require.Len(t, got[0].Errors, 1)
	assert.Contains(t, got[0].Errors[0].Message, errStalled.Error())
	assert.Equal(t, 1, m["passive://0"].count(), "the listener is never reopened")
}

// A pull input below the active one is not retried while that input plays:
// idle, not backoff. When the active input fails, an input still waiting out
// its backoff is reported backoff again.
func TestInputStateBelowActiveIdle(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	down := errors.New("down")
	m := byURL{
		// Input 0 delivers from 1 s and fails at 1.2 s.
		"fake://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			src := source{marker: 0, gop: idxGOP}
			return set.reader(append(src.frames(time.Second, 1200*time.Millisecond), failAt(1200*time.Millisecond, down))), nil
		}},
		// Input 1 fails every open: at 0 and 0.5 s, then waits until 1.5 s.
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			return nil, fmt.Errorf("b%d", n)
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Layout = videoOnly
	p := set.build(hub.New(hub.Options{}), opt)
	pollStats(t, p)
	stop := startRun(t, p)

	stepTo(t, set, 800*time.Millisecond)
	assert.Equal(t, []InputState{InputOpening, InputBackoff}, statesOf(p.InputStats()))
	stepTo(t, set, 1100*time.Millisecond)
	assert.Equal(t, []InputState{InputActive, InputIdle}, statesOf(p.InputStats()), "not retried while input 0 plays")
	stepTo(t, set, 1300*time.Millisecond)
	got := p.InputStats()
	stop()
	assert.Equal(t, []InputState{InputBackoff, InputBackoff}, statesOf(got), "input 1 waits until 1.5 s")
	assert.Equal(t, 2, m["fake://1"].count())
}
