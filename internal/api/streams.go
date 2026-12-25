package api

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"slices"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// streamName returns the path's stream name; a name no stream can have is
// answered 404, and the Backend is not asked.
func streamName(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("name")
	if !spec.ValidName(name) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
		return "", false
	}
	return name, true
}

// isMedia reports whether the request's Content-Type is the media type
// want, whatever its parameters.
func isMedia(r *http.Request, want string) bool {
	got, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	return err == nil && got == want
}

// streamList is the document of GET /api/v1/streams: the config's raw
// records, and beside them the runtime streams, which have none (R-TP16).
type streamList struct {
	Streams []spec.Stream        `json:"streams"` // by name; [] when none
	Runtime []stream.RuntimeInfo `json:"runtime"` // by name; [] when none
}

func (a *API) listStreams(w http.ResponseWriter, _ *http.Request) {
	list := a.opt.Backend.List()
	out := streamList{
		Streams: make([]spec.Stream, len(list)),
		Runtime: slices.Clone(a.opt.Backend.Runtime()),
	}
	for i, sp := range list {
		out.Streams[i] = sp.Redacted() // for every role: secrets are write-only (R-T6)
	}
	if out.Runtime == nil {
		out.Runtime = []stream.RuntimeInfo{}
	}
	slices.SortFunc(out.Streams, func(x, y spec.Stream) int { return cmp.Compare(x.Name, y.Name) })
	slices.SortFunc(out.Runtime, func(x, y stream.RuntimeInfo) int { return cmp.Compare(x.Name, y.Name) })
	writeJSON(w, http.StatusOK, out)
}

func (a *API) getStream(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	sp, ok := a.opt.Backend.Get(name)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
		return
	}
	w.Header().Set("ETag", sp.ETag())
	writeJSON(w, http.StatusOK, sp.Redacted())
}

// resolvedStream serves the document a configured or a runtime stream
// runs, its template's units filled in, redacted (R-TP4). It has no ETag:
// it is no stored document, and no write takes it as a precondition.
func (a *API) resolvedStream(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	sp, ok := a.opt.Backend.Resolved(name)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
		return
	}
	writeJSON(w, http.StatusOK, sp.Redacted())
}

// putResult is the answer to a stream PUT.
type putResult struct {
	Stream  spec.Stream `json:"stream"`
	Applied string      `json:"applied"`
}

func (a *API) putStream(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	if !isMedia(r, "application/json") {
		writeError(w, http.StatusUnsupportedMediaType, codeMediaType, "the body must be application/json", nil)
		return
	}
	if r.ContentLength > spec.MaxSpecBytes {
		tooLarge(w, spec.MaxSpecBytes)
		return
	}
	// One byte more than Decode accepts, so a longer body is found too
	// long there and not cut into a document that happens to parse.
	body := http.MaxBytesReader(w, r.Body, spec.MaxSpecBytes+1)
	raw, err := readAll(body, spec.MaxSpecBytes)
	if err != nil {
		if errors.Is(err, errTooLarge) {
			tooLarge(w, spec.MaxSpecBytes)
			return
		}
		writeError(w, http.StatusBadRequest, codeBadRequest, "the body could not be read", nil)
		return
	}
	sp, err := spec.Decode(bytes.NewReader(raw))
	if err != nil {
		// Decode's errors come from encoding/json, which names fields and
		// types and never quotes a string value; a type error under an
		// input's headers, whose field path would hold a header name, is
		// a fixed text.
		writeError(w, http.StatusBadRequest, codeBadRequest, err.Error(), nil)
		return
	}
	switch sp.Name {
	case "":
		sp.Name = name
	case name:
	default:
		writeError(w, http.StatusBadRequest, codeBadRequest, "the body's name is not the path's", nil)
		return
	}
	// A document that came back from a redacted response holds the mask
	// where a secret is stored: the Backend resolves it against the stored
	// stream (R-T4), or refuses it with config.Errors.
	out, stored, err := a.opt.Backend.PutStream(r.Context(), sp, r.Header.Get("If-Match"))
	if err != nil {
		a.fail(w, r, err)
		return
	}
	status := http.StatusOK
	if out.Applied == "created" {
		status = http.StatusCreated
	}
	w.Header().Set("ETag", stored.ETag())
	writeJSON(w, status, putResult{Stream: stored.Redacted(), Applied: out.Applied})
}

func (a *API) deleteStream(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	if err := a.opt.Backend.DeleteStream(r.Context(), name, r.Header.Get("If-Match")); err != nil {
		a.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// statusDoc is stream.Status with a since that is null between
// generations, where the manager reports the zero time.
type statusDoc struct {
	stream.Status
	Since *time.Time `json:"since"`
}

func (a *API) streamStatus(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	st, ok := a.opt.Backend.Status(name)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
		return
	}
	writeJSON(w, http.StatusOK, newStatusDoc(st))
}

// newStatusDoc is st as the API writes it: since null at the zero time.
func newStatusDoc(st stream.Status) statusDoc {
	doc := statusDoc{Status: st}
	if !st.Since.IsZero() {
		doc.Since = &st.Since
	}
	return doc
}

// pathStatus is the route of every stream's status (R-CN11).
const pathStatus = "/api/v1/status"

// statusList is GET /api/v1/status's document: the status of every
// configured and runtime stream, by name; [] when there is none.
type statusList struct {
	Streams []statusDoc `json:"streams"`
}

// listStatuses answers every stream's status in one read (R-CN11), each
// entry as /api/v1/streams/{name}/status writes it.
func (a *API) listStatuses(w http.ResponseWriter, _ *http.Request) {
	list := a.opt.Backend.Statuses()
	slices.SortFunc(list, func(x, y stream.Status) int { return cmp.Compare(x.Name, y.Name) })
	out := statusList{Streams: make([]statusDoc, len(list))}
	for i, st := range list {
		out.Streams[i] = newStatusDoc(st)
	}
	writeJSON(w, http.StatusOK, out)
}

// thumbnail serves the latest shot, with its arrival time as Last-Modified
// and "<epoch>-<pts>" as ETag; 404 until the first shot.
func (a *API) thumbnail(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	shot, at, ok := a.opt.Backend.Shot(name)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, "no thumbnail", nil)
		return
	}
	h := w.Header()
	h.Set("Content-Type", "image/jpeg")
	h.Set("Cache-Control", "no-cache")
	h.Set("ETag", fmt.Sprintf(`"%d-%d"`, shot.Epoch, shot.PTS))
	// ServeContent adds Last-Modified and answers If-None-Match with a 304.
	http.ServeContent(w, r, "", at, bytes.NewReader(shot.JPEG))
}
