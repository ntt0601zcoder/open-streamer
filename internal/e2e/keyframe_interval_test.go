package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/server"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/pkg/hls"
)

// The keyframe interval of a ladder: the renditions key together at the
// interval, and the segments follow the keys.

// keysStep requires at least three keys, each every after the one before
// it, within tol.
func keysStep(t *testing.T, keys []float64, every, tol time.Duration, what string) {
	t.Helper()
	require.GreaterOrEqual(t, len(keys), 3, "%s: keyframes %v", what, keys)
	for i := 1; i < len(keys); i++ {
		assert.InDelta(t, every.Seconds(), keys[i]-keys[i-1], tol.Seconds(), "%s: the step to key %d of %v", what, i, keys)
	}
}

// keySegments requires every segment pl lists to last every, within tol.
func keySegments(t *testing.T, pl hls.MediaPlaylist, every, tol time.Duration, what string) {
	t.Helper()
	for i, s := range pl.Segments {
		assert.InDelta(t, every.Seconds(), s.Duration.Seconds(), tol.Seconds(), "%s: EXTINF of segment %d", what, i)
	}
}

// TestKeyframeIntervalSegments runs a ladder over a source with a keyframe
// every second: at an interval of 2 s, then at 3 s after an edit, which
// rebuilds the stream, every rendition keys at the interval and the HLS
// segments last it.
func TestKeyframeIntervalSegments(t *testing.T) {
	t.Parallel()
	const frame = 40 * time.Millisecond // of the source, 25 fps
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	cam := srvLadder(clipInput(t, ffmpeg, "h264_aac.ts"), 240, 120)
	cam.Outputs = &spec.Outputs{HLS: true}
	for i, sec := range []int{2, 3} {
		cam.Transcode.Video = &spec.VideoOptions{KeyframeIntervalSec: sec}
		if i == 0 {
			m.createStream(t, cam)
		} else {
			before := m.status(t, "cam").Generation
			putApplied(t, m, cam, "rebuild")
			pollUntil(t, serverWait, func() bool { return m.status(t, "cam").Generation > before }, "a new generation")
		}
		every := time.Duration(sec) * time.Second
		for _, served := range []string{"cam_240", "cam_120"} {
			m.listed(t, served, 4)
			keysStep(t, probeKeyTimes(t, ffprobe, m.live(served)+"cmaf/master.m3u8", 4*every), every, frame, served)
			for _, u := range append(cmafPlaylists(t, m.live(served)), m.url(stream.OutHLS, served)) {
				keySegments(t, mediaPlaylist(t, u), every, frame, u)
			}
		}
	}
}

// alignPasses is how many times TestKeyframeIntervalAlignedRates's clip
// repeats h264_aac_50fps.ts, a pass of 4.021 s: 120 s, longer than the
// scenario, so the source is one epoch while its keys are read.
const alignPasses = 30

// probeRungKeys reads the presentation at u, a multivariant playlist, for d
// with one ffprobe, and returns the PTS, in seconds, of each video
// rendition's keyframes by its height. One read takes every rendition from
// the same segments, so their keys are of one time window.
func probeRungKeys(t *testing.T, ffprobe, u string, d time.Duration) map[int][]float64 {
	t.Helper()
	args := append([]string{
		"-v", "error", "-select_streams", "v", "-read_intervals", fmt.Sprintf("%%+%g", d.Seconds()),
		"-show_entries", "stream=index,height:packet=stream_index,pts_time,flags", "-of", "json",
	}, probeArgs(u)...)
	r := execFor(t, d+time.Minute, ffprobe, append(args, u)...)
	require.NoError(t, r.err, "ffprobe %s: %s", e2eScrub(u), e2eShow(r.stderr))
	var v struct {
		Streams []struct {
			Index  int `json:"index"`
			Height int `json:"height"`
		} `json:"streams"`
		Packets []struct {
			Stream int    `json:"stream_index"`
			PTS    string `json:"pts_time"`
			Flags  string `json:"flags"`
		} `json:"packets"`
	}
	require.NoError(t, json.Unmarshal([]byte(r.stdout), &v), "ffprobe %s: %s", e2eScrub(u), e2eShow(r.stdout))
	height := make(map[int]int, len(v.Streams))
	for _, s := range v.Streams {
		height[s.Index] = s.Height
	}
	out := map[int][]float64{}
	for _, p := range v.Packets {
		if !strings.HasPrefix(p.Flags, "K") {
			continue
		}
		h, ok := height[p.Stream]
		require.True(t, ok, "ffprobe %s: a packet of stream %d, which it does not list", e2eScrub(u), p.Stream)
		pts, err := strconv.ParseFloat(p.PTS, 64)
		require.NoError(t, err, "ffprobe %s: pts_time", e2eScrub(u))
		out[h] = append(out[h], pts)
	}
	for _, keys := range out {
		slices.Sort(keys)
	}
	return out
}

// TestKeyframeIntervalAlignedRates runs rungs of 50 and 25 pictures a second
// at an interval of 2 s: both key at the same times, and no rung is left out
// of a segment of the presentation.
func TestKeyframeIntervalAlignedRates(t *testing.T) {
	t.Parallel()
	const watch = 20 * time.Second
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	cam := srvLadder(scratchURL(t, loopClip(t, ffmpeg, "h264_aac_50fps.ts", alignPasses, 0)), 240, 120)
	cam.Transcode.Renditions[1].Framerate = "25"
	cam.Transcode.Video = &spec.VideoOptions{KeyframeIntervalSec: 2}
	cam.Outputs = &spec.Outputs{HLS: true}
	m.createStream(t, cam)
	rung := m.tap(t, "cam_240")
	m.listed(t, "cam", 3)
	started := time.Now()

	base := m.live("cam") + "cmaf/"
	variants := multivariant(t, base+"master.m3u8").Variants
	require.Len(t, variants, 2)
	// One read of the presentation, not one per rendition: two reads may
	// start far apart (a parallel subtest waits for a free -parallel slot)
	// and share too few keys, or none.
	keys := probeRungKeys(t, ffprobe, base+"master.m3u8", 12*time.Second)
	// The grid starts again at a new epoch, so the keys are compared within
	// one: the clip outlasts the scenario and never loops in it.
	require.Len(t, srvEpochs(rung), 1, "the epochs of the 50 fps rung up to the end of the read")
	a, b := keys[240], keys[120]
	require.NotEmpty(t, a, "the keys at 50 fps")
	require.NotEmpty(t, b, "the keys at 25 fps")
	// The read ends at the first packet past its window, which may follow
	// one rendition's last key: compare where both were read.
	from, to := max(a[0], b[0]), min(a[len(a)-1], b[len(b)-1])
	both := func(keys []float64) (out []float64) {
		for _, k := range keys {
			if k >= from && k <= to {
				out = append(out, k)
			}
		}
		return out
	}
	a, b = both(a), both(b)
	t.Logf("keys at 50 fps %v, at 25 fps %v", a, b)
	// A pass of the clip is 4.021 s, so the step across two passes is
	// 2.021 s, about one picture more than the interval.
	keysStep(t, a, 2*time.Second, 40*time.Millisecond, "50 fps")
	assert.Equal(t, a, b, "the keys at 25 fps are the keys at 50 fps")

	sleepUntil(started.Add(watch))
	samples := m.scrape(t)
	for _, v := range variants {
		track := strings.TrimSuffix(strings.TrimPrefix(v.URI, "v"), ".m3u8")
		assert.Zero(t, srvFind(t, samples, "openstreamer_packager_rung_gaps_total", "stream", "cam", "name", "cam", "track", track),
			"segments without the rung of track %s", track)
	}
}

// TestKeyframeIntervalCopyRefused is an interval beside a rendition that
// copies the source, whose keyframes are the source's: a 422 that says what
// to remove.
func TestKeyframeIntervalCopyRefused(t *testing.T) {
	t.Parallel()
	m, _ := serverWithTranscoder(t, testpeer.OSTranscoder(t), false, server.Options{})
	cam := srvLadder(fixtureSource(t), 240)
	cam.Transcode.Renditions = append(cam.Transcode.Renditions, spec.Rendition{Label: "source", Copy: true})
	cam.Transcode.Video = &spec.VideoOptions{KeyframeIntervalSec: 2}
	r := m.putStream(t, cam)
	require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	_, errs := srvError(t, r)
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0], "transcode.video.keyframe_interval_sec: a copy rendition keeps the source's keyframes; "+
		"remove the copy rendition or the interval")
}

// TestKeyframeIntervalDASH plays DASH at the longest interval, 10 s, whose
// segments are five times the packager's target: the manifest's delay and
// window are of its segments, not of the target, so a player that joins at
// the delay the manifest suggests finds media, and VLC plays.
func TestKeyframeIntervalDASH(t *testing.T) {
	t.Parallel()
	const every = 10 * time.Second
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	cam := srvLadder(clipInput(t, ffmpeg, "h264_aac.ts"), 240, 120)
	cam.Transcode.Video = &spec.VideoOptions{KeyframeIntervalSec: 10}
	cam.Outputs = &spec.Outputs{HLS: true, DASH: true}
	m.createStream(t, cam)
	pollUntil(t, serverWait+5*every, func() bool {
		return m.mediaGet(t, m.url(stream.OutDASH, "cam")).code == http.StatusOK &&
			len(mediaPlaylist(t, m.live("cam")+"cmaf/v0.m3u8").Segments) >= 4
	}, "four segments listed")

	man := mpd(t, m.live("cam"))
	require.Len(t, man.Periods, 1)
	for _, as := range man.Periods[0].AdaptationSets {
		for _, rep := range as.Representations {
			tpl := rep.SegmentTemplate
			if tpl == nil {
				tpl = as.SegmentTemplate
			}
			var span time.Duration
			for _, s := range tpl.Timeline.Resolve() {
				d := time.Duration(float64(s.D) / float64(tpl.Timescale) * float64(time.Second))
				assert.InDelta(t, every.Seconds(), d.Seconds(), 0.1, "representation %s: a segment", rep.ID)
				span += d
			}
			assert.GreaterOrEqual(t, time.Duration(man.TimeShiftBufferDepth)+100*time.Millisecond, span,
				"timeShiftBufferDepth covers what representation %s lists", rep.ID)
		}
	}
	assert.GreaterOrEqual(t, time.Duration(man.SuggestedPresentationDelay), 3*every-100*time.Millisecond, "three segments behind the live edge")
	// In a subtest: a host without VLC skips the play alone, and the
	// manifest's checks above still pass or fail.
	t.Run("vlc", func(t *testing.T) {
		vlcPlays(t, testpeer.VLC(t, "adaptive", "mp4", "avcodec"), ffprobe, m.url(stream.OutDASH, "cam"), true)
	})
}
