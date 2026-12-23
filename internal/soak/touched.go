package soak

import (
	"slices"
	"time"
)

// touchedSecond is the second of its minute on which every operation of the
// scheduler starts, and nothing else of the timetable does but snapshot,
// which is no operation.
const touchedSecond = 30 * time.Second

// Touched says which streams the operations of the timetable touch that
// start in [from, to): the streams of their rows, sorted, those of an active
// row only. every is true when storm is among them, which touches them all.
// A row without streams adds nothing: config-put and reload change nothing,
// and runtime-churn touches only streams that no player row plays.
//
// Each cadence and each offset is divided by speed, as the scheduler runs
// them. An operation that was held is not where the timetable has it, and
// not here.
func Touched(p Plan, from, to time.Time, speed float64) (streams []string, every bool) {
	if speed <= 0 {
		speed = 1
	}
	for _, c := range Timetable() {
		if c.Offset%time.Minute != touchedSecond {
			continue
		}
		row, ok := RowByID(c.Row)
		if !ok || row.Kind != RowSchedule || !p.Active(row) {
			continue
		}
		scaled := func(d time.Duration) time.Duration { return max(time.Duration(float64(d)/speed), 1) }
		if !touchedFirst(from, scaled(c.Every), scaled(c.Offset)).Before(to) {
			continue
		}
		every = every || c.Row == "storm"
		streams = append(streams, row.Streams...)
	}
	slices.Sort(streams)
	return slices.Compact(streams), every
}

// touchedFirst is the first time not before from that is a multiple of
// every, counted from midnight UTC of 1970-01-01, plus offset.
func touchedFirst(from time.Time, every, offset time.Duration) time.Time {
	since := from.UnixNano() - int64(offset)
	n := since / int64(every)
	if since > 0 && since%int64(every) != 0 {
		n++
	}
	return time.Unix(0, n*int64(every)+int64(offset)).UTC()
}
