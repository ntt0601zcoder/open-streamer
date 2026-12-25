package fmp4

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"slices"

	"github.com/Eyevinn/mp4ff/mp4"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// FileOptions tune OpenFile.
type FileOptions struct {
	// Cache, when not nil, is shared with earlier opens of the same input, so
	// a pass with the same parameters hands out the same Config pointers;
	// nil: the File's own.
	Cache *media.ConfigCache
	// IdleSteps, when above 0, bounds the work of one Next that finds no
	// frame: after that many steps in a row queued none (a sample its
	// demuxer drops or an empty one, a fragment whose samples it drops),
	// Next returns ErrIdle, and the call after it goes on where it
	// stopped. A caller that bounds its rate then sees that work too.
	IdleSteps int
	// AV1 reads av01 tracks, as DemuxOptions.AV1. Off, an av01 track is
	// skipped with the reason "av1 is not an input codec"; the MP4 file
	// input leaves it off, and only tests turn it on.
	AV1 bool
}

// ErrIdle is returned by Next, with FileOptions.IdleSteps set, when that
// many steps in a row queued no frame. It ends nothing.
var ErrIdle = errors.New("fmp4: file: no frame in the steps allowed")

// FileStats counts what a File dropped or ignored.
type FileStats struct {
	DemuxStats
	EditsIgnored uint64 // edits after the first non-empty one, over the kept tracks
	// FragmentOrderOverflow counts the frames of a fragmented file returned
	// in arrival order, not DTS order, because the fragments did not
	// interleave within the bound (maxHeldFragments, MaxFragmentBytes).
	FragmentOrderOverflow uint64
}

// maxHeldFragments bounds the fragments whose frames one track may hold
// while the File waits for the other tracks' frames to order them. The
// bound is checked before a fragment is read, so a track may hold the frames
// of one fragment more at its peak (3), before the next frame is returned.
const maxHeldFragments = 2

// File reads the frames of a progressive or fragmented MP4, MOV or M4V file
// (R-V9). Not safe for concurrent use.
//
// The tracks are those a Demuxer keeps (H.264, H.265, AAC, and AV1 with
// FileOptions.AV1), by the same code; Frame.Track is the track's position
// among them. Timestamps are 90 kHz: a sample's decode time from stts, rescaled as one value, PTS adding
// ctts (signed in version 1), the first non-empty edit's media time
// subtracted from both and the leading empty edits' duration added, so the
// tracks keep their offsets; DTS moves down by the most negative composition
// offset of the track. Per track DTS never decreases.
//
// Frames come in DTS order over the tracks, ties in track order. A
// fragmented file's samples in its moov come first, then its fragments,
// whose frames are ordered across consecutive fragments as long as no track
// holds the frames of more than maxHeldFragments fragments and all held
// frames stay within MaxFragmentBytes; past that bound frames come in
// arrival order (FileStats.FragmentOrderOverflow).
type File struct {
	r     io.ReaderAt
	idle  int // FileOptions.IdleSteps
	size  int64
	win   boxWindow
	d     *Demuxer
	off   []int64   // per track, the leading empty edits in 90 kHz ticks
	cur   []*cursor // the tracks with samples in the moov
	frag  bool      // fragmented: fragments are read from pos
	pos   int64
	last  []int64 // per track, the DTS of the last frame read
	seen  []bool  // per track, a frame was read
	queue []media.Frame
	err   error // sticky: io.EOF or the error that ended the file
	stats FileStats

	moovDone bool          // the samples in the moov are read
	held     [][]heldFrame // fragmented: per track, frames read and not returned
	holds    []int         // per track, the fragments those frames come from
	heldN    int           // bytes of the held frames
	seq      int64         // fragments read
	fragEnd  bool          // no fragment is left to read
	fragErr  error         // the error that ended the fragments, returned after the held frames
}

// heldFrame is a frame of a fragment, held to be ordered.
type heldFrame struct {
	fr  media.Frame
	seq int64 // the fragment it came from
	n   int   // its bytes
}

// OpenFile reads the movie box of a file of size bytes and prepares its
// tracks. A track that cannot be read is skipped with a reason (Skipped);
// a file without a track to read is an error, which lists the first
// maxReasons reasons, as is a movie box with more than maxTraks tracks and
// a fragmented file with no sample in its moov and no fragment. Only the
// movie box and box headers are read here: samples are read one by one by
// Next.
func OpenFile(r io.ReaderAt, size int64, opt FileOptions) (*File, error) {
	f, err := openFile(r, size, opt)
	if err != nil {
		return nil, fmt.Errorf("fmp4: file: %w", err)
	}
	return f, nil
}

func openFile(r io.ReaderAt, size int64, opt FileOptions) (*File, error) {
	if size < 0 {
		return nil, fmt.Errorf("negative size %d", size)
	}
	f := &File{r: r, idle: opt.IdleSteps, size: size, win: boxWindow{r: r, size: size}, d: emptyDemuxer(opt.Cache, DemuxOptions{AV1: opt.AV1})}
	mb, err := f.win.findMoov()
	if err != nil {
		return nil, err
	}
	m := make([]byte, mb.end-mb.start)
	if err := readFull(r, m, mb.start); err != nil {
		return nil, fmt.Errorf("moov: %w", err)
	}
	info, err := scanMoov(m, int(mb.body-mb.start))
	if err != nil {
		return nil, err
	}
	f.frag, f.pos = info.mvex != nil, mb.end
	if info.mvex != nil {
		box, err := decodeBox(m, *info.mvex)
		if err != nil {
			return nil, err
		}
		mvex, ok := box.(*mp4.MvexBox)
		if !ok {
			return nil, errors.New("mvex did not decode as a movie extends box")
		}
		for _, trex := range mvex.Trexs {
			f.d.trex[trex.TrackID] = trex
		}
	}
	for i := range info.traks {
		if reason := f.addTrak(m, &info.traks[i], info.timescale); reason != "" {
			f.d.skipped = append(f.d.skipped, reason)
		}
	}
	if len(f.d.tracks) == 0 {
		return nil, fmt.Errorf("no supported track (%s)", reasonList(f.d.skipped))
	}
	n := len(f.d.tracks)
	f.last, f.seen = make([]int64, n), make([]bool, n)
	f.held, f.holds = make([][]heldFrame, n), make([]int, n)
	if f.frag && len(f.cur) == 0 {
		if _, ok, err := f.win.findMoof(f.pos); err != nil || !ok {
			if err == nil {
				err = errors.New("fragmented file without a sample in its moov or a moof")
			}
			return nil, err
		}
	}
	return f, nil
}

// addTrak decodes one trak and keeps it, or returns why it is skipped. Every
// check comes before Demuxer.addTrack, so a refused track takes no track
// index and no cache slot.
func (f *File) addTrak(m []byte, ti *trakInfo, timescale uint32) string {
	if ti.reason != "" {
		return ti.reason
	}
	box, err := decodeBox(m, ti.ref)
	if isDepthError(err) {
		return ti.name() + ": " + err.Error()
	}
	if err != nil {
		return ti.name() + ": mp4ff: " + err.Error()
	}
	trak, ok := box.(*mp4.TrakBox)
	if !ok {
		return ti.name() + ": mp4ff: trak did not decode as a track box"
	}
	var tab *sampleTable
	if stbl := stblOf(trak); stbl != nil {
		if stbl.Stsd != nil && len(stbl.Stsd.Children) > 1 {
			return fmt.Sprintf("%s: %d sample descriptions, want one", ti.name(), len(stbl.Stsd.Children))
		}
		// A fragmented file may hold its first samples in the moov.
		if !f.frag || (stbl.Stsz != nil && stbl.Stsz.SampleNumber > 0) {
			var reason string
			if tab, reason = checkTable(stbl); reason != "" {
				return ti.name() + ": " + reason
			}
		}
	}
	ed, ok := trackEdits(trak.Edts)
	if !ok {
		return ti.name() + ": edit list duration out of range"
	}
	var off int64
	if ed.empty > 0 {
		if timescale == 0 {
			return ti.name() + ": empty edit without a movie timescale"
		}
		if off, err = rescale(int64(ed.empty), timescale); err != nil || off > maxMediaTime {
			return ti.name() + ": edit list duration out of range"
		}
	}
	if reason := f.d.addTrack(trak); reason != "" {
		return reason
	}
	t := f.d.tracks[len(f.d.tracks)-1]
	f.off = append(f.off, off)
	f.stats.EditsIgnored += ed.ignored
	if tab != nil {
		f.cur = append(f.cur, newCursor(t, tab, off))
		// The fragments continue the moov's samples: their decode time
		// and composition shift.
		t.next, t.shift, t.shiftSet = tab.duration, tab.shift, true
	}
	return ""
}

// stblOf returns the sample table box of a trak, nil when a level is
// missing (addTrack then refuses the track).
func stblOf(trak *mp4.TrakBox) *mp4.StblBox {
	if trak.Mdia == nil || trak.Mdia.Minf == nil {
		return nil
	}
	return trak.Mdia.Minf.Stbl
}

// sampleTable holds the checked sample tables of a progressive track.
type sampleTable struct {
	stts     *mp4.SttsBox
	ctts     *mp4.CttsBox // nil: every composition offset is 0
	stsc     []mp4.StscEntry
	stco     []uint32 // or co64
	co64     []uint64
	stsz     *mp4.StszBox
	n        uint32 // samples
	chunks   uint32
	duration uint64 // of all samples, track timescale
	shift    int64  // the most negative composition offset, negated; 0 when none is negative
}

// checkTable checks a progressive track's sample tables before the track is
// kept: one size per sample of at most MaxSampleBytes, stts and stsz counting
// the same samples, stsc runs that cover the chunk offsets and give the same
// count, and decode times in range. It returns why the track is skipped, or
// "".
func checkTable(stbl *mp4.StblBox) (*sampleTable, string) {
	if stbl.Stsz == nil {
		for _, c := range stbl.Children {
			if c.Type() == "stz2" {
				return nil, "compact sample sizes (stz2) are not supported"
			}
		}
		return nil, "no sample size table (stsz)"
	}
	if stbl.Stts == nil || stbl.Stsc == nil || (stbl.Stco == nil && stbl.Co64 == nil) {
		return nil, "incomplete sample table"
	}
	tab := &sampleTable{stts: stbl.Stts, ctts: stbl.Ctts, stsc: stbl.Stsc.Entries, stsz: stbl.Stsz, n: stbl.Stsz.SampleNumber}
	if stbl.Stco != nil {
		tab.stco = stbl.Stco.ChunkOffset
		tab.chunks = uint32(len(tab.stco))
	} else {
		tab.co64 = stbl.Co64.ChunkOffset
		tab.chunks = uint32(len(tab.co64))
	}
	if tab.n == 0 {
		return nil, "no samples"
	}
	var timed, total uint64
	for i, c := range tab.stts.SampleCount {
		timed += uint64(c)
		hi, lo := bits.Mul64(uint64(c), uint64(tab.stts.SampleTimeDelta[i]))
		var carry uint64
		total, carry = bits.Add64(total, lo, 0)
		if hi != 0 || carry != 0 || total > maxMediaTime {
			return nil, "decode times out of range"
		}
	}
	tab.duration = total
	if timed != uint64(tab.n) {
		return nil, fmt.Sprintf("stts times %d samples, stsz sizes %d", timed, tab.n)
	}
	if s := tab.stsz.SampleUniformSize; s > MaxSampleBytes {
		return nil, fmt.Sprintf("sample 1 is %d bytes, want at most %d", s, MaxSampleBytes)
	}
	for i, s := range tab.stsz.SampleSize {
		if s > MaxSampleBytes {
			return nil, fmt.Sprintf("sample %d is %d bytes, want at most %d", i+1, s, MaxSampleBytes)
		}
	}
	if reason := checkChunks(tab); reason != "" {
		return nil, reason
	}
	if tab.ctts != nil {
		for i, o := range tab.ctts.SampleOffset {
			if tab.ctts.Version != 0 && tab.ctts.EndSampleNr[i+1] > tab.ctts.EndSampleNr[i] {
				tab.shift = max(tab.shift, -int64(o))
			}
		}
	}
	return tab, ""
}

// checkChunks checks that the stsc runs start at chunk 1, grow, stay within
// the chunk offsets, and give stsz's sample count.
func checkChunks(tab *sampleTable) string {
	if len(tab.stsc) == 0 || tab.chunks == 0 {
		return fmt.Sprintf("%d stsc runs over %d chunks", len(tab.stsc), tab.chunks)
	}
	var total uint64
	for i, e := range tab.stsc {
		end := tab.chunks + 1
		if i+1 < len(tab.stsc) {
			end = tab.stsc[i+1].FirstChunk
		}
		switch {
		case i == 0 && e.FirstChunk != 1:
			return fmt.Sprintf("stsc starts at chunk %d, want 1", e.FirstChunk)
		case e.SamplesPerChunk == 0:
			return fmt.Sprintf("stsc run %d has no samples per chunk", i+1)
		case end <= e.FirstChunk || end > tab.chunks+1:
			return fmt.Sprintf("stsc run %d starts at chunk %d, out of order or past the %d chunks", i+2, end, tab.chunks)
		}
		total += uint64(end-e.FirstChunk) * uint64(e.SamplesPerChunk)
	}
	if total != uint64(tab.n) {
		return fmt.Sprintf("stsc and the chunk offsets hold %d samples, stsz sizes %d", total, tab.n)
	}
	return ""
}

// cursor walks the samples of a progressive track in decode order, over
// mp4ff's decoded tables: no per-sample table is built.
type cursor struct {
	t     *track
	tab   *sampleTable
	off   int64  // the leading empty edits, 90 kHz
	i     uint32 // the next sample, from 0
	stts  int    // its stts entry
	left  uint32 // samples left in that entry, with this one
	ctts  int    // its ctts entry
	run   int    // its stsc run
	chunk uint32 // its chunk, from 0
	inCh  uint32 // samples left in the chunk, with this one
	pos   uint64 // its byte offset
	dec   uint64 // its decode time, track timescale
	dts   int64  // its 90 kHz DTS and PTS
	pts   int64
	err   error // the times of the next sample are out of range
}

func newCursor(t *track, tab *sampleTable, off int64) *cursor {
	c := &cursor{t: t, tab: tab, off: off, stts: -1, inCh: tab.stsc[0].SamplesPerChunk, pos: tab.chunkOffset(0)}
	c.nextStts()
	c.times()
	return c
}

func (tab *sampleTable) chunkOffset(i uint32) uint64 {
	if tab.stco != nil {
		return uint64(tab.stco[i])
	}
	return tab.co64[i]
}

func (tab *sampleTable) size(i uint32) uint32 {
	if s := tab.stsz.SampleUniformSize; s > 0 {
		return s
	}
	return tab.stsz.SampleSize[i]
}

// nextStts moves to the next stts entry with samples.
func (c *cursor) nextStts() {
	for c.left == 0 && c.stts+1 < len(c.tab.stts.SampleCount) {
		c.stts++
		c.left = c.tab.stts.SampleCount[c.stts]
	}
}

// times computes the 90 kHz timestamps of sample c.i.
func (c *cursor) times() {
	var cto int64
	if ct := c.tab.ctts; ct != nil {
		for c.ctts < len(ct.SampleOffset) && c.i >= ct.EndSampleNr[c.ctts+1] {
			c.ctts++
		}
		if c.ctts < len(ct.SampleOffset) {
			cto = int64(ct.SampleOffset[c.ctts])
			if ct.Version == 0 {
				cto = int64(uint32(ct.SampleOffset[c.ctts]))
			}
		}
	}
	dts, err := rescale(int64(c.dec)-c.t.edit-c.tab.shift, c.t.timescale)
	if err == nil {
		c.dts, err = addTime(dts, c.off)
	}
	if err == nil {
		var pts int64
		if pts, err = rescale(int64(c.dec)+cto-c.t.edit, c.t.timescale); err == nil {
			c.pts, err = addTime(pts, c.off)
		}
	}
	if err != nil {
		c.err = fmt.Errorf("track %d: sample %d: %w", c.t.id, c.i+1, err)
	}
}

// advance moves past sample c.i, whose size is size.
func (c *cursor) advance(size uint32) {
	c.dec += uint64(c.tab.stts.SampleTimeDelta[c.stts])
	c.left--
	c.nextStts()
	c.pos += uint64(size)
	c.i++
	if c.inCh--; c.inCh == 0 && c.i < c.tab.n {
		c.chunk++
		if c.run+1 < len(c.tab.stsc) && c.chunk+1 == c.tab.stsc[c.run+1].FirstChunk {
			c.run++
		}
		c.inCh = c.tab.stsc[c.run].SamplesPerChunk
		c.pos = c.tab.chunkOffset(c.chunk)
	}
	if c.i < c.tab.n {
		c.times()
	}
}

// addTime adds two 90 kHz times, or fails when the sum leaves int64.
func addTime(a, b int64) (int64, error) {
	if (b > 0 && a > math.MaxInt64-b) || (b < 0 && a < math.MinInt64-b) {
		return 0, errTimeRange
	}
	return a + b, nil
}

// Next returns the next frame, io.EOF after the last one. A sample outside
// the file, a malformed fragment or a time out of range ends the file with
// an error naming the track and the sample or the fragment, after the
// frames before it; every later call returns the same error. With
// FileOptions.IdleSteps set, it returns ErrIdle after that many steps
// without a frame, and the next call goes on.
func (f *File) Next() (media.Frame, error) {
	for idle := 0; len(f.queue) == 0; idle++ {
		if f.err != nil {
			return media.Frame{}, f.err
		}
		if f.idle > 0 && idle == f.idle {
			return media.Frame{}, ErrIdle
		}
		if err := f.step(); err != nil {
			if !errors.Is(err, io.EOF) {
				err = fmt.Errorf("fmp4: file: %w", err)
			}
			f.err = err
		}
	}
	fr := f.queue[0]
	f.queue = f.queue[1:]
	return fr, nil
}

// step queues at most one frame: from the samples in the moov, then from the
// fragments.
func (f *File) step() error {
	if !f.moovDone {
		err := f.readSample()
		if !errors.Is(err, io.EOF) {
			return err
		}
		f.moovDone = true
	}
	if !f.frag {
		return io.EOF
	}
	return f.fragStep()
}

// readSample reads the sample with the smallest DTS over the moov's tracks,
// ties in track order, and queues its frame, if it has one.
func (f *File) readSample() error {
	var c *cursor
	for _, k := range f.cur {
		if k.i < k.tab.n && (c == nil || k.err != nil || (c.err == nil && k.dts < c.dts)) {
			c = k
			if k.err != nil {
				break
			}
		}
	}
	if c == nil {
		return io.EOF
	}
	if c.err != nil {
		return c.err
	}
	size := c.tab.size(c.i)
	if size == 0 {
		f.d.stats.DroppedEmpty++
		c.advance(0)
		return nil
	}
	if c.pos > uint64(f.size) || uint64(size) > uint64(f.size)-c.pos {
		return fmt.Errorf("track %d: sample %d (%d bytes at %d) is past the end of the file", c.t.id, c.i+1, size, c.pos)
	}
	data := make([]byte, size)
	if err := readFull(f.r, data, int64(c.pos)); err != nil {
		return fmt.Errorf("track %d: sample %d: %w", c.t.id, c.i+1, err)
	}
	f.queue = f.d.frames(c.t, []timed{{pts: c.pts, dts: c.dts, data: data}})
	for _, fr := range f.queue {
		f.last[fr.Track], f.seen[fr.Track] = fr.DTS, true
	}
	c.advance(size)
	return nil
}

// fragStep queues the held frame with the smallest DTS, ties in track
// order, once every track holds a frame or no fragment is left; until then
// it reads a fragment, unless a track holds more than maxHeldFragments
// fragments or the held frames pass MaxFragmentBytes, when the frame is
// queued anyway and counted.
func (f *File) fragStep() error {
	ready := f.fragEnd
	if !ready {
		ready = true
		for _, h := range f.held {
			if len(h) == 0 {
				ready = false
				break
			}
		}
	}
	over := !ready && (f.heldN > MaxFragmentBytes || slices.Max(f.holds) > maxHeldFragments)
	if ready || over {
		k := -1
		for i, h := range f.held {
			if len(h) > 0 && (k < 0 || h[0].fr.DTS < f.held[k][0].fr.DTS) {
				k = i
			}
		}
		if k < 0 {
			if f.fragErr != nil {
				return f.fragErr
			}
			return io.EOF
		}
		if over {
			f.stats.FragmentOrderOverflow++
		}
		f.queue = append(f.queue, f.pop(k))
		return nil
	}
	// One fragment a step: Next counts the steps that queue nothing.
	if err := f.readFragment(); err != nil {
		f.fragEnd = true
		if !errors.Is(err, io.EOF) {
			f.fragErr = err
		}
	}
	return nil
}

// pop takes the first held frame of track k.
func (f *File) pop(k int) media.Frame {
	h := f.held[k][0]
	f.held[k] = f.held[k][1:]
	f.heldN -= h.n
	if len(f.held[k]) == 0 || f.held[k][0].seq != h.seq {
		f.holds[k]--
	}
	return h.fr
}

// readFragment reads the next fragment of a fragmented file, a moof and the
// boxes after it up to the next moof, through the Demuxer, and holds its
// frames with each track's leading empty edits added. It returns io.EOF when
// no fragment is left.
func (f *File) readFragment() error {
	start, ok, err := f.win.findMoof(f.pos)
	if err != nil {
		return err
	}
	if !ok {
		f.pos = f.size
		return io.EOF
	}
	f.pos = start.end
	for n := 1; f.pos < f.size; n++ {
		if n == maxTopBoxes {
			return fmt.Errorf("fragment at %d: more than %d boxes", start.start, maxTopBoxes)
		}
		b, err := f.win.boxAt(f.pos)
		if err != nil {
			return err
		}
		if b.typ == "moof" {
			break
		}
		f.pos = b.end
	}
	if n := f.pos - start.start; n > MaxFragmentBytes {
		return fmt.Errorf("fragment at %d is %d bytes, want at most %d", start.start, n, MaxFragmentBytes)
	}
	buf := make([]byte, f.pos-start.start)
	if err := readFull(f.r, buf, start.start); err != nil {
		return fmt.Errorf("fragment at %d: %w", start.start, err)
	}
	rebase(buf, start.start)
	frames, err := f.d.segment(buf)
	if err != nil {
		return fmt.Errorf("fragment at %d: %w", start.start, err)
	}
	// Check the whole fragment before holding any of it.
	last, seen := slices.Clone(f.last), slices.Clone(f.seen)
	for i := range frames {
		fr := &frames[i]
		t := f.d.tracks[fr.Track]
		if n := frameBytes(fr); n > MaxSampleBytes {
			return fmt.Errorf("fragment at %d: track %d: a sample of %d bytes, want at most %d", start.start, t.id, n, MaxSampleBytes)
		}
		if o := f.off[fr.Track]; o != 0 {
			if fr.PTS, err = addTime(fr.PTS, o); err == nil {
				fr.DTS, err = addTime(fr.DTS, o)
			}
			if err != nil {
				return fmt.Errorf("fragment at %d: track %d: %w", start.start, t.id, err)
			}
		}
		if seen[fr.Track] && fr.DTS < last[fr.Track] {
			return fmt.Errorf("fragment at %d: track %d: decode time goes backwards", start.start, t.id)
		}
		last[fr.Track], seen[fr.Track] = fr.DTS, true
	}
	f.last, f.seen = last, seen
	f.seq++
	for _, fr := range frames {
		k := fr.Track
		if len(f.held[k]) == 0 || f.held[k][len(f.held[k])-1].seq != f.seq {
			f.holds[k]++
		}
		n := frameBytes(&fr)
		f.held[k] = append(f.held[k], heldFrame{fr: fr, seq: f.seq, n: n})
		f.heldN += n
	}
	return nil
}

func frameBytes(fr *media.Frame) int {
	n := 0
	for _, d := range fr.Data {
		n += len(d)
	}
	return n
}

// rebase rewrites, in a fragment read from file offset at, every explicit
// tfhd base data offset, which counts from the start of the file, to count
// from the start of the fragment, as the Demuxer reads it. An offset before
// the fragment becomes one past any fragment, which the Demuxer refuses.
// Boxes that do not walk are left for the Demuxer to refuse.
func rebase(b []byte, at int64) {
	tops, err := walkBoxes(b)
	if err != nil {
		return
	}
	for _, moof := range tops {
		if moof.typ != "moof" {
			continue
		}
		trafs, err := children(b, moof, 0)
		if err != nil {
			continue
		}
		for _, traf := range trafs {
			if traf.typ != "traf" {
				continue
			}
			kids, err := children(b, traf, 0)
			if err != nil {
				continue
			}
			tfhd, ok := child(kids, "tfhd")
			if !ok || tfhd.end-tfhd.body < 16 || binary.BigEndian.Uint32(b[tfhd.body:])&0x000001 == 0 {
				continue
			}
			p := b[tfhd.body+8:]
			v := binary.BigEndian.Uint64(p)
			if v >= uint64(at) {
				v -= uint64(at)
			} else {
				v = math.MaxUint64
			}
			binary.BigEndian.PutUint64(p, v)
		}
	}
}

// Kinds returns the media kind of every track, by track index.
func (f *File) Kinds() []media.Kind { return f.d.Kinds() }

// Skipped returns why each skipped track was skipped.
func (f *File) Skipped() []string { return f.d.Skipped() }

// Stats returns the drop counters and the ignored edits.
func (f *File) Stats() FileStats {
	s := f.stats
	s.DemuxStats = f.d.stats
	return s
}
