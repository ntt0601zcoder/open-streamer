package events

import (
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// repoFile reads a file of the repository, relative to its root.
func repoFile(t *testing.T, rel string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", filepath.FromSlash(rel)))
	require.NoError(t, err, rel)
	return string(b)
}

// section returns the part of a Markdown text under the heading named
// title, up to the next heading of the same or a higher level, and whether
// there is one.
func section(text, title string) (string, bool) {
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		level := len(l) - len(strings.TrimLeft(l, "#"))
		if level == 0 || strings.TrimSpace(l[level:]) != title {
			continue
		}
		end := len(lines)
		for j := i + 1; j < len(lines); j++ {
			lv := len(lines[j]) - len(strings.TrimLeft(lines[j], "#"))
			if lv > 0 && lv <= level && strings.HasPrefix(lines[j][lv:], " ") {
				end = j
				break
			}
		}
		return strings.Join(lines[i:end], "\n"), true
	}
	return "", false
}

// The pages of the documentation site that describe the events and the
// webhook targets (M6c Task 11); README's Webhooks section moved there.
const (
	eventsPage   = "docs/reference/events.md"
	webhooksPage = "docs/how-to/send-webhooks.md"
)

// TestDocsSayOptIn checks the two rules M6.4 changed in M6.3's texts
// (R-SE18): the seq gap rule and the default events filter.
//
// Each check is a strings.Contains under assert.True or assert.False:
// assert.Contains prints the whole text it searched when it fails, and a
// page is some 30 KB.
func TestDocsSayOptIn(t *testing.T) {
	stale := []string{
		"default every event",
		"empty means every event",
		"no `events` or `streams` filter",
		"unfiltered target",
	}
	for _, f := range []string{
		"README.md", "SECURITY.md", "cmd/openstreamer/openstreamer.example.yaml", "internal/api/openapi.json",
		"internal/events/doc.go", "internal/config/doc.go", "internal/config/webhooks.go",
		"internal/webhook/webhook.go", "internal/webhook/doc.go",
		eventsPage, webhooksPage,
	} {
		text := strings.ToLower(repoFile(t, f))
		for _, s := range stale {
			assert.False(t, strings.Contains(text, s), "%s holds the stale text %q", f, s)
		}
	}

	// The package's doc, and the site's two pages, which say what README's
	// Webhooks section said: the filter that is every event, and that the
	// family is opt-in.
	for _, f := range []string{"internal/events/doc.go", eventsPage, webhooksPage} {
		text := repoFile(t, f)
		for _, s := range []string{`["*", "session.*"]`, "opt-in"} {
			assert.True(t, strings.Contains(text, s), "%s lacks %q", f, s)
		}
	}
	// The reference's table has a row for each event of the family.
	table, ok := section(repoFile(t, eventsPage), "Events")
	require.True(t, ok, "%s has no Events section", eventsPage)
	for _, typ := range sessionTypes {
		row := "| `" + string(typ) + "` |"
		assert.True(t, strings.Contains(table, row), "the Events section of %s lacks a row %q", eventsPage, row)
	}
}

// dataFields returns the names of the JSON fields of the data struct t, an
// embedded struct's among them, in order.
func dataFields(t reflect.Type) []string {
	out := []string{}
	for f := range t.Fields() {
		if f.Anonymous {
			out = append(out, dataFields(f.Type)...)
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		out = append(out, name)
	}
	return out
}

// mdTable is one Markdown table: the cells of its header row and of each
// body row, trimmed.
type mdTable struct {
	head []string
	rows [][]string
}

// col returns the index of the column whose header cell is name, or -1.
func (m mdTable) col(name string) int { return slices.Index(m.head, name) }

// mdTables returns the tables of a Markdown text, in order.
//
// It is a small parser for the events page, not the scanner of the docs
// package: that one is in package docs_test, and the data types these
// tests compare with are unexported, so neither side can import the other.
// Its limit is that it splits a row at every "|", also at one inside a code
// span or after a backslash. The events page has no such cell, and a row
// split that way has more cells than its header, which the tests that use
// this report.
func mdTables(text string) []mdTable {
	var out []mdTable
	n := 0 // the lines of the table that is open
	for line := range strings.SplitSeq(text, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 2 || line[0] != '|' || line[len(line)-1] != '|' {
			n = 0
			continue
		}
		cells := strings.Split(line[1:len(line)-1], "|")
		rule := true
		for i, c := range cells {
			cells[i] = strings.TrimSpace(c)
			rule = rule && cells[i] != "" && strings.Trim(cells[i], "-:") == ""
		}
		switch {
		case n == 0:
			out = append(out, mdTable{head: cells})
		case n == 1 && rule: // the line of dashes below the header
		default:
			out[len(out)-1].rows = append(out[len(out)-1].rows, cells)
		}
		n++
	}
	return out
}

var (
	// codeRE is a code span of a table cell.
	codeRE = regexp.MustCompile("`([^`]+)`")
	// oneCodeRE is a cell that is one code span and nothing else.
	oneCodeRE = regexp.MustCompile("^`([^`]+)`$")
	// onlyRE is the start of the Value cell of a session field that one of
	// the two session events carries alone.
	onlyRE = regexp.MustCompile("^`([^`]+)` only: ")
)

// docTables returns the tables of the section of the events page named
// title that have every column of cols. A row whose cell count is not its
// header's fails the test and is left out.
func docTables(t *testing.T, page, title string, cols ...string) []mdTable {
	t.Helper()
	text, ok := section(page, title)
	require.True(t, ok, "%s has no %q section", eventsPage, title)
	var out []mdTable
	for _, m := range mdTables(text) {
		if slices.ContainsFunc(cols, func(c string) bool { return m.col(c) < 0 }) {
			continue
		}
		whole := m.rows[:0:0]
		for _, r := range m.rows {
			if len(r) != len(m.head) {
				t.Errorf("%s, %q: a row of %d cells below a header of %d: %q", eventsPage, title, len(r), len(m.head), r)
				continue
			}
			whole = append(whole, r)
		}
		m.rows = whole
		out = append(out, m)
	}
	return out
}

// TestDocsListDataFields checks the events reference against the declared
// data types, so a field added to a data struct, or removed from one,
// fails until every table of the page follows:
//
//   - the Data cell of an event's row in the Events table names every JSON
//     field of its data in code spans, in the struct's order, and nothing
//     else;
//   - the tables below "Data fields" have one (Event, Field) row for each
//     field of each event, in that order, and none for another event;
//   - the session events share one table of fields below "Session events":
//     it lists SessionEnd's fields, and marks with "`<type>` only:" those
//     that one of the two events carries alone.
func TestDocsListDataFields(t *testing.T) {
	page := repoFile(t, eventsPage)

	cells := map[Type][]string{}
	for _, m := range docTables(t, page, "Events", "Type", "Data") {
		typ, data := m.col("Type"), m.col("Data")
		for _, r := range m.rows {
			name := oneCodeRE.FindStringSubmatch(r[typ])
			if name == nil {
				continue // TestEventsDocumented, in docs, reports it.
			}
			fields := []string{}
			for _, f := range codeRE.FindAllStringSubmatch(r[data], -1) {
				fields = append(fields, f[1])
			}
			cells[Type(name[1])] = fields
		}
	}

	pairs := map[Type][]string{}
	for _, m := range docTables(t, page, "Data fields", "Event", "Field") {
		event, field := m.col("Event"), m.col("Field")
		for _, r := range m.rows {
			e, f := oneCodeRE.FindStringSubmatch(r[event]), oneCodeRE.FindStringSubmatch(r[field])
			if !assert.True(t, e != nil && f != nil, "%s, Data fields: the Event and Field cells are one code span each: %q", eventsPage, r) {
				continue
			}
			pairs[Type(e[1])] = append(pairs[Type(e[1])], f[1])
		}
	}

	// The session table: each field, and the one event that carries it
	// when only one does.
	type sessionField struct {
		name string
		only Type
	}
	var session []sessionField
	for _, m := range docTables(t, page, "Session events", "Field", "Value") {
		if m.col("Event") >= 0 {
			continue
		}
		field, value := m.col("Field"), m.col("Value")
		for _, r := range m.rows {
			f := oneCodeRE.FindStringSubmatch(r[field])
			if !assert.True(t, f != nil, "%s, Session events: the Field cell is one code span: %q", eventsPage, r) {
				continue
			}
			sf := sessionField{name: f[1]}
			if only := onlyRE.FindStringSubmatch(r[value]); only != nil {
				sf.only = Type(only[1])
			}
			session = append(session, sf)
		}
	}
	all := make([]string, 0, len(session))
	for _, sf := range session {
		all = append(all, sf.name)
	}
	assert.Equal(t, dataFields(reflect.TypeFor[SessionEnd]()), all,
		"the table below Session events lists the fields of a session event, in the struct's order")

	regMu.RLock()
	declared := slices.Clone(registry)
	regMu.RUnlock()
	for _, e := range declared {
		want := dataFields(e.data)
		if got, ok := cells[e.typ]; assert.True(t, ok, "%s: the Events table has no row for %s", eventsPage, e.typ) {
			assert.Equal(t, want, got, "the Data cell of %s names its data's fields, in the struct's order", e.typ)
		}

		got := []string{}
		if slices.Contains(sessionRecordTypes, e.typ) {
			assert.Empty(t, pairs[e.typ], "%s has its fields in the table below Session events, not in a row with an Event cell", e.typ)
			for _, sf := range session {
				if sf.only == "" || sf.only == e.typ {
					got = append(got, sf.name)
				}
			}
			assert.Equal(t, want, got, "the table below Session events, without the fields marked for the other event, lists the fields of %s", e.typ)
		} else {
			got = append(got, pairs[e.typ]...)
			assert.Equal(t, want, got, "the tables below Data fields have one row for each field of %s, in the struct's order", e.typ)
		}
		delete(pairs, e.typ)
	}
	for typ, fields := range pairs {
		t.Errorf("%s, Data fields: rows for %s (%q), which is no declared event", eventsPage, typ, fields)
	}
}

func TestMDTables(t *testing.T) {
	text := "intro\n\n| A | B |\n|---|:--|\n| `x` | |\n| y | z | w |\n\ntext | not a row\n\n| C |\n|---|\n| -- |\n"
	got := mdTables(text)
	require.Len(t, got, 2)
	assert.Equal(t, []string{"A", "B"}, got[0].head)
	assert.Equal(t, [][]string{{"`x`", ""}, {"y", "z", "w"}}, got[0].rows, "an empty cell is kept, and a row is not cut to its header")
	assert.Equal(t, 1, got[0].col("B"))
	assert.Equal(t, -1, got[0].col("C"))
	assert.Equal(t, []string{"C"}, got[1].head)
	assert.Equal(t, [][]string{{"--"}}, got[1].rows, "only the line below the header is the rule")
	assert.Empty(t, mdTables("|\ntext\n"), "a lone pipe is no row")
}

func TestDataFields(t *testing.T) {
	assert.Equal(t, []string{"from", "to", "url", "reason"}, dataFields(reflect.TypeFor[Switch]()))
	assert.Equal(t, []string{}, dataFields(reflect.TypeFor[None]()))
	ended := dataFields(reflect.TypeFor[SessionEnd]())
	assert.Equal(t, append(dataFields(reflect.TypeFor[Session]()), "reason", "bytes", "duration_ms"), ended,
		"an embedded struct's fields are the event's own")
	assert.Contains(t, ended, "token_id", "the name stops at the tag's comma")
}

func TestSection(t *testing.T) {
	text := "# Top\n## A\na1\n### Webhooks\nw1\n#### deeper\nw2\n### Next\nn1\n## B\n"
	got, ok := section(text, "Webhooks")
	require.True(t, ok)
	assert.Equal(t, "### Webhooks\nw1\n#### deeper\nw2", got)
	got, ok = section(text, "B")
	require.True(t, ok)
	assert.Equal(t, "## B\n", got)
	_, ok = section(text, "Missing")
	assert.False(t, ok)
}
