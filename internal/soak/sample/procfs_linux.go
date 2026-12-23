package sample

import (
	"os"
	"syscall"
)

func readFile(path string) ([]byte, error) { return os.ReadFile(path) }

// listDir returns the names in a directory.
func listDir(path string) ([]string, error) {
	d, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer func() { _ = d.Close() }()
	return d.Readdirnames(-1)
}

// diskFree is the space that a user may still fill in the file system of
// path, in bytes.
func diskFree(path string) (uint64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, failUnreadable
	}
	return st.Bavail * uint64(st.Bsize), nil
}
