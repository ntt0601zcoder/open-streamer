package stream

import (
	"errors"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// ErrDisabled is Restart's error for a stream that its document disables.
var ErrDisabled = errors.New("stream: disabled")

// restartOperator is the reason of a restart that an operator asked for, in
// stream.restarted and openstreamer_stream_restarts_total.
const restartOperator = "operator"

// Restart asks for the running generation to end and to be built again from
// the same spec: the inputs are opened again, the transcoder is a new one,
// and the generation number rises. It never blocks and does not wait for the
// new generation. During a backoff the next build starts at once.
//
// Calls add up to one restart until the Run goroutine takes it. A build that
// has not begun yet serves the calls made before it, uncounted: what they
// ask for is what it does. So calls made together are one restart, or two
// when one of them comes while the new generation is being built.
//
// It is ErrNotRunning once the supervisor has stopped.
func (s *Supervisor) Restart() error {
	s.box.Lock()
	closed := s.box.closed
	s.box.restart = !closed
	s.box.Unlock()
	if closed {
		return ErrNotRunning
	}
	s.wake()
	return nil
}

// takeRestart reports whether a restart was asked for, and clears it.
func (s *Supervisor) takeRestart() bool {
	s.box.Lock()
	defer s.box.Unlock()
	asked := s.box.restart
	s.box.restart = false
	return asked
}

// restarted counts, publishes and logs a restart that an operator asked
// for, as it begins. As a rebuild for an edit, it clears the last error.
// Run goroutine only.
func (s *Supervisor) restarted() {
	s.mu.Lock()
	s.operator++
	s.lastErr, s.lastErrAt = "", time.Time{}
	s.mu.Unlock()
	events.StreamRestarted.Publish(s.env.Events, s.name, events.Restarted{Reason: restartOperator})
	s.log.Info("stream: restarting", "reason", restartOperator, "generation", s.gens)
}

// Restart is Supervisor.Restart of the stream name, configured or runtime.
// The errors are ErrClosed once Run's context has ended, ErrNoStream,
// ErrDisabled, and ErrNotRunning for a stream that was left stopped because
// it cannot run: an edit tries such a stream again (ReplaceSet).
func (m *Manager) Restart(name string) error {
	if m.ctx.Err() != nil {
		return ErrClosed
	}
	e := (*m.streams.Load())[name]
	switch {
	case e == nil:
		return ErrNoStream
	case e.sp.Disabled:
		return ErrDisabled
	case e.sup == nil:
		return ErrNotRunning
	}
	return e.sup.Restart()
}
