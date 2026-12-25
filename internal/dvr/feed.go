package dvr

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
)

// Session describes the packager a feed is attached to.
type Session struct {
	Target int64 // segment target, 90 kHz ticks; Feed.SetTarget changes it
	ABR    bool
	// EncodedKeys is the packager's live.Options.EncodedKeys: every video
	// key starts a closed GOP. Each video track records it (trackRec.IDR).
	EncodedKeys bool
	// Labels are the labels of the ladder's renditions, by video track
	// (transcode.PresentationTrack); nil without a ladder. Each video track
	// records its own (trackRec.Name).
	Labels []string
	// Renditions are the labels of the renditions recorded; nil means all.
	// Audio is always recorded. Without Labels it is ignored.
	// Feed.SetRenditions changes it.
	Renditions []string
}

// Feed is one session's sink (R-DV3): a live.Sink that queues every segment for the recording's writer.
type Feed struct {
	rec  *recording
	sess Session
	sel  atomic.Pointer[selection] // what SetRenditions chose last; never nil

	// Guarded by rec.mu.
	target   int64 // the segment target in force (SetTarget)
	closed   bool
	reason   string
	recorded bool   // the writer wrote a segment of this session
	drops    uint64 // segments of this feed dropped before the queue (full, or empty)
	seenGen  uint64 // drops as of the last segment the writer handled
	wDrop    bool   // the writer dropped a segment of this feed since it last wrote one

	// The writer's own.
	id     uint64                    // the session's number
	hasID  bool                      // id is set
	epochs map[periodKey]*sessPeriod // its periods
	moved  map[uint32]int64          // hub epoch → how far its walls were moved, µs (R-DV10)
}

// selection is what a feed records of a ladder. Two calls of SetRenditions never store the same pointer, so a
// selection names its periods too (periodKey). It is immutable.
type selection struct {
	labels []string // Session.Renditions
}

// records reports whether the video track of a rendition is recorded: every track is when labels is nil, and one
// that has no label.
func (s *selection) records(label string) bool {
	return s.labels == nil || label == "" || slices.Contains(s.labels, label)
}

// periodKey is what one period of a session holds: a hub epoch, recorded under one selection. An edit of the
// renditions starts a new period, as a new epoch does, so that a period's tracks are the same from its first
// segment to its last.
type periodKey struct {
	epoch uint32
	sel   *selection
}

var _ live.Sink = (*Feed)(nil)

// begin starts a session under l, which becomes the recording's limits (setLimits). It never waits and does no I/O.
// The Feed is a live.Sink.
func (rec *recording) begin(s Session, l Limits) *Feed {
	f := &Feed{rec: rec, sess: s, target: s.Target}
	f.SetRenditions(s.Renditions)
	rec.mu.Lock()
	rec.attached++
	rec.target = s.Target
	rec.mu.Unlock()
	rec.setLimits(l)
	return f
}

// SetRenditions replaces the session's Renditions. The next segment the packager hands over starts a new period, with
// the renditions chosen now; the ones before it keep theirs, and none is lost. It never waits, and is safe to call
// concurrently with every other method. The caller passes labels that differ from those in force: the same ones start
// a new period too.
func (f *Feed) SetRenditions(labels []string) {
	f.sel.Store(&selection{labels: slices.Clone(labels)})
}

// label returns the rendition's label of a video track; "" when it has none.
func (s Session) label(track int) string {
	if !s.ABR || track < 0 || track >= len(s.Labels) {
		return ""
	}
	return s.Labels[track]
}

// SetTarget changes the session's segment target, as the packager's changed:
// each segment records the one it came under. It never waits. A closed Feed
// ignores it.
func (f *Feed) SetTarget(target int64) {
	f.rec.mu.Lock()
	defer f.rec.mu.Unlock()
	if !f.closed {
		f.target, f.rec.target = target, target
	}
}

// qItem is what the queue holds: a segment of a feed. It holds the parts and the epoch's inits a segment records,
// never its TS bytes (R-DV9).
type qItem struct {
	feed *Feed
	seg  *qSeg
}

// qSeg is a queued segment: live's SegmentInfo without its TS, and the epoch tracks its parts need.
type qSeg struct {
	disc      bool
	forced    bool
	target    int64 // the feed's when it was queued
	start     int64
	dur       int64
	end       int64
	epoch     uint32
	sel       *selection // the feed's when the segment was queued
	anchor    int64      // the hub anchor's stream time
	wallUS    int64      // the wall at the anchor, Unix µs
	parts     []qPart
	arrived   time.Time
	bytes     int64
	gen       uint64 // the feed's drops when it was queued
	queueDrop uint64 // the recording's queue drops when it was queued
}

// qPart is one recorded part and its track's init.
type qPart struct {
	track    int
	label    string
	data     []byte
	earliest uint64
	dur      uint64
	open     bool
	k        trackRec // Init is filled by the chunk writer
	init     []byte
}

// Segment queues one segment; it never blocks (R-DV9).
func (f *Feed) Segment(seg live.SegmentInfo, ep live.EpochInfo) {
	rec := f.rec
	q := f.convert(seg, ep)
	q.arrived = rec.env.now()
	rec.mu.Lock()
	switch {
	case f.closed || rec.closing:
		rec.mu.Unlock()
		return // after Close, or a recording closed: dropped silently
	case len(q.parts) == 0:
		rec.dropped.Empty++
		f.drops++
		rec.mu.Unlock()
		return
	case rec.qSegs >= queueSegs || (rec.qSegs > 0 && rec.qBytes+q.bytes > queueBytes):
		rec.dropped.Queue++
		f.drops++
	default:
		q.gen, q.queueDrop, q.target = f.drops, rec.dropped.Queue, f.target
		rec.queue = append(rec.queue, qItem{feed: f, seg: q})
		rec.qSegs++
		rec.qBytes += q.bytes
	}
	rec.mu.Unlock()
	rec.wake(rec.qsig)
}

// convert keeps what the writer records of a segment: its parts whose epoch track has an init and a config of a
// known kind, but for the renditions the feed's selection leaves out, each labelled with its rendition (R-DV12), and
// those tracks' inits.
func (f *Feed) convert(seg live.SegmentInfo, ep live.EpochInfo) *qSeg {
	q := &qSeg{
		disc: seg.Discontinuity, forced: seg.Forced, start: seg.Start, dur: seg.Duration, end: seg.End,
		epoch: ep.Epoch, sel: f.sel.Load(), anchor: ep.Anchor.Start, wallUS: ep.Wall.UnixMicro(),
	}
	lowVideo, lowAudio := -1, -1
	for _, t := range ep.Tracks {
		if t.Config == nil {
			continue
		}
		switch t.Config.Codec.Kind() {
		case media.KindVideo:
			if lowVideo < 0 || t.Track < lowVideo {
				lowVideo = t.Track
			}
		case media.KindAudio:
			if lowAudio < 0 || t.Track < lowAudio {
				lowAudio = t.Track
			}
		}
	}
	for _, p := range seg.Parts {
		et, ok := ep.Track(p.Track)
		if !ok || et.Init == nil || et.Config == nil || p.Track < 0 || p.Track >= maxTrack {
			continue
		}
		k := trackRec{Track: p.Track, Scale: fmp4.Timescale(et.Config)}
		if validCodec(et.Codec) {
			k.Codec = et.Codec
		}
		label := ""
		switch et.Config.Codec.Kind() {
		case media.KindVideo:
			k.Kind, k.H264, k.IDR = "video", et.Config.Codec == media.CodecH264, f.sess.EncodedKeys
			if k.Name = f.sess.label(p.Track); !q.sel.records(k.Name) {
				continue
			}
			k.Width, k.Height = max(et.Config.Width, 0), max(et.Config.Height, 0)
			switch {
			case f.sess.ABR:
				label = "v" + strconv.Itoa(p.Track)
			case p.Track == lowVideo:
				label = "v0"
			}
		case media.KindAudio:
			k.Kind = "audio"
			k.Rate, k.Chans = max(et.Config.SampleRate, 0), max(et.Config.Channels, 0)
			if p.Track == lowAudio {
				label = "a0"
			}
		default:
			continue
		}
		if k.Scale == 0 {
			continue
		}
		q.parts = append(q.parts, qPart{
			track: p.Track, label: label, data: p.Data, earliest: p.Timing.Earliest, dur: p.Timing.Duration,
			open: p.OpenGOP, k: k, init: et.Init,
		})
		q.bytes += int64(len(p.Data) + len(et.Init))
	}
	return q
}

// Why a session stopped: what Feed.Close is given and returns, for the recording.stopped event (R-DV24). None is
// stored: the archive records which times it holds, not why a time is missing.
const (
	StopDVROff          = "dvr_off"
	StopStreamRestarted = "stream_restarted"
	StopStreamStopped   = "stream_stopped"
	StopServerStopped   = "server_stopped"
)

// Close ends the session; segments already queued are still written. reason is one of StopDVROff,
// StopStreamRestarted and StopStreamStopped; after stopping() it is StopServerStopped whatever is given. Close
// returns that reason; a second Close returns the first one's.
func (f *Feed) Close(reason string) string {
	rec := f.rec
	if rec.halting.Load() {
		reason = StopServerStopped
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if f.closed {
		return f.reason
	}
	f.closed, f.reason = true, reason
	rec.attached--
	return reason
}

// sessPeriod is a period of a session and whether its record is in a chunk: until it is, its First and its wall
// are those of the latest segment that tried to reach a chunk (R-DV10). Once the record is written they stay, even
// when the segment it was written for then fails: the Period may then start slightly before its first listed
// segment.
type sessPeriod struct {
	p       periodRec
	written bool
}

// initRef is a rendition's latest map as the writer last wrote it: its period, its track and the init bytes.
type initRef struct {
	m    mapRef
	p    periodRec
	k    trackRec
	init []byte
}

// writer is a recording's writer goroutine: it opens the recording, then owns its chunk writer and does every write
// of the recording's files (R-DV22).
type writer struct {
	rec *recording
	fs  fileOps
	cnt counters

	ok       bool // the open succeeded
	cw       *chunkWriter
	cwFirst  int64 // the wall start of the chunk's first segment, µs
	cwSegs   int
	live     *liveIndex
	failed   bool // a chunk abandoned by a write failure awaits its recovery
	failedID uint64
	lastFail time.Time
	broken   bool // a write failed and none was tried since: drop until retryAfter has passed

	maps      map[string]initRef // per rendition, its latest map's init
	hasWall   bool
	lastEnd   int64 // the latest wall end written, µs
	lastSeg   int64 // the wall end of the last segment written, µs
	wrote     bool  // lastSeg is a segment written in this process: the arrival lag is learnt from it
	metaDone  bool
	metaWarn  bool // a failed write of meta.json was logged
	stateWarn bool // a failed write of state.json was logged, and none succeeded since
	dropRun   bool
	seenQ     uint64
	nextSync  time.Time
	dirty     bool // counters moved since state.json was last written
	dirSynced bool // dvr.dir was synced after the recording's directory was made (ensureDir)
}

func newWriter(rec *recording) *writer {
	return &writer{rec: rec, fs: rec.fs}
}

// run opens the recording, then serves the queue, the requests and the stop until stopped.
func (w *writer) run() {
	rec := w.rec
	defer close(rec.done)
	for _, wait := range []<-chan struct{}{rec.env.after, rec.env.prev} {
		if wait == nil {
			continue
		}
		select {
		case <-wait:
		case <-rec.stopCh:
			close(rec.readyCh) // closed before it opened: errOpening stays, and nothing was touched
			return
		}
	}
	w.open()
	close(rec.readyCh)
	for {
		select {
		case <-rec.qsig:
		case <-rec.rsig:
		case <-rec.stopCh:
			seen := rec.posted.Load()
			w.drain()
			w.requests()
			w.shutdown()
			rec.handled.Store(seen)
			return
		}
		seen := rec.posted.Load()
		w.drain()
		w.requests()
		rec.handled.Store(seen)
	}
}

// drain handles every queued item, then reports a run of queue drops not followed by a queued segment.
func (w *writer) drain() {
	rec := w.rec
	for {
		rec.mu.Lock()
		if len(rec.queue) == 0 {
			q := rec.dropped.Queue
			rec.mu.Unlock()
			w.queueDrops(q)
			return
		}
		it := rec.queue[0]
		rec.mu.Unlock()
		w.queueDrops(it.seg.queueDrop)
		w.segment(it.feed, it.seg)
		rec.mu.Lock()
		rec.queue[0] = qItem{}
		rec.queue = rec.queue[1:]
		rec.qSegs--
		rec.qBytes -= it.seg.bytes
		rec.mu.Unlock()
	}
}

// queueDrops reports a run of queue drops when the recording's count passed what the writer has seen.
func (w *writer) queueDrops(q uint64) {
	if q > w.seenQ {
		w.seenQ = q
		w.dropped("queue")
	}
}

// dropped marks the first drop of a run and calls the hook.
func (w *writer) dropped(reason string) {
	if w.dropRun {
		return
	}
	w.dropRun = true
	if f := w.rec.onDrop; f != nil {
		f(reason)
	}
}

// requests handles the coalesced request bits.
func (w *writer) requests() {
	bitsSet := w.rec.reqs.Swap(0)
	if bitsSet&reqReopen != 0 && !w.ok {
		w.open()
	}
	if bitsSet&reqLimits != 0 && w.ok {
		w.writeLimits()
	}
	if bitsSet&reqTick != 0 && w.ok {
		w.tick()
	}
	if bitsSet&reqSeal != 0 && w.ok {
		w.sealBelowFloor()
	}
	if bitsSet&reqState != 0 && w.ok {
		w.writeState()
	}
}

// sealBelowFloor seals the open chunk, or recovers the one a write failure abandoned, when every segment of it lies
// below the floor, so that the sweep can retire it (R-DV14): a feed attached to a stalled input keeps its chunk open.
func (w *writer) sealBelowFloor() {
	rec := w.rec
	rec.mu.Lock()
	floor := rec.floor
	failedLast, failedListed := uint64(0), false
	if w.failed {
		if e, ok := rec.findLocked(w.failedID); ok {
			failedLast, failedListed = e.last(), true
		}
	}
	rec.mu.Unlock()
	if w.cw != nil && w.cwSegs > 0 && w.cnt.Seq <= floor {
		_ = w.closeChunk() // a failure is the recording's last error, and the chunk awaits its recovery
	}
	if w.failed && (!failedListed || failedLast < floor) {
		_ = w.recoverFailed() // tried again before the next chunk
	}
}

// fail records a write error as the recording's last error.
func (w *writer) fail(err error) {
	rec := w.rec
	now := rec.env.now()
	rec.mu.Lock()
	rec.lastErr, rec.lastErrAt = err.Error(), now
	rec.mu.Unlock()
}

// dropWrite drops a segment the writer could not write.
func (w *writer) dropWrite(f *Feed, q *qSeg, err error) {
	rec := w.rec
	rec.mu.Lock()
	rec.dropped.Write++
	f.wDrop = true
	f.seenGen = max(f.seenGen, q.gen)
	rec.mu.Unlock()
	if err != nil {
		w.fail(err)
	}
	if !w.dropRun {
		rec.env.log.Warn("dvr: a segment was not recorded", "stream", rec.name, "error", errString(err, rec))
	}
	w.dropped("write")
}

func errString(err error, rec *recording) string {
	if err != nil {
		return err.Error()
	}
	rec.mu.Lock()
	defer rec.mu.Unlock()
	return rec.lastErr
}

// abandon gives up the open chunk after an I/O error: it waits for its recovery, retried after retryAfter.
func (w *writer) abandon(err error) {
	w.cw.abandon()
	if w.cwSegs > 0 || removeChunk(w.rec.dir, w.cw.ix.c.id, w.fs) != nil {
		w.failed, w.failedID = true, w.cw.ix.c.id // recovered (or deleted, with no segment) before the next chunk
	}
	w.cw, w.live, w.cwSegs = nil, nil, 0
	w.broken, w.lastFail = true, w.rec.env.now()
	w.fail(err)
}

// segment writes one queued segment, or drops it.
func (w *writer) segment(f *Feed, q *qSeg) {
	rec := w.rec
	if !w.ok {
		rec.mu.Lock()
		err := rec.openErr
		rec.mu.Unlock()
		w.dropWrite(f, q, err)
		return
	}
	if w.broken {
		if rec.env.now().Sub(w.lastFail) < retryAfter {
			w.dropWrite(f, q, nil)
			return
		}
		w.broken = false // ensureChunk recovers the failed chunk first
	}
	w.startSession(f)

	rec.mu.Lock()
	dropped := q.gen > f.seenGen || f.wDrop
	newSession := !f.recorded
	rec.mu.Unlock()

	sp := w.period(f, q, newSession)
	p, newPeriod := sp.p, !sp.written
	s := segRec{
		Seq: w.cnt.Seq, Period: p.ID, Forced: q.forced, Start: q.start, Dur: q.dur, End: q.end, DSeq: w.cnt.DSeq,
		Disc: q.disc || dropped || (newPeriod && w.cnt.Seq > 0), // a session's first segment is a new period
	}
	if q.target != p.Target {
		s.Target = q.target
	}
	from, to := wallUS(p, q.start), wallUS(p, q.end)
	if err := w.ensureChunk(from); err != nil {
		w.dropWrite(f, q, err)
		return
	}
	if err := w.cw.period(p); err != nil {
		w.writeFailed(f, q, err)
		return
	}
	sp.written = true
	data := make([][]byte, len(q.parts))
	for i, qp := range q.parts {
		s.Parts = append(s.Parts, partRec{Track: qp.track, N: w.cnt.N[qp.track], R: qp.label, Earliest: qp.earliest, Dur: qp.dur, Open: qp.open})
		data[i] = qp.data
		k := qp.k
		k.Period = p.ID
		if err := w.ensureTrack(p, k, qp.init); err != nil {
			w.writeFailed(f, q, err)
			return
		}
	}
	if err := w.gapMaps(&s); err != nil {
		w.writeFailed(f, q, err)
		return
	}
	written, err := w.cw.segment(s, data)
	if err != nil {
		w.writeFailed(f, q, err)
		return
	}
	w.published(f, q, p, written, from, to)
}

// writeFailed drops a segment whose write failed: an I/O error abandons the chunk; a record the chunk writer
// refused (too large to be read back) leaves it usable.
func (w *writer) writeFailed(f *Feed, q *qSeg, err error) {
	if w.cw.broken {
		w.abandon(err)
	}
	w.dropWrite(f, q, err)
}

// startSession numbers a feed's session when the writer first handles one of its items.
func (w *writer) startSession(f *Feed) {
	if !f.hasID {
		f.id, f.hasID = w.cnt.Session, true
		f.epochs, f.moved = map[periodKey]*sessPeriod{}, map[uint32]int64{}
		w.cnt.Session++
		w.dirty = true
	}
}

// period returns the period of the segment's (session, hub epoch, selection), handing out a new one when it has none
// (R-DV10).
// While the period's record is in no chunk, its First and its wall are taken from this segment again.
func (w *writer) period(f *Feed, q *qSeg, newSession bool) *sessPeriod {
	key := periodKey{q.epoch, q.sel}
	sp, ok := f.epochs[key]
	if ok && sp.written {
		return sp
	}
	if !ok {
		sp = &sessPeriod{p: periodRec{ID: w.cnt.Period, Session: f.id, Target: q.target, ABR: f.sess.ABR}}
		w.cnt.Period++
		w.dirty = true
		f.epochs[key] = sp
	}
	p := &sp.p
	p.WallUS, p.Anchor, p.First = q.wallUS, q.anchor, q.start
	for i, qp := range q.parts {
		if t := ticksOf(qp.earliest, qp.k.Scale); i == 0 || t < p.First {
			p.First = t
		}
	}
	if newSession && w.hasWall {
		// R-DV10: a session's first segment starts at or after the last recorded wall end; only a clock stepped back
		// moves its period, by the shortfall rounded up to a millisecond.
		// The epoch's other periods, which SetRenditions starts, move with it.
		f.moved[q.epoch] = 0
		if short := w.lastEnd - wallUS(*p, q.start); short > 0 {
			f.moved[q.epoch] = (short + 999) / 1000 * 1000
		}
	}
	p.WallUS += f.moved[q.epoch]
	return sp
}

// ensureChunk rotates the open chunk when the segment starting at wall from needs a new one (R-DV7), and creates
// one when none is open.
func (w *writer) ensureChunk(from int64) error {
	rec := w.rec
	if w.cw != nil && w.cwSegs > 0 {
		span := chunkSpan(rec.env.tuning).Microseconds()
		if from-w.cwFirst >= span || w.cw.datLen >= chunkBytes(rec.limits(), rec.env.tuning) {
			if err := w.closeChunk(); err != nil {
				return err
			}
		}
	}
	if w.cw != nil {
		return nil
	}
	err := w.recoverFailed()
	if err == nil {
		err = w.ensureDir()
	}
	var cw *chunkWriter
	if err == nil {
		cw, err = createChunk(rec.dir, w.cnt.Seq, w.fs)
	}
	if err != nil {
		w.broken, w.lastFail = true, rec.env.now()
		return err
	}
	w.cw, w.cwFirst, w.cwSegs = cw, from, 0
	w.live = &liveIndex{
		c:     chunk{id: w.cnt.Seq, periods: map[uint32]periodRec{}, tracks: map[mapRef]trackRec{}},
		parts: map[partKey]span{},
	}
	return nil
}

// ensureTrack writes a period's record and a track's record and init into the open chunk unless it holds them.
func (w *writer) ensureTrack(p periodRec, k trackRec, init []byte) error {
	if err := w.cw.period(p); err != nil {
		return err
	}
	if w.cw.has(mapRef{k.Period, k.Track}) {
		return nil
	}
	_, err := w.cw.track(k, init)
	return err
}

// gapMaps names, for every rendition the recording has had and that has no part in s, its latest map, and makes
// the chunk hold that map's period, track and init (R-DV12). A map whose init can no longer be read is left out.
func (w *writer) gapMaps(s *segRec) error {
	has := make(map[string]bool, len(s.Parts))
	for _, p := range s.Parts {
		if p.R != "" {
			has[p.R] = true
		}
	}
	for _, r := range slices.Sorted(maps.Keys(w.cnt.Maps)) {
		if has[r] {
			continue
		}
		m := w.cnt.Maps[r]
		if !w.cw.has(m) {
			ref, ok := w.mapInit(r, m)
			if !ok {
				continue
			}
			if err := w.ensureTrack(ref.p, ref.k, ref.init); err != nil {
				return err
			}
		}
		if s.Gaps == nil {
			s.Gaps = map[string]mapRef{}
		}
		s.Gaps[r] = m
	}
	return nil
}

// mapInit returns a rendition's latest map with its init: from memory when the writer wrote it in this process,
// else read from the newest chunk that holds it.
func (w *writer) mapInit(r string, m mapRef) (initRef, bool) {
	if ref, ok := w.maps[r]; ok && ref.m == m {
		return ref, true
	}
	id, k, p, ok := w.rec.findInit(nil, m)
	if !ok {
		return initRef{}, false
	}
	f, err := w.fs.OpenFile(filepath.Join(w.rec.dir, chunkName(id, "dat")), os.O_RDONLY|oNoFollow, 0)
	if err != nil {
		return initRef{}, false
	}
	defer func() { _ = f.Close() }() // read only
	// A sealed index is loaded without its .dat's size: a span it names is checked here, before anything is
	// allocated, so a crafted init length cannot take the writer down (the final review's Minor 2).
	if size, err := fileSize(f); err != nil || !spanIn(k.Init, size) {
		return initRef{}, false
	}
	b := make([]byte, k.Init.Len)
	if n, _ := f.ReadAt(b, k.Init.Off); n < len(b) || crc32.ChecksumIEEE(b) != k.Init.CRC {
		return initRef{}, false
	}
	ref := initRef{m: m, p: p, k: k, init: b}
	w.maps[r] = ref
	return ref, true
}

// published updates the counters after a segment was written and publishes it to the index.
func (w *writer) published(f *Feed, q *qSeg, p periodRec, s segRec, from, to int64) {
	rec := w.rec
	extinf := extinfMS(media.ToDuration(s.Dur))
	for i, part := range s.Parts {
		qp := q.parts[i]
		w.cnt.N[part.Track] = part.N + 1
		extinf = max(extinf, extinfMS(partDuration(part.Dur, qp.k.Scale)))
		if part.R != "" {
			m := mapRef{p.ID, part.Track}
			w.cnt.Maps[part.R] = m
			if ref, ok := w.maps[part.R]; !ok || ref.m != m {
				k := w.cw.ix.c.tracks[m]
				w.maps[part.R] = initRef{m: m, p: p, k: k, init: qp.init}
			}
		}
	}
	w.cnt.Seq++
	w.cnt.DSeq += b2u(s.Disc)
	w.dirty = true
	if w.cwSegs == 0 {
		w.cwFirst = from
	}
	w.cwSegs++
	lag := time.Duration(0)
	if w.wrote && from-w.lastEnd <= gapUS { // contiguous media: what arrived late is the arrival, not the media
		lag = min(q.arrived.Sub(time.UnixMicro(w.lastSeg)), maxArrivalLag)
	}
	w.lastEnd = max(w.lastEnd, to)
	if !w.hasWall {
		w.lastEnd = to
	}
	w.lastSeg, w.hasWall, w.wrote = to, true, true
	w.dropRun = false

	lv := w.live
	rec.mu.Lock()
	fresh := len(rec.chunks) == 0
	lv.c.segs = append(lv.c.segs, s)
	maps.Copy(lv.c.periods, w.cw.ix.c.periods)
	maps.Copy(lv.c.tracks, w.cw.ix.c.tracks)
	for _, part := range s.Parts {
		lv.parts[partKey{part.Track, part.N}] = part.Data
	}
	if len(lv.c.segs) == 1 {
		lv.fromUS, lv.toUS = from, to
	}
	lv.toUS = max(lv.toUS, to)
	lv.ranges = addRange(lv.ranges, from, to)
	lv.bytes = w.cw.size()
	lv.extinfMS = max(lv.extinfMS, extinf)
	if len(lv.c.segs) == 1 {
		chunks := append(slices.Clone(rec.chunks), chunkEntry{id: lv.c.id, live: lv})
		rec.setChunksLocked(chunks)
	}
	rec.next = w.cnt.Seq
	if !rec.floorWall && s.Seq >= rec.floor {
		rec.floorUS, rec.floorWall = from, true // the floor's segment, indexed after the floor moved to it
	}
	if fresh {
		rec.newestUS = to
	}
	rec.newestUS = max(rec.newestUS, to)
	rec.extinfMS = max(rec.extinfMS, extinf)
	rec.maxLag = max(rec.maxLag, lag)
	if rec.ast == 0 {
		rec.ast = from
	}
	f.recorded, f.wDrop = true, false
	f.seenGen = max(f.seenGen, q.gen)
	rec.mu.Unlock()
	if !w.metaDone {
		w.writeMeta()
	}
}

// state returns the counters for state.json and a seal's summary.
func (w *writer) state() counters {
	c := w.cnt
	c.N, c.Maps = maps.Clone(w.cnt.N), maps.Clone(w.cnt.Maps)
	return c
}

// writeState writes state.json, best effort (R-DV7).
func (w *writer) writeState() {
	b, err := json.Marshal(w.state())
	if err == nil {
		err = w.writeFile(stateFile, b)
	}
	if err != nil {
		if !w.stateWarn { // logged once per run of failures: a witness asks for it at every sweep
			w.rec.env.log.Warn("dvr: state not written", "stream", w.rec.name, "error", err.Error())
			w.stateWarn = true
		}
		return
	}
	w.dirty, w.stateWarn = false, false
	w.rec.mu.Lock()
	w.rec.stateSeq, w.rec.stateHas = w.cnt.Seq, true
	w.rec.mu.Unlock()
}

// writeFile writes one of the recording's small files atomically, creating the directory first.
func (w *writer) writeFile(name string, b []byte) error {
	if err := w.ensureDir(); err != nil {
		return err
	}
	return writeAtomic(w.rec.dir, name, b, w.fs)
}

// ensureDir creates the recording's directory when it is absent. The first time in a writer it also refuses a
// directory that is a symbolic link (noLink) and syncs dvr.dir, so a directory just created survives a power cut
// with the chunk created in it (the final review's I-3).
func (w *writer) ensureDir() error {
	if err := w.fs.MkdirAll(w.rec.dir, dirMode); err != nil {
		return fmt.Errorf("dvr: write: %w", noPath(err))
	}
	if !w.dirSynced {
		if err := noLink(w.fs, w.rec.dir); err != nil {
			return fmt.Errorf("dvr: write: %w", err)
		}
		if err := w.fs.SyncDir(filepath.Dir(w.rec.dir)); err != nil {
			return fmt.Errorf("dvr: write: %w", noPath(err))
		}
		w.dirSynced = true
	}
	return nil
}

// writeMeta writes meta.json once, with the recording's AST.
func (w *writer) writeMeta() {
	w.rec.mu.Lock()
	ast := w.rec.ast
	w.rec.mu.Unlock()
	b, _ := json.Marshal(metaJSON{V: 1, ASTUS: ast}) // two ints always marshal
	if err := w.writeFile(metaFile, b); err != nil {
		if !w.metaWarn { // tried again at every segment: logged once
			w.rec.env.log.Warn("dvr: meta not written", "stream", w.rec.name, "error", err.Error())
			w.metaWarn = true
		}
		return
	}
	w.metaDone = true
}

// writeLimits rewrites limits.json when the limits differ from what it holds (R-DV6).
func (w *writer) writeLimits() {
	rec := w.rec
	rec.mu.Lock()
	l, same := rec.lim, rec.limOnDisk && rec.limWritten == rec.lim
	rec.mu.Unlock()
	if same {
		return
	}
	if err := w.writeFile(limitsFile, encodeLimits(l)); err != nil {
		rec.env.log.Warn("dvr: limits not written", "stream", rec.name, "error", err.Error())
		return
	}
	rec.mu.Lock()
	rec.limWritten, rec.limOnDisk = l, true
	rec.mu.Unlock()
}

// tick syncs the open chunk on its phase (R-DV8) and seals it when no feed is attached.
func (w *writer) tick() {
	rec := w.rec
	if w.cw == nil {
		return
	}
	rec.mu.Lock()
	attached := rec.attached > 0
	rec.mu.Unlock()
	if !attached {
		_ = w.closeChunk() // a failure is the recording's last error, and the chunk awaits its recovery
		return
	}
	now := rec.env.now()
	if now.Before(w.nextSync) {
		return
	}
	for !now.Before(w.nextSync) {
		w.nextSync = w.nextSync.Add(syncEvery)
	}
	if err := w.cw.sync(); err != nil {
		w.abandon(err)
	}
}

// closeChunk seals the open chunk and writes state.json; a chunk without a segment is deleted. A seal that fails
// abandons the chunk, as a write that fails does.
func (w *writer) closeChunk() error {
	rec := w.rec
	cw := w.cw
	if w.cwSegs == 0 {
		cw.abandon()
		if removeChunk(rec.dir, cw.ix.c.id, w.fs) != nil {
			w.failed, w.failedID = true, cw.ix.c.id // deleted by its recovery before the next chunk
		}
		w.cw, w.live = nil, nil
		return nil
	}
	sum, err := cw.seal(w.state())
	if err != nil {
		w.abandon(err)
		return err
	}
	w.cw, w.live, w.cwSegs = nil, nil, 0
	rec.loads.put(sum.First, newLoaded(&cw.ix.c))
	rec.mu.Lock()
	chunks := slices.Clone(rec.chunks)
	for i := range chunks {
		if chunks[i].id == sum.First {
			chunks[i] = chunkEntry{id: sum.First, sum: sum}
		}
	}
	rec.chunks = chunks
	rec.mu.Unlock()
	w.writeState()
	return nil
}

// recoverFailed recovers and seals the chunk a write failure abandoned (R-DV9), with no skip of any number: the
// writer knows every number it handed out (R-DV8).
func (w *writer) recoverFailed() error {
	if !w.failed {
		return nil
	}
	rec := w.rec
	sum, ok, cut, err := recoverChunk(rec.dir, w.failedID, w.fs)
	if err != nil {
		return err
	}
	w.failed = false
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if cut {
		rec.recoveries++
	}
	chunks := slices.Clone(rec.chunks)
	for i := range chunks {
		if chunks[i].id != w.failedID {
			continue
		}
		if ok {
			chunks[i] = chunkEntry{id: w.failedID, sum: sum}
		} else {
			chunks = slices.Delete(chunks, i, i+1)
		}
		break
	}
	rec.setChunksLocked(chunks)
	return nil
}

// shutdown seals the open chunk and writes state.json when it moved.
func (w *writer) shutdown() {
	if !w.ok {
		return
	}
	if w.cw != nil {
		_ = w.closeChunk() // as tick: the next open recovers what a failed seal left
	}
	if w.dirty {
		w.writeState()
	}
}

// open is R-DV22's open of a recording, on the writer's goroutine: nothing on disk changes before every version is
// known to be this build's; then *.tmp go, every chunk without a summary is recovered, and the summaries,
// meta.json, limits.json and state.json are read.
func (w *writer) open() {
	rec := w.rec
	err := w.doOpen()
	rec.mu.Lock()
	rec.openErr = err
	shown := rec.shownFailed
	if err != nil {
		rec.lastErr, rec.lastErrAt = err.Error(), rec.env.now()
		rec.shownFailed = true
	}
	rec.mu.Unlock()
	if err != nil && (!shown || !errors.Is(err, errNewer)) {
		rec.env.log.Warn("dvr: the recording could not be opened", "stream", rec.name, "error", err.Error())
	}
}

// opening is what doOpen reads before it publishes.
type opening struct {
	ids     []uint64
	files   map[uint64]map[string]bool
	sums    map[uint64]summary
	listed  []chunkEntry
	crashed bool
}

func (w *writer) doOpen() error {
	rec := w.rec
	if errors.Is(rec.openErr, errNewer) {
		return errNewer // R-DV7: left as it is
	}
	o := &opening{files: map[uint64]map[string]bool{}, sums: map[uint64]summary{}}
	if err := noLink(w.fs, rec.dir); err != nil {
		return fmt.Errorf("dvr: open: %w", err)
	}
	entries, err := w.fs.ReadDir(rec.dir)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("dvr: open: %w", noPath(err))
	}
	for _, e := range entries {
		if id, ext, ok := parseChunkName(e.Name()); ok && !e.IsDir() {
			if o.files[id] == nil {
				o.files[id] = map[string]bool{}
				o.ids = append(o.ids, id)
			}
			o.files[id][ext] = true
		}
	}
	slices.Sort(o.ids)
	// Read only, first: a newer build's files are never touched.
	for _, id := range o.ids {
		if o.files[id]["sum"] {
			s, err := readSummary(rec.dir, id, w.fs)
			switch {
			case errors.Is(err, errNewer):
				return errNewer
			case err == nil:
				o.sums[id] = s
				continue
			}
		}
		if err := peekNewer(rec.dir, id, w.fs); err != nil {
			return err
		}
	}
	meta, haveMeta, err := readSmall(w.fs, filepath.Join(rec.dir, metaFile))
	if err != nil {
		return fmt.Errorf("dvr: open: meta: %w", err)
	}
	var mj metaJSON
	if haveMeta && json.Unmarshal(meta, &mj) == nil && mj.V > 1 {
		return errNewer
	}
	limB, haveLim, err := readSmall(w.fs, filepath.Join(rec.dir, limitsFile))
	if err != nil {
		return fmt.Errorf("dvr: open: limits: %w", err)
	}
	stB, haveState, err := readSmall(w.fs, filepath.Join(rec.dir, stateFile))
	if err != nil {
		return fmt.Errorf("dvr: open: state: %w", err)
	}
	// Then the changes: temps, and the recovery of every chunk without a (readable) summary.
	if exists {
		if err := removeTemps(rec.dir, w.fs); err != nil {
			return fmt.Errorf("dvr: open: %w", err)
		}
	}
	if err := w.recoverAll(o); err != nil {
		return err
	}

	cnt := counters{N: map[int]uint64{}, Maps: map[string]mapRef{}}
	lastWall, hasWall := int64(0), false
	var orphans []retiredChunk
	for _, id := range o.ids {
		s, ok := o.sums[id]
		if !ok {
			continue
		}
		mergeCounters(&cnt, s.Next)
		lastWall, hasWall = max(lastWall, s.ToUS), true
		if o.files[id]["idx"] {
			o.listed = append(o.listed, chunkEntry{id: id, sum: s})
			continue
		}
		// A summary without its index: a witness (R-DV8), or a delete cut short. It gives counters only, and the
		// sweep removes what is left of it (R-DV14).
		gone := !o.files[id]["dat"]
		orphans = append(orphans, retiredChunk{id: id, sum: s, idxGone: true, datGone: gone, counted: gone})
	}
	stateSeq, stateHas := uint64(0), false
	if haveState {
		var c counters
		if json.Unmarshal(stB, &c) == nil {
			mergeCounters(&cnt, c)
			stateSeq, stateHas = c.Seq, true
		}
	}
	if o.crashed {
		for t := range cnt.N {
			cnt.N[t] += skipN
		}
		cnt.Period++
	}
	lim, limOK := Limits{RetentionHours: defaultRetentionHours}, false
	if haveLim {
		if l, ok := decodeLimits(limB); ok {
			lim, limOK = l, true
		}
	}
	ast := int64(0)
	if haveMeta && mj.V == 1 && mj.ASTUS != 0 {
		ast = mj.ASTUS
	} else if len(o.listed) > 0 {
		ast = o.listed[0].sum.FromUS // rebuilt from the oldest period on disk (R-DV7)
	}

	w.cnt = cnt
	w.cw, w.live, w.failed, w.broken = nil, nil, false, false
	w.maps = map[string]initRef{}
	w.hasWall, w.lastEnd, w.lastSeg, w.wrote = hasWall, lastWall, lastWall, false
	w.metaDone = haveMeta && ast == mj.ASTUS
	w.nextSync = rec.env.now().Add(rec.phase)
	w.ok = true

	rec.loads.drop()
	rec.mu.Lock()
	rec.floor, rec.floorUS, rec.floorWall = 0, 0, false
	rec.retired, rec.doomed = nil, orphans
	rec.stateSeq, rec.stateHas = stateSeq, stateHas
	rec.setChunksLocked(o.listed)
	rec.next = cnt.Seq
	rec.ast = ast
	rec.newestUS, rec.extinfMS, rec.maxLag = 0, 0, 0
	for _, e := range o.listed {
		rec.newestUS = max(rec.newestUS, e.sum.ToUS)
		rec.extinfMS = max(rec.extinfMS, e.sum.MaxExtinfMS)
	}
	if !rec.limSet {
		rec.lim = lim
	}
	rec.limWritten, rec.limOnDisk = lim, limOK
	needLimits := rec.limSet && (!limOK || lim != rec.lim)
	rec.mu.Unlock()
	if needLimits {
		w.writeLimits()
	}
	if !w.metaDone && ast != 0 {
		w.writeMeta()
	}
	return nil
}

// recoverAll recovers every chunk without a readable summary (R-DV8), removing an unreadable summary first.
func (w *writer) recoverAll(o *opening) error {
	rec := w.rec
	for _, id := range o.ids {
		if _, ok := o.sums[id]; ok {
			continue
		}
		o.crashed = true
		if o.files[id]["sum"] {
			if err := removeIfExists(w.fs, filepath.Join(rec.dir, chunkName(id, "sum"))); err != nil {
				return fmt.Errorf("dvr: open: %w", err)
			}
		}
		sum, ok, cut, err := recoverChunk(rec.dir, id, w.fs)
		if err != nil {
			return fmt.Errorf("dvr: open: %w", err)
		}
		if cut {
			rec.mu.Lock()
			rec.recoveries++
			rec.mu.Unlock()
		}
		if ok {
			o.sums[id] = sum
			o.files[id]["sum"] = true
		} else {
			o.files[id] = map[string]bool{}
		}
	}
	return nil
}

// noLink refuses a recording directory that is a symbolic link, where the platform can tell (oNoFollow): Open lists
// none, and a Recorder for a configured stream of that name must not write through one (the final review's Minor 3).
// A directory that does not exist is no error.
func noLink(fsys fileOps, dir string) error {
	d, err := fsys.OpenFile(dir, os.O_RDONLY|oNoFollow, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return noPath(err)
	}
	_ = d.Close() // read only
	return nil
}
