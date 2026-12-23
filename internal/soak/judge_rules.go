package soak

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// ruleMachines are the machines of Task 11r: the rules over samples, players,
// capture windows, scans and the console tab.
func ruleMachines(p Plan) []machine {
	return []machine{
		&ruleReadings{}, &ruleCounters{}, &ruleLog{}, &ruleSparse{}, &ruleVitals{}, newRuleSessions(p),
		newRuleDelivery(p), &ruleWindows{}, &ruleScans{}, &ruleSilence{}, &ruleConsole{}, &ruleWaits{},
	}
}

// The titles of this lane's tables.
const (
	ruleTitleTranscoders = "Transcoder counters"
	ruleTitleRenditions  = "Renditions"
	ruleTitlePlayers     = "Player losses and reconnects"
	ruleTitleResyncs     = "Output resyncs"
	ruleTitleGaps        = "Rung gaps and input loss"
	ruleTitleConform     = "Conform windows"
	ruleTitleDVR         = "DVR windows"
	ruleTitleSessions    = "Sessions and metrics"
	ruleTitleScans       = "Secret scans"
	ruleTitleBudgets     = "Disk, NVENC and ossoak"
	ruleTitleHolds       = "Holds"
)

const (
	ruleMiB = 1 << 20
	// ruleNVENC is how many encoder sessions the soak holds.
	ruleNVENC = 2
	// ruleExtraFor is how long children-extra lasts before it is filed.
	ruleExtraFor = 2 * time.Minute
	// ruleSlack is how far a rendition may be from the source's speed, and
	// from its own frame rate, as a part of it.
	ruleSlack = 0.1
	// ruleDVRStream is the stream with a recording, which the row dvr reads.
	ruleDVRStream = "s-fo"
)

// ruleGrade is the severity that the table gives a value.
func ruleGrade(bound string, v float64) Severity {
	b, _ := BoundByID(bound)
	return b.Grade(v)
}

// ruleStatusRead reports whether s holds the server's status. A sample that
// the guard refused is written without it, and with no APIErr.
func ruleStatusRead(s *Sample) bool { return s.APIErr == "" && s.Streams != nil }

// ruleMetricsRead is the same for /metrics.
func ruleMetricsRead(s *Sample) bool { return s.MetricsErr == "" && len(s.Metrics) > 0 }

// ruleProcRead is the same for the server's process.
func ruleProcRead(s *Sample) bool { return s.ProcErr == "" && s.Server.PID > 0 }

// ruleStreamOf is the stream whose planned windows excuse a row: a player's,
// the stream that pushes for out-push, and the recording's for dvr.
func ruleStreamOf(row string) string {
	if row == "dvr" {
		return ruleDVRStream
	}
	for _, p := range playerTable {
		if p.Row == row && p.Stream == pushStream {
			return p.streams()[0]
		}
		if p.Row == row {
			return p.Stream
		}
	}
	return row
}

// ruleLabels splits a key of Sample.Metrics into its family and its labels.
func ruleLabels(key string) (family string, labels map[string]string) {
	family, rest, ok := strings.Cut(key, "{")
	if !ok {
		return family, nil
	}
	labels = map[string]string{}
	for _, kv := range strings.Split(strings.TrimSuffix(rest, "}"), ",") {
		k, v, _ := strings.Cut(kv, "=")
		labels[k] = v
	}
	return family, labels
}

// ruleSince is when a condition that holds at a time began: at that time when
// it did not hold before.
func ruleSince(since *time.Time, at time.Time) time.Time {
	if since.IsZero() {
		*since = at
	}
	return *since
}

// ruleSet sets a key of a map of a machine's state, which is nil in a fresh
// machine.
func ruleSet[V any](m *map[string]V, key string, v V) {
	if *m == nil {
		*m = map[string]V{}
	}
	(*m)[key] = v
}

// ruleCell is the value of a key of a machine's state, made when it is not
// there.
func ruleCell[V any](m *map[string]*V, key string) *V {
	if (*m)[key] == nil {
		ruleSet(m, key, new(V))
	}
	return (*m)[key]
}

// ruleDays holds what a report shows by day, each cell under a key.
type ruleDays[V any] struct {
	Of   map[int]map[string]*V
	Last int // the last day of a report, which a short day after it is part of
}

// see keeps Last, from every heartbeat.
func (d *ruleDays[V]) see(c Clock) { _, d.Last = countedBlocks(c) }

// cell is today's cell of a key.
func (d *ruleDays[V]) cell(c Clock, key string) *V {
	_, today := countedBlock(c)
	if d.Of == nil {
		d.Of = map[int]map[string]*V{}
	}
	cells := d.Of[today]
	out := ruleCell(&cells, key)
	d.Of[today] = cells
	return out
}

// day is the cells of a day of the report by their key, the oldest first.
func (d *ruleDays[V]) day(day int) map[string][]*V {
	out := map[string][]*V{}
	for _, i := range slices.Sorted(maps.Keys(d.Of)) {
		if i == day && day <= d.Last || i > day && day == d.Last {
			for key, v := range d.Of[i] {
				out[key] = append(out[key], v)
			}
		}
	}
	return out
}

// ruleSum adds up one field of the cells of a key.
func ruleSum[V any](cells []*V, field func(*V) float64) float64 {
	sum := 0.0
	for _, c := range cells {
		sum += field(c)
	}
	return sum
}

// ruleNumber is a number of a table, with two decimals at most.
func ruleNumber(v float64) string {
	return strconv.FormatFloat(math.Round(v*100)/100, 'f', -1, 64)
}

// ruleBeat is the heartbeat time of the last heartbeat.
type ruleBeat struct {
	Seen bool
	Beat time.Duration
}

// step is the heartbeat time that the heartbeat just fed stands for: the time
// since the one before, and SampleEvery for the first.
func (b *ruleBeat) step(c Clock) time.Duration {
	d, now := SampleEvery, heartbeatTime(c)
	if b.Seen {
		d = max(now-b.Beat, 0)
	}
	b.Seen, b.Beat = true, now
	return d
}

// clockStart: the heartbeat time starts again at 0.
func (b *ruleBeat) clockStart() { b.Beat = 0 }

// ruleHold is a condition that holds from heartbeat to heartbeat: since when,
// and for how much heartbeat time it was judged.
type ruleHold struct {
	Since time.Time
	Held  time.Duration
}

// ruleHolds are the conditions of a machine that hold now, by their key.
type ruleHolds map[string]ruleHold

// judge reads one condition at a heartbeat that stands for d. One that does
// not hold is dropped. One that holds in an excused time neither counts nor
// ends: ok is false, as for one that does not hold. A heartbeat that could
// not read the condition does not call judge, and so does the same.
func (h *ruleHolds) judge(key string, at time.Time, d time.Duration, holds bool, excused func() bool) (hold ruleHold, ok bool) {
	if !holds {
		delete(*h, key)
		return ruleHold{}, false
	}
	if excused() {
		return ruleHold{}, false
	}
	hold, ok = (*h)[key]
	if !ok {
		hold.Since = at
	}
	hold.Held += d
	if *h == nil {
		*h = ruleHolds{}
	}
	(*h)[key] = hold
	return hold, true
}

// clockStart: what still holds starts again at the mark.
func (h ruleHolds) clockStart(at time.Time) {
	for key := range h {
		h[key] = ruleHold{Since: at}
	}
}

// ruleRises are the rises of one key in the last 24 hours of heartbeat time,
// and when each was.
type ruleRises struct {
	Count dayCount
	At    []time.Time // of Count.Last
}

// add counts a rise. It returns the sum of the last 24 hours and the time of
// the first rise in it, which is where its finding starts.
func (r *ruleRises) add(beat time.Duration, at time.Time, n float64) (start time.Time, sum float64) {
	sum = r.Count.add(beat, n, false)
	r.At = append(r.At, at)
	r.At = r.At[len(r.At)-len(r.Count.Last):]
	return r.At[0], sum
}

// ruleTally is a count of a report, with what the windows excused apart.
type ruleTally struct{ Counted, Excused float64 }

func ruleCounted(t *ruleTally) float64 { return t.Counted }

func ruleExcused(t *ruleTally) float64 { return t.Excused }

func (t *ruleTally) add(n float64, excused bool) {
	if excused {
		t.Excused += n
	} else {
		t.Counted += n
	}
}

// ruleName adds a word to the text of a finding, if there is one: conditions
// of one bound and row that began in the same hour share a finding, and it
// names them all.
func ruleName(f *Finding, word string) {
	if f == nil || word == "" {
		return
	}
	words := strings.Fields(f.Text)
	if at, ok := slices.BinarySearch(words, word); !ok {
		f.Text = strings.Join(slices.Insert(words, at, word), " ")
	}
}

// ruleReadings judges the absolute bounds, by heartbeat, and keeps the
// budgets of the disk, the card and the tool, and the renditions' speeds.
type ruleReadings struct{ s ruleReadingsState }

type ruleReadingsState struct {
	Since   map[string]time.Time // of each bound that is exceeded now
	Budgets ruleDays[ruleBudget]
	Speeds  ruleDays[ruleSpeed] // by stream/rendition
}

type ruleBudget struct {
	First, Last uint64 // DiskFree
	NVENC       int    // the most sessions
	NVENCRead   bool
	Tool        uint64 // the greatest RSS
}

type ruleSpeed struct {
	Lowest float64
	Read   bool
}

func (*ruleReadings) name() string { return "rule-readings" }

func (m *ruleReadings) state() any { return &m.s }

func (m *ruleReadings) clockStart(_ judgeEnv, at time.Time) {
	for bound := range m.s.Since {
		m.s.Since[bound] = at
	}
}

func (m *ruleReadings) feed(e judgeEnv, r Record) {
	s := r.Sample
	if s == nil {
		return
	}
	if ruleProcRead(s) {
		m.judge(e, "rss", "process", s.At, float64(s.Server.Mem())/ruleMiB)
	}
	if fds, ok := s.Metrics["process_open_fds"]; ok && ruleMetricsRead(s) {
		m.judge(e, "fds", "process", s.At, fds)
	}
	if s.DiskFree > 0 {
		m.judge(e, "disk-free", "disk", s.At, float64(s.DiskFree)/1e9)
	}
	if s.Tool.RSS > 0 {
		m.judge(e, "tool-rss", "tool", s.At, float64(s.Tool.RSS)/ruleMiB)
	}
	if e.plan().NVENC && s.NVENC >= 0 {
		m.judge(e, "nvenc-sessions", "gpu", s.At, float64(s.NVENC-ruleNVENC))
	}
	m.keep(e.clock(), s)
}

// judge files a value that was read, from the first heartbeat that exceeded
// the bound on.
func (m *ruleReadings) judge(e judgeEnv, bound, row string, at time.Time, v float64) {
	if ruleGrade(bound, v) == SeverityNone {
		delete(m.s.Since, bound)
		return
	}
	if _, ok := m.s.Since[bound]; !ok {
		ruleSet(&m.s.Since, bound, at)
	}
	e.file(bound, row, m.s.Since[bound], v)
}

// keep is what the report shows of a heartbeat.
func (m *ruleReadings) keep(c Clock, s *Sample) {
	m.s.Budgets.see(c)
	m.s.Speeds.see(c)
	b := m.s.Budgets.cell(c, "")
	if s.DiskFree > 0 {
		b.First, b.Last = cmp.Or(b.First, s.DiskFree), s.DiskFree
	}
	b.NVENC, b.NVENCRead = max(b.NVENC, s.NVENC), b.NVENCRead || s.NVENC >= 0
	b.Tool = max(b.Tool, s.Tool.RSS)
	for _, st := range s.Streams {
		for _, r := range st.Rungs {
			if r.Speed < 0 {
				continue
			}
			speed := m.s.Speeds.cell(c, st.Name+"/"+r.Label)
			if !speed.Read || r.Speed < speed.Lowest {
				speed.Lowest, speed.Read = r.Speed, true
			}
		}
	}
}

func (m *ruleReadings) tables(day int) []Table {
	budgets := Table{Title: ruleTitleBudgets, Head: []string{"Disk free at the end, GB", "Change, GB", "NVENC sessions, most", "ossoak RSS, most, MiB"}}
	for _, cells := range m.s.Budgets.day(day) {
		var sum ruleBudget
		for _, b := range cells {
			sum.First, sum.Last = cmp.Or(sum.First, b.First), cmp.Or(b.Last, sum.Last)
			sum.NVENC, sum.NVENCRead = max(sum.NVENC, b.NVENC), sum.NVENCRead || b.NVENCRead
			sum.Tool = max(sum.Tool, b.Tool)
		}
		row := []string{"-", "-", "-", "-"}
		if sum.Last > 0 {
			row[0], row[1] = ruleNumber(float64(sum.Last)/1e9), ruleNumber((float64(sum.Last)-float64(sum.First))/1e9)
		}
		if sum.NVENCRead {
			row[2] = strconv.Itoa(sum.NVENC)
		}
		if sum.Tool > 0 {
			row[3] = ruleNumber(float64(sum.Tool) / ruleMiB)
		}
		budgets.Rows = append(budgets.Rows, row)
	}
	speeds := Table{Title: ruleTitleRenditions, Head: []string{"Rendition", "Lowest speed"}}
	of := m.s.Speeds.day(day)
	for _, key := range slices.Sorted(maps.Keys(of)) {
		lowest := of[key][0].Lowest
		for _, s := range of[key] {
			lowest = min(lowest, s.Lowest)
		}
		speeds.Rows = append(speeds.Rows, []string{key, ruleNumber(lowest)})
	}
	return []Table{budgets, speeds}
}

// ruleCounter is how one counter of /metrics is judged.
type ruleCounter struct {
	family string
	label  string // its rises are summed by this label; "": all together
	bound  string // "": for the report only
	row    string // of its findings; "": the label's value
	daily  bool   // graded by the sum of the last 24 h, else each rise alone
	// excuse is the bound whose windows excuse a rise; "": none do. They are
	// the windows of the stream that the label names, or with any those of
	// any stream.
	excuse string
	any    bool
}

// ruleCounterTable is every counter that this lane reads. A rise that a
// window may excuse is excused when one is open at the heartbeat that shows
// it or at the one before, since it fell between the two; webhook-dropped
// alone goes by the heartbeat's own time, its window being longer.
var ruleCounterTable = []ruleCounter{
	{family: "openstreamer_events_dropped_total", bound: "events-dropped", row: "event-feed"},
	{family: "openstreamer_event_feed_overflows_total", bound: "feed-overflow", row: "event-feed"},
	{family: "openstreamer_dvr_dropped_segments_total", bound: "dvr-dropped", row: "dvr"},
	{family: "openstreamer_webhook_dropped_total", label: "target", bound: "webhook-dropped", excuse: "webhook-dropped", any: true},
	{family: ruleFallbacks, label: "stream", bound: "encoder-fallback"},
	{family: ruleRefusals, label: "stream", bound: "encoder-fallback"},
	{family: ruleCapped, label: "stream", bound: "encoder-fallback"},
	{family: "openstreamer_packager_errors_total", label: "stream", bound: "packager-errors", daily: true, excuse: "packager-errors"},
	{family: "openstreamer_stream_drift_breaks_total", label: "stream", bound: "drift-breaks", daily: true, excuse: "drift-breaks"},
	{family: ruleRungGaps, label: "stream", bound: "rung-gaps", daily: true, excuse: "rung-gaps"},
	{family: ruleResyncs, label: "output", bound: "output-resyncs", daily: true, excuse: "output-resyncs", any: true},
	{family: ruleExits, label: "stream", excuse: "transcoder-exit"},
	{family: ruleInputLost, label: "stream", excuse: "stream-down"},
}

// The counters that the report shows.
const (
	ruleExits     = "openstreamer_transcoder_exits_total"
	ruleFallbacks = "openstreamer_transcoder_encoder_fallbacks_total"
	ruleRefusals  = "openstreamer_transcoder_encoder_refusals_total"
	ruleCapped    = "openstreamer_transcoder_bframes_capped_total"
	ruleRungGaps  = "openstreamer_packager_rung_gaps_total"
	ruleResyncs   = "openstreamer_output_resyncs_total"
	ruleInputLost = "openstreamer_stream_input_packets_lost_total"
)

// ruleHookRows are the rows of the webhook targets.
var ruleHookRows = map[string]string{"hooks": "webhook-http", "hookfile": "webhook-file"}

// ruleCounters judges the counters of /metrics by their rise from one
// heartbeat that read them to the next. The run's first one is the baseline.
type ruleCounters struct{ s ruleCountersState }

type ruleCountersState struct {
	Seen    bool
	At      time.Time          // of the last heartbeat that read /metrics
	Process string             // the server's process at it; "": unread
	Last    map[string]float64 // its counters, by SeriesKey
	Rises   map[string]*ruleRises
	Days    ruleDays[ruleTally] // by family and label
}

func (*ruleCounters) name() string { return "rule-counters" }

func (m *ruleCounters) state() any { return &m.s }

// clockStart starts the counts of 24 h again. The counters' values stay: a
// rise is one between two heartbeats, also across the mark.
func (m *ruleCounters) clockStart(judgeEnv, time.Time) { m.s.Rises = nil }

func (m *ruleCounters) feed(e judgeEnv, r Record) {
	s := r.Sample
	if s == nil {
		return
	}
	m.s.Days.see(e.clock())
	if !ruleMetricsRead(s) {
		return
	}
	process := ""
	if ruleProcRead(s) {
		process = fmt.Sprintf("%s/%g", s.Boot, s.Server.Start)
	}
	last := m.s.Last
	if process != "" && m.s.Process != "" && process != m.s.Process {
		last = nil // another process counts from 0
	}
	now := map[string]float64{}
	rises := map[string]map[string]float64{} // by family, then by label
	for _, key := range slices.Sorted(maps.Keys(s.Metrics)) {
		family, labels := ruleLabels(key)
		i := slices.IndexFunc(ruleCounterTable, func(c ruleCounter) bool { return c.family == family })
		if i < 0 {
			continue
		}
		v := s.Metrics[key]
		now[key] = v
		rise := 0.0
		if m.s.Seen {
			rise = Increase([]float64{last[key], v}) // a series that was not there counts from 0
		}
		if rises[family] == nil {
			rises[family] = map[string]float64{}
		}
		rises[family][labels[ruleCounterTable[i].label]] += rise
	}
	for _, c := range ruleCounterTable {
		for _, label := range slices.Sorted(maps.Keys(rises[c.family])) {
			m.rose(e, c, label, s.At, rises[c.family][label])
		}
	}
	m.s.Seen, m.s.At, m.s.Process, m.s.Last = true, s.At, process, now
}

// rose judges what one counter rose by at a heartbeat, 0 included.
func (m *ruleCounters) rose(e judgeEnv, c ruleCounter, label string, at time.Time, n float64) {
	excused := n > 0 && m.excused(e, c, label, at)
	m.s.Days.cell(e.clock(), c.family+"/"+label).add(n, excused)
	if n == 0 || excused || c.bound == "" {
		return
	}
	row := cmp.Or(c.row, ruleHookRows[label], label)
	if !c.daily {
		e.file(c.bound, row, at, n)
		return
	}
	start, sum := ruleCell(&m.s.Rises, c.family+"/"+label).add(heartbeatTime(e.clock()), at, n)
	e.file(c.bound, row, start, sum)
}

func (m *ruleCounters) excused(e judgeEnv, c ruleCounter, label string, at time.Time) bool {
	if c.excuse == "" {
		return false
	}
	stream := label
	if c.any {
		stream = ""
	}
	return e.excused(c.excuse, stream, at) || c.bound != "webhook-dropped" && e.excused(c.excuse, stream, m.s.At)
}

func (m *ruleCounters) tables(day int) []Table {
	cells := m.s.Days.day(day)
	return []Table{
		ruleTallies(cells, ruleTitleTranscoders, "Stream", ruleColumn{ruleExits, "Exits", true},
			ruleColumn{ruleFallbacks, "Fallbacks", false}, ruleColumn{ruleRefusals, "Refusals", false}, ruleColumn{ruleCapped, "Capped B-frames", false}),
		ruleTallies(cells, ruleTitleResyncs, "Output", ruleColumn{ruleResyncs, "Resyncs", true}),
		ruleTallies(cells, ruleTitleGaps, "Stream", ruleColumn{ruleRungGaps, "Rung gaps", true}, ruleColumn{ruleInputLost, "Input packets lost", true}),
	}
}

// ruleColumn is a counted thing of a table, and whether its excused count has
// a column too.
type ruleColumn struct {
	key, head string
	excused   bool
}

// ruleTallies is a table of tallies whose keys are column/row: a row for each
// that was read on the day, and "-" where a column has none.
func ruleTallies(cells map[string][]*ruleTally, title, first string, columns ...ruleColumn) Table {
	t := Table{Title: title, Head: []string{first}}
	rows := map[string]bool{}
	for _, c := range columns {
		t.Head = append(t.Head, c.head)
		if c.excused {
			t.Head = append(t.Head, c.head+", excused")
		}
		for key := range cells {
			if row, ok := strings.CutPrefix(key, c.key+"/"); ok {
				rows[row] = true
			}
		}
	}
	for _, row := range slices.Sorted(maps.Keys(rows)) {
		line := []string{row}
		for _, c := range columns {
			counted, excused := "-", "-"
			if of := cells[c.key+"/"+row]; of != nil {
				counted, excused = ruleNumber(ruleSum(of, ruleCounted)), ruleNumber(ruleSum(of, ruleExcused))
			}
			line = append(line, counted)
			if c.excused {
				line = append(line, excused)
			}
		}
		t.Rows = append(t.Rows, line)
	}
	return t
}

// ruleLog judges the size of the unit's journal by the counted day, and each
// amount of messages that journald suppressed. The size is the row process's,
// whose log it is, and what the heartbeat's read did not get the heartbeat's:
// the two are findings of their own.
type ruleLog struct{ s ruleLogState }

type ruleLogState struct {
	Day   int
	Bytes float64
	Since time.Time // when the day's bytes were first graded
}

func (*ruleLog) name() string { return "rule-log" }

func (m *ruleLog) state() any { return &m.s }

func (m *ruleLog) clockStart(judgeEnv, time.Time) { m.s = ruleLogState{} }

func (m *ruleLog) feed(e judgeEnv, r Record) {
	s := r.Sample
	if s == nil {
		return
	}
	if _, day := countedBlock(e.clock()); day != m.s.Day {
		m.s = ruleLogState{Day: day}
	}
	m.s.Bytes += float64(s.LogBytes)
	if mb := m.s.Bytes / 1e6; ruleGrade("log-volume", mb) != SeverityNone {
		e.file("log-volume", "process", ruleSince(&m.s.Since, s.At), mb)
	}
	if s.LogSuppressed > 0 {
		e.fileAs("log-volume", "heartbeat", s.At, float64(s.LogSuppressed), S2)
	}
}

func (*ruleLog) tables(int) []Table { return nil }

// ruleSparse judges how many heartbeats a whole counted hour has.
type ruleSparse struct{ s ruleSparseState }

type ruleSparseState struct {
	Hour    int
	Since   time.Time // the hour's first heartbeat; zero: none yet
	Beats   int       // the hour's heartbeats in counted time
	Waiting int       // those since the clock last moved, of which it is not known yet
	Counted time.Duration
	Starved time.Duration
}

func (*ruleSparse) name() string { return "rule-sparse" }

func (m *ruleSparse) state() any { return &m.s }

func (m *ruleSparse) clockStart(judgeEnv, time.Time) { m.s = ruleSparseState{} }

func (m *ruleSparse) feed(e judgeEnv, r Record) {
	if r.Sample == nil {
		return
	}
	c := e.clock()
	if hour, _ := countedBlock(c); hour > m.s.Hour {
		if !m.s.Since.IsZero() {
			e.file("heartbeat-sparse", "heartbeat", m.s.Since, float64(m.s.Beats))
		}
		m.s.Hour, m.s.Since, m.s.Beats = hour, time.Time{}, 0
	}
	ruleSince(&m.s.Since, r.Sample.At)
	m.s.Waiting++
	switch {
	case c.Counted > m.s.Counted:
		m.s.Beats += m.s.Waiting
		m.s.Waiting = 0
	case c.Starved > m.s.Starved: // a starved minute is no part of the hour
		m.s.Waiting = 0
	}
	m.s.Counted, m.s.Starved = c.Counted, c.Starved
}

func (*ruleSparse) tables(int) []Table { return nil }

// ruleVitals judges what a heartbeat could not read, and the transcoder
// children that no stream has.
type ruleVitals struct{ s ruleVitalsState }

type ruleVitalsState struct {
	Beat  ruleBeat
	Holds ruleHolds // "blind" and "extra"
	Extra int       // the largest excess of children since "extra" holds
}

func (*ruleVitals) name() string { return "rule-vitals" }

func (m *ruleVitals) state() any { return &m.s }

func (m *ruleVitals) clockStart(_ judgeEnv, at time.Time) {
	m.s.Beat.clockStart()
	m.s.Holds.clockStart(at)
	m.s.Extra = 0
}

func (m *ruleVitals) feed(e judgeEnv, r Record) {
	s := r.Sample
	if s == nil {
		return
	}
	d := m.s.Beat.step(e.clock())
	m.blind(e, s, d)
	if ruleStatusRead(s) && ruleProcRead(s) {
		m.extra(e, s, d)
	}
}

// blind judges sample-blind. The children are looked for only when the server
// answers: their names come from its status.
func (m *ruleVitals) blind(e judgeEnv, s *Sample, d time.Duration) {
	holds := s.ProcErr != "" || s.JournalErr != "" || s.Server.PID == 0
	excused := func() bool { return e.excused("sample-blind", "", s.At) }
	if !holds {
		if !s.Healthz || !ruleMetricsRead(s) || !ruleStatusRead(s) {
			return
		}
		if childless := ruleChildless(s); len(childless) > 0 {
			holds = true
			excused = func() bool {
				return !slices.ContainsFunc(childless, func(stream string) bool { return !e.excused("sample-blind", stream, s.At) })
			}
		}
	}
	if hold, ok := m.s.Holds.judge("blind", s.At, d, holds, excused); ok {
		e.file("sample-blind", "heartbeat", hold.Since, hold.Held.Minutes())
	}
}

// ruleChildless are the running ladders with no child in the sample.
func ruleChildless(s *Sample) []string {
	var out []string
	for _, st := range s.Streams {
		if st.State == "running" && slices.Contains([]string{"abr-sw", "abr-nv", "abr-churn"}, st.Name) &&
			!slices.ContainsFunc(s.Children, func(c Proc) bool { return c.Name == st.Name }) {
			out = append(out, st.Name)
		}
	}
	return out
}

// extra judges children-extra: an excess that lasted is graded by its largest
// value.
func (m *ruleVitals) extra(e judgeEnv, s *Sample, d time.Duration) {
	excess := len(s.Children)
	for _, st := range s.Streams {
		if st.Transcoder {
			excess--
		}
	}
	hold, ok := m.s.Holds.judge("extra", s.At, d, excess > 0, func() bool { return e.excused("children-extra", "", s.At) })
	switch {
	case excess <= 0:
		m.s.Extra = 0
	case ok:
		m.s.Extra = max(m.s.Extra, excess)
		if hold.Held > ruleExtraFor {
			e.file("children-extra", "children", hold.Since, float64(m.s.Extra))
		}
	}
}

func (*ruleVitals) tables(int) []Table { return nil }

// ruleSessions judges the sessions route against the players and against
// /metrics, and the status against /metrics and against the load.
type ruleSessions struct {
	players []PlayerSpec // those with a session on this server
	s       ruleSessionsState
}

type ruleSessionsState struct {
	Beat      ruleBeat
	Connected map[string]bool // by player row, as of its last report
	Players   ruleHolds       // by player row
	Outputs   ruleHolds       // by stream/output
	Streams   ruleHolds       // by stream
	Days      ruleDays[ruleCheck]
}

// ruleCheck is how many heartbeats judged something, and how many found it
// wrong outside every window.
type ruleCheck struct{ Judged, Failed int }

func newRuleSessions(p Plan) *ruleSessions {
	m := &ruleSessions{}
	for _, pl := range Players(p) {
		if pl.SessionOutput() != "" {
			m.players = append(m.players, pl)
		}
	}
	return m
}

func (*ruleSessions) name() string { return "rule-sessions" }

func (m *ruleSessions) state() any { return &m.s }

func (m *ruleSessions) clockStart(_ judgeEnv, at time.Time) {
	m.s.Beat.clockStart()
	m.s.Players.clockStart(at)
	m.s.Outputs.clockStart(at)
	m.s.Streams.clockStart(at)
}

func (m *ruleSessions) feed(e judgeEnv, r Record) {
	if r.Progress != nil {
		ruleSet(&m.s.Connected, r.Progress.Row, r.Progress.Connected)
	}
	s := r.Sample
	if s == nil {
		return
	}
	m.s.Days.see(e.clock())
	d := m.s.Beat.step(e.clock())
	if s.Sessions == nil || !ruleMetricsRead(s) {
		return
	}
	for _, p := range m.players {
		missing := m.s.Connected[p.Row] && s.Sessions[p.Stream+"/"+p.SessionOutput()] == 0
		m.judge(e, &m.s.Players, ruleSubject{"session-mismatch", p.Row, p.Row, p.Stream, ""}, s.At, d, missing)
	}
	m.outputs(e, s, d)
	if ruleStatusRead(s) {
		m.streams(e, s, d)
	}
}

// ruleSubject is one thing that ruleSessions judges.
type ruleSubject struct {
	bound, row string
	key        string // of its hold, and of its line in the report
	stream     string
	text       string // of its finding
}

func (m *ruleSessions) judge(e judgeEnv, holds *ruleHolds, sub ruleSubject, at time.Time, d time.Duration, wrong bool) {
	hold, ok := holds.judge(sub.key, at, d, wrong, func() bool { return e.excused(sub.bound, sub.stream, at) })
	if wrong && !ok {
		return // excused
	}
	check := m.s.Days.cell(e.clock(), sub.key)
	check.Judged++
	if !ok {
		return
	}
	check.Failed++
	ruleName(e.file(sub.bound, sub.row, hold.Since, hold.Held.Minutes()), sub.text)
}

// outputs compares the play sessions that the route lists with those that the
// metric counts, by stream and output.
func (m *ruleSessions) outputs(e judgeEnv, s *Sample, d time.Duration) {
	metric := map[string]float64{}
	keys := map[string]bool{}
	for key := range s.Sessions {
		keys[key] = true
	}
	for key, v := range s.Metrics {
		if family, labels := ruleLabels(key); family == "openstreamer_stream_sessions" {
			of := labels["stream"] + "/" + labels["output"]
			metric[of], keys[of] = v, true
		}
	}
	for key := range m.s.Outputs {
		keys[key] = true // gone from both: 0 is 0
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		stream, _, _ := strings.Cut(key, "/")
		m.judge(e, &m.s.Outputs, ruleSubject{"metric-mismatch", stream, key, stream, "sessions"}, s.At, d, float64(s.Sessions[key]) != metric[key])
	}
}

// streams compares the status of each stream with its metrics and with the
// load. A stream that is gone is not wrong any more.
func (m *ruleSessions) streams(e judgeEnv, s *Sample, d time.Duration) {
	listed := streamNames(*s)
	maps.DeleteFunc(m.s.Streams, func(name string, _ ruleHold) bool { return !listed[name] })
	for _, st := range s.Streams {
		m.judge(e, &m.s.Streams, ruleSubject{"metric-mismatch", st.Name, st.Name, st.Name, "status"}, s.At, d, ruleStreamWrong(s, st))
	}
}

// ruleStreamWrong reports whether the status of a stream disagrees with
// openstreamer_stream_up or openstreamer_stream_active_input, or its live
// statistics with the load. A statistic of -1 is not known, and not judged.
func ruleStreamWrong(s *Sample, st StreamState) bool {
	labels := map[string]string{"stream": st.Name}
	active, ok := s.Metrics[SeriesKey("openstreamer_stream_active_input", labels)]
	if !ok {
		active = -1
	}
	running := st.State == "running"
	if (s.Metrics[SeriesKey("openstreamer_stream_up", labels)] == 1) != running || active != float64(st.Active) || st.Pinned != -1 {
		return true
	}
	if !running {
		return false
	}
	return st.InputKbps == 0 || slices.ContainsFunc(st.Rungs, func(r Rung) bool {
		fps := RungFPS(st.Name, r.Label)
		return r.Speed >= 0 && (r.Speed < 1-ruleSlack || r.Speed > 1+ruleSlack) || r.FPS >= 0 && math.Abs(r.FPS-fps) > ruleSlack*fps
	})
}

// tables has a line for each player, and one for each output and stream that
// was wrong.
func (m *ruleSessions) tables(day int) []Table {
	t := Table{Title: ruleTitleSessions, Head: []string{"Player, output or stream", "Heartbeats", "Wrong"}}
	cells := m.s.Days.day(day)
	for _, key := range slices.Sorted(maps.Keys(cells)) {
		judged := ruleSum(cells[key], func(c *ruleCheck) float64 { return float64(c.Judged) })
		failed := ruleSum(cells[key], func(c *ruleCheck) float64 { return float64(c.Failed) })
		if failed > 0 || slices.ContainsFunc(m.players, func(p PlayerSpec) bool { return p.Row == key }) {
			t.Rows = append(t.Rows, []string{key, ruleNumber(judged), ruleNumber(failed)})
		}
	}
	return []Table{t}
}

// ruleDelivery judges the counters of the long-lived players, which are their
// process's: they start at 0 with every start of ossoak.
type ruleDelivery struct {
	streams map[string]string // by player row, the stream whose windows excuse it
	s       ruleDeliveryState
}

type ruleDeliveryState struct {
	Players map[string]*rulePlayer
	Rises   map[string]*ruleRises // by bound and row
	Days    ruleDays[ruleTally]   // the same
}

// rulePlayer is the last report of a player.
type rulePlayer struct {
	At                      time.Time
	Jumps, Lost, Reconnects uint64
}

func newRuleDelivery(p Plan) *ruleDelivery {
	m := &ruleDelivery{streams: map[string]string{}}
	for _, pl := range Players(p) {
		m.streams[pl.Row] = ruleStreamOf(pl.Row)
	}
	return m
}

func (*ruleDelivery) name() string { return "rule-delivery" }

func (m *ruleDelivery) state() any { return &m.s }

func (m *ruleDelivery) clockStart(judgeEnv, time.Time) { m.s.Rises = nil }

func (m *ruleDelivery) feed(e judgeEnv, r Record) {
	switch {
	case r.Sample != nil:
		m.s.Days.see(e.clock())
	case r.Mark != nil && r.Mark.Kind == "resume":
		for _, p := range m.s.Players {
			*p = rulePlayer{At: p.At}
		}
	case r.Progress != nil && m.streams[r.Progress.Row] != "":
		m.progress(e, r.Progress)
	}
}

func (m *ruleDelivery) progress(e judgeEnv, p *Progress) {
	last := ruleCell(&m.s.Players, p.Row)
	if n := ruleRose(last.Jumps, p.Jumps); n > 0 {
		e.file("pts-jump", p.Row, p.At, n)
	}
	m.rose(e, "player-lost", p, last.At, ruleRose(last.Lost, p.Lost))
	m.rose(e, "player-reconnects", p, last.At, ruleRose(last.Reconnects, p.Reconnects))
	*last = rulePlayer{At: p.At, Jumps: p.Jumps, Lost: p.Lost, Reconnects: p.Reconnects}
}

// ruleRose is the rise of a counter of a player, which counts from 0 after a
// drop.
func ruleRose(last, now uint64) float64 { return Increase([]float64{float64(last), float64(now)}) }

// rose judges what a counter rose by between two reports, 0 included.
func (m *ruleDelivery) rose(e judgeEnv, bound string, p *Progress, before time.Time, n float64) {
	stream := m.streams[p.Row]
	excused := n > 0 && (e.excused(bound, stream, p.At) || e.excused(bound, stream, before))
	m.s.Days.cell(e.clock(), bound+"/"+p.Row).add(n, excused)
	if n == 0 || excused {
		return
	}
	start, sum := ruleCell(&m.s.Rises, bound+"/"+p.Row).add(heartbeatTime(e.clock()), p.At, n)
	e.file(bound, p.Row, start, sum)
}

func (m *ruleDelivery) tables(day int) []Table {
	return []Table{ruleTallies(m.s.Days.day(day), ruleTitlePlayers, "Row",
		ruleColumn{"player-lost", "Lost", true}, ruleColumn{"player-reconnects", "Reconnects", true})}
}

// ruleWindows judges the capture windows, the hourly read of the recording
// among them.
type ruleWindows struct{ s ruleWindowsState }

type ruleWindowsState struct {
	Rows map[string]*ruleCapture
	Days ruleDays[ruleCaptures] // by row
}

// ruleCapture is what the last windows of a row had in common.
type ruleCapture struct {
	Errs  ruleStreak
	Rules map[string]ruleStreak
}

// ruleStreak is a thing that windows in a row showed.
type ruleStreak struct {
	Since time.Time // the first of them
	N     int
}

func (s ruleStreak) next(at time.Time) ruleStreak {
	if s.N == 0 {
		s.Since = at
	}
	s.N++
	return s
}

// ruleCaptures is the report of a row's windows.
type ruleCaptures struct {
	Windows, Excused, Errs int
	Rules                  map[string]int // the violations that were judged
	Reads                  []ruleRead     // of the row dvr, one an hour
}

type ruleRead struct {
	At             time.Time
	Frames, Resets int
	Err            string
}

func (*ruleWindows) name() string { return "rule-windows" }

func (m *ruleWindows) state() any { return &m.s }

func (m *ruleWindows) clockStart(judgeEnv, time.Time) { m.s.Rows = nil }

func (m *ruleWindows) feed(e judgeEnv, r Record) {
	if r.Sample != nil {
		m.s.Days.see(e.clock())
	}
	w := r.Window
	if w == nil {
		return
	}
	excused := e.spanExcused(ruleStreamOf(w.Row), w.At, w.At.Add(w.Dur))
	m.keep(e.clock(), w, excused)
	row := ruleCell(&m.s.Rows, w.Row)
	if w.Err == "" {
		row.Errs = ruleStreak{}
	}
	if excused {
		return
	}
	if w.Err != "" {
		row.Errs = row.Errs.next(w.At)
		e.file("window-error", w.Row, row.Errs.Since, float64(row.Errs.N))
	}
	m.rules(e, w, row)
}

// rules judges the violations of a window. A window with an error may have
// read too little to show one, so it ends no streak.
func (m *ruleWindows) rules(e judgeEnv, w *Window, row *ruleCapture) {
	sum := 0
	var broken []string
	for _, rule := range slices.Sorted(maps.Keys(w.Rules)) {
		if n := w.Rules[rule]; n > 0 {
			sum += n
			broken = append(broken, rule)
		}
	}
	if f := e.file("conform", w.Row, w.At, float64(sum)); f != nil {
		f.Text = strings.Join(broken, " ")
	}
	if w.Err == "" {
		maps.DeleteFunc(row.Rules, func(rule string, _ ruleStreak) bool { return !slices.Contains(broken, rule) })
	}
	for _, rule := range broken {
		streak := row.Rules[rule].next(w.At)
		ruleSet(&row.Rules, rule, streak)
		ruleName(e.file("conform-persist", w.Row, streak.Since, float64(streak.N)), rule)
	}
}

// keep is what the report shows of a window.
func (m *ruleWindows) keep(c Clock, w *Window, excused bool) {
	day := m.s.Days.cell(c, w.Row)
	day.Windows++
	if w.Err != "" {
		day.Errs++
	}
	if w.Row == "dvr" {
		day.Reads = append(day.Reads, ruleRead{w.At, w.Frames, w.Resets, w.Err})
	}
	if excused {
		day.Excused++
		return
	}
	for rule, n := range w.Rules {
		if n > 0 {
			ruleSet(&day.Rules, rule, day.Rules[rule]+n)
		}
	}
}

func (m *ruleWindows) tables(day int) []Table {
	windows := Table{Title: ruleTitleConform, Head: []string{"Row", "Windows", "Excused", "With an error", "Violations", "By rule"}}
	reads := Table{Title: ruleTitleDVR, Head: []string{"Read at, UTC", "Frames", "Resets", "Error"}}
	cells := m.s.Days.day(day)
	for _, row := range slices.Sorted(maps.Keys(cells)) {
		var all ruleCaptures
		rules, sum := map[string]int{}, 0
		for _, c := range cells[row] {
			all.Windows, all.Excused, all.Errs = all.Windows+c.Windows, all.Excused+c.Excused, all.Errs+c.Errs
			for rule, n := range c.Rules {
				rules[rule] += n
				sum += n
			}
			for _, r := range c.Reads {
				reads.Rows = append(reads.Rows, []string{r.At.UTC().Format("2006-01-02 15:04"), strconv.Itoa(r.Frames), strconv.Itoa(r.Resets), cmp.Or(r.Err, "-")})
			}
		}
		by := make([]string, 0, len(rules))
		for _, rule := range slices.Sorted(maps.Keys(rules)) {
			by = append(by, rule+" "+strconv.Itoa(rules[rule]))
		}
		windows.Rows = append(windows.Rows, []string{
			row, strconv.Itoa(all.Windows), strconv.Itoa(all.Excused), strconv.Itoa(all.Errs), strconv.Itoa(sum), cmp.Or(strings.Join(by, ", "), "-"),
		})
	}
	return []Table{windows, reads}
}

// ruleScans judges the searches for secrets, and the records that the guard
// refused.
type ruleScans struct{ s ruleScansState }

type ruleScansState struct{ Days ruleDays[ruleSearch] } // by place

type ruleSearch struct {
	Scans, Blind, Found int
	Bytes               int64
}

func (*ruleScans) name() string { return "rule-scans" }

func (m *ruleScans) state() any { return &m.s }

func (*ruleScans) clockStart(judgeEnv, time.Time) {}

func (m *ruleScans) feed(e judgeEnv, r Record) {
	switch {
	case r.Sample != nil:
		m.s.Days.see(e.clock())
	case r.Guard != nil:
		e.file("secret", "secret-scan", r.Guard.At, 1)
	case r.Scan != nil:
		m.scan(e, r.Scan)
	}
}

func (m *ruleScans) scan(e judgeEnv, s *Scan) {
	day := m.s.Days.cell(e.clock(), s.Where)
	day.Scans++
	day.Bytes += s.Bytes
	if s.Blind {
		day.Blind++
		if !e.excused("scan-blind", "", s.At) {
			e.file("scan-blind", "secret-scan", s.At, 1)
		}
	}
	found := 0
	for _, n := range s.Kinds {
		found += n
	}
	day.Found += found
	e.file("secret", "secret-scan", s.At, float64(found))
}

func (m *ruleScans) tables(day int) []Table {
	t := Table{Title: ruleTitleScans, Head: []string{"Place", "Scans", "Blind", "Found", "MB read"}}
	cells := m.s.Days.day(day)
	for _, where := range slices.Sorted(maps.Keys(cells)) {
		of := func(field func(*ruleSearch) float64) string { return ruleNumber(ruleSum(cells[where], field)) }
		t.Rows = append(t.Rows, []string{
			where,
			of(func(s *ruleSearch) float64 { return float64(s.Scans) }),
			of(func(s *ruleSearch) float64 { return float64(s.Blind) }),
			of(func(s *ruleSearch) float64 { return float64(s.Found) }),
			of(func(s *ruleSearch) float64 { return float64(s.Bytes) / 1e6 }),
		})
	}
	return []Table{t}
}

// ruleSilence judges row-silent: the rows with a cadence, from their first
// record on. A row whose record is the heartbeat itself has none of its own.
type ruleSilence struct{ s ruleSilenceState }

type ruleSilenceState struct{ Rows map[string]*ruleQuiet }

// ruleQuiet counts the heartbeats since the last record of a row.
type ruleQuiet struct {
	Since time.Time // the first of them
	Beats int
}

// ruleCadences are the cadences of the rows whose silence is judged.
var ruleCadences = func() map[string]time.Duration {
	out := map[string]time.Duration{}
	for _, r := range Rows() {
		own := r.Kind != RowMeasure && r.ID != "sessions" || r.ID == "snapshot" || r.ID == "secret-scan"
		if own && r.Every > 0 {
			out[r.ID] = r.Every
		}
	}
	return out
}()

func (*ruleSilence) name() string { return "rule-silence" }

func (m *ruleSilence) state() any { return &m.s }

// clockStart: a silence that lasts starts again at the mark.
func (m *ruleSilence) clockStart(_ judgeEnv, at time.Time) {
	for _, q := range m.s.Rows {
		if q.Beats > 0 {
			*q = ruleQuiet{Since: at, Beats: 1}
		}
	}
}

func (m *ruleSilence) feed(e judgeEnv, r Record) {
	if r.Console != nil && r.Console.Err == "stopped" {
		delete(m.s.Rows, "console-tab")
		return
	}
	if row := ruleRowOf(r); ruleCadences[row] > 0 {
		*ruleCell(&m.s.Rows, row) = ruleQuiet{}
	}
	if r.Sample == nil {
		return
	}
	excused := e.excused("row-silent", "", r.Sample.At)
	for _, row := range slices.Sorted(maps.Keys(m.s.Rows)) {
		q := m.s.Rows[row]
		if excused {
			*q = ruleQuiet{} // it is timed from the window's end
			continue
		}
		q.Beats++
		// The first heartbeat after a record can come at any moment after it,
		// so the silence is counted from that heartbeat: a record that comes a
		// moment after its heartbeat and the next one a moment before leaves no
		// row silent.
		silent := time.Duration(q.Beats-1) * SampleEvery
		e.file("row-silent", row, ruleSince(&q.Since, r.Sample.At), float64(silent)/float64(ruleCadences[row]))
	}
}

// ruleRowOf is the row that a record belongs to: for a capture window the row
// that ran it, and for a player's row its own reports only, so that a window
// on its output does not hide a dead player.
func ruleRowOf(r Record) string {
	switch {
	case r.Progress != nil:
		return r.Progress.Row
	case r.Window != nil:
		switch {
		case r.Window.Row == "dvr":
			return "dvr"
		case r.Window.Long:
			return "conform-long"
		case r.Window.Wrap:
			return "conform-wrap"
		}
		return "churn-players"
	case r.Event != nil:
		if slices.ContainsFunc(playerTable, func(p PlayerSpec) bool { return p.Row == r.Event.Row }) {
			return ""
		}
		return r.Event.Row
	case r.Scan != nil:
		return "secret-scan"
	case r.Snapshot != nil:
		return "snapshot"
	case r.Console != nil:
		return "console-tab"
	}
	return ""
}

func (*ruleSilence) tables(int) []Table { return nil }

// ruleConsole judges the console's long-lived tab: whether it shows the
// Dashboard, and its heap.
type ruleConsole struct{ s ruleConsoleState }

type ruleConsoleState struct {
	Down ruleStreak
	Heap ruleHeap
}

// ruleHeapHour is how many samples of the tab an hour holds.
var ruleHeapHour = int(time.Hour / ruleCadences["console-tab"])

// ruleHeap is the heap of one tab: the good samples of its first hour and
// those of its last, the oldest first. An hour is as many samples as one
// holds, so that a single sample after a gap, which may stand just before a
// garbage collection, is no hour of its own.
type ruleHeap struct {
	First, Last []uint64
	Since       time.Time // when the ratio was first graded
}

func (*ruleConsole) name() string { return "rule-console" }

func (m *ruleConsole) state() any { return &m.s }

func (m *ruleConsole) clockStart(judgeEnv, time.Time) {
	m.s.Down, m.s.Heap.Since = ruleStreak{}, time.Time{}
}

func (m *ruleConsole) feed(e judgeEnv, r Record) {
	t := r.Console
	switch {
	case t == nil:
	case t.Err == "stopped":
		m.s.Heap = ruleHeap{} // the next tab is another page
	case t.OK:
		m.s.Down = ruleStreak{}
		if t.Heap > 0 {
			m.heap(e, t)
		}
	case !e.excused("console-down", "", t.At):
		m.s.Down = m.s.Down.next(t.At)
		e.file("console-down", "console-tab", m.s.Down.Since, float64(m.s.Down.N))
	}
}

// heap judges the median of the tab's last hour over that of its first.
func (m *ruleConsole) heap(e judgeEnv, t *ConsoleTab) {
	h := &m.s.Heap
	if len(h.First) < ruleHeapHour {
		h.First = append(h.First, t.Heap)
		h.Last = slices.Clone(h.First)
		return
	}
	h.Last = append(h.Last[1:], t.Heap)
	ratio := ruleMedian(h.Last) / ruleMedian(h.First)
	if ruleGrade("console-heap", ratio) == SeverityNone {
		h.Since = time.Time{}
		return
	}
	e.file("console-heap", "console-tab", ruleSince(&h.Since, t.At), ratio)
}

// ruleMedian is the median of values, which are at least one.
func ruleMedian(values []uint64) float64 {
	sorted := slices.Sorted(slices.Values(values))
	n := len(sorted)
	return (float64(sorted[(n-1)/2]) + float64(sorted[n/2])) / 2
}

func (*ruleConsole) tables(int) []Table { return nil }

// ruleWaits keeps the operations that waited, for the report.
type ruleWaits struct{ s ruleWaitsState }

type ruleWaitsState struct{ Days ruleDays[ruleWait] } // by row

type ruleWait struct {
	N       int
	Seconds float64
}

func (*ruleWaits) name() string { return "rule-waits" }

func (m *ruleWaits) state() any { return &m.s }

func (*ruleWaits) clockStart(judgeEnv, time.Time) {}

func (m *ruleWaits) feed(e judgeEnv, r Record) {
	if r.Sample != nil {
		m.s.Days.see(e.clock())
	}
	if r.Event != nil && r.Event.Kind == "hold" {
		w := m.s.Days.cell(e.clock(), r.Event.Row)
		w.N++
		w.Seconds += r.Event.Value
	}
}

func (m *ruleWaits) tables(day int) []Table {
	t := Table{Title: ruleTitleHolds, Head: []string{"Row", "Holds", "Seconds"}}
	cells := m.s.Days.day(day)
	for _, row := range slices.Sorted(maps.Keys(cells)) {
		t.Rows = append(t.Rows, []string{
			row, ruleNumber(ruleSum(cells[row], func(w *ruleWait) float64 { return float64(w.N) })),
			ruleNumber(ruleSum(cells[row], func(w *ruleWait) float64 { return w.Seconds })),
		})
	}
	return []Table{t}
}
