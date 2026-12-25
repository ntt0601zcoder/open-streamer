package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/tlstest"
)

// waitFor bounds every wait of these tests.
const waitFor = 30 * time.Second

const editorPW = "editor-password-1"

var realHash struct {
	once sync.Once
	hash string
	err  error
}

// editorHash is a hash of editorPW at the real iteration count: run has no
// way to lower it. It is made once: each costs about 0.2 s, more under
// -race.
func editorHash(t *testing.T) string {
	t.Helper()
	realHash.once.Do(func() { realHash.hash, realHash.err = auth.HashPassword(editorPW) })
	require.NoError(t, realHash.err)
	return realHash.hash
}

// lockedBuffer is an output of run that the test reads while it runs.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// streamEntry is a stream reading the fixture as a VOD input of the
// fixtures mount, which always loops.
func streamEntry(t *testing.T, name string) string {
	t.Helper()
	return "  - name: " + name + "\n    inputs:\n      - url: \"fixtures://h264_aac.ts\"\n    outputs: {hls: true}\n"
}

// fixturesDir is the absolute testdata/fixtures, the fixtures mount.
var fixturesDir = sync.OnceValue(func() string {
	p, err := filepath.Abs("../../testdata/fixtures")
	if err != nil {
		panic(fmt.Sprintf("the fixtures directory: %v", err))
	}
	return p
})

// configText is a config with every listener on an ephemeral loopback
// port, the editor ops with the hash, and the given stream entries; with
// entries, a vod section holds the fixtures mount, which streamEntry reads.
func configText(hash string, streams ...string) string {
	vod := ""
	if len(streams) > 0 {
		vod = "vod:\n  - name: fixtures\n    path: " + strconv.Quote(fixturesDir()) + "\n"
	}
	text := `version: 1
server:
  http: {listen: "127.0.0.1:0"}
  api: {listen: "127.0.0.1:0"}
  rtmp: {listen: "127.0.0.1:0"}
  rtsp: {listen: "127.0.0.1:0"}
  srt: {listen: "127.0.0.1:0"}
` + vod + `users:
  - name: ops
    role: editor
    password: "` + hash + `"
`
	if len(streams) == 0 {
		return text + "streams: []\n"
	}
	return text + "streams:\n" + strings.Join(streams, "")
}

func writeConfig(t *testing.T, text string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(text), mode))
	require.NoError(t, os.Chmod(path, mode))
	return path
}

// running is a run of the command with a config.
type running struct {
	t              *testing.T
	path           string
	stdout, stderr *lockedBuffer
	cancel         context.CancelFunc
	done           chan int
	addrs          map[string]string
}

// startRun runs the command with the config text until the test ends, and
// returns once it has printed its listeners.
func startRun(t *testing.T, text string, hup <-chan os.Signal) *running {
	t.Helper()
	r := &running{
		t: t, path: writeConfig(t, text, 0o600),
		stdout: &lockedBuffer{}, stderr: &lockedBuffer{},
		done: make(chan int, 1), addrs: map[string]string{},
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go func() {
		r.done <- run(ctx, []string{"-config", r.path}, strings.NewReader(""), r.stdout, r.stderr, hup)
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-r.done:
		case <-time.After(waitFor):
			assert.Fail(t, "run did not return")
		}
	})
	require.Eventually(t, func() bool { return strings.Contains(r.stdout.String(), "\nsrt ") }, waitFor, 5*time.Millisecond,
		"stderr: %s", r.stderr)
	for _, line := range strings.Split(strings.TrimSpace(r.stdout.String()), "\n") {
		name, addr, ok := strings.Cut(line, " ")
		require.True(t, ok, line)
		r.addrs[name] = addr
	}
	return r
}

// get sends an API GET as the editor and returns the status code and body.
func (r *running) get(path string) (int, string) {
	r.t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "http://"+r.addrs["api"]+path, nil)
	require.NoError(r.t, err)
	req.SetBasicAuth("ops", editorPW)
	res, err := (&http.Client{Timeout: waitFor}).Do(req)
	require.NoError(r.t, err)
	defer res.Body.Close()
	b, err := io.ReadAll(res.Body)
	require.NoError(r.t, err)
	return res.StatusCode, string(b)
}

// stop cancels the run and returns its exit code.
func (r *running) stop() int {
	r.t.Helper()
	r.cancel()
	select {
	case code := <-r.done:
		r.done <- code // for the cleanup
		return code
	case <-time.After(waitFor):
		require.Fail(r.t, "run did not return")
		return -1
	}
}

// reloads counts the reloads the server logged.
func (r *running) reloads() int {
	return strings.Count(r.stderr.String(), "config: reloaded")
}

// runOnce runs the command to its end.
func runOnce(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errOut bytes.Buffer
	code = run(context.Background(), args, strings.NewReader(""), &out, &errOut, nil)
	return code, out.String(), errOut.String()
}

func TestRun(t *testing.T) {
	code, out, _ := runOnce(t, "-version")
	assert.Equal(t, 0, code)
	assert.Equal(t, version+"\n", out)

	code, out, errOut := runOnce(t)
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "usage: openstreamer -config FILE")

	missing := filepath.Join(t.TempDir(), "missing.yaml")
	code, _, errOut = runOnce(t, "-config", missing)
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "the config file: no such file or directory")
	assert.NotContains(t, errOut, "missing.yaml", "a host path on stderr")

	// A stray argument is refused without being echoed.
	code, _, errOut = runOnce(t, "-config", "x.yaml", "hunter2-secret")
	assert.Equal(t, 2, code)
	assert.NotContains(t, errOut, "hunter2-secret")
	code, _, errOut = runOnce(t, "-nope")
	assert.Equal(t, 2, code)
	assert.Equal(t, "openstreamer: unknown or malformed flag\n"+usageText, errOut)
	// Neither is a flag the command does not have, nor a value it cannot
	// parse.
	for _, args := range [][]string{
		{"-password=hunter2-secret"}, {"--hunter2-secret"}, {"-version=hunter2-secret"}, {"-config"},
	} {
		code, out, errOut = runOnce(t, args...)
		assert.Equal(t, 2, code, args)
		assert.Empty(t, out)
		assert.Equal(t, "openstreamer: unknown or malformed flag\n"+usageText, errOut, args)
	}
	code, out, errOut = runOnce(t, "-h")
	assert.Equal(t, 0, code)
	assert.Empty(t, out)
	assert.Equal(t, usageText, errOut)

	hash := editorHash(t)
	if runtime.GOOS != "windows" {
		code, _, errOut = runOnce(t, "-config", writeConfig(t, configText(hash), 0o644))
		assert.Equal(t, 2, code)
		assert.Contains(t, errOut, "must be mode 0600")
		assert.NotContains(t, errOut, "pbkdf2")
	}
	for _, bad := range []string{
		configText(hash) + "colour: blue\n",
		strings.Replace(configText(hash), "editor", "viewer", 1), // no editor
		configText(hash, "  - name: cam\n    inputs: 7\n") + "  - {name: [\n",
		strings.Replace(configText(hash), hash, "hunter2-plaintext", 1),
	} {
		code, out, errOut = runOnce(t, "-config", writeConfig(t, bad, 0o600))
		assert.Equal(t, 2, code)
		assert.Empty(t, out, "no listener is announced")
		assert.NotEmpty(t, errOut)
		assert.NotContains(t, errOut, "pbkdf2")
		assert.NotContains(t, errOut, "hunter2")
	}

	// A good config: the five listeners, the API, a reload, a clean stop.
	hup := make(chan os.Signal, 1)
	text := configText(hash, streamEntry(t, "cam"))
	r := startRun(t, text, hup)
	assert.Regexp(t, regexp.MustCompile(`^http 127\.0\.0\.1:\d+\napi 127\.0\.0\.1:\d+\nrtmp 127\.0\.0\.1:\d+\nrtsp 127\.0\.0\.1:\d+\nsrt 127\.0\.0\.1:\d+\n$`), r.stdout.String())
	res, err := http.Get("http://" + r.addrs["api"] + "/healthz") //nolint:noctx // a test's one-line probe
	require.NoError(t, err)
	res.Body.Close()
	assert.Equal(t, http.StatusOK, res.StatusCode)
	status, body := r.get("/api/v1/version")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, version)
	status, _ = r.get("/api/v1/streams/two")
	require.Equal(t, http.StatusNotFound, status)

	require.NoError(t, os.WriteFile(r.path, []byte(text+streamEntry(t, "two")), 0o600))
	hup <- os.Interrupt // any value reloads
	require.Eventually(t, func() bool {
		status, _ := r.get("/api/v1/streams/two")
		return status == http.StatusOK
	}, waitFor, 20*time.Millisecond)
	// The stream is served before the reload's log line is written.
	require.Eventually(t, func() bool { return r.reloads() == 1 }, waitFor, 5*time.Millisecond,
		"one config: reloaded line")
	assert.Equal(t, 0, r.stop())
	assert.NotContains(t, r.stderr.String(), "pbkdf2")
}

func TestRealIterations(t *testing.T) {
	// 600000 iterations, as hash-password makes them, load and log in.
	r := startRun(t, configText(editorHash(t)), nil)
	status, body := r.get("/api/v1/streams")
	assert.Equal(t, http.StatusOK, status, body)
	assert.Equal(t, 0, r.stop())

	// One fewer is refused: run has no way to lower the floor.
	weak := auth.NewHash(editorPW, []byte("0123456789abcdef"), auth.MinIterations-1).String()
	code, out, errOut := runOnce(t, "-config", writeConfig(t, configText(weak), 0o600))
	assert.Equal(t, 2, code)
	assert.Empty(t, out)
	assert.Contains(t, errOut, "users[0]")
	assert.NotContains(t, errOut, "pbkdf2")
}

func TestHupLoop(t *testing.T) {
	// A signal pending when ctx has ended starts no reload: select picks
	// at random between the two ready cases, so this is tried many times.
	for range 200 {
		hup := make(chan os.Signal, 1)
		hup <- os.Interrupt
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		hupLoop(ctx, hup, func(context.Context) { assert.Fail(t, "a reload after ctx ended") })
	}
	// A nil channel, as on a system without SIGHUP, waits for ctx.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		hupLoop(ctx, nil, func(context.Context) { assert.Fail(t, "a reload without a signal") })
		close(done)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(waitFor):
		require.Fail(t, "hupLoop did not return")
	}
}

// TestExampleConfig checks the shipped example without starting a server
// from it: it does not load as shipped, parses once its placeholders are
// replaced by hashes, and names none of the ports the soak owns.
func TestExampleConfig(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	const placeholder = "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
	require.Equal(t, 2, strings.Count(text, placeholder))
	assert.NotContains(t, text, "pbkdf2-sha256$", "the example ships no credential")
	// As whole numbers: the example's RTMP port, 19350, is not 1935.
	assert.NotRegexp(t, regexp.MustCompile(`\b(1935|554|8554)\b`), text)
	_, err = config.Parse(b, config.Options{})
	require.Error(t, err, "the example loads with its placeholders")
	assert.Contains(t, err.Error(), "users[0].password")

	hash := auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String()
	p, err := config.Parse([]byte(strings.ReplaceAll(text, placeholder, hash)), config.Options{RequiredIterations: 1000})
	require.NoError(t, err)
	sec := p.Doc.Server
	assert.Equal(t, ":8080", sec.HTTP.Listen)
	assert.Equal(t, "127.0.0.1:8081", sec.API.Listen)
	assert.Equal(t, ":19350", sec.RTMP.Listen)
	assert.Equal(t, ":5554", sec.RTSP.Listen)
	assert.Equal(t, ":9999", sec.SRT.Listen)
	require.Len(t, p.Doc.Users, 2)
	assert.Equal(t, "editor", p.Doc.Users[0].Role)
	assert.Equal(t, "viewer", p.Doc.Users[1].Role)
	require.Len(t, p.Doc.Streams, 1)
	assert.True(t, sec.ConsoleOn())
	assert.True(t, sec.DocsOn())

	// The commented console line and the commented docs line each parse
	// uncommented, as written and as false, and leave the other switch on.
	for _, sw := range []struct {
		key       string
		field     func(config.Server) *bool
		on, other func(config.Server) bool
	}{
		{"console", func(s config.Server) *bool { return s.API.Console }, config.Server.ConsoleOn, config.Server.DocsOn},
		{"docs", func(s config.Server) *bool { return s.API.Docs }, config.Server.DocsOn, config.Server.ConsoleOn},
	} {
		line := "    # " + sw.key + ": true\n"
		require.Equal(t, 1, strings.Count(text, line), sw.key)
		for v, want := range map[string]bool{"true": true, "false": false} {
			edited := strings.Replace(strings.ReplaceAll(text, placeholder, hash), line, "    "+sw.key+": "+v+"\n", 1)
			p, err = config.Parse([]byte(edited), config.Options{RequiredIterations: 1000})
			require.NoError(t, err, "%s: %s", sw.key, v)
			require.NotNil(t, sw.field(p.Doc.Server), "%s: %s", sw.key, v)
			assert.Equal(t, want, sw.on(p.Doc.Server), "%s: %s", sw.key, v)
			assert.True(t, sw.other(p.Doc.Server), "%s: %s", sw.key, v)
		}
	}
	// The webhooks comment points at the events reference page, which is a
	// page of the docs.
	assert.NotContains(t, text, "README")
	assert.Contains(t, text, "the docs'\n# reference/events page lists them")
	_, err = fs.Stat(docs.Source(), "reference/events.md")
	require.NoError(t, err)
}

// exampleHeader is the placeholder header value of the example's commented
// HLS input under cam1.
const exampleHeader = "replace-with-the-origin-token"

// The placeholder secret and header value of the example's commented
// webhook target ops.
const (
	exampleHookSecret = "replace-with-the-output-of-openssl-rand-hex-32"
	exampleHookToken  = "replace-with-the-receiver-token"
)

// TestExampleMasksHeader checks that the config editor's view of the shipped
// example does not show the placeholder value of its commented-out header
// (R-D11: a lone "Authorization: ..." line in a comment), nor the commented
// webhook target's placeholder secret and header value (R-W8, F17).
func TestExampleMasksHeader(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	require.Contains(t, string(b), exampleHeader)
	out, err := config.Mask(b)
	require.NoError(t, err)
	assert.NotContains(t, string(out), exampleHeader)
	assert.Contains(t, string(out), "#     Authorization: xxxxx")
	for _, v := range []string{exampleHookSecret, exampleHookToken} {
		require.Contains(t, string(b), v)
		assert.NotContains(t, string(out), v, "the masked example shows a webhook placeholder")
	}
}

// TestExampleCommentedWebhooks uncomments the example's webhooks block and
// parses it, so that it keeps up with the section's rules.
func TestExampleCommentedWebhooks(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	const start = "# webhooks:\n"
	i := strings.Index(text, start)
	require.GreaterOrEqual(t, i, 0, "the example has no commented webhooks block")
	end := strings.Index(text[i:], "\n\n")
	require.Positive(t, end, "the webhooks block ends with a blank line")
	block := strings.Split(text[i:i+end], "\n")
	for n, line := range block {
		rest, ok := strings.CutPrefix(line, "# ")
		require.True(t, ok, "line %d of the block is not commented: %q", n, line)
		block[n] = rest
	}
	text = text[:i] + strings.Join(block, "\n") + text[i+end:]
	const placeholder = "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
	hash := auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String()
	p, err := config.Parse([]byte(strings.ReplaceAll(text, placeholder, hash)), config.Options{RequiredIterations: 1000})
	require.NoError(t, err)
	w := p.Doc.Webhooks
	assert.Equal(t, "/var/log/openstreamer", w.FileRoot)
	require.Len(t, w.Targets, 2)
	ops, audit := w.Targets[0], w.Targets[1]
	assert.Equal(t, "ops", ops.Name)
	assert.Equal(t, "https://hooks.example.com/openstreamer", ops.URL)
	assert.Equal(t, exampleHookSecret, ops.Secret)
	assert.Equal(t, map[string]string{"Authorization": "Bearer " + exampleHookToken}, ops.Headers)
	assert.Equal(t, []string{"stream.*", "input.switched", "input.failed"}, ops.Events)
	assert.Equal(t, []string{"cam1"}, ops.Streams)
	assert.Equal(t, 20, ops.MaxAttempts)
	assert.Equal(t, "audit", audit.Name)
	assert.Equal(t, "/var/log/openstreamer/events.jsonl", audit.File)
	assert.Equal(t, 5, audit.Keep)
}

// exampleTokenSecret is the placeholder secret of the example's commented
// sessions section.
const exampleTokenSecret = "replace-with-a-token-secret-from-openssl-rand-hex-32"

// TestExampleCommentedSessions uncomments the example's sessions block and
// parses it: its placeholder secret is refused, so that no server runs
// with a published key; with a real secret the block holds.
func TestExampleCommentedSessions(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	const start = "# sessions:\n"
	i := strings.Index(text, start)
	require.GreaterOrEqual(t, i, 0, "the example has no commented sessions block")
	end := strings.Index(text[i:], "\n\n")
	require.Positive(t, end, "the sessions block ends with a blank line")
	block := strings.Split(text[i:i+end], "\n")
	for n, line := range block {
		rest, ok := strings.CutPrefix(line, "# ")
		require.True(t, ok, "line %d of the block is not commented: %q", n, line)
		block[n] = rest
	}
	text = text[:i] + strings.Join(block, "\n") + text[i+end:]
	require.Contains(t, text, exampleTokenSecret)
	const placeholder = "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
	text = strings.ReplaceAll(text, placeholder, auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String())
	opt := config.Options{RequiredIterations: 1000}
	_, err = config.Parse([]byte(text), opt)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "sessions.token_secret: is a placeholder")
	assert.NotContains(t, err.Error(), exampleTokenSecret)

	const secret = "0123456789abcdef0123456789abcdef"
	p, err := config.Parse([]byte(strings.Replace(text, exampleTokenSecret, secret, 1)), opt)
	require.NoError(t, err)
	ses := p.Doc.Sessions
	assert.Equal(t, secret, ses.TokenSecret)
	assert.Equal(t, 30, ses.IdleTimeoutSec)
	assert.Equal(t, []string{"10.0.0.0/8"}, ses.TrustedProxies)
	assert.Equal(t, 86400, ses.MaxTokenTTLSec)
	assert.Equal(t, "/var/lib/openstreamer/geoip/country.mmdb", ses.GeoIPDB)
}

// examplePolicySecret is the placeholder secret of the example's commented
// playback policy, refused as such by the policies' check.
const examplePolicySecret = "replace-with-a-policy-secret-from-openssl-rand-hex-32"

// TestExampleCommentedPolicies uncomments the example's policies block and
// parses it, so that it keeps up with the section's rules: the placeholder
// secret is refused and masked, the block parses with a real one, and cam1's
// commented playback_policy names one of its policies.
func TestExampleCommentedPolicies(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	masked, err := config.Mask(b)
	require.NoError(t, err)
	assert.NotContains(t, string(masked), examplePolicySecret, "the masked example shows the policy's placeholder")

	const start = "# policies:\n"
	i := strings.Index(text, start)
	require.GreaterOrEqual(t, i, 0, "the example has no commented policies block")
	end := strings.Index(text[i:], "\n\n")
	require.Positive(t, end, "the policies block ends with a blank line")
	block := strings.Split(text[i:i+end], "\n")
	for n, line := range block {
		rest, ok := strings.CutPrefix(line, "# ")
		require.True(t, ok, "line %d of the block is not commented: %q", n, line)
		block[n] = rest
	}
	const line = "    # playback_policy: members\n"
	require.Equal(t, 1, strings.Count(text, line), "cam1's commented playback_policy")
	text = text[:i] + strings.Join(block, "\n") + text[i+end:]
	text = strings.Replace(text, line, "    playback_policy: members\n", 1)
	hash := auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String()
	text = strings.ReplaceAll(text, "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password", hash)
	_, err = config.Parse([]byte(text), config.Options{RequiredIterations: 1000})
	require.Error(t, err, "the placeholder secret is refused")
	assert.Contains(t, err.Error(), "token_secret")

	p, err := config.Parse([]byte(strings.ReplaceAll(text, examplePolicySecret, strings.Repeat("k", 32))), config.Options{RequiredIterations: 1000})
	require.NoError(t, err)
	require.Len(t, p.Doc.Policies, 2)
	assert.Equal(t, "members", p.Doc.Policies[0].Code)
	assert.True(t, p.Doc.Policies[0].RequireToken)
	require.NotNil(t, p.Doc.Streams[0].PlaybackPolicy)
	assert.Equal(t, "members", *p.Doc.Streams[0].PlaybackPolicy)
}

// TestExampleCommentedInputs uncomments the three commented inputs under
// cam1's inputs and parses them, so that they keep up with the spec.
func TestExampleCommentedInputs(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	const first = "      # - url: udp://239.0.0.1:5000\n"
	i := strings.Index(text, first)
	require.GreaterOrEqual(t, i, 0, "the example has no commented MPTS input under cam1")
	end := strings.Index(text[i:], "\n    # ")
	require.Positive(t, end, "the commented inputs end before cam1's next key")
	block := strings.Split(text[i:i+end], "\n")
	var kept []string
	for n, line := range block {
		rest, ok := strings.CutPrefix(line, "      # ")
		require.True(t, ok, "line %d of the block is not commented: %q", n, line)
		if strings.HasPrefix(rest, "- ") || strings.HasPrefix(rest, "  ") {
			kept = append(kept, "      "+rest)
		} // else a line of prose about the next input
	}
	text = text[:i] + strings.Join(kept, "\n") + text[i+end:]
	const placeholder = "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
	hash := auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String()
	p, err := config.Parse([]byte(strings.ReplaceAll(text, placeholder, hash)), config.Options{RequiredIterations: 1000})
	require.NoError(t, err)
	require.Len(t, p.Doc.Streams, 1)
	inputs := p.Doc.Streams[0].Inputs
	require.Len(t, inputs, 4)
	assert.Equal(t, "rtsp://camera.example/stream1", inputs[0].URL)
	assert.Equal(t, "udp://239.0.0.1:5000", inputs[1].URL)
	assert.Equal(t, 202, inputs[1].Program)
	assert.Equal(t, []int{258, 259}, inputs[1].PIDs)
	assert.Equal(t, "https://origin.example/live.m3u8", inputs[2].URL)
	assert.Equal(t, map[string]string{"Authorization": "Bearer " + exampleHeader}, inputs[2].Headers)
	assert.Equal(t, 20, inputs[2].TimeoutSec)
	assert.Equal(t, "movies://fallback/slate.mp4", inputs[3].URL)
}

// TestExampleCommentedStream uncomments the example's commented stream
// cam2, with its no_fallback and font keys, and parses it, so that the
// block keeps up with the spec.
func TestExampleCommentedStream(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	const start = "  # - name: cam2\n"
	i := strings.Index(text, start)
	require.GreaterOrEqual(t, i, 0, "the example has no commented stream cam2")
	block := strings.Split(strings.TrimRight(text[i:], "\n"), "\n")
	for n, line := range block {
		rest, ok := strings.CutPrefix(line, "  # ")
		require.True(t, ok, "line %d of the block is not commented: %q", n, line)
		for _, key := range []string{"# no_fallback:", "# font:"} {
			if trimmed := strings.TrimLeft(rest, " "); strings.HasPrefix(trimmed, key) {
				rest = rest[:len(rest)-len(trimmed)] + strings.TrimPrefix(trimmed, "# ")
			}
		}
		block[n] = "  " + rest
	}
	text = text[:i] + strings.Join(block, "\n") + "\n"
	const placeholder = "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
	hash := auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String()
	p, err := config.Parse([]byte(strings.ReplaceAll(text, placeholder, hash)), config.Options{RequiredIterations: 1000})
	require.NoError(t, err)
	require.Len(t, p.Doc.Streams, 2)
	cam2 := p.Doc.Streams[1]
	require.Equal(t, "cam2", cam2.Name)
	require.NotNil(t, cam2.Transcode)
	require.NotEmpty(t, cam2.Transcode.Renditions)
	assert.Equal(t, "nvenc", cam2.Transcode.Renditions[0].Encoder)
	assert.True(t, cam2.Transcode.Renditions[0].NoFallback)
	require.NotNil(t, cam2.Transcode.Watermark)
	assert.Equal(t, "brand.ttf", cam2.Transcode.Watermark.Font)
	assert.Equal(t, []string{"brand.ttf"}, cam2.Assets())
}

// TestExampleCommentedDVR uncomments the example's dvr section and cam1's
// live and dvr blocks and parses them, so that both keep up with the rules (R-DV4).
func TestExampleCommentedDVR(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	uncomment := func(start, indent, next string) {
		t.Helper()
		i := strings.Index(text, start)
		require.GreaterOrEqual(t, i, 0, "the example has no %q", start)
		end := strings.Index(text[i:], next)
		require.Positive(t, end, "the block %q ends with %q", start, next)
		block := strings.Split(text[i:i+end], "\n")
		for n, line := range block {
			rest, ok := strings.CutPrefix(line, indent+"# ")
			require.True(t, ok, "line %d of the block is not commented: %q", n, line)
			block[n] = indent + rest
		}
		text = text[:i] + strings.Join(block, "\n") + text[i+end:]
	}
	uncomment("# dvr:\n", "", "\n\n")
	uncomment("    # live:\n", "    ", "\n    # Record")
	uncomment("    # dvr:\n", "    ", "\n    outputs:")
	const placeholder = "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
	hash := auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String()
	p, err := config.Parse([]byte(strings.ReplaceAll(text, placeholder, hash)), config.Options{RequiredIterations: 1000})
	require.NoError(t, err)
	assert.Equal(t, "/var/lib/openstreamer/dvr", p.Doc.DVR.Dir)
	require.Len(t, p.Doc.Streams, 1)
	require.NotNil(t, p.Doc.Streams[0].DVR)
	assert.Equal(t, &spec.Live{SegmentSec: 2, WindowSegments: 6}, p.Doc.Streams[0].Live)
	assert.Equal(t, 24, p.Doc.Streams[0].DVR.RetentionHours)
	assert.Equal(t, 20480, p.Doc.Streams[0].DVR.MaxSizeMB)
}

// TestExampleCommentedCORS uncomments the example's cors block under
// server.api and parses it, so that it keeps up with the block's rules
// (P-13).
func TestExampleCommentedCORS(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	const start, indent, next = "    # cors:\n", "    ", "\n  # The shared RTMP listener"
	i := strings.Index(text, start)
	require.GreaterOrEqual(t, i, 0, "the example has no commented cors block")
	end := strings.Index(text[i:], next)
	require.Positive(t, end, "the cors block ends before rtmp's comment")
	block := strings.Split(text[i:i+end], "\n")
	for n, line := range block {
		rest, ok := strings.CutPrefix(line, indent+"# ")
		require.True(t, ok, "line %d of the block is not commented: %q", n, line)
		block[n] = indent + rest
	}
	text = text[:i] + strings.Join(block, "\n") + text[i+end:]
	const placeholder = "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
	hash := auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String()
	p, err := config.Parse([]byte(strings.ReplaceAll(text, placeholder, hash)), config.Options{RequiredIterations: 1000})
	require.NoError(t, err)
	c := p.Doc.Server.API.CORS
	assert.Equal(t, []string{"http://127.0.0.1:8090"}, c.Origins)
	assert.Equal(t, []string{"GET", "HEAD", "PUT", "DELETE", "POST"}, c.Methods)
	assert.Equal(t, []string{"Authorization", "If-Match", "If-None-Match", "Content-Type"}, c.Headers)
	assert.Equal(t, []string{"ETag", "Retry-After"}, c.ExposeHeaders)
	assert.False(t, c.Credentials)
	require.NotNil(t, c.MaxAgeSec)
	assert.Equal(t, 600, *c.MaxAgeSec)
	// Every key but expose_headers is written at its default.
	var d config.Server
	d.API.CORS = c
	d.API.CORS.Origins, d.API.CORS.ExposeHeaders = nil, nil
	assert.Empty(t, config.Server{}.Diff(d))

	// The config editor shows the block as written: it holds no secret.
	uncommented := strings.Join(block, "\n")
	out, err := config.Mask([]byte(text))
	require.NoError(t, err)
	assert.Contains(t, string(out), uncommented)
}

// The TLS listeners are printed after their plain siblings, as bound.
func TestRunPrintsTLS(t *testing.T) {
	cert, key := tlstest.NewCA(t).Files(t, t.TempDir(), "127.0.0.1", "localhost")
	text := configText(editorHash(t))
	for _, name := range []string{"http", "api", "rtmp", "rtsp"} {
		text = strings.Replace(text, name+`: {listen: "127.0.0.1:0"}`, name+`: {listen: "127.0.0.1:0", tls_listen: "127.0.0.1:0"}`, 1)
	}
	text = strings.Replace(text, "server:\n", "server:\n  tls: {cert_file: \""+cert+"\", key_file: \""+key+"\"}\n", 1)
	r := startRun(t, text, nil)
	lines := strings.Split(strings.TrimSpace(r.stdout.String()), "\n")
	names := make([]string, 0, len(lines))
	for _, line := range lines {
		name, addr, ok := strings.Cut(line, " ")
		require.True(t, ok, line)
		names = append(names, name)
		host, port, err := net.SplitHostPort(addr)
		require.NoError(t, err, line)
		assert.Equal(t, "127.0.0.1", host, line)
		assert.NotEqual(t, "0", port, line)
	}
	assert.Equal(t, []string{"http", "https", "api", "api-tls", "rtmp", "rtmps", "rtsp", "rtsps", "srt"}, names)
	for _, name := range []string{"https", "api-tls", "rtmps", "rtsps"} {
		// Each is a TLS listener: a handshake gets a certificate.
		c, err := tls.Dial("tcp", r.addrs[name], &tls.Config{InsecureSkipVerify: true}) //nolint:gosec,noctx // only that TLS is spoken
		require.NoError(t, err, name)
		require.NoError(t, c.Close())
	}
	assert.Equal(t, 0, r.stop())
}

// startText names the config file "the config file" in every form of its
// path, and any other path an os error carries "a file".
func TestStartText(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no symlink without privileges")
	}
	dir := t.TempDir()
	cfg := filepath.Join(dir, "os.yaml")
	require.NoError(t, os.WriteFile(cfg, nil, 0o600))
	link := filepath.Join(dir, "link.yaml")
	require.NoError(t, os.Symlink("os.yaml", link))
	err := errors.Join(
		fmt.Errorf("config: %s must be mode 0600", link),
		&fs.PathError{Op: "open", Path: cfg, Err: syscall.EACCES},
		&fs.PathError{Op: "open", Path: "/srv/certs/key.pem", Err: syscall.ENOENT},
	)
	got := startText(err, link)
	assert.Equal(t, "config: the config file must be mode 0600\nopen the config file: permission denied\nopen a file: no such file or directory", got)
	assert.NotContains(t, got, dir)
}

// uncomment strips "# " from every line of the block of text that starts
// with start and ends at a blank line; with yamlOnly, only from the lines
// that are commented YAML of a list ("# - " or "#   " after the indent),
// leaving prose comments as they are.
func uncomment(t *testing.T, text, start string, yamlOnly bool) string {
	t.Helper()
	i := strings.Index(text, start)
	require.GreaterOrEqual(t, i, 0, "the example has no %q", start)
	end := strings.Index(text[i:], "\n\n")
	require.Positive(t, end, "the block ends with a blank line")
	block := strings.Split(text[i:i+end], "\n")
	for n, line := range block {
		indent := len(line) - len(strings.TrimLeft(line, " "))
		rest, ok := strings.CutPrefix(line[indent:], "# ")
		require.True(t, ok, "line %d of the block is not commented: %q", n, line)
		if yamlOnly && !strings.HasPrefix(rest, "- ") && !strings.HasPrefix(rest, "  ") {
			continue
		}
		block[n] = line[:indent] + rest
	}
	return text[:i] + strings.Join(block, "\n") + text[i+end:]
}

// TestExampleCommentedTemplates uncomments the example's templates block,
// its sessions block (publish_auth needs the secret) and its commented
// publish streams, and parses them, so that they keep up with the rules
// of templates and publish:// (M6.5).
func TestExampleCommentedTemplates(t *testing.T) {
	b, err := os.ReadFile("openstreamer.example.yaml")
	require.NoError(t, err)
	text := string(b)
	text = uncomment(t, text, "# templates:\n", false)
	text = uncomment(t, text, "# sessions:\n", false)
	text = uncomment(t, text, "  # - name: studio\n", true)
	const placeholder = "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
	text = strings.ReplaceAll(text, placeholder, auth.NewHash(editorPW, []byte("0123456789abcdef"), 1000).String())
	text = strings.Replace(text, exampleTokenSecret, "0123456789abcdef0123456789abcdef", 1)
	p, err := config.Parse([]byte(text), config.Options{RequiredIterations: 1000, Listens: ingest.Listens})
	require.NoError(t, err)
	require.Len(t, p.Doc.Templates, 1)
	cams := p.Doc.Templates[0]
	assert.Equal(t, "cams", cams.Name)
	assert.Equal(t, []string{"cams"}, cams.Prefixes)
	assert.True(t, cams.PublishAuth)
	assert.Equal(t, 50, cams.MaxStreams)
	require.Len(t, cams.Inputs, 1)
	assert.Equal(t, "publish://", cams.Inputs[0].URL)
	require.Len(t, p.Doc.Streams, 3)
	names := []string{p.Doc.Streams[0].Name, p.Doc.Streams[1].Name, p.Doc.Streams[2].Name}
	assert.Equal(t, []string{"cam1", "studio", "lobby"}, names)
	assert.True(t, p.Doc.Streams[1].Publishes())
	assert.Equal(t, "cams", p.Doc.Streams[2].Template)
}
