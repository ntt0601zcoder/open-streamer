//go:build !race

package logging

// raceEnabled reports whether the race detector slows the tests down.
const raceEnabled = false
