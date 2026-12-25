package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// Failover between inputs of different protocols: each scenario kills the
// primary's publisher and expects exactly one epoch change.
//
// The SRT-to-UDP scenario runs two TS-family inputs, fed by ffmpeg, through a
// pipeline into a hub, and checks the frames that a hub subscriber collects.
//
// The RTMP-to-SRT scenario feeds the RTMP listen input from ffmpeg publishing
// to our listener, with an SRT listener backup fed by a second ffmpeg,
// through a pipeline into a hub, and checks the frames that a hub subscriber
// collects.
//
// The RTSP-to-RTMP scenario feeds the RTSP pull input from ffmpeg publishing
// into MediaMTX, which our client then plays, with an RTMP listen backup fed
// by our publisher, through a pipeline into a hub, and checks the frames that
// a hub subscriber collects.

// TestFailoverSRTtoUDP kills the ffmpeg feeding the primary SRT input
// mid-stream; the pipeline fails over to the UDP backup, fed by a second
// ffmpeg, in exactly one epoch change. The frames lost are bounded by
// StallTimeout worth of source frames plus the backup's wait for a key: the
// stall is detected StallTimeout after the primary's last frame, and the
// backup's epoch then starts at its next keyframe, up to one GOP later
// (Clock rule 5); 0.5 s more covers the demuxer's hold-back and scheduling.
// A live packager on the same hub lists one discontinuity and reads back
// clean.
func TestFailoverSRTtoUDP(t *testing.T) {
	t.Parallel()
	start := time.Now()
	ffmpeg := testpeer.Require(t, "ffmpeg", "udp", "srt")
	clip := liveClip(t, ffmpeg)
	srtPort, udpPort := freeUDPPort(t), freeUDPPort(t)
	primary := startFFmpeg(t, ffmpeg, "-re", "-i", clip, "-c", "copy", "-f", "mpegts",
		fmt.Sprintf("srt://127.0.0.1:%d?mode=listener&latency=200000", srtPort))
	waitBound(t, srtPort)

	var pk *live.Packager
	pkDone := make(chan struct{})
	r := startRun(t, runOptions{
		inputs: []string{
			fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&latency=200", srtPort),
			fmt.Sprintf("udp://@:%d", udpPort),
		},
		prepare: func(h *hub.Hub) {
			pk = live.NewPackager(h, live.Options{Window: packWindow})
			sub := h.Subscribe("packager", bigQueue)
			go func() {
				defer close(pkDone)
				pk.Run(context.Background(), sub)
			}()
			// Registered before the run's cleanup, so it runs after the
			// run's cleanup has closed the hub.
			t.Cleanup(func() { <-pkDone })
		},
	})
	r.waitActive(t, 0, 15*time.Second)
	waitBound(t, udpPort)
	backup := startFFmpeg(t, ffmpeg, "-re", "-i", clip, "-c", "copy", "-f", "mpegts",
		fmt.Sprintf("udp://127.0.0.1:%d?pkt_size=1316", udpPort))

	time.Sleep(8 * time.Second)
	killed := time.Now()
	require.NoError(t, primary.cmd.Process.Kill())
	r.waitActive(t, 1, 15*time.Second)
	failover := time.Since(killed)
	time.Sleep(6 * time.Second)
	select {
	case <-backup.done:
		t.Fatalf("backup ffmpeg exited early: %v: %s", backup.err, e2eShow(backup.stderr.String()))
	default:
	}
	r.cancel()
	r.check(t, []uint32{1, 2})
	assert.Equal(t, uint64(1), r.stats.Switches)

	// The gap in the hub between the primary's last frame and the backup's
	// first, in source frames.
	frames, recv := r.col.frames, r.col.recv
	first2 := -1
	for i, f := range frames {
		if f.Epoch == 2 {
			first2 = i
			break
		}
	}
	require.Positive(t, first2)
	gap := recv[first2].Sub(recv[first2-1])
	lostVideo := int(gap.Seconds()*videoRate) - 1
	bound := int((pipeline.DefaultStallTimeout + gopSpan + failoverSlack).Seconds() * videoRate)
	assert.LessOrEqual(t, lostVideo, bound, "video frames lost in a %v gap", gap)
	for _, f := range frames[first2:] {
		require.Equal(t, uint32(2), f.Epoch, "epoch 2 runs to the end")
	}

	// The packager lists every segment once their walls have passed.
	<-pkDone
	require.Zero(t, pk.Errors())
	require.Zero(t, pk.FallbackAnchors())
	require.Eventually(t, func() bool {
		s := pk.Snapshot()
		return len(s.Segments) > 0 && s.Listed == len(s.Segments)
	}, 10*time.Second, 50*time.Millisecond, "every segment listed")
	assert.Len(t, pk.Snapshot().Epochs, 2)
	mux := http.NewServeMux()
	mux.Handle("/live/", live.Handler(func(name string) (*live.Packager, bool) { return pk, name == "s" }))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base := srv.URL + "/live/s/"
	assert.Equal(t, 1, discontinuities(mediaPlaylist(t, base+"hls/index.m3u8")))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := conform.ReadHLS(ctx, base+"hls/index.m3u8", conform.ReadOptions{Once: true})
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
	assert.NotEmpty(t, c.Frames)
	assert.Equal(t, []uint32{1, 2}, epochs(c.Frames))
	t.Logf("failover %v after the kill; hub gap %v (%d video frames lost, bound %d); delivered %s; "+
		"HLS read back %s; failures %v; took %v",
		failover.Round(time.Millisecond), gap.Round(time.Millisecond), lostVideo, bound, kindCounts(frames),
		kindCounts(c.Frames), r.failures(), time.Since(start).Round(time.Millisecond))
}

// TestFailoverRTMPtoSRT kills the ffmpeg publishing into the primary
// RTMP listen input mid-stream; the pipeline fails over to the SRT listener
// backup, fed by a second ffmpeg, in exactly one epoch change, with the
// frames lost bounded as in TestFailoverSRTtoUDP. A live packager on the
// same hub lists one discontinuity and reads back clean.
func TestFailoverRTMPtoSRT(t *testing.T) {
	t.Parallel()
	start := time.Now()
	ffmpeg := testpeer.Require(t, "ffmpeg", "rtmp", "srt")
	clip := liveClip(t, ffmpeg)
	rtmpPort, srtPort := freeTCPPort(t), freeUDPPort(t)

	var pk *live.Packager
	pkDone := make(chan struct{})
	r := startRun(t, runOptions{
		inputs: []string{
			rtmpListen(rtmpPort),
			fmt.Sprintf("srt://127.0.0.1:%d?mode=listener&streamid=cam&latency=200", srtPort),
		},
		prepare: func(h *hub.Hub) {
			pk = live.NewPackager(h, live.Options{Window: packWindow})
			sub := h.Subscribe("packager", bigQueue)
			go func() {
				defer close(pkDone)
				pk.Run(context.Background(), sub)
			}()
			// Registered before the run's cleanup, so it runs after the
			// run's cleanup has closed the hub.
			t.Cleanup(func() { <-pkDone })
		},
	})
	waitListening(t, rtmpPort)
	primary := startFFmpeg(t, ffmpeg, "-re", "-i", clip, "-c", "copy", "-f", "flv", rtmpPublish(rtmpPort))
	r.waitActive(t, 0, 15*time.Second)
	waitBound(t, srtPort)
	backup := startFFmpeg(t, ffmpeg, "-re", "-i", clip, "-c", "copy", "-f", "mpegts",
		fmt.Sprintf("srt://127.0.0.1:%d?mode=caller&streamid=cam&latency=200000", srtPort))

	time.Sleep(8 * time.Second)
	killed := time.Now()
	require.NoError(t, primary.cmd.Process.Kill())
	r.waitActive(t, 1, 15*time.Second)
	failover := time.Since(killed)
	time.Sleep(6 * time.Second)
	select {
	case <-backup.done:
		t.Fatalf("backup ffmpeg exited early: %v: %s", backup.err, e2eShow(backup.stderr.String()))
	default:
	}
	r.cancel()
	r.check(t, []uint32{1, 2})
	assert.Equal(t, uint64(1), r.stats.Switches)

	// The gap in the hub between the primary's last frame and the backup's
	// first, in source frames.
	frames, recv := r.col.frames, r.col.recv
	first2 := -1
	for i, f := range frames {
		if f.Epoch == 2 {
			first2 = i
			break
		}
	}
	require.Positive(t, first2)
	gap := recv[first2].Sub(recv[first2-1])
	lostVideo := int(gap.Seconds()*videoRate) - 1
	bound := int((pipeline.DefaultStallTimeout + gopSpan + failoverSlack).Seconds() * videoRate)
	assert.LessOrEqual(t, lostVideo, bound, "video frames lost in a %v gap", gap)
	for _, f := range frames[first2:] {
		require.Equal(t, uint32(2), f.Epoch, "epoch 2 runs to the end")
	}

	// The packager lists every segment once their walls have passed.
	<-pkDone
	require.Zero(t, pk.Errors())
	require.Zero(t, pk.FallbackAnchors())
	require.Eventually(t, func() bool {
		s := pk.Snapshot()
		return len(s.Segments) > 0 && s.Listed == len(s.Segments)
	}, 10*time.Second, 50*time.Millisecond, "every segment listed")
	assert.Len(t, pk.Snapshot().Epochs, 2)
	mux := http.NewServeMux()
	mux.Handle("/live/", live.Handler(func(name string) (*live.Packager, bool) { return pk, name == "s" }))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base := srv.URL + "/live/s/"
	assert.Equal(t, 1, discontinuities(mediaPlaylist(t, base+"hls/index.m3u8")))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := conform.ReadHLS(ctx, base+"hls/index.m3u8", conform.ReadOptions{Once: true})
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
	assert.NotEmpty(t, c.Frames)
	assert.Equal(t, []uint32{1, 2}, epochs(c.Frames))
	t.Logf("failover %v after the kill; hub gap %v (%d video frames lost, bound %d); delivered %s; "+
		"HLS read back %s; failures %v; took %v",
		failover.Round(time.Millisecond), gap.Round(time.Millisecond), lostVideo, bound, kindCounts(frames),
		kindCounts(c.Frames), r.failures(), time.Since(start).Round(time.Millisecond))
}

// TestFailoverRTSPtoRTMP kills the ffmpeg publishing the primary's
// MediaMTX path mid-stream; MediaMTX closes our RTSP session and the
// pipeline fails over to the RTMP listen backup, fed by our publisher, in
// exactly one epoch change. A live packager on the same hub lists one
// discontinuity and reads back clean. Epoch 1's tracks may start as far
// apart as a stream read from MediaMTX may (mtxRules), in the hub and in the
// HLS made from it: the pull joins the relay at any point of its GOP. Epoch
// 2, read by our own RTMP listener, keeps the default bound.
func TestFailoverRTSPtoRTMP(t *testing.T) {
	t.Parallel()
	start := time.Now()
	mtx := testpeer.MediaMTXRTSP(t)
	ffmpeg := ffmpegRTSP(t)
	clip := loopClip(t, ffmpeg, "h264_aac.ts", clipPasses, 0)
	tags := flvTags(t, "h264_aac.flv")
	rtmpPort := freeTCPPort(t)
	url := "rtsp://" + mtx + "/" + mtxPath("failover")

	var pk *live.Packager
	pkDone := make(chan struct{})
	var rl readerLog
	r := startRun(t, runOptions{
		inputs: []string{url + "?transport=tcp", rtmpListen(rtmpPort)},
		open:   rl.wrap(openWhenReady(url + "?transport=tcp")),
		prepare: func(h *hub.Hub) {
			pk = live.NewPackager(h, live.Options{Window: packWindow})
			sub := h.Subscribe("packager", bigQueue)
			go func() {
				defer close(pkDone)
				pk.Run(context.Background(), sub)
			}()
			// Registered before the run's cleanup, so it runs after the
			// run's cleanup has closed the hub.
			t.Cleanup(func() { <-pkDone })
		},
	})
	primary := rtspPublish(t, ffmpeg, clip, url)
	r.waitActive(t, 0, rtspReady)
	// The backup publishes as soon as its listener is up, so that it is
	// probed while the primary feeds the hub.
	waitListening(t, rtmpPort)
	done, perr := publishTags(t, rtmpPublish(rtmpPort), tags)
	r.endWith(done)
	time.Sleep(2 * time.Second)

	killed := time.Now()
	require.NoError(t, primary.cmd.Process.Kill())
	r.waitActive(t, 1, 15*time.Second)
	failover := time.Since(killed)
	r.checkWith(t, []uint32{1, 2}, conform.FrameOptions{Skip: []string{conform.RuleStartOffset}})
	bounds := map[uint32]int64{1: mtxRules(t, "h264_aac.ts").MaxStartOffset}
	assert.Empty(t, startOffsets(r.col.frames, bounds))
	<-done
	require.NoError(t, *perr)
	assert.Equal(t, uint64(1), r.stats.Switches)
	for _, f := range r.col.frames {
		if f.Epoch == 2 && f.Kind() == media.KindVideo {
			assert.Equal(t, media.CodecH264, f.Config.Codec)
		}
	}

	// The packager lists every segment once their walls have passed.
	<-pkDone
	require.Zero(t, pk.Errors())
	require.Zero(t, pk.FallbackAnchors())
	require.Eventually(t, func() bool {
		s := pk.Snapshot()
		return len(s.Segments) > 0 && s.Listed == len(s.Segments)
	}, 10*time.Second, 50*time.Millisecond, "every segment listed")
	assert.Len(t, pk.Snapshot().Epochs, 2)
	mux := http.NewServeMux()
	mux.Handle("/live/", live.Handler(func(name string) (*live.Packager, bool) { return pk, name == "s" }))
	srv := httptest.NewServer(mux)
	defer srv.Close()
	base := srv.URL + "/live/s/"
	assert.Equal(t, 1, discontinuities(mediaPlaylist(t, base+"hls/index.m3u8")))
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c, err := conform.ReadHLS(ctx, base+"hls/index.m3u8", conform.ReadOptions{Once: true})
	require.NoError(t, err)
	assert.Empty(t, withoutRule(c.Violations, conform.RuleStartOffset))
	assert.Empty(t, startOffsets(c.Frames, bounds))
	assert.NotEmpty(t, c.Frames)
	assert.Equal(t, []uint32{1, 2}, epochs(c.Frames))
	t.Logf("failover %v after the kill; delivered %s; HLS read back %s; failures %v; took %v",
		failover.Round(time.Millisecond), kindCounts(r.col.frames), kindCounts(c.Frames), r.failures(),
		time.Since(start).Round(time.Millisecond))
}

// TestFailoverUnderCopy: the first input of a stream goes silent, and its
// second one takes over after the stall limit of a stream with a backup. A
// second stream copies the first and has no other input: its limit is
// longer than the silence, so it goes on through the failover, on the
// connection it has, with no failure and no switch of its own.
func TestFailoverUnderCopy(t *testing.T) {
	t.Parallel()
	require.Greater(t, pipeline.DefaultSoleStallTimeout, pipeline.DefaultStallTimeout+gopSpan+failoverSlack)
	m := serverWithStreams(t, "")
	port := freeUDPPort(t)
	hookCreate(t, m, spec.Stream{
		Name:    "main",
		Inputs:  []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(port)}},
		Outputs: &spec.Outputs{HLS: true},
	})
	waitBound(t, port)
	stop := sendLoop(t, port, fixtureBytes(t, "h264_aac.ts"))
	m.running(t, "main")
	hookCreate(t, m, spec.Stream{
		Name: "copy", Inputs: []spec.Input{{URL: "copy://main"}}, Outputs: &spec.Outputs{HLS: true},
	})
	m.running(t, "copy")
	code, applied := m.put(t, spec.Stream{
		Name:    "main",
		Inputs:  []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(port)}, {URL: fixtureSource(t)}},
		Outputs: &spec.Outputs{HLS: true},
	})
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "live", applied)
	require.Equal(t, 0, m.status(t, "main").ActiveInput)
	failed, tap := openFeed(t, m, "input.failed"), m.tap(t, "copy")

	silent := time.Now()
	stop()
	pollUntil(t, serverWait, func() bool { return m.status(t, "main").ActiveInput == 1 }, "the backup is active")
	took := time.Since(silent)
	assert.Equal(t, "main", failed.wait(t, 1)[0].Stream)
	assert.GreaterOrEqual(t, took, pipeline.DefaultStallTimeout-time.Second)

	// The copy goes on with the backup's frames, a new epoch of its own.
	pollUntil(t, serverWait, func() bool {
		ids := epochs(srvFrames(tap))
		return len(ids) > 0 && ids[len(ids)-1] > ids[0]
	}, "the copy goes on")
	st := m.status(t, "copy")
	assert.Equal(t, 0, st.ActiveInput)
	assert.Zero(t, st.Switches)
	assert.Empty(t, st.InputStats[0].Errors)
	assert.Empty(t, st.LastError)
	assert.Len(t, failed.all(t), 1, "the copy's input did not fail")
	t.Logf("the backup took over %v after the last frame", took.Round(time.Millisecond))
}

// openWhenReady is ingest.OpenDev, retrying the first open of first until
// MediaMTX has its path ready: later opens fail at once, so that a failed
// primary fails over instead of being waited for.
func openWhenReady(first string) func(ctx context.Context, u string) (ingest.Reader, error) {
	var opened atomic.Bool
	return func(ctx context.Context, u string) (ingest.Reader, error) {
		for {
			r, err := ingest.OpenDev(ctx, ingest.Input{URL: u}, ingest.Env{})
			if err == nil {
				if u == first {
					opened.Store(true)
				}
				return r, nil
			}
			if u != first || opened.Load() {
				return nil, err //nolint:wrapcheck // the pipeline wraps it
			}
			select {
			case <-ctx.Done():
				return nil, err //nolint:wrapcheck // the pipeline wraps it
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
}
