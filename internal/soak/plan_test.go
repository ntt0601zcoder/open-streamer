package soak_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestPinnedImages(t *testing.T) {
	require.Equal(t, soak.Images{
		FFmpeg:     "linuxserver/ffmpeg:8.0.1@sha256:c72eaf699cb104e84c5292ee9b2a65bf3110738dec113d7cfcef02d7bc21b056",
		MediaMTX:   "bluenviron/mediamtx:1.21.3@sha256:59e43552f3be43695b70c19424dc2a42fcec18075f88d91561a24ac5d70a586c",
		Playwright: "mcr.microsoft.com/playwright:v1.65.1-noble@sha256:1507cbfc550a63a6b7396791ca4f00df17beb56342d2447b3f106c306f525579",
	}, soak.PinnedImages())
}

func TestGuardPathsIncludeRelease(t *testing.T) {
	p := allStreamsPlan()
	require.Equal(t, []string{
		"/etc/openstreamer/openstreamer.yaml", "/etc/openstreamer/tls", "/var/lib/openstreamer", "/srv/media",
		"/etc/openstreamer", "/usr/local/lib/openstreamer",
	}, p.GuardPaths())
	require.Equal(t, p.Layout.Paths(), p.GuardPaths())
	p.ReleaseDir = "/tmp/release/openstreamer-v2.0.1"
	require.Equal(t, append(p.Layout.Paths(), p.ReleaseDir), p.GuardPaths())
	p.Layout = p.Layout.Under("/tmp/rehearsal")
	require.Equal(t, soak.Layout{
		ConfigFile: "/tmp/rehearsal/etc/openstreamer/openstreamer.yaml", TLSDir: "/tmp/rehearsal/etc/openstreamer/tls",
		StateDir: "/tmp/rehearsal/var/lib/openstreamer", MediaDir: "/tmp/rehearsal/srv/media",
	}, p.Layout)
	require.Contains(t, p.GuardPaths(), "/tmp/rehearsal/etc/openstreamer")
	// An empty layout names no path that every text would hold.
	require.Equal(t, []string{"/usr/local/lib/openstreamer"}, soak.Plan{}.GuardPaths())
}

func TestPlanSaveLoad(t *testing.T) {
	dir := t.TempDir()
	p := allStreamsPlan()
	p.Archive, p.ArchiveSHA256, p.ReleaseDir = "openstreamer.tar.gz", "abc123", "/tmp/release/x"
	// A file that was there with another mode is replaced.
	require.NoError(t, os.WriteFile(filepath.Join(dir, "plan.env"), []byte("old=1\n"), 0o644))
	require.NoError(t, p.Save(dir))
	back, err := soak.LoadPlan(dir)
	require.NoError(t, err)
	require.Equal(t, p, back)

	env, err := os.ReadFile(filepath.Join(dir, "plan.env"))
	require.NoError(t, err)
	require.Equal(t, "version=v2.0.1\nnvenc=1\narchive=openstreamer.tar.gz\narchive_sha256=abc123\napi=127.0.0.1:28081\n", string(env))
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 2)
	for _, e := range entries {
		info, err := e.Info()
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode().Perm(), e.Name())
	}

	p.NVENC, p.APIHost = false, "172.17.0.1"
	require.NoError(t, p.Save(dir))
	env, err = os.ReadFile(filepath.Join(dir, "plan.env"))
	require.NoError(t, err)
	require.Contains(t, string(env), "nvenc=0\n")
	require.Contains(t, string(env), "api=172.17.0.1:28081\n")

	p.Archive = "x\napi=evil"
	require.ErrorContains(t, p.Save(dir), "the value of archive holds a line break")
	back, err = soak.LoadPlan(dir)
	require.NoError(t, err)
	require.Equal(t, "openstreamer.tar.gz", back.Archive, "a refused plan writes nothing")
}

// TestPlanErrorsNameNoPath: the errors go to ossoak's stderr.
func TestPlanErrorsNameNoPath(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "none")
	_, err := soak.LoadPlan(dir)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NotContains(t, err.Error(), dir)
	err = allStreamsPlan().Save(dir)
	require.ErrorIs(t, err, os.ErrNotExist)
	require.NotContains(t, err.Error(), dir)

	dir = t.TempDir()
	require.NoError(t, os.Mkdir(filepath.Join(dir, "plan.json"), 0o700)) // the rename fails
	err = allStreamsPlan().Save(dir)
	require.Error(t, err)
	require.NotContains(t, err.Error(), dir)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "the temporary file is gone")

	for _, text := range []string{`{"Verson":"v2.0.1"}`, `{} {}`, `{`} {
		dir = t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(dir, "plan.json"), []byte(text), 0o600))
		_, err = soak.LoadPlan(dir)
		require.Error(t, err, text)
		require.NotContains(t, err.Error(), dir)
	}
}
