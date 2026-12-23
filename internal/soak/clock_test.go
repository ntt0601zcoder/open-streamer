package soak

import "testing"

func TestClockPending(t *testing.T) {
	c := &ClockState{}
	requirePending(t, map[string]func(){
		"NewClockState": func() { NewClockState() },
		"Feed":          func() { c.Feed(mark("run-start", t0)) },
		"Stop":          func() { c.Stop("x") },
		"Unstop":        func() { c.Unstop("x") },
		"Result":        func() { c.Result() },
		"PauseBetween":  func() { PauseBetween(heartbeat(t0), heartbeat(t0)) },
	})
}
