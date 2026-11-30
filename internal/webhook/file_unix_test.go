//go:build unix

package webhook

import (
	"bufio"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

var (
	umaskOnce sync.Once
	umaskVal  fs.FileMode
)

// processUmask returns the umask, read once: from /proc where it is
// there, which changes nothing, else by setting it and back.
func processUmask() fs.FileMode {
	umaskOnce.Do(func() {
		if f, err := os.Open("/proc/self/status"); err == nil {
			defer func() { _ = f.Close() }()
			sc := bufio.NewScanner(f)
			for sc.Scan() {
				if v, ok := strings.CutPrefix(sc.Text(), "Umask:"); ok {
					if n, err := strconv.ParseUint(strings.TrimSpace(v), 8, 32); err == nil {
						umaskVal = fs.FileMode(n)
						return
					}
				}
			}
		}
		old := syscall.Umask(0o022)
		syscall.Umask(old)
		umaskVal = fs.FileMode(old)
	})
	return umaskVal
}

// assertMode asserts path's permission bits are want less the umask (F16).
func assertMode(t *testing.T, path string, want fs.FileMode) {
	t.Helper()
	fi, err := os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, want&^processUmask(), fi.Mode().Perm(), path)
}

// TestFileNotRegularFIFO is TestFileNotRegular's FIFO row: a FIFO with no
// reader, at the path or behind an in-root symlink, is refused and the
// delivery returns (the open is non-blocking).
func TestFileNotRegularFIFO(t *testing.T) {
	root := t.TempDir()
	fifo := filepath.Join(root, "events.jsonl")
	require.NoError(t, syscall.Mkfifo(fifo, 0o600))
	symlink(t, "events.jsonl", filepath.Join(root, "link.jsonl"))
	for _, name := range []string{"events.jsonl", "link.jsonl"} {
		for _, maxBytes := range []int64{0, 1} {
			k := newFileSink(root, filepath.Join(root, name), maxBytes, 2, nil)
			done := make(chan *failure, 1)
			go func() { done <- deliverErr(t, k, []byte("{}")) }()
			var f *failure
			select {
			case f = <-done:
			case <-time.After(waitFor):
				t.Fatalf("%s: the delivery blocked on a FIFO", name)
			}
			require.NotNil(t, f, name)
			op := map[string]string{"events.jsonl": "lstat", "link.jsonl": "open"}[name]
			assert.Equal(t, "webhook: file: "+op+" "+name+": not a regular file", f.Error())
			assert.NoFileExists(t, filepath.Join(root, name+".1"))
		}
	}
	fi, err := os.Lstat(fifo)
	require.NoError(t, err)
	assert.NotZero(t, fi.Mode()&fs.ModeNamedPipe, "the FIFO keeps its name")
}
