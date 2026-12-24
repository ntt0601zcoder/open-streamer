package soak

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"time"
)

// The windows of the judge: the planned windows that the soak's own
// operations open on their streams, the window of the planned restart, and
// the pauses of the clock with the recovery window that the end of each
// opens. The seams excused, spanExcused and spanOutside answer from them,
// and nothing else of the judge decides what a window excuses.

// How long the windows last, beside the bounds of restart-recovery and
// reboot-recovery, whose S1 levels cap the two recovery windows.
const (
	// coreRestartWait is how long the server may take to start again after
	// a planned-restart mark.
	coreRestartWait = 10 * time.Minute
	// coreHookSlack is how long after the server's new start, or after a
	// pause, the two webhook bounds stay excused: the receiver's backoff
	// is capped at 60 s, and its deadline for an event is 120 s.
	coreHookSlack = 120 * time.Second
	// coreSpanKeep is how long a window that ended is kept for the span
	// rule, in record time.
	coreSpanKeep = 4 * time.Hour
)

// corePauseExcused are PauseExcused(false) and PauseExcused(true): after a
// reboot, and on the same boot.
var corePauseExcused = [2][]string{PauseExcused(false), PauseExcused(true)}

// corePlanned is a planned window of some streams, [From, To).
type corePlanned struct {
	Streams  []string
	From, To time.Time
}

// coreRestart is the window of a planned restart: from its mark to the
// time when, after the server's new start, every stream runs and every
// player progresses.
type coreRestart struct {
	Mark time.Time
	// From is when the recovery is timed from: the last heartbeat that read
	// the old process, and the mark before there is one. Whoever restarts the
	// server may come minutes after the mark, which is no recovery time.
	From  time.Time
	Start time.Time // the first heartbeat that shows the new process; zero before it
	Close time.Time // zero while it is open
	// Due is when the window closes at the latest: coreRestartWait after the
	// mark, and from the new start on the S1 level of restart-recovery after
	// that. A pause inside the window moves it on by its length, and Paused
	// is what such pauses took since From, which is no recovery time.
	Due    time.Time
	Paused time.Duration
}

// corePause is a pause of the clock, [From, To), and its recovery window,
// from To to Close. Pauses with no recovery between them are one, with the
// time awake between them: the recovery is measured from the last one's end.
type corePause struct {
	From, To time.Time
	// SameBoot: the first heartbeat after it has the boot of the last one
	// before it. Of several pauses in one, it is false if one was a reboot.
	SameBoot bool
	Close    time.Time // zero while the recovery window is open
}

// coreSeen is the last report of a long-lived player.
type coreSeen struct {
	Units uint64
	At    time.Time
	// Rose: its units rose from the report before, which was at Before. What
	// rose since a time is certain only when both reports are of after it.
	Rose   bool
	Before time.Time
}

// coreProc is the server's process at a heartbeat that read it.
type coreProc struct {
	OK        bool
	Boot      string
	Start     float64
	NRestarts int
}

// coreSpans is the judge's state of the windows.
type coreSpans struct {
	Planned  []corePlanned
	Restarts []coreRestart
	Pauses   []corePause
	Closed   time.Time // when the last planned restart's window that saw a new start closed; zero: none has

	// What ends a recovery window: every stream of the plan ran at the last
	// heartbeat that read the status, at RanAt, and every player rose.
	Running bool
	RanAt   time.Time
	Players map[string]*coreSeen

	// The last heartbeat, the last process read, and the clock's pauses
	// as that heartbeat left them. Ahead is the latest time of the records
	// that came after that heartbeat, and zero with none: it starts again
	// with every heartbeat, so a wall clock that was set back misleads for
	// no longer than one.
	Beat     time.Time
	BeatBoot string
	Ahead    time.Time
	Proc     coreProc
	Seen     int
	SeenLast Span
	// Resumed: a resume mark came after the last heartbeat. The pause
	// that it opens ends with the next one.
	Resumed bool
}

// planned reports whether a planned window of a stream ("": of any) is open
// at a time.
func (s *coreSpans) planned(stream string, at time.Time) bool {
	for i := range s.Planned {
		w := &s.Planned[i]
		if !at.Before(w.From) && at.Before(w.To) && (stream == "" || slices.Contains(w.Streams, stream)) {
			return true
		}
	}
	return false
}

// open reports whether a planned restart's window or a pause's recovery
// window is open.
func (s *coreSpans) open() bool {
	for i := range s.Restarts {
		if s.Restarts[i].Close.IsZero() {
			return true
		}
	}
	for i := range s.Pauses {
		if s.Pauses[i].Close.IsZero() {
			return true
		}
	}
	return false
}

// holds reports whether the window excuses a time. For the webhook bounds
// it reaches coreHookSlack past the new start.
func (r *coreRestart) holds(at time.Time, hook bool) bool {
	if at.Before(r.Mark) {
		return false
	}
	if r.Close.IsZero() || at.Before(r.Close) {
		return true
	}
	return hook && !r.Start.IsZero() && !at.After(r.Start.Add(coreHookSlack))
}

// holds reports whether the pause or its recovery window excuses a time.
// For the webhook bounds it reaches coreHookSlack past the pause's end.
func (p *corePause) holds(at time.Time, hook bool) bool {
	if at.Before(p.From) {
		return false
	}
	if p.Close.IsZero() || at.Before(p.Close) {
		return true
	}
	return hook && !at.After(p.To.Add(coreHookSlack))
}

// coreListed reports whether a sorted list of bounds holds one.
func coreListed(list []string, bound string) bool {
	_, ok := slices.BinarySearch(list, bound)
	return ok
}

func (j *Judge) excused(bound, stream string, at time.Time) bool {
	s := &j.core.Spans
	if coreListed(plannedExcused, bound) && s.planned(stream, at) {
		return true
	}
	hook := bound == "webhook-missing" || bound == "webhook-dropped"
	if coreListed(recoveryExcused, bound) {
		for i := range s.Restarts {
			if s.Restarts[i].holds(at, hook) {
				return true
			}
		}
	}
	for i := range s.Pauses {
		p := &s.Pauses[i]
		if coreListed(corePauseExcused[coreIndex(p.SameBoot)], bound) && p.holds(at, hook) {
			return true
		}
	}
	// A pause that no heartbeat has ended yet: whether the boot changed is
	// not known, so nothing of a crash is excused.
	return !at.Before(s.Beat) && s.unseen(at) && coreListed(corePauseExcused[coreIndex(true)], bound)
}

// coreUnseen is how long after the last heartbeat a record's time lies in a
// pause for certain: a gap above GapPause is one, and a heartbeat is
// written up to a sample's time after the instant it is of.
const coreUnseen = GapPause + SampleEvery

// unseen reports whether the clock has a pause yet to see, which began with
// the last heartbeat and which the next one ends: a resume mark came after
// that heartbeat, or a time, the one asked about or that of a record that
// came after that heartbeat, lies so long after it that the next heartbeat
// ends a gap. A tool that wakes from a suspend writes in no fixed order: its
// players' reports and a capture window that was in flight may come before
// its first heartbeat, and the window's own span, which is in monotonic
// time, ends where the host fell asleep.
func (s *coreSpans) unseen(at time.Time) bool {
	if s.Resumed {
		return true
	}
	if s.Ahead.After(at) {
		at = s.Ahead
	}
	return !s.Beat.IsZero() && at.Sub(s.Beat) > coreUnseen
}

// coreIndex is the index of corePauseExcused for a pause.
func coreIndex(sameBoot bool) int {
	if sameBoot {
		return 1
	}
	return 0
}

// coreEver stands for the end of a window that is still open.
var coreEver = time.Unix(math.MaxInt32, 0).UTC()

// over are the windows that the span rule knows and that overlap
// [from, to), each as its start and its end, in no order: the planned
// windows of a stream ("": of any), the planned restart's windows, and the
// pauses with their recovery windows.
func (s *coreSpans) over(stream string, from, to time.Time) [][2]time.Time {
	var out [][2]time.Time
	add := func(a, b time.Time) {
		if b.IsZero() {
			b = coreEver
		}
		if a.Before(to) && from.Before(b) {
			out = append(out, [2]time.Time{a, b})
		}
	}
	for i := range s.Planned {
		if w := &s.Planned[i]; stream == "" || slices.Contains(w.Streams, stream) {
			add(w.From, w.To)
		}
	}
	for i := range s.Restarts {
		add(s.Restarts[i].Mark, s.Restarts[i].Close)
	}
	for i := range s.Pauses {
		add(s.Pauses[i].From, s.Pauses[i].Close)
	}
	// The pause that no heartbeat has ended yet has no end to know.
	if s.unseen(to) {
		add(s.Beat, time.Time{})
	}
	return out
}

func (j *Judge) spanExcused(stream string, from, to time.Time) bool {
	return len(j.core.Spans.over(stream, from, to)) > 0
}

func (j *Judge) spanOutside(stream string, from, to time.Time) time.Duration {
	windows := j.core.Spans.over(stream, from, to)
	slices.SortFunc(windows, func(a, b [2]time.Time) int { return a[0].Compare(b[0]) })
	out, at := time.Duration(0), from
	for _, w := range windows {
		if w[0].After(at) {
			out += w[0].Sub(at)
		}
		if w[1].After(at) {
			at = w[1]
		}
	}
	if to.After(at) {
		out += to.Sub(at)
	}
	return out
}

func (j *Judge) restartClosed() (at time.Time, ok bool) {
	return j.core.Spans.Closed, !j.core.Spans.Closed.IsZero()
}

// coreSample reads a heartbeat for the windows: a pause that ends with it,
// the server's process, and whether every stream runs.
func (j *Judge) coreSample(s *Sample) {
	sp := &j.core.Spans

	// A pause is new when the clock lists one more than at the last
	// heartbeat, or made its last one longer, or a resume mark came.
	n := len(j.now.Pauses)
	if sp.Resumed || n > sp.Seen || n == sp.Seen && n > 0 && !coreSameSpan(j.now.Pauses[n-1], sp.SeenLast) {
		sp.pause(s)
	}
	sp.Seen, sp.SeenLast, sp.Resumed = n, Span{}, false
	if n > 0 {
		sp.SeenLast = j.now.Pauses[n-1]
	}
	sp.Beat, sp.BeatBoot, sp.Ahead = s.At, s.Boot, time.Time{}
	j.coreDue(s.At)

	if s.ProcErr == "" && s.Server.Start > 0 {
		was := sp.Proc
		sp.Proc = coreProc{OK: true, Boot: s.Boot, Start: s.Server.Start, NRestarts: s.NRestarts}
		started := !was.OK || was.Boot != sp.Proc.Boot || was.Start != sp.Proc.Start
		for i := range sp.Restarts {
			switch r := &sp.Restarts[i]; {
			case !r.Close.IsZero() || !r.Start.IsZero():
			case started:
				r.Start, r.Due = s.At, s.At.Add(coreSeconds(coreBound("restart-recovery").S1))
			case s.At.After(r.From):
				r.From, r.Paused = s.At, 0
			}
		}
	}
	// A heartbeat that the guard refused is written without its streams,
	// and says nothing about them.
	if s.APIErr == "" && len(s.Streams) > 0 {
		sp.Running, sp.RanAt = coreAllRunning(j.plannedRun.Streams, s.Streams), s.At
	}

	j.coreRecovered(s.At)
	sp.prune(j.core.Latest.Add(-coreSpanKeep))
}

// pause opens the pause that a heartbeat ends. What it took is no recovery
// time of a window that was open when it began: a planned restart's limit
// moves on by it, and an earlier pause becomes a part of this one.
func (s *coreSpans) pause(b *Sample) {
	p := corePause{From: s.Beat, To: b.At, SameBoot: s.BeatBoot == "" || s.BeatBoot == b.Boot}
	if p.From.IsZero() {
		p.From = b.At
	}
	for i := range s.Restarts {
		if r := &s.Restarts[i]; r.Close.IsZero() {
			from := p.From
			if r.From.After(from) {
				from = r.From
			}
			took := max(0, p.To.Sub(from))
			r.Paused += took
			r.Due = r.Due.Add(took)
		}
	}
	s.Pauses = slices.DeleteFunc(s.Pauses, func(old corePause) bool {
		if !old.Close.IsZero() {
			return false
		}
		p.From, p.SameBoot = old.From, p.SameBoot && old.SameBoot
		return true
	})
	s.Pauses = append(s.Pauses, p)
}

// coreSameSpan reports whether two spans of the clock are one. Their times
// may be in different locations, since a checkpoint keeps only the offset.
func coreSameSpan(a, b Span) bool { return a.From.Equal(b.From) && a.To.Equal(b.To) && a.Why == b.Why }

// coreAllRunning reports whether the status has every stream of the plan
// running.
func coreAllRunning(plan []string, status []StreamState) bool {
	for _, name := range plan {
		if coreStateOf(status, name) != "running" {
			return false
		}
	}
	return true
}

// coreStateOf is the state of a stream in a status, and "" for one that the
// status does not list.
func coreStateOf(status []StreamState, name string) string {
	for i := range status {
		if status[i].Name == name {
			return status[i].State
		}
	}
	return ""
}

// coreProgress reads a player's report for the windows.
func (j *Judge) coreProgress(p *Progress) {
	sp := &j.core.Spans
	seen := sp.Players[p.Row]
	if seen == nil {
		seen = &coreSeen{Units: p.Units}
		sp.Players[p.Row] = seen
	}
	seen.Rose, seen.Units, seen.Before, seen.At = p.Units > seen.Units, p.Units, seen.At, p.At
	// In a pause that no heartbeat has ended yet, nothing has recovered.
	if !sp.unseen(p.At) {
		j.coreRecovered(p.At)
	}
}

// recovered reports whether, since a time, a heartbeat showed every stream
// running and every player of the plan that reports rose, from one report
// since then to the next: the first report after a pause holds what the
// player read before it.
func (j *Judge) recovered(since time.Time) bool {
	sp := &j.core.Spans
	if !sp.Running || sp.RanAt.Before(since) {
		return false
	}
	for row, seen := range sp.Players {
		if j.players[row] && (!seen.Rose || seen.Before.Before(since)) {
			return false
		}
	}
	return true
}

// coreRecovered closes, at a record's time, the open windows whose streams
// and players are back.
func (j *Judge) coreRecovered(at time.Time) {
	sp := &j.core.Spans
	for i := range sp.Restarts {
		r := &sp.Restarts[i]
		if !r.Close.IsZero() || r.Start.IsZero() {
			continue
		}
		since := r.Start
		if n := len(sp.Pauses); n > 0 && sp.Pauses[n-1].To.After(since) {
			since = sp.Pauses[n-1].To
		}
		if j.recovered(since) {
			j.coreCloseRestart(i, at)
		}
	}
	for i := range sp.Pauses {
		if p := &sp.Pauses[i]; p.Close.IsZero() && j.recovered(p.To) {
			j.coreClosePause(i, at)
		}
	}
}

// coreDue closes the open windows that a record's time has left behind: a
// restart with no new start, and a recovery at its cap. A time in a pause
// that no heartbeat has ended yet closes none: how much of it was a pause
// is not known.
func (j *Judge) coreDue(at time.Time) {
	sp := &j.core.Spans
	if sp.unseen(at) {
		return
	}
	for i := range sp.Restarts {
		if r := &sp.Restarts[i]; r.Close.IsZero() && !at.Before(r.Due) {
			j.coreCloseRestart(i, r.Due)
		}
	}
	reboot := coreSeconds(coreBound("reboot-recovery").S1)
	for i := range sp.Pauses {
		if p := &sp.Pauses[i]; p.Close.IsZero() && !at.Before(p.To.Add(reboot)) {
			j.coreClosePause(i, p.To.Add(reboot))
		}
	}
}

// coreSeconds is a level of a bound in seconds, as a duration.
func coreSeconds(s float64) time.Duration { return time.Duration(s * float64(time.Second)) }

// coreCloseRestart closes a planned restart's window, and grades the time
// since the restart, without the pauses. A mark that no restart followed has
// waited for all of coreRestartWait, and its window is no planned restart's.
func (j *Judge) coreCloseRestart(i int, at time.Time) {
	r := &j.core.Spans.Restarts[i]
	r.Close = at
	took := coreRestartWait
	if !r.Start.IsZero() {
		j.core.Spans.Closed = at
		took = at.Sub(r.From) - r.Paused
	}
	j.timed("restart-recovery", took)
	j.file("restart-recovery", "planned-restart", r.Mark, took.Seconds())
}

// coreClosePause closes a pause's recovery window, and grades the time
// since the pause's end.
func (j *Judge) coreClosePause(i int, at time.Time) {
	p := &j.core.Spans.Pauses[i]
	p.Close = at
	took := at.Sub(p.To)
	j.timed("reboot-recovery", took)
	j.file("reboot-recovery", "clock", p.To, took.Seconds())
}

// prune drops the windows that ended before a time.
func (s *coreSpans) prune(before time.Time) {
	s.Planned = slices.DeleteFunc(s.Planned, func(w corePlanned) bool { return w.To.Before(before) })
	s.Restarts = slices.DeleteFunc(s.Restarts, func(r coreRestart) bool { return !r.Close.IsZero() && r.Close.Before(before) })
	s.Pauses = slices.DeleteFunc(s.Pauses, func(p corePause) bool { return !p.Close.IsZero() && p.Close.Before(before) })
}

// coreMachines are the machines of Task 11a. The windows, the clock and the
// findings are the Judge's own, since every machine asks for them; these
// are the rules that read them like any other lane's.
func coreMachines(p Plan) []machine {
	return []machine{
		newCoreTimes(), newCoreBeat(), newCoreStreams(), newCorePlayers(p), newCoreFailover(), newCoreRestarts(p), newCoreRun(),
	}
}

// coreStep is the time from one heartbeat to the next, for a rule that
// sums how long a condition lasts. A heartbeat that shows the condition
// counts the whole step before it, since the condition began somewhere in
// it; the step across a pause is nothing.
type coreStep struct {
	Last   time.Time
	Pauses int // the clock's, at Last
}

// next is the step that ends at a heartbeat.
func (s *coreStep) next(e judgeEnv, at time.Time) time.Duration {
	n := len(e.clock().Pauses)
	d := at.Sub(s.Last)
	if s.Last.IsZero() || n != s.Pauses || d < 0 || d > GapPause {
		d = 0
	}
	s.Last, s.Pauses = at, n
	return d
}

// from starts the next step at the clock-start.
func (s *coreStep) from(e judgeEnv, at time.Time) { s.Last, s.Pauses = at, len(e.clock().Pauses) }

// coreEpisode is a condition that lasts: when it was first seen, and for
// how long it has held outside the windows that excuse it.
type coreEpisode struct {
	From time.Time
	For  time.Duration
}

// coreDays keeps something for each counted day: 0 is the time before the
// clock-start, k the k-th counted day.
type coreDays[T any] struct {
	// Last is the last day of a report as of the last heartbeat. What is
	// kept under a later day is part of it (countedBlocks).
	Last int
	Days map[int]*T
}

// at is what is kept for the day of the record being fed.
func (d *coreDays[T]) at(c Clock) *T {
	_, day := countedBlock(c)
	if d.Days == nil {
		d.Days = map[int]*T{}
	}
	v := d.Days[day]
	if v == nil {
		v = new(T)
		d.Days[day] = v
	}
	return v
}

// seen notes the last day of a report, at a heartbeat.
func (d *coreDays[T]) seen(c Clock) { _, d.Last = countedBlocks(c) }

// of is what a report of a day reads, in the days' order: what is kept
// for that day and, for the last day, under the later ones.
func (d *coreDays[T]) of(day int) []*T {
	var out []*T
	for _, k := range slices.Sorted(maps.Keys(d.Days)) {
		if k == day || day == d.Last && k > day {
			out = append(out, d.Days[k])
		}
	}
	return out
}

// The kinds of recovery time, in the order of the report's table.
var coreTimeKinds = []string{"recovery", "switch", "failback", "restart-recovery", "reboot-recovery"}

// coreTimes keeps the recovery times that the judge and its machines
// measure, whether they reach a bound or not: per kind and day, how many,
// and how many of each whole second.
type coreTimes struct {
	s coreDays[coreTimesDay]
}

// coreTimesDay is the recovery times of one day, by kind.
type coreTimesDay struct {
	Kinds map[string]*coreTimesKind
}

// coreTimesKind is the times of one kind: their count by whole seconds.
type coreTimesKind struct {
	N       int
	Seconds map[int]int
}

func newCoreTimes() *coreTimes { return &coreTimes{} }

func (*coreTimes) name() string { return "core-times" }

func (m *coreTimes) feed(e judgeEnv, r Record) {
	if r.Sample != nil {
		m.s.seen(e.clock())
	}
}

func (*coreTimes) clockStart(judgeEnv, time.Time) {}

func (m *coreTimes) state() any { return &m.s }

// add keeps one time under the day that the clock shows.
func (m *coreTimes) add(c Clock, kind string, d time.Duration) {
	day := m.s.at(c)
	if day.Kinds == nil {
		day.Kinds = map[string]*coreTimesKind{}
	}
	k := day.Kinds[kind]
	if k == nil {
		k = &coreTimesKind{Seconds: map[int]int{}}
		day.Kinds[kind] = k
	}
	k.N++
	k.Seconds[int(d/time.Second)]++
}

// tables is the table of the recovery times of a day: for each kind how
// many there were, the longest and the 99th percentile, in whole seconds.
func (m *coreTimes) tables(day int) []Table {
	t := Table{Title: "Recovery times", Head: []string{"Kind", "Count", "Max s", "p99 s"}}
	for _, kind := range coreTimeKinds {
		n, seconds := 0, map[int]int{}
		for _, d := range m.s.of(day) {
			if k := d.Kinds[kind]; k != nil {
				n += k.N
				for s, c := range k.Seconds {
					seconds[s] += c
				}
			}
		}
		row := []string{kind, strconv.Itoa(n), "-", "-"}
		if n > 0 {
			sorted := slices.Sorted(maps.Keys(seconds))
			row[2] = strconv.Itoa(sorted[len(sorted)-1])
			rank, below := int(math.Ceil(0.99*float64(n))), 0
			for _, s := range sorted {
				if below += seconds[s]; below >= rank {
					row[3] = strconv.Itoa(s)
					break
				}
			}
		}
		t.Rows = append(t.Rows, row)
	}
	return []Table{t}
}
