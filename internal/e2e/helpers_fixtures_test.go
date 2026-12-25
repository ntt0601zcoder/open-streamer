package e2e

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// Fixtures, the looped and live clips, and the package's scratch directory.

// apFLV is the tags of testdata/fixtures/h264_aac.flv.
var apFLV = sync.OnceValues(func() ([]rtmp.FLVTag, error) {
	b, err := os.ReadFile(fxFixture("h264_aac.flv"))
	if err != nil {
		return nil, err
	}
	return rtmp.ReadFLV(bytes.NewReader(b))
})

// liveClip writes h264_aac.ts looped clipPasses times into a temporary file
// and returns its path. ffmpeg's concat demuxer keeps the timestamps
// continuous and every keyframe; -stream_loop drops the first keyframe of
// each loop.
func liveClip(t *testing.T, ffmpeg string) string {
	t.Helper()
	src, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", "h264_aac.ts"))
	require.NoError(t, err)
	dir := t.TempDir()
	var list strings.Builder
	for range clipPasses {
		fmt.Fprintf(&list, "file '%s'\n", src)
	}
	listPath := filepath.Join(dir, "list.txt")
	require.NoError(t, os.WriteFile(listPath, []byte(list.String()), 0o600))
	out := filepath.Join(dir, "clip.ts")
	b, err := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", "-f", "mpegts", out).CombinedOutput()
	require.NoError(t, err, e2eShow(string(b)))
	return out
}

// loopClip writes the fixture name repeated passes times, cut to span when
// that is positive, into a temporary file and returns its path (see
// liveClip for why concat rather than -stream_loop).
func loopClip(t *testing.T, ffmpeg, name string, passes int, span time.Duration) string {
	t.Helper()
	src, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", name))
	require.NoError(t, err)
	dir := t.TempDir()
	var list strings.Builder
	for range passes {
		fmt.Fprintf(&list, "file '%s'\n", src)
	}
	listPath := filepath.Join(dir, "list.txt")
	require.NoError(t, os.WriteFile(listPath, []byte(list.String()), 0o600))
	out := filepath.Join(dir, "clip.ts")
	args := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-f", "concat", "-safe", "0", "-i", listPath}
	if span > 0 {
		args = append(args, "-t", fmt.Sprintf("%.1f", span.Seconds()))
	}
	b, err := exec.CommandContext(t.Context(), ffmpeg, append(args, "-c", "copy", "-f", "mpegts", out)...).CombinedOutput()
	require.NoError(t, err, e2eShow(string(b)))
	return out
}

func fixtureBytes(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", name))
	require.NoError(t, err)
	return b
}

// fixtureFile is a fixture's absolute file:// URL.
func fixtureFile(t *testing.T, name string) string {
	t.Helper()
	p, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", name))
	require.NoError(t, err)
	return fileURL(p, "")
}

// loopedFixture is a fixture's Clock steps looped n times as one timeline
// (loopSteps).
func loopedFixture(t *testing.T, name string, n int) []step {
	t.Helper()
	return loopSteps(clockSteps(t, name, newFakeClock(packT0).Now), n)
}

// The harness's VOD mounts (R-V19): fixtures is testdata/fixtures, and
// scratch a directory of the test process, made at its first use and
// removed by TestMain. Both paths are absolute with their symlinks
// resolved, so each is the real directory; a failure to make or resolve
// one panics, as passwordHash does for a bad salt.
var (
	e2eFixtures = sync.OnceValue(func() string {
		p, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures"))
		if err != nil {
			panic(fmt.Sprintf("e2e: the fixtures directory: %v", err))
		}
		return e2eReal(p)
	})
	e2eScratch = sync.OnceValue(func() string {
		dir := e2eMakeScratch("")
		if e2eGuard(dir) != nil && runtime.GOOS != "windows" {
			// A TMPDIR under a directory the VOD guard refuses (such as
			// /run/user/1000): /tmp instead. The guard is not weakened;
			// startServerWith fails the scenario if /tmp is refused too.
			_ = os.RemoveAll(dir)
			e2eScratchMade = ""
			dir = e2eMakeScratch("/tmp")
		}
		return dir
	})
	// e2eScratchMade is the directory e2eScratch made, "" if none:
	// TestMain removes it once every test is done.
	e2eScratchMade string
)

// e2eMakeScratch makes the scratch directory under parent ("" for the
// system's temporary directory) and returns its real path.
func e2eMakeScratch(parent string) string {
	d, err := os.MkdirTemp(parent, "osv2-e2e-scratch-")
	if err != nil {
		panic(fmt.Sprintf("e2e: the scratch directory: %v", err))
	}
	e2eScratchMade = d
	return e2eReal(d)
}

// e2eReal is the path p with its symlinks resolved.
func e2eReal(p string) string {
	r, err := filepath.EvalSymlinks(p)
	if err != nil {
		panic(fmt.Sprintf("e2e: resolving a harness mount: %v", err))
	}
	return r
}

// e2eGuard is why the VOD guard refuses dir as a mount, nil if it does not.
func e2eGuard(dir string) error {
	_, errs := vod.New([]vod.Mount{{Name: "scratch", Path: dir}})
	if len(errs) == 0 {
		return nil
	}
	if cause := errors.Unwrap(errs[0]); cause != nil {
		return cause // without the "vod[0].path: " of the list entry
	}
	return errs[0]
}

// scratchDir makes a new directory in the scratch mount, removed when the
// test ends, and returns its path.
func scratchDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp(e2eScratch(), "t-")
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(dir)) })
	return dir
}

// scratchInput is the VOD input of the file base in dir, a scratchDir.
func scratchInput(dir, base string) string {
	return "scratch://" + filepath.Base(dir) + "/" + base
}

// scratchURL copies the file src into a new scratch/<unique>/ (removed
// when the test ends) and returns it as a VOD input:
// scratch://<unique>/<base of src>.
func scratchURL(t *testing.T, src string) string {
	t.Helper()
	dir := scratchDir(t)
	in, err := os.Open(src)
	require.NoError(t, err)
	defer func() { _ = in.Close() }()
	base := filepath.Base(src)
	out, err := os.OpenFile(filepath.Join(dir, base), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	require.NoError(t, err)
	_, err = io.Copy(out, in)
	require.NoError(t, errors.Join(err, out.Close()))
	return scratchInput(dir, base)
}

// clipLimit is how far into a clip a scenario may run: past it the
// source would end under the test, which is a new epoch.
const clipLimit = 100 * time.Second

// fxClip writes h264_aac.ts srvPasses times back to back into a file of
// its own in a new directory of the scratch mount, with ffmpeg's concat
// demuxer and stream copy as liveClip does (continuous timestamps, every
// keyframe kept), and returns it as a VOD input (scratch://<unique>/clip.ts).
// A VOD input always loops, but a scenario ends before the clip does: one
// paced pass, one epoch. Two calls are the same media under two paths, so
// two URL texts. The test fails if it is still running clipLimit after
// the call.
func fxClip(t *testing.T, ffmpeg string) string {
	t.Helper()
	src, err := filepath.Abs(filepath.Join("..", "..", "testdata", "fixtures", "h264_aac.ts"))
	require.NoError(t, err)
	dir := t.TempDir()
	var list strings.Builder
	for range srvPasses {
		fmt.Fprintf(&list, "file '%s'\n", src)
	}
	listPath := filepath.Join(dir, "list.txt")
	require.NoError(t, os.WriteFile(listPath, []byte(list.String()), 0o600))
	clipDir := scratchDir(t)
	out := filepath.Join(clipDir, "clip.ts")
	b, err := exec.CommandContext(t.Context(), ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "concat", "-safe", "0", "-i", listPath, "-c", "copy", "-f", "mpegts", out).CombinedOutput()
	require.NoError(t, err, e2eShow(string(b)))
	written := time.Now()
	t.Cleanup(func() {
		if d := time.Since(written); d > clipLimit {
			t.Errorf("the test ran %v past the writing of %s, a clip of %d s: its source may have ended under it, "+
				"so its epoch counts prove nothing", d.Round(time.Second), e2eShow(out), 6*srvPasses)
		}
	})
	return scratchInput(clipDir, "clip.ts")
}

// fxCopy writes the file src to dst, its directory made, through a hidden
// temporary file and a rename, so that a reader sees no partial file.
func fxCopy(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	tmp := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".part")
	require.NoError(t, os.WriteFile(tmp, b, 0o644))
	require.NoError(t, os.Rename(tmp, dst))
}

// fxFixture is the path of a fixture.
func fxFixture(name string) string {
	return filepath.Join(e2eFixtures(), name)
}
