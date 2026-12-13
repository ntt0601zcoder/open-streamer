package e2e

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/internal/ts"
)

// The output scenarios close M3's output matrix. TestOutputsMatrix fills the
// cells that no earlier scenario covers, each read back with conform and
// with ffprobe or ffmpeg: B-frames on the HTTP outputs, the slow consumer on
// HTTP-TS, and all four scenarios on SRT. TestOutputsMediaMTXPull has MediaMTX
// pull our HLS and SRT outputs. The HLS scenarios across a failover are in
// hls_dash_test.go, libsrt's ffmpeg in srt_test.go, and the VLC-class clients
// in peers_test.go.

const (
	// srtAddr and httpAddr are the fixed SRT and HTTP addresses
	// that the RTSP MediaMTX pulls its paths m3b3hls, m3b3hlsts and
	// m3b3srt from (CI's step and the local container set
	// MTX_PATHS_M3B3*_SOURCE to them).
	srtAddr  = "127.0.0.1:19363"
	httpAddr = "127.0.0.1:19364"
)

// clockStepsData is clockSteps over the TS bytes data.
func clockStepsData(t *testing.T, data []byte, now func() time.Time) []step {
	t.Helper()
	d, err := ts.NewDemuxer(bytes.NewReader(data))
	require.NoError(t, err)
	c := clock.New(clock.Options{Kinds: d.TrackKinds(), Now: now})
	var out []step
	var anchored uint32
	add := func(frames []media.Frame) {
		for _, f := range frames {
			s := step{f: f}
			if f.Epoch > anchored {
				for _, e := range c.Epochs() {
					if e.ID > anchored {
						s.anchors = append(s.anchors, media.Anchor{Epoch: e.ID, Start: e.Start, Wall: e.Wall})
						anchored = e.ID
					}
				}
			}
			out = append(out, s)
		}
	}
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		add(c.Push(f))
	}
	add(c.Flush())
	return out
}

// burstFeed writes steps into h at their pace from now, except that once
// the stream time at has been written it waits for ready, writes the next
// burst of stream time at once and paces the rest from there. It closes h
// at the end; the channel it returns is closed then.
func burstFeed(ctx context.Context, h *hub.Hub, steps []step, at, burst time.Duration, ready <-chan struct{}) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer h.Close()
		first := steps[0].f.DTS
		base := time.Now()
		waited := false
		for _, s := range steps {
			pos := media.ToDuration(s.f.DTS - first)
			var due time.Time
			switch {
			case pos < at:
				due = base.Add(pos)
			case pos < at+burst:
				if !waited {
					waited = true
					select {
					case <-ready:
					case <-ctx.Done():
						return
					}
					base = time.Now()
				}
			default:
				due = base.Add(pos - at - burst)
			}
			if d := time.Until(due); d > 0 {
				select {
				case <-time.After(d):
				case <-ctx.Done():
					return
				}
			}
			s.write(h)
		}
	}()
	return done
}

// TestOutputsMatrix fills the output-matrix cells that no earlier scenario
// covers (the audit is in the M3b3 report): each output read back with conform,
// and with ffprobe or ffmpeg.
//
//   - <http output>/b-frames: h264_pyramid.ts (a B-pyramid, decode delay
//     3) packaged and read back by conform from HLS fMP4, HLS TS, DASH and
//     HTTP-TS with every frame written (pipelineScenario), and ffprobe's
//     video packets of that output carrying the fixture's composition
//     offsets and key flags. Our MPD stays dynamic after the stream ends,
//     so ffmpeg's DASH demuxer, which starts at the first segment, would
//     wait for more: ffprobe reads the first 5 s of DASH.
//
//   - http-ts/slow-consumer: a client behind slowProxy stops reading for
//     4 s; it resumes after hub loss at a keyframe with the PAT and PMT,
//     the discontinuity_indicator on every PID, no delta after a gap and
//     no audio presented before the keyframe (tsGaps, tsResumes); conform
//     reads its bytes clean and ffmpeg decodes them with -xerror. A normal
//     client gets exactly the hub's frames.
//
//   - srt/<scenario>: steady state (H.264 and H.265), epoch change (to a
//     new resolution, and to a video-only source), slow consumer (a burst
//     of 6 s of stream written at once into the hub, past the queue of the
//     SRT viewers) and B-frames, read by conform.ReadTS with the SRT-only
//     strict rules, and by ffprobe or ffmpeg with libsrt.
//
//   - push-out/ffprobe: h264_pyramid.ts, looped twice, pushed to MediaMTX and
//     read back from it by ffprobe over RTMP: H.264 and AAC, video packets with
//     composition offsets. (The push-out's four scenarios are read back with
//     our RTMP pull and conform's frame rules in the scenarios of
//     rtmp_output_test.go.)
//
// The SRT viewers of the slow-consumer cell lose frames because the hub
// outruns their paced writers (srtout's token bucket), not because of the
// network: an SRT link slower than the stream ends the viewer as stalled
// instead (TestSRTStalledReceiverEnded).
func TestOutputsMatrix(t *testing.T) {
	t.Parallel()
	// One conform read of the four HTTP outputs and one packaging for
	// ffprobe serve the four b-frames cells.
	_, _, caps := pipelineScenario(t, fixtureBytes(t, "h264_pyramid.ts"))
	base := probeBase(t, "h264_pyramid.ts")
	for _, out := range []struct {
		name, path string
		extra      []string
	}{
		{"hls-fmp4", "cmaf/master.m3u8", nil},
		{"hls-ts", "hls/index.m3u8", nil},
		{"dash", "cmaf/index.mpd", []string{"-read_intervals", "%+5"}},
		{"http-ts", "stream.ts", nil},
	} {
		t.Run(out.name+"/b-frames", func(t *testing.T) {
			t.Parallel()
			ffprobe := testpeer.Require(t, "ffprobe")
			assert.Empty(t, caps[out.name].Violations)
			ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
			defer cancel()
			pkts, err := probeVideoTimes(ctx, ffprobe, base+out.path, out.extra...)
			require.NoError(t, err)
			want := pyramidRef(t)
			require.GreaterOrEqual(t, len(pkts), len(want)/2, "ffprobe read most of the clip")
			reordered := assertReorder(t, want, pkts, true)
			assert.Positive(t, reordered, "packets with a composition offset")
			t.Logf("%s: conform %s; ffprobe %d of %d video packets, %d reordered", out.name,
				kindCounts(caps[out.name].Frames), len(pkts), len(want), reordered)
		})
	}
	t.Run("http-ts/slow-consumer", func(t *testing.T) {
		testHTTPTSSlowConsumer(t, func(t *testing.T) *pipelineRun {
			t.Helper()
			clip := loopClip(t, testpeer.Require(t, "ffmpeg"), "h264_aac.ts", 3, 0)
			return startRun(t, runOptions{inputs: []string{fileURL(clip, "")}})
		})
	})
	t.Run("srt/steady-state", func(t *testing.T) {
		t.Parallel()
		for _, tc := range srtSteadyClips {
			t.Run(tc.name, func(t *testing.T) {
				testSRTSteady(t, func(t *testing.T) *pipelineRun {
					t.Helper()
					clip := loopClip(t, testpeer.Require(t, "ffmpeg"), tc.name, 2, 0)
					return startRun(t, runOptions{inputs: []string{fileURL(clip, "")}})
				}, tc.video, tc.probe)
			})
		}
	})
	t.Run("srt/epoch-change", testSRTEpochChange)
	t.Run("srt/slow-consumer", testSRTSlowConsumer)
	t.Run("srt/b-frames", testSRTBFrames)
	t.Run("push-out/ffprobe", testPushOutFFprobe)
}

// srtSteadyClips are the srt/steady-state rows: the fixture looped twice,
// its video codec, and what ffprobe lists.
var srtSteadyClips = []struct {
	name  string
	video media.Codec
	probe []string
}{
	{"h264_aac.ts", media.CodecH264, []string{"video:h264", "audio:aac"}},
	{"h265_aac51.ts", media.CodecH265, []string{"video:hevc", "audio:aac"}},
}

// widths returns the distinct video widths of frames, in order.
func widths(frames []media.Frame) []int {
	var out []int
	for _, f := range frames {
		if f.Kind() != media.KindVideo || f.Config == nil {
			continue
		}
		if len(out) == 0 || out[len(out)-1] != f.Config.Width {
			out = append(out, f.Config.Width)
		}
	}
	return out
}

func testSRTEpochChange(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.FFmpegSRT(t)
	// ffmpeg decodes 15 s of stream: the 12 s primary and 3 s of the 6 s
	// backup. libsrt reports a sender's end of stream as an I/O error,
	// which -xerror makes fatal (TestSRTOutputFFmpeg). An output's -t waits
	// for every stream of the output to reach it, so the audio of the
	// video-only row has an output of its own, which ends before the
	// failover.
	for _, tc := range []struct {
		backup string
		passes int
		out    []string
	}{
		{"h264_aac_640.ts", 1, []string{"-t", "15", "-f", "null", "-"}},
		{"h264_640.ts", 3, []string{"-map", "0:v", "-t", "15", "-f", "null", "-", "-map", "0:a", "-t", "9", "-f", "null", "-"}},
	} {
		t.Run(tc.backup, func(t *testing.T) {
			t.Parallel()
			primary := fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 2, 0), "")
			r := startRun(t, runOptions{
				inputs: []string{primary, fileURL(loopClip(t, ffmpeg, tc.backup, tc.passes, 0), "")},
				open:   failAtEOF(primary),
			})
			o := serveSRT(t, "", srtout.Options{}, map[string]*hub.Hub{"s": r.h})
			waitAV(t, r.h)
			capCh := readTS(o.url())
			f := startFFmpeg(t, ffmpeg, append([]string{"-xerror", "-i", o.url()}, tc.out...)...)

			r.check(t, []uint32{1, 2})
			c := waitCapture(t, capCh)
			assert.Empty(t, c.Violations)
			assertTSMatchesHub(t, r.col.frames, c.Frames)
			assert.Equal(t, []int{320, 640}, widths(c.Frames))
			f.requireExited(t)
			assert.Empty(t, f.stderr.String(), "ffmpeg stderr")
			require.Eventually(t, func() bool { return o.srv.Stats().Conns == 0 }, tsOutRead, 10*time.Millisecond)
			st := o.srv.Stats()
			assert.Zero(t, st.EndedCodecChange)
			assert.Zero(t, st.Resyncs)
			assert.Equal(t, uint64(1), st.EndedHubClosed, "conform read to the end")
			t.Logf("hub %s; read %s; srt %+v", kindCounts(r.col.frames), kindCounts(c.Frames), st)
		})
	}
}

func testSRTSlowConsumer(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	data, err := os.ReadFile(loopClip(t, ffmpeg, "h264_aac.ts", 3, 0))
	require.NoError(t, err)
	steps := clockStepsData(t, data, time.Now)
	h := hub.New(hub.Options{})
	tap := collect(h, "tap")
	o := serveSRT(t, "", srtout.Options{Queue: 32}, map[string]*hub.Hub{"s": h})
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan struct{})
	fed := burstFeed(ctx, h, steps, 3*time.Second, 6*time.Second, ready)
	t.Cleanup(func() {
		cancel()
		<-fed
	})
	waitAV(t, h)
	capCh := readTS(o.url())
	rawCh := rawSRT(o.addr, tsOutApp+"/s")
	require.Eventually(t, func() bool { return o.srv.Stats().Conns == 2 }, tsOutRead, 5*time.Millisecond, "two receivers")
	close(ready)

	select {
	case <-fed:
	case <-time.After(runLimit):
		t.Fatal("the feed did not end")
	}
	<-tap.done
	c := waitCapture(t, capCh)
	raw := waitRawResult(t, rawCh)
	require.Eventually(t, func() bool { return o.srv.Stats().Conns == 0 }, tsOutRead, 10*time.Millisecond)
	st := o.srv.Stats()
	assert.Empty(t, c.Violations)
	require.Positive(t, st.Resyncs, "the receivers lost frames")
	assert.Equal(t, uint64(2), st.EndedHubClosed, "both receivers read to the end")
	gapsConform := tsResumes(t, tap.frames, c.Frames)
	assert.Positive(t, gapsConform)
	resumes := tsGaps(t, raw)
	require.Positive(t, resumes, "the raw receiver resumed after hub loss")
	rf := tsFrames(t, raw)
	assert.Equal(t, resumes, tsResumes(t, tap.frames, rf), "a gap in the frames at every resume")
	assert.Empty(t, decodeBytes(t, ffmpeg, raw))
	assert.LessOrEqual(t, uint64(resumes+gapsConform), st.Resyncs)
	t.Logf("hub %s; conform %s with %d gaps; raw %s with %d resumes; srt %+v",
		kindCounts(tap.frames), kindCounts(c.Frames), gapsConform, kindCounts(rf), resumes, st)
}

func testSRTBFrames(t *testing.T) {
	t.Parallel()
	ffprobe := testpeer.Require(t, "ffprobe", "srt")
	r := startRun(t, runOptions{inputs: []string{fixtureFile(t, "h264_pyramid.ts")}})
	o := serveSRT(t, "", srtout.Options{}, map[string]*hub.Hub{"s": r.h})
	waitAV(t, r.h)
	capCh := readTS(o.url())
	probeCh := inBackground(func(ctx context.Context) ([]probeTime, error) {
		return probeVideoTimes(ctx, ffprobe, o.url())
	})

	r.check(t, []uint32{1})
	c := waitCapture(t, capCh)
	assert.Empty(t, c.Violations)
	assertTSMatchesHub(t, r.col.frames, c.Frames)
	pr := <-probeCh
	require.NoError(t, pr.err)
	require.NotEmpty(t, pr.v)
	reordered := assertReorder(t, hubTimes(r.col.frames), pr.v, false)
	assert.Positive(t, reordered, "packets with a composition offset")
	t.Logf("hub %s; read %s; ffprobe %d video packets, %d reordered", kindCounts(r.col.frames),
		kindCounts(c.Frames), len(pr.v), reordered)
}

func testPushOutFFprobe(t *testing.T) {
	t.Parallel()
	mtx := testpeer.MediaMTX(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe", "rtmp")
	src := startRun(t, runOptions{inputs: []string{fileURL(loopClip(t, ffmpeg, "h264_pyramid.ts", 2, 0), "")}})
	u := "rtmp://" + mtx + "/" + mtxPath("m3b3-probe")
	p, err := rtmppush.New(src.h, u, rtmppush.Options{})
	require.NoError(t, err)
	done, perr := runPusher(t, p)
	go src.wait() // closes the hub at the source's end, which ends the push
	var streams []string
	require.Eventually(t, func() bool {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := probeStreams(ctx, ffprobe, u)
		streams = s
		return err == nil && len(s) == 2
	}, outMTXReady, 100*time.Millisecond, "ffprobe reads the push target")
	assert.ElementsMatch(t, []string{"video:h264", "audio:aac"}, streams)
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	defer cancel()
	pkts, err := probeVideoTimes(ctx, ffprobe, u)
	require.NoError(t, err)
	reordered, keys := 0, 0
	for _, pk := range pkts {
		if pk.pts-pk.dts > 0.0005 {
			reordered++
		}
		if pk.key {
			keys++
		}
	}
	assert.Positive(t, reordered, "packets with a composition offset")
	assert.Positive(t, keys, "keyframes")
	<-done
	require.NoError(t, *perr)
	src.check(t, []uint32{1})
	t.Logf("ffprobe %v; %d video packets, %d reordered, %d keys; push %+v", streams, len(pkts), reordered, keys, p.Stats())
}

// TestOutputsMediaMTXPull has MediaMTX pull, on demand, our HLS fMP4 (path
// m3b3hls), HLS TS (m3b3hlsts) and SRT (m3b3srt) outputs of h264_aac.ts
// looped four times, from the fixed ports 19364 (HTTP) and 19363 (SRT), and
// our RTSP pull read each path over TCP: one epoch of violation-free frames
// (the tracks' start offset within mtxPullStartOffset) with no offset jump.
// DASH and HTTP-TS are not MediaMTX sources (ruling R-PF2). Each path is
// warmed with a throwaway reader and joined 1 s later (settleRTSP); an HLS
// path is warmed 1 s after a segment is listed, and an HLS row whose read
// MediaMTX still ends runs once more (the retry is logged).
func TestOutputsMediaMTXPull(t *testing.T) {
	t.Parallel()
	mtx := testpeer.MediaMTXPull(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	// The rows run one after the other on the fixed ports.
	for _, path := range []string{"m3b3hls", "m3b3hlsts", "m3b3srt"} {
		t.Run(path, func(t *testing.T) {
			// An HLS row that hits gohlslib's reload phase (below) despite
			// the offset, seen as MediaMTX ending our read, runs once more;
			// each attempt is a subtest, so that its ports are free after it.
			hls := path != "m3b3srt"
			for n := 1; ; n++ {
				retry := false
				t.Run(fmt.Sprintf("attempt-%d", n), func(t *testing.T) {
					retry = mediaMTXPullRow(t, mtx, ffmpeg, path, hls && n == 1)
				})
				if !retry {
					return
				}
				t.Logf("%s: MediaMTX's HLS source stopped during attempt %d (gohlslib's reload phase): retrying once", path, n)
			}
		})
	}
}

// mtxPullStartOffset is the track-start-offset bound of the MediaMTX pull
// rows: the default 40 ms plus 160 ms, h264_aac.ts's largest video PTS −
// DTS (14400 ticks). MediaMTX's RTSP timing of these sources places audio
// that much late against video: with the hub's frames matched by payload to
// what our reader got, every frame of a row reads with audio 155 to 160 ms
// later relative to video than in the hub, on the HLS fMP4, HLS TS and SRT
// sources alike, before and after the segmenter's audio cut (ruling R-F3).
// The PLAY response's RTP-Info and the sender reports both carry it, so a
// receiver that follows them, as RFC 3550 asks, keeps it; that matches
// MediaMTX timing video by decode time while its RTP timestamps carry the
// PTS. A reader that joins up to 160 ms before a keyframe, and so keeps the
// audio just ahead of it, sees its audio start up to 160 ms after its
// video. The other rules, the single epoch and the absence of offset jumps
// still hold exactly.
const mtxPullStartOffset = 3600 + 14400

// mediaMTXPullRow runs one row of TestOutputsMediaMTXPull. When mayRetry is
// set and MediaMTX ended our read (unexpected EOF, its source stopped), it
// returns true without checking.
func mediaMTXPullRow(t *testing.T, mtx, ffmpeg, path string, mayRetry bool) (retry bool) {
	t.Helper()
	clip := loopClip(t, ffmpeg, "h264_aac.ts", 4, 0)
	src, p := liveRun(t, []string{fileURL(clip, "")}, nil)
	hubs := map[string]*hub.Hub{"m3b3": src.h, "m3b3srt": src.h}
	serveHTTP(t, httpAddr, hubs, map[string]*live.Packager{"m3b3": p}, 0, nil)
	o := serveSRT(t, srtAddr, srtout.Options{}, hubs)
	waitAV(t, src.h)
	if path != "m3b3srt" {
		// MediaMTX's HLS client (gohlslib) treats a reload that finds no
		// new segment as an error, instead of retrying after half the
		// target duration (RFC 8216 section 6.3.4), and reloads one target
		// duration after its first load. A segment is listed every 2 s:
		// starting the client 1 s after a listing keeps its reloads off
		// the listing instants.
		waitListed(t, p, 3)
		time.Sleep(time.Second)
	}
	u := "rtsp://" + mtx + "/" + path + "?transport=tcp"
	settleRTSP(t, u)
	var rl readerLog
	r := startRun(t, runOptions{inputs: []string{u}, open: rl.wrap(nil)})
	r.waitActive(t, 0, rtspReady)
	time.Sleep(10 * time.Second)
	r.cancel()
	r.wait()
	if mayRetry && slices.ContainsFunc(r.failures(), func(f string) bool { return strings.Contains(f, "unexpected EOF") }) {
		t.Logf("read %s; failures %v", r.col.counts(), r.failures())
		return true
	}
	r.checkWith(t, []uint32{1}, conform.FrameOptions{MaxStartOffset: mtxPullStartOffset})
	assertCodecs(t, r.col.frames, media.CodecH264, media.CodecAAC)
	st := rl.stats()
	assert.Zero(t, st["sync_jumps"], "offset jumps")
	t.Logf("read %s over %v; clock %+v; reader %v; srt %+v; failures %v", r.col.counts(),
		r.col.span().Round(time.Millisecond), r.stats.Clock, st, o.srv.Stats(), r.failures())
	return false
}
