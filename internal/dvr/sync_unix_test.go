//go:build unix

package dvr

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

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
	// A summary planted as a symlink is not read through (the final review's Minor 1).
	{
		d := t.TempDir()
		w, _ := writeChunk(t, d, osFiles, 2)
		_, err := w.seal(counters{})
		require.NoError(t, err)
		target := filepath.Join(other, "real.sum")
		require.NoError(t, os.Rename(filepath.Join(d, chunkName(0, "sum")), target))
		require.NoError(t, os.Symlink(target, filepath.Join(d, chunkName(0, "sum"))))
		_, err = readSummary(d, 0, osFiles)
		require.Error(t, err)
		assert.NotContains(t, err.Error(), d)
	}
	// A symlinked .dat whose .idx is missing is removed (the link), its target kept.
	d := t.TempDir()
	require.NoError(t, os.Symlink(victim, filepath.Join(d, chunkName(0, "dat"))))
	_, ok, _, err := recoverChunk(d, 0, osFiles)
	require.NoError(t, err)
	assert.False(t, ok)
	unchanged()
}

// TestRecordingDirIsNotALink: a recording's directory that is a symbolic link is refused at the open, so a Recorder
// for a configured stream of that name writes nothing through it (the final review's Minor 3).
func TestRecordingDirIsNotALink(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	require.NoError(t, os.Symlink(other, filepath.Join(dir, "cam")))
	clk := newClock(t0)
	l := openLib(t, Options{Dir: dir, Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 2, 2*sec)
	f.Close(StopStreamStopped)
	drain(t, r.rec)
	in := r.rec.info()
	assert.NotEmpty(t, in.LastError)
	assert.NotContains(t, in.LastError, dir)
	assert.Equal(t, uint64(2), in.Dropped.Write)
	entries, err := os.ReadDir(other)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing written through the link")

	// A recording whose directory is made later is checked once it exists too.
	rec := newRecording("cam2", filepath.Join(dir, "cam2"), recEnv{now: clk.Now})
	t.Cleanup(func() { closeRec(t, rec) })
	<-rec.ready()
	require.NoError(t, rec.opened())
	require.NoError(t, os.Symlink(other, filepath.Join(dir, "cam2")))
	g := rec.begin(twoSec, day)
	feed(clk, g, newSrc(epoch(0, 0, t0.Add(time.Minute), vid(0))), 1, 2*sec)
	g.Close(StopStreamStopped)
	drain(t, rec)
	assert.Equal(t, uint64(1), rec.info().Dropped.Write)
	entries, err = os.ReadDir(other)
	require.NoError(t, err)
	assert.Empty(t, entries, "nothing written through the link")
}
