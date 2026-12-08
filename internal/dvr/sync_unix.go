//go:build unix

package dvr

import (
	"errors"
	"os"
	"syscall"
)

// syncDir fsyncs the directory, making a rename or a new file in it durable.
// A file system that cannot fsync a directory at all (EINVAL, ENOTSUP) is not
// a failure: there is nothing more to wait for.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }() // read only: a close error loses nothing
	if err := d.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) && !errors.Is(err, syscall.ENOTSUP) {
		return err
	}
	return nil
}

// oNoFollow makes an open fail on a symlink, so recovery never truncates a file outside the recording.
const oNoFollow = syscall.O_NOFOLLOW
