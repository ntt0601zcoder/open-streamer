package soak

import (
	"slices"
	"time"
)

// judgeEnv is what a rule sees of the judge: the plan, the clock, the
// windows and the findings, as of the record being fed. The Judge is the one
// implementation outside tests.
type judgeEnv interface {
	plan() Plan
	clock() Clock

	// excused reports whether a window that excuses bound is open at a time:
	// a planned window of stream, for the bounds of PlannedExcused (stream ""
	// means a planned window of any stream); the planned restart's window,
	// for those of RecoveryExcused; a pause's recovery window, for those of
	// PauseExcused. For webhook-missing and webhook-dropped the last two
	// reach at least 120 s past the server's new start or the pause's end,
	// so a caller adds nothing.
	excused(bound, stream string, at time.Time) bool
	// spanExcused is the span rule: whether [from, to) overlaps a planned
	// window of stream ("": of any), a planned restart's window, a pause or
	// its recovery window, among those that are open or ended in the last
	// four hours.
	spanExcused(stream string, from, to time.Time) bool
	// spanOutside is how much of [from, to) lies outside the union of those
	// windows.
	spanOutside(stream string, from, to time.Time) time.Duration
	// restartClosed is when the last planned restart's window closed; false
	// when none has. The window of a mark that no restart followed is none.
	restartClosed() (at time.Time, ok bool)
	// grown are the growth bounds that were computed for a server process,
	// from the machines that are a grower.
	grown(boot string, start float64) []string

	// file opens or updates the finding of a bound on a row, one for each
	// FindingID: it grades value with the bound, sets Calibration, Review
	// and Why, applies the grade marks, and stops the clock when it must.
	// Within one ID the severity only rises: a lower one updates End and
	// Count and leaves Severity and Value. A value graded none opens
	// nothing, changes nothing and returns nil. A grade mark has the last
	// word.
	file(bound, row string, start time.Time, value float64) *Finding
	// fileAs is file with a severity that the table cannot give: file is
	// fileAs with the bound's Grade of value.
	fileAs(bound, row string, start time.Time, value float64, sev Severity) *Finding
}

// machine is one rule of the judge, or a few that share their state. It
// takes every time from the records, never from the wall clock, and keeps
// no sample.
type machine interface {
	// name is its key in the checkpoint, unique among the machines.
	name() string
	feed(e judgeEnv, r Record)
	// clockStart is the run's clock-start, called before the mark is fed,
	// when e.clock() already starts at it: open episodes close, and the
	// counts of 24 hours start again.
	clockStart(e judgeEnv, at time.Time)
	// state is a pointer to its JSON state, which the checkpoint writes and
	// reads.
	state() any
	// tables are its part of the report of one day: 0 is everything before
	// clock-start, k the k-th counted day.
	tables(day int) []Table
}

// grower is a machine that can answer judgeEnv.grown: the growth lane's.
type grower interface {
	grown(boot string, start float64) []string
}

// Table is one table of a report.
type Table struct {
	Title string
	Head  []string
	Rows  [][]string
}

// newMachines are the machines of a fresh judge, in the order they are fed:
// the core first, since the others ask for its clock and its windows.
func newMachines(p Plan) []machine {
	return slices.Concat(
		coreMachines(p), growthMachines(p), ruleMachines(p), opLeakMachines(p), checkMachines(p), evidenceMachines(p),
	)
}

// dayLength is the length of a counted day.
const dayLength = 24 * time.Hour

// heartbeatTime is the heartbeat time of the record that c was just fed: the
// counted time and the starved time, without the pauses. It starts again at
// the clock-start, as the counted time does.
func heartbeatTime(c Clock) time.Duration { return c.Counted + c.Starved }

// dayCount counts the rises of one key: those of the last 24 hours of
// heartbeat time, which the bounds "per 24 h" grade, and all of them since
// the clock-start. The rises that a window excused are counted apart, for
// the report. The zero value is ready, and it is part of a machine's state.
type dayCount struct {
	Last    []dayRise // the counted rises of the last 24 h, oldest first
	Total   float64   // the counted rises
	Excused float64
}

// dayRise is one rise, and the heartbeat time it was seen at.
type dayRise struct {
	Beat time.Duration
	N    float64
}

// add counts a rise of n at a heartbeat time, and returns the sum of the
// last 24 hours with it. An excused rise is kept apart and leaves the sum.
func (d *dayCount) add(beat time.Duration, n float64, excused bool) float64 {
	if excused {
		d.Excused += n
		return d.sum(beat)
	}
	d.Total += n
	d.Last = append(d.Last, dayRise{Beat: beat, N: n})
	return d.sum(beat)
}

// sum is the sum of the counted rises in the 24 hours before a heartbeat
// time. It drops the older ones.
func (d *dayCount) sum(beat time.Duration) float64 {
	old := 0
	for old < len(d.Last) && beat-d.Last[old].Beat >= dayLength {
		old++
	}
	d.Last = d.Last[old:]
	total := 0.0
	for _, r := range d.Last {
		total += r.N
	}
	return total
}

// clockStart starts every count again at 0.
func (d *dayCount) clockStart() { *d = dayCount{} }

// The last hour and the last day of a report are blocks of their own from
// this length on, and part of the one before below it.
const (
	lastHourMin = 10 * time.Minute
	lastDayMin  = 2 * time.Hour
)

// countedBlock is the block that the record c was just fed falls in: the
// counted hour, from 0, and the counted day, from 1, or 0 before the
// clock-start.
func countedBlock(c Clock) (hour, dayNo int) {
	hour = int(c.Counted / time.Hour)
	if c.Start.IsZero() {
		return hour, 0
	}
	return hour, hour/24 + 1
}

// countedBlocks are how many counted hours a report has, and its last
// counted day, 0 before the clock-start. A last hour under 10 minutes and a
// last day under 2 hours are part of the one before: what a machine keeps
// under a later index belongs to the last one. There is always one hour.
func countedBlocks(c Clock) (hours, dayNo int) {
	hours = blocks(c.Counted, time.Hour, lastHourMin)
	if c.Start.IsZero() {
		return hours, 0
	}
	return hours, blocks(c.Counted, dayLength, lastDayMin)
}

// blocks is how many blocks of a size d has, its last one at least least
// long unless it is the only one.
func blocks(d, size, least time.Duration) int {
	n := int(d / size)
	if n == 0 || d%size >= least {
		n++
	}
	return n
}
