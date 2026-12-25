package webhook

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
)

const waitFor = 10 * time.Second

// fakeAfter is Options.After driven by the test.
type fakeAfter struct {
	mu     sync.Mutex
	timers []*fakeTimer
	auto   bool
}

type fakeTimer struct {
	d     time.Duration
	ch    chan time.Time
	fired bool
}

func (f *fakeAfter) After(d time.Duration) <-chan time.Time {
	ch := make(chan time.Time, 1)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.auto {
		ch <- time.Time{}
		return ch
	}
	f.timers = append(f.timers, &fakeTimer{d: d, ch: ch})
	return ch
}

// count returns how many timers of d were asked for.
func (f *fakeAfter) count(d time.Duration) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, ft := range f.timers {
		if ft.d == d {
			n++
		}
	}
	return n
}

// durations returns every duration asked for, in order.
func (f *fakeAfter) durations() []time.Duration {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]time.Duration, len(f.timers))
	for i, ft := range f.timers {
		out[i] = ft.d
	}
	return out
}

// await waits until the n-th timer of d (from 1) was asked for and returns it.
func (f *fakeAfter) await(t *testing.T, d time.Duration, n int) *fakeTimer {
	t.Helper()
	var got *fakeTimer
	require.Eventually(t, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		k := 0
		for _, ft := range f.timers {
			if ft.d == d {
				k++
				if k == n {
					got = ft
					return true
				}
			}
		}
		return false
	}, waitFor, time.Millisecond, "timer %s #%d", d, n)
	return got
}

func (f *fakeAfter) fire(ft *fakeTimer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if !ft.fired {
		ft.fired = true
		ft.ch <- time.Time{}
	}
}

// release fires every timer, now and later.
func (f *fakeAfter) release() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auto = true
	for _, ft := range f.timers {
		if !ft.fired {
			ft.fired = true
			ft.ch <- time.Time{}
		}
	}
}

var testNow = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// newTestService returns a service on a fake After and runs it until the
// test ends.
func newTestService(t *testing.T, opt Options) (*Service, *fakeAfter) {
	t.Helper()
	fa := &fakeAfter{}
	if opt.After == nil {
		opt.After = fa.After
	}
	if opt.Now == nil {
		opt.Now = func() time.Time { return testNow }
	}
	if opt.Version == "" {
		opt.Version = "test"
	}
	s := New(opt)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		s.Run(ctx)
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		fa.release()
		<-done
	})
	return s, fa
}

// mkEvent returns an event and its body.
func mkEvent(t *testing.T, seq uint64, typ events.Type, stream string) (events.Event, []byte) {
	t.Helper()
	ev := events.Event{
		Version: events.Version, ID: "boot-" + itoa(seq), Seq: seq, Type: typ,
		Time: testNow, Stream: stream, Data: events.None{},
	}
	body, err := events.Encode(ev)
	require.NoError(t, err)
	return ev, body
}

func itoa(n uint64) string { return strconv.FormatUint(n, 10) }

// handleN hands n input.failed events for cam to s and returns their bodies.
func handleN(t *testing.T, s *Service, from, n int) [][]byte {
	t.Helper()
	out := make([][]byte, 0, n)
	for i := range n {
		ev, body := mkEvent(t, uint64(from+i), events.InputFailed.Type(), "cam")
		s.Handle(ev, body)
		out = append(out, body)
	}
	return out
}

// recvReq is one request a receiver got.
type recvReq struct {
	body   []byte
	header http.Header
}

// receiver is an httptest server that records what it gets.
type receiver struct {
	srv     *httptest.Server
	mu      sync.Mutex
	reqs    []recvReq
	status  atomic.Int32 // 0 means 200
	echo    bool         // the body echoes the request's headers
	hold    chan struct{}
	open    chan struct{} // closed by release: no request is held any more
	once    sync.Once
	entered chan struct{}
	conns   atomic.Int32
	active  atomic.Int32 // requests being held
}

// newReceiver starts a receiver; with hold, every request is held until
// the test ends.
func newReceiver(t *testing.T, hold bool) *receiver {
	t.Helper()
	r := &receiver{entered: make(chan struct{}, 1000), open: make(chan struct{})}
	if hold {
		r.hold = make(chan struct{})
	}
	r.srv = httptest.NewUnstartedServer(http.HandlerFunc(r.serve))
	r.srv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			r.conns.Add(1)
		}
	}
	r.srv.Start()
	t.Cleanup(r.srv.Close)
	if hold {
		t.Cleanup(func() { close(r.hold) })
	}
	return r
}

func (r *receiver) serve(w http.ResponseWriter, req *http.Request) {
	body, _ := io.ReadAll(req.Body)
	r.mu.Lock()
	r.reqs = append(r.reqs, recvReq{body: body, header: req.Header.Clone()})
	r.mu.Unlock()
	if r.hold != nil {
		r.active.Add(1) // before the signal: a test that saw entered sees it held
	}
	r.entered <- struct{}{}
	if r.hold != nil {
		// Held whatever the client does: only the test ends it.
		select {
		case <-r.hold:
		case <-r.open:
		}
		r.active.Add(-1)
	}
	code := int(r.status.Load())
	if code == 0 {
		code = http.StatusOK
	}
	if code >= 300 && code < 400 && w.Header().Get("Location") == "" {
		w.Header().Set("Location", "/elsewhere")
	}
	w.WriteHeader(code)
	if r.echo {
		_ = req.Header.Write(w)
	} else {
		_, _ = io.WriteString(w, "BODYTEXT from the receiver")
	}
}

// release lets every held request and every later one through.
func (r *receiver) release() { r.once.Do(func() { close(r.open) }) }

func (r *receiver) url() string { return r.srv.URL + "/hook" }

func (r *receiver) requests() []recvReq {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]recvReq(nil), r.reqs...)
}

func (r *receiver) count() int { return len(r.requests()) }

// events returns every event received, in order.
func (r *receiver) events(t *testing.T) [][]byte {
	t.Helper()
	reqs := r.requests()
	out := make([][]byte, 0, len(reqs))
	for _, rq := range reqs {
		out = append(out, r.eventsOf(t, rq)...)
	}
	return out
}

// eventsOf returns the events of one request.
func (r *receiver) eventsOf(t *testing.T, rq recvReq) [][]byte {
	t.Helper()
	var arr []json.RawMessage
	require.NoError(t, json.Unmarshal(rq.body, &arr), string(rq.body))
	out := make([][]byte, len(arr))
	for i, e := range arr {
		out[i] = []byte(e)
	}
	return out
}

// closedURL returns a URL on a port nothing listens on.
func closedURL(t *testing.T, path string) (string, string) {
	t.Helper()
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	addr := ln.Addr().String()
	require.NoError(t, ln.Close())
	return "http://" + addr + path, addr
}

// scrape returns s's samples.
func scrape(t *testing.T, s *Service) ([]metricstest.Sample, string) {
	t.Helper()
	var r metrics.Registry
	r.Register(s.Collect)
	rec := httptest.NewRecorder()
	r.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	samples, err := metricstest.Parse(strings.NewReader(rec.Body.String()))
	require.NoError(t, err, rec.Body.String())
	return samples, rec.Body.String()
}

// metric returns one series' value, or -1 when it is missing.
func metric(t *testing.T, s *Service, name string, labels ...string) float64 {
	t.Helper()
	samples, _ := scrape(t, s)
	v, ok := metricstest.Find(samples, name, labels...)
	if !ok {
		return -1
	}
	return v
}

// eventually waits until fn returns want.
func eventually(t *testing.T, want float64, fn func() float64, msg string) {
	t.Helper()
	require.Eventually(t, func() bool { return fn() == want }, waitFor, time.Millisecond, "%s: want %v, have %v", msg, want, fn())
}

// waitMetric waits until a series has the value want.
func waitMetric(t *testing.T, s *Service, want float64, name string, labels ...string) {
	t.Helper()
	eventually(t, want, func() float64 { return metric(t, s, name, labels...) }, name+" "+strings.Join(labels, ","))
}

// statusOf returns the status of the target name.
func statusOf(t *testing.T, s *Service, name string) Status {
	t.Helper()
	for _, st := range s.Status() {
		if st.Name == name {
			return st
		}
	}
	t.Fatalf("no status for %s", name)
	return Status{}
}

// entryOf returns the entry of name.
func entryOf(s *Service, name string) *entry {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[name]
}

// sign is R-W10's signature.
func sign(secret, ts string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// joined is the body of a batch.
func joined(batch [][]byte) []byte {
	return append(append([]byte("["), bytes.Join(batch, []byte(","))...), ']')
}

// seamSink is a test sink: it records each batch and blocks, ignoring
// ctx, while block is open.
type seamSink struct {
	max     int
	wait    time.Duration
	block   chan struct{} // nil: never blocks
	result  error
	mu      sync.Mutex
	got     [][]byte
	entered chan struct{}
	closed  chan struct{}
}

func newSeamSink(block chan struct{}) *seamSink {
	return &seamSink{max: 100, block: block, entered: make(chan struct{}, 1000), closed: make(chan struct{})}
}

func (k *seamSink) deliver(_ context.Context, batch [][]byte) error {
	k.mu.Lock()
	k.got = append(k.got, batch...)
	k.mu.Unlock()
	k.entered <- struct{}{}
	if k.block != nil {
		<-k.block
	}
	return k.result
}
func (k *seamSink) batchMax() int            { return k.max }
func (k *seamSink) batchWait() time.Duration { return k.wait }
func (k *seamSink) close()                   { close(k.closed) }

func (k *seamSink) received() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make([]string, len(k.got))
	for i, b := range k.got {
		out[i] = string(b)
	}
	return out
}

// waitEntered waits until a sink or a receiver signals.
func waitEntered(t *testing.T, ch chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(waitFor):
		t.Fatal("no delivery started")
	}
}
