package soak_test

// boundCases11c are the cases of the bounds that Task 11c files. It adds a second case
// of secret, from the measure.
func boundCases11c() []boundCase {
	return pendingCases(
		"dvr-disk", "state-other", "webhook-file-size",
	)
}
