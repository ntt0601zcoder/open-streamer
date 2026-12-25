package e2e

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// The shape and the rate of a rendition: its width, resize mode and
// framerate, asked for over the API and read back from the media ports with
// ffprobe.

// shapeSpec is cam reading input through the ladder rungs, with their audio
// encoded and no output on.
func shapeSpec(input string, rungs ...spec.Rendition) spec.Stream {
	return spec.Stream{
		Name:      "cam",
		Inputs:    []spec.Input{{URL: input}},
		Transcode: &spec.Transcode{Renditions: rungs},
		Outputs:   &spec.Outputs{},
	}
}

// TestRenditionShapeModes puts a 4:3 source of 320x240 into 640x360 in each
// resize mode, and reads every rendition from every output: the size is the
// mode's and the pixels are square, the same on each of them. pad, crop and
// stretch give the same size; what each does to the picture (the bars, the
// cut, the stretch) is checked on decoded pictures by the transcoder's tests
// (TestShapePictures in internal/transcode/native) and on the mapping by
// internal/stream's TestLadderOfV4.
func TestRenditionShapeModes(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe", "srt")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	modes := []string{"pad", "crop", "stretch", "fit"}
	rungs := make([]spec.Rendition, 0, len(modes))
	for _, mode := range modes {
		rungs = append(rungs, spec.Rendition{Label: mode, Width: 640, Height: 360, ResizeMode: mode, BitrateKbps: 500})
	}
	cam := shapeSpec(clipInput(t, ffmpeg, "h264_aac.ts"), rungs...)
	cam.Outputs = allOutputsSpec("", "").Outputs
	m.createStream(t, cam)
	for _, r := range rungs {
		m.listed(t, "cam_"+r.Label, 2)
	}

	for _, r := range rungs {
		t.Run(r.Label, func(t *testing.T) {
			t.Parallel()
			served, width := "cam_"+r.Label, 640
			if r.ResizeMode == "fit" {
				width = 480
			}
			for _, out := range []struct{ name, url string }{
				{"hls fmp4", m.live(served) + "cmaf/master.m3u8"},
				{"hls ts", m.url(stream.OutHLS, served)},
				{"dash", m.url(stream.OutDASH, served)},
				{"http-ts", m.url(stream.OutHTTPTS, served)},
				{"rtmp", m.url(stream.OutRTMP, served)},
				{"rtsp", m.url(stream.OutRTSP, served)},
				{"srt", m.url(stream.OutSRT, served)},
			} {
				p := probeRendition(t, ffprobe, out.url)
				assert.Equal(t, []int{width, 360}, []int{p.Width, p.Height}, "%s: the size", out.name)
				assert.Equal(t, "1:1", p.SAR, "%s: the sample aspect ratio", out.name)
			}
		})
	}
}

// TestRenditionShapeAnamorphic is a source whose pixels are not square,
// 720x576 at 64:45, so 16:9 on the screen. A rendition of both sides is
// fitted by that display aspect and has square pixels; one of a height alone
// keeps the source's pixels, so it is 16:9 on the screen too.
func TestRenditionShapeAnamorphic(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	cam := shapeSpec(clipInput(t, ffmpeg, "h264_aac_sar.ts"),
		spec.Rendition{Label: "pad", Width: 960, Height: 720, ResizeMode: "pad", BitrateKbps: 1000},
		spec.Rendition{Label: "360", Height: 360, BitrateKbps: 500})
	cam.Outputs.HLS = true
	m.createStream(t, cam)
	for _, w := range []struct {
		served        string
		width, height int
		sar, dar      string
	}{
		{"cam_pad", 960, 720, "1:1", "4:3"},
		{"cam_360", 450, 360, "64:45", "16:9"},
	} {
		m.listed(t, w.served, 2)
		for _, u := range []string{m.live(w.served) + "cmaf/master.m3u8", m.url(stream.OutHLS, w.served)} {
			p := probeRendition(t, ffprobe, u)
			assert.Equal(t, []int{w.width, w.height}, []int{p.Width, p.Height}, "%s: the size", u)
			assert.Equal(t, w.sar, p.SAR, "%s: the sample aspect ratio", u)
			assert.Equal(t, w.dar, p.DAR, "%s: the display aspect ratio", u)
		}
	}
}

// TestRenditionWidthOnly is a rendition that sets its width alone: the
// height follows the source's aspect.
func TestRenditionWidthOnly(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	cam := shapeSpec(clipInput(t, ffmpeg, "h264_aac.ts"), spec.Rendition{Label: "wide", Width: 640, BitrateKbps: 500})
	cam.Outputs.HLS = true
	m.createStream(t, cam)
	m.listed(t, "cam_wide", 2)
	p := probeRendition(t, ffprobe, m.live("cam_wide")+"cmaf/master.m3u8")
	assert.Equal(t, []int{640, 480}, []int{p.Width, p.Height}, "the size")
	assert.Equal(t, "1:1", p.SAR, "the sample aspect ratio")
}

// TestRenditionFramerate asks a source of 50 pictures a second for 25 and
// for 60: the first has every other picture, the second every picture and no
// duplicate. The audio of both, copied, is the source's, packet for packet.
func TestRenditionFramerate(t *testing.T) {
	t.Parallel()
	const span = 6 * time.Second
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	input := clipInput(t, ffmpeg, "h264_aac_50fps.ts")
	cam := shapeSpec(input,
		spec.Rendition{Label: "25", Height: 240, Framerate: "25", BitrateKbps: 500},
		spec.Rendition{Label: "60", Height: 240, Framerate: "60", BitrateKbps: 500})
	cam.Transcode.Audio = &spec.Audio{Copy: true}
	cam.Outputs.HLS = true
	m.createStream(t, cam)
	src := spec.Stream{Name: "src", Inputs: []spec.Input{{URL: input}}, Outputs: &spec.Outputs{HLS: true}}
	m.createStream(t, src)

	audio := map[string]int{}
	for _, w := range []struct {
		served string
		fps    float64
	}{{"cam_25", 25}, {"cam_60", 50}, {"src", 50}} {
		m.listed(t, w.served, 3)
		u := m.live(w.served) + "cmaf/master.m3u8"
		assert.InDelta(t, w.fps, probeRendition(t, ffprobe, u).FPS, 0.01, "%s: avg_frame_rate", w.served)
		pts := map[float64]bool{}
		video := readPackets(t, ffprobe, u, "v:0", span)
		for _, p := range video {
			pts[p.pts] = true
		}
		assert.Len(t, pts, len(video), "%s: a PTS that two pictures share", w.served)
		a := readPackets(t, ffprobe, u, "a:0", span)
		for _, p := range a {
			if p.pts < a[0].pts+span.Seconds()-1 {
				audio[w.served]++
			}
		}
	}
	t.Logf("audio packets over %v: %v", span-time.Second, audio)
	require.Greater(t, audio["src"], 200, "the source's audio packets")
	assert.InDelta(t, audio["src"], audio["cam_25"], 1, "the audio packets of cam_25")
	assert.InDelta(t, audio["src"], audio["cam_60"], 1, "the audio packets of cam_60")
}
