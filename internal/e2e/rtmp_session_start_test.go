package e2e

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/output/rtmpplay"
)

// assertStartInterleaved checks the order of a stream's first frames in the
// hub: from the first video keyframe on, an audio frame comes before a
// second of video has gone by. An output that starts a player there and
// waits a second for the audio (the FLV muxer's start hold) must find it.
func assertStartInterleaved(t *testing.T, frames []media.Frame) {
	t.Helper()
	k := slices.IndexFunc(frames, func(f media.Frame) bool { return f.Kind() == media.KindVideo && f.Key })
	require.GreaterOrEqual(t, k, 0, "the hub has a video keyframe")
	for i, f := range frames[k:] {
		if f.Kind() == media.KindAudio {
			return
		}
		require.Less(t, f.DTS-frames[k].DTS, int64(media.ClockRate),
			"%d video frames in a row from the first keyframe, and no audio yet", i+1)
	}
	require.Fail(t, "no audio after the first keyframe")
}

// endedPlayers is the number of players st counts as ended.
func endedPlayers(st rtmpplay.Stats) uint64 {
	return st.EndedDeadline + st.EndedWriteError + st.EndedCodecChange + st.EndedHubClosed +
		st.EndedLeft + st.EndedShutdown + st.EndedRevoked
}

// startGate stops a pipeline's reader once: at the first Read after the hub
// went live. The pipeline asks for a frame only when it has written the one
// before, so at that Read the hub holds the session's start up to the
// release that made it live, and nothing after it, until release is called.
type startGate struct {
	mu     sync.Mutex
	h      *hub.Hub
	once   sync.Once
	paused chan struct{} // closed when the reader has stopped
	resume chan struct{} // closed by release
}

func newStartGate() *startGate {
	return &startGate{paused: make(chan struct{}), resume: make(chan struct{})}
}

func (g *startGate) watch(h *hub.Hub) {
	g.mu.Lock()
	g.h = h
	g.mu.Unlock()
}

func (g *startGate) release() {
	select {
	case <-g.resume:
	default:
		close(g.resume)
	}
}

// gatedReader is a reader whose Reads pass a startGate.
type gatedReader struct {
	ingest.Reader
	g *startGate
}

func (r gatedReader) Read() (ingest.Frame, error) {
	r.g.mu.Lock()
	h := r.g.h
	r.g.mu.Unlock()
	if h.Live() {
		r.g.once.Do(func() {
			close(r.g.paused)
			<-r.g.resume
		})
	}
	return r.Reader.Read()
}

// An RTMP player that joins at the session's first keyframe, while the
// frames behind it are still on their way to the hub, gets the stream's
// audio and plays to the end. The reader is stopped at the instant the hub
// goes live, the player subscribes, and the rest follows. Before the ingest
// held the session's first audio with its video, the hub then held the
// keyframe with a second of audio ahead of it and a second of video in a
// row behind it: the player's muxer saw no audio within its start hold,
// played video only, and the first audio frame ended the connection with a
// codec change the stream never had.
func TestRTMPSessionStartPlayerGetsAudio(t *testing.T) {
	t.Parallel()
	tags := flvTags(t, "h264_aac.flv")
	port := freeTCPPort(t)
	gate := newStartGate()
	r := startRun(t, runOptions{
		inputs: []string{rtmpListen(port)},
		open: func(ctx context.Context, u string) (ingest.Reader, error) {
			in, err := ingest.OpenDev(ctx, ingest.Input{URL: u}, ingest.Env{})
			if err != nil {
				return nil, err //nolint:wrapcheck // the pipeline wraps it
			}
			return gatedReader{Reader: in, g: gate}, nil
		},
		prepare: gate.watch,
	})
	t.Cleanup(gate.release) // before the run's own cleanup, which waits for the reader
	waitListening(t, port)
	play := servePlay(t, "", rtmpplay.Options{}, nil, map[string]*hub.Hub{"s": r.h})
	done, perr := publishTags(t, rtmpPublish(port), tags)
	r.endWith(done)

	select {
	case <-gate.paused:
	case <-time.After(rtmpOutRead):
		t.Fatal("the hub did not go live")
	}
	require.True(t, play.srv.Live("s"))
	got := readPlay(play.url())
	require.Eventually(t, func() bool {
		return slices.ContainsFunc(r.h.Stats(), func(s hub.SubStats) bool { return s.Name == "rtmp s" })
	}, rtmpOutRead, time.Millisecond, "the player subscribed")
	gate.release()

	r.check(t, []uint32{1})
	require.NoError(t, *perr)
	c := waitCapture(t, got)
	require.Eventually(t, func() bool { return endedPlayers(play.srv.Stats()) == 1 },
		rtmpOutRead, 10*time.Millisecond, "the player ended")
	st := play.srv.Stats()
	assert.Zero(t, st.EndedCodecChange, "the stream's codecs never changed")
	assert.Equal(t, uint64(1), st.EndedHubClosed, "the player played to the end of the stream")

	assertStartInterleaved(t, r.col.frames)
	hv, _ := byKind(r.col.frames, media.KindVideo)
	gv, _ := byKind(c.Frames, media.KindVideo)
	ga, _ := byKind(c.Frames, media.KindAudio)
	require.Len(t, gv, len(hv), "the player joined at the first keyframe and got every video frame")
	require.NotEmpty(t, ga, "the player got audio")
	assert.Empty(t, c.Violations)
	assert.Equal(t, []uint32{1}, epochs(c.Frames))
	assertMatchesHub(t, r.col.frames, c.Frames)
	t.Logf("hub %s; play %+v", kindCounts(r.col.frames), st)
}
