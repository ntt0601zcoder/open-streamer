package stream

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp/rtmptest"
)

// recEvent is one event a busRec got, with its JSON.
type recEvent struct {
	ev   events.Event
	body string
}

// busRec is a running bus whose handler records every event.
type busRec struct {
	bus   *events.Bus
	marks atomic.Uint64

	mu  sync.Mutex
	got []recEvent
}

// recorder returns a running bus that records; it is stopped when the test
// ends.
func recorder(t testing.TB) *busRec {
	t.Helper()
	r := &busRec{}
	r.bus = events.New(events.Options{Handler: func(ev events.Event, body []byte) {
		r.mu.Lock()
		r.got = append(r.got, recEvent{ev: ev, body: string(body)})
		r.mu.Unlock()
	}})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.bus.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return r
}

// all returns what was recorded so far.
func (r *busRec) all() []recEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recEvent(nil), r.got...)
}

// of returns the recorded events of type typ and stream (any stream when
// stream is "").
func (r *busRec) of(typ events.Type, stream string) []events.Event {
	var out []events.Event
	for _, e := range r.all() {
		if e.ev.Type == typ && (stream == "" || e.ev.Stream == stream) {
			out = append(out, e.ev)
		}
	}
	return out
}

// wait polls until n events of typ and stream were recorded, and returns
// them all.
func (r *busRec) wait(t testing.TB, typ events.Type, stream string, n int) []events.Event {
	t.Helper()
	require.Eventually(t, func() bool { return len(r.of(typ, stream)) >= n }, waitFor, time.Millisecond,
		"%d %s events of %q, want %d", len(r.of(typ, stream)), typ, stream, n)
	return r.of(typ, stream)
}

// sync publishes a marker and waits for it: whatever was published before
// it has been recorded.
func (r *busRec) sync(t testing.TB) {
	t.Helper()
	name := "mark-" + strconv.FormatUint(r.marks.Add(1), 10)
	events.WebhookTest.Publish(r.bus, "", events.Test{Target: name})
	require.Eventually(t, func() bool {
		for _, e := range r.all() {
			if d, ok := e.ev.Data.(events.Test); ok && d.Target == name {
				return true
			}
		}
		return false
	}, waitFor, time.Millisecond, "the marker was not recorded")
}

// lifecycle returns the stream.* events of stream, as type and applied.
func (r *busRec) lifecycle(stream string) []string {
	var out []string
	for _, e := range r.all() {
		if e.ev.Stream != stream || !strings.HasPrefix(string(e.ev.Type), "stream.") {
			continue
		}
		s := string(e.ev.Type)
		switch d := e.ev.Data.(type) {
		case events.Updated:
			s += ":" + d.Applied
		case events.Created:
			s += ":" + strconv.FormatBool(d.Disabled)
		}
		out = append(out, s)
	}
	return out
}

// gated is a script whose inputs fail by URL: an Open, and every Read of
// an open reader, fail with the error set for its URL.
type gated struct {
	sc   *script
	mu   sync.Mutex
	down map[string]error
}

func newGated(sc *script) *gated { return &gated{sc: sc, down: map[string]error{}} }

func (g *gated) set(url string, err error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.down[url] = err
}

func (g *gated) err(url string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.down[url]
}

func (g *gated) Open(ctx context.Context, url string) (ingest.Reader, error) {
	if err := g.err(url); err != nil {
		return nil, err
	}
	rd, err := g.sc.Open(ctx, url)
	if err != nil {
		return nil, err
	}
	return &gatedReader{Reader: rd, g: g, url: url}, nil
}

type gatedReader struct {
	ingest.Reader
	g   *gated
	url string
}

func (r *gatedReader) Read() (ingest.Frame, error) {
	if err := r.g.err(r.url); err != nil {
		return ingest.Frame{}, err
	}
	return r.Reader.Read()
}

// closedPort returns a TCP port on 127.0.0.1 that nothing listens on.
func closedPort(t testing.TB) int {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := ln.Addr().(*net.TCPAddr).Port
	require.NoError(t, ln.Close())
	return port
}

// The manager publishes one event per step of an edit, before the cancels
// and the starts, so its events precede those of the supervisors.
func TestManagerEventsOrder(t *testing.T) {
	t.Run("replace", func(t *testing.T) {
		rec := recorder(t)
		r := newMrig(t, func(e *Env) { e.Events = rec.bus })
		a := named("a")
		r.replace(a)
		rec.wait(t, events.StreamStarted.Type(), "a", 1)
		a.Outputs.RTSP = false
		assert.Equal(t, outcomes("a", "outputs"), r.replace(a))
		a = withInputs(a, "http://source.test/a2.ts")
		assert.Equal(t, outcomes("a", "live"), r.replace(a))
		a.Layout = []string{"video"}
		assert.Equal(t, outcomes("a", "rebuild"), r.replace(a))
		a.Disabled = true
		assert.Equal(t, outcomes("a", "stopped"), r.replace(a))
		rec.wait(t, events.StreamStopped.Type(), "a", 1)
		a.Outputs.RTSP = true
		assert.Equal(t, outcomes("a", "stopped"), r.replace(a))
		a.Disabled = false
		assert.Equal(t, outcomes("a", "started"), r.replace(a))
		rec.wait(t, events.StreamStarted.Type(), "a", 2)
		assert.Equal(t, outcomes("a", "unchanged"), r.replace(a))
		assert.Equal(t, outcomes("a", "deleted"), r.replace())
		rec.wait(t, events.StreamStopped.Type(), "a", 2)
		rec.sync(t)
		assert.Equal(t, []string{
			"stream.created:false", "stream.started",
			"stream.updated:outputs", "stream.updated:live", "stream.updated:rebuild",
			"stream.updated:stopped", "stream.stopped",
			"stream.updated:stopped", // the disabled stream's edit: no supervisor stops
			"stream.updated:started", "stream.started",
			// the unchanged edit: nothing
			"stream.deleted", "stream.stopped",
		}, rec.lifecycle("a"))
		assert.Empty(t, rec.of(events.StreamFailed.Type(), ""))
	})
	t.Run("created disabled", func(t *testing.T) {
		rec := recorder(t)
		r := newMrig(t, func(e *Env) { e.Events = rec.bus })
		d := named("d")
		d.Disabled = true
		r.replace(d)
		r.replace()
		rec.sync(t)
		assert.Equal(t, []string{"stream.created:true", "stream.deleted"}, rec.lifecycle("d"))
	})
	t.Run("load", func(t *testing.T) {
		rec := recorder(t)
		r := newMrig(t, func(e *Env) { e.Events = rec.bus })
		_, err := r.m.Load([]spec.Stream{named("a"), named("b")})
		require.NoError(t, err)
		rec.wait(t, events.StreamStarted.Type(), "a", 1)
		rec.wait(t, events.StreamStarted.Type(), "b", 1)
		rec.sync(t)
		assert.Empty(t, rec.of(events.StreamCreated.Type(), ""), "Load creates nothing")
		assert.Equal(t, []string{"stream.started"}, rec.lifecycle("a"))
		assert.Equal(t, []string{"stream.started"}, rec.lifecycle("b"))
	})
}

// The supervisor publishes its inputs' activations, switches and failures,
// and the failures that end a generation.
func TestSupervisorEvents(t *testing.T) {
	t.Run("inputs and a failed generation", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		g := newGated(r.sc)
		r.env.Open, r.env.Events = g.Open, rec.bus
		in0, in1 := "http://source.test/a.ts", "http://source.test/b.ts"
		// Every input opens at once at start-up, and the first frame wins:
		// input 1 is down until input 0 is active.
		g.set(in1, errors.New("not yet"))
		s := r.start(withInputs(camSpec(), in0, in1))
		active := rec.wait(t, events.InputActive.Type(), "cam", 1)
		assert.Equal(t, events.Input{Input: 0, URL: events.RedactURL(in0)}, active[0].Data)
		assert.Equal(t, []string{"stream.started"}, rec.lifecycle("cam"))
		g.set(in1, nil)

		failedOf := func(in int, active bool) []events.InputFailure {
			var out []events.InputFailure
			for _, e := range rec.of(events.InputFailed.Type(), "cam") {
				if d := e.Data.(events.InputFailure); d.Input == in && d.Active == active {
					out = append(out, d)
				}
			}
			return out
		}
		g.set(in0, errors.New("connection reset"))
		require.Eventually(t, func() bool { return len(failedOf(0, true)) > 0 }, waitFor, time.Millisecond, "the active input's failure")
		f := failedOf(0, true)[0]
		assert.Equal(t, events.RedactURL(in0), f.URL)
		assert.Contains(t, f.Error.String(), "connection reset")
		sw := rec.wait(t, events.InputSwitched.Type(), "cam", 1)
		assert.Equal(t, events.Switch{From: 0, To: 1, URL: events.RedactURL(in1), Reason: "failover"}, sw[0].Data)
		// A probe of input 0, while input 1 is active, fails at its open.
		require.Eventually(t, func() bool { return len(failedOf(0, false)) > 0 }, waitFor, time.Millisecond, "no failed probe")

		// The generation fails; an input error recorded after it, while the
		// teardown waits for a reader's Close, does not replace its message.
		gate := make(chan struct{})
		r.sc.set(func(s *script) { s.closeGate = gate })
		failGen(t, s, "pipeline")
		require.Eventually(t, func() bool { return currentGen(s) == nil }, waitFor, time.Millisecond, "the teardown did not start")
		assert.Equal(t, "pipeline: boom", s.Status().LastError)
		s.fail("input 1: ", errors.New("late"))
		close(gate)
		failed := rec.wait(t, events.StreamFailed.Type(), "cam", 1)
		assert.Equal(t, events.StreamFailure{Error: events.ErrorText("pipeline: boom"), Restarts: 1, RetryInMS: 1000}, failed[0].Data)
		assert.Equal(t, time.Second, r.after.next(t).d)

		r.stop()
		rec.wait(t, events.StreamStopped.Type(), "cam", 1)
		assert.Equal(t, []string{"stream.started", "stream.failed", "stream.stopped"}, rec.lifecycle("cam"))
	})
	t.Run("a failed build", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		r.env.Events = rec.bus
		fakeChild(t, &r.env)
		r.env.AssetsDir = writeAsset(t, "logo.png")
		sp := ladderSpec("720")
		sp.Transcode.Watermark = &spec.Watermark{Image: "logo.png"}
		s := r.start(sp)
		waitRunning(t, s)
		require.NoError(t, os.Remove(filepath.Join(r.env.AssetsDir, "logo.png")))
		failGen(t, s, "transcoder")
		assert.Equal(t, time.Second, r.after.fire(t))
		failed := rec.wait(t, events.StreamFailed.Type(), "cam", 2)
		assert.Equal(t, events.StreamFailure{Error: events.ErrorText("transcoder: boom"), Restarts: 1, RetryInMS: 1000}, failed[0].Data)
		d := failed[1].Data.(events.StreamFailure)
		assert.Regexp(t, `^build: .*logo\.png`, d.Error.String())
		assert.Equal(t, uint64(2), d.Restarts)
		assert.Equal(t, int64(2000), d.RetryInMS)
	})
	t.Run("cancelled while it waits for its predecessor", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		r.env.Events = rec.bus
		after := make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		s := NewSupervisor(camSpec(), r.env, after)
		go s.Run(ctx)
		cancel()
		close(after)
		select {
		case <-s.Done():
		case <-time.After(waitFor):
			require.FailNow(t, "the supervisor did not stop")
		}
		rec.sync(t)
		assert.Empty(t, rec.lifecycle("cam"))
	})
}

// An input that ends with io.EOF and is reopened says input.active once;
// a real failure and its reopen say both again.
func TestLoopingInputOnce(t *testing.T) {
	rec := recorder(t)
	r := newRig(t)
	r.env.Events = rec.bus
	r.sc.set(func(s *script) { s.eofAfter = 50 })
	s := r.start(camSpec())
	require.Eventually(t, func() bool { return s.eofs.Load() >= 3 }, waitFor, time.Millisecond)
	r.sc.set(func(s *script) { s.eofAfter = 0 })
	rec.sync(t)
	assert.Len(t, rec.of(events.InputActive.Type(), "cam"), 1)
	assert.Empty(t, rec.of(events.InputFailed.Type(), "cam"))
	assert.Empty(t, rec.of(events.InputSwitched.Type(), "cam"))

	gone := errors.New("connection reset")
	r.sc.set(func(s *script) { s.readErr, s.openErr = gone, gone })
	rec.wait(t, events.InputFailed.Type(), "cam", 1)
	r.sc.set(func(s *script) { s.readErr, s.openErr = nil, nil })
	active := rec.wait(t, events.InputActive.Type(), "cam", 2)
	assert.Equal(t, events.Input{Input: 0, URL: events.RedactURL("http://source.test/cam.ts")}, active[1].Data)
}

// A live edit that removes the active input: the next activation is a
// switch from -1.
func TestSwitchAfterEdit(t *testing.T) {
	rec := recorder(t)
	r := newRig(t)
	r.env.Events = rec.bus
	sp := withInputs(camSpec(), "http://source.test/a.ts")
	s := r.start(sp)
	rec.wait(t, events.InputActive.Type(), "cam", 1)
	next := withInputs(sp, "http://source.test/b.ts")
	require.Equal(t, spec.ChangeLive, answer(t, s.Submit(next)))
	sw := rec.wait(t, events.InputSwitched.Type(), "cam", 1)
	assert.Equal(t, events.Switch{From: -1, To: 0, URL: events.RedactURL("http://source.test/b.ts"), Reason: "edit"}, sw[0].Data)
}

// The children's starts and exits, by child.
func TestTranscoderEvents(t *testing.T) {
	t.Run("transcoder", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		r.env.Events = rec.bus
		fakeChild(t, &r.env)
		r.start(ladderSpec("720"))
		started := rec.wait(t, events.TranscoderStarted.Type(), "cam", 1)
		first := started[0].Data.(events.Child)
		assert.Equal(t, "transcoder", first.Child)
		assert.Positive(t, first.PID)
		assert.Equal(t, uint64(1), first.Spawns)

		p, err := os.FindProcess(first.PID)
		require.NoError(t, err)
		require.NoError(t, p.Kill())
		exited := rec.wait(t, events.TranscoderExited.Type(), "cam", 1)
		x := exited[0].Data.(events.ChildExit)
		assert.Equal(t, "transcoder", x.Child)
		assert.Equal(t, first.PID, x.PID)
		assert.NotEmpty(t, x.Error.String())
		started = rec.wait(t, events.TranscoderStarted.Type(), "cam", 2)
		assert.Equal(t, uint64(2), started[1].Data.(events.Child).Spawns)

		r.stop()
		rec.wait(t, events.StreamStopped.Type(), "cam", 1)
		rec.sync(t)
		assert.Len(t, rec.of(events.TranscoderExited.Type(), "cam"), 1, "the teardown's kill is not an exit")
	})
	t.Run("a child that fails to start", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		r.env.Events = rec.bus
		r.env.Transcoder = filepath.Join(t.TempDir(), "no-such-ostranscoder")
		r.start(ladderSpec("720"))
		exited := rec.wait(t, events.TranscoderExited.Type(), "cam", 1)
		x := exited[0].Data.(events.ChildExit)
		assert.Equal(t, "transcoder", x.Child)
		assert.Zero(t, x.PID)
		// The spawn error names the binary by its key, never by its path.
		assert.Contains(t, x.Error.String(), "fork/exec "+binaryKey+":")
		assert.NotContains(t, x.Error.String(), "no-such-ostranscoder")
		assert.Empty(t, rec.of(events.TranscoderStarted.Type(), "cam"))
	})
	t.Run("thumbnailer", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		r.env.Events = rec.bus
		fakeChild(t, &r.env)
		sp := camSpec()
		sp.Thumbnail = &spec.Thumbnail{IntervalSec: 1}
		r.start(sp)
		started := rec.wait(t, events.TranscoderStarted.Type(), "cam", 1)
		c := started[0].Data.(events.Child)
		assert.Equal(t, "thumbnailer", c.Child)
		assert.Positive(t, c.PID)
		assert.Equal(t, uint64(1), c.Spawns)
	})
}

// A push's connections and failures, under its ID and redacted target.
func TestPushEvents(t *testing.T) {
	rec := recorder(t)
	r := newRig(t)
	r.env.Events = rec.bus
	refuse := rtmptest.NewPublishServer(t, rtmptest.PublishServerOptions{Reject: true})
	accept := rtmptest.NewPublishServer(t, rtmptest.PublishServerOptions{})
	bad, good := refuse.URL("live/"+vKey+"a"), accept.URL("live/"+vKey+"b")
	sp := camSpec()
	sp.Outputs.Push = []spec.Push{{URL: bad}}
	s := r.start(sp)
	failed := rec.wait(t, events.PushFailed.Type(), "cam", 1)
	f := failed[0].Data.(events.PushFailure)
	assert.Equal(t, pushID("cam", bad), f.Push)
	assert.Equal(t, events.RedactURL(bad), f.Target)
	assert.NotContains(t, f.Target.String(), vKey)
	assert.NotEmpty(t, f.Error.String())
	assert.NotContains(t, f.Error.String(), vKey)

	// A push added by an output edit is started by reattach.
	next := sp.Clone()
	next.Outputs.Push = []spec.Push{{URL: bad}, {URL: good}}
	require.Equal(t, spec.ChangeOutputs, answer(t, s.Submit(next)))
	connected := rec.wait(t, events.PushConnected.Type(), "cam", 1)
	assert.Equal(t, events.Push{Push: pushID("cam", good), Target: events.RedactURL(good)}, connected[0].Data)
	for _, e := range rec.all() {
		assert.NotContains(t, e.body, vKey)
	}
}

// No event holds an input's password, a header's value or a push's key.
func TestEventsCarryNoSecret(t *testing.T) {
	const inSecret, hdSecret, pushSecret = "INSECRET", "HDSECRET", "PUSHKEYSECRET"
	ts, err := os.ReadFile("../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path != "/ok.ts" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "video/mp2t")
		_, _ = w.Write(ts)
	}))
	t.Cleanup(srv.Close)

	rec := recorder(t)
	r := newRig(t)
	r.env.Open, r.env.Events = nil, rec.bus // the real readers
	sp := camSpec()
	sp.Inputs = []spec.Input{
		{URL: fmt.Sprintf("rtsp://u:%s@127.0.0.1:%d/s", inSecret, closedPort(t))},
		{URL: srv.URL + "/auth.ts", Headers: map[string]string{"Authorization": "Bearer " + hdSecret}},
		{URL: srv.URL + "/ok.ts"},
	}
	sp.Outputs.Push = []spec.Push{{URL: fmt.Sprintf("rtmp://127.0.0.1:%d/live/%s", closedPort(t), pushSecret)}}
	r.start(sp)
	rec.wait(t, events.InputActive.Type(), "cam", 1)
	rec.wait(t, events.PushFailed.Type(), "cam", 1)
	for _, in := range []int{0, 1} {
		require.Eventually(t, func() bool {
			for _, e := range rec.of(events.InputFailed.Type(), "cam") {
				if e.Data.(events.InputFailure).Input == in {
					return true
				}
			}
			return false
		}, waitFor, time.Millisecond, "input %d did not fail", in)
	}

	// A transcoder that fails to start, and a generation that fails with
	// the binary's path in its error: neither event holds the host path.
	r2 := newRig(t)
	r2.env.Events = rec.bus
	hostDir := filepath.Join(t.TempDir(), "HOSTPATHSECRET")
	r2.env.Transcoder = filepath.Join(hostDir, "ostranscoder")
	s2 := r2.start(ladderSpec("720"))
	rec.wait(t, events.TranscoderExited.Type(), "cam", 1)
	waitGen(t, s2, 1)
	g2 := currentGen(s2)
	require.NotNil(t, g2)
	g2.run("transcoder", func(context.Context) error {
		return fmt.Errorf("transcode: spawn: fork/exec %s: permission denied", r2.env.Transcoder)
	})
	rec.wait(t, events.StreamFailed.Type(), "cam", 1)

	for _, e := range rec.all() {
		for _, secret := range []string{inSecret, hdSecret, pushSecret, hostDir} {
			assert.NotContains(t, e.body, secret)
		}
	}
}

// asStatus asserts that an event's error text is the status's text for
// the same failure, its prefix cut, or the same text with the binary's
// path bin hidden (binaryKey): an event is never less redacted than the
// status.
func asStatus(t testing.TB, event events.Error, status, prefix, bin string) {
	t.Helper()
	require.True(t, strings.HasPrefix(status, prefix), "status %q, prefix %q", status, prefix)
	want := strings.TrimPrefix(status, prefix)
	if bin != "" {
		want = strings.ReplaceAll(want, bin, binaryKey)
		assert.NotContains(t, event.String(), bin)
	}
	assert.Equal(t, want, event.String())
}

// Each event that carries an error carries the status's text for the same
// failure (R-W6), or that text with the transcoder's path hidden: an input,
// a push, a transcoder that fails to start and a failed generation.
func TestEventErrorsAsStatus(t *testing.T) {
	t.Run("input", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		g := newGated(r.sc)
		r.env.Open, r.env.Events = g.Open, rec.bus
		in := "http://u:INPW@source.test/a.ts"
		g.set(in, errors.New("connection refused by http://u:INPW@source.test/a.ts"))
		s := r.start(withInputs(camSpec(), in))
		failed := rec.wait(t, events.InputFailed.Type(), "cam", 1)
		asStatus(t, failed[0].Data.(events.InputFailure).Error, s.Status().LastError, "input 0: ", "")
		for _, e := range rec.all() {
			assert.NotContains(t, e.body, "INPW")
		}
	})
	t.Run("push", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		r.env.Events = rec.bus
		sink := rtmptest.NewPublishServer(t, rtmptest.PublishServerOptions{Reject: true})
		sp := camSpec()
		sp.Outputs.Push = []spec.Push{{URL: sink.URL("live/k")}}
		s := r.start(sp)
		failed := rec.wait(t, events.PushFailed.Type(), "cam", 1)
		asStatus(t, failed[0].Data.(events.PushFailure).Error, pushStats(t, s, sink.URL("live/k")).LastError, "", "")
	})
	t.Run("a transcoder that fails to start", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		r.env.Events = rec.bus
		r.env.Transcoder = filepath.Join(t.TempDir(), "no-such-ostranscoder")
		s := r.start(ladderSpec("720"))
		exited := rec.wait(t, events.TranscoderExited.Type(), "cam", 1)
		asStatus(t, exited[0].Data.(events.ChildExit).Error, s.Status().LastError, "transcoder: ", r.env.Transcoder)
	})
	t.Run("a failed generation", func(t *testing.T) {
		rec := recorder(t)
		r := newRig(t)
		r.env.Events = rec.bus
		fakeChild(t, &r.env)
		s := r.start(ladderSpec("720"))
		waitRunning(t, s)
		g := currentGen(s)
		require.NotNil(t, g)
		g.run("transcoder", func(context.Context) error {
			return fmt.Errorf("transcode: spawn: fork/exec %s: permission denied", r.env.Transcoder)
		})
		failed := rec.wait(t, events.StreamFailed.Type(), "cam", 1)
		asStatus(t, failed[0].Data.(events.StreamFailure).Error, s.Status().LastError, "", r.env.Transcoder)
	})
}

// With Env.Events nil the same scenarios run and publish nothing.
func TestNilEvents(t *testing.T) {
	t.Run("manager", func(t *testing.T) {
		r := newMrig(t)
		a := named("a")
		r.replace(a)
		r.waitRunning("a")
		a.Outputs.RTSP = false
		r.replace(a)
		a = withInputs(a, "http://source.test/a2.ts")
		r.replace(a)
		a.Disabled = true
		r.replace(a)
		a.Disabled = false
		r.replace(a)
		r.waitRunning("a")
		r.replace()
	})
	t.Run("supervisor", func(t *testing.T) {
		r := newRig(t)
		g := newGated(r.sc)
		r.env.Open = g.Open
		fakeChild(t, &r.env)
		sink := rtmptest.NewPublishServer(t, rtmptest.PublishServerOptions{Reject: true})
		sp := withInputs(ladderSpec("720"), "http://source.test/a.ts", "http://source.test/b.ts")
		sp.Outputs.Push = []spec.Push{{URL: sink.URL("live/k")}}
		s := r.start(sp)
		waitRunning(t, s)
		g.set("http://source.test/a.ts", errors.New("connection reset"))
		require.Eventually(t, func() bool { return s.Status().ActiveInput == 1 }, waitFor, time.Millisecond)
		require.Eventually(t, func() bool { return pushStats(t, s, sink.URL("live/k")).Failures > 0 }, waitFor, time.Millisecond)
		failGen(t, s, "pipeline")
		assert.Equal(t, time.Second, r.after.fire(t))
		waitGen(t, s, 2)
	})
}

// binaryForms: a path as given and absolute, longest first; a bare name
// only as exec resolves it through PATH; nothing for none.
func TestBinaryForms(t *testing.T) {
	assert.Nil(t, binaryForms(""))
	rel := filepath.Join("bin", "ostranscoder")
	abs, err := filepath.Abs(rel)
	require.NoError(t, err)
	assert.Equal(t, []string{abs, rel}, binaryForms(rel))
	assert.Equal(t, []string{abs}, binaryForms(abs))

	exe, err := os.Executable()
	require.NoError(t, err)
	t.Setenv("PATH", filepath.Dir(exe))
	assert.Equal(t, []string{exe}, binaryForms(filepath.Base(exe)))
	assert.Empty(t, binaryForms("no-such-ostranscoder"))
}
