package soak_test

// boundCases11k are the cases of the bounds that Task 11k files.
func boundCases11k() []boundCase {
	return pendingCases(
		"decode-errors", "dvr-size", "dvr-gap", "auth-open", "token-bypass", "webhook-missing",
		"webhook-signature", "edit-outcome", "runtime-reap", "thumbnail-age", "docs-read",
		"av-offset", "av-offset-relay", "av-offset-push", "av-creep", "av-marks", "av-silent",
	)
}
