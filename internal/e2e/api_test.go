package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// The API scenarios run the whole server (internal/server) from one config file
// and drive it over its API, with Basic credentials: they prove M5's done
// criterion, "a spec created over the API serves every output; editing outputs
// does not interrupt other outputs". The only in-process access is the tap (a
// lossless subscriber of the hub a stream serves, which the captures are
// compared with) and the packager's identity; a hand edit is a write to the
// file.
//
// The source of every stream is testdata/fixtures/h264_aac.ts as a VOD
// input of the fixtures mount: it is paced in real time, and each 6 s loop
// is one epoch change, which every reader must survive too. A scenario's
// file source against a server is fixtureSource or scratchURL, never a file
// input (R-V19).

// apiEdit is the time from the readers' start to the first edit, and
// from the first edit to the second.
const apiEdit = 5 * time.Second

// TestAPIEveryOutput creates two streams over the API on a server that
// started with none: sink, an RTMP listen input, and cam, the looping
// fixture with every output on and a push to sink. Every output of cam
// plays for 8 s without a violation, across an epoch change, and sink's HLS
// carries what cam pushed.
func TestAPIEveryOutput(t *testing.T) {
	m := serverWithStreams(t, "")
	m.camAndSink(t)
	p, err := config.Parse([]byte(m.fileText(t)), config.Options{RequiredIterations: hashIter})
	require.NoError(t, err)
	names := make([]string, 0, len(p.Doc.Streams))
	for _, sp := range p.Doc.Streams {
		names = append(names, sp.Name)
	}
	assert.ElementsMatch(t, []string{"cam", "sink"}, names, "both streams are in the config file")

	m.running(t, "cam")
	m.listed(t, "cam", 1)
	const span = 8 * time.Second
	segmented := map[string]<-chan srvSeg{}
	for _, f := range srvFormats {
		segmented[f.name] = m.readSegmented(f.name, "cam", span)
	}
	sessions := map[stream.Output]<-chan capResult{}
	for _, out := range srvSessions {
		sessions[out] = m.readSession(out, "cam", span)
	}
	for _, f := range srvFormats {
		select {
		case r := <-segmented[f.name]:
			epochs := avEpochs(t, f.name, r.c, r.err)
			assert.GreaterOrEqual(t, epochs, 2, "%s: an epoch change survived", f.name)
			t.Logf("%-8s %s", f.name, kindCounts(r.c.Frames))
		case <-time.After(span + 2*readLimit):
			require.Fail(t, f.name+" did not return")
		}
	}
	for _, out := range srvSessions {
		select {
		case r := <-sessions[out]:
			avEpochs(t, string(out), r.c, r.err)
			// The file loops every 6 s, so 7 s of video cross a loop: an
			// epoch change, which RTMP carries as a new capture epoch and
			// the others as continuing timestamps.
			v, _ := byKind(r.c.Frames, media.KindVideo)
			assert.GreaterOrEqual(t, len(v), 7*25, "%s: the capture crosses a loop of the file", out)
			t.Logf("%-8s %s", out, kindCounts(r.c.Frames))
		case <-time.After(span + 2*readLimit):
			require.Fail(t, string(out)+" did not return")
		}
	}

	// sink has frames: the push arrived and the listen input took it.
	m.running(t, "sink")
	m.listed(t, "sink", 1)
	r := <-m.readSegmented(pathHLSTS, "sink", 0)
	avEpochs(t, "sink's HLS", r.c, r.err)

	st := m.status(t, "cam")
	assert.Equal(t, "running", st.State)
	assert.Equal(t, 0, st.ActiveInput)
	assert.Len(t, st.Tracks, 2)
	require.Len(t, st.Pushes, 1)
	assert.Equal(t, "publishing", st.Pushes[0].State)
	assert.EqualValues(t, 1, st.Pushes[0].Connects)

	code, body := m.get(t, "/api/v1/streams")
	require.Equal(t, http.StatusOK, code)
	var list struct {
		Streams []spec.Stream `json:"streams"`
	}
	require.NoError(t, json.Unmarshal(body, &list), "%s", e2eShow(body))
	require.Len(t, list.Streams, 2)
	assert.Equal(t, "cam", list.Streams[0].Name)
	assert.Equal(t, "sink", list.Streams[1].Name)
	assert.NotContains(t, string(body), sinkKey, "the list is redacted")
}

// editRow is one row of TestAPIEditOutputs.
type editRow struct {
	name string
	outs []stream.Output       // the row's own outputs: what its edit turns off
	off  func(o *spec.Outputs) // the first edit
	// watch is the output whose packager stays for the whole row; "" when
	// the edit stops the packager.
	watch stream.Output
}

// TestAPIEditOutputs is the done criterion's second half, one output at a
// time: with a reader on every output of cam, an edit turns one output off
// and a second one turns it back on, as per-stream PUTs. The row's own
// output ends and comes back; every other reader is held to the
// capture-to-tap table of assertUninterrupted, and the counters say that
// nothing else was touched.
func TestAPIEditOutputs(t *testing.T) {
	rows := []editRow{
		{"rtsp", []stream.Output{stream.OutRTSP}, func(o *spec.Outputs) { o.RTSP = false }, stream.OutHLS},
		{"rtmp", []stream.Output{stream.OutRTMP}, func(o *spec.Outputs) { o.RTMP = false }, stream.OutHLS},
		{"srt", []stream.Output{stream.OutSRT}, func(o *spec.Outputs) { o.SRT = false }, stream.OutHLS},
		{"httpts", []stream.Output{stream.OutHTTPTS}, func(o *spec.Outputs) { o.HTTPTS = false }, stream.OutHLS},
		{"hls", []stream.Output{stream.OutHLS}, func(o *spec.Outputs) { o.HLS = false }, stream.OutDASH},
		{"dash", []stream.Output{stream.OutDASH}, func(o *spec.Outputs) { o.DASH = false }, stream.OutHLS},
		{"hls+dash", []stream.Output{stream.OutHLS, stream.OutDASH}, func(o *spec.Outputs) { o.HLS, o.DASH = false, false }, ""},
		{"push", nil, func(o *spec.Outputs) { o.Push = nil }, stream.OutHLS},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			editOutputs(t, row)
		})
	}
}

func editOutputs(t *testing.T, row editRow) {
	m := serverWithStreams(t, "")
	cam := m.camAndSink(t)
	r := openRow(t, m, "cam", outputRowOpt{watch: row.watch})
	session := len(row.outs) == 1 && slices.Contains(srvSessions, row.outs[0])
	own := func(out stream.Output) bool { return slices.Contains(row.outs, out) }
	first, _ := m.srv.Manager().Packager(stream.OutHLS, "cam")
	require.NotNil(t, first)

	// The first edit: the row's output off.
	edited := cam.Clone()
	row.off(edited.Outputs)
	sleepUntil(r.start.Add(apiEdit))
	code, applied := m.put(t, edited)
	r.edited()
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "outputs", applied)
	second := r.start.Add(2 * apiEdit)
	sinkFrames := func() float64 {
		return m.metric(t, "openstreamer_stream_input_frames_total", "stream", "sink", "input", "0")
	}
	switch {
	case session:
		// The row's own reader ends, and a new session is refused until
		// the second edit.
		r.ownEnds(t, row.outs[0])
		m.refused(t, row.outs[0], "cam")
		sleepUntil(second.Add(-time.Second))
		m.refused(t, row.outs[0], "cam")
	case row.name == "push":
		assert.Empty(t, m.status(t, "cam").Pushes, "no push")
		// sink has one input, so the pipeline waits longer than this row
		// before it calls the input failed: the frames say it is quiet.
		pollUntil(t, apiEdit, func() bool {
			quiet := sinkFrames()
			time.Sleep(500 * time.Millisecond)
			return sinkFrames() == quiet
		}, "sink's input goes quiet within 5 s")
	default:
		// HLS is hls/* and cmaf/*.m3u8, DASH is cmaf/*.mpd: an output that
		// is off answers 404 at once, the other one still plays.
		for _, f := range srvFormats {
			want := http.StatusOK
			if own(f.out) {
				want = http.StatusNotFound
			}
			assert.Equal(t, want, m.mediaGet(t, m.live("cam")+f.file).code, f.file)
		}
		if own(stream.OutHLS) {
			assert.Equal(t, http.StatusNotFound, m.mediaGet(t, m.live("cam")+"cmaf/video.m3u8").code, "any cmaf/*.m3u8")
		}
		for _, out := range row.outs {
			_, ok := m.srv.Manager().Packager(out, "cam")
			assert.False(t, ok, "no packager for %s", out)
			r.ownSegmentedEnd(t, out, apiEdit)
		}
	}

	// The second edit: back on, and the output works again.
	sleepUntil(second)
	var before float64 // sink's frames of the first pusher, the last ones too
	if row.name == "push" {
		before = sinkFrames()
	}
	code, applied = m.put(t, cam)
	r.edited()
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "outputs", applied)
	switch {
	case session:
		m.fresh(t, row.outs[0], "cam")
		r.fresh[row.outs[0]]++
	case row.name == "push":
		pollUntil(t, serverWait, func() bool {
			p := m.status(t, "cam").Pushes
			return len(p) == 1 && p[0].State == "publishing" && m.status(t, "sink").ActiveInput == 0 && sinkFrames() > before
		}, "the new pusher publishes and sink's input is back")
	default:
		m.listed(t, "cam", 2)
		// With both off and on again, a new packager started in the middle
		// of the stream, on the hub's cached GOP: it joins (live.Options.Join),
		// so its first segment starts every track at the keyframe.
		for _, out := range row.outs {
			m.fresh(t, out, "cam")
		}
		now, ok := m.srv.Manager().Packager(stream.OutHLS, "cam")
		require.True(t, ok)
		if len(row.outs) == 2 {
			assert.NotSame(t, first, now, "a new packager serves after both outputs were off")
		} else {
			assert.Same(t, first, now, "the packager stayed while one of HLS and DASH was on")
		}
	}
	r.settled(t, row.outs...)

	r.end(t, row.outs...)
	assertUninterrupted(t, r, row.outs...)
	// In every row but push the pusher kept its one connection for the
	// whole row; in push it is the new pusher's first.
	assert.EqualValues(t, 1, r.last["pushes[0].connects"], "pushes[0].connects at the end")
}

// TestAPIRebuildIsTheOtherRoute is the contrast that keeps
// TestAPIEditOutputs honest: an edit outside outputs rebuilds the stream,
// and then a reader does end. Up to the rebuild it lost nothing, and
// afterwards every output plays again from the new generation.
func TestAPIRebuildIsTheOtherRoute(t *testing.T) {
	m := serverWithStreams(t, "")
	cam := allOutputsSpec("cam", fixtureSource(t))
	code, applied := m.put(t, cam)
	require.Equal(t, http.StatusCreated, code)
	require.Equal(t, "created", applied)
	m.running(t, "cam")
	tap := m.tap(t, "cam")
	got := readPlay(m.url(stream.OutRTMP, "cam"))
	pollUntil(t, serverWait, func() bool { return m.metric(t, "openstreamer_output_sessions", "output", "rtmp") == 1 }, "the player is connected")
	require.EqualValues(t, 1, m.status(t, "cam").Generation)
	time.Sleep(3 * time.Second)

	// An edit of the inputs alone is applied in place; this layout keeps
	// both kinds and is not the default, so it rebuilds.
	cam.Layout = []string{"audio", "video"}
	code, applied = m.put(t, cam)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "rebuild", applied)
	c := waitCap(t, "the RTMP player", got)
	require.NoError(t, c.err)
	assert.Empty(t, c.c.Violations)
	select {
	case <-tap.done:
	case <-time.After(serverWait):
		require.Fail(t, "the tap did not end: the old hub was not closed")
	}
	assertMatchesHub(t, stepFrames(tap.wait(t, "the tap")), c.c.Frames)

	st := m.running(t, "cam")
	assert.EqualValues(t, 2, st.Generation)
	assert.EqualValues(t, 1, st.Rebuilds)
	m.listed(t, "cam", 2)
	for _, out := range []stream.Output{stream.OutHLS, stream.OutDASH, stream.OutHTTPTS, stream.OutRTMP, stream.OutRTSP, stream.OutSRT} {
		m.fresh(t, out, "cam")
	}
	assert.EqualValues(t, 2, m.status(t, "cam").Generation)
}

// apiOther is the stream of the config-editor scenarios that no edit
// touches: a tap and an RTMP player for its whole life.
type apiOther struct {
	m    *harness
	tap  *hubRecorder
	rtmp <-chan capResult
}

func openOther(t *testing.T, m *harness) *apiOther {
	t.Helper()
	m.running(t, "other")
	o := &apiOther{m: m, tap: m.tap(t, "other")}
	o.rtmp = readPlay(m.url(stream.OutRTMP, "other"))
	pollUntil(t, serverWait, func() bool { return m.metric(t, "openstreamer_output_sessions", "output", "rtmp") == 1 }, "other's player is connected")
	return o
}

// end requires that other is still in its first generation with its player
// running, deletes it, and holds the player to the tap frame for frame.
func (o *apiOther) end(t *testing.T) {
	t.Helper()
	st := o.m.status(t, "other")
	assert.EqualValues(t, 1, st.Generation, "other's generation never moved")
	assert.Zero(t, st.Restarts+st.Rebuilds)
	select {
	case c := <-o.rtmp:
		require.Fail(t, "other's player ended by itself", "%v", e2eShow(c.err))
	default:
	}
	o.m.del(t, "other")
	c := waitCap(t, "other's player", o.rtmp)
	require.NoError(t, c.err)
	assert.Empty(t, c.c.Violations)
	select {
	case <-o.tap.done:
	case <-time.After(serverWait):
		require.Fail(t, "other's tap did not end")
	}
	assertMatchesHub(t, stepFrames(o.tap.wait(t, "other's tap")), c.c.Frames)
}

// editorSetup starts a server and gives it the commented streams of the
// config-editor scenarios through PUT /api/v1/config (the push and the
// listen input name the RTMP listener, whose port only a started server
// knows). It returns the text in force.
func editorSetup(t *testing.T) (*harness, string) {
	t.Helper()
	m := serverWithStreams(t, "")
	text, etag := m.configText(t)
	require.Contains(t, text, "streams: []\n")
	streams := m.editorStreams(t)
	text = strings.Replace(text, "streams: []\n", streams, 1)
	file := replaceOnce(t, m.fileText(t), "streams: []\n", streams)
	code, res := m.putConfig(t, text, etag)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, []stream.Outcome{{Name: "cam", Applied: "created"}, {Name: "other", Applied: "created"}, {Name: "sink", Applied: "created"}}, res.Streams)
	return m, file
}

// TestAPIConfigPut is the done criterion through the config editor: one
// line of the YAML that GET /api/v1/config returned is changed (cam's
// rtsp) and the text is PUT back. Only cam's RTSP ends; cam's other
// outputs, and the other streams, are not interrupted. The text the GET
// returns is masked (R-T8): the stream keys in it are xxxxx, and the PUT
// resolves them, so the file is the text that was first written with the
// one line changed, every comment and every real key included.
func TestAPIConfigPut(t *testing.T) {
	m, stored := editorSetup(t)
	other := openOther(t, m)
	r := openRow(t, m, "cam", outputRowOpt{otherRTMP: 1, watch: stream.OutHLS})

	text, etag := m.configText(t)
	require.Equal(t, stored, m.fileText(t), "the file holds the text that was sent, keys and all, and the users' hashes")
	require.Contains(t, stored, sinkKey)
	shown, err := config.Mask([]byte(stored))
	require.NoError(t, err)
	assert.Equal(t, string(shown), text, "GET /api/v1/config returns the file masked")
	assert.NotContains(t, text, sinkKey)
	assert.Contains(t, text, "xxxxx")
	for _, comment := range []string{
		"# The config of a server scenario.", "# cam: every output, and a push to sink.",
		"# The players of rtsp://host/live/cam.", "# sink: takes cam's push.", "# other: no edit touches it.",
	} {
		require.Contains(t, text, comment)
	}
	edited := replaceOnce(t, text, "      rtsp: true\n", "      rtsp: false\n")
	editedFile := replaceOnce(t, stored, "      rtsp: true\n", "      rtsp: false\n")
	sleepUntil(r.start.Add(apiEdit))
	resp := m.putConfigRaw(t, edited, etag)
	r.edited()
	require.Equal(t, http.StatusOK, resp.code, "%s", e2eShow(resp.body))
	var res api.ApplyResult
	require.NoError(t, json.Unmarshal(resp.body, &res))
	assert.Equal(t, []stream.Outcome{{Name: "cam", Applied: "outputs"}, {Name: "other", Applied: "unchanged"}, {Name: "sink", Applied: "unchanged"}}, res.Streams)
	assert.Equal(t, []string{}, res.RestartRequired)
	assert.NotEqual(t, etag, res.ETag, "a new ETag")
	assert.Equal(t, res.ETag, resp.header.Get("ETag"))
	assert.Contains(t, string(resp.body), `"restart_required":[]`)
	r.ownEnds(t, stream.OutRTSP)
	m.refused(t, stream.OutRTSP, "cam")
	assert.Equal(t, editedFile, m.fileText(t), "the file is the text sent with its masks resolved, byte for byte")
	assert.NotContains(t, m.fileText(t), "xxxxx")

	// The writes that are refused change nothing: the old ETag, no
	// If-Match, and a text with an unknown key.
	code, _ := m.putConfig(t, text, etag)
	assert.Equal(t, http.StatusPreconditionFailed, code, "the old ETag")
	code, _ = m.putConfig(t, text, "")
	assert.Equal(t, http.StatusPreconditionRequired, code, "no If-Match")
	bad := replaceOnce(t, edited, "      rtsp: false\n", "      rtsp: false\n      rtsps: true\n")
	resp = m.putConfigRaw(t, bad, res.ETag)
	assert.Equal(t, http.StatusUnprocessableEntity, resp.code, "%s", e2eShow(resp.body))
	assert.Contains(t, string(resp.body), "rtsps", "the unknown key is listed")
	assert.Equal(t, editedFile, m.fileText(t), "the file is untouched")
	now, nowTag := m.configText(t)
	assert.Equal(t, edited, now)
	assert.Equal(t, res.ETag, nowTag)

	r.settled(t, stream.OutRTSP)
	r.end(t, stream.OutRTSP)
	assertUninterrupted(t, r, stream.OutRTSP)
	other.end(t)
}

// TestAPIReload applies a hand edit of the file by POST /api/v1/reload:
// cam's SRT off, a new stream, a comment. Nothing changes before the
// reload; after it only cam's SRT has ended. A file that does not parse
// changes nothing and is reported, and a change of a server key that is
// read at the start only is reported as restart_required and not applied.
func TestAPIReload(t *testing.T) {
	m, _ := editorSetup(t)
	other := openOther(t, m)
	r := openRow(t, m, "cam", outputRowOpt{otherRTMP: 1, watch: stream.OutHLS})

	extra := "  # extra: added by hand.\n" +
		"  - name: extra\n" +
		"    inputs:\n" +
		"      - url: \"" + fixtureSource(t) + "\"\n" +
		"    outputs: {hls: true}\n"
	sleepUntil(r.start.Add(apiEdit - time.Second))
	m.handEdit(t, func(text string) string {
		return replaceOnce(t, text, "      srt: true\n", "      # Turned off by hand.\n      srt: false\n") + extra
	})
	byHand := m.fileText(t)
	// Before the reload nothing changed: the file is stale, and cam still
	// serves SRT.
	assert.True(t, m.configStatus(t).Stale, "the file is stale before the reload")
	time.Sleep(time.Second)
	select {
	case c := <-r.raw[stream.OutSRT]:
		require.Fail(t, "cam's SRT reader ended before the reload", "%v", e2eShow(c.err))
	default:
	}
	assert.True(t, m.status(t, "cam").Outputs.SRT, "cam still serves SRT before the reload")
	assert.Equal(t, http.StatusNotFound, m.do(t, http.MethodGet, "/api/v1/streams/extra", nil).code)

	res := m.reload(t)
	r.edited()
	assert.Equal(t, []stream.Outcome{
		{Name: "cam", Applied: "outputs"},
		{Name: "extra", Applied: "created"},
		{Name: "other", Applied: "unchanged"},
		{Name: "sink", Applied: "unchanged"},
	}, res.Streams)
	assert.Equal(t, []string{}, res.RestartRequired)
	r.ownEnds(t, stream.OutSRT)
	m.refused(t, stream.OutSRT, "cam")
	st := m.configStatus(t)
	assert.False(t, st.Stale)
	assert.Empty(t, st.LastReloadError)
	assert.Equal(t, byHand, m.fileText(t), "a reload does not write the file")

	// extra plays over HLS.
	m.running(t, "extra")
	m.listed(t, "extra", 1)
	seg := <-m.readSegmented(pathHLSTS, "extra", 0)
	avEpochs(t, "extra's HLS", seg.c, seg.err)

	// A file that does not parse: the error, and nothing changes.
	gens := func() map[string]uint64 {
		out := map[string]uint64{}
		for _, name := range []string{"cam", "extra", "other", "sink"} {
			out[name] = m.status(t, name).Generation
		}
		return out
	}
	before := gens()
	m.handEdit(t, func(text string) string { return text + "streams: [\n" })
	resp := m.do(t, http.MethodPost, "/api/v1/reload", nil)
	assert.Equal(t, http.StatusBadRequest, resp.code, "%s", e2eShow(resp.body))
	assert.Equal(t, before, gens(), "every stream keeps its generation")
	st = m.configStatus(t)
	assert.NotEmpty(t, st.LastReloadError, "config/status has last_reload_error")
	assert.True(t, st.Stale)
	assert.EqualValues(t, 1, m.metric(t, "openstreamer_config_reloads_total", "result", "error"))
	m.handEdit(t, func(string) string { return byHand })
	res = m.reload(t)
	for _, o := range res.Streams {
		assert.Equal(t, "unchanged", o.Applied, o.Name)
	}
	assert.Empty(t, m.configStatus(t).LastReloadError, "restoring the file and reloading clears it")

	// A change of a server key that is read at the start only is reported,
	// not applied (TestLiveListeners has the keys that are applied).
	m.handEdit(t, func(text string) string {
		return replaceOnce(t, text, "  log: {level: info, format: json}\n", "  log: {level: info, format: text}\n")
	})
	res = m.reload(t)
	assert.Equal(t, []string{"server.log.format"}, res.RestartRequired)
	assert.Equal(t, []string{"server.log.format"}, m.configStatus(t).RestartRequired)
	assert.EqualValues(t, 1, m.metric(t, "openstreamer_config_restart_required"))
	assert.Equal(t, before, gens(), "every stream keeps its generation")

	r.settled(t, stream.OutSRT)
	r.end(t, stream.OutSRT)
	assertUninterrupted(t, r, stream.OutSRT)
	// RTSP still answers on the address it was bound to. This is a new
	// session, so it comes after cam's counters were compared.
	_, err := describe(t, m.url(stream.OutRTSP, "other"))
	require.NoError(t, err, "RTSP still answers on the old address")
	other.end(t)
}

// TestAPIHandEditThenWrite checks that the API never overwrites a hand
// edit: while the file differs from the config in force every write is 409
// config_changed and changes nothing; after a reload the same writes
// succeed and keep what was written by hand.
func TestAPIHandEditThenWrite(t *testing.T) {
	src := fixtureSource(t)
	m := serverWithStreams(t, "streams:\n  - name: cam\n    inputs:\n      - url: \""+src+"\"\n    outputs: {hls: true}\n")
	st := m.running(t, "cam")
	const comment = "# Written by hand: keep me.\n"
	m.handEdit(t, func(text string) string { return comment + text })
	byHand := m.fileText(t)

	b := allOutputsSpec("b", src)
	_, etag := m.configText(t)
	text, _ := m.configText(t)
	writes := func() []apiResp {
		body, err := json.Marshal(b)
		require.NoError(t, err)
		return []apiResp{
			m.do(t, http.MethodPut, "/api/v1/streams/b", body, "Content-Type", "application/json"),
			m.do(t, http.MethodDelete, "/api/v1/streams/cam", nil),
			m.putConfigRaw(t, text+"# Sent over the API.\n", etag),
		}
	}
	for i, resp := range writes() {
		assert.Equal(t, http.StatusConflict, resp.code, "write %d: %s", i, e2eShow(resp.body))
		assert.Contains(t, string(resp.body), `"config_changed"`, "write %d", i)
	}
	assert.Equal(t, byHand, m.fileText(t), "the file still holds the hand edit, byte for byte")
	code, body := m.get(t, "/api/v1/streams")
	require.Equal(t, http.StatusOK, code)
	assert.Contains(t, string(body), `"name":"cam"`)
	assert.NotContains(t, string(body), `"name":"b"`)
	now := m.status(t, "cam")
	assert.Equal(t, st.Generation, now.Generation, "no stream moved")
	assert.Equal(t, "running", now.State)

	res := m.reload(t)
	assert.Equal(t, []stream.Outcome{{Name: "cam", Applied: "unchanged"}}, res.Streams)
	// The same three requests, now on the text the reload took.
	text, etag = m.configText(t)
	shown, err := config.Mask([]byte(byHand))
	require.NoError(t, err)
	assert.Equal(t, string(shown), text)
	body, err = json.Marshal(b)
	require.NoError(t, err)
	resp := m.do(t, http.MethodPut, "/api/v1/streams/b", body, "Content-Type", "application/json")
	assert.Equal(t, http.StatusCreated, resp.code, "%s", e2eShow(resp.body))
	resp = m.do(t, http.MethodDelete, "/api/v1/streams/cam", nil)
	assert.Equal(t, http.StatusNoContent, resp.code, "%s", e2eShow(resp.body))
	text, etag = m.configText(t)
	code, _ = m.putConfig(t, text+"# Sent over the API.\n", etag)
	assert.Equal(t, http.StatusOK, code)
	file := m.fileText(t)
	assert.True(t, strings.HasPrefix(file, comment), "the hand-made comment is still in the file")
	assert.True(t, strings.HasSuffix(file, "# Sent over the API.\n"))
	assert.Contains(t, file, "name: b")
	assert.NotContains(t, file, "name: cam")
}

// TestAPIRestartRestores stops the server and starts another one from the
// same file: the streams are the ones the API created, with their secrets.
// A third start, with an entry added by hand that does not parse, runs the
// good streams, reports the bad entry and leaves it in the file.
func TestAPIRestartRestores(t *testing.T) {
	src := fixtureSource(t)
	m := serverWithStreams(t, "")
	off := allOutputsSpec("off", "rtsp://user:restart-secret@127.0.0.1:1/x")
	off.Disabled = true
	for _, sp := range []spec.Stream{allOutputsSpec("cam", src), off, allOutputsSpec("third", src)} {
		code, _ := m.put(t, sp)
		require.Equal(t, http.StatusCreated, code)
	}
	m.running(t, "cam")
	// Secrets are write-only: ?secrets=1 is a 400, the documents are
	// redacted, and the secret is read from the file.
	code, _ := m.get(t, "/api/v1/streams?secrets=1")
	require.Equal(t, http.StatusBadRequest, code)
	code, before := m.get(t, "/api/v1/streams")
	require.Equal(t, http.StatusOK, code)
	require.NotContains(t, string(before), "restart-secret")
	require.Contains(t, string(before), "rtsp://user:xxxxx@127.0.0.1:1/x")
	file := m.fileText(t)
	require.Contains(t, file, "rtsp://user:restart-secret@127.0.0.1:1/x")
	m.stop()

	m2 := startServer(t, m.path)
	code, after := m2.get(t, "/api/v1/streams")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, string(before), string(after), "the streams after the restart")
	assert.Equal(t, file, m2.fileText(t), "the secret is still in the file")
	m2.running(t, "cam")
	m2.running(t, "third")
	m2.listed(t, "cam", 1)
	seg := <-m2.readSegmented(pathHLSTS, "cam", 0)
	avEpochs(t, "cam's HLS after the restart", seg.c, seg.err)
	assert.Equal(t, "stopped", m2.status(t, "off").State)
	assert.Empty(t, m2.configStatus(t).LoadErrors)
	m2.stop()

	const bad = "  - name: bad\n    inputs:\n      - url: \"udp://127.0.0.1:1\"\n    outputs: {hls: true}\n    bogus_key: 1\n"
	m2.handEdit(t, func(text string) string { return text + bad })
	byHand := m2.fileText(t)
	m3 := startServer(t, m.path)
	m3.running(t, "cam")
	m3.running(t, "third")
	assert.Equal(t, "stopped", m3.status(t, "off").State)
	code, after = m3.get(t, "/api/v1/streams")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, string(before), string(after), "the three good streams")
	st := m3.configStatus(t)
	require.Len(t, st.LoadErrors, 1, "%v", st.LoadErrors)
	assert.Contains(t, st.LoadErrors[0], "bad")
	assert.Contains(t, st.LoadErrors[0], "bogus_key")
	assert.EqualValues(t, 1, m3.metric(t, "openstreamer_config_load_errors"))
	assert.Equal(t, byHand, m3.fileText(t), "the bad entry is still in the file, untouched")
}

// TestAPILadder runs a stream with a ladder of two encoded rungs and a
// thumbnail through the server: the names it is served under, the
// thumbnail, the transcoder's metrics, and an edit of its outputs, which
// touches neither the players nor the child.
//
// It runs in the arm64 job too: its readers are our own (conform's RTSP,
// RTMP and segmented readers), with no external SRT or RTSP peer.
func TestAPILadder(t *testing.T) {
	bin := testpeer.OSTranscoder(t)
	path := filepath.Join(t.TempDir(), "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(serverConfig("", bin)), 0o600))
	m := startServer(t, path)
	cam := allOutputsSpec("cam", fixtureSource(t))
	cam.Transcode = &spec.Transcode{
		Renditions: []spec.Rendition{
			{Label: "360", Height: 360, BitrateKbps: 800, Encoder: "x264"},
			{Label: "180", Height: 180, BitrateKbps: 300},
		},
		Audio: &spec.Audio{BitrateKbps: 128},
	}
	cam.Thumbnail = &spec.Thumbnail{IntervalSec: 2}
	code, applied := m.put(t, cam)
	require.Equal(t, http.StatusCreated, code)
	require.Equal(t, "created", applied)
	m.running(t, "cam")
	m.listed(t, "cam", 2)

	// The names (R-D3): the ABR presentation under cam, each rendition
	// alone under cam_<label>, and nothing else.
	for _, f := range srvFormats {
		seg := <-m.readSegmented(f.name, "cam", 0)
		avEpochs(t, f.name, seg.c, seg.err)
		video, _ := byTrack(seg.c.Frames)
		assert.Len(t, video, 2, "%s lists 2 video variants", f.name)
	}
	for _, served := range []string{"cam_360", "cam_180"} {
		m.listed(t, served, 1)
		seg := <-m.readSegmented(pathHLSTS, served, 0)
		avEpochs(t, served+"'s HLS", seg.c, seg.err)
		video, _ := byTrack(seg.c.Frames)
		assert.Len(t, video, 1, "%s is a single-rendition stream", served)
		m.fresh(t, stream.OutRTSP, served)
	}
	for _, f := range []string{"hls/index.m3u8", "cmaf/master.m3u8", "cmaf/index.mpd", "stream.ts"} {
		assert.Equal(t, http.StatusNotFound, m.mediaGet(t, m.live("cam_abr")+f).code, "/live/cam_abr/%s", f)
	}
	var shot apiResp
	pollUntil(t, serverWait, func() bool {
		shot = m.do(t, http.MethodGet, "/api/v1/streams/cam/thumbnail.jpg", nil)
		return shot.code == http.StatusOK
	}, "the API has a thumbnail")
	assert.Equal(t, "image/jpeg", shot.header.Get("Content-Type"))
	assert.Equal(t, "image/jpeg", http.DetectContentType(shot.body), "the thumbnail is a JPEG")
	assert.Equal(t, http.StatusNotFound, m.mediaGet(t, m.live("cam")+"thumbnail.jpg").code, "the media listener has no thumbnail")
	assert.Zero(t, m.metric(t, "openstreamer_transcoder_encoder_fallbacks_total", "stream", "cam"))
	assert.EqualValues(t, 1, m.metric(t, "openstreamer_transcoder_up", "stream", "cam"))
	pollUntil(t, serverWait, func() bool { return m.metric(t, "openstreamer_output_sessions", "output", "rtsp") == 0 }, "the RTSP readers are gone")

	// The edit: DASH off. The RTMP player of live/cam (rendition 0) and the
	// ABR HLS-TS reader are not touched, nor is the child.
	r := openRow(t, m, "cam", outputRowOpt{
		sessions: []stream.Output{stream.OutRTMP}, segmented: []string{pathHLSTS},
		taps: []string{"cam_360", "cam_180"}, watch: stream.OutHLS,
	})
	require.NotZero(t, r.base["transcoder.pid"])
	edited := cam.Clone()
	edited.Outputs.DASH = false
	sleepUntil(r.start.Add(apiEdit))
	code, applied = m.put(t, edited)
	r.edited()
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "outputs", applied)
	assert.Equal(t, http.StatusNotFound, m.mediaGet(t, m.url(stream.OutDASH, "cam")).code, "DASH is off")
	r.end(t)
	assertUninterrupted(t, r)
	assert.Equal(t, r.base["transcoder.pid"], r.last["transcoder.pid"], "the child was not touched")
	assert.Equal(t, r.base["transcoder.spawns"], r.last["transcoder.spawns"])
}

// TestAPIPeers has ffprobe read each of cam's seven URLs: one h264 video
// stream and one aac audio stream on each.
func TestAPIPeers(t *testing.T) {
	ffprobe := testpeer.Require(t, "ffprobe", "http", "rtmp", "srt")
	m := serverWithStreams(t, "")
	code, _ := m.put(t, allOutputsSpec("cam", fixtureSource(t)))
	require.Equal(t, http.StatusCreated, code)
	m.running(t, "cam")
	m.listed(t, "cam", 3)
	urls := []string{
		m.url(stream.OutHLS, "cam"), m.live("cam") + "cmaf/master.m3u8", m.url(stream.OutDASH, "cam"),
		m.url(stream.OutHTTPTS, "cam"), m.url(stream.OutRTMP, "cam"), m.url(stream.OutRTSP, "cam"), m.url(stream.OutSRT, "cam"),
	}
	for _, u := range urls {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		var (
			streams []string
			err     error
		)
		if strings.HasPrefix(u, "rtsp://") {
			streams, err = probeRTSPStreams(ctx, ffprobe, u, "tcp")
		} else {
			streams, err = probeStreams(ctx, ffprobe, u)
		}
		cancel()
		if !assert.NoError(t, err, u) {
			continue
		}
		// ffmpeg's FLV demuxer shows an onMetaData that is not at
		// timestamp 0, which the RTMP output sends at every epoch change,
		// as a text stream of its own: it is there only when the probe
		// crosses a loop of the file. That one stream, on the RTMP URL, is
		// all that is left out: anything else on any URL fails.
		got := streams
		if strings.HasPrefix(u, "rtmp://") {
			got = slices.DeleteFunc(slices.Clone(streams), func(s string) bool { return s == "subtitle:text" })
		}
		assert.ElementsMatch(t, []string{"video:h264", "audio:aac"}, got, "%s: streams %v", u, streams)
		t.Logf("%s: %v", u, streams)
	}
}

// apiSecrets are what must never leave the server but where an editor asks
// for it: the stream secrets and the API users' passwords and hashes.
func apiSecrets() (streams, users []string) {
	return []string{"hunter2-pw", "pushkey-0123456789", "listenkey-0123456789", "srtpass-0123456789"},
		[]string{editorPW, viewerPW, passwordHash(editorPW), passwordHash(viewerPW)}
}

// TestAPINoSecretsLeak runs a stream whose first input and whose push hold
// a secret and are refused, so that both end up in errors; a stream whose
// first input is an SRT caller with a passphrase that nobody answers; and a
// stream that waits on an RTMP listen input, whose publish path is its key.
// Then it looks for the secrets in everything the server says.
func TestAPINoSecretsLeak(t *testing.T) {
	const input, push = "rtsp://user:hunter2-pw@127.0.0.1:1/x", "rtmp://127.0.0.1:1/live/pushkey-0123456789"
	const srtInput = "srt://127.0.0.1:1?passphrase=srtpass-0123456789"
	m := serverWithStreams(t, "")
	listenInput := "rtmp://" + m.addrs.RTMP + "/in/listenkey-0123456789?mode=listen"
	cam2 := allOutputsSpec("cam2", input)
	cam2.Inputs = append(cam2.Inputs, spec.Input{URL: fixtureSource(t)})
	cam2.Outputs.Push = []spec.Push{{URL: push}}
	code, _ := m.put(t, cam2)
	require.Equal(t, http.StatusCreated, code)
	cam5 := allOutputsSpec("cam5", srtInput)
	cam5.Inputs = append(cam5.Inputs, spec.Input{URL: fixtureSource(t)})
	code, _ = m.put(t, cam5)
	require.Equal(t, http.StatusCreated, code)
	code, _ = m.put(t, allOutputsSpec("cam6", listenInput))
	require.Equal(t, http.StatusCreated, code)
	// Both failures are in the statuses before anything is read.
	pollUntil(t, serverWait, func() bool {
		st2, st5 := m.status(t, "cam2"), m.status(t, "cam5")
		return st2.LastError != "" && len(st2.Pushes) == 1 && st2.Pushes[0].LastError != "" && st2.ActiveInput == 1 &&
			st5.LastError != "" && st5.ActiveInput == 1
	}, "cam2 and cam5 run on their second inputs, with their failures as last errors")

	streamSecrets, userSecrets := apiSecrets()
	all := slices.Concat(streamSecrets, userSecrets)
	clean := func(what, text string, secrets []string) {
		t.Helper()
		for _, s := range secrets {
			assert.NotContains(t, text, s, what)
		}
	}
	// A PUT with a URL that cannot be an input, carrying the password.
	bad := allOutputsSpec("cam3", "gopher://user:hunter2-pw@127.0.0.1:1/x")
	badBody, err := json.Marshal(bad)
	require.NoError(t, err)
	// A second stream on cam6's listen address and publish path: the
	// conflict's text names the address, never the path.
	dup, err := json.Marshal(allOutputsSpec("cam7", listenInput))
	require.NoError(t, err)
	eye := m.as(viewerUser, viewerPW)
	for _, who := range []*harness{eye, m} {
		names := []string{"cam2", "cam5", "cam6"}
		paths := make([]string, 0, 3+2*len(names))
		paths = append(paths, "/metrics", "/api/v1/streams", "/api/v1/config/status")
		for _, name := range names {
			paths = append(paths, "/api/v1/streams/"+name, "/api/v1/streams/"+name+"/status")
		}
		for _, path := range paths {
			code, body := who.get(t, path)
			require.Equal(t, http.StatusOK, code, "%s as %s", path, who.user)
			clean(path+" as "+who.user, string(body), all)
		}
		resp := who.do(t, http.MethodPut, "/api/v1/streams/cam7", dup, "Content-Type", "application/json")
		want := http.StatusConflict
		if who == eye {
			want = http.StatusForbidden
		}
		assert.Equal(t, want, resp.code, "the PUT of a taken listen input as %s: %s", who.user, e2eShow(resp.body))
		clean("the answer to a PUT of a taken listen input as "+who.user, string(resp.body), all)
		resp = who.do(t, http.MethodPut, "/api/v1/streams/cam3", badBody, "Content-Type", "application/json")
		want = http.StatusUnprocessableEntity
		if who == eye {
			want = http.StatusForbidden
		}
		assert.Equal(t, want, resp.code, "the PUT of a bad URL as %s: %s", who.user, e2eShow(resp.body))
		clean("the answer to a PUT of a bad URL as "+who.user, string(resp.body), all)
	}
	st := m.status(t, "cam2")
	assert.NotEmpty(t, st.LastError, "cam2's last_error")
	require.Len(t, st.Pushes, 1)
	assert.NotEmpty(t, st.Pushes[0].LastError, "pushes[0].last_error")
	assert.Equal(t, 1, st.ActiveInput, "cam2 runs on its second input")
	st5 := m.status(t, "cam5")
	assert.Contains(t, st5.LastError, "srt", "cam5's last_error is its SRT input's")
	assert.NotEqual(t, "running", m.status(t, "cam6").State, "cam6 waits for a publisher")

	logs := m.logs.String()
	clean("the log", logs, all)
	require.NotEmpty(t, logs)
	for line := range strings.SplitSeq(strings.TrimSuffix(logs, "\n"), "\n") {
		var rec map[string]any
		if !assert.NoError(t, json.Unmarshal([]byte(line), &rec), "a log line is one JSON object: %s", e2eShow(line)) {
			continue
		}
		for _, key := range []string{"time", "level", "msg"} {
			assert.Contains(t, rec, key, e2eShow(line))
		}
	}

	// There is no exception any more: ?secrets=1 is a 400 for every role,
	// and the editor's config text is masked (R-T6, R-T8).
	for _, name := range []string{"cam2", "cam5", "cam6"} {
		for _, who := range []*harness{eye, m} {
			code, body := who.get(t, "/api/v1/streams/"+name+"?secrets=1")
			assert.Equal(t, http.StatusBadRequest, code, "GET %s?secrets=1 as %s", name, who.user)
			clean("GET "+name+"?secrets=1 as "+who.user, string(body), all)
		}
	}
	text, _ := m.configText(t)
	shown, err := config.Mask([]byte(m.fileText(t)))
	require.NoError(t, err)
	assert.Equal(t, string(shown), text, "GET /api/v1/config is the file masked")
	clean("GET /api/v1/config", text, all)
	assert.Equal(t, http.StatusForbidden, eye.do(t, http.MethodGet, "/api/v1/config", nil).code)

	// On disk the file holds the stream secrets verbatim, which is what
	// makes a restart possible.
	p, err := config.Parse([]byte(m.fileText(t)), config.Options{RequiredIterations: hashIter})
	require.NoError(t, err)
	require.Len(t, p.Doc.Streams, 3)
	assert.Equal(t, input, p.Doc.Streams[0].Inputs[0].URL)
	assert.Equal(t, push, p.Doc.Streams[0].Outputs.Push[0].URL)
	assert.Equal(t, srtInput, p.Doc.Streams[1].Inputs[0].URL)
	assert.Equal(t, listenInput, p.Doc.Streams[2].Inputs[0].URL)
}

// TestAPIRoles checks who may do what: nothing without credentials but
// /healthz, reads for the viewer, everything for the editor, the header a
// write needs, the login limiter, a change of the users through the config
// editor, and the media listener, which has no API.
func TestAPIRoles(t *testing.T) {
	src := fixtureSource(t)
	m := serverWithStreams(t, "streams:\n  - name: cam\n    inputs:\n      - url: \""+src+"\"\n    outputs: {hls: true}\n")
	api1 := "http://" + m.addrs.API
	camBody, err := json.Marshal(allOutputsSpec("cam", src))
	require.NoError(t, err)
	newBody, err := json.Marshal(allOutputsSpec("new", src))
	require.NoError(t, err)

	// Without credentials.
	none := m.as("", "")
	for _, rt := range api.Routes() {
		path := strings.ReplaceAll(rt.Path, "{name}", "cam")
		resp := none.do(t, rt.Method, path, nil)
		if rt.Role == "" {
			assert.Equal(t, http.StatusOK, resp.code, "%s %s is open", rt.Method, path)
			continue
		}
		assert.Equal(t, http.StatusUnauthorized, resp.code, "%s %s", rt.Method, path)
		assert.Equal(t, `Basic realm="openstreamer"`, resp.header.Get("WWW-Authenticate"), "%s %s", rt.Method, path)
	}
	assert.Equal(t, http.StatusOK, none.do(t, http.MethodGet, "/healthz", nil).code)

	// The viewer reads, as the soak's Prometheus will.
	eye := m.as(viewerUser, viewerPW)
	for _, path := range []string{
		"/api/v1/streams", "/api/v1/streams/cam", "/api/v1/streams/cam/status", "/api/v1/config/status", "/metrics",
		"/api/v1/version", "/api/v1/openapi.json",
	} {
		assert.Equal(t, http.StatusOK, eye.do(t, http.MethodGet, path, nil).code, "the viewer reads %s", path)
	}
	// What only the editor may do: the viewer gets 403, the editor does it.
	text, etag := m.configText(t)
	for _, c := range []struct {
		method, path string
		body         []byte
		hdr          []string
		want         int
	}{
		{http.MethodPut, "/api/v1/streams/new", newBody, []string{"Content-Type", "application/json"}, http.StatusCreated},
		{http.MethodDelete, "/api/v1/streams/new", nil, nil, http.StatusNoContent},
		{http.MethodGet, "/api/v1/config", nil, nil, http.StatusOK},
		{http.MethodPost, "/api/v1/reload", nil, nil, http.StatusOK},
		{http.MethodGet, "/debug/pprof/", nil, nil, http.StatusOK},
		{http.MethodGet, "/debug/pprof/cmdline", nil, nil, http.StatusOK},
		{http.MethodGet, "/debug/pprof/profile?seconds=1", nil, nil, http.StatusOK},
		{http.MethodGet, "/debug/pprof/symbol", nil, nil, http.StatusOK},
		{http.MethodGet, "/debug/pprof/trace?seconds=1", nil, nil, http.StatusOK},
		{http.MethodGet, "/debug/pprof/heap", nil, nil, http.StatusOK},
	} {
		assert.Equal(t, http.StatusForbidden, eye.do(t, c.method, c.path, c.body, c.hdr...).code, "the viewer: %s %s", c.method, c.path)
		resp := m.do(t, c.method, c.path, c.body, c.hdr...)
		assert.Equal(t, c.want, resp.code, "the editor: %s %s: %.200s", c.method, c.path, e2eShow(resp.body))
	}
	// ?secrets=1 is gone: a 400 for both.
	for _, path := range []string{"/api/v1/streams/cam?secrets=1", "/api/v1/streams?secrets=1"} {
		for _, who := range []*harness{eye, m} {
			assert.Equal(t, http.StatusBadRequest, who.do(t, http.MethodGet, path, nil).code, "%s: GET %s", who.user, path)
		}
	}
	assert.Equal(t, http.StatusForbidden, eye.putConfigRaw(t, text, etag).code, "the viewer: PUT config")
	text, etag = m.configText(t)
	code, _ := m.putConfig(t, text+"# An editor's edit.\n", etag)
	assert.Equal(t, http.StatusOK, code, "the editor: PUT config")

	// A write without X-Requested-By, whoever sends it.
	for _, c := range []struct {
		method, path string
		body         []byte
	}{
		{http.MethodPut, "/api/v1/streams/cam", camBody},
		{http.MethodDelete, "/api/v1/streams/cam", nil},
		{http.MethodPost, "/api/v1/reload", nil},
		{http.MethodPut, "/api/v1/config", []byte(text)},
	} {
		resp := doRequest(t, c.method, api1+c.path, editorUser, editorPW, c.body, "Content-Type", "application/json")
		assert.Equal(t, http.StatusBadRequest, resp.code, "%s %s without X-Requested-By: %s", c.method, c.path, e2eShow(resp.body))
	}
	assert.Equal(t, "running", m.running(t, "cam").State)

	// A PUT of the config that replaces the editor's hash: the old password
	// is refused and the new one served on the next request.
	const newPW = "ops-second-password"
	text, etag = m.configText(t)
	masked := "  - name: " + editorUser + "\n    role: editor\n    password: \"xxxxx\"\n"
	code, _ = m.putConfig(t, replaceOnce(t, text, masked, strings.Replace(masked, "xxxxx", passwordHash(newPW), 1)), etag)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, http.StatusOK, eye.do(t, http.MethodGet, "/api/v1/streams", nil).code, "the viewer, whose mask was sent back, logs in as before")
	assert.Equal(t, http.StatusUnauthorized, m.do(t, http.MethodGet, "/api/v1/streams", nil).code, "the old password")
	ops := m.as(editorUser, newPW)
	assert.Equal(t, http.StatusOK, ops.do(t, http.MethodGet, "/api/v1/streams", nil).code, "the new password")
	// One that leaves no editor is refused.
	text, etag = ops.configText(t)
	resp := ops.putConfigRaw(t, replaceOnce(t, text, "role: editor", "role: viewer"), etag)
	assert.Equal(t, http.StatusUnprocessableEntity, resp.code, "%s", e2eShow(resp.body))
	assert.Equal(t, http.StatusOK, ops.do(t, http.MethodGet, "/api/v1/config", nil).code, "the editor is still one")

	// The media listener serves /live/ without credentials and has no API.
	ops.listed(t, "cam", 1)
	media1 := "http://" + m.addrs.HTTP
	assert.Equal(t, http.StatusOK, m.mediaGet(t, m.url(stream.OutHLS, "cam")).code)
	for _, path := range []string{"/api/v1/streams", "/api/v1/config", "/metrics", "/healthz", "/debug/pprof/"} {
		assert.Equal(t, http.StatusNotFound, doRequest(t, http.MethodGet, media1+path, editorUser, newPW, nil).code, "the media listener: %s", path)
	}

	// Six wrong passwords for eye: the sixth is not even tried. ops, from
	// the same address, is still served.
	wrong := m.as(viewerUser, "not-the-password")
	for i := 1; i <= 5; i++ {
		assert.Equal(t, http.StatusUnauthorized, wrong.do(t, http.MethodGet, "/api/v1/streams", nil).code, "wrong password %d", i)
	}
	resp = wrong.do(t, http.MethodGet, "/api/v1/streams", nil)
	assert.Equal(t, http.StatusTooManyRequests, resp.code, "the sixth wrong password")
	assert.NotEmpty(t, resp.header.Get("Retry-After"))
	assert.Equal(t, http.StatusOK, ops.do(t, http.MethodGet, "/api/v1/streams", nil).code, "ops is still served")
	assert.Equal(t, http.StatusTooManyRequests, eye.do(t, http.MethodGet, "/api/v1/streams", nil).code, "eye is blocked, right password or not")
}
