package e2e

import (
	"fmt"
	"os"
	"testing"
)

// TestMain runs the package's tests, then removes the harness's scratch
// directory (e2eScratch) when one was made. Later milestones add to it
// rather than make another.
func TestMain(m *testing.M) {
	code := m.Run()
	if e2eScratchMade != "" {
		if err := os.RemoveAll(e2eScratchMade); err != nil {
			fmt.Fprintf(os.Stderr, "e2e: removing the scratch directory: %v\n", e2ePathless(err))
		}
	}
	os.Exit(code)
}
