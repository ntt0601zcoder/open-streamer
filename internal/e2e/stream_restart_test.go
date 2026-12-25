package e2e

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// The restart of one stream, POST /api/v1/streams/{name}/restart.

// restart is the route as m's user.
func restart(t *testing.T, m *harness, name string) apiResp {
	t.Helper()
	return m.do(t, http.MethodPost, "/api/v1/streams/"+name+"/restart", nil)
}

// restarted waits until the stream runs a generation after gen, and returns
// its status.
func restarted(t *testing.T, m *harness, name string, gen uint64) stream.Status {
	t.Helper()
	pollUntil(t, serverWait, func() bool { return m.status(t, name).Generation > gen }, "%s has a new generation", name)
	return m.running(t, name)
}

// TestStreamRestart: two restarts of cam at once are both answered 202 with
// its status, make one new generation or two, and cam plays again over HLS;
// the stream beside it runs on. The event and the metric say that an
// operator asked, once per restart, and nothing counts as a failure. A
// webhook target whose except_streams names a stream gets none of its
// events, a restart of it included. A viewer may not restart (403), an
// unknown stream is 404 and a disabled one 409.
func TestStreamRestart(t *testing.T) {
	t.Parallel()
	recv := hookReceiver(t)
	m := hookServer(t, "", hookHooks("", hookTarget("ops", recv.url, "except_streams: [quiet]")), false)
	src := []spec.Input{{URL: fixtureSource(t)}}
	for _, name := range []string{"cam", "quiet", "off"} {
		hookCreate(t, m, spec.Stream{Name: name, Disabled: name == "off", Inputs: src, Outputs: &spec.Outputs{HLS: true}})
	}
	before, beside := m.running(t, "cam"), m.running(t, "quiet")
	m.listed(t, "cam", 1)
	feed := openFeed(t, m, "stream.restarted")

	var wg sync.WaitGroup
	var got [2]apiResp
	for i := range got {
		wg.Go(func() { got[i] = restart(t, m, "cam") })
	}
	wg.Wait()
	for _, r := range got {
		require.Equal(t, http.StatusAccepted, r.code, "%s", e2eShow(r.body))
		var st stream.Status
		require.NoError(t, json.Unmarshal(r.body, &st), "%s", e2eShow(r.body))
		assert.Equal(t, "cam", st.Name)
	}
	st := restarted(t, m, "cam", before.Generation)
	assert.True(t, st.Since.After(before.Since))
	assert.Equal(t, before.Restarts, st.Restarts, "restarts counts failures alone")
	assert.Equal(t, before.Rebuilds, st.Rebuilds)
	m.listed(t, "cam", 1)

	n := m.metric(t, "openstreamer_stream_restarts_total", "stream", "cam", "reason", "operator")
	assert.Contains(t, []float64{1, 2}, n)
	assert.Zero(t, m.metric(t, "openstreamer_stream_restarts_total", "stream", "cam", "reason", "failure"))
	evs := feed.wait(t, int(n))
	require.Len(t, evs, int(n))
	for _, ev := range evs {
		assert.Equal(t, "cam", ev.Stream)
		assert.Equal(t, "operator", hookOf(t, ev).Reason)
	}
	sameGeneration(t, beside, m.status(t, "quiet"))

	gen := m.status(t, "quiet").Generation
	require.Equal(t, http.StatusAccepted, restart(t, m, "quiet").code)
	restarted(t, m, "quiet", gen)
	feed.wait(t, int(n)+1)
	// cam's next restart comes after quiet's in every queue.
	gen = m.status(t, "cam").Generation
	require.Equal(t, http.StatusAccepted, restart(t, m, "cam").code)
	restarted(t, m, "cam", gen)
	recv.waitFor(t, events.StreamRestarted.Type(), "cam", int(n)+1)
	for _, ev := range recv.all() {
		assert.NotEqual(t, "quiet", ev.Stream, "an event of a stream in except_streams: %s", ev.Type)
	}
	assert.NotEmpty(t, recv.events(events.ConfigApplied.Type()), "an event of no stream passes")

	for _, r := range []struct {
		what   string
		as     *harness
		stream string
		status int
		code   string
	}{
		{"a viewer", m.as(viewerUser, viewerPW), "cam", http.StatusForbidden, "forbidden"},
		{"no such stream", m, "none", http.StatusNotFound, "not_found"},
		{"a disabled stream", m, "off", http.StatusConflict, "not_running"},
	} {
		res := restart(t, r.as, r.stream)
		require.Equal(t, r.status, res.code, "%s: %s", r.what, e2eShow(res.body))
		code, _ := srvError(t, res)
		assert.Equal(t, r.code, code, r.what)
	}
}

// TestStreamRestartNewTranscoder: a restart of a ladder ends the real child
// and starts another, and the rendition has video again.
func TestStreamRestartNewTranscoder(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	hookCreate(t, m, srvLadder(fixtureSource(t), 180))
	tap := m.tap(t, "cam_180")
	pollUntil(t, serverWait, func() bool { return editVideo(tap) > 0 }, "cam_180 has video")
	before := m.status(t, "cam")
	pid, _ := editChild(t, before)

	require.Equal(t, http.StatusAccepted, restart(t, m, "cam").code)
	restarted(t, m, "cam", before.Generation)
	again := m.tap(t, "cam_180")
	pollUntil(t, serverWait, func() bool { return editVideo(again) > 0 }, "cam_180 has video again")
	now, spawns := editChild(t, m.status(t, "cam"))
	assert.NotEqual(t, pid, now, "the child is a new process")
	assert.Equal(t, uint64(1), spawns, "the first child of its generation")
}
