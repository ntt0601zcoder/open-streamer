// Package api is the server's REST API: the streams, the assets, the VOD
// library, the config editor, the reload, the play and publish sessions
// and the mint of play and publish tokens, the status documents, the
// recordings, the metrics and pprof, behind the credentials of a user with
// one of three roles (a viewer reads, an editor reads and writes, a token
// user only mints play tokens): its name and password as HTTP Basic
// credentials, or the token of a sign-in as "Authorization: Bearer".
//
// # The order of one request
//
// The outer wrapper, API.ServeHTTP, fixes the order, and nothing of ours
// runs before its turn:
//
//  0. CORS (R-CN5), only while Options.CORS lists origins; see below.
//  1. The route, from the pattern http.ServeMux.Handler returns and nothing
//     else. A path the mux redirects (a doubled slash, a "..", a missing
//     trailing slash) resolves to its target's route.
//  2. An unmatched request gets the mux's own 404 or 405 without
//     authentication; an open route (/healthz) is dispatched.
//  3. A PUT, DELETE or POST without X-Requested-By is refused, before any
//     credential is looked at: a cross-site form cannot set the header.
//  4. The credentials. A request whose first Authorization header has
//     the Bearer scheme, in any case, presents a sign-in token, and the
//     limiter is not asked: a live sign-in's token lets it in as the user
//     that signed in (auth.SignIns.Lookup), and anything else is a 401
//     with the Bearer challenge, charged to nobody; see "Sign-ins". Any
//     other request presents Basic credentials; none is a 401 with the
//     Basic challenge that counts against nobody.
//  5. For Basic credentials, the limiter and the users, in the order
//     internal/auth documents:
//     Blocked, Recall, Reserve, Verify. A remembered login is let in with
//     no verification. A password that differs from the one remembered for
//     its name is wrong: it is counted as a failed login and answered 401
//     with no verification, before Reserve; when it cannot be counted,
//     because the pair is blocked by then, it is a 429 with Retry-After 1
//     instead. Reserve holds the pair to its
//     attempts and the client address to 4 verifications in flight,
//     whatever names it presents; a fifth is a 429 with Retry-After 1.
//     Neither remembered case takes a place.
//  6. A query that holds the key secrets (?secrets=1, ?secrets,
//     ?x=1;secrets=0) is a 400 for every role, before the route's role is
//     looked at; then the route's role: auth.Role.Allows, or, on the
//     routes with Route.Token (the mint route, /api/v1/me and the sign-in
//     and sign-out), the token role. A 403 names the roles the route
//     takes, or tells a token user that it only mints. The role and the
//     streams list are the user's in the set in force, whichever
//     credential let the request in.
//  7. The dispatch through the mux, which fills the path values. A handler
//     of ours refuses a request the wrapper did not pass for its own route.
//
// # Cross-origin requests
//
// Options.CORS is the resolved server.api.cors block. With no origins,
// the default, CORS is off: no response has a Vary or an Access-Control-*
// header, and a preflight is a request as any other (the mux's 405).
// With origins, step 0 adds Vary: Origin to every response, whatever its
// Origin. A request with exactly one Origin header that equals a listed
// origin as a string, or any Origin when "*" is listed, gets
// Access-Control-Allow-Origin (the origin, or "*"), the expose list in
// Access-Control-Expose-Headers and, with credentials,
// Access-Control-Allow-Credentials: true, on every status, a 401 and a 429
// included, so a page can read the error; any other request is served as
// with CORS off, plus the Vary. A preflight, an OPTIONS with
// Access-Control-Request-Method, is answered at step 0 under the route
// label preflight, before any credential is looked at and never charged
// to the limiter: 204 with the methods, the headers, the max age and, when
// it was asked for, Access-Control-Allow-Private-Network: true, or 403
// "this origin is not in server.api.cors.origins", which names no origin.
// Authorization and X-Requested-By are always in
// Access-Control-Allow-Headers, each once. New refuses "*" with
// credentials. A standalone console should list Retry-After in
// expose_headers beside ETag: without it a page cannot read the
// Retry-After of a 429 or of a full feed's 503, and tells a full feed
// apart by its error message only.
//
// # Secrets
//
// Secrets are write-only (R-T3). Stream documents are redacted in every
// response, for every role, and so is the config text, which the Backend
// masks; a write that sends the mask back keeps the stored secret, which
// the Backend resolves. The config text still holds the users' password
// hashes and is an editor's. Nothing here logs a header, a query, a body,
// a spec or a password; every error text goes through logging.Scrub. The
// two exceptions to write-only are the mint route's answer, which holds
// the play or publish token it minted, and the sign-in's, which holds its
// sign-in token: no other response, no log line, no metric and no error
// ever holds a token, and both answers have Cache-Control: no-store.
//
// # Sign-ins
//
// A sign-in (auth.SignIns, Options.SignIns) lets a client stop sending,
// and keeping, a password. POST /api/v1/login, let in by Basic
// credentials through steps 4 and 5 as any route, opens one for that user
// and answers SignedIn: the token, when it ends at the latest, the idle
// limit and the user's Me. POST /api/v1/logout ends the sign-in whose
// token let the request in, and is safe to repeat: a well-formed token
// that is no live sign-in's is answered 204 there too, the same for one
// that was never issued, and a request let in by a password ends nothing.
// Both routes take every role. A sign-in token opens no sign-in: the
// login with one is a 403.
//
// Three things are called a token, and none stands for another. A sign-in
// token (redact.SignInPrefix and 43 characters of base64url) is a
// credential of this API only: internal/token refuses its form as
// malformed, so no media route takes it. A play or a publish token
// (internal/token: an expiry, an optional ID and a signature, joined by
// dots) is good on the media listeners only: here its form is no sign-in
// token's, and it is a 401. The token role is a role, whatever credential
// its user presents.
//
// The token is read from the Authorization header only: never from a
// query, a cookie, a body or another header, and no response sets a
// cookie. The store keeps a keyed hash of it, in memory, so a restart
// ends every sign-in. A sign-in also ends after auth.SignInIdle without a
// use (a request that presents its token, whatever the answer, or a
// keep-alive of an event feed it opened), after auth.SignInLife in all,
// under the caps auth.MaxSignInsPerUser and auth.MaxSignIns (the one
// unused the longest goes), and at once when its user's password hash,
// role or streams list changes or the user is removed: the store judges
// each sign-in against the users set in force at every use, and the
// server tells it of every replaced set.
//
// A token that is not valid, whatever is wrong with it, is a 401 with
// "WWW-Authenticate: Bearer" and one fixed message, counted in
// openstreamer_api_sign_in_refused_total. The challenge is never Basic,
// which a browser answers with its own login dialog over the page. It is
// no failed login: the limiter is neither asked nor charged, since a
// guess of 256 bits needs no limit and costs one HMAC, and a limit by
// address would lock out the browser whose sign-in ended, and everyone
// behind its address, at its next polls. The access log names the user of
// a token as it names a password's, and nothing of a token is logged:
// logging.Scrub masks one wherever a client put it.
//
// # Raw, resolved and runtime streams
//
// GET /api/v1/streams and /api/v1/streams/{name}, with its ETag, are the
// config's raw records (Backend.Get, Backend.List), as written: a stream
// that names a template shows only what it writes. The list also has
// runtime, the runtime streams (name, template, since) an auto-publish
// made, which have no record: a runtime name is a 404 on the record's
// routes and a 409 runtime_stream on its DELETE. GET
// /api/v1/streams/{name}/resolved (a viewer's) is the document a
// configured or a runtime stream runs, its template's units filled in,
// redacted like every stream document, with no ETag (R-TP4, R-TP16).
//
// # Assets
//
// The asset routes take a name asset.KindOf accepts, or answer 404 without
// asking the Backend. An upload is application/octet-stream; a
// Content-Length over its kind's asset.MaxBytes is a 413 before a byte is
// read, and the body is read through http.MaxBytesReader. At most two
// uploads run at once (R-E6): an upload waits up to 30 s for a slot, and only
// once it holds one are its deadlines set, through http.ResponseController:
// the body must arrive within 30 s plus 1 s per 256 KiB of its kind's limit,
// and the answer within 60 s more. A GET streams the Backend's open file with
// http.ServeContent under a write deadline of the same formula for the file's
// size, and closes it. The asset errors that carry a path (a write, an open,
// the font probe) are logged and answered with a fixed message.
//
// # The VOD library
//
// The VOD routes (R-V12) serve Options.VOD, a VODBackend; without one each
// answers 404 "no VOD library". A mount name no mount can have is a 404
// without asking the backend; the file's path, {path...}, is decoded by the
// mux and passed as it is, and the library's vod.CheckPath judges it (an
// escaped "..", "/" or "\" is refused like a plain one, a literal ".." is
// the mux's redirect to the cleaned path). A listing and the mounts list
// used_by by name; a delete is refused by name or by identity
// (VODInUseError). A raw read takes a place first: at most 8 at once per
// user and 64 in all, a 5 s wait, then 503 with Retry-After: 1; the users
// with no read running hold no entry. The file is served with
// http.ServeContent under the asset rule's write deadline for its size, an
// inline Content-Disposition and its type by extension. An upload is
// application/octet-stream of at most vod.MaxFileBytes (a larger
// Content-Length is a 413 before the backend is asked, a longer body fails
// its read past the limit), takes one of 2 slots of its own, and has the
// asset rule's deadlines over its Content-Length. No answer and no log line
// holds a host path: the errors are mapped to fixed texts, the open file's
// name is never used, and a file-system error is logged through vod.Cause,
// which strips the paths.
//
// # Sessions and play tokens
//
// The session routes (R-SE13) serve Options.Sessions; without one the list
// is empty, a read or a kick is 404 and a mint is 409 no_token_secret. The
// list's query takes stream, output, direction (play or publish) and limit
// (1 to 10000, 1000 by default), each once; any other key is a 400. An ID
// that is not 32 lower-case hex digits is a 404 without asking the
// service. The mint, POST /api/v1/streams/{name}/token, is the one route a
// user of the token role may call (R-SE21) besides /api/v1/me and the
// sign-in and sign-out; an editor may too. Its checks
// run in this order: the name (spec.ValidName, 404), the user's streams
// list (auth.Users.MayMint, 403 whether or not the stream exists), the
// optional body (at most 4 KiB, ttl_sec, id and action only, ttl_sec 0 to
// 86400 before it becomes a duration, action play, the default, or
// publish; else 400), the action's role (a publish token is an editor's
// only: 403 to a token user, R-TP16), the name for the action
// (Backend.MayMintName, 404), then the service. A mint that succeeded
// counts in openstreamer_tokens_minted_total{user}: at most 256 user
// names, the rest under user="other".
//
// # Recordings
//
// GET /api/v1/streams/{name}/dvr (a viewer's, M6.2's R-DV16) serves
// Options.DVR; without one it is a 404. The name is checked first (404),
// then the query: from and to are Unix seconds (0 to 253402300799, to
// after from) and limit is 1 to 5000 ranges (1000 by default), each once;
// any other key is a 400. A name of no configured or runtime stream is a
// 404 (a runtime stream's archive is served only while it exists); a
// recording that is still opening after 5 s is a 503 with Retry-After: 1. The
// document's times are RFC 3339 in UTC with milliseconds (Millis), and
// ranges and gaps are [] when empty. No route writes or deletes a
// recording.
//
// # The console's routes
//
// GET /api/v1/me (a viewer's, and a token user's, R-CN10) is the caller's
// name, role and mint list (null when none, always null for a viewer), the
// version and Backend.Endpoints: the bound ports of the media listeners
// that are on and the apps, never an address or a path. GET /api/v1/status
// (a viewer's, R-CN11) is Backend.Statuses, each entry the document
// /api/v1/streams/{name}/status answers, sorted by name. GET
// /api/v1/events (a viewer's, R-CN12) serves Options.Feed as a
// text/event-stream; without one it is a 404. Its query takes types (a
// comma list of events.ValidPattern patterns, "*" by default, which leaves
// out the opt-in families; a bad entry is a 400 naming its position, never
// its text) and last_id, which wins over Last-Event-ID; a feed beyond its
// limits (ErrFeedFull) is a 503 with Retry-After: 5. The handler clears its
// read deadline, sets a 30 s write deadline before each write and flushes
// each frame, so the listener's timeouts never end it; it writes a
// keep-alive every 15 s and, at each, ends the stream when the users set
// in force is no longer the one the request was let in by, or when the
// sign-in whose token opened it has ended; while that sign-in lives, each
// keep-alive counts as a use of it. It ends with its request or its
// subscription, which it closes once.
//
// The package starts no goroutine.
package api
