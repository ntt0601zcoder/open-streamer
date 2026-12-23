package wire

// The check of the wire protocol's reference page (M6c Task 20, R-DC3):
// docs/reference/wire-protocol.md states the protocol's Version, and its
// message table lists the envelope's field numbers as wire.go defines them,
// no more and no fewer. A new message type fails here until it is
// documented, and so does a version bump.

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// wireDocPage is the reference page, relative to this package's directory.
const wireDocPage = "../../../docs/reference/wire-protocol.md"

// wireVersionRE is the page's one line that states the version.
var wireVersionRE = regexp.MustCompile(`^This page describes version (\d+) of the protocol\.$`)

// wireEnvelopeRE is the name of an envelope field constant: f and a
// message type's name.
var wireEnvelopeRE = regexp.MustCompile(`^f[A-Z][A-Za-z]*$`)

// wireCellRE is a message cell: one code span holding a type's name.
var wireCellRE = regexp.MustCompile("^`([A-Z][A-Za-z]*)`$")

// wireEnvelope reads the f* constants of the Go source src: message name
// (without the f) → field number. A constant of that shape whose value is
// not an integer literal is a problem, so that an iota or an expression
// cannot hide a number from the check.
func wireEnvelope(src []byte) (map[string]int, []string, error) {
	f, err := parser.ParseFile(token.NewFileSet(), "wire.go", src, parser.SkipObjectResolution)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]int{}
	var problems []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		for _, s := range g.Specs {
			vs := s.(*ast.ValueSpec)
			for i, name := range vs.Names {
				if !wireEnvelopeRE.MatchString(name.Name) {
					continue
				}
				var lit *ast.BasicLit
				if i < len(vs.Values) {
					lit, _ = vs.Values[i].(*ast.BasicLit)
				}
				if lit == nil || lit.Kind != token.INT {
					problems = append(problems, fmt.Sprintf("the constant %s has no integer literal for a value", name.Name))
					continue
				}
				n, err := strconv.Atoi(lit.Value)
				if err != nil {
					problems = append(problems, fmt.Sprintf("the constant %s = %s is no decimal number", name.Name, lit.Value))
					continue
				}
				out[strings.TrimPrefix(name.Name, "f")] = n
			}
		}
	}
	return out, problems, nil
}

// wireDocProblems compares the page doc with the protocol's version and
// its envelope (message name → field number): the page must hold exactly
// one version line, naming version, and one message table (its header
// starting "Number | Message") whose rows are envelope as a set. A row
// the envelope has not (a stale one), a message without a row, a number
// or name given twice, and a row whose number or name is not as the code
// has it are problems. Lines inside a fenced code block are neither
// version lines nor table rows.
func wireDocProblems(doc string, version int, envelope map[string]int) []string {
	var problems []string
	lines := wireUnfenced(strings.Split(strings.ReplaceAll(doc, "\r\n", "\n"), "\n"))
	var versions []string
	for _, l := range lines {
		if m := wireVersionRE.FindStringSubmatch(l); m != nil {
			versions = append(versions, m[1])
		}
	}
	switch {
	case len(versions) == 0:
		problems = append(problems, "no line states the version: want \"This page describes version N of the protocol.\"")
	case len(versions) > 1:
		problems = append(problems, fmt.Sprintf("%d lines state the version, want one", len(versions)))
	case versions[0] != strconv.Itoa(version):
		problems = append(problems, fmt.Sprintf("the page states version %s, the code's Version is %d", versions[0], version))
	}

	tables := 0
	byName := map[string]int{}   // name → its row's line
	byNumber := map[int]string{} // number → name
	for i := 0; i+1 < len(lines); i++ {
		head := wireCells(lines[i])
		if len(head) < 2 || head[0] != "Number" || head[1] != "Message" || !strings.HasPrefix(strings.TrimSpace(lines[i+1]), "|") {
			continue
		}
		tables++
		for j := i + 2; j < len(lines) && strings.HasPrefix(strings.TrimSpace(lines[j]), "|"); j++ {
			line := j + 1
			row := append(wireCells(lines[j]), "", "")
			n, err := strconv.Atoi(row[0])
			m := wireCellRE.FindStringSubmatch(row[1])
			if err != nil || m == nil {
				problems = append(problems, fmt.Sprintf("line %d: the row %q does not start with a number and a message name in code", line, lines[j]))
				continue
			}
			name := m[1]
			if first, ok := byName[name]; ok {
				problems = append(problems, fmt.Sprintf("line %d: the message %s has two rows (first at line %d)", line, name, first))
				continue
			}
			if other, ok := byNumber[n]; ok {
				problems = append(problems, fmt.Sprintf("line %d: the number %d is given to %s and to %s", line, n, other, name))
				continue
			}
			byName[name], byNumber[n] = line, name
			want, ok := envelope[name]
			switch {
			case !ok:
				problems = append(problems, fmt.Sprintf("line %d: the row of %s is stale: wire.go has no f%s", line, name, name))
			case want != n:
				problems = append(problems, fmt.Sprintf("line %d: the row gives %s the number %d, wire.go's f%s is %d", line, name, n, name, want))
			}
		}
	}
	if tables != 1 {
		problems = append(problems, fmt.Sprintf("%d message tables (a header starting \"| Number | Message |\"), want one", tables))
	}
	for _, name := range slices.Sorted(maps.Keys(envelope)) {
		if _, ok := byName[name]; !ok {
			problems = append(problems, fmt.Sprintf("the message %s (field %d) has no row", name, envelope[name]))
		}
	}
	return problems
}

// wireUnfenced returns lines with every line of a fenced code block,
// fences included, blanked, so that line numbers stay as on the page. A
// fence is a line of three or more backticks or tildes, after any
// indentation; the block ends at a fence of the same character at least
// as long, or at the end of the page.
func wireUnfenced(lines []string) []string {
	out := slices.Clone(lines)
	open := ""
	for i, l := range lines {
		t := strings.TrimSpace(l)
		run := ""
		for _, c := range "`~" {
			if n := len(t) - len(strings.TrimLeft(t, string(c))); n >= 3 {
				run = t[:n]
			}
		}
		switch {
		case open == "" && run != "":
			open = run
		case open != "" && run != "" && run[0] == open[0] && len(run) >= len(open) && strings.TrimSpace(t[len(run):]) == "":
			open = ""
		case open == "":
			continue
		}
		out[i] = ""
	}
	return out
}

// wireCells splits a table row into its trimmed cells, without the outer
// pipes. A line that is no row has no cells.
func wireCells(row string) []string {
	row = strings.TrimSpace(row)
	if !strings.HasPrefix(row, "|") {
		return nil
	}
	row = strings.TrimSuffix(strings.TrimPrefix(row, "|"), "|")
	cells := strings.Split(row, "|")
	for i, c := range cells {
		cells[i] = strings.TrimSpace(c)
	}
	return cells
}

// TestWireDocMatches: the reference page states Version and lists every
// message type of the envelope with its field number, and nothing else.
func TestWireDocMatches(t *testing.T) {
	src, err := os.ReadFile("wire.go")
	if err != nil {
		t.Fatal(err)
	}
	envelope, problems, err := wireEnvelope(src)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range problems {
		t.Error("wire.go: " + p)
	}
	// The scan is alive: it finds the first and the last message type.
	if envelope["Hello"] != fHello || envelope["SetAudioGain"] != fSetAudioGain {
		t.Fatalf("wire.go's envelope read as %v, want Hello=%d and SetAudioGain=%d among them", envelope, fHello, fSetAudioGain)
	}
	doc, err := os.ReadFile(filepath.FromSlash(wireDocPage))
	if err != nil {
		t.Fatalf("the reference page: %v", err)
	}
	for _, p := range wireDocProblems(string(doc), Version, envelope) {
		t.Error("docs/reference/wire-protocol.md: " + p)
	}
}

// TestWireDocProblems: the comparison fails both ways, on pages built for
// the purpose, and the constant scan refuses a number it cannot read.
func TestWireDocProblems(t *testing.T) {
	envelope := map[string]int{"Hello": 1, "Configure": 2}
	const version = "This page describes version 3 of the protocol.\n\n"
	const head = "| Number | Message | Direction | Meaning |\n|---|---|---|---|\n"
	const hello = "| 1 | `Hello` | Child to host | The first message. |\n"
	const configure = "| 2 | `Configure` | Host to child | The ladder. |\n"
	for _, tc := range []struct {
		name, doc string
		want      []string
	}{
		{"the same", version + head + hello + configure, nil},
		{"rows in another order", version + head + configure + hello, nil},
		{"a message without a row", version + head + hello, []string{"the message Configure (field 2) has no row"}},
		{"a stale row", version + head + hello + configure + "| 3 | `Frame` | Both | Gone. |\n", []string{"the row of Frame is stale"}},
		{"a wrong number", version + head + hello + strings.Replace(configure, "| 2 |", "| 4 |", 1), []string{"gives Configure the number 4, wire.go's fConfigure is 2"}},
		{"a row twice", version + head + hello + configure + hello, []string{"the message Hello has two rows (first at line 5)"}},
		{"a number twice", version + head + hello + strings.Replace(configure, "| 2 |", "| 1 |", 1), []string{"the number 1 is given to Hello and to Configure", "the message Configure (field 2) has no row"}},
		{"a name outside code", version + head + strings.Replace(hello, "`Hello`", "Hello", 1) + configure, []string{"does not start with a number and a message name in code", "the message Hello (field 1) has no row"}},
		{"another version", strings.Replace(version, "3", "2", 1) + head + hello + configure, []string{"the page states version 2, the code's Version is 3"}},
		{"no version", head + hello + configure, []string{"no line states the version"}},
		{"two versions", version + version + head + hello + configure, []string{"2 lines state the version"}},
		{"no table", version, []string{"0 message tables", "Hello (field 1) has no row", "Configure (field 2) has no row"}},
		{"two tables", version + head + hello + "\n" + head + configure, []string{"2 message tables"}},
		{"a table in a fence", version + head + hello + configure + "\n```text\n" + head + "| 3 | `Frame` | Both | Gone. |\n```\n", nil},
		{"a version in a fence", version + "~~~~\n" + strings.Replace(version, "3", "2", 1) + "~~~\n~~~~\n" + head + hello + configure, nil},
		{"a fence left open", version + head + hello + configure + "```\n" + head + hello, nil},
	} {
		got := wireDocProblems(tc.doc, 3, envelope)
		if len(got) != len(tc.want) {
			t.Errorf("%s: problems %q, want %d holding %q", tc.name, got, len(tc.want), tc.want)
			continue
		}
		for _, w := range tc.want {
			if !slices.ContainsFunc(got, func(g string) bool { return strings.Contains(g, w) }) {
				t.Errorf("%s: no problem holding %q in %q", tc.name, w, got)
			}
		}
	}

	for _, tc := range []struct {
		name, src string
		want      map[string]int
		problem   string
	}{
		{"literals", "package wire\n\nconst (\n\tfA = 1\n\tfB = 2\n\tother = 3\n)\n", map[string]int{"A": 1, "B": 2}, ""},
		{"iota", "package wire\n\nconst (\n\tfA = iota + 1\n\tfB\n)\n", map[string]int{}, "fA has no integer literal"},
		{"hexadecimal", "package wire\n\nconst fA = 0x1\n", map[string]int{}, "fA = 0x1 is no decimal number"},
	} {
		got, problems, err := wireEnvelope([]byte(tc.src))
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if !maps.Equal(got, tc.want) {
			t.Errorf("%s: envelope %v, want %v", tc.name, got, tc.want)
		}
		if tc.problem == "" && len(problems) > 0 || tc.problem != "" && !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, tc.problem) }) {
			t.Errorf("%s: problems %q, want one holding %q", tc.name, problems, tc.problem)
		}
	}
}
