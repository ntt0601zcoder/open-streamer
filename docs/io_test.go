package docs_test

// The checks of the inputs and outputs references, reference/inputs.md and
// reference/outputs.md (M6c Task 12, R-DC3). Each compares two sets, so a
// stale entry fails as a missing one does:
//
//   - the entries of the inputs page are the schemes ingest.Schemes()
//     returns, and "<mount>://" for a VOD input;
//   - the rows of its "Query options" tables are the query keys that
//     internal/ingest reads from an input URL, found by reading its source;
//   - the example URLs of the input pages are URLs the parser accepts;
//   - the entries of the outputs page are the outputs of a stream, and its
//     route patterns are those of the media listener.

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// The pages of this file's checks, relative to docs/.
const (
	inputPage  = "reference/inputs.md"
	outputPage = "reference/outputs.md"
)

// inputExamplePages are the pages whose config examples are about inputs:
// TestInputExamplesParse parses the inputs of their YAML blocks.
var inputExamplePages = []string{inputPage, "how-to/pull-a-stream.md", "how-to/fail-over-between-inputs.md"}

// inputDir is the package the query scan reads, relative to the
// repository's root.
const inputDir = "internal/ingest"

// inputMountEntry is the entry of a VOD input, which has no scheme of its
// own: its mount's name stands where the scheme does.
const inputMountEntry = "<mount>://"

// inputFileEntry is the entry of the scheme that Parse knows and refuses.
const inputFileEntry = "file://"

// inputOptionsHeading is the heading of a scheme's table of query options,
// and inputOptionsHeader the header of that table.
const inputOptionsHeading = "Query options"

var inputOptionsHeader = []string{"Key", "Values", "Default", "Meaning"}

// inputDevOnly are the query keys left out of the reference, and
// inputDevCase the case clause that every read of them is in. The reason:
// pace and loop are read only for file://, a form that ParseDev accepts for
// the development tools and Parse refuses (R-V6), so no operator can write
// them. A read of either key anywhere else is an option like any other.
var inputDevOnly = []string{"loop", "pace"}

const inputDevCase = "schemeFile"

// ioEntryProblems compares the entries of p, got (entries' result), with
// want as two sets: a name of want without an entry, and an entry that no
// name of want has (a stale one), are problems. what names the things in
// the messages.
func ioEntryProblems(want []string, got map[string]int, p page, what string) []string {
	var out []string
	for _, w := range want {
		if _, ok := got[w]; !ok {
			out = append(out, fmt.Sprintf("%s: the %s %q has no entry: a ### heading that is one code span", p.path, what, w))
		}
	}
	for name, line := range got {
		if !slices.Contains(want, name) {
			out = append(out, fmt.Sprintf("%s:%d: the entry %q is stale: the code has no such %s", p.path, line, name, what))
		}
	}
	slices.Sort(out)
	return out
}

// ioFixture is a reference page built for a test, at reference/fixture.md.
// Its body starts at line 7 of the file.
func ioFixture(t *testing.T, body string) page {
	t.Helper()
	p, err := parsePage("reference/fixture.md", []byte("---\ntitle: Fixture\ndescription: A fixture.\ntype: reference\n---\n\n"+body))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// ioWant fails the test unless got is one problem for each text of want,
// each holding its text.
func ioWant(t *testing.T, name string, got, want []string) {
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

// ioSpan is a code span outside fences, with the file's line it is on.
type ioSpan struct {
	text string
	line int
}

// ioSpans returns the code spans of p outside its fences.
func ioSpans(p page) []ioSpan {
	_, in := scanFences(p)
	var out []ioSpan
	for i, l := range p.lines {
		if in[i] != outside {
			continue
		}
		for _, s := range codeSpans(l) {
			out = append(out, ioSpan{s.content, p.lineNo(i)})
		}
	}
	return out
}

// ioEntryAt returns the entry that the file's line is in: the code of the
// last "###" entry heading above it, or "" when a "#" or "##" heading, or
// a "###" heading that is no entry, came after that.
func ioEntryAt(p page, line int) string {
	entry := ""
	for _, h := range headings(p) {
		if h.line > line {
			break
		}
		if h.level <= 3 {
			entry = h.code
		}
	}
	return entry
}

// --- Input schemes ---

// inputSchemeEntries are the entries the inputs page must have: every
// scheme Parse knows, as "<scheme>://", and the VOD entry.
func inputSchemeEntries() []string {
	schemes := ingest.Schemes()
	out := make([]string, 0, len(schemes)+1)
	for _, s := range schemes {
		out = append(out, s+"://")
	}
	return append(out, inputMountEntry)
}

// TestInputSchemesDocumented: the entries of reference/inputs.md are the
// schemes ingest.Schemes() returns, each as "<scheme>://", and "<mount>://",
// as two sets.
func TestInputSchemesDocumented(t *testing.T) {
	want := inputSchemeEntries()
	// The list is alive: a pull, a listener, a TLS form with its +insecure
	// twin, the publisher, and the scheme Parse refuses.
	for _, w := range []string{"udp://", "https://", "https+insecure://", "rtmps://", "rtmps+insecure://", "rtsps+insecure://", "publish://", inputFileEntry} {
		if !slices.Contains(want, w) {
			t.Errorf("ingest.Schemes() has no %s", strings.TrimSuffix(w, "://"))
		}
	}
	p := pageAt(t, inputPage)
	for _, msg := range ioEntryProblems(want, entries(t, p), p, "input scheme") {
		t.Error(msg)
	}

	// The comparison, on pages built for the purpose.
	schemes := []string{"srt://", "udp://", inputMountEntry}
	for _, c := range []struct {
		name, body string
		want       []string
		twice      bool
	}{
		{name: "every scheme", body: "## UDP\n\n### `udp://`\n\n### `srt://`\n\n## Files\n\n### `<mount>://`\n"},
		{name: "a missing scheme", body: "### `udp://`\n\n### `<mount>://`\n", want: []string{`the input scheme "srt://" has no entry`}},
		{
			name: "a stale entry", body: "### `udp://`\n\n### `srt://`\n\n### `<mount>://`\n\n### `rist://`\n",
			want: []string{`fixture.md:13: the entry "rist://" is stale`},
		},
		{
			name: "a scheme without its slashes", body: "### `udp`\n\n### `srt://`\n\n### `<mount>://`\n",
			want: []string{`"udp://" has no entry`, `the entry "udp" is stale`},
		},
		{
			name: "a heading that is not one code span", body: "### The `udp://` scheme\n\n### `srt://`\n\n### `<mount>://`\n",
			want: []string{`"udp://" has no entry`},
		},
		{name: "an entry at another level", body: "## `udp://`\n\n### `srt://`\n\n### `<mount>://`\n", want: []string{`"udp://" has no entry`}},
		{name: "an entry twice", body: "### `udp://`\n\n### `srt://`\n\n### `<mount>://`\n\n### `udp://`\n", twice: true},
	} {
		rec := &recorder{TB: t}
		fp := ioFixture(t, c.body)
		ioWant(t, c.name, ioEntryProblems(schemes, entries(rec, fp), fp, "input scheme"), c.want)
		if twice := len(rec.errs) == 1 && strings.Contains(rec.errs[0], "appears twice"); twice != c.twice {
			t.Errorf("%s: the entries' own errors are %q", c.name, rec.errs)
		}
	}
}

// --- Query options: the scan of internal/ingest ---

// inputQuerySite is one place where the sources read a key of a URL's
// query.
type inputQuerySite struct {
	key   string
	at    string   // "internal/ingest/srt.go:30"
	cases []string // the identifiers of the case clause it is in, innermost: ["schemeFile"]; nil outside a switch
}

// inputQueryScan is what inputScanQueries found: the reads it could follow,
// the uses of a query it could not, and the string constants of the
// package.
type inputQueryScan struct {
	sites    []inputQuerySite
	problems []string
	consts   map[string]string
}

// options returns the query keys an operator can write, sorted: the keys
// of the sites, without the reads of inputDevOnly's keys inside
// inputDevCase.
func (s inputQueryScan) options() []string {
	set := map[string]bool{}
	for _, site := range s.sites {
		if slices.Contains(inputDevOnly, site.key) && slices.Equal(site.cases, []string{inputDevCase}) {
			continue
		}
		set[site.key] = true
	}
	return slices.Sorted(maps.Keys(set))
}

// inputParam is one parameter of a function: its name, "" when it has
// none, and whether it is declared url.Values.
type inputParam struct {
	name   string
	values bool
}

// inputCall is a call of a function by its bare name, kept until every
// function is read: the function may turn out to be a helper that reads a
// key it is given.
type inputCall struct {
	name  string
	args  []ast.Expr
	at    string
	cases []string
}

// inputScanner is the state of one inputScanQueries.
type inputScanner struct {
	out     inputQueryScan
	funcs   map[string][]inputParam // the package's functions (no methods), by name
	helpers map[string][]int        // function → the indexes of the parameters it reads as a key
	calls   []inputCall
}

// inputIsValues reports whether e is the type url.Values.
func inputIsValues(e ast.Expr) bool {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	x, ok := sel.X.(*ast.Ident)
	return ok && x.Name == "url" && sel.Sel.Name == "Values"
}

// inputParams returns the parameters of ft, in order.
func inputParams(ft *ast.FuncType) []inputParam {
	var out []inputParam
	if ft.Params == nil {
		return nil
	}
	for _, field := range ft.Params.List {
		v := inputIsValues(field.Type)
		if len(field.Names) == 0 {
			out = append(out, inputParam{values: v})
		}
		for _, n := range field.Names {
			out = append(out, inputParam{name: n.Name, values: v})
		}
	}
	return out
}

// inputUnparen removes the parentheses around e.
func inputUnparen(e ast.Expr) ast.Expr {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			return e
		}
		e = p.X
	}
}

// inputScanQueries reads files, the non-test sources of one package, for
// the keys the package reads from a URL's query.
//
// In each function, a value is a query when it is a call X.Query(), an
// identifier assigned from one (or from url.ParseQuery, or from another
// query), or a parameter declared url.Values, of the function or of a
// function literal inside it. Its keys are the argument of .Get(k) and
// .Has(k) and the index of q[k], where k is a string literal or a string
// constant of the package. A function that reads a key it was given as a
// parameter, such as queryBool(q, key, def), is a helper: the keys are then
// the arguments at its call sites.
//
// Every other use of a query is a problem, since it could read a key the
// scan does not see: another method (Del, Encode), a range over it, a key
// that is neither a literal nor a constant, a query handed to anything but
// a function of the package that declares that parameter url.Values, a
// query stored anywhere but in a local variable, and the type url.Values
// anywhere but as a parameter.
//
// The files are parsed, not type-checked: an identifier is taken by its
// name within one function, so a local that shadows a constant or a
// parameter is not told apart.
func inputScanQueries(files []goFile) inputQueryScan {
	s := &inputScanner{funcs: map[string][]inputParam{}, helpers: map[string][]int{}}
	s.out.consts = map[string]string{}
	for _, f := range files {
		for _, d := range f.ast.Decls {
			switch d := d.(type) {
			case *ast.GenDecl:
				if d.Tok == token.CONST {
					s.constants(d)
				}
			case *ast.FuncDecl:
				if d.Recv == nil {
					s.funcs[d.Name.Name] = inputParams(d.Type)
				}
			}
		}
	}
	for _, f := range files {
		s.strayValues(f)
		for _, d := range f.ast.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				s.function(f, fd)
			}
		}
	}
	for _, c := range s.calls {
		for _, i := range s.helpers[c.name] {
			if i >= len(c.args) {
				continue
			}
			if key, ok := s.literal(c.args[i]); ok {
				s.out.sites = append(s.out.sites, inputQuerySite{key, c.at, c.cases})
			} else {
				s.problem(c.at, "%s is called with a key that is neither a string literal nor a string constant of the package", c.name)
			}
		}
	}
	slices.SortFunc(s.out.sites, func(a, b inputQuerySite) int {
		return strings.Compare(a.key+"\x00"+a.at, b.key+"\x00"+b.at)
	})
	slices.Sort(s.out.problems)
	return s.out
}

func (s *inputScanner) problem(at, format string, a ...any) {
	s.out.problems = append(s.out.problems, at+": "+fmt.Sprintf(format, a...))
}

// constants records the constants of d whose value is one string literal.
func (s *inputScanner) constants(d *ast.GenDecl) {
	for _, sp := range d.Specs {
		vs, ok := sp.(*ast.ValueSpec)
		if !ok || len(vs.Names) != len(vs.Values) {
			continue
		}
		for i, n := range vs.Names {
			if l, ok := inputUnparen(vs.Values[i]).(*ast.BasicLit); ok && l.Kind == token.STRING {
				if v, err := strconv.Unquote(l.Value); err == nil {
					s.out.consts[n.Name] = v
				}
			}
		}
	}
}

// literal returns the string that e is: a string literal, or a string
// constant of the package.
func (s *inputScanner) literal(e ast.Expr) (string, bool) {
	switch k := inputUnparen(e).(type) {
	case *ast.BasicLit:
		if k.Kind == token.STRING {
			v, err := strconv.Unquote(k.Value)
			return v, err == nil
		}
	case *ast.Ident:
		v, ok := s.out.consts[k.Name]
		return v, ok
	}
	return "", false
}

// strayValues reports each url.Values of f that is not the type of a
// parameter: a struct field, a variable, a result or a conversion of that
// type holds a query where the scan does not look.
func (s *inputScanner) strayValues(f goFile) {
	params := map[ast.Expr]bool{}
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if ft, ok := n.(*ast.FuncType); ok && ft.Params != nil {
			for _, field := range ft.Params.List {
				params[field.Type] = true
			}
		}
		return true
	})
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if e, ok := n.(ast.Expr); ok && inputIsValues(e) && !params[e] {
			s.problem(f.at(e.Pos()), "url.Values is used where the scan cannot follow it: only a parameter may have that type")
		}
		return true
	})
}

// function reads one function's body.
func (s *inputScanner) function(f goFile, fd *ast.FuncDecl) {
	queries := map[string]bool{}
	own := map[string]int{} // the function's parameters, by name
	for i, p := range inputParams(fd.Type) {
		if p.name == "" || p.name == "_" {
			continue
		}
		own[p.name] = i
		if p.values {
			queries[p.name] = true
		}
	}
	isQuery := func(e ast.Expr) bool {
		switch e := inputUnparen(e).(type) {
		case *ast.Ident:
			return queries[e.Name]
		case *ast.CallExpr:
			sel, ok := e.Fun.(*ast.SelectorExpr)
			return ok && sel.Sel.Name == "Query" && len(e.Args) == 0
		}
		return false
	}
	parsesQuery := func(e ast.Expr) bool {
		call, ok := inputUnparen(e).(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		x, ok := sel.X.(*ast.Ident)
		return ok && x.Name == "url" && sel.Sel.Name == "ParseQuery"
	}
	var stack []ast.Node
	cases := func() []string {
		for i := len(stack) - 1; i >= 0; i-- {
			cc, ok := stack[i].(*ast.CaseClause)
			if !ok {
				continue
			}
			out := []string{}
			for _, e := range cc.List {
				if id, ok := inputUnparen(e).(*ast.Ident); ok {
					out = append(out, id.Name)
				} else {
					out = append(out, "?")
				}
			}
			return out
		}
		return nil
	}
	hold := func(target ast.Node, pos token.Pos) {
		if id, ok := target.(*ast.Ident); ok {
			if id.Name != "_" {
				queries[id.Name] = true
			}
			return
		}
		s.problem(f.at(pos), "a query is stored where the scan cannot follow it: only a local variable may hold one")
	}
	key := func(e ast.Expr) {
		at := f.at(e.Pos())
		if v, ok := s.literal(e); ok {
			s.out.sites = append(s.out.sites, inputQuerySite{v, at, cases()})
			return
		}
		if id, ok := inputUnparen(e).(*ast.Ident); ok && fd.Recv == nil {
			if i, ok := own[id.Name]; ok {
				if !slices.Contains(s.helpers[fd.Name.Name], i) {
					s.helpers[fd.Name.Name] = append(s.helpers[fd.Name.Name], i)
				}
				return
			}
		}
		s.problem(at, "a query key is neither a string literal nor a string constant of the package")
	}
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return false
		}
		stack = append(stack, n)
		switch n := n.(type) {
		case *ast.FuncLit:
			for _, p := range inputParams(n.Type) {
				if p.values && p.name != "" && p.name != "_" {
					queries[p.name] = true
				}
			}
		case *ast.AssignStmt:
			switch {
			case len(n.Rhs) == 1 && parsesQuery(n.Rhs[0]):
				hold(n.Lhs[0], n.Pos())
			case len(n.Lhs) == len(n.Rhs):
				for i, r := range n.Rhs {
					if isQuery(r) {
						hold(n.Lhs[i], n.Pos())
					}
				}
			}
		case *ast.ValueSpec:
			switch {
			case len(n.Values) == 1 && parsesQuery(n.Values[0]):
				hold(n.Names[0], n.Pos())
			case len(n.Names) == len(n.Values):
				for i, v := range n.Values {
					if isQuery(v) {
						hold(n.Names[i], n.Pos())
					}
				}
			}
		case *ast.RangeStmt:
			if isQuery(n.X) {
				s.problem(f.at(n.Pos()), "a range over a query reads keys the scan cannot see")
			}
		case *ast.IndexExpr:
			if isQuery(n.X) {
				key(n.Index)
			}
		case *ast.CallExpr:
			if sel, ok := n.Fun.(*ast.SelectorExpr); ok && isQuery(sel.X) {
				if (sel.Sel.Name == "Get" || sel.Sel.Name == "Has") && len(n.Args) == 1 {
					key(n.Args[0])
				} else {
					s.problem(f.at(n.Pos()), "%s is called on a query: the scan reads Get, Has and an index only", sel.Sel.Name)
				}
				break
			}
			name := ""
			var ps []inputParam
			switch fn := inputUnparen(n.Fun).(type) {
			case *ast.Ident:
				name, ps = fn.Name, s.funcs[fn.Name]
			case *ast.FuncLit:
				ps = inputParams(fn.Type)
			}
			for i, a := range n.Args {
				if !isQuery(a) {
					continue
				}
				if i >= len(ps) || !ps[i].values {
					s.problem(f.at(a.Pos()), "a query is handed to a call the scan cannot follow: only a function of the package that declares the parameter url.Values may take one")
				}
			}
			if name != "" {
				s.calls = append(s.calls, inputCall{name, n.Args, f.at(n.Pos()), cases()})
			}
		}
		return true
	})
}

// inputQueryFiles returns the sources the query scan reads: the non-test
// Go files of internal/ingest itself.
func inputQueryFiles(t *testing.T) []goFile {
	t.Helper()
	var out []goFile
	for _, f := range goFiles(t, inputDir) {
		if f.dir() == inputDir {
			out = append(out, f)
		}
	}
	return out
}

// inputOptionProblems compares options, the query keys the code reads,
// with the tables below the "Query options" headings of p, as two sets: a
// key without a row and a row no key has (a stale one) are problems. So is
// such a heading that is not a "####" directly below an entry, or that has
// not exactly one table; a table whose header is not inputOptionsHeader;
// and a row whose first cell is not one code span, that repeats a key of
// its table, or that leaves a cell empty.
func inputOptionProblems(options []string, p page) []string {
	var out []string
	add := func(line int, format string, a ...any) {
		out = append(out, fmt.Sprintf("%s:%d: ", p.path, line)+fmt.Sprintf(format, a...))
	}
	names := map[string]bool{}
	var heads []heading
	entry := ""
	for _, h := range headings(p) {
		if h.level == 3 && h.code != "" {
			names[h.code] = true
		}
		if h.level <= 3 {
			entry = ""
			if h.level == 3 {
				entry = h.code
			}
		}
		if h.text != inputOptionsHeading || h.code != "" {
			continue
		}
		heads = append(heads, h)
		if h.level != 4 || entry == "" {
			add(h.line, "a %q heading is a #### heading directly below a scheme's entry", inputOptionsHeading)
		}
	}
	rowAt := map[string]int{}
	perEntry := map[string]int{}
	tablesFound := 0
	for _, tb := range tables(p) {
		n := len(tb.under)
		if n == 0 || tb.under[n-1] != inputOptionsHeading {
			continue
		}
		tablesFound++
		if n >= 2 && names[tb.under[n-2]] {
			perEntry[tb.under[n-2]]++
			if perEntry[tb.under[n-2]] == 2 {
				add(tb.line, "the entry %q has two %q tables", tb.under[n-2], inputOptionsHeading)
			}
		}
		if !slices.Equal(tb.header, inputOptionsHeader) {
			add(tb.line, "a %q table has the header %q, want %q", inputOptionsHeading, tb.header, inputOptionsHeader)
			continue
		}
		seen := map[string]bool{}
		for i, row := range tb.rows {
			line := tb.line + 2 + i
			if len(row) != len(inputOptionsHeader) {
				add(line, "the row has %d cells, want %d", len(row), len(inputOptionsHeader))
				continue
			}
			key := strings.Trim(row[0], "`")
			if key == "" || row[0] != "`"+key+"`" || strings.ContainsAny(key, "` \t") {
				add(line, "the Key cell %q is not one code span holding a key and nothing else", row[0])
				continue
			}
			if seen[key] {
				add(line, "the key %q has two rows in one table", key)
				continue
			}
			seen[key] = true
			if _, ok := rowAt[key]; !ok {
				rowAt[key] = line
			}
			if !slices.Contains(options, key) {
				add(line, "the row of %q is stale: %s reads no such key from a URL's query", key, inputDir)
			}
			for c, cell := range row[1:] {
				if cell == "" {
					add(line, "the %s cell of %q is empty", inputOptionsHeader[c+1], key)
				}
			}
		}
	}
	if tablesFound != len(heads) {
		out = append(out, fmt.Sprintf("%s: %d %q headings and %d tables below them: each heading has one table",
			p.path, len(heads), inputOptionsHeading, tablesFound))
	}
	for _, o := range options {
		if _, ok := rowAt[o]; !ok {
			out = append(out, fmt.Sprintf("%s: the query option %q has no row in a %q table", p.path, o, inputOptionsHeading))
		}
	}
	slices.Sort(out)
	return out
}

// TestInputQueryOptionsDocumented: the first cells of the rows below every
// "#### Query options" heading of reference/inputs.md are the query keys
// that internal/ingest reads from an input URL, as two sets.
func TestInputQueryOptionsDocumented(t *testing.T) {
	scan := inputScanQueries(inputQueryFiles(t))
	for _, msg := range scan.problems {
		t.Errorf("%s (the scan must follow every read of a query: see inputScanQueries)", msg)
	}
	options := scan.options()
	// The scan is alive: a key read from a url.Values parameter, one from a
	// variable assigned from Query(), one from Query() itself, one by an
	// index, and one by an index with a constant. And it reads queries
	// only: no other Get, and no option of the development file forms.
	for _, w := range []string{"mode", "latency", "iface", "transport", "variant"} {
		if !slices.Contains(options, w) {
			t.Errorf("the scan of %s did not find the query option %q: %q", inputDir, w, options)
		}
	}
	for _, w := range append([]string{"videocodecid", "Content-Type", "Content-Range"}, inputDevOnly...) {
		if slices.Contains(options, w) {
			t.Errorf("the scan of %s took %q for a query option an operator can write", inputDir, w)
		}
	}

	// The named exception holds: the development keys are read (or the
	// exception is stale), the case they are read in is the file scheme's,
	// and Parse refuses that scheme whatever its query.
	for _, k := range inputDevOnly {
		if !slices.ContainsFunc(scan.sites, func(s inputQuerySite) bool { return s.key == k }) {
			t.Errorf("%s no longer reads the query key %q: remove it from inputDevOnly", inputDir, k)
		}
	}
	if got := scan.consts[inputDevCase]; got+"://" != inputFileEntry {
		t.Errorf("the constant %s is %q, want the scheme of %s", inputDevCase, got, inputFileEntry)
	}
	if _, err := ingest.Parse("file:///clips/a.ts?loop=1&pace=0"); !errors.Is(err, ingest.ErrFileInput) {
		t.Errorf("ingest.Parse of a file URL: %v, want ErrFileInput: its query options are an operator's now, so document them", err)
	}

	for _, msg := range inputOptionProblems(options, pageAt(t, inputPage)) {
		t.Error(msg)
	}
}

// TestInputQueryScan checks the scan TestInputQueryOptionsDocumented rests
// on, on sources built for the purpose: what it reads, what it leaves
// alone, and every use of a query it must refuse to pass over.
func TestInputQueryScan(t *testing.T) {
	scan := inputScanQueries(goSources(t, map[string]string{
		"internal/ingest/parse.go": `package ingest

import "net/url"

const (
	schemeFile = "file"
	schemeSRT  = "srt"
	variantKey = "variant"
	joined     = schemeSRT + "x"
)

func parse(raw string) error {
	u, _ := url.Parse(raw)
	q := u.Query()
	switch u.Scheme {
	case schemeFile:
		pace, _ := queryBool(q, "pace", true)
		_ = pace
	case schemeSRT, "udp":
		_, _ = queryBool(q, "fec", false)
		_ = (q).Get("mode")
	default:
		_ = q.Has("other")
	}
	_ = parseRTSP(u, q)
	if vs, ok := u.Query()[variantKey]; ok {
		_ = vs
	}
	_ = u.Query().Get("iface")
	also := q
	_ = also.Get("alias")
	var late = u.Query()
	_ = late["late"]
	more, _ := url.ParseQuery(u.RawQuery)
	_ = more.Get("parsed")
	func(inner url.Values) { _ = inner.Get("literal") }(q)
	return nil
}

func parseRTSP(u *url.URL, q url.Values) error {
	_, ok := q["transport"]
	_ = ok
	return nil
}

func queryBool(q url.Values, key string, def bool) (bool, error) {
	_, ok := q[key]
	return ok || def, nil
}

type reader struct{ props props }

type props map[string]string

func (p props) Get(k string) string { return p[k] }

func (r reader) codec(h interface{ Get(string) string }) string {
	return r.props.Get("videocodecid") + h.Get("Content-Type")
}
`,
		"internal/ingest/parse_test.go": "package ingest\n\nfunc testOnly(q url.Values) { _ = q.Get(\"test-only\") }\n",
	}))
	got := make([]string, 0, len(scan.sites))
	for _, s := range scan.sites {
		got = append(got, fmt.Sprintf("%s %s %q", s.key, s.at, s.cases))
	}
	want := []string{
		`alias internal/ingest/parse.go:31 []`,
		`fec internal/ingest/parse.go:20 ["schemeSRT" "?"]`,
		`iface internal/ingest/parse.go:29 []`,
		`late internal/ingest/parse.go:33 []`,
		`literal internal/ingest/parse.go:36 []`,
		`mode internal/ingest/parse.go:21 ["schemeSRT" "?"]`,
		`other internal/ingest/parse.go:23 []`,
		`pace internal/ingest/parse.go:17 ["schemeFile"]`,
		`parsed internal/ingest/parse.go:35 []`,
		`transport internal/ingest/parse.go:41 []`,
		`variant internal/ingest/parse.go:26 []`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("sites:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if len(scan.problems) != 0 {
		t.Errorf("problems: %q", scan.problems)
	}
	// pace is left out inside the file scheme's case, and nowhere else.
	if got, want := scan.options(), []string{"alias", "fec", "iface", "late", "literal", "mode", "other", "parsed", "transport", "variant"}; !slices.Equal(got, want) {
		t.Errorf("options %q, want %q", got, want)
	}
	if scan.consts["variantKey"] != "variant" || scan.consts["schemeFile"] != "file" {
		t.Errorf("constants: %q", scan.consts)
	}
	if _, ok := scan.consts["joined"]; ok {
		t.Error("a constant that is no single literal was taken for one")
	}

	elsewhere := inputScanQueries(goSources(t, map[string]string{"internal/ingest/a.go": `package ingest

import "net/url"

const schemeFile = "file"

func parse(u *url.URL, scheme string) {
	switch scheme {
	case schemeFile:
		_ = u.Query().Get("loop")
	case "udp", schemeFile:
		_ = u.Query().Get("pace")
	}
	_ = u.Query().Has("loop")
}
`}))
	if got := elsewhere.options(); !slices.Equal(got, []string{"loop", "pace"}) {
		t.Errorf("a development key read outside the file scheme's own case is an option: got %q", got)
	}

	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{
			"a key from a variable", `func f(u *url.URL, k string) { name := k + "x"; _ = u.Query().Get(name) }`,
			[]string{"a.go:5: a query key is neither a string literal nor a string constant"},
		},
		{
			"a key built by joining", `func f(u *url.URL) { _ = u.Query()["a"+"b"] }`,
			[]string{"a query key is neither a string literal nor a string constant"},
		},
		{
			"a key that is a constant of no single literal", "const k = \"a\" + \"b\"\n\nfunc f(u *url.URL) { _ = u.Query().Has(k) }",
			[]string{"a.go:7: a query key is neither"},
		},
		{
			"a key that is a method's parameter", `func (r reader) f(q url.Values, key string) { _ = q.Get(key) }`,
			[]string{"a query key is neither"},
		},
		{
			"a helper called with a variable", "func h(q url.Values, key string) string { return q.Get(key) }\n\nfunc f(u *url.URL, k string) { _ = h(u.Query(), k) }",
			[]string{"a.go:7: h is called with a key that is neither"},
		},
		{
			"a range over a query", `func f(u *url.URL) { for k := range u.Query() { _ = k } }`,
			[]string{"a range over a query reads keys the scan cannot see"},
		},
		{
			"another method", `func f(u *url.URL) { q := u.Query(); q.Del("a"); _ = q.Encode() }`,
			[]string{"Del is called on a query", "Encode is called on a query"},
		},
		{
			"a query handed to another package", `func f(u *url.URL) { other.Read(u.Query()) }`,
			[]string{"a query is handed to a call the scan cannot follow"},
		},
		{
			"a query handed to a parameter of another type", "func h(m map[string][]string) {}\n\nfunc f(u *url.URL) { h(u.Query()) }",
			[]string{"a.go:7: a query is handed to a call the scan cannot follow"},
		},
		{
			"a query stored in a field", `func f(r *reader, u *url.URL) { r.q = u.Query() }`,
			[]string{"a query is stored where the scan cannot follow it"},
		},
		{
			"a field of the type", `type reader struct{ q url.Values }`,
			[]string{"a.go:5: url.Values is used where the scan cannot follow it"},
		},
		{
			"a result of the type", `func f(u *url.URL) url.Values { return nil }`,
			[]string{"url.Values is used where the scan cannot follow it"},
		},
		{
			"a literal of the type", `func f() { v := url.Values{}; _ = v }`,
			[]string{"url.Values is used where the scan cannot follow it"},
		},
	} {
		src := "package ingest\n\nimport \"net/url\"\n\n" + c.body + "\n"
		ioWant(t, c.name, inputScanQueries(goSources(t, map[string]string{"internal/ingest/a.go": src})).problems, c.want)
	}

	// The comparison with the page.
	const row = "| `mode` | `caller` | `caller` | How it connects. |\n"
	const head = "| Key | Values | Default | Meaning |\n|---|---|---|---|\n"
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{
			"every option, one of them under two schemes",
			"### `srt://`\n\n#### Query options\n\n" + head + row + "| `latency` | A number. | `120` | The latency. |\n\n### `rtmp://`\n\n#### Query options\n\n" + head + row, nil,
		},
		{"a missing option", "### `srt://`\n\n#### Query options\n\n" + head + row, []string{`the query option "latency" has no row`}},
		{
			"a stale row", "### `srt://`\n\n#### Query options\n\n" + head + row + "| `latency` | A number. | `120` | The latency. |\n| `fec` | A number. | None | Gone. |\n",
			[]string{`fixture.md:15: the row of "fec" is stale`},
		},
		{
			"a key twice in one table", "### `srt://`\n\n#### Query options\n\n" + head + row + row + "| `latency` | A number. | `120` | The latency. |\n",
			[]string{`fixture.md:14: the key "mode" has two rows in one table`},
		},
		{
			"a first cell that is not one code span", "### `srt://`\n\n#### Query options\n\n" + head + row + "| `latency` or `delay` | A number. | `120` | The latency. |\n",
			[]string{"is not one code span holding a key", `"latency" has no row`},
		},
		{
			"an empty cell", "### `srt://`\n\n#### Query options\n\n" + head + row + "| `latency` | A number. |  | The latency. |\n",
			[]string{`the Default cell of "latency" is empty`},
		},
		{
			"a short row", "### `srt://`\n\n#### Query options\n\n" + head + row + "| `latency` | A number. | The latency. |\n",
			[]string{"the row has 3 cells, want 4", `"latency" has no row`},
		},
		{
			"another header", "### `srt://`\n\n#### Query options\n\n| Key | Meaning |\n|---|---|\n| `mode` | How. |\n| `latency` | The latency. |\n",
			[]string{"has the header", `"mode" has no row`, `"latency" has no row`},
		},
		{
			"a heading without a table", "### `srt://`\n\n#### Query options\n\n" + head + row + "| `latency` | A number. | `120` | The latency. |\n\n### `udp://`\n\n#### Query options\n\nNone.\n",
			[]string{"2 \"Query options\" headings and 1 tables below them"},
		},
		{
			"two tables in one entry", "### `srt://`\n\n#### Query options\n\n" + head + row + "\nAnd:\n\n" + head + "| `latency` | A number. | `120` | The latency. |\n",
			[]string{`the entry "srt://" has two "Query options" tables`, "1 \"Query options\" headings and 2 tables"},
		},
		{
			"a heading at another level", "### `srt://`\n\n### Query options\n\n" + head + row + "| `latency` | A number. | `120` | The latency. |\n",
			[]string{"is a #### heading directly below a scheme's entry"},
		},
		{
			"a heading outside an entry", "## SRT\n\n#### Query options\n\n" + head + row + "| `latency` | A number. | `120` | The latency. |\n",
			[]string{"is a #### heading directly below a scheme's entry"},
		},
		{
			"a table under another heading", "### `srt://`\n\n#### Options\n\n" + head + row + "| `latency` | A number. | `120` | The latency. |\n",
			[]string{`"mode" has no row`, `"latency" has no row`},
		},
	} {
		ioWant(t, c.name, inputOptionProblems([]string{"latency", "mode"}, ioFixture(t, c.body)), c.want)
	}
}

// --- Input examples ---

// inputExample is an input a page shows: in a code span of the inputs
// reference (a URL alone) or in a YAML block (a URL with its options).
type inputExample struct {
	in   ingest.Input
	line int
	file bool // shown in the entry of the scheme Parse refuses: it must be refused
}

// inputURLRE is a code span that is one URL and nothing else.
var inputURLRE = regexp.MustCompile(`^([A-Za-z][A-Za-z0-9+.-]*)://(\S*)$`)

// inputSpanExamples returns the input URLs p shows in code spans: each
// span that is one URL whose scheme, once its placeholders are filled in,
// is an input scheme or the mount that <mount> stands for. A scheme alone,
// as an entry's heading is, is no example, but for publish://, which is a
// whole URL.
func inputSpanExamples(p page) []inputExample {
	schemes := ingest.Schemes()
	mount := strings.TrimSuffix(substitute(inputMountEntry), "://")
	var out []inputExample
	for _, s := range ioSpans(p) {
		u := substitute(s.text)
		m := inputURLRE.FindStringSubmatch(u)
		if m == nil || !slices.Contains(schemes, strings.ToLower(m[1])) && m[1] != mount {
			continue
		}
		if m[2] == "" && u != spec.PublishURL {
			continue
		}
		out = append(out, inputExample{in: ingest.Input{URL: u}, line: s.line, file: ioEntryAt(p, s.line) == inputFileEntry})
	}
	return out
}

// inputBlockExamples returns the inputs of p's config examples: every item
// of an "inputs" list in a yaml stream, yaml fragment, yaml config or json
// stream block, placeholders filled in, as the pipeline opens it.
func inputBlockExamples(p page) ([]inputExample, []string) {
	var out []inputExample
	var problems []string
	for _, f := range fences(p) {
		info := strings.Join(strings.Fields(f.info), " ")
		if !slices.Contains([]string{"yaml stream", "yaml fragment", "yaml config", "json stream"}, info) {
			continue
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(substitute(f.body)), &doc); err != nil {
			problems = append(problems, fmt.Sprintf("%s:%d: %s: %v", p.path, f.line, info, err))
			continue
		}
		var walk func(n *yaml.Node)
		walk = func(n *yaml.Node) {
			if n.Kind == yaml.MappingNode {
				for i := 0; i+1 < len(n.Content); i += 2 {
					if n.Content[i].Value != "inputs" || n.Content[i+1].Kind != yaml.SequenceNode {
						continue
					}
					for _, item := range n.Content[i+1].Content {
						var in spec.Input
						if err := item.Decode(&in); err != nil {
							problems = append(problems, fmt.Sprintf("%s:%d: an input does not decode: %v", p.path, f.line+item.Line, err))
							continue
						}
						out = append(out, inputExample{line: f.line + item.Line, in: ingest.Input{
							URL: in.URL, Program: in.Program, PIDs: in.PIDs,
							Headers: ingest.NewHeaders(in.Headers), Timeout: time.Duration(in.TimeoutSec) * time.Second,
						}})
					}
				}
			}
			for _, c := range n.Content {
				walk(c)
			}
		}
		walk(&doc)
	}
	return out, problems
}

// inputExampleProblems parses each example as the server does before it
// runs a stream (ingest.ParseInput): an example that is refused is a
// problem, and so is one in the file entry that is not refused as a file.
func inputExampleProblems(p page, examples []inputExample) []string {
	var out []string
	for _, e := range examples {
		_, err := ingest.ParseInput(e.in)
		switch {
		case e.file && !errors.Is(err, ingest.ErrFileInput):
			out = append(out, fmt.Sprintf("%s:%d: an example of the %s entry is not refused as a file input: %v", p.path, e.line, inputFileEntry, err))
		case !e.file && err != nil:
			out = append(out, fmt.Sprintf("%s:%d: the server refuses the example input: %v", p.path, e.line, err))
		}
	}
	return out
}

// TestInputExamplesParse: the input URLs that reference/inputs.md shows in
// code spans, and the inputs of the config examples of the input pages,
// are inputs the server accepts (ingest.ParseInput, with their options),
// and those of the file:// entry are refused as file inputs. Every entry
// of the inputs reference shows at least one such URL.
func TestInputExamplesParse(t *testing.T) {
	p := pageAt(t, inputPage)
	examples := inputSpanExamples(p)
	shown := map[string]bool{}
	for _, e := range examples {
		shown[ioEntryAt(p, e.line)] = true
	}
	for name, line := range entries(t, p) {
		if !shown[name] {
			t.Errorf("%s:%d: the entry %q shows no example URL in a code span", p.path, line, name)
		}
	}
	for _, msg := range inputExampleProblems(p, examples) {
		t.Error(msg)
	}
	blocks := 0
	for _, rel := range inputExamplePages {
		bp := pageAt(t, rel)
		list, problems := inputBlockExamples(bp)
		blocks += len(list)
		for _, msg := range append(problems, inputExampleProblems(bp, list)...) {
			t.Error(msg)
		}
	}
	if blocks == 0 {
		t.Errorf("no config example of %q holds an input", inputExamplePages)
	}

	// The check, on a page built for the purpose.
	fp := ioFixture(t, strings.Join([]string{
		"### `udp://`",
		"",
		"`udp://233.252.0.1:5000` and `udp://233.252.0.1` and the heading's `udp://` alone.",
		"A player's `https://example.net/live/cam1/hls/index.m3u8`, and `not://a-scheme`.",
		"",
		"### `publish://`",
		"",
		"`publish://` and `publish://live/cam1`.",
		"",
		"### `<mount>://`",
		"",
		"`<mount>://<path>`, `movies://clips/a.ts` and `<mount>://clips/a.txt`.",
		"",
		"### `file://`",
		"",
		"`file:///srv/media/a.ts` is refused, and `udp://233.252.0.1:5000` is not.",
		"",
		"```yaml stream",
		"name: cam1",
		"inputs:",
		"  - url: rtsp://<user>:<password>@camera.example.net/stream1",
		"    program: 2",
		"  - url: udp://233.252.0.1:5000",
		"    program: 2",
		"    pids: [258]",
		"  - url: https://origin.example.net/live.m3u8",
		"    headers:",
		"      Authorization: <header-value>",
		"    timeout_sec: 20",
		"```",
		"",
		"```yaml fragment",
		"templates:",
		"  - name: cams",
		"    inputs:",
		"      - url: srt://:9000",
		"```",
		"",
		"```yaml other",
		"inputs:",
		"  - url: nothing://here",
		"```",
	}, "\n"))
	spans := inputSpanExamples(fp)
	if len(spans) != 11 {
		t.Errorf("the fixture's span examples: %d, want 11: %+v", len(spans), spans)
	}
	ioWant(t, "span examples", inputExampleProblems(fp, spans), []string{
		`fixture.md:9: the server refuses the example input: ingest: parse udp://233.252.0.1: invalid port`,
		`fixture.md:14: the server refuses the example input`, // publish://live/cam1
		`fixture.md:18: the server refuses the example input: ingest: parse movies://clips/a.txt`,
		`fixture.md:22: an example of the file:// entry is not refused as a file input`,
	})
	list, problems := inputBlockExamples(fp)
	if len(list) != 4 || len(problems) != 0 {
		t.Errorf("the fixture's block examples: %d and problems %q, want 4 and none", len(list), problems)
	}
	ioWant(t, "block examples", inputExampleProblems(fp, list), []string{
		`fixture.md:27: the server refuses the example input: ingest: parse rtsp://ops:xxxxx@camera.example.net/stream1: program and pids are for MPEG-TS inputs`,
		`fixture.md:42: the server refuses the example input: ingest: parse srt://:9000: no host and no mode`,
	})
}

// --- Outputs ---

// outputNames are the entries the outputs page must have: the outputs a
// stream can be served on (stream.Out*), and its pushes.
var outputNames = []string{
	string(stream.OutHLS), string(stream.OutDASH), string(stream.OutHTTPTS),
	string(stream.OutRTMP), string(stream.OutRTSP), string(stream.OutSRT), "push",
}

// outputSettings are the keys of a stream's outputs block that are no
// output, each with the reason. The page names each of them in code.
var outputSettings = map[string]string{
	"play_auth":      "a switch over every output of the stream",
	"srt_passphrase": "a setting of the srt output",
}

// outputKeys returns the yaml keys of t, the type of a stream's outputs
// block, that are an output: every boolean key and every list, but for the
// keys of settings. A field of another type that settings does not name is
// a problem: the check cannot tell whether it is an output.
func outputKeys(t reflect.Type, settings map[string]string) (outputs, problems []string) {
	for i := range t.NumField() {
		f := t.Field(i)
		key, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
		if key == "" || key == "-" {
			problems = append(problems, fmt.Sprintf("the field %s of %s has no yaml key", f.Name, t.Name()))
			continue
		}
		if _, ok := settings[key]; ok {
			continue
		}
		if k := f.Type.Kind(); k == reflect.Bool || k == reflect.Slice {
			outputs = append(outputs, key)
			continue
		}
		problems = append(problems, fmt.Sprintf("the key %q of %s is neither an output (a boolean or a list) nor a named setting: say which in docs/io_test.go, and document it", key, t.Name()))
	}
	return outputs, problems
}

// outputRoutePath is a media route's pattern without its method: "GET
// /live/{stream}/stream.ts" is "/live/{stream}/stream.ts".
func outputRoutePath(pattern string) string {
	if i := strings.LastIndexByte(pattern, ' '); i >= 0 {
		return pattern[i+1:]
	}
	return pattern
}

// outputLiveRE is a code span that is the path of one file of a stream on
// the media listener, /live/<name>/<dir>/<file>, without a query.
var outputLiveRE = regexp.MustCompile(`^/live/[^/{}?]+/([^/{}?]+)/([^/{}?]+)$`)

// outputProblems checks the outputs page p:
//
//   - its entries are names, as two sets;
//   - each of patterns, the media listener's route patterns, is in a code
//     span or a code block without its method, and each code span that has
//     the shape of a route pattern (a path with a "{") is one of them, so a
//     stale pattern fails too;
//   - each setting is named in a code span;
//   - each code span that is the path of a live file names a file of an
//     output (server.LiveOutputs), and of the output whose entry it is in.
func outputProblems(names []string, got map[string]int, patterns []string, settings map[string]string, p page) []string {
	out := ioEntryProblems(names, got, p, "output")
	spans := ioSpans(p)
	fenced := fences(p)
	blocks := make([]string, 0, len(fenced))
	for _, f := range fenced {
		blocks = append(blocks, f.body)
	}
	paths := make([]string, 0, len(patterns))
	for _, pattern := range patterns {
		path := outputRoutePath(pattern)
		paths = append(paths, path)
		inSpan := slices.ContainsFunc(spans, func(s ioSpan) bool { return s.text == path })
		inBlock := slices.ContainsFunc(blocks, func(b string) bool { return slices.Contains(strings.Fields(b), path) })
		if !inSpan && !inBlock {
			out = append(out, fmt.Sprintf("%s: the media route %q is in no code span and no code block, as %q", p.path, pattern, path))
		}
	}
	for _, s := range spans {
		if strings.HasPrefix(s.text, "/") && strings.Contains(s.text, "{") && !strings.ContainsAny(s.text, " \t") && !slices.Contains(paths, s.text) {
			out = append(out, fmt.Sprintf("%s:%d: the route pattern %q is stale: the media listener has no such route", p.path, s.line, s.text))
		}
		m := outputLiveRE.FindStringSubmatch(substitute(s.text))
		if m == nil {
			continue
		}
		outs := server.LiveOutputs(m[1], m[2])
		entry := ioEntryAt(p, s.line)
		switch {
		case len(outs) == 0:
			out = append(out, fmt.Sprintf("%s:%d: %q is a file of no output", p.path, s.line, s.text))
		case slices.Contains(names, entry) && !slices.Contains(outs, stream.Output(entry)):
			out = append(out, fmt.Sprintf("%s:%d: %q is a file of %q, not of the entry %q it is in", p.path, s.line, s.text, outs, entry))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(settings)) {
		if !slices.ContainsFunc(spans, func(s ioSpan) bool { return s.text == key || s.text == "outputs."+key }) {
			out = append(out, fmt.Sprintf("%s: the outputs key %q (%s) is named in no code span", p.path, key, settings[key]))
		}
	}
	slices.Sort(out)
	return out
}

// TestOutputsDocumented: the entries of reference/outputs.md are the
// outputs of a stream and "push", as two sets; every key of spec.Outputs is
// one of them or a named setting (the guard); and every route pattern of
// the media listener is on the page, without its method, in code.
func TestOutputsDocumented(t *testing.T) {
	// The guard: the outputs block has no key this check does not know.
	keys, problems := outputKeys(reflect.TypeFor[spec.Outputs](), outputSettings)
	for _, msg := range problems {
		t.Error(msg)
	}
	if missing, extra := eventDiff(outputNames, keys); len(missing)+len(extra) > 0 {
		t.Errorf("spec.Outputs and the outputs of this check differ: stream.Out* or push without a key %q, a key that is no known output %q", missing, extra)
	}
	block := reflect.TypeFor[spec.Outputs]()
	for key := range outputSettings {
		if !slices.ContainsFunc(reflect.VisibleFields(block), func(f reflect.StructField) bool {
			name, _, _ := strings.Cut(f.Tag.Get("yaml"), ",")
			return name == key
		}) {
			t.Errorf("outputSettings names %q, which is no key of spec.Outputs: the exception is stale", key)
		}
	}

	patterns := server.MediaPatterns()
	if len(patterns) == 0 {
		t.Fatal("server.MediaPatterns() is empty")
	}
	p := pageAt(t, outputPage)
	for _, msg := range outputProblems(outputNames, entries(t, p), patterns, outputSettings, p) {
		t.Error(msg)
	}

	// The guard, on types built for the purpose.
	type fine struct {
		HLS    bool     `yaml:"hls,omitempty"`
		Push   []string `yaml:"push"`
		Secret string   `yaml:"srt_passphrase"`
		Auth   bool     `yaml:"play_auth"`
	}
	if keys, problems := outputKeys(reflect.TypeFor[fine](), outputSettings); !slices.Equal(keys, []string{"hls", "push"}) || len(problems) != 0 {
		t.Errorf("outputKeys of a known block: %q, %q", keys, problems)
	}
	type grown struct {
		HLS     bool   `yaml:"hls"`
		WebRTC  bool   `yaml:"webrtc"`
		Latency int    `yaml:"latency_ms"`
		Hidden  string `yaml:"-"`
	}
	keys, problems = outputKeys(reflect.TypeFor[grown](), outputSettings)
	if !slices.Equal(keys, []string{"hls", "webrtc"}) {
		t.Errorf("outputKeys of a block with a new output: %q", keys)
	}
	ioWant(t, "a block with unknown keys", problems, []string{`the key "latency_ms" of grown is neither an output`, "the field Hidden of grown has no yaml key"})

	// The page check, on pages built for the purpose.
	names := []string{"hls", "dash", "push"}
	routes := []string{"GET /live/{stream}/stream.ts", "/live/{stream}/{dir}/{file}"}
	settings := map[string]string{"play_auth": "a switch"}
	const good = "`play_auth`, `/live/{stream}/stream.ts` and `/live/{stream}/{dir}/{file}`.\n\n" +
		"### `hls`\n\n`/live/<stream>/hls/index.m3u8` and `/live/<name>_<label>/cmaf/master.m3u8`.\n\n" +
		"### `dash`\n\n`/live/<stream>/cmaf/index.mpd`\n\n### `push`\n"
	for _, c := range []struct {
		name, body string
		want       []string
	}{
		{"every output and route", good, nil},
		{
			"a route in a block, the setting under its full key",
			strings.Replace(strings.Replace(good, "`/live/{stream}/stream.ts`", "this:\n\n```text\nGET /live/{stream}/stream.ts\n```\n", 1), "`play_auth`", "`outputs.play_auth`", 1), nil,
		},
		{"a missing output", strings.Replace(good, "### `push`\n", "", 1), []string{`the output "push" has no entry`}},
		{"a stale output", good + "\n### `webrtc`\n", []string{`the entry "webrtc" is stale: the code has no such output`}},
		{
			"a missing route", strings.Replace(good, "`/live/{stream}/stream.ts`", "the TS route", 1),
			[]string{`the media route "GET /live/{stream}/stream.ts" is in no code span and no code block`},
		},
		{
			"a route only inside a longer word of a block", strings.Replace(good, "`/live/{stream}/stream.ts`", "this:\n\n```text\nhttp://example.net/live/{stream}/stream.ts\n```\n", 1),
			[]string{`the media route "GET /live/{stream}/stream.ts" is in no code span`},
		},
		{"a stale route", good + "\n`/vod/{mount}/{file}` too.\n", []string{`fixture.md:19: the route pattern "/vod/{mount}/{file}" is stale`}},
		{
			"a route with its method in the span", strings.Replace(good, "`/live/{stream}/stream.ts`", "`GET /live/{stream}/stream.ts`", 1),
			[]string{`the media route "GET /live/{stream}/stream.ts" is in no code span`},
		},
		{"a setting that is not named", strings.Replace(good, "`play_auth`", "The switch", 1), []string{`the outputs key "play_auth" (a switch) is named in no code span`}},
		{"a file of no output", good + "\n`/live/<stream>/webrtc/offer.sdp`\n", []string{`"/live/<stream>/webrtc/offer.sdp" is a file of no output`}},
		{
			"a file under another output's entry", strings.Replace(good, "`/live/<stream>/cmaf/index.mpd`", "`/live/<stream>/hls/index.m3u8`", 1),
			[]string{`"/live/<stream>/hls/index.m3u8" is a file of ["hls"], not of the entry "dash" it is in`},
		},
	} {
		fp := ioFixture(t, c.body)
		ioWant(t, c.name, outputProblems(names, entries(t, fp), routes, settings, fp), c.want)
	}
	if got := outputRoutePath("/dvr/{stream}/{file}"); got != "/dvr/{stream}/{file}" {
		t.Errorf("outputRoutePath of a pattern without a method: %q", got)
	}
}
