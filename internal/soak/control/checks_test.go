package control

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtmppush"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

const (
	csToken  = "fixture-policy-token-0123456789"
	csDenied = "soak-denied-b"
)

// csHit is one request to the media listener or to the pages.
type csHit struct {
	path  string
	query url.Values
	agent string
	from  string // the client's address
}

// csChecks is a Checks against a fake API, a media listener, and the pages
// that the API's listener serves beside the API.
type csChecks struct {
	t     *testing.T
	o     CheckOptions
	api   *soaktest.API
	recs  soaktest.Recorder[soak.Record]
	media soaktest.Recorder[csHit]
	pages soaktest.Recorder[csHit]
	opts  soaktest.Recorder[conform.ReadOptions]
	clock *csJump

	mu   sync.Mutex
	open int // connections of the two listeners

	// What the fakes answer. A test sets it before the checks run.
	lastErr  string // of abr-sw
	recorded string // the dvr route's document; with "404" the route answers that
	playlist http.HandlerFunc
	refused  map[string]map[string]uint64
	uncounts bool // no refusal is counted
	blind    int  // so many reads of the refusals fail first
	unlisted bool // no session is listed
	openAuth bool // the API and the token gate admit everybody
	ladder   csLadder
	noPage   string
}

// csLadder is what the fakes show of the added cases.
type csLadder struct {
	master   string // the recording's master playlist, "" for a 404
	oldest   time.Duration
	recorded string // the dvr route's document in place of oldest's; "404" refuses
	lastErr  string // of abr-loop
	live     string // the first variant of its live output
	pushes   string // of s-rtsp's status
	start    float64
	signIns  int    // live ones, beside the fake's own
	metrics  string // in place of the document
}

// csMaster is a master playlist with a variant for each height, 0 for sound
// alone.
func csMaster(heights ...int) string {
	m := hls.MultivariantPlaylist{Version: 7}
	for i, h := range heights {
		m.Variants = append(m.Variants, hls.Variant{URI: "v" + strconv.Itoa(i) + ".m3u8", Codecs: "avc1.42C01E", Bandwidth: 200000, Width: h * 16 / 9, Height: h})
	}
	return string(m.Encode())
}

// csMedia is a live media playlist of n segments.
func csMedia(target, n int) string {
	m := hls.MediaPlaylist{Version: 3, TargetDuration: target}
	for i := range n {
		m.Segments = append(m.Segments, hls.Segment{URI: "0-" + strconv.Itoa(i) + ".ts", Duration: 4 * time.Second})
	}
	return string(m.Encode())
}

// csPushes is the part of s-rtsp's status that names its push targets.
func csPushes(relay, spare string) string {
	return `[{"id":"0011aabb","name":"relay","target":"rtmp://x","state":"` + relay + `"},{"id":"0011aabc","name":"spare","target":"rtmp://x","state":"` + spare + `"}]`
}

// csSeries is /metrics with these series: the start of the process, the live
// sign-ins, and the deliveries of the two webhook targets.
func csSeries(start, signIns, filed float64) string {
	var b strings.Builder
	for _, m := range []struct {
		name, typ, labels string
		value             float64
	}{
		{"process_start_time_seconds", "gauge", "", start},
		{"openstreamer_api_sign_ins", "gauge", "", signIns},
		{"openstreamer_webhook_delivered_total", "counter", `{target="hookfile"}`, filed},
	} {
		b.WriteString("# HELP " + m.name + " x\n# TYPE " + m.name + " " + m.typ + "\n" + m.name + m.labels + " " + strconv.FormatFloat(m.value, 'g', -1, 64) + "\n")
		if m.labels != "" {
			b.WriteString(m.name + `{target="hooks"} 100000` + "\n")
		}
	}
	return b.String()
}

// csNewChecks returns the checks at :54:40 of an hour of the day of caT0,
// when the timetable runs them.
func csNewChecks(t *testing.T, hour int) *csChecks {
	t.Helper()
	x := &csChecks{t: t, refused: map[string]map[string]uint64{"soak-rules": {"ip_denied": 40}, "soak-token": {}}}
	x.clock = &csJump{Clock: RealClock()}
	x.clock.jump(time.Until(caT0.Add(time.Duration(hour)*time.Hour + 54*time.Minute + 40*time.Second)))
	x.playlist = x.segments(2, nil)
	x.recorded = x.recording(true, 0)
	x.ladder = csLadder{
		master: csMaster(240), oldest: 62 * time.Minute, live: csMedia(4, 8), pushes: csPushes("publishing", "disabled"), start: 1766000000.25,
	}

	x.api = soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /api/v1/streams/{name}/thumbnail.jpg": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Last-Modified", x.clock.Now().Add(-7*time.Second).UTC().Format(http.TimeFormat))
			_, _ = w.Write([]byte("a shot"))
		},
		"GET /api/v1/status": func(w http.ResponseWriter, _ *http.Request) {
			caJSON(w, http.StatusOK, map[string]any{"streams": []any{
				map[string]any{"name": "s-fo", "state": "running", "last_error": "watermark: of no ladder"},
				map[string]any{"name": "abr-sw", "state": "running", "last_error": x.lastErr},
				map[string]any{"name": "abr-nv", "state": "running", "last_error": ""},
			}})
		},
		"GET /api/v1/streams/{name}/dvr": func(w http.ResponseWriter, r *http.Request) {
			doc := x.recorded
			if r.PathValue("name") == "abr-loop" {
				if doc = x.ladder.recorded; doc == "" {
					doc = x.recording(true, time.Second, csSpan{x.ladder.oldest, time.Second})
				}
			} else {
				require.Equal(t, "s-fo", r.PathValue("name"))
			}
			if doc == "404" {
				caJSON(w, http.StatusNotFound, nil)
				return
			}
			_, _ = io.WriteString(w, doc)
		},
		"GET /api/v1/streams/{name}/status": func(w http.ResponseWriter, r *http.Request) {
			if name := r.PathValue("name"); name == "abr-loop" {
				caJSON(w, http.StatusOK, map[string]any{"name": name, "state": "running", "last_error": x.ladder.lastErr})
			} else {
				require.Equal(t, "s-rtsp", name)
				caJSON(w, http.StatusOK, map[string]any{"name": name, "state": "running", "pushes": json.RawMessage(x.ladder.pushes)})
			}
		},
		"GET /metrics": func(w http.ResponseWriter, _ *http.Request) {
			doc := x.ladder.metrics
			if doc == "" {
				doc = csSeries(x.ladder.start, float64(x.api.SignIns()+x.ladder.signIns), 0)
			}
			_, _ = io.WriteString(w, doc)
		},
		"GET /api/v1/policies/{code}/status": func(w http.ResponseWriter, r *http.Request) {
			x.mu.Lock()
			defer x.mu.Unlock()
			if x.blind > 0 {
				x.blind--
				caJSON(w, http.StatusInternalServerError, nil)
				return
			}
			caJSON(w, http.StatusOK, map[string]any{"refused": x.refused[r.PathValue("code")]})
		},
		"GET /api/v1/sessions": func(w http.ResponseWriter, _ *http.Request) {
			list := []any{
				map[string]any{"id": "1", "stream": "s-srtc", "output": "srt", "direction": "play", "token_kind": "policy"},
				map[string]any{"id": "2", "stream": "s-udp", "output": "httpts", "direction": "play"},
				map[string]any{"id": "4", "stream": "s-srtc", "output": "httpts", "direction": "play"}, // let in by no policy
			}
			if !x.unlisted {
				list = append(list, map[string]any{"id": "3", "stream": "s-srtc", "output": "httpts", "direction": "play", "token_kind": "policy"})
			}
			caJSON(w, http.StatusOK, map[string]any{"sessions": list})
		},
	})
	front := x.server(&x.pages, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == x.noPage:
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/console/":
			_, _ = io.WriteString(w, `<link rel="icon" href="data:image/svg+xml,x"><script src="./assets/a.js"></script><link href="./assets/b.css">`)
		case strings.HasPrefix(r.URL.Path, "/docs/"), strings.HasPrefix(r.URL.Path, "/console/assets/"):
			_, _ = io.WriteString(w, "a page")
		case x.openAuth && r.Header.Get("Authorization") == "":
			w.WriteHeader(http.StatusOK)
		default:
			x.api.Config.Handler.ServeHTTP(w, r)
		}
	})
	media := x.server(&x.media, x.play)
	_, port, err := net.SplitHostPort(media.Listener.Addr().String())
	require.NoError(t, err)

	x.o = CheckOptions{
		Plan: csPlan(), Viewer: NewClient(front.URL, soak.User(soaktest.Viewer)), Clock: x.clock, Record: x.recs.Record,
		DeniedAgent: func() string { return csDenied },
		PolicyToken: func(stream string) string { require.Equal(t, "s-srtc", stream); return csToken },
		Scan: func(context.Context) []soak.Scan {
			return []soak.Scan{{At: x.clock.Now(), Where: "journal"}, {At: x.clock.Now(), Where: "metrics"}}
		},
	}
	x.o.Plan.Ports.HTTP, err = strconv.Atoi(port)
	require.NoError(t, err)
	return x
}

// server is a listener that notes its requests and counts its connections.
func (x *csChecks) server(hits *soaktest.Recorder[csHit], h http.HandlerFunc) *httptest.Server {
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		from, _, _ := net.SplitHostPort(r.RemoteAddr)
		hits.Record(csHit{path: r.URL.Path, query: r.URL.Query(), agent: r.UserAgent(), from: from})
		h(w, r)
	}))
	srv.Config.ConnState = func(_ net.Conn, s http.ConnState) {
		x.mu.Lock()
		defer x.mu.Unlock()
		if s == http.StateNew {
			x.open++
		}
		if s == http.StateClosed {
			x.open--
		}
	}
	srv.Start()
	x.t.Cleanup(srv.Close)
	return srv
}

// play is the media listener: the policies and the token gate as the
// soak's config has them.
func (x *csChecks) play(w http.ResponseWriter, r *http.Request) {
	from, _, _ := net.SplitHostPort(r.RemoteAddr)
	refuse := func(policy, reason string) {
		x.mu.Lock()
		defer x.mu.Unlock()
		if !x.uncounts {
			x.refused[policy][reason]++
		}
		w.WriteHeader(http.StatusForbidden)
	}
	switch name := strings.Split(r.URL.Path, "/")[2]; {
	case x.openAuth && !strings.HasPrefix(r.URL.Path, "/dvr/"):
		w.WriteHeader(http.StatusOK)
	case name == "abr-sw":
		w.WriteHeader(http.StatusForbidden)
	case r.URL.Path == "/live/abr-loop/hls/index.m3u8":
		_, _ = io.WriteString(w, csMaster(240, 144))
	case r.URL.Path == "/live/abr-loop/hls/v0.m3u8":
		_, _ = io.WriteString(w, x.ladder.live)
	case r.URL.Path == "/dvr/abr-loop/index.m3u8" && r.URL.RawQuery == "":
		if x.ladder.master == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = io.WriteString(w, x.ladder.master)
	case name == "s-srtc" && r.URL.Query().Get("token") != csToken:
		refuse("soak-token", "missing")
	case name == "s-srtc":
		for r.Context().Err() == nil { // an endless stream
			_, _ = w.Write(make([]byte, 188))
			_ = http.NewResponseController(w).Flush()
			time.Sleep(5 * time.Millisecond)
		}
	case from == "127.0.0.9":
		refuse("soak-rules", "ip_denied")
	case from == "127.0.0.10":
		refuse("soak-rules", "country_not_allowed")
	case r.UserAgent() == csDenied:
		refuse("soak-rules", "user_agent_denied")
	default:
		x.playlist(w, r)
	}
}

// segments serves a recording of n segments, whose bodies status may refuse.
func (x *csChecks) segments(n int, status func(i int) int) http.HandlerFunc {
	body, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "fixtures", "h264_aac.ts"))
	require.NoError(x.t, err)
	return func(w http.ResponseWriter, r *http.Request) {
		if i, err := strconv.Atoi(strings.TrimSuffix(filepath.Base(r.URL.Path), ".ts")); err == nil {
			if status != nil && status(i) != http.StatusOK {
				w.WriteHeader(status(i))
				return
			}
			_, _ = w.Write(body)
			return
		}
		list := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:10\n#EXT-X-PLAYLIST-TYPE:VOD\n"
		for i := range n {
			list += "#EXT-X-DISCONTINUITY\n#EXTINF:2.000,\n" + strconv.Itoa(i) + ".ts\n"
		}
		_, _ = io.WriteString(w, list+"#EXT-X-ENDLIST\n")
	}
}

// csSpan is a span of a recording, by how long before now it began and
// ended.
type csSpan struct{ from, to time.Duration }

// recording is the document of the dvr route: the newest media so long ago
// (0: none, as of a recording with nothing left), and its ranges, whose
// gaps lie between them.
func (x *csChecks) recording(on bool, newest time.Duration, ranges ...csSpan) string {
	now := x.clock.Now()
	at := func(ago time.Duration) string { return now.Add(-ago).UTC().Format("2006-01-02T15:04:05.000Z07:00") }
	doc := map[string]any{"enabled": true, "recording": on, "gaps": []any{}}
	if newest > 0 {
		doc["newest"] = at(newest)
	}
	if len(ranges) > 0 {
		doc["oldest"] = at(ranges[0].from)
	}
	spans := make([]any, 0, len(ranges))
	var gaps []any
	for i, s := range ranges {
		spans = append(spans, map[string]any{"from": at(s.from), "to": at(s.to)})
		if i > 0 {
			gaps = append(gaps, map[string]any{"start": at(ranges[i-1].to), "end": at(s.from)})
		}
	}
	doc["ranges"] = spans
	if gaps != nil {
		doc["gaps"] = gaps
	}
	b, err := json.Marshal(doc)
	require.NoError(x.t, err)
	return string(b)
}

// run runs the checks of these rows, all for none.
func (x *csChecks) run(rows ...string) {
	x.t.Helper()
	c := NewChecks(x.o)
	c.listen, c.settle = 500*time.Millisecond, 0
	c.readHLS = func(ctx context.Context, u string, o conform.ReadOptions) (conform.Capture, error) {
		x.opts.Record(o)
		return conform.ReadHLS(ctx, u, o)
	}
	c.Once(context.Background(), rows...)
}

// events are the check events of a row.
func (x *csChecks) events(row string) []soak.Event {
	var out []soak.Event
	for _, r := range x.recs.All() {
		if r.Event != nil && r.Event.Row == row {
			require.Equal(x.t, soak.EventKind("check"), r.Event.Kind)
			out = append(out, *r.Event)
		}
	}
	return out
}

// answers are the "expect got" of each event of a row.
func (x *csChecks) answers(row string) []string {
	events := x.events(row)
	out := make([]string, 0, len(events))
	for _, e := range events {
		out = append(out, e.Expect+" "+e.Got)
	}
	return out
}

// played are the dvr check's playback events, and its windows.
func (x *csChecks) played() (events []soak.Event, windows []soak.Window) {
	for _, e := range x.events("dvr")[1:] {
		if e.Expect != "gap" {
			events = append(events, e)
		}
	}
	for _, r := range x.recs.All() {
		if r.Window != nil {
			windows = append(windows, *r.Window)
		}
	}
	return events, windows
}

// froms are the from of each playback that the media listener was asked for,
// each once: the reader reads a finished playlist again at the end.
func (x *csChecks) froms() []time.Time {
	var out []time.Time
	for _, h := range x.media.All() {
		if h.path == "/dvr/s-fo/index.m3u8" && h.agent != csDenied && h.query.Has("from") {
			sec, err := strconv.ParseInt(h.query.Get("from"), 10, 64)
			require.NoError(x.t, err)
			out = append(out, time.Unix(sec, 0))
		}
	}
	return slices.Compact(out)
}

func TestHourlyChecks(t *testing.T) {
	x := csNewChecks(t, 13)
	x.recorded = x.recording(true, time.Second, csSpan{55 * time.Minute, 10 * time.Minute}, csSpan{9 * time.Minute, time.Second})
	begin := x.clock.Now()
	x.run()

	require.Equal(t, []string{"200 200"}, x.answers("thumbnail"))
	age := x.events("thumbnail")[0].Value // the header has whole seconds
	require.True(t, age >= 7 && age < 20, age)
	require.Equal(t, []string{"ok ok"}, x.answers("watermark"))
	require.Equal(t, []string{"401 401"}, x.answers("auth"))
	require.Equal(t, []string{"403 403"}, x.answers("play-token"))
	require.Equal(t, []string{"403 403", "403 403", "403 403", "403 403", "403 403", "403 403", "200 200", "counted counted"}, x.answers("policy"))
	require.Equal(t, []string{"200 200"}, x.answers("docs"))
	require.Equal(t, []string{"200 200"}, x.answers("console-read"))
	for _, row := range []string{"docs", "console-read"} {
		v := x.events(row)[0].Value
		require.True(t, v > 0 && v < 10000, "%s: %v ms", row, v)
	}
	require.Equal(t, []string{"200 200", "gap gap", "played played"}, x.answers("dvr"))
	require.Equal(t, []string{"first first", "bounded bounded", "played played"}, x.answers("dvr-ladder"))
	require.Equal(t, []string{"set set", "set set", "set set", "set set"}, x.answers("settings"))
	require.Equal(t, []string{"watermark", "live", "relay", "spare"}, csTargets(x.events("settings")))
	require.Equal(t, []string{"unknown unknown", "bounded bounded"}, x.answers("sign-ins"), "the standing ones were just opened")
	require.Equal(t, 2, x.api.SignIns())

	// The plays: each from its address, with its user agent.
	type play struct{ path, agent, from string }
	var plays []play
	for _, h := range x.media.All() {
		if !strings.HasSuffix(h.path, ".ts") || strings.HasPrefix(h.path, "/live/") {
			if h.query.Get("token") == "" && !h.query.Has("from") && !strings.Contains(h.path, "abr-loop") {
				plays = append(plays, play{h.path, h.agent, h.from})
			}
		}
	}
	require.Equal(t, []play{
		{"/live/abr-sw/hls/index.m3u8", "ossoak-check", "127.0.0.1"},
		{"/live/s-srtc/stream.ts", "ossoak-check", "127.0.0.1"},
		{"/live/s-rtmp/hls/index.m3u8", "ossoak-check", "127.0.0.9"},
		{"/live/s-rtmp/hls/index.m3u8", "ossoak-check", "127.0.0.10"},
		{"/live/s-rtmp/hls/index.m3u8", csDenied, "127.0.0.1"},
		{"/live/s-rtmp/stream.ts", "ossoak-check", "127.0.0.9"},
		{"/dvr/s-fo/index.m3u8", csDenied, "127.0.0.1"},
	}, plays)
	var pages []string
	for _, h := range x.pages.All() {
		if !strings.HasPrefix(h.path, "/api/") && h.path != "/metrics" {
			pages = append(pages, h.path)
		}
	}
	require.Equal(t, []string{
		"/docs/", "/docs/getting-started/install/", "/docs/how-to/run-as-a-service/", "/docs/concepts/architecture/",
		"/docs/reference/config/", "/docs/reference/api/", "/docs/search-index.json",
		"/console/", "/console/assets/a.js", "/console/assets/b.css",
	}, pages)
	// Every read of the API is the viewer's, but for the one without
	// credentials and the one with a token of no sign-in.
	var users []string
	for _, r := range x.api.Requests() {
		if r.User != soaktest.Viewer.Name {
			users = append(users, r.Path+" "+r.User)
		}
	}
	require.Equal(t, []string{"/api/v1/status ", "/api/v1/me "}, users)

	// One pass, in this order, at the time it ran, with no URL, no address,
	// no token and no text of the server, and only words of the list.
	var order []string
	for _, r := range x.recs.All() {
		row := "secret-scan"
		if r.Event != nil {
			row = r.Event.Row
			for _, w := range []string{r.Event.Expect, r.Event.Got} {
				_, err := strconv.Atoi(w)
				require.True(t, err == nil || slices.Contains(soak.Words(), w), w)
			}
		} else if r.Window != nil {
			row = r.Window.Row
		}
		if len(order) == 0 || order[len(order)-1] != row {
			order = append(order, row)
		}
		require.WithinDuration(t, begin, r.Time(), time.Minute)
		b, err := json.Marshal(r)
		require.NoError(t, err)
		for _, text := range []string{"http:", "127.0.0", csToken, csDenied, "/dvr", "/live", redact.SignInPrefix} {
			require.NotContains(t, string(b), text)
		}
	}
	require.Equal(t, []string{
		"thumbnail", "watermark", "dvr", "dvr-ladder", "settings", "auth", "sign-ins", "play-token", "policy", "docs", "console-read", "secret-scan",
	}, order)

	// No connection is left behind.
	require.Eventually(t, func() bool {
		x.mu.Lock()
		defer x.mu.Unlock()
		return x.open == 0
	}, 5*time.Second, 10*time.Millisecond)
}

func TestChecksRecordFaults(t *testing.T) {
	x := csNewChecks(t, 13)
	x.lastErr = "watermark: the text soak-en does not fit"
	x.openAuth, x.unlisted, x.uncounts = true, true, true
	x.noPage = "/docs/reference/api/"
	x.run("watermark", "auth", "play-token", "docs")
	require.Equal(t, []string{"ok error"}, x.answers("watermark"))
	require.Equal(t, []string{"401 200"}, x.answers("auth"))
	require.Equal(t, []string{"403 200"}, x.answers("play-token"))
	require.Equal(t, []string{"200 404"}, x.answers("docs"))
	b, err := json.Marshal(x.recs.All())
	require.NoError(t, err)
	require.NotContains(t, string(b), "does not fit")

	x.openAuth = false
	x.noPage = "/console/assets/b.css"
	x.run("policy", "console-read")
	require.Equal(t, []string{"200 no-session", "counted uncounted"}, x.answers("policy")[6:])
	require.Equal(t, []string{"200 404"}, x.answers("console-read"))

	// The refusals could not be read before the plays: what the later read
	// says proves nothing.
	x = csNewChecks(t, 13)
	x.blind = 1
	x.run("policy")
	require.Equal(t, "counted http-5xx", x.answers("policy")[7])

	// Only a watermark's error of a ladder counts.
	x = csNewChecks(t, 13)
	x.lastErr = "transcoder: the watermark: is not at the start"
	x.run("watermark")
	require.Equal(t, []string{"ok ok"}, x.answers("watermark"))
	c := NewChecks(x.o)
	require.Equal(t, "error", c.watermarkOf([]byte(`{"streams":[{"name":"abr-sw"},{"name":"abr-nv","last_error":"watermark: x"},{"name":"s-vod"}]}`)))
	require.Equal(t, "parse", c.watermarkOf([]byte(`{"streams":[{"name":7}]}`)))
	require.Equal(t, "parse", c.watermarkOf([]byte(`<html>`)))
	// A status that leaves out a ladder of the plan says nothing of it.
	require.Equal(t, "parse", c.watermarkOf([]byte(`{"streams":[]}`)))
	require.Equal(t, "parse", c.watermarkOf([]byte(`{"streams":[{"name":"abr-nv"}]}`)))
	require.Equal(t, "parse", c.watermarkOf([]byte(`{"streams":[{"name":"abr-sw"}]}`)))
	require.Equal(t, "ok", c.watermarkOf([]byte(`{"streams":[{"name":"abr-sw"},{"name":"abr-nv"}]}`)))
	c.o.Plan.Streams = []string{"abr-sw"}
	require.Equal(t, "ok", c.watermarkOf([]byte(`{"streams":[{"name":"abr-sw"}]}`)))
}

// TestChecksNoServer: a server that does not answer gives the category of
// each failure, never its text.
func TestChecksNoServer(t *testing.T) {
	x := csNewChecks(t, 13)
	l, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	require.NoError(t, l.Close())
	x.o.Viewer = NewClient("http://"+l.Addr().String(), soak.User(soaktest.Viewer))
	x.o.Plan.Ports.HTTP = l.Addr().(*net.TCPAddr).Port
	x.run()
	n := 0
	for _, r := range x.recs.All() {
		if r.Event != nil {
			n++
			require.Equal(t, map[bool]string{true: "failed", false: "refused"}[r.Event.Expect == "played"], r.Event.Got, r.Event.Row)
		}
		if r.Window != nil {
			require.Equal(t, "refused", r.Window.Err)
		}
	}
	// Three of dvr-ladder, four of settings and two of sign-ins beside the
	// 16: without the start of the server no standing sign-in is opened.
	require.Equal(t, 16+3+4+2, n)
}

func TestChecksThumbnail(t *testing.T) {
	x := csNewChecks(t, 13)
	srv := x.server(&x.pages, func(http.ResponseWriter, *http.Request) {})
	x.o.Viewer = NewClient(srv.URL, soak.User(soaktest.Viewer))
	x.run("thumbnail", "console-read", "dvr", "policy")
	require.Equal(t, []string{"200 parse"}, x.answers("thumbnail"), "no Last-Modified")
	require.Equal(t, []string{"200 parse"}, x.answers("console-read"), "a page that loads nothing")
	require.Equal(t, "200 parse", x.answers("dvr")[0])
	require.Equal(t, []string{"200 no-session", "counted parse"}, x.answers("policy")[6:])
}

func TestChecksDVRGaps(t *testing.T) {
	const m = time.Minute
	gaps := func(x *csChecks) []soak.Event {
		return slices.DeleteFunc(x.events("dvr"), func(e soak.Event) bool { return e.Expect != "gap" })
	}
	ago := func(x *csChecks, e soak.Event) time.Duration {
		return x.clock.Now().Sub(time.UnixMilli(int64(e.Value * 1000))).Round(m)
	}

	// Two holes that the route lists, while the recording goes on.
	x := csNewChecks(t, 13)
	x.recorded = x.recording(true, time.Second, csSpan{58 * m, 40 * m}, csSpan{35 * m, 20 * m}, csSpan{18 * m, time.Second})
	x.run("dvr")
	require.EqualValues(t, 2, x.events("dvr")[0].Value)
	list := gaps(x)
	require.Len(t, list, 2)
	require.Equal(t, 40*m, ago(x, list[0]))
	require.Equal(t, 5*m, list[0].Window)
	require.Equal(t, 20*m, ago(x, list[1]))
	require.Equal(t, 2*m, list[1].Window)

	// The recording has stopped: the hole still open, from the newest media.
	x = csNewChecks(t, 13)
	x.recorded = x.recording(false, 12*m, csSpan{58 * m, 12 * m})
	x.run("dvr")
	require.Zero(t, x.events("dvr")[0].Value)
	list = gaps(x)
	require.Len(t, list, 1)
	require.Equal(t, 12*m, ago(x, list[0]))
	require.InDelta(t, float64(12*m), float64(list[0].Window), float64(5*time.Second))

	// Nothing of the last hour is left: the whole hour.
	x = csNewChecks(t, 13)
	x.recorded = x.recording(false, 0)
	x.run("dvr")
	list = gaps(x)
	require.Len(t, list, 1)
	require.Equal(t, time.Hour, ago(x, list[0]))
	require.Equal(t, time.Hour, list[0].Window)
}

func TestChecksDVRPlayback(t *testing.T) {
	const m, s = time.Minute, time.Second
	back := func(x *csChecks) []time.Duration {
		froms := x.froms()
		out := make([]time.Duration, 0, len(froms))
		for _, from := range froms {
			out = append(out, x.clock.Now().Sub(from).Round(m))
		}
		return out
	}

	// Which spans are read, by the hour, and with what options.
	for hour, want := range map[int][]time.Duration{13: {15 * m}, 12: {42 * m}, 4: {42 * m, 15 * m}, 5: {15 * m}} {
		x := csNewChecks(t, hour)
		x.run("dvr")
		require.Equal(t, want, back(x), hour)
		events, windows := x.played()
		require.Len(t, events, len(want), hour)
		require.Len(t, windows, len(want), hour)
		for i, w := range windows {
			require.Equal(t, "dvr", w.Row)
			require.Equal(t, w.At, events[i].At)
			require.Equal(t, w.Dur, events[i].Window)
			require.True(t, w.Dur > 0 && w.Dur < 30*s, w.Dur)
			require.NotZero(t, w.Frames)
			require.Empty(t, w.Err)
		}
		for _, o := range x.opts.All() {
			require.True(t, o.Once)
			require.True(t, o.TimeResets)
			require.EqualValues(t, 36000, o.MaxStartOffset)
			require.Equal(t, 15*s, o.Timeout)
		}
		for _, h := range x.media.All() {
			if h.query.Has("from") {
				require.Equal(t, "600", h.query.Get("dur"))
			}
		}
	}

	// Of an odd hour the span is from 15 to 5 min ago.
	const covers, short, none = 0, 1, 2
	const noWindow = "no window" // what was never recorded is no reading of the output that failed
	ranges := map[int][]csSpan{
		covers: {{58 * m, 10 * m}, {9 * m, s}},                   // one gap in the span
		short:  {{58 * m, 15*m - 28*s}, {5*m - 1*s, s}},          // under 30 s of it
		none:   {{58 * m, 40 * m}, {20 * m, 16 * m}, {4 * m, s}}, // the last gap holds the span
	}
	status := func(codes ...int) func(int) int { return func(i int) int { return codes[i] } }
	for _, c := range []struct {
		name     string
		playlist func(*csChecks) http.HandlerFunc
		ranges   int
		want     string
		gaps     float64
		err      string
		rules    int // of segment-available
	}{
		{"plays across a gap", func(x *csChecks) http.HandlerFunc { return x.segments(2, nil) }, covers, "played played", 1, "", 0},
		{"404 where there is media", func(*csChecks) http.HandlerFunc { return http.NotFound }, covers, "played failed", 1, "http-4xx", 0},
		{"404 where there is none", func(*csChecks) http.HandlerFunc { return http.NotFound }, none, "unrecorded unrecorded", 1, noWindow, 0},
		{"404 where there is too little", func(*csChecks) http.HandlerFunc { return http.NotFound }, short, "unrecorded unrecorded", 1, noWindow, 0},
		{"500 on every segment", func(x *csChecks) http.HandlerFunc { return x.segments(2, status(500, 500)) }, covers, "played failed", 1, "", 2},
		{"500 on one of three", func(x *csChecks) http.HandlerFunc { return x.segments(3, status(200, 500, 200)) }, covers, "played played", 1, "", 1},
		{"no playlist", func(*csChecks) http.HandlerFunc {
			return func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "nothing") }
		}, covers, "played failed", 1, "parse", 0},
	} {
		x := csNewChecks(t, 13)
		x.recorded = x.recording(true, s, ranges[c.ranges]...)
		x.playlist = c.playlist(x)
		x.run("dvr")
		events, windows := x.played()
		require.Len(t, events, 1, c.name)
		require.Equal(t, c.want, events[0].Expect+" "+events[0].Got, c.name)
		require.InDelta(t, c.gaps, events[0].Value, 0, c.name)
		if c.err == noWindow {
			require.Empty(t, windows, c.name)
			require.Positive(t, events[0].Window, c.name)
			continue
		}
		require.Len(t, windows, 1, c.name)
		require.Equal(t, c.err, windows[0].Err, c.name)
		require.Equal(t, c.rules, windows[0].Rules["segment-available"], c.name)
	}

	// The 30 s, to the second below; above, with time for a slow host, since
	// the span moves on until the playback starts.
	for d, want := range map[time.Duration]string{29 * s: "unrecorded", 34 * s: "failed"} {
		x := csNewChecks(t, 13)
		x.recorded = x.recording(true, s, csSpan{58 * m, 15*m - d}, csSpan{4 * m, s})
		x.playlist = http.NotFound
		x.run("dvr")
		events, _ := x.played()
		require.Equal(t, want, events[0].Got, d)
	}

	// The route could not be read: a playback must play all the same.
	x := csNewChecks(t, 13)
	x.recorded, x.playlist = "404", http.NotFound
	x.run("dvr")
	require.Equal(t, []string{"200 404", "played failed"}, x.answers("dvr"))

	// A range that is cut short is a redirect, which the reader follows.
	x = csNewChecks(t, 13)
	media := x.playlist
	x.playlist = func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("dur") == "600" {
			http.Redirect(w, r, "/dvr/s-fo/index.m3u8?from="+r.URL.Query().Get("from")+"&dur=300", http.StatusFound)
			return
		}
		media(w, r)
	}
	x.run("dvr")
	require.Len(t, x.froms(), 1)
	require.True(t, slices.ContainsFunc(x.media.All(), func(h csHit) bool { return h.query.Get("dur") == "300" }))
	events, windows := x.played()
	require.Equal(t, "played", events[0].Got)
	require.NotZero(t, windows[0].Frames)
}

// TestChecksLadder: what the recording of abr-loop shows, and the settings
// that are read back.
func TestChecksLadder(t *testing.T) {
	const m, s = time.Minute, time.Second
	for _, c := range []struct {
		name   string
		set    func(*csChecks)
		want   []string
		values []float64
	}{
		{"every rendition", func(x *csChecks) { x.ladder.master = csMaster(240, 144) }, []string{"first all", "bounded bounded"}, []float64{2, 3719}},
		{"another one alone", func(x *csChecks) { x.ladder.master = csMaster(144) }, []string{"first all", "bounded bounded"}, []float64{1, 3719}},
		{"sound alone", func(x *csChecks) { x.ladder.master = csMaster(0) }, []string{"first all", "bounded bounded"}, []float64{0, 3719}},
		{"no recording", func(x *csChecks) { x.ladder.master = "" }, []string{"first 404", "bounded bounded"}, []float64{0, 3719}},
		{"no playlist", func(x *csChecks) { x.ladder.master = "nothing" }, []string{"first parse", "bounded bounded"}, []float64{0, 3719}},
		{"just within", func(x *csChecks) { x.ladder.oldest = 65*m + s }, []string{"first first", "bounded bounded"}, []float64{1, 3900}},
		{"too long", func(x *csChecks) { x.ladder.oldest = 65*m + 2*s }, []string{"first first", "bounded over"}, []float64{1, 3901}},
		{"no route", func(x *csChecks) { x.ladder.recorded = "404" }, []string{"first first", "bounded 404"}, []float64{1, 0}},
		{"no document", func(x *csChecks) { x.ladder.recorded = "<html>" }, []string{"first first", "bounded parse"}, []float64{1, 0}},
	} {
		x := csNewChecks(t, 12)
		c.set(x)
		x.run("dvr-ladder")
		require.Equal(t, append(c.want, "played played"), x.answers("dvr-ladder"), c.name)
		for i, v := range c.values {
			require.InDelta(t, v, x.events("dvr-ladder")[i].Value, 0.001, c.name)
		}
	}

	// Its gaps have the stream as their target, the hole still open too; the
	// playback is of 2 minutes, 15 minutes back in an even hour too.
	x := csNewChecks(t, 12)
	x.ladder.recorded = x.recording(false, 3*m, csSpan{58 * m, 40 * m}, csSpan{35 * m, 3 * m})
	x.run("dvr-ladder")
	require.Equal(t, []string{"first first", "bounded bounded", "gap gap", "gap gap", "played played"}, x.answers("dvr-ladder"))
	events := x.events("dvr-ladder")
	require.Equal(t, []string{"", "", "abr-loop", "abr-loop", ""}, csTargets(events))
	require.Equal(t, 5*m, events[2].Window)
	require.InDelta(t, float64(3*m), float64(events[3].Window), float64(5*s))
	asked := slices.IndexFunc(x.media.All(), func(h csHit) bool { return h.query.Has("from") })
	hit := x.media.All()[asked]
	require.Equal(t, "/dvr/abr-loop/index.m3u8", hit.path)
	require.Equal(t, "120", hit.query.Get("dur"))
	sec, err := strconv.ParseInt(hit.query.Get("from"), 10, 64)
	require.NoError(t, err)
	require.Equal(t, 15*m, x.clock.Now().Sub(time.Unix(sec, 0)).Round(m))
	for _, r := range x.recs.All() {
		if r.Window != nil {
			require.Equal(t, "dvr-ladder", r.Window.Row)
			require.NotZero(t, r.Window.Frames)
		}
	}
	// Before 15 minutes are recorded there is nothing to play back, and so no
	// window: two in a row would be a finding of a run that has just begun.
	first := csNewChecks(t, 12)
	first.ladder.recorded = first.recording(true, s, csSpan{4 * m, s})
	first.playlist = http.NotFound
	first.run("dvr-ladder")
	require.Equal(t, []string{"first first", "bounded bounded", "unrecorded unrecorded"}, first.answers("dvr-ladder"))
	require.False(t, slices.ContainsFunc(first.recs.All(), func(r soak.Record) bool { return r.Window != nil }))
	o := x.opts.All()[0]
	require.Equal(t, []any{true, true, int64(0)}, []any{o.Once, o.TimeResets, o.MaxStartOffset})

	for _, c := range []struct {
		name string
		set  func(*csLadder)
		want []string
	}{
		{"a watermark that did not apply", func(l *csLadder) { l.lastErr = "watermark: too large" }, []string{"differs", "set", "set", "set"}},
		{"another error", func(l *csLadder) { l.lastErr = "transcoder: exited" }, []string{"set", "set", "set", "set"}},
		{"another target", func(l *csLadder) { l.live = csMedia(2, 8) }, []string{"set", "differs", "set", "set"}},
		{"a short window", func(l *csLadder) { l.live = csMedia(4, 7) }, []string{"set", "differs", "set", "set"}},
		{"a longer window", func(l *csLadder) { l.live = csMedia(4, 9) }, []string{"set", "set", "set", "set"}},
		{"no playlist", func(l *csLadder) { l.live = "" }, []string{"set", "parse", "set", "set"}},
		{"a push that is down", func(l *csLadder) { l.pushes = csPushes("backoff", "disabled") }, []string{"set", "set", "differs", "set"}},
		{"a push that is on", func(l *csLadder) { l.pushes = csPushes("publishing", "publishing") }, []string{"set", "set", "set", "differs"}},
		{"no push", func(l *csLadder) { l.pushes = "[]" }, []string{"set", "set", "differs", "differs"}},
		{"another document", func(l *csLadder) { l.pushes = "7" }, []string{"set", "set", "parse", "parse"}},
	} {
		x := csNewChecks(t, 13)
		c.set(&x.ladder)
		x.run("settings")
		events := x.events("settings")
		got := make([]string, 0, len(events))
		for _, e := range events {
			require.Equal(t, "set", e.Expect)
			got = append(got, e.Got)
		}
		require.Equal(t, c.want, got, c.name)
	}
}

// TestChecksSettle: a setting that differs is read again until it shows, and
// all of them together for 45 s at most.
func TestChecksSettle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var recs soaktest.Recorder[soak.Record]
		begin := time.Now()
		c := NewChecks(CheckOptions{Record: recs.Record, Viewer: &Client{Base: "http://x", HTTP: &http.Client{Transport: csTrip(func(r *http.Request) (int, string) {
			switch relay := "connecting"; {
			case strings.Contains(r.URL.Path, "abr-loop"):
				return 200, `{"name":"abr-loop"}`
			case time.Since(begin) >= 12*time.Second:
				relay = "publishing"
				fallthrough
			default:
				return 200, `{"pushes":` + csPushes(relay, "waiting") + `}`
			}
		})}}})
		c.o.Plan.Ports.HTTP = -1 // no media listener: the live window is not read
		c.settings(context.Background(), "settings")
		list := recs.All()
		got := make([]string, 0, len(list))
		for _, r := range list {
			got = append(got, r.Event.Target+" "+r.Event.Got+" "+r.Event.At.Sub(begin).String())
		}
		require.Equal(t, []string{"watermark set 0s", "live other 0s", "relay set 15s", "spare differs 45s"}, got)
	})
}

// TestCheckedSettings: the streams of the soak have what the checks look
// for.
func TestCheckedSettings(t *testing.T) {
	docs := soak.StreamDocs(csPlan(), soak.Secrets{})
	doc := func(name string) spec.Stream {
		return docs[slices.IndexFunc(docs, func(d spec.Stream) bool { return d.Name == name })]
	}
	ladder := doc(checkLadder)
	require.Equal(t, checkLadderHeight, ladder.Transcode.Renditions[0].Height)
	require.Equal(t, spec.RecordFirst, ladder.DVR.Renditions.Mode)
	require.Equal(t, time.Duration(ladder.DVR.RetentionHours)*time.Hour, checkRetention)
	require.Equal(t, spec.Live{SegmentSec: checkLadderSegment, WindowSegments: checkLadderSegments}, *ladder.Live)
	require.NotNil(t, ladder.Transcode.Watermark)
	pushes := doc(checkPushStream).Outputs.Push
	require.Equal(t, "relay", pushes[0].Name)
	require.Equal(t, []any{"spare", true}, []any{pushes[1].Name, pushes[1].Disabled})
	require.Equal(t, "publishing", string(rtmppush.StatePublishing))
}

// TestCheckReadOptions: the reader is told every part of the dvr row's
// policy.
func TestCheckReadOptions(t *testing.T) {
	p := soak.ChurnPolicyFor("dvr")
	require.Equal(t, soak.ChurnPolicy{TimeResets: true, MaxStartOffset: 36000}, p)
	o := checkReadOptions(p)
	require.Equal(t, conform.ReadOptions{Once: true, Timeout: 15 * time.Second, TimeResets: true, MaxStartOffset: 36000}, o)
}

// TestChecksActiveRows: a row whose streams the plan lacks does not run, nor
// one that is skipped, and policy leaves out s-fo with that stream.
func TestChecksActiveRows(t *testing.T) {
	x := csNewChecks(t, 13)
	x.o.Plan.Streams = []string{"s-rtmp", "s-srtc"}
	x.o.Skip = []string{"docs"}
	x.o.Scan = nil
	x.run()
	x.run("docs", "dvr", "dvr-ladder", "settings", "auth", "auth")
	recs := x.recs.All()
	rows := make([]string, 0, len(recs))
	for _, r := range recs {
		rows = append(rows, r.Event.Row)
	}
	require.Equal(t, slices.Concat([]string{"auth", "sign-ins", "sign-ins"}, slices.Repeat([]string{"policy"}, 7), []string{"console-read", "auth", "auth"}), rows)
	require.Equal(t, []string{"200 200", "counted counted"}, x.answers("policy")[5:])
	for _, h := range x.media.All() {
		require.NotContains(t, h.path, "s-fo")
	}
}

// TestCheckDocsPagesExist: the pages that the docs check reads are pages of
// this repository's site.
func TestCheckDocsPagesExist(t *testing.T) {
	require.Len(t, checkDocs, 7, "the home page, five pages and the search index")
	for _, page := range checkDocs[1:6] {
		require.FileExists(t, filepath.Join("..", "..", "..", "docs", strings.TrimSuffix(page, "/")+".md"))
	}
	index, err := os.ReadFile(filepath.Join("..", "..", "console", "site", "index.html"))
	require.NoError(t, err)
	require.NotEmpty(t, checkAssets.FindAllSubmatch(index, -1), "the console's page names its assets as the check reads them")
}

// TestChecksCadence: a pass every hour at :54:40, and one that a closed gate
// holds at the next second :25, each row with a hold event.
func TestChecksCadence(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var recs soaktest.Recorder[soak.Record]
		gate, begin := NewGate(), time.Now()
		c := NewChecks(CheckOptions{
			Plan: soak.Plan{}, Gate: gate, Record: recs.Record, Skip: []string{"auth", "sign-ins", "docs", "console-read"},
			Scan: func(context.Context) []soak.Scan { return []soak.Scan{{At: time.Now(), Where: "journal"}} },
		})
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Minute)
		defer cancel()
		go func() {
			time.Sleep(110 * time.Minute)
			gate.Pause(1)
			time.Sleep(10*time.Minute + 40*time.Second)
			gate.Judged(true, 1, false)
		}()
		require.ErrorIs(t, c.Run(ctx), context.DeadlineExceeded)
		list := recs.All()
		got := make([]string, 0, len(list))
		for _, r := range list {
			text := r.Kind + " " + r.Time().Sub(begin).String()
			if r.Event != nil {
				text += " " + r.Event.Row + " " + r.Event.Got + " " + strconv.Itoa(int(r.Event.Value))
			}
			got = append(got, text)
		}
		require.Equal(t, []string{"scan 54m40s", "event 2h1m25s secret-scan recovery 405", "scan 2h1m25s"}, got)
	})
}

// TestChecksGateClosesDuringAPass: every check asks the gate, not the pass
// alone. One that finds it closed starts at the next second :25 after it
// opened, and so do those behind it, each with a hold event; while it is
// open each check follows the one before it at once.
func TestChecksGateClosesDuringAPass(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var recs soaktest.Recorder[soak.Record]
		gate, begin, n := NewGate(), time.Now(), 0
		c := NewChecks(CheckOptions{
			Plan: soak.Plan{}, Gate: gate, Record: recs.Record,
			Scan: func(context.Context) []soak.Scan {
				at := time.Now()
				time.Sleep(10 * time.Second)
				if n++; n == 2 || n == 4 {
					mono := int64(n)
					gate.Pause(mono)
					time.AfterFunc(35*time.Second, func() { gate.Judged(true, mono, false) })
				}
				return []soak.Scan{{At: at, Where: "journal"}}
			},
		})
		c.Once(context.Background(), slices.Repeat([]string{"secret-scan"}, 5)...)
		list := recs.All()
		got := make([]string, 0, len(list))
		for _, r := range list {
			text := r.Kind + " " + r.Time().Sub(begin).String()
			if r.Event != nil {
				text += " " + r.Event.Row + " " + r.Event.Got + " " + strconv.Itoa(int(r.Event.Value))
			}
			got = append(got, text)
		}
		require.Equal(t, []string{
			"scan 0s", "scan 10s", // the gate closes at 20 s, and opens at 55 s
			"event 1m25s secret-scan recovery 65", "scan 1m25s",
			"event 1m25s secret-scan recovery 65", "scan 1m35s", // it closes again at 1 min 45 s, until 2 min 20 s
			"event 2m25s secret-scan recovery 125", "scan 2m25s",
		}, got)

		// The run ends while a check waits: the rest does not run.
		n = 1
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		c.Once(ctx, "secret-scan", "secret-scan")
		require.Equal(t, 2, n)
	})
}
