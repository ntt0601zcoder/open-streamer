package soak

import "time"

// Roller makes the hourly rollups of the growth series, and holds one open
// hour for each key. Its JSON, the open hours included, is part of the
// judge's checkpoint.
type Roller struct{}

// NewRoller returns a roller with no open hour.
func NewRoller() *Roller { panic(errPending) } // Task 4c

// Add adds one value of a key, and returns the hours that it closed.
func (r *Roller) Add(key string, at time.Time, v float64) []Rollup { panic(errPending) } // Task 4c
