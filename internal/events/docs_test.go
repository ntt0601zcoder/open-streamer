package events

import (
	"os"
	"path/filepath"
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
	} {
		text := strings.ToLower(repoFile(t, f))
		for _, s := range stale {
			assert.NotContains(t, text, s, f)
		}
	}

	doc := repoFile(t, "internal/events/doc.go")
	assert.Contains(t, doc, `["*", "session.*"]`)
	assert.Contains(t, doc, "opt-in")

	t.Run("README", func(t *testing.T) {
		hooks, ok := section(repoFile(t, "README.md"), "Webhooks")
		if !ok {
			// M6.3's docs task writes the section; this half runs from then.
			t.Skip("README.md has no Webhooks section yet")
		}
		assert.Contains(t, hooks, `["*", "session.*"]`)
		assert.Contains(t, hooks, "opt-in")
		for _, typ := range sessionTypes {
			assert.Contains(t, hooks, "| `"+string(typ)+"` |")
		}
	})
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
