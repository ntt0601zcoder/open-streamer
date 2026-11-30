//go:build !unix

package e2e

import "testing"

// m61Mkfifo skips the test: only Unix has FIFOs.
func m61Mkfifo(t *testing.T, _ string) string {
	t.Helper()
	t.Skip("e2e: a FIFO needs Unix")
	return ""
}
