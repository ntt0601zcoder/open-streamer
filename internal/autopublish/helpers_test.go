package autopublish

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// t0 is the fake clock's start.
var t0 = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

const waitFor = 10 * time.Second

var secret = []byte("0123456789abcdef0123456789abcdef")

// clock is a fake clock.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakePub is a publish.Publisher with no transport.
type fakePub struct {
	proto  string
	done   chan struct{}
	once   sync.Once
	closes atomic.Int32
}

func newPub(proto string) *fakePub { return &fakePub{proto: proto, done: make(chan struct{})} }

func (p *fakePub) Protocol() string { return p.proto }

func (p *fakePub) Next(ctx context.Context) (publish.Unit, error) {
	select {
	case <-p.done:
		return publish.Unit{}, publish.ErrClosed
	case <-ctx.Done():
		return publish.Unit{}, ctx.Err()
	}
}

func (p *fakePub) Close() error {
	p.closes.Add(1)
	p.once.Do(func() { close(p.done) })
	return nil
}

func (p *fakePub) Done() <-chan struct{}       { return p.done }
func (p *fakePub) LastUnit() time.Time         { return time.Time{} }
func (p *fakePub) Counters() map[string]uint64 { return map[string]uint64{} }
func (p *fakePub) closed() bool                { return isDone(p.done) }
func isDone(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

// startCall is one StartRuntime call.
type startCall struct{ name, template string }

// stopCall is one StopRuntime call that stopped a stream.
type stopCall struct{ name, reason string }

// fakeStreams is the manager: configured streams, runtime streams and
// templates.
type fakeStreams struct {
	mu         sync.Mutex
	configured map[string]spec.Stream
	runtime    map[string]stream.RuntimeInfo
	tmpls      map[string]spec.Template
	seq        uint64
	starts     []startCall
	stops      []stopCall
	startErr   error
	entered    chan string   // StartRuntime sends its name first, when set
	block      chan struct{} // StartRuntime then waits for it, when set
	onEnd      func(name, template, reason string, seq uint64)
	// afterRuntime, when set, runs once Runtime built its list, outside
	// the lock: the set changes between the list and what follows.
	afterRuntime func()
	// afterIsRuntime, when set, runs once after an IsRuntime that found a
	// runtime stream, outside the lock, and is cleared.
	afterIsRuntime func()
	// beforeStop, when set, runs in StopRuntime before it stops name,
	// outside the lock.
	beforeStop func(name string)
}

func publishInputs() []spec.Input { return []spec.Input{{URL: spec.PublishURL}} }

// newStreams returns R-TP8's fixture: templates cams (prefix cams, open,
// cap 50) and hd (prefix x/hd, publish_auth); configured cams-cam9
// (template cams, publish:// inherited), cam8 (no publish://), cam7
// (publish://, no template) and cam6 (disabled, publish://).
func newStreams() *fakeStreams {
	return &fakeStreams{
		configured: map[string]spec.Stream{
			"cams-cam9": {Name: "cams-cam9", Template: "cams"},
			"cam8":      {Name: "cam8", Inputs: []spec.Input{{URL: "rtmp://192.0.2.1/live/x"}}},
			"cam7":      {Name: "cam7", Inputs: publishInputs()},
			"cam6":      {Name: "cam6", Disabled: true, Inputs: publishInputs()},
		},
		runtime: map[string]stream.RuntimeInfo{},
		tmpls: map[string]spec.Template{
			"cams": {Name: "cams", Prefixes: []string{"cams"}, MaxStreams: 50, Inputs: publishInputs()},
			"hd":   {Name: "hd", Prefixes: []string{"x/hd"}, PublishAuth: true, Inputs: publishInputs()},
		},
	}
}

func (f *fakeStreams) tmplOf(name string) *spec.Template {
	if t, ok := f.tmpls[name]; ok {
		return &t
	}
	return nil
}

func (f *fakeStreams) Resolved(name string) (spec.Stream, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if raw, ok := f.configured[name]; ok {
		return spec.Resolve(raw, f.tmplOf(raw.Template)), true
	}
	if ri, ok := f.runtime[name]; ok {
		return spec.Resolve(spec.Stream{Name: name, Template: ri.Template}, f.tmplOf(ri.Template)), true
	}
	return spec.Stream{}, false
}

func (f *fakeStreams) Get(name string) (spec.Stream, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, ok := f.configured[name]
	return raw, ok
}

func (f *fakeStreams) IsRuntime(name string) bool {
	f.mu.Lock()
	_, ok := f.runtime[name]
	after := f.afterIsRuntime
	if ok {
		f.afterIsRuntime = nil
	}
	f.mu.Unlock()
	if ok && after != nil {
		after()
	}
	return ok
}

func (f *fakeStreams) Runtime() []stream.RuntimeInfo {
	f.mu.Lock()
	out := make([]stream.RuntimeInfo, 0, len(f.runtime))
	for _, ri := range f.runtime {
		out = append(out, ri)
	}
	after := f.afterRuntime
	f.mu.Unlock()
	if after != nil {
		after()
	}
	return out
}

func (f *fakeStreams) Templates() map[string]spec.Template {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]spec.Template, len(f.tmpls))
	for k, v := range f.tmpls {
		out[k] = v
	}
	return out
}

func (f *fakeStreams) setTemplate(t spec.Template) {
	f.mu.Lock()
	f.tmpls[t.Name] = t
	f.mu.Unlock()
}

func (f *fakeStreams) StartRuntime(name, template string) error {
	f.mu.Lock()
	entered, block := f.entered, f.block
	f.mu.Unlock()
	if entered != nil {
		entered <- name
	}
	if block != nil {
		<-block
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, startCall{name, template})
	if f.startErr != nil {
		return f.startErr
	}
	_, c := f.configured[name]
	_, r := f.runtime[name]
	if c || r {
		return stream.ErrNameTaken
	}
	t, ok := f.tmpls[template]
	if !ok || !t.AcceptsPublish() {
		return stream.ErrNoTemplate
	}
	n := 0
	for _, ri := range f.runtime {
		if ri.Template == template {
			n++
		}
	}
	if t.MaxStreams > 0 && n >= t.MaxStreams {
		return stream.ErrRuntimeLimit
	}
	f.seq++
	f.runtime[name] = stream.RuntimeInfo{Name: name, Template: template, Since: time.Now(), Seq: f.seq}
	return nil
}

func (f *fakeStreams) StopRuntime(name, reason string) bool {
	f.mu.Lock()
	before := f.beforeStop
	f.mu.Unlock()
	if before != nil {
		before(name)
	}
	f.mu.Lock()
	ri, ok := f.runtime[name]
	if !ok {
		f.mu.Unlock()
		return false
	}
	delete(f.runtime, name)
	f.stops = append(f.stops, stopCall{name, reason})
	onEnd := f.onEnd
	f.mu.Unlock()
	if onEnd != nil {
		onEnd(name, ri.Template, reason, ri.Seq)
	}
	return true
}

func (f *fakeStreams) startCalls() []startCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]startCall(nil), f.starts...)
}

func (f *fakeStreams) stopCalls() []stopCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]stopCall(nil), f.stops...)
}

// eventLog keeps the events of a bus.
type eventLog struct {
	mu  sync.Mutex
	evs []events.Event
}

func (r *eventLog) handle(ev events.Event, _ []byte) {
	r.mu.Lock()
	r.evs = append(r.evs, ev)
	r.mu.Unlock()
}

func (r *eventLog) of(typ events.Type) []events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []events.Event
	for _, ev := range r.evs {
		if ev.Type == typ {
			out = append(out, ev)
		}
	}
	return out
}

// env is a service under test with its fakes.
type env struct {
	svc     *Service
	streams *fakeStreams
	sess    *sessions.Service
	reg     *publish.Registry
	clk     *clock
	rec     *eventLog
	started []string
	mu      sync.Mutex
	app     string
}

// newEnv returns a service over newStreams, a sessions service with the
// test secret, a private registry and a running bus, all on one fake
// clock at t0; the streams' runtime ends reach RuntimeEnded.
func newEnv(t *testing.T) *env {
	t.Helper()
	e := &env{streams: newStreams(), clk: &clock{t: t0}, rec: &eventLog{}, app: "live"}
	bus := events.New(events.Options{Queue: 1 << 12, Handler: e.rec.handle})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		bus.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	e.sess = sessions.New(sessions.Options{Now: e.clk.Now, Events: bus})
	e.sess.Configure(sessions.Settings{Secret: secret})
	e.reg = publish.NewRegistry(e.clk.Now)
	t.Cleanup(e.reg.Close)
	e.svc = New(Options{
		Streams: e.streams, Sessions: e.sess, Registry: e.reg, Now: e.clk.Now,
		Apps: func(sessions.Output) string {
			e.mu.Lock()
			defer e.mu.Unlock()
			return e.app
		},
		OnStart: func(name string) {
			e.mu.Lock()
			e.started = append(e.started, name)
			e.mu.Unlock()
		},
	})
	e.streams.onEnd = e.svc.RuntimeEnded
	return e
}

// tok is a publish token of stream with id, valid for an hour from t0.
func tok(t *testing.T, stream, id string) string {
	t.Helper()
	return tokAt(t, stream, id, t0.Add(time.Hour))
}

func tokAt(t *testing.T, stream, id string, exp time.Time) string {
	t.Helper()
	text, err := token.Sign(secret, token.Claims{Action: token.Publish, Stream: stream, Expires: exp, ID: id})
	require.NoError(t, err)
	return text
}

// req is a publish request of path on proto from 192.0.2.7:5000, with the
// token tk when not "".
func req(proto sessions.Output, path, tk string) Request {
	q := "a=1"
	if tk != "" {
		q += "&token=" + tk
	}
	return Request{Protocol: proto, Path: path, Query: sessions.QueryOf(q), Remote: netip.MustParseAddrPort("192.0.2.7:5000")}
}

// collect renders the series of every collector.
func collect(t *testing.T, cs ...func(*metrics.Writer)) []metricstest.Sample {
	t.Helper()
	var reg metrics.Registry
	for _, c := range cs {
		reg.Register(c)
	}
	rec := httptest.NewRecorder()
	reg.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err, rec.Body.String())
	return samples
}

// refused is openstreamer_publish_refused_total{protocol,reason}.
func (e *env) refused(t *testing.T, proto sessions.Output, reason string) float64 {
	t.Helper()
	v, ok := metricstest.Find(collect(t, e.sess.Collect), "openstreamer_publish_refused_total",
		"protocol", string(proto), "reason", reason)
	require.True(t, ok)
	return v
}

// refusedAll sums openstreamer_publish_refused_total.
func (e *env) refusedAll(t *testing.T) float64 {
	t.Helper()
	var n float64
	for _, s := range collect(t, e.sess.Collect) {
		if s.Name == "openstreamer_publish_refused_total" {
			n += s.Value
		}
	}
	return n
}

// publishes lists the live publish sessions.
func (e *env) publishes() []sessions.Record {
	recs, _ := e.sess.List(sessions.Filter{Direction: sessions.DirPublish})
	return recs
}

// waitPublishes waits until n publish sessions are live.
func (e *env) waitPublishes(t *testing.T, n int) {
	t.Helper()
	require.Eventually(t, func() bool { return len(e.publishes()) == n }, waitFor, time.Millisecond)
}
