package conform

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"slices"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

// av1Clip returns n 25 fps frames of the AV1 fixture on track, looped from
// time 0: a key every 25 frames.
func av1Clip(t *testing.T, track, n int) []media.Frame {
	t.Helper()
	var out []media.Frame
	for len(out) < n {
		out = append(out, fmp4test.AV1Frames(t, "../../testdata/fixtures/av1_320.obu", track, int64(len(out))*videoFrameTicks)...)
	}
	out = out[:n]
	for i := range out {
		out[i].Epoch = 1
	}
	return out
}

// firstConfig returns the config of the first video track of a TS fixture.
func firstConfig(t *testing.T, name string) *media.TrackConfig {
	t.Helper()
	d, err := ts.NewDemuxer(bytes.NewReader(fixture(t, name)))
	require.NoError(t, err)
	for {
		f, err := d.Read()
		require.False(t, errors.Is(err, io.EOF), "no video in %s", name)
		require.NoError(t, err)
		if f.Kind() == media.KindVideo && f.Config != nil {
			return f.Config
		}
	}
}

// threeCodecs packages 6 s of an H.264, an H.265 and an AV1 rendition, and
// AAC, as one ABR presentation with a segment every 2 s.
func threeCodecs(t *testing.T) *live.Packager {
	t.Helper()
	const n = 150
	aac, err := media.NewAACConfig([]byte{0x11, 0x90})
	require.NoError(t, err)
	video := func(track int, cfg *media.TrackConfig, key, delta []byte) []media.Frame {
		out := make([]media.Frame, 0, n)
		for i := range int64(n) {
			f := media.Frame{Track: track, Config: cfg, PTS: i * videoFrameTicks, DTS: i * videoFrameTicks, Key: i%50 == 0, Epoch: 1}
			f.Data = [][]byte{delta}
			if f.Key {
				f.Data = [][]byte{key}
			}
			out = append(out, f)
		}
		return out
	}
	frames := slices.Concat(
		video(0, firstConfig(t, "h264_aac.ts"), []byte{0x65, 0xaf}, []byte{0x41, 0xd0}),
		video(1, firstConfig(t, "h265_aac51.ts"), []byte{0x26, 0x01, 0xaf}, []byte{0x02, 0x01, 0xd0}),
		av1Clip(t, 2, n),
	)
	for at := int64(0); at < n*videoFrameTicks; at += 1920 {
		frames = append(frames, media.Frame{Track: 3, Config: aac, PTS: at, DTS: at, Key: true, Data: [][]byte{{0x21, 0x00}}, Epoch: 1})
	}
	slices.SortStableFunc(frames, func(a, b media.Frame) int { return cmp.Compare(a.DTS, b.DTS) })
	h := hub.New(hub.Options{})
	h.SetAnchor(media.Anchor{Epoch: 1, Wall: t0})
	p := live.NewPackager(h, live.Options{Window: 100, Now: farFuture, ABR: true, EncodedKeys: true})
	for _, f := range frames {
		p.Handle(hub.Delivery{Frame: f})
	}
	p.Flush()
	require.Zero(t, p.Errors())
	return p
}

// A CMAF master with an H.264, an H.265 and an AV1 variant reads clean, and
// an AV1 segment is held to segment-starts-on-key like the others.
func TestReadFMP4AV1(t *testing.T) {
	c, err := ReadHLS(context.Background(), serveLive(t, threeCodecs(t), nil)+"cmaf/master.m3u8", aligned())
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
	got := map[media.Codec]int{}
	for _, f := range c.Frames {
		got[f.Config.Codec]++
		if f.Config.Codec == media.CodecAV1 {
			assert.Equal(t, f.DTS, f.PTS)
			assert.False(t, f.RASL)
		}
	}
	assert.Equal(t, 150, got[media.CodecAV1])
	assert.Equal(t, 150, got[media.CodecH264])
	assert.Equal(t, 150, got[media.CodecH265])

	// The MPD's AV1 representation is read by the same code.
	c, err = ReadDASH(context.Background(), serveLive(t, threeCodecs(t), nil)+"cmaf/index.mpd", once())
	require.NoError(t, err)
	assert.Empty(t, c.Violations)

	clip := av1Clip(t, 0, 100)
	m := map[string][]byte{}
	addHLS(t, m, "good", [][]media.Frame{clip[:25], clip[25:50]}, false, nil)
	addHLS(t, m, "bad", [][]media.Frame{clip[:25], clip[28:50]}, false, nil)
	base := files(t, m)
	c, err = ReadHLS(context.Background(), base+"/good.m3u8", once())
	require.NoError(t, err)
	assert.Empty(t, c.Violations)
	c, err = ReadHLS(context.Background(), base+"/bad.m3u8", once())
	require.NoError(t, err)
	assert.Equal(t, []string{RuleSegmentKey}, rules(c.Violations))
}

// av1C is hostile input as every box is: a record without a sequence header
// OBU, and one that is not whole OBUs, are errors of the init; so is a
// sample that is not whole OBUs.
func TestParseAV1Errors(t *testing.T) {
	clip := av1Clip(t, 0, 25)
	good, err := fmp4.Init(clip[0].Config)
	require.NoError(t, err)
	in, err := parseInit(good)
	require.NoError(t, err)
	assert.Equal(t, clip[0].Config.SeqHeader, in.cfg.SeqHeader)

	for name, obus := range map[string][]byte{
		"none":   nil,
		"broken": {0x0a, 0x7f, 0x00},
		"other":  {0x12, 0x00}, // a temporal delimiter
	} {
		f, err := mp4.DecodeFile(bytes.NewReader(good))
		require.NoError(t, err)
		f.Init.Moov.Trak.Mdia.Minf.Stbl.Stsd.Av01.Av1C.ConfigOBUs = obus
		var buf bytes.Buffer
		require.NoError(t, f.Init.Encode(&buf))
		_, err = parseInit(buf.Bytes())
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "conform: init: av1", name)
	}

	bad := slices.Clone(clip)
	bad[3].Data = [][]byte{{0x32, 0x7f, 0x00}} // a frame OBU cut short
	seg, _, err := fmp4.Segment(bad, clip[0].Config, 1)
	require.NoError(t, err)
	_, err = parseSegment(seg, in)
	require.ErrorContains(t, err, "sample 3")
}

// A key sample's sequence header is the config's own: it lives in the
// Config alone. Another one is a config change that nothing signals, so it
// stays in the data, where no-param-sets-in-data finds it. A sample marked
// sync whose frame is no key frame is no key.
func TestReadAV1Sample(t *testing.T) {
	clip := av1Clip(t, 0, 25)
	cfg := clip[0].Config
	in := fmp4Init{cfg: cfg, timescale: media.ClockRate}
	key := mp4.FullSample{Sample: mp4.Sample{Flags: mp4.SyncSampleFlags}}
	key.Data = slices.Concat(append([][]byte{cfg.SeqHeader}, clip[0].Data...)...)

	f, err := sampleFrame(key, in, true)
	require.NoError(t, err)
	assert.True(t, f.Key)
	assert.Equal(t, clip[0].Data, f.Data)

	other := *cfg
	other.SeqHeader = append(slices.Clone(cfg.SeqHeader), 0)
	f, err = sampleFrame(key, fmp4Init{cfg: &other, timescale: media.ClockRate}, true)
	require.NoError(t, err)
	obus, err := av1.Split(f.Data[0])
	require.NoError(t, err)
	assert.Equal(t, av1.OBUSequenceHeader, obus[0].Type)
	assert.Contains(t, rules(CheckFrames([]media.Frame{f}, FrameOptions{})), RuleParamSets)

	delta := mp4.FullSample{Sample: mp4.Sample{Flags: mp4.SyncSampleFlags}, Data: slices.Concat(clip[1].Data...)}
	f, err = sampleFrame(delta, in, true)
	require.NoError(t, err)
	assert.False(t, f.Key)
}
