package soak

import (
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// jvReport is a report by its titles, and the titles in their order.
type jvReport struct {
	text   string
	titles []string
	rows   map[string]map[string][]string // by the title and the first cell
}

func jvParse(t *testing.T, text []byte) jvReport {
	t.Helper()
	out := jvReport{text: string(text), rows: map[string]map[string][]string{}}
	title := ""
	for line := range strings.Lines(out.text) {
		line = strings.TrimSpace(line)
		switch {
		case strings.HasPrefix(line, "## "):
			title = strings.TrimPrefix(line, "## ")
			out.titles = append(out.titles, title)
			out.rows[title] = map[string][]string{}
		case strings.HasPrefix(line, "| "):
			cells := strings.Split(strings.Trim(line, "| "), " | ")
			out.rows[title][cells[0]] = cells
		}
	}
	return out
}

// report is the report of a day.
func (r *jvRun) report(t *testing.T, day int, more ...machine) (jvReport, Severity) {
	t.Helper()
	r.verdict(nil) // which sets the uptime
	b, worst := reportOf(r.e, append([]machine{r.m}, more...), r.e.findings(), day)
	return jvParse(t, b), worst
}

func TestReportMissingConditions(t *testing.T) {
	conditions := func(r *jvRun) map[string][]string {
		got, _ := r.report(t, 1)
		return got.rows["Pass conditions still missing"]
	}
	names := func(rows map[string][]string) []string {
		var out []string
		for id := range rows {
			if id != "Condition" {
				out = append(out, id)
			}
		}
		slices.Sort(out)
		return out
	}
	at := func(hours int) string {
		return jvClockStart.Add(time.Duration(hours) * time.Hour).Format("2006-01-02 15:04:05")
	}

	r := jvAt(t, 50)
	rows := conditions(r)
	want := append(slices.Clone(EpilogueConditions()), "clock", "uptime", "tab-day", "child-span:abr-sw", "child-span:abr-nv")
	slices.Sort(want)
	require.Equal(t, want, names(rows))
	// The child started an hour before the clock.
	require.Equal(t, []string{"child-span:abr-sw", "missing", "96.00", "51.00", "51.00", at(95)}, rows["child-span:abr-sw"])
	require.Equal(t, "pending", rows["planned-restart"][1])
	require.Equal(t, "missing", rows["clock"][1])
	require.Equal(t, r.m.s.At.Add(118*time.Hour).Format("2006-01-02 15:04:05"), rows["clock"][5])
	require.Equal(t, at(95), rows["uptime"][5])

	r = jvAt(t, 80)
	r.exit("abr-sw")
	r.beats(10 * time.Hour)
	rows = conditions(r)
	require.Equal(t, []string{"child-span:abr-sw", "missing", "96.00", "81.00", "10.00", at(176)}, rows["child-span:abr-sw"])
	require.Equal(t, at(95), rows["child-span:abr-nv"][5])

	// After the first wrap, one row's window having been skipped.
	r = jvAt(t, 0)
	r.edit = func(x *Record) bool {
		if x.Window != nil && x.Window.Wrap && x.Window.Row == "out-srt" {
			*x = rec(Event{At: x.Window.At, Row: "conform-wrap", Kind: "op", Target: "out-srt", Got: "skipped"})
		}
		return true
	}
	r.beats(30 * time.Hour)
	got, _ := r.report(t, 1)
	wraps := got.rows["Wraps and jumps"]
	for _, row := range WrapRows() {
		want := []string{row, "0", "0", "1", "0", "1", "0", "0"}
		if row == "out-srt" {
			want = []string{row, "0", "0", "1", "0", "0", "0", "1"}
		}
		require.Equal(t, want, wraps[row])
	}
	require.Contains(t, got.rows["Pass conditions still missing"], "wrap-window:out-srt")
	require.Equal(t, []string{"out-rtmp", "0", "0", "-", "-", "-", "-", "-"}, wraps["out-rtmp"])
	got, _ = r.report(t, 2)
	require.Equal(t, "1", got.rows["Wraps and jumps"]["out-srt"][1])
}

// jvTables is a machine that has only tables.
type jvTables struct {
	evidenceMachine
	titles []string
}

func (m *jvTables) tables(int) []Table {
	out := make([]Table, 0, len(m.titles))
	for _, title := range m.titles {
		out = append(out, Table{Title: title, Head: []string{"Row", "Of"}, Rows: [][]string{{"out-srt", "1"}}})
	}
	return out
}

func TestReportTables(t *testing.T) {
	r := jvAt(t, 50)
	r.verdict(nil) // which sets the uptime that the next heartbeat reads
	r.beats(SampleEvery)
	stall := r.e.file("stall", "out-srt", r.m.s.At, 150)
	early := r.e.file("stall", "out-rtsp", t0, 25)
	r.feed(rec(Mark{At: r.at, Kind: "grade", Finding: stall.ID, Reason: "source-fault", Severity: S3}))
	r.feed(rec(Mark{At: r.at, Kind: "grade", Finding: early.ID, Reason: "my own words"}))

	r.feed(rec(Mark{At: r.at, Kind: "grade", Finding: "stall.my own | words", Reason: "source-fault"}))

	// Whatever the order of the machines, the titles have theirs.
	of := func(titles ...string) machine { return &jvTables{titles: titles} }
	got, worst := r.report(t, 2, of("Picture and sound", "Of another lane"), of("CPU and memory", "Growth of the server"))
	require.Equal(t, S1, worst)
	require.Equal(t, []string{
		"Clock", "Pass conditions still missing", "Rows", "Generations", "Wraps and jumps",
		"Growth of the server", "CPU and memory", "Picture and sound", "Of another lane",
		"Grades", "Findings", "Calibration findings",
	}, got.titles)
	require.True(t, strings.HasPrefix(got.text, "# Soak of v2.0.1, day 2\n"))

	require.Equal(t, []string{"counted h", "24.00", "50.00"}, got.rows["Clock"]["counted h"])
	require.Equal(t, []string{"longest uptime h", "-", "51.00"}, got.rows["Clock"]["longest uptime h"])
	require.Equal(t, []string{"s-rtmp", "1", "51.00", "51.00", "-", "-", "-", "-"}, got.rows["Generations"]["s-rtmp"])
	require.Equal(t, []string{"abr-nv", "1", "51.00", "51.00", "51.00", "51.00", "51.00", "51.00"}, got.rows["Generations"]["abr-nv"])

	require.Equal(t, []string{stall.ID, "S1", "-", "150", "s", "1"}, got.rows["Findings"][stall.ID][:6])
	require.Equal(t, []string{early.ID, "S2"}, got.rows["Calibration findings"][early.ID][:2])
	require.NotContains(t, got.rows["Findings"], early.ID)
	require.Equal(t, []string{stall.ID, "S3", "source-fault"}, got.rows["Grades"][stall.ID][:3])
	require.Equal(t, []string{early.ID, "none", "other"}, got.rows["Grades"][early.ID][:3])
	require.Equal(t, []string{"other", "none", "source-fault"}, got.rows["Grades"]["other"][:3], "of no finding")
	require.NotContains(t, got.text, "my own")

	rows := got.rows["Rows"]
	require.Len(t, rows, len(Rows())+1, "the head is one")
	require.Equal(t, []string{"out-srt", "output", "yes", "50 of 50", "24 of 24", "1"}, rows["out-srt"])
	require.Equal(t, []string{"out-rtsp", "output", "yes", "50 of 50", "24 of 24", "0"}, rows["out-rtsp"])
	require.Equal(t, []string{"auth", "feature", "yes", "3 of 3", "1 of 1", "0"}, rows["auth"])
	require.Equal(t, []string{"planned-restart", "schedule", "-", "-", "-", "0"}, rows["planned-restart"])

	// Day 0 is before the clock-start, day 1 the first 24 hours.
	got, _ = r.report(t, 0)
	require.Equal(t, []string{"counted h", "1.00", "50.00"}, got.rows["Clock"]["counted h"])
	require.Equal(t, "-", got.rows["Rows"]["out-srt"][4])
	got, _ = r.report(t, 1)
	require.Equal(t, "24.00", got.rows["Clock"]["counted h"][1])
	require.Equal(t, "24 of 24", got.rows["Rows"]["out-srt"][4])

	// Only a calibration finding: nothing is open.
	stall.Severity = SeverityNone
	_, worst = r.report(t, 1)
	require.Equal(t, SeverityNone, worst)
}

func TestReportBeforeClockStart(t *testing.T) {
	r := newJvRun(plan)
	r.e.c.Start = time.Time{}
	got, _ := r.report(t, 0)
	require.Equal(t, "missing", got.rows["Rows"]["out-srt"][2])
	r.beats(30 * time.Minute)
	got, worst := r.report(t, 0)
	require.Equal(t, SeverityNone, worst)
	require.Equal(t, "1 of 1", got.rows["Rows"]["out-srt"][4])
	require.Equal(t, []string{"clock", "missing", "168.00", "0.00", "0.00", "-"}, got.rows["Pass conditions still missing"]["clock"])
	got, _ = r.report(t, 3)
	require.Equal(t, "-", got.rows["Rows"]["out-srt"][4])
}

func TestReportMeasure(t *testing.T) {
	r := jvAt(t, 50)
	u := jvMeasured(r.m.s.At)
	u.DVRBytes, u.SecretFiles = 750e6, 2
	_, text := r.verdict(u)
	got := jvParse(t, text)
	require.Equal(t, []string{
		"Clock", "Pass conditions still missing", "Generations", "Wraps and jumps", "The measure", "Grades", "Findings", "Calibration findings",
	}, got.titles)
	rows := got.rows["The measure"]
	require.Len(t, rows, 8, "seven lines and the head")
	require.Equal(t, []string{"dvr-bytes", "750000000", "1.25"}, rows["dvr-bytes"])
	require.Equal(t, []string{"webhook-file-bytes", "4000000", "0.95"}, rows["webhook-file-bytes"])
	require.Equal(t, []string{"secret-files", "2", "-"}, rows["secret-files"])
	require.Equal(t, u.MeasuredAt.Format("2006-01-02 15:04:05"), rows["measured-at"][1])

	u.WebhookFileLimit = 0
	require.Equal(t, "-", uninstallTable(*u, nil).Rows[1][2], "a ratio over 0")
	require.Equal(t, "-", uninstallTable(*u, nil).Rows[3][2])
}

func TestReportNoSecret(t *testing.T) {
	const secret = "a-canary-of-the-soak"
	r := jvAt(t, 30)
	r.feed(rec(Scan{At: r.at, Where: "journal", Kinds: map[string]int{"secret": 1}}))
	r.feed(rec(GuardHit{At: r.at, Record: "event", Kinds: []string{"secret"}}))
	r.e.file("secret", "secret-scan", r.at, 1)
	r.feed(rec(Mark{At: r.at, Kind: "grade", Finding: FindingID("secret", "secret-scan", r.at), Reason: secret}))
	r.feed(rec(Mark{At: r.at, Kind: "grade", Finding: secret, Reason: "tool-fault"}))
	guard := NewGuard(InstallLayout().Paths(), secret)
	u := jvMeasured(r.m.s.At)
	u.SecretFiles = 1
	_, text := r.verdict(u)
	require.Empty(t, guard.Find(text))
	for day := range 3 {
		b, worst := reportOf(r.e, []machine{r.m}, r.e.findings(), day)
		require.Equal(t, S1, worst)
		require.Contains(t, string(b), "secret-scan")
		require.Empty(t, guard.Find(b), "day %s", strconv.Itoa(day))
	}
}

// ForTestReport are the titles of a report, or of a verdict's text, in their
// order, and the rows of its tables by the title and the first cell.
// ForTestReportOrder are the titles that a report can have, in theirs.
var (
	ForTestReport = func(t *testing.T, text []byte) ([]string, map[string]map[string][]string) {
		t.Helper()
		r := jvParse(t, text)
		return r.titles, r.rows
	}
	ForTestReportOrder = slices.DeleteFunc(slices.Clone(reportOrder), func(title string) bool { return title == reportOther })
)
