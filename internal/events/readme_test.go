package events

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// v1Names are the event names of v1 (internal/domain/event.go and
// session.go on main), each of which README's v1 table names: kept,
// renamed or dropped (X4, R-W5).
var v1Names = []string{
	"stream.created", "stream.updated", "stream.started", "stream.stopped", "stream.deleted",
	"input.connected", "input.reconnecting", "input.degraded", "input.failed", "input.failover", "input.recovered",
	"recording.started", "recording.stopped", "recording.failed", "segment.written", "dvr.segment_pruned",
	"transcoder.started", "transcoder.stopped", "transcoder.error",
	"push.started", "push.active", "push.reconnecting", "push.failed",
	"config.changed",
	"watermark.asset_created", "watermark.asset_deleted",
	"hook.created", "hook.updated", "hook.deleted",
	"template.created", "template.updated", "template.deleted",
	"policy.created", "policy.updated", "policy.deleted",
	"stream.runtime_created", "stream.runtime_expired",
	"session.opened", "session.closed",
}

// mdSection returns the lines of text under the heading line heading, up
// to the next heading of its level or above. Lines inside fenced code
// blocks are never taken for headings.
func mdSection(t *testing.T, text, heading string) string {
	t.Helper()
	level := strings.IndexByte(heading, ' ')
	var out []string
	in, fenced := false, false
	for line := range strings.SplitSeq(text, "\n") {
		if strings.HasPrefix(line, "```") {
			fenced = !fenced
		}
		if !fenced && strings.HasPrefix(line, "#") {
			n := len(line) - len(strings.TrimLeft(line, "#"))
			if in && n <= level && strings.HasPrefix(line[n:], " ") {
				break
			}
			if line == heading {
				in = true
				continue
			}
		}
		if in {
			out = append(out, line)
		}
	}
	require.True(t, in, "README.md has no heading %q", heading)
	return strings.Join(out, "\n")
}

// rowRE is a table row whose first cell is one name in backticks.
var rowRE = regexp.MustCompile("(?m)^\\| `([^`]+)` \\|")

// namesRE is a name in backticks.
var namesRE = regexp.MustCompile("`([a-z_]+\\.[a-z_]+)`")

// TestREADMEListsEvents checks README.md's Webhooks section (R-W3, X4):
// its event table has one row per declared type and no other, and its v1
// table names every v1 event, and nothing else.
func TestREADMEListsEvents(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "README.md"))
	require.NoError(t, err)
	section := mdSection(t, string(b), "### Webhooks")

	matches := rowRE.FindAllStringSubmatch(mdSection(t, section, "#### Events"), -1)
	rows := make([]string, 0, len(matches))
	for _, m := range matches {
		rows = append(rows, m[1])
	}
	types := Types()
	declared := make([]string, 0, len(types))
	for _, info := range types {
		declared = append(declared, string(info.Type))
	}
	assert.ElementsMatch(t, declared, rows, "one row per declared event, and no other")

	var named []string
	for line := range strings.SplitSeq(mdSection(t, section, "#### v1 event names"), "\n") {
		cells := strings.Split(line, "|")
		if len(cells) < 3 || cells[0] != "" {
			continue
		}
		for _, m := range namesRE.FindAllStringSubmatch(cells[1], -1) {
			named = append(named, m[1])
		}
	}
	assert.ElementsMatch(t, v1Names, named, "the v1 table names each v1 event once, and nothing else")
}
