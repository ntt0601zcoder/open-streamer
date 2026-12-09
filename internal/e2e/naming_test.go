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
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The naming guards: no declared name of the package carries a milestone
// prefix, and every Test name that CI, the Makefile and the scripts select
// names a test of the repository (or prefixes one), since go test -run
// passes when its pattern matches nothing.

// TestNamingNoMilestoneIdentifiers fails on any function, method, type,
// const or var of the package, at any depth, whose name starts with a
// milestone: m or M, a number, an optional letter and number, then a
// capital, an underscore or the end, optionally after Test, Benchmark or
// test. M3U8 is a format, not a milestone.
func TestNamingNoMilestoneIdentifiers(t *testing.T) {
	milestone := regexp.MustCompile(`^(Test|Benchmark|test)?[mM][0-9]+[a-z]?[0-9]*[a-z]?([A-Z_]|$)`)
	prefix := regexp.MustCompile(`^(Test|Benchmark|test)?`)
	isMilestone := func(name string) bool {
		rest := prefix.ReplaceAllString(name, "")
		return milestone.MatchString(name) && !strings.HasPrefix(rest, "m3u8") && !strings.HasPrefix(rest, "M3U8")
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
