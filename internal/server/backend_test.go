package server

import (
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/rtmp"
)

// portNum is the port of a bound host:port, as a number.
func portNum(t *testing.T, addr string) int {
	t.Helper()
	n, err := strconv.Atoi(port(t, addr))
	require.NoError(t, err)
	return n
}

// The ports are Addrs' ports, the apps the config's, and an off listener
// is left out with its app (R-CN10).
func TestServerBackendEndpoints(t *testing.T) {
	t.Run("plain, srt off", func(t *testing.T) {
		s := testConfig(t, func(su *setup) {
			su.Text = strings.Replace(baseText(), `rtmp: {listen: "127.0.0.1:0"}`, `rtmp: {listen: "127.0.0.1:0", app: "in"}`, 1)
			su.Text = strings.Replace(su.Text, `  srt: {listen: "127.0.0.1:0"}`+"\n", "", 1)
		})
		a := s.Addrs()
		require.Empty(t, a.SRT)
		assert.Equal(t, api.Endpoints{
			HTTP: portNum(t, a.HTTP), RTMP: portNum(t, a.RTMP), RTMPApp: "in", RTSP: portNum(t, a.RTSP), RTSPApp: "live",
		}, s.Endpoints())

		// Over the API, as GET /api/v1/me: ports and apps, no address.
		res := s.do(http.MethodGet, "/api/v1/me", "eye", "")
		require.Equal(t, http.StatusOK, res.code, res.body)
		assert.JSONEq(t, `{"name":"eye","role":"viewer","streams":null,"version":"test","endpoints":{`+
			`"http":`+port(t, a.HTTP)+`,"rtmp":`+port(t, a.RTMP)+`,"rtmp_app":"in",`+
			`"rtsp":`+port(t, a.RTSP)+`,"rtsp_app":"live"}}`, res.body)
		assert.NotContains(t, res.body, "127.0.0.1")
	})

	t.Run("tls, the plain rtmp and rtsp off", func(t *testing.T) {
		_, cert, key := tlsPair(t)
		text := tlsText(tlsServerYAML(cert, key))
		text = strings.Replace(text, `rtmp: {listen: "127.0.0.1:0", tls_listen`, `rtmp: {app: "sec", tls_listen`, 1)
		text = strings.Replace(text, `rtsp: {listen: "127.0.0.1:0", tls_listen`, `rtsp: {tls_listen`, 1)
		s := testConfig(t, func(su *setup) { su.Text = text })
		a := s.Addrs()
		require.Empty(t, a.RTMP)
		require.Empty(t, a.RTSP)
		assert.Equal(t, api.Endpoints{
			HTTP: portNum(t, a.HTTP), HTTPS: portNum(t, a.HTTPS),
			RTMPS: portNum(t, a.RTMPS), RTMPApp: "sec",
			RTSPS: portNum(t, a.RTSPS), RTSPApp: "live",
			SRT: portNum(t, a.SRT), SRTApp: "live",
		}, s.Endpoints())
	})

	for addr, want := range map[string]int{"": 0, "127.0.0.1:0": 0, "[::1]:8443": 8443, "x": 0, "h:99999": 0, "h:p": 0} {
		assert.Equal(t, want, portOf(addr), addr)
	}
}

// A configured and a runtime stream (an RTMP push to a prefix template):
// both, sorted by name, as GET /api/v1/status shows them (R-CN11).
func TestServerBackendStatuses(t *testing.T) {
	s, _ := apServer(t, baseText("  - name: studio\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n")+
		sessionsYAML(secretOne)+templatesYAML(camsTemplate()))
	names := func(list []stream.Status) []string {
		out := make([]string, 0, len(list))
		for _, st := range list {
			out = append(out, st.Name)
		}
		return out
	}
	assert.Equal(t, []string{"studio"}, names(s.Statuses()))

	pushRTMP(t, "rtmp://"+s.Addrs().RTMP+"/cams/cam1", rtmp.Config{})
	s.playsHLS("cams-cam1")
	list := s.Statuses()
	require.Equal(t, []string{"cams-cam1", "studio"}, names(list))
	assert.True(t, list[0].Runtime)
	assert.Equal(t, "cams", list[0].Template)
	assert.False(t, list[1].Runtime)
	assert.NotNil(t, list[1].Sessions, "the server's status, with its sessions")

	res := s.do(http.MethodGet, "/api/v1/status", "eye", "")
	require.Equal(t, http.StatusOK, res.code, res.body)
	assert.Contains(t, res.body, `"name":"cams-cam1"`)
	assert.Less(t, strings.Index(res.body, `"name":"cams-cam1"`), strings.Index(res.body, `"name":"studio"`))
}

// The manual input switch over the API: the server answers with the
// manager's ActivateInput.
func TestServerBackendActivateInput(t *testing.T) {
	s, _ := apServer(t, baseText("  - name: studio\n    inputs:\n      - url: \"publish://\"\n    outputs: {hls: true}\n")+
		sessionsYAML(secretOne))
	const path = "/api/v1/streams/studio/inputs/0/activate"
	var res response
	require.Eventually(t, func() bool {
		res = s.do(http.MethodPost, path, "ops", "")
		return res.code != http.StatusConflict // until the first generation is built
	}, 5*time.Second, 10*time.Millisecond)
	require.Equal(t, http.StatusAccepted, res.code, res.body)
	assert.JSONEq(t, `{"stream":"studio","input":0,"state":"switching","pinned_input":0}`, res.body)
	st, ok := s.Status("studio")
	require.True(t, ok)
	assert.Equal(t, 0, st.PinnedInput)

	res = s.do(http.MethodPost, "/api/v1/streams/studio/inputs/1/activate", "ops", "")
	require.Equal(t, http.StatusNotFound, res.code, res.body)
	assert.Contains(t, res.body, `"no such input"`)
	res = s.do(http.MethodPost, "/api/v1/streams/nope/inputs/0/activate", "ops", "")
	require.Equal(t, http.StatusNotFound, res.code, res.body)
	assert.Contains(t, res.body, `"no such stream"`)
	res = s.do(http.MethodPost, path, "eye", "")
	require.Equal(t, http.StatusForbidden, res.code, res.body)
}
