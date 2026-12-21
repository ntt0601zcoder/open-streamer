package e2e

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/server"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
)

// Deinterlacing: a ladder's transcode.video.deinterlace, asked for over the
// API and judged on the media port with ffmpeg's idet filter.

// TestDeinterlaceRemovesCombing runs a true interlaced source, top field
// first, through a rendition of its size three times: without a
// deinterlacer the rendition is still combed, so idet finds most of its
// pictures interlaced, top field first, which proves the clip is; with
// deinterlace tff, and with auto, which reads the parity from each picture,
// idet finds almost none, and ffprobe reads progressive pictures. (The
// encoder codes every picture as a frame, so field_order alone proves
// nothing: idet judges the picture.)
func TestDeinterlaceRemovesCombing(t *testing.T) {
	t.Parallel()
	const span = 4 * time.Second
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	input := clipInput(t, ffmpeg, "h264_aac_interlaced.ts")
	modes := []string{"", "tff", "auto"}
	for _, mode := range modes {
		cam := shapeSpec(input, spec.Rendition{Label: "sd", Height: 576, BitrateKbps: 1500})
		cam.Name = "cam" + mode
		cam.Transcode.Audio = &spec.Audio{Copy: true}
		cam.Outputs.HLS = true
		cam.Outputs.HTTPTS = true
		if mode != "" {
			cam.Transcode.Video = &spec.VideoOptions{Deinterlace: mode}
		}
		m.createStream(t, cam)
	}
	for _, mode := range modes {
		t.Run("mode="+mode, func(t *testing.T) {
			t.Parallel()
			served := "cam" + mode + "_sd"
			m.listed(t, served, 2)
			u := m.live(served) + "cmaf/master.m3u8"
			tff, bff, prog := idetCounts(t, ffmpeg, u, span)
			all := tff + bff + prog
			t.Logf("%s: idet TFF %d, BFF %d, progressive %d", served, tff, bff, prog)
			require.Positive(t, all, "the pictures idet judged")
			if mode == "" {
				assert.GreaterOrEqual(t, 2*tff, all, "without a deinterlacer: the pictures combed top field first")
				return
			}
			assert.LessOrEqual(t, 20*(tff+bff), all, "with %s: the pictures still combed", mode)
			// ffprobe reads the field order from HTTP-TS only: an fMP4
			// track does not give it.
			p := probeRendition(t, ffprobe, m.url(stream.OutHTTPTS, served))
			assert.Equal(t, "progressive", p.FieldOrder, "with %s: field_order", mode)
			assert.Equal(t, []int{720, 576}, []int{p.Width, p.Height}, "with %s: the size", mode)
		})
	}
}
