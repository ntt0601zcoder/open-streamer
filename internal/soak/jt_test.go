package soak_test

import (
	"cmp"
	"maps"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// The builders, for the tests that drive a Judge.
var (
	t0        = soak.ForTestT0
	start     = soak.ForTestStart
	plan      = soak.ForTestPlan
	mark      = soak.ForTestMark
	heartbeat = soak.ForTestHeartbeat
	rec       = soak.ForTestRec
	hourly    = soak.ForTestHourly
)

// posOf is the position that the helpers give a record of a time: its day
// file, and the milliseconds since midnight as the offset, so that nextOf
// can tell where a judge stands.
func posOf(at time.Time) soak.Position {
	at = at.UTC()
	return soak.Position{File: at.Format("20060102") + ".jsonl", Offset: at.Sub(at.Truncate(24 * time.Hour)).Milliseconds()}
}

// nextOf is the time of the first heartbeat after the last record that the
// helpers fed to j, and t0 for a judge that has read nothing.
func nextOf(j *soak.Judge) time.Time {
	p := j.Position()
	if p == (soak.Position{}) {
		return t0
	}
	midnight, err := time.Parse("20060102.jsonl", p.File)
	if err != nil {
		panic(err)
	}
	return midnight.Add(time.Duration(p.Offset) * time.Millisecond).Truncate(soak.SampleEvery).Add(soak.SampleEvery)
}

// feedRecords hands records to j in their order, and returns what it opened
// or changed. The position never goes back: a window is written at its end,
// with the time of its start.
func feedRecords(j *soak.Judge, records ...soak.Record) []soak.Finding {
	out := make([]soak.Finding, 0, len(records))
	for _, r := range records {
		pos, last := posOf(r.Time()), j.Position()
		if cmp.Or(cmp.Compare(pos.File, last.File), cmp.Compare(pos.Offset, last.Offset)) < 0 {
			pos = last
		}
		out = append(out, j.Feed(pos, r)...)
	}
	return out
}

// feedStart hands a run-start and a clock-start mark to a judge that has
// read nothing, so that what follows is no calibration. A test with marks of
// its own feeds them first.
func feedStart(j *soak.Judge, at time.Time) {
	if j.Position() == (soak.Position{}) {
		feedRecords(j, mark("run-start", at), mark("clock-start", at))
	}
}

// feedHeartbeats hands j the heartbeats of [from, from+d), each changed by
// edit when it is not nil, i counting from 0. A judge that has read nothing
// gets feedStart's marks first.
func feedHeartbeats(j *soak.Judge, from time.Time, d time.Duration, edit func(i int, s *soak.Sample)) {
	feedStart(j, from)
	for i := range int(d / soak.SampleEvery) {
		s := heartbeat(from.Add(time.Duration(i) * soak.SampleEvery))
		if edit != nil {
			edit(i, &s)
		}
		feedRecords(j, rec(s))
	}
}

// findingOf is the one finding of a bound. None, or more than one, fails the
// test.
func findingOf(t testing.TB, findings []soak.Finding, bound string) soak.Finding {
	t.Helper()
	var of []soak.Finding
	for _, f := range findings {
		if f.Bound == bound {
			of = append(of, f)
		}
	}
	require.Len(t, of, 1, "the findings of %s", bound)
	return of[0]
}

// feedSyntheticDay hands j a time d of a whole run, from where it stands:
// the heartbeats with 300 series, the players, and every record kind that a
// run writes, on the timetable. It returns the heap in use after a garbage
// collection. An operation that would end after d is left out.
func feedSyntheticDay(t testing.TB, j *soak.Judge, d time.Duration) uint64 {
	t.Helper()
	from := nextOf(j)
	feedStart(j, from)
	s := synthetic{to: from.Add(d), players: soak.Players(plan)}
	pad := map[string]float64{}
	for i := range 300 {
		pad[soak.SeriesKey("openstreamer_track_frames_total", map[string]string{"stream": "s-vod", "hub": "source", "kind": "video", "track": strconv.Itoa(i)})] = 1
	}
	table := soak.Timetable()
	s.add(from, soak.Event{At: from, Row: "in-rtmp", Kind: "source-start", Streams: []string{"s-rtmp"}, Got: "adopted", Value: float64(start.Unix())})
	for at := from; at.Before(s.to); at = at.Add(soak.SampleEvery) {
		for _, c := range table {
			for _, begin := range starts(c, at, at.Add(soak.SampleEvery)) {
				if !begin.Add(c.Length).After(s.to) {
					s.run(c, begin)
				}
			}
		}
		s.regular(at)
		feedRecords(j, s.due(at)...)

		beat := heartbeat(at)
		for k, v := range pad {
			if len(beat.Metrics) >= 300 {
				break
			}
			beat.Metrics[k] = v
		}
		feedRecords(j, rec(beat))
		for _, p := range s.players {
			feedRecords(j, rec(progressAt(p, at)))
		}
	}
	feedRecords(j, s.due(s.to)...)
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	return m.HeapInuse
}

// progressAt is a healthy report of a player at a time: it has played since
// start, at 100 kB/s, and its 33-bit time wraps every 26.5 h.
func progressAt(p soak.PlayerSpec, at time.Time) soak.Progress {
	const wrap = float64(1<<33) / 90000
	up := at.Sub(start).Seconds()
	wraps := uint64(up / wrap)
	out := soak.Progress{
		At: at, Mono: int64(at.Sub(start)), Row: p.Row, Connected: true, Units: uint64(up / 2), Bytes: uint64(up * 100e3),
		WrapIn: -1, SessionAge: up, Beyond24: p.SessionOutput() == "rtmp" && up > 0xFFFFFF/1000.0,
	}
	if slices.Contains(soak.WrapRows(), p.Row) {
		out.Wraps, out.WrapIn = wraps, float64(wraps+1)*wrap-up
	}
	return out
}

// synthetic makes the records of feedSyntheticDay that are not on every
// heartbeat, and holds those that are not due yet.
type synthetic struct {
	to      time.Time
	players []soak.PlayerSpec
	pending []dueRecord
	n       int // the operations so far, which the toggles and the turns count by
	av      int // the measures of sound against picture so far, whose turn is over ProbeRows
}

// dueRecord is a record and the time it is written.
type dueRecord struct {
	at time.Time
	r  soak.Record
}

// add holds a record until a time.
func (s *synthetic) add(at time.Time, v any) { s.pending = append(s.pending, dueRecord{at, rec(v)}) }

// due takes the records that are written by a time, in the order they are.
func (s *synthetic) due(at time.Time) []soak.Record {
	slices.SortStableFunc(s.pending, func(a, b dueRecord) int { return a.at.Compare(b.at) })
	n := 0
	for n < len(s.pending) && !s.pending[n].at.After(at) {
		n++
	}
	out := make([]soak.Record, 0, n)
	for _, p := range s.pending[:n] {
		out = append(out, p.r)
	}
	s.pending = slices.Delete(s.pending, 0, n)
	return out
}

// regular makes what comes by the minute, by ten minutes and by the hour
// beside the timetable.
func (s *synthetic) regular(at time.Time) {
	if at.Second() != 0 {
		return
	}
	s.add(at, soak.Event{At: at, Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "delivered", Value: 6})
	s.add(at, soak.Event{At: at, Row: "event-feed", Kind: "feed", Value: 6})
	if at.Minute()%10 == 0 {
		s.add(at, soak.ConsoleTab{At: at, OK: true, Heap: 40e6, Nodes: 2000, Cards: 4})
	}
	if at.Minute() == 0 {
		s.add(at, soak.Event{At: at, Row: "reload", Kind: "hold", Got: "wrap", Value: 60})
		s.add(at, soak.Finding{ID: soak.FindingID("stall", "out-rtsp", at), At: at, End: at, Row: "out-rtsp", Bound: "stall", Severity: soak.S2, Value: 21, Count: 1})
		s.add(at, soak.GuardHit{At: at, Record: "event", Kinds: []string{"secret"}})
		s.add(at, soak.Mark{At: at, Kind: "grade", Finding: soak.FindingID("secret", "secret-scan", at), Reason: "tool-fault"})
	}
}

// toggled are the two states of each toggle row.
var toggled = map[string][2]string{
	"edit-outputs": {"on/a", "off/b"}, "edit-live": {"en", "vi"}, "edit-timeout": {"10", "12"},
	"edit-rebuild": {"both/300", "video/300"}, "template-rebuild": {"10", "20"}, "asset-refresh": {"a", "b"},
	"edit-meta": {"a", "b"},
}

// edits are what the server answers to the edit of each row that has one.
var edits = map[string]string{
	"edit-outputs": "outputs", "edit-live": "live", "edit-timeout": "live", "edit-rebuild": "rebuild",
	"template-rebuild": "rebuild", "stream-churn": "live", "session-kick": "403", "failover": "pinned",
}

// steps makes the answers of a row added on 2026-12-23, from the table of
// their expected words, which are written at a time.
func (s *synthetic) steps(row string, at, written time.Time) {
	for _, v := range soak.ForTestSteps(row, at) {
		if v.Kind == "edit" && v.Expect != "unchanged" { // which names no stream
			v.Streams = mustRow(row).Streams
		}
		s.add(written, v)
	}
}

// run makes the records of one start of a line of the timetable.
func (s *synthetic) run(c soak.Cadence, begin time.Time) {
	end := begin.Add(c.Length)
	turn := s.players[s.n%len(s.players)]
	s.n++
	check := func(expect string, value float64) {
		s.add(end, soak.Event{At: begin, Row: c.Row, Kind: "check", Expect: expect, Got: expect, Value: value})
	}
	switch c.Row {
	case "churn-players", "conform-long":
		s.add(end, soak.Window{At: begin, Dur: c.Length, Row: turn.Row, Long: c.Row == "conform-long", Frames: 700, Rules: map[string]int{}})
		return
	case "decode-probe":
		s.add(end, soak.Event{At: begin, Row: c.Row, Kind: "probe", Target: turn.Row, Streams: []string{turn.Stream}, Window: c.Length, Expect: "ok", Got: "ok"})
		// The measures take a turn of their own, so that every row has one
		// about every 3 h 8 min and no clean week is silent.
		rows := soak.ProbeRows(plan)
		for range 2 {
			row := rows[s.av%len(rows)]
			s.av++
			i := slices.IndexFunc(s.players, func(p soak.PlayerSpec) bool { return p.Row == row })
			s.add(end, soak.Event{At: begin, Row: c.Row, Kind: "av", Target: row, Streams: []string{s.players[i].Stream}, Window: c.Length, Expect: "paired", Got: "paired"})
		}
		return
	case "snapshot":
		s.add(begin, soak.Snapshot{At: begin, Metrics: heartbeat(begin).Metrics})
		return
	case "secret-scan":
		for _, where := range []string{"journal", "tool-journal", "metrics", "status", "sessions", "streams", "policies", "config"} {
			s.add(end, soak.Scan{At: end, Where: where, Kinds: map[string]int{}, Bytes: 4096})
		}
		return
	case "dvr":
		check("200", 0)
		s.add(end, soak.Event{At: begin, Row: c.Row, Kind: "check", Expect: "played", Got: "played", Window: 5 * time.Second})
		s.add(end, soak.Window{At: begin, Dur: 5 * time.Second, Row: c.Row, Frames: 15000, Rules: map[string]int{}})
		return
	case "dvr-ladder":
		s.add(end, soak.Window{At: begin, Dur: 5 * time.Second, Row: c.Row, Frames: 3000, Rules: map[string]int{}})
		s.steps(c.Row, begin, end)
		return
	case "settings":
		s.steps(c.Row, begin, end)
		return
	case "sign-ins":
		check("admitted", float64(start.Unix())) // since when the one in use is open
		s.steps(c.Row, begin, end)
		return
	case "auth":
		check("401", 0)
		s.add(end, soak.Event{At: begin, Row: "play-token", Kind: "check", Expect: "403", Got: "403"})
		return
	case "policy":
		check("403", 0)
		check("200", 0)
		check("counted", 0)
		return
	case "watermark":
		check("ok", 0)
		return
	case "thumbnail", "docs", "console-read":
		check("200", 5)
		return
	}

	// An operation of the scheduler.
	first, last := soak.Event{At: begin, Row: c.Row, Kind: "op"}, soak.Event{At: end, Row: c.Row, Kind: "op"}
	if states, ok := toggled[c.Row]; ok {
		n := int(begin.Unix() / int64(c.Every/time.Second))
		first.Expect, last.Got = states[n%2], states[(n+1)%2]
	}
	if c.Row == "runtime-churn" {
		last.Expect, last.Got, last.Value = "reaped", "reaped", 32
	}
	s.add(begin, first)
	if c.Busy > 0 && c.Row != "runtime-churn" && c.Row != "session-kick" {
		streams := mustRow(c.Row).Streams
		if c.Row == "storm" {
			streams = plan.Streams
			s.add(begin, soak.Event{At: begin, Row: c.Row, Kind: "storm", Value: 210})
		}
		s.add(begin, soak.Event{At: begin, Row: c.Row, Kind: "planned", Streams: streams, Window: c.Busy})
	}
	s.steps(c.Row, end, end)
	if answer, ok := edits[c.Row]; ok {
		s.add(end, soak.Event{At: end, Row: c.Row, Kind: "edit", Streams: mustRow(c.Row).Streams, Expect: answer, Got: answer})
	}
	if c.Row == "failover" {
		s.add(begin.Add(8*time.Second), soak.Event{At: begin.Add(8 * time.Second), Row: c.Row, Kind: "active-input", Streams: []string{"s-fo"}, Value: 1})
		s.add(begin.Add(192*time.Second), soak.Event{At: begin.Add(192 * time.Second), Row: c.Row, Kind: "active-input", Streams: []string{"s-fo"}})
	}
	s.add(end, last)
}

func TestHelpers(t *testing.T) {
	// What each builder gives.
	require.Equal(t, "20261215T0341", t0.Format("20060102T1504"))
	require.Equal(t, "v2.0.1", plan.Version)
	require.Equal(t, soak.BoundsHash(), mark("clock-start", t0).Mark.BoundsHash)
	require.True(t, mark("resume", t0).Mark.Journal)
	beat := heartbeat(t0.Add(10 * time.Second))
	require.Equal(t, t0.Add(10*time.Second).Sub(start), time.Duration(beat.Mono))
	require.Equal(t, -1, beat.NVENC)
	require.Equal(t, 2, heartbeat(t0).NVENC)
	require.Len(t, beat.Streams, len(plan.Streams))
	require.Equal(t, -1, beat.Children[0].FDs)
	for _, s := range soak.JudgedSeries() {
		require.True(t, slices.ContainsFunc(slices.Collect(maps.Keys(beat.Metrics)), func(key string) bool {
			return key == s.Family || strings.HasPrefix(key, s.Family+"{")
		}), "%s is in no heartbeat", s.Family)
	}
	for key, n := range beat.Sessions {
		stream, output, _ := strings.Cut(key, "/")
		require.EqualValues(t, n, beat.Metrics[soak.SeriesKey("openstreamer_stream_sessions", map[string]string{"stream": stream, "output": output})], key)
	}
	require.Equal(t, 2, beat.Sessions["s-rtmp/hls"])
	require.Equal(t, "scan", rec(soak.Scan{At: t0}).Kind)
	require.PanicsWithValue(t, "rec: string is no record", func() { rec("x") })
	up := hourly(t, 168, 2)
	require.Len(t, up, 168)
	require.Equal(t, start, up[0].Hour)
	require.Equal(t, 300.0, up[150].Min-up[0].Min)

	of := soak.Finding{Bound: "stall", Row: "out-srt"}
	require.Equal(t, of, findingOf(t, []soak.Finding{{Bound: "rss"}, of}, "stall"))

	// feedHeartbeats through the skeleton judge, then feedSyntheticDay from
	// where that stopped.
	j := soak.NewJudge(plan)
	require.Equal(t, t0, nextOf(j))
	var seen []int
	feedHeartbeats(j, t0, time.Minute, func(i int, s *soak.Sample) { seen = append(seen, i); s.Healthz = false })
	require.Equal(t, []int{0, 1, 2, 3, 4, 5}, seen)
	require.Equal(t, t0.Add(time.Minute), nextOf(j))
	feedHeartbeats(j, nextOf(j), time.Minute, nil)
	require.Equal(t, t0.Add(2*time.Minute), nextOf(j))
	require.NotZero(t, feedSyntheticDay(t, j, 10*time.Minute))
	require.Equal(t, t0.Add(12*time.Minute), nextOf(j))
	require.Equal(t, soak.Position{File: "20261215.jsonl", Offset: (3*3600 + 52*60 + 50) * 1000}, j.Position())
	old := j.Position()
	require.Empty(t, feedRecords(j, rec(soak.Window{At: t0})))
	require.Equal(t, old, j.Position(), "a record that began earlier leaves the position")
}

// TestSyntheticDayKinds: a synthetic day has every record kind and every
// event kind that a run writes, and only words of Words.
func TestSyntheticDayKinds(t *testing.T) {
	s := synthetic{to: t0.Add(24 * time.Hour), players: soak.Players(plan)}
	for at := t0; at.Before(s.to); at = at.Add(soak.SampleEvery) {
		s.regular(at)
	}
	for _, c := range soak.Timetable() {
		for _, begin := range starts(c, t0, s.to) {
			s.run(c, begin)
		}
	}
	records, events, long := map[string]int{}, map[soak.EventKind]int{}, 0
	measures := map[string]int{} // by the player row
	last := time.Time{}
	for _, r := range s.due(s.to.Add(time.Hour)) {
		records[r.Kind]++
		if r.Event != nil {
			events[r.Event.Kind]++
			if r.Event.Kind == "av" {
				measures[r.Event.Target]++
			}
			for _, w := range []string{r.Event.Expect, r.Event.Got} {
				_, err := strconv.Atoi(w)
				require.True(t, w == "" || err == nil || slices.Contains(soak.Words(), w), w)
			}
		}
		if r.Window != nil && r.Window.Long {
			long++
			require.False(t, r.Time().Before(last))
			last = r.Time()
		}
	}
	require.Empty(t, s.pending)
	require.ElementsMatch(t, []string{"snapshot", "event", "window", "scan", "console", "mark", "finding", "guard"}, slices.Collect(maps.Keys(records)))
	require.ElementsMatch(t, []soak.EventKind{
		"planned", "op", "hold", "edit", "check", "probe", "av", "webhook", "feed", "active-input", "storm",
	}, slices.Collect(maps.Keys(events)))
	require.Equal(t, 96, long)
	require.Equal(t, 24, events["active-input"], "12 failovers, two events each")
	require.Equal(t, 192, events["av"], "96 slots, two measures each")
	require.ElementsMatch(t, soak.ProbeRows(plan), slices.Collect(maps.Keys(measures)))
	for row, n := range measures {
		require.GreaterOrEqual(t, n, 7, "%s has one every 3 h 8 min", row)
	}
}
