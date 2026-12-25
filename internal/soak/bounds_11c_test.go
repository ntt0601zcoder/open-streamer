package soak_test

import (
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// boundCases11c are the cases of the bounds that Task 11c files, each from a
// measure.
func boundCases11c() []boundCase {
	const mib = 1 << 20
	measured := func(edit func(u *soak.Uninstall, under bool)) func(*testing.T, bool) []soak.Finding {
		return func(t *testing.T, under bool) []soak.Finding {
			return soak.ForTestMeasured(t, func(u *soak.Uninstall) { edit(u, under) })
		}
	}
	either := func(reach, under int64) func(bool) int64 {
		return func(isUnder bool) int64 {
			if isUnder {
				return under
			}
			return reach
		}
	}
	dvr, state, webhooks, secret := either(750e6, 749e6), either(16*mib, 16*mib-1), either(4236248, 4236247), either(1, 0)
	return []boundCase{
		{Bound: "dvr-disk", Run: measured(func(u *soak.Uninstall, under bool) { u.DVRBytes = dvr(under) })}, // of 600 MB
		{Bound: "state-other", Run: measured(func(u *soak.Uninstall, under bool) { u.StateOtherBytes = state(under) })},
		{Bound: "webhook-file-size", Run: measured(func(u *soak.Uninstall, under bool) { u.WebhookFileBytes = webhooks(under) })}, // of 4 MiB
		{Bound: "secret", Case: "files", Run: measured(func(u *soak.Uninstall, under bool) { u.SecretFiles = int(secret(under)) })},
		{Bound: "secret", Case: "journal lines", Run: measured(func(u *soak.Uninstall, under bool) { u.SecretJournalLines = int(secret(under)) })},
	}
}
