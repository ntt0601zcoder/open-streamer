package docs_test

// The events reference (M6c Task 11): reference/events.md's event table has
// one row per declared event and no other, and its v1 table names every v1
// event once. It is internal/events' README test, moved here with the
// README's text.

import (
	"regexp"
	"slices"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// eventPage is the events reference, relative to docs/.
const eventPage = "reference/events.md"

// eventV1Names are the event names of v1 (internal/domain/event.go and
// session.go on main), each of which the page's v1 table names: kept,
// renamed or dropped (X4, R-W5).
var eventV1Names = []string{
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

// eventNamesRE is a table cell that holds nothing but names in code spans,
// separated by commas.
var eventNamesRE = regexp.MustCompile("^`[^`]+`(?:, `[^`]+`)*$")

// eventFirstCells returns the names in the first cells of the tables of p
// below the heading under, one list per row. A first cell that is not a
// list of names in code spans fails the test, and so does a page without
// such a table.
func eventFirstCells(t *testing.T, p page, under string) [][]string {
	t.Helper()
	list := rows(p, under)
	if len(list) == 0 {
		t.Errorf("%s has no table below a %q heading", p.path, under)
	}
	var out [][]string
	for _, r := range list {
		if !eventNamesRE.MatchString(r[0]) {
			t.Errorf("%s: below %q, the first cell %q is not a list of names in code spans", p.path, under, r[0])
			continue
		}
		out = append(out, spans(r[0]))
	}
	return out
}

// eventDiff returns what want has and got lacks, and the reverse, each
// counted: a name that appears twice is not the same as one that appears
// once.
func eventDiff(want, got []string) (missing, extra []string) {
	left := map[string]int{}
	for _, w := range want {
		left[w]++
	}
	for _, g := range got {
		if left[g] > 0 {
			left[g]--
			continue
		}
		extra = append(extra, g)
	}
	for _, w := range want {
		if left[w] > 0 {
			left[w]--
			missing = append(missing, w)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	return missing, extra
}

// TestEventsDocumented checks the events reference against the code (R-W3,
// X4): the "Events" table has one row per declared event type and no
// other, and the "v1 event names" table names every v1 event once, and
// nothing else.
func TestEventsDocumented(t *testing.T) {
	p := pageAt(t, eventPage)

	types := events.Types()
	declared := make([]string, 0, len(types))
	for _, info := range types {
		declared = append(declared, string(info.Type))
	}
	var documented []string
	for _, names := range eventFirstCells(t, p, "Events") {
		if len(names) != 1 {
			t.Errorf("%s: the Events table has one event per row, not %q", p.path, names)
		}
		documented = append(documented, names...)
	}
	if missing, extra := eventDiff(declared, documented); len(missing)+len(extra) > 0 {
		t.Errorf("%s: the Events table has one row per declared event, and no other:\n  no row: %q\n  no such event, or a second row: %q",
			p.path, missing, extra)
	}

	named := slices.Concat(eventFirstCells(t, p, "v1 event names")...)
	if missing, extra := eventDiff(eventV1Names, named); len(missing)+len(extra) > 0 {
		t.Errorf("%s: the v1 table names each v1 event once, and nothing else:\n  not named: %q\n  no v1 event, or named twice: %q",
			p.path, missing, extra)
	}
}

// TestEventDiff checks the comparison TestEventsDocumented rests on: it
// counts, so a missing name, a stale one and a repeated one each show.
func TestEventDiff(t *testing.T) {
	for _, c := range []struct {
		name           string
		want, got      []string
		missing, extra []string
	}{
		{"the same", []string{"a.b", "c.d"}, []string{"c.d", "a.b"}, nil, nil},
		{"a missing row", []string{"a.b", "c.d"}, []string{"a.b"}, []string{"c.d"}, nil},
		{"a stale row", []string{"a.b"}, []string{"a.b", "x.y"}, nil, []string{"x.y"}},
		{"a repeated row", []string{"a.b"}, []string{"a.b", "a.b"}, nil, []string{"a.b"}},
		{"both", []string{"a.b", "c.d"}, []string{"c.d", "x.y"}, []string{"a.b"}, []string{"x.y"}},
	} {
		missing, extra := eventDiff(c.want, c.got)
		if !slices.Equal(missing, c.missing) || !slices.Equal(extra, c.extra) {
			t.Errorf("%s: missing %q, extra %q; want %q and %q", c.name, missing, extra, c.missing, c.extra)
		}
	}
}
