package webhook

import (
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

var errFileTest = errors.New("disk full")

// dropsOf returns the dropped series of why of the target ops.
func dropsOf(t *testing.T, s *Service, why Drop) float64 {
	t.Helper()
	return metric(t, s, "openstreamer_webhook_dropped_total", "target", "ops", "reason", why.String())
}

// bodies returns the receiver's events as strings, in order.
func bodies(t *testing.T, r *receiver) []string {
	t.Helper()
	evs := r.events(t)
	out := make([]string, len(evs))
	for i, e := range evs {
		out[i] = string(e)
	}
	return out
}

func strsOf(b ...[]byte) []string {
	out := make([]string, len(b))
	for i, x := range b {
		out[i] = string(x)
	}
	return out
}

func TestMaxAttempts(t *testing.T) {
	t.Run("N attempts, then the batch is dropped and the next one follows", func(t *testing.T) {
		r := newReceiver(t, false)
		r.status.Store(503)
		s, fa := newTestService(t, Options{MinBackoff: time.Second, MaxBackoff: 8 * time.Second})
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: r.url(), BatchMax: 1, MaxAttempts: 3}}})
		evs := handleN(t, s, 1, 3)
		fa.fire(fa.await(t, time.Second, 1))
		fa.fire(fa.await(t, 2*time.Second, 1))
		after := fa.await(t, 4*time.Second, 1) // the backoff after the third failure
		waitMetric(t, s, 1, "openstreamer_webhook_dropped_total", "target", "ops", "reason", "attempts")
		assert.Equal(t, 3.0, metric(t, s, "openstreamer_webhook_failures_total", "target", "ops", "reason", "status_5xx"))
		assert.Equal(t, 3, r.count(), "three attempts, no fourth")
		st := statusOf(t, s, "ops")
		assert.Equal(t, "status 503", st.LastError, "last_error keeps the last failure")
		assert.Equal(t, 1, int(st.Dropped))
		assert.Equal(t, 2, st.Queued)

		r.status.Store(200)
		fa.fire(after)
		waitMetric(t, s, 2, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Equal(t, strsOf(evs[0], evs[0], evs[0], evs[1], evs[2]), bodies(t, r), "queue order is kept")
		assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second}, fa.durations(),
			"a drop does not reset the backoff, and the next batch waits it")
		assert.Zero(t, dropsOf(t, s, DropRejected))
	})

	t.Run("absent means 20 attempts", func(t *testing.T) {
		r := newReceiver(t, false)
		r.status.Store(500)
		s, fa := newTestService(t, Options{MinBackoff: time.Second, MaxBackoff: time.Second})
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: r.url()}}})
		handleN(t, s, 1, 1)
		for i := 1; i < defaultMaxAttempts; i++ {
			timer := fa.await(t, time.Second, i)
			assert.Zero(t, dropsOf(t, s, DropAttempts), "after attempt %d", i)
			fa.fire(timer)
		}
		fa.await(t, time.Second, defaultMaxAttempts) // after the 20th failure
		waitMetric(t, s, 1, "openstreamer_webhook_dropped_total", "target", "ops", "reason", "attempts")
		assert.Equal(t, 20, r.count())
		assert.Equal(t, 20.0, metric(t, s, "openstreamer_webhook_failures_total", "target", "ops", "reason", "status_5xx"))
		assert.Zero(t, statusOf(t, s, "ops").Queued)
		assert.Equal(t, 20, (&Target{}).maxAttempts())
	})

	t.Run("a success resets the count", func(t *testing.T) {
		r := newReceiver(t, false)
		r.status.Store(503)
		s, fa := newTestService(t, Options{MinBackoff: time.Second, MaxBackoff: time.Second})
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: r.url(), MaxAttempts: 2}}})
		handleN(t, s, 1, 1)
		timer := fa.await(t, time.Second, 1)
		r.status.Store(200)
		fa.fire(timer)
		waitMetric(t, s, 1, "openstreamer_webhook_delivered_total", "target", "ops")

		r.status.Store(503)
		handleN(t, s, 2, 1)
		timer = fa.await(t, time.Second, 2)
		assert.Zero(t, dropsOf(t, s, DropAttempts), "one failure since the success")
		assert.Equal(t, 1, statusOf(t, s, "ops").Queued)
		r.status.Store(200)
		fa.fire(timer)
		waitMetric(t, s, 2, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Zero(t, dropsOf(t, s, DropAttempts))
	})

	t.Run("a rejection still drops at once", func(t *testing.T) {
		r := newReceiver(t, false)
		r.status.Store(503)
		s, fa := newTestService(t, Options{MinBackoff: time.Second, MaxBackoff: time.Second})
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: r.url(), MaxAttempts: 5}}})
		handleN(t, s, 1, 1)
		timer := fa.await(t, time.Second, 1)
		r.status.Store(422)
		fa.fire(timer)
		waitMetric(t, s, 1, "openstreamer_webhook_dropped_total", "target", "ops", "reason", "rejected")
		assert.Zero(t, dropsOf(t, s, DropAttempts))
		assert.Equal(t, 2, r.count())

		handleN(t, s, 2, 1)
		waitMetric(t, s, 2, "openstreamer_webhook_dropped_total", "target", "ops", "reason", "rejected")
		assert.Equal(t, 3, r.count(), "one attempt each")
		assert.Equal(t, 1, fa.count(time.Second), "a rejection waits no backoff")
	})

	t.Run("an edit that lowers it drops a head that had as many", func(t *testing.T) {
		r := newReceiver(t, false)
		r.status.Store(503)
		s, fa := newTestService(t, Options{MinBackoff: time.Second, MaxBackoff: time.Second})
		tg := Target{Name: "ops", URL: r.url(), MaxAttempts: 5}
		s.Apply(Config{Targets: []Target{tg}})
		handleN(t, s, 1, 1)
		fa.fire(fa.await(t, time.Second, 1))
		fa.await(t, time.Second, 2) // two failures; the worker waits its backoff
		tg.MaxAttempts = 2
		returns(t, "Apply", func() { s.Apply(Config{Targets: []Target{tg}}) })
		waitMetric(t, s, 1, "openstreamer_webhook_dropped_total", "target", "ops", "reason", "attempts")
		assert.Equal(t, 2, r.count(), "dropped without another attempt")

		r.status.Store(200)
		evs := handleN(t, s, 2, 1)
		waitMetric(t, s, 1, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Equal(t, string(evs[0]), bodies(t, r)[2])
	})

	t.Run("an edit that raises it keeps the count", func(t *testing.T) {
		r := newReceiver(t, false)
		r.status.Store(503)
		s, fa := newTestService(t, Options{MinBackoff: time.Second, MaxBackoff: time.Second})
		tg := Target{Name: "ops", URL: r.url(), MaxAttempts: 2}
		s.Apply(Config{Targets: []Target{tg}})
		handleN(t, s, 1, 1)
		fa.await(t, time.Second, 1) // one failure
		tg.MaxAttempts = 3
		s.Apply(Config{Targets: []Target{tg}})
		// The next generation tries at once: the second attempt.
		fa.fire(fa.await(t, time.Second, 2))
		fa.await(t, time.Second, 3) // the third failed
		waitMetric(t, s, 1, "openstreamer_webhook_dropped_total", "target", "ops", "reason", "attempts")
		assert.Equal(t, 3, r.count(), "three attempts in all, across the edit")
	})

	t.Run("a file target follows the same loop", func(t *testing.T) {
		k := newSeamSink(nil)
		k.result = &failure{reason: ReasonFile, err: errFileTest}
		s, fa := newTestService(t, Options{MinBackoff: time.Second, MaxBackoff: time.Second})
		s.sinkSeam = func(Target) sink { return k }
		s.Apply(Config{Targets: []Target{{Name: "audit", File: "/srv/hooks/a.jsonl", MaxAttempts: 2}}})
		handleN(t, s, 1, 1)
		fa.fire(fa.await(t, time.Second, 1))
		waitMetric(t, s, 1, "openstreamer_webhook_dropped_total", "target", "audit", "reason", "attempts")
		assert.Len(t, k.received(), 2)
		assert.Equal(t, 2.0, metric(t, s, "openstreamer_webhook_failures_total", "target", "audit", "reason", "file"))
	})
}
