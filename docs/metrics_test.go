package docs_test

// The checks of the metrics reference, reference/metrics.md (M6c Task 9,
// R-DC3): the rows of its Metric tables are exactly the metric names the
// Go sources hold, each with the type its name gives it; no metric name is
// put together at run time, where a source scan cannot see it; and a
// metric name written on any page is one the server has.

import (
	"fmt"
	"go/ast"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// metricsPage is the metrics reference, relative to docs/.
const metricsPage = "reference/metrics.md"

// metricPages are the pages that are about metrics. On them a name
// starting with go_ or process_ is read as a metric too
// (TestMetricMentionsExist); on any other page those two prefixes may be
// anything, a Go identifier in an example for one.
var metricPages = []string{metricsPage, "how-to/monitor-with-prometheus.md"}

// metricHeader is the header of a table that lists metrics. Only a table
// whose header's first cell is "Metric" counts: the page's other tables
// (label values, for one) are not read.
var metricHeader = []string{"Metric", "Type", "Labels", "Meaning"}

// metricNameRE is the shape of a metric name of the server: the families
// of Open Streamer, of the Go runtime and of the process.
var metricNameRE = regexp.MustCompile(`^(openstreamer|go|process)_[a-z0-9_]*[a-z0-9]$`)

// metricPrefixRE is a string that only starts a metric name: a prefix
// alone, or a name cut at an underscore.
var metricPrefixRE = regexp.MustCompile(`^(openstreamer|go|process)_([a-z0-9_]*_)?$`)

// metricLabelRE is a label name as the Labels cell writes it.
var metricLabelRE = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)

// metricNoLabels is the Labels cell of a metric that has none.
const metricNoLabels = "None"

// metricLiteral is a string literal of a Go file with its place.
type metricLiteral struct {
	value, at string
}

// metricLiterals returns the string literals of f, unquoted.
func metricLiterals(f goFile) []metricLiteral {
	var out []metricLiteral
	ast.Inspect(f.ast, func(n ast.Node) bool {
		l, ok := n.(*ast.BasicLit)
		if !ok || l.Kind != token.STRING {
			return true
		}
		if s, err := strconv.Unquote(l.Value); err == nil {
			out = append(out, metricLiteral{s, f.at(l.Pos())})
		}
		return true
	})
	return out
}

// metricNamesIn returns the string literals of files that have the shape
// of a metric name (metricNameRE), each once, sorted. A name is found
// wherever it is written: as an argument, as a constant, or in a table of
// names that a loop writes.
func metricNamesIn(files []goFile) []string {
	seen := map[string]bool{}
	var out []string
	for _, f := range files {
		for _, l := range metricLiterals(f) {
			if metricNameRE.MatchString(l.value) && !seen[l.value] {
				seen[l.value] = true
				out = append(out, l.value)
			}
		}
	}
	slices.Sort(out)
	return out
}

// metricNames returns the metric names of the server: those of every
// non-test Go file under internal/ and cmd/.
func metricNames(t *testing.T) []string {
	t.Helper()
	return metricNamesIn(goFiles(t, "internal", "cmd"))
}

// metricType is the type a metric's name gives it: metrics.Writer refuses
// a counter whose name does not end in _total, and
// TestMetricNamesAreLiterals refuses a gauge whose name does.
func metricType(name string) string {
	if strings.HasSuffix(name, "_total") {
		return "counter"
	}
	return "gauge"
}

// metricTableProblems compares names with the rows of p's Metric tables as
// two sets: a name without a row, a row no name has (a stale one) and a
// name with two rows are problems. So is a row whose first cell is not one
// code span holding a name, whose type is not its name's, whose labels are
// not code spans (or metricNoLabels), or that has no meaning.
func metricTableProblems(names []string, p page) []string {
	var problems []string
	rowAt := map[string]int{}
	found := false
	for _, tb := range tables(p) {
		if len(tb.header) == 0 || tb.header[0] != metricHeader[0] {
			continue
		}
		found = true
		if !slices.Equal(tb.header, metricHeader) {
			problems = append(problems, fmt.Sprintf("%s:%d: a Metric table has the header %q, want %q", p.path, tb.line, tb.header, metricHeader))
			continue
		}
		for i, row := range tb.rows {
			line := tb.line + 2 + i
			if len(row) != len(metricHeader) {
				problems = append(problems, fmt.Sprintf("%s:%d: the row has %d cells, want %d", p.path, line, len(row), len(metricHeader)))
				continue
			}
			name := strings.Trim(row[0], "`")
			if row[0] != "`"+name+"`" || !metricNameRE.MatchString(name) {
				problems = append(problems, fmt.Sprintf("%s:%d: the Metric cell %q is not one code span holding a metric name and nothing else", p.path, line, row[0]))
				continue
			}
			if first, ok := rowAt[name]; ok {
				problems = append(problems, fmt.Sprintf("%s:%d: the metric %q has two rows (first at line %d)", p.path, line, name, first))
				continue
			}
			rowAt[name] = line
			if want := metricType(name); row[1] != want {
				problems = append(problems, fmt.Sprintf("%s:%d: the metric %q has the type %q, want %q", p.path, line, name, row[1], want))
			}
			labels := spans(row[2])
			if row[2] != metricNoLabels && (len(labels) == 0 || "`"+strings.Join(labels, "`, `")+"`" != row[2]) {
				problems = append(problems, fmt.Sprintf("%s:%d: the Labels cell of %q is %q, want code spans joined by \", \", or %s",
					p.path, line, name, row[2], metricNoLabels))
			}
			for _, l := range labels {
				if !metricLabelRE.MatchString(l) {
					problems = append(problems, fmt.Sprintf("%s:%d: %q is no label name, in the row of %q", p.path, line, l, name))
				}
			}
			if len(slices.Compact(slices.Sorted(slices.Values(labels)))) != len(labels) {
				problems = append(problems, fmt.Sprintf("%s:%d: the row of %q names a label twice", p.path, line, name))
			}
			if row[3] == "" {
				problems = append(problems, fmt.Sprintf("%s:%d: the metric %q has no meaning", p.path, line, name))
			}
		}
	}
	if !found {
		problems = append(problems, fmt.Sprintf("%s: no table has a header that starts with %q", p.path, metricHeader[0]))
	}
	for _, name := range names {
		if _, ok := rowAt[name]; !ok {
			problems = append(problems, fmt.Sprintf("%s: the metric %q has no row in a Metric table", p.path, name))
		}
	}
	for name, line := range rowAt {
		if !slices.Contains(names, name) {
			problems = append(problems, fmt.Sprintf("%s:%d: the row of %q is stale: no Go source holds that name", p.path, line, name))
		}
	}
	slices.Sort(problems)
	return problems
}

// metricFixture is a page built for a test.
func metricFixture(t *testing.T, rel, body string) page {
	t.Helper()
	p, err := parsePage(rel, []byte("---\ntitle: Metrics\ndescription: A fixture.\ntype: reference\n---\n\n"+body))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// metricWant fails the test unless got is one problem for each text of
// want, each holding its text.
func metricWant(t *testing.T, name string, got, want []string) {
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

// TestMetricsDocumented: the first cells of the rows of reference/metrics.md's
// Metric tables are the metric names of the Go sources, as sets, and each
// row's type is "counter" exactly when its name ends in _total.
func TestMetricsDocumented(t *testing.T) {
	names := metricNames(t)
	// The scan is alive: a family of each prefix, one written from a
	// constant, one from a table of names, and one of a file for one
	// system only.
	for _, w := range []string{
		"openstreamer_build_info", "openstreamer_play_refused_total", "openstreamer_push_connects_total",
		"go_goroutines", "process_start_time_seconds", "process_open_fds",
	} {
		if !slices.Contains(names, w) {
			t.Errorf("the scan of the Go sources did not find %s", w)
		}
	}
	for _, msg := range metricTableProblems(names, pageAt(t, metricsPage)) {
		t.Error(msg)
	}

	// The scan reads what it should, on sources built for the purpose.
	src := goSources(t, map[string]string{
		"internal/a/collect.go": `package a

const refused = "openstreamer_a_refused_total"

var table = []struct{ name, help string }{{"openstreamer_a_tabled_total", "Help text."}}

func collect(w writer) {
	w.Gauge("openstreamer_a_up", "Whether openstreamer_not_a_name is up.", 1)
	w.Counter(refused, "Refusals.", 1)
	_ = []string{"openstreamer", "go_", "process_x_", "Openstreamer_x", "openstreamer_A", "go_goroutines ", "golang_x", "openstreamer-x"}
}
`,
		"internal/a/collect_linux.go": "//go:build linux\n\npackage a\n\nconst fds = \"process_open_fds\"\n",
		"internal/a/collect_test.go":  "package a\n\nconst inATest = \"openstreamer_a_test_only_total\"\n",
		"internal/a/testdata/x.go":    "package x\n\nconst inTestdata = \"openstreamer_a_testdata_total\"\n",
		"cmd/tool/main.go":            "package main\n\nconst n = `go_tool_runs_total`\n\nfunc main() {}\n",
	})
	scanned := metricNamesIn(src)
	wantScan := []string{"go_tool_runs_total", "openstreamer_a_refused_total", "openstreamer_a_tabled_total", "openstreamer_a_up", "process_open_fds"}
	if !slices.Equal(scanned, wantScan) {
		t.Errorf("the scan found %q, want %q", scanned, wantScan)
	}

	// The comparison fails both ways, on pages built for the purpose.
	two := []string{"openstreamer_a_up", "openstreamer_a_refused_total"}
	const head = "## Streams\n\n| Metric | Type | Labels | Meaning |\n|---|---|---|---|\n"
	const up = "| `openstreamer_a_up` | gauge | `stream` | Whether it is up. |\n"
	const refused = "| `openstreamer_a_refused_total` | counter | `output`, `reason` | Refusals. |\n"
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"the same sets", head + up + refused, nil},
		{"two tables", head + up + "\n## More\n\n| Metric | Type | Labels | Meaning |\n|---|---|---|---|\n" + refused, nil},
		{"no labels", head + strings.Replace(up, "`stream`", "None", 1) + refused, nil},
		{"a metric without a row", head + up, []string{`the metric "openstreamer_a_refused_total" has no row`}},
		{"a stale row", head + up + refused + "| `openstreamer_a_gone_total` | counter | None | Gone. |\n", []string{`the row of "openstreamer_a_gone_total" is stale`}},
		{"a metric twice", head + up + refused + up, []string{`the metric "openstreamer_a_up" has two rows (first at line 11)`}},
		{"a counter called a gauge", head + up + strings.Replace(refused, "counter", "gauge", 1), []string{`"openstreamer_a_refused_total" has the type "gauge", want "counter"`}},
		{"a gauge called a counter", head + strings.Replace(up, "gauge", "counter", 1) + refused, []string{`"openstreamer_a_up" has the type "counter", want "gauge"`}},
		{"a type in code", head + strings.Replace(up, "gauge", "`gauge`", 1) + refused, []string{"has the type \"`gauge`\", want \"gauge\""}},
		{
			"a table with another header does not count",
			head + up + "\n| Label | Meaning |\n|---|---|\n| `openstreamer_a_refused_total` | Not a row. |\n",
			[]string{`the metric "openstreamer_a_refused_total" has no row`},
		},
		{
			"a table that lists a metric under another header's first cell",
			"| Name | Type | Labels | Meaning |\n|---|---|---|---|\n" + up + refused,
			[]string{`no table has a header that starts with "Metric"`, `"openstreamer_a_up" has no row`, `"openstreamer_a_refused_total" has no row`},
		},
		{
			"a Metric table with other columns",
			"| Metric | Meaning |\n|---|---|\n| `openstreamer_a_up` | Up. |\n",
			[]string{`a Metric table has the header ["Metric" "Meaning"]`, `"openstreamer_a_up" has no row`, `"openstreamer_a_refused_total" has no row`},
		},
		{"a row with a cell too few", head + up + "| `openstreamer_a_refused_total` | counter | Refusals. |\n", []string{`the row has 3 cells, want 4`, `"openstreamer_a_refused_total" has no row`}},
		{"a name outside a code span", head + up + strings.Replace(refused, "`openstreamer_a_refused_total`", "openstreamer_a_refused_total", 1), []string{`the Metric cell "openstreamer_a_refused_total" is not one code span holding a metric name`, `"openstreamer_a_refused_total" has no row`}},
		{
			"a name with its labels in the first cell",
			head + up + strings.Replace(refused, "`openstreamer_a_refused_total`", "`openstreamer_a_refused_total{reason}`", 1),
			[]string{"the Metric cell \"`openstreamer_a_refused_total{reason}`\" is not one code span holding a metric name", `"openstreamer_a_refused_total" has no row`},
		},
		{"labels as text", head + strings.Replace(up, "`stream`", "stream", 1) + refused, []string{`the Labels cell of "openstreamer_a_up" is "stream"`}},
		{"labels with a word between", head + up + strings.Replace(refused, "`output`, `reason`", "`output` and `reason`", 1), []string{"the Labels cell of \"openstreamer_a_refused_total\" is \"`output` and `reason`\""}},
		{"an empty Labels cell", head + strings.Replace(up, "`stream`", "", 1) + refused, []string{`the Labels cell of "openstreamer_a_up" is ""`}},
		{"a label that is no name", head + strings.Replace(up, "`stream`", "`stream=\"a\"`", 1) + refused, []string{`is no label name, in the row of "openstreamer_a_up"`}},
		{"a label twice", head + up + strings.Replace(refused, "`output`, `reason`", "`reason`, `reason`", 1), []string{`the row of "openstreamer_a_refused_total" names a label twice`}},
		{"no meaning", head + strings.Replace(up, "Whether it is up.", "", 1) + refused, []string{`the metric "openstreamer_a_up" has no meaning`}},
		{"no table", "Prose alone.\n", []string{`no table has a header that starts with "Metric"`, `"openstreamer_a_up" has no row`, `"openstreamer_a_refused_total" has no row`}},
	} {
		metricWant(t, tc.name, metricTableProblems(two, metricFixture(t, metricsPage, tc.body)), tc.want)
	}
}

// metricLiteralProblems returns what would hide a metric from the scan of
// TestMetricsDocumented, or give the page a wrong type:
//   - a call .Counter(…) or .Gauge(…) whose first argument, the name, holds
//     a + or a call: a name put together at run time;
//   - a string literal that only starts a metric name (metricPrefixRE), or
//     that starts with openstreamer_ and is no whole name, such as a format
//     string: the pieces of such a name;
//   - a .Gauge whose name, a literal or a constant of the same file, ends
//     in _total, or a .Counter whose name does not: the page reads the type
//     from the name (metricType).
func metricLiteralProblems(files []goFile) []string {
	var problems []string
	for _, f := range files {
		for _, l := range metricLiterals(f) {
			switch {
			case metricPrefixRE.MatchString(l.value):
				problems = append(problems, fmt.Sprintf("%s: the literal %q only starts a metric name: write every metric name whole", l.at, l.value))
			case strings.HasPrefix(l.value, "openstreamer_") && !metricNameRE.MatchString(l.value):
				problems = append(problems, fmt.Sprintf("%s: the literal %q starts like a metric name and is none: write every metric name whole", l.at, l.value))
			}
		}
		// The constants and variables of the file that are one string
		// literal, by name: enough to read the name of a call such as
		// w.Counter(refused, …).
		consts := map[string]string{}
		ast.Inspect(f.ast, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.ValueSpec:
				for i, id := range x.Names {
					if i < len(x.Values) {
						if s, ok := metricString(x.Values[i]); ok {
							consts[id.Name] = s
						}
					}
				}
			case *ast.AssignStmt:
				for i, lhs := range x.Lhs {
					if id, ok := lhs.(*ast.Ident); ok && i < len(x.Rhs) && x.Tok == token.DEFINE {
						if s, ok := metricString(x.Rhs[i]); ok {
							consts[id.Name] = s
						}
					}
				}
			}
			return true
		})
		ast.Inspect(f.ast, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok || len(call.Args) == 0 {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Counter" && sel.Sel.Name != "Gauge" {
				return true
			}
			arg := call.Args[0]
			built := false
			ast.Inspect(arg, func(m ast.Node) bool {
				switch x := m.(type) {
				case *ast.BinaryExpr:
					built = built || x.Op == token.ADD
				case *ast.CallExpr:
					built = true
				}
				return !built
			})
			if built {
				problems = append(problems, fmt.Sprintf("%s: the name of a .%s is put together (a + or a call): write it as one string literal, so that the docs check finds it",
					f.at(arg.Pos()), sel.Sel.Name))
				return true
			}
			name, ok := metricString(arg)
			if id, isID := arg.(*ast.Ident); !ok && isID {
				name, ok = consts[id.Name]
			}
			if !ok || !metricNameRE.MatchString(name) {
				return true
			}
			if want := map[string]string{"Counter": "counter", "Gauge": "gauge"}[sel.Sel.Name]; metricType(name) != want {
				problems = append(problems, fmt.Sprintf("%s: %s is written as a %s: a counter's name ends in _total, and no gauge's does", f.at(arg.Pos()), name, want))
			}
			return true
		})
	}
	slices.Sort(problems)
	return problems
}

// metricString is the value of e when e is one string literal, in
// parentheses or not.
func metricString(e ast.Expr) (string, bool) {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = p.X
	}
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(l.Value)
	return s, err == nil
}

// TestMetricNamesAreLiterals: every metric name of the server is written
// whole, as one string literal, so that TestMetricsDocumented's scan of
// the sources sees every one of them.
func TestMetricNamesAreLiterals(t *testing.T) {
	for _, msg := range metricLiteralProblems(goFiles(t, "internal", "cmd")) {
		t.Error(msg)
	}

	const head = "package a\n\nimport \"fmt\"\n\nfunc collect(w writer, kind string, names []string) {\n"
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"literals, a constant, a selector and an index", `	const refused = "openstreamer_a_refused_total"
	w.Counter("openstreamer_a_started_total", "Help.", 1)
	w.Gauge(("openstreamer_a_up"), "Help.", 1)
	w.Counter(refused, "Help.", 1)
	for _, f := range table {
		w.Counter(f.name, f.help, 1)
	}
	w.Gauge(names[0], "Help.", 1)
	_ = fmt.Sprintf("%d openstreamer streams", 1)
`, nil},
		{"a name joined with +", `	w.Counter("openstreamer_a_"+kind+"_total", "Help.", 1)
`, []string{`internal/a/collect.go:6: the name of a .Counter is put together`, `internal/a/collect.go:6: the literal "openstreamer_a_" only starts a metric name`}},
		{"a name from a call", `	w.Gauge(fmt.Sprintf("openstreamer_a_%s", kind), "Help.", 1)
`, []string{`the name of a .Gauge is put together`, `the literal "openstreamer_a_%s" starts like a metric name and is none`}},
		{"a name from a function", `	w.Gauge(nameOf(kind), "Help.", 1)
`, []string{`the name of a .Gauge is put together`}},
		{"a name joined before the call", `	name := "openstreamer_a_" + kind
	w.Gauge(name, "Help.", 1)
`, []string{`internal/a/collect.go:6: the literal "openstreamer_a_" only starts a metric name`}},
		{"a suffix joined to a whole name", `	w.Counter("openstreamer_a_x"+"_total", "Help.", 1)
`, []string{`the name of a .Counter is put together`}},
		{"the prefix alone", `	const prefix = "openstreamer_"
`, []string{`the literal "openstreamer_" only starts a metric name`}},
		{"a runtime prefix", `	_ = []string{"go_", "process_cpu_"}
`, []string{`the literal "go_" only starts`, `the literal "process_cpu_" only starts`}},
		{"a format string", `	_ = "openstreamer_%s_total"
`, []string{`the literal "openstreamer_%s_total" starts like a metric name and is none`}},
		{"a gauge named like a counter", `	w.Gauge("openstreamer_a_things_total", "Help.", 1)
`, []string{`openstreamer_a_things_total is written as a gauge`}},
		{"a gauge named like a counter, by a constant", `	const things = "openstreamer_a_things_total"
	w.Gauge(things, "Help.", 1)
`, []string{`internal/a/collect.go:7: openstreamer_a_things_total is written as a gauge`}},
		{"a counter named like a gauge", `	name := "openstreamer_a_things"
	w.Counter(name, "Help.", 1)
`, []string{`openstreamer_a_things is written as a counter`}},
		{"another Counter method", `	stats.Counter(kind).Add(1)
	w.Gauge(stats.Counter("x").Name(), "Help.", 1)
`, []string{`internal/a/collect.go:7: the name of a .Gauge is put together`}},
	} {
		src := goSources(t, map[string]string{
			"internal/a/collect.go":      head + tc.body + "}\n",
			"internal/a/collect_test.go": "package a\n\nconst prefix = \"openstreamer_\"\n\nfunc f(w writer, k string) { w.Gauge(\"openstreamer_\"+k, \"Help.\", 1) }\n",
		})
		metricWant(t, tc.name, metricLiteralProblems(src), tc.want)
	}
}

// metricMentionRE is a word that starts as a metric name does.
var metricMentionRE = regexp.MustCompile(`\b(openstreamer|go|process)_[A-Za-z0-9_]*`)

// metricMentionProblems returns the words of p, in prose and in code, that
// are written as a metric name and are none of names: a metric that was
// renamed or removed, still used in a query or an alert. A word that ends
// in an underscore, as in openstreamer_dvr_*, stands for the names it
// starts. With all false only the openstreamer_ prefix is read.
func metricMentionProblems(names []string, p page, all bool) []string {
	var problems []string
	for i, line := range p.lines {
		for _, m := range metricMentionRE.FindAllString(line, -1) {
			if !all && !strings.HasPrefix(m, "openstreamer_") {
				continue
			}
			ok := slices.Contains(names, m)
			if strings.HasSuffix(m, "_") {
				ok = slices.ContainsFunc(names, func(n string) bool { return strings.HasPrefix(n, m) })
			}
			if !ok {
				problems = append(problems, fmt.Sprintf("%s:%d: %s is no metric of the server", p.path, p.lineNo(i), m))
			}
		}
	}
	return problems
}

// TestMetricMentionsExist: a metric name written on any page of the site,
// in a query, an alert rule or a sentence, is a metric the server has.
func TestMetricMentionsExist(t *testing.T) {
	names := metricNames(t)
	for _, p := range loadPages(t) {
		for _, msg := range metricMentionProblems(names, p, slices.Contains(metricPages, p.path)) {
			t.Error(msg)
		}
	}

	two := []string{"openstreamer_a_up", "openstreamer_a_refused_total", "go_goroutines"}
	for _, tc := range []struct {
		name, body string
		all        bool
		want       []string
	}{
		{"names in prose, in a span and in a fence", "Alert on `openstreamer_a_up`.\n\n```text\nexpr: rate(openstreamer_a_refused_total{reason=\"held\"}[5m]) > 0\n```\n", false, nil},
		{"a group of names", "The `openstreamer_a_*` series, and `openstreamer_*`.\n", false, nil},
		{"a removed name", "```text\nexpr: openstreamer_a_down == 1\n```\n", false, []string{`metrics.md:8: openstreamer_a_down is no metric of the server`}},
		{"a name cut short", "See `openstreamer_a_refused`.\n", false, []string{`openstreamer_a_refused is no metric`}},
		{"a name with more after it", "See `openstreamer_a_up_seconds` and `openstreamer_a_upTime`.\n", false, []string{`openstreamer_a_up_seconds is no metric`, `openstreamer_a_upTime is no metric`}},
		{"a group no name starts", "The `openstreamer_b_*` series.\n", false, []string{`openstreamer_b_ is no metric`}},
		{"the runtime's names, on a metrics page", "`go_goroutines`, `go_threads` and `process_open_fds`.\n", true, []string{`go_threads is no metric`, `process_open_fds is no metric`}},
		{"the runtime's prefixes, on another page", "Run `go_threads`, or `process_open_fds`.\n", false, nil},
		{"the binary's name is no metric", "Run `openstreamer -config` and read `openstreamer.yaml`, as the user `openstreamer`.\n", true, nil},
	} {
		metricWant(t, tc.name, metricMentionProblems(two, metricFixture(t, metricsPage, tc.body), tc.all), tc.want)
	}
}
