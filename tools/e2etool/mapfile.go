package main

import (
	"bufio"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Row is one line of the map: a unit of the base and where it goes.
type Row struct{ OldFile, OldName, Kind, NewFile, NewName string }

// Map is the parsed map. Ident is keyed by the bare identifier (a method
// row gives its receiver's and its own bare names separately); Tests holds
// old → new Test and Benchmark names.
type Map struct {
	Rows  []Row
	Ident map[string]string
	Tests map[string]string
}

// kinds a row may carry.
var kinds = map[string]bool{"func": true, "method": true, "type": true, "const": true, "var": true, "local": true}

// LoadMap reads the map file at path.
func LoadMap(path string) (*Map, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("map: %w", pathless(err))
	}
	defer f.Close()
	return ParseMap(f)
}

// ParseMap parses a map: tab-separated rows, lines starting with # skipped.
func ParseMap(r io.Reader) (*Map, error) {
	m := &Map{Ident: map[string]string{}, Tests: map[string]string{}}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	n := 0
	for sc.Scan() {
		n++
		line := sc.Text()
		if strings.TrimSpace(line) == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 5 {
			return nil, fmt.Errorf("map: line %d: %d fields, want 5", n, len(f))
		}
		row := Row{f[0], f[1], f[2], f[3], f[4]}
		if !kinds[row.Kind] {
			return nil, fmt.Errorf("map: line %d: unknown kind %q", n, row.Kind)
		}
		oldRecv, oldBare := splitName(row.OldName)
		newRecv, newBare := splitName(row.NewName)
		if (row.Kind == "method") != (oldRecv != "") || (oldRecv == "") != (newRecv == "") {
			return nil, fmt.Errorf("map: line %d: %s: a method row names Recv.name on both sides, no other row does", n, row.OldName)
		}
		if err := m.addIdent(oldBare, newBare); err != nil {
			return nil, fmt.Errorf("map: line %d: %w", n, err)
		}
		if oldRecv != "" {
			if err := m.addIdent(oldRecv, newRecv); err != nil {
				return nil, fmt.Errorf("map: line %d: %w", n, err)
			}
		}
		if row.Kind == "func" && isTestName(oldBare) {
			m.Tests[oldBare] = newBare
		}
		m.Rows = append(m.Rows, row)
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("map: %w", err)
	}
	return m, nil
}

func (m *Map) addIdent(old, nw string) error {
	if prev, ok := m.Ident[old]; ok && prev != nw {
		return fmt.Errorf("%s maps to both %s and %s", old, prev, nw)
	}
	m.Ident[old] = nw
	return nil
}

// renames is Ident without the names that stay.
func (m *Map) renames() map[string]string {
	out := map[string]string{}
	for o, n := range m.Ident {
		if o != n {
			out[o] = n
		}
	}
	return out
}

// testRenames is Tests without the names that stay.
func (m *Map) testRenames() map[string]string {
	out := map[string]string{}
	for o, n := range m.Tests {
		if o != n {
			out[o] = n
		}
	}
	return out
}

// splitName splits "Recv.name" into its two parts; a plain name has no receiver.
func splitName(s string) (recv, name string) {
	if i := strings.IndexByte(s, '.'); i >= 0 {
		return s[:i], s[i+1:]
	}
	return "", s
}

// isTestName reports whether name is what go test runs as a test or benchmark.
func isTestName(name string) bool {
	for _, p := range []string{"Test", "Benchmark"} {
		if strings.HasPrefix(name, p) {
			rest := name[len(p):]
			return rest == "" || !(rest[0] >= 'a' && rest[0] <= 'z')
		}
	}
	return false
}

// CheckOptions widens Check to the repository: Repo is its root, Extra are
// further new Test names (outside the map) that must not exist there.
type CheckOptions struct {
	Repo  string
	Extra []string
}

// Check verifies that m covers dir exactly and that its new names are free.
func Check(m *Map, dir string, o CheckOptions) (string, error) {
	pkg, err := loadPkg(dir)
	if err != nil {
		return "", err
	}
	var errs []string
	add := func(format string, a ...any) { errs = append(errs, fmt.Sprintf(format, a...)) }

	units := map[string]*Unit{}
	for _, u := range pkg.Units() {
		units[u.File+"\x00"+u.Name] = u
	}
	seen := map[string]bool{}
	nunits := 0
	for _, r := range m.Rows {
		key := r.OldFile + "\x00" + r.OldName
		if seen[key] {
			add("row %s %s: listed twice", r.OldFile, r.OldName)
			continue
		}
		seen[key] = true
		if r.Kind == "local" {
			f := pkg.Files[r.OldFile]
			if f == nil || !f.declaresLocal(r.OldName) {
				add("row %s %s: no local of that name in a function body", r.OldFile, r.OldName)
			}
			continue
		}
		u := units[key]
		if u == nil {
			add("row %s %s: no such unit", r.OldFile, r.OldName)
			continue
		}
		nunits++
		if u.Kind != r.Kind {
			add("row %s %s: kind %s, the unit is a %s", r.OldFile, r.OldName, r.Kind, u.Kind)
		}
	}
	for _, u := range pkg.Units() {
		if !seen[u.File+"\x00"+u.Name] {
			add("unit %s %s (%s): no row", u.File, u.Name, u.Kind)
		}
	}

	// New names: free, not predeclared, not keywords, one per old name.
	used := pkg.Idents()
	byNew := map[string][]string{}
	for o, n := range m.Ident {
		if o == n {
			continue
		}
		byNew[n] = append(byNew[n], o)
		switch {
		case token.Lookup(n).IsKeyword():
			add("new name %s (for %s) is a keyword", n, o)
		case types.Universe.Lookup(n) != nil:
			add("new name %s (for %s) is predeclared", n, o)
		case used[n]:
			add("new name %s (for %s) is already an identifier in the package", n, o)
		case !token.IsIdentifier(n):
			add("new name %q (for %s) is no identifier", n, o)
		}
	}
	for n, olds := range byNew {
		if len(olds) > 1 {
			sort.Strings(olds)
			add("new name %s is given to %s", n, strings.Join(olds, ", "))
		}
	}
	newKeys := map[string]string{}
	for _, r := range m.Rows {
		if r.Kind == "local" {
			continue
		}
		// One old name in two files (build-tagged twins) keeps one new name.
		if prev, ok := newKeys[r.NewName]; ok && prev != r.OldName {
			add("new name %s is given to %s and %s", r.NewName, prev, r.OldName)
		}
		newKeys[r.NewName] = r.OldName
	}

	if o.Repo != "" {
		errs = append(errs, checkRepo(m, dir, o)...)
	}
	if len(errs) > 0 {
		sort.Strings(errs)
		return "", errors.New("map drift:\n" + strings.Join(errs, "\n"))
	}
	return fmt.Sprintf("map ok: %d rows, %d units, %d renames", len(m.Rows), nunits, len(m.renames())), nil
}

// checkRepo reports every new Test or Benchmark name of the map (and every
// extra name) that a test of another package already declares.
func checkRepo(m *Map, dir string, o CheckOptions) []string {
	want := map[string]bool{}
	for _, r := range m.Rows {
		if r.Kind == "func" && isTestName(r.NewName) && r.NewName != "TestMain" {
			want[r.NewName] = true
		}
	}
	for _, n := range o.Extra {
		want[n] = true
	}
	absDir, _ := filepath.Abs(dir)
	var errs []string
	skip := map[string]bool{".git": true, "node_modules": true, "dist": true, "tools": true, "testdata": true}
	err := filepath.WalkDir(o.Repo, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != o.Repo && skip[d.Name()] {
				return filepath.SkipDir
			}
			if a, _ := filepath.Abs(p); a == absDir {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(o.Repo, p)
		rel = filepath.ToSlash(rel)
		f, err := parser.ParseFile(token.NewFileSet(), p, nil, parser.SkipObjectResolution)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s: does not parse", rel))
			return nil
		}
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Recv == nil && want[fd.Name.Name] {
				errs = append(errs, fmt.Sprintf("new test name %s is a test of %s", fd.Name.Name, rel))
			}
		}
		return nil
	})
	if err != nil {
		errs = append(errs, fmt.Sprintf("walk the repository: %v", pathless(err)))
	}
	return errs
}

// pathless is err without the path an fs error carries.
func pathless(err error) error {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return fmt.Errorf("%s %s: %w", pe.Op, filepath.Base(pe.Path), pe.Err)
	}
	var le *os.LinkError
	if errors.As(err, &le) {
		return fmt.Errorf("%s %s: %w", le.Op, filepath.Base(le.New), le.Err)
	}
	return err
}
