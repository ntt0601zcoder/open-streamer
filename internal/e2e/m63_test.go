package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/config"
	"github.com/ntt0601zcoder/open-streamer/internal/events"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/webhook"
)

// The M6.3 scenarios prove R-W1's exit criterion against the whole server:
// every declared event is published at its point to an HTTP and a file
// target; a failover says input.switched; a stream added, edited and
// deleted says its events in order; a looping file says input.active
// once; a receiver that holds every request stops no API call, no
// playlist and no stop beyond its bound; and no secret leaves the server
// but in the config text an editor reads.
//
// They are the ordered subtests of one TestWebhooks, as `make test` shuffles
// the top-level tests and EveryKindPublished, the last, relies on what the
// others' receivers saw. Each subtest starts its own server.

const (
	// hookSecret and apiKey are the HMAC secret and the X-Api-Key value
	// of the HTTP subtest's target.
	hookSecret = "e2e-hmac-secret-0123456789"
	apiKey     = "e2e-api-key-0123"
	// The secrets of the NoLeak and WriteOnly config (leakConfig): every
	// one starts with "M63-", which the scans look for.
	leakPath  = "M63-PATH"
	leakToken = "M63-TK"
	leakHMAC  = "M63-HMAC-0123456789"
	leakHdr   = "M63-HDR"
	leakPW    = "M63-PW"
	leakInHdr = "M63-INHDR"
	leakKey   = "M63-PUSHKEY"
	leakDead  = "M63-DEAD"
	// leakHMAC2 is the secret WriteOnly retypes for its second receiver.
	leakHMAC2 = "M63-HMAC2-0123456789"
	// hookSwitch bounds the failover from a UDP feed that stops (R-W1).
	hookSwitch = 10 * time.Second
)

// hookReq is one request a receiver got.
type hookReq struct {
	header  http.Header
	body    []byte
	evs     []events.Event
	decoded bool // the body is a JSON array of events
	signed  bool // its signature verified against the receiver's secret
}

// hookAnswer is what a receiver answers to its nth request (from 1).
type hookAnswer func(n int, h http.Header) (code int, hdr http.Header, body []byte)

// hookRecv is an HTTP webhook target on 127.0.0.1:0 that records every
// request: its headers, its body and the events it decodes. With a secret
// it verifies each request's signature; it answers 204, or what its answer
// says; a holding receiver answers nothing until release.
type hookRecv struct {
	url      string // the server's origin
	hold     chan struct{}
	once     sync.Once
	held     atomic.Int32 // requests held now
	gone     atomic.Int32 // held requests whose sender went away (their context ended)
	answered atomic.Int32 // requests answered

	mu     sync.Mutex
	secret string
	holds  bool
	answer hookAnswer
	reqs   []hookReq
}

// hookReceiver starts a receiver, closed when the test ends; a held request
// is released first.
func hookReceiver(t *testing.T) *hookRecv {
	t.Helper()
	r := &hookRecv{hold: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(srv.Close)
	t.Cleanup(r.release) // runs first: Close waits for the held requests
	r.url = srv.URL
	return r
}

func (r *hookRecv) serve(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	var evs []events.Event
	if err == nil {
		err = json.Unmarshal(body, &evs)
	}
	r.mu.Lock()
	n := len(r.reqs) + 1
	q := hookReq{header: req.Header.Clone(), body: body, evs: evs, decoded: err == nil}
	q.signed = r.secret != "" && hookSigned(r.secret, req.Header, body)
	r.reqs = append(r.reqs, q)
	answer, holds := r.answer, r.holds
	r.mu.Unlock()
	if holds {
		// Not the request's context: a held request stays held whatever
		// the sender does.
		r.held.Add(1)
		select {
		case <-r.hold:
		case <-req.Context().Done():
			r.gone.Add(1)
			<-r.hold
		}
		r.held.Add(-1)
	}
	code, hdr, out := http.StatusNoContent, http.Header(nil), []byte(nil)
	switch {
	case err != nil:
		code = http.StatusBadRequest
	case answer != nil:
		code, hdr, out = answer(n, req.Header)
	}
	maps.Copy(w.Header(), hdr)
	w.WriteHeader(code)
	_, _ = w.Write(out)
	r.answered.Add(1)
}

// hookSigned reports whether the request's signature is the HMAC-SHA256 of
// timestamp.body under secret (R-W10).
func hookSigned(secret string, h http.Header, body []byte) bool {
	ts := h.Get("X-OpenStreamer-Timestamp")
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(ts))
	mac.Write([]byte{'.'})
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return ts != "" && hmac.Equal([]byte(want), []byte(h.Get("X-OpenStreamer-Signature")))
}

// signed makes the receiver verify every request against secret.
func (r *hookRecv) signed(secret string) *hookRecv {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.secret = secret
	return r
}

// holding makes the receiver hold every request until release.
func (r *hookRecv) holding() *hookRecv {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.holds = true
	return r
}

// answering makes the receiver answer as a says.
func (r *hookRecv) answering(a hookAnswer) *hookRecv {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = a
	return r
}

// redirecting makes the receiver answer every request with a 307 to to.
func (r *hookRecv) redirecting(to string) *hookRecv {
	return r.answering(func(int, http.Header) (int, http.Header, []byte) {
		return http.StatusTemporaryRedirect, http.Header{"Location": {to}}, nil
	})
}

// connected is the number of held requests whose sender still waits.
func (r *hookRecv) connected() int32 { return r.held.Load() - r.gone.Load() }

// release lets every held request go; it is idempotent.
func (r *hookRecv) release() { r.once.Do(func() { close(r.hold) }) }

// requests returns the requests so far, in arrival order.
func (r *hookRecv) requests() []hookReq {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.reqs)
}

// all returns every event so far, in arrival order.
func (r *hookRecv) all() []events.Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []events.Event
	for _, q := range r.reqs {
		out = append(out, q.evs...)
	}
	return out
}

// events returns the events of typ so far, in arrival order.
func (r *hookRecv) events(typ events.Type) []events.Event {
	return r.of(typ, "")
}

// of returns the events of typ (of stream, when not "") so far.
func (r *hookRecv) of(typ events.Type, name string) []events.Event {
	var out []events.Event
	for _, ev := range r.all() {
		if ev.Type == typ && (name == "" || ev.Stream == name) {
			out = append(out, ev)
		}
	}
	return out
}

// types returns the distinct types the receiver got, sorted.
func (r *hookRecv) types() []events.Type {
	var out []events.Type
	for _, ev := range r.all() {
		if !slices.Contains(out, ev.Type) {
			out = append(out, ev.Type)
		}
	}
	slices.Sort(out)
	return out
}

// wait waits until the receiver got n events of typ and returns them.
func (r *hookRecv) wait(t *testing.T, typ events.Type, n int) []events.Event {
	t.Helper()
	return r.waitFor(t, typ, "", n)
}

// waitFor is wait for the events of one stream ("" for any).
func (r *hookRecv) waitFor(t *testing.T, typ events.Type, name string, n int) []events.Event {
	t.Helper()
	var got []events.Event
	pollUntil(t, serverWait, func() bool {
		got = r.of(typ, name)
		return len(got) >= n
	}, "%d %s events of %q", n, typ, name)
	return got
}

// hookFields is every field of R-W5's data structs, as a receiver decodes
// an event's data.
type hookFields struct {
	Version string `json:"version"`
	Source  string `json:"source"`
	ETag    string `json:"etag"`
	Applied string `json:"applied"`
	Input   int    `json:"input"`
	URL     string `json:"url"`
	Error   string `json:"error"`
	Active  bool   `json:"active"`
	From    int    `json:"from"`
	To      int    `json:"to"`
	Push    string `json:"push"`
	Target  string `json:"target"`
}

// hookOf decodes an event's data.
func hookOf(t *testing.T, ev events.Event) hookFields {
	t.Helper()
	b, err := json.Marshal(ev.Data)
	require.NoError(t, err)
	var f hookFields
	require.NoError(t, json.Unmarshal(b, &f), "%s", b)
	return f
}

// hookFamily is the part of t before its dot.
func hookFamily(t events.Type) string {
	f, _, _ := strings.Cut(string(t), ".")
	return f
}

// hookHooks is a webhooks section; root "" leaves file_root out.
func hookHooks(root string, targets ...string) string {
	s := "\n# The webhooks.\nwebhooks:\n"
	if root != "" {
		s += "  file_root: " + strconv.Quote(root) + "\n"
	}
	return s + "  targets:\n" + strings.Join(targets, "")
}

// hookTarget is an http target entry that sends at once, with extra lines
// ("secret: …") added.
func hookTarget(name, url string, extra ...string) string {
	s := "    - name: " + name + "\n      url: " + strconv.Quote(url) + "\n      batch_wait_ms: 1\n"
	for _, e := range extra {
		s += "      " + e + "\n"
	}
	return s
}

// hookFile is the file target entry audit.
func hookFile(file string) string {
	return "    - name: audit\n      file: " + strconv.Quote(file) + "\n"
}

// hookServer starts a server from the scenarios' config with the streams
// section and the webhooks section given, at the debug level when debug.
func hookServer(t *testing.T, streams, hooks string, debug bool) *harness {
	t.Helper()
	text := serverConfig(streams, "") + hooks
	if debug {
		require.Contains(t, text, "log: {level: info,")
		text = strings.Replace(text, "log: {level: info,", "log: {level: debug,", 1)
	}
	path := filepath.Join(t.TempDir(), "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	return startServer(t, path)
}

// hookHLS is a stream of the source, served over HLS only.
func hookHLS(t *testing.T, name string) spec.Stream {
	t.Helper()
	return spec.Stream{Name: name, Inputs: []spec.Input{{URL: fixtureSource(t)}}, Outputs: &spec.Outputs{HLS: true}}
}

// hookCreate creates sp with a per-stream PUT.
func hookCreate(t *testing.T, m *harness, sp spec.Stream) {
	t.Helper()
	code, applied := m.put(t, sp)
	require.Equal(t, http.StatusCreated, code, "PUT %s", sp.Name)
	require.Equal(t, "created", applied)
}

// closedPort is a loopback TCP port nothing listens on: one the system
// gave and that was closed.
func closedPort(t *testing.T) int {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	port := l.Addr().(*net.TCPAddr).Port
	require.NoError(t, l.Close())
	return port
}

// hookHooked returns GET /api/v1/webhooks as the helper's user.
func hookHooked(t *testing.T, m *harness) api.WebhooksStatus {
	t.Helper()
	code, body := m.get(t, "/api/v1/webhooks")
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var st api.WebhooksStatus
	require.NoError(t, json.Unmarshal(body, &st), "%s", e2eShow(body))
	return st
}

// fileEvents parses a file target's file: every line must be one
// event, and ok is false when one is not (or the file cannot be read).
// evs holds the events of the lines before the first that is not, so a
// cut last line, a write in progress, loses only itself.
func fileEvents(path string) (evs []events.Event, ok bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	sc := bufio.NewScanner(bytes.NewReader(b))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		dec := json.NewDecoder(bytes.NewReader(sc.Bytes()))
		dec.DisallowUnknownFields()
		var ev events.Event
		if dec.Decode(&ev) != nil || dec.More() || ev.ID == "" {
			return evs, false
		}
		evs = append(evs, ev)
	}
	return evs, sc.Err() == nil && bytes.HasSuffix(b, []byte("\n"))
}

// sameAsFile polls until the file target's file holds exactly the
// receiver's events, in order, and returns both as that poll read them: a
// later event may reach one before the other.
func sameAsFile(t *testing.T, file string, r *hookRecv) (fileEvs, got []events.Event) {
	t.Helper()
	pollUntil(t, serverWait, func() bool {
		var ok bool
		fileEvs, ok = fileEvents(file)
		got = r.all()
		return ok && slices.Equal(hookIDs(got), hookIDs(fileEvs))
	}, "every line of the file is one event, and the file and the receiver hold the same events")
	return fileEvs, got
}

// hookIDs are the events' ids, in order.
func hookIDs(evs []events.Event) []string {
	out := make([]string, 0, len(evs))
	for _, ev := range evs {
		out = append(out, ev.ID)
	}
	return out
}

// hookPlayer reads an HLS playlist every 100 ms until end, and records the
// last segment URI each time it changes and every answer that is no 200.
type hookPlayer struct {
	cancel context.CancelFunc
	done   chan struct{}

	mu   sync.Mutex
	uris []string
	bad  []string
}

func hookPlay(u string) *hookPlayer {
	ctx, cancel := context.WithCancel(context.Background())
	p := &hookPlayer{cancel: cancel, done: make(chan struct{})}
	go func() {
		defer close(p.done)
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for {
			p.read(ctx, u)
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return p
}

// read fetches the playlist once.
func (p *hookPlayer) read(ctx context.Context, u string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return
	}
	res, err := apiClient.Do(req)
	if ctx.Err() != nil {
		if err == nil {
			_ = res.Body.Close()
		}
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err != nil {
		p.bad = append(p.bad, err.Error())
		return
	}
	body, err := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK {
		p.bad = append(p.bad, res.Status)
		return
	}
	last := ""
	for line := range strings.SplitSeq(string(body), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			last = line
		}
	}
	if last != "" && (len(p.uris) == 0 || p.uris[len(p.uris)-1] != last) {
		p.uris = append(p.uris, last)
	}
}

// last is the last segment URI read, "" before the first.
func (p *hookPlayer) last() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.uris) == 0 {
		return ""
	}
	return p.uris[len(p.uris)-1]
}

// failures are the answers that were no 200.
func (p *hookPlayer) failures() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.bad)
}

// end stops the player and waits for it; it is idempotent.
func (p *hookPlayer) end() {
	p.cancel()
	<-p.done
}

// hookKinds is what TestWebhooks's subtests share: the receivers each subtest
// made, by subtest name, and which subtests ran and passed.
type hookKinds struct {
	mu   sync.Mutex
	recv map[string][]*hookRecv
	file map[string][]string      // file targets' files
	held map[string][]events.Type // the types those files held when the subtest ended
	ran  map[string]bool
	ok   map[string]bool
}

// receiver is hookReceiver, recorded under the subtest's name.
func (k *hookKinds) receiver(t *testing.T) *hookRecv {
	t.Helper()
	r := hookReceiver(t)
	k.mu.Lock()
	defer k.mu.Unlock()
	k.recv[t.Name()] = append(k.recv[t.Name()], r)
	return r
}

// audit returns the file of a file target in a new root, both recorded
// under the subtest's name, so EveryKindPublished checks its kinds too.
func (k *hookKinds) audit(t *testing.T) (root, file string) {
	t.Helper()
	root = t.TempDir()
	file = filepath.Join(root, "events", "audit.jsonl")
	k.mu.Lock()
	defer k.mu.Unlock()
	k.file[t.Name()] = append(k.file[t.Name()], file)
	return root, file
}

// fileTypes returns the types the file targets of subtest name hold now,
// sorted. run records them when the subtest ends, before its TempDir is
// removed.
func (k *hookKinds) fileTypes(name string) []events.Type {
	k.mu.Lock()
	files := slices.Clone(k.file[name])
	k.mu.Unlock()
	var out []events.Type
	for _, f := range files {
		evs, _ := fileEvents(f) // a cut last line keeps the events before it
		for _, ev := range evs {
			if !slices.Contains(out, ev.Type) {
				out = append(out, ev.Type)
			}
		}
	}
	slices.Sort(out)
	return out
}

// fileSeen returns the types the file targets of subtest name held when
// it ended, and whether it has any.
func (k *hookKinds) fileSeen(name string) ([]events.Type, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.held[name], len(k.file[name]) > 0
}

// run runs f as the subtest name of t, recording that it ran and whether
// it passed.
func (k *hookKinds) run(t *testing.T, name string, f func(*testing.T)) {
	t.Run(name, func(t *testing.T) {
		k.mu.Lock()
		k.ran[t.Name()] = true
		k.mu.Unlock()
		defer func() {
			// Before the subtest's cleanups remove its file targets.
			held := k.fileTypes(t.Name())
			k.mu.Lock()
			k.ok[t.Name()] = !t.Failed()
			k.held[t.Name()] = held
			k.mu.Unlock()
		}()
		f(t)
	})
}

// seen returns the types the receivers of subtest name saw, sorted.
func (k *hookKinds) seen(name string) []events.Type {
	k.mu.Lock()
	recvs := slices.Clone(k.recv[name])
	k.mu.Unlock()
	var out []events.Type
	for _, r := range recvs {
		for _, typ := range r.types() {
			if !slices.Contains(out, typ) {
				out = append(out, typ)
			}
		}
	}
	slices.Sort(out)
	return out
}

func TestWebhooks(t *testing.T) {
	t.Parallel()
	k := &hookKinds{recv: map[string][]*hookRecv{}, file: map[string][]string{}, held: map[string][]events.Type{}, ran: map[string]bool{}, ok: map[string]bool{}}
	k.run(t, "HTTP", func(t *testing.T) { hookHTTP(t, k) })
	k.run(t, "File", func(t *testing.T) { hookFileTarget(t, k) })
	k.run(t, "Failover", func(t *testing.T) { hookFailover(t, k) })
	k.run(t, "Filters", func(t *testing.T) { hookFilters(t, k) })
	k.run(t, "HungReceiver", func(t *testing.T) { hookHung(t, k) })
	k.run(t, "NoLeak", func(t *testing.T) { noLeak(t, k) })
	k.run(t, "WriteOnly", func(t *testing.T) { hookWriteOnly(t, k) })
	k.run(t, "TestRoute", func(t *testing.T) { testRoute(t, k) })
	k.run(t, "Shutdown", func(t *testing.T) { hookShutdown(t, k) })
	t.Run("EveryKindPublished", func(t *testing.T) { everyKind(t, k) })
}

// hookHTTP: a signed target with a header; cam and sink created, cam's
// outputs edited, cam deleted. cam says its stream and input events in
// order, input.active once across a loop of its file; every request is
// signed and carries the header; ids are unique and seq rises.
func hookHTTP(t *testing.T, k *hookKinds) {
	r := k.receiver(t).signed(hookSecret)
	root, file := k.audit(t)
	m := hookServer(t, "", hookHooks(root, hookTarget("ops", r.url+"/hook",
		"secret: "+strconv.Quote(hookSecret), "headers: {X-Api-Key: "+strconv.Quote(apiKey)+"}"),
		hookFile(file)), false)
	r.wait(t, events.ServerStarted.Type(), 1)

	cam := m.camAndSink(t)
	tap := m.tap(t, "cam")
	for _, ev := range r.wait(t, events.ConfigApplied.Type(), 2) {
		assert.Equal(t, "api", hookOf(t, ev).Source, "config.applied's source")
	}
	active := r.waitFor(t, events.InputActive.Type(), "cam", 1)
	st := m.running(t, "cam")
	assert.Equal(t, hookFields{Input: 0, URL: st.Inputs[0]}, hookOf(t, active[0]), "input.active")

	pushed := hookOf(t, r.waitFor(t, events.PushConnected.Type(), "cam", 1)[0])
	st = m.status(t, "cam")
	require.Len(t, st.Pushes, 1)
	assert.Equal(t, st.Pushes[0].ID, pushed.Push, "push.connected's push")
	assert.Equal(t, st.Pushes[0].Target, pushed.Target, "push.connected's target")
	assert.Equal(t, spec.RedactURL(m.sinkPush()), pushed.Target)
	assert.NotContains(t, pushed.Target, sinkKey, "the stream key is redacted")

	// One loop of the file: a new epoch on cam's hub. The reader loops on
	// its own, so no input.active follows (R-W1).
	pollUntil(t, serverWait, func() bool { return len(srvEpochs(tap)) >= 2 }, "cam's file loops")

	cam.Outputs.DASH = false
	code, applied := m.put(t, cam)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "outputs", applied)
	m.del(t, "cam")
	r.waitFor(t, events.StreamStopped.Type(), "cam", 1)
	sameAsFile(t, file, r)

	// cam's stream and input events, sink's filtered out.
	var got []events.Type
	for _, ev := range r.all() {
		if f := hookFamily(ev.Type); ev.Stream == "cam" && (f == "stream" || f == "input") {
			got = append(got, ev.Type)
			if ev.Type == events.StreamUpdated.Type() {
				assert.Equal(t, "outputs", hookOf(t, ev).Applied, "stream.updated's applied")
			}
		}
	}
	assert.Equal(t, []events.Type{
		events.StreamCreated.Type(), events.StreamStarted.Type(), events.InputActive.Type(),
		events.StreamUpdated.Type(), events.StreamDeleted.Type(), events.StreamStopped.Type(),
	}, got, "cam's events, in order")

	host, err := os.Hostname()
	require.NoError(t, err)
	require.NotEmpty(t, host)
	ids := map[string]bool{}
	var last uint64
	for i, q := range r.requests() {
		assert.True(t, q.decoded, "request %d is a JSON array of events", i)
		assert.True(t, q.signed, "request %d's signature", i)
		assert.Equal(t, apiKey, q.header.Get("X-Api-Key"), "request %d's header", i)
		assert.Equal(t, "application/json", q.header.Get("Content-Type"), "request %d", i)
		for _, ev := range q.evs {
			assert.Equal(t, events.Version, ev.Version, "%s's version", ev.ID)
			assert.Equal(t, host, ev.Server, "%s's server", ev.ID)
			assert.False(t, ids[ev.ID], "%s is repeated", ev.ID)
			ids[ev.ID] = true
			assert.Greater(t, ev.Seq, last, "%s's seq", ev.ID)
			last = ev.Seq
		}
	}
}

// hookFileTarget: a file target beside an http one holds the same events,
// one per line.
func hookFileTarget(t *testing.T, k *hookKinds) {
	r := k.receiver(t)
	root, file := k.audit(t)
	m := hookServer(t, "", hookHooks(root, hookTarget("ops", r.url), hookFile(file)), false)
	hookCreate(t, m, hookHLS(t, "cam"))
	r.waitFor(t, events.InputActive.Type(), "cam", 1)

	evs, got := sameAsFile(t, file, r)
	for i := range evs {
		assert.Equal(t, got[i].Type, evs[i].Type, "%s", got[i].ID)
		assert.Equal(t, got[i].Seq, evs[i].Seq, "%s", got[i].ID)
		assert.Equal(t, got[i].Stream, evs[i].Stream, "%s", got[i].ID)
		assert.True(t, got[i].Time.Equal(evs[i].Time), "%s", got[i].ID)
		assert.Equal(t, got[i].Data, evs[i].Data, "%s", got[i].ID)
	}
	assert.Equal(t, "events/audit.jsonl", hookStatus(t, m, "audit").Target, "the file target's path inside its root")
}

// hookStatus returns one target's status from GET /api/v1/webhooks.
func hookStatus(t *testing.T, m *harness, name string) webhook.Status {
	t.Helper()
	for _, st := range hookHooked(t, m).Targets {
		if st.Name == name {
			return st
		}
	}
	require.Fail(t, "no target "+name)
	return webhook.Status{}
}

// hookFailover: fo reads a UDP feed, then the file; the feed stops and fo
// fails over: input.failed of the active input 0, then input.switched
// from 0 to 1.
func hookFailover(t *testing.T, k *hookKinds) {
	r := k.receiver(t)
	root, file := k.audit(t)
	m := hookServer(t, "", hookHooks(root, hookTarget("ops", r.url), hookFile(file)), false)
	port := freeUDPPort(t)
	// At the start every input opens at once and the first to deliver a
	// frame is active (the pipeline's rule): the file always wins. So fo
	// starts on the feed alone, and the file is added below it by a live
	// edit, which is no switch.
	fo := spec.Stream{
		Name:    "fo",
		Inputs:  []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(port)}},
		Outputs: &spec.Outputs{HLS: true},
	}
	hookCreate(t, m, fo)
	waitBound(t, port)
	stop := sendLoop(t, port, fixtureBytes(t, "h264_aac.ts"))
	active := r.waitFor(t, events.InputActive.Type(), "fo", 1)
	assert.Equal(t, 0, hookOf(t, active[0]).Input, "input 0 becomes active")
	fo.Inputs = append(fo.Inputs, spec.Input{URL: fixtureSource(t)})
	code, applied := m.put(t, fo)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "live", applied)
	st := m.running(t, "fo")
	require.Len(t, st.Inputs, 2)
	assert.Equal(t, 0, st.ActiveInput)
	assert.Zero(t, st.Switches)

	stop()
	fields := func(evs []events.Event) []hookFields {
		out := make([]hookFields, 0, len(evs))
		for _, ev := range evs {
			out = append(out, hookOf(t, ev))
		}
		return out
	}
	var failed, switched []hookFields
	pollUntil(t, hookSwitch, func() bool {
		failed = fields(r.of(events.InputFailed.Type(), "fo"))
		switched = fields(r.of(events.InputSwitched.Type(), "fo"))
		return slices.ContainsFunc(failed, func(f hookFields) bool { return f.Input == 0 && f.Active }) && len(switched) > 0
	}, "input.failed of the active input 0 and input.switched")
	require.Len(t, switched, 1)
	assert.Equal(t, 0, switched[0].From, "input.switched's from")
	assert.Equal(t, 1, switched[0].To, "input.switched's to")
	st = m.status(t, "fo")
	assert.Equal(t, st.Inputs[1], switched[0].URL, "input.switched's url is to's")
	assert.EqualValues(t, 1, st.Switches, "input_switches")
	assert.Equal(t, 1, st.ActiveInput)
	sameAsFile(t, file, r)
}

// hookFilters: A takes cam's input events, B stream.created, C everything.
func hookFilters(t *testing.T, k *hookKinds) {
	a, b, c := k.receiver(t), k.receiver(t), k.receiver(t)
	m := hookServer(t, "", hookHooks("",
		hookTarget("a", a.url, `events: ["input.*"]`, "streams: [cam]"),
		hookTarget("b", b.url, "events: [stream.created]"),
		hookTarget("c", c.url)), false)
	hookCreate(t, m, hookHLS(t, "cam"))
	hookCreate(t, m, hookHLS(t, "other"))
	c.waitFor(t, events.InputActive.Type(), "cam", 1)
	c.waitFor(t, events.InputActive.Type(), "other", 1)

	inA := func(ev events.Event) bool { return hookFamily(ev.Type) == "input" && ev.Stream == "cam" }
	inB := func(ev events.Event) bool { return ev.Type == events.StreamCreated.Type() }
	ids := func(evs []events.Event, keep func(events.Event) bool) []string {
		var out []string
		for _, ev := range evs {
			if keep == nil || keep(ev) {
				out = append(out, ev.ID)
			}
		}
		return out
	}
	// A and B hold exactly what of C's events their filters take.
	pollUntil(t, serverWait, func() bool {
		all := c.all()
		return slices.Equal(ids(all, inA), ids(a.all(), nil)) && slices.Equal(ids(all, inB), ids(b.all(), nil))
	}, "A and B hold what their filters take of C's events")
	assert.NotEmpty(t, a.of(events.InputActive.Type(), "cam"), "A has cam's input.active")
	for _, ev := range a.all() {
		assert.True(t, inA(ev), "A has %s of %q", ev.Type, ev.Stream)
	}
	bs := b.all()
	created := make([]string, 0, len(bs))
	for _, ev := range bs {
		assert.Equal(t, events.StreamCreated.Type(), ev.Type, "B's events")
		created = append(created, ev.Stream)
	}
	assert.Equal(t, []string{"cam", "other"}, created, "B has the two stream.created")
	require.NotEmpty(t, c.all())
	assert.Equal(t, events.ServerStarted.Type(), c.all()[0].Type, "C has server.started first")
	for _, name := range []string{"cam", "other"} {
		assert.Len(t, c.of(events.StreamCreated.Type(), name), 1, "C has %s's stream.created", name)
		assert.Len(t, c.of(events.StreamStarted.Type(), name), 1, "C has %s's stream.started", name)
	}
}

// hookHung: a receiver holds every request; 200 edits while a player reads
// HLS. Every PUT returns, the playlist advances, the overflow is dropped
// and counted, and the stop returns with the request still held.
func hookHung(t *testing.T, k *hookKinds) {
	r := k.receiver(t).holding()
	m := hookServer(t, "", hookHooks("", hookTarget("slow", r.url, "timeout_sec: 60", "queue: 5")), false)
	pollUntil(t, serverWait, func() bool { return r.held.Load() == 1 }, "the first request is held")

	cam := hookHLS(t, "cam")
	hookCreate(t, m, cam)
	m.listed(t, "cam", 1)
	player := hookPlay(m.url(stream.OutHLS, "cam"))
	t.Cleanup(player.end)
	pollUntil(t, serverWait, func() bool { return player.last() != "" }, "the player read a segment")
	first := player.last()

	for i := range 200 {
		cam.Outputs.HTTPTS = i%2 == 0
		code, applied := m.put(t, cam)
		require.Equal(t, http.StatusOK, code, "PUT %d", i)
		require.Equal(t, "outputs", applied, "PUT %d", i)
		// Structural: the PUT returned and the first request is still held,
		// its sender still waiting on it.
		require.Zero(t, r.answered.Load(), "PUT %d returned while the receiver holds its first request", i)
		require.EqualValues(t, 1, r.held.Load(), "PUT %d", i)
		require.EqualValues(t, 1, r.connected(), "PUT %d: the held request is still connected", i)
	}

	// The status and a config write do not wait on the target either. The
	// write changes slow's queue: its worker is replaced (the stale
	// worker's request is cancelled) and the next generation's request is
	// held in turn.
	code, body := m.get(t, "/api/v1/webhooks")
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	assert.EqualValues(t, 1, r.connected(), "GET /api/v1/webhooks returned while the request is held")
	text, etag := m.configText(t)
	require.Equal(t, 1, strings.Count(text, "queue: 5\n"))
	code, _ = m.putConfig(t, strings.Replace(text, "queue: 5\n", "queue: 6\n", 1), etag)
	require.Equal(t, http.StatusOK, code)
	require.Zero(t, r.answered.Load(), "the config PUT returned while the receiver holds its requests")
	require.GreaterOrEqual(t, r.held.Load(), int32(1))
	pollUntil(t, serverWait, func() bool { return r.gone.Load() == 1 && r.held.Load() == 2 && r.connected() == 1 },
		"the stale worker's request is cancelled and the next generation's is held")

	pollUntil(t, serverWait, func() bool { return player.last() != first }, "the playlist advances")
	assert.Empty(t, player.failures(), "the player's reads")
	pollUntil(t, serverWait, func() bool {
		return m.metric(t, "openstreamer_webhook_dropped_total", "target", "slow", "reason", "overflow") > 0
	}, "the overflow is counted")
	assert.Zero(t, r.answered.Load(), "no request is answered")

	player.end()
	m.stop()
	assert.Zero(t, r.answered.Load(), "the stop returned while the receiver held its requests")
	assert.EqualValues(t, 2, r.held.Load(), "both requests are still held")
	// The stop abandoned the in-flight request after ShutdownWait.
	pollUntil(t, serverWait, func() bool { return r.gone.Load() == 2 }, "the stop's cancel reaches the held request")
	r.release()
}

// leakConfig is the streams and webhooks sections of the NoLeak and
// WriteOnly config (served at the debug level): target ops at the receiver
// recv (its path and query secret, its secret and a
// header), target dead at a closed port with max_attempts 1, the file
// target audit under root;
// stream cam whose first input holds a password and a header and whose
// push a stream key, both at the closed port, and whose second input is
// the file.
func leakConfig(t *testing.T, recv string, closed int, root string) (streams, hooks string) {
	t.Helper()
	at := "127.0.0.1:" + strconv.Itoa(closed)
	streams = "streams:\n" +
		"  - name: cam\n" +
		"    inputs:\n" +
		"      - url: \"http://u:" + leakPW + "@" + at + "/x.ts\"\n" +
		"        headers: {Authorization: \"Bearer " + leakInHdr + "\"}\n" +
		"      - url: \"" + fixtureSource(t) + "\"\n" +
		"    outputs:\n" +
		"      hls: true\n" +
		"      push:\n" +
		"        - url: \"rtmp://" + at + "/live/" + leakKey + "\"\n"
	hooks = hookHooks(root,
		hookTarget("ops", recv+"/services/"+leakPath+"?token="+leakToken,
			"secret: "+strconv.Quote(leakHMAC), "headers: {X-Api-Key: "+strconv.Quote(leakHdr)+"}"),
		hookTarget("dead", "http://"+at+"/hook/"+leakDead, "max_attempts: 1"),
		hookFile(filepath.Join(root, "events", "audit.jsonl")))
	return streams, hooks
}

// leakSecrets are every secret of leakConfig.
var leakSecrets = []string{leakPath, leakToken, leakHMAC, leakHdr, leakPW, leakInHdr, leakKey, leakDead}

// noLeak: no "M63-" text in any event, log line, metric, webhook or
// stream status; the editor's config text shows the masks and, of the
// secrets, only the paths of the webhook URLs (R-W18's residual).
func noLeak(t *testing.T, k *hookKinds) {
	r := k.receiver(t).signed(leakHMAC).answering(func(n int, h http.Header) (int, http.Header, []byte) {
		if n == 1 {
			var echo bytes.Buffer
			_ = h.Write(&echo)
			return http.StatusInternalServerError, nil, echo.Bytes()
		}
		return http.StatusNoContent, nil, nil
	})
	root, file := k.audit(t)
	closed := closedPort(t)
	streams, hooks := leakConfig(t, r.url, closed, root)
	m := hookServer(t, streams, hooks, true)

	r.waitFor(t, events.InputFailed.Type(), "cam", 1)
	r.waitFor(t, events.PushFailed.Type(), "cam", 1)
	pollUntil(t, serverWait, func() bool {
		var dead, ops webhook.Status
		for _, st := range hookHooked(t, m).Targets {
			switch st.Name {
			case "dead":
				dead = st
			case "ops":
				ops = st
			}
		}
		evs, _ := fileEvents(file)
		// dead drops each batch after its one attempt (max_attempts 1).
		return dead.LastError != "" && dead.Dropped >= 1 && ops.Failures >= 1 && slices.ContainsFunc(evs, func(ev events.Event) bool {
			return ev.Type == events.PushFailed.Type()
		})
	}, "dead failed and dropped a batch after its one attempt, ops failed, and the file holds push.failed")

	leak := func(what string, text []byte) {
		t.Helper()
		assert.NotContains(t, string(text), "M63-", what)
	}
	eye := m.as(viewerUser, viewerPW)
	for _, who := range []*harness{m, eye} {
		for _, path := range []string{
			"/metrics", "/api/v1/webhooks", "/api/v1/streams", "/api/v1/streams/cam",
			"/api/v1/streams/cam/status", "/api/v1/config/status",
		} {
			code, body := who.get(t, path)
			require.Equal(t, http.StatusOK, code, "%s as %s", path, who.user)
			leak(path+" as "+who.user, body)
		}
	}
	hooked := hookHooked(t, eye)
	require.Len(t, hooked.Targets, 3)
	assert.Equal(t, r.url, hooked.Targets[0].Target, "ops shows its origin")
	assert.Equal(t, "http://127.0.0.1:"+strconv.Itoa(closed), hooked.Targets[1].Target, "dead shows its origin")
	assert.Equal(t, "events/audit.jsonl", hooked.Targets[2].Target)

	text, _ := m.configText(t)
	shown, err := config.Mask([]byte(m.fileText(t)))
	require.NoError(t, err)
	assert.Equal(t, string(shown), text, "GET /api/v1/config is the file masked")
	found := regexp.MustCompile(`M63-[A-Z0-9]+`).FindAllString(text, -1)
	slices.Sort(found)
	assert.Equal(t, []string{leakDead, leakPath}, slices.Compact(found), "the config text shows only the webhook URLs' paths")

	// The stop's own lines and events are scanned too.
	m.stop()
	leak("the log", []byte(m.logs.String()))
	for i, q := range r.requests() {
		assert.True(t, q.signed, "request %d's signature", i)
		leak("request "+strconv.Itoa(i)+"'s body", q.body)
	}
	b, err := os.ReadFile(file)
	require.NoError(t, err)
	leak("the file target", b)
	onDisk := m.fileText(t)
	for _, s := range leakSecrets {
		assert.Contains(t, onDisk, s, "the config file holds it")
	}
}

// hookRefused PUTs text, which must be refused with 422 and errors that
// each name field, and no secret.
func hookRefused(t *testing.T, m *harness, text, etag, field string) {
	t.Helper()
	resp := m.putConfigRaw(t, text, etag)
	require.Equal(t, http.StatusUnprocessableEntity, resp.code, "%s", e2eShow(resp.body))
	var doc struct {
		Error struct {
			Errors []string `json:"errors"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(resp.body, &doc), "%s", e2eShow(resp.body))
	require.NotEmpty(t, doc.Error.Errors, "%s", e2eShow(resp.body))
	for _, e := range doc.Error.Errors {
		assert.True(t, strings.HasPrefix(e, field+": "), "%q names %s", e, field)
	}
	assert.NotContains(t, string(resp.body), "M63-", "the refusal quotes no secret")
}

// hookOnce replaces the one match of re in text with repl.
func hookOnce(t *testing.T, text string, re *regexp.Regexp, repl string) string {
	t.Helper()
	require.Len(t, re.FindAllString(text, -1), 1, "one match of %s", re)
	return re.ReplaceAllLiteralString(text, repl)
}

// hookWriteOnly: the masks written back keep the secrets; the header mask
// with the URL changed and the secret mask with the origin changed are
// refused, each naming its field (R-W8).
func hookWriteOnly(t *testing.T, k *hookKinds) {
	r1 := k.receiver(t).signed(leakHMAC)
	r2 := k.receiver(t).signed(leakHMAC2)
	streams, hooks := leakConfig(t, r1.url, closedPort(t), t.TempDir())
	m := hookServer(t, streams, hooks, true)

	// Written back unchanged: every secret kept.
	text, etag := m.configText(t)
	code, _ := m.putConfig(t, text, etag)
	require.Equal(t, http.StatusOK, code)
	file := m.fileText(t)
	for _, s := range leakSecrets {
		assert.Contains(t, file, s, "the file keeps it")
	}

	// The path changed on the same origin (the token retyped, F5): the
	// header mask is refused; retyped, the secret is kept.
	path := regexp.MustCompile(`/services/` + leakPath + `\?token=[^"\s]*`)
	header := regexp.MustCompile(`X-Api-Key: "?xxxxx"?`)
	retyped := `X-Api-Key: "` + leakHdr + `"`
	text, etag = m.configText(t)
	moved := hookOnce(t, text, path, "/services/"+leakPath+"2?token="+leakToken)
	hookRefused(t, m, moved, etag, `webhooks.targets[0] (ops).headers["X-Api-Key"]`)
	code, _ = m.putConfig(t, hookOnce(t, moved, header, retyped), etag)
	require.Equal(t, http.StatusOK, code)
	file = m.fileText(t)
	assert.Contains(t, file, leakHMAC, "the secret is kept")
	assert.Contains(t, file, leakPath+"2?token="+leakToken)
	r1.wait(t, events.ConfigApplied.Type(), 1)

	// Moved to another origin, the header retyped: the secret mask is
	// refused; retyped, the next event reaches r2 signed with it.
	opsURL := regexp.MustCompile(regexp.QuoteMeta(r1.url) + `/services/` + leakPath + `2\?token=[^"\s]*`)
	secret := regexp.MustCompile(`secret: "?xxxxx"?`)
	text, etag = m.configText(t)
	moved = hookOnce(t, hookOnce(t, text, opsURL, r2.url+"/services/"+leakPath+"2?token="+leakToken), header, retyped)
	hookRefused(t, m, moved, etag, "webhooks.targets[0] (ops).secret")
	code, _ = m.putConfig(t, hookOnce(t, moved, secret, `secret: "`+leakHMAC2+`"`), etag)
	require.Equal(t, http.StatusOK, code)
	r2.wait(t, events.ConfigApplied.Type(), 1)
	for i, q := range r2.requests() {
		assert.True(t, q.signed, "r2's request %d is signed with the new secret", i)
	}
	for i, q := range r1.requests() {
		assert.True(t, q.signed, "r1's request %d is signed with the first secret", i)
	}
	file = m.fileText(t)
	assert.Contains(t, file, leakHMAC2)
	assert.NotContains(t, file, leakHMAC, "the first secret is replaced")

	// A new target sent with the mask as its secret.
	text, etag = m.configText(t)
	require.True(t, strings.HasSuffix(text, "audit.jsonl\"\n"), "the targets end the text")
	extra := text + "    - name: extra\n      url: \"" + r2.url + "/extra\"\n      secret: xxxxx\n"
	hookRefused(t, m, extra, etag, "webhooks.targets[3] (extra).secret")
}

// testRoute: a test event reaches its one target with the id returned
// and seq 0; a viewer may not send one; a redirect is not followed.
func testRoute(t *testing.T, k *hookKinds) {
	r := k.receiver(t)
	moved := k.receiver(t).redirecting(r.url + "/hook")
	m := hookServer(t, "", hookHooks("", hookTarget("ops", r.url+"/hook"), hookTarget("moved", moved.url+"/hook")), false)

	resp := m.do(t, http.MethodPost, "/api/v1/webhooks/ops/test", nil)
	require.Equal(t, http.StatusAccepted, resp.code, "%s", e2eShow(resp.body))
	var accepted struct {
		ID string `json:"id"`
	}
	require.NoError(t, json.Unmarshal(resp.body, &accepted), "%s", e2eShow(resp.body))
	require.NotEmpty(t, accepted.ID)
	tests := r.wait(t, events.WebhookTest.Type(), 1)
	require.Len(t, tests, 1)
	assert.Equal(t, accepted.ID, tests[0].ID, "the id returned")
	assert.Zero(t, tests[0].Seq, "outside the sequence")
	assert.Empty(t, tests[0].Stream)
	assert.Equal(t, "ops", hookOf(t, tests[0]).Target)

	eye := m.as(viewerUser, viewerPW)
	pollUntil(t, serverWait, func() bool {
		st := hookStatus(t, eye, "ops")
		return st.Delivered >= 1 && st.Target == r.url
	}, "ops shows a delivery and its origin")
	assert.Equal(t, http.StatusForbidden, eye.do(t, http.MethodPost, "/api/v1/webhooks/ops/test", nil).code, "a viewer's test")
	assert.Equal(t, http.StatusNotFound, m.do(t, http.MethodPost, "/api/v1/webhooks/nobody/test", nil).code, "an unknown target")

	resp = m.do(t, http.MethodPost, "/api/v1/webhooks/moved/test", nil)
	require.Equal(t, http.StatusAccepted, resp.code, "%s", e2eShow(resp.body))
	pollUntil(t, serverWait, func() bool {
		return strings.Contains(hookStatus(t, m, "moved").LastError, "redirect not followed")
	}, "moved's redirect is not followed")
	assert.NotEmpty(t, moved.requests())
	for _, ev := range r.events(events.WebhookTest.Type()) {
		assert.Equal(t, "ops", hookOf(t, ev).Target, "only ops's test reached r")
	}
}

// hookShutdown: the stop delivers server.stopping and stream.stopped before
// Run returns.
func hookShutdown(t *testing.T, k *hookKinds) {
	r := k.receiver(t)
	root, file := k.audit(t)
	m := hookServer(t, "", hookHooks(root, hookTarget("ops", r.url), hookFile(file)), false)
	hookCreate(t, m, hookHLS(t, "cam"))
	m.running(t, "cam")
	r.waitFor(t, events.InputActive.Type(), "cam", 1)
	m.stop()
	evs := r.all()
	stopping := slices.IndexFunc(evs, func(ev events.Event) bool { return ev.Type == events.ServerStopping.Type() })
	stopped := slices.IndexFunc(evs, func(ev events.Event) bool {
		return ev.Type == events.StreamStopped.Type() && ev.Stream == "cam"
	})
	require.GreaterOrEqual(t, stopping, 0, "server.stopping was delivered before Run returned")
	require.GreaterOrEqual(t, stopped, 0, "cam's stream.stopped was delivered before Run returned")
	assert.Less(t, stopping, stopped, "server.stopping comes first")
	// The file target was drained before Run returned too: no poll.
	fileEvs, ok := fileEvents(file)
	require.True(t, ok, "every line of the file is one event")
	assert.Equal(t, hookIDs(evs), hookIDs(fileEvs), "the file holds what the receiver got, the stop's events included")
}

// hookRelied are the kinds each subtest is relied on for.
var hookRelied = map[string][]events.Type{
	"HTTP": {
		events.ServerStarted.Type(), events.ConfigApplied.Type(), events.StreamCreated.Type(),
		events.StreamStarted.Type(), events.InputActive.Type(), events.PushConnected.Type(),
		events.StreamUpdated.Type(), events.StreamDeleted.Type(), events.StreamStopped.Type(),
	},
	"Failover":  {events.InputFailed.Type(), events.InputSwitched.Type()},
	"NoLeak":    {events.PushFailed.Type()},
	"TestRoute": {events.WebhookTest.Type()},
	"Shutdown":  {events.ServerStopping.Type()},
}

// hookElsewhere are the kinds proved published by other tests, and which.
var hookElsewhere = map[events.Type]string{
	events.TLSReloaded.Type():        "internal/server TestTLSEvents",
	events.TLSReloadFailed.Type():    "internal/server TestTLSEvents",
	events.TranscoderStarted.Type():  "internal/stream TestTranscoderEvents",
	events.TranscoderExited.Type():   "internal/stream TestTranscoderEvents",
	events.StreamFailed.Type():       "internal/stream TestSupervisorEvents",
	events.ConfigReloadFailed.Type(): "internal/server TestServerWebhookEvents",
	events.SessionStarted.Type():     "internal/e2e TestSessionsEvents", // opt-in: no TestWebhooks receiver gets either
	events.SessionEnded.Type():       "internal/e2e TestSessionsEvents",
	events.RecordingStarted.Type():   "internal/server TestServerDVREvents, internal/stream TestDVREvents",
	events.RecordingStopped.Type():   "internal/server TestServerDVREvents, internal/stream TestDVREvents",
	events.RecordingDropped.Type():   "internal/server TestServerDVREvents",
}

// everyKind: what the receivers saw, and the kinds proved elsewhere, are
// every declared kind.
func everyKind(t *testing.T, k *hookKinds) {
	parent := strings.TrimSuffix(t.Name(), "/EveryKindPublished")
	names := slices.Sorted(maps.Keys(hookRelied))
	for _, name := range names {
		full := parent + "/" + name
		k.mu.Lock()
		ran, ok := k.ran[full], k.ok[full]
		k.mu.Unlock()
		switch {
		case !ran:
			t.Skipf("%s did not run (a -run filter)", name)
		case !ok:
			t.Skipf("%s failed; its failure is reported there", name)
		}
	}
	var seen []events.Type
	for _, name := range names {
		got := k.seen(parent + "/" + name)
		inFiles, hasFiles := k.fileSeen(parent + "/" + name)
		for _, typ := range hookRelied[name] {
			assert.Contains(t, got, typ, "%s's receivers saw %s", name, typ)
			if hasFiles {
				assert.Contains(t, inFiles, typ, "%s's file targets hold %s", name, typ)
			}
		}
	}
	k.mu.Lock()
	all := slices.Collect(maps.Keys(k.recv))
	k.mu.Unlock()
	for _, name := range all {
		for _, typ := range k.seen(name) {
			if !slices.Contains(seen, typ) {
				seen = append(seen, typ)
			}
		}
	}
	declared := make([]events.Type, 0, len(events.Types()))
	for _, in := range events.Types() {
		declared = append(declared, in.Type)
	}
	for _, typ := range declared {
		_, elsewhere := hookElsewhere[typ]
		assert.True(t, slices.Contains(seen, typ) || elsewhere, "%s is declared and no test publishes it", typ)
	}
	for typ, where := range hookElsewhere {
		assert.Contains(t, declared, typ, "the list of kinds proved elsewhere names %s, which is not declared", typ)
		if slices.Contains(seen, typ) {
			t.Logf("%s, proved by %s, was seen here too", typ, where)
		}
	}
	for _, typ := range seen {
		assert.Contains(t, declared, typ, "a receiver saw %s, which is not declared", typ)
	}
}
