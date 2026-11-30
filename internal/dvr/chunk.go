package dvr

import (
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"maps"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
)

// counters are the next numbers a recording hands out, and each rendition's latest map.
type counters struct {
	Seq     uint64            `json:"seq"`
	Period  uint32            `json:"period"`
	Session uint64            `json:"session"`
	DSeq    uint64            `json:"dseq"`
	N       map[int]uint64    `json:"n"`
	Maps    map[string]mapRef `json:"maps"`
	End     string            `json:"end,omitempty"`     // the reason the last session ended; "" while one is open
	EndSeq  uint64            `json:"end_seq,omitempty"` // Seq when End was set: End is newer than a chunk whose last seq is below it
}

// summary is a sealed chunk's .sum.
type summary struct {
	V           int               `json:"v"`
	First       uint64            `json:"first"`
	Last        uint64            `json:"last"`
	Bytes       int64             `json:"bytes"`         // .dat + .idx
	FromUS      int64             `json:"from_us"`       // the first segment's wall start
	ToUS        int64             `json:"to_us"`         // the largest wall end
	Ranges      []rangeRec        `json:"ranges"`        // recorded wall intervals (R-DV23's 1 s rule), each with its gap's reason
	End         string            `json:"end,omitempty"` // the reason of the chunk's trailing e record; "" when it does not end in one
	Tracks      map[int][2]uint64 `json:"tracks"`        // per track: its first and last n in the chunk
	Periods     []uint32          `json:"periods"`       // every period with a p record in the chunk
	MaxExtinfMS int64             `json:"max_extinf_ms"` // the largest of every part's duration and every segment's, ms, rounded as EXTINF prints
	Next        counters          `json:"next"`
}

// chunk is one loaded chunk's index: its periods, tracks and segments in order.
type chunk struct {
	id      uint64
	periods map[uint32]periodRec
	tracks  map[mapRef]trackRec
	segs    []segRec
}

// fileOps is the file system as the package uses it; tests wrap it to fail a call or to spy on paths.
type fileOps interface {
	OpenFile(name string, flag int, perm os.FileMode) (file, error)
	Rename(old, new string) error
	Remove(name string) error
	MkdirAll(dir string, perm os.FileMode) error
	ReadDir(dir string) ([]os.DirEntry, error)
	SyncDir(dir string) error
}

// file is an open file as the package uses it.
type file interface {
	io.Writer
	io.ReaderAt
	Sync() error
	Truncate(size int64) error
	Close() error
	Stat() (os.FileInfo, error)
}

// osFiles is the real file system.
var osFiles fileOps = osFS{}

type osFS struct{}

// OpenFile is os.OpenFile.
func (osFS) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	f, err := os.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return f, nil
}

// Rename is os.Rename.
func (osFS) Rename(old, new string) error { return os.Rename(old, new) }

// Remove is os.Remove.
func (osFS) Remove(name string) error { return os.Remove(name) }

// MkdirAll is os.MkdirAll.
func (osFS) MkdirAll(dir string, perm os.FileMode) error { return os.MkdirAll(dir, perm) }

// ReadDir is os.ReadDir.
func (osFS) ReadDir(dir string) ([]os.DirEntry, error) { return os.ReadDir(dir) }

// SyncDir fsyncs a directory where the platform can.
func (osFS) SyncDir(dir string) error { return syncDir(dir) }

// fileMode is the mode of every file the package creates: never executable, never world-readable.
const fileMode = 0o640

// chunkName returns a chunk file's name: its id as 20 decimal digits and the extension, "00000000000000000042.dat".
func chunkName(id uint64, ext string) string {
	return fmt.Sprintf("%020d.%s", id, ext)
}

// noPath returns err without the path an *fs.PathError or *os.LinkError carries, so no error of the package
// shows a file-system path; errors.Is still sees the cause (syscall.ENOSPC, fs.ErrNotExist).
func noPath(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return le.Err
	}
	return err
}

// gapUS is R-DV23's rule: more than 1 s of wall between two segments is a gap.
const gapUS = int64(time.Second / time.Microsecond)

// maxTrack bounds a track number on disk.
const maxTrack = 1 << 16

// wallUS returns the wall of stream time pts in a period, in Unix microseconds: WallUS + (pts − Anchor), the
// difference converted as live's EpochInfo.WallAt converts it, then floored to the microsecond.
func wallUS(p periodRec, pts int64) int64 {
	return time.UnixMicro(p.WallUS).Add(media.ToDuration(pts - p.Anchor)).UnixMicro()
}

// partDuration returns a part's duration from its timescale, rounded to the nanosecond as live's partDuration
// rounds it. A duration beyond time.Duration's range is the largest one.
func partDuration(dur uint64, scale uint32) time.Duration {
	if scale == 0 {
		return 0
	}
	ts := uint64(scale)
	hi, lo := bits.Mul64(dur, uint64(time.Second))
	lo, carry := bits.Add64(lo, ts/2, 0)
	hi += carry
	if hi >= ts {
		return time.Duration(math.MaxInt64)
	}
	q, _ := bits.Div64(hi, lo, ts)
	if q > math.MaxInt64 {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(q)
}

// extinfMS returns a duration rounded as EXTINF prints it, in milliseconds (live's targetDuration).
func extinfMS(d time.Duration) int64 {
	return d.Round(time.Millisecond).Milliseconds()
}

// validLabel reports whether s is a rendition: "v" or "a" and a decimal number without a leading zero.
func validLabel(s string) bool {
	if len(s) < 2 || len(s) > 10 || (s[0] != 'v' && s[0] != 'a') || (s[1] == '0' && len(s) > 2) {
		return false
	}
	for _, c := range []byte(s[1:]) {
		if c < '0' || c > '9' {
			return false
		}
	}
	return true
}

// labelKind returns the track kind a rendition label belongs to.
func labelKind(s string) string {
	if s[0] == 'v' {
		return "video"
	}
	return "audio"
}

// validCodec reports whether s can be an RFC 6381 codec string: letters, digits, '.', '-' and '_', so it is
// written into a playlist as it is.
func validCodec(s string) bool {
	if len(s) > 128 {
		return false
	}
	for _, c := range []byte(s) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', c == '.', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// spanIn reports whether sp is a run of bytes inside a .dat of datSize bytes; a negative datSize checks only that
// the span is well formed.
func spanIn(sp span, datSize int64) bool {
	if sp.Off < 0 || sp.Len < 0 || sp.Off > math.MaxInt64-sp.Len {
		return false
	}
	return datSize < 0 || sp.Off+sp.Len <= datSize
}

// index is a chunk's records applied in order: the chunk, and what checking the next record and summarising it
// need beyond it.
type index struct {
	c          chunk
	head       bool
	first      map[int]uint64 // per track, its first n in the chunk
	last       map[int]uint64 // per track, its last n in the chunk
	end        string         // the reason of the last e record when no segment follows it
	sessions   bool           // a p or e record named a session
	maxSession uint64
	datEnd     int64 // the end of the last byte a record names
}

func newIndex(id uint64) *index {
	return &index{
		c:     chunk{id: id, periods: map[uint32]periodRec{}, tracks: map[mapRef]trackRec{}},
		first: map[int]uint64{},
		last:  map[int]uint64{},
	}
}

// check reports whether r may follow the records applied so far: errNewer for a header of a newer version,
// errTorn for any other record that breaks a rule of R-DV7, nil otherwise. datSize is checkSpans' bound.
func (ix *index) check(r *record, datSize int64) error {
	if r.kind == kindHeader {
		switch {
		case ix.head || r.h.V < 1:
			return errTorn
		case r.h.V > formatVersion: // whatever else it says: a newer build's chunk is left as it is
			return errNewer
		case r.h.First != ix.c.id:
			return errTorn
		}
		return nil
	}
	if !ix.head {
		return errTorn
	}
	switch r.kind {
	case kindPeriod:
		if _, ok := ix.c.periods[r.p.ID]; ok {
			return errTorn
		}
	case kindTrack:
		return ix.checkTrack(&r.k, datSize)
	case kindSegment:
		return ix.checkSegment(&r.s, datSize)
	case kindEnd, kindSync:
	default:
		return errTorn
	}
	return nil
}

func (ix *index) checkTrack(k *trackRec, datSize int64) error {
	if _, ok := ix.c.periods[k.Period]; !ok {
		return errTorn
	}
	if _, ok := ix.c.tracks[mapRef{k.Period, k.Track}]; ok {
		return errTorn
	}
	switch {
	case k.Track < 0 || k.Track >= maxTrack, k.Kind != "video" && k.Kind != "audio", k.Scale == 0,
		!validCodec(k.Codec), k.Width < 0, k.Height < 0, k.Rate < 0, k.Chans < 0, !spanIn(k.Init, datSize):
		return errTorn
	}
	return nil
}

func (ix *index) checkSegment(s *segRec, datSize int64) error {
	if s.Seq != ix.c.id+uint64(len(ix.c.segs)) || len(s.Parts) == 0 {
		return errTorn
	}
	if _, ok := ix.c.periods[s.Period]; !ok {
		return errTorn
	}
	if n := len(ix.c.segs); n > 0 {
		prev := &ix.c.segs[n-1]
		if s.DSeq != prev.DSeq+b2u(prev.Disc) {
			return errTorn
		}
	}
	labels := make(map[string]bool, len(s.Parts))
	tracks := make(map[int]bool, len(s.Parts))
	for i := range s.Parts {
		p := &s.Parts[i]
		t, ok := ix.c.tracks[mapRef{s.Period, p.Track}]
		if !ok || tracks[p.Track] || !spanIn(p.Data, datSize) {
			return errTorn
		}
		tracks[p.Track] = true
		if last, ok := ix.last[p.Track]; ok && p.N <= last {
			return errTorn
		}
		if p.R != "" {
			if !validLabel(p.R) || labels[p.R] || labelKind(p.R) != t.Kind {
				return errTorn
			}
			labels[p.R] = true
		}
	}
	for r, m := range s.Gaps {
		t, ok := ix.c.tracks[m]
		if !validLabel(r) || labels[r] || !ok || labelKind(r) != t.Kind {
			return errTorn
		}
	}
	return nil
}

// apply adds a checked record.
func (ix *index) apply(r *record) {
	switch r.kind {
	case kindHeader:
		ix.head = true
	case kindPeriod:
		ix.c.periods[r.p.ID] = r.p
		ix.session(r.p.Session)
	case kindTrack:
		ix.c.tracks[mapRef{r.k.Period, r.k.Track}] = r.k
		ix.datEnd = max(ix.datEnd, r.k.Init.Off+r.k.Init.Len)
	case kindSegment:
		for _, p := range r.s.Parts {
			if _, ok := ix.first[p.Track]; !ok {
				ix.first[p.Track] = p.N
			}
			ix.last[p.Track] = p.N
			ix.datEnd = max(ix.datEnd, p.Data.Off+p.Data.Len)
		}
		ix.c.segs = append(ix.c.segs, r.s)
		ix.end = ""
	case kindEnd:
		ix.end = r.e.Reason
		ix.session(r.e.Session)
	case kindSync:
	}
}

func (ix *index) session(s uint64) {
	if !ix.sessions || s > ix.maxSession {
		ix.maxSession = s
	}
	ix.sessions = true
}

func b2u(b bool) uint64 {
	if b {
		return 1
	}
	return 0
}

// summarize returns the chunk's summary, without Next. bytes is the size of .dat and .idx. The index has at least
// one segment.
func (ix *index) summarize(bytes int64) summary {
	c := &ix.c
	s := summary{
		V:       formatVersion,
		First:   c.segs[0].Seq,
		Last:    c.segs[len(c.segs)-1].Seq,
		Bytes:   bytes,
		End:     ix.end,
		Tracks:  make(map[int][2]uint64, len(ix.first)),
		Periods: slices.Sorted(maps.Keys(c.periods)),
		Ranges:  []rangeRec{},
	}
	for t, n := range ix.first {
		s.Tracks[t] = [2]uint64{n, ix.last[t]}
	}
	for i := range c.segs {
		seg := &c.segs[i]
		p := c.periods[seg.Period]
		from, to := wallUS(p, seg.Start), wallUS(p, seg.End)
		switch {
		case i == 0:
			s.FromUS, s.ToUS = from, to
			s.Ranges = append(s.Ranges, rangeRec{FromUS: from, ToUS: to, Gap: seg.Gap})
		case from-s.Ranges[len(s.Ranges)-1].ToUS > gapUS:
			reason := seg.Gap
			if reason == "" {
				reason = GapUnknown
			}
			s.Ranges = append(s.Ranges, rangeRec{FromUS: from, ToUS: to, Gap: reason})
		default:
			cur := &s.Ranges[len(s.Ranges)-1]
			cur.ToUS = max(cur.ToUS, to)
		}
		s.ToUS = max(s.ToUS, to)
		s.MaxExtinfMS = max(s.MaxExtinfMS, extinfMS(media.ToDuration(seg.Dur)))
		for _, part := range seg.Parts {
			scale := c.tracks[mapRef{seg.Period, part.Track}].Scale
			s.MaxExtinfMS = max(s.MaxExtinfMS, extinfMS(partDuration(part.Dur, scale)))
		}
	}
	return s
}

// next returns the counters after the chunk's own records.
func (ix *index) next() counters {
	c := &ix.c
	n := counters{Seq: c.id, N: map[int]uint64{}, Maps: map[string]mapRef{}, End: ix.end}
	if len(c.segs) > 0 {
		last := &c.segs[len(c.segs)-1]
		n.Seq, n.DSeq = last.Seq+1, last.DSeq+b2u(last.Disc)
	}
	for id := range c.periods {
		n.Period = max(n.Period, id+1)
	}
	if ix.sessions {
		n.Session = ix.maxSession + 1
	}
	for t, last := range ix.last {
		n.N[t] = last + 1
	}
	for i := range c.segs {
		seg := &c.segs[i]
		maps.Copy(n.Maps, seg.Gaps)
		for _, p := range seg.Parts {
			if p.R != "" {
				n.Maps[p.R] = mapRef{seg.Period, p.Track}
			}
		}
	}
	if n.End != "" {
		n.EndSeq = n.Seq
	}
	return n
}

// errBroken is what a chunkWriter returns after a write failed.
var errBroken = errors.New("dvr: chunk: the writer failed before")

// errClosed is what a chunkWriter returns after it was sealed or abandoned.
var errClosed = errors.New("dvr: chunk: the writer is closed")

// chunkWriter appends to one open chunk. It is not safe for concurrent use.
//
// A call that is refused before it writes anything (a record that breaks R-DV7's rules, a body over 1 MiB) leaves
// the writer usable. A write or sync that fails leaves it unusable, and every later call returns errBroken: the
// caller abandons it, and recovery later truncates what was written in part. The writer tracks its own offsets
// and never seeks: both files are opened O_APPEND.
type chunkWriter struct {
	dir       string
	fs        fileOps
	dat, idx  file
	datLen    int64
	idxLen    int64
	ix        *index
	broken    bool
	closed    bool
	dirSynced bool
}

// createChunk creates the chunk whose first segment is seq first and writes its header. It refuses a chunk that
// exists. When it fails it leaves no file.
func createChunk(dir string, first uint64, fs fileOps) (*chunkWriter, error) {
	w := &chunkWriter{dir: dir, fs: fs, ix: newIndex(first)}
	const flag = os.O_WRONLY | os.O_CREATE | os.O_EXCL | os.O_APPEND
	datName, idxName := filepath.Join(dir, chunkName(first, "dat")), filepath.Join(dir, chunkName(first, "idx"))
	dat, err := fs.OpenFile(datName, flag, fileMode)
	if err != nil {
		return nil, fmt.Errorf("dvr: chunk: create: %w", noPath(err))
	}
	idx, err := fs.OpenFile(idxName, flag, fileMode)
	if err != nil {
		_ = dat.Close() // nothing was written to it
		_ = fs.Remove(datName)
		return nil, fmt.Errorf("dvr: chunk: create: %w", noPath(err))
	}
	w.dat, w.idx = dat, idx
	if err := w.record(&record{kind: kindHeader, h: headerRec{V: formatVersion, First: first}}); err != nil {
		w.abandon()
		_ = fs.Remove(idxName) // best effort: a chunk left without its header is deleted by recovery
		_ = fs.Remove(datName)
		return nil, err
	}
	return w, nil
}

// usable returns the error a call gets from a writer that failed or was closed.
func (w *chunkWriter) usable() error {
	switch {
	case w.closed:
		return errClosed
	case w.broken:
		return errBroken
	}
	return nil
}

// fail marks the writer unusable and returns the I/O error without its path.
func (w *chunkWriter) fail(op string, err error) error {
	w.broken = true
	return fmt.Errorf("dvr: chunk: %s: %w", op, noPath(err))
}

// record checks, encodes and appends one record to .idx with no .dat bytes before it.
func (w *chunkWriter) record(r *record) error {
	if err := w.ix.check(r, w.datLen); err != nil {
		return fmt.Errorf("dvr: chunk: refused: %w", err)
	}
	b, err := encodeRecord(r)
	if err != nil {
		return err
	}
	return w.appendIdx(r, b)
}

// appendIdx appends an encoded, checked record and applies it.
func (w *chunkWriter) appendIdx(r *record, b []byte) error {
	if _, err := w.idx.Write(b); err != nil {
		return w.fail("write", err)
	}
	w.idxLen += int64(len(b))
	w.ix.apply(r)
	return nil
}

// appendDat appends bytes to .dat.
func (w *chunkWriter) appendDat(b []byte) error {
	if len(b) == 0 {
		return nil
	}
	if _, err := w.dat.Write(b); err != nil {
		return w.fail("write", err)
	}
	w.datLen += int64(len(b))
	return nil
}

// period writes a period's record; a period already written is a no-op.
func (w *chunkWriter) period(p periodRec) error {
	if err := w.usable(); err != nil {
		return err
	}
	if _, ok := w.ix.c.periods[p.ID]; ok {
		return nil
	}
	return w.record(&record{kind: kindPeriod, p: p})
}

// track appends a track's init to .dat, then its record with Init filled, and returns that record; a (period,
// track) already written is a no-op that returns the record written. Its period must be written.
func (w *chunkWriter) track(t trackRec, init []byte) (trackRec, error) {
	if err := w.usable(); err != nil {
		return trackRec{}, err
	}
	if k, ok := w.ix.c.tracks[mapRef{t.Period, t.Track}]; ok {
		return k, nil
	}
	t.Init = span{Off: w.datLen, Len: int64(len(init)), CRC: crc32.ChecksumIEEE(init)}
	r := &record{kind: kindTrack, k: t}
	if err := w.ix.check(r, w.datLen+t.Init.Len); err != nil {
		return trackRec{}, fmt.Errorf("dvr: chunk: refused: %w", err)
	}
	b, err := encodeRecord(r)
	if err != nil {
		return trackRec{}, err
	}
	if err := w.appendDat(init); err != nil {
		return trackRec{}, err
	}
	if err := w.appendIdx(r, b); err != nil {
		return trackRec{}, err
	}
	return t, nil
}

// segment appends the parts to .dat, fills each part's Data, then appends the record, and returns it. parts[i] is
// the bytes of s.Parts[i]. Its period and its parts' tracks must be written, and s.Seq must follow the chunk's
// previous segment.
func (w *chunkWriter) segment(s segRec, parts [][]byte) (segRec, error) {
	if err := w.usable(); err != nil {
		return segRec{}, err
	}
	if len(parts) != len(s.Parts) {
		return segRec{}, errors.New("dvr: chunk: refused: a part without its bytes")
	}
	s.Parts = slices.Clone(s.Parts)
	if len(s.Gaps) == 0 {
		s.Gaps = nil
	} else {
		s.Gaps = maps.Clone(s.Gaps)
	}
	off := w.datLen
	for i, b := range parts {
		s.Parts[i].Data = span{Off: off, Len: int64(len(b)), CRC: crc32.ChecksumIEEE(b)}
		off += int64(len(b))
	}
	r := &record{kind: kindSegment, s: s}
	if err := w.ix.check(r, off); err != nil {
		return segRec{}, fmt.Errorf("dvr: chunk: refused: %w", err)
	}
	b, err := encodeRecord(r)
	if err != nil {
		return segRec{}, err
	}
	for _, p := range parts {
		if err := w.appendDat(p); err != nil {
			return segRec{}, err
		}
	}
	if err := w.appendIdx(r, b); err != nil {
		return segRec{}, err
	}
	return s, nil
}

// end writes a session's end.
func (w *chunkWriter) end(e endRec) error {
	if err := w.usable(); err != nil {
		return err
	}
	return w.record(&record{kind: kindEnd, e: e})
}

// sync is R-DV8's marker: fsync .dat, append a y record, fsync .idx. The first sync also syncs the directory, so
// the chunk's files themselves survive a power cut.
func (w *chunkWriter) sync() error {
	if err := w.usable(); err != nil {
		return err
	}
	if err := w.dat.Sync(); err != nil {
		return w.fail("sync", err)
	}
	if err := w.record(&record{kind: kindSync}); err != nil {
		return err
	}
	if err := w.idx.Sync(); err != nil {
		return w.fail("sync", err)
	}
	if !w.dirSynced {
		if err := w.fs.SyncDir(w.dir); err != nil {
			return w.fail("sync", err)
		}
		w.dirSynced = true
	}
	return nil
}

// seal syncs, writes the chunk's summary with next as its counters atomically, and closes the chunk. It closes the
// files whatever fails, except for a chunk with no segment, which it refuses and leaves open (the caller abandons
// it).
func (w *chunkWriter) seal(next counters) (summary, error) {
	if err := w.usable(); err != nil {
		return summary{}, err
	}
	if len(w.ix.c.segs) == 0 {
		return summary{}, errors.New("dvr: chunk: refused: seal a chunk without a segment")
	}
	err := w.sync()
	w.abandon()
	if err != nil {
		return summary{}, err
	}
	s := w.ix.summarize(w.datLen + w.idxLen)
	s.Next = next
	if err := writeSummary(w.dir, w.ix.c.id, s, w.fs); err != nil {
		return summary{}, err
	}
	return s, nil
}

// abandon closes both files and writes nothing. It may be called more than once.
func (w *chunkWriter) abandon() {
	if w.closed {
		return
	}
	w.closed = true
	_ = w.dat.Close() // what was written stays for recovery; a close error changes nothing
	_ = w.idx.Close()
}

// size returns the bytes of .dat and .idx written, as summary.Bytes counts them.
func (w *chunkWriter) size() int64 { return w.datLen + w.idxLen }

// has reports whether the chunk holds that track's k record and init.
func (w *chunkWriter) has(m mapRef) bool {
	_, ok := w.ix.c.tracks[m]
	return ok
}

// fileSize returns an open file's size.
func fileSize(f file) (int64, error) {
	fi, err := f.Stat()
	if err != nil {
		return 0, noPath(err)
	}
	return fi.Size(), nil
}

// loadChunk reads a chunk's .idx. Every record must be good: a torn one is an error, and so is a chunk whose
// header's v is above formatVersion (errNewer).
func loadChunk(dir string, id uint64, fs fileOps) (*chunk, error) {
	f, err := fs.OpenFile(filepath.Join(dir, chunkName(id, "idx")), os.O_RDONLY, 0)
	if err != nil {
		return nil, fmt.Errorf("dvr: chunk: load: %w", noPath(err))
	}
	defer func() { _ = f.Close() }() // read only
	size, err := fileSize(f)
	if err != nil {
		return nil, fmt.Errorf("dvr: chunk: load: %w", err)
	}
	ix, good, _, err := scan(f, size, id, -1, nil)
	switch {
	case errors.Is(err, errNewer):
		return nil, errNewer
	case err != nil:
		return nil, err
	case good != size || !ix.head:
		return nil, fmt.Errorf("dvr: chunk: load: %w", errTorn)
	}
	return &ix.c, nil
}

// scan applies the records of f, of size bytes, from its start, until one is torn or keep, when given, refuses
// one. A record of a chunk other than id, or naming bytes past datSize (when datSize is not negative), is torn.
// It returns the index, the offset after the last record applied and the offset after the last y marker applied
// (0 when none was). A torn record ends the scan without an error; a read error, or errNewer for a header of a
// newer version, is returned.
func scan(f io.ReaderAt, size int64, id uint64, datSize int64, keep func(r *record, off int64) (bool, error)) (ix *index, good, lastY int64, err error) {
	ix = newIndex(id)
	rr := newRecReader(f, size)
	for {
		off := rr.off
		r, err := rr.next()
		switch {
		case errors.Is(err, io.EOF), errors.Is(err, errTorn):
			return ix, off, lastY, nil
		case err != nil:
			return nil, 0, 0, err
		}
		switch ix.check(&r, datSize) {
		case nil:
		case errNewer:
			return nil, 0, 0, errNewer
		default: // torn: the scan ends before it
			return ix, off, lastY, nil
		}
		if keep != nil {
			ok, err := keep(&r, off)
			if err != nil {
				return nil, 0, 0, err
			}
			if !ok {
				return ix, off, lastY, nil
			}
		}
		ix.apply(&r)
		if r.kind == kindSync {
			lastY = rr.off
		}
	}
}

// The bounds of a .sum, as of a record (maxBody, maxTokens), checked when it is written and when it is read. A real
// summary is far below both: a chunk spans an hour, and each range starts more than 1 s after the one before, so a
// chunk has at most about 3 600 ranges of 4 values each (under 300 KB).
const (
	maxSummary       = 1 << 20
	maxSummaryTokens = 1 << 16
)

// readSummary reads a sealed chunk's .sum. A summary of a newer version is errNewer.
func readSummary(dir string, id uint64, fs fileOps) (summary, error) {
	f, err := fs.OpenFile(filepath.Join(dir, chunkName(id, "sum")), os.O_RDONLY, 0)
	if err != nil {
		return summary{}, fmt.Errorf("dvr: chunk: summary: %w", noPath(err))
	}
	defer func() { _ = f.Close() }() // read only
	size, err := fileSize(f)
	if err != nil {
		return summary{}, fmt.Errorf("dvr: chunk: summary: %w", err)
	}
	if size > maxSummary {
		return summary{}, errors.New("dvr: chunk: summary: too large")
	}
	b := make([]byte, size)
	if n, err := f.ReadAt(b, 0); n < len(b) {
		return summary{}, fmt.Errorf("dvr: chunk: summary: %w", noPath(err))
	}
	if tokens(b) > maxSummaryTokens { // before decoding: see decodeBody
		return summary{}, errors.New("dvr: chunk: summary: too many values")
	}
	var s summary
	if err := json.Unmarshal(b, &s); err != nil {
		return summary{}, fmt.Errorf("dvr: chunk: summary: %w", err)
	}
	switch {
	case s.V > formatVersion:
		return summary{}, errNewer
	case s.V < 1 || s.First != id || s.Last < s.First:
		return summary{}, errors.New("dvr: chunk: summary: not a summary of this chunk")
	}
	return s, nil
}

// writeSummary writes a chunk's .sum atomically. A summary readSummary would refuse is refused here.
func writeSummary(dir string, id uint64, s summary, fs fileOps) error {
	b, err := json.Marshal(s)
	if err != nil {
		return fmt.Errorf("dvr: chunk: summary: %w", err)
	}
	if len(b) > maxSummary || tokens(b) > maxSummaryTokens {
		return errors.New("dvr: chunk: summary: too large")
	}
	return writeAtomic(dir, chunkName(id, "sum"), b, fs)
}

// writeAtomic writes body to dir/name through name.tmp: write, fsync, close, rename, then fsync the directory
// (R-DV8). When it fails before the rename it removes the temp file, so no .tmp is left and name is untouched.
// The temp file is removed first and then created exclusively, so a file or symlink planted under its name is
// never written through.
func writeAtomic(dir, name string, body []byte, fs fileOps) error {
	tmp := filepath.Join(dir, name+".tmp")
	if err := removeIfExists(fs, tmp); err != nil {
		return fmt.Errorf("dvr: chunk: write atomically: %w", err)
	}
	f, err := fs.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return fmt.Errorf("dvr: chunk: write atomically: %w", noPath(err))
	}
	_, err = f.Write(body)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = fs.Rename(tmp, filepath.Join(dir, name))
	}
	if err != nil {
		_ = fs.Remove(tmp) // best effort; the open of the recording removes any *.tmp left
		return fmt.Errorf("dvr: chunk: write atomically: %w", noPath(err))
	}
	if err := fs.SyncDir(dir); err != nil {
		return fmt.Errorf("dvr: chunk: write atomically: %w", noPath(err))
	}
	return nil
}
