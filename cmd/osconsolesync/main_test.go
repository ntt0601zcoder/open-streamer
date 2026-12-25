package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/console"
)

// placeholderIndex is the site the test roots start from.
const placeholderIndex = "<!doctype html><title>placeholder</title>\n"

// newRoot makes a repo root holding internal/console/site/index.html and a
// matching "version none" lock.
func newRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	site := filepath.Join(root, "internal", "console", "site")
	require.NoError(t, os.MkdirAll(site, 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(site, "index.html"), []byte(placeholderIndex), 0o644))
	tree, err := console.TreeHash(os.DirFS(site))
	require.NoError(t, err)
	l := console.Lock{Version: "none", URL: "-", SHA256: "-", Tree: tree}
	require.NoError(t, os.WriteFile(lockPath(root), l.Format(), 0o644))
	return root
}

func lockPath(root string) string { return filepath.Join(root, "internal", "console", "console.lock") }
func siteDir(root string) string  { return filepath.Join(root, "internal", "console", "site") }

// snapshot is every file under internal/console, path → content, so a
// test can prove nothing changed, leftovers included.
func snapshot(t *testing.T, root string) map[string]string {
	t.Helper()
	dir := filepath.Join(root, "internal", "console")
	m := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() {
			m[rel+"/"] = ""
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		m[rel] = string(b)
		return nil
	}))
	return m
}

func readLock(t *testing.T, root string) console.Lock {
	t.Helper()
	b, err := os.ReadFile(lockPath(root))
	require.NoError(t, err)
	l, err := console.ParseLock(b)
	require.NoError(t, err)
	return l
}

type tarEntry struct {
	hdr  tar.Header
	body []byte
}

func file(name, body string) tarEntry {
	return tarEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(body))}, body: []byte(body)}
}

func dir(name string) tarEntry {
	return tarEntry{hdr: tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o755}}
}

func makeTarball(t *testing.T, entries ...tarEntry) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz, err := gzip.NewWriterLevel(&buf, gzip.BestSpeed)
	require.NoError(t, err)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		h := e.hdr
		require.NoError(t, tw.WriteHeader(&h))
		if len(e.body) > 0 {
			_, err := tw.Write(e.body)
			require.NoError(t, err)
		}
	}
	require.NoError(t, tw.Close())
	require.NoError(t, gz.Close())
	return buf.Bytes()
}

// release is a valid release tarball.
func release(t *testing.T) []byte {
	return makeTarball(t,
		dir("site/"),
		dir("site/assets/"),
		file("site/assets/app-1a2b.js", "console.info(1)\n"),
		file("site/assets/app-1a2b.css", "body{}\n"),
		file("site/index.html", "<!doctype html><script src=assets/app-1a2b.js></script>\n"),
	)
}

func shaOf(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// fakeReleases serves tarballs at /<version>/open-streamer-console-<version>-site.tar.gz.
type fakeReleases struct {
	srv   *httptest.Server
	files map[string][]byte
	hits  atomic.Int64
}

func newReleases(t *testing.T) *fakeReleases {
	t.Helper()
	f := &fakeReleases{files: map[string][]byte{}}
	// httptest binds 127.0.0.1:0.
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.hits.Add(1)
		b, ok := f.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeReleases) put(version string, b []byte) {
	f.files["/"+version+"/open-streamer-console-"+version+"-site.tar.gz"] = b
}

func (f *fakeReleases) url(version string) string {
	return f.srv.URL + "/" + version + "/open-streamer-console-" + version + "-site.tar.gz"
}

func runTool(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var o, e bytes.Buffer
	code = run(context.Background(), args, &o, &e)
	return code, o.String(), e.String()
}

func syncArgs(f *fakeReleases, root, version, sha string) []string {
	return []string{"-root", root, "-base-url", f.srv.URL, "-version", version, "-sha256", sha}
}

func TestSyncInstalls(t *testing.T) {
	root := newRoot(t)
	f := newReleases(t)
	tb := release(t)
	f.put("v2.0.0-rc.1", tb)

	code, out, errOut := runTool(t, syncArgs(f, root, "v2.0.0-rc.1", shaOf(tb))...)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "v2.0.0-rc.1")
	assert.Empty(t, errOut)

	b, err := os.ReadFile(filepath.Join(siteDir(root), "assets", "app-1a2b.js"))
	require.NoError(t, err)
	assert.Equal(t, "console.info(1)\n", string(b))
	b, err = os.ReadFile(filepath.Join(siteDir(root), "index.html"))
	require.NoError(t, err)
	assert.Contains(t, string(b), "app-1a2b.js")

	l := readLock(t, root)
	assert.Equal(t, "v2.0.0-rc.1", l.Version)
	assert.Equal(t, f.url("v2.0.0-rc.1"), l.URL)
	assert.Equal(t, shaOf(tb), l.SHA256)
	tree, err := console.TreeHash(os.DirFS(siteDir(root)))
	require.NoError(t, err)
	assert.Equal(t, tree, l.Tree)

	// Modes are 0644 and 0755, and nothing is left beside site/ and the lock.
	if runtime.GOOS != "windows" {
		st, err := os.Stat(filepath.Join(siteDir(root), "index.html"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o644), st.Mode().Perm())
		st, err = os.Stat(filepath.Join(siteDir(root), "assets"))
		require.NoError(t, err)
		assert.Equal(t, os.FileMode(0o755), st.Mode().Perm())
	}
	ents, err := os.ReadDir(filepath.Join(root, "internal", "console"))
	require.NoError(t, err)
	names := make([]string, 0, len(ents))
	for _, e := range ents {
		names = append(names, e.Name())
	}
	assert.ElementsMatch(t, []string{"console.lock", "site"}, names)

	// An uppercase -sha256 (as some tools print it) is the same hash.
	code, _, errOut = runTool(t, syncArgs(f, root, "v2.0.0-rc.1", strings.ToUpper(shaOf(tb)))...)
	require.Equal(t, 0, code, errOut)
}

func TestSyncShaMismatch(t *testing.T) {
	root := newRoot(t)
	f := newReleases(t)
	tb := release(t)
	f.put("v2.0.0", tb)
	before := snapshot(t, root)

	other := shaOf([]byte("something else"))
	code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", other)...)
	assert.Equal(t, 1, code)
	assert.Contains(t, errOut, "osconsolesync: download: the tarball does not match -sha256")
	assert.Equal(t, before, snapshot(t, root))
}

func TestSyncRefuses(t *testing.T) {
	big := make([]byte, 1<<20)
	bigEntries := make([]tarEntry, 0, 66)
	bigEntries = append(bigEntries, file("site/index.html", "x"))
	for i := range 65 {
		bigEntries = append(bigEntries, tarEntry{
			hdr:  tar.Header{Name: fmt.Sprintf("site/zzsecret%02d.bin", i), Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(big))},
			body: big,
		})
	}
	many := make([]tarEntry, 0, 2001)
	many = append(many, file("site/index.html", "x"))
	for i := range 2000 {
		many = append(many, file(fmt.Sprintf("site/zzsecret%04d.txt", i), "x"))
	}
	link := func(name string, typ byte, target string) tarEntry {
		return tarEntry{hdr: tar.Header{Name: name, Typeflag: typ, Linkname: target, Mode: 0o777}}
	}
	cases := []struct {
		name    string
		entries []tarEntry
		rule    string
	}{
		{"dotdot", []tarEntry{file("site/index.html", "x"), file("../zzsecret", "x")}, `a path climbs out with ".."`},
		{"absolute", []tarEntry{file("site/index.html", "x"), file("/zzsecret", "x")}, "an absolute path"},
		{"climb inside site", []tarEntry{file("site/index.html", "x"), file("site/../../zzsecret", "x")}, `a path climbs out with ".."`},
		{"symlink", []tarEntry{file("site/index.html", "x"), link("site/zzsecret", tar.TypeSymlink, "/etc/passwd")}, "a symlink"},
		{"hard link", []tarEntry{file("site/index.html", "x"), link("site/zzsecret", tar.TypeLink, "site/index.html")}, "a hard link"},
		{"char device", []tarEntry{file("site/index.html", "x"), {hdr: tar.Header{Name: "site/zzsecret", Typeflag: tar.TypeChar, Devmajor: 1, Devminor: 3}}}, "a device"},
		{"block device", []tarEntry{file("site/index.html", "x"), {hdr: tar.Header{Name: "site/zzsecret", Typeflag: tar.TypeBlock, Devmajor: 8}}}, "a device"},
		{"fifo", []tarEntry{file("site/index.html", "x"), {hdr: tar.Header{Name: "site/zzsecret", Typeflag: tar.TypeFifo}}}, "a FIFO"},
		{"outside site", []tarEntry{file("site/index.html", "x"), file("zzsecret/x", "x")}, "an entry outside site/"},
		{"site is a file", []tarEntry{file("site", "x")}, "site/ is not a directory"},
		{"dot dir", []tarEntry{file("site/index.html", "x"), file("site/.vite/manifest.json", "{}")}, "a dot path"},
		{"dot file", []tarEntry{file("site/index.html", "x"), file("site/.gitkeep", "")}, "a dot path"},
		{"dot file deep", []tarEntry{file("site/index.html", "x"), file("site/assets/.zzsecret", "")}, "a dot path"},
		{"dot segment", []tarEntry{file("site/index.html", "x"), file("site/./zzsecret", "x")}, "a path is not in canonical form"},
		{"double slash", []tarEntry{file("site/index.html", "x"), file("site//zzsecret", "x")}, "a path is not in canonical form"},
		{"backslash", []tarEntry{file("site/index.html", "x"), file(`site/zz\secret`, "x")}, "a name holds a NUL"},
		{"newline", []tarEntry{file("site/index.html", "x"), file("site/zz\nsecret", "x")}, "a name holds a NUL"},
		{"repeated", []tarEntry{file("site/index.html", "x"), file("site/zzsecret", "x"), file("site/zzsecret", "y")}, "an entry is repeated"},
		{"file under file", []tarEntry{file("site/index.html", "x"), file("site/zzsecret", "x"), file("site/zzsecret/y", "y")}, "a file and a directory share a name"},
		{"file over dir", []tarEntry{file("site/index.html", "x"), file("site/zzsecret/y", "y"), file("site/zzsecret", "x")}, "a file and a directory share a name"},
		{"case", []tarEntry{file("site/index.html", "x"), file("site/zzSecret.js", "x"), file("site/zzsecret.js", "y")}, "two names differ only in case"},
		{"case in a parent", []tarEntry{file("site/index.html", "x"), file("site/zzA/x.js", "x"), file("site/zza/y.js", "y")}, "two names differ only in case"},
		{"case of a dir entry", []tarEntry{file("site/index.html", "x"), file("site/zzA/x.js", "x"), dir("site/zza/")}, "two names differ only in case"},
		{"no index", []tarEntry{dir("site/"), file("site/zzsecret.js", "x")}, "the tarball holds no site/index.html"},
		{"empty", nil, "the tarball holds no site/index.html"},
		{"2001 entries", many, "the tarball holds more than 2000 entries"},
		{"65 MiB in all", bigEntries, "the tarball unpacks to more than 64 MiB"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := newRoot(t)
			f := newReleases(t)
			tb := makeTarball(t, tc.entries...)
			f.put("v2.0.0", tb)
			before := snapshot(t, root)

			code, out, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(tb))...)
			assert.Equal(t, 1, code, errOut)
			assert.Empty(t, out)
			assert.Contains(t, errOut, "osconsolesync: unpack: "+tc.rule)
			assert.NotContains(t, errOut, "zzsecret")
			assert.NotContains(t, errOut, "passwd")
			assert.Equal(t, before, snapshot(t, root))
		})
	}

	t.Run("not a gzip tar", func(t *testing.T) {
		root := newRoot(t)
		f := newReleases(t)
		tb := []byte("zzsecret: this is not a tarball")
		f.put("v2.0.0", tb)
		before := snapshot(t, root)
		code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(tb))...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: unpack: the tarball is not a valid gzip tar")
		assert.NotContains(t, errOut, "zzsecret")
		assert.Equal(t, before, snapshot(t, root))
	})

	t.Run("data past the end", func(t *testing.T) {
		root := newRoot(t)
		f := newReleases(t)
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		require.NoError(t, tw.WriteHeader(&tar.Header{Name: "site/index.html", Typeflag: tar.TypeReg, Mode: 0o644, Size: 1}))
		_, err := tw.Write([]byte("x"))
		require.NoError(t, err)
		require.NoError(t, tw.Close())
		_, err = gz.Write(make([]byte, 2<<20))
		require.NoError(t, err)
		require.NoError(t, gz.Close())
		tb := buf.Bytes()
		f.put("v2.0.0", tb)
		before := snapshot(t, root)
		code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(tb))...)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: unpack: the tarball holds data past its end\n", errOut)
		assert.Equal(t, before, snapshot(t, root))
	})

	t.Run("truncated", func(t *testing.T) {
		root := newRoot(t)
		f := newReleases(t)
		full := release(t)
		tb := full[:len(full)/2]
		f.put("v2.0.0", tb)
		before := snapshot(t, root)
		code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(tb))...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: unpack: the tarball is not a valid gzip tar")
		assert.Equal(t, before, snapshot(t, root))
	})
}

// hostPath matches an absolute path of the host in a message.
var hostPath = regexp.MustCompile(`(^|[\s"'(=:])/[^\s/]`)

func assertNoHostPath(t *testing.T, msg string, roots ...string) {
	t.Helper()
	assert.NotRegexp(t, hostPath, msg)
	wd, err := os.Getwd()
	require.NoError(t, err)
	for _, s := range append(roots, wd, os.TempDir()) {
		assert.NotContains(t, msg, s)
	}
	if home, err := os.UserHomeDir(); err == nil {
		assert.NotContains(t, msg, home)
	}
}

// A flag the tool does not define, or a value it cannot parse, is reported
// without its text: an argument may be a host path. Only the name of one of
// the tool's flags is quoted.
func TestFlagErrorsHoldNoHostPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "site.tar.gz")
	for _, tc := range []struct {
		args []string
		msg  string
	}{
		{[]string{"-" + path}, "flag provided but not defined"},
		{[]string{"-check", "-" + path + "=1"}, "flag provided but not defined"},
		{[]string{"-check=" + path}, "-check: invalid value"},
		{[]string{"-require-release=" + path, "-check"}, "-require-release: invalid value"},
		{[]string{"-=" + path}, "bad flag syntax"},
		{[]string{"-check", "-root"}, "-root: needs a value"},
	} {
		t.Run(tc.msg, func(t *testing.T) {
			code, out, errOut := runTool(t, tc.args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			assert.Contains(t, errOut, "osconsolesync: usage: "+tc.msg+"\n")
			assert.Contains(t, errOut, "usage: osconsolesync")
			assertNoHostPath(t, errOut, dir)
		})
	}
}

func TestSyncErrorsHoldNoHostPath(t *testing.T) {
	t.Run("read-only root", func(t *testing.T) {
		if runtime.GOOS == "windows" || os.Geteuid() == 0 {
			t.Skip("needs a non-root POSIX user, for whom 0555 refuses writes")
		}
		root := newRoot(t)
		f := newReleases(t)
		tb := release(t)
		f.put("v2.0.0", tb)
		consoleDir := filepath.Join(root, "internal", "console")
		require.NoError(t, os.Chmod(consoleDir, 0o555))
		t.Cleanup(func() { _ = os.Chmod(consoleDir, 0o755) })
		before := snapshot(t, root)

		code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(tb))...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut,
			"osconsolesync: install: the site directory (internal/console/site under -root) cannot be written (permission denied)")
		assertNoHostPath(t, errOut, root)
		assert.Equal(t, before, snapshot(t, root))

		code, _, errOut = runTool(t, "-root", root, "-from-dir", newConsoleDir(t))
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: install: the site directory (internal/console/site under -root) cannot be written")
		assertNoHostPath(t, errOut, root)
	})

	t.Run("missing -from-dir", func(t *testing.T) {
		root := newRoot(t)
		missing := filepath.Join(t.TempDir(), "nope")
		code, _, errOut := runTool(t, "-root", root, "-from-dir", missing)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: -from-dir: its site directory cannot be read (no such file or directory)")
		assertNoHostPath(t, errOut, root, missing)
	})

	t.Run("missing root", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "nope")
		f := newReleases(t)
		code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(nil))...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: install: the lock file (internal/console/console.lock under -root) cannot be read")
		assertNoHostPath(t, errOut, root)
		assert.Zero(t, f.hits.Load(), "nothing is downloaded outside a repo root")

		code, _, errOut = runTool(t, "-root", root, "-check")
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: check: the lock file (internal/console/console.lock under -root) cannot be read")
		assertNoHostPath(t, errOut, root)
	})

	t.Run("download errors", func(t *testing.T) {
		root := newRoot(t)
		f := newReleases(t)
		code, _, errOut := runTool(t, syncArgs(f, root, "v9.9.9", shaOf(nil))...)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: download: HTTP 404\n", errOut)

		f.srv.Close()
		code, _, errOut = runTool(t, syncArgs(f, root, "v9.9.9", shaOf(nil))...)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: download: the connection was refused\n", errOut)
		assertNoHostPath(t, errOut, root)
	})
}

func TestSyncTooLargeDownload(t *testing.T) {
	old := maxDownload
	maxDownload = 1 << 10
	t.Cleanup(func() { maxDownload = old })
	root := newRoot(t)
	f := newReleases(t)
	tb := bytes.Repeat([]byte{1}, 2<<10)
	f.put("v2.0.0", tb)
	before := snapshot(t, root)
	code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(tb))...)
	assert.Equal(t, 1, code)
	assert.Equal(t, "osconsolesync: download: the tarball is larger than 1 KiB\n", errOut)
	assert.Equal(t, before, snapshot(t, root))
}

// installRelease is a root with release v2.0.0 installed from its server.
func installRelease(t *testing.T) (root string, f *fakeReleases) {
	t.Helper()
	root = newRoot(t)
	f = newReleases(t)
	tb := release(t)
	f.put("v2.0.0", tb)
	code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(tb))...)
	require.Equal(t, 0, code, errOut)
	return root, f
}

func TestCheckPasses(t *testing.T) {
	t.Run("release", func(t *testing.T) {
		root, f := installRelease(t)
		hits := f.hits.Load()
		code, out, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		require.Equal(t, 0, code, errOut)
		assert.Contains(t, out, "the release tarball matches")
		assert.Equal(t, hits+1, f.hits.Load())

		code, _, errOut = runTool(t, "-root", root, "-base-url", f.srv.URL, "-check", "-require-release")
		require.Equal(t, 0, code, errOut)
	})
	t.Run("placeholder offline", func(t *testing.T) {
		root := newRoot(t)
		f := newReleases(t)
		code, out, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		require.Equal(t, 0, code, errOut)
		assert.Contains(t, out, "version none is not a release")
		assert.Zero(t, f.hits.Load())
	})
}

func TestCheckDetectsEditedSite(t *testing.T) {
	t.Run("edited file", func(t *testing.T) {
		root, f := installRelease(t)
		require.NoError(t, os.WriteFile(filepath.Join(siteDir(root), "index.html"), []byte("edited"), 0o644))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: site/ does not match console.lock\n", errOut)
	})
	t.Run("added dot file", func(t *testing.T) {
		root, f := installRelease(t)
		require.NoError(t, os.WriteFile(filepath.Join(siteDir(root), ".gitkeep"), nil, 0o644))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: site/ holds a dot path\n", errOut)
	})
	t.Run("symlink in site", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		root, f := installRelease(t)
		require.NoError(t, os.Symlink("index.html", filepath.Join(siteDir(root), "zzsecret")))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: site/ holds an entry that is neither a regular file nor a directory\n", errOut)
	})
	t.Run("name the tree hash refuses", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip(`"\" separates paths on Windows`)
		}
		root, f := installRelease(t)
		require.NoError(t, os.WriteFile(filepath.Join(siteDir(root), `zz\secret`), nil, 0o644))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: site/ holds a name the tree hash refuses\n", errOut)
	})
	t.Run("missing site", func(t *testing.T) {
		root, f := installRelease(t)
		require.NoError(t, os.RemoveAll(siteDir(root)))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: check: the site directory (internal/console/site under -root) cannot be read")
		assertNoHostPath(t, errOut, root)
	})
	t.Run("tarball changed upstream", func(t *testing.T) {
		root, f := installRelease(t)
		f.put("v2.0.0", makeTarball(t, file("site/index.html", "other")))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: download: the tarball does not match the lock's sha256\n", errOut)
	})
	t.Run("lock tree is not the release's", func(t *testing.T) {
		// site/ and the lock agree, and the sha256 is the tarball's, but the
		// tarball unpacks to another tree.
		root := newRoot(t)
		f := newReleases(t)
		tb := release(t)
		f.put("v2.0.0", tb)
		l := readLock(t, root)
		l.Version, l.URL, l.SHA256 = "v2.0.0", f.url("v2.0.0"), shaOf(tb)
		require.NoError(t, os.WriteFile(lockPath(root), l.Format(), 0o644))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: the release's tree does not match console.lock\n", errOut)
	})
	t.Run("lock url is not the release's", func(t *testing.T) {
		root, f := installRelease(t)
		l := readLock(t, root)
		l.URL = f.srv.URL + "/elsewhere.tar.gz"
		require.NoError(t, os.WriteFile(lockPath(root), l.Format(), 0o644))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: the lock's url is not the release URL of its version\n", errOut)
	})
	t.Run("lock sha256 unset", func(t *testing.T) {
		root, f := installRelease(t)
		l := readLock(t, root)
		l.SHA256 = "-"
		require.NoError(t, os.WriteFile(lockPath(root), l.Format(), 0o644))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: the lock's sha256 is not set\n", errOut)
	})
	t.Run("lock version unknown", func(t *testing.T) {
		root, f := installRelease(t)
		l := readLock(t, root)
		l.Version = "latest"
		require.NoError(t, os.WriteFile(lockPath(root), l.Format(), 0o644))
		code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: the lock's version is not a release version\n", errOut)
	})
	t.Run("lock unparsable", func(t *testing.T) {
		root := newRoot(t)
		require.NoError(t, os.WriteFile(lockPath(root), []byte("version none\n"), 0o644))
		code, _, errOut := runTool(t, "-root", root, "-check")
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: check: the lock file is not valid: want 4 lines, got 1\n", errOut)
	})
}

func TestCheckRequireRelease(t *testing.T) {
	for _, v := range []string{"none", "dev"} {
		t.Run(v, func(t *testing.T) {
			root := newRoot(t)
			l := readLock(t, root)
			l.Version = v
			require.NoError(t, os.WriteFile(lockPath(root), l.Format(), 0o644))
			f := newReleases(t)
			code, _, errOut := runTool(t, "-root", root, "-base-url", f.srv.URL, "-check", "-require-release")
			assert.Equal(t, 1, code)
			assert.Equal(t, "osconsolesync: check: the lock is not a release (version "+v+")\n", errOut)
			assert.Zero(t, f.hits.Load())

			code, _, errOut = runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
			assert.Equal(t, 0, code, errOut)
		})
	}
}

// TestCheckRequireReleaseRefusesPrerelease: -require-release refuses a
// lock that pins a prerelease, before any download; a plain -check of the
// same lock checks it against its tarball.
func TestCheckRequireReleaseRefusesPrerelease(t *testing.T) {
	root := newRoot(t)
	f := newReleases(t)
	tb := release(t)
	f.put("v2.1.0-rc.1", tb)
	code, _, errOut := runTool(t, syncArgs(f, root, "v2.1.0-rc.1", shaOf(tb))...)
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, "v2.1.0-rc.1", readLock(t, root).Version)

	hits := f.hits.Load()
	code, _, errOut = runTool(t, "-root", root, "-base-url", f.srv.URL, "-check", "-require-release")
	assert.Equal(t, 1, code)
	assert.Equal(t, "osconsolesync: check: the lock pins a prerelease, not a release\n", errOut)
	assert.Equal(t, hits, f.hits.Load(), "no download")

	code, _, errOut = runTool(t, "-root", root, "-base-url", f.srv.URL, "-check")
	assert.Equal(t, 0, code, errOut)

	for v, final := range map[string]bool{
		"v2.0.0": true, "v10.20.30": true, "v2.1.0-rc.1": false, "v2.1.0-1": false,
		"v2.1": false, "v02.0.0": false, "2.0.0": false, "v2.0.0-": false,
	} {
		assert.Equal(t, final, finalRE.MatchString(v), v)
		if final {
			assert.True(t, versionRE.MatchString(v), "a release is a version: %s", v)
		}
	}
}

// newConsoleDir is a console checkout with site/ built, Vite's dot paths
// and the placeholder .gitkeep included.
func newConsoleDir(t *testing.T) string {
	t.Helper()
	d := t.TempDir()
	for name, body := range map[string]string{
		"site/index.html":          "<!doctype html><script src=assets/dev.js></script>\n",
		"site/assets/dev.js":       "console.info('dev')\n",
		"site/.gitkeep":            "",
		"site/.vite/manifest.json": "{}",
		"site/assets/.hidden":      "x",
		"package.json":             "{}",
	} {
		p := filepath.Join(d, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, []byte(body), 0o600))
	}
	return d
}

func TestFromDir(t *testing.T) {
	root, _ := installRelease(t)
	d := newConsoleDir(t)
	code, out, errOut := runTool(t, "-root", root, "-from-dir", d)
	require.Equal(t, 0, code, errOut)
	assert.Contains(t, out, "version dev")

	l := readLock(t, root)
	assert.Equal(t, "dev", l.Version)
	assert.Equal(t, "-", l.URL)
	assert.Equal(t, "-", l.SHA256)
	tree, err := console.TreeHash(os.DirFS(siteDir(root)))
	require.NoError(t, err)
	assert.Equal(t, tree, l.Tree)

	// The dot paths stayed behind, the release's files are gone.
	got := snapshot(t, root)
	assert.Equal(t, map[string]string{
		"./":                 "",
		"console.lock":       string(l.Format()),
		"site/":              "",
		"site/index.html":    "<!doctype html><script src=assets/dev.js></script>\n",
		"site/assets/":       "",
		"site/assets/dev.js": "console.info('dev')\n",
	}, got)

	// The tree is the one the tarball of the same site gives.
	f := newReleases(t)
	tb := makeTarball(t, dir("site/"), dir("site/assets/"),
		file("site/assets/dev.js", "console.info('dev')\n"),
		file("site/index.html", "<!doctype html><script src=assets/dev.js></script>\n"))
	f.put("v2.0.1", tb)
	root2 := newRoot(t)
	code, _, errOut = runTool(t, syncArgs(f, root2, "v2.0.1", shaOf(tb))...)
	require.Equal(t, 0, code, errOut)
	assert.Equal(t, l.Tree, readLock(t, root2).Tree)

	// check passes on a dev lock.
	code, _, errOut = runTool(t, "-root", root, "-check")
	assert.Equal(t, 0, code, errOut)
}

func TestFromDirRefuses(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip("symlinks need privileges on Windows")
		}
		root := newRoot(t)
		d := newConsoleDir(t)
		require.NoError(t, os.Symlink("/etc/passwd", filepath.Join(d, "site", "zzsecret")))
		before := snapshot(t, root)
		code, _, errOut := runTool(t, "-root", root, "-from-dir", d)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: -from-dir: its site directory holds a symlink or a special file\n", errOut)
		assert.Equal(t, before, snapshot(t, root))
	})
	t.Run("no index", func(t *testing.T) {
		root := newRoot(t)
		d := newConsoleDir(t)
		require.NoError(t, os.Remove(filepath.Join(d, "site", "index.html")))
		code, _, errOut := runTool(t, "-root", root, "-from-dir", d)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: -from-dir: its site directory holds no index.html\n", errOut)
	})
	t.Run("site is a file", func(t *testing.T) {
		root := newRoot(t)
		d := t.TempDir()
		require.NoError(t, os.WriteFile(filepath.Join(d, "site"), nil, 0o644))
		code, _, errOut := runTool(t, "-root", root, "-from-dir", d)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: -from-dir: its site directory is not a directory\n", errOut)
	})
	t.Run("backslash name", func(t *testing.T) {
		if runtime.GOOS == "windows" {
			t.Skip(`"\" separates paths on Windows`)
		}
		root := newRoot(t)
		d := newConsoleDir(t)
		require.NoError(t, os.WriteFile(filepath.Join(d, "site", `zz\secret`), nil, 0o644))
		code, _, errOut := runTool(t, "-root", root, "-from-dir", d)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: -from-dir: a name holds a NUL")
		assert.NotContains(t, errOut, "zzsecret")
	})
	t.Run("case", func(t *testing.T) {
		d := newConsoleDir(t)
		// Only where the file system keeps both spellings.
		require.NoError(t, os.WriteFile(filepath.Join(d, "site", "zzSecret.js"), []byte("a"), 0o644))
		if err := os.WriteFile(filepath.Join(d, "site", "zzsecret.js"), []byte("b"), 0o644); err != nil {
			t.Skip("the file system is case-insensitive")
		}
		if b, _ := os.ReadFile(filepath.Join(d, "site", "zzSecret.js")); string(b) != "a" {
			t.Skip("the file system is case-insensitive")
		}
		root := newRoot(t)
		before := snapshot(t, root)
		code, _, errOut := runTool(t, "-root", root, "-from-dir", d)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: -from-dir: two names differ only in case\n", errOut)
		assert.Equal(t, before, snapshot(t, root))
	})
	t.Run("limits", func(t *testing.T) {
		old := maxEntries
		maxEntries = 3
		t.Cleanup(func() { maxEntries = old })
		root := newRoot(t)
		d := newConsoleDir(t)
		require.NoError(t, os.WriteFile(filepath.Join(d, "site", "b.txt"), nil, 0o644))
		code, _, errOut := runTool(t, "-root", root, "-from-dir", d)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: -from-dir: its site directory holds more than 3 entries\n", errOut)

		maxEntries = old
		oldU := maxUnpacked
		maxUnpacked = 10
		t.Cleanup(func() { maxUnpacked = oldU })
		code, _, errOut = runTool(t, "-root", root, "-from-dir", d)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osconsolesync: -from-dir: its site directory holds more than 10 B\n", errOut)
	})
}

func TestSyncReplacesAtomically(t *testing.T) {
	t.Run("failing extract", func(t *testing.T) {
		// The listing is valid, but a name longer than the file system takes
		// fails the extract half-way: the previous site/ and lock stay.
		root, f := installRelease(t)
		before := snapshot(t, root)
		tb := makeTarball(t,
			dir("site/"),
			file("site/index.html", "new"),
			file("site/"+strings.Repeat("z", 300), "x"),
		)
		f.put("v2.0.1", tb)
		code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.1", shaOf(tb))...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: install: the site directory (internal/console/site under -root) cannot be written")
		assert.NotContains(t, errOut, "zzz")
		assert.Equal(t, before, snapshot(t, root))
	})
	t.Run("failing lock write", func(t *testing.T) {
		// The lock cannot be replaced after site/ was swapped in: site/ is
		// swapped back.
		if runtime.GOOS == "windows" {
			t.Skip("rename semantics differ on Windows")
		}
		root, f := installRelease(t)
		require.NoError(t, os.Remove(lockPath(root)))
		require.NoError(t, os.MkdirAll(filepath.Join(lockPath(root), "x"), 0o755))
		before := snapshot(t, root)
		tb := makeTarball(t, dir("site/"), file("site/index.html", "new"))
		f.put("v2.0.1", tb)
		code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.1", shaOf(tb))...)
		assert.Equal(t, 1, code)
		assert.Contains(t, errOut, "osconsolesync: install: the lock file (internal/console/console.lock under -root) cannot be written")
		assert.Equal(t, before, snapshot(t, root))
	})
	t.Run("no previous site", func(t *testing.T) {
		root := newRoot(t)
		require.NoError(t, os.RemoveAll(siteDir(root)))
		f := newReleases(t)
		tb := release(t)
		f.put("v2.0.0", tb)
		code, _, errOut := runTool(t, syncArgs(f, root, "v2.0.0", shaOf(tb))...)
		require.Equal(t, 0, code, errOut)
		assert.Equal(t, "v2.0.0", readLock(t, root).Version)
	})
}

func TestUsage(t *testing.T) {
	sha := shaOf(nil)
	cases := []struct {
		args []string
		msg  string
	}{
		{nil, "choose one of -version with -sha256, -check or -from-dir"},
		{[]string{"-check", "-from-dir", "x"}, "choose one of -version with -sha256, -check or -from-dir"},
		{[]string{"-version", "v2.0.0"}, "-sha256: required with -version"},
		{[]string{"-sha256", sha}, "-version: required with -sha256"},
		{[]string{"-version", "2.0.0", "-sha256", sha}, "-version: want vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-PRERELEASE"},
		{[]string{"-version", "v2.0.0/../x", "-sha256", sha}, "-version: want vMAJOR.MINOR.PATCH or vMAJOR.MINOR.PATCH-PRERELEASE"},
		{[]string{"-version", "v2.0.0", "-sha256", "abc"}, "-sha256: want 64 hex digits"},
		{[]string{"-from-dir", "x", "-require-release"}, "-require-release: only with -check"},
		{[]string{"-check", "extra"}, "unexpected argument"},
		{[]string{"-check", "-base-url", "ftp://x"}, "-base-url: want an http or https URL"},
		{[]string{"-check", "-base-url", "http://"}, "-base-url: want an http or https URL"},
		{[]string{"-check", "-root", ""}, "-root: required"},
	}
	for _, tc := range cases {
		t.Run(strings.Join(tc.args, " "), func(t *testing.T) {
			code, out, errOut := runTool(t, tc.args...)
			assert.Equal(t, 2, code)
			assert.Empty(t, out)
			assert.Contains(t, errOut, "osconsolesync: usage: "+tc.msg)
		})
	}
	code, _, errOut := runTool(t, "-nope")
	assert.Equal(t, 2, code)
	assert.Contains(t, errOut, "usage: osconsolesync")
	code, _, errOut = runTool(t, "-h")
	assert.Equal(t, 0, code)
	assert.Contains(t, errOut, "usage: osconsolesync")
	assert.NotContains(t, errOut, "base-url", "the test flag stays hidden")
}

func TestNetClass(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{context.DeadlineExceeded, "the request timed out"},
		{&url.Error{Op: "Get", URL: "x", Err: timeoutErr{}}, "the request timed out"},
		{context.Canceled, "the request was interrupted"},
		{&net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}, "the connection was refused"},
		{&net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}, "the connection was reset"},
		{&net.DNSError{Name: "zzsecret.example", Err: "no such host"}, "the host name did not resolve"},
		{&url.Error{Op: "Get", URL: "x", Err: errInsecureRedirect}, "a redirect left HTTPS"},
		{errTooManyRedirects, "too many redirects"},
		{io.ErrUnexpectedEOF, "the connection closed early"},
		{errors.New("zzsecret"), "the request failed"},
	}
	for _, tc := range cases {
		assert.Equal(t, tc.want, netClass(tc.err), "%v", tc.err)
	}
}

type timeoutErr struct{}

func (timeoutErr) Error() string { return "timeout" }
func (timeoutErr) Timeout() bool { return true }

func TestCheckRedirect(t *testing.T) {
	mk := func(s string) *http.Request {
		u, err := url.Parse(s)
		require.NoError(t, err)
		return &http.Request{URL: u}
	}
	assert.NoError(t, checkRedirect(mk("https://b.example/x"), []*http.Request{mk("https://a.example/x")}))
	assert.NoError(t, checkRedirect(mk("http://b.example/x"), []*http.Request{mk("http://a.example/x")}))
	assert.ErrorIs(t, checkRedirect(mk("http://b.example/x"), []*http.Request{mk("https://a.example/x")}), errInsecureRedirect)
	via := make([]*http.Request, 10)
	for i := range via {
		via[i] = mk("https://a.example/x")
	}
	assert.ErrorIs(t, checkRedirect(mk("https://b.example/x"), via), errTooManyRedirects)
}

func TestRollbackError(t *testing.T) {
	base := errors.New("osconsolesync: install: the lock file (internal/console/console.lock under -root) cannot be written")
	assert.Same(t, base, rollbackError(base, true, true, ".site-new-1-old"))
	assert.Equal(t, base.Error()+"; the rollback failed: site/ holds the new site with the previous lock, "+
		"and the previous site is left in internal/console/.site-new-1-old under -root",
		rollbackError(base, false, false, ".site-new-1-old").Error())
	err := rollbackError(base, false, true, ".site-new-1-old")
	assert.ErrorIs(t, err, base)
	assert.Equal(t, base.Error()+"; the rollback failed: site/ is missing, "+
		"and the previous site is left in internal/console/.site-new-1-old under -root", err.Error())
	assertNoHostPath(t, err.Error())
	assert.Equal(t, base.Error()+"; the rollback failed: site/ holds the new site with the previous lock",
		rollbackError(base, false, false, "").Error())
}
