package dvr

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var hour = Limits{RetentionHours: 1}

// logSink keeps every log record as one line: its message and its attributes.
type logSink struct {
	mu    sync.Mutex
	lines []string
}

func (s *logSink) Enabled(context.Context, slog.Level) bool { return true }

func (s *logSink) Handle(_ context.Context, r slog.Record) error {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		b.WriteString(" " + a.Key + "=" + a.Value.String())
		return true
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lines = append(s.lines, b.String())
	return nil
}

func (s *logSink) WithAttrs([]slog.Attr) slog.Handler { return s }
func (s *logSink) WithGroup(string) slog.Handler      { return s }

// count returns how many lines contain sub.
func (s *logSink) count(sub string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, l := range s.lines {
		if strings.Contains(l, sub) {
			n++
		}
	}
	return n
}

func (s *logSink) all() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(s.lines, "\n")
}

// countFiles counts the files of dir with that extension, without failing the test (for require.Eventually).
func countFiles(dir, ext string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), "."+ext) {
			n++
		}
	}
	return n
}

// kinds returns the records of one kind.
func kinds(rs []record, kind byte) []record {
	var out []record
	for _, r := range rs {
		if r.kind == kind {
			out = append(out, r)
		}
	}
	return out
}

// shortChunks returns an environment whose chunks rotate every 4 s of wall: two 2 s segments a chunk.
func shortChunks(t *testing.T) (recEnv, *fakeClock) {
	t.Helper()
	env, clk := testEnv(t)
	env.tuning.ChunkSpan = 4 * time.Second
	return env, clk
}

// sealedSix records six 2 s segments in chunks 0, 2 and 4, closes the feed and seals.
func sealedSix(t *testing.T, rec *recording, clk *fakeClock, lim Limits) {
	t.Helper()
	f := rec.begin(twoSec, lim)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 6, 2*sec)
	f.Close(StopStreamStopped)
	tickNow(t, rec)
	require.Equal(t, []uint64{0, 2, 4}, chunkIDs(t, rec.dir, "sum"))
}

// TestSweepByAge: the floor moves past every segment that ended before now − retention, segment-precise, and the
// chunks wholly below it are deleted at once when nothing was served.
func TestSweepByAge(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, hour)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 180, 60*sec) // 3 h of 1 min segments: chunks 0, 60 and 120 (open)
	require.Equal(t, []uint64{0, 60, 120}, chunkIDs(t, dir, "idx"))
	before := rec.info()
	cuts := rec.cutCount()

	now := t0.Add(3*time.Hour + 30*time.Minute + 30*time.Second) // cutoff: 2 h 30 min 30 s
	assert.False(t, rec.sweep(now))
	floor, next, _ := rec.bounds()
	assert.Equal(t, uint64(150), floor, "segment 149 ended at 2 h 30 min, before the cutoff; 150 ends after it")
	assert.Equal(t, uint64(180), next)
	_, ok := rec.run(149, 150)
	assert.False(t, ok, "a run reaching below the floor is gone")
	w, ok := rec.run(150, 179)
	require.True(t, ok)
	require.Len(t, w.Segs, 30)
	cutoff := now.Add(-time.Hour)
	for _, sg := range w.Segs {
		assert.True(t, wallOf(w.Periods[sg.Period], sg.End).After(cutoff))
	}
	assert.Equal(t, []uint64{120}, chunkIDs(t, dir, "idx"))
	assert.Equal(t, []uint64{120}, chunkIDs(t, dir, "dat"))
	assert.Empty(t, chunkIDs(t, dir, "sum"), "state.json is above them: no witness is kept")
	assert.Len(t, kinds(idxRecords(t, dir, 120), kindSegment), 60, "the open chunk is untouched")

	after := rec.info()
	assert.Less(t, after.Bytes, before.Bytes)
	assert.Equal(t, uint64(30), after.Segments)
	assert.Equal(t, micro(t0.Add(150*time.Minute)), after.Oldest, "the floor's segment starts the archive")
	assert.Equal(t, before.Newest, after.Newest)
	assert.Equal(t, uint64(150), rec.stats().retiredAge)
	assert.Positive(t, rec.stats().deleted)
	assert.Greater(t, rec.cutCount(), cuts)
	seq, ok := rec.seek(t0)
	require.True(t, ok)
	assert.Equal(t, uint64(150), seq, "a seek before the floor lands on it")
	_, _, ok = rec.locatePart(0, 10)
	assert.False(t, ok, "a deleted chunk's parts are gone")
}

// TestTargetDurationAfterSweep (I-5): run is gone below the floor; EXT-X-TARGETDURATION is not lowered after the
// long segment's chunk is deleted, until a reopen.
func TestTargetDurationAfterSweep(t *testing.T) {
	dir := t.TempDir()
	env, clk := shortChunks(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, hour)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 1, 54*sec/10)
	feed(clk, f, s, 4, 2*sec)
	require.Equal(t, []uint64{0, 1, 3}, chunkIDs(t, dir, "idx"))
	w, ok := rec.run(1, 4)
	require.True(t, ok)
	assert.Equal(t, 5, w.TargetDur)

	rec.sweep(t0.Add(time.Hour + 6*time.Second)) // segment 0 ended at 5.4 s
	_, ok = rec.run(0, 1)
	assert.False(t, ok, "gone")
	assert.Equal(t, []uint64{1, 3}, chunkIDs(t, dir, "idx"))
	w, ok = rec.run(1, 4)
	require.True(t, ok)
	assert.Equal(t, 5, w.TargetDur, "never lowered while the process runs")

	f.Close(StopStreamStopped)
	closeRec(t, rec)
	rec = open(t, dir, env)
	w, ok = rec.run(1, 4)
	require.True(t, ok)
	assert.Equal(t, 2, w.TargetDur, "after a reopen, from what is listed")
}

// TestSweepBySize: while the bytes at or above the floor exceed the cap, the oldest sealed chunk is retired; the
// open chunk never is.
func TestSweepBySize(t *testing.T) {
	dir := t.TempDir()
	env, clk := shortChunks(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 7, 2*sec) // chunks 0, 2, 4, and 6 open
	require.Equal(t, []uint64{0, 2, 4}, chunkIDs(t, dir, "sum"))
	total := rec.info().Bytes
	s0, err := readSummary(dir, 0, osFiles)
	require.NoError(t, err)

	rec.setLimits(Limits{RetentionHours: 24, MaxBytes: total - 1})
	rec.sweep(clk.Now())
	floor, _, _ := rec.bounds()
	assert.Equal(t, uint64(2), floor)
	assert.Equal(t, []uint64{2, 4, 6}, chunkIDs(t, dir, "idx"))
	assert.Equal(t, total-s0.Bytes, rec.info().Bytes)
	assert.Equal(t, uint64(2), rec.stats().retiredSize)
	assert.Zero(t, rec.stats().retiredAge)

	rec.setLimits(Limits{RetentionHours: 24, MaxBytes: 1})
	rec.sweep(clk.Now())
	floor, _, _ = rec.bounds()
	assert.Equal(t, uint64(6), floor, "the open chunk alone exceeds the cap and stays")
	assert.Equal(t, []uint64{6}, chunkIDs(t, dir, "idx"))
	assert.Equal(t, uint64(1), rec.info().Segments)
	assert.Equal(t, uint64(6), rec.stats().retiredSize)
}

// graceCase records three sealed chunks, notes what serve says was served, retires chunk 0 by size at now1 and
// returns now1.
func graceCase(t *testing.T, serve func(*recording)) (*recording, time.Time) {
	t.Helper()
	dir := t.TempDir()
	env, clk := shortChunks(t)
	rec := open(t, dir, env)
	sealedSix(t, rec, clk, day)
	serve(rec)
	rec.setLimits(Limits{RetentionHours: 24, MaxBytes: rec.info().Bytes - 1})
	now1 := clk.Now()
	rec.sweep(now1)
	floor, _, _ := rec.bounds()
	require.Equal(t, uint64(2), floor, "the floor moved at once")
	return rec, now1
}

// TestSweepGrace: a retired chunk stays on disk, its parts found, for one target plus the longest rolling span
// served (or the longest range, at most 15 min); with nothing served it goes in the same sweep.
func TestSweepGrace(t *testing.T) {
	present := func(rec *recording) bool {
		_, err := os.Stat(filepath.Join(rec.dir, chunkName(0, "dat")))
		return err == nil
	}
	t.Run("rolling", func(t *testing.T) {
		rec, now1 := graceCase(t, func(r *recording) { r.served(30*time.Minute, true) })
		assert.True(t, present(rec))
		path, sp, ok := rec.locatePart(0, 0)
		require.True(t, ok, "a retired chunk's part is found in its grace")
		assert.Equal(t, chunkName(0, "dat"), filepath.Base(path))
		assert.Len(t, readPath(t, path, sp), int(sp.Len))
		_, ok = rec.run(0, 1)
		assert.False(t, ok, "but it is not listed")
		_, _, ok = rec.locateInit(context.Background(), 0, 0)
		assert.True(t, ok)

		rec.sweep(now1.Add(30*time.Minute + 2*time.Second - time.Microsecond))
		assert.True(t, present(rec))
		rec.sweep(now1.Add(30*time.Minute + 2*time.Second))
		assert.False(t, present(rec))
		_, _, ok = rec.locatePart(0, 0)
		assert.False(t, ok)
	})
	t.Run("range", func(t *testing.T) {
		rec, now1 := graceCase(t, func(r *recording) { r.served(2*time.Hour, false) })
		rec.sweep(now1.Add(15*time.Minute + 2*time.Second - time.Microsecond))
		assert.True(t, present(rec))
		rec.sweep(now1.Add(15*time.Minute + 2*time.Second))
		assert.False(t, present(rec), "a range adds at most 15 min")
	})
	t.Run("nothing served", func(t *testing.T) {
		rec, _ := graceCase(t, func(*recording) {})
		assert.False(t, present(rec), "deleted in the same sweep")
	})
}

// TestSweepDeletesOnFullDisk: with every create, write and rename failing, the sweep still deletes, leaves no
// temp file, and the counters after a reopen are above every deleted chunk's.
func TestSweepDeletesOnFullDisk(t *testing.T) {
	dir := t.TempDir()
	env, clk := shortChunks(t)
	ff := newFailing(nil)
	env.fs = ff
	rec := open(t, dir, env)
	sealedSix(t, rec, clk, hour)
	last, err := readSummary(dir, 4, osFiles)
	require.NoError(t, err)
	before := rec.info().Bytes

	ff.set(func(op, _ string, _ int) bool { return op == "create" || op == "write" || op == "rename" })
	f := rec.begin(twoSec, hour) // a new session on a full disk: dropped
	feed(clk, f, newSrc(epoch(0, 0, clk.Now(), vid(0), aud(1))), 2, 2*sec)
	assert.Positive(t, rec.info().Dropped.Write)
	f.Close(StopStreamStopped)

	rec.sweep(t0.Add(2 * time.Hour))
	assert.Empty(t, chunkIDs(t, dir, "dat"))
	assert.Empty(t, chunkIDs(t, dir, "idx"))
	assert.Less(t, rec.info().Bytes, before)
	assert.Zero(t, rec.info().Bytes)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.NotEqual(t, ".tmp", filepath.Ext(e.Name()), e.Name())
	}
	closeRec(t, rec)

	ff.set(nil)
	rec = open(t, dir, env)
	_, next, _ := rec.bounds()
	assert.GreaterOrEqual(t, next, last.Next.Seq)
	f = rec.begin(twoSec, hour)
	feed(clk, f, newSrc(epoch(0, 0, clk.Now(), vid(0), aud(1))), 1, 2*sec)
	w, ok := rec.run(next, next)
	require.True(t, ok)
	for _, p := range w.Segs[0].Parts {
		assert.GreaterOrEqual(t, p.N, last.Next.N[p.Track], "track %d", p.Track)
	}
}

// TestSweepKeepsWitness: when state.json could never be written, the newest summary of the deleted chunks stays
// as the counters' witness, until a state.json at or above it is written.
func TestSweepKeepsWitness(t *testing.T) {
	dir := t.TempDir()
	env, clk := shortChunks(t)
	var stateFails atomic.Bool
	stateFails.Store(true)
	env.fs = newFailing(func(op, name string, _ int) bool {
		return op == "create" && strings.HasPrefix(filepath.Base(name), stateFile) && stateFails.Load()
	})
	rec := open(t, dir, env)
	sealedSix(t, rec, clk, hour)
	_, err := os.Stat(filepath.Join(dir, stateFile))
	require.ErrorIs(t, err, os.ErrNotExist)
	w4, err := readSummary(dir, 4, osFiles)
	require.NoError(t, err)

	now := t0.Add(2 * time.Hour)
	assert.False(t, rec.sweep(now), "the witness is left")
	assert.Equal(t, []uint64{4}, chunkIDs(t, dir, "sum"))
	assert.Empty(t, chunkIDs(t, dir, "idx"))
	assert.Empty(t, chunkIDs(t, dir, "dat"))
	in := rec.info()
	assert.Zero(t, in.Segments)
	assert.True(t, in.Oldest.IsZero())
	assert.True(t, in.Newest.IsZero())
	assert.Equal(t, Timeline{Ranges: []Range{}, Gaps: []Gap{}}, rec.timeline(time.Time{}, time.Time{}, 0))
	closeRec(t, rec)

	rec = open(t, dir, env)
	_, next, _ := rec.bounds()
	assert.Equal(t, w4.Next.Seq, next, "a reopen hands out numbers above the witness")
	assert.False(t, rec.sweep(now))
	assert.Equal(t, []uint64{4}, chunkIDs(t, dir, "sum"))

	stateFails.Store(false)
	rec.sweep(now) // asks the writer for state.json
	drain(t, rec)
	_, err = os.Stat(filepath.Join(dir, stateFile))
	require.NoError(t, err)
	assert.True(t, rec.sweep(now), "nothing is left")
	assert.Empty(t, chunkIDs(t, dir, "sum"))

	f := rec.begin(twoSec, hour)
	feed(clk, f, newSrc(epoch(0, 0, clk.Now(), vid(0), aud(1))), 1, 2*sec)
	w, ok := rec.run(next, next)
	require.True(t, ok)
	for _, p := range w.Segs[0].Parts {
		assert.GreaterOrEqual(t, p.N, w4.Next.N[p.Track])
	}
}

// TestSweepRemoveFails: a .dat that cannot be removed leaves the chunk unlisted, is logged once, and goes at the
// next sweep.
func TestSweepRemoveFails(t *testing.T) {
	dir := t.TempDir()
	env, clk := shortChunks(t)
	var once atomic.Bool
	env.fs = newFailing(func(op, name string, _ int) bool {
		return op == "remove" && strings.HasSuffix(name, ".dat") && once.CompareAndSwap(false, true)
	})
	sink := &logSink{}
	env.log = slog.New(sink)
	rec := open(t, dir, env)
	sealedSix(t, rec, clk, hour)

	now := t0.Add(time.Hour + 5*time.Second) // chunk 0 ended at 4 s
	rec.sweep(now)
	floor, _, _ := rec.bounds()
	assert.Equal(t, uint64(2), floor)
	_, ok := rec.run(0, 1)
	assert.False(t, ok, "unlisted")
	assert.Equal(t, []uint64{0, 2, 4}, chunkIDs(t, dir, "dat"))
	assert.Equal(t, []uint64{2, 4}, chunkIDs(t, dir, "idx"))
	assert.Equal(t, 1, sink.count("could not be deleted"))
	assert.NotContains(t, sink.all(), dir, "no path in a log line")

	rec.sweep(now)
	assert.Equal(t, []uint64{2, 4}, chunkIDs(t, dir, "dat"))
	assert.Equal(t, []uint64{2, 4}, chunkIDs(t, dir, "sum"))
	assert.Equal(t, 1, sink.count("could not be deleted"))
}

// TestSweepIndexStuck: an .idx that cannot be removed (a file open on Windows) stops the delete before anything else
// goes, so a restart lists the intact chunk again, recovers nothing and skips no number; the next sweep deletes it.
func TestSweepIndexStuck(t *testing.T) {
	dir := t.TempDir()
	env, clk := shortChunks(t)
	ff := newFailing(func(op, name string, _ int) bool { return op == "remove" && strings.HasSuffix(name, ".idx") })
	env.fs = ff
	rec := open(t, dir, env)
	sealedSix(t, rec, clk, hour)
	last, err := readSummary(dir, 4, osFiles)
	require.NoError(t, err)
	now := t0.Add(time.Hour + 5*time.Second)
	rec.sweep(now)
	_, ok := rec.run(0, 1)
	assert.False(t, ok)
	for _, ext := range []string{"idx", "dat", "sum"} {
		assert.Equal(t, []uint64{0, 2, 4}, chunkIDs(t, dir, ext), ext)
	}
	closeRec(t, rec)

	env.fs = osFiles
	rec = open(t, dir, env)
	assert.Zero(t, rec.stats().recoveries)
	floor, next, _ := rec.bounds()
	assert.Equal(t, uint64(0), floor, "listed again until the next sweep")
	assert.Equal(t, last.Next.Seq, next)
	f := rec.begin(twoSec, hour)
	feed(clk, f, newSrc(epoch(0, 0, clk.Now(), vid(0), aud(1))), 1, 2*sec)
	w, ok := rec.run(next, next)
	require.True(t, ok)
	for _, p := range w.Segs[0].Parts {
		assert.Equal(t, last.Next.N[p.Track], p.N, "no skip: the chunk was never taken for a crashed one")
	}
	rec.sweep(now)
	assert.NotContains(t, chunkIDs(t, dir, "idx"), uint64(0))
	assert.NotContains(t, chunkIDs(t, dir, "sum"), uint64(0))
}

// TestSweepStoppedStream: a recording with no feed and no Recorder ages out entirely, and its directory goes.
func TestSweepStoppedStream(t *testing.T) {
	root := t.TempDir()
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, hour)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 3, 2*sec)
	f.Close(StopStreamStopped)
	require.NoError(t, l.Close())

	clk.Set(t0.Add(2 * time.Hour))
	l = openLib(t, Options{Dir: root, Now: clk.Now})
	l.Sweep(clk.Now()) // starts the open
	waitOpen(t, libRec(t, l, "cam"))
	l.Sweep(clk.Now())
	_, err = os.Stat(filepath.Join(root, "cam"))
	require.ErrorIs(t, err, os.ErrNotExist)
	_, ok := l.Info(context.Background(), "cam")
	assert.False(t, ok)
}

// TestEmptyRecordingKeptWhileHeld: a recording a Recorder was handed out for is emptied by retention, but its
// directory stays, and the next segment is written.
func TestEmptyRecordingKeptWhileHeld(t *testing.T) {
	root := t.TempDir()
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, hour)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	rec := libRec(t, l, "cam")

	clk.Add(2 * time.Hour) // no segment for 2 h, the feed attached
	l.Sweep(clk.Now())     // the floor passes the open chunk: the writer is asked to seal it
	drain(t, rec)
	l.Sweep(clk.Now())
	dir := filepath.Join(root, "cam")
	assert.Empty(t, chunkIDs(t, dir, "idx"))
	assert.Empty(t, chunkIDs(t, dir, "sum"))
	in, ok := l.Info(context.Background(), "cam")
	require.True(t, ok)
	assert.Zero(t, in.Segments)
	assert.DirExists(t, dir)

	g := s.next(2 * sec)
	f.Segment(g, s.ep)
	drain(t, rec)
	in, ok = l.Info(context.Background(), "cam")
	require.True(t, ok)
	assert.Equal(t, uint64(1), in.Segments)
	_, next, _ := rec.bounds()
	_, ok = rec.run(next-1, next-1)
	assert.True(t, ok)
}

// TestSweepClockBack: a sweep with a clock stepped back deletes nothing and moves nothing back.
func TestSweepClockBack(t *testing.T) {
	dir := t.TempDir()
	env, clk := shortChunks(t)
	rec := open(t, dir, env)
	sealedSix(t, rec, clk, hour)
	rec.served(30*time.Minute, true)
	now := t0.Add(time.Hour + 5*time.Second)
	rec.sweep(now)
	floor, _, _ := rec.bounds()
	require.Equal(t, uint64(2), floor)

	assert.NotPanics(t, func() { rec.sweep(now.Add(-time.Hour)) })
	floor, _, _ = rec.bounds()
	assert.Equal(t, uint64(2), floor)
	assert.Equal(t, []uint64{0, 2, 4}, chunkIDs(t, dir, "dat"), "nothing deleted")
	_, _, ok := rec.locatePart(0, 0)
	assert.True(t, ok)

	rec.sweep(now.Add(31 * time.Minute))
	assert.Equal(t, []uint64{2, 4}, chunkIDs(t, dir, "dat"))
}

// TestSweepRacesReader: readers running while the sweep deletes get the data or ok false, never a torn window.
func TestSweepRacesReader(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	env.tuning.ChunkSpan = 10 * time.Second
	rec := open(t, dir, env)
	sealed := func() {
		f := rec.begin(twoSec, hour)
		feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 60, 2*sec)
		f.Close(StopStreamStopped)
		tickNow(t, rec)
	}
	sealed()

	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for g := range 4 {
		wg.Go(func() {
			rng := rand.New(rand.NewPCG(uint64(g), 7))
			for ctx.Err() == nil {
				first := uint64(rng.IntN(60))
				last := first + uint64(rng.IntN(int(60-first)))
				if w, ok := rec.run(first, last); ok {
					if assert.Len(t, w.Segs, int(last-first+1)) {
						for i, s := range w.Segs {
							assert.Equal(t, first+uint64(i), s.Seq)
						}
					}
				}
				if from, to, ok := rec.walls(first); ok {
					assert.True(t, to.After(from))
				}
				if path, sp, ok := rec.locatePart(rng.IntN(2), first); ok {
					assert.NotEmpty(t, path)
					assert.Positive(t, sp.Len)
				}
				_, _ = rec.seek(t0.Add(time.Duration(first) * 2 * time.Second))
				_ = rec.timeline(time.Time{}, time.Time{}, 0)
			}
		})
	}
	for step := range 62 {
		rec.sweep(t0.Add(time.Hour + time.Duration(step)*2*time.Second))
	}
	cancel()
	wg.Wait()
	assert.Empty(t, chunkIDs(t, dir, "dat"))
}

// TestDisableKeepsRetention: a stream no longer named by Configure (DVR off, or removed) keeps its recording until
// it ages out by the hours it was recorded under.
func TestDisableKeepsRetention(t *testing.T) {
	root := t.TempDir()
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now})
	two := Limits{RetentionHours: 48}
	l.Configure(map[string]Stream{"cam": {Limits: two}})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, two)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 5, 2*sec)
	f.Close(StopDVROff)
	rec := libRec(t, l, "cam")
	l.Tick()
	drain(t, rec)
	dir := filepath.Join(root, "cam")
	require.NotEmpty(t, chunkIDs(t, dir, "sum"))

	l.Configure(map[string]Stream{})
	l.Sweep(t0.Add(25 * time.Hour))
	assert.NotEmpty(t, chunkIDs(t, dir, "sum"))
	assert.Equal(t, uint64(5), rec.info().Segments)
	l.Sweep(t0.Add(49 * time.Hour))
	assert.Empty(t, chunkIDs(t, dir, "sum"))
	assert.Empty(t, chunkIDs(t, dir, "dat"))
	assert.Zero(t, rec.info().Segments)
}

// TestSkippedStreamKeepsRetention: a recording Configure never names ages by its own limits.json.
func TestSkippedStreamKeepsRetention(t *testing.T) {
	root := t.TempDir()
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, Limits{RetentionHours: 72})
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 3, 2*sec)
	f.Close(StopStreamStopped)
	require.NoError(t, l.Close())

	l = openLib(t, Options{Dir: root, Now: clk.Now})
	l.Configure(map[string]Stream{"other": {Limits: hour}})
	l.Sweep(t0.Add(24 * time.Hour))
	rec := libRec(t, l, "cam")
	waitOpen(t, rec)
	for _, h := range []time.Duration{24, 71} {
		l.Sweep(t0.Add(h * time.Hour))
		assert.Equal(t, uint64(3), rec.info().Segments, "%d h", h)
	}
	assert.Equal(t, 72, rec.limits().RetentionHours)
}

// TestLowerRetentionApplies: Configure naming a stream with fewer hours makes the recording age by them, and
// limits.json says so.
func TestLowerRetentionApplies(t *testing.T) {
	root := t.TempDir()
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, Limits{RetentionHours: 48})
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 3, 2*sec)
	f.Close(StopStreamStopped)
	rec := libRec(t, l, "cam")
	l.Tick()
	drain(t, rec)

	l.Configure(map[string]Stream{"cam": {Limits: hour}})
	drain(t, rec)
	l.Sweep(t0.Add(2 * time.Hour))
	assert.Zero(t, rec.info().Segments)
	b, err := os.ReadFile(filepath.Join(root, "cam", limitsFile))
	require.NoError(t, err)
	lim, ok := decodeLimits(b)
	require.True(t, ok)
	assert.Equal(t, 1, lim.RetentionHours)
}

// TestSweepFinishesCutDelete: a delete cut short after the .idx went (a crash) leaves a summary that the open takes
// for counters only, never for a crashed chunk; the next sweep removes the rest, however young.
func TestSweepFinishesCutDelete(t *testing.T) {
	dir := t.TempDir()
	env, clk := shortChunks(t)
	rec := open(t, dir, env)
	sealedSix(t, rec, clk, hour)
	last, err := readSummary(dir, 4, osFiles)
	require.NoError(t, err)
	closeRec(t, rec)
	require.NoError(t, os.Remove(filepath.Join(dir, chunkName(0, "idx"))))

	rec = open(t, dir, env)
	assert.Zero(t, rec.stats().recoveries)
	floor, next, _ := rec.bounds()
	assert.Equal(t, uint64(2), floor, "not listed")
	assert.Equal(t, last.Next.Seq, next)
	assert.Equal(t, uint64(4), rec.info().Segments)
	rec.sweep(clk.Now())
	assert.Equal(t, []uint64{2, 4}, chunkIDs(t, dir, "dat"))
	assert.Equal(t, []uint64{2, 4}, chunkIDs(t, dir, "sum"))
	floor, _, _ = rec.bounds()
	assert.Equal(t, uint64(2), floor)
}
