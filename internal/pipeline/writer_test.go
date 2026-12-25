package pipeline

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

var avLayout = []media.Kind{media.KindVideo, media.KindAudio}

// audioFirst is the first release of a session whose audio arrived before its
// first keyframe, the shape every RTMP start has: n audio frames (track 1)
// at or after the keyframe's PTS, then the keyframe (track 0, DTS 0, PTS two
// frames later) and two more video frames. Every frame is of epoch.
func audioFirst(n int, epoch uint32) []media.Frame {
	const keyPTS = 2 * vDur
	out := make([]media.Frame, 0, n+3)
	for i := range n {
		ts := int64(keyPTS + i*aDur)
		out = append(out, media.Frame{Track: 1, Epoch: epoch, Config: audioCfg, DTS: ts, PTS: ts, Key: true, Data: [][]byte{{2}}})
	}
	for i := range 3 {
		dts := int64(i * vDur)
		out = append(out, media.Frame{Track: 0, Epoch: epoch, Config: videoCfg, DTS: dts, PTS: dts + keyPTS, Key: i == 0, Data: [][]byte{{1}}})
	}
	return out
}

// kindsOf lists the kinds of the hub's track configs, in track order.
func kindsOf(h *hub.Hub) []media.Kind {
	cfgs := h.TrackConfigs()
	out := make([]media.Kind, 0, len(cfgs))
	for _, tc := range cfgs {
		out = append(out, tc.Kind)
	}
	return out
}

// A paced writer reads the time before each frame, which lets a test look at
// the hub between two frames of one release, from the writer's own
// goroutine: with every frame due, the hub is never live on the audio alone.
// What a DESCRIBE reads there (Live, then TrackConfigs) is either a hub that
// is not live or both tracks.
func TestWriterReleaseReachesTheHubWhole(t *testing.T) {
	h := hub.New(hub.Options{})
	now := time.Unix(1000, 0)
	release := audioFirst(46, 1)
	type view struct {
		live  bool
		kinds []media.Kind
	}
	var seen []view
	w := &writer{
		h:    h,
		pace: true,
		now: func() time.Time {
			seen = append(seen, view{h.Live(), kindsOf(h)})
			return now
		},
		sleep: func(context.Context, time.Duration) error {
			t.Error("every frame is due: the writer must not sleep")
			return nil
		},
		anchored: 1,
		anchors:  map[uint32]media.Anchor{1: {Epoch: 1, Start: 0, Wall: now.Add(-time.Minute)}},
	}
	require.NoError(t, w.write(context.Background(), release))

	require.Len(t, seen, len(release), "the writer read the time once a frame")
	for i, v := range seen {
		if v.live {
			require.Equal(t, avLayout, v.kinds, "before frame %d the hub is live on %v", i, v.kinds)
		}
	}
	assert.True(t, h.Live())
	assert.Equal(t, avLayout, kindsOf(h))
}

// A frame that is not due yet ends the run before it: what came before is in
// the hub while the writer sleeps, and a failed sleep leaves it there.
func TestWriterWritesBeforeItSleeps(t *testing.T) {
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<10)
	now := time.Unix(1000, 0)
	frames := make([]media.Frame, 0, 6)
	for i := range 6 {
		dts := int64(i * vDur)
		frames = append(frames, media.Frame{Track: 0, Epoch: 1, Config: videoCfg, DTS: dts, PTS: dts, Key: i == 0, Data: [][]byte{{1}}})
	}
	// Frames 0 to 2 are due; frame 3 is 40 ms ahead, and the sleep for it
	// moves the time past the rest.
	boom := errors.New("boom")
	var atSleep []int
	fail := false
	w := &writer{
		h:    h,
		pace: true,
		now:  func() time.Time { return now },
		sleep: func(_ context.Context, d time.Duration) error {
			atSleep = append(atSleep, len(sub.C()))
			if fail {
				return boom
			}
			now = now.Add(d + time.Second)
			return nil
		},
		anchored: 1,
		anchors:  map[uint32]media.Anchor{1: {Epoch: 1, Start: 0, Wall: now.Add(-media.ToDuration(2 * vDur))}},
	}
	require.NoError(t, w.write(context.Background(), frames))
	assert.Equal(t, []int{3}, atSleep, "frames in the hub at each sleep")
	assert.Len(t, drain(sub), 6)

	// The same again from a later time, with a sleep that fails.
	more := make([]media.Frame, 0, 6)
	for i := range 6 {
		f := frames[i]
		f.DTS += 600 * vDur
		f.PTS = f.DTS
		more = append(more, f)
	}
	now, atSleep, fail = now.Add(media.ToDuration(600*vDur)-time.Second-media.ToDuration(vDur)), nil, true
	require.ErrorIs(t, w.write(context.Background(), more), boom)
	assert.Equal(t, []int{3}, atSleep)
	assert.Len(t, drain(sub), 3, "the frames before the failed sleep were written, and none after")
}

// A context that ends in the middle of a release leaves the frames before
// that point in the hub, and none after.
func TestWriterContextEndsARun(t *testing.T) {
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<10)
	now := time.Unix(1000, 0)
	release := audioFirst(10, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	w := &writer{
		h:    h,
		pace: true,
		now: func() time.Time {
			if calls++; calls == 5 {
				cancel() // read for the fifth frame
			}
			return now
		},
		sleep:    func(context.Context, time.Duration) error { return nil },
		anchored: 1,
		anchors:  map[uint32]media.Anchor{1: {Epoch: 1, Start: 0, Wall: now.Add(-time.Minute)}},
	}
	require.ErrorIs(t, w.write(ctx, release), context.Canceled)
	assert.Len(t, drain(sub), 4)

	// Unpaced, a context that is already done writes nothing.
	w.pace = false
	require.ErrorIs(t, w.write(ctx, release), context.Canceled)
	assert.Empty(t, drain(sub))
}

// A run of frames ends at an anchor: when a release carries the end of one
// epoch and the start of the next, the next epoch's anchor is recorded once
// the frames before it are in the hub, and before its own first frame.
func TestWriterWritesBeforeItAnchors(t *testing.T) {
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<10)
	at := time.Unix(1000, 0)
	c := clock.New(clock.Options{Kinds: videoOnly, Now: func() time.Time { return at }})
	next := int64(0)
	push := func(n int) []media.Frame {
		var out []media.Frame
		for i := range n {
			f := media.Frame{Track: 0, Config: videoCfg, DTS: next, PTS: next, Key: i == 0, Data: [][]byte{{1}}}
			out = append(out, c.PushAt(f, at.Add(media.ToDuration(next)))...)
			next += vDur
		}
		return append(out, c.Flush()...)
	}
	type view struct {
		inHub    int
		anchored bool // epoch 2 has its anchor
	}
	var seen []view
	w := &writer{
		h:    h,
		c:    c,
		pace: true,
		now: func() time.Time {
			_, ok := h.Anchor(2)
			seen = append(seen, view{len(sub.C()), ok})
			return at.Add(time.Hour) // every frame is due
		},
		sleep:   func(context.Context, time.Duration) error { return nil },
		anchors: map[uint32]media.Anchor{},
	}
	require.NoError(t, w.write(context.Background(), push(5)))
	require.Equal(t, uint32(1), w.anchored)

	// One release: three more frames of epoch 1, then five of epoch 2.
	seen = nil
	out := push(3)
	c.Break(true)
	out = append(out, push(5)...)
	require.Len(t, out, 8)
	require.Equal(t, uint32(1), out[2].Epoch)
	require.Equal(t, uint32(2), out[3].Epoch)
	require.NoError(t, w.write(context.Background(), out))
	require.Len(t, seen, 8)
	for i := range 3 {
		assert.False(t, seen[i].anchored, "epoch 2 has no anchor at frame %d of epoch 1", i)
	}
	assert.Equal(t, view{inHub: 8, anchored: true}, seen[3],
		"at epoch 2's first frame its anchor is set and epoch 1 is in the hub")
	assert.Len(t, drain(sub), 13)
}

// The first release of a live, unpaced input whose audio came first (every
// RTMP start) never shows the hub as live with the audio alone: a watcher
// that spins on Live and reads TrackConfigs the instant it is true sees both
// tracks, on each of 300 fresh hubs. On one CPU it can pass by luck; it
// never fails by luck. It yields between polls, so that there it does not
// hold the only CPU.
func TestPipelineStartNeverLiveOnAudioAlone(t *testing.T) {
	release := audioFirst(46, 0)
	steps := make([]step, 0, len(release))
	for _, f := range release {
		steps = append(steps, step{f: ingest.Frame{Frame: f, Arrival: time.Now()}})
	}
	for n := range 300 {
		h := hub.New(hub.Options{})
		r := newFakeReader(avLayout, ingest.Spec{Live: true}, steps, true)
		var (
			wg    sync.WaitGroup
			first []media.Kind
		)
		stop := make(chan struct{})
		wg.Go(func() {
			for !h.Live() {
				select {
				case <-stop:
					// The run is over. A hub that is live by now is read
					// below; one that is not never went live.
					if !h.Live() {
						return
					}
				default:
					runtime.Gosched()
				}
			}
			first = kindsOf(h)
		})
		err := New(h, Options{
			Inputs: []string{"fake://0"}, Layout: avLayout, EndOnEOF: true, Parse: noParse,
			Open: func(context.Context, string) (ingest.Reader, error) { return r, nil },
		}).Run(context.Background())
		require.NoError(t, err)
		require.True(t, h.Live(), "hub %d went live", n)
		close(stop)
		wg.Wait()
		require.Equal(t, avLayout, first, "hub %d: the tracks a DESCRIBE reads the instant the hub is live", n)
	}
}

// A step into the hub is bounded once the hub is live. The hub's lock is
// held for a whole step and every subscriber is offered every frame of it,
// so a long release written as one step keeps Live, Subscribe and the other
// writers of a hub with many subscribers waiting. A hub that is not live
// yet takes its first release whole, whatever its length (that step is what
// keeps it from being live on the audio alone); a live one takes at most
// writeRun frames a step.
func TestWriterBoundsAStepIntoALiveHub(t *testing.T) {
	const n = 4*writeRun + 10
	release := func(epoch uint32, from int) []media.Frame {
		out := make([]media.Frame, 0, n)
		for i := range n {
			dts := int64((from + i) * vDur)
			out = append(out, media.Frame{Track: 0, Epoch: epoch, Config: videoCfg, DTS: dts, PTS: dts, Key: i == 0, Data: [][]byte{{1}}})
		}
		return out
	}
	h := hub.New(hub.Options{})
	sub := h.Subscribe("t", 1<<12)
	now := time.Unix(1000, 0)
	var inHub []int // the frames in the hub each time the writer reads the time: before each frame
	w := &writer{
		h:    h,
		pace: true,
		now: func() time.Time {
			inHub = append(inHub, len(sub.C()))
			return now
		},
		sleep: func(context.Context, time.Duration) error {
			t.Error("every frame is due: the writer must not sleep")
			return nil
		},
		anchored: 1,
		anchors:  map[uint32]media.Anchor{1: {Epoch: 1, Start: 0, Wall: now.Add(-time.Hour)}},
	}

	// The hub is not live: its first release is one step.
	require.NoError(t, w.write(context.Background(), release(1, 0)))
	require.Len(t, inHub, n)
	for i, got := range inHub {
		require.Zero(t, got, "before frame %d of the first release, nothing of it is in the hub", i)
	}
	require.True(t, h.Live())
	require.Len(t, sub.C(), n)

	// The hub is live: the next release goes in steps of writeRun frames.
	inHub = nil
	require.NoError(t, w.write(context.Background(), release(1, n)))
	require.Len(t, inHub, n)
	for i, got := range inHub {
		require.Equal(t, n+i/writeRun*writeRun, got, "before frame %d of the second release", i)
	}
	ds := drain(sub)
	require.Len(t, ds, 2*n, "every frame, once")
	for i, d := range ds {
		require.Equal(t, int64(i*vDur), d.Frame.DTS, "in order")
	}
}
