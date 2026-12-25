package codecs

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// TestFitLevel: a level that holds the rendition is kept; one that does
// not is raised to the lowest level of the table that holds its picture
// size, its widest side, its sample rate, its peak and its VBV buffer; none
// that does leaves the choice to the encoder. H.264's peak and buffer are
// checked without the high profile's factor. An H.265 picture is checked
// padded to a multiple of 8, as libx265 checks it.
func TestFitLevel(t *testing.T) {
	load := func(w, h, num, den, peak int) Load {
		return Load{Width: w, Height: h, FPSNum: num, FPSDen: den, PeakKbps: peak, BufferKbits: 2 * peak}
	}
	for _, tc := range []struct {
		name  string
		c     media.Codec
		level string
		l     Load
		want  string
	}{
		{"h264 no level", media.CodecH264, "", load(7680, 4320, 60, 1, 900000), ""},
		{"h264 fits", media.CodecH264, "3.0", load(640, 360, 25, 1, 1000), "3.0"},
		{"h264 a higher level is kept", media.CodecH264, "5.1", load(640, 360, 25, 1, 1000), "5.1"},
		{"h264 720p frame size", media.CodecH264, "3.0", load(1280, 720, 25, 1, 1000), "3.1"},
		{"h264 720p50 macroblock rate", media.CodecH264, "3.0", load(1280, 720, 50, 1, 1000), "3.2"},
		{"h264 720p60 at the limit", media.CodecH264, "3.0", load(1280, 720, 60, 1, 1000), "3.2"},
		{"h264 720p59.94", media.CodecH264, "3.1", load(1280, 720, 60000, 1001, 1000), "3.2"},
		{"h264 1080p25", media.CodecH264, "3.0", load(1920, 1080, 25, 1, 4000), "4.0"},
		{"h264 1080p50", media.CodecH264, "3.0", load(1920, 1080, 50, 1, 4000), "4.2"},
		{"h264 1080p rate unknown", media.CodecH264, "3.0", load(1920, 1080, 0, 0, 4000), "4.0"},
		{"h264 widest side", media.CodecH264, "3.0", load(2048, 64, 25, 1, 1000), "3.1"},
		{"h264 peak and buffer", media.CodecH264, "3.0", load(640, 360, 25, 1, 12000), "4.0"},
		{"h264 buffer only", media.CodecH264, "3.0", Load{Width: 640, Height: 360, FPSNum: 25, FPSDen: 1, PeakKbps: 5000, BufferKbits: 10001}, "3.1"},
		{"h264 8k fits none", media.CodecH264, "3.0", load(7680, 4320, 30, 1, 20000), ""},
		{"h264 peak fits none", media.CodecH264, "3.0", load(640, 360, 25, 1, 240001), ""},

		{"h265 no level", media.CodecH265, "", load(640, 360, 25, 1, 9000), ""},
		{"h265 fits", media.CodecH265, "3.0", load(960, 540, 25, 1, 1000), "3.0"},
		{"h265 1024x576", media.CodecH265, "3.0", load(1024, 576, 25, 1, 1000), "3.1"},
		{"h265 720p", media.CodecH265, "3.0", load(1280, 720, 25, 1, 1000), "3.1"},
		{"h265 1080p60 sample rate", media.CodecH265, "4.0", load(1920, 1080, 60, 1, 4000), "4.1"},
		{"h265 widest side", media.CodecH265, "3.0", load(4096, 64, 25, 1, 1000), "4.0"},
		{"h265 1024x540 padded to 544", media.CodecH265, "3.0", load(1024, 540, 25, 1, 1000), "3.1"},
		{"h265 960x540@32 rate padded", media.CodecH265, "3.0", load(960, 540, 32, 1, 1000), "3.1"},
		{"h265 widest side at the limit", media.CodecH265, "3.0", load(2096, 64, 25, 1, 1000), "3.0"},
		{"h265 widest side padded", media.CodecH265, "3.0", load(2098, 64, 25, 1, 1000), "3.1"},
		{"h265 height padded", media.CodecH265, "3.0", load(64, 2098, 25, 1, 1000), "3.1"},
		{"h264 720x576 at the limit", media.CodecH264, "3.0", load(720, 576, 25, 1, 1000), "3.0"},
		{"h265 peak", media.CodecH265, "3.0", load(640, 360, 25, 1, 9000), "4.1"},
		{"h265 2160p60", media.CodecH265, "3.0", load(3840, 2160, 60, 1, 15000), "5.1"},
		{"h265 peak fits none", media.CodecH265, "3.0", load(640, 360, 25, 1, 240001), ""},
		{"h265 buffer fits none", media.CodecH265, "6.2", load(640, 360, 25, 1, 120001), ""},
		{"h265 8k120 fits", media.CodecH265, "6.0", load(7680, 4320, 120, 1, 60000), "6.2"},

		{"av1 takes no level", media.CodecAV1, "", load(1920, 1080, 60, 1, 4000), ""},
		{"not a video codec", media.CodecAAC, "3.0", load(640, 360, 25, 1, 1000), "3.0"},
		{"not a level of the table", media.CodecH264, "9.9", load(7680, 4320, 60, 1, 1000), "9.9"},
	} {
		assert.Equal(t, tc.want, FitLevel(tc.c, tc.level, tc.l), tc.name)
	}
}

// TestLevelLimitsCoverTable: every level of D4's table has its limits, in
// the table's order, each at least the one before.
func TestLevelLimitsCoverTable(t *testing.T) {
	for _, c := range []media.Codec{media.CodecH264, media.CodecH265} {
		lims := limitsOf(c)
		levels := Levels(c)
		assert.Len(t, lims, len(levels), "%s", c)
		for i, l := range lims {
			assert.Equal(t, levels[i], l.name, "%s level %d", c, i)
			if i > 0 {
				p := lims[i-1]
				assert.GreaterOrEqual(t, l.frame, p.frame, "%s %s", c, l.name)
				assert.GreaterOrEqual(t, l.rate, p.rate, "%s %s", c, l.name)
				assert.GreaterOrEqual(t, l.peak, p.peak, "%s %s", c, l.name)
				assert.GreaterOrEqual(t, l.buffer, p.buffer, "%s %s", c, l.name)
			}
		}
	}
	assert.Nil(t, limitsOf(media.CodecAV1))
}

// TestMaxBitrate: SVT-AV1 refuses a target above 100000 kbps when it
// opens; the other codecs have no maximum.
func TestMaxBitrate(t *testing.T) {
	assert.Equal(t, 100000, MaxBitrateKbps(media.CodecAV1))
	assert.Zero(t, MaxBitrateKbps(media.CodecH264))
	assert.Zero(t, MaxBitrateKbps(media.CodecH265))
	assert.Zero(t, MaxBitrateKbps(media.CodecAAC))
}
