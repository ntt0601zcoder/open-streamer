package dvr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
)

// Limits are what a recording is kept under (R-DV6). RetentionHours is 1 to 8760; MaxBytes 0 means no cap.
type Limits struct {
	RetentionHours int
	MaxBytes       int64
}

// Tuning replaces constants, for tests. A zero field keeps the rule of R-DV7, R-DV8 and R-DV14.
type Tuning struct {
	ChunkSpan  time.Duration // the wall span after which a chunk rotates; 0 means 1 h
	ChunkBytes int64         // the size at which a chunk rotates; 0 means R-DV7's rule
	SweepEvery time.Duration // Library.Run's sweep period; 0 means 10 s (R-DV14)
	TickEvery  time.Duration // Library.Run's tick period; 0 means 1 s, so each recording syncs on its own phase (R-DV8)
	FailWrites func() error  // asked before every write to a chunk; a non-nil error is that write's error
}

// recEnv is what a recording takes from its library.
type recEnv struct {
	fs     fileOps
	now    func() time.Time
	log    *slog.Logger
	tuning Tuning
	after  <-chan struct{} // when set, the writer opens the recording only once it is closed (a removal of its directory)
	prev   <-chan struct{} // when set, the writer opens only once it is closed: the done of a writer still on the directory
}

// The rules of R-DV6 to R-DV9 and R-DV23 as numbers.
const (
	defaultRetentionHours = 8760 // a recording without limits.json (R-DV6)
	queueSegs             = 16   // R-DV9
	queueBytes            = 64 << 20
	syncEvery             = 10 * time.Second // R-DV8
	retryAfter            = 5 * time.Second  // R-DV9: a write is tried again this long after a failure
	defaultChunkSpan      = time.Hour        // R-DV7
	defaultChunkBytes     = 1 << 30
	minChunkBytes         = 64 << 20
	skipN                 = 64 // R-DV8: what every track's n advances by after an unclean stop
	maxLoaded             = 8  // R-DV22: sealed chunk indexes kept per recording
	dirMode               = 0o750
	maxSmallFile          = 1 << 20 // meta.json, limits.json, state.json
)

// maxArrivalLag caps the arrival lag the threshold of openGapAfter learns (R-DV23).
const maxArrivalLag = 60 * time.Second

// The files of a recording beside its chunks (R-DV7).
const (
	metaFile   = "meta.json"
	limitsFile = "limits.json"
	stateFile  = "state.json"
)

// errOpening is what opened returns before the first open has ended.
var errOpening = errors.New("dvr: open: in progress")

// The request bits a caller posts to the writer, coalesced.
const (
	reqTick uint32 = 1 << iota
	reqLimits
	reqReopen
	reqSeal  // seal the open chunk, or recover the abandoned one, when it lies wholly below the floor (R-DV14)
	reqState // write state.json: a witness summary waits for it (R-DV8, R-DV14)
)

// recording is one stream's archive: a directory of chunks (R-DV7) and the goroutine that writes it.
//
// The writer goroutine (writer, in feed.go) does the open and every write; it takes mu only to publish what it wrote.
// Readers take mu to copy what they need and read sealed chunks' indexes and parts outside it. Nothing here does
// file I/O on a caller's goroutine except reading an index or a part.
type recording struct {
	name  string
	dir   string
	env   recEnv
	fs    fileOps
	phase time.Duration // R-DV8: the first sync is due this long after the open

	qsig    chan struct{} // a segment was queued or dropped
	rsig    chan struct{} // a request bit was set
	stopCh  chan struct{}
	stop1   sync.Once
	done    chan struct{}
	readyCh chan struct{}
	reqs    atomic.Uint32
	posted  atomic.Uint64 // test support (idle): wake-ups posted, a segment queued or dropped or a request
	handled atomic.Uint64 // test support (idle): the posts the writer had seen when it last went idle
	halting atomic.Bool   // stopping(): every later Close is StopServerStopped
	onDrop  func(reason string)

	loads   loadCache
	sweepMu sync.Mutex // one sweep at a time: held across the sweep's removes, so it is never taken under mu

	mu sync.Mutex
	// The queue (R-DV9). A segment counts against the bounds until the writer has handled it.
	queue   []qItem
	qSegs   int
	qBytes  int64
	closing bool // close was called: nothing more is queued
	// The feeds.
	attached int
	target   int64 // the segment target of the feed begun last (Feed.SetTarget)
	// The open.
	openErr error
	// Limits.
	lim        Limits
	limSet     bool   // set by setLimits, which the open must not override
	limWritten Limits // what limits.json holds, as far as the writer knows
	limOnDisk  bool
	// The index, as published by the writer.
	chunks   []chunkEntry // listed chunks, ascending
	next     uint64       // the seq the next written segment gets
	ast      int64        // meta.json's ast_us; 0 before the first segment
	newestUS int64        // the latest wall end listed
	extinfMS int64        // the largest rounded EXTINF ever indexed in this process (R-DV12)
	td       int          // EXT-X-TARGETDURATION, never lowered while the process runs
	maxLag   time.Duration
	cuts     uint64 // moves with the floor and with every chunk that leaves the index
	// Retention (R-DV14): the sweep moves the floor and retires chunks; the writer never deletes media.
	floor     uint64         // the segment-precise floor: nothing below it is listed (floorLocked)
	floorUS   int64          // the wall start of segment floor, when floorWall is set
	floorWall bool           // floorUS is known: the floor's segment was indexed when the floor moved, or since
	retired   []retiredChunk // chunks wholly below the floor, kept on disk for their grace; their parts still serve
	doomed    []retiredChunk // chunks past their grace whose files are not all removed yet, witnesses included
	rollMax   time.Duration  // the longest rolling span served since the process started (served)
	rangeMax  time.Duration  // the longest range span served
	stateSeq  uint64         // the seq counter state.json holds, as far as the writer knows
	stateHas  bool           // state.json holds counters
	// Counters and errors.
	dropped     Dropped
	recoveries  uint64 // recoveries that cut a torn tail (R-DV17)
	retiredAge  uint64 // segments the floor moved past by age (R-DV17)
	retiredSize uint64 // segments the floor moved past by size
	deleted     uint64 // the bytes of the chunks deleted
	lastErr     string
	lastErrAt   time.Time
	shownFailed bool
}

// chunkEntry is one listed chunk: a sealed one (sum), or the live one, open or abandoned by a write failure and
// awaiting its recovery, whose index the writer publishes as it writes.
type chunkEntry struct {
	id   uint64
	sum  summary
	live *liveIndex
}

// liveIndex is the live chunk's index. Its maps and slices are only added to, under the recording's mu.
type liveIndex struct {
	c        chunk
	parts    map[partKey]span
	ranges   []rangeRec
	fromUS   int64
	toUS     int64
	bytes    int64
	extinfMS int64
}

type partKey struct {
	track int
	n     uint64
}

func (e *chunkEntry) last() uint64 {
	if e.live != nil {
		return e.id + uint64(len(e.live.c.segs)) - 1
	}
	return e.sum.Last
}

func (e *chunkEntry) toUS() int64 {
	if e.live != nil {
		return e.live.toUS
	}
	return e.sum.ToUS
}

func (e *chunkEntry) fromUS() int64 {
	if e.live != nil {
		return e.live.fromUS
	}
	return e.sum.FromUS
}

func (e *chunkEntry) bytes() int64 {
	if e.live != nil {
		return e.live.bytes
	}
	return e.sum.Bytes
}

func (e *chunkEntry) ranges() []rangeRec {
	if e.live != nil {
		return e.live.ranges
	}
	return e.sum.Ranges
}

func (e *chunkEntry) hasPart(track int, n uint64) bool {
	if e.live != nil {
		_, ok := e.live.parts[partKey{track, n}]
		return ok
	}
	r, ok := e.sum.Tracks[track]
	return ok && r[0] <= n && n <= r[1]
}

// newRecording returns the recording in dir at once and starts its writer goroutine, which opens it (R-DV22): it
// removes *.tmp, recovers every chunk without a summary, reads the summaries, meta.json, limits.json and state.json,
// and then serves its queue. Nothing here, and no other method but close, does file I/O on the caller's goroutine
// other than reading an index or a part.
func newRecording(name, dir string, env recEnv) *recording {
	if env.fs == nil {
		env.fs = osFiles
	}
	if env.now == nil {
		env.now = time.Now
	}
	if env.log == nil {
		env.log = slog.New(slog.DiscardHandler)
	}
	fsys := env.fs
	if env.tuning.FailWrites != nil {
		fsys = failWritesFS{fileOps: fsys, fail: env.tuning.FailWrites}
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(name)) // a hash never fails
	rec := &recording{
		name:    name,
		dir:     dir,
		env:     env,
		fs:      fsys,
		phase:   time.Duration(h.Sum32()%uint32(syncEvery/time.Millisecond)) * time.Millisecond,
		qsig:    make(chan struct{}, 1),
		rsig:    make(chan struct{}, 1),
		stopCh:  make(chan struct{}),
		done:    make(chan struct{}),
		readyCh: make(chan struct{}),
		openErr: errOpening,
		lim:     Limits{RetentionHours: defaultRetentionHours},
		loads:   loadCache{loaded: map[uint64]*loadedChunk{}, calls: map[uint64]*loadCall{}},
	}
	go newWriter(rec).run()
	return rec
}

// wake counts a post and wakes the writer through c without blocking.
func (rec *recording) wake(c chan struct{}) {
	rec.posted.Add(1)
	select {
	case c <- struct{}{}:
	default:
	}
}

// ask posts a request bit to the writer without blocking.
func (rec *recording) ask(bit uint32) {
	rec.reqs.Or(bit)
	rec.wake(rec.rsig)
}

// idle reports whether the open has ended and the writer has handled everything posted so far. Test support.
func (rec *recording) idle() bool {
	select {
	case <-rec.done:
		return true // a writer that ended handles nothing more: what was posted to it is moot
	case <-rec.readyCh:
	default:
		return false
	}
	return rec.handled.Load() == rec.posted.Load()
}

// stopped reports whether close was called.
func (rec *recording) stopped() bool {
	select {
	case <-rec.stopCh:
		return true
	default:
		return false
	}
}

// ready is closed when the open has ended; opened then returns its error (errNewer included). reopen asks the writer,
// without blocking, to try a failed open again.
func (rec *recording) ready() <-chan struct{} { return rec.readyCh }

func (rec *recording) opened() error {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.openErr
}

func (rec *recording) reopen() { rec.ask(reqReopen) }

// close stops the writer: it writes what is queued, seals the open chunk, and returns when the writer has ended
// or ctx is done.
func (rec *recording) close(ctx context.Context) error {
	rec.mu.Lock()
	rec.closing = true
	rec.mu.Unlock()
	rec.stop1.Do(func() { close(rec.stopCh) })
	select {
	case <-rec.done:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("dvr: close: %w", ctx.Err())
	}
}

// tick asks the writer, without blocking and coalesced, to sync its open chunk if 10 s have passed since its last
// sync, and to seal it if no feed is attached.
func (rec *recording) tick() { rec.ask(reqTick) }

// stopping makes every later Close a StopServerStopped.
func (rec *recording) stopping() { rec.halting.Store(true) }

// setOnDrop sets the hook the writer calls at the first drop of each run of drops, with "queue" or "write"
// (R-DV24). It is set before the first feed and must not block.
func (rec *recording) setOnDrop(f func(reason string)) { rec.onDrop = f }

// setLimits makes l the recording's limits at once, in memory, and asks the writer, without blocking and coalesced,
// to rewrite limits.json when they differ (R-DV6).
func (rec *recording) setLimits(l Limits) {
	rec.mu.Lock()
	rec.lim, rec.limSet = l, true
	write := !rec.limOnDisk || rec.limWritten != l
	rec.mu.Unlock()
	if write {
		rec.ask(reqLimits)
	}
}

func (rec *recording) limits() Limits {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.lim
}

// Info is a recording's state (R-DV16).
type Info struct {
	Attached    bool // a feed is attached
	Recording   bool // media is arriving: a feed is attached and the newest media is within openGapAfter (R-DV23)
	Bytes       int64
	Segments    uint64 // listed
	Oldest      time.Time
	Newest      time.Time
	Dropped     Dropped
	LastError   string
	LastErrorAt time.Time
	Limits      Limits
}

// Dropped counts the segments a recording dropped, by reason (R-DV9, R-DV17).
type Dropped struct{ Queue, Write, Empty uint64 }

func (rec *recording) info() Info {
	now := rec.env.now()
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.infoLocked(now)
}

func (rec *recording) infoLocked(now time.Time) Info {
	in := Info{
		Attached:    rec.attached > 0,
		Dropped:     rec.dropped,
		LastError:   rec.lastErr,
		LastErrorAt: rec.lastErrAt,
		Limits:      rec.lim,
	}
	in.Bytes = rec.diskBytesLocked()
	floor := rec.floorLocked()
	for i := range rec.chunks {
		e := &rec.chunks[i]
		if last := e.last(); last >= floor {
			in.Segments += last - max(e.id, floor) + 1
		}
	}
	if from, ok := rec.listedFromLocked(); ok {
		in.Oldest = time.UnixMicro(from)
		in.Newest = time.UnixMicro(rec.newestUS)
		in.Recording = in.Attached && !rec.lateLocked(now)
	}
	return in
}

// diskBytesLocked is what the recording's chunks hold on disk: the listed ones, the retired ones in their grace, and
// the media of those whose delete has not ended.
func (rec *recording) diskBytesLocked() int64 {
	var n int64
	for i := range rec.chunks {
		n += rec.chunks[i].bytes()
	}
	for _, r := range rec.retired {
		n += r.sum.Bytes
	}
	for _, r := range rec.doomed {
		if !r.idxGone || !r.datGone {
			n += r.sum.Bytes
		}
	}
	return n
}

// listedFromLocked returns the wall start of the oldest listed segment, the floor's; ok false when nothing is
// listed.
func (rec *recording) listedFromLocked() (int64, bool) {
	floor := rec.floorLocked()
	if len(rec.chunks) == 0 || floor >= rec.next {
		return 0, false
	}
	if floor > rec.chunks[0].id && rec.floorWall {
		return rec.floorUS, true
	}
	return rec.chunks[0].fromUS(), true
}

// Range is a recorded interval: media is recorded from From to To, with no hole of more than 1 s (R-DV23's rule).
type Range struct{ From, To time.Time }

// Gap is a hole between two recorded ranges: nothing is recorded from Start to End. It has no reason (the user's
// decision: the archive records which times it holds, not why a time is missing).
type Gap struct{ Start, End time.Time }

// Timeline is what a recording holds within a window: the oldest and the newest recorded time, the recorded ranges
// and the gaps between consecutive ones. Oldest and Newest are zero when nothing is recorded in the window.
type Timeline struct {
	Oldest, Newest time.Time
	Ranges         []Range
	Gaps           []Gap
	Truncated      bool // more than the limit of ranges matched: the newest are returned
}

// openGapAfter is the threshold after which a recording with a feed attached reads as not recording (Info.Recording,
// R-DV23): 1 s plus twice the largest of the session target, the largest segment duration indexed and the largest
// arrival lag seen since the open (at most maxArrivalLag).
func (rec *recording) openGapAfter() time.Duration {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.openGapAfterLocked()
}

func (rec *recording) openGapAfterLocked() time.Duration {
	m := max(media.ToDuration(rec.target), time.Duration(rec.extinfMS)*time.Millisecond, rec.maxLag)
	return time.Second + 2*m
}

// lateLocked reports whether the recording lists media and now is past its newest by more than the threshold.
func (rec *recording) lateLocked(now time.Time) bool {
	_, listed := rec.listedFromLocked()
	return listed && now.Sub(time.UnixMicro(rec.newestUS)) > rec.openGapAfterLocked()
}

// longestSegment is the length of the longest segment a playlist of the recording may list, as its
// EXT-X-TARGETDURATION and the segments indexed since the open say.
func (rec *recording) longestSegment() time.Duration {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return max(time.Duration(rec.td)*time.Second, time.Duration(rec.extinfMS)*time.Millisecond, media.ToDuration(rec.target))
}

// timeline returns what the recording holds within [from, to] (zero times: unbounded): its ranges, ascending,
// merged across chunks, clipped to the segment-precise floor (R-DV23: what retention trimmed is before Oldest, not a
// gap) and to the window, the gaps between them, and the oldest and newest recorded times. With more than limit
// ranges (limit > 0) the newest limit are kept and Truncated is set. It reads summaries, the open chunk's index and
// memory only.
func (rec *recording) timeline(from, to time.Time, limit int) Timeline {
	rec.mu.Lock()
	all, floorUS := rec.rangesLocked()
	rec.mu.Unlock()
	return buildTimeline(clipRanges(all, floorUS), from, to, limit)
}

// snapshot is info and timeline as of one moment, so the two agree (the final review's Minor 9).
func (rec *recording) snapshot(from, to time.Time, limit int) (Info, Timeline) {
	now := rec.env.now()
	rec.mu.Lock()
	in := rec.infoLocked(now)
	all, floorUS := rec.rangesLocked()
	rec.mu.Unlock()
	return in, buildTimeline(clipRanges(all, floorUS), from, to, limit)
}

// rangesLocked returns the listed chunks' ranges merged, a new slice, and the wall start of the oldest listed segment.
func (rec *recording) rangesLocked() ([]rangeRec, int64) {
	var all []rangeRec
	floorUS, listed := rec.listedFromLocked()
	floor := rec.floorLocked()
	for i := range rec.chunks {
		if listed && rec.chunks[i].last() >= floor {
			all = mergeRanges(all, rec.chunks[i].ranges())
		}
	}
	return all, floorUS
}

// clipRanges drops the ranges that end at or before fromUS and starts the next one there.
func clipRanges(all []rangeRec, fromUS int64) []rangeRec {
	i := 0
	for i < len(all) && all[i].ToUS <= fromUS {
		i++
	}
	all = all[i:]
	if len(all) > 0 {
		all[0].FromUS = max(all[0].FromUS, fromUS)
	}
	return all
}

// mergeRanges appends a chunk's ranges to the ranges of the chunks before it, by R-DV23's 1 s rule: a range that
// starts within 1 s of the latest end continues it.
func mergeRanges(all, next []rangeRec) []rangeRec {
	for _, r := range next {
		all = addRange(all, r.FromUS, r.ToUS)
	}
	return all
}

// addRange adds the walls of a segment, or of a range, to ascending ranges by R-DV23's 1 s rule. It is the one
// place that decides what is one range: a summary's ranges (summarize), the live chunk's and the merge across
// chunks all go through it.
func addRange(rs []rangeRec, from, to int64) []rangeRec {
	if n := len(rs); n > 0 && from-rs[n-1].ToUS <= gapUS {
		rs[n-1].ToUS = max(rs[n-1].ToUS, to)
		return rs
	}
	return append(rs, rangeRec{FromUS: from, ToUS: to})
}

// buildTimeline clips merged ranges to a window and derives the gaps, the oldest and the newest from them.
func buildTimeline(all []rangeRec, from, to time.Time, limit int) Timeline {
	fromUS, toUS := int64(math.MinInt64), int64(math.MaxInt64)
	if !from.IsZero() {
		fromUS = from.UnixMicro()
	}
	if !to.IsZero() {
		toUS = to.UnixMicro()
	}
	tl := Timeline{Ranges: []Range{}, Gaps: []Gap{}}
	for _, r := range all {
		if r.ToUS < fromUS || r.FromUS > toUS {
			continue
		}
		tl.Ranges = append(tl.Ranges, Range{From: time.UnixMicro(max(r.FromUS, fromUS)), To: time.UnixMicro(min(r.ToUS, toUS))})
	}
	if limit > 0 && len(tl.Ranges) > limit {
		tl.Ranges, tl.Truncated = tl.Ranges[len(tl.Ranges)-limit:], true
	}
	for i, r := range tl.Ranges {
		if i > 0 {
			tl.Gaps = append(tl.Gaps, Gap{Start: tl.Ranges[i-1].To, End: r.From})
		}
	}
	if n := len(tl.Ranges); n > 0 {
		tl.Oldest, tl.Newest = tl.Ranges[0].From, tl.Ranges[n-1].To
	}
	return tl
}

// window is a run of segments and what a builder needs to list them (Tasks 9 and 11).
type window struct {
	AST        time.Time
	Target     int64 // the largest target the segments were cut by
	EdgeTarget int64 // the largest of the last live.DelaySegments ones: what a rolling MPD goes by
	TargetDur  int   // EXT-X-TARGETDURATION, R-DV12
	Segs       []segRec
	Periods    map[uint32]periodRec
	Tracks     map[mapRef]trackRec
}

// wallOf returns the wall of stream time pts in a period: WallUS + (pts − Anchor), floored to the microsecond as
// wallUS is, so summaries and the index agree.
func wallOf(p periodRec, pts int64) time.Time {
	return time.UnixMicro(wallUS(p, pts))
}

// runPart is a chunk of a run as run copies it under mu: a sealed chunk's id, or the live chunk's segments and the
// records they name.
type runPart struct {
	id   uint64
	live *chunk // a copy of the live chunk's maps and its segments
}

// run returns the segments from seq first to last, both included, with what a builder needs; ok is false when
// any of them is gone.
func (rec *recording) run(first, last uint64) (window, bool) {
	rec.mu.Lock()
	if len(rec.chunks) == 0 || first > last || first < rec.floorLocked() || last >= rec.next {
		rec.mu.Unlock()
		return window{}, false
	}
	w := window{
		AST:     time.UnixMicro(rec.ast),
		Periods: map[uint32]periodRec{},
		Tracks:  map[mapRef]trackRec{},
	}
	var parts []runPart
	for i := range rec.chunks {
		e := &rec.chunks[i]
		if e.last() < first || e.id > last {
			continue
		}
		if e.live == nil {
			parts = append(parts, runPart{id: e.id})
			continue
		}
		lo, hi := max(first, e.id)-e.id, min(last, e.last())-e.id
		c := &chunk{id: e.id, segs: e.live.c.segs[lo : hi+1], periods: map[uint32]periodRec{}, tracks: map[mapRef]trackRec{}}
		for _, s := range c.segs {
			addRefs(c, &e.live.c, s)
		}
		parts = append(parts, runPart{id: e.id, live: c})
	}
	extinf := rec.extinfMS
	rec.mu.Unlock()

	// A run over more sealed chunks than the cache keeps would evict every kept index and load each again at the
	// next build (a rolling 2 h playlist over 64 MiB chunks): it reads the ones not kept without keeping them, so
	// the indexes a part request or a selection loaded stay (Task 11, Task 9's review).
	sealed := 0
	for _, p := range parts {
		sealed += int(b2u(p.live == nil))
	}
	get := rec.loads.get
	if sealed > maxLoaded {
		get = rec.loads.peek
	}
	for _, p := range parts {
		c := p.live
		if c == nil {
			lc, err := get(p.id, rec.loadChunk)
			if err != nil {
				return window{}, false
			}
			c = lc.c
		}
		for _, s := range c.segs {
			if s.Seq < first || s.Seq > last {
				continue
			}
			w.Segs = append(w.Segs, s)
			addRefs(&chunk{periods: w.Periods, tracks: w.Tracks}, c, s)
		}
	}
	if uint64(len(w.Segs)) != last-first+1 || w.Segs[0].Seq != first {
		return window{}, false // a chunk lost segments the index listed (a recovery cut them)
	}
	for i, s := range w.Segs {
		t := s.Target
		if t == 0 {
			t = w.Periods[s.Period].Target
		}
		w.Target = max(w.Target, t)
		if len(w.Segs)-i <= live.DelaySegments {
			w.EdgeTarget = max(w.EdgeTarget, t)
		}
	}
	td := max(int(math.Ceil(float64(w.Target)/media.ClockRate)), int(math.Round(float64(extinf)/1000)))
	rec.mu.Lock()
	rec.td = max(rec.td, td)
	w.TargetDur = rec.td
	rec.mu.Unlock()
	return w, true
}

// addRefs copies into dst the period of s and the tracks of its parts and of its gap maps, from src.
func addRefs(dst, src *chunk, s segRec) {
	dst.periods[s.Period] = src.periods[s.Period]
	for _, p := range s.Parts {
		m := mapRef{s.Period, p.Track}
		dst.tracks[m] = src.tracks[m]
	}
	for _, m := range s.Gaps {
		dst.periods[m.Period] = src.periods[m.Period]
		dst.tracks[m] = src.tracks[m]
	}
}

// bounds returns the floor (the first listed seq, segment-precise: R-DV14), the seq after the newest indexed one,
// and the latest wall end of a listed segment. With nothing listed the floor is the next seq and newest is zero.
func (rec *recording) bounds() (floor, next uint64, newest time.Time) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if _, ok := rec.listedFromLocked(); !ok {
		return rec.next, rec.next, time.Time{}
	}
	return rec.floorLocked(), rec.next, time.UnixMicro(rec.newestUS)
}

// floorLocked is the floor as bounds returns it: the sweep's, never below the first listed chunk.
func (rec *recording) floorLocked() uint64 {
	if len(rec.chunks) == 0 {
		return max(rec.floor, rec.next)
	}
	return min(max(rec.floor, rec.chunks[0].id), rec.next)
}

// cutCount moves whenever the floor moves or a chunk leaves the index, and with nothing else: a final range's body
// stays valid until it moves (R-DV22, N13; Task 11's cache reads it).
func (rec *recording) cutCount() uint64 {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.cuts
}

// setChunksLocked replaces the listed chunks and moves cuts when the floor moved or a chunk left.
func (rec *recording) setChunksLocked(chunks []chunkEntry) {
	floor, n := rec.floorLocked(), len(rec.chunks)
	left := false
	for i := range rec.chunks {
		if _, ok := slices.BinarySearchFunc(chunks, rec.chunks[i].id, func(e chunkEntry, id uint64) int {
			return cmpU64(e.id, id)
		}); !ok {
			left = true
		}
	}
	rec.chunks = chunks
	if left || (n > 0 && rec.floorLocked() != floor) {
		rec.cuts++
	}
}

func cmpU64(a, b uint64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// find returns the listed chunk holding seq; ok false when none does. mu is held.
func (rec *recording) findLocked(seq uint64) (chunkEntry, bool) {
	i, found := slices.BinarySearchFunc(rec.chunks, seq, func(e chunkEntry, s uint64) int { return cmpU64(e.id, s) })
	if !found {
		i--
	}
	if i < 0 || i >= len(rec.chunks) || seq > rec.chunks[i].last() {
		return chunkEntry{}, false
	}
	return rec.chunks[i], true
}

// segAt returns segment seq and its period; ok false when it is not indexed. It loads a sealed chunk when it must.
func (rec *recording) segAt(seq uint64) (segRec, periodRec, bool) {
	rec.mu.Lock()
	e, ok := rec.findLocked(seq)
	if ok && e.live != nil {
		s := e.live.c.segs[seq-e.id]
		p := e.live.c.periods[s.Period]
		rec.mu.Unlock()
		return s, p, true
	}
	rec.mu.Unlock()
	if !ok {
		return segRec{}, periodRec{}, false
	}
	lc, err := rec.loads.get(e.id, rec.loadChunk)
	if err != nil || seq-e.id >= uint64(len(lc.c.segs)) {
		return segRec{}, periodRec{}, false
	}
	s := lc.c.segs[seq-e.id]
	return s, lc.c.periods[s.Period], true
}

// walls returns a segment's wall start and end; ok false when it is not indexed. It reads summaries and loaded
// chunks, and loads a sealed chunk when it must (single flight, at most 8 kept).
func (rec *recording) walls(seq uint64) (from, to time.Time, ok bool) {
	s, p, ok := rec.segAt(seq)
	if !ok {
		return time.Time{}, time.Time{}, false
	}
	return wallOf(p, s.Start), wallOf(p, s.End), true
}

// seek returns the first seq at or above the floor whose wall end is after t, searching chunk summaries by ToUS.
func (rec *recording) seek(t time.Time) (seq uint64, ok bool) {
	tUS := t.UnixMicro()
	rec.mu.Lock()
	var e chunkEntry
	found := false
	floor := rec.floorLocked()
	for i := range rec.chunks {
		if rec.chunks[i].last() >= floor && rec.chunks[i].toUS() > tUS {
			e, found = rec.chunks[i], true
			break
		}
	}
	var segs []segRec
	var periods map[uint32]periodRec
	if found && e.live != nil {
		segs = e.live.c.segs
		periods = make(map[uint32]periodRec, len(e.live.c.periods))
		for k, v := range e.live.c.periods {
			periods[k] = v
		}
	}
	rec.mu.Unlock()
	if !found {
		return 0, false
	}
	if segs == nil {
		lc, err := rec.loads.get(e.id, rec.loadChunk)
		if err != nil {
			return 0, false
		}
		segs, periods = lc.c.segs, lc.c.periods
	}
	for _, s := range segs {
		if s.Seq >= floor && wallUS(periods[s.Period], s.End) > tUS {
			return s.Seq, true
		}
	}
	return 0, false
}

// locatePart returns the file and the span of track's part n; ok false when it is not indexed. A retired chunk's
// parts are found until its grace has passed (R-DV14): a playlist served before the floor moved may list them.
func (rec *recording) locatePart(track int, n uint64) (path string, sp span, ok bool) {
	rec.mu.Lock()
	var e chunkEntry
	found := false
	for i := len(rec.chunks) - 1; i >= 0; i-- {
		if rec.chunks[i].hasPart(track, n) {
			e, found = rec.chunks[i], true
			break
		}
	}
	for i := len(rec.retired) - 1; i >= 0 && !found; i-- {
		if r := (chunkEntry{id: rec.retired[i].id, sum: rec.retired[i].sum}); r.hasPart(track, n) {
			e, found = r, true
		}
	}
	if found && e.live != nil {
		sp = e.live.parts[partKey{track, n}]
	}
	rec.mu.Unlock()
	if !found {
		return "", span{}, false
	}
	if e.live == nil {
		lc, err := rec.loads.get(e.id, rec.loadChunk)
		if err != nil {
			return "", span{}, false
		}
		if sp, ok = lc.parts[partKey{track, n}]; !ok {
			return "", span{}, false
		}
	}
	return filepath.Join(rec.dir, chunkName(e.id, "dat")), sp, true
}

// locateInit returns the file and the span of a track's init in a period, from the newest listed chunk that holds
// it; ok false when none does. A request's context bounds it (findInit).
func (rec *recording) locateInit(ctx context.Context, track int, period uint32) (path string, sp span, ok bool) {
	id, k, _, ok := rec.findInit(ctx.Done(), mapRef{period, track})
	if !ok {
		return "", span{}, false
	}
	return filepath.Join(rec.dir, chunkName(id, "dat")), k.Init, true
}

// findInit returns the newest listed chunk holding the track record m, the record and its period's; then the newest
// retired chunk still in its grace that holds it. A sealed chunk's summary lists the inits it holds (Inits), so only
// a chunk that holds m is loaded: a track no chunk holds is answered from memory (the final review's I-1). The first
// candidate is loaded through the cache; one that cannot be read gives way to the next, read without keeping it,
// until done is closed (a request's context; nil for the writer, which waits for nothing).
func (rec *recording) findInit(done <-chan struct{}, m mapRef) (id uint64, k trackRec, p periodRec, ok bool) {
	rec.mu.Lock()
	var ids []uint64
	for i := len(rec.chunks) - 1; i >= 0; i-- {
		e := &rec.chunks[i]
		if e.live != nil {
			if k, ok := e.live.c.tracks[m]; ok {
				p := e.live.c.periods[m.Period]
				rec.mu.Unlock()
				return e.id, k, p, true
			}
			continue
		}
		if e.sum.hasInit(m) {
			ids = append(ids, e.id)
		}
	}
	for i := len(rec.retired) - 1; i >= 0; i-- {
		if rec.retired[i].sum.hasInit(m) {
			ids = append(ids, rec.retired[i].id)
		}
	}
	rec.mu.Unlock()
	for i, id := range ids {
		get := rec.loads.get
		if i > 0 {
			select {
			case <-done:
				return 0, trackRec{}, periodRec{}, false
			default:
			}
			get = rec.loads.peek
		}
		lc, err := get(id, rec.loadChunk)
		if err != nil {
			continue
		}
		if k, ok := lc.c.tracks[m]; ok {
			return id, k, lc.c.periods[m.Period], true
		}
	}
	return 0, trackRec{}, periodRec{}, false
}

// loadChunk reads a sealed chunk's index for the cache.
func (rec *recording) loadChunk(id uint64) (*loadedChunk, error) {
	c, err := loadChunk(rec.dir, id, rec.fs)
	if err != nil {
		return nil, err
	}
	return newLoaded(c), nil
}

func newLoaded(c *chunk) *loadedChunk {
	lc := &loadedChunk{c: c, parts: map[partKey]span{}}
	for _, s := range c.segs {
		for _, p := range s.Parts {
			lc.parts[partKey{p.Track, p.N}] = p.Data
		}
	}
	return lc
}

// loadedChunk is a sealed chunk's index and where each of its parts is.
type loadedChunk struct {
	c     *chunk
	parts map[partKey]span
}

// loadCache keeps up to maxLoaded sealed chunk indexes and loads each once for concurrent callers (R-DV22).
type loadCache struct {
	mu     sync.Mutex
	loaded map[uint64]*loadedChunk
	order  []uint64 // least recently used first
	calls  map[uint64]*loadCall
}

type loadCall struct {
	done chan struct{}
	lc   *loadedChunk
	err  error
}

// get returns chunk id's index, loading it with load when it is not kept and no other caller is loading it.
func (lc *loadCache) get(id uint64, load func(uint64) (*loadedChunk, error)) (*loadedChunk, error) {
	return lc.fetch(id, load, true)
}

// peek is get without keeping what it loads, nor marking a kept index used: a scan of many chunks leaves the cache
// as it was. A load in progress for id is waited for and shared.
func (lc *loadCache) peek(id uint64, load func(uint64) (*loadedChunk, error)) (*loadedChunk, error) {
	return lc.fetch(id, load, false)
}

func (lc *loadCache) fetch(id uint64, load func(uint64) (*loadedChunk, error), keep bool) (*loadedChunk, error) {
	lc.mu.Lock()
	if c, ok := lc.loaded[id]; ok {
		if keep {
			lc.touchLocked(id)
		}
		lc.mu.Unlock()
		return c, nil
	}
	if call, ok := lc.calls[id]; ok {
		// A get that joins a load a peek started shares its result but does not keep it: the index is kept by the
		// next get that loads it. Only a scan larger than the cache peeks, so this costs at most one more load.
		lc.mu.Unlock()
		<-call.done
		return call.lc, call.err
	}
	call := &loadCall{done: make(chan struct{})}
	lc.calls[id] = call
	lc.mu.Unlock()

	call.lc, call.err = load(id)

	lc.mu.Lock()
	delete(lc.calls, id)
	if call.err == nil && keep {
		lc.putLocked(id, call.lc)
	}
	lc.mu.Unlock()
	close(call.done)
	return call.lc, call.err
}

// put keeps an index the writer already has (a chunk it just sealed).
func (lc *loadCache) put(id uint64, c *loadedChunk) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	lc.putLocked(id, c)
}

func (lc *loadCache) putLocked(id uint64, c *loadedChunk) {
	if _, ok := lc.loaded[id]; !ok && len(lc.loaded) >= maxLoaded {
		delete(lc.loaded, lc.order[0])
		lc.order = lc.order[1:]
	}
	lc.loaded[id] = c
	lc.touchLocked(id)
}

func (lc *loadCache) touchLocked(id uint64) {
	if i := slices.Index(lc.order, id); i >= 0 {
		lc.order = slices.Delete(lc.order, i, i+1)
	}
	lc.order = append(lc.order, id)
}

// evict forgets one chunk's index (a chunk the sweep deletes).
func (lc *loadCache) evict(id uint64) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if _, ok := lc.loaded[id]; ok {
		delete(lc.loaded, id)
		lc.order = slices.DeleteFunc(lc.order, func(x uint64) bool { return x == id })
	}
}

// drop forgets every kept index (a reopen).
func (lc *loadCache) drop() {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	clear(lc.loaded)
	lc.order = nil
}

// size returns the number of indexes kept. Test support.
func (lc *loadCache) size() int {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	return len(lc.loaded)
}

// chunkBytes is R-DV7's size rule: 1 GiB, or a cap's eighth when a cap is set, never below 64 MiB.
func chunkBytes(l Limits, t Tuning) int64 {
	switch {
	case t.ChunkBytes > 0:
		return t.ChunkBytes
	case l.MaxBytes > 0:
		return min(defaultChunkBytes, max(minChunkBytes, l.MaxBytes/8))
	}
	return defaultChunkBytes
}

// chunkSpan is R-DV7's wall rule.
func chunkSpan(t Tuning) time.Duration {
	if t.ChunkSpan > 0 {
		return t.ChunkSpan
	}
	return defaultChunkSpan
}

// limitsJSON is limits.json (R-DV6).
type limitsJSON struct {
	RetentionHours int   `json:"retention_hours"`
	MaxSizeMB      int64 `json:"max_size_mb"`
}

// metaJSON is meta.json (R-DV7).
type metaJSON struct {
	V     int   `json:"v"`
	ASTUS int64 `json:"ast_us"`
}

func encodeLimits(l Limits) []byte {
	b, _ := json.Marshal(limitsJSON{RetentionHours: l.RetentionHours, MaxSizeMB: (l.MaxBytes + 1<<20 - 1) >> 20}) // a struct of ints always marshals
	return b
}

func decodeLimits(b []byte) (Limits, bool) {
	var j limitsJSON
	if json.Unmarshal(b, &j) != nil || j.RetentionHours < 1 || j.RetentionHours > defaultRetentionHours ||
		j.MaxSizeMB < 0 || j.MaxSizeMB > math.MaxInt64>>20 {
		return Limits{}, false
	}
	return Limits{RetentionHours: j.RetentionHours, MaxBytes: j.MaxSizeMB << 20}, true
}

// readSmall reads a small file of the recording; ok false when it does not exist.
func readSmall(fsys fileOps, name string) (b []byte, ok bool, err error) {
	f, err := fsys.OpenFile(name, os.O_RDONLY|oNoFollow, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, noPath(err)
	}
	defer func() { _ = f.Close() }() // read only
	size, err := fileSize(f)
	if err != nil {
		return nil, false, err
	}
	if size > maxSmallFile {
		return nil, false, errors.New("too large")
	}
	b = make([]byte, size)
	if n, err := f.ReadAt(b, 0); n < len(b) || (err != nil && !errors.Is(err, io.EOF)) {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return nil, false, noPath(err)
	}
	return b, true, nil
}

// peekNewer reports errNewer when chunk id's header names a version above this build's. It reads only.
func peekNewer(dir string, id uint64, fsys fileOps) error {
	f, err := fsys.OpenFile(filepath.Join(dir, chunkName(id, "idx")), os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return nil // recovery handles a missing or unreadable index
	}
	defer func() { _ = f.Close() }() // read only
	size, err := fileSize(f)
	if err != nil {
		return nil
	}
	r, err := newRecReader(f, size).next()
	if err == nil && r.kind == kindHeader && r.h.V > formatVersion {
		return errNewer
	}
	return nil
}

// parseChunkName returns a chunk file's id and extension ("dat", "idx", "sum"); ok false for any other name.
func parseChunkName(name string) (id uint64, ext string, ok bool) {
	base, ext, found := strings.Cut(name, ".")
	if !found || len(base) != 20 || (ext != "dat" && ext != "idx" && ext != "sum") {
		return 0, "", false
	}
	id, err := strconv.ParseUint(base, 10, 64)
	if err != nil || chunkName(id, ext) != name {
		return 0, "", false
	}
	return id, ext, true
}

// mergeCounters raises c to n field by field; n's maps win when it is at least as new (its Seq).
func mergeCounters(c *counters, n counters) {
	if n.Seq >= c.Seq {
		for r, m := range n.Maps {
			c.Maps[r] = m
		}
	}
	c.Seq = max(c.Seq, n.Seq)
	c.Period = max(c.Period, n.Period)
	c.Session = max(c.Session, n.Session)
	c.DSeq = max(c.DSeq, n.DSeq)
	for t, v := range n.N {
		c.N[t] = max(c.N[t], v)
	}
}

// ticksOf converts a part's earliest time in its timescale to 90 kHz ticks, rounded down.
func ticksOf(v uint64, scale uint32) int64 {
	if scale == 0 {
		return 0
	}
	hi, lo := bits.Mul64(v, media.ClockRate)
	if hi >= uint64(scale) {
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, uint64(scale))
	return int64(min(q, math.MaxInt64))
}

// failWritesFS asks fail before every write to a chunk's .dat or .idx (Tuning.FailWrites).
type failWritesFS struct {
	fileOps
	fail func() error
}

// OpenFile opens a file, wrapping a chunk file opened for writing.
func (f failWritesFS) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	fl, err := f.fileOps.OpenFile(name, flag, perm)
	ext := filepath.Ext(name)
	if err != nil || flag&(os.O_WRONLY|os.O_RDWR) == 0 || (ext != ".dat" && ext != ".idx") {
		return fl, err
	}
	return failWritesFile{file: fl, fail: f.fail}, nil
}

type failWritesFile struct {
	file
	fail func() error
}

// Write fails with fail's error, or writes.
func (f failWritesFile) Write(b []byte) (int, error) {
	if err := f.fail(); err != nil {
		return 0, err
	}
	return f.file.Write(b)
}
