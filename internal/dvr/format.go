package dvr

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
)

// The record bodies (R-DV7). *_us are Unix microseconds; start, dur, end, anchor and first are 90 kHz ticks;
// a part's earliest and dur are in its track's timescale.
type periodRec struct {
	ID      uint32 `json:"id"`
	Session uint64 `json:"session"`
	WallUS  int64  `json:"wall_us"` // the wall at Anchor, as the epoch has it, plus R-DV10's shortfall
	Anchor  int64  `json:"anchor"`  // the hub anchor's stream time
	First   int64  `json:"first"`   // the smallest earliest time over the parts of the period's first recorded segment, in 90 kHz ticks (R-DV10)
	Target  int64  `json:"target"`  // of its first segment (segRec.Target)
	ABR     bool   `json:"abr,omitempty"`
}

// trackRec is a track of a period: its codec, its timescale and where its init is in .dat. Name is not checked when
// it is read: whoever shows it must, and a label this build finds odd never makes a good record torn, which would cut
// the recording there.
type trackRec struct {
	Period uint32 `json:"period"`
	Track  int    `json:"track"`
	Kind   string `json:"kind"`            // "video" or "audio"
	Name   string `json:"name,omitempty"`  // the label of the ladder's rendition (Session.Labels); "" for audio, without a ladder, and before it existed
	Codec  string `json:"codec,omitempty"` // RFC 6381; "" when it could not be built
	H264   bool   `json:"h264,omitempty"`  // the codec is H.264 (EXT-X-INDEPENDENT-SEGMENTS)
	IDR    bool   `json:"idr,omitempty"`   // every key starts a closed GOP, whatever the codec: an encoded rung (Session.EncodedKeys)
	Scale  uint32 `json:"scale"`
	Width  int    `json:"w,omitempty"`
	Height int    `json:"h,omitempty"`
	Rate   int    `json:"rate,omitempty"`
	Chans  int    `json:"ch,omitempty"`
	Init   span   `json:"init"`
}

// span is a run of bytes in a chunk's .dat and their CRC-32 (IEEE).
type span struct {
	Off int64  `json:"off"`
	Len int64  `json:"len"`
	CRC uint32 `json:"crc"`
}

// partRec is one track's part of a segment.
type partRec struct {
	Track    int    `json:"track"`
	N        uint64 `json:"n"`
	R        string `json:"r,omitempty"` // the HLS rendition, "v0", "v1", … or "a0"; "" for none (R-DV12)
	Data     span   `json:"data"`
	Earliest uint64 `json:"earliest"`
	Dur      uint64 `json:"dur"`
	Open     bool   `json:"open,omitempty"` // it starts on an H.264 picture that is no IDR (live.CMAFPart.OpenGOP)
}

// mapRef names the init of a rendition's latest part: a gap entry's map.
type mapRef struct {
	Period uint32 `json:"period"`
	Track  int    `json:"track"`
}

// segRec is one recorded segment.
type segRec struct {
	Seq    uint64            `json:"seq"`
	Period uint32            `json:"period"`
	Disc   bool              `json:"disc,omitempty"`
	Forced bool              `json:"forced,omitempty"`
	Start  int64             `json:"start"`
	Dur    int64             `json:"dur"`
	Target int64             `json:"target,omitempty"` // the segment target, when it is not the period's (Feed.SetTarget)
	End    int64             `json:"end"`
	DSeq   uint64            `json:"dseq"` // discontinuity segments recorded before this one
	Parts  []partRec         `json:"parts"`
	Gaps   map[string]mapRef `json:"gaps,omitempty"` // per known rendition without a part here: its map (R-DV12)
}

// rangeRec is one recorded wall interval of a chunk: media from FromUS to ToUS with no hole over 1 s (R-DV23's
// rule, addRange). No reason is kept for the time between two ranges: the user's decision.
type rangeRec struct {
	FromUS int64 `json:"from_us"`
	ToUS   int64 `json:"to_us"`
}

// headerRec is a chunk's first record: the format version and the chunk's first seq.
type headerRec struct {
	V     int    `json:"v"`
	First uint64 `json:"first"`
}

const formatVersion = 1 // a new record kind raises it (R-DV7)

var errNewer = errors.New("dvr: open: the recording was written by a newer version")

// errTorn is a record that is cut, fails its CRC, is not a known kind, or breaks a rule of the records before it.
var errTorn = errors.New("dvr: chunk: torn record")

// The framing of a record (R-DV7).
const (
	recHead = 8       // length and CRC
	minBody = 2       // "{}"
	maxBody = 1 << 20 // 1 MiB

	// maxTokens bounds the '{', '[' and ',' in a body, so the objects, arrays and elements a decode allocates: a
	// segment of a 64-track ladder with a gap map for each has under 900 (about 10 per part, 3 per gap entry).
	maxTokens = 4096
)

// tokens counts the bytes of a JSON body that open an object or an array or separate two elements or fields:
// what bounds the values a decode of it allocates, whatever their kind. Bytes inside strings count too, so the
// count is never below the real one.
func tokens(body []byte) int {
	n := 0
	for _, c := range body {
		if c == '{' || c == '[' || c == ',' {
			n++
		}
	}
	return n
}

// The kinds of version 1, by "t".
const (
	kindHeader  = 'h'
	kindPeriod  = 'p'
	kindTrack   = 'k'
	kindSegment = 's'
	kindSync    = 'y'
)

// record is one decoded record: its kind and the body of that kind. Only the field of its kind is set.
type record struct {
	kind byte
	h    headerRec
	p    periodRec
	k    trackRec
	s    segRec
}

// body returns the value whose JSON is the record's body: its own fields and "t".
func (r *record) body() (any, error) {
	type t struct {
		T string `json:"t"`
	}
	switch r.kind {
	case kindHeader:
		return struct {
			T string `json:"t"`
			headerRec
		}{"h", r.h}, nil
	case kindPeriod:
		return struct {
			T string `json:"t"`
			periodRec
		}{"p", r.p}, nil
	case kindTrack:
		return struct {
			T string `json:"t"`
			trackRec
		}{"k", r.k}, nil
	case kindSegment:
		return struct {
			T string `json:"t"`
			segRec
		}{"s", r.s}, nil
	case kindSync:
		return t{"y"}, nil
	}
	return nil, errors.New("dvr: chunk: encode: unknown record kind")
}

// encodeRecord returns the record framed: length, CRC and JSON body. A body the reader would refuse (over 1 MiB,
// or over maxTokens) is refused here, so the writer never writes a record that makes recovery cut the chunk.
func encodeRecord(r *record) ([]byte, error) {
	v, err := r.body()
	if err != nil {
		return nil, err
	}
	body, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("dvr: chunk: encode: %w", err)
	}
	switch {
	case len(body) > maxBody:
		return nil, errors.New("dvr: chunk: encode: a record over 1 MiB")
	case tokens(body) > maxTokens:
		return nil, errors.New("dvr: chunk: encode: a record of too many values")
	}
	return frame(body), nil
}

// frame prefixes a body with its length and CRC.
func frame(body []byte) []byte {
	out := make([]byte, recHead+len(body))
	binary.BigEndian.PutUint32(out, uint32(len(body))) // at most maxBody: the callers check it
	binary.BigEndian.PutUint32(out[4:], crc32.ChecksumIEEE(body))
	copy(out[recHead:], body)
	return out
}

// decodeBody decodes a body whose framing and CRC are good. A body that is not a JSON object of a known kind, or
// whose fields do not decode, is errTorn. Unknown fields are ignored: a new field needs no version (R-DV7).
func decodeBody(body []byte) (record, error) {
	// Decoding allocates far more than the body for many small values (1 MiB of "{}," is 120 MiB of parts, of
	// "1," 266 MiB before it fails): a body is refused before it is decoded when it could hold more values than
	// any record of a real recording.
	if tokens(body) > maxTokens {
		return record{}, errTorn
	}
	r := record{}
	if len(body) >= 9 && string(body[:6]) == `{"t":"` && body[7] == '"' && (body[8] == ',' || body[8] == '}') {
		r.kind = body[6] // as encodeRecord writes it: "t" first; the decode below still checks the whole body
	} else {
		var probe struct {
			T string `json:"t"`
		}
		if err := json.Unmarshal(body, &probe); err != nil || len(probe.T) != 1 {
			return record{}, errTorn
		}
		r.kind = probe.T[0]
	}
	var dst any
	switch r.kind {
	case kindHeader:
		// The version first: a newer build may have changed the other fields, and its chunk must be left as it
		// is (errNewer), never taken for a torn one.
		var v struct {
			V int `json:"v"`
		}
		if err := json.Unmarshal(body, &v); err != nil {
			return record{}, errTorn
		}
		if v.V > formatVersion {
			r.h.V = v.V
			return r, nil
		}
		dst = &r.h
	case kindPeriod:
		dst = &r.p
	case kindTrack:
		dst = &r.k
	case kindSegment:
		dst = &r.s
	case kindSync:
		dst = &struct{}{}
	default:
		return record{}, errTorn
	}
	if err := json.Unmarshal(body, dst); err != nil {
		return record{}, errTorn
	}
	return r, nil
}

// recReader reads framed records from the start of a file of a known size. It never allocates more for one record
// than its body's length, which is at most maxBody and at most what is left of the file.
type recReader struct {
	r    *bufio.Reader
	off  int64 // the offset of the next record
	size int64
	head [recHead]byte
	buf  []byte
}

func newRecReader(ra io.ReaderAt, size int64) *recReader {
	return &recReader{r: bufio.NewReaderSize(io.NewSectionReader(ra, 0, size), 64<<10), size: size}
}

// next reads the record at off and moves past it. At the end of the file it returns io.EOF; for a torn record,
// errTorn, and off stays at that record's start; a read error is returned as it is.
func (rr *recReader) next() (record, error) {
	left := rr.size - rr.off
	if left == 0 {
		return record{}, io.EOF
	}
	if left < recHead {
		return record{}, errTorn
	}
	if _, err := io.ReadFull(rr.r, rr.head[:]); err != nil {
		return record{}, fmt.Errorf("dvr: chunk: read: %w", noPath(err))
	}
	n := int64(binary.BigEndian.Uint32(rr.head[:4]))
	if n < minBody || n > maxBody || n > left-recHead {
		return record{}, errTorn
	}
	if int64(cap(rr.buf)) < n {
		rr.buf = make([]byte, n)
	}
	body := rr.buf[:n]
	if _, err := io.ReadFull(rr.r, body); err != nil {
		return record{}, fmt.Errorf("dvr: chunk: read: %w", noPath(err))
	}
	if crc32.ChecksumIEEE(body) != binary.BigEndian.Uint32(rr.head[4:]) {
		return record{}, errTorn
	}
	r, err := decodeBody(body)
	if err != nil {
		return record{}, err
	}
	rr.off += recHead + n
	return r, nil
}
