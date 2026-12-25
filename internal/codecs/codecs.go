// Package codecs is the one table of the video codecs a rendition encodes
// (D4 of the v2.0.1 rendition amendment): for each codec its name, its
// encoders and their libav names, presets, profiles, levels and their
// limits (FitLevel), whether it takes B-frames, its minimum side, its
// maximum bitrate and its bit depth. The stream spec, the
// transcoder host and the child read it, so that what the config accepts is
// what the child opens. It is pure Go, imports only internal/media, and
// starts no goroutines. Every list it returns is a copy.
package codecs

import (
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// The codec names of a rendition's codec field, as media.Codec.String gives
// them.
const (
	H264 = "h264"
	H265 = "h265"
	AV1  = "av1"
)

// The encoder names of a rendition's encoder field.
const (
	EncX264   = "x264"
	EncX265   = "x265"
	EncSVTAV1 = "svtav1"
	EncNVENC  = "nvenc"
)

// MaxFPS is the highest framerate a rendition may ask for.
const MaxFPS = 120

// MaxBFrames is the most consecutive B-frames a rendition may ask for: the
// most the transcoder's fixed delay covers.
const MaxBFrames = 3

// DefaultBFrames is the consecutive B-frames of a rendition that asks for
// no number, where its codec and profile take them (BFrames).
const DefaultBFrames = 2

// MaxGainTenths is the most gain, up or down, on a ladder's audio, in
// tenths of a dB.
const MaxGainTenths = 300

// MaxKeyframeSec is the longest keyframe interval, in seconds.
const MaxKeyframeSec = 10

var (
	// x264Presets are libx264's presets, and libx265's: every one of both.
	x264Presets  = []string{"ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow", "placebo"}
	nvencPresets = []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7"}
	svtPresets   = []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13"}
)

// codec is one row of the table.
type codec struct {
	name     string
	software string // the default encoder
	swLib    string // its libav name
	nvLib    string // the NVENC encoder's libav name
	swPreset []string
	swDflt   string // the software encoder's default preset
	profiles []string
	levels   []string
	bframes  bool // false: the codec takes no B-frames in any profile
	minSide  int
}

var (
	h264 = codec{
		name: H264, software: EncX264, swLib: "libx264", nvLib: "h264_nvenc",
		swPreset: x264Presets, swDflt: "veryfast",
		profiles: []string{"high", "main", "baseline"},
		levels:   []string{"3.0", "3.1", "3.2", "4.0", "4.1", "4.2", "5.0", "5.1", "5.2"},
		bframes:  true, minSide: 2,
	}
	h265 = codec{
		name: H265, software: EncX265, swLib: "libx265", nvLib: "hevc_nvenc",
		swPreset: x264Presets, swDflt: "veryfast",
		profiles: []string{"main", "main10"},
		levels:   []string{"3.0", "3.1", "4.0", "4.1", "5.0", "5.1", "5.2", "6.0", "6.1", "6.2"},
		bframes:  true, minSide: 64,
	}
	av1 = codec{
		name: AV1, software: EncSVTAV1, swLib: "libsvtav1", nvLib: "av1_nvenc",
		swPreset: svtPresets, swDflt: "10",
		profiles: []string{"main"},
		minSide:  64,
	}
)

// row returns the table's row of c, or nil for a codec that is no video
// codec of a rendition.
func row(c media.Codec) *codec {
	switch c {
	case media.CodecH264:
		return &h264
	case media.CodecH265:
		return &h265
	case media.CodecAV1:
		return &av1
	case media.CodecAAC:
		return nil
	default:
		return nil
	}
}

// Of returns the codec a rendition's codec field names: "" and "h264" are
// H.264, "h265" H.265 and "av1" AV1. Any other name is not a codec.
func Of(name string) (media.Codec, bool) {
	switch name {
	case "", H264:
		return media.CodecH264, true
	case H265:
		return media.CodecH265, true
	case AV1:
		return media.CodecAV1, true
	default:
		return 0, false
	}
}

// Name returns the name of a video codec, "h264", "h265" or "av1", and ""
// for any other codec.
func Name(c media.Codec) string {
	if r := row(c); r != nil {
		return r.name
	}
	return ""
}

// Software returns the name of c's software encoder: EncX264, EncX265 or
// EncSVTAV1. It is also the encoder an empty encoder field means, and the
// one an NVENC rung falls back to.
func Software(c media.Codec) string {
	if r := row(c); r != nil {
		return r.software
	}
	return ""
}

// Encoders returns the encoders of c, its software encoder first.
func Encoders(c media.Codec) []string {
	if r := row(c); r != nil {
		return []string{r.software, EncNVENC}
	}
	return nil
}

// Presets returns the presets of the encoder enc for c, in order from the
// fastest (x264, x265, NVENC) or, for SVT-AV1, from the slowest. An empty
// enc is c's software encoder. An encoder that is not one of c's has none.
func Presets(c media.Codec, enc string) []string {
	r := row(c)
	switch {
	case r == nil:
		return nil
	case enc == "" || enc == r.software:
		return slices.Clone(r.swPreset)
	case enc == EncNVENC:
		return slices.Clone(nvencPresets)
	default:
		return nil
	}
}

// DefaultPreset returns the preset the encoder enc of c uses when a
// rendition names none: "veryfast" for x264 and x265, "10" for SVT-AV1,
// "p4" for NVENC. An empty enc is c's software encoder.
func DefaultPreset(c media.Codec, enc string) string {
	r := row(c)
	switch {
	case r == nil:
		return ""
	case enc == "" || enc == r.software:
		return r.swDflt
	case enc == EncNVENC:
		return "p4"
	default:
		return ""
	}
}

// Profiles returns the profiles of c, its default first.
func Profiles(c media.Codec) []string {
	if r := row(c); r != nil {
		return slices.Clone(r.profiles)
	}
	return nil
}

// DefaultProfile returns the profile an empty profile means: "high" for
// H.264, "main" for H.265 and AV1.
func DefaultProfile(c media.Codec) string {
	if r := row(c); r != nil {
		return r.profiles[0]
	}
	return ""
}

// Levels returns the levels a rendition of c may ask for, in order. AV1 has
// none: its encoder picks the level.
func Levels(c media.Codec) []string {
	if r := row(c); r != nil && r.levels != nil {
		return slices.Clone(r.levels)
	}
	return nil
}

// BFrames reports whether a rendition of c in profile (empty: the default)
// may have B-frames: not for AV1, nor for H.264's baseline profile.
func BFrames(c media.Codec, profile string) bool {
	r := row(c)
	if r == nil || !r.bframes {
		return false
	}
	return c != media.CodecH264 || profile != "baseline"
}

// MinSide returns the smallest width or height, in pixels, a rendition of c
// may have: 2 for H.264, 64 for H.265 and AV1.
func MinSide(c media.Codec) int {
	if r := row(c); r != nil {
		return r.minSide
	}
	return 0
}

// TenBit reports whether profile encodes 10-bit pictures: H.265's main10.
func TenBit(c media.Codec, profile string) bool {
	return c == media.CodecH265 && profile == "main10"
}

// LibName returns the libav name of the encoder enc for c: "libx264",
// "libx265", "libsvtav1", or "h264_nvenc", "hevc_nvenc", "av1_nvenc" for
// NVENC. An empty enc is c's software encoder; an encoder that is not one
// of c's has no name.
func LibName(c media.Codec, enc string) string {
	r := row(c)
	switch {
	case r == nil:
		return ""
	case enc == "" || enc == r.software:
		return r.swLib
	case enc == EncNVENC:
		return r.nvLib
	default:
		return ""
	}
}
