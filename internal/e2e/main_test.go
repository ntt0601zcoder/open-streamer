package e2e

import (
	"fmt"
	"os"
	"testing"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/transcodetest"
)

// TestMain runs the package's tests, then removes the harness's scratch
// directory (e2eScratch) when one was made. Later milestones add to it
// rather than make another. Under OS_TRANSCODE_FAKE=1 the test binary is the
// fake transcoder child instead, as internal/server's is: a server of
// TestSoakStreamRestart names it as its transcoder.
func TestMain(m *testing.M) {
	if os.Getenv("OS_TRANSCODE_FAKE") == "1" {
		transcodetest.Main()
	}
	code := m.Run()
	if e2eScratchMade != "" {
		if err := os.RemoveAll(e2eScratchMade); err != nil {
			fmt.Fprintf(os.Stderr, "e2e: removing the scratch directory: %v\n", e2ePathless(err))
		}
	}
	os.Exit(code)
}
