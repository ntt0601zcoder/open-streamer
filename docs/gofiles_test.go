package docs_test

// The Go source walker of the docs tests (M6c's C2). The checks that
// enumerate something from the code by reading it, not by importing it,
// share this one walk: the metric names (metrics_test.go), the query
// options of the inputs and the flags of the binaries. Each of them parses
// the same files the same way, so a file skipped here is skipped by all.

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// goFile is one parsed Go source file.
type goFile struct {
	path string         // relative to the repository's root, with slashes: "internal/api/api.go"
	ast  *ast.File      // the file, comments included
	fset *token.FileSet // the positions of ast's nodes; shared by every file of one walk
}

// dir is the file's directory, relative to the repository's root: the
// files of one package share it ("cmd/openstreamer").
func (f goFile) dir() string { return path.Dir(f.path) }

// at is the place of pos as "internal/api/api.go:12", for a test's
// message. It never holds a host path: the files are registered under
// their relative names.
func (f goFile) at(pos token.Pos) string {
	return fmt.Sprintf("%s:%d", f.path, f.fset.Position(pos).Line)
}

// goFiles parses the non-test .go files of dirs, which are relative to the
// repository's root with slashes ("internal", "cmd/openstreamer"), and of
// every directory below them. It returns them sorted by path.
//
// What it reads and skips:
//   - A file ending in _test.go is skipped: tests are no part of the
//     server.
//   - A file whose name starts with "." or "_" is skipped, as the go tool
//     skips it.
//   - A directory named testdata, or whose name starts with "." or "_", is
//     skipped with everything below it, as the go tool skips it.
//   - Build constraints are not applied. A file for another system
//     (process_linux.go and process_other.go alike) is read, so the result
//     does not depend on where the tests run.
//   - A file that does not parse fails the test. So does each of dirs that
//     is missing, or that has no such file in it or below it: a renamed
//     directory must not pass as an empty one, also when another of dirs
//     has files.
//   - A file is returned once, also when two of dirs hold it.
//
// The files are parsed, not type-checked: a caller sees syntax (go/ast)
// and resolves no identifier across files.
func goFiles(t *testing.T, dirs ...string) []goFile {
	t.Helper()
	files, err := goFilesIn(os.DirFS(repoRoot(t)), dirs...)
	if err != nil {
		t.Fatalf("go files: %v", err)
	}
	return files
}

// goFilesIn is goFiles over fsys, whose root stands for the repository's.
// Its errors name a file by its path inside fsys.
func goFilesIn(fsys fs.FS, dirs ...string) ([]goFile, error) {
	if len(dirs) == 0 {
		return nil, errors.New("no directory to read")
	}
	fset := token.NewFileSet()
	var out []goFile
	seen := map[string]bool{}
	for _, dir := range dirs {
		found := false
		err := fs.WalkDir(fsys, dir, func(name string, d fs.DirEntry, err error) error {
			if err != nil {
				// An *fs.PathError of an fs.FS holds the name inside fsys,
				// never the host's path of its root.
				return err
			}
			base := path.Base(name)
			if d.IsDir() {
				if name != dir && (base == "testdata" || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")) {
					return fs.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(base, ".go") || strings.HasSuffix(base, "_test.go") || strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_") {
				return nil
			}
			found = true
			if seen[name] {
				return nil
			}
			seen[name] = true
			src, err := fs.ReadFile(fsys, name)
			if err != nil {
				return err
			}
			f, err := parser.ParseFile(fset, name, src, parser.ParseComments|parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			out = append(out, goFile{path: name, ast: f, fset: fset})
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !found {
			return nil, errors.New("no Go file under " + dir)
		}
	}
	slices.SortFunc(out, func(a, b goFile) int { return strings.Compare(a.path, b.path) })
	return out, nil
}

// goSources is a tree of Go sources for a test of a check that reads code:
// path → source text, laid out as the repository is.
func goSources(t *testing.T, files map[string]string) []goFile {
	t.Helper()
	fsys := fstest.MapFS{}
	dirs := map[string]bool{}
	for name, src := range files {
		fsys[name] = &fstest.MapFile{Data: []byte(src)}
		dirs[strings.SplitN(name, "/", 2)[0]] = true
	}
	out, err := goFilesIn(fsys, slices.Sorted(maps.Keys(dirs))...)
	if err != nil {
		t.Fatalf("go sources: %v", err)
	}
	return out
}

func TestGoFiles(t *testing.T) {
	fsys := fstest.MapFS{
		"internal/a/a.go":            {Data: []byte("package a\n\nconst A = 1\n")},
		"internal/a/a_test.go":       {Data: []byte("package a\n\nthis is no Go\n")},
		"internal/a/a_linux.go":      {Data: []byte("//go:build linux\n\npackage a\n")},
		"internal/a/a_other.go":      {Data: []byte("//go:build !linux\n\npackage a\n")},
		"internal/a/_a.go":           {Data: []byte("not Go either\n")},
		"internal/a/.a.go":           {Data: []byte("not Go either\n")},
		"internal/a/notes.md":        {Data: []byte("# Notes\n")},
		"internal/a/testdata/t.go":   {Data: []byte("not Go either\n")},
		"internal/a/_skipped/s.go":   {Data: []byte("not Go either\n")},
		"internal/a/.hidden/h.go":    {Data: []byte("not Go either\n")},
		"internal/a/sub/deep/d.go":   {Data: []byte("package deep\n\n\nvar D = \"d\"\n")},
		"cmd/tool/main.go":           {Data: []byte("package main\n\nfunc main() {}\n")},
		"cmd/tool/testdata/main.go":  {Data: []byte("not Go either\n")},
		"pkg/unread/unread.go":       {Data: []byte("not Go either\n")},
		"internal/broken/broken.go":  {Data: []byte("package broken\n\nfunc {\n")},
		"internal/empty/README.md":   {Data: []byte("# Empty\n")},
		"internal/empty/x_test.go":   {Data: []byte("package empty\n")},
		"internal/empty/_x.go":       {Data: []byte("package empty\n")},
		"internal/a/sub/deep/d2.txt": {Data: []byte("text\n")},
	}
	files, err := goFilesIn(fsys, "internal/a", "cmd")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(files))
	for _, f := range files {
		got = append(got, f.path)
	}
	want := []string{"cmd/tool/main.go", "internal/a/a.go", "internal/a/a_linux.go", "internal/a/a_other.go", "internal/a/sub/deep/d.go"}
	if !slices.Equal(got, want) {
		t.Errorf("files %q, want %q", got, want)
	}
	deep := files[len(files)-1]
	if deep.dir() != "internal/a/sub/deep" || deep.ast.Name.Name != "deep" {
		t.Errorf("the deep file: dir %q, package %q", deep.dir(), deep.ast.Name.Name)
	}
	var at string
	ast.Inspect(deep.ast, func(n ast.Node) bool {
		if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
			at = deep.at(l.Pos())
		}
		return true
	})
	if at != "internal/a/sub/deep/d.go:4" {
		t.Errorf("the place of a literal: %q", at)
	}

	// A directory named twice, or inside another one, gives each file once.
	if twice, err := goFilesIn(fsys, "internal/a", "internal/a/sub", "internal/a"); err != nil || len(twice) != 4 {
		t.Errorf("a directory given twice: %d files, %v", len(twice), err)
	}
	for _, tc := range []struct {
		name string
		dirs []string
		want string
	}{
		{"a file that does not parse", []string{"internal/broken"}, "internal/broken/broken.go:3"},
		{"a missing directory", []string{"internal/gone"}, "internal/gone"},
		{"a directory with no Go file", []string{"internal/empty"}, "no Go file under internal/empty"},
		{"a directory with no Go file, beside one with files", []string{"internal/a", "internal/empty"}, "no Go file under internal/empty"},
		{"a directory with no Go file, before one with files", []string{"internal/empty", "cmd"}, "no Go file under internal/empty"},
		{"a missing directory, beside one with files", []string{"cmd", "internal/gone"}, "internal/gone"},
		{"no directory", nil, "no directory to read"},
	} {
		if _, err := goFilesIn(fsys, tc.dirs...); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: error %v, want one holding %q", tc.name, err, tc.want)
		}
	}

	// The repository itself: both sides of a build constraint, a package
	// below another, and no test file.
	repo := goFiles(t, "internal/metrics")
	paths := make([]string, 0, len(repo))
	for _, f := range repo {
		paths = append(paths, f.path)
		if strings.HasSuffix(f.path, "_test.go") || strings.HasPrefix(f.path, "/") || strings.Contains(f.path, `\`) {
			t.Errorf("goFiles returned %q", f.path)
		}
	}
	for _, w := range []string{"internal/metrics/metrics.go", "internal/metrics/process_linux.go", "internal/metrics/process_other.go", "internal/metrics/metricstest/parse.go"} {
		if !slices.Contains(paths, w) {
			t.Errorf("goFiles(internal/metrics) has no %s: %q", w, paths)
		}
	}
	if !slices.IsSorted(paths) {
		t.Errorf("goFiles is not sorted: %q", paths)
	}
}
