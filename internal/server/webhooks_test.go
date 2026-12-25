package server

import (
	"bufio"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/webhook"
)

// hookEvent is one event as a target receives it.
type hookEvent struct {
	ID     string          `json:"id"`
	Seq    uint64          `json:"seq"`
	Type   string          `json:"type"`
	Stream string          `json:"stream"`
	Data   json.RawMessage `json:"data"`
}

// receiver is an HTTP webhook target on 127.0.0.1:0 that records every
// event it is sent. A holding receiver answers no request: each waits for
// release, which the test's cleanup calls before the server closes.
type receiver struct {
	url  string
	hold chan struct{} // nil: every batch is taken at once
	once sync.Once
	held atomic.Int32 // requests held now

	mu  sync.Mutex
	evs []hookEvent
}

func newReceiver(t *testing.T, hold bool) *receiver {
	t.Helper()
	r := &receiver{}
	if hold {
		r.hold = make(chan struct{})
	}
	srv := httptest.NewServer(http.HandlerFunc(r.serve))
	t.Cleanup(srv.Close)
	t.Cleanup(r.release) // runs first: Close waits for the held requests
	r.url = srv.URL + "/hook"
	return r
}

func (r *receiver) serve(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if r.hold != nil {
		// Not the request's context: a held request stays held whatever
		// the sender does.
		r.held.Add(1)
		<-r.hold
		r.held.Add(-1)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	var batch []hookEvent
	if err != nil || json.Unmarshal(body, &batch) != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	r.mu.Lock()
	r.evs = append(r.evs, batch...)
	r.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

// release lets every held request go; it is idempotent.
func (r *receiver) release() {
	if r.hold != nil {
		r.once.Do(func() { close(r.hold) })
	}
}

// events returns what the receiver got so far, in order.
func (r *receiver) events() []hookEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.evs)
}

// index returns the position of the first event of typ (and of stream,
// when not "") in evs, or -1.
func index(evs []hookEvent, typ, stream string) int {
	return slices.IndexFunc(evs, func(e hookEvent) bool { return e.Type == typ && (stream == "" || e.Stream == stream) })
}

// count returns how many events of typ evs holds.
func count(evs []hookEvent, typ string) int {
	n := 0
	for _, e := range evs {
		if e.Type == typ {
			n++
		}
	}
	return n
}

// wait waits until the receiver got an event of typ (and of stream, when
// not "") at or after position from, and returns it and its position.
func (r *receiver) wait(t *testing.T, from int, typ, stream string) (hookEvent, int) {
	t.Helper()
	var ev hookEvent
	at := -1
	require.Eventually(t, func() bool {
		evs := r.events()
		if from > len(evs) {
			return false
		}
		if i := index(evs[from:], typ, stream); i >= 0 {
			ev, at = evs[from+i], from+i
			return true
		}
		return false
	}, waitFor, 5*time.Millisecond, "no %s %s", typ, stream)
	return ev, at
}

// data decodes an event's data.
func data[T any](t *testing.T, ev hookEvent) T {
	t.Helper()
	var v T
	require.NoError(t, json.Unmarshal(ev.Data, &v), string(ev.Data))
	return v
}

// appliedData is config.applied's data as a receiver reads it.
type appliedData struct {
	Source          string   `json:"source"`
	ETag            string   `json:"etag"`
	RestartRequired []string `json:"restart_required"`
}

// errorData is the data of a failed reload.
type errorData struct {
	Error string `json:"error"`
}

// hooksYAML is a webhooks section; root "" leaves file_root out.
func hooksYAML(root string, targets ...string) string {
	s := "webhooks:\n"
	if root != "" {
		s += "  file_root: \"" + root + "\"\n"
	}
	if len(targets) == 0 {
		return s + "  targets: []\n"
	}
	return s + "  targets:\n" + strings.Join(targets, "")
}

// httpTarget is the http target entry "ops", which sends at once.
func httpTarget(url string) string {
	return "    - name: ops\n      url: \"" + url + "\"\n      batch_wait_ms: 1\n"
}

// fileTarget is a file target entry.
func fileTarget(name, file string) string {
	return "    - name: " + name + "\n      file: \"" + file + "\"\n"
}

// withServer returns text with extra added at the top of its server
// section.
func withServer(text, extra string) string {
	return strings.Replace(text, "server:\n", "server:\n"+extra, 1)
}

// hooks returns GET /api/v1/webhooks as a viewer.
func (s *testServer) hooks() api.WebhooksStatus {
	s.t.Helper()
	res := s.do(http.MethodGet, "/api/v1/webhooks", "eye", "")
	require.Equal(s.t, http.StatusOK, res.code, res.body)
	var st api.WebhooksStatus
	require.NoError(s.t, json.Unmarshal([]byte(res.body), &st))
	return st
}

// target returns one target's status from GET /api/v1/webhooks.
func (s *testServer) target(name string) webhook.Status {
	s.t.Helper()
	for _, st := range s.hooks().Targets {
		if st.Name == name {
			return st
		}
	}
	require.Fail(s.t, "no target "+name)
	return webhook.Status{}
}

// fileIDs returns the ids of the events in a file target's file.
func fileIDs(t *testing.T, path string) []string {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var ids []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var ev hookEvent
		if json.Unmarshal(sc.Bytes(), &ev) == nil {
			ids = append(ids, ev.ID)
		}
	}
	return ids
}

func TestServerWebhookEvents(t *testing.T) {
	r := newReceiver(t, false)
	root := t.TempDir()
	file := filepath.Join(root, "events", "all.jsonl")
	text := baseText(streamYAML("cam", "{hls: true}")) + hooksYAML(root, httpTarget(r.url), fileTarget("audit", file))
	s := testConfig(t, func(su *setup) { su.Text = text })

	// server.started is queued before any stream starts: it is the first.
	_, started := r.wait(t, 0, "server.started", "")
	_, camAt := r.wait(t, 0, "stream.started", "cam")
	require.Equal(t, 0, started)
	assert.Less(t, started, camAt)
	assert.Equal(t, uint64(1), r.events()[0].Seq)

	// A stream PUT: stream.created, then config.applied with the ETag of
	// the text in force.
	from := len(r.events())
	res := s.do(http.MethodPut, "/api/v1/streams/two", "ops", streamJSON("two", "rtmp://src.example/live/two", `{"hls":true}`))
	require.Equal(t, http.StatusCreated, res.code, res.body)
	_, createdAt := r.wait(t, from, "stream.created", "two")
	ev, appliedAt := r.wait(t, from, "config.applied", "")
	assert.Less(t, createdAt, appliedAt)
	_, etag := s.ConfigText()
	assert.Equal(t, appliedData{Source: "api", ETag: etag, RestartRequired: []string{}}, data[appliedData](t, ev))

	// A config PUT: the ETag is the response's.
	from = len(r.events())
	cur := s.fileText()
	res = s.putConfig(strings.Replace(cur, "{hls: true}", "{hls: true, dash: true}", 1))
	require.Equal(t, http.StatusOK, res.code, res.body)
	ev, _ = r.wait(t, from, "config.applied", "")
	assert.Equal(t, decodeApply(t, res).ETag, data[appliedData](t, ev).ETag)

	// A PUT that changes nothing says nothing; the stream event after it
	// is what comes next.
	from = len(r.events())
	_, etag = s.ConfigText()
	res = s.putConfig(s.fileText())
	require.Equal(t, http.StatusOK, res.code, res.body)
	res = s.do(http.MethodDelete, "/api/v1/streams/two", "ops", "")
	require.Equal(t, http.StatusNoContent, res.code, res.body)
	_, deletedAt := r.wait(t, from, "stream.deleted", "two")
	assert.Equal(t, -1, index(r.events()[from:deletedAt], "config.applied", ""), "the unchanged PUT said config.applied")
	ev, _ = r.wait(t, deletedAt, "config.applied", "")
	assert.NotEqual(t, etag, data[appliedData](t, ev).ETag)

	// A hand edit and a reload: source file.
	from = len(r.events())
	cur = s.fileText()
	s.handEdit(strings.Replace(cur, "{hls: true, dash: true}", "{hls: true}", 1))
	_, err := s.Reload(bg)
	require.NoError(t, err)
	ev, _ = r.wait(t, from, "config.applied", "")
	_, etag = s.ConfigText()
	assert.Equal(t, appliedData{Source: "file", ETag: etag, RestartRequired: []string{}}, data[appliedData](t, ev))

	// A broken file: config.reload_failed with the status's scrubbed text.
	from = len(r.events())
	good := s.fileText()
	s.handEdit(good + "bogus: rtsp://u:Sekr3tPW@cam.example/x\n")
	_, err = s.Reload(bg)
	require.Error(t, err)
	ev, _ = r.wait(t, from, "config.reload_failed", "")
	got := data[errorData](t, ev).Error
	assert.Equal(t, s.hideConfigPath(s.status().LastReloadError), got)
	assert.NotEmpty(t, got)
	assert.NotContains(t, got, "Sekr3tPW")
	s.handEdit(good)

	// The file target holds the same events.
	require.Eventually(t, func() bool {
		evs := r.events()
		ids := make([]string, 0, len(evs))
		for _, e := range evs {
			ids = append(ids, e.ID)
		}
		return slices.Equal(ids, fileIDs(t, file))
	}, waitFor, 5*time.Millisecond, "the file and the receiver differ")
}

func TestApplyWebhooksLive(t *testing.T) {
	r1, r2 := newReceiver(t, false), newReceiver(t, false)
	s := testConfig(t, nil)
	base := s.fileText()
	assert.Empty(t, s.hooks().Targets)

	put := func(text string) {
		t.Helper()
		res := s.putConfig(text)
		require.Equal(t, http.StatusOK, res.code, res.body)
		assert.Equal(t, []string{}, decodeApply(t, res).RestartRequired, "no restart")
		assert.Empty(t, s.status().RestartRequired)
	}

	// Added: its first event is the config.applied of its own edit.
	put(base + hooksYAML("", httpTarget(r1.url)))
	r1.wait(t, 0, "config.applied", "")
	st := s.target("ops")
	assert.Equal(t, webhook.Origin(r1.url), st.Target)
	assert.Equal(t, "http", st.Kind)

	// Its URL changed: the next edit's event goes to the second receiver.
	put(base + hooksYAML("", httpTarget(r2.url)))
	r2.wait(t, 0, "config.applied", "")
	assert.Equal(t, webhook.Origin(r2.url), s.target("ops").Target)

	// Removed.
	put(base)
	assert.Empty(t, s.hooks().Targets)
}

func TestFileRootRestartRequired(t *testing.T) {
	parent := t.TempDir()
	root := filepath.Join(parent, "root")
	require.NoError(t, os.Mkdir(root, 0o750))
	inRoot := filepath.Join(root, "a.jsonl")
	text := baseText() + hooksYAML(root, fileTarget("a", inRoot))
	s := testConfig(t, func(su *setup) { su.Text = text })
	require.Eventually(t, func() bool { return len(fileIDs(t, inRoot)) >= 1 }, waitFor, 5*time.Millisecond, "server.started is not written")

	// The new file_root is the started root's parent, so the target under
	// the started root stays inside it, and a second target is under the
	// new root only.
	outside := filepath.Join(parent, "b.jsonl")
	res := s.putConfig(baseText() + hooksYAML(parent, fileTarget("a", inRoot), fileTarget("b", outside)))
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Equal(t, []string{"webhooks.file_root"}, decodeApply(t, res).RestartRequired)
	assert.Equal(t, []string{"webhooks.file_root"}, s.status().RestartRequired)
	assert.Equal(t, 1, strings.Count(s.logs.String(), "restart required: webhooks.file_root"))

	require.Eventually(t, func() bool {
		return s.target("b").LastError == "webhook: file: outside the root in force (webhooks.file_root takes effect at restart)"
	}, waitFor, 5*time.Millisecond, "b does not fail")
	b := s.target("b")
	assert.Equal(t, "b.jsonl", b.Target, "no host path")
	assert.Positive(t, b.Queued)
	// The target under the started root keeps delivering: it has the
	// config.applied of this edit.
	require.Eventually(t, func() bool { return len(fileIDs(t, inRoot)) >= 2 }, waitFor, 5*time.Millisecond, "a stopped delivering")

	// Nothing is created under the new root outside the started one.
	var made []string
	require.NoError(t, filepath.WalkDir(parent, func(p string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p != parent && p != root && !strings.HasPrefix(p, root+string(filepath.Separator)) {
			made = append(made, p)
		}
		return nil
	}))
	assert.Empty(t, made)
}

func TestApplyRefusesProtectedTargets(t *testing.T) {
	root := t.TempDir()
	certDir := t.TempDir()
	started := baseText() + hooksYAML(root, fileTarget("a", filepath.Join(root, "a.jsonl")))
	// Each refused text, for a config file in dir, and the prefix of its
	// error (CheckPaths' texts end with a hint).
	rows := []struct {
		name, want string
		text       func(dir string) string
	}{
		{"file_root is the config's directory", "webhooks.file_root and the config file: one contains the other", func(dir string) string {
			return baseText() + hooksYAML(dir, fileTarget("a", filepath.Join(dir, "a.jsonl")))
		}},
		{"assets_dir moved into the root", "webhooks.file_root and server.assets_dir: one contains the other", func(string) string {
			return withServer(started, "  assets_dir: \""+filepath.Join(root, "assets")+"\"\n")
		}},
		{"key_file moved into the root", "webhooks.file_root and server.tls.key_file: one contains the other", func(string) string {
			return withServer(started, "  tls: {cert_file: \""+filepath.Join(certDir, "cert.pem")+"\", key_file: \""+filepath.Join(root, "key.pem")+"\"}\n")
		}},
	}
	s := testConfig(t, func(su *setup) { su.Text = started })
	require.Eventually(t, func() bool { return s.target("a").Delivered >= 1 }, waitFor, 5*time.Millisecond)
	dir := filepath.Dir(s.path)
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			before := s.fileText()
			refused := row.text(dir)
			res := s.putConfig(refused)
			require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
			assert.Contains(t, res.body, row.want)
			assert.Equal(t, before, s.fileText(), "the file is unchanged")

			// The same text as a hand edit fails the reload.
			s.handEdit(refused)
			_, reloadErr := s.Reload(bg)
			require.Error(t, reloadErr)
			assert.Contains(t, reloadErr.Error(), row.want)
			s.handEdit(before)

			// And as the file at start, New fails with the same error.
			otherDir := t.TempDir()
			path := filepath.Join(otherDir, "openstreamer.yaml")
			require.NoError(t, os.WriteFile(path, []byte(row.text(otherDir)), 0o600))
			_, newErr := New(path, Options{LogOut: io.Discard, RequiredIterations: testIter})
			require.Error(t, newErr)
			assert.Equal(t, reloadErr.Error(), newErr.Error())
		})
	}

	t.Run("file_root and assets_dir moved together", func(t *testing.T) {
		newRoot, assets := t.TempDir(), t.TempDir()
		text := withServer(baseText(), "  assets_dir: \""+assets+"\"\n") + hooksYAML(newRoot, fileTarget("a", filepath.Join(newRoot, "a.jsonl")))
		res := s.putConfig(text)
		require.Equal(t, http.StatusOK, res.code, res.body)
		assert.Equal(t, []string{"server.assets_dir", "webhooks.file_root"}, decodeApply(t, res).RestartRequired)
		// The restart takes the written file.
		srv, err := New(s.path, Options{Version: "test", LogOut: io.Discard, RequiredIterations: testIter, Open: newScript(t).Open})
		require.NoError(t, err)
		again := start(t, srv, s.path, &lockedBuffer{})
		assert.Empty(t, again.status().RestartRequired)
		again.stop()
	})
}

func TestNewFailsLeavesNoWorkers(t *testing.T) {
	r := newReceiver(t, false)
	held := listenTCP(t, "127.0.0.1:0")
	defer held.Close()
	root := t.TempDir()
	text := "version: 1\n" + strings.Replace(serverYAML, `http: {listen: "127.0.0.1:0"}`, `http: {listen: "`+held.Addr().String()+`"}`, 1) +
		usersYAML() + "streams: []\n" + hooksYAML(root, httpTarget(r.url), fileTarget("audit", filepath.Join(root, "a.jsonl")))
	path := writeConfig(t, text)
	newFails := func() {
		t.Helper()
		_, err := New(path, Options{LogOut: io.Discard, RequiredIterations: testIter})
		require.Error(t, err)
		require.Contains(t, err.Error(), "http.listen")
	}
	newFails() // a warm-up: what the process starts once is running before the count
	client.CloseIdleConnections()
	before := runtime.NumGoroutine()
	newFails()
	// Not require.Eventually: it polls from goroutines of its own.
	deadline := time.Now().Add(2 * time.Second)
	for runtime.NumGoroutine() > before && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	require.LessOrEqual(t, runtime.NumGoroutine(), before, "a goroutine is left")
	assert.Empty(t, r.events(), "nothing was sent")
	assert.NoFileExists(t, filepath.Join(root, "a.jsonl"))
}

func TestTLSEvents(t *testing.T) {
	r := newReceiver(t, false)
	ca, cert, key := tlsPair(t)
	path := writeConfig(t, tlsText(tlsServerYAML(cert, key))+hooksYAML("", httpTarget(r.url)))
	s := tlsStartPath(t, path, ca, func(o *Options) { o.CertPoll = time.Hour })
	r.wait(t, 0, "server.started", "")
	assert.Equal(t, -1, index(r.events(), "tls.reloaded", ""), "the start's pair is no reload")

	// A new pair, taken by a reload.
	from := len(r.events())
	newPair(t, ca, cert)
	_, err := s.Reload(bg)
	require.NoError(t, err)
	ev, _ := r.wait(t, from, "tls.reloaded", "")
	leaf := leafOf(t, cert)
	got := data[struct {
		NotAfter time.Time `json:"not_after"`
		Names    []string  `json:"names"`
	}](t, ev)
	assert.True(t, leaf.NotAfter.Equal(got.NotAfter), "%v, want %v", got.NotAfter, leaf.NotAfter)
	assert.Equal(t, s.ConfigStatus().Certificate.Names, got.Names, "the names the status shows")
	assert.Contains(t, got.Names, "localhost")

	// A key that is not the certificate's: one tls.reload_failed for two
	// reads of the same text. The stream event after them is the marker.
	from = len(r.events())
	certPEM, _ := ca.Issue(t, 24*time.Hour, "127.0.0.1", "localhost")
	replaceFile(t, cert, certPEM)
	for range 2 {
		_, err = s.Reload(bg)
		require.NoError(t, err)
	}
	res := s.do(http.MethodPut, "/api/v1/streams/mark", "ops", streamJSON("mark", "rtmp://src.example/live/mark", `{"hls":true}`))
	require.Equal(t, http.StatusCreated, res.code, res.body)
	_, markAt := r.wait(t, from, "stream.created", "mark")
	evs := r.events()[from:markAt]
	require.Equal(t, 1, count(evs, "tls.reload_failed"), "%+v", evs)
	failed := data[errorData](t, evs[index(evs, "tls.reload_failed", "")]).Error
	assert.Equal(t, s.ConfigStatus().Certificate.LastError, failed, "the status and the event say the same")
	assert.Contains(t, failed, "server.tls.key_file")
	for _, p := range []string{cert, key, filepath.Dir(cert)} {
		assert.NotContains(t, failed, p, "a host path in the event")
		assert.NotContains(t, s.ConfigStatus().Certificate.LastError, p, "a host path in the status")
		assert.NotContains(t, s.logs.String(), p, "a host path in the log")
	}
}

// TestReloadFailedHidesConfigPath: a reload whose read of the config file
// fails says config.reload_failed naming "the config file", never its path
// as New was given it (relative, through a link), absolute or resolved; so
// do the status, the log and the API's answer.
func TestReloadFailedHidesConfigPath(t *testing.T) {
	r := newReceiver(t, false)
	dir := t.TempDir()
	realFile := filepath.Join(dir, "real-config.yaml")
	text := baseText() + hooksYAML("", httpTarget(r.url))
	require.NoError(t, os.WriteFile(realFile, []byte(text), 0o600))
	require.NoError(t, os.Symlink("real-config.yaml", filepath.Join(dir, "openstreamer.yaml")))
	opener := newScript(t).Open // it reads the fixture relative to the package
	t.Chdir(dir)
	logs := &lockedBuffer{}
	srv, err := New("openstreamer.yaml", Options{Version: "test", LogOut: logs, RequiredIterations: testIter, Open: opener})
	require.NoError(t, err)
	s := start(t, srv, filepath.Join(dir, "openstreamer.yaml"), logs)
	r.wait(t, 0, "server.started", "")

	restore := func() {
		t.Helper()
		_ = os.Chmod(realFile, 0o600)
		if fi, err := os.Stat(realFile); err == nil && fi.IsDir() {
			require.NoError(t, os.Remove(realFile))
		}
		require.NoError(t, os.WriteFile(realFile, []byte(text), 0o600))
	}
	rows := []struct {
		name  string
		spoil func(t *testing.T)
	}{
		{"unreadable", func(t *testing.T) {
			if os.Geteuid() == 0 {
				t.Skip("root reads a file of mode 000")
			}
			require.NoError(t, os.Chmod(realFile, 0)) // config: read: open <resolved path>: permission denied
		}},
		{"a directory", func(t *testing.T) {
			require.NoError(t, os.Remove(realFile))
			require.NoError(t, os.Mkdir(realFile, 0o700)) // config: <given path> is not a regular file
		}},
		{"mode 0644", func(t *testing.T) {
			require.NoError(t, os.Chmod(realFile, 0o644)) // config: <given path> must be mode 0600
		}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			defer restore()
			row.spoil(t)
			from := len(r.events())
			_, err := s.Reload(bg)
			require.Error(t, err)
			ev, at := r.wait(t, from, "config.reload_failed", "")
			got := data[errorData](t, ev).Error
			assert.Contains(t, got, "the config file")
			for _, p := range []string{dir, "openstreamer.yaml", "real-config.yaml"} {
				assert.NotContains(t, got, p, "a host path in the event")
			}
			// The status, the log and the API's answer name it alike.
			st := s.status().LastReloadError
			assert.Equal(t, got, st)
			res := s.do(http.MethodPost, "/api/v1/reload", "ops", "")
			assert.Equal(t, http.StatusConflict, res.code, res.body)
			assert.Contains(t, res.body, "the config file")
			r.wait(t, at+1, "config.reload_failed", "") // the API's reload's, before the next row
			for _, p := range []string{dir, "openstreamer.yaml", "real-config.yaml"} {
				assert.NotContains(t, st, p, "a host path in the status")
				assert.NotContains(t, logs.String(), p, "a host path in the log")
				assert.NotContains(t, res.body, p, "a host path in the answer")
			}
		})
	}
}

// TestHidePaths replaces the longer of two paths first, so a path that
// starts another is not cut into it.
func TestHidePaths(t *testing.T) {
	s := &Server{configNames: pathForms("c.yaml", "/etc/os/c.yaml")}
	s.started.TLS.CertFile, s.started.TLS.KeyFile = "/k/tls.pem", "/k/tls.pem.key"
	assert.Equal(t, "server.tls.key_file and server.tls.cert_file", s.hideTLSPaths("/k/tls.pem.key and /k/tls.pem"))
	assert.Equal(t, "open the config file: no; the config file", s.hideConfigPath("open /etc/os/c.yaml: no; c.yaml"))
	assert.Equal(t, []string{"/a/bb", "/a/b", "x"}, longestFirst([]string{"x", "", "/a/b", "/a/bb", "/a/b"}))
	none := &Server{}
	assert.Equal(t, "text", none.hideTLSPaths("text"))
}

func TestShutdownDeliversStops(t *testing.T) {
	t.Run("delivered", func(t *testing.T) {
		r := newReceiver(t, false)
		text := baseText(streamYAML("cam", "{hls: true}")) + hooksYAML("", httpTarget(r.url))
		s := testConfig(t, func(su *setup) { su.Text = text })
		s.generation("cam")
		r.wait(t, 0, "stream.started", "cam")
		s.stop()
		// Run returned: what the stop said is delivered already.
		evs := r.events()
		stopping, stopped := index(evs, "server.stopping", ""), index(evs, "stream.stopped", "cam")
		require.GreaterOrEqual(t, stopping, 0, "no server.stopping")
		require.GreaterOrEqual(t, stopped, 0, "no stream.stopped")
		assert.Less(t, stopping, stopped)
	})
	t.Run("a receiver that holds every request", func(t *testing.T) {
		r := newReceiver(t, true)
		s := testConfig(t, func(su *setup) { su.Text = baseText() + hooksYAML("", httpTarget(r.url)) })
		require.Eventually(t, func() bool { return r.held.Load() >= 1 }, waitFor, 5*time.Millisecond, "no request came")
		s.stop() // fails the test if Run does not return
		assert.Positive(t, r.held.Load(), "Run returned while the receiver held a request")
	})
}

func TestWebhookMetrics(t *testing.T) {
	r := newReceiver(t, false)
	s := testConfig(t, func(su *setup) { su.Text = baseText() + hooksYAML("", httpTarget(r.url)) })
	r.wait(t, 0, "server.started", "")
	require.Eventually(t, func() bool {
		return s.metric("openstreamer_webhook_delivered_total", "target", "ops") >= 1
	}, waitFor, 5*time.Millisecond)
	assert.InDelta(t, 1, s.metric("openstreamer_events_published_total", "type", "server.started"), 0)
	assert.InDelta(t, 0, s.metric("openstreamer_events_dropped_total"), 0)
	assert.InDelta(t, 0, s.metric("openstreamer_webhook_dropped_total", "target", "ops", "reason", "overflow"), 0)
}

// TestWebhookTestRoute drives POST /api/v1/webhooks/{name}/test through the
// server: a known target gets the event of the answer's id; an unknown one
// is 404.
func TestWebhookTestRoute(t *testing.T) {
	r := newReceiver(t, false)
	s := testConfig(t, func(su *setup) { su.Text = baseText() + hooksYAML("", httpTarget(r.url)) })
	res := s.do(http.MethodPost, "/api/v1/webhooks/ops/test", "ops", "")
	require.Equal(t, http.StatusAccepted, res.code, res.body)
	var ans struct{ ID string }
	require.NoError(t, json.Unmarshal([]byte(res.body), &ans))
	ev, _ := r.wait(t, 0, "webhook.test", "")
	assert.Equal(t, ans.ID, ev.ID)
	assert.Equal(t, uint64(0), ev.Seq)
	assert.JSONEq(t, `{"target":"ops"}`, string(ev.Data))
	res = s.do(http.MethodPost, "/api/v1/webhooks/nope/test", "ops", "")
	assert.Equal(t, http.StatusNotFound, res.code, res.body)
	// Each call counts one webhook.test as published, the 404 too (README,
	// OpenAPI).
	assert.InDelta(t, 2, s.metric("openstreamer_events_published_total", "type", "webhook.test"), 0)
}

// TestWebhookTestRouteBusy: a test event the target cannot queue, its
// queue of 1 holding the event the receiver holds in flight, is dropped at
// once and answered 503 (api.ErrWebhookBusy), never 500 or 202.
func TestWebhookTestRouteBusy(t *testing.T) {
	r := newReceiver(t, true)
	text := baseText() + hooksYAML("", httpTarget(r.url)+"      queue: 1\n")
	s := testConfig(t, func(su *setup) { su.Text = text })
	require.Eventually(t, func() bool { return r.held.Load() >= 1 }, waitFor, 5*time.Millisecond, "no request came")
	before := s.metric("openstreamer_webhook_dropped_total", "target", "ops", "reason", "overflow")
	res := s.do(http.MethodPost, "/api/v1/webhooks/ops/test", "ops", "")
	require.Equal(t, http.StatusServiceUnavailable, res.code, res.body)
	assert.Contains(t, res.body, `"unavailable"`)
	assert.Greater(t, s.metric("openstreamer_webhook_dropped_total", "target", "ops", "reason", "overflow"), before)
	assert.Equal(t, 1, s.target("ops").Queued, "the held event alone")
}

// TestWebhookConfig maps every field of a resolved target.
func TestWebhookConfig(t *testing.T) {
	w := config.Webhooks{FileRoot: "/srv/hooks", Targets: []config.WebhookTarget{
		{
			Name: "ops", URL: "https://h.example/x", Secret: "0123456789abcdef", Headers: map[string]string{"A": "b"},
			Events: []string{"stream.*"}, Streams: []string{"cam"}, TimeoutSec: 3, BatchMax: 7, BatchWaitMS: 40, Queue: 9, MaxAttempts: 4, Disabled: true,
		},
		{Name: "audit", File: "/srv/hooks/a.jsonl", ExceptStreams: []string{"test"}},
	}}
	got := webhookConfig(w, "/srv/started")
	assert.Equal(t, webhook.Config{FileRoot: "/srv/started", Targets: []webhook.Target{
		{
			Name: "ops", URL: "https://h.example/x", Secret: "0123456789abcdef", Headers: map[string]string{"A": "b"},
			Events: []string{"stream.*"}, Streams: []string{"cam"}, Timeout: 3 * time.Second, BatchMax: 7,
			BatchWait: 40 * time.Millisecond, Queue: 9, MaxAttempts: 4, Disabled: true,
		},
		{Name: "audit", File: "/srv/hooks/a.jsonl", ExceptStreams: []string{"test"}, Queue: 10000, MaxAttempts: 20, MaxBytes: 100 << 20, Keep: 5},
	}}, got)
	assert.Empty(t, webhookConfig(config.Webhooks{}, "").Targets)
}
