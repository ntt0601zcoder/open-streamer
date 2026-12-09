package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// AuditOptions are audit's inputs: the base and head package directories,
// the output directory for the inventories, -partial (a unit may still be
// in its old file) and the files whose units are new by design.
type AuditOptions struct {
	Base, Head, Out string
	Partial         bool
	AllowNew        []string
}

// Audit proves that every base unit is in the head, token for token, with
// the same build line and import bindings, and that the inventories of
// checks are identical. Its last line is "audit: identical" when ok.
func Audit(m *Map, o AuditOptions, w io.Writer) (bool, error) {
	head, err := loadPkg(o.Head) // first: its module resolves the import names
	if err != nil {
		return false, fmt.Errorf("audit: head: %w", err)
	}
	base, err := loadPkg(o.Base)
	if err != nil {
		return false, fmt.Errorf("audit: base: %w", err)
	}
	allow := map[string]bool{}
	for _, f := range o.AllowNew {
		allow[f] = true
	}
	rows := map[string]Row{}
	for _, r := range m.Rows {
		if r.Kind != "local" {
			rows[r.OldFile+"\x00"+r.OldName] = r
		}
	}
	byName := map[string][]*Unit{}
	for _, u := range head.Units() {
		if !allow[u.File] {
			byName[u.Name] = append(byName[u.Name], u)
		}
	}
	var diffs []string
	add := func(format string, a ...any) { diffs = append(diffs, fmt.Sprintf(format, a...)) }
	matched := map[*Unit]bool{}
	for _, bu := range base.Units() {
		r, ok := rows[bu.File+"\x00"+bu.Name]
		if !ok {
			add("unmapped: %s in %s (base)", bu.Name, bu.File)
			continue
		}
		cands := byName[r.NewName]
		pick := func(files ...string) []*Unit {
			var out []*Unit
			for _, c := range cands {
				for _, f := range files {
					if c.File == f {
						out = append(out, c)
						break
					}
				}
			}
			return out
		}
		want := []string{r.NewFile}
		if o.Partial {
			want = append(want, r.OldFile)
		}
		// Build-tagged twins share a name: each is matched by its file.
		var hu *Unit
		if in := pick(want...); len(in) == 1 {
			hu = in[0]
		} else if len(in) == 0 && len(cands) == 1 {
			hu = cands[0]
		} else if old := pick(r.OldFile); len(in) == 0 && len(old) == 1 {
			hu = old[0]
		}
		if hu == nil && len(cands) > 0 {
			var fs []string
			for _, c := range cands {
				fs = append(fs, c.File)
				matched[c] = true
			}
			add("duplicate: %s in %s", r.NewName, strings.Join(fs, ", "))
			continue
		}
		if hu == nil || matched[hu] {
			add("missing: %s (base %s in %s, want %s)", r.NewName, r.OldName, r.OldFile, r.NewFile)
			continue
		}
		matched[hu] = true
		if hu.File != r.NewFile && (!o.Partial || hu.File != r.OldFile) {
			add("wrong file: %s in %s (want %s)", r.NewName, hu.File, r.NewFile)
		}
		if hu.Kind != bu.Kind {
			add("kind: %s is a %s at base, a %s at head", r.NewName, bu.Kind, hu.Kind)
		}
		bt, ht := unitToks(base.Files[bu.File], bu, m), unitToks(head.Files[hu.File], hu, nil)
		if i := firstDiff(bt, ht); i >= 0 {
			add("changed: %s in %s (base %s in %s): token %d: base %s, head %s", r.NewName, hu.File, r.OldName, r.OldFile, i, tokAt(bt, i), tokAt(ht, i))
		}
		if b, h := base.Files[bu.File].Build, head.Files[hu.File].Build; b != h {
			add("build line: %s: base %q, head %q", r.NewName, b, h)
		}
		if b, h := base.Files[bu.File].Builds, head.Files[hu.File].Builds; b != h {
			add("build: %s: base %s, head %s", r.NewName, b, h)
		}
		if b, h := base.Files[bu.File].AST.Name.Name, head.Files[hu.File].AST.Name.Name; b != h {
			add("package: %s: base %q, head %q", r.NewName, b, h)
		}
		for _, n := range unionKeys(bu.Pairs, hu.Pairs) {
			if bu.Pairs[n] != hu.Pairs[n] {
				add("imports: %s: %s is %q at base, %q at head", r.NewName, n, bu.Pairs[n], hu.Pairs[n])
			}
		}
	}
	for _, hu := range head.Units() {
		if !allow[hu.File] && !matched[hu] {
			add("added: %s in %s", hu.Name, hu.File)
		}
	}
	var news []string
	for _, n := range head.Names {
		if allow[n] {
			for _, u := range head.Units() {
				if u.File == n {
					news = append(news, fmt.Sprintf("new: %s in %s", u.Name, n))
				}
			}
			for _, d := range allowNewRefusals(head.Files[n]) {
				add("%s", d)
			}
		}
	}

	invBase, _ := inventory(base, m, nil)
	invHead, totals := inventory(head, nil, allow)
	if err := os.MkdirAll(o.Out, 0o755); err != nil {
		return false, fmt.Errorf("audit: %w", pathless(err))
	}
	for name, s := range map[string]string{"inventory-base.txt": invBase, "inventory-head.txt": invHead} {
		if err := os.WriteFile(filepath.Join(o.Out, name), []byte(s), 0o644); err != nil {
			return false, fmt.Errorf("audit: %w", pathless(err))
		}
	}
	diffs = append(diffs, lineDiff(invBase, invHead)...)

	for _, d := range diffs {
		fmt.Fprintln(w, d)
	}
	for _, n := range news {
		fmt.Fprintln(w, n)
	}
	fmt.Fprintln(w, totals)
	if len(diffs) > 0 {
		fmt.Fprintf(w, "audit: %d differences\n", len(diffs))
		return false, nil
	}
	fmt.Fprintln(w, "audit: identical")
	return true, nil
}

// allowNewRefusals lists what an -allow-new file may not hold: anything
// that runs before the tests or changes the package's behaviour. An init
// func, a blank or dot import, and a package-level var whose value is not
// static (literals, names, selectors, operators and composite literals of
// those, or regexp.MustCompile of a string literal) are refused.
func allowNewRefusals(f *SrcFile) []string {
	var out []string
	for _, is := range f.Imports {
		if is.Name == "_" || is.Name == "." {
			out = append(out, fmt.Sprintf("allow-new: %s imports %q for its side effects", f.Name, is.Path))
		}
	}
	for _, d := range f.AST.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name == "init" {
				out = append(out, fmt.Sprintf("allow-new: %s declares an init func", f.Name))
			}
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, sp := range d.Specs {
				vs := sp.(*ast.ValueSpec)
				for i, v := range vs.Values {
					if !staticExpr(v) {
						name := vs.Names[min(i, len(vs.Names)-1)].Name
						out = append(out, fmt.Sprintf("allow-new: %s: var %s is computed at package init", f.Name, name))
					}
				}
			}
		}
	}
	return out
}

func staticExpr(e ast.Expr) bool {
	switch e := e.(type) {
	case *ast.BasicLit, *ast.Ident:
		return true
	case *ast.SelectorExpr:
		_, ok := e.X.(*ast.Ident)
		return ok
	case *ast.ParenExpr:
		return staticExpr(e.X)
	case *ast.UnaryExpr:
		return e.Op != token.ARROW && staticExpr(e.X)
	case *ast.BinaryExpr:
		return staticExpr(e.X) && staticExpr(e.Y)
	case *ast.KeyValueExpr:
		return staticExpr(e.Key) && staticExpr(e.Value)
	case *ast.CompositeLit:
		for _, el := range e.Elts {
			if !staticExpr(el) {
				return false
			}
		}
		return true
	case *ast.CallExpr:
		se, ok := e.Fun.(*ast.SelectorExpr)
		if !ok || len(e.Args) != 1 {
			return false
		}
		x, ok := se.X.(*ast.Ident)
		lit, isLit := e.Args[0].(*ast.BasicLit)
		return ok && x.Name == "regexp" && (se.Sel.Name == "MustCompile" || se.Sel.Name == "MustCompilePOSIX") &&
			isLit && lit.Kind == token.STRING
	}
	return false
}

// unitToks is a unit's tokens: its keyword for a spec, then its code. A
// const spec of a group whose values depend on their place (iota, or a
// spec without values) also carries its index in the group and, when it
// has no values, the type and values it repeats: a reorder changes them.
// Other groups carry no index, so a move may split them.
func unitToks(f *SrcFile, u *Unit, m *Map) []Tok {
	var out []Tok
	if u.Keyword != token.ILLEGAL {
		out = append(out, Tok{u.Keyword, u.Keyword.String()})
	}
	out = append(out, constContext(f, u, m)...)
	return append(out, UnitTokens(f.Src, u.CodeStart, u.CodeEnd, m)...)
}

func constContext(f *SrcFile, u *Unit, m *Map) []Tok {
	g, ok := u.Chunk.Decl.(*ast.GenDecl)
	if !ok || g.Tok != token.CONST || !g.Lparen.IsValid() {
		return nil
	}
	dependent := false
	for _, sp := range g.Specs {
		vs := sp.(*ast.ValueSpec)
		if len(vs.Values) == 0 {
			dependent = true
		}
		ast.Inspect(vs, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && id.Name == "iota" {
				dependent = true
			}
			return !dependent
		})
	}
	if !dependent {
		return nil
	}
	for i, sp := range g.Specs {
		if sp != u.Spec {
			continue
		}
		out := []Tok{{token.INT, fmt.Sprintf("#%d", i)}}
		if len(sp.(*ast.ValueSpec).Values) > 0 {
			return out
		}
		for j := i - 1; j >= 0; j-- {
			p := g.Specs[j].(*ast.ValueSpec)
			if len(p.Values) == 0 {
				continue
			}
			start := p.Values[0].Pos()
			if p.Type != nil {
				start = p.Type.Pos()
			}
			return append(out, UnitTokens(f.Src, f.off(start), f.off(p.End()), m)...)
		}
		return out
	}
	return nil
}

func firstDiff(a, b []Tok) int {
	for i := 0; i < len(a) || i < len(b); i++ {
		if i >= len(a) || i >= len(b) || a[i] != b[i] {
			return i
		}
	}
	return -1
}

func tokAt(t []Tok, i int) string {
	if i >= len(t) {
		return "(end)"
	}
	return strconv.Quote(t[i].Lit)
}

func unionKeys(a, b map[string]string) []string {
	var out []string
	for k := range a {
		out = append(out, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}

// lineDiff reports the inventory lines one side has and the other lacks.
func lineDiff(base, head string) []string {
	if base == head {
		return nil
	}
	count := func(s string) map[string]int {
		c := map[string]int{}
		for _, l := range strings.Split(s, "\n") {
			c[l]++
		}
		return c
	}
	bc, hc := count(base), count(head)
	var out []string
	report := func(text, side string, mine, theirs map[string]int) {
		done := map[string]bool{}
		for _, l := range strings.Split(text, "\n") {
			if !done[l] {
				done[l] = true
				for i := theirs[l]; i < mine[l]; i++ {
					out = append(out, "inventory: "+side+" only: "+l)
				}
			}
		}
	}
	report(base, "base", bc, hc)
	report(head, "head", hc, bc)
	if len(out) == 0 {
		out = append(out, "inventory: same lines in another order")
	}
	return out
}

var envRE = regexp.MustCompile(`OS_[A-Z0-9_]+`)

// assertionSels are the testing.TB methods counted as checks.
var assertionSels = map[string]bool{
	"Error": true, "Errorf": true, "Fatal": true, "Fatalf": true, "Skip": true, "Skipf": true,
	"Fail": false, "FailNow": false, "SkipNow": false, // false: called without arguments
}

type unitInv struct {
	name     string
	idents   map[string]bool
	counts   map[string]int
	subtests []string
}

// inventory lists, per top-level Test and Benchmark, its subtests and the
// assertion calls of the Test and every unit it reaches (by identifier
// name), then the Test names and the OS_ variables named in strings. With
// m, base names are mapped. The second result is a one-line total.
func inventory(p *Pkg, m *Map, skip map[string]bool) (string, string) {
	mapName := func(s string) string {
		if m == nil {
			return s
		}
		if n, ok := m.Ident[s]; ok {
			return n
		}
		return s
	}
	var invs []*unitInv
	byBare := map[string][]*unitInv{}
	env := map[string]bool{}
	var tests []*unitInv
	for _, n := range p.Names {
		if skip[n] {
			continue
		}
		f := p.Files[n]
		for _, c := range f.Chunks {
			for _, u := range c.Units {
				ui := &unitInv{name: mapName(u.Bare), idents: map[string]bool{}, counts: map[string]int{}}
				for _, t := range unitToks(f, u, m) {
					switch t.Tok {
					case token.IDENT:
						ui.idents[t.Lit] = true
					case token.STRING:
						for _, e := range envRE.FindAllString(t.Lit, -1) {
							env[e] = true
						}
					}
				}
				var node ast.Node = c.Decl
				if u.Spec != nil {
					node = u.Spec
				}
				countChecks(f, node, m, ui)
				invs = append(invs, ui)
				byBare[ui.name] = append(byBare[ui.name], ui)
				if u.Kind == "func" && isTestName(ui.name) {
					tests = append(tests, ui)
				}
			}
		}
	}
	sort.Slice(tests, func(i, j int) bool { return tests[i].name < tests[j].name })
	var b strings.Builder
	var names []string
	nsub, ncalls := 0, 0
	for _, t := range tests {
		names = append(names, t.name)
		seen := map[*unitInv]bool{t: true}
		queue := []*unitInv{t}
		counts := map[string]int{}
		var subs []string
		for len(queue) > 0 {
			u := queue[0]
			queue = queue[1:]
			for k, v := range u.counts {
				counts[k] += v
			}
			subs = append(subs, u.subtests...)
			for id := range u.idents {
				for _, v := range byBare[id] {
					if !seen[v] {
						seen[v] = true
						queue = append(queue, v)
					}
				}
			}
		}
		sort.Strings(subs)
		b.WriteString(t.name)
		if len(subs) > 0 {
			b.WriteString(" subtests=" + strings.Join(subs, ","))
		}
		keys := make([]string, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(&b, " %s=%d", k, counts[k])
			ncalls += counts[k]
		}
		nsub += len(subs)
		b.WriteString("\n")
	}
	b.WriteString("tests: " + strings.Join(names, " ") + "\n")
	var envs []string
	for e := range env {
		envs = append(envs, e)
	}
	sort.Strings(envs)
	b.WriteString("env: " + strings.Join(envs, " ") + "\n")
	return b.String(), fmt.Sprintf("inventory: %d tests, %d subtests, %d assertion calls", len(tests), nsub, ncalls)
}

func countChecks(f *SrcFile, node ast.Node, m *Map, ui *unitInv) {
	ast.Inspect(node, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		se, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		x, ok := se.X.(*ast.Ident)
		if !ok {
			return true
		}
		sel := se.Sel.Name
		switch {
		case (x.Name == "assert" || x.Name == "require") && x.Obj == nil: //nolint:staticcheck // file-scope resolution
			ui.counts[x.Name+"."+sel]++
		case sel == "Run" && len(call.Args) == 2 && testingParam(x):
			toks := UnitTokens(f.Src, f.off(call.Args[0].Pos()), f.off(call.Args[0].End()), m)
			name := ""
			if len(toks) == 1 && toks[0].Tok == token.STRING {
				if s, err := strconv.Unquote(toks[0].Lit); err == nil {
					name = s
				}
			}
			if name == "" {
				for _, t := range toks {
					name += t.Lit
				}
			}
			ui.subtests = append(ui.subtests, name)
		default:
			if withArgs, ok := assertionSels[sel]; ok && withArgs == (len(call.Args) > 0) {
				ui.counts["t."+sel]++
			}
		}
		return true
	})
}

// testingParam reports whether x names a parameter declared as
// *testing.T or *testing.B (the parser's resolution within the file): the
// receiver of a subtest's Run. The rule is syntactic and the same at base
// and head; a Run on anything else (a packager's Run, say) is no subtest.
func testingParam(x *ast.Ident) bool {
	if x.Obj == nil { //nolint:staticcheck // file-scope resolution
		return false
	}
	fd, ok := x.Obj.Decl.(*ast.Field) //nolint:staticcheck // file-scope resolution
	if !ok {
		return false
	}
	st, ok := fd.Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	se, ok := st.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	pkg, ok := se.X.(*ast.Ident)
	return ok && pkg.Name == "testing" && (se.Sel.Name == "T" || se.Sel.Name == "B")
}
