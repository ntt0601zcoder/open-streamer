package e2e

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// The console smoke test (M6b, Task 21) runs the console's Playwright suite
// (its e2e/ directory, Task 20) against a fresh in-process server, in
// embedded mode: the console is the one the API listener serves under
// /console/. It is opt-in: OS_CONSOLE_SMOKE names a console checkout, and
// make console-smoke sets it. The suite runs in the pinned Playwright
// image, which only runs the tests (R-CN14); the site it drives is
// OS_CONSOLE_SMOKE_SITE when set (make console-smoke builds the checkout's
// site/ while console.lock is not a release), the embedded one otherwise.
//
// The server holds what the suite's env contract (the checkout's
// e2e/README.md) lists, with names of its own: four users with random
// passwords, a random token secret, two playback policies, the templates
// prot (play_auth and an SRT passphrase), cfg and the prefix template cams,
// every stream of the contract but the ladder's on the looped fixture
// (fixtureSource), and a runtime stream, cams-cam1, pushed with pkg/rtmp
// for the whole run. Its specs change the server's state, so every run
// starts a server of its own (the ruling).

const (
	// consoleImage is the Playwright image Task 0 chose, pinned by digest
	// as the console repo pins it (scripts/e2e-local.sh, its CI).
	consoleImage = "mcr.microsoft.com/playwright:v1.65.1-noble@sha256:1507cbfc550a63a6b7396791ca4f00df17beb56342d2447b3f106c306f525579"
	// consolePlaywright is the @playwright/test version of that image: the
	// checkout's package.json must pin the same one.
	consolePlaywright = "1.65.1"
	// consoleRun bounds the whole container run, npm ci included.
	consoleRun = 25 * time.Minute

	// The names the suite sees through the env contract.
	consoleOpen     = "osc-open"
	consoleProt     = "osc-prot"
	consoleEdit     = "osc-edit"
	consoleInherit  = "osc-inherit"
	consoleKick     = "osc-kick"
	consoleEvents   = "osc-events"
	consoleCfg      = "osc-cfg"
	consoleProtTmpl = "prot"
	consoleCfgTmpl  = "cfg"
	consoleRuntime  = "cams-cam1"
	consoleHeader   = "X-Osc-E2e-Key"

	// The fixtures of the contract's OSC_E2E_V201 but the ladder streams:
	// this server has no transcoder, so the tests that need one skip.
	consoleSwitch   = "osc-switch"
	consolePolicy   = "osc-policy"
	consoleReqToken = "osc-reqtok"
	consoleDeny     = "osc-deny"
	consoleRequire  = "osc-require"
)

// consoleUser is one test user of the contract.
type consoleUser struct {
	env, name, role, password string
	streams                   []string
}

// consoleSecrets are the run's secrets: each is a sentinel no output may
// hold.
type consoleSecrets struct {
	users                           []consoleUser
	tokenSecret, header, passphrase string
}

// sentinels lists every secret, each with what it is.
func (s consoleSecrets) sentinels() map[string]string {
	out := map[string]string{
		s.tokenSecret: "sessions.token_secret",
		s.header:      "the edit stream's header value",
		s.passphrase:  "template prot's srt_passphrase",
	}
	for _, u := range s.users {
		out[u.password] = "the password of " + u.name
	}
	return out
}

// basics lists each user's Basic credentials, base64(name:password), with
// whose they are: a sentinel's raw form does not match an Authorization
// header. They are the harness's own (hidden, consoleNoLeak), not passed
// to the suite.
func (s consoleSecrets) basics() map[string]string {
	out := map[string]string{}
	for _, u := range s.users {
		out[base64.StdEncoding.EncodeToString([]byte(u.name+":"+u.password))] = "the Basic credentials of " + u.name
	}
	return out
}

func consoleRand(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b) // crypto/rand.Read never fails (Go 1.24+)
	return b
}

// newConsoleSecrets makes the users and the secrets. A password is URL-safe
// base64, so no sentinel holds the comma that separates OSC_E2E_SENTINELS.
func newConsoleSecrets() consoleSecrets {
	users := []consoleUser{
		{env: "EDITOR", name: "e2e-editor", role: "editor"},
		{env: "EVENTS_EDITOR", name: "e2e-events", role: "editor"},
		{env: "VIEWER", name: "e2e-viewer", role: "viewer"},
		{env: "TOKENUSER", name: "e2e-token", role: "token", streams: []string{consoleOpen, consoleProt}},
	}
	for i := range users {
		users[i].password = base64.RawURLEncoding.EncodeToString(consoleRand(18))
	}
	return consoleSecrets{
		users:       users,
		tokenSecret: hex.EncodeToString(consoleRand(32)),
		header:      "osc-e2e-header-" + hex.EncodeToString(consoleRand(12)),
		passphrase:  "osc-e2e-pass-" + hex.EncodeToString(consoleRand(12)),
	}
}

// consoleConfig is the server's config: every listener on 127.0.0.1:0, the
// harness's VOD mounts (fixtures first, which holds h264_aac.mp4 at its
// root), assets_dir and dvr.dir, the sessions section, the templates and
// the streams of the contract. Template cfg's outputs are block lines
// with no comment, which config.spec edits by keystrokes.
func consoleConfig(s consoleSecrets, assets, dvr, src string) string {
	var b strings.Builder
	w := func(format string, a ...any) { fmt.Fprintf(&b, format+"\n", a...) }
	q := strconv.Quote
	w("# The console smoke test's config (M6b, Task 21).")
	w("version: 1")
	w("server:")
	w("  http: {listen: \"127.0.0.1:0\"}")
	w("  api: {listen: \"127.0.0.1:0\"}")
	w("  rtmp: {listen: \"127.0.0.1:0\"}")
	w("  rtsp: {listen: \"127.0.0.1:0\"}")
	w("  srt: {listen: \"127.0.0.1:0\"}")
	w("  assets_dir: %s", q(assets))
	w("  log: {level: info, format: json}")
	w("users:")
	for _, u := range s.users {
		w("  - name: %s", u.name)
		w("    role: %s", u.role)
		if len(u.streams) > 0 {
			w("    streams: [%s]", strings.Join(u.streams, ", "))
		}
		w("    password: %s", q(auth.NewHash(u.password, consoleRand(16), auth.Iterations).String()))
	}
	w("sessions:")
	w("  token_secret: %s", q(s.tokenSecret))
	w("  idle_timeout_sec: 120")
	b.WriteString(srvVOD())
	w("dvr:")
	w("  dir: %s", q(dvr))
	w("policies:")
	w("  - code: %s", consoleDeny)
	w("    deny_ips: [\"127.0.0.0/8\", \"::1/128\"]")
	w("  - code: %s", consoleRequire)
	w("    require_token: true")
	w("templates:")
	w("  - name: %s", consoleProtTmpl)
	w("    outputs:")
	w("      hls: true")
	w("      srt: true")
	w("      play_auth: true")
	w("      srt_passphrase: %s", q(s.passphrase))
	w("  - name: %s", consoleCfgTmpl)
	w("    outputs:")
	w("      hls: true")
	w("      dash: false")
	w("  - name: cams")
	w("    prefixes: [cams]")
	w("    max_streams: 4")
	w("    inputs:")
	w("      - url: \"publish://\"")
	w("    outputs:")
	w("      hls: true")
	w("streams:")
	in := q(src)
	w("  - name: %s", consoleOpen)
	w("    inputs:")
	w("      - url: %s", in)
	w("    outputs:")
	w("      hls: true")
	w("      dash: true")
	w("      httpts: true")
	w("  - name: %s", consoleProt)
	w("    template: %s", consoleProtTmpl)
	w("    inputs:")
	w("      - url: %s", in)
	w("    dvr:")
	w("      retention_hours: 1")
	w("  - name: %s", consoleEdit)
	w("    inputs:")
	w("      - url: %s", in)
	w("      - url: \"http://127.0.0.1:9/never.ts\"")
	w("        headers:")
	w("          %s: %s", consoleHeader, q(s.header))
	w("        timeout_sec: 7")
	w("    outputs:")
	w("      hls: true")
	w("  - name: %s", consoleInherit)
	w("    template: %s", consoleProtTmpl)
	w("    inputs:")
	w("      - url: %s", in)
	for _, name := range []string{consoleKick, consoleEvents} {
		w("  - name: %s", name)
		w("    inputs:")
		w("      - url: %s", in)
		w("    outputs:")
		w("      hls: true")
	}
	w("  - name: %s", consoleCfg)
	w("    template: %s", consoleCfgTmpl)
	w("    inputs:")
	w("      - url: %s", in)
	w("  - name: %s", consoleSwitch)
	w("    inputs:")
	w("      - url: %s", in)
	w("      - url: \"fixtures://h264_aac_loop.ts\"")
	w("    outputs:")
	w("      hls: true")
	w("      httpts: true")
	for _, s := range [][2]string{{consolePolicy, consoleDeny}, {consoleReqToken, consoleRequire}} {
		w("  - name: %s", s[0])
		w("    inputs:")
		w("      - url: %s", in)
		w("    outputs:")
		w("      hls: true")
		w("      httpts: true")
		w("    playback_policy: %s", s[1])
	}
	return b.String()
}

// consoleEnv is the env contract of an embedded run: no
// OSC_E2E_LISTED_NAME and no OSC_E2E_UNLISTED_CONSOLE_URL, so
// standalone.spec skips, and no OSC_E2E_TLS_CONSOLE_URL, so loopback.spec
// skips (its https page against an http server is a standalone shape).
func consoleEnv(s consoleSecrets, api string) []string {
	env := []string{
		"OSC_E2E_MODE=embedded",
		"OSC_E2E_CONSOLE_URL=http://" + api + "/console/",
		"OSC_E2E_SERVER_URL=http://" + api,
		"OSC_E2E_OPEN_STREAM=" + consoleOpen,
		"OSC_E2E_PROTECTED_STREAM=" + consoleProt,
		"OSC_E2E_EDIT_STREAM=" + consoleEdit,
		"OSC_E2E_INHERIT_STREAM=" + consoleInherit,
		"OSC_E2E_KICK_STREAM=" + consoleKick,
		"OSC_E2E_EVENTS_STREAM=" + consoleEvents,
		"OSC_E2E_CONFIG_TEMPLATE=" + consoleCfgTmpl,
		"OSC_E2E_CONFIG_STREAM=" + consoleCfg,
		"OSC_E2E_RUNTIME_STREAM=" + consoleRuntime,
		"OSC_E2E_V201=1",
		"OSC_E2E_SWITCH_STREAM=" + consoleSwitch,
		"OSC_E2E_POLICY_STREAM=" + consolePolicy,
		"OSC_E2E_REQTOKEN_STREAM=" + consoleReqToken,
		"OSC_E2E_DENY_POLICY=" + consoleDeny,
		"OSC_E2E_REQUIRE_POLICY=" + consoleRequire,
	}
	for _, u := range s.users {
		env = append(env, "OSC_E2E_"+u.env+"="+u.name, "OSC_E2E_"+u.env+"_PASSWORD="+u.password)
	}
	sent := slices.Sorted(func(yield func(string) bool) {
		for v := range s.sentinels() {
			if !yield(v) {
				return
			}
		}
	})
	env = append(env, "OSC_E2E_SENTINELS="+strings.Join(sent, ","))
	if ci := os.Getenv("CI"); ci != "" && !strings.ContainsAny(ci, "\r\n") {
		env = append(env, "CI="+ci) // forbidOnly
	}
	return env
}

// TestConsoleSmoke runs the console's Playwright suite against a fresh
// in-process server, then checks what the specs leave behind:
//
//   - written by no spec: the token secret and prot's passphrase are still
//     in the config file;
//   - streams.spec's secret round trip: the edit stream's header value is
//     unchanged;
//   - streams.spec's C-2 row: the inherit stream's own outputs hold prot's
//     passphrase and play_auth, and its resolved play_auth is on;
//   - config.spec: template cfg holds that spec's outputs edit (dash on);
//   - /metrics and the server's whole log hold no sentinel, the log no
//     token= value and no host path of the run.
func TestConsoleSmoke(t *testing.T) {
	checkout := os.Getenv("OS_CONSOLE_SMOKE")
	if checkout == "" {
		t.Skip("set OS_CONSOLE_SMOKE to a console checkout to run the browser smoke test (make console-smoke)")
	}
	checkout, err := filepath.Abs(checkout)
	require.NoError(t, err)
	consoleCheckout(t, checkout)
	docker, err := exec.LookPath("docker")
	require.NoError(t, err, "the smoke test runs the suite in docker")

	// An error of the paths below is printed without its path
	// (e2ePathless): they are host paths, the operator's or the run's.
	var site fs.FS
	siteDir := os.Getenv("OS_CONSOLE_SMOKE_SITE")
	if siteDir != "" {
		_, err := os.Stat(filepath.Join(siteDir, "index.html"))
		require.NoError(t, e2ePathless(err), "OS_CONSOLE_SMOKE_SITE must be a built site/ (its index.html)")
		site = os.DirFS(siteDir)
	}

	// The server.
	s := newConsoleSecrets()
	assets, dvr, confDir := t.TempDir(), t.TempDir(), t.TempDir()
	path := filepath.Join(confDir, "openstreamer.yaml")
	require.NoError(t, e2ePathless(os.WriteFile(path, []byte(consoleConfig(s, assets, dvr, fixtureSource(t))), 0o600)))
	// config.spec writes a user with a password hash of the real strength, so
	// this server asks for it too.
	m := startServerWith(t, path, server.Options{ConsoleSite: site, RequiredIterations: auth.Iterations})
	editor := s.users[0]
	m = m.as(editor.name, editor.password)
	pollUntil(t, serverWait, func() bool {
		return m.do(t, http.MethodGet, "/healthz", nil).code == http.StatusOK
	}, "the server's /healthz")

	// The runtime stream, pushed for the whole run.
	stopPush := consolePush(t, "rtmp://"+m.addrs.RTMP+"/cams/cam1")
	t.Cleanup(stopPush)
	pollUntil(t, serverWait, func() bool {
		code, body := m.get(t, "/api/v1/streams")
		var l apList
		return code == http.StatusOK && json.Unmarshal(body, &l) == nil && slices.Contains(l.runtimeNames(), consoleRuntime)
	}, "the runtime stream %s", consoleRuntime)

	// The suite.
	hidden := map[string]string{}
	for v, what := range s.sentinels() {
		hidden[v] = "<" + what + ">"
	}
	for v, what := range s.basics() {
		hidden[v] = "<" + what + ">"
	}
	work := t.TempDir()
	// The config the suite reads over the API holds the VOD mounts and the
	// input URLs (fixtures, scratch), so a failing spec may print them.
	paths := []string{checkout, work, confDir, assets, dvr, e2eFixtures(), e2eScratch()}
	// The site's absolute path only: a relative value (site, say) would
	// match ordinary text.
	if siteDir != "" {
		if abs, err := filepath.Abs(siteDir); err == nil {
			paths = append(paths, abs)
		}
	}
	for _, p := range paths {
		hidden[p] = "<a host path>"
	}
	copyDir := filepath.Join(work, "console")
	require.NoError(t, e2ePathless(consoleCopy(checkout, copyDir)))
	envFile := filepath.Join(work, "e2e.env")
	require.NoError(t, e2ePathless(os.WriteFile(envFile, []byte(strings.Join(consoleEnv(s, m.addrs.API), "\n")+"\n"), 0o600)))
	runErr := consoleRunSuite(t, docker, copyDir, envFile, hidden)
	assert.NoError(t, e2ePathless(runErr), "the console's Playwright suite (its output is above, sentinels hidden)")

	// What the specs leave in the config file.
	text, err := os.ReadFile(path)
	require.NoError(t, e2ePathless(err))
	p, err := config.Parse(text, config.Options{RequiredIterations: auth.Iterations})
	require.NoError(t, err, "the config file after the run")
	assert.Equal(t, s.tokenSecret, p.Doc.Sessions.TokenSecret, "sessions.token_secret changed: a save dropped a secret")
	if prot, ok := p.Templates[consoleProtTmpl]; assert.True(t, ok, "template prot") && assert.NotNil(t, prot.Outputs) {
		assert.Equal(t, s.passphrase, prot.Outputs.SRTPassphrase, "template prot's srt_passphrase changed")
	}
	if cfg, ok := p.Templates[consoleCfgTmpl]; assert.True(t, ok, "template cfg") && assert.NotNil(t, cfg.Outputs) {
		assert.True(t, cfg.Outputs.DASH, "template cfg's outputs lack config.spec's edit (dash: true)")
	}
	streams := map[string]spec.Stream{}
	for _, sp := range p.Doc.Streams {
		streams[sp.Name] = sp
	}
	edit, ok := streams[consoleEdit]
	if assert.True(t, ok, "the edit stream") {
		var values []string
		for _, in := range edit.Inputs {
			for _, v := range in.Headers {
				values = append(values, v)
			}
		}
		assert.Equal(t, []string{s.header}, values, "the edit stream's header value changed (streams.spec's secret round trip)")
	}
	inherit, ok := streams[consoleInherit]
	if assert.True(t, ok, "the inherit stream") && assert.NotNil(t, inherit.Outputs, "the inherit stream's own outputs (streams.spec's C-2 row)") {
		assert.Equal(t, s.passphrase, inherit.Outputs.SRTPassphrase, "the inherit stream's own srt_passphrase is not prot's")
		assert.True(t, inherit.Outputs.PlayAuth, "the inherit stream's own play_auth")
	}
	code, body := m.get(t, "/api/v1/streams/"+consoleInherit+"/resolved")
	if assert.Equal(t, http.StatusOK, code, "the inherit stream's resolved document") {
		var resolved spec.Stream
		require.NoError(t, json.Unmarshal(body, &resolved))
		assert.True(t, resolved.Outputs != nil && resolved.Outputs.PlayAuth, "the inherit stream's resolved play_auth")
	}

	// No sentinel in /metrics, nor in the whole log once the server stopped.
	code, body = m.get(t, "/metrics")
	require.Equal(t, http.StatusOK, code)
	consoleNoLeak(t, "/metrics", string(body), s, paths)
	stopPush()
	m.stop()
	logs := m.logs.String()
	require.NotEmpty(t, logs)
	consoleNoLeak(t, "the server's log", logs, s, []string{confDir, assets, dvr, e2eFixtures(), e2eScratch()})
}

// consoleCheckout fails the test unless dir is a console checkout whose
// Playwright is the image's.
func consoleCheckout(t *testing.T, dir string) {
	t.Helper()
	for _, f := range []string{"package-lock.json", "playwright.config.ts", "e2e/fixtures.ts"} {
		_, err := os.Stat(filepath.Join(dir, f))
		require.NoError(t, e2ePathless(err), "OS_CONSOLE_SMOKE is not a console checkout (no %s)", f)
	}
	b, err := os.ReadFile(filepath.Join(dir, "package.json"))
	require.NoError(t, e2ePathless(err), "OS_CONSOLE_SMOKE has no package.json")
	var pkg struct {
		Dev map[string]string `json:"devDependencies"`
	}
	require.NoError(t, json.Unmarshal(b, &pkg), "the checkout's package.json")
	require.Equal(t, consolePlaywright, pkg.Dev["@playwright/test"],
		"the checkout's @playwright/test must be the pinned image's (%s)", consoleImage)
}

// consoleSkip are the entries of the checkout's root that consoleCopy
// leaves out: what npm ci, a build or a run makes, and the repository.
var consoleSkip = map[string]bool{
	"node_modules": true, ".git": true, ".e2e-bin": true, "site": true,
	"test-results": true, "playwright-report": true, "coverage": true,
}

// consoleCopy copies the checkout src into dst, which it makes: the directories
// and regular files, without consoleSkip's entries at its root and without
// links. The container's npm ci and test run write into the copy, never into
// the checkout.
func consoleCopy(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		if rel != "." && filepath.Dir(rel) == "." && consoleSkip[d.Name()] {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		to := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return os.MkdirAll(to, 0o700)
		case d.Type().IsRegular():
			info, err := d.Info()
			if err != nil {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			return os.WriteFile(to, b, info.Mode().Perm()|0o600)
		default:
			return nil
		}
	})
}

// consoleRunSuite runs npm ci and playwright test in the pinned image, on
// the copy, with the env file. Each line of its output goes to the test's
// log with every key of hidden replaced by its value and every token=
// value but the mask hidden. The run is bounded by consoleRun; a timeout,
// or the test's end, stops the container.
func consoleRunSuite(t *testing.T, docker, copyDir, envFile string, hidden map[string]string) error {
	t.Helper()
	name := "osv2-console-smoke-" + strconv.Itoa(os.Getpid())
	stop := func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		c := exec.CommandContext(ctx, docker, "stop", name)
		c.Stdout, c.Stderr = io.Discard, io.Discard
		_ = c.Run()
	}
	t.Cleanup(stop)
	// An INT or TERM (an interrupted make console-smoke, a cancelled CI
	// job) stops the container rather than killing the test before its
	// cleanup could.
	ctx, unhook := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer unhook()
	ctx, cancel := context.WithTimeout(ctx, consoleRun)
	defer cancel()
	cmd := exec.CommandContext(ctx, docker, "run", "--rm", "--name", name,
		"--network", "host", "--ipc=host",
		"--user", strconv.Itoa(os.Getuid())+":"+strconv.Itoa(os.Getgid()), "-e", "HOME=/tmp",
		"-v", copyDir+":/w", "-w", "/w", "--env-file", envFile,
		consoleImage, "sh", "-c", "npm ci --ignore-scripts && npx playwright test")
	cmd.Cancel = func() error {
		stop()
		return cmd.Process.Kill()
	}
	cmd.WaitDelay = time.Minute
	out := &consoleLines{t: t, hidden: hidden}
	cmd.Stdout, cmd.Stderr = out, out
	err := cmd.Run()
	out.flush()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return fmt.Errorf("the run did not end within %s", consoleRun)
	case ctx.Err() != nil:
		return errors.New("the run was interrupted")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return fmt.Errorf("the container exited %d", exit.ExitCode())
	}
	return err
}

// consoleLines is the container's output, logged a scrubbed line at a time.
type consoleLines struct {
	t      *testing.T
	hidden map[string]string
	mu     sync.Mutex
	buf    []byte
}

func (l *consoleLines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.buf = append(l.buf, p...)
	for {
		i := slices.Index(l.buf, '\n')
		if i < 0 {
			break
		}
		l.t.Log(consoleScrub(string(l.buf[:i]), l.hidden))
		l.buf = l.buf[i+1:]
	}
	return len(p), nil
}

func (l *consoleLines) flush() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.buf) > 0 {
		l.t.Log(consoleScrub(string(l.buf), l.hidden))
		l.buf = nil
	}
}

// consoleNoLeak fails the test when text holds a sentinel, a token= value
// other than the mask, or one of paths. It names what, never the value.
func consoleNoLeak(t *testing.T, where, text string, s consoleSecrets, paths []string) {
	t.Helper()
	for v, what := range s.sentinels() {
		assert.NotContains(t, text, v, "%s holds a sentinel: %s", where, what)
	}
	for v, what := range s.basics() {
		assert.NotContains(t, text, v, "%s holds a sentinel: %s", where, what)
	}
	for _, m := range consoleToken.FindAllStringSubmatch(text, -1) {
		if m[1] != "xxxxx" {
			assert.Failf(t, "a token= value", "%s holds token= followed by something other than xxxxx", where)
			break
		}
	}
	for _, p := range paths {
		if strings.Contains(text, p) {
			assert.Failf(t, "a host path", "%s holds a host path of the run", where)
		}
	}
}

// consolePush publishes the FLV fixture to u with pkg/rtmp, looped in real
// time, until the returned stop (idempotent) ends it and waits.
func consolePush(t *testing.T, u string) func() {
	t.Helper()
	tags, err := apFLV()
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	pc, err := rtmp.Publish(ctx, u, rtmp.Config{WriteTimeout: 10 * time.Second})
	if err != nil {
		cancel()
		require.NoError(t, err, "the publish of cams/cam1")
	}
	var span uint32
	for _, tg := range tags {
		span = max(span, tg.Timestamp)
	}
	span += 40
	done := make(chan struct{})
	go func() {
		defer close(done)
		start := time.Now()
		timer := time.NewTimer(0)
		defer timer.Stop()
		for loop := uint32(0); ; loop++ {
			for _, tg := range tags {
				config := tg.Type == rtmp.MsgDataAMF0 || (len(tg.Data) > 1 && tg.Data[1] == 0)
				if loop > 0 && config {
					continue
				}
				ts := tg.Timestamp + loop*span
				timer.Reset(time.Until(start.Add(time.Duration(ts) * time.Millisecond)))
				select {
				case <-ctx.Done():
					return
				case <-timer.C:
				}
				if pc.WriteMedia(rtmp.Media{Type: tg.Type, Timestamp: ts, Payload: tg.Data}) != nil {
					return
				}
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			_ = pc.Close()
			<-done
		})
	}
}
