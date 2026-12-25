package live

import (
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
)

// sinkCall is one call a recordingSink got.
type sinkCall struct {
	seg SegmentInfo
	ep  EpochInfo
	// last is the newest segment of the packager's window when the call was
	// made, when the sink has a packager to look at.
	last    SegmentInfo
	hasLast bool
}

// recordingSink records every call. The packager calls it on its writer's
// goroutine only; the tests read calls after the writer is done.
type recordingSink struct {
	p     *Packager // when set, each call also records p's newest window segment
	calls []sinkCall
}

func (r *recordingSink) Segment(seg SegmentInfo, ep EpochInfo) {
	c := sinkCall{seg: seg, ep: ep}
	if r.p != nil {
		// The sink runs with the writer lock held but not the store's, so a
		// snapshot is possible here.
		if s := r.p.Snapshot(); len(s.Segments) > 0 {
			c.last, c.hasLast = s.Segments[len(s.Segments)-1], true
		}
	}
	r.calls = append(r.calls, c)
}

func (r *recordingSink) seqs() []uint64 {
	out := make([]uint64, 0, len(r.calls))
	for _, c := range r.calls {
		out = append(out, c.seg.Seq)
	}
	return out
}

// segHead is the part of a segment the sink tests compare.
type segHead struct {
	Seq                   uint64
	Epoch                 uint32
	Start, Duration       int64
	Discontinuity, Forced bool
}

func headOf(s SegmentInfo) segHead {
	return segHead{s.Seq, s.Epoch, s.Start, s.Duration, s.Discontinuity, s.Forced}
}

// sameSlice reports whether a and b are the same slice: same first element
// and length.
func sameSlice(a, b []byte) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

func TestSinkGetsEverySegment(t *testing.T) {
	ref, _ := packClip(t, "h264_aac.ts", Options{Window: 100, Now: farFuture})
	want := ref.Snapshot().Segments
	require.GreaterOrEqual(t, len(want), 3)

	h, sub, _ := clip(t, "h264_aac.ts")
	rec := &recordingSink{}
	p := NewPackager(h, Options{Window: 1, Now: farFuture, Sink: rec})
	rec.p = p
	p.Run(t.Context(), sub)

	require.Len(t, rec.calls, len(want), "the sink also saw the segments the window evicted")
	require.Len(t, p.Snapshot().Segments, 1)
	for i, c := range rec.calls {
		assert.Equal(t, headOf(want[i]), headOf(c.seg), "segment %d", i)
		assert.EqualValues(t, i, c.seg.Seq, "from Seq 0 with no hole")
		assert.Nil(t, c.seg.GapMap)
		require.True(t, c.hasLast)
		assert.Equal(t, headOf(c.seg), headOf(c.last), "the segment is in the window when the sink gets it")
		require.Len(t, c.last.Parts, len(c.seg.Parts))
		require.NotEmpty(t, c.seg.Parts)
		for j, part := range c.seg.Parts {
			assert.True(t, sameSlice(part.Data, c.last.Parts[j].Data), "segment %d part %d: the store's Data", i, j)
			et, ok := c.ep.Track(part.Track)
			require.True(t, ok, "segment %d part %d: its epoch track", i, j)
			assert.NotNil(t, et.Init)
		}
		assert.Equal(t, c.seg.Epoch, c.ep.Epoch)
	}

	// The inits the sink got are the ones served.
	srv := serve(p)
	for _, c := range rec.calls {
		for _, part := range c.seg.Parts {
			et, _ := c.ep.Track(part.Track)
			code, body := get(t, srv, fmt.Sprintf("/live/s/cmaf/init-%d-%d.mp4", part.Track, c.ep.Epoch))
			require.Equal(t, http.StatusOK, code)
			assert.Equal(t, body, et.Init)
		}
	}
}

func TestSinkInOptions(t *testing.T) {
	cfg := h264Config(t)
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	rec := &recordingSink{}
	p := NewPackager(h, Options{Now: farFuture, Sink: rec})
	handleAll(p, synth(cfg, 1, 0, 120))
	require.NotEmpty(t, rec.calls)
	assert.Zero(t, rec.calls[0].seg.Seq)
	assert.Equal(t, []uint64{0, 1}, rec.seqs())
}

func TestSinkSetMidStream(t *testing.T) {
	cfg := h264Config(t)
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	p := NewPackager(h, Options{Now: farFuture})
	// A keyframe every 50 frames: 200 frames close segments 0 to 2.
	handleAll(p, synth(cfg, 1, 0, 200))
	require.Len(t, p.Snapshot().Segments, 3)

	rec := &recordingSink{}
	p.SetSink(rec)
	handleAll(p, synth(cfg, 1, 200*3600, 100))
	assert.Equal(t, []uint64{3, 4}, rec.seqs())

	p.SetSink(nil)
	handleAll(p, synth(cfg, 1, 300*3600, 100))
	p.Flush()
	assert.Equal(t, []uint64{3, 4}, rec.seqs(), "no call after SetSink(nil)")
	assert.Len(t, p.Snapshot().Segments, 6)
}

func TestSinkEpochChange(t *testing.T) {
	cfg := h264Config(t)
	h := hub.New(hub.Options{})
	rec := &recordingSink{}
	p := NewPackager(h, Options{Window: 10, Now: farFuture, Sink: rec})
	a1 := media.Anchor{Epoch: 1, Start: 0, Wall: t0}
	a2 := media.Anchor{Epoch: 2, Start: 360000, Wall: t0.Add(14 * time.Second)}
	h.SetAnchor(a1)
	handleAll(p, synth(cfg, 1, 0, 100))
	h.SetAnchor(a2)
	handleAll(p, synth(cfg, 2, 360000, 100))
	p.Flush()

	snap := p.Snapshot()
	require.Len(t, rec.calls, len(snap.Segments))
	require.Len(t, snap.Epochs, 2)
	epochs := map[uint32]int{}
	for _, c := range rec.calls {
		epochs[c.seg.Epoch]++
		require.Equal(t, c.seg.Epoch, c.ep.Epoch, "segment %d", c.seg.Seq)
		want, ok := snap.Epoch(c.seg.Epoch)
		require.True(t, ok)
		assert.Equal(t, want.Wall, c.ep.Wall)
		assert.Equal(t, want.Anchor, c.ep.Anchor)
		assert.Equal(t, want.Start, c.ep.Start)
	}
	assert.Equal(t, map[uint32]int{1: 2, 2: 2}, epochs)
	assert.Equal(t, a1, rec.calls[0].ep.Anchor)
	assert.Equal(t, t0, rec.calls[0].ep.Wall)
	assert.Equal(t, a2, rec.calls[len(rec.calls)-1].ep.Anchor)
	assert.Equal(t, t0.Add(14*time.Second), rec.calls[len(rec.calls)-1].ep.Wall)
	assert.True(t, rec.calls[2].seg.Discontinuity, "the epoch change")
}

func TestSinkFlush(t *testing.T) {
	cfg := h264Config(t)
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	rec := &recordingSink{}
	p := NewPackager(h, Options{Now: farFuture, Sink: rec})
	handleAll(p, synth(cfg, 1, 0, 120))
	require.Equal(t, []uint64{0, 1}, rec.seqs())
	p.Flush()
	assert.Equal(t, []uint64{0, 1, 2}, rec.seqs(), "Flush hands the open segment")
	p.Flush()
	assert.Equal(t, []uint64{0, 1, 2}, rec.seqs(), "nothing open, nothing handed")
}

// discardSink counts calls and keeps nothing.
type discardSink struct{ n atomic.Uint64 }

func (d *discardSink) Segment(SegmentInfo, EpochInfo) { d.n.Add(1) }

func TestNoSinkUnchanged(t *testing.T) {
	h, sub, _ := clip(t, "h264_aac.ts")
	plain := NewPackager(h, Options{Window: 2, Now: farFuture})
	plain.Run(t.Context(), sub)

	h2, sub2, _ := clip(t, "h264_aac.ts")
	d := &discardSink{}
	sinked := NewPackager(h2, Options{Window: 2, Now: farFuture, Sink: d})
	sinked.Run(t.Context(), sub2)

	want := plain.Snapshot()
	require.NotEmpty(t, want.Segments)
	assert.Equal(t, want, sinked.Snapshot())
	assert.EqualValues(t, want.Segments[len(want.Segments)-1].Seq+1, d.n.Load())
	assert.Equal(t, plain.Errors(), sinked.Errors())
}

func TestTargetAndABR(t *testing.T) {
	p := NewPackager(nil, Options{})
	assert.EqualValues(t, defaultTarget, p.Target())
	assert.False(t, p.ABR())

	p = NewPackager(nil, Options{Target: 4 * media.ClockRate, ABR: true})
	assert.EqualValues(t, 4*media.ClockRate, p.Target())
	assert.True(t, p.ABR())
}

func TestSinkRace(t *testing.T) {
	cfg := h264Config(t)
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	p := NewPackager(h, Options{Now: farFuture})
	a, b := &discardSink{}, &discardSink{}

	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-done:
				return
			default:
			}
			switch i % 3 {
			case 0:
				p.SetSink(a)
			case 1:
				p.SetSink(b)
			default:
				p.SetSink(nil)
			}
		}
	})
	handleAll(p, synth(cfg, 1, 0, 500))
	close(done)
	wg.Wait()

	p.SetSink(a)
	before := a.n.Load()
	p.Flush()
	assert.Equal(t, before+1, a.n.Load(), "the sink set last gets the next segment")
	assert.LessOrEqual(t, a.n.Load()+b.n.Load(), uint64(10), "each segment goes to one sink at most")
}
