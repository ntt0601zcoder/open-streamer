package media

import "time"

// MaxAnchorLead bounds how far past the source's own timing an epoch's wall
// is pushed to keep it from overlapping the previous epoch, and how far past
// its arrival a new input's first epoch may start before it drops its start
// instead (see clock.Epoch). A Clock's drift limit (clock.Options.MaxDrift) must exceed it; a smaller
// non-zero limit is raised to twice MaxAnchorLead.
const MaxAnchorLead = time.Second

// Anchor maps one epoch's stream time to wallclock: stream time Start (90 kHz
// ticks) is presented at Wall, the epoch's effective wall (see clock.Epoch).
type Anchor struct {
	Epoch uint32
	Start int64
	Wall  time.Time
}
