package sample_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
)

func TestReadTool(t *testing.T) {
	got := sample.ReadTool(filepath.Join("testdata", "proc"))
	require.Equal(t, uint64(81920<<10), got.RSS)
	require.InDelta(t, 3.5, got.CPU, 0)
	require.NotZero(t, got.Heap)
	require.NotZero(t, got.Goroutines)

	got = sample.ReadTool(t.TempDir())
	require.Zero(t, got.RSS)
	require.Zero(t, got.CPU)
	require.NotZero(t, got.Heap)
}
