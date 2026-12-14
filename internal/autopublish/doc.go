// Package autopublish routes the publishers that arrive on the server's
// shared listeners (RTMP and RTMPS, SRT, RTSP RECORD) to their streams, and
// makes the runtime streams of the templates' prefixes (M6.5's R-TP8 to
// R-TP10).
//
// Routes. A protocol names what it publishes as a path, its query cut off.
// An app route, the protocol's whole app followed by one segment, reaches
// the configured stream of that name when it is enabled and reads a
// publish:// input; it always takes a publish token. A prefix route, a
// template prefix followed by one segment, names the stream of the whole
// path joined by "-" (spec.JoinName): an existing stream of that template,
// configured (a token always) or runtime (the template's publish_auth), or
// a new runtime stream of it. Anything else is refused: an unknown path,
// a name some other stream holds (taken), a stream with a live publisher
// (busy), the runtime stream caps (limit), a stream the manager cannot
// start (failed), and the token reasons of sessions.AuthorizePublish. Each
// refusal is counted once in openstreamer_publish_refused_total and
// logged nowhere; no error, log line, metric or format of a Request or
// Ticket holds the path or the query.
//
// Publish. A resolved publisher is offered to the stream's publish slot
// (publish.Registry); once the slot took it, a publish session is opened
// whose kick closes the publisher, and the session ends when the publisher
// does.
//
// Runtime streams live in memory only. The reaper (Run, or Reap for one
// pass) ends one whose slot had no media for IdleTimeout and holds no
// parked publisher, through the registry's atomic Retire, or, with no slot,
// RetireAbsent; it unretires a slot whose stream a configured one replaced
// meanwhile, and one RetireAbsent made once the stop is done. The server calls
// RuntimeEnded for every runtime stream that ends (stream.Env's
// OnRuntimeEnd) and Configure after every apply, which ends the tokenless
// publishers of a template that turned publish_auth on.
package autopublish
