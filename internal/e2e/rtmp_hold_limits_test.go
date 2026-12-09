package e2e

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/pipeline"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp"
	"github.com/ntt0601zcoder/open-streamer/pkg/rtmp/rtmptest"
)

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
