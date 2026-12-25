package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand"
	"net/http"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// HLS and DASH: the packager on a fake clock, and HLS read by ffmpeg across
// a gap and refreshed across window eviction.
//
// The packager scenarios run a fixture through a pipeline into a live
// packager on a fake clock, serve its outputs over HTTP and read every one
// back (pipelineScenario): steady state, a loop and a config change (their
// epochs, discontinuities and periods), and garbage before the fixture with
// a cut inside it. The slow ones hand the packager a slow subscriber's
// deliveries, which lose hub frames inside an epoch, with or without the
// audio surviving. TestPackagerFFprobe has ffprobe read every output, the
// packager on the real clock.
//
// The HLS scenarios run the live packager on the real clock across a
// failover to a video-only source and back (gapSource):
// TestHLSFFmpegAcrossGap has ffmpeg 8 read the HLS fMP4 master across the
// stretch, and TestHLSAlignment refreshes the playlists while the gaps
// slide out of the window.

func TestPackagerSteady(t *testing.T) {
	for _, name := range []string{"h264_aac.ts", "h265_aac51.ts"} {
		t.Run(name, func(t *testing.T) {
			p, base, _ := pipelineScenario(t, fixtureBytes(t, name))
			assert.Len(t, p.Snapshot().Epochs, 1)
			assert.Zero(t, discontinuities(mediaPlaylist(t, base+"hls/index.m3u8")))
			assert.Len(t, mpd(t, base).Periods, 1)
		})
	}
}

func TestPackagerLoop(t *testing.T) {
	p, base, caps := pipelineScenario(t, fixtureBytes(t, "h264_aac_loop.ts"))
	assert.Len(t, p.Snapshot().Epochs, 2)
	assert.Equal(t, 1, discontinuities(mediaPlaylist(t, base+"hls/index.m3u8")), "hls-ts")
	for _, u := range cmafPlaylists(t, base) {
		assert.Equal(t, 1, discontinuities(mediaPlaylist(t, u)), u)
	}
	assert.Len(t, mpd(t, base).Periods, 2)
	for _, f := range []string{"hls-ts", "hls-fmp4", "dash"} {
		assert.Equal(t, []uint32{1, 2}, epochs(caps[f].Frames), f)
	}
}

func TestPackagerConfigChange(t *testing.T) {
	p, base, caps := pipelineScenario(t, fixtureBytes(t, "h264_aac_then_640.ts"))
	snap := p.Snapshot()
	require.Len(t, snap.Epochs, 2)

	// HLS-fMP4: the discontinuity of the video playlist switches EXT-X-MAP.
	video := mediaPlaylist(t, base+"cmaf/v0.m3u8")
	maps := map[string]bool{}
	for i, s := range video.Segments {
		maps[s.Map] = true
		if s.Discontinuity {
			require.Positive(t, i)
			assert.NotEqual(t, video.Segments[i-1].Map, s.Map, "a new EXT-X-MAP with the discontinuity")
			assert.Equal(t, "init-0-2.mp4", s.Map)
		}
	}
	assert.Equal(t, 1, discontinuities(video))
	assert.Len(t, maps, 2)
	assert.Equal(t, 1, discontinuities(mediaPlaylist(t, base+"hls/index.m3u8")), "hls-ts")

	// DASH: period 2 is 640x360 avc1.4D401E with no audio.
	m := mpd(t, base)
	require.Len(t, m.Periods, 2)
	require.Len(t, m.Periods[1].AdaptationSets, 1)
	set := m.Periods[1].AdaptationSets[0]
	assert.Equal(t, "video", set.ContentType)
	require.Len(t, set.Representations, 1)
	rep := set.Representations[0]
	assert.Equal(t, "avc1.4D401E", rep.Codecs)
	assert.Equal(t, 640, rep.Width)
	assert.Equal(t, 360, rep.Height)

	// The epoch 2 init served and read back: 640x360, avc1.4D401E.
	get(t, base+"cmaf/init-0-2.mp4")
	for _, f := range []string{"hls-ts", "hls-fmp4", "dash"} {
		seen := false
		for _, fr := range caps[f].Frames {
			if fr.Epoch != 2 {
				continue
			}
			require.Equal(t, media.KindVideo, fr.Kind(), "%s: epoch 2 has video only", f)
			if seen {
				continue
			}
			seen = true
			assert.Equal(t, 640, fr.Config.Width, f)
			assert.Equal(t, 360, fr.Config.Height, f)
			cs, err := media.CodecString(fr.Config)
			require.NoError(t, err)
			assert.Equal(t, "avc1.4D401E", cs, f)
		}
		assert.True(t, seen, "%s: epoch 2 read back", f)
	}
}

// slowRun is a packager fed by a slow subscriber.
type slowRun struct {
	steps  []step
	p      *live.Packager
	handed []hub.Delivery
	lost   int
}

func (r slowRun) handedFrames(k media.Kind) []media.Frame {
	var out []media.Frame
	for _, dl := range r.handed {
		if dl.Frame.Kind() == k {
			out = append(out, dl.Frame)
		}
	}
	return out
}

// slowPackage writes the Clock output of h264_aac_loop.ts into a hub with a
// subscriber of the given queue and, every `every` writes, hands up to
// `burst` deliveries to Packager.Handle, so the hub drops frames and the
// segmenter marks discontinuities within an epoch.
func slowPackage(t *testing.T, clk *fakeClock, queue, every, burst int) slowRun {
	t.Helper()
	r := slowRun{steps: clockSteps(t, "h264_aac_loop.ts", clk.Now)}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("slow", queue)
	r.p = live.NewPackager(h, live.Options{Window: packWindow, Now: clk.Now})
	take := func(dl hub.Delivery) {
		if dl.Lost > 0 {
			r.lost++
			require.True(t, dl.Frame.Key && dl.Frame.Kind() == media.KindVideo, "delivery after a loss is a video keyframe")
		}
		r.handed = append(r.handed, dl)
		r.p.Handle(dl)
	}
	for i, s := range r.steps {
		s.write(h)
		if (i+1)%every == 0 {
			for range burst {
				select {
				case dl := <-sub.C():
					take(dl)
				default:
				}
			}
		}
	}
	h.Close()
	for dl := range sub.C() {
		take(dl)
	}
	r.p.Flush()
	require.Zero(t, r.p.Errors())
	require.Zero(t, r.p.FallbackAnchors())
	return r
}

// lossSegments returns the indexes of the window's segments that are
// discontinuous without an epoch change, and checks that each starts on a
// video keyframe.
func lossSegments(t *testing.T, snap live.Snapshot) []int {
	t.Helper()
	var out []int
	for i, seg := range snap.Segments {
		if i == 0 || !seg.Discontinuity || seg.Epoch != snap.Segments[i-1].Epoch {
			continue
		}
		out = append(out, i)
		d, err := ts.NewDemuxer(bytes.NewReader(seg.TS))
		require.NoError(t, err)
		var first *media.Frame
		for {
			f, err := d.Read()
			if errors.Is(err, io.EOF) {
				break
			}
			require.NoError(t, err)
			if first == nil && f.Kind() == media.KindVideo {
				first = &f
			}
		}
		require.NotNil(t, first, "segment %d has video", seg.Seq)
		assert.True(t, first.Key, "segment %d after a loss starts on a keyframe", seg.Seq)
		assert.Zero(t, d.Stats().DroppedNoConfig, "segment %d", seg.Seq)
	}
	return out
}

// videoDTS returns the DTS of the video frames, sorted, relative to the
// first one.
func videoDTS(frames []media.Frame) []int64 {
	var out []int64
	for _, f := range frames {
		if f.Kind() == media.KindVideo {
			out = append(out, f.DTS)
		}
	}
	slices.Sort(out)
	for i := len(out) - 1; i >= 0; i-- {
		out[i] -= out[0]
	}
	return out
}

func minDTS(frames []media.Frame, k media.Kind) int64 {
	var lo int64 = 1 << 62
	for _, f := range frames {
		if f.Kind() == k {
			lo = min(lo, f.DTS)
		}
	}
	return lo
}

func epochRange(n uint32) []uint32 {
	out := make([]uint32, 0, n)
	for e := uint32(1); e <= n; e++ {
		out = append(out, e)
	}
	return out
}

// TestPackagerSlow hands the packager 8 deliveries every 40 writes from
// a queue-8 subscriber. The fixture muxes audio about 300 ms behind video,
// so each burst after a loss holds the keyframe that opens the next
// segment and audio presented before it, which the segmenter drops; the
// audio that would fall inside the segment is lost in the hub. The outputs
// carry every handed video frame and no audio.
func TestPackagerSlow(t *testing.T) {
	start := time.Now()
	clk := newFakeClock(packT0)
	r := slowPackage(t, clk, 8, 40, 8)
	content := advance(t, r.p, clk)
	snap := r.p.Snapshot()
	video, audio := r.handedFrames(media.KindVideo), r.handedFrames(media.KindAudio)
	t.Logf("written %d frames, handed %d (%d video, %d audio) in %d losses, content %v, %d segments, %d epochs",
		len(r.steps), len(r.handed), len(video), len(audio), r.lost, content, len(snap.Segments), len(snap.Epochs))

	// Deterministic for this fixture and pattern: 11 losses, one of them
	// across the epoch change, so 10 discontinuities within an epoch.
	assert.Equal(t, 11, r.lost)
	losses := lossSegments(t, snap)
	assert.Len(t, losses, 10)

	// Every handed audio frame follows a loss and is presented before the
	// keyframe delivered with that loss, which opens the next segment.
	var lossKey *media.Frame
	starts := map[int64]bool{}
	for _, seg := range snap.Segments {
		starts[seg.Start] = true
	}
	for _, dl := range r.handed {
		f := dl.Frame
		if dl.Lost > 0 {
			lossKey = &f
			assert.True(t, starts[f.PTS], "the keyframe at PTS %d opens a segment", f.PTS)
			continue
		}
		if f.Kind() == media.KindAudio {
			require.NotNil(t, lossKey, "audio at PTS %d follows a loss", f.PTS)
			assert.Less(t, f.PTS, lossKey.PTS, "audio is presented before the segment opened after the loss")
		}
	}

	base := serve(t, r.p, stepsFeed(r.steps))
	caps := readAll(t, base)
	for _, f := range []string{"hls-ts", "hls-fmp4", "dash"} {
		assert.Equal(t, videoDTS(video), videoDTS(caps[f].Frames),
			"%s: every handed video frame, in every epoch", f)
		assert.Zero(t, kindCounts(caps[f].Frames)[epochKind{1, media.KindAudio}], f)
		assert.Equal(t, len(video), len(caps[f].Frames), "%s: video only", f)
	}
	// HLS epochs count discontinuities: 1 + 11 (10 losses and the epoch
	// change); DASH periods follow the 2 epochs.
	assert.Equal(t, epochRange(12), epochs(caps["hls-ts"].Frames))
	assert.Equal(t, epochRange(12), epochs(caps["hls-fmp4"].Frames))
	assert.Equal(t, epochRange(2), epochs(caps["dash"].Frames))
	written := make([]media.Frame, 0, len(r.steps))
	for _, s := range r.steps {
		written = append(written, s.f)
	}
	assert.Equal(t, flat(kindCounts(written)), kindCounts(caps["http-ts"].Frames), "http-ts")
	t.Logf("scenario took %v", time.Since(start).Round(time.Millisecond))
}

// TestPackagerSlowAudio hands bursts long enough to reach past the
// audio mux lag, so audio survives each loss: its part after a loss is
// discontinuous and every track's part numbers stay hole-free.
func TestPackagerSlowAudio(t *testing.T) {
	start := time.Now()
	clk := newFakeClock(packT0)
	r := slowPackage(t, clk, slowAudioBurst, slowAudioEvery, slowAudioBurst)
	content := advance(t, r.p, clk)
	snap := r.p.Snapshot()
	video, audio := r.handedFrames(media.KindVideo), r.handedFrames(media.KindAudio)
	t.Logf("written %d frames, handed %d (%d video, %d audio) in %d losses, content %v, %d segments, %d epochs",
		len(r.steps), len(r.handed), len(video), len(audio), r.lost, content, len(snap.Segments), len(snap.Epochs))
	// Deterministic for this fixture and pattern: 7 losses, one of them
	// across the epoch change.
	assert.Equal(t, 7, r.lost)
	losses := lossSegments(t, snap)
	require.Len(t, losses, 6)

	// Part numbers run from 0 with no holes per track.
	parts := map[int][]live.CMAFPart{}
	for _, seg := range snap.Segments {
		for _, part := range seg.Parts {
			parts[part.Track] = append(parts[part.Track], part)
		}
	}
	require.Len(t, parts, 2)
	for track, ps := range parts {
		for i, part := range ps {
			assert.Equal(t, uint64(i), part.N, "track %d part numbering", track)
		}
	}

	// After each loss, the audio track's next part is discontinuous, and
	// its fMP4 playlist entry carries EXT-X-DISCONTINUITY.
	base := serve(t, r.p, stepsFeed(r.steps))
	audioPL := mediaPlaylist(t, base+"cmaf/a1.m3u8")
	disc := map[string]bool{}
	uris := make([]string, 0, len(audioPL.Segments))
	for _, s := range audioPL.Segments {
		disc[s.URI] = s.Discontinuity
		uris = append(uris, s.URI)
	}
	for i, u := range uris {
		assert.Equal(t, fmt.Sprintf("1-%d.m4s", i), u, "audio playlist numbering")
	}
	for i, seg := range mediaPlaylist(t, base+"cmaf/v0.m3u8").Segments {
		assert.Equal(t, fmt.Sprintf("0-%d.m4s", i), seg.URI, "video playlist numbering")
	}
	for _, li := range losses {
		seg := snap.Segments[li]
		var part *live.CMAFPart
		for _, p := range seg.Parts {
			if p.Track == 1 {
				part = &p
			}
		}
		require.NotNil(t, part, "segment %d after a loss has audio", seg.Seq)
		assert.True(t, part.Discontinuity, "audio part %d after a loss is discontinuous", part.N)
		assert.True(t, disc[fmt.Sprintf("1-%d.m4s", part.N)], "audio part %d has EXT-X-DISCONTINUITY", part.N)
	}

	// Handed frames in the capture timeline: the captures carry every
	// handed video frame, so the first video DTS maps the timelines.
	firstLoss := snap.Segments[losses[0]].Start
	caps := readAll(t, base)
	for _, f := range []string{"hls-fmp4", "dash"} {
		assert.Equal(t, videoDTS(video), videoDTS(caps[f].Frames),
			"%s: every handed video frame", f)
		off := minDTS(caps[f].Frames, media.KindVideo) - minDTS(video, media.KindVideo)
		n := 0
		for _, fr := range caps[f].Frames {
			if fr.Kind() == media.KindAudio && fr.PTS-off >= firstLoss {
				n++
			}
		}
		assert.Positive(t, n, "%s: audio after a loss", f)
		t.Logf("%s: %d audio frames at or after the first loss (PTS %d)", f, n, firstLoss)
	}
	t.Logf("%d losses within an epoch; scenario took %v", len(losses), time.Since(start).Round(time.Millisecond))
}

// garbled returns h264_aac.ts behind 1000 random bytes with no sync byte,
// with 50 bytes cut out at cut (an offset into the fixture) when cut >= 0.
func garbled(t *testing.T, cut int) []byte {
	t.Helper()
	clip := fixtureBytes(t, "h264_aac.ts")
	if cut >= 0 {
		clip = slices.Delete(clip, cut, cut+50)
	}
	out := make([]byte, 1000, 1000+len(clip))
	rand.New(rand.NewSource(1)).Read(out) //nolint:gosec // deterministic test data
	for i, b := range out {
		if b == 0x47 {
			out[i] = 0
		}
	}
	return append(out, clip...)
}

func TestPackagerGarbageInput(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cut          int
		video, audio int
	}{
		{"video-loss", 188 * 855, 149, 282},
		{"audio-loss", 188*900 + 100, 150, 266},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _, caps := pipelineScenario(t, garbled(t, tc.cut))
			assert.Len(t, p.Snapshot().Epochs, 1)
			// h264_aac.ts delivers 150 video and 282 audio frames whole;
			// each cut loses frames of one kind only. pipelineScenario has
			// checked every format against the frames written.
			want := kindMap{{1, media.KindVideo}: tc.video, {1, media.KindAudio}: tc.audio}
			for _, f := range formats {
				assert.Equal(t, want, kindCounts(caps[f].Frames), f)
			}
		})
	}
}

// probeStream is the part of ffprobe's JSON output the test checks.
type probeStream struct {
	CodecType  string `json:"codec_type"`
	CodecName  string `json:"codec_name"`
	Width      int    `json:"width"`
	Height     int    `json:"height"`
	Channels   int    `json:"channels"`
	SampleRate string `json:"sample_rate"`
}

// TestPackagerFFprobe has ffprobe read every output of h264_aac.ts. The
// packager runs on the real clock with the epoch anchored in the past, so
// DASH and HLS clients see every segment available.
func TestPackagerFFprobe(t *testing.T) {
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe not installed")
	}
	data := fixtureBytes(t, "h264_aac.ts")
	var last int64
	for _, s := range clockSteps(t, "h264_aac.ts", time.Now) {
		last = max(last, s.f.PTS)
	}
	content := media.ToDuration(last)
	t0 := time.Now().Add(-content - 5*time.Second)
	fd := pipelineFeed(data, func() time.Time { return t0 })
	p, _ := packFeed(t, fd, time.Now)
	snap := p.Snapshot()
	require.Len(t, snap.Segments, snap.Listed, "every segment is listed")
	base := serve(t, p, fd)

	want := []probeStream{
		{CodecType: "audio", CodecName: "aac", Channels: 2, SampleRate: "48000"},
		{CodecType: "video", CodecName: "h264", Width: 320, Height: 240},
	}
	for _, out := range []string{"hls/index.m3u8", "cmaf/master.m3u8", "cmaf/index.mpd", "stream.ts"} {
		t.Run(strings.ReplaceAll(out, "/", "_"), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			start := time.Now()
			cmd := exec.CommandContext(ctx, ffprobe, "-v", "warning",
				"-show_entries", "stream=codec_type,codec_name,width,height,channels,sample_rate",
				"-of", "json", base+out)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			b, err := cmd.Output()
			require.NoError(t, err, e2eShow(stderr.String()))
			var res struct {
				Streams []probeStream `json:"streams"`
			}
			require.NoError(t, json.Unmarshal(b, &res))
			got := slices.Clone(res.Streams)
			slices.SortFunc(got, func(a, b probeStream) int { return strings.Compare(a.CodecType, b.CodecType) })
			assert.Equal(t, want, got, "streams %+v", res.Streams)
			assert.Empty(t, stderr.String(), "ffprobe stderr")
			t.Logf("%s: %+v in %v; stderr %q", out, res.Streams, time.Since(start).Round(time.Millisecond), e2eShow(stderr.String()))
		})
	}
}

// The audio-surviving slow variant: a queue and burst of slowAudioBurst
// every slowAudioEvery writes. 48 every 56 or 96 instead lands a hub loss
// right after epoch 2's first keyframe, so that epoch's first segment has
// no audio and its audio starts later inside the epoch. The consequences
// are a DASH track-start-offset violation (DASH cannot signal a mid-period
// discontinuity) and unequal discontinuity counts across the HLS-fMP4
// renditions. That is an accepted degraded-mode limitation, Ruling R7: the
// content was genuinely lost, so these values keep the test off it.
const (
	slowAudioBurst = 48
	slowAudioEvery = 64
)

// gapSource runs, through a live packager on the real clock, h264_aac.ts
// looped twice (12 s), then h264_640.ts looped three times (6 s of
// video-only 640x360), then h264_aac.ts looped av times, one input after
// the other (two failovers, three epochs), and serves the HTTP outputs as
// stream s. It returns the origin.
func gapSource(t *testing.T, ffmpeg string, av int) (*pipelineRun, *live.Packager, string) {
	t.Helper()
	return failoverSource(t, ffmpeg, "h264_640.ts", 3, av)
}

// framecrcLine is one frame of ffmpeg's framecrc output, in seconds.
type framecrcLine struct {
	stream int
	at     float64
}

// parseFramecrc parses ffmpeg's framecrc output: "#tb N: num/den" headers,
// then "stream, dts, pts, duration, size, crc" per frame.
func parseFramecrc(t *testing.T, out []byte) []framecrcLine {
	t.Helper()
	tb := map[int]float64{}
	var lines []framecrcLine
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if rest, ok := strings.CutPrefix(line, "#tb "); ok {
			idx, frac, _ := strings.Cut(rest, ":")
			num, den, _ := strings.Cut(strings.TrimSpace(frac), "/")
			i, err1 := strconv.Atoi(idx)
			n, err2 := strconv.ParseFloat(num, 64)
			d, err3 := strconv.ParseFloat(den, 64)
			require.NoError(t, errors.Join(err1, err2, err3), e2eShow(line))
			tb[i] = n / d
			continue
		}
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, ",")
		require.GreaterOrEqual(t, len(f), 3, e2eShow(line))
		s, err := strconv.Atoi(strings.TrimSpace(f[0]))
		require.NoError(t, err, e2eShow(line))
		pts, err := strconv.ParseInt(strings.TrimSpace(f[2]), 10, 64)
		require.NoError(t, err, e2eShow(line))
		lines = append(lines, framecrcLine{stream: s, at: float64(pts) * tb[s]})
	}
	require.NoError(t, sc.Err())
	return lines
}

// largestGap returns the largest step between consecutive times of stream
// s (sorted), with the times around it.
func largestGap(lines []framecrcLine, s int) (gap, from, to float64, n int) {
	var at []float64
	for _, l := range lines {
		if l.stream == s {
			at = append(at, l.at)
		}
	}
	slices.Sort(at)
	for i := 1; i < len(at); i++ {
		if d := at[i] - at[i-1]; d > gap {
			gap, from, to = d, at[i-1], at[i]
		}
	}
	return gap, from, to, len(at)
}

// TestHLSFFmpegAcrossGap has ffmpeg read the HLS fMP4 master of a live
// stream across a video-only stretch (gapSource: 12 s of A/V, 6 s of video
// only, 12 s of A/V), from its first listed segment until EXT-X-ENDLIST,
// decoding both streams to framecrc: ffmpeg exits 0, audio is decoded
// before the stretch and after it, with the stretch as its only hole, and
// video throughout. Its warnings (the gap entries it may try to load) are
// recorded.
//
// The reader is ffmpeg 8 or later (testpeer.FFmpeg8; CI's is a pinned
// static build), not the distribution's ffmpeg: ffmpeg 6.1 (Ubuntu 24.04's)
// loads gap entries' URIs, which fail, and its HLS demuxer then reads no
// more of that rendition, so the audio ends at the stretch. It does the same
// with a VOD playlist and segments written by its own hls muxer, three audio
// segments missing and no EXT-X-GAP or EXT-X-DISCONTINUITY (259 of 863
// audio frames, none after the first missing one), where ffmpeg 8 resumes
// after the hole. 7 is untried.
func TestHLSFFmpegAcrossGap(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffmpeg8 := testpeer.FFmpeg8(t)
	r, p, origin := gapSource(t, ffmpeg, 2)
	waitListed(t, p, 2)
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg8, "-hide_banner", "-nostdin", "-v", "warning",
		"-live_start_index", "0", "-i", origin+"/live/s/cmaf/master.m3u8",
		"-map", "0:v", "-map", "0:a", "-f", "framecrc", "-")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	require.NoError(t, cmd.Start())
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	r.check(t, []uint32{1, 2, 3})
	var err error
	select {
	case err = <-done:
	case <-time.After(60 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatalf("ffmpeg did not exit after the stream ended; stderr %s", e2eShow(stderr.String()))
	}
	require.NoError(t, err, e2eShow(stderr.String()))
	lines := parseFramecrc(t, stdout.Bytes())
	agap, afrom, ato, an := largestGap(lines, 1)
	vgap, _, _, vn := largestGap(lines, 0)
	var before, after, during int
	for _, l := range lines {
		switch {
		case l.stream == 1 && l.at <= afrom:
			before++
		case l.stream == 1 && l.at >= ato:
			after++
		case l.stream == 0 && l.at > afrom && l.at < ato:
			during++
		}
	}
	t.Logf("ffmpeg: %d video frames (largest step %.3f s), %d audio frames: %d before %.3f s, %d from %.3f s (hole %.3f s); %d video frames in the hole; stderr:\n%s",
		vn, vgap, an, before, afrom, after, ato, agap, during, e2eShow(stderr.String()))
	assert.InDelta(t, 6, agap, 1.5, "the audio hole is the video-only stretch")
	assert.Greater(t, before, 2*gopAudio, "audio decoded before the stretch")
	assert.Greater(t, after, 2*gopAudio, "audio decoded after the stretch")
	assert.Greater(t, during, 4*gopVideo, "video decoded through the stretch")
	assert.Less(t, vgap, 1.0, "no hole in the video")
}

// hlsEntry is what one playlist lists for one media sequence number.
type hlsEntry struct {
	uri, mapURI string
	dur         time.Duration
	disc, gap   bool
}

// TestHLSAlignment runs gapSource (12 s of A/V, 6 s of video only, 18 s
// of A/V; a 6-segment window, so the gaps slide out of it) and refreshes
// the HLS fMP4 playlists every 200 ms until EXT-X-ENDLIST. At every refresh
// taken while the packager's window did not change, the renditions have
// equal MEDIA-SEQUENCE, DISCONTINUITY-SEQUENCE, entry counts and
// discontinuity flags; no listed entry ever changes between refreshes (RFC
// 8216 section 6.2.1); the audio rendition lists gap entries during the
// stretch, which answer 404, and none once the window has slid past them.
// conform.ReadHLS, polling with AlignedSequences, reads the stream clean.
func TestHLSAlignment(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	r, p, origin := gapSource(t, ffmpeg, 3)
	base := origin + "/live/s/cmaf/"
	waitListed(t, p, 1)
	capCh := make(chan capResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), runLimit)
		defer cancel()
		// A polling read stops at EXT-X-ENDLIST or once Duration is
		// captured, so Duration is longer than the stream.
		c, err := conform.ReadHLS(ctx, base+"master.m3u8",
			conform.ReadOptions{AlignedSequences: true, Timeout: tsOutRead, Duration: runLimit})
		capCh <- capResult{c, err}
	}()
	go r.wait() // closes the hub at the source's end, which ends the playlists

	seen := map[string]map[uint64]hlsEntry{}
	type window struct {
		first  uint64
		listed int
		ended  bool
	}
	key := func() window {
		s := p.Snapshot()
		w := window{listed: s.Listed, ended: s.Ended}
		if len(s.Segments) > 0 {
			w.first = s.Segments[0].Seq
		}
		return w
	}
	var refreshes, skipped, maxGaps, lastGaps int
	gap404 := false
	deadline := time.Now().Add(runLimit)
	for time.Now().Before(deadline) {
		before := key()
		m, err := hls.ParseMultivariant(get(t, base+"master.m3u8"))
		require.NoError(t, err)
		pls := map[string]hls.MediaPlaylist{}
		var names []string
		for _, v := range m.Variants {
			names = append(names, v.URI)
		}
		for _, rd := range m.Renditions {
			if rd.URI != "" {
				names = append(names, rd.URI)
			}
		}
		for _, n := range names {
			pls[n] = mediaPlaylist(t, base+n)
		}
		if key() != before {
			skipped++
			continue
		}
		refreshes++
		ended := true
		gaps := 0
		ref := pls[names[0]]
		for _, n := range names {
			pl := pls[n]
			ended = ended && pl.Ended
			require.Equal(t, ref.MediaSequence, pl.MediaSequence, "refresh %d: %s MEDIA-SEQUENCE", refreshes, n)
			require.Equal(t, ref.DiscontinuitySequence, pl.DiscontinuitySequence, "refresh %d: %s DISCONTINUITY-SEQUENCE", refreshes, n)
			require.Len(t, pl.Segments, len(ref.Segments), "refresh %d: %s entries", refreshes, n)
			if seen[n] == nil {
				seen[n] = map[uint64]hlsEntry{}
			}
			for i, s := range pl.Segments {
				require.Equal(t, ref.Segments[i].Discontinuity, s.Discontinuity, "refresh %d: %s entry %d discontinuity", refreshes, n, i)
				msn := pl.MediaSequence + uint64(i)
				e := hlsEntry{uri: s.URI, mapURI: s.Map, dur: s.Duration, disc: s.Discontinuity, gap: s.Gap}
				if old, ok := seen[n][msn]; ok {
					require.Equal(t, old, e, "refresh %d: %s entry %d changed", refreshes, n, msn)
				}
				seen[n][msn] = e
				if s.Gap {
					gaps++
					if !gap404 {
						resp, err := http.Get(base + s.URI) //nolint:noctx // test against a local server
						require.NoError(t, err)
						_ = resp.Body.Close()
						assert.Equal(t, http.StatusNotFound, resp.StatusCode, s.URI)
						gap404 = true
					}
				}
			}
		}
		maxGaps, lastGaps = max(maxGaps, gaps), gaps
		if ended {
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	r.check(t, []uint32{1, 2, 3})
	t.Logf("%d refreshes (%d skipped while the window moved); at most %d gap entries listed, %d at the end; playlists %v",
		refreshes, skipped, maxGaps, lastGaps, slices.Sorted(maps.Keys(seen)))
	assert.Greater(t, refreshes, 50)
	assert.Positive(t, maxGaps, "gap entries during the video-only stretch")
	assert.True(t, gap404, "a gap URI answered")
	assert.Zero(t, lastGaps, "the window slid past the gaps")
	select {
	case res := <-capCh:
		require.NoError(t, res.err)
		assert.Empty(t, res.c.Violations)
		assert.Positive(t, res.c.HLSGaps)
		t.Logf("conform: %d frames %s, %d gap entries", len(res.c.Frames), kindCounts(res.c.Frames), res.c.HLSGaps)
	case <-time.After(tsOutRead):
		t.Fatal("conform.ReadHLS did not end")
	}
}
