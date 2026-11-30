package ingest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// devNames are the identifiers of the local file forms (R-V7).
var devNames = map[string]bool{"ParseDev": true, "OpenDev": true}

// devPaths are ingest's internal functions whose last argument, files, admits the local file forms: a call of one
// with a literal true is ParseDev's or OpenDev's path.
var devPaths = map[string]bool{"parseURL": true, "parseInput": true, "openInput": true}

// devCall reports whether n is a call of a devPaths function whose last argument is the literal true.
func devCall(n ast.Node) bool {
	c, ok := n.(*ast.CallExpr)
	if !ok || len(c.Args) == 0 {
		return false
	}
	fn, ok := c.Fun.(*ast.Ident)
	if !ok || !devPaths[fn.Name] {
		return false
	}
	last, ok := c.Args[len(c.Args)-1].(*ast.Ident)
	return ok && last.Name == "true"
}

// moduleRoot returns the directory of the go.mod above the working directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "no go.mod above the working directory")
		dir = parent
	}
}

// devRefs counts the identifiers named ParseDev or OpenDev, and the calls of parseURL, parseInput and openInput with
// files true, in every non-test .go file under root, by the file's slash path relative to root. It skips what the go tool skips (testdata, and directories starting with "." or
// "_") and any directory that holds a module of its own.
func devRefs(t *testing.T, root string) map[string]int {
	t.Helper()
	refs := map[string]int{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if path == root {
				return nil
			}
			if name == "testdata" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && devNames[id.Name] || devCall(n) {
				refs[filepath.ToSlash(rel)]++
			}
			return true
		})
		return nil
	})
	require.NoError(t, err)
	return refs
}

// devAllowed reports whether a non-test file may reference ParseDev or OpenDev: their declaration, and osdev.
func devAllowed(rel string) bool {
	return rel == "internal/ingest/dev.go" || strings.HasPrefix(rel, "cmd/osdev/")
}

// ParseDev and OpenDev read local files for osdev and the harnesses only (R-V7): over every non-test Go file of the
// module, nothing but their declaration and cmd/osdev names them. A package a later milestone adds is covered.
func TestDevOnlyInTools(t *testing.T) {
	refs := devRefs(t, moduleRoot(t))
	for rel, n := range refs {
		assert.True(t, devAllowed(rel), "%s names ParseDev or OpenDev %d times: only cmd/osdev may read local files", rel, n)
	}
	// The walk sees what it must: the declarations and osdev's uses.
	assert.Equal(t, 4, refs["internal/ingest/dev.go"], "the two declarations, and their calls with files true")
	assert.Positive(t, refs["cmd/osdev/main.go"], "osdev reads local files")
}

// devRefs counts every reference, a bare one inside package ingest too, and the rule refuses a stray one.
func TestDevRefsFindsStrays(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(src), 0o600))
	}
	write("go.mod", "module x\n")
	write("internal/a/a.go", "package a\n\nimport \"x/internal/ingest\"\n\nvar _ = ingest.ParseDev\n")
	write("internal/ingest/b.go", "package ingest\n\nvar _ = OpenDev\n")
	write("internal/ingest/e.go", "package ingest\n\nvar _, _ = parseURL(u, true)\nvar _, _ = parseURL(u, false)\n"+
		"var _, _ = parseInput(in, files)\nfunc f() { _, _ = openInput(ctx, in, env, true) }\n")
	write("internal/a/a_test.go", "package a\n\nvar _ = ingest.OpenDev\n")
	write("internal/a/testdata/c.go", "package c\n\nvar _ = ingest.OpenDev\n")
	write("other/go.mod", "module y\n")
	write("other/d.go", "package d\n\nvar _ = ingest.OpenDev\n")
	write("cmd/osdev/main.go", "package main\n\nvar _ = ingest.ParseDev\n")
	refs := devRefs(t, root)
	assert.Equal(t, map[string]int{
		"internal/a/a.go": 1, "internal/ingest/b.go": 1, "internal/ingest/e.go": 2, "cmd/osdev/main.go": 1,
	}, refs)
	assert.False(t, devAllowed("internal/a/a.go"))
	assert.False(t, devAllowed("internal/ingest/b.go"))
	assert.True(t, devAllowed("cmd/osdev/main.go"))
}
