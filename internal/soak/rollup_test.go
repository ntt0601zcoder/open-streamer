package soak

import "testing"

func TestRollupPending(t *testing.T) {
	requirePending(t, map[string]func(){
		"NewRoller": func() { NewRoller() },
		"Add":       func() { (&Roller{}).Add("tool/rss", t0, 1) },
	})
}
