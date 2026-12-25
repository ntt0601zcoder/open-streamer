package docs_test

// The checks of the command-line reference, reference/cli.md (M6c Task 13,
// R-DC3). Each compares what the page lists with what the Go sources of
// cmd/ define, so a stale row fails as a missing one does:
//
//   - the "##" headings that are one code span are the binaries: the
//     directories under cmd/;
//   - the first cells "`-name`" of the tables below a binary's "##" (its
//     "###" subsections included) are its flags, one row for each
//     definition: a flag that two flag sets define has two rows (C19);
//   - the "###" headings "`<binary> <sub>`" below a binary's "##" are its
//     subcommands.

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// cliPage is the command-line reference, relative to docs/.
const cliPage = "reference/cli.md"

// cliDir is the directory whose subdirectories are the binaries, relative
// to the repository's root.
const cliDir = "cmd"

// cliHelperDir is the one package outside cmd/ that may import package
// flag, and cliHelperImport its import path: internal/cliflag makes and
// parses the tools' flag sets (NewFlagSet, Parse) and defines no flag, which
// cliImportProblems checks.
const (
	cliHelperDir    = "internal/cliflag"
	cliHelperImport = "github.com/ntt0601zcoder/open-streamer/v2/" + cliHelperDir
)

// The methods of a flag.FlagSet (and the functions of package flag, which
// define on its default set) that define a flag, by the place of the
// flag's name among their arguments. TextVar takes it second (C19).
var (
	cliNameFirst  = []string{"String", "Bool", "Int", "Int64", "Uint", "Uint64", "Float64", "Duration", "Func", "BoolFunc"}
	cliNameSecond = []string{"StringVar", "BoolVar", "IntVar", "Int64Var", "UintVar", "Uint64Var", "Float64Var", "DurationVar", "Var", "TextVar"}
)

// cliFlagCellRE is a table's first cell that names a flag: one code span
// holding a dash and a name, such as "`-config`".
var cliFlagCellRE = regexp.MustCompile("^`(-[^`\\s]+)`$")

// cliScan is what the Go sources of the binaries define.
type cliScan struct {
	binaries    []string            // the directories under cmd/ that hold Go files, sorted
	flags       map[string][]string // binary → "-name", once for each definition, sorted
	subcommands map[string][]string // binary → subcommand, once each, sorted
	problems    []string            // what the scan could not read
}

// cliScanFiles reads files, the Go sources under cmd/, keyed by the
// directory below cmd/ that each is in. It finds:
//
//   - each flag a flag set defines: a call of a method of cliNameFirst or
//     cliNameSecond on a flag set, or of the function of package flag of
//     that name, with the name as a string literal, as "-name";
//   - each string literal compared (== or !=) with, or a case of a switch
//     on, os.Args[1] or args[0]: one starting with "-" is a flag, as for
//     ostranscoder, which has no flag set; any other is a subcommand. Each
//     such literal counts once per binary, however many comparisons it has.
//
// A flag set is a call of flag.NewFlagSet, of cliflag.NewFlagSet or of a
// maker (a function
// declaration of the binary, not a method, whose one result is a
// *flag.FlagSet), flag.CommandLine, or a variable that holds one: one
// assigned a flag set, declared as a *flag.FlagSet, or a parameter of that
// type. The scan follows a flag set where it is the receiver of a call or
// a selector, assigned to a variable, returned by a maker's own body
// (outside any function literal), passed where a function declaration of
// the binary of that name takes a *flag.FlagSet, passed first to
// cliflag.Parse, or compared with == or !=. Anything else is a problem, so
// that a flag the scan misses cannot pass undocumented:
//
//   - a flag set anywhere else, such as in a field, a composite literal or
//     the result of a method, of a function literal or of a function with
//     two results;
//   - the type flag.FlagSet anywhere but in a variable's declared type, a
//     parameter or a maker's result, with or without the "*";
//   - a maker, flag.NewFlagSet, cliflag.NewFlagSet or a defining method
//     that is not called;
//   - a flag name that is not a string literal;
//   - a dot import of package flag.
//
// Every flag set lives in cmd/: cliImportProblems checks that no other
// package imports flag, but internal/cliflag, which defines no flag.
func cliScanFiles(files []goFile) cliScan {
	s := cliScan{flags: map[string][]string{}, subcommands: map[string][]string{}}
	byBinary := map[string][]goFile{}
	for _, f := range files {
		parts := strings.Split(f.path, "/")
		if len(parts) < 3 || parts[0] != cliDir {
			s.problems = append(s.problems, f.path+": not in a directory under "+cliDir)
			continue
		}
		byBinary[parts[1]] = append(byBinary[parts[1]], f)
	}
	s.binaries = slices.Sorted(maps.Keys(byBinary))
	for _, bin := range s.binaries {
		bs := cliNewBinaryScan(byBinary[bin])
		for _, f := range byBinary[bin] {
			bs.file(f)
		}
		s.flags[bin] = append(bs.flags, slices.Collect(maps.Keys(bs.args))...)
		slices.Sort(s.flags[bin])
		s.subcommands[bin] = slices.Sorted(maps.Keys(bs.subs))
		s.problems = append(s.problems, bs.problems...)
	}
	return s
}

// cliImportProblems names each of files that imports package flag: a
// package outside cmd/ could define flags on a set that the scan of cmd/
// never sees. A file of cliHelperDir may import it, and is named instead
// for each mention of a defining method or function, or of
// flag.CommandLine, whether called or not. The rule matches the selector's
// name on any receiver, so it also names a method of another type that
// shares a defining name, such as a strings.Builder's String.
func cliImportProblems(files []goFile) []string {
	var out []string
	for _, f := range files {
		if f.dir() == cliHelperDir {
			ast.Inspect(f.ast, func(n ast.Node) bool {
				if sel, ok := n.(*ast.SelectorExpr); ok && (cliDefines(sel.Sel.Name) || sel.Sel.Name == "CommandLine") {
					out = append(out, f.at(sel.Pos())+": "+cliHelperDir+" mentions "+sel.Sel.Name+
						": it may make and parse flag sets, never define a flag (the rule matches the name "+sel.Sel.Name+
						" on any receiver, a strings.Builder's String included: keep such calls out of "+cliHelperDir+")")
				}
				return true
			})
			continue
		}
		for _, imp := range f.ast.Imports {
			if p, err := strconv.Unquote(imp.Path.Value); err == nil && p == "flag" {
				out = append(out, f.at(imp.Pos())+": imports package flag outside "+cliDir+"/, where the scan of the flags does not look")
			}
		}
	}
	return out
}

// cliBinaryScan is the scan of one binary's files.
type cliBinaryScan struct {
	makers    map[string]bool   // the binary's makers
	setParams map[string][]bool // a function or method of the binary → whether each parameter is a *flag.FlagSet
	top       map[string]bool   // the variables of the top level that hold a flag set, in any file
	helper    string            // the name the file being read imports cliHelperImport under, or ""
	flags     []string          // the flags of flag sets, once for each definition
	args      map[string]bool   // the flags compared with os.Args[1] or args[0]
	subs      map[string]bool   // the subcommands
	problems  []string
}

// cliNewBinaryScan prepares the scan of one binary's files: its makers,
// the functions that take a flag set, and its variables of the top level
// that hold one.
func cliNewBinaryScan(files []goFile) *cliBinaryScan {
	bs := &cliBinaryScan{
		makers: map[string]bool{}, setParams: map[string][]bool{}, top: map[string]bool{},
		args: map[string]bool{}, subs: map[string]bool{},
	}
	for _, f := range files {
		pkg := cliFlagImport(f.ast)
		for _, d := range f.ast.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			if cliIsMaker(fd, pkg) {
				bs.makers[fd.Name.Name] = true
			}
			var ps []bool
			for _, field := range fd.Type.Params.List {
				for range max(len(field.Names), 1) {
					ps = append(ps, cliIsFlagSetType(field.Type, pkg))
				}
			}
			if slices.Contains(ps, true) {
				bs.setParams[fd.Name.Name] = ps
			}
		}
	}
	// A variable of the top level may be assigned another one declared
	// later, or in another file: repeat until no variable is added.
	for changed := true; changed; {
		changed = false
		for _, f := range files {
			pkg := cliFlagImport(f.ast)
			bs.helper = cliHelperImportName(f.ast)
			for _, d := range f.ast.Decls {
				gd, ok := d.(*ast.GenDecl)
				if !ok || gd.Tok != token.VAR {
					continue
				}
				for _, sp := range gd.Specs {
					vs, ok := sp.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for i, n := range vs.Names {
						typed := vs.Type != nil && cliIsFlagSetType(vs.Type, pkg)
						assigned := len(vs.Values) == len(vs.Names) && bs.isSet(vs.Values[i], pkg, bs.top)
						if !bs.top[n.Name] && (typed || assigned) {
							bs.top[n.Name] = true
							changed = true
						}
					}
				}
			}
		}
	}
	return bs
}

// cliFlagImport is the name a file imports package flag under, or "" when
// it does not import it, or imports it with "." or "_".
func cliFlagImport(f *ast.File) string {
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != "flag" {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name == "." || imp.Name.Name == "_" {
				return ""
			}
			return imp.Name.Name
		}
		return "flag"
	}
	return ""
}

// cliHelperImportName is the name a file imports cliHelperImport under,
// or "" when it does not import it, or imports it with "." or "_" (a dot
// import's NewFlagSet is then no flag set to the scan, and any set it makes
// is reported where it escapes).
func cliHelperImportName(f *ast.File) string {
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != cliHelperImport {
			continue
		}
		if imp.Name != nil {
			if imp.Name.Name == "." || imp.Name.Name == "_" {
				return ""
			}
			return imp.Name.Name
		}
		return path.Base(cliHelperImport)
	}
	return ""
}

// cliIsPkgSel reports whether e is pkg.name, with pkg the name package flag
// is imported under.
func cliIsPkgSel(e ast.Expr, pkg, name string) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok || pkg == "" || sel.Sel.Name != name {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

// cliFlagSetSel is the flag.FlagSet of e when e is the type
// *flag.FlagSet, with pkg the name package flag is imported under, or nil.
func cliFlagSetSel(e ast.Expr, pkg string) ast.Expr {
	star, ok := e.(*ast.StarExpr)
	if !ok || !cliIsPkgSel(star.X, pkg, "FlagSet") {
		return nil
	}
	return star.X
}

// cliIsFlagSetType reports whether e is the type *flag.FlagSet, with pkg
// the name package flag is imported under.
func cliIsFlagSetType(e ast.Expr, pkg string) bool {
	return cliFlagSetSel(e, pkg) != nil
}

// cliIsMaker reports whether fd is a maker: a function, not a method,
// whose one result is a *flag.FlagSet. osdocs makes each command's flag
// set with one.
func cliIsMaker(fd *ast.FuncDecl, pkg string) bool {
	if fd.Recv != nil || fd.Type.Results == nil || len(fd.Type.Results.List) != 1 {
		return false
	}
	r := fd.Type.Results.List[0]
	return len(r.Names) <= 1 && cliIsFlagSetType(r.Type, pkg)
}

// isSet reports whether e is a flag set: a call of flag.NewFlagSet, of
// cliflag.NewFlagSet or of a maker, flag.CommandLine, or a variable of sets.
func (bs *cliBinaryScan) isSet(e ast.Expr, pkg string, sets map[string]bool) bool {
	switch e := e.(type) {
	case *ast.Ident:
		return sets[e.Name]
	case *ast.SelectorExpr:
		return cliIsPkgSel(e, pkg, "CommandLine")
	case *ast.CallExpr:
		switch fn := e.Fun.(type) {
		case *ast.SelectorExpr:
			return cliIsPkgSel(fn, pkg, "NewFlagSet") || cliIsPkgSel(fn, bs.helper, "NewFlagSet")
		case *ast.Ident:
			return bs.makers[fn.Name]
		}
	}
	return false
}

// file scans one file: its imports and types, each function declaration
// on its own, and the declarations of the top level.
func (bs *cliBinaryScan) file(f goFile) {
	for _, imp := range f.ast.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err == nil && p == "flag" && imp.Name != nil && imp.Name.Name == "." {
			bs.problems = append(bs.problems, f.at(imp.Pos())+": a dot import of package flag, whose calls the scan cannot tell apart")
		}
	}
	pkg := cliFlagImport(f.ast)
	bs.helper = cliHelperImportName(f.ast)
	bs.types(f, pkg)
	for _, d := range f.ast.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			sets := maps.Clone(bs.top)
			for _, fl := range []*ast.FieldList{d.Recv, d.Type.Params} {
				cliAddSetParams(fl, pkg, sets)
			}
			bs.walk(f, d.Body, pkg, sets, cliIsMaker(d, pkg))
		case *ast.GenDecl:
			bs.walk(f, d, pkg, maps.Clone(bs.top), false)
		}
	}
}

// cliAddSetParams adds to sets the parameters of fl that are a
// *flag.FlagSet.
func cliAddSetParams(fl *ast.FieldList, pkg string, sets map[string]bool) {
	if fl == nil {
		return
	}
	for _, field := range fl.List {
		if cliIsFlagSetType(field.Type, pkg) {
			for _, n := range field.Names {
				sets[n.Name] = true
			}
		}
	}
}

// types reports each mention of the type flag.FlagSet in f that the scan
// cannot follow: any but a variable's declared type, a parameter of a
// function or a function literal, and a maker's result.
func (bs *cliBinaryScan) types(f goFile, pkg string) {
	if pkg == "" {
		return
	}
	allowed := map[ast.Expr]bool{}
	allow := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, field := range fl.List {
			if sel := cliFlagSetSel(field.Type, pkg); sel != nil {
				allowed[sel] = true
			}
		}
	}
	ast.Inspect(f.ast, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.FuncDecl:
			allow(n.Recv)
			allow(n.Type.Params)
			if cliIsMaker(n, pkg) {
				allow(n.Type.Results)
			}
		case *ast.FuncLit:
			allow(n.Type.Params)
		case *ast.ValueSpec:
			if sel := cliFlagSetSel(n.Type, pkg); sel != nil {
				allowed[sel] = true
			}
		case *ast.SelectorExpr:
			if cliIsPkgSel(n, pkg, "FlagSet") && !allowed[n] {
				bs.problems = append(bs.problems, f.at(n.Pos())+": a flag set type the scan cannot follow: only a variable, a parameter and a maker's one result may have it")
			}
		}
		return true
	})
}

// walk scans root, the body of a function declaration or a declaration of
// the top level, with sets the variables that hold a flag set: it records
// the flag definitions and the comparisons with the command line, and
// reports a flag set the scan cannot follow. maker is whether root is a
// maker's body.
func (bs *cliBinaryScan) walk(f goFile, root ast.Node, pkg string, sets map[string]bool, maker bool) {
	// followed holds the expressions that their parent, visited first, has
	// accepted: a flag set there is followed, and a maker, flag.NewFlagSet
	// or a defining method there is called.
	followed := map[ast.Expr]bool{}
	follow := func(es ...ast.Expr) {
		for _, e := range es {
			followed[e] = true
		}
	}
	var stack []ast.Node
	lits := 0 // the function literals around the node
	ast.Inspect(root, func(n ast.Node) bool {
		if n == nil {
			if _, ok := stack[len(stack)-1].(*ast.FuncLit); ok {
				lits--
			}
			stack = stack[:len(stack)-1]
			return true
		}
		switch n := n.(type) {
		case *ast.AssignStmt:
			follow(n.Lhs...)
			if len(n.Lhs) == len(n.Rhs) {
				for i, r := range n.Rhs {
					if id, ok := n.Lhs[i].(*ast.Ident); ok && bs.isSet(r, pkg, sets) {
						sets[id.Name] = true
						follow(r)
					}
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				follow(id)
				if cliIsFlagSetType(n.Type, pkg) {
					sets[id.Name] = true
				}
				if len(n.Values) == len(n.Names) && bs.isSet(n.Values[i], pkg, sets) {
					sets[id.Name] = true
					follow(n.Values[i])
				}
			}
		case *ast.RangeStmt:
			follow(n.Key, n.Value)
		case *ast.ReturnStmt:
			if maker && lits == 0 {
				follow(n.Results...)
			}
		case *ast.SelectorExpr:
			follow(n.Sel)
			if bs.isSet(n.X, pkg, sets) {
				follow(n.X)
			}
		case *ast.CallExpr:
			follow(n.Fun)
			bs.definition(f, n, pkg, sets)
			var callee string
			switch fn := n.Fun.(type) {
			case *ast.Ident:
				callee = fn.Name
			case *ast.SelectorExpr:
				callee = fn.Sel.Name
			}
			for i, a := range n.Args {
				if ps := bs.setParams[callee]; i < len(ps) && ps[i] {
					follow(a)
				}
			}
			// cliflag.Parse(fs, args) parses fs and defines nothing.
			if cliIsPkgSel(n.Fun, bs.helper, "Parse") && len(n.Args) > 0 {
				follow(n.Args[0])
			}
		case *ast.BinaryExpr:
			if n.Op != token.EQL && n.Op != token.NEQ {
				break
			}
			follow(n.X, n.Y)
			for _, pair := range [][2]ast.Expr{{n.X, n.Y}, {n.Y, n.X}} {
				if cliIsArg(pair[0]) {
					bs.argument(pair[1])
				}
			}
		case *ast.SwitchStmt:
			if n.Tag != nil && cliIsArg(n.Tag) {
				for _, st := range n.Body.List {
					if cc, ok := st.(*ast.CaseClause); ok {
						for _, e := range cc.List {
							bs.argument(e)
						}
					}
				}
			}
		case *ast.KeyValueExpr:
			follow(n.Key) // a field's name
		case *ast.Field:
			for _, id := range n.Names {
				follow(id)
			}
		case *ast.LabeledStmt:
			follow(n.Label)
		case *ast.BranchStmt:
			if n.Label != nil {
				follow(n.Label)
			}
		case *ast.TypeSpec:
			follow(n.Name)
		case *ast.FuncLit:
			cliAddSetParams(n.Type.Params, pkg, sets)
		}
		if e, ok := n.(ast.Expr); ok && !followed[e] {
			bs.unfollowed(f, e, pkg, sets)
		}
		stack = append(stack, n)
		if _, ok := n.(*ast.FuncLit); ok {
			lits++
		}
		return true
	})
}

// unfollowed reports e, which its parent did not accept, when it is a flag
// set, or a maker, flag.NewFlagSet, cliflag.NewFlagSet or a defining method
// that is not called.
func (bs *cliBinaryScan) unfollowed(f goFile, e ast.Expr, pkg string, sets map[string]bool) {
	switch {
	case bs.isSet(e, pkg, sets):
		bs.problems = append(bs.problems, f.at(e.Pos())+": a flag set the scan cannot follow: keep it in a variable, or return it from a maker")
	case cliIsPkgSel(e, pkg, "NewFlagSet"):
		bs.problems = append(bs.problems, f.at(e.Pos())+": flag.NewFlagSet is not called")
	case cliIsPkgSel(e, bs.helper, "NewFlagSet"):
		bs.problems = append(bs.problems, f.at(e.Pos())+": cliflag.NewFlagSet is not called")
	default:
		if id, ok := e.(*ast.Ident); ok && bs.makers[id.Name] {
			bs.problems = append(bs.problems, f.at(e.Pos())+": the maker "+id.Name+" is not called")
		}
		if sel, ok := e.(*ast.SelectorExpr); ok && cliDefines(sel.Sel.Name) && (bs.isSet(sel.X, pkg, sets) || cliIsPkgIdent(sel.X, pkg)) {
			bs.problems = append(bs.problems, f.at(e.Pos())+": the flag definition "+sel.Sel.Name+" is not called")
		}
	}
}

// cliDefines reports whether name is a method of flag.FlagSet, or a
// function of package flag, that defines a flag.
func cliDefines(name string) bool {
	return slices.Contains(cliNameFirst, name) || slices.Contains(cliNameSecond, name)
}

// cliIsPkgIdent reports whether e is pkg, the name package flag is
// imported under.
func cliIsPkgIdent(e ast.Expr, pkg string) bool {
	id, ok := e.(*ast.Ident)
	return ok && pkg != "" && id.Name == pkg
}

// definition records the flag that call defines, when it is one: a
// defining method called on a flag set, or a defining function of package
// flag.
func (bs *cliBinaryScan) definition(f goFile, call *ast.CallExpr, pkg string, sets map[string]bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok || (!bs.isSet(sel.X, pkg, sets) && !cliIsPkgIdent(sel.X, pkg)) {
		return
	}
	var at int
	switch {
	case slices.Contains(cliNameFirst, sel.Sel.Name):
		at = 0
	case slices.Contains(cliNameSecond, sel.Sel.Name):
		at = 1
	default:
		return
	}
	if at >= len(call.Args) {
		bs.problems = append(bs.problems, f.at(call.Pos())+": a flag definition without its name")
		return
	}
	name, ok := cliLiteral(call.Args[at])
	if !ok {
		bs.problems = append(bs.problems, f.at(call.Args[at].Pos())+": the name of a flag is not a string literal")
		return
	}
	bs.flags = append(bs.flags, "-"+name)
}

// argument records the string literal e, compared with the command line.
func (bs *cliBinaryScan) argument(e ast.Expr) {
	s, ok := cliLiteral(e)
	switch {
	case !ok || s == "":
	case strings.HasPrefix(s, "-"):
		bs.args[s] = true
	default:
		bs.subs[s] = true
	}
}

// cliIsArg reports whether e is os.Args[1] or args[0]: the first argument
// of the command line.
func cliIsArg(e ast.Expr) bool {
	ix, ok := e.(*ast.IndexExpr)
	if !ok {
		return false
	}
	lit, ok := ix.Index.(*ast.BasicLit)
	if !ok || lit.Kind != token.INT {
		return false
	}
	switch x := ix.X.(type) {
	case *ast.SelectorExpr:
		id, ok := x.X.(*ast.Ident)
		return ok && id.Name == "os" && x.Sel.Name == "Args" && lit.Value == "1"
	case *ast.Ident:
		return x.Name == "args" && lit.Value == "0"
	}
	return false
}

// cliLiteral is the value of e when it is a string literal.
func cliLiteral(e ast.Expr) (string, bool) {
	lit, ok := e.(*ast.BasicLit)
	if !ok || lit.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(lit.Value)
	return s, err == nil
}

// cliSources scans the binaries of the repository, and fails the test on
// any problem of the scan, and on a package of internal/ or pkg/ that
// imports flag.
func cliSources(t *testing.T) cliScan {
	t.Helper()
	s := cliScanFiles(goFiles(t, cliDir))
	for _, p := range append(s.problems, cliImportProblems(goFiles(t, "internal", "pkg"))...) {
		t.Error(p)
	}
	return s
}

// cliFlags returns the flags of each binary: one "-name" for each
// definition, sorted.
func cliFlags(t *testing.T) map[string][]string {
	t.Helper()
	return cliSources(t).flags
}

// cliSubcommands returns the subcommands of each binary, sorted.
func cliSubcommands(t *testing.T) map[string][]string {
	t.Helper()
	return cliSources(t).subcommands
}

// cliBinaryProblems compares the "##" headings of p that are one code span
// with binaries, as two sets.
func cliBinaryProblems(binaries []string, p page) []string {
	var out []string
	seen := map[string]int{}
	for _, h := range headings(p) {
		if h.level != 2 || h.code == "" {
			continue
		}
		if first, ok := seen[h.code]; ok {
			out = append(out, fmt.Sprintf("%s:%d: the binary %q has a second ## heading (first at line %d)", p.path, h.line, h.code, first))
			continue
		}
		seen[h.code] = h.line
		if !slices.Contains(binaries, h.code) {
			out = append(out, fmt.Sprintf("%s:%d: the ## heading %q is stale: %s/ has no such binary", p.path, h.line, h.code, cliDir))
		}
	}
	for _, b := range binaries {
		if _, ok := seen[b]; !ok {
			out = append(out, fmt.Sprintf("%s: the binary %q has no ## heading that is one code span", p.path, b))
		}
	}
	slices.Sort(out)
	return out
}

// cliDocFlags returns the flags that p lists for each binary of binaries:
// the first cells "`-name`" of the tables below the binary's heading, its
// subsections included, with the line of each row's table.
func cliDocFlags(binaries []string, p page) map[string]map[string][]int {
	out := map[string]map[string][]int{}
	for _, tb := range tables(p) {
		for _, b := range binaries {
			if !slices.Contains(tb.under, b) {
				continue
			}
			for _, r := range tb.rows {
				m := cliFlagCellRE.FindStringSubmatch(r[0])
				if m == nil {
					continue
				}
				if out[b] == nil {
					out[b] = map[string][]int{}
				}
				out[b][m[1]] = append(out[b][m[1]], tb.line)
			}
		}
	}
	return out
}

// cliFlagProblems compares the flags p lists with want, the flags of the
// code, binary by binary, as multisets: a flag defined twice has two rows.
func cliFlagProblems(want map[string][]string, p page) []string {
	binaries := slices.Sorted(maps.Keys(want))
	out := cliBinaryProblems(binaries, p)
	doc := cliDocFlags(binaries, p)
	for _, b := range binaries {
		defined := map[string]int{}
		for _, f := range want[b] {
			defined[f]++
		}
		for _, f := range slices.Sorted(maps.Keys(defined)) {
			if rows := len(doc[b][f]); rows < defined[f] {
				out = append(out, fmt.Sprintf("%s: the flag %s of %s is defined %d times and has %d rows below its ## heading", p.path, f, b, defined[f], rows))
			}
		}
		for _, f := range slices.Sorted(maps.Keys(doc[b])) {
			lines := doc[b][f]
			switch {
			case defined[f] == 0:
				out = append(out, fmt.Sprintf("%s:%d: the row of %s of %s is stale: the code defines no such flag", p.path, lines[0], f, b))
			case len(lines) > defined[f]:
				out = append(out, fmt.Sprintf("%s:%d: the flag %s of %s has %d rows for %d definitions", p.path, lines[len(lines)-1], f, b, len(lines), defined[f]))
			}
		}
	}
	return out
}

// cliSubcommandProblems compares the "###" headings "`<binary> <sub>`" of
// p with want, the subcommands of the code, binary by binary, as sets. A
// "###" heading that is one code span must be below its binary's "##".
func cliSubcommandProblems(want map[string][]string, p page) []string {
	var out []string
	doc := map[string]map[string]int{}
	binary := ""
	for _, h := range headings(p) {
		switch {
		case h.level == 2:
			binary = h.code
		case h.level == 3 && h.code != "":
			bin, sub, ok := strings.Cut(h.code, " ")
			if !ok || binary == "" || bin != binary || sub == "" {
				out = append(out, fmt.Sprintf("%s:%d: the entry %q is not a subcommand of the binary of its ## heading, as \"%s <subcommand>\"", p.path, h.line, h.code, cmp.Or(binary, "<binary>")))
				continue
			}
			if doc[bin] == nil {
				doc[bin] = map[string]int{}
			}
			if first, ok := doc[bin][sub]; ok {
				out = append(out, fmt.Sprintf("%s:%d: the subcommand %q appears twice (first at line %d)", p.path, h.line, h.code, first))
				continue
			}
			doc[bin][sub] = h.line
		}
	}
	for _, b := range slices.Sorted(maps.Keys(want)) {
		for _, s := range want[b] {
			if _, ok := doc[b][s]; !ok {
				out = append(out, fmt.Sprintf("%s: the subcommand \"%s %s\" has no ### heading below the ## heading of %s", p.path, b, s, b))
			}
		}
	}
	for _, b := range slices.Sorted(maps.Keys(doc)) {
		for s, line := range doc[b] {
			if !slices.Contains(want[b], s) {
				out = append(out, fmt.Sprintf("%s:%d: the subcommand \"%s %s\" is stale: the code has no such subcommand", p.path, line, b, s))
			}
		}
	}
	slices.Sort(out)
	return out
}

// cliFixture is a reference page built for a test. Its body starts at line
// 7 of the file.
func cliFixture(t *testing.T, body string) page {
	t.Helper()
	p, err := parsePage("reference/fixture.md", []byte("---\ntitle: Fixture\ndescription: A fixture.\ntype: reference\n---\n\n"+body))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// cliWant fails the test unless got is one problem for each text of want,
// each holding its text.
func cliWant(t *testing.T, name string, got, want []string) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%s: problems %q, want %d holding %q", name, got, len(want), want)
		return
	}
	for _, w := range want {
		if !slices.ContainsFunc(got, func(g string) bool { return strings.Contains(g, w) }) {
			t.Errorf("%s: no problem holding %q in %q", name, w, got)
		}
	}
}

// cliFixturePage is a page that documents the binaries a and b of
// cliFixtureFlags and cliFixtureSubs.
const cliFixturePage = "Intro.\n\n" +
	"## `a`\n\n" +
	"| Flag | Meaning |\n|---|---|\n| `-config` | The config. |\n| `-version` | The version. |\n\n" +
	"| Code | Meaning |\n|---|---|\n| `0` | Done. |\n\n" +
	"### `a serve`\n\n" +
	"| Flag | Meaning |\n|---|---|\n| `-config` | Its config. |\n\n" +
	"#### Output\n\n" +
	"| Line | Meaning |\n|---|---|\n| `listening` | Up. |\n\n" +
	"## `b`\n\n" +
	"No flag.\n\n" +
	"## Environment\n\n" +
	"| Variable | Meaning |\n|---|---|\n| `-x` | Not a flag of a binary. |\n"

var (
	cliFixtureFlags = map[string][]string{"a": {"-config", "-config", "-version"}, "b": nil}
	cliFixtureSubs  = map[string][]string{"a": {"serve"}, "b": nil}
)

// TestFlagsDocumented: below each binary's "##" heading of the command-line
// reference, the first cells "`-name`" of the tables are the flags the
// binary's Go sources define, one row for each definition.
func TestFlagsDocumented(t *testing.T) {
	flags := cliFlags(t)
	// The scan is alive: every binary, a flag that two flag sets define,
	// the flags a maker's set defines, a Var, and ostranscoder's flags,
	// which no flag set defines.
	for _, b := range []string{"openstreamer", "osci", "osconform", "osconsolesync", "osdev", "osdocs", "ostranscoder"} {
		if _, ok := flags[b]; !ok {
			t.Errorf("the scan of %s/ did not find the binary %s", cliDir, b)
		}
	}
	for _, w := range []struct {
		binary, flag string
		n            int
	}{
		{"openstreamer", "-config", 2},
		{"openstreamer", "-ttl", 1},
		{"osdocs", "-root", 2},
		{"osdocs", "-out", 1},
		{"osdev", "-stream", 1},
		{"osconsolesync", "-base-url", 1},
		{"ostranscoder", "-version", 1},
		{"ostranscoder", "-probe", 1},
	} {
		if got := cliCount(flags[w.binary], w.flag); got != w.n {
			t.Errorf("the scan found %s of %s %d times, want %d", w.flag, w.binary, got, w.n)
		}
	}
	for _, msg := range cliFlagProblems(flags, pageAt(t, cliPage)) {
		t.Error(msg)
	}

	// The comparison, on pages built for the purpose.
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"every flag documented", cliFixturePage, nil},
		{
			"a flag with no row", strings.Replace(cliFixturePage, "| `-version` | The version. |\n", "", 1),
			[]string{"the flag -version of a is defined 1 times and has 0 rows"},
		},
		{
			"a flag of two sets with one row", strings.Replace(cliFixturePage, "| `-config` | Its config. |\n", "", 1),
			[]string{"the flag -config of a is defined 2 times and has 1 rows"},
		},
		{
			"a stale row", strings.Replace(cliFixturePage, "No flag.\n", "| Flag | Meaning |\n|---|---|\n| `-gone` | Removed. |\n", 1),
			[]string{"fixture.md:34: the row of -gone of b is stale"},
		},
		{
			"a row too many", strings.Replace(cliFixturePage, "| `-version` | The version. |\n", "| `-version` | The version. |\n| `-version` | Again. |\n", 1),
			[]string{"the flag -version of a has 2 rows for 1 definitions"},
		},
		{
			"a binary with no heading", strings.Replace(cliFixturePage, "## `b`\n", "## B\n", 1),
			[]string{"the binary \"b\" has no ## heading"},
		},
		{
			"a stale binary", cliFixturePage + "\n## `c`\n\nGone.\n",
			[]string{"the ## heading \"c\" is stale"},
		},
		{
			"a binary twice", cliFixturePage + "\n## `b`\n\nAgain.\n",
			[]string{"the binary \"b\" has a second ## heading"},
		},
		{"a flag row outside its binary", strings.Replace(cliFixturePage, "No flag.\n", "No flag.\n\n## Other\n\n| Flag | Meaning |\n|---|---|\n| `-config` | Misplaced. |\n", 1), nil},
	} {
		cliWant(t, tc.name, cliFlagProblems(cliFixtureFlags, cliFixture(t, tc.body)), tc.want)
	}
}

// cliCount is how many times v is in list.
func cliCount(list []string, v string) int {
	n := 0
	for _, s := range list {
		if s == v {
			n++
		}
	}
	return n
}

// TestSubcommandsDocumented: the "###" headings "`<binary> <sub>`" of the
// command-line reference are the subcommands the binaries' Go sources
// dispatch on, each below its binary's "##" heading.
func TestSubcommandsDocumented(t *testing.T) {
	subs := cliSubcommands(t)
	for b, want := range map[string][]string{
		"openstreamer":  {"hash-password", "sign-token"},
		"osdocs":        {"build", "gen", "serve", "versions"},
		"osci":          {"merge", "notices", "test"},
		"osconform":     nil,
		"osconsolesync": nil,
		"osdev":         nil,
		"ostranscoder":  nil,
	} {
		if !slices.Equal(subs[b], want) {
			t.Errorf("the scan found the subcommands %q of %s, want %q", subs[b], b, want)
		}
	}
	for _, msg := range cliSubcommandProblems(subs, pageAt(t, cliPage)) {
		t.Error(msg)
	}

	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"every subcommand documented", cliFixturePage, nil},
		{
			"a subcommand with no heading", strings.Replace(cliFixturePage, "### `a serve`\n", "### Serve\n", 1),
			[]string{"the subcommand \"a serve\" has no ### heading"},
		},
		{
			"a stale subcommand", strings.Replace(cliFixturePage, "No flag.\n", "No flag.\n\n### `b gone`\n", 1),
			[]string{"fixture.md:36: the subcommand \"b gone\" is stale"},
		},
		{
			"a subcommand below another binary", strings.Replace(cliFixturePage, "No flag.\n", "No flag.\n\n### `a serve`\n", 1),
			[]string{"the entry \"a serve\" is not a subcommand of the binary of its ## heading"},
		},
		{
			"a subcommand twice", strings.Replace(cliFixturePage, "#### Output\n", "### `a serve`\n\n#### Output\n", 1),
			[]string{"the subcommand \"a serve\" appears twice"},
		},
		{
			"an entry that names no subcommand", strings.Replace(cliFixturePage, "#### Output\n", "### `a`\n\n#### Output\n", 1),
			[]string{"the entry \"a\" is not a subcommand"},
		},
		{
			"an entry below no binary", "### `a serve`\n\n" + cliFixturePage,
			[]string{"the entry \"a serve\" is not a subcommand of the binary of its ## heading, as \"<binary> <subcommand>\""},
		},
	} {
		cliWant(t, tc.name, cliSubcommandProblems(cliFixtureSubs, cliFixture(t, tc.body)), tc.want)
	}
}

// TestCLIScan: the scan of the Go sources finds the flags and subcommands
// of sources built for the purpose, and reports what it cannot read.
func TestCLIScan(t *testing.T) {
	s := cliScanFiles(goSources(t, map[string]string{
		"cmd/a/main.go": `package main

import (
	"flag"
	"log/slog"
	"os"
	"strings"
	"time"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "-version" {
		return
	}
	_ = os.Args[2] == "nvenc" // not the first argument
	run(os.Args[1:])
}

func run(args []string) {
	switch args[0] {
	case "serve", "check":
	case "-help":
	}
	if args[0] != "help" && "serve" == args[0] {
		return
	}
	fs := flag.NewFlagSet("a", flag.ContinueOnError)
	fs.String("config", "", "the config")
	var d time.Duration
	fs.DurationVar(&d, "wait", 0, "")
	var since time.Time
	fs.TextVar(&since, "since", time.Time{}, "")
	fs.Func("each", "", func(string) error { return nil })
	set := newSet("sub")
	set.String("config", "", "") // a second definition
	more(set)
	flag.Int("level", 0, "") // the default set
	_ = slog.String("key", "v") // not a flag set
	var b strings.Builder
	_ = b.String()
}

func newSet(name string) *flag.FlagSet {
	return flag.NewFlagSet(name, flag.ContinueOnError)
}

func more(fs *flag.FlagSet) {
	fs.Bool("quiet", false, "")
}
`,
		"cmd/a/tool_other.go": `//go:build !linux

package main

import "os"

func other() bool { return os.Args[1] == "-version" || os.Args[1] == "-probe" }
`,
		"cmd/b/main.go": `package main

import fl "flag"

var top = fl.NewFlagSet("b", fl.ExitOnError)

func init() {
	top.Uint("n", 0, "")
}

func main() {
	name := "x"
	set := fl.NewFlagSet("b", fl.ExitOnError)
	set.String(name, "", "")
	var holder struct{ fs *fl.FlagSet }
	holder.fs = fl.NewFlagSet("c", fl.ExitOnError)
	use(fl.NewFlagSet("d", fl.ExitOnError))
}

func use(any) {}
`,
		// The ways a flag set escapes the scan, each reported, beside the
		// ways the scan follows one.
		"cmd/d/main.go": `package main

import "flag"

type tool struct{}

func (tool) set() *flag.FlagSet {
	return flag.NewFlagSet("m", flag.ContinueOnError)
}

func two() (*flag.FlagSet, error) {
	return flag.NewFlagSet("t", flag.ContinueOnError), nil
}

func newSet() *flag.FlagSet {
	f := func() *flag.FlagSet { return flag.NewFlagSet("l", flag.ContinueOnError) }
	_ = f
	return flag.NewFlagSet("n", flag.ContinueOnError)
}

func (tool) parse(fs *flag.FlagSet) { fs.Bool("param", false, "") }

func main() {
	flag.CommandLine.String("direct", "", "")
	cl := flag.CommandLine
	cl.Bool("alias", false, "")
	same := cl
	same.Int("again", 0, "")
	tool{}.parse(same)
	later.String("cross", "", "")
	func(s *flag.FlagSet) { s.Uint("inlit", 0, "") }(newSet())
	def := cl.String
	mk := newSet
	nf := flag.NewFlagSet
	var v flag.FlagSet
	_, _, _, _ = def, mk, nf, v
}
`,
		"cmd/d/top.go": `package main

var later = other
`,
		"cmd/d/z.go": `package main

import "flag"

var other = flag.NewFlagSet("z", flag.ContinueOnError)
`,
		"cmd/e/main.go": `package main

import . "flag"

func main() { String("dot", "", "") }
`,
		"cmd/c/main.go": `package main

func main() {}
`,
		// internal/cliflag's sets, under its own name and another.
		"cmd/f/main.go": `package main

import (
	"os"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"
)

func main() {
	fs := cliflag.NewFlagSet("f")
	fs.String("tool", "", "")
	_ = cliflag.Parse(fs, os.Args[1:])
	keep(cliflag.NewFlagSet("g"))
	nf := cliflag.NewFlagSet
	_ = nf
}

func keep(any) {}
`,
		"cmd/f/other.go": `package main

import cl "github.com/ntt0601zcoder/open-streamer/v2/internal/cliflag"

func other() {
	set := cl.NewFlagSet("o")
	set.Bool("named", false, "")
	_ = cl.Parse(set, nil)
}
`,
	}))
	if want := []string{"a", "b", "c", "d", "e", "f"}; !slices.Equal(s.binaries, want) {
		t.Errorf("binaries %q, want %q", s.binaries, want)
	}
	for b, want := range map[string][]string{
		"a": {"-config", "-config", "-each", "-help", "-level", "-probe", "-quiet", "-since", "-version", "-wait"},
		"b": {"-n"},
		"c": nil,
		"d": {"-again", "-alias", "-cross", "-direct", "-inlit", "-param"},
		"e": nil,
		"f": {"-named", "-tool"},
	} {
		if !slices.Equal(s.flags[b], want) {
			t.Errorf("the flags of %s: %q, want %q", b, s.flags[b], want)
		}
	}
	for b, want := range map[string][]string{"a": {"check", "help", "serve"}, "b": nil, "c": nil, "d": nil, "e": nil, "f": nil} {
		if !slices.Equal(s.subcommands[b], want) {
			t.Errorf("the subcommands of %s: %q, want %q", b, s.subcommands[b], want)
		}
	}
	cliWant(t, "the problems of the scan", s.problems, []string{
		"cmd/b/main.go:14: the name of a flag is not a string literal",
		"cmd/b/main.go:15: a flag set type the scan cannot follow",
		"cmd/b/main.go:16: a flag set the scan cannot follow",
		"cmd/b/main.go:17: a flag set the scan cannot follow",
		"cmd/d/main.go:7: a flag set type the scan cannot follow",  // a method's result
		"cmd/d/main.go:8: a flag set the scan cannot follow",       // returned by no maker
		"cmd/d/main.go:11: a flag set type the scan cannot follow", // one of two results
		"cmd/d/main.go:12: a flag set the scan cannot follow",
		"cmd/d/main.go:16: a flag set type the scan cannot follow", // a function literal's result
		"cmd/d/main.go:16: a flag set the scan cannot follow",      // returned by it, inside a maker
		"cmd/d/main.go:31: a flag set the scan cannot follow",      // passed to a function literal
		"cmd/d/main.go:32: the flag definition String is not called",
		"cmd/d/main.go:33: the maker newSet is not called",
		"cmd/d/main.go:34: flag.NewFlagSet is not called",
		"cmd/d/main.go:35: a flag set type the scan cannot follow", // a FlagSet value
		"cmd/e/main.go:3: a dot import of package flag",
		"cmd/f/main.go:13: a flag set the scan cannot follow",
		"cmd/f/main.go:14: cliflag.NewFlagSet is not called",
	})

	// No package outside cmd/ may import flag, but internal/cliflag, which
	// may define no flag.
	imports := cliImportProblems(goSources(t, map[string]string{
		"internal/x/x.go": "package x\n\nimport (\n\t\"flag\"\n)\n\nvar _ = flag.Parse\n",
		"internal/y/y.go": "package y\n\nimport \"flags\"\n",
		"pkg/z/z.go":      "package z\n\nimport f \"flag\"\n\nvar _ = f.Parse\n",
		"internal/cliflag/ok.go": "package cliflag\n\nimport \"flag\"\n\n" +
			"func NewFlagSet(n string) *flag.FlagSet { return flag.NewFlagSet(n, flag.ContinueOnError) }\n",
		"internal/cliflag/bad.go": "package cliflag\n\nimport \"flag\"\n\n" +
			"func common(fs *flag.FlagSet) { fs.Bool(\"x\", false, \"\"); _ = fs.Var }\n\n" +
			"var _ = flag.CommandLine\n",
		"internal/cliflag/sub/s.go": "package sub\n\nimport \"flag\"\n\nvar _ = flag.Parse\n",
	}))
	cliWant(t, "the imports of package flag", imports, []string{
		"internal/cliflag/bad.go:5: internal/cliflag mentions Bool",
		"internal/cliflag/bad.go:5: internal/cliflag mentions Var",
		"internal/cliflag/bad.go:7: internal/cliflag mentions CommandLine",
		"internal/cliflag/sub/s.go:3: imports package flag outside cmd/",
		"internal/x/x.go:4: imports package flag outside cmd/",
		"pkg/z/z.go:3: imports package flag outside cmd/",
	})

	// A file outside a binary's directory is a problem.
	out := cliScanFiles(goSources(t, map[string]string{"cmd/main.go": "package main\n"}))
	cliWant(t, "a file directly under cmd", out.problems, []string{"cmd/main.go: not in a directory under cmd"})
}
