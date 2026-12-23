package control

import "sync"

// Gate is what the scheduler and the run's own rows ask before they start
// anything: it is closed from the first sign of a pause until the judge has
// seen the end of the recovery that follows, and through every other
// recovery window that the judge has open.
//
// The judge reads the ledger behind the process that writes it. So the
// writer closes the gate itself, with Pause, and only what the judge read of
// this process can open it again. A nil Gate is always open.
type Gate struct {
	mu         sync.Mutex
	paused     bool  // a Pause that no heartbeat has answered yet
	mono       int64 // the heartbeat that would answer it
	recovering bool  // what the judge said last
}

// NewGate returns an open gate.
func NewGate() *Gate { return &Gate{} }

// Pause closes the gate at once, until the judge has read a heartbeat of
// this process at or after mono, a heartbeat's Mono. It is called with 0 by
// a start that wrote a resume mark, and with the Mono of a heartbeat that
// ends a pause.
func (g *Gate) Pause(mono int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !g.paused || mono > g.mono {
		g.mono = mono
	}
	g.paused = true
}

// Judged tells the gate, after each reading of the ledger, how far the live
// judge is: whether it has read this process's start mark, the Mono of the
// last heartbeat that it read, and whether it has a recovery window open.
//
// Mono starts again with each process, so while own is false mono is another
// process's and opens nothing. For the same reason mono must be a heartbeat
// that came after the start mark: -1 when the judge has read the mark and no
// heartbeat since.
func (g *Gate) Judged(own bool, mono int64, recovering bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.recovering = recovering
	if own && mono >= g.mono {
		g.paused = false
	}
}

// Closed reports whether nothing may start now.
func (g *Gate) Closed() bool {
	if g == nil {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.paused || g.recovering
}
