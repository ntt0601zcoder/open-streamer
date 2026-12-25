package e2e

import (
	"bytes"
	"image"
	"image/jpeg"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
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

// combing measures the combs of img: how far each line's luma is from the
// mean of the lines beside it, less how far it is from the mean of the two
// lines of its own field. It is above 0 for two fields of different moments,
// and below for a picture of one moment.
func combing(img *image.YCbCr) float64 {
	abs := func(v int) int { return max(v, -v) }
	b := img.Bounds()
	sum, n := 0, 0
	for y := b.Min.Y + 2; y < b.Max.Y-2; y++ {
		for x := b.Min.X; x < b.Max.X; x++ {
			l := func(dy int) int { return int(img.Y[img.YOffset(x, y+dy)]) }
			sum += abs(2*l(0)-l(-1)-l(1)) - abs(2*l(0)-l(-2)-l(2))
			n++
		}
	}
	return float64(sum) / float64(2*n)
}

// TestDeinterlaceCopyLadderThumbnail: a ladder that encodes nothing, video
// and audio copied, has a child for its thumbnails alone, and that child
// deinterlaces them too. The shots are of the source's size, so no scaling
// hides the combs, which the one without a deinterlacer shows.
func TestDeinterlaceCopyLadderThumbnail(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	input := clipInput(t, ffmpeg, "h264_aac_interlaced.ts")
	comb := map[string]float64{}
	for _, mode := range []string{"", "tff", "auto"} {
		cam := shapeSpec(input, spec.Rendition{Label: "src", Copy: true})
		cam.Name = "copy" + mode
		cam.Transcode.Audio = &spec.Audio{Copy: true}
		cam.Thumbnail = &spec.Thumbnail{IntervalSec: 1, Height: 576}
		if mode != "" {
			cam.Transcode.Video = &spec.VideoOptions{Deinterlace: mode}
		}
		m.createStream(t, cam)
		var shot apiResp
		pollUntil(t, serverWait, func() bool {
			shot = m.do(t, http.MethodGet, "/api/v1/streams/"+cam.Name+"/thumbnail.jpg", nil)
			return shot.code == http.StatusOK
		}, "a thumbnail of "+cam.Name)
		img, err := jpeg.Decode(bytes.NewReader(shot.body))
		require.NoError(t, err)
		pic, ok := img.(*image.YCbCr)
		require.True(t, ok, "a colour JPEG")
		require.Equal(t, 576, pic.Bounds().Dy())
		comb[mode] = combing(pic)
	}
	t.Logf("combing: %v", comb)
	require.Positive(t, comb[""], "the source is combed")
	assert.Negative(t, comb["tff"], "with tff")
	assert.Negative(t, comb["auto"], "with auto")
}
