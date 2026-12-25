package e2e

import (
	"context"
	"maps"
	"math"
	"os"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
)

// The transcode scenarios run the software ladder of the real transcoder child
// (cmd/ostranscoder, found by testpeer.OSTranscoder) under the output
// scenarios. Each rendition is its own stream (ruling R-M4a): a transcoder run
// over a fixture is recorded per rendition hub as steps, which are then
// replayed into the output machinery like any source.

// envTranscodeArm is set to 1 by the arm64 CI job, whose only peers are
// apt's ffmpeg and ffprobe: the srt and rtsp rows skip there. The job's one
// SRT row is TestSRTOutputPassphraseFFmpeg, which needs only ffmpeg.
const envTranscodeArm = "OS_TRANSCODE_E2E_ARM"

// transcodeFeed runs one transcoder over src, records every rendition hub's
// anchors and frames as steps, and returns one replayable feed per
// rendition.
func transcodeFeed(t *testing.T, src feed, opt transcode.Options) []feed {
	t.Helper()
	recorded, _ := transcodeSteps(t, src, opt)
	out := make([]feed, len(recorded))
	for i, steps := range recorded {
		out[i] = stepsFeed(steps)
	}
	return out
}

// txRuns transcodes each fixture once, in parallel.
func txRuns(t *testing.T, bin string, names ...string) map[string]txRun {
	t.Helper()
	out := map[string]txRun{}
	var mu sync.Mutex
	t.Run("transcode", func(t *testing.T) {
		for _, name := range names {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				start := time.Now()
				steps, st := transcodeSteps(t, txSource(t, name), baseLadder(bin))
				for i, s := range steps {
					t.Logf("%s: %s", baseLadder(bin).Renditions[i].Name, kindCounts(stepFrames(s)))
				}
				t.Logf("transcoded in %v; stats %+v", time.Since(start).Round(time.Millisecond), st)
				mu.Lock()
				out[name] = txRun{steps, st}
				mu.Unlock()
			})
		}
	})
	if t.Failed() {
		t.FailNow()
	}
	return out
}

// skipOnArm skips a peer row that the arm64 CI job does not run.
func skipOnArm(t *testing.T) {
	t.Helper()
	if os.Getenv(envTranscodeArm) == "1" {
		t.Skip(envTranscodeArm + "=1: no SRT or RTSP peer rows on arm64")
	}
}

// TestTranscodeMatrix runs every rendition of the ladder (t240, t180, t120 and
// src, a copy) through the output scenarios:
//
//   - steady-state: h264_aac.ts packaged and read back from HLS-TS, HLS
//     fMP4, DASH and HTTP-TS clean, each with every frame written.
//   - epoch-change: h264_aac_then_640.ts, the same, in the source's two
//     epochs.
//   - slow-consumer: testHTTPTSSlowConsumer on the rendition replayed at its
//     pace three times (pacedFeed).
//   - no-bframes: h264_aac_nob.ts, whose encoder delay D must cover: every
//     reader free of violations.
//   - b-frames: h264_pyramid.ts. On src, ffprobe reads the fixture's
//     packets shifted by D; on an encoded rung its PTS set is the source's
//     shifted by D, its DTS strictly increase and some packet has PTS > DTS.
//
// t180 also runs srt-steady (testSRTSteady) and rtsp-steady (ReadRTSP clean) on
// its replayed rendition.
func TestTranscodeMatrix(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	runs := txRuns(t, bin, "h264_aac.ts", "h264_aac_then_640.ts", "h264_aac_nob.ts", "h264_pyramid.ts")
	ladder := baseLadder(bin).Renditions
	for i, r := range ladder {
		t.Run(r.Name, func(t *testing.T) {
			t.Parallel()
			t.Run("steady-state", func(t *testing.T) {
				t.Parallel()
				p, base, _ := feedScenario(t, runs["h264_aac.ts"].steps[i])
				assert.Len(t, p.Snapshot().Epochs, 1)
				assert.Zero(t, discontinuities(mediaPlaylist(t, base+"hls/index.m3u8")))
				assert.Len(t, mpd(t, base).Periods, 1)
			})
			t.Run("epoch-change", func(t *testing.T) {
				t.Parallel()
				p, _, caps := feedScenario(t, runs["h264_aac_then_640.ts"].steps[i])
				assert.Len(t, p.Snapshot().Epochs, 2)
				for _, f := range []string{"hls-ts", "hls-fmp4", "dash"} {
					assert.Equal(t, []uint32{1, 2}, epochs(caps[f].Frames), f)
				}
			})
			t.Run("slow-consumer", func(t *testing.T) {
				steps := runs["h264_aac.ts"].steps[i]
				testHTTPTSSlowConsumer(t, func(t *testing.T) *pipelineRun {
					t.Helper()
					return startFeed(t, pacedFeed(steps, 3))
				})
			})
			t.Run("no-bframes", func(t *testing.T) {
				t.Parallel()
				feedScenario(t, runs["h264_aac_nob.ts"].steps[i])
			})
			t.Run("b-frames", func(t *testing.T) {
				t.Parallel()
				testBFrames(t, runs["h264_pyramid.ts"].steps[i], r.Video.Copy)
			})
			if r.Name != "t180" {
				return
			}
			t.Run("srt-steady", func(t *testing.T) {
				skipOnArm(t)
				steps := runs["h264_aac.ts"].steps[i]
				testSRTSteady(t, func(t *testing.T) *pipelineRun {
					t.Helper()
					return startFeed(t, pacedFeed(steps, 3))
				}, media.CodecH264, []string{"video:h264", "audio:aac"})
			})
			t.Run("rtsp-steady", func(t *testing.T) {
				skipOnArm(t)
				t.Parallel()
				testRTSPSteady(t, runs["h264_aac.ts"].steps[i])
			})
		})
	}
}

// testRTSPSteady plays a rendition, replayed three times at its pace,
// over RTSP (TCP and UDP) and reads it back clean with exactly the hub's
// frames.
func testRTSPSteady(t *testing.T, steps []step) {
	t.Helper()
	r := startFeed(t, pacedFeed(steps, 3))
	o := serveRTSP(t, "", rtspplay.Options{}, map[string]*hub.Hub{"s": r.h})
	waitAV(t, r.h)
	tcpCh := readRTSP(o.url())
	udpCh := readRTSP(o.url() + "?transport=udp")
	r.check(t, []uint32{1})
	for _, tr := range []struct {
		name string
		ch   <-chan capResult
	}{{"tcp", tcpCh}, {"udp", udpCh}} {
		c := waitCapture(t, tr.ch)
		assert.Empty(t, c.Violations, tr.name)
		assert.Equal(t, []uint32{1}, epochs(c.Frames), tr.name)
		assert.Zero(t, c.RTPLost, tr.name)
		assertCodecs(t, c.Frames, media.CodecH264, media.CodecAAC)
		assertRTSPMatchesHub(t, r.col.frames, c.Frames)
		t.Logf("%s read %s, %d RTP packets lost", tr.name, kindCounts(c.Frames), c.RTPLost)
	}
	ps := o.srv.Stats()
	assert.Zero(t, ps.Resyncs)
	assert.Zero(t, ps.EndedFrameError)
	t.Logf("hub %s; play %+v", kindCounts(r.col.frames), ps)
}

// TestTranscodeKeyframesAligned checks that the four renditions of h264_aac.ts
// have the same keyframe PTS set, the source's + D, and that their HLS-TS
// segments have the same boundaries.
func TestTranscodeKeyframesAligned(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	opt := baseLadder(bin)
	feeds := transcodeFeed(t, txSource(t, "h264_aac.ts"), opt)
	want := keySet(shiftedSource(t, "h264_aac.ts"))
	require.NotEmpty(t, want)
	type bound struct {
		epoch           uint32
		start, duration int64
	}
	var ref []bound
	var refExtinf []time.Duration
	for i, fd := range feeds {
		name := opt.Renditions[i].Name
		clk := newFakeClock(packT0)
		p, written := packFeed(t, fd, clk.Now)
		assert.Equal(t, want, keySet(written), "%s: keyframe PTS set", name)
		advance(t, p, clk)
		var bounds []bound
		for _, s := range p.Snapshot().Segments {
			if s.TS != nil {
				bounds = append(bounds, bound{s.Epoch, s.Start, s.Duration})
			}
		}
		base := serve(t, p, fd)
		var extinf []time.Duration
		for _, s := range mediaPlaylist(t, base+"hls/index.m3u8").Segments {
			extinf = append(extinf, s.Duration)
		}
		require.NotEmpty(t, bounds, name)
		if i == 0 {
			ref, refExtinf = bounds, extinf
			t.Logf("keys %v; segments %v; EXTINF %v", want, bounds, extinf)
			continue
		}
		assert.Equal(t, ref, bounds, "%s: HLS-TS segment boundaries", name)
		assert.Equal(t, refExtinf, extinf, "%s: HLS-TS EXTINF", name)
	}
}

// arrivals records when each epoch's first frame reached a hub, and
// whether a video frame has.
type arrivals struct {
	mu    sync.Mutex
	first map[uint32]time.Time
	video bool
}

func watchEpochs(h *hub.Hub) *arrivals {
	a := &arrivals{first: map[uint32]time.Time{}}
	sub := h.Subscribe("epochs", bigQueue)
	go func() {
		for dl := range sub.C() {
			a.mu.Lock()
			if _, ok := a.first[dl.Frame.Epoch]; !ok {
				a.first[dl.Frame.Epoch] = time.Now()
			}
			a.video = a.video || dl.Frame.Kind() == media.KindVideo
			a.mu.Unlock()
		}
	}()
	return a
}

// hasVideo reports whether a video frame has reached the hub.
func (a *arrivals) hasVideo() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.video
}

func (a *arrivals) get() map[uint32]time.Time {
	a.mu.Lock()
	defer a.mu.Unlock()
	return maps.Clone(a.first)
}

// TestTranscodeRespawn kills the child with SIGKILL mid-stream. The
// transcoder is fed h264_aac_then_640.ts looped twice at its pace (upstream
// epochs 1 to 4, the second of each pass video-only at 640x360), and the
// child is killed at most 0.5 s after the first encoded video frame (t240),
// inside upstream epoch 1.
// Every rendition hub gets exactly one new epoch within 5 s of the kill,
// starting on a keyframe; the later upstream epochs map above it; and each
// rendition's HLS fMP4, read back, has exactly one discontinuity more than
// the source's epoch changes, and no violation.
func TestTranscodeRespawn(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	opt := baseLadder(bin)
	opt.Logger = txLogger(t)
	src := hub.New(hub.Options{})
	tr, err := transcode.New(src, opt)
	require.NoError(t, err)
	n := len(opt.Renditions)
	cols := make([]*collector, 0, n)
	packs := make([]*live.Packager, 0, n)
	arr := make([]*arrivals, 0, n)
	var pwg sync.WaitGroup
	for _, h := range tr.Hubs() {
		cols = append(cols, collect(h, "e2e"))
		arr = append(arr, watchEpochs(h))
		p := live.NewPackager(h, live.Options{Window: packWindow})
		sub := h.Subscribe("packager", bigQueue)
		pwg.Go(func() { p.Run(context.Background(), sub) })
		packs = append(packs, p)
	}
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	defer cancel()
	runErr := make(chan error, 1)
	go func() { runErr <- tr.Run(ctx) }()
	require.Eventually(t, func() bool { return len(src.Stats()) > 0 }, 10*time.Second, time.Millisecond)

	srcSteps := clockSteps(t, "h264_aac_then_640.ts", time.Now)
	fed := make(chan error, 1)
	go func() {
		fed <- pacedFeed(srcSteps, 2)(ctx, src)
		src.Close()
	}()

	// Kill the child 0.5 s after the first encoded video frame (t240; the
	// copy rendition's video comes at once): mid-GOP, after the child has
	// output video in epoch 1, with K well inside upstream epoch 1 (its last
	// key is at about 5.08 s) even on a slow runner.
	require.Eventually(t, arr[0].hasVideo, 60*time.Second, 5*time.Millisecond, "an encoded video frame on t240")
	time.Sleep(500 * time.Millisecond)
	pid := tr.Stats().PID
	require.Positive(t, pid)
	killed := time.Now()
	proc, err := os.FindProcess(pid)
	require.NoError(t, err)
	require.NoError(t, proc.Kill()) // SIGKILL on Unix

	require.NoError(t, <-fed)
	require.NoError(t, <-runErr)
	pwg.Wait()
	st := tr.Stats()
	t.Logf("stats %+v", st)
	assert.EqualValues(t, 2, st.Spawns)
	assert.EqualValues(t, 1, st.Exits)
	assert.Zero(t, st.Losses)

	// Upstream epochs 1..4, plus the bump after epoch 1's kill.
	want := []uint32{1, 2, 3, 4, 5}
	kd := int64(-1) // K + D
	for i, r := range opt.Renditions {
		<-cols[i].done
		frames := cols[i].frames
		assert.Zero(t, cols[i].lost, r.Name)
		assert.Empty(t, conform.CheckFrames(frames, conform.FrameOptions{}), r.Name)
		assert.Equal(t, want, epochs(frames), r.Name)
		if !r.Video.Copy {
			assert.Positive(t, kindCounts(frames)[epochKind{1, media.KindVideo}],
				"%s: the child output video in epoch 1 before the kill (else the kill came too early)", r.Name)
		}
		// The respawn epoch starts with K's keyframe, at K + D on every
		// rendition, where its anchor starts, and nothing in it is
		// presented before. (On an encoded rung the new child's audio
		// reaches the hub ahead of its first video, by the encoder's
		// delay: the old child's last video never came, so the merger no
		// longer waits for video.)
		var k media.Frame
		minPTS := int64(math.MaxInt64)
		audioFirst := false
		for _, f := range frames {
			if f.Epoch != 2 {
				continue
			}
			if minPTS == math.MaxInt64 {
				audioFirst = f.Kind() == media.KindAudio
			}
			minPTS = min(minPTS, f.PTS)
			if k.Config == nil && f.Kind() == media.KindVideo {
				k = f
			}
		}
		require.NotNil(t, k.Config, "%s: video in the respawn epoch", r.Name)
		assert.True(t, k.Key, "%s: the respawn epoch's video starts on a keyframe", r.Name)
		assert.GreaterOrEqual(t, minPTS, k.PTS, "%s: nothing in the respawn epoch before K + D", r.Name)
		a, ok := tr.Hubs()[i].Anchor(2)
		require.True(t, ok, r.Name)
		assert.Equal(t, k.PTS, a.Start, "%s: the respawn anchor starts at K + D", r.Name)
		if kd < 0 {
			kd = k.PTS
		}
		assert.Equal(t, kd, k.PTS, "%s: the same K on every rendition", r.Name)
		at := arr[i].get()[2]
		require.False(t, at.IsZero(), r.Name)
		assert.Less(t, at.Sub(killed), 5*time.Second, "%s: the new epoch within 5 s of the kill", r.Name)
		// The upstream epoch change after the kill maps above the respawn
		// epoch: epoch 3 is the source's second epoch, video only.
		for _, f := range frames {
			if f.Epoch == 3 {
				require.Equal(t, media.KindVideo, f.Kind(), "%s: epoch 3 is the video-only upstream epoch", r.Name)
				require.Greater(t, f.PTS, k.PTS, r.Name)
			}
		}
		t.Logf("%s: %s; respawn epoch at K + D = %d (audio first: %v), %v after the kill", r.Name, kindCounts(frames),
			k.PTS, audioFirst, at.Sub(killed).Round(time.Millisecond))
	}

	// HLS fMP4, read back once the stream has ended: 3 epoch changes from
	// the source and 1 from the respawn.
	for i, r := range opt.Renditions {
		p := packs[i]
		srv := serveHTTP(t, "", nil, map[string]*live.Packager{"s": p}, 0, nil)
		base := srv + "/live/s/"
		require.Eventually(t, func() bool {
			s := p.Snapshot()
			return s.Ended && s.Listed == len(s.Segments)
		}, 10*time.Second, 20*time.Millisecond, "%s: every segment listed", r.Name)
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		c, err := conform.ReadHLS(ctx, base+"cmaf/master.m3u8", conform.ReadOptions{Once: true, AlignedSequences: true})
		cancel()
		require.NoError(t, err, r.Name)
		assert.Empty(t, c.Violations, r.Name)
		assert.Equal(t, want, epochs(c.Frames), r.Name)
		for _, u := range cmafPlaylists(t, base) {
			pl := mediaPlaylist(t, u)
			assert.Equal(t, 4, discontinuities(pl), "%s: %s", r.Name, u)
		}
		t.Logf("%s: hls-fmp4 read %s", r.Name, kindCounts(c.Frames))
	}
}

// TestTranscodeVLC plays the t180 rendition's HLS TS in VLC with the pass rule
// of TestVLCClass's hls-ts row, the start-up pair's tolerance of ruling R-T1c
// included (ruling R-T7a'): the rendition of h264_aac.ts replayed four times at
// its pace, packaged live as that row does.
func TestTranscodeVLC(t *testing.T) {
	bin := testpeer.OSTranscoder(t)
	vlc := testpeer.VLC(t, "adaptive", "ts", "avcodec")
	ffprobe := testpeer.Require(t, "ffprobe")
	opt := baseLadder(bin)
	idx := slices.IndexFunc(opt.Renditions, func(r transcode.Rendition) bool { return r.Name == "t180" })
	recorded, _ := transcodeSteps(t, txSource(t, "h264_aac.ts"), opt)
	var p *live.Packager
	done := make(chan struct{})
	r := startFeed(t, pacedFeed(recorded[idx], 4), func(h *hub.Hub) {
		p = live.NewPackager(h, live.Options{})
		sub := h.Subscribe("packager", bigQueue)
		go func() {
			defer close(done)
			p.Run(context.Background(), sub)
		}()
	})
	t.Cleanup(func() {
		r.cancel()
		r.wait()
		<-done
	})
	origin := serveHTTP(t, "", map[string]*hub.Hub{"s": r.h}, map[string]*live.Packager{"s": p}, 0, nil)
	waitAV(t, r.h)
	waitListed(t, p, 5) // as TestVLCClass's hls-ts row: a window of five segments
	vlcPlays(t, vlc, ffprobe, origin+"/live/s/hls/index.m3u8", true)
}
