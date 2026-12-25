package server

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/rtspplay"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/srtout"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// allOutputs turns on every output a listener of the tests serves.
const allOutputs = "{hls: true, httpts: true, rtmp: true, rtsp: true, srt: true}"

// relisten returns text with the listen address of the section proto
// ("http", "rtmp", "rtsp" or "srt"), as baseText writes it, replaced by to.
func relisten(t *testing.T, text, proto, to string) string {
	t.Helper()
	out := strings.Replace(text, proto+`: {listen: "127.0.0.1:0"}`, proto+`: {listen: "`+to+`"}`, 1)
	require.NotEqual(t, text, out, "no %s listener on port 0 in the text", proto)
	return out
}

// reload hand-edits the config file to text and reloads it.
func (s *testServer) reload(text string) (api.ApplyResult, error) {
	s.t.Helper()
	s.handEdit(text)
	return s.Reload(bg)
}

// serves asserts that every media listener in force answers for the stream
// cam, which has allOutputs: HLS on the HTTP listener, a TCP connection on
// the RTMP one, a DESCRIBE on the RTSP one and a read on the SRT one.
func (s *testServer) serves() {
	s.t.Helper()
	a := s.Addrs()
	s.playsHLS("cam")
	if a.RTMP != "" {
		require.NoError(s.t, dialTCP(s.t, a.RTMP).Close())
	}
	if a.RTSP != "" {
		require.Eventually(s.t, func() bool {
			r := dialRawRTSP(s.t, a.RTSP, nil)
			resp, err := r.do("DESCRIBE", "rtsp://"+a.RTSP+"/live/cam", "Accept", "application/sdp")
			return err == nil && resp.StatusCode == http.StatusOK
		}, waitFor, 50*time.Millisecond, "no DESCRIBE of cam over RTSP")
	}
	if a.SRT != "" {
		require.Eventually(s.t, func() bool {
			c, err := srtCaller(a.SRT, "cam", "")
			if err != nil {
				return false
			}
			defer c.Close()
			return srtRead(c)
		}, waitFor, 50*time.Millisecond, "no SRT read of cam")
	}
}

// revokedByListener is the listener_closed series of the output out.
func (s *testServer) revokedByListener(out string) float64 {
	s.t.Helper()
	return s.metric("openstreamer_sessions_revoked_total", "output", out, "reason", "listener_closed")
}

// server.log.level is applied by a reload and by a PUT, and is never
// restart_required; server.log.format is, and the lines stay as they were.
func TestLogLevelLive(t *testing.T) {
	s := testConfig(t, nil)
	s.log.Debug("probe one")
	assert.NotContains(t, s.logs.String(), "probe one")

	text := s.fileText()
	debug := strings.Replace(text, "server:\n", "server:\n  log: {level: debug}\n", 1)
	res, err := s.reload(debug)
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	assert.Empty(t, s.status().RestartRequired)
	s.log.Debug("probe two")
	assert.Contains(t, s.logs.String(), `"msg":"probe two"`)
	assert.Contains(t, s.logs.String(), `"msg":"server: log: the level changed","log_level":"debug"`)

	// Over the API: the level again, and the format, which waits.
	_, etag := s.ConfigText()
	res, err = s.PutConfig(bg, []byte(strings.Replace(debug, "{level: debug}", "{level: warn, format: text}", 1)), etag)
	require.NoError(t, err)
	assert.Equal(t, []string{"server.log.format"}, res.RestartRequired)
	s.log.Info("probe three")
	s.log.Warn("probe four")
	logs := s.logs.String()
	assert.NotContains(t, logs, "probe three")
	assert.Contains(t, logs, `"msg":"probe four"`, "the format is the one the process started with")
	assert.Contains(t, logs, `"msg":"server: log: the level changed","log_level":"warn"`, "said before the level hides it")
	s.setLevel("nonsense")
	s.log.Warn("probe four and a half")
	assert.Contains(t, s.logs.String(), "probe four and a half", "a level that is none changes nothing")

	// An absent key is the default again.
	res, err = s.reload(text)
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	s.log.Info("probe five")
	assert.Contains(t, s.logs.String(), "probe five")
}

// A listener's address changes at once: the new one serves, the old one is
// closed, the other listeners keep their addresses, and no stream is
// touched.
func TestListenerMoves(t *testing.T) {
	for _, c := range []struct {
		proto string
		udp   bool
		field func(*Addrs) *string
	}{
		{"http", false, func(a *Addrs) *string { return &a.HTTP }},
		{"rtmp", false, func(a *Addrs) *string { return &a.RTMP }},
		{"rtsp", false, func(a *Addrs) *string { return &a.RTSP }},
		{"srt", true, func(a *Addrs) *string { return &a.SRT }},
	} {
		t.Run(c.proto, func(t *testing.T) {
			s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", allOutputs)) })
			gen := s.generation("cam")
			before := s.Addrs()
			to := freeTCP(t)
			if c.udp {
				to = "127.0.0.1:" + freeUDP(t)
			}
			res, err := s.reload(relisten(t, s.fileText(), c.proto, to))
			require.NoError(t, err)
			assert.Empty(t, res.RestartRequired)
			assert.Equal(t, "unchanged", applied(t, res, "cam"))

			want := before
			*c.field(&want) = to
			assert.Equal(t, want, s.Addrs())
			assert.Equal(t, portNum(t, to), reflect.ValueOf(s.Endpoints()).FieldByName(strings.ToUpper(c.proto)).Interface())
			if !c.udp {
				assert.True(t, refused(*c.field(&before)), "the old listener is closed")
			}
			s.serves()
			assert.Equal(t, gen, s.generation("cam"), "the stream was not rebuilt")
			assert.Contains(t, s.logs.String(), `"msg":"server: listeners: replaced","listener":"`+c.proto+`"`)
		})
	}
}

// A listener the text no longer has closes, and one it has again opens;
// what plays on it and its series go with it.
func TestListenerRemovedAndAdded(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", "{hls: true}")) })
	gen := s.generation("cam")
	text := s.fileText()
	before := s.Addrs()
	without := text
	for _, proto := range []string{"rtmp", "rtsp", "srt"} {
		without = strings.Replace(without, "  "+proto+`: {listen: "127.0.0.1:0"}`+"\n", "", 1)
	}
	res, err := s.reload(without)
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	a := s.Addrs()
	assert.Equal(t, Addrs{HTTP: before.HTTP, API: before.API}, a)
	assert.True(t, refused(before.RTMP))
	assert.True(t, refused(before.RTSP))
	assert.Equal(t, api.Endpoints{HTTP: portNum(t, a.HTTP)}, s.Endpoints())
	body := s.do(http.MethodGet, "/metrics", "ops", "").body
	for _, out := range []string{"rtmp", "rtsp", "srt"} {
		assert.NotContains(t, body, `openstreamer_output_sessions{output="`+out+`"}`)
	}
	// A stream cannot turn on an output whose listener is gone.
	_, _, err = s.PutStream(bg, specOf("two", spec.Outputs{HLS: true, RTMP: true}), "")
	require.ErrorIs(t, err, stream.ErrInvalid)

	res, err = s.reload(text)
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	a = s.Addrs()
	for _, addr := range []string{a.RTMP, a.RTSP, a.SRT} {
		assert.NotEmpty(t, addr)
	}
	require.NoError(t, dialTCP(t, a.RTMP).Close())
	require.NoError(t, dialTCP(t, a.RTSP).Close())
	assert.Contains(t, s.do(http.MethodGet, "/metrics", "ops", "").body, `openstreamer_output_sessions{output="srt"} 0`)
	assert.Equal(t, gen, s.generation("cam"))
}

// A listener cannot close under a stream that serves on it: the edit is
// refused whole, unless it turns the output off too.
func TestListenerNeededByAStream(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", "{hls: true, rtmp: true}")) })
	gen := s.generation("cam")
	text := s.fileText()
	before := s.Addrs()
	without := strings.Replace(text, `  rtmp: {listen: "127.0.0.1:0"}`+"\n", "", 1)
	require.NotEqual(t, text, without)

	_, err := s.reload(without)
	require.ErrorIs(t, err, stream.ErrInvalid)
	assert.ErrorContains(t, err, "cam")
	assert.ErrorContains(t, err, "server.rtmp.listen")
	assert.Equal(t, before, s.Addrs())
	require.NoError(t, dialTCP(t, before.RTMP).Close())
	assert.NotEmpty(t, s.status().LastReloadError)

	// Over the API it is the stream's 422.
	s.handEdit(text)
	_, err = s.Reload(bg)
	require.NoError(t, err)
	res := s.putConfig(without)
	assert.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
	assert.Equal(t, before, s.Addrs())

	// The same edit with the output off passes, and the listener closes.
	out, err := s.reload(strings.Replace(without, "{hls: true, rtmp: true}", "{hls: true}", 1))
	require.NoError(t, err)
	assert.Equal(t, "outputs", applied(t, out, "cam"))
	assert.Empty(t, s.Addrs().RTMP)
	assert.True(t, refused(before.RTMP))
	assert.Equal(t, gen, s.generation("cam"))
}

// The SRT listener shares its port with no socket, so a multicast input on
// the port is refused, and so is an edit that moves the listener onto the
// port of one: each names the other side.
func TestListenerSRTOnAMulticastPort(t *testing.T) {
	srtAddr := "127.0.0.1:" + freeUDP(t)
	s := testConfig(t, func(su *setup) {
		su.Text = relisten(t, baseText(streamYAML("cam", "{hls: true}")), "srt", srtAddr)
	})
	group := func(port string) spec.Stream {
		sp := specOf("mcast", spec.Outputs{HLS: true})
		sp.Inputs = []spec.Input{{URL: "udp://233.252.0.1:" + port + "?iface=lo"}}
		return sp
	}
	_, p, err := net.SplitHostPort(srtAddr)
	require.NoError(t, err)
	_, _, err = s.PutStream(bg, group(p), "")
	require.ErrorIs(t, err, stream.ErrConflict)
	assert.ErrorContains(t, err, `stream "mcast": listen address udp 233.252.0.1:`+p+" conflicts with udp "+srtAddr+" of the server")

	other := freeUDP(t)
	_, _, err = s.PutStream(bg, group(other), "")
	require.NoError(t, err)
	before := s.Addrs()
	text := s.fileText()
	_, err = s.reload(strings.Replace(text, srtAddr, "127.0.0.1:"+other, 1))
	require.ErrorIs(t, err, stream.ErrConflict)
	assert.ErrorContains(t, err, `stream "mcast"`)
	assert.Equal(t, before, s.Addrs())
}

// An address that cannot be bound refuses the edit with a 422 that names
// the key: nothing else of it is applied, the file is not written, and the
// old listener still serves.
func TestListenerBindFails(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", allOutputs)) })
	gen := s.generation("cam")
	text := s.fileText()
	before := s.Addrs()
	held := listenTCP(t, "127.0.0.1:0")
	heldUDP := listenUDP(t, "127.0.0.1:0")

	t.Run("http", func(t *testing.T) {
		edited := relisten(t, text, "http", held.Addr().String())
		edited = strings.Replace(edited, allOutputs, "{hls: true}", 1)
		res := s.putConfig(edited)
		require.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
		assert.Contains(t, res.body, `"invalid_config"`)
		assert.Contains(t, res.body, "server.http.listen: ")
		assert.Contains(t, res.body, "address already in use")
		got, _ := s.Get("cam")
		assert.True(t, got.Outputs.SRT, "the stream edit of the same text is not applied")
		assert.Equal(t, text, s.fileText())
		assert.Equal(t, before, s.Addrs())
	})

	t.Run("srt, after another listener was started", func(t *testing.T) {
		free := freeTCP(t)
		edited := relisten(t, relisten(t, text, "rtsp", free), "srt", heldUDP.LocalAddr().String())
		_, err := s.reload(edited)
		var errs config.Errors
		require.ErrorAs(t, err, &errs)
		require.Len(t, errs, 1)
		assert.Contains(t, errs[0].Error(), "server.srt.listen: ")
		assert.Contains(t, s.status().LastReloadError, "server.srt.listen: ")
		assert.Equal(t, before, s.Addrs())
		assert.True(t, refused(free), "the listener started before the failure is closed")
	})

	assert.Empty(t, s.status().RestartRequired)
	s.serves()
	assert.Equal(t, gen, s.generation("cam"))
}

// refusingStream is a stream entry the manager refuses beside the server s:
// it listens on the address of the API.
func (s *testServer) refusingStream() string {
	return "  - name: bad\n    inputs:\n      - url: \"rtmp://" + s.Addrs().API + "/in/k3yS3cr3t?mode=listen\"\n    outputs: {hls: true}\n"
}

// An edit that is refused after its new listeners were bound leaves none of
// them: not when the streams refuse it, and not when the file cannot be
// written.
func TestListenerRefusedAfterTheBind(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", allOutputs)) })
	gen := s.generation("cam")
	text := s.fileText()
	before := s.Addrs()
	rtsp, srtPort := freeTCP(t), freeUDP(t)
	srtAddr := "127.0.0.1:" + srtPort
	untouched := func(t *testing.T) {
		t.Helper()
		assert.Equal(t, before, s.Addrs())
		assert.True(t, refused(rtsp), "the new RTSP listener is still bound")
		require.NoError(t, listenUDP(t, srtAddr).Close(), "the new SRT listener is still bound")
		assert.Equal(t, gen, s.generation("cam"))
	}

	t.Run("by the streams, a TCP listener alone", func(t *testing.T) {
		_, err := s.reload(relisten(t, text, "rtsp", rtsp) + s.refusingStream())
		require.ErrorIs(t, err, stream.ErrConflict)
		untouched(t)
	})
	t.Run("by the streams, with the SRT listener", func(t *testing.T) {
		_, err := s.reload(relisten(t, relisten(t, text, "rtsp", rtsp), "srt", srtAddr) + s.refusingStream())
		require.ErrorIs(t, err, stream.ErrConflict)
		untouched(t)
	})
	t.Run("by the write", func(t *testing.T) {
		_, err := s.reload(text)
		require.NoError(t, err)
		s.file.SetHook(func(string) error { return errors.New("no space left on device") })
		defer s.file.SetHook(nil)
		res := s.putConfig(relisten(t, relisten(t, text, "rtsp", rtsp), "srt", srtAddr))
		require.Equal(t, http.StatusInternalServerError, res.code, res.body)
		assert.Contains(t, res.body, `"config_write_failed"`)
		assert.Equal(t, text, s.fileText())
		untouched(t)
	})
	s.serves()
}

// A UDP listener is not bound before the streams were asked: its socket
// would bind beside that of a stream that listens on the port, and take
// its datagrams until the refusal.
func TestListenerSRTAsksTheStreamsFirst(t *testing.T) {
	// The stream's input is scripted and binds nothing: the socket that
	// holds its port here fails any bind, so the error says which came
	// first.
	held := listenUDP(t, "127.0.0.1:0").LocalAddr().String()
	s := testConfig(t, func(su *setup) {
		su.Text = baseText("  - name: cam\n    inputs:\n      - url: \"srt://" + held + "?mode=listener\"\n    outputs: {hls: true}\n")
	})
	gen := s.generation("cam")
	before := s.Addrs()
	_, err := s.reload(relisten(t, s.fileText(), "srt", held))
	require.ErrorIs(t, err, stream.ErrConflict)
	assert.ErrorContains(t, err, "cam")
	assert.Equal(t, before, s.Addrs())
	assert.Equal(t, gen, s.generation("cam"))
}

// The listeners whose port is free are opened before any listener is
// closed for a swap: when one of them cannot be bound, nothing was closed.
func TestListenerBindsBeforeItCloses(t *testing.T) {
	addr := freeTCP(t)
	s := testConfig(t, func(su *setup) {
		su.Text = relisten(t, baseText(streamYAML("cam", allOutputs)), "rtsp", addr)
	})
	s.generation("cam")
	before, old := s.Addrs(), s.rtspSrv()
	held := listenUDP(t, "127.0.0.1:0").LocalAddr().String()
	edited := strings.Replace(s.fileText(), `rtsp: {listen: "`+addr+`"}`, `rtsp: {listen: "`+addr+`", app: "cams"}`, 1)
	_, err := s.reload(relisten(t, edited, "srt", held))
	var errs config.Errors
	require.ErrorAs(t, err, &errs)
	assert.Contains(t, errs[0].Error(), "server.srt.listen: ")
	assert.Same(t, old, s.rtspSrv(), "the RTSP listener was closed for an edit that is refused")
	assert.Equal(t, before, s.Addrs())
}

// The same address written with a host name is a swap on the same port, not
// a second bind of it.
func TestListenerHostRespelled(t *testing.T) {
	addr := freeTCP(t)
	s := testConfig(t, func(su *setup) {
		su.Text = relisten(t, baseText(streamYAML("cam", "{hls: true}")), "http", addr)
	})
	gen := s.generation("cam")
	_, p, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	res, err := s.reload(strings.Replace(s.fileText(), `http: {listen: "`+addr+`"}`, `http: {listen: "localhost:`+p+`"}`, 1))
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	assert.Equal(t, portNum(t, addr), s.Endpoints().HTTP)
	s.playsHLS("cam")
	assert.Equal(t, gen, s.generation("cam"))
}

// SRT binds IP addresses only. A host name on the port of the listener in
// force is refused before that listener is touched: what plays on it goes on.
func TestListenerSRTHostName(t *testing.T) {
	addr := "127.0.0.1:" + freeUDP(t)
	s := testConfig(t, func(su *setup) {
		su.Text = relisten(t, baseText(streamYAML("cam", allOutputs)), "srt", addr)
	})
	old, text := s.srtSrv(), s.fileText()
	res := s.putConfig(strings.Replace(text, addr, strings.Replace(addr, "127.0.0.1", "localhost", 1), 1))
	assert.Equal(t, http.StatusUnprocessableEntity, res.code, res.body)
	assert.Contains(t, res.body, "server.srt.listen: ")
	assert.Contains(t, res.body, "the host must be an IP address")
	assert.Same(t, old, s.srtSrv(), "the SRT listener was replaced")
	assert.Equal(t, addr, s.Addrs().SRT)
	assert.Equal(t, text, s.fileText())
}

// An option of a listener that keeps its port replaces the listener on that
// port: what played on it ends with the reason listener_closed, the new
// one serves with the option, and its counters go on.
func TestListenerSwapOnTheSamePort(t *testing.T) {
	addr := "127.0.0.1:" + freeUDP(t)
	s := testConfig(t, func(su *setup) {
		su.Text = relisten(t, baseText(streamYAML("cam", allOutputs)), "srt", addr)
	})
	gen := s.generation("cam")
	text := s.fileText()
	var c srt.Conn
	require.Eventually(t, func() bool {
		var err error
		c, err = srtCaller(addr, "cam", "")
		return err == nil
	}, waitFor, 50*time.Millisecond, "no SRT receiver of cam")
	defer c.Close()
	require.True(t, srtRead(c))
	const rejected = "openstreamer_output_rejected_total"
	unknown := s.metric(rejected, "output", "srt", "reason", "unknown")
	_, err := srtCaller(addr, "nope", "")
	require.Error(t, err)
	require.InDelta(t, unknown+1, s.metric(rejected, "output", "srt", "reason", "unknown"), 0)
	old := s.srtSrv()

	res, err := s.reload(strings.Replace(text, `srt: {listen: "`+addr+`"}`, `srt: {listen: "`+addr+`", latency_ms: 300, app: "feeds"}`, 1))
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	assert.Equal(t, addr, s.Addrs().SRT)
	assert.NotSame(t, old, s.srtSrv())
	assert.Equal(t, "feeds", s.Endpoints().SRTApp)
	// The receiver of the old listener was ended, and why.
	_ = c.SetReadDeadline(time.Now().Add(waitFor))
	_, err = io.Copy(io.Discard, c) // nil at the end of the stream
	var ne net.Error
	assert.False(t, errors.As(err, &ne) && ne.Timeout(), "the old receiver was not ended")
	assert.InDelta(t, 1, s.revokedByListener("srt"), 0)
	// The new one serves under the new app, and counts on.
	_, err = srtCaller(addr, "cam", "")
	require.Error(t, err, "live/cam is no stream ID of the app feeds")
	require.Eventually(t, func() bool {
		cfg := srt.DefaultConfig()
		cfg.StreamId = "feeds/cam"
		cfg.ConnectionTimeout = 3 * time.Second
		nc, err := srt.Dial("srt", addr, cfg)
		if err != nil {
			return false
		}
		defer nc.Close()
		return srtRead(nc)
	}, waitFor, 50*time.Millisecond)
	assert.GreaterOrEqual(t, s.metric(rejected, "output", "srt", "reason", "unknown"), unknown+2, "the counter did not start again")
	assert.Equal(t, gen, s.generation("cam"))
}

// An edit that the streams refuse closes no listener, not even the one a
// swap on the same port would have closed first: its sessions go on.
func TestListenerSwapRefusedByTheStreams(t *testing.T) {
	addr := "127.0.0.1:" + freeUDP(t)
	s := testConfig(t, func(su *setup) {
		su.Text = relisten(t, baseText(streamYAML("cam", allOutputs)), "srt", addr)
	})
	gen := s.generation("cam")
	text := s.fileText()
	before := s.Addrs()
	var c srt.Conn
	require.Eventually(t, func() bool {
		var err error
		c, err = srtCaller(addr, "cam", "")
		return err == nil
	}, waitFor, 50*time.Millisecond, "no SRT receiver of cam")
	defer c.Close()
	require.True(t, srtRead(c))
	old := s.srtSrv()

	// The SRT listener gets another latency on its port, and the RTMP
	// listener that cam plays on is dropped.
	edited := strings.Replace(text, `srt: {listen: "`+addr+`"}`, `srt: {listen: "`+addr+`", latency_ms: 300}`, 1)
	edited = strings.Replace(edited, `  rtmp: {listen: "127.0.0.1:0"}`+"\n", "", 1)
	require.NotContains(t, edited, "rtmp: {listen")
	_, err := s.reload(edited)
	require.ErrorIs(t, err, stream.ErrInvalid)
	assert.ErrorContains(t, err, "server.rtmp.listen")

	assert.Same(t, old, s.srtSrv(), "the SRT listener was replaced")
	assert.Equal(t, before, s.Addrs())
	assert.True(t, srtRead(c), "the receiver of the listener was ended")
	assert.InDelta(t, 0, s.revokedByListener("srt"), 0)
	require.NoError(t, dialTCP(t, before.RTMP).Close())
	assert.Equal(t, gen, s.generation("cam"))
}

// A swap on the same port that fails leaves the server with the listener
// it had: the old one is started again, and the edit is refused.
func TestListenerSwapFailsAndRestores(t *testing.T) {
	ca, cert, key := tlsPair(t)
	plain := freeTCP(t)
	server := strings.Replace(tlsServerYAML(cert, key),
		`rtsp: {listen: "127.0.0.1:0", tls_listen: "127.0.0.1:0"}`, `rtsp: {listen: "`+plain+`"}`, 1)
	s := tlsStartPath(t, writeConfig(t, tlsText(server, streamYAML("cam", "{hls: true, rtsp: true}"))), ca, nil)
	gen := s.generation("cam")
	text := s.fileText()
	before := s.Addrs()
	old := s.rtspSrv()
	held := listenTCP(t, "127.0.0.1:0")

	_, err := s.reload(strings.Replace(text, `rtsp: {listen: "`+plain+`"}`,
		`rtsp: {listen: "`+plain+`", tls_listen: "`+held.Addr().String()+`"}`, 1))
	var errs config.Errors
	require.ErrorAs(t, err, &errs)
	assert.Contains(t, errs[0].Error(), "server.rtsp.tls_listen: ")
	assert.Equal(t, before, s.Addrs())
	assert.NotSame(t, old, s.rtspSrv(), "the listener was closed for the swap and started again")
	require.Eventually(t, func() bool {
		resp, err := dialRawRTSP(t, plain, nil).do("DESCRIBE", "rtsp://"+plain+"/live/cam", "Accept", "application/sdp")
		return err == nil && resp.StatusCode == http.StatusOK
	}, waitFor, 50*time.Millisecond)
	assert.Equal(t, gen, s.generation("cam"))
	assert.Equal(t, http.StatusOK, s.do(http.MethodGet, "/healthz", "", "").code)

	// The streams are asked before any listener is closed: an edit they
	// refuse leaves the very listener in place.
	old = s.rtspSrv()
	_, err = s.reload(strings.Replace(text, `rtsp: {listen: "`+plain+`"}`, `rtsp: {listen: "`+plain+`", app: "cams"}`, 1) +
		s.refusingStream())
	require.ErrorIs(t, err, stream.ErrConflict)
	assert.Same(t, old, s.rtspSrv())
	assert.Equal(t, before, s.Addrs())

	// The same swap with a port the system chooses.
	res, err := s.reload(strings.Replace(text, `rtsp: {listen: "`+plain+`"}`, `rtsp: {listen: "`+plain+`", tls_listen: "127.0.0.1:0"}`, 1))
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	assert.Equal(t, plain, s.Addrs().RTSP)
	require.NoError(t, dialTCP(t, s.Addrs().RTSPS).Close())
	assert.Equal(t, gen, s.generation("cam"))
}

// The claim of an SRT listener on 0.0.0.0 is for IPv4 alone. One on [::] is
// counted for both versions on purpose: ":9000", which is on both, reports
// "[::]:9000" once it is bound.
func TestSRTClaim(t *testing.T) {
	for addr, ipv4 := range map[string]bool{"0.0.0.0:9000": true, "[::]:9000": false, ":9000": false, "127.0.0.1:9000": false} {
		lis, err := forManager(Addrs{SRT: addr, HTTP: "0.0.0.0:9000"}, config.Server{})
		require.NoError(t, err)
		require.Len(t, lis.Reserved, 2)
		assert.False(t, lis.Reserved[0].IPv4, "HTTP: package net binds both versions")
		assert.Equal(t, ipv4, lis.Reserved[1].IPv4, addr)
	}
}

// When the listener an edit closed for a swap cannot be opened again, the
// server does not run on without it: Run ends with the failure.
func TestListenerRestoreFailsEndsRun(t *testing.T) {
	addr := "127.0.0.1:" + freeUDP(t)
	srv, _, _ := newStopped(t, relisten(t, baseText(streamYAML("cam", "{hls: true}")), "srt", addr), nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- srv.Run(ctx) }()

	// The steps of an apply by hand, so that another process can take the
	// port in the moment it is free.
	srv.cfg.Lock()
	want := srv.live.Load().sec
	want.SRT.LatencyMS = 300
	c, err := srv.prepare(want)
	require.NoError(t, err)
	require.Equal(t, []kind{kindSRT}, c.deferred)
	c.makeRoom(kindSRT)
	listenUDP(t, addr)
	err = c.displace()
	srv.cfg.Unlock()

	var errs config.Errors
	require.ErrorAs(t, err, &errs)
	assert.Contains(t, errs[0].Error(), "server.srt.listen: ")
	assert.Empty(t, srv.Addrs().SRT, "the listener that is gone is not reported")
	select {
	case err := <-done:
		require.ErrorContains(t, err, "server: srt: the listener could not be opened again")
	case <-time.After(waitFor):
		require.Fail(t, "Run went on without the listener")
	}
}

// The players of a listener that is replaced end with the reason
// listener_closed, and can come back on the new address at once; the other
// listeners' sessions go on.
func TestListenerSessionsEnd(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", allOutputs)) })
	gen := s.generation("cam")
	p := s.playsTS("/live/cam/stream.ts")
	require.Eventually(t, func() bool { return p.n.Load() > 10000 }, waitFor, 20*time.Millisecond)
	c, err := srtCaller(s.Addrs().SRT, "cam", "")
	require.NoError(t, err)
	defer c.Close()
	require.True(t, srtRead(c))
	s.waitSessions("", 2)

	res, err := s.reload(relisten(t, s.fileText(), "http", freeTCP(t)))
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	select {
	case <-p.done:
	case <-time.After(waitFor):
		require.Fail(t, "the HTTP-TS player of the closed listener goes on")
	}
	assert.InDelta(t, 1, s.revokedByListener("httpts"), 0)
	assert.InDelta(t, 0, s.revokedByListener("srt"), 0)
	recs := s.waitSessions("", 1)
	assert.Equal(t, "srt", string(recs[0].Output))
	require.True(t, srtRead(c), "the SRT receiver goes on")
	// Nobody is held: the viewer comes back on the new address.
	s.readsTS("cam")
	assert.Equal(t, gen, s.generation("cam"))
}

// A client of an HTTP listener that leaves, with a connection that asked
// nothing yet or a request that still runs, delays neither the listener
// that takes its place nor the edit: the old one closes at once and lets
// its clients finish on the side, which the server's stop waits for.
func TestListenerSlowClientDelaysNobody(t *testing.T) {
	const soon = shutdownWait / 2
	addr := freeTCP(t)
	s := testConfig(t, func(su *setup) {
		su.Text = relisten(t, baseText(streamYAML("cam", "{hls: true}")), "http", addr)
	})
	answers := func(addr string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+addr+"/live/none/index.m3u8", nil)
		require.NoError(t, err)
		resp, err := (&http.Client{Timeout: soon, Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
		require.NoError(t, err)
		require.NoError(t, resp.Body.Close())
		assert.Equal(t, http.StatusNotFound, resp.StatusCode)
	}
	edit := func(from, to string) {
		t.Helper()
		began := time.Now()
		_, err := s.reload(strings.Replace(s.fileText(), `http: {listen: "`+from+`"}`, `http: {listen: "`+to+`"}`, 1))
		require.NoError(t, err)
		assert.Less(t, time.Since(began), soon, "the edit waited for the old listener's client")
	}

	// To another address, and to the same one respelled, whose port the new
	// listener needs.
	_, p, err := net.SplitHostPort(addr)
	require.NoError(t, err)
	moved := freeTCP(t)
	for _, to := range []string{"localhost:" + p, moved} {
		dialTCP(t, s.Addrs().HTTP)
		answers(s.Addrs().HTTP) // the connection before it was accepted
		edit(addr, to)
		answers(s.Addrs().HTTP)
		addr = to
	}
	assert.True(t, refused("127.0.0.1:"+p), "the old listener is closed")

	// A request that runs is answered after the edit.
	running, finish := make(chan struct{}), make(chan struct{})
	s.cfg.Lock()
	media := s.mediaH
	s.mediaH = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		close(running)
		<-finish
		w.WriteHeader(http.StatusTeapot)
	})
	s.cfg.Unlock()
	edit(addr, "127.0.0.1:"+p)
	s.cfg.Lock()
	s.mediaH = media
	s.cfg.Unlock()
	slow := dialTCP(t, "127.0.0.1:"+p)
	_, err = io.WriteString(slow, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
	require.NoError(t, err)
	<-running
	edit("127.0.0.1:"+p, moved)
	answers(moved)
	close(finish)
	require.NoError(t, slow.SetReadDeadline(time.Now().Add(waitFor)))
	head := make([]byte, len("HTTP/1.1 418"))
	_, err = io.ReadFull(slow, head)
	require.NoError(t, err)
	assert.Equal(t, "HTTP/1.1 418", string(head))

	// The stop leaves no old listener's client behind.
	last := dialTCP(t, moved)
	answers(moved)
	edit(moved, freeTCP(t))
	s.stop()
	require.NoError(t, last.SetReadDeadline(time.Now().Add(100*time.Millisecond)))
	_, err = last.Read(make([]byte, 1))
	var ne net.Error
	assert.False(t, err == nil || errors.As(err, &ne) && ne.Timeout(), "the connection is open after the stop: %v", err)
}

// A publish:// input waits on the shared listeners, and follows them: its
// publisher ends with the listener, and the one that comes back on the new
// address, or under the new app, reaches the same stream, which was never
// rebuilt.
func TestPublishFollowsTheListener(t *testing.T) {
	s, _ := apServer(t, baseText("  - name: studio\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n")+
		sessionsYAML(secretOne))
	url := func(app string) string {
		return "rtmp://" + s.Addrs().RTMP + "/" + app + "/studio?token=" + publishToken(t, "studio")
	}
	ended := func(p *pusher) {
		t.Helper()
		select {
		case <-p.done:
		case <-time.After(waitFor):
			require.Fail(t, "the publisher of the closed listener goes on")
		}
	}
	// The slot of the publisher that ended is free a moment later.
	repush := func(u string) *pusher {
		t.Helper()
		var pc *rtmp.PublishConn
		require.Eventually(t, func() bool {
			var err error
			pc, err = tryRTMP(t, u, rtmp.Config{})
			return err == nil
		}, waitFor, 50*time.Millisecond, "no publisher is taken")
		return loopRTMP(t, pc)
	}
	p, _ := pushRTMP(t, url("live"), rtmp.Config{})
	s.playsHLS("studio")
	s.waitSessions("?direction=publish", 1)
	gen := s.generation("studio")
	before := s.Addrs().RTMP

	// The address moves.
	text := s.fileText()
	moved := relisten(t, text, "rtmp", freeTCP(t))
	res, err := s.reload(moved)
	require.NoError(t, err)
	assert.Equal(t, "unchanged", applied(t, res, "studio"))
	ended(p)
	assert.True(t, refused(before))
	p = repush(url("live"))
	s.waitSessions("?direction=publish", 1)

	// The app changes on the listener that stays.
	addr := s.Addrs().RTMP
	res, err = s.reload(strings.Replace(moved, `rtmp: {listen: "`+addr+`"}`, `rtmp: {listen: "`+addr+`", app: "in"}`, 1))
	require.NoError(t, err)
	assert.Empty(t, res.RestartRequired)
	assert.Equal(t, addr, s.Addrs().RTMP)
	assert.Equal(t, "in", s.Endpoints().RTMPApp)
	ended(p)
	_, err = tryRTMP(t, url("live"), rtmp.Config{})
	require.Error(t, err, "the old app routes no publisher")
	repush(url("in"))
	s.waitSessions("?direction=publish", 1)
	s.playsHLS("studio")
	st, ok := s.Manager().Status("studio")
	require.True(t, ok)
	assert.Equal(t, gen, st.Generation, "the stream was not rebuilt")
}

// The TLS listeners and rtsp.srtp need the certificate the process started
// with: without one they stay restart_required, and nothing is opened.
func TestListenersTLSNeedsTheStartsCertificate(t *testing.T) {
	_, cert, key := tlsPair(t)
	s := testConfig(t, nil)
	before := s.Addrs()
	text := s.fileText()
	edited := strings.Replace(text, "server:\n", "server:\n  tls: {cert_file: \""+cert+"\", key_file: \""+key+"\"}\n", 1)
	edited = strings.Replace(edited, `http: {listen: "127.0.0.1:0"}`, `http: {listen: "127.0.0.1:0", tls_listen: "127.0.0.1:0"}`, 1)
	edited = strings.Replace(edited, `rtmp: {listen: "127.0.0.1:0"}`, `rtmp: {listen: "127.0.0.1:0", tls_listen: "127.0.0.1:0", app: "in"}`, 1)
	edited = strings.Replace(edited, `rtsp: {listen: "127.0.0.1:0"}`, `rtsp: {listen: "127.0.0.1:0", tls_listen: "127.0.0.1:0", srtp: true}`, 1)
	res, err := s.reload(edited)
	require.NoError(t, err)
	assert.Equal(t, []string{
		"server.http.tls_listen", "server.rtmp.tls_listen", "server.rtsp.srtp", "server.rtsp.tls_listen",
		"server.tls.cert_file", "server.tls.key_file",
	}, res.RestartRequired)
	a := s.Addrs()
	assert.Empty(t, a.HTTPS+a.RTMPS+a.RTSPS)
	// What needs no certificate of the same edit is applied.
	assert.Equal(t, "in", s.Endpoints().RTMPApp)
	assert.Equal(t, before.RTSP, a.RTSP, "the RTSP listener is as it was")
}

// Applies that change the listeners at the same time leave the server with
// exactly the listeners of the text that came last.
func TestListenersConcurrentApplies(t *testing.T) {
	s := testConfig(t, func(su *setup) { su.Text = baseText(streamYAML("cam", "{hls: true}")) })
	text := s.fileText()
	texts := []string{
		text,
		strings.Replace(text, `  srt: {listen: "127.0.0.1:0"}`+"\n", "", 1),
		strings.Replace(text, `  rtsp: {listen: "127.0.0.1:0"}`+"\n", "", 1),
		strings.Replace(text, `rtmp: {listen: "127.0.0.1:0"}`, `rtmp: {listen: "127.0.0.1:0", app: "in"}`, 1),
	}
	var wg sync.WaitGroup
	for i := range 4 {
		wg.Go(func() {
			for n := range 6 {
				_, etag := s.ConfigText()
				_, err := s.PutConfig(bg, []byte(texts[(i+n)%len(texts)]), etag)
				if err != nil && !errors.Is(err, api.ErrPrecondition) {
					assert.NoError(t, err)
					return
				}
			}
		})
	}
	wg.Wait()
	final := s.fileText()
	a := s.Addrs()
	assert.Equal(t, strings.Contains(final, "  srt: "), a.SRT != "")
	assert.Equal(t, strings.Contains(final, "  rtsp: "), a.RTSP != "")
	want := "live"
	if strings.Contains(final, `app: "in"`) {
		want = "in"
	}
	assert.Equal(t, want, s.Endpoints().RTMPApp)
	assert.Empty(t, s.status().RestartRequired)
	require.NoError(t, dialTCP(t, a.RTMP).Close())
	if a.RTSP != "" {
		require.NoError(t, dialTCP(t, a.RTSP).Close())
	}
	s.playsHLS("cam")
	// Every unit that left was stopped and counted.
	s.tally.mu.Lock()
	assert.Empty(t, s.tally.leaving)
	s.tally.mu.Unlock()
}

// Once the server stops, an apply changes no listener.
func TestApplyAfterTheStop(t *testing.T) {
	s := testConfig(t, nil)
	text := s.fileText()
	s.stop()
	// On a port that is taken: had it tried to bind, the error would be
	// the bind's.
	_, err := s.reload(relisten(t, text, "rtsp", listenTCP(t, "127.0.0.1:0").Addr().String()))
	require.ErrorIs(t, err, stream.ErrClosed)
}

// fill sets every field under v to a value made from n, so that two values
// filled with different n differ in every key.
func fill(v reflect.Value, n int) {
	//nolint:exhaustive // the kinds of the config's server section
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			fill(v.Field(i), n)
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(v.Elem(), n)
	case reflect.String:
		v.SetString("v" + strconv.Itoa(n))
	case reflect.Bool:
		v.SetBool(n%2 == 0)
	case reflect.Int:
		v.SetInt(int64(n))
	case reflect.Uint64:
		v.SetUint(uint64(n)) //nolint:gosec // a small test value
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fill(v.Index(0), n)
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
		e := reflect.New(v.Type().Elem()).Elem()
		fill(e, n)
		k := reflect.New(v.Type().Key()).Elem()
		fill(k, n)
		v.SetMapIndex(k, e)
	default:
		panic("fill: a field of kind " + v.Kind().String())
	}
}

// LiveKeys is what inForce takes from the new section, and nothing else:
// every other key of server stays restart_required.
func TestLiveKeysAreInForce(t *testing.T) {
	var a, b config.Server
	fill(reflect.ValueOf(&a).Elem(), 1)
	fill(reflect.ValueOf(&b).Elem(), 2)
	all := a.Diff(b)
	require.NotEmpty(t, all)
	always, withTLS := LiveKeys()
	assert.True(t, slices.IsSorted(always))
	assert.True(t, slices.IsSorted(withTLS))
	left := func(live ...[]string) []string {
		out := slices.Clone(all)
		for _, l := range live {
			for _, k := range l {
				require.Contains(t, all, k, "a live key that is no key of server")
				out = slices.DeleteFunc(out, func(x string) bool { return x == k })
			}
		}
		return out
	}
	assert.Equal(t, left(always), inForce(a, b, false).Diff(b))
	assert.Equal(t, left(always, withTLS), inForce(a, b, true).Diff(b))
	for _, k := range left(always, withTLS) {
		ok := strings.HasPrefix(k, "server.api.") || strings.HasPrefix(k, "server.tls.") ||
			slices.Contains([]string{"server.assets_dir", "server.log.format", "server.transcoder.binary"}, k)
		assert.True(t, ok, "%s is read at the start only, and the package comment does not say why", k)
	}
}

func TestPortsOverlap(t *testing.T) {
	for _, c := range []struct {
		want, held string
		overlap    bool
	}{
		{"127.0.0.1:1935", "127.0.0.1:1935", true},
		{":1935", "127.0.0.1:1935", true},
		{"127.0.0.1:1935", "0.0.0.0:1935", true},
		{"[::]:1935", "127.0.0.1:1935", true},
		{"127.0.0.1:1935", "127.0.0.2:1935", false},
		{"127.0.0.1:1935", "127.0.0.1:1936", false},
		{"127.0.0.1:0", "127.0.0.1:1935", false},
		{"localhost:1935", "127.0.0.1:1935", true},
		{"localhost:1935", "127.0.0.1:1936", false},
		{"[::ffff:127.0.0.1]:1935", "127.0.0.1:1935", true},
		{"nonsense", "127.0.0.1:1935", false},
		{"127.0.0.1:1935", "nonsense", false},
	} {
		assert.Equal(t, c.overlap, portsOverlap(c.want, c.held), "%s over %s", c.want, c.held)
	}
}

// A held listener accepts nothing until its release, and a Close ends the
// wait.
func TestHeldListener(t *testing.T) {
	h := hold(listenTCP(t, "127.0.0.1:0"))
	accepted := make(chan error, 1)
	go func() {
		c, err := h.Accept()
		if err == nil {
			_ = c.Close()
		}
		accepted <- err
	}()
	c := dialTCP(t, h.Addr().String()) // the kernel takes it; nothing accepts
	select {
	case <-accepted:
		require.Fail(t, "a held listener accepted")
	case <-time.After(50 * time.Millisecond):
	}
	h.release()
	h.release()
	require.NoError(t, <-accepted)
	require.NoError(t, c.Close())

	h = hold(listenTCP(t, "127.0.0.1:0"))
	go func() {
		_, err := h.Accept()
		accepted <- err
	}()
	require.NoError(t, h.Close())
	require.ErrorIs(t, <-accepted, net.ErrClosed)
}

// sum adds every counter of the output servers' stats: a field of a kind
// it does not know would panic here.
func TestSumOfStats(t *testing.T) {
	var r rtspplay.Stats
	fill(reflect.ValueOf(&r).Elem(), 3)
	total := r
	sum(&total, r)
	assert.Equal(t, 6, total.Players)
	assert.Equal(t, uint64(6), total.EndedRevoked)
	assert.Equal(t, uint64(6), total.Server.TLSHandshakeFailures)
	assert.Equal(t, uint64(6), total.Mux.IgnoredFrames)
	var x srtout.Stats
	fill(reflect.ValueOf(&x).Elem(), 2)
	sum(&x, x)
	assert.Equal(t, uint64(4), x.Conns)
	assert.Equal(t, uint64(4), x.RejectedUnknown)
	assert.Panics(t, func() {
		v := struct{ F float64 }{}
		sum(&v, v)
	})
}

// The units' names, and the sessions each one's closing ends.
func TestKinds(t *testing.T) {
	names := make([]string, 0, numKinds)
	for k := range numKinds {
		names = append(names, k.String())
		l := k.sessionsOf()
		assert.NotEmpty(t, l.Output, k.String())
		assert.Equal(t, k == kindHTTPS || k == kindRTMPS, l.TLS, k.String())
		assert.Equal(t, k == kindRTSP || k == kindSRT, l.Both, k.String())
	}
	assert.Equal(t, []string{"http", "https", "rtmp", "rtmps", "rtsp", "srt"}, names)
	assert.Equal(t, "listener", numKinds.String())
	assert.Empty(t, numKinds.sessionsOf().Output)
	cfg, on := cfgOf(numKinds, config.Server{})
	assert.Nil(t, cfg)
	assert.False(t, on)
	assert.Nil(t, socksOf(nil))
	_, err := (&Server{}).startUnit(numKinds, nil, nil, nil)
	require.Error(t, err)
	assert.Equal(t, []string{"a", ""}, planned{keys: rtspCfg{listen: "a"}}.addrs())
}
