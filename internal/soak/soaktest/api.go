// Package soaktest holds the fakes and the fixtures that the tests of
// internal/soak and of the packages below it share: a fake of the server's
// API that refuses what the server refuses, a recorder, and response
// bodies. It imports none of those packages, since their own tests import
// it.
package soaktest

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"maps"
	"mime"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
)

// Login is a user of the fake API. Its fields are soak.User's, so
// soak.User(soaktest.Editor) is that user.
type Login struct{ Name, Password string }

// The users of every fake API, one of each role.
var (
	Editor = Login{"soak-editor", "fixture-editor-password"}
	Viewer = Login{"soak-viewer", "fixture-viewer-password"}
	Minter = Login{"soak-minter", "fixture-minter-password"} // the token role
)

// roleOf is the role that l logs in with; false for a wrong name or
// password.
func roleOf(l Login) (auth.Role, bool) {
	switch l {
	case Editor:
		return auth.Editor, true
	case Viewer:
		return auth.Viewer, true
	case Minter:
		return auth.Token, true
	default:
		return "", false
	}
}

// putConfig is the pattern of the one route whose If-Match the fake judges.
// postLogin and postLogout are the two routes that the fake serves itself
// when a test gives them no handler.
const (
	putConfig  = "PUT /api/v1/config"
	postLogin  = "POST /api/v1/login"
	postLogout = "POST /api/v1/logout"
)

// SignInIdleSec is the idle_sec of the fake's answer to a sign-in, the
// server's own.
const SignInIdleSec = int(auth.SignInIdle / time.Second)

// API is a fake of the server's API on 127.0.0.1. Before any handler it
// refuses what internal/api refuses, in its order and with its error
// document: a write without X-Requested-By (400), missing or wrong
// credentials (401), a query with the key secrets (400), a role below the
// route's (403), a body of another media type than the route's (415), and
// for PUT /api/v1/config no If-Match (428) or one that is not SetETag's
// (412). What a request asks for beyond that is its handler's to judge. It
// never limits logins, so it answers no 429 of its own.
//
// It has the server's sign-ins too. A request that sends "Authorization:
// Bearer" is judged by its token and never by a name and a password: the
// token of a live sign-in lets it in as the user that signed in, and any
// other token is the server's 401 with the Bearer challenge, or its 204 on
// the sign-out route when the token is well formed. POST /api/v1/login and
// POST /api/v1/logout do what the server's do unless the test gives them a
// handler. The fake ends no sign-in by itself: a test ends one with SignOut
// or EndSignIns, as a limit, a changed user or a restart would.
type API struct {
	*httptest.Server
	mux *http.ServeMux

	mu           sync.Mutex
	etag         string // "" until SetETag
	requests     []Request
	open, opened int
	signIns      map[string]Login // by token
}

// Request is one request that an API got, a refused one included.
type Request struct {
	Method, Path string
	Query        url.Values
	Header       http.Header
	User         string // the name in its credentials, right or wrong; "" without any, and for a token that is no live sign-in's
	Bearer       bool   // it sent a sign-in token, live or not, and no name and password
	Status       int    // of the answer; 0 while there is none, and for a handler that aborted before it
	// Start is when the request came. End is when its answer was complete:
	// never after the client had the whole of it, so that a request the
	// client sends next starts at or after it. It is zero while the request
	// is in flight.
	Start, End time.Time
}

// NewAPI starts a fake API that ends with the test. The keys of handlers
// are "METHOD path", the patterns of api.Routes(): one that ends in /
// serves its subtree, as "GET /debug/pprof/" does, and a handler reads its
// path values as the server's do. A key that is no route fails the test at
// once, and a route with no handler answers 501, but the two sign-in
// routes, which the fake then serves as the server does.
//
// The end of the test cuts the requests still in flight and cancels their
// contexts, whether their bodies were read or not, then waits for their
// handlers: one that hangs must wait on its request's context.
func NewAPI(t testing.TB, handlers map[string]http.HandlerFunc) *API {
	t.Helper()
	a := &API{mux: http.NewServeMux(), signIns: map[string]Login{}}
	media := mediaTypes()
	unknown := maps.Clone(handlers)
	for _, rt := range api.Routes() {
		pattern := rt.Method + " " + rt.Path
		delete(unknown, pattern)
		h := handlers[pattern]
		switch {
		case h != nil:
		case pattern == postLogin:
			h = a.signIn
		case pattern == postLogout:
			h = a.signOut
		default:
			h = notImplemented
		}
		a.mux.HandleFunc(pattern, a.rules(rt, media[pattern], h))
	}
	if len(unknown) > 0 {
		t.Fatalf("soaktest: not in api.Routes(): %q", slices.Sorted(maps.Keys(unknown)))
	}
	a.Server = httptest.NewUnstartedServer(http.HandlerFunc(a.serve))
	a.Config.ConnState = a.connState
	// net/http cancels the context of a request whose connection is cut only
	// once its body was read; the base context ends the others.
	ctx, cancel := context.WithCancel(context.Background())
	a.Config.BaseContext = func(net.Listener) context.Context { return ctx }
	a.Start()
	t.Cleanup(func() {
		// The listener goes first: http.Client sends a GET again when its
		// kept connection breaks, and a new connection would get an answer.
		// The cut comes before the cancel, so that no client takes what a
		// cancelled handler leaves for a whole answer.
		_ = a.Listener.Close()
		a.CloseClientConnections()
		cancel()
		a.Close() // waits for the handlers
	})
	return a
}

// Requests returns every request so far, in the order they came.
func (a *API) Requests() []Request {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.requests)
}

// OpenConns is how many client connections are open now. The server sees a
// closed one a moment after the client closed it.
func (a *API) OpenConns() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.open
}

// Opened is how many client connections were opened so far.
func (a *API) Opened() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.opened
}

// SignIn opens a sign-in of l and returns its token, which has the form of
// the server's: what POST /api/v1/login does for a request with l's name
// and password.
func (a *API) SignIn(l Login) string {
	raw := make([]byte, 32)
	_, _ = rand.Read(raw) // it never fails
	token := redact.SignInPrefix + base64.RawURLEncoding.EncodeToString(raw)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.signIns[token] = l
	return token
}

// SignOut ends the sign-in of token, as its sign-out, a limit or a changed
// user does on the server. A token that is no live sign-in's ends nothing.
func (a *API) SignOut(token string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.signIns, token)
}

// EndSignIns ends every sign-in of the user named name, as a changed
// password does, or of every user for "", as a restart of the server does.
func (a *API) EndSignIns(name string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for token, l := range a.signIns {
		if name == "" || l.Name == name {
			delete(a.signIns, token)
		}
	}
}

// SignIns is how many sign-ins are live: the server's
// openstreamer_api_sign_ins.
func (a *API) SignIns() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return len(a.signIns)
}

// signedIn returns the user of the live sign-in of token.
func (a *API) signedIn(token string) (Login, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	l, ok := a.signIns[token]
	return l, ok
}

// bearerText is the server's: the credentials of a request that presents
// the Bearer scheme, in any case.
func bearerText(r *http.Request) (string, bool) {
	scheme, text, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return text, true
}

// signIn is the fake's POST /api/v1/login: the server's answer, with a
// token that the fake then lets in. A request that a sign-in token let in
// opens none.
func (a *API) signIn(w http.ResponseWriter, r *http.Request) {
	if _, bearer := bearerText(r); bearer {
		refuse(w, http.StatusForbidden, "forbidden", "a sign-in token opens no sign-in: send the name and the password")
		return
	}
	name, password, _ := r.BasicAuth()
	l := Login{name, password}
	role, _ := roleOf(l) // the rules let it in
	now := time.Now().UTC()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(api.SignedIn{
		Token:     a.SignIn(l),
		ExpiresAt: now.Add(auth.SignInLife).Truncate(time.Second),
		IdleSec:   SignInIdleSec,
		Me:        api.Me{Name: l.Name, Role: role},
	})
}

// signOut is the fake's POST /api/v1/logout: it ends the sign-in whose
// token let the request in, and answers 204 whatever let it in.
func (a *API) signOut(w http.ResponseWriter, r *http.Request) {
	if token, bearer := bearerText(r); bearer {
		a.SignOut(token)
	}
	w.WriteHeader(http.StatusNoContent)
}

// SetETag sets the config's ETag, quotes included: the If-Match that PUT
// /api/v1/config must send. Until the first call every PUT of the config
// is stale. A handler that changes the config calls it with the new one.
func (a *API) SetETag(etag string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.etag = etag
}

func (a *API) connState(_ net.Conn, s http.ConnState) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch s {
	case http.StateNew:
		a.open++
		a.opened++
	case http.StateClosed, http.StateHijacked:
		a.open--
	case http.StateActive, http.StateIdle:
	}
}

// serve records the request and dispatches it.
func (a *API) serve(w http.ResponseWriter, r *http.Request) {
	name, _, _ := r.BasicAuth()
	token, bearer := bearerText(r)
	a.mu.Lock()
	if bearer {
		name = a.signIns[token].Name
	}
	i := len(a.requests)
	a.requests = append(a.requests, Request{
		Method: r.Method, Path: r.URL.Path, Query: r.URL.Query(), Header: r.Header.Clone(), User: name, Bearer: bearer,
		Start: time.Now(),
	})
	a.mu.Unlock()
	rec := &response{ResponseWriter: w, left: -1, update: func(f func(*Request)) {
		a.mu.Lock()
		defer a.mu.Unlock()
		f(&a.requests[i])
	}}
	defer rec.end()
	a.mux.ServeHTTP(rec, r)
	rec.answered(http.StatusOK) // of a handler that wrote nothing
}

// response tells the request's record about its answer.
type response struct {
	http.ResponseWriter
	update func(func(*Request))
	status int
	left   int64 // of the declared Content-Length, the bytes not written yet; -1 when none is declared
}

func (w *response) answered(status int) {
	if w.status != 0 || status < http.StatusOK { // a 1xx is no answer yet
		return
	}
	w.status = status
	if n, err := strconv.ParseInt(w.Header().Get("Content-Length"), 10, 64); err == nil {
		w.left = n
	}
	w.update(func(r *Request) { r.Status = status })
}

// end sets the request's end, once.
func (w *response) end() {
	w.update(func(r *Request) {
		if r.End.IsZero() {
			r.End = time.Now()
		}
	})
}

// WriteHeader notes the status.
func (w *response) WriteHeader(status int) {
	w.answered(status)
	w.ResponseWriter.WriteHeader(status)
}

// Write passes b on. A client that was told the length has the whole answer
// with its last byte, before the handler returns, so that byte is the end;
// any other answer ends for the client after the handler.
func (w *response) Write(b []byte) (int, error) {
	w.answered(http.StatusOK)
	if w.left >= 0 {
		if w.left -= int64(len(b)); w.left <= 0 {
			w.left = -1
			w.end()
		}
	}
	return w.ResponseWriter.Write(b)
}

// Flush is for the handlers that stream.
func (w *response) Flush() {
	w.answered(http.StatusOK)
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap is for http.ResponseController.
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// rules is h behind what the server refuses on the route rt, whose body
// must be of the media type media, or of any for "".
func (a *API) rules(rt api.Route, media string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if rt.Role == "" {
			h(w, r)
			return
		}
		if rt.Method != http.MethodGet && r.Header.Get("X-Requested-By") == "" {
			refuse(w, http.StatusBadRequest, "bad_request", "the X-Requested-By header is required")
			return
		}
		name, password, _ := r.BasicAuth()
		l := Login{name, password}
		if token, bearer := bearerText(r); bearer {
			var live bool
			switch l, live = a.signedIn(token); {
			case live:
			case rt.Method+" "+rt.Path == postLogout && auth.SignInToken(token):
				w.WriteHeader(http.StatusNoContent) // nothing left to end: a sign-out is safe to repeat
				return
			default:
				w.Header().Set("WWW-Authenticate", `Bearer realm="openstreamer", error="invalid_token"`)
				refuse(w, http.StatusUnauthorized, "unauthorized", "the sign-in token is not valid: sign in again")
				return
			}
		}
		role, ok := roleOf(l)
		if !ok {
			w.Header().Set("WWW-Authenticate", `Basic realm="openstreamer"`)
			refuse(w, http.StatusUnauthorized, "unauthorized", "credentials are required")
			return
		}
		if asksSecrets(r) {
			refuse(w, http.StatusBadRequest, "bad_request", "secrets are write-only: no query shows them")
			return
		}
		if !role.Allows(rt.Role) && (!rt.Token || role != auth.Token) {
			refuse(w, http.StatusForbidden, "forbidden", "the user's role does not allow this")
			return
		}
		if media != "" {
			if got, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || got != media {
				refuse(w, http.StatusUnsupportedMediaType, "unsupported_media_type", "the body must be "+media)
				return
			}
		}
		if rt.Method+" "+rt.Path == putConfig {
			switch got := r.Header.Get("If-Match"); {
			case got == "":
				refuse(w, http.StatusPreconditionRequired, "precondition_required", "the If-Match header is required")
				return
			case !a.current(got):
				refuse(w, http.StatusPreconditionFailed, "precondition_failed", "the If-Match header does not match")
				return
			}
		}
		h(w, r)
	}
}

// asksSecrets reports whether the query has the key secrets, whatever its
// value. A pair may end in ; too, which url.ParseQuery would drop.
func asksSecrets(r *http.Request) bool {
	for pair := range strings.SplitSeq(strings.ReplaceAll(r.URL.RawQuery, ";", "&"), "&") {
		key, _, _ := strings.Cut(pair, "=")
		if key, err := url.QueryUnescape(key); err == nil && key == "secrets" {
			return true
		}
	}
	return false
}

func (a *API) current(etag string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return etag == a.etag
}

func notImplemented(w http.ResponseWriter, _ *http.Request) {
	refuse(w, http.StatusNotImplemented, "not_implemented", "the test gave this route no handler")
}

// refuse writes the server's error document.
func refuse(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"code": code, "message": message}})
}

// mediaTypes is the media type of each route that refuses any other, by
// pattern: the routes whose body the server's OpenAPI document requires. A
// body it calls optional, the mint route's, is judged by no media type.
func mediaTypes() map[string]string {
	var doc struct {
		Paths map[string]map[string]json.RawMessage `json:"paths"` // by path and lower-case method
	}
	if err := json.Unmarshal(api.OpenAPIDocument(), &doc); err != nil {
		panic("soaktest: the OpenAPI document: " + err.Error())
	}
	out := map[string]string{}
	for _, rt := range api.Routes() {
		// The document writes a wildcard for the rest of the path as any other.
		raw, ok := doc.Paths[strings.ReplaceAll(rt.Path, "...}", "}")][strings.ToLower(rt.Method)]
		if !ok {
			continue // pprof
		}
		var op struct {
			RequestBody struct {
				Required bool                       `json:"required"`
				Content  map[string]json.RawMessage `json:"content"`
			} `json:"requestBody"`
		}
		if err := json.Unmarshal(raw, &op); err != nil {
			panic("soaktest: the OpenAPI document: " + err.Error())
		}
		if op.RequestBody.Required {
			for media := range op.RequestBody.Content { // it has one
				out[rt.Method+" "+rt.Path] = media
			}
		}
	}
	return out
}
