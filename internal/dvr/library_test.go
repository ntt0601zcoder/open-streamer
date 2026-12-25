package dvr

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
)

// openLib opens a library and closes it at the end of the test.
func openLib(t testing.TB, opt Options) *Library {
	t.Helper()
	l, err := Open(opt)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l
}

// libRec returns the started recording of name.
func libRec(t testing.TB, l *Library, name string) *recording {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entries[name]
	require.NotNil(t, e, name)
	require.NotNil(t, e.rec, name)
	return e.rec
}

// waitOpen waits for rec's open to end.
func waitOpen(t testing.TB, rec *recording) {
	t.Helper()
	select {
	case <-rec.ready():
	case <-time.After(10 * time.Second):
		t.Fatal("the recording did not open")
	}
}

// gateFS is the real file system whose every call waits while the gate is shut.
type gateFS struct {
	mu   sync.Mutex
	open chan struct{} // closed while the gate is open
}

func newGate() *gateFS {
	g := &gateFS{open: make(chan struct{})}
	close(g.open)
	return g
}

func (g *gateFS) shut() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open = make(chan struct{})
}

func (g *gateFS) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	select {
	case <-g.open:
	default:
		close(g.open)
	}
}

func (g *gateFS) wait() {
	g.mu.Lock()
	ch := g.open
	g.mu.Unlock()
	<-ch
}

func (g *gateFS) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	g.wait()
	return osFiles.OpenFile(name, flag, perm)
}
func (g *gateFS) Rename(old, new string) error { g.wait(); return osFiles.Rename(old, new) }
func (g *gateFS) Remove(name string) error     { g.wait(); return osFiles.Remove(name) }
func (g *gateFS) MkdirAll(dir string, perm os.FileMode) error {
	g.wait()
	return osFiles.MkdirAll(dir, perm)
}

func (g *gateFS) ReadDir(dir string) ([]os.DirEntry, error) {
	g.wait()
	return osFiles.ReadDir(dir)
}
func (g *gateFS) SyncDir(dir string) error { g.wait(); return osFiles.SyncDir(dir) }

// recordAll makes a recording of one 2 s segment for each name under root, through a library it closes.
func recordAll(t *testing.T, root string, lim Limits, names ...string) {
	t.Helper()
	clk := newClock(t0)
	l, err := Open(Options{Dir: root, Now: clk.Now})
	require.NoError(t, err)
	for _, name := range names {
		r, err := l.Recorder(name)
		require.NoError(t, err)
		f := r.Begin(twoSec, lim)
		feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 1, 2*sec)
		f.Close(StopStreamStopped)
	}
	require.NoError(t, l.Close())
}

// TestOpenChecksDir: Open creates an absent directory 0750, and refuses one it cannot write, without the path.
func TestOpenChecksDir(t *testing.T) {
	t.Run("absent", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "dvr")
		openLib(t, Options{Dir: dir})
		fi, err := os.Stat(dir)
		require.NoError(t, err)
		assert.True(t, fi.IsDir())
		if runtime.GOOS != "windows" {
			assert.Equal(t, os.FileMode(0o750), fi.Mode().Perm())
		}
		entries, err := os.ReadDir(dir)
		require.NoError(t, err)
		assert.Empty(t, entries, "the check file is removed")
	})
	t.Run("a file", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "dvr")
		require.NoError(t, os.WriteFile(dir, []byte("x"), 0o600))
		_, err := Open(Options{Dir: dir})
		require.Error(t, err)
		assert.True(t, strings.HasPrefix(err.Error(), "dvr: open: "), err.Error())
		assert.NotContains(t, err.Error(), dir)
	})
	t.Run("read only", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs unix permissions and a user that is not root")
		}
		dir := filepath.Join(t.TempDir(), "dvr")
		require.NoError(t, os.Mkdir(dir, 0o500))
		_, err := Open(Options{Dir: dir})
		require.Error(t, err)
		assert.True(t, strings.HasPrefix(err.Error(), "dvr: open: "), err.Error())
		assert.NotContains(t, err.Error(), dir)
	})
	t.Run("no dir", func(t *testing.T) {
		_, err := Open(Options{})
		require.EqualError(t, err, "dvr: open: no directory")
	})
}

// TestOpenReadsNothing: Open and Configure touch no file of a recording; Info opens that one only; the first Sweep
// starts the others, and the next ages them.
func TestOpenReadsNothing(t *testing.T) {
	root := t.TempDir()
	names := make([]string, 50)
	streams := map[string]Stream{}
	for i := range names {
		names[i] = fmt.Sprintf("s%02d", i)
		streams[names[i]] = Stream{Limits: hour}
	}
	recordAll(t, root, hour, names...)

	spy := newSpy(nil)
	l := openLib(t, Options{Dir: root, files: spy})
	l.Configure(streams)
	inside := func(name string) []string {
		var out []string
		for _, p := range spy.paths() {
			rel, err := filepath.Rel(root, p)
			require.NoError(t, err)
			if first, _, _ := strings.Cut(rel, string(filepath.Separator)); first == name || (name == "" && rel != "." && rel != checkFile) {
				out = append(out, rel)
			}
		}
		return out
	}
	assert.Empty(t, inside(""), "Open and Configure read no recording")

	in, ok := l.Info(context.Background(), "s07")
	require.True(t, ok)
	assert.Equal(t, uint64(1), in.Segments)
	assert.Equal(t, inside(""), inside("s07"), "Info opened s07 only")
	assert.NotEmpty(t, inside("s07"))

	now := t0.Add(2 * time.Hour)
	l.Sweep(now) // sweeps s07, open already, and starts every other open
	assert.NoDirExists(t, filepath.Join(root, "s07"))
	for _, name := range names {
		if name != "s07" {
			assert.DirExists(t, filepath.Join(root, name), "a recording not open yet is skipped")
			waitOpen(t, libRec(t, l, name))
		}
	}
	l.Sweep(now)
	for _, name := range names {
		assert.NoDirExists(t, filepath.Join(root, name), "aged out, held by no Recorder: removed")
	}
}

// TestConfigureDoesNoIO: Configure returns while every file call blocks; the writers rewrite limits.json after.
func TestConfigureDoesNoIO(t *testing.T) {
	root := t.TempDir()
	g := newGate()
	l := openLib(t, Options{Dir: root, files: g})
	streams := map[string]Stream{}
	for i := range 500 {
		name := fmt.Sprintf("s%03d", i)
		streams[name] = Stream{Limits: Limits{RetentionHours: 48}}
		_, err := l.Recorder(name)
		require.NoError(t, err)
	}
	for name := range streams {
		waitOpen(t, libRec(t, l, name))
	}
	g.shut()
	done := make(chan struct{})
	go func() {
		l.Configure(streams)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		g.release()
		t.Fatal("Configure waited for the disk")
	}
	g.release()
	require.Eventually(t, func() bool {
		for name := range streams {
			b, err := os.ReadFile(filepath.Join(root, name, limitsFile))
			if err != nil {
				return false
			}
			if lim, ok := decodeLimits(b); !ok || lim.RetentionHours != 48 {
				return false
			}
		}
		return true
	}, 20*time.Second, 10*time.Millisecond)
}

// TestTimeline: the library's timeline is the recording's, clipped to the floor after a sweep by age.
func TestTimeline(t *testing.T) {
	root := t.TempDir()
	rec, want := gapScenario(t, filepath.Join(root, "cam"))
	closeRec(t, rec)
	at := func(s float64) time.Time { return micro(t0.Add(time.Duration(s * float64(time.Second)))) }

	l := openLib(t, Options{Dir: root})
	ctx := context.Background()
	tl, ok := l.Timeline(ctx, "cam", time.Time{}, time.Time{}, 0)
	require.True(t, ok)
	assert.Equal(t, Timeline{Oldest: want[0].From, Newest: want[4].To, Ranges: want, Gaps: gapsOf(want)}, tl)

	l.Sweep(at(15).Add(24 * time.Hour)) // the segment [12, 14] ended before the cutoff; [14, 16] ends after it
	clipped := append([]Range{{From: at(14), To: at(16)}}, want[2:]...)
	tl, ok = l.Timeline(ctx, "cam", time.Time{}, time.Time{}, 0)
	require.True(t, ok)
	assert.Equal(t, Timeline{Oldest: at(14), Newest: want[4].To, Ranges: clipped, Gaps: gapsOf(clipped)}, tl)
	in, ok := l.Info(ctx, "cam")
	require.True(t, ok)
	assert.Equal(t, at(14), in.Oldest)
	tl, ok = l.Timeline(ctx, "cam", at(13), at(30), 0)
	require.True(t, ok)
	assert.Equal(t, clipped[:2], tl.Ranges, "a window before the floor starts at it")

	tl, ok = l.Timeline(ctx, "cam", time.Time{}, time.Time{}, 6000)
	assert.True(t, ok, "a limit above 5000 is the caller's to refuse")
	assert.Equal(t, clipped, tl.Ranges)
	_, ok = l.Timeline(ctx, "nope", time.Time{}, time.Time{}, 0)
	assert.False(t, ok)
}

// TestStopping: after Stopping every session closes as "server_stopped", in recordings open then and later.
func TestStopping(t *testing.T) {
	root := t.TempDir()
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 2, 2*sec)
	l.Stopping()
	assert.Equal(t, StopServerStopped, f.Close(StopStreamStopped))
	r2, err := l.Recorder("door")
	require.NoError(t, err)
	assert.Equal(t, StopServerStopped, r2.Begin(twoSec, day).Close(StopDVROff))
	require.NoError(t, l.Close())
	_, err = l.Recorder("cam")
	require.Error(t, err)

	clk.Add(30 * time.Second)
	l = openLib(t, Options{Dir: root, Now: clk.Now})
	r, err = l.Recorder("cam")
	require.NoError(t, err)
	f = r.Begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, clk.Now(), vid(0), aud(1))), 2, 2*sec)
	assert.Equal(t, StopStreamStopped, f.Close(StopStreamStopped), "a new library is not stopping")
	tl, ok := l.Timeline(context.Background(), "cam", time.Time{}, time.Time{}, 0)
	require.True(t, ok)
	assert.Len(t, tl.Ranges, 2)
	assert.Equal(t, []Gap{{Start: tl.Ranges[0].To, End: tl.Ranges[1].From}}, tl.Gaps)
}

// TestOnDropHook: a run of drops calls Options.OnDrop once, with the stream's name.
func TestOnDropHook(t *testing.T) {
	run := func(t *testing.T, onDrop func(stream, reason string)) *recording {
		b := newBlocking(true)
		l := openLib(t, Options{Dir: t.TempDir(), files: b, OnDrop: onDrop})
		r, err := l.Recorder("cam")
		require.NoError(t, err)
		f := r.Begin(twoSec, day)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		for range 20 {
			f.Segment(s.next(2*sec), s.ep)
		}
		rec := libRec(t, l, "cam")
		b.unblock()
		drain(t, rec)
		return rec
	}
	var mu sync.Mutex
	var calls []string
	rec := run(t, func(stream, reason string) {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, stream+" "+reason)
	})
	assert.Positive(t, rec.info().Dropped.Queue)
	mu.Lock()
	assert.Equal(t, []string{"cam queue"}, calls)
	mu.Unlock()
	assert.NotPanics(t, func() { run(t, nil) })
}

// TestLibraryIgnoresForeign: entries that are not recordings are ignored, with one warning each, and never deleted.
func TestLibraryIgnoresForeign(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"Bad Name", "con"} {
		require.NoError(t, os.Mkdir(filepath.Join(root, d), 0o750))
		require.NoError(t, os.WriteFile(filepath.Join(root, d, limitsFile), []byte(`{"retention_hours":1}`), 0o600))
	}
	require.NoError(t, os.WriteFile(filepath.Join(root, "plain"), []byte("x"), 0o600))
	sink := &logSink{}
	l := openLib(t, Options{Dir: root, Logger: slog.New(sink)})
	assert.Equal(t, 3, sink.count("not a recording"))
	for _, name := range []string{"Bad Name", "con", "plain"} {
		assert.Equal(t, 1, sink.count("name="+name), name)
	}
	l.Sweep(t0.Add(1000 * time.Hour))
	l.Sweep(t0.Add(1000 * time.Hour))
	assert.FileExists(t, filepath.Join(root, "Bad Name", limitsFile))
	assert.FileExists(t, filepath.Join(root, "con", limitsFile))
	assert.FileExists(t, filepath.Join(root, "plain"))
	_, ok := l.Info(context.Background(), "con")
	assert.False(t, ok)
	_, err := l.Recorder("Bad Name")
	assert.Error(t, err)
}

// TestBrokenRecordingRetried: a recording whose open fails is logged and skipped, the others work, and a later
// sweep opens it once it is fixed; one of a newer version is logged once and never touched.
func TestBrokenRecordingRetried(t *testing.T) {
	root := t.TempDir()
	recordAll(t, root, day, "cam", "door", "new")
	meta := filepath.Join(root, "door", metaFile)
	require.NoError(t, os.Remove(meta))
	require.NoError(t, os.Mkdir(meta, 0o750))
	require.NoError(t, os.WriteFile(filepath.Join(root, "new", metaFile), []byte(`{"v":2,"ast_us":1}`), 0o600))
	snapshot := func() map[string]string {
		out := map[string]string{}
		entries, err := os.ReadDir(filepath.Join(root, "new"))
		require.NoError(t, err)
		for _, e := range entries {
			b, err := os.ReadFile(filepath.Join(root, "new", e.Name()))
			require.NoError(t, err)
			out[e.Name()] = string(b)
		}
		return out
	}
	before := snapshot()

	sink := &logSink{}
	clk := newClock(t0.Add(time.Minute))
	l := openLib(t, Options{Dir: root, Now: clk.Now, Logger: slog.New(sink)})
	l.Sweep(clk.Now())
	for _, name := range []string{"cam", "door", "new"} {
		waitOpen(t, libRec(t, l, name))
	}
	door, newer := libRec(t, l, "door"), libRec(t, l, "new")
	require.Error(t, door.opened())
	require.ErrorIs(t, newer.opened(), errNewer)
	in, ok := l.Info(context.Background(), "cam")
	require.True(t, ok)
	assert.Equal(t, uint64(1), in.Segments)
	in, ok = l.Info(context.Background(), "door")
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(in.LastError, "dvr: open: "), in.LastError)
	assert.NotContains(t, in.LastError, root)

	for range 3 {
		l.Sweep(clk.Now())
		drain(t, door)
		drain(t, newer)
	}
	assert.GreaterOrEqual(t, sink.count("stream=door"), 2, "asked again at each sweep")
	assert.Equal(t, 1, sink.count("stream=new"), "a newer version is logged once")
	assert.Equal(t, before, snapshot(), "and never touched")

	require.NoError(t, os.Remove(meta))
	l.Sweep(clk.Now())
	drain(t, door)
	require.NoError(t, door.opened())
	in, ok = l.Info(context.Background(), "door")
	require.True(t, ok)
	assert.Equal(t, uint64(1), in.Segments)
}

// TestRecorderDirIsFile (I-6): a stream directory that is a file fails in the writer, not in Recorder: Info shows the
// error and the drops, and recording resumes by itself once it is fixed.
func TestRecorderDirIsFile(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "cam")
	require.NoError(t, os.WriteFile(path, []byte("x"), 0o600))
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err, "Recorder does no I/O")
	f := r.Begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 1, 2*sec)
	in, ok := l.Info(context.Background(), "cam")
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(in.LastError, "dvr: "), in.LastError)
	assert.NotContains(t, in.LastError, root)
	assert.Equal(t, uint64(1), in.Dropped.Write)

	require.NoError(t, os.Remove(path))
	l.Sweep(clk.Now()) // asks the failed open again
	rec := libRec(t, l, "cam")
	drain(t, rec)
	feed(clk, f, s, 1, 2*sec)
	in, ok = l.Info(context.Background(), "cam")
	require.True(t, ok)
	assert.Equal(t, uint64(1), in.Segments)
}

// TestConfigureLanguage: recording returns the audio language Configure gave.
func TestConfigureLanguage(t *testing.T) {
	l := openLib(t, Options{Dir: t.TempDir()})
	_, err := l.Recorder("cam")
	require.NoError(t, err)
	l.Configure(map[string]Stream{"cam": {Limits: day, AudioLanguage: "vie"}, "off": {}})
	rec, lang, ok := l.recording("cam")
	require.True(t, ok)
	assert.Equal(t, libRec(t, l, "cam"), rec)
	assert.Equal(t, "vie", lang)
	l.Configure(map[string]Stream{})
	_, lang, ok = l.recording("cam")
	require.True(t, ok)
	assert.Empty(t, lang)
	_, _, ok = l.recording("nope")
	assert.False(t, ok)
	_, _, ok = l.recording("off")
	assert.False(t, ok)
}

// TestCollect: every family of R-DV17, one series per open recording and reason, HELP once per family, no path.
func TestCollect(t *testing.T) {
	root := t.TempDir()
	recordAll(t, root, day, "listed")
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, day)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 3, 2*sec)
	r, err = l.Recorder("door")
	require.NoError(t, err)
	r.Begin(twoSec, day).Close(StopStreamStopped)
	waitOpen(t, libRec(t, l, "door"))

	var reg metrics.Registry
	reg.Register(l.Collect)
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, w.Code, w.Body.String())
	body := w.Body.String()
	samples, err := metricstest.Parse(strings.NewReader(body))
	require.NoError(t, err, body)
	assert.NotContains(t, body, root)

	families := map[string][]string{
		"openstreamer_dvr_recording":              nil,
		"openstreamer_dvr_bytes":                  nil,
		"openstreamer_dvr_span_seconds":           nil,
		"openstreamer_dvr_segments_total":         nil,
		"openstreamer_dvr_dropped_segments_total": {"queue", "write", "empty"},
		"openstreamer_dvr_retired_segments_total": {"age", "size"},
		"openstreamer_dvr_deleted_bytes_total":    nil,
		"openstreamer_dvr_recoveries_total":       nil,
	}
	for name, reasons := range families {
		assert.Equal(t, 1, strings.Count(body, "# HELP "+name+" "), name)
		n := 0
		for _, s := range samples {
			if s.Name == name {
				n++
				assert.NotEqual(t, "listed", s.Labels["stream"], "a recording not open has no series")
			}
		}
		assert.Equal(t, 2*max(1, len(reasons)), n, name)
		for _, reason := range reasons {
			_, ok := metricstest.Find(samples, name, "stream", "cam", "reason", reason)
			assert.True(t, ok, "%s %s", name, reason)
		}
	}
	val := func(name string, labels ...string) float64 {
		v, ok := metricstest.Find(samples, name, append([]string{"stream", "cam"}, labels...)...)
		require.True(t, ok, name)
		return v
	}
	assert.Equal(t, 1.0, val("openstreamer_dvr_recording"))
	assert.Equal(t, 3.0, val("openstreamer_dvr_segments_total"))
	assert.Equal(t, 6.0, val("openstreamer_dvr_span_seconds"))
	assert.Positive(t, val("openstreamer_dvr_bytes"))
	assert.Zero(t, val("openstreamer_dvr_dropped_segments_total", "reason", "queue"))
	v, ok := metricstest.Find(samples, "openstreamer_dvr_recording", "stream", "door")
	require.True(t, ok)
	assert.Zero(t, v)
}

// TestCloseParallel: Close stops every writer at once under one bound.
func TestCloseParallel(t *testing.T) {
	b := newBlocking(true)
	l, err := Open(Options{Dir: t.TempDir(), files: b})
	require.NoError(t, err)
	const bound = 300 * time.Millisecond
	l.closeWait = bound
	recs := make([]*recording, 0, 3)
	for _, name := range []string{"a", "b", "c"} {
		r, err := l.Recorder(name)
		require.NoError(t, err)
		s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
		r.Begin(twoSec, day).Segment(s.next(2*sec), s.ep)
		recs = append(recs, libRec(t, l, name))
	}
	start := time.Now()
	err = l.Close()
	elapsed := time.Since(start)
	require.EqualError(t, err, "dvr: close: 3 of 3 writers did not stop: context deadline exceeded")
	assert.Less(t, elapsed, 2*bound, "one bound for all, not one each")
	b.unblock()
	for _, rec := range recs {
		select {
		case <-rec.done:
		case <-time.After(10 * time.Second):
			t.Fatal("a writer did not end")
		}
	}
	_, err = l.Recorder("a")
	assert.Error(t, err)
	l.Sweep(t0.Add(1000 * time.Hour)) // a closed library sweeps nothing
}

// TestRunStops: Run ticks and sweeps on its own until its context ends.
func TestRunStops(t *testing.T) {
	root := t.TempDir()
	clk := newClock(t0)
	l := openLib(t, Options{Dir: root, Now: clk.Now, Tuning: Tuning{
		SweepEvery: 10 * time.Millisecond, TickEvery: 5 * time.Millisecond, ChunkSpan: 4 * time.Second,
	}})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, hour)
	feed(clk, f, newSrc(epoch(0, 0, t0, vid(0), aud(1))), 6, 2*sec)
	f.Close(StopStreamStopped)
	dir := filepath.Join(root, "cam")
	require.Equal(t, 3, countFiles(dir, "idx"))
	clk.Set(t0.Add(2 * time.Hour))

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		l.Run(ctx)
		close(done)
	}()
	require.Eventually(t, func() bool { return countFiles(dir, "idx") == 0 && countFiles(dir, "dat") == 0 },
		10*time.Second, 5*time.Millisecond, "the tick seals the last chunk, and a sweep deletes them all")
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return")
	}
	ctx, cancel = context.WithCancel(context.Background()) // with the default periods, too

	cancel()
	l2 := openLib(t, Options{Dir: t.TempDir()})
	l2.Run(ctx)
}

// TestInfoWaitsForOpen: Info and Timeline wait for the open under their context, then say what they know.
func TestInfoWaitsForOpen(t *testing.T) {
	root := t.TempDir()
	recordAll(t, root, day, "cam")
	g := newGate()
	l := openLib(t, Options{Dir: root, files: g})
	g.shut()
	defer g.release()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	in, ok := l.Info(ctx, "cam")
	require.True(t, ok)
	assert.Equal(t, "dvr: open: in progress", in.LastError)
	_, ok = l.Timeline(ctx, "cam", time.Time{}, time.Time{}, 0)
	assert.False(t, ok, "the context ended before the open")
	require.Error(t, ctx.Err())
	g.release()
	in, ok = l.Info(context.Background(), "cam")
	require.True(t, ok)
	assert.Empty(t, in.LastError)
	assert.Equal(t, uint64(1), in.Segments)
}

// TestBeginCapsLimits: Begin and Configure cap the hours at 8760 (X3); Begin without hours keeps 8760.
func TestBeginCapsLimits(t *testing.T) {
	l := openLib(t, Options{Dir: t.TempDir()})
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	rec := libRec(t, l, "cam")
	r.Begin(twoSec, Limits{RetentionHours: 9000}).Close(StopStreamStopped)
	assert.Equal(t, Limits{RetentionHours: 8760}, rec.limits())
	r.Begin(twoSec, Limits{RetentionHours: 2}).Close(StopStreamStopped)
	r.Begin(twoSec, Limits{}).Close(StopStreamStopped)
	assert.Equal(t, Limits{RetentionHours: 8760}, rec.limits())
	l.Configure(map[string]Stream{"cam": {Limits: Limits{RetentionHours: 10_000, MaxBytes: 5 << 20}}})
	assert.Equal(t, Limits{RetentionHours: 8760, MaxBytes: 5 << 20}, rec.limits())
	l.Configure(map[string]Stream{"cam": {Limits: Limits{RetentionHours: 3, MaxBytes: -1}}})
	assert.Equal(t, Limits{RetentionHours: 8760, MaxBytes: 5 << 20}, rec.limits(), "invalid: as not named")
}

// TestEmptyRecordingKeepsForeignFiles: an empty recording's own files go, but a directory holding anything else
// stays, with that file.
func TestEmptyRecordingKeepsForeignFiles(t *testing.T) {
	root := t.TempDir()
	recordAll(t, root, hour, "cam")
	dir := filepath.Join(root, "cam")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "notes.txt"), []byte("x"), 0o600))
	sink := &logSink{}
	l := openLib(t, Options{Dir: root, Logger: slog.New(sink)})
	now := t0.Add(3 * time.Hour)
	l.Sweep(now)
	waitOpen(t, libRec(t, l, "cam"))
	l.Sweep(now)
	assert.FileExists(t, filepath.Join(dir, "notes.txt"))
	for _, f := range []string{metaFile, limitsFile, stateFile} {
		assert.NoFileExists(t, filepath.Join(dir, f))
	}
	assert.Equal(t, 1, sink.count("holds other files"))
	assert.NotContains(t, sink.all(), root)
	_, ok := l.Info(context.Background(), "cam")
	assert.False(t, ok)
	r, err := l.Recorder("cam") // a new recording of the name appends to the directory
	require.NoError(t, err)
	clk := newClock(now)
	feed(clk, r.Begin(twoSec, hour), newSrc(epoch(0, 0, now, vid(0), aud(1))), 1, 2*sec)
	in, ok := l.Info(context.Background(), "cam")
	require.True(t, ok)
	assert.Equal(t, uint64(1), in.Segments)
}

// limitsGate is the real file system on which creating limits.json's temp file waits while the gate is shut, so a
// writer stalls on a limits request and nothing else.
type limitsGate struct {
	fileOps
	gate *gateFS
}

func newLimitsGate() *limitsGate {
	g := &limitsGate{fileOps: osFiles, gate: newGate()}
	g.gate.shut()
	return g
}

func (g *limitsGate) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	if flag&os.O_CREATE != 0 && strings.HasPrefix(filepath.Base(name), limitsFile) {
		g.gate.wait()
	}
	return osFiles.OpenFile(name, flag, perm)
}

// stalledEmpty opens a library on a recording of "cam" aged out at now, whose writer stalls on a limits request.
func stalledEmpty(t *testing.T, opt Options) (*Library, *limitsGate, *recording, time.Time) {
	t.Helper()
	recordAll(t, opt.Dir, hour, "cam")
	lg := newLimitsGate()
	opt.files = lg
	l := openLib(t, opt)
	t.Cleanup(lg.gate.release) // before the library's Close: cleanups run last first
	now := t0.Add(3 * time.Hour)
	l.Sweep(now)
	old := libRec(t, l, "cam")
	waitOpen(t, old)
	l.Configure(map[string]Stream{"cam": {Limits: Limits{RetentionHours: 2}}}) // the writer stalls on limits.json
	return l, lg, old, now
}

// TestRemoveEmptyRetries: an empty recording whose writer does not stop in time keeps its entry and its directory;
// a Recorder then gets a new recording, which opens only once the old writer has ended.
func TestRemoveEmptyRetries(t *testing.T) {
	root := t.TempDir()
	sink := &logSink{}
	l, lg, old, now := stalledEmpty(t, Options{Dir: root, Logger: slog.New(sink)})
	l.closeWait = 50 * time.Millisecond
	l.Sweep(now)
	assert.Equal(t, 1, sink.count("tried again at the next sweep"))
	assert.DirExists(t, filepath.Join(root, "cam"))
	assert.Same(t, old, libRec(t, l, "cam"), "the entry is back")
	assert.True(t, old.stopped())

	r, err := l.Recorder("cam")
	require.NoError(t, err)
	rec := libRec(t, l, "cam")
	require.NotSame(t, old, rec)
	select {
	case <-rec.ready():
		t.Fatal("a second writer opened the directory while the first runs")
	case <-old.done:
		t.Fatal("the old writer ended while stalled")
	default:
	}
	lg.gate.release()
	waitOpen(t, rec)
	select {
	case <-old.done:
	default:
		t.Fatal("the new recording opened before the old writer ended")
	}
	clk := newClock(now)
	feed(clk, r.Begin(twoSec, hour), newSrc(epoch(0, 0, now, vid(0), aud(1))), 1, 2*sec)
	in, ok := l.Info(context.Background(), "cam")
	require.True(t, ok)
	assert.Equal(t, uint64(1), in.Segments)
}

// TestRemoveEmptyRetriedBySweep: the next sweep after a stalled removal removes the recording once its writer ended.
func TestRemoveEmptyRetriedBySweep(t *testing.T) {
	root := t.TempDir()
	l, lg, old, now := stalledEmpty(t, Options{Dir: root})
	l.closeWait = 50 * time.Millisecond
	l.Sweep(now)
	assert.DirExists(t, filepath.Join(root, "cam"))
	lg.gate.release()
	<-old.done
	l.Sweep(now)
	assert.NoDirExists(t, filepath.Join(root, "cam"))
	_, ok := l.Info(context.Background(), "cam")
	assert.False(t, ok)
}

// TestRunStopsDuringRemoval: Run returns when its context ends even while a removal waits for a stalled writer.
func TestRunStopsDuringRemoval(t *testing.T) {
	root := t.TempDir()
	clk := newClock(t0.Add(3 * time.Hour))
	l, _, old, _ := stalledEmpty(t, Options{Dir: root, Now: clk.Now, Tuning: Tuning{SweepEvery: 5 * time.Millisecond}})
	l.closeWait = time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		l.Run(ctx)
		close(done)
	}()
	require.Eventually(t, old.stopped, 10*time.Second, time.Millisecond, "a sweep began the removal")
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run waited for the stalled writer past its context")
	}
}

// TestSnapshot: Snapshot's info and timeline are read at one moment, so they agree while the writer records (the
// final review's Minor 9).
func TestSnapshot(t *testing.T) {
	clk := newClock(t0)
	l := openLib(t, Options{Dir: t.TempDir(), Now: clk.Now})
	_, _, ok := l.Snapshot(context.Background(), "cam", time.Time{}, time.Time{}, 0)
	assert.False(t, ok, "no recording")
	r, err := l.Recorder("cam")
	require.NoError(t, err)
	f := r.Begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for range 50 {
			g := s.next(2 * sec)
			f.Segment(g, s.ep)
		}
	}()
	for {
		in, tl, ok := l.Snapshot(context.Background(), "cam", time.Time{}, time.Time{}, 0)
		require.True(t, ok)
		assert.Equal(t, in.Newest, tl.Newest)
		assert.Equal(t, in.Oldest, tl.Oldest)
		select {
		case <-done:
			drain(t, r.rec)
			in, tl, _ = l.Snapshot(context.Background(), "cam", time.Time{}, time.Time{}, 0)
			assert.Equal(t, in.Newest, tl.Newest)
			assert.Positive(t, in.Segments)
			return
		default:
		}
	}
}
