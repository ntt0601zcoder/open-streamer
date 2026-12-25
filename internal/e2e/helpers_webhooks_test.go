package e2e

import (
	"bufio"
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/webhook"
)

// Webhook receivers, targets and the events they hold.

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
	Reason  string `json:"reason"`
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

// hookCreate creates sp with a per-stream PUT.
func hookCreate(t *testing.T, m *harness, sp spec.Stream) {
	t.Helper()
	code, applied := m.put(t, sp)
	require.Equal(t, http.StatusCreated, code, "PUT %s", sp.Name)
	require.Equal(t, "created", applied)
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

// hookOnce replaces the one match of re in text with repl.
func hookOnce(t *testing.T, text string, re *regexp.Regexp, repl string) string {
	t.Helper()
	require.Len(t, re.FindAllString(text, -1), 1, "one match of %s", re)
	return re.ReplaceAllLiteralString(text, repl)
}
