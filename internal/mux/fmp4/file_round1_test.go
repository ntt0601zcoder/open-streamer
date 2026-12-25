package fmp4_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
)

// nest returns n boxes of type typ, each the only child of the one before,
// each payload starting with prefix (a full box's or sample entry's bytes
// before its children). It is written front to back: no copying per level.
func nest(typ string, n int, prefix []byte) []byte {
	step := 8 + len(prefix)
	b := make([]byte, 0, n*step)
	for i := range n {
		b = append(b, u32(uint32((n-i)*step))...)
		b = append(b, typ...)
		b = append(b, prefix...)
	}
	return b
}

// withMoovChild returns a moov-last file with child added at the end of its
// moov (the chunk offsets, all before the moov, stay valid).
func withMoovChild(t testing.TB, b, child []byte) []byte {
	t.Helper()
	m := moovOf(t, b)
	require.Equal(t, len(b), bytes.Index(b, m)+len(m), "the moov is last")
	return append(bytes.Clone(b[:len(b)-len(m)]), mkBox("moov", m[8:], child)...)
}

// withInitChild returns a fragmented file with child first in its moov.
func withInitChild(t testing.TB, b, child []byte) []byte {
	t.Helper()
	init, frags := splitFile(t, b)
	boxes := topBoxes(t, init)
	var out []byte
	for _, box := range boxes {
		if string(box[4:8]) == "moov" {
			box = mkBox("moov", child, box[8:])
		}
		out = append(out, box...)
	}
	return append(out, bytes.Join(frags, nil)...)
}

func TestCheckDepth(t *testing.T) {
	for _, tt := range []struct {
		typ    string
		prefix []byte
	}{
		{"moov", nil},
		{"trak", nil},
		{"udta", nil},
		{"mvex", nil},
		{"moof", nil},
		{"traf", nil},
		{"\xa9nam", nil},
		{"stsd", make([]byte, 8)},
		{"dref", make([]byte, 8)},
		{"wvtt", make([]byte, 8)},
		{"meta", make([]byte, 4)},
		{"stpp", append(make([]byte, 8), "ns\x00loc\x00mime\x00"...)},
		{"mp4a", make([]byte, 28)},
		{"enca", make([]byte, 28)},
		{"avc1", make([]byte, 78)},
		{"hvc1", make([]byte, 78)},
		{"encv", make([]byte, 78)},
	} {
		t.Run(fmt.Sprintf("%q", tt.typ), func(t *testing.T) {
			require.NoError(t, fmp4.CheckDepth(nest(tt.typ, fmp4.MaxBoxDepth, tt.prefix)))
			require.ErrorContains(t, fmp4.CheckDepth(nest(tt.typ, fmp4.MaxBoxDepth+1, tt.prefix)), "boxes nest deeper than 16 levels")
		})
	}
	// A box whose payload mp4ff does not decode as boxes is a leaf.
	require.NoError(t, fmp4.CheckDepth(nest("free", 100, nil)))
	// Where mp4ff would fail, the walk stops descending.
	for _, b := range [][]byte{
		append(append(u32(8+8), "trak"...), append(u32(0), "trak"...)...),                                  // a child of size 0
		append(append(u32(8+16), "trak"...), append(u32(1), "trak\x00\x00\x00\x00\x00\x00\x00\x10"...)...), // a large size
		append(append(u32(8+8), "trak"...), append(u32(4), "trak"...)...),                                  // below its header
		append(append(u32(8+8), "trak"...), append(u32(100), "trak"...)...),                                // past the end
		append(append(u32(8+3), "trak"...), 0, 0, 0),                                                       // a header cut short
	} {
		require.NoError(t, fmp4.CheckDepth(b))
	}
	// A large-size mdat is walked over.
	mdat := append(append(u32(1), "mdat"...), binary.BigEndian.AppendUint64(nil, 16)...)
	require.NoError(t, fmp4.CheckDepth(mkBox("moov", mdat, nest("trak", fmp4.MaxBoxDepth-1, nil))))
	require.Error(t, fmp4.CheckDepth(mkBox("moov", mdat, nest("trak", fmp4.MaxBoxDepth, nil))))
	// A child running past its parent's end is still walked: mp4ff reads it.
	inner := nest("trak", fmp4.MaxBoxDepth, nil)
	require.Error(t, fmp4.CheckDepth(append(append(u32(8+8), "moov"...), inner...)))
}

func TestFileDeepBoxes(t *testing.T) {
	c := loadClip(t)
	ref := readFrames(t, build(t, c, shape{}))

	t.Run("trak", func(t *testing.T) {
		for _, n := range []int{fmp4.MaxBoxDepth, fmp4.MaxBoxDepth + 1, 1_000_000} {
			b := withMoovChild(t, build(t, c, shape{}), nest("trak", n, nil))
			at := len(moovOf(t, b)) - 8*n // the nest's offset in the moov
			var f *fmp4.File
			allocs := testing.AllocsPerRun(1, func() { f = open(t, b, fmp4.FileOptions{}) })
			got, err := readAll(f)
			require.NoError(t, err)
			equalFrames(t, ref, got)
			skipped := f.Skipped()
			require.Len(t, skipped, 1)
			if n <= fmp4.MaxBoxDepth {
				assert.NotContains(t, skipped[0], "nest deeper")
				continue
			}
			why := "boxes nest deeper than 16 levels"
			if n > fmp4.MaxBoxNames {
				why = namesErr // counted before the walk
			}
			assert.Equal(t, fmt.Sprintf(`track at %d: box "trak" at %d: %s`, at, at, why), skipped[0])
			// Refused before mp4ff descends: what the open costs does not
			// grow with the depth.
			assert.Less(t, allocs, float64(2000), "allocations to open a %d-deep trak", n)
		}
	})

	t.Run("udta in a trak", func(t *testing.T) {
		b := build(t, c, shape{})
		// Put the nest into the audio trak, after its mdia.
		m := moovOf(t, b)
		kids := topBoxes(t, m[8:])
		for n, why := range map[int]string{100: "boxes nest deeper than 16 levels", 1_000_000: namesErr} {
			k := bytes.Clone(kids[2])
			kids := slices.Clone(kids)
			kids[2] = mkBox("trak", k[8:], nest("udta", n, nil))
			b2 := append(bytes.Clone(b[:len(b)-len(m)]), mkBox("moov", bytes.Join(kids, nil))...)
			f := open(t, b2, fmp4.FileOptions{})
			require.Len(t, f.Skipped(), 1)
			assert.Contains(t, f.Skipped()[0], "track 2: box \"trak\" at ")
			assert.Contains(t, f.Skipped()[0], why)
		}
	})

	frag := fixture(t, fragPath)
	t.Run("mvex", func(t *testing.T) {
		b := withInitChild(t, frag, nest("mvex", 1_000_000, nil))
		_, err := fmp4.OpenFile(bytes.NewReader(b), int64(len(b)), fmp4.FileOptions{})
		require.Error(t, err)
		assert.Regexp(t, `^fmp4: file: box "mvex" at \d+: `+namesErr+`$`, err.Error())
		b = withInitChild(t, frag, nest("mvex", 17, nil))
		_, err = fmp4.OpenFile(bytes.NewReader(b), int64(len(b)), fmp4.FileOptions{})
		require.Error(t, err)
		assert.Regexp(t, `^fmp4: file: box "mvex" at \d+: boxes nest deeper than 16 levels$`, err.Error())
	})

	t.Run("udta in an init", func(t *testing.T) {
		// The fragment demuxer of HLS pull decodes the whole moov.
		init, _ := splitFile(t, withInitChild(t, frag, nest("udta", 1_000_000, nil)))
		_, err := fmp4.NewDemuxer(init)
		require.ErrorContains(t, err, namesErr)
	})

	t.Run("moof", func(t *testing.T) {
		deep := mkBox("moof", nest("traf", 1_000_000, nil))
		b := append(bytes.Clone(frag), deep...)
		got, err := readAll(open(t, b, fmp4.FileOptions{}))
		require.Error(t, err)
		assert.Regexp(t, `^fmp4: file: fragment at \d+: box "moof" at 0: `+namesErr+`$`, err.Error())
		assert.Len(t, got, 150+283, "the fragments before it")
		init, _ := splitFile(t, frag)
		d, err := fmp4.NewDemuxer(init)
		require.NoError(t, err)
		_, err = d.Segment(deep)
		require.ErrorContains(t, err, namesErr)
		_, err = d.Segment(mkBox("moof", nest("traf", 17, nil)))
		require.ErrorContains(t, err, "boxes nest deeper than 16 levels")
	})
}

// sameAsTS checks a file's frames against its TS source per track: count,
// Data, Key, RASL, and PTS offsets constant within 4 ticks from frame from.
func sameAsTS(t *testing.T, got []media.Frame, tsName string, from map[int]int) {
	t.Helper()
	want := demux(t, tsName)
	for k := range 2 {
		w, g := byTrack(want, k), byTrack(got, k)
		require.Len(t, g, len(w), "track %d", k)
		s := from[k]
		c := g[s].PTS - w[s].PTS
		for i := range w {
			require.Equal(t, w[i].Data, g[i].Data, "track %d frame %d", k, i)
			require.Equal(t, w[i].Key, g[i].Key, "track %d frame %d", k, i)
			require.Equal(t, w[i].RASL, g[i].RASL, "track %d frame %d", k, i)
			if i >= s {
				require.InDelta(t, c, g[i].PTS-w[i].PTS, 4, "track %d frame %d PTS", k, i)
				require.InDelta(t, c, g[i].DTS-w[i].DTS, 4, "track %d frame %d DTS", k, i)
			}
		}
	}
	requireDTSOrder(t, got)
}

func TestFileFragmentedMoovSamples(t *testing.T) {
	f := open(t, fixture(t, fixturePath("h264_aac_fragmoov.mp4")), fmp4.FileOptions{})
	got, err := readAll(f)
	require.NoError(t, err)
	// ffmpeg writes no edit list here and gives the first audio sample a
	// duration of 3840: from the second audio frame on the times are the
	// source's. Video, 25 frames from the moov then the fragments, keeps one
	// offset across the boundary.
	sameAsTS(t, got, "h264_aac.ts", map[int]int{1: 1})
	assert.Equal(t, int64(0), byTrack(got, 1)[0].DTS)
	assert.Equal(t, fmp4.FileStats{}, f.Stats())
}

func TestFileFragmentOrder(t *testing.T) {
	path := fixturePath("h264_aac_sepmoof.mp4")
	// One moof per track: a whole second of video, then of audio. The
	// frames come out interleaved by DTS, as from the TS source.
	fmp4test.MatchTS(t, path, fixturePath("h264_aac.ts"))
	b := fixture(t, path)
	f := open(t, b, fmp4.FileOptions{})
	ordered, err := readAll(f)
	require.NoError(t, err)
	assert.Zero(t, f.Stats().FragmentOrderOverflow)

	// Every video fragment before every audio one: past the bound, frames
	// come in arrival order, counted; nothing is lost and each track keeps
	// its order.
	// ffmpeg writes explicit base data offsets here, from the start of the
	// file: a moved fragment's are moved with it.
	init, frags := splitFile(t, b)
	type piece struct {
		moof *mp4.MoofBox
		rest []byte
		pos  int
	}
	var video, audio []piece
	pos := len(init)
	for _, frag := range frags {
		boxes := topBoxes(t, frag)
		box, err := mp4.DecodeBox(0, bytes.NewReader(boxes[0]))
		require.NoError(t, err)
		p := piece{moof: box.(*mp4.MoofBox), rest: bytes.Join(boxes[1:], nil), pos: pos}
		require.True(t, p.moof.Traf.Tfhd.HasBaseDataOffset())
		if p.moof.Traf.Tfhd.TrackID == 1 {
			video = append(video, p)
		} else {
			audio = append(audio, p)
		}
		pos += len(frag)
	}
	require.Len(t, video, 6)
	require.Len(t, audio, 6)
	bad := bytes.Clone(init)
	for _, p := range append(video, audio...) {
		p.moof.Traf.Tfhd.BaseDataOffset += uint64(len(bad) - p.pos)
		var buf bytes.Buffer
		require.NoError(t, p.moof.Encode(&buf))
		bad = append(append(bad, buf.Bytes()...), p.rest...)
	}
	f = open(t, bad, fmp4.FileOptions{})
	got, err := readAll(f)
	require.NoError(t, err)
	require.Len(t, got, len(ordered))
	equalFrames(t, byTrack(ordered, 0), byTrack(got, 0))
	equalFrames(t, byTrack(ordered, 1), byTrack(got, 1))
	assert.NotZero(t, f.Stats().FragmentOrderOverflow)
}

// moofOne writes a moof for track id with one sample of size bytes and the
// header of the mdat after it.
func moofOne(id, size uint32) []byte {
	trun := func(off uint32) []byte {
		return fullBox("trun", 0, 0x000001|0x000100|0x000200, u32(1), u32(off), u32(1024), u32(size))
	}
	moof := func(off uint32) []byte {
		return mkBox("moof", fullBox("mfhd", 0, 0, u32(1)),
			mkBox("traf", fullBox("tfhd", 0, 0x020000, u32(id)), fullBox("tfdt", 1, 0, make([]byte, 8)), trun(off)))
	}
	m := moof(uint32(len(moof(0)) + 8))
	return append(m, append(u32(8+size), "mdat"...)...)
}

func TestFileFragmentBounds(t *testing.T) {
	init, _ := splitFile(t, fixture(t, fragPath))

	t.Run("fragment over MaxFragmentBytes", func(t *testing.T) {
		// An mdat of size 0 runs to the end of a 1 GiB sparse file.
		b := append(bytes.Clone(init), moofOne(2, 100)...)
		binary.BigEndian.PutUint32(b[len(b)-8:], 0)
		r := &readerAt{b: b}
		f, err := fmp4.OpenFile(r, 1<<30, fmp4.FileOptions{})
		require.NoError(t, err)
		_, err = readAll(f)
		require.Error(t, err)
		assert.Regexp(t, `^fmp4: file: fragment at \d+ is \d+ bytes, want at most 67108864$`, err.Error())
		assert.Less(t, r.maxLen, 1<<20, "nothing of the fragment is read")
	})

	t.Run("sample over MaxSampleBytes", func(t *testing.T) {
		const size = fmp4.MaxSampleBytes + 1
		b := append(bytes.Clone(init), moofOne(2, size)...)
		f, err := fmp4.OpenFile(&readerAt{b: b}, int64(len(b))+size, fmp4.FileOptions{})
		require.NoError(t, err)
		_, err = readAll(f)
		require.Error(t, err)
		assert.Regexp(t, `^fmp4: file: fragment at \d+: track 2: a sample of 33554433 bytes, want at most 33554432$`, err.Error())
	})

	t.Run("boxes between fragments", func(t *testing.T) {
		b := bytes.Clone(init)
		b = append(b, moofOne(2, 4)...)
		b = append(b, 1, 2, 3, 4)
		for range 5000 {
			b = append(b, mkBox("free")...)
		}
		r := &readerAt{b: b}
		f, err := fmp4.OpenFile(r, int64(len(b)), fmp4.FileOptions{})
		require.NoError(t, err)
		_, err = readAll(f)
		assert.ErrorContains(t, err, "more than 4096 boxes")
		assert.Less(t, r.reads, 30, "box headers are read through a window")
	})
}

func TestFileManyBoxes(t *testing.T) {
	b := mkBox("ftyp", []byte("isom"), u32(0))
	for range 5000 {
		b = append(b, mkBox("free")...)
	}
	r := &readerAt{b: b}
	_, err := fmp4.OpenFile(r, int64(len(b)), fmp4.FileOptions{})
	assert.EqualError(t, err, "fmp4: file: more than 4096 boxes before the moov")
	assert.Less(t, r.reads, 20, "box headers are read through a window")
}

func TestFileSampleEdges(t *testing.T) {
	c := loadClip(t)
	ref := readFrames(t, build(t, c, shape{}))

	t.Run("size-0 sample", func(t *testing.T) {
		f := open(t, build(t, c, shape{hook: func(tr []*trackSpec) { tr[1].sizes[5] = 0 }}), fmp4.FileOptions{})
		got, err := readAll(f)
		require.NoError(t, err)
		assert.Len(t, byTrack(got, 1), 282)
		assert.Equal(t, uint64(1), f.Stats().DroppedEmpty)
	})

	t.Run("uniform sample size", func(t *testing.T) {
		got := readFrames(t, build(t, c, shape{hook: func(tr []*trackSpec) { tr[1].uniform, tr[1].count = 100, 283 }}))
		audio := byTrack(got, 1)
		require.Len(t, audio, 283)
		for _, fr := range audio {
			require.Len(t, fr.Data[0], 100)
		}
		require.GreaterOrEqual(t, len(c.audio[0].Data[0]), 100)
		assert.Equal(t, c.audio[0].Data[0][:100], audio[0].Data[0])
	})

	t.Run("top-level size 0", func(t *testing.T) {
		b := build(t, c, shape{moovFirst: true})
		i := bytes.Index(b, []byte("mdat")) - 4
		binary.BigEndian.PutUint32(b[i:], 0)
		equalFrames(t, ref, readFrames(t, b))
		b = build(t, c, shape{})
		i = bytes.LastIndex(b, []byte("moov")) - 4
		binary.BigEndian.PutUint32(b[i:], 0)
		equalFrames(t, ref, readFrames(t, b))
	})

	t.Run("time out of range", func(t *testing.T) {
		b := build(t, c, shape{hook: func(tr []*trackSpec) {
			tr[0].timescale = 1
			tr[0].elst = []mp4.ElstEntry{{SegmentDuration: 6000, MediaTime: 1 << 60}}
		}})
		f := open(t, b, fmp4.FileOptions{})
		_, err := f.Next()
		require.Error(t, err)
		assert.False(t, errors.Is(err, io.EOF))
		assert.EqualError(t, err, "fmp4: file: track 1: sample 1: time out of range")
	})
}

// namesErr is the refusal of a box with too many container types.
var namesErr = fmt.Sprintf("boxes hold more than %d container box types", fmp4.MaxBoxNames)

// A muxed init of 32 tracks, over 64 container types, keeps every track:
// the bound is for hostile boxes, not for many tracks.
func TestDemuxManyTracks(t *testing.T) {
	all := demux(t, "h264_aac.ts")
	inits := make([][]byte, 0, 32)
	for i := range 32 {
		cfg := byCodec(all, media.CodecH264)[0].Config
		if i%2 == 1 {
			cfg = byCodec(all, media.CodecAAC)[0].Config
		}
		b, err := fmp4.Init(cfg)
		require.NoError(t, err)
		inits = append(inits, b)
	}
	init := muxInit(t, inits...)
	for _, box := range topBoxes(t, init) {
		if string(box[4:8]) == "moov" {
			require.Greater(t, fmp4.NameCount(box), 64)
		}
	}
	d, err := fmp4.NewDemuxer(init)
	require.NoError(t, err)
	assert.Len(t, d.Kinds(), 32)
	assert.Empty(t, d.Skipped())
}

func TestCountNames(t *testing.T) {
	// Counted at any offset, aligned or not, inside any box.
	b := bytes.Repeat([]byte("xtrak"), fmp4.MaxBoxNames)
	require.Equal(t, 1024, fmp4.MaxBoxNames)
	require.NoError(t, fmp4.CountNames(b))
	require.ErrorContains(t, fmp4.CountNames(append(b, "udta"...)), namesErr)
	require.NoError(t, fmp4.CountNames(bytes.Repeat([]byte("free"), 1000)))
	require.NoError(t, fmp4.CountNames([]byte("tra")))

	// Real files stay well under the bound: every moov and moof of the
	// fixtures, and every trak (what OpenFile hands to mp4ff).
	most := 0
	for _, name := range []string{
		"h264_aac.mp4", "h264_aac_faststart.mp4", "h264_aac.mov", "h264_aac.m4v", "h265_aac.mov", "h265_aac.mp4",
		"h264_aac_frag.mp4", "h264_aac_fragmoov.mp4", "h264_aac_sepmoof.mp4",
	} {
		for _, box := range topBoxes(t, fixture(t, fixturePath(name))) {
			typ := string(box[4:8])
			if typ != "moov" && typ != "moof" {
				continue
			}
			most = max(most, fmp4.NameCount(box))
			require.NoError(t, fmp4.CountNames(box), "%s: %s", name, typ)
		}
	}
	require.Less(t, most, 32, "the fixtures' most")
	t.Logf("most container box types in a fixture's moov or moof: %d", most)
}

// btrtOver returns a btrt box whose declared size covers inner: mp4ff's btrt
// decoder reads its 12 bytes, and the container around it goes on with
// inner, which a walk by declared sizes skips as the btrt's payload.
func btrtOver(inner []byte) []byte {
	return append(append(append(u32(uint32(8+12+len(inner))), "btrt"...), make([]byte, 12)...), inner...)
}

func TestFileLeafOverNest(t *testing.T) {
	c := loadClip(t)
	ref := readFrames(t, build(t, c, shape{}))
	const deep = 1_000_000
	init, _ := splitFile(t, fixture(t, fragPath))
	for _, n := range []int{20_000, deep} {
		d, err := fmp4.NewDemuxer(init)
		require.NoError(t, err)
		_, err = d.Segment(mkBox("moof", btrtOver(nest("traf", n, nil))))
		require.ErrorContains(t, err, namesErr, "%d levels", n)
	}
	for _, tt := range []struct{ name, typ string }{{"udta", "udta"}, {"moof", "moof"}} {
		t.Run("trak/moov/btrt/"+tt.name, func(t *testing.T) {
			probe := mkBox("trak", mkBox("moov", btrtOver(nest(tt.typ, deep, nil))))
			require.NoError(t, fmp4.CheckDepth(probe), "the depth walk alone sees a leaf")
			b := withMoovChild(t, build(t, c, shape{}), probe)
			var f *fmp4.File
			allocs := testing.AllocsPerRun(1, func() { f = open(t, b, fmp4.FileOptions{}) })
			assert.Less(t, allocs, float64(2000), "allocations to open")
			got, err := readAll(f)
			require.NoError(t, err)
			equalFrames(t, ref, got)
			require.Len(t, f.Skipped(), 1)
			assert.Regexp(t, `^track at \d+: box "trak" at \d+: `+namesErr+`$`, f.Skipped()[0])
		})
	}

	t.Run("moof/btrt/traf", func(t *testing.T) {
		frag := fixture(t, fragPath)
		probe := mkBox("moof", btrtOver(nest("traf", deep, nil)))
		require.NoError(t, fmp4.CheckDepth(probe), "the depth walk alone sees a leaf")
		init, _ := splitFile(t, frag)
		d, err := fmp4.NewDemuxer(init)
		require.NoError(t, err)
		allocs := testing.AllocsPerRun(1, func() {
			_, err = d.Segment(probe)
		})
		require.ErrorContains(t, err, namesErr)
		assert.Less(t, allocs, float64(100), "allocations of Segment")

		got, err := readAll(open(t, append(bytes.Clone(frag), probe...), fmp4.FileOptions{}))
		require.ErrorContains(t, err, namesErr)
		assert.Len(t, got, 150+283)
	})
}
