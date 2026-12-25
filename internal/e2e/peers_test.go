package e2e

import (
	"errors"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmpplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// Every output played by a VLC-class client (VLC 3 or GStreamer), by the
// pass rules of ruling R-T1c.
//
// TestVLCClass plays the outputs whose client is VLC 3, one row after the
// other, and TestGStreamerClass, alongside it, those whose client is
// GStreamer; TestVLCClass's doc states both pass rules. Its audio-only
// stretch rows play A/V, then audio alone (audioOnlyClip), then A/V again.
// A row that a known limitation of the client skips probes that limitation
// instead with OS_PEER_LIMITS=1. TestVLCLogTolerance checks the matcher of
// ruling R-T1c on log excerpts shaped like VLC 3.0.20's.

// audioOnlyClip writes the audio of h264_aac.ts, looped passes times, into
// a temporary TS file and returns its path.
func audioOnlyClip(t *testing.T, ffmpeg string, passes int) string {
	t.Helper()
	clip := loopClip(t, ffmpeg, "h264_aac.ts", passes, 0)
	out := strings.TrimSuffix(clip, ".ts") + "-audio.ts"
	b, err := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", clip, "-map", "0:a", "-c", "copy", "-f", "mpegts", out).CombinedOutput()
	require.NoError(t, err, e2eShow(string(b)))
	return out
}

// TestVLCClass plays every output with a VLC-class client, the one Task 7's
// probe chose per output (see the M3b3 report): VLC 3 for HLS fMP4, HLS TS,
// DASH, HTTP-TS, SRT and RTMP play, GStreamer's rtspsrc for RTSP play and
// for the RTMP push-out played back from MediaMTX's RTSP (Ubuntu's VLC has
// no live555 module). The peers run on the host, or in the throwaway image
// that OS_PEER_IMAGE names (testpeer).
//
// The VLC pass rule: VLC (-vv -I rc --rc-fake-tty --stats --vout dummy
// --aout dummy) answers rc's stats command, 6 s after it started, with
// decoded video and audio block counts both above 0, and is told to quit
// 4 s later; its log shows the input opened and no "decoder error" or
// "cannot" line; and a dump of what it received (--sout
// '#duplicate{dst=display,dst=std{access=file,mux=ts,dst=<f>}}') has a
// video and an audio stream of at least 4 s each. Ruling from the probe:
// with that --sout, VLC 3.0.20's rc stats report 0 decoded blocks (the
// display chain's decoders belong to the stream output, not the input), so
// the counts come from a display instance run side by side with the dump
// instance, both from the same URL; both logs are checked.
//
// The GStreamer pass rule: gst-launch-1.0 -v -e with fakesink name=v
// silent=false and name=a silent=false, stopped by SIGINT after 12 s:
// each sink logs a buffer (last-message = chain) within 10 s, and no ERROR
// message. The exit code is never a pass.
//
// The VLC rows run one after the other (ruling R-T7b); the GStreamer rows
// are TestGStreamerClass, which overlaps them. On the HLS TS, HLS fMP4
// and DASH rows, VLC 3.0.20 may reset its clock at the live start and then
// log two decoder errors ("Timestamp conversion failed for N: no reference
// clock", "Could not convert timestamp 0 for FFmpeg"). Measured in the
// 30-run A/B of R-F3: on HLS fMP4 in 7/30 runs before it and 6/30 after,
// on HLS TS in 0/30 before and 1/30 after (R-F3 added one reset there).
// DASH was not in that A/B; with R-F3 it showed the pair in 2 of 3 runs.
// Ruling R-T1c tolerates on those rows one such pair right after each
// reset, at most 4 per VLC process (vlcBadLines). Any other decoder error
// fails.
//
// http-ts- and srt-audio-only-stretch (A/V, then 6 s of audio only, then
// A/V) check that audio is decoded through the stretch, while the TS
// carries no video and its PCR comes in PCR-only packets on the video PID
// (ruling R-F2), and video after it (testVLCAudioOnlyStretch).
//
// HLS fMP4 across a failover (ruling R-T7a): VLC 3 cannot play past any
// fMP4 discontinuity, so hls-fmp4-across-gap/vlc and
// hls-fmp4-epoch-change/vlc skip, citing the evidence; the GStreamer rows
// are in TestGStreamerClass. With OS_PEER_LIMITS=1 the skipped rows
// instead probe the limitation and fail if the client no longer has it, so
// that an upgrade that fixes it shows.
func TestVLCClass(t *testing.T) {
	t.Parallel()
	for _, out := range []struct {
		name, path string
		modules    []string
		tolerate   bool // VLC's start-up pair (ruling R-T1c)
	}{
		{"hls-fmp4", "/cmaf/master.m3u8", []string{"adaptive", "mp4", "avcodec"}, true},
		{"hls-ts", "/hls/index.m3u8", []string{"adaptive", "ts", "avcodec"}, true},
		{"dash", "/cmaf/index.mpd", []string{"adaptive", "mp4", "avcodec"}, true},
		{"http-ts", "/stream.ts", []string{"http", "ts", "avcodec"}, false},
	} {
		t.Run(out.name, func(t *testing.T) {
			vlc := testpeer.VLC(t, out.modules...)
			ffmpeg := testpeer.Require(t, "ffmpeg")
			ffprobe := testpeer.Require(t, "ffprobe")
			r, p := liveRun(t, []string{fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 4, 0), "")}, nil)
			origin := serveHTTP(t, "", map[string]*hub.Hub{"s": r.h}, map[string]*live.Packager{"s": p}, 0, nil)
			waitAV(t, r.h)
			if out.name != "http-ts" {
				// A window of five segments (10 s): VLC's DASH client starts
				// suggestedPresentationDelay (6 s) behind the live edge.
				waitListed(t, p, 5)
			}
			vlcPlays(t, vlc, ffprobe, origin+"/live/s"+out.path, out.tolerate)
		})
	}
	t.Run("srt", func(t *testing.T) {
		vlc := testpeer.VLC(t, "access_srt", "ts", "avcodec")
		ffmpeg := testpeer.Require(t, "ffmpeg")
		ffprobe := testpeer.Require(t, "ffprobe")
		r := startRun(t, runOptions{inputs: []string{fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 3, 0), "")}})
		o := serveSRT(t, "", srtout.Options{}, map[string]*hub.Hub{"s": r.h})
		waitAV(t, r.h)
		vlcPlays(t, vlc, ffprobe, o.url(), false)
	})
	t.Run("rtmp-play", func(t *testing.T) {
		vlc := testpeer.VLC(t, "avio", "avcodec")
		ffmpeg := testpeer.Require(t, "ffmpeg")
		ffprobe := testpeer.Require(t, "ffprobe")
		r := startRun(t, runOptions{inputs: []string{fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 3, 0), "")}})
		p := servePlay(t, "", rtmpplay.Options{}, nil, map[string]*hub.Hub{"s": r.h})
		waitLive(t, p.srv, "s")
		vlcPlays(t, vlc, ffprobe, p.url(), false)
	})
	t.Run("http-ts-audio-only-stretch", func(t *testing.T) { testVLCAudioOnlyStretch(t, false) })
	t.Run("srt-audio-only-stretch", func(t *testing.T) { testVLCAudioOnlyStretch(t, true) })
	t.Run("hls-fmp4-across-gap/vlc", func(t *testing.T) {
		peerLimit(t, vlcDiscontinuityLimit)
		probeVLCLimit(t, "h264_640.ts", 3)
	})
	t.Run("hls-fmp4-epoch-change/vlc", func(t *testing.T) {
		peerLimit(t, vlcDiscontinuityLimit)
		probeVLCLimit(t, "h264_aac_640.ts", 1)
	})
}

// TestGStreamerClass plays the outputs whose VLC-class client is
// GStreamer, with the GStreamer pass rule (see TestVLCClass): RTSP play
// over TCP, the RTMP push-out played back from MediaMTX's RTSP, and HLS
// fMP4 across an epoch change with no gap (A/V, then 6 s of
// h264_aac_640.ts, then A/V: two discontinuities with new EXT-X-MAPs),
// where each sink must also get buffers after the second failover. Across
// the video-only stretch of gapSource GStreamer loads the EXT-X-GAP URIs and
// stops (ruling R-T7a): that row skips, or with OS_PEER_LIMITS=1 probes the
// limitation. It runs alongside TestVLCClass's serial VLC rows.
func TestGStreamerClass(t *testing.T) {
	t.Parallel()
	t.Run("rtsp-play", func(t *testing.T) {
		t.Parallel()
		gst := testpeer.GStreamer(t, rtspElements...)
		ffmpeg := testpeer.Require(t, "ffmpeg")
		r := startRun(t, runOptions{inputs: []string{fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 3, 0), "")}})
		o := serveRTSP(t, "", rtspplay.Options{}, map[string]*hub.Hub{"s": r.h})
		waitAV(t, r.h)
		// Logged when the row fails too: whether a session played, and how
		// it ended, tells a stalled player from a silent server.
		defer func() { t.Logf("play %+v", o.srv.Stats()) }()
		gstPlays(t, gst, rtspPipeline(o.url()))
	})
	t.Run("push-out", func(t *testing.T) {
		t.Parallel()
		mtxRTMP := testpeer.MediaMTX(t)
		mtxRTSP := testpeer.MediaMTXPull(t)
		gst := testpeer.GStreamer(t, rtspElements...)
		ffmpeg := testpeer.Require(t, "ffmpeg")
		r := startRun(t, runOptions{inputs: []string{fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 4, 0), "")}})
		push, err := rtmppush.New(r.h, "rtmp://"+mtxRTMP+"/live/"+pushPath, rtmppush.Options{})
		require.NoError(t, err)
		runPusher(t, push)
		u := "rtsp://" + mtxRTSP + "/" + pushPath
		settleRTSP(t, u+"?transport=tcp")
		gstPlays(t, gst, rtspPipeline(u))
		t.Logf("push %+v", push.Stats())
	})
	t.Run("hls-fmp4-across-gap/gstreamer", func(t *testing.T) {
		t.Parallel()
		peerLimit(t, gstGapLimit)
		res := gstAcross(t, "h264_640.ts", 3)
		if res.err == nil {
			t.Errorf("GStreamer now plays HLS fMP4 across EXT-X-GAP entries: lift the skip (ruling R-T7a)")
			return
		}
		// 1.28 reports the failed gap download; 1.24 stops delivering.
		download := slices.ContainsFunc(res.errLines, func(l string) bool { return strings.Contains(l, "Couldn't download") })
		stalled := res.after["v"] == 0 && res.after["a"] == 0
		assert.True(t, download || stalled, "the known failure mode: %v", res.err)
		t.Logf("the known limitation: %v", res.err)
	})
	t.Run("hls-fmp4-epoch-change/gstreamer", func(t *testing.T) {
		t.Parallel()
		res := gstAcross(t, "h264_aac_640.ts", 1)
		require.NoError(t, res.err)
	})
}

// The known limitations of the VLC-class clients (ruling R-T7a, evidence in
// the M3b3 Task 7 report, section 5.1).
const (
	vlcDiscontinuityLimit = "VLC 3.0.20 cannot play fMP4 HLS past any EXT-X-DISCONTINUITY: it drains, " +
		"recreates its MP4 demuxer without the init segment (adaptive demux error: Failed to create demuxer " +
		"(nil) MP4) and reaches EOF; reproduced with an ffmpeg-made fMP4 playlist with one discontinuity, " +
		"a VLC defect not specific to gaps (ruling R-T7a)"
	gstGapLimit = "GStreamer's hlsdemux2 and hlsdemux (1.24, 1.28) load consecutive EXT-X-GAP URIs, get the " +
		"404 the server answers for them and stop: 1.28 with Couldn't download fragments (http-status-code " +
		"404), 1.24 with no buffer after the gap (ruling R-T7a)"
)

// probeVLCLimit plays the HLS fMP4 master of failoverSource with mid (VLC's
// display instance, stats as for the gap rows: when the stream switches back
// to A/V and 16 s later) and expects vlcDiscontinuityLimit: no answer after
// the switch back, and the demuxer failure in the log. A VLC that plays on
// fails the test.
func probeVLCLimit(t *testing.T, mid string, midPasses int) {
	t.Helper()
	vlc := testpeer.VLC(t, "adaptive", "mp4", "avcodec")
	ffmpeg := testpeer.Require(t, "ffmpeg")
	r, p, origin := failoverSource(t, ffmpeg, mid, midPasses, 4)
	r.waitActive(t, 0, rtspReady)
	waitListed(t, p, 3)
	v := startVLC(t, vlc, nil, origin+"/live/s/cmaf/master.m3u8")
	r.waitActive(t, 1, 30*time.Second)
	r.waitActive(t, 2, 30*time.Second)
	s1, ok1 := v.stats(t)
	time.Sleep(16 * time.Second)
	s2, ok2 := v.stats(t)
	v.quit(t)
	log := v.log.String()
	t.Logf("%s: stats back to A/V %+v (%v), 16 s later %+v (%v); log:\n%s", vlc, s1, ok1, s2, ok2, vlcErrors(log))
	if ok2 && s2.video > s1.video && s2.audio > s1.audio {
		t.Errorf("%s now plays HLS fMP4 across discontinuities: lift the skip (ruling R-T7a)", vlc)
		return
	}
	assert.Contains(t, log, "Failed to create demuxer", "the known failure mode")
}

// acrossResult is how GStreamer played across a failover: err says how it
// failed the pass rule, nil when it passed; after counts each sink's
// buffers after the second failover; errLines are its ERROR lines.
type acrossResult struct {
	err      error
	after    map[string]int
	errLines []string
}

// gstAcross plays the HLS fMP4 master of failoverSource with mid with
// GStreamer, for 40 s from its start, and applies the GStreamer pass rule
// plus: each sink gets buffers later than 12 s after the stream switched
// back to A/V, when GStreamer, joined at the live edge, plays what came
// after the second failover.
func gstAcross(t *testing.T, mid string, midPasses int) acrossResult {
	t.Helper()
	gst := testpeer.GStreamer(t, hlsElements...)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	r, p, origin := failoverSource(t, ffmpeg, mid, midPasses, 4)
	r.waitActive(t, 0, rtspReady)
	waitListed(t, p, 3)
	ch := runGst(t, gst, hlsPipeline(origin+"/live/s/cmaf/master.m3u8"), 40*time.Second)
	r.waitActive(t, 1, 30*time.Second)
	r.waitActive(t, 2, 30*time.Second)
	back := time.Now()
	var res gstResult
	select {
	case res = <-ch:
	case <-time.After(runLimit):
		t.Fatal("gst-launch-1.0 did not end")
	}
	after := map[string]int{}
	for sink, ts := range res.times {
		for _, at := range ts {
			if at.After(back.Add(12 * time.Second)) {
				after[sink]++
			}
		}
	}
	t.Logf("%s: buffers %v, %v later than 12 s after the switch back to A/V; errors %q, link lines %q", gst,
		res.counts(), after, res.errLines, res.linkLines)
	var errs []error
	if err := res.check(); err != nil {
		errs = append(errs, err)
	}
	for _, sink := range []string{"v", "a"} {
		if after[sink] == 0 {
			errs = append(errs, fmt.Errorf("sink %s: no buffer after the second failover", sink))
		}
	}
	return acrossResult{err: errors.Join(errs...), after: after, errLines: res.errLines}
}

// pushPath is the path of the RTSP MediaMTX that pulls, on demand,
// the push-out's target on the RTMP MediaMTX (OS_MEDIAMTX_RTMP):
// live/m3b3push (MTX_PATHS_M3B3PUSH_SOURCE).
const pushPath = "m3b3push"

func startVLCPair(t *testing.T, vlc testpeer.Peer, u string) *vlcPair {
	t.Helper()
	return startVLCPairWith(t, vlc, nil, nil, u)
}

// testVLCAudioOnlyStretch plays HTTP-TS, or SRT when srt is set, of A/V,
// then 6 s of audio only, then A/V, with the VLC pass rule, and samples
// VLC's stats 3 s after VLC started and when the stream switches to audio
// only (the A/V phase: its audio block rate), 2 s after that switch and when
// the stream switches back (the window: VLC, about 1 s behind the server,
// is past the A/V before the stretch and cannot have decoded the video
// after it), and 8 s after the switch back. In the window fewer video
// blocks than one GOP's frames are decoded, which proves it inside the
// stretch, while at least half the A/V phase's audio block rate is decoded
// and audio buffers are played; after the switch back, video is decoded
// again (at least 3 s of it). conform.ReadTS reads the same output clean,
// its PCR interval included (conform.RuleTSPCRInterval, ruling R-F2).
func testVLCAudioOnlyStretch(t *testing.T, srt bool) {
	modules := []string{"http", "ts", "avcodec"}
	if srt {
		modules = []string{"access_srt", "ts", "avcodec"}
	}
	vlc := testpeer.VLC(t, modules...)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	inputs := []string{
		fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 2, 0), ""),
		fileURL(audioOnlyClip(t, ffmpeg, 1), ""),
		fileURL(loopClip(t, ffmpeg, "h264_aac.ts", 2, 0), ""),
	}
	r := startRun(t, runOptions{inputs: inputs, open: chainAtEOF(inputs...)})
	var u string
	if srt {
		u = serveSRT(t, "", srtout.Options{}, map[string]*hub.Hub{"s": r.h}).url()
	} else {
		u = serveHTTP(t, "", map[string]*hub.Hub{"s": r.h}, nil, 0, nil) + "/live/s/stream.ts"
	}
	r.waitActive(t, 0, rtspReady)
	waitAV(t, r.h)
	capCh := readTS(u)
	pair := startVLCPair(t, vlc, u)
	type sample struct {
		at time.Time
		s  vlcStats
		ok bool
	}
	take := func() sample {
		st, ok := pair.disp.stats(t)
		return sample{time.Now(), st, ok}
	}
	time.Sleep(time.Until(pair.started.Add(3 * time.Second)))
	avStart := take()
	r.waitActive(t, 1, 30*time.Second)
	avEnd := take()
	time.Sleep(time.Until(avEnd.at.Add(2 * time.Second)))
	win0 := take()
	r.waitActive(t, 2, 30*time.Second)
	win1 := take()
	time.Sleep(8 * time.Second)
	after := take()
	t.Logf("stats: A/V phase %+v -> %+v; window %+v -> %+v (%v); 8 s after the switch back %+v",
		avStart.s, avEnd.s, win0.s, win1.s, win1.at.Sub(win0.at).Round(time.Millisecond), after.s)
	pair.finish(t, ffprobe)
	for _, smp := range []sample{avStart, avEnd, win0, win1, after} {
		require.True(t, smp.ok, "VLC answered stats; log:\n%s", vlcErrors(pair.disp.log.String()))
	}
	rate := float64(avEnd.s.audio-avStart.s.audio) / avEnd.at.Sub(avStart.at).Seconds()
	window := win1.at.Sub(win0.at).Seconds()
	require.Positive(t, rate, "audio decoded in the A/V phase")
	require.Greater(t, window, 2.0, "a window of more than 2 s inside the stretch")
	assert.Less(t, win1.s.video-win0.s.video, gopVideo, "no video decoded in the window: it is inside the stretch")
	assert.GreaterOrEqual(t, float64(win1.s.audio-win0.s.audio), 0.5*rate*window,
		"audio decoded through the stretch at half the A/V phase's rate (%.1f blocks/s) or more", rate)
	assert.Positive(t, win1.s.played-win0.s.played, "audio buffers played through the stretch")
	assert.Greater(t, after.s.video-win1.s.video, 3*gopVideo, "video decoded after the stretch")
	r.check(t, []uint32{1, 2, 3})
	c := waitCapture(t, capCh)
	assert.Empty(t, c.Violations, "every rule, %s included", conform.RuleTSPCRInterval)
	t.Logf("hub %s; conform %s; violations %v", kindCounts(r.col.frames), kindCounts(c.Frames), c.Violations)
}

// TestVLCLogTolerance checks the matcher of ruling R-T1c on log excerpts
// shaped like VLC 3.0.20's, one log per VLC process: a start-up pair is
// tolerated right after each clock reset, at most 4 per process, on the
// HLS TS, HLS fMP4 and DASH rows; a pair without its own reset, two pairs
// after one reset, a fifth pair, a pair on a strict row (HTTP-TS and every
// other non-adaptive row), or another error fails the log.
// VLC logs no marker for rc's stats answer, so no start-up window is
// checked.
func TestVLCLogTolerance(t *testing.T) {
	t.Parallel()
	const (
		opened  = "[00007a75bc000c90] main input debug: `http://127.0.0.1:1/live/s/cmaf/index.mpd' successfully opened"
		segment = "[00007a75b8001150] adaptive demux debug: Retrieving http://127.0.0.1:1/live/s/cmaf/0-6.m4s"
		header  = "Accept-Encoding: deflate, gzip"
		late    = "[00007aa760000c90] main input error: ES_OUT_SET_(GROUP_)PCR  is called too late (pts_delay increased to 1000 ms)"
		reset   = "[00007aa760000c90] main input debug: ES_OUT_RESET_PCR called"
		picture = "[00007aa75c0f0380] main decoder debug: Received first picture"
		noClock = "[00007aa75c0f0380] main decoder error: Timestamp conversion failed for 5520001: no reference clock"
		convert = "[00007aa75c0f0380] main decoder error: Could not convert timestamp 0 for FFmpeg"
		other   = "[00007aa75c0f0380] main decoder error: buffer deadlock prevented"
		cannot  = "[00007aa75c0f0380] main stream error: cannot pre fill buffer"
	)
	lateAt := func(ms string) string { return strings.Replace(late, "1000 ms", ms+" ms", 1) }
	startup := []string{late, reset, picture, noClock, convert}
	pair := []string{noClock, convert}
	join := func(parts ...[]string) string {
		var all []string
		for _, p := range parts {
			all = append(all, p...)
		}
		return strings.Join(all, "\n")
	}
	// The four resets of the failing hls-fmp4 run (task 7 report, section
	// 12), with pairs after resets 1 and 3.
	fourResets := join(
		[]string{opened, late, reset, picture}, pair, []string{segment},
		[]string{lateAt("1029"), reset, segment},
		[]string{lateAt("1064"), reset}, pair, []string{segment},
		[]string{lateAt("1071"), reset, segment},
	)
	fivePairs := make([][]string, 0, 15)
	for range 5 {
		fivePairs = append(fivePairs, []string{late, reset}, pair, []string{segment})
	}
	for _, tc := range []struct {
		name      string
		log       string
		tolerate  bool
		bad       int
		tolerated int
	}{
		{"clean", join([]string{opened, segment, header}), true, 0, 0},
		{"after the reset", join([]string{opened, segment}, startup, []string{segment}), true, 0, 1},
		{"reset without first picture", join([]string{opened, late, reset}, pair), true, 0, 1},
		{"pcr-late line with another delay", join([]string{opened, lateAt("2033"), reset, picture}, pair), true, 0, 1},
		{"four resets, pairs after 1 and 3", fourResets, true, 0, 2},
		{"a pair after each of two resets", join([]string{opened}, startup, []string{segment}, startup), true, 0, 2},
		{"four pairs", join(append([][]string{{opened}}, fivePairs[:12]...)...), true, 0, 4},
		{"five pairs", join(append([][]string{{opened}}, fivePairs...)...), true, 2, 4},
		{"two pairs after one reset", join([]string{opened}, startup, []string{segment}, pair), true, 2, 1},
		{"a pair without its own reset", join([]string{opened}, startup, []string{segment, picture}, pair), true, 2, 1},
		{"without any reset", join([]string{opened, segment, picture}, pair), true, 2, 0},
		{"reset without the pcr-late line", join([]string{opened, segment, reset, picture}, pair), true, 2, 0},
		{"a message between the reset and the pair", join([]string{opened, late, reset, segment}, pair), true, 2, 0},
		{"a message inside the pair", join([]string{opened, late, reset, picture, noClock, segment, convert}), true, 2, 0},
		{"half the pair", join([]string{opened, late, reset, picture, noClock}), true, 1, 0},
		{"a strict row (http-ts)", join([]string{opened}, startup), false, 2, 0},
		{"with another error", join([]string{opened}, startup, []string{other}), true, 1, 1},
		{"with a cannot line", join([]string{opened}, startup, []string{cannot}), true, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bad, tolerated := vlcBadLines(tc.log, tc.tolerate)
			assert.Len(t, bad, tc.bad, "bad lines %q", bad)
			assert.Equal(t, tc.tolerated, tolerated)
		})
	}
	// A pair on each instance of a row (display and dump): each process
	// has its own allowance.
	t.Run("a pair on each instance", func(t *testing.T) {
		t.Parallel()
		for _, name := range []string{"display", "dump"} {
			bad, tolerated := vlcBadLines(join([]string{opened, segment}, startup), true)
			assert.Empty(t, bad, name)
			assert.Equal(t, 1, tolerated, name)
		}
	})
}
