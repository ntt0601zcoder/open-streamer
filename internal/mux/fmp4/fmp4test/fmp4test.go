// Package fmp4test compares an MP4-family file with the TS file it was
// remuxed from, and builds AV1 frames and fragmented files, for tests.
package fmp4test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
)

// roundTicks bounds the rounding difference of one frame's offset (0.044
// ms). Measured on h265_aac51.ts' 44.1 kHz AAC: offsets from 2089 to 2092
// against a constant of 2090, the first frame's, so at most 2 from it.
const roundTicks = 4

// MatchTS fails t unless the MP4-family file at mp4Path holds the frames of
// the TS file at tsPath (TestFileMatchesTS's assertions): per track the same
// count, Data, Key and RASL; PTS and DTS offsets one constant per track; the
// tracks' constants within 90 ticks; frames in DTS order over the tracks,
// ties in track order; equal Kinds.
//
// A frame's offsets may differ from its track's constant by roundTicks: the
// TS file holds 90 kHz times rounded per PES, with the AAC frames of one PES
// timed from it at 1024 samples each, while the MP4 file holds exact times
// in the track's timescale, which 90 kHz may not divide (44.1 kHz).
//
// Video NAL units are compared without trailing zero bytes: ffmpeg 6.1, when
// it remuxes H.265 from TS to MP4, keeps in a sample the zero byte of the
// 4-byte start code that follows the NAL unit (trailing_zero_8bits), which
// the TS demuxer drops; ffmpeg 8 drops it too. No NAL unit ends with a zero
// byte of its own (its RBSP ends with the stop bit).
//
// A file whose ctts is version 1 (ffmpeg's -movflags negative_cts_offsets)
// cannot pass, by design: the reader moves its DTS down by the track's most
// negative composition offset (3600 ticks on h264_aac.ts' remux), not by the
// source's decode delay (7200), so its DTS offset differs from its PTS
// offset. Nor can a file without the edit list that keeps its tracks'
// offsets (ffmpeg's frag_keyframe without delay_moov).
func MatchTS(t testing.TB, mp4Path, tsPath string) {
	t.Helper()
	want, wantKinds := readTS(t, tsPath)
	got, gotKinds := readMP4(t, mp4Path)
	require.Equal(t, wantKinds, gotKinds, "%s: kinds", mp4Path)

	for i := 1; i < len(got); i++ {
		a, b := got[i-1], got[i]
		require.True(t, a.DTS < b.DTS || (a.DTS == b.DTS && a.Track <= b.Track),
			"%s: frame %d (track %d, DTS %d) after frame %d (track %d, DTS %d)", mp4Path, i, b.Track, b.DTS, i-1, a.Track, a.DTS)
	}

	var consts []int64
	for k := range wantKinds {
		w, g := byTrack(want, k), byTrack(got, k)
		require.Len(t, g, len(w), "%s: track %d frames", mp4Path, k)
		if len(w) == 0 {
			continue
		}
		c := g[0].PTS - w[0].PTS
		for i := range w {
			wd, gd := w[i].Data, g[i].Data
			if wantKinds[k] == media.KindVideo {
				wd, gd = trimZeros(wd), trimZeros(gd)
			}
			require.Equal(t, wd, gd, "%s: track %d frame %d Data", mp4Path, k, i)
			require.Equal(t, w[i].Key, g[i].Key, "%s: track %d frame %d Key", mp4Path, k, i)
			require.Equal(t, w[i].RASL, g[i].RASL, "%s: track %d frame %d RASL", mp4Path, k, i)
			require.InDelta(t, c, g[i].PTS-w[i].PTS, roundTicks, "%s: track %d frame %d PTS offset", mp4Path, k, i)
			require.InDelta(t, c, g[i].DTS-w[i].DTS, roundTicks, "%s: track %d frame %d DTS offset", mp4Path, k, i)
		}
		consts = append(consts, c)
	}
	if len(consts) > 1 {
		for _, c := range consts[1:] {
			require.InDelta(t, consts[0], c, 90, "%s: track offsets %v", mp4Path, consts)
		}
	}
}

func readTS(t testing.TB, path string) ([]media.Frame, []media.Kind) {
	t.Helper()
	fh, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = fh.Close() }()
	d, err := ts.NewDemuxer(fh)
	require.NoError(t, err)
	var out []media.Frame
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			return out, d.TrackKinds()
		}
		require.NoError(t, err, "%s", path)
		out = append(out, f)
	}
}

func readMP4(t testing.TB, path string) ([]media.Frame, []media.Kind) {
	t.Helper()
	fh, err := os.Open(path)
	require.NoError(t, err)
	defer func() { _ = fh.Close() }()
	st, err := fh.Stat()
	require.NoError(t, err)
	f, err := fmp4.OpenFile(fh, st.Size(), fmp4.FileOptions{})
	require.NoError(t, err, "%s", path)
	var out []media.Frame
	for {
		fr, err := f.Next()
		if errors.Is(err, io.EOF) {
			return out, f.Kinds()
		}
		require.NoError(t, err, "%s", path)
		out = append(out, fr)
	}
}

// trimZeros returns the NAL units without their trailing zero bytes.
func trimZeros(nalus [][]byte) [][]byte {
	out := make([][]byte, len(nalus))
	for i, n := range nalus {
		out[i] = bytes.TrimRight(n, "\x00")
	}
	return out
}

func byTrack(frames []media.Frame, track int) []media.Frame {
	var out []media.Frame
	for _, f := range frames {
		if f.Track == track {
			out = append(out, f)
		}
	}
	return out
}
