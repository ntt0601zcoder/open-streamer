//go:build unix

package transcode

import (
	"bytes"
	"cmp"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"log/slog"
	"maps"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/transcodetest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/wire"
)

func TestMain(m *testing.M) {
	switch os.Getenv("OS_TRANSCODE_FAKE") {
	case "1":
		transcodetest.Main()
	case fatalChildMode:
		fatalChild()
	}
	os.Exit(m.Run())
}

// fatalChildMode, as OS_TRANSCODE_FAKE, runs fatalChild instead of the fake.
const fatalChildMode = "fatal"

// fatalChild is a child that says Hello, reads its Configure, sends a fatal
// Error whose message is 300 bytes and exits 1.
func fatalChild() {
	conn := os.NewFile(3, "transcode")
	if conn == nil {
		os.Exit(3)
	}
	w, r := wire.NewWriter(conn), wire.NewReader(conn)
	if w.Write(wire.Hello{Version: wire.Version, PID: os.Getpid()}) != nil {
		os.Exit(3)
	}
	if _, err := r.Read(); err != nil {
		os.Exit(3)
	}
	_ = w.Write(wire.Error{Fatal: true, Message: strings.Repeat("x", 300)})
	os.Exit(1)
}

// fakeOptions runs the test binary as the fake child.
func fakeOptions(t *testing.T, env ...string) Options {
	t.Helper()
	exe, err := os.Executable()
	require.NoError(t, err)
	return Options{
		Binary: exe,
		// A race-built child sleeps 1 s at exit unless told otherwise.
		Env:        append([]string{"OS_TRANSCODE_FAKE=1", "GORACE=atexit_sleep_ms=0"}, env...),
		RespawnMin: 20 * time.Millisecond,
		Logger:     slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
}

var (
	encode240 = Rendition{Name: "t240", Video: Video{Height: 240, BitrateKbps: 600}}
	encode180 = Rendition{Name: "t180", Video: Video{Height: 180, BitrateKbps: 300}}
	copySrc   = Rendition{Name: "src", Video: Video{Copy: true}}
)

// events records a transcoder's events.
type events struct {
	mu  sync.Mutex
	evs []Event
	at  []time.Time
}

func (e *events) add(ev Event) {
	e.mu.Lock()
	e.evs = append(e.evs, ev)
	e.at = append(e.at, time.Now())
	e.mu.Unlock()
}

// firstAt returns when the first event of kind k was recorded.
func (e *events) firstAt(k EventKind) time.Time {
	e.mu.Lock()
	defer e.mu.Unlock()
	for i, ev := range e.evs {
		if ev.Kind == k {
			return e.at[i]
		}
	}
	return time.Time{}
}

func (e *events) of(k EventKind) []Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Event
	for _, ev := range e.evs {
		if ev.Kind == k {
			out = append(out, ev)
		}
	}
	return out
}

// session is one transcoder run over a fed source hub.
type session struct {
	tr   *Transcoder
	src  *hub.Hub
	cols []*collector
	pres *collector // the presentation hub's, when it has one
	ev   *events
	errc chan error

	presOut []media.Frame // what the presentation hub delivered, set by feed
}

// start builds a transcoder over a new source hub and runs it.
func start(t *testing.T, opt Options) *session {
	t.Helper()
	return startWith(t, opt, nil)
}

// startWith is start, calling prepare, if set, on the transcoder before
// Run.
func startWith(t *testing.T, opt Options, prepare func(*Transcoder)) *session {
	t.Helper()
	s := &session{src: hub.New(hub.Options{}), ev: &events{}, errc: make(chan error, 1)}
	opt.OnEvent = s.ev.add
	tr, err := New(s.src, opt)
	require.NoError(t, err)
	if prepare != nil {
		prepare(tr)
	}
	s.tr = tr
	for _, h := range tr.Hubs() {
		s.cols = append(s.cols, collect(h))
	}
	if h := tr.Presentation(); h != nil {
		s.pres = collect(h)
	}
	ctx, cancel := context.WithCancel(t.Context())
	go func() { s.errc <- tr.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-s.errc:
		case <-time.After(10 * time.Second):
			t.Error("Run did not return")
		}
	})
	waitSub(t, s.src, "transcode")
	return s
}

// feed plays steps into the source, closes it and waits for Run.
func (s *session) feed(t *testing.T, steps []step, speed float64) [][]media.Frame {
	t.Helper()
	<-play(t.Context(), s.src, steps, speed, true)
	select {
	case err := <-s.errc:
		require.NoError(t, err)
		s.errc <- nil
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return after the source closed")
	}
	out := make([][]media.Frame, len(s.cols))
	for i, c := range s.cols {
		out[i] = c.wait(t)
		c.mu.Lock()
		assert.Empty(t, c.missing, "hub %d: epochs without an anchor before their first frame", i)
		c.mu.Unlock()
	}
	if s.pres != nil {
		s.presOut = s.pres.wait(t)
		s.pres.mu.Lock()
		assert.Empty(t, s.pres.missing, "presentation: epochs without an anchor before their first frame")
		s.pres.mu.Unlock()
	}
	return out
}

// shifted returns frames shifted by Delay, sorted by track then DTS.
func shifted(fs []media.Frame) []media.Frame {
	out := slices.Clone(fs)
	for i := range out {
		out[i].PTS += Delay
		out[i].DTS += Delay
	}
	return sortTD(out)
}

func sortTD(fs []media.Frame) []media.Frame {
	out := slices.Clone(fs)
	slices.SortStableFunc(out, func(a, b media.Frame) int {
		if c := cmp.Compare(a.Track, b.Track); c != 0 {
			return c
		}
		return cmp.Compare(a.DTS, b.DTS)
	})
	return out
}

// assertSameFrames compares frames field by field, configs by Equal.
func assertSameFrames(t *testing.T, want, got []media.Frame, msg string) {
	t.Helper()
	require.Len(t, got, len(want), msg)
	for i := range want {
		w, g := want[i], got[i]
		g2 := g
		g2.Config = w.Config
		if !assert.Equal(t, w, g2, "%s: frame %d", msg, i) {
			return
		}
		assert.True(t, w.Config.Equal(g.Config), "%s: frame %d config", msg, i)
	}
}

func check(t *testing.T, fs []media.Frame, msg string) {
	t.Helper()
	assert.Empty(t, conform.CheckFrames(fs, conform.FrameOptions{}), msg)
}

func srcEpochs(steps []step) []uint32 { return epochs(frames(steps)) }

func TestSupervisorLadderFake(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240, encode180, copySrc}
	s := start(t, opt)
	out := s.feed(t, steps, 0)
	want := shifted(frames(steps))
	for i, fs := range out {
		assertSameFrames(t, want, sortTD(fs), opt.Renditions[i].Name)
		check(t, fs, opt.Renditions[i].Name)
		assert.Equal(t, srcEpochs(steps), epochs(fs), opt.Renditions[i].Name)
	}
	st := s.tr.Stats()
	assert.EqualValues(t, 1, st.Spawns)
	assert.EqualValues(t, len(want), st.FramesIn)
	for i := range out {
		assert.EqualValues(t, len(want), st.FramesOut[i])
	}
	assert.Zero(t, st.MergeDropped)
	assert.Zero(t, st.DroppedBeforeKey)
	assert.LessOrEqual(t, st.MaxQueued, childQueue)
}

// assertOneExtraEpoch checks that every hub got exactly one epoch beyond
// the source's, starting on a video keyframe with its anchor at K + D.
func assertOneExtraEpoch(t *testing.T, s *session, out [][]media.Frame, steps []step) {
	t.Helper()
	want := len(srcEpochs(steps)) + 1
	off := len(s.cols) - len(out) // out may be a tail of the hubs
	for j, fs := range out {
		i := j + off
		eps := epochs(fs)
		require.Len(t, eps, want, "hub %d epochs %v", i, eps)
		last := eps[len(eps)-1]
		first := firstOfEpoch(fs, last)
		assert.Equal(t, media.KindVideo, first.Kind(), "hub %d", i)
		assert.True(t, first.Key, "hub %d", i)
		s.cols[i].mu.Lock()
		a, ok := s.cols[i].anchors[last]
		s.cols[i].mu.Unlock()
		require.True(t, ok, "hub %d: anchor of epoch %d", i, last)
		assert.Equal(t, first.PTS, a.Start, "hub %d: bump anchor Start is K + D", i)
	}
}

func crashOnce(t *testing.T, after int) []string {
	t.Helper()
	return []string{
		transcodetest.EnvCrashAfter + "=" + strconv.Itoa(after),
		transcodetest.EnvCrashOnce + "=" + filepath.Join(t.TempDir(), "crashed"),
	}
}

func TestSupervisorRespawnOneEpoch(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := fakeOptions(t, crashOnce(t, 50)...)
	opt.Renditions = []Rendition{encode240, encode180, copySrc}
	s := start(t, opt)
	out := s.feed(t, steps, 4)
	assertOneExtraEpoch(t, s, out, steps)
	for i, fs := range out {
		check(t, fs, opt.Renditions[i].Name)
	}
	st := s.tr.Stats()
	assert.EqualValues(t, 2, st.Spawns)
	assert.EqualValues(t, 1, st.Exits)
	assert.Len(t, s.ev.of(EventSpawned), 2)
	require.Len(t, s.ev.of(EventExited), 1)
	assert.NotZero(t, s.ev.of(EventExited)[0].PID)
}

// A child whose video comes out 1 s (25 frames) after its audio, as x264's
// delay makes it, still gives every rendition hub an epoch that starts on
// its video keyframe, with no audio written ahead of it: the merger waits
// for the rung's video in each new epoch, at the start and after a respawn.
// Before, the child's first second of audio went out ahead of the IDR, and
// a subscriber that joined on the IDR (the GOP cache) never got it.
func TestSupervisorVideoLag(t *testing.T) {
	lag := transcodetest.EnvVideoLag + "=25"
	// assertVideoFirst checks each epoch of each hub that has video; it
	// returns how many epochs had none.
	assertVideoFirst := func(t *testing.T, out [][]media.Frame, names []string) (noVideo int) {
		t.Helper()
		for i, fs := range out {
			for _, e := range epochs(fs) {
				if !slices.ContainsFunc(fs, func(f media.Frame) bool { return f.Epoch == e && f.Kind() == media.KindVideo }) {
					noVideo++
					continue
				}
				f := firstOfEpoch(fs, e)
				assert.Equal(t, media.KindVideo, f.Kind(), "%s: epoch %d starts with video", names[i], e)
				assert.True(t, f.Key, "%s: epoch %d starts on a keyframe", names[i], e)
			}
		}
		return noVideo
	}
	names := []string{encode240.Name, encode180.Name, copySrc.Name}
	t.Run("start", func(t *testing.T) {
		steps := fixtureSteps(t, "h264_aac.ts")
		opt := fakeOptions(t, lag)
		opt.Renditions = []Rendition{encode240, encode180, copySrc}
		s := start(t, opt)
		out := s.feed(t, steps, 0)
		assert.Zero(t, assertVideoFirst(t, out, names))
		want := shifted(frames(steps))
		for i, fs := range out {
			assertSameFrames(t, want, sortTD(fs), names[i])
			check(t, fs, names[i])
		}
		assert.Zero(t, s.tr.Stats().MergeDropped)
	})
	t.Run("respawn", func(t *testing.T) {
		steps := fixtureSteps(t, "h264_aac.ts")
		opt := fakeOptions(t, append(crashOnce(t, 60), lag)...)
		opt.Renditions = []Rendition{encode240, encode180, copySrc}
		s := start(t, opt)
		out := s.feed(t, steps, 4)
		assertOneExtraEpoch(t, s, out, steps)
		// After 60 input frames the child has put out some epoch 1 video
		// (the rest dies with it): every epoch of every hub has video.
		assert.Zero(t, assertVideoFirst(t, out, names))
		for i, fs := range out {
			check(t, fs, names[i])
		}
	})
}

// The media counters each child reports in Stats are summed over the
// children of the run (ruling R-T6a): the fake reports Counters once after
// Configure and again on every tick, and crashes once.
func TestSupervisorChildCounters(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := fakeOptions(t, append(crashOnce(t, 50),
		transcodetest.EnvCounters+"=1", transcodetest.EnvStatsInterval+"=10ms")...)
	opt.Renditions = []Rendition{encode240, copySrc}
	s := start(t, opt)
	s.feed(t, steps, 4)
	st := s.tr.Stats()
	require.EqualValues(t, 2, st.Spawns)
	c := transcodetest.Counters
	assert.Equal(t, ChildStats{
		DroppedTracks: 2 * c.DroppedTracks, Reanchors: 2 * c.Reanchors, AudioDropped: 2 * c.AudioDropped,
		AudioCorrupt: 2 * c.AudioCorrupt, VideoCorrupt: 2 * c.VideoCorrupt,
		BFramesCapped: 2 * c.BFramesCapped,
	}, st.Child)
}

func TestChildStatsAdd(t *testing.T) {
	var s ChildStats
	s.add(ChildStats{}, ChildStats{Reanchors: 2, AudioDropped: 10})
	s.add(ChildStats{Reanchors: 2, AudioDropped: 10}, ChildStats{Reanchors: 3, AudioDropped: 4, VideoCorrupt: 1})
	assert.Equal(t, ChildStats{Reanchors: 3, AudioDropped: 10, VideoCorrupt: 1}, s, "a falling counter adds nothing")
	// The reader keeps the per-counter maximum: a counter that fell (10 to
	// 4) adds again only above 10.
	prev := ChildStats{Reanchors: 2, AudioDropped: 10}.max(ChildStats{Reanchors: 3, AudioDropped: 4, VideoCorrupt: 1})
	assert.Equal(t, ChildStats{Reanchors: 3, AudioDropped: 10, VideoCorrupt: 1}, prev)
	s.add(prev, ChildStats{Reanchors: 3, AudioDropped: 12, VideoCorrupt: 1})
	assert.Equal(t, ChildStats{Reanchors: 3, AudioDropped: 12, VideoCorrupt: 1}, s)

	s.add(ChildStats{BFramesCapped: 1}, ChildStats{BFramesCapped: 3})
	assert.Equal(t, uint64(2), s.BFramesCapped)
	assert.Equal(t, uint64(3), ChildStats{BFramesCapped: 3}.max(ChildStats{BFramesCapped: 1}).BFramesCapped)
}

func TestSupervisorMixedRespawn(t *testing.T) {
	plain := fixtureSteps(t, "h264_aac.ts")
	copyVideo := []Rendition{copySrc}
	encodeVideo := []Rendition{encode240}
	for _, tc := range []struct {
		name       string
		steps      []step
		renditions []Rendition
		copyAudio  bool
	}{
		{"plain", plain, copyVideo, false},
		{"audio-leads-300ms", audioLead(plain, 27000), copyVideo, false},
		{"hevc-open-gop", fixtureSteps(t, "h265_aac51.ts"), copyVideo, false},
		{"encoded-video-copied-audio", plain, encodeVideo, true},
		{"encoded-video-copied-audio-leads", audioLead(plain, 27000), encodeVideo, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := fakeOptions(t, crashOnce(t, 50)...)
			opt.Renditions = tc.renditions
			opt.Audio.Copy = tc.copyAudio
			s := start(t, opt)
			out := s.feed(t, tc.steps, 4)
			assertOneExtraEpoch(t, s, out, tc.steps)
			v := conform.CheckFrames(out[0], conform.FrameOptions{})
			assert.Empty(t, v)
			for _, x := range v {
				assert.NotEqual(t, conform.RuleRASL, x.Rule)
			}
			assert.NotZero(t, s.tr.Stats().DroppedBeforeKey)
			assert.EqualValues(t, 2, s.tr.Stats().Spawns)
			if !tc.renditions[0].Video.Copy {
				// The new epoch starts on the new child's IDR: a video
				// keyframe whose config came over the wire, not the source's.
				eps := epochs(out[0])
				first := firstOfEpoch(out[0], eps[len(eps)-1])
				for _, f := range frames(tc.steps) {
					require.NotSame(t, f.Config, first.Config)
				}
			}
		})
	}
}

// recordAfter fires the first n backoff timers at once and blocks the next.
type recordAfter struct {
	mu     sync.Mutex
	n      int
	delays []time.Duration
	full   chan struct{}
}

func (r *recordAfter) After(d time.Duration) <-chan time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.delays = append(r.delays, d)
	if len(r.delays) > r.n {
		if len(r.delays) == r.n+1 {
			close(r.full)
		}
		return nil
	}
	c := make(chan time.Time, 1)
	c <- time.Now()
	return c
}

// BinaryName names the binary in the spawn failures the Transcoder and the
// Thumbnailer log, in place of BinaryKey and never by its path.
func TestBinaryNameInLog(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "ostranscoder")
	run := func(t *testing.T, start func(log *slog.Logger, after func(time.Duration) <-chan time.Time) func(context.Context) error) {
		t.Helper()
		ra := &recordAfter{n: 0, full: make(chan struct{})}
		var logs syncBuffer
		runFn := start(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})), ra.After)
		ctx, cancel := context.WithCancel(t.Context())
		errc := make(chan error, 1)
		go func() { errc <- runFn(ctx) }()
		select {
		case <-ra.full:
		case <-time.After(10 * time.Second):
			t.Fatal("no spawn")
		}
		cancel()
		require.ErrorIs(t, <-errc, context.Canceled)
		assert.Contains(t, logs.String(), "fork/exec -ostranscoder:")
		assert.NotContains(t, logs.String(), BinaryKey)
		assert.NotContains(t, logs.String(), dir, "a host path reached the log")
	}
	t.Run("transcoder", func(t *testing.T) {
		run(t, func(log *slog.Logger, after func(time.Duration) <-chan time.Time) func(context.Context) error {
			opt := fakeOptions(t)
			opt.Binary, opt.BinaryName, opt.Logger, opt.After = bin, "-ostranscoder", log, after
			opt.Renditions = []Rendition{encode240, copySrc}
			tr, err := New(hub.New(hub.Options{}), opt)
			require.NoError(t, err)
			return tr.Run
		})
	})
	t.Run("thumbnailer", func(t *testing.T) {
		run(t, func(log *slog.Logger, after func(time.Duration) <-chan time.Time) func(context.Context) error {
			opt := thumbOptions(t, 2)
			opt.Binary, opt.BinaryName, opt.Logger, opt.After = bin, "-ostranscoder", log, after
			th, err := NewThumbnailer(hub.New(hub.Options{}), opt)
			require.NoError(t, err)
			return th.Run
		})
	})
}

func TestSupervisorCrashLoopBacksOff(t *testing.T) {
	ra := &recordAfter{n: 7, full: make(chan struct{})}
	opt := fakeOptions(t, transcodetest.EnvCrashAfter+"=0")
	opt.RespawnMin = 0 // default 250 ms
	opt.After = ra.After
	opt.Renditions = []Rendition{encode240}
	s := start(t, opt)
	select {
	case <-ra.full:
	case <-time.After(30 * time.Second):
		t.Fatal("no eighth backoff")
	}
	ra.mu.Lock()
	ms := time.Millisecond
	assert.Equal(t, []time.Duration{250 * ms, 500 * ms, 1000 * ms, 2000 * ms, 4000 * ms, 5000 * ms, 5000 * ms}, ra.delays[:7])
	ra.mu.Unlock()
	assert.EqualValues(t, 8, s.tr.Stats().Spawns)
	assert.EqualValues(t, 8, s.tr.Stats().Exits)
}

func TestSupervisorBackoffResetsWhenHealthy(t *testing.T) {
	ra := &recordAfter{n: 3, full: make(chan struct{})}
	opt := fakeOptions(t, transcodetest.EnvCrashAfter+"=0")
	opt.RespawnMin = 0
	opt.After = ra.After
	var mu sync.Mutex
	now := time.Unix(0, 0)
	opt.Now = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(40 * time.Second) // every child looks healthy
		return now
	}
	opt.Renditions = []Rendition{encode240}
	start(t, opt)
	<-ra.full
	ra.mu.Lock()
	defer ra.mu.Unlock()
	for _, d := range ra.delays {
		assert.Equal(t, 250*time.Millisecond, d)
	}
}

func TestSupervisorMissingBinary(t *testing.T) {
	ra := &recordAfter{n: 3, full: make(chan struct{})}
	opt := fakeOptions(t)
	opt.Binary = "/nonexistent"
	opt.RespawnMin = 0
	opt.After = ra.After
	opt.Renditions = []Rendition{encode240, copySrc}
	s := &session{src: hub.New(hub.Options{}), ev: &events{}}
	opt.OnEvent = s.ev.add
	var logs syncBuffer
	opt.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
	tr, err := New(s.src, opt)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() { errc <- tr.Run(ctx) }()
	<-ra.full
	exits := s.ev.of(EventExited)
	require.NotEmpty(t, exits)
	err = exits[0].Err
	assert.True(t, errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist), "%v", err)
	// The log names the binary by its config key, never by its path.
	assert.Contains(t, logs.String(), "transcode: spawn failed")
	assert.Contains(t, logs.String(), "fork/exec "+BinaryKey+":")
	assert.NotContains(t, logs.String(), "/nonexistent", "a host path reached the log")
	ra.mu.Lock()
	assert.Equal(t, []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second}, ra.delays[:3])
	ra.mu.Unlock()
	for _, h := range tr.Hubs() {
		select {
		case <-h.Done():
			t.Fatal("rendition hub closed before cancel")
		default:
		}
	}
	cancel()
	require.ErrorIs(t, <-errc, context.Canceled)
	for _, h := range tr.Hubs() {
		<-h.Done()
	}
}

// A child of another wire version is the fatal error Run returns, never
// a respawn loop: a newer one (99) and the version before this one (a
// version 3 child against a version 4 host, Review Focus 12).
func TestSupervisorVersionMismatch(t *testing.T) {
	for name, v := range map[string]int{"newer": 99, "previous": wire.Version - 1} {
		t.Run(name, func(t *testing.T) {
			opt := fakeOptions(t, transcodetest.EnvVersion+"="+strconv.Itoa(v))
			opt.Renditions = []Rendition{encode240}
			tr, err := New(hub.New(hub.Options{}), opt)
			require.NoError(t, err)
			errc := make(chan error, 1)
			go func() { errc <- tr.Run(t.Context()) }()
			select {
			case err := <-errc:
				require.ErrorIs(t, err, errVersion)
				assert.ErrorContains(t, err, fmt.Sprintf("%d, want %d", v, wire.Version))
			case <-time.After(10 * time.Second):
				t.Fatal("Run did not fail")
			}
			assert.EqualValues(t, 1, tr.Stats().Spawns)
		})
	}
}

func TestSupervisorAudioOnly(t *testing.T) {
	steps := audioOnly(fixtureSteps(t, "h264_aac.ts"))
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240}
	s := start(t, opt)
	out := s.feed(t, steps, 0)
	want := shifted(frames(steps))
	assertSameFrames(t, want, sortTD(out[0]), "audio")
	for _, f := range out[0] {
		require.Equal(t, media.KindAudio, f.Kind())
	}
	check(t, out[0], "audio")
	assert.EqualValues(t, len(want), s.tr.childOut.Load(), "every frame came from the child")
}

func TestSupervisorSlowChildLoss(t *testing.T) {
	loop := "h264_aac_loop.ts"
	steps := audioLead(fixtureSteps(t, loop, loop, loop, loop), 27000)
	opt := fakeOptions(t, transcodetest.EnvDelay+"=20ms")
	opt.Queue = 64
	opt.Renditions = []Rendition{encode240, copySrc}
	s := start(t, opt)
	out := s.feed(t, steps, 8)
	st := s.tr.Stats()
	t.Logf("losses %d, bumps %d, epochs %d, dropped before key %d, merge dropped %d, max queued %d",
		st.Losses, s.tr.bumps.Load(), len(s.ev.of(EventEpoch)), st.DroppedBeforeKey, st.MergeDropped, st.MaxQueued)
	losses := s.ev.of(EventLoss)
	require.NotEmpty(t, losses)
	assert.EqualValues(t, len(losses), st.Losses)
	// One bump per loss, absorbed while one is pending: at least one bump
	// took effect, and at most one per loss.
	bumps := s.tr.bumps.Load()
	assert.GreaterOrEqual(t, bumps, uint64(1))
	assert.LessOrEqual(t, bumps, uint64(len(losses)))
	assert.LessOrEqual(t, st.MaxQueued, childQueue)
	for i, fs := range out {
		check(t, fs, opt.Renditions[i].Name)
	}
}

func TestSupervisorStopsChildOnCancel(t *testing.T) {
	base := runtime.NumGoroutine()
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240, copySrc}
	ev := &events{}
	opt.OnEvent = ev.add
	src := hub.New(hub.Options{})
	tr, err := New(src, opt)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(t.Context())
	errc := make(chan error, 1)
	go func() { errc <- tr.Run(ctx) }()
	waitSub(t, src, "transcode")
	pctx, pcancel := context.WithCancel(t.Context())
	played := play(pctx, src, steps, 2, false)
	require.Eventually(t, func() bool { return tr.Stats().FramesOut[0] > 20 }, 10*time.Second, time.Millisecond)
	cancel()
	require.ErrorIs(t, <-errc, context.Canceled)
	pcancel()
	<-played
	spawned := ev.of(EventSpawned)
	require.Len(t, spawned, 1)
	pid := spawned[0].PID
	assert.ErrorIs(t, syscall.Kill(pid, 0), syscall.ESRCH, "child %d not reaped", pid)
	assert.Zero(t, tr.Stats().PID)
	n := runtime.NumGoroutine()
	for deadline := time.Now().Add(5 * time.Second); n > base && time.Now().Before(deadline); n = runtime.NumGoroutine() {
		time.Sleep(10 * time.Millisecond)
	}
	assert.LessOrEqual(t, n, base, "goroutines back to the baseline")
}

func TestNewRejects(t *testing.T) {
	src := hub.New(hub.Options{})
	for name, opt := range map[string]Options{
		"no renditions": {Binary: "x"},
		"bframes 4":     {Binary: "x", Renditions: []Rendition{{Name: "a", Video: Video{Height: 240, BitrateKbps: 1, BFrames: 4}}}},
		"no height":     {Binary: "x", Renditions: []Rendition{{Name: "a", Video: Video{BitrateKbps: 1}}}},
		"odd height":    {Binary: "x", Renditions: []Rendition{{Name: "a", Video: Video{Height: 181, BitrateKbps: 1}}}},
		"no bitrate":    {Binary: "x", Renditions: []Rendition{{Name: "a", Video: Video{Height: 240}}}},
		"duplicate":     {Binary: "x", Renditions: []Rendition{copySrc, copySrc}},
		"no binary":     {Renditions: []Rendition{encode240}},
		"bad audio":     {Binary: "x", Renditions: []Rendition{copySrc}, Audio: Audio{BitrateKbps: -1}},
	} {
		_, err := New(src, opt)
		assert.Error(t, err, name)
	}
	_, err := New(nil, Options{})
	assert.Error(t, err)
	// Copy-only needs no binary.
	_, err = New(src, Options{Renditions: []Rendition{copySrc}, Audio: Audio{Copy: true}})
	assert.NoError(t, err)
}

// New takes at most wire.MaxRungs encoded renditions, the most one
// Configure carries; copied renditions do not count.
func TestNewEncodedRenditionLimit(t *testing.T) {
	ladder := func(n int) []Rendition {
		out := make([]Rendition, 0, 1+n)
		out = append(out, copySrc)
		for i := range n {
			out = append(out, Rendition{Name: "r" + strconv.Itoa(i), Video: Video{Height: 240, BitrateKbps: 300}})
		}
		return out
	}
	src := hub.New(hub.Options{})
	_, err := New(src, Options{Binary: "x", Renditions: ladder(wire.MaxRungs)})
	require.NoError(t, err)
	_, err = New(src, Options{Binary: "x", Renditions: ladder(wire.MaxRungs + 1)})
	require.ErrorContains(t, err, "65 encoded renditions, at most 64")
}

// A copy-only transcoder spawns no child and passes every frame through.
func TestSupervisorCopyOnly(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	s := start(t, Options{Renditions: []Rendition{copySrc}, Audio: Audio{Copy: true}})
	out := s.feed(t, steps, 0)
	assertSameFrames(t, shifted(frames(steps)), sortTD(out[0]), "copy")
	check(t, out[0], "copy")
	assert.Zero(t, s.tr.Stats().Spawns)
	require.Error(t, s.tr.Run(t.Context()), "second Run")
}

func TestLogWriterLines(t *testing.T) {
	var buf strings.Builder
	w := newLogWriter(slog.New(slog.NewTextHandler(&buf, nil)), nil)
	w.setPID(7)
	n, err := w.Write([]byte("one\ntw"))
	require.NoError(t, err)
	assert.Equal(t, 6, n)
	_, _ = w.Write([]byte("o\n"))
	_, _ = w.Write(bytes.Repeat([]byte("x"), 5000))
	out := buf.String()
	assert.Contains(t, out, "line=one")
	assert.Contains(t, out, "line=two")
	assert.Equal(t, 3, strings.Count(out, "pid=7"))
}

// recordHandler is a slog.Handler that keeps every record.
type recordHandler struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (h *recordHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *recordHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.recs = append(h.recs, r.Clone())
	h.mu.Unlock()
	return nil
}

func (h *recordHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordHandler) WithGroup(string) slog.Handler      { return h }

// text renders r as its message followed by its attributes.
func recordText(r slog.Record) string {
	var b strings.Builder
	b.WriteString(r.Message)
	r.Attrs(func(a slog.Attr) bool {
		b.WriteString(" " + a.String())
		return true
	})
	return b.String()
}

// texts returns the rendered records that contain sub.
func (h *recordHandler) texts(sub string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, r := range h.recs {
		if txt := recordText(r); strings.Contains(txt, sub) {
			out = append(out, txt)
		}
	}
	return out
}

// count returns the records whose message contains sub.
func (h *recordHandler) count(sub string) int {
	return len(h.matching(sub))
}

// matching returns the messages of the records that contain sub.
func (h *recordHandler) matching(sub string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, r := range h.recs {
		if strings.Contains(r.Message, sub) {
			out = append(out, r.Message)
		}
	}
	return out
}

// A child that floods its stderr and then panics (exit 2) has its panic
// line logged although the burst was spent.
func TestSupervisorCrashAfterStderrFlood(t *testing.T) {
	h := &recordHandler{}
	opt := fakeOptions(t, transcodetest.EnvStderrLines+"=1000", transcodetest.EnvStderrPanic+"=1")
	opt.Logger = slog.New(h)
	opt.Renditions = []Rendition{encode240}
	opt.RespawnMin = time.Hour // one child is enough
	start(t, opt)
	require.Eventually(t, func() bool { return len(h.texts("panic: boom")) > 0 }, 10*time.Second, time.Millisecond)
	got := h.texts("panic: boom")
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "last suppressed stderr lines")
	assert.LessOrEqual(t, h.count("transcode: child stderr"), 3*stderrBurst)
}

// The child's stderr is logged at most stderrBurst lines per second; the
// rest is counted, and summarised once per summary period and at the end.
func TestLogWriterRateLimit(t *testing.T) {
	h := &recordHandler{}
	var suppressed atomic.Uint64
	w := newLogWriter(slog.New(h), func(n uint64) { suppressed.Add(n) })
	now := time.Unix(100, 0)
	w.now = func() time.Time { return now }
	w.every = 50 * time.Millisecond
	w.setPID(7)
	lines := func(n int) {
		for i := range n {
			_, err := w.Write([]byte("line " + strconv.Itoa(i) + "\n"))
			require.NoError(t, err)
		}
	}
	lines(25)
	assert.Equal(t, stderrBurst, h.count("child stderr"))
	assert.EqualValues(t, 15, suppressed.Load())
	require.Eventually(t, func() bool { return h.count("suppressed") == 1 }, 2*time.Second, time.Millisecond)
	assert.Equal(t, []string{"transcode: child 7: suppressed 15 stderr lines"}, h.matching("suppressed"))

	// A new second allows a new burst. The next summary is left to close.
	w.every = time.Hour
	now = now.Add(time.Second)
	lines(5)
	assert.Equal(t, stderrBurst+5, h.count("child stderr"))
	lines(20)
	assert.Equal(t, 2*stderrBurst, h.count("child stderr"))
	assert.EqualValues(t, 30, suppressed.Load())

	// close logs a partial last line if the burst allows it, and the
	// pending summary at once.
	_, _ = w.Write([]byte("partial"))
	w.close(false)
	assert.Equal(t, 2*stderrBurst, h.count("child stderr"))
	assert.EqualValues(t, 31, suppressed.Load())
	assert.Equal(t, []string{
		"transcode: child 7: suppressed 15 stderr lines",
		"transcode: child 7: suppressed 16 stderr lines",
	}, h.matching("suppressed"))
	assert.Zero(t, h.count("last suppressed"), "a clean exit logs no suppressed lines")
}

// A child that exits abnormally gets its last suppressed stderr lines
// (at most stderrKeep) logged in one record, so a panic or a crash report
// behind a burst of noise is not lost.
func TestLogWriterKeepsLastLinesOnCrash(t *testing.T) {
	h := &recordHandler{}
	w := newLogWriter(slog.New(h), nil)
	w.setPID(9)
	for i := range 100 {
		_, _ = w.Write([]byte("noise " + strconv.Itoa(i) + "\n"))
	}
	_, _ = w.Write([]byte("panic: boom\ngoroutine 1 [running]:"))
	w.close(true)
	got := h.texts("last suppressed")
	require.Len(t, got, 1)
	assert.Contains(t, got[0], "panic: boom")
	assert.Contains(t, got[0], "goroutine 1 [running]:")
	assert.Contains(t, got[0], "noise 82")
	assert.NotContains(t, got[0], "noise 81", "only the last stderrKeep lines")
	assert.Equal(t, stderrBurst, h.count("child stderr"))
}

// A child that floods its stderr (1000 lines at once) gets a burst of
// records, not one per line; the rest is counted in Stats.StderrSuppressed
// and summarised when the child ends.
func TestSupervisorStderrRateLimited(t *testing.T) {
	h := &recordHandler{}
	opt := fakeOptions(t, transcodetest.EnvStderrLines+"=1000")
	opt.Logger = slog.New(h)
	opt.Renditions = []Rendition{encode240}
	s := start(t, opt)
	s.feed(t, fixtureSteps(t, "h264_aac.ts"), 0)
	logged := h.count("transcode: child stderr")
	st := s.tr.Stats()
	t.Logf("logged %d, suppressed %d", logged, st.StderrSuppressed)
	assert.GreaterOrEqual(t, logged, stderrBurst)
	assert.LessOrEqual(t, logged, 3*stderrBurst)
	assert.EqualValues(t, 1000, uint64(logged)+st.StderrSuppressed)
	var summed uint64
	for _, m := range h.matching("stderr lines") {
		var pid int
		var n uint64
		_, err := fmt.Sscanf(m, "transcode: child %d: suppressed %d stderr lines", &pid, &n)
		require.NoError(t, err, m)
		summed += n
	}
	assert.Equal(t, st.StderrSuppressed, summed, "every suppressed line is in a summary")
}

// A frame the wire protocol cannot carry (more NAL units than the child's
// reader takes, or more than wire.MaxMessage bytes) is dropped on its way
// to the child and counted in Stats.Oversize; the child is not killed, and
// the copy rendition still gets the frame.
func TestSupervisorOversizeFrame(t *testing.T) {
	for _, tc := range []struct {
		name string
		data [][]byte
	}{
		{"70000 NALs", make([][]byte, 70000)},
		{"33 MiB", [][]byte{make([]byte, 33<<20)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			steps := fixtureSteps(t, "h264_aac.ts")
			var at int
			for i, st := range steps {
				if st.anchor == nil && st.f.Kind() == media.KindVideo && !st.f.Key && i > len(steps)/2 {
					at = i
					break
				}
			}
			require.NotZero(t, at)
			steps[at].f.Data = tc.data
			opt := fakeOptions(t)
			opt.Renditions = []Rendition{encode240, copySrc}
			opt.Audio.Copy = true
			s := start(t, opt)
			out := s.feed(t, steps, 0)
			st := s.tr.Stats()
			assert.EqualValues(t, 1, st.Oversize)
			assert.EqualValues(t, 1, st.Spawns)
			assert.Zero(t, st.Exits, "the child is not killed")
			assert.Empty(t, s.ev.of(EventExited))
			var srcVideo, encVideo, copyVideo int
			for _, f := range frames(steps) {
				if f.Kind() == media.KindVideo {
					srcVideo++
				}
			}
			for _, f := range out[0] {
				if f.Kind() == media.KindVideo {
					encVideo++
				}
			}
			for _, f := range out[1] {
				if f.Kind() == media.KindVideo {
					copyVideo++
				}
			}
			assert.Equal(t, srcVideo-1, encVideo, "the encoded rendition lacks only the oversize frame")
			assert.Equal(t, srcVideo, copyVideo, "the copy rendition has every frame")
		})
	}
}

// A child whose wire config table is full (wire.ErrConfigTable) is
// killed and respawned with a fresh table, with one bump; frames are not
// silently dropped as for wire.ErrLimit.
func TestSupervisorConfigTableFull(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240, copySrc}
	opt.Audio.Copy = true
	var sent atomic.Int64
	s := startWith(t, opt, func(tr *Transcoder) {
		tr.writeMsg = func(c *child, m wire.Message) error {
			if _, ok := m.(wire.Frame); ok && sent.Add(1) == 60 {
				return fmt.Errorf("wire: write: %w", wire.ErrConfigTable)
			}
			return c.w.Write(m)
		}
	})
	out := s.feed(t, steps, 8)
	st := s.tr.Stats()
	assert.EqualValues(t, 2, st.Spawns, "respawned")
	assert.EqualValues(t, 1, st.Exits)
	assert.Zero(t, st.Oversize)
	assert.EqualValues(t, 1, s.tr.bumps.Load())
	assertOneExtraEpoch(t, s, out, steps)
}

// A child output for a rung that does not exist is logged once per child,
// not once per frame, and dropped.
func TestFromChildUnknownRungLoggedOnce(t *testing.T) {
	h := &recordHandler{}
	tr, err := New(hub.New(hub.Options{}), Options{
		Renditions: []Rendition{copySrc}, Audio: Audio{Copy: true}, Logger: slog.New(h),
	})
	require.NoError(t, err)
	for i, c := range []*child{{p: &proc{pid: 1}}, {p: &proc{pid: 2}}} {
		for pts := range int64(5) {
			tr.fromChild(c, wire.Frame{Rung: 3, F: vframe(1, pts*3600, pts == 0)})
		}
		assert.Equal(t, i+1, h.count("unknown rung"), "child %d", c.p.pid)
	}
	out, _ := tr.mergers[0].counts()
	assert.Zero(t, out)
}

// tryChild never waits: a full queue, or no child, refuses the message.
func TestTryChild(t *testing.T) {
	tr, err := New(hub.New(hub.Options{}), Options{Renditions: []Rendition{copySrc}, Audio: Audio{Copy: true}})
	require.NoError(t, err)
	s := &run{t: tr}
	assert.False(t, s.tryChild(wire.Discontinuity{}))
	s.c = &child{in: make(chan wire.Message, 1), handed: true}
	assert.True(t, s.tryChild(wire.Discontinuity{}))
	assert.False(t, s.tryChild(wire.Discontinuity{}))
	assert.Equal(t, 1, tr.Stats().MaxQueued)
}

// syncBuffer is a strings.Builder safe for concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

// A child that writes stderr as it starts is logged with its pid, without a
// race against startChild (regression: exec's copy goroutine read the pid
// before it was set).
func TestSupervisorChildStderr(t *testing.T) {
	for range 3 {
		var buf syncBuffer
		opt := fakeOptions(t, transcodetest.EnvStderr+"=hello-from-child")
		opt.Logger = slog.New(slog.NewTextHandler(&buf, nil))
		opt.Renditions = []Rendition{encode240}
		s := start(t, opt)
		require.Eventually(t, func() bool { return strings.Contains(buf.String(), "line=hello-from-child") },
			10*time.Second, time.Millisecond)
		spawned := s.ev.of(EventSpawned)
		require.NotEmpty(t, spawned)
		assert.Contains(t, buf.String(), "pid="+strconv.Itoa(spawned[0].PID)+" line=hello-from-child")
	}
}

// A child that sends junk, or no Hello, while it keeps running is killed and
// counts as an exit: it is respawned, the renditions get one bump epoch, Run
// stays responsive and the copy rendition keeps every source video frame.
func TestSupervisorWedgedChild(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	for _, tc := range []struct {
		name, env, cause string
	}{
		{"junk", transcodetest.EnvJunk + "=1", "malformed"},
		{"no-hello", transcodetest.EnvNoHello + "=1", "none within"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt := fakeOptions(t, tc.env,
				transcodetest.EnvCrashOnce+"="+filepath.Join(t.TempDir(), "once"))
			// The first child gets 1 s (4 s of media, over 256 frames) to
			// say Hello while the source queue holds only 64: feeding it
			// must not stall the copy rendition.
			opt.HelloTimeout = time.Second
			opt.Queue = 64
			opt.Renditions = []Rendition{encode240, copySrc}
			opt.Audio.Copy = true
			s := start(t, opt)
			out := s.feed(t, steps, 4)
			st := s.tr.Stats()
			assert.EqualValues(t, 2, st.Spawns)
			assert.EqualValues(t, 1, st.Exits)
			exits := s.ev.of(EventExited)
			require.Len(t, exits, 1)
			assert.ErrorContains(t, exits[0].Err, tc.cause)
			// The copy rendition gets the bump epoch on top of the source's.
			// The encoded one may have nothing in the first epoch: a junk
			// child dies before the first frame arrives.
			assertOneExtraEpoch(t, s, out[1:], steps)
			eps0, eps1 := epochs(out[0]), epochs(out[1])
			require.NotEmpty(t, eps0)
			assert.Equal(t, eps1[len(eps1)-1], eps0[len(eps0)-1])
			first := firstOfEpoch(out[0], eps0[len(eps0)-1])
			assert.True(t, first.Key && first.Kind() == media.KindVideo, "encoded rendition starts on a keyframe")
			for i, fs := range out {
				check(t, fs, opt.Renditions[i].Name)
			}
			var srcVideo, copyVideo int
			for _, f := range frames(steps) {
				if f.Kind() == media.KindVideo {
					srcVideo++
				}
			}
			for _, f := range out[1] {
				if f.Kind() == media.KindVideo {
					copyVideo++
				}
			}
			assert.Equal(t, srcVideo, copyVideo, "copy rendition video")
			assert.Zero(t, st.Losses, "the source subscription lost nothing")
		})
	}
}

// A child that sends junk after a valid Hello is killed at once, and the
// event names the decode error.
func TestSupervisorDecodeErrorAfterHello(t *testing.T) {
	opt := fakeOptions(t, transcodetest.EnvJunkAfterHello+"=1",
		transcodetest.EnvCrashOnce+"="+filepath.Join(t.TempDir(), "once"))
	opt.Renditions = []Rendition{encode240}
	s := start(t, opt)
	require.Eventually(t, func() bool { return len(s.ev.of(EventSpawned)) == 2 }, 10*time.Second, time.Millisecond)
	exits := s.ev.of(EventExited)
	require.Len(t, exits, 1)
	assert.ErrorIs(t, exits[0].Err, wire.ErrMalformed)
	assert.ErrorContains(t, exits[0].Err, "killed")
	// Killed at once, not after the grace given to a child that closes its
	// socket.
	took := s.ev.firstAt(EventExited).Sub(s.ev.firstAt(EventSpawned))
	assert.Less(t, took, stopGrace, "exit %v after the spawn", took)
}

// A child that closes its socket, then logs and exits on its own, is not
// killed: the event carries its exit status and its last stderr line is
// logged, and it is respawned.
func TestSupervisorClosingChildExits(t *testing.T) {
	var buf syncBuffer
	opt := fakeOptions(t, transcodetest.EnvCloseThenExit+"=1",
		transcodetest.EnvCrashOnce+"="+filepath.Join(t.TempDir(), "once"))
	opt.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	opt.Renditions = []Rendition{encode240}
	s := start(t, opt)
	require.Eventually(t, func() bool { return len(s.ev.of(EventSpawned)) == 2 }, 10*time.Second, time.Millisecond)
	exits := s.ev.of(EventExited)
	require.Len(t, exits, 1)
	assert.ErrorContains(t, exits[0].Err, "exit status 2")
	assert.NotContains(t, exits[0].Err.Error(), "killed")
	assert.Contains(t, buf.String(), "line=\"closing child exits\"")
	took := s.ev.firstAt(EventExited).Sub(s.ev.firstAt(EventSpawned))
	t.Logf("exit %v after the spawn", took)
}

// longGOP repeats a one-epoch clip n times on a continuous timeline, in
// epoch 1, and keeps the Key flag only on every gop-th video keyframe: a
// live source with a GOP of gop seconds (the fixture keys every 1 s).
func longGOP(steps []step, n, gop int) []step {
	var anchor *media.Anchor
	var clip []media.Frame
	for _, s := range steps {
		if s.anchor != nil {
			if anchor == nil {
				anchor = s.anchor
			}
			continue
		}
		clip = append(clip, s.f)
	}
	first, end := clip[0].DTS, clip[0].DTS
	for _, f := range clip {
		first = min(first, f.DTS)
		d := int64(3600)
		if f.Kind() == media.KindAudio {
			d = 1920
		}
		end = max(end, f.PTS+d)
	}
	span := end - first
	out := make([]step, 0, 1+len(clip)*n)
	out = append(out, step{anchor: anchor})
	keys := 0
	for k := range n {
		for _, f := range clip {
			f.PTS += int64(k) * span
			f.DTS += int64(k) * span
			f.Epoch = anchor.Epoch
			if f.Kind() == media.KindVideo && f.Key {
				f.Key = keys%gop == 0
				keys++
			}
			out = append(out, step{f: f, at: f.DTS})
		}
	}
	return out
}

// Joining a live hub whose GOP cache holds a long GOP (over the child's 256
// queue): the replayed GOP is held for the starting child, so there is no
// bump, nothing is dropped, and the encoded rendition starts at the cached
// keyframe.
func TestSupervisorJoinsLiveLongGOP(t *testing.T) {
	for _, gop := range []int{4, 8} {
		t.Run(strconv.Itoa(gop)+"s", func(t *testing.T) {
			steps := longGOP(fixtureSteps(t, "h264_aac.ts"), 3, gop)
			// Write up to the second keyframe: the cache holds one whole GOP.
			cut, keys := 0, 0
			for i, s := range steps {
				if s.anchor == nil && s.f.Kind() == media.KindVideo && s.f.Key {
					keys++
					if keys == 2 {
						cut = i
						break
					}
				}
			}
			require.NotZero(t, cut)
			src := hub.New(hub.Options{})
			<-play(t.Context(), src, steps[:cut], 0, false)
			var cachedKey int64
			for _, s := range steps[:cut] {
				if s.anchor == nil && s.f.Kind() == media.KindVideo && s.f.Key {
					cachedKey = s.f.PTS
				}
			}

			opt := fakeOptions(t)
			opt.Renditions = []Rendition{encode240, copySrc}
			ev := &events{}
			opt.OnEvent = ev.add
			tr, err := New(src, opt)
			require.NoError(t, err)
			cols := make([]*collector, 0, len(opt.Renditions))
			for _, h := range tr.Hubs() {
				cols = append(cols, collect(h))
			}
			errc := make(chan error, 1)
			go func() { errc <- tr.Run(t.Context()) }()
			waitSub(t, src, "transcode")
			// The rest arrives live (8× real time): an unpaced burst could
			// overflow the source subscription on its own.
			<-play(t.Context(), src, steps[cut:], 8, true)
			require.NoError(t, <-errc)

			enc := cols[0].wait(t)
			cols[1].wait(t)
			st := tr.Stats()
			assert.Equal(t, []uint32{1}, epochs(enc))
			assert.Zero(t, st.DroppedBeforeKey)
			assert.Zero(t, st.Losses)
			assert.Zero(t, tr.bumps.Load())
			var firstVideo media.Frame
			for _, f := range enc {
				if f.Kind() == media.KindVideo {
					firstVideo = f
					break
				}
			}
			assert.True(t, firstVideo.Key)
			assert.Equal(t, cachedKey+Delay, firstVideo.PTS, "starts at the cached GOP's keyframe")
			check(t, enc, "t240")
		})
	}
}

// The pre-Hello backlog holds maxBacklog messages; the next one is dropped
// and requests a bump that feeds the child again from K after its Hello.
func TestBacklogOverflow(t *testing.T) {
	tr, err := New(hub.New(hub.Options{}), Options{Renditions: []Rendition{copySrc}, Audio: Audio{Copy: true}})
	require.NoError(t, err)
	var rt routed
	s := &run{t: tr, ctx: t.Context()}
	s.r = newTestRouter(&rt, true, false, true)
	s.c = &child{in: make(chan wire.Message, childQueue), backlogCh: make(chan []wire.Message, 1)}
	for range maxBacklog {
		require.True(t, s.toChild(wire.Discontinuity{}))
	}
	assert.False(t, s.tryChild(wire.Discontinuity{}))
	assert.False(t, s.toChild(wire.Discontinuity{}))
	assert.True(t, s.r.em.isPending())
	assert.False(t, s.r.childFed)
	assert.EqualValues(t, 1, rt.dropped)
	s.c.handOver()
	assert.Len(t, <-s.c.backlogCh, maxBacklog)
	assert.True(t, s.toChild(wire.Discontinuity{}), "after the Hello, the queue")
	assert.Equal(t, 1, len(s.c.in))
}

// A child that stops reading its input (and reporting Stats) after its Hello
// is killed once Run has waited InputStallTimeout without the child
// reporting progress: the
// exit names the stall, the child is respawned with a bump, and Run never
// stalls long enough for the source subscription to lose frames.
func TestSupervisorStalledChild(t *testing.T) {
	steps := longGOP(fixtureSteps(t, "h264_aac.ts"), 4, 1)
	opt := fakeOptions(t, transcodetest.EnvStopReadingAfter+"=50",
		transcodetest.EnvStatsInterval+"=100ms",
		transcodetest.EnvCrashOnce+"="+filepath.Join(t.TempDir(), "once"))
	opt.InputStallTimeout = 300 * time.Millisecond
	opt.Renditions = []Rendition{encode240, copySrc}
	opt.Audio.Copy = true
	s := start(t, opt)
	out := s.feed(t, steps, 8)
	st := s.tr.Stats()
	exits := s.ev.of(EventExited)
	require.Len(t, exits, 1)
	assert.ErrorContains(t, exits[0].Err, "input stalled")
	assert.ErrorContains(t, exits[0].Err, "killed")
	assert.EqualValues(t, 2, st.Spawns)
	assert.EqualValues(t, 1, s.tr.bumps.Load())
	assert.Zero(t, st.Losses, "Run never stalled long enough to lose source frames")
	assertOneExtraEpoch(t, s, out, steps)
	for i, fs := range out {
		check(t, fs, opt.Renditions[i].Name)
	}
	var srcVideo, copyVideo int
	for _, f := range frames(steps) {
		if f.Kind() == media.KindVideo {
			srcVideo++
		}
	}
	for _, f := range out[1] {
		if f.Kind() == media.KindVideo {
			copyVideo++
		}
	}
	assert.Equal(t, srcVideo, copyVideo, "copy rendition video")
}

// A slow child that keeps consuming, and says so in its Stats, is never
// killed, even though the host's socket writes complete only in bursts
// seconds apart.
func TestSupervisorSlowChildNotKilled(t *testing.T) {
	loop := "h264_aac_loop.ts"
	steps := fixtureSteps(t, loop, loop)
	opt := fakeOptions(t, transcodetest.EnvDelay+"=20ms", transcodetest.EnvStatsInterval+"=100ms")
	opt.InputStallTimeout = 500 * time.Millisecond
	opt.Renditions = []Rendition{encode240, copySrc}
	s := start(t, opt)
	<-play(t.Context(), s.src, steps, 8, false)
	st := s.tr.Stats()
	t.Logf("losses %d, max queued %d", st.Losses, st.MaxQueued)
	assert.EqualValues(t, st.MaxQueued, childQueue, "the child's queue filled: sends blocked")
	assert.Zero(t, st.Exits, "a slow child that consumes is not killed")
	assert.Empty(t, s.ev.of(EventExited))
	assert.EqualValues(t, 1, st.Spawns)
	s.src.Close()
}

// childHeld bounds the video frames a real child holds until its input
// ends: about 30 with x264 (its lookahead, B-frames and frame threads, and
// the decoder's frame threads).
const childHeld = 40

// waitVideo waits until every rendition hub has delivered n video frames.
func (s *session) waitVideo(t *testing.T, n int) {
	t.Helper()
	delivered := func(c *collector) int {
		c.mu.Lock()
		defer c.mu.Unlock()
		video := 0
		for _, f := range c.frames {
			if f.Kind() == media.KindVideo {
				video++
			}
		}
		return video
	}
	require.Eventually(t, func() bool {
		return !slices.ContainsFunc(s.cols, func(c *collector) bool { return delivered(c) < n })
	}, time.Minute, 5*time.Millisecond, "a rendition has fewer than %d video frames", n)
}

// The real child (cmd/ostranscoder) behind the supervisor: three encoded
// rungs and AAC on h264_aac.ts. Every rendition hub conforms, carries the
// source's video frame count in the source's epoch, and has an IDR at
// exactly every source keyframe PTS + D, so the rungs stay segment-aligned.
func TestSupervisorRealChild(t *testing.T) {
	bin := testpeer.OSTranscoder(t)
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := Options{
		Binary: bin,
		Renditions: []Rendition{
			{Name: "t240", Video: Video{Height: 240, BitrateKbps: 600}},
			{Name: "t180", Video: Video{Height: 180, BitrateKbps: 300}},
			{Name: "t120", Video: Video{Height: 120, BitrateKbps: 150}},
		},
		Audio:  Audio{BitrateKbps: 96},
		Queue:  2048,
		Logger: slog.New(slog.NewTextHandler(t.Output(), &slog.HandlerOptions{Level: slog.LevelWarn})),
	}
	var srcVideo []media.Frame
	for _, f := range shifted(frames(steps)) {
		if f.Kind() == media.KindVideo {
			srcVideo = append(srcVideo, f)
		}
	}
	srcKeys := keyPTS(srcVideo)
	require.NotEmpty(t, srcKeys)

	// The source closes only once the child has nothing left but the
	// frames it holds until its input ends: a child stopping is killed
	// after stopGrace, and on a loaded host that is too short for the
	// child's start and the whole unpaced fixture.
	s := start(t, opt)
	<-play(t.Context(), s.src, steps, 0, false)
	s.waitVideo(t, len(srcVideo)-childHeld)
	out := s.feed(t, nil, 0)

	heights := []int{240, 180, 120}
	for i, fs := range out {
		name := opt.Renditions[i].Name
		check(t, fs, name)
		assert.Equal(t, srcEpochs(steps), epochs(fs), name)
		var video, audio []media.Frame
		for _, f := range fs {
			if f.Kind() == media.KindVideo {
				video = append(video, f)
			} else {
				audio = append(audio, f)
			}
		}
		require.Len(t, video, len(srcVideo), name)
		assert.Equal(t, srcKeys, keyPTS(video), "%s: keyframe PTS = source keyframe PTS + D", name)
		assert.Equal(t, heights[i], video[0].Config.Height, name)
		assert.NotEmpty(t, audio, name)
		t.Logf("%s: %d video (%d keys), %d audio, %dx%d", name, len(video), len(srcKeys), len(audio),
			video[0].Config.Width, video[0].Config.Height)
	}
	st := s.tr.Stats()
	assert.EqualValues(t, 1, st.Spawns)
	assert.Zero(t, st.Exits)
	assert.Zero(t, st.Losses)
	assert.Zero(t, st.DroppedBeforeKey)
	assert.Zero(t, st.MergeDropped)
	assert.Equal(t, ChildStats{}, st.Child)
}

// keyPTS returns the PTS of the video keyframes, sorted.
func keyPTS(fs []media.Frame) []int64 {
	var out []int64
	for _, f := range fs {
		if f.Key && f.Kind() == media.KindVideo {
			out = append(out, f.PTS)
		}
	}
	slices.Sort(out)
	return out
}

var encode120 = Rendition{Name: "t120", Video: Video{Height: 120, BitrateKbps: 200}}

// presLadder is the presentation tests' ladder: two encoded rungs and the
// copy rung.
func presLadder(t *testing.T, env ...string) Options {
	t.Helper()
	opt := fakeOptions(t, env...)
	opt.Renditions = []Rendition{encode240, encode120, copySrc}
	opt.Presentation = true
	return opt
}

// ofTrack returns the frames of fs on track, relabelled to as.
func ofTrack(fs []media.Frame, track, as int, kind media.Kind) []media.Frame {
	var out []media.Frame
	for _, f := range fs {
		if f.Track == track && f.Kind() == kind {
			f.Track = as
			out = append(out, f)
		}
	}
	return out
}

func TestPresentationOff(t *testing.T) {
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240, copySrc}
	tr, err := New(hub.New(hub.Options{}), opt)
	require.NoError(t, err)
	assert.Nil(t, tr.Presentation())
	assert.Nil(t, tr.pres)
	for i, m := range tr.mergers {
		assert.Nil(t, m.pres, "rendition %d keeps no barrier", i)
	}
	assert.Nil(t, tr.newRouter(&run{t: tr}).barrier)
	assert.Zero(t, tr.Stats().PresentationOut)

	opt.Presentation = true
	tr, err = New(hub.New(hub.Options{}), opt)
	require.NoError(t, err)
	require.NotNil(t, tr.Presentation())
	require.NotNil(t, tr.pres.pres)
	for i, m := range tr.mergers {
		assert.Nil(t, m.pres, "rendition %d keeps no barrier", i)
	}
	assert.NotNil(t, tr.newRouter(&run{t: tr}).barrier)
	assert.Equal(t, 1500*3, presentationCacheFrames(2))
	assert.Equal(t, 0, PresentationTrack(0))
	assert.Equal(t, 2, PresentationTrack(2))
	assert.Equal(t, 4, PresentationAudioTrack(3, 1))
}

// Per track, the presentation holds exactly rendition i's video
// relabelled to i, and the audio once, relabelled to 3 + its source track.
func TestPresentationTracks(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := presLadder(t)
	s := start(t, opt)
	out := s.feed(t, steps, 0)
	pres := s.presOut
	n := len(opt.Renditions)
	total := 0
	for i := range n {
		want := ofTrack(out[i], 0, PresentationTrack(i), media.KindVideo)
		require.NotEmpty(t, want)
		assertSameFrames(t, want, ofTrack(pres, PresentationTrack(i), PresentationTrack(i), media.KindVideo), opt.Renditions[i].Name)
		total += len(want)
	}
	var audioTracks []int
	for _, f := range out[0] {
		if f.Kind() == media.KindAudio && !slices.Contains(audioTracks, f.Track) {
			audioTracks = append(audioTracks, f.Track)
		}
	}
	require.NotEmpty(t, audioTracks)
	for _, a := range audioTracks {
		pa := PresentationAudioTrack(n, a)
		want := ofTrack(out[0], a, pa, media.KindAudio)
		assertSameFrames(t, want, ofTrack(pres, pa, pa, media.KindAudio), "audio")
		total += len(want)
	}
	assert.Len(t, pres, total, "nothing else")
	assert.Equal(t, srcEpochs(steps), epochs(pres))
}

// assertRungZeroFirst checks that each epoch of the presentation starts
// its video with track 0's IDR, followed at once by the other video tracks'
// IDRs at the same PTS, in track order.
func assertRungZeroFirst(t *testing.T, pres []media.Frame, videoTracks int) {
	t.Helper()
	for _, e := range epochs(pres) {
		i := slices.IndexFunc(pres, func(f media.Frame) bool { return f.Epoch == e && f.Kind() == media.KindVideo })
		require.GreaterOrEqual(t, i, 0, "epoch %d has video", e)
		require.LessOrEqual(t, i+videoTracks, len(pres))
		k := pres[i].PTS
		for n := range videoTracks {
			f := pres[i+n]
			assert.True(t, f.Kind() == media.KindVideo && f.Track == n && f.Key && f.PTS == k && f.Epoch == e,
				"epoch %d: frame %d is track %d's IDR at %d, got track %d key %v PTS %d", e, i+n, n, k, f.Track, f.Key, f.PTS)
		}
	}
}

// At the start and after a respawn, with the copy rung's IDR reaching the
// merger long before the encoded rungs' (the fake child holds its video
// back 25 frames), the presentation's first video frame of each epoch is
// rung 0's IDR, followed by the other rungs' IDRs at the same PTS.
func TestPresentationStartsOnRungZero(t *testing.T) {
	lag := transcodetest.EnvVideoLag + "=25"
	t.Run("start", func(t *testing.T) {
		steps := fixtureSteps(t, "h264_aac.ts")
		s := start(t, presLadder(t, lag))
		s.feed(t, steps, 0)
		assertRungZeroFirst(t, s.presOut, 3)
	})
	t.Run("respawn", func(t *testing.T) {
		steps := fixtureSteps(t, "h264_aac.ts")
		s := start(t, presLadder(t, append(crashOnce(t, 60), lag)...))
		s.feed(t, steps, 4)
		require.Len(t, epochs(s.presOut), len(srcEpochs(steps))+1)
		assertRungZeroFirst(t, s.presOut, 3)
	})
	t.Run("slow respawn", func(t *testing.T) {
		// The new child comes over 2 s of stream time after the crash: the
		// old epoch's encoded tracks have run out their hold and left its
		// expected set, so only the new epoch's announcement holds the copy
		// IDR back.
		steps := fixtureSteps(t, "h264_aac.ts")
		opt := presLadder(t, append(crashOnce(t, 60), lag)...)
		opt.RespawnMin = 1500 * time.Millisecond
		s := start(t, opt)
		s.feed(t, steps, 2)
		require.Len(t, epochs(s.presOut), len(srcEpochs(steps))+1)
		assertRungZeroFirst(t, s.presOut, 3)
	})
}

// After a respawn the presentation has the rendition hubs' epochs, and
// each epoch's anchor is rendition 0's.
func TestPresentationEpochsMatchRenditions(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	s := start(t, presLadder(t, crashOnce(t, 50)...))
	out := s.feed(t, steps, 4)
	require.EqualValues(t, 2, s.tr.Stats().Spawns)
	assert.Equal(t, epochs(out[0]), epochs(s.presOut))
	assert.Len(t, epochs(s.presOut), len(srcEpochs(steps))+1)
	s.cols[0].mu.Lock()
	want := maps.Clone(s.cols[0].anchors)
	s.cols[0].mu.Unlock()
	s.pres.mu.Lock()
	got := maps.Clone(s.pres.anchors)
	s.pres.mu.Unlock()
	assert.Equal(t, want, got)
	for _, e := range epochs(s.presOut) {
		a, ok := s.tr.anchors.get(e)
		require.True(t, ok)
		assert.Equal(t, a, got[e])
	}
}

// A subscriber that joins the presentation after 3 GOPs gets the GOP
// cache: it starts with rung 0's IDR and holds every rung's IDR of that
// GOP.
func TestPresentationLateSubscriber(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	s := start(t, presLadder(t))
	h := s.tr.Presentation()
	done := play(t.Context(), s.src, steps, 2, true)
	defer func() { <-done }()
	require.Eventually(t, func() bool {
		s.pres.mu.Lock()
		defer s.pres.mu.Unlock()
		return len(keyPTS(ofTrack(s.pres.frames, 0, 0, media.KindVideo))) >= 4
	}, 10*time.Second, time.Millisecond)
	sub := h.SubscribeCached("late", 0)
	defer sub.Close()
	var got []media.Frame
	timeout := time.After(10 * time.Second)
	for len(got) < 3 || !slices.ContainsFunc(got[1:], func(f media.Frame) bool { return f.Track == 0 && f.Key }) {
		select {
		case d, ok := <-sub.C():
			if !ok {
				t.Fatal("hub closed before the next GOP")
			}
			got = append(got, d.Frame)
		case <-timeout:
			t.Fatal("no next GOP")
		}
	}
	first := got[0]
	require.True(t, first.Track == 0 && first.Key, "replay starts with IDR_0, got %+v", first)
	next := slices.IndexFunc(got[1:], func(f media.Frame) bool { return f.Track == 0 && f.Key }) + 1
	for _, track := range []int{1, 2} {
		assert.True(t, slices.ContainsFunc(got[:next], func(f media.Frame) bool {
			return f.Track == track && f.Key && f.PTS == first.PTS
		}), "track %d's IDR of the cached GOP", track)
	}
	assert.True(t, got[1].Track == 1 && got[1].Key && got[2].Track == 2 && got[2].Key, "the IDRs follow at once")
}

// The presentation counts its writes in PresentationOut; FramesOut and
// MergeDropped are what they are without it.
func TestPresentationStats(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	s := start(t, presLadder(t))
	out := s.feed(t, steps, 0)
	st := s.tr.Stats()
	assert.EqualValues(t, len(s.presOut), st.PresentationOut)
	assert.Zero(t, st.PresentationDropped)
	want := len(frames(steps))
	require.Len(t, st.FramesOut, 3)
	for i := range out {
		assert.EqualValues(t, want, st.FramesOut[i])
		assert.Len(t, out[i], want)
	}
	assert.Zero(t, st.MergeDropped)
}

// captureConfigure makes tr hand every Configure it writes to the returned
// channel, as well as to the child.
func captureConfigure(tr *Transcoder) <-chan wire.Configure {
	ch := make(chan wire.Configure, 16)
	tr.writeMsg = func(c *child, m wire.Message) error {
		if cfg, ok := m.(wire.Configure); ok {
			ch <- cfg
		}
		return c.w.Write(m)
	}
	return ch
}

// sentConfigure runs a transcoder with opt and returns the Configure its
// child is sent.
func sentConfigure(t *testing.T, opt Options) wire.Configure {
	t.Helper()
	var ch <-chan wire.Configure
	startWith(t, opt, func(tr *Transcoder) { ch = captureConfigure(tr) })
	select {
	case cfg := <-ch:
		return cfg
	case <-time.After(10 * time.Second):
		t.Fatal("no Configure")
		return wire.Configure{}
	}
}

func TestNewEncoderValidation(t *testing.T) {
	src := hub.New(hub.Options{})
	rung := func(v Video) []Rendition {
		v.Height, v.BitrateKbps = 240, 600
		return []Rendition{{Name: "a", Video: v}}
	}
	_, err := New(src, Options{Binary: "x", Renditions: rung(Video{Encoder: "qsv"})})
	require.EqualError(t, err, `transcode: new: rendition "a": encoder "qsv" is not one of x264, nvenc for h264`)
	_, err = New(src, Options{Binary: "x", Renditions: rung(Video{Encoder: EncoderNVENC, Preset: "veryfast"})})
	require.EqualError(t, err, `transcode: new: rendition "a": nvenc preset "veryfast" is not p1 to p7`)
	for _, preset := range []string{"p0", "p8", "p", "p11", "P5"} {
		_, err = New(src, Options{Binary: "x", Renditions: rung(Video{Encoder: EncoderNVENC, Preset: preset})})
		require.ErrorContains(t, err, "is not p1 to p7", preset)
	}
	_, err = New(src, Options{Binary: "x", Renditions: rung(Video{Encoder: EncoderNVENC, BFrames: 4})})
	require.EqualError(t, err, `transcode: new: rendition "a": bframes 4 outside [-1, 3]`)
	// An x264 preset is not checked on the host.
	_, err = New(src, Options{Binary: "x", Renditions: rung(Video{Encoder: EncoderX264, Preset: "veryfast"})})
	require.NoError(t, err)

	for _, b := range []int{2, 3} {
		opt := fakeOptions(t)
		opt.Renditions = rung(Video{Encoder: EncoderNVENC, BFrames: b})
		cfg := sentConfigure(t, opt)
		require.Len(t, cfg.Rungs, 1)
		assert.Equal(t, wire.Rung{Height: 240, BitrateKbps: 600, BFrames: b, Encoder: "nvenc"}, cfg.Rungs[0])
	}
	opt := fakeOptions(t)
	opt.Renditions = rung(Video{Encoder: EncoderNVENC, Preset: "p5"})
	cfg := sentConfigure(t, opt)
	require.Len(t, cfg.Rungs, 1)
	assert.Equal(t, "nvenc", cfg.Rungs[0].Encoder)
	assert.Equal(t, "p5", cfg.Rungs[0].Preset)

	// An x264 ladder's Configure is M4b's, byte for byte, whether the
	// encoder is named or not.
	const m4b = "0000002a12280a0c08f00110d804180020002a000a1008b40110ac02180020012a04666173741206086010001800"
	for _, enc := range []string{"", EncoderX264} {
		opt := fakeOptions(t)
		opt.Renditions = []Rendition{
			{Name: "t240", Video: Video{Height: 240, BitrateKbps: 600, Encoder: enc}},
			{Name: "t180", Video: Video{Height: 180, BitrateKbps: 300, BFrames: -1, Preset: "fast", Encoder: enc}},
		}
		opt.Audio = Audio{BitrateKbps: 96}
		var buf bytes.Buffer
		require.NoError(t, wire.NewWriter(&buf).Write(sentConfigure(t, opt)))
		assert.Equal(t, m4b, hex.EncodeToString(buf.Bytes()), "encoder %q", enc)
	}
}

// logLines returns the lines of a fake child's log file; none while it does
// not exist.
func logLines(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

// waitLog waits until the log at path is exactly want.
func waitLog(t *testing.T, path string, want ...string) {
	t.Helper()
	if !assert.Eventually(t, func() bool { return slices.Equal(logLines(t, path), want) }, 10*time.Second, time.Millisecond) {
		require.Equal(t, want, logLines(t, path))
	}
}

// waitLastLog waits until the last line of the log at path is want. A test
// that sets a watermark waits for it before it ends the run: Run may take
// the end of its source before the wake of a call made just before, and a
// watermark set as Run ends is not sent.
func waitLastLog(t *testing.T, path, want string) {
	t.Helper()
	last := func() string {
		lines := logLines(t, path)
		if len(lines) == 0 {
			return ""
		}
		return lines[len(lines)-1]
	}
	if !assert.Eventually(t, func() bool { return last() == want }, 10*time.Second, time.Millisecond) {
		require.Equal(t, want, last(), "%q", logLines(t, path))
	}
}

// watermarkLog adds the fake child's watermark log to opt and returns its
// path.
func watermarkLog(t *testing.T, opt *Options) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "watermark.log")
	opt.Env = append(opt.Env, transcodetest.EnvWatermarkLog+"="+path)
	return path
}

// end closes the source and waits for Run, so that the child has been sent
// everything queued for it.
func (s *session) end(t *testing.T) {
	t.Helper()
	s.src.Close()
	select {
	case err := <-s.errc:
		require.NoError(t, err)
		s.errc <- nil
	case <-time.After(20 * time.Second):
		t.Fatal("Run did not return after the source closed")
	}
}

func text(s string) *picture.Watermark { return &picture.Watermark{Text: s} }

// A watermark cannot be drawn on a rendition that copies its video (R-C5).
func TestWatermarkRejectsCopyRung(t *testing.T) {
	src := hub.New(hub.Options{})
	ladder := []Rendition{encode240, copySrc}
	const want = `rendition "src" copies video and cannot carry it`
	_, err := New(src, Options{Binary: "x", Renditions: ladder, Watermark: text("live")})
	require.EqualError(t, err, "transcode: new: watermark: "+want)
	tr, err := New(src, Options{Binary: "x", Renditions: ladder})
	require.NoError(t, err)
	require.EqualError(t, tr.SetWatermark(text("live")), "transcode: set watermark: "+want)
	require.NoError(t, tr.SetWatermark(nil), "no watermark is fine with a copy rung")

	// One that does not validate is refused the same way, and changes
	// nothing.
	_, err = New(src, Options{Binary: "x", Renditions: []Rendition{encode240}, Watermark: &picture.Watermark{}})
	require.EqualError(t, err, "transcode: new: watermark: neither text nor image")
	tr, err = New(src, Options{Binary: "x", Renditions: []Rendition{encode240}, Watermark: text("kept")})
	require.NoError(t, err)
	require.EqualError(t, tr.SetWatermark(text("50%")), "transcode: set watermark: text ends in a lone %")
	tr.mu.Lock()
	defer tr.mu.Unlock()
	assert.Equal(t, text("kept"), tr.watermark)
	assert.Zero(t, tr.watermarkVersion)
}

func TestWatermarkInConfigure(t *testing.T) {
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240}
	opt.Watermark = text("hello world %H:%M")
	log := watermarkLog(t, &opt)
	s := start(t, opt)
	waitLog(t, log, "configure text:hello world %H:%M")
	s.end(t)
	assert.Equal(t, []string{"configure text:hello world %H:%M"}, logLines(t, log))
}

func TestSetWatermarkReachesChild(t *testing.T) {
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240}
	log := watermarkLog(t, &opt)
	s := start(t, opt)
	waitLog(t, log, "configure none")
	require.NoError(t, s.tr.SetWatermark(text("live")))
	waitLog(t, log, "configure none", "set text:live")
	require.NoError(t, s.tr.SetWatermark(nil))
	waitLog(t, log, "configure none", "set text:live", "set none")
	s.end(t)
	assert.Equal(t, []string{"configure none", "set text:live", "set none"}, logLines(t, log))
}

func TestSetWatermarkLatestWins(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	// Before the child is spawned: its Configure carries the last call's,
	// and nothing is set afterwards.
	t.Run("before the child", func(t *testing.T) {
		opt := fakeOptions(t)
		opt.Renditions = []Rendition{encode240}
		log := watermarkLog(t, &opt)
		s := startWith(t, opt, func(tr *Transcoder) {
			for _, w := range []string{"first", "second", "third"} {
				require.NoError(t, tr.SetWatermark(text(w)))
			}
		})
		s.feed(t, steps, 0)
		assert.Equal(t, []string{"configure text:third"}, logLines(t, log))
	})
	// The writer is held before its snapshot while Run handles the hello
	// event: Run sends nothing for a child without a recorded version, and
	// a call made there is in the Configure.
	t.Run("before the snapshot", func(t *testing.T) {
		opt := fakeOptions(t)
		opt.Renditions = []Rendition{encode240}
		log := watermarkLog(t, &opt)
		reached, hold := make(chan struct{}), make(chan struct{})
		s := startWith(t, opt, func(tr *Transcoder) {
			for _, w := range []string{"first", "second", "third"} {
				require.NoError(t, tr.SetWatermark(text(w)))
			}
			tr.beforeConfigure = func(*child) {
				close(reached)
				<-hold
			}
		})
		<-reached
		// Frames are queued for the child only once Run has handed over on
		// its Hello; before, they go to the backlog.
		ctx, cancel := context.WithCancel(t.Context())
		played := play(ctx, s.src, steps, 1, false)
		require.Eventually(t, func() bool { return s.tr.Stats().MaxQueued > 0 }, 10*time.Second, time.Millisecond)
		cancel()
		<-played
		require.NoError(t, s.tr.SetWatermark(text("fourth")))
		time.Sleep(20 * time.Millisecond) // Run takes the wake, and must send nothing
		close(hold)
		s.end(t)
		assert.Equal(t, []string{"configure text:fourth"}, logLines(t, log))
	})
	// While a child runs and its writer is blocked: the calls collapse or
	// follow each other in order, and the last set is the last call's.
	t.Run("while the queue is blocked", func(t *testing.T) {
		opt := fakeOptions(t)
		opt.Renditions = []Rendition{encode240}
		log := watermarkLog(t, &opt)
		reached, hold := make(chan struct{}), make(chan struct{})
		var once sync.Once
		s := startWith(t, opt, func(tr *Transcoder) {
			tr.writeMsg = func(c *child, m wire.Message) error {
				if _, ok := m.(wire.Frame); ok {
					once.Do(func() {
						close(reached)
						<-hold
					})
				}
				return c.w.Write(m)
			}
		})
		ctx, cancel := context.WithCancel(t.Context())
		played := play(ctx, s.src, steps, 1, false)
		<-reached
		cancel()
		<-played
		calls := []string{"first", "second", "third"}
		for _, w := range calls {
			require.NoError(t, s.tr.SetWatermark(text(w)))
			time.Sleep(time.Millisecond)
		}
		close(hold)
		waitLastLog(t, log, "set text:third")
		s.end(t)
		lines := logLines(t, log)
		require.GreaterOrEqual(t, len(lines), 2, "%v", lines)
		require.LessOrEqual(t, len(lines), 4, "%v", lines)
		assert.Equal(t, "configure none", lines[0])
		last := -1
		for _, l := range lines[1:] {
			i := slices.Index(calls, strings.TrimPrefix(l, "set text:"))
			require.GreaterOrEqual(t, i, 0, "%v", lines)
			assert.Greater(t, i, last, "a later line carries an older watermark: %v", lines)
			last = i
		}
		assert.Equal(t, "set text:third", lines[len(lines)-1])
	})
}

// A call that lands after the writer's snapshot, whether or not Run has
// handled the hello event, becomes exactly one set; one that lands before
// it is in the Configure and is not set again.
func TestSetWatermarkBetweenConfigureAndHello(t *testing.T) {
	t.Run("after the Configure is written", func(t *testing.T) {
		opt := fakeOptions(t)
		opt.Renditions = []Rendition{encode240}
		log := watermarkLog(t, &opt)
		reached, hold := make(chan struct{}), make(chan struct{})
		s := startWith(t, opt, func(tr *Transcoder) {
			tr.writeMsg = func(c *child, m wire.Message) error {
				err := c.w.Write(m)
				if _, ok := m.(wire.Configure); ok {
					close(reached)
					<-hold
				}
				return err
			}
		})
		<-reached
		require.NoError(t, s.tr.SetWatermark(text("live")))
		close(hold)
		waitLastLog(t, log, "set text:live")
		s.end(t)
		assert.Equal(t, []string{"configure none", "set text:live"}, logLines(t, log))
	})
	t.Run("at a random moment", func(t *testing.T) {
		opt := fakeOptions(t)
		opt.Renditions = []Rendition{encode240}
		opt.Logger = nil
		dir := t.TempDir()
		inConfigure, set := 0, 0
		for i := range 200 {
			log := filepath.Join(dir, strconv.Itoa(i))
			o := opt
			o.Env = append(slices.Clone(opt.Env), transcodetest.EnvWatermarkLog+"="+log)
			src := hub.New(hub.Options{})
			tr, err := New(src, o)
			require.NoError(t, err)
			reached := make(chan struct{})
			// The writer and the caller both wait a random moment from the
			// same point, just before the snapshot.
			writer, caller := time.Duration(rand.IntN(200))*time.Microsecond, time.Duration(rand.IntN(200))*time.Microsecond
			tr.beforeConfigure = func(*child) {
				close(reached)
				time.Sleep(writer)
			}
			errc := make(chan error, 1)
			go func() { errc <- tr.Run(t.Context()) }()
			<-reached
			time.Sleep(caller)
			require.NoError(t, tr.SetWatermark(text("live")))
			// Either line names it; then the run ends, and with it the
			// chance of a second set, which the whole log would show.
			require.Eventually(t, func() bool {
				lines := logLines(t, log)
				return len(lines) > 0 && strings.HasSuffix(lines[len(lines)-1], "text:live")
			}, 10*time.Second, 100*time.Microsecond, "run %d", i)
			src.Close()
			require.NoError(t, <-errc)
			switch lines := logLines(t, log); {
			case slices.Equal(lines, []string{"configure text:live"}):
				inConfigure++
			case slices.Equal(lines, []string{"configure none", "set text:live"}):
				set++
			default:
				t.Fatalf("run %d: the child's watermark log is %q", i, lines)
			}
		}
		t.Logf("in the Configure %d times, set %d times", inConfigure, set)
	})
}

// A watermark set while a child ran is in the next child's Configure.
func TestWatermarkSurvivesRespawn(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := fakeOptions(t, crashOnce(t, 30)...)
	opt.Renditions = []Rendition{encode240}
	log := watermarkLog(t, &opt)
	s := start(t, opt)
	waitLog(t, log, "configure none")
	require.NoError(t, s.tr.SetWatermark(text("live")))
	waitLog(t, log, "configure none", "set text:live")
	s.feed(t, steps, 4)
	assert.EqualValues(t, 2, s.tr.Stats().Spawns)
	assert.Equal(t, []string{"configure none", "set text:live", "configure text:live"}, logLines(t, log))
}

func TestSetWatermarkBeforeAndAfterRun(t *testing.T) {
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240}
	log := watermarkLog(t, &opt)
	src := hub.New(hub.Options{})
	tr, err := New(src, opt)
	require.NoError(t, err)
	// Before Run: more calls than the wake channel holds.
	for _, w := range []string{"a", "b", "before"} {
		require.NoError(t, tr.SetWatermark(text(w)))
	}
	errc := make(chan error, 1)
	go func() { errc <- tr.Run(t.Context()) }()
	waitLog(t, log, "configure text:before")
	src.Close()
	require.NoError(t, <-errc)
	// After Run: nothing reads the wake channel any more.
	for _, w := range []string{"c", "d", "after"} {
		require.NoError(t, tr.SetWatermark(text(w)))
	}
	require.NoError(t, tr.SetWatermark(nil))
	require.Error(t, tr.SetWatermark(&picture.Watermark{}))
	assert.Equal(t, []string{"configure text:before"}, logLines(t, log))
}

// TestSetAudioGain: the gain is in the child's Configure, a call reaches the
// running child in order, and the next child starts with the latest, as a
// watermark is and does.
func TestSetAudioGain(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := fakeOptions(t, crashOnce(t, 30)...)
	opt.Renditions = []Rendition{encode240}
	opt.Audio.GainTenths = -15
	log := filepath.Join(t.TempDir(), "gain.log")
	opt.Env = append(opt.Env, transcodetest.EnvGainLog+"="+log)
	s := start(t, opt)
	waitLog(t, log, "configure -15")
	require.NoError(t, s.tr.SetAudioGain(60))
	waitLog(t, log, "configure -15", "set 60")
	const refused = "transcode: set audio gain: gain of 301 tenths of a dB is outside [-300, 300]"
	require.EqualError(t, s.tr.SetAudioGain(301), refused)
	s.feed(t, steps, 4)
	assert.EqualValues(t, 2, s.tr.Stats().Spawns)
	assert.Equal(t, []string{"configure -15", "set 60", "configure 60"}, logLines(t, log))

	_, err := New(hub.New(hub.Options{}), Options{Binary: "x", Renditions: []Rendition{encode240}, Audio: Audio{GainTenths: -301}})
	require.EqualError(t, err, "transcode: new: audio: gain of -301 tenths of a dB is outside [-300, 300]")
}

// TestSetAudioGainCopied: audio that is copied has no gain, whatever is asked.
func TestSetAudioGainCopied(t *testing.T) {
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{encode240}
	opt.Audio = Audio{Copy: true, GainTenths: 30}
	log := filepath.Join(t.TempDir(), "gain.log")
	opt.Env = append(opt.Env, transcodetest.EnvGainLog+"="+log)
	s := startWith(t, opt, func(tr *Transcoder) { require.NoError(t, tr.SetAudioGain(60)) })
	waitLog(t, log, "configure none")
	require.NoError(t, s.tr.SetAudioGain(-60))
	s.end(t)
	assert.Equal(t, []string{"configure none"}, logLines(t, log))
}

// A child that announces another wire version and exits at once is still
// fatal: the version is checked before the exit is. Whether the host reads
// the Hello before or after the exit is up to the OS.
func TestVersionMismatchThenExit(t *testing.T) {
	opt := fakeOptions(t, transcodetest.EnvVersion+"=1", transcodetest.EnvExitAfterHello+"=1")
	opt.Renditions = []Rendition{encode240}
	tr, err := New(hub.New(hub.Options{}), opt)
	require.NoError(t, err)
	errc := make(chan error, 1)
	go func() { errc <- tr.Run(t.Context()) }()
	select {
	case err := <-errc:
		require.ErrorIs(t, err, errVersion)
		assert.ErrorContains(t, err, fmt.Sprintf("1, want %d", wire.Version))
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not fail")
	}
	assert.EqualValues(t, 1, tr.Stats().Spawns)
}

// Thumbnails of a stream that needs no child are the Thumbnailer's.
func TestThumbnailNeedsChild(t *testing.T) {
	src := hub.New(hub.Options{})
	_, err := New(src, Options{Renditions: []Rendition{copySrc}, Audio: Audio{Copy: true}, Thumbnail: &picture.Thumbnail{}})
	require.EqualError(t, err, "transcode: new: thumbnails of a passthrough stream need a Thumbnailer")
	_, err = New(src, Options{Binary: "x", Renditions: []Rendition{encode240}, Thumbnail: &picture.Thumbnail{IntervalSec: -1}})
	require.EqualError(t, err, "transcode: new: thumbnail: interval -1 out of range 0..3600")
	// A child that only encodes audio will do, and so will one that encodes
	// video.
	_, err = New(src, Options{Binary: "x", Renditions: []Rendition{copySrc}, Thumbnail: &picture.Thumbnail{}})
	require.NoError(t, err)
	_, err = New(src, Options{Binary: "x", Renditions: []Rendition{encode240, copySrc}, Audio: Audio{Copy: true}, Thumbnail: &picture.Thumbnail{}})
	require.NoError(t, err)
}

// shotLog collects the shots OnShot is called with.
type shotLog struct {
	mu    sync.Mutex
	shots []picture.Shot
}

func (l *shotLog) add(s picture.Shot) {
	l.mu.Lock()
	l.shots = append(l.shots, s)
	l.mu.Unlock()
}

func (l *shotLog) all() []picture.Shot {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.shots)
}

// videoKeys returns the PTS of the video keyframes in fs.
func videoKeys(fs []media.Frame) []int64 {
	var out []int64
	for _, f := range fs {
		if f.Kind() == media.KindVideo && f.Key {
			out = append(out, f.PTS)
		}
	}
	return out
}

// A child that encodes video makes the shots itself: the host passes them
// on, keeps the latest and counts them, and nothing else changes.
func TestShotsFromChild(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	ladder := []Rendition{encode240, copySrc}

	plain := fakeOptions(t)
	plain.Renditions = ladder
	ps := start(t, plain)
	want := ps.feed(t, steps, 0)
	wantStats := ps.tr.Stats()

	opt := fakeOptions(t, transcodetest.EnvShots+"=1", transcodetest.EnvStatsInterval+"=5ms")
	opt.Renditions = ladder
	opt.Thumbnail = &picture.Thumbnail{IntervalSec: 2, Height: 90, Quality: 70}
	// A clock far from the real one: Shot's time is Options.Now's.
	const ahead = 1000 * time.Hour
	opt.Now = func() time.Time { return time.Now().Add(ahead) }
	var shots shotLog
	opt.OnShot = shots.add
	var cfgs <-chan wire.Configure
	s := startWith(t, opt, func(tr *Transcoder) { cfgs = captureConfigure(tr) })
	_, _, ok := s.tr.Shot()
	assert.False(t, ok, "no shot yet")
	before := time.Now().Add(ahead)
	<-play(t.Context(), s.src, steps, 0, false)
	keys := videoKeys(shifted(frames(steps)))
	require.Len(t, keys, 6)
	require.Eventually(t, func() bool { return s.tr.Stats().Child.Thumbnails == uint64(len(keys)) },
		10*time.Second, time.Millisecond, "Stats().Child.Thumbnails follows the child's Stats")
	got := s.feed(t, nil, 0)
	after := time.Now().Add(ahead)

	assert.Equal(t, opt.Thumbnail, (<-cfgs).Thumbnail, "the child is asked for the shots")
	all := shots.all()
	require.Len(t, all, len(keys), "OnShot saw every shot")
	for i, sh := range all {
		assert.Equal(t, keys[i], sh.PTS, "shot %d is in rendition time", i)
		assert.Equal(t, uint32(1), sh.Epoch)
		assert.NotEmpty(t, sh.JPEG)
	}
	last, at, ok := s.tr.Shot()
	require.True(t, ok)
	assert.Equal(t, all[len(all)-1], last)
	assert.False(t, at.Before(before) || at.After(after), "at %v outside [%v, %v]", at, before, after)

	st := s.tr.Stats()
	assert.EqualValues(t, len(keys), st.Child.Thumbnails)
	assert.Zero(t, st.Child.ThumbnailsFailed)
	assert.Zero(t, st.ShotKeysSkipped, "the child has the video: the host sends it no extra key")
	assert.Equal(t, wantStats.FramesOut, st.FramesOut)
	assert.Equal(t, wantStats.FramesIn, st.FramesIn)
	for i := range want {
		assertSameFrames(t, sortTD(want[i]), sortTD(got[i]), ladder[i].Name)
		assert.Equal(t, epochs(want[i]), epochs(got[i]))
	}
}

// childWrites records, per child, the frames the host wrote to it.
type childWrites struct {
	mu   sync.Mutex
	pids []int
	by   map[int][]media.Frame
}

func (w *childWrites) hook(tr *Transcoder) {
	w.by = map[int][]media.Frame{}
	tr.writeMsg = func(c *child, m wire.Message) error {
		if f, ok := m.(wire.Frame); ok {
			w.mu.Lock()
			if _, seen := w.by[c.p.pid]; !seen {
				w.pids = append(w.pids, c.p.pid)
			}
			w.by[c.p.pid] = append(w.by[c.p.pid], f.F)
			w.mu.Unlock()
		}
		return c.w.Write(m)
	}
}

// frameLogVideo returns the PTS and epoch of the video lines of a fake
// child's frame log, which must all be keyframes, and the count of its
// audio lines.
func frameLogVideo(t *testing.T, path string) (video []media.Frame, audio int) {
	t.Helper()
	for _, l := range logLines(t, path) {
		var kind, key string
		var f media.Frame
		_, err := fmt.Sscanf(l, "%s %d %d %d %s", &kind, &f.Track, &f.PTS, &f.Epoch, &key)
		require.NoError(t, err, l)
		if kind == "audio" {
			audio++
			continue
		}
		require.Equal(t, "key", key, "the child got a video frame that is no keyframe: %s", l)
		video = append(video, f)
	}
	return video, audio
}

// A child that only encodes audio is sent the main video's keyframe
// whenever a thumbnail is due, and nothing else of the video (R-C10a). The
// renditions are those of a run without thumbnails.
func TestShotsFromAudioOnlyChild(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	src := frames(steps)
	ladder := []Rendition{copySrc}
	var srcVideo, srcAudio int
	for _, f := range src {
		if f.Kind() == media.KindVideo {
			srcVideo++
		} else {
			srcAudio++
		}
	}
	thumbnail := &picture.Thumbnail{IntervalSec: 2}

	t.Run("due keys only", func(t *testing.T) {
		plain := fakeOptions(t)
		plain.Renditions = ladder
		want := start(t, plain).feed(t, steps, 4)

		log := filepath.Join(t.TempDir(), "frames.log")
		opt := fakeOptions(t, transcodetest.EnvShots+"=1", transcodetest.EnvFrameLog+"="+log)
		opt.Renditions = ladder
		opt.Thumbnail = thumbnail
		var shots shotLog
		opt.OnShot = shots.add
		var cfgs <-chan wire.Configure
		s := startWith(t, opt, func(tr *Transcoder) { cfgs = captureConfigure(tr) })
		// The feed starts once the child has said Hello (its Configure is
		// written after it): at 4 times real time the six keys are 0.25 s
		// apart, and a child slow to start on a loaded runner would
		// otherwise miss the first ones.
		var cfg wire.Configure
		select {
		case cfg = <-cfgs:
		case <-time.After(10 * time.Second):
			t.Fatal("no Configure: the child never said Hello")
		}
		got := s.feed(t, steps, 4)

		assert.Empty(t, cfg.Rungs)
		assert.NotNil(t, cfg.Audio)
		assert.Equal(t, thumbnail, cfg.Thumbnail)

		video, audio := frameLogVideo(t, log)
		assert.Equal(t, srcAudio, audio, "the child got every audio frame")
		// Of the six keys, one second apart, the child gets every other
		// one from the first it is offered: 3 (at least 2 is asserted, as
		// before, for a writer slow to take a key).
		require.GreaterOrEqual(t, len(video), 2, "%v", video)
		require.LessOrEqual(t, len(video), 3, "%v", video)
		keys := videoKeys(shifted(src))
		for i, f := range video {
			assert.Contains(t, keys, f.PTS, "a source keyframe, in rendition time")
			assert.Equal(t, uint32(1), f.Epoch)
			assert.Zero(t, f.Track)
			if i > 0 {
				assert.GreaterOrEqual(t, f.PTS-video[i-1].PTS, int64(180000), "the keys are an interval apart")
			}
		}
		all := shots.all()
		require.Len(t, all, len(video), "a shot for every key")
		for i, sh := range all {
			assert.Equal(t, video[i].PTS, sh.PTS)
			assert.Equal(t, video[i].Epoch, sh.Epoch)
		}
		last, _, ok := s.tr.Shot()
		require.True(t, ok)
		assert.Equal(t, all[len(all)-1], last)

		st := s.tr.Stats()
		assert.Zero(t, st.DroppedBeforeKey)
		assert.Zero(t, st.MergeDropped)
		assert.EqualValues(t, len(src), st.FramesOut[0])
		assertSameFrames(t, sortTD(want[0]), sortTD(got[0]), "src")
		assert.Equal(t, epochs(want[0]), epochs(got[0]))
		check(t, got[0], "src")
	})

	// The source hub's cache is replayed to the transcoder before its child
	// can have said Hello: the cached keyframe is not put in the child's
	// pre-Hello backlog, it is skipped.
	t.Run("none before the Hello", func(t *testing.T) {
		log := filepath.Join(t.TempDir(), "frames.log")
		opt := fakeOptions(t, transcodetest.EnvFrameLog+"="+log)
		opt.Renditions = ladder
		opt.Thumbnail = thumbnail
		s := &session{src: hub.New(hub.Options{GOPCacheFrames: 64}), errc: make(chan error, 1)}
		// One GOP: a keyframe and what follows it.
		var gop []step
		for _, st := range steps {
			if st.anchor == nil && st.f.Kind() == media.KindVideo && st.f.Key && st.f.PTS > src[0].PTS {
				break
			}
			gop = append(gop, st)
		}
		<-play(t.Context(), s.src, gop, 0, false)
		tr, err := New(s.src, opt)
		require.NoError(t, err)
		go func() { s.errc <- tr.Run(t.Context()) }()
		require.Eventually(t, func() bool { return tr.Stats().ShotKeysSkipped == 1 }, 10*time.Second, time.Millisecond)
		s.end(t)
		video, audio := frameLogVideo(t, log)
		assert.Empty(t, video, "the keyframe that came before the Hello is not sent after it")
		assert.NotZero(t, audio)
		assert.EqualValues(t, 1, tr.Stats().ShotKeysSkipped)
	})

	// A child that never says Hello takes no key: each due key is counted,
	// and the copied video is written all the same.
	t.Run("a child that reads nothing", func(t *testing.T) {
		opt := fakeOptions(t, transcodetest.EnvNoHello+"=1")
		opt.Renditions = ladder
		opt.Thumbnail = thumbnail
		s := start(t, opt)
		got := s.feed(t, steps, 0)
		st := s.tr.Stats()
		assert.EqualValues(t, len(videoKeys(src)), st.ShotKeysSkipped, "every key was due, and none was taken")
		var video []media.Frame
		for _, f := range got[0] {
			if f.Kind() == media.KindVideo {
				video = append(video, f)
			}
		}
		assert.Len(t, video, srcVideo, "the copy path kept writing")
		_, _, ok := s.tr.Shot()
		assert.False(t, ok)
	})

	// The child exits mid-run. The next child is sent nothing below K, no
	// video in its pre-Hello backlog either, and the rendition's epochs and
	// anchors are those of the same run without thumbnails.
	t.Run("respawn", func(t *testing.T) {
		run := func(th *picture.Thumbnail) (*session, []media.Frame, *childWrites) {
			opt := fakeOptions(t, append(crashOnce(t, 110), transcodetest.EnvShots+"=1")...)
			opt.Renditions = ladder
			opt.Thumbnail = th
			w := &childWrites{}
			s := startWith(t, opt, w.hook)
			return s, s.feed(t, steps, 2)[0], w
		}
		ps, want, _ := run(nil)
		s, got, w := run(thumbnail)

		require.EqualValues(t, 2, s.tr.Stats().Spawns)
		eps := epochs(got)
		require.Equal(t, []uint32{1, 2}, eps)
		assert.Equal(t, epochs(want), eps)
		ps.cols[0].mu.Lock()
		s.cols[0].mu.Lock()
		assert.Equal(t, ps.cols[0].anchors, s.cols[0].anchors, "the anchors of a run without thumbnails")
		k := s.cols[0].anchors[2].Start // K + Delay
		s.cols[0].mu.Unlock()
		ps.cols[0].mu.Unlock()
		assert.Equal(t, firstOfEpoch(want, 2).PTS, firstOfEpoch(got, 2).PTS)
		assert.Equal(t, k, firstOfEpoch(got, 2).PTS)

		require.Len(t, w.pids, 2)
		first, second := w.by[w.pids[0]], w.by[w.pids[1]]
		for _, f := range first {
			assert.Equal(t, uint32(1), f.Epoch)
			if f.Kind() == media.KindVideo {
				assert.True(t, f.Key)
			}
		}
		require.NotEmpty(t, second)
		assert.Equal(t, media.KindVideo, second[0].Kind(), "the new child starts at K, which is due in the new epoch")
		for _, f := range second {
			assert.Equal(t, uint32(2), f.Epoch, "nothing of the old epoch reaches the new child")
			if f.Kind() == media.KindVideo {
				assert.True(t, f.Key)
				assert.GreaterOrEqual(t, f.PTS, k, "no video below K")
			}
		}
		assert.Equal(t, k, second[0].PTS)
	})
}

// nvencNoFallback is an NVENC rendition that must not fall back to x264.
var nvencNoFallback = Rendition{Name: "n240", Video: Video{Height: 240, BitrateKbps: 600, Encoder: EncoderNVENC, NoFallback: true}}

// NoFallback is for NVENC renditions only (R-E9).
func TestNoFallbackOptions(t *testing.T) {
	src := hub.New(hub.Options{})
	_, err := New(src, Options{Binary: "x", Renditions: []Rendition{nvencNoFallback}})
	require.NoError(t, err)
	for _, enc := range []string{"", EncoderX264} {
		r := nvencNoFallback
		r.Video.Encoder = enc
		_, err = New(src, Options{Binary: "x", Renditions: []Rendition{r}})
		require.EqualError(t, err, `transcode: new: rendition "n240": no_fallback needs encoder nvenc`, "encoder %q", enc)
	}
	cp := Rendition{Name: "src", Video: Video{Copy: true, Encoder: EncoderNVENC, NoFallback: true}}
	_, err = New(src, Options{Binary: "x", Renditions: []Rendition{encode240, cp}})
	require.EqualError(t, err, `transcode: new: rendition "src": no_fallback needs encoder nvenc`)
}

// The flag goes into its rung of the child's Configure, and only its rung.
func TestNoFallbackReachesChild(t *testing.T) {
	opt := fakeOptions(t)
	plain := Rendition{Name: "n180", Video: Video{Height: 180, BitrateKbps: 300, Encoder: EncoderNVENC}}
	opt.Renditions = []Rendition{nvencNoFallback, plain, encode240}
	cfg := sentConfigure(t, opt)
	require.Len(t, cfg.Rungs, 3)
	assert.Equal(t, wire.Rung{Height: 240, BitrateKbps: 600, Encoder: "nvenc", NoFallback: true}, cfg.Rungs[0])
	assert.Equal(t, wire.Rung{Height: 180, BitrateKbps: 300, Encoder: "nvenc"}, cfg.Rungs[1])
	assert.False(t, cfg.Rungs[2].NoFallback)
}

// gateAfter records the waits asked of it and fires one only when told to.
type gateAfter struct {
	mu     sync.Mutex
	delays []time.Duration
	chans  []chan time.Time
	asked  chan struct{} // one token per call
}

func newGateAfter() *gateAfter { return &gateAfter{asked: make(chan struct{}, 64)} }

func (g *gateAfter) After(d time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	g.mu.Lock()
	g.delays = append(g.delays, d)
	g.chans = append(g.chans, c)
	g.mu.Unlock()
	g.asked <- struct{}{}
	return c
}

// wait waits for the next call.
func (g *gateAfter) wait(t *testing.T) {
	t.Helper()
	select {
	case <-g.asked:
	case <-time.After(20 * time.Second):
		t.Fatal("no wait was asked for")
	}
}

// fire fires the wait of call i.
func (g *gateAfter) fire(i int) {
	g.mu.Lock()
	c := g.chans[i]
	g.mu.Unlock()
	c <- time.Now()
}

// waits returns the waits asked for so far.
func (g *gateAfter) waits() []time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.delays)
}

// A child that cannot open the encoder of a no_fallback rung ends with a
// fatal Error coded ErrorEncoderRefused: the host counts it, names it in the
// exit, and respawns with the usual backoff; no frame goes out, and nothing
// counts as a fallback.
func TestRefusalCounted(t *testing.T) {
	g := newGateAfter()
	opt := fakeOptions(t, transcodetest.EnvRefuse+"=0")
	opt.RespawnMin = 0 // the default, 250 ms
	opt.After = g.After
	opt.Renditions = []Rendition{nvencNoFallback, encode180}
	opt.Presentation = true
	s := start(t, opt)

	video := slices.DeleteFunc(fixtureSteps(t, "h264_aac.ts"), func(s step) bool {
		return s.anchor == nil && s.f.Kind() != media.KindVideo
	})
	ctx, cancel := context.WithCancel(t.Context())
	fed := play(ctx, s.src, longGOP(video, 100, 1), 4, false)
	defer func() {
		cancel()
		<-fed
	}()

	g.wait(t) // the first respawn
	exits := s.ev.of(EventExited)
	require.Len(t, exits, 1)
	st := s.tr.Stats()
	assert.EqualValues(t, 1, st.EncoderRefusals)
	assert.EqualValues(t, 1, st.Spawns)
	assert.EqualValues(t, 1, st.Exits)
	assert.Zero(t, st.Child.EncoderFallbacks)
	require.NotZero(t, exits[0].PID)
	require.Error(t, exits[0].Err)
	assert.Contains(t, exits[0].Err.Error(), "no_fallback")
	assert.Contains(t, exits[0].Err.Error(), fmt.Sprintf("transcode: child %d: ", exits[0].PID))
	assert.True(t, strings.HasSuffix(exits[0].Err.Error(),
		": rung 0: nvenc could not be opened and no_fallback is set: fake"), exits[0].Err.Error())

	g.fire(0)
	g.wait(t) // the second
	st = s.tr.Stats()
	assert.EqualValues(t, 2, st.EncoderRefusals)
	assert.EqualValues(t, 2, st.Spawns)
	assert.EqualValues(t, 2, st.Exits)
	assert.Zero(t, st.Child.EncoderFallbacks)
	assert.Len(t, s.ev.of(EventExited), 2)
	ms := time.Millisecond
	assert.Equal(t, []time.Duration{250 * ms, 500 * ms}, g.waits())
	for i, n := range st.FramesOut {
		assert.Zero(t, n, opt.Renditions[i].Name)
	}
	assert.Zero(t, st.PresentationOut)
}

// A child's last fatal Error message, cut to 256 bytes, ends its exit error;
// the exit error of a child that sent none is what it was.
func TestFatalMessageInExitError(t *testing.T) {
	exitErr := func(t *testing.T, env ...string) error {
		t.Helper()
		ra := &recordAfter{full: make(chan struct{})}
		opt := fakeOptions(t, env...)
		opt.After = ra.After
		opt.Renditions = []Rendition{encode240}
		s := start(t, opt)
		select {
		case <-ra.full:
		case <-time.After(20 * time.Second):
			t.Fatal("no exit")
		}
		exits := s.ev.of(EventExited)
		require.Len(t, exits, 1)
		assert.Zero(t, s.tr.Stats().EncoderRefusals)
		return exits[0].Err
	}
	t.Run("message", func(t *testing.T) {
		err := exitErr(t, "OS_TRANSCODE_FAKE="+fatalChildMode)
		assert.Regexp(t, `^transcode: child \d+: exit status 1: x{256}$`, err.Error())
	})
	t.Run("none", func(t *testing.T) {
		err := exitErr(t, transcodetest.EnvCrashAfter+"=0")
		assert.Regexp(t, `^transcode: child \d+: exit status 2$`, err.Error())
	})
}

func TestCutMessage(t *testing.T) {
	assert.Equal(t, "short", cutMessage("short"))
	assert.Equal(t, strings.Repeat("x", 256), cutMessage(strings.Repeat("x", 300)))
	// A rune that would be cut in two is left out.
	s := strings.Repeat("x", 255) + "é" + "tail"
	assert.Equal(t, strings.Repeat("x", 255), cutMessage(s))
}

// The fixture font, for watermarks that carry one.
func fixtureFont(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile("../../testdata/fixtures/fonts/DejaVuSansMono.ttf")
	require.NoError(t, err)
	return b
}

// A watermark's font reaches the running child and the next one, and the
// transcoder shares the caller's bytes rather than copying them (R-E8); an
// image is still copied.
func TestSetWatermarkCarriesFont(t *testing.T) {
	font := fixtureFont(t)
	steps := fixtureSteps(t, "h264_aac.ts")
	opt := fakeOptions(t, crashOnce(t, 30)...)
	opt.Renditions = []Rendition{encode240}
	log := watermarkLog(t, &opt)
	s := start(t, opt)
	waitLog(t, log, "configure none")
	w := &picture.Watermark{Text: "live", Font: font}
	require.NoError(t, s.tr.SetWatermark(w))
	want := fmt.Sprintf("text:live font=%d", len(font))
	waitLog(t, log, "configure none", "set "+want)
	s.tr.mu.Lock()
	held := s.tr.watermark
	s.tr.mu.Unlock()
	assert.NotSame(t, w, held, "the struct is copied")
	assert.Same(t, &font[0], &held.Font[0], "the font is shared")
	assert.Len(t, held.Font, len(font))
	s.feed(t, steps, 4)
	assert.EqualValues(t, 2, s.tr.Stats().Spawns)
	assert.Equal(t, []string{"configure none", "set " + want, "configure " + want}, logLines(t, log))

	jpg, err := picture.EncodeJPEG(image.NewGray(image.Rect(0, 0, 8, 8)), 80)
	require.NoError(t, err)
	tr, err := New(hub.New(hub.Options{}), Options{Binary: "x", Renditions: []Rendition{encode240}, Watermark: &picture.Watermark{Image: jpg}})
	require.NoError(t, err)
	assert.NotSame(t, &jpg[0], &tr.watermark.Image[0], "New copies the image")
	assert.Equal(t, jpg, tr.watermark.Image)
	require.NoError(t, tr.SetWatermark(&picture.Watermark{Image: jpg}))
	assert.NotSame(t, &jpg[0], &tr.watermark.Image[0], "SetWatermark copies the image")
	assert.Equal(t, jpg, tr.watermark.Image)
	tr, err = New(hub.New(hub.Options{}), Options{Binary: "x", Renditions: []Rendition{encode240}, Watermark: &picture.Watermark{Text: "x", Font: font}})
	require.NoError(t, err)
	assert.Same(t, &font[0], &tr.watermark.Font[0], "New shares the font")
}

// A path into a child's watermark temp directory reads "the watermark temp
// dir" wherever the child's text reaches the log, the status or an event:
// its stderr lines (libav's drawtext names fontfile= and textfile=), its
// Error messages and the exit error's last word.
func TestHideChildPaths(t *testing.T) {
	const word = "the watermark temp dir"
	for in, want := range map[string]string{
		"no path here": "no path here",
		"watermark: write text: open /tmp/ostx-wm-123-4567/text.tmp: no space left on device":           "watermark: write text: open " + word + "/text.tmp: no space left on device",
		"[Parsed_drawtext_0] fontfile='/var/tmp/x/ostx-wm-9-1/font.ttf' textfile=/tmp/ostx-wm-9-1/text": "[Parsed_drawtext_0] fontfile='" + word + "/font.ttf' textfile=" + word + "/text",
		`"/tmp/ostx-wm-1-2"`: `"` + word + `"`,
	} {
		assert.Equal(t, want, hideChildPaths(in), in)
	}

	// childError's last word.
	tr := &Transcoder{}
	c := &child{}
	tr.childError(c, wire.Error{Fatal: true, Message: "watermark: temp dir: mkdir /tmp/ostx-wm-5-6: no space left on device"})
	assert.Equal(t, "watermark: temp dir: mkdir "+word+": no space left on device", c.lastWord)

	// The stderr relay, through a child.
	var buf syncBuffer
	opt := fakeOptions(t, transcodetest.EnvStderr+"=fontfile='/tmp/ostx-wm-77-88/font.ttf'")
	opt.Logger = slog.New(slog.NewTextHandler(&buf, nil))
	opt.Renditions = []Rendition{encode240}
	start(t, opt)
	require.Eventually(t, func() bool { return strings.Contains(buf.String(), "fontfile=") }, 10*time.Second, time.Millisecond)
	assert.Contains(t, buf.String(), word+"/font.ttf")
	assert.NotContains(t, buf.String(), "/tmp/ostx-wm-", "a host path in the log")
}

// sentToChild records, per child, the frames the host wrote to it, with
// their ForceKey, and the barriers the router announced.
type sentToChild struct {
	mu       sync.Mutex
	pids     []int
	by       map[int][]wire.Frame
	barriers []barrierAt
}

// barrierAt is one announced barrier.
type barrierAt struct {
	epoch uint32
	pts   int64
}

func (w *sentToChild) hook(tr *Transcoder) {
	w.by = map[int][]wire.Frame{}
	tr.writeMsg = func(c *child, m wire.Message) error {
		if f, ok := m.(wire.Frame); ok {
			w.mu.Lock()
			if _, seen := w.by[c.p.pid]; !seen {
				w.pids = append(w.pids, c.p.pid)
			}
			w.by[c.p.pid] = append(w.by[c.p.pid], f)
			w.mu.Unlock()
		}
		return c.w.Write(m)
	}
	tr.onBarrier = func(epoch uint32, pts int64) {
		w.mu.Lock()
		w.barriers = append(w.barriers, barrierAt{epoch, pts})
		w.mu.Unlock()
	}
}

// video returns the video frames written to child pid, in order.
func (w *sentToChild) video(pid int) []wire.Frame {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []wire.Frame
	for _, f := range w.by[pid] {
		if f.F.Kind() == media.KindVideo {
			out = append(out, f)
		}
	}
	return out
}

// audio returns the audio frames written to child pid, in order.
func (w *sentToChild) audio(pid int) []wire.Frame {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []wire.Frame
	for _, f := range w.by[pid] {
		if f.F.Kind() == media.KindAudio {
			out = append(out, f)
		}
	}
	return out
}

func (w *sentToChild) announced() []barrierAt {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.barriers)
}

// forced returns the epoch and PTS of the frames of vs sent with ForceKey.
func forced(vs []wire.Frame) []barrierAt {
	var out []barrierAt
	for _, v := range vs {
		if v.ForceKey {
			out = append(out, barrierAt{v.F.Epoch, v.F.PTS})
		}
	}
	return out
}

// assertGridKeys checks that the frames of vs carry ForceKey exactly where a
// grid of interval, disarmed at the first frame and at each new epoch, puts
// its keys, and that the first frame is a forced source keyframe.
func assertGridKeys(t *testing.T, vs []wire.Frame, interval int64, msg string) {
	t.Helper()
	require.NotEmpty(t, vs, msg)
	assert.True(t, vs[0].F.Key && vs[0].ForceKey, "%s: the first frame is a forced source keyframe", msg)
	g := grid{interval: interval}
	epoch := vs[0].F.Epoch
	for i, v := range vs {
		if v.F.Epoch != epoch {
			epoch = v.F.Epoch
			g.reset()
		}
		assert.Equal(t, g.key(v.F), v.ForceKey, "%s: frame %d (PTS %d)", msg, i, v.F.PTS)
	}
}

// ptsOf returns the PTS of bs.
func ptsOf(bs []barrierAt) []int64 {
	out := make([]int64, len(bs))
	for i, b := range bs {
		out[i] = b.pts
	}
	return out
}

// With a keyframe interval the host decides the rendition keyframes on a
// grid (D3, Review Focus 9): the frames it sends with ForceKey are exactly
// the grid's keys, it announces a barrier at each and only at those, and
// the rungs and the presentation key there, together. After a respawn the
// grid starts again from a source keyframe.
func TestGridKeysAndBarriers(t *testing.T) {
	const interval = 2 * media.ClockRate
	ladder := func(env ...string) Options {
		opt := fakeOptions(t, env...)
		opt.Renditions = []Rendition{encode240, encode120}
		opt.Presentation = true
		opt.KeyframeInterval = interval
		return opt
	}
	assertOutputs := func(t *testing.T, s *session, out [][]media.Frame, want []int64) {
		t.Helper()
		for i, fs := range out {
			assert.Equal(t, want, keyPTS(fs), "rung %d keys", i)
			check(t, fs, fmt.Sprintf("rung %d", i))
		}
		for i := range out {
			assert.Equal(t, want, keyPTS(ofTrack(s.presOut, PresentationTrack(i), PresentationTrack(i), media.KindVideo)),
				"presentation track %d keys", i)
		}
	}
	t.Run("one child", func(t *testing.T) {
		steps := fixtureSteps(t, "h264_aac.ts")
		w := &sentToChild{}
		s := startWith(t, ladder(), w.hook)
		out := s.feed(t, steps, 0)
		require.Len(t, w.pids, 1)
		vs := w.video(w.pids[0])
		assertGridKeys(t, vs, interval, "child")
		keys := forced(vs)
		require.GreaterOrEqual(t, len(keys), 3, "keys at 0, 2 and 4 s")
		for i := 1; i < len(keys); i++ {
			assert.Equal(t, int64(interval), keys[i].pts-keys[i-1].pts, "key %d", i)
		}
		assert.Less(t, len(keys), len(keyPTS(frames(steps))), "fewer keys than the source's")
		assert.Equal(t, keys, w.announced(), "a barrier at each key and only there")
		for _, a := range w.audio(w.pids[0]) {
			require.False(t, a.ForceKey, "audio is never forced")
		}
		assertOutputs(t, s, out, ptsOf(keys))
		assert.Zero(t, s.tr.Stats().DroppedBeforeKey)
	})
	t.Run("respawn", func(t *testing.T) {
		steps := fixtureSteps(t, "h264_aac.ts")
		w := &sentToChild{}
		s := startWith(t, ladder(crashOnce(t, 50)...), w.hook)
		out := s.feed(t, steps, 4)
		require.Len(t, w.pids, 2)
		for i, pid := range w.pids {
			assertGridKeys(t, w.video(pid), interval, fmt.Sprintf("child %d", i))
		}
		// What the second child was sent starts a new rendition epoch at K,
		// whatever the first child's cadence was.
		second := w.video(w.pids[1])
		assert.Greater(t, second[0].F.Epoch, w.video(w.pids[0])[0].F.Epoch)
		announced := w.announced()
		for _, k := range forced(second) {
			assert.Contains(t, announced, k, "a barrier at the second child's key %d", k.pts)
		}
		want := keyPTS(out[0])
		assert.Contains(t, want, second[0].F.PTS)
		for _, p := range want {
			assert.Contains(t, ptsOf(announced), p, "a barrier at the rung key %d", p)
		}
		assertOutputs(t, s, out, want)
	})
}

// Without an interval the host forces exactly the source's keyframes and
// announces today's barriers.
func TestForceKeyFollowsSourceWithoutInterval(t *testing.T) {
	steps := fixtureSteps(t, "h264_aac.ts")
	w := &sentToChild{}
	s := startWith(t, presLadder(t), w.hook)
	s.feed(t, steps, 0)
	require.Len(t, w.pids, 1)
	vs := w.video(w.pids[0])
	require.NotEmpty(t, vs)
	for i, v := range vs {
		require.Equal(t, v.F.Key, v.ForceKey, "video frame %d", i)
	}
	as := w.audio(w.pids[0])
	require.NotEmpty(t, as)
	for i, a := range as {
		require.False(t, a.ForceKey, "audio frame %d", i)
	}
	assert.Equal(t, keyPTS(shifted(frames(steps))), ptsOf(w.announced()))
}

// New checks the wire version 4 fields of every rendition through the
// codec table, each refusal naming the rendition.
func TestNewValidatesV4(t *testing.T) {
	src := hub.New(hub.Options{})
	v := func(mod func(*Video)) Video {
		x := Video{Height: 240, BitrateKbps: 600}
		mod(&x)
		return x
	}
	for name, c := range map[string]struct {
		opt  Options
		want string
	}{
		"copy with an interval": {
			Options{Renditions: []Rendition{encode240, copySrc}, KeyframeInterval: 2 * media.ClockRate},
			`rendition "src" copies video and keeps the source's keyframes: it cannot follow a keyframe interval`,
		},
		"odd height":    {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Height = 181 })}}}, `rendition "a": height 181 is not even and at least 2 for h264`},
		"negative":      {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Height = -2 })}}}, `rendition "a": height -2 is not even and at least 2 for h264`},
		"odd width":     {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Width = 321 })}}}, `rendition "a": width 321 is not even and at least 2 for h264`},
		"small h265":    {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.Height = media.CodecH265, 62 })}}}, `rendition "a": height 62 is not even and at least 64 for h265`},
		"small av1":     {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.Width = media.CodecAV1, 32 })}}}, `rendition "a": width 32 is not even and at least 64 for av1`},
		"no side":       {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Height = 0 })}}}, `rendition "a": no width and no height`},
		"resize, h":     {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Resize = "crop" })}}}, `rendition "a": a resize mode needs both a width and a height`},
		"resize, w":     {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Height, x.Width, x.Resize = 0, 320, "pad" })}}}, `rendition "a": a resize mode needs both a width and a height`},
		"bad resize":    {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Width, x.Resize = 320, "zoom" })}}}, `rendition "a": the resize mode is not pad, crop, stretch or fit`},
		"x265 on h264":  {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Encoder = EncoderX265 })}}}, `rendition "a": encoder "x265" is not one of x264, nvenc for h264`},
		"x264 on h265":  {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.Encoder = media.CodecH265, EncoderX264 })}}}, `rendition "a": encoder "x264" is not one of x265, nvenc for h265`},
		"x264 on av1":   {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.Encoder = media.CodecAV1, EncoderX264 })}}}, `rendition "a": encoder "x264" is not one of svtav1, nvenc for av1`},
		"aac":           {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec = media.CodecAAC })}}}, `rendition "a": codec aac is not h264, h265 or av1`},
		"fps num only":  {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.FPSNum = 25 })}}}, `rendition "a": framerate 25/0 needs both a numerator and a denominator`},
		"fps den only":  {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.FPSDen = 1 })}}}, `rendition "a": framerate 0/1 needs both a numerator and a denominator`},
		"fps 121":       {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.FPSNum, x.FPSDen = 121, 1 })}}}, `rendition "a": framerate 121/1 is not 1 to 120 fps`},
		"fps below 1":   {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.FPSNum, x.FPSDen = 1, 2 })}}}, `rendition "a": framerate 1/2 is not 1 to 120 fps`},
		"fps negative":  {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.FPSNum, x.FPSDen = -25, -1 })}}}, `rendition "a": framerate -25/-1 is not 1 to 120 fps`},
		"profile":       {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Profile = "main10" })}}}, `rendition "a": the profile is not one of high, main, baseline for h264`},
		"level":         {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Level = "6.2" })}}}, `rendition "a": the level is not one of 3.0, 3.1, 3.2, 4.0, 4.1, 4.2, 5.0, 5.1, 5.2 for h264`},
		"av1 level":     {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.Level = media.CodecAV1, "4.0" })}}}, `rendition "a": av1 takes no level`},
		"baseline b":    {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Profile, x.BFrames = "baseline", 1 })}}}, `rendition "a": bframes 1: h264 baseline takes no B-frames`},
		"av1 b":         {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.BFrames = media.CodecAV1, 2 })}}}, `rendition "a": bframes 2: av1 main takes no B-frames`},
		"interval 0.5":  {Options{Renditions: []Rendition{encode240}, KeyframeInterval: media.ClockRate / 2}, `keyframe interval 45000 ticks is not 1 to 10 s`},
		"interval 11":   {Options{Renditions: []Rendition{encode240}, KeyframeInterval: 11 * media.ClockRate}, `keyframe interval 990000 ticks is not 1 to 10 s`},
		"interval < 0":  {Options{Renditions: []Rendition{encode240}, KeyframeInterval: -1}, `keyframe interval -1 ticks is not 1 to 10 s`},
		"deinterlace":   {Options{Renditions: []Rendition{encode240}, Deinterlace: "yadif"}, `deinterlace is not auto, tff, bff or progressive`},
		"nvenc preset":  {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.Encoder, x.Preset = media.CodecH265, EncoderNVENC, "veryfast" })}}}, `rendition "a": nvenc preset "veryfast" is not p1 to p7`},
		"av1 bitrate":   {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.BitrateKbps = media.CodecAV1, 100001 })}}}, `rendition "a": bitrate 100001 kbps is above 100000, the av1 maximum`},
		"av1 nvenc b 1": {Options{Renditions: []Rendition{{Name: "a", Video: v(func(x *Video) { x.Codec, x.Encoder, x.BFrames = media.CodecAV1, EncoderNVENC, 1 })}}}, `rendition "a": bframes 1: av1 main takes no B-frames`},
	} {
		c.opt.Binary = "x"
		_, err := New(src, c.opt)
		require.EqualError(t, err, "transcode: new: "+c.want, name)
	}

	for name, opt := range map[string]Options{
		"width only":      {Renditions: []Rendition{{Name: "a", Video: Video{Width: 320, BitrateKbps: 600}}}},
		"both, default":   {Renditions: []Rendition{{Name: "a", Video: Video{Width: 320, Height: 240, BitrateKbps: 600}}}},
		"both, each mode": {Renditions: []Rendition{{Name: "a", Video: Video{Width: 320, Height: 240, Resize: "fit", BitrateKbps: 600}}}},
		"h265 main10":     {Renditions: []Rendition{{Name: "a", Video: Video{Codec: media.CodecH265, Encoder: EncoderX265, Profile: "main10", Level: "4.1", Height: 64, BitrateKbps: 600}}}},
		"av1 nvenc":       {Renditions: []Rendition{{Name: "a", Video: Video{Codec: media.CodecAV1, Encoder: EncoderNVENC, Preset: "p5", BFrames: -1, Height: 240, BitrateKbps: 600}}}},
		"av1 at its max":  {Renditions: []Rendition{{Name: "a", Video: Video{Codec: media.CodecAV1, Height: 240, BitrateKbps: 100000}}}},
		"svtav1":          {Renditions: []Rendition{{Name: "a", Video: Video{Codec: media.CodecAV1, Encoder: EncoderSVTAV1, Height: 240, BitrateKbps: 600}}}},
		"named h264":      {Renditions: []Rendition{{Name: "a", Video: Video{Codec: media.CodecH264, Profile: "baseline", BFrames: -1, Height: 240, BitrateKbps: 600}}}},
		"framerate":       {Renditions: []Rendition{{Name: "a", Video: Video{FPSNum: 30000, FPSDen: 1001, Height: 240, BitrateKbps: 600}}}},
		"fps 1 and 120":   {Renditions: []Rendition{{Name: "a", Video: Video{FPSNum: 1, FPSDen: 1, Height: 240, BitrateKbps: 600}}, {Name: "b", Video: Video{FPSNum: 120, FPSDen: 1, Height: 240, BitrateKbps: 600}}}},
		"interval 1 s":    {Renditions: []Rendition{encode240}, KeyframeInterval: media.ClockRate, Deinterlace: "auto"},
		"interval 10 s":   {Renditions: []Rendition{encode240}, KeyframeInterval: 10 * media.ClockRate, Deinterlace: "progressive"},
		"copy, no ladder": {Renditions: []Rendition{copySrc}, Audio: Audio{Copy: true}},
	} {
		opt.Binary = "x"
		_, err := New(src, opt)
		require.NoError(t, err, name)
	}
}

// New maps each rendition to its wire.Rung: the codec's software encoder
// as "", H.264 as codec 0, so that an x264 rung's Rung is the one of
// before wire version 4; and the transcode's interval and deinterlacer to
// the Configure.
func TestNewMapsRungs(t *testing.T) {
	opt := fakeOptions(t)
	opt.Renditions = []Rendition{
		{Name: "h265", Video: Video{
			Codec: media.CodecH265, Encoder: EncoderX265, Profile: "main10", Level: "4.1",
			Width: 426, Height: 240, Resize: "crop", FPSNum: 30000, FPSDen: 1001, BitrateKbps: 600,
		}},
		{Name: "h264", Video: Video{Height: 180, BitrateKbps: 300, BFrames: -1, Preset: "fast", Encoder: EncoderX264}},
		{Name: "named", Video: Video{Codec: media.CodecH264, Height: 180, BitrateKbps: 300}},
		{Name: "pad", Video: Video{Width: 320, Height: 240, BitrateKbps: 300}},
		{Name: "wide", Video: Video{Width: 320, BitrateKbps: 300}},
		{Name: "av1", Video: Video{Codec: media.CodecAV1, Encoder: EncoderNVENC, NoFallback: true, Height: 240, BitrateKbps: 500}},
		{Name: "svt", Video: Video{Codec: media.CodecAV1, Encoder: EncoderSVTAV1, Preset: "8", Height: 240, BitrateKbps: 500}},
	}
	opt.KeyframeInterval = 2 * media.ClockRate
	opt.Deinterlace = "tff"
	cfg := sentConfigure(t, opt)
	assert.Equal(t, []wire.Rung{
		{
			Codec: media.CodecH265, Profile: "main10", Level: "4.1",
			Width: 426, Height: 240, Resize: picture.ResizeCrop, FPSNum: 30000, FPSDen: 1001, BitrateKbps: 600,
		},
		{Height: 180, BitrateKbps: 300, BFrames: -1, Preset: "fast"},
		{Height: 180, BitrateKbps: 300},
		{Width: 320, Height: 240, Resize: picture.ResizePad, BitrateKbps: 300},
		{Width: 320, BitrateKbps: 300},
		{Codec: media.CodecAV1, Encoder: EncoderNVENC, NoFallback: true, Height: 240, BitrateKbps: 500},
		{Codec: media.CodecAV1, Preset: "8", Height: 240, BitrateKbps: 500},
	}, cfg.Rungs)
	assert.EqualValues(t, 2*media.ClockRate, cfg.KeyframeTicks)
	assert.Equal(t, picture.DeinterlaceTFF, cfg.Deinterlace)

	opt.Renditions = opt.Renditions[1:2]
	opt.KeyframeInterval, opt.Deinterlace = 0, "progressive"
	cfg = sentConfigure(t, opt)
	assert.Zero(t, cfg.KeyframeTicks)
	assert.Equal(t, picture.DeinterlaceOff, cfg.Deinterlace)
}
