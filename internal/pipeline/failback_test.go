package pipeline

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// frameDur is the duration of one video frame (vDur).
var frameDur = media.ToDuration(vDur)

// timedReader is a live reader on the fake clock: it returns each step once
// the fake time reaches the step's arrival (an error step's too), then blocks
// until Close.
//
// A test may give it a hold, before it is read (holds): the times it
// receives a frame that it keeps until release, as an RTMP session keeps its
// first second. It reports them as an ingest.Holder; its steps are what Read
// returns, from release on.
type timedReader struct {
	ft      *fakeTime
	kinds   []media.Kind // nil: video only
	steps   []step
	held    []time.Duration    // after fakeT0, ascending
	release time.Duration      // after fakeT0: the hold holds nothing from then on
	gaps    [][2]time.Duration // after fakeT0: spans [from, to) inside which it holds nothing either
	closed  chan struct{}
	once    sync.Once

	mu    sync.Mutex
	i     int // steps returned
	acked int // steps the set's Read wrapper has seen returned (i, copied as the call leaves)
}

func (r *timedReader) Read() (ingest.Frame, error) {
	r.mu.Lock()
	i := r.i
	r.mu.Unlock()
	if i >= len(r.steps) {
		<-r.closed
		return ingest.Frame{}, errFakeClosed
	}
	s := r.steps[i]
	select {
	case <-r.ft.until(s.f.Arrival):
	case <-r.closed:
		return ingest.Frame{}, errFakeClosed
	}
	r.mu.Lock()
	r.i++
	r.mu.Unlock()
	return s.f, s.err
}

func (r *timedReader) Kinds() []media.Kind {
	if r.kinds == nil {
		return videoOnly
	}
	return r.kinds
}
func (r *timedReader) Spec() ingest.Spec        { return ingest.Spec{} }
func (r *timedReader) Stats() map[string]uint64 { return nil }

// holds gives r a hold: a frame received every frame duration in [from, to),
// all kept until to.
func (r *timedReader) holds(from, to time.Duration) *timedReader {
	for d := from; d < to; d += frameDur {
		r.held = append(r.held, d)
	}
	r.release = to
	return r
}

// HeldAt implements ingest.Holder: the newest frame of the hold received by
// now, until the release.
func (r *timedReader) HeldAt() (time.Time, bool) {
	now := r.ft.Now()
	if r.isClosed() || !now.Before(fakeT0.Add(r.release)) {
		return time.Time{}, false
	}
	for _, g := range r.gaps {
		if !now.Before(fakeT0.Add(g[0])) && now.Before(fakeT0.Add(g[1])) {
			return time.Time{}, false
		}
	}
	var at time.Time
	for _, d := range r.held {
		if t := fakeT0.Add(d); !t.After(now) {
			at = t
		}
	}
	return at, !at.IsZero()
}

func (r *timedReader) Close() error {
	r.once.Do(func() { close(r.closed) })
	return nil
}

func (r *timedReader) isClosed() bool {
	select {
	case <-r.closed:
		return true
	default:
		return false
	}
}

// returned returns the steps r returned from Read.
func (r *timedReader) returned() []step {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.steps[:r.i]
}

// due reports whether r, open, has a step whose arrival is at or before now
// that its Read has not handed back to the set's wrapper yet. It counts from
// acked, not i: between Read's taking a step and the wrapper's lowering
// inFlight, the step is still due, so that a Read always shows as behind or
// as no longer in flight, never as neither.
func (r *timedReader) due(now time.Time) bool {
	if r.isClosed() {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.acked < len(r.steps) && !r.steps[r.acked].f.Arrival.After(now)
}

// timedSet makes and tracks the timed readers of a test, and the pipelines
// it built, for stepTo.
type timedSet struct {
	ft *fakeTime

	// Test options of build: beforeOpen runs in the attempt's goroutine
	// before Open, beforeAck after a Read has returned and before it leaves
	// inFlight, afterRead after it has left inFlight, before the goroutine
	// has the result.
	beforeOpen, beforeAck, afterRead func()

	mu       sync.Mutex
	rs       []*timedReader
	cs       []*countedReader // every reader build and buildInputs wrapped
	ps       []*Pipeline      // built by build
	inFlight int64            // Reads in progress and Opens parked (park)
}

func (s *timedSet) reader(steps []step) *timedReader { return s.readerOf(nil, steps) }

// readerOf is reader with the given track kinds.
func (s *timedSet) readerOf(kinds []media.Kind, steps []step) *timedReader {
	r := &timedReader{ft: s.ft, kinds: kinds, steps: steps, closed: make(chan struct{})}
	s.mu.Lock()
	s.rs = append(s.rs, r)
	s.mu.Unlock()
	return r
}

// behindLocked reports whether a timed reader has a step due at now that
// its Read has not handed back, or a fake reader's Read in flight has a step
// that it returns without waiting; s.mu is held.
func (s *timedSet) behindLocked(now time.Time) bool {
	return slices.ContainsFunc(s.rs, func(r *timedReader) bool { return r.due(now) }) ||
		slices.ContainsFunc(s.cs, (*countedReader).returning)
}

// counted wraps r so that the set counts its Reads.
func (s *timedSet) counted(r ingest.Reader) *countedReader {
	c := &countedReader{Reader: r, s: s}
	s.mu.Lock()
	s.cs = append(s.cs, c)
	s.mu.Unlock()
	return c
}

// wrap returns r counted (counted), as an ingest.Holder when r is one.
func (s *timedSet) wrap(r ingest.Reader) ingest.Reader {
	c := s.counted(r)
	if h, ok := r.(ingest.Holder); ok {
		return countedHolder{countedReader: c, h: h}
	}
	return c
}

// build returns New(h, opt) with opt.Open wrapped so that the set counts
// what the pipeline's attempts are blocked on in the test's code: each Read
// of a reader Open returns is in flight from its call until it returns. An
// Open is not: it is running, unless the test's opener blocks through park.
func (s *timedSet) build(h *hub.Hub, opt Options) *Pipeline {
	open := opt.Open
	opt.Open = func(ctx context.Context, url string) (ingest.Reader, error) {
		if s.beforeOpen != nil {
			s.beforeOpen()
		}
		r, err := open(ctx, url)
		if r == nil {
			return r, err
		}
		return s.wrap(r), err
	}
	p := New(h, opt)
	p.idle = make(chan chan bool)
	s.mu.Lock()
	s.ps = append(s.ps, p)
	s.mu.Unlock()
	return p
}

// park blocks until c is closed, in flight meanwhile: an opener that waits
// for something only Run releases (its context) blocks through park, so
// stepTo sees that the attempt waits on the test and not on Run.
func (s *timedSet) park(c <-chan struct{}) {
	s.mu.Lock()
	s.inFlight++
	s.mu.Unlock()
	<-c
	s.mu.Lock()
	s.inFlight--
	s.mu.Unlock()
}

// countedReader is a reader build wraps: each Read is in flight until it
// returns, and a timed reader's acked moves as its call leaves inFlight,
// under the same lock.
//
// A Read in flight counts as blocked in the test's code, which a Read that
// returns at once is not: for the time it takes to return, it would show as
// neither behind nor owed. A timed reader covers that with due. For a fake
// reader the wrapper keeps the same two facts itself, reading and acked, so
// that returning tells such a Read from one that waits.
type countedReader struct {
	ingest.Reader
	s *timedSet

	// Guarded by s.mu.
	reading bool // a Read is in flight
	// acked is a fake reader's steps handed back: its i, copied as a call
	// enters and as it leaves inFlight. The copy on the way in is for a
	// reader that was read before this wrapper had it (a second open of the
	// same reader): its wrapper starts where the reader is, not at step 0.
	acked int
}

// countedHolder is the countedReader of a reader that is an ingest.Holder:
// the pipeline sees the wrapper, and treats a Holder differently (it looks
// at its hold before the start limit), so only a Holder's wrapper is one.
type countedHolder struct {
	*countedReader
	h ingest.Holder
}

// HeldAt implements ingest.Holder for the reader it wraps.
func (c countedHolder) HeldAt() (time.Time, bool) { return c.h.HeldAt() }

// returning reports whether a Read of a fake reader is in flight with a step
// that it returns without waiting: one still to come, or still to be handed
// back. A fake reader with steps ready that nobody reads is not returning.
// c.s.mu is held.
func (c *countedReader) returning() bool {
	fr, ok := c.Reader.(*fakeReader)
	return ok && c.reading && fr.readyAt(c.acked)
}

func (c *countedReader) Read() (ingest.Frame, error) {
	s := c.s
	s.mu.Lock()
	s.inFlight++
	c.reading = true
	if r, ok := c.Reader.(*fakeReader); ok {
		c.acked = r.i // this goroutine is the one that reads r
	}
	s.mu.Unlock()
	f, err := c.Reader.Read()
	if s.beforeAck != nil {
		s.beforeAck()
	}
	s.mu.Lock()
	s.inFlight--
	c.reading = false
	switch r := c.Reader.(type) {
	case *timedReader:
		r.mu.Lock()
		r.acked = r.i
		r.mu.Unlock()
	case *fakeReader:
		c.acked = r.i // this goroutine is the one that reads r
	}
	s.mu.Unlock()
	if s.afterRead != nil {
		s.afterRead()
	}
	return f, err
}

// stepTo advances the fake time one frame duration at a time until at after
// fakeT0. Before the first step and after each, it waits until the
// pipelines the set built are idle (settle), so that whatever the time made
// due has been done at that time.
func stepTo(t *testing.T, s *timedSet, at time.Duration) {
	t.Helper()
	s.mu.Lock()
	ps := slices.Clone(s.ps)
	s.mu.Unlock()
	require.NotEmpty(t, ps, "stepTo: the set built no pipeline (use set.build)")
	s.settle(t, ps)
	for s.ft.Now().Sub(fakeT0) < at {
		s.ft.Advance(frameDur)
		s.settle(t, ps)
	}
}

// settle waits, for 5 s at most, until nothing moves without the fake time:
// no timed reader is behind, every item the pipelines' attempts owe is one
// a Read or a parked Open in flight will deliver, and each Run, asked after
// that was seen, answers that it is idle. Run answers true only when it has
// taken no step since its previous answer, which came before the counts were
// read: Run was parked throughout, so the counts were not caught mid-step.
func (s *timedSet) settle(t *testing.T, ps []*Pipeline) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		now := s.ft.Now()
		s.mu.Lock()
		behind := s.behindLocked(now)
		inFlight, owed := s.inFlight, int64(0)
		for _, p := range ps {
			owed += p.owed.Load()
		}
		s.mu.Unlock()
		if !behind && owed == inFlight && allIdle(t, ps, deadline) {
			return
		}
		require.True(t, time.Now().Before(deadline),
			"stepTo: not idle at %v: behind %v, owed %d, in flight %d", now.Sub(fakeT0), behind, owed, inFlight)
		time.Sleep(20 * time.Microsecond)
	}
}

// allIdle asks each Run whether it is idle, and reports whether all are.
func allIdle(t *testing.T, ps []*Pipeline, deadline time.Time) bool {
	t.Helper()
	idle := true
	for _, p := range ps {
		idle = askIdle(t, p, deadline) && idle
	}
	return idle
}

// askIdle asks p's Run whether it is idle; a Run that has returned, or does
// not answer by deadline, fails the test.
func askIdle(t *testing.T, p *Pipeline, deadline time.Time) bool {
	t.Helper()
	// The deadline first: once it has passed, the answer is "not idle" and
	// the caller's loop ends and reports what it counted, where a timer
	// already due would race the Run's answer and could fail the test here
	// with nothing of that.
	if !time.Now().Before(deadline) {
		return false
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	ans := make(chan bool, 1)
	select {
	case p.idle <- ans:
	case <-p.done:
		t.Fatal("stepTo: Run does not answer: it returned")
	case <-timer.C:
		t.Fatal("stepTo: Run does not answer")
	}
	select {
	case idle := <-ans:
		return idle
	case <-timer.C:
		t.Fatal("stepTo: Run does not answer")
	}
	return false
}

// source is a live video source on the fake clock: frame idx has DTS
// idx×vDur and arrives at fakeT0 plus its DTS; it is a key when idx ≡ phase
// (mod gop); its Data is {marker, idx} (frameIdx), then pad when set.
type source struct {
	marker     byte
	gop, phase int
	pad        []byte
}

// frames returns the frames arriving in [from, to) after fakeT0.
func (s source) frames(from, to time.Duration) []step {
	var out []step
	for i := int((from + frameDur - 1) / frameDur); time.Duration(i)*frameDur < to; i++ {
		d := int64(i) * vDur
		f := media.Frame{
			Track: 0, Config: videoCfg, DTS: d, PTS: d,
			Key:  ((i-s.phase)%s.gop+s.gop)%s.gop == 0,
			Data: [][]byte{{s.marker, byte(i >> 8), byte(i)}},
		}
		if s.pad != nil {
			f.Data = append(f.Data, s.pad)
		}
		out = append(out, step{f: ingest.Frame{Frame: f, Arrival: fakeT0.Add(time.Duration(i) * frameDur)}})
	}
	return out
}

// failAt is a read error at at after fakeT0.
func failAt(at time.Duration, err error) step {
	return step{f: ingest.Frame{Arrival: fakeT0.Add(at)}, err: err}
}

// elapsed is the fake time since fakeT0.
func (f *fakeTime) elapsed() time.Duration { return f.Now().Sub(fakeT0) }

// firstTimed returns the first reader o opened.
func (o *opener) firstTimed() *timedReader {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.readers[0].(*timedReader)
}

func (o *opener) lastTimed(t *testing.T) *timedReader {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	require.NotEmpty(t, o.readers, "never opened")
	return o.readers[len(o.readers)-1].(*timedReader)
}

// waitActive waits for EventActive, which must be input in's, skipping
// failures.
func waitActive(t *testing.T, ev *events, in int) {
	t.Helper()
	for {
		e, ok := ev.next()
		require.True(t, ok, "no EventActive")
		if e.Kind == EventActive {
			require.Equal(t, in, e.Input)
			return
		}
	}
}

// actives returns the inputs of the EventActive events, in order.
func (e *events) actives() []int {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []int
	for _, ev := range e.evs {
		if ev.Kind == EventActive {
			out = append(out, ev.Input)
		}
	}
	return out
}

// byEpoch groups the delivered frames by epoch, in epoch order.
func byEpoch(ds []hub.Delivery) [][]media.Frame {
	var ids []uint32
	m := map[uint32][]media.Frame{}
	for _, d := range ds {
		if _, ok := m[d.Frame.Epoch]; !ok {
			ids = append(ids, d.Frame.Epoch)
		}
		m[d.Frame.Epoch] = append(m[d.Frame.Epoch], d.Frame)
	}
	slices.Sort(ids)
	out := make([][]media.Frame, 0, len(ids))
	for _, id := range ids {
		out = append(out, m[id])
	}
	return out
}

func (p *Pipeline) peak() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.probePeak
}

// startRun runs p in the background; stop cancels it and checks that Run
// returned the cancellation.
func startRun(t *testing.T, p *Pipeline) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	res := make(chan error, 1)
	go func() { res <- p.Run(ctx) }()
	stopped := false
	stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-res:
			require.ErrorIs(t, err, context.Canceled)
		case <-time.After(5 * time.Second):
			t.Fatal("Run did not return")
		}
	}
	t.Cleanup(stop)
	return stop
}

// checkFailback checks the hub after a fail-back from marker from to input
// 0 (marker 0) at source index at: two epochs, the second starting with the
// key at, every frame from its input, its indexes consecutive.
func checkFailback(t *testing.T, ds []hub.Delivery, from byte, at int) {
	t.Helper()
	assert.Nil(t, conform.CheckFrames(frames(ds), conform.FrameOptions{}))
	epochs := byEpoch(ds)
	require.Equal(t, 2, len(epochs), "the fail-back is one epoch")
	for _, f := range epochs[0] {
		require.Equal(t, from, f.Data[0][0], "the first epoch is the backup's")
	}
	second := epochs[1]
	require.NotEmpty(t, second)
	assert.True(t, second[0].Key, "the new epoch starts with a key")
	assert.Equal(t, at, frameIdx(second[0]), "the switch is at the key after the hold")
	for i, f := range second {
		require.Equal(t, byte(0), f.Data[0][0], "the new epoch is input 0's")
		require.Equal(t, at+i, frameIdx(f), "no frame lost or repeated")
	}
}

func TestFailbackOnKeyframe(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	down := errors.New("down")
	src0, src1 := source{marker: 0, gop: idxGOP}, source{marker: 1, gop: idxGOP}
	m := byURL{
		// Input 0 is down until 3 s; it reopens at 3.5 s and its frames
		// resume at 5 s: its hold ends at 15 s, between its keys at 14.4 s
		// and 15.6 s (index 390).
		"fake://0": {next: func(int, context.Context) (ingest.Reader, error) {
			if ft.elapsed() < 3*time.Second {
				return nil, down
			}
			return set.reader(src0.frames(5*time.Second, time.Minute)), nil
		}},
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(src1.frames(0, time.Minute)), nil
		}},
	}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	waitActive(t, ev, 1)
	stepTo(t, set, 15*time.Second)
	assert.Equal(t, 1, p.Stats().Active, "no switch before the hold and the key after it")
	stepTo(t, set, 18*time.Second)
	st := p.Stats()
	stop()

	assert.Equal(t, []int{1, 0}, ev.actives())
	assert.Equal(t, 0, st.Active)
	assert.Equal(t, uint64(1), st.Switches)
	assert.True(t, m["fake://1"].firstTimed().isClosed(), "the backup is closed")
	assert.Equal(t, 4, m["fake://0"].count(), "opens at 0, 0.5, 1.5 and 3.5 s")
	checkFailback(t, drain(sub), 1, 390)
}

func TestFailoverFlappingPrimary(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	down, dropped := errors.New("down"), errors.New("dropped")
	const (
		period = 6 * time.Second
		up     = 3 * time.Second
	)
	src0, src1 := source{marker: 0, gop: idxGOP}, source{marker: 1, gop: idxGOP}
	m := byURL{
		// The primary is up for the first 3 s of every 6 s: an open in that
		// window reads until its end, when the connection drops.
		"fake://0": {next: func(int, context.Context) (ingest.Reader, error) {
			now := ft.elapsed()
			start := now - now%period
			if now-start >= up {
				return nil, down
			}
			return set.reader(append(src0.frames(now, start+up), failAt(start+up, dropped))), nil
		}},
		"fake://1": standby(videoOnly, func(int) (ingest.Reader, error) {
			return set.reader(src1.frames(ft.elapsed(), 3*time.Minute)), nil
		}),
	}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	waitActive(t, ev, 0)
	stepTo(t, set, 120*time.Second)
	st := p.Stats()
	stop()

	assert.Equal(t, []int{0, 1}, ev.actives(), "one switch to the backup, no fail-back")
	assert.Equal(t, 1, st.Active)
	assert.Equal(t, uint64(1), st.Switches)
	assert.GreaterOrEqual(t, m["fake://0"].count(), 10, "the primary is probed while the backup is active")
	assert.Positive(t, p.peak(), "the probes buffered frames")
	assert.LessOrEqual(t, p.peak(), idxGOP, "a probe buffers at most one GOP")
	ds := drain(sub)
	assert.Len(t, epochsOf(ds), 2, "the switch is one epoch")
	assert.Nil(t, conform.CheckFrames(frames(ds), conform.FrameOptions{}))
}

func TestFailbackPrefersHighest(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	down := errors.New("down")
	// Inputs 0 and 1 are down until 3 s, reopen at 3.5 s and resume at 5 s:
	// both are eligible from 15 s. Input 1's next key comes first (15.2 s,
	// index 380), input 0's at 15.6 s (index 390).
	recovering := func(src source) *opener {
		return &opener{next: func(int, context.Context) (ingest.Reader, error) {
			if ft.elapsed() < 3*time.Second {
				return nil, down
			}
			return set.reader(src.frames(5*time.Second, time.Minute)), nil
		}}
	}
	m := byURL{
		"fake://0": recovering(source{marker: 0, gop: idxGOP}),
		"fake://1": recovering(source{marker: 1, gop: idxGOP, phase: 20}),
		"fake://2": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 2, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
	}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1", "fake://2")
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	waitActive(t, ev, 2)
	stepTo(t, set, 18*time.Second)
	st := p.Stats()
	stop()

	assert.Equal(t, []int{2, 0}, ev.actives(), "straight to the highest eligible input")
	assert.Equal(t, 0, st.Active)
	assert.Equal(t, uint64(1), st.Switches)
	r1 := m["fake://1"].lastTimed(t)
	assert.True(t, slices.ContainsFunc(r1.returned(), func(s step) bool { return frameIdx(s.f.Frame) == 380 }),
		"input 1 delivered its key while eligible")
	assert.True(t, r1.isClosed(), "the other probe is closed")
	assert.True(t, m["fake://2"].firstTimed().isClosed(), "the backup is closed")
	checkFailback(t, drain(sub), 2, 390)
}

func TestFailbackPassiveHoldRestarts(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	src0 := source{marker: 0, gop: idxGOP}
	// The passive input's publisher sends from 2 s to 8 s, pauses 5 s (over
	// the stall limit) and resumes at 13 s: the hold restarts then and ends at
	// 23 s, before the key at 24 s (index 600).
	m := byURL{
		"passive://0": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(append(src0.frames(2*time.Second, 8*time.Second), src0.frames(13*time.Second, time.Minute)...)), nil
		}},
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
	}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "passive://0", "fake://1")
	opt.Parse = passiveParse
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	waitActive(t, ev, 1)
	stepTo(t, set, 23*time.Second)
	assert.Equal(t, 1, p.Stats().Active, "the pause restarted the hold")
	stepTo(t, set, 26*time.Second)
	st := p.Stats()
	stop()

	assert.Equal(t, []int{1, 0}, ev.actives())
	assert.Equal(t, uint64(1), st.Switches)
	assert.Equal(t, 1, m["passive://0"].count(), "the listener is never reopened")
	assert.True(t, m["fake://1"].firstTimed().isClosed(), "the backup is closed")
	checkFailback(t, drain(sub), 1, 600)
}

func TestProbeGoroutinesExit(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	opening := make(chan struct{}, 1)
	m := byURL{
		// Input 0's open hangs until cancelled.
		"fake://0": {next: func(_ int, ctx context.Context) (ingest.Reader, error) {
			opening <- struct{}{}
			set.park(ctx.Done())
			return nil, ctx.Err()
		}},
		// Input 1's first open fails; it reopens at 0.5 s and reads.
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n == 0 {
				return nil, errors.New("down")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(ft.elapsed(), time.Minute)), nil
		}},
		// The passive input 2's publisher starts at 1 s.
		"passive://2": {next: func(int, context.Context) (ingest.Reader, error) {
			return set.reader(source{marker: 2, gop: idxGOP}.frames(time.Second, time.Minute)), nil
		}},
		"fake://3": {next: func(int, context.Context) (ingest.Reader, error) {
			return set.reader(source{marker: 3, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1", "passive://2", "fake://3")
	opt.Parse = passiveParse
	opt.Layout = videoOnly
	p := set.build(hub.New(hub.Options{}), opt)
	base := runtime.NumGoroutine()
	stop := startRun(t, p)

	waitActive(t, ev, 3)
	stepTo(t, set, 3*time.Second)
	<-opening
	assert.Equal(t, 3, p.Stats().Active)
	require.Equal(t, 2, m["fake://1"].count())
	r1, r2 := m["fake://1"].firstTimed(), m["passive://2"].firstTimed() // the failed open recorded no reader
	assert.NotEmpty(t, r1.returned(), "input 1's probe reads")
	assert.False(t, r1.isClosed())
	assert.NotEmpty(t, r2.returned(), "input 2's probe reads")
	assert.Equal(t, 1, m["fake://0"].count(), "input 0's probe is still opening")
	stop()
	goroutinesBack(t, base)
	assert.True(t, r1.isClosed())
	assert.True(t, r2.isClosed())
}

func TestFailoverSearchSkipsRunningProbe(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	hang := func() *opener {
		return &opener{next: func(int, context.Context) (ingest.Reader, error) {
			return newFakeReader(videoOnly, ingest.Spec{}, nil, false), nil
		}}
	}
	// Input 0's opens never deliver: as a probe it runs 10 s (its start
	// limit), then waits out its backoff, and is running (85.5-95.5 s) when
	// the active input 1 fails at 90 s. Inputs 2 and 3 hang; input 4 is
	// healthy. The search counts the running probe as its first try: 2 at
	// 95.5 s, 3 at 105.5 s, 4 at 115.5 s; input 0 is not retried before.
	var mu sync.Mutex
	var opens0 []time.Duration
	o0 := hang()
	next0 := o0.next
	o0.next = func(n int, ctx context.Context) (ingest.Reader, error) {
		mu.Lock()
		opens0 = append(opens0, ft.elapsed())
		mu.Unlock()
		return next0(n, ctx)
	}
	src := source{marker: 1, gop: idxGOP}
	m := byURL{
		"fake://0": o0,
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("down")
			}
			return set.reader(append(src.frames(0, 90*time.Second), failAt(90*time.Second, errors.New("boom")))), nil
		}},
		"fake://2": hang(),
		"fake://3": hang(),
		"fake://4": standby(videoOnly, func(int) (ingest.Reader, error) {
			return set.reader(source{marker: 4, gop: idxGOP}.frames(ft.elapsed(), 3*time.Minute)), nil
		}),
	}
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1", "fake://2", "fake://3", "fake://4")
	opt.Layout = videoOnly
	var activeAt time.Duration
	opt.OnEvent = func(e Event) {
		if e.Kind == EventActive && e.Input == 4 {
			mu.Lock()
			activeAt = ft.elapsed()
			mu.Unlock()
		}
		ev.on(e)
	}
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	waitActive(t, ev, 1)
	// Each retry and each start limit runs from the time Run reads when it
	// handles the one before, so the test stops the clock at each of them
	// until Run has: stepping on would add Run's lag to every later time.
	// The times are those of the comment above, on the 40 ms steps; when
	// Run is not done 100 ms after one, the clock goes on a step at a time.
	settle := func(at time.Duration, what string, done func() bool) {
		t.Helper()
		stepTo(t, set, at)
		for {
			for wait := time.Now().Add(100 * time.Millisecond); !done() && time.Now().Before(wait); {
				time.Sleep(20 * time.Microsecond)
			}
			if done() {
				return
			}
			require.Less(t, ft.elapsed(), at+time.Second, "%s", what)
			stepTo(t, set, ft.elapsed()+frameDur)
		}
	}
	// armed waits for Run to arm a timer longer than over. With no active
	// input no frame re-arms the timer, so the clock must not move between
	// Run's reading it and the timer's registration.
	armed := func(over time.Duration) {
		t.Helper()
		for {
			d, ok := ft.nextCall()
			require.True(t, ok, "no After over %v", over)
			if d > over {
				return
			}
		}
	}
	failed := func(n int) func() bool {
		return func() bool {
			got := 0
			for _, k := range ev.kinds() {
				if k == EventFailed {
					got++
				}
			}
			return got >= n
		}
	}
	opened := func(o *opener, n int) func() bool { return func() bool { return o.count() >= n } }
	ms := time.Millisecond
	// Input 0's probes: each fails at its start limit and reopens after its
	// backoff.
	for i, c := range []struct{ fail, reopen time.Duration }{
		{10000 * ms, 10520 * ms},
		{20520 * ms, 21520 * ms},
		{31520 * ms, 33520 * ms},
		{43520 * ms, 47520 * ms},
		{57520 * ms, 65520 * ms},
		{75520 * ms, 85520 * ms},
	} {
		settle(c.fail, "input 0's probe fails", failed(i+1))
		settle(c.reopen, "input 0 reopens", opened(o0, i+2))
	}
	// The active input re-armed the timer at every frame, for its stall
	// limit (5 s) at most; from its failure on, each timer is armed once.
	drainCalls(ft)
	settle(90*time.Second, "input 1 fails", failed(7))
	armed(4 * time.Second) // the running probe's start limit
	settle(95520*ms, "input 2 is tried", opened(m["fake://2"], 2))
	armed(9 * time.Second) // its start limit
	settle(105520*ms, "input 3 is tried", opened(m["fake://3"], 2))
	armed(9 * time.Second)
	settle(115520*ms, "input 4 is active", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return activeAt > 0
	})
	stepTo(t, set, 118*time.Second)
	stop()

	assert.Equal(t, []int{1, 4}, ev.actives())
	mu.Lock()
	defer mu.Unlock()
	assert.GreaterOrEqual(t, activeAt, 115500*time.Millisecond)
	assert.Less(t, activeAt, 116500*time.Millisecond, "input 4 is tried after 2 and 3, not after a retry of 0")
	for _, at := range opens0 {
		assert.False(t, at > 90*time.Second && at < activeAt, "input 0 reopened during the search at %v", at)
	}
}

func TestFailbackNoVideo(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	// Input 0 carries audio only, under layout [video audio]: it maps no
	// video, so it switches in at its first frame after the hold. It
	// reopens at 3.5 s and its frames resume at 5 s: eligible from 15 s.
	audio := aFrames(30*media.ClockRate/aDur, 5*media.ClockRate)
	m := byURL{
		"fake://0": {next: func(int, context.Context) (ingest.Reader, error) {
			if ft.elapsed() < 3*time.Second {
				return nil, errors.New("down")
			}
			return set.readerOf([]media.Kind{media.KindAudio}, audio), nil
		}},
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			steps := av{video: 0, audio: 1, gop: 25, span: 60 * media.ClockRate, arrival: realTime}.steps()
			return set.readerOf(videoAud, steps), nil
		}},
	}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Layout = videoAud
	p := set.build(h, opt)
	stop := startRun(t, p)

	waitActive(t, ev, 1)
	// The audio-only epoch is held up to the Clock's VideoWait (5 s of audio)
	// before it is released.
	stepTo(t, set, 23*time.Second)
	st := p.Stats()
	stop()

	assert.Equal(t, []int{1, 0}, ev.actives())
	assert.Equal(t, uint64(1), st.Switches)
	epochs := byEpoch(drain(sub))
	require.Equal(t, 2, len(epochs), "the fail-back is one epoch")
	second := epochs[1]
	require.NotEmpty(t, second)
	first := media.ToDuration(second[0].DTS)
	assert.GreaterOrEqual(t, first, 15*time.Second, "after the hold")
	assert.Less(t, first, 15*time.Second+100*time.Millisecond, "at the first frame after the hold")
	for _, f := range second {
		require.Equal(t, 1, f.Track, "audio only after the fail-back")
	}
}

func TestFailbackHeldCap(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	// Input 0's frames are 4 MiB each: a probe holds at most 8 of them
	// (32 MiB), not its 30-frame GOP, and still fails back at its key at
	// 15.6 s (index 390), as in TestFailbackOnKeyframe.
	src0 := source{marker: 0, gop: idxGOP, pad: make([]byte, 4<<20-3)}
	m := byURL{
		"fake://0": {next: func(int, context.Context) (ingest.Reader, error) {
			if ft.elapsed() < 3*time.Second {
				return nil, errors.New("down")
			}
			return set.reader(src0.frames(5*time.Second, 20*time.Second)), nil
		}},
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
	}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	waitActive(t, ev, 1)
	stepTo(t, set, 17*time.Second)
	stop()

	assert.Equal(t, []int{1, 0}, ev.actives())
	assert.Equal(t, maxProbeBytes/(4<<20), p.peak(), "the held frames stop at 32 MiB")
	checkFailback(t, drain(sub), 1, 390)
}

func TestFailbackHoldRestartsOnDiscontinuity(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	// Input 0 resumes at 5 s and reports a timeline break at 9 s: its hold
	// restarts then and ends at 19 s, before its key at 19.2 s (index 480),
	// not at 15 s (key 390).
	src0 := source{marker: 0, gop: idxGOP}
	brk := step{f: ingest.Frame{Arrival: fakeT0.Add(9 * time.Second)}, err: ingest.ErrDiscontinuity}
	m := byURL{
		"fake://0": {next: func(int, context.Context) (ingest.Reader, error) {
			if ft.elapsed() < 3*time.Second {
				return nil, errors.New("down")
			}
			steps := append(append(src0.frames(5*time.Second, 9*time.Second), brk), src0.frames(9*time.Second, time.Minute)...)
			return set.reader(steps), nil
		}},
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
	}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Layout = videoOnly
	p := set.build(h, opt)
	stop := startRun(t, p)

	waitActive(t, ev, 1)
	stepTo(t, set, 21*time.Second)
	stop()

	assert.Equal(t, []int{1, 0}, ev.actives())
	checkFailback(t, drain(sub), 1, 480)
}

func TestProbeStallAfterDiscontinuity(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	// Input 0's probe delivers from 5 s, reports a timeline break at 7 s and
	// goes silent: it fails by its stall limit, not its start limit.
	src0 := source{marker: 0, gop: idxGOP}
	brk := step{f: ingest.Frame{Arrival: fakeT0.Add(7 * time.Second)}, err: ingest.ErrDiscontinuity}
	m := byURL{
		"fake://0": {next: func(int, context.Context) (ingest.Reader, error) {
			if ft.elapsed() < 3*time.Second {
				return nil, errors.New("down")
			}
			return set.reader(append(src0.frames(5*time.Second, 7*time.Second), brk)), nil
		}},
		"fake://1": {next: func(n int, _ context.Context) (ingest.Reader, error) {
			if n > 0 {
				return nil, errors.New("reopened")
			}
			return set.reader(source{marker: 1, gop: idxGOP}.frames(0, time.Minute)), nil
		}},
	}
	opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
	opt.Layout = videoOnly
	p := set.build(hub.New(hub.Options{}), opt)
	stop := startRun(t, p)

	waitActive(t, ev, 1)
	stepTo(t, set, 12*time.Second)
	stop()

	ev.mu.Lock()
	defer ev.mu.Unlock()
	var last Event
	for _, e := range ev.evs {
		if e.Kind == EventFailed && e.Input == 0 {
			last = e
		}
	}
	require.Equal(t, EventFailed, last.Kind)
	assert.ErrorIs(t, last.Err, errStalled)
}
