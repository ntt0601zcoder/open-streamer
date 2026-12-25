package fmp4_test

import (
	"bytes"
	"testing"

	mp4av1 "github.com/Eyevinn/mp4ff/av1"
	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

// av1Frames returns the frames of av1_320.obu on track 0 from PTS 900000:
// two GOPs of 25 frames, keys at 0 and 25.
func av1Frames(t *testing.T) []media.Frame {
	t.Helper()
	frames := fmp4test.AV1Frames(t, fixturePath("av1_320.obu"), 0, 900000)
	require.Len(t, frames, 50)
	for i, f := range frames {
		require.Equal(t, i%25 == 0, f.Key, "frame %d", i)
	}
	return frames
}

// av1AAC returns n AAC frames of 48 kHz stereo on track from PTS start.
func av1AAC(t *testing.T, track int, start int64, n int) []media.Frame {
	t.Helper()
	cfg, err := media.NewAACConfig([]byte{0x11, 0x90})
	require.NoError(t, err)
	out := make([]media.Frame, n)
	for i := range out {
		ts := start + int64(i)*1920
		out[i] = media.Frame{Track: track, Config: cfg, PTS: ts, DTS: ts, Key: true, Data: [][]byte{{0x21, 0x00, byte(i)}}}
	}
	return out
}

func TestInitAV1(t *testing.T) {
	cfg := av1Frames(t)[0].Config
	b, err := fmp4.Init(cfg)
	require.NoError(t, err)
	trak := decode(t, b).Init.Moov.Trak
	assert.Equal(t, uint32(90000), trak.Mdia.Mdhd.Timescale)
	assert.Equal(t, "vide", trak.Mdia.Hdlr.HandlerType)
	assert.Equal(t, mp4.Fixed32(320<<16), trak.Tkhd.Width)
	assert.Equal(t, mp4.Fixed32(240<<16), trak.Tkhd.Height)
	entry := trak.Mdia.Minf.Stbl.Stsd.Av01
	require.NotNil(t, entry)
	assert.Equal(t, "av01", entry.Type())
	assert.Equal(t, uint16(320), entry.Width)
	assert.Equal(t, uint16(240), entry.Height)
	require.NotNil(t, entry.Av1C)

	rec, err := av1.ConfigRecord(cfg.SeqHeader)
	require.NoError(t, err)
	want, err := mp4av1.DecodeAV1CodecConfRec(rec)
	require.NoError(t, err)
	assert.Equal(t, want, entry.Av1C.CodecConfRec)
	assert.Equal(t, cfg.SeqHeader, entry.Av1C.ConfigOBUs)

	for name, bad := range map[string]*media.TrackConfig{
		"no sequence header": {Codec: media.CodecAV1, Width: 320, Height: 240},
		"zero width":         {Codec: media.CodecAV1, Width: 0, Height: 240, SeqHeader: cfg.SeqHeader},
		"too high":           {Codec: media.CodecAV1, Width: 320, Height: 65536, SeqHeader: cfg.SeqHeader},
		"not a header":       {Codec: media.CodecAV1, Width: 320, Height: 240, SeqHeader: []byte{0x12, 0x00}},
	} {
		_, err := fmp4.Init(bad)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "fmp4: init: ", name)
	}
}

// TestSegmentAV1SyncSampleHasSeqHeader (Review Focus 16): a sync sample
// starts with the sequence header OBU followed by the frame's OBUs; a
// non-sync sample is the frame's OBUs alone; no sample holds a temporal
// delimiter; every composition offset is 0.
func TestSegmentAV1SyncSampleHasSeqHeader(t *testing.T) {
	frames := av1Frames(t)
	cfg := frames[0].Config
	for _, run := range [][]media.Frame{frames[:25], frames[25:], frames[3:25]} {
		seg, tm, err := fmp4.Segment(run, cfg, 1)
		require.NoError(t, err)
		assert.Equal(t, uint64(run[0].DTS), tm.BaseTime)
		assert.Equal(t, uint64(run[0].PTS), tm.Earliest)
		assert.Equal(t, uint64(len(run))*fmp4test.AV1FrameTicks, tm.Duration)
		frag := decode(t, seg).Segments[0].Fragments[0]
		samples, err := frag.GetFullSamples(nil)
		require.NoError(t, err)
		require.Len(t, samples, len(run))
		for i, s := range samples {
			f := run[i]
			assert.Equal(t, f.Key, s.IsSync(), "sample %d", i)
			assert.Zero(t, s.CompositionTimeOffset, "sample %d", i)
			want := bytes.Join(f.Data, nil)
			if f.Key {
				want = append(bytes.Clone(cfg.SeqHeader), want...)
			}
			require.Equal(t, want, s.Data, "sample %d", i)
			obus, err := av1.Split(s.Data)
			require.NoError(t, err, "sample %d", i)
			for k, o := range obus {
				assert.NotEqual(t, av1.OBUTemporalDelimiter, o.Type, "sample %d obu %d", i, k)
				if k > 0 || !f.Key {
					assert.NotEqual(t, av1.OBUSequenceHeader, o.Type, "sample %d obu %d", i, k)
				}
			}
			if f.Key {
				assert.Equal(t, av1.OBUSequenceHeader, obus[0].Type, "sample %d", i)
			}
		}
	}

	// A frame whose PTS is past its DTS still gets no composition offset.
	odd := append([]media.Frame(nil), frames[:2]...)
	odd[1].PTS += 3600
	seg, _, err := fmp4.Segment(odd, cfg, 1)
	require.NoError(t, err)
	samples, err := decode(t, seg).Segments[0].Fragments[0].GetFullSamples(nil)
	require.NoError(t, err)
	assert.Zero(t, samples[1].CompositionTimeOffset)

	// A key frame needs the sequence header.
	bare := &media.TrackConfig{Codec: media.CodecAV1, Width: 320, Height: 240}
	_, _, err = fmp4.Segment(frames[:1], bare, 1)
	assert.EqualError(t, err, "fmp4: segment: av1 config lacks a sequence header")
	_, _, err = fmp4.Segment(frames[1:3], bare, 1)
	require.NoError(t, err, "frames that are not keys need none")
}

func TestDemuxAV1RoundTrip(t *testing.T) {
	video := av1Frames(t)
	audio := av1AAC(t, 1, 900000, 94)
	vcfg, acfg := video[0].Config, audio[0].Config
	vInit, err := fmp4.Init(vcfg)
	require.NoError(t, err)
	aInit, err := fmp4.Init(acfg)
	require.NoError(t, err)
	d, err := fmp4.NewDemuxerWithOptions(muxInit(t, vInit, aInit), nil, fmp4.DemuxOptions{AV1: true})
	require.NoError(t, err)
	require.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, d.Kinds())
	assert.Empty(t, d.Skipped())

	var got []media.Frame
	for k, run := range [][2]int{{0, 25}, {25, 50}} {
		seg, _, err := fmp4.Segment(video[run[0]:run[1]], vcfg, uint32(k+1))
		require.NoError(t, err)
		lo, hi := k*47, k*47+47
		aseg, _, err := fmp4.Segment(audio[lo:hi], acfg, uint32(k+1))
		require.NoError(t, err)
		out, err := d.Segment(append(seg, retrack(t, aseg)...))
		require.NoError(t, err)
		requireDTSOrder(t, out)
		got = append(got, out...)
	}
	sameFrames(t, video, byTrack(got, 0))
	sameFrames(t, audio, byTrack(got, 1))
	assert.Equal(t, fmp4.DemuxStats{}, d.Stats())

	// The same through a file reader.
	b := fmp4test.FragmentedFile(t, video, audio)
	f := open(t, b, fmp4.FileOptions{AV1: true})
	assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, f.Kinds())
	all, err := readAll(f)
	require.NoError(t, err)
	sameFrames(t, video, byTrack(all, 0))
	sameFrames(t, audio, byTrack(all, 1))
}

// av1Sample builds one AV1 sample of OBUs.
func av1Sample(obus ...[]byte) []byte { return bytes.Join(obus, nil) }

// TestDemuxAV1InBand: a sample's own sequence header and temporal
// delimiter never reach Data; a new sequence header changes the config; an
// init whose av1C holds no sequence header waits for one in band; a sample
// that is not whole OBUs is a decode error.
func TestDemuxAV1InBand(t *testing.T) {
	video := av1Frames(t)[:25]
	cfg := video[0].Config
	td := []byte{0x12, 0x00}
	other := bytes.Clone(cfg.SeqHeader)
	other[len(other)-1] ^= 0x01 // a byte past the fields the parser reads changes the OBU
	otherCfg, err := media.NewAV1Config(other)
	require.NoError(t, err)

	frag, err := mp4.CreateFragment(1, 1)
	require.NoError(t, err)
	add := func(f media.Frame, data []byte) {
		frag.AddFullSample(mp4.FullSample{
			Sample:     mp4.Sample{Flags: mp4.SyncSampleFlags, Dur: 3600, Size: uint32(len(data))},
			DecodeTime: uint64(f.DTS),
			Data:       data,
		})
	}
	add(video[0], av1Sample(append([][]byte{td, cfg.SeqHeader}, video[0].Data...)...))
	add(video[1], av1Sample(append([][]byte{td}, video[1].Data...)...))
	add(video[2], av1Sample(append([][]byte{other}, video[2].Data...)...))
	add(video[3], []byte{0x32, 0x09, 0x00}) // a size past the end
	add(video[4], av1Sample(td))            // nothing but a delimiter
	seg := encodeFrag(t, frag)

	for name, init := range map[string]func() []byte{
		"av1C with the header": func() []byte {
			b, err := fmp4.Init(cfg)
			require.NoError(t, err)
			return b
		},
		"av1C without it": func() []byte {
			b, err := fmp4.Init(cfg)
			require.NoError(t, err)
			in := decode(t, b).Init
			in.Moov.Trak.Mdia.Minf.Stbl.Stsd.Av01.Av1C.ConfigOBUs = nil
			return encodeInit(t, in)
		},
	} {
		d, err := fmp4.NewDemuxerWithOptions(init(), nil, fmp4.DemuxOptions{AV1: true})
		require.NoError(t, err, name)
		out, err := d.Segment(seg)
		require.NoError(t, err, name)
		require.Len(t, out, 3, name)
		for i, f := range out {
			assert.Equal(t, video[i].Data, f.Data, "%s: frame %d", name, i)
			assert.Equal(t, video[i].Key, f.Key, "%s: frame %d", name, i)
		}
		assert.True(t, cfg.Equal(out[0].Config), name)
		assert.Same(t, out[0].Config, out[1].Config, name)
		assert.True(t, otherCfg.Equal(out[2].Config), name)
		assert.Equal(t, fmp4.DemuxStats{DecodeErrors: 1, DroppedEmpty: 1}, d.Stats(), name)
	}

	// Without a header anywhere, the frames wait for one; a bad one is a
	// decode error and leaves the track without a config.
	b, err := fmp4.Init(cfg)
	require.NoError(t, err)
	in := decode(t, b).Init
	in.Moov.Trak.Mdia.Minf.Stbl.Stsd.Av01.Av1C.ConfigOBUs = nil
	d, err := fmp4.NewDemuxerWithOptions(encodeInit(t, in), nil, fmp4.DemuxOptions{AV1: true})
	require.NoError(t, err)
	frag, err = mp4.CreateFragment(1, 1)
	require.NoError(t, err)
	add(video[1], av1Sample(video[1].Data...))
	add(video[2], av1Sample(append([][]byte{{0x0a, 0x01, 0x00}}, video[2].Data...)...)) // a header that does not parse
	out, err := d.Segment(encodeFrag(t, frag))
	require.NoError(t, err)
	assert.Empty(t, out)
	assert.Equal(t, fmp4.DemuxStats{DroppedNoConfig: 2, DecodeErrors: 1}, d.Stats())
}

func TestDemuxAV1InitRefused(t *testing.T) {
	cfg := av1Frames(t)[0].Config
	b, err := fmp4.Init(cfg)
	require.NoError(t, err)
	for name, c := range map[string]struct {
		edit   func(e *mp4.VisualSampleEntryBox)
		reason string
	}{
		"no av1C": {func(e *mp4.VisualSampleEntryBox) {
			e.Children, e.Av1C = nil, nil
		}, "track 1: av01 without av1C"},
		"bad config OBUs": {func(e *mp4.VisualSampleEntryBox) {
			e.Av1C.ConfigOBUs = []byte{0x0a, 0x09, 0x00}
		}, "track 1: av1C: "},
		"a header that does not parse": {func(e *mp4.VisualSampleEntryBox) {
			e.Av1C.ConfigOBUs = []byte{0x0a, 0x01, 0x00}
		}, "track 1: av1C: "},
	} {
		in := decode(t, b).Init
		c.edit(in.Moov.Trak.Mdia.Minf.Stbl.Stsd.Av01)
		_, err := fmp4.NewDemuxerWithOptions(encodeInit(t, in), nil, fmp4.DemuxOptions{AV1: true})
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), c.reason, name)
	}
}

func TestDemuxAV1OffByDefault(t *testing.T) {
	vcfg := av1Frames(t)[0].Config
	acfg := av1AAC(t, 1, 0, 1)[0].Config
	vInit, err := fmp4.Init(vcfg)
	require.NoError(t, err)
	aInit, err := fmp4.Init(acfg)
	require.NoError(t, err)
	both := muxInit(t, vInit, aInit)
	for name, mk := range map[string]func([]byte) (*fmp4.Demuxer, error){
		"NewDemuxer":            fmp4.NewDemuxer,
		"NewDemuxerWithCache":   func(b []byte) (*fmp4.Demuxer, error) { return fmp4.NewDemuxerWithCache(b, nil) },
		"NewDemuxerWithOptions": func(b []byte) (*fmp4.Demuxer, error) { return fmp4.NewDemuxerWithOptions(b, nil, fmp4.DemuxOptions{}) },
	} {
		d, err := mk(both)
		require.NoError(t, err, name)
		assert.Equal(t, []media.Kind{media.KindAudio}, d.Kinds(), name)
		assert.Equal(t, []string{"track 1: av1 is not an input codec"}, d.Skipped(), name)

		_, err = mk(vInit)
		require.Error(t, err, name)
		assert.Contains(t, err.Error(), "no supported track (track 1: av1 is not an input codec)", name)
	}

	// The file reader too, unless FileOptions.AV1.
	file := fmp4test.FragmentedFile(t, av1Frames(t), av1AAC(t, 1, 900000, 94))
	f := open(t, file, fmp4.FileOptions{})
	assert.Equal(t, []media.Kind{media.KindAudio}, f.Kinds())
	assert.Equal(t, []string{"track 1: av1 is not an input codec"}, f.Skipped())
	frames, err := readAll(f)
	require.NoError(t, err)
	assert.Len(t, frames, 94)
}
