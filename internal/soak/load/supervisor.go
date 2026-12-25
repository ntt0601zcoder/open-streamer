package load

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// restartAfter is how long an ended source, or one that did not start, waits
// for its next start.
const restartAfter = 5 * time.Second

// Supervisor keeps a set of specs running. Each has a goroutine of its own,
// which alone starts and stops it.
type Supervisor struct {
	ctx   context.Context // the run's, which its goroutines end with
	r     Runner
	rec   func(soak.Record)
	units map[string]*unit
	wg    sync.WaitGroup

	mu    sync.Mutex
	extra map[string]bool // the names that RunFor runs
}

// unit is one supervised spec. Its goroutine owns p and ended.
type unit struct {
	spec  Spec
	ops   chan func()
	p     Proc          // nil: it does not run
	ended chan struct{} // closed when p has ended; nil without p
}

// Supervise starts specs, or adopts them, and starts one that ends again
// after 5 s, until ctx ends. Then it stops those that are not detached; the
// detached ones run on under Docker.
//
// rec gets a source-start event for each start (Got "adopted" or "started",
// Value its StartedAt) and a source-exit for each that ended by itself: a
// stop by Pause or Toggle is none, its operation being an event already. Both
// name the streams that the container feeds. The Mono of the events is rec's
// to set. rec may be called from several goroutines at once.
func Supervise(ctx context.Context, r Runner, specs []Spec, rec func(soak.Record)) *Supervisor {
	s := &Supervisor{ctx: ctx, r: r, rec: rec, units: map[string]*unit{}, extra: map[string]bool{}}
	for _, spec := range specs {
		s.units[spec.Name] = &unit{spec: spec, ops: make(chan func())}
	}
	for _, u := range s.units {
		s.wg.Add(1)
		go func() {
			defer s.wg.Done()
			s.keep(u)
		}()
	}
	return s
}

// Wait returns once ctx has ended and what ends with it has ended: every
// attached spec, and under Host the detached ones too.
func (s *Supervisor) Wait() { s.wg.Wait() }

// keep runs u until ctx ends.
func (s *Supervisor) keep(u *unit) {
	retry := time.NewTimer(0)
	defer retry.Stop()
	for {
		select {
		case <-s.ctx.Done():
			s.leave(u)
			return
		case op := <-u.ops:
			op()
			if u.p == nil {
				retry.Reset(restartAfter)
			}
		case <-u.ended:
			if s.ctx.Err() != nil {
				continue // it ended with ctx
			}
			u.p, u.ended = nil, nil
			s.event(u.spec.Name, "source-exit", "", 0)
			retry.Reset(restartAfter)
		case <-retry.C:
			// An operation may have started it already.
			if u.p == nil && s.start(u) != nil {
				retry.Reset(restartAfter)
			}
		}
	}
}

// start starts u and records it.
func (s *Supervisor) start(u *unit) error {
	p, err := s.r.Start(s.ctx, u.spec)
	if err != nil {
		return err
	}
	u.p, u.ended = p, endOf(p)
	s.started(u.spec.Name, p)
	return nil
}

// endOf is closed once p has ended.
func endOf(p Proc) chan struct{} {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_ = p.Wait()
	}()
	return ended
}

// halt stops u, which may have ended already.
func (s *Supervisor) halt(u *unit) error {
	if u.p == nil {
		return nil
	}
	if err := u.p.Stop(s.ctx); err != nil {
		return err
	}
	u.p, u.ended = nil, nil
	return nil
}

// leave ends u with the run. A detached one is not stopped: its Proc ends
// with ctx, and the program with it when it has no container to run on in.
func (s *Supervisor) leave(u *unit) {
	switch {
	case u.p == nil:
	case u.spec.Detach:
		<-u.ended
	default:
		stopAfter(s.ctx, u.p)
	}
}

// stopAfter stops p although ctx has ended.
func stopAfter(ctx context.Context, p Proc) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stopLimit)
	defer cancel()
	_ = p.Stop(ctx)
}

func (s *Supervisor) started(name string, p Proc) {
	got := "started"
	if p.Adopted() {
		got = "adopted"
	}
	s.event(name, "source-start", got, float64(p.StartedAt().UnixMilli())/1000)
}

func (s *Supervisor) event(name string, kind soak.EventKind, got string, value float64) {
	row, streams := feeds(name)
	s.rec(soak.Record{Kind: "event", Event: &soak.Event{
		At: time.Now(), Row: row, Kind: kind, Streams: streams, Got: got, Value: value,
	}})
}

// sleep waits until at, or for the end of the run.
func (s *Supervisor) sleep(at time.Time) error {
	t := time.NewTimer(time.Until(at))
	defer t.Stop()
	select {
	case <-s.ctx.Done():
		return s.ctx.Err()
	case <-t.C:
		return nil
	}
}

// do runs op on the goroutine of a supervised spec and returns its error.
func (s *Supervisor) do(name string, op func(u *unit) error) error {
	u := s.units[name]
	if u == nil {
		return fmt.Errorf("load: no source is named %q", name)
	}
	res := make(chan error, 1)
	select {
	case u.ops <- func() { res <- op(u) }:
		return <-res
	case <-s.ctx.Done():
		return s.ctx.Err()
	}
}

// Pause is a planned stop: it stops a source, waits d, starts it again and
// returns. When that start fails the error is returned, and the Supervisor
// goes on trying. With the end of the run it returns at once, the source
// stopped: the next run starts it.
func (s *Supervisor) Pause(name string, d time.Duration) error {
	return s.do(name, func(u *unit) error {
		if err := s.halt(u); err != nil {
			return err
		}
		if err := s.sleep(time.Now().Add(d)); err != nil {
			return err
		}
		return s.start(u)
	})
}

// Toggle is a planned flapping: it stops a source, and starts it again after
// every, and so on every other every for total, and returns with the source
// started. A total of fewer than two of them stops it once.
func (s *Supervisor) Toggle(name string, every, total time.Duration) error {
	if every <= 0 {
		return errors.New("load: toggle: no time between two steps")
	}
	return s.do(name, func(u *unit) error {
		begin := time.Now()
		for n := time.Duration(0); n == 0 || (n+2)*every <= total; n += 2 {
			if err := s.halt(u); err != nil {
				return err
			}
			if err := s.sleep(begin.Add((n + 1) * every)); err != nil {
				return err
			}
			if err := s.start(u); err != nil {
				return err
			}
			if err := s.sleep(begin.Add((n + 2) * every)); err != nil {
				return err
			}
		}
		return nil
	})
}

// RunFor runs a publisher for d, stops it and returns. One that ends before
// is an error and a source-exit, and is not started again. A name runs once
// at a time.
func (s *Supervisor) RunFor(spec Spec, d time.Duration) error {
	s.mu.Lock()
	busy := s.extra[spec.Name] || s.units[spec.Name] != nil
	if !busy {
		s.extra[spec.Name] = true
	}
	s.mu.Unlock()
	if busy {
		return fmt.Errorf("load: %s runs already", spec.Name)
	}
	defer func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.extra, spec.Name)
	}()
	p, err := s.r.Start(s.ctx, spec)
	if err != nil {
		return err
	}
	s.started(spec.Name, p)
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-s.ctx.Done():
	case <-timer.C:
		return p.Stop(s.ctx)
	case <-endOf(p):
	}
	if s.ctx.Err() != nil {
		stopAfter(s.ctx, p)
		return s.ctx.Err()
	}
	s.event(spec.Name, "source-exit", "", 0)
	return fmt.Errorf("load: %s ended before its time", spec.Name)
}
