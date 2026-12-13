package e2e

import (
	"fmt"
	"go/ast"
	"go/build"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The naming guards: no declared name of the package carries a milestone,
// no file of the package is named by one or built for one system only, and
// every Test name that CI, the Makefile and the scripts select names a test
// of the repository (or prefixes one), since go test -run passes when its
// pattern matches nothing. Each guard first checks its own rule on rows it
// must catch and rows it must pass.

var (
	// namingMilestone is a milestone at the start of a name, optionally after
	// Test, Benchmark or test and an underscore.
	namingMilestone = regexp.MustCompile(`^(Test|Benchmark|test)?_?[mM][0-9]+[a-z]?[0-9]*[a-z]?([A-Z_]|$)`)
	namingPrefix    = regexp.MustCompile(`^(Test|Benchmark|test)?_?`)
	// namingInfix is a milestone inside a name: M after a lower-case letter,
	// a digit or an underscore, or m after an underscore.
	namingInfix = regexp.MustCompile(`(?:[a-z0-9_](M[0-9]+[a-z]?[0-9]*[a-z]?)|_(m[0-9]+[a-z]?[0-9]*[a-z]?))(?:[A-Z_]|$)`)
	// namingFormats are formats, not milestones (m3u covers m3u8). Case
	// matters: M4a is a milestone, M4A a format.
	namingFormats = []string{"m2ts", "m3u", "m4s", "m4v", "M2TS", "M3U", "M4A", "M4S", "M4V"}
	// namingFilePart is a milestone as one underscore-separated word of a
	// file name.
	namingFilePart = regexp.MustCompile(`^m[0-9]+[a-z]?[0-9]*[a-z]?$`)
	// namingLocal is a bare m and a number, which below package level is a
	// local such as a second server (m2), not a milestone.
	namingLocal = regexp.MustCompile(`^m[0-9]+$`)
	// namingTokenRE is a Test name in a selector.
	namingTokenRE = regexp.MustCompile(`\bTest[A-Z][A-Za-z0-9_]*`)
	// namingClosed is what follows a name that must be a whole name: the rest
	// of its alternation up to the ")", if it is in one, then $ (or \$, or the
	// Makefile's $$) that does not start a variable ($1, ${X}, $(X), ${{ x }}).
	namingClosed = regexp.MustCompile(`^(?:(?:\|[A-Za-z0-9_|]*)?\))?\\?\$\$?(?:[^A-Za-z0-9_({$]|$)`)
)

// namingIsFormat reports whether rest starts with a format name.
func namingIsFormat(rest string) bool {
	return slices.ContainsFunc(namingFormats, func(f string) bool { return strings.HasPrefix(rest, f) })
}

// namingIsMilestone reports whether a declared name holds a milestone.
func namingIsMilestone(name string) bool {
	if namingMilestone.MatchString(name) && !namingIsFormat(namingPrefix.ReplaceAllString(name, "")) {
		return true
	}
	for _, m := range namingInfix.FindAllStringSubmatchIndex(name, -1) {
		start := m[2]
		if start < 0 {
			start = m[4]
		}
		if !namingIsFormat(name[start:]) {
			return true
		}
	}
	return false
}

// namingMilestoneIdents lists the functions, methods, types, consts and vars
// of f, at any depth, whose names hold a milestone, as "file:line name". A
// const or var below package level named m and a number is a local, not a
// milestone, as it is when declared with :=.
func namingMilestoneIdents(fset *token.FileSet, f *ast.File) []string {
	top := map[*ast.ValueSpec]bool{}
	for _, d := range f.Decls {
		if g, ok := d.(*ast.GenDecl); ok {
			for _, s := range g.Specs {
				if v, ok := s.(*ast.ValueSpec); ok {
					top[v] = true
				}
			}
		}
	}
	var bad []string
	check := func(id *ast.Ident) {
		if id != nil && namingIsMilestone(id.Name) {
			p := fset.Position(id.Pos())
			bad = append(bad, fmt.Sprintf("%s:%d %s", filepath.Base(p.Filename), p.Line, id.Name))
		}
	}
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			check(n.Name)
		case *ast.TypeSpec:
			check(n.Name)
		case *ast.ValueSpec:
			for _, id := range n.Names {
				if top[n] || !namingLocal.MatchString(id.Name) {
					check(id)
				}
			}
		}
		return true
	})
	return bad
}

// TestNamingNoMilestoneIdentifiers fails on any function, method, type, const
// or var of the package, at any depth, whose name holds a milestone: m or M, a
// number, an optional letter and number, then a capital, an underscore or the
// end, either at the start (optionally after Test, Benchmark or test, and an
// underscore) or inside a name as M after a lower-case letter, a digit or an
// underscore (assertM4aRows, Test_M5aRoles), or as m after an underscore. m2ts,
// m3u (m3u8), m4s and m4v (at the start or after an underscore) and M2TS, M3U,
// M4A, M4S and M4V are formats, not milestones. A lower-case m inside a
// camel-case name is not checked: cam1 and arm64 are not milestones. Neither is
// a const or var named m and a number below package level (m2, a second
// server). Struct fields, parameters and := locals are not checked.
func TestNamingNoMilestoneIdentifiers(t *testing.T) {
	// "Test" is joined on so that a grep for old Test names finds none here.
	for _, name := range []string{
		"m5aStart", "Test" + "M4aMatrix", "testM4aBFrames", "m62", "assertM4aRows", "fooM6tBar", "runM5c2a",
		"Test_" + "M5aRoles", "TestSessions_" + "M64Kick", "Test_" + "m5aRoles", "foo_m5aBar", "m4aRun",
		"m2aStart", "runM2b", "m3b3Feed", "Test" + "M3aX", "m2Start", "closeM3Out",
	} {
		assert.True(t, namingIsMilestone(name), "the guard catches %s", name)
	}
	for _, name := range []string{
		"m3u8Line", "rewriteM3U8", "typeM4S", "clipM4A", "cam1", "arm64", "h264", "decCam32",
		"m4sName", "m4vFile", "segM4S", "seg_m4s", "Test_M3U8", "TestHLS_M4S",
		"m3uList", "parseM3U", "m2tsFile", "Test" + "M2TSInput",
	} {
		assert.False(t, namingIsMilestone(name), "the guard passes %s", name)
	}
	for _, c := range []struct {
		src  string
		want int
	}{
		{"package p\nfunc f() { var m2 int; _ = m2 }", 0},
		{"package p\nfunc f() { m2 := 0; _ = m2 }", 0},
		{"package p\nfunc f() { const m3 = 1; _ = m3 }", 0},
		{"package p\nvar m2 int", 1},
		{"package p\nconst m3 = 1", 1},
		{"package p\nfunc f() { var m5a int; _ = m5a }", 1},
		{"package p\nfunc f() { type m2 int; var x m2; _ = x }", 1},
	} {
		fset := token.NewFileSet()
		f, err := parser.ParseFile(fset, "x.go", c.src, parser.SkipObjectResolution)
		require.NoError(t, err)
		assert.Len(t, namingMilestoneIdents(fset, f), c.want, "%q", c.src)
	}

	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	fset := token.NewFileSet()
	bad := make([]string, 0, len(paths))
	for _, p := range paths {
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		require.NoError(t, err, filepath.Base(p))
		bad = append(bad, namingMilestoneIdents(fset, f)...)
	}
	assert.Empty(t, bad, "milestone-prefixed names (file:line name):\n%s", strings.Join(bad, "\n"))
}

// namingOSArchFree reports whether a file name alone leaves its file built
// on every system: a _windows, _linux, _amd64, … suffix fails on linux/amd64
// or on windows/arm64.
func namingOSArchFree(name string) bool {
	for _, sys := range [][2]string{{"linux", "amd64"}, {"windows", "arm64"}} {
		ctx := build.Default
		ctx.GOOS, ctx.GOARCH = sys[0], sys[1]
		ctx.OpenFile = func(string) (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("package e2e\n")), nil
		}
		if ok, err := ctx.MatchFile(".", name); err != nil || !ok {
			return false
		}
	}
	return true
}

// namingFileProblems lists what is wrong with a file of the package named
// name whose source is src.
func namingFileProblems(name string, src []byte) []string {
	var problems []string
	if !regexp.MustCompile(`^[a-z0-9]+(_[a-z0-9]+)*\.go$`).MatchString(name) {
		problems = append(problems, "not lower-case words joined by underscores")
	}
	for _, part := range strings.Split(strings.TrimSuffix(name, ".go"), "_") {
		if namingFilePart.MatchString(part) && !namingIsFormat(part) {
			problems = append(problems, "named by the milestone "+part)
		}
	}
	if !namingOSArchFree(name) {
		problems = append(problems, "a GOOS or GOARCH suffix")
	}

	// Build lines come before the package clause, as Go reads them.
	f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.PackageClauseOnly|parser.ParseComments)
	if err != nil {
		return append(problems, "does not parse")
	}
	var exprs []string
	for _, g := range f.Comments {
		for _, c := range g.List {
			switch {
			case c.Pos() > f.Package:
			case constraint.IsPlusBuild(c.Text):
				problems = append(problems, "a // +build line")
			case constraint.IsGoBuild(c.Text):
				x, err := constraint.Parse(c.Text)
				if err != nil {
					problems = append(problems, "a //go:build line that does not parse")
					continue
				}
				exprs = append(exprs, x.String())
			}
		}
	}
	unix, other := strings.HasSuffix(name, "_unix_test.go"), strings.HasSuffix(name, "_other_test.go")
	switch {
	case len(exprs) > 1:
		problems = append(problems, "more than one //go:build line")
	case len(exprs) == 0 && unix:
		problems = append(problems, "named _unix_test.go without //go:build unix")
	case len(exprs) == 0 && other:
		problems = append(problems, "named _other_test.go without //go:build !unix")
	case len(exprs) == 0:
	case exprs[0] == "unix" && !unix:
		problems = append(problems, "//go:build unix: name it *_unix_test.go")
	case exprs[0] == "!unix" && !other:
		problems = append(problems, "//go:build !unix: name it *_other_test.go")
	case exprs[0] != "unix" && exprs[0] != "!unix":
		problems = append(problems, "//go:build "+exprs[0]+": only unix and !unix are allowed")
	}
	return problems
}

// TestNamingFiles fails on a .go file of the package whose name is not
// lower-case words joined by underscores, has a milestone (m and a number) as
// one of its words (m2ts, m3u, m3u8, m4s and m4v are formats), or carries a
// GOOS or GOARCH suffix. It reads the build lines before the package clause, as
// Go does, and allows only //go:build unix, in a file named *_unix_test.go, and
// //go:build !unix, in a file named *_other_test.go; each of those names needs
// its line.
func TestNamingFiles(t *testing.T) {
	const plain = "package e2e\n"
	const unix = "//go:build unix\n\npackage e2e\n"
	const other = "//go:build !unix\n\npackage e2e\n"
	for _, c := range []struct{ name, src string }{
		{"m1_test.go", plain},
		{"dvr_m62_test.go", plain},
		{"helpers_m5a_test.go", plain},
		{"Bad_Name_test.go", plain},
		{"fifo_unix_test.go", plain},
		{"fifo_other_test.go", plain},
		{"fifo_test.go", unix},
		{"fifo_test.go", other},
		{"fifo_test.go", "// A note.\n//go:build unix\n\npackage e2e\n"},
		{"fifo_test.go", "//go:build linux\n\npackage e2e\n"},
		{"fifo_unix_test.go", "//go:build linux\n\npackage e2e\n"},
		{"fifo_unix_test.go", "//go:build unix && !darwin\n\npackage e2e\n"},
		{"fifo_test.go", "//go:build ignore\n\npackage e2e\n"},
		{"fifo_unix_test.go", "//go:build ignore\n\npackage e2e\n"},
		{"fifo_unix_test.go", "//go:build unix\n//go:build linux\n\npackage e2e\n"},
		{"fifo_windows_test.go", plain},
		{"fifo_linux_test.go", plain},
		{"fifo_amd64_test.go", plain},
		{"fifo_unix_test.go", other},
		{"fifo_test.go", "// +build unix\n\npackage e2e\n"},
	} {
		assert.NotEmpty(t, namingFileProblems(c.name, []byte(c.src)), "the guard catches %s with %q", c.name, c.src)
	}
	for _, c := range []struct{ name, src string }{
		{"fifo_test.go", plain},
		{"doc.go", "// Package e2e.\npackage e2e\n"},
		{"fifo_unix_test.go", unix},
		{"fifo_other_test.go", other},
		{"fifo_unix_test.go", "// A note.\n\n//go:build unix\n\npackage e2e\n"},
		{"fifo_test.go", "package e2e\n\n// A note on //go:build unix.\n"},
		{"m3u8_test.go", plain},
		{"hls_m4s_test.go", plain},
		{"h264_test.go", plain},
		{"cam1_test.go", plain},
		{"input_m2ts_test.go", plain},
		{"m3u_test.go", plain},
	} {
		assert.Empty(t, namingFileProblems(c.name, []byte(c.src)), "the guard passes %s with %q", c.name, c.src)
	}

	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	for _, p := range paths {
		name := filepath.Base(p)
		b, err := os.ReadFile(p)
		require.NoError(t, err, name)
		assert.Empty(t, namingFileProblems(name, b), name)
	}
}

// namingRefExists reports whether name selects one of names, which are
// sorted: as a whole name when whole is set, as a prefix otherwise.
func namingRefExists(names []string, name string, whole bool) bool {
	i := sort.SearchStrings(names, name)
	if whole {
		return i < len(names) && names[i] == name
	}
	return i < len(names) && strings.HasPrefix(names[i], name)
}

// namingMissingRefs lists the Test names in text that select none of names,
// with a $ after a name that had to be whole. TestX is the Makefile's
// placeholder.
func namingMissingRefs(names []string, text string) []string {
	var missing []string
	for _, at := range namingTokenRE.FindAllStringIndex(text, -1) {
		name, whole := text[at[0]:at[1]], namingClosed.MatchString(text[at[1]:])
		if name == "TestX" || namingRefExists(names, name, whole) {
			continue
		}
		if whole {
			name += "$"
		}
		missing = append(missing, name)
	}
	return missing
}

// namingSkipDir reports whether the walk for Test names skips a directory:
// the ones Go ignores (.git, a nested worktree, _old), dependencies, build
// output and test data.
func namingSkipDir(name string) bool {
	return strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") ||
		name == "node_modules" || name == "dist" || name == "testdata"
}

// TestNamingRefsExist fails on a Test name in .github/workflows/*.yml or
// *.yaml, the Makefile, scripts/*.sh or scripts/*/*.sh that is neither a
// top-level Test of some _test.go of the repository nor a prefix of one. A
// name closed by $ (or \$, or $$), alone or as an alternative of a group
// that $ closes, must be a whole name; a $ that starts a variable ($1, ${X},
// $(X)) closes nothing. TestX is the Makefile's placeholder
// (ARGS='-run ^TestX$ …').
func TestNamingRefsExist(t *testing.T) {
	names := []string{"TestConsoleSmokeRenamed", "TestNVENCMatrix", "TestNVENCRecordedVLC"}
	for _, text := range []string{
		"-run '^TestConsoleSmoke'",
		"-run '^TestNVENC' -skip '^TestNVENCRecordedVLC$'",
		`-run "^TestNVENCRecordedVLC\$"`,
		"-run '^(TestNVENCMatrix|TestNVENCRecordedVLC)$'",
		"ARGS='-run ^TestX$$ ./internal/e2e/'",
		"-run 'TestNVENCMatrix$$'",
		`-run "^TestNVENC${SUFFIX}"`,
		`-run "^TestNVENC$1"`,
		"-run '^TestNVENC$(SUFFIX)'",
		"-run '^TestNVENC${{ matrix.kind }}$'",
	} {
		assert.Empty(t, namingMissingRefs(names, text), "the guard passes %s", text)
	}
	for _, text := range []string{
		"-run '^TestConsoleSmoke$'",
		"-run '^TestNVENCRecorded$'",
		`-run "^TestNVENCRecorded\$"`,
		"-run 'TestNVENCRecorded$$'",
		"E2E_TESTS: TestNVENCRecordedVLCX",
		"-run '^Test" + "M4aMatrix'",
		"-run '^(TestNVENCMatrix|TestNVENCRecorded)$'",
		"-run '^(TestNVENCRecorded)$'",
		`-run "^(TestNVENCMatrix|TestNVENCRecorded)\$"`,
	} {
		assert.NotEmpty(t, namingMissingRefs(names, text), "the guard catches %s", text)
	}
	for _, d := range []string{".git", ".worktrees", ".superpowers", "_old", "node_modules", "dist", "testdata"} {
		assert.True(t, namingSkipDir(d), "the walk skips %s", d)
	}
	for _, d := range []string{"internal", "tools", "scripts", "third_party"} {
		assert.False(t, namingSkipDir(d), "the walk enters %s", d)
	}

	root := filepath.Join("..", "..")
	var refFiles []string
	for _, pat := range []string{".github/workflows/*.yml", ".github/workflows/*.yaml", "Makefile", "scripts/*.sh", "scripts/*/*.sh"} {
		m, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat)))
		require.NoError(t, err)
		refFiles = append(refFiles, m...)
	}

	fset := token.NewFileSet()
	names = nil
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && namingSkipDir(d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		for _, decl := range f.Decls {
			if fd, ok := decl.(*ast.FuncDecl); ok && fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "Test") {
				names = append(names, fd.Name.Name)
			}
		}
		return nil
	})
	require.NoError(t, err)
	require.NotEmpty(t, names, "no top-level Test found in the repository")
	sort.Strings(names)

	var refs int
	var missing []string
	for _, p := range refFiles {
		b, err := os.ReadFile(p)
		require.NoError(t, err, namingRel(root, p))
		refs += len(namingTokenRE.FindAllString(string(b), -1))
		for _, tok := range namingMissingRefs(names, string(b)) {
			missing = append(missing, namingRel(root, p)+": "+tok)
		}
	}
	require.NotZero(t, refs, "no Test name in the workflows, the Makefile or the scripts")
	assert.Empty(t, missing, "Test names that select no test (file: token):\n%s", strings.Join(missing, "\n"))
}

// namingRel is p relative to root, with forward slashes: never a host path.
func namingRel(root, p string) string {
	r, err := filepath.Rel(root, p)
	if err != nil {
		return filepath.Base(p)
	}
	return filepath.ToSlash(r)
}
