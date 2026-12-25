package stream

import (
	"context"
	"errors"
	"fmt"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
)

// The errors of ActivateInput.
var (
	ErrNoStream   = errors.New("stream: no such stream")
	ErrNotRunning = errors.New("stream: not running")
	ErrNoInput    = errors.New("stream: no such input")
)

// The states of an Activation.
const (
	activationActive    = "active"    // the input was active already; the pin holds
	activationSwitching = "switching" // the switch waits for the input's next key
)

// Activation is ActivateInput's answer.
type Activation struct {
	Stream string `json:"stream"`
	Input  int    `json:"input"`
	State  string `json:"state"` // "active" or "switching"
	// PinnedInput is the pin once the request was taken: the input, or -1
	// for input 0 when it was already active.
	PinnedInput int `json:"pinned_input"`
}

// ActivateInput makes input index of the running generation the active
// input at its next key and pins it (pipeline.Pipeline.Activate): no
// rebuild, and the transcoder goes on (Invariant 3). The pin lasts as long
// as the generation, or until the input fails. The errors are
// ErrNotRunning between generations and once the supervisor has stopped,
// ErrNoInput, and ctx's.
func (s *Supervisor) ActivateInput(ctx context.Context, index int) (Activation, error) {
	s.mu.Lock()
	g := s.cur
	s.mu.Unlock()
	s.box.Lock()
	closed := s.box.closed
	s.box.Unlock()
	if g == nil || closed {
		return Activation{}, ErrNotRunning
	}
	already, err := g.pipe.Activate(ctx, index)
	switch {
	case errors.Is(err, pipeline.ErrNoInput):
		return Activation{}, ErrNoInput
	case errors.Is(err, pipeline.ErrNotRunning):
		return Activation{}, ErrNotRunning
	case err != nil:
		return Activation{}, fmt.Errorf("stream: activate input: %w", err)
	}
	act := Activation{Stream: s.name, Input: index, State: activationSwitching, PinnedInput: index}
	if already {
		act.State = activationActive
		if index == 0 {
			act.PinnedInput = -1 // nothing ranks above input 0: the pipeline holds no pin
		}
	}
	return act, nil
}

// ActivateInput is Supervisor.ActivateInput of the stream name, configured
// or runtime. The errors are ErrClosed once Run's context has ended,
// ErrNoStream, ErrNoInput for an index the stream's inputs do not have,
// ErrNotRunning for a stream without a supervisor (disabled, or left
// stopped) or between generations, and ctx's.
func (m *Manager) ActivateInput(ctx context.Context, name string, index int) (Activation, error) {
	if m.ctx.Err() != nil {
		return Activation{}, ErrClosed
	}
	e := (*m.streams.Load())[name]
	switch {
	case e == nil:
		return Activation{}, ErrNoStream
	case index < 0 || index >= len(e.sp.Inputs):
		return Activation{}, ErrNoInput
	case e.sup == nil:
		return Activation{}, ErrNotRunning
	}
	return e.sup.ActivateInput(ctx, index)
}
