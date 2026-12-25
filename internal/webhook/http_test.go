package webhook

import (
	"context"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
)

func batchSizes(t *testing.T, r *receiver) []int {
	t.Helper()
	reqs := r.requests()
	out := make([]int, 0, len(reqs))
	for _, rq := range reqs {
		out = append(out, len(r.eventsOf(t, rq)))
	}
	return out
}

func TestHTTPDelivery(t *testing.T) {
	const bw = 5 * time.Second
	t.Run("one batch, signed and unsigned", func(t *testing.T) {
		signed, plain := newReceiver(t, false), newReceiver(t, false)
		s, fa := newTestService(t, Options{})
		s.Apply(Config{Targets: []Target{
			{
				Name: "signed", URL: signed.url(), Secret: "s3cret-0123456789abc",
				Headers:  map[string]string{"X-Custom": "v1", "Authorization": "Bearer tok"},
				BatchMax: 3, BatchWait: bw,
			},
			{Name: "plain", URL: plain.url(), BatchMax: 3, BatchWait: bw},
		}})
		bodies := handleN(t, s, 1, 3)
		waitMetric(t, s, 3, "openstreamer_webhook_delivered_total", "target", "signed")
		waitMetric(t, s, 3, "openstreamer_webhook_delivered_total", "target", "plain")
		for _, r := range []*receiver{signed, plain} {
			reqs := r.requests()
			require.Len(t, reqs, 1, "one POST")
			assert.Equal(t, string(joined(bodies)), string(reqs[0].body))
			assert.Equal(t, "application/json", reqs[0].header.Get("Content-Type"))
			assert.Equal(t, "openstreamer/test", reqs[0].header.Get("User-Agent"))
		}
		h := signed.requests()[0].header
		assert.Equal(t, "v1", h.Get("X-Custom"))
		assert.Equal(t, "Bearer tok", h.Get("Authorization"))
		ts := h.Get("X-OpenStreamer-Timestamp")
		assert.Equal(t, strconv.FormatInt(testNow.Unix(), 10), ts)
		assert.Equal(t, sign("s3cret-0123456789abc", ts, signed.requests()[0].body), h.Get("X-OpenStreamer-Signature"))
		ph := plain.requests()[0].header
		assert.Empty(t, ph.Values("X-OpenStreamer-Timestamp"))
		assert.Empty(t, ph.Values("X-OpenStreamer-Signature"))
		assert.LessOrEqual(t, fa.count(bw), 2, "batch_max ended the waits early")
		st := statusOf(t, s, "signed")
		require.NotNil(t, st.LastDeliveredAt)
		assert.Equal(t, testNow, *st.LastDeliveredAt)
	})

	t.Run("batch_max and batch_wait", func(t *testing.T) {
		r := newReceiver(t, true)
		s, fa := newTestService(t, Options{})
		// parkedAt is the delivered count when the worker last parked on an
		// empty queue: waitParked(k) means it delivered k and looped back.
		var ent atomic.Pointer[entry]
		var parkedAt atomic.Int64
		parkedAt.Store(-1)
		s.waitHook = func(uint64) {
			if e := ent.Load(); e != nil {
				parkedAt.Store(int64(e.c.delivered.Load()))
			}
		}
		waitParked := func(k int64) {
			t.Helper()
			require.Eventually(t, func() bool { return parkedAt.Load() == k }, waitFor, time.Millisecond, "parked after %d", k)
		}
		s.Apply(Config{Targets: []Target{{Name: "ops", URL: r.url(), BatchMax: 2, BatchWait: bw}}})
		ent.Store(entryOf(s, "ops"))
		handleN(t, s, 1, 5)
		waitEntered(t, r.entered) // the first batch is held until all five are queued
		r.release()
		waitMetric(t, s, 5, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Equal(t, []int{2, 2, 1}, batchSizes(t, r))

		// A lone event waits for batch_wait.
		n := fa.count(bw)
		waitParked(5)
		handleN(t, s, 6, 1)
		timer := fa.await(t, bw, n+1)
		assert.Equal(t, 3, r.count(), "held by batch_wait")
		fa.fire(timer)
		waitMetric(t, s, 6, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Equal(t, []int{2, 2, 1, 1}, batchSizes(t, r))

		// batch_max events end the wait early.
		waitParked(6)
		handleN(t, s, 7, 1)
		fa.await(t, bw, n+2)
		handleN(t, s, 8, 1)
		waitMetric(t, s, 8, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Equal(t, []int{2, 2, 1, 1, 2}, batchSizes(t, r))

		// After a backoff with events queued, no batch_wait.
		r.status.Store(503)
		waitParked(8)
		handleN(t, s, 9, 1)
		fa.fire(fa.await(t, bw, n+3))
		backoff := fa.await(t, time.Second, 1)
		handleN(t, s, 10, 1)
		r.status.Store(200)
		fa.fire(backoff)
		waitMetric(t, s, 10, "openstreamer_webhook_delivered_total", "target", "ops")
		assert.Equal(t, n+3, fa.count(bw), "no batch_wait after the backoff")
		// The retry is the failed batch as it was (max_attempts counts its
		// attempts); event 10 follows in a batch of its own.
		assert.Equal(t, []int{2, 2, 1, 1, 2, 1, 1, 1}, batchSizes(t, r))
	})

	t.Run("tls with the given roots", func(t *testing.T) {
		var got atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			got.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
		t.Cleanup(srv.Close)
		pool := x509.NewCertPool()
		pool.AddCert(srv.Certificate())
		s, _ := newTestService(t, Options{RootCAs: pool})
		s.Apply(Config{Targets: []Target{{Name: "tls", URL: srv.URL + "/x"}}})
		handleN(t, s, 1, 1)
		waitMetric(t, s, 1, "openstreamer_webhook_delivered_total", "target", "tls")
		assert.EqualValues(t, 1, got.Load())
	})
}

func TestHTTPOutcomes(t *testing.T) {
	r := newReceiver(t, false)
	s, fa := newTestService(t, Options{MinBackoff: time.Second, MaxBackoff: 4 * time.Second})
	s.Apply(Config{Targets: []Target{{Name: "ops", URL: r.url()}}})
	delivered := 0.0
	deliver := func() {
		t.Helper()
		handleN(t, s, 1, 1)
		delivered++
		waitMetric(t, s, delivered, "openstreamer_webhook_delivered_total", "target", "ops")
	}

	for _, code := range []int{200, 204} {
		r.status.Store(int32(code))
		deliver()
	}

	for i, code := range []int{400, 413, 415, 422} {
		r.status.Store(int32(code))
		before := r.count()
		handleN(t, s, 1, 1)
		waitMetric(t, s, float64(i+1), "openstreamer_webhook_dropped_total", "target", "ops", "reason", "rejected")
		assert.Equal(t, fmt.Sprintf("status %d, batch rejected", code), statusOf(t, s, "ops").LastError)
		r.status.Store(200)
		deliver()
		assert.Equal(t, before+2, r.count(), "%d: no retry, the next batch sent", code)
	}
	assert.Equal(t, 4.0, metric(t, s, "openstreamer_webhook_failures_total", "target", "ops", "reason", "status_4xx"))
	assert.Zero(t, fa.count(time.Second), "a rejection waits no backoff")

	reasons := map[int]string{
		301: "status_other", 401: "status_4xx", 403: "status_4xx", 404: "status_4xx",
		408: "status_4xx", 429: "status_4xx", 500: "status_5xx", 503: "status_5xx",
	}
	want := map[string]float64{"status_4xx": 4}
	backoffs := 0
	for _, code := range []int{301, 401, 403, 404, 408, 429, 500, 503} {
		reason := reasons[code]
		r.status.Store(int32(code))
		handleN(t, s, 1, 1)
		want[reason]++
		waitMetric(t, s, want[reason], "openstreamer_webhook_failures_total", "target", "ops", "reason", reason)
		backoffs++
		timer := fa.await(t, time.Second, backoffs)
		le := statusOf(t, s, "ops").LastError
		if code == 301 {
			assert.Equal(t, "redirect not followed (status 301)", le)
		} else {
			assert.Equal(t, fmt.Sprintf("status %d", code), le)
		}
		assert.NotContains(t, le, "BODYTEXT")
		r.status.Store(200)
		fa.fire(timer)
		delivered++
		waitMetric(t, s, delivered, "openstreamer_webhook_delivered_total", "target", "ops")
	}
	st := statusOf(t, s, "ops")
	require.NotNil(t, st.LastErrorAt)
	assert.Equal(t, testNow, *st.LastErrorAt)

	t.Run("the backoff doubles, is capped and resets", func(t *testing.T) {
		start := len(fa.durations())
		r.status.Store(503)
		handleN(t, s, 1, 1)
		fa.fire(fa.await(t, time.Second, backoffs+1))
		fa.fire(fa.await(t, 2*time.Second, 1))
		fa.fire(fa.await(t, 4*time.Second, 1))
		last := fa.await(t, 4*time.Second, 2)
		assert.Equal(t, 2.0+4, metric(t, s, "openstreamer_webhook_failures_total", "target", "ops", "reason", "status_5xx"),
			"one failure per attempt")
		r.status.Store(200)
		fa.fire(last)
		delivered++
		waitMetric(t, s, delivered, "openstreamer_webhook_delivered_total", "target", "ops")
		r.status.Store(500)
		handleN(t, s, 1, 1)
		fa.await(t, time.Second, backoffs+2)
		assert.Equal(t, []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second, time.Second},
			fa.durations()[start:])
		r.status.Store(200)
	})

	t.Run("a closed port is a transport failure", func(t *testing.T) {
		s, fa := newTestService(t, Options{})
		dead, _ := closedURL(t, "/x")
		s.Apply(Config{Targets: []Target{{Name: "dead", URL: dead}}})
		handleN(t, s, 1, 1)
		fa.await(t, time.Second, 1)
		assert.Equal(t, 1.0, metric(t, s, "openstreamer_webhook_failures_total", "target", "dead", "reason", "transport"))
	})

	t.Run("every status", func(t *testing.T) {
		for code, want := range map[int]Reason{102: ReasonStatusOther, 302: ReasonStatusOther, 418: ReasonStatus4xx, 599: ReasonStatus5xx, 600: ReasonStatusOther} {
			f := asFailure(outcome(code))
			assert.Equal(t, want, f.reason, code)
			assert.False(t, f.permanent, code)
		}
		require.NoError(t, outcome(299))
	})

	t.Run("a URL that does not parse", func(t *testing.T) {
		k := newHTTPSink(Target{URL: "http://h/%zzPATH"}, New(Options{}))
		err := k.deliver(context.Background(), [][]byte{[]byte("{}")})
		var f *failure
		require.ErrorAs(t, err, &f)
		assert.Equal(t, ReasonTransport, f.reason)
		assert.NotContains(t, f.Error(), "PATH")
		assert.Equal(t, defaultBatchMax, k.batchMax())
		assert.Equal(t, defaultTimeout, k.timeout)
	})
}

func TestHTTPHungReceiver(t *testing.T) {
	r := newReceiver(t, true)
	s, _ := newTestService(t, Options{})
	s.Apply(Config{Targets: []Target{{Name: "hung", URL: r.url(), Timeout: 200 * time.Millisecond, Queue: 5}}})
	handleN(t, s, 1, 1)
	waitEntered(t, r.entered)

	evs := make([]events.Event, 49)
	bodies := make([][]byte, 49)
	for i := range evs {
		evs[i], bodies[i] = mkEvent(t, uint64(i+2), events.InputFailed.Type(), "cam")
	}
	returns(t, "Handle", func() {
		for i := range evs {
			s.Handle(evs[i], bodies[i])
		}
	})
	// The receiver holds its request until the test ends, whatever the
	// client's timeout did: Handle returned while it was held.
	assert.EqualValues(t, 1, r.active.Load(), "the request is still held")
	waitMetric(t, s, 1, "openstreamer_webhook_failures_total", "target", "hung", "reason", "timeout")
	assert.Equal(t, 45.0, metric(t, s, "openstreamer_webhook_dropped_total", "target", "hung", "reason", "overflow"))
	assert.Equal(t, 5, statusOf(t, s, "hung").Queued)
	assert.Equal(t, 5.0, metric(t, s, "openstreamer_webhook_queued", "target", "hung"))
	assert.Equal(t, "no response within 200ms", statusOf(t, s, "hung").LastError)
}

func TestHTTPNoRedirect(t *testing.T) {
	var second atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { second.Add(1) }))
	t.Cleanup(other.Close)
	var first atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		first.Add(1)
		http.Redirect(w, req, other.URL+"/next", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	s, fa := newTestService(t, Options{})
	s.Apply(Config{Targets: []Target{{Name: "ops", URL: srv.URL + "/hook", Headers: map[string]string{"X-K": "v"}}}})
	handleN(t, s, 1, 1)
	waitMetric(t, s, 1, "openstreamer_webhook_failures_total", "target", "ops", "reason", "status_other")
	fa.fire(fa.await(t, time.Second, 1))
	waitMetric(t, s, 2, "openstreamer_webhook_failures_total", "target", "ops", "reason", "status_other")
	assert.EqualValues(t, 2, first.Load())
	assert.Zero(t, second.Load(), "the redirect's target saw no request")
	assert.Equal(t, "redirect not followed (status 307)", statusOf(t, s, "ops").LastError)
	assert.Equal(t, 1, statusOf(t, s, "ops").Queued, "the batch stays")
}

func TestOrigin(t *testing.T) {
	for in, want := range map[string]string{
		"https://u:p@H.example:8443/a?b": "https://H.example:8443",
		"http://h/x":                     "http://h",
		"::bad":                          "",
		"HTTP://h:80/x#f":                "http://h:80",
		"http://[::1]:9000/p":            "http://[::1]:9000",
		"mailto:a@b":                     "",
		"":                               "",
	} {
		assert.Equal(t, want, Origin(in), in)
	}
}
