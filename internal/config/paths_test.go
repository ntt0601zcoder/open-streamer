package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// pathsDoc is a Document with the assets directory, the TLS pair (cert,
// key) and the mounts given as name and path pairs.
func pathsDoc(assets, cert, key string, mounts ...string) Document {
	var d Document
	d.Server.AssetsDir = assets
	d.Server.TLS.CertFile = cert
	d.Server.TLS.KeyFile = key
	for i := 0; i+1 < len(mounts); i += 2 {
		d.VOD = append(d.VOD, vod.Mount{Name: mounts[i], Path: mounts[i+1]})
	}
	return d
}

// texts is the texts of errs.
func texts(errs []error) []string {
	out := make([]string, len(errs))
	for i, err := range errs {
		out[i] = err.Error()
	}
	return out
}

func TestCheckPaths(t *testing.T) {
	root := t.TempDir()
	at := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	const (
		dirs  = " (move one directory out of the other)"
		files = " (move the file out of the directory)"
	)
	cfg := at("etc", "openstreamer.yaml")

	refused := []struct {
		name       string
		doc        Document
		configFile string
		want       []string
	}{
		{
			"a mount equal to assets_dir",
			pathsDoc(at("assets"), "", "", "movies", at("assets")), cfg,
			[]string{"vod[0].path and server.assets_dir: one contains the other (move one of them)"},
		},
		{
			"a mount inside assets_dir",
			pathsDoc(at("assets"), "", "", "movies", at("assets", "movies")), cfg,
			[]string{"vod[0].path and server.assets_dir: one contains the other" + dirs},
		},
		{
			"assets_dir inside a mount",
			pathsDoc(at("media", "assets"), "", "", "clips", at("other"), "movies", at("media")), cfg,
			[]string{"vod[1].path and server.assets_dir: one contains the other" + dirs},
		},
		{
			"the config file inside a mount",
			pathsDoc("", "", "", "movies", at("etc")), cfg,
			[]string{"vod[0].path and the config file: one contains the other" + files},
		},
		{
			"tls.key_file inside a mount",
			pathsDoc("", at("tls", "cert.pem"), at("media", "key.pem"), "movies", at("media")), cfg,
			[]string{"vod[0].path and server.tls.key_file: one contains the other" + files},
		},
		{
			"assets_dir equal to the config file's path",
			pathsDoc(cfg, "", "", ""), cfg,
			[]string{"server.assets_dir and the config file: one contains the other (move one of them)"},
		},
		{
			"assets_dir holding the config file",
			pathsDoc(at("etc"), "", "", ""), cfg,
			[]string{"server.assets_dir and the config file: one contains the other" + files},
		},
		{
			"assets_dir holding the TLS pair, a mount holding everything",
			pathsDoc(at("srv", "assets"), at("srv", "assets", "c.pem"), at("srv", "assets", "k.pem"), "all", at("srv")), at("srv", "c.yaml"),
			[]string{
				"server.assets_dir and server.tls.cert_file: one contains the other" + files,
				"server.assets_dir and server.tls.key_file: one contains the other" + files,
				"vod[0].path and the config file: one contains the other" + files,
				"vod[0].path and server.tls.cert_file: one contains the other" + files,
				"vod[0].path and server.tls.key_file: one contains the other" + files,
				"vod[0].path and server.assets_dir: one contains the other" + dirs,
			},
		},
		{
			"a mount that is the root",
			pathsDoc(at("assets"), "", "", "all", string(filepath.Separator)), cfg,
			[]string{
				"vod[0].path and the config file: one contains the other" + files,
				"vod[0].path and server.assets_dir: one contains the other" + dirs,
			},
		},
		{
			"unclean spellings are cleaned before comparing",
			pathsDoc(at("assets")+string(filepath.Separator), "", "", "movies", at("x", "..", "assets", ".", "m")), cfg,
			[]string{"vod[0].path and server.assets_dir: one contains the other" + dirs},
		},
	}
	for _, c := range refused {
		errs := CheckPaths(c.doc, c.configFile)
		assert.Equal(t, c.want, texts(errs), c.name)
		for _, text := range texts(errs) {
			assert.NotContains(t, text, root, "%s: an error names a path", c.name)
			assert.NotContains(t, text, string(filepath.Separator)+"assets", c.name)
		}
	}

	accepted := []struct {
		name       string
		doc        Document
		configFile string
	}{
		{"nothing", Document{}, ""},
		{"the config file alone", Document{}, cfg},
		{"two nested mounts", pathsDoc("", "", "", "media", at("media"), "movies", at("media", "movies"), "again", at("media")), cfg},
		{"cert and key in one directory", pathsDoc(at("assets"), at("tls", "cert.pem"), at("tls", "key.pem")), at("tls", "openstreamer.yaml")},
		{"cert and key one file", pathsDoc("", at("tls", "pair.pem"), at("tls", "pair.pem")), cfg},
		{"siblings", pathsDoc(at("assets"), at("tls", "c.pem"), at("tls", "k.pem"), "movies", at("movies"), "clips", at("clips")), cfg},
		{"a sibling with a common prefix", pathsDoc(at("media"), "", "", "movies", at("media-movies"), "m", at("med")), at("media.yaml")},
	}
	for _, c := range accepted {
		assert.Empty(t, CheckPaths(c.doc, c.configFile), c.name)
	}

	// webhooks.file_root (M6.3, R-W9) is one more directory. Its texts
	// are matched by prefix: the hint in parentheses may be reworded.
	hooks := func(d Document, root string) Document {
		d.Webhooks.FileRoot = root
		return d
	}
	webhookRows := []struct {
		name string
		doc  Document
		want []string // prefixes, in order
	}{
		{
			"file_root equal to the config file's directory", hooks(Document{}, at("etc")),
			[]string{"webhooks.file_root and the config file: one contains the other"},
		},
		{
			"file_root a parent of tls.key_file", hooks(pathsDoc("", at("tls", "c.pem"), at("hooks", "tls", "k.pem")), at("hooks")),
			[]string{"webhooks.file_root and server.tls.key_file: one contains the other"},
		},
		{
			"file_root inside assets_dir", hooks(pathsDoc(at("assets"), "", ""), at("assets", "hooks")),
			[]string{"webhooks.file_root and server.assets_dir: one contains the other"},
		},
		{
			"file_root equal to a mount's path", hooks(pathsDoc("", "", "", "movies", at("movies")), at("movies")),
			[]string{"webhooks.file_root and vod[0].path: one contains the other"},
		},
		{
			"file_root a parent of assets_dir", hooks(pathsDoc(at("srv", "assets"), "", ""), at("srv")),
			[]string{"webhooks.file_root and server.assets_dir: one contains the other"},
		},
	}
	for _, c := range webhookRows {
		got := texts(CheckPaths(c.doc, cfg))
		if assert.Len(t, got, len(c.want), "%s: %v", c.name, got) {
			for i, w := range c.want {
				assert.True(t, strings.HasPrefix(got[i], w), "%s: %q, want the prefix %q", c.name, got[i], w)
			}
		}
		for _, text := range got {
			assert.NotContains(t, text, root, "%s: an error names a path", c.name)
		}
	}
	beside := hooks(pathsDoc(at("assets"), at("tls", "c.pem"), at("tls", "k.pem"), "movies", at("movies")), at("hooks"))
	assert.Empty(t, CheckPaths(beside, cfg), "file_root beside them all")
	for _, p := range pathsOf(pathsDoc(at("assets"), "", "", "movies", at("movies")), cfg) {
		assert.NotEqual(t, "webhooks.file_root", p.Key, "no file_root: no entry")
	}
	last := pathsOf(beside, cfg)
	assert.Equal(t, namedPath{Key: "webhooks.file_root", Path: at("hooks"), Dir: true}, last[len(last)-1], "appended last")

	// dvr.dir (M6.2, R-DV4) is one more directory, appended after
	// webhooks.file_root, so its texts name it first.
	dvr := func(d Document, dir string) Document {
		d.DVR.Dir = dir
		return d
	}
	const same = " (move one of them)"
	dvrRows := []struct {
		name string
		doc  Document
		want string
	}{
		{"equal to a mount", dvr(pathsDoc("", "", "", "movies", at("vod")), at("vod")), "dvr.dir and vod[0].path: one contains the other" + same},
		{"inside a mount", dvr(pathsDoc("", "", "", "movies", at("vod")), at("vod", "dvr")), "dvr.dir and vod[0].path: one contains the other" + dirs},
		{"around a mount", dvr(pathsDoc("", "", "", "clips", at("clips"), "movies", at("data", "vod")), at("data")), "dvr.dir and vod[1].path: one contains the other" + dirs},
		{"equal to assets_dir", dvr(pathsDoc(at("assets"), "", ""), at("assets")), "dvr.dir and server.assets_dir: one contains the other" + same},
		{"inside assets_dir", dvr(pathsDoc(at("assets"), "", ""), at("assets", "dvr")), "dvr.dir and server.assets_dir: one contains the other" + dirs},
		{"around assets_dir", dvr(pathsDoc(at("srv", "assets"), "", ""), at("srv")), "dvr.dir and server.assets_dir: one contains the other" + dirs},
		{"equal to file_root", dvr(hooks(Document{}, at("hooks")), at("hooks")), "dvr.dir and webhooks.file_root: one contains the other" + same},
		{"inside file_root", dvr(hooks(Document{}, at("hooks")), at("hooks", "dvr")), "dvr.dir and webhooks.file_root: one contains the other" + dirs},
		{"around file_root", dvr(hooks(Document{}, at("var", "hooks")), at("var")), "dvr.dir and webhooks.file_root: one contains the other" + dirs},
		{"holding the config file", dvr(Document{}, at("etc")), "dvr.dir and the config file: one contains the other" + files},
		{"holding tls.cert_file", dvr(pathsDoc("", at("dvr", "c.pem"), at("tls", "k.pem")), at("dvr")), "dvr.dir and server.tls.cert_file: one contains the other" + files},
		{"holding tls.key_file", dvr(pathsDoc("", at("tls", "c.pem"), at("dvr", "k.pem")), at("dvr")), "dvr.dir and server.tls.key_file: one contains the other" + files},
	}
	for _, c := range dvrRows {
		got := texts(CheckPaths(c.doc, cfg))
		assert.Equal(t, []string{c.want}, got, c.name)
		for _, text := range got {
			assert.NotContains(t, text, root, "%s: an error names a path", c.name)
		}
	}
	// A name that only starts alike is not inside.
	assert.Empty(t, CheckPaths(dvr(pathsDoc("", "", "", "movies", at("data", "vod")), at("data", "dvr")), cfg), "/data/dvr beside /data/vod")
	assert.Empty(t, CheckPaths(dvr(pathsDoc("", "", "", "movies", at("data", "dvr")), at("data", "dvr2")), cfg), "/data/dvr2 beside a mount /data/dvr")
	assert.Empty(t, CheckPaths(dvr(pathsDoc(at("data", "dvr2"), "", ""), at("data", "dvr")), cfg), "/data/dvr beside assets_dir /data/dvr2")
	assert.Empty(t, CheckPaths(dvr(beside, at("dvr")), cfg), "dvr.dir beside them all")
	for _, p := range pathsOf(beside, cfg) {
		assert.NotEqual(t, "dvr.dir", p.Key, "no dvr.dir: no entry")
	}
	last = pathsOf(dvr(beside, at("dvr")), cfg)
	assert.Equal(t, namedPath{Key: "dvr.dir", Path: at("dvr"), Dir: true}, last[len(last)-1], "appended last")
	assert.Equal(t, "webhooks.file_root", last[len(last)-2].Key, "after webhooks.file_root")

	t.Run("relative paths", func(t *testing.T) {
		t.Chdir(root)
		// assets_dir is resolved against the working directory first.
		errs := CheckPaths(pathsDoc("assets", "", "", "movies", at("assets", "m")), cfg)
		assert.Equal(t, []string{"vod[0].path and server.assets_dir: one contains the other" + dirs}, texts(errs))
		errs = CheckPaths(pathsDoc(filepath.Join("srv", "..", "assets"), "", "", "movies", at("assets")), cfg)
		assert.Len(t, errs, 1)
		// So is a relative config file and TLS file.
		errs = CheckPaths(pathsDoc("etc", "", "k.pem", "movies", root), "openstreamer.yaml")
		assert.Equal(t, []string{
			"vod[0].path and the config file: one contains the other" + files,
			"vod[0].path and server.tls.key_file: one contains the other" + files,
			"vod[0].path and server.assets_dir: one contains the other" + dirs,
		}, texts(errs))
		assert.Empty(t, CheckPaths(pathsDoc("assets", "", "", "movies", at("movies")), "openstreamer.yaml"))
	})

	t.Run("capped", func(t *testing.T) {
		mounts := make([]string, 0, 2*vod.MaxMounts)
		for range vod.MaxMounts {
			mounts = append(mounts, "m", at("all"))
		}
		d := pathsDoc(at("all", "assets"), at("all", "c.pem"), at("all", "k.pem"), mounts...)
		errs := CheckPaths(d, at("all", "c.yaml"))
		require.Len(t, errs, MaxErrors+1)
		assert.Equal(t, "and 156 more", errs[MaxErrors].Error())
	})
}

// TestCheckPathsExisting checks the committed configs (frozen exception 9):
// none fails CheckPaths. The config builders of the server's and the e2e
// tests are proven by those packages' suites.
func TestCheckPathsExisting(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "*.yaml"))
	require.NoError(t, err)
	files = append(files, filepath.Join("..", "..", "cmd", "openstreamer", "openstreamer.example.yaml"))
	checked := 0
	for _, f := range files {
		b, err := os.ReadFile(f)
		require.NoError(t, err)
		// The example ships placeholders where the hashes go.
		text := strings.ReplaceAll(string(b), "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password", hashAt(1000))
		p, err := Parse([]byte(text), testOpt)
		require.NoError(t, err, f)
		abs, err := filepath.Abs(f)
		require.NoError(t, err)
		assert.Empty(t, CheckPaths(p.Doc, abs), f)
		checked++
	}
	assert.GreaterOrEqual(t, checked, 1, "no committed config was checked")

	// The example with its commented TLS pair, assets directory and VOD
	// mount in force, installed where its comments say, beside its TLS
	// files.
	b, err := os.ReadFile(files[len(files)-1])
	require.NoError(t, err)
	text := strings.NewReplacer(
		"REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password", hashAt(1000),
		"  # tls:\n  #   cert_file:", "  tls:\n    cert_file:",
		"\n  #   key_file:", "\n    key_file:",
		"  # assets_dir:", "  assets_dir:",
		"\n# vod:\n", "\nvod:\n",
		"\n#   - name: movies\n", "\n  - name: movies\n",
		"\n#     path:", "\n    path:",
	).Replace(string(b))
	p, err := Parse([]byte(text), testOpt)
	require.NoError(t, err)
	require.NotEmpty(t, p.Doc.Server.TLS.KeyFile)
	require.NotEmpty(t, p.Doc.Server.AssetsDir)
	require.Len(t, p.Doc.VOD, 1)
	require.Equal(t, []string{"movies"}, p.Mounts.Names())
	assert.Empty(t, CheckPaths(p.Doc, "/etc/openstreamer/openstreamer.yaml"))
}

// TestCheckPathsGeoIPDB checks sessions.geoip_db (v2.0.1), one more file
// path, appended after dvr.dir.
func TestCheckPathsGeoIPDB(t *testing.T) {
	root := t.TempDir()
	at := func(parts ...string) string { return filepath.Join(append([]string{root}, parts...)...) }
	cfg := at("etc", "openstreamer.yaml")
	geo := func(d Document, path string) Document {
		d.Sessions.GeoIPDB = path
		return d
	}
	const files = " (move the file out of the directory)"
	for _, c := range []struct {
		name string
		doc  Document
		want string
	}{
		{"inside a mount", geo(pathsDoc("", "", "", "movies", at("vod")), at("vod", "geo.mmdb")), "sessions.geoip_db and vod[0].path: one contains the other" + files},
		{"inside assets_dir", geo(pathsDoc(at("assets"), "", ""), at("assets", "geo.mmdb")), "sessions.geoip_db and server.assets_dir: one contains the other" + files},
		{"inside dvr.dir", geo(Document{DVR: DVR{Dir: at("dvr")}}, at("dvr", "geo.mmdb")), "sessions.geoip_db and dvr.dir: one contains the other" + files},
		{"inside file_root", geo(Document{Webhooks: Webhooks{FileRoot: at("hooks")}}, at("hooks", "geo.mmdb")), "sessions.geoip_db and webhooks.file_root: one contains the other" + files},
	} {
		got := texts(CheckPaths(c.doc, cfg))
		assert.Equal(t, []string{c.want}, got, c.name)
		for _, text := range got {
			assert.NotContains(t, text, root, "%s: an error names a path", c.name)
		}
	}
	// Two files never fail, the config file included.
	assert.Empty(t, CheckPaths(geo(Document{}, cfg), cfg))
	// Beside everything, and with no geoip_db no entry.
	d := pathsDoc(at("assets"), "", "", "movies", at("vod"))
	d.DVR.Dir = at("dvr")
	assert.Empty(t, CheckPaths(geo(d, at("geo", "GeoLite2-Country.mmdb")), cfg))
	for _, p := range pathsOf(d, cfg) {
		assert.NotEqual(t, "sessions.geoip_db", p.Key, "no geoip_db: no entry")
	}
	last := pathsOf(geo(d, at("geo.mmdb")), cfg)
	assert.Equal(t, namedPath{Key: "sessions.geoip_db", Path: at("geo.mmdb")}, last[len(last)-1], "appended last")
	assert.Equal(t, "dvr.dir", last[len(last)-2].Key, "after dvr.dir")
}
