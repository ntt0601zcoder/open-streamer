package pipeline

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/vod"
)

// srcKey names an input by its URL and program, the openers' key in bySource.
func srcKey(in ingest.Input) string { return in.URL + "#" + strconv.Itoa(in.Program) }

// bySource serves each input from the opener of its srcKey and records the
// Input of every OpenInput call.
type bySource struct {
	mu   sync.Mutex
	m    map[string]*opener
	seen []ingest.Input
}

func (s *bySource) open(ctx context.Context, in ingest.Input) (ingest.Reader, error) {
	s.mu.Lock()
	s.seen = append(s.seen, in)
	o := s.m[srcKey(in)]
	s.mu.Unlock()
	if o == nil {
		return nil, errors.New("no opener for " + srcKey(in))
	}
	return o.open(ctx, in.URL)
}

// opened returns the inputs OpenInput was called with, in order.
func (s *bySource) opened() []ingest.Input {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneInputs(s.seen)
}

// buildInputs is build for a pipeline that opens through opt.OpenInput: its
// readers are counted for stepTo as build counts Open's.
func (s *timedSet) buildInputs(h *hub.Hub, opt Options) *Pipeline {
	openInput := opt.OpenInput
	opt.OpenInput = func(ctx context.Context, in ingest.Input) (ingest.Reader, error) {
		if s.beforeOpen != nil {
			s.beforeOpen()
		}
		r, err := openInput(ctx, in)
		if r == nil {
			return r, err
		}
		return &countedReader{Reader: r, s: s}, err
	}
	p := New(h, opt)
	p.idle = make(chan chan bool)
	s.mu.Lock()
	s.ps = append(s.ps, p)
	s.mu.Unlock()
	return p
}

// sourceRig is editRig for inputs with options, opened through OpenInput.
type sourceRig struct {
	ft   *fakeTime
	ev   *events
	set  *timedSet
	src  *bySource
	p    *Pipeline
	sub  *hub.Sub
	stop func()
}

// newSourceRig runs srcs; build makes the openers by srcKey, the added
// inputs' too. URLs starting with "passive" are passive.
func newSourceRig(t *testing.T, build func(set *timedSet) map[string]*opener, srcs ...ingest.Input) *sourceRig {
	t.Helper()
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	src := &bySource{m: build(set)}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	p := set.buildInputs(h, Options{
		Sources:   srcs,
		OpenInput: src.open,
		Parse:     passiveParse,
		Layout:    videoOnly,
		Now:       ft.Now,
		Sleep:     ft.Sleep,
		After:     ft.After,
		OnEvent:   ev.on,
	})
	return &sourceRig{ft: ft, ev: ev, set: set, src: src, p: p, sub: sub, stop: startRun(t, p)}
}

func setSources(t *testing.T, p *Pipeline, srcs ...ingest.Input) {
	t.Helper()
	require.NoError(t, p.SetSources(timeout(t), srcs))
	assertSources(t, srcs, p.Sources())
}

// assertSources checks that got holds want's inputs, Equal in order.
func assertSources(t *testing.T, want, got []ingest.Input) {
	t.Helper()
	require.Len(t, got, len(want), "%v", got)
	for i := range want {
		assert.True(t, want[i].Equal(got[i]), "input %d: want %v, got %v", i, want[i], got[i])
	}
}

// failuresOf returns the EventFailed events of input in, in order.
func (e *events) failuresOf(in int) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Event
	for _, ev := range e.evs {
		if ev.Kind == EventFailed && ev.Input == in {
			out = append(out, ev)
		}
	}
	return out
}

// ctxOpener is an input whose opens never return a reader: each blocks,
// parked for stepTo, until its context ends. ctxs records each open's
// context, and at its fake time.
type ctxOpener struct {
	mu   sync.Mutex
	ctxs []context.Context
	at   []time.Duration
}

func (c *ctxOpener) opener(set *timedSet) *opener {
	return &opener{next: func(_ int, ctx context.Context) (ingest.Reader, error) {
		c.mu.Lock()
		c.ctxs = append(c.ctxs, ctx)
		c.at = append(c.at, set.ft.elapsed())
		c.mu.Unlock()
		set.park(ctx.Done())
		return nil, ctx.Err()
	}}
}

// first returns the context of the first open.
func (c *ctxOpener) first(t *testing.T) context.Context {
	t.Helper()
	return c.ctx(t, 0)
}

// ctx returns the context of open n, from 0.
func (c *ctxOpener) ctx(t *testing.T, n int) context.Context {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	require.Greater(t, len(c.ctxs), n, "opened %d times", len(c.ctxs))
	return c.ctxs[n]
}

// openedAt returns the fake time of open n, from 0.
func (c *ctxOpener) openedAt(t *testing.T, n int) time.Duration {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	require.Greater(t, len(c.at), n, "opened %d times", len(c.at))
	return c.at[n]
}

func TestSourcesStartLimit(t *testing.T) {
	run := func(t *testing.T, limit0 time.Duration) (*timedSet, *events, *ctxOpener, *ctxOpener, *Pipeline) {
		ft, ev := newFakeTime(), newEvents()
		set := &timedSet{ft: ft}
		c0, c1 := &ctxOpener{}, &ctxOpener{}
		m := byURL{"fake://0": c0.opener(set), "fake://1": c1.opener(set)}
		opt := multiOptions(ft, m, ev)
		opt.Sources = []ingest.Input{{URL: "fake://0", Timeout: limit0}, {URL: "fake://1"}}
		opt.Layout = videoOnly
		p := set.build(hub.New(hub.Options{}), opt)
		startRun(t, p)
		return set, ev, c0, c1, p
	}

	t.Run("3s", func(t *testing.T) {
		set, ev, c0, c1, _ := run(t, 3*time.Second)
		stepTo(t, set, 3*time.Second-frameDur)
		assert.Empty(t, ev.failuresOf(0), "input 0 open before its limit")
		require.NoError(t, c0.first(t).Err())

		stepTo(t, set, 3*time.Second)
		f0 := ev.failuresOf(0)
		require.Len(t, f0, 1, "input 0 fails at its own limit")
		assert.EqualError(t, f0[0].Err, "pipeline: start: no frame within the start timeout (3s)")
		require.ErrorIs(t, f0[0].Err, errNoStart)
		assert.ErrorIs(t, c0.first(t).Err(), context.Canceled, "the limit cancels the open's context")
		assert.Empty(t, ev.failuresOf(1))
		assert.NoError(t, c1.first(t).Err(), "input 1 has the default limit")

		stepTo(t, set, 10*time.Second-frameDur)
		assert.Empty(t, ev.failuresOf(1))
		stepTo(t, set, 10*time.Second)
		f1 := ev.failuresOf(1)
		require.Len(t, f1, 1, "input 1 fails at StartTimeout")
		assert.EqualError(t, f1[0].Err, "pipeline: start: no frame within the start timeout (10s)")
		assert.ErrorIs(t, c1.first(t).Err(), context.Canceled)
	})

	t.Run("30s", func(t *testing.T) {
		set, ev, c0, _, _ := run(t, 30*time.Second)
		stepTo(t, set, 29*time.Second)
		assert.Empty(t, ev.failuresOf(0), "input 0 is still open at 29 s")
		require.NoError(t, c0.first(t).Err())
		assert.NotEmpty(t, ev.failuresOf(1), "input 1 has failed meanwhile")

		stepTo(t, set, 30*time.Second)
		f0 := ev.failuresOf(0)
		require.Len(t, f0, 1)
		assert.EqualError(t, f0[0].Err, "pipeline: start: no frame within the start timeout (30s)")
		assert.ErrorIs(t, c0.first(t).Err(), context.Canceled)
	})

	// An edit keeps a running attempt's limit, its deadline and its text
	// alike; the next attempt has the new one.
	t.Run("edit in flight", func(t *testing.T) {
		set, ev, c0, _, p := run(t, 0)
		stepTo(t, set, time.Second)
		require.NoError(t, p.SetSources(timeout(t), []ingest.Input{{URL: "fake://0", Timeout: 3 * time.Second}, {URL: "fake://1"}}))
		stepTo(t, set, 10*time.Second-frameDur)
		assert.Empty(t, ev.failuresOf(0), "the running attempt keeps its deadline")
		require.NoError(t, c0.first(t).Err())
		stepTo(t, set, 10*time.Second)
		f0 := ev.failuresOf(0)
		require.Len(t, f0, 1)
		assert.EqualError(t, f0[0].Err, "pipeline: start: no frame within the start timeout (10s)")
		// The retry, after its backoff, fails 3 s after it opens.
		stepTo(t, set, 11*time.Second)
		start := c0.openedAt(t, 1)
		require.Greater(t, start, 10*time.Second)
		stepTo(t, set, start+3*time.Second-frameDur)
		require.Len(t, ev.failuresOf(0), 1)
		stepTo(t, set, start+3*time.Second)
		f0 = ev.failuresOf(0)
		require.Len(t, f0, 2)
		assert.EqualError(t, f0[1].Err, "pipeline: start: no frame within the start timeout (3s)")
	})
}

func TestSourcesLayoutClaim(t *testing.T) {
	ft, ev := newFakeTime(), newEvents()
	set := &timedSet{ft: ft}
	c0 := &ctxOpener{}
	// Input 1 is audio then video; its frames are video, on its track 1. It
	// is not a timed reader, which would show as behind while it waits for
	// the layout: its frames are there whenever Run asks.
	steps := source{marker: 1, gop: idxGOP}.frames(0, 2*time.Second)
	for i := range steps {
		steps[i].f.Track = 1
	}
	o1 := &opener{next: func(int, context.Context) (ingest.Reader, error) {
		return newFakeReader([]media.Kind{media.KindAudio, media.KindVideo}, ingest.Spec{}, steps, false), nil
	}}
	m := byURL{"fake://0": c0.opener(set), "fake://1": o1}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<16)
	opt := multiOptions(ft, m, ev)
	opt.Sources = []ingest.Input{{URL: "fake://0", Timeout: 300 * time.Second}, {URL: "fake://1"}}
	p := set.build(h, opt)
	startRun(t, p)

	stepTo(t, set, 10*time.Second-frameDur)
	assert.Empty(t, drain(sub), "input 1's frames wait for input 0's claim")
	assert.Equal(t, -1, p.Stats().Active)

	stepTo(t, set, 10*time.Second)
	ds := drain(sub)
	require.Len(t, ds, len(steps), "the claim ends at StartTimeout, not at input 0's 300 s")
	for _, d := range ds {
		assert.Equal(t, media.KindVideo, d.Frame.Kind())
		assert.Equal(t, 1, d.Frame.Track, "the layout is input 1's kinds: audio, video")
	}
	assert.Equal(t, 1, p.Stats().Active)
	assert.Equal(t, []int{1}, ev.actives())
	assert.Empty(t, ev.failuresOf(0), "input 0 keeps its own limit")
	assert.Empty(t, ev.failuresOf(1))
	assert.NoError(t, c0.first(t).Err(), "input 0 is still open")
}

func TestSetSourcesOptionOnly(t *testing.T) {
	a, b := ingest.Input{URL: "fake://a"}, ingest.Input{URL: "passive://b"}
	r := newSourceRig(t, func(set *timedSet) map[string]*opener {
		return map[string]*opener{
			"fake://a#0":    liveInput(set, 0),
			"fake://a#2":    liveInput(set, 2),
			"passive://b#0": hangInput(),
		}
	}, a, b)
	waitActive(t, r.ev, 0)
	stepTo(t, r.set, 2*time.Second)
	ob := r.src.m["passive://b#0"]
	waitReaders(t, ob, 1)
	rb := ob.reader(0)
	ra := r.src.m["fake://a#0"].firstTimed()

	a2 := ingest.Input{URL: "fake://a", Program: 2}
	setSources(t, r.p, a2, b)
	assert.True(t, ra.isClosed(), "A's reader is closed when SetSources returns")
	assert.False(t, rb.isClosed(), "B keeps its reader")
	waitOpens(t, r.src.m["fake://a#2"], 1)
	waitActive(t, r.ev, 0)
	stepTo(t, r.set, 4*time.Second)
	opened := r.src.opened()
	require.Len(t, opened, 3, "A, B, then A once more")
	assert.True(t, a2.Equal(opened[2]), "OpenInput saw program 2: %v", opened[2])
	assert.Equal(t, 1, r.src.m["fake://a#0"].count())
	assert.Equal(t, 1, ob.count())
	st := r.p.Stats()
	assert.Equal(t, 0, st.Active)
	assert.Equal(t, uint64(1), st.Switches)
	ds := drain(r.sub)
	epochs := byEpoch(ds)
	require.Len(t, epochs, 2, "one epoch change, when the new A delivers")
	assert.Equal(t, []byte{0}, markers(epochs[0]))
	assert.Equal(t, []byte{2}, markers(epochs[1]))

	t.Run("the list in force", func(t *testing.T) {
		ra2 := r.src.m["fake://a#2"].firstTimed()
		same := []ingest.Input{
			{URL: "fake://a", Program: 2, PIDs: []int{}},
			{URL: "passive://b", PIDs: []int{}, Headers: ingest.NewHeaders(map[string]string{})},
		}
		require.NoError(t, r.p.SetSources(timeout(t), same))
		stepTo(t, r.set, 5*time.Second)
		assert.Len(t, r.src.opened(), 3, "nothing opened")
		assert.False(t, ra2.isClosed(), "nothing closed")
		assert.False(t, rb.isClosed(), "nothing closed")
		assert.Equal(t, uint64(1), r.p.Stats().Switches)
		assert.Len(t, epochIDs(drain(r.sub)), 1, "no epoch change")
	})

	t.Run("B's headers", func(t *testing.T) {
		ra2 := r.src.m["fake://a#2"].firstTimed()
		b2 := ingest.Input{URL: "passive://b", Headers: ingest.NewHeaders(map[string]string{"X-Token": "v"})}
		setSources(t, r.p, a2, b2)
		assert.True(t, rb.isClosed(), "B is reopened")
		waitOpens(t, ob, 2)
		stepTo(t, r.set, 6*time.Second)
		opened := r.src.opened()
		require.Len(t, opened, 4)
		assert.True(t, b2.Equal(opened[3]), "OpenInput saw B's headers: %v", opened[3])
		assert.False(t, ra2.isClosed(), "A keeps its reader")
		assert.Equal(t, 1, r.src.m["fake://a#2"].count())
		st := r.p.Stats()
		assert.Equal(t, 0, st.Active)
		assert.Equal(t, uint64(1), st.Switches, "no switch")
		assert.Len(t, epochIDs(drain(r.sub)), 1, "no epoch change")
	})
	r.stop()
	assert.Zero(t, failures(r.ev))
}

func TestSetSourcesTimeoutOnly(t *testing.T) {
	a, b := ingest.Input{URL: "fake://a"}, ingest.Input{URL: "passive://b"}
	var mu sync.Mutex
	var opensA []time.Duration
	r := newSourceRig(t, func(set *timedSet) map[string]*opener {
		src := source{marker: 0, gop: idxGOP}
		oa := &opener{next: func(n int, _ context.Context) (ingest.Reader, error) {
			mu.Lock()
			opensA = append(opensA, set.ft.elapsed())
			mu.Unlock()
			if n == 0 {
				// Live until 2 s, when it fails.
				return set.reader(append(src.frames(0, 2*time.Second), failAt(2*time.Second, errors.New("dropped")))), nil
			}
			return set.reader(nil), nil // never delivers
		}}
		return map[string]*opener{"fake://a#0": oa, "passive://b#0": hangInput()}
	}, a, b)
	waitActive(t, r.ev, 0)
	stepTo(t, r.set, time.Second)
	ob := r.src.m["passive://b#0"]
	waitReaders(t, ob, 1)
	ra, rb := r.src.m["fake://a#0"].firstTimed(), ob.reader(0)

	a3 := ingest.Input{URL: "fake://a", Timeout: 3 * time.Second}
	setSources(t, r.p, a3, b)
	assert.Equal(t, 3*time.Second, r.p.Sources()[0].Timeout)
	stepTo(t, r.set, 2*time.Second-frameDur)
	assert.False(t, ra.isClosed(), "A keeps its reader")
	assert.False(t, rb.isClosed(), "B keeps its reader")
	assert.Len(t, r.src.opened(), 2, "nothing reopened")
	assert.Equal(t, 0, r.p.Stats().Active)
	assert.Zero(t, r.p.Stats().Switches)
	assert.Len(t, epochIDs(drain(r.sub)), 1, "no epoch change")

	// A fails at 2 s; its next attempt starts after its backoff.
	stepTo(t, r.set, 2*time.Second)
	f := r.ev.failuresOf(0)
	require.Len(t, f, 1)
	assert.EqualError(t, f[0].Err, "pipeline: read: dropped")
	stepTo(t, r.set, 3*time.Second)
	waitOpens(t, r.src.m["fake://a#0"], 2)
	mu.Lock()
	start := opensA[1]
	mu.Unlock()
	require.Greater(t, start, 2*time.Second)

	stepTo(t, r.set, start+3*time.Second-frameDur)
	require.Len(t, r.ev.failuresOf(0), 1, "the next attempt is open before its new limit")
	stepTo(t, r.set, start+3*time.Second)
	f = r.ev.failuresOf(0)
	require.Len(t, f, 2, "the next attempt fails 3 s after it starts")
	assert.EqualError(t, f[1].Err, "pipeline: start: no frame within the start timeout (3s)")
	assert.Len(t, r.src.opened(), 3, "A's two opens and B's one")
	r.stop()

	t.Run("during a search", func(t *testing.T) {
		a, b, c := ingest.Input{URL: "fake://a"}, ingest.Input{URL: "fake://b"}, ingest.Input{URL: "fake://c"}
		cb, cc := &ctxOpener{}, &ctxOpener{}
		r := newSourceRig(t, func(set *timedSet) map[string]*opener {
			src := source{marker: 0, gop: idxGOP}
			oa := &opener{next: func(n int, _ context.Context) (ingest.Reader, error) {
				if n == 0 {
					return set.reader(append(src.frames(0, 2*time.Second), failAt(2*time.Second, errors.New("dropped")))), nil
				}
				return set.reader(nil), nil
			}}
			return map[string]*opener{"fake://a#0": oa, "fake://b#0": cb.opener(set), "fake://c#0": cc.opener(set)}
		}, a, b, c)
		waitActive(t, r.ev, 0)
		// At start-up all three opened; A's activation closed B and C. A
		// fails at 2 s and the search tries B, alone.
		stepTo(t, r.set, 2*time.Second)
		ob, oc := r.src.m["fake://b#0"], r.src.m["fake://c#0"]
		waitOpens(t, ob, 2)
		require.Equal(t, 1, oc.count())

		c3 := ingest.Input{URL: "fake://c", Timeout: 3 * time.Second}
		setSources(t, r.p, a, b, c3)
		stepTo(t, r.set, 3*time.Second)
		assert.Equal(t, 1, oc.count(), "a timeout edit opens nothing: the search goes on, one input at a time")
		assert.Equal(t, 1, r.src.m["fake://a#0"].count(), "A waits for the search")
		assert.Equal(t, 2, ob.count())
		assert.NoError(t, cb.ctx(t, 1).Err(), "B's try goes on")
		assert.Equal(t, -1, r.p.Stats().Active)

		// B fails at its start limit, 10 s after its open; the search then
		// tries C, with its new limit.
		stepTo(t, r.set, cb.openedAt(t, 1)+10*time.Second)
		require.Len(t, r.ev.failuresOf(1), 1)
		waitOpens(t, oc, 2)
		start := cc.openedAt(t, 1)
		stepTo(t, r.set, start+3*time.Second-frameDur)
		assert.Empty(t, r.ev.failuresOf(2))
		stepTo(t, r.set, start+3*time.Second)
		f := r.ev.failuresOf(2)
		require.Len(t, f, 1)
		assert.EqualError(t, f[0].Err, "pipeline: start: no frame within the start timeout (3s)")
		r.stop()
	})
}

func TestSetSourcesSameURL(t *testing.T) {
	a1 := ingest.Input{URL: "passive://a", Program: 1}
	a2 := ingest.Input{URL: "passive://a", Program: 2}
	r := newSourceRig(t, func(set *timedSet) map[string]*opener {
		return map[string]*opener{"passive://a#1": liveInput(set, 1), "passive://a#2": hangInput()}
	}, a1, a2)
	waitActive(t, r.ev, 0)
	stepTo(t, r.set, 2*time.Second)
	o2 := r.src.m["passive://a#2"]
	waitReaders(t, o2, 1)
	r1, r2 := r.src.m["passive://a#1"].firstTimed(), o2.reader(0)

	setSources(t, r.p, a2, a1)
	assert.Equal(t, 1, r.p.Stats().Active, "the active input moved with its program")
	assert.False(t, r1.isClosed(), "program 1 keeps its reader")
	assert.False(t, r2.isClosed(), "program 2 keeps its reader")
	stepTo(t, r.set, 4*time.Second)
	st := r.p.Stats()
	r.stop()

	assert.Equal(t, 1, st.Active)
	assert.Zero(t, st.Switches)
	assert.Len(t, r.src.opened(), 2, "nothing reopened")
	assert.Equal(t, []int{0}, r.ev.actives())
	assert.Zero(t, failures(r.ev))
	ds := drain(r.sub)
	assert.Len(t, epochIDs(ds), 1, "no epoch change")
	assert.Equal(t, []byte{1}, markers(frames(ds)))
}

func TestSetInputsStripsOptions(t *testing.T) {
	a2 := ingest.Input{URL: "fake://a", Program: 2}
	r := newSourceRig(t, func(set *timedSet) map[string]*opener {
		return map[string]*opener{"fake://a#2": liveInput(set, 2), "fake://a#0": liveInput(set, 0)}
	}, a2)
	waitActive(t, r.ev, 0)
	stepTo(t, r.set, 2*time.Second)
	ra := r.src.m["fake://a#2"].firstTimed()

	setInputs(t, r.p, "fake://a")
	assert.True(t, ra.isClosed(), "A is reopened without its program")
	assertSources(t, []ingest.Input{{URL: "fake://a"}}, r.p.Sources())
	waitOpens(t, r.src.m["fake://a#0"], 1)
	waitActive(t, r.ev, 0)
	stepTo(t, r.set, 4*time.Second)
	r.stop()

	opened := r.src.opened()
	require.Len(t, opened, 2)
	assert.True(t, ingest.Input{URL: "fake://a"}.Equal(opened[1]), "the reopen has no program: %v", opened[1])
	epochs := byEpoch(drain(r.sub))
	require.Len(t, epochs, 2)
	assert.Equal(t, []byte{2}, markers(epochs[0]))
	assert.Equal(t, []byte{0}, markers(epochs[1]))
}

func TestSourcesOpenInput(t *testing.T) {
	full := ingest.Input{
		URL:     "fake://a",
		Program: 2,
		PIDs:    []int{256},
		Headers: ingest.NewHeaders(map[string]string{"X-Token": "v"}),
		Timeout: 30 * time.Second,
	}
	refused := errors.New("refused")
	// run runs opt until the first failure and returns it.
	run := func(t *testing.T, opt Options) error {
		t.Helper()
		ev := newEvents()
		opt.OnEvent = ev.on
		opt.Layout = videoOnly
		require.ErrorIs(t, New(hub.New(hub.Options{}), opt).Run(ev.failCtx(t)), context.Canceled)
		evs := ev.failuresOf(0)
		require.Len(t, evs, 1)
		return evs[0].Err
	}

	t.Run("OpenInput", func(t *testing.T) {
		var got []ingest.Input
		var urls []string
		err := run(t, Options{
			Sources: []ingest.Input{full},
			Parse:   noParse,
			Open: func(_ context.Context, u string) (ingest.Reader, error) {
				urls = append(urls, u)
				return nil, refused
			},
			OpenInput: func(_ context.Context, in ingest.Input) (ingest.Reader, error) {
				got = append(got, in)
				return nil, refused
			},
		})
		require.ErrorIs(t, err, refused)
		require.Len(t, got, 1)
		assert.True(t, full.Equal(got[0]), "OpenInput gets the whole input: %v", got[0])
		assert.Empty(t, urls, "Open is not called")
	})

	t.Run("Open", func(t *testing.T) {
		var urls []string
		err := run(t, Options{
			Sources: []ingest.Input{full},
			Parse:   noParse,
			Open: func(_ context.Context, u string) (ingest.Reader, error) {
				urls = append(urls, u)
				return nil, refused
			},
		})
		require.ErrorIs(t, err, refused)
		assert.Equal(t, []string{"fake://a"}, urls, "Open gets the URL")
	})

	t.Run("neither", func(t *testing.T) {
		// A default that dropped the options would open the file.
		dir := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "clip.ts"), fixture(t, "h264_aac.ts"), 0o600))
		m, errs := vod.New([]vod.Mount{{Name: "clips", Path: dir}})
		require.Empty(t, errs)
		in := ingest.Input{URL: "clips://clip.ts", Headers: ingest.NewHeaders(map[string]string{"X-Token": "secret-v"})}
		err := run(t, Options{Sources: []ingest.Input{in}, Env: ingest.Env{VOD: func() vod.Mounts { return m }}})
		require.ErrorContains(t, err, "pipeline: open:")
		require.ErrorContains(t, err, "headers are for http and https inputs")
		assert.NotContains(t, err.Error(), "secret-v")
	})
}

func TestInputsShortForm(t *testing.T) {
	t.Run("Inputs alone", func(t *testing.T) {
		ft, ev := newFakeTime(), newEvents()
		set := &timedSet{ft: ft}
		c0 := &ctxOpener{}
		m := byURL{"fake://0": c0.opener(set), "fake://1": liveInput(set, 1)}
		opt := multiOptions(ft, m, ev, "fake://0", "fake://1")
		opt.Layout = videoOnly
		p := set.build(hub.New(hub.Options{}), opt)
		assertSources(t, []ingest.Input{{URL: "fake://0"}, {URL: "fake://1"}}, p.Sources())
		assert.Equal(t, []string{"fake://0", "fake://1"}, p.Inputs())
		startRun(t, p)

		// Input 1 is active at once; input 0 probes above it with the
		// default start limit.
		waitActive(t, ev, 1)
		stepTo(t, set, 10*time.Second-frameDur)
		assert.Empty(t, ev.failuresOf(0))
		stepTo(t, set, 10*time.Second)
		f := ev.failuresOf(0)
		require.Len(t, f, 1)
		assert.EqualError(t, f[0].Err, "pipeline: start: no frame within the start timeout (10s)")
		assert.ErrorIs(t, c0.first(t).Err(), context.Canceled)

		srcs := p.Sources()
		srcs[0].URL = "changed"
		assert.Equal(t, "fake://0", p.Sources()[0].URL, "Sources returns a copy")
	})

	t.Run("Sources win", func(t *testing.T) {
		pids := []int{256}
		p := New(hub.New(hub.Options{}), Options{
			Inputs:  []string{"fake://ignored"},
			Sources: []ingest.Input{{URL: "fake://a", PIDs: pids}},
		})
		pids[0] = 257
		assert.Equal(t, []string{"fake://a"}, p.Inputs())
		assertSources(t, []ingest.Input{{URL: "fake://a", PIDs: []int{256}}}, p.Sources())
	})
}
