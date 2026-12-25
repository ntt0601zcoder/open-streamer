//go:build libav

package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/asticode/go-astiav"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/clock"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/native"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/wire"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/h26x"
)

// envChild makes the test binary run main, for TestMainOverFD3 and
// TestProbeFlag; envArgs holds main's arguments, split on spaces.
const (
	envChild = "OSTX_TEST_CHILD"
	envArgs  = "OSTX_TEST_ARGS"
)

func TestMain(m *testing.M) {
	if os.Getenv(envChild) == "1" {
		if os.Getenv(envArenas) == "1" {
			fmt.Printf("bound %d arenas %d\n", arenaBound(), arenasUnderThreads())
			os.Exit(0)
		}
		os.Args = append(os.Args[:1], strings.Fields(os.Getenv(envArgs))...)
		main()
		os.Exit(0)
	}
	astiav.SetLogLevel(astiav.LogLevelError)
	os.Exit(m.Run())
}

// renditionDelay is D, added by the host before frames reach the child.
const renditionDelay = 45000

// childTimeout bounds every wait on the child.
const childTimeout = 2 * time.Minute

// fixture is the source every test feeds.
const fixture = "../../testdata/fixtures/h264_aac.ts"

// source returns the fixture's frames as the host sends them to the child:
// demuxed, through a Clock, and shifted by D.
func source(t *testing.T) []media.Frame {
	t.Helper()
	data, err := os.ReadFile(fixture)
	require.NoError(t, err)
	d, err := ts.NewDemuxer(bytes.NewReader(data))
	require.NoError(t, err)
	c := clock.New(clock.Options{Kinds: d.TrackKinds()})
	var out []media.Frame
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		out = append(out, c.Push(f)...)
	}
	out = append(out, c.Flush()...)
	for i := range out {
		out[i].PTS += renditionDelay
		out[i].DTS += renditionDelay
	}
	return out
}

// socketpair returns the two ends of a Unix stream socketpair.
func socketpair(t *testing.T) (a, b *os.File) {
	t.Helper()
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	require.NoError(t, err)
	return os.NewFile(uintptr(fds[0]), "a"), os.NewFile(uintptr(fds[1]), "b")
}

func fileConn(t *testing.T, f *os.File) *net.UnixConn {
	t.Helper()
	defer f.Close()
	c, err := net.FileConn(f)
	require.NoError(t, err)
	return c.(*net.UnixConn)
}

// host is the test's side of the protocol. It collects every message the
// child writes until the stream ends.
type host struct {
	conn *net.UnixConn
	w    *wire.Writer

	mu      sync.Mutex
	msgs    []wire.Message
	readErr error
	done    chan struct{}
}

func newHost(t *testing.T, conn *net.UnixConn) *host {
	t.Helper()
	h := &host{conn: conn, w: wire.NewWriter(conn), done: make(chan struct{})}
	t.Cleanup(func() {
		_ = conn.Close()
		<-h.done
	})
	go func() {
		defer close(h.done)
		r := wire.NewReader(conn)
		for {
			m, err := r.Read()
			h.mu.Lock()
			if err != nil {
				h.readErr = err
				h.mu.Unlock()
				return
			}
			h.msgs = append(h.msgs, m)
			h.mu.Unlock()
		}
	}()
	return h
}

// startChild runs serve in-process on one end of a socketpair and returns
// the host on the other end and the channel serve's result arrives on.
func startChild(t *testing.T, serveFn func(io.ReadWriteCloser) error) (*host, <-chan error) {
	t.Helper()
	a, b := socketpair(t)
	child, hc := fileConn(t, a), fileConn(t, b)
	errc := make(chan error, 1)
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		errc <- serveFn(child)
	}()
	t.Cleanup(func() {
		_ = hc.Close()
		select {
		case <-exited:
		case <-time.After(childTimeout):
			t.Error("child did not return")
		}
	})
	return newHost(t, hc), errc
}

// send writes messages until the first error, which it returns.
func (h *host) send(ms ...wire.Message) error {
	for _, m := range ms {
		if err := h.w.Write(m); err != nil {
			return err
		}
	}
	return nil
}

// frameMsgs wraps frames as host-to-child Frame messages, with ForceKey as
// a host without a keyframe interval sets it: on the source's keyframes.
func frameMsgs(frames []media.Frame) []wire.Message {
	out := make([]wire.Message, len(frames))
	for i, f := range frames {
		out[i] = wire.Frame{Rung: -1, F: f, ForceKey: isKey(f)}
	}
	return out
}

func (h *host) sendFrames(frames []media.Frame) error {
	return h.send(frameMsgs(frames)...)
}

// sendKeyed sends frames with ForceKey on those at the PTS of force.
func (h *host) sendKeyed(frames []media.Frame, force ...int64) error {
	for _, f := range frames {
		if err := h.w.Write(wire.Frame{Rung: -1, F: f, ForceKey: slices.Contains(force, f.PTS)}); err != nil {
			return err
		}
	}
	return nil
}

func isKey(f media.Frame) bool { return f.Key && f.Kind() == media.KindVideo }

// ended is how a child's run ended: its result, every message it wrote, and
// the error that ended the host's read.
type ended struct {
	runErr  error
	msgs    []wire.Message
	readErr error
}

// wait returns how the child ended, after the stream has ended.
func (h *host) wait(t *testing.T, errc <-chan error) ended {
	t.Helper()
	var runErr error
	select {
	case runErr = <-errc:
	case <-time.After(childTimeout):
		t.Fatal("child did not return")
	}
	select {
	case <-h.done:
	case <-time.After(childTimeout):
		t.Fatal("stream did not end")
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return ended{runErr, h.msgs, h.readErr}
}

func requireHello(t *testing.T, msgs []wire.Message, pid int) {
	t.Helper()
	require.NotEmpty(t, msgs)
	require.Equal(t, wire.Hello{Version: wire.Version, PID: pid}, msgs[0])
}

// collected splits the child's messages into frames by rung, stats and
// errors.
type collected struct {
	frames map[int][]media.Frame
	stats  []wire.Stats
	errs   []wire.Error
}

func collect(msgs []wire.Message) collected {
	c := collected{frames: map[int][]media.Frame{}}
	for _, m := range msgs {
		switch v := m.(type) {
		case wire.Frame:
			c.frames[v.Rung] = append(c.frames[v.Rung], v.F)
		case wire.Stats:
			c.stats = append(c.stats, v)
		case wire.Error:
			c.errs = append(c.errs, v)
		}
	}
	return c
}

// rendition merges a rung's video with the audio by DTS, as a rendition hub
// holds them.
func (c collected) rendition(rung int) []media.Frame {
	out := append(slices.Clone(c.frames[rung]), c.frames[-1]...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].DTS < out[j].DTS })
	return out
}

func ofKind(frames []media.Frame, k media.Kind) []media.Frame {
	var out []media.Frame
	for _, f := range frames {
		if f.Kind() == k {
			out = append(out, f)
		}
	}
	return out
}

func keys(frames []media.Frame) []int64 {
	var out []int64
	for _, f := range frames {
		if f.Key && f.Kind() == media.KindVideo {
			out = append(out, f.PTS)
		}
	}
	slices.Sort(out)
	return out
}

// presentedFrom returns the frames presented at or after pts.
func presentedFrom(frames []media.Frame, pts int64) []media.Frame {
	var out []media.Frame
	for _, f := range frames {
		if f.PTS >= pts {
			out = append(out, f)
		}
	}
	return out
}

func requireConforms(t *testing.T, frames []media.Frame) {
	t.Helper()
	v := conform.CheckFrames(frames, conform.FrameOptions{})
	require.Empty(t, v, "violations: %v", v)
}

func TestChildOverSocketpair(t *testing.T) {
	src := source(t)
	h, errc := startChild(t, run)

	require.NoError(t, h.send(wire.Configure{
		Rungs: []wire.Rung{{Height: 240, BitrateKbps: 600}, {Height: 180, BitrateKbps: 300}},
		Audio: &wire.AudioEncode{BitrateKbps: 96},
	}))
	require.NoError(t, h.sendFrames(src))
	require.NoError(t, h.send(wire.Stop{}))

	e := h.wait(t, errc)
	runErr, msgs, readErr := e.runErr, e.msgs, e.readErr
	require.NoError(t, runErr)
	require.ErrorIs(t, readErr, io.EOF, "the child closes its end cleanly")
	requireHello(t, msgs, os.Getpid())

	c := collect(msgs)
	require.Empty(t, c.errs)
	srcVideo := ofKind(src, media.KindVideo)
	counts := make([]uint64, 2)
	for rung, want := range [][2]int{{320, 240}, {240, 180}} {
		v := c.frames[rung]
		require.Len(t, v, len(srcVideo), "rung %d", rung)
		assert.Equal(t, keys(srcVideo), keys(v), "rung %d keys", rung)
		assert.Equal(t, want, [2]int{v[0].Config.Width, v[0].Config.Height}, "rung %d dims", rung)
		for _, f := range v {
			require.Same(t, v[0].Config, f.Config, "rung %d config pointer", rung)
			require.Equal(t, 0, f.Track)
		}
		requireConforms(t, c.rendition(rung))
		counts[rung] = uint64(len(v))
	}
	a := c.frames[-1]
	require.NotEmpty(t, a)
	for i := 1; i < len(a); i++ {
		require.Equal(t, int64(1920), a[i].PTS-a[i-1].PTS, "audio frame %d", i)
	}

	require.NotEmpty(t, c.stats)
	last := c.stats[len(c.stats)-1]
	assert.Equal(t, uint64(len(src)), last.In)
	assert.Equal(t, counts, last.Out)
	require.Len(t, last.EncodeNanos, 2)
	assert.Positive(t, last.EncodeNanos[0])
	_, isStats := msgs[len(msgs)-1].(wire.Stats)
	assert.True(t, isStats, "the last message is the final Stats")
	t.Logf("rungs %v frames, audio %d frames, %d stats", counts, len(a), len(c.stats))
}

// The native pipeline's counters reach the host in Stats (ruling R-T6a): a
// second video track is dropped, and an audio gap re-anchors once.
func TestChildReportsMediaCounters(t *testing.T) {
	var src []media.Frame
	na := 0
	for _, f := range source(t) {
		if f.Kind() == media.KindAudio {
			na++
			if na > 100 && na <= 110 { // a 10-frame audio gap
				continue
			}
		}
		src = append(src, f)
		if f.Kind() == media.KindVideo {
			f.Track = 2
			src = append(src, f)
		}
	}
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{
		Rungs: []wire.Rung{{Height: 120, BitrateKbps: 150}},
		Audio: &wire.AudioEncode{BitrateKbps: 96},
	}))
	require.NoError(t, h.sendFrames(src))
	require.NoError(t, h.send(wire.Stop{}))

	e := h.wait(t, errc)
	require.NoError(t, e.runErr)
	c := collect(e.msgs)
	require.Empty(t, c.errs)
	require.NotEmpty(t, c.stats)
	last := c.stats[len(c.stats)-1]
	assert.Equal(t, wire.Stats{
		In: uint64(len(src)), Out: last.Out, EncodeNanos: last.EncodeNanos,
		DroppedTracks: 1, Reanchors: 1,
	}, last)
	assert.Equal(t, []uint64{uint64(len(c.frames[0]))}, last.Out)
}

func TestChildBadConfigure(t *testing.T) {
	cases := map[string]wire.Configure{
		"no rungs and no audio": {},
		"odd height":            {Rungs: []wire.Rung{{Height: 241, BitrateKbps: 300}}},
	}
	for name, cfg := range cases {
		t.Run(name, func(t *testing.T) {
			h, errc := startChild(t, run)
			require.NoError(t, h.send(cfg))

			end := h.wait(t, errc)
			runErr, msgs, readErr := end.runErr, end.msgs, end.readErr
			require.Error(t, runErr)
			require.ErrorIs(t, readErr, io.EOF)
			requireHello(t, msgs, os.Getpid())
			require.Len(t, msgs, 2)
			e, ok := msgs[1].(wire.Error)
			require.True(t, ok, "got %T", msgs[1])
			assert.True(t, e.Fatal)
			assert.Equal(t, -1, e.Rung)
			assert.Equal(t, runErr.Error(), e.Message)
		})
	}
}

// TestChildNotConfigureFirst: any message before Configure is fatal, except
// Stop and EOF, which end the child cleanly without an Error.
func TestChildNotConfigureFirst(t *testing.T) {
	t.Run("frame is fatal", func(t *testing.T) {
		h, errc := startChild(t, run)
		require.NoError(t, h.sendFrames(source(t)[:1]))

		end := h.wait(t, errc)
		require.ErrorContains(t, end.runErr, "wire.Frame")
		requireHello(t, end.msgs, os.Getpid())
		c := collect(end.msgs)
		require.Len(t, c.errs, 1)
		assert.True(t, c.errs[0].Fatal)
	})
	clean := map[string]func(h *host) error{
		"stop": func(h *host) error { return h.send(wire.Stop{}) },
		"eof":  func(h *host) error { return h.conn.CloseWrite() },
	}
	for name, end := range clean {
		t.Run(name+" is clean", func(t *testing.T) {
			h, errc := startChild(t, run)
			require.NoError(t, end(h))

			e := h.wait(t, errc)
			require.NoError(t, e.runErr)
			require.ErrorIs(t, e.readErr, io.EOF)
			requireHello(t, e.msgs, os.Getpid())
			assert.Len(t, e.msgs, 1, "only Hello, no Error")
		})
	}
}

// TestChildDiscontinuityEOF: a Discontinuity mid-GOP resumes at the next
// key, EOF from the host flushes and ends cleanly, and Stats arrive on the
// interval.
func TestChildDiscontinuityEOF(t *testing.T) {
	src := source(t)
	h, errc := startChild(t, func(c io.ReadWriteCloser) error { return serve(c, 5*time.Millisecond) })

	// Cut after video 35 and resume at video 40, as in the native test.
	var cut, resume int
	nv := 0
	for i, f := range src {
		if f.Kind() != media.KindVideo {
			continue
		}
		if nv == 36 {
			cut = i
		}
		if nv == 40 {
			resume = i
			break
		}
		nv++
	}
	sent := append(slices.Clone(src[:cut]), src[resume:]...)

	require.NoError(t, h.send(wire.Configure{Rungs: []wire.Rung{{Height: 180, BitrateKbps: 300}}, Audio: &wire.AudioEncode{}}))
	require.NoError(t, h.sendFrames(src[:cut]))
	require.NoError(t, h.send(wire.Discontinuity{}))
	for _, f := range src[resume:] {
		require.NoError(t, h.w.Write(wire.Frame{Rung: -1, F: f, ForceKey: isKey(f)}))
		time.Sleep(100 * time.Microsecond) // let a few Stats ticks happen
	}
	require.NoError(t, h.conn.CloseWrite())

	e := h.wait(t, errc)
	runErr, msgs, readErr := e.runErr, e.msgs, e.readErr
	require.NoError(t, runErr)
	require.ErrorIs(t, readErr, io.EOF)
	requireHello(t, msgs, os.Getpid())

	c := collect(msgs)
	require.Empty(t, c.errs)
	v := c.frames[0]
	require.NotEmpty(t, v)
	requireConforms(t, c.rendition(0))
	// Video before the cut comes out whole; after it, output resumes at
	// the first source key at or after the resume point.
	var resumeKey int64 = -1
	for _, f := range src[resume:] {
		if f.Kind() == media.KindVideo && f.Key {
			resumeKey = f.PTS
			break
		}
	}
	require.NotEqual(t, int64(-1), resumeKey)
	var after []media.Frame
	for _, f := range v {
		if f.PTS >= resumeKey {
			after = append(after, f)
		}
	}
	require.NotEmpty(t, after)
	assert.True(t, after[0].Key, "first frame after the discontinuity is a key")
	assert.Equal(t, 36, len(v)-len(after), "every frame before the cut, none between it and the key")
	assert.Len(t, after, len(presentedFrom(ofKind(src, media.KindVideo), resumeKey)))

	require.GreaterOrEqual(t, len(c.stats), 2, "stats on the interval and at the end")
	for i := 1; i < len(c.stats); i++ {
		require.GreaterOrEqual(t, c.stats[i].In, c.stats[i-1].In)
		require.Len(t, c.stats[i].Out, 1)
		require.Len(t, c.stats[i].EncodeNanos, 1)
	}
	last := c.stats[len(c.stats)-1]
	assert.Equal(t, uint64(len(sent)), last.In)
	assert.Equal(t, []uint64{uint64(len(v))}, last.Out)
	t.Logf("video %d frames, %d after the cut, %d stats", len(v), len(after), len(c.stats))
}

// TestChildPipelineError: an encoder that fails to open is a fatal Error,
// and run returns it. SVT-AV1 refuses a picture higher than 8704 when it
// opens, at the first picture; the child bounds no height (the API stops
// at 4320).
func TestChildPipelineError(t *testing.T) {
	src := source(t)
	h, errc := startChild(t, run)

	require.NoError(t, h.send(wire.Configure{Rungs: []wire.Rung{{Height: 8706, BitrateKbps: 300, Codec: media.CodecAV1}}}))
	// The child stops reading at the error, so later writes may fail.
	_ = h.sendFrames(src)
	_ = h.send(wire.Stop{})

	end := h.wait(t, errc)
	runErr, msgs := end.runErr, end.msgs
	require.Error(t, runErr)
	requireHello(t, msgs, os.Getpid())
	c := collect(msgs)
	require.Len(t, c.errs, 1)
	assert.True(t, c.errs[0].Fatal)
	assert.Contains(t, c.errs[0].Message, "rung 0: open libsvtav1")
	assert.Equal(t, runErr.Error(), c.errs[0].Message)
	assert.Empty(t, c.frames[0])
}

// TestMainOverFD3 runs main in a subprocess with the socketpair on fd 3, and
// checks its exit status.
func TestMainOverFD3(t *testing.T) {
	audio := ofKind(source(t), media.KindAudio)[:20]
	cases := []struct {
		name string
		send []wire.Message
		code int
		// clean: the child writes only Hello and at most one stderr line.
		clean bool
	}{
		{"stop", append(append([]wire.Message{wire.Configure{Audio: &wire.AudioEncode{}}}, frameMsgs(audio)...), wire.Stop{}), 0, false},
		{"bad configure", []wire.Message{wire.Configure{}}, 1, false},
		{"stop before configure", []wire.Message{wire.Stop{}}, 0, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			a, b := socketpair(t)
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") //nolint:gosec // the test binary itself
			cmd.Env = append(os.Environ(), envChild+"=1")
			cmd.ExtraFiles = []*os.File{a}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			require.NoError(t, cmd.Start())
			a.Close()
			h := newHost(t, fileConn(t, b))

			require.NoError(t, h.send(tc.send...))
			err := cmd.Wait()
			<-h.done
			h.mu.Lock()
			defer h.mu.Unlock()
			if tc.code == 0 {
				require.NoError(t, err, "stderr: %s", stderr.String())
			} else {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit)
				assert.Equal(t, tc.code, exit.ExitCode(), "stderr: %s", stderr.String())
			}
			require.ErrorIs(t, h.readErr, io.EOF)
			requireHello(t, h.msgs, cmd.Process.Pid)
			c := collect(h.msgs)
			switch {
			case tc.clean:
				assert.Len(t, h.msgs, 1, "only Hello, no Error")
				assert.LessOrEqual(t, bytes.Count(stderr.Bytes(), []byte("\n")), 1, "stderr: %s", stderr.String())
			case tc.code == 0:
				assert.Empty(t, c.errs)
				assert.NotEmpty(t, c.frames[-1])
			default:
				require.Len(t, c.errs, 1)
				assert.True(t, c.errs[0].Fatal)
			}
		})
	}
}

// runMain runs main in a subprocess with args and returns its exit code,
// stdout and stderr.
func runMain(t *testing.T, args string) (code int, stdout, stderr string) {
	t.Helper()
	return runMainEnv(t, args, "")
}

// runMainEnv is runMain with env, when not empty, added to the child's
// environment.
func runMainEnv(t *testing.T, args, env string) (code int, stdout, stderr string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), envChild+"=1", envArgs+"="+args)
	if env != "" {
		cmd.Env = append(cmd.Env, env)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		require.NoError(t, err)
	}
	return code, out.String(), errb.String()
}

// nvencGate reports whether a test that opens an NVENC session may run:
// always without a device, and with one only when opted in.
func nvencGate(device, optedIn bool) bool { return !device || optedIn }

// nvencProbeOrSkip skips a test that opens an NVENC session where a device
// exists (/dev/nvidiactl) unless OS_NVENC or OS_REQUIRE_NVENC is "1".
// Without a device the test runs and finds no NVENC. The same gate as
// native's deviceOptInOrSkip.
func nvencProbeOrSkip(t *testing.T) {
	t.Helper()
	_, err := os.Stat("/dev/nvidiactl")
	if !nvencGate(err == nil, testpeer.NVENCOptedIn()) {
		t.Skip(testpeer.NVENCOptIn)
	}
}

func TestNVENCGate(t *testing.T) {
	for _, c := range []struct{ device, optedIn, want bool }{
		{false, false, true},
		{false, true, true},
		{true, false, false},
		{true, true, true},
	} {
		assert.Equal(t, c.want, nvencGate(c.device, c.optedIn), "device %v, opted in %v", c.device, c.optedIn)
	}
}

// TestProbeFlag: -probe nvenc exits 0 with "nvenc: ok" when a device opens,
// or 3 with the error, and -probe nvenc CODEC exits 0, 3 or 4 with
// "nvenc <codec>:" and its verdict (the device subtests, which open NVENC
// sessions); any other probe, codec or argument is bad usage.
func TestProbeFlag(t *testing.T) {
	t.Run("device", func(t *testing.T) {
		nvencProbeOrSkip(t)
		code, stdout, stderr := runMain(t, "-probe nvenc")
		t.Logf("-probe nvenc: exit %d, stdout %q", code, stdout)
		switch code {
		case 0:
			assert.Equal(t, "nvenc: ok\n", stdout)
		case 3:
			require.True(t, strings.HasPrefix(stdout, "nvenc: "), "stdout %q", stdout)
			assert.NotEqual(t, "nvenc: ok\n", stdout)
			assert.Equal(t, 1, strings.Count(stdout, "\n"), "stdout %q", stdout)
			require.NotEqual(t, "1", os.Getenv("OS_REQUIRE_NVENC"), "OS_REQUIRE_NVENC=1 but the probe failed: %s", stdout)
		default:
			t.Fatalf("-probe nvenc: exit %d, stdout %q, stderr %q", code, stdout, stderr)
		}
	})
	for _, codec := range []string{"h264", "h265", "av1"} {
		t.Run("device "+codec, func(t *testing.T) {
			nvencProbeOrSkip(t)
			code, stdout, stderr := runMain(t, "-probe nvenc "+codec)
			t.Logf("-probe nvenc %s: exit %d, stdout %q", codec, code, stdout)
			assert.Equal(t, 1, strings.Count(stdout, "\n"), "stdout %q", stdout)
			switch code {
			case 0:
				assert.Regexp(t, "^nvenc "+codec+": ok, max b-frames [0-3]\n$", stdout)
			case 3, 4:
				assert.True(t, strings.HasPrefix(stdout, "nvenc "+codec+": "), "stdout %q", stdout)
				assert.NotContains(t, stdout, ": ok")
			default:
				t.Fatalf("-probe nvenc %s: exit %d, stdout %q, stderr %q", codec, code, stdout, stderr)
			}
		})
	}

	for _, args := range []string{
		"-probe x", "-probe", "-probe nvenc extra", "-probe nvenc hevc", "-probe nvenc H264",
		"-probe nvenc h265 extra", "-probe h265 nvenc", "-probe nvenc h264 h265",
	} {
		code, stdout, stderr := runMain(t, args)
		assert.Equal(t, 2, code, "%q", args)
		assert.Empty(t, stdout, "%q", args)
		assert.Contains(t, stderr, "usage: ostranscoder [-version | -probe nvenc [h264|h265|av1] | ", "%q", args)
	}
}

// TestProbeNVENCExitCodes: what -probe nvenc CODEC prints and exits with,
// for each answer of the native probe.
func TestProbeNVENCExitCodes(t *testing.T) {
	old := probeCodec
	t.Cleanup(func() { probeCodec = old })
	for _, tc := range []struct {
		name        string
		codec       media.Codec
		maxB        int
		unsupported bool
		err         error
		code        int
		stdout      string
	}{
		{"h264", media.CodecH264, 3, false, nil, 0, "nvenc h264: ok, max b-frames 3\n"},
		{"h265 capped", media.CodecH265, 0, false, nil, 0, "nvenc h265: ok, max b-frames 0\n"},
		{"av1", media.CodecAV1, 0, false, nil, 0, "nvenc av1: ok, max b-frames 0\n"},
		{"av1 not supported", media.CodecAV1, 0, true, errors.New("Codec not supported: x"), 4, "nvenc av1: Codec not supported: x\n"},
		{"h265 fails", media.CodecH265, 0, false, errors.New("no device"), 3, "nvenc h265: no device\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probeCodec = func(c media.Codec) (int, bool, error) {
				assert.Equal(t, tc.codec, c)
				return tc.maxB, tc.unsupported, tc.err
			}
			var out bytes.Buffer
			assert.Equal(t, tc.code, probeNVENCCodec(&out, tc.codec))
			assert.Equal(t, tc.stdout, out.String())
		})
	}
}

// TestStatsBFramesCappedSent: the child's Stats message carries every
// counter of the pipeline, the B-frame caps included.
func TestStatsBFramesCappedSent(t *testing.T) {
	assert.Equal(t, wire.Stats{
		DroppedTracks: 1, Reanchors: 2, AudioDropped: 3, AudioCorrupt: 4, VideoCorrupt: 5,
		EncoderFallbacks: 6, Thumbnails: 7, ThumbnailsFailed: 8, BFramesCapped: 9,
	}, wireStats(native.Stats{
		DroppedTracks: 1, Reanchors: 2, AudioDropped: 3, AudioCorrupt: 4, VideoCorrupt: 5,
		EncoderFallbacks: 6, Thumbnails: 7, ThumbnailsFailed: 8, BFramesCapped: 9,
	}))
}

// TestChildEncoderFallbacks: the rung's Encoder reaches the pipeline, and
// its fallbacks reach the host in Stats: 0 when NVENC opens, 1 otherwise.
func TestChildEncoderFallbacks(t *testing.T) {
	nvencProbeOrSkip(t)
	want := uint64(0)
	if err := native.ProbeNVENC(); err != nil {
		want = 1
	}
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{Rungs: []wire.Rung{{Height: 120, BitrateKbps: 150, Encoder: "nvenc"}}}))
	require.NoError(t, h.sendFrames(ofKind(source(t), media.KindVideo)))
	require.NoError(t, h.send(wire.Stop{}))

	e := h.wait(t, errc)
	require.NoError(t, e.runErr)
	c := collect(e.msgs)
	require.Empty(t, c.errs)
	require.NotEmpty(t, c.frames[0])
	require.NotEmpty(t, c.stats)
	assert.Equal(t, want, c.stats[len(c.stats)-1].EncoderFallbacks)
}

// TestServeSetWatermark: Configure with a watermark, frames, then
// SetWatermark{nil}, frames, Stop: the child exits cleanly and writes as
// many frames as without a watermark.
func TestServeSetWatermark(t *testing.T) {
	src := source(t)
	video := ofKind(src, media.KindVideo)
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{
		Rungs:     []wire.Rung{{Height: 120, BitrateKbps: 150}},
		Audio:     &wire.AudioEncode{},
		Watermark: &picture.Watermark{Text: "live %H:%M:%S", Position: picture.BottomRight},
	}))
	half := len(src) / 2
	require.NoError(t, h.sendFrames(src[:half]))
	require.NoError(t, h.send(wire.SetWatermark{}))
	require.NoError(t, h.sendFrames(src[half:]))
	require.NoError(t, h.send(wire.Stop{}))

	e := h.wait(t, errc)
	require.NoError(t, e.runErr)
	require.ErrorIs(t, e.readErr, io.EOF)
	c := collect(e.msgs)
	require.Empty(t, c.errs)
	require.Len(t, c.frames[0], len(video))
	assert.Equal(t, keys(video), keys(c.frames[0]))
	requireConforms(t, c.rendition(0))
}

// TestServeSetWatermarkInvalid: a watermark the child cannot build is a
// fatal error (R-C9).
func TestServeSetWatermarkInvalid(t *testing.T) {
	src := source(t)
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{Rungs: []wire.Rung{{Height: 120, BitrateKbps: 150}}}))
	require.NoError(t, h.sendFrames(src[:40]))
	require.NoError(t, h.send(wire.SetWatermark{W: &picture.Watermark{Text: "%q"}}))

	e := h.wait(t, errc)
	require.Error(t, e.runErr)
	c := collect(e.msgs)
	require.Len(t, c.errs, 1)
	assert.True(t, c.errs[0].Fatal)
	assert.Contains(t, c.errs[0].Message, "watermark")
}

// TestChildConfigureBadWatermark: Configure with an invalid watermark is a
// fatal error.
func TestChildConfigureBadWatermark(t *testing.T) {
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{
		Rungs:     []wire.Rung{{Height: 120, BitrateKbps: 150}},
		Watermark: &picture.Watermark{Text: "%q"},
	}))
	e := h.wait(t, errc)
	require.Error(t, e.runErr)
	c := collect(e.msgs)
	require.Len(t, c.errs, 1)
	assert.True(t, c.errs[0].Fatal)
}

// corruptKey returns a copy of the key frame f with every byte of its slice
// NAL units after the NAL header zeroed.
func corruptKey(f media.Frame) media.Frame {
	data := make([][]byte, len(f.Data))
	for i, n := range f.Data {
		n = bytes.Clone(n)
		if t := n[0] & 0x1f; t == 1 || t == 5 {
			clear(n[1:])
		}
		data[i] = n
	}
	f.Data = data
	return f
}

// TestServeShots: a Configure with a thumbnail alone asks for shots from
// the keys the host sends; a key that gives no shot is counted, not fatal.
func TestServeShots(t *testing.T) {
	var ks []media.Frame
	for _, f := range ofKind(source(t), media.KindVideo) {
		if f.Key {
			ks = append(ks, f)
		}
	}
	require.GreaterOrEqual(t, len(ks), 5)
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{Thumbnail: &picture.Thumbnail{Height: 120}}))
	require.NoError(t, h.sendFrames([]media.Frame{ks[0], ks[2], ks[4], corruptKey(ks[1])}))
	require.NoError(t, h.send(wire.Stop{}))

	e := h.wait(t, errc)
	require.NoError(t, e.runErr)
	require.ErrorIs(t, e.readErr, io.EOF)
	var shots []picture.Shot
	for _, m := range e.msgs {
		if s, ok := m.(wire.Shot); ok {
			shots = append(shots, s.S)
		}
	}
	require.Len(t, shots, 3)
	for i, s := range shots {
		assert.Equal(t, ks[2*i].PTS, s.PTS)
		assert.Equal(t, [2]int{160, 120}, [2]int{s.Width, s.Height})
		assert.NotEmpty(t, s.JPEG)
	}
	c := collect(e.msgs)
	require.Empty(t, c.errs)
	assert.Empty(t, c.frames)
	require.NotEmpty(t, c.stats)
	last := c.stats[len(c.stats)-1]
	assert.Equal(t, uint64(3), last.Thumbnails)
	assert.Equal(t, uint64(1), last.ThumbnailsFailed)
	assert.Equal(t, uint64(4), last.In)
}

// monoFixture is an operator's font.
const monoFixture = "../../testdata/fixtures/fonts/DejaVuSansMono.ttf"

// zeroTablesFont is 4 kB of zeros behind a valid table directory: the
// host's check takes it, FreeType does not.
func zeroTablesFont(t *testing.T) []byte {
	t.Helper()
	tags := []string{"cmap", "glyf", "head", "hhea", "hmtx", "loca", "maxp"}
	b := make([]byte, 4096)
	copy(b, "\x00\x01\x00\x00")
	b[5] = byte(len(tags))
	for i, tag := range tags {
		r := b[12+16*i:]
		copy(r, tag)
		r[10] = 0x02 // offset 512
		r[15] = 0x40 // length 64
	}
	require.NoError(t, picture.CheckFont(b))
	return b
}

// TestProbeFontFlag: -probe font FILE prints "font: ok" and exits 0 for a
// font FreeType draws with; a verdict on the font is one line
// "font: <reason>" without the file's path, exiting 3; a failure of the
// probe itself (the file cannot be opened or read, the temp dir cannot be
// used) prints nothing to stdout and exits 1, since it says nothing about
// the font; without a file it is bad usage.
func TestProbeFontFlag(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := dir + "/" + name
		require.NoError(t, os.WriteFile(p, b, 0o600))
		return p
	}
	mono, err := os.ReadFile(monoFixture)
	require.NoError(t, err)
	big := make([]byte, picture.MaxFontBytes+1)
	copy(big, mono)
	link := dir + "/link.ttf"
	require.NoError(t, os.Symlink(write("target.ttf", mono), link))
	monoPath := write("mono.ttf", mono)
	noTmp := dir + "/no-such-tmp"
	for _, tc := range []struct {
		name, path string
		env        string // added to the child's environment
		code       int
		prefix     string // what stdout starts with, for exit 0 and 3
		stderr     string // what stderr holds, for exit 1
	}{
		{"font", monoPath, "", 0, "font: ok\n", ""},
		{"text file", write("notes.txt", []byte("hello\n")), "", exitProbeFailed, "font: 6 bytes, shorter than", ""},
		{"freetype refuses", write("zeros.ttf", zeroTablesFont(t)), "", exitProbeFailed, "font: drawtext cannot load it\n", ""},
		{"too big", write("big.ttf", big), "", exitProbeFailed, "font: 25165825 bytes, over 25165824\n", ""},
		{"missing", dir + "/missing.ttf", "", 1, "", "cannot open the file: no such file"},
		{"directory", dir, "", 1, "", "cannot open the file: not a regular file"},
		{"symbolic link", link, "", 1, "", "cannot open the file: it is a symbolic link"},
		{"unusable TMPDIR", monoPath, "TMPDIR=" + noTmp, 1, "", "temp dir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, stdout, stderr := runMainEnv(t, "-probe font "+tc.path, tc.env)
			t.Logf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
			require.Equal(t, tc.code, code, "stdout %q, stderr %q", stdout, stderr)
			if tc.code == 1 {
				assert.Empty(t, stdout, "a failure of the probe printed a verdict")
				assert.Contains(t, stderr, tc.stderr)
				return
			}
			require.True(t, strings.HasPrefix(stdout, "font: "), "stdout %q", stdout)
			assert.Equal(t, 1, strings.Count(stdout, "\n"), "stdout %q", stdout)
			assert.True(t, strings.HasSuffix(stdout, "\n"), "stdout %q", stdout)
			assert.NotContains(t, stdout, dir, "the file's path is in stdout")
			assert.True(t, strings.HasPrefix(stdout, tc.prefix), "stdout %q, want a start of %q", stdout, tc.prefix)
			assert.NotContains(t, stdout, "transcode:", "an internal prefix in stdout")
			assert.NotContains(t, stdout, "font: font:")
			if tc.name == "freetype refuses" {
				assert.Equal(t, "font: drawtext cannot load it\n", stdout)
			}
			if tc.code == 0 {
				assert.Equal(t, "font: ok\n", stdout)
			} else {
				assert.NotEqual(t, "font: ok\n", stdout)
				assert.NotEqual(t, "font: \n", stdout)
			}
		})
	}

	for _, args := range []string{"-probe font", "-probe font a b"} {
		code, stdout, stderr := runMain(t, args)
		assert.Equal(t, 2, code, "%q", args)
		assert.Empty(t, stdout, "%q", args)
		assert.Contains(t, stderr, "usage: ostranscoder [-version | -probe nvenc [h264|h265|av1] | -probe encoders | -probe font FILE]", "%q", args)
	}
}

// cudaHidesNVENC records Task 5 Step 5 on the GPU host (GTX 1650, driver 595.99.02,
// FFmpeg 8.1): CUDA_VISIBLE_DEVICES= dist/ostranscoder-amd64/ostranscoder
// -probe nvenc exits 3 (cuInit: CUDA_ERROR_NO_DEVICE), so an empty
// CUDA_VISIBLE_DEVICES in a child's environment makes NVENC unavailable to
// it, and no session is opened.
const cudaHidesNVENC = true

// firstGOP returns the video frames before the source's second key.
func firstGOP(t *testing.T) []media.Frame {
	t.Helper()
	video := ofKind(source(t), media.KindVideo)
	for i, f := range video {
		if i > 0 && f.Key {
			return video[:i]
		}
	}
	t.Fatal("the fixture has one GOP")
	return nil
}

// TestChildRefusal: a NoFallback rung whose NVENC cannot open makes the
// child write a fatal Error with Code ErrorEncoderRefused and the rung, and
// exit 1, with no Frame of any rung. NVENC is unavailable without
// /dev/nvidiactl (CI, the peers image); on a GPU host the child runs with
// an empty CUDA_VISIBLE_DEVICES, which hides the device (cudaHidesNVENC).
func TestChildRefusal(t *testing.T) {
	env := append(os.Environ(), envChild+"=1")
	if _, err := os.Stat("/dev/nvidiactl"); err == nil {
		if !cudaHidesNVENC {
			t.Skip("an empty CUDA_VISIBLE_DEVICES does not hide NVENC on this host; TestNoFallbackRefuses proves the refusal")
		}
		env = append(env, "CUDA_VISIBLE_DEVICES=")
	}
	gop := firstGOP(t)
	a, b := socketpair(t)
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") //nolint:gosec // the test binary itself
	cmd.Env = env
	cmd.ExtraFiles = []*os.File{a}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Start())
	a.Close()
	h := newHost(t, fileConn(t, b))

	require.NoError(t, h.send(wire.Configure{Rungs: []wire.Rung{
		{Height: 120, BitrateKbps: 150, Encoder: "nvenc", NoFallback: true},
		{Height: 90, BitrateKbps: 100},
	}}))
	// The child stops reading at the error, so later writes may fail.
	_ = h.sendFrames(gop)
	_ = h.send(wire.Stop{})
	err := cmd.Wait()
	<-h.done
	h.mu.Lock()
	defer h.mu.Unlock()
	var exit *exec.ExitError
	require.ErrorAs(t, err, &exit, "stderr: %s", stderr.String())
	assert.Equal(t, 1, exit.ExitCode(), "stderr: %s", stderr.String())
	requireHello(t, h.msgs, cmd.Process.Pid)
	c := collect(h.msgs)
	require.Len(t, c.errs, 1, "stderr: %s", stderr.String())
	e := c.errs[0]
	t.Logf("error: %+v", e)
	assert.Equal(t, 0, e.Rung)
	assert.Equal(t, wire.ErrorEncoderRefused, e.Code)
	assert.True(t, e.Fatal)
	assert.Contains(t, e.Message, "no_fallback")
	assert.Empty(t, c.frames, "no Frame of any rung")
	for _, m := range h.msgs {
		_, isFrame := m.(wire.Frame)
		assert.False(t, isFrame, "a Frame was written")
	}
}

// TestChildOtherFatalCode: a fatal error that is not a refusal keeps
// ErrorOther. A deinterlace mode the pipeline does not know is one, so the
// field is never silently ignored.
func TestChildOtherFatalCode(t *testing.T) {
	for want, cfg := range map[string]wire.Configure{
		"no rungs, no audio and no thumbnail": {},
		"unknown deinterlace mode 200":        {Rungs: []wire.Rung{{Height: 120, BitrateKbps: 150}}, Deinterlace: 200},
	} {
		h, errc := startChild(t, run)
		require.NoError(t, h.send(cfg))
		e := h.wait(t, errc)
		require.ErrorContains(t, e.runErr, want)
		c := collect(e.msgs)
		require.Len(t, c.errs, 1)
		assert.Equal(t, wire.ErrorOther, c.errs[0].Code)
		assert.Equal(t, errorRung, c.errs[0].Rung)
	}
}

// TestServeWatermarkFont: an operator's font in Configure and in
// SetWatermark draws without an error.
func TestServeWatermarkFont(t *testing.T) {
	mono, err := os.ReadFile(monoFixture)
	require.NoError(t, err)
	src := source(t)
	video := ofKind(src, media.KindVideo)
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{
		Rungs:     []wire.Rung{{Height: 120, BitrateKbps: 150}},
		Watermark: &picture.Watermark{Text: "live", Font: mono},
	}))
	half := len(src) / 2
	require.NoError(t, h.sendFrames(src[:half]))
	require.NoError(t, h.send(wire.SetWatermark{W: &picture.Watermark{Text: "live", Font: mono, Position: picture.Center}}))
	require.NoError(t, h.sendFrames(src[half:]))
	require.NoError(t, h.send(wire.Stop{}))

	e := h.wait(t, errc)
	require.NoError(t, e.runErr)
	c := collect(e.msgs)
	require.Empty(t, c.errs)
	require.Len(t, c.frames[0], len(video))
}

// TestProbeEncoders: -probe encoders prints one line listing the libav
// encoders the build has among the six rendition encoders, and exits 0;
// the bundled build has the three software encoders.
func TestProbeEncoders(t *testing.T) {
	code, stdout, stderr := runMain(t, "-probe encoders")
	require.Equal(t, 0, code, "stderr %q", stderr)
	require.True(t, strings.HasPrefix(stdout, "encoders: "), "stdout %q", stdout)
	require.True(t, strings.HasSuffix(stdout, "\n"), "stdout %q", stdout)
	assert.Equal(t, 1, strings.Count(stdout, "\n"), "stdout %q", stdout)
	names := strings.Fields(strings.TrimPrefix(stdout, "encoders: "))
	for _, want := range []string{"libx264", "libx265", "libsvtav1"} {
		assert.Contains(t, names, want)
	}
	assert.Equal(t, native.Encoders(), names)

	for _, args := range []string{"-probe encoders x", "-probe encoder"} {
		code, stdout, stderr := runMain(t, args)
		assert.Equal(t, 2, code, "%q", args)
		assert.Empty(t, stdout, "%q", args)
		assert.Contains(t, stderr, "usage: ostranscoder", "%q", args)
	}
}

// TestConfigureMapsV4Rung: a rung's codec, profile, level, width and resize
// mode reach the pipeline: an H.265 main10 rung at level 4.1 encodes H.265
// Main 10, 10-bit, general_level_idc 123, beside an H.264 main rung at
// level 3.0, an AV1 rung, and H.264 rungs of a width alone and of both
// sides, fitted and padded (no mode). So do a rung's framerate, half the
// source's here, the keyframe interval and each frame's ForceKey: every rung
// keys where the host asks, not at the source's keyframes. A deinterlacer
// before them loses no picture.
func TestConfigureMapsV4Rung(t *testing.T) {
	src := ofKind(source(t), media.KindVideo)
	pts := presented(src)
	forced := []int64{pts[0], pts[31]}
	require.NotEqual(t, keys(src), forced)
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{KeyframeTicks: 4 * media.ClockRate, Deinterlace: picture.DeinterlaceTFF, Rungs: []wire.Rung{
		{Height: 120, BitrateKbps: 300, Codec: media.CodecH265, Profile: "main10", Level: "4.1"},
		{Height: 120, BitrateKbps: 150, Profile: "main", Level: "3.0"},
		{Height: 120, BitrateKbps: 150, Codec: media.CodecAV1, Preset: "12"},
		{Width: 160, BitrateKbps: 150},
		{Width: 160, Height: 160, Resize: picture.ResizeFit, BitrateKbps: 150},
		{Width: 160, Height: 160, BitrateKbps: 150},
		{Height: 120, BitrateKbps: 150, FPSNum: 25, FPSDen: 2},
	}}))
	require.NoError(t, h.sendKeyed(src, forced...))
	require.NoError(t, h.send(wire.Stop{}))
	e := h.wait(t, errc)
	require.NoError(t, e.runErr)
	c := collect(e.msgs)
	require.Empty(t, c.errs)

	hevc := c.frames[0]
	require.NotEmpty(t, hevc)
	require.Equal(t, media.CodecH265, hevc[0].Config.Codec)
	sps, err := h26x.ParseSPS(h26x.H265, hevc[0].Config.SPS[0])
	require.NoError(t, err)
	assert.Equal(t, uint8(2), sps.ProfileIDC, "Main 10")
	assert.Equal(t, uint8(10), sps.BitDepthLuma)
	assert.Equal(t, uint8(123), sps.LevelIDC)
	requireConforms(t, hevc)

	avc := c.frames[1]
	require.NotEmpty(t, avc)
	assert.Equal(t, pts, presented(avc), "every picture")
	require.Equal(t, media.CodecH264, avc[0].Config.Codec)
	sps, err = h26x.ParseSPS(h26x.H264, avc[0].Config.SPS[0])
	require.NoError(t, err)
	assert.Equal(t, uint8(77), sps.ProfileIDC, "Main")
	assert.Equal(t, uint8(30), sps.LevelIDC)

	av := c.frames[2]
	require.NotEmpty(t, av)
	require.Equal(t, media.CodecAV1, av[0].Config.Codec)
	requireConforms(t, av)
	assert.Equal(t, forced, keys(av))

	for i, want := range map[int][2]int{3: {160, 120}, 4: {160, 120}, 5: {160, 160}} {
		v := c.frames[i]
		require.NotEmpty(t, v, "rung %d", i)
		assert.Equal(t, want, [2]int{v[0].Config.Width, v[0].Config.Height}, "rung %d", i)
		assert.Equal(t, forced, keys(v), "rung %d", i)
		requireConforms(t, v)
	}

	half := c.frames[6]
	var want []int64
	for i, p := range pts {
		if i < 31 && i%2 == 0 || i >= 31 && i%2 == 1 {
			want = append(want, p)
		}
	}
	assert.Equal(t, want, presented(half), "every other picture, from each forced key")
	assert.Equal(t, forced, keys(half))
	requireConforms(t, half)
}

// TestConfigureKeyframeTicks: Configure's keyframe_ticks reach the encoders:
// a rung without a forced key after the first adds its own at twice the
// interval.
func TestConfigureKeyframeTicks(t *testing.T) {
	src := ofKind(source(t), media.KindVideo)
	pts := presented(src)
	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{
		Rungs: []wire.Rung{{Height: 120, BitrateKbps: 150}}, KeyframeTicks: 2 * media.ClockRate,
	}))
	require.NoError(t, h.sendKeyed(src, pts[0]))
	require.NoError(t, h.send(wire.Stop{}))
	e := h.wait(t, errc)
	require.NoError(t, e.runErr)
	c := collect(e.msgs)
	require.Empty(t, c.errs)
	assert.Equal(t, []int64{pts[0], pts[100]}, keys(c.frames[0]))
}

// presented returns the frames' PTS in presentation order.
func presented(frames []media.Frame) []int64 {
	out := make([]int64, 0, len(frames))
	for _, f := range frames {
		out = append(out, f.PTS)
	}
	slices.Sort(out)
	return out
}

// TestMainSVTLogLevel: main keeps SVT-AV1's own stderr log at warning
// level, as libav's, unless the environment sets SVT_LOG: an AV1 rung's
// open prints no Svt[info] banner, and SVT_LOG=3 brings it back.
func TestMainSVTLogLevel(t *testing.T) {
	gop := firstGOP(t)
	for _, tc := range []struct {
		env  string
		info bool
	}{{"", false}, {"SVT_LOG=3", true}} {
		t.Run(tc.env, func(t *testing.T) {
			a, b := socketpair(t)
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^$") //nolint:gosec // the test binary itself
			for _, kv := range os.Environ() {
				if !strings.HasPrefix(kv, "SVT_LOG=") {
					cmd.Env = append(cmd.Env, kv)
				}
			}
			cmd.Env = append(cmd.Env, envChild+"=1")
			if tc.env != "" {
				cmd.Env = append(cmd.Env, tc.env)
			}
			cmd.ExtraFiles = []*os.File{a}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			require.NoError(t, cmd.Start())
			a.Close()
			h := newHost(t, fileConn(t, b))
			cfg := wire.Configure{Rungs: []wire.Rung{{Height: 120, BitrateKbps: 150, Codec: media.CodecAV1}}}
			require.NoError(t, h.send(append(append([]wire.Message{cfg}, frameMsgs(gop)...), wire.Stop{})...))
			require.NoError(t, cmd.Wait(), "stderr: %s", stderr.String())
			<-h.done
			h.mu.Lock()
			defer h.mu.Unlock()
			assert.NotEmpty(t, collect(h.msgs).frames[0])
			assert.Equal(t, tc.info, strings.Contains(stderr.String(), "Svt[info]"), "stderr: %s", stderr.String())
		})
	}
}

// TestServeSetAudioGain: the child applies the gain it is configured with
// from its first frame, and SetAudioGain between two frames changes no
// frame's place in time and drops none; one the pipeline refuses is fatal.
func TestServeSetAudioGain(t *testing.T) {
	src := source(t)
	audio := func(configured int, gain bool) []media.Frame {
		h, errc := startChild(t, run)
		require.NoError(t, h.send(wire.Configure{Audio: &wire.AudioEncode{GainTenths: configured}}))
		half := len(src) / 2
		require.NoError(t, h.sendFrames(src[:half]))
		if gain {
			require.NoError(t, h.send(wire.SetAudioGain{Tenths: 60}))
		}
		require.NoError(t, h.sendFrames(src[half:]))
		require.NoError(t, h.send(wire.Stop{}))
		e := h.wait(t, errc)
		require.NoError(t, e.runErr)
		c := collect(e.msgs)
		require.Empty(t, c.errs)
		return c.frames[-1]
	}
	plain := audio(-60, false)
	require.NotEmpty(t, plain)
	differ := func(other []media.Frame) (n int) { // from plain
		t.Helper()
		require.Len(t, other, len(plain))
		for i := range plain {
			require.Equal(t, plain[i].PTS, other[i].PTS, "frame %d", i)
			if !bytes.Equal(bytes.Join(plain[i].Data, nil), bytes.Join(other[i].Data, nil)) {
				n++
			}
		}
		return n
	}
	assert.Greater(t, differ(audio(0, false)), len(plain)*3/4, "the configured gain changed nothing")
	louder := differ(audio(-60, true))
	assert.Greater(t, louder, len(plain)/4, "the gain changed nothing")
	assert.Less(t, louder, len(plain)*3/4, "the gain reached back")

	h, errc := startChild(t, run)
	require.NoError(t, h.send(wire.Configure{Rungs: []wire.Rung{{Height: 120, BitrateKbps: 150}}}))
	require.NoError(t, h.send(wire.SetAudioGain{Tenths: 60}))
	e := h.wait(t, errc)
	require.EqualError(t, e.runErr, "ostranscoder: transcode: set audio gain: no audio is encoded")
	c := collect(e.msgs)
	require.Len(t, c.errs, 1)
	assert.True(t, c.errs[0].Fatal)
}
