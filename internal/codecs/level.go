package codecs

import (
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// maxAV1Kbps is the highest target bitrate SVT-AV1 opens with: above it,
// its open fails.
const maxAV1Kbps = 100000

// MaxBitrateKbps returns the highest bitrate a rendition of c may ask for,
// 0 for no maximum: 100000 kbps for AV1, which SVT-AV1 refuses above when
// it opens; H.264 and H.265 have none.
func MaxBitrateKbps(c media.Codec) int {
	if c == media.CodecAV1 {
		return maxAV1Kbps
	}
	return 0
}

// Load is what a rendition asks of a decoder, as FitLevel checks it
// against a level: its picture size, its framerate FPSNum/FPSDen (both 0
// when unknown: then no rate limit is checked), its peak bitrate and its
// VBV buffer size.
type Load struct {
	Width, Height  int
	FPSNum, FPSDen int
	PeakKbps       int
	BufferKbits    int
}

// limits are one level's limits. For H.264 (Rec. ITU-T H.264 Table A-1)
// frame is MaxFS in macroblocks and rate MaxMBPS in macroblocks per
// second; for H.265 (Rec. ITU-T H.265 Tables A.8 and A.9, Main tier) frame
// is MaxLumaPs and rate MaxLumaSr, in luma samples. peak is MaxBR in kbit/s
// and buffer MaxCPB in kbit, both for a factor of 1 (H.264's baseline and
// main, H.265's main and main10).
type limits struct {
	name                      string
	frame, rate, peak, buffer int64
}

var (
	h264Limits = []limits{
		{"3.0", 1620, 40500, 10000, 10000},
		{"3.1", 3600, 108000, 14000, 14000},
		{"3.2", 5120, 216000, 20000, 20000},
		{"4.0", 8192, 245760, 20000, 25000},
		{"4.1", 8192, 245760, 50000, 62500},
		{"4.2", 8704, 522240, 50000, 62500},
		{"5.0", 22080, 589824, 135000, 135000},
		{"5.1", 36864, 983040, 240000, 240000},
		{"5.2", 36864, 2073600, 240000, 240000},
	}
	h265Limits = []limits{
		{"3.0", 552960, 16588800, 6000, 6000},
		{"3.1", 983040, 33177600, 10000, 10000},
		{"4.0", 2228224, 66846720, 12000, 12000},
		{"4.1", 2228224, 133693440, 20000, 20000},
		{"5.0", 8912896, 267386880, 25000, 25000},
		{"5.1", 8912896, 534773760, 40000, 40000},
		{"5.2", 8912896, 1069547520, 60000, 60000},
		{"6.0", 35651584, 1069547520, 60000, 60000},
		{"6.1", 35651584, 2139095040, 120000, 120000},
		{"6.2", 35651584, 4278190080, 240000, 240000},
	}
)

// limitsOf returns the limits of c's levels, in the order of Levels(c);
// nil for AV1, which takes no level.
func limitsOf(c media.Codec) []limits {
	switch c {
	case media.CodecH264:
		return h264Limits
	case media.CodecH265:
		return h265Limits
	case media.CodecAV1, media.CodecAAC:
		return nil
	default:
		return nil
	}
}

// FitLevel returns the level a rendition of c that asks for level is
// encoded at. A level that holds l is
// kept. One that does not is raised to the lowest later level of the
// table that holds it, and when none does the result is "", the encoder's
// choice. An empty level, a level outside the table and a codec without
// levels are returned as they are.
//
// A level holds l when the picture's size and its widest side, its sample
// (H.265) or macroblock (H.264) rate, the peak and the VBV buffer are all
// within the level's limits, Main tier for H.265. An H.265 picture is
// taken padded to a multiple of 8 on each side, as libx265 checks it (a
// 1024×540 picture is 1024×544); an H.264 one counts whole macroblocks. H.264's peak and buffer
// limits are taken without the high profile's factor of 1.25: libx264
// takes its profile as the highest it may use, and writes main at the
// ultrafast preset even when asked for high.
//
// The size, the rate and the peak are known only where the picture is
// (the child): libx265 refuses to open, and h264_nvenc refuses a level,
// when the picture's size or rate exceeds the level, and libx265 lowers
// the peak and the buffer to the level's limits. A raised level never
// fails a build and never lowers a bitrate.
func FitLevel(c media.Codec, level string, l Load) string {
	lims := limitsOf(c)
	i := slices.IndexFunc(lims, func(x limits) bool { return x.name == level })
	if i < 0 {
		return level
	}
	for _, x := range lims[i:] {
		if holds(c, x, l) {
			return x.name
		}
	}
	return ""
}

// holds reports whether the level of c with limits x holds l.
func holds(c media.Codec, x limits, l Load) bool {
	w, h := int64(l.Width), int64(l.Height)
	switch c {
	case media.CodecH264:
		// Frame limits count 16×16 macroblocks.
		w, h = (w+15)/16, (h+15)/16
	case media.CodecH265:
		// libx265 checks the picture padded to its minimum coding unit,
		// 8 luma samples.
		w, h = (w+7)/8*8, (h+7)/8*8
	case media.CodecAV1, media.CodecAAC:
	default:
	}
	size := w * h
	switch {
	case size > x.frame, w*w > 8*x.frame, h*h > 8*x.frame:
		return false
	case l.FPSNum > 0 && l.FPSDen > 0 && size*int64(l.FPSNum) > x.rate*int64(l.FPSDen):
		return false
	case int64(l.PeakKbps) > x.peak, int64(l.BufferKbits) > x.buffer:
		return false
	}
	return true
}
