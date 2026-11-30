package fmp4

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/Eyevinn/mp4ff/mp4"
)

// Bounds on what a File holds in memory, whatever the file says (R-V9).
const (
	// MaxMoovBytes bounds the movie box, which is read into memory whole.
	MaxMoovBytes = 64 << 20
	// MaxFragmentBytes bounds one fragment of a fragmented file: a moof and
	// the boxes after it up to the next moof.
	MaxFragmentBytes = 64 << 20
	// MaxSampleBytes bounds one sample. A progressive track with a larger
	// sample is skipped at open; a larger sample in a fragment ends the pass.
	MaxSampleBytes = 32 << 20
)

// QuickTime sound descriptions of versions 1 and 2 hold 16 and 36 more bytes
// before their child boxes than version 0, which mp4ff assumes.
const (
	soundBody = 28 // body bytes of a version-0 audio sample entry before its children
	soundExt1 = 16
	soundExt2 = 36
)

// fileBox locates a top-level box of a file: the start of the box, of its
// payload, and its end, as file offsets.
type fileBox struct {
	typ              string
	start, body, end int64
}

// readFull reads len(p) bytes at off, or fails.
func readFull(r io.ReaderAt, p []byte, off int64) error {
	n, err := r.ReadAt(p, off)
	if n == len(p) {
		return nil
	}
	if err == nil || errors.Is(err, io.EOF) {
		err = io.ErrUnexpectedEOF
	}
	return fmt.Errorf("read %d bytes at %d: %w", len(p), off, err)
}

// Top-level box headers are read through a window of windowBytes, so a file
// of many small boxes costs one read per window, not per box; and a walk
// visits at most maxTopBoxes boxes before the moov, or from the end of one
// fragment to the end of the next.
const (
	windowBytes = 4 << 10
	maxTopBoxes = 4096
)

// boxWindow reads the top-level box headers of a file of size bytes.
type boxWindow struct {
	r    io.ReaderAt
	size int64
	buf  []byte
	off  int64 // file offset of buf
}

// boxAt reads the header of the top-level box at pos. Size 0 runs to the end
// of the file. A moov larger than MaxMoovBytes is refused from its header,
// before its size is compared with the file.
func (w *boxWindow) boxAt(pos int64) (fileBox, error) {
	left := w.size - pos
	if left < 8 {
		return fileBox{}, fmt.Errorf("truncated box header at %d", pos)
	}
	n := min(left, 16)
	if pos < w.off || pos+n > w.off+int64(len(w.buf)) {
		if w.buf == nil {
			w.buf = make([]byte, windowBytes)
		}
		w.buf = w.buf[:min(int64(cap(w.buf)), left)]
		if err := readFull(w.r, w.buf, pos); err != nil {
			w.buf = w.buf[:0]
			return fileBox{}, err
		}
		w.off = pos
	}
	h := w.buf[pos-w.off : pos-w.off+n]
	bsize := uint64(binary.BigEndian.Uint32(h))
	typ := string(h[4:8])
	hdr := int64(8)
	switch bsize {
	case 0:
		bsize = uint64(left)
	case 1:
		if n < 16 {
			return fileBox{}, fmt.Errorf("box %q at %d: truncated large size", typ, pos)
		}
		bsize, hdr = binary.BigEndian.Uint64(h[8:]), 16
	}
	if bsize < uint64(hdr) {
		return fileBox{}, fmt.Errorf("box %q at %d: size %d below its header", typ, pos, bsize)
	}
	if typ == "moov" && bsize > MaxMoovBytes {
		return fileBox{}, fmt.Errorf("box \"moov\" at %d is %d bytes, want at most %d", pos, bsize, MaxMoovBytes)
	}
	if bsize > uint64(left) {
		return fileBox{}, fmt.Errorf("box %q at %d: size %d outside the %d bytes left", typ, pos, bsize, left)
	}
	return fileBox{typ: typ, start: pos, body: pos + hdr, end: pos + int64(bsize)}, nil
}

// findMoov walks the top-level boxes to the first moov.
func (w *boxWindow) findMoov() (fileBox, error) {
	pos := int64(0)
	for range maxTopBoxes {
		if pos >= w.size {
			return fileBox{}, errors.New("no moov box")
		}
		b, err := w.boxAt(pos)
		if err != nil {
			return fileBox{}, err
		}
		if b.typ == "moov" {
			return b, nil
		}
		pos = b.end
	}
	return fileBox{}, fmt.Errorf("more than %d boxes before the moov", maxTopBoxes)
}

// findMoof walks the top-level boxes from pos to the next moof, and returns
// false at the end of the file.
func (w *boxWindow) findMoof(pos int64) (fileBox, bool, error) {
	from := pos
	for range maxTopBoxes {
		if pos >= w.size {
			return fileBox{}, false, nil
		}
		b, err := w.boxAt(pos)
		if err != nil {
			return fileBox{}, false, err
		}
		if b.typ == "moof" {
			return b, true, nil
		}
		pos = b.end
	}
	return fileBox{}, false, fmt.Errorf("more than %d boxes from %d without a moof", maxTopBoxes, from)
}

// moovInfo is what the header walk of a movie box found.
type moovInfo struct {
	timescale uint32  // the movie timescale (mvhd), 0 without one
	mvex      *boxRef // nil for a progressive file
	traks     []trakInfo
	patched   [][2]int // the sound entries rewritten in place, as [start, end) offsets
}

// trakInfo locates one trak in the movie box.
type trakInfo struct {
	ref    boxRef
	id     uint32 // from tkhd, when hasID
	hasID  bool
	reason string // why the header walk refused the track, "" when it did not
}

// name returns the track's name in skip reasons.
func (t *trakInfo) name() string {
	if t.hasID {
		return fmt.Sprintf("track %d", t.id)
	}
	return fmt.Sprintf("track at %d", t.ref.start)
}

// maxTraks bounds the traks of a movie box: a file with more is refused,
// so that the skip reasons of its tracks (Skipped, the open error) stay
// few. Each trak is checked on its own bytes, so maxBoxNames does not
// bound their count.
const maxTraks = 64

// scanMoov walks a movie box by its box headers only: the movie timescale,
// the mvex, and each trak, whose QuickTime sound descriptions of version 1
// and 2 it rewrites in place (patchSoundEntry). m holds the whole moov box,
// its payload starting at body. Sizes are checked against their parents; a
// moov with more than maxTraks traks is refused.
func scanMoov(m []byte, body int) (moovInfo, error) {
	var info moovInfo
	kids, err := walkBoxes(m[body:])
	if err != nil {
		return info, fmt.Errorf("moov: %w", err)
	}
	traks := 0
	for _, c := range kids {
		if c.typ == "trak" {
			traks++
		}
	}
	if traks > maxTraks {
		return info, fmt.Errorf("moov: %d tracks, want at most %d", traks, maxTraks)
	}
	for _, c := range kids {
		c = shiftRef(c, body)
		switch c.typ {
		case "mvhd":
			if info.timescale == 0 {
				info.timescale = mvhdTimescale(m[c.body:c.end])
			}
		case "mvex":
			if info.mvex == nil {
				ref := c
				info.mvex = &ref
			}
		case "trak":
			t := trakInfo{ref: c}
			t.reason = scanTrak(m, &t, &info)
			info.traks = append(info.traks, t)
		}
	}
	return info, nil
}

// shiftRef moves a box found in a sub-slice to the offsets of the buffer the
// sub-slice starts at off in.
func shiftRef(r boxRef, off int) boxRef {
	r.start, r.body, r.end = r.start+off, r.body+off, r.end+off
	return r
}

// children walks the child boxes of r in m, at their offsets in m.
func children(m []byte, r boxRef, skip int) ([]boxRef, error) {
	if r.end-r.body < skip {
		return nil, fmt.Errorf("box %q at %d: payload shorter than %d bytes", r.typ, r.start, skip)
	}
	refs, err := walkBoxes(m[r.body+skip : r.end])
	if err != nil {
		return nil, fmt.Errorf("box %q at %d: %w", r.typ, r.start, err)
	}
	for i := range refs {
		refs[i] = shiftRef(refs[i], r.body+skip)
	}
	return refs, nil
}

func child(refs []boxRef, typ string) (boxRef, bool) {
	for _, r := range refs {
		if r.typ == typ {
			return r, true
		}
	}
	return boxRef{}, false
}

// mvhdTimescale returns the timescale of an mvhd payload, 0 when it is too
// short.
func mvhdTimescale(p []byte) uint32 {
	off := 12 // version and flags, creation and modification times of 32 bits
	if len(p) > 0 && p[0] == 1 {
		off = 20
	}
	if len(p) < off+4 {
		return 0
	}
	return binary.BigEndian.Uint32(p[off:])
}

// scanTrak reads the track ID of a trak and patches its sound entries. It
// returns why the track is refused, or "".
func scanTrak(m []byte, t *trakInfo, info *moovInfo) string {
	kids, err := children(m, t.ref, 0)
	if err != nil {
		return "track: " + err.Error()
	}
	if tkhd, ok := child(kids, "tkhd"); ok {
		p := m[tkhd.body:tkhd.end]
		off := 12 // version and flags, creation and modification times of 32 bits
		if len(p) > 0 && p[0] == 1 {
			off = 20
		}
		if len(p) >= off+4 {
			t.id, t.hasID = binary.BigEndian.Uint32(p[off:]), true
		}
	}
	// trak → mdia → minf → stbl → stsd; a missing level leaves the track to
	// mp4ff and addTrack, which refuse it with their reason.
	cur := t.ref
	for _, typ := range []string{"mdia", "minf", "stbl", "stsd"} {
		if kids, err = children(m, cur, 0); err != nil {
			return t.name() + ": " + err.Error()
		}
		var ok bool
		if cur, ok = child(kids, typ); !ok {
			return ""
		}
	}
	entries, err := children(m, cur, 8) // version, flags and entry count
	if err != nil {
		return t.name() + ": " + err.Error()
	}
	for _, e := range entries {
		if e.typ != "mp4a" {
			continue
		}
		patched, reason := patchSoundEntry(m[e.body:e.end])
		if reason != "" {
			return t.name() + ": " + reason
		}
		if patched {
			info.patched = append(info.patched, [2]int{e.start, e.end})
		}
	}
	return ""
}

// patchSoundEntry rewrites the payload of an mp4a sample entry of QuickTime
// sound description version 1 or 2 in place, at the same size, into the
// version-0 form mp4ff reads: version 0, the esds (found directly under the
// entry or inside its wave box) at body offset 28, and the rest of the entry
// one free box. It reports whether it rewrote the entry, or why the entry
// cannot be read. A version-0 entry is left as it is. An entry without esds
// is refused.
//
// Limits: a version-0 entry whose esds lies only inside a wave box is not
// rewritten, so mp4ff finds no esds and addTrack skips the track (mp4a
// without decoder specific info); the boxes of the entry other than the esds
// (wave, chan, btrt) are dropped into the free box, so a chan box's channel
// layout is not read: the AudioSpecificConfig gives the channels.
func patchSoundEntry(p []byte) (bool, string) {
	if len(p) < soundBody {
		return false, "" // mp4ff refuses it with its reason
	}
	var ext int
	ver := binary.BigEndian.Uint16(p[8:])
	switch ver {
	case 0:
		return false, ""
	case 1:
		ext = soundExt1
	case 2:
		ext = soundExt2
	default:
		return false, fmt.Sprintf("mp4a sound description version %d is not supported", ver)
	}
	if len(p) < soundBody+ext {
		return false, fmt.Sprintf("mp4a sound description version %d shorter than its fields", ver)
	}
	kids := p[soundBody+ext:]
	start, end, ok := findBox(kids, "esds")
	if !ok {
		if ws, we, wok := findBox(kids, "wave"); wok {
			start, end, ok = findBox(kids[ws+8:we], "esds")
			start, end = start+ws+8, end+ws+8
		}
	}
	if !ok {
		return false, fmt.Sprintf("mp4a sound description version %d without esds", ver)
	}
	esds := append([]byte(nil), kids[start:end]...)
	// The esds lies after the version's extra fields, so moving it to
	// offset 28 frees at least those 16 or 36 bytes: the free box fits.
	rest := len(p) - soundBody - len(esds)
	binary.BigEndian.PutUint16(p[8:], 0)
	copy(p[soundBody:], esds)
	free := p[soundBody+len(esds):]
	clear(free)
	binary.BigEndian.PutUint32(free, uint32(rest))
	copy(free[4:], "free")
	return true, ""
}

// findBox returns the offsets of the first box of type typ among the boxes
// of b. The walk stops at the first header that does not fit, as QuickTime
// lists may end with a short terminator.
func findBox(b []byte, typ string) (start, end int, ok bool) {
	for pos := 0; len(b)-pos >= 8; {
		size := int(binary.BigEndian.Uint32(b[pos:]))
		if size < 8 || size > len(b)-pos {
			return 0, 0, false
		}
		if string(b[pos+4:pos+8]) == typ {
			return pos, pos + size, true
		}
		pos += size
	}
	return 0, 0, false
}

// edits is what a track's edit list asks of the file reader.
type edits struct {
	empty   uint64 // the leading empty edits' summed duration, movie timescale
	ignored uint64 // edits after the first non-empty one
}

// trackEdits reads the edit list the way the reader applies it: the leading
// empty edits shift the track, the first non-empty edit's media time is
// subtracted (editTime), and every later edit is ignored. It returns false
// when the empty edits' sum is out of range.
func trackEdits(edts *mp4.EdtsBox) (edits, bool) {
	var e edits
	if edts == nil {
		return e, true
	}
	found := false
	for _, elst := range edts.Elst {
		for _, entry := range elst.Entries {
			switch {
			case found:
				e.ignored++
			case entry.MediaTime >= 0:
				found = true
			default:
				if entry.SegmentDuration > maxMediaTime-e.empty {
					return e, false
				}
				e.empty += entry.SegmentDuration
			}
		}
	}
	return e, true
}
