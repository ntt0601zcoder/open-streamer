package soak_test

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	_ "image/png" // the watermarks
	"io/fs"
	"maps"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/geoip/geoiptest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// itOptions are the options of the install, in a data directory of the test.
func itOptions(t *testing.T) soak.InitOptions {
	return soak.InitOptions{
		Dir: filepath.Join(t.TempDir(), "data"), Version: "v2.0.1", APIHost: "127.0.0.1", NVENC: true,
		Layout: soak.InstallLayout(), Ports: soak.DefaultPorts(), SourceHeight: 360,
	}
}

// itParse parses a config as the server does, whose hashes must have
// auth.Iterations.
func itParse(t *testing.T, text []byte) config.Parsed {
	t.Helper()
	p, err := config.Parse(text, config.Options{Listens: ingest.Listens, ListenApp: ingest.ListenApp})
	require.NoError(t, err)
	return p
}

// itRead is a file below dir.
func itRead(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name))
	require.NoError(t, err)
	return b
}

// itTree is every file below dir: its mode and the digest of its content,
// which a failed test may print.
func itTree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		name, err := filepath.Rel(dir, path)
		out[name] = fmt.Sprintf("%s %x", info.Mode(), sha256.Sum256(b))
		return err
	}))
	return out
}

// itSecrets are secrets that a test tells apart by their names.
func itSecrets() soak.Secrets {
	return soak.Secrets{
		Editor: soak.User{Name: "soak-editor", Password: "editor-password"}, Viewer: soak.User{Name: "soak-viewer", Password: "viewer-password"},
		TokenSecret: "token-secret-0123456789", PolicySecret: "policy-secret-0123456789", HookSecret: "hook-secret-0123456789", SRTPassphrase: "srt-out-passphrase",
		HookHeader: "canary-hook", MTXReadPass: "canary-read", MTXPubPass: "canary-pub", SRTInPassphrase: "canary-srt-in", SRTStreamS: "canary-stream-s",
	}
}

func TestInitWritesFiles(t *testing.T) {
	t.Parallel()
	o := itOptions(t)
	// What ossoak release and the user put there first stays.
	require.NoError(t, os.MkdirAll(filepath.Join(o.Dir, "bin"), 0o700))
	require.NoError(t, os.MkdirAll(filepath.Join(o.Dir, "release", "x"), 0o700))
	p, err := soak.Init(o)
	require.NoError(t, err)

	want := allStreamsPlan()
	require.Equal(t, want, p)
	back, err := soak.LoadPlan(o.Dir)
	require.NoError(t, err)
	require.Equal(t, p, back)

	tree := itTree(t, o.Dir)
	private := []string{
		"console-tab.json", "geoip/country.mmdb", "mediamtx.yml", "openstreamer.yaml", "plan.env", "plan.json",
		"scan.list", "secrets.json", "tls/key.pem",
	}
	public := []string{"assets/mark-a.png", "assets/mark-b.png", "tls/ca.pem", "tls/cert.pem"}
	require.ElementsMatch(t, slices.Concat(private, public), slices.Collect(maps.Keys(tree)))
	for _, name := range private {
		require.True(t, strings.HasPrefix(tree[name], "-rw------- "), name)
	}

	s, err := soak.LoadSecrets(o.Dir)
	require.NoError(t, err)

	// A failure of these tests prints no secret, so they compare to a bool.
	t.Run("secrets", func(t *testing.T) {
		require.Equal(t, "soak-editor", s.Editor.Name)
		require.Equal(t, "soak-viewer", s.Viewer.Name)
		url64 := regexp.MustCompile(`^[A-Za-z0-9_-]*$`)
		for _, c := range []struct {
			name, value string
			chars       int // of 24, 48 and 32 bytes
		}{
			{"the editor's password", s.Editor.Password, 32},
			{"the viewer's password", s.Viewer.Password, 32},
			{"the token secret", s.TokenSecret, 64},
			{"the policy's secret", s.PolicySecret, 64},
			{"the webhook's secret", s.HookSecret, 64},
			{"the SRT passphrase", s.SRTPassphrase, 43},
		} {
			require.True(t, len(c.value) == c.chars && url64.MatchString(c.value), c.name)
		}
		canary := regexp.MustCompile(`^soakcanary-[0-9a-f]{16}$`)
		for i, c := range []string{s.HookHeader, s.MTXReadPass, s.MTXPubPass, s.SRTInPassphrase, s.SRTStreamS} {
			require.True(t, canary.MatchString(c), "canary %d", i)
		}
	})
	t.Run("scan list", func(t *testing.T) {
		list := string(itRead(t, o.Dir, "scan.list"))
		require.True(t, strings.HasSuffix(list, "\n"))
		lines := strings.Split(strings.TrimSuffix(list, "\n"), "\n")
		require.True(t, slices.Equal(s.List(), lines))
		require.False(t, slices.Contains(lines, ""))
		slices.Sort(lines)
		require.True(t, len(slices.Compact(lines)) == len(s.List()), "no value twice")
	})
	t.Run("config", func(t *testing.T) {
		cfg := itParse(t, itRead(t, o.Dir, "openstreamer.yaml"))
		require.Empty(t, config.CheckPaths(cfg.Doc, p.Layout.ConfigFile))
		for _, u := range []struct {
			soak.User
			role string
		}{{s.Editor, "editor"}, {s.Viewer, "viewer"}} {
			i := slices.IndexFunc(cfg.Doc.Users, func(c config.User) bool { return c.Name == u.Name })
			require.GreaterOrEqual(t, i, 0)
			require.Equal(t, u.role, cfg.Doc.Users[i].Role)
			hash, err := auth.ParseHash(cfg.Doc.Users[i].Password, auth.Iterations)
			require.NoError(t, err)
			require.True(t, hash.Verify(u.Password), u.Name)
		}
		require.Len(t, cfg.Doc.Users, 2)

		srv := cfg.Doc.Server
		require.Empty(t, srv.Transcoder.Binary, "the server finds it beside itself")
		require.Equal(t, "/etc/openstreamer/tls/cert.pem", srv.TLS.CertFile)
		require.Equal(t, "/etc/openstreamer/tls/key.pem", srv.TLS.KeyFile)
		require.Equal(t, "/var/lib/openstreamer/assets", srv.AssetsDir)
		require.Equal(t, "info", srv.Log.Level)
		require.Equal(t, "json", srv.Log.Format)
		require.True(t, srv.RTSP.UDP)
		require.Equal(t, "/var/lib/openstreamer/dvr", cfg.Doc.DVR.Dir)
		got := cfg.Doc.Sessions
		require.True(t, got.TokenSecret == s.TokenSecret)
		got.TokenSecret = ""
		most := 48
		require.Equal(t, config.Sessions{ // the idle timeout is the default, which the timetable relies on
			GeoIPDB: "/var/lib/openstreamer/geoip/country.mmdb", MaxPlayersPerStream: &most,
			TrustedProxies: got.TrustedProxies,
		}, got)
		require.Empty(t, got.TrustedProxies)
		require.Equal(t, []string{"soak"}, []string{cfg.Doc.VOD[0].Name})
		require.Equal(t, "/srv/media", cfg.Doc.VOD[0].Path)

		hooks := cfg.Doc.Webhooks
		require.Equal(t, "/var/lib/openstreamer/webhooks", hooks.FileRoot)
		require.Len(t, hooks.Targets, 2)
		for _, target := range hooks.Targets {
			require.Equal(t, []string{"*", "session.*"}, target.Events, target.Name)
			require.False(t, target.Disabled, target.Name)
		}
		web, file := hooks.Targets[0], hooks.Targets[1]
		require.Equal(t, "hooks", web.Name)
		require.Equal(t, "http://127.0.0.1:28090/hooks", web.URL)
		require.True(t, web.Secret == s.HookSecret)
		require.True(t, maps.Equal(map[string]string{"X-Soak-Key": s.HookHeader}, web.Headers))
		require.Empty(t, web.Streams)
		require.Equal(t, []string{"s-tpl", "s-srtl"}, web.ExceptStreams)
		require.Equal(t, "hookfile", file.Name)
		require.Equal(t, []string{"s-rtmp"}, file.Streams)
		require.Empty(t, file.ExceptStreams)
		require.Equal(t, "/var/lib/openstreamer/webhooks", filepath.Dir(file.File))
		require.EqualValues(t, 1048576, file.MaxBytes)
		require.Equal(t, 3, file.Keep)
	})
	t.Run("certificate", func(t *testing.T) {
		itCertificate(t, filepath.Join(o.Dir, "tls"), "127.0.0.1", "localhost")
	})
	t.Run("watermarks", func(t *testing.T) {
		colours := map[string]color.Color{}
		for _, name := range []string{"assets/mark-a.png", "assets/mark-b.png"} {
			img, kind, err := image.Decode(strings.NewReader(string(itRead(t, o.Dir, name))))
			require.NoError(t, err)
			require.Equal(t, "png", kind)
			require.Equal(t, image.Pt(64, 32), img.Bounds().Size())
			colours[name] = img.At(0, 0)
		}
		require.NotEqual(t, colours["assets/mark-a.png"], colours["assets/mark-b.png"])
	})
	t.Run("console tab", func(t *testing.T) {
		var tab map[string]string
		require.NoError(t, json.Unmarshal(itRead(t, o.Dir, "console-tab.json"), &tab))
		require.True(t, tab["OSC_SOAK_PASSWORD"] == s.Viewer.Password)
		delete(tab, "OSC_SOAK_PASSWORD")
		require.Equal(t, map[string]string{
			"OSC_SOAK_URL": "http://127.0.0.1:28081/console/", "OSC_SOAK_USER": "soak-viewer",
			"OSC_SOAK_MIN_HOURS": "24", "OSC_SOAK_OUT": "/out",
		}, tab)
	})
	t.Run("again", func(t *testing.T) {
		_, err := soak.Init(o)
		require.ErrorContains(t, err, "is there already")
		require.NotContains(t, err.Error(), o.Dir)
		require.Equal(t, tree, itTree(t, o.Dir))
	})
}

// itCertificate checks the pair in dir: it is for hosts, for 60 days, and
// signed by the CA beside it.
func itCertificate(t *testing.T, dir string, hosts ...string) {
	t.Helper()
	pair, err := tls.LoadX509KeyPair(filepath.Join(dir, "cert.pem"), filepath.Join(dir, "key.pem"))
	require.NoError(t, err)
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(itRead(t, dir, "ca.pem")))
	in := func(days int) time.Time { return time.Now().Add(time.Duration(days) * 24 * time.Hour) }
	for _, h := range hosts {
		for _, at := range []time.Time{time.Now(), in(59)} {
			_, err := pair.Leaf.Verify(x509.VerifyOptions{DNSName: h, Roots: pool, CurrentTime: at})
			require.NoError(t, err, h)
		}
	}
	require.Len(t, slices.Concat(pair.Leaf.DNSNames, itStrings(pair.Leaf.IPAddresses)), len(hosts))
	_, err = pair.Leaf.Verify(x509.VerifyOptions{Roots: pool, CurrentTime: in(61)})
	require.Error(t, err)
}

func itStrings(ips []net.IP) []string {
	out := make([]string, 0, len(ips))
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out
}

func TestInitAPIHost(t *testing.T) {
	t.Parallel()
	o := itOptions(t)
	o.APIHost = "172.17.0.1"
	p, err := soak.Init(o)
	require.NoError(t, err)
	require.Contains(t, string(itRead(t, o.Dir, "plan.env")), "\napi=172.17.0.1:28081\n")
	srv := itParse(t, itRead(t, o.Dir, "openstreamer.yaml")).Doc.Server
	require.Equal(t, "172.17.0.1:28081", srv.API.Listen)
	require.Equal(t, "127.0.0.1:28444", srv.API.TLSListen)
	require.True(t, strings.Contains(string(itRead(t, o.Dir, "console-tab.json")), `"http://172.17.0.1:28081/console/"`))
	itCertificate(t, filepath.Join(o.Dir, "tls"), "127.0.0.1", "localhost", "172.17.0.1")
	require.Equal(t, "172.17.0.1", p.APIHost)
}

// TestInitLayoutRoot: the rehearsal's server reads everything below its root.
func TestInitLayoutRoot(t *testing.T) {
	t.Parallel()
	o := itOptions(t)
	o.LayoutRoot = filepath.Join(o.Dir, "root")
	o.NVENC, o.VODSeconds = false, 30
	p, err := soak.Init(o)
	require.NoError(t, err)
	l := soak.InstallLayout().Under(o.LayoutRoot)
	require.Equal(t, l, p.Layout)
	require.Equal(t, 30, p.VODSeconds)

	text := itRead(t, o.Dir, "openstreamer.yaml")
	require.True(t, bytes.Equal(text, itRead(t, l.ConfigFile, "")))
	info, err := os.Stat(l.ConfigFile)
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode())
	doc := itParse(t, text).Doc
	require.Empty(t, config.CheckPaths(doc, l.ConfigFile))
	dirs := []string{doc.Server.AssetsDir, doc.VOD[0].Path, doc.Webhooks.FileRoot}
	files := []string{doc.Server.TLS.CertFile, doc.Server.TLS.KeyFile, doc.Sessions.GeoIPDB}
	for _, path := range slices.Concat(dirs, files, []string{doc.Webhooks.Targets[1].File, doc.DVR.Dir}) {
		require.True(t, strings.HasPrefix(path, o.LayoutRoot+"/"), "a path of the config is outside the root")
	}
	for _, dir := range dirs {
		require.DirExists(t, dir)
	}
	for _, file := range files {
		require.FileExists(t, file)
	}
	itCertificate(t, l.TLSDir, "127.0.0.1", "localhost")
	require.Equal(t, itRead(t, o.Dir, "geoip/country.mmdb"), itRead(t, doc.Sessions.GeoIPDB, ""))
	for _, private := range []string{doc.Server.TLS.KeyFile, doc.Sessions.GeoIPDB} {
		info, err := os.Stat(private)
		require.NoError(t, err)
		require.Equal(t, os.FileMode(0o600), info.Mode())
	}
}

func TestInitRefuses(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*soak.InitOptions){
		"the API's host":                   func(o *soak.InitOptions) { o.APIHost = "172.17.0.1:28081" },
		"an even number":                   func(o *soak.InitOptions) { o.SourceHeight = 361 },
		"no version":                       func(o *soak.InitOptions) { o.Version = "" },
		"server.http.listen has no port":   func(o *soak.InitOptions) { o.Ports = soak.Ports{} },
		"MediaMTX, HLS has no port":        func(o *soak.InitOptions) { o.Ports.MTXHLS = 0 },
		"the webhook receiver has no port": func(o *soak.InitOptions) { o.Ports.Hooks = 65536 },
		"every path":                       func(o *soak.InitOptions) { o.Layout.MediaDir = "" },
		"the root":                         func(o *soak.InitOptions) { o.LayoutRoot = "root" },
		"the length":                       func(o *soak.InitOptions) { o.VODSeconds = -1 },
		"no stream":                        func(o *soak.InitOptions) { o.Without = []string{"s-none"} },
		"refuse its config":                func(o *soak.InitOptions) { o.Ports.HTTPS = o.Ports.HTTP },
		// What a stream that stays reads must stay: abr-nv copies abr-sw,
		// s-tpl copies s-vod through its template, s-av1 copies a rendition
		// of abr-nv, and s-httpts pulls s-udp from the server.
		"abr-sw is left out, but abr-nv reads it":  func(o *soak.InitOptions) { o.Without = []string{"abr-sw"} },
		"s-vod is left out, but s-tpl reads it":    func(o *soak.InitOptions) { o.Without = []string{"s-vod", "s-fo", "s-churn"} },
		"abr-nv is left out, but s-av1 reads it":   func(o *soak.InitOptions) { o.Without = []string{"abr-nv"} },
		"s-udp is left out, but s-httpts reads it": func(o *soak.InitOptions) { o.Without = []string{"s-udp"} },
	} {
		o := itOptions(t)
		change(&o)
		_, err := soak.Init(o)
		require.ErrorContains(t, err, name)
		require.NoDirExists(t, o.Dir, name)
	}
	for _, host := range []string{"", "localhost", "example.com", "127.0.0.1/8", "[::1]", "fe80::1%lo", "0.0.0.0", "::"} {
		o := itOptions(t)
		o.APIHost = host
		_, err := soak.Init(o)
		require.ErrorContains(t, err, "one IP address", host)
		require.NoDirExists(t, o.Dir, host)
	}
	o := itOptions(t)
	o.Dir = ""
	_, err := soak.Init(o)
	require.ErrorContains(t, err, "no data directory")
}

// TestInitChangesNothing: one file in the way, whichever it is, keeps Init
// from writing any, and a write that fails takes back those before it.
func TestInitChangesNothing(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"plan.env", "secrets.json", "tls/ca.pem", "root/etc/openstreamer/openstreamer.yaml"} {
		o := itOptions(t)
		o.LayoutRoot = filepath.Join(o.Dir, "root")
		path := filepath.Join(o.Dir, name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
		require.NoError(t, os.WriteFile(path, []byte("kept"), 0o600))
		before := itTree(t, o.Dir)
		_, err := soak.Init(o)
		require.ErrorContains(t, err, "is there already", name)
		require.NotContains(t, err.Error(), o.Dir)
		require.Equal(t, before, itTree(t, o.Dir), name)
	}

	o := itOptions(t)
	o.Version = "v2.0.1\nx" // plan.env, the last file, cannot hold it
	_, err := soak.Init(o)
	require.ErrorContains(t, err, "line break")
	require.Empty(t, itTree(t, o.Dir))

	o = itOptions(t)
	require.NoError(t, os.MkdirAll(o.Dir, 0o700))
	require.NoError(t, os.Symlink(filepath.Join(o.Dir, "none"), filepath.Join(o.Dir, "geoip"))) // no directory can be made there
	_, err = soak.Init(o)
	require.Error(t, err)
	require.NotContains(t, err.Error(), o.Dir)
	entries, err := os.ReadDir(o.Dir)
	require.NoError(t, err)
	for _, e := range entries {
		require.True(t, e.IsDir() || e.Name() == "geoip", e.Name())
	}
}

func TestInitWithout(t *testing.T) {
	t.Parallel()
	o := itOptions(t)
	o.NVENC = false
	o.Without = []string{"s-rtsp", "s-hls", "s-fo", "abr-sw", "abr-churn", "abr-loop", "s-tpl"} // Task 15's, without a transcoder
	p, err := soak.Init(o)
	require.NoError(t, err)
	want := []string{"s-rtmp", "s-rtmps", "s-srtl", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-vod", "s-churn"}
	require.Equal(t, want, p.Streams)
	require.Equal(t, want, itNames(itParse(t, itRead(t, o.Dir, "openstreamer.yaml")).Doc.Streams))
}

// TestCasesConfig: Init takes the two runs of D26, and the server the config
// of each.
func TestCasesConfig(t *testing.T) {
	t.Parallel()
	for _, run := range []struct {
		name    string
		nvenc   bool
		without []string
		plan    soak.Plan
		except  string // the stream whose events the HTTP target leaves out
	}{
		{"ladders", true, laddersWithout(), laddersPlan(), "s-srtl"},
		{"protocols", false, protocolsWithout(), protocolsPlan(), "s-tpl"},
	} {
		t.Run(run.name, func(t *testing.T) {
			o := itOptions(t)
			o.NVENC, o.Without = run.nvenc, run.without
			p, err := soak.Init(o)
			require.NoError(t, err)
			require.Equal(t, run.plan, p)
			doc := itParse(t, itRead(t, o.Dir, "openstreamer.yaml")).Doc
			require.Empty(t, config.CheckPaths(doc, p.Layout.ConfigFile))
			require.Equal(t, p.Streams, itNames(doc.Streams))
			web, file := doc.Webhooks.Targets[0], doc.Webhooks.Targets[1]
			require.Equal(t, soak.HookExceptStreams(), web.ExceptStreams, "both names in both runs")
			require.Equal(t, []string{run.except}, slices.DeleteFunc(soak.HookExceptStreams(), func(n string) bool {
				return !slices.Contains(p.Streams, n)
			}))
			require.Subset(t, p.Streams, file.Streams)
		})
	}
}

func TestInitNoSecretInPlan(t *testing.T) {
	t.Parallel()
	o := itOptions(t)
	_, err := soak.Init(o)
	require.NoError(t, err)
	s, err := soak.LoadSecrets(o.Dir)
	require.NoError(t, err)

	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal(itRead(t, o.Dir, "openstreamer.yaml"), &doc))
	var comments strings.Builder
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		comments.WriteString(n.HeadComment + "\n" + n.LineComment + "\n" + n.FootComment + "\n")
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(&doc)
	require.Contains(t, comments.String(), "ossoak init")
	for i, secret := range s.List() {
		require.False(t, bytes.Contains(itRead(t, o.Dir, "plan.json"), []byte(secret)), "secret %d", i)
		require.False(t, bytes.Contains(itRead(t, o.Dir, "plan.env"), []byte(secret)), "secret %d", i)
		require.False(t, strings.Contains(comments.String(), secret), "secret %d", i)
	}
}

func TestLoadSecrets(t *testing.T) {
	write := func(t *testing.T, v any, mode os.FileMode) string {
		t.Helper()
		dir := t.TempDir()
		b, err := json.Marshal(v)
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "secrets.json"), b, 0o600))
		require.NoError(t, os.Chmod(filepath.Join(dir, "secrets.json"), mode))
		return dir
	}
	s, err := soak.LoadSecrets(write(t, itSecrets(), 0o600))
	require.NoError(t, err)
	require.Equal(t, itSecrets(), s)

	missing, unnamed := itSecrets(), itSecrets()
	missing.SRTStreamS, unnamed.Viewer.Name = "", ""
	for _, c := range []struct{ name, dir, want string }{
		{"others may read it", write(t, itSecrets(), 0o640), "mode 0600"},
		{"no secret", write(t, missing, 0o600), "a secret is missing"},
		{"no name of a user", write(t, unnamed, 0o600), "a secret is missing"},
		{"an unknown key", write(t, map[string]string{"canary-key": "x"}, 0o600), "does not hold the soak's secrets"},
		{"another document", write(t, "canary-text", 0o600), "does not hold the soak's secrets"},
		{"no file", t.TempDir(), "no such file"},
	} {
		_, err := soak.LoadSecrets(c.dir)
		require.ErrorContains(t, err, c.want, c.name)
		require.NotContains(t, err.Error(), c.dir, c.name)
		require.NotContains(t, err.Error(), "canary", c.name)
	}
}

func TestConfigListensOnLoopback(t *testing.T) {
	t.Parallel()
	p := allStreamsPlan()
	p.APIHost = "172.17.0.1"
	text, err := soak.ConfigText(p, itSecrets())
	require.NoError(t, err)
	doc := itParse(t, text).Doc

	// Every listen key of the section, those of a later version too.
	var raw struct {
		Server map[string]map[string]any `yaml:"server"`
	}
	// Two keys of the section are texts, not mappings: they do not decode.
	_ = yaml.Unmarshal(text, &raw)
	listens := map[string]string{}
	for unit, keys := range raw.Server {
		for key, v := range keys {
			if strings.HasSuffix(key, "listen") {
				listens[unit+"."+key], _ = v.(string)
			}
		}
	}
	require.Equal(t, map[string]string{
		"http.listen": "127.0.0.1:28080", "http.tls_listen": "127.0.0.1:28443",
		"api.listen": "172.17.0.1:28081", "api.tls_listen": "127.0.0.1:28444",
		"rtmp.listen": "127.0.0.1:21935", "rtmp.tls_listen": "127.0.0.1:21936",
		"rtsp.listen": "127.0.0.1:25554", "rtsp.tls_listen": "127.0.0.1:25555",
		"srt.listen": "127.0.0.1:29999",
	}, listens)

	inputs := map[string]string{}
	for _, d := range doc.Streams {
		for _, in := range d.Inputs {
			if ingest.Listens(in.URL) {
				inputs[d.Name] = itHost(t, in.URL)
			}
		}
	}
	require.Equal(t, map[string]string{
		"s-rtmp": "127.0.0.1:21937", "s-rtmps": "127.0.0.1:21936", "s-srtl": "127.0.0.1:29000",
		"s-udp": "127.0.0.1:25000", "s-rtp": "127.0.0.1:25002", "abr-sw": "127.0.0.1:29001",
	}, inputs)
}

func TestPolicies(t *testing.T) {
	t.Parallel()
	s := itSecrets()
	want := []spec.Policy{
		{
			Code: "soak-rules", AllowIPs: []string{"127.0.0.0/8"}, DenyIPs: []string{"127.0.0.9"},
			AllowCountries: []string{"VN"}, DenyUserAgents: []string{"soak-denied-a"},
		},
		{Code: "soak-token", RequireToken: true, TokenSecret: s.PolicySecret},
	}
	require.Equal(t, want, soak.Policies(allStreamsPlan(), s))
	text, err := soak.ConfigText(allStreamsPlan(), s)
	require.NoError(t, err)
	doc := itParse(t, text).Doc
	require.NotEmpty(t, doc.Sessions.GeoIPDB)
	require.Equal(t, want, doc.Policies)
}

// TestCountryDB: country.mmdb is geoiptest.Build's bytes for these two nets.
// To change it, write them there from a test.
func TestCountryDB(t *testing.T) {
	t.Parallel()
	want := geoiptest.Build(t, map[string]string{"127.0.0.0/8": "VN", "127.0.0.10/32": "ZZ"})
	got, err := os.ReadFile("country.mmdb")
	require.NoError(t, err)
	require.Equal(t, want, got)

	o := itOptions(t)
	_, err = soak.Init(o)
	require.NoError(t, err)
	require.Equal(t, want, itRead(t, o.Dir, "geoip/country.mmdb"), "the embedded bytes")
	db, err := geoip.Open(filepath.Join(o.Dir, "geoip", "country.mmdb"))
	require.NoError(t, err)
	for addr, country := range map[string]string{"127.0.0.1": "VN", "127.0.0.9": "VN", "127.0.0.10": "ZZ"} {
		got, ok := db.Country(netip.MustParseAddr(addr))
		require.True(t, ok, addr)
		require.Equal(t, country, got, addr)
	}
}

// TestPlayerLimitsHoldStorm: a storm, whose every client is 127.0.0.1, stays
// below the limit of one stream that the config sets and below the default of
// one address, on each listener. player-limit reaches the first and not the
// second.
func TestPlayerLimitsHoldStorm(t *testing.T) {
	t.Parallel()
	p := allStreamsPlan()
	text, err := soak.ConfigText(p, itSecrets())
	require.NoError(t, err)
	limits := itParse(t, text).Doc.Sessions
	require.Nil(t, limits.MaxPlayersPerAddress)
	require.Equal(t, soak.PlayersPerStream, *limits.MaxPlayersPerStream)
	require.Nil(t, limits.MaxPlayers)

	const (
		burst   = 30        // short sessions of each protocol, here all at once and on one stream
		windows = 1 + 2 + 2 // a churn window, two of conform-long, two probes
	)
	listeners, streams := map[string]int{}, map[string]int{} // the seats of the long-lived players
	for _, pl := range soak.Players(p) {
		listener := pl.Output
		switch listener {
		case "hls-ts", "hls-cmaf", "https", "dash", "push":
			continue // these hold no seat
		case "rtsp-udp":
			listener = "rtsp"
		}
		// Itself, its reconnect before the server saw it leave, and the
		// window across its wrap.
		n := 2
		if slices.Contains(soak.WrapRows(), pl.Row) {
			n++
		}
		listeners[listener] += n
		streams[pl.Stream+" on "+listener] += n
	}
	require.Len(t, listeners, 6, "httpts, rtmp, rtmps, rtsp, rtsps and srt")
	for listener, n := range listeners {
		if listener != "httpts" { // no default limits an address there
			require.LessOrEqual(t, n+windows+burst, sessions.DefaultMaxPerAddress, listener)
		}
	}
	for stream, n := range streams {
		require.LessOrEqual(t, n+windows+burst, soak.PlayersPerStream, stream)
	}
	require.NotContains(t, streams, "s-vod on srt")
	require.LessOrEqual(t, soak.PlayersPerStream+1+listeners["srt"]+windows, sessions.DefaultMaxPerAddress, "player-limit")
}
