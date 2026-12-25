package server

import (
	"cmp"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/webhook"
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
			Name:          t.Name,
			URL:           t.URL,
			File:          t.File,
			Secret:        t.Secret,
			Headers:       t.Headers,
			Events:        t.Events,
			Streams:       t.Streams,
			ExceptStreams: t.ExceptStreams,
			Timeout:       time.Duration(t.TimeoutSec) * time.Second,
			BatchMax:      t.BatchMax,
			BatchWait:     time.Duration(t.BatchWaitMS) * time.Millisecond,
			Queue:         t.Queue,
			MaxAttempts:   t.MaxAttempts,
			MaxBytes:      t.MaxBytes,
			Keep:          t.Keep,
			Disabled:      t.Disabled,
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
	// Detached counts webhook.test in events_published_total even for a
	// name that turns out unknown below.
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

// pathForms returns the config file's path as given, absolute (abs) and
// with its links resolved, without repeats or empty forms, longest first:
// config.File's errors name it as given (its name) or resolved (what it
// opens), and replacing the longest first keeps a shorter form from cutting
// a longer one.
func pathForms(given, abs string) []string {
	forms := []string{given, abs}
	if real, err := filepath.EvalSymlinks(abs); err == nil {
		if real, err = filepath.Abs(real); err == nil {
			forms = append(forms, real)
		}
	}
	return longestFirst(forms)
}

// longestFirst returns paths without repeats or empty ones, longest first.
func longestFirst(paths []string) []string {
	out := slices.DeleteFunc(slices.Clone(paths), func(p string) bool { return p == "" })
	slices.SortFunc(out, func(a, b string) int { return cmp.Or(cmp.Compare(len(b), len(a)), cmp.Compare(a, b)) })
	return slices.Compact(out)
}

// hideConfigPath returns text with every form of the config file's path
// replaced by "the config file": an event leaves the host, and a
// *PathError repeats the path (R-W6, no host path in an event).
func (s *Server) hideConfigPath(text string) string {
	for _, p := range s.configNames {
		text = strings.ReplaceAll(text, p, "the config file")
	}
	return text
}

// configErr is err with every path of the config file hidden in its text:
// each path an os error of its tree carries (the file, its temp file, its
// directory) and every form of the file's path written into a message read
// "the config file". errors.Is and errors.As still see err. No log line,
// status, event or response holds a host path.
func (s *Server) configErr(err error) error {
	if err == nil {
		return nil
	}
	return &hiddenErr{err: err, text: s.hideConfigPath(logging.HidePaths(err, "the config file"))}
}

// hiddenErr is an error with a text of its own in place of its cause's.
type hiddenErr struct {
	err  error
	text string
}

func (e *hiddenErr) Error() string { return e.text }
func (e *hiddenErr) Unwrap() error { return e.err }

// hideTLSPaths returns text with the started TLS files' paths replaced by
// their keys, the longer path first, as hideConfigPath does for the config
// file.
func (s *Server) hideTLSPaths(text string) string {
	key := map[string]string{
		s.started.TLS.CertFile: "server.tls.cert_file",
		s.started.TLS.KeyFile:  "server.tls.key_file",
	}
	for _, p := range longestFirst([]string{s.started.TLS.CertFile, s.started.TLS.KeyFile}) {
		text = strings.ReplaceAll(text, p, key[p])
	}
	return text
}
