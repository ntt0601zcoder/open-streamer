package soak

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// ForTestJgBeats is jgBeats for the package soak_test.
var ForTestJgBeats = jgBeats

// jgStep is between the heartbeats of the long runs: the longest gap that is
// no pause, since a week of every 10 s would be slow.
const jgStep = GapPause

// jgBeats hands feed the heartbeats of [from, from+d), one each jgStep, each
// changed by edit when it is not nil; up is the time since from.
func jgBeats(from time.Time, d time.Duration, edit func(up time.Duration, s *Sample), feed func(Record)) {
	for up := time.Duration(0); up < d; up += jgStep {
		s := heartbeat(from.Add(up))
		if edit != nil {
			edit(up, &s)
		}
		feed(rec(s))
	}
}

// jgProcs is how many processes a heartbeat of the fixtures has: the server
// and its children.
var jgProcs = 1 + len(heartbeat(start).Children)

// jgEnv is a machine of its own on a fakeEnv whose clock counts jgStep.
func jgEnv() (e *fakeEnv, m *growthMachine, feed func(Record)) {
	e, m = newFakeEnv(), growthMachines(plan)[0].(*growthMachine)
	return e, m, func(r Record) {
		if e.beats > 0 && r.Sample != nil {
			e.c.Counted += jgStep - SampleEvery
		}
		e.feed(m, r)
	}
}

// jgFeed is the Feed of a judge.
func jgFeed(j *Judge) func(Record) {
	return func(r Record) {
		p := j.Position()
		j.Feed(Position{File: "20261215.jsonl", Offset: p.Offset + 1}, r)
	}
}

// jgHours are d in hours.
func jgHours(d time.Duration, perHour float64) uint64 { return uint64(d.Hours() * perHour * mib) }

// jgOf are the findings of a bound.
func jgOf(findings []Finding, bound string) []Finding {
	return slices.DeleteFunc(slices.Clone(findings), func(f Finding) bool { return f.Bound != bound })
}

func TestGrowthLeak(t *testing.T) {
	g := GrowthOf(hourly(t, 168, 2), start)
	require.Len(t, g.Days, 7)
	require.InDelta(t, 300, g.Days[6], 10)
	require.Equal(t, 317.0, g.Base, "the median of the hours 6 to 11")
	require.Equal(t, 294.0, g.Days[6])
	bound, _ := BoundByID("rss-growth")
	require.Equal(t, S2, bound.Grade(g.Days[6]))

	g = GrowthOf(hourly(t, 168, 0.25), start)
	require.GreaterOrEqual(t, g.Rising, 6)
	require.GreaterOrEqual(t, g.Days[6], 32.0, "a quarter of the bound's 128")
}

func TestGrowthFlat(t *testing.T) {
	hours := hourly(t, 168, 0)
	for i := range hours { // the garbage collector's sawtooth: the low is what it leaves
		hours[i].Min += float64(i % 3)
		hours[i].Median += 40 + float64(i%7)
		hours[i].Max += 80 + float64(i%11)*10
	}
	g := GrowthOf(hours, start)
	require.Len(t, g.Days, 7)
	for _, d := range g.Days {
		require.InDelta(t, 0, d, 1)
	}
	require.Zero(t, g.Rising)
}

func TestGrowthOfHours(t *testing.T) {
	hours := hourly(t, 168, 2)
	require.Zero(t, GrowthOf(hours[:11], start), "no baseline yet")
	require.Zero(t, GrowthOf(nil, start))
	require.Len(t, GrowthOf(hours[:35], start).Days, 1, "a day of 11 hours waits")
	require.Len(t, GrowthOf(hours[:36], start).Days, 2)

	// The hour that the process started in is not of its life.
	require.Equal(t, 319.0, GrowthOf(hours, start.Add(time.Minute)).Base)

	// A night in which the host slept moves the days and leaves no hole.
	slept := slices.Clone(hours[:120])
	for i := 30; i < len(slept); i++ {
		slept[i].Hour = slept[i].Hour.Add(9 * time.Hour)
	}
	require.Equal(t, GrowthOf(hours[:120], start), GrowthOf(slept, start))

	// Rising is the run up to the last day.
	for i := 72; i < 96; i++ {
		hours[i].Min = 300
	}
	require.Equal(t, 3, GrowthOf(hours, start).Rising)
}

func TestGrowthPerProcess(t *testing.T) {
	e, m, feed := jgEnv()
	at := t0
	run := func(hours int, began float64, mem func(up time.Duration) uint64) {
		d := time.Duration(hours) * time.Hour
		jgBeats(at, d, func(up time.Duration, s *Sample) {
			s.Server.Start, s.Server.PID, s.Server.RSS = began, int(began), mem(up)
			s.Children = nil
		}, feed)
		at = at.Add(d)
	}
	run(60, 120, func(time.Duration) uint64 { return 300 * mib })
	require.Len(t, m.grown(testBoot, 120), 6)
	run(40, 240, func(time.Duration) uint64 { return 900 * mib })
	run(30, 360, func(up time.Duration) uint64 { return 300*mib + jgHours(up, 100) })
	require.Empty(t, e.findings(), "each on its own baseline, and a life of 30 h on none")
	require.Len(t, m.grown(testBoot, 240), 6)
	require.Empty(t, m.grown(testBoot, 360))

	run(40, 480, func(up time.Duration) uint64 { return 300*mib + jgHours(up, 10) })
	require.Len(t, e.findings(), 1)
	require.Equal(t, "rss-growth", e.findings()[0].Bound)
	require.Equal(t, "process", e.findings()[0].Row)
	require.Equal(t, S2, e.findings()[0].Severity)
}

// TestGrowthLargestDay: the bound is on the largest day, so a growth that went
// back is still one, and its finding goes on.
func TestGrowthLargestDay(t *testing.T) {
	e, m, feed := jgEnv()
	jgBeats(t0, 73*time.Hour, func(up time.Duration, s *Sample) {
		if up >= 24*time.Hour && up < 48*time.Hour {
			s.Server.RSS += 200 * mib
		}
	}, feed)
	require.Len(t, e.findings(), 1)
	f := e.findings()[0]
	require.Equal(t, "rss-growth", f.Bound)
	require.Equal(t, 200.0, f.Value)
	require.Equal(t, time.Date(2026, 12, 18, 4, 0, 0, 0, time.UTC), f.End, "the last hour that closed")
	require.Equal(t, []string{"rss-growth", "72", "300.00", "200.00", "0.00", "0"}, m.tables(3)[0].Rows[0][2:])
}

// TestGrowthEnds: a finding ends at the grading that gives no severity, and
// what reaches the bound again is another.
func TestGrowthEnds(t *testing.T) {
	e, _, feed := jgEnv()
	jgBeats(t0, 62*time.Hour, func(up time.Duration, s *Sample) {
		// The second day reaches the bound with its first half, and as a whole
		// does not; the third does again.
		if h := (up - 19*time.Minute).Hours(); h >= 24 && h < 36 || h >= 48 {
			s.Server.RSS += 200 * mib
		}
	}, feed)
	of := e.findings()
	require.Len(t, of, 2)
	slices.SortFunc(of, func(a, b Finding) int { return a.At.Compare(b.At) })
	for i, at := range []time.Time{
		time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 17, 16, 0, 0, 0, time.UTC),
	} {
		require.Equal(t, "rss-growth", of[i].Bound)
		require.Equal(t, at, of[i].At)
	}
}

func TestChildGrowthPerPID(t *testing.T) {
	t.Parallel()
	const life = 96 * time.Hour
	t.Run("replaced every 6 h", func(t *testing.T) {
		e, m, feed := jgEnv()
		jgBeats(t0, life, func(up time.Duration, s *Sample) {
			n := int(up / (6 * time.Hour))
			c := &s.Children[0]
			c.PID, c.Start, c.RSS = 2000+n, float64(1000+n), 400*mib+jgHours(up%(6*time.Hour), 30)
		}, feed)
		require.Empty(t, e.findings())
		require.Len(t, m.s.Procs, jgProcs-1+16)
		require.Empty(t, m.s.Procs[1].Hours, "a child that ended young keeps no hours")
		// The report still counts them: the six that began in each life.
		var hours []string
		for _, row := range m.tables(1)[1].Rows {
			if row[1] >= "2000" {
				hours = append(hours, row[2])
			}
		}
		require.Equal(t, []string{"6", "6", "6", "6"}, hours)
	})
	t.Run("ended after it was judged", func(t *testing.T) {
		_, m, feed := jgEnv()
		jgBeats(t0, 46*time.Hour, func(up time.Duration, s *Sample) {
			if n := int(up / (4 * time.Hour)); n >= 10 { // at 40 h and at 44 h
				s.Children[0].PID, s.Children[0].Start = 2000+n, float64(1000+n)
			}
		}, feed)
		row := m.tables(2)[1].Rows[0]
		require.Equal(t, []string{"abr-sw", "1001", "40"}, row[:3])
		require.Equal(t, []string{"0.00", "0.00", "0.00"}, row[9:], "its growth stays in the report")
	})
	t.Run("one PID", func(t *testing.T) {
		e, m, feed := jgEnv()
		jgBeats(t0, life, func(up time.Duration, s *Sample) {
			s.Children[0].RSS += jgHours(up, 30)
			// The API was down from 05:59 to 06:01, over the close of an hour.
			if up >= 50*time.Hour+18*time.Minute && up < 50*time.Hour+20*time.Minute {
				s.Children[0].Name = "thumbnailer"
			}
		}, feed)
		require.Len(t, e.findings(), 1)
		f := e.findings()[0]
		require.Equal(t, "child-rss-growth", f.Bound)
		require.Equal(t, "abr-sw", f.Row)
		require.Equal(t, S1, f.Severity)
		require.Len(t, m.s.Procs, jgProcs)
		require.Equal(t, "abr-sw", m.s.Procs[1].Name)
		for _, hour := range m.s.Procs[1].Hours["rss"] {
			require.Equal(t, "abr-sw", hour.Name)
		}
	})
	t.Run("rising every day", func(t *testing.T) {
		e, _, feed := jgEnv()
		jgBeats(t0, 109*time.Hour, func(up time.Duration, s *Sample) { s.Children[0].RSS += jgHours(up, 0.5) }, feed)
		require.Len(t, e.findings(), 1)
		require.Equal(t, "trend-days", e.findings()[0].Bound)
		require.Equal(t, "child-rss-growth.abr-sw", e.findings()[0].Row)
		require.Equal(t, S2, e.findings()[0].Severity)
	})
	t.Run("in the swap", func(t *testing.T) {
		e, _, feed := jgEnv()
		jgBeats(t0, life, func(up time.Duration, s *Sample) { s.Children[0].Swap = jgHours(up, 2) }, feed)
		require.Len(t, e.findings(), 1)
		require.Equal(t, "child-rss-growth", e.findings()[0].Bound)
		require.Equal(t, S2, e.findings()[0].Severity)
	})
	t.Run("a PID that comes again", func(t *testing.T) {
		e, m, feed := jgEnv()
		jgBeats(t0, 80*time.Hour, func(up time.Duration, s *Sample) {
			if up >= 40*time.Hour {
				s.Children[0].Start, s.Children[0].RSS = 9000, 900*mib
			}
		}, feed)
		require.Empty(t, e.findings())
		require.Len(t, m.s.Procs, jgProcs+1)
	})
	t.Run("a PID and a start that come again after a reboot", func(t *testing.T) {
		_, m, feed := jgEnv()
		jgBeats(t0, 2*time.Hour, func(up time.Duration, s *Sample) {
			if up >= time.Hour {
				s.Boot = "ffffffff"
			}
		}, feed)
		require.Len(t, m.s.Procs, 2*jgProcs)
	})
}

func TestJudgeGrowthTables(t *testing.T) {
	e, m, feed := jgEnv()
	jgBeats(t0, 40*time.Hour, func(up time.Duration, s *Sample) {
		s.Children = s.Children[:1]
		c := &s.Children[0]
		c.RSS, c.Swap = 400*mib+jgHours(up, 1), 10*mib
		if up >= 24*time.Hour {
			c.FDSize = 128
			s.Server.Swap = 50 * mib
		}
	}, feed)
	require.Empty(t, e.findings())
	byTitle := func(day int) map[string]Table {
		out := map[string]Table{}
		for _, table := range m.tables(day) {
			for _, row := range table.Rows {
				require.Len(t, row, len(table.Head), table.Title)
			}
			out[table.Title] = table
		}
		require.Len(t, out, 3)
		return out
	}

	// The hours are those from 04:00 on: the first is 19 min after t0, and
	// the last has not closed.
	day := byTitle(2)
	require.Len(t, day["Growth of the server"].Rows, 8)
	require.Equal(t, []string{testBoot, "120", "rss-growth", "39", "300.00", "50.00", "50.00", "1"}, day["Growth of the server"].Rows[0])
	require.Equal(t, [][]string{{
		"abr-sw", "1001", "39", "400", "439", "10", "10", "64", "128", "22.50", "0.00", "0.00",
	}}, day["Growth of the children"].Rows)
	// 0.4 cores of the server and 0.95 of the child.
	require.Equal(t, [][]string{{"1.35", "1.35", "3.00", "739", "60", "799", "5120"}}, day["CPU and memory"].Rows)
	require.Equal(t, [][]string{{"1.35", "1.35", "3.00", "723", "10", "733", "5120"}}, byTitle(1)["CPU and memory"].Rows)

	none := byTitle(0) // before the clock-start, which is t0
	for title, table := range none {
		require.Empty(t, table.Rows, title)
	}

	// A process of less than a baseline has its hours and no growth, and a
	// last day under 2 h is part of the one before.
	e, m, feed = jgEnv()
	jgBeats(t0, 25*time.Hour, func(up time.Duration, s *Sample) {
		if up >= 24*time.Hour+10*time.Minute {
			s.Server.Start = 240
		}
	}, feed)
	require.Empty(t, e.findings())
	rows := byTitle(1)["Growth of the server"].Rows
	require.Len(t, rows, 16)
	require.Equal(t, []string{testBoot, "120", "rss-growth", "24", "300.00", "-", "-", "-"}, rows[0])
	require.Equal(t, []string{testBoot, "240", "rss-growth", "0", "-", "-", "-", "-"}, rows[8])
}

func TestJudgeCPU(t *testing.T) {
	const children = 0.95 + 0.4 + 0.16 + 0.05 + 0.25
	j := NewJudge(plan)
	feed := jgFeed(j)
	feed(mark("run-start", t0))
	feed(mark("clock-start", t0))
	jgBeats(t0, 62*time.Minute, func(_ time.Duration, s *Sample) {
		s.Server.CPU = (3.2 - children) * s.At.Sub(start).Seconds()
		s.Host.CPUBusy = 0.97
	}, feed)
	of := jgOf(j.Findings(), "cpu")
	require.Len(t, of, 1)
	require.Equal(t, S2, of[0].Severity)
	require.InDelta(t, 3.2, of[0].Value, 0.001)
	require.Equal(t, t0.Add(time.Hour), of[0].At)
	require.False(t, of[0].Calibration)
	require.Zero(t, j.Clock().Starved)
}

// TestGrowthCPUHours: an hour is one of heartbeat time, a finding lasts for
// as long as each hour reaches the bound, and what cannot be read adds
// nothing.
func TestGrowthCPUHours(t *testing.T) {
	cores := func(server float64) func(time.Duration, *Sample) {
		return func(_ time.Duration, s *Sample) {
			s.Children = nil
			s.Server.CPU = server * s.At.Sub(start).Seconds()
		}
	}
	e, _, feed := jgEnv()
	jgBeats(t0, 3*time.Hour+time.Minute, cores(5), feed)
	require.Len(t, e.findings(), 1, "three hours are one finding")
	require.Equal(t, S1, e.findings()[0].Severity)
	require.Equal(t, 3, e.findings()[0].Count)

	// An hour under the bound ends it, and the next one over it is another.
	// The day keeps its highest hour.
	e, m, feed := jgEnv()
	spent := 0.0
	jgBeats(t0, 3*time.Hour+time.Minute, func(up time.Duration, s *Sample) {
		s.Children, s.Server.CPU = nil, spent
		spent += []float64{5, 1, 4, 1}[up/time.Hour] * jgStep.Seconds()
	}, feed)
	of := jgOf(e.findings(), "cpu")
	require.Len(t, of, 2)
	require.Equal(t, []int{1, 1}, []int{of[0].Count, of[1].Count})
	require.InDelta(t, 5, m.s.Days[0].PeakCores, 0.001)

	// The CPU of a pause is in no hour.
	e, m, feed = jgEnv()
	jgBeats(t0, 30*time.Minute, cores(1), feed)
	e.c.Pauses = append(e.c.Pauses, Span{From: t0.Add(30 * time.Minute), To: t0.Add(5 * time.Hour), Why: "resume"})
	e.c.Counted -= jgStep // the first heartbeat after it adds no time
	jgBeats(t0.Add(5*time.Hour), 32*time.Minute, func(up time.Duration, s *Sample) {
		cores(1)(up, s)
		s.Server.CPU += 40000
	}, feed)
	require.Empty(t, jgOf(e.findings(), "cpu"))
	require.InDelta(t, 1, m.s.Days[0].PeakCores, 0.001)

	// A heartbeat that read nothing leaves its rise to the next one.
	e, m, feed = jgEnv()
	jgBeats(t0, 62*time.Minute, func(up time.Duration, s *Sample) {
		cores(1)(up, s)
		if up%(5*time.Minute) == time.Minute {
			s.ProcErr, s.Server = "other", Proc{}
		}
	}, feed)
	require.Empty(t, e.findings())
	require.InDelta(t, 1, m.s.Days[0].PeakCores, 0.001)
	require.Len(t, m.s.Procs, 1)

	// The mark cuts the hour and what holds.
	e, _, feed = jgEnv()
	e.c.Start = time.Time{}
	jgBeats(t0, 90*time.Minute, cores(3.5), feed)
	feed(mark("clock-start", t0.Add(90*time.Minute)))
	jgBeats(t0.Add(90*time.Minute), 62*time.Minute, cores(3.5), feed)
	of = jgOf(e.findings(), "cpu")
	require.Len(t, of, 2)
	require.True(t, of[0].Calibration)
	require.False(t, of[1].Calibration)
	require.False(t, of[1].At.Before(t0.Add(150*time.Minute-jgStep)))
}

func TestGrown(t *testing.T) {
	t.Parallel()
	six := []string{"cpu-growth", "fd-growth", "goroutine-growth", "heap-growth", "rss-growth", "thread-growth"}
	run := func(d time.Duration, edit func(time.Duration, *Sample)) *Judge {
		j := NewJudge(plan)
		feed := jgFeed(j)
		feed(mark("run-start", t0))
		feed(mark("clock-start", t0))
		jgBeats(t0, d, edit, feed)
		return j
	}
	j := run(40*time.Hour, nil)
	require.Equal(t, six, j.grown(testBoot, testStart))
	require.Empty(t, j.grown("ffffffff", testStart))
	require.Empty(t, j.grown(testBoot, 7))

	b, err := json.Marshal(j)
	require.NoError(t, err)
	back, err := LoadJudge(plan, b)
	require.NoError(t, err)
	require.Equal(t, six, back.grown(testBoot, testStart))

	require.Empty(t, run(36*time.Hour, nil).grown(testBoot, testStart), "35 whole hours: the first was cut by the start")
	require.Equal(t, six, run(37*time.Hour, nil).grown(testBoot, testStart))
	blind := run(40*time.Hour, func(_ time.Duration, s *Sample) { s.ProcErr = "other" })
	require.Empty(t, blind.grown(testBoot, testStart))
	for name, edit := range map[string]func(time.Duration, *Sample){
		"nothing read": func(_ time.Duration, s *Sample) { s.Metrics, s.MetricsErr, s.Series = nil, "timeout", 0 },
		"part of it":   func(_ time.Duration, s *Sample) { s.MetricsErr = "timeout" },
	} {
		require.Equal(t, []string{"cpu-growth", "rss-growth", "thread-growth"}, run(40*time.Hour, edit).grown(testBoot, testStart), name)
	}
}

// TestGrowthCheckpoint: a machine that is written, loaded and fed the rest
// has the state and the findings of one fed throughout.
func TestGrowthCheckpoint(t *testing.T) {
	leak := func(_ time.Duration, s *Sample) { s.Server.RSS += jgHours(s.At.Sub(t0), 10) }
	e, m, feed := jgEnv()
	jgBeats(t0, 45*time.Hour, leak, feed)

	cut := 30*time.Hour + 17*time.Minute
	e2, m2, feed2 := jgEnv()
	jgBeats(t0, cut, leak, feed2)
	b, err := json.Marshal(m2.state())
	require.NoError(t, err)
	*m2 = *growthMachines(plan)[0].(*growthMachine)
	require.NoError(t, json.Unmarshal(b, m2.state()))
	jgBeats(t0.Add(cut), 45*time.Hour-cut, leak, feed2)

	require.Len(t, e.findings(), 1)
	require.Equal(t, e.findings(), e2.findings())
	want, err := json.Marshal(m.state())
	require.NoError(t, err)
	got, err := json.Marshal(m2.state())
	require.NoError(t, err)
	require.JSONEq(t, string(want), string(got))
}

func TestJudgeTrendDays(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		perHour float64
		want    Severity
	}{{0.25, S2}, {1, S1}} {
		j := NewJudge(plan)
		feed := jgFeed(j)
		feed(mark("run-start", t0))
		feed(mark("clock-start", t0))
		jgBeats(t0, 7*24*time.Hour, func(up time.Duration, s *Sample) { s.Server.RSS += jgHours(up, tc.perHour) }, feed)
		of := jgOf(j.Findings(), "trend-days")
		require.Len(t, of, 1)
		require.Equal(t, tc.want, of[0].Severity)
		require.Equal(t, "rss-growth", of[0].Row)
		require.GreaterOrEqual(t, of[0].Value, 4.0)
	}
}

// TestGrowthTrendQuarter: four rising days are a finding from a quarter of the
// series' own S2 on, which is 32 MiB of rss-growth's 128.
func TestGrowthTrendQuarter(t *testing.T) {
	run := func(last int) []Finding {
		e, _, feed := jgEnv()
		jgBeats(t0, 109*time.Hour, func(up time.Duration, s *Sample) {
			s.Server.RSS += uint64(int((up-19*time.Minute)/(24*time.Hour)) * last * mib / 4)
		}, feed)
		return e.findings()
	}
	require.Empty(t, run(31))
	of := run(32)
	require.Len(t, of, 1)
	require.Equal(t, "trend-days", of[0].Bound)
	require.Equal(t, "rss-growth", of[0].Row)
	require.Equal(t, S2, of[0].Severity)
	require.Equal(t, 4.0, of[0].Value)
}

func TestJudgeGrowthStartsWhenGraded(t *testing.T) {
	t.Parallel()
	leak := func(_ time.Duration, s *Sample) { s.Server.RSS += jgHours(s.At.Sub(t0), 20) }
	j := NewJudge(plan)
	feed := jgFeed(j)
	feed(mark("run-start", t0))
	jgBeats(t0, time.Hour, leak, feed)
	feed(mark("clock-start", t0.Add(time.Hour)))
	jgBeats(t0.Add(time.Hour), 40*time.Hour, leak, feed)
	of := jgOf(j.Findings(), "rss-growth")
	require.Len(t, of, 1)
	require.False(t, of[0].Calibration)
	require.Equal(t, time.Date(2026, 12, 16, 16, 0, 0, 0, time.UTC), of[0].At, "the record that closed the 36th hour")
	require.Equal(t, FindingID("rss-growth", "process", of[0].At), of[0].ID)

	// One that holds at the clock-start counts from the next grading on.
	e, _, feed := jgEnv()
	e.c.Start = time.Time{}
	jgBeats(t0, 40*time.Hour, leak, feed)
	feed(mark("clock-start", t0.Add(40*time.Hour)))
	jgBeats(t0.Add(40*time.Hour), time.Hour, leak, feed)
	of = jgOf(e.findings(), "rss-growth")
	require.Len(t, of, 2)
	require.True(t, of[0].Calibration)
	require.False(t, of[1].Calibration)
	require.True(t, of[1].At.After(t0.Add(40*time.Hour)))
}
