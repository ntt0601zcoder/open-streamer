package e2e

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp/rtmptest"
)

// The RTMP input scenarios feed the RTMP inputs from independent peers (ffmpeg
// publishing to our listener, MediaMTX serving our pull, and ffmpeg-written
// enhanced-FLV H.265 replayed by our publisher) through a pipeline into a
// hub, and check the frames that a hub subscriber collects. The hold-limit
// scenarios use our own RTMP server and publisher, and check that the frames
// a new session holds count for the input's start and stall limits.

// mtxReady bounds the wait for a MediaMTX pull of the live clip to
// deliver: MediaMTX makes a path ready 2 to 2.5 s after its publisher
// connects, once it knows the tracks. mtxReadyHEVC is the tighter bound for
// the 6 s h265_aac.flv, so that the pull still reads its last two GOPs
// (keys every second from 0.08 s): a later join would leave the row's
// counts nearly unchecked.
const (
	mtxReady     = 6 * time.Second
	mtxReadyHEVC = 3500 * time.Millisecond
)

// ffmpegBurst is how far ahead of real time ffmpeg -re sends at its start
// (its -readrate_initial_burst default, 0.5 s since ffmpeg 6.1).
const ffmpegBurst = 500 * time.Millisecond

// tagCounts counts the coded video frames and the AAC frames in tags, as
// epoch 1.
func tagCounts(t *testing.T, tags []rtmp.FLVTag) kindMap {
	t.Helper()
	out := kindMap{}
	for i, tg := range tags {
		switch tg.Type {
		case rtmp.FLVVideo:
			v, err := rtmp.ParseVideoTag(tg.Data)
			require.NoError(t, err, "tag %d", i)
			if v.Kind == rtmp.VideoCodedFrames {
				out[epochKind{1, media.KindVideo}]++
			}
		case rtmp.FLVAudio:
			a, err := rtmp.ParseAudioTag(tg.Data)
			if errors.Is(err, rtmp.ErrUnsupportedCodec) {
				continue // h265_aac.flv's enhanced-audio config tags
			}
			require.NoError(t, err, "tag %d", i)
			if !a.SequenceHeader {
				out[epochKind{1, media.KindAudio}]++
			}
		}
	}
	return out
}

// videoFromKey counts the coded video frames of tags from the first
// keyframe at or after the source time after (from the first tag) on, and
// the keyframes among them.
func videoFromKey(t *testing.T, tags []rtmp.FLVTag, after time.Duration) (frames, keys int) {
	t.Helper()
	from := false
	for _, tg := range tags {
		if tg.Type != rtmp.FLVVideo {
			continue
		}
		v, err := rtmp.ParseVideoTag(tg.Data)
		require.NoError(t, err)
		if v.Kind != rtmp.VideoCodedFrames {
			continue
		}
		at := time.Duration(tg.Timestamp-tags[0].Timestamp) * time.Millisecond
		if v.Key && at >= after {
			from = true
		}
		if from {
			frames++
			if v.Key {
				keys++
			}
		}
	}
	return frames, keys
}

// TestRTMPListenFFmpeg has ffmpeg publish the 36 s live clip into our
// RTMP listener in real time. The run reads for liveSpan, with drift
// evaluated and no drift epoch, and delivers one epoch of clean frames,
// every frame of the clip accounted for. The audio grid drops a few audio
// frames as ahead of it (3 on every run): each of the clip's 5
// concatenation points overlaps audio by 16 ms (two frames 5.3 ms apart,
// the same in the TS clip and the FLV ffmpeg makes of it), and the grid
// drops a frame whenever the lead passes one frame, so at most one per
// concatenation point.
func TestRTMPListenFFmpeg(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg", "rtmp")
	clip := liveClip(t, ffmpeg)
	data, err := os.ReadFile(clip)
	require.NoError(t, err)
	src := demuxCounts(t, data)
	port := freeTCPPort(t)
	var rl readerLog
	r := startRun(t, runOptions{inputs: []string{rtmpListen(port)}, open: rl.wrap(nil)})
	waitListening(t, port)
	f := startFFmpeg(t, ffmpeg, "-re", "-i", clip, "-c", "copy", "-f", "flv", rtmpPublish(port))
	r.endWith(f.done)

	r.check(t, []uint32{1})
	f.requireExited(t)
	got, st := r.col.counts(), rl.stats()
	assertRTMPCounts(t, src, got, r, st, rowBounds{})
	assert.LessOrEqual(t, st["audio_dropped_ahead"], uint64(clipPasses-1), "audio dropped as ahead of the grid")
	assert.Zero(t, r.stats.Switches)
	assert.GreaterOrEqual(t, r.col.span(), liveSpan, "read time")
	assert.Positive(t, r.stats.Clock.DriftEvaluations, "drift evaluated")
	t.Logf("source %s, delivered %s over %v; clock %+v; reader %v; failures %v",
		src, got, r.col.span().Round(time.Millisecond), r.stats.Clock, st, r.failures())
}

// TestRTMPListenHEVC replays the tags of h265_aac.flv, which ffmpeg
// wrote as enhanced FLV, into our RTMP listener with our publisher, in real
// time: one epoch of clean H.265 and AAC frames, every coded frame of the
// file accounted for.
func TestRTMPListenHEVC(t *testing.T) {
	t.Parallel()
	tags := flvTags(t, "h265_aac.flv")
	src := tagCounts(t, tags)
	port := freeTCPPort(t)
	var rl readerLog
	r := startRun(t, runOptions{inputs: []string{rtmpListen(port)}, open: rl.wrap(nil)})
	waitListening(t, port)
	done, perr := publishTags(t, rtmpPublish(port), tags)
	r.endWith(done)

	r.check(t, []uint32{1})
	<-done
	require.NoError(t, *perr)
	got, st := r.col.counts(), rl.stats()
	assertRTMPCounts(t, src, got, r, st, rowBounds{})
	assertCodecs(t, r.col.frames, media.CodecH265, media.CodecAAC)
	t.Logf("source %s, delivered %s; clock %+v; reader %v", src, got, r.stats.Clock, st)
}

// TestRTMPMediaMTX has ffmpeg publish the live clip to MediaMTX, and our
// RTMP pull play it from there once the path is ready: one epoch of clean
// frames, read for liveSpan with drift evaluated, short of the clip by at
// most what was sent before the join (joinBounds).
func TestRTMPMediaMTX(t *testing.T) {
	t.Parallel()
	mtx := testpeer.MediaMTX(t)
	ffmpeg := testpeer.Require(t, "ffmpeg", "rtmp")
	clip := liveClip(t, ffmpeg)
	data, err := os.ReadFile(clip)
	require.NoError(t, err)
	src := demuxCounts(t, data)
	url := "rtmp://" + mtx + "/" + mtxPath("h264")

	f := startFFmpeg(t, ffmpeg, "-re", "-i", clip, "-c", "copy", "-f", "flv", url)
	started := time.Now()
	ended := make(chan struct{})
	var rl readerLog
	r := startRun(t, runOptions{inputs: []string{url}, open: rl.wrap(mtxOpen(ended))})
	mtxEnd(r, f.done, ended)
	r.waitActive(t, 0, mtxReady)
	join := time.Since(started)

	r.check(t, []uint32{1})
	f.requireExited(t)
	got, st := r.col.counts(), rl.stats()
	b := joinBounds(join, ffmpegBurst)
	assertRTMPCounts(t, src, got, r, st, b)
	assertCodecs(t, r.col.frames, media.CodecH264, media.CodecAAC)
	assert.Zero(t, r.stats.Switches)
	assert.GreaterOrEqual(t, r.col.span(), liveSpan, "read time")
	assert.Positive(t, r.stats.Clock.DriftEvaluations, "drift evaluated")
	t.Logf("joined %v after the publish (bound %+v); source %s, delivered %s over %v; clock %+v; reader %v; failures %v",
		join.Round(time.Millisecond), b, src, got, r.col.span().Round(time.Millisecond), r.stats.Clock,
		st, r.failures())
}

// TestRTMPMediaMTXHEVC publishes the tags of h265_aac.flv to MediaMTX with
// our publisher, and our RTMP pull plays them back once the path is ready:
// MediaMTX's enhanced-RTMP writer is the independent peer. One epoch of
// clean H.265 and AAC frames, short of the file by at most what was sent
// before the join, which comes within mtxReadyHEVC; so at least the file's
// GOPs from its first keyframe after mtxReadyHEVC on (two) are delivered.
func TestRTMPMediaMTXHEVC(t *testing.T) {
	t.Parallel()
	mtx := testpeer.MediaMTX(t)
	tags := flvTags(t, "h265_aac.flv")
	src := tagCounts(t, tags)
	minVideo, minKeys := videoFromKey(t, tags, mtxReadyHEVC)
	require.GreaterOrEqual(t, minKeys, 2, "GOPs after the join limit")
	url := "rtmp://" + mtx + "/" + mtxPath("h265")

	done, perr := publishTags(t, url, tags)
	started := time.Now()
	ended := make(chan struct{})
	var rl readerLog
	r := startRun(t, runOptions{inputs: []string{url}, open: rl.wrap(mtxOpen(ended))})
	mtxEnd(r, done, ended)
	r.waitActive(t, 0, mtxReadyHEVC)
	join := time.Since(started)

	r.check(t, []uint32{1})
	<-done
	require.NoError(t, *perr)
	got, st := r.col.counts(), rl.stats()
	b := joinBounds(join, 0)
	assertRTMPCounts(t, src, got, r, st, b)
	assert.GreaterOrEqual(t, got[epochKind{1, media.KindVideo}], minVideo, "video frames from the first key after %v", mtxReadyHEVC)
	assertCodecs(t, r.col.frames, media.CodecH265, media.CodecAAC)
	t.Logf("joined %v after the publish (bound %+v); source %s, delivered %s; clock %+v; reader %v",
		join.Round(time.Millisecond), b, src, got, r.stats.Clock, st)
}

// TestRTMPReconnect has ffmpeg publish h264_aac.ts into our RTMP
// listener twice, the second publisher starting as soon as the first has
// exited: one epoch change, every frame of both publishes accounted for
// (each epoch at most one frame short, dropped by the Clock before the
// epoch's keyframe), and the TCP listener up throughout, without a stall in
// between.
func TestRTMPReconnect(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg", "rtmp")
	clip, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", "h264_aac.ts"))
	require.NoError(t, err)
	src := demuxCounts(t, fixtureBytes(t, "h264_aac.ts"))
	port := freeTCPPort(t)
	var rl readerLog
	r := startRun(t, runOptions{inputs: []string{rtmpListen(port)}, open: rl.wrap(nil)})
	waitListening(t, port)

	// Sample the listening socket until the second publisher has exited.
	var samples, down atomic.Int64
	stopSampling, sampled := make(chan struct{}), make(chan struct{})
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() { close(stopSampling) })
		<-sampled
	}
	t.Cleanup(stop) // a publish that fails the test stops it too
	_, procfs := tcpListening(port)
	go func() {
		defer close(sampled)
		for {
			select {
			case <-stopSampling:
				return
			case <-time.After(5 * time.Millisecond):
			}
			if up, known := tcpListening(port); known {
				samples.Add(1)
				if !up {
					down.Add(1)
				}
			}
		}
	}()

	publish := func() {
		f := startFFmpeg(t, ffmpeg, "-re", "-i", clip, "-c", "copy", "-f", "flv", rtmpPublish(port))
		f.requireExited(t)
	}
	publish()
	restart := time.Now()
	publish()
	second := time.Since(restart)
	stop()
	assert.Empty(t, r.failures(), "no stall between the publishers")
	r.end()

	r.check(t, []uint32{1, 2})
	if procfs {
		assert.Positive(t, samples.Load())
		assert.Zero(t, down.Load(), "samples with the listener down, of %d", samples.Load())
	} else {
		t.Log("no procfs: listener continuity not sampled")
	}
	assert.Zero(t, r.stats.Switches)
	got, st := kindCounts(r.col.frames), rl.stats()
	double := kindMap{}
	for k, n := range src {
		double[k] = 2 * n
	}
	assertRTMPCounts(t, double, flat(got), r, st, rowBounds{})
	assert.EqualValues(t, 2, st["publishers"])
	for _, e := range []uint32{1, 2} {
		for _, k := range []media.Kind{media.KindVideo, media.KindAudio} {
			want, n := src[epochKind{1, k}], got[epochKind{e, k}]
			assert.LessOrEqual(t, n, want, "epoch %d %v", e, k)
			assert.GreaterOrEqual(t, n, want-1, "epoch %d %v", e, k)
		}
	}
	t.Logf("source %s per publisher, delivered %s; second publish took %v; clock %+v; "+
		"listener samples %d (%d down); reader %v",
		src, got, second.Round(time.Millisecond), r.stats.Clock, samples.Load(), down.Load(), st)
}

// tagsUntil returns the tags of a session up to ms of its time.
func tagsUntil(t *testing.T, tags []rtmp.FLVTag, ms uint32) []rtmp.FLVTag {
	t.Helper()
	for i, tg := range tags {
		if tg.Timestamp > ms {
			return tags[:i]
		}
	}
	t.Fatalf("the session ends before %d ms", ms)
	return nil
}

var avLayout = []media.Kind{media.KindVideo, media.KindAudio}

// An RTMP pull whose timeout_sec is 1 starts. The session's first frames
// come out of the ingest a second after its first video frame (the hold that
// learns the DTS shift, which keeps the audio behind the video), so the
// first frame Read returns is more than a second after the open, of an input
// that has delivered all along. The frames held count for the start limit:
// the input is not failed at one second, reopened, and failed again without
// end.
func TestRTMPPullStartsInsideItsHold(t *testing.T) {
	t.Parallel()
	tags := tagsUntil(t, flvTags(t, "h264_aac.flv"), 3000)
	srv := rtmptest.NewPlayServer(t, tags, rtmptest.PlayOptions{Pace: true})
	r := startRun(t, runOptions{
		inputs: []string{srv.URL("live/s?mode=pull")},
		tune: func(o *pipeline.Options) {
			o.Sources = []ingest.Input{{URL: o.Inputs[0], Timeout: time.Second}}
			o.Layout = avLayout
		},
	})
	r.waitActive(t, 0, rtmpOutRead)
	require.Empty(t, r.failures(), "the input was failed while it delivered into its hold")
	r.end() // the server ends the stream: the pull's failure then ends the run

	r.check(t, []uint32{1})
	assert.Len(t, srv.Requests(), 1, "the input was opened once")
	assert.Len(t, r.failures(), 1, "the end of the stream")
	want, got := tagCounts(t, tags), kindCounts(r.col.frames)
	v, a := epochKind{1, media.KindVideo}, epochKind{1, media.KindAudio}
	assert.Equal(t, want[v], got[v], "every video frame of the session, from its first keyframe")
	assert.Positive(t, got[a])
}

// A publisher that comes back inside the stall limit is not a stall. The new
// session holds its first second, so its first frame comes out a second
// after it began: here 2.1 s after the last frame of the session before,
// with a stall limit of 2 s. The frames held count for the stall limit, as
// the audio that used to pass the hold did: the input is not failed, and a
// backup would not have taken over for a reconnect.
func TestRTMPPublisherReturnsInsideTheStallLimit(t *testing.T) {
	t.Parallel()
	const (
		stall = 2 * time.Second
		gap   = stall - 900*time.Millisecond
	)
	tags := tagsUntil(t, flvTags(t, "h264_aac.flv"), 1500)
	port := freeTCPPort(t)
	r := startRun(t, runOptions{
		inputs: []string{rtmpListen(port)},
		tune: func(o *pipeline.Options) {
			o.StallTimeout = stall
			o.Layout = avLayout
		},
	})
	waitListening(t, port)

	require.NoError(t, rtmptest.Publish(t.Context(), rtmpPublish(port), tags, true))
	time.Sleep(gap) // the publisher is away
	require.NoError(t, rtmptest.Publish(t.Context(), rtmpPublish(port), tags, true))
	require.Empty(t, r.failures(), "the publisher was away for %v, the stall limit is %v", gap, stall)
	r.end() // no third publisher: the stall that follows ends the run

	r.check(t, []uint32{1, 2})
	assert.Zero(t, r.stats.Switches)
	want, got := tagCounts(t, tags), kindCounts(r.col.frames)
	for _, epoch := range []uint32{1, 2} {
		assert.Equal(t, want[epochKind{1, media.KindVideo}], got[epochKind{epoch, media.KindVideo}],
			"every video frame of session %d", epoch)
		assert.Positive(t, got[epochKind{epoch, media.KindAudio}], "audio of session %d", epoch)
	}
}
