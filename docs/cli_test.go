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
//     that name, with the name as a string literal, as "-name". A flag set
//     is a variable assigned the result of flag.NewFlagSet, or of a
//     function of the same binary that returns a *flag.FlagSet, or a
//     parameter of that type, in the same function;
//   - each string literal compared (== or !=) with, or a case of a switch
//     on, os.Args[1] or args[0]: one starting with "-" is a flag, as for
//     ostranscoder, which has no flag set; any other is a subcommand. Each
//     such literal counts once per binary, however many comparisons it has.
//
// A flag name that is not a string literal, and a flag set the scan cannot
// follow (one stored anywhere but in a variable), are problems: a flag
// the scan misses would pass undocumented.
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
		bs := cliBinaryScan{makers: cliMakers(byBinary[bin]), args: map[string]bool{}, subs: map[string]bool{}}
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

// cliBinaryScan is the scan of one binary's files.
type cliBinaryScan struct {
	makers   map[string]bool // the binary's functions that return a *flag.FlagSet
	flags    []string        // the flags of flag sets, once for each definition
	args     map[string]bool // the flags compared with os.Args[1] or args[0]
	subs     map[string]bool // the subcommands
	problems []string
}

// cliFlagImport is the name a file imports package flag under, or "" when
// it does not import it.
func cliFlagImport(f *ast.File) string {
	for _, imp := range f.Imports {
		if p, err := strconv.Unquote(imp.Path.Value); err != nil || p != "flag" {
			continue
		}
		if imp.Name != nil {
			return imp.Name.Name
		}
		return "flag"
	}
	return ""
}

// cliIsFlagSetType reports whether e is the type *flag.FlagSet, with pkg
// the name package flag is imported under.
func cliIsFlagSetType(e ast.Expr, pkg string) bool {
	star, ok := e.(*ast.StarExpr)
	if !ok || pkg == "" {
		return false
	}
	sel, ok := star.X.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != "FlagSet" {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

// cliMakers returns the names of the functions of files that return one
// *flag.FlagSet: osdocs makes each command's flag set with one.
func cliMakers(files []goFile) map[string]bool {
	out := map[string]bool{}
	for _, f := range files {
		pkg := cliFlagImport(f.ast)
		for _, d := range f.ast.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Type.Results == nil || len(fd.Type.Results.List) != 1 {
				continue
			}
			r := fd.Type.Results.List[0]
			if len(r.Names) <= 1 && cliIsFlagSetType(r.Type, pkg) {
				out[fd.Name.Name] = true
			}
		}
	}
	return out
}

// makesSet reports whether e is a call that returns a new flag set:
// flag.NewFlagSet, or one of the binary's makers.
func (bs *cliBinaryScan) makesSet(e ast.Expr, pkg string) bool {
	call, ok := e.(*ast.CallExpr)
	if !ok {
		return false
	}
	switch fn := call.Fun.(type) {
	case *ast.SelectorExpr:
		id, ok := fn.X.(*ast.Ident)
		return ok && pkg != "" && id.Name == pkg && fn.Sel.Name == "NewFlagSet"
	case *ast.Ident:
		return bs.makers[fn.Name]
	}
	return false
}

// file scans one file: each function declaration on its own, and the
// variables declared at the top level.
func (bs *cliBinaryScan) file(f goFile) {
	pkg := cliFlagImport(f.ast)
	top := map[string]bool{}
	for _, d := range f.ast.Decls {
		if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
			bs.sets(f, gd, pkg, top)
		}
	}
	for _, d := range f.ast.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body == nil {
				continue
			}
			sets := maps.Clone(top)
			for _, fl := range []*ast.FieldList{d.Recv, d.Type.Params} {
				if fl == nil {
					continue
				}
				for _, field := range fl.List {
					if cliIsFlagSetType(field.Type, pkg) {
						for _, n := range field.Names {
							sets[n.Name] = true
						}
					}
				}
			}
			bs.sets(f, d.Body, pkg, sets)
			bs.calls(f, d.Body, pkg, sets)
		case *ast.GenDecl:
			bs.calls(f, d, pkg, top)
		}
	}
}

// sets adds to sets the variables of n that are assigned a new flag set,
// and reports a new flag set the scan cannot follow: one that is not
// assigned to a variable, and is not what a maker returns.
func (bs *cliBinaryScan) sets(f goFile, n ast.Node, pkg string, sets map[string]bool) {
	followed := map[ast.Expr]bool{}
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if len(n.Lhs) != len(n.Rhs) {
				return true
			}
			for i, r := range n.Rhs {
				if id, ok := n.Lhs[i].(*ast.Ident); ok && bs.makesSet(r, pkg) {
					sets[id.Name] = true
					followed[r] = true
				}
			}
		case *ast.ValueSpec:
			for i, v := range n.Values {
				if i < len(n.Names) && bs.makesSet(v, pkg) {
					sets[n.Names[i].Name] = true
					followed[v] = true
				}
			}
		case *ast.ReturnStmt:
			// A maker may return the new set itself.
			for _, r := range n.Results {
				if bs.makesSet(r, pkg) {
					followed[r] = true
				}
			}
		}
		return true
	})
	ast.Inspect(n, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok && bs.makesSet(e, pkg) && !followed[e] {
			bs.problems = append(bs.problems, f.at(e.Pos())+": a flag set the scan cannot follow: assign it to a variable")
		}
		return true
	})
}

// calls records the flag definitions and the comparisons with the command
// line in n.
func (bs *cliBinaryScan) calls(f goFile, n ast.Node, pkg string, sets map[string]bool) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.CallExpr:
			bs.definition(f, n, pkg, sets)
		case *ast.BinaryExpr:
			if n.Op != token.EQL && n.Op != token.NEQ {
				return true
			}
			for _, pair := range [][2]ast.Expr{{n.X, n.Y}, {n.Y, n.X}} {
				if cliIsArg(pair[0]) {
					bs.argument(pair[1])
				}
			}
		case *ast.SwitchStmt:
			if n.Tag == nil || !cliIsArg(n.Tag) {
				return true
			}
			for _, st := range n.Body.List {
				if cc, ok := st.(*ast.CaseClause); ok {
					for _, e := range cc.List {
						bs.argument(e)
					}
				}
			}
		}
		return true
	})
}

// definition records the flag that call defines, when it is one.
func (bs *cliBinaryScan) definition(f goFile, call *ast.CallExpr, pkg string, sets map[string]bool) {
	sel, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return
	}
	recv, ok := sel.X.(*ast.Ident)
	if !ok || (!sets[recv.Name] && (pkg == "" || recv.Name != pkg)) {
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
// any problem of the scan.
func cliSources(t *testing.T) cliScan {
	t.Helper()
	s := cliScanFiles(goFiles(t, cliDir))
	for _, p := range s.problems {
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
	for _, b := range []string{"openstreamer", "osconform", "osconsolesync", "osdev", "osdocs", "ostranscoder"} {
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

func use(*fl.FlagSet) {}
`,
		"cmd/c/main.go": `package main

func main() {}
`,
	}))
	if want := []string{"a", "b", "c"}; !slices.Equal(s.binaries, want) {
		t.Errorf("binaries %q, want %q", s.binaries, want)
	}
	for b, want := range map[string][]string{
		"a": {"-config", "-config", "-each", "-help", "-level", "-probe", "-quiet", "-since", "-version", "-wait"},
		"b": {"-n"},
		"c": nil,
	} {
		if !slices.Equal(s.flags[b], want) {
			t.Errorf("the flags of %s: %q, want %q", b, s.flags[b], want)
		}
	}
	for b, want := range map[string][]string{"a": {"check", "help", "serve"}, "b": nil, "c": nil} {
		if !slices.Equal(s.subcommands[b], want) {
			t.Errorf("the subcommands of %s: %q, want %q", b, s.subcommands[b], want)
		}
	}
	cliWant(t, "the problems of the scan", s.problems, []string{
		"cmd/b/main.go:14: the name of a flag is not a string literal",
		"cmd/b/main.go:16: a flag set the scan cannot follow",
		"cmd/b/main.go:17: a flag set the scan cannot follow",
	})

	// A file outside a binary's directory is a problem.
	out := cliScanFiles(goSources(t, map[string]string{"cmd/main.go": "package main\n"}))
	cliWant(t, "a file directly under cmd", out.problems, []string{"cmd/main.go: not in a directory under cmd"})
}
