package dvr

import (
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseRequest(t *testing.T) {
	parse := func(raw string) (Request, error) {
		t.Helper()
		q, err := url.ParseQuery(raw)
		require.NoError(t, err)
		return ParseRequest(q)
	}
	for _, c := range []struct {
		raw  string
		want Request
	}{
		{"", Request{Rolling: true, Window: 30 * time.Minute}},
		{"delay=30&window=600", Request{Rolling: true, Delay: 30 * time.Second, Window: 10 * time.Minute}},
		{"delay=31536000&window=7200", Request{Rolling: true, Delay: 31536000 * time.Second, Window: 2 * time.Hour}},
		{"window=1", Request{Rolling: true, Window: time.Second}},
		{"from=1764400000&dur=600", Request{From: time.Unix(1764400000, 0), Dur: 10 * time.Minute}},
		{"from=1764400000", Request{From: time.Unix(1764400000, 0)}},
		{"from=0&dur=21600", Request{From: time.Unix(0, 0), Dur: 6 * time.Hour}},
		{"token=abc", Request{Rolling: true, Window: 30 * time.Minute}},
		{"from=1764400000&token=abc&token=def", Request{From: time.Unix(1764400000, 0)}},
	} {
		got, err := parse(c.raw)
		require.NoError(t, err, c.raw)
		assert.Equal(t, c.want, got, c.raw)
	}
	for _, c := range []struct{ raw, key string }{
		{"delay=-1", "delay"},
		{"delay=1.5", "delay"},
		{"delay=31536001", "delay"},
		{"delay=", "delay"},
		{"delay=030", "delay"},
		{"window=0", "window"},
		{"window=7201", "window"},
		{"dur=0", "dur"},
		{"from=1&dur=0", "dur"},
		{"from=1&dur=21601", "dur"},
		{"from=-1", "from"},
		{"from=abc", "from"},
		{"from=253402300800", "from"},
		{"from=1&delay=0", "delay"},
		{"from=1&window=600", "window"},
		{"dur=60", "dur"},
		{"delay=1&delay=1", "delay"},
		{"from=1&from=2", "from"},
		{"window=60&window=60%0Aevil", "window"},
		{"delay=1%0Aevil", "delay"},
	} {
		_, err := parse(c.raw)
		require.Error(t, err, c.raw)
		msg := err.Error()
		assert.Contains(t, msg, c.key, c.raw)
		assert.NotContains(t, msg, "\n", c.raw)
		assert.NotContains(t, msg, "evil", "the value is never quoted: %s", c.raw)
		assert.True(t, strings.HasPrefix(msg, "dvr: query: "), msg)
	}
}

func TestRequestQuery(t *testing.T) {
	assert.Equal(t, "", Request{Rolling: true, Window: DefaultWindow}.Query())
	assert.Equal(t, "delay=30&window=600", Request{Rolling: true, Delay: 30 * time.Second, Window: 10 * time.Minute}.Query())
	assert.Equal(t, "from=1764400000&dur=600", Request{From: time.Unix(1764400000, 0), Dur: 10 * time.Minute}.Query())
	// What differs from the defaults only, and a range without dur.
	assert.Equal(t, "delay=30", Request{Rolling: true, Delay: 30 * time.Second, Window: DefaultWindow}.Query())
	assert.Equal(t, "window=60", Request{Rolling: true, Window: time.Minute}.Query())
	assert.Equal(t, "from=1764400000", Request{From: time.Unix(1764400000, 0)}.Query())
	// The canonical query parses back to the same request.
	for _, r := range []Request{
		{Rolling: true, Window: DefaultWindow},
		{Rolling: true, Delay: 30 * time.Second, Window: 10 * time.Minute},
		{From: time.Unix(1764400000, 0), Dur: 10 * time.Minute},
	} {
		q, err := url.ParseQuery(r.Query())
		require.NoError(t, err)
		back, err := ParseRequest(q)
		require.NoError(t, err)
		assert.Equal(t, r, back)
	}
}

func TestResolve(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)

	// Nothing recorded: no range resolves; a rolling request is returned as it is.
	_, _, ok := resolve(rec, Request{From: t0, Dur: time.Minute})
	assert.False(t, ok)
	roll := Request{Rolling: true, Delay: time.Minute, Window: DefaultWindow}
	got, redirect, ok := resolve(rec, roll)
	assert.True(t, ok)
	assert.False(t, redirect)
	assert.Equal(t, roll, got)

	// The newest wall end E is half a second past a whole second.
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, time.Unix(1_764_400_000, 500_000_000), vid(0), aud(1)))
	feed(clk, f, s, 5, 2*sec)
	drain(t, rec)
	_, _, e := rec.bounds()
	require.Equal(t, time.Unix(1_764_400_010, 500_000_000), e)
	whole := func(d time.Duration) time.Time {
		from := e.Add(d)
		require.Zero(t, from.Nanosecond())
		return from
	}

	// from E−600.5 s, dur 300: the end is recorded.
	r := Request{From: whole(-600*time.Second - 500*time.Millisecond), Dur: 5 * time.Minute}
	got, redirect, ok = resolve(rec, r)
	assert.True(t, ok)
	assert.False(t, redirect)
	assert.Equal(t, r, got)
	// The end exactly at E is recorded too.
	r = Request{From: whole(-10*time.Second - 500*time.Millisecond), Dur: 10*time.Second + 500*time.Millisecond}
	got, redirect, ok = resolve(rec, r)
	assert.True(t, ok)
	assert.False(t, redirect)
	assert.Equal(t, r, got)

	for _, c := range []struct {
		name string
		r    Request
		dur  time.Duration
	}{
		{"dur past E", Request{From: whole(-600*time.Second - 500*time.Millisecond), Dur: 15 * time.Minute}, 10 * time.Minute},
		{"no dur", Request{From: whole(-100*time.Second - 500*time.Millisecond)}, 100 * time.Second},
		{"no dur, longer than MaxRange", Request{From: whole(-9*time.Hour - 500*time.Millisecond)}, 6 * time.Hour},
	} {
		got, redirect, ok := resolve(rec, c.r)
		require.True(t, ok, c.name)
		assert.True(t, redirect, c.name)
		assert.Equal(t, Request{From: c.r.From, Dur: c.dur}, got, c.name)
	}
	for _, from := range []time.Time{whole(-500 * time.Millisecond), whole(500 * time.Millisecond)} {
		_, _, ok := resolve(rec, Request{From: from})
		assert.False(t, ok, "under 1 s left before E")
		_, _, ok = resolve(rec, Request{From: from, Dur: time.Minute})
		assert.False(t, ok)
	}
}

// gatedWrites returns a FailWrites hook that waits while the gate is armed, so the writer stalls in a chunk write.
func gatedWrites() (hook func() error, arm func(), release func()) {
	var gate atomic.Pointer[chan struct{}]
	hook = func() error {
		if g := gate.Load(); g != nil {
			<-*g
		}
		return nil
	}
	arm = func() {
		g := make(chan struct{})
		gate.Store(&g)
	}
	release = func() {
		if g := gate.Swap(nil); g != nil {
			close(*g)
		}
	}
	return hook, arm, release
}

func TestRangeIsFinal(t *testing.T) {
	env, clk := testEnv(t)
	hook, arm, release := gatedWrites()
	env.tuning.FailWrites = hook
	t.Cleanup(release) // before the recording's close, which waits for the writer
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 20, 2*sec)
	drain(t, rec)
	_, _, e := rec.bounds()

	// A range reaching 60 s past E.
	from := time.Unix(e.Unix()-20, 0)
	final, redirect, ok := resolve(rec, Request{From: from, Dur: 80 * time.Second})
	require.True(t, ok)
	require.True(t, redirect)
	require.Equal(t, Request{From: from, Dur: 20 * time.Second}, final)

	type read struct {
		first, last uint64
		v0, a0, idx string
	}
	readNow := func() read {
		t.Helper()
		first, last, ok := selectRun(rec, final, clk.Now())
		require.True(t, ok)
		w, ok := rec.run(first, last)
		require.True(t, ok)
		return read{
			first, last,
			string(buildRendition(w, "v0", true)), string(buildRendition(w, "a0", true)),
			string(buildMaster(w, final.Query(), "")),
		}
	}
	want := readNow()
	require.NotEmpty(t, want.v0)

	// A segment the writer is writing, and one in its queue.
	arm()
	for range 2 {
		g := s.next(2 * sec)
		clk.Set(s.end())
		f.Segment(g, s.ep)
	}
	require.Eventually(t, func() bool {
		rec.mu.Lock()
		defer rec.mu.Unlock()
		return len(rec.queue) == 2 // the first is being written: it counts until it is handled
	}, 10*time.Second, time.Millisecond)
	assert.Equal(t, want, readNow(), "while a segment is in the writer's queue")
	release()
	drain(t, rec)

	feed(clk, f, s, 10, 2*sec)
	drain(t, rec)
	_, next, _ := rec.bounds()
	require.Equal(t, uint64(32), next)
	assert.Equal(t, want, readNow(), "after 10 more segments")
}

// selectRec records two sessions of 30 s segments on whole-second walls, with a 10 min hole between them, 40 min in
// all, and moves the floor 5 min in: session 1 is seq 0–29 (0:00 to 15:00), session 2 seq 30–59 (25:00 to 40:00), the
// floor seq 10 (5:00).
func selectRec(t *testing.T) (*recording, time.Time) {
	t.Helper()
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	b0 := time.Unix(1_764_400_000, 0)
	f := rec.begin(twoSec, hour)
	s := newSrc(epoch(0, 0, b0, vid(0), aud(1)))
	feed(clk, f, s, 30, 30*sec)
	f.Close(StopStreamRestarted)
	f = rec.begin(twoSec, hour)
	s = newSrc(epoch(0, 0, b0.Add(25*time.Minute), vid(0), aud(1)))
	feed(clk, f, s, 30, 30*sec)
	drain(t, rec)
	rec.sweep(b0.Add(65*time.Minute + time.Second))
	floor, next, _ := rec.bounds()
	require.Equal(t, uint64(10), floor)
	require.Equal(t, uint64(60), next)
	return rec, b0
}

func TestSelect(t *testing.T) {
	rec, b0 := selectRec(t)
	at := func(d time.Duration) time.Time { return b0.Add(d) }
	type run struct{ first, last uint64 }
	pick := func(r Request, now time.Time) (run, bool) {
		first, last, ok := selectRun(rec, r, now)
		return run{first, last}, ok
	}
	rolling := func(delay, window time.Duration) Request {
		return Request{Rolling: true, Delay: delay, Window: window}
	}
	rng := func(from, dur time.Duration) Request { return Request{From: at(from), Dur: dur} }

	for _, c := range []struct {
		name string
		r    Request
		now  time.Time
		want run
	}{
		// now − 30 min is 2:00, below the floor; seq 43 ends at 32:00, the edge, and seq 44 after it.
		{"rolling default", rolling(0, DefaultWindow), at(32 * time.Minute), run{10, 43}},
		{"rolling, the edge inside a segment", rolling(0, DefaultWindow), at(32*time.Minute + 15*time.Second), run{10, 43}},
		{"rolling default after the end", rolling(0, DefaultWindow), at(50 * time.Minute), run{30, 59}},
		{"rolling delay 15 min, window 5 min", rolling(15*time.Minute, 5*time.Minute), at(45 * time.Minute), run{30, 39}},
		{"range inside session 1", rng(7*time.Minute+10*time.Second, time.Minute), time.Time{}, run{14, 16}},
		{"range across the hole", rng(14*time.Minute, 12*time.Minute), time.Time{}, run{28, 31}},
		{"range from below the floor", rng(time.Minute, 10*time.Minute), time.Time{}, run{10, 21}},
		{"range to the end", rng(39*time.Minute, time.Hour), time.Time{}, run{58, 59}},
	} {
		got, ok := pick(c.r, c.now)
		require.True(t, ok, c.name)
		assert.Equal(t, c.want, got, c.name)
	}
	for _, c := range []struct {
		name string
		r    Request
		now  time.Time
	}{
		{"rolling, the edge inside the hole", rolling(0, time.Minute), at(20 * time.Minute)},
		{"rolling, everything in the future", rolling(0, time.Minute), at(-time.Hour)},
		{"rolling, nothing ended yet", rolling(0, time.Minute), at(5*time.Minute + 10*time.Second)},
		{"range inside the hole", rng(16*time.Minute, 5*time.Minute), time.Time{}},
		{"range before the floor", rng(time.Minute, 2*time.Minute), time.Time{}},
		{"range before the oldest", rng(-time.Hour, 30*time.Minute), time.Time{}},
		{"range after the newest", rng(41*time.Minute, time.Minute), time.Time{}},
		{"range not final", Request{From: at(7 * time.Minute)}, time.Time{}},
	} {
		_, ok := pick(c.r, c.now)
		assert.False(t, ok, c.name)
	}

	// The run across the hole: session 2's first segment opens a discontinuity.
	w, ok := rec.run(28, 31)
	require.True(t, ok)
	assert.False(t, w.Segs[1].Disc)
	assert.True(t, w.Segs[2].Disc)
	// The range inside session 1: first and last reach past it.
	from, _, _ := rec.walls(14)
	_, to, _ := rec.walls(16)
	assert.True(t, from.Before(at(7*time.Minute+10*time.Second)))
	assert.True(t, to.After(at(8*time.Minute+10*time.Second)))
}

// TestSelectIsARun: a session whose second period's walls overlap the first period's tail by 300 ms. Wherever a bound
// falls in the overlap, the selection is one interval of seq, and each playlist entry is its seq.
func TestSelectIsARun(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	w0 := time.Unix(1_764_400_000, 100_000_000)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, w0, vid(0), aud(1)))
	feed(clk, f, s, 5, 2*sec) // seq 0–4, 0.1 to 10.1 s
	tail := s.end()
	s = newSrc(epoch(1, s.pts, tail.Add(-300*time.Millisecond), vid(0), aud(1)))
	feed(clk, f, s, 5, 2*sec) // seq 5–9, from 9.8 s
	drain(t, rec)
	from5, _, _ := rec.walls(5)
	require.Equal(t, tail.Add(-300*time.Millisecond), from5, "the second period overlaps the first")

	sec10 := time.Unix(1_764_400_010, 0) // inside the overlap
	for _, c := range []struct {
		name        string
		r           Request
		now         time.Time
		first, last uint64
	}{
		{"rolling edge inside the overlap", Request{Rolling: true, Window: time.Minute}, sec10, 0, 3},
		{"rolling edge at the overlapping segment's end", Request{Rolling: true, Window: time.Minute}, from5.Add(2 * time.Second), 0, 5},
		{"range end inside the overlap", Request{From: w0.Truncate(time.Second), Dur: 10 * time.Second}, time.Time{}, 0, 5},
		{"range start inside the overlap", Request{From: sec10, Dur: 4 * time.Second}, time.Time{}, 4, 7},
	} {
		first, last, ok := selectRun(rec, c.r, c.now)
		require.True(t, ok, c.name)
		assert.Equal(t, [2]uint64{c.first, c.last}, [2]uint64{first, last}, c.name)
		w, ok := rec.run(first, last)
		require.True(t, ok, c.name)
		pl := parseMedia(t, buildRendition(w, "v0", !c.r.Rolling))
		require.Len(t, pl.Segments, int(last-first+1), c.name)
		assert.Equal(t, first, pl.MediaSequence, c.name)
		for i, sg := range w.Segs {
			assert.Equal(t, first+uint64(i), sg.Seq, c.name)
			assert.Equal(t, "0-"+itoa(first+uint64(i))+".m4s", pl.Segments[i].URI, c.name)
		}
	}
}
