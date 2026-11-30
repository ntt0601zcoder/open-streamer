// Package sessions tracks play sessions: who plays which stream, on which
// output, since when, and how much was written (M6.4's R-SE7, R-SE10 to
// R-SE12 and R-SE18).
//
// Two kinds of session. A connection output (HTTP-TS, RTMP, RTSP, SRT)
// opens one per connection with Open and ends it with CloseWith. An HLS or
// DASH session is inferred: its key is a hash of (served name, output,
// timeshift, client IP, User-Agent, token tag), the first playlist request
// of the key opens it, every later request of the key touches it, and it
// ends when no request came for the idle timeout. The User-Agent and the
// token are never stored, only their hash.
//
// Shards. The records live in 64 shards, each a mutex over two maps (by ID,
// and by key for the inferred ones); a shard's mutex is a leaf. An
// inferred session's shard is chosen by its viewer (the key without the
// output), so a viewer's hls and dash sessions share one shard, and its
// ID's first byte names that shard, so Get and Kick find it. Session.Add,
// the per-write path of a connection output, is two atomic operations: the
// coarse clock it marks the session with is published by a ticker of its
// own.
//
// What ends a session (R-SE11). The output, with its own reason; or the
// service, which revokes it with kicked, token_expired or auth and then
// calls the kick func the output gave at Open, in a goroutine of its own
// and with no lock held, so a player that does not read never holds the
// sweep, a kick or the clock. The sweep runs every second, asks the stream
// lookup once per served name, and ends nothing for a stream whose lookup
// fails (a rebuild), but its idle inferred sessions. A kick also holds the
// session's (stream, output, client IP, token tag) for KickHold, in an
// immutable map behind an atomic pointer, so the check takes no lock.
//
// Events (R-SE18). session.started is published when a record is
// inserted, session.ended when it is removed, both with no lock held. An
// open first places a pending entry, which every reader but a request of
// its key skips, publishes, and then promotes it, so no session.ended
// precedes its start and concurrent first requests of one key make one
// session. Inferred
// sessions ask a token bucket (EventRate a second, EventBurst) once, at
// their open: without a token neither of their events is published.
// When Run's context ends, every record still there is removed and its
// session.ended published with the reason shutdown.
//
// Nothing here holds a token, a query, a URL, a header value, an SDP or a
// key: a Grant and a Record have no field for one.
package sessions
