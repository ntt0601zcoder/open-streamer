package e2e

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// TestLiveListeners changes the server section of a running server, by a
// hand edit and a reload: the SRT listener moves to another port and the
// log level changes, with no restart and nothing left in restart_required.
// cam plays on every output all the while: only its SRT receiver ends, with
// the reason listener_closed, and a new one plays on the new port at once;
// cam's other outputs and the other stream are not interrupted, and no
// stream is rebuilt. An address that cannot be bound is refused with 422
// invalid_config, which names the key, and changes nothing.
func TestLiveListeners(t *testing.T) {
	m, _ := editorSetup(t)
	other := openOther(t, m)
	r := openRow(t, m, "cam", outputRowOpt{otherRTMP: 1, watch: stream.OutHLS})
	old := m.addrs
	moved := "127.0.0.1:" + strconv.Itoa(freeUDPPort(t))
	gens := func() map[string]uint64 {
		out := map[string]uint64{}
		for _, name := range []string{"cam", "other", "sink"} {
			out[name] = m.status(t, name).Generation
		}
		return out
	}
	before := gens()

	sleepUntil(r.start.Add(apiEdit - time.Second))
	m.handEdit(t, func(text string) string {
		text = replaceOnce(t, text, "  srt: {listen: \"127.0.0.1:0\"}\n", "  # Moved by hand.\n  srt: {listen: \""+moved+"\"}\n")
		return replaceOnce(t, text, "  log: {level: info, format: json}\n", "  log: {level: debug, format: json}\n")
	})
	res := m.reload(t)
	r.edited()
	for _, o := range res.Streams {
		assert.Equal(t, "unchanged", o.Applied, o.Name)
	}
	assert.Equal(t, []string{}, res.RestartRequired)
	assert.Empty(t, m.configStatus(t).RestartRequired)
	assert.EqualValues(t, 0, m.metric(t, "openstreamer_config_restart_required"))

	// The receiver of the listener that closed ends, and why.
	r.ownEnds(t, stream.OutSRT)
	assert.EqualValues(t, 1, m.metric(t, "openstreamer_sessions_revoked_total", "output", "srt", "reason", "listener_closed"))
	for _, out := range []string{"httpts", "rtmp", "rtsp"} {
		assert.EqualValues(t, 0, m.metric(t, "openstreamer_sessions_revoked_total", "output", out, "reason", "listener_closed"), out)
	}

	// The listener is on the new port, and only it moved.
	want := old
	want.SRT = moved
	require.Equal(t, want, m.srv.Addrs())
	var me struct {
		Endpoints struct {
			SRT  int `json:"srt"`
			RTSP int `json:"rtsp"`
		} `json:"endpoints"`
	}
	code, body := m.get(t, "/api/v1/me")
	require.Equal(t, http.StatusOK, code)
	require.NoError(t, json.Unmarshal(body, &me))
	_, port, err := net.SplitHostPort(moved)
	require.NoError(t, err)
	assert.Equal(t, port, strconv.Itoa(me.Endpoints.SRT), "GET /api/v1/me shows the port in force")
	select {
	case got := <-rawSRT(old.SRT, "live/cam"):
		require.Error(t, got.err, "the old port still takes a receiver (it got %d bytes)", len(got.b))
	case <-time.After(2 * readLimit):
		require.Fail(t, "the SRT receiver on the old port was neither accepted nor rejected")
	}
	m.addrs = m.srv.Addrs()
	m.fresh(t, stream.OutSRT, "cam")

	// An address that cannot be bound refuses the whole edit, and names
	// the key.
	held, err := new(net.ListenConfig).Listen(context.Background(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer held.Close()
	text, etag := m.configText(t)
	bad := replaceOnce(t, text, "  rtsp: {listen: \"127.0.0.1:0\"}\n", "  rtsp: {listen: \""+held.Addr().String()+"\"}\n")
	bad = replaceOnce(t, bad, "      rtmp: true\n", "      rtmp: false\n")
	file := m.fileText(t)
	resp := m.putConfigRaw(t, bad, etag)
	require.Equal(t, http.StatusUnprocessableEntity, resp.code, "%s", e2eShow(resp.body))
	errCode, errs := srvError(t, resp)
	assert.Equal(t, "invalid_config", errCode)
	require.Len(t, errs, 1)
	assert.True(t, strings.HasPrefix(errs[0], "server.rtsp.listen: "), errs[0])
	assert.Equal(t, file, m.fileText(t), "a refused edit does not write the file")
	assert.Equal(t, want, m.srv.Addrs(), "no listener changed")
	assert.True(t, m.status(t, "cam").Outputs.RTMP, "the stream edit of the same text is not applied")
	assert.Equal(t, before, gens(), "every stream keeps its generation")

	// cam's other readers, the RTSP one among them, went on through all
	// of it.
	r.settled(t, stream.OutSRT)
	r.end(t, stream.OutSRT)
	assertUninterrupted(t, r, stream.OutSRT)
	other.end(t)
}
