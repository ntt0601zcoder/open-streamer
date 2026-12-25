package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// backupKey is the stream key of cam's second push. The API shows it as it
// shows sinkKey, so only a target's name and place tell the masks apart.
const backupKey = "k0987654321"

// TestPushSwitch switches one of two push targets on and off again, as a
// console does: it reads the stream, whose keys are masked, changes
// disabled, a name or the order, and writes it back. A reader on every
// output and the other push see nothing of it, the target gets the stream
// only while it is on, and both keys stay in the config file with their
// targets.
func TestPushSwitch(t *testing.T) {
	m := serverWithStreams(t, "")
	cam := m.camAndSink(t)
	backupPush := "rtmp://" + m.addrs.RTMP + "/in/" + backupKey
	code, _ := m.put(t, spec.Stream{
		Name: "backup", Inputs: []spec.Input{{URL: backupPush + "?mode=listen"}}, Outputs: &spec.Outputs{HLS: true},
	})
	require.Equal(t, http.StatusCreated, code)
	cam.Outputs.Push = []spec.Push{{URL: m.sinkPush(), Name: "main"}, {URL: backupPush, Name: "backup", Disabled: true}}
	code, applied := m.put(t, cam)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "outputs", applied)

	r := openRow(t, m, "cam", outputRowOpt{watch: stream.OutHLS})
	m.running(t, "sink")
	// off checks that the target of the given name is shown as switched off
	// and has no series.
	off := func(name string) {
		t.Helper()
		st := m.status(t, "cam")
		i := slices.IndexFunc(st.Pushes, func(p stream.Push) bool { return p.Name == name })
		require.GreaterOrEqual(t, i, 0, "%s in %+v", name, st.Pushes)
		p := st.Pushes[i]
		assert.Equal(t, stream.Push{ID: p.ID, Name: name, Target: spec.RedactURL(backupPush), State: "disabled"}, p)
		assert.Empty(t, st.LastError)
		for _, s := range m.scrape(t) {
			assert.NotEqual(t, p.ID, s.Labels["target"], "%s: a target that is off has the series %s", name, s.Name)
		}
	}
	off("backup")
	require.Negative(t, m.status(t, "backup").ActiveInput, "a target that is off was pushed to")

	// edit writes the stream back as the API shows it, with one change.
	edit := func(change func(p []spec.Push)) {
		t.Helper()
		code, body := m.get(t, "/api/v1/streams/cam")
		require.Equal(t, http.StatusOK, code)
		require.NotContains(t, string(body), sinkKey)
		require.NotContains(t, string(body), backupKey)
		var sp spec.Stream
		require.NoError(t, json.Unmarshal(body, &sp))
		require.Len(t, sp.Outputs.Push, 2)
		require.Equal(t, sp.Outputs.Push[0].URL, sp.Outputs.Push[1].URL, "the two keys are shown alike")
		change(sp.Outputs.Push)
		code, applied := m.put(t, sp)
		r.edited()
		require.Equal(t, http.StatusOK, code)
		require.Equal(t, "outputs", applied)
		file := m.fileText(t)
		assert.Equal(t, 1, strings.Count(file, "/in/"+sinkKey+"\n"), "cam's key of sink")
		assert.Equal(t, 1, strings.Count(file, "/in/"+backupKey+"\n"), "cam's key of backup")
	}

	sleepUntil(r.start.Add(apiEdit))
	edit(func(p []spec.Push) { p[1].Disabled = false })
	m.running(t, "backup")
	pollUntil(t, serverWait, func() bool {
		p := m.status(t, "cam").Pushes
		return len(p) == 2 && p[1].State == "publishing" && p[1].Connects == 1
	}, "the target that was switched on is publishing")

	// Off again and renamed. A disabled target keeps its key through the
	// edits that follow, a reordering included.
	sleepUntil(r.start.Add(2 * apiEdit))
	edit(func(p []spec.Push) { p[1].Name, p[1].Disabled = "spare", true })
	off("spare")
	// backup has one input, so the pipeline waits longer than this row before
	// it calls the input failed: the frames say it is quiet.
	backupFrames := func() float64 {
		return m.metric(t, "openstreamer_stream_input_frames_total", "stream", "backup", "input", "0")
	}
	var quiet float64 // backup's frames once cam pushes no more
	pollUntil(t, apiEdit, func() bool {
		quiet = backupFrames()
		time.Sleep(500 * time.Millisecond)
		return backupFrames() == quiet
	}, "backup's input goes quiet within 5 s")
	require.Positive(t, quiet, "backup had cam's frames")
	edit(func(p []spec.Push) { p[0], p[1] = p[1], p[0] })
	require.Equal(t, "spare", m.status(t, "cam").Pushes[0].Name)
	edit(func(p []spec.Push) { p[0], p[1] = p[1], p[0] })
	r.settled(t)

	r.end(t)
	assertUninterrupted(t, r)
	assert.EqualValues(t, 1, r.last["pushes[0].connects"], "the other push kept its connection")
	assert.InDelta(t, quiet, backupFrames(), 0, "the target that is off stayed quiet")
}
