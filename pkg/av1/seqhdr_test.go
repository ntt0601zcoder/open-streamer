package av1_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

// fixtureLevel is the fixture's seq_level_idx[0], as
// `ffprobe -v error -show_entries stream=level testdata/fixtures/av1_320.obu`
// prints it (level=0, AV1 level 2.0).
const fixtureLevel = 0

// bitWriter writes the fields of a test sequence header, MSB first.
type bitWriter struct {
	b []byte
	n int // bits written
}

func (w *bitWriter) put(v uint64, bits int) {
	for i := bits - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.b[len(w.b)-1] |= 0x80 >> uint(w.n%8)
		}
		w.n++
	}
}

func (w *bitWriter) flag(v bool) {
	if v {
		w.put(1, 1)
	} else {
		w.put(0, 1)
	}
}

// uvlc writes v as AV1's uvlc() (4.10.3).
func (w *bitWriter) uvlc(v uint64) {
	v++
	n := 0
	for v>>uint(n+1) != 0 {
		n++
	}
	w.put(0, n)
	w.put(1, 1)
	w.put(v-1<<uint(n), n)
}

// op is one operating point of a built header.
type op struct {
	idc          uint64
	level, tier  uint64
	decoderModel bool
	initDelay    bool
}

// shSpec describes a sequence header to build. Zero values give a small
// 8-bit 4:2:0 profile 0 header without timing info.
type shSpec struct {
	profile               uint64
	still, reduced        bool
	timing, equalPic      bool
	decoderModel          bool
	initialDelay          bool
	ops                   []op
	level                 uint64 // reduced only
	widthBits, heightBits int
	width, height         uint64
	frameIDs              bool
	orderHint             bool
	screenChoose          bool
	screenForce           bool
	integerMVChoose       bool
	highBitDepth, twelve  bool
	mono                  bool
	colorDesc             bool
	primaries, tc, mc     uint64
	fullRange             bool
	subX, subY            bool // profile 2 at 12 bits only
	chromaPos             uint64
	noTrailing            bool
	extension             bool
}

// build writes the spec as a whole SH OBU with a size field.
func (s shSpec) build() []byte {
	w := &bitWriter{}
	w.put(s.profile, 3)
	w.flag(s.still)
	w.flag(s.reduced)
	if s.reduced {
		w.put(s.level, 5)
	} else {
		w.flag(s.timing)
		if s.timing {
			w.put(1, 32)
			w.put(25, 32)
			w.flag(s.equalPic)
			if s.equalPic {
				w.uvlc(0)
			}
			w.flag(s.decoderModel)
			if s.decoderModel {
				w.put(9, 5) // buffer_delay_length_minus_1: 10 bits
				w.put(1, 32)
				w.put(4, 5)
				w.put(4, 5)
			}
		}
		w.flag(s.initialDelay)
		ops := s.ops
		if len(ops) == 0 {
			ops = []op{{}}
		}
		w.put(uint64(len(ops)-1), 5)
		for _, o := range ops {
			w.put(o.idc, 12)
			w.put(o.level, 5)
			if o.level > 7 {
				w.put(o.tier, 1)
			}
			if s.timing && s.decoderModel {
				w.flag(o.decoderModel)
				if o.decoderModel {
					w.put(100, 10)
					w.put(200, 10)
					w.put(0, 1)
				}
			}
			if s.initialDelay {
				w.flag(o.initDelay)
				if o.initDelay {
					w.put(3, 4)
				}
			}
		}
	}
	wb, hb := s.widthBits, s.heightBits
	if wb == 0 {
		wb, hb = 9, 8
	}
	wd, ht := s.width, s.height
	if wd == 0 {
		wd, ht = 320, 240
	}
	w.put(uint64(wb-1), 4)
	w.put(uint64(hb-1), 4)
	w.put(wd-1, wb)
	w.put(ht-1, hb)
	if !s.reduced {
		w.flag(s.frameIDs)
		if s.frameIDs {
			w.put(5, 4)
			w.put(2, 3)
		}
	}
	w.put(0, 3) // 128x128 superblock, filter intra, intra edge filter
	if !s.reduced {
		w.put(0, 4) // interintra, masked, warped, dual filter
		w.flag(s.orderHint)
		if s.orderHint {
			w.put(0, 2) // jnt_comp, ref_frame_mvs
		}
		w.flag(s.screenChoose)
		if !s.screenChoose {
			w.flag(s.screenForce)
		}
		if s.screenChoose || s.screenForce {
			w.flag(s.integerMVChoose)
			if !s.integerMVChoose {
				w.put(0, 1)
			}
		}
		if s.orderHint {
			w.put(6, 3)
		}
	}
	w.put(0, 3) // superres, cdef, restoration
	// color_config
	w.flag(s.highBitDepth)
	bitDepth := 8
	if s.profile == 2 && s.highBitDepth {
		w.flag(s.twelve)
		bitDepth = 10
		if s.twelve {
			bitDepth = 12
		}
	} else if s.highBitDepth {
		bitDepth = 10
	}
	if s.profile != 1 {
		w.flag(s.mono)
	}
	w.flag(s.colorDesc)
	cp, tc, mc := uint64(2), uint64(2), uint64(2)
	if s.colorDesc {
		cp, tc, mc = s.primaries, s.tc, s.mc
		w.put(cp, 8)
		w.put(tc, 8)
		w.put(mc, 8)
	}
	switch {
	case s.mono:
		w.flag(s.fullRange)
	case cp == 1 && tc == 13 && mc == 0:
	default:
		w.flag(s.fullRange)
		subX, subY := true, true
		switch s.profile {
		case 0:
		case 1:
			subX, subY = false, false
		default:
			if bitDepth == 12 {
				subX, subY = s.subX, s.subY
				w.flag(subX)
				if subX {
					w.flag(subY)
				}
			} else {
				subX, subY = true, false
			}
		}
		if subX && subY {
			w.put(s.chromaPos, 2)
		}
	}
	if !s.mono {
		w.put(0, 1) // separate_uv_delta_q
	}
	w.put(0, 1) // film_grain_params_present
	if !s.noTrailing {
		w.put(1, 1) // trailing one bit, then zeros to the byte
	}
	payload := w.b
	out := make([]byte, 0, 2+maxLEB+len(payload))
	if s.extension {
		out = append(out, 0x0e, 0x00)
	} else {
		out = append(out, 0x0a)
	}
	out = append(out, leb128(uint64(len(payload)))...)
	return append(out, payload...)
}

// maxLEB is the longest leb128 the builder writes for a payload size.
const maxLEB = 8

func leb128(v uint64) []byte {
	var out []byte
	for {
		b := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			out = append(out, b|0x80)
			continue
		}
		return append(out, b)
	}
}

func TestParseSequenceHeaderFixture(t *testing.T) {
	h, err := av1.ParseSequenceHeader(fixtureSH(t))
	require.NoError(t, err)
	assert.Equal(t, uint8(0), h.Profile)
	assert.Equal(t, uint8(fixtureLevel), h.Level)
	assert.Equal(t, uint8(0), h.Tier)
	assert.Equal(t, uint8(8), h.BitDepth)
	assert.False(t, h.Mono)
	assert.True(t, h.SubX)
	assert.True(t, h.SubY)
	assert.Equal(t, 320, h.Width)
	assert.Equal(t, 240, h.Height)
	// ffprobe -show_entries stream=color_primaries prints "unknown".
	assert.False(t, h.ColorDescription)
}

func TestParseSequenceHeaderBuilt(t *testing.T) {
	tests := []struct {
		name string
		spec shSpec
		want av1.SequenceHeader
	}{
		{
			name: "plain",
			spec: shSpec{},
			want: av1.SequenceHeader{BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "reduced still picture",
			spec: shSpec{still: true, reduced: true, level: 9},
			want: av1.SequenceHeader{Level: 9, BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "timing, decoder model, display delay, operating points",
			spec: shSpec{
				timing: true, equalPic: true, decoderModel: true, initialDelay: true,
				ops: []op{
					{idc: 0x103, level: 12, tier: 1, decoderModel: true, initDelay: true},
					{idc: 0x101, level: 5, initDelay: false},
				},
			},
			want: av1.SequenceHeader{Level: 12, Tier: 1, BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "timing without equal pictures or decoder model",
			spec: shSpec{timing: true, ops: []op{{level: 8}}},
			want: av1.SequenceHeader{Level: 8, BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "frame ids, order hint, screen content chosen",
			spec: shSpec{frameIDs: true, orderHint: true, screenChoose: true},
			want: av1.SequenceHeader{BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "screen content forced, integer mv chosen",
			spec: shSpec{screenForce: true, integerMVChoose: true},
			want: av1.SequenceHeader{BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "10-bit, colour description, full range, chroma position",
			spec: shSpec{highBitDepth: true, colorDesc: true, primaries: 9, tc: 16, mc: 9, fullRange: true, chromaPos: 1},
			want: av1.SequenceHeader{
				BitDepth: 10, SubX: true, SubY: true, ChromaPosition: 1, ColorDescription: true,
				Primaries: 9, Transfer: 16, Matrix: 9, FullRange: true, Width: 320, Height: 240,
			},
		},
		{
			name: "monochrome",
			spec: shSpec{mono: true, fullRange: true},
			want: av1.SequenceHeader{BitDepth: 8, Mono: true, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, FullRange: true, Width: 320, Height: 240},
		},
		{
			name: "profile 1, 4:4:4",
			spec: shSpec{profile: 1},
			want: av1.SequenceHeader{Profile: 1, BitDepth: 8, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "sRGB identity: 4:4:4 and full range implied",
			spec: shSpec{profile: 1, colorDesc: true, primaries: 1, tc: 13, mc: 0},
			want: av1.SequenceHeader{Profile: 1, BitDepth: 8, ColorDescription: true, Primaries: 1, Transfer: 13, Matrix: 0, FullRange: true, Width: 320, Height: 240},
		},
		{
			name: "profile 2, 10-bit 4:2:2",
			spec: shSpec{profile: 2, highBitDepth: true},
			want: av1.SequenceHeader{Profile: 2, BitDepth: 10, SubX: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "profile 2, 12-bit 4:2:0",
			spec: shSpec{profile: 2, highBitDepth: true, twelve: true, subX: true, subY: true, chromaPos: 2},
			want: av1.SequenceHeader{Profile: 2, BitDepth: 12, SubX: true, SubY: true, ChromaPosition: 2, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "profile 2, 12-bit 4:4:4",
			spec: shSpec{profile: 2, highBitDepth: true, twelve: true},
			want: av1.SequenceHeader{Profile: 2, BitDepth: 12, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "profile 2, 8-bit",
			spec: shSpec{profile: 2},
			want: av1.SequenceHeader{Profile: 2, BitDepth: 8, SubX: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "largest sides",
			spec: shSpec{widthBits: 16, heightBits: 16, width: 65536, height: 65536},
			want: av1.SequenceHeader{BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 65536, Height: 65536},
		},
		{
			name: "extension byte",
			spec: shSpec{extension: true},
			want: av1.SequenceHeader{BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
		{
			name: "no trailing bits",
			spec: shSpec{noTrailing: true},
			want: av1.SequenceHeader{BitDepth: 8, SubX: true, SubY: true, Primaries: 2, Transfer: 2, Matrix: 2, Width: 320, Height: 240},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := av1.ParseSequenceHeader(tt.spec.build())
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestParseSequenceHeaderErrors(t *testing.T) {
	sh := shSpec{}.build()
	tests := map[string][]byte{
		"empty":              nil,
		"temporal delimiter": {0x12, 0x00},
		"two obus":           append(append([]byte{}, sh...), 0x12, 0x00),
		"not an obu":         {0x0a},
		"profile 3":          shSpec{profile: 3}.build(),
		"profile 7":          shSpec{profile: 7}.build(),
		"short header":       {0x0a, 0x01, 0x00},
	}
	for name, in := range tests {
		t.Run(name, func(t *testing.T) {
			_, err := av1.ParseSequenceHeader(in)
			require.Error(t, err)
			assert.Contains(t, err.Error(), "av1: sequence header:")
		})
	}
	// Every truncation of a valid header fails: the parser never reads
	// past the OBU's payload.
	full := shSpec{
		timing: true, equalPic: true, decoderModel: true, initialDelay: true,
		ops:      []op{{level: 12, tier: 1, decoderModel: true, initDelay: true}},
		frameIDs: true, orderHint: true, colorDesc: true, primaries: 1, tc: 1, mc: 1,
	}.build()
	for n := 2; n < len(full)-1; n++ {
		cut := append([]byte{0x0a}, leb128(uint64(n-2))...)
		cut = append(cut, full[2:n]...)
		if _, err := av1.ParseSequenceHeader(cut); err == nil {
			t.Errorf("a payload cut to %d bytes parsed", n-2)
		}
	}
}

func TestCodecStringShort(t *testing.T) {
	h, err := av1.ParseSequenceHeader(fixtureSH(t))
	require.NoError(t, err)
	require.False(t, h.ColorDescription)
	assert.Equal(t, "av01.0.00M.08", h.CodecString())

	// The flag alone decides the form: full range or 4:4:4 without a
	// colour description is still the short form.
	assert.Equal(t, "av01.0.05M.08", av1.SequenceHeader{Level: 5, BitDepth: 8, FullRange: true, SubX: true, SubY: true}.CodecString())
	assert.Equal(t, "av01.1.13H.10", av1.SequenceHeader{Profile: 1, Level: 13, Tier: 1, BitDepth: 10}.CodecString())
	assert.Equal(t, "av01.2.31M.12", av1.SequenceHeader{Profile: 2, Level: 31, BitDepth: 12, Mono: true}.CodecString())
}

func TestCodecStringLong(t *testing.T) {
	h := av1.SequenceHeader{
		Level: 8, BitDepth: 10, SubX: true, SubY: true,
		ColorDescription: true, Primaries: 9, Transfer: 16, Matrix: 9,
	}
	assert.Equal(t, "av01.0.08M.10.0.110.09.16.09.0", h.CodecString())

	// The long form though every value is a default.
	h = av1.SequenceHeader{
		Level: 8, BitDepth: 8, SubX: true, SubY: true,
		ColorDescription: true, Primaries: 1, Transfer: 1, Matrix: 1,
	}
	assert.Equal(t, "av01.0.08M.08.0.110.01.01.01.0", h.CodecString())

	h = av1.SequenceHeader{
		Profile: 1, Level: 12, Tier: 1, BitDepth: 8, Mono: false,
		ChromaPosition: 0, ColorDescription: true, Primaries: 1, Transfer: 13, Matrix: 0, FullRange: true,
	}
	assert.Equal(t, "av01.1.12H.08.0.000.01.13.00.1", h.CodecString())

	h = av1.SequenceHeader{
		Level: 4, BitDepth: 8, Mono: true, SubX: true, SubY: true, ChromaPosition: 2,
		ColorDescription: true, Primaries: 6, Transfer: 6, Matrix: 6,
	}
	assert.Equal(t, "av01.0.04M.08.1.112.06.06.06.0", h.CodecString())

	// Parsed and printed: the built header round-trips into the long form.
	got, err := av1.ParseSequenceHeader(shSpec{
		ops: []op{{level: 8}}, highBitDepth: true, colorDesc: true, primaries: 9, tc: 16, mc: 9,
	}.build())
	require.NoError(t, err)
	assert.Equal(t, "av01.0.08M.10.0.110.09.16.09.0", got.CodecString())
}

func FuzzParseSequenceHeader(f *testing.F) {
	sh := fixtureSH(f)
	f.Add(sh)
	for n := 1; n < len(sh); n++ {
		f.Add(sh[:n])
	}
	f.Add(shSpec{
		timing: true, equalPic: true, decoderModel: true, initialDelay: true,
		ops:      []op{{level: 12, tier: 1, decoderModel: true, initDelay: true}},
		frameIDs: true, orderHint: true, screenChoose: true,
		profile: 2, highBitDepth: true, twelve: true, subX: true, subY: true,
	}.build())
	f.Fuzz(func(t *testing.T, b []byte) {
		h, err := av1.ParseSequenceHeader(b)
		if err != nil {
			return
		}
		if h.BitDepth != 8 && h.BitDepth != 10 && h.BitDepth != 12 {
			t.Fatalf("bit depth %d", h.BitDepth)
		}
		if h.Width < 1 || h.Width > 65536 || h.Height < 1 || h.Height > 65536 {
			t.Fatalf("size %dx%d", h.Width, h.Height)
		}
		_ = h.CodecString()
	})
}
