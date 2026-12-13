package e2e

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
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
// no file of the package is named by one, and every Test name that CI, the
// Makefile and the scripts select names a test of the repository (or
// prefixes one), since go test -run passes when its pattern matches
// nothing.

// TestNamingNoMilestoneIdentifiers fails on any function, method, type,
// const or var of the package, at any depth, whose name holds a milestone:
// m or M, a number, an optional letter and number, then a capital, an
// underscore or the end, either at the start (optionally after Test,
// Benchmark or test) or inside a camel-case name as M after a lower-case
// letter or a digit (assertM4aRows). M3U8 (or m3u8 at the start), M4A,
// M4S and M4V are formats, not milestones. A lower-case m inside a name is
// not checked: cam1 and arm64 are not milestones.
func TestNamingNoMilestoneIdentifiers(t *testing.T) {
	milestone := regexp.MustCompile(`^(Test|Benchmark|test)?[mM][0-9]+[a-z]?[0-9]*[a-z]?([A-Z_]|$)`)
	prefix := regexp.MustCompile(`^(Test|Benchmark|test)?`)
	infix := regexp.MustCompile(`[a-z0-9](M[0-9]+[a-z]?[0-9]*[a-z]?)(?:[A-Z_]|$)`)
	// Case matters: M4a is a milestone, M4A a format.
	formats := []string{"m3u8", "M3U8", "M4A", "M4S", "M4V"}
	isFormat := func(rest string) bool {
		return slices.ContainsFunc(formats, func(f string) bool { return strings.HasPrefix(rest, f) })
	}
	isMilestone := func(name string) bool {
		if milestone.MatchString(name) && !isFormat(prefix.ReplaceAllString(name, "")) {
			return true
		}
		for _, m := range infix.FindAllStringSubmatchIndex(name, -1) {
			if !isFormat(name[m[2]:]) {
				return true
			}
		}
		return false
	}
	// "Test" is joined on so that a grep for old Test names finds none here.
	for _, name := range []string{"m5aStart", "Test" + "M4aMatrix", "testM4aBFrames", "m62", "assertM4aRows", "fooM6tBar", "runM5c2a"} {
		require.True(t, isMilestone(name), "the guard catches %s", name)
	}
	for _, name := range []string{"m3u8Line", "rewriteM3U8", "typeM4S", "clipM4A", "cam1", "arm64", "h264", "decCam32"} {
		require.False(t, isMilestone(name), "the guard passes %s", name)
	}

	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	fset := token.NewFileSet()
	var bad []string
	check := func(id *ast.Ident) {
		if id != nil && isMilestone(id.Name) {
			p := fset.Position(id.Pos())
			bad = append(bad, fmt.Sprintf("%s:%d %s", filepath.Base(p.Filename), p.Line, id.Name))
		}
	}
	for _, p := range paths {
		f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
		require.NoError(t, err, filepath.Base(p))
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				check(n.Name)
			case *ast.TypeSpec:
				check(n.Name)
			case *ast.ValueSpec:
				for _, id := range n.Names {
					check(id)
				}
			}
			return true
		})
	}
	assert.Empty(t, bad, "milestone-prefixed names (file:line name):\n%s", strings.Join(bad, "\n"))
}

// TestNamingFiles fails on a .go file of the package whose name is not
// lower-case words joined by underscores or starts with a milestone (m and
// a number), and on a file whose first line is //go:build unix but whose
// name does not end in _unix_test.go, or //go:build !unix and not
// _other_test.go.
func TestNamingFiles(t *testing.T) {
	paths, err := filepath.Glob("*.go")
	require.NoError(t, err)
	require.NotEmpty(t, paths)
	for _, p := range paths {
		name := filepath.Base(p)
		assert.Regexp(t, `^[a-z0-9]+(_[a-z0-9]+)*\.go$`, name)
		assert.NotRegexp(t, `^m[0-9]`, name)
		b, err := os.ReadFile(p)
		require.NoError(t, err, name)
		first, _, _ := strings.Cut(string(b), "\n")
		switch strings.TrimSpace(first) {
		case "//go:build unix":
			assert.True(t, strings.HasSuffix(name, "_unix_test.go"), "%s is //go:build unix: name it *_unix_test.go", name)
		case "//go:build !unix":
			assert.True(t, strings.HasSuffix(name, "_other_test.go"), "%s is //go:build !unix: name it *_other_test.go", name)
		}
	}
}

// TestNamingRefsExist fails on a Test name in .github/workflows/*.yml or
// *.yaml, the Makefile, scripts/*.sh or scripts/*/*.sh that is neither a
// top-level Test of some _test.go of the repository nor a prefix of one.
// TestX is the Makefile's placeholder (ARGS='-run ^TestX$ …').
func TestNamingRefsExist(t *testing.T) {
	root := filepath.Join("..", "..")
	tokenRE := regexp.MustCompile(`\bTest[A-Z][A-Za-z0-9_]*`)

	var refFiles []string
	for _, pat := range []string{".github/workflows/*.yml", ".github/workflows/*.yaml", "Makefile", "scripts/*.sh", "scripts/*/*.sh"} {
		m, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pat)))
		require.NoError(t, err)
		refFiles = append(refFiles, m...)
	}
	type ref struct{ file, token string }
	var refs []ref
	for _, p := range refFiles {
		b, err := os.ReadFile(p)
		require.NoError(t, err, namingRel(root, p))
		for _, tok := range tokenRE.FindAllString(string(b), -1) {
			refs = append(refs, ref{namingRel(root, p), tok})
		}
	}
	require.NotEmpty(t, refs, "no Test name in the workflows, the Makefile or the scripts")

	skip := map[string]bool{".git": true, "node_modules": true, "dist": true, "tools": true, "testdata": true}
	fset := token.NewFileSet()
	var names []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != root && skip[d.Name()] {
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

	exists := func(tok string) bool {
		i := sort.SearchStrings(names, tok)
		return i < len(names) && strings.HasPrefix(names[i], tok)
	}
	var missing []string
	for _, r := range refs {
		if r.token != "TestX" && !exists(r.token) {
			missing = append(missing, r.file+": "+r.token)
		}
	}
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
