package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// activation decodes an Activation document strictly.
func activation(t *testing.T, b []byte) stream.Activation {
	t.Helper()
	var a stream.Activation
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	require.NoError(t, dec.Decode(&a), string(b))
	return a
}

func TestActivateRoute(t *testing.T) {
	const target = "/api/v1/streams/cam/inputs/1/activate"
	e := newEnv(t)
	e.seedCam()

	t.Run("switching", func(t *testing.T) {
		e.be.reset()
		rec := e.do(http.MethodPost, target, with(editor, body("application/json", []byte(`{"ignored":true}`)))...)
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
		assert.Equal(t, "application/json", rec.Header().Get("Content-Type"))
		assert.JSONEq(t, `{"stream":"cam","input":1,"state":"switching","pinned_input":1}`, rec.Body.String())
		assert.Equal(t, []string{"ActivateInput cam 1"}, e.be.callList())
	})
	t.Run("already active", func(t *testing.T) {
		e.be.reset()
		e.be.activated = &stream.Activation{Stream: "cam", Input: 1, State: "active", PinnedInput: 1}
		defer func() { e.be.activated = nil }()
		rec := e.do(http.MethodPost, target, editor...)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, stream.Activation{Stream: "cam", Input: 1, State: "active", PinnedInput: 1}, activation(t, rec.Body.Bytes()))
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
		assert.Equal(t, codeForbidden, errOf(t, rec).Code)
		rec = e.do(http.MethodPost, target, basic("ops", edPass))
		require.Equal(t, http.StatusBadRequest, rec.Code)
		assert.Equal(t, "the X-Requested-By header is required", errOf(t, rec).Message)
		assert.Empty(t, e.be.callList())
	})
	t.Run("bad index", func(t *testing.T) {
		e.be.reset()
		for _, index := range []string{"01", "8", "-1", "x", "10", "%20"} {
			rec := e.do(http.MethodPost, "/api/v1/streams/cam/inputs/"+index+"/activate", editor...)
			require.Equal(t, http.StatusNotFound, rec.Code, index)
			d := errOf(t, rec)
			assert.Equal(t, codeNotFound, d.Code, index)
			assert.Equal(t, "no such input", d.Message, index)
		}
		rec := e.do(http.MethodPost, "/api/v1/streams/a..b/inputs/0/activate", editor...)
		require.Equal(t, http.StatusNotFound, rec.Code)
		assert.Equal(t, "no such stream", errOf(t, rec).Message)
		assert.Empty(t, e.be.callList(), "the backend is not called")
	})
	t.Run("every index", func(t *testing.T) {
		for i := range 8 {
			e.be.reset()
			rec := e.do(http.MethodPost, fmt.Sprintf("/api/v1/streams/cam/inputs/%d/activate", i), editor...)
			require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
			assert.Equal(t, []string{fmt.Sprintf("ActivateInput cam %d", i)}, e.be.callList())
		}
	})
	for _, tc := range []struct {
		err     error
		status  int
		code    string
		message string
	}{
		{stream.ErrNoStream, http.StatusNotFound, codeNotFound, "no such stream"},
		{fmt.Errorf("stream: activate: %w", stream.ErrNoInput), http.StatusNotFound, codeNotFound, "no such input"},
		{stream.ErrNotRunning, http.StatusConflict, codeNotRunning, "the stream is not running"},
		{stream.ErrClosed, http.StatusServiceUnavailable, codeUnavailable, "the server is stopping"},
	} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			e.be.activateErr = tc.err
			defer func() { e.be.activateErr = nil }()
			rec := e.do(http.MethodPost, target, editor...)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			d := errOf(t, rec)
			assert.Equal(t, tc.code, d.Code)
			assert.Equal(t, tc.message, d.Message)
		})
	}
}
