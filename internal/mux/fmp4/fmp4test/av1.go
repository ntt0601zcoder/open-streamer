package fmp4test

import (
	"bytes"
	"os"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/av1"
)

// AV1FrameTicks is the frame duration of AV1Frames: 25 fps in 90 kHz ticks.
const AV1FrameTicks = 3600

// AV1Frames returns the frames of an AV1 file in the low-overhead format
// (the obu muxer's output, as av1_320.obu) on track, as the hub carries
// them: one frame per temporal unit, DTS = PTS = start + i × AV1FrameTicks,
// the config from the first sequence header, Key by av1.KeyFrame, and Data
// the unit's OBUs but its temporal delimiter and sequence header, one OBU
// per element.
func AV1Frames(t testing.TB, path string, track int, start int64) []media.Frame {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	obus, err := av1.Split(b)
	require.NoError(t, err)
	var units [][]av1.OBU
	var sh []byte
	for _, o := range obus {
		if o.Type == av1.OBUTemporalDelimiter {
			units = append(units, nil)
		}
		require.NotEmpty(t, units, "%s: the file starts with a temporal delimiter", path)
		if o.Type == av1.OBUSequenceHeader && sh == nil {
			sh = o.Data
		}
		units[len(units)-1] = append(units[len(units)-1], o)
	}
	cfg, err := media.NewAV1Config(sh)
	require.NoError(t, err, "%s: the sequence header", path)
	out := make([]media.Frame, 0, len(units))
	for i, u := range units {
		var data [][]byte
		for _, o := range u {
			if o.Type != av1.OBUTemporalDelimiter && o.Type != av1.OBUSequenceHeader {
				data = append(data, bytes.Clone(o.Data))
			}
		}
		ts := start + int64(i)*AV1FrameTicks
		out = append(out, media.Frame{
			Track: track, Config: cfg, PTS: ts, DTS: ts, Key: av1.KeyFrame(cfg.SeqHeader, u), Data: data,
		})
	}
	return out
}

// FragmentedFile writes a fragmented MP4 of the given tracks with our own
// writer (fmp4.Init and fmp4.Segment): one init in which tracks[i] has track
// ID i+1, then one fragment per track, in order, holding all of its frames.
// The frames of a track share its first frame's config.
func FragmentedFile(t testing.TB, tracks ...[]media.Frame) []byte {
	t.Helper()
	require.NotEmpty(t, tracks)
	var base *mp4.InitSegment
	var frags [][]byte
	for i, frames := range tracks {
		require.NotEmpty(t, frames, "track %d", i)
		cfg := frames[0].Config
		init, err := fmp4.Init(cfg)
		require.NoError(t, err, "track %d", i)
		in := decodeInit(t, init)
		id := uint32(i + 1)
		if base == nil {
			base = in
		} else {
			in.Moov.Trak.Tkhd.TrackID = id
			in.Moov.Mvex.Trex.TrackID = id
			base.Moov.AddChild(in.Moov.Trak)
			base.Moov.Mvex.AddChild(in.Moov.Mvex.Trex)
			base.Moov.Mvhd.NextTrackID = id + 1
		}
		seg, _, err := fmp4.Segment(frames, cfg, id)
		require.NoError(t, err, "track %d", i)
		f, err := mp4.DecodeFile(bytes.NewReader(seg))
		require.NoError(t, err, "track %d", i)
		for _, s := range f.Segments {
			for _, frag := range s.Fragments {
				for _, traf := range frag.Moof.Trafs {
					traf.Tfhd.TrackID = id
				}
				var buf bytes.Buffer
				require.NoError(t, frag.Encode(&buf))
				frags = append(frags, buf.Bytes())
			}
		}
	}
	var buf bytes.Buffer
	require.NoError(t, base.Encode(&buf))
	return append(buf.Bytes(), bytes.Join(frags, nil)...)
}

func decodeInit(t testing.TB, b []byte) *mp4.InitSegment {
	t.Helper()
	f, err := mp4.DecodeFile(bytes.NewReader(b))
	require.NoError(t, err)
	require.NotNil(t, f.Init)
	return f.Init
}
