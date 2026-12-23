package soak

import (
	"maps"
	"slices"
	"time"
)

// Roller makes the hourly rollups of the growth series, and holds one open
// hour for each key. Its JSON, the open hours included, is part of the
// judge's checkpoint, and its fields are exported for that alone. The zero
// value has no open hour.
type Roller struct {
	Hour time.Time            // the open hour, the same for every key
	Open map[string][]float64 // its values, by key
}

// NewRoller returns a roller with no open hour.
func NewRoller() *Roller { return &Roller{} }

// Add adds one value of a key, and returns the hours that it closed, sorted
// by key. The first value of an hour closes the hour before for every key
// and not for its own alone: a process that has ended sends no more values,
// and its last hour must be neither lost nor kept. So a caller goes by the
// Key of each. A value from before the open hour, when the wall clock was set
// back, counts in the open one.
func (r *Roller) Add(key string, at time.Time, v float64) []Rollup {
	var closed []Rollup
	if hour := at.UTC().Truncate(time.Hour); r.Open == nil || hour.After(r.Hour) {
		for _, k := range slices.Sorted(maps.Keys(r.Open)) {
			closed = append(closed, rollupOf(r.Hour, k, r.Open[k]))
		}
		r.Hour, r.Open = hour, map[string][]float64{}
	}
	r.Open[key] = append(r.Open[key], v)
	return closed
}

// rollupOf is the rollup of an hour's values, at least one, which it sorts.
func rollupOf(hour time.Time, key string, values []float64) Rollup {
	slices.Sort(values)
	n := len(values)
	return Rollup{
		Hour: hour, Key: key, N: n,
		Min: values[0], Median: (values[(n-1)/2] + values[n/2]) / 2, Max: values[n-1],
	}
}
