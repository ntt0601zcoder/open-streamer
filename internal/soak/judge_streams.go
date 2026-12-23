package soak

import (
	"cmp"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The rules of Task 11a over the heartbeats, the players' reports and the
// soak's own events: whether the server answers, whether its streams run
// and its players progress, how fast a failover switches, and whether the
// server, a stream's generation or a transcoder child started again. Each
// is a machine like any other lane's, and reaches the judge through
// judgeEnv alone.

// coreBeat judges whether the server answers: api-down and metrics-parse.
type coreBeat struct {
	s coreBeatState
}

type coreBeatState struct {
	Step coreStep
	Down coreEpisode // the heartbeats in a row that could not read the server
	// The heartbeats in a row whose /metrics body was refused.
	ParseFrom time.Time
	Parse     int
}

func newCoreBeat() *coreBeat { return &coreBeat{} }

func (*coreBeat) name() string { return "core-beat" }

func (m *coreBeat) state() any { return &m.s }

func (*coreBeat) tables(int) []Table { return nil }

func (m *coreBeat) clockStart(e judgeEnv, at time.Time) {
	// An episode closes at the mark, and what is still so opens again.
	m.s.Step.from(e, at)
	if !m.s.Down.From.IsZero() {
		e.file("api-down", "heartbeat", m.s.Down.From, m.s.Down.For.Seconds())
		m.s.Down = coreEpisode{From: at}
	}
	if m.s.Parse > 0 {
		e.file("metrics-parse", "series", m.s.ParseFrom, float64(m.s.Parse))
		m.s.ParseFrom, m.s.Parse = at, 0
	}
}

func (m *coreBeat) feed(e judgeEnv, r Record) {
	s := r.Sample
	if s == nil {
		return
	}
	step := m.s.Step.next(e, s.At)
	switch {
	case s.Healthz && s.APIErr == "" && s.MetricsErr == "":
		m.s.Down = coreEpisode{}
	case !e.excused("api-down", "", s.At):
		if m.s.Down.From.IsZero() {
			m.s.Down.From = s.At
		}
		m.s.Down.For += step
		if f := e.file("api-down", "heartbeat", m.s.Down.From, m.s.Down.For.Seconds()); f != nil {
			f.Text = cmp.Or(s.APIErr, s.MetricsErr)
		}
	}
	if s.MetricsErr != "parse" {
		m.s.ParseFrom, m.s.Parse = time.Time{}, 0
		return
	}
	if m.s.ParseFrom.IsZero() {
		m.s.ParseFrom = s.At
	}
	m.s.Parse++
	e.file("metrics-parse", "series", m.s.ParseFrom, float64(m.s.Parse))
}

// coreStreams judges stream-down: how long a stream of the plan is not
// running, over the heartbeats that read the status and outside the
// windows that excuse it.
type coreStreams struct {
	s coreStreamsState
}

type coreStreamsState struct {
	Step coreStep
	Down map[string]*coreEpisode // by stream, those that are not running
}

func newCoreStreams() *coreStreams {
	return &coreStreams{s: coreStreamsState{Down: map[string]*coreEpisode{}}}
}

func (*coreStreams) name() string { return "core-streams" }

func (m *coreStreams) state() any { return &m.s }

func (*coreStreams) tables(int) []Table { return nil }

func (m *coreStreams) clockStart(e judgeEnv, at time.Time) {
	m.s.Step.from(e, at)
	for _, name := range slices.Sorted(maps.Keys(m.s.Down)) {
		ep := m.s.Down[name]
		e.file("stream-down", name, ep.From, ep.For.Seconds())
		*ep = coreEpisode{From: at}
	}
}

func (m *coreStreams) feed(e judgeEnv, r Record) {
	s := r.Sample
	if s == nil {
		return
	}
	// A heartbeat that did not read the status neither counts nor ends a
	// stream's time: its step is taken, and nothing is added.
	step := m.s.Step.next(e, s.At)
	if s.APIErr != "" || len(s.Streams) == 0 {
		return
	}
	for _, name := range e.plan().Streams {
		state := coreStateOf(s.Streams, name)
		if state == "running" {
			delete(m.s.Down, name)
			continue
		}
		ep := m.s.Down[name]
		if ep == nil {
			ep = &coreEpisode{From: s.At}
			m.s.Down[name] = ep
		}
		if e.excused("stream-down", name, s.At) {
			continue
		}
		ep.For += step
		if f := e.file("stream-down", name, ep.From, ep.For.Seconds()); f != nil {
			f.Text = state
		}
	}
}

// corePlayers judges the long-lived players: stall, the time a player's
// units do not rise outside the windows that excuse it, and recovery, the
// time from the end of a planned window of its stream to its next rise.
type corePlayers struct {
	players []corePlayer // of the plan, in the table's order
	s       corePlayersState
}

// corePlayer is a player row and the streams whose windows excuse it.
type corePlayer struct {
	Row     string
	Streams []string
}

type corePlayersState struct {
	Step  coreStep
	Until map[string]time.Time // by stream: the end of its last planned window
	Rows  map[string]*coreRow
}

// coreRow is what a player's reports say of its progress.
type coreRow struct {
	Units uint64
	Flat  bool
	// From is the last report whose units rose, where the time without
	// progress begins.
	From    time.Time
	Stalled time.Duration // outside every window
	// Windowed: a planned window of its stream was open while it did not
	// progress. From that window's end, Since, the time is recovery's.
	Windowed bool
	Since    time.Time
	Recover  time.Duration
}

func newCorePlayers(p Plan) *corePlayers {
	m := &corePlayers{s: corePlayersState{Until: map[string]time.Time{}, Rows: map[string]*coreRow{}}}
	for _, pl := range Players(p) {
		m.players = append(m.players, corePlayer{Row: pl.Row, Streams: pl.streams()})
	}
	return m
}

func (*corePlayers) name() string { return "core-players" }

func (m *corePlayers) state() any { return &m.s }

func (*corePlayers) tables(int) []Table { return nil }

func (m *corePlayers) clockStart(e judgeEnv, at time.Time) {
	m.s.Step.from(e, at)
	for _, pl := range m.players {
		row := m.s.Rows[pl.Row]
		if row == nil || !row.Flat {
			continue
		}
		e.file("stall", pl.Row, row.From, row.Stalled.Seconds())
		row.From, row.Stalled = at, 0
		if !row.Since.IsZero() {
			e.file("recovery", pl.Row, row.Since, row.Recover.Seconds())
			row.Since, row.Recover = at, 0
		}
	}
}

func (m *corePlayers) feed(e judgeEnv, r Record) {
	switch {
	case r.Event != nil && r.Event.Kind == "planned":
		for _, stream := range r.Event.Streams {
			if end := r.Event.At.Add(r.Event.Window); end.After(m.s.Until[stream]) {
				m.s.Until[stream] = end
			}
		}
	case r.Progress != nil:
		m.report(e, r.Progress)
	case r.Sample != nil:
		step := m.s.Step.next(e, r.Sample.At)
		for _, pl := range m.players {
			if row := m.s.Rows[pl.Row]; row != nil && row.Flat {
				m.judge(e, pl, row, r.Sample.At, step)
			}
		}
	}
}

// report reads a player's report. Its units are a counter of the ossoak
// process, so a drop is a new process and a new baseline.
func (m *corePlayers) report(e judgeEnv, p *Progress) {
	row := m.s.Rows[p.Row]
	switch {
	case row == nil:
		if !slices.ContainsFunc(m.players, func(pl corePlayer) bool { return pl.Row == p.Row }) {
			return
		}
		m.s.Rows[p.Row] = &coreRow{Units: p.Units, From: p.At}
	case p.Units == row.Units:
		row.Flat = true
	default:
		if p.Units > row.Units && !row.Since.IsZero() {
			coreTimed(e, "recovery", row.Recover)
		}
		*row = coreRow{Units: p.Units, From: p.At}
	}
}

// judge adds a heartbeat's step to the time of a player that does not
// progress.
func (m *corePlayers) judge(e judgeEnv, pl corePlayer, row *coreRow, at time.Time, step time.Duration) {
	var end time.Time // of the last planned window of its streams
	for _, stream := range pl.Streams {
		if until := m.s.Until[stream]; until.After(end) {
			end = until
		}
	}
	if at.Before(end) {
		row.Windowed, row.Since, row.Recover = true, time.Time{}, 0
		return
	}
	// A window may end before a heartbeat sees the player stand still in it.
	if row.From.Before(end) {
		row.Windowed = true
	}
	excused := func(bound string) bool {
		return slices.ContainsFunc(pl.Streams, func(stream string) bool { return e.excused(bound, stream, at) })
	}
	switch {
	case !row.Windowed:
		if !excused("stall") {
			row.Stalled += step
			e.file("stall", pl.Row, row.From, row.Stalled.Seconds())
		}
	case excused("recovery"):
		// The planned restart's window or a pause's: recovery waits.
	default:
		if row.Since.IsZero() {
			row.Since, step = end, min(step, at.Sub(end))
		}
		row.Recover += step
		e.file("recovery", pl.Row, row.Since, row.Recover.Seconds())
	}
}

// How long the primary of s-fo is away in a failover, and for how long a
// flap stops and starts it: the Rows table's 3 and 2 minutes. No record
// holds the time at which the primary came back, so the judge adds them to
// the row's planned event, which is written as the primary is stopped.
const (
	coreFailoverPause = 3 * time.Minute
	coreFlapRun       = 2 * time.Minute
)

// coreFailoverRows are the rows whose windows have a switch and a
// fail-back, in the order they are judged in.
var coreFailoverRows = []string{"failover", "flap"}

// coreFailover judges switch and failback from the active-input events of
// each failover and flap window, up to the window's first fail-back, which
// is the first time, from the primary's return or the flap's end on, that
// the primary is active.
type coreFailover struct {
	s coreFailoverState
}

type coreFailoverState struct {
	Units map[string]*coreFailoverUnit // by row: its window, until its fail-back
	Beat  time.Time                    // the last heartbeat
}

// coreFailoverUnit is one window: the primary is lost at Lost and back at
// Back.
type coreFailoverUnit struct {
	Lost, Back time.Time
	Switched   time.Time // when the backup became active; zero before it
	// Primary: the primary became active again before Back, and still is. It
	// is the fail-back only if that holds at Back: in the middle of a flap a
	// server goes to and fro.
	Primary bool
	Pauses  int // the clock's, at Lost: a pause inside the window ends its reading
}

func newCoreFailover() *coreFailover {
	return &coreFailover{s: coreFailoverState{Units: map[string]*coreFailoverUnit{}}}
}

func (*coreFailover) name() string { return "core-failover" }

func (m *coreFailover) state() any { return &m.s }

func (*coreFailover) tables(int) []Table { return nil }

func (*coreFailover) clockStart(judgeEnv, time.Time) {}

func (m *coreFailover) feed(e judgeEnv, r Record) {
	switch {
	case r.Event != nil && slices.Contains(coreFailoverRows, r.Event.Row):
		m.event(e, r.Event)
	case r.Sample != nil:
		for _, row := range coreFailoverRows {
			if u := m.unit(e, row, r.Sample.At); u != nil {
				m.beat(e, row, u, r.Sample.At)
			}
		}
		m.s.Beat = r.Sample.At
	}
}

// unit is the open window of a row, and nil when it has none or a pause or
// a recovery window broke its reading. An event that comes more than
// coreUnseen after the last heartbeat comes after a pause that the clock
// has yet to see.
func (m *coreFailover) unit(e judgeEnv, row string, at time.Time) *coreFailoverUnit {
	u := m.s.Units[row]
	if u == nil {
		return nil
	}
	paused := len(e.clock().Pauses) != u.Pauses || !m.s.Beat.IsZero() && at.Sub(m.s.Beat) > coreUnseen
	if paused || e.excused("switch", "", at) {
		delete(m.s.Units, row)
		return nil
	}
	return u
}

func (m *coreFailover) event(e judgeEnv, ev *Event) {
	switch ev.Kind { //nolint:exhaustive // the other kinds of event are not this rule's
	case "planned":
		away := coreFailoverPause
		if ev.Row == "flap" {
			away = coreFlapRun
		}
		m.s.Units[ev.Row] = &coreFailoverUnit{Lost: ev.At, Back: ev.At.Add(away), Pauses: len(e.clock().Pauses)}
	case "active-input":
		u := m.unit(e, ev.Row, ev.At)
		switch {
		case u == nil:
		case u.Primary && !ev.At.Before(u.Back):
			m.back(e, ev.Row, u, 0) // it held at Back
		case ev.Value != 0:
			u.Primary = false
			if u.Switched.IsZero() {
				u.Switched = ev.At
				took := ev.At.Sub(u.Lost)
				coreTimed(e, "switch", took)
				e.file("switch", ev.Row, u.Lost, took.Seconds())
			}
		case u.Switched.IsZero():
		case ev.At.Before(u.Back):
			u.Primary = true
		default:
			m.back(e, ev.Row, u, ev.At.Sub(u.Back))
		}
	}
}

// back ends a window with its fail-back.
func (m *coreFailover) back(e judgeEnv, row string, u *coreFailoverUnit, took time.Duration) {
	coreTimed(e, "failback", took)
	e.file("failback", row, u.Back, took.Seconds())
	delete(m.s.Units, row)
}

// beat judges, at a heartbeat, a switch or a fail-back that has not come.
func (m *coreFailover) beat(e judgeEnv, row string, u *coreFailoverUnit, at time.Time) {
	if u.Switched.IsZero() {
		// A flap's primary is back every 10 s, so a server that never
		// leaves it is right; a failover's is away until Back.
		if row == "flap" {
			return
		}
		took := min(at.Sub(u.Lost), u.Back.Sub(u.Lost))
		e.file("switch", row, u.Lost, took.Seconds())
		if !at.Before(u.Back) {
			coreTimed(e, "switch", took)
			delete(m.s.Units, row)
		}
		return
	}
	if u.Primary {
		if !at.Before(u.Back) {
			m.back(e, row, u, 0)
		}
		return
	}
	if took := at.Sub(u.Back); took > 0 {
		e.file("failback", row, u.Back, took.Seconds())
		if took >= coreSeconds(coreBound("failback").S1) {
			coreTimed(e, "failback", took)
			delete(m.s.Units, row)
		}
	}
}

// The words of a failure restart with no category, and of a cell with
// nothing to show.
const (
	coreNoCategory = "other"
	coreNone       = "-"
)

// coreRestarts judges what started again: server-restart, from the
// server's process at each heartbeat that read it, and the two counters
// transcoder-exit and stream-restart, each per stream over 24 hours of
// heartbeat time.
type coreRestarts struct {
	plan []string             // the plan's streams, sorted
	keys map[string][2]string // by stream: its two series' keys
	s    coreRestartsState
}

// coreStrangers is how many streams outside the plan the counters are kept
// for. Above it, those that the server no longer lists are dropped: a
// runtime stream that is made again counts from 0 like any new series.
const coreStrangers = 64

type coreRestartsState struct {
	Proc coreProc  // at the last heartbeat that read the process
	Prev time.Time // the heartbeat before the one being fed
	// Based: a heartbeat has read the counter, so a series that appears
	// later counts from 0. Only the run's first reading is a baseline.
	ExitsBased, FailsBased bool
	Names                  []string // the plan's streams and those that the server listed, sorted
	Exits, Fails           map[string]*coreCounter
	Days                   coreDays[coreRestartsDay]
}

// coreCounter is one stream's counter.
type coreCounter struct {
	Have bool
	Last float64
	Day  dayCount
	Open time.Time // when its sum of 24 hours last left 0: the finding's start
}

// coreRestartsDay is the failure restarts of one day, by stream.
type coreRestartsDay struct {
	Streams map[string]*coreRestartsOf
}

// coreRestartsOf is one stream's failure restarts of a day. The series
// was read when the stream has an entry.
type coreRestartsOf struct {
	Counted, Excused       float64
	CountedWhy, ExcusedWhy map[string]float64 // by the category of last_error at the rise
}

func newCoreRestarts(p Plan) *coreRestarts {
	plan := slices.Clone(p.Streams)
	slices.Sort(plan)
	return &coreRestarts{
		plan: plan,
		keys: map[string][2]string{},
		s:    coreRestartsState{Names: slices.Clone(plan), Exits: map[string]*coreCounter{}, Fails: map[string]*coreCounter{}},
	}
}

func (*coreRestarts) name() string { return "core-restarts" }

func (m *coreRestarts) state() any { return &m.s }

func (m *coreRestarts) clockStart(judgeEnv, time.Time) {
	for _, counters := range []map[string]*coreCounter{m.s.Exits, m.s.Fails} {
		for _, c := range counters {
			c.Day.clockStart()
			c.Open = time.Time{}
		}
	}
}

func (m *coreRestarts) feed(e judgeEnv, r Record) {
	s := r.Sample
	if s == nil {
		return
	}
	prev := m.s.Prev
	m.s.Prev = s.At
	m.s.Days.seen(e.clock())
	// A window that excuses a bound at this heartbeat or at the one before
	// excuses what rose between the two.
	excused := func(bound, stream string) bool {
		return e.excused(bound, stream, s.At) || !prev.IsZero() && e.excused(bound, stream, prev)
	}
	m.process(e, s, excused)

	status := s.APIErr == "" && len(s.Streams) > 0
	if status {
		for i := range s.Streams {
			m.know(s.Streams[i].Name)
		}
		m.forget(s.Streams)
	}
	metrics := s.MetricsErr == "" && len(s.Metrics) > 0
	if metrics || status {
		for _, name := range m.s.Names {
			m.read(e, s, name, metrics, excused)
		}
	}
	m.s.ExitsBased = m.s.ExitsBased || metrics
	m.s.FailsBased = m.s.FailsBased || metrics || status
}

// read reads the two counters of a stream at a heartbeat that read the
// metrics or, without them, the status, whose restarts are the same counter.
// A series that the metrics do not hold is of a stream, or for the exits of
// a generation, that is gone, and so are both of a stream that the status
// does not list: what comes next under the name counts from 0.
func (m *coreRestarts) read(e judgeEnv, s *Sample, name string, metrics bool, excused func(bound, stream string) bool) {
	keys := m.keysOf(name)
	exits, hasExits := s.Metrics[keys[0]]
	fails, hasFails := s.Metrics[keys[1]]
	exitsGone := !hasExits
	if !metrics {
		i := slices.IndexFunc(s.Streams, func(st StreamState) bool { return st.Name == name })
		hasExits, hasFails, exitsGone = false, i >= 0, i < 0
		if hasFails {
			fails = float64(s.Streams[i].Restarts)
		}
	}
	switch c := m.s.Exits[name]; {
	case hasExits:
		m.count(e, s, "transcoder-exit", m.s.Exits, name, exits, m.s.ExitsBased, excused)
	case exitsGone && c != nil:
		c.Last = 0
	}
	switch c := m.s.Fails[name]; {
	case hasFails:
		m.count(e, s, "stream-restart", m.s.Fails, name, fails, m.s.FailsBased, excused)
	case c != nil:
		c.Last = 0
	}
}

// process judges server-restart, and starts every counter again at 0 when
// the server's process is a new one.
func (m *coreRestarts) process(e judgeEnv, s *Sample, excused func(bound, stream string) bool) {
	if s.ProcErr != "" || s.Server.Start <= 0 {
		return
	}
	was := m.s.Proc
	m.s.Proc = coreProc{OK: true, Boot: s.Boot, Start: s.Server.Start, NRestarts: s.NRestarts}
	restarted := false
	switch {
	case !was.OK: // the run's first reading
		return
	case was.Boot != s.Boot:
		// Every process is new after a reboot, so only the unit's own
		// count shows a crash before ossoak was back.
		restarted = s.NRestarts > 0
	case was.Start != s.Server.Start || s.NRestarts > was.NRestarts:
		restarted = !excused("server-restart", "")
	}
	if was.Boot != s.Boot || was.Start != s.Server.Start {
		for _, counters := range []map[string]*coreCounter{m.s.Exits, m.s.Fails} {
			for _, c := range counters {
				c.Last = 0
			}
		}
	}
	if restarted {
		e.file("server-restart", "process", s.At, 1)
	}
}

// know adds a stream to the names.
func (m *coreRestarts) know(name string) {
	if i, ok := slices.BinarySearch(m.s.Names, name); !ok {
		m.s.Names = slices.Insert(m.s.Names, i, name)
	}
}

// forget drops the streams outside the plan that the status no longer
// lists, once there are more than coreStrangers of them.
func (m *coreRestarts) forget(status []StreamState) {
	if len(m.s.Names)-len(m.plan) <= coreStrangers {
		return
	}
	m.s.Names = slices.DeleteFunc(m.s.Names, func(name string) bool {
		if coreListed(m.plan, name) || coreStateOf(status, name) != "" {
			return false
		}
		delete(m.s.Exits, name)
		delete(m.s.Fails, name)
		delete(m.keys, name)
		return true
	})
}

// keysOf are the keys of a stream's two series: its child's exits, and its
// failure restarts.
func (m *coreRestarts) keysOf(stream string) [2]string {
	keys, ok := m.keys[stream]
	if !ok {
		keys = [2]string{
			SeriesKey("openstreamer_transcoder_exits_total", map[string]string{"stream": stream}),
			SeriesKey("openstreamer_stream_restarts_total", map[string]string{"stream": stream, "reason": "failure"}),
		}
		m.keys[stream] = keys
	}
	return keys
}

// count reads one counter of a stream at a heartbeat, and grades its rises
// of the last 24 hours of heartbeat time.
func (m *coreRestarts) count(
	e judgeEnv, s *Sample, bound string, counters map[string]*coreCounter, stream string, v float64, based bool,
	excused func(bound, stream string) bool,
) {
	c := counters[stream]
	if c == nil {
		c = &coreCounter{}
		counters[stream] = c
	}
	rise := v - c.Last
	switch {
	case !c.Have && !based:
		rise = 0 // the baseline
	case !c.Have || v < c.Last:
		rise = v // a new series, or a reset: it counted from 0
	}
	c.Have, c.Last = true, v

	failure, category := bound == "stream-restart", ""
	if failure {
		if i := slices.IndexFunc(s.Streams, func(st StreamState) bool { return st.Name == stream }); i >= 0 {
			category = s.Streams[i].LastErr
		}
		// A stream of the plan has a row once its series was read.
		if rise > 0 || coreListed(m.plan, stream) {
			m.dayOf(e, stream)
		}
	}
	if rise <= 0 {
		return
	}
	beat, out := heartbeatTime(e.clock()), excused(bound, stream)
	if !out && c.Day.sum(beat) == 0 {
		c.Open = s.At
	}
	sum := c.Day.add(beat, rise, out)
	if failure {
		m.dayOf(e, stream).add(rise, out, cmp.Or(category, coreNoCategory))
	}
	if out {
		return
	}
	if f := e.file(bound, stream, c.Open, sum); f != nil && bound == "stream-restart" {
		f.Text = category
	}
}

// dayOf is a stream's failure restarts of the day of the record being fed.
func (m *coreRestarts) dayOf(e judgeEnv, stream string) *coreRestartsOf {
	day := m.s.Days.at(e.clock())
	if day.Streams == nil {
		day.Streams = map[string]*coreRestartsOf{}
	}
	of := day.Streams[stream]
	if of == nil {
		of = &coreRestartsOf{}
		day.Streams[stream] = of
	}
	return of
}

// add counts a rise and its category.
func (o *coreRestartsOf) add(rise float64, excused bool, category string) {
	sum, why := &o.Counted, &o.CountedWhy
	if excused {
		sum, why = &o.Excused, &o.ExcusedWhy
	}
	*sum += rise
	if *why == nil {
		*why = map[string]float64{}
	}
	(*why)[category] += rise
}

// tables is the table of the failure restarts of a day: a row for every
// stream of the plan, and for any other that rose, with the rises that
// counted and those that a window excused, each by its category.
func (m *coreRestarts) tables(day int) []Table {
	t := Table{Title: "Failure restarts", Head: []string{"Stream", "Counted", "Excused", "Counted by category", "Excused by category"}}
	total := map[string]*coreRestartsOf{}
	for _, d := range m.s.Days.of(day) {
		for stream, of := range d.Streams {
			sum := total[stream]
			if sum == nil {
				sum = &coreRestartsOf{}
				total[stream] = sum
			}
			for category, n := range of.CountedWhy {
				sum.add(n, false, category)
			}
			for category, n := range of.ExcusedWhy {
				sum.add(n, true, category)
			}
		}
	}
	names := slices.Clone(m.plan)
	for _, stream := range slices.Sorted(maps.Keys(total)) {
		if !coreListed(m.plan, stream) {
			names = append(names, stream)
		}
	}
	for _, stream := range names {
		row := []string{stream, coreNone, coreNone, coreNone, coreNone}
		if of := total[stream]; of != nil {
			row = []string{stream, coreNumber(of.Counted), coreNumber(of.Excused), coreByCategory(of.CountedWhy), coreByCategory(of.ExcusedWhy)}
		}
		t.Rows = append(t.Rows, row)
	}
	return []Table{t}
}

// coreNumber is a count as a report writes it.
func coreNumber(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }

// coreByCategory is "pipeline 2, build 1", by category, and "-" for none.
func coreByCategory(why map[string]float64) string {
	if len(why) == 0 {
		return coreNone
	}
	parts := make([]string, 0, len(why))
	for _, category := range slices.Sorted(maps.Keys(why)) {
		parts = append(parts, category+" "+coreNumber(why[category]))
	}
	return strings.Join(parts, ", ")
}

// coreRun judges the run's own budgets, each a review bound: tool-restarts,
// the run-start and resume marks of the last 24 hours of heartbeat time,
// and paused-hours, pauses and starved-hours, which are the clock's.
type coreRun struct {
	s coreRunState
}

type coreRunState struct {
	Starts dayCount
	First  time.Time // of Starts: when its sum of 24 hours last left 0
	// Open is when each of the clock's three budgets was first reached: its
	// finding is one from then on.
	Open map[string]time.Time
	Hash string // the PlanHash of the last start mark
	// Marks are the run's start marks, the first coreRunMarks of them, and
	// More how many came after those.
	Marks []coreRunMark
	More  int
}

// coreRunMark is a start mark as the table shows it.
type coreRunMark struct {
	At       time.Time
	Kind     MarkKind
	PlanHash string
	Changed  bool // its PlanHash is not that of the start before
}

// coreRunMarks is how many start marks the table lists.
const coreRunMarks = 64

func newCoreRun() *coreRun { return &coreRun{s: coreRunState{Open: map[string]time.Time{}}} }

func (*coreRun) name() string { return "core-run" }

func (m *coreRun) state() any { return &m.s }

func (m *coreRun) clockStart(_ judgeEnv, at time.Time) {
	m.s.Starts.clockStart()
	m.s.First = time.Time{}
	// A budget that is still reached opens a finding again at the mark.
	for bound := range m.s.Open {
		m.s.Open[bound] = at
	}
}

func (m *coreRun) feed(e judgeEnv, r Record) {
	switch {
	case r.Mark != nil:
		m.mark(e, r.Mark)
	case r.Sample != nil:
		c := e.clock()
		m.budget(e, r.Sample.At, "pauses", "clock", float64(len(c.Pauses)))
		m.budget(e, r.Sample.At, "paused-hours", "clock", c.Paused.Hours())
		m.budget(e, r.Sample.At, "starved-hours", "host", c.Starved.Hours())
	}
}

// mark reads a start mark: a start of the tool, and a row of the table.
func (m *coreRun) mark(e judgeEnv, mk *Mark) {
	switch mk.Kind { //nolint:exhaustive // the other marks are not starts
	case "run-start", "resume":
		beat := heartbeatTime(e.clock())
		if m.s.Starts.sum(beat) == 0 {
			m.s.First = mk.At
		}
		e.file("tool-restarts", "tool", m.s.First, m.s.Starts.add(beat, 1, false))
	case "clock-start":
	default:
		return
	}
	row := coreRunMark{At: mk.At, Kind: mk.Kind, PlanHash: mk.PlanHash}
	if mk.PlanHash != "" {
		row.Changed = m.s.Hash != "" && m.s.Hash != mk.PlanHash
		m.s.Hash = mk.PlanHash
	}
	// A change of the plan is listed whatever came before it.
	if len(m.s.Marks) >= coreRunMarks && (!row.Changed || len(m.s.Marks) >= coreRunMarks+coreRunChanges) {
		m.s.More++
		return
	}
	m.s.Marks = append(m.s.Marks, row)
}

// budget grades one of the clock's budgets at a heartbeat.
func (m *coreRun) budget(e judgeEnv, at time.Time, bound, row string, value float64) {
	if coreBound(bound).Grade(value) == SeverityNone {
		delete(m.s.Open, bound)
		return
	}
	open, ok := m.s.Open[bound]
	if !ok {
		open = at
		m.s.Open[bound] = at
	}
	e.file(bound, row, open, value)
}

// coreRunChanges is how many changes of the plan the table lists above
// coreRunMarks. A run has one plan, so more than a few is a run gone wrong.
const coreRunChanges = 64

// tables is the table of the run's start marks, each with its plan's hash
// and whether that changed. It is the same for every day: a report shows
// how its run began, and every start since.
func (m *coreRun) tables(int) []Table {
	t := Table{Title: "Run starts", Head: []string{"At", "Mark", "Plan", "Plan changed"}}
	for _, mk := range m.s.Marks {
		changed := "no"
		if mk.Changed {
			changed = "yes"
		}
		t.Rows = append(t.Rows, []string{mk.At.UTC().Format(time.RFC3339), string(mk.Kind), cmp.Or(mk.PlanHash, coreNone), changed})
	}
	if m.s.More > 0 {
		t.Rows = append(t.Rows, []string{coreNone, "and " + strconv.Itoa(m.s.More) + " more", coreNone, coreNone})
	}
	return []Table{t}
}
