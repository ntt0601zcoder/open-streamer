//go:build unix

package vod

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// nonblock is added to every open, so that a FIFO never blocks it.
const nonblock = syscall.O_NONBLOCK

// ioErrnos are the errors of ErrIO (R-V5).
var ioErrnos = []error{syscall.EMFILE, syscall.ENFILE, syscall.EIO, syscall.ENOMEM}

// fullErrnos are the errors of ErrFull.
var fullErrnos = []error{syscall.ENOSPC, syscall.EDQUOT}

// openDir opens the directory dir of r ("" is r's own) without blocking.
func openDir(r *os.Root, dir string) (*os.File, error) {
	if dir == "" {
		dir = "."
	}
	return rootOpenFile(r, filepath.FromSlash(dir), os.O_RDONLY|nonblock, 0)
}

// syncDir fsyncs the directory dir of r, making a rename or a removal in it
// durable. A file system that cannot fsync a directory at all (EINVAL,
// ENOTSUP) is not a failure.
func syncDir(r *os.Root, dir string) error {
	d, err := openDir(r, dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }() // read only
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) {
		return err
	}
	return nil
}

// setDirMode sets the mode of the directory dir of r, whatever the umask.
func setDirMode(r *os.Root, dir string, mode fs.FileMode) error {
	d, err := openDir(r, dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }() // only its mode changes
	return d.Chmod(mode)
}

// setFileMode sets the mode of the open file f, whatever the umask.
func setFileMode(f *os.File, mode fs.FileMode) error { return f.Chmod(mode) }
