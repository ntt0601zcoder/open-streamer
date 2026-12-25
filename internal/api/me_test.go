package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
)

func TestMeEditor(t *testing.T) {
	e := newEnv(t)
	e.api.opt.Version = "v-test"
	rec := e.do(http.MethodGet, pathMe, editor...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"name":"ops","role":"editor","streams":null,"version":"v-test",`+
		`"endpoints":{"http":18080,"rtmp":19350,"rtmp_app":"live"}}`, rec.Body.String())
	assert.Equal(t, "no-store", rec.Header().Get("Cache-Control"))
	assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
	assert.Equal(t, []string{"Endpoints"}, e.be.callList())

	// Without credentials, as with every authenticated route.
	assert.Equal(t, http.StatusUnauthorized, e.do(http.MethodGet, pathMe).Code)
}

// An editor with a mint list sees it (I-1).
func TestMeEditorWithStreams(t *testing.T) {
	e := newEnv(t)
	e.setUsers(auth.User{Name: "ops", Role: auth.Editor, Hash: testHash(edPass), Streams: []string{"a"}})
	rec := e.do(http.MethodGet, pathMe, editor...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	m := jsonOf(t, rec.Body.Bytes())
	assert.Equal(t, []any{"a"}, m["streams"])
	assert.Equal(t, "editor", m["role"])
}

// A viewer cannot mint: its streams are null even if the config gave
// one.
func TestMeViewer(t *testing.T) {
	e := newEnv(t)
	e.setUsers(auth.User{Name: "lens", Role: auth.Viewer, Hash: testHash(viPass), Streams: []string{"a"}})
	for _, who := range []string{"eye", "lens"} {
		rec := e.do(http.MethodGet, pathMe, basic(who, viPass))
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.JSONEq(t, `{"name":"`+who+`","role":"viewer","streams":null,"version":"v2.0.0-test",`+
			`"endpoints":{"http":18080,"rtmp":19350,"rtmp_app":"live"}}`, rec.Body.String())
	}
}

func TestMeTokenRole(t *testing.T) {
	e := newEnv(t)
	e.setUsers(tokenUser("backend", "a", "b"))
	e.be.ends = Endpoints{
		HTTP: 8080, HTTPS: 8443, RTMP: 19350, RTMPS: 19351, RTMPApp: "live",
		RTSP: 5554, RTSPS: 5555, RTSPApp: "live", SRT: 9999, SRTApp: "live",
	}
	rec := e.do(http.MethodGet, pathMe, basic("backend", tokPass))
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.JSONEq(t, `{"name":"backend","role":"token","streams":["a","b"],"version":"v2.0.0-test",`+
		`"endpoints":{"http":8080,"https":8443,"rtmp":19350,"rtmps":19351,"rtmp_app":"live",`+
		`"rtsp":5554,"rtsps":5555,"rtsp_app":"live","srt":9999,"srt_app":"live"}}`, rec.Body.String())
}

// A session naming a user its own set does not hold cannot be built by
// the wrapper, but me still answers it with a plain 500, never a body
// that names the user.
func TestMeUnknownUserIs500(t *testing.T) {
	e := newEnv(t)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, pathMe, nil)
	info := &session{pattern: "GET " + pathMe, user: "nobody", role: auth.Viewer, users: e.users.Load()}
	rec := httptest.NewRecorder()
	e.api.me(rec, req.WithContext(context.WithValue(req.Context(), sessionKey{}, info)))
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	assert.NotContains(t, rec.Body.String(), "nobody")
	assert.Empty(t, e.be.callList(), "no backend read for a refused caller")
}
