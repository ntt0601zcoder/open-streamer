//go:build unix

package ingest

import (
	"context"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

func TestVODNotRegular(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syscall.Mkfifo(filepath.Join(dir, "a.ts"), 0o600))
	m := mounts(t, "m", dir)
	done := make(chan error, 1)
	go func() {
		_, err := Open(context.Background(), "m://a.ts", Env{VOD: func() vod.Mounts { return m }})
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
		assert.Equal(t, "ingest: vod: m://a.ts: not a regular file", err.Error())
		assert.ErrorIs(t, err, vod.ErrNotRegular)
	case <-time.After(time.Second):
		t.Fatal("the open of a FIFO blocked")
	}
}
