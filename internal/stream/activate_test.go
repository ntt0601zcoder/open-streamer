package stream

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

// twoInputs runs a manager of the stream cam with inputs urlA and urlB,
// urlB down until urlA is active, and returns it with its event recorder
// and gate.
func twoInputs(t *testing.T, tune ...func(*Env)) (*mrig, *busRec) {
	t.Helper()
	rec := recorder(t)
	g := newGated(newScript(t))
	g.set(urlB, errors.New("not yet"))
	r := newMrig(t, append([]func(*Env){func(env *Env) { env.Open, env.Events = g.Open, rec.bus }}, tune...)...)
	r.replace(withInputs(camSpec(), urlA, urlB))
	rec.wait(t, events.InputActive.Type(), "cam", 1)
	require.Equal(t, 0, r.status("cam").ActiveInput)
	g.set(urlB, nil)
	return r, rec
}

// waitActiveInput waits until the status of cam shows input in active.
func (r *mrig) waitActiveInput(in int) {
	r.t.Helper()
	require.Eventually(r.t, func() bool { return r.status("cam").ActiveInput == in }, waitFor, time.Millisecond,
		"active input %d, want %d", r.status("cam").ActiveInput, in)
}

func TestManagerActivateInput(t *testing.T) {
	r, rec := twoInputs(t)
	before := r.status("cam")

	act, err := r.m.ActivateInput(context.Background(), "cam", 1)
	require.NoError(t, err)
	assert.Equal(t, Activation{Stream: "cam", Input: 1, State: "switching", PinnedInput: 1}, act)
	sw := rec.wait(t, events.InputSwitched.Type(), "cam", 1)
	assert.Equal(t, events.Switch{From: 0, To: 1, URL: events.RedactURL(urlB), Reason: "manual"}, sw[0].Data)
	r.waitActiveInput(1)
	st := r.status("cam")
	assert.Equal(t, 1, st.PinnedInput)
	assert.Equal(t, before.Rebuilds, st.Rebuilds)
	assert.Equal(t, before.Generation, st.Generation)

	// Already active: the pin holds, nothing switches.
	act, err = r.m.ActivateInput(context.Background(), "cam", 1)
	require.NoError(t, err)
	assert.Equal(t, Activation{Stream: "cam", Input: 1, State: "active", PinnedInput: 1}, act)
}

// Invariant 3: a manual switch does not restart the transcoder.
func TestActivateInputKeepsTranscoder(t *testing.T) {
	r := newRig(t)
	fakeChild(t, &r.env)
	g := newGated(r.sc)
	g.set(urlB, errors.New("not yet"))
	r.env.Open = g.Open
	sp := ladderSpec("720", "360")
	sp.Inputs = withInputs(sp, urlA, urlB).Inputs
	s := r.start(sp)
	waitRunning(t, s)
	require.Eventually(t, func() bool {
		st := s.Status()
		return st.ActiveInput == 0 && st.Transcoder != nil && st.Transcoder.PID != 0
	}, waitFor, time.Millisecond)
	g.set(urlB, nil)
	before := s.Status()

	act, err := s.ActivateInput(context.Background(), 1)
	require.NoError(t, err)
	assert.Equal(t, Activation{Stream: "cam", Input: 1, State: "switching", PinnedInput: 1}, act)
	require.Eventually(t, func() bool { return s.Status().ActiveInput == 1 }, waitFor, time.Millisecond)
	after := s.Status()
	require.NotNil(t, after.Transcoder)
	assert.Equal(t, before.Transcoder.PID, after.Transcoder.PID)
	assert.Equal(t, before.Transcoder.Spawns, after.Transcoder.Spawns)
	assert.Equal(t, before.Restarts, after.Restarts)
	assert.Equal(t, before.Generation, after.Generation)
}

func TestActivateInputErrors(t *testing.T) {
	after := newFakeAfter()
	r, _ := twoInputs(t, func(env *Env) { env.After = after.After })
	ctx := context.Background()

	_, err := r.m.ActivateInput(ctx, "nope", 0)
	require.ErrorIs(t, err, ErrNoStream)
	_, err = r.m.ActivateInput(ctx, "cam", 5)
	require.ErrorIs(t, err, ErrNoInput)

	off := withInputs(camSpec(), urlA, urlB)
	off.Name, off.Disabled = "off", true
	r.replace(withInputs(camSpec(), urlA, urlB), off)
	_, err = r.m.ActivateInput(ctx, "off", 0)
	require.ErrorIs(t, err, ErrNotRunning)

	// Between generations, after a failure.
	failGen(t, r.sup("cam"), "pipeline")
	after.next(t)
	require.Equal(t, "backoff", r.status("cam").State)
	_, err = r.m.ActivateInput(ctx, "cam", 1)
	require.ErrorIs(t, err, ErrNotRunning)

	// The manager stopped.
	r.stop()
	_, err = r.m.ActivateInput(ctx, "cam", 1)
	require.ErrorIs(t, err, ErrClosed)
}

func TestPinClearedByRebuild(t *testing.T) {
	r, _ := twoInputs(t)
	_, err := r.m.ActivateInput(context.Background(), "cam", 1)
	require.NoError(t, err)
	r.waitActiveInput(1)
	require.Equal(t, 1, r.status("cam").PinnedInput)

	gen := r.status("cam").Generation
	next := withInputs(camSpec(), urlA, urlB)
	next.Layout = []string{"audio", "video"}
	assert.Equal(t, outcomes("cam", "rebuild"), r.replace(next))
	require.Eventually(t, func() bool { return r.status("cam").Generation > gen }, waitFor, time.Millisecond)
	assert.Equal(t, -1, r.status("cam").PinnedInput)
}

func TestPinnedInputWhenNotRunning(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		r := newMrig(t)
		sp := withInputs(camSpec(), urlA, urlB)
		sp.Disabled = true
		r.replace(sp)
		st := r.status("cam")
		require.Equal(t, "stopped", st.State)
		assert.Equal(t, -1, st.PinnedInput)
		b, err := json.Marshal(st)
		require.NoError(t, err)
		assert.Contains(t, string(b), `"pinned_input":-1`)
	})
	t.Run("backoff", func(t *testing.T) {
		after := newFakeAfter()
		r, _ := twoInputs(t, func(env *Env) { env.After = after.After })
		_, err := r.m.ActivateInput(context.Background(), "cam", 1)
		require.NoError(t, err)
		require.Equal(t, 1, r.status("cam").PinnedInput)
		// The generation fails: in backoff, no generation holds a pin.
		failGen(t, r.sup("cam"), "pipeline")
		after.next(t)
		st := r.status("cam")
		require.Equal(t, "backoff", st.State)
		assert.Equal(t, -1, st.PinnedInput)
		b, err := json.Marshal(st)
		require.NoError(t, err)
		assert.Contains(t, string(b), `"pinned_input":-1`)
	})
	t.Run("no generation", func(t *testing.T) {
		r := newRig(t)
		s := NewSupervisor(withInputs(camSpec(), urlA, urlB), r.env, nil)
		// Never run: no generation.
		st := s.Status()
		assert.Equal(t, -1, st.PinnedInput)
		b, err := json.Marshal(st)
		require.NoError(t, err)
		assert.Contains(t, string(b), `"pinned_input":-1`)
		_, err = s.ActivateInput(context.Background(), 0)
		require.ErrorIs(t, err, ErrNotRunning)
	})
}

func TestActivateInputZero(t *testing.T) {
	r, _ := twoInputs(t)
	ctx := context.Background()
	_, err := r.m.ActivateInput(ctx, "cam", 1)
	require.NoError(t, err)
	r.waitActiveInput(1)

	act, err := r.m.ActivateInput(ctx, "cam", 0)
	require.NoError(t, err)
	assert.Equal(t, Activation{Stream: "cam", Input: 0, State: "switching", PinnedInput: 0}, act)
	r.waitActiveInput(0)
	assert.Equal(t, -1, r.status("cam").PinnedInput)

	act, err = r.m.ActivateInput(ctx, "cam", 0)
	require.NoError(t, err)
	assert.Equal(t, Activation{Stream: "cam", Input: 0, State: "active", PinnedInput: -1}, act)
}
