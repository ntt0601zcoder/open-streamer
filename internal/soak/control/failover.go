package control

import (
	"context"
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// What a failover is made of. A speed divides the pause alone.
const (
	schedPrimary  = "src-fo"         // the source of the first input of s-fo
	schedFailover = "s-fo"           // the stream with a backup input
	schedPause    = 3 * time.Minute  // the primary stays down this long
	schedManual   = 45 * time.Second // the part of the window that the manual switch has
	schedPinFor   = 20 * time.Second // a pin is read this long after its request
	schedSwitchIn = 10 * time.Second // a manual switch is made, and unmade, within this
	schedLetGoIn  = 5 * time.Second  // the release of a pin that outlives the run takes this long at most
)

// failover pauses the primary of s-fo and records each change of the
// stream's active input, until the stream is back on its first input. Then
// it pins the backup by hand, and clears the pin.
func (s *Scheduler) failover(op *schedOp) {
	pause, back := s.scaled(schedPause), schedBound("failback")
	before := s.unpinned(op)
	begin := s.clock.Now()
	s.planned(op, op.row.Streams, pause+back+schedManual)
	source := s.perturb(op, func() error { return s.o.Sources.Pause(schedPrimary, pause) })
	st, ok := s.follow(op, before, begin.Add(pause), op.window)
	source.wait(op.ctx)
	// A fail-back that passed its cap leaves no time for the manual part.
	if ok && !s.clock.Now().After(begin.Add(pause+back)) {
		s.manual(op, st)
	}
}

// unpinned is the active input of s-fo, before its primary is stopped; 0
// when the status cannot be read. A pin that an earlier operation could not
// release would keep the stream from every switch: it is released first, in
// a planned window of its own, as that of the row opens with the stop.
func (s *Scheduler) unpinned(op *schedOp) int {
	st, err := s.o.Viewer.StreamStatus(op.ctx, schedFailover)
	if err == nil && st.Pinned >= 0 {
		s.planned(op, []string{schedFailover}, schedBound("recovery"))
		st = s.release(op, st)
	}
	if err != nil || st.Active < 0 {
		return 0
	}
	return st.Active
}

// follow reads the status of s-fo once a second and records each change of
// its active input, from the one it had before. It returns the status that
// showed the first input active at or after since, and true; or false at
// until, or when the run ends. A status without an active input is no
// change: the stream is between two.
func (s *Scheduler) follow(op *schedOp, active int, since, until time.Time) (soak.StreamState, bool) {
	for s.clock.Now().Before(until) {
		if s.clock.Sleep(op.ctx, schedPoll) != nil {
			break
		}
		st, err := s.o.Viewer.StreamStatus(op.ctx, schedFailover)
		if err != nil || st.Active < 0 {
			continue
		}
		if st.Active != active {
			active = st.Active
			s.event(op, soak.Event{Row: op.row.ID, Kind: "active-input", Streams: []string{schedFailover}, Value: float64(active)})
		}
		if active == 0 && !s.clock.Now().Before(since) {
			return st, true
		}
	}
	return soak.StreamState{}, false
}

// manual pins the backup input of s-fo, which the server must keep though
// the first input is back, then activates the first input, which clears
// the pin. Neither may rebuild the stream: was is its status before. No
// change of the active input is recorded here, so that the judge reads
// none of them as a switch or a fail-back. Whatever comes of the pin, and
// though the run ends meanwhile, its release is asked for.
func (s *Scheduler) manual(op *schedOp, was soak.StreamState) {
	streams := []string{schedFailover}
	asked := s.clock.Now()
	_, err := s.o.Editor.Activate(op.ctx, schedFailover, 1)
	if err != nil {
		s.edit(op, streams, "pinned", schedKind(err))
	} else {
		// The reading that counts is the one after the pin's time.
		_, _ = s.await(op, func(st soak.StreamState) bool { return st.Active == 1 })
		_ = s.sleepUntil(op.ctx, asked.Add(schedPinFor)) // of a run that ended nothing below is recorded
		st, err := s.o.Viewer.StreamStatus(op.ctx, schedFailover)
		got := "other"
		switch {
		case err != nil:
			got = schedKind(err)
		case st.Generation != was.Generation || st.Rebuilds != was.Rebuilds:
			got = "rebuild"
		case st.Active == 1 && st.Pinned == 1:
			got = "pinned"
		case st.Active == 0:
			got = "failback" // the pin did not hold
		}
		s.edit(op, streams, "pinned", got)
	}
	s.release(op, was)
}

// release activates the first input of s-fo, which clears its pin, records
// what came of it, and returns the last status read; was is the one before.
func (s *Scheduler) release(op *schedOp, was soak.StreamState) soak.StreamState {
	streams := []string{schedFailover}
	if _, err := s.o.Editor.Activate(op.ctx, schedFailover, 0); err != nil {
		s.edit(op, streams, "cleared", schedKind(err))
		s.letGo(op.ctx) // the run ended, or the server refused it
		return was
	}
	st, err := s.await(op, func(st soak.StreamState) bool { return st.Active == 0 && st.Pinned < 0 })
	got := "other"
	switch {
	case err != nil:
		got = schedKind(err)
	case st.Generation != was.Generation || st.Rebuilds != was.Rebuilds:
		got = "rebuild"
	case st.Active == 0 && st.Pinned < 0:
		got = "cleared"
	case st.Pinned >= 0:
		got = "pinned"
	}
	s.edit(op, streams, "cleared", got)
	return st
}

// letGo asks for the release of a pin once, also when ctx has ended: the
// server keeps a pin as long as the generation, and no later run would
// expect it.
func (s *Scheduler) letGo(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), schedLetGoIn)
	defer cancel()
	_, _ = s.o.Editor.Activate(ctx, schedFailover, 0) // one that fails is the next failover's to release
}

// letGoLeft releases a pin that a run before this one left behind, as a
// tool that was killed does.
func (s *Scheduler) letGoLeft(ctx context.Context) {
	if !slices.Contains(s.o.Plan.Streams, schedFailover) {
		return
	}
	if st, err := s.o.Viewer.StreamStatus(ctx, schedFailover); err == nil && st.Pinned >= 0 {
		s.letGo(ctx)
	}
}

// await reads the status of s-fo once a second until it is as asked, for
// 10 s at most, and returns the last reading.
func (s *Scheduler) await(op *schedOp, asked func(soak.StreamState) bool) (st soak.StreamState, err error) {
	for until := s.clock.Now().Add(schedSwitchIn); s.clock.Now().Before(until); {
		if err = s.clock.Sleep(op.ctx, schedPoll); err != nil {
			return st, err
		}
		if st, err = s.o.Viewer.StreamStatus(op.ctx, schedFailover); err == nil && asked(st) {
			break
		}
	}
	return st, err
}
