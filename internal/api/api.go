package api

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/pprof"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// Backend is the server behind the API. Every write goes through its one
// apply path.
type Backend interface {
	// Get and List are the config's raw records: a runtime stream is in
	// neither (R-TP16).
	Get(name string) (spec.Stream, bool)
	List() []spec.Stream
	// Resolved is the document a configured or a runtime stream runs, its
	// template's units filled in (R-TP4); false for any other name.
	Resolved(name string) (spec.Stream, bool)
	// Runtime is every runtime stream: one an auto-publish made from a
	// template, which exists in memory only (R-TP10).
	Runtime() []stream.RuntimeInfo
	// MayMintName reports whether a token of action may be minted for the
	// stream name (R-TP16). play: the config has the name, a runtime stream
	// has it, or a prefix route can make it; publish: a configured stream
	// with a publish:// input, or a name a prefix route of a publish_auth
	// template can make.
	MayMintName(action token.Action, name string) bool
	Status(name string) (stream.Status, bool)
	Shot(name string) (picture.Shot, time.Time, bool)
	// ConfigText is the text last loaded, reloaded or written as a
	// response shows it, masked by config.Mask, and config.ETag of the
	// text itself (R-T12). The text is nil when it could not be masked.
	ConfigText() (masked []byte, etag string)
	ConfigStatus() ConfigStatus
	// PutConfig makes text the config in force: a mask in it stands for
	// the stored secret (R-T4).
	PutConfig(ctx context.Context, text []byte, ifMatch string) (ApplyResult, error)
	// PutStream creates or replaces one stream. sp is the document as
	// sent: a mask in it stands for the stored secret (R-T4). stored is
	// the document as it is now stored.
	PutStream(ctx context.Context, sp spec.Stream, ifMatch string) (out stream.Outcome, stored spec.Stream, err error)
	// DeleteStream deletes a configured stream; a runtime stream's name is
	// ErrRuntimeStream.
	DeleteStream(ctx context.Context, name, ifMatch string) error
	Reload(ctx context.Context) (ApplyResult, error)
	Assets() ([]Asset, error)
	// Asset returns the asset as an open regular file (asset.Store.Open); the handler closes it.
	Asset(name string) (Asset, io.ReadSeekCloser, error)
	PutAsset(ctx context.Context, name string, body io.Reader, ifMatch string, ifNoneMatch bool) (res AssetPut, created bool, err error)
	DeleteAsset(ctx context.Context, name, ifMatch string) error
	// Endpoints are the bound ports of the media listeners that are on,
	// and the apps of the server section in force (R-CN10).
	Endpoints() Endpoints
	// Statuses is Status of every configured and runtime stream, sorted
	// by name (R-CN11).
	Statuses() []stream.Status
	// Policies is every playback policy in force, by code, raw: the
	// handlers redact. Policy is one of them.
	Policies() []spec.Policy
	Policy(code string) (spec.Policy, bool)
	// PutPolicy creates or replaces one policy. p is the document as sent:
	// a masked token secret stands for the stored one. applied is
	// "created", "updated" or "unchanged"; stored is the policy as it is
	// now stored.
	PutPolicy(ctx context.Context, p spec.Policy, ifMatch string) (applied string, stored spec.Policy, err error)
	// PolicyStatus is who uses a policy in force and what it refused;
	// false for a code no policy in force has.
	PolicyStatus(code string) (PolicyStatus, bool)
	// DeletePolicy removes one policy; *PolicyInUseError while a
	// configured stream or a template names it.
	DeletePolicy(ctx context.Context, code, ifMatch string) error
	// ActivateInput switches a running stream, configured or runtime, to
	// its input index and pins it (stream.Manager.ActivateInput); its
	// errors are stream.ErrNoStream, stream.ErrNoInput,
	// stream.ErrNotRunning and stream.ErrClosed.
	ActivateInput(ctx context.Context, name string, index int) (stream.Activation, error)
	// RestartStream ends the running generation of a stream, configured or
	// runtime, and builds it again from the same config, without waiting
	// for it; it returns the stream's status. Its errors are
	// stream.ErrNoStream, stream.ErrDisabled, stream.ErrNotRunning for a
	// stream that cannot run, and stream.ErrClosed.
	RestartStream(ctx context.Context, name string) (stream.Status, error)
}

// ApplyResult is what a whole-config write or a reload did.
type ApplyResult struct {
	Streams         []stream.Outcome `json:"streams"`          // one per stream of the old and the new config, by name
	RestartRequired []string         `json:"restart_required"` // the server keys that differ from the running ones; [] when none
	ETag            string           `json:"etag"`             // of the config now in force
}

// ConfigStatus is the state of the config in force and of the file.
type ConfigStatus struct {
	ETag            string      `json:"etag"`
	LoadedAt        time.Time   `json:"loaded_at"`   // when the config in force was loaded, reloaded or written
	Stale           bool        `json:"stale"`       // the file on disk differs: a reload is pending, API writes are refused
	LoadErrors      []string    `json:"load_errors"` // what the start skipped, and the streams that cannot run
	LastReloadAt    *time.Time  `json:"last_reload_at,omitempty"`
	LastReloadError string      `json:"last_reload_error,omitempty"`
	RestartRequired []string    `json:"restart_required"`
	Certificate     *CertStatus `json:"certificate,omitempty"` // nil without server.tls
}

// CertStatus is the certificate of the TLS listeners, read when it is asked
// for.
type CertStatus struct {
	NotAfter  time.Time `json:"not_after"`
	Names     []string  `json:"names"`
	LoadedAt  time.Time `json:"loaded_at"`
	LastError string    `json:"last_error,omitempty"` // of the latest reload; the certificate in force is the one before it
}

// The errors a Backend returns beside those of internal/config and
// internal/stream.
var (
	ErrNotFound             = errors.New("api: not found")
	ErrPrecondition         = errors.New("api: precondition failed")   // an If-Match that does not match
	ErrPreconditionRequired = errors.New("api: precondition required") // PUT /config without If-Match
)

// Options are what New needs.
type Options struct {
	Backend Backend
	Users   func() *auth.Users // the users in force; called per request, so a reload takes effect at once
	Limiter *auth.Limiter
	Metrics http.Handler // served at /metrics; nil is a 404
	Version string
	Logger  *slog.Logger // nil discards
	Now     func() time.Time
	// VOD is the VOD library (R-V12); nil answers every VOD route 404.
	VOD VODBackend
	// Webhooks is the webhook service (R-W15); nil answers both webhook
	// routes 404.
	Webhooks Webhooks
	// Sessions is the sessions service; nil until the server sets it: the
	// list is then empty, a read or a kick is 404 and a mint is 409.
	Sessions Sessions
	// DVR is the recordings (M6.2's R-DV16); nil answers the DVR route
	// 404.
	DVR DVR
	// Feed is the live event feed (R-CN12); nil answers /api/v1/events
	// 404.
	Feed Feed
	// CORS is the resolved server.api.cors block (R-CN5); the zero value,
	// no origins, is CORS off.
	CORS CORS
	// SignIns is the store of the API's sign-ins; nil makes one over Users
	// and Now. The server gives its own, which it tells of every replaced
	// users set (auth.SignIns.Sync).
	SignIns *auth.SignIns
}

// Route is one route of the API. Role "" means open.
type Route struct {
	Method, Path string
	Role         auth.Role
	// Token says that a user of the token role may call the route too
	// (R-SE21). Only the mint route, /api/v1/me (R-CN10) and the sign-in
	// and sign-out set it; every other route refuses that role, whatever
	// Role is.
	Token bool
}

// The paths that are used more than once.
const (
	pathStreams = "/api/v1/streams"
	pathStream  = "/api/v1/streams/{name}"
	pathConfig  = "/api/v1/config"
	pathPprof   = "/debug/pprof/"
)

// unmatched is the route label of a request no route of ours answers.
const unmatched = "unmatched"

// routeTable is every route with what serves it. New registers exactly
// these on the mux, and Routes lists exactly these, so the wrapper's lookup
// and the mux cannot disagree about which patterns exist.
func (a *API) routeTable() []routeEntry {
	return []routeEntry{
		{Route{http.MethodGet, "/healthz", "", false}, http.HandlerFunc(a.healthz)},
		{Route{http.MethodGet, "/api/v1/version", auth.Viewer, false}, http.HandlerFunc(a.version)},
		{Route{http.MethodGet, "/api/v1/openapi.json", auth.Viewer, false}, http.HandlerFunc(a.openAPI)},
		{Route{http.MethodGet, pathMe, auth.Viewer, true}, http.HandlerFunc(a.me)},
		{Route{http.MethodPost, pathLogin, auth.Viewer, true}, http.HandlerFunc(a.signIn)},
		{Route{http.MethodPost, pathLogout, auth.Viewer, true}, http.HandlerFunc(a.signOut)},
		{Route{http.MethodGet, pathStatus, auth.Viewer, false}, http.HandlerFunc(a.listStatuses)},
		{Route{http.MethodGet, pathEvents, auth.Viewer, false}, http.HandlerFunc(a.streamEvents)},
		{Route{http.MethodGet, pathStreams, auth.Viewer, false}, http.HandlerFunc(a.listStreams)},
		{Route{http.MethodGet, pathStream, auth.Viewer, false}, http.HandlerFunc(a.getStream)},
		{Route{http.MethodPut, pathStream, auth.Editor, false}, http.HandlerFunc(a.putStream)},
		{Route{http.MethodDelete, pathStream, auth.Editor, false}, http.HandlerFunc(a.deleteStream)},
		{Route{http.MethodGet, pathStream + "/status", auth.Viewer, false}, http.HandlerFunc(a.streamStatus)},
		{Route{http.MethodGet, pathStream + "/resolved", auth.Viewer, false}, http.HandlerFunc(a.resolvedStream)},
		{Route{http.MethodGet, pathStream + "/thumbnail.jpg", auth.Viewer, false}, http.HandlerFunc(a.thumbnail)},
		{Route{http.MethodPost, pathActivate, auth.Editor, false}, http.HandlerFunc(a.activateInput)},
		{Route{http.MethodPost, pathRestart, auth.Editor, false}, http.HandlerFunc(a.restartStream)},
		{Route{http.MethodGet, pathDVR, auth.Viewer, false}, http.HandlerFunc(a.getDVR)},
		{Route{http.MethodGet, pathAssets, auth.Viewer, false}, http.HandlerFunc(a.listAssets)},
		{Route{http.MethodGet, pathAsset, auth.Viewer, false}, http.HandlerFunc(a.getAsset)},
		{Route{http.MethodPut, pathAsset, auth.Editor, false}, http.HandlerFunc(a.putAsset)},
		{Route{http.MethodDelete, pathAsset, auth.Editor, false}, http.HandlerFunc(a.deleteAsset)},
		{Route{http.MethodGet, pathVOD, auth.Viewer, false}, http.HandlerFunc(a.listVODMounts)},
		{Route{http.MethodGet, pathVODFiles, auth.Viewer, false}, http.HandlerFunc(a.listVODFiles)},
		{Route{http.MethodGet, pathVODFile, auth.Viewer, false}, http.HandlerFunc(a.getVODFile)},
		{Route{http.MethodPut, pathVODFile, auth.Editor, false}, http.HandlerFunc(a.putVODFile)},
		{Route{http.MethodDelete, pathVODFile, auth.Editor, false}, http.HandlerFunc(a.deleteVODFile)},
		{Route{http.MethodGet, pathConfig, auth.Editor, false}, http.HandlerFunc(a.getConfig)},
		{Route{http.MethodPut, pathConfig, auth.Editor, false}, http.HandlerFunc(a.putConfig)},
		{Route{http.MethodGet, pathConfig + "/status", auth.Viewer, false}, http.HandlerFunc(a.configStatus)},
		{Route{http.MethodPost, "/api/v1/reload", auth.Editor, false}, http.HandlerFunc(a.reload)},
		{Route{http.MethodGet, pathWebhooks, auth.Viewer, false}, http.HandlerFunc(a.webhookStatus)},
		{Route{http.MethodPost, pathWebhookTest, auth.Editor, false}, http.HandlerFunc(a.testWebhook)},
		{Route{http.MethodGet, pathSessions, auth.Viewer, false}, http.HandlerFunc(a.listSessions)},
		{Route{http.MethodGet, pathSession, auth.Viewer, false}, http.HandlerFunc(a.getSession)},
		{Route{http.MethodDelete, pathSession, auth.Editor, false}, http.HandlerFunc(a.kickSession)},
		{Route{http.MethodGet, pathPolicies, auth.Viewer, false}, http.HandlerFunc(a.listPolicies)},
		{Route{http.MethodGet, pathPolicy, auth.Viewer, false}, http.HandlerFunc(a.getPolicy)},
		{Route{http.MethodPut, pathPolicy, auth.Editor, false}, http.HandlerFunc(a.putPolicy)},
		{Route{http.MethodDelete, pathPolicy, auth.Editor, false}, http.HandlerFunc(a.deletePolicy)},
		{Route{http.MethodGet, pathPolicyStatus, auth.Viewer, false}, http.HandlerFunc(a.policyStatus)},
		{Route{http.MethodPost, pathToken, auth.Editor, true}, http.HandlerFunc(a.mintToken)},
		{Route{http.MethodGet, "/metrics", auth.Viewer, false}, http.HandlerFunc(a.metrics)},
		{Route{http.MethodGet, pathPprof, auth.Editor, false}, http.HandlerFunc(pprof.Index)},
		{Route{http.MethodGet, pathPprof + "cmdline", auth.Editor, false}, http.HandlerFunc(pprof.Cmdline)},
		{Route{http.MethodGet, pathPprof + "profile", auth.Editor, false}, http.HandlerFunc(pprof.Profile)},
		{Route{http.MethodGet, pathPprof + "symbol", auth.Editor, false}, http.HandlerFunc(pprof.Symbol)},
		{Route{http.MethodGet, pathPprof + "trace", auth.Editor, false}, http.HandlerFunc(pprof.Trace)},
	}
}

type routeEntry struct {
	Route
	h http.Handler
}

// Routes returns every route, sorted by path and method.
func Routes() []Route {
	entries := (&API{}).routeTable()
	out := make([]Route, len(entries))
	for i, e := range entries {
		out[i] = e.Route
	}
	slices.SortFunc(out, func(x, y Route) int {
		return cmp.Or(cmp.Compare(x.Path, y.Path), cmp.Compare(x.Method, y.Method))
	})
	return out
}

// API is the handler of the API listener.
type API struct {
	opt    Options
	log    *slog.Logger
	now    func() time.Time
	mux    *http.ServeMux
	routes map[string]Route // by the mux's pattern, "METHOD path"
	slots  chan struct{}    // the asset uploads that hold a slot
	timing timing
	cors   corsPolicy
	// signIns are the sign-ins a token stands for (signin.go).
	signIns *auth.SignIns

	vodSlots chan struct{} // the VOD uploads that hold a slot
	vodReads *readBound    // the raw VOD reads running, per user and in all
	vodLimit int64         // the largest VOD upload; a seam, vod.MaxFileBytes

	authFailures, authBlocked atomic.Uint64
	// signInRefused counts the requests refused for a sign-in token that
	// is not valid.
	signInRefused atomic.Uint64

	mu       sync.Mutex
	requests map[series]uint64
	minted   map[string]uint64 // the mints by user name, at most maxMintUsers names and "other"
	lastWarn time.Time         // the last failed-login warning
	warned   bool
}

// series is one series of the request counter. Every part is bounded: the
// method by methodLabel, the route by the table, the code by what the
// handlers write.
type series struct {
	method, route string
	code          int
}

// New returns the API. A nil Backend, Users or Limiter is an error.
func New(opt Options) (*API, error) {
	switch {
	case opt.Backend == nil:
		return nil, errors.New("api: new: no backend")
	case opt.Users == nil:
		return nil, errors.New("api: new: no users")
	case opt.Limiter == nil:
		return nil, errors.New("api: new: no limiter")
	}
	cors, err := newCORSPolicy(opt.CORS)
	if err != nil {
		return nil, err
	}
	a := &API{
		opt:      opt,
		log:      opt.Logger,
		now:      opt.Now,
		mux:      http.NewServeMux(),
		routes:   make(map[string]Route),
		requests: make(map[series]uint64),
		minted:   make(map[string]uint64),
		slots:    make(chan struct{}, uploadSlots),
		timing:   defaultTiming,
		vodSlots: make(chan struct{}, vodUploadSlots),
		vodReads: newReadBound(vodReadsPerUser, vodReadsTotal),
		vodLimit: vod.MaxFileBytes,
		cors:     cors,
		signIns:  opt.SignIns,
	}
	if a.log == nil {
		a.log = slog.New(slog.DiscardHandler)
	}
	if a.now == nil {
		a.now = time.Now
	}
	if a.signIns == nil {
		a.signIns = auth.NewSignIns(opt.Users, a.now)
	}
	for _, e := range a.routeTable() {
		pattern := e.Method + " " + e.Path
		a.routes[pattern] = e.Route
		h := e.h
		if e.Role != "" {
			h = guard(pattern, h)
		}
		a.mux.Handle(pattern, h)
	}
	return a, nil
}

// lookup returns the route of a pattern the mux returned. Only a pattern
// with its "METHOD " prefix is a route: the mux's CONNECT branch returns a
// bare path, which must never be taken for one.
func (a *API) lookup(pattern string) (Route, bool) {
	method, path, ok := strings.Cut(pattern, " ")
	if !ok || method == "" || path == "" {
		return Route{}, false
	}
	rt, ok := a.routes[pattern]
	return rt, ok
}

// session is what the wrapper found out about a request it let through.
type session struct {
	pattern string // the route's pattern
	user    string
	role    auth.Role
	users   *auth.Users // the set the user was let in by
	// signIn is the sign-in whose token let the request in; nil for a
	// request let in by a name and a password.
	signIn *auth.SignIn
}

type sessionKey struct{}

func sessionOf(r *http.Request) *session {
	s, _ := r.Context().Value(sessionKey{}).(*session)
	return s
}

// guard refuses a request the wrapper did not authenticate for exactly
// this pattern. The wrapper and the mux resolve a request the same way, so
// this never fires; it is here so that a mistake in either cannot serve a
// protected route to a stranger.
func guard(pattern string, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s := sessionOf(r); s == nil || s.pattern != pattern {
			writeError(w, http.StatusInternalServerError, codeInternal, msgInternal, nil)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// recorder remembers the status of a response.
type recorder struct {
	http.ResponseWriter
	code  int
	wrote bool
}

// WriteHeader remembers the first status.
func (r *recorder) WriteHeader(code int) {
	if !r.wrote {
		r.code, r.wrote = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

// Write remembers the implied 200.
func (r *recorder) Write(b []byte) (int, error) {
	if !r.wrote {
		r.code, r.wrote = http.StatusOK, true
	}
	return r.ResponseWriter.Write(b)
}

// Unwrap is for http.ResponseController.
func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// Flush is for the handlers that stream (pprof). A flush sends the header,
// so it counts as written: a panic after it aborts the connection.
func (r *recorder) Flush() {
	if !r.wrote {
		r.code, r.wrote = http.StatusOK, true
	}
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// methodLabel bounds the counter's method label.
func methodLabel(m string) string {
	switch m {
	case http.MethodGet, http.MethodPut, http.MethodDelete, http.MethodPost, http.MethodHead, http.MethodOptions:
		return m
	default:
		return "other"
	}
}

// ServeHTTP is the outer wrapper: it counts and logs every request, turns a
// panic into a 500, or, once a part of the answer is written, into an
// aborted connection (http.ErrAbortHandler), and runs the request in the
// order the package documentation gives.
func (a *API) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	start := a.now()
	rec := &recorder{ResponseWriter: w, code: http.StatusOK}
	info := &session{pattern: unmatched}
	route := unmatched
	defer func() {
		v := recover()
		abort := v == http.ErrAbortHandler //nolint:errorlint // a panic value, compared as net/http does
		if v != nil && !abort {
			a.log.Error("api: panic", "route", route,
				"panic", logging.Scrub(fmt.Sprint(v)), "stack", string(debug.Stack()))
			if rec.wrote {
				// A part of an answer is out already: the connection is
				// aborted, so that it does not end as a whole answer.
				abort = true
			} else {
				writeError(rec, http.StatusInternalServerError, codeInternal, msgInternal, nil)
			}
		}
		method := methodLabel(r.Method)
		a.mu.Lock()
		a.requests[series{method, route, rec.code}]++
		a.mu.Unlock()
		attrs := []any{
			"method", method, "route", route, "status", rec.code,
			"duration", a.now().Sub(start), "remote", r.RemoteAddr,
		}
		if info.user != "" {
			attrs = append(attrs, "user", info.user)
		}
		a.log.Info("api: request", attrs...)
		if abort {
			panic(http.ErrAbortHandler)
		}
	}()

	h := rec.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")

	// 0. CORS, before the route is looked up: with it off, nothing here
	// touches the answer. A preflight is answered here, whatever its
	// route, and never looks at a credential.
	if a.cors.on {
		allowed := a.cors.apply(h, r)
		if isPreflight(r) {
			route = routePreflight
			a.cors.preflight(rec, r, allowed)
			return
		}
	}
	// 1. The route, from the pattern only: the handler Handler returns has
	// no path values and is never called.
	_, pattern := a.mux.Handler(r)
	rt, ok := a.lookup(pattern)
	if ok {
		route = rt.Path
	}
	// 2. Unmatched, or open: the mux answers.
	if !ok || rt.Role == "" {
		a.mux.ServeHTTP(rec, r)
		return
	}
	// 3. A write needs X-Requested-By, before any credential is looked at.
	if needsRequestedBy(rt.Method) && r.Header.Get("X-Requested-By") == "" {
		writeError(rec, http.StatusBadRequest, codeBadRequest, "the X-Requested-By header is required", nil)
		return
	}
	// 4 and 5. The credentials: a sign-in token, which stands for the user
	// that signed in, or a name and a password.
	if text, ok := bearerText(r); ok {
		if !a.signedIn(rec, rt, text, info) {
			return
		}
	} else if !a.loggedIn(rec, r, info) {
		return
	}
	role := info.role
	// 6. A query that holds the key secrets, for every role and before the
	// route's role: a script that relied on ?secrets=1 fails loudly. Then
	// the route's role.
	if asksSecrets(r) {
		writeError(rec, http.StatusBadRequest, codeBadRequest, msgSecretsGone, nil)
		return
	}
	if !role.Allows(rt.Role) && (!rt.Token || role != auth.Token) {
		writeError(rec, http.StatusForbidden, codeForbidden, forbidden(rt, role), nil)
		return
	}
	// 7. The real dispatch, which fills the path values.
	info.pattern = pattern
	a.mux.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), sessionKey{}, info)))
}

// loggedIn is steps 4 and 5 for a request with no sign-in token: the Basic
// credentials, the limiter and the users, in the order internal/auth
// documents. On false it has answered.
func (a *API) loggedIn(rec *recorder, r *http.Request, info *session) bool {
	// 4. The credentials.
	name, password, ok := r.BasicAuth()
	if !ok {
		unauthorized(rec)
		return false
	}
	// 5. The limiter and the users.
	key := a.opt.Limiter.Key(r.RemoteAddr, name)
	// Blocked and Charge below take the limiter's lock separately, so of a
	// concurrent burst a few guesses per backoff are compared and not
	// counted: a small constant factor, not an oracle.
	if left, blocked := a.opt.Limiter.Blocked(key); blocked {
		a.tooMany(rec, left)
		return false
	}
	users := a.opt.Users()
	if users == nil {
		writeError(rec, http.StatusServiceUnavailable, codeUnavailable, "no users are loaded", nil)
		return false
	}
	role, memory := users.Recall(name, password)
	if memory == auth.Mismatch {
		// A wrong password, known without a verification: it is counted
		// against the pair here, before the address's cap could refuse it
		// uncounted. A false Charge is a guess that passed Blocked above and
		// found the pair blocked since: compared, not counted, answered 429.
		if !a.opt.Limiter.Charge(key) {
			a.tooMany(rec, time.Second)
			return false
		}
		a.authFailures.Add(1)
		a.warnFailedLogin(r.RemoteAddr, name)
		unauthorized(rec)
		return false
	}
	if memory == auth.Unknown {
		// Only here, where a verification would start, does the address's
		// cap of verifications in flight count: a remembered login took no
		// place. Every refusal is answered alike.
		attempt, ok := a.opt.Limiter.Reserve(key, r.RemoteAddr)
		if !ok {
			a.tooMany(rec, time.Second)
			return false
		}
		defer attempt.Abandon()
		var err error
		role, err = users.Verify(r.Context(), name, password)
		switch {
		case err == nil:
			attempt.Succeed()
		case errors.Is(err, auth.ErrBadCredentials):
			attempt.Fail()
			a.authFailures.Add(1)
			a.warnFailedLogin(r.RemoteAddr, name)
			unauthorized(rec)
			return false
		case errors.Is(err, auth.ErrBusy):
			rec.Header().Set("Retry-After", "1")
			writeError(rec, http.StatusServiceUnavailable, codeUnavailable, "too many logins are waiting", nil)
			return false
		default:
			// The request's context ended while it waited: the client is
			// gone, and whatever is written reaches nobody. It is never
			// let through.
			writeError(rec, http.StatusServiceUnavailable, codeUnavailable, "the request was cancelled", nil)
			return false
		}
	}
	info.user, info.role, info.users = name, role, users
	return true
}

// forbidden is the text of a refusal by role: the roles the route takes,
// or, to a user of the token role, that it only mints.
func forbidden(rt Route, role auth.Role) string {
	if role == auth.Token {
		return "a user of the " + string(auth.Token) + " role may only mint play tokens"
	}
	roles := []string{string(auth.Editor)}
	if rt.Role == auth.Viewer {
		roles = []string{string(auth.Viewer), string(auth.Editor)}
	}
	if rt.Token {
		roles = append(roles, string(auth.Token))
	}
	return "the " + strings.Join(roles, " or ") + " role is required"
}

// needsRequestedBy reports whether a route of this method changes
// something.
func needsRequestedBy(method string) bool {
	return method == http.MethodPut || method == http.MethodDelete || method == http.MethodPost
}

// msgSecretsGone is the answer to a query that holds the key secrets.
const msgSecretsGone = "?secrets=1 is gone: secrets are write-only. " +
	"A response shows xxxxx where a secret is stored, and a write that sends xxxxx back keeps it"

// asksSecrets reports whether the raw query, cut at every '&' and ';', has
// a piece whose key, the part before '=' unescaped, is secrets, whatever
// its value: ?secrets, ?secrets=0 and ?x=1;secrets=1 included.
// url.Values.Has would miss the last, since url.ParseQuery drops a pair
// that holds ';'.
func asksSecrets(r *http.Request) bool {
	for piece := range strings.FieldsFuncSeq(r.URL.RawQuery, func(c rune) bool { return c == '&' || c == ';' }) {
		key, _, _ := strings.Cut(piece, "=")
		if k, err := url.QueryUnescape(key); err == nil && k == "secrets" {
			return true
		}
	}
	return false
}

// unauthorized answers a request that presented no sign-in token: the
// Basic challenge, which a browser answers with its own login dialog.
func unauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", `Basic realm="openstreamer"`)
	writeError(w, http.StatusUnauthorized, codeUnauthorized, "credentials are required", nil)
}

// tooMany answers 429 with Retry-After in whole seconds, rounded up.
func (a *API) tooMany(w http.ResponseWriter, left time.Duration) {
	a.authBlocked.Add(1)
	secs := max(int64((left+time.Second-1)/time.Second), 1)
	w.Header().Set("Retry-After", strconv.FormatInt(secs, 10))
	writeError(w, http.StatusTooManyRequests, codeTooMany, "too many login attempts", nil)
}

const (
	warnEvery    = 10 * time.Second
	warnNameSize = 32
)

// warnFailedLogin logs a failed login, at most once every 10 s: the remote
// address and the presented name, scrubbed and cut, never the password.
func (a *API) warnFailedLogin(remote, name string) {
	now := a.now()
	a.mu.Lock()
	quiet := a.warned && now.Sub(a.lastWarn) < warnEvery
	if !quiet {
		a.warned, a.lastWarn = true, now
	}
	a.mu.Unlock()
	if quiet {
		return
	}
	name = logging.Scrub(name)
	if len(name) > warnNameSize {
		name = name[:warnNameSize]
	}
	a.log.Warn("api: failed login", "remote", remote, "user", strings.ToValidUTF8(name, "?"))
}

// Collect writes openstreamer_api_requests_total{method,route,code},
// openstreamer_api_auth_failures_total,
// openstreamer_api_auth_blocked_total, openstreamer_api_sign_ins,
// openstreamer_api_sign_in_refused_total and
// openstreamer_tokens_minted_total{user}.
func (a *API) Collect(w *metrics.Writer) {
	a.mu.Lock()
	keys := make([]series, 0, len(a.requests))
	vals := make(map[series]uint64, len(a.requests))
	for k, v := range a.requests {
		keys = append(keys, k)
		vals[k] = v
	}
	users := make([]string, 0, len(a.minted))
	mints := make(map[string]uint64, len(a.minted))
	for u, v := range a.minted {
		users = append(users, u)
		mints[u] = v
	}
	a.mu.Unlock()
	slices.SortFunc(keys, func(x, y series) int {
		return cmp.Or(cmp.Compare(x.route, y.route), cmp.Compare(x.method, y.method), cmp.Compare(x.code, y.code))
	})
	for _, k := range keys {
		w.Counter("openstreamer_api_requests_total", "API requests by method, route and status code.",
			float64(vals[k]),
			metrics.L("method", k.method), metrics.L("route", k.route), metrics.L("code", strconv.Itoa(k.code)))
	}
	w.Counter("openstreamer_api_auth_failures_total", "Logins refused for bad credentials.",
		float64(a.authFailures.Load()))
	w.Counter("openstreamer_api_auth_blocked_total", "Requests refused by the login limiter.",
		float64(a.authBlocked.Load()))
	w.Gauge("openstreamer_api_sign_ins", "Sign-ins of the API that are live.",
		float64(a.signIns.Len()))
	w.Counter("openstreamer_api_sign_in_refused_total", "Requests refused for a sign-in token that is not valid.",
		float64(a.signInRefused.Load()))
	slices.Sort(users)
	for _, u := range users {
		w.Counter("openstreamer_tokens_minted_total", "Play and publish tokens minted through the API, by user.",
			float64(mints[u]), metrics.L("user", u))
	}
}

//go:embed openapi.json
var openAPIDoc []byte

// OpenAPIDocument returns a copy of the embedded OpenAPI document, the
// bytes GET /api/v1/openapi.json serves.
func OpenAPIDocument() []byte { return bytes.Clone(openAPIDoc) }

func (a *API) healthz(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (a *API) version(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"version": a.opt.Version})
}

func (a *API) openAPI(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(openAPIDoc)
}

func (a *API) metrics(w http.ResponseWriter, r *http.Request) {
	if a.opt.Metrics == nil {
		writeError(w, http.StatusNotFound, codeNotFound, "no metrics", nil)
		return
	}
	a.opt.Metrics.ServeHTTP(w, r)
}
