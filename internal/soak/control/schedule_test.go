package control

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// cbT0 is where the schedule tests start: midnight UTC.
var cbT0 = time.Date(2026, 12, 15, 0, 0, 0, 0, time.UTC)

// The made-up secrets of the fake server's config.
const (
	cbHash       = "pbkdf2-sha256$600000$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U"
	cbPassphrase = "fixture-srt-passphrase-0123456789"
	cbShortKbps  = 600
)

// cbStreamNames are the streams of a plan with every stream.
var cbStreamNames = []string{
	"s-rtmp", "s-rtmps", "s-rtsp", "s-hls", "s-srtl", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-vod", "s-fo",
	"abr-sw", "abr-nv", "abr-churn", "s-tpl", "s-churn",
}

// cbPlan is a plan with every stream.
func cbPlan() soak.Plan {
	return soak.Plan{Version: "v2.0.1", APIHost: "127.0.0.1", Ports: soak.DefaultPorts(), NVENC: true, Streams: slices.Clone(cbStreamNames)}
}

// cbStreams are the documents of the soak's streams, as far as the schedule
// reads them: each toggled field is as the soak's config has it.
func cbStreams() []spec.Stream {
	in := func(url string) []spec.Input { return []spec.Input{{URL: url}} }
	english := "en"
	rules := "soak-rules"
	plain := []string{"s-rtmps", "s-rtsp", "s-hls", "s-srtc", "s-rtp"}
	docs := make([]spec.Stream, len(plain), len(cbStreamNames))
	for i, name := range plain {
		docs[i] = spec.Stream{Name: name, Inputs: in("udp://127.0.0.1:2" + strconv.Itoa(6000+i)), Outputs: &spec.Outputs{HLS: true}}
	}
	return append(docs, []spec.Stream{
		{Name: "s-rtmp", Title: "soak-meta-a", Description: "The first of the two sets of edit-meta.", Tags: []string{"soak", "set-a"}, Inputs: in("rtmp://127.0.0.1:21937/ingest/s-rtmp?mode=listen"), Outputs: &spec.Outputs{HLS: true, HTTPTS: true}, PlaybackPolicy: &rules},
		{Name: "s-srtl", Inputs: in("srt://127.0.0.1:29000?mode=listener&passphrase=" + cbPassphrase), Outputs: &spec.Outputs{HLS: true}},
		{Name: "s-udp", Inputs: in("udp://127.0.0.1:25000"), Outputs: &spec.Outputs{HLS: true, HTTPTS: true}},
		{Name: "s-httpts", Inputs: in("http://127.0.0.1:28080/live/s-udp/stream.ts"), Outputs: &spec.Outputs{RTMP: true}},
		{Name: "s-vod", Inputs: in("soak://loop.mp4"), AudioLanguage: &english, Outputs: &spec.Outputs{HLS: true, SRT: true}},
		{
			Name:    "s-fo",
			Inputs:  []spec.Input{{URL: "rtsp://127.0.0.1:28554/soak-fo", TimeoutSec: 5}, {URL: "copy://s-vod"}},
			Outputs: &spec.Outputs{HLS: true},
		},
		{
			Name: "abr-sw", Inputs: in("srt://127.0.0.1:29001?mode=listener"),
			Transcode: &spec.Transcode{
				Renditions: []spec.Rendition{{Label: "480p", Encoder: "x264", Height: 480, BitrateKbps: 900}},
				Watermark:  &spec.Watermark{Text: "soak-en"},
			},
			Outputs: &spec.Outputs{HLS: true, PlayAuth: true},
		},
		{
			Name: "abr-nv", Inputs: in("copy://abr-sw"),
			Transcode: &spec.Transcode{
				Renditions: []spec.Rendition{{Label: "720p", Encoder: "x264", Height: 720, BitrateKbps: 2500}},
				Watermark:  &spec.Watermark{Image: "mark.png"},
			},
			Outputs: &spec.Outputs{HLS: true},
		},
		{
			Name: "abr-churn", Inputs: in("copy://s-rtmp"),
			Transcode: &spec.Transcode{Renditions: []spec.Rendition{{Label: "240p", Encoder: "x264", Height: 240, BitrateKbps: 300}}},
			Outputs:   &spec.Outputs{HLS: true},
		},
		{Name: "s-tpl", Template: "soak-edit"},
		{Name: "s-churn", Inputs: in("copy://s-vod"), Outputs: &spec.Outputs{HLS: true}},
	}...)
}

// cbTemplates and cbPolicies are the soak's other documents.
func cbTemplates() []spec.Template {
	return []spec.Template{{
		Name: "soak-edit", Inputs: []spec.Input{{URL: "copy://s-vod"}},
		Thumbnail: &spec.Thumbnail{IntervalSec: 10}, Outputs: &spec.Outputs{HLS: true},
	}}
}

func cbPolicies() []spec.Policy {
	return []spec.Policy{
		{Code: "soak-rules", AllowIPs: []string{"127.0.0.0/8"}, DenyIPs: []string{"127.0.0.9"}, AllowCountries: []string{"VN"}, DenyUserAgents: []string{"soak-denied-a"}},
		{Code: "soak-token", RequireToken: true, TokenSecret: "fixture-policy-secret-0123456789"},
	}
}

// cbConfig is what the fake server reads of its config's text.
type cbConfig struct {
	Server    cbServer        `yaml:"server"`
	Users     []cbUser        `yaml:"users"`
	Policies  []spec.Policy   `yaml:"policies"`
	Templates []spec.Template `yaml:"templates"`
	Streams   []spec.Stream   `yaml:"streams"`
}

type cbServer struct {
	RTSP struct {
		TLSListen string `yaml:"tls_listen"`
	} `yaml:"rtsp"`
	Log struct {
		Level string `yaml:"level"`
	} `yaml:"log"`
}

type cbUser struct {
	Name     string `yaml:"name"`
	Password string `yaml:"password"`
}

func (c cbConfig) stream(name string) (spec.Stream, bool) {
	i := slices.IndexFunc(c.Streams, func(d spec.Stream) bool { return d.Name == name })
	if i < 0 {
		return spec.Stream{}, false
	}
	return c.Streams[i], true
}

// resolved is a stream of the config as it runs.
func (c cbConfig) resolved(d spec.Stream) spec.Stream {
	for _, t := range c.Templates {
		if t.Name == d.Template {
			return spec.Resolve(d, &t)
		}
	}
	return spec.Resolve(d, nil)
}

// cbWrite is one write that reached a handler of the fake server.
type cbWrite struct {
	At           time.Time // on the fake clock
	Method, Path string
}

// cbCall is one call of the fake load.
type cbCall struct {
	At   time.Time
	What string // "pause", "toggle", "run", "drop", "burst", "hold", "play-as"
	Name string // the source, the publisher's number, the row or the stream
	Arg  string // the token of a hold, the agent of a play
	D    time.Duration
	N    int
}

// cbPub is one run of a publisher.
type cbPub struct {
	n        int
	from, to time.Time // to is zero while it runs
}

// cbWorld is a fake of the soaked server and of the soak's load, on a fake
// clock: an API that keeps a config and answers as the server would, a
// failover stream that follows its source, runtime streams that follow
// their publishers, sessions that follow the holds and the kicks. What it
// answers depends on the fake clock's time alone.
type cbWorld struct {
	t      *testing.T
	clock  *fakeClock
	api    *soaktest.API
	ctx    context.Context // ends with the test, before the scheduler is waited for
	cancel context.CancelFunc

	recorded soaktest.Recorder[soak.Record]
	calls    soaktest.Recorder[cbCall]

	mu     sync.Mutex
	text   []byte    // the config in force, with its secrets
	read   *cbConfig // text, read; nil until it is asked for
	rev    int
	assets map[string][]byte
	writes []cbWrite
	// refuse answers the next request of a "METHOD path" with a status.
	refuse map[string]int
	// delay is how long each write takes, on the fake clock.
	delay time.Duration
	// before runs at the start of each request of a "METHOD path".
	before map[string]func()
	// after runs at the end of each request of a "METHOD path": what it did
	// is done, and its answer is not sent yet.
	after map[string]func()
	// answer is the body of every answer to a "METHOD path", in place of the
	// fake's own.
	answer map[string]string

	// The source of s-fo: when it last stopped and last started. The backup
	// is active from switchAfter after a stop to backAfter after the start.
	foDown, foUp           time.Time
	switchAfter, backAfter time.Duration
	neverBack              bool
	pin                    int // -1: none
	pinAt                  time.Time
	unpinAfter             time.Duration // a pin that the server drops; 0: it holds
	stickyPin              bool          // a pin that activating the first input does not clear
	rebuildOnPin           bool          // a pin that makes a new generation of the stream
	countOnPin             bool          // a pin that the server counts as a rebuild
	generation, rebuilds   int
	foReads                []time.Time // when the status of s-fo was read
	sourceErr              error       // of every call of the fake sources, which then do nothing

	// s-churn: when the file was put above its input, and how the fake
	// reads it.
	fileAt    time.Time
	fileKbps  int
	fileAfter time.Duration // the file takes over so long after its edit; 0: never

	pubs      []cbPub
	reapAfter time.Duration // a runtime stream is listed so long after its publisher; 0: for good
	noRuntime bool          // a publisher makes no stream

	tokens  map[string]string    // the ID of each minted token
	minted  []string             // the tokens, in order
	victims map[string]string    // the token ID of each held session, by session ID
	held    map[string]time.Time // until when a kicked token is refused
	sticky  bool                 // a kick that refuses nobody
	noHold  bool                 // every hold is refused
	players bool                 // the long-lived players have their sessions
	swapAt  time.Time            // the player of abr-sw has a new token, and so a new session, from then on; zero: never
	nextID  int

	wrapIn      func(stream string, now time.Time) float64
	cases       cbCases
	burstFailed int
	playStatus  int // of every PlayAs; 0: by the policy
}

// cbNewWorld starts a fake server whose config holds the soak's documents,
// after edit has changed them.
func cbNewWorld(t *testing.T, edit ...func(streams []spec.Stream, policies []spec.Policy)) *cbWorld {
	t.Helper()
	streams, policies := cbStreams(), cbPolicies()
	for _, f := range edit {
		f(streams, policies)
	}
	text, err := yaml.Marshal(map[string]any{
		"version": 1,
		"server": map[string]any{
			"rtsp": map[string]any{"listen": "127.0.0.1:25554", "tls_listen": cbHome, "udp": true},
			"log":  map[string]string{"level": "info", "format": "json"},
		},
		"users": []map[string]string{
			{"name": soaktest.Editor.Name, "role": "editor", "password": cbHash},
			{"name": soaktest.Viewer.Name, "role": "viewer", "password": cbHash},
		},
		"sessions":  map[string]string{"token_secret": "fixture-token-secret-0123456789"},
		"policies":  policies,
		"templates": cbTemplates(),
		"streams":   streams,
	})
	require.NoError(t, err)
	w := &cbWorld{
		t: t, clock: newFakeClock(cbT0), text: text,
		assets: map[string][]byte{"mark.png": []byte("image-a")}, refuse: map[string]int{}, before: map[string]func(){}, after: map[string]func(){},
		answer:      map[string]string{},
		switchAfter: 5 * time.Second, backAfter: 10 * time.Second, pin: -1, generation: 1, players: true,
		fileKbps: cbShortKbps, fileAfter: 12 * time.Second, reapAfter: 35 * time.Second,
		tokens: map[string]string{}, victims: map[string]string{}, held: map[string]time.Time{},
	}
	w.ctx, w.cancel = context.WithCancel(context.Background())
	t.Cleanup(w.cancel)
	handlers := map[string]http.HandlerFunc{
		"GET /api/v1/me":                                      func(rw http.ResponseWriter, _ *http.Request) { cbJSON(rw, 200, map[string]string{"name": "x"}) },
		"GET /api/v1/streams":                                 w.listStreams,
		"PUT /api/v1/streams/{name}":                          w.putStream,
		"DELETE /api/v1/streams/{name}":                       w.deleteStream,
		"GET /api/v1/streams/{name}/status":                   w.streamStatus,
		"POST /api/v1/streams/{name}/inputs/{index}/activate": w.activate,
		"POST /api/v1/streams/{name}/token":                   w.mint,
		"GET /api/v1/status":                                  w.status,
		"GET /api/v1/config":                                  w.getConfig,
		"PUT /api/v1/config":                                  w.putConfig,
		"POST /api/v1/reload":                                 w.reload,
		"GET /api/v1/assets/{name}":                           w.getAsset,
		"PUT /api/v1/assets/{name}":                           w.putAsset,
		"GET /api/v1/sessions":                                w.listSessions,
		"DELETE /api/v1/sessions/{id}":                        w.kick,
		"PUT /api/v1/policies/{code}":                         w.putPolicy,
		"POST /api/v1/streams/{name}/restart":                 w.restart,
		"GET /metrics":                                        w.metrics,
		"POST /api/v1/login":                                  w.login,
		"POST /api/v1/logout":                                 w.logout,
	}
	for pattern, h := range handlers {
		handlers[pattern] = w.wrap(pattern, h)
	}
	w.api = soaktest.NewAPI(t, handlers)
	w.api.SetETag(w.etag())
	return w
}

// cbJSON answers a request with a JSON document.
func cbJSON(rw http.ResponseWriter, status int, v any) {
	rw.Header().Set("Content-Type", "application/json")
	rw.WriteHeader(status)
	_ = json.NewEncoder(rw).Encode(v)
}

// wrap is a handler behind what the tests ask of every request: its hooks,
// a refusal, the record of a write and its delay.
func (w *cbWorld) wrap(pattern string, h http.HandlerFunc) http.HandlerFunc {
	return func(rw http.ResponseWriter, r *http.Request) {
		w.mu.Lock()
		hook := w.before[pattern]
		w.mu.Unlock()
		if hook != nil {
			hook()
		}
		w.mu.Lock()
		status := w.refuse[pattern]
		delete(w.refuse, pattern)
		if after := w.after[pattern]; after != nil {
			defer after()
		}
		answer, answered := w.answer[pattern]
		etag := w.etag()
		delay := w.delay
		if r.Method != http.MethodGet {
			w.writes = append(w.writes, cbWrite{At: w.clock.Now(), Method: r.Method, Path: r.URL.Path})
		}
		w.mu.Unlock()
		if status != 0 {
			cbJSON(rw, status, map[string]any{"error": map[string]string{"code": "refused"}})
			return
		}
		if delay > 0 && r.Method != http.MethodGet {
			_ = w.clock.Sleep(r.Context(), delay)
		}
		if answered {
			rw.Header().Set("ETag", etag)
			_, _ = io.WriteString(rw, answer)
			return
		}
		h(rw, r)
	}
}

func (w *cbWorld) etag() string { return `"rev-` + strconv.Itoa(w.rev) + `"` }

// config is the config in force, read. The caller holds mu, and changes
// nothing in what it gets.
func (w *cbWorld) config() cbConfig {
	if w.read == nil {
		var c cbConfig
		require.NoError(w.t, yaml.Unmarshal(w.text, &c))
		w.read = &c
	}
	return *w.read
}

// changed puts a new text in force. The caller holds mu.
func (w *cbWorld) changed(text []byte) {
	w.text, w.read = text, nil
	w.rev++
	w.api.SetETag(w.etag())
}

// cbApplied is the word of a change.
func cbApplied(c spec.Change) string {
	return [...]string{spec.ChangeNone: "unchanged", spec.ChangeOutputs: "outputs", spec.ChangeLive: "live", spec.ChangeRebuild: "rebuild"}[c]
}

func (w *cbWorld) listStreams(rw http.ResponseWriter, _ *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	streams := w.config().Streams
	out := make([]spec.Stream, 0, len(streams))
	for _, d := range streams {
		out = append(out, d.Redacted())
	}
	slices.SortFunc(out, func(a, b spec.Stream) int { return cmp.Compare(a.Name, b.Name) })
	cbJSON(rw, 200, map[string]any{"streams": out, "runtime": []any{}})
}

func (w *cbWorld) putStream(rw http.ResponseWriter, r *http.Request) {
	var d spec.Stream
	body, _ := io.ReadAll(r.Body)
	if json.Unmarshal(body, &d) != nil || d.Name != r.PathValue("name") {
		cbJSON(rw, 400, nil)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.config()
	applied, status := "created", 201
	if old, ok := c.stream(d.Name); ok {
		applied, status = cbApplied(spec.Diff(c.resolved(old), c.resolved(d))), 200
		if applied == "unchanged" && !old.SameMetadata(d) {
			applied = "metadata"
		}
	}
	text, err := config.SetStream(w.text, d)
	require.NoError(w.t, err)
	w.changed(text)
	if d.Name == "s-churn" && len(d.Inputs) == 2 {
		w.fileAt = w.clock.Now()
	}
	cbJSON(rw, status, map[string]any{"stream": d.Redacted(), "applied": applied})
}

func (w *cbWorld) deleteStream(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	text, err := config.DeleteStream(w.text, r.PathValue("name"))
	if err != nil {
		cbJSON(rw, 404, nil)
		return
	}
	w.changed(text)
	if r.PathValue("name") == "s-churn" {
		w.fileAt = time.Time{}
	}
	rw.WriteHeader(204)
}

// active is the active input of s-fo now, and its pin. The caller holds mu.
func (w *cbWorld) active(now time.Time) (active, pinned int) {
	if w.pin >= 0 && (w.unpinAfter == 0 || now.Sub(w.pinAt) < w.unpinAfter) {
		return w.pin, w.pin
	}
	switch {
	case w.foDown.IsZero() || now.Sub(w.foDown) < w.switchAfter:
		return 0, -1
	case w.neverBack || w.foUp.Before(w.foDown) || now.Sub(w.foUp) < w.backAfter:
		return 1, -1
	}
	return 0, -1
}

func (w *cbWorld) streamStatus(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	name, now := r.PathValue("name"), w.clock.Now()
	if _, ok := w.config().stream(name); !ok {
		cbJSON(rw, 404, nil)
		return
	}
	doc := map[string]any{"name": name, "state": "running", "generation": w.generation, "rebuilds": w.rebuilds, "active_input": 0, "pinned_input": -1}
	switch name {
	case "s-fo":
		w.foReads = append(w.foReads, now)
		doc["active_input"], doc["pinned_input"] = w.active(now)
	case "s-churn":
		doc["state"], doc["generation"] = w.churnState(now)
		if !w.fileAt.IsZero() {
			stats := []map[string]any{{"index": 0, "state": "standby", "bitrate_kbps": w.fileKbps}, {"index": 1, "state": "active", "bitrate_kbps": 900}}
			doc["active_input"] = 1
			if w.fileAfter > 0 && now.Sub(w.fileAt) >= w.fileAfter {
				doc["active_input"] = 0
				stats[0]["state"], stats[1]["state"] = "active", "standby"
			}
			doc["input_stats"] = stats
		}
	}
	cbJSON(rw, 200, doc)
}

func (w *cbWorld) activate(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	index, _ := strconv.Atoi(r.PathValue("index"))
	now := w.clock.Now()
	if active, _ := w.active(now); active == index && index != 0 {
		cbJSON(rw, 200, map[string]string{"state": "active"})
		return
	}
	if index == 0 {
		if !w.stickyPin {
			w.pin = -1 // the first input clears the pin
		}
	} else {
		w.pin, w.pinAt = index, now
		if w.rebuildOnPin {
			w.generation++
		}
		if w.countOnPin {
			w.rebuilds++
		}
	}
	cbJSON(rw, 202, map[string]string{"state": "standby"})
}

// runtime are the runtime streams that the status lists now. The caller
// holds mu.
func (w *cbWorld) runtime(now time.Time) []string {
	var out []string
	for _, p := range w.pubs {
		if w.noRuntime || now.Sub(p.from) < 2*time.Second {
			continue
		}
		if p.to.IsZero() || w.reapAfter == 0 || now.Sub(p.to) < w.reapAfter {
			out = append(out, "soakrt-c"+strconv.Itoa(p.n))
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// names are the streams that a heartbeat would list at now.
func (w *cbWorld) names(now time.Time) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, d := range w.config().Streams {
		out = append(out, d.Name)
	}
	return append(out, w.runtime(now)...)
}

func (w *cbWorld) status(rw http.ResponseWriter, _ *http.Request) {
	names := w.names(w.clock.Now())
	list := make([]map[string]any, 0, len(names))
	for _, name := range names {
		list = append(list, map[string]any{"name": name, "state": "running", "runtime": strings.HasPrefix(name, "soakrt-")})
	}
	cbJSON(rw, 200, map[string]any{"streams": list})
}

func (w *cbWorld) getConfig(rw http.ResponseWriter, _ *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	masked, err := config.Mask(w.text)
	require.NoError(w.t, err)
	rw.Header().Set("ETag", w.etag())
	rw.Header().Set("Content-Type", "application/yaml")
	_, _ = rw.Write(masked)
}

func (w *cbWorld) putConfig(rw http.ResponseWriter, r *http.Request) {
	sent, _ := io.ReadAll(r.Body)
	w.mu.Lock()
	defer w.mu.Unlock()
	text, err := config.Unmask(sent, w.text)
	if err != nil {
		cbJSON(rw, 422, nil)
		return
	}
	old := w.config()
	w.changed(text)
	now := w.config()
	if level := now.Server.Log.Level; level != old.Server.Log.Level {
		w.cases.levels = append(w.cases.levels, cbLevel{w.clock.Now(), level})
	}
	for i, u := range now.Users {
		if u != old.Users[i] && !w.cases.keepSignIns {
			w.api.EndSignIns(u.Name)
		}
	}
	outcomes := []map[string]string{}
	for _, d := range now.Streams {
		applied := "created"
		if was, ok := old.stream(d.Name); ok {
			applied = cbApplied(spec.Diff(old.resolved(was), now.resolved(d)))
		}
		outcomes = append(outcomes, map[string]string{"name": d.Name, "applied": applied})
	}
	cbJSON(rw, 200, map[string]any{"streams": outcomes, "restart_required": append([]string{}, w.cases.restartRequired...), "etag": w.etag()})
}

func (w *cbWorld) reload(rw http.ResponseWriter, _ *http.Request) {
	cbJSON(rw, 200, map[string]any{"streams": []any{}, "restart_required": []string{}})
}

func (w *cbWorld) getAsset(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	b, ok := w.assets[r.PathValue("name")]
	if !ok {
		cbJSON(rw, 404, nil)
		return
	}
	_, _ = rw.Write(b)
}

func (w *cbWorld) putAsset(rw http.ResponseWriter, r *http.Request) {
	b, _ := io.ReadAll(r.Body)
	w.mu.Lock()
	defer w.mu.Unlock()
	w.assets[r.PathValue("name")] = b
	cbJSON(rw, 200, map[string]any{"size": len(b)})
}

// mark is the watermark image that the fake server holds.
func (w *cbWorld) mark() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.assets["mark.png"])
}

// sessions are the play sessions now: those of two long-lived players, and
// the held ones.
func (w *cbWorld) sessions() []map[string]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := []map[string]string{
		{"id": "player-2", "stream": "s-rtmp", "output": "hls", "direction": "play"},
		{"id": "player-3", "stream": "abr-sw", "output": "dash", "direction": "play"},
		{"id": "publisher-1", "stream": "abr-sw", "output": "srt", "direction": "publish", "token_id": "soak-publish-1"},
	}
	if w.players {
		// A new token is a new session: the key of an inferred one holds it.
		id, tokenID := "player-1", "soak-play-1"
		if !w.swapAt.IsZero() && !w.clock.Now().Before(w.swapAt) {
			id, tokenID = "player-4", "soak-play-2"
		}
		out = append(out, map[string]string{
			"id": id, "stream": "abr-sw", "output": "hls", "direction": "play", "token_id": tokenID, "token_kind": "server",
		})
	}
	for _, id := range slices.Sorted(func(yield func(string) bool) {
		for id := range w.victims {
			if !yield(id) {
				return
			}
		}
	}) {
		out = append(out, map[string]string{"id": id, "stream": "abr-sw", "output": "hls", "direction": "play", "token_id": w.victims[id], "token_kind": "server"})
	}
	for range w.callers(w.clock.Now()) {
		out = append(out, map[string]string{"id": "caller", "stream": "s-vod", "output": "srt", "direction": "play"})
	}
	return out
}

func (w *cbWorld) listSessions(rw http.ResponseWriter, _ *http.Request) {
	cbJSON(rw, 200, map[string]any{"sessions": w.sessions()})
}

func (w *cbWorld) kick(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	id := r.PathValue("id")
	tokenID, ok := w.victims[id]
	if !ok {
		cbJSON(rw, 404, nil)
		return
	}
	delete(w.victims, id)
	if !w.sticky {
		w.held[tokenID] = w.clock.Now().Add(60 * time.Second)
	}
	rw.WriteHeader(204)
}

func (w *cbWorld) mint(rw http.ResponseWriter, r *http.Request) {
	var req struct {
		TTLSec int64  `json:"ttl_sec"`
		ID     string `json:"id"`
		Action string `json:"action"`
	}
	body, _ := io.ReadAll(r.Body)
	if json.Unmarshal(body, &req) != nil || req.Action != "play" || req.TTLSec <= 0 {
		cbJSON(rw, 400, nil)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	token := "fixture-play-token-" + req.ID + "-" + strconv.Itoa(len(w.minted))
	w.tokens[token] = req.ID
	w.minted = append(w.minted, token)
	// The guard forgets a token by the wall clock, so the expiry is of it.
	cbJSON(rw, 200, map[string]any{"token": token, "expires_at": time.Now().Add(time.Duration(req.TTLSec) * time.Second).UTC()})
}

func (w *cbWorld) putPolicy(rw http.ResponseWriter, r *http.Request) {
	var p spec.Policy
	body, _ := io.ReadAll(r.Body)
	if json.Unmarshal(body, &p) != nil || p.Code != r.PathValue("code") {
		cbJSON(rw, 400, nil)
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	applied := "created"
	for _, old := range w.config().Policies {
		if old.Code == p.Code {
			applied = "updated"
			if old.Same(p) {
				applied = "unchanged"
			}
		}
	}
	text, err := config.SetPolicy(w.text, p)
	require.NoError(w.t, err)
	w.changed(text)
	cbJSON(rw, 200, map[string]any{"policy": p.Redacted(), "applied": applied})
}

// policy is a policy of the config in force.
func (w *cbWorld) policy(code string) spec.Policy {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, p := range w.config().Policies {
		if p.Code == code {
			return p
		}
	}
	return spec.Policy{}
}

// stream is a stream of the config in force; the zero one when it is not
// there.
func (w *cbWorld) stream(name string) spec.Stream {
	w.mu.Lock()
	defer w.mu.Unlock()
	d, _ := w.config().stream(name)
	return d
}

// The fake load. Each call lasts as long as the real one, on the fake
// clock, and ends with the test.

type cbSources struct{ w *cbWorld }

func (s cbSources) Pause(name string, d time.Duration) error {
	w := s.w
	w.calls.Record(cbCall{At: w.clock.Now(), What: "pause", Name: name, D: d})
	w.mu.Lock()
	if err := w.sourceErr; err != nil {
		w.mu.Unlock()
		return err
	}
	w.foDown = w.clock.Now()
	w.mu.Unlock()
	err := w.clock.Sleep(w.ctx, d)
	w.mu.Lock()
	w.foUp = w.clock.Now()
	w.mu.Unlock()
	return err
}

func (s cbSources) Toggle(name string, every, total time.Duration) error {
	w := s.w
	w.calls.Record(cbCall{At: w.clock.Now(), What: "toggle", Name: name, D: total, N: int(every / time.Millisecond)})
	w.mu.Lock()
	if err := w.sourceErr; err != nil {
		w.mu.Unlock()
		return err
	}
	w.foDown = w.clock.Now()
	w.mu.Unlock()
	err := w.clock.Sleep(w.ctx, total)
	w.mu.Lock()
	w.foUp = w.clock.Now()
	w.mu.Unlock()
	return err
}

func (s cbSources) RunFor(n int, d time.Duration) error {
	w := s.w
	w.calls.Record(cbCall{At: w.clock.Now(), What: "run", N: n, D: d})
	w.mu.Lock()
	if err := w.sourceErr; err != nil {
		w.mu.Unlock()
		return err
	}
	w.pubs = append(w.pubs, cbPub{n: n, from: w.clock.Now()})
	i := len(w.pubs) - 1
	w.mu.Unlock()
	err := w.clock.Sleep(w.ctx, d)
	w.mu.Lock()
	w.pubs[i].to = w.clock.Now()
	w.mu.Unlock()
	return err
}

type cbPlayers struct{ w *cbWorld }

// DropAll drops every player but the held ones, as Orchestrate's does: Arg is
// their rows.
func (p cbPlayers) DropAll() {
	var rows []string
	for _, pl := range soak.Players(cbPlan()) {
		if !slices.Contains(soak.HeldRows(), pl.Row) {
			rows = append(rows, pl.Row)
		}
	}
	p.w.calls.Record(cbCall{At: p.w.clock.Now(), What: "drop", Arg: strings.Join(rows, " ")})
}

func (p cbPlayers) Burst(ctx context.Context, perProtocol int, hold time.Duration) (ok, failed int) {
	w := p.w
	w.calls.Record(cbCall{At: w.clock.Now(), What: "burst", N: perProtocol, D: hold})
	_ = w.clock.Sleep(ctx, hold)
	w.mu.Lock()
	defer w.mu.Unlock()
	return 7*perProtocol - w.burstFailed, w.burstFailed
}

var errCBRefused = errors.New("the fake server refuses the session")

func (p cbPlayers) Hold(ctx context.Context, row, token string, d time.Duration) error {
	w := p.w
	now := w.clock.Now()
	w.calls.Record(cbCall{At: now, What: "hold", Name: row, Arg: token, D: d})
	w.mu.Lock()
	tokenID, minted := w.tokens[token]
	if !minted || w.noHold || now.Before(w.held[tokenID]) {
		w.mu.Unlock()
		return errCBRefused
	}
	w.nextID++
	id := "victim-" + strconv.Itoa(w.nextID)
	w.victims[id] = tokenID
	w.mu.Unlock()
	err := w.clock.Sleep(ctx, d)
	w.mu.Lock()
	delete(w.victims, id)
	w.mu.Unlock()
	return err
}

func (p cbPlayers) WrapIn(stream string) float64 {
	w := p.w
	w.mu.Lock()
	f := w.wrapIn
	w.mu.Unlock()
	if f == nil {
		return -1
	}
	return f(stream, w.clock.Now())
}

// playAs answers as the policy soak-rules would, or as the test says.
func (w *cbWorld) playAs(_ context.Context, stream, agent string) (int, error) {
	w.calls.Record(cbCall{At: w.clock.Now(), What: "play-as", Name: stream, Arg: agent})
	denied := w.policy("soak-rules").DenyUserAgents
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.playStatus != 0:
		return w.playStatus, nil
	case slices.Contains(denied, agent):
		return 403, nil
	}
	return 200, nil
}

// options are the options of a scheduler on this world, at a speed.
func (w *cbWorld) options(speed float64) Options {
	return Options{
		Plan:    cbPlan(),
		Editor:  NewClient(w.api.URL, soak.User(soaktest.Editor)),
		Viewer:  NewClient(w.api.URL, soak.User(soaktest.Viewer)),
		Sources: cbSources{w}, Players: cbPlayers{w},
		Streams: cbStreams(), Templates: cbTemplates(), Policies: cbPolicies(),
		ShortKbps: cbShortKbps,
		Marks:     [2][]byte{[]byte("image-a"), []byte("image-b")},
		PlayAs:    w.playAs,
		Fill:      w.fill, PlayRTSPS: w.playRTSPS, LogBytes: w.logBytes, SignCLI: w.signCLI, PlayTS: w.playTS,
		Record: w.recorded.Record,
		Speed:  speed,
		Clock:  w.clock,
	}
}

// start runs a scheduler until the test ends, and returns once it has read
// its state and every row waits for its slot.
func (w *cbWorld) start(o Options) *Scheduler {
	w.t.Helper()
	s := NewScheduler(o)
	done := make(chan error, 1)
	go func() { done <- s.Run(w.ctx) }()
	w.t.Cleanup(func() {
		w.cancel()
		select {
		case err := <-done:
			require.ErrorIs(w.t, err, context.Canceled)
		case <-time.After(30 * time.Second):
			w.t.Error("the scheduler did not end with its context")
		}
	})
	// Before Run has begun nothing runs and nothing waits, which is rest too.
	require.Eventually(w.t, func() bool { n, _ := s.crew.busy(); return n > 0 }, 30*time.Second, 50*time.Microsecond)
	w.settle(s)
	return s
}

// settle waits until every goroutine of the scheduler waits: for the clock,
// for a lock, or for another one. A handler of the fake server that sleeps
// on the clock stands for the goroutine that waits for its answer.
func (w *cbWorld) settle(s *Scheduler) {
	w.t.Helper()
	late := time.Now().Add(60 * time.Second)
	for i := 0; ; i++ {
		busy, moves := s.crew.busy()
		waiting := w.clock.Waiting()
		_, again := s.crew.busy()
		if moves == again && busy == waiting {
			return
		}
		if time.Now().After(late) {
			w.t.Fatalf("the scheduler did not come to rest: %d goroutines run or sleep, %d timers wait", busy, waiting)
		}
		if i < 100 {
			runtime.Gosched()
		} else {
			time.Sleep(20 * time.Microsecond)
		}
	}
}

// advance moves the fake clock by d, from timer to timer, and lets the
// scheduler come to rest at each. beat, when set, is called at every quiet
// beat on the way, the heartbeat at second :20 of a minute.
func (w *cbWorld) advance(s *Scheduler, d time.Duration, beat func(now time.Time)) {
	w.t.Helper()
	end := w.clock.Now().Add(d)
	for {
		w.settle(s)
		now := w.clock.Now()
		if beat != nil && now.Second() == 20 && now.Nanosecond() == 0 {
			beat(now)
		}
		if !now.Before(end) {
			return
		}
		to := end
		if next, ok := w.clock.Next(); ok && next.Before(to) {
			to = next
		}
		if beat != nil {
			if q := schedNext(now, time.Minute, 20*time.Second); q.Before(to) {
				to = q
			}
		}
		w.clock.Advance(to.Sub(now))
	}
}

// events are the recorded events of a kind and a row, in order; "" is any.
func (w *cbWorld) events(kind soak.EventKind, row string) []soak.Event {
	var out []soak.Event
	for _, r := range w.recorded.All() {
		if e := r.Event; e != nil && (kind == "" || e.Kind == kind) && (row == "" || e.Row == row) {
			out = append(out, *e)
		}
	}
	return out
}

// requests are the requests that reached the fake server so far, as
// "METHOD path", those of a method only; "" is any.
func (w *cbWorld) requests(method string) []string {
	var out []string
	for _, r := range w.api.Requests() {
		if method == "" || r.Method == method {
			out = append(out, r.Method+" "+r.Path)
		}
	}
	return out
}

// called are the calls of the fake load of one kind.
func (w *cbWorld) called(what string) []cbCall {
	return slices.DeleteFunc(w.calls.All(), func(c cbCall) bool { return c.What != what })
}

// cbStarts are the times of a row's op events that start an operation: of
// its op events, every other one from the first.
func cbStarts(ops []soak.Event) []time.Time {
	var out []time.Time
	for i := 0; i < len(ops); i += 2 {
		out = append(out, ops[i].At)
	}
	return out
}

// scheduler is a scheduler on this world that has read its state and runs
// no row by itself: a test runs its operations one by one.
func (w *cbWorld) scheduler(o Options) *Scheduler {
	w.t.Helper()
	s := NewScheduler(o)
	require.NoError(w.t, s.LoadState(w.ctx))
	return s
}

// begin starts one operation of a row, as if it were due now.
func (w *cbWorld) begin(s *Scheduler, row string) *schedTask {
	w.t.Helper()
	return w.beginIn(w.ctx, s, row)
}

// beginIn is begin for an operation of a run that ends with ctx.
func (w *cbWorld) beginIn(ctx context.Context, s *Scheduler, row string) *schedTask {
	w.t.Helper()
	i := slices.IndexFunc(s.rows, func(r schedRow) bool { return r.ID == row })
	require.GreaterOrEqual(w.t, i, 0, "the scheduler does not run %s", row)
	return s.crew.spawn(func() { s.operate(ctx, s.rows[i]) })
}

// drive moves the fake clock from timer to timer until the tasks have
// ended.
func (w *cbWorld) drive(s *Scheduler, tasks ...*schedTask) {
	w.t.Helper()
	late := time.Now().Add(60 * time.Second)
	for {
		w.settle(s)
		if !slices.ContainsFunc(tasks, func(t *schedTask) bool {
			select {
			case <-t.ended:
				return false
			default:
				return true
			}
		}) {
			return
		}
		next, ok := w.clock.Next()
		if !ok {
			// A sleeper whose context has ended counts as one that waits until
			// it has dropped its timer: it was no rest, so look again.
			require.True(w.t, time.Now().Before(late), "an operation waits for something that is no timer")
			time.Sleep(20 * time.Microsecond)
			continue
		}
		w.clock.Advance(next.Sub(w.clock.Now()))
		late = time.Now().Add(60 * time.Second)
	}
}

// operate runs one operation of a row to its end, its planned window
// included.
func (w *cbWorld) operate(s *Scheduler, row string) {
	w.t.Helper()
	w.drive(s, w.begin(s, row))
}

// cbPairs are the Expect and the Got of events, each as "expect>got".
func cbPairs(events []soak.Event) []string {
	if len(events) == 0 {
		return nil
	}
	out := make([]string, len(events))
	for i, e := range events {
		out[i] = e.Expect + ">" + e.Got
	}
	return out
}

// cbOps is the operations that each row runs in 24 hours.
var cbOps = map[string]int{
	"edit-outputs": 48, "edit-live": 24, "edit-timeout": 12, "edit-rebuild": 8, "template-rebuild": 24,
	"config-put": 144, "reload": 144, "session-kick": 96, "stream-churn": 24, "asset-refresh": 12, "runtime-churn": 96,
	"failover": 12, "storm": 4, "flap": 1,
	"sign-in": 48, "edit-meta": 24, "restart-stream": 24,
	"sign-in-revoke": 1, "player-limit": 1, "listener-move": 1, "log-level": 1, "cli-token": 1,
}

// overlaps counts what the locks of the streams keep from happening: two
// planned windows of one stream that are open at once, and a write of a
// stream while a planned window of it is open that did not open with that
// write's own operation.
func (w *cbWorld) overlaps() int {
	planned := w.events("planned", "")
	n := 0
	open := func(e soak.Event, stream string, at time.Time) bool {
		return slices.Contains(e.Streams, stream) && at.After(e.At) && at.Before(e.At.Add(e.Window))
	}
	for i, a := range planned {
		for _, b := range planned[i+1:] {
			for _, stream := range a.Streams {
				if a.Row != b.Row && slices.Contains(b.Streams, stream) && (open(a, stream, b.At) || open(b, stream, a.At) || a.At.Equal(b.At)) {
					n++
				}
			}
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, wr := range w.writes {
		stream, ok := strings.CutPrefix(wr.Path, "/api/v1/streams/")
		if !ok || strings.Contains(stream, "/") {
			continue
		}
		for _, e := range planned {
			if open(e, stream, wr.At) {
				n++
			}
		}
	}
	return n
}

// cbDay is one run of the schedule from midnight UTC at speed 1, the real
// windows and the real cadences, with what a heartbeat would read at each
// quiet beat.
type cbDay struct {
	w        *cbWorld
	beats    map[time.Time]soak.Sample
	inFlight int // at the end
}

// cbRunDay runs the schedule for d on a world that prepare has changed.
func cbRunDay(t *testing.T, d time.Duration, prepare func(*cbWorld)) *cbDay {
	t.Helper()
	day := &cbDay{w: cbNewWorld(t), beats: map[time.Time]soak.Sample{}}
	if prepare != nil {
		prepare(day.w)
	}
	s := day.w.start(day.w.options(1))
	day.w.advance(s, d, func(now time.Time) { day.beats[now] = day.w.sample(now) })
	day.inFlight = s.InFlight()
	return day
}

// cbTheDay is a day that nothing disturbs. The tests that read one share
// it: it is run once, by the first of them.
var cbTheDay struct {
	once sync.Once
	day  *cbDay
}

func cbPlainDay(t *testing.T) *cbDay {
	t.Helper()
	cbTheDay.once.Do(func() { cbTheDay.day = cbRunDay(t, 24*time.Hour, nil) })
	require.NotNil(t, cbTheDay.day, "the day's run failed in the test that made it")
	return cbTheDay.day
}

// cbOthers are the rows that the run itself starts, and whose sessions a
// heartbeat lists as long as the timetable says.
var cbOthers = []string{
	"churn-players", "conform-long", "decode-probe",
	"thumbnail", "watermark", "dvr", "dvr-ladder", "settings", "auth", "sign-ins", "policy", "docs", "console-read", "secret-scan",
}

// sample is what a heartbeat at now would read of the fake server: the
// names of its streams, the runtime ones included, and its play sessions,
// with those of the rows that the scheduler does not run.
func (w *cbWorld) sample(now time.Time) soak.Sample {
	out := soak.Sample{At: now, Sessions: map[string]int{}}
	for _, name := range w.names(now) {
		out.Streams = append(out.Streams, soak.StreamState{Name: name})
	}
	for _, se := range w.sessions() {
		if se["direction"] == "play" {
			out.Sessions[se["stream"]+"/"+se["output"]]++
		}
	}
	players := soak.Players(cbPlan())
	for _, c := range soak.Timetable() {
		if !slices.Contains(cbOthers, c.Row) {
			continue
		}
		start := schedNext(now.Add(-c.Every), c.Every, c.Offset) // the last one at or before now
		if now.Before(start.Add(c.Busy)) {
			// A churn window plays a row that a seeded generator draws, the
			// others take the rows in turn.
			turn := int(start.Unix() / int64(c.Every/time.Second))
			if c.Row == "churn-players" {
				turn = rand.New(rand.NewPCG(7, uint64(start.Unix()))).IntN(len(players))
			}
			p := players[turn%len(players)]
			out.Sessions[p.Stream+"/"+p.Output]++
		}
	}
	return out
}

// cbUnit is one unit of op-leak: an operation, or two in a row of a toggle
// row, which leave the state they found.
type cbUnit struct {
	row        string
	start, end time.Time
}

// units are the units of the rows that op-leak judges, from the recorded op
// events, with the share of each row's that are valid: the two quiet beats
// around the unit agree, and no planned window is open at either. A unit
// whose beats the run does not hold is not counted.
func (d *cbDay) units(t *testing.T) (shares map[string]float64, count map[string]int) {
	t.Helper()
	var units []cbUnit
	for _, row := range []string{"config-put", "reload", "session-kick", "stream-churn", "runtime-churn", "sign-in", "restart-stream"} {
		ops := d.w.events("op", row)
		for i := 0; i+1 < len(ops); i += 2 {
			units = append(units, cbUnit{row, ops[i].At, ops[i+1].At})
		}
	}
	for _, row := range []string{"edit-outputs", "edit-live", "edit-meta", "template-rebuild"} {
		ops := d.w.events("op", row)
		for i := 0; i+3 < len(ops); i += 2 { // from every operation, so in both pairings
			units = append(units, cbUnit{row, ops[i].At, ops[i+3].At})
		}
	}
	planned := d.w.events("planned", "")
	clear := func(beat time.Time) bool {
		return !slices.ContainsFunc(planned, func(e soak.Event) bool {
			return !beat.Before(e.At) && beat.Before(e.At.Add(e.Window))
		})
	}
	valid := map[string]int{}
	shares, count = map[string]float64{}, map[string]int{}
	for _, u := range units {
		before := schedNext(u.start.Add(-time.Minute), time.Minute, 20*time.Second)
		if !before.Before(u.start) {
			before = before.Add(-time.Minute)
		}
		after := schedNext(u.end.Add(time.Minute-1), time.Minute, 20*time.Second)
		require.True(t, soak.QuietBeat(before) && soak.QuietBeat(after))
		require.True(t, before.Before(u.start) && !after.Before(u.end.Add(time.Minute)))
		a, first := d.beats[before]
		b, last := d.beats[after]
		if !first || !last {
			continue
		}
		count[u.row]++
		if soak.EndsAgree(a, b) && clear(before) && clear(after) {
			valid[u.row]++
		}
	}
	for row, n := range count {
		shares[row] = float64(valid[row]) / float64(n)
	}
	return shares, count
}

func TestScheduleOrder(t *testing.T) {
	day := cbPlainDay(t) // 24 h at speed 1
	w := day.w
	for row, n := range cbOps {
		require.Len(t, w.events("op", row), 2*n, row)
	}
	count := func(request string) int {
		return len(slices.DeleteFunc(w.requests(""), func(r string) bool { return r != request }))
	}
	require.Equal(t, 144+24+1+3+2, count("PUT /api/v1/config"), "config-put, template-rebuild, sign-in-revoke, listener-move and log-level")
	require.Equal(t, 144+2, count("POST /api/v1/reload"), "reload and log-level")
	require.Equal(t, 24, count("PUT /api/v1/streams/s-rtmp"))
	require.Equal(t, 24, count("POST /api/v1/streams/s-churn/restart"))
	require.Equal(t, 48+3, count("POST /api/v1/login"), "sign-in and sign-in-revoke")
	require.Zero(t, w.api.SignIns(), "each was signed out")
	require.Len(t, w.called("fill"), 2)
	require.Len(t, w.called("play-rtsps"), 6)
	require.Len(t, w.called("sign-cli"), 1)
	require.Len(t, w.called("play-ts"), 1)
	require.Equal(t, 48, count("PUT /api/v1/streams/s-srtl"))
	require.Equal(t, 48, count("PUT /api/v1/policies/soak-rules"))
	require.Equal(t, 24, count("PUT /api/v1/streams/s-vod"))
	require.Equal(t, 24, count("PUT /api/v1/streams/abr-sw"))
	require.Equal(t, 12, count("PUT /api/v1/streams/s-udp"))
	require.Equal(t, 8, count("PUT /api/v1/streams/s-httpts"))
	require.Equal(t, 4, count("PUT /api/v1/streams/abr-churn"), "at every second edit-rebuild")
	require.Equal(t, 24, count("DELETE /api/v1/streams/s-churn"))
	require.Equal(t, 48, count("PUT /api/v1/streams/s-churn"))
	require.Equal(t, 12, count("PUT /api/v1/assets/mark.png"))
	require.Equal(t, 96, count("POST /api/v1/streams/abr-sw/token"))
	require.Equal(t, 12, count("POST /api/v1/streams/s-fo/inputs/1/activate"))
	require.Equal(t, 12, count("POST /api/v1/streams/s-fo/inputs/0/activate"))
	require.Len(t, w.called("pause"), 12)
	require.Len(t, w.called("toggle"), 1)
	require.Len(t, w.called("run"), 96)
	require.Len(t, w.called("burst"), 4)
	require.Len(t, w.called("play-as"), 48)

	require.Zero(t, w.overlaps())
	require.Empty(t, w.events("planned", "config-put"), "it opens no window")
	require.Empty(t, w.events("planned", "reload"))
	for _, row := range []string{
		"edit-live", "edit-timeout", "edit-meta", "asset-refresh", "runtime-churn", "session-kick",
		"sign-in", "sign-in-revoke", "player-limit", "log-level", "cli-token",
	} {
		require.Empty(t, w.events("planned", row), row)
	}
	require.Empty(t, w.events("hold", ""), "nothing held it")
	for _, e := range append(w.events("edit", ""), w.events("check", "")...) {
		require.Equal(t, e.Expect, e.Got, "%s at %s", e.Row, e.At.Format(time.TimeOnly))
		require.NotEqual(t, "skipped", e.Got, e.Row)
	}
	require.Zero(t, day.inFlight)
}

// TestScheduleWordsAreKnown: every word that a day of the schedule
// records is one of soak.Words, or a status.
func TestScheduleWordsAreKnown(t *testing.T) {
	w := cbPlainDay(t).w
	kinds := map[soak.EventKind]bool{}
	for _, e := range w.events("", "") {
		kinds[e.Kind] = true
		require.Contains(t, soak.Words(), string(e.Kind))
		for _, word := range []string{e.Expect, e.Got} {
			_, err := strconv.Atoi(word)
			require.True(t, word == "" || err == nil || slices.Contains(soak.Words(), word), "%s of %s", word, e.Row)
		}
		for _, stream := range e.Streams {
			require.Contains(t, cbStreamNames, stream)
		}
		require.Empty(t, e.Target)
		require.False(t, e.At.IsZero())
	}
	require.Equal(t, map[soak.EventKind]bool{"op": true, "planned": true, "edit": true, "check": true, "active-input": true, "storm": true}, kinds)
	for _, r := range w.recorded.All() {
		require.Equal(t, "event", r.Kind)
		require.NotNil(t, r.Event)
	}
	// And those that a clean day does not record.
	for _, word := range append(slices.Clone(schedApplied), "ok", "failed", "timeout", "listed", "reaped", "missing", "refused",
		"played", "no-session", "pinned", "cleared", "failback", "paced", "other", "error", "wrap", "recovery", "hold",
		"skipped", "differs", "parse", "closed", "open", "quiet", "lines", "info", "warn", "restarted", "metadata") {
		require.Contains(t, soak.Words(), word)
	}
}

func TestNoWrongPasswords(t *testing.T) {
	requests := cbPlainDay(t).w.api.Requests()
	require.Greater(t, len(requests), 5000)
	refused := 0
	for _, r := range requests {
		if r.Bearer { // a sign-in's token is no password, and its refusal no failed login
			require.Contains(t, []string{"/api/v1/me", "/api/v1/logout"}, r.Path)
			if r.Status == http.StatusUnauthorized {
				refused++
			}
			continue
		}
		// The failed-login limiter is keyed by the client's address: one wrong
		// password too many would lock the soak itself out.
		require.NotEqual(t, http.StatusUnauthorized, r.Status, "%s %s", r.Method, r.Path)
		require.Less(t, r.Status, 400, "%s %s", r.Method, r.Path)
		want := soaktest.Viewer.Name
		if r.Method != http.MethodGet || r.Path == "/api/v1/config" {
			want = soaktest.Editor.Name // every write, and the config's text
		}
		if r.Path == "/api/v1/login" && r.User == soaktest.Viewer.Name {
			continue // a sign-in of its own
		}
		require.Equal(t, want, r.User, "%s %s", r.Method, r.Path)
	}
	require.Equal(t, 48+1, refused, "signed out, and revoked")
}

func TestScheduleOpWindowsClear(t *testing.T) {
	judged := []string{
		"config-put", "reload", "session-kick", "stream-churn", "runtime-churn", "sign-in", "restart-stream",
		"edit-outputs", "edit-live", "edit-meta", "template-rebuild",
	}
	check := func(day *cbDay, what string) map[string]float64 {
		shares, count := day.units(t)
		require.Len(t, shares, len(judged))
		for _, row := range judged {
			t.Logf("%s: %s has %.1f%% of its %d units valid", what, row, 100*shares[row], count[row])
			require.GreaterOrEqual(t, shares[row], 0.8, row)
			// All of the day's units but those that cross its ends.
			units := cbOps[row]
			if slices.Contains([]string{"edit-outputs", "edit-live", "edit-meta", "template-rebuild"}, row) {
				units--
			}
			require.GreaterOrEqual(t, count[row], units-2, row)
		}
		return shares
	}
	day := cbPlainDay(t)
	require.Len(t, day.beats, 24*60)
	for row, share := range check(day, "a clean day") {
		// The timetable is built for all of them, and the fake adds nothing.
		require.InDelta(t, 1, share, 0, row)
	}

	// One failover held for 6 minutes by a wrap runs where the timetable has
	// other rows: what it costs them stays within the allowance.
	due := cbT0.Add(15*time.Minute + 30*time.Second)
	wrap := due.Add(179 * time.Second) // near when the failover is due, and for 180 s after it
	held := cbRunDay(t, 24*time.Hour, func(w *cbWorld) {
		w.wrapIn = func(stream string, now time.Time) float64 {
			switch {
			case stream != "s-fo" || now.After(wrap.Add(time.Hour)):
				return -1
			case now.Before(wrap):
				return wrap.Sub(now).Seconds()
			}
			return schedWrapPeriod - now.Sub(wrap).Seconds()
		}
	})
	holds := held.w.events("hold", "")
	require.Len(t, holds, 1)
	require.Equal(t, soak.Event{At: due.Add(6 * time.Minute), Row: "failover", Kind: "hold", Got: "wrap", Value: 360}, holds[0])
	shares := check(held, "a failover held for 6 min")
	lost := 0
	for _, share := range shares {
		if share < 1 {
			lost++
		}
	}
	require.Positive(t, lost, "the held failover's window covers beats of other rows")
	require.Zero(t, held.w.overlaps())
}

func TestSpeedScalesCadenceNotBounds(t *testing.T) {
	w := cbNewWorld(t)
	s := w.start(w.options(60))
	w.advance(s, 2*time.Minute, nil) // two hours of the timetable
	pauses := w.called("pause")
	require.Len(t, pauses, 1)
	require.Equal(t, cbT0.Add(15500*time.Millisecond), pauses[0].At, ":15:30, 60 times sooner")
	require.Equal(t, 3*time.Second, pauses[0].D)
	planned := w.events("planned", "failover")
	require.Len(t, planned, 1)
	require.Equal(t, (3+45+45)*time.Second, planned[0].Window, "the pause, the fail-back's bound and the manual switch")
	require.Equal(t, []string{"s-fo", "s-vod"}, planned[0].Streams)

	// A publisher runs 4 s, and every other time is as at speed 1: the server
	// reaps its stream 35 s later, so the row runs at every third slot of 15 s.
	runs := w.called("run")
	require.Len(t, runs, 3)
	for i, run := range runs {
		require.Equal(t, 4*time.Second, run.D)
		require.Equal(t, cbT0.Add(500*time.Millisecond+time.Duration(i)*45*time.Second), run.At)
	}
	require.InDelta(t, 35, w.events("op", "runtime-churn")[1].Value, 0)
	require.Equal(t, 52*time.Second, w.events("planned", "stream-churn")[0].Window)
	require.Equal(t, 30*time.Second, w.events("planned", "edit-outputs")[0].Window)
	require.Len(t, cbStarts(w.events("op", "config-put")), 12, "every 10 s")
	for _, e := range w.events("edit", "") {
		require.Equal(t, e.Expect, e.Got, e.Row)
	}
}

func TestScheduleStartsOnTheGrid(t *testing.T) {
	fast := cbNewWorld(t)
	s := fast.start(fast.options(60))
	fast.advance(s, 11*time.Minute, nil) // eleven hours of the timetable
	for speed, w := range map[float64]*cbWorld{1: cbPlainDay(t).w, 60: fast} {
		for _, line := range soak.Timetable() {
			if _, mine := schedRuns[line.Row]; !mine {
				continue
			}
			every, offset := time.Duration(float64(line.Every)/speed), time.Duration(float64(line.Offset)/speed)
			starts := cbStarts(w.events("op", line.Row))
			require.NotEmpty(t, starts, "%s at speed %v", line.Row, speed)
			for _, at := range starts {
				require.Equal(t, offset, at.Sub(cbT0)%every, "%s at speed %v", line.Row, speed)
				if speed == 1 {
					require.Equal(t, 30, at.Second(), line.Row)
					require.Zero(t, at.Nanosecond(), line.Row)
				}
			}
			if speed == 1 {
				require.Len(t, starts, int(24*time.Hour/line.Every), line.Row)
				require.Equal(t, cbT0.Add(offset), starts[0], line.Row)
			}
		}
	}
}

func TestSchedulerHoldsNearWrap(t *testing.T) {
	due := cbT0.Add(15*time.Minute + 30*time.Second) // the failover's slot
	wrap := due.Add(120 * time.Second)
	w := cbNewWorld(t)
	w.wrapIn = func(stream string, now time.Time) float64 {
		switch {
		case stream != "s-fo":
			return -1
		case now.Before(wrap):
			return wrap.Sub(now).Seconds()
		}
		return schedWrapPeriod - now.Sub(wrap).Seconds()
	}
	s := w.start(w.options(1))
	w.advance(s, 30*time.Minute, nil)
	starts := cbStarts(w.events("op", "failover"))
	require.Equal(t, []time.Time{wrap.Add(180 * time.Second)}, starts, "180 s after the wrap, which is a second :30")
	holds := w.events("hold", "")
	require.Len(t, holds, 1)
	require.Equal(t, soak.Event{At: starts[0], Row: "failover", Kind: "hold", Got: "wrap", Value: 300}, holds[0])
	require.Equal(t, starts[0], w.called("pause")[0].At)

	// A wrap that ends off the grid: the operation starts at the next second
	// :30.
	wrap = due.Add(100 * time.Second)
	w = cbNewWorld(t)
	w.wrapIn = func(stream string, now time.Time) float64 {
		if stream != "s-fo" || !now.Before(wrap) {
			return -1
		}
		return wrap.Sub(now).Seconds()
	}
	s = w.start(w.options(1))
	w.advance(s, 20*time.Minute, nil)
	holds = w.events("hold", "")
	require.Len(t, holds, 1)
	require.Equal(t, due.Add(120*time.Second), holds[0].At)
	require.InDelta(t, 120, holds[0].Value, 0)

	// A time to the wrap that nobody knows holds nothing.
	w = cbNewWorld(t)
	w.wrapIn = func(string, time.Time) float64 { return -1 }
	s = w.start(w.options(1))
	w.advance(s, 16*time.Minute, nil)
	require.Equal(t, []time.Time{due}, cbStarts(w.events("op", "failover")))
	require.Empty(t, w.events("hold", ""))
}

func TestSchedulerHoldsInRecovery(t *testing.T) {
	w := cbNewWorld(t)
	o := w.options(1)
	from, to := cbT0.Add(time.Minute), cbT0.Add(9*time.Minute)
	o.Recovering = func() bool {
		now := w.clock.Now()
		return !now.Before(from) && now.Before(to)
	}
	s := w.start(o)
	w.advance(s, 13*time.Minute, nil)

	at := func(m, sec int) time.Time {
		return cbT0.Add(time.Duration(m)*time.Minute + time.Duration(sec)*time.Second)
	}
	for _, e := range w.events("op", "") {
		if e.Row == "runtime-churn" {
			continue
		}
		require.False(t, !e.At.Before(from) && e.At.Before(at(9, 30)), "%s at %s", e.Row, e.At.Format(time.TimeOnly))
	}
	// The publisher that started before the window ran to its end.
	churn := w.events("op", "runtime-churn")
	require.Len(t, churn, 2)
	require.Equal(t, at(0, 30), churn[0].At)
	require.Equal(t, "reaped", churn[1].Got)
	require.True(t, churn[1].At.After(from) && churn[1].At.Before(to))

	held := map[string]float64{"config-put": 480, "reload": 420, "edit-rebuild": 180, "edit-timeout": 120}
	holds := w.events("hold", "")
	require.Len(t, holds, len(held))
	for _, e := range holds {
		require.Equal(t, "recovery", e.Got)
		require.Equal(t, at(9, 30), e.At, e.Row)
		require.InDelta(t, held[e.Row], e.Value, 0, e.Row)
	}
	// Each ran once at 00:09:30, and then at its own next slot.
	next := map[string]time.Time{"config-put": at(11, 30), "reload": at(12, 30)}
	for row := range held {
		starts := cbStarts(w.events("op", row))
		require.Equal(t, at(9, 30), starts[0], row)
		if slot, ok := next[row]; ok {
			require.Equal(t, []time.Time{at(9, 30), slot}, starts, row)
		} else {
			require.Len(t, starts, 1, row)
		}
	}
	require.Equal(t, []time.Time{at(9, 30)}, cbStarts(w.events("op", "session-kick")), "its own slot: it did not wait")
	for _, e := range w.events("edit", "") {
		require.Equal(t, e.Expect, e.Got, e.Row)
	}
}

// TestScheduleSerializesAStream: two rows that touch one stream never run
// at once, and a row keeps its streams through its planned window.
func TestScheduleSerializesAStream(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	begin := w.clock.Now()
	failover := w.begin(s, "failover") // s-fo and s-vod, for 270 s
	w.settle(s)
	w.clock.Advance(10 * time.Second)
	w.settle(s)
	live := w.begin(s, "edit-live") // abr-sw and s-vod
	storm := w.begin(s, "storm")    // every stream
	w.settle(s)
	require.Equal(t, 3, s.InFlight())
	w.drive(s, failover, live, storm)
	require.Zero(t, s.InFlight())

	// Both began at their time, and wrote after the failover's window.
	require.Equal(t, begin.Add(10*time.Second), w.events("op", "edit-live")[0].At)
	w.mu.Lock()
	var vod time.Time
	for _, wr := range w.writes {
		if wr.Path == "/api/v1/streams/s-vod" {
			vod = wr.At
		}
	}
	w.mu.Unlock()
	require.False(t, vod.Before(begin.Add(270*time.Second)), "the edit of s-vod waited for the failover's window")
	burst := w.called("burst")
	require.Len(t, burst, 1)
	require.False(t, burst[0].At.Before(begin.Add(270*time.Second)))
	require.Zero(t, w.overlaps())
	every := slices.Clone(cbStreamNames)
	slices.Sort(every)
	require.Equal(t, every, w.events("planned", "storm")[0].Streams)
}

// TestScheduleHoldsAfterItsLocks: an operation that waited for its streams
// asks again whether anything holds it, and waits that out without them.
func TestScheduleHoldsAfterItsLocks(t *testing.T) {
	w := cbNewWorld(t)
	o := w.options(1)
	begin := w.clock.Now()
	at := func(d time.Duration) time.Time { return begin.Add(d) }
	o.Recovering = func() bool { // opens in the failover's window, and outlives it
		now := w.clock.Now()
		return !now.Before(at(time.Minute)) && now.Before(at(6*time.Minute))
	}
	s := w.scheduler(o)
	failover := w.begin(s, "failover") // keeps s-fo and s-vod for 270 s
	w.settle(s)
	w.clock.Advance(30 * time.Second)
	storm := w.begin(s, "storm") // due before the recovery window opens
	w.drive(s, failover, storm)
	require.Equal(t, at(30*time.Second), w.events("op", "storm")[0].At)
	require.Equal(t, at(6*time.Minute+30*time.Second), w.called("drop")[0].At, "the next second :30 after the recovery window")
	require.Equal(t, []soak.Event{
		{At: at(6*time.Minute + 30*time.Second), Row: "storm", Kind: "hold", Got: "recovery", Value: 120},
	}, w.events("hold", ""))
	require.Zero(t, s.InFlight())

	// It keeps none of its streams meanwhile, and a run that ends then ends
	// the wait.
	w = cbNewWorld(t)
	o = w.options(1)
	begin = w.clock.Now()
	near := func(stream string, now time.Time) float64 { // a wrap comes near abr-nv in the failover's window
		if stream == "abr-nv" && now.After(begin.Add(time.Minute)) {
			return 60
		}
		return -1
	}
	w.wrapIn = near
	s = w.scheduler(o)
	failover = w.begin(s, "failover")
	w.settle(s)
	ended, end := context.WithCancel(context.Background())
	storm = w.beginIn(ended, s, "storm")
	w.drive(s, failover)
	w.operate(s, "edit-timeout") // s-udp, which the storm would have
	require.Empty(t, w.called("drop"))
	end()
	w.drive(s, storm)
	require.Empty(t, w.called("drop"))
	require.Len(t, w.events("", "storm"), 1)
}

// TestConfigLock: whatever writes the config waits for one that stands
// between its read and its write. In each case the request named is the
// first of its row that needs the lock, so that no other one waits for it.
func TestConfigLock(t *testing.T) {
	for _, c := range []struct {
		row, first string
		without    string // a stream that the options do not have
	}{
		{row: "stream-churn", first: "DELETE /api/v1/streams/s-churn"},
		{row: "edit-timeout", first: "PUT /api/v1/streams/s-udp"},
		{row: "edit-outputs", first: "PUT /api/v1/policies/soak-rules", without: "s-srtl"},
		{row: "reload", first: "POST /api/v1/reload"},
		{row: "template-rebuild", first: "PUT /api/v1/config"}, // the second one: its read must wait too
	} {
		w := cbNewWorld(t)
		o := w.options(1)
		o.Streams = slices.DeleteFunc(o.Streams, func(d spec.Stream) bool { return d.Name == c.without })
		s := w.scheduler(o)
		w.mu.Lock()
		w.delay = 200 * time.Millisecond // of each write, on the fake clock
		reached, release := make(chan struct{}), make(chan struct{})
		var once sync.Once
		w.before["GET /api/v1/config"] = func() {
			once.Do(func() {
				close(reached)
				<-release
			})
		}
		w.mu.Unlock()

		put := w.begin(s, "config-put")
		<-reached // config-put stands between its read and its write
		due := w.begin(s, c.row)
		parked := assert.Eventually(t, func() bool {
			s.crew.mu.Lock()
			defer s.crew.mu.Unlock()
			return s.crew.parked == 1
		}, 10*time.Second, 100*time.Microsecond, "%s waits for the config", c.row)
		close(release)
		require.True(t, parked)
		w.drive(s, put, due)

		writes := w.requests("")
		writes = slices.DeleteFunc(writes, func(r string) bool { return strings.HasPrefix(r, "GET ") })
		require.Equal(t, []string{"PUT /api/v1/config", c.first}, writes[:2], c.row)
		for _, r := range w.api.Requests() {
			require.NotEqual(t, http.StatusPreconditionFailed, r.Status, c.row)
		}
		edits := slices.DeleteFunc(w.events("edit", ""), func(e soak.Event) bool {
			return c.without != "" && slices.Equal(e.Streams, []string{c.without}) // the document that is not there
		})
		require.GreaterOrEqual(t, len(edits), 2, c.row)
		for _, e := range edits {
			require.Equal(t, e.Expect, e.Got, "%s with %s", e.Row, c.row)
		}
	}

	// A 412 for another reason, another writer's edit: recorded, and not
	// tried again.
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	w.mu.Lock()
	w.refuse["PUT /api/v1/config"] = http.StatusPreconditionFailed
	w.mu.Unlock()
	w.operate(s, "config-put")
	require.Equal(t, []string{"unchanged>http-4xx"}, cbPairs(w.events("edit", "config-put")))
	require.Equal(t, []string{"PUT /api/v1/config"}, w.requests(http.MethodPut))
}

func TestOpEventsBracket(t *testing.T) {
	// s-srtl's output is on, so that edit-outputs starts from on/a.
	w := cbNewWorld(t, func(streams []spec.Stream, _ []spec.Policy) {
		for i := range streams {
			if streams[i].Name == "s-srtl" {
				streams[i].Outputs.HTTPTS = true
			}
		}
	})
	s := w.scheduler(w.options(1))
	for _, row := range []string{"config-put", "edit-live", "edit-outputs", "edit-timeout", "edit-rebuild", "template-rebuild", "asset-refresh"} {
		for range 4 {
			before := w.clock.Now()
			w.operate(s, row)
			require.Zero(t, s.InFlight())
			ops := w.events("op", row)
			require.Equal(t, before, ops[len(ops)-2].At, "%s starts when it is due", row)
		}
	}
	kinds := ""
	for _, e := range w.events("", "config-put") {
		kinds += string(e.Kind) + " "
	}
	require.Equal(t, "op edit op op edit op op edit op op edit op ", kinds)
	states := func(row string) (from, to []string) {
		for i, e := range w.events("op", row) {
			if i%2 == 0 {
				require.Empty(t, e.Got)
				from = append(from, e.Expect)
			} else {
				require.Empty(t, e.Expect)
				to = append(to, e.Got)
			}
		}
		return from, to
	}
	for row, want := range map[string][2][]string{
		"edit-live":        {{"en", "vi", "en", "vi"}, {"vi", "en", "vi", "en"}},
		"edit-outputs":     {{"on/a", "off/b", "on/a", "off/b"}, {"off/b", "on/a", "off/b", "on/a"}},
		"edit-timeout":     {{"10", "12", "10", "12"}, {"12", "10", "12", "10"}},
		"edit-rebuild":     {{"both/300", "video/300", "both/320", "video/320"}, {"video/300", "both/320", "video/320", "both/300"}},
		"template-rebuild": {{"10", "20", "10", "20"}, {"20", "10", "20", "10"}},
		"asset-refresh":    {{"a", "b", "a", "b"}, {"b", "a", "b", "a"}},
	} {
		from, to := states(row)
		require.Equal(t, want[0], from, row)
		require.Equal(t, want[1], to, row)
	}
	// A row with no state has none in its events.
	for _, e := range w.events("op", "config-put") {
		require.Empty(t, e.Expect+e.Got)
	}
	for _, e := range w.events("edit", "") {
		require.Equal(t, e.Expect, e.Got, e.Row)
	}
	// What the server holds is what the last state says.
	got := w.stream("s-httpts")
	require.Empty(t, got.Layout)
	got = w.stream("abr-churn")
	require.Equal(t, 300, got.Transcode.Renditions[0].BitrateKbps)
	got = w.stream("s-udp")
	require.Equal(t, 10, got.Inputs[0].TimeoutSec)
	require.Equal(t, "image-a", w.mark())

	// A refused edit leaves the state it started from.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	w.mu.Lock()
	w.refuse["PUT /api/v1/streams/{name}"] = http.StatusInternalServerError
	w.mu.Unlock()
	w.operate(s, "edit-live")
	ops := w.events("op", "edit-live")
	require.Len(t, ops, 2)
	require.Equal(t, "en", ops[0].Expect)
	require.Equal(t, "en", ops[1].Got)
	require.Equal(t, "en", s.AudioLanguage("s-vod"))
	// The watermark's text follows the language in force, so it stayed too.
	require.Equal(t, []string{"live>http-5xx"}, cbPairs(w.events("edit", "edit-live")))
	require.Equal(t, []string{"PUT /api/v1/streams/s-vod"}, w.requests(http.MethodPut))
	w.operate(s, "edit-live")
	require.Equal(t, "vi", w.events("op", "edit-live")[3].Got)
	require.Equal(t, []string{"live>live", "live>live"}, cbPairs(w.events("edit", "edit-live")[1:]))
	text := w.stream("abr-sw")
	require.Equal(t, "soak-vi", text.Transcode.Watermark.Text)
}

// cbEarlyClock is a clock whose sleeps end early, as a timer does on a host
// whose wall clock runs slower than its monotonic one.
type cbEarlyClock struct {
	*fakeClock
	early time.Duration
}

func (c *cbEarlyClock) Sleep(ctx context.Context, d time.Duration) error {
	if d > c.early {
		d -= c.early
	}
	return c.fakeClock.Sleep(ctx, d)
}

// cbSuspendClock is the clock of a host that can be suspended: its wall time
// goes on meanwhile, and its timers stand still.
type cbSuspendClock struct {
	*fakeClock
	slept atomic.Int64
}

func (c *cbSuspendClock) Now() time.Time {
	return c.fakeClock.Now().Add(time.Duration(c.slept.Load()))
}

// TestScheduleSurvivesASuspend: after a suspend, each row that had a slot
// in it runs once, on the first seconds :30, and from then on every row
// runs at its own slots.
func TestScheduleSurvivesASuspend(t *testing.T) {
	w := cbNewWorld(t)
	clock := &cbSuspendClock{fakeClock: w.clock}
	o := w.options(1)
	o.Clock = clock
	s := w.start(o)
	w.advance(s, 5*time.Minute+20*time.Second, nil)
	require.Zero(t, s.InFlight())
	suspended := clock.Now()
	clock.slept.Store(int64(7*time.Hour + 21*time.Minute))
	woke := clock.Now() // 07:26:20
	w.advance(s, 3*time.Hour, nil)

	for _, r := range s.rows {
		var after []time.Time
		for _, at := range cbStarts(w.events("op", r.ID)) {
			if at.After(suspended) {
				after = append(after, at)
			}
		}
		if schedNext(suspended, r.every, r.offset).Before(woke) {
			require.NotEmpty(t, after, r.ID)
			require.Equal(t, 30, after[0].Second(), r.ID)
			require.Less(t, after[0].Sub(woke), 2*time.Minute, "%s made up for its slots late", r.ID)
			if after[0] != schedNext(after[0].Add(-1), r.every, r.offset) {
				after = after[1:]
			}
		}
		for _, at := range after {
			require.Equal(t, schedNext(at.Add(-1), r.every, r.offset), at, "%s started off its slots", r.ID)
		}
		// Of its slots since, it missed none but one that its late operation ran
		// into.
		slots := 0
		for at := schedNext(woke.Add(10*time.Minute), r.every, r.offset); at.Before(clock.Now()); at = at.Add(r.every) {
			require.Contains(t, after, at, "%s", r.ID)
			slots++
		}
		if r.every <= 2*time.Hour {
			require.Positive(t, slots, r.ID)
		}
	}
	require.Zero(t, w.overlaps())

	// A host that is suspended in the last wait before the grid goes on to
	// the grid all the same.
	w = cbNewWorld(t)
	clock = &cbSuspendClock{fakeClock: w.clock}
	s = NewScheduler(Options{Clock: clock})
	done := make(chan error, 1)
	go func() { done <- s.toGrid(context.Background()) }()
	w.clock.BlockUntil(t, 1)
	clock.slept.Store(int64(time.Hour + 17*time.Second))
	for range 2 { // to 01:00:47, then to 01:01:30
		w.clock.BlockUntil(t, 1)
		next, ok := w.clock.Next()
		require.True(t, ok)
		w.clock.Advance(next.Sub(w.clock.Now()))
	}
	require.NoError(t, <-done)
	require.Equal(t, cbT0.Add(time.Hour+90*time.Second), clock.Now())
}

// cbAsleep is the time t as a host shows it that was suspended for d before
// it: its wall time went on, and its monotonic reading did not. Only a
// suspend makes such a pair, and package time has no way to; t must be from
// time.Now, which has both readings.
func cbAsleep(t time.Time, d time.Duration) time.Time {
	t = t.Add(d) // which moves both
	(*struct {
		wall uint64
		ext  int64 // the monotonic reading
		loc  *time.Location
	})(unsafe.Pointer(&t)).ext -= int64(d)
	return t
}

// cbTwoClock is a clock whose times have a monotonic reading, as the host's
// have, one that stood still while the host slept.
type cbTwoClock struct{ cbSuspendClock }

func (c *cbTwoClock) Now() time.Time {
	return cbAsleep(c.fakeClock.Now(), time.Duration(c.slept.Load()))
}

// TestSleepUntilIsWallTime: a target that was reckoned from the clock, as
// the close of a planned window is, comes when the wall clock shows it,
// though the monotonic clock is a suspend behind.
func TestSleepUntilIsWallTime(t *testing.T) {
	clock := &cbTwoClock{cbSuspendClock{fakeClock: newFakeClock(time.Now())}}
	s := NewScheduler(Options{Clock: clock})
	begin := clock.Now()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.sleepUntil(ctx, begin.Add(10*time.Minute)) }()
	clock.BlockUntil(t, 1)
	clock.slept.Store(int64(time.Hour))
	require.Zero(t, clock.Now().Sub(begin), "the monotonic readings are the same")
	require.Equal(t, time.Hour, clock.Now().Round(0).Sub(begin.Round(0)), "an hour of wall time passed")
	clock.Advance(time.Minute) // the end of the sleep under way
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("it sleeps on, though the wall clock is past its target")
	}
}

// TestScheduleKeepsItsSlots: a wake that comes early, a wall clock that
// goes back and a host that slept past a slot each leave every operation on
// the grid, and none run twice.
func TestScheduleKeepsItsSlots(t *testing.T) {
	// A sleep that ends 100 ms early is slept out.
	clock := &cbEarlyClock{fakeClock: newFakeClock(cbT0), early: 100 * time.Millisecond}
	s := NewScheduler(Options{Clock: clock})
	at := cbT0.Add(time.Minute)
	woke := make(chan time.Time, 1)
	go func() {
		_ = s.sleepUntil(context.Background(), at)
		woke <- clock.Now()
	}()
	for range 2 { // the sleep that ends early, then the rest of it
		clock.BlockUntil(t, 1)
		next, ok := clock.Next()
		require.True(t, ok)
		clock.Advance(next.Sub(clock.Now()))
	}
	require.Equal(t, at, <-woke)

	// A wall clock that went back behind the slot that a row ran last: the
	// row's next slot is the one after it.
	w := cbNewWorld(t)
	s = NewScheduler(w.options(1))
	i := slices.IndexFunc(s.rows, func(r schedRow) bool { return r.ID == "config-put" })
	row := s.rows[i]
	first := cbT0.Add(90 * time.Second)
	require.Equal(t, first, s.slot(row, time.Time{}))
	w.clock.Advance(85 * time.Second) // 00:01:25, as if stepped back from after 00:01:30
	require.Equal(t, first.Add(10*time.Minute), s.slot(row, first))
	w.clock.Advance(10 * time.Second) // 00:01:35
	require.Equal(t, first.Add(10*time.Minute), s.slot(row, first))

	// A host that slept past two slots: their rows start together at the next
	// second :30, as after a hold, and record none.
	w = cbNewWorld(t)
	s = w.start(w.options(1))
	w.clock.Advance(107 * time.Second) // to 00:01:47, past 00:00:30 and 00:01:30
	w.advance(s, 2*time.Minute, nil)
	at = cbT0.Add(150 * time.Second)
	for _, row := range []string{"runtime-churn", "config-put", "reload"} {
		require.Equal(t, at, cbStarts(w.events("op", row))[0], row)
	}
	// A wake that is a few seconds late is the slot's still.
	w.clock.Advance(cbT0.Add(7*time.Minute + 35*time.Second).Sub(w.clock.Now())) // past 00:06:30 and 00:07:30
	w.advance(s, 2*time.Minute, nil)
	require.Equal(t, []time.Time{cbT0.Add(7*time.Minute + 35*time.Second)}, cbStarts(w.events("op", "edit-timeout")))
	require.Equal(t, []time.Time{cbT0.Add(8*time.Minute + 30*time.Second)}, cbStarts(w.events("op", "edit-rebuild")))
	require.Empty(t, w.events("hold", ""))
	for _, e := range w.events("edit", "") {
		require.Equal(t, e.Expect, e.Got, e.Row)
	}
}

func TestSchedNext(t *testing.T) {
	at := func(text string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, text)
		require.NoError(t, err)
		return v
	}
	for _, c := range []struct {
		now           string
		every, offset time.Duration
		want          string
	}{
		{"2026-12-15T00:00:00Z", 10 * time.Minute, 90 * time.Second, "2026-12-15T00:01:30Z"},
		{"2026-12-15T00:01:30Z", 10 * time.Minute, 90 * time.Second, "2026-12-15T00:11:30Z"}, // after now, never at it
		{"2026-12-15T00:01:29.999999999Z", 10 * time.Minute, 90 * time.Second, "2026-12-15T00:01:30Z"},
		{"2026-12-15T23:59:00Z", 24 * time.Hour, 4*time.Hour + 46*time.Minute + 30*time.Second, "2026-12-16T04:46:30Z"},
		{"2026-12-15T05:00:00Z", 6 * time.Hour, 3*time.Hour + 46*time.Minute + 30*time.Second, "2026-12-15T09:46:30Z"},
		{"2026-12-15T00:00:07.3Z", time.Second, 500 * time.Millisecond, "2026-12-15T00:00:07.5Z"},
		{"1969-12-31T23:59:59.2Z", time.Second, 500 * time.Millisecond, "1969-12-31T23:59:59.5Z"},
		{"1969-12-31T23:59:59.5Z", time.Second, 500 * time.Millisecond, "1970-01-01T00:00:00.5Z"},
		{"2026-12-15T00:00:00Z", 0, 0, "2026-12-15T00:00:00.000000001Z"}, // a cadence that the speed took to nothing
	} {
		require.Equal(t, at(c.want), schedNext(at(c.now), c.every, c.offset), c.now)
	}
}

// TestSchedulerRunsWhatIsActive: a row runs only when the plan has its
// streams and nothing skips it, and Run ends at once when the state cannot
// be read.
func TestSchedulerRunsWhatIsActive(t *testing.T) {
	ids := func(s *Scheduler) []string {
		out := make([]string, len(s.rows))
		for i, r := range s.rows {
			out[i] = r.ID
		}
		slices.Sort(out)
		return out
	}
	w := cbNewWorld(t)
	o := w.options(0)
	s := NewScheduler(o)
	require.InDelta(t, 1, s.speed, 0)
	all := ids(s)
	require.Len(t, all, 22)
	require.NotContains(t, all, "srt-rekey", "the packets of a session start it, and the run itself")

	o.Skip = []string{"storm", "flap"}
	o.Plan.Streams = slices.DeleteFunc(slices.Clone(cbStreamNames), func(name string) bool { return name == "abr-nv" })
	s = NewScheduler(o)
	require.Equal(t, slices.DeleteFunc(all, func(id string) bool { return id == "storm" || id == "flap" || id == "asset-refresh" }), ids(s))

	o = w.options(1)
	o.Clock, o.Record = nil, nil // the real clock, and nobody who listens
	s = NewScheduler(o)
	require.Equal(t, RealClock(), s.clock)
	s.record(soak.Event{Row: "reload", Kind: "hold"})

	w.mu.Lock()
	w.refuse["GET /api/v1/streams"] = http.StatusServiceUnavailable
	w.mu.Unlock()
	err := s.Run(context.Background())
	var ae *APIError
	require.ErrorAs(t, err, &ae)
	require.Equal(t, "control: run the schedule: control: load the schedule's state: control: read the streams: http-5xx (status 503)", err.Error())

	// A run that has ended starts nothing and records nothing.
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	s = NewScheduler(w.options(1))
	s.operate(ended, s.rows[0])
	require.ErrorIs(t, s.Run(ended), context.Canceled)
	require.Empty(t, w.events("", ""))
}

// TestSchedulerEndsWithItsContext: Run returns when its context ends,
// though a call of the sources is under way, and from then on the
// scheduler records nothing and perturbs nothing.
func TestSchedulerEndsWithItsContext(t *testing.T) {
	w := cbNewWorld(t)
	s := NewScheduler(w.options(1))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- s.Run(ctx) }()
	require.Eventually(t, func() bool { n, _ := s.crew.busy(); return n > 0 }, 30*time.Second, 50*time.Microsecond)
	w.advance(s, 15*time.Minute+40*time.Second, nil)
	require.Equal(t, 2, s.InFlight(), "a failover and a publisher's run")
	records, calls := len(w.recorded.All()), len(w.calls.All())
	cancel()
	select {
	case err := <-done:
		require.ErrorIs(t, err, context.Canceled)
	case <-time.After(30 * time.Second):
		t.Fatal("the scheduler waits for the sources")
	}
	require.Zero(t, s.InFlight())
	// The fake's pause and its publisher go on, to the end of the test.
	require.Equal(t, 2, w.clock.Waiting())
	require.Len(t, w.recorded.All(), records)
	require.Len(t, w.calls.All(), calls)

	// A row that waits for its streams when the run ends takes them, and
	// leaves them, without its operation.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	failover := w.begin(s, "failover")
	w.settle(s)
	ended, end := context.WithCancel(context.Background())
	flap := w.beginIn(ended, s, "flap")
	storm := w.beginIn(ended, s, "storm")
	held := w.beginIn(ended, s, "edit-live")
	w.settle(s)
	require.Equal(t, 4, s.InFlight())
	end()
	w.drive(s, failover, flap, storm, held)
	require.Zero(t, s.InFlight())
	require.Empty(t, w.called("toggle"))
	require.Empty(t, w.called("drop"))
	require.Empty(t, w.called("burst"))
	require.Empty(t, w.requests(http.MethodPut))
	for _, row := range []string{"flap", "storm", "edit-live"} {
		require.Len(t, w.events("", row), 1, "%s: its start, and nothing after the end", row)
	}
	require.Equal(t, []string{"pinned>pinned", "cleared>cleared"}, cbPairs(w.events("edit", "failover")))

	// A run that ends while an operation waits for a hold, for its window,
	// or for its publisher.
	w = cbNewWorld(t)
	o := w.options(1)
	o.Recovering = func() bool { return true }
	s = w.scheduler(o)
	ended, end = context.WithCancel(context.Background())
	waits := w.beginIn(ended, s, "reload")
	w.settle(s)
	w.clock.Advance(3 * time.Second)
	w.settle(s)
	end()
	<-waits.ended
	require.Empty(t, w.events("", ""))
	o.Recovering = nil
	s = w.scheduler(o)
	ended, end = context.WithCancel(context.Background())
	window, publisher := w.beginIn(ended, s, "edit-outputs"), w.beginIn(ended, s, "runtime-churn")
	w.settle(s)
	require.Len(t, w.events("", "edit-outputs"), 6, "the operation is over, its window is not")
	end()
	<-window.ended
	<-publisher.ended
	require.Len(t, w.events("", "edit-outputs"), 6)
	require.Len(t, w.events("", "runtime-churn"), 1)
}
