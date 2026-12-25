package main

import (
	"bytes"
	"context"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/docsite"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/docsite/apiref"
)

// --- Helpers ---

// runTool runs the command to its end.
func runTool(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var o, e bytes.Buffer
	code = run(context.Background(), args, &o, &e)
	return code, o.String(), e.String()
}

// tree is every file of fsys by name, and every directory as "name/".
func tree(t *testing.T, fsys fs.FS) map[string]string {
	t.Helper()
	m := map[string]string{}
	require.NoError(t, fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case name == ".":
			return nil
		case d.IsDir():
			m[name+"/"] = ""
			return nil
		}
		data, err := fs.ReadFile(fsys, name)
		m[name] = string(data)
		return err
	}))
	return m
}

// siteOf is what docsite.Build makes of the embedded sources, with the OpenAPI document beside
// the API reference: what osdocs build must write.
func siteOf(t *testing.T, mode docsite.Mode, version string) map[string]string {
	t.Helper()
	site, err := docsite.Build(docs.Source(), docsite.Options{
		Mode:    mode,
		Version: version,
		Extra:   map[string][]byte{"reference/openapi.json": api.OpenAPIDocument()},
	})
	require.NoError(t, err)
	return tree(t, site)
}

// write writes the file name under dir, with its directories.
func write(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(name))
	require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
	require.NoError(t, os.WriteFile(p, []byte(content), 0o644))
}

// readOnly makes dir refuse writes until the test ends. It skips the test where that cannot be
// done.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a non-root POSIX user, for whom 0555 refuses writes")
	}
	require.NoError(t, os.Chmod(dir, 0o555))
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
}

// hostPath matches an absolute path of the host in a message.
var hostPath = regexp.MustCompile(`(^|[\s"'(=:])/[^\s/]`)

// assertNoHostPath: msg holds no absolute path, and none of roots, the working directory, the
// temporary directory or the home directory.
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

// output is a command's stdout or stderr while it runs: safe to write and read at once.
type output struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (o *output) Write(p []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.Write(p)
}

func (o *output) String() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.buf.String()
}

// server is a running osdocs serve.
type server struct {
	base   string // "http://127.0.0.1:<port>"
	first  string // the line it printed once it listened
	stderr *output
	stop   func() int // ends it and returns its exit code
}

// servingRE is the one line serve prints (preflight C18).
var servingRE = regexp.MustCompile(`^osdocs: serving (http://127\.0\.0\.1:[0-9]+)/docs/\n$`)

// serve starts osdocs serve on a free loopback port and waits for its address line.
func serve(t *testing.T, args ...string) *server {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	stdout, stderr := &output{}, &output{}
	done := make(chan int, 1)
	go func() { done <- run(ctx, append([]string{"serve", "-listen", "127.0.0.1:0"}, args...), stdout, stderr) }()
	var once sync.Once
	stop := func() int {
		code := -1
		once.Do(func() {
			cancel()
			select {
			case code = <-done:
			case <-time.After(30 * time.Second):
				t.Error("osdocs serve did not end after its context was cancelled")
			}
		})
		return code
	}
	t.Cleanup(func() { stop() })

	deadline := time.Now().Add(30 * time.Second)
	for !strings.Contains(stdout.String(), "\n") {
		select {
		case code := <-done:
			done <- code
			require.FailNow(t, "osdocs serve ended before it listened", "exit %d: %s", code, stderr.String())
		case <-time.After(5 * time.Millisecond):
		}
		require.True(t, time.Now().Before(deadline), "osdocs serve printed no address")
	}
	first := stdout.String()
	m := servingRE.FindStringSubmatch(first)
	require.NotNil(t, m, "the address line: %q", first)
	return &server{base: m[1], first: first, stderr: stderr, stop: stop}
}

// noRedirect answers a redirect as it is.
var noRedirect = &http.Client{
	Timeout:       30 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// get requests path of the server.
func (s *server) get(t *testing.T, path string) (status int, header http.Header, body string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.base+path, nil)
	require.NoError(t, err)
	resp, err := noRedirect.Do(req)
	require.NoError(t, err)
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(resp.Body)
	require.NoError(t, err)
	return resp.StatusCode, resp.Header, string(data)
}

// page is a source page: its front matter between two --- lines, then its body.
func page(front, body string) string { return "---\n" + front + "\n---\n" + body }

// homePage is the home page of the test sources, with text in its body.
func homePage(text string) string {
	return page("title: Home page\ndescription: Where the site starts.\ntype: landing", "\n"+text+" See [X](how-to/x.md).\n")
}

// newSource writes a small docs directory: three pages of the site and, beside them, what the
// repository's docs directory also holds and the site never does.
func newSource(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	write(t, dir, "index.md", homePage("The first text."))
	write(t, dir, "how-to/_index.md", page("title: How-to guides\ndescription: One task each.\ntype: landing\nweight: 30", "\nGuides.\n"))
	write(t, dir, "how-to/x.md", page("title: Do X\ndescription: Does X.\ntype: how-to", "\n## Steps\n\nDo it.\n"))
	// Not Roots: a build that read them would fail, since none is a page of a section.
	write(t, dir, "superpowers/plan.md", page("title: A plan\ndescription: Not a page.\ntype: how-to", "\nA plan.\n"))
	write(t, dir, "bug-review/notes.md", "No front matter at all.\n")
	write(t, dir, "REBUILD_PLAN.md", "# The plan\n")
	return dir
}

// --- build ---

// TestBuildWrites: build writes exactly the tree docsite.Build makes of the embedded sources, in
// pages mode for the version dev unless told otherwise.
func TestBuildWrites(t *testing.T) {
	t.Run("the defaults: pages, dev", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "dist", "docs") // absent, and so is its parent
		code, stdout, stderr := runTool(t, "build", "-out", out)
		require.Equal(t, 0, code, stderr)
		assert.Empty(t, stderr)
		got := tree(t, os.DirFS(out))
		want := siteOf(t, docsite.ModePages, "dev")
		require.Equal(t, want, got)
		assert.Regexp(t, `^osdocs: built the pages site, version dev: [0-9]+ files\n$`, stdout)
		assertNoHostPath(t, stdout, out)

		// What makes it the published site of the development docs.
		index := got["index.html"]
		assert.Contains(t, index, `<meta http-equiv="Content-Security-Policy"`)
		assert.Contains(t, index, "unreleased development docs")
		assert.NotContains(t, got, "404.html")
		assert.Equal(t, string(api.OpenAPIDocument()), got["reference/openapi.json"])
		assert.Greater(t, len(got), 60)
	})

	t.Run("embedded, into an empty directory", func(t *testing.T) {
		out := t.TempDir()
		code, stdout, stderr := runTool(t, "build", "-mode", "embedded", "-out", out)
		require.Equal(t, 0, code, stderr)
		got := tree(t, os.DirFS(out))
		require.Equal(t, siteOf(t, docsite.ModeEmbedded, ""), got)
		assert.Contains(t, got, "404.html")
		assert.NotContains(t, got["index.html"], `http-equiv="Content-Security-Policy"`)
		assert.Regexp(t, `^osdocs: built the embedded site: [0-9]+ files\n$`, stdout)
	})

	t.Run("explicit pages and dev", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "site")
		code, _, stderr := runTool(t, "build", "-mode", "pages", "-version", "dev", "-out", out)
		require.Equal(t, 0, code, stderr)
		require.Equal(t, siteOf(t, docsite.ModePages, "dev"), tree(t, os.DirFS(out)))
	})

	t.Run("another label", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "site")
		code, stdout, stderr := runTool(t, "build", "-version", "next-2.x", "-out", out)
		require.Equal(t, 0, code, stderr)
		assert.Regexp(t, `^osdocs: built the pages site, version next-2\.x: [0-9]+ files\n$`, stdout)
		got := tree(t, os.DirFS(out))
		require.Equal(t, siteOf(t, docsite.ModePages, "next-2.x"), got)
		// No release page is named after it, so its pages are development docs.
		assert.Contains(t, got["index.html"], "unreleased development docs")
	})

	t.Run("a release with no release page writes nothing", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "site")
		code, stdout, stderr := runTool(t, "build", "-version", "v99.0.0", "-out", out)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, "osdocs: build: docsite: releases/v99.0.0.md:1: the version v99.0.0 has no release page\n", stderr)
		assert.NoDirExists(t, out)
	})
}

// TestBuildRefusesNonEmptyOut: -out must be absent or empty, and a refused build changes nothing.
func TestBuildRefusesNonEmptyOut(t *testing.T) {
	t.Run("a directory with a file", func(t *testing.T) {
		out := t.TempDir()
		write(t, out, "keep.txt", "mine\n")
		before := tree(t, os.DirFS(out))
		code, stdout, stderr := runTool(t, "build", "-out", out)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, "osdocs: build: -out is not empty: name a directory that is absent or empty\n", stderr)
		assert.Equal(t, before, tree(t, os.DirFS(out)))
	})

	t.Run("a directory with an empty directory", func(t *testing.T) {
		out := t.TempDir()
		require.NoError(t, os.Mkdir(filepath.Join(out, "old"), 0o755))
		code, _, stderr := runTool(t, "build", "-out", out)
		assert.Equal(t, 1, code)
		assert.Contains(t, stderr, "osdocs: build: -out is not empty")
		assert.Equal(t, map[string]string{"old/": ""}, tree(t, os.DirFS(out)))
	})

	t.Run("a file", func(t *testing.T) {
		out := filepath.Join(t.TempDir(), "site")
		require.NoError(t, os.WriteFile(out, []byte("mine\n"), 0o644))
		code, _, stderr := runTool(t, "build", "-out", out)
		assert.Equal(t, 1, code)
		assert.Contains(t, stderr, "osdocs: build: -out cannot be read")
		assertNoHostPath(t, stderr, out)
		data, err := os.ReadFile(out)
		require.NoError(t, err)
		assert.Equal(t, "mine\n", string(data))
	})
}

// --- gen ---

// TestGenWrites: gen writes exactly apiref.Markdown of the API's document to
// docs/reference/api.md under -root (preflight C17: that the committed page is that output is
// TestAPIReferenceUpToDate's to say, in package docs).
func TestGenWrites(t *testing.T) {
	want, err := apiref.Markdown(api.OpenAPIDocument())
	require.NoError(t, err)
	require.NotEmpty(t, want)

	t.Run("under -root", func(t *testing.T) {
		root := t.TempDir()
		write(t, root, "docs/reference/api.md", "an older page\n")
		write(t, root, "docs/reference/config.md", "another page\n")
		code, stdout, stderr := runTool(t, "gen", "-root", root)
		require.Equal(t, 0, code, stderr)
		assert.Empty(t, stderr)
		assert.Equal(t, "osdocs: wrote docs/reference/api.md\n", stdout)
		assert.Equal(t, map[string]string{
			"docs/":                    "",
			"docs/reference/":          "",
			"docs/reference/api.md":    string(want),
			"docs/reference/config.md": "another page\n",
		}, tree(t, os.DirFS(root)))
	})

	t.Run("the default root is the working directory", func(t *testing.T) {
		root := t.TempDir()
		require.NoError(t, os.MkdirAll(filepath.Join(root, "docs", "reference"), 0o755))
		t.Chdir(root)
		code, _, stderr := runTool(t, "gen")
		require.Equal(t, 0, code, stderr)
		got, err := os.ReadFile(filepath.Join(root, "docs", "reference", "api.md"))
		require.NoError(t, err)
		assert.Equal(t, string(want), string(got))
	})

	t.Run("a root that is no repository", func(t *testing.T) {
		root := t.TempDir()
		code, stdout, stderr := runTool(t, "gen", "-root", root)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, "osdocs: gen: docs/reference/api.md under -root cannot be written (no such file or directory)\n", stderr)
		assert.Empty(t, tree(t, os.DirFS(root)))
	})
}

// --- versions ---

// hrefRE finds the links of a page.
var hrefRE = regexp.MustCompile(`href="([^"]*)"`)

// hrefs are the link targets of an HTML page, in order.
func hrefs(page string) []string {
	found := hrefRE.FindAllStringSubmatch(page, -1)
	out := make([]string, 0, len(found))
	for _, m := range found {
		out = append(out, m[1])
	}
	return out
}

// pagesTree makes a published tree: each of dirs with an index.html, plus what a version list
// must leave out.
func pagesTree(t *testing.T, dirs ...string) string {
	t.Helper()
	root := t.TempDir()
	for _, d := range dirs {
		write(t, root, d+"/index.html", "<!doctype html><title>"+d+"</title>\n")
	}
	write(t, root, "assets/index.html", "not a version\n")
	write(t, root, "v2.1/index.html", "not a release tag\n")
	write(t, root, "CNAME", "not a directory\n")
	return root
}

// TestVersionsPage: the root's index.html lists the release directories, newest first, then dev,
// with the latest release first when there is one, and .nojekyll is written. The page is the "All
// versions" that every published version links, so it never forwards to another page.
func TestVersionsPage(t *testing.T) {
	// stays: index is a page a reader stays on, whose only http-equiv is its policy.
	stays := func(t *testing.T, index string) {
		t.Helper()
		assert.NotContains(t, strings.ToLower(index), "refresh")
		assert.Equal(t, 1, strings.Count(index, "http-equiv"))
		assert.Contains(t, index, "<title>All versions: Open Streamer documentation</title>")
		assert.Contains(t, index, "<h2>All versions</h2>")
	}

	t.Run("with latest", func(t *testing.T) {
		root := pagesTree(t, "v2.0.0", "v2.1.0-rc.1", "v2.1.0", "dev", "latest")
		before := tree(t, os.DirFS(root))
		code, stdout, stderr := runTool(t, "versions", "-root", root)
		require.Equal(t, 0, code, stderr)
		assert.Empty(t, stderr)
		assert.Equal(t, "osdocs: wrote index.html, 404.html and .nojekyll: 3 releases and dev\n", stdout)

		after := tree(t, os.DirFS(root))
		index := after["index.html"]
		assert.Equal(t, []string{"latest/", "v2.1.0/", "v2.1.0-rc.1/", "v2.0.0/", "dev/"}, hrefs(index))
		stays(t, index)
		assert.Contains(t, index, `<a href="latest/">The latest release</a>`)
		assert.Contains(t, index, `<meta http-equiv="Content-Security-Policy" content="`+strings.ReplaceAll(docsite.MetaCSP, "'", "&#39;")+`">`)
		assert.True(t, strings.HasPrefix(index, "<!doctype html>\n"))
		// The page runs and loads nothing.
		for _, s := range []string{"<script", "<link", "<img", "style=", "<style"} {
			assert.NotContains(t, index, s)
		}

		nojekyll, ok := after[".nojekyll"]
		assert.True(t, ok)
		assert.Empty(t, nojekyll)

		// Nothing else changed.
		for _, name := range []string{"index.html", "404.html", ".nojekyll"} {
			delete(after, name)
		}
		assert.Equal(t, before, after)
	})

	t.Run("without latest", func(t *testing.T) {
		root := pagesTree(t, "v2.1.0-rc.1", "dev")
		code, stdout, stderr := runTool(t, "versions", "-root", root)
		require.Equal(t, 0, code, stderr)
		assert.Equal(t, "osdocs: wrote index.html, 404.html and .nojekyll: 1 release and dev\n", stdout)
		index := tree(t, os.DirFS(root))["index.html"]
		assert.Equal(t, []string{"v2.1.0-rc.1/", "dev/"}, hrefs(index))
		stays(t, index)
		assert.NotContains(t, index, "The latest release")
	})

	t.Run("dev alone, then run again", func(t *testing.T) {
		root := pagesTree(t, "dev")
		for range 2 { // the second run finds the files of the first
			code, stdout, stderr := runTool(t, "versions", "-root", root)
			require.Equal(t, 0, code, stderr)
			assert.Equal(t, "osdocs: wrote index.html, 404.html and .nojekyll: 0 releases and dev\n", stdout)
			index := tree(t, os.DirFS(root))["index.html"]
			assert.Equal(t, []string{"dev/"}, hrefs(index))
			stays(t, index)
		}
	})

	t.Run("releases without dev", func(t *testing.T) {
		root := pagesTree(t, "v2.0.0", "latest")
		code, stdout, stderr := runTool(t, "versions", "-root", root)
		require.Equal(t, 0, code, stderr)
		assert.Equal(t, "osdocs: wrote index.html, 404.html and .nojekyll: 1 release\n", stdout)
		index := tree(t, os.DirFS(root))["index.html"]
		assert.Equal(t, []string{"latest/", "v2.0.0/"}, hrefs(index))
		stays(t, index)
	})

	t.Run("refused", func(t *testing.T) {
		empty := pagesTree(t)
		code, stdout, stderr := runTool(t, "versions", "-root", empty)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, "osdocs: versions: -root holds no version: no directory named dev or after a release tag\n", stderr)
		assert.NotContains(t, tree(t, os.DirFS(empty)), "index.html")

		// A version's directory that is no built site would be a dead link.
		for _, name := range []string{"v2.0.0", "dev", "latest"} {
			root := pagesTree(t, "v2.1.0", "dev")
			require.NoError(t, os.RemoveAll(filepath.Join(root, name)))
			require.NoError(t, os.Mkdir(filepath.Join(root, name), 0o755))
			code, _, stderr := runTool(t, "versions", "-root", root)
			assert.Equal(t, 1, code, name)
			assert.Equal(t, "osdocs: versions: "+name+" under -root holds no index.html\n", stderr)
			assert.NotContains(t, tree(t, os.DirFS(root)), "index.html")
		}
	})
}

// TestVersions404: the root's 404.html, which GitHub Pages answers at any depth, links from the
// path of -pages-url: to latest/ when there is one, or else to dev/.
func TestVersions404(t *testing.T) {
	for _, c := range []struct {
		name string
		dirs []string
		args []string
		want []string
	}{
		{"latest", []string{"v2.0.0", "dev", "latest"}, nil, []string{"/open-streamer/latest/", "/open-streamer/"}},
		{"dev", []string{"v2.1.0-rc.1", "dev"}, nil, []string{"/open-streamer/dev/", "/open-streamer/"}},
		{"neither", []string{"v2.1.0-rc.1"}, nil, []string{"/open-streamer/"}},
		{"another address", []string{"dev", "latest"}, []string{"-pages-url", "https://docs.example.net/os/v2"}, []string{"/os/v2/latest/", "/os/v2/"}},
		{"a site at its host's root", []string{"dev"}, []string{"-pages-url", "https://docs.example.net"}, []string{"/dev/", "/"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := pagesTree(t, c.dirs...)
			code, _, stderr := runTool(t, append([]string{"versions", "-root", root}, c.args...)...)
			require.Equal(t, 0, code, stderr)
			notFound := tree(t, os.DirFS(root))["404.html"]
			assert.Equal(t, c.want, hrefs(notFound))
			assert.Contains(t, notFound, "Page not found")
			assert.NotContains(t, notFound, "refresh")
			for _, s := range []string{"<script", "<link", "<img", "style=", "<style"} {
				assert.NotContains(t, notFound, s)
			}
		})
	}

	// The default address is the published site's.
	assert.Equal(t, "https://ntt0601zcoder.github.io/open-streamer/", docsite.DefaultPagesURL)

	for _, bad := range []string{
		"", "http://docs.example.net/os/", "docs.example.net/os", "/os/", "https:///os/", "https://docs.example.net/os/?a=b",
		"https://docs.example.net/os/#top", "https://user@docs.example.net/os/", "https://docs.example.net/o s/", "https://docs.example.net/%zz/",
	} {
		root := pagesTree(t, "dev")
		code, stdout, stderr := runTool(t, "versions", "-root", root, "-pages-url", bad)
		assert.Equal(t, 2, code, bad)
		assert.Empty(t, stdout)
		assert.Equal(t, "osdocs: usage: versions: -pages-url: want an https address of a host and a plain path, with no user, query or fragment\n", stderr, bad)
		assert.NotContains(t, tree(t, os.DirFS(root)), "404.html")
	}
}

// --- serve ---

// TestServeRebuilds: serve -src builds the sources again for every request, so an edit shows on
// the next one, a broken page is reported and a mended one served again. It reads only the site's
// own entries of the directory.
func TestServeRebuilds(t *testing.T) {
	src := newSource(t)
	s := serve(t, "-src", src)

	status, header, body := s.get(t, "/docs/")
	require.Equal(t, http.StatusOK, status, s.stderr.String())
	assert.Equal(t, docsite.CSP, header.Get("Content-Security-Policy"))
	assert.Contains(t, body, "The first text.")
	// The embedded site: it names no version.
	assert.Contains(t, body, "This server")

	// An edit shows on the next request.
	write(t, src, "index.md", homePage("The second text."))
	status, _, body = s.get(t, "/docs/")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "The second text.")
	assert.NotContains(t, body, "The first text.")

	// So does a new page.
	status, _, _ = s.get(t, "/docs/how-to/y/")
	assert.Equal(t, http.StatusNotFound, status)
	write(t, src, "how-to/y.md", page("title: Do Y\ndescription: Does Y.\ntype: how-to", "\nDo it too.\n"))
	status, _, body = s.get(t, "/docs/how-to/y/")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "Do it too.")

	// What is no entry of the site is never built: not a page, and no failure of the build.
	for _, path := range []string{"/docs/superpowers/plan/", "/docs/superpowers/plan.md", "/docs/REBUILD_PLAN.md", "/docs/bug-review/notes/"} {
		status, _, _ = s.get(t, path)
		assert.Equal(t, http.StatusNotFound, status, path)
	}
	status, _, _ = s.get(t, "/docs/how-to/x/")
	assert.Equal(t, http.StatusOK, status)
	assert.Empty(t, s.stderr.String())

	// A page that breaks the build: the answer is the handler's, and the reason is on stderr.
	write(t, src, "how-to/x.md", page("title: Do X\ndescription: Does X.\ntype: tutorial", "\nDo it.\n"))
	status, _, body = s.get(t, "/docs/")
	assert.Equal(t, http.StatusServiceUnavailable, status)
	assert.Equal(t, "the documentation could not be built\n", body)
	errOut := s.stderr.String()
	assert.Regexp(t, `^osdocs: serve: docsite: how-to/x\.md:[0-9]+: `, errOut)
	assert.Equal(t, 1, strings.Count(errOut, "\n"), "one line for one failed build")
	assertNoHostPath(t, errOut, src)

	// Mended: the next request builds again.
	write(t, src, "how-to/x.md", page("title: Do X\ndescription: Does X.\ntype: how-to", "\nDone.\n"))
	status, _, body = s.get(t, "/docs/how-to/x/")
	assert.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "Done.")

	// The handler's routes: the redirect to the root, and nothing outside it.
	status, header, _ = s.get(t, "/docs")
	assert.Equal(t, http.StatusMovedPermanently, status)
	assert.Equal(t, "/docs/", header.Get("Location"))
	status, _, _ = s.get(t, "/")
	assert.Equal(t, http.StatusNotFound, status)

	assert.Equal(t, 0, s.stop())
}

// panicFS is a source whose every read panics as boom does.
type panicFS struct{ boom func() }

func (p panicFS) Open(string) (fs.File, error) {
	p.boom()
	return nil, fs.ErrNotExist
}

// TestServeBuildPanics: under serve -src a build that panics is a failed build: the handler's 503
// and one line on stderr, which holds no stack and nothing of a value that may carry a path.
func TestServeBuildPanics(t *testing.T) {
	private := filepath.Join(t.TempDir(), "private")
	for _, c := range []struct {
		name string
		boom func()
		want string
	}{
		{"a runtime error", func() {
			var none []int
			_ = none[len(private)]
		}, `^osdocs: serve: the build panicked: runtime error: index out of range \[[0-9]+\] with length 0\n$`},
		{"an error that holds a path", func() {
			panic(&fs.PathError{Op: "open", Path: private, Err: fs.ErrPermission})
		}, `^osdocs: serve: the build panicked: a value of type \*fs\.PathError\n$`},
		{"a text that holds a path", func() {
			panic("cannot read " + private)
		}, `^osdocs: serve: the build panicked: a value of type string\n$`},
	} {
		t.Run(c.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			h := (&tool{stdout: &stdout, stderr: &stderr}).rebuilding(panicFS{boom: c.boom})
			rec := httptest.NewRecorder()
			require.NotPanics(t, func() {
				h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/docs/", nil))
			})
			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.Equal(t, "the documentation could not be built\n", rec.Body.String())
			assert.Equal(t, docsite.CSP, rec.Header().Get("Content-Security-Policy"))
			assert.Regexp(t, c.want, stderr.String())
			assert.NotContains(t, stderr.String(), "goroutine")
			assertNoHostPath(t, stderr.String(), private)
			assert.Empty(t, stdout.String())

			// The next request builds again, and is answered the same way.
			rec = httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/docs/how-to/x/", nil))
			assert.Equal(t, http.StatusServiceUnavailable, rec.Code)
			assert.Equal(t, 2, strings.Count(stderr.String(), "\n"), "one line for each failed build")
		})
	}
}

// TestServeSite: serve -site serves a built directory as it is, under /docs/ with the server's
// headers, and prints the address it bound (preflight C18).
func TestServeSite(t *testing.T) {
	t.Run("an embedded build", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "site")
		code, _, stderr := runTool(t, "build", "-mode", "embedded", "-out", dir)
		require.Equal(t, 0, code, stderr)
		built := tree(t, os.DirFS(dir))

		s := serve(t, "-site", dir)
		assert.Regexp(t, `^osdocs: serving http://127\.0\.0\.1:[1-9][0-9]*/docs/\n$`, s.first)

		status, header, body := s.get(t, "/docs/")
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, docsite.CSP, header.Get("Content-Security-Policy"))
		assert.Equal(t, "DENY", header.Get("X-Frame-Options"))
		assert.Equal(t, "nosniff", header.Get("X-Content-Type-Options"))
		assert.Equal(t, "no-cache", header.Get("Cache-Control"))
		assert.Equal(t, built["index.html"], body)

		status, _, body = s.get(t, "/docs/reference/openapi.json")
		assert.Equal(t, http.StatusOK, status)
		assert.Equal(t, string(api.OpenAPIDocument()), body)

		status, header, _ = s.get(t, "/docs/reference/api")
		assert.Equal(t, http.StatusMovedPermanently, status)
		assert.Equal(t, "/docs/reference/api/", header.Get("Location"))

		status, header, body = s.get(t, "/docs/no-such-page/")
		assert.Equal(t, http.StatusNotFound, status)
		assert.Equal(t, docsite.CSP, header.Get("Content-Security-Policy"))
		assert.Equal(t, built["404.html"], body)

		// As it is: nothing is built, and a file is read from the directory when it is asked for.
		write(t, dir, "added/index.html", "added by hand\n")
		status, _, body = s.get(t, "/docs/added/")
		assert.Equal(t, http.StatusOK, status)
		assert.Equal(t, "added by hand\n", body)

		assert.Empty(t, s.stderr.String())
		assert.Equal(t, 0, s.stop())
	})

	t.Run("a pages build has no 404 page", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "site")
		code, _, stderr := runTool(t, "build", "-out", dir)
		require.Equal(t, 0, code, stderr)
		s := serve(t, "-site", dir)
		status, header, body := s.get(t, "/docs/")
		require.Equal(t, http.StatusOK, status)
		assert.Equal(t, docsite.CSP, header.Get("Content-Security-Policy"))
		assert.Contains(t, body, "unreleased development docs")
		status, _, body = s.get(t, "/docs/no-such-page/")
		assert.Equal(t, http.StatusNotFound, status)
		assert.Equal(t, "404 page not found\n", body)
		assert.Equal(t, 0, s.stop())
	})
}

// TestServeRefuses: what serve refuses before it listens, and an address it cannot bind.
func TestServeRefuses(t *testing.T) {
	src := newSource(t)

	t.Run("a taken address", func(t *testing.T) {
		ln, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
		require.NoError(t, err)
		defer func() { _ = ln.Close() }()
		code, stdout, stderr := runTool(t, "serve", "-listen", ln.Addr().String(), "-src", src)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, "osdocs: serve: -listen cannot be bound (address already in use)\n", stderr)
	})

	t.Run("no address", func(t *testing.T) {
		code, _, stderr := runTool(t, "serve", "-listen", "nowhere", "-src", src)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: serve: -listen cannot be bound\n", stderr)
	})

	t.Run("a -src that is a file", func(t *testing.T) {
		code, _, stderr := runTool(t, "serve", "-listen", "127.0.0.1:0", "-src", filepath.Join(src, "index.md"))
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: serve: -src is not a directory\n", stderr)
	})

	t.Run("a -site that is no built site", func(t *testing.T) {
		code, _, stderr := runTool(t, "serve", "-listen", "127.0.0.1:0", "-site", src)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: serve: -site holds no index.html: build the site with osdocs build first\n", stderr)
	})

	t.Run("a -site that is a file", func(t *testing.T) {
		code, _, stderr := runTool(t, "serve", "-listen", "127.0.0.1:0", "-site", filepath.Join(src, "index.md"))
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: serve: -site is not a directory\n", stderr)
	})
}

// TestBrowsable: the address serve prints is one a browser opens, also when it listens on every
// interface.
func TestBrowsable(t *testing.T) {
	assert.Equal(t, "127.0.0.1:8099", browsable(&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 8099}))
	assert.Equal(t, "[::1]:8099", browsable(&net.TCPAddr{IP: net.IPv6loopback, Port: 8099}))
	assert.Equal(t, "localhost:8099", browsable(&net.TCPAddr{IP: net.IPv4zero, Port: 8099}))
	assert.Equal(t, "localhost:8099", browsable(&net.TCPAddr{IP: net.IPv6unspecified, Port: 8099}))
	assert.Equal(t, "localhost:8099", browsable(&net.TCPAddr{Port: 8099}))
	assert.Equal(t, "docs.sock", browsable(&net.UnixAddr{Name: "docs.sock", Net: "unix"}))
}

// --- Errors and usage ---

// TestErrorsHoldNoHostPath: a failure names a flag, never the path it was given.
func TestErrorsHoldNoHostPath(t *testing.T) {
	t.Run("a read-only -out", func(t *testing.T) {
		out := t.TempDir()
		readOnly(t, out)
		code, stdout, stderr := runTool(t, "build", "-out", out)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, "osdocs: build: -out cannot be written (permission denied)\n", stderr)
		assertNoHostPath(t, stderr, out)
		assert.Empty(t, tree(t, os.DirFS(out)))
	})

	t.Run("an absent -out under a read-only directory", func(t *testing.T) {
		parent := t.TempDir()
		readOnly(t, parent)
		out := filepath.Join(parent, "site")
		code, _, stderr := runTool(t, "build", "-out", out)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: build: -out cannot be created (permission denied)\n", stderr)
		assertNoHostPath(t, stderr, out, parent)
	})

	t.Run("a missing -src", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "nope")
		code, stdout, stderr := runTool(t, "serve", "-listen", "127.0.0.1:0", "-src", missing)
		assert.Equal(t, 1, code)
		assert.Empty(t, stdout)
		assert.Equal(t, "osdocs: serve: -src cannot be read (no such file or directory)\n", stderr)
		assertNoHostPath(t, stderr, missing)
	})

	t.Run("a missing -site", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "nope")
		code, _, stderr := runTool(t, "serve", "-listen", "127.0.0.1:0", "-site", missing)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: serve: -site cannot be read (no such file or directory)\n", stderr)
		assertNoHostPath(t, stderr, missing)
	})

	t.Run("gen", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "nope")
		code, _, stderr := runTool(t, "gen", "-root", missing)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: gen: -root cannot be read (no such file or directory)\n", stderr)
		assertNoHostPath(t, stderr, missing)

		root := t.TempDir()
		write(t, root, "docs/reference/api.md", "an older page\n")
		readOnly(t, filepath.Join(root, "docs", "reference"))
		require.NoError(t, os.Chmod(filepath.Join(root, "docs", "reference", "api.md"), 0o444))
		code, _, stderr = runTool(t, "gen", "-root", root)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: gen: docs/reference/api.md under -root cannot be written (permission denied)\n", stderr)
		assertNoHostPath(t, stderr, root)
	})

	t.Run("versions", func(t *testing.T) {
		missing := filepath.Join(t.TempDir(), "nope")
		code, _, stderr := runTool(t, "versions", "-root", missing)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: versions: -root cannot be read (no such file or directory)\n", stderr)
		assertNoHostPath(t, stderr, missing)

		root := pagesTree(t, "dev")
		readOnly(t, root)
		code, _, stderr = runTool(t, "versions", "-root", root)
		assert.Equal(t, 1, code)
		assert.Equal(t, "osdocs: versions: -root cannot be written (permission denied)\n", stderr)
		assertNoHostPath(t, stderr, root)
	})

	t.Run("an argument is never echoed", func(t *testing.T) {
		stray := filepath.Join(t.TempDir(), "stray")
		for _, args := range [][]string{
			{stray},
			{"build", "-out", stray, stray},
			{"build", "-mode", stray, "-out", stray},
			{"versions", "-root", stray, "-pages-url", stray},
			{"serve", "-src", stray, "-site", stray},
			{"build", "-version", stray, "-out", stray},
			// A flag the command does not have, and one the flag package cannot read: it would
			// name each as it was typed.
			{"-" + stray},
			{"-=" + stray},
			{"-x=" + stray},
			{"build", "-" + stray},
			{"build", "-=" + stray},
			{"build", "-out", stray, "-x=" + stray},
			{"gen", "-" + stray},
			{"gen", "-=" + stray},
			{"versions", "-root", stray, "-" + stray},
			{"versions", "-=" + stray},
			{"serve", "-src", stray, "-" + stray},
			{"serve", "-=" + stray},
		} {
			code, stdout, stderr := runTool(t, args...)
			assert.Equal(t, 2, code, args)
			assert.Empty(t, stdout)
			assertNoHostPath(t, stderr, stray)
			assert.NotContains(t, stderr, "stray", args)
			assert.Regexp(t, `^osdocs: usage: [^\n]+\n$`, stderr, args)
		}
		assert.NoDirExists(t, stray)
	})
}

// TestUsage: the exit codes of a call that is not understood (2) and of a call for help (0).
func TestUsage(t *testing.T) {
	const (
		badLabel = `build: -version: want dev, a release tag or another label of letters, digits, "." and "-"`
		notKnown = ": a flag is not understood (osdocs -h lists the flags)"
		tooEarly = "the command comes before its flags: build, gen, versions or serve"
	)
	out := filepath.Join(t.TempDir(), "site")
	for _, c := range []struct {
		args []string
		want string
	}{
		{nil, "a command is required: build, gen, versions or serve"},
		{[]string{"publish"}, "unknown command: want build, gen, versions or serve"},
		{[]string{"build"}, "build: -out: required"},
		{[]string{"build", "-out", ""}, "build: -out: required"},
		{[]string{"build", "-out", out, "more"}, "build: unexpected argument"},
		{[]string{"build", "-mode", "site", "-out", out}, "build: -mode: want pages or embedded"},
		{[]string{"build", "-mode", "", "-out", out}, "build: -mode: want pages or embedded"},
		{[]string{"build", "-version", "", "-out", out}, badLabel},
		{[]string{"build", "-version", "../../x", "-out", out}, badLabel},
		{[]string{"build", "-version", "a/b", "-out", out}, badLabel},
		{[]string{"build", "-version", "v2 0", "-out", out}, badLabel},
		{[]string{"build", "-version", ".", "-out", out}, badLabel},
		{[]string{"build", "-version", "-x", "-out", out}, badLabel},
		{[]string{"build", "-version", "<b>", "-out", out}, badLabel},
		{[]string{"build", "-version", strings.Repeat("a", 65), "-out", out}, badLabel},
		{[]string{"build", "-mode", "embedded", "-version", "v2.0.0", "-out", out}, "build: -version: only with -mode pages (the embedded site names no version)"},
		{[]string{"gen", "docs"}, "gen: unexpected argument"},
		{[]string{"gen", "-root", ""}, "gen: -root: must not be empty"},
		{[]string{"versions"}, "versions: -root: required"},
		{[]string{"versions", "-root", out, "more"}, "versions: unexpected argument"},
		{[]string{"serve"}, "serve: choose one of -src and -site"},
		{[]string{"serve", "-src", "docs", "-site", out}, "serve: choose one of -src and -site"},
		{[]string{"serve", "-src", "docs", "more"}, "serve: unexpected argument"},
		{[]string{"serve", "-listen", "", "-src", "docs"}, "serve: -listen: must not be empty"},
		// A flag the command does not have, or one the flag package cannot read: one line of the
		// tool's own, which names nothing of what was typed.
		{[]string{"-x"}, tooEarly},
		{[]string{"-out", out, "build"}, tooEarly},
		{[]string{"-=x"}, tooEarly},
		{[]string{"build", "-x"}, "build" + notKnown},
		{[]string{"build", "-out", out, "-x=1"}, "build" + notKnown},
		{[]string{"build", "-=x"}, "build" + notKnown},
		{[]string{"build", "---x"}, "build" + notKnown},
		{[]string{"gen", "-x"}, "gen" + notKnown},
		{[]string{"gen", "-out", out}, "gen" + notKnown},
		{[]string{"versions", "-x"}, "versions" + notKnown},
		{[]string{"serve", "-x"}, "serve" + notKnown},
		// A flag of the command without its value is named: the name is the tool's own.
		{[]string{"build", "-out"}, "build: -out: needs a value"},
		{[]string{"build", "-out", out, "-mode"}, "build: -mode: needs a value"},
		{[]string{"build", "-out", out, "-version"}, "build: -version: needs a value"},
		{[]string{"gen", "-root"}, "gen: -root: needs a value"},
		{[]string{"versions", "-root", out, "-pages-url"}, "versions: -pages-url: needs a value"},
		{[]string{"serve", "-src", "docs", "-listen"}, "serve: -listen: needs a value"},
		{[]string{"serve", "-src"}, "serve: -src: needs a value"},
		{[]string{"serve", "-site"}, "serve: -site: needs a value"},
	} {
		code, stdout, stderr := runTool(t, c.args...)
		assert.Equal(t, 2, code, c.args)
		assert.Empty(t, stdout, c.args)
		assert.Equal(t, "osdocs: usage: "+c.want+"\n", stderr, c.args)
	}
	assert.NoDirExists(t, out)

	for _, args := range [][]string{
		{"-h"},
		{"-help"},
		{"--help"},
		{"build", "-h"},
		{"gen", "-h"},
		{"versions", "-help"},
		{"serve", "-h"},
		{"build", "-out", out, "-h"},
		{"-h=" + out},
	} {
		code, stdout, stderr := runTool(t, args...)
		assert.Equal(t, 0, code, args)
		assert.Empty(t, stdout, args)
		assert.Equal(t, usageText, stderr, args)
	}

	// The usage text names every command and every flag.
	for _, s := range []string{
		"osdocs build", "osdocs gen", "osdocs versions", "osdocs serve",
		"-mode", "-version", "-out", "-root", "-pages-url", "-listen", "-src", "-site", "127.0.0.1:8099", docsite.DefaultPagesURL,
	} {
		assert.Contains(t, usageText, s)
	}
}
