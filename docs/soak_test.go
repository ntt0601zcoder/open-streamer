package docs_test

// The checks of the soak plan, contribute/soak-plan.md: its tables hold what
// internal/soak holds, both ways, and the metric families that the soak
// judges by name are in the metrics reference, with the labels that the
// soak reads them by.

import (
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// soakPage is the soak plan, relative to docs/.
const soakPage = "contribute/soak-plan.md"

// soakRow is a row that a table of the page must have: the ID, a code span
// of the first cell, and the cells that the code fixes, which follow it.
type soakRow struct {
	id    string
	cells []string
}

// soakTable is a table of the page: the text of the heading it stands
// under, its whole header, and its rows.
type soakTable struct {
	under  string
	header []string
	want   []soakRow
}

// soakTableProblems compares the rows of p's table with those that the code
// gives, as two sets: a row that is missing, one that is stale, one that
// comes twice and a cell that differs are problems. The first cell holds
// one ID, or several that share the row's other cells.
func soakTableProblems(p page, st soakTable) []string {
	var problems []string
	want := map[string][]string{}
	for _, r := range st.want {
		want[r.id] = r.cells
	}
	seen := map[string]bool{}
	found := 0
	for _, tb := range tables(p) {
		if !slices.Contains(tb.under, st.under) || !slices.Equal(tb.header, st.header) {
			continue
		}
		found++
		for i, row := range tb.rows {
			at := fmt.Sprintf("%s:%d: ", p.path, tb.line+2+i)
			if len(row) != len(st.header) {
				problems = append(problems, fmt.Sprintf("%sthe row has %d cells, want %d", at, len(row), len(st.header)))
				continue
			}
			ids := spans(row[0])
			if len(ids) == 0 || "`"+strings.Join(ids, "`, `")+"`" != row[0] {
				problems = append(problems, fmt.Sprintf("%sthe first cell %q is not code spans joined by \", \"", at, row[0]))
				continue
			}
			for _, id := range ids {
				cells, ok := want[id]
				switch {
				case !ok:
					problems = append(problems, fmt.Sprintf("%sthe row of %q is stale: internal/soak has none", at, id))
				case seen[id]:
					problems = append(problems, fmt.Sprintf("%s%q has two rows", at, id))
				}
				seen[id] = true
				for c, text := range cells {
					if row[c+1] != text {
						problems = append(problems, fmt.Sprintf("%s%s of %q is %q, want %q", at, st.header[c+1], id, row[c+1], text))
					}
				}
			}
		}
	}
	if found != 1 {
		problems = append(problems, fmt.Sprintf("%s: %d tables under %q have the header %q, want 1", p.path, found, st.under, st.header))
	}
	for _, id := range slices.Sorted(maps.Keys(want)) {
		if !seen[id] {
			problems = append(problems, fmt.Sprintf("%s: %q has no row under %q", p.path, id, st.under))
		}
	}
	metricSort(problems)
	return problems
}

// soakEvery writes a cadence as the page does: "10 s", "15 min", "24 h",
// and "none" for a row without one.
func soakEvery(d time.Duration) string {
	switch {
	case d == 0:
		return "none"
	case d%time.Hour == 0:
		return fmt.Sprintf("%d h", d/time.Hour)
	case d%time.Minute == 0:
		return fmt.Sprintf("%d min", d/time.Minute)
	}
	return fmt.Sprintf("%d s", d/time.Second)
}

// soakYes is a cell that says whether something holds.
func soakYes(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

// soakBeats are the quiet beats that the lines of one row can show, of its
// first start in the timetable: "Q1 to Q4", "Q38" or "none".
func soakBeats(lines []soak.Cadence) string {
	midnight := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	var minutes []int
	for _, c := range lines {
		from := midnight.Add(c.Offset)
		for at := from.Truncate(soak.SampleEvery); at.Before(from.Add(c.Busy)); at = at.Add(soak.SampleEvery) {
			if !at.Before(from) && soak.QuietBeat(at) {
				minutes = append(minutes, at.Minute())
			}
		}
	}
	slices.Sort(minutes)
	minutes = slices.Compact(minutes)
	switch n := len(minutes); {
	case n == 0:
		return "none"
	case n == 1:
		return fmt.Sprintf("Q%d", minutes[0])
	case minutes[n-1]-minutes[0] == n-1:
		return fmt.Sprintf("Q%d to Q%d", minutes[0], minutes[n-1])
	default:
		return fmt.Sprintf("Q%d", minutes) // beats with a hole between them: no row has any
	}
}

// soakPlan is a plan with every stream that a row needs, so that every
// player is in it.
func soakPlan() soak.Plan {
	var p soak.Plan
	for _, r := range soak.Rows() {
		p.Streams = append(p.Streams, r.Streams...)
	}
	return p
}

// soakRuns is the table of the two runs: their order, the streams that each
// one runs, and whether it needs NVENC.
func soakRuns() soakTable {
	st := soakTable{under: "Runs", header: []string{"Run", "Order", "Streams", "NVENC"}}
	for i, run := range soak.Runs() {
		p := soakPlan()
		p.NVENC = run.NVENC
		p.Streams = slices.DeleteFunc(p.Streams, func(s string) bool { return slices.Contains(run.Without, s) })
		docs := soak.StreamDocs(p, soak.Secrets{}) // without NVENC, less the streams that need it
		names := make([]string, 0, len(docs))
		for _, d := range docs {
			names = append(names, "`"+d.Name+"`")
		}
		// A third run, or one with no stream, is a line that differs, no panic.
		order, list := strconv.Itoa(i+1), strings.Join(names, ", ")
		if i < 2 {
			order = []string{"first", "second"}[i]
		}
		if last := len(names) - 1; last > 0 {
			list = strings.Join(names[:last], ", ") + " and " + names[last]
		}
		st.want = append(st.want, soakRow{run.ID, []string{
			order, list, soakYes(run.NVENC),
		}})
	}
	return st
}

// soakTables are the tables of the page as internal/soak gives them.
func soakTables() []soakTable {
	ports := soakTable{under: "Ports", header: []string{"Port", "Protocol", "Use"}}
	for _, u := range soak.DefaultPorts().List() {
		ports.want = append(ports.want, soakRow{strconv.Itoa(u.Port), []string{strings.ToUpper(u.Proto)}})
	}

	plan := soakPlan()
	players := soakTable{under: "Players", header: []string{"Row", "Stream", "Output", "Sound against picture", "Sees a wrap", "How it plays"}}
	churn := soakTable{under: "Churn options", header: []string{"Rows", "Variants aligned", "Time may start again", "Track starts apart", "Audio language in force"}}
	churnRow := func(id string) {
		c := soak.ChurnPolicyFor(id)
		apart := "40 ms" // conform's own
		if c.MaxStartOffset > 0 {
			apart = fmt.Sprintf("%d ms", c.MaxStartOffset/90)
		}
		churn.want = append(churn.want, soakRow{id, []string{soakYes(c.Aligned), soakYes(c.TimeResets), apart, soakYes(c.LiveAudioLanguage)}})
	}
	for _, pl := range soak.Players(plan) {
		measured := "`av-offset`"
		switch {
		case !slices.Contains(soak.ProbeRows(plan), pl.Row):
			measured = "none"
		case pl.Output == "push":
			measured = "`av-offset-push`"
		case slices.Contains(soak.RelayRows(), pl.Row):
			measured = "`av-offset-relay`"
		}
		players.want = append(players.want, soakRow{pl.Row, []string{
			"`" + pl.Stream + "`", "`" + pl.Output + "`", measured, soakYes(slices.Contains(soak.WrapRows(), pl.Row)),
		}})
	}
	for _, id := range soak.ConformRows(plan) {
		churnRow(id)
	}
	churnRow("dvr")
	churnRow("dvr-ladder")

	rows := soakTable{under: "Rows", header: []string{"ID", "Kind", "Every", "What runs or is read"}}
	for _, r := range soak.Rows() {
		rows.want = append(rows.want, soakRow{r.ID, []string{r.Kind.String(), soakEvery(r.Every)}})
	}

	timetable := soakTable{under: "Timetable", header: []string{"Row", "Every", "First start", "Quiet beats", "What it leaves in a heartbeat"}}
	lines := map[string][]soak.Cadence{}
	for _, c := range soak.Timetable() {
		lines[c.Row] = append(lines[c.Row], c)
	}
	for row, list := range lines {
		var at []string
		for _, c := range list {
			at = append(at, time.Time{}.Add(c.Offset).Format(time.TimeOnly))
		}
		timetable.want = append(timetable.want, soakRow{row, []string{soakEvery(list[0].Every), strings.Join(at, ", "), soakBeats(list)}})
	}

	bounds := soakTable{under: "Bounds", header: []string{"ID", "Unit", "S2", "S1", "What it measures"}}
	level := func(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
	excused := soakTable{under: "Excused bounds", header: []string{"Bound", "Planned window", "Planned restart", "End of a pause"}}
	for _, b := range soak.Bounds() {
		unit := b.Unit
		if b.Below {
			unit += ", below"
		}
		if b.Review {
			unit += ", review"
		}
		bounds.want = append(bounds.want, soakRow{b.ID, []string{unit, level(b.S2), level(b.S1)}})

		planned, restart := slices.Contains(soak.PlannedExcused(), b.ID), slices.Contains(soak.RecoveryExcused(), b.ID)
		reboot, sameBoot := slices.Contains(soak.PauseExcused(false), b.ID), slices.Contains(soak.PauseExcused(true), b.ID)
		if planned || restart || reboot || sameBoot {
			pause := soakYes(sameBoot)
			if reboot && !sameBoot {
				pause = "after a reboot"
			}
			excused.want = append(excused.want, soakRow{b.ID, []string{soakYes(planned), soakYes(restart), pause}})
		}
	}
	return []soakTable{soakRuns(), ports, players, rows, bounds, excused, churn, timetable}
}

// TestSoakPlanMatchesCode: the tables of the soak plan are those of
// internal/soak: the same IDs, each with the values that the code gives it.
func TestSoakPlanMatchesCode(t *testing.T) {
	p := pageAt(t, soakPage)
	for _, st := range soakTables() {
		if len(st.want) == 0 {
			t.Errorf("internal/soak gives the table under %q no row", st.under)
		}
		for _, msg := range soakTableProblems(p, st) {
			t.Error(msg)
		}
	}

	// The comparison fails both ways, on pages built for the purpose.
	st := soakTable{
		under:  "Bounds",
		header: []string{"ID", "Unit", "S2", "What"},
		want:   []soakRow{{"stall", []string{"s", "20"}}, {"pauses", []string{"s", "20"}}, {"rss", []string{"MiB", "2048"}}},
	}
	const head = "## Bounds\n\n| ID | Unit | S2 | What |\n|---|---|---|---|\n"
	const both = "| `stall`, `pauses` | s | 20 | Stops. |\n"
	const rss = "| `rss` | MiB | 2048 | Memory. |\n"
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"the same", head + both + rss, nil},
		{"a table of another header beside it", "## Bounds\n\n| Word | Meaning |\n|---|---|\n| `x` | Y. |\n\n" + strings.TrimPrefix(head, "## Bounds\n\n") + both + rss, nil},
		{"a missing row", head + both, []string{`"rss" has no row under "Bounds"`}},
		{"a stale row", head + both + rss + "| `gone` | s | 1 | Gone. |\n", []string{`soak-plan.md:13: the row of "gone" is stale`}},
		{"a row twice", head + both + rss + rss, []string{`soak-plan.md:13: "rss" has two rows`}},
		{"another unit", head + both + strings.Replace(rss, "MiB", "MB", 1), []string{`Unit of "rss" is "MB", want "MiB"`}},
		{"another level", head + strings.Replace(both, "20", "30", 1) + rss, []string{`S2 of "stall" is "30", want "20"`, `S2 of "pauses" is "30", want "20"`}},
		{"an ID as text", head + both + strings.ReplaceAll(rss, "`", ""), []string{`the first cell "rss" is not code spans`, `"rss" has no row`}},
		{"a cell too few", head + both + "| `rss` | MiB | 2048 |\n", []string{"the row has 3 cells, want 4", `"rss" has no row`}},
		{"under another heading", strings.Replace(head, "## Bounds", "## Limits", 1) + both + rss, []string{
			`0 tables under "Bounds"`, `"stall" has no row`, `"pauses" has no row`, `"rss" has no row`,
		}},
		{"the table twice", head + both + "\n" + strings.TrimPrefix(head, "## Bounds\n\n") + rss, []string{`2 tables under "Bounds"`}},
	} {
		metricWant(t, tc.name, soakTableProblems(metricFixture(t, soakPage, tc.body), st), tc.want)
	}

	const s = time.Second
	for want, lines := range map[string][]soak.Cadence{
		"none":       {{Offset: 90 * s}, {Offset: 390 * s, Busy: 50 * s}},
		"Q1":         {{Offset: 65 * s, Busy: 16 * s}},
		"Q16 to Q19": {{Offset: 925 * s, Busy: 151 * s}, {Offset: 1045 * s, Busy: 151 * s}},
	} {
		if got := soakBeats(lines); got != want {
			t.Errorf("the quiet beats of %v are %q, want %q", lines, got, want)
		}
	}
}

// soakSeriesProblems compares the families that the soak reads with the
// rows of p's Metric tables: a family needs a row whose Labels cell holds
// exactly its labels, in any order, and whose meaning names, as a code
// span, each label value that the soak asks for.
func soakSeriesProblems(series []soak.Series, p page) []string {
	rows := map[string][]string{}
	for _, tb := range tables(p) {
		if !slices.Equal(tb.header, metricHeader) {
			continue
		}
		for _, row := range tb.rows {
			if len(row) == len(metricHeader) {
				rows[strings.Trim(row[0], "`")] = row
			}
		}
	}
	var problems []string
	for _, s := range series {
		row, ok := rows[s.Family]
		if !ok {
			problems = append(problems, fmt.Sprintf("%s: the soak reads %s, which has no row", p.path, s.Family))
			continue
		}
		if got := slices.Sorted(slices.Values(spans(row[2]))); !slices.Equal(got, s.Labels) {
			problems = append(problems, fmt.Sprintf("%s: the soak reads %s by the labels %q, and its row has %q", p.path, s.Family, s.Labels, got))
		}
		for _, label := range slices.Sorted(maps.Keys(s.Fixed)) {
			if v := s.Fixed[label]; !slices.Contains(spans(row[3]), v) {
				problems = append(problems, fmt.Sprintf("%s: the soak reads %s with %s %q, which its row does not name", p.path, s.Family, label, v))
			}
		}
	}
	return problems
}

// TestJudgedSeriesDocumented: every metric family that the soak judges by
// name is in the metrics reference, with the labels that the soak reads it
// by. A counter that stays 0 for a week looks the same under a wrong name.
func TestJudgedSeriesDocumented(t *testing.T) {
	series := soak.JudgedSeries()
	if len(series) == 0 {
		t.Error("the soak judges no series")
	}
	for _, msg := range soakSeriesProblems(series, pageAt(t, metricsPage)) {
		t.Error(msg)
	}

	judged := []soak.Series{
		{Family: "go_goroutines"},
		{Family: "openstreamer_a_restarts_total", Labels: []string{"reason", "stream"}, Fixed: map[string]string{"reason": "failure"}},
	}
	const head = "| Metric | Type | Labels | Meaning |\n|---|---|---|---|\n"
	const routines = "| `go_goroutines` | gauge | None | Goroutines. |\n"
	const restarts = "| `openstreamer_a_restarts_total` | counter | `stream`, `reason` | Restarts. `reason` is `failure` or `edit`. |\n"
	for _, tc := range []struct {
		name, body string
		want       []string
	}{
		{"the same labels in another order", head + routines + restarts, nil},
		{"a family without a row", head + restarts, []string{"the soak reads go_goroutines, which has no row"}},
		{"a label too few", head + routines + strings.Replace(restarts, "`stream`, ", "", 1), []string{`by the labels ["reason" "stream"], and its row has ["reason"]`}},
		{"a label too many", head + strings.Replace(routines, "None", "`kind`", 1) + restarts, []string{`by the labels [], and its row has ["kind"]`}},
		{"a value that the row does not name", head + routines + strings.Replace(restarts, "`failure`", "failure", 1), []string{`with reason "failure", which its row does not name`}},
	} {
		metricWant(t, tc.name, soakSeriesProblems(judged, metricFixture(t, metricsPage, tc.body)), tc.want)
	}
}
