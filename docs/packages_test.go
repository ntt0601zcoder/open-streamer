package docs_test

// The check of the packages reference, reference/packages.md (M6c Task 20,
// R-DC3): the first cells of its Package tables are the Go packages of the
// module, as a set, so a stale row fails as a missing one does.

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// pkgPage is the packages reference, relative to docs/.
const pkgPage = "reference/packages.md"

// pkgRoots are the directories, relative to the repository's root, whose
// packages the page lists: every directory at or below them that holds a
// non-test .go file (goFiles), testdata skipped. docs is the root package
// of the documentation (docs/docs.go).
var pkgRoots = []string{"cmd", "internal", "pkg", "docs"}

// pkgHeader is the header of a Package table.
var pkgHeader = []string{"Package", "What it does"}

// pkgVendored is the heading of the page's prose about third_party/.
const pkgVendored = "Vendored code"

// pkgDirs returns the directories of files, once each, sorted.
func pkgDirs(files []goFile) []string {
	out := make([]string, 0, len(files))
	for _, f := range files {
		out = append(out, f.dir())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// pkgTableProblems compares dirs with the rows of p's Package tables (a
// header of pkgHeader) as two sets: a directory without a row, a row no
// directory has (a stale one) and a directory with two rows are problems.
// So is a row whose first cell is not one code span holding a path, whose
// second cell is empty, or that has another number of cells, and a table
// whose header starts with "Package" but is not pkgHeader. The problems
// are sorted.
func pkgTableProblems(dirs []string, p page) []string {
	var problems []string
	rowAt := map[string]int{}
	found := false
	for _, tb := range tables(p) {
		if len(tb.header) == 0 || tb.header[0] != pkgHeader[0] {
			continue
		}
		found = true
		if !slices.Equal(tb.header, pkgHeader) {
			problems = append(problems, fmt.Sprintf("%s:%d: a Package table has the header %q, want %q", p.path, tb.line, tb.header, pkgHeader))
			continue
		}
		for i, row := range tb.rows {
			line := tb.line + 2 + i
			if len(row) != len(pkgHeader) {
				problems = append(problems, fmt.Sprintf("%s:%d: the row has %d cells, want %d", p.path, line, len(row), len(pkgHeader)))
				continue
			}
			s := spans(row[0])
			if len(s) != 1 || row[0] != "`"+s[0]+"`" || s[0] == "" || strings.ContainsAny(s[0], " \\") {
				problems = append(problems, fmt.Sprintf("%s:%d: the Package cell %q is not one code span holding a directory", p.path, line, row[0]))
				continue
			}
			dir := s[0]
			if first, ok := rowAt[dir]; ok {
				problems = append(problems, fmt.Sprintf("%s:%d: the package %s has two rows (first at line %d)", p.path, line, dir, first))
				continue
			}
			rowAt[dir] = line
			if row[1] == "" {
				problems = append(problems, fmt.Sprintf("%s:%d: the package %s says nothing about what it does", p.path, line, dir))
			}
			if !slices.Contains(dirs, dir) {
				problems = append(problems, fmt.Sprintf("%s:%d: the row of %s is stale: no such directory holds a non-test Go file", p.path, line, dir))
			}
		}
	}
	if !found {
		problems = append(problems, fmt.Sprintf("%s: no table has a header that starts with %q", p.path, pkgHeader[0]))
	}
	for _, d := range dirs {
		if _, ok := rowAt[d]; !ok {
			problems = append(problems, fmt.Sprintf("%s: the package %s has no row in a Package table", p.path, d))
		}
	}
	slices.Sort(problems)
	return problems
}

// pkgVendoredText returns the text below p's "## Vendored code" heading, up
// to the next "##" heading, or false when it has no such heading.
func pkgVendoredText(p page) (string, bool) {
	_, role := scanFences(p)
	var b strings.Builder
	in, found := false, false
	for i, l := range p.lines {
		if role[i] != outside {
			continue
		}
		h := headingRE.FindStringSubmatch(l)
		if h != nil && len(h[1]) <= 2 {
			in = len(h[1]) == 2 && plain(h[2]) == pkgVendored
			found = found || in
			continue
		}
		if in {
			b.WriteString(l + "\n")
		}
	}
	return b.String(), found
}

// TestEveryPackageListed: the rows of reference/packages.md's Package tables
// are the directories under cmd/, internal/ and pkg/ that hold a non-test Go
// file, testdata skipped, and the root package docs: the same two sets.
//
// Exempt, with the reason: the directories of third_party/. Each is a
// separate module (third_party/gosrt is the vendored, patched gosrt, which
// go.mod's replace directive points at), outside ./..., so it is no
// package of this module. The page describes each in prose under "Vendored
// code" instead of a row, which this test checks too, as it checks that
// each is still a module of its own, or holds no Go file at all
// (third_party/ffmpeg-notices is licence texts).
func TestEveryPackageListed(t *testing.T) {
	dirs := pkgDirs(goFiles(t, pkgRoots...))
	// The scan is alive: a binary, a package below another, a package built
	// only with the tag libav (goFiles applies no build constraint), the
	// root package docs, and no testdata.
	for _, want := range []string{"cmd/openstreamer", "internal/stream", "internal/transcode/wire", "internal/transcode/native", "pkg/rtmp/rtmptest", "docs"} {
		if !slices.Contains(dirs, want) {
			t.Fatalf("the scan found no package %s in %q", want, dirs)
		}
	}
	for _, d := range dirs {
		if strings.Contains("/"+d+"/", "/testdata/") {
			t.Fatalf("the scan took a testdata directory: %s", d)
		}
	}

	p := pageAt(t, pkgPage)
	for _, problem := range pkgTableProblems(dirs, p) {
		t.Error(problem)
	}

	vendored, ok := pkgVendoredText(p)
	if !ok {
		t.Errorf("%s has no %q section", pkgPage, "## "+pkgVendored)
	}
	third := filepath.Join(repoRoot(t), "third_party")
	entries, err := os.ReadDir(third)
	if err != nil {
		t.Fatalf("third_party: %v", err)
	}
	if len(entries) == 0 {
		t.Fatal("third_party is empty: the exemption has nothing left to exempt, so drop it")
	}
	for _, e := range entries {
		name := "third_party/" + e.Name()
		if !e.IsDir() {
			t.Errorf("%s is no directory: third_party holds vendored modules only", name)
			continue
		}
		if _, err := fs.Stat(os.DirFS(third), e.Name()+"/go.mod"); err != nil && holdsGo(t, filepath.Join(third, e.Name())) {
			t.Errorf("%s holds Go files and has no go.mod: it is no separate module, so the exemption does not cover it", name)
		}
		if !strings.Contains(vendored, "`"+name+"`") {
			t.Errorf("%s: the %q section does not name `%s`", pkgPage, pkgVendored, name)
		}
	}
}

// holdsGo reports whether a .go file is anywhere under dir.
func holdsGo(t *testing.T, dir string) bool {
	t.Helper()
	found := false
	err := filepath.WalkDir(dir, func(_ string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".go") {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// TestHoldsGo: what TestEveryPackageListed's exemption of a directory
// without go.mod rests on.
func TestHoldsGo(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "a", "b"), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("a/LICENSE")
	if holdsGo(t, dir) {
		t.Error("a directory of licence texts holds Go")
	}
	write("a/b/x.go")
	if !holdsGo(t, dir) {
		t.Error("a .go file two levels down was not found")
	}
}

// TestPkgTableProblems: the comparison fails both ways, on pages built for
// the purpose.
func TestPkgTableProblems(t *testing.T) {
	dirs := []string{"cmd/tool", "internal/a", "docs"}
	const head = "## Binaries\n\n| Package | What it does |\n|---|---|\n"
	const tool = "| `cmd/tool` | A tool. |\n"
	const a = "| `internal/a` | The a package. |\n"
	const root = "| `docs` | The pages. |\n"
	fixture := func(body string) page {
		t.Helper()
		p, err := parsePage("fixture.md", []byte("---\ntitle: Packages\ndescription: A fixture.\ntype: reference\n---\n\n"+body))
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"the same sets", head + tool + a + root, nil},
		{"two tables", head + tool + "\n## More\n\n| Package | What it does |\n|---|---|\n" + a + root, nil},
		{"a package without a row", head + tool + root, []string{"the package internal/a has no row"}},
		{"a stale row", head + tool + a + root + "| `internal/gone` | Gone. |\n", []string{"fixture.md:14: the row of internal/gone is stale"}},
		{"a package twice", head + tool + a + root + a, []string{"fixture.md:14: the package internal/a has two rows (first at line 12)"}},
		{"a cell outside code", head + tool + strings.Replace(a, "`internal/a`", "internal/a", 1) + root, []string{`the Package cell "internal/a" is not one code span`, "the package internal/a has no row"}},
		{"two spans in a cell", head + tool + strings.Replace(a, "`internal/a`", "`internal/a`, `internal/b`", 1) + root, []string{"is not one code span", "the package internal/a has no row"}},
		{"an empty meaning", head + tool + strings.Replace(a, "The a package.", "", 1) + root, []string{"the package internal/a says nothing"}},
		{"a third cell", head + tool + strings.Replace(a, " |\n", " | More. |\n", 1) + root, []string{"the row has 3 cells, want 2", "the package internal/a has no row"}},
		{
			"a table with another header does not count",
			head + tool + root + "\n| Path | What it does |\n|---|---|\n" + a,
			[]string{"the package internal/a has no row"},
		},
		{
			"a Package table with other columns",
			head + tool + root + "\n| Package | Meaning |\n|---|---|\n" + a,
			[]string{"a Package table has the header", "the package internal/a has no row"},
		},
		{"no table", "Nothing here.\n", []string{"no table has a header", "cmd/tool has no row", "internal/a has no row", "docs has no row"}},
		{"a row in a fence does not count", head + tool + root + "\n```text\n" + a + "```\n", []string{"the package internal/a has no row"}},
	} {
		got := pkgTableProblems(dirs, fixture(tc.body))
		if len(got) != len(tc.want) {
			t.Errorf("%s: problems %q, want %d holding %q", tc.name, got, len(tc.want), tc.want)
			continue
		}
		for _, w := range tc.want {
			if !slices.ContainsFunc(got, func(g string) bool { return strings.Contains(g, w) }) {
				t.Errorf("%s: no problem holding %q in %q", tc.name, w, got)
			}
		}
	}

	// The "Vendored code" section ends at the next "##" heading, and a "###"
	// below it is part of it.
	p := fixture("## Vendored code\n\nThe `third_party/x` module.\n\n### Why\n\nThe `third_party/y` patch.\n\n## Next\n\nThe `third_party/z` text.\n")
	text, ok := pkgVendoredText(p)
	if !ok || !strings.Contains(text, "third_party/x") || !strings.Contains(text, "third_party/y") || strings.Contains(text, "third_party/z") {
		t.Errorf("the Vendored code text %q (found %v), want x and y and not z", text, ok)
	}
	if _, ok := pkgVendoredText(fixture("## Other\n\nThe `third_party/x` module.\n")); ok {
		t.Error("a page without the heading has a Vendored code section")
	}
}
