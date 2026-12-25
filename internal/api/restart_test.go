package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

func TestRestartRoute(t *testing.T) {
	const target = "/api/v1/streams/cam/restart"
	e := newEnv(t)
	e.seedCam()

	t.Run("accepted", func(t *testing.T) {
		e.be.reset()
		rec := e.do(http.MethodPost, target, with(editor, body("application/json", []byte(`{"ignored":true}`)))...)
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		var st stream.Status
		require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &st))
		assert.Equal(t, "cam", st.Name, "the stream's status")
		assert.Equal(t, []string{"RestartStream cam"}, e.be.callList())
	})
	t.Run("between generations", func(t *testing.T) {
		// As the status routes answer: since null, not the year 1.
		was := e.be.statuses["cam"]
		defer func() { e.be.statuses["cam"] = was }()
		e.be.statuses["cam"] = stream.Status{Name: "cam", State: "starting"}
		rec := e.do(http.MethodPost, target, editor...)
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
		assert.Contains(t, rec.Body.String(), `"since":null`)
		assert.JSONEq(t, e.do(http.MethodGet, "/api/v1/streams/cam/status", editor...).Body.String(), rec.Body.String())
	})
	t.Run("roles", func(t *testing.T) {
		e.be.reset()
		rec := e.do(http.MethodPost, target, viewer...)
		require.Equal(t, http.StatusForbidden, rec.Code)
		assert.Equal(t, codeForbidden, errOf(t, rec).Code)
		e.setUsers(tokenUser("backend", "cam"))
		defer e.setUsers()
		rec = e.do(http.MethodPost, target, basic("backend", tokPass), xrb)
		require.Equal(t, http.StatusForbidden, rec.Code)
		rec = e.do(http.MethodPost, target, basic("ops", edPass))
		require.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, "the X-Requested-By header is required", errOf(t, rec).Message)
		assert.Empty(t, e.be.callList())
	})
	t.Run("a name no stream can have", func(t *testing.T) {
		e.be.reset()
		rec := e.do(http.MethodPost, "/api/v1/streams/a..b/restart", editor...)
		require.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "no such stream", errOf(t, rec).Message)
		assert.Empty(t, e.be.callList(), "the backend is not called")
	})
	for _, tc := range []struct {
		err     error
		status  int
		code    string
		message string
	}{
		{stream.ErrNoStream, http.StatusNotFound, codeNotFound, "no such stream"},
		{stream.ErrDisabled, http.StatusConflict, codeNotRunning, "the stream is disabled"},
		{stream.ErrNotRunning, http.StatusConflict, codeNotRunning, "the stream cannot run: the last_error of its status says why"},
		{
			ErrSkippedEntries, http.StatusConflict, codeSkipped,
			"the config holds entries that were skipped at start; fix or remove them first",
		},
		{config.Errors{errors.New("sessions.geoip_db: the file cannot be read")}, http.StatusUnprocessableEntity, codeInvalidConf, "the config is invalid"},
		{stream.ErrClosed, http.StatusServiceUnavailable, codeUnavailable, "the server is stopping"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			e.be.restartErr = tc.err
			defer func() { e.be.restartErr = nil }()
			rec := e.do(http.MethodPost, target, editor...)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			d := errOf(t, rec)
			assert.Equal(t, tc.code, d.Code)
			assert.Equal(t, tc.message, d.Message)
		})
	}
}
