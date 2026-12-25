package dvr

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
)

// micro is t floored to the microsecond, as the recording keeps walls.
func micro(t time.Time) time.Time { return time.UnixMicro(t.UnixMicro()) }

var twoSec = Session{Target: 2 * sec}

var day = Limits{RetentionHours: 24}

// TestRecordAndReopen records one session of 100 segments and reads it back after a reopen.
func TestRecordAndReopen(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	fed := make([]live.SegmentInfo, 0, 100)
	for i := range 100 {
		g := s.next(2 * sec)
		g.Discontinuity = i == 40 || i == 70
		clk.Set(s.end())
		f.Segment(g, s.ep)
		settle(rec)
		fed = append(fed, g)
	}
	drain(t, rec)
	f.Close(StopStreamStopped)
	closeRec(t, rec)
	before := rec.info()

	rec = open(t, dir, env)
	in := rec.info()
	assert.Equal(t, uint64(100), in.Segments)
	assert.Equal(t, before.Bytes, in.Bytes)
	assert.Positive(t, in.Bytes)
	tl := rec.timeline(time.Time{}, time.Time{}, 1000)
	assert.Equal(t, Timeline{
		Oldest: micro(t0), Newest: micro(s.end()), Ranges: []Range{{From: micro(t0), To: micro(s.end())}}, Gaps: []Gap{},
	}, tl)

	floor, next, newest := rec.bounds()
	assert.Equal(t, uint64(0), floor)
	assert.Equal(t, uint64(100), next)
	assert.Equal(t, micro(s.end()), newest)
	w, ok := rec.run(0, 99)
	require.True(t, ok)
	require.Len(t, w.Segs, 100)
	assert.Equal(t, micro(t0), w.AST)
	dseq := uint64(0)
	for i, sg := range w.Segs {
		assert.Equal(t, uint64(i), sg.Seq)
		assert.Equal(t, uint32(0), sg.Period)
		assert.Equal(t, dseq, sg.DSeq)
		assert.Equal(t, i == 40 || i == 70, sg.Disc, "segment %d", i)
		if sg.Disc {
			dseq++
		}
		require.Len(t, sg.Parts, 2)
		for j, p := range sg.Parts {
			assert.Equal(t, uint64(i), p.N)
			assert.Equal(t, []string{"v0", "a0"}[j], p.R)
			path, sp, ok := rec.locatePart(p.Track, p.N)
			require.True(t, ok)
			assert.Equal(t, fed[i].Parts[j].Data, readPath(t, path, sp))
		}
		assert.Empty(t, sg.Gaps)
	}
	for _, tr := range []int{0, 1} {
		path, sp, ok := rec.locateInit(context.Background(), tr, 0)
		require.True(t, ok)
		assert.Equal(t, initOf(0, tr), readPath(t, path, sp))
	}
	_, _, ok = rec.locatePart(0, 100)
	assert.False(t, ok)
	_, _, ok = rec.locateInit(context.Background(), 0, 1)
	assert.False(t, ok)
	_, ok = rec.run(0, 100)
	assert.False(t, ok)
	_, ok = rec.run(5, 4)
	assert.False(t, ok)
}

// TestWallsAreTheEpochs pins every segment's walls to its epoch's WallAt, to the microsecond.
func TestWallsAreTheEpochs(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	ep1 := epoch(1, 12345, t0, vid(0), aud(1))
	// R-DV10 keeps an epoch's wall in microseconds: not a whole millisecond, and durations that are not whole
	// microseconds.
	ep2 := epoch(2, 12345+20*sec+77, t0.Add(20*time.Second+456*time.Microsecond), vid(0), aud(1))
	type fedSeg struct {
		g  live.SegmentInfo
		ep live.EpochInfo
	}
	fed := make([]fedSeg, 0, 14)
	for _, ep := range []live.EpochInfo{ep1, ep2} {
		s := newSrc(ep)
		for range 7 {
			g := s.next(2*sec + 1) // 2.0000111… s
			clk.Set(s.end())
			f.Segment(g, ep)
			settle(rec)
			fed = append(fed, fedSeg{g, ep})
		}
	}
	drain(t, rec)
	for i, fs := range fed {
		from, to, ok := rec.walls(uint64(i))
		require.True(t, ok)
		assert.Equal(t, micro(fs.ep.WallAt(fs.g.Start)), from, "segment %d", i)
		assert.Equal(t, micro(fs.ep.WallAt(fs.g.End)), to, "segment %d", i)
	}
	w, ok := rec.run(7, 7)
	require.True(t, ok)
	assert.Equal(t, ep2.Wall.UnixMicro(), w.Periods[1].WallUS)
	assert.Equal(t, ep2.Anchor.Start, w.Periods[1].Anchor)
	_, _, ok = rec.walls(14)
	assert.False(t, ok)
}

// TestSessionsAndPeriods: a period per (session, hub epoch), each keeping its epoch's anchor and wall.
func TestSessionsAndPeriods(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	e1 := epoch(1, 0, t0, vid(0), aud(1))
	e2 := epoch(2, 10*sec, t0.Add(10*time.Second+300*time.Millisecond), vid(0), aud(1))
	s1 := newSrc(e1)
	feed(clk, f, s1, 5, 2*sec)
	s2 := newSrc(e2)
	feed(clk, f, s2, 5, 2*sec)
	f.Close(StopStreamRestarted)
	f = rec.begin(twoSec, day)
	e3 := epoch(1, 0, t0.Add(60*time.Second), vid(0), aud(1))
	s3 := newSrc(e3)
	feed(clk, f, s3, 5, 2*sec)
	drain(t, rec)

	w, ok := rec.run(0, 14)
	require.True(t, ok)
	require.Len(t, w.Periods, 3)
	for i, ep := range []live.EpochInfo{e1, e2, e3} {
		p := w.Periods[uint32(i)]
		assert.Equal(t, ep.Anchor.Start, p.Anchor, "period %d", i)
		assert.Equal(t, ep.Wall.UnixMicro(), p.WallUS, "period %d", i)
		assert.Equal(t, ep.Anchor.Start, p.First, "period %d", i)
		assert.Equal(t, 2*sec, p.Target)
	}
	assert.Equal(t, w.Periods[0].Session, w.Periods[1].Session)
	assert.Equal(t, w.Periods[0].Session+1, w.Periods[2].Session)
	for i, sg := range w.Segs {
		assert.Equal(t, uint32(i/5), sg.Period)
		assert.Equal(t, i == 5 || i == 10, sg.Disc, "segment %d", i)
		assert.Equal(t, b2u(i > 5)+b2u(i > 10), sg.DSeq, "segment %d", i)
	}
}

// TestSessionInsideEpoch: a session that begins hours into an epoch keeps the epoch's mapping.
func TestSessionInsideEpoch(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	ep := epoch(0, 0, t0, vid(0), aud(1))
	f := rec.begin(twoSec, day)
	s := newSrc(ep)
	feed(clk, f, s, 30, 2*sec)
	f.Close(StopDVROff)
	drain(t, rec)

	f = rec.begin(twoSec, day)
	s.pts = 3 * 3600 * sec
	clk.Set(t0.Add(3*time.Hour + 4*time.Second))
	g := s.next(2 * sec)
	f.Segment(g, ep)
	drain(t, rec)
	w, ok := rec.run(30, 30)
	require.True(t, ok)
	p := w.Periods[w.Segs[0].Period]
	assert.Equal(t, t0.UnixMicro(), p.WallUS)
	assert.Equal(t, uint32(1), p.ID)
	from, _, ok := rec.walls(30)
	require.True(t, ok)
	assert.Equal(t, micro(t0.Add(3*time.Hour)), from)
	assert.Equal(t, micro(ep.WallAt(g.Start)), from)
	tl := rec.timeline(time.Time{}, time.Time{}, 10)
	require.Len(t, tl.Ranges, 2)
	assert.Equal(t, Range{From: micro(t0.Add(3 * time.Hour)), To: micro(t0.Add(3*time.Hour + 2*time.Second))}, tl.Ranges[1])
	assert.Equal(t, []Gap{{Start: micro(t0.Add(time.Minute)), End: micro(t0.Add(3 * time.Hour))}}, tl.Gaps)
	assert.True(t, rec.info().Recording)
}

// TestClockSteppedBack: only a session's first period moves, by the shortfall rounded up to a millisecond.
func TestClockSteppedBack(t *testing.T) {
	for _, tc := range []struct {
		name  string
		back  time.Duration
		moved time.Duration
	}{
		{"whole ms", 500 * time.Millisecond, 500 * time.Millisecond},
		{"rounded up", 400*time.Millisecond + 200*time.Microsecond, 401 * time.Millisecond},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			env, clk := testEnv(t)
			rec := open(t, dir, env)
			f := rec.begin(twoSec, day)
			s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
			feed(clk, f, s, 5, 2*sec)
			end := s.end()
			f.Close(StopStreamRestarted)

			f = rec.begin(twoSec, day)
			e1 := epoch(0, 0, end.Add(-tc.back), vid(0), aud(1))
			s1 := newSrc(e1)
			feed(clk, f, s1, 3, 2*sec)
			e2 := epoch(1, s1.pts, e1.WallAt(s1.pts), vid(0), aud(1))
			feed(clk, f, newSrc(e2), 3, 2*sec)
			drain(t, rec)

			w, ok := rec.run(0, 10)
			require.True(t, ok)
			assert.Equal(t, e1.Wall.Add(tc.moved).UnixMicro(), w.Periods[1].WallUS)
			assert.Equal(t, e2.Wall.UnixMicro(), w.Periods[2].WallUS)
			from, _, _ := rec.walls(5)
			assert.False(t, from.Before(micro(end)))
		})
	}
}

// TestRenditionLabels labels parts by rendition and names a gap's map (R-DV12).
func TestRenditionLabels(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)

	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1), aud(2)))
	feed(clk, f, s, 3, 2*sec)
	f.Close(StopStreamRestarted)

	f = rec.begin(Session{Target: 2 * sec, ABR: true}, day)
	abr := epoch(0, 0, s.end(), vid(0), vid(1), vid(2), aud(3))
	s = newSrc(abr)
	feed(clk, f, s, 3, 2*sec)
	f.Close(StopStreamRestarted)
	drain(t, rec)
	tickNow(t, rec) // no feed: the chunk is sealed

	f = rec.begin(twoSec, day)
	s = newSrc(epoch(0, 0, s.end(), vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	drain(t, rec)

	w, ok := rec.run(0, 8)
	require.True(t, ok)
	labels := func(sg segRec) []string {
		out := make([]string, 0, len(sg.Parts))
		for _, p := range sg.Parts {
			out = append(out, p.R)
		}
		return out
	}
	assert.Equal(t, []string{"v0", "a0", ""}, labels(w.Segs[0]))
	assert.Equal(t, []string{"v0", "v1", "v2", "a0"}, labels(w.Segs[3]))
	assert.Equal(t, []string{"v0", "a0"}, labels(w.Segs[6]))
	assert.True(t, w.Periods[1].ABR)
	for _, sg := range w.Segs[6:] {
		assert.Equal(t, map[string]mapRef{"v1": {1, 1}, "v2": {1, 2}}, sg.Gaps)
	}
	assert.Empty(t, w.Segs[3].Gaps)
	assert.Equal(t, trackRec{
		Period: 1, Track: 2, Kind: "video", Codec: "avc1.64001f", H264: true, Scale: 90000,
		Width: 1280, Height: 720, Init: w.Tracks[mapRef{1, 2}].Init,
	}, w.Tracks[mapRef{1, 2}])

	// The old chunk deleted: the new one holds the gap maps' inits.
	sweepDelete(t, dir, 0)
	for _, tr := range []int{1, 2} {
		path, sp, ok := rec.locateInit(context.Background(), tr, 1)
		require.True(t, ok)
		assert.Equal(t, chunkName(6, "dat"), filepath.Base(path))
		assert.Equal(t, initOf(0, tr), readPath(t, path, sp))
	}

	// After a reopen the inits are read back from the chunk that holds them.
	f.Close(StopStreamStopped)
	drain(t, rec)
	closeRec(t, rec)
	rec = open(t, dir, env)
	f = rec.begin(twoSec, day)
	s = newSrc(epoch(0, 0, s.end().Add(time.Second), vid(0), aud(1)))
	feed(clk, f, s, 1, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	tickNow(t, rec)
	sweepDelete(t, dir, 6)
	w, ok = rec.run(9, 9)
	require.True(t, ok)
	assert.Equal(t, map[string]mapRef{"v1": {1, 1}, "v2": {1, 2}}, w.Segs[0].Gaps)
	path, sp, ok := rec.locateInit(context.Background(), 2, 1)
	require.True(t, ok)
	assert.Equal(t, chunkName(9, "dat"), filepath.Base(path))
	assert.Equal(t, initOf(0, 2), readPath(t, path, sp))
}

// TestGapBeforeFirstPart: a rendition the recording never had has no gap entry.
func TestGapBeforeFirstPart(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	ep := epoch(0, 0, t0, vid(0), aud(1))
	s := newSrc(ep)
	for i := range 6 {
		var g live.SegmentInfo
		if i < 2 {
			g = s.next(2*sec, 1) // audio only: no v0 yet
		} else {
			g = s.next(2*sec, 0, 1)
		}
		if i == 4 {
			g = seg(g.Seq, ep, g.Start, g.Duration, 1)
		}
		clk.Set(s.end())
		f.Segment(g, ep)
	}
	drain(t, rec)
	w, ok := rec.run(0, 5)
	require.True(t, ok)
	for i, sg := range w.Segs {
		if i == 4 {
			assert.Equal(t, map[string]mapRef{"v0": {0, 0}}, sg.Gaps)
			continue
		}
		assert.Empty(t, sg.Gaps, "segment %d", i)
	}
}

// nextNumbers records one segment of a new session and returns its seq, its parts' n by track and its period.
func nextNumbers(t *testing.T, rec *recording, clk *fakeClock, wall time.Time) (uint64, map[int]uint64, uint32) {
	t.Helper()
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, wall, vid(0), aud(1)))
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	_, next, _ := rec.bounds()
	require.Positive(t, next)
	w, ok := rec.run(next-1, next-1)
	require.True(t, ok)
	n := map[int]uint64{}
	for _, p := range w.Segs[0].Parts {
		n[p.Track] = p.N
	}
	f.Close(StopStreamStopped)
	drain(t, rec)
	return w.Segs[0].Seq, n, w.Segs[0].Period
}

// TestCountersNeverRepeat: with every chunk deleted, state.json keeps the counters.
func TestCountersNeverRepeat(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 10, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	tickNow(t, rec)
	for _, id := range chunkIDs(t, dir, "sum") {
		sweepDelete(t, dir, id)
	}
	closeRec(t, rec)
	require.Empty(t, chunkIDs(t, dir, "idx"))

	rec = open(t, dir, env)
	assert.Equal(t, uint64(0), rec.info().Segments)
	seq, n, period := nextNumbers(t, rec, clk, s.end().Add(time.Minute))
	assert.Equal(t, uint64(10), seq)
	assert.Equal(t, map[int]uint64{0: 10, 1: 10}, n)
	assert.Equal(t, uint32(1), period)
}

// TestCountersAfterUncleanStop: every open over a chunk without a summary skips n by 64 and the period by 1.
func TestCountersAfterUncleanStop(t *testing.T) {
	for _, tc := range []struct {
		name string
		cut  func(t *testing.T, idx, dat string) uint64 // returns the last seq kept
	}{
		{"torn mid-record", func(t *testing.T, idx, _ string) uint64 {
			require.NoError(t, os.Truncate(idx, fileLen(t, idx)-5))
			return 8
		}},
		{"cut at a record boundary", func(t *testing.T, idx, dat string) uint64 {
			b, err := os.ReadFile(idx)
			require.NoError(t, err)
			recs := rawRecords(t, b)
			// Drop the last segment record and its parts: as a power cut leaves a chunk.
			var keep rawRec
			for _, r := range recs[:len(recs)-1] {
				if r.kind == kindSegment {
					keep = r
				}
			}
			last := recs[len(recs)-2]
			require.NoError(t, os.Truncate(idx, last.end))
			require.NoError(t, os.Truncate(dat, keep.datEnd))
			return 8
		}},
		{"untouched", func(*testing.T, string, string) uint64 { return 9 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			env, clk := testEnv(t)
			k := &killFS{fileOps: osFiles}
			env.fs = k
			rec := open(t, dir, env)
			f := rec.begin(twoSec, day)
			s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
			feed(clk, f, s, 10, 2*sec)
			drain(t, rec)
			abandon(t, rec, k)
			require.Empty(t, chunkIDs(t, dir, "sum"))
			kept := tc.cut(t, filepath.Join(dir, chunkName(0, "idx")), filepath.Join(dir, chunkName(0, "dat")))

			env.fs = osFiles
			rec = open(t, dir, env)
			assert.Equal(t, kept+1, rec.info().Segments)
			seq, n, period := nextNumbers(t, rec, clk, s.end().Add(time.Minute))
			assert.Equal(t, kept+1, seq)
			assert.Equal(t, map[int]uint64{0: kept + 1 + skipN, 1: kept + 1 + skipN}, n)
			assert.Equal(t, uint32(2), period, "period 0 kept, 1 skipped")

			closeRec(t, rec)
			rec = open(t, dir, env)
			seq2, n2, period2 := nextNumbers(t, rec, clk, s.end().Add(2*time.Minute))
			assert.Equal(t, seq+1, seq2)
			assert.Equal(t, map[int]uint64{0: n[0] + 1, 1: n[1] + 1}, n2)
			assert.Equal(t, period+1, period2)
		})
	}
}

// TestCountersWitness: a summary whose chunk's media is gone still holds the counters.
func TestCountersWitness(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	ff := newFailing(func(op, name string, _ int) bool {
		return op == "rename" && filepath.Base(name) == stateFile
	})
	env.fs = ff
	rec := open(t, dir, env)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	for range 2 {
		f := rec.begin(twoSec, day)
		feed(clk, f, s, 5, 2*sec)
		f.Close(StopStreamStopped)
		drain(t, rec)
		tickNow(t, rec)
	}
	closeRec(t, rec)
	require.False(t, exists(filepath.Join(dir, stateFile)))
	require.Equal(t, []uint64{0, 5}, chunkIDs(t, dir, "sum"))
	sum, err := readSummary(dir, 5, osFiles)
	require.NoError(t, err)
	sweepDelete(t, dir, 0)
	require.NoError(t, os.Remove(filepath.Join(dir, chunkName(5, "dat"))))
	require.NoError(t, os.Remove(filepath.Join(dir, chunkName(5, "idx"))))

	env.fs = osFiles
	rec = open(t, dir, env)
	assert.Equal(t, uint64(0), rec.info().Segments, "a witness lists nothing")
	seq, n, period := nextNumbers(t, rec, clk, s.end().Add(time.Minute))
	assert.Equal(t, sum.Next.Seq, seq)
	assert.Equal(t, map[int]uint64{0: sum.Next.N[0], 1: sum.Next.N[1]}, n)
	assert.GreaterOrEqual(t, period, sum.Next.Period)
}

// TestChunkRotation: by wall from the chunk's first segment, by size, and the size rule.
func TestChunkRotation(t *testing.T) {
	assert.Equal(t, int64(64<<20), chunkBytes(Limits{RetentionHours: 1, MaxBytes: 512 << 20}, Tuning{}))
	assert.Equal(t, int64(64<<20), chunkBytes(Limits{RetentionHours: 1, MaxBytes: 100 << 20}, Tuning{}))
	assert.Equal(t, int64(1<<30), chunkBytes(Limits{RetentionHours: 1}, Tuning{}))
	assert.Equal(t, int64(1<<30), chunkBytes(Limits{RetentionHours: 1, MaxBytes: 64 << 30}, Tuning{}))
	assert.Equal(t, int64(256<<20), chunkBytes(Limits{RetentionHours: 1, MaxBytes: 2 << 30}, Tuning{}))
	assert.Equal(t, int64(5), chunkBytes(Limits{RetentionHours: 1}, Tuning{ChunkBytes: 5}))
	assert.Equal(t, time.Hour, chunkSpan(Tuning{}))

	t.Run("an hour of wall", func(t *testing.T) {
		dir := t.TempDir()
		env, clk := testEnv(t)
		rec := open(t, dir, env)
		f := rec.begin(twoSec, day)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		feed(clk, f, s, 1830, 2*sec) // 61 min
		drain(t, rec)
		assert.Equal(t, []uint64{0, 1800}, chunkIDs(t, dir, "idx"))
		assert.Equal(t, []uint64{0}, chunkIDs(t, dir, "sum"))
		sum, err := readSummary(dir, 0, osFiles)
		require.NoError(t, err)
		assert.Equal(t, uint64(1799), sum.Last)
	})
	t.Run("ChunkSpan", func(t *testing.T) {
		dir := t.TempDir()
		env, clk := testEnv(t)
		env.tuning.ChunkSpan = 4 * time.Second
		rec := open(t, dir, env)
		f := rec.begin(twoSec, day)
		feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 7, 2*sec)
		drain(t, rec)
		assert.Equal(t, []uint64{0, 2, 4, 6}, chunkIDs(t, dir, "idx"))
		assert.Equal(t, uint64(7), rec.info().Segments)
	})
	t.Run("ChunkBytes", func(t *testing.T) {
		dir := t.TempDir()
		env, clk := testEnv(t)
		env.tuning.ChunkBytes = 3000
		rec := open(t, dir, env)
		f := rec.begin(twoSec, day)
		feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 12, 2*sec)
		drain(t, rec)
		ids := chunkIDs(t, dir, "idx")
		require.Greater(t, len(ids), 2)
		for _, id := range ids[:len(ids)-1] {
			dat := fileLen(t, filepath.Join(dir, chunkName(id, "dat")))
			assert.GreaterOrEqual(t, dat, int64(3000))
			assert.Less(t, dat, int64(3000+2*800), "rotated at the first segment past the size")
		}
	})
	t.Run("a one-hour chunk's summary stays small", func(t *testing.T) {
		// The worst case for a summary: every segment its own range, for the hour R-DV7 bounds a chunk by
		// (counted from the chunk's first segment, whatever the walls do after it).
		dir := t.TempDir()
		env, clk := testEnv(t)
		rec := open(t, dir, env)
		f := rec.begin(Session{Target: sec}, day)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		for range 1800 {
			feed(clk, f, s, 1, sec)
			s.pts += sec + sec/90 // 1.011 s without media: a gap each time
		}
		drain(t, rec)
		ids := chunkIDs(t, dir, "sum")
		require.NotEmpty(t, ids)
		sum, err := readSummary(dir, ids[0], osFiles)
		require.NoError(t, err)
		assert.Greater(t, len(sum.Ranges), 1700)
		assert.LessOrEqual(t, time.Duration(sum.ToUS-sum.FromUS)*time.Microsecond, time.Hour+time.Second)
		fl := fileLen(t, filepath.Join(dir, chunkName(ids[0], "sum")))
		assert.Less(t, fl, int64(maxSummary/4), "summary of %d bytes", fl)
	})
	t.Run("a chunk whose every segment is a new period stays within the bounds", func(t *testing.T) {
		// The worst case for inits (the final review's I-1): every 1 s segment a new epoch, so a new period, of a
		// six-track ladder, and a gap each time, for the hour R-DV7 bounds a chunk by.
		dir := t.TempDir()
		env, clk := testEnv(t)
		rec := open(t, dir, env)
		f := rec.begin(Session{Target: sec, ABR: true}, day)
		wall := t0
		for i := range 1800 {
			s := newSrc(epoch(uint32(i), 0, wall, vid(0), vid(1), vid(2), vid(3), vid(4), aud(5)))
			feed(clk, f, s, 1, sec)
			wall = s.end().Add(1011 * time.Millisecond)
		}
		drain(t, rec)
		ids := chunkIDs(t, dir, "sum")
		require.NotEmpty(t, ids)
		b, err := os.ReadFile(filepath.Join(dir, chunkName(ids[0], "sum")))
		require.NoError(t, err)
		sum, err := readSummary(dir, ids[0], osFiles)
		require.NoError(t, err)
		assert.Greater(t, len(sum.Inits), 1700)
		assert.Less(t, len(b), maxSummary/2, "summary of %d bytes", len(b))
		assert.Less(t, tokens(b), maxSummaryTokens, "summary of %d values", tokens(b))
		t.Logf("%d periods: %d bytes, %d values", len(sum.Inits), len(b), tokens(b))
	})
}

// TestMetaWrittenOnce: meta.json's AST is the first segment's wall start, rebuilt when lost.
func TestMetaWrittenOnce(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	readMeta := func() metaJSON {
		b, err := os.ReadFile(filepath.Join(dir, metaFile))
		require.NoError(t, err)
		var m metaJSON
		require.NoError(t, json.Unmarshal(b, &m))
		return m
	}
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	f.Close(StopStreamRestarted)
	drain(t, rec)
	assert.Equal(t, metaJSON{V: 1, ASTUS: t0.UnixMicro()}, readMeta())
	f = rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, s.end().Add(time.Minute), vid(0), aud(1))), 3, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	assert.Equal(t, t0.UnixMicro(), readMeta().ASTUS)
	closeRec(t, rec)

	require.NoError(t, os.Remove(filepath.Join(dir, metaFile)))
	rec = open(t, dir, env)
	w, ok := rec.run(0, 0)
	require.True(t, ok)
	assert.Equal(t, micro(t0), w.AST)
	drain(t, rec)
	assert.Equal(t, t0.UnixMicro(), readMeta().ASTUS)
}

// TestLimitsPersist: limits.json follows begin and setLimits, and a failed write is tried again.
func TestLimitsPersist(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	ff := newFailing(nil)
	env.fs = ff
	readLimits := func() limitsJSON {
		b, err := os.ReadFile(filepath.Join(dir, limitsFile))
		require.NoError(t, err)
		var l limitsJSON
		require.NoError(t, json.Unmarshal(b, &l))
		return l
	}
	rec := open(t, dir, env)
	f := rec.begin(twoSec, Limits{RetentionHours: 48})
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 1, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	assert.Equal(t, limitsJSON{RetentionHours: 48}, readLimits())
	closeRec(t, rec)

	rec = open(t, dir, env)
	assert.Equal(t, Limits{RetentionHours: 48}, rec.limits())
	rec.setLimits(Limits{RetentionHours: 24, MaxBytes: 1 << 30})
	drain(t, rec)
	assert.Equal(t, limitsJSON{RetentionHours: 24, MaxSizeMB: 1024}, readLimits())
	assert.Equal(t, Limits{RetentionHours: 24, MaxBytes: 1 << 30}, rec.limits())

	ff.set(func(op, _ string, _ int) bool { return op == "rename" })
	rec.setLimits(Limits{RetentionHours: 12})
	drain(t, rec)
	assert.Equal(t, Limits{RetentionHours: 12}, rec.limits())
	assert.Equal(t, limitsJSON{RetentionHours: 24, MaxSizeMB: 1024}, readLimits())
	ff.set(nil)
	rec.setLimits(Limits{RetentionHours: 12})
	drain(t, rec)
	assert.Equal(t, limitsJSON{RetentionHours: 12}, readLimits())
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		assert.False(t, strings.HasSuffix(e.Name(), ".tmp"), e.Name())
	}
}

// TestNoLimitsFile: a recording without limits.json is kept 8760 hours.
func TestNoLimitsFile(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 2, 2*sec)
	f.Close(StopStreamStopped)
	closeRec(t, rec)
	require.NoError(t, os.Remove(filepath.Join(dir, limitsFile)))
	rec = open(t, dir, env)
	assert.Equal(t, Limits{RetentionHours: 8760}, rec.limits())
	assert.Equal(t, uint64(2), rec.info().Segments)

	// A limits.json that is not one is read as none.
	closeRec(t, rec)
	require.NoError(t, os.WriteFile(filepath.Join(dir, limitsFile), []byte(`{"retention_hours":0}`), 0o640))
	rec = open(t, dir, env)
	assert.Equal(t, Limits{RetentionHours: 8760}, rec.limits())
}

// TestTargetDurationNeverLowers: EXT-X-TARGETDURATION is the largest rounded EXTINF ever indexed.
func TestTargetDurationNeverLowers(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 1, 54*sec/10)
	feed(clk, f, s, 5, 2*sec)
	drain(t, rec)
	w, ok := rec.run(3, 5)
	require.True(t, ok)
	assert.Equal(t, 5, w.TargetDur)
	assert.Equal(t, 2*sec, w.Target)
	f.Close(StopStreamStopped)
	closeRec(t, rec)
	rec = open(t, dir, env)
	w, ok = rec.run(4, 5)
	require.True(t, ok)
	assert.Equal(t, 5, w.TargetDur)
	assert.Equal(t, 11800*time.Millisecond, rec.openGapAfter(), "1 s plus twice the largest indexed")
}

// writeFailCase records segments 0..4, fails the write of segment 5 that fail chooses, and checks what follows.
func writeFailCase(t *testing.T, fail func(name string, datWrites, idxWrites int) bool) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	var datN, idxN int
	var mu sync.Mutex
	ff := newFailing(func(op, name string, _ int) bool {
		if op != "write" {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		hit := fail(name, datN, idxN)
		if strings.HasSuffix(name, ".dat") {
			datN++
		} else if strings.HasSuffix(name, ".idx") {
			idxN++
		}
		return hit
	})
	env.fs = ff
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 6, 2*sec) // the sixth fails
	drain(t, rec)
	failedAt := clk.Now()
	in := rec.info()
	assert.GreaterOrEqual(t, in.Dropped.Write, uint64(1))
	assert.True(t, strings.HasPrefix(in.LastError, "dvr: "), in.LastError)
	assert.NotContains(t, in.LastError, dir)
	assert.Contains(t, in.LastError, syscall.ENOSPC.Error())
	assert.Equal(t, failedAt, in.LastErrorAt)
	assert.True(t, in.Attached)
	assert.Equal(t, uint64(5), in.Segments)
	ff.set(nil)

	g := s.next(2 * sec)
	clk.Set(failedAt.Add(4 * time.Second))
	f.Segment(g, s.ep)
	drain(t, rec)
	assert.Equal(t, in.Dropped.Write+1, rec.info().Dropped.Write)
	assert.Equal(t, uint64(5), rec.info().Segments)

	clk.Set(failedAt.Add(5 * time.Second))
	for range 3 {
		f.Segment(s.next(2*sec), s.ep)
	}
	drain(t, rec)
	_, next, _ := rec.bounds()
	assert.Equal(t, uint64(8), next)
	w, ok := rec.run(0, 7)
	require.True(t, ok)
	for i, sg := range w.Segs {
		assert.Equal(t, uint64(i), sg.Seq)
		assert.Equal(t, uint32(0), sg.Period)
		for _, p := range sg.Parts {
			assert.Equal(t, uint64(i), p.N, "no hole in n (R-DV8)")
		}
		assert.Equal(t, i == 5, sg.Disc, "segment %d", i)
	}
	tl := rec.timeline(time.Time{}, time.Time{}, 0)
	assert.Equal(t, []Gap{{Start: micro(t0.Add(10 * time.Second)), End: micro(t0.Add(14 * time.Second))}}, tl.Gaps)
	assert.Equal(t, []uint64{0, 5}, chunkIDs(t, dir, "idx"), "a new chunk after the failure")
	assert.Equal(t, []uint64{0}, chunkIDs(t, dir, "sum"), "the failed chunk was recovered and sealed")
	sum, err := readSummary(dir, 0, osFiles)
	require.NoError(t, err)
	assert.Equal(t, uint64(4), sum.Last)
	// Every part listed reads back.
	for _, sg := range w.Segs {
		for _, p := range sg.Parts {
			path, sp, ok := rec.locatePart(p.Track, p.N)
			require.True(t, ok)
			assert.Len(t, readPath(t, path, sp), int(sp.Len))
		}
	}
	idx, err := os.ReadFile(filepath.Join(dir, chunkName(0, "idx")))
	require.NoError(t, err)
	recs := rawRecords(t, idx)
	var datEnd int64
	for _, r := range recs {
		datEnd = max(datEnd, r.datEnd)
	}
	assert.Equal(t, datEnd, fileLen(t, filepath.Join(dir, chunkName(0, "dat"))), "the failed bytes were truncated away")
}

// TestWriteFails: the write of segment 5's part fails.
func TestWriteFails(t *testing.T) {
	// .dat writes: the two inits, then two parts per segment.
	writeFailCase(t, func(name string, datN, _ int) bool {
		return strings.HasSuffix(name, ".dat") && datN == 2+2*5
	})
}

// TestWriteFailsOnIndex: the write of segment 5's record fails.
func TestWriteFailsOnIndex(t *testing.T) {
	// .idx writes: the header, a period, two tracks, then one record per segment.
	writeFailCase(t, func(name string, _, idxN int) bool {
		return strings.HasSuffix(name, ".idx") && idxN == 4+5
	})
}

// killedRecording records n segments in one open session on dir and leaves the files as a SIGKILL would.
func killedRecording(t *testing.T, dir string, n int) {
	t.Helper()
	env, clk := testEnv(t)
	k := &killFS{fileOps: osFiles}
	env.fs = k
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), n, 2*sec)
	drain(t, rec)
	abandon(t, rec, k)
}

// TestOpenRecovers: an unsealed chunk with a torn tail opens with its valid prefix.
func TestOpenRecovers(t *testing.T) {
	dir := t.TempDir()
	killedRecording(t, dir, 10)
	idx := filepath.Join(dir, chunkName(0, "idx"))
	require.NoError(t, os.Truncate(idx, fileLen(t, idx)-3))
	env, _ := testEnv(t)
	rec := open(t, dir, env)
	require.NoError(t, rec.opened())
	assert.Equal(t, uint64(9), rec.info().Segments)
	assert.Equal(t, []uint64{0}, chunkIDs(t, dir, "sum"))
	rec.mu.Lock()
	assert.Equal(t, uint64(1), rec.recoveries)
	rec.mu.Unlock()
}

// TestOpenOnce: the open runs once, on the writer, and every caller sees its index.
func TestOpenOnce(t *testing.T) {
	dir := t.TempDir()
	killedRecording(t, dir, 10)
	idx, dat := filepath.Join(dir, chunkName(0, "idx")), filepath.Join(dir, chunkName(0, "dat"))
	require.NoError(t, os.Truncate(idx, fileLen(t, idx)-3))
	fd, err := os.OpenFile(dat, os.O_WRONLY|os.O_APPEND, 0)
	require.NoError(t, err)
	_, err = fd.Write([]byte("tail"))
	require.NoError(t, err)
	require.NoError(t, fd.Close())

	gate := make(chan struct{})
	spy := newSpy(gate)
	env, _ := testEnv(t)
	env.fs = spy
	rec := newRecording("cam", dir, env)
	t.Cleanup(func() { closeRec(t, rec) })
	assert.Empty(t, spy.paths(), "no file is opened on the caller's goroutine")
	close(gate)

	var wg sync.WaitGroup
	results := make([]uint64, 8)
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-rec.ready()
			switch i % 3 {
			case 0:
				w, ok := rec.run(0, 8)
				if ok {
					results[i] = uint64(len(w.Segs))
				}
			case 1:
				results[i] = rec.info().Segments
			default:
				rec.begin(twoSec, day).Close(StopStreamStopped)
				results[i] = 9
			}
		}()
	}
	wg.Wait()
	for i, r := range results {
		assert.Equal(t, uint64(9), r, "caller %d", i)
	}
	spy.mu.Lock()
	defer spy.mu.Unlock()
	assert.Equal(t, map[string]int{chunkName(0, "idx"): 1, chunkName(0, "dat"): 1}, spy.truncates)
}

// TestOpenFailsThenReopens: a failed open drops as "write" until reopen succeeds.
func TestOpenFailsThenReopens(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, metaFile), 0o750))
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	err := rec.opened()
	require.Error(t, err)
	assert.True(t, strings.HasPrefix(err.Error(), "dvr: open: "), err.Error())
	assert.NotContains(t, err.Error(), dir)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 2, 2*sec)
	drain(t, rec)
	in := rec.info()
	assert.Equal(t, uint64(2), in.Dropped.Write)
	assert.Equal(t, err.Error(), in.LastError)
	assert.Equal(t, uint64(0), in.Segments)

	require.NoError(t, os.Remove(filepath.Join(dir, metaFile)))
	rec.reopen()
	drain(t, rec)
	require.NoError(t, rec.opened())
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	assert.Equal(t, uint64(1), rec.info().Segments)
	assert.Equal(t, uint64(2), rec.info().Dropped.Write)
	assert.True(t, exists(filepath.Join(dir, limitsFile)), "the limits begin gave are written once open")
}

// TestOpenNewerVersion: a newer build's chunk refuses the open and is never touched.
func TestOpenNewerVersion(t *testing.T) {
	dir := t.TempDir()
	writeNewer(t, dir, 0)
	require.NoError(t, os.WriteFile(filepath.Join(dir, "state.json.tmp"), []byte("x"), 0o640))
	before := snapshot(t, dir)
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	assert.ErrorIs(t, rec.opened(), errNewer)
	assert.Equal(t, before, snapshot(t, dir))
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 1, 2*sec)
	rec.reopen()
	drain(t, rec)
	assert.ErrorIs(t, rec.opened(), errNewer)
	assert.Equal(t, before, snapshot(t, dir))

	// A newer summary, and a newer meta.json, refuse it too.
	for _, files := range []map[string]string{
		{chunkName(0, "sum"): `{"v":2,"first":0,"last":0}`, chunkName(0, "idx"): "", chunkName(0, "dat"): ""},
		{metaFile: `{"v":2,"ast_us":1}`},
	} {
		d := t.TempDir()
		for name, body := range files {
			require.NoError(t, os.WriteFile(filepath.Join(d, name), []byte(body), 0o640))
		}
		before := snapshot(t, d)
		rec := open(t, d, env)
		assert.ErrorIs(t, rec.opened(), errNewer)
		assert.Equal(t, before, snapshot(t, d))
	}
}

// TestNoIOOnCallers: every caller's method returns while every file call is blocked.
func TestNoIOOnCallers(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	b := newBlocking(false)
	env.fs = b
	done := make(chan struct{})
	var rec *recording
	go func() {
		defer close(done)
		rec = newRecording("cam", dir, env)
		f := rec.begin(twoSec, day)
		rec.setLimits(Limits{RetentionHours: 5})
		rec.tick()
		rec.reopen()
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		for range 40 {
			g := s.next(2 * sec)
			clk.Set(s.end())
			f.Segment(g, s.ep)
		}
		f.Close(StopStreamStopped)
		_ = rec.info()
		_ = rec.timeline(time.Time{}, time.Time{}, 10)
		_ = rec.limits()
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("a caller's method waited for the file system")
	}
	assert.Equal(t, Limits{RetentionHours: 5}, rec.limits())
	b.unblock()
	closeRec(t, rec)
}

// TestEmptySegmentDropped: a segment none of whose parts has an init is dropped as empty.
func TestEmptySegmentDropped(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	ep := epoch(0, 0, t0, vid(0), aud(1))
	for i := range ep.Tracks {
		ep.Tracks[i].Init = nil
	}
	feed(clk, f, newSrc(ep), 1, 2*sec)
	drain(t, rec)
	assert.Equal(t, Dropped{Empty: 1}, rec.info().Dropped)
	assert.Empty(t, chunkIDs(t, dir, "idx"))

	// A part whose track has no init is left out; the others are recorded.
	ep = epoch(0, 0, t0, vid(0), aud(1))
	ep.Tracks[1].Init = nil
	s := newSrc(ep)
	s.pts = 2 * sec
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	w, ok := rec.run(0, 0)
	require.True(t, ok)
	require.Len(t, w.Segs[0].Parts, 1)
	assert.Equal(t, 0, w.Segs[0].Parts[0].Track)
	assert.True(t, w.Segs[0].Disc, "the first segment written after a drop")
}

// TestWriterMakesDir: the directory removed between two chunks is created again.
func TestWriterMakesDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "cam")
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 2, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	tickNow(t, rec)
	require.NoError(t, os.RemoveAll(dir))
	f = rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, s.end().Add(time.Minute), vid(0), aud(1))), 1, 2*sec)
	drain(t, rec)
	assert.Equal(t, []uint64{2}, chunkIDs(t, dir, "idx"))
	assert.Equal(t, uint64(0), rec.info().Dropped.Write)
}

// TestSeekAndWalls: seek and walls over sealed chunks loaded on demand, at most 8 kept.
func TestSeekAndWalls(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	env.tuning.ChunkSpan = 20 * time.Second
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	walls := make([][2]time.Time, 0, 130)
	for i := range 130 {
		if i == 50 {
			s.pts += 30 * sec // a hole: seek into it lands on the segment after
		}
		g := s.next(2 * sec)
		clk.Set(s.end())
		f.Segment(g, s.ep)
		settle(rec)
		walls = append(walls, [2]time.Time{micro(s.ep.WallAt(g.Start)), micro(s.ep.WallAt(g.End))})
	}
	f.Close(StopStreamStopped)
	closeRec(t, rec)

	spy := newSpy(nil)
	env.fs = spy
	rec = open(t, dir, env)
	assert.Zero(t, rec.loads.size(), "nothing loaded at open")
	for _, at := range []time.Duration{-time.Hour, 0, time.Second, 99 * time.Second, 100 * time.Second, 115 * time.Second, 131 * time.Second, 289 * time.Second} {
		want, wantOK := uint64(0), false
		for i, w := range walls {
			if w[1].After(t0.Add(at)) {
				want, wantOK = uint64(i), true
				break
			}
		}
		got, ok := rec.seek(t0.Add(at))
		assert.Equal(t, wantOK, ok, "at %v", at)
		assert.Equal(t, want, got, "at %v", at)
	}
	_, ok := rec.seek(t0.Add(time.Hour))
	assert.False(t, ok)

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			from, to, ok := rec.walls(65)
			assert.True(t, ok)
			assert.Equal(t, walls[65], [2]time.Time{from, to})
		}()
	}
	wg.Wait()
	id := uint64(0)
	for _, c := range chunkIDs(t, dir, "idx") {
		if c <= 65 {
			id = c
		}
	}
	assert.Equal(t, 1, spy.opens(chunkName(id, "idx")), "loaded once")
	for i, w := range walls {
		from, to, ok := rec.walls(uint64(i))
		require.True(t, ok)
		assert.Equal(t, w, [2]time.Time{from, to}, "segment %d", i)
	}
	assert.LessOrEqual(t, rec.loads.size(), maxLoaded)
	assert.Greater(t, len(chunkIDs(t, dir, "idx")), maxLoaded)
	_, _, ok = rec.walls(130)
	assert.False(t, ok)
}

// TestFeedCloseReturns: Close returns the reason stored.
func TestFeedCloseReturns(t *testing.T) {
	env, _ := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	assert.Equal(t, StopStreamStopped, f.Close(StopStreamStopped))
	assert.Equal(t, StopStreamStopped, f.Close(StopDVROff), "a second Close changes nothing")
	rec.stopping()
	assert.Equal(t, StopServerStopped, rec.begin(twoSec, day).Close(StopStreamStopped))
}

// TestCutCount: the counter moves with the floor and with a chunk leaving the index, never with a segment.
func TestCutCount(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	var failing atomic.Bool
	env.tuning.FailWrites = func() error {
		if failing.Load() {
			return syscall.ENOSPC
		}
		return nil
	}
	rec := open(t, dir, env)
	c0 := rec.cutCount()
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 5, 2*sec)
	drain(t, rec)
	assert.Equal(t, c0, rec.cutCount(), "a segment published does not move it")

	// A chunk that could not be created moves nothing listed.
	f.Close(StopStreamStopped)
	drain(t, rec)
	tickNow(t, rec)
	failing.Store(true)
	f = rec.begin(twoSec, day)
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	failing.Store(false)
	clk.Add(10 * time.Second)
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	assert.Equal(t, c0, rec.cutCount())

	rec.mu.Lock()
	chunks := rec.chunks
	rec.setChunksLocked(chunks[1:])
	rec.mu.Unlock()
	assert.Equal(t, c0+1, rec.cutCount(), "the floor moved")
}

// TestReadersCopy: run's window is a copy, unchanged by later writes.
func TestReadersCopy(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	drain(t, rec)
	w, ok := rec.run(0, 2)
	require.True(t, ok)
	segs := slices.Clone(w.Segs)
	feed(clk, f, newSrc(epoch(1, s.pts, s.end(), vid(0), aud(1))), 3, 2*sec)
	drain(t, rec)
	assert.Equal(t, segs, w.Segs)
	assert.Len(t, w.Periods, 1)
	assert.Len(t, w.Tracks, 2)
}

// TestCloseIdempotent: a second close returns at once; segments after it are dropped silently.
func TestCloseIdempotent(t *testing.T) {
	env, clk := testEnv(t)
	rec := open(t, t.TempDir(), env)
	f := rec.begin(twoSec, day)
	closeRec(t, rec)
	closeRec(t, rec)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 2, 2*sec)
	assert.Equal(t, Dropped{}, rec.info().Dropped)
	assert.Equal(t, StopStreamStopped, f.Close(StopStreamStopped))
	assert.False(t, errors.Is(rec.opened(), errOpening))
}

// gapScenario records, on dir, ranges separated by every kind of interruption: a hole under 1 s (no gap), a hole
// over 1 s, a failed write, a closed session, and a session abandoned as a SIGKILL leaves it. It returns the open
// recording and the ranges it must list.
func gapScenario(t *testing.T, dir string) (*recording, []Range) {
	t.Helper()
	env, clk := testEnv(t)
	var failing atomic.Bool
	env.tuning.FailWrites = func() error {
		if failing.Load() {
			return syscall.ENOSPC
		}
		return nil
	}
	k := &killFS{fileOps: osFiles}
	env.fs = k
	at := func(s float64) time.Time { return micro(t0.Add(time.Duration(s * float64(time.Second)))) }
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	s.pts += 9 * sec / 10 // 0.9 s: the same range
	feed(clk, f, s, 2, 2*sec)
	s.pts += 11 * sec / 10 // 1.1 s: a gap
	feed(clk, f, s, 2, 2*sec)
	failing.Store(true) // a full disk: the segment [16, 18] is dropped
	feed(clk, f, s, 1, 2*sec)
	failing.Store(false)
	s.pts += 4 * sec // the next segment arrives 6 s after the failure
	feed(clk, f, s, 2, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)

	clk.Set(t0.Add(56 * time.Second)) // a new session 30 s later
	f = rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, clk.Now(), vid(0), aud(1))), 2, 2*sec)
	abandon(t, rec, k) // killed with the session open

	k = &killFS{fileOps: osFiles}
	env.fs = k
	rec = open(t, dir, env)
	clk.Set(t0.Add(100 * time.Second)) // after the restart, 40 s later
	f = rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, clk.Now(), vid(0), aud(1))), 2, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	return rec, []Range{
		{From: at(0), To: at(10.9)},
		{From: at(12), To: at(16)},
		{From: at(22), To: at(26)},
		{From: at(56), To: at(60)},
		{From: at(100), To: at(104)},
	}
}

// gapsOf returns the gaps between consecutive ranges.
func gapsOf(rs []Range) []Gap {
	gaps := []Gap{}
	for i := 1; i < len(rs); i++ {
		gaps = append(gaps, Gap{Start: rs[i-1].To, End: rs[i].From})
	}
	return gaps
}

// TestTimelineGaps: the timeline lists exactly the recorded ranges, whatever stopped the media between them.
func TestTimelineGaps(t *testing.T) {
	rec, want := gapScenario(t, t.TempDir())
	tl := rec.timeline(time.Time{}, time.Time{}, 0)
	assert.Equal(t, Timeline{Oldest: want[0].From, Newest: want[4].To, Ranges: want, Gaps: gapsOf(want)}, tl)
	in := rec.info()
	assert.Equal(t, want[0].From, in.Oldest)
	assert.Equal(t, want[4].To, in.Newest)
	assert.Equal(t, uint64(13), in.Segments, "11 before the kill, 2 after: the dropped one has no seq")
	for _, s := range []uint64{0, 6, 7, 9, 11, 12} {
		_, _, ok := rec.walls(s)
		assert.True(t, ok, "seq %d", s)
	}
}

// TestTimelineSurvives: the timeline is the same after a reopen, and after the oldest chunks are deleted it is
// read from the remaining summaries alone.
func TestTimelineSurvives(t *testing.T) {
	dir := t.TempDir()
	rec, want := gapScenario(t, dir)
	closeRec(t, rec)
	env, _ := testEnv(t)
	rec = open(t, dir, env)
	assert.Equal(t, want, rec.timeline(time.Time{}, time.Time{}, 0).Ranges)

	ids := chunkIDs(t, dir, "sum")
	require.Len(t, ids, 3)
	third, err := readSummary(dir, ids[2], osFiles)
	require.NoError(t, err)
	wantAfter := rec.timeline(time.UnixMicro(third.FromUS), time.Time{}, 0)
	closeRec(t, rec)
	sweepDelete(t, dir, ids[0])
	sweepDelete(t, dir, ids[1])

	spy := newSpy(nil)
	env.fs = spy
	rec = open(t, dir, env)
	assert.Equal(t, wantAfter, rec.timeline(time.Time{}, time.Time{}, 0))
	for _, p := range spy.paths() {
		assert.NotEqual(t, ".idx", filepath.Ext(p), "no index is read for the timeline: %s", filepath.Base(p))
	}
}

// TestTimelineWindow: a window clips ranges, and a limit keeps the newest.
func TestTimelineWindow(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	at := func(sec float64) time.Time { return micro(t0.Add(time.Duration(sec * float64(time.Second)))) }
	all := make([]Range, 0, 5)
	for i := range 5 {
		feed(clk, f, s, 2, 2*sec)
		all = append(all, Range{From: at(float64(i * 7)), To: at(float64(i*7 + 4))})
		s.pts += 3 * sec
	}
	drain(t, rec)
	require.Equal(t, all, rec.timeline(time.Time{}, time.Time{}, 0).Ranges)

	tl := rec.timeline(at(2), at(30), 0)
	assert.Equal(t, []Range{{at(2), at(4)}, all[1], all[2], all[3], {at(28), at(30)}}, tl.Ranges)
	assert.Equal(t, at(2), tl.Oldest)
	assert.Equal(t, at(30), tl.Newest)
	assert.Len(t, tl.Gaps, 4)

	tl = rec.timeline(time.Time{}, time.Time{}, 2)
	assert.Equal(t, Timeline{Oldest: all[3].From, Newest: all[4].To, Ranges: all[3:], Gaps: gapsOf(all[3:]), Truncated: true}, tl)

	tl = rec.timeline(at(4.5), at(6.5), 0) // inside a gap
	assert.Equal(t, Timeline{Ranges: []Range{}, Gaps: []Gap{}}, tl)
	tl = rec.timeline(at(100), time.Time{}, 0) // after the newest
	assert.Empty(t, tl.Ranges)
	assert.True(t, tl.Newest.IsZero())

	// An empty recording has an empty timeline.
	empty := open(t, t.TempDir(), env)
	assert.Equal(t, Timeline{Ranges: []Range{}, Gaps: []Gap{}}, empty.timeline(time.Time{}, time.Time{}, 10))
}

// TestOpenGapThreshold: Info.Recording follows R-DV23's threshold, learnt from the segments' durations and their
// arrival lag.
func TestOpenGapThreshold(t *testing.T) {
	t.Run("8 s segments", func(t *testing.T) {
		dir := t.TempDir()
		env, clk := testEnv(t)
		rec := open(t, dir, env)
		f := rec.begin(twoSec, day)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		feed(clk, f, s, 1, 8*sec)
		for step := range 1200 { // 2 min by 100 ms
			now := s.ep.Wall.Add(8*time.Second + time.Duration(step)*100*time.Millisecond)
			clk.Set(now)
			if !now.Before(s.end().Add(8 * time.Second)) {
				f.Segment(s.next(8*sec), s.ep)
				settle(rec)
			}
			require.True(t, rec.info().Recording, "step %d", step)
		}
		assert.Equal(t, 17*time.Second, rec.openGapAfter())
		newest := s.end()
		clk.Set(newest.Add(17 * time.Second))
		assert.True(t, rec.info().Recording)
		clk.Set(newest.Add(17*time.Second + 100*time.Millisecond))
		assert.False(t, rec.info().Recording)
		assert.True(t, rec.info().Attached)
		f.Close(StopStreamStopped)
		assert.False(t, rec.info().Recording)

		closeRec(t, rec)
		rec = open(t, dir, env)
		assert.Equal(t, 17*time.Second, rec.openGapAfter(), "the largest duration indexed is still known")
	})
	t.Run("an HLS pull", func(t *testing.T) {
		env, clk := testEnv(t)
		rec := open(t, t.TempDir(), env)
		f := rec.begin(twoSec, day)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		start := t0.Add(6 * time.Second)
		for step := range 1260 { // 6 s, then 2 min, by 100 ms
			now := start.Add(time.Duration(step) * 100 * time.Millisecond)
			clk.Set(now)
			if step%60 == 0 {
				for range 3 {
					f.Segment(s.next(2*sec), s.ep)
				}
				settle(rec)
			}
			if step >= 60 {
				require.True(t, rec.info().Recording, "step %d", step)
			}
		}
		assert.Equal(t, 13*time.Second, rec.openGapAfter())
		tl := rec.timeline(time.Time{}, time.Time{}, 0)
		assert.Len(t, tl.Ranges, 1, "the media is contiguous")
	})
	t.Run("a late segment", func(t *testing.T) {
		dir := t.TempDir()
		env, clk := testEnv(t)
		rec := open(t, dir, env)
		f := rec.begin(twoSec, day)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		feed(clk, f, s, 3, 2*sec)
		assert.Equal(t, 5*time.Second, rec.openGapAfter())
		g := s.next(2 * sec)
		clk.Set(s.end().Add(5 * time.Minute))
		f.Segment(g, s.ep)
		drain(t, rec)
		assert.Equal(t, 121*time.Second, rec.openGapAfter(), "the lag counts as 60 s")
		f.Close(StopStreamStopped)
		closeRec(t, rec)
		rec = open(t, dir, env)
		assert.Equal(t, 5*time.Second, rec.openGapAfter(), "the lag is learnt again after an open")
	})
	t.Run("nothing recorded", func(t *testing.T) {
		env, _ := testEnv(t)
		rec := open(t, t.TempDir(), env)
		rec.begin(twoSec, day)
		in := rec.info()
		assert.True(t, in.Attached)
		assert.False(t, in.Recording)
	})
}

// TestMergeAcrossChunks: contiguous media over many chunks is one range, live and after a crash and a reopen.
func TestMergeAcrossChunks(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	env.tuning.ChunkSpan = 4 * time.Second
	k := &killFS{fileOps: osFiles}
	env.fs = k
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 9, 2*sec)
	drain(t, rec)
	require.Equal(t, []uint64{0, 2, 4, 6, 8}, chunkIDs(t, dir, "idx"))
	want := Timeline{
		Oldest: micro(t0), Newest: micro(s.end()), Ranges: []Range{{From: micro(t0), To: micro(s.end())}}, Gaps: []Gap{},
	}
	check := func(rec *recording) {
		t.Helper()
		tl := rec.timeline(time.Time{}, time.Time{}, 0)
		assert.Equal(t, want, tl)
		in := rec.info()
		assert.Equal(t, tl.Oldest, in.Oldest)
		assert.Equal(t, tl.Newest, in.Newest)
		assert.Equal(t, uint64(9), in.Segments)
	}
	check(rec)
	abandon(t, rec, k)
	env.fs = osFiles
	rec = open(t, dir, env)
	check(rec)
}

// TestOneSecondBoundary: a hole of exactly 1 s is one range, one tick more is two, live and from summaries alike.
func TestOneSecondBoundary(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 1, 2*sec)
	s.pts += sec
	feed(clk, f, s, 1, 2*sec)
	s.pts += sec + 1
	start := s.pts
	feed(clk, f, s, 1, 2*sec)
	drain(t, rec)
	want := []Range{{From: micro(t0), To: micro(t0.Add(5 * time.Second))}, {From: micro(s.ep.WallAt(start)), To: micro(s.end())}}
	assert.Equal(t, want, rec.timeline(time.Time{}, time.Time{}, 0).Ranges)
	f.Close(StopStreamStopped)
	closeRec(t, rec)
	sum, err := readSummary(dir, 0, osFiles)
	require.NoError(t, err)
	assert.Len(t, sum.Ranges, 2)
	rec = open(t, dir, env)
	assert.Equal(t, want, rec.timeline(time.Time{}, time.Time{}, 0).Ranges)
}

// TestPeriodFirst: First is the smallest earliest time over the first recorded segment's parts, and a period
// whose first segment was dropped takes its First and its wall from the segment that is recorded.
func TestPeriodFirst(t *testing.T) {
	t.Run("audio before video", func(t *testing.T) {
		env, clk := testEnv(t)
		rec := open(t, t.TempDir(), env)
		f := rec.begin(twoSec, day)
		ep := epoch(0, 10*sec, t0, vid(0), aud(1))
		g := seg(0, ep, 10*sec, 2*sec)
		g.Parts[1].Timing.Earliest -= 24000 // 0.5 s at 48 kHz
		clk.Set(ep.WallAt(g.End))
		f.Segment(g, ep)
		drain(t, rec)
		w, ok := rec.run(0, 0)
		require.True(t, ok)
		assert.Equal(t, 10*sec-sec/2, w.Periods[0].First)
	})
	t.Run("a dropped first segment", func(t *testing.T) {
		env, clk := testEnv(t)
		var failing atomic.Bool
		env.tuning.FailWrites = func() error {
			if failing.Load() {
				return syscall.ENOSPC
			}
			return nil
		}
		rec := open(t, t.TempDir(), env)
		f := rec.begin(twoSec, day)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		feed(clk, f, s, 3, 2*sec)
		end := s.end()
		f.Close(StopStreamRestarted)
		drain(t, rec)
		tickNow(t, rec) // sealed: the next segment creates a chunk

		f = rec.begin(twoSec, day)
		ep := epoch(0, 0, end.Add(-500*time.Millisecond), vid(0), aud(1)) // a clock stepped back
		s = newSrc(ep)
		failing.Store(true)
		feed(clk, f, s, 1, 2*sec) // dropped: its period would move by 500 ms
		failing.Store(false)
		clk.Add(5 * time.Second)
		f.Segment(s.next(2*sec), ep)
		drain(t, rec)
		w, ok := rec.run(3, 3)
		require.True(t, ok)
		p := w.Periods[w.Segs[0].Period]
		assert.Equal(t, 2*sec, p.First, "the recorded segment's start")
		assert.Equal(t, ep.Wall.UnixMicro(), p.WallUS, "the recorded segment needs no move")
		assert.True(t, w.Segs[0].Disc)
	})
}

// TestFailedEmptyChunkRemoved: a chunk abandoned with no segment, whose removal failed, is deleted before the next
// chunk takes its name.
func TestFailedEmptyChunkRemoved(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	var datN atomic.Int32
	ff := newFailing(func(op, name string, _ int) bool {
		if op == "write" && strings.HasSuffix(name, ".dat") {
			return datN.Add(1) == 3 // the two inits, then the first part
		}
		return op == "remove"
	})
	env.fs = ff
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 1, 2*sec)
	require.Equal(t, []uint64{0}, chunkIDs(t, dir, "idx"), "the failed chunk could not be removed")
	ff.set(nil)
	clk.Add(5 * time.Second)
	f.Segment(s.next(2*sec), s.ep)
	drain(t, rec)
	in := rec.info()
	assert.Equal(t, uint64(1), in.Dropped.Write)
	assert.Equal(t, uint64(1), in.Segments)
	assert.Equal(t, []uint64{0}, chunkIDs(t, dir, "idx"))
	w, ok := rec.run(0, 0)
	require.True(t, ok)
	assert.Equal(t, uint64(0), w.Segs[0].Parts[0].N)
}

// TestTempsRemovedAtOpen: an open removes every *.tmp a cut write left, and nothing else.
func TestTempsRemovedAtOpen(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{chunkName(0, "sum.tmp"), "state.json.tmp", "meta.json.tmp", "x.tmp", "keep.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o640))
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "d.tmp"), 0o750))
	env, _ := testEnv(t)
	open(t, dir, env)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	assert.Equal(t, []string{"d.tmp", "keep.txt"}, names)
}

// TestSetLimitsBeforeOpen: limits given before the open ends win over limits.json, and are written.
func TestSetLimitsBeforeOpen(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, limitsFile), encodeLimits(Limits{RetentionHours: 48}), 0o640))
	gate := make(chan struct{})
	env, _ := testEnv(t)
	env.fs = newSpy(gate)
	rec := newRecording("cam", dir, env)
	t.Cleanup(func() { closeRec(t, rec) })
	rec.setLimits(Limits{RetentionHours: 12})
	close(gate)
	drain(t, rec)
	assert.Equal(t, Limits{RetentionHours: 12}, rec.limits())
	b, err := os.ReadFile(filepath.Join(dir, limitsFile))
	require.NoError(t, err)
	assert.Equal(t, encodeLimits(Limits{RetentionHours: 12}), b)
}

// TestCountersPerTrack: every track's counter is the largest over every summary and state.json, so a track a
// recovered newest chunk lacks, or a stale state.json, never makes an n repeat.
func TestCountersPerTrack(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	k := &killFS{fileOps: osFiles}
	env.fs = k
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1), aud(2)))
	feed(clk, f, s, 70, 2*sec)
	f.Close(StopStreamRestarted)
	drain(t, rec)
	tickNow(t, rec)
	f = rec.begin(twoSec, day)
	s2 := newSrc(epoch(0, 0, s.end(), vid(0), aud(1)))
	feed(clk, f, s2, 30, 2*sec)
	drain(t, rec)
	abandon(t, rec, k) // the newest chunk is recovered at the open: its counters are its own records'
	require.NoError(t, os.WriteFile(filepath.Join(dir, stateFile),
		[]byte(`{"seq":5,"period":0,"session":0,"dseq":0,"n":{"0":5},"maps":{}}`), 0o640))

	env.fs = osFiles
	rec = open(t, dir, env)
	newest, err := readSummary(dir, 70, osFiles)
	require.NoError(t, err)
	require.NotContains(t, newest.Next.N, 2, "the recovered chunk does not know track 2")
	f = rec.begin(twoSec, day)
	s3 := newSrc(epoch(0, 0, s2.end().Add(time.Minute), vid(0), aud(1), aud(2)))
	feed(clk, f, s3, 1, 2*sec)
	drain(t, rec)
	w, ok := rec.run(100, 100)
	require.True(t, ok)
	n := map[int]uint64{}
	for _, p := range w.Segs[0].Parts {
		n[p.Track] = p.N
	}
	assert.Equal(t, map[int]uint64{0: 100 + skipN, 1: 100 + skipN, 2: 70 + skipN}, n)
	assert.Equal(t, uint32(3), w.Segs[0].Period, "periods 0 and 1 recorded, 2 skipped")
}

// TestFindInitLoadsOneChunk: an init request loads only the chunk its summary says holds the init (the final
// review's I-1). After a ladder change every later chunk carries the old period for its gap maps, but not the old
// period's other tracks; a track no chunk holds is a miss with no load at all, every time.
func TestFindInitLoadsOneChunk(t *testing.T) {
	env, clk := testEnv(t)
	opens := &idxOpens{fileOps: osFiles}
	env.fs = opens
	env.tuning.ChunkSpan = 20 * time.Second
	rec := open(t, t.TempDir(), env)
	b0 := time.Unix(1_764_400_000, 0)

	// Session 1, period 0: v0 (track 0), a0 (track 1) and an unlabelled video track 2; chunks 0, 10, 20.
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, b0, vid(0), vid(2), aud(1)))
	feed(clk, f, s, 30, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	tickNow(t, rec)
	// Session 2, period 1: video only, so a0's gap map puts period 0 and its track 1 in every later chunk.
	f = rec.begin(twoSec, day)
	s = newSrc(epoch(1, 0, s.end().Add(time.Second), vid(0)))
	feed(clk, f, s, 100, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, rec)
	tickNow(t, rec)
	require.Len(t, chunkIDs(t, rec.dir, "sum"), 13)

	rec.mu.Lock()
	holding := 0
	for _, e := range rec.chunks {
		_, inP0 := slices.BinarySearch(e.sum.Periods, 0)
		holding += int(b2u(inP0))
		assert.Equal(t, e.id < 30, e.sum.hasInit(mapRef{0, 2}), "chunk %d: track 2 of period 0", e.id)
		assert.True(t, e.sum.hasInit(mapRef{0, 1}), "chunk %d: a0's map", e.id)
	}
	rec.mu.Unlock()
	require.Equal(t, 13, holding, "every chunk names period 0")

	ctx := context.Background()
	for _, c := range []struct {
		name   string
		track  int
		period uint32
		ok     bool
		chunk  uint64
		loads  int64
	}{
		{"an old period's track", 2, 0, true, 20, 1},
		{"a gap map's track", 1, 0, true, 120, 1},
		{"no such track", 99, 0, false, 0, 0},
		{"no such track again", 99, 0, false, 0, 0},
		{"no such track in the newest period", 99, 1, false, 0, 0},
		{"no such period", 0, 7, false, 0, 0},
	} {
		rec.loads.drop()
		before := opens.n.Load()
		path, sp, ok := rec.locateInit(ctx, c.track, c.period)
		require.Equal(t, c.ok, ok, c.name)
		assert.Equal(t, c.loads, opens.n.Load()-before, "%s: index loads", c.name)
		if ok {
			assert.Equal(t, chunkName(c.chunk, "dat"), filepath.Base(path), c.name)
			assert.Equal(t, initOf(0, c.track), readPath(t, path, sp), c.name)
		}
	}
}

// TestNewChunkSurvivesPowerCut: a new chunk's directory entries are synced as soon as its files exist, and dvr.dir
// once the recording's directory is made, so a power cut cannot remove a chunk that already served segments (the
// final review's I-3).
func TestNewChunkSurvivesPowerCut(t *testing.T) {
	env, clk := testEnv(t)
	var mu sync.Mutex
	var ops []string
	env.fs = newFailing(func(op, name string, _ int) bool {
		mu.Lock()
		defer mu.Unlock()
		ops = append(ops, op+" "+filepath.Base(name))
		return false
	})
	env.tuning.ChunkSpan = 20 * time.Second
	parent := t.TempDir()
	rec := open(t, filepath.Join(parent, "cam"), env)
	f := rec.begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 12, 2*sec) // chunks 0 and 10
	f.Close(StopStreamStopped)
	drain(t, rec)

	mu.Lock()
	defer mu.Unlock()
	at := func(op string) int {
		i := slices.Index(ops, op)
		require.GreaterOrEqual(t, i, 0, "no %q in %q", op, ops)
		return i
	}
	parentSync := "syncdir " + filepath.Base(parent)
	assert.Less(t, at("mkdir cam"), at(parentSync))
	assert.Equal(t, 1, strings.Count(strings.Join(ops, "\n")+"\n", parentSync+"\n"), "dvr.dir synced once")
	for _, id := range []uint64{0, 10} {
		create := at("create " + chunkName(id, "idx"))
		assert.Less(t, at(parentSync), create, "chunk %d", id)
		// The directory is synced before the header's write is followed by any other: before the first segment.
		next := slices.IndexFunc(ops[create+1:], func(op string) bool { return op == "syncdir cam" })
		require.GreaterOrEqual(t, next, 0, "chunk %d", id)
		for _, op := range ops[create+1 : create+1+next] {
			assert.NotContains(t, op, ".dat", "chunk %d: no media before the directory sync", id)
		}
	}
}

// TestEmptiedChunkSkipsNumbers: a chunk whose files survive a power cut empty (their entries synced, their data not)
// is a chunk without a summary: the open skips every n and a period, so no part URL is handed out again.
func TestEmptiedChunkSkipsNumbers(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	k := &killFS{fileOps: osFiles}
	env.fs = k
	env.tuning.ChunkSpan = 20 * time.Second
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 13, 2*sec) // chunk 0 sealed, chunk 10 open with seq 10 to 12
	drain(t, rec)
	abandon(t, rec, k)
	require.Equal(t, []uint64{0}, chunkIDs(t, dir, "sum"))
	for _, ext := range []string{"idx", "dat"} {
		require.NoError(t, os.Truncate(filepath.Join(dir, chunkName(10, ext)), 0))
	}

	env.fs = osFiles
	rec = open(t, dir, env)
	seq, n, period := nextNumbers(t, rec, clk, s.end().Add(time.Minute))
	assert.Equal(t, uint64(10), seq, "seq 10 to 12 were lost with the chunk")
	assert.Equal(t, map[int]uint64{0: 10 + skipN, 1: 10 + skipN}, n, "n 10 to 12 were served: never again")
	assert.Equal(t, uint32(2), period)
}
