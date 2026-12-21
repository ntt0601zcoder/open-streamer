package hub

import (
	"math"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/meter"
)

var statsT0 = time.Date(2026, 12, 15, 12, 0, 0, 0, time.UTC)

// trackOf returns the TrackConfig of track id.
func trackOf(t *testing.T, cs []TrackConfig, id int) TrackConfig {
	t.Helper()
	for _, c := range cs {
		if c.Track == id {
			return c
		}
	}
	require.FailNow(t, "no such track", "track %d", id)
	return TrackConfig{}
}

func TestTrackCountsBytesAndFrames(t *testing.T) {
	h := New(Options{})
	for i := range 10 {
		f := vid(0, int64(i)*vDur, i == 0)
		f.Data = [][]byte{make([]byte, 500), make([]byte, 500)}
		h.Write(f)
	}
	for i := range 5 {
		f := aud(1, int64(i)*aDur)
		f.Data = [][]byte{make([]byte, 100)}
		h.Write(f)
	}
	cs := h.TrackConfigs()
	require.Len(t, cs, 2)
	v, a := trackOf(t, cs, 0), trackOf(t, cs, 1)
	assert.Equal(t, uint64(10000), v.Bytes)
	assert.Equal(t, uint64(10), v.Frames)
	assert.Equal(t, uint64(500), a.Bytes)
	assert.Equal(t, uint64(5), a.Frames)
	assert.Zero(t, v.BitrateKbps, "no rate before two samples")
	assert.Zero(t, v.FPS)
	_, ok := h.Speed()
	assert.False(t, ok, "no speed before two samples")
}

func TestSampleRates(t *testing.T) {
	h := New(Options{})
	h.Sample(statsT0)
	// The stream starts at a DTS of 10 s, so the span counts from the first
	// DTS written, not from zero.
	const base = 10 * 90000
	for i := range 25 {
		f := vid(0, base+int64(i)*3600, i == 0)
		f.Data = [][]byte{make([]byte, 1000)}
		h.Write(f)
	}
	h.Sample(statsT0.Add(time.Second))
	v := trackOf(t, h.TrackConfigs(), 0)
	assert.InDelta(t, 200, v.BitrateKbps, 1e-9)
	assert.InDelta(t, 25, v.FPS, 1e-9)
	// The speed's total is the media span written: 25 frames span 24 steps
	// of 3600 ticks, 0.96 media seconds in one wall second.
	sp, ok := h.Speed()
	require.True(t, ok)
	assert.InDelta(t, 0.96, sp, 1e-9)

	// A second at the same pace: the rates hold, the span grows by 25 steps.
	for i := 25; i < 50; i++ {
		f := vid(0, base+int64(i)*3600, false)
		f.Data = [][]byte{make([]byte, 1000)}
		h.Write(f)
	}
	h.Sample(statsT0.Add(2 * time.Second))
	v = trackOf(t, h.TrackConfigs(), 0)
	assert.InDelta(t, 200, v.BitrateKbps, 1e-9)
	assert.InDelta(t, 25, v.FPS, 1e-9)
	sp, ok = h.Speed()
	require.True(t, ok)
	assert.InDelta(t, 0.96+(1-expTau(time.Second))*(1.0-0.96), sp, 1e-9)
}

// expTau is exp(-d/Tau) of the meter.
func expTau(d time.Duration) float64 { return math.Exp(-float64(d) / float64(meter.Tau)) }

func TestSampleAfterCloseNoop(t *testing.T) {
	h := New(Options{})
	h.Sample(statsT0)
	h.Write(vid(0, 0, true))
	h.Close()
	h.Sample(statsT0.Add(time.Second))
	assert.Nil(t, h.TrackConfigs())
	_, ok := h.Speed()
	assert.False(t, ok, "a closed hub's speed was never sampled twice")
}

func TestCountsFrameWithoutConfig(t *testing.T) {
	h := New(Options{})
	h.Write(media.Frame{Track: 0, DTS: 0, PTS: 0, Data: [][]byte{make([]byte, 300)}})
	assert.Empty(t, h.TrackConfigs(), "a track without a config is not listed")
	f := vid(0, vDur, true)
	f.Data = [][]byte{make([]byte, 700)}
	h.Write(f)
	v := trackOf(t, h.TrackConfigs(), 0)
	assert.Equal(t, uint64(1000), v.Bytes, "the frame without a config counted")
	assert.Equal(t, uint64(2), v.Frames)
}

func TestSampleSeedsNewTrack(t *testing.T) {
	h := New(Options{})
	h.Sample(statsT0)
	h.Sample(statsT0.Add(time.Second))
	for i := range 10 {
		f := aud(1, int64(i)*aDur)
		f.Data = [][]byte{make([]byte, 100)}
		h.Write(f)
	}
	h.Sample(statsT0.Add(2 * time.Second))
	a := trackOf(t, h.TrackConfigs(), 1)
	assert.InDelta(t, 8, a.BitrateKbps, 1e-9, "a track born between samples is measured from the last one")
	assert.InDelta(t, 10, a.FPS, 1e-9)
}
