package fmp4

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
)

// maxBoxDepth bounds how deep the boxes of one box handed to mp4ff may nest,
// the box itself at depth 1. mp4ff decodes container boxes recursively at
// any depth, so a deep enough nest overflows the goroutine stack, a fatal
// error no recover catches, and a shallower one costs time quadratic in the
// depth. Real files nest about 10 deep (moov, trak, mdia, minf, stbl, stsd,
// encv, sinf, schi, tenc).
const maxBoxDepth = 16

// errBoxDepth reports boxes nested deeper than maxBoxDepth.
var errBoxDepth = fmt.Errorf("boxes nest deeper than %d levels", maxBoxDepth)

// checkDepth walks the boxes of b, one box with everything inside it, the
// way mp4ff descends them, without recursion, and fails when one lies deeper
// than maxBoxDepth. Where mp4ff would fail on a box (a size it refuses, a
// box past the end of b) the walk stops descending there: mp4ff decodes
// nothing past it. A child may run past its parent's end, as mp4ff reads it
// before it compares sizes, but not past b.
func checkDepth(b []byte) error {
	type level struct{ pos, end, depth int }
	stack := make([]level, 1, maxBoxDepth+1)
	stack[0] = level{pos: 0, end: len(b), depth: 1}
	for len(stack) > 0 {
		top := len(stack) - 1
		l := stack[top]
		if l.end-l.pos < 8 {
			stack = stack[:top]
			continue
		}
		size := uint64(binary.BigEndian.Uint32(b[l.pos:]))
		typ := string(b[l.pos+4 : l.pos+8])
		hdr := 8
		switch {
		case size == 1 && typ == "mdat" && len(b)-l.pos >= 16:
			size, hdr = binary.BigEndian.Uint64(b[l.pos+8:]), 16
		case size < 8:
			// mp4ff refuses size 0 and a large size except for mdat;
			// other sizes below 8 are below the header.
			stack = stack[:top]
			continue
		}
		if size < uint64(hdr) || size > uint64(len(b)-l.pos) {
			stack = stack[:top]
			continue
		}
		start, end := l.pos, l.pos+int(size)
		if end >= l.end {
			stack = stack[:top] // mp4ff stops after a child that reaches its parent's end
		} else {
			stack[top].pos = end
		}
		if l.depth > maxBoxDepth {
			return errBoxDepth
		}
		if off, ok := childStart(typ, b[start+hdr:end]); ok && start+hdr+off <= end {
			stack = append(stack, level{pos: start + hdr + off, end: end, depth: l.depth + 1})
		}
	}
	return nil
}

// childOffsets lists the box types mp4ff v0.52.0 decodes child boxes of,
// with where in the payload the children start (meta and stpp: see
// childStart).
var childOffsets = func() map[string]int {
	m := map[string]int{"meta": 4, "stpp": 8}
	for _, typ := range []string{
		"moov", "trak", "mdia", "minf", "stbl", "dinf", "edts", "udta", "mvex", "moof", "traf", "mfra",
		"schi", "sinf", "tref", "ludt", "ilst", "desc", "vttc", "\xa9ART", "\xa9nam", "\xa9too", "\xa9cpy",
	} {
		m[typ] = 0
	}
	// Version and flags plus an entry count, or a sample entry's 8 bytes.
	for _, typ := range []string{"stsd", "dref", "trep", "evte", "wvtt"} {
		m[typ] = 8
	}
	for _, typ := range []string{"ac-3", "ac-4", "ec-3", "enca", "fLaC", "iamf", "mha1", "mha2", "mhm1", "mhm2", "mp4a", "Opus"} {
		m[typ] = 28 // audio sample entry
	}
	for _, typ := range []string{"av01", "avc1", "avc3", "avs3", "encv", "hev1", "hvc1", "vp08", "vp09", "vvc1", "vvi1"} {
		m[typ] = 78 // visual sample entry
	}
	return m
}()

// childStart returns where, in the payload of a box of type typ, mp4ff
// starts decoding child boxes, and false for a box whose payload mp4ff does
// not decode as boxes.
func childStart(typ string, payload []byte) (int, bool) {
	off, ok := childOffsets[typ]
	switch {
	case !ok:
		return 0, false
	case typ == "meta" && bytes.HasPrefix(payload, []byte("hdlr")):
		return 0, true // mp4ff's QuickTime form
	case typ == "stpp":
		// A sample entry's 8 bytes, then up to three zero-terminated strings.
		for range 3 {
			if off >= len(payload) {
				break
			}
			i := bytes.IndexByte(payload[off:], 0)
			if i < 0 {
				return 0, false
			}
			off += i + 1
		}
	}
	return off, true
}

// maxBoxNames bounds how many byte positions of one box handed to mp4ff may
// hold the type of a box mp4ff decodes children of (childOffsets). Some of
// mp4ff's leaf decoders read fewer bytes than their box declares (btrt reads
// 12, pasp 8), and its container decoders then go on inside that box, which
// checkDepth walked over as a leaf; but mp4ff only reads forward, so its
// recursion is never deeper than the number of such types in the bytes,
// whatever a decoder does. The bound leaves room for real files: each track
// of a moov holds about 8 (an encrypted one about 11), so a muxed HLS init of
// many tracks stays far under it, as do the fixtures (at most 23); and
// recursion 1024 deep costs mp4ff about a megabyte of stack (≈1 MiB
// measured at 1019 levels) and no noticeable time, where a million levels
// overflowed the stack and 20,000 took seconds.
const maxBoxNames = 1024

// errBoxNames reports a box holding more than maxBoxNames container types.
var errBoxNames = fmt.Errorf("boxes hold more than %d container box types", maxBoxNames)

// containerNames is childOffsets as big-endian fourccs, and nameFirst their
// first bytes.
var containerNames, nameFirst = func() (map[uint32]bool, [256]bool) {
	m := map[uint32]bool{}
	var first [256]bool
	for typ := range childOffsets {
		m[binary.BigEndian.Uint32([]byte(typ))] = true
		first[typ[0]] = true
	}
	return m, first
}()

// countNames counts the byte positions of b, at any offset, that hold a type
// of childOffsets, and fails past maxBoxNames.
func countNames(b []byte) error {
	if nameCount(b, maxBoxNames) > maxBoxNames {
		return errBoxNames
	}
	return nil
}

// nameCount counts the byte positions of b that hold a type of
// childOffsets, stopping past limit.
func nameCount(b []byte, limit int) int {
	n := 0
	for i := 0; i+4 <= len(b) && n <= limit; i++ {
		if nameFirst[b[i]] && containerNames[binary.BigEndian.Uint32(b[i:])] {
			n++
		}
	}
	return n
}

// checkBox runs countNames and checkDepth over one box handed to mp4ff.
func checkBox(b []byte) error {
	if err := countNames(b); err != nil {
		return err
	}
	return checkDepth(b)
}

// isDepthError reports whether err is a refusal of nested boxes.
func isDepthError(err error) bool { return errors.Is(err, errBoxDepth) || errors.Is(err, errBoxNames) }
