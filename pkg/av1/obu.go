package av1

import (
	"errors"
	"fmt"
)

// OBU types (AV1 6.2.2). Types 0 and 9 to 14 are reserved.
const (
	OBUSequenceHeader       uint8 = 1
	OBUTemporalDelimiter    uint8 = 2
	OBUFrameHeader          uint8 = 3
	OBUTileGroup            uint8 = 4
	OBUMetadata             uint8 = 5
	OBUFrame                uint8 = 6
	OBURedundantFrameHeader uint8 = 7
	OBUTileList             uint8 = 8
	OBUPadding              uint8 = 15
)

// maxLEB128Bytes is the longest leb128() the specification allows (4.10.5).
const maxLEB128Bytes = 8

// OBU is one OBU of a temporal unit in the low-overhead format: Data is
// the whole OBU (header, extension and size field included) and aliases
// the input.
type OBU struct {
	Type uint8
	Data []byte
}

// obuSpan is where one OBU lies in its input.
type obuSpan struct {
	typ           uint8
	start, header int // header: the length of the header, extension and size field
	end           int
}

// next reads the OBU at off: its type, the length of its header and size
// field, and its end.
func next(b []byte, off int) (obuSpan, error) {
	s := obuSpan{start: off}
	h := b[off]
	if h&0x80 != 0 {
		return s, fmt.Errorf("obu at %d: forbidden bit set", off)
	}
	s.typ = h >> 3 & 0x0f
	if s.typ == 0 || (s.typ >= 9 && s.typ <= 14) {
		return s, fmt.Errorf("obu at %d: reserved type %d", off, s.typ)
	}
	if h&0x02 == 0 {
		return s, fmt.Errorf("obu at %d: no size field", off)
	}
	p := off + 1
	if h&0x04 != 0 {
		p++ // obu_extension_header
	}
	var size uint64
	for i := 0; ; i++ {
		if i == maxLEB128Bytes {
			return s, fmt.Errorf("obu at %d: size field longer than %d bytes", off, maxLEB128Bytes)
		}
		if p >= len(b) {
			return s, fmt.Errorf("obu at %d: truncated header", off)
		}
		c := b[p]
		p++
		size |= uint64(c&0x7f) << (7 * i)
		if c&0x80 == 0 {
			break
		}
	}
	if size > 1<<32-1 {
		return s, fmt.Errorf("obu at %d: size %d above 2^32 - 1", off, size)
	}
	if size > uint64(len(b)-p) {
		return s, fmt.Errorf("obu at %d: size %d past the end", off, size)
	}
	s.header = p - off
	s.end = p + int(size)
	return s, nil
}

// Split cuts a temporal unit into its OBUs. Every OBU must carry
// obu_has_size_field; a size past the end, a forbidden bit or a
// reserved type is an error. It allocates only the returned slice, one
// entry per OBU found, and never from a size read from the input.
func Split(tu []byte) ([]OBU, error) {
	n := 0
	for off := 0; off < len(tu); n++ {
		s, err := next(tu, off)
		if err != nil {
			return nil, fmt.Errorf("av1: split: %w", err)
		}
		off = s.end
	}
	if n == 0 {
		return nil, nil
	}
	out := make([]OBU, 0, n)
	for off := 0; off < len(tu); {
		s, _ := next(tu, off) // checked above
		out = append(out, OBU{Type: s.typ, Data: tu[off:s.end:s.end]})
		off = s.end
	}
	return out, nil
}

// one returns the span of b when b is exactly one OBU.
func one(b []byte) (obuSpan, error) {
	if len(b) == 0 {
		return obuSpan{}, errors.New("empty")
	}
	s, err := next(b, 0)
	if err != nil {
		return s, err
	}
	if s.end != len(b) {
		return s, fmt.Errorf("%d bytes after the obu", len(b)-s.end)
	}
	return s, nil
}
