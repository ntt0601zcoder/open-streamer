package api

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// pathActivate is the manual input switch (API contract B of v2.0.1).
const pathActivate = pathStream + "/inputs/{index}/activate"

// inputIndexRE is an input index as the route takes it: a plain decimal
// below spec.MaxInputs (8), without a sign or a leading zero.
var inputIndexRE = regexp.MustCompile(`^(0|[1-7])$`)

// activateInput makes an input of a running stream the active one at its
// next key and pins it. The body, if any, is ignored. 202 while the switch
// is under way, 200 when the input was already active.
func (a *API) activateInput(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	raw := r.PathValue("index")
	if !inputIndexRE.MatchString(raw) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such input", nil)
		return
	}
	index, _ := strconv.Atoi(raw) // the pattern is a decimal
	act, err := a.opt.Backend.ActivateInput(r.Context(), name, index)
	switch {
	case errors.Is(err, stream.ErrNoStream):
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
		return
	case errors.Is(err, stream.ErrNoInput):
		writeError(w, http.StatusNotFound, codeNotFound, "no such input", nil)
		return
	case errors.Is(err, stream.ErrNotRunning):
		writeError(w, http.StatusConflict, codeNotRunning, "the stream is not running", nil)
		return
	case err != nil:
		a.fail(w, r, err)
		return
	}
	code := http.StatusAccepted
	if act.State == "active" {
		code = http.StatusOK
	}
	writeJSON(w, code, act)
}
