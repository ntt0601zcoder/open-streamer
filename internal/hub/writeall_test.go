package hub

import (
	"runtime"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// audioFirst is a release whose audio arrived before its keyframe: n audio
// frames on track 1, then a keyframe and two more frames on track 0. Every
// RTMP start has this shape.
func audioFirst(n int) []media.Frame {
	out := make([]media.Frame, 0, n+3)
	for i := range n {
		out = append(out, aud(1, int64(2*vDur+i*aDur)))
	}
	for i := range 3 {
		out = append(out, vid(0, int64(i*vDur), i == 0))
	}
	return out
}

// kinds lists the kinds of the hub's track configs, in track order.
func kinds(h *Hub) []media.Kind {
	cfgs := h.TrackConfigs()
	out := make([]media.Kind, 0, len(cfgs))
	for _, tc := range cfgs {
		out = append(out, tc.Kind)
	}
	return out
}

var videoAudio = []media.Kind{media.KindVideo, media.KindAudio}

// received empties a subscriber's queue.
func received(s *Sub) []Delivery {
	var out []Delivery
	for {
		select {
		case d, ok := <-s.C():
			if !ok {
				return out
			}
			out = append(out, d)
		default:
			return out
		}
	}
}

// WriteAll is Write for each frame in order: subscribers, a slow one with
// its losses included, the cache a late subscriber gets, the counters, the
// track configs and the stream time are those of a hub written one frame at
// a time, however the frames are cut into calls.
func TestHubWriteAllIsWriteInOrder(t *testing.T) {
	var frames []media.Frame
	frames = append(frames, audioFirst(46)...)
	for i := 3; i < 120; i++ {
		frames = append(frames, vid(0, int64(i*vDur), i%25 == 0), aud(1, int64(2*vDur+(43+i)*aDur)))
	}
	for _, cut := range []int{1, 7, 49, len(frames)} {
		one, all := New(Options{}), New(Options{})
		type subs struct{ fast, slow *Sub }
		open := func(h *Hub) subs { return subs{h.Subscribe("fast", 1<<12), h.Subscribe("slow", 8)} }
		so, sa := open(one), open(all)
		for _, f := range frames {
			one.Write(f)
		}
		for i := 0; i < len(frames); i += cut {
			all.WriteAll(frames[i:min(i+cut, len(frames))])
		}
		assert.Equal(t, received(so.fast), received(sa.fast), "cut %d: fast subscriber", cut)
		assert.Equal(t, received(so.slow), received(sa.slow), "cut %d: slow subscriber", cut)
		assert.Equal(t, one.Stats(), all.Stats(), "cut %d", cut)
		assert.Equal(t, one.TrackConfigs(), all.TrackConfigs(), "cut %d", cut)
		assert.Equal(t, one.Live(), all.Live(), "cut %d", cut)
		lo, la := one.SubscribeCached("late", 0), all.SubscribeCached("late", 0)
		cached := received(lo)
		require.NotEmpty(t, cached)
		assert.Equal(t, cached, received(la), "cut %d: the cache", cut)
	}
}

// A release reaches the hub as one step: a reader woken by its first frame,
// an audio frame, finds the hub live with both tracks, because Live waits
// for the whole call. An empty call changes nothing.
//
// This is a watcher: it cannot fail on a hub that is right, and it can pass
// on one that is wrong. A WriteAll that wrote one frame at a time fails it
// only when the reader runs between two of them (2 runs of 3 on 8 cores; on
// one CPU the reader runs after the writer, so never). Nothing can be made
// to run inside WriteAll, so the hub's one step has no deterministic test:
// the writer's use of it has one (TestWriterReleaseReachesTheHubWhole).
func TestHubWriteAllIsOneStep(t *testing.T) {
	h := New(Options{})
	sub := h.Subscribe("t", 1<<10)
	h.WriteAll(nil)
	assert.False(t, h.Live())
	requireEmpty(t, sub)

	var (
		wg   sync.WaitGroup
		live bool
		got  []media.Kind
	)
	wg.Go(func() {
		d := <-sub.C()
		if d.Frame.Kind() != media.KindAudio {
			return
		}
		live, got = h.Live(), kinds(h)
	})
	h.WriteAll(audioFirst(46))
	wg.Wait()
	assert.True(t, live)
	assert.Equal(t, videoAudio, got)
}

// On 300 fresh hubs, a watcher that polls Live and reads TrackConfigs the
// instant it is true never sees the audio alone. Written one frame at a
// time, the same release shows it: that is the state WriteAll removes (the
// counterpart is logged, not asserted, since nothing makes the watcher run
// inside so short a window).
//
// A watcher too: it never fails by luck, and on one CPU it passes whatever
// the hub does. It yields between polls, so that there it costs no more
// than the writes: a watcher that spun kept the only CPU from the writer
// for a scheduler slice per hub.
func TestHubWriteAllNeverLiveOnAudioAlone(t *testing.T) {
	release := audioFirst(46)
	watch := func(write func(h *Hub)) (audioOnly int) {
		for range 300 {
			h := New(Options{})
			var (
				wg    sync.WaitGroup
				first []media.Kind
			)
			started := make(chan struct{})
			wg.Go(func() {
				close(started)
				for !h.Live() {
					runtime.Gosched()
				}
				first = kinds(h)
			})
			<-started
			write(h)
			wg.Wait()
			if len(first) == 1 && first[0] == media.KindAudio {
				audioOnly++
			}
		}
		return audioOnly
	}
	assert.Zero(t, watch(func(h *Hub) { h.WriteAll(release) }), "hubs seen live on the audio alone")
	n := watch(func(h *Hub) {
		for _, f := range release {
			h.Write(f)
		}
	})
	t.Logf("written one frame at a time: %d of 300 hubs seen live on the audio alone", n)
}

func TestHubWriteAllNeverBlocks(t *testing.T) {
	const n = 100_000
	h := New(Options{})
	h.Subscribe("stuck", 0)
	h.Subscribe("reader", 1)
	frames := make([]media.Frame, 0, n)
	for i := range n {
		frames = append(frames, vid(0, int64(i)*vDur, i%50 == 0))
	}
	h.WriteAll(frames)
	assert.Equal(t, []SubStats{
		{Name: "stuck", Delivered: 1024, Dropped: n - 1024},
		{Name: "reader", Delivered: 1, Dropped: n - 1},
	}, h.Stats())
}

func TestHubWriteAllAfterClose(t *testing.T) {
	h := New(Options{})
	h.Close()
	h.WriteAll(audioFirst(4))
	assert.False(t, h.Live())
	assert.Empty(t, h.TrackConfigs())
	assert.Empty(t, received(h.Subscribe("late", 0)))
}
