package load_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
)

func TestProbeMeasure(t *testing.T) {
	t.Parallel()
	p, g := testPlan(), soak.NewGuard(nil, "made-token")
	const u = "http://127.0.0.1:28080/live/abr-nv/index.m3u8"
	s, err := load.Probe(p, 1, u, g)
	require.NoError(t, err)
	decode := []string{"-map", "0:v", "-map", "0:a?", "-f", "null", "-"}
	assert.Equal(t, slices.Concat(
		[]string{"-nostats", "-loglevel", "error", "-progress", "pipe:1", "-copyts", "-t", "20", "-i", u},
		decode, avsync.Output("0:v:0", "0:a:0?"),
	), s.Args)
	assert.Equal(t, "probe-1", s.Name)
	assert.True(t, s.KeepStdout)
	assert.True(t, s.CountStderr)
	assert.False(t, s.Detach)
	assert.Empty(t, s.Mounts)

	for _, u := range []string{"http://127.0.0.1:28080/live/s-rtmp/index.mpd", "http://127.0.0.1:28080/live/s-rtmp/index.mpd?a=b"} {
		s, err = load.Probe(p, 0, u, g)
		require.NoError(t, err)
		assert.Equal(t, append([]string{"-nostats", "-loglevel", "error", "-t", "8", "-i", u}, decode...), s.Args)
		assert.False(t, s.KeepStdout)
		assert.True(t, s.CountStderr)
	}
	for _, s := range allSpecs(t) {
		assert.Equal(t, strings.HasPrefix(s.Name, "probe-"), s.KeepStdout, s.Name)
	}

	_, err = load.Probe(p, 0, u+"?token=made-token", g)
	require.ErrorIs(t, err, soak.ErrGuard)
	assert.NotContains(t, err.Error(), "made-token")
	for _, slot := range []int{-1, 2} {
		_, err = load.Probe(p, slot, u, g)
		require.Error(t, err)
	}
	assert.Equal(t, 20*time.Second, load.ProbeSpan)
	assert.Equal(t, 8*time.Second, load.DASHSpan)
	assert.Greater(t, load.FetchLimit, load.ProbeSpan)
}

func TestProbeRTSP(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ url, transport, input string }{
		{"rtsp://127.0.0.1:28554/live/soak-push", "tcp", "rtsp://127.0.0.1:28554/live/soak-push"},
		{"rtsps://127.0.0.1:25555/live/s-rtmps?transport=tcp", "tcp", "rtsps://127.0.0.1:25555/live/s-rtmps"},
		{"rtsp://127.0.0.1:25554/live/s-rtp?transport=udp", "udp", "rtsp://127.0.0.1:25554/live/s-rtp"},
		{"rtsp://127.0.0.1:25554/live/s-rtp?a=b&transport=udp&c=d", "udp", "rtsp://127.0.0.1:25554/live/s-rtp?a=b&c=d"},
	} {
		s, err := load.Probe(testPlan(), 0, tt.url, soak.NewGuard(nil))
		require.NoError(t, err)
		assert.Equal(t, []string{tt.transport}, after(s.Args, "-rtsp_transport"), tt.url)
		assert.Equal(t, []string{tt.input}, after(s.Args, "-i"), tt.url)
		assert.Less(t, slices.Index(s.Args, "-rtsp_transport"), slices.Index(s.Args, "-i"))
	}
	s, err := load.Probe(testPlan(), 0, "srt://127.0.0.1:29999?streamid=x&transport=live", soak.NewGuard(nil))
	require.NoError(t, err)
	assert.Equal(t, []string{"srt://127.0.0.1:29999?streamid=x&transport=live"}, after(s.Args, "-i"))
	assert.NotContains(t, s.Args, "-rtsp_transport")
}
