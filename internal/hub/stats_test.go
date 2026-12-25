package hub

import (
	"bytes"
	"errors"
	"io"
	"math"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/meter"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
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

// A closed hub lists no track, and shows no speed beside them.
func TestSpeedAfterClose(t *testing.T) {
	h := New(Options{})
	h.Sample(statsT0)
	h.Write(vid(0, 0, true))
	h.Write(vid(0, vDur, false))
	h.Sample(statsT0.Add(time.Second))
	_, ok := h.Speed()
	require.True(t, ok)
	h.Close()
	_, ok = h.Speed()
	assert.False(t, ok)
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

// clipConfigs returns the video and the audio config of h264_aac.ts.
func clipConfigs(t *testing.T) (video, audio *media.TrackConfig) {
	t.Helper()
	data, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(data))
	require.NoError(t, err)
	for video == nil || audio == nil {
		f, err := d.Read()
		require.False(t, errors.Is(err, io.EOF), "a track of the clip has no config")
		require.NoError(t, err)
		switch f.Kind() {
		case media.KindVideo:
			video = f.Config
		case media.KindAudio:
			audio = f.Config
		}
	}
	return video, audio
}

func TestTrackCodecsCached(t *testing.T) {
	video, audio := clipConfigs(t)
	h := New(Options{})
	var parsed []*media.TrackConfig
	h.codecString = func(c *media.TrackConfig) (string, error) {
		parsed = append(parsed, c)
		return media.CodecString(c)
	}
	dts := int64(0)
	write := func(v, a *media.TrackConfig) {
		h.Write(media.Frame{Track: 0, Config: v, PTS: dts, DTS: dts, Key: true})
		h.Write(media.Frame{Track: 1, Config: a, PTS: dts, DTS: dts, Key: true})
		dts += vDur
	}
	check := func(v, a string) {
		t.Helper()
		cs := h.TrackConfigs()
		require.Len(t, cs, 2)
		assert.Equal(t, v, cs[0].Codecs)
		assert.Equal(t, a, cs[1].Codecs)
	}

	write(video, audio)
	assert.Empty(t, parsed, "a write parses nothing")
	check("avc1.4D400D", "mp4a.40.2")
	assert.ElementsMatch(t, []*media.TrackConfig{video, audio}, parsed)

	parsed = nil
	write(video, audio)
	check("avc1.4D400D", "mp4a.40.2")
	assert.Empty(t, parsed, "the same configs are parsed once")

	// A new config of one track is parsed; the other track's is not.
	he := &media.TrackConfig{Codec: media.CodecAAC, ASC: []byte{0x2b, 0x11, 0x88, 0x00}} // HE-AAC, object type 5
	write(video, he)
	assert.Empty(t, parsed, "a write parses nothing")
	check("avc1.4D400D", "mp4a.40.5")
	assert.Equal(t, []*media.TrackConfig{he}, parsed)

	// A config without a string has none, and is tried once.
	parsed = nil
	bad := &media.TrackConfig{Codec: media.CodecH264}
	write(bad, he)
	check("", "mp4a.40.5")
	check("", "mp4a.40.5")
	assert.Equal(t, []*media.TrackConfig{bad}, parsed)
}
