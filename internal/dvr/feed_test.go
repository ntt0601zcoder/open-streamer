package dvr

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
)

// stalled opens a recording whose writes to a chunk wait until the returned files are unblocked.
func stalled(t *testing.T) (*recording, *fakeClock, *blockingFiles) {
	t.Helper()
	env, clk := testEnv(t)
	b := newBlocking(true)
	env.fs = b
	rec := open(t, t.TempDir(), env)
	t.Cleanup(b.unblock) // before the close registered by open
	return rec, clk, b
}

// TestOnDrop: the hook is called once per run of drops, at its first.
func TestOnDrop(t *testing.T) {
	env, clk := testEnv(t)
	b := newBlocking(true)
	env.fs = b
	var failing atomic.Bool
	env.tuning.FailWrites = func() error {
		if failing.Load() {
			return syscall.ENOSPC
		}
		return nil
	}
	rec := newRecording("cam", t.TempDir(), env)
	t.Cleanup(func() { closeRec(t, rec) })
	t.Cleanup(b.unblock)
	var mu sync.Mutex
	var calls []string
	rec.setOnDrop(func(reason string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, reason)
	})
	got := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), calls...)
	}
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	for range queueSegs + 3 {
		f.Segment(s.next(2*sec), s.ep)
	}
	assert.Equal(t, uint64(3), rec.info().Dropped.Queue)
	b.unblock()
	drain(t, rec)
	assert.Equal(t, []string{"queue"}, got())

	feed(clk, f, s, 1, 2*sec)
	failing.Store(true)
	feed(clk, f, s, 2, 2*sec)
	drain(t, rec)
	assert.Equal(t, []string{"queue", "write"}, got())
}

// TestSinkNeverBlocks: Segment returns at once with a stalled writer, and drops what does not fit.
func TestSinkNeverBlocks(t *testing.T) {
	rec, clk, b := stalled(t)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	segs := make([]live.SegmentInfo, 1000)
	for i := range segs {
		segs[i] = s.next(2 * sec)
	}
	begin := time.Now()
	for _, g := range segs {
		f.Segment(g, s.ep)
	}
	elapsed := time.Since(begin)
	assert.Less(t, elapsed, time.Second)
	in := rec.info()
	assert.Equal(t, uint64(1000-queueSegs), in.Dropped.Queue)
	b.unblock()
	drain(t, rec)
	assert.Equal(t, uint64(queueSegs), rec.info().Segments)

	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	w, ok := rec.run(queueSegs, queueSegs)
	require.True(t, ok)
	assert.True(t, w.Segs[0].Disc, "the first segment written after the drops")
	w, ok = rec.run(1, queueSegs-1)
	require.True(t, ok)
	for _, sg := range w.Segs {
		assert.False(t, sg.Disc)
	}
}

// bigSeg is a one-track segment whose part is n bytes.
func bigSeg(s *src, n int) live.SegmentInfo {
	g := s.next(2*sec, 0)
	g.Parts[0].Data = make([]byte, n)
	return g
}

// TestQueueFull: the queue holds at most 64 MiB, but always admits a segment into an empty queue.
func TestQueueFull(t *testing.T) {
	rec, _, b := stalled(t)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0)))
	f.Segment(bigSeg(s, 40<<20), s.ep)
	f.Segment(bigSeg(s, 40<<20), s.ep)
	assert.Equal(t, Dropped{Queue: 1}, rec.info().Dropped)
	b.unblock()
	drain(t, rec)
	f.Segment(bigSeg(s, 100<<20), s.ep)
	drain(t, rec)
	in := rec.info()
	assert.Equal(t, uint64(2), in.Segments)
	assert.Equal(t, Dropped{Queue: 1}, in.Dropped)
	assert.Greater(t, in.Bytes, int64(140<<20))
}

// TestQueueHoldsNoTS: what is queued has no TS bytes, by type and by count.
func TestQueueHoldsNoTS(t *testing.T) {
	var walk func(reflect.Type, map[reflect.Type]bool)
	walk = func(ty reflect.Type, seen map[reflect.Type]bool) {
		if seen[ty] {
			return
		}
		seen[ty] = true
		if k := ty.Kind(); k == reflect.Pointer || k == reflect.Slice || k == reflect.Array {
			walk(ty.Elem(), seen)
			return
		}
		if ty.Kind() != reflect.Struct || ty == reflect.TypeFor[Feed]() || ty == reflect.TypeFor[recording]() {
			return
		}
		assert.NotEqual(t, reflect.TypeFor[live.SegmentInfo](), ty)
		assert.NotEqual(t, reflect.TypeFor[live.VariantTS](), ty)
		for i := range ty.NumField() {
			fl := ty.Field(i)
			assert.NotContains(t, []string{"TS", "VariantTS", "ts"}, fl.Name, "%s.%s", ty, fl.Name)
			walk(fl.Type, seen)
		}
	}
	walk(reflect.TypeFor[qItem](), map[reflect.Type]bool{})

	rec, _, b := stalled(t)
	f := rec.begin(Session{Target: 2 * sec, ABR: true}, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	g := s.next(2 * sec)
	g.TS = make([]byte, 1<<20)
	g.VariantTS = []live.VariantTS{{Track: 0, Data: make([]byte, 1<<20)}}
	f.Segment(g, s.ep)
	want := int64(len(g.Parts[0].Data) + len(g.Parts[1].Data) + 2*600)
	rec.mu.Lock()
	assert.Equal(t, want, rec.qBytes)
	rec.mu.Unlock()
	b.unblock()
}

// TestFeedClose: a closed feed is detached and drops later segments silently.
func TestFeedClose(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f1 := rec.begin(twoSec, day)
	f2 := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f1, s, 2, 2*sec)
	assert.True(t, rec.info().Attached)
	f1.Close(StopStreamStopped)
	assert.True(t, rec.info().Attached, "two feeds count as attached until both close")
	f2.Close(StopDVROff)
	in := rec.info()
	assert.False(t, in.Attached)
	assert.False(t, in.Recording)
	feed(clk, f1, s, 2, 2*sec)
	drain(t, rec)
	in = rec.info()
	assert.Equal(t, uint64(2), in.Segments)
	assert.Equal(t, Dropped{}, in.Dropped)
}

// TestTick: a tick syncs on the recording's phase while a feed is attached, and seals once none is.
func TestTick(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 1, 2*sec)
	syncs := func() int {
		n := 0
		for _, r := range idxRecords(t, dir, 0) {
			if r.kind == kindSync {
				n++
			}
		}
		return n
	}
	if rec.phase > 2*time.Second {
		tickNow(t, rec)
		assert.Zero(t, syncs(), "not due before the phase")
	}
	feed(clk, f, s, 5, 2*sec) // 12 s after the open: due
	tickNow(t, rec)
	recs := idxRecords(t, dir, 0)
	assert.Equal(t, byte(kindSync), recs[len(recs)-1].kind)
	assert.Equal(t, 1, syncs())
	tickNow(t, rec)
	assert.Equal(t, 1, syncs(), "the next sync is 10 s later")
	clk.Add(10 * time.Second)
	tickNow(t, rec)
	assert.Equal(t, 2, syncs())

	f.Close(StopStreamStopped)
	drain(t, rec)
	tickNow(t, rec)
	assert.Equal(t, []uint64{0}, chunkIDs(t, dir, "sum"))

	srec, _, _ := stalled(t)
	sf := srec.begin(twoSec, day)
	ss := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	sf.Segment(ss.next(2*sec), ss.ep)
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 100 {
			srec.tick()
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("tick blocked")
	}
}

// TestSyncPhase: recordings opened at one instant sync at different times, each on its own phase: under the
// writer's own ticks, and under Run's cadence (M-10), a Tick every second and a Sweep every 10 s.
func TestSyncPhase(t *testing.T) {
	t.Run("ticks", func(t *testing.T) { syncPhaseTicks(t) })
	t.Run("run cadence", func(t *testing.T) {
		root := t.TempDir()
		clk := newClock(t0)
		l := openLib(t, Options{Dir: root, Now: clk.Now})
		names := []string{"cam", "door"}
		recs := make([]*recording, 0, len(names))
		for _, name := range names {
			r, err := l.Recorder(name)
			require.NoError(t, err)
			rec := libRec(t, l, name)
			waitOpen(t, rec)
			ep := epoch(0, 0, t0.Add(-2*time.Second), vid(0))
			r.Begin(twoSec, day).Segment(seg(0, ep, 0, 2*sec), ep)
			drain(t, rec)
			recs = append(recs, rec)
		}
		first := make([]int, len(recs))
		for step := range 21 {
			clk.Set(t0.Add(time.Duration(step) * time.Second))
			l.Tick()
			if step%10 == 0 {
				l.Sweep(clk.Now())
			}
			for i, rec := range recs {
				drain(t, rec)
				rs := idxRecords(t, filepath.Join(root, names[i]), 0)
				if first[i] == 0 && rs[len(rs)-1].kind == kindSync {
					first[i] = step
				}
			}
		}
		for i, rec := range recs {
			want := int((rec.phase + time.Second - 1) / time.Second)
			assert.Equal(t, want, first[i], names[i])
		}
		assert.NotEqual(t, first[0], first[1], "pick names whose phases fall in different seconds")
	})
}

func syncPhaseTicks(t *testing.T) {
	env, clk := testEnv(t)
	names := []string{"cam", "door"}
	recs := make([]*recording, 0, len(names))
	dirs := make([]string, 0, len(names))
	for _, name := range names {
		dir := t.TempDir()
		rec := newRecording(name, dir, env)
		t.Cleanup(func() { closeRec(t, rec) })
		<-rec.ready()
		recs, dirs = append(recs, rec), append(dirs, dir)
	}
	require.Greater(t, (recs[0].phase - recs[1].phase).Abs(), 200*time.Millisecond, "pick names whose phases differ")
	for _, rec := range recs {
		f := rec.begin(twoSec, day)
		f.Segment(seg(0, epoch(0, 0, t0.Add(-2*time.Second), vid(0)), 0, 2*sec), epoch(0, 0, t0.Add(-2*time.Second), vid(0)))
		drain(t, rec)
	}
	first := make([]time.Duration, len(recs))
	for step := range 101 {
		clk.Set(t0.Add(time.Duration(step) * 100 * time.Millisecond))
		for i, rec := range recs {
			tickNow(t, rec)
			recs := idxRecords(t, dirs[i], 0)
			if first[i] == 0 && recs[len(recs)-1].kind == kindSync {
				first[i] = time.Duration(step) * 100 * time.Millisecond
			}
		}
	}
	for i, rec := range recs {
		want := (rec.phase + 99*time.Millisecond) / (100 * time.Millisecond) * (100 * time.Millisecond)
		assert.Equal(t, want, first[i], names[i])
	}
	assert.NotEqual(t, first[0], first[1])
}

// TestCloseDrains: close writes what is queued and seals; with a stalled writer it returns when its context ends.
func TestCloseDrains(t *testing.T) {
	env, _ := testEnv(t)
	b := newBlocking(true)
	env.fs = b
	dir := t.TempDir()
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	for range 5 {
		f.Segment(s.next(2*sec), s.ep)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, rec.close(ctx), context.DeadlineExceeded)
	b.unblock()
	closeRec(t, rec)
	assert.Equal(t, []uint64{0}, chunkIDs(t, dir, "sum"))
	sum, err := readSummary(dir, 0, osFiles)
	require.NoError(t, err)
	assert.Equal(t, uint64(4), sum.Last)
}

// TestIdleAfterClose: a request posted while the writer is busy, then a close, leaves the writer idle once it ended,
// whichever of the two its select takes first (settle and drain never wait on a writer that is gone).
func TestIdleAfterClose(t *testing.T) {
	rec, _, b := stalled(t)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	f.Segment(s.next(2*sec), s.ep) // the writer stalls on the chunk write
	require.Eventually(t, func() bool { return countFiles(rec.dir, "idx") == 1 }, 10*time.Second, time.Millisecond,
		"the writer is in the chunk's first write")
	rec.setLimits(Limits{RetentionHours: 48})
	closed := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		closed <- rec.close(ctx)
	}()
	require.Eventually(t, rec.stopped, 10*time.Second, time.Millisecond)
	b.unblock() // the request and the stop are both ready when the writer selects again
	require.NoError(t, <-closed)
	assert.True(t, rec.idle())
}

// TestCraftedInitLength: a sealed index whose init span is larger than its .dat is not allocated by the writer (the
// final review's Minor 2): the gap map that needs it is left out, and the segment is recorded.
func TestCraftedInitLength(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	tickNow(t, rec)
	closeRec(t, rec)
	require.Equal(t, []uint64{0}, chunkIDs(t, dir, "sum"))

	var out []byte
	crafted := false
	for _, r := range idxRecords(t, dir, 0) {
		if r.kind == kindTrack && r.k.Track == 1 {
			r.k.Init.Len, crafted = 1<<40, true
		}
		b, err := encodeRecord(&r)
		require.NoError(t, err)
		out = append(out, b...)
	}
	require.True(t, crafted)
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(0, "idx")), out, fileMode))

	rec = open(t, dir, env)
	f = rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, s.end().Add(time.Second), vid(0))), 1, 2*sec) // a0 is a gap: its map is wanted
	f.Close(StopStreamStopped)
	drain(t, rec)
	w, ok := rec.run(3, 3)
	require.True(t, ok, "the segment is recorded")
	assert.NotContains(t, w.Segs[0].Gaps, "a0", "the map whose init cannot be read is left out")
}
