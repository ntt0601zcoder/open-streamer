//go:build unix

package vod

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// mkfifo makes a FIFO at path. Its cleanup opens it read-write, which never
// blocks, so that an open stuck on it (a failed test) is released.
func mkfifo(t *testing.T, path string) {
	t.Helper()
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	t.Cleanup(func() {
		if fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			_ = syscall.Close(fd)
		}
	})
}

func init() { makeFIFO = mkfifo }

func TestOpenFIFO(t *testing.T) {
	m, dir := tempMount(t, nil)
	mkfifo(t, filepath.Join(dir, "f.ts"))
	var openErr, statErr, lstatErr error
	var lfi os.FileInfo
	within(t, func() {
		_, _, openErr = m.Open("movies", "f.ts")
		_, statErr = m.Stat("movies", "f.ts")
		lfi, lstatErr = m.Lstat("movies", "f.ts")
	})
	assert.ErrorIs(t, openErr, ErrNotRegular)
	assert.ErrorIs(t, statErr, ErrNotRegular)
	require.NoError(t, lstatErr, "Lstat gives what is there")
	assert.NotZero(t, lfi.Mode()&fs.ModeNamedPipe)

	lib := NewLibrary(func() Mounts { return m })
	within(t, func() {
		_, _, openErr = lib.Open("movies", "f.ts")
	})
	assert.ErrorIs(t, openErr, ErrNotRegular)
	within(t, func() { openErr = lib.Delete("movies", "f.ts", "") })
	assert.ErrorIs(t, openErr, ErrNotRegular)
}

func TestOpenIOError(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"a.mp4": "A"})
	for _, errno := range []syscall.Errno{syscall.EMFILE, syscall.ENFILE, syscall.EIO, syscall.ENOMEM} {
		restore := rootOpenFile
		rootOpenFile = func(*os.Root, string, int, fs.FileMode) (*os.File, error) {
			return nil, &fs.PathError{Op: "openat", Path: filepath.Join(dir, "a.mp4"), Err: errno}
		}
		_, _, err := m.Open("movies", "a.mp4")
		rootOpenFile = restore
		require.ErrorIs(t, err, ErrIO, "%v", errno)
		assert.NotErrorIs(t, err, fs.ErrNotExist)
		assert.Equal(t, errno, Cause(err), "the cause is the errno, without the path")
		assertClean(t, err, dir)
		assert.Equal(t, "vod: open: the file system failed", err.Error())
	}

	restore := openRoot
	openRoot = func(string) (*os.Root, error) {
		return nil, &fs.PathError{Op: "open", Path: dir, Err: syscall.EMFILE}
	}
	_, _, err := m.Open("movies", "a.mp4")
	assert.ErrorIs(t, err, ErrIO, "descriptors exhausted at the root are no missing directory")
	assert.Equal(t, syscall.EMFILE, Cause(err))
	lib := NewLibrary(func() Mounts { return m })
	assert.False(t, lib.Available("movies"))
	_, _, err = lib.List("movies", "")
	assert.ErrorIs(t, err, ErrIO)
	openRoot = restore

	for _, errno := range []syscall.Errno{syscall.ELOOP, syscall.ENOTDIR, syscall.ENAMETOOLONG, syscall.ENOENT, syscall.EINVAL} {
		err := mapErr("open", &fs.PathError{Op: "openat", Path: dir, Err: errno})
		assert.ErrorIs(t, err, fs.ErrNotExist, "%v", errno)
		assertClean(t, err, dir)
	}
	for _, errno := range []syscall.Errno{syscall.EACCES, syscall.EPERM} {
		assert.ErrorIs(t, mapErr("open", errno), fs.ErrPermission, "%v", errno)
	}
}

func TestWriteErr(t *testing.T) {
	for errno, want := range map[syscall.Errno]error{syscall.ENOSPC: ErrFull, syscall.EDQUOT: ErrFull, syscall.EIO: ErrWrite, syscall.EROFS: ErrWrite} {
		err := writeErr(&fs.PathError{Op: "write", Path: "/srv/secret/.a.ts.0123abcd.vodtmp", Err: errno})
		assert.ErrorIs(t, err, want, "%v", errno)
		assert.ErrorIs(t, err, errno, "%v: it wraps the cause", errno)
		assert.NotContains(t, err.Error(), "/srv/secret")
	}
	err := writeErr(&os.LinkError{Op: "rename", Old: "/srv/x", New: "/srv/y", Err: syscall.ENOSPC})
	assert.ErrorIs(t, err, ErrFull)
	assert.NotContains(t, err.Error(), "/srv")
	assert.Nil(t, writeErr(nil))
	assert.ErrorIs(t, writeErr(os.NewSyscallError("fsync", syscall.EDQUOT)), ErrFull)
}

func TestPutFullDisk(t *testing.T) {
	m, dir := tempMount(t, nil)
	lib := NewLibrary(func() Mounts { return m })
	restore := tempWrite
	tempWrite = func(*os.File, []byte) (int, error) {
		return 0, &fs.PathError{Op: "write", Path: dir, Err: syscall.ENOSPC}
	}
	_, _, err := lib.Put(context.Background(), "movies", "new/a.ts", strings.NewReader(tsBody(400)), "", false)
	tempWrite = restore
	require.ErrorIs(t, err, ErrFull)
	assertClean(t, err, dir)
	assertNoTemp(t, dir)
	_, statErr := os.Stat(filepath.Join(dir, "new"))
	assert.ErrorIs(t, statErr, fs.ErrNotExist, "the directory the upload made is gone")
}

func TestLibraryPermissions(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads and writes everything")
	}
	m, dir := tempMount(t, map[string]string{"ro/a.ts": tsBody(10)})
	lib := NewLibrary(func() Mounts { return m })
	require.NoError(t, os.Chmod(filepath.Join(dir, "ro"), 0o555))
	t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "ro"), 0o755) })
	_, _, err := lib.Put(context.Background(), "movies", "ro/b.ts", strings.NewReader(tsBody(10)), "", false)
	assert.ErrorIs(t, err, ErrWrite)
	assertClean(t, err, dir)
	err = lib.Delete("movies", "ro/a.ts", "")
	assert.ErrorIs(t, err, fs.ErrPermission)
	assertClean(t, err, dir)
	_, _, err = lib.Put(context.Background(), "movies", "ro/sub/b.ts", strings.NewReader(tsBody(10)), "", false)
	assert.ErrorIs(t, err, ErrWrite)

	require.NoError(t, os.Chmod(filepath.Join(dir, "ro"), 0))
	_, _, err = lib.List("movies", "ro")
	assert.ErrorIs(t, err, fs.ErrPermission)
	assert.True(t, errors.Is(err, fs.ErrPermission) && !strings.Contains(err.Error(), dir))
}

// TestPutIOError: descriptors exhausted while an upload makes its directory
// or its temp file is ErrIO (503), not ErrWrite, and leaves nothing.
func TestPutIOError(t *testing.T) {
	m, dir := tempMount(t, map[string]string{"old/x.ts": "X"})
	lib := NewLibrary(func() Mounts { return m })
	restore := rootOpenFile
	t.Cleanup(func() { rootOpenFile = restore })

	rootOpenFile = func(r *os.Root, name string, flag int, perm fs.FileMode) (*os.File, error) {
		if flag&os.O_CREATE != 0 {
			return nil, &fs.PathError{Op: "openat", Path: filepath.Join(dir, name), Err: syscall.EMFILE}
		}
		return r.OpenFile(name, flag, perm)
	}
	_, _, err := lib.Put(context.Background(), "movies", "old/a.ts", strings.NewReader(tsBody(10)), "", false)
	require.ErrorIs(t, err, ErrIO)
	assert.NotErrorIs(t, err, ErrWrite)
	assert.Equal(t, syscall.EMFILE, Cause(err))
	assertClean(t, err, dir)
	_, _, err = lib.Put(context.Background(), "movies", "new/a.ts", strings.NewReader(tsBody(10)), "", false)
	require.ErrorIs(t, err, ErrIO)
	_, statErr := os.Stat(filepath.Join(dir, "new"))
	assert.ErrorIs(t, statErr, fs.ErrNotExist, "the directory the upload made is gone")

	// The directory's mode is set through an open of it: ENFILE there too.
	rootOpenFile = func(r *os.Root, name string, flag int, perm fs.FileMode) (*os.File, error) {
		if name == "made" {
			return nil, &fs.PathError{Op: "openat", Path: filepath.Join(dir, name), Err: syscall.ENFILE}
		}
		return r.OpenFile(name, flag, perm)
	}
	_, _, err = lib.Put(context.Background(), "movies", "made/a.ts", strings.NewReader(tsBody(10)), "", false)
	require.ErrorIs(t, err, ErrIO)
	assert.Equal(t, syscall.ENFILE, Cause(err))
	_, statErr = os.Stat(filepath.Join(dir, "made"))
	assert.ErrorIs(t, statErr, fs.ErrNotExist)
	assertNoTemp(t, dir)
}
