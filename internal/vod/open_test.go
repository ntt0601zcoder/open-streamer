package vod

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tempMount makes a directory holding the given files ('/'-separated paths
// to their contents) and returns the mounts {movies: dir} and the directory.
// The directory is resolved, so that a path under it is its real path.
func tempMount(t *testing.T, files map[string]string) (Mounts, string) {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	require.NoError(t, err)
	for p, body := range files {
		writeFile(t, filepath.Join(dir, filepath.FromSlash(p)), body)
	}
	m, errs := New([]Mount{{Name: "movies", Path: dir}})
	require.Empty(t, errs)
	return m, dir
}

func writeFile(t *testing.T, path, body string) {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(body), 0o644))
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks need a privilege here: %v", err)
		}
		t.Fatal(err)
	}
}

// assertClean checks that err carries no *fs.PathError and no text of the
// host path dir.
func assertClean(t *testing.T, err error, dir string) {
	t.Helper()
	if err == nil {
		return
	}
	var pe *fs.PathError
	assert.False(t, errors.As(err, &pe), "an *fs.PathError: %v", err)
	var le *os.LinkError
	assert.False(t, errors.As(err, &le), "an *os.LinkError: %v", err)
	assert.NotContains(t, err.Error(), dir)
}

func TestOpenEscapes(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"a.mp4": "AAAA", "sub/b.ts": "BB"})
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "o.mp4"), "OUT")
	require.NoError(t, os.Mkdir(filepath.Join(outside, "d"), 0o755))
	writeFile(t, filepath.Join(outside, "d", "x.ts"), "OUT")

	open := func(rel string) error {
		t.Helper()
		f, fi, err := m.Open("movies", rel)
		if err == nil {
			assert.True(t, fi.Mode().IsRegular())
			require.NoError(t, f.Close())
		}
		assertClean(t, err, dir)
		assertClean(t, err, outside)
		return err
	}
	stat := func(rel string) error {
		t.Helper()
		fi, err := m.Stat("movies", rel)
		if err == nil {
			assert.True(t, fi.Mode().IsRegular())
		}
		assertClean(t, err, dir)
		assertClean(t, err, outside)
		return err
	}

	f, fi, err := m.Open("movies", "a.mp4")
	require.NoError(t, err)
	b, err := io.ReadAll(f)
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.Equal(t, "AAAA", string(b))
	assert.Equal(t, int64(4), fi.Size())
	require.NoError(t, open("sub/b.ts"))
	require.NoError(t, stat("sub/b.ts"))

	symlink(t, "a.mp4", filepath.Join(dir, "in.mp4"))
	symlink(t, "../a.mp4", filepath.Join(dir, "sub", "up.mp4"))
	symlink(t, filepath.Join(outside, "o.mp4"), filepath.Join(dir, "out.mp4"))
	symlink(t, filepath.Join(outside, "d"), filepath.Join(dir, "outdir"))
	symlink(t, "../../"+filepath.Base(outside)+"/o.mp4", filepath.Join(dir, "sub", "climb.mp4"))
	symlink(t, filepath.Join(dir, "a.mp4"), filepath.Join(dir, "absin.mp4"))
	symlink(t, filepath.Join(dir, "gone.mp4"), filepath.Join(dir, "dangling.mp4"))
	symlink(t, "nothing.ts", filepath.Join(dir, "dangling.ts"))
	symlink(t, "loop.ts", filepath.Join(dir, "loop.ts"))

	for _, rel := range []string{"in.mp4", "sub/up.mp4"} {
		require.NoError(t, open(rel), rel)
		require.NoError(t, stat(rel), rel)
	}
	for _, rel := range []string{
		"out.mp4", "outdir/x.ts", "sub/climb.mp4", "absin.mp4", "dangling.mp4", "dangling.ts", "loop.ts",
		"missing.mp4", "sub/missing.ts", "nodir/a.mp4", "a.mp4/x.ts",
	} {
		assert.ErrorIs(t, open(rel), fs.ErrNotExist, rel)
		assert.ErrorIs(t, stat(rel), fs.ErrNotExist, rel)
	}

	// A path no VOD file can have never reaches the file system.
	for _, rel := range []string{"../a.mp4", "/a.mp4", "sub/../a.mp4", `sub\b.ts`, "", "a.mkv"} {
		_, _, err := m.Open("movies", rel)
		var pe *PathError
		assert.True(t, errors.As(err, &pe), "%q: %v", rel, err)
		_, err = m.Stat("movies", rel)
		assert.True(t, errors.As(err, &pe), "%q: %v", rel, err)
		_, err = m.Lstat("movies", rel)
		assert.True(t, errors.As(err, &pe), "%q: %v", rel, err)
	}

	require.NoError(t, os.Mkdir(filepath.Join(dir, "d.mp4"), 0o755))
	assert.ErrorIs(t, open("d.mp4"), ErrNotRegular)
	assert.ErrorIs(t, stat("d.mp4"), ErrNotRegular)

	// Lstat gives the link, Stat its target.
	lfi, err := m.Lstat("movies", "in.mp4")
	require.NoError(t, err)
	assert.NotZero(t, lfi.Mode()&fs.ModeSymlink)
	sfi, err := m.Stat("movies", "in.mp4")
	require.NoError(t, err)
	assert.True(t, sfi.Mode().IsRegular())
	afi, err := m.Stat("movies", "a.mp4")
	require.NoError(t, err)
	assert.True(t, os.SameFile(sfi, afi))
	lfi, err = m.Lstat("movies", "a.mp4")
	require.NoError(t, err)
	assert.True(t, os.SameFile(lfi, afi))
	// Lstat of a link that leaves the mount gives the link, which is inside.
	lfi, err = m.Lstat("movies", "out.mp4")
	require.NoError(t, err)
	assert.NotZero(t, lfi.Mode()&fs.ModeSymlink)
	// Lstat of a directory gives it (a delete refuses it).
	lfi, err = m.Lstat("movies", "d.mp4")
	require.NoError(t, err)
	assert.True(t, lfi.IsDir())
	_, err = m.Lstat("movies", "outdir/x.ts")
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assertClean(t, err, outside)
	_, err = m.Lstat("movies", "missing.ts")
	assert.ErrorIs(t, err, fs.ErrNotExist)

	// An unknown mount.
	two, _ := New([]Mount{{Name: "movies", Path: dir}, {Name: "clips", Path: dir}})
	_, _, err = two.Open("films", "a.mp4")
	var nm *NoMountError
	require.True(t, errors.As(err, &nm))
	assert.Equal(t, `no VOD mount is named "films"; the VOD mounts are: clips, movies`, err.Error())
	_, err = two.Stat("films", "a.mp4")
	require.True(t, errors.As(err, &nm))
	_, err = two.Lstat("films", "a.mp4")
	require.True(t, errors.As(err, &nm))
	_, _, err = Mounts{}.Open("films", "a.mp4")
	require.True(t, errors.As(err, &nm))
	assert.Equal(t, `no VOD mount is named "films"; no VOD mount is configured (add one under vod: in the config)`, err.Error())

	// A mount whose directory is missing, or is a file.
	gone, _ := New([]Mount{{Name: "gone", Path: filepath.Join(dir, "nothing")}, {Name: "plain", Path: filepath.Join(dir, "a.mp4")}})
	require.Len(t, gone.Names(), 2)
	for _, name := range []string{"gone", "plain"} {
		_, _, err = gone.Open(name, "a.mp4")
		assert.ErrorIs(t, err, ErrUnavailable)
		assertClean(t, err, dir)
		_, err = gone.Stat(name, "a.mp4")
		assert.ErrorIs(t, err, ErrUnavailable)
		_, err = gone.Lstat(name, "a.mp4")
		assert.ErrorIs(t, err, ErrUnavailable)
	}

	// An unreadable file.
	if runtime.GOOS != "windows" && os.Geteuid() != 0 {
		writeFile(t, filepath.Join(dir, "locked.ts"), "L")
		require.NoError(t, os.Chmod(filepath.Join(dir, "locked.ts"), 0))
		err := open("locked.ts")
		assert.ErrorIs(t, err, fs.ErrPermission)
		assert.NotErrorIs(t, err, fs.ErrNotExist)
		require.NoError(t, stat("locked.ts"), "a stat needs no read permission")
		require.NoError(t, os.Mkdir(filepath.Join(dir, "shut"), 0o755))
		writeFile(t, filepath.Join(dir, "shut", "s.ts"), "S")
		require.NoError(t, os.Chmod(filepath.Join(dir, "shut"), 0))
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "shut"), 0o755) })
		assert.ErrorIs(t, open("shut/s.ts"), fs.ErrPermission)
		assert.ErrorIs(t, stat("shut/s.ts"), fs.ErrPermission)
	}
}

func TestOpenRootSymlink(t *testing.T) {
	real := t.TempDir()
	writeFile(t, filepath.Join(real, "clips", "a.ts"), "TS")
	link := filepath.Join(t.TempDir(), "mount")
	symlink(t, real, link)
	m, errs := New([]Mount{{Name: "clips", Path: link}})
	require.Empty(t, errs)
	f, fi, err := m.Open("clips", "clips/a.ts")
	require.NoError(t, err)
	require.NoError(t, f.Close())
	assert.Equal(t, int64(2), fi.Size())
	_, err = m.Stat("clips", "clips/a.ts")
	require.NoError(t, err)
	lib := NewLibrary(func() Mounts { return m })
	assert.True(t, lib.Available("clips"))
	entries, _, err := lib.List("clips", "")
	require.NoError(t, err)
	require.Len(t, entries, 1)
	assert.Equal(t, "clips", entries[0].Name)
}

// TestOpenCause: a file from Open carries the host path in its name and in
// its errors; Cause strips it.
func TestOpenCause(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"a.mp4": "AAAA"})
	f, _, err := m.Open("movies", "a.mp4")
	require.NoError(t, err)
	assert.Contains(t, f.Name(), dir, "the file's name is the host path, as Open's comment says")
	require.NoError(t, f.Close())
	_, err = f.Read(make([]byte, 4))
	require.Error(t, err)
	var pe *fs.PathError
	require.True(t, errors.As(err, &pe), "a read error of the file is an *fs.PathError")
	assert.Contains(t, err.Error(), dir)
	for _, e := range []error{err, fmt.Errorf("ingest: vod: read: %w", err)} {
		c := Cause(e)
		assert.ErrorIs(t, c, os.ErrClosed)
		assertClean(t, c, dir)
	}
	le := &os.LinkError{Op: "rename", Old: filepath.Join(dir, "x"), New: filepath.Join(dir, "y"), Err: fs.ErrExist}
	assert.Equal(t, fs.ErrExist, Cause(le))
	assert.Equal(t, fs.ErrInvalid, Cause(os.NewSyscallError("fsync", fs.ErrInvalid)))
}

func TestMapErr(t *testing.T) {
	assert.Nil(t, mapErr("open", nil))
	err := mapErr("open", &fs.PathError{Op: "openat", Path: "/srv/secret/a.mp4", Err: fs.ErrPermission})
	assert.ErrorIs(t, err, fs.ErrPermission)
	assert.Equal(t, "vod: open: permission denied", err.Error())
	for _, e := range []error{
		fs.ErrNotExist, errors.New("path escapes from parent"), fs.ErrInvalid, fs.ErrExist,
		&fs.PathError{Op: "openat", Path: "/srv/secret/a.mp4", Err: errors.New("anything")},
	} {
		err := mapErr("stat", e)
		assert.ErrorIs(t, err, fs.ErrNotExist, "%v", e)
		assert.Equal(t, "vod: stat: file does not exist", err.Error())
	}
	assert.Equal(t, errors.New("x"), Cause(errors.New("x")), "a cause of another error is itself")
	assert.Nil(t, Cause(nil))
}

func TestErrorTexts(t *testing.T) {
	assert.Equal(t, "vod: conflict: the path is a directory", (&ConflictError{Reason: "the path is a directory"}).Error())
	assert.Equal(t, "vod: path: the path is empty", (&PathError{Reason: "the path is empty"}).Error())
	e := &ioError{op: "open", cause: errors.New("boom")}
	assert.Equal(t, "vod: open: the file system failed", e.Error())
	assert.ErrorIs(t, e, ErrIO)
	assert.False(t, strings.Contains(e.Error(), "boom"), "the cause is for the log only")
}
