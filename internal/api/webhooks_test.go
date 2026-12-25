package api

import (
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/webhook"
)

// fakeWebhooks is the webhook service behind the routes: the target ops
// (http) and audit (file, disabled) by default.
type fakeWebhooks struct {
	mu      sync.Mutex
	be      *fakeBackend // the calls are recorded in its list too
	status  WebhooksStatus
	enabled map[string]bool
	err     error // what TestWebhook returns when set
	tested  []string
	n       int
}

func newFakeWebhooks(be *fakeBackend) *fakeWebhooks {
	at := time.Date(2026, 11, 26, 11, 0, 0, 0, time.UTC)
	return &fakeWebhooks{
		be: be,
		status: WebhooksStatus{
			Targets: []webhook.Status{
				{Name: "ops", Kind: "http", Target: "https://hooks.example:8443", Queued: 2, Delivered: 7, Failures: 1, Dropped: 3, LastError: "status 503", LastErrorAt: &at, LastDeliveredAt: &at},
				{Name: "audit", Kind: "file", Target: "sub/events.jsonl", Disabled: true},
			},
			Events: events.Stats{Published: 12, Dropped: 1},
		},
		enabled: map[string]bool{"ops": true},
	}
}

func (f *fakeWebhooks) record(s string) {
	f.be.mu.Lock()
	defer f.be.mu.Unlock()
	f.be.call(s)
}

func (f *fakeWebhooks) WebhookStatus() WebhooksStatus {
	f.record("WebhookStatus")
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.status
}

func (f *fakeWebhooks) TestWebhook(name string) (string, error) {
	f.record("TestWebhook " + name)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.tested = append(f.tested, name)
	if f.err != nil {
		return "", f.err
	}
	if !f.enabled[name] {
		return "", fmt.Errorf("fake: test %q: %w", name, ErrNotFound)
	}
	f.n++
	return fmt.Sprintf("boot-t%d", f.n), nil
}

func (f *fakeWebhooks) testedList() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.tested...)
}

func TestWebhookRoutes(t *testing.T) {
	const testPath = "/api/v1/webhooks/ops/test"

	t.Run("status", func(t *testing.T) {
		e := newEnv(t)
		rec := e.do(http.MethodGet, pathWebhooks, viewer...)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		var got WebhooksStatus
		decodeStrict(t, rec.Body.Bytes(), &got)
		assert.Equal(t, e.hooks.status, got)
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, pathWebhooks, editor...).Code)
		assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathWebhooks).Code)
		// Absent times stay absent.
		assert.NotContains(t, rec.Body.String(), `"last_error_at":null`)
		assert.Contains(t, rec.Body.String(), `"events":{"published":12,"dropped":1}`)
	})

	t.Run("no targets is []", func(t *testing.T) {
		e := newEnv(t)
		e.hooks.status = WebhooksStatus{}
		rec := e.do(http.MethodGet, pathWebhooks, viewer...)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.JSONEq(t, `{"targets":[],"events":{"published":0,"dropped":0}}`, rec.Body.String())
	})

	t.Run("last_error is scrubbed", func(t *testing.T) {
		e := newEnv(t)
		e.hooks.status.Targets[0].LastError = "dial rtsp://u:hunter2@h/a: refused"
		rec := e.do(http.MethodGet, pathWebhooks, viewer...)
		require.Equal(t, http.StatusOK, rec.Code)
		assert.NotContains(t, rec.Body.String(), "hunter2")
		assert.Equal(t, "dial rtsp://u:hunter2@h/a: refused", e.hooks.status.Targets[0].LastError, "the service's value is not written to")
	})

	t.Run("test", func(t *testing.T) {
		e := newEnv(t)
		rec := e.do(http.MethodPost, testPath, editor...)
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		var got struct {
			ID string `json:"id"`
		}
		decodeStrict(t, rec.Body.Bytes(), &got)
		assert.Equal(t, "boot-t1", got.ID)

		rec = e.do(http.MethodPost, testPath, viewer...)
		require.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, codeForbidden, errOf(t, rec).Code)

		rec = e.do(http.MethodPost, testPath, basic("ops", edPass))
		require.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, "the X-Requested-By header is required", errOf(t, rec).Message)
		assert.Equal(t, []string{"ops"}, e.hooks.testedList(), "neither the viewer's nor the headerless request reached the service")
	})

	t.Run("unknown and disabled names", func(t *testing.T) {
		e := newEnv(t)
		for _, name := range []string{"nope", "audit"} {
			rec := e.do(http.MethodPost, "/api/v1/webhooks/"+name+"/test", editor...)
			require.Equal(t, http.StatusNotFound, rec.Code, name)
			doc := errOf(t, rec)
			assert.Equal(t, codeNotFound, doc.Code)
			assert.Equal(t, "not found", doc.Message)
		}
		// The service's own sentinel maps the same way.
		e.hooks.err = fmt.Errorf("webhook: test %q: %w", "ops", webhook.ErrNoTarget)
		rec := e.do(http.MethodPost, testPath, editor...)
		require.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, codeNotFound, errOf(t, rec).Code)
	})

	t.Run("dropped at once is 503", func(t *testing.T) {
		e := newEnv(t)
		e.hooks.err = fmt.Errorf("adapter: %w", ErrWebhookBusy)
		rec := e.do(http.MethodPost, testPath, editor...)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		doc := errOf(t, rec)
		assert.Equal(t, codeUnavailable, doc.Code)
		assert.Equal(t, "the target's queue is full; try again", doc.Message)
		// Any other error is an internal one, and says nothing.
		e.hooks.err = fmt.Errorf("webhook: test: %s", "https://u:pw@h/secret-path")
		rec = e.do(http.MethodPost, testPath, editor...)
		require.Equal(t, http.StatusInternalServerError, rec.Code)
		assert.Equal(t, msgInternal, errOf(t, rec).Message)
		assert.NotContains(t, rec.Body.String(), "secret-path")
	})

	t.Run("no service", func(t *testing.T) {
		e := newEnv(t)
		e.api.opt.Webhooks = nil
		for _, req := range []struct{ method, target string }{
			{http.MethodGet, pathWebhooks},
			{http.MethodPost, testPath},
		} {
			rec := e.do(req.method, req.target, editor...)
			require.Equal(t, http.StatusNotFound, rec.Code, req.target)
			assert.Equal(t, codeNotFound, errOf(t, rec).Code)
		}
		assert.Empty(t, e.hooks.testedList())
	})

	t.Run("request counter", func(t *testing.T) {
		e := newEnv(t)
		e.do(http.MethodGet, pathWebhooks, viewer...)
		e.do(http.MethodPost, testPath, editor...)
		e.do(http.MethodPost, "/api/v1/webhooks/nope/test", editor...)
		e.do(http.MethodPost, testPath, viewer...)
		assert.InDelta(t, 1, e.counter(requestsTotal, "method", "GET", "route", "/api/v1/webhooks", "code", "200"), 0)
		assert.InDelta(t, 1, e.counter(requestsTotal, "method", "POST", "route", "/api/v1/webhooks/{name}/test", "code", "202"), 0)
		assert.InDelta(t, 1, e.counter(requestsTotal, "method", "POST", "route", "/api/v1/webhooks/{name}/test", "code", "404"), 0)
		assert.InDelta(t, 1, e.counter(requestsTotal, "method", "POST", "route", "/api/v1/webhooks/{name}/test", "code", "403"), 0)
		for _, s := range e.samples() {
			assert.NotContains(t, s.Labels["route"], "ops", "no target name in a label")
		}
	})
}
