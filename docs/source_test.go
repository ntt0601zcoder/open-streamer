package docs_test

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/ntt0601zcoder/open-streamer/v2/docs"
)

// sections are the Roots that are directories.
func sections() []string {
	return slices.DeleteFunc(slices.Clone(docs.Roots), func(r string) bool { return r == "index.md" })
}

func TestSourceHasIndexPages(t *testing.T) {
	src := docs.Source()
	if _, err := fs.Stat(src, "how-to/_index.md"); err != nil {
		t.Errorf("how-to/_index.md is not embedded: %v", err)
	}
	if _, err := fs.Stat(src, "index.md"); err != nil {
		t.Errorf("index.md is not embedded: %v", err)
	}
	for _, s := range sections() {
		if _, err := fs.Stat(src, s+"/_index.md"); err != nil {
			t.Errorf("%s/_index.md is not embedded: %v", s, err)
		}
	}
}

// embedRE is docs.go's go:embed line.
var embedRE = regexp.MustCompile(`(?m)^//go:embed (.+)$`)

func TestRootsMatchEmbed(t *testing.T) {
	want := slices.Sorted(slices.Values(docs.Roots))

	src, err := os.ReadFile("docs.go")
	if err != nil {
		t.Fatal(err)
	}
	m := embedRE.FindAllSubmatch(src, -1)
	if len(m) != 1 {
		t.Fatalf("docs.go has %d go:embed lines, want 1", len(m))
	}
	fields := strings.Fields(string(m[0][1]))
	embedded := make([]string, 0, len(fields))
	for _, f := range fields {
		embedded = append(embedded, strings.TrimPrefix(f, "all:"))
	}
	if slices.Sort(embedded); !slices.Equal(embedded, want) {
		t.Errorf("the go:embed line embeds %q, want Roots %q", embedded, want)
	}

	if got := names(t, docs.Source(), "."); !slices.Equal(got, want) {
		t.Errorf("Source() holds %q at its top, want Roots %q", got, want)
	}

	// docs/ itself holds more than the site: REBUILD_PLAN.md, bug-review/,
	// superpowers/, testdata/ and the Go files.
	filtered := docs.Filter(os.DirFS("."))
	if got := names(t, filtered, "."); !slices.Equal(got, want) {
		t.Errorf("Filter(docs/) lists %q at its top, want Roots %q", got, want)
	}
	err = fs.WalkDir(filtered, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		first, _, _ := strings.Cut(name, "/")
		if !slices.Contains(docs.Roots, first) {
			t.Errorf("Filter(docs/) shows %s, outside Roots", name)
		}
		return nil
	})
	if err != nil {
		t.Errorf("walk Filter(docs/): %v", err)
	}
	for _, name := range []string{"REBUILD_PLAN.md", "superpowers", "bug-review/x.md", "testdata/base.yaml", "docs.go"} {
		if _, err := filtered.Open(name); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Filter(docs/).Open(%s) = %v, want fs.ErrNotExist", name, err)
		}
	}
	if _, err := filtered.Open("../docs/index.md"); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("Filter(docs/).Open(../docs/index.md) = %v, want fs.ErrInvalid", err)
	}
	for _, name := range []string{"index.md", "how-to/_index.md", "contribute/style-guide.md"} {
		if _, err := fs.ReadFile(filtered, name); err != nil {
			t.Errorf("Filter(docs/) does not read %s: %v", name, err)
		}
	}
}

// names lists the directory dir of fsys, sorted.
func names(t *testing.T, fsys fs.FS, dir string) []string {
	t.Helper()
	list, err := fs.ReadDir(fsys, dir)
	if err != nil {
		t.Fatalf("read %s: %v", dir, err)
	}
	out := make([]string, 0, len(list))
	for _, e := range list {
		out = append(out, e.Name())
	}
	slices.Sort(out)
	return out
}

// TestFilterPartialReads reads Filter's root a few entries at a time, as a
// caller of fs.ReadDirFile may, and lists only the Roots that are present.
func TestFilterPartialReads(t *testing.T) {
	fsys := fstest.MapFS{
		"index.md":           {Data: []byte("x")},
		"how-to/a.md":        {Data: []byte("x")},
		"reference/b.md":     {Data: []byte("x")},
		"REBUILD_PLAN.md":    {Data: []byte("x")},
		"superpowers/c.md":   {Data: []byte("x")},
		"releases/_index.md": {Data: []byte("x")},
	}
	f, err := docs.Filter(fsys).Open(".")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	dir, ok := f.(fs.ReadDirFile)
	if !ok {
		t.Fatal("the root is not a directory")
	}
	var got []string
	for {
		list, err := dir.ReadDir(2)
		for _, e := range list {
			got = append(got, e.Name())
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if len(list) == 0 {
			t.Fatal("ReadDir(2) returned nothing without io.EOF")
		}
	}
	want := []string{"how-to", "index.md", "reference", "releases"}
	if slices.Sort(got); !slices.Equal(got, want) {
		t.Errorf("the root lists %q, want %q", got, want)
	}
	if rest, err := dir.ReadDir(-1); len(rest) != 0 || err != nil {
		t.Errorf("ReadDir(-1) after the end = %q, %v, want nothing and no error", rest, err)
	}
	if _, err := docs.Filter(fsys).Open("superpowers/c.md"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open(superpowers/c.md) = %v, want fs.ErrNotExist", err)
	}
	if _, err := fs.ReadDir(docs.Filter(fsys), "how-to/a.md"); err == nil {
		t.Error("ReadDir of a file succeeded")
	}
	if _, err := fs.ReadDir(docs.Filter(fsys), "tutorials"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("ReadDir of a missing Root = %v, want fs.ErrNotExist", err)
	}
}

// TestFilterRootNotADirectory covers a file system whose root opens as a
// plain file.
func TestFilterRootNotADirectory(t *testing.T) {
	if _, err := docs.Filter(fileRoot{}).Open("."); err == nil {
		t.Error("Open(.) of a root that is no directory succeeded")
	}
}

// fileRoot is a file system whose every name opens as a plain file.
type fileRoot struct{}

func (fileRoot) Open(name string) (fs.File, error) {
	return fstest.MapFS{"f": {Data: []byte("x")}}.Open("f")
}

func TestSourceFileKinds(t *testing.T) {
	for _, bad := range fileKindProblems(t, docs.Source()) {
		t.Error(bad)
	}
	for _, c := range []struct {
		dir  string
		want []string
	}{
		{"testdata/lint/file-kinds/bad", []string{".hidden.md", "how-to/.gitkeep", "how-to/page.html"}},
		{"testdata/lint/file-kinds/ok", nil},
	} {
		var got []string
		for _, msg := range fileKindProblems(t, os.DirFS(c.dir)) {
			name, _, _ := strings.Cut(msg, ": ")
			got = append(got, name)
		}
		if slices.Sort(got); !slices.Equal(got, c.want) {
			t.Errorf("%s: problems with %q, want %q", c.dir, got, c.want)
		}
	}
}

// fileKindProblems names every file of fsys that the site refuses: a dot
// file or directory, or a file that is not .md, .svg or .png.
func fileKindProblems(t *testing.T, fsys fs.FS) []string {
	t.Helper()
	var out []string
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		base := d.Name()
		switch {
		case strings.HasPrefix(base, ".") && d.IsDir():
			out = append(out, name+": a dot directory has no place in the site")
			return fs.SkipDir
		case strings.HasPrefix(base, "."):
			out = append(out, name+": a dot file has no place in the site")
		case d.IsDir():
		case !strings.HasSuffix(base, ".md") && !strings.HasSuffix(base, ".svg") && !strings.HasSuffix(base, ".png"):
			out = append(out, name+": only .md, .svg and .png files belong to the site")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("walk: %v", err)
	}
	return out
}
