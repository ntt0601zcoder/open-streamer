package soak_test

// boundCases11r are the cases of the bounds that Task 11r files.
func boundCases11r() []boundCase {
	return pendingCases(
		"conform", "conform-persist", "pts-jump", "children-extra", "rss", "fds", "events-dropped", "dvr-dropped",
		"packager-errors", "rung-gaps", "disk-free", "log-volume", "secret", "scan-blind", "sample-blind",
		"webhook-dropped", "feed-overflow", "session-mismatch", "metric-mismatch", "encoder-fallback",
		"nvenc-sessions", "drift-breaks", "console-heap", "console-down", "row-silent", "window-error",
		"player-reconnects", "player-lost", "output-resyncs", "tool-rss", "heartbeat-sparse",
	)
}
