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
			assert.NotContains(t, text, s, f)
		}
	}

	doc := repoFile(t, "internal/events/doc.go")
	assert.Contains(t, doc, `["*", "session.*"]`)
	assert.Contains(t, doc, "opt-in")

	// The site's two pages say what README's Webhooks section said: the
	// filter that is every event, that the family is opt-in, and, in the
	// reference's table, a row for each of its events.
	for _, f := range []string{eventsPage, webhooksPage} {
		text := repoFile(t, f)
		assert.Contains(t, text, `["*", "session.*"]`, f)
		assert.Contains(t, text, "opt-in", f)
	}
	table, ok := section(repoFile(t, eventsPage), "Events")
	require.True(t, ok, "%s has no Events section", eventsPage)
	for _, typ := range sessionTypes {
		assert.Contains(t, table, "| `"+string(typ)+"` |")
	}
}

// dataFields returns the names of the JSON fields of the data struct t, an
// embedded struct's among them, in order.
func dataFields(t reflect.Type) []string {
	var out []string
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

// codeRE is a code span of a table cell.
var codeRE = regexp.MustCompile("`([^`]+)`")

// TestDocsListDataFields checks the Data column of the reference's Events
// table against the declared data types: each row names every JSON field
// of its event's data in code spans, and nothing else, so a field added to
// a data struct, or removed from one, fails until the page follows.
func TestDocsListDataFields(t *testing.T) {
	table, ok := section(repoFile(t, eventsPage), "Events")
	require.True(t, ok, "%s has no Events section", eventsPage)
	documented := map[Type][]string{}
	for line := range strings.SplitSeq(table, "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 5 || cells[0] != "" {
			continue
		}
		name := codeRE.FindStringSubmatch(cells[1])
		if name == nil {
			continue
		}
		fields := []string{}
		for _, m := range codeRE.FindAllStringSubmatch(cells[3], -1) {
			fields = append(fields, m[1])
		}
		documented[Type(name[1])] = fields
	}

	regMu.RLock()
	declared := slices.Clone(registry)
	regMu.RUnlock()
	for _, e := range declared {
		fields, ok := documented[e.typ]
		if !assert.True(t, ok, "%s has no row for %s", eventsPage, e.typ) {
			continue
		}
		want := dataFields(e.data)
		if want == nil {
			want = []string{}
		}
		assert.Equal(t, want, fields, "the Data cell of %s names its data's fields, in the struct's order", e.typ)
	}
}

func TestDataFields(t *testing.T) {
	assert.Equal(t, []string{"from", "to", "url"}, dataFields(reflect.TypeFor[Switch]()))
	assert.Empty(t, dataFields(reflect.TypeFor[None]()))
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
