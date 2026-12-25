package stream

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/transcodetest"
)

// TestStatusBFramesCapped: the B-frame caps a transcoder child reports show
// in the stream's status, as transcoder.bframes_capped, and in the metric.
func TestStatusBFramesCapped(t *testing.T) {
	require.EqualValues(t, 2, transcodetest.Counters.BFramesCapped)
	r := newRig(t)
	fakeChild(t, &r.env, transcodetest.EnvCounters+"=1")
	s := r.start(ladderSpec("720"))
	waitState(t, s, "running")
	require.Eventually(t, func() bool {
		st := s.Status()
		return st.Transcoder != nil && st.Transcoder.BFramesCapped == 2
	}, waitFor, 5*time.Millisecond)
	b, err := json.Marshal(s.Status().Transcoder)
	require.NoError(t, err)
	assert.Contains(t, string(b), `"bframes_capped":2`)
	assert.Equal(t, float64(2), metric(t, s, "openstreamer_transcoder_bframes_capped_total"))
}
