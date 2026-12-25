package live

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// retentionSeg is a 2 s segment of track 0 with TS, ABR variant and CMAF
// bytes that name it.
func retentionSeg(seq uint64, epoch uint32, disc bool) SegmentInfo {
	b := []byte{byte(seq)}
	return SegmentInfo{
		Seq: seq, Epoch: epoch, Discontinuity: disc, TSDiscontinuity: disc,
		Start: int64(seq) * 180000, Duration: 180000, End: int64(seq+1) * 180000,
		TS: b, TSSeq: seq, VariantTS: []VariantTS{{Track: 0, Data: b, Duration: 180000}},
		Parts: []CMAFPart{{Track: 0, N: seq, Data: b}},
	}
}

func retentionEpoch(epoch uint32) EpochInfo {
	return EpochInfo{Epoch: epoch, Tracks: []EpochTrack{{Track: 0, Init: []byte{0xe0, byte(epoch)}}}}
}

// TestStoreRetention: a segment that leaves the window is never listed
// again, but its bytes and its epoch's init are served until its eviction
// time plus its duration plus the longest window that held it (RFC 8216
// §6.2.2), and the eviction counters and media sequence move as before.
func TestStoreRetention(t *testing.T) {
	var s store
	now := t0
	// Window 2, 2 s segments: Seq 0 (epoch 1) is held by windows {0} and
	// {0, 1}, so its longest is 4 s; it leaves at the third add.
	s.add(retentionSeg(0, 1, false), retentionEpoch(1), 2, 0, now)
	now = now.Add(2 * time.Second)
	s.add(retentionSeg(1, 2, true), retentionEpoch(2), 2, 0, now)
	now = now.Add(2 * time.Second)
	evictedAt := now
	s.add(retentionSeg(2, 2, false), retentionEpoch(2), 2, 0, now)

	served := func(seq uint64, epoch uint32) bool {
		return s.segmentTS(seq) != nil && s.variantTS(0, seq) != nil && s.part(0, seq) != nil && s.init(0, epoch) != nil
	}
	snap := s.snapshot()
	require.Len(t, snap.Segments, 2)
	assert.EqualValues(t, 1, snap.Segments[0].Seq, "media sequence")
	assert.False(t, slices.ContainsFunc(snap.Segments, func(g SegmentInfo) bool { return g.Seq == 0 }), "never listed")
	assert.False(t, slices.ContainsFunc(snap.Epochs, func(e EpochInfo) bool { return e.Epoch == 1 }), "no period for epoch 1")
	assert.True(t, served(0, 1), "evicted but served")
	assert.Equal(t, []byte{0}, s.segmentTS(0))
	assert.Equal(t, []byte{0xe0, 1}, s.init(0, 1))
	assert.Zero(t, snap.EvictedDiscontinuities)
	assert.Zero(t, snap.EvictedTSDiscontinuities)

	until := evictedAt.Add(2*time.Second + 4*time.Second)
	// Seq 1 (discontinuous) leaves just before Seq 0's grace ends.
	s.add(retentionSeg(3, 2, false), retentionEpoch(2), 2, 0, until.Add(-time.Nanosecond))
	assert.True(t, served(0, 1), "served just before until")
	assert.True(t, served(1, 2))
	snap = s.snapshot()
	assert.EqualValues(t, 2, snap.Segments[0].Seq, "media sequence")
	assert.EqualValues(t, 1, snap.EvictedDiscontinuities, "counted once, at eviction")
	assert.EqualValues(t, 1, snap.EvictedTSDiscontinuities)

	s.add(retentionSeg(4, 2, false), retentionEpoch(2), 2, 0, until)
	assert.Nil(t, s.segmentTS(0), "gone at until")
	assert.Nil(t, s.variantTS(0, 0))
	assert.Nil(t, s.part(0, 0))
	assert.Nil(t, s.init(0, 1), "no past segment needs epoch 1's init")
	assert.True(t, served(1, 2), "Seq 1's own grace runs on")
	snap = s.snapshot()
	assert.EqualValues(t, 3, snap.Segments[0].Seq, "media sequence")
	assert.EqualValues(t, 1, snap.EvictedDiscontinuities, "unchanged by the purge")
	assert.EqualValues(t, 1, snap.EvictedTSDiscontinuities)
	assert.Len(t, s.past, 2, "Seq 1 and Seq 2")
}

// TestStoreRetentionLongest: the grace uses the longest window that held
// the segment, not the window at eviction.
func TestStoreRetentionLongest(t *testing.T) {
	var s store
	long := func(seq uint64, d int64) SegmentInfo {
		g := retentionSeg(seq, 1, false)
		g.Duration = d
		return g
	}
	// Window 2: {0 (2 s), 1 (8 s)} is 10 s; Seq 0 leaves at the next add.
	s.add(long(0, 180000), retentionEpoch(1), 2, 0, t0)
	s.add(long(1, 720000), retentionEpoch(1), 2, 0, t0)
	s.add(long(2, 180000), retentionEpoch(1), 2, 0, t0)
	require.Len(t, s.past, 1)
	assert.Equal(t, t0.Add(2*time.Second+10*time.Second), s.past[0].until)
	// Seq 1 was held by {0, 1} (10 s) and {1, 2} (10 s).
	s.add(long(3, 180000), retentionEpoch(1), 2, 0, t0)
	require.Len(t, s.past, 2)
	assert.Equal(t, t0.Add(8*time.Second+10*time.Second), s.past[1].until)
}

// TestHTTPRetention: an evicted segment answers 200 while no playlist lists
// it, and 404 once its grace is over.
func TestHTTPRetention(t *testing.T) {
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Start: 0, Wall: t0})
	h.SetAnchor(media.Anchor{Epoch: 2, Start: 360000, Wall: t0.Add(4 * time.Second)})
	h.SetAnchor(media.Anchor{Epoch: 3, Start: 720000, Wall: t0.Add(8 * time.Second)})
	clk := &fakeNow{t: farFuture()}
	p := NewPackager(h, Options{Window: 2, Now: clk.Now})
	srv := serve(p)
	handleAll(p, synthAV(t, 1, 0))
	handleAll(p, synthAV(t, 2, 360000))
	require.EqualValues(t, 1, p.Snapshot().Segments[0].Seq, "Seq 0 has left the window")

	code, body := get(t, srv, "/live/s/hls/index.m3u8")
	require.Equal(t, http.StatusOK, code)
	pl, err := hls.ParseMedia(body)
	require.NoError(t, err)
	for _, sg := range pl.Segments {
		assert.NotEqual(t, "0.ts", sg.URI, "not listed")
	}
	evicted := []string{"/live/s/hls/0.ts", "/live/s/cmaf/0-0.m4s", "/live/s/cmaf/1-0.m4s", "/live/s/cmaf/init-0-1.mp4"}
	for _, path := range evicted {
		code, _ := get(t, srv, path)
		assert.Equal(t, http.StatusOK, code, "in its grace: %s", path)
	}

	// An hour on, epoch 3 evicts Seq 1 and 2: Seq 0's grace is over, but
	// Seq 1 (epoch 1) still needs init-0-1.
	clk.Set(clk.Now().Add(time.Hour))
	handleAll(p, synthAV(t, 3, 720000))
	for _, path := range evicted[:3] {
		code, _ := get(t, srv, path)
		assert.Equal(t, http.StatusNotFound, code, "after its grace: %s", path)
	}
	code, _ = get(t, srv, "/live/s/hls/1.ts")
	assert.Equal(t, http.StatusOK, code, "Seq 1 is in its grace")
	code, _ = get(t, srv, "/live/s/cmaf/init-0-1.mp4")
	assert.Equal(t, http.StatusOK, code, "Seq 1 needs epoch 1's init")

	// Another hour on, the flush evicts Seq 3: nothing of epoch 1 is left.
	clk.Set(clk.Now().Add(time.Hour))
	p.Flush()
	for _, path := range []string{"/live/s/hls/1.ts", "/live/s/cmaf/init-0-1.mp4", "/live/s/cmaf/init-1-1.mp4"} {
		code, _ := get(t, srv, path)
		assert.Equal(t, http.StatusNotFound, code, "after its grace: %s", path)
	}
	code, _ = get(t, srv, "/live/s/hls/3.ts")
	assert.Equal(t, http.StatusOK, code, "Seq 3 is in its grace")
}

// TestStoreRetentionFast: media arriving far faster than the clock (a file
// read with pace=0) keeps past within twice the oldest segment's grace of
// media, and no init is retained that nothing in the window or past needs.
func TestStoreRetentionFast(t *testing.T) {
	const window = 6
	var s store
	now := t0
	maxPast := 0
	for seq := range uint64(2000) {
		epoch := uint32(seq/10) + 1 // a new epoch every 10 segments
		seg := retentionSeg(seq, epoch, seq > 0 && seq%10 == 0)
		if seq%10 == 5 {
			seg.Parts = nil // a gap: its GapMap references track 0's latest init
		}
		s.add(seg, retentionEpoch(epoch), window, 0, now)
		now = now.Add(2 * time.Second / 300) // 300 times real time
		maxPast = max(maxPast, len(s.past))

		var total int64
		for _, p := range s.past {
			total += p.seg.Duration
		}
		if len(s.past) > 0 {
			require.LessOrEqual(t, total, 2*s.past[0].grace, "after Seq %d: past holds more than twice its oldest grace", seq)
		}
		for _, r := range s.retained {
			needed := slices.ContainsFunc(s.segs, func(g SegmentInfo) bool { return gapNeeds(g, r) }) ||
				slices.ContainsFunc(s.past, func(p pastSegment) bool { return gapNeeds(p.seg, r) || partNeeds(p.seg, r) })
			require.True(t, needed, "after Seq %d: init %d-%d retained for nothing", seq, r.track, r.epoch)
		}
	}
	// Grace: 2 s + 12 s (the window), so two graces are 28 s: 14 segments.
	assert.LessOrEqual(t, maxPast, 14, "past segments at 300x")
	assert.Positive(t, maxPast)
	assert.NotNil(t, s.segmentTS(2000-window-1), "the latest evicted segment is served")
	assert.LessOrEqual(t, len(s.retained), 3, "retained inits")
}
