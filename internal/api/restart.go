package api

import (
	"errors"
	"net/http"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// pathRestart is the restart of one stream.
const pathRestart = pathStream + "/restart"

// restartStream ends the running generation of a stream and has it built
// again from the same config. The body, if any, is ignored. It does not
// wait for the stream to be up: 202 with the status as it is now.
func (a *API) restartStream(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	st, err := a.opt.Backend.RestartStream(r.Context(), name)
	switch {
	case errors.Is(err, stream.ErrNoStream):
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
	case errors.Is(err, stream.ErrDisabled):
		writeError(w, http.StatusConflict, codeNotRunning, "the stream is disabled", nil)
	case errors.Is(err, stream.ErrNotRunning):
		writeError(w, http.StatusConflict, codeNotRunning, "the stream cannot run: the last_error of its status says why", nil)
	case err != nil:
		a.fail(w, r, err)
	default:
		writeJSON(w, http.StatusAccepted, newStatusDoc(st))
	}
}
