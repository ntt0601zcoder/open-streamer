package soak_test

// boundCases11a are the cases of the bounds that Task 11a files.
func boundCases11a() []boundCase {
	return pendingCases(
		"server-restart", "api-down", "metrics-parse", "stream-down", "stall", "recovery", "switch", "failback",
		"transcoder-exit", "stream-restart", "restart-recovery", "reboot-recovery", "tool-restarts",
		"paused-hours", "pauses", "starved-hours",
	)
}
