package fmp4_test

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
)

func fixturePath(name string) string {
	return filepath.Join("..", "..", "..", "testdata", "fixtures", name)
}

// --- The builder of synthetic progressive files. ---

// clip is the source of the synthetic files: the frames of h264_aac.ts.
type clip struct {
	video, audio []media.Frame
}

func loadClip(t testing.TB) clip {
	t.Helper()
	b, err := os.ReadFile(fixturePath("h264_aac.ts"))
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(b))
	require.NoError(t, err)
	var c clip
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		if f.Config.Codec == media.CodecH264 {
			c.video = append(c.video, f)
		} else {
			c.audio = append(c.audio, f)
		}
	}
	require.Len(t, c.video, 150)
	require.Len(t, c.audio, 283)
	return c
}

// trackSpec is one track of a synthetic file, before it is written.
type trackSpec struct {
	id        uint32
	handler   string
	timescale uint32
	entries   [][]byte // stsd entries
	samples   [][]byte
	stts      [][2]uint32 // (count, delta)
	ctts      []int32     // per sample; nil: no ctts
	cttsV1    bool
	elst      []mp4.ElstEntry // nil: no edts
	sizes     []uint32        // stsz entries, from samples
	uniform   uint32          // when not 0: stsz gives this size to count samples
	count     uint32
	stz2      bool
	chunks    []int    // samples per chunk
	offsets   []uint64 // chunk offsets, from the layout
}

// shape selects the structure of a synthetic file.
type shape struct {
	moovFirst bool
	co64      bool
	runs      bool // chunks of 1, 1, then 5, then 1: three stsc runs per track
	sound     int  // QuickTime sound description version of the audio entry
	wave      bool // the esds inside a wave box
	noEsds    bool // a version 1 or 2 entry without esds
	tmcd      bool // a third track: a timecode track of one sample
	mdat64    bool
	vElst     []mp4.ElstEntry
	vCTS      func(i int) int32 // composition offsets of video (ctts version 1)
	vStts     [][2]uint32
	hook      func(tracks []*trackSpec) // runs after the layout
}

func sampleEntry(t testing.TB, cfg *media.TrackConfig) []byte {
	t.Helper()
	init, err := fmp4.Init(cfg)
	require.NoError(t, err)
	f, err := mp4.DecodeFile(bytes.NewReader(init))
	require.NoError(t, err)
	var buf bytes.Buffer
	require.NoError(t, f.Init.Moov.Trak.Mdia.Minf.Stbl.Stsd.Children[0].Encode(&buf))
	return buf.Bytes()
}

func esdsBox(t testing.TB, asc []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	require.NoError(t, mp4.CreateEsdsBox(asc).Encode(&buf))
	return buf.Bytes()
}

// qtSoundEntry writes an mp4a QuickTime sound description of version 1 or 2.
func qtSoundEntry(t testing.TB, cfg *media.TrackConfig, version int, wave, noEsds bool) []byte {
	t.Helper()
	body := make([]byte, 28)
	binary.BigEndian.PutUint16(body[6:], 1) // data reference index
	binary.BigEndian.PutUint16(body[8:], uint16(version))
	binary.BigEndian.PutUint16(body[16:], uint16(cfg.Channels))
	binary.BigEndian.PutUint16(body[18:], 16)
	binary.BigEndian.PutUint32(body[24:], uint32(cfg.SampleRate)<<16)
	ext := make([]byte, 16)
	if version == 2 {
		ext = make([]byte, 36)
		binary.BigEndian.PutUint64(ext[4:], 0x40E7700000000000) // 48000.0
	}
	esds := esdsBox(t, cfg.ASC)
	if noEsds {
		esds = mkBox("btrt", make([]byte, 12))
	}
	kids := esds
	if wave {
		kids = mkBox("wave", mkBox("frma", []byte("mp4a")), mkBox("mp4a", make([]byte, 4)), esds, make([]byte, 8))
	}
	return mkBox("mp4a", body, ext, kids, mkBox("chan", make([]byte, 16)))
}

func u32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }

func fullBox(typ string, version byte, flags uint32, body ...[]byte) []byte {
	return mkBox(typ, append([][]byte{u32(uint32(version)<<24 | flags)}, body...)...)
}

// specs returns the tracks of a shape, before the layout.
func specs(t testing.TB, c clip, s shape) []*trackSpec {
	t.Helper()
	v := &trackSpec{id: 1, handler: "vide", timescale: 90000, entries: [][]byte{sampleEntry(t, c.video[0].Config)}}
	for i, f := range c.video {
		v.samples = append(v.samples, lengthPrefixed(f.Data))
		v.ctts = append(v.ctts, int32(f.PTS-f.DTS))
		if i+1 < len(c.video) {
			v.stts = append(v.stts, [2]uint32{1, uint32(c.video[i+1].DTS - f.DTS)})
		}
	}
	v.stts = append(v.stts, [2]uint32{1, 3600})
	if s.vStts != nil {
		v.stts = s.vStts
	}
	if s.vCTS != nil {
		v.cttsV1 = true
		for i := range v.ctts {
			v.ctts[i] = s.vCTS(i)
		}
	}
	v.elst = s.vElst

	acfg := c.audio[0].Config
	a := &trackSpec{id: 2, handler: "soun", timescale: 48000, stts: [][2]uint32{{uint32(len(c.audio)), 1024}}}
	if s.sound == 0 {
		a.entries = [][]byte{sampleEntry(t, acfg)}
	} else {
		a.entries = [][]byte{qtSoundEntry(t, acfg, s.sound, s.wave, s.noEsds)}
	}
	for _, f := range c.audio {
		a.samples = append(a.samples, f.Data[0])
	}
	out := []*trackSpec{v, a}
	if s.tmcd {
		entry := mkBox("tmcd", make([]byte, 6), []byte{0, 1}, make([]byte, 8), u32(25), u32(1), []byte{25, 0})
		out = append(out, &trackSpec{
			id: 3, handler: "tmcd", timescale: 25, entries: [][]byte{entry},
			samples: [][]byte{u32(0)}, stts: [][2]uint32{{1, 150}},
		})
	}
	for _, tr := range out {
		n := len(tr.samples)
		if s.runs && n > 4 {
			tr.chunks = []int{1, 1}
			left := n - 2
			for ; left >= 5; left -= 5 {
				tr.chunks = append(tr.chunks, 5)
			}
			for ; left > 0; left-- {
				tr.chunks = append(tr.chunks, 1)
			}
		} else {
			for range n {
				tr.chunks = append(tr.chunks, 1)
			}
		}
		for _, smp := range tr.samples {
			tr.sizes = append(tr.sizes, uint32(len(smp)))
		}
	}
	return out
}

func (tr *trackSpec) trak(s shape) []byte {
	tkhd := fullBox("tkhd", 0, 3, u32(0), u32(0), u32(tr.id), u32(0), u32(0), make([]byte, 8),
		make([]byte, 8), make([]byte, 36), u32(0), u32(0))
	mdhd := fullBox("mdhd", 0, 0, u32(0), u32(0), u32(tr.timescale), u32(0), []byte{0x55, 0xc4, 0, 0})
	hdlr := fullBox("hdlr", 0, 0, u32(0), []byte(tr.handler), make([]byte, 12), []byte{0})
	var mhd []byte
	switch tr.handler {
	case "vide":
		mhd = fullBox("vmhd", 0, 1, make([]byte, 8))
	case "soun":
		mhd = fullBox("smhd", 0, 0, make([]byte, 4))
	}
	dinf := mkBox("dinf", fullBox("dref", 0, 0, u32(1), fullBox("url ", 0, 1)))

	stsd := fullBox("stsd", 0, 0, append([][]byte{u32(uint32(len(tr.entries)))}, tr.entries...)...)
	var stts []byte
	for _, e := range tr.stts {
		stts = append(append(stts, u32(e[0])...), u32(e[1])...)
	}
	tables := [][]byte{stsd, fullBox("stts", 0, 0, u32(uint32(len(tr.stts))), stts)}
	if tr.ctts != nil {
		var ctts []byte
		for _, o := range tr.ctts {
			ctts = append(append(ctts, u32(1)...), u32(uint32(o))...)
		}
		ver := byte(0)
		if tr.cttsV1 {
			ver = 1
		}
		tables = append(tables, fullBox("ctts", ver, 0, u32(uint32(len(tr.ctts))), ctts))
	}
	var stsc []byte
	runs := uint32(0)
	for i, n := range tr.chunks {
		if i == 0 || n != tr.chunks[i-1] {
			stsc = append(append(append(stsc, u32(uint32(i+1))...), u32(uint32(n))...), u32(1)...)
			runs++
		}
	}
	tables = append(tables, fullBox("stsc", 0, 0, u32(runs), stsc))
	if tr.stz2 {
		sz := make([]byte, 0, 2*len(tr.sizes))
		for _, n := range tr.sizes {
			sz = binary.BigEndian.AppendUint16(sz, uint16(n))
		}
		tables = append(tables, fullBox("stz2", 0, 0, []byte{0, 0, 0, 16}, u32(uint32(len(tr.sizes))), sz))
	} else if tr.uniform > 0 {
		tables = append(tables, fullBox("stsz", 0, 0, u32(tr.uniform), u32(tr.count)))
	} else {
		sz := make([]byte, 0, 4*len(tr.sizes))
		for _, n := range tr.sizes {
			sz = append(sz, u32(n)...)
		}
		tables = append(tables, fullBox("stsz", 0, 0, u32(0), u32(uint32(len(tr.sizes))), sz))
	}
	var co []byte
	for _, o := range tr.offsets {
		if s.co64 {
			co = binary.BigEndian.AppendUint64(co, o)
		} else {
			co = append(co, u32(uint32(o))...)
		}
	}
	if s.co64 {
		tables = append(tables, fullBox("co64", 0, 0, u32(uint32(len(tr.offsets))), co))
	} else {
		tables = append(tables, fullBox("stco", 0, 0, u32(uint32(len(tr.offsets))), co))
	}
	minf := mkBox("minf", mhd, dinf, mkBox("stbl", tables...))
	kids := [][]byte{tkhd}
	if tr.elst != nil {
		ver := byte(0)
		for _, e := range tr.elst {
			if e.MediaTime > math.MaxInt32 || e.SegmentDuration > math.MaxUint32 {
				ver = 1
			}
		}
		var es []byte
		for _, e := range tr.elst {
			if ver == 1 {
				es = binary.BigEndian.AppendUint64(es, e.SegmentDuration)
				es = binary.BigEndian.AppendUint64(es, uint64(e.MediaTime))
			} else {
				es = append(append(es, u32(uint32(e.SegmentDuration))...), u32(uint32(e.MediaTime))...)
			}
			es = append(es, 0, 1, 0, 0)
		}
		kids = append(kids, mkBox("edts", fullBox("elst", ver, 0, u32(uint32(len(tr.elst))), es)))
	}
	return mkBox("trak", append(kids, mkBox("mdia", mdhd, hdlr, minf))...)
}

func moovBox(tracks []*trackSpec, s shape) []byte {
	mvhd := fullBox("mvhd", 0, 0, u32(0), u32(0), u32(1000), u32(6000), u32(0x00010000), []byte{1, 0},
		make([]byte, 10), make([]byte, 36), make([]byte, 24), u32(uint32(len(tracks)+1)))
	kids := make([][]byte, 0, 1+len(tracks))
	kids = append(kids, mvhd)
	for _, tr := range tracks {
		kids = append(kids, tr.trak(s))
	}
	return mkBox("moov", kids...)
}

// build writes a synthetic H.264+AAC progressive file of the given shape.
func build(t testing.TB, c clip, s shape) []byte {
	t.Helper()
	tracks := specs(t, c, s)
	// The chunks interleave: chunk k of every track, in track order.
	var payload [][]byte
	var order [][2]int // (track, chunk) of each payload piece
	next := make([]int, len(tracks))
	for more := true; more; {
		more = false
		for k, tr := range tracks {
			ch := len(tr.offsets)
			if ch >= len(tr.chunks) {
				continue
			}
			more = true
			var piece []byte
			for range tr.chunks[ch] {
				piece = append(piece, tr.samples[next[k]]...)
				next[k]++
			}
			payload = append(payload, piece)
			order = append(order, [2]int{k, ch})
			tr.offsets = append(tr.offsets, 0)
		}
	}
	ftyp := mkBox("ftyp", []byte("isom"), u32(0x200), []byte("isomiso2avc1mp41"))
	mdatHdr := 8
	if s.mdat64 {
		mdatHdr = 16
	}
	moovLen := len(moovBox(tracks, s))
	start := len(ftyp) + mdatHdr
	if s.moovFirst {
		start += moovLen
	}
	pos := uint64(start)
	for i, p := range payload {
		tracks[order[i][0]].offsets[order[i][1]] = pos
		pos += uint64(len(p))
	}
	if s.hook != nil {
		s.hook(tracks)
	}
	moov := moovBox(tracks, s)
	data := bytes.Join(payload, nil)
	var mdat []byte
	if s.mdat64 {
		mdat = append(append(u32(1), "mdat"...), binary.BigEndian.AppendUint64(nil, uint64(16+len(data)))...)
		mdat = append(mdat, data...)
	} else {
		mdat = mkBox("mdat", data)
	}
	if s.moovFirst {
		return bytes.Join([][]byte{ftyp, moov, mdat}, nil)
	}
	return bytes.Join([][]byte{ftyp, mdat, moov}, nil)
}

// --- Reading. ---

func open(t testing.TB, b []byte, opt fmp4.FileOptions) *fmp4.File {
	t.Helper()
	f, err := fmp4.OpenFile(bytes.NewReader(b), int64(len(b)), opt)
	require.NoError(t, err)
	return f
}

// readAll returns every frame of f and the error that ended it (nil for
// io.EOF).
func readAll(f *fmp4.File) ([]media.Frame, error) {
	var out []media.Frame
	for {
		fr, err := f.Next()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		out = append(out, fr)
	}
}

func readFrames(t testing.TB, b []byte) []media.Frame {
	t.Helper()
	frames, err := readAll(open(t, b, fmp4.FileOptions{}))
	require.NoError(t, err)
	return frames
}

// equalFrames checks two reads of one content: tracks, timestamps, flags,
// data and configs equal.
func equalFrames(t *testing.T, want, got []media.Frame) {
	t.Helper()
	require.Len(t, got, len(want))
	for i := range want {
		w, g := want[i], got[i]
		require.Equal(t, w.Track, g.Track, "frame %d Track", i)
		require.Equal(t, w.PTS, g.PTS, "frame %d PTS", i)
		require.Equal(t, w.DTS, g.DTS, "frame %d DTS", i)
		require.Equal(t, w.Key, g.Key, "frame %d Key", i)
		require.Equal(t, w.RASL, g.RASL, "frame %d RASL", i)
		require.Equal(t, w.Data, g.Data, "frame %d Data", i)
		require.True(t, w.Config.Equal(g.Config), "frame %d Config", i)
	}
}

// moovOf returns the moov box of a file and its payload offset.
func moovOf(t testing.TB, b []byte) []byte {
	t.Helper()
	for _, box := range topBoxes(t, b) {
		if string(box[4:8]) == "moov" {
			return box
		}
	}
	require.Fail(t, "no moov")
	return nil
}

// --- Tests. ---

func TestPatchSoundEntry(t *testing.T) {
	for _, tt := range []struct {
		file, asc string
		video     string
	}{
		{"h264_aac.mov", "1190", "avc1"},
		{"h265_aac.mov", "1230", "hvc1"},
	} {
		t.Run(tt.file, func(t *testing.T) {
			orig := moovOf(t, fixture(t, fixturePath(tt.file)))
			// Unpatched, mp4ff assumes 28 body bytes and fails on the
			// audio trak (Peers P1).
			kids := topBoxes(t, orig[8:])
			_, err := mp4.DecodeBox(0, bytes.NewReader(kids[2]))
			require.Error(t, err)

			m := bytes.Clone(orig)
			patched, refused, err := fmp4.PatchSoundEntries(m, 8)
			require.NoError(t, err)
			require.Empty(t, refused)
			require.Len(t, patched, 1)
			require.Len(t, m, len(orig))
			e := patched[0]
			assert.Equal(t, orig[:e[0]], m[:e[0]], "bytes before the sound entry")
			assert.Equal(t, orig[e[1]:], m[e[1]:], "bytes after the sound entry")

			var traks []*mp4.TrakBox
			for _, k := range topBoxes(t, m[8:]) {
				if string(k[4:8]) != "trak" {
					continue
				}
				box, err := mp4.DecodeBox(0, bytes.NewReader(k))
				require.NoError(t, err)
				traks = append(traks, box.(*mp4.TrakBox))
			}
			require.Len(t, traks, 2)
			v, a := traks[0].Mdia.Minf.Stbl, traks[1].Mdia.Minf.Stbl
			assert.Equal(t, tt.video, v.Stsd.Children[0].Type())
			require.NotNil(t, a.Stsd.Mp4a)
			require.NotNil(t, a.Stsd.Mp4a.Esds)
			dcd := a.Stsd.Mp4a.Esds.DecConfigDescriptor
			assert.Equal(t, byte(0x40), dcd.ObjectType)
			assert.Equal(t, tt.asc, hex.EncodeToString(dcd.DecSpecificInfo.DecConfig))
			for _, stbl := range []*mp4.StblBox{v, a} {
				assert.NotNil(t, stbl.Stts)
				assert.NotNil(t, stbl.Stsc)
				assert.NotNil(t, stbl.Stco)
				assert.NotNil(t, stbl.Stsz)
			}
			assert.NotNil(t, v.Ctts)
			assert.NotNil(t, v.Stss)
			for _, trak := range traks {
				require.NotNil(t, trak.Edts)
				assert.NotEmpty(t, trak.Edts.Elst)
			}
		})
	}

	c := loadClip(t)
	asc := c.audio[0].Config.ASC
	for _, s := range []shape{{sound: 1}, {sound: 1, wave: true}, {sound: 2}, {sound: 2, wave: true}} {
		t.Run(fmt.Sprintf("built v%d wave=%v", s.sound, s.wave), func(t *testing.T) {
			m := bytes.Clone(moovOf(t, build(t, c, s)))
			patched, refused, err := fmp4.PatchSoundEntries(m, 8)
			require.NoError(t, err)
			require.Empty(t, refused)
			require.Len(t, patched, 1)
			box, err := mp4.DecodeBox(0, bytes.NewReader(m))
			require.NoError(t, err)
			mp4a := box.(*mp4.MoovBox).Traks[1].Mdia.Minf.Stbl.Stsd.Mp4a
			require.NotNil(t, mp4a)
			require.NotNil(t, mp4a.Esds)
			assert.Equal(t, asc, mp4a.Esds.DecConfigDescriptor.DecSpecificInfo.DecConfig)
		})
	}

	t.Run("refused", func(t *testing.T) {
		for _, tt := range []struct {
			s      shape
			reason string
		}{
			{shape{sound: 1, wave: true, noEsds: true}, "track 2: mp4a sound description version 1 without esds"},
			{shape{sound: 2, noEsds: true}, "track 2: mp4a sound description version 2 without esds"},
			{shape{sound: 1, hook: func(tr []*trackSpec) {
				binary.BigEndian.PutUint16(tr[1].entries[0][16:], 3)
			}}, "track 2: mp4a sound description version 3 is not supported"},
			{shape{sound: 1, hook: func(tr []*trackSpec) {
				tr[1].entries[0] = mkBox("mp4a", tr[1].entries[0][8:8+28+8])
			}}, "track 2: mp4a sound description version 1 shorter than its fields"},
		} {
			b := build(t, c, tt.s)
			m := bytes.Clone(moovOf(t, b))
			patched, refused, err := fmp4.PatchSoundEntries(m, 8)
			require.NoError(t, err)
			require.Empty(t, patched)
			require.Equal(t, []string{tt.reason}, refused)
			f := open(t, b, fmp4.FileOptions{})
			assert.Equal(t, []string{tt.reason}, f.Skipped())
			assert.Equal(t, []media.Kind{media.KindVideo}, f.Kinds())
		}
	})
}

func TestFileMatchesTS(t *testing.T) {
	for _, tt := range []struct{ mp4, ts string }{
		{"h264_aac.mp4", "h264_aac.ts"},
		{"h264_aac_faststart.mp4", "h264_aac.ts"},
		{"h264_aac.mov", "h264_aac.ts"},
		{"h264_aac.m4v", "h264_aac.ts"},
		{"h265_aac.mov", "h265_aac51.ts"},
		{"h265_aac.mp4", "h265_aac51.ts"},
	} {
		t.Run(tt.mp4, func(t *testing.T) {
			fmp4test.MatchTS(t, fixturePath(tt.mp4), fixturePath(tt.ts))
		})
	}
}

func TestFileStructures(t *testing.T) {
	c := loadClip(t)
	ref := readFrames(t, build(t, c, shape{}))
	require.Len(t, ref, 150+283)
	assert.Equal(t, int64(0), ref[0].DTS)
	for _, tt := range []struct {
		name string
		s    shape
	}{
		{"moov first", shape{moovFirst: true}},
		{"co64", shape{co64: true}},
		{"three stsc runs", shape{runs: true}},
		{"three stsc runs, moov first, co64", shape{runs: true, moovFirst: true, co64: true}},
		{"sound v1 esds", shape{sound: 1}},
		{"sound v1 wave", shape{sound: 1, wave: true}},
		{"sound v2 esds", shape{sound: 2}},
		{"sound v2 wave", shape{sound: 2, wave: true}},
		{"tmcd track", shape{tmcd: true}},
		{"64-bit mdat", shape{mdat64: true}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := open(t, build(t, c, tt.s), fmp4.FileOptions{})
			got, err := readAll(f)
			require.NoError(t, err)
			equalFrames(t, ref, got)
			assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, f.Kinds())
			if tt.s.tmcd {
				assert.Equal(t, []string{`track 3: unsupported sample entry "tmcd"`}, f.Skipped())
			} else {
				assert.Empty(t, f.Skipped())
			}
			assert.Equal(t, fmp4.FileStats{}, f.Stats())
		})
	}
	// Three runs are three runs: the shape's stsc, read back.
	m := moovOf(t, build(t, c, shape{runs: true}))
	box, err := mp4.DecodeBox(0, bytes.NewReader(m))
	require.NoError(t, err)
	for _, trak := range box.(*mp4.MoovBox).Traks {
		assert.Len(t, trak.Mdia.Minf.Stbl.Stsc.Entries, 3)
	}
}

func TestFileEdits(t *testing.T) {
	c := loadClip(t)
	ref := readFrames(t, build(t, c, shape{}))
	for _, tt := range []struct {
		name    string
		elst    []mp4.ElstEntry
		ignored uint64
	}{
		{"empty then media time", []mp4.ElstEntry{{SegmentDuration: 21, MediaTime: -1}, {SegmentDuration: 6000, MediaTime: 7200}}, 0},
		{"a second edit", []mp4.ElstEntry{
			{SegmentDuration: 21, MediaTime: -1}, {SegmentDuration: 3000, MediaTime: 7200}, {SegmentDuration: 3000, MediaTime: 0},
		}, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := open(t, build(t, c, shape{vElst: tt.elst}), fmp4.FileOptions{})
			got, err := readAll(f)
			require.NoError(t, err)
			assert.Equal(t, tt.ignored, f.Stats().EditsIgnored)
			want := byTrack(ref, 0)
			gotV := byTrack(got, 0)
			require.Len(t, gotV, len(want))
			for i := range want {
				require.Equal(t, want[i].PTS-7200+1890, gotV[i].PTS, "frame %d PTS", i)
				require.Equal(t, want[i].DTS-7200+1890, gotV[i].DTS, "frame %d DTS", i)
			}
			equalFrames(t, byTrack(ref, 1), byTrack(got, 1))
			requireDTSOrder(t, got)
		})
	}
}

func TestFileNegativeCTS(t *testing.T) {
	c := loadClip(t)
	cto := func(i int) int32 { return int32((i%5)-2) * 3600 }
	f := open(t, build(t, c, shape{vCTS: cto, vStts: [][2]uint32{{150, 3600}}}), fmp4.FileOptions{})
	got, err := readAll(f)
	require.NoError(t, err)
	video := byTrack(got, 0)
	require.Len(t, video, 150)
	for i, fr := range video {
		require.Equal(t, int64(i)*3600-7200, fr.DTS, "frame %d DTS", i)
		require.Equal(t, int64(i)*3600+int64(cto(i)), fr.PTS, "frame %d PTS", i)
		require.GreaterOrEqual(t, fr.PTS, fr.DTS)
	}
	assert.Len(t, byTrack(got, 1), 283)
	assert.Equal(t, fmp4.FileStats{}, f.Stats())
}

func TestFileZeroDelta(t *testing.T) {
	c := loadClip(t)
	stts := [][2]uint32{{1, 0}, {149, 3600}}
	got := byTrack(readFrames(t, build(t, c, shape{vStts: stts})), 0)
	require.Len(t, got, 150)
	assert.Equal(t, got[0].DTS, got[1].DTS)
	assert.Equal(t, got[1].DTS+3600, got[2].DTS)
}

// fragFrames returns the frames NewDemuxer and Segment give over the
// fragments of a fragmented file.
func fragFrames(t *testing.T, b []byte, cache *media.ConfigCache) []media.Frame {
	t.Helper()
	init, frags := splitFile(t, b)
	d, err := fmp4.NewDemuxerWithCache(init, cache)
	require.NoError(t, err)
	var out []media.Frame
	for _, frag := range frags {
		frames, err := d.Segment(frag)
		require.NoError(t, err)
		out = append(out, frames...)
	}
	return out
}

// withVideoEdit returns a fragmented file with an edit list on its video
// track (track 1).
func withVideoEdit(t *testing.T, b []byte, entries []mp4.ElstEntry) []byte {
	t.Helper()
	init, frags := splitFile(t, b)
	in := decode(t, init).Init
	trak := in.Moov.Traks[0]
	require.Nil(t, trak.Edts)
	edts := &mp4.EdtsBox{}
	edts.AddChild(&mp4.ElstBox{Entries: entries})
	trak.AddChild(edts)
	return append(encodeInit(t, in), bytes.Join(frags, nil)...)
}

// withAbsoluteBase returns a fragmented file whose tfhd boxes give an
// explicit base data offset from the start of the file, as ffmpeg writes
// without default_base_moof, instead of default-base-is-moof.
func withAbsoluteBase(t *testing.T, b []byte) []byte {
	t.Helper()
	init, frags := splitFile(t, b)
	out := bytes.Clone(init)
	for _, frag := range frags {
		boxes := topBoxes(t, frag)
		require.Equal(t, "moof", string(boxes[0][4:8]))
		box, err := mp4.DecodeBox(0, bytes.NewReader(boxes[0]))
		require.NoError(t, err)
		moof := box.(*mp4.MoofBox)
		grow := uint64(8 * len(moof.Trafs))
		for _, traf := range moof.Trafs {
			traf.Tfhd.Flags = traf.Tfhd.Flags&^0x020000 | 0x000001
			traf.Tfhd.BaseDataOffset = uint64(len(out))
			for _, trun := range traf.Truns {
				trun.DataOffset += int32(grow)
			}
		}
		var buf bytes.Buffer
		require.NoError(t, moof.Encode(&buf))
		require.Equal(t, uint64(len(boxes[0]))+grow, uint64(buf.Len()))
		out = append(out, buf.Bytes()...)
		out = append(out, bytes.Join(boxes[1:], nil)...)
	}
	return out
}

func TestFileFragmented(t *testing.T) {
	b := fixture(t, fragPath)
	want := fragFrames(t, b, nil)
	require.Len(t, want, 150+283)

	t.Run("as the fragment demuxer", func(t *testing.T) {
		f := open(t, b, fmp4.FileOptions{})
		got, err := readAll(f)
		require.NoError(t, err)
		equalFrames(t, want, got)
		assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, f.Kinds())
		assert.Equal(t, fmp4.FileStats{}, f.Stats())
	})

	t.Run("leading empty edit", func(t *testing.T) {
		eb := withVideoEdit(t, b, []mp4.ElstEntry{{SegmentDuration: 21, MediaTime: -1}, {SegmentDuration: 6000, MediaTime: 0}})
		got, err := readAll(open(t, eb, fmp4.FileOptions{}))
		require.NoError(t, err)
		wv, gv := byTrack(want, 0), byTrack(got, 0)
		require.Len(t, gv, len(wv))
		for i := range wv {
			require.Equal(t, wv[i].PTS+1890, gv[i].PTS, "frame %d PTS", i)
			require.Equal(t, wv[i].DTS+1890, gv[i].DTS, "frame %d DTS", i)
		}
		equalFrames(t, byTrack(want, 1), byTrack(got, 1))
		// Within each fragment the frames are re-merged in DTS order.
		requireDTSOrderPerTrack(t, got)
	})

	t.Run("absolute base data offsets", func(t *testing.T) {
		got, err := readAll(open(t, withAbsoluteBase(t, b), fmp4.FileOptions{}))
		require.NoError(t, err)
		equalFrames(t, want, got)
	})
}

func requireDTSOrderPerTrack(t *testing.T, frames []media.Frame) {
	t.Helper()
	last := map[int]int64{}
	for i, f := range frames {
		if l, ok := last[f.Track]; ok {
			require.GreaterOrEqual(t, f.DTS, l, "frame %d", i)
		}
		last[f.Track] = f.DTS
	}
}

func TestFileCacheShared(t *testing.T) {
	first := func(t *testing.T, f *fmp4.File) []*media.TrackConfig {
		t.Helper()
		frames, err := readAll(f)
		require.NoError(t, err)
		cfgs := make([]*media.TrackConfig, len(f.Kinds()))
		for _, fr := range frames {
			if cfgs[fr.Track] == nil {
				cfgs[fr.Track] = fr.Config
			}
		}
		return cfgs
	}
	for _, name := range []string{"h264_aac.mp4", "h264_aac_frag.mp4"} {
		t.Run(name, func(t *testing.T) {
			b := fixture(t, fixturePath(name))
			cache := &media.ConfigCache{}
			one := first(t, open(t, b, fmp4.FileOptions{Cache: cache}))
			two := first(t, open(t, b, fmp4.FileOptions{Cache: cache}))
			own := first(t, open(t, b, fmp4.FileOptions{}))
			for k := range one {
				assert.Same(t, one[k], two[k], "track %d", k)
				assert.NotSame(t, one[k], own[k], "track %d", k)
				assert.True(t, one[k].Equal(own[k]))
			}
		})
	}
	// The fragment demuxer built on the same cache hands out the same
	// pointers too.
	b := fixture(t, fragPath)
	cache := &media.ConfigCache{}
	frames, err := readAll(open(t, b, fmp4.FileOptions{Cache: cache}))
	require.NoError(t, err)
	seg := fragFrames(t, b, cache)
	assert.Same(t, frames[0].Config, seg[0].Config)
}

// readerAt is a sparse file: b, then zeros. It counts what is read through
// it.
type readerAt struct {
	b      []byte
	maxLen int
	reads  int
	fail   int64 // reads at or past this offset fail; 0: none
}

func (r *readerAt) ReadAt(p []byte, off int64) (int, error) {
	r.maxLen = max(r.maxLen, len(p))
	if r.fail > 0 && off+int64(len(p)) > r.fail {
		return 0, errors.New("disk on fire")
	}
	r.reads++
	clear(p)
	if off < int64(len(r.b)) {
		copy(p, r.b[off:])
	}
	return len(p), nil
}

// TestFileIdleSteps pins FileOptions.IdleSteps: after that many steps in a
// row without a frame (an empty sample, a fragment read), Next returns
// ErrIdle and the next call goes on; the frames are those of a read
// without it.
func TestFileIdleSteps(t *testing.T) {
	c := loadClip(t)
	idleRead := func(t *testing.T, b []byte, steps int) (frames []media.Frame, idles int) {
		t.Helper()
		f := open(t, b, fmp4.FileOptions{IdleSteps: steps})
		for {
			fr, err := f.Next()
			switch {
			case errors.Is(err, fmp4.ErrIdle):
				idles++
				continue
			case errors.Is(err, io.EOF):
				return frames, idles
			}
			require.NoError(t, err)
			frames = append(frames, fr)
		}
	}
	// The first 20 video and 40 audio samples empty, dropped: about 60
	// steps in a row without a frame.
	b := build(t, c, shape{hook: func(tr []*trackSpec) {
		for i := range 40 {
			tr[0].sizes[i/2], tr[1].sizes[i] = 0, 0
		}
	}})
	want := readFrames(t, b)
	got, idles := idleRead(t, b, 1)
	equalFrames(t, want, got)
	assert.GreaterOrEqual(t, idles, 1)
	got, idles = idleRead(t, b, 8)
	equalFrames(t, want, got)
	assert.Positive(t, idles, "a run of 60 empty samples passes 8 steps")
	got, idles = idleRead(t, b, 1000)
	equalFrames(t, want, got)
	assert.Zero(t, idles)
	// A fragmented file: each fragment read is a step without a frame.
	b = fixture(t, fragPath)
	_, frags := splitFile(t, b)
	want = readFrames(t, b)
	got, idles = idleRead(t, b, 1)
	equalFrames(t, want, got)
	assert.GreaterOrEqual(t, idles, len(frags))
}

func TestFileHostile(t *testing.T) {
	c := loadClip(t)
	openErr := func(t *testing.T, b []byte) error {
		t.Helper()
		f, err := fmp4.OpenFile(bytes.NewReader(b), int64(len(b)), fmp4.FileOptions{})
		require.Error(t, err)
		require.Nil(t, f)
		return err
	}
	ftyp := mkBox("ftyp", []byte("isom"), u32(0))

	t.Run("no moov", func(t *testing.T) {
		err := openErr(t, append(bytes.Clone(ftyp), mkBox("mdat", make([]byte, 100))...))
		assert.EqualError(t, err, "fmp4: file: no moov box")
		assert.EqualError(t, openErr(t, nil), "fmp4: file: no moov box")
	})

	t.Run("moov over MaxMoovBytes", func(t *testing.T) {
		b := append(bytes.Clone(ftyp), append(u32(fmp4.MaxMoovBytes+1), "moov"...)...)
		r := &readerAt{b: b}
		_, err := fmp4.OpenFile(r, 1<<40, fmp4.FileOptions{})
		require.Error(t, err)
		assert.Contains(t, err.Error(), fmt.Sprintf("is %d bytes, want at most %d", fmp4.MaxMoovBytes+1, fmp4.MaxMoovBytes))
		assert.LessOrEqual(t, r.maxLen, 4096, "only box headers are read, through a window")
		// A 64-bit size too.
		b = append(bytes.Clone(ftyp), append(append(u32(1), "moov"...), binary.BigEndian.AppendUint64(nil, 1<<40)...)...)
		_, err = fmp4.OpenFile(&readerAt{b: b}, 1<<41, fmp4.FileOptions{})
		require.ErrorContains(t, err, "want at most 67108864")
	})

	t.Run("4 GiB sample", func(t *testing.T) {
		b := build(t, c, shape{hook: func(tr []*trackSpec) { tr[0].sizes[0] = 0xFFFFFFFF }})
		require.Less(t, len(b), 1<<20)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		f := open(t, b, fmp4.FileOptions{})
		frames, err := readAll(f)
		runtime.ReadMemStats(&after)
		require.NoError(t, err)
		assert.Equal(t, []string{"track 1: sample 1 is 4294967295 bytes, want at most 33554432"}, f.Skipped())
		assert.Len(t, frames, 283)
		assert.Less(t, after.TotalAlloc-before.TotalAlloc, uint64(16<<20), "nothing of the sample's size is allocated")
		// A uniform size too.
		b = build(t, c, shape{hook: func(tr []*trackSpec) { tr[1].uniform, tr[1].count = fmp4.MaxSampleBytes+1, 283 }})
		f = open(t, b, fmp4.FileOptions{})
		assert.Equal(t, []string{"track 2: sample 1 is 33554433 bytes, want at most 33554432"}, f.Skipped())
	})

	t.Run("skipped tracks", func(t *testing.T) {
		for _, tt := range []struct {
			name   string
			hook   func(tr []*trackSpec)
			reason string
		}{
			{
				"stts and stsz differ", func(tr []*trackSpec) { tr[0].stts = append(tr[0].stts, [2]uint32{2, 3600}) },
				"track 1: stts times 152 samples, stsz sizes 150",
			},
			{"no sample", func(tr []*trackSpec) {
				tr[0].sizes, tr[0].stts, tr[0].ctts, tr[0].chunks, tr[0].offsets = nil, nil, nil, nil, nil
			}, "track 1: no samples"},
			{
				"two sample descriptions", func(tr []*trackSpec) { tr[0].entries = append(tr[0].entries, tr[0].entries[0]) },
				"track 1: 2 sample descriptions, want one",
			},
			{"stz2", func(tr []*trackSpec) { tr[0].stz2 = true }, "track 1: compact sample sizes (stz2) are not supported"},
			{
				"stsc and stco differ", func(tr []*trackSpec) { tr[0].offsets = tr[0].offsets[:100] },
				"track 1: stsc and the chunk offsets hold 100 samples, stsz sizes 150",
			},
			{"stsc run past the chunks", func(tr []*trackSpec) {
				tr[0].chunks = []int{1, 1, 5, 5, 1}
				tr[0].offsets = tr[0].offsets[:2]
			}, "track 1: stsc run 3 starts at chunk 5, out of order or past the 2 chunks"},
			{
				"stsc not from chunk 1", func(tr []*trackSpec) { tr[0].chunks = nil; tr[0].offsets = nil },
				"track 1: 0 stsc runs over 0 chunks",
			},
			{
				"stsc gives fewer samples", func(tr []*trackSpec) { tr[0].chunks[0] = 2 },
				"track 1: stsc and the chunk offsets hold 151 samples, stsz sizes 150",
			},
			{"decode times out of range", func(tr []*trackSpec) {
				tr[0].uniform, tr[0].count = 1, 0xFFFFFFFF
				tr[0].stts = [][2]uint32{{0xFFFFFFFF, 0xFFFFFFFF}}
				tr[0].ctts, tr[0].chunks, tr[0].offsets = nil, []int{0xFFFFFFFF}, tr[0].offsets[:1]
			}, "track 1: decode times out of range"},
		} {
			t.Run(tt.name, func(t *testing.T) {
				f := open(t, build(t, c, shape{hook: tt.hook}), fmp4.FileOptions{})
				assert.Equal(t, []string{tt.reason}, f.Skipped())
				assert.Equal(t, []media.Kind{media.KindAudio}, f.Kinds())
				frames, err := readAll(f)
				require.NoError(t, err)
				assert.Len(t, frames, 283)
			})
		}
	})

	t.Run("no kept track", func(t *testing.T) {
		b := build(t, c, shape{hook: func(tr []*trackSpec) {
			tr[0].stz2 = true
			tr[1].entries = append(tr[1].entries, tr[1].entries[0])
		}})
		err := openErr(t, b)
		assert.EqualError(t, err, "fmp4: file: no supported track (track 1: compact sample sizes (stz2) are not supported; "+
			"track 2: 2 sample descriptions, want one)")
	})

	t.Run("many tracks", func(t *testing.T) {
		// A moov of empty traks: each one a skip reason, 28 bytes of error
		// text. More than 64 traks is refused from their count, whatever the
		// moov's size; up to 64, the error lists 8 reasons and counts the
		// rest (final review, finding 1).
		b := build(t, c, shape{})
		for _, n := range []int{63, 100_000} {
			err := openErr(t, withMoovChild(t, b, bytes.Repeat(mkBox("trak"), n)))
			assert.EqualError(t, err, fmt.Sprintf("fmp4: file: moov: %d tracks, want at most 64", n+2))
		}
		// 64 traks: the two good ones are kept, the 62 others skipped.
		f := open(t, withMoovChild(t, b, bytes.Repeat(mkBox("trak"), 62)), fmp4.FileOptions{})
		assert.Len(t, f.Skipped(), 62)
		assert.Len(t, f.Kinds(), 2)
		// 64 traks, none kept.
		only := append(bytes.Clone(ftyp), mkBox("moov", bytes.Repeat(mkBox("trak"), 64))...)
		err := openErr(t, only)
		assert.Less(t, len(err.Error()), 1<<10)
		assert.True(t, strings.HasPrefix(err.Error(), "fmp4: file: no supported track ("), err.Error())
		assert.True(t, strings.HasSuffix(err.Error(), "; and 56 more)"), err.Error())
		assert.Equal(t, 8, strings.Count(err.Error(), "; "), "8 reasons, then the count: %s", err)
		// The Demuxer of an init segment lists its reasons the same way.
		_, err = fmp4.NewDemuxer(only)
		require.Error(t, err)
		assert.Less(t, len(err.Error()), 1<<10)
		assert.True(t, strings.HasSuffix(err.Error(), "; and 56 more)"), err.Error())
	})

	t.Run("sample past the end", func(t *testing.T) {
		b := build(t, c, shape{moovFirst: true, hook: func(tr []*trackSpec) { tr[0].offsets[149] = 1 << 30 }})
		f := open(t, b, fmp4.FileOptions{})
		frames, err := readAll(f)
		require.Error(t, err)
		assert.Regexp(t, `^fmp4: file: track 1: sample 150 \(\d+ bytes at 1073741824\) is past the end of the file$`, err.Error())
		assert.Len(t, byTrack(frames, 0), 149)
		_, again := f.Next()
		assert.Equal(t, err, again)
	})

	t.Run("truncated moov", func(t *testing.T) {
		b := build(t, c, shape{})
		err := openErr(t, b[:len(b)-100])
		assert.Contains(t, err.Error(), `box "moov"`)
		m := moovOf(t, b)
		// A child of moov past its parent's end.
		cut := bytes.Clone(b)
		i := len(b) - len(m)
		binary.BigEndian.PutUint32(cut[i+8:], uint32(len(m)))
		assert.Contains(t, openErr(t, cut).Error(), "fmp4: file: moov: ")
	})

	t.Run("read errors", func(t *testing.T) {
		b := build(t, c, shape{moovFirst: true})
		m := moovOf(t, b)
		_, err := fmp4.OpenFile(&readerAt{b: b, fail: int64(len(m))}, int64(len(b)), fmp4.FileOptions{})
		assert.ErrorContains(t, err, "disk on fire")
		f, err := fmp4.OpenFile(&readerAt{b: b, fail: int64(len(b) - 1000)}, int64(len(b)), fmp4.FileOptions{})
		require.NoError(t, err)
		_, err = readAll(f)
		assert.ErrorContains(t, err, "disk on fire")
		_, err = fmp4.OpenFile(bytes.NewReader(b), -1, fmp4.FileOptions{})
		assert.ErrorContains(t, err, "negative size")
	})

	t.Run("bad boxes", func(t *testing.T) {
		for _, b := range [][]byte{
			append(bytes.Clone(ftyp), 0, 0, 0),                      // a header cut short
			append(bytes.Clone(ftyp), append(u32(4), "free"...)...), // a size below its header
			append(bytes.Clone(ftyp), append(u32(1), "free"...)...), // a large size cut short
		} {
			openErr(t, b)
		}
	})

	t.Run("hostile fragments", func(t *testing.T) {
		b := fixture(t, fragPath)
		init, frags := splitFile(t, b)
		for _, tt := range []struct {
			name string
			file []byte
		}{
			{"bad fragment", append(bytes.Clone(init), mkBox("moof", mkBox("traf"))...)},
			{"fragment cut short", append(bytes.Clone(init), frags[0][:len(frags[0])-10]...)},
			{"trailing bytes", append(append(bytes.Clone(init), frags[0]...), 0, 0)},
			{"fragment going back", bytes.Join([][]byte{init, frags[1], frags[0]}, nil)},
			{"bad box after the moof", bytes.Join([][]byte{init, frags[0], frags[1][:8+4], {0, 0, 0, 4}}, nil)},
		} {
			t.Run(tt.name, func(t *testing.T) {
				_, err := readAll(open(t, tt.file, fmp4.FileOptions{}))
				require.Error(t, err)
				assert.Contains(t, err.Error(), "fmp4: file: ")
			})
		}
		// No moof and no sample in the moov: an empty pass, refused at open.
		for _, b := range [][]byte{init, append(bytes.Clone(init), mkBox("free")...), append(bytes.Clone(init), mkBox("moof")[:6]...)} {
			_, err := fmp4.OpenFile(bytes.NewReader(b), int64(len(b)), fmp4.FileOptions{})
			require.Error(t, err)
		}
		_, err := fmp4.OpenFile(bytes.NewReader(init), int64(len(init)), fmp4.FileOptions{})
		assert.EqualError(t, err, "fmp4: file: fragmented file without a sample in its moov or a moof")
	})
}
