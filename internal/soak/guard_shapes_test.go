package soak_test

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// ltHash is a password hash as the config holds it.
func ltHash() string {
	return auth.Hash{Iterations: auth.Iterations, Salt: make([]byte, auth.SaltBytes), Key: make([]byte, auth.KeyBytes)}.String()
}

// ltURLLine is a line of JSON as the ledger writes it, with a URL.
func ltURLLine(t *testing.T, u string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"url": u})
	require.NoError(t, err)
	return string(b)
}

func TestGuardRefusesKnownSecrets(t *testing.T) {
	const secret = "k3y-secret-value-0001"
	basic := base64.StdEncoding.EncodeToString([]byte("u:" + secret))
	g := soak.NewGuard(soak.InstallLayout().Paths(), secret, basic)
	home := soak.InstallLayout().Under("/home/someone/run")
	rehearsal := soak.NewGuard(append(home.Paths(), "/home/someone/run/release/"), secret)

	for _, c := range []struct {
		text string
		want []string
	}{
		{"a line that holds " + secret, []string{"secret"}},
		{"http://h/live/s/index.m3u8?a=b&x=" + secret, []string{"secret"}},
		{"http://h/live/s/index.m3u8?token=" + secret, []string{"authorization", "secret"}},
		{"Authorization: Basic " + basic, []string{"authorization", "secret"}},

		{"password: pbkdf2-sha256$600000$c2FsdA$a2V5", []string{"pbkdf2-hash"}},
		{"pbkdf2-sha256 with 600000 iterations", nil},
		{`{"msg":"x\n-----BEGIN EC PRIVATE KEY-----\n"}`, []string{"pem-key"}},
		{"-----BEGIN CERTIFICATE-----", []string{"pem-key"}},

		{"open /home/someone/x: no such file", []string{"home-path"}},
		{"open /Users/someone/x", []string{"home-path"}},
		{"open /root/x", []string{"home-path"}},
		{"open ~/x", []string{"home-path"}},
		{"open /var/lib/openstreamer/dvr", []string{"layout-path"}},
		{"open /var/lib/openstreamer", []string{"layout-path"}},
		{`{"error":"stat /srv/media: gone"}`, []string{"layout-path"}},
		{"it is in /srv/media.", []string{"layout-path"}},
		{"/srv/media2 /srv/media-old /srv/media.old /srv/media_x", nil},
		{"/srv/media2 and /srv/media", []string{"layout-path"}},
		{"/srv/media/x and /home/someone/x", []string{"home-path", "layout-path"}},

		{"Authorization: Basic dXNlcjpwYXNz", []string{"authorization"}},
		{"GET / HTTP/1.1\r\nauthorization: Basic dXNlcjpwYXNz\r\n", []string{"authorization"}},
		{"Proxy-Authorization: Bearer abc.def", []string{"authorization"}},
		{"Authorization: opaque", []string{"authorization"}},
		{`Authorization: Digest username="u", response="abc"`, []string{"authorization"}},
		{"Authorization: Basic xxxxx and more", []string{"authorization"}},
		{`{"msg":"Authorization: Bearer abc.def"}`, []string{"authorization"}},
		{`{"msg":"Authorization: Basic dXNlcjpwYXNz"}`, []string{"authorization"}},
		{`{"msg":"GET /\r\nAuthorization: Basic dXNlcjpwYXNz\r\n"}`, []string{"authorization"}},
		{"sent Bearer eyJhbGciOiJIUzI1NiJ9.e30", []string{"authorization"}},
		{"Authorization: Basic xxxxx", nil},
		{"Authorization: xxxxx", nil},
		{`{"msg":"Authorization: xxxxx"}`, nil},
		{"sent Bearer xxxxx.", nil},

		{"srt://h:9000?mode=listener&passphrase=zzzzzzzz", []string{"authorization"}},
		{ltURLLine(t, "srt://h:9000?mode=listener&passphrase=zzzzzzzz"), []string{"authorization"}},
		{"http://h/x?p%61ss=zzzzzzzz", []string{"authorization"}},
		{"http://h/x?next=http://h/y?token=zzzzzzzz", []string{"authorization"}},
		{"http://h/x?token=xxxxxz", []string{"authorization"}},
		{"http://h/x?token=xxxxx", nil},
		{"open http://h/x?token=xxxxx: timed out", nil},
		{ltURLLine(t, "http://h/x?token=xxxxx&mode=listener"), nil},
		{"http://h/x?token=&mode=listener", nil},
		{"http://h/x?mode=listener&latency=120", nil},
		{"pass=xxxxx", nil},

		// A key is never a shape, nor a word that begins an error's text.
		{`{"passphrase":"zzzzzzzz"}`, nil},
		{`{"token_id":"soak-kick-1"}`, nil},
		{`{"Authorization":"zzzzzzzz","authorization": 3}`, nil},
		{"  Authorization: Basic zzzzzzzz", nil}, // YAML
		{`{"msg":"token: expired"}`, nil},
		{`{"error":"auth: no credentials"}`, nil},
		{`{"msg":"sessions: kicked"}`, nil},

		{`{"k":"progress","Progress":{"Row":"play-s-hls","Units":12,"WrapIn":-1}}`, nil},
	} {
		require.Equal(t, c.want, g.Find([]byte(c.text)), c.text)
		var body []string
		for _, k := range c.want {
			if k != "authorization" {
				body = append(body, k)
			}
		}
		require.Equal(t, body, g.FindBody([]byte(c.text)), c.text)
	}

	escaped := "k3y secret/value"
	require.Equal(t, []string{"secret"}, soak.NewGuard(nil, escaped).Find([]byte("/live/"+url.PathEscape(escaped)+"/x")))

	// The rehearsal's layout is under a home directory.
	require.Equal(t, []string{"layout-path"}, rehearsal.Find([]byte("open "+home.StateDir+"/dvr")))
	require.Equal(t, []string{"layout-path"}, rehearsal.Find([]byte("open /home/someone/run/release/LICENSE")))
	require.Equal(t, []string{"home-path"}, rehearsal.Find([]byte("open /home/someone/run/ledger")))

	both := []byte("dir: /srv/media\nother: /home/someone/x\n")
	require.Equal(t, []string{"home-path"}, g.FindBody(both, "layout-path"), "that kind only")

	now := time.Now()
	g.Add("minted-0001", now.Add(-time.Hour))
	require.Equal(t, []string{"secret"}, g.Find([]byte("a minted-0001")), "it expired an hour ago")
	g.Add("minted-0002", now.Add(-2*time.Hour-time.Second))
	require.Empty(t, g.Find([]byte("a minted-0002")), "it expired over two hours ago")
}

// ltSecrets are the values of ltConfig, none of which its masked form may
// show.
var ltSecrets = soak.Secrets{
	TokenSecret: "fixture-token-secret-0001", PolicySecret: "fixture-policy-secret-0001",
	HookSecret: "fixture-hook-secret-0001", SRTPassphrase: "fixture-srt-out-0001",
	HookHeader: "soakcanary-0000000000000001", MTXReadPass: "soakcanary-0000000000000002",
	MTXPubPass: "soakcanary-0000000000000003", SRTInPassphrase: "soakcanary-0000000000000004",
	SRTStreamS: "soakcanary-0000000000000005",
}

// ltURLs are the input and push URLs that hold a canary.
func ltURLs() []string {
	return []string{
		"rtsp://soak-mtx:" + ltSecrets.MTXReadPass + "@127.0.0.1:28554/soak-rtsp",
		"rtmp://127.0.0.1:21945/live/soak-push?user=soak-pub&pass=" + ltSecrets.MTXPubPass,
		"srt://127.0.0.1:29000?mode=listener&passphrase=" + ltSecrets.SRTInPassphrase,
		"srt://127.0.0.1:29100?streamid=%23!::r=soak-srtc,s=" + ltSecrets.SRTStreamS,
	}
}

// ltConfig is a config with every secret and canary of the soak in the
// place that the soak gives it.
func ltConfig() string {
	u, layout := ltURLs(), soak.InstallLayout()
	basic := base64.StdEncoding.EncodeToString([]byte("soak-mtx:" + ltSecrets.MTXReadPass))
	return `version: 1
server:
  tls:
    cert_file: ` + layout.TLSDir + `/cert.pem
    key_file: ` + layout.TLSDir + `/key.pem
  assets_dir: ` + layout.StateDir + `/assets
users:
  # the one before: ` + ltHash() + `
  - {name: soak-editor, role: editor, password: ` + ltHash() + `}
  - name: soak-viewer
    role: viewer
    password: ` + ltHash() + `
sessions:
  token_secret: ` + ltSecrets.TokenSecret + `
webhooks:
  file_root: ` + layout.StateDir + `/webhooks
  targets:
    - name: hooks
      url: http://127.0.0.1:28090/hooks
      secret: ` + ltSecrets.HookSecret + `
      headers:
        X-Soak-Key: ` + ltSecrets.HookHeader + `
vod:
  - name: soak
    path: ` + layout.MediaDir + `
policies:
  - code: soak-token
    require_token: true
    token_secret: ` + ltSecrets.PolicySecret + `
streams:
  - name: s-rtsp
    inputs:
      - url: ` + u[0] + `
    outputs:
      push:
        - url: ` + u[1] + `
  - name: s-srtl
    inputs:
      - url: ` + u[2] + `
  - name: s-srtc
    inputs:
      - url: ` + u[3] + `
    outputs:
      srt: true
      srt_passphrase: ` + ltSecrets.SRTPassphrase + `
  - name: s-hls
    inputs:
      - url: http://127.0.0.1:28888/soak-rtsp/index.m3u8
        headers:
          Authorization: Basic ` + basic + `
`
}

func TestGuardPassesServerRedaction(t *testing.T) {
	g := soak.NewGuard(soak.InstallLayout().Paths(), ltSecrets.List()...)
	for _, raw := range ltURLs() {
		require.Contains(t, g.Find([]byte(raw)), "secret")
		shown := redact.URL(raw)
		require.Contains(t, shown, redact.Mask)
		line, err := json.Marshal(map[string]string{"msg": "open " + shown + ": refused", "url": shown})
		require.NoError(t, err)
		for _, text := range []string{shown, "open " + shown + ": refused", string(line)} {
			require.Empty(t, g.Find([]byte(text)), text)
			require.Empty(t, g.FindBody([]byte(text)), text)
		}
	}

	stored := []byte(ltConfig())
	require.Equal(t, []string{"pbkdf2-hash", "secret"}, g.FindBody(stored, "layout-path"))
	masked, err := config.Mask(stored)
	require.NoError(t, err)
	require.Equal(t, []string{"layout-path"}, g.Find(masked))
	require.Equal(t, []string{"layout-path"}, g.FindBody(masked))
	require.Empty(t, g.FindBody(masked, "layout-path"))
	require.NotContains(t, string(masked), "pbkdf2")
	for _, s := range ltSecrets.List() {
		if s != "" {
			require.NotContains(t, string(masked), s)
		}
	}
}

func TestGuardPassesAPIBodies(t *testing.T) {
	const secret = "fixture-secret-0001"
	g := soak.NewGuard(soak.InstallLayout().Paths(), secret)
	for _, name := range []string{"sessions.json", "streams.json", "status.json", "policies.json", "config.yaml"} {
		body := soaktest.Body(name)
		var allow []string
		if name == "config.yaml" {
			allow = []string{"layout-path"}
		}
		require.Empty(t, g.Find(body), name)
		require.Empty(t, g.FindBody(body, allow...), name)

		shown := strings.Replace(string(body), redact.Mask, secret, 1)
		if name == "sessions.json" { // it has no mask: a secret there is a field's own value
			shown = strings.Replace(shown, "soak-kick-1", secret, 1)
		}
		require.Equal(t, []string{"secret"}, g.FindBody([]byte(shown), allow...), name)
	}
	hashed := strings.Replace(string(soaktest.Body("config.yaml")), "password: "+redact.Mask, "password: "+ltHash(), 1)
	require.Equal(t, []string{"pbkdf2-hash"}, g.FindBody([]byte(hashed), "layout-path"))
}
