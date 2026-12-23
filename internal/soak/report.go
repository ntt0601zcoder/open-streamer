package soak

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The titles of the tables that this file and the evidence machine make.
const (
	reportClock       = "Clock"
	reportMissing     = "Pass conditions still missing"
	reportRows        = "Rows"
	reportLeftOut     = "Rows not in this run"
	reportGenerations = "Generations"
	reportWraps       = "Wraps and jumps"
	reportSignIns     = "Sign-in checks"
	reportRekey       = "SRT key changes"
	reportMeasure     = "The measure"
	reportGrades      = "Grades"
	reportOpen        = "Findings"
	reportCalibration = "Calibration findings"
)

// reportOrder are the titles of a report, in their order. A table with
// another title comes after those of the machines, before the measure, so
// that nothing a machine shows is lost.
var reportOrder = []string{
	reportClock, reportMissing, "Run starts", reportRows, reportLeftOut, reportGenerations, reportWraps, "Failure restarts", "Recovery times",
	"Growth of the server", "Growth of the children", "CPU and memory", "Disk, NVENC and ossoak",
	"Leaks per operation", "Units of the day's operations",
	"Transcoder counters", "Renditions", "Player losses and reconnects", "Output resyncs", "Rung gaps and input loss",
	"Conform windows", "DVR windows", "Sessions and metrics", "Secret scans", "Holds",
	"Decode probes", "Picture and sound", "DVR playbacks", "DVR gaps", "Webhooks", reportSignIns, reportRekey,
	reportOther,
	reportMeasure, reportGrades, reportOpen, reportCalibration,
}

// reportOther stands for the titles that reportOrder does not name.
const reportOther = ""

// DailyReport is the report of one counted day in Markdown: day 0 is the
// time before the clock-start. The findings and the missing conditions are
// the whole run's. The severity is the worst that is open: of the findings
// that are no calibration, after grading.
func DailyReport(j *Judge, day int) ([]byte, Severity) {
	return reportOf(j, j.machines, j.Findings(), day)
}

// reportOf is DailyReport on what it reads of a judge.
func reportOf(e judgeEnv, machines []machine, findings []Finding, day int) ([]byte, Severity) {
	m := evidenceOf(machines)
	tables := make([]Table, 0, len(reportOrder))
	for _, x := range machines {
		tables = append(tables, x.tables(day)...)
	}
	tables = append(tables, reportConditions(m.missing(e, findings), m.waived()), m.rowsTable(day, findings))
	tables = append(tables, m.reportFindings(findings)...)

	c := e.clock()
	var b bytes.Buffer
	fmt.Fprintf(&b, "# Soak of %s, day %d\n", cmp.Or(c.Version, m.p.Version), day)
	reportWrite(&b, tables)
	worst := SeverityNone
	for _, f := range findings {
		if !f.Calibration {
			worst = max(worst, f.Severity)
		}
	}
	return b.Bytes(), worst
}

// reportWrite writes tables in the order of their titles.
func reportWrite(b *bytes.Buffer, tables []Table) {
	place := func(t Table) int {
		if i := slices.Index(reportOrder, t.Title); i >= 0 {
			return i
		}
		return slices.Index(reportOrder, reportOther)
	}
	tables = slices.Clone(tables)
	slices.SortStableFunc(tables, func(a, b Table) int { return cmp.Compare(place(a), place(b)) })
	for _, t := range tables {
		fmt.Fprintf(b, "\n## %s\n\n", t.Title)
		if len(t.Rows) == 0 {
			b.WriteString("None.\n")
			continue
		}
		line := func(cells []string) { b.WriteString("| " + strings.Join(cells, " | ") + " |\n") }
		line(t.Head)
		b.WriteString(strings.Repeat("|---", len(t.Head)) + "|\n")
		for _, r := range t.Rows {
			line(r)
		}
	}
}

// reportTime is a time in a cell, "-" for none.
func reportTime(at time.Time) string {
	if at.IsZero() {
		return "-"
	}
	return at.UTC().Format("2006-01-02 15:04:05")
}

// reportHours is a length in hours.
func reportHours(d time.Duration) string { return strconv.FormatFloat(d.Hours(), 'f', 2, 64) }

// reportConditions lists the conditions that are missing, and those that are
// waived.
func reportConditions(missing []verdictMissing, waived []verdictWaived) Table {
	t := Table{Title: reportMissing, Head: []string{"Condition", "State", "Needed h", "Longest h", "Running h", "Earliest"}}
	for _, c := range missing {
		state := "missing"
		if c.pending() {
			state = "pending"
		}
		need, longest, running := "-", "-", "-"
		if c.Need > 0 {
			need, longest, running = reportHours(c.Need), reportHours(c.Longest), reportHours(c.Running)
		}
		t.Rows = append(t.Rows, []string{c.ID, state, need, longest, running, reportTime(c.Earliest)})
	}
	for _, w := range waived {
		t.Rows = append(t.Rows, []string{w.ID, "waived: " + w.Why, "-", "-", "-", "-"})
	}
	return t
}

// tables are the clock, the rows that are left out, the generations, the
// wraps, the sign-ins and the SRT keys, and the measure beside a verdict that
// read one.
func (m *evidenceMachine) tables(day int) []Table {
	out := []Table{m.clockTable(day), m.leftOutTable(), m.generationsTable(), m.wrapsTable(day), m.signInsTable(day), m.rekeyTable(day)}
	if m.measure != nil {
		out = append(out, uninstallTable(*m.measure, m.s.DVR))
	}
	return out
}

// lastDay is the last counted day of a report: what is kept under a later
// one belongs to it.
func (m *evidenceMachine) lastDay() int {
	_, last := countedBlocks(Clock{Start: m.s.Start, Counted: m.s.Counted})
	return last
}

// inDay reports whether what is kept under a day belongs to that day of the
// report.
func (m *evidenceMachine) inDay(kept, day int) bool {
	last := m.lastDay()
	return kept == day || day == last && kept > last
}

func (m *evidenceMachine) clockTable(day int) Table {
	var of, run evidenceDay
	add := func(to *evidenceDay, d evidenceDay) {
		to.Counted += d.Counted
		to.Starved += d.Starved
		to.Paused += d.Paused
		to.Pauses += d.Pauses
		to.Pressure = max(to.Pressure, d.Pressure)
	}
	for k, d := range m.s.Days {
		if m.inDay(k, day) {
			add(&of, d)
		}
		if k > 0 || m.s.Start.IsZero() {
			add(&run, d)
		}
	}
	row := func(what string, show func(d evidenceDay) string) []string {
		return []string{what, show(of), show(run)}
	}
	return Table{Title: reportClock, Head: []string{"", "Day", "Run"}, Rows: [][]string{
		row("counted h", func(d evidenceDay) string { return reportHours(d.Counted) }),
		row("starved h", func(d evidenceDay) string { return reportHours(d.Starved) }),
		row("highest CPU pressure while starved, %", func(d evidenceDay) string {
			if d.Starved == 0 {
				return "-"
			}
			return strconv.FormatFloat(d.Pressure, 'f', 1, 64)
		}),
		row("paused h", func(d evidenceDay) string { return reportHours(d.Paused) }),
		row("pauses", func(d evidenceDay) string { return strconv.Itoa(d.Pauses) }),
		{"longest uptime h", "-", reportHours(m.s.Uptime)},
	}}
}

// runs reports whether the plan runs a row. The sessions of the encoder are
// not read without NVENC.
func (m *evidenceMachine) runs(r Row) bool { return m.p.Active(r) && (r.ID != "gpu" || m.p.NVENC) }

// leftOutTable shows the rows that the plan does not run, and what each
// would need: a run is a part of the soak, and its report says which.
func (m *evidenceMachine) leftOutTable() Table {
	t := Table{Title: reportLeftOut, Head: []string{"Row", "Kind", "Not in the plan"}}
	for _, r := range Rows() {
		if m.runs(r) {
			continue
		}
		absent := slices.DeleteFunc(r.Streams, func(s string) bool { return slices.Contains(m.p.Streams, s) })
		if len(absent) == 0 {
			absent = []string{"NVENC"}
		}
		t.Rows = append(t.Rows, []string{r.ID, r.Kind.String(), strings.Join(absent, ", ")})
	}
	return t
}

// tallied are the checks that keep takes, by their words, in the day and in
// the run.
func (m *evidenceMachine) tallied(day int, keep func(k evidenceTally) bool) (of, run map[evidenceTally]int) {
	of, run = map[evidenceTally]int{}, map[evidenceTally]int{}
	for d, tallies := range m.s.Tallies {
		for k, n := range tallies {
			if !keep(k) {
				continue
			}
			if m.inDay(d, day) {
				of[k] += n
			}
			if d > 0 || m.s.Start.IsZero() {
				run[k] += n
			}
		}
	}
	return of, run
}

func (m *evidenceMachine) signInsTable(day int) Table {
	t := Table{Title: reportSignIns, Head: []string{"Row", "Expected", "Got", "Day", "Run"}}
	of, run := m.tallied(day, func(k evidenceTally) bool { return k.Row != evidenceRekey })
	keys := maps.Clone(of) // those of day 0 are not in the run
	maps.Copy(keys, run)
	for k := range keys {
		t.Rows = append(t.Rows, []string{k.Row, k.Expect, k.Got, strconv.Itoa(of[k]), strconv.Itoa(run[k])})
	}
	slices.SortFunc(t.Rows, slices.Compare)
	return t
}

// rekeyTable shows how many changes of its key the held SRT session played
// across, and how many cut it.
func (m *evidenceMachine) rekeyTable(day int) Table {
	t := Table{Title: reportRekey, Head: []string{"The session", "Day", "Run"}}
	if !m.players[heldRow] {
		return t
	}
	of, run := m.tallied(day, func(k evidenceTally) bool { return k.Row == evidenceRekey })
	for _, got := range []string{"playing", "cut"} {
		k := evidenceTally{Row: evidenceRekey, Expect: "playing", Got: got}
		t.Rows = append(t.Rows, []string{got, strconv.Itoa(of[k]), strconv.Itoa(run[k])})
	}
	return t
}

// rowsTable shows, for each row that the plan runs, its evidence over the
// run and in the day, and its findings.
func (m *evidenceMachine) rowsTable(day int, findings []Finding) Table {
	t := Table{Title: reportRows, Head: []string{"Row", "Kind", "Evidence", "Run", "Day", "Findings"}}
	counts := map[string]int{}
	for _, f := range findings {
		if !f.Calibration {
			counts[f.Row]++
		}
	}
	totals := m.totals()
	for _, r := range Rows() {
		if !m.runs(r) {
			continue
		}
		evidence, run, of := "-", "-", "-"
		if m.asked(r) {
			f := m.found(r, totals)
			evidence, run = "missing", fmt.Sprintf("%d of %d", f.Have, f.Of)
			switch {
			case f.OK:
				evidence = "yes"
			case f.NoFilter:
				evidence = "missing: a check of the filter"
			}
			if last := m.lastDay(); day <= last && (day > 0 || last == 0) {
				// Without a clock-start the run so far is one day, day 0.
				f = m.found(r, totals.only(max(day, 1)))
				of = fmt.Sprintf("%d of %d", f.Have, f.Of)
			}
		}
		t.Rows = append(t.Rows, []string{r.ID, r.Kind.String(), evidence, run, of, strconv.Itoa(counts[r.ID])})
	}
	return t
}

func (m *evidenceMachine) generationsTable() Table {
	t := Table{Title: reportGenerations, Head: []string{
		"Stream", "Generation", "Longest h", "Running h", "Transcoder longest h", "Transcoder running h", "Child longest h", "Child running h",
	}}
	for _, stream := range evidenceShown {
		generation, ok := m.s.Generations[stream]
		if !ok {
			continue
		}
		row := []string{stream, strconv.FormatUint(generation, 10)}
		for _, condition := range []string{verdictGeneration, verdictPID, verdictChild} {
			s := m.s.Spans[condition+stream]
			if s == nil {
				row = append(row, "-", "-")
				continue
			}
			row = append(row, reportHours(s.Longest), reportHours(s.running(m.s.Beat)))
		}
		t.Rows = append(t.Rows, row)
	}
	return t
}

func (m *evidenceMachine) wrapsTable(day int) Table {
	t := Table{Title: reportWraps, Head: []string{
		"Row", "Wraps of the day", "Jumps of the day", "Wraps seen", "Spoiled by a jump", "Windows passed", "Failed", "Skipped",
	}}
	n := func(v uint64) string { return strconv.FormatUint(v, 10) }
	for _, pl := range Players(m.p) {
		r := m.reported(pl.Row)
		var of evidenceRises
		for k, d := range r.Days {
			if m.inDay(k, day) {
				of.Wraps += d.Wraps
				of.Jumps += d.Jumps
			}
		}
		row := []string{pl.Row, n(of.Wraps), n(of.Jumps), "-", "-", "-", "-", "-"}
		if slices.Contains(WrapRows(), pl.Row) {
			for i, v := range []int{r.WrapsSeen, r.Spoiled, r.Passed, r.Failed, r.Skip} {
				row[3+i] = strconv.Itoa(v)
			}
		}
		t.Rows = append(t.Rows, row)
	}
	return t
}

// gradesTable shows the grades. The report holds no text of a person: a
// reason that is no word of the ledger, and an ID that is no finding's, are
// "other".
func (m *evidenceMachine) gradesTable(findings []Finding) Table {
	t := Table{Title: reportGrades, Head: []string{"Finding", "Severity", "Reason", "At"}}
	for id, g := range m.s.Grades {
		reason := g.Reason
		if !slices.Contains(Words(), reason) {
			reason = "other"
		}
		t.Rows = append(t.Rows, []string{m.gradeOf(id, findings), g.Severity.String(), reason, reportTime(g.At)})
	}
	slices.SortFunc(t.Rows, slices.Compare)
	return t
}

// gradeOf is the ID of a graded finding, or "other". The measure's findings
// are in the verdict's judge alone, so an ID that FindingID can have given
// one of a bound and a row is shown as well.
func (m *evidenceMachine) gradeOf(id string, findings []Finding) string {
	if slices.ContainsFunc(findings, func(f Finding) bool { return f.ID == id }) {
		return id
	}
	parts := strings.Split(strings.TrimSuffix(id, ".cal"), ".")
	if len(parts) == 3 {
		_, bound := BoundByID(parts[0])
		_, row := RowByID(parts[1])
		at, err := time.Parse("20060102T15", parts[2])
		if bound && row && err == nil && strings.TrimSuffix(id, ".cal") == FindingID(parts[0], parts[1], at) {
			return id
		}
	}
	return "other"
}

// reportFindings are the grades and the findings, the calibration's apart.
func (m *evidenceMachine) reportFindings(findings []Finding) []Table {
	head := []string{"Finding", "Severity", "Review", "Value", "Unit", "Count", "From", "To", "Text"}
	open, calibration := Table{Title: reportOpen, Head: head}, Table{Title: reportCalibration, Head: head}
	for _, f := range findings {
		b, _ := BoundByID(f.Bound)
		review := "-"
		if f.Review {
			review = cmp.Or(f.Why, "yes")
		}
		row := []string{
			f.ID, f.Severity.String(), review, strconv.FormatFloat(f.Value, 'g', 6, 64), b.Unit, strconv.Itoa(f.Count),
			reportTime(f.At), reportTime(f.End), cmp.Or(f.Text, "-"),
		}
		if f.Calibration {
			calibration.Rows = append(calibration.Rows, row)
		} else {
			open.Rows = append(open.Rows, row)
		}
	}
	return []Table{m.gradesTable(findings), open, calibration}
}
