package fmp4_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
)

// FuzzFile reads arbitrary files: OpenFile, then Next until an error, never
// panics; per track DTS never decreases, PTS is at least DTS, and no frame
// holds more than MaxSampleBytes.
func FuzzFile(f *testing.F) {
	// Small seeds keep the fuzzer fast (it minimizes every input that finds
	// new coverage): the fixtures as their boxes up to the end of the moov
	// (the samples of a moov-last file then lie past the end), plus the
	// first fragment of the fragmented one, and the builder's shapes over a
	// short clip. The whole fixtures are read by the other tests.
	for _, name := range []string{
		"h264_aac.mp4", "h264_aac_faststart.mp4", "h264_aac.mov", "h264_aac.m4v",
		"h265_aac.mov", "h265_aac.mp4", "h264_aac_frag.mp4",
	} {
		b := fixture(f, fixturePath(name))
		var seed []byte
		if name == "h264_aac_frag.mp4" {
			init, frags := splitFile(f, b)
			seed = append(init, frags[0]...)
		} else {
			for _, box := range topBoxes(f, b) {
				if string(box[4:8]) != "mdat" {
					seed = append(seed, box...)
				}
			}
		}
		f.Add(seed)
	}
	c := loadClip(f)
	c.video, c.audio = c.video[:6], c.audio[:11]
	for _, s := range []shape{
		{},
		{moovFirst: true},
		{co64: true, runs: true},
		{sound: 1, wave: true},
		{sound: 2},
		{tmcd: true, mdat64: true},
		{vElst: []mp4.ElstEntry{{SegmentDuration: 21, MediaTime: -1}, {SegmentDuration: 240, MediaTime: 7200}}},
	} {
		f.Add(build(f, c, s))
	}
	// Boxes nested past maxBoxDepth: a trak and an mvex.
	f.Add(withMoovChild(f, build(f, c, shape{}), nest("trak", 40, nil)))
	frag := fixture(f, fragPath)
	init, frags := splitFile(f, frag)
	f.Add(withInitChild(f, append(init, frags[0]...), nest("mvex", 40, nil)))
	// A leaf whose declared size covers a nest mp4ff goes on into.
	f.Add(withMoovChild(f, build(f, c, shape{}), mkBox("trak", mkBox("moov", btrtOver(nest("udta", 100, nil))))))
	f.Add(bytes.Join([][]byte{init, frags[0], mkBox("moof", btrtOver(nest("traf", 100, nil)))}, nil))
	// Empty traks: as many as a moov may hold, and one more.
	for _, n := range []int{64, 65} {
		f.Add(append(mkBox("ftyp", []byte("isom"), u32(0)), mkBox("moov", bytes.Repeat(mkBox("trak"), n))...))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		file, err := fmp4.OpenFile(bytes.NewReader(b), int64(len(b)), fmp4.FileOptions{})
		if err != nil {
			return
		}
		last := map[int]int64{}
		for {
			fr, err := file.Next()
			if err != nil {
				if !errors.Is(err, io.EOF) {
					_, again := file.Next()
					require.Equal(t, err, again)
				}
				return
			}
			if l, ok := last[fr.Track]; ok {
				require.GreaterOrEqual(t, fr.DTS, l, "track %d", fr.Track)
			}
			last[fr.Track] = fr.DTS
			require.GreaterOrEqual(t, fr.PTS, fr.DTS)
			n := 0
			for _, d := range fr.Data {
				n += len(d)
			}
			require.LessOrEqual(t, n, fmp4.MaxSampleBytes)
		}
	})
}
