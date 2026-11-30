package server

import (
	"errors"
	"fmt"
	"time"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/config"
	"github.com/ntt0601zcoder/open-streamer/internal/events"
	"github.com/ntt0601zcoder/open-streamer/internal/webhook"
)

// fileRootKey is the restart_required key of a changed webhooks.file_root
// (R-W7, R-W9).
const fileRootKey = "webhooks.file_root"

// webhookConfig maps w.Resolved() to the service's config, with root (the
// started file_root) as FileRoot.
func webhookConfig(w config.Webhooks, root string) webhook.Config {
	w = w.Resolved()
	c := webhook.Config{FileRoot: root, Targets: make([]webhook.Target, len(w.Targets))}
	for i, t := range w.Targets {
		c.Targets[i] = webhook.Target{
			Name:      t.Name,
			URL:       t.URL,
			File:      t.File,
			Secret:    t.Secret,
			Headers:   t.Headers,
			Events:    t.Events,
			Streams:   t.Streams,
			Timeout:   time.Duration(t.TimeoutSec) * time.Second,
			BatchMax:  t.BatchMax,
			BatchWait: time.Duration(t.BatchWaitMS) * time.Millisecond,
			Queue:     t.Queue,
			MaxBytes:  t.MaxBytes,
			Keep:      t.Keep,
			Disabled:  t.Disabled,
		}
	}
	return c
}

// protectedFiles are the config file and the TLS files of the started
// server section: no file target writes them (R-W9).
func (s *Server) protectedFiles() []string {
	out := []string{s.path}
	for _, f := range []string{s.started.TLS.CertFile, s.started.TLS.KeyFile} {
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

// WebhookStatus returns every target in config order, disabled ones
// included, and the bus's counters (R-W15).
func (s *Server) WebhookStatus() api.WebhooksStatus {
	return api.WebhooksStatus{Targets: s.hooks.Status(), Events: s.bus.Stats()}
}

// TestWebhook queues one webhook.test event, outside the sequence, to the
// target name alone and returns its id. An unknown or disabled name, or one
// that goes away first, is webhook.ErrNoTarget (404); a test event dropped
// at once is api.ErrWebhookBusy (503).
func (s *Server) TestWebhook(name string) (string, error) {
	ev := events.WebhookTest.Detached(s.bus, "", events.Test{Target: name})
	// Encoded here first, so that the only other error Test returns is
	// the drop.
	if _, err := events.Encode(ev); err != nil {
		return "", fmt.Errorf("server: test webhook: %w", err)
	}
	if err := s.hooks.Test(name, ev); err != nil {
		if errors.Is(err, webhook.ErrNoTarget) {
			return "", err
		}
		return "", fmt.Errorf("server: test webhook: %w", api.ErrWebhookBusy)
	}
	return ev.ID, nil
}
