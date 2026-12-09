package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/internal/ts"
)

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

// TestPackagerFFprobe has ffprobe read every output of h264_aac.ts. The packager
// runs on the real clock with the epoch anchored in the past, so DASH and
// HLS clients see every segment available.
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
