//go:build unix

package geoip

import (
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Opening a FIFO that nobody writes to waits for ever, and an apply opens
// the DB while it holds the config's mutex: Open refuses it by its kind.
func TestOpenFIFO(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret-dir-123.mmdb")
	require.NoError(t, syscall.Mkfifo(path, 0o600))
	t.Cleanup(func() { // releases an Open that is stuck, in a failed test
		if fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK, 0); err == nil {
			_ = syscall.Close(fd)
		}
	})
	got := make(chan error, 1)
	go func() {
		_, err := Open(path)
		got <- err
	}()
	select {
	case err := <-got:
		require.ErrorIs(t, err, ErrRead)
		assert.NotContains(t, err.Error(), "secret-dir-123")
	case <-time.After(10 * time.Second):
		require.FailNow(t, "Open waits for a writer")
	}
}
