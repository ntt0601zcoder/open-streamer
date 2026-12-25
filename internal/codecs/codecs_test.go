package codecs

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

var wantX264Presets = []string{"ultrafast", "superfast", "veryfast", "faster", "fast", "medium", "slow", "slower", "veryslow", "placebo"}

var wantNVENCPresets = []string{"p1", "p2", "p3", "p4", "p5", "p6", "p7"}

// TestTables pins every list of D4 in order, the defaults, and the
// functions that read them.
func TestTables(t *testing.T) {
	video := []media.Codec{media.CodecH264, media.CodecH265, media.CodecAV1}

	t.Run("names", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			c    media.Codec
		}{{"", media.CodecH264}, {"h264", media.CodecH264}, {"h265", media.CodecH265}, {"av1", media.CodecAV1}} {
			c, ok := Of(tc.name)
			assert.True(t, ok, "%q", tc.name)
			assert.Equal(t, tc.c, c, "%q", tc.name)
		}
		for _, name := range []string{"hevc", "H264", "avc", "aac", "vp9", " h264", "h264 "} {
			_, ok := Of(name)
			assert.False(t, ok, "%q", name)
		}
		for _, c := range video {
			got, ok := Of(Name(c))
			assert.True(t, ok)
			assert.Equal(t, c, got, "round trip of %s", Name(c))
			assert.Equal(t, c.String(), Name(c), "the name media.Codec.String gives")
		}
		assert.Equal(t, []string{H264, H265, AV1}, []string{"h264", "h265", "av1"})
		assert.Empty(t, Name(media.CodecAAC))
		assert.Empty(t, Name(media.Codec(0)))
		assert.Empty(t, Name(media.Codec(99)))
	})

	t.Run("encoders", func(t *testing.T) {
		assert.Equal(t, []string{"x264", "x265", "svtav1", "nvenc"}, []string{EncX264, EncX265, EncSVTAV1, EncNVENC})
		assert.Equal(t, EncX264, Software(media.CodecH264))
		assert.Equal(t, EncX265, Software(media.CodecH265))
		assert.Equal(t, EncSVTAV1, Software(media.CodecAV1))
		assert.Empty(t, Software(media.CodecAAC))
		assert.Equal(t, []string{EncX264, EncNVENC}, Encoders(media.CodecH264))
		assert.Equal(t, []string{EncX265, EncNVENC}, Encoders(media.CodecH265))
		assert.Equal(t, []string{EncSVTAV1, EncNVENC}, Encoders(media.CodecAV1))
		assert.Nil(t, Encoders(media.CodecAAC))
		assert.Nil(t, Encoders(media.Codec(0)))
	})

	t.Run("presets", func(t *testing.T) {
		svt := []string{"0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "10", "11", "12", "13"}
		for _, tc := range []struct {
			c     media.Codec
			enc   string
			want  []string
			deflt string
		}{
			{media.CodecH264, EncX264, wantX264Presets, "veryfast"},
			{media.CodecH264, "", wantX264Presets, "veryfast"},
			{media.CodecH264, EncNVENC, wantNVENCPresets, "p4"},
			{media.CodecH265, EncX265, wantX264Presets, "veryfast"},
			{media.CodecH265, "", wantX264Presets, "veryfast"},
			{media.CodecH265, EncNVENC, wantNVENCPresets, "p4"},
			{media.CodecAV1, EncSVTAV1, svt, "10"},
			{media.CodecAV1, "", svt, "10"},
			{media.CodecAV1, EncNVENC, wantNVENCPresets, "p4"},
		} {
			assert.Equal(t, tc.want, Presets(tc.c, tc.enc), "%s %q", tc.c, tc.enc)
			assert.Equal(t, tc.deflt, DefaultPreset(tc.c, tc.enc), "%s %q", tc.c, tc.enc)
			assert.Contains(t, tc.want, tc.deflt)
		}
		// An encoder of another codec, an unknown one, or a codec that is
		// no video codec has none.
		for _, tc := range []struct {
			c   media.Codec
			enc string
		}{
			{media.CodecH264, EncX265},
			{media.CodecH264, EncSVTAV1},
			{media.CodecH265, EncX264},
			{media.CodecAV1, EncX264},
			{media.CodecH264, "qsv"},
			{media.CodecAAC, ""},
			{media.CodecAAC, EncNVENC},
		} {
			assert.Nil(t, Presets(tc.c, tc.enc), "%s %q", tc.c, tc.enc)
			assert.Empty(t, DefaultPreset(tc.c, tc.enc), "%s %q", tc.c, tc.enc)
		}
	})

	t.Run("profiles and levels", func(t *testing.T) {
		assert.Equal(t, []string{"high", "main", "baseline"}, Profiles(media.CodecH264))
		assert.Equal(t, []string{"main", "main10"}, Profiles(media.CodecH265))
		assert.Equal(t, []string{"main"}, Profiles(media.CodecAV1))
		assert.Nil(t, Profiles(media.CodecAAC))
		assert.Equal(t, "high", DefaultProfile(media.CodecH264))
		assert.Equal(t, "main", DefaultProfile(media.CodecH265))
		assert.Equal(t, "main", DefaultProfile(media.CodecAV1))
		assert.Empty(t, DefaultProfile(media.CodecAAC))
		for _, c := range video {
			assert.Equal(t, Profiles(c)[0], DefaultProfile(c), "the default is first")
		}
		assert.Equal(t, []string{"3.0", "3.1", "3.2", "4.0", "4.1", "4.2", "5.0", "5.1", "5.2"}, Levels(media.CodecH264))
		assert.Equal(t, []string{"3.0", "3.1", "4.0", "4.1", "5.0", "5.1", "5.2", "6.0", "6.1", "6.2"}, Levels(media.CodecH265))
		assert.Nil(t, Levels(media.CodecAV1))
		assert.Nil(t, Levels(media.CodecAAC))
	})

	t.Run("bframes and bit depth", func(t *testing.T) {
		for _, tc := range []struct {
			c       media.Codec
			profile string
			b, ten  bool
		}{
			{media.CodecH264, "", true, false},
			{media.CodecH264, "high", true, false},
			{media.CodecH264, "main", true, false},
			{media.CodecH264, "baseline", false, false},
			{media.CodecH265, "", true, false},
			{media.CodecH265, "main", true, false},
			{media.CodecH265, "main10", true, true},
			{media.CodecAV1, "", false, false},
			{media.CodecAV1, "main", false, false},
			{media.CodecAAC, "", false, false},
			{media.CodecH264, "main10", true, false},
		} {
			assert.Equal(t, tc.b, BFrames(tc.c, tc.profile), "BFrames(%s, %q)", tc.c, tc.profile)
			assert.Equal(t, tc.ten, TenBit(tc.c, tc.profile), "TenBit(%s, %q)", tc.c, tc.profile)
		}
	})

	t.Run("sizes and limits", func(t *testing.T) {
		assert.Equal(t, 2, MinSide(media.CodecH264))
		assert.Equal(t, 64, MinSide(media.CodecH265))
		assert.Equal(t, 64, MinSide(media.CodecAV1))
		assert.Zero(t, MinSide(media.CodecAAC))
		assert.Equal(t, 120, MaxFPS)
		assert.Equal(t, 10, MaxKeyframeSec)
	})

	t.Run("libav names", func(t *testing.T) {
		for _, tc := range []struct {
			c        media.Codec
			enc, lib string
		}{
			{media.CodecH264, EncX264, "libx264"},
			{media.CodecH264, "", "libx264"},
			{media.CodecH264, EncNVENC, "h264_nvenc"},
			{media.CodecH265, EncX265, "libx265"},
			{media.CodecH265, "", "libx265"},
			{media.CodecH265, EncNVENC, "hevc_nvenc"},
			{media.CodecAV1, EncSVTAV1, "libsvtav1"},
			{media.CodecAV1, "", "libsvtav1"},
			{media.CodecAV1, EncNVENC, "av1_nvenc"},
			{media.CodecH264, EncX265, ""},
			{media.CodecAV1, EncX264, ""},
			{media.CodecH265, "qsv", ""},
			{media.CodecAAC, EncNVENC, ""},
		} {
			assert.Equal(t, tc.lib, LibName(tc.c, tc.enc), "LibName(%s, %q)", tc.c, tc.enc)
		}
	})

	t.Run("lists are copies", func(t *testing.T) {
		Presets(media.CodecH264, EncX264)[0] = "x"
		Profiles(media.CodecH264)[0] = "x"
		Levels(media.CodecH264)[0] = "x"
		Encoders(media.CodecH264)[0] = "x"
		assert.Equal(t, wantX264Presets, Presets(media.CodecH264, EncX264))
		assert.Equal(t, "high", Profiles(media.CodecH264)[0])
		assert.Equal(t, "3.0", Levels(media.CodecH264)[0])
		assert.Equal(t, EncX264, Encoders(media.CodecH264)[0])
	})
}
