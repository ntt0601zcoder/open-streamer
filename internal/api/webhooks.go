package api

import (
	"errors"
	"net/http"
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/webhook"
)

// Webhooks is what the webhook routes need (R-W15). With Options.Webhooks
// nil they answer 404 not_found.
type Webhooks interface {
	// WebhookStatus returns every target in config order, disabled ones
	// included, and the bus's counters.
	WebhookStatus() WebhooksStatus
	// TestWebhook queues one webhook.test event to the target name and
	// returns the event's id. Its error is ErrNotFound (or
	// webhook.ErrNoTarget) for an unknown or disabled target, also when
	// the target goes away or the service stops before the event is
	// queued, and ErrWebhookBusy when the event was dropped at once.
	TestWebhook(name string) (id string, err error)
}

// WebhooksStatus is the document of GET /api/v1/webhooks.
type WebhooksStatus struct {
	Targets []webhook.Status `json:"targets"` // [] when none
	Events  events.Stats     `json:"events"`
}

// ErrWebhookBusy is TestWebhook's error when the test event was dropped at
// once: every event the target's queue holds is in flight.
var ErrWebhookBusy = errors.New("api: the webhook target's queue is full")

// The webhook paths.
const (
	pathWebhooks    = "/api/v1/webhooks"
	pathWebhookTest = "/api/v1/webhooks/{name}/test"
)

func (a *API) webhookStatus(w http.ResponseWriter, r *http.Request) {
	if a.opt.Webhooks == nil {
		a.fail(w, r, ErrNotFound)
		return
	}
	st := a.opt.Webhooks.WebhookStatus()
	// A viewer reads the texts: scrubbed again here, on a copy, so the
	// service's value is not written to.
	st.Targets = slices.Clone(st.Targets)
	for i := range st.Targets {
		st.Targets[i].LastError = logging.Scrub(st.Targets[i].LastError)
	}
	if st.Targets == nil {
		st.Targets = []webhook.Status{}
	}
	writeJSON(w, http.StatusOK, st)
}

// testAccepted is the answer of a queued test event.
type testAccepted struct {
	ID string `json:"id"`
}

func (a *API) testWebhook(w http.ResponseWriter, r *http.Request) {
	if a.opt.Webhooks == nil {
		a.fail(w, r, ErrNotFound)
		return
	}
	id, err := a.opt.Webhooks.TestWebhook(r.PathValue("name"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	writeJSON(w, http.StatusAccepted, testAccepted{ID: id})
}
