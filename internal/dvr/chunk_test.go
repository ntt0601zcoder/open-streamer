package dvr

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testWall is the wall of period 0's anchor, in Unix microseconds.
const testWall = int64(1_700_000_000_000_000)

// faultFS wraps the real file system: fail, when set, is asked before every call with its operation ("open",
// "rename", "remove", "mkdir", "readdir", "syncdir", "write", "sync", "truncate", "stat", "readat") and the file's
// name, and a non-nil error fails that call with a path in it; reads counts ReadAt calls by file extension.
type faultFS struct {
	fail  func(op, name string) error
	reads map[string]int
}

func newFaultFS() *faultFS { return &faultFS{reads: map[string]int{}} }

func (f *faultFS) hook(op, name string) error {
	if f.fail == nil {
		return nil
	}
	if err := f.fail(op, name); err != nil {
		return &fs.PathError{Op: op, Path: name, Err: err}
	}
	return nil
}

func (f *faultFS) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	if err := f.hook("open", name); err != nil {
		return nil, err
	}
	fl, err := osFiles.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &faultFile{file: fl, fs: f, name: name}, nil
}

func (f *faultFS) Rename(old, new string) error {
	if err := f.hook("rename", new); err != nil {
		return &os.LinkError{Op: "rename", Old: old, New: new, Err: errors.Unwrap(err)}
	}
	return osFiles.Rename(old, new)
}

func (f *faultFS) Remove(name string) error {
	if err := f.hook("remove", name); err != nil {
		return err
	}
	return osFiles.Remove(name)
}

func (f *faultFS) MkdirAll(dir string, perm os.FileMode) error {
	if err := f.hook("mkdir", dir); err != nil {
		return err
	}
	return osFiles.MkdirAll(dir, perm)
}

func (f *faultFS) ReadDir(dir string) ([]os.DirEntry, error) {
	if err := f.hook("readdir", dir); err != nil {
		return nil, err
	}
	return osFiles.ReadDir(dir)
}

func (f *faultFS) SyncDir(dir string) error {
	if err := f.hook("syncdir", dir); err != nil {
		return err
	}
	return osFiles.SyncDir(dir)
}

type faultFile struct {
	file
	fs   *faultFS
	name string
}

func (f *faultFile) Write(b []byte) (int, error) {
	if err := f.fs.hook("write", f.name); err != nil {
		return 0, err
	}
	return f.file.Write(b)
}

func (f *faultFile) ReadAt(b []byte, off int64) (int, error) {
	f.fs.reads[filepath.Ext(f.name)]++
	if err := f.fs.hook("readat", f.name); err != nil {
		return 0, err
	}
	return f.file.ReadAt(b, off)
}

func (f *faultFile) Sync() error {
	if err := f.fs.hook("sync", f.name); err != nil {
		return err
	}
	return f.file.Sync()
}

func (f *faultFile) Truncate(size int64) error {
	if err := f.fs.hook("truncate", f.name); err != nil {
		return err
	}
	return f.file.Truncate(size)
}

func (f *faultFile) Stat() (os.FileInfo, error) {
	if err := f.fs.hook("stat", f.name); err != nil {
		return nil, err
	}
	return f.file.Stat()
}

// failOn returns a fail hook that fails op on files whose name ends with suffix.
func failOn(op, suffix string, err error) func(string, string) error {
	return func(o, name string) error {
		if o == op && strings.HasSuffix(name, suffix) {
			return err
		}
		return nil
	}
}

func testPeriod(id uint32) periodRec {
	return periodRec{ID: id, Session: uint64(id), WallUS: testWall + int64(id)*3_600_000_000, Target: 180000}
}

func videoTrack(period uint32, track int) trackRec {
	return trackRec{Period: period, Track: track, Kind: "video", Codec: "avc1.64001f", H264: true, Scale: 90000, Width: 1280, Height: 720}
}

func audioTrack(track int) trackRec {
	return trackRec{Period: 0, Track: track, Kind: "audio", Codec: "mp4a.40.2", Scale: 48000, Rate: 48000, Chans: 2}
}

func randBytes(rng *rand.Rand, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rng.Uint32())
	}
	return b
}

// testSeg is segment seq of a chunk whose first segment is first: 2 s from stream time 0 at first, with a v0 part
// on track 0 and an a0 part on track 1, each part's n its index in the chunk.
func testSeg(first, seq uint64, period uint32) segRec {
	i := int64(seq - first)
	return segRec{
		Seq: seq, Period: period, Start: i * 180000, Dur: 180000, End: (i + 1) * 180000,
		Parts: []partRec{
			{Track: 0, N: uint64(i), R: "v0", Earliest: uint64(i * 180000), Dur: 180000},
			{Track: 1, N: uint64(i), R: "a0", Earliest: uint64(i * 96000), Dur: 96000},
		},
	}
}

// fixture is what a test wrote into a chunk.
type fixture struct {
	tracks []trackRec
	inits  [][]byte
	segs   []segRec
	parts  [][][]byte
}

// writeChunk creates chunk 0 in dir with period 0, tracks 0 (video) and 1 (audio) with inits of 700 bytes, and n
// segments of testSeg with parts of random sizes; it syncs after the segments named in syncAfter. The chunk is
// left open.
func writeChunk(t testing.TB, dir string, fsys fileOps, n int, syncAfter ...int) (*chunkWriter, *fixture) {
	t.Helper()
	rng := rand.New(rand.NewPCG(uint64(n), 7))
	w, err := createChunk(dir, 0, fsys)
	require.NoError(t, err)
	require.NoError(t, w.period(testPeriod(0)))
	fx := &fixture{}
	for _, tr := range []trackRec{videoTrack(0, 0), audioTrack(1)} {
		init := randBytes(rng, 700)
		k, err := w.track(tr, init)
		require.NoError(t, err)
		fx.tracks = append(fx.tracks, k)
		fx.inits = append(fx.inits, init)
	}
	for i := range n {
		parts := [][]byte{randBytes(rng, 200+rng.IntN(800)), randBytes(rng, 50+rng.IntN(200))}
		s, err := w.segment(testSeg(0, uint64(i), 0), parts)
		require.NoError(t, err)
		fx.segs = append(fx.segs, s)
		fx.parts = append(fx.parts, parts)
		for _, at := range syncAfter {
			if at == i {
				require.NoError(t, w.sync())
			}
		}
	}
	return w, fx
}

// readSpan reads a span from a chunk's .dat.
func readSpan(t testing.TB, dir string, id uint64, sp span) []byte {
	t.Helper()
	f, err := os.Open(filepath.Join(dir, chunkName(id, "dat")))
	require.NoError(t, err)
	defer f.Close()
	b := make([]byte, sp.Len)
	_, err = f.ReadAt(b, sp.Off)
	require.NoError(t, err)
	return b
}

func fileLen(t testing.TB, name string) int64 {
	t.Helper()
	fi, err := os.Stat(name)
	require.NoError(t, err)
	return fi.Size()
}

func exists(name string) bool {
	_, err := os.Lstat(name)
	return err == nil
}

func TestChunkName(t *testing.T) {
	assert.Equal(t, "00000000000000000042.dat", chunkName(42, "dat"))
	assert.Equal(t, "18446744073709551615.sum", chunkName(1<<64-1, "sum"))
}

func TestChunkWriteLoad(t *testing.T) {
	dir := t.TempDir()
	rng := rand.New(rand.NewPCG(1, 2))
	w, err := createChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.NoError(t, w.period(testPeriod(0)))
	require.NoError(t, w.period(testPeriod(1)))
	tracks := map[mapRef]trackRec{}
	inits := map[mapRef][]byte{}
	for _, tr := range []trackRec{videoTrack(0, 0), audioTrack(1), videoTrack(1, 0)} {
		init := randBytes(rng, 700)
		k, err := w.track(tr, init)
		require.NoError(t, err)
		assert.Equal(t, int64(700), k.Init.Len)
		tracks[mapRef{tr.Period, tr.Track}] = k
		inits[mapRef{tr.Period, tr.Track}] = init
	}
	segs := make([]segRec, 0, 50)
	parts := make([][][]byte, 0, 50)
	for i := range 50 {
		s := testSeg(0, uint64(i), 0)
		if i == 10 {
			s.Parts[1].Dur = 259200 // 5.4 s at 48 kHz
		}
		if i == 30 {
			s.Gaps = map[string]mapRef{"v1": {Period: 1, Track: 0}}
		}
		p := [][]byte{randBytes(rng, 1000+rng.IntN(1000)), randBytes(rng, 100+rng.IntN(100))}
		got, err := w.segment(s, p)
		require.NoError(t, err)
		segs = append(segs, got)
		parts = append(parts, p)
	}
	assert.Equal(t, w.size(), w.datLen+w.idxLen)
	next := counters{Seq: 50, Period: 2, Session: 2, N: map[int]uint64{0: 50, 1: 50}, Maps: map[string]mapRef{"v0": {0, 0}}}
	sum, err := w.seal(next)
	require.NoError(t, err)

	c, err := loadChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.Equal(t, uint64(0), c.id)
	assert.Equal(t, map[uint32]periodRec{0: testPeriod(0), 1: testPeriod(1)}, c.periods)
	assert.Equal(t, tracks, c.tracks)
	require.Equal(t, segs, c.segs)
	for m, k := range c.tracks {
		b := readSpan(t, dir, 0, k.Init)
		assert.Equal(t, inits[m], b)
		assert.Equal(t, k.Init.CRC, crc32.ChecksumIEEE(b))
	}
	for i, s := range c.segs {
		for j, p := range s.Parts {
			b := readSpan(t, dir, 0, p.Data)
			require.Equal(t, parts[i][j], b)
			require.Equal(t, p.Data.CRC, crc32.ChecksumIEEE(b))
		}
	}

	assert.Equal(t, formatVersion, sum.V)
	assert.Equal(t, uint64(0), sum.First)
	assert.Equal(t, uint64(49), sum.Last)
	assert.Equal(t, map[int][2]uint64{0: {0, 49}, 1: {0, 49}}, sum.Tracks)
	assert.Equal(t, []uint32{0, 1}, sum.Periods)
	assert.Equal(t, testWall, sum.FromUS)
	assert.Equal(t, testWall+100_000_000, sum.ToUS)
	assert.Equal(t, int64(5400), sum.MaxExtinfMS)
	assert.Equal(t, []rangeRec{{FromUS: testWall, ToUS: testWall + 100_000_000}}, sum.Ranges)
	assert.Empty(t, sum.End)
	assert.Equal(t, next, sum.Next)
	assert.Equal(t, fileLen(t, filepath.Join(dir, chunkName(0, "dat")))+fileLen(t, filepath.Join(dir, chunkName(0, "idx"))), sum.Bytes)

	read, err := readSummary(dir, 0, osFiles)
	require.NoError(t, err)
	assert.Equal(t, sum, read)

	// The chunk's own counters: what recovery would compute.
	f, err := os.Open(filepath.Join(dir, chunkName(0, "idx")))
	require.NoError(t, err)
	defer f.Close()
	ix, _, _, err := scan(f, fileLen(t, f.Name()), 0, -1, nil)
	require.NoError(t, err)
	assert.Equal(t, counters{
		Seq: 50, Period: 2, Session: 2, N: map[int]uint64{0: 50, 1: 50},
		Maps: map[string]mapRef{"v0": {0, 0}, "a0": {0, 1}, "v1": {1, 0}},
	}, ix.next())

	// A sealed writer refuses everything.
	assert.ErrorIs(t, w.period(testPeriod(5)), errClosed)
	_, err = w.seal(next)
	assert.ErrorIs(t, err, errClosed)
	w.abandon()
}

func TestChunkRanges(t *testing.T) {
	// walls returns a segment of period 0 from a to b seconds of stream time.
	const id = 7 // the chunk's first seq
	walls := func(seq uint64, a, b float64, gap string) segRec {
		s := testSeg(id, id+seq, 0)
		s.Start, s.End, s.Dur = int64(a*90000), int64(b*90000), int64((b-a)*90000)
		s.Gap = gap
		return s
	}
	write := func(t *testing.T, segs []segRec, end string, after []segRec) summary {
		t.Helper()
		dir := t.TempDir()
		w, err := createChunk(dir, id, osFiles)
		require.NoError(t, err)
		require.NoError(t, w.period(testPeriod(0)))
		_, err = w.track(videoTrack(0, 0), []byte("init-v"))
		require.NoError(t, err)
		_, err = w.track(audioTrack(1), []byte("init-a"))
		require.NoError(t, err)
		for _, s := range append(segs, after...) {
			_, err := w.segment(s, [][]byte{[]byte("v"), []byte("a")})
			require.NoError(t, err)
			if end != "" && s.Seq == segs[len(segs)-1].Seq {
				require.NoError(t, w.end(endRec{Session: 0, Reason: end}))
			}
		}
		sum, err := w.seal(counters{})
		require.NoError(t, err)

		// Recovery of the chunk with its summary lost gives the same summary, with the chunk's own counters.
		require.NoError(t, os.Remove(filepath.Join(dir, chunkName(id, "sum"))))
		again, ok, cut, err := recoverChunk(dir, id, osFiles)
		require.NoError(t, err)
		require.True(t, ok)
		require.False(t, cut)
		assert.Equal(t, sum.Last+1, again.Next.Seq)
		assert.Equal(t, sum.End, again.Next.End)
		again.Next = sum.Next
		assert.Equal(t, sum, again)
		return sum
	}
	us := func(s float64) int64 { return testWall + int64(s*1e6) }

	t.Run("a 5 s hole", func(t *testing.T) {
		sum := write(t, []segRec{walls(0, 0, 2, ""), walls(1, 2, 4, ""), walls(2, 9, 11, GapNoInput), walls(3, 11, 13, "")}, "", nil)
		assert.Equal(t, []rangeRec{{FromUS: us(0), ToUS: us(4)}, {FromUS: us(9), ToUS: us(13), Gap: GapNoInput}}, sum.Ranges)
		assert.Equal(t, us(0), sum.FromUS)
		assert.Equal(t, us(13), sum.ToUS)
	})
	t.Run("a 0.5 s hole", func(t *testing.T) {
		sum := write(t, []segRec{walls(0, 0, 2, ""), walls(1, 2.5, 4.5, "")}, "", nil)
		assert.Equal(t, []rangeRec{{FromUS: us(0), ToUS: us(4.5)}}, sum.Ranges)
	})
	t.Run("a hole with no reason stored", func(t *testing.T) {
		sum := write(t, []segRec{walls(0, 0, 2, ""), walls(1, 5, 7, "")}, "", nil)
		assert.Equal(t, []rangeRec{{FromUS: us(0), ToUS: us(2)}, {FromUS: us(5), ToUS: us(7), Gap: GapUnknown}}, sum.Ranges)
	})
	t.Run("a first segment after a gap of the chunk before", func(t *testing.T) {
		sum := write(t, []segRec{walls(0, 0, 2, GapServerDown)}, "", nil)
		assert.Equal(t, []rangeRec{{FromUS: us(0), ToUS: us(2), Gap: GapServerDown}}, sum.Ranges)
	})
	t.Run("walls that go back", func(t *testing.T) {
		sum := write(t, []segRec{walls(0, 0, 4, ""), walls(1, 1, 3, "")}, "", nil)
		assert.Equal(t, []rangeRec{{FromUS: us(0), ToUS: us(4)}}, sum.Ranges)
		assert.Equal(t, us(4), sum.ToUS)
	})
	t.Run("an end record last", func(t *testing.T) {
		sum := write(t, []segRec{walls(0, 0, 2, "")}, GapStreamStopped, nil)
		assert.Equal(t, GapStreamStopped, sum.End)
	})
	t.Run("an end record then a segment", func(t *testing.T) {
		sum := write(t, []segRec{walls(0, 0, 2, "")}, GapStreamStopped, []segRec{walls(1, 40, 42, GapStreamStopped)})
		assert.Empty(t, sum.End)
		assert.Equal(t, []rangeRec{{FromUS: us(0), ToUS: us(2)}, {FromUS: us(40), ToUS: us(42), Gap: GapStreamStopped}}, sum.Ranges)
	})
}

// writeNewer writes chunk id as a newer build would: a header of v 2 and a record of kind "z".
func writeNewer(t *testing.T, dir string, id uint64) {
	t.Helper()
	idx := append(frame(fmt.Appendf(nil, `{"t":"h","v":2,"first":%d}`, id)), frame([]byte(`{"t":"z","x":1}`))...)
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(id, "idx")), idx, 0o640))
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(id, "dat")), []byte("newer bytes"), 0o640))
}

// snapshot returns every file of dir and its bytes.
func snapshot(t testing.TB, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		require.NoError(t, err)
		out[e.Name()] = string(b)
	}
	return out
}

func TestChunkNewerVersion(t *testing.T) {
	dir := t.TempDir()
	writeNewer(t, dir, 0)
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(0, "sum.tmp")), []byte("partial"), 0o640))
	before := snapshot(t, dir)

	_, err := loadChunk(dir, 0, osFiles)
	assert.ErrorIs(t, err, errNewer)
	_, ok, cut, err := recoverChunk(dir, 0, osFiles)
	assert.ErrorIs(t, err, errNewer)
	assert.False(t, ok)
	assert.False(t, cut)
	assert.Equal(t, before, snapshot(t, dir), "nothing on disk changed")
	assert.False(t, exists(filepath.Join(dir, chunkName(0, "sum"))))

	// A newer header whose other fields do not decode or do not match is still a newer chunk, never torn.
	for _, body := range []string{`{"t":"h","v":2,"first":"a string now"}`, `{"t":"h","v":2,"first":99}`} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(0, "idx")), frame([]byte(body)), 0o640))
		before = snapshot(t, dir)
		_, err = loadChunk(dir, 0, osFiles)
		assert.ErrorIs(t, err, errNewer, body)
		_, _, _, err = recoverChunk(dir, 0, osFiles)
		assert.ErrorIs(t, err, errNewer, body)
		assert.Equal(t, before, snapshot(t, dir), body)
	}

	// A summary of a newer version.
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(7, "sum")), []byte(`{"v":2,"first":7,"last":9,"new":true}`), 0o640))
	_, err = readSummary(dir, 7, osFiles)
	assert.ErrorIs(t, err, errNewer)
}

func TestChunkTrackOnce(t *testing.T) {
	dir := t.TempDir()
	w, err := createChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.NoError(t, w.period(testPeriod(0)))
	require.NoError(t, w.period(testPeriod(0)), "a period already written is a no-op")
	m := mapRef{0, 0}
	assert.False(t, w.has(m))
	init := []byte("an init segment")
	k1, err := w.track(videoTrack(0, 0), init)
	require.NoError(t, err)
	assert.True(t, w.has(m))
	other := videoTrack(0, 0)
	other.Codec = "hvc1.1.6.L93.B0"
	k2, err := w.track(other, []byte("another init, longer than the first"))
	require.NoError(t, err)
	assert.Equal(t, k1, k2, "the record written stands")
	assert.Equal(t, int64(len(init)), w.datLen, "one copy of the init")
	_, err = w.segment(testSeg(0, 0, 0), [][]byte{[]byte("v"), []byte("a")})
	require.Error(t, err, "track 1 has no record")
	_, err = w.track(audioTrack(1), []byte("a"))
	require.NoError(t, err)
	_, err = w.segment(testSeg(0, 0, 0), [][]byte{[]byte("v"), []byte("a")})
	require.NoError(t, err)
	_, err = w.seal(counters{})
	require.NoError(t, err)

	c, err := loadChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.Len(t, c.tracks, 2)
	assert.Len(t, c.periods, 1)
	assert.Equal(t, k1, c.tracks[m])
}

func TestSealIsAtomic(t *testing.T) {
	dir := t.TempDir()
	ffs := newFaultFS()
	ffs.fail = failOn("rename", ".sum", syscall.ENOSPC)
	w, _ := writeChunk(t, dir, ffs, 3)
	_, err := w.seal(counters{})
	require.ErrorIs(t, err, syscall.ENOSPC)
	assert.NotContains(t, err.Error(), dir, "no path in an error")
	sum, tmp := filepath.Join(dir, chunkName(0, "sum")), filepath.Join(dir, chunkName(0, "sum.tmp"))
	assert.False(t, exists(sum))
	assert.False(t, exists(tmp))

	_, _, _, err = recoverChunk(dir, 0, ffs)
	require.ErrorIs(t, err, syscall.ENOSPC)
	assert.False(t, exists(sum))
	assert.False(t, exists(tmp))

	s, ok, cut, err := recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.False(t, cut, "the seal synced everything before the rename failed")
	assert.True(t, exists(sum))
	assert.False(t, exists(tmp))
	assert.Equal(t, uint64(2), s.Last)
}

func TestFilesAreNotExecutable(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix only: permission bits")
	}
	dir := t.TempDir()
	w, _ := writeChunk(t, dir, osFiles, 2)
	_, err := w.seal(counters{})
	require.NoError(t, err)
	for _, ext := range []string{"dat", "idx", "sum"} {
		fi, err := os.Stat(filepath.Join(dir, chunkName(0, ext)))
		require.NoError(t, err)
		perm := fi.Mode().Perm()
		assert.Zero(t, perm&^0o640, "%s is %v: no bit beyond 0640 (the umask may clear more)", ext, perm)
		assert.Equal(t, os.FileMode(0o600), perm&0o600, "%s is readable and writable by its owner", ext)
	}
}

func TestChunkWriterRefuses(t *testing.T) {
	dir := t.TempDir()
	w, _ := writeChunk(t, dir, osFiles, 2)
	size := w.size()
	two := [][]byte{[]byte("v"), []byte("a")}

	refused := func(s segRec, parts [][]byte) {
		t.Helper()
		_, err := w.segment(s, parts)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "dvr: chunk: ")
		assert.Equal(t, size, w.size(), "nothing was written")
	}
	refused(testSeg(0, 2, 0), [][]byte{[]byte("v")}) // a part without its bytes
	refused(testSeg(0, 5, 0), two)                   // not the next seq
	refused(testSeg(0, 2, 9), two)                   // no such period
	refused(segRec{Seq: 2, Period: 0}, nil)          // no part
	s := testSeg(0, 2, 0)
	s.Parts[1].Track = 0
	refused(s, two) // one track twice
	s = testSeg(0, 2, 0)
	s.Parts[0].N = 1
	refused(s, two) // n does not rise
	s = testSeg(0, 2, 0)
	s.Parts[0].R = "a0"
	refused(s, two) // an audio label on a video track
	s = testSeg(0, 2, 0)
	s.Parts[1].R = "v0"
	refused(s, two) // one label twice
	s = testSeg(0, 2, 0)
	s.Parts[0].R = "x1"
	refused(s, two) // not a label
	s = testSeg(0, 2, 0)
	s.DSeq = 3
	refused(s, two) // dseq does not follow
	s = testSeg(0, 2, 0)
	s.Gaps = map[string]mapRef{"v1": {Period: 0, Track: 7}}
	refused(s, two) // a map the chunk does not hold
	s = testSeg(0, 2, 0)
	s.Gaps = map[string]mapRef{"v0": {Period: 0, Track: 0}}
	refused(s, two) // a gap for a rendition with a part
	big := make([]partRec, 0, 20000)
	for i := range 20000 {
		big = append(big, partRec{Track: i})
	}
	refused(segRec{Seq: 2, Parts: big}, make([][]byte, len(big))) // tracks without records, and over 1 MiB

	_, err := w.track(trackRec{Period: 9, Track: 0, Kind: "video", Scale: 1}, nil)
	require.Error(t, err, "no such period")
	for _, k := range []trackRec{
		{Period: 0, Track: 2, Kind: "data", Scale: 1},
		{Period: 0, Track: 2, Kind: "video", Scale: 0},
		{Period: 0, Track: -1, Kind: "video", Scale: 1},
		{Period: 0, Track: maxTrack, Kind: "video", Scale: 1},
		{Period: 0, Track: 2, Kind: "video", Scale: 1, Codec: `avc1"><x`},
		{Period: 0, Track: 2, Kind: "video", Scale: 1, Width: -1},
	} {
		_, err := w.track(k, []byte("init"))
		require.Error(t, err, "%+v", k)
	}
	assert.Equal(t, size, w.size())

	// Still usable.
	got, err := w.segment(testSeg(0, 2, 0), two)
	require.NoError(t, err)
	assert.Equal(t, uint64(2), got.Seq)
	w.abandon()
	w.abandon()
}

func TestChunkWriterFails(t *testing.T) {
	for _, tc := range []struct {
		name string
		op   string
		ext  string
		call func(w *chunkWriter) error
	}{
		{"a part", "write", ".dat", func(w *chunkWriter) error {
			_, err := w.segment(testSeg(0, 1, 0), [][]byte{[]byte("v"), []byte("a")})
			return err
		}},
		{"a record", "write", ".idx", func(w *chunkWriter) error {
			_, err := w.segment(testSeg(0, 1, 0), [][]byte{[]byte("v"), []byte("a")})
			return err
		}},
		{"an init", "write", ".dat", func(w *chunkWriter) error {
			_, err := w.track(videoTrack(0, 5), []byte("init"))
			return err
		}},
		{"a track record", "write", ".idx", func(w *chunkWriter) error {
			_, err := w.track(audioTrack(5), []byte("init"))
			return err
		}},
		{"a period", "write", ".idx", func(w *chunkWriter) error { return w.period(testPeriod(4)) }},
		{"an end", "write", ".idx", func(w *chunkWriter) error { return w.end(endRec{Reason: GapDVROff}) }},
		{"the data sync", "sync", ".dat", func(w *chunkWriter) error { return w.sync() }},
		{"the marker", "write", ".idx", func(w *chunkWriter) error { return w.sync() }},
		{"the index sync", "sync", ".idx", func(w *chunkWriter) error { return w.sync() }},
		{"the directory sync", "syncdir", "", func(w *chunkWriter) error { return w.sync() }},
		{"a seal's sync", "sync", ".dat", func(w *chunkWriter) error {
			_, err := w.seal(counters{})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ffs := newFaultFS()
			w, _ := writeChunk(t, dir, ffs, 1)
			ffs.fail = failOn(tc.op, tc.ext, syscall.ENOSPC)
			err := tc.call(w)
			require.ErrorIs(t, err, syscall.ENOSPC)
			assert.True(t, strings.HasPrefix(err.Error(), "dvr: chunk: "), err.Error())
			assert.NotContains(t, err.Error(), dir)
			ffs.fail = nil
			if tc.name != "a seal's sync" {
				assert.ErrorIs(t, w.period(testPeriod(8)), errBroken, "the writer is unusable")
				_, err = w.track(videoTrack(0, 9), nil)
				assert.ErrorIs(t, err, errBroken)
				_, err = w.segment(testSeg(0, 1, 0), nil)
				assert.ErrorIs(t, err, errBroken)
				assert.ErrorIs(t, w.end(endRec{}), errBroken)
				assert.ErrorIs(t, w.sync(), errBroken)
				_, err = w.seal(counters{})
				assert.ErrorIs(t, err, errBroken)
			}
			w.abandon()
			// What was written in part is recovered.
			sum, ok, _, err := recoverChunk(dir, 0, osFiles)
			require.NoError(t, err)
			require.True(t, ok)
			assert.Equal(t, uint64(0), sum.First)
		})
	}
}

func TestCreateChunk(t *testing.T) {
	dir := t.TempDir()
	names := func() []string {
		entries, _ := os.ReadDir(dir)
		out := make([]string, 0, len(entries))
		for _, e := range entries {
			out = append(out, e.Name())
		}
		return out
	}
	for _, tc := range []struct{ op, ext string }{{"open", ".dat"}, {"open", ".idx"}, {"write", ".idx"}} {
		ffs := newFaultFS()
		ffs.fail = failOn(tc.op, tc.ext, syscall.ENOSPC)
		_, err := createChunk(dir, 0, ffs)
		require.ErrorIs(t, err, syscall.ENOSPC, "%s %s", tc.op, tc.ext)
		assert.NotContains(t, err.Error(), dir)
		assert.Empty(t, names(), "no file is left")
	}
	w, err := createChunk(dir, 0, osFiles)
	require.NoError(t, err)
	_, err = createChunk(dir, 0, osFiles)
	require.ErrorIs(t, err, fs.ErrExist, "a chunk that exists is refused")
	_, err = w.seal(counters{})
	require.Error(t, err, "a chunk without a segment is not sealed")
	w.abandon()
	assert.ElementsMatch(t, []string{chunkName(0, "dat"), chunkName(0, "idx")}, names())
}

func TestLoadChunkRefuses(t *testing.T) {
	dir := t.TempDir()
	w, _ := writeChunk(t, dir, osFiles, 3)
	_, err := w.seal(counters{})
	require.NoError(t, err)
	idx := filepath.Join(dir, chunkName(0, "idx"))

	f, err := os.OpenFile(idx, os.O_APPEND|os.O_WRONLY, 0)
	require.NoError(t, err)
	_, err = f.Write([]byte{0, 0, 0})
	require.NoError(t, err)
	require.NoError(t, f.Close())
	_, err = loadChunk(dir, 0, osFiles)
	assert.ErrorIs(t, err, errTorn, "a torn tail in a sealed chunk")

	require.NoError(t, os.WriteFile(idx, nil, 0o640))
	_, err = loadChunk(dir, 0, osFiles)
	assert.ErrorIs(t, err, errTorn, "no header")

	_, err = loadChunk(dir, 1, osFiles)
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.NotContains(t, err.Error(), dir)

	ffs := newFaultFS()
	ffs.fail = failOn("stat", ".idx", syscall.EIO)
	_, err = loadChunk(dir, 0, ffs)
	assert.ErrorIs(t, err, syscall.EIO)
	ffs.fail = failOn("readat", ".idx", syscall.EIO)
	w, _ = writeChunk(t, t.TempDir(), osFiles, 1)
	w.abandon()
	_, err = loadChunk(w.dir, 0, ffs)
	assert.ErrorIs(t, err, syscall.EIO)
	assert.NotErrorIs(t, err, errTorn)
}

func TestReadSummaryRefuses(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, chunkName(3, "sum"))
	for body, msg := range map[string]string{
		`not json`:                    "not JSON",
		`{"v":0,"first":3,"last":3}`:  "no version",
		`{"v":1,"first":4,"last":4}`:  "another chunk",
		`{"v":1,"first":3,"last":2}`:  "last before first",
		`{"v":1,"first":3,"last":-1}`: "a bad type",
	} {
		require.NoError(t, os.WriteFile(name, []byte(body), 0o640))
		_, err := readSummary(dir, 3, osFiles)
		require.Error(t, err, msg)
		assert.NotContains(t, err.Error(), dir)
	}
	require.NoError(t, os.WriteFile(name, make([]byte, maxSummary+1), 0o640))
	_, err := readSummary(dir, 3, osFiles)
	require.Error(t, err)
	// Under 1 MiB, but more values than a summary holds: refused before decoding.
	for what, b := range map[string][]byte{
		"numbers":       fill(`{"v":1,"first":3,"last":3,"ranges":[`, `1,`, `1]}`, maxSummary/2),
		"empty objects": fill(`{"v":1,"first":3,"last":3,"ranges":[`, `{},`, `{}]}`, maxSummary),
	} {
		require.NoError(t, os.WriteFile(name, b, 0o640))
		n := allocated(func() { _, err = readSummary(dir, 3, osFiles) })
		require.Error(t, err, what)
		assert.Less(t, n, uint64(maxSummary+256<<10), "%s: %d bytes allocated", what, n)
	}
	// What readSummary refuses is never written.
	big := summary{V: 1, First: 3, Last: 3, Ranges: make([]rangeRec, maxSummaryTokens)}
	require.Error(t, writeSummary(dir, 3, big, osFiles))
	big.Ranges = big.Ranges[:maxSummaryTokens/5]
	require.NoError(t, writeSummary(dir, 3, big, osFiles), "a summary under both bounds is written")
	got, err := readSummary(dir, 3, osFiles)
	require.NoError(t, err)
	assert.Len(t, got.Ranges, maxSummaryTokens/5)
	_, err = readSummary(dir, 4, osFiles)
	require.ErrorIs(t, err, fs.ErrNotExist)
	assert.NotContains(t, err.Error(), dir)

	require.NoError(t, os.WriteFile(name, []byte(`{"v":1,"first":3,"last":3}`), 0o640))
	ffs := newFaultFS()
	for _, op := range []string{"stat", "readat"} {
		ffs.fail = failOn(op, ".sum", syscall.EIO)
		_, err = readSummary(dir, 3, ffs)
		require.ErrorIs(t, err, syscall.EIO, op)
	}
}

func TestWriteAtomic(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, writeAtomic(dir, "state.json", []byte(`{"a":1}`), osFiles))
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	require.NoError(t, err)
	assert.Equal(t, `{"a":1}`, string(b))
	for _, op := range []string{"remove", "open", "write", "sync", "rename"} {
		ffs := newFaultFS()
		ffs.fail = failOn(op, ".json.tmp", syscall.ENOSPC)
		if op == "rename" {
			ffs.fail = failOn(op, "state.json", syscall.ENOSPC)
		}
		err := writeAtomic(dir, "state.json", []byte(`{"a":2}`), ffs)
		require.ErrorIs(t, err, syscall.ENOSPC, op)
		assert.NotContains(t, err.Error(), dir)
		assert.False(t, exists(filepath.Join(dir, "state.json.tmp")), "%s: no temp file is left", op)
		b, err := os.ReadFile(filepath.Join(dir, "state.json"))
		require.NoError(t, err)
		assert.Equal(t, `{"a":1}`, string(b), "%s: the file is untouched", op)
	}
	ffs := newFaultFS()
	ffs.fail = failOn("syncdir", "", syscall.EIO)
	require.ErrorIs(t, writeAtomic(dir, "state.json", []byte(`{"a":3}`), ffs), syscall.EIO)
}

func TestNoPath(t *testing.T) {
	err := noPath(&fs.PathError{Op: "open", Path: "/secret/dir", Err: syscall.ENOSPC})
	assert.Equal(t, syscall.ENOSPC, err)
	err = noPath(&os.LinkError{Op: "rename", Old: "/a", New: "/b", Err: syscall.EXDEV})
	assert.Equal(t, syscall.EXDEV, err)
	plain := errors.New("plain")
	assert.Equal(t, plain, noPath(plain))
}

func TestDurations(t *testing.T) {
	assert.Equal(t, int64(5400), extinfMS(partDuration(259200, 48000)))
	assert.Equal(t, int64(2000), extinfMS(partDuration(180000, 90000)))
	assert.Equal(t, int64(2), extinfMS(partDuration(1, 600)), "1/600 s is 1.667 ms, printed 0.002")
	assert.Zero(t, partDuration(100, 0))
	assert.Equal(t, int64(1<<63-1), int64(partDuration(1<<64-1, 1)), "beyond time.Duration: the largest")
	assert.Equal(t, int64(1<<63-1), int64(partDuration(15e9, 1)), "a quotient beyond int64: the largest")
	assert.Equal(t, testWall+1_500_000, wallUS(periodRec{WallUS: testWall, Anchor: 1000}, 1000+135000))
	assert.Equal(t, testWall-12, wallUS(periodRec{WallUS: testWall}, -1), "-11.111 µs, floored to the microsecond")
	assert.True(t, validLabel("v0"))
	assert.True(t, validLabel("a12"))
	for _, l := range []string{"", "v", "v01", "b1", "v1x", "v12345678901"} {
		assert.False(t, validLabel(l), l)
	}
}

func TestIndexRefuses(t *testing.T) {
	head := `{"t":"h","v":1,"first":5}`
	period := `{"t":"p","id":0}`
	video := `{"t":"k","period":0,"track":0,"kind":"video","scale":90000,"init":{"off":0,"len":4}}`
	seg := `{"t":"s","seq":5,"period":0,"parts":[{"track":0,"n":0,"r":"v0","data":{"off":4,"len":4}}]}`
	// kept returns how many records of the bodies scan applies to chunk 5, with a .dat of 8 bytes.
	kept := func(bodies ...string) int {
		t.Helper()
		idx := make([]byte, 0, 1024)
		ends := make([]int64, 0, len(bodies))
		for _, b := range bodies {
			idx = append(idx, frame([]byte(b))...)
			ends = append(ends, int64(len(idx)))
		}
		_, good, _, err := scan(bytes.NewReader(idx), int64(len(idx)), 5, 8, nil)
		require.NoError(t, err)
		n := 0
		for _, e := range ends {
			if e <= good {
				n++
			}
		}
		return n
	}
	assert.Equal(t, 4, kept(head, period, video, seg))
	assert.Equal(t, 0, kept(period, head), "a record before the header")
	assert.Equal(t, 1, kept(head, head), "a second header")
	assert.Equal(t, 0, kept(`{"t":"h","v":0,"first":5}`), "version 0")
	assert.Equal(t, 0, kept(`{"t":"h","v":1,"first":6}`), "another chunk's header")
	assert.Equal(t, 2, kept(head, period, period), "a period twice")
	assert.Equal(t, 3, kept(head, period, video, video), "a track twice")
	assert.Equal(t, 2, kept(head, period, `{"t":"k","period":0,"track":0,"kind":"video","scale":90000,"init":{"off":6,"len":4}}`),
		"an init past the end of .dat")
	assert.Equal(t, 2, kept(head, period, `{"t":"k","period":0,"track":0,"kind":"video","scale":90000,"init":{"off":-1,"len":4}}`),
		"a negative offset")
	assert.Equal(t, 2, kept(head, period, `{"t":"k","period":0,"track":0,"kind":"video","scale":90000,"init":{"off":9223372036854775807,"len":4}}`),
		"an offset that overflows")
	assert.Equal(t, 3, kept(head, period, video,
		`{"t":"s","seq":5,"period":0,"parts":[{"track":0,"n":0,"data":{"off":4,"len":5}}]}`), "a part past the end of .dat")
	assert.Equal(t, 6, kept(head, period, video, seg, `{"t":"y"}`, `{"t":"e","session":0,"reason":"dvr_off"}`),
		"a marker and an end are kept")
	assert.True(t, validCodec("hvc1.1.6.L93.B0"))
	assert.False(t, validCodec(strings.Repeat("a", 129)))

	// The real file system's MkdirAll, which the recording uses (R-DV6).
	dir := filepath.Join(t.TempDir(), "a", "b")
	require.NoError(t, osFiles.MkdirAll(dir, 0o750))
	assert.True(t, exists(dir))
}

func TestWriterRefusesWhatReaderRefuses(t *testing.T) {
	dir := t.TempDir()
	w, err := createChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.NoError(t, w.period(testPeriod(0)))
	const n = 2100 // parts of about 10 values each: over maxTokens, under 1 MiB
	parts := make([]partRec, n)
	data := make([][]byte, n)
	for i := range n {
		_, err := w.track(videoTrack(0, i), []byte{byte(i)})
		require.NoError(t, err)
		parts[i] = partRec{Track: i, Dur: 1}
		data[i] = []byte{byte(i)}
	}
	size := w.size()
	_, err = w.segment(segRec{Seq: 0, Period: 0, Parts: parts}, data)
	require.ErrorContains(t, err, "too many values", "a segment of 2 100 parts")
	require.ErrorContains(t, w.end(endRec{Reason: strings.Repeat("{", 5000)}), "too many values")
	assert.Equal(t, size, w.size(), "nothing was written")

	// Still usable; what it did write loads, and recovery keeps it.
	_, err = w.segment(segRec{Seq: 0, Period: 0, Parts: parts[:2]}, data[:2])
	require.NoError(t, err)
	require.NoError(t, w.end(endRec{Reason: GapStreamStopped}))
	sum, err := w.seal(counters{})
	require.NoError(t, err)
	assert.Equal(t, GapStreamStopped, sum.End)
	_, err = loadChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.NoError(t, os.Remove(filepath.Join(dir, chunkName(0, "sum"))))
	_, ok, cut, err := recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.False(t, cut)
}
