package autopublish

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// R-TP18's runtime series, by template; ended by reason; no_reader
// counted through the registry's OnExpire. No label holds a path, a
// refused name, an address or a token.
func TestCollect(t *testing.T) {
	e := newEnv(t)
	for _, c := range []struct{ path, tok string }{
		{"cams/m1", ""}, {"cams/m2", ""}, {"x/hd/m3", tok(t, "x-hd-m3", "")},
	} {
		_, err := e.svc.Resolve(req(sessions.RTMP, c.path, c.tok))
		require.NoError(t, err)
	}
	_, err := e.svc.Resolve(req(sessions.RTMP, "x/hd/s3cr3tpath", ""))
	require.Error(t, err)
	require.True(t, e.streams.StopRuntime("cams-m1", stream.EndIdle))

	find := func(name string, labels ...string) float64 {
		t.Helper()
		v, ok := metricstest.Find(collect(t, e.svc.Collect), name, labels...)
		require.True(t, ok, "%s %v", name, labels)
		return v
	}
	assert.InDelta(t, 1, find("openstreamer_runtime_streams", "template", "cams"), 0)
	assert.InDelta(t, 1, find("openstreamer_runtime_streams", "template", "hd"), 0)
	assert.InDelta(t, 2, find("openstreamer_runtime_streams_created_total", "template", "cams"), 0)
	assert.InDelta(t, 1, find("openstreamer_runtime_streams_created_total", "template", "hd"), 0)
	assert.InDelta(t, 1, find("openstreamer_runtime_streams_ended_total", "template", "cams", "reason", "idle"), 0)
	for _, r := range []string{"replaced", "template_removed", "limit"} {
		assert.InDelta(t, 0, find("openstreamer_runtime_streams_ended_total", "template", "cams", "reason", r), 0)
	}

	// A removed template's series stay; a template without prefixes has
	// none.
	e.streams.mu.Lock()
	delete(e.streams.tmpls, "hd")
	e.streams.tmpls["plain"] = spec.Template{Name: "plain"}
	e.streams.mu.Unlock()
	require.True(t, e.streams.StopRuntime("x-hd-m3", stream.EndTemplateRemoved))
	e.svc.Configure(e.streams.Templates())
	assert.InDelta(t, 0, find("openstreamer_runtime_streams", "template", "hd"), 0)
	assert.InDelta(t, 1, find("openstreamer_runtime_streams_ended_total", "template", "hd", "reason", "template_removed"), 0)
	for _, s := range collect(t, e.svc.Collect) {
		assert.NotEqual(t, "plain", s.Labels["template"])
		for _, v := range s.Labels {
			assert.False(t, strings.Contains(v, "/") || strings.Contains(v, "s3cr3t") || strings.Contains(v, "192.0.2"), v)
		}
	}

	// no_reader: a parked publisher no reader took, at ParkTimeout.
	tk, err := e.svc.Resolve(req(sessions.SRT, "cams/m4", ""))
	require.NoError(t, err)
	p := newPub("srt")
	require.NoError(t, e.svc.Publish(tk, p))
	require.Eventually(t, p.closed, waitFor+5*time.Second, 10*time.Millisecond)
	require.Eventually(t, func() bool { return e.refused(t, sessions.SRT, "no_reader") == 1 }, waitFor, time.Millisecond)
	e.waitPublishes(t, 0)
}
