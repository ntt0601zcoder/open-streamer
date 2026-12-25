package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/asset"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/config"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/webhook"
)

// The codes of the error document.
const (
	codeBadRequest    = "bad_request"
	codeUnauthorized  = "unauthorized"
	codeForbidden     = "forbidden"
	codeNotFound      = "not_found"
	codeConflict      = "conflict"
	codeChanged       = "config_changed"
	codeUnreadable    = "config_unreadable"
	codePrecondition  = "precondition_failed"
	codeTooLarge      = "too_large"
	codeMediaType     = "unsupported_media_type"
	codeInvalidConf   = "invalid_config"
	codeInvalidSpec   = "invalid_spec"
	codePrecondReq    = "precondition_required"
	codeTooMany       = "too_many_attempts"
	codeWriteFailed   = "config_write_failed"
	codeInternal      = "internal"
	codeUnavailable   = "unavailable"
	codeInvalidAsset  = "invalid_asset"
	codeAssetsFull    = "assets_full"
	codeAssetsOff     = "assets_off"
	codeAssetInUse    = "asset_in_use"
	codePolicyInUse   = "policy_in_use"
	codeAssetWrite    = "asset_write_failed"
	codeProbeFailed   = "probe_failed"
	codeSkipped       = "config_invalid_entries"
	codeVODInUse      = "vod_file_in_use"
	codeInvalidVOD    = "invalid_vod_file"
	codeVODFull       = "vod_full"
	codeVODWrite      = "vod_write_failed"
	codeRuntimeStream = "runtime_stream"
	codeNotRunning    = "not_running"

	msgInternal = "internal error"

	// msgRuntimeStream is the answer to a DELETE of a runtime stream
	// (R-TP16).
	msgRuntimeStream = "a runtime stream is not in the config; kick its publisher (DELETE /api/v1/sessions/{id})"
)

// ErrRuntimeStream is DeleteStream's error for the name of a runtime
// stream, which has no document in the config; it is answered 409
// runtime_stream.
var ErrRuntimeStream = errors.New("api: runtime stream")

// errorBody is the error document: {"error":{"code","message","errors"}}.
type errorBody struct {
	Error errorDoc `json:"error"`
}

type errorDoc struct {
	Code    string   `json:"code"`
	Message string   `json:"message"`
	Errors  []string `json:"errors,omitempty"`
}

// writeJSON writes v as the JSON body of a response with the status code.
func writeJSON(w http.ResponseWriter, code int, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		// Only documents of strings, numbers, booleans and times are
		// written, which always encode.
		code, b = http.StatusInternalServerError, []byte(`{"error":{"code":"internal","message":"internal error"}}`)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_, _ = w.Write(append(b, '\n'))
}

// writeError writes the error document; every text is scrubbed.
func writeError(w http.ResponseWriter, status int, code, message string, list []string) {
	for i, s := range list {
		list[i] = logging.Scrub(s)
	}
	writeJSON(w, status, errorBody{Error: errorDoc{Code: code, Message: logging.Scrub(message), Errors: list}})
}

// fail answers with the row of the error table err belongs to.
func (a *API) fail(w http.ResponseWriter, r *http.Request, err error) {
	var (
		syntax *config.SyntaxError
		list   config.Errors
		inUse  *AssetInUseError
		polUse *PolicyInUseError
		tooBig *http.MaxBytesError
	)
	switch {
	case errors.Is(err, ErrRuntimeStream):
		writeError(w, http.StatusConflict, codeRuntimeStream, msgRuntimeStream, nil)
	case errors.Is(err, ErrNotFound), errors.Is(err, config.ErrNoStream), errors.Is(err, webhook.ErrNoTarget):
		writeError(w, http.StatusNotFound, codeNotFound, "not found", nil)
	case errors.Is(err, config.ErrNoPolicy):
		writeError(w, http.StatusNotFound, codeNotFound, msgNoPolicy, nil)
	case errors.As(err, &polUse):
		writeError(w, http.StatusConflict, codePolicyInUse, "the policy is in use", capped(polUse.names()))
	case errors.Is(err, ErrWebhookBusy):
		// Transient: the target's queue frees as its deliveries end.
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the target's queue is full; try again", nil)
	case errors.Is(err, asset.ErrNotFound), errors.Is(err, asset.ErrName):
		writeError(w, http.StatusNotFound, codeNotFound, "no such asset", nil)
	case errors.Is(err, asset.ErrContent):
		// Reason is the check's own text, which names no path.
		reason := asset.Reason(err)
		if reason == "" {
			reason = "the content is not what the name says"
		}
		writeError(w, http.StatusUnprocessableEntity, codeInvalidAsset, reason, nil)
	case errors.Is(err, asset.ErrTooLarge), errors.As(err, &tooBig):
		writeError(w, http.StatusRequestEntityTooLarge, codeTooLarge,
			fmt.Sprintf("an image is at most %d bytes, a font at most %d", asset.MaxBytes(asset.Image), asset.MaxBytes(asset.Font)), nil)
	case errors.Is(err, asset.ErrBody):
		// A timeout, a cut connection or a body shorter than its
		// Content-Length: the client's side, and nothing was stored.
		writeError(w, http.StatusBadRequest, codeBadRequest, "the body could not be read", nil)
	case errors.Is(err, asset.ErrFull):
		writeError(w, http.StatusInsufficientStorage, codeAssetsFull,
			fmt.Sprintf("the assets directory is full: at most %d files and %d bytes", asset.MaxFiles, asset.MaxTotalBytes), nil)
	case errors.Is(err, asset.ErrOff):
		writeError(w, http.StatusConflict, codeAssetsOff, "server.assets_dir is not set", nil)
	case errors.As(err, &inUse):
		writeError(w, http.StatusConflict, codeAssetInUse, inUse.message(), capped(inUse.names()))
	case errors.Is(err, asset.ErrPrecondition):
		writeError(w, http.StatusPreconditionFailed, codePrecondition, "the If-Match or If-None-Match condition does not hold", nil)
	case errors.Is(err, asset.ErrWrite):
		// Its cause is the operator's, in the log, with the directory named
		// by its config key (no log line holds a host path); the client
		// gets a fixed message. A failure after the rename leaves the new
		// bytes in place.
		a.log.Error("api: the asset was not written", append(assetAttr(r), "error", logging.HidePaths(err, "server.assets_dir"))...)
		writeError(w, http.StatusInternalServerError, codeAssetWrite, "the asset could not be written; the cause is in the server's log", nil)
	case errors.Is(err, asset.ErrProbe):
		// The probe could not judge the font (it says nothing about it).
		// Only logged, with the binary named by its config key: the
		// server's prober names no path, and a path an exec error carries
		// is hidden here too.
		a.log.Error("api: the font probe did not run", "error", logging.HidePaths(err, transcode.BinaryKey))
		writeError(w, http.StatusServiceUnavailable, codeProbeFailed, "the font could not be checked; try again", nil)
	case errors.Is(err, ErrSkippedEntries):
		writeError(w, http.StatusConflict, codeSkipped,
			"the config holds entries that were skipped at start; fix or remove them first", nil)
	case errors.Is(err, ErrPrecondition):
		writeError(w, http.StatusPreconditionFailed, codePrecondition, "the If-Match header does not match", nil)
	case errors.Is(err, ErrPreconditionRequired):
		writeError(w, http.StatusPreconditionRequired, codePrecondReq, "the If-Match header is required", nil)
	case errors.Is(err, config.ErrStale):
		writeError(w, http.StatusConflict, codeChanged, "the config file changed on disk; reload first", nil)
	case errors.Is(err, config.ErrUnreadable):
		// A reload of a file that cannot be read, or whose mode is not
		// private: nothing changed, and the operator must be told why. Not
		// logged here: the reload logged it.
		// The server names the file by its role; a path an os error
		// carries is hidden here too: no response holds a host path.
		writeError(w, http.StatusConflict, codeUnreadable, "the config file cannot be read: "+logging.HidePaths(err, "the config file"), nil)
	case errors.Is(err, config.ErrWrite):
		// The edit was judged and then could not be written (a read-only
		// directory, a full disk): nothing was applied, and the operator
		// can act on the reason. A failure after the rename leaves the new
		// text on disk, and then the next write says config_changed. Every
		// path the reason's os errors carry (the file, its temp file, its
		// directory) reads "the config file", in the log and the answer.
		reason := logging.HidePaths(err, "the config file")
		a.log.Error("api: the config file was not written", "error", reason)
		writeError(w, http.StatusInternalServerError, codeWriteFailed, "the config file could not be written: "+reason, nil)
	case errors.As(err, &syntax):
		// Its Error hides the values the YAML library quoted.
		writeError(w, http.StatusBadRequest, codeBadRequest, syntax.Error(), nil)
	case errors.As(err, &list):
		texts := make([]string, len(list))
		for i, e := range list {
			texts[i] = e.Error()
		}
		writeError(w, http.StatusUnprocessableEntity, codeInvalidConf, "the config is invalid", texts)
	case errors.Is(err, stream.ErrInvalid):
		// It takes precedence: every joined error is listed, the
		// conflicts included.
		writeError(w, http.StatusUnprocessableEntity, codeInvalidSpec, "the stream cannot run", capped(texts(split(err))))
	case errors.Is(err, stream.ErrConflict):
		writeError(w, http.StatusConflict, codeConflict, "the stream conflicts with another", capped(texts(split(err))))
	case errors.Is(err, stream.ErrClosed):
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the server is stopping", nil)
	case r.Context().Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		// The client went away while the edit waited; nothing failed.
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the request was cancelled", nil)
	default:
		// A path an os error carries reads "a file" (the server names its
		// config file "the config file" itself): no log line holds a host
		// path.
		a.log.Error("api: internal error", "error", logging.HidePaths(err, "a file"))
		writeError(w, http.StatusInternalServerError, codeInternal, msgInternal, nil)
	}
}

func texts(errs []error) []string {
	out := make([]string, len(errs))
	for i, e := range errs {
		out[i] = e.Error()
	}
	return out
}

// capped returns the first config.MaxErrors of list, followed by "and N
// more" when there are more: an edit refused for every stream of a large
// set answers with a bounded document.
func capped(list []string) []string {
	if len(list) <= config.MaxErrors {
		return list
	}
	return append(list[:config.MaxErrors:config.MaxErrors], fmt.Sprintf("and %d more", len(list)-config.MaxErrors))
}

// isKind reports whether err is an edit error of the stream manager.
func isKind(err error) bool {
	return errors.Is(err, stream.ErrInvalid) || errors.Is(err, stream.ErrConflict)
}

// bare reports whether err is one of the two sentinels itself.
func bare(err error) bool {
	return err == stream.ErrInvalid || err == stream.ErrConflict //nolint:errorlint // identity is the point
}

// split returns the single reasons of a refused edit, which the manager
// joins into one error. A reason is an error that wraps a sentinel directly
// (the manager's own type unwraps to its kind and its cause); everything
// above the reasons, a join or a wrap with a prefix, is taken apart.
func split(err error) []error {
	switch e := err.(type) { //nolint:errorlint // the tree is walked by hand
	case interface{ Unwrap() []error }:
		parts := e.Unwrap()
		for _, p := range parts {
			if p == nil || bare(p) || !isKind(p) {
				return []error{err}
			}
		}
		if len(parts) == 0 {
			return []error{err}
		}
		var out []error
		for _, p := range parts {
			out = append(out, split(p)...)
		}
		return out
	case interface{ Unwrap() error }:
		if in := e.Unwrap(); in != nil && !bare(in) && isKind(in) {
			return split(in)
		}
	}
	return []error{err}
}

// vodDetail returns what follows sentinel's text in err's, the fixed
// detail internal/vod adds ("<sentinel>: <detail>"), or "".
func vodDetail(err, sentinel error) string {
	_, detail, ok := strings.Cut(err.Error(), sentinel.Error()+": ")
	if !ok {
		return ""
	}
	return detail
}

// assetAttr names the asset of the route in a log line, when its name is
// one an asset can have (asset.KindOf): never a path.
func assetAttr(r *http.Request) []any {
	if n := r.PathValue("name"); n != "" {
		if _, ok := asset.KindOf(n); ok {
			return []any{"asset", n}
		}
	}
	return nil
}

// vodCause is a VOD failure's log attributes: the mount by its name (the
// route's, when it is a valid mount name, as the config names it) and the cause without its host paths
// (vod.Cause strips the os errors' wrappers; HidePaths is a second guard).
func vodCause(r *http.Request, err error) []any {
	attrs := []any{"error", logging.HidePaths(vod.Cause(err), "a file")}
	if m := r.PathValue("mount"); m != "" && vod.ValidName(m) == nil {
		attrs = append([]any{"mount", m}, attrs...)
	}
	return attrs
}

// vodFail answers with the row of R-V12's error table err belongs to;
// missing is the text of a path that names nothing. No text of an error of
// the file system is shown: those are logged through vod.Cause, which
// strips the host paths.
func (a *API) vodFail(w http.ResponseWriter, r *http.Request, err error, missing string) {
	var (
		noMount  *vod.NoMountError
		bad      *vod.PathError
		conflict *vod.ConflictError
		inUse    *VODInUseError
		tooBig   *http.MaxBytesError
	)
	switch {
	case errors.As(err, &noMount):
		writeError(w, http.StatusNotFound, codeNotFound, "no such VOD mount", nil)
	case errors.As(err, &bad):
		writeError(w, http.StatusNotFound, codeNotFound, "no VOD file can have this path: "+bad.Reason, nil)
	case errors.Is(err, vod.ErrIO):
		a.log.Error("api: the VOD file system failed", vodCause(r, err)...)
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the file system failed; the cause is in the server's log", nil)
	case errors.Is(err, vod.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the directory of the VOD mount cannot be opened", nil)
	case errors.As(err, &conflict):
		writeError(w, http.StatusConflict, codeConflict, conflict.Reason, nil)
	case errors.As(err, &inUse):
		writeError(w, http.StatusConflict, codeVODInUse,
			fmt.Sprintf("the VOD file is in use by %d streams; take it out of them first", len(inUse.Streams)),
			capped(slices.Clone(inUse.Streams)))
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, vod.ErrNotRegular):
		writeError(w, http.StatusNotFound, codeNotFound, missing, nil)
	case errors.Is(err, fs.ErrPermission):
		// The server's own access, not the user's role: 403 is the role's.
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the server has no permission for this VOD path", nil)
	case errors.Is(err, vod.ErrPrecondition):
		writeError(w, http.StatusPreconditionFailed, codePrecondition, "the If-Match or If-None-Match condition does not hold", nil)
	case errors.Is(err, vod.ErrTooLarge), errors.As(err, &tooBig):
		vodTooLarge(w, a.vodLimit)
	case errors.Is(err, vod.ErrContent):
		reason := vodDetail(err, vod.ErrContent)
		if reason == "" {
			reason = "the bytes are not of the file's type"
		}
		writeError(w, http.StatusUnprocessableEntity, codeInvalidVOD, reason, nil)
	case errors.Is(err, vod.ErrBody):
		// A timeout, a cut connection or a body shorter than its
		// Content-Length: the client's side, and nothing was stored.
		writeError(w, http.StatusBadRequest, codeBadRequest, "the body could not be read", nil)
	case errors.Is(err, vod.ErrFull):
		a.log.Error("api: the VOD file was not written", vodCause(r, err)...)
		writeError(w, http.StatusInsufficientStorage, codeVODFull, "the file system of the VOD mount is full", nil)
	case errors.Is(err, vod.ErrWrite):
		a.log.Error("api: the VOD file was not written", vodCause(r, err)...)
		writeError(w, http.StatusInternalServerError, codeVODWrite, "the VOD file could not be written; the cause is in the server's log", nil)
	case errors.Is(err, ErrSkippedEntries), errors.Is(err, ErrNotFound), errors.Is(err, stream.ErrClosed),
		r.Context().Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)):
		a.fail(w, r, err)
	default:
		a.log.Error("api: internal error", vodCause(r, err)...)
		writeError(w, http.StatusInternalServerError, codeInternal, msgInternal, nil)
	}
}
