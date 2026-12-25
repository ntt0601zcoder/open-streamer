package stream

import (
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// operatorRestarts is the counter of the restarts an operator asked for.
func operatorRestarts(t *testing.T, s *Supervisor) float64 {
	t.Helper()
	return metric(t, s, "openstreamer_stream_restarts_total", "stream", s.name, "reason", "operator")
}

// A restart ends the running generation and builds it again from the same
// spec: the input is opened again, the transcoder is a new one and the
// generation rises, at once. The event and the metric say that an operator
// asked, and it counts neither as a failure nor as an edit.
func TestSupervisorRestart(t *testing.T) {
	rec := recorder(t)
	r := newRig(t)
	r.env.Events = rec.bus
	fakeChild(t, &r.env)
	s := r.start(ladderSpec("720"))
	waitRunning(t, s)
	s.fail("input 0: ", errors.New("an old error"))
	old, url := s.View(), s.spec.Inputs[0].URL
	require.Eventually(t, func() bool { tr := s.Status().Transcoder; return tr != nil && tr.PID != 0 }, waitFor, time.Millisecond)
	before, opens := s.Status(), r.sc.opened(url)

	require.NoError(t, s.Restart())
	waitGen(t, s, 2)
	waitRunning(t, s)
	require.Eventually(t, func() bool { tr := s.Status().Transcoder; return tr != nil && tr.PID != 0 }, waitFor, time.Millisecond)
	st := s.Status()
	assert.Equal(t, before.Generation+1, st.Generation)
	assert.NotEqual(t, before.Transcoder.PID, st.Transcoder.PID, "a new transcoder")
	assert.Equal(t, uint64(1), st.Transcoder.Spawns)
	assert.Greater(t, r.sc.opened(url), opens, "the input is opened again")
	assert.True(t, st.Since.After(before.Since))
	assert.Zero(t, st.Restarts)
	assert.Zero(t, st.Rebuilds)
	assert.Empty(t, st.LastError, "a restart clears the last error")
	select {
	case <-old.Source.Done():
	default:
		assert.Fail(t, "the old source hub is still open")
	}
	assert.False(t, r.after.called(), "a restart waited a backoff")

	assert.InDelta(t, 1, operatorRestarts(t, s), 0)
	assert.Zero(t, metric(t, s, "openstreamer_stream_restarts_total", "stream", "cam", "reason", "failure"))
	assert.Zero(t, metric(t, s, "openstreamer_stream_restarts_total", "stream", "cam", "reason", "edit"))
	evs := rec.wait(t, events.StreamRestarted.Type(), "cam", 1)
	assert.Equal(t, events.Restarted{Reason: "operator"}, evs[0].Data)
	r.stop()
	rec.wait(t, events.StreamStopped.Type(), "cam", 1)
	assert.Equal(t, []string{"stream.started", "stream.restarted", "stream.stopped"}, rec.lifecycle("cam"))
	require.ErrorIs(t, s.Restart(), ErrNotRunning, "after the stop")
}

// Any number of calls at once make one restart or two, and the stream runs
// on: the calls made before the teardown is over are served by the build
// that follows it.
func TestSupervisorRestartTogether(t *testing.T) {
	rec := recorder(t)
	r := newRig(t)
	r.env.Events = rec.bus
	s := r.start(camSpec())
	waitRunning(t, s)

	// Held in the teardown: every call finds a restart under way.
	gate := make(chan struct{})
	r.sc.set(func(sc *script) { sc.closeGate = gate })
	require.NoError(t, s.Restart())
	require.Eventually(t, func() bool { return currentGen(s) == nil }, waitFor, time.Millisecond, "the teardown did not start")
	for range 5 {
		require.NoError(t, s.Restart())
	}
	r.sc.set(func(sc *script) { sc.closeGate = nil })
	close(gate)
	waitGen(t, s, 2)
	waitRunning(t, s)
	// An edit is answered after whatever was asked before it.
	require.Equal(t, spec.ChangeNone, answer(t, s.Submit(camSpec())))
	assert.Equal(t, uint64(2), s.View().Gen)
	assert.InDelta(t, 1, operatorRestarts(t, s), 0)

	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() { assert.NoError(t, s.Restart()) })
	}
	wg.Wait()
	waitGen(t, s, 3)
	require.Equal(t, spec.ChangeNone, answer(t, s.Submit(camSpec())))
	waitRunning(t, s)
	assert.Contains(t, []uint64{3, 4}, s.View().Gen)
	rec.sync(t)
	assert.Len(t, rec.of(events.StreamRestarted.Type(), "cam"), int(operatorRestarts(t, s)))
	assert.False(t, r.after.called())
}

// The edits queued beside a restart are applied to the next generation.
func TestSupervisorRestartKeepsEdits(t *testing.T) {
	r := newRig(t)
	s := r.start(camSpec())
	waitRunning(t, s)
	gate := make(chan struct{})
	r.sc.set(func(sc *script) { sc.closeGate = gate })
	require.NoError(t, s.Restart())
	require.Eventually(t, func() bool { return currentGen(s) == nil }, waitFor, time.Millisecond)
	edited := s.Submit(outputEdit(camSpec(), OutRTSP, false))
	r.sc.set(func(sc *script) { sc.closeGate = nil })
	close(gate)
	require.Equal(t, spec.ChangeOutputs, answer(t, edited))
	assert.Equal(t, uint64(2), s.View().Gen)
	assert.False(t, s.View().Outputs.RTSP)
}

// A restart during a backoff builds at once, and one made before the first
// build is served by it.
func TestSupervisorRestartInBackoff(t *testing.T) {
	rec := recorder(t)
	r := newRig(t)
	r.env.Events = rec.bus
	after := make(chan struct{})
	s := r.startAfter(camSpec(), after)
	require.NoError(t, s.Restart())
	close(after)
	waitRunning(t, s)
	require.Equal(t, spec.ChangeNone, answer(t, s.Submit(camSpec())))
	assert.Equal(t, uint64(1), s.View().Gen)
	assert.Zero(t, operatorRestarts(t, s))

	failGen(t, s, "pipeline")
	r.after.next(t) // never fired
	require.Equal(t, "backoff", s.Status().State)
	require.NoError(t, s.Restart())
	waitGen(t, s, 2)
	waitRunning(t, s)
	st := s.Status()
	assert.Equal(t, uint64(1), st.Restarts, "the failure alone")
	assert.Empty(t, st.LastError)
	assert.InDelta(t, 1, operatorRestarts(t, s), 0)
	rec.wait(t, events.StreamRestarted.Type(), "cam", 1)
	assert.Equal(t, []string{"stream.started", "stream.failed", "stream.restarted"}, rec.lifecycle("cam"))
}

// Restart by name: a running stream and a runtime one restart; an unknown
// name, a disabled stream, one left stopped and a closed manager do not.
func TestManagerRestart(t *testing.T) {
	r := newMrig(t)
	off := named("off")
	off.Disabled = true
	loop := withInputs(named("loop"), "copy://loop")
	r.withTemplates([]spec.Template{tmplCams()}, named("cam"), off)
	require.NoError(t, r.m.StartRuntime("cams-a", "cams"))
	r.waitRunning("cam")
	waitGen(t, r.waitSup(t, "cams-a"), 1)

	require.NoError(t, r.m.Restart("cam"))
	waitGen(t, r.sup("cam"), 2)
	assert.Equal(t, uint64(1), r.status("cams-a").Generation, "no other stream restarts")
	require.NoError(t, r.m.Restart("cams-a"))
	waitGen(t, r.sup("cams-a"), 2)
	assert.True(t, r.m.IsRuntime("cams-a"), "it is the same runtime stream")

	require.ErrorIs(t, r.m.Restart("nope"), ErrNoStream)
	require.ErrorIs(t, r.m.Restart("off"), ErrDisabled)
	r.stop()
	require.ErrorIs(t, r.m.Restart("cam"), ErrClosed)

	left := newMrig(t)
	_, err := left.m.Load([]spec.Stream{loop})
	require.NoError(t, err)
	require.ErrorIs(t, left.m.Restart("loop"), ErrNotRunning)
}
