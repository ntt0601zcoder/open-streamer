package dvr

import (
	"path/filepath"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// maxRangeGrace caps what a served range adds to the grace (R-DV14, RFC 8216 §6.2.2).
const maxRangeGrace = 15 * time.Minute

// retiredChunk is a sealed chunk wholly below the floor: kept on disk for its grace, then deleted (R-DV14).
type retiredChunk struct {
	id      uint64
	sum     summary
	at      time.Time // when the floor moved past it
	idxGone bool
	datGone bool
	sumGone bool
	keepSum bool // its .sum is the counters' witness (R-DV8): no state.json at or above it, and no newer summary
	counted bool // its bytes are in deleted
	warned  bool // a failed remove was logged
}

// done reports whether nothing of the chunk is left to remove.
func (r *retiredChunk) done() bool { return r.idxGone && r.datGone && (r.sumGone || r.keepSum) }

// served notes a playlist or MPD served over span: a rolling one, or a resolved range (R-DV14's grace).
func (rec *recording) served(span time.Duration, rolling bool) {
	rec.mu.Lock()
	defer rec.mu.Unlock()
	if rolling {
		rec.rollMax = max(rec.rollMax, span)
	} else {
		rec.rangeMax = max(rec.rangeMax, span)
	}
}

// graceLocked is R-DV14's grace: with nothing served, none; else one target duration plus the larger of the longest
// rolling span served and the longest range span served, the latter capped at 15 minutes.
func (rec *recording) graceLocked() time.Duration {
	if rec.rollMax <= 0 && rec.rangeMax <= 0 {
		return 0
	}
	target := max(media.ToDuration(rec.target), time.Duration(rec.td)*time.Second)
	return target + max(rec.rollMax, min(rec.rangeMax, maxRangeGrace))
}

// ageBoundary is the chunk the age floor falls inside: a sealed chunk's id, or a copy of the live chunk's segments.
type ageBoundary struct {
	id      uint64
	segs    []segRec
	periods map[uint32]periodRec
	live    bool
}

// sweep is R-DV14's retention, once, as of now, by the recording's own limits (R-DV6). It moves the floor past
// every segment whose wall end is before now − RetentionHours, then past the oldest whole sealed chunks while the
// bytes at or above it exceed MaxBytes; it retires every sealed chunk wholly below the floor, and deletes those whose
// grace has passed. A delete writes nothing: it removes .idx, then .dat, then .sum, so a delete cut short never
// leaves a chunk that the open would take for a crashed one; the newest summary stays as the counters' witness until
// a state.json at or above it, or a newer summary, exists. empty reports that nothing of the recording is left on
// disk. A recording that is not open is not swept.
func (rec *recording) sweep(now time.Time) (empty bool) {
	rec.sweepMu.Lock()
	defer rec.sweepMu.Unlock()
	rec.mu.Lock()
	if rec.openErr != nil {
		rec.mu.Unlock()
		return false
	}
	cutoff := now.Add(-time.Duration(rec.lim.RetentionHours) * time.Hour).UnixMicro()
	ageFloor, b, inside := rec.ageBoundaryLocked(cutoff)
	rec.mu.Unlock()

	wall, wallOK := int64(0), false
	if inside {
		ageFloor, wall, wallOK = rec.ageInside(b, ageFloor, cutoff)
	}

	rec.mu.Lock()
	seal := rec.moveFloorLocked(ageFloor, wall, wallOK, now)
	due := rec.dueLocked(now)
	rec.mu.Unlock()

	for i := range due {
		rec.remove(&due[i])
	}

	rec.mu.Lock()
	state := false
	for _, d := range due {
		for i := range rec.doomed {
			if rec.doomed[i].id == d.id {
				rec.doomed[i] = d
			}
		}
	}
	kept := rec.doomed[:0]
	for _, d := range rec.doomed {
		if d.idxGone && d.datGone && !d.counted {
			d.counted = true
			rec.deleted += uint64(max(d.sum.Bytes, 0))
		}
		state = state || d.keepSum
		if !d.done() || d.keepSum {
			kept = append(kept, d)
		}
	}
	clear(rec.doomed[len(kept):])
	rec.doomed = kept
	empty = len(rec.chunks) == 0 && len(rec.retired) == 0 && len(rec.doomed) == 0
	rec.mu.Unlock()

	if seal {
		rec.ask(reqSeal)
	}
	if state {
		rec.ask(reqState) // the witness goes once state.json is at or above it
	}
	return empty
}

// ageBoundaryLocked returns the floor the summaries alone give for cutoff: past every chunk whose wall end is before
// it. inside is set when the floor falls inside the next chunk, which b describes.
func (rec *recording) ageBoundaryLocked(cutoff int64) (floor uint64, b ageBoundary, inside bool) {
	floor = rec.floorLocked()
	for i := range rec.chunks {
		e := &rec.chunks[i]
		switch {
		case e.last() < floor:
			continue
		case e.toUS() < cutoff:
			floor = e.last() + 1
			continue
		case e.fromUS() >= cutoff:
			return floor, ageBoundary{}, false
		}
		b = ageBoundary{id: e.id, live: e.live != nil}
		if e.live != nil {
			b.segs = e.live.c.segs[max(floor, e.id)-e.id:]
			b.periods = make(map[uint32]periodRec, len(e.live.c.periods))
			for k, v := range e.live.c.periods {
				b.periods[k] = v
			}
		}
		return floor, b, true
	}
	return floor, ageBoundary{}, false
}

// ageInside moves floor past the segments of b whose wall end is before cutoff, reading a sealed chunk's index (from
// the cache, or the disk) outside mu. It returns the floor and its segment's wall start; wallOK false when the index
// could not be read (the floor then stays at the chunk's start).
func (rec *recording) ageInside(b ageBoundary, floor uint64, cutoff int64) (uint64, int64, bool) {
	segs, periods := b.segs, b.periods
	if !b.live {
		lc, err := rec.loads.get(b.id, rec.loadChunk)
		if err != nil {
			return floor, 0, false
		}
		segs, periods = lc.c.segs, lc.c.periods
	}
	for _, s := range segs {
		if s.Seq < floor {
			continue
		}
		p := periods[s.Period]
		if wallUS(p, s.End) < cutoff {
			floor = s.Seq + 1
			continue
		}
		return s.Seq, wallUS(p, s.Start), true
	}
	return floor, 0, false
}

// moveFloorLocked raises the floor to the age floor, then by size, counts what it moved past, and retires every
// sealed chunk wholly below it. It reports whether a live chunk lies wholly below the floor (the writer is asked to
// seal or recover it).
func (rec *recording) moveFloorLocked(ageFloor uint64, wall int64, wallOK bool, now time.Time) (seal bool) {
	old := rec.floorLocked()
	nf := max(old, min(ageFloor, rec.next))
	rec.retiredAge += rec.countLocked(old, nf)
	if maxB := rec.lim.MaxBytes; maxB > 0 {
		var total int64
		for i := range rec.chunks {
			if rec.chunks[i].last() >= nf {
				total += rec.chunks[i].bytes()
			}
		}
		for i := range rec.chunks {
			e := &rec.chunks[i]
			if e.last() < nf {
				continue
			}
			if total <= maxB || e.live != nil {
				break // the open chunk is never retired
			}
			rec.retiredSize += rec.countLocked(nf, e.last()+1)
			nf, total = e.last()+1, total-e.bytes()
		}
	}
	moved := nf != old
	if moved {
		rec.floor = nf
		switch e, ok := rec.findLocked(nf); {
		case nf >= rec.next:
			rec.floorWall = false // set by the writer when the floor's segment is indexed
		case wallOK && nf == ageFloor:
			rec.floorUS, rec.floorWall = wall, true
		case ok && e.id == nf:
			rec.floorUS, rec.floorWall = e.fromUS(), true
		default:
			rec.floorWall = false // in a hole a recovery cut: the next listed chunk starts the listing
		}
	}
	keep := make([]chunkEntry, 0, len(rec.chunks))
	for _, e := range rec.chunks {
		switch {
		case e.last() >= nf:
			keep = append(keep, e)
		case e.live != nil:
			keep, seal = append(keep, e), true
		default:
			rec.retired = append(rec.retired, retiredChunk{id: e.id, sum: e.sum, at: now})
		}
	}
	if moved || len(keep) != len(rec.chunks) {
		rec.chunks = keep
		rec.cuts++
	}
	return seal
}

// countLocked counts the listed segments from seq from to seq to, to excluded.
func (rec *recording) countLocked(from, to uint64) uint64 {
	n := uint64(0)
	for i := range rec.chunks {
		e := &rec.chunks[i]
		lo, hi := max(from, e.id), min(to, e.last()+1)
		if hi > lo {
			n += hi - lo
		}
	}
	return n
}

// dueLocked moves every retired chunk whose grace has passed to the doomed, decides which summary is the witness,
// and returns a copy of the doomed for remove.
func (rec *recording) dueLocked(now time.Time) []retiredChunk {
	grace := rec.graceLocked()
	kept := rec.retired[:0]
	for _, r := range rec.retired {
		if age := now.Sub(r.at); age >= 0 && age >= grace {
			rec.doomed = append(rec.doomed, r)
			rec.loads.evict(r.id)
			continue
		}
		kept = append(kept, r)
	}
	clear(rec.retired[len(kept):])
	rec.retired = kept

	// The newest summary on disk outside the doomed: a listed sealed chunk's or a retired one's.
	newest, has := uint64(0), false
	for i := range rec.chunks {
		if rec.chunks[i].live == nil {
			newest, has = max(newest, rec.chunks[i].id), true
		}
	}
	for _, r := range rec.retired {
		newest, has = max(newest, r.id), true
	}
	witness, hasW := uint64(0), false
	for _, d := range rec.doomed {
		if !d.sumGone && (!has || d.id > newest) && (!hasW || d.id > witness) {
			witness, hasW = d.id, true
		}
	}
	for i := range rec.doomed {
		d := &rec.doomed[i]
		d.keepSum = hasW && d.id == witness && (!rec.stateHas || rec.stateSeq < d.sum.Next.Seq)
	}
	return append([]retiredChunk(nil), rec.doomed...)
}

// remove deletes what is left of a doomed chunk, in R-DV14's order, writing nothing. A file that cannot be removed is
// logged once per chunk and tried again at the next sweep.
func (rec *recording) remove(d *retiredChunk) {
	var failed error
	try := func(ext string, gone *bool) {
		if *gone || failed != nil {
			return
		}
		if err := removeIfExists(rec.fs, filepath.Join(rec.dir, chunkName(d.id, ext))); err != nil {
			failed = err
			return
		}
		*gone = true
	}
	try("idx", &d.idxGone)
	try("dat", &d.datGone)
	if !d.keepSum {
		try("sum", &d.sumGone)
	}
	if failed != nil && !d.warned {
		d.warned = true
		rec.env.log.Warn("dvr: a retired chunk could not be deleted; it is tried again at the next sweep",
			"stream", rec.name, "chunk", d.id, "error", failed.Error())
	}
}
