package dvr

import (
	"bytes"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// rawRec is one record of an index as written: its kind, where it ends, and the largest .dat offset it names.
type rawRec struct {
	kind   byte
	end    int64
	datEnd int64
}

// rawRecords lists an index's records.
func rawRecords(t testing.TB, idx []byte) []rawRec {
	t.Helper()
	var out []rawRec
	rr := newRecReader(bytes.NewReader(idx), int64(len(idx)))
	for {
		r, err := rr.next()
		if errors.Is(err, io.EOF) {
			return out
		}
		require.NoError(t, err)
		var de int64
		switch r.kind {
		case kindTrack:
			de = r.k.Init.Off + r.k.Init.Len
		case kindSegment:
			for _, p := range r.s.Parts {
				de = max(de, p.Data.Off+p.Data.Len)
			}
		}
		out = append(out, rawRec{kind: r.kind, end: rr.off, datEnd: de})
	}
}

// unsealed writes a chunk of n segments with a sync after segment syncAfter, leaves it unsealed, and returns its
// fixture and the bytes of its .idx and .dat.
func unsealed(t testing.TB, dir string, n, syncAfter int) (*fixture, []byte, []byte) {
	t.Helper()
	w, fx := writeChunk(t, dir, osFiles, n, syncAfter)
	w.abandon()
	idx, err := os.ReadFile(filepath.Join(dir, chunkName(0, "idx")))
	require.NoError(t, err)
	dat, err := os.ReadFile(filepath.Join(dir, chunkName(0, "dat")))
	require.NoError(t, err)
	return fx, idx, dat
}

// putChunk replaces chunk 0's files in dir, and removes its .sum.
func putChunk(t testing.TB, dir string, idx, dat []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(0, "idx")), idx, 0o640))
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(0, "dat")), dat, 0o640))
	require.NoError(t, removeIfExists(osFiles, filepath.Join(dir, chunkName(0, "sum"))))
}

// checkRecovered checks a chunk recovery kept: it loads, its segments are the first want of fx, every part and
// init reads back with its CRC, neither file has a byte after the last record kept, and the summary on disk is
// the one returned.
func checkRecovered(t testing.TB, dir string, fx *fixture, want int, sum summary) {
	t.Helper()
	c, err := loadChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.Equal(t, fx.segs[:want], c.segs)
	dat, err := os.ReadFile(filepath.Join(dir, chunkName(0, "dat")))
	require.NoError(t, err)
	var datEnd int64
	check := func(sp span) {
		require.LessOrEqual(t, sp.Off+sp.Len, int64(len(dat)))
		require.Equal(t, sp.CRC, crc32.ChecksumIEEE(dat[sp.Off:sp.Off+sp.Len]))
		datEnd = max(datEnd, sp.Off+sp.Len)
	}
	for _, k := range c.tracks {
		check(k.Init)
	}
	for _, s := range c.segs {
		for _, p := range s.Parts {
			check(p.Data)
		}
	}
	require.Equal(t, datEnd, int64(len(dat)), "no byte after the last one named")
	// loadChunk refuses a torn tail, so the index ends at its last record.
	got, err := readSummary(dir, 0, osFiles)
	require.NoError(t, err)
	require.Equal(t, sum, got)
	require.Equal(t, uint64(want-1), sum.Last)
	require.Equal(t, uint64(want), sum.Next.Seq)
	require.Equal(t, map[int]uint64{0: uint64(want), 1: uint64(want)}, sum.Next.N)
	require.Equal(t, uint32(1), sum.Next.Period)
	require.Equal(t, uint64(1), sum.Next.Session)
}

func TestRecoverEveryCut(t *testing.T) {
	src := t.TempDir()
	fx, idx, dat := unsealed(t, src, 20, 9)
	recs := rawRecords(t, idx)

	// A case is one pair of files and the segments recovery must keep.
	type tcase struct {
		idx, dat []byte
		want     int
		what     string
	}
	var cases []tcase
	for l := 0; l <= len(idx); l++ {
		want := 0
		for _, r := range recs {
			if r.kind == kindSegment && r.end <= int64(l) {
				want++
			}
		}
		cases = append(cases, tcase{idx[:l], dat, want, fmt.Sprintf(".idx cut to %d", l)})
	}
	var cuts []int64
	for _, k := range fx.tracks {
		cuts = append(cuts, k.Init.Off, k.Init.Off+k.Init.Len, k.Init.Off+k.Init.Len-1)
	}
	for _, s := range fx.segs {
		for _, p := range s.Parts {
			cuts = append(cuts, p.Data.Off, p.Data.Off+p.Data.Len, p.Data.Off+p.Data.Len-1)
		}
	}
	for _, l := range cuts {
		want := 0
		for _, r := range recs {
			if r.datEnd > l {
				break
			}
			if r.kind == kindSegment {
				want++
			}
		}
		cases = append(cases, tcase{idx, dat[:l], want, fmt.Sprintf(".dat cut to %d", l)})
	}

	try := func(t *testing.T, dir string, tc tcase) {
		t.Helper()
		putChunk(t, dir, tc.idx, tc.dat)
		sum, ok, cut, err := recoverChunk(dir, 0, noSyncFS{osFiles}) // thousands of runs: the syncs are tested elsewhere
		require.NoError(t, err, tc.what)
		require.Equal(t, tc.want > 0, ok, tc.what)
		if !ok {
			require.True(t, cut, tc.what)
			require.False(t, exists(filepath.Join(dir, chunkName(0, "idx"))), tc.what)
			require.False(t, exists(filepath.Join(dir, chunkName(0, "dat"))), tc.what)
			return
		}
		idxLen := fileLen(t, filepath.Join(dir, chunkName(0, "idx")))
		datLen := fileLen(t, filepath.Join(dir, chunkName(0, "dat")))
		require.Equal(t, idxLen != int64(len(tc.idx)) || datLen != int64(len(tc.dat)), cut, tc.what)
		require.Equal(t, idxLen+datLen, sum.Bytes, tc.what)
		checkRecovered(t, dir, fx, tc.want, sum)
	}

	// The cases split over parallel workers, each in its own directory.
	workers := runtime.GOMAXPROCS(0)
	for w := range workers {
		t.Run(fmt.Sprintf("worker%d", w), func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for i := w; i < len(cases); i += workers {
				try(t, dir, cases[i])
			}
		})
	}
}

func TestRecoverZeroTail(t *testing.T) {
	src := t.TempDir()
	fx, idx, dat := unsealed(t, src, 20, 9)
	dir := t.TempDir()

	zeroFrom := func(off, end int64) []byte {
		d := bytes.Clone(dat)
		clear(d[off:end])
		return d
	}
	last := fx.segs[19].Parts[1].Data
	putChunk(t, dir, idx, zeroFrom(last.Off, last.Off+last.Len))
	sum, ok, cut, err := recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, cut)
	checkRecovered(t, dir, fx, 19, sum)

	// A power cut that left .dat's tail zero from segment 15 on.
	putChunk(t, dir, idx, zeroFrom(fx.segs[15].Parts[0].Data.Off, int64(len(dat))))
	sum, ok, cut, err = recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, cut)
	checkRecovered(t, dir, fx, 15, sum)

	// An init after the last marker is checked too.
	_, idx2, dat2 := unsealed(t, t.TempDir(), 0, -1)
	clear(dat2[700:])
	putChunk(t, dir, idx2, dat2)
	_, ok, cut, err = recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.False(t, ok, "no segment")
	assert.True(t, cut)
}

func TestRecoverZeroIdxTail(t *testing.T) {
	src := t.TempDir()
	fx, idx, dat := unsealed(t, src, 20, 9)
	recs := rawRecords(t, idx)
	dir := t.TempDir()

	putChunk(t, dir, append(bytes.Clone(idx), make([]byte, 4096)...), dat)
	sum, ok, cut, err := recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, cut)
	assert.Equal(t, int64(len(idx)), fileLen(t, filepath.Join(dir, chunkName(0, "idx"))))
	checkRecovered(t, dir, fx, 20, sum)

	// The last record cut in its body, then zeros: the cut record goes, and with it the bytes it named.
	prev := recs[len(recs)-2].end
	cutIdx := append(bytes.Clone(idx[:prev+20]), make([]byte, 4096)...)
	putChunk(t, dir, cutIdx, dat)
	sum, ok, cut, err = recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.True(t, ok)
	assert.True(t, cut)
	assert.Equal(t, prev, fileLen(t, filepath.Join(dir, chunkName(0, "idx"))))
	checkRecovered(t, dir, fx, 19, sum)
}

func TestRecoverTrustsSynced(t *testing.T) {
	src := t.TempDir()
	fx, idx, dat := unsealed(t, src, 20, 9)
	dir := t.TempDir()
	d := bytes.Clone(dat)
	p := fx.segs[3].Parts[0].Data
	d[p.Off+p.Len/2] ^= 0xff
	putChunk(t, dir, idx, d)

	ffs := newFaultFS()
	sum, ok, cut, err := recoverChunk(dir, 0, ffs)
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, cut)
	assert.Equal(t, uint64(19), sum.Last, "the corrupted part before the marker is kept")
	assert.Equal(t, 20, ffs.reads[".dat"], "only the parts of segments 10 to 19 were read")

	c, err := loadChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.Len(t, c.segs, 20)
}

func TestRecoverEmptyChunk(t *testing.T) {
	dir := t.TempDir()
	w, err := createChunk(dir, 0, osFiles)
	require.NoError(t, err)
	w.abandon()
	_, ok, cut, err := recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.False(t, cut, "a header alone: nothing torn")
	assert.Empty(t, snapshot(t, dir), "both files are gone")

	// Periods and tracks but no segment.
	w, _ = writeChunk(t, dir, osFiles, 0)
	w.abandon()
	_, ok, cut, err = recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.False(t, cut)
	assert.Empty(t, snapshot(t, dir))

	// Nothing at all, then a .dat without its .idx.
	_, ok, cut, err = recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.False(t, cut)
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(0, "dat")), []byte("orphan"), 0o640))
	_, ok, cut, err = recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.True(t, cut)
	assert.Empty(t, snapshot(t, dir))

	// An .idx whose segments name a .dat that is gone.
	_, idx, _ := unsealed(t, t.TempDir(), 3, -1)
	require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(0, "idx")), idx, 0o640))
	_, ok, cut, err = recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.False(t, ok)
	assert.True(t, cut)
	assert.Empty(t, snapshot(t, dir))
}

func TestRecoverRemovesTmp(t *testing.T) {
	dir := t.TempDir()
	w, _ := writeChunk(t, dir, osFiles, 2)
	w.abandon()
	for _, name := range []string{chunkName(0, "sum.tmp"), "state.json.tmp", "meta.json.tmp", "keep.json"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("partial"), 0o640))
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "a.tmp"), 0o750))

	_, ok, _, err := recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.True(t, ok)
	assert.False(t, exists(filepath.Join(dir, chunkName(0, "sum.tmp"))), "the chunk's own temp file")
	assert.True(t, exists(filepath.Join(dir, "state.json.tmp")), "recoverChunk touches only its chunk")

	require.NoError(t, removeTemps(dir, osFiles))
	assert.False(t, exists(filepath.Join(dir, "state.json.tmp")))
	assert.False(t, exists(filepath.Join(dir, "meta.json.tmp")))
	assert.True(t, exists(filepath.Join(dir, "keep.json")))
	assert.True(t, exists(filepath.Join(dir, "a.tmp")), "a directory is not a temp file")
	assert.True(t, exists(filepath.Join(dir, chunkName(0, "sum"))))

	ffs := newFaultFS()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "x.tmp"), nil, 0o640))
	ffs.fail = failOn("remove", "x.tmp", syscall.EACCES)
	err = removeTemps(dir, ffs)
	require.ErrorIs(t, err, syscall.EACCES)
	assert.NotContains(t, err.Error(), dir)
	ffs.fail = failOn("readdir", "", syscall.EIO)
	err = removeTemps(dir, ffs)
	require.ErrorIs(t, err, syscall.EIO)
	assert.NotContains(t, err.Error(), dir)
}

func TestRecoverIsIdempotent(t *testing.T) {
	src := t.TempDir()
	_, idx, dat := unsealed(t, src, 12, 4)
	dir := t.TempDir()
	putChunk(t, dir, append(bytes.Clone(idx[:len(idx)-5]), make([]byte, 100)...), dat)
	first, ok, cut, err := recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	require.True(t, ok)
	require.True(t, cut)
	before := snapshot(t, dir)
	again, ok, cut, err := recoverChunk(dir, 0, osFiles)
	require.NoError(t, err)
	assert.True(t, ok)
	assert.False(t, cut)
	assert.Equal(t, first, again)
	assert.Equal(t, before, snapshot(t, dir))
}

func TestRecoverFails(t *testing.T) {
	src := t.TempDir()
	_, idx, dat := unsealed(t, src, 5, 1)
	torn := append(bytes.Clone(idx), 1, 2, 3)
	for _, tc := range []struct {
		op, ext string
		idx     []byte
	}{
		{"open", ".idx", idx},
		{"open", ".dat", idx},
		{"stat", ".idx", idx},
		{"stat", ".dat", idx},
		{"readat", ".idx", idx},
		{"readat", ".dat", idx},
		{"remove", ".sum.tmp", idx},
		{"truncate", ".idx", torn},
		{"truncate", ".dat", idx[:len(idx)-1]},
		{"sync", ".idx", idx},
		{"sync", ".dat", idx},
	} {
		dir := t.TempDir()
		putChunk(t, dir, tc.idx, dat)
		require.NoError(t, os.WriteFile(filepath.Join(dir, chunkName(0, "sum.tmp")), nil, 0o640))
		ffs := newFaultFS()
		ffs.fail = failOn(tc.op, tc.ext, syscall.EIO)
		_, ok, _, err := recoverChunk(dir, 0, ffs)
		require.ErrorIs(t, err, syscall.EIO, "%s %s", tc.op, tc.ext)
		assert.NotContains(t, err.Error(), dir)
		assert.False(t, ok)
		assert.False(t, exists(filepath.Join(dir, chunkName(0, "sum"))))
		// Recovery after the failure ends as it would have.
		_, ok, _, err = recoverChunk(dir, 0, osFiles)
		require.NoError(t, err, "%s %s", tc.op, tc.ext)
		assert.True(t, ok)
	}

	// Removing an empty chunk fails.
	for _, tc := range []struct{ op, ext string }{{"remove", ".idx"}, {"syncdir", ""}} {
		dir := t.TempDir()
		w, err := createChunk(dir, 0, osFiles)
		require.NoError(t, err)
		w.abandon()
		ffs := newFaultFS()
		ffs.fail = failOn(tc.op, tc.ext, syscall.EIO)
		_, ok, _, err := recoverChunk(dir, 0, ffs)
		require.ErrorIs(t, err, syscall.EIO)
		assert.NotContains(t, err.Error(), dir)
		assert.False(t, ok)
	}
}

// noSyncFS is the real file system without fsyncs, for the fuzzer's speed.
type noSyncFS struct{ fileOps }

func (noSyncFS) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	f, err := osFiles.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return noSyncFile{f}, nil
}

func (noSyncFS) SyncDir(string) error { return nil }

type noSyncFile struct{ file }

func (noSyncFile) Sync() error { return nil }

// memFS is an in-memory file system of one flat directory, for the fuzzer's speed: a fuzzer that writes to disk
// spends its minimisation time in system calls.
type memFS struct {
	files map[string][]byte
}

func newMemFS() *memFS { return &memFS{files: map[string][]byte{}} }

func (m *memFS) OpenFile(name string, flag int, _ os.FileMode) (file, error) {
	_, ok := m.files[name]
	switch {
	case !ok && flag&os.O_CREATE == 0:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	case ok && flag&os.O_CREATE != 0 && flag&os.O_EXCL != 0:
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrExist}
	case !ok || flag&os.O_TRUNC != 0:
		m.files[name] = nil
	}
	return &memFile{fs: m, name: name, appendOnly: flag&os.O_APPEND != 0}, nil
}

func (m *memFS) Rename(old, new string) error {
	b, ok := m.files[old]
	if !ok {
		return &os.LinkError{Op: "rename", Old: old, New: new, Err: fs.ErrNotExist}
	}
	delete(m.files, old)
	m.files[new] = b
	return nil
}

func (m *memFS) Remove(name string) error {
	if _, ok := m.files[name]; !ok {
		return &fs.PathError{Op: "remove", Path: name, Err: fs.ErrNotExist}
	}
	delete(m.files, name)
	return nil
}

func (m *memFS) MkdirAll(string, os.FileMode) error { return nil }

func (m *memFS) ReadDir(string) ([]os.DirEntry, error) { return nil, errors.New("memFS: no ReadDir") }

func (m *memFS) SyncDir(string) error { return nil }

// snapshot returns every file by its base name.
func (m *memFS) snapshot() map[string]string {
	out := make(map[string]string, len(m.files))
	for name, b := range m.files {
		out[filepath.Base(name)] = string(b)
	}
	return out
}

type memFile struct {
	fs         *memFS
	name       string
	off        int64
	appendOnly bool
}

func (f *memFile) Write(b []byte) (int, error) {
	cur := f.fs.files[f.name]
	if f.appendOnly {
		f.off = int64(len(cur))
	}
	if end := f.off + int64(len(b)); end > int64(len(cur)) {
		cur = append(cur, make([]byte, end-int64(len(cur)))...)
	}
	copy(cur[f.off:], b)
	f.fs.files[f.name] = cur
	f.off += int64(len(b))
	return len(b), nil
}

func (f *memFile) ReadAt(b []byte, off int64) (int, error) {
	cur := f.fs.files[f.name]
	if off >= int64(len(cur)) {
		return 0, io.EOF
	}
	n := copy(b, cur[off:])
	if n < len(b) {
		return n, io.EOF
	}
	return n, nil
}

func (f *memFile) Sync() error  { return nil }
func (f *memFile) Close() error { return nil }

func (f *memFile) Truncate(size int64) error {
	cur := f.fs.files[f.name]
	if size < int64(len(cur)) {
		f.fs.files[f.name] = cur[:size:size]
	} else {
		f.fs.files[f.name] = append(cur, make([]byte, size-int64(len(cur)))...)
	}
	return nil
}

func (f *memFile) Stat() (os.FileInfo, error) {
	return memInfo{f.name, int64(len(f.fs.files[f.name]))}, nil
}

type memInfo struct {
	name string
	size int64
}

func (i memInfo) Name() string       { return filepath.Base(i.name) }
func (i memInfo) Size() int64        { return i.size }
func (i memInfo) Mode() os.FileMode  { return 0o640 }
func (i memInfo) ModTime() time.Time { return time.Time{} }
func (i memInfo) IsDir() bool        { return false }
func (i memInfo) Sys() any           { return nil }

func TestMemFS(t *testing.T) {
	// The fuzzer's file system behaves as the real one for what recovery does.
	src := t.TempDir()
	_, idx, dat := unsealed(t, src, 6, 2)
	cut := append(bytes.Clone(idx[:len(idx)-7]), make([]byte, 100)...)
	disk := t.TempDir()
	putChunk(t, disk, cut, dat)
	m := newMemFS()
	m.files[filepath.Join("/m", chunkName(0, "idx"))] = cut
	m.files[filepath.Join("/m", chunkName(0, "dat"))] = bytes.Clone(dat)
	s1, ok1, cut1, err := recoverChunk(disk, 0, osFiles)
	require.NoError(t, err)
	s2, ok2, cut2, err := recoverChunk("/m", 0, m)
	require.NoError(t, err)
	assert.Equal(t, s1, s2)
	assert.Equal(t, ok1, ok2)
	assert.Equal(t, cut1, cut2)
	assert.Equal(t, snapshot(t, disk), m.snapshot())

	w, err := createChunk("/m", 0, m)
	require.ErrorIs(t, err, fs.ErrExist)
	assert.Nil(t, w)
	_, err = m.ReadDir("/m")
	require.Error(t, err)
	require.ErrorIs(t, m.Rename("/m/a", "/m/b"), fs.ErrNotExist)
	f, err := m.OpenFile("/m/x", os.O_RDWR|os.O_CREATE, 0)
	require.NoError(t, err)
	require.NoError(t, f.Truncate(3))
	_, err = f.Write([]byte("ab"))
	require.NoError(t, err)
	assert.Equal(t, "ab\x00", string(m.files["/m/x"]))
}

// smallChunk writes a chunk of n segments with tiny parts and inits into m, synced after segment syncAfter, and
// returns its files: the fuzzer's seeds, small so that its minimisation is quick.
func smallChunk(t testing.TB, n, syncAfter int) (idx, dat []byte) {
	t.Helper()
	m := newMemFS()
	w, err := createChunk("/s", 0, m)
	require.NoError(t, err)
	require.NoError(t, w.period(testPeriod(0)))
	_, err = w.track(videoTrack(0, 0), []byte("iv"))
	require.NoError(t, err)
	_, err = w.track(audioTrack(1), []byte("ia"))
	require.NoError(t, err)
	for i := range n {
		_, err := w.segment(testSeg(0, uint64(i), 0), [][]byte{{'v', byte(i)}, {'a', byte(i)}})
		require.NoError(t, err)
		if i == syncAfter {
			require.NoError(t, w.sync())
		}
	}
	require.NoError(t, w.end(endRec{Reason: GapStreamStopped}))
	w.abandon()
	return m.files[filepath.Join("/s", chunkName(0, "idx"))], m.files[filepath.Join("/s", chunkName(0, "dat"))]
}

func FuzzRecover(f *testing.F) {
	idx, dat := smallChunk(f, 4, 1)
	f.Add(idx, dat, false)
	f.Add(append(bytes.Clone(idx), make([]byte, 4096)...), dat, false)
	f.Add(append(bytes.Clone(idx[:len(idx)-9]), make([]byte, 512)...), dat, false)
	f.Add(idx, dat[:len(dat)/2], false)
	f.Add(idx, make([]byte, len(dat)), false)
	lines := make([][]byte, 0, 16)
	rr := newRecReader(bytes.NewReader(idx), int64(len(idx)))
	for off := int64(0); ; off = rr.off {
		if _, err := rr.next(); err != nil {
			break
		}
		lines = append(lines, idx[off+recHead:rr.off])
	}
	f.Add(bytes.Join(lines, []byte("\n")), dat, true)
	f.Add(append(bytes.Join(lines, []byte("\n")), "\n\x00\x00\x00\x00"...), dat, true)

	const dir = "/r"
	f.Fuzz(func(t *testing.T, idx, dat []byte, framed bool) {
		if framed {
			idx = frameLines(idx)
		}
		m := newMemFS()
		m.files[filepath.Join(dir, chunkName(0, "idx"))] = bytes.Clone(idx)
		m.files[filepath.Join(dir, chunkName(0, "dat"))] = bytes.Clone(dat)
		before := m.snapshot()
		sum, ok, cut, err := recoverChunk(dir, 0, m)
		if errors.Is(err, errNewer) {
			require.Equal(t, before, m.snapshot(), "a newer chunk is left as it is")
			return
		}
		require.NoError(t, err)
		after := m.snapshot()
		if ok {
			c, err := loadChunk(dir, 0, m)
			require.NoError(t, err)
			require.NotEmpty(t, c.segs)
			got, err := readSummary(dir, 0, m)
			require.NoError(t, err)
			require.Equal(t, sum, got)
			require.Equal(t, int64(len(after[chunkName(0, "idx")])+len(after[chunkName(0, "dat")])), sum.Bytes)
			shrank := len(after[chunkName(0, "idx")]) < len(idx) || len(after[chunkName(0, "dat")]) < len(dat)
			require.Equal(t, shrank, cut, "cut is true exactly when bytes were removed")
		} else {
			require.Empty(t, after)
		}
		sum2, ok2, cut2, err := recoverChunk(dir, 0, m)
		require.NoError(t, err)
		require.Equal(t, ok, ok2)
		require.False(t, cut2, "a second recovery cuts nothing")
		require.Equal(t, sum, sum2)
		require.Equal(t, after, m.snapshot(), "a second recovery changes nothing")
	})
}
