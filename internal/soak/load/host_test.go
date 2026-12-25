package load_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
)

// fakeFFmpeg writes "made" to each argument that ends in .mp4, prints, and
// with an argument "hold" runs until it is stopped, or with "deaf" until it
// is killed.
func fakeFFmpeg(t *testing.T) string {
	t.Helper()
	script, err := filepath.Abs("testdata/fake-ffmpeg.sh")
	require.NoError(t, err)
	return script
}

func TestHostRunnerMounts(t *testing.T) {
	t.Parallel()
	r := load.Host(fakeFFmpeg(t))
	dir := t.TempDir()
	plan := testPlan()
	plan.VODSeconds = 30
	s := load.VODFile(plan, dir)
	assert.Equal(t, []string{"30", "6"}, after(s.Args, "-t"))
	p, err := r.Start(t.Context(), s)
	require.NoError(t, err)
	require.NoError(t, p.Wait())
	for _, name := range []string{"loop.mp4", "short.mp4"} {
		b, err := os.ReadFile(filepath.Join(dir, name))
		require.NoError(t, err)
		assert.Equal(t, "made\n", string(b))
	}
	_, err = r.Start(t.Context(), load.MediaMTX(plan, dir))
	require.EqualError(t, err, "load: start mtx: a mount has another path in the container, which needs one")

	missing := filepath.Join(t.TempDir(), "ffmpeg")
	_, err = load.Host(missing).Start(t.Context(), load.Spec{Name: "x"})
	require.ErrorContains(t, err, "load: start x: ")
	assert.NotContains(t, err.Error(), missing)
}

func TestHostStops(t *testing.T) {
	t.Parallel()
	r := load.Host(fakeFFmpeg(t))
	start := func(ctx context.Context, how string) load.Proc {
		p, err := r.Start(ctx, load.Spec{Name: "src-udp", Args: []string{how}, KeepStdout: true, CountStderr: true, Detach: true})
		require.NoError(t, err)
		soon(t, "it runs", func() bool { return string(p.Stdout()) == "out\n" })
		return p
	}
	p := start(t.Context(), "hold")
	require.NoError(t, p.Stop(t.Context()))
	require.EqualError(t, p.Wait(), "load: src-udp: exit status 7")
	assert.Equal(t, 2, p.StderrLines())

	// One that does not listen is killed after the grace.
	p = start(t.Context(), "deaf")
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	require.ErrorIs(t, p.Stop(ctx), context.Canceled, "it takes longer than its caller waits")
	require.EqualError(t, p.Wait(), "load: src-udp: signal: killed")

	// With no container there is nothing to adopt, so a detached one ends too.
	ctx, cancel = context.WithCancel(t.Context())
	p = start(ctx, "hold")
	cancel()
	require.Error(t, p.Wait())
}
