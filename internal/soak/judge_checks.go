package soak

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The rules over what the soak did and asked: the hourly checks, the answers
// to its edits, the decode probes and their measures of sound against
// picture, the webhooks, and the size and the gaps of the recording. The
// records say what was read and judge nothing; the windows and the pauses
// are the judge's.

// checkMachines are the machines of Task 11k: the rules over checks, probes,
// edits, webhooks and the recording.
func checkMachines(p Plan) []machine {
	return []machine{&checkAnswers{}, newCheckProbes(p), newCheckSound(p), newCheckRecording(p), &checkHooks{}}
}

// The titles of this lane's tables.
const (
	checkTitleProbes    = "Decode probes"
	checkTitleSound     = "Picture and sound"
	checkTitlePlaybacks = "DVR playbacks"
	checkTitleGaps      = "DVR gaps"
	checkTitleHooks     = "Webhooks"
)

const (
	// checkDVR is the row of the recording whose size is judged,
	// checkDVRStream its stream, and checkDVRPlayer the player that reads the
	// same media.
	checkDVR       = "dvr"
	checkDVRStream = "s-fo"
	checkDVRPlayer = "play-s-fo"
	// checkDVRKept is the media that the recording is expected to hold: its
	// retention of one hour, and one chunk, since the sweep deletes only
	// whole chunks.
	checkDVRKept = 2 * time.Hour

	// checkBaseOf is how many measures make the base of a direct row.
	checkBaseOf = 3

	// checkNone stands in a table for a value that does not exist.
	checkNone = "-"
)

// checkRecordings are the recordings, by the row of their checks. Each is
// excused by the windows of its own stream.
var checkRecordings = []struct{ Row, Stream string }{
	{checkDVR, checkDVRStream},
	{"dvr-ladder", "abr-loop"},
}

// checkSignInRows are the rows that try the tokens of sign-ins. "admitted" is
// a token that was let in; any other word that they expect of one says why
// the server must refuse it. sign-ins expects bounded too, a count that is
// never answered admitted.
var checkSignInRows = []string{"sign-in", "sign-ins", "sign-in-revoke"}

// checkDVRBytes is the series of the recording's size.
var checkDVRBytes = SeriesKey("openstreamer_dvr_bytes", map[string]string{"stream": checkDVRStream})

// checkGrade is the severity that the table gives a value.
func checkGrade(bound string, v float64) Severity {
	b, _ := BoundByID(bound)
	return b.Grade(v)
}

// checkServed reports whether an answer is a 2xx status.
func checkServed(got string) bool {
	status, err := strconv.Atoi(got)
	return err == nil && status/100 == 2
}

// checkUnix is the time of a Value in Unix seconds.
func checkUnix(v float64) time.Time {
	s, frac := math.Modf(v)
	return time.Unix(int64(s), int64(frac*1e9)).UTC()
}

// checkMedian is the median of v, which is not empty.
func checkMedian(v []float64) float64 {
	v = slices.Sorted(slices.Values(v))
	return (v[(len(v)-1)/2] + v[len(v)/2]) / 2
}

// checkNumber is a number of a table, to one decimal.
func checkNumber(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10+0, 'f', -1, 64) // + 0: no "-0"
}

// checkSpanExcused reports whether the span of a probe overlaps a planned
// window of one of its streams, a pause or a recovery window. The server has
// no stream soak-push: what it carries is the push of s-rtsp.
func checkSpanExcused(e judgeEnv, ev *Event) bool {
	return slices.ContainsFunc(ev.Streams, func(stream string) bool {
		if stream == pushStream {
			stream = PlayerSpec{Stream: pushStream}.streams()[0]
		}
		return e.spanExcused(stream, ev.At, ev.At.Add(ev.Window))
	})
}

// checkProcess is the server's process, as the last heartbeat that read it.
type checkProcess struct {
	Boot  string
	Start float64 // 0: none was read
}

// changed reads a heartbeat, and reports whether it shows another process
// than the last one read.
func (p *checkProcess) changed(s *Sample) bool {
	if s.ProcErr != "" || s.Server.Start <= 0 {
		return false
	}
	was := *p
	*p = checkProcess{Boot: s.Boot, Start: s.Server.Start}
	return was.Start > 0 && was != *p
}

// checkDays holds what a report shows by counted day, each cell under a key.
type checkDays[V any] struct {
	Of   map[int]map[string]*V
	Last int // the last day of a report, which a short day after it is part of
}

// see keeps the last day, from every heartbeat.
func (d *checkDays[V]) see(c Clock) { _, d.Last = countedBlocks(c) }

// cell is today's cell of a key.
func (d *checkDays[V]) cell(c Clock, key string) *V {
	_, today := countedBlock(c)
	if d.Of == nil {
		d.Of = map[int]map[string]*V{}
	}
	if d.Of[today] == nil {
		d.Of[today] = map[string]*V{}
	}
	if d.Of[today][key] == nil {
		d.Of[today][key] = new(V)
	}
	return d.Of[today][key]
}

// cells are the cells of a key that a report's day holds, the oldest first.
func (d *checkDays[V]) cells(day int, key string) []*V {
	var days []int
	for of, cells := range d.Of {
		if cells[key] != nil && (of == day || day == d.Last && of > day) {
			days = append(days, of)
		}
	}
	slices.Sort(days)
	out := make([]*V, 0, len(days))
	for _, of := range days {
		out = append(out, d.Of[of][key])
	}
	return out
}

// checkAnswers judges the answers: of the checks of every row, but the gaps
// and the playbacks of the recordings, of the edits, and of the reaper of
// runtime streams.
type checkAnswers struct{ s checkAnswersState }

type checkAnswersState struct {
	Process  checkProcess
	DocsRead bool      // a docs check has read the site of this process
	Latest   time.Time // of the records so far
}

func (*checkAnswers) name() string { return "check-answers" }

func (m *checkAnswers) state() any { return &m.s }

func (*checkAnswers) tables(int) []Table { return nil }

func (*checkAnswers) clockStart(judgeEnv, time.Time) {}

func (m *checkAnswers) feed(e judgeEnv, r Record) {
	if at := r.Time(); at.After(m.s.Latest) {
		m.s.Latest = at
	}
	switch {
	case r.Sample != nil:
		if m.s.Process.changed(r.Sample) {
			m.s.DocsRead = false
		}
	case r.Event != nil:
		switch ev := r.Event; ev.Kind {
		case "check":
			m.check(e, ev)
		case "edit":
			m.outcome(e, ev)
		case "op":
			// The end of a publisher: the time until its stream was reaped.
			if ev.Row == "runtime-churn" && ev.Got != "" && ev.Got != "skipped" {
				e.file("runtime-reap", ev.Row, ev.At, ev.Value)
			}
		}
	}
}

// check judges a check, of whatever row. No window excuses a door that is
// open.
func (m *checkAnswers) check(e judgeEnv, ev *Event) {
	if _, ok := checkRecorded(ev); ok {
		return
	}
	if ev.Got == "admitted" && ev.Expect != "admitted" && slices.Contains(checkSignInRows, ev.Row) {
		e.file("auth-open", ev.Row, ev.At, 1)
		return
	}
	if checkServed(ev.Got) {
		switch {
		case ev.Row == "auth":
			e.file("auth-open", ev.Row, ev.At, 1)
			return
		case ev.Row == "play-token", ev.Row == "policy" && ev.Expect == "403":
			e.file("token-bypass", ev.Row, ev.At, 1)
			return
		}
	}
	switch ev.Row {
	case "thumbnail":
		if !e.excused("thumbnail-age", "abr-sw", ev.At) {
			e.file("thumbnail-age", ev.Row, ev.At, ev.Value)
		}
	case "docs":
		// The first read of a process builds the site.
		if m.s.DocsRead {
			e.file("docs-read", ev.Row, ev.At, ev.Value)
		}
		m.s.DocsRead = true
	}
	m.outcome(e, ev)
}

// outcome judges an answer against the expected one. An operation that was
// in flight when a recovery window opened may fail: it began before the
// window, and the latest record is inside it.
func (m *checkAnswers) outcome(e judgeEnv, ev *Event) {
	if ev.Got == ev.Expect || e.excused("edit-outcome", "", ev.At) || e.excused("edit-outcome", "", m.s.Latest) {
		return
	}
	e.file("edit-outcome", ev.Row, ev.At, 1)
}

// checkProbes judges the decode probes.
type checkProbes struct {
	rows []string
	s    checkProbesState
}

type checkProbesState struct {
	Days checkDays[checkProbeDay] // by the player row
}

// checkProbeDay is what the probes of one output gave in a day.
type checkProbeDay struct {
	Judged, Excused, Exits int
	Lines, Most            float64 // that ffmpeg printed in the judged ones
}

func newCheckProbes(p Plan) *checkProbes { return &checkProbes{rows: ProbeRows(p)} }

func (*checkProbes) name() string { return "check-probes" }

func (m *checkProbes) state() any { return &m.s }

func (*checkProbes) clockStart(judgeEnv, time.Time) {}

func (m *checkProbes) feed(e judgeEnv, r Record) {
	if r.Sample != nil {
		m.s.Days.see(e.clock())
	}
	ev := r.Event
	if ev == nil || ev.Kind != "probe" {
		return
	}
	day := m.s.Days.cell(e.clock(), ev.Target)
	if checkSpanExcused(e, ev) {
		day.Excused++
		return
	}
	day.Judged++
	day.Lines += ev.Value
	day.Most = max(day.Most, ev.Value)
	// MediaMTX, which the push goes through, starts a reader in the middle of
	// a GOP, and ffmpeg prints a few lines for the pictures before the first
	// keyframe. They say nothing of this server, so the report alone has them.
	if ev.Target != pushRow {
		e.file("decode-errors", ev.Target, ev.At, ev.Value)
	}
	// An output that ffmpeg could not open prints a line or two, which a
	// calibrated decode-errors may let pass.
	if ev.Got != ev.Expect {
		day.Exits++
		e.file("edit-outcome", ev.Target, ev.At, 1)
	}
}

func (m *checkProbes) tables(day int) []Table {
	t := Table{Title: checkTitleProbes, Head: []string{"Output", "Judged", "Excused", "Exits", "Lines", "Most lines"}}
	for _, row := range m.rows {
		var sum checkProbeDay
		for _, d := range m.s.Days.cells(day, row) {
			sum.Judged += d.Judged
			sum.Excused += d.Excused
			sum.Exits += d.Exits
			sum.Lines += d.Lines
			sum.Most = max(sum.Most, d.Most)
		}
		t.Rows = append(t.Rows, []string{
			row, strconv.Itoa(sum.Judged), strconv.Itoa(sum.Excused), strconv.Itoa(sum.Exits), checkNumber(sum.Lines), checkNumber(sum.Most),
		})
	}
	return []Table{t}
}

// checkSound judges the measures of sound against picture that go with the
// decode probes.
type checkSound struct {
	rows   []checkSoundRow
	relays []string // the streams of the relay rows
	s      checkSoundState
}

// checkSoundRow is an output that is measured, and how.
type checkSoundRow struct {
	Row, Stream string
	Bound       string // that its offset is judged by
}

// The three bounds of an offset. Which one a row has also says how its
// base is made: a push has none, a direct row one for the run, and a relay
// row one for each time that the server read the relay.
const (
	checkDirect = "av-offset"
	checkRelay  = "av-offset-relay"
	checkPush   = "av-offset-push"
)

type checkSoundState struct {
	Process checkProcess
	Pauses  int    // of the clock
	Layout  string // the state that the last edit-rebuild left; its first word is the layout of s-httpts
	Rows    map[string]*checkSoundOf
	Days    checkDays[checkSoundDay] // by the player row
}

// checkSoundOf is what is known of one output.
type checkSoundOf struct {
	First []float64 // the measures of a direct row, until they make its base
	Base  *float64
	// Far is how far the last judged measure stood from the base, 0 when that
	// was within av-creep, and FarAt when the first of those in a row began.
	Far   float64
	FarAt time.Time
	// Moved is when the server may last have read the relay anew.
	Moved time.Time
	// Paired is the counted time at the last paired measure, and Silent when
	// the time since then reached av-silent: zero, it has not.
	Paired time.Duration
	Silent time.Time
}

// checkSoundDay is what the measures of one output gave in a day.
type checkSoundDay struct {
	Offsets                            []float64 // of the judged measures, some eight a day
	Base                               *float64  // against which the last one was judged
	Excused, Unpaired, NoSound, Errors int
	Dropped                            map[string]int // how often the base was, by why
}

func newCheckSound(p Plan) *checkSound {
	m := &checkSound{s: checkSoundState{Rows: map[string]*checkSoundOf{}}}
	probed, relayed := ProbeRows(p), RelayRows()
	for _, pl := range Players(p) {
		if !slices.Contains(probed, pl.Row) {
			continue
		}
		row := checkSoundRow{Row: pl.Row, Stream: pl.Stream, Bound: checkDirect}
		switch {
		case pl.Output == "push":
			row.Bound = checkPush
		case slices.Contains(relayed, pl.Row):
			row.Bound = checkRelay
			m.relays = append(m.relays, pl.Stream)
		}
		m.rows = append(m.rows, row)
	}
	return m
}

func (*checkSound) name() string { return "check-sound" }

func (m *checkSound) state() any { return &m.s }

// of is the state of a row.
func (m *checkSound) of(row string) *checkSoundOf {
	if m.s.Rows[row] == nil {
		m.s.Rows[row] = &checkSoundOf{}
	}
	return m.s.Rows[row]
}

// clockStart begins the counts of the silence and the direct rows' bases,
// and a creep that goes on is a new one. The relay rows' bases stay: nothing
// moved.
func (m *checkSound) clockStart(judgeEnv, time.Time) {
	for _, row := range m.rows {
		of := m.of(row.Row)
		of.First, of.Far, of.Paired, of.Silent = nil, 0, 0, time.Time{}
		if row.Bound != checkRelay {
			of.Base = nil
		}
	}
}

func (m *checkSound) feed(e judgeEnv, r Record) {
	switch {
	case r.Sample != nil:
		m.beat(e, r.Sample)
	case r.Event != nil:
		m.event(e, r.Event)
	}
}

// beat reads from a heartbeat what makes the server read the relay anew, and
// counts the silences.
func (m *checkSound) beat(e judgeEnv, s *Sample) {
	c := e.clock()
	m.s.Days.see(c)
	if n := len(c.Pauses); n > m.s.Pauses {
		m.s.Pauses = n
		m.moved(e, s.At, "pause", m.relays)
	}
	if m.s.Process.changed(s) {
		m.moved(e, s.At, "restart", m.relays)
	}
	if s.APIErr == "" {
		for i := range s.Streams {
			if st := &s.Streams[i]; st.State != "running" {
				m.moved(e, s.At, "down", []string{st.Name})
			}
		}
	}

	if c.Start.IsZero() {
		return
	}
	bound, _ := BoundByID("av-silent")
	for _, row := range m.rows {
		of := m.of(row.Row)
		silent := (c.Counted - of.Paired).Hours()
		if bound.Grade(silent) == SeverityNone {
			continue
		}
		if of.Silent.IsZero() {
			of.Silent = s.At
		}
		e.file(bound.ID, row.Row, of.Silent, silent)
	}
}

func (m *checkSound) event(e judgeEnv, ev *Event) {
	switch ev.Kind {
	case "av":
		m.measure(e, ev)
	case "planned":
		if ev.Row != "storm" { // which moves the players only
			m.moved(e, ev.At, "window", ev.Streams)
		}
	case "source-start":
		if ev.Got == "started" { // one that was adopted never stopped
			m.moved(e, ev.At, "source", ev.Streams)
		}
	case "op":
		if ev.Row == "edit-rebuild" && ev.Got != "" && ev.Got != "skipped" {
			m.s.Layout = ev.Got
		}
	}
}

// moved drops the bases of the relay rows of some streams: the server may
// have read the relay anew, which may place the sound anew.
func (m *checkSound) moved(e judgeEnv, at time.Time, why string, streams []string) {
	for _, row := range m.rows {
		if row.Bound != checkRelay || !slices.Contains(streams, row.Stream) {
			continue
		}
		of := m.of(row.Row)
		of.Moved = at
		if of.Base == nil {
			continue
		}
		of.Base, of.Far = nil, 0
		day := m.s.Days.cell(e.clock(), row.Row)
		if day.Dropped == nil {
			day.Dropped = map[string]int{}
		}
		day.Dropped[why]++
	}
}

// measure judges one measure, unless its span is excused: then it only ends
// a silence.
func (m *checkSound) measure(e judgeEnv, ev *Event) {
	i := slices.IndexFunc(m.rows, func(row checkSoundRow) bool { return row.Row == ev.Target })
	if i < 0 {
		return
	}
	c, row, of := e.clock(), m.rows[i], m.of(ev.Target)
	day := m.s.Days.cell(c, row.Row)
	if ev.Got == "paired" {
		of.Paired, of.Silent = c.Counted, time.Time{}
	}
	if checkSpanExcused(e, ev) {
		day.Excused++
		return
	}
	switch ev.Got {
	case "paired":
		day.Offsets = append(day.Offsets, ev.Value)
		e.file(row.Bound, row.Row, ev.At, math.Abs(ev.Value))
		m.creep(e, ev, row, of)
		if of.Base != nil {
			day.Base = of.Base
		}
		return
	case "unpaired":
		day.Unpaired++
	case "no-sound":
		day.NoSound++
		if row.Row == "play-s-httpts" && !strings.HasPrefix(m.s.Layout, "both") {
			return // its layout may hold no sound
		}
	default:
		day.Errors++
	}
	e.file("av-marks", row.Row, ev.At, 1)
}

// creep judges how far a measure stands from its row's base, or makes it
// the base. One measure that stands far files nothing, two in a row on the
// same side do.
func (m *checkSound) creep(e judgeEnv, ev *Event, row checkSoundRow, of *checkSoundOf) {
	switch {
	case row.Bound == checkPush: // each probe of it reads the relay anew
		return
	case of.Base != nil:
	case row.Bound == checkRelay:
		if !ev.At.Before(of.Moved) { // else the probe began before the move
			base := ev.Value
			of.Base = &base
		}
		return
	default:
		if start := e.clock().Start; start.IsZero() || ev.At.Before(start) {
			return
		}
		if of.First = append(of.First, ev.Value); len(of.First) == checkBaseOf {
			base := checkMedian(of.First)
			of.Base, of.First = &base, nil
		}
		return
	}

	far, before := ev.Value-*of.Base, of.Far
	of.Far = far
	switch {
	case checkGrade("av-creep", math.Abs(far)) == SeverityNone:
		of.Far = 0
	case before == 0 || (before > 0) != (far > 0):
		of.FarAt = ev.At
	default:
		e.file("av-creep", row.Row, of.FarAt, min(math.Abs(before), math.Abs(far)))
	}
}

func (m *checkSound) tables(day int) []Table {
	t := Table{Title: checkTitleSound, Head: []string{
		"Output", "Bound", "Judged", "Excused", "Unpaired", "No sound", "Errors",
		"Median ms", "Least ms", "Greatest ms", "Base ms", "Change ms", "Base dropped",
	}}
	for _, row := range m.rows {
		t.Rows = append(t.Rows, m.line(row, day))
	}
	return []Table{t}
}

// line is a row of the table of a day.
func (m *checkSound) line(row checkSoundRow, day int) []string {
	sum := checkSoundDay{Dropped: map[string]int{}}
	for _, d := range m.s.Days.cells(day, row.Row) {
		sum.Offsets = append(sum.Offsets, d.Offsets...)
		if d.Base != nil {
			sum.Base = d.Base
		}
		sum.Excused += d.Excused
		sum.Unpaired += d.Unpaired
		sum.NoSound += d.NoSound
		sum.Errors += d.Errors
		for why, n := range d.Dropped {
			sum.Dropped[why] += n
		}
	}
	out := []string{
		row.Row, row.Bound, strconv.Itoa(len(sum.Offsets)), strconv.Itoa(sum.Excused),
		strconv.Itoa(sum.Unpaired), strconv.Itoa(sum.NoSound), strconv.Itoa(sum.Errors),
	}
	base, change := checkNone, checkNone
	if sum.Base != nil {
		base = checkNumber(*sum.Base)
	}
	if len(sum.Offsets) == 0 {
		out = append(out, checkNone, checkNone, checkNone)
	} else {
		median := checkMedian(sum.Offsets)
		out = append(out, checkNumber(median), checkNumber(slices.Min(sum.Offsets)), checkNumber(slices.Max(sum.Offsets)))
		if sum.Base != nil {
			change = checkNumber(median - *sum.Base)
		}
	}
	dropped := checkNone
	if row.Bound == checkRelay {
		dropped = checkReasons(sum.Dropped)
	}
	return append(out, base, change, dropped)
}

// checkReasons is a count by reason: "3 (pause 1, window 2)", or "0".
func checkReasons(why map[string]int) string {
	total := 0
	parts := make([]string, 0, len(why))
	for word, n := range why {
		total += n
		parts = append(parts, word+" "+strconv.Itoa(n))
	}
	if total == 0 {
		return "0"
	}
	slices.Sort(parts)
	return strconv.Itoa(total) + " (" + strings.Join(parts, ", ") + ")"
}

// checkRecording judges the recordings: the gaps and the playbacks of each,
// and the size of the one that a player reads beside it.
type checkRecording struct {
	streams []string // whose playbacks a report shows
	s       checkRecordingState
}

type checkRecordingState struct {
	// The size on the disk, as the last heartbeat that read it since the
	// last grading; and the open hour of its player, which measures the
	// rate at which the same media comes.
	Size    float64
	SizeOK  bool
	Playing bool // Bytes was read
	Bytes   uint64
	Rise    float64       // of Bytes in the open hour
	From    time.Duration // the heartbeat time at which that began
	Since   time.Time     // when the dvr-size that holds was first graded

	Gaps []checkGap // of the run and of every recording, some 25 a day, by their first listing
	Days checkDays[checkRecordingDay]
}

// checkGap is a gap of a recording, known by its stream and its start: every
// check lists it again for as long as the recording holds what is around it.
type checkGap struct {
	Stream          string
	Start           float64       // Unix seconds, as listed
	Length, Outside time.Duration // of the longest listing; and its part outside the windows
}

// checkRecordingDay is what the checks of one day gave: the playbacks of a
// recording by their word under checkPlaybacks, and the gaps under
// checkGaps.
type checkRecordingDay struct {
	Count, Across, Excused int   // the playbacks, those across a hole, and those that a window excused
	Gaps                   []int // the gaps first listed in the day, by their index
}

// checkGaps is the cell of the gaps of a day.
const checkGaps = "gaps"

// checkPlaybacks is the cell of a day of a recording's playbacks that gave
// one word.
func checkPlaybacks(stream, got string) string { return stream + "/" + got }

// checkRecorded is the stream of the recording that a check is a gap or a
// playback of. The other checks of its row are answers like any other.
func checkRecorded(ev *Event) (stream string, ok bool) {
	if ev.Expect != "gap" && ev.Expect != "played" && ev.Expect != "unrecorded" {
		return "", false
	}
	for _, r := range checkRecordings {
		if r.Row == ev.Row {
			return r.Stream, true
		}
	}
	return "", false
}

func newCheckRecording(p Plan) *checkRecording {
	m := &checkRecording{}
	for _, r := range checkRecordings {
		if slices.Contains(p.Streams, r.Stream) {
			m.streams = append(m.streams, r.Stream)
		}
	}
	return m
}

func (*checkRecording) name() string { return "check-recording" }

func (m *checkRecording) state() any { return &m.s }

// clockStart begins an hour, and a size that is still too large is graded
// again at its end.
func (m *checkRecording) clockStart(e judgeEnv, _ time.Time) {
	m.s.Rise, m.s.From, m.s.Since = 0, heartbeatTime(e.clock()), time.Time{}
}

func (m *checkRecording) feed(e judgeEnv, r Record) {
	switch {
	case r.Sample != nil:
		m.s.Days.see(e.clock())
		if size, ok := r.Sample.Metrics[checkDVRBytes]; ok && r.Sample.MetricsErr == "" {
			m.s.Size, m.s.SizeOK = size, true
		}
	case r.Progress != nil && r.Progress.Row == checkDVRPlayer:
		m.progress(e, r.Progress)
	case r.Event != nil && r.Event.Kind == "check":
		stream, ok := checkRecorded(r.Event)
		switch {
		case !ok:
		case r.Event.Expect == "gap":
			m.gap(e, r.Event, stream)
		default:
			m.playback(e, r.Event, stream)
		}
	}
}

// progress adds a report of the player to the open hour of heartbeat time,
// and grades the size when that is full. An hour in which nothing played
// has no rate, and says nothing of the size.
func (m *checkRecording) progress(e judgeEnv, p *Progress) {
	now := heartbeatTime(e.clock())
	if !m.s.Playing {
		m.s.Playing, m.s.Bytes, m.s.From = true, p.Bytes, now
		return
	}
	m.s.Rise += Increase([]float64{float64(m.s.Bytes), float64(p.Bytes)})
	m.s.Bytes = p.Bytes
	hour := now - m.s.From
	if hour < time.Hour {
		return
	}
	expected := checkDVRKept.Seconds() * m.s.Rise / hour.Seconds()
	size, ok := m.s.Size, m.s.SizeOK
	m.s.Rise, m.s.From, m.s.SizeOK = 0, now, false
	if !ok || expected == 0 {
		return
	}
	if checkGrade("dvr-size", size/expected) == SeverityNone {
		m.s.Since = time.Time{}
		return
	}
	if m.s.Since.IsZero() {
		m.s.Since = p.At
	}
	e.file("dvr-size", checkDVR, m.s.Since, size/expected)
}

// gap judges a gap when it is first listed, and again when it is listed
// longer: it was still open then. So one that a window excused stays
// excused, however long ago the window was.
func (m *checkRecording) gap(e judgeEnv, ev *Event, stream string) {
	i := slices.IndexFunc(m.s.Gaps, func(g checkGap) bool { return g.Stream == stream && g.Start == ev.Value })
	if i < 0 {
		i = len(m.s.Gaps)
		m.s.Gaps = append(m.s.Gaps, checkGap{Stream: stream, Start: ev.Value})
		day := m.s.Days.cell(e.clock(), checkGaps)
		day.Gaps = append(day.Gaps, i)
	}
	g := &m.s.Gaps[i]
	if ev.Window <= g.Length {
		return
	}
	from := checkUnix(ev.Value)
	to := from.Add(ev.Window)
	g.Length, g.Outside = ev.Window, checkGradeGap(e, ev.Row, stream, from, to)
	// A recorder that stopped before the clock-start and stayed stopped
	// counts from there.
	if start := e.clock().Start; from.Before(start) && start.Before(to) {
		checkGradeGap(e, ev.Row, stream, start, to)
	}
}

// checkGradeGap files a gap by its length, or one that touches a window by the
// part outside them all, when that is longer than GapEdge. It returns that
// part.
func checkGradeGap(e judgeEnv, row, stream string, from, to time.Time) time.Duration {
	outside := e.spanOutside(stream, from, to)
	if outside > GapEdge || !e.spanExcused(stream, from, to) {
		e.file("dvr-gap", row, from, outside.Seconds())
	}
	return outside
}

// playback judges a playback of a recording. Only a window that was open
// while it read excuses one that failed, never one over the span it asked
// for.
func (m *checkRecording) playback(e judgeEnv, ev *Event, stream string) {
	day := m.s.Days.cell(e.clock(), checkPlaybacks(stream, ev.Got))
	day.Count++
	if ev.Value > 0 {
		day.Across++
	}
	if ev.Got == ev.Expect {
		return
	}
	if e.spanExcused(stream, ev.At, ev.At.Add(ev.Window)) {
		day.Excused++
		return
	}
	e.file("edit-outcome", ev.Row, ev.At, 1)
}

func (m *checkRecording) tables(day int) []Table {
	plays := Table{Title: checkTitlePlaybacks, Head: []string{"Recording", "Playback", "Count", "Across a hole", "Excused"}}
	for _, stream := range m.streams {
		for _, got := range []string{"played", "failed", "unrecorded"} {
			var sum checkRecordingDay
			for _, d := range m.s.Days.cells(day, checkPlaybacks(stream, got)) {
				sum.Count += d.Count
				sum.Across += d.Across
				sum.Excused += d.Excused
			}
			plays.Rows = append(plays.Rows, []string{
				stream, got, strconv.Itoa(sum.Count), strconv.Itoa(sum.Across), strconv.Itoa(sum.Excused),
			})
		}
	}
	gaps := Table{Title: checkTitleGaps, Head: []string{"Recording", "Start", "Seconds", "Outside the windows"}}
	for _, d := range m.s.Days.cells(day, checkGaps) {
		for _, i := range d.Gaps {
			g := m.s.Gaps[i]
			gaps.Rows = append(gaps.Rows, []string{
				g.Stream, checkUnix(g.Start).Format(time.DateTime), checkNumber(g.Length.Seconds()), checkNumber(g.Outside.Seconds()),
			})
		}
	}
	return []Table{plays, gaps}
}

// checkHooks judges what the matcher of the webhooks tells.
type checkHooks struct{ s checkHooksState }

type checkHooksState struct {
	Days checkDays[checkHooksDay] // under ""
}

// checkHooksDay is what the matcher told in a day.
type checkHooksDay struct {
	Delivered                float64
	Missing, Excused, Forged int
}

func (*checkHooks) name() string { return "check-hooks" }

func (m *checkHooks) state() any { return &m.s }

func (*checkHooks) clockStart(judgeEnv, time.Time) {}

func (m *checkHooks) feed(e judgeEnv, r Record) {
	if r.Sample != nil {
		m.s.Days.see(e.clock())
	}
	ev := r.Event
	if ev == nil || ev.Kind != "webhook" {
		return
	}
	day := m.s.Days.cell(e.clock(), "")
	switch ev.Got {
	case "delivered":
		day.Delivered += ev.Value
	case "missing":
		// The event's own time is what a window excuses, not that of the
		// record, which comes 120 s later.
		if at := checkUnix(ev.Value); e.excused("webhook-missing", "", at) {
			day.Excused++
		} else {
			day.Missing++
			e.file("webhook-missing", ev.Row, at, 1)
		}
	case "bad-signature":
		day.Forged++
		e.file("webhook-signature", ev.Row, ev.At, 1)
	}
}

func (m *checkHooks) tables(day int) []Table {
	var sum checkHooksDay
	for _, d := range m.s.Days.cells(day, "") {
		sum.Delivered += d.Delivered
		sum.Missing += d.Missing
		sum.Excused += d.Excused
		sum.Forged += d.Forged
	}
	return []Table{{
		Title: checkTitleHooks,
		Head:  []string{"Delivered", "Missing", "Missing, excused", "Bad signature"},
		Rows:  [][]string{{checkNumber(sum.Delivered), strconv.Itoa(sum.Missing), strconv.Itoa(sum.Excused), strconv.Itoa(sum.Forged)}},
	}}
}
