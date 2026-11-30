package vod

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tsBody returns n bytes that pass the .ts sniff: 0x47 every 188 bytes.
func tsBody(n int) string {
	b := bytes.Repeat([]byte{'t'}, n)
	for i := 0; i < n; i += 188 {
		b[i] = 0x47
	}
	return string(b)
}

// mp4Body returns a body that starts with an ftyp box, n bytes in all.
func mp4Body(n int) string {
	b := append([]byte("\x00\x00\x00\x10ftypisom\x00\x00\x02\x00"), bytes.Repeat([]byte{'m'}, max(0, n-16))...)
	return string(b[:max(n, 8)])
}

// makeFIFO makes a FIFO, where the system has them (set by
// open_unix_test.go).
var makeFIFO func(t *testing.T, path string)

// within runs f and fails the test unless it returns within a second (a
// deadline, never a sleep).
func within(t *testing.T, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		f()
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("still blocked after a second")
	}
}

// assertNoTemp checks that no upload temp file is left under dir.
func assertNoTemp(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		assert.False(t, strings.HasSuffix(d.Name(), ".vodtmp"), "a temp file is left: %s", p)
		return nil
	}))
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	return string(b)
}

func statTag(t *testing.T, path string) string {
	t.Helper()
	fi, err := os.Stat(path)
	require.NoError(t, err)
	return ETag(fi)
}

// failReader fails the test when it is read.
type failReader struct{ t *testing.T }

func (r failReader) Read([]byte) (int, error) {
	r.t.Error("the body was read")
	return 0, io.ErrUnexpectedEOF
}

// cancelReader returns first, then cancels its context and returns more.
type cancelReader struct {
	first  []byte
	cancel context.CancelFunc
	n      int
}

func (r *cancelReader) Read(p []byte) (int, error) {
	r.n++
	if r.n == 1 {
		return copy(p, r.first), nil
	}
	r.cancel()
	return copy(p, "more"), nil
}

// errReader returns head, then err.
type errReader struct {
	head []byte
	err  error
}

func (r *errReader) Read(p []byte) (int, error) {
	if len(r.head) > 0 {
		n := copy(p, r.head)
		r.head = r.head[n:]
		return n, nil
	}
	return 0, r.err
}

func TestLibraryPut(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"old/keep.txt": "x"})
	lib := NewLibrary(func() Mounts { return m })
	ctx := context.Background()

	body := tsBody(1000)
	e, created, err := lib.Put(ctx, "movies", "new/sub/a.ts", strings.NewReader(body), "", false)
	require.NoError(t, err)
	assert.True(t, created)
	target := filepath.Join(dir, "new", "sub", "a.ts")
	assert.Equal(t, body, readFile(t, target))
	assert.Equal(t, Entry{Name: "a.ts", Path: "new/sub/a.ts", Size: 1000, Modified: e.Modified, ETag: statTag(t, target)}, e)
	assert.False(t, e.Modified.IsZero())
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(target)
		require.NoError(t, err)
		assert.Equal(t, fs.FileMode(0o644), fi.Mode().Perm())
		for _, d := range []string{"new", "new/sub"} {
			fi, err := os.Stat(filepath.Join(dir, filepath.FromSlash(d)))
			require.NoError(t, err)
			assert.Equal(t, fs.FileMode(0o755), fi.Mode().Perm(), d)
		}
	}
	assertNoTemp(t, dir)

	// Replace with If-Match the current tag.
	body2 := mp4Body(700)
	e2, created, err := lib.Put(ctx, "movies", "new/sub/a.ts", strings.NewReader(tsBody(500)), e.ETag, false)
	require.NoError(t, err)
	assert.False(t, created)
	assert.NotEqual(t, e.ETag, e2.ETag, "a replacement is a new file")
	assert.Equal(t, statTag(t, target), e2.ETag)
	// An mp4, If-Match *.
	_, created, err = lib.Put(ctx, "movies", "b.mov", strings.NewReader(body2), "", true)
	require.NoError(t, err)
	assert.True(t, created)
	_, created, err = lib.Put(ctx, "movies", "b.mov", strings.NewReader(body2), "*", false)
	require.NoError(t, err)
	assert.False(t, created)

	// An upload over an inner link: the link is replaced by the file, its
	// target is left, and the conditions are the target's.
	writeFile(t, filepath.Join(dir, "t.ts"), tsBody(30))
	symlink(t, "t.ts", filepath.Join(dir, "l.ts"))
	ttag := statTag(t, filepath.Join(dir, "t.ts"))
	_, _, err = lib.Put(ctx, "movies", "l.ts", strings.NewReader(tsBody(40)), `"00000000000000000000000000000000"`, false)
	assert.ErrorIs(t, err, ErrPrecondition, "If-Match is judged against the target's tag")
	_, _, err = lib.Put(ctx, "movies", "l.ts", strings.NewReader(tsBody(40)), "", true)
	assert.ErrorIs(t, err, ErrPrecondition, "the link's target exists")
	le, created, err := lib.Put(ctx, "movies", "l.ts", strings.NewReader(tsBody(40)), ttag, false)
	require.NoError(t, err)
	assert.False(t, created, "a link to a file is that file")
	lfi, err := os.Lstat(filepath.Join(dir, "l.ts"))
	require.NoError(t, err)
	assert.True(t, lfi.Mode().IsRegular(), "the link itself is replaced")
	assert.Equal(t, tsBody(40), readFile(t, filepath.Join(dir, "l.ts")))
	assert.Equal(t, tsBody(30), readFile(t, filepath.Join(dir, "t.ts")), "the target is left")
	assert.Equal(t, statTag(t, filepath.Join(dir, "l.ts")), le.ETag)

	// Failed conditions leave the file as it was.
	before := readFile(t, target)
	for _, c := range []struct {
		rel       string
		match     string
		noneMatch bool
	}{
		{"new/sub/a.ts", e.ETag, false}, // stale
		{"new/sub/a.ts", `"0123"`, false},
		{"new/sub/a.ts", "", true},
		{"missing/c.ts", "*", false},
		{"missing/c.ts", e2.ETag, false},
	} {
		_, _, err := lib.Put(ctx, "movies", c.rel, strings.NewReader(tsBody(300)), c.match, c.noneMatch)
		assert.ErrorIs(t, err, ErrPrecondition, "%+v", c)
		assertClean(t, err, dir)
	}
	assert.Equal(t, before, readFile(t, target))
	_, err = os.Stat(filepath.Join(dir, "missing"))
	assert.ErrorIs(t, err, fs.ErrNotExist, "a refused upload makes no directory")

	// The sniff.
	for _, c := range []struct{ rel, body string }{
		{"bad/x.ts", "no sync byte"},
		{"bad/x.ts", tsBody(200)[:1] + strings.Repeat("a", 400)}, // no 0x47 at 188
		{"bad/x.ts", ""},
		{"bad/x.mp4", "RIFF\x00\x00\x00\x00WAVEfmt "},
		{"bad/x.mp4", "\x00\x00"},
		{"old/x.m4v", "\x00\x00\x00\x08junk"},
	} {
		_, _, err := lib.Put(ctx, "movies", c.rel, strings.NewReader(c.body), "", false)
		assert.ErrorIs(t, err, ErrContent, "%q", c.body)
	}
	for _, typ := range []string{"ftyp", "styp", "moov", "mdat", "free", "skip", "wide", "pnot"} {
		_, _, err := lib.Put(ctx, "movies", "ok/"+typ+".mp4", strings.NewReader("\x00\x00\x00\x08"+typ), "", false)
		assert.NoError(t, err, typ)
	}
	_, _, err = lib.Put(ctx, "movies", "ok/short.ts", strings.NewReader("\x47abc"), "", false)
	assert.NoError(t, err, "a .ts shorter than 376 bytes needs only its first sync byte")

	// Too large, through the seam.
	restore := maxFileBytes
	maxFileBytes = 2000
	_, _, err = lib.Put(ctx, "movies", "big/x.ts", strings.NewReader(tsBody(2001)), "", false)
	assert.ErrorIs(t, err, ErrTooLarge)
	_, _, err = lib.Put(ctx, "movies", "old/big.ts", strings.NewReader(tsBody(2001)), "", false)
	assert.ErrorIs(t, err, ErrTooLarge)
	_, _, err = lib.Put(ctx, "movies", "ok/limit.ts", strings.NewReader(tsBody(2000)), "", false)
	assert.NoError(t, err, "exactly the limit")
	maxFileBytes = 100
	_, _, err = lib.Put(ctx, "movies", "big/x.ts", strings.NewReader(tsBody(101)), "", false)
	assert.ErrorIs(t, err, ErrTooLarge, "the first bytes alone are over")
	maxFileBytes = restore
	_, err = os.Stat(filepath.Join(dir, "big"))
	assert.ErrorIs(t, err, fs.ErrNotExist)

	// A cancelled context mid-body.
	cctx, cancel := context.WithCancel(ctx)
	_, _, err = lib.Put(cctx, "movies", "cancel/deep/x.ts", &cancelReader{first: []byte(tsBody(600)), cancel: cancel}, "", false)
	assert.ErrorIs(t, err, context.Canceled)
	_, err = os.Stat(filepath.Join(dir, "cancel"))
	assert.ErrorIs(t, err, fs.ErrNotExist, "the directories the upload made are gone")
	_, _, err = lib.Put(cctx, "movies", "cancel/x.ts", strings.NewReader(tsBody(10)), "", false)
	assert.ErrorIs(t, err, context.Canceled, "a context cancelled before the Put")

	// A body that fails mid-way.
	boom := errors.New("connection reset")
	_, _, err = lib.Put(ctx, "movies", "old/broken.ts", &errReader{head: []byte(tsBody(700)), err: boom}, "", false)
	assert.ErrorIs(t, err, ErrBody)
	assert.ErrorIs(t, err, boom)
	_, _, err = lib.Put(ctx, "movies", "old/broken.ts", &errReader{err: boom}, "", false)
	assert.ErrorIs(t, err, ErrBody, "a failure in the first bytes")

	// After every failure: no temp file, the made directories gone, the old one kept.
	assertNoTemp(t, dir)
	for _, d := range []string{"bad", "big", "cancel", "missing"} {
		_, err := os.Stat(filepath.Join(dir, d))
		assert.ErrorIs(t, err, fs.ErrNotExist, d)
	}
	assert.Equal(t, "x", readFile(t, filepath.Join(dir, "old", "keep.txt")))
	_, err = os.Stat(filepath.Join(dir, "old", "big.ts"))
	assert.ErrorIs(t, err, fs.ErrNotExist)

	// Paths, mounts.
	_, _, err = lib.Put(ctx, "movies", "../x.ts", failReader{t}, "", false)
	var pe *PathError
	assert.True(t, errors.As(err, &pe))
	_, _, err = lib.Put(ctx, "films", "x.ts", failReader{t}, "", false)
	var nm *NoMountError
	assert.True(t, errors.As(err, &nm))
	gone := NewLibrary(func() Mounts {
		g, _ := New([]Mount{{Name: "movies", Path: filepath.Join(dir, "nothing")}})
		return g
	})
	_, _, err = gone.Put(ctx, "movies", "x.ts", failReader{t}, "", false)
	assert.ErrorIs(t, err, ErrUnavailable)

	// A long name: the temp file's name stays within a segment.
	long := strings.Repeat("é", 125) + ".ts" // 253 bytes
	_, _, err = lib.Put(ctx, "movies", long, strings.NewReader(tsBody(10)), "", false)
	require.NoError(t, err)
	assert.Equal(t, tsBody(10), readFile(t, filepath.Join(dir, long)))
}

func TestLibraryPutEscape(t *testing.T) {
	m, dir := tempMount(t, nil)
	outside := t.TempDir()
	symlink(t, outside, filepath.Join(dir, "out"))
	symlink(t, filepath.Join(outside, "x.ts"), filepath.Join(dir, "link.ts"))
	lib := NewLibrary(func() Mounts { return m })
	_, _, err := lib.Put(context.Background(), "movies", "out/x.ts", failReader{t}, "", false)
	assert.ErrorIs(t, err, fs.ErrNotExist, "a parent that leaves the mount is no directory of it")
	assertClean(t, err, outside)
	_, _, err = lib.Put(context.Background(), "movies", "out/sub/x.ts", failReader{t}, "", false)
	assert.ErrorIs(t, err, fs.ErrNotExist)
	entries, err := os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing is written outside")

	// A target that is a link out is replaced by the file; its target is untouched.
	_, created, err := lib.Put(context.Background(), "movies", "link.ts", strings.NewReader(tsBody(10)), "", false)
	require.NoError(t, err)
	assert.True(t, created, "a link out is no VOD file")
	fi, err := os.Lstat(filepath.Join(dir, "link.ts"))
	require.NoError(t, err)
	assert.True(t, fi.Mode().IsRegular())
	entries, err = os.ReadDir(outside)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestLibraryPutConflict(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"f.ts": "F", "d.mp4/x.ts": "X"})
	symlink(t, "d.mp4", filepath.Join(dir, "dl.mp4"))
	lib := NewLibrary(func() Mounts { return m })
	for rel, reason := range map[string]string{
		"d.mp4":           "the path is a directory",
		"dl.mp4":          "the path is a directory",
		"f.ts/x.mp4":      "a parent of the path is a file",
		"f.ts/a/b/x.mp4":  "a parent of the path is a file",
		"d.mp4/x.ts/y.ts": "a parent of the path is a file",
	} {
		_, _, err := lib.Put(context.Background(), "movies", rel, failReader{t}, "", false)
		var ce *ConflictError
		require.True(t, errors.As(err, &ce), "%s: %v", rel, err)
		assert.Equal(t, reason, ce.Reason, rel)
		assert.Equal(t, "vod: conflict: "+reason, err.Error())
	}
	assert.Equal(t, "F", readFile(t, filepath.Join(dir, "f.ts")))
}

// TestLibraryPutRace covers the conditions that change between the checks
// made before the body and the commit: they are judged again under the
// mutex.
func TestLibraryPutRace(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"a.ts": tsBody(10)})
	lib := NewLibrary(func() Mounts { return m })
	tag := statTag(t, filepath.Join(dir, "a.ts"))

	body := &hookReader{r: strings.NewReader(tsBody(600)), at: func() {
		writeFile(t, filepath.Join(dir, "a.ts"), tsBody(20)) // a new version
	}}
	_, _, err := lib.Put(context.Background(), "movies", "a.ts", body, tag, false)
	assert.ErrorIs(t, err, ErrPrecondition)
	assert.Equal(t, tsBody(20), readFile(t, filepath.Join(dir, "a.ts")))

	body = &hookReader{r: strings.NewReader(tsBody(600)), at: func() {
		writeFile(t, filepath.Join(dir, "n.ts"), tsBody(20))
	}}
	_, _, err = lib.Put(context.Background(), "movies", "n.ts", body, "", true)
	assert.ErrorIs(t, err, ErrPrecondition)

	body = &hookReader{r: strings.NewReader(tsBody(600)), at: func() {
		require.NoError(t, os.Mkdir(filepath.Join(dir, "x.ts"), 0o755))
	}}
	_, _, err = lib.Put(context.Background(), "movies", "x.ts", body, "", false)
	var ce *ConflictError
	assert.True(t, errors.As(err, &ce))

	body = &hookReader{r: strings.NewReader(tsBody(600)), at: func() {
		require.NoError(t, os.Remove(filepath.Join(dir, "a.ts")))
	}}
	_, _, err = lib.Put(context.Background(), "movies", "a.ts", body, "*", false)
	assert.ErrorIs(t, err, ErrPrecondition)
	assertNoTemp(t, dir)
}

// hookReader calls at once, after its first read.
type hookReader struct {
	r    io.Reader
	at   func()
	done bool
}

func (h *hookReader) Read(p []byte) (int, error) {
	n, err := h.r.Read(p)
	if !h.done {
		h.done = true
		h.at()
	}
	return n, err
}

func TestLibraryPutConcurrent(t *testing.T) {
	m, dir := tempMount(t, nil)
	lib := NewLibrary(func() Mounts { return m })
	bodies := []string{tsBody(300000), strings.Repeat("\x47", 300000)}
	var wg sync.WaitGroup
	errs := make([]error, len(bodies))
	for i, b := range bodies {
		wg.Go(func() {
			_, _, errs[i] = lib.Put(context.Background(), "movies", "same/a.ts", strings.NewReader(b), "", false)
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	got := readFile(t, filepath.Join(dir, "same", "a.ts"))
	assert.True(t, got == bodies[0] || got == bodies[1], "the file is one body whole")
	assertNoTemp(t, dir)
}

func TestLibraryPutSweep(t *testing.T) {
	m, dir := tempMount(t, map[string]string{
		"d/.a.ts.0123abcd.vodtmp":  "old",
		"d/.b.ts.89abcdef.vodtmp":  "young",
		"d/.c.mp4.00000000.vodtmp": "rewritten",
		"d/.other.0123abcd.tmp":    "not ours",
		"e/.a.ts.0123abcd.vodtmp":  "another directory",
		"d/.x.ts.0123ABCD.vodtmp":  "not 8 lower hex digits",
	})
	now := time.Now()
	old, young := now.Add(-25*time.Hour), now.Add(-time.Hour)
	for name, mt := range map[string]time.Time{
		"d/.a.ts.0123abcd.vodtmp":  old,
		"d/.b.ts.89abcdef.vodtmp":  young,
		"d/.c.mp4.00000000.vodtmp": old,
		"d/.other.0123abcd.tmp":    old,
		"e/.a.ts.0123abcd.vodtmp":  old,
		"d/.x.ts.0123ABCD.vodtmp":  old,
	} {
		require.NoError(t, os.Chtimes(filepath.Join(dir, filepath.FromSlash(name)), mt, mt))
	}
	// Made 25 h ago, written 1 h ago: its modification time is what counts.
	require.NoError(t, os.Chtimes(filepath.Join(dir, "d", ".c.mp4.00000000.vodtmp"), old, young))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "d", ".z.ts.01234567.vodtmp"), 0o755))
	dirTime := old
	require.NoError(t, os.Chtimes(filepath.Join(dir, "d", ".z.ts.01234567.vodtmp"), dirTime, dirTime))

	lib := NewLibrary(func() Mounts { return m })
	_, _, err := lib.Put(context.Background(), "movies", "d/new.ts", strings.NewReader(tsBody(10)), "", false)
	require.NoError(t, err)
	exists := func(name string) bool {
		_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(name)))
		return err == nil
	}
	assert.False(t, exists("d/.a.ts.0123abcd.vodtmp"), "25 h old: removed")
	assert.True(t, exists("d/.b.ts.89abcdef.vodtmp"), "1 h old: kept")
	assert.True(t, exists("d/.c.mp4.00000000.vodtmp"), "written 1 h ago: kept")
	assert.True(t, exists("d/.other.0123abcd.tmp"), "not an upload's temp file")
	assert.True(t, exists("d/.x.ts.0123ABCD.vodtmp"), "not an upload's temp name")
	assert.True(t, exists("d/.z.ts.01234567.vodtmp"), "a directory is never swept")
	assert.True(t, exists("e/.a.ts.0123abcd.vodtmp"), "only the target directory is swept")
}

func TestLibraryDelete(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"a.ts": "A", "b.mp4": "B", "c.mov": "C", "d.mp4/x.ts": "X", "t.ts": "T"})
	symlink(t, "t.ts", filepath.Join(dir, "l.ts"))
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "o.ts"), "O")
	symlink(t, filepath.Join(outside, "o.ts"), filepath.Join(dir, "out.ts"))
	symlink(t, "nothing.ts", filepath.Join(dir, "dangling.ts"))
	lib := NewLibrary(func() Mounts { return m })
	exists := func(p string) bool {
		_, err := os.Lstat(p)
		return err == nil
	}

	require.NoError(t, lib.Delete("movies", "a.ts", ""))
	assert.False(t, exists(filepath.Join(dir, "a.ts")))
	tag := statTag(t, filepath.Join(dir, "b.mp4"))
	require.NoError(t, lib.Delete("movies", "b.mp4", tag))
	assert.False(t, exists(filepath.Join(dir, "b.mp4")))
	require.NoError(t, lib.Delete("movies", "c.mov", "*"))

	writeFile(t, filepath.Join(dir, "s.ts"), "S")
	stale := statTag(t, filepath.Join(dir, "s.ts"))
	require.NoError(t, os.Remove(filepath.Join(dir, "s.ts")))
	writeFile(t, filepath.Join(dir, "s.ts"), "S2")
	assert.ErrorIs(t, lib.Delete("movies", "s.ts", stale), ErrPrecondition)
	assert.True(t, exists(filepath.Join(dir, "s.ts")))

	assert.ErrorIs(t, lib.Delete("movies", "d.mp4", ""), ErrNotRegular)
	assert.True(t, exists(filepath.Join(dir, "d.mp4", "x.ts")))

	// A link goes, its target stays; If-Match is its target's tag.
	ttag := statTag(t, filepath.Join(dir, "t.ts"))
	assert.ErrorIs(t, lib.Delete("movies", "l.ts", `"0"`), ErrPrecondition)
	require.NoError(t, lib.Delete("movies", "l.ts", ttag))
	assert.False(t, exists(filepath.Join(dir, "l.ts")))
	assert.Equal(t, "T", readFile(t, filepath.Join(dir, "t.ts")))
	require.NoError(t, lib.Delete("movies", "out.ts", ""))
	assert.Equal(t, "O", readFile(t, filepath.Join(outside, "o.ts")))
	assert.ErrorIs(t, lib.Delete("movies", "dangling.ts", `"0"`), ErrPrecondition, "no tag of a dangling link was served")
	require.NoError(t, lib.Delete("movies", "dangling.ts", "*"))

	err := lib.Delete("movies", "missing.ts", "")
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assertClean(t, err, dir)
	assert.ErrorIs(t, lib.Delete("movies", "missing.ts", "*"), fs.ErrNotExist)
	var pe *PathError
	assert.True(t, errors.As(lib.Delete("movies", "../x.ts", ""), &pe))
	var nm *NoMountError
	assert.True(t, errors.As(lib.Delete("films", "x.ts", ""), &nm))

	// The file removed, its directory's fsync failed: ErrUnsynced, without
	// a path, and the file is gone.
	writeFile(t, filepath.Join(dir, "u.ts"), "U")
	was := deleteSync
	deleteSync = func(*os.Root, string) error {
		return &fs.PathError{Op: "sync", Path: dir, Err: syscall.EIO}
	}
	t.Cleanup(func() { deleteSync = was })
	err = lib.Delete("movies", "u.ts", "")
	assert.ErrorIs(t, err, ErrUnsynced)
	assert.ErrorIs(t, err, syscall.EIO)
	assertClean(t, err, dir)
	assert.False(t, exists(filepath.Join(dir, "u.ts")))
}

func TestLibraryList(t *testing.T) {
	m, dir := tempMount(t, map[string]string{
		"b.mp4":                 "BB",
		"a.ts":                  "A",
		"B.mov":                 "BBB",
		"Phim Hay/tập 1.mov":    "P",
		"zdir/x.ts":             "X",
		"adir/y.ts":             "Y",
		".hidden.mp4":           "H",
		".git/config":           "G",
		".a.ts.0123abcd.vodtmp": "T",
		"a%b.mp4":               "%",
		"x.mkv":                 "K",
		"noext":                 "N",
		"inner/deep/z.m4v":      "Z",
		"inner/deep/notes.txt":  "Z",
	})
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "o.mp4"), "O")
	symlink(t, filepath.Join(outside, "o.mp4"), filepath.Join(dir, "escape.mp4"))
	symlink(t, outside, filepath.Join(dir, "escdir"))
	symlink(t, "inner/deep", filepath.Join(dir, "linkdir"))
	symlink(t, "a.ts", filepath.Join(dir, "alias.ts"))
	if makeFIFO != nil {
		makeFIFO(t, filepath.Join(dir, "f.ts"))
	}
	lib := NewLibrary(func() Mounts { return m })

	var (
		entries   []Entry
		truncated bool
		err       error
	)
	within(t, func() { entries, truncated, err = lib.List("movies", "") }) // the FIFO never blocks it
	require.NoError(t, err)
	assert.False(t, truncated)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name)
	}
	assert.Equal(t, []string{"Phim Hay", "adir", "inner", "linkdir", "zdir", "B.mov", "a.ts", "alias.ts", "b.mp4"}, names)
	for _, e := range entries {
		if e.Dir {
			assert.Zero(t, e.Size, e.Name)
			assert.Empty(t, e.ETag, e.Name)
		} else {
			assert.NotEmpty(t, e.ETag, e.Name)
		}
		assert.Equal(t, e.Name, e.Path, "at the root, a path is the name")
	}
	byName := map[string]Entry{}
	for _, e := range entries {
		byName[e.Name] = e
	}
	assert.True(t, byName["linkdir"].Dir, "a link to an inner directory lists as one")
	assert.Equal(t, int64(2), byName["b.mp4"].Size)
	assert.Equal(t, statTag(t, filepath.Join(dir, "b.mp4")), byName["b.mp4"].ETag)
	assert.Equal(t, byName["a.ts"].ETag, byName["alias.ts"].ETag, "a link has its target's tag, as Open gives")

	entries, _, err = lib.List("movies", "Phim Hay")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, Entry{Name: "tập 1.mov", Path: "Phim Hay/tập 1.mov", Size: 1, Modified: entries[0].Modified, ETag: entries[0].ETag}, entries[0])
	entries, _, err = lib.List("movies", "linkdir")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "linkdir/z.m4v", entries[0].Path)
	entries, _, err = lib.List("movies", "inner")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, Entry{Name: "deep", Path: "inner/deep", Dir: true, Modified: entries[0].Modified}, entries[0])

	for _, d := range []string{"escdir", "missing", "a.ts", "linkdir/../zdir"} {
		_, _, err := lib.List("movies", d)
		if d == "linkdir/../zdir" {
			var pe *PathError
			assert.True(t, errors.As(err, &pe), d)
			continue
		}
		assert.ErrorIs(t, err, fs.ErrNotExist, d)
		assertClean(t, err, dir)
		assertClean(t, err, outside)
	}
	_, _, err = lib.List("films", "")
	var nm *NoMountError
	assert.True(t, errors.As(err, &nm))

	// The limit, through the seam: the first entries found, sorted.
	restore := maxListed
	maxListed = 3
	entries, truncated, err = lib.List("movies", "")
	maxListed = restore
	require.NoError(t, err)
	assert.True(t, truncated)
	assert.Len(t, entries, 3)
	maxListed = 9
	_, truncated, err = lib.List("movies", "")
	maxListed = restore
	require.NoError(t, err)
	assert.False(t, truncated, "exactly the limit")

	gone := NewLibrary(func() Mounts {
		g, _ := New([]Mount{{Name: "movies", Path: filepath.Join(dir, "nothing")}})
		return g
	})
	assert.False(t, gone.Available("movies"))
	assert.False(t, gone.Available("films"))
	assert.True(t, lib.Available("movies"))
	_, _, err = gone.List("movies", "")
	assert.ErrorIs(t, err, ErrUnavailable)
}

func TestLibraryOpen(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"sub/a.mp4": "AAA"})
	lib := NewLibrary(func() Mounts { return m })
	f, e, err := lib.Open("movies", "sub/a.mp4")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.Equal(t, Entry{Name: "a.mp4", Path: "sub/a.mp4", Size: 3, Modified: e.Modified, ETag: statTag(t, filepath.Join(dir, "sub", "a.mp4"))}, e)
	_, _, err = lib.Open("movies", "sub/b.mp4")
	assert.ErrorIs(t, err, fs.ErrNotExist)
}

func TestETag(t *testing.T) {
	_, dir := tempMount(t, map[string]string{"a.ts": "AAAA"})
	p := filepath.Join(dir, "a.ts")
	tag := statTag(t, p)
	assert.Regexp(t, `^"[0-9a-f]{32}"$`, tag)
	assert.Equal(t, tag, statTag(t, p), "stable")

	// A replacement by rename (a new inode, same size and time).
	fi, err := os.Stat(p)
	require.NoError(t, err)
	writeFile(t, p+".new", "BBBB")
	require.NoError(t, os.Chtimes(p+".new", fi.ModTime(), fi.ModTime()))
	require.NoError(t, os.Rename(p+".new", p))
	if runtime.GOOS != "windows" {
		assert.NotEqual(t, tag, statTag(t, p), "a new inode")
	}
	tag = statTag(t, p)
	later := fi.ModTime().Add(time.Second)
	require.NoError(t, os.Chtimes(p, later, later))
	assert.NotEqual(t, tag, statTag(t, p), "a new modification time")
}
