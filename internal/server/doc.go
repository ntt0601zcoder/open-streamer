// Package server is the openstreamer process: it reads the one config file,
// binds the listeners (media HTTP, the API, RTMP, RTSP, SRT), runs the
// streams through a stream.Manager, and is the api.Backend, so every change
// of the configuration, from the API or from the file, goes through one
// function.
//
// # The apply path
//
// apply makes a text the config in force: a strict parse of the whole
// document, the manager's judgement of every stream, the write of the file
// (for a text that came over the API), the change of the streams, then the
// bookkeeping. A per-stream PUT or DELETE edits the text in force and applies
// the result; a whole-config PUT applies the client's exact bytes; SIGHUP
// and POST /api/v1/reload apply the file as it is on disk. All four hold one
// mutex for their whole length, so two writers are never interleaved.
//
// Of the server section, the log level and the media listeners are applied
// by every apply (below); every other key of it stays as the process
// started with it, and the keys that differ from the section in force are
// reported as restart_required until it restarts.
//
// # The log level and the media listeners
//
// server.log.level is the level of a slog.LevelVar that every logger of the
// process shares: an apply that succeeds sets it, so the next line is
// judged by the new level. The format is the handler's, made once.
//
// The media listeners are six units, each started from the keys beside it,
// and replaced whole when one of those keys changes:
//
//	http    server.http.listen
//	https   server.http.tls_listen
//	rtmp    server.rtmp.listen, app
//	rtmps   server.rtmp.tls_listen, app
//	rtsp    server.rtsp.listen, tls_listen, app, udp, srtp (one play server,
//	        one UDP pair: its two listeners are one unit)
//	srt     server.srt.listen, app, latency_ms
//
// The units in force and the section they were started from are one
// immutable snapshot behind an atomic pointer (Server.live), which Addrs,
// Endpoints, the metrics and the auto-publish apps read without a lock.
// Only an apply, under cfg, replaces it.
//
// What stays restart_required, and why: server.api.* (an edit must never
// cost the operator the API that makes it, and its handler is built once);
// server.tls.cert_file and key_file (the certificate store is opened once;
// their content is live); a tls_listen of http, rtmp or rtsp, and
// rtsp.srtp, in a process that started without server.tls (there is no
// certificate to serve them with: with one they are live);
// server.transcoder.binary (asked for its encoders once, before the ports
// open); server.assets_dir (the store is opened once); server.log.format;
// webhooks.file_root and dvr.dir.
//
// An apply changes the listeners in four steps, each of which leaves the
// server whole when it fails:
//
//  1. prepare, before the streams are judged. Every unit whose keys changed
//     is started beside the one in force, bound but accepting nothing: the
//     HTTP servers are not served yet, an RTSP listener's Accept is held.
//     (An RTMP listener is the registry's, and takes connections from its
//     registration on: one that comes in before step 4 may still be ended
//     with the old listener's sessions, whose reason it then has, and
//     connects again. An RTMP unit whose address stays and whose app
//     changes registers the new app's play route on the listener it
//     already has.) An address that cannot be bound refuses the apply with
//     the key's name (config.Errors, a 422), and what this step started is
//     closed: nothing changed.
//  2. A unit whose port a unit this same apply closes or replaces holds
//     (an option of the same address, as srt.latency_ms or rtsp.srtp, or
//     an address that overlaps the old one, as a host name is taken to) is
//     not tried in step 1: it is put off. The addresses decide that, never
//     a bind: a UDP socket binds beside another of its port and would take
//     its datagrams. For the same reason the SRT unit is always put off,
//     wherever it moves: its socket would bind beside a stream's own SRT
//     listen input. With one put off, the manager first says whether it
//     would accept the streams (Manager.Judge, which changes nothing), so
//     that an apply the streams refuse closes no listener and takes no
//     datagram. Then the put-off units with nothing in their way are
//     started, and after them the others: the unit in the way is closed,
//     its sessions ended as in step 4, and the new one is started. When that
//     fails the old unit is started again on the address it had (it is
//     the listener in force again, though its sessions were ended) and
//     the apply is refused; when even that fails, the failure is the
//     server's (fail, as for a listener that fails after the start): it
//     never runs on without a listener it reports.
//  3. The manager takes the streams and the new listeners in one edit
//     (stream.Set.Listeners): every stream is judged against the listeners
//     after the edit, the ones it leaves untouched included, so an edit
//     that closes the last listener of an output a stream turns on, moves
//     the RTMPS listener from under an rtmps listen input, or binds an
//     address a stream listens on, is refused (422 or 409) unless it
//     changes that stream too. The file is written inside that edit's
//     commit. When the edit is refused, or the write fails, the new units
//     are closed and a unit that step 2 closed is started again.
//  4. commit, which cannot fail. The new snapshot is stored; the sessions
//     of each unit that left (players and publishers, by output and by
//     plain or TLS) are ended with the reason listener_closed
//     (sessions.Service.CloseListener), then the unit is stopped and
//     waited for; then the new units begin to accept. An HTTP unit closes
//     its listener, and is not waited for: a request that still runs on
//     it, or a connection that has sent none yet, has shutdownWait to
//     finish, beside the apply (draining; the server's stop waits for it),
//     so that no client of the old listener holds up the new one or cfg.
//     (A session that begins on the old listener after its sessions were
//     ended, on such a connection, ends with the reason of the server's
//     stop, shutdown.)
//
// No stream is touched by any of it. A publish:// input waits on its
// publish slot, not on a listener: its publisher is ended with the
// listener, and the one that comes back on the new address reaches the
// same slot, the stream running all the while. An HLS or DASH session
// belongs to no connection: it goes on when its player reaches the server
// on another listener, and is reaped as idle otherwise.
//
// Locks and goroutines. Every step runs under cfg, so two applies never
// interleave, and the stop takes cfg before it stops the units in force
// and refuses every later change (closed). Units are stopped outside the
// manager's edit lock, always: the stop of an RTMP, RTSP or SRT unit waits
// for the publishers it is handing to the auto-publish service, which may
// be waiting for that lock in StartRuntime. That is why step 2 asks the
// manager first rather than closing a unit inside the edit's commit. A
// unit owns its goroutines (an HTTP server's Serve loop, the RTSP serve
// loops, the SRT serve loop) and its stop waits for them; one whose loop
// ends without a stop fails the server (fail). The counters of a unit that
// left are kept (tally), so that a replaced server's series do not start
// again from zero.
//
// # The transcoder's encoders
//
// With a transcoder, New runs `ostranscoder -probe encoders` once, before
// any port opens, so a binary that does not answer delays the start by at
// most 10 s. The list goes to stream.Env.Encoders, and stream.Check refuses
// a rendition whose software encoder is not in it. A probe that fails is
// one warning, and no rendition is checked.
//
// # Assets
//
// New opens the one asset.Store of server.assets_dir; a reload never opens
// it again: server.assets_dir is applied at a restart only. An
// upload is read, checked and, for a font, probed by the transcoder
// (`ostranscoder -probe font FILE`, 10 s) without the apply mutex; then,
// under it, the streams that name the asset are refreshed, and a stream
// left stopped that names it is tried again by applying the text in force,
// which writes nothing. A delete takes the mutex for its reference check
// and its removal, so a stream edit that starts using the asset and the
// delete are in one order.
//
// # TLS
//
// With server.tls, New loads the one certificate (internal/certs) and each
// tls_listen opens a TLS listener beside its plain sibling, served by the
// same server: each http.Server serves both of its listeners (HTTP/1.1 only
// over TLS), the RTMP play server is registered on both addresses and the
// RTSP play server serves both listeners. A TLS handshake that fails is
// counted per listener and logged once at debug, never after the stop
// began; everything else net/http reports is logged at error, under the
// server's name ("media" or "api"). At the stop
// the raw connections of the HTTPS listeners are closed after shutdownWait,
// so a reader that takes nothing cannot hold it up with its close_notify.
//
// The certificate's content is live (R-S3): Run looks at its files every
// 30 s and reads them again when they changed, and SIGHUP and POST
// /api/v1/reload read them before they take cfg. New handshakes get the
// pair in force; a pair that does not load keeps the old one. The status's
// certificate and the openstreamer_tls_ series are asked of the store when
// they are read, never kept under cfg.
//
// # SRTP
//
// With server.rtsp.srtp (off by default; it needs server.rtsp.tls_listen)
// every session of the RTSPS listener carries SRTP and SRTCP, keyed by SDES
// inside TLS, over the interleaved channel and over UDP; the plain
// listener's never do. New logs it once at info, since a player that
// speaks only MIKEY cannot play those sessions. server.rtsp.udp binds one
// UDP pair, on the plain listener's host when it is on, else on the TLS
// listener's, and serves the plain listener's sessions and, with srtp, the
// RTSPS ones; without srtp an RTSPS UDP SETUP is 461. New waits for the
// pair after the first Serve it starts, whichever listener that is.
// /metrics counts the players' RTCP that was dropped as
// openstreamer_output_srtcp_dropped_total{output="rtsp"} with reason
// "auth", "replay" and "plain", only while the key is on. A change of the
// key replaces the RTSP unit, as a change of any of its keys does; in a
// process that started without server.tls it is restart_required.
//
// # Locks
//
// cfg serialises the writers. The readers never take it: the text in force
// and the status are one immutable snapshot behind an atomic pointer, and
// the users another, so a status request, a login and a scrape do not wait
// for an apply that waits for a rebuild. Stale is not in the snapshot: it is
// asked of the file at every ConfigStatus, under the File's own mutex.
//
// # SRT passphrase
//
// A stream's outputs.srt_passphrase is asked of the SRT callers of its
// served names: the SRT server's Secure option is Manager.SRT, which gives
// the hub and the passphrase from one reading of the stream's state and
// answers not-found while no manager is in force. A changed passphrase ends
// the stream's SRT sessions. /metrics counts the refusals as
// openstreamer_output_rejected_total{output="srt"} with reason "secret" (a
// missing or wrong passphrase) and "limited" (a peer refused unchecked after
// repeated wrong ones).
//
// # Events and webhooks
//
// New makes the event bus (internal/events) and the webhook service
// (internal/webhook), which start no goroutine there, so a New that fails
// leaves none. Once nothing can fail it applies the webhooks section, which
// starts the targets' workers, and publishes server.started before the
// streams load, so it precedes every stream.started. An apply that changed
// the text publishes config.applied (source api or file) after the streams'
// created, updated and deleted events, and applies the targets live; a
// changed webhooks.file_root is restart_required, and file targets keep
// writing inside the root the process started with. A failed reload
// publishes config.reload_failed, a new certificate tls.reloaded and a
// failed read of it tls.reload_failed, once per text; their error texts
// name the config file and the TLS files by role, never by host path.
// Run's stop (R-W16) publishes server.stopping first, stops the API and
// the streams, then the sessions service (below), then ends the bus,
// which hands what it holds to the service, then the service, whose
// targets get its ShutdownWait to send, and only then the output servers.
//
// # Play sessions and tokens
//
// New makes one sessions.Service (internal/sessions) right after the bus,
// before the output servers, and gives it to every output: the RTMP, RTSP
// and SRT play servers' Options.Sessions, httpts.HandlerWith, and the HLS
// and DASH files through gated, which the media mux registers every route
// of but HTTP-TS's, which gates itself (R-SE20); the API's
// Options.Sessions serves the session routes and the mint. Its stream
// lookup is Manager.PlayInfo, and timeshiftInfo for /dvr/ (below), each
// with the resolved stream's playback policy. The policies are compiled
// with the GeoIP DB (lookupOf) at New, and by every apply, whose commit
// swaps the set, the DB and the list the routes show together, after the
// file is written and before the streams take their new specs; a policy
// the text removes stays in the set, retired, until the next apply, so
// the streams that still name it are judged by its rules meanwhile. It
// publishes session.started and session.ended on the bus (an opt-in
// family). The sessions section is configured at New and at every apply
// that succeeds, live, and is never restart_required. A stream's status
// has its live sessions by output that is on, {} while it is stopped;
// /metrics has openstreamer_stream_sessions, the service's own families,
// and openstreamer_output_sessions and …_started_total for hls, dash and
// httpts from the service's counts, written here so that each family has
// one writer. A protected playlist the gate answers 500, as it cannot be
// served with its token safely, is logged at most once every 10 s with the
// reason and nothing of the request.
//
// Run runs the service's Run under a context of its own and, in the stop,
// ends it once the streams have stopped (every stream.stopped is
// published) and before the bus ends (R-SE18, step 2a): its last pass
// publishes session.ended with the reason shutdown for every session still
// open. The stop waits for it at most sessionsStopWait (2 s) and goes on
// without it.
//
// # Recordings
//
// With dvr.dir, New opens one dvr.Library (internal/dvr) before any
// listener (an error fails the start, "server: dvr: ", naming no path;
// CheckPaths has refused a dvr.dir inside another path already), gives it
// the streams that record (Configure, no I/O; a stream the lenient start
// skipped is not named, and its archive keeps its own limits) and hands it
// to the streams as stream.Env.DVR. Every apply that succeeds configures
// it again; a changed dvr.dir is restart_required, and the library keeps
// the directory it opened. The media mux serves /dvr/{stream}/{file}
// through gated with dvrTarget (a timeshift session of its own), and the
// library's handler serves a file only while dvrAllowed (the stream is in
// the config in force, running or not, records, and the file's output is
// on); without dvr.dir the route answers 404. The sessions service judges
// a /dvr/ request and session by timeshiftInfo, the config in force, so
// the archive of a stream that does not run plays under its play_auth.
// GET /api/v1/streams/{name}/dvr is Server.DVR. A dropped segment is
// published as recording.dropped (dvr.Options.OnDrop); the supervisors
// publish recording.started and recording.stopped. /metrics has the
// library's families. At the stop the library is told first (Stopping),
// so the streams' stops close their feeds with server_stopped; once the
// streams have stopped, its Run ends and it closes (at most 5 s), before
// the bus; the media server, stopped last, answers /dvr/ from what it knew.
//
// # The console, the live feed and CORS
//
// The API listener's handler is apiHandler (R-CN3): "/", "/console" and
// "/console/…" go to internal/console's handler, the embedded site (or
// Options.ConsoleSite in tests), and every other path to the API, whose
// wrapper (CORS, auth, the request counter and the log) is the only way in
// to an API route; the console is neither counted nor logged by it, and is
// never on the media listener. With server.api.console false the console's
// paths are the API's, so they answer as any unknown path, and a ".." path
// resolves as the API resolves any; like every server.api key, a change is
// restart_required. New makes one eventfeed.Feed, the bus's
// second handler after the webhook service (handleEvent), hands it to the
// API through feedAdapter (ErrFull is api.ErrFeedFull, the reset frame is
// {"", "reset", "{}"}) and registers its series. Run closes it right before
// the API's shutdown, so every open /api/v1/events response ends at once
// rather than at shutdownWait. It closes after server.stopping is published
// but does not wait for the bus to hand it on, so a feed usually ends
// without that frame. A subscription asked for in the stop window, once the
// feed has closed and before the listener has, is a 503 "the event feed is
// unavailable" with no Retry-After. server.api.cors is resolved at New and
// handed to the API (corsOptions); like every server.api key, a change is
// restart_required.
//
// # The documentation
//
// apiHandler routes "/docs" and "/docs/…" (isDocsPath, on the path as
// received) to docsite.Handler, after the console's paths and before the
// API's wrapper (R-DC8): the documentation is on both API listeners, never
// on the media listener, and is neither counted nor logged, asks for no
// login and sends no CORS header. The handler answers "/docs" with a 301 to
// "/docs/", a page by its directory URL, a page's URL without its slash
// with a 301 to it, and anything else under "/docs/", a ".." path included,
// with the site's 404 page; it takes GET and HEAD only, and sends the
// console's headers with a stricter Content-Security-Policy (docsite.CSP).
// The site is Options.DocsSite's, by default buildDocs: the sources
// embedded in package docs, built in memory by docsite.Build in embedded
// mode with the API's OpenAPI document as reference/openapi.json, and with
// no version, since the pages are read without a login. It is built once,
// on the goroutine of the first request that needs a file of it, so the
// docs start no goroutine; a build that fails is a 503 "the documentation
// could not be built" for the rest of the process, and nothing is logged.
//
// server.api.docs is the docs' switch, as server.api.console is the
// console's, and the two are independent (R-DC12). With it false, "/docs"
// and every path under it are the API's: they answer as any unknown path, a
// ".." path resolves as the API resolves any, none of the docs' headers is
// sent, and the site is never built. With both switches false apiHandler
// is the API's handler itself. Like every server.api key, a change is
// restart_required: the key is read once, from the section the process
// started with.
//
// # Goroutines
//
// New starts the RTSP and the SRT server's accept loops, the RTMP
// registry's listener, the webhook targets' workers and, through
// Manager.LoadSet, one supervisor per stream.
// With an RTSPS listener New also starts the RTSP server's ServeTLS loop,
// stopped and waited for with its Serve loop. Run starts the API server's
// Serve loop and, with a TLS listener, its ServeTLS loop, lets the media
// HTTP servers that New bound serve (each listener has a server and a loop
// of its own), the manager's Run, the bus's, the webhook service's and the
// sessions service's Run, with dvr.dir the library's Run and, with
// server.tls, the certificate's watch,
// and stops and waits for all of them, New's included, and those of the
// units an apply started since, before it returns (the sessions service's
// for at most sessionsStopWait): a Server that New returned must be Run,
// once.
package server
