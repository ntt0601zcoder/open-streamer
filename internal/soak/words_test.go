package soak_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestWords(t *testing.T) {
	words := soak.Words()
	require.True(t, slices.IsSorted(words))
	require.Len(t, slices.Compact(slices.Clone(words)), len(words))
	for _, w := range words {
		require.Regexp(t, `^[A-Za-z0-9]+([-_/][a-z0-9]+)*$`, w)
	}
	require.Subset(t, words, []string{
		"sample", "guard", "log", "planned", "active-input", "run-start", "stop-clock", "host-starved", "confirmed",
		"review-bound", "S2", "secret", "layout-path", "tool-journal", "http-5xx", "token-expired", "rate-limited",
		"thumbnailer", "no_input", "updated", "skipped", "adopted", "exit", "played", "failed", "unrecorded",
		"no-session", "uncounted", "bad-signature", "reset", "listed", "pinned", "paced", "off/b", "both/320",
		// ConsoleTab.Err, which the tab's spec writes and TailConsole copies.
		"timeout", "signed-out", "no-dashboard", "page-error", "other", "stopped",
		// The measure of sound against picture.
		"av", "paired", "unpaired", "no-sound",
		// The cases added on 2026-12-23.
		"metadata", "restarted", "admitted", "refused", "idle", "expired", "revoked", "unknown", "bounded", "over",
		"limit", "quiet", "lines", "info", "warn", "open", "closed", "set", "differs", "left-out", "filtered",
		"unfiltered", "first", "all", "playing", "cut",
	})
}
