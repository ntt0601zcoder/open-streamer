//go:build !unix

package e2e

import "testing"

// vodMkfifo skips: FIFOs need Unix.

// vodMkfifo skips the test: only Unix has FIFOs.
func vodMkfifo(t *testing.T, _ string) string {
	t.Helper()
	t.Skip("e2e: a FIFO needs Unix")
	return ""
}
