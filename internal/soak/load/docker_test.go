package load_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

const startedText = "2026-12-22T01:02:03.456789012Z"

var startedAt = time.Date(2026, 12, 22, 1, 2, 3, 456789012, time.UTC)

func hashOf(t *testing.T, s load.Spec) string {
	t.Helper()
	h, err := s.Hash()
	require.NoError(t, err)
	require.Regexp(t, "^[0-9a-f]{16}$", h)
	return h
}

func TestDockerArgs(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	p := testPlan()
	user := fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid())
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "mediamtx.yml"), []byte("logLevel: warn\n"), 0o600))
	src := byName(t, load.Sources(p, testSecrets()), "src-rtmp")
	mtx := load.MediaMTX(p, dir)
	const u = "http://127.0.0.1:28080/live/s-rtmp/stream.ts"
	probe, err := load.Probe(p, 0, u, soak.NewGuard(nil))
	require.NoError(t, err)
	for _, s := range []load.Spec{src, mtx, probe} {
		_, err := load.Docker(d.bin).Start(t.Context(), s)
		require.NoError(t, err)
	}
	soon(t, "the three runs", func() bool { return len(d.calls(t, "run")) == 3 })

	common := func(name string) []string {
		return []string{"--rm", "--name", "osv2-soak-" + name, "--network", "host", "--pull", "never", "--log-driver", "none", "-u", user}
	}
	image := soak.PinnedImages()
	assert.Contains(t, image.FFmpeg, "@sha256:")
	assert.Equal(t, [][]string{
		slices.Concat([]string{"run", "-d", "--label", "osv2.soak.spec=" + hashOf(t, src)}, common("src-rtmp"), []string{
			"--entrypoint", "ffmpeg", image.FFmpeg, "-nostats", "-loglevel", "error", "-re", "-f", "lavfi", "-i",
			"testsrc2=size=640x360:rate=25[v];sine=frequency=440:sample_rate=48000[a];" + marksFilter,
			"-vf", "scale=-2:360", "-c:v", "libx264", "-preset", "superfast", "-pix_fmt", "yuv420p", "-bf", "2", "-g", "50", "-sc_threshold", "0",
			"-c:a", "aac", "-b:a", "64k", "-ar", "48000", "-f", "flv", "rtmp://127.0.0.1:21937/ingest/s-rtmp",
		}),
		slices.Concat([]string{"run", "-d", "--label", "osv2.soak.spec=" + hashOf(t, mtx)}, common("mtx"),
			[]string{"-v", dir + "/mediamtx.yml:/mediamtx.yml:ro", image.MediaMTX}),
		slices.Concat([]string{"run"}, common("probe-0"), []string{
			"--entrypoint", "ffmpeg", image.FFmpeg, "-nostats", "-loglevel", "error", "-progress", "pipe:1", "-copyts", "-t", "20", "-i", u,
			"-map", "0:v", "-map", "0:a?", "-f", "null", "-",
		}, avsync.Output("0:v:0", "0:a:0?")),
	}, d.calls(t, "run"))
}

func TestStdoutKept(t *testing.T) {
	t.Parallel()
	run := func(t *testing.T, r load.Runner, s load.Spec) load.Proc {
		t.Helper()
		p, err := r.Start(t.Context(), s)
		require.NoError(t, err)
		require.NoError(t, p.Wait())
		require.NoError(t, p.Wait(), "a second wait")
		require.NoError(t, p.Stop(t.Context()), "a stop after its end")
		return p
	}
	d := newFakeDocker(t)
	d.set(t, "out", "frame:0\nprogress=end\n")
	d.set(t, "err", "one\ntwo\nhalf a line")
	r := load.Docker(d.bin)
	p := run(t, r, load.Spec{Name: "probe-0", KeepStdout: true, CountStderr: true})
	assert.Equal(t, "frame:0\nprogress=end\n", string(p.Stdout()))
	assert.Equal(t, 3, p.StderrLines())
	assert.False(t, p.Adopted())
	assert.WithinDuration(t, time.Now(), p.StartedAt(), time.Minute)
	p = run(t, r, load.Spec{Name: "probe-0"})
	assert.Nil(t, p.Stdout())
	assert.Zero(t, p.StderrLines())

	d.set(t, "out", strings.Repeat("x", load.MeasureCap+1000))
	d.set(t, "err", "")
	p = run(t, r, load.Spec{Name: "probe-0", KeepStdout: true, CountStderr: true})
	assert.Len(t, p.Stdout(), load.MeasureCap+1)
	assert.Zero(t, p.StderrLines())
}

func TestDockerExit(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	d.set(t, "exit", "69")
	d.set(t, "err", "Error opening "+d.dir)
	p, err := load.Docker(d.bin).Start(t.Context(), load.Spec{Name: "probe-0"})
	require.NoError(t, err)
	require.EqualError(t, p.Wait(), "load: probe-0: exit status 69")

	// A detached one tells its code too, and one that vanished none.
	d.set(t, "started", startedText+"\n")
	p, err = load.Docker(d.bin).Start(t.Context(), load.Spec{Name: "src-udp", Detach: true})
	require.NoError(t, err)
	assert.Equal(t, startedAt, p.StartedAt())
	soon(t, "docker wait", func() bool { _, err := os.Stat(filepath.Join(d.dir, "waiting")); return err == nil })
	require.NoError(t, os.Remove(filepath.Join(d.dir, "c", "osv2-soak-src-udp")))
	require.EqualError(t, p.Wait(), "load: src-udp: exit status 69")

	d.set(t, "fail-wait", "")
	p, err = load.Docker(d.bin).Start(t.Context(), load.Spec{Name: "src-rtp", Detach: true})
	require.NoError(t, err)
	// The client dies, and the container runs: that is no end.
	soon(t, "a second docker wait", func() bool { return len(d.calls(t, "wait")) >= 3 })
	// Nor is a docker ps that fails.
	d.set(t, "fail-ps", "")
	listed := len(d.calls(t, "ps"))
	soon(t, "two that fail", func() bool { return len(d.calls(t, "ps")) >= listed+3 })
	select {
	case <-ended(p):
		require.Fail(t, "it runs")
	default:
	}
	require.NoError(t, os.Remove(filepath.Join(d.dir, "c", "osv2-soak-src-rtp")))
	d.unset(t, "fail-ps")
	require.EqualError(t, p.Wait(), "load: src-rtp: the container is gone")
}

func ended(p load.Proc) <-chan struct{} {
	ch := make(chan struct{})
	go func() {
		defer close(ch)
		_ = p.Wait()
	}()
	return ch
}

// TestDockerStops: Stop and the end of the context stop an attached
// container by its name, and never just the client.
func TestDockerStops(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	d.set(t, "hold", "")
	r := load.Docker(d.bin)
	up := func(name string) func() bool {
		return func() bool { return slices.Contains(d.there(t), "osv2-soak-"+name) }
	}
	p, err := r.Start(t.Context(), load.Spec{Name: "pub-c0"})
	require.NoError(t, err)
	soon(t, "the publisher runs", up("pub-c0"))
	require.NoError(t, p.Stop(t.Context()))
	assert.Equal(t, [][]string{{"stop", "-t", "5", "osv2-soak-pub-c0"}}, d.calls(t, "stop"))

	ctx, cancel := context.WithCancel(t.Context())
	p, err = r.Start(ctx, load.Spec{Name: "pub-c1"})
	require.NoError(t, err)
	soon(t, "the publisher runs", up("pub-c1"))
	cancel()
	require.Error(t, p.Wait())
	assert.Empty(t, d.there(t))
	assert.Equal(t, []string{"stop", "-t", "5", "osv2-soak-pub-c1"}, d.calls(t, "stop")[1])

	// A stop that fails says so, and the container runs on.
	p, err = r.Start(t.Context(), load.Spec{Name: "pub-c2"})
	require.NoError(t, err)
	soon(t, "the publisher runs", up("pub-c2"))
	d.set(t, "fail-stop", "")
	require.EqualError(t, p.Stop(t.Context()), "load: docker stop: exit status 125")
	d.unset(t, "fail-stop")
	require.NoError(t, p.Stop(t.Context()))
}

func TestAdoptMatchingContainer(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	src := byName(t, load.Sources(testPlan(), testSecrets()), "src-rtmp")
	d.set(t, "c/osv2-soak-src-rtmp", hashOf(t, src)+" running\n")

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// One whose start cannot be read is left for the next try: a start of now
	// would say that it did not run until now.
	_, err := load.Docker(d.bin).Start(ctx, src)
	require.EqualError(t, err, "load: docker inspect: exit status 1")
	d.set(t, "started", startedText)
	p, err := load.Docker(d.bin).Start(ctx, src)
	require.NoError(t, err)
	assert.True(t, p.Adopted())
	assert.Equal(t, startedAt, p.StartedAt())
	assert.Nil(t, p.Stdout())
	assert.Zero(t, p.StderrLines())
	list := []string{"ps", "-a", "--filter", "name=^osv2-soak-", "--format", `{{.Names}} {{.Label "osv2.soak.spec"}} {{.State}}`}
	assert.Equal(t, [][]string{list, list}, d.calls(t, "ps"))
	inspect := []string{"inspect", "-f", "{{.State.StartedAt}}", "osv2-soak-src-rtmp"}
	assert.Equal(t, [][]string{inspect, inspect}, d.calls(t, "inspect"))

	var recs soaktest.Recorder[soak.Record]
	s := load.Supervise(ctx, load.Docker(d.bin), []load.Spec{src}, recs.Record)
	soon(t, "the event", func() bool { return len(recs.All()) == 1 })
	assert.Equal(t, []string{"source-start adopted s-rtmp"}, sourceEvents(t, recs.All()))
	assert.InDelta(t, float64(startedAt.UnixMilli())/1000, recs.All()[0].Event.Value, 0.001)
	cancel()
	s.Wait()
	require.ErrorIs(t, p.Wait(), context.Canceled)
	assert.Equal(t, []string{"osv2-soak-src-rtmp"}, d.there(t))
	assert.Len(t, recs.All(), 1)
	for _, cmd := range []string{"run", "stop", "rm"} {
		assert.Empty(t, d.calls(t, cmd), cmd)
	}
}

func TestReplaceChangedSpec(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	d.set(t, "started", startedText)
	src := byName(t, load.Sources(testPlan(), testSecrets()), "src-fo")
	const name = "osv2-soak-src-fo"
	for i, state := range []string{"0123456789abcdef running", " running", hashOf(t, src) + " exited"} {
		d.set(t, "c/"+name, state+"\n")
		p, err := load.Docker(d.bin).Start(t.Context(), src)
		require.NoError(t, err)
		assert.False(t, p.Adopted(), state)
		assert.Equal(t, []string{"rm", "-f", name}, d.calls(t, "rm")[i], state)
		run := d.calls(t, "run")
		require.Len(t, run, i+1, state)
		assert.Equal(t, []string{"run", "-d", "--label", "osv2.soak.spec=" + hashOf(t, src)}, run[i][:4], state)
	}
	// An attached run clears its name too, whatever is there.
	d.set(t, "c/osv2-soak-probe-0", " exited\n")
	p, err := load.Docker(d.bin).Start(t.Context(), load.Spec{Name: "probe-0"})
	require.NoError(t, err)
	require.NoError(t, p.Wait())

	dir := t.TempDir()
	conf := filepath.Join(dir, "mediamtx.yml")
	require.NoError(t, os.WriteFile(conf, []byte("a: 1\n"), 0o600))
	mtx := load.MediaMTX(testPlan(), dir)
	was := hashOf(t, mtx)
	assert.Equal(t, was, hashOf(t, mtx))
	require.NoError(t, os.WriteFile(conf, []byte("a: 2\n"), 0o600))
	assert.NotEqual(t, was, hashOf(t, mtx))
	changed := src
	changed.Args = append(slices.Clone(src.Args), "-y")
	assert.NotEqual(t, hashOf(t, src), hashOf(t, changed))
	hashOf(t, load.VODFile(testPlan(), dir)) // a directory
	require.NoError(t, os.Remove(conf))
	_, err = mtx.Hash()
	require.ErrorContains(t, err, "load: hash mtx: read a mount: ")
	assert.NotContains(t, err.Error(), dir)
}

func TestReconcileRemovesStrays(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	specs := load.Sources(testPlan(), testSecrets())
	kept, changed, over := byName(t, specs, "src-rtmp"), byName(t, specs, "src-udp"), byName(t, specs, "src-rtp")
	for name, state := range map[string]string{
		"osv2-soak-src-rtmp":    hashOf(t, kept) + " running",
		"osv2-soak-src-udp":     "0123456789abcdef running",
		"osv2-soak-src-rtp":     hashOf(t, over) + " exited",
		"osv2-soak-pub-c2":      " running",
		"osv2-soak-probe-0":     " exited",
		"osv2-mtx-m2c":          " running",
		"osv2-console-soak-tab": " running",
		"grafana":               " running",
	} {
		d.set(t, "c/"+name, state+"\n")
	}
	n, err := load.Reconcile(t.Context(), d.bin, []load.Spec{kept, changed, over})
	require.NoError(t, err)
	assert.Equal(t, 4, n)
	assert.ElementsMatch(t, []string{"osv2-soak-src-rtmp", "osv2-mtx-m2c", "osv2-console-soak-tab", "grafana"}, d.there(t))
	require.Len(t, d.calls(t, "rm"), 1)
	assert.ElementsMatch(t, []string{"rm", "-f", "osv2-soak-src-udp", "osv2-soak-src-rtp", "osv2-soak-pub-c2", "osv2-soak-probe-0"}, d.calls(t, "rm")[0])
	assert.Empty(t, d.calls(t, "stop"))

	n, err = load.Reconcile(t.Context(), d.bin, []load.Spec{kept})
	require.NoError(t, err)
	assert.Zero(t, n)
	assert.Len(t, d.calls(t, "rm"), 1, "nothing to remove")
	_, err = load.Reconcile(t.Context(), d.bin, []load.Spec{load.MediaMTX(testPlan(), t.TempDir())})
	require.Error(t, err, "a spec whose file is not there")
}

func TestStopRemovesOnlySoakContainers(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	others := []string{"osv2-mtx-m2c", "osv2-console-soak-tab", "grafana", "my-osv2-soak-x"}
	for _, name := range append(slices.Clone(others), "osv2-soak-src-rtmp", "osv2-soak-mtx") {
		d.set(t, "c/"+name, "0123456789abcdef running\n")
	}
	n, err := load.StopAll(t.Context(), d.bin)
	require.NoError(t, err)
	assert.Equal(t, 2, n)
	assert.ElementsMatch(t, others, d.there(t))
	assert.Equal(t, [][]string{{"rm", "-f", "osv2-soak-mtx", "osv2-soak-src-rtmp"}}, d.calls(t, "rm"))
}

// TestRemoveWaits: a container whose own --rm is not done is waited for, and
// one that stays is an error.
func TestRemoveWaits(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	const name = "c/osv2-soak-src-udp"
	d.set(t, name, " removing\n")
	d.set(t, "fail-rm", "") // removal of a container is already in progress
	time.AfterFunc(500*time.Millisecond, func() { _ = os.Remove(filepath.Join(d.dir, name)) })
	n, err := load.StopAll(t.Context(), d.bin)
	require.NoError(t, err)
	assert.Equal(t, 1, n)

	d.set(t, name, " running\n")
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	_, err = load.StopAll(ctx, d.bin)
	require.ErrorIs(t, err, context.DeadlineExceeded)
}

func TestDockerErrors(t *testing.T) {
	t.Parallel()
	d := newFakeDocker(t)
	r := load.Docker(d.bin)
	fails := func(s load.Spec, want string) {
		t.Helper()
		_, err := r.Start(t.Context(), s)
		require.EqualError(t, err, want)
	}
	fails(load.Spec{Name: "x", Detach: true, KeepStdout: true}, "load: start x: a detached container's output is dropped")
	fails(load.Spec{Name: "x", Mounts: []load.Mount{{Host: "vod", Container: "/vod"}}}, "load: start x: a mount's path is relative")
	d.set(t, "fail-run", "")
	fails(load.Spec{Name: "x", Detach: true}, "load: docker run: exit status 125")
	d.set(t, "fail-ps", "")
	fails(load.Spec{Name: "x"}, "load: docker ps: exit status 125")
	_, err := load.StopAll(t.Context(), d.bin)
	require.Error(t, err)
	d.unset(t, "fail-ps")
	d.unset(t, "fail-run")

	// The start of a container that is gone at once, or that docker garbles, is
	// now: its end is for whoever waits.
	d.set(t, "started", "soon")
	p, err := r.Start(t.Context(), load.Spec{Name: "x", Detach: true})
	require.NoError(t, err)
	assert.WithinDuration(t, time.Now(), p.StartedAt(), time.Minute)

	missing := filepath.Join(t.TempDir(), "docker")
	_, err = load.StopAll(t.Context(), missing)
	require.ErrorContains(t, err, "load: docker ps: ")
	assert.NotContains(t, err.Error(), missing)
}
