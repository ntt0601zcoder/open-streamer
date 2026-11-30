//go:build unix

package dvr

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestSyncDir(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, syncDir(dir))
	require.NoError(t, osFiles.SyncDir(dir))
	assert.Error(t, syncDir(filepath.Join(dir, "missing")))
}

func TestSymlinksAreNotFollowed(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	victim := filepath.Join(other, "victim")
	require.NoError(t, os.WriteFile(victim, []byte("keep me"), 0o640))
	unchanged := func() {
		t.Helper()
		b, err := os.ReadFile(victim)
		require.NoError(t, err)
		require.Equal(t, "keep me", string(b))
	}

	// A temp file planted as a symlink is replaced, never written through.
	require.NoError(t, os.Symlink(victim, filepath.Join(dir, "state.json.tmp")))
	require.NoError(t, writeAtomic(dir, "state.json", []byte("{}"), osFiles))
	unchanged()
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	require.NoError(t, err)
	assert.Equal(t, "{}", string(b))

	// removeTemps removes a symlinked *.tmp (the link), not its target.
	require.NoError(t, os.Symlink(victim, filepath.Join(dir, "meta.json.tmp")))
	require.NoError(t, removeTemps(dir, osFiles))
	_, err = os.Lstat(filepath.Join(dir, "meta.json.tmp"))
	require.ErrorIs(t, err, fs.ErrNotExist)
	unchanged()

	// Recovery refuses an .idx or a .dat that is a symlink, and truncates nothing.
	for _, ext := range []string{"idx", "dat"} {
		d := t.TempDir()
		w, _ := writeChunk(t, d, osFiles, 2)
		w.abandon()
		name := filepath.Join(d, chunkName(0, ext))
		require.NoError(t, os.Remove(name))
		require.NoError(t, os.Symlink(victim, name))
		_, ok, _, err := recoverChunk(d, 0, osFiles)
		require.Error(t, err, ext)
		assert.NotContains(t, err.Error(), d)
		assert.False(t, ok)
		unchanged()
	}
	// A symlinked .dat whose .idx is missing is removed (the link), its target kept.
	d := t.TempDir()
	require.NoError(t, os.Symlink(victim, filepath.Join(d, chunkName(0, "dat"))))
	_, ok, _, err := recoverChunk(d, 0, osFiles)
	require.NoError(t, err)
	assert.False(t, ok)
	unchanged()
}
