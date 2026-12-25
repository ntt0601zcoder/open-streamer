package control

import (
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// What a storm and a flap are made of. A speed divides the hold, and the
// flap's period and length.
const (
	schedStormHold   = 2 * time.Second  // each short session of a storm is read this long
	schedStormSpan   = 60 * time.Second // its sessions start and end within this, and the hold
	schedStormBursts = 30               // short sessions for each protocol
	schedFlapEvery   = 10 * time.Second // the primary stops or starts this often
	schedFlapFor     = 2 * time.Minute  // for this long
)

// storm makes every long-lived player reconnect at once, beside the short
// sessions of a burst, in one planned window of every stream.
func (s *Scheduler) storm(op *schedOp) {
	hold := s.scaled(schedStormHold)
	streams := slices.Clone(s.o.Plan.Streams)
	slices.Sort(streams)
	s.planned(op, streams, schedStormSpan+hold)
	s.o.Players.DropAll()
	ok, _ := s.o.Players.Burst(op.ctx, schedStormBursts, hold)
	s.event(op, soak.Event{Row: op.row.ID, Kind: "storm", Value: float64(ok)})
	got := "ok"
	if ok == 0 {
		got = "failed" // not one session of the burst played
	}
	s.edit(op, nil, "ok", got)
}

// flap stops and starts the primary of s-fo for two minutes, and records
// each change of the stream's active input until it is the first one again.
func (s *Scheduler) flap(op *schedOp) {
	every, total := s.scaled(schedFlapEvery), s.scaled(schedFlapFor)
	before := s.unpinned(op)
	begin := s.clock.Now()
	s.planned(op, op.row.Streams, total+schedBound("failback"))
	source := s.perturb(op, func() error { return s.o.Sources.Toggle(schedPrimary, every, total) })
	s.follow(op, before, begin.Add(total), op.window)
	source.wait(op.ctx)
}
