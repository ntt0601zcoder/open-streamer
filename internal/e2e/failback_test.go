package e2e

import (
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// The fail-back to a file: a stream goes back to its first input by itself
// when that input is a VOD file shorter than the fail-back's hold, which it
// plays in a loop.

const (
	// failbackHold is the documented fail-back: an input above the active
	// one takes over once it has read for 10 s with no stall, at its next
	// video keyframe (a GOP of h264_aac.ts is 1 s).
	failbackHold = 10 * time.Second
	failbackGOP  = time.Second
	// failbackSlack covers the status polls and a loaded machine.
	failbackSlack = 3 * time.Second
	// failbackRetry is the longest wait before a failed input is tried
	// again.
	failbackRetry = 10 * time.Second
)

// TestFailbackToLoopingFile: input 0 is a VOD file of 6 s that is missing at
// the start, and input 1 a live UDP input, which becomes active. Once the
// file is there, input 0 opens again at its next retry and waits in
// standby, read at the file's own rate and not as fast as the disk serves
// it; its loops do not restart its hold, so it takes over within the hold
// and a GOP of its first frame, with input.switched {from: 1, to: 0, reason:
// failback}.
func TestFailbackToLoopingFile(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	dir := scratchDir(t)
	port := freeUDPPort(t)
	clip := fixtureBytes(t, "h264_aac.ts")
	hookCreate(t, m, spec.Stream{
		Name:    "loopback",
		Inputs:  []spec.Input{{URL: scratchInput(dir, "clip.ts")}, {URL: "udp://127.0.0.1:" + strconv.Itoa(port)}},
		Outputs: &spec.Outputs{HLS: true},
	})
	waitBound(t, port)
	sendLoop(t, port, clip)
	pollUntil(t, serverWait, func() bool {
		st := m.status(t, "loopback")
		return st.State == "running" && st.ActiveInput == 1
	}, "the backup is active")
	feed := openFeed(t, m, "input.switched")

	fxCopy(t, fxFixture("h264_aac.ts"), filepath.Join(dir, "clip.ts"))
	pollUntil(t, failbackRetry+failbackSlack, func() bool {
		return m.status(t, "loopback").InputStats[0].State == "standby"
	}, "input 0 is in standby")
	standby := time.Now()

	// The file's rate, its TS overhead included: the media alone is less.
	fileKbps := float64(len(clip)) * 8 / fixtureSpan(t, "h264_aac.ts").Seconds() / 1000
	peak := 0
	pollUntil(t, failbackHold+failbackGOP+failbackSlack, func() bool {
		st := m.status(t, "loopback")
		if in := st.InputStats[0]; in.State == "standby" {
			peak = max(peak, in.BitrateKbps)
		}
		return st.ActiveInput == 0
	}, "input 0 takes over")
	took := time.Since(standby)

	assert.GreaterOrEqual(t, took, failbackHold-failbackSlack, "input 0 waited out its hold")
	assert.Positive(t, peak, "the standby input was read")
	assert.LessOrEqual(t, float64(peak), 2*fileKbps,
		"the standby input is read at the file's rate (%.0f kbit/s), not faster", fileKbps)
	sw := hookOf(t, feed.wait(t, 1)[0])
	assert.Equal(t, []any{1, 0, "failback"}, []any{sw.From, sw.To, sw.Reason})
	st := m.status(t, "loopback")
	require.Equal(t, 0, st.ActiveInput)
	assert.Equal(t, "running", st.State)
	t.Logf("input 0 took over %v after its standby began; its peak bitrate in standby %d kbit/s (the file: %.0f)",
		took.Round(time.Millisecond), peak, fileKbps)
}
