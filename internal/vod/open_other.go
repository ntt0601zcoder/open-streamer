//go:build !unix

package vod

import (
	"io/fs"
	"os"
	"path/filepath"
)

// nonblock is 0: outside Unix there is no FIFO in a directory to block on.
const nonblock = 0

// ioErrnos is empty outside Unix: every other failure is a missing file.
var ioErrnos []error

// fullErrnos is empty outside Unix: a full disk is ErrWrite.
var fullErrnos []error

// openDir opens the directory dir of r ("" is r's own).
func openDir(r *os.Root, dir string) (*os.File, error) {
	if dir == "" {
		dir = "."
	}
	return rootOpenFile(r, filepath.FromSlash(dir), os.O_RDONLY, 0)
}

// syncDir does nothing: outside Unix a directory cannot be fsynced, and a
// rename is made durable by the file system.
func syncDir(*os.Root, string) error { return nil }

// setDirMode does nothing: outside Unix the mode bits do not apply.
func setDirMode(*os.Root, string, fs.FileMode) error { return nil }

// setFileMode does nothing: outside Unix the mode bits do not apply.
func setFileMode(*os.File, fs.FileMode) error { return nil }
