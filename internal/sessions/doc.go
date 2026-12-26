// Package sessions tracks play sessions: who plays which stream, on which
// output, since when, and how much was written (M6.4's R-SE7, R-SE10 to
// R-SE12 and R-SE18), and is the play gate every output asks first
// (R-SE4 to R-SE6, R-SE9, R-SE19). It tracks publish sessions too, and is
// their token gate (M6.5's R-TP9, R-TP15).
//
// The gate. Authorize decides one play Request: the served name must be
// served now (Options.Lookup, or Options.TimeshiftLookup for a Timeshift
// request, since a recording plays whether its stream runs or not, and its
// sessions are judged by that lookup too; a name no stream serves is
// ErrForbidden and counts nothing, since every output answers it as
// unknown before it asks); when the stream names a playback policy
// (Info.Policy), the policy's rules must admit the request (its IP, the
// IP's country, the User-Agent and the Referer: policy.Set.Rules; an
// unknown policy refuses); when the stream has play_auth, the query's
// first token= must verify for token.Play on the stream under the secret
// in force; when its policy has require_token, either that server token
// or a token of the policy's token_secret must verify (play_auth still
// looks at the server token alone); and the viewer must not be held after
// a kick. A refusal is ErrForbidden, which says nothing of why, one count
// of openstreamer_play_refused_total by output and reason (missing,
// invalid, expired, held, policy), one of
// openstreamer_policy_refused_total by policy and reason when the policy
// refused, and a session.refused event with its own token bucket; nothing
// is logged. SetPolicies swaps the compiled policies in force; a stream
// without a policy takes no new path. A token on a stream without play_auth
// is not required; one that verifies is kept by the Grant (its ID, its
// expiry, the secret generation), so its holder keeps the session when
// play_auth is turned on, and one that does not verify is ignored. A
// policy token is kept the same way (its exp, the policy secret's tag),
// though Grant.Authorized stays the server token's; a record shows either
// as authorized, with its token_kind. A session on a policy token ends at
// its exp plus policy.Skew. A
// Request's Query and a Grant hold no token text and format as their names
// only. VerifyToken and Mint (of a play or a publish token) are the same
// secret's other uses.
//
// Publishers. AuthorizePublish decides one PublishRequest, its route
// already resolved to a stream: a route that needs a token (Required)
// refuses a missing, invalid (a play token included) or expired one with
// ErrMissing, ErrInvalid or ErrExpired, each ErrForbidden to errors.Is; an
// open route verifies a token when present and ignores it when it fails;
// and a publisher kicked within KickHold is ErrHeld on every protocol. A
// refusal counts openstreamer_publish_refused_total by protocol and
// reason, and autopublish counts its own reasons through
// CountRefusedPublish. OpenPublish records the publisher once its slot
// took it: a record of direction "publish" whose output is its protocol
// and whose bytes are what it sent. Publishers share the shards, the
// sweep, the kick and the events (session.started and session.ended with
// their direction, never rate-limited), but not the play counts (Counts,
// Totals); openstreamer_publish_sessions and its started total count them.
// The sweep ends a publisher at its token's expiry (token_expired) and,
// when it holds a token (always on a token route), when the secret changed
// since its token verified (auth); an open route's tokenless publisher is
// kept. Revoke ends a session as Kick does, with a revoke's reason and no
// hold.
//
// HLS and DASH. HTTP wraps the HLS and DASH route of the HTTP server (the
// server's gated; HTTP-TS gates itself through Authorize): it reads
// the client address (ClientIP: the peer, or, when the peer is inside
// Settings.TrustedProxies, the right-most X-Forwarded-For address outside
// them), asks the gate, answers a refusal 403 "forbidden" with no-store
// and the packager's CORS headers, and attributes the response's bytes to
// the viewer's inferred session. A playlist or manifest requested with a
// token that verified is rewritten for that request so that every URI in
// it carries the same token= (rewrite: every URI line and URI attribute of
// an M3U8, every media and initialization attribute of an MPD), served
// whole with no-store and no-referrer under a write deadline of its own (a
// redirect gets no-store alone, so that the request a browser follows it
// with keeps the page's Referer, which allowed_domains reads); a
// document with a URI the rewrite does not reach, or over 4 MiB, is
// answered 500 rather than served without the token. Without a verified
// token nothing is rewritten, so an open stream's bytes are the
// packager's. OPTIONS passes through untouched.
//
// Two kinds of session. A connection output (HTTP-TS, RTMP, RTSP, SRT)
// opens one per connection with Open and ends it with CloseWith. An HLS or
// DASH session is inferred: its key is a hash of (served name, output,
// timeshift, client IP, User-Agent, token tag), the first playlist request
// of the key opens it, every later request of the key touches it, and it
// ends when no request came for the idle timeout, or for two of the
// stream's segments when that is longer. The User-Agent and the
// token are never stored, only their hash.
//
// Shards. The records live in 64 shards, each a mutex over two maps (by ID,
// and by key for the inferred ones). Under a shard's mutex no call leaves
// the package, and only servedMu and streamsMu are taken (an inferred
// open's first sight of a name), never the reverse; a prune takes
// streamsMu then servedMu, and no shard. An
// inferred session's shard is chosen by its viewer (the key without the
// output), so a viewer's hls and dash sessions share one shard, and its
// ID's first byte names that shard, so Get and Kick find it. Session.Add,
// the per-write path of a connection output, is two atomic operations: the
// coarse clock it marks the session with is published by a ticker of its
// own.
//
// Player limits. Take gives a player of a connection output a seat under
// Settings.Limits, after the gate and before the output serves it, and
// refuses it with ErrLimit: per served name and per client address on each
// listener, and over the whole server. A refusal is counted and published
// as the gate's are, and never logged. A limit ends no player. HLS and DASH
// viewers hold no connection and take no seat.
//
// What ends a session (R-SE11). The output, with its own reason; or the
// service, which revokes it with kicked, token_expired, auth or policy and then
// calls the kick func the output gave at Open, in a goroutine of its own
// and with no lock held, so a player that does not read never holds the
// sweep, a kick or the clock. The sweep runs every second, asks the stream
// lookup once per served name, and ends nothing for a stream whose lookup
// fails (a rebuild), but its idle inferred sessions. A connection session
// whose stream's policy code or policy set changed since it was last
// judged is judged again by the IP and country rules, require_token and
// the policy secret; one on a server token ends with auth once the server's
// secret changed, when play_auth or the policy's require_token asks for a
// token. Looser rules end nobody: a session on a policy token stays when
// its stream's policy asks for no token now, unless the policy that
// verified the token has a new secret. An inferred one is judged at its
// next request. A kick also holds the session's (stream, output, client
// IP, token tag) for KickHold, a publisher's (stream, direction, client
// IP, token tag), in an immutable map behind an atomic pointer, so the
// check takes no lock.
//
// Per-name state. A stream's counts and its served names' sweep state are
// made on first use and held by the records of the name. Forget marks a
// name: its state goes when no record holds it, at once, at the close of
// the last, or at a sweep, so churning runtime names leave nothing behind.
//
// Events (R-SE18). session.started is published when a record is
// inserted, session.ended when it is removed, both with no lock held. An
// open first places a pending entry, which every reader but a request of
// its key skips, publishes, and then promotes it, so no session.ended
// precedes its start and concurrent first requests of one key make one
// session. Inferred
// and HTTP-TS sessions ask a token bucket (EventRate a second, EventBurst)
// once, at their open: without a token neither of their events is
// published. Those are the sessions a client opens per request; the player
// limits bound the other outputs'. A record and its events carry the
// country of the address (Options.Country), looked up once, at the open,
// with no lock held.
// When Run's context ends, every record still there is removed and its
// session.ended published with the reason shutdown.
//
// The package imports no output, no hub and not internal/stream, which all
// ask it: it learns about streams through Options.Lookup and
// Options.TimeshiftLookup alone.
//
// Nothing here holds a token, a query, a URL, a header value, an SDP or a
// key: a Grant and a Record have no field for one. A Request's User-Agent
// and Referer are read per request and never kept, logged or formatted.
package sessions
