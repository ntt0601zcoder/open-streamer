package console

import (
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
)

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func TestSiteMatchesLock(t *testing.T) {
	l, err := ReadLock()
	require.NoError(t, err)
	h, err := TreeHash(Site())
	require.NoError(t, err)
	require.Equal(t, l.Tree, h, "site/ differs from console.lock's tree")
}

// TestEmbeddedLock requires that the committed lock pins a console release,
// vMAJOR.MINOR.PATCH with no prerelease (the server embeds no rc), with its
// release tarball's URL and sha256. A placeholder or dev lock (make
// console-dev) fails it, as CI's console-embed job does: neither may be
// committed.
func TestEmbeddedLock(t *testing.T) {
	l, err := ReadLock()
	require.NoError(t, err)
	require.Regexp(t, `^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`, l.Version,
		"console.lock must pin a release (make console-sync), not a placeholder, dev or prerelease lock")
	require.Equal(t, "https://github.com/ntt0601zcoder/open-streamer-console/releases/download/"+
		l.Version+"/open-streamer-console-"+l.Version+"-site.tar.gz", l.URL, "a release lock names its tarball")
	require.Regexp(t, `^[0-9a-f]{64}$`, l.SHA256, "a release lock pins its tarball")
}

func TestTreeHashMatchesSha256sum(t *testing.T) {
	files := map[string]string{"a.txt": "one\n", "a/b": "two", "b": ""}
	m := fstest.MapFS{}
	for p, c := range files {
		m[p] = &fstest.MapFile{Data: []byte(c)}
	}
	// sha256sum's output inside the directory, sorted bytewise: "a.txt" < "a/b" < "b".
	want := hexSum([]byte(
		hexSum([]byte(files["a.txt"])) + "  a.txt\n" +
			hexSum([]byte(files["a/b"])) + "  a/b\n" +
			hexSum([]byte(files["b"])) + "  b\n"))
	got, err := TreeHash(m)
	require.NoError(t, err)
	require.Equal(t, want, got)

	// An empty tree is the hash of no lines.
	got, err = TreeHash(fstest.MapFS{})
	require.NoError(t, err)
	require.Equal(t, hexSum(nil), got)

	// Directories are walked, not hashed: an empty one changes nothing.
	m["empty"] = &fstest.MapFile{Mode: fs.ModeDir}
	got, err = TreeHash(m)
	require.NoError(t, err)
	require.Equal(t, want, got)
}

func TestTreeHashRefusesSymlink(t *testing.T) {
	m := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("x")},
		"link":       &fstest.MapFile{Data: []byte("index.html"), Mode: fs.ModeSymlink},
	}
	_, err := TreeHash(m)
	require.Error(t, err)

	m = fstest.MapFS{"dev": &fstest.MapFile{Mode: fs.ModeDevice}}
	_, err = TreeHash(m)
	require.Error(t, err)

	if runtime.GOOS == "windows" {
		return
	}
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "index.html"), []byte("x"), 0o600))
	require.NoError(t, os.Symlink("index.html", filepath.Join(dir, "link")))
	_, err = TreeHash(os.DirFS(dir))
	require.Error(t, err)
	require.NotContains(t, err.Error(), dir, "no host path in the error")
}

func TestTreeHashRefusesUnescapedNames(t *testing.T) {
	for _, name := range []string{"a\nb", "a\rb", `a\b`} {
		_, err := TreeHash(fstest.MapFS{name: &fstest.MapFile{Data: []byte("x")}})
		require.Error(t, err, "%q", name)
	}
}

func TestTreeHashUnreadable(t *testing.T) {
	_, err := TreeHash(errFS{})
	require.Error(t, err)
	_, err = TreeHash(openErrFS{fstest.MapFS{"a": &fstest.MapFile{Data: []byte("x")}}})
	require.Error(t, err)
}

// errFS fails every Open, so the walk itself fails.
type errFS struct{}

func (errFS) Open(string) (fs.File, error) { return nil, fs.ErrPermission }

// openErrFS lists its files but refuses to open any regular one.
type openErrFS struct{ fstest.MapFS }

func (f openErrFS) Open(name string) (fs.File, error) {
	if name != "." {
		return nil, fs.ErrPermission
	}
	return f.MapFS.Open(name)
}

func (f openErrFS) ReadDir(name string) ([]fs.DirEntry, error) { return f.MapFS.ReadDir(name) }

func (openErrFS) ReadFile(string) ([]byte, error) { return nil, fs.ErrPermission }

func TestLockRoundTrip(t *testing.T) {
	tree := strings.Repeat("ab", 32)
	for _, l := range []Lock{
		{Version: "none", URL: "-", SHA256: "-", Tree: tree},
		{
			Version: "v2.0.0",
			URL:     "https://github.com/ntt0601zcoder/open-streamer-console/releases/download/v2.0.0/open-streamer-console-v2.0.0-site.tar.gz",
			SHA256:  strings.Repeat("0f", 32),
			Tree:    tree,
		},
	} {
		got, err := ParseLock(l.Format())
		require.NoError(t, err)
		require.Equal(t, l, got)
	}
	require.Equal(t, "version none\nurl -\nsha256 -\ntree "+tree+"\n",
		string(Lock{Version: "none", URL: "-", SHA256: "-", Tree: tree}.Format()))

	good := "version none\nurl -\nsha256 -\ntree " + tree + "\n"
	for name, bad := range map[string]string{
		"missing key":      "version none\nurl -\ntree " + tree + "\n",
		"extra key":        good + "extra x\n",
		"reordered":        "url -\nversion none\nsha256 -\ntree " + tree + "\n",
		"duplicate":        "version none\nversion none\nsha256 -\ntree " + tree + "\n",
		"empty":            "",
		"no final newline": strings.TrimSuffix(good, "\n"),
		"crlf":             strings.ReplaceAll(good, "\n", "\r\n"),
		"blank line":       "version none\n\nurl -\nsha256 -\ntree " + tree + "\n",
		"two spaces":       "version  none\nurl -\nsha256 -\ntree " + tree + "\n",
		"no value":         "version\nurl -\nsha256 -\ntree " + tree + "\n",
		"empty value":      "version \nurl -\nsha256 -\ntree " + tree + "\n",
		"value with space": "version a b\nurl -\nsha256 -\ntree " + tree + "\n",
		"tab":              "version\tnone\nurl -\nsha256 -\ntree " + tree + "\n",
		"short tree":       "version none\nurl -\nsha256 -\ntree abc\n",
		"upper tree":       "version none\nurl -\nsha256 -\ntree " + strings.ToUpper(tree) + "\n",
		"tree dash":        "version none\nurl -\nsha256 -\ntree -\n",
		"bad sha256":       "version none\nurl -\nsha256 xyz\ntree " + tree + "\n",
	} {
		_, err := ParseLock([]byte(bad))
		require.Error(t, err, name)
	}
}
