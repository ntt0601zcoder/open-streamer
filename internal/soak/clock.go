package soak

import "time"

// Span is a time that the clock did not count, and why: "gap", "suspend",
// "reboot" or "resume".
type Span struct {
	From, To time.Time
	Why      string
}

// Clock is what the clock of a run shows.
type Clock struct {
	Version string
	Start   time.Time // the run's clock-start; zero before it, while Counted runs from the run-start
	// Counted is the heartbeat time without the starved minutes, and Starved
	// is those. Paused is in neither. LongestUptime is the longest life of
	// one server process, in heartbeat time.
	Counted, LongestUptime, Paused, Starved time.Duration
	// The process of LongestUptime: its Boot and its Server.Start.
	LongestBoot  string
	LongestStart float64
	Pauses       []Span
	Stopped      bool
	StoppedBy    []string // the IDs of the findings that stop it
	Done         bool
}

// ClockState is the clock while it is fed. Its JSON is part of the judge's
// checkpoint.
type ClockState struct{}

// NewClockState returns a clock that has read nothing.
func NewClockState() *ClockState { panic(errPending) } // Task 4c

// Feed reads the heartbeats and the marks, and skips every other record. A
// resume mark opens a pause from the last heartbeat.
func (c *ClockState) Feed(r Record) { panic(errPending) } // Task 4c

// Stop stops the clock for a finding.
func (c *ClockState) Stop(findingID string) { panic(errPending) } // Task 4c

// Unstop takes a finding back, as if it had never stopped the clock.
func (c *ClockState) Unstop(findingID string) { panic(errPending) } // Task 4c

// Result is what the clock shows now.
func (c *ClockState) Result() Clock { panic(errPending) } // Task 4c

// PauseBetween is the clock's rule for two heartbeats in a row of one ossoak
// process: whether the time between them is a pause, and why: "gap",
// "suspend" or "reboot". Across a resume mark it says nothing, since Mono
// starts again there: the mark itself is the pause.
func PauseBetween(prev, cur Sample) (why string, paused bool) { panic(errPending) } // Task 4c
