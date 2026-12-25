package api

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/sessions"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
)

// Sessions is the sessions service behind the API; *sessions.Service is one.
type Sessions interface {
	List(f sessions.Filter) (recs []sessions.Record, total int)
	Get(id string) (sessions.Record, bool)
	Kick(id string) bool
	Mint(action token.Action, stream string, ttl time.Duration, id string) (text string, expires time.Time, err error)
}

// The session paths, and the mint route's.
const (
	pathSessions = "/api/v1/sessions"
	pathSession  = "/api/v1/sessions/{id}"
	pathToken    = pathStream + "/token"
)

// The bounds of the sessions list and of the mint route (R-SE13).
const (
	defaultSessionLimit = 1000
	maxSessionLimit     = 10000
	maxTokenBody        = 4 << 10
	maxTokenTTLSec      = 86400
	// maxMintUsers is how many user names openstreamer_tokens_minted_total
	// holds; the mints of the rest count under user="other".
	maxMintUsers = 256
	otherUser    = "other"
)

// codeNoSecret answers a mint while no token secret is configured.
const codeNoSecret = "no_token_secret"

// sessionList is the document of GET /api/v1/sessions.
type sessionList struct {
	Sessions []sessions.Record `json:"sessions"` // [] when none
	Total    int               `json:"total"`    // every match, beyond the limit too
}

// tokenRequest is the mint route's body; it is optional, and an empty body
// is the defaults.
type tokenRequest struct {
	TTLSec int64  `json:"ttl_sec"` // 0 or absent: the service's default; below 0 or over 86400 is 400 here, the configured maximum is the service's
	ID     string `json:"id"`
	Action string `json:"action"` // "play" (the default, also for "") or "publish"; anything else is 400 here
}

// mintAction is the token action a body asks for; false for a value that
// is neither.
func (r tokenRequest) mintAction() (token.Action, bool) {
	switch token.Action(r.Action) {
	case "", token.Play:
		return token.Play, true
	case token.Publish:
		return token.Publish, true
	default:
		return "", false
	}
}

// tokenResponse is the mint route's answer: the only response that ever
// holds a play or a publish token.
type tokenResponse struct {
	Token     string    `json:"token"`
	ExpiresAt time.Time `json:"expires_at"`
}

// validSessionID reports whether id can be a session's: 32 lower-case hex
// digits.
func validSessionID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// sessionFilter reads the list's query: stream, output, direction and
// limit, each at most once; any other key is an error. On false it has
// answered.
func sessionFilter(w http.ResponseWriter, r *http.Request) (sessions.Filter, bool) {
	bad := func(msg string) (sessions.Filter, bool) {
		writeError(w, http.StatusBadRequest, codeBadRequest, msg, nil)
		return sessions.Filter{}, false
	}
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return bad("the query cannot be parsed")
	}
	f := sessions.Filter{Limit: defaultSessionLimit}
	for key, vals := range q {
		if len(vals) != 1 {
			return bad("each query key may appear once")
		}
		v := vals[0]
		switch key {
		case "stream":
			if !spec.ValidName(v) {
				return bad("stream is not a stream name")
			}
			f.Stream = v
		case "output":
			if !slices.Contains(sessions.Outputs, sessions.Output(v)) {
				return bad("output is one of hls, dash, httpts, rtmp, rtsp, srt")
			}
			f.Output = sessions.Output(v)
		case "direction":
			if v != sessions.DirPlay && v != sessions.DirPublish {
				return bad("direction is play or publish")
			}
			f.Direction = v
		case "limit":
			n, err := strconv.Atoi(v)
			if err != nil || n < 1 || n > maxSessionLimit {
				return bad("limit is 1 to 10000")
			}
			f.Limit = n
		default:
			return bad("the query takes only stream, output, direction and limit")
		}
	}
	return f, true
}

func (a *API) listSessions(w http.ResponseWriter, r *http.Request) {
	f, ok := sessionFilter(w, r)
	if !ok {
		return
	}
	var out sessionList
	if a.opt.Sessions != nil {
		out.Sessions, out.Total = a.opt.Sessions.List(f)
	}
	if out.Sessions == nil {
		out.Sessions = []sessions.Record{}
	}
	writeJSON(w, http.StatusOK, out)
}

// sessionID returns the path's session ID; an ID no session can have, or
// no service, is answered 404, and the service is not asked.
func (a *API) sessionID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if a.opt.Sessions == nil || !validSessionID(id) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such session", nil)
		return "", false
	}
	return id, true
}

func (a *API) getSession(w http.ResponseWriter, r *http.Request) {
	id, ok := a.sessionID(w, r)
	if !ok {
		return
	}
	rec, ok := a.opt.Sessions.Get(id)
	if !ok {
		writeError(w, http.StatusNotFound, codeNotFound, "no such session", nil)
		return
	}
	writeJSON(w, http.StatusOK, rec)
}

func (a *API) kickSession(w http.ResponseWriter, r *http.Request) {
	id, ok := a.sessionID(w, r)
	if !ok {
		return
	}
	if !a.opt.Sessions.Kick(id) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such session", nil)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// msgTokenBody is the answer to a mint body that cannot be read. It is
// fixed: a decoder's error can quote a part of the body.
const msgTokenBody = "the body is empty or one JSON object of at most 4096 bytes with ttl_sec, id and action only"

// tokenBody reads the mint route's optional body. On false it has
// answered.
func tokenBody(w http.ResponseWriter, r *http.Request) (tokenRequest, bool) {
	var req tokenRequest
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxTokenBody))
	if err != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, msgTokenBody, nil)
		return req, false
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return req, true
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, codeBadRequest, msgTokenBody, nil)
		return req, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		writeError(w, http.StatusBadRequest, codeBadRequest, msgTokenBody, nil)
		return req, false
	}
	// Refused here, before it becomes a duration: no multiplication can
	// overflow into the range.
	if req.TTLSec < 0 || req.TTLSec > maxTokenTTLSec {
		writeError(w, http.StatusBadRequest, codeBadRequest, "ttl_sec is 0 to 86400", nil)
		return req, false
	}
	if _, ok := req.mintAction(); !ok {
		writeError(w, http.StatusBadRequest, codeBadRequest, "action is play or publish", nil)
		return req, false
	}
	// The minted token holds the ID in clear, and its sessions show it: a
	// sign-in token, whole or a large part of one, never goes there.
	if redact.SignInTokens(req.ID) != req.ID {
		writeError(w, http.StatusBadRequest, codeBadRequest, "id holds a sign-in token, which is a credential: send another", nil)
		return req, false
	}
	return req, true
}

// mintToken mints a play or a publish token (R-SE13, R-TP16): the name's
// form, the user's allowlist, the body, the action's role (a publish token
// is an editor's only), the name for that action (Backend.MayMintName),
// then the service. Nothing of the token is logged; this answer is the
// only place it is written.
func (a *API) mintToken(w http.ResponseWriter, r *http.Request) {
	name, ok := streamName(w, r)
	if !ok {
		return
	}
	s := sessionOf(r)
	if s == nil || s.users == nil || !s.users.MayMint(s.user, name) {
		writeError(w, http.StatusForbidden, codeForbidden, "the user may not mint a token for this stream", nil)
		return
	}
	req, ok := tokenBody(w, r)
	if !ok {
		return
	}
	action, _ := req.mintAction() // tokenBody refused any other
	// A publish token injects content, creates runtime streams and fills
	// DVR disks: the token role mints play tokens only (R-SE21, R-TP16),
	// whatever the name and its allowlist.
	if action == token.Publish && !s.role.Allows(auth.Editor) {
		writeError(w, http.StatusForbidden, codeForbidden, forbidden(Route{}, auth.Token), nil)
		return
	}
	if !a.opt.Backend.MayMintName(action, name) {
		writeError(w, http.StatusNotFound, codeNotFound, "no such stream", nil)
		return
	}
	if a.opt.Sessions == nil {
		noSecret(w)
		return
	}
	text, expires, err := a.opt.Sessions.Mint(action, name, time.Duration(req.TTLSec)*time.Second, req.ID)
	switch {
	case err == nil:
	case errors.Is(err, sessions.ErrNoSecret):
		noSecret(w)
		return
	case errors.Is(err, sessions.ErrTTL):
		writeError(w, http.StatusBadRequest, codeBadRequest, "ttl_sec is over sessions.max_token_ttl_sec", nil)
		return
	default:
		// token.Sign refused a claim. Sign fails only for a bad claim or a
		// bad secret, and neither can be here but the id: the stream is a
		// stream name (spec.ValidName, checked above), the action is play
		// or publish (tokenBody), and the secret in force passed config's
		// check (16 to 256 bytes, the same bounds as token's), so it is the
		// id. sessions' TestMintSignFailsOnlyForID and config's
		// TestTokenSecretBoundsMatchToken pin both. Its text is not
		// written, so the answer never holds it.
		writeError(w, http.StatusBadRequest, codeBadRequest, "id is 1 to 64 of A-Z a-z 0-9 _ -", nil)
		return
	}
	a.countMint(s.user)
	writeJSON(w, http.StatusOK, tokenResponse{Token: text, ExpiresAt: expires})
}

func noSecret(w http.ResponseWriter) {
	writeError(w, http.StatusConflict, codeNoSecret, "sessions.token_secret is not set", nil)
}

// countMint adds one to user's mints; past maxMintUsers names, the rest
// count under "other".
func (a *API) countMint(user string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if _, ok := a.minted[user]; !ok && len(a.minted) >= maxMintUsers {
		user = otherUser
	}
	a.minted[user]++
}
