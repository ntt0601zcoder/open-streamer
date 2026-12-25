package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// caSession is the ID of the first session of the fixture bodies.
const caSession = "0b1c2d3e4f5061728394a5b6c7d8e9f0"

// caConfig is a config with a secret of each kind that GET /api/v1/config
// masks.
const caConfig = `version: 1
users:
  - name: soak-editor
    role: editor
    password: pbkdf2-sha256$600000$c2FsdHNhbHRzYWx0c2FsdA$a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2V5a2U
sessions:
  token_secret: fixture-token-secret-0123456789
webhooks:
  targets:
    - name: hooks
      url: http://127.0.0.1:28090/hooks
      secret: fixture-hook-secret-0123456789
      headers:
        X-Soak-Key: fixture-hook-header-0123456789
streams: []
`

// caJSON answers a request with a JSON document.
func caJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// caServer is a fake API with a handler for every route that Client uses.
// It keeps a config, which it serves masked, and the bodies it was sent.
type caServer struct {
	*soaktest.API

	mu    sync.Mutex
	text  []byte
	rev   int
	files map[string][]byte // by "vod/name" and "asset/name"
}

func (s *caServer) body(r *http.Request) []byte {
	b, _ := io.ReadAll(r.Body)
	return b
}

func (s *caServer) etag() string { return `"rev-` + strconv.Itoa(s.rev) + `"` }

func (s *caServer) file(name string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return bytes.Clone(s.files[name])
}

func (s *caServer) stored() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return string(s.text)
}

func caNewServer(t *testing.T) *caServer {
	t.Helper()
	s := &caServer{text: []byte(caConfig), files: map[string][]byte{}}
	var statuses struct{ Streams []json.RawMessage }
	require.NoError(t, json.Unmarshal(soaktest.Body("status.json"), &statuses))
	upload := func(name string) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			b := s.body(r)
			s.mu.Lock()
			defer s.mu.Unlock()
			s.files[name+r.PathValue("path")+r.PathValue("name")] = b
			caJSON(w, http.StatusCreated, map[string]any{"size": len(b), "sent": r.ContentLength})
		}
	}
	s.API = soaktest.NewAPI(t, map[string]http.HandlerFunc{
		"GET /healthz":   func(w http.ResponseWriter, _ *http.Request) { caJSON(w, 200, map[string]string{"status": "ok"}) },
		"GET /api/v1/me": func(w http.ResponseWriter, _ *http.Request) { caJSON(w, 200, map[string]string{"name": "x"}) },
		"PUT /api/v1/streams/{name}": func(w http.ResponseWriter, r *http.Request) {
			var st spec.Stream
			if json.Unmarshal(s.body(r), &st) != nil || st.Name != r.PathValue("name") {
				caJSON(w, 400, nil)
				return
			}
			caJSON(w, 200, map[string]any{"stream": st, "applied": "outputs"})
		},
		"DELETE /api/v1/streams/{name}": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) },
		"GET /api/v1/streams/{name}/status": func(w http.ResponseWriter, r *http.Request) {
			for _, raw := range statuses.Streams {
				var st struct{ Name string }
				_ = json.Unmarshal(raw, &st)
				if st.Name == r.PathValue("name") {
					caJSON(w, 200, raw)
					return
				}
			}
			caJSON(w, 404, nil)
		},
		"POST /api/v1/streams/{name}/token": func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				TTLSec int64 `json:"ttl_sec"`
				ID     string
				Action string
			}
			if json.Unmarshal(s.body(r), &req) != nil || req.Action != "play" {
				caJSON(w, 400, nil)
				return
			}
			caJSON(w, 200, map[string]any{
				"token":      strings.Join([]string{"tok", r.PathValue("name"), req.ID, strconv.FormatInt(req.TTLSec, 10)}, "."),
				"expires_at": time.Unix(1797000000, 0).UTC(),
			})
		},
		"POST /api/v1/streams/{name}/inputs/{index}/activate": func(w http.ResponseWriter, r *http.Request) {
			switch r.PathValue("index") {
			case "0":
				caJSON(w, 200, map[string]string{"state": "active"})
			case "1":
				caJSON(w, 202, map[string]string{"state": "standby"})
			default:
				caJSON(w, 404, nil)
			}
		},
		"GET /api/v1/config": func(w http.ResponseWriter, _ *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			masked, err := config.Mask(s.text)
			if err != nil {
				caJSON(w, 500, nil)
				return
			}
			w.Header().Set("ETag", s.etag())
			w.Header().Set("Content-Type", "application/yaml")
			_, _ = w.Write(masked)
		},
		"PUT /api/v1/config": func(w http.ResponseWriter, r *http.Request) {
			sent := s.body(r)
			s.mu.Lock()
			defer s.mu.Unlock()
			text, err := config.Unmask(sent, s.text)
			if err != nil {
				caJSON(w, 422, nil)
				return
			}
			s.text = text
			s.rev++
			s.SetETag(s.etag())
			caJSON(w, 200, map[string]any{
				"streams": []map[string]string{{"name": "s-tpl", "applied": "live"}, {"name": "s-vod", "applied": "unchanged"}},
				"etag":    s.etag(),
			})
		},
		"POST /api/v1/reload":                     func(w http.ResponseWriter, _ *http.Request) { caJSON(w, 200, map[string]any{"streams": []any{}}) },
		"PUT /api/v1/vod/{mount}/files/{path...}": upload("vod/"),
		"PUT /api/v1/assets/{name}":               upload("asset/"),
		"GET /api/v1/vod/{mount}/files": func(w http.ResponseWriter, _ *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			entries := []map[string]any{}
			for name, b := range s.files {
				if name, ok := strings.CutPrefix(name, "vod/"); ok {
					entries = append(entries, map[string]any{"name": name, "size": len(b)})
				}
			}
			caJSON(w, 200, map[string]any{"entries": entries})
		},
		"GET /api/v1/assets": func(w http.ResponseWriter, _ *http.Request) {
			s.mu.Lock()
			defer s.mu.Unlock()
			list := []map[string]any{}
			for name := range s.files {
				if name, ok := strings.CutPrefix(name, "asset/"); ok {
					list = append(list, map[string]any{"name": name})
				}
			}
			caJSON(w, 200, map[string]any{"assets": list})
		},
		"GET /api/v1/sessions":         func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(soaktest.Body("sessions.json")) },
		"DELETE /api/v1/sessions/{id}": func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) },
		"PUT /api/v1/policies/{code}": func(w http.ResponseWriter, r *http.Request) {
			var p spec.Policy
			if json.Unmarshal(s.body(r), &p) != nil || p.Code != r.PathValue("code") {
				caJSON(w, 400, nil)
				return
			}
			caJSON(w, 200, map[string]any{"policy": p, "applied": "updated"})
		},
		"GET /api/v1/policies/{code}/status": func(w http.ResponseWriter, r *http.Request) {
			caJSON(w, 200, map[string]any{"code": r.PathValue("code"), "refused": map[string]int{"ip_denied": 3, "missing": 0}})
		},
	})
	s.SetETag(s.etag())
	return s
}

func (s *caServer) editor() *Client { return NewClient(s.URL, soak.User(soaktest.Editor)) }

// caCalls is every method of Client that sends a request, each with
// arguments that the fake API takes.
func caCalls() map[string]func(context.Context, *Client) error {
	return map[string]func(context.Context, *Client) error{
		"Warm": func(ctx context.Context, c *Client) error { return c.Warm(ctx) },
		"Get": func(ctx context.Context, c *Client) error {
			_, _, err := c.Get(ctx, "/healthz")
			return err
		},
		"PutStream": func(ctx context.Context, c *Client) error {
			_, err := c.PutStream(ctx, spec.Stream{Name: "s-srtl"})
			return err
		},
		"DeleteStream": func(ctx context.Context, c *Client) error { return c.DeleteStream(ctx, "s-churn") },
		"Config and PutConfig": func(ctx context.Context, c *Client) error {
			body, etag, err := c.Config(ctx)
			if err == nil {
				_, err = c.PutConfig(ctx, body, etag)
			}
			return err
		},
		"Reload": func(ctx context.Context, c *Client) error { return c.Reload(ctx) },
		"StreamStatus": func(ctx context.Context, c *Client) error {
			_, err := c.StreamStatus(ctx, "s-fo")
			return err
		},
		"Mint": func(ctx context.Context, c *Client) error {
			_, _, err := c.Mint(ctx, "abr-sw", "soak-kick-1", time.Hour)
			return err
		},
		"PutVOD": func(ctx context.Context, c *Client) error {
			return c.PutVOD(ctx, "soak", "short.mp4", strings.NewReader("video"))
		},
		"PutAsset": func(ctx context.Context, c *Client) error { return c.PutAsset(ctx, "mark.png", []byte("image")) },
		"Sessions": func(ctx context.Context, c *Client) error {
			_, err := c.Sessions(ctx)
			return err
		},
		"Kick": func(ctx context.Context, c *Client) error { return c.Kick(ctx, caSession) },
		"PutPolicy": func(ctx context.Context, c *Client) error {
			_, err := c.PutPolicy(ctx, spec.Policy{Code: "soak-rules"})
			return err
		},
		"PolicyRefused": func(ctx context.Context, c *Client) error {
			_, err := c.PolicyRefused(ctx, "soak-rules")
			return err
		},
		"Activate": func(ctx context.Context, c *Client) error {
			_, err := c.Activate(ctx, "s-fo", 1)
			return err
		},
	}
}

func TestClientAnswers(t *testing.T) {
	api := caNewServer(t)
	ctx, c := context.Background(), api.editor()

	status, body, err := c.Get(ctx, "/healthz")
	require.NoError(t, err)
	require.Equal(t, 200, status)
	require.JSONEq(t, `{"status":"ok"}`, string(body))
	status, _, err = c.Get(ctx, "/api/v1/policies") // it has no handler
	require.NoError(t, err, "a status is an answer")
	require.Equal(t, http.StatusNotImplemented, status)

	applied, err := c.PutStream(ctx, spec.Stream{Name: "s-srtl"})
	require.NoError(t, err)
	require.Equal(t, "outputs", applied)
	applied, err = c.PutPolicy(ctx, spec.Policy{Code: "soak-rules", DenyUserAgents: []string{"soak-denied-b"}})
	require.NoError(t, err)
	require.Equal(t, "updated", applied)

	refused, err := c.PolicyRefused(ctx, "soak-rules")
	require.NoError(t, err)
	require.Equal(t, map[string]uint64{"ip_denied": 3, "missing": 0}, refused)

	tok, expiry, err := c.Mint(ctx, "abr-sw", "soak-kick-1", 90*time.Minute)
	require.NoError(t, err)
	require.Equal(t, "tok.abr-sw.soak-kick-1.5400", tok)
	require.Equal(t, time.Unix(1797000000, 0).UTC(), expiry)
	tok, _, err = c.Mint(ctx, "abr-sw", "soak-kick-2", 1500*time.Millisecond)
	require.NoError(t, err)
	require.Equal(t, "tok.abr-sw.soak-kick-2.2", tok, "rounded up: 0 would ask for the server's default")

	sessions, err := c.Sessions(ctx)
	require.NoError(t, err)
	require.Len(t, sessions, 4)
	require.Equal(t, Session{
		ID: caSession, Stream: "abr-sw", Output: "hls", Direction: "play", TokenID: "soak-kick-1", TokenKind: "server",
	}, sessions[0])
	require.Equal(t, "publish", sessions[3].Direction)
	last := api.Requests()[len(api.Requests())-1]
	require.Equal(t, "10000", last.Query.Get("limit"), "the route's default would cut a storm's list")

	status, err = c.Activate(ctx, "s-fo", 1)
	require.NoError(t, err)
	require.Equal(t, http.StatusAccepted, status)
	status, err = c.Activate(ctx, "s-fo", 0)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, status)
	status, err = c.Activate(ctx, "s-fo", 7)
	require.Error(t, err)
	require.Equal(t, http.StatusNotFound, status)
}

func TestClientStreamStatus(t *testing.T) {
	api := caNewServer(t)
	ctx, c := context.Background(), NewClient(api.URL, soak.User(soaktest.Viewer))

	st, err := c.StreamStatus(ctx, "s-fo")
	require.NoError(t, err)
	since := time.Date(2026, 12, 20, 8, 29, 58, 31e6, time.UTC)
	require.Equal(t, soak.StreamState{
		Name: "s-fo", State: "running", Generation: 1, Since: since, Switches: 4,
		Active: 1, Pinned: 1, InputKbps: 1210, LastErr: "input",
	}, st)
	st, err = c.StreamStatus(ctx, "abr-sw")
	require.NoError(t, err)
	require.True(t, st.Transcoder)
	require.Equal(t, 4242, st.TranscoderPID)
	require.Equal(t, -1, st.Pinned)
	require.Equal(t, []soak.Rung{{Label: "480p", FPS: 25, Speed: 1}, {Label: "360p", FPS: 12.5, Speed: -1}}, st.Rungs)
	st, err = c.StreamStatus(ctx, "soakrt-c1")
	require.NoError(t, err)
	require.True(t, st.Runtime)
	require.False(t, st.Transcoder)
	st, err = c.StreamStatus(ctx, "s-tpl")
	require.NoError(t, err)
	require.True(t, st.Transcoder, "a thumbnailer, which has no PID there")
	require.Zero(t, st.TranscoderPID)

	_, err = c.StreamStatus(ctx, "gone")
	var ae *APIError
	require.ErrorAs(t, err, &ae)
	require.Equal(t, http.StatusNotFound, ae.Status)
}

func TestClientStatusOdd(t *testing.T) {
	// Between generations, and for a stream that is stopped.
	st, err := clientStreamState([]byte(`{"name":"s-udp","state":"backoff","since":null,"active_input":-1,"pinned_input":-1,"input_stats":[],"last_error":"pipeline: x"}`))
	require.NoError(t, err)
	require.Equal(t, soak.StreamState{Name: "s-udp", State: "backoff", Active: -1, Pinned: -1, InputKbps: -1, LastErr: "pipeline"}, st)
	// A rung that has measured nothing.
	st, err = clientStreamState([]byte(`{"renditions":[{"label":"360p","speed":null}]}`))
	require.NoError(t, err)
	require.Equal(t, []soak.Rung{{Label: "360p", FPS: -1, Speed: -1}}, st.Rungs)
	require.Equal(t, -1, st.Pinned, "an absent pin is none")

	for text, want := range map[string]string{
		"":                                "",
		"input 1: rtsp: refused":          "input",
		"input 12: x":                     "input",
		"input: x":                        "input",
		"inputs: x":                       "inputs",
		"watermark: x":                    "watermark",
		"transcoder: exited":              "transcoder",
		"thumbnailer: x":                  "thumbnailer",
		"pipeline: x":                     "pipeline",
		"dvr: x":                          "dvr",
		"build: x":                        "build",
		"input s-rtsp?token=abc: refused": "other",
		"something else":                  "other",
	} {
		require.Equal(t, want, clientLastErr(text), text)
		if want != "" {
			require.Contains(t, soak.Words(), want)
		}
	}
}

func TestClientSendsRequiredHeaders(t *testing.T) {
	api := caNewServer(t)
	ctx, c := context.Background(), api.editor()
	for name, call := range caCalls() {
		require.NoError(t, call(ctx, c), name)
	}
	media := map[string]string{
		"/api/v1/streams/s-srtl":           "application/json",
		"/api/v1/policies/soak-rules":      "application/json",
		"/api/v1/config":                   "application/yaml",
		"/api/v1/assets/mark.png":          "application/octet-stream",
		"/api/v1/vod/soak/files/short.mp4": "application/octet-stream",
	}
	for _, r := range api.Requests() {
		require.Less(t, r.Status, 400, r.Path)
		require.Equal(t, soaktest.Editor.Name, r.User)
		if r.Method != http.MethodGet {
			require.Equal(t, "ossoak", r.Header.Get("X-Requested-By"), r.Path)
		}
		if r.Method == http.MethodPut {
			require.Equal(t, media[r.Path], r.Header.Get("Content-Type"), r.Path)
		}
	}
	require.Equal(t, "video", string(api.file("vod/short.mp4")))
	require.Equal(t, "image", string(api.file("asset/mark.png")))
}

func TestClientConfigRoundTrip(t *testing.T) {
	api := caNewServer(t)
	ctx, c := context.Background(), api.editor()
	body, etag, err := c.Config(ctx)
	require.NoError(t, err)
	require.Equal(t, `"rev-0"`, etag)
	for _, secret := range []string{"pbkdf2-sha256", "fixture-token-secret", "fixture-hook-secret", "fixture-hook-header"} {
		require.NotContains(t, string(body), secret)
		require.Contains(t, api.stored(), secret)
	}
	edited := bytes.Replace(body, []byte("streams: []"), []byte("streams: [] # edited"), 1)
	applied, err := c.PutConfig(ctx, edited, etag)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"s-tpl": "live", "s-vod": "unchanged"}, applied)
	require.Equal(t, strings.Replace(caConfig, "streams: []", "streams: [] # edited", 1), api.stored(), "every secret is what it was")

	// The ETag is stale now. A 412 is no 429: it is not tried again.
	before := len(api.Requests())
	_, err = c.PutConfig(ctx, edited, etag)
	var ae *APIError
	require.ErrorAs(t, err, &ae)
	require.Equal(t, http.StatusPreconditionFailed, ae.Status)
	require.Equal(t, "http-4xx", ae.Kind)
	require.Len(t, api.Requests(), before+1)
}

func TestClientLeavesNoConnection(t *testing.T) {
	api := caNewServer(t)
	ctx, c := context.Background(), api.editor()
	for name, call := range caCalls() {
		opened := api.Opened()
		require.NoError(t, call(ctx, c), name)
		require.Greater(t, api.Opened(), opened, name)
		require.Eventually(t, func() bool { return api.OpenConns() == 0 }, 100*time.Millisecond, time.Millisecond, name)
	}
	_, err := c.StreamStatus(ctx, "gone") // a refusal leaves none either
	require.Error(t, err)
	require.Eventually(t, func() bool { return api.OpenConns() == 0 }, 100*time.Millisecond, time.Millisecond)
}

// caLimited is a server that answers its first n requests 429, and then
// each with the body it was sent.
func caLimited(t *testing.T, n int, after string) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got.Add(1) <= int64(n) {
			if after != "" {
				w.Header().Set("Retry-After", after)
			}
			caJSON(w, http.StatusTooManyRequests, nil)
			return
		}
		_, _ = io.Copy(w, r.Body)
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func TestRetryOn429(t *testing.T) {
	ctx := context.Background()
	t.Run("retried", func(t *testing.T) {
		srv, got := caLimited(t, 1, "1")
		c := NewClient(srv.URL, soak.User{Name: "u", Password: "p"})
		begin := time.Now()
		status, _, err := c.Get(ctx, "/healthz")
		require.NoError(t, err)
		require.Equal(t, 200, status)
		require.GreaterOrEqual(t, time.Since(begin), time.Second)
		require.EqualValues(t, 2, got.Load())
		require.EqualValues(t, 1, c.RateLimited())
	})
	t.Run("three times at most", func(t *testing.T) {
		srv, got := caLimited(t, 100, "0")
		c := NewClient(srv.URL, soak.User{Name: "u", Password: "p"})
		c.clock = newFakeClock(time.Unix(0, 0)) // Retry-After 0 waits for nothing
		status, _, err := c.Get(ctx, "/healthz")
		require.NoError(t, err)
		require.Equal(t, http.StatusTooManyRequests, status)
		require.EqualValues(t, 4, got.Load())
		require.EqualValues(t, 4, c.RateLimited())
		err = c.Reload(ctx)
		var ae *APIError
		require.ErrorAs(t, err, &ae)
		require.Equal(t, "rate-limited", ae.Kind)
	})
	t.Run("the body is sent again", func(t *testing.T) {
		for name, body := range map[string]io.Reader{
			"a file": strings.NewReader("xxvideo"), "a stream": io.MultiReader(strings.NewReader("video")),
		} {
			if s, ok := body.(io.Seeker); ok {
				_, err := s.Seek(2, io.SeekStart)
				require.NoError(t, err)
			}
			var last atomic.Value
			var n atomic.Int64
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				last.Store(string(b) + " " + strconv.FormatInt(r.ContentLength, 10))
				if n.Add(1) == 1 {
					w.Header().Set("Retry-After", "0")
					w.WriteHeader(http.StatusTooManyRequests)
				}
			}))
			t.Cleanup(srv.Close)
			require.NoError(t, NewClient(srv.URL, soak.User{}).PutVOD(ctx, "soak", "loop.mp4", body), name)
			require.EqualValues(t, 2, n.Load(), name)
			require.Equal(t, "video 5", last.Load(), name)
		}
	})
	t.Run("the wait ends with the context", func(t *testing.T) {
		srv, got := caLimited(t, 100, "3600")
		ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		defer cancel()
		_, _, err := NewClient(srv.URL, soak.User{}).Get(ctx, "/healthz")
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.EqualValues(t, 1, got.Load())
	})
}

func TestWarmSendsOne(t *testing.T) {
	api, ctx := caNewServer(t), context.Background()
	require.NoError(t, api.editor().Warm(ctx))
	require.Len(t, api.Requests(), 1)
	require.NoError(t, NewClient(api.URL, soak.User(soaktest.Viewer)).Warm(ctx))
	var ae *APIError
	require.ErrorAs(t, NewClient(api.URL, soak.User{Name: "nobody"}).Warm(ctx), &ae)
	require.Equal(t, http.StatusUnauthorized, ae.Status)
}

func TestClientRetryAfter(t *testing.T) {
	for text, want := range map[string]time.Duration{
		"": time.Second, "0": 0, "7": 7 * time.Second, "-3": time.Second,
		"Wed, 21 Oct 2026 07:28:00 GMT": time.Second, "99999999999999": time.Second,
	} {
		require.Equal(t, want, clientRetryAfter(text), text)
	}
}

// caRefusing is a base URL whose port refuses every connection until the test
// ends. The port is the local one of a connection that stays open, so no
// server that starts meanwhile can get it, as it could that of a closed one.
func caRefusing(t *testing.T) string {
	t.Helper()
	l, err := new(net.ListenConfig).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", l.Addr().String())
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return "http://" + conn.LocalAddr().String()
}

func TestClientErrorsNameNothing(t *testing.T) {
	const password = "fixture-password-0123"
	ctx := context.Background()
	u := soak.User{Name: "soak-editor", Password: password}
	short, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	gone, cancelGone := context.WithCancel(ctx)
	cancelGone()

	answer := func(h http.HandlerFunc) string {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv.URL
	}
	refused := caRefusing(t)
	hang := answer(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	status := func(n int) string {
		return answer(func(w http.ResponseWriter, _ *http.Request) {
			caJSON(w, n, map[string]string{"message": "the value " + password + " in /etc/x"})
		})
	}
	for name, tc := range map[string]struct {
		ctx    context.Context
		base   string
		kind   string
		status int
	}{
		"refused":  {ctx, refused, "refused", 0},
		"timeout":  {short, hang, "timeout", 0},
		"canceled": {gone, hang, "canceled", 0},
		"cut": {ctx, answer(func(http.ResponseWriter, *http.Request) {
			panic(http.ErrAbortHandler)
		}), "eof", 0},
		"cut in the body": {ctx, answer(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", "100")
			_, _ = w.Write([]byte("{"))
		}), "eof", 200},
		"no JSON":     {ctx, answer(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(password)) }), "parse", 200},
		"422":         {ctx, status(422), "http-4xx", 422},
		"500":         {ctx, status(500), "http-5xx", 500},
		"a redirect":  {ctx, status(302), "other", 302},
		"a bad base":  {ctx, "http://[::1" + password, "other", 0},
		"no such URL": {ctx, "gopher://127.0.0.1", "other", 0},
	} {
		_, err := NewClient(tc.base, u).PolicyRefused(tc.ctx, "soak-rules")
		var ae *APIError
		require.ErrorAs(t, err, &ae, name)
		require.Equal(t, tc.kind, ae.Kind, name)
		require.Equal(t, tc.status, ae.Status, name)
		require.Contains(t, soak.Words(), ae.Kind)
		text := err.Error()
		require.True(t, strings.HasPrefix(text, "control: read a policy's status: "), text)
		for _, part := range []string{password, "127.0.0.1", "http://", "/etc"} {
			require.NotContains(t, text, part, name)
		}
	}
	_, err := NewClient(hang, u).PolicyRefused(gone, "soak-rules")
	require.ErrorIs(t, err, context.Canceled)
	require.Equal(t, "eof", clientKind(&net.OpError{Op: "read", Err: syscall.ECONNRESET}))
	require.Equal(t, "other", clientKind(errors.New("x")))
}

func TestClientFollowsNoRedirect(t *testing.T) {
	var got atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		got.Add(1)
		w.Header().Set("Location", "/elsewhere")
		w.WriteHeader(http.StatusFound)
	}))
	defer srv.Close()
	status, _, err := NewClient(srv.URL, soak.User{}).Get(context.Background(), "/")
	require.NoError(t, err)
	require.Equal(t, http.StatusFound, status)
	require.EqualValues(t, 1, got.Load())
}

func TestClientWaits(t *testing.T) {
	require.Equal(t, clientWait, clientLimit(0))
	require.Equal(t, clientWait+time.Second, clientLimit(1))
	require.Equal(t, clientWait+400*time.Second, clientLimit(100<<20))
}
