package vod

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// The seams of the tests over the file system.
var (
	openRoot     = os.OpenRoot
	rootOpenFile = func(r *os.Root, name string, flag int, perm fs.FileMode) (*os.File, error) {
		return r.OpenFile(name, flag, perm)
	}
)

// lookup returns a *NoMountError when m has no mount name.
func (m Mounts) lookup(name string) error {
	if _, ok := m.roots[name]; !ok {
		return &NoMountError{Name: name, Names: m.Names()}
	}
	return nil
}

// root opens the directory of the mount name: ErrUnavailable when it
// cannot be opened, ErrIO when the file system failed. The caller closes
// it.
func (m Mounts) root(op, name string) (*os.Root, error) {
	if err := m.lookup(name); err != nil {
		return nil, err
	}
	r, err := openRoot(m.roots[name])
	if err != nil {
		if isIOErr(err) {
			return nil, &ioError{op: op, cause: bare(err)}
		}
		return nil, ErrUnavailable
	}
	return r, nil
}

// checked runs the mount and path checks of a file and opens its mount.
func (m Mounts) checked(op, name, rel string) (*os.Root, error) {
	if err := m.lookup(name); err != nil {
		return nil, err
	}
	if _, err := CheckPath(rel); err != nil {
		return nil, err
	}
	return m.root(op, name)
}

// Open opens the file rel of mount name through os.Root (R-V5): never out
// of the mount, never blocked by a FIFO, and only a regular file
// (ErrNotRegular). Errors map by R-V5's whitelist: fs.ErrPermission, ErrIO,
// or fs.ErrNotExist for everything else the root reports (an escape
// included); none carries a host path.
//
// The returned *os.File does carry the host path: f.Name() and every
// *fs.PathError of its Read, Seek, Stat and Close hold it. A caller never
// shows f.Name(), and passes an error of the file through Cause before it
// logs it; such an error never reaches an answer, a status or last_error.
func (m Mounts) Open(name, rel string) (*os.File, os.FileInfo, error) {
	r, err := m.checked("open", name, rel)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = r.Close() }() // the file stays open without its root
	f, err := rootOpenFile(r, filepath.FromSlash(rel), os.O_RDONLY|nonblock, 0)
	if err != nil {
		return nil, nil, mapErr("open", err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close() // read only
		return nil, nil, mapErr("open", err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close() // read only
		return nil, nil, ErrNotRegular
	}
	return f, fi, nil
}

// Stat is Open's lookup without the open, symlinks followed, by the same
// mapping (an input's file, R-V16).
func (m Mounts) Stat(name, rel string) (os.FileInfo, error) {
	r, err := m.checked("stat", name, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }() // read only
	fi, err := r.Stat(filepath.FromSlash(rel))
	if err != nil {
		return nil, mapErr("stat", err)
	}
	if !fi.Mode().IsRegular() {
		return nil, ErrNotRegular
	}
	return fi, nil
}

// Lstat is Stat with the last segment not followed (a delete's target,
// R-V16), by the same mapping. It may return a link, a directory or a FIFO.
func (m Mounts) Lstat(name, rel string) (os.FileInfo, error) {
	r, err := m.checked("lstat", name, rel)
	if err != nil {
		return nil, err
	}
	defer func() { _ = r.Close() }() // read only
	fi, err := r.Lstat(filepath.FromSlash(rel))
	if err != nil {
		return nil, mapErr("lstat", err)
	}
	return fi, nil
}

// mapErr maps an error of os.Root by R-V5's whitelist: a permission error,
// an ErrIO, or fs.ErrNotExist for anything else (an escape, ELOOP, ENOTDIR,
// ENAMETOOLONG, a dangling link). No stdlib text is matched and none is
// kept.
func mapErr(op string, err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, fs.ErrPermission):
		return fmt.Errorf("vod: %s: %w", op, fs.ErrPermission)
	case isIOErr(err):
		return &ioError{op: op, cause: bare(err)}
	}
	return fmt.Errorf("vod: %s: %w", op, fs.ErrNotExist)
}

// isIOErr reports whether err is one of the errnos of ErrIO.
func isIOErr(err error) bool {
	for _, e := range ioErrnos {
		if errors.Is(err, e) {
			return true
		}
	}
	return false
}

// writeErr maps a failure to write: ErrFull for space or quota, else
// ErrWrite, each wrapping the cause without its path.
func writeErr(err error) error {
	if err == nil {
		return nil
	}
	cause := bare(err)
	for _, e := range fullErrnos {
		if errors.Is(cause, e) {
			return fmt.Errorf("%w: %w", ErrFull, cause)
		}
	}
	return fmt.Errorf("%w: %w", ErrWrite, cause)
}
