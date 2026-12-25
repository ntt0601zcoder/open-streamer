package load_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

const sec = time.Second

func TestSupervisorRestarts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := newFakeRunner()
		var recs soaktest.Recorder[soak.Record]
		plan := testPlan()
		src := byName(t, load.Sources(plan, testSecrets()), "src-mtx")
		s := load.Supervise(ctx, r, []load.Spec{src}, recs.Record)
		time.Sleep(10 * sec)
		r.proc("src-mtx").end()
		time.Sleep(4 * sec)
		assert.Equal(t, []string{"source-start started s-hls,s-rtsp", "source-exit s-hls,s-rtsp"}, sourceEvents(t, recs.All()))
		time.Sleep(2 * sec)
		assert.Equal(t, []step{{0, "start src-mtx"}, {15 * sec, "start src-mtx"}}, r.all())
		got := recs.All()
		require.Len(t, got, 3)
		assert.Equal(t, "source-start started s-hls,s-rtsp", sourceEvents(t, got)[2])
		assert.Equal(t, "in-rtsp", got[2].Event.Row)
		assert.InDelta(t, float64(r.began.Add(15*sec).Unix()), got[2].Event.Value, 0.001)
		assert.Equal(t, r.began.Add(10*sec), got[1].Event.At)
		cancel()
		s.Wait()
		assert.Len(t, recs.All(), 3, "the end of the run is no exit")
		assert.Len(t, r.all(), 2, "a detached one is not stopped")
	})
}

// TestSupervisorWaits: Wait returns once a detached source has ended with the
// run too, as it does under Host.
func TestSupervisorWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		r := newFakeRunner()
		r.lasts = 3 * sec
		src := byName(t, load.Sources(testPlan(), testSecrets()), "src-udp")
		s := load.Supervise(ctx, r, []load.Spec{src}, func(soak.Record) {})
		time.Sleep(10 * sec)
		cancel()
		s.Wait()
		assert.Equal(t, 13*sec, time.Since(r.began))
	})
}

// TestSupervisorEvents: the streams that each container feeds.
func TestSupervisorEvents(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := newFakeRunner()
		r.adopts = true
		var recs soaktest.Recorder[soak.Record]
		plan := testPlan()
		s := load.Supervise(ctx, r, append(load.Sources(plan, testSecrets()), load.MediaMTX(plan, "/data")), recs.Record)
		synctest.Wait()
		cancel()
		s.Wait()
		assert.ElementsMatch(t, []string{
			"source-start adopted s-rtmp", "source-start adopted s-rtmps", "source-start adopted s-hls,s-rtsp", "source-start adopted s-fo",
			"source-start adopted s-srtl", "source-start adopted s-srtc", "source-start adopted s-udp", "source-start adopted s-rtp",
			"source-start adopted abr-sw", "source-start adopted s-fo,s-hls,s-rtsp",
		}, sourceEvents(t, recs.All()))
		words := soak.Words()
		for _, w := range []string{"source-start", "source-exit", "adopted", "started", "paired", "unpaired", "no-sound", "error"} {
			assert.Contains(t, words, w)
		}
	})
}

func TestSupervisorStartFails(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := newFakeRunner()
		left := 2
		r.fails = func() error {
			if left == 0 {
				return nil
			}
			left--
			return errors.New("no daemon")
		}
		var recs soaktest.Recorder[soak.Record]
		attached := load.Publisher(testPlan(), 0)
		s := load.Supervise(ctx, r, []load.Spec{attached}, recs.Record)
		time.Sleep(12 * sec)
		assert.Equal(t, []step{{0, "fail pub-c0"}, {5 * sec, "fail pub-c0"}, {10 * sec, "start pub-c0"}}, r.all())
		assert.Len(t, recs.All(), 1)

		// The start of a pause fails: its caller hears of it, and the
		// Supervisor tries again.
		left = 1
		require.EqualError(t, s.Pause("pub-c0", 3*sec), "no daemon")
		time.Sleep(6 * sec)
		assert.Equal(t, []step{{12 * sec, "stop pub-c0"}, {15 * sec, "fail pub-c0"}, {20 * sec, "start pub-c0"}}, r.all()[3:])

		// So does a stop, and the source is left as it was.
		p := r.proc("pub-c0")
		p.stuck = errors.New("stuck")
		require.EqualError(t, s.Pause("pub-c0", sec), "stuck")
		require.EqualError(t, s.Toggle("pub-c0", sec, 2*sec), "stuck")
		p.stuck = nil
		time.Sleep(20 * sec)
		assert.Len(t, r.all(), 6)
		cancel()
		s.Wait()
		assert.Equal(t, "stop pub-c0", r.all()[6].what, "an attached one is stopped with the run")
	})
}

func TestSupervisorPause(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := newFakeRunner()
		var recs soaktest.Recorder[soak.Record]
		src := byName(t, load.Sources(testPlan(), testSecrets()), "src-fo")
		s := load.Supervise(ctx, r, []load.Spec{src}, recs.Record)
		time.Sleep(10 * sec)
		require.NoError(t, s.Pause("src-fo", 3*time.Minute))
		assert.Equal(t, 190*sec, time.Since(r.began))
		time.Sleep(time.Minute)
		assert.Equal(t, []step{{0, "start src-fo"}, {10 * sec, "stop src-fo"}, {190 * sec, "start src-fo"}}, r.all())
		assert.Equal(t, []string{"source-start started s-fo", "source-start started s-fo"}, sourceEvents(t, recs.All()), "a planned stop is no exit")

		// One that is between an exit and its next start is paused all the same.
		r.proc("src-fo").end()
		time.Sleep(sec)
		require.NoError(t, s.Pause("src-fo", 20*sec))
		time.Sleep(time.Minute)
		assert.Equal(t, step{271 * sec, "start src-fo"}, r.all()[3])
		assert.Len(t, r.all(), 4)

		require.EqualError(t, s.Pause("src-x", sec), `load: no source is named "src-x"`)
		time.AfterFunc(sec, cancel)
		require.ErrorIs(t, s.Pause("src-fo", time.Hour), context.Canceled)
		s.Wait()
		require.ErrorIs(t, s.Pause("src-fo", sec), context.Canceled)
	})
}

func TestSupervisorToggle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := newFakeRunner()
		var recs soaktest.Recorder[soak.Record]
		src := byName(t, load.Sources(testPlan(), testSecrets()), "src-fo")
		s := load.Supervise(ctx, r, []load.Spec{src}, recs.Record)
		time.Sleep(10 * sec)
		require.NoError(t, s.Toggle("src-fo", 10*sec, 2*time.Minute))
		assert.Equal(t, 130*sec, time.Since(r.began))
		want := []step{{0, "start src-fo"}}
		for at := 10 * sec; at < 130*sec; at += 20 * sec {
			want = append(want, step{at, "stop src-fo"}, step{at + 10*sec, "start src-fo"})
		}
		time.Sleep(time.Minute)
		assert.Equal(t, want, r.all())
		assert.Len(t, recs.All(), 7)

		// The last step is a start, also of a total that is no even number of steps.
		require.NoError(t, s.Toggle("src-fo", 10*sec, 35*sec))
		require.NoError(t, s.Toggle("src-fo", 10*sec, sec))
		assert.Len(t, r.all(), len(want)+4)
		assert.Equal(t, "start src-fo", r.all()[len(want)+3].what)
		require.Error(t, s.Toggle("src-fo", 0, sec))
		time.AfterFunc(15*sec, cancel)
		require.ErrorIs(t, s.Toggle("src-fo", 10*sec, time.Hour), context.Canceled)
		s.Wait()
	})
}

func TestRunFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		r := newFakeRunner()
		var recs soaktest.Recorder[soak.Record]
		s := load.Supervise(ctx, r, nil, recs.Record)
		pub := load.Publisher(testPlan(), 2)
		twice := make(chan error, 1)
		time.AfterFunc(sec, func() { twice <- s.RunFor(pub, sec) })
		require.NoError(t, s.RunFor(pub, 4*time.Minute))
		require.EqualError(t, <-twice, "load: pub-c2 runs already")
		assert.Equal(t, []step{{0, "start pub-c2"}, {4 * time.Minute, "stop pub-c2"}}, r.all())
		assert.Equal(t, []string{"source-start started soakrt-c2"}, sourceEvents(t, recs.All()))
		assert.Equal(t, "runtime-churn", recs.All()[0].Event.Row)

		// The name is free again. One that ends early is not started again.
		r.runsFor = 7 * sec
		require.EqualError(t, s.RunFor(pub, time.Minute), "load: pub-c2 ended before its time")
		assert.Equal(t, 247*sec, time.Since(r.began))
		assert.Equal(t, "source-exit soakrt-c2", sourceEvents(t, recs.All())[2])
		time.Sleep(time.Minute)
		assert.Len(t, r.all(), 3)

		r.runsFor = 0
		r.fails = func() error { return errors.New("no daemon") }
		require.EqualError(t, s.RunFor(pub, sec), "no daemon")
		r.fails = nil
		n := len(recs.All())
		time.AfterFunc(sec, cancel)
		require.ErrorIs(t, s.RunFor(pub, time.Minute), context.Canceled)
		assert.Equal(t, "stop pub-c2", r.all()[len(r.all())-1].what)
		assert.Len(t, recs.All(), n+1, "the end of the run is no exit")
		s.Wait()
	})
}
