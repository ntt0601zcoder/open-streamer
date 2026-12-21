package av1

import (
	"errors"
	"fmt"
	"strings"
)

// Colour values the sequence header implies (AV1 6.4.2).
const (
	cpBT709      = 1
	cpUnspecfied = 2
	tcSRGB       = 13
	mcIdentity   = 0
)

// SequenceHeader holds the facts of a sequence header OBU that a container
// and a player need. Level and Tier are those of operating point 0.
type SequenceHeader struct {
	Profile, Level, Tier        uint8 // seq_profile, seq_level_idx[0], seq_tier[0]
	BitDepth                    uint8 // 8, 10 or 12
	Mono, SubX, SubY            bool  // mono_chrome, subsampling_x, subsampling_y
	ChromaPosition              uint8 // chroma_sample_position
	ColorDescription            bool  // color_description_present_flag
	Primaries, Transfer, Matrix uint8 // 2 (unspecified) without a colour description
	FullRange                   bool  // color_range
	Width, Height               int   // max_frame_width_minus_1+1, max_frame_height_minus_1+1
}

// errShort is returned when a field runs past the payload.
var errShort = errors.New("truncated")

// bitReader reads the fields of an OBU payload, MSB first. The first read
// past the end sets err; every later read returns 0.
type bitReader struct {
	b   []byte
	pos int // in bits
	err error
}

// f reads an n-bit unsigned field, f(n) of AV1 4.10.2; n is at most 32.
func (r *bitReader) f(n int) uint32 {
	if r.err != nil {
		return 0
	}
	if n > len(r.b)*8-r.pos {
		r.err = errShort
		return 0
	}
	var v uint32
	for range n {
		v = v<<1 | uint32(r.b[r.pos>>3]>>(7-uint(r.pos&7))&1)
		r.pos++
	}
	return v
}

func (r *bitReader) flag() bool { return r.f(1) == 1 }

// uvlc reads AV1's uvlc() (4.10.3) and discards it.
func (r *bitReader) uvlc() {
	zeros := 0
	for r.err == nil && !r.flag() {
		zeros++
	}
	if zeros < 32 {
		r.f(zeros)
	}
}

// ParseSequenceHeader parses one whole sequence header OBU, with its header
// and size field.
func ParseSequenceHeader(obu []byte) (SequenceHeader, error) {
	h, err := parseSequenceHeader(obu)
	if err != nil {
		return SequenceHeader{}, fmt.Errorf("av1: sequence header: %w", err)
	}
	return h, nil
}

func parseSequenceHeader(obu []byte) (SequenceHeader, error) {
	s, err := one(obu)
	if err != nil {
		return SequenceHeader{}, err
	}
	if s.typ != OBUSequenceHeader {
		return SequenceHeader{}, fmt.Errorf("obu type %d is not a sequence header", s.typ)
	}
	r := &bitReader{b: obu[s.start+s.header : s.end]}
	var h SequenceHeader
	h.Profile = uint8(r.f(3))
	if h.Profile > 2 {
		return SequenceHeader{}, fmt.Errorf("reserved profile %d", h.Profile)
	}
	r.f(1) // still_picture
	reduced := r.flag()
	if reduced {
		h.Level = uint8(r.f(5))
	} else {
		readOperatingPoints(r, &h)
	}
	wBits, hBits := int(r.f(4))+1, int(r.f(4))+1
	h.Width, h.Height = int(r.f(wBits))+1, int(r.f(hBits))+1
	if !reduced {
		if r.flag() { // frame_id_numbers_present_flag
			r.f(4 + 3)
		}
	}
	r.f(3) // use_128x128_superblock, enable_filter_intra, enable_intra_edge_filter
	if !reduced {
		r.f(4) // interintra, masked compound, warped motion, dual filter
		orderHint := r.flag()
		if orderHint {
			r.f(2) // jnt_comp, ref_frame_mvs
		}
		screen := true // seq_choose_screen_content_tools: SELECT
		if !r.flag() {
			screen = r.flag() // seq_force_screen_content_tools
		}
		if screen && !r.flag() { // seq_choose_integer_mv
			r.f(1) // seq_force_integer_mv
		}
		if orderHint {
			r.f(3) // order_hint_bits_minus_1
		}
	}
	r.f(3) // enable_superres, enable_cdef, enable_restoration
	readColorConfig(r, &h)
	r.f(1) // film_grain_params_present
	if r.err != nil {
		return SequenceHeader{}, r.err
	}
	return h, nil
}

// readOperatingPoints reads timing_info, decoder_model_info and the
// operating points of a full header, keeping operating point 0's level and
// tier.
func readOperatingPoints(r *bitReader, h *SequenceHeader) {
	decoderModel, delayLen := false, 0
	if r.flag() { // timing_info_present_flag
		r.f(32) // num_units_in_display_tick
		r.f(32) // time_scale
		if r.flag() {
			r.uvlc() // num_ticks_per_picture_minus_1
		}
		if decoderModel = r.flag(); decoderModel {
			delayLen = int(r.f(5)) + 1
			r.f(32)    // num_units_in_decoding_tick
			r.f(5 + 5) // buffer_removal_time_length_minus_1, frame_presentation_time_length_minus_1
		}
	}
	initialDelay := r.flag()
	count := int(r.f(5)) + 1
	for i := 0; i < count && r.err == nil; i++ {
		r.f(12) // operating_point_idc
		level, tier := uint8(r.f(5)), uint8(0)
		if level > 7 {
			tier = uint8(r.f(1))
		}
		if i == 0 {
			h.Level, h.Tier = level, tier
		}
		if decoderModel && r.flag() {
			r.f(delayLen) // decoder_buffer_delay
			r.f(delayLen) // encoder_buffer_delay
			r.f(1)        // low_delay_mode_flag
		}
		if initialDelay && r.flag() {
			r.f(4) // initial_display_delay_minus_1
		}
	}
}

// readColorConfig reads color_config (AV1 5.5.2).
func readColorConfig(r *bitReader, h *SequenceHeader) {
	high := r.flag()
	h.BitDepth = 8
	switch {
	case h.Profile == 2 && high:
		h.BitDepth = 10
		if r.flag() {
			h.BitDepth = 12
		}
	case high:
		h.BitDepth = 10
	}
	if h.Profile != 1 {
		h.Mono = r.flag()
	}
	h.Primaries, h.Transfer, h.Matrix = cpUnspecfied, cpUnspecfied, cpUnspecfied
	if h.ColorDescription = r.flag(); h.ColorDescription {
		h.Primaries, h.Transfer, h.Matrix = uint8(r.f(8)), uint8(r.f(8)), uint8(r.f(8))
	}
	switch {
	case h.Mono:
		h.FullRange = r.flag()
		h.SubX, h.SubY = true, true
		return
	case h.Primaries == cpBT709 && h.Transfer == tcSRGB && h.Matrix == mcIdentity:
		h.FullRange = true
	default:
		h.FullRange = r.flag()
		switch h.Profile {
		case 0:
			h.SubX, h.SubY = true, true
		case 1:
		default:
			if h.BitDepth == 12 {
				if h.SubX = r.flag(); h.SubX {
					h.SubY = r.flag()
				}
			} else {
				h.SubX = true
			}
		}
		if h.SubX && h.SubY {
			h.ChromaPosition = uint8(r.f(2))
		}
	}
	r.f(1) // separate_uv_delta_q
}

// CodecString is the RFC 6381 string of the AV1 codecs parameter
// (AV1-ISOBMFF "Codecs Parameter String"): the short form
// "av01.P.LLT.DD" when the header has no colour description
// (color_description_present_flag 0), and the long form
// "av01.P.LLT.DD.M.CCC.cp.tc.mc.F" exactly when it has one, as FFmpeg's
// HLS muxer writes it. Never "av01.P.LLT.DD" with partial fields.
func (h SequenceHeader) CodecString() string {
	tier := "M"
	if h.Tier != 0 {
		tier = "H"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "av01.%d.%02d%s.%02d", h.Profile, h.Level, tier, h.BitDepth)
	if h.ColorDescription {
		fmt.Fprintf(&b, ".%d.%d%d%d.%02d.%02d.%02d.%d",
			b01(h.Mono), b01(h.SubX), b01(h.SubY), h.ChromaPosition,
			h.Primaries, h.Transfer, h.Matrix, b01(h.FullRange))
	}
	return b.String()
}

func b01(v bool) int {
	if v {
		return 1
	}
	return 0
}
