package soak

import (
	"bytes"
	"crypto/rand"
	_ "embed" // countryDB
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// countryDB is the country database of the policy soak-rules: 127.0.0.0/8
// is in VN, and 127.0.0.10 in ZZ. TestCountryDB says how it is made.
//
//go:embed country.mmdb
var countryDB []byte

// InitOptions are what Init makes a soak from. Every field but NVENC,
// LayoutRoot, VODSeconds and Without must be set.
type InitOptions struct {
	Dir     string // the data directory
	Version string // the version of the server to soak
	APIHost string // the IP address that the API listens on
	NVENC   bool   // with the streams abr-nv and s-av1

	Layout Layout
	// LayoutRoot is "" for the install, whose files the root scripts put in
	// place. Otherwise the soak runs from Layout.Under(LayoutRoot): Init
	// makes its directories and the files of the server in them.
	LayoutRoot string

	Ports        Ports
	SourceHeight int
	VODSeconds   int      // the length of loop.mp4; 0 means 600
	Without      []string // streams to leave out; those that need NVENC may be named without it
}

// The names of the files of a data directory that Init writes, beside
// plan.json and plan.env.
const (
	initSecretsFile = "secrets.json"
	initConfigFile  = "openstreamer.yaml"
)

// initVODSeconds is the length of loop.mp4 unless InitOptions says another.
const initVODSeconds = 600

// Init makes the soak's secrets, the configs of the server and of MediaMTX,
// the TLS pair, the watermark images, the country database and the plan, and
// writes them into the data directory, which may hold other files but none
// of these: it refuses to write over one, and then changes nothing. Its
// errors name no path.
func Init(o InitOptions) (Plan, error) {
	p, err := initPlan(o)
	if err != nil {
		return Plan{}, err
	}
	files, err := initFiles(o, p, initSecrets())
	if err != nil {
		return Plan{}, err
	}
	for _, name := range []string{planFile, planEnv} { // Save writes these
		if err := initAbsent(name, filepath.Join(o.Dir, name)); err != nil {
			return Plan{}, err
		}
	}
	for _, f := range files {
		if err := initAbsent(f.name, f.path); err != nil {
			return Plan{}, err
		}
	}
	if err := initWrite(o, p, files); err != nil {
		return Plan{}, err
	}
	return p, nil
}

// initPlan is the plan that o asks for.
func initPlan(o InitOptions) (Plan, error) {
	refuse := func(why string) (Plan, error) { return Plan{}, errors.New("soak: init: " + why) }
	ip, err := netip.ParseAddr(o.APIHost)
	switch {
	case err != nil || ip.Zone() != "" || ip.IsUnspecified():
		return refuse("the API's host must be one IP address, without a port")
	case o.Dir == "":
		return refuse("no data directory is given")
	case o.Version == "":
		return refuse("no version is given")
	case o.SourceHeight < 2 || o.SourceHeight%2 != 0:
		return refuse("the height of the sources must be an even number above 0")
	case o.VODSeconds < 0:
		return refuse("the length of the VOD file is below 0")
	case o.LayoutRoot != "" && !filepath.IsAbs(o.LayoutRoot):
		return refuse("the root of the layout must be an absolute path")
	}
	for _, port := range o.Ports.List() {
		if port.Port < 1 || port.Port > 65535 {
			return refuse(port.Use + " has no port from 1 to 65535")
		}
	}
	l := o.Layout
	for _, path := range []string{l.ConfigFile, l.TLSDir, l.StateDir, l.MediaDir} {
		if !filepath.IsAbs(path) {
			return refuse("every path of the layout must be absolute")
		}
	}
	if o.LayoutRoot != "" {
		l = l.Under(o.LayoutRoot)
	}
	p := Plan{
		Version: o.Version, APIHost: o.APIHost, Ports: o.Ports, Layout: l, Images: PinnedImages(),
		NVENC: o.NVENC, SourceHeight: o.SourceHeight, VODSeconds: o.VODSeconds,
	}
	if p.VODSeconds == 0 {
		p.VODSeconds = initVODSeconds
	}
	p.Streams, err = initStreams(o)
	return p, err
}

// initStreams are the names of the streams that run: the table's, less those
// of o.Without and, without NVENC, less the two that need it.
func initStreams(o InitOptions) ([]string, error) {
	table := initTable(o.Ports, Secrets{})
	for _, w := range o.Without {
		if !slices.ContainsFunc(table, func(d spec.Stream) bool { return d.Name == w }) {
			return nil, fmt.Errorf("soak: init: %q, to be left out, is no stream of the soak", w)
		}
	}
	var names []string
	for _, d := range table {
		if !slices.Contains(o.Without, d.Name) && (o.NVENC || !initNeedsNVENC(d.Name)) {
			names = append(names, d.Name)
		}
	}
	for _, d := range table {
		if !slices.Contains(names, d.Name) {
			continue
		}
		for _, from := range initReads(d, o.Ports) {
			if !slices.Contains(names, from) {
				return nil, fmt.Errorf("soak: init: %s is left out, but %s reads it", from, d.Name)
			}
		}
	}
	return names, nil
}

// initSecrets makes every secret and canary of a soak.
func initSecrets() Secrets {
	random := func(n int) []byte {
		b := make([]byte, n)
		_, _ = rand.Read(b) // never fails
		return b
	}
	secret := func(n int) string { return base64.RawURLEncoding.EncodeToString(random(n)) }
	canary := func() string { return "soakcanary-" + hex.EncodeToString(random(8)) }
	return Secrets{
		Editor: User{Name: "soak-editor", Password: secret(24)},
		Viewer: User{Name: "soak-viewer", Password: secret(24)},

		TokenSecret: secret(48), PolicySecret: secret(48), HookSecret: secret(48), SRTPassphrase: secret(32),

		HookHeader: canary(), MTXReadPass: canary(), MTXPubPass: canary(), SRTInPassphrase: canary(), SRTStreamS: canary(),
	}
}

// LoadSecrets reads the secrets.json of a data directory. It refuses a file
// that others may read, and one that lacks a secret.
func LoadSecrets(dir string) (Secrets, error) {
	fail := func(err error) (Secrets, error) {
		return Secrets{}, fmt.Errorf("soak: read %s: %w", initSecretsFile, pathless(err))
	}
	f, err := os.Open(filepath.Join(dir, initSecretsFile))
	if err != nil {
		return fail(err)
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return fail(err)
	}
	if info.Mode() != 0o600 { // a regular file, too
		return fail(errors.New("it must be a file of mode 0600"))
	}
	var s Secrets
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return fail(errors.New("it does not hold the soak's secrets")) // the decoder's text may quote one
	}
	if slices.Contains(s.List(), "") || s.Editor.Name == "" || s.Viewer.Name == "" {
		return fail(errors.New("a secret is missing"))
	}
	return s, nil
}

// initFile is one file to write.
type initFile struct {
	name string // what an error calls it: never a path of the host
	path string
	mode os.FileMode
	data []byte
}

// initFiles are the files of the data directory but the plan's, and with a
// layout root those that the server reads from the layout.
func initFiles(o InitOptions, p Plan, s Secrets) ([]initFile, error) {
	text, err := ConfigText(p, s)
	if err != nil {
		return nil, err
	}
	if err := initCheck(p, text); err != nil {
		return nil, err
	}
	mtx, err := MediaMTXConfig(p, s)
	if err != nil {
		return nil, err
	}
	cert, key, ca, err := initTLS(p.APIHost, time.Now())
	if err != nil {
		return nil, err
	}
	markA, err := initImage(initMarkA)
	if err != nil {
		return nil, err
	}
	markB, err := initImage(initMarkB)
	if err != nil {
		return nil, err
	}
	secrets, err := initJSON(s)
	if err != nil {
		return nil, err
	}
	tab, err := initJSON(map[string]string{
		"OSC_SOAK_URL":       "http://" + net.JoinHostPort(p.APIHost, strconv.Itoa(p.Ports.API)) + "/console/",
		"OSC_SOAK_USER":      s.Viewer.Name,
		"OSC_SOAK_PASSWORD":  s.Viewer.Password,
		"OSC_SOAK_MIN_HOURS": "24",
		"OSC_SOAK_OUT":       "/out",
	})
	if err != nil {
		return nil, err
	}

	var files []initFile
	in := func(name string, mode os.FileMode, data []byte) {
		files = append(files, initFile{name, filepath.Join(o.Dir, name), mode, data})
	}
	in(initSecretsFile, 0o600, secrets)
	in("scan.list", 0o600, []byte(strings.Join(s.List(), "\n")+"\n"))
	in(initConfigFile, 0o600, text)
	in("mediamtx.yml", 0o600, mtx)
	in("tls/cert.pem", 0o644, cert)
	in("tls/key.pem", 0o600, key)
	in("tls/ca.pem", 0o644, ca)
	in("assets/mark-a.png", 0o644, markA)
	in("assets/mark-b.png", 0o644, markB)
	in("geoip/country.mmdb", 0o600, countryDB)
	in("console-tab.json", 0o600, tab)
	if o.LayoutRoot != "" {
		l := p.Layout
		files = append(files,
			initFile{"the layout's config file", l.ConfigFile, 0o600, text},
			initFile{"the layout's certificate", filepath.Join(l.TLSDir, "cert.pem"), 0o644, cert},
			initFile{"the layout's key", filepath.Join(l.TLSDir, "key.pem"), 0o600, key},
			initFile{"the layout's CA", filepath.Join(l.TLSDir, "ca.pem"), 0o644, ca},
			initFile{"the layout's country database", initCountryFile(l), 0o600, countryDB},
		)
	}
	return files, nil
}

// initJSON is v as an indented document.
func initJSON(v any) ([]byte, error) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("soak: init: encode: %w", err)
	}
	return append(b, '\n'), nil
}

// initCheck reports what the server would refuse of its config.
func initCheck(p Plan, text []byte) error {
	doc, err := config.Parse(text, config.Options{Listens: ingest.Listens, ListenApp: ingest.ListenApp})
	if err != nil {
		return fmt.Errorf("soak: init: the server would refuse its config: %w", err)
	}
	if errs := config.CheckPaths(doc.Doc, p.Layout.ConfigFile); len(errs) > 0 {
		return fmt.Errorf("soak: init: the server would refuse its config: %w", errors.Join(errs...))
	}
	return nil
}

// initAbsent refuses a file that is there.
func initAbsent(name, path string) error {
	switch _, err := os.Lstat(path); {
	case err == nil:
		return fmt.Errorf("soak: init: %s is there already", name)
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("soak: init: look for %s: %w", name, pathless(err))
	}
	return nil
}

// initWrite makes the directories and writes the files, then the plan. When
// one fails it removes those it wrote, so that Init can be run again.
func initWrite(o InitOptions, p Plan, files []initFile) (err error) {
	var written []string
	defer func() {
		if err != nil {
			for _, path := range written {
				_ = os.Remove(path)
			}
		}
	}()
	if err := os.MkdirAll(o.Dir, 0o700); err != nil {
		return fmt.Errorf("soak: init: make the data directory: %w", pathless(err))
	}
	if o.LayoutRoot != "" {
		l := p.Layout
		for _, dir := range []string{
			filepath.Dir(l.ConfigFile), l.TLSDir, l.MediaDir,
			initAssetsDir(l), initHooksDir(l), filepath.Dir(initCountryFile(l)),
		} {
			if err := os.MkdirAll(dir, 0o750); err != nil {
				return fmt.Errorf("soak: init: make the layout's directories: %w", pathless(err))
			}
		}
	}
	for _, f := range files {
		if err := os.MkdirAll(filepath.Dir(f.path), 0o700); err != nil {
			return fmt.Errorf("soak: init: make the directory of %s: %w", f.name, pathless(err))
		}
		w, err := os.OpenFile(f.path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, f.mode)
		if err != nil {
			return fmt.Errorf("soak: init: write %s: %w", f.name, pathless(err))
		}
		written = append(written, f.path)
		_, err = w.Write(f.data)
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("soak: init: write %s: %w", f.name, pathless(err))
		}
	}
	written = append(written, filepath.Join(o.Dir, planFile), filepath.Join(o.Dir, planEnv))
	return p.Save(o.Dir)
}

// The server's directories and files below the state directory.
func initAssetsDir(l Layout) string   { return filepath.Join(l.StateDir, "assets") }
func initHooksDir(l Layout) string    { return filepath.Join(l.StateDir, "webhooks") }
func initCountryFile(l Layout) string { return filepath.Join(l.StateDir, "geoip", "country.mmdb") }

// initHeader is the comment at the top of the server's config.
const initHeader = `# The config of the soaked server, written by ossoak init. The soak edits it
# through the API while it runs.
`

// ConfigText is the whole config file of the soaked server. The hashes of
// the passwords have a new salt at each call.
//
// Of the player limits it sets that of one stream alone, which player-limit
// reaches and a storm does not. The others stay at their defaults, which an
// operator runs too: every client of the soak has the address 127.0.0.1, and
// the 64 players that one address may have on a listener of RTMP, RTSP or
// SRT are more than a storm brings to any (TestPlayerLimitsHoldStorm). On
// HTTP-TS nothing limits an address by default.
func ConfigText(p Plan, s Secrets) ([]byte, error) {
	perStream := PlayersPerStream
	doc := config.Document{
		Version: config.Version,
		Sessions: config.Sessions{
			TokenSecret:         s.TokenSecret,
			GeoIPDB:             initCountryFile(p.Layout),
			MaxPlayersPerStream: &perStream,
		},
		VOD: []vod.Mount{{Name: initMount, Path: p.Layout.MediaDir}},
		DVR: config.DVR{Dir: filepath.Join(p.Layout.StateDir, "dvr")},

		Policies:  Policies(p, s),
		Templates: Templates(p),
		Streams:   StreamDocs(p, s),
	}
	for _, u := range []struct {
		User
		role string
	}{{s.Editor, "editor"}, {s.Viewer, "viewer"}} {
		hash, err := auth.HashPassword(u.Password)
		if err != nil {
			return nil, fmt.Errorf("soak: hash the password of %s: %w", u.Name, err)
		}
		doc.Users = append(doc.Users, config.User{Name: u.Name, Role: u.role, Password: hash})
	}

	listen := func(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
	srv := &doc.Server
	srv.TLS.CertFile = filepath.Join(p.Layout.TLSDir, "cert.pem")
	srv.TLS.KeyFile = filepath.Join(p.Layout.TLSDir, "key.pem")
	srv.HTTP.Listen, srv.HTTP.TLSListen = listen(p.Ports.HTTP), listen(p.Ports.HTTPS)
	srv.API.Listen = net.JoinHostPort(p.APIHost, strconv.Itoa(p.Ports.API))
	srv.API.TLSListen = listen(p.Ports.APITLS)
	srv.RTMP.Listen, srv.RTMP.TLSListen = listen(p.Ports.RTMP), listen(p.Ports.RTMPS)
	srv.RTSP.Listen, srv.RTSP.TLSListen, srv.RTSP.UDP = listen(p.Ports.RTSP), listen(p.Ports.RTSPS), true
	srv.SRT.Listen = listen(p.Ports.SRT)
	srv.AssetsDir = initAssetsDir(p.Layout)
	srv.Log.Level, srv.Log.Format = "info", "json"

	// The session events are sent only to a target that asks for them. Each
	// target has one filter by stream; a name of a stream that this run does
	// not have filters nothing.
	events := []string{"*", "session.*"}
	doc.Webhooks = config.Webhooks{
		FileRoot: initHooksDir(p.Layout),
		Targets: []config.WebhookTarget{
			{
				Name: "hooks", URL: initURL("http", p.Ports.Hooks, "/hooks"), Events: events,
				Secret: s.HookSecret, Headers: map[string]string{"X-Soak-Key": s.HookHeader},
				ExceptStreams: HookExceptStreams(),
			},
			{
				Name: "hookfile", File: filepath.Join(initHooksDir(p.Layout), "events.jsonl"), Events: events,
				Streams: HookFileStreams(), MaxBytes: 1 << 20, Keep: 3,
			},
		},
	}

	var b bytes.Buffer
	b.WriteString(initHeader)
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := errors.Join(enc.Encode(doc), enc.Close()); err != nil {
		return nil, fmt.Errorf("soak: encode the server's config: %w", err)
	}
	return b.Bytes(), nil
}
