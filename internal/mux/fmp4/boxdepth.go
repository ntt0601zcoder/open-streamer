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

// childStart returns where, in the payload of a box of type typ, mp4ff
// starts decoding child boxes, and false for a box whose payload mp4ff does
// not decode as boxes. It follows mp4ff v0.52.0's decoders.
func childStart(typ string, payload []byte) (int, bool) {
	switch typ {
	case "moov", "trak", "mdia", "minf", "stbl", "dinf", "edts", "udta", "mvex", "moof", "traf", "mfra",
		"schi", "sinf", "tref", "ludt", "ilst", "desc", "vttc", "\xa9ART", "\xa9nam", "\xa9too", "\xa9cpy":
		return 0, true
	case "stsd", "dref", "trep", "evte", "wvtt":
		return 8, true // version and flags plus an entry count, or a sample entry's 8 bytes
	case "meta":
		if bytes.HasPrefix(payload, []byte("hdlr")) {
			return 0, true // mp4ff's QuickTime form
		}
		return 4, true
	case "stpp":
		// A sample entry's 8 bytes, then up to three zero-terminated strings.
		off := 8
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
		return off, true
	case "ac-3", "ac-4", "ec-3", "enca", "fLaC", "iamf", "mha1", "mha2", "mhm1", "mhm2", "mp4a", "Opus":
		return 28, true // audio sample entry
	case "av01", "avc1", "avc3", "avs3", "encv", "hev1", "hvc1", "vp08", "vp09", "vvc1", "vvi1":
		return 78, true // visual sample entry
	}
	return 0, false
}

// isDepthError reports whether err is a refusal of nested boxes.
func isDepthError(err error) bool { return errors.Is(err, errBoxDepth) }
