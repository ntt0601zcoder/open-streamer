package autopublish

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// A runtime stream whose slot had nothing for IdleTimeout is retired and
// stopped "idle"; one with a parked publisher is not; configured streams
// never are.
func TestReapIdle(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.Resolve(req(sessions.RTMP, "cams/i1", ""))
	require.NoError(t, err)
	slot, err := e.reg.Attach("cams-i1", false) // its publish:// reader
	require.NoError(t, err)
	t.Cleanup(slot.Close)
	cfgSlot, err := e.reg.Attach("cam7", true)
	require.NoError(t, err)
	t.Cleanup(cfgSlot.Close)

	e.clk.Add(29 * time.Second)
	last, ok := e.reg.LastMedia("cams-i1")
	require.True(t, ok)
	assert.Equal(t, 29*time.Second, e.clk.Now().Sub(last))
	e.svc.Reap(e.clk.Now())
	assert.Empty(t, e.streams.stopCalls(), "29 s: kept")

	// A publisher parks on a second stream meanwhile.
	tk, err := e.svc.Resolve(req(sessions.RTMP, "cams/i2", ""))
	require.NoError(t, err)
	p := newPub("rtmp")
	require.NoError(t, e.svc.Publish(tk, p))

	e.clk.Add(2 * time.Second)
	e.svc.Reap(e.clk.Now())
	assert.Equal(t, []stopCall{{"cams-i1", stream.EndIdle}}, e.streams.stopCalls())
	assert.False(t, e.streams.IsRuntime("cams-i1"))
	require.ErrorIs(t, e.svc.Publish(Ticket{Name: "cams-i1"}, newPub("rtmp")), ErrBusy, "its slot is retired")
	assert.True(t, e.streams.IsRuntime("cams-i2"), "a parked publisher keeps it")
	assert.False(t, p.closed())

	// The configured stream's slot is neither retired nor stopped.
	tk, err = e.svc.Resolve(req(sessions.RTMP, "live/cam7", tok(t, "cam7", "")))
	require.NoError(t, err)
	q := newPub("rtmp")
	require.NoError(t, e.svc.Publish(tk, q))
	got, err := nextWithin(cfgSlot, waitFor)
	require.NoError(t, err)
	assert.Equal(t, "rtmp", got.Protocol())
}

// A runtime stream that Resolve made but no publisher was ever offered to
// (a sink the listener dropped) is idle from its creation: with no slot
// at all, it is stopped once IdleTimeout passed since it was made.
func TestReapNeverOffered(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.Resolve(req(sessions.RTMP, "cams/n1", ""))
	require.NoError(t, err)
	e.clk.Add(10 * time.Second)
	_, err = e.svc.Resolve(req(sessions.SRT, "cams/n2", ""))
	require.NoError(t, err)

	e.clk.Add(20 * time.Second)
	e.svc.Reap(e.clk.Now())
	assert.Empty(t, e.streams.stopCalls(), "30 s is not more than IdleTimeout")
	e.clk.Add(time.Second)
	e.svc.Reap(e.clk.Now())
	assert.Equal(t, []stopCall{{"cams-n1", stream.EndIdle}}, e.streams.stopCalls())
	e.clk.Add(10 * time.Second)
	e.svc.Reap(e.clk.Now())
	assert.Equal(t, []stopCall{{"cams-n1", stream.EndIdle}, {"cams-n2", stream.EndIdle}}, e.streams.stopCalls())

	// A runtime stream the service did not see made gets a whole window
	// from its first pass.
	require.NoError(t, e.streams.StartRuntime("cams-n3", "cams"))
	e.svc.Reap(e.clk.Now())
	e.clk.Add(30 * time.Second)
	e.svc.Reap(e.clk.Now())
	assert.True(t, e.streams.IsRuntime("cams-n3"))
	e.clk.Add(time.Second)
	e.svc.Reap(e.clk.Now())
	assert.False(t, e.streams.IsRuntime("cams-n3"))

	// Its activity while it had a slot counts: a slot that came and went
	// (a rebuild) leaves its last media behind.
	_, err = e.svc.Resolve(req(sessions.RTMP, "cams/n4", ""))
	require.NoError(t, err)
	e.clk.Add(25 * time.Second)
	slot, err := e.reg.Attach("cams-n4", false)
	require.NoError(t, err)
	e.svc.Reap(e.clk.Now())
	slot.Close()
	e.clk.Add(25 * time.Second)
	e.svc.Reap(e.clk.Now())
	assert.True(t, e.streams.IsRuntime("cams-n4"), "25 s since its slot's last media")
	e.clk.Add(6 * time.Second)
	e.svc.Reap(e.clk.Now())
	assert.False(t, e.streams.IsRuntime("cams-n4"))
}

// An end that arrives once a newer stream of the name started is counted
// but leaves the newer stream's state alone.
func TestStaleRuntimeEnd(t *testing.T) {
	e := newEnv(t)
	type end struct {
		name, template, reason string
		seq                    uint64
	}
	var held []end
	e.streams.onEnd = func(name, template, reason string, seq uint64) {
		held = append(held, end{name, template, reason, seq})
	}
	_, err := e.svc.Resolve(req(sessions.RTMP, "cams/s1", ""))
	require.NoError(t, err)
	oldSeq := e.streams.Runtime()[0].Seq
	require.True(t, e.streams.StopRuntime("cams-s1", stream.EndReplaced))
	require.Len(t, held, 1)

	e.clk.Add(20 * time.Second)
	_, err = e.svc.Resolve(req(sessions.RTMP, "cams/s1", ""))
	require.NoError(t, err)
	newSeq := e.streams.Runtime()[0].Seq
	require.NotEqual(t, oldSeq, newSeq)

	e.svc.RuntimeEnded(held[0].name, held[0].template, held[0].reason, held[0].seq) // late
	e.svc.mu.Lock()
	st := e.svc.runtime["cams-s1"]
	e.svc.mu.Unlock()
	require.NotNil(t, st, "the newer stream's state stays")
	assert.Equal(t, newSeq, st.seq)
	assert.Equal(t, 1, e.svc.TrackedRuntime())

	// Its creation is still what the reaper reads: idle since +20 s.
	e.clk.Add(31 * time.Second)
	e.svc.Reap(e.clk.Now())
	assert.False(t, e.streams.IsRuntime("cams-s1"))

	v, ok := metricstest.Find(collect(t, e.svc.Collect), "openstreamer_runtime_streams_ended_total",
		"template", "cams", "reason", "replaced")
	require.True(t, ok)
	assert.InDelta(t, 1, v, 0, "the late end is counted")

	// The current end forgets it.
	require.Len(t, held, 2)
	e.svc.RuntimeEnded(held[1].name, held[1].template, held[1].reason, held[1].seq)
	assert.Zero(t, e.svc.TrackedRuntime())
	e.svc.RuntimeEnded("cams-s1", "", "idle", 99) // no template: not counted
	e.svc.RuntimeEnded("cams-s1", "cams", "other", 99)
}

// Run reaps every ReapInterval and returns when its context ends; an SRT
// request after that is rejected at once.
func TestRun(t *testing.T) {
	e := newEnv(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		e.svc.Run(ctx)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(waitFor):
		t.Fatal("Run did not return")
	}
	assert.True(t, e.svc.stopped.Load())
}

// A runtime stream replaced by a configured stream of its name between the
// reaper's list and its retire keeps its slot: the configured stream's
// reader still takes publishers (guards Reap's IsRuntime re-check).
func TestReapSkipsReplaced(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.Resolve(req(sessions.RTMP, "cams/g1", ""))
	require.NoError(t, err)
	slot, err := e.reg.Attach("cams-g1", true)
	require.NoError(t, err)
	t.Cleanup(slot.Close)
	e.clk.Add(IdleTimeout + time.Second)

	e.streams.afterRuntime = func() { // an apply replaces it now
		e.streams.mu.Lock()
		delete(e.streams.runtime, "cams-g1")
		e.streams.configured["cams-g1"] = configuredStream("cams-g1", "cams", false)
		e.streams.afterRuntime = nil
		e.streams.mu.Unlock()
	}
	e.svc.Reap(e.clk.Now())
	assert.Empty(t, e.streams.stopCalls())
	assert.False(t, e.reg.Busy("cams-g1"), "not retired")
	tk, err := e.svc.Resolve(req(sessions.RTMP, "cams/g1", tok(t, "cams-g1", "")))
	require.NoError(t, err)
	require.NoError(t, e.svc.Publish(tk, newPub("rtmp")))
	got, err := nextWithin(slot, waitFor)
	require.NoError(t, err)
	assert.Equal(t, "rtmp", got.Protocol())
}

// An apply that replaces the idle runtime stream between the reaper's
// IsRuntime and its Retire leaves the configured stream's slot taking
// offers: StopRuntime refuses, and the reaper unretires the slot (final
// wave M2, C1).
func TestReapUnretiresReplaced(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.Resolve(req(sessions.RTMP, "cams/g1", ""))
	require.NoError(t, err)
	slot, err := e.reg.Attach("cams-g1", true) // the configured stream's reader, attached early
	require.NoError(t, err)
	t.Cleanup(slot.Close)
	e.clk.Add(IdleTimeout + time.Second)

	e.streams.mu.Lock()
	e.streams.afterIsRuntime = func() { // an apply replaces it now
		e.streams.mu.Lock()
		delete(e.streams.runtime, "cams-g1")
		e.streams.configured["cams-g1"] = configuredStream("cams-g1", "cams", false)
		e.streams.mu.Unlock()
	}
	e.streams.mu.Unlock()
	e.svc.Reap(e.clk.Now())
	assert.Empty(t, e.streams.stopCalls())
	assert.False(t, e.reg.Busy("cams-g1"), "the configured stream's slot is left retired")
	tk, err := e.svc.Resolve(req(sessions.RTMP, "cams/g1", tok(t, "cams-g1", "")))
	require.NoError(t, err)
	require.NoError(t, e.svc.Publish(tk, newPub("rtmp")))
	got, err := nextWithin(slot, waitFor)
	require.NoError(t, err)
	assert.Equal(t, "rtmp", got.Protocol())
}

// A runtime stream with no slot is stopped atomically against an offer: a
// publisher offered while the reaper stops it is refused busy, not parked
// into the stopping stream, and once the stop is done the name takes
// offers again (final wave M3).
func TestReapNoSlotAtomic(t *testing.T) {
	e := newEnv(t)
	_, err := e.svc.Resolve(req(sessions.RTMP, "cams/g2", ""))
	require.NoError(t, err)
	e.clk.Add(IdleTimeout + time.Second)

	late := newPub("rtmp")
	var offerErr error
	e.streams.mu.Lock()
	e.streams.beforeStop = func(name string) { // a publish arrives as the reaper stops it
		offerErr = e.reg.Offer(name, late, publish.OfferInfo{})
	}
	e.streams.mu.Unlock()
	e.svc.Reap(e.clk.Now())
	assert.Equal(t, []stopCall{{"cams-g2", stream.EndIdle}}, e.streams.stopCalls())
	require.ErrorIs(t, offerErr, publish.ErrBusy, "the late publisher was parked into the stopping stream")
	assert.False(t, e.reg.Busy("cams-g2"), "the mark outlived the stop")
	_, ok := e.reg.LastMedia("cams-g2")
	assert.False(t, ok, "the slot the reaper made is gone")
}
