package api

import (
	"net/http"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
)

// The routes of the API's sign-ins: a POST of the first opens one, a POST
// of the second ends one. (/api/v1/sessions is another thing: the play and
// publish sessions.)
const (
	pathLogin  = "/api/v1/login"
	pathLogout = "/api/v1/logout"
)

// bearerChallenge is the challenge of a 401 that answers a Bearer
// credential (RFC 6750). It is never the Basic one: a browser answers
// that with its own login dialog, over the page that sent the token.
const bearerChallenge = `Bearer realm="openstreamer", error="invalid_token"`

// msgSignInToken is the one text of every refusal of a sign-in token:
// malformed, never issued, signed out, past a limit or of a user that
// changed. It does not say which.
const msgSignInToken = "the sign-in token is not valid: sign in again"

// SignedIn is the answer of POST /api/v1/login: besides the mint route's,
// the only document that holds a token, and the only one that holds a
// sign-in token.
type SignedIn struct {
	// Token is the sign-in token, which a client sends as
	// "Authorization: Bearer <token>" in place of the name and password.
	Token string `json:"token"`
	// ExpiresAt is when the sign-in ends at the latest, to the second.
	ExpiresAt time.Time `json:"expires_at"`
	// IdleSec is how many seconds without a request end it before that.
	IdleSec int `json:"idle_sec"`
	// Me is what GET /api/v1/me answers the user.
	Me Me `json:"me"`
}

// bearerText returns the credentials of a request that presents the
// Bearer scheme, in any case: what follows the scheme and one space in its
// first Authorization header, as it is, "" when nothing does. A sign-in
// token is read here and nowhere else: never from a query, a cookie, a
// body or another header.
func bearerText(r *http.Request) (string, bool) {
	scheme, text, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return text, true
}

// signedIn is steps 4 and 5 for a request that presents a Bearer
// credential: a live sign-in's token lets it in as the user that signed
// in, with the role and the limits of that user in the set in force. On
// false it has answered.
//
// A token that is not valid is a 401 with the Bearer challenge and the
// one text, counted in openstreamer_api_sign_in_refused_total. It is not a
// failed login: nothing is charged to the limiter and nothing is logged.
// A guess of 256 bits needs no limit, a refusal costs one HMAC, and a
// limit by address would lock out the honest browser whose sign-in ended,
// with everyone behind its address, at its next few polls.
//
// The one exception is a sign-out: a well-formed token that is no live
// sign-in's has nothing left to end, and is answered 204 as the first
// sign-out was, so that a sign-out is safe to repeat. That answer is the
// same for a token that was never issued, and tells nothing.
func (a *API) signedIn(w http.ResponseWriter, rt Route, text string, info *session) bool {
	in, ok := a.signIns.Lookup(text)
	switch {
	case ok:
		info.user, info.role, info.users, info.signIn = in.User, in.Role, in.Users, &in
		return true
	case a.opt.Users() == nil:
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "no users are loaded", nil)
	case rt.Path == pathLogout && auth.SignInToken(text):
		w.WriteHeader(http.StatusNoContent)
	default:
		a.signInRefused.Add(1)
		w.Header().Set("WWW-Authenticate", bearerChallenge)
		writeError(w, http.StatusUnauthorized, codeUnauthorized, msgSignInToken, nil)
	}
	return false
}

// signIn is POST /api/v1/login: the name and password the wrapper just
// verified open a sign-in, and the answer holds its token, when it ends
// and the user's own document. A sign-in token opens no other sign-in:
// only the password does.
//
// Nothing of the token is logged, and this answer is the only place it is
// written; the wrapper sent it Cache-Control: no-store.
func (a *API) signIn(w http.ResponseWriter, r *http.Request) {
	info := sessionOf(r)
	if info.signIn != nil {
		writeError(w, http.StatusForbidden, codeForbidden,
			"a sign-in token opens no sign-in: send the name and the password", nil)
		return
	}
	me, ok := a.meOf(info)
	if !ok {
		// The set is immutable and just verified the name: never here.
		writeError(w, http.StatusInternalServerError, codeInternal, msgInternal, nil)
		return
	}
	token, in, err := a.signIns.Open(info.users, info.user)
	if err != nil {
		// The users were replaced while the password was verified: the
		// set in force has to verify it again.
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the users changed: sign in again", nil)
		return
	}
	writeJSON(w, http.StatusOK, SignedIn{
		Token:     token,
		ExpiresAt: in.Expires.UTC().Truncate(time.Second),
		IdleSec:   int(auth.SignInIdle / time.Second),
		Me:        me,
	})
}

// signOut is POST /api/v1/logout: it ends the sign-in whose token let
// the request in, and no other. A request let in by a name and a password
// has none to end, and ends nothing.
func (a *API) signOut(w http.ResponseWriter, r *http.Request) {
	if info := sessionOf(r); info.signIn != nil {
		a.signIns.End(*info.signIn)
	}
	w.WriteHeader(http.StatusNoContent)
}
