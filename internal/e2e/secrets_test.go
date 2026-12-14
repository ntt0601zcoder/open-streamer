package e2e

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
)

// Write-only secrets over the real API, and no secret in any response, log
// or metric.
//
// The secrets scenarios prove the rest of M5c2a's exit criterion over the whole
// server (the server harness): no secret appears in any response to any role,
// in a log or in a metric; an editor's read, change and write of a stream and
// of the whole config keeps every stored secret without ever being shown one.
// The scenarios are passthrough.

const (
	// secretPushKey is the stream key of the scenarios' pushes, and
	// secretRTSPPW the password of their RTSP inputs.
	secretPushKey = "pushkey-0123456789"
	secretRTSPPW  = "hunter2-pw"
)

// secretSecrets are every literal the scans look for: apiSecrets' stream
// secrets, the SRT output's passphrase, and the credentials embedded in a path,
// a query and a stream ID (R-T2).
var secretSecrets = []string{
	"hunter2-pw", "pushkey-0123456789", "listenkey-0123456789", "srtpass-0123456789", "outpass-0123456789",
	"tlJwpbo6", "hunter2-q", "abc123tok", "pw12345",
}

// secretDial is one gosrt caller of a stream ID with a passphrase ("" for
// none); it returns how its request was answered.
func secretDial(addr, streamID, pass string) error {
	cfg := srt.DefaultConfig()
	cfg.StreamId = streamID
	cfg.Passphrase = pass
	cfg.ConnectionTimeout = 5 * time.Second
	c, err := srt.Dial("srt", addr, cfg)
	if err != nil {
		return err //nolint:wrapcheck // the caller reports it
	}
	return c.Close() //nolint:wrapcheck // the caller reports it
}

// TestSecretsWriteOnly is Review Focus 1 and 2 over the real API, as the
// editor. cam has an RTSP input with a password (nothing listens),
// fixtureSource as its second input, an RTMP push with a key (to sink, on the
// server's own RTMP listener) and the SRT passphrase.
//   - GET shows the masks to the editor and the viewer alike; GET
//     ?secrets=1 and ?secrets=1&x=1 are 400 for both.
//   - The editor GETs cam, sets audio_language and PUTs the body with its
//     ETag: 200 "live"; the file holds the real secrets; cam's active
//     input, generation and switches are what they were, and its HTTP-TS
//     reader is not interrupted.
//   - The editor GETs /api/v1/config (no secret in it), appends a stream
//     to the text and PUTs it: the file is the old file plus the entry,
//     byte for byte.
//   - A PUT of cam with the masked input's host changed to a listener of
//     the test is 422, and the listener sees no connection. A PUT of the
//     masked body under a new name, the body's name changed to it, is 422.
//   - The config ETag the viewer reads in /api/v1/config/status is not the
//     SHA-256 of the file.
//   - Two streams pushing to the same URL show different push ids.
//
// Budget 60 s.
func TestSecretsWriteOnly(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 60*time.Second)
	m := serverWithStreams(t, "")
	eye := m.as(viewerUser, viewerPW)
	src := fixtureSource(t)
	rtspIn := "rtsp://admin:" + secretRTSPPW + "@127.0.0.1:1/x"
	push := "rtmp://" + m.addrs.RTMP + "/in/" + secretPushKey
	m.createStream(t, spec.Stream{Name: "sink", Inputs: []spec.Input{{URL: push + "?mode=listen"}}, Outputs: &spec.Outputs{HTTPTS: true}})
	cam := spec.Stream{
		Name:   "cam",
		Inputs: []spec.Input{{URL: rtspIn}, {URL: src}},
		Outputs: &spec.Outputs{
			HTTPTS: true, SRT: true, SRTPassphrase: srtPassphrase,
			Push: []spec.Push{{URL: push}},
		},
	}
	m.createStream(t, cam)
	pollUntil(t, serverWait, func() bool { return m.status(t, "cam").ActiveInput == 1 }, "cam runs on its second input")
	secrets := []string{secretRTSPPW, secretPushKey, srtPassphrase}
	clean := func(what, text string) {
		t.Helper()
		for _, s := range secrets {
			assert.NotContains(t, text, s, what)
		}
	}

	// What both roles are shown.
	for _, who := range []*harness{m, eye} {
		code, body := who.get(t, "/api/v1/streams/cam")
		require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
		clean("GET cam as "+who.user, string(body))
		var shown spec.Stream
		require.NoError(t, json.Unmarshal(body, &shown))
		assert.Equal(t, "rtsp://admin:xxxxx@127.0.0.1:1/x", shown.Inputs[0].URL, "as %s", who.user)
		assert.Equal(t, src, shown.Inputs[1].URL, "as %s", who.user)
		assert.Equal(t, "rtmp://"+m.addrs.RTMP+"/in/puxxxxx", shown.Outputs.Push[0].URL, "as %s", who.user)
		assert.Equal(t, "xxxxx", shown.Outputs.SRTPassphrase, "as %s", who.user)
		code, body = who.get(t, "/api/v1/streams")
		require.Equal(t, http.StatusOK, code)
		clean("GET streams as "+who.user, string(body))
		for _, q := range []string{"?secrets=1", "?secrets=1&x=1"} {
			code, body = who.get(t, "/api/v1/streams/cam"+q)
			assert.Equal(t, http.StatusBadRequest, code, "GET cam%s as %s: %s", q, who.user, e2eShow(body))
			clean("GET cam"+q+" as "+who.user, string(body))
		}
	}

	// The editor's read, change and write of cam.
	row := openRow(t, m, "cam", outputRowOpt{sessions: []stream.Output{stream.OutHTTPTS}, segmented: []string{}})
	before := m.status(t, "cam")
	got := m.do(t, http.MethodGet, "/api/v1/streams/cam", nil)
	require.Equal(t, http.StatusOK, got.code)
	etag := got.header.Get("ETag")
	require.NotEmpty(t, etag)
	var shown spec.Stream
	require.NoError(t, json.Unmarshal(got.body, &shown))
	shown.AudioLanguage = spec.Lang("en")
	body, err := json.Marshal(shown)
	require.NoError(t, err)
	resp := m.do(t, http.MethodPut, "/api/v1/streams/cam", body, "Content-Type", "application/json", "If-Match", etag)
	row.edited()
	require.Equal(t, http.StatusOK, resp.code, "%s", e2eShow(resp.body))
	var put struct {
		Stream  spec.Stream `json:"stream"`
		Applied string      `json:"applied"`
	}
	require.NoError(t, json.Unmarshal(resp.body, &put))
	assert.Equal(t, "live", put.Applied)
	clean("the PUT's answer", string(resp.body))
	assert.Equal(t, "xxxxx", put.Stream.Outputs.SRTPassphrase, "the answer shows the mask")
	assert.NotEqual(t, etag, resp.header.Get("ETag"), "a new ETag")
	file := m.fileText(t)
	for _, s := range []string{rtspIn, push, "srt_passphrase: " + srtPassphrase, "audio_language: en"} {
		assert.Contains(t, file, s, "the file holds the real values")
	}
	assert.NotContains(t, file, "xxxxx", "the file holds no mask")
	after := m.status(t, "cam")
	assert.Equal(t, before.ActiveInput, after.ActiveInput, "cam's active input")
	assert.Equal(t, before.Generation, after.Generation, "cam's generation")
	assert.Equal(t, before.Switches, after.Switches, "cam's input switches")

	// The config editor: read, append a stream, write.
	text, cfgTag := m.configText(t)
	clean("GET /api/v1/config", text)
	assert.Contains(t, text, "xxxxx")
	oldFile := m.fileText(t)
	require.True(t, strings.HasSuffix(oldFile, "\n"))
	entry := "  # extra: appended through the config editor.\n" +
		"  - name: extra\n" +
		"    inputs:\n" +
		"      - url: \"" + src + "\"\n" +
		"    outputs: {httpts: true}\n"
	code, res := m.putConfig(t, text+entry, cfgTag)
	row.edited()
	require.Equal(t, http.StatusOK, code)
	assert.Contains(t, res.Streams, stream.Outcome{Name: "cam", Applied: "unchanged"})
	assert.Contains(t, res.Streams, stream.Outcome{Name: "extra", Applied: "created"})
	assert.Equal(t, oldFile+entry, m.fileText(t), "the file is the old file plus the entry, byte for byte")

	// A mask pointed somewhere else.
	ln, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	t.Cleanup(func() { _ = ln.Close() })
	var dialed atomic.Int32
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			dialed.Add(1)
			_ = c.Close()
		}
	}()
	code, body = m.get(t, "/api/v1/streams/cam")
	require.Equal(t, http.StatusOK, code)
	var masked spec.Stream
	require.NoError(t, json.Unmarshal(body, &masked))
	moved := masked
	moved.Inputs = slices.Clone(masked.Inputs)
	moved.Inputs[0].URL = strings.Replace(moved.Inputs[0].URL, "127.0.0.1:1", ln.Addr().String(), 1)
	require.Contains(t, moved.Inputs[0].URL, "xxxxx")
	stored := m.fileText(t)
	refused := m.putStream(t, moved)
	assert.Equal(t, http.StatusUnprocessableEntity, refused.code, "the mask with another host")
	assert.Contains(t, string(refused.body), maskText, "the mask with another host")
	renamed := masked
	renamed.Name = "cam2"
	refused = m.putStream(t, renamed)
	assert.Equal(t, http.StatusUnprocessableEntity, refused.code, "the masked body under a new name")
	assert.Contains(t, string(refused.body), maskText, "the masked body under a new name")
	assert.Equal(t, stored, m.fileText(t), "nothing was stored")
	time.Sleep(time.Second)
	assert.Zero(t, dialed.Load(), "the listener saw no connection")

	// The config's ETag is keyed (R-T12).
	sum := sha256.Sum256([]byte(m.fileText(t)))
	hexSum := hex.EncodeToString(sum[:])
	cs := eye.configStatus(t)
	assert.NotEmpty(t, cs.ETag)
	assert.NotContains(t, cs.ETag, hexSum[:16], "the config ETag is not the SHA-256 of the file")
	_, nowTag := m.configText(t)
	assert.Equal(t, nowTag, cs.ETag)

	row.settled(t)
	row.end(t)
	assertUninterrupted(t, row)

	// Two streams pushing to the same URL: a push's id is tagged over the
	// stream's name too.
	same := "rtmp://127.0.0.1:1/live/" + secretPushKey
	for _, name := range []string{"p1", "p2"} {
		m.createStream(t, spec.Stream{Name: name, Inputs: []spec.Input{{URL: src}}, Outputs: &spec.Outputs{Push: []spec.Push{{URL: same}}}})
	}
	var ids []string
	pollUntil(t, serverWait, func() bool {
		ids = ids[:0]
		for _, name := range []string{"p1", "p2"} {
			if p := m.status(t, name).Pushes; len(p) == 1 && p[0].ID != "" {
				ids = append(ids, p[0].ID)
			}
		}
		return len(ids) == 2
	}, "both pushes have an id")
	assert.NotEqual(t, ids[0], ids[1], "the push ids of two streams pushing to the same URL")
}

// TestSecretsNoLeak is TestTLSNoSecretsLeak's scan, extended to R-T2's embedded
// credentials and the SRT passphrase. Each stream's first input fails, so that
// its URL reaches errors and logs, and fixtureSource is its second: an XMeye
// path (user=admin_password=…), a query (?user=&password=), a path token
// (/token=…/), a MediaMTX stream ID (publish:<path>:<user>:<pass>), and
// apiSecrets' four forms (a URL password, a push key, an SRT input passphrase,
// an RTMP listen key). One stream has srt_passphrase srtPassphrase, and a
// caller with a wrong passphrase and one without are refused.
//
// Scanned for every literal of secretSecrets: the log; /metrics; every GET
// route as the viewer and as the editor, GET /api/v1/config included, for
// every stream; and the answers to a PUT of a taken listen input, of a URL
// that cannot be an input and of an unresolvable mask. The editor's GET
// /api/v1/config holds no user password either, and does hold the users'
// hashes (R-T8: recorded, not hidden).
func TestSecretsNoLeak(t *testing.T) {
	t.Parallel()
	start := time.Now()
	defer testBudget(t, start, 60*time.Second)
	m := debugServer(t)
	src := fixtureSource(t)
	listenInput := "rtmp://" + m.addrs.RTMP + "/in/listenkey-0123456789?mode=listen"
	failing := []struct{ name, url string }{
		{"xmeye", "rtsp://127.0.0.1:1/user=admin_password=tlJwpbo6_channel=1_stream=0.sdp?real_stream"},
		{"query", "rtsp://127.0.0.1:1/x?user=admin&password=hunter2-q"},
		{"token", "http://127.0.0.1:1/live/token=abc123tok/index.m3u8"},
		{"mtx", "srt://127.0.0.1:1?streamid=publish:cam:user:pw12345"},
		{"userinfo", "rtsp://user:hunter2-pw@127.0.0.1:1/x"},
		{"srtin", "srt://127.0.0.1:1?passphrase=srtpass-0123456789"},
	}
	names := make([]string, 0, len(failing)+1)
	for _, f := range failing {
		sp := spec.Stream{Name: f.name, Inputs: []spec.Input{{URL: f.url}, {URL: src}}, Outputs: &spec.Outputs{HTTPTS: true}}
		if f.name == "userinfo" {
			sp.Outputs.Push = []spec.Push{{URL: "rtmp://127.0.0.1:1/live/pushkey-0123456789"}}
			sp.Outputs.SRT, sp.Outputs.SRTPassphrase = true, srtPassphrase
		}
		m.createStream(t, sp)
		names = append(names, f.name)
	}
	m.createStream(t, spec.Stream{Name: "listen", Inputs: []spec.Input{{URL: listenInput}, {URL: src}}, Outputs: &spec.Outputs{HTTPTS: true}})
	names = append(names, "listen")
	pollUntil(t, serverWait, func() bool {
		for _, f := range failing {
			st := m.status(t, f.name)
			if st.LastError == "" || st.ActiveInput != 1 {
				return false
			}
		}
		p := m.status(t, "userinfo").Pushes
		return len(p) == 1 && p[0].LastError != ""
	}, "every failing stream runs on its second input, with its failure as last error")
	// Each failure quotes its URL, redacted: the scans below look at texts
	// that carried the secrets.
	for _, f := range failing {
		e := m.status(t, f.name).LastError
		assert.Contains(t, e, "xxxxx", "%s's last error quotes its URL redacted", f.name)
		t.Logf("%s: %s", f.name, e)
	}

	// The SRT passphrase's refusals.
	before := m.srvRejected(t, "secret")
	require.Error(t, secretDial(m.addrs.SRT, "live/userinfo", ""), "a caller without the passphrase")
	require.Error(t, secretDial(m.addrs.SRT, "live/userinfo", wrongPassphrase), "a caller with a wrong passphrase")
	assert.GreaterOrEqual(t, m.srvRejected(t, "secret")-before, 2.0, "the secret refusals")
	require.NoError(t, secretDial(m.addrs.SRT, "live/userinfo", srtPassphrase), "a caller with the passphrase")

	users := []string{editorPW, viewerPW}
	hashes := []string{passwordHash(editorPW), passwordHash(viewerPW)}
	all := slices.Concat(secretSecrets, users, hashes)
	clean := func(what, text string, secrets []string) {
		t.Helper()
		for _, s := range secrets {
			assert.NotContains(t, text, s, what)
		}
	}
	dup, err := json.Marshal(spec.Stream{Name: "dup", Inputs: []spec.Input{{URL: listenInput}}, Outputs: &spec.Outputs{HTTPTS: true}})
	require.NoError(t, err)
	bad, err := json.Marshal(spec.Stream{Name: "bad", Inputs: []spec.Input{{URL: "gopher://user:hunter2-pw@127.0.0.1:1/x?password=hunter2-q"}}})
	require.NoError(t, err)
	ghost, err := json.Marshal(spec.Stream{Name: "ghost", Inputs: []spec.Input{{URL: "rtsp://user:xxxxx@127.0.0.1:1/x"}}})
	require.NoError(t, err)
	eye := m.as(viewerUser, viewerPW)
	for _, who := range []*harness{eye, m} {
		for _, rt := range api.Routes() {
			// The live feed never ends, so a read of it would wait out the
			// client's timeout; internal/server's TestServerEventsFeed
			// checks its frames for secrets instead (P-2).
			if rt.Method != http.MethodGet || rt.Path == "/api/v1/events" {
				continue
			}
			var paths []string
			switch {
			case strings.Contains(rt.Path, "/streams/{name}"):
				for _, name := range names {
					paths = append(paths, strings.ReplaceAll(rt.Path, "{name}", name))
				}
			case strings.Contains(rt.Path, "{name}"):
				paths = append(paths, strings.ReplaceAll(rt.Path, "{name}", "none.png"))
			case strings.HasSuffix(rt.Path, "/profile"), strings.HasSuffix(rt.Path, "/trace"):
				paths = append(paths, rt.Path+"?seconds=1")
			default:
				paths = append(paths, rt.Path)
			}
			for _, path := range paths {
				r := who.do(t, http.MethodGet, path, nil)
				if !strings.HasPrefix(path, "/debug/pprof/") {
					assert.Less(t, r.code, 500, "GET %s as %s: %s", path, who.user, e2eShow(r.body))
				}
				what := "GET " + path + " as " + who.user
				if path == "/api/v1/config" && who == m {
					clean(what, string(r.body), slices.Concat(secretSecrets, users))
					for _, h := range hashes {
						assert.Contains(t, string(r.body), h, "the editor reads the users' hashes (R-T8)")
					}
					continue
				}
				clean(what, string(r.body), all)
			}
		}
		for _, c := range []struct {
			name string
			body []byte
			want int
		}{
			{"dup", dup, http.StatusConflict},
			{"bad", bad, http.StatusUnprocessableEntity},
			{"ghost", ghost, http.StatusUnprocessableEntity},
		} {
			r := who.do(t, http.MethodPut, "/api/v1/streams/"+c.name, c.body, "Content-Type", "application/json")
			want := c.want
			if who == eye {
				want = http.StatusForbidden
			}
			assert.Equal(t, want, r.code, "the PUT of %s as %s: %s", c.name, who.user, e2eShow(r.body))
			clean("the answer to the PUT of "+c.name+" as "+who.user, string(r.body), all)
			if c.name == "ghost" && who == m {
				assert.Contains(t, string(r.body), maskText, "the 422 says why")
			}
		}
	}

	logs := m.logs.String()
	require.NotEmpty(t, logs)
	clean("the log", logs, slices.Concat(all, []string{wrongPassphrase}))
	// The failures are in the log, redacted: the scan above looked at
	// lines that were written.
	assert.Contains(t, logs, "password=xxxxx")
	// The file holds every secret: it is what a restart reads (R-T7).
	file := m.fileText(t)
	for _, f := range failing {
		assert.Contains(t, file, f.url)
	}
	assert.Contains(t, file, srtPassphrase)
}
