# M6.5: Templates and Auto-publish Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A stream may name a template and inherit every module it does not write; a publisher that pushes to `<prefix>/<name>` over RTMP/RTMPS, SRT or RTSP RECORD, with a valid publish token, gets a runtime stream built from the prefix's template, which lives in memory only and ends 30 s after its publisher has gone.

**Architecture:**
- **One inheritance rule, applied on a copy at read time** (`spec.Resolve`). The config file, `GET /api/v1/streams` and every ETag keep the raw record; the manager runs, diffs and reports the resolved one. Templates are a config section (`templates`), edited through `/api/v1/config` like every section.
- **`internal/spec` gets the module shape the rule needs:** every module is a pointer (absent = inherit), each has an "off" value a stream can write, and `transcode` splits into the two units `transcode.video` and `transcode.audio`; `watermark` becomes a top-level module (Task 1, a mechanical schema change).
- **`publish://` is a new input:** "the publisher of this stream's name on the server's shared listeners". `internal/publish` is a process-wide rendezvous of named slots: the protocol servers offer publishers (an RTMP conn, an SRT conn carrying TS, an RTSP record session), the `publish://` reader takes them.
- **`internal/autopublish` decides every push:** it maps `<P>/<name>` to a stream (configured, runtime, or a runtime stream to create), asks the sessions service for the publish token, creates the runtime stream through the manager, opens a publish session and hands the publisher to the slot. It reaps idle runtime streams.
- **The three protocol servers each get one hook:** `rtmpsrv` a per-listener publish resolver (the publish twin of `PlayGate`, asked in `reserve`), `srtout` a publish handler for `m=publish` stream IDs on the shared SRT listener, `pkg/rtsp` ANNOUNCE/SETUP(record)/RECORD with `Authorize` asked for `ANNOUNCE` and an optional `Recorder` handler.
- **Publishers are sessions** (direction `publish`) in M6.4's service: listed, kicked, held, ended at their token's expiry, announced by `session.started`/`session.ended` with a `direction` field.

**Tech Stack:** Go 1.26, stdlib; pion/rtp, pion/sdp, datarhei/gosrt, go.yaml.in/yaml/v3 as today. Peers: ffmpeg 8 on the host; ffmpeg 6.1, GStreamer 1.24 (and VLC 3.0.20 where it can publish) in `make test-ci-peers`.

**Spec:**
- `docs/REBUILD_PLAN.md`: the M6 row (line ~938), §3 (architecture, invariants), the Backlog, and the hand-overs of M6.1 ("VOD name may not be an input scheme"), M6.3 ("M6.5 publishes its runtime streams' and publishes' events") and M6.4 (publish tokens).
- `docs/superpowers/plans/2026-11-29-m6-split.md`: the M6.5 row and the seams.
- `docs/superpowers/plans/2026-11-29-m6-4-sessions.md`, "Hand-over: M6.2, M6.5 and M6b" (R-SE17, R-SE2, R-SE5, R-SE8, R-SE11).
- `docs/superpowers/plans/2026-11-29-m6-2-dvr.md` (on `m6.2/impl`, merged before this plan, X11): `spec.Stream.DVR`, R-DV6 (the archive outlives its stream), R-DV15 (who may play), and the user's amendment of the timeline (no gap reasons; `oldest`, `newest`, `gaps`).
- `docs/superpowers/plans/2026-11-29-m6-cross-rulings.md` (X1–X12). This plan adds **X13** (below), which the controller copies there.
- The user's proposal for template inheritance (via the controller, 2026-12-01): direction, recorded below as R-TP2 with the rulings it needed.
- v1, for behaviour only, never for code: `internal/domain/template.go` (`ResolveStream`, prefixes, `TemplateAcceptsPush`), `internal/autopublish` (matcher, `ResolveOrCreate`, the 30 s idle reaper), `publish://` inputs, `internal/mediaauth`.

---

## X13 (cross-ruling, for the cross-rulings doc)

- **X13 (M6.5, from the user's proposal) Template inheritance.** A stream names at most one template (`template: <name>`); templates do not chain. Resolution is a pure function on a copy (`spec.Resolve`), done at read time; the store, `GET /api/v1/streams` and ETags keep the raw record, and nothing ever persists or returns the merged form except `GET /api/v1/streams/{name}/resolved`. The stream inherits **every module** of its template, `dvr` included. A module is an **override unit**: a unit the stream writes replaces the template's whole unit; a unit it omits comes from the template. The units are `inputs`, `layout`, `audio_language`, `transcode.video`, `transcode.audio`, `watermark`, `thumbnail`, `dvr`, `outputs` (with `push` inside it). Disabling an inherited unit is writing its off value: `dvr: {}` (or `{retention_hours: 0}`), `thumbnail: {}` (`interval_sec: 0`), `watermark: {}`, `transcode: {video: {copy: true}}`, `transcode: {audio: {copy: true}}`, `audio_language: ""`, `layout: [video, audio]`, `outputs: {}`. A list (`inputs`, `layout`) is written when it is non-empty: an empty list is the same as an absent one. `inputs` has no off value. **Two protection fields are sticky** and are the only field-level exceptions: the resolved `outputs.play_auth` is the stream's OR the template's, and a resolved `outputs.srt_passphrase` that is empty while SRT is served takes the template's. `name`, `disabled` and `template` are the stream's own. Every M6 module that adds a stream field adds it as a unit here (or says why not).

---

## Rulings (R-TP)

Each ruling ends with what it costs if it is wrong.

- **R-TP1 (scope and exit criterion).** M6.5 is done when:
  1. a stream with `template: t` runs with t's modules except those it writes, a template edit reaches every running stream that inherits from it with the smallest change (`outputs`, `live` or `rebuild`, as for a direct edit of the resolved document), and the config file and `GET /api/v1/streams` still hold and show the raw record;
  2. every off value of X13 round-trips: written through `PUT /api/v1/streams/{name}`, stored by `config.SetStream`, read back by `GET`, it turns the inherited unit off, and absent it inherits again;
  3. ffmpeg (8 and 6.1) and GStreamer 1.24 publishing to `<prefix>/<name>?token=T` over RTMP, RTMPS, SRT (both stream-ID forms) and RTSP RECORD (TCP; UDP on the plain listener) each create a runtime stream `<name>` that plays on every output its template serves, within 10 s of the publisher's start;
  4. a push with no token, a bad, expired, play-action or other-stream token, to an unknown path, or to a name a configured stream holds without `publish://`, is refused, creates nothing, and leaves no log line, no event and no metric label holding the path or the token;
  5. the runtime stream is never written to the config file, appears in `GET /api/v1/streams`' `runtime` list, `/status`, `/resolved`, `openstreamer_stream_sessions` and `GET /api/v1/sessions` (its publisher as a `publish` session), ends 30 s (±5 s) after its publisher stopped sending, and comes back on the next push;
  6. kicking the publish session disconnects the publisher on every protocol and refuses it for 60 s; its token's expiry ends it within 2 s;
  7. a configured stream with a `publish://` input takes a publisher at `<app>/<name>` on each protocol, with a token;
  8. with no `templates` section, no `template` key and no `publish://` input, every test that exists when Task 1 starts passes after the schema edits of Task 1 (frozen behaviour), and every playlist, manifest and segment is byte-identical.
  - *If wrong:* a criterion is added; nothing built is undone.
- **R-TP2 (the inheritance model; X13; the user's proposal, ruled).** As X13. The rulings it needed:
  - **Units.** `inputs`, `layout`, `audio_language`, `transcode.video`, `transcode.audio`, `watermark`, `thumbnail`, `dvr`, `outputs`. Every pointer unit is written when it is non-nil; every list unit when non-empty.
  - **`inputs` and `renditions` are never merged by index or key**: a stream that writes `inputs` replaces the whole list; `renditions` live inside `transcode.video` and go with it. *Why:* a merge by index would make a reordering in the template change which source a stream reads.
  - **`outputs` is one unit, `push` included.** A stream that writes `outputs` replaces the template's switches, its pushes and its passphrase, except for the two sticky fields. *Why:* the off value of a push list must exist (`outputs: {hls: true}` drops the template's pushes), and a list field of its own would have none.
  - **Sticky protection.** Resolved `play_auth` = stream's OR template's; resolved `srt_passphrase` = stream's, else the template's when the resolved `outputs.srt` is on. A stream cannot drop a template's protection except by naming another template. *Why:* writing `outputs: {hls: true}` must not silently publish a protected template's stream. *Cost:* one public stream of a protected template needs its own template.
  - **No chains, one template.** A template has no `template` key. *Why:* resolution stays one step and its errors name one place.
  - **Validation.** A template is checked for shape only (each field's own rules, as a stream's fields are checked); the cross-field rules (inputs 1 to 8, the watermark needs a ladder, encoded audio needs renditions, `play_auth` needs a secret, …) are checked on every **resolved** stream, configured or runtime. A template with `prefixes` is also checked by resolving a probe runtime stream from it (R-TP5).
  - *If wrong (a unit should be finer):* a unit splits into two in `Resolve` and X13; documents stay valid.
- **R-TP3 (the module shape; Task 1).** `internal/spec` changes so that each unit can be absent and can be off. These are schema changes; v2 is unreleased (v1 is uninstalled, M7 not reached), so the config keeps `version: 1` and no migration is written; the README lists them.

  ```yaml
  # before (HEAD)                       # after
  transcode:                            transcode:
    renditions: [...]                     video:                # unit; off: {copy: true}
    audio: {bitrate_kbps: 128}              renditions: [...]   # or copy: true
    watermark: {text: "x"}                audio:                # unit; off: {copy: true}
                                            bitrate_kbps: 128
                                        watermark: {text: "x"}  # top-level unit; off: {}
  thumbnail: {}      # on, defaults     thumbnail: {interval_sec: 10}   # 0 or absent interval: off
  audio_language: vi                    audio_language: vi      # "" written: not declared (off)
  outputs: {...}     # always present   outputs: {...}          # absent: inherit; {}: nothing served
  ```

  - `Transcode{Video *Video; Audio *Audio}`; `Video{Copy bool; Renditions []Rendition}`, exactly one of the two; `Audio` as today (copy, or the encode fields). A resolved stream has a ladder iff `Video` has renditions; with a ladder and no `Audio`, audio is encoded with today's defaults (HEAD's behaviour for `transcode` without `audio`). Encoded audio without renditions is refused: `transcode.audio: encoding audio needs transcode.video renditions; add a copy rendition to keep the source video`. A resolved `transcode` whose video and audio are both copy or absent is no ladder (no transcoder runs).
  - `Stream.Watermark *Watermark`: `{}` (neither text nor image, nothing else set) is off; one that draws needs a ladder (`watermark: needs transcode.video renditions`).
  - `Thumbnail`: on iff `interval_sec > 0`. *Why:* `thumbnail: {}` had no off form; this is DVR's `0 = off` (X3's style).
  - `AudioLanguage *string`; `""` and nil both mean "not declared" once resolved; `Stream.Language() string` reads it.
  - `Outputs *Outputs` with `omitempty`; a resolved stream always has a non-nil `Outputs` (`Resolve` fills `&Outputs{}`); `Stream.Out() Outputs` reads a raw one safely. `inputs` gains `omitempty`.
  - `Stream.Ladder() []Rendition` replaces every `sp.Transcode != nil` test; `Served()` and `Assets()` use it and `Watermark`.
  - *Cost:* every config and test text with the old shape is rewritten in Task 1 (mechanical). *If wrong:* a reader of the old shape is a YAML pre-pass; nobody has a v2 config in production.
- **R-TP4 (raw and resolved).**
  - `spec.Resolve(s Stream, t *Template) Stream` is pure and returns a deep copy; `t == nil` returns a copy of `s` with `Outputs` filled. The resolved copy keeps `Template` (for display).
  - **What sees which.** Raw: the config file and `config.SetStream`, `GET /api/v1/streams` and `/{name}`, the ETag, `If-Match`, `spec.Stream.Unmask`, the "unchanged" test of `PutStream`. Resolved: the manager (runs, judges, diffs, reports), `/status`, `/resolved`, the outputs, the sessions lookup, metrics, assets in use, DVR.
  - **Two normal forms.** `normal()` (ETag, `Same`) keeps the presence of every unit: `dvr: {}` and no `dvr` differ, so their ETags differ and a `PUT` that turns DVR off is not "unchanged". `Diff` folds off values before comparing (no DVR = `dvr: {}`, no thumbnail = `thumbnail: {}`, no watermark = `watermark: {}`, no language = `""`, both-copy transcode = none) and ignores `Template`; it is only ever called on resolved documents. M6.2's rule "no DVR and a DVR that sets nothing are equal" holds in `Diff`, no longer in `normal`.
  - `spec.Stream.Same(o) bool` is `reflect.DeepEqual` of the two `normal()` forms. `server.PutStream` uses it where it used `spec.Diff(cur, sp) != ChangeNone`.
  - **Manager.** It holds both per stream (`entry.raw`, `entry.sp`); `Get`/`List` return raw config streams (unchanged meaning, so the API is unchanged); `Resolved`, `Effective`, `Status` give resolved ones, runtime streams included.
  - **`GET /api/v1/streams/{name}/resolved`** (viewer): the resolved document, `Redacted()`, for a configured or a runtime stream; 404 otherwise. No ETag (it is no stored document).
  - *If wrong:* the manager is the only consumer of the resolved form; moving resolution elsewhere is local.
- **R-TP5 (the `templates` section).**

  ```yaml
  templates:
    - name: cams                 # spec.ValidName; unique among templates (may equal a stream name)
      prefixes: [cams]           # auto-publish paths (R-TP8); optional
      max_streams: 50            # runtime streams of this template at once; 0 or absent: no own cap (R-TP10)
      inputs: [{url: "publish://"}]
      transcode: {video: {renditions: [...]}}
      outputs: {hls: true, dash: true, play_auth: true}
      dvr: {retention_hours: 24, max_size_mb: 4096}
      # and layout, audio_language, watermark, thumbnail
  ```

  - `spec.Template` has the units of a stream plus `Name`, `Prefixes`, `MaxStreams`; no `disabled`, no `template`. At most `MaxTemplates = 100`; `MaxPrefixes = 8` per template; `max_streams` 0 to `spec.MaxStreams`.
  - **A template with `prefixes`** must hold exactly one `publish://` input and no listen input (an `rtmp(s)://…?mode=listen`, an `srt://…?mode=listener`, a `udp://` listen): `templates[0] (cams).inputs[1]: a template with prefixes cannot hold a listen input: every runtime stream would claim it`. And a probe runtime stream `Resolve(Stream{Name: "probe", Template: name}, &t)` must pass `Validate`: `templates[0] (cams): a runtime stream of it would be invalid: <the field's error>`. So a runtime stream's document is valid by construction; what only the manager can judge (`stream.Check` against the VOD mounts, claims) is judged by `StartRuntime`, and a refusal there is counted `failed` (R-TP18). It also needs `sessions.token_secret`: `templates[0] (cams).prefixes: needs sessions.token_secret`.
  - **A stream's `template`** must name a template of the same config: `streams[3] (cam): template: no template named "camz"`. Removing a template that streams name is refused (422) for the same reason; the error names each stream.
  - **Lenient start (R-D4's rule extended).** A template that fails its checks is left out and reported (`templates[1] (cams): …`), and every stream naming it is left out and reported (`streams[3] (cam): template: cams was left out`). Strict `Parse` reports both.
  - **Secrets.** `config.Mask` already masks the document by key and URL rules, so templates are masked with no change. `config.Unmask` gains one resolver, `resolveTemplates`: masks in a template entry resolve against the stored template of the same name exactly as a stream entry's do (`resolve`, parametrised by the entry-reference prefix `templates`), and are refused as `templates[0] (cams).outputs.push[0].url: …` (X6a: one resolver appended, no new secret key).
  - **Assets.** A template that names an asset blocks its delete like a stream does: `AssetInUseError` gains `Templates []string`; `RefreshAsset` reaches the resolved streams (runtime included) that use it.
  - No CRUD route: the section is edited through `/api/v1/config` (brief: one YAML file, whole-config edits).
  - *If wrong (a CRUD route):* additive, beside the config editor.
- **R-TP6 (template edits).** An apply resolves every stream against the templates of the new text; the manager plans by `spec.Diff(oldResolved, newResolved)`, so a template edit produces, per inheriting stream, the outcome a direct edit of the resolved document would (`outputs`, `live`, `rebuild`, `unchanged`), with its `stream.updated` event, and `ApplyResult.Streams` lists every stream it touched. A runtime stream is re-resolved the same way (R-TP10). A stream whose `template` key changes to another template is the same: the difference of the resolved documents decides.
  - *Cost:* one template edit can rebuild many streams at once; the operator sees each in the outcome list. *If wrong:* staggering is a manager option.
- **R-TP7 (`publish://`).** An input URL that is exactly `publish://`: no host, path, query or userinfo; scheme in lower case. It reads the publisher of its stream's name from the server's shared listeners (R-TP8), whichever protocol it arrives on, and is passive and live as an RTMP listen input is (`timeout_sec` is its start budget; `program`, `pids`, `headers` are refused: `inputs[0]: publish:// takes no program, pids or headers`). At most one per stream (`inputs[1].url: publish:// is repeated`). A resolved stream with one needs `sessions.token_secret` (`inputs[0].url: publish:// needs sessions.token_secret`). `publish` joins `vod.Reserved` (a VOD mount may no longer be named `publish`, M6.1's R-V3) and `redact.NetworkScheme` does not change (the URL holds nothing to hide). It claims nothing in `stream.Check`: stream names are unique.
  - The reader keeps its slot across publishers as `rtmpListen` keeps its path: a publisher that ends is followed by the next one with a discontinuity (a new session, `SessionStart`), a newer publisher takes over one that sent nothing for 2 s (`publish.TakeoverIdle`), and the input fails (for failover) only when no publisher sends for its start budget.
  - *If wrong (options on it):* one more case in `checkOptions`.
- **R-TP8 (publish paths and names).** Every protocol names what it publishes as a path `<P>/<name>` (RTMP: `rtmp.NormalizePath(app, stream)`; SRT: the stream ID's resource; RTSP: the ANNOUNCE URL's path), the query cut off first.
  - `name` is the last segment and must be `spec.ValidName`; `P` is the rest. `P` is either the protocol's app (`server.rtmp.app`, `server.srt.app`, `server.rtsp.app`; default `live`) or a template prefix.
  - **Resolution order:** (1) RTMP only: an exact publish route of an `rtmp(s)://…?mode=listen` input wins, unchanged (its path is a secret key). (2) A stream `name` exists (configured, enabled or not, or runtime): it is reached when its resolved inputs hold `publish://` and `P` is the protocol's app or a prefix of the stream's own template (the raw `template` of a configured stream, the template of a runtime stream); otherwise refused (`taken`). (3) No stream `name`, `P` a prefix of template t: a runtime stream `name` of t is created (R-TP10). (4) Anything else: refused (`unknown`).
  - **Prefixes:** 1 to 4 segments, each `spec.ValidName`, joined by `/`, at most 255 bytes; no prefix equals or is a segment-prefix of another, across all templates (`cams` and `cams/hd` overlap; `cams` and `camsx` do not); a prefix may equal a protocol's app. Matching is exact and case-sensitive.
  - A disabled configured stream with `publish://` refuses its publishers (`taken`): it has no reader.
  - **Nothing logs a publish path.** A path may be a secret RTMP key typed wrong; it appears in no log, error, event or metric label. Once resolved, only the stream name is shown.
  - *Why the last segment and not the whole path:* stream names are flat (`/live/<name>/…` on every output); a token is per name, so two templates cannot make the same name collide unnoticed: the second push is refused while the first lives. *Cost:* two templates cannot both have a live `cam1` at once. *If wrong:* the name becomes the path joined by `-`, one function (`nameOf`).
- **R-TP9 (publish tokens; M6.4's R-SE17).** Every publish to a `publish://` slot needs a token: `token.Publish`, its stream the resolved stream name, verified by `sessions.Service.AuthorizePublish` with the secret in force. No open publish (v1's templates without `stream_key` were open; Open question 3).
  - Carrier: the `token` query (`sessions.TokenOf`), as R-SE5: RTMP `rtmp://h/cams/cam1?token=T` (the query on the app or the stream key; OBS: server `rtmp://h/cams`, key `cam1?token=T`), SRT `#!::r=cams/cam1?token=T,m=publish` or `publish:cams/cam1?token=T`, RTSP `rtsp://h/cams/cam1?token=T` on ANNOUNCE.
  - Refusals: no token `missing`, bad MAC/format/no secret `invalid`, expired `expired`, kicked within 60 s `held`; a play token is `invalid` (the action is in the MAC). Each counted in `openstreamer_publish_refused_total{protocol,reason}` and answered with the protocol's "not available" (RTMP `NetStream.Publish.BadName`, the same as an unknown key), SRT `REJX_UNAUTHORIZED` (1401), RTSP `403`. An unknown path or a taken name is refused the same way before the token is looked at, counted as `unknown` or `taken` (SRT: `REJ_RESOURCE`, RTSP `404`).
  - **Expiry ends the publisher** within 2 s, as R-SE11 ends a player; a new secret ends every publisher whose token it no longer verifies (`auth`). `openstreamer sign-token --action publish` mints any lifetime; the mint route mints publish tokens too (R-TP16).
  - *Cost:* a camera needs a long-lived token. *If wrong (check at connect only):* one clause of the sweep.
- **R-TP10 (runtime streams).**
  - **Created** by R-TP8 (3), after the token verified: raw `Stream{Name: name, Template: t}`, resolved from t. Refused when the set already holds `spec.MaxStreams` streams, configured and runtime together, or t already has `max_streams` runtime streams (`limit`). Two publishers racing on one new name create one stream; the second meets a busy slot.
  - **Memory only.** Never in the config text, `config.SetStream`, `GET /api/v1/streams`' `streams` list or the store; they are lost at restart (the publisher reconnects and makes it again).
  - **Ends** (`Manager.StopRuntime`) when (a) its slot has had no media for `IdleTimeout = 30 s` (checked every 5 s; the publisher gone or silent): reason `idle`; (b) a config apply adds a configured stream of the same name: `replaced` (the configured stream wins; its own `publish://`, if any, takes the reconnecting publisher); (c) an apply removes t, or leaves t without prefixes or without `publish://`: `template_removed`. A t that changes otherwise re-resolves the stream (R-TP6). A new `max_streams` below the count ends nothing.
  - **Shutdown** stops runtime streams with every other stream (no `stream.deleted`).
  - **Events.** `stream.created` with `runtime: true, template: t` (published by the manager's runtime path, which bypasses `apply`); `stream.started`/`stopped` from its supervisor as for any stream; `stream.deleted` with `runtime: true, reason`. A config stream's `stream.deleted` data stays `{}` (both fields `omitempty`).
  - *If wrong (idle 30 s):* `IdleTimeout` becomes a template key.
- **R-TP11 (RTMP/RTMPS).** `rtmpsrv.Registry.RegisterResolver(addr, r PublishResolver)` attaches one resolver to the listener already open on `addr` (it never opens one: `ErrNoListener`; a second: `ErrResolverSet`). `reserve`, when no exact route matches, asks `r.Resolve(path, query, remote, secure)` outside every lock; it returns an ephemeral `PublishSink` (its `Busy` is the slot's; its `Offer` hands the conn to `autopublish`) or refuses with the same `errStreamNotAvailable` and `rejectedUnknown` count as an unknown path. The server registers the resolver on `server.rtmp.listen` and `server.rtmp.tls_listen` after their play handlers. Without either, RTMP takes no auto-publish.
  - The pre-publish caps of the listener apply before the resolver is asked; nothing else changes for exact routes or players. `admit`'s "a play of a publish path" check stays exact-route only: a runtime stream's path is played under the play app like any stream.
  - *If wrong:* the resolver is one `if` in `reserve`.
- **R-TP12 (SRT).** The shared SRT listener is `server.srt.listen` (the players' listener; one port). A stream ID asks to publish in two forms: the access-control form with `m=publish` (`#!::r=cams/cam1?token=T,m=publish`) and the plain `publish:<P>/<name>[?query]` (MediaMTX's spelling, the M6 row's example). Every other form stays a play request, as at HEAD. `srtout.Options.Publish`, when set, receives the request with its resource and query and owns it from then on: `srtout` counts nothing for it and applies none of its player caps. Without it, a publish request is refused as at HEAD (`REJ_RESOURCE`, `RejectedMode`).
  - **Unencrypted only.** An encrypted publish request is refused (`REJ_RESOURCE`, counted `encrypted`); a publish passphrase is the Backlog's. The token travels in clear, as on plain RTMP. `server.srt.latency_ms` applies.
  - The accepted connection's bytes are MPEG-TS, read by the `publish://` reader through `ingest`'s TS reader.
  - *If wrong (a separate port):* `server.srt.publish_listen` is one listener more with the same handler.
- **R-TP13 (RTSP RECORD).** `pkg/rtsp`'s server learns ANNOUNCE, `SETUP` with `mode=record`, and RECORD:
  - `ANNOUNCE` with an `application/sdp` body (parsed by `ParseSDP`, the URL without its query as base, at most 16 media, the body limit of `Limits`) is asked of `Authorize` with `Method: "ANNOUNCE"` (M6.4's hook; R-SE8's hint) before anything is kept. A refusal is `403`, or `404` when the hook's returned grant implements `RecordRefusal` with `Status() == 404` (an unknown path or a taken name, R-TP9). Without a `Recorder` handler, ANNOUNCE stays `405` as at HEAD.
  - `SETUP` of an announced connection with `mode=record` (or `mode="RECORD"`, any case) creates a record session on the announced path; its URL may carry the query again or none (Task 0's P1 decides which forms the peers send; both are accepted: the grant is the ANNOUNCE's, never asked again). A record session takes `RTP/AVP/TCP` (interleaved, any listener) and `RTP/AVP` UDP (plain listener with `server.rtsp.udp` only); `RTP/SAVP` and UDP on RTSPS are `461`.
  - `RECORD` answers 200 and calls `Recorder.Record(ctx, s)` in its own goroutine; `s.ReadPacket(ctx)` yields `rtsp.Packet` (the client's type: track, RTP or RTCP, arrival) from a queue of 1024 packets, dropping (counted `RecordDropped`) when full. Over UDP, the server's pair accepts a record session's packets only from the client address and ports its `SETUP` gave. A record session ends on `TEARDOWN`, the connection's close, `SessionTimeout` without packets (UDP), or `Record` returning.
  - One `ANNOUNCE` per connection; a second, or `PLAY` on a record session, is `455`. Record sessions count in the listener's session caps.
  - *If wrong (SRTP record):* RTP/SAVP is the decrypt side of M5c2b's contexts, added later.
- **R-TP14 (`internal/publish`, the slots).** A `Registry` of slots by stream name. The `publish://` reader `Attach`es its stream's slot (one reader per name: `ErrAttached`) and takes publishers with `Next`; the protocol side `Offer`s. A slot without a reader parks one publisher for at most `ParkTimeout = 5 s` (a stream being created or restarting) and then closes it (`ErrNoReader`). `Busy(name, now)` is true while the slot's current publisher sent within `TakeoverIdle = 2 s`; a newer publisher otherwise replaces it (the older is closed). The reader stamps the slot with every frame's arrival (`Slot.Media`, one atomic store), and `LastMedia` serves the reaper. A slot with neither reader nor publisher is removed.
  - *If wrong:* the registry is the only rendezvous; its constants are three.
- **R-TP15 (publish sessions; M6.4's hand-over).** A publisher is a session record with `direction: "publish"` (and every play record gains `direction: "play"`), `output` its protocol (`rtmp`, `srt`, `rtsp`), `remote`, `secure`, `token_id`, `token_expires_at`, `bytes` (what the publisher sent: FLV tag payloads, TS bytes, RTP packets).
  - `AuthorizePublish` is the gate (token, hold), `OpenPublish(g, kick)` the record; the sweep ends publish sessions at the token's expiry (`token_expired`) and when the secret in force no longer verifies them (`auth`); a kick ends the publisher (the kick func closes it) and holds (stream, protocol, IP, token tag) for 60 s, R-SE10's hold with the direction in its key.
  - They are not in a stream's play counts (`sessions` in the status, `openstreamer_stream_sessions`); `openstreamer_publish_sessions{protocol}` and `…_started_total{protocol}` count them. `GET /api/v1/sessions` gains the filter `direction`.
  - `session.started`/`session.ended` gain `direction` (plain; M6.4's hand-over: reuse the two kinds). Publish sessions are not rate-limited (one per stream at most).
  - **Per-name state is pruned** (M6.4's note): `Service.Forget(stream)` drops a stream's counts and its served names' state once no session of it is open; the server calls it for every name an apply deletes and every runtime stream that ends. So churning runtime names leaves nothing behind.
  - *If wrong (not listed):* the records are additive; the gate stays.
- **R-TP16 (the API).**
  - `GET /api/v1/streams` gains a key: `{"streams": [...raw, as today], "runtime": [{"name", "template", "since"}]}`, by name.
  - `GET /api/v1/streams/{name}` and its ETag stay the config's raw record; a runtime name is 404 there (it has no document; `/status` and `/resolved` show it).
  - `/status` gains `template` (the raw `template`, or the runtime stream's) and `runtime` (`omitempty`). `/resolved`: R-TP4.
  - `PUT /api/v1/streams/{name}` of a runtime name creates the configured stream (`created`); the runtime stream ends `replaced`.
  - `DELETE /api/v1/streams/{name}` of a runtime name is `409` `runtime_stream`, "a runtime stream is not in the config; kick its publisher (DELETE /api/v1/sessions/{id})".
  - **The mint route (M6.4's X1) mints publish tokens:** body `action`, `"play"` (default) or `"publish"`, else 400. A name is minted for when the config has it, a runtime stream has it, or (both actions) any template has `prefixes` (a runtime stream of that name may come); else 404 as today. The `token` role's `streams` allowlist limits both actions.
  - The OpenAPI document gains `/resolved`, `Template`, the new stream shape (R-TP3), `runtime` in the list, the status fields, `direction` in `Session` and the mint body's `action`.
  - *If wrong:* each is additive.
- **R-TP17 (DVR for runtime streams; M6.2's hand-over).** Allowed: a runtime stream whose resolved `dvr.retention_hours` is above 0 records like any stream, into `<dvr.dir>/<name>/` (R-DV6). Its recording outlives it and ages out by the limits it was recorded under; while no stream of that name exists, `/dvr/<name>/` is 404 (R-DV15 asks for a stream in force: M6.5 makes that lookup `Manager().Resolved`, which holds runtime streams) and `GET /api/v1/streams/{name}/dvr` is 404; a later stream of that name, runtime or configured, appends to it and the time between is a gap. `Library.Configure` is called with the effective set (runtime included) after every apply and every runtime start and end.
  - *Cost:* token holders can fill a disk up to `max_streams` × the template's `dvr.max_size_mb`; the README says to set both on a recording template. *If wrong (forbidden):* one rule in the probe check of R-TP5.
- **R-TP18 (metrics).** `openstreamer_runtime_streams{template}` (gauge), `openstreamer_runtime_streams_created_total{template}`, `openstreamer_runtime_streams_ended_total{template,reason}` (`idle`, `replaced`, `template_removed`), `openstreamer_publish_refused_total{protocol,reason}` (`unknown`, `taken`, `busy`, `limit`, `failed`, `missing`, `invalid`, `expired`, `held`, `encrypted`, `no_reader`), `openstreamer_publish_sessions{protocol}`, `openstreamer_publish_sessions_started_total{protocol}`. A template label is a config template name (bounded by `MaxTemplates`; a removed one's series stays until restart). No label holds a path, a name of a refused publish, an address or a token.
- **R-TP19 (security, the user's rule).** No host path, secret, key or token in any log, metric, error, status, event or response; a 422 may echo only a value the operator wrote in the config. In particular: a refused publish logs nothing; the publish path appears nowhere before it resolves to a stream name; `autopublish.Request`, `Ticket` and every publisher type format as their protocol and stream name only (`String`, `Format`, `LogValue`, `MarshalText`, as `sessions.Request`); an RTSP record session keeps no query (the ANNOUNCE URL is stored without it, as R-SE8 stores track URLs); `ParseSDP`'s errors on an announced body quote nothing of it.
- **R-TP20 (failover with `publish://`).** A `publish://` input is an input like any other in the priority list: a template may put a pull input after it as a backup, and the stream fails over to it while no publisher sends and back when one does (the supervisor's existing fail-back), as for an RTMP listen input today. Nothing new is built for it; Task 15 proves it once.

## Peers

Measured by Task 0 against HEAD's server with scratch prints (not committed): ffmpeg 8 on the host; ffmpeg 6.1.1, GStreamer 1.24.2 and VLC 3.0.20 in `osv2-ci-peers:m4a`. Commands and raw lines go to `.superpowers/sdd/2026-12-01-m6-5-templates-autopublish/task-0-report.md`; this table's "Expected" becomes "Result".

| # | Question | Expected |
|---|---|---|
| P1 | RTSP publish `rtsp://h/cams/cam1?token=T` (ffmpeg `-f rtsp -rtsp_transport tcp`, and `udp`; GStreamer `rtspclientsink`, if the image has it): the ANNOUNCE URL, each SETUP URL (where does the query go: kept, dropped, or before `/streamid=0`?), the Transport offered (`mode=record`? `mode="RECORD"`?), the default lower transport and what each does on a `461` | ffmpeg appends its control to the whole URL, so the query may sit before `/streamid=N`; R-TP13 accepts every form because the grant is the ANNOUNCE's |
| P2 | RTMP publish `rtmp://h/cams/cam1?token=T` (ffmpeg both, `rtmp2sink`): app, tcUrl and stream name; and with the query on the app | as M6.4's P2: app `cams`, stream `cam1`, Query `token=T` |
| P3 | SRT publish with `streamid=#!::r=cams/cam1?token=T,m=publish` and `streamid=publish:cams/cam1?token=T` (ffmpeg both, quoted literally; GStreamer `srtsink`): the stream ID that arrives | literal on both ffmpeg versions as M6.4's P4; `%23` undecoded on 6.1.1 |
| P4 | Each publisher refused (RTMP `BadName`, SRT 1401, RTSP 403 at ANNOUNCE): exits non-zero within its deadline, or retries in a loop? | ffmpeg exits; GStreamer sinks may retry (as M6.4's P5): the e2e refusal rows then assert the server side only |
| P5 | RTSP record: does each publisher send RTCP sender reports, on both transports, within 5 s? | ffmpeg yes; R-TP13's `rtpFrames` falls back to arrival timing without them |
| P6 | Can VLC 3.0.20 publish RTMP or SRT from the CLI (`--sout`)? | Likely RTMP via `#std{access=rtmp}` only; a VLC row exists only if it works |

If P1 finds a peer whose SETUP URLs name another path than its ANNOUNCE, that peer's RTSP row is dropped from Task 15 and listed in the hand-over.

## Seams

- **Order (X11):** M6.1, M6.3, M6.4 and M6.2 are merged when Task 1 starts; this plan's line numbers were read at a0bd9fa (M6.2 not yet merged), so find each place by its name. M6.2 adds `Stream.DVR` (pointer, nil inherits), `Recorded()`, `normal()`'s DVR fold, `Diff`'s DVR clause and the `/dvr/` route: Task 1 and Task 2 edit those.
- **Config:** the `templates` section (`internal/config/templates.go`, new) and the `template` key of a stream entry. `document.go` and `openapi.json` are shared (X8): textual rebase. `mask.go` gains one resolver (X6a) and a parametrised entry reference.
- **Spec:** Task 1's schema change touches every package that reads a spec; it is alone in its wave.
- **Events:** `internal/events/types.go`: `Session.Direction` (Task 7), `Created.Runtime`/`Template` and the new `Deleted` data type of `stream.deleted` (Task 11), with their README rows and `TestPlainFieldsReviewed` entries.
- **Sessions (M6.4):** `internal/sessions` gains the publish side (Task 7); `Output` gains no value (publishers use `rtmp`, `srt`, `rtsp`); `Outputs` and the `[6]` play counts are unchanged.
- **Protocol packages:** `internal/rtmpsrv` (resolver), `pkg/rtsp` (record), `internal/output/srtout` (publish hook). M6.4's hooks there are not changed.
- **VOD (M6.1):** `vod.Reserved` gains `publish`.
- **DVR (M6.2):** the server's DVR lookups and `Library.Configure` take the effective set (R-TP17).
- **New packages:** `internal/publish`, `internal/autopublish`.

## Out of M6.5

| Item | Where |
|---|---|
| Open (tokenless) auto-publish, v1's templates without `stream_key` | Open question 3; Backlog |
| A publish passphrase on the shared SRT listener; RTP/SAVP (SRTP) record; RTSP Basic/Digest as a publish credential | Backlog (R-TP12, R-TP13) |
| Template CRUD routes, `GET /api/v1/templates` | Backlog (R-TP5); the config editor and `/resolved` cover it |
| Template chains, a stream with several templates | Not planned (R-TP2) |
| WebRTC/WHIP publish | Backlog |
| A per-template idle timeout | Backlog (R-TP10) |
| Persisting runtime streams across a restart | Not planned (R-TP10, CLAUDE.md) |
| A migration of the pre-M6.5 stream shape | Not planned (R-TP3) |

## Global Constraints

- **Libraries:** stdlib, plus the approved dependencies already in `go.mod`: mp4ff, pion/rtp, pion/sdp, datarhei/gosrt, testify, go-astiav, protowire, go.yaml.in/yaml/v3. No new module; `go mod tidy` changes nothing. Never bluenviron or lal, never pion/srtp, and never another product's code, v1's included: v1 is a reference for behaviour only.
- **Frozen behaviour:** with no `templates` section, no `template` key and no `publish://` input, the server reads, serves, logs and reports what it does at the head of `rebuild` when Task 1 starts (M6.2 merged), and every existing test passes, after Task 1's mechanical rewrite of the stream shape in test texts. The intended exceptions:
  1. the stream document's shape (R-TP3): `transcode.video`/`transcode.audio`, top-level `watermark`, `thumbnail` on only with `interval_sec > 0`, `audio_language` a pointer, `outputs` a pointer with `omitempty`, `inputs` with `omitempty`; every config, example and test text is rewritten to it; `spec.Stream`'s Go API changes accordingly (`Ladder`, `Language`, `Out`, `Same`);
  2. `normal()` no longer folds `dvr: {}` into nil (R-TP4), so `dvr: {}` and no `dvr` have different ETags; `Diff` still treats them as equal;
  3. the OpenAPI document (R-TP16); a stream's status has `template`, `runtime`; a session record has `direction`; the stream list has `runtime`; `stream.created` may carry `runtime`/`template` and `stream.deleted`'s data type is `Deleted` (`{}` for a config stream, as before);
  4. `config.Document` has `Templates`; `config.Unmask` has `resolveTemplates`; `AssetInUseError` has `Templates`;
  5. `vod.Reserved` has `publish`; `ingest` accepts `publish://`;
  6. `rtmpsrv` has `PublishResolver` and `RegisterResolver`; `pkg/rtsp` answers ANNOUNCE/RECORD only with a `Recorder` handler (else `405`, as at HEAD), and `AuthRequest.Method` may be `ANNOUNCE`; `srtout` routes `m=publish` and `publish:` stream IDs to `Options.Publish` (else refused as at HEAD);
  7. `/metrics` has the series of R-TP18; `sessions.Filter` has `Direction`; `server.PutStream` compares with `Same`.
- **House rules:**
  - the hub is the only data source and hub writes never block; no protocol hook runs under a hub lock;
  - errors are `module: op: %w`, never both logged and returned;
  - every goroutine has a cancel path: `autopublish.Service.Run` (the reaper) returns when its context ends; a parked publisher is closed at `ParkTimeout` by a timer that `Registry.Close` stops; a record session's goroutines end with its connection;
  - lock order: `Manager.edit` is never taken under a `publish.Registry`, `autopublish` or `sessions` lock; a protocol server calls `autopublish` with no lock of its own held (as `PlayGate` and `Authorize` are called);
  - **no host path, secret, key, token or publish path in any log, metric, error, status, event or response** (R-TP19); a 422 may echo a value the operator wrote in the config.
- **Config:** one YAML file, whole-config edits through `/api/v1/config`; `templates` has no CRUD route; live edits by diff (R-TP6).
- **Every task leaves its wave green:** after each task, `go build ./...`, `go vet ./...` and its package tests pass in its worktree; after each wave merges, `make test` passes. A task that adds a field a test elsewhere enumerates edits that test in the same commit.
- **Lint:** `exhaustive` (a `switch` on an enum lists every value even with a `default`), `godot`, gofumpt.
- **Tests:**
  - bind `127.0.0.1:0` only; never 554, 1935 or 8554;
  - a test that waits on a counter, a status or a clock polls with a deadline (`require.Eventually`) or drives a fake clock (`autopublish.Options.Now`, `Service.Reap`, `publish.Registry`'s clock); it never sleeps a fixed time and then asserts;
  - every peer test passes on the host (ffmpeg 8) and in `make test-ci-peers` (ffmpeg 6.1, VLC 3.0.20, GStreamer 1.24) before any push; every peer run has a context of at most 30 s and is killed with its process group (`internal/testpeer`);
  - coverage: 85 % per package, 90 % total (`.testcoverage.yml`); `internal/publish` and `internal/autopublish` get no exclusion;
  - `make test-pinned` (go.mod's Go) passes before any push.
- **Process:** each task's implementer runs only its own checks and never dispatches a subagent; the fix loop is capped at 10 rounds; the full gate runs once, after the final review.
- **Commits:** each ends with the trailer `Co-Authored-By:` naming the model that wrote it.
- **Environment:** own containers are named `osv2-*` and run with `--rm`. No GPU work.

## Review Focus

1. **An inherited unit that does not come back, or does not go.** A stream that writes `dvr: {}` and is then written without `dvr`; `outputs: {}` (serves nothing, still records); `audio_language: ""` beside a template's `vi`; `layout: []` (inherits) against `[video, audio]` (overrides); `transcode: {video: {copy: true}}` under a template with renditions and a watermark (the watermark now needs a ladder: a 422 naming the stream); `play_auth: false` in a stream's `outputs` under a protected template (still protected); each through `PUT` then `GET` then the config text then a reload. The resolved document and the running stream match the rule each time, and the ETag changes exactly when the raw record does. *Pinned by Task 2's `TestResolveOffValues`, `TestResolveSticky`, `TestSameKeepsPresence`, Task 8's `TestTemplatesRoundTrip`, Task 11's `TestManagerTemplateEdit`, and Task 15's `TestM65Inheritance`.*
2. **A push that leaks or slips through.** A path that is a wrong RTMP key under a template prefix; a token for `cam1` used on `cam2`; a play token; a token in the RTSP `SETUP` URL after `/streamid=0`; a publish to a configured stream's name through another template's prefix; an RTMP exact route that shadows a prefix; a stream ID with both `m=publish` and `publish:`; the debug log, `/metrics`, events and the session list after each. Each is refused or routed as R-TP8 says, and no path or token appears. *Pinned by Task 12's `TestResolveOrder`, `TestResolveRefusals`, `TestRequestHidden`, Task 5's `TestRecordSetupQueryForms`, Task 6's `TestPublishStreamIDForms`, and Task 15's `TestM65NoLeak`.*
3. **Runtime streams racing edits.** Two publishers of one new name at once; a reconnect 10 s after the publisher dropped (same stream, no new `stream.created`); a config write that adds the same name during a push; a template removed or edited during a push; `max_streams` reached and freed; a shutdown while a stream is being created. One stream per name, the right reason on each end, no orphaned slot, supervisor or session. *Pinned by Task 11's `TestRuntimeRaces`, `TestRuntimeReplacedByConfig`, Task 12's `TestReapIdle`, `TestCreateRace`, and Task 15's `TestM65Lifecycle`.*
4. **Hostile publish volume.** 10 000 pushes of distinct names without a token; with valid tokens up to the caps; an RTSP publisher flooding RTP over UDP from another address; a parked publisher whose stream never starts; 10 000 runtime names created and reaped in turn. Nothing is created without a token, memory stays bounded (sessions' per-name state pruned, slots removed), counters have bounded labels, and no player waits. *Pinned by Task 3's `TestParkTimeout`, Task 7's `TestForget`, Task 9's `TestRecordUDPForeignSource`, Task 12's `TestRefusedCreatesNothing`, and Task 15's `TestM65Churn`.*
5. **A malformed RTSP publisher.** An SDP of 17 media or over the body limit; an ANNOUNCE without SDP; RECORD without SETUP; SETUP record on an unannounced path or with RTP/SAVP; interleaved data on a channel no SETUP gave; packets after TEARDOWN; a second ANNOUNCE on the connection. Each gets its status code, nothing reaches a slot, and the connection's caps are released. *Pinned by Task 5's `TestRecordProtocolErrors` and Task 9's `TestRecordUDPProtocolErrors`.*

---

## Execution waves

| Wave | Tasks (files owned) | Needs |
|---|---|---|
| 0 | 0 (Peers table only) | — |
| 1 | 1 (`internal/spec` shape, and every reader of a spec across the tree; `ingest.Env.Stream`) | 0; M6.2 merged |
| 2 | 2 (`internal/spec`: `template.go`, `resolve.go`, `spec.go`'s `normal`, `diff.go`), 3 (`internal/publish`, new), 4 (`internal/rtmpsrv`), 5 (`pkg/rtsp`: `server.go`, `server_record.go` new, `server_session.go`, `interleaved.go`), 6 (`internal/output/srtout`), 7 (`internal/sessions`, `internal/events/types.go`'s `Session`, the one `Mint` call in `internal/api/sessions.go`) | 1 |
| 3 | 8 (`internal/config`), 9 (`pkg/rtsp`: `server_udp.go`, `server_record.go`), 10 (`internal/ingest`, `internal/vod/vod.go`), 11 (`internal/stream`, `internal/events/types.go`'s stream data) | 8, 11: 2; 9: 5; 10: 3, 5 |
| 4 | 12 (`internal/autopublish`, new), 13 (`internal/api`) | 12: 3, 7, 11; 13: 7, 11 |
| 5 | 14 (`internal/server`, `cmd/openstreamer`) | all above |
| 6 | 15 (`internal/e2e`, CI) | 14 |
| 7 | 16 (docs) | last |

Each task runs in its own worktree, branched from `rebuild` after the wave before it merged; a wave's tasks own disjoint files. A fix to a merged task is a new commit, never an amend. The gate (after Task 16 and the final review, run by the controller): `make check`, `make covercheck` on a fresh `make cover`, `make test-pinned`, `make test-ci-peers`, `make test-transcode`, `GOOS=windows`, `darwin` and `linux go vet`, and `go mod tidy` with no change.

---

### Task 0: Peer measurements

**Files:**
- Modify: this plan's Peers table only.

No production code, no committed test; throwaway scripts in the scratch directory.

- [ ] **Step 1: P1.** A 60-line TCP proxy that prints RTSP request lines in front of a scratch RTSP responder that answers `ANNOUNCE`, `SETUP` and `RECORD` with 200 (and once `461` for UDP). Publish the M4a fixture with ffmpeg 8 and 6.1.1 (`-re -i fx.ts -c copy -f rtsp -rtsp_transport tcp 'rtsp://127.0.0.1:P/cams/cam1?token=abc'`, then `udp`, then no `-rtsp_transport`) and `gst-launch-1.0 … ! rtspclientsink location=…` if present. Record every request line and Transport header.
- [ ] **Step 2: P2, P3.** As M6.4's P2/P4, with ffmpeg publishing (`-f flv`, `-f mpegts`) and `rtmp2sink`/`srtsink`; print the `publish` command and the SRT stream ID in a scratch copy of the handlers.
- [ ] **Step 3: P4, P5, P6.** Refuse each publisher at the earliest point and time its exit; count RTCP SRs per track in 5 s; try VLC's `--sout`.
- [ ] **Step 4:** Fill the table, the report file, and commit `docs(m6.5): peer measurements`.

---

### Task 1: The module shape of a stream

**Files:**
- Modify: `internal/spec/spec.go` (`Stream`, `Transcode`, `Video` new, `Thumbnail`, `clone`, `normal`, `Served`, `Assets`, `Redacted`), `internal/spec/validate.go`, `internal/spec/diff.go`, `internal/spec/unmask.go` (nil `Outputs`), and every reader of a spec that `go build ./... && go vet ./...` names: at a0bd9fa `internal/stream/{env,live,supervisor,generation,manager,status}.go`, `internal/server/*.go`, `cmd/osdev/main.go`, `internal/api/openapi.json` (the `Stream`, `Transcode`, `Video`, `Audio`, `Watermark`, `Thumbnail`, `Outputs` schemas)
- Modify (texts): `cmd/openstreamer/openstreamer.example.yaml`, every test and `testdata` file holding the old shape (`grep -rln 'renditions:\|"renditions"\|watermark\|thumbnail\|Transcode{\|Outputs{' --include='*' internal cmd`)
- Test: `internal/spec/spec_test.go`, `validate_test.go`, `diff_test.go`

**Interfaces:**
- Produces:

```go
type Stream struct {
	Name          string     `json:"name" yaml:"name"`
	Disabled      bool       `json:"disabled,omitempty" yaml:"disabled,omitempty"`
	Inputs        []Input    `json:"inputs,omitempty" yaml:"inputs,omitempty"`
	Layout        []string   `json:"layout,omitempty" yaml:"layout,omitempty"`
	AudioLanguage *string    `json:"audio_language,omitempty" yaml:"audio_language,omitempty"`
	Transcode     *Transcode `json:"transcode,omitempty" yaml:"transcode,omitempty"`
	Watermark     *Watermark `json:"watermark,omitempty" yaml:"watermark,omitempty"`
	Thumbnail     *Thumbnail `json:"thumbnail,omitempty" yaml:"thumbnail,omitempty"`
	DVR           *DVR       `json:"dvr,omitempty" yaml:"dvr,omitempty"`
	Outputs       *Outputs   `json:"outputs,omitempty" yaml:"outputs,omitempty"`
}
type Transcode struct {
	Video *Video `json:"video,omitempty" yaml:"video,omitempty"`
	Audio *Audio `json:"audio,omitempty" yaml:"audio,omitempty"`
}
type Video struct {
	Copy       bool        `json:"copy,omitempty" yaml:"copy,omitempty"`
	Renditions []Rendition `json:"renditions,omitempty" yaml:"renditions,omitempty"`
}
func (s Stream) Ladder() []Rendition // Video's renditions, or nil
func (s Stream) Language() string    // *AudioLanguage, or ""
func (s Stream) Out() Outputs        // *Outputs, or the zero Outputs
func (s Stream) Thumbnails() bool    // Thumbnail != nil && IntervalSec > 0
func (s Stream) Watermarked() bool   // Watermark != nil and it sets text or image
```

`Diff` keeps its four results; its live set becomes inputs, `audio_language`, `dvr`, and the watermark when both have a ladder. Off values fold before the comparison (R-TP4); `Template` does not exist yet (Task 2 adds it).

Two small additions ride here so that wave 3 needs no cross-task edit: `ingest.Env` gains `Stream string` (the stream's name, for `publish://`, R-TP7; empty means none), which `internal/stream` sets per supervisor; and the manager's `cloneSpec` fills a nil `Outputs` with `&Outputs{}`, so every spec the manager holds has one (Task 11 replaces that with `spec.Resolve`, which does the same). Raw documents (the API, `Unmask`, `config`) read outputs with `Out()` only.

- [ ] **Step 1: Write the failing tests** in `internal/spec`.

```go
func TestValidateVideoAudio(t *testing.T)
//   video {copy} ok; video {renditions:[1]} ok; video {} → "transcode.video: set exactly one of copy and renditions";
//   video {copy, renditions} same; audio {copy, bitrate_kbps:1} → "transcode.audio: a copy audio sets nothing else";
//   video {copy} + audio {bitrate_kbps:128} → "transcode.audio: encoding audio needs transcode.video renditions; add a copy rendition to keep the source video";
//   video absent + audio {copy} ok, Ladder() nil
func TestValidateWatermarkOff(t *testing.T)   // {} ok without a ladder; {text:"x"} without one → "watermark: needs transcode.video renditions"; {position:"tr"} alone → "watermark: set exactly one of text and image, or nothing"
func TestThumbnailOff(t *testing.T)           // nil and {} and {height:180}: Thumbnails() false; {interval_sec:1}: true
func TestLanguagePointer(t *testing.T)        // nil and "" → Language() ""; "vi" ok; "xx-!!" → the HEAD error text
func TestOutputsNil(t *testing.T)             // Out() of nil is zero; Redacted, Validate, clone of a nil-Outputs stream do not panic
func TestDiffFoldsOff(t *testing.T)           // dvr nil vs {}: ChangeNone; thumbnail nil vs {}: ChangeNone; watermark nil vs {} (ladder): ChangeNone; language nil vs "": ChangeNone; transcode nil vs {video:{copy},audio:{copy}}: ChangeNone
func TestDiffLiveSet(t *testing.T)            // HEAD's rows, rewritten to the new shape, same results; a top-level watermark edit with a ladder on both: ChangeLive
func TestShapeYAMLJSON(t *testing.T)          // the "after" block of R-TP3 decodes from YAML and JSON to the same Stream and encodes back byte-equal; "transcode: {renditions: [...]}" is refused as an unknown field
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/spec/`. Expect compile errors.
- [ ] **Step 3: Implement the spec changes**, then fix every compile error the tree reports with the helpers above (`sp.Transcode != nil` → `sp.Ladder() != nil`; `sp.Transcode.Renditions` → `sp.Ladder()`; `sp.Transcode.Audio` → the resolved audio with HEAD's default when nil; `sp.Transcode.Watermark` → `sp.Watermark` gated by `Watermarked()`; `sp.Thumbnail != nil` → `sp.Thumbnails()`; `sp.AudioLanguage` → `sp.Language()`; reads of `sp.Outputs.X` stay (auto-deref) on resolved specs, writes on raw ones use `Out()` or allocate). No behaviour changes but R-TP3's.
- [ ] **Step 4: Rewrite the texts** (example config, test literals, `testdata`) to the new shape: `Outputs: spec.Outputs{` → `Outputs: &spec.Outputs{`, old `transcode` blocks to `video`/`audio`/top-level `watermark`, `thumbnail: {}` to `thumbnail: {interval_sec: 10}`. A test whose assertion changes meaning is a bug in this step, not a frozen exception.
- [ ] **Step 5: Run** `go build ./... && go vet ./... && make test`. Expect a pass; `git diff --stat` shows no test deleted.
- [ ] **Step 6: Commit** `refactor(spec): every module a unit with an off value; transcode split into video and audio`

---

### Task 2: Templates and `Resolve`

**Files:**
- Create: `internal/spec/template.go`, `internal/spec/resolve.go`
- Modify: `internal/spec/spec.go` (`Stream.Template`, `normal`, `Same`, `clone`), `internal/spec/diff.go` (ignore `Template`), `internal/spec/validate.go` (`template` key shape)
- Test: `internal/spec/template_test.go`, `internal/spec/resolve_test.go` (new)

**Interfaces:**
- Consumes: Task 1's shape.
- Produces:

```go
// in Stream, after Disabled:
Template string `json:"template,omitempty" yaml:"template,omitempty"`

const (
	MaxTemplates      = 100
	MaxPrefixes       = 8
	MaxPrefixSegments = 4
	MaxPrefixBytes    = 255
	PublishURL        = "publish://"
)
type Template struct {
	Name       string   `json:"name" yaml:"name"`
	Prefixes   []string `json:"prefixes,omitempty" yaml:"prefixes,omitempty"`
	MaxStreams int      `json:"max_streams,omitempty" yaml:"max_streams,omitempty"`
	// the units, with Stream's field names, types and tags:
	Inputs []Input; Layout []string; AudioLanguage *string; Transcode *Transcode
	Watermark *Watermark; Thumbnail *Thumbnail; DVR *DVR; Outputs *Outputs
}
func (t Template) Validate() error            // ValidateWith(nil)
// ValidateWith checks shape only ("spec: validate: <field>: ..."), with R-TP5's prefix-template
// rules (publish:// once, no listen input); listen reports a listen input URL (config passes
// ingest.Listens; spec cannot import ingest); nil knows none.
func (t Template) ValidateWith(listen func(url string) bool) error
func (t Template) AcceptsPublish() bool       // len(Prefixes) > 0
func (t Template) Redacted() Template         // as Stream.Redacted
func (t Template) Assets() []string
func ValidPrefix(p string) error              // R-TP8's prefix rules
func PrefixesOverlap(a, b string) bool        // equal, or one is a segment-prefix of the other
func Resolve(s Stream, t *Template) Stream    // R-TP2/X13, a deep copy
func (s Stream) Same(o Stream) bool           // DeepEqual of normal(); keeps unit presence
func (s Stream) Publishes() bool              // an input is exactly PublishURL
func IsPublishURL(u string) bool
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestResolveUnits(t *testing.T)
//   table over the nine units: a stream that writes the unit keeps its own, whole (a template rendition list of 3 vs the stream's of 1 → 1);
//   one that omits it gets the template's; the result shares no slice, map or pointer with either input (mutate both after, the result is unchanged)
func TestResolveOffValues(t *testing.T)
//   template dvr {retention_hours:24}: stream dvr {} → resolved not Recorded(); stream no dvr → Recorded();
//   template thumbnail {interval_sec:5}: stream {} → !Thumbnails(); template watermark {text:x}: stream {} → !Watermarked();
//   template language "vi": stream "" → Language() ""; template outputs {hls,dash,push:[a]}: stream {} → Out() zero, no push;
//   template video {renditions}: stream video {copy} → Ladder() nil, audio from template still applies
func TestResolveLists(t *testing.T)           // stream inputs [] or nil → template's; layout [] → template's; layout [video,audio] → its own
func TestResolveSticky(t *testing.T)
//   template play_auth: stream outputs {hls, play_auth:false} → PlayAuth true; template srt_passphrase P, stream outputs {srt:true} → P;
//   stream outputs {srt:true, srt_passphrase:Q} → Q; stream outputs {hls} (no srt) → "" (no passphrase without srt)
func TestResolveNil(t *testing.T)             // Resolve(s, nil): equal to s but Outputs non-nil; Template kept
func TestSameKeepsPresence(t *testing.T)      // dvr nil vs {}: Same false, ETag differs, Diff ChangeNone; nil vs empty inputs: Same true
func TestDiffIgnoresTemplate(t *testing.T)    // resolved docs equal but Template differs: ChangeNone
func TestTemplateValidate(t *testing.T)
//   name invalid; a unit's own errors with the "templates" field path left to the caller ("outputs.push[1].url: repeated");
//   no inputs ok (shape only); prefixes with 0 publish:// → "inputs: a template with prefixes needs one publish:// input";
//   2 → "inputs[1].url: publish:// is repeated"; a listen input (ValidateWith returning true) → R-TP5's text; 9 prefixes; max_streams -1 and 1001
func TestValidPrefix(t *testing.T)            // "cams", "a/b/c/d" ok; "", "/cams", "cams/", "a//b", "Cams", "a/b/c/d/e", 256 bytes, "con" (device name) refused
func TestPrefixesOverlap(t *testing.T)        // cams/cams, cams/cams/hd: true; cams/camsx, cams/hd vs cams/sd: false
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Resolve|Same|Template|Prefix|DiffIgnores' ./internal/spec/`. Expect compile errors.
- [ ] **Step 3: Implement.** `Resolve` copies `s.clone()`, fills each unit absent in `s` from a clone of `t`'s, applies the two sticky rules, fills `Outputs`. `normal()` stops folding `dvr: {}` (M6.2's line) and keeps every pointer as written; the folds move into `Diff`'s own `effective()`.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/spec/` and `make test`. Expect a pass (M6.2's diff tests keep their results through `Diff`).
- [ ] **Step 5: Commit** `feat(spec): templates and resolution at read time`

---

### Task 3: `internal/publish`, the slots

**Files:**
- Create: `internal/publish/publish.go`, `internal/publish/doc.go`
- Test: `internal/publish/publish_test.go`

**Interfaces:**
- Produces:

```go
// Publisher is one connected publisher. Close ends it (idempotent, never blocks on the peer);
// Done closes when it ended. String/LogValue show "publish.<Protocol>(<stream>)" only.
type Publisher interface {
	Protocol() string // "rtmp", "srt", "rtsp"
	Close() error
	Done() <-chan struct{}
}
type RTMP struct{ Conn *rtmp.ServerConn }          // FLV over RTMP
type TS struct{ R io.ReadCloser; Remote net.Addr } // MPEG-TS over SRT
type RTP struct{ S *rtsp.ServerSession }           // an RTSP record session
// each implements Publisher.

const (
	TakeoverIdle = 2 * time.Second
	ParkTimeout  = 5 * time.Second
)
var (
	ErrAttached = errors.New("publish: the stream already has a reader")
	ErrBusy     = errors.New("publish: the stream has a live publisher")
	ErrNoReader = errors.New("publish: no reader took the publisher")
	ErrClosed   = errors.New("publish: closed")
)
type Registry struct{ /* Now func() time.Time; unexported state */ }
func NewRegistry(now func() time.Time) *Registry
var Default = NewRegistry(nil)
func (r *Registry) Attach(name string) (*Slot, error)
func (r *Registry) Offer(name string, p Publisher) error   // returns at once; ErrBusy refuses p (the caller closes it)
func (r *Registry) Busy(name string) bool
func (r *Registry) LastMedia(name string) (time.Time, bool) // false: no slot
func (r *Registry) Close()                                  // closes every parked publisher and stops its timers
func (r *Registry) OnExpire(f func(name string, p Publisher)) // called, outside the registry's lock, for each parked publisher closed at ParkTimeout
type Slot struct{ /* … */ }
func (s *Slot) Next(ctx context.Context) (Publisher, error) // the parked or next publisher; ErrClosed after Close
func (s *Slot) Media()                                      // stamps the slot's last media time: one atomic store
func (s *Slot) Close()                                      // detaches; a parked publisher stays parked for the rest of its ParkTimeout
```

Takeover: `Offer` while the current publisher's last `Media` (or its offer, before any) is within `TakeoverIdle` → `ErrBusy`; otherwise the current one is closed and the new one becomes current. A publisher that ends (`Done`) stops being current.

- [ ] **Step 1: Write the failing tests** with a fake clock and a fake `Publisher`.

```go
func TestAttachOnce(t *testing.T)          // a second Attach of a name: ErrAttached; after Close, Attach succeeds
func TestOfferThenAttach(t *testing.T)     // Offer with no reader parks; Attach then Next returns it at once
func TestParkTimeout(t *testing.T)         // no Attach within ParkTimeout (fake clock + a test hook that fires the timer): the publisher is closed; LastMedia false; no goroutine left (goleak-free: a counter of live timers is 0)
func TestBusyTakeover(t *testing.T)        // current sent 1 s ago: Offer → ErrBusy, Busy true; 3 s ago: the new one replaces, the old is closed
func TestPublisherEnds(t *testing.T)       // Done closes: Busy false, Next waits for the next Offer
func TestMediaStamps(t *testing.T)         // Media sets LastMedia; zero allocations per call (testing.AllocsPerRun)
func TestSlotRemoved(t *testing.T)         // no reader, no publisher: the name is gone from the registry
func TestPublisherHidden(t *testing.T)     // %v, %+v, %#v, slog and json.Marshal of each of RTMP, TS, RTP show the protocol only
func TestRegistryCloseStopsParked(t *testing.T)
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/publish/`. Expect compile errors.
- [ ] **Step 3: Implement.** One mutex for the map; per slot, a channel of capacity 1 for the parked publisher; timers via `time.AfterFunc` under the registry's clock for tests (an unexported `afterFunc` field).
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/publish/`. Expect a pass, coverage ≥ 85 %.
- [ ] **Step 5: Commit** `feat(publish): named slots between publishers and readers`

---

### Task 4: `internal/rtmpsrv`, the publish resolver

**Files:**
- Modify: `internal/rtmpsrv/registry.go` (`listener`, `reserve`, `serve`, new `RegisterResolver`)
- Test: `internal/rtmpsrv/resolver_test.go` (new)

**Interfaces:**
- Produces:

```go
// PublishResolver is asked, from the publish decision (reserve), for a path no publish route has.
// It is the publish twin of PlayGate. query is the request's raw query (it may hold a credential and
// must not be logged); remote is the client's TCP address; secure is true on an RTMPS listener.
// It returns a sink for this one publisher, or ok false, which rejects it as an unknown path. It is
// called with no registry lock held and must not block for long.
type PublishResolver interface {
	Resolve(path, query string, remote net.Addr, secure bool) (sink PublishSink, ok bool)
}
var (
	ErrNoListener  = errors.New("the address has no RTMP listener")
	ErrResolverSet = errors.New("the address already has a publish resolver")
)
func (r *Registry) RegisterResolver(addr string, res PublishResolver) (unregister func(), err error)
```

- [ ] **Step 1: Write the failing tests** with `registry_test.go`'s fakes.

```go
func TestResolverAsked(t *testing.T)
//   no exact route: Resolve gets path "cams/cam1", query "token=abc" (query on the stream name; on the app; both, app's first), the client's address,
//   secure false (true under an RTMPS listener); its sink's Offer receives the conn
func TestResolverRefuses(t *testing.T)       // ok false: the client gets the bytes of an unknown path; rejectedUnknown +1
func TestResolverBusy(t *testing.T)          // a sink whose Busy is true: rejected, rejectedBusy +1, Offer not called
func TestExactRouteWins(t *testing.T)        // an exact route on "cams/key": its sink gets the publisher, Resolve not asked
func TestResolverNoListener(t *testing.T)    // no listener on addr: ErrNoListener; a second resolver: ErrResolverSet; after unregister a new one attaches
func TestResolverUnregisterWaits(t *testing.T) // unregister returns after an in-flight Resolve and Offer return; none is called after
func TestPlayUnchanged(t *testing.T)          // with a resolver set, a play of "live/cam1" goes to the play handler as before
```

- [ ] **Step 2: Run** `go test -count=1 -run Resolver ./internal/rtmpsrv/`. Expect compile errors.
- [ ] **Step 3: Implement.** The listener holds `resolver PublishResolver` and a `sync.WaitGroup` for its calls (unregister waits, as a play route's). In `reserve`, when `rt == nil` and a resolver is set: call it outside `l.reg.mu` with `rtmp.NormalizePath`'s query joined to `req.Query` (`joinQuery`), then `sink.Busy(l.now())`. A resolved publish holds an ephemeral `*route{sink}` that is never in `routes`, so `release` and `serve` work unchanged.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/rtmpsrv/`. Expect a pass with every existing test unchanged.
- [ ] **Step 5: Commit** `feat(rtmpsrv): a publish resolver for paths without a route`

---

### Task 5: `pkg/rtsp`, ANNOUNCE and RECORD over TCP

**Files:**
- Create: `pkg/rtsp/server_record.go`
- Modify: `pkg/rtsp/server.go` (`handle`, `ServerConfig.Authorize` doc, `AuthRequest`, `ServerStats`, `publicMethods`), `pkg/rtsp/server_session.go` (record state, `ReadPacket`), `pkg/rtsp/interleaved.go` (frames from the client on a record session's channels)
- Test: `pkg/rtsp/server_record_test.go` (new)

**Interfaces:**
- Produces:

```go
// AuthRequest.Method may be "ANNOUNCE": Path is the announced path, Query its URL's query.
// A refused ANNOUNCE (ok false) is 403, unless the returned grant implements RecordRefusal
// with Status() 404.
type RecordRefusal interface{ Status() int } // 403 or 404

// Recorder is an optional interface of a Handler: with it the server answers ANNOUNCE, SETUP
// mode=record and RECORD; without it they are 405 as before.
type Recorder interface {
	// Record runs in its own goroutine once RECORD is answered, until ctx ends (the session ended).
	// It reads with s.ReadPacket. When it returns the server ends the session.
	Record(ctx context.Context, s *ServerSession)
}
func (s *ServerSession) ReadPacket(ctx context.Context) (Packet, error) // ErrTeardown at the end
func (s *ServerSession) Announced() Description                          // the parsed SDP; Control URLs without any query
func (s *ServerSession) Recording() bool
// ServerStats gains: RecordSessions int; RecordDropped uint64.
const recordQueue = 1024
```

- [ ] **Step 1: Write the failing tests** with a scripted client over `net.Pipe`/loopback and the M2c fixture's SDP.

```go
func TestRecordTCP(t *testing.T)
//   ANNOUNCE (H.264 + AAC SDP, URL ?token=abc) → Authorize sees Method ANNOUNCE, path "cams/cam1", query "token=abc";
//   SETUP …/streamid=0 and /streamid=1 mode=record RTP/AVP/TCP interleaved=0-1, 2-3 → 200 with the same channels;
//   RECORD → 200; Record is called; interleaved RTP on 0 and RTCP on 1 arrive by ReadPacket with Track 0, and on 2 with Track 1; TEARDOWN ends ReadPacket with ErrTeardown
func TestRecordSetupQueryForms(t *testing.T)
//   SETUP URLs "…/cams/cam1/streamid=0", "…/cams/cam1?token=abc/streamid=0", "…/cams/cam1/streamid=0?token=abc" all bind to the announced media; Authorize is asked once (at ANNOUNCE)
func TestRecordRefused(t *testing.T)         // hook false → 403, nothing kept; grant with Status 404 → 404; no Recorder handler → 405 as at HEAD
func TestRecordProtocolErrors(t *testing.T)
//   ANNOUNCE without body or with another Content-Type → 400; 17 media → 400; body over Limits → 413 (HEAD's code for an oversized body);
//   RECORD before SETUP → 455; SETUP record on an unannounced path → 455; RTP/SAVP → 461; UDP on a server without UDPHost → 461;
//   a second ANNOUNCE → 455; PLAY on a record session → 455; interleaved data on channel 6 → dropped, ProtocolErrors +1
func TestRecordQueueDrops(t *testing.T)      // a Record that never reads: past 1024 packets RecordDropped grows, the connection is not blocked
func TestRecordNoQueryKept(t *testing.T)     // the session's stored URLs and Announced().Media[i].Control hold no query; an SDP parse error's text holds nothing of the body
func TestPlayUnchanged(t *testing.T)         // DESCRIBE/SETUP/PLAY rows of server_test pass as before with a Recorder handler set
```

- [ ] **Step 2: Run** `go test -count=1 -run Record ./pkg/rtsp/`. Expect compile errors.
- [ ] **Step 3: Implement.** ANNOUNCE stores `announced{path, desc}` on the connection after the hook admits it (the grant kept for the session); `setup` branches on `mode=record` to a record session (TCP interleaved only in this task); the connection's frame reader routes a record session's even channel to RTP and odd to RTCP into the session's queue (non-blocking send, drop and count). `play`'s pending-cap release happens at RECORD as at PLAY. `publicMethods` lists ANNOUNCE and RECORD only for a server whose handler is a `Recorder`.
- [ ] **Step 4: Run** `go test -race -count=1 ./pkg/rtsp/`. Expect a pass with every existing test unchanged.
- [ ] **Step 5: Commit** `feat(rtsp): ANNOUNCE and RECORD over TCP on the server`

---

### Task 6: `internal/output/srtout`, publish requests

**Files:**
- Modify: `internal/output/srtout/srtout.go` (`Options`, `parseStreamID`, `answer`, the package doc)
- Test: `internal/output/srtout/publish_test.go` (new)

**Interfaces:**
- Produces:

```go
// PublishHandler takes the publish requests of the listener: an access-control stream ID with
// m=publish, or a plain one starting "publish:". resource is the stream ID's resource cut at its
// first "?", query what follows (it may hold a credential and must not be logged). The handler
// owns req: it must Accept or Reject it, and owns the accepted connection.
type PublishHandler interface {
	AnswerPublish(req srt.ConnRequest, resource, query string)
}
// in Options:
Publish PublishHandler // nil: a publish request is refused as a bad mode, as at HEAD
```

`parseStreamID` returns a mode (`modeRequest`, `modePublish`) beside resource and query; a `t` other than `stream` stays refused.

- [ ] **Step 1: Write the failing tests** with gosrt callers on loopback.

```go
func TestPublishStreamIDForms(t *testing.T)
//   "#!::r=cams/cam1?token=T,m=publish" and "publish:cams/cam1?token=T" reach AnswerPublish with resource "cams/cam1", query "token=T";
//   "#!::r=live/cam1,m=request", "live/cam1" and "cams/cam1" stay play requests; "#!::m=publish" (no r) → resource ""
func TestPublishWithoutHandler(t *testing.T)  // REJ_RESOURCE, RejectedMode +1, as at HEAD
func TestPublishNotCounted(t *testing.T)      // with a handler: no field of Stats moves, no player cap is taken, for an accepted and a rejected publish
func TestPublishQueryNotKept(t *testing.T)    // nothing of the query reaches Stats, logs (a capturing slog handler) or errors
```

- [ ] **Step 2: Run** `go test -count=1 -run Publish ./internal/output/srtout/`. Expect compile errors.
- [ ] **Step 3: Implement.** In `answer`, before `stream`: parse the ID; a publish mode goes to `opt.Publish.AnswerPublish` (or the HEAD refusal) and returns.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/output/srtout/`. Expect a pass with every existing test unchanged.
- [ ] **Step 5: Commit** `feat(srtout): hand publish requests of the shared listener to a handler`

---

### Task 7: `internal/sessions`, the publish side

**Files:**
- Modify: `internal/sessions/session.go` (`Record.Direction`, `Grant.Publish`), `gate.go` (`PublishRequest`, `AuthorizePublish`, `Mint` takes the action), `tracker.go` (`OpenPublish`, sweep, `Forget`, `Filter.Direction`, counts), `shard.go` (hold key with direction), `collect.go` (R-TP18's two series and `openstreamer_publish_refused_total`'s token reasons), `internal/events/types.go` (`Session.Direction`), `internal/events` README row text if it lists the fields; `internal/api/sessions.go` (its `Sessions` interface's `Mint` and its one call, passing `token.Play`, so the tree stays green; Task 13 adds the body's `action`)
- Test: `internal/sessions/publish_test.go` (new)

**Interfaces:**
- Consumes: M6.4's `Service`, `token.Publish`.
- Produces:

```go
const (
	DirPlay    = "play"
	DirPublish = "publish"
)
// Record gains: Direction string `json:"direction"`. Grant gains: Publish bool.
type PublishRequest struct {
	Protocol Output // RTMP, SRT or RTSP
	Stream   string // the resolved stream name
	Query    Query
	Remote   netip.AddrPort
	Secure   bool
}
// AuthorizePublish verifies the request's token for token.Publish and Stream with the secret in force
// and refuses a held publisher. Its error is one of ErrMissing, ErrInvalid, ErrExpired, ErrHeld (the
// existing reasons), counted in openstreamer_publish_refused_total{protocol,reason}.
func (s *Service) AuthorizePublish(r PublishRequest) (Grant, error)
func (s *Service) OpenPublish(g Grant, kick func()) *Session // never rate-limited; Session.Add counts received bytes
func (s *Service) Forget(stream string)                       // R-TP15
func (s *Service) CountRefusedPublish(proto Output, reason string) // for autopublish's non-token reasons (unknown, taken, busy, limit, failed, encrypted, no_reader)
// Mint (M6.4's R-SE13) takes the action; the mint route passes token.Play until Task 13.
func (s *Service) Mint(action token.Action, stream string, ttl time.Duration, id string) (text string, expires time.Time, err error)
// Filter gains: Direction string ("", DirPlay, DirPublish).
```

- [ ] **Step 1: Write the failing tests** with the fake clock and `Sweep`.

```go
func TestAuthorizePublish(t *testing.T)
//   a publish token of "cam1": ok, Grant.Publish, Authorized, TokenID; for "cam2": ErrInvalid; a play token: ErrInvalid; expired: ErrExpired;
//   none: ErrMissing; no secret configured: ErrInvalid; each counted under its protocol and reason, nothing else counted
func TestPublishSessionRecord(t *testing.T)     // OpenPublish: listed with direction "publish", output "rtmp"; play records have direction "play"; Filter{Direction} selects
func TestPublishNotInPlayCounts(t *testing.T)   // Counts("cam1") and Totals ignore it; openstreamer_publish_sessions{protocol="rtmp"} is 1
func TestPublishKickHolds(t *testing.T)         // Kick: the kick func runs once, the record ends "kicked"; AuthorizePublish from the same IP and token: ErrHeld for 60 s; a play of the same viewer is not held
func TestPublishExpiry(t *testing.T)            // Sweep past exp: ended "token_expired", kick func run; a new secret: ended "auth"
func TestPublishEvents(t *testing.T)            // session.started and session.ended carry direction "publish"; never suppressed by the inferred-session bucket
func TestForget(t *testing.T)                   // after the last session of a stream ends, Forget drops its counts and served state (an internal size probe is 0); with a session open, Forget keeps it
func TestPublishRequestHidden(t *testing.T)     // %v etc. of PublishRequest show protocol and stream only
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Publish|Forget' ./internal/sessions/`. Expect compile errors.
- [ ] **Step 3: Implement.** Publish sessions share the shards, the sweep and the kick machinery; the sweep's `auth` rule for a publish session is "its token no longer verifies under the secret in force" (always required, no lookup needed); the hold key gains the direction. `TestPlainFieldsReviewed` gains `direction`.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/sessions/ ./internal/events/`. Expect a pass; M6.4's allocation tests (`TestAddAllocs`, `TestHTTPSegmentAllocs`) unchanged.
- [ ] **Step 5: Commit** `feat(sessions): publish tokens, publish sessions and pruning of names`

---

### Task 8: `internal/config`, the `templates` section

**Files:**
- Create: `internal/config/templates.go`
- Modify: `internal/config/document.go` (`Document.Templates`, `rawDocument`, `parse`: templates before streams, each stream resolved before `Validate`, R-TP5's errors), `internal/config/mask.go` (`resolveTemplates`, `resolve` parametrised by its entry reference, `resolvers`), `internal/config/edit.go` (`SetStream` keeps `template`)
- Test: `internal/config/templates_test.go` (new), `internal/config/mask_test.go` (resolver rows)

**Interfaces:**
- Consumes: Task 2 (`Template.ValidateWith`, `Resolve`, `ValidPrefix`, `PrefixesOverlap`). `config` does not import `ingest`: it takes the listen test as `Options.Listens` (nil: none known), which Task 14 sets to `ingest.Listens` (Task 10), so this task does not wait for Task 10.
- Produces:

```go
// Document gains, before Streams:
Templates []spec.Template `yaml:"templates,omitempty"`
// Options gains:
Listens func(url string) bool // reports a listen input URL (ingest.Listens); nil: none known
// Parsed gains:
Templates map[string]spec.Template // by name, the templates kept
func (p Parsed) Resolved(s spec.Stream) spec.Stream // spec.Resolve with s's template, or nil
```

Checks, in this order, collected (R-TP5): each template (`templates[i] (name): …`), repeated names, overlapping prefixes (`templates[2] (b).prefixes[0]: overlaps templates[0] (a).prefixes[1]`), more than `MaxTemplates`, a prefix template without `sessions.token_secret`, the probe runtime stream; then each stream: raw shape, unknown template, `Validate` of the resolved document, `play_auth` and `publish://` against the secret on the resolved document, repeated names.

- [ ] **Step 1: Write the failing tests.**

```go
func TestTemplatesParse(t *testing.T)          // a config with two templates and three streams: Parsed.Templates has both; Doc.Streams are raw (no inherited field filled)
func TestStreamValidatedResolved(t *testing.T)
//   a stream with no inputs and template t (inputs [udp://…]) parses; without the template → "streams[0] (a): inputs: 0 inputs, want 1 to 8";
//   template watermark {text} + stream video {copy} → "streams[0] (a): line N: watermark: needs transcode.video renditions"
func TestTemplateRefs(t *testing.T)            // unknown template → "streams[1] (b): line N: template: no template named \"x\""; removing a named template in a write: the same, one per stream
func TestTemplateErrors(t *testing.T)          // every R-TP5 text, each naming "templates[i] (name)"; the probe error names the probe's field
func TestTemplatesLenient(t *testing.T)        // ParseLenient: a bad template and the two streams naming it are skipped and reported; the rest kept
func TestPublishNeedsSecret(t *testing.T)      // a stream resolved with publish:// and no token_secret → "inputs[0].url: publish:// needs sessions.token_secret"; a prefix template the same for "prefixes"
func TestTemplatesRoundTrip(t *testing.T)      // SetStream of a raw stream with template and dvr: {} writes "template: t" and "dvr: {}"; Parse reads them back Same
func TestUnmaskTemplates(t *testing.T)
//   the masked text of a template with a push URL key, input headers and srt_passphrase, written back: resolved to the stored values;
//   the template renamed: "templates[0] (u).outputs.push[0].url: holds the redaction mask …"; a stream entry's resolution is unchanged
func TestMaskTemplates(t *testing.T)           // config.Mask hides a template's secrets exactly as a stream's (no code change; the test pins it)
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/config/`. Expect compile errors.
- [ ] **Step 3: Implement.** `templatesNode` beside `streamsNode`; `resolve(seq, stored, ref func(i int, e *yaml.Node) string)`; `entryRef` stays the streams' ref; `templateRef` writes `templates[i] (name)`. Strict and lenient paths as R-TP5.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/config/` (and `FuzzMask` for 30 s). Expect a pass.
- [ ] **Step 5: Commit** `feat(config): the templates section, streams checked as resolved`

---

### Task 9: `pkg/rtsp`, RECORD over UDP

**Files:**
- Modify: `pkg/rtsp/server_udp.go` (receive on the pair for record sessions), `pkg/rtsp/server_record.go` (UDP SETUP)
- Test: `pkg/rtsp/server_record_udp_test.go` (new)

**Interfaces:**
- Consumes: Task 5's record session.
- Produces: no new exported name; `SETUP mode=record` with `RTP/AVP;unicast;client_port=a-b` is answered with the server's pair as `server_port` on a plain listener with `UDPHost`.

- [ ] **Step 1: Write the failing tests.**

```go
func TestRecordUDP(t *testing.T)                // RTP from the client's port a to the server's RTP port and RTCP from b to the RTCP port arrive by ReadPacket with the right Track
func TestRecordUDPForeignSource(t *testing.T)   // the same packets from another port or address: dropped and counted (ProtocolErrors), never read
func TestRecordUDPTimeout(t *testing.T)         // no packet for SessionTimeout (fake clock): the session ends, ReadPacket returns ErrTeardown
func TestRecordUDPOnTLS(t *testing.T)           // a record SETUP over UDP on a ServeTLS connection: 461
func TestRecordUDPProtocolErrors(t *testing.T)  // two media with the same client ports: 461; client_port missing: 461
```

- [ ] **Step 2: Run** `go test -count=1 -run RecordUDP ./pkg/rtsp/`. Expect failures.
- [ ] **Step 3: Implement.** The pair's read loop looks up the source `ip:port` in a map of record sessions' expected sources (filled at SETUP, removed at the end) before its play-side RTCP handling; a match is queued like an interleaved frame.
- [ ] **Step 4: Run** `go test -race -count=1 ./pkg/rtsp/`. Expect a pass.
- [ ] **Step 5: Commit** `feat(rtsp): RECORD over UDP on the plain listener`

---

### Task 10: `internal/ingest`, the `publish://` reader

**Files:**
- Create: `internal/ingest/publish.go`
- Modify: `internal/ingest/ingest.go` (`schemePublish`, `parse`, `openInput`, `Env.Publish`, `Listens`), `internal/ingest/input.go` (`checkOptions` for `publish://`), `internal/ingest/rtsp.go` and `rtpframes.go` (the packet→frame loop of `rtspPull` factored into one type both a pull and a record session feed), `internal/vod/vod.go` (`Reserved` gains `publish`)
- Test: `internal/ingest/publish_test.go` (new), `internal/vod/vod_test.go` (one row)

**Interfaces:**
- Consumes: Task 3 (`publish.Registry`, `Slot`, the three publisher types), Task 5 (`ServerSession.ReadPacket`, `Announced`).
- Produces:

```go
// in Env:
Publish *publish.Registry // nil: publish.Default
// Listens reports whether rawURL is an input that listens: rtmp(s) mode=listen, srt mode=listener, udp. For config (R-TP5).
func Listens(rawURL string) bool
// rtpSource turns the packets of one RTSP session, pull or record, into frames (the body of today's rtspPull:
// observe, handleRTP, handleRTCP, pushAUs, awaitSync), given the session's Description and a packet func.
type rtpSource struct{ /* … */ }
func newRTPSource(desc rtsp.Description, next func(ctx context.Context) (rtsp.Packet, error), now func() time.Time) *rtpSource
```

The reader takes its stream's name from `Env.Stream` (Task 1). A `publish://` with an empty `Env.Stream` fails to open: `ingest: publish: no stream name`.

- [ ] **Step 1: Write the failing tests** with a private registry, fake publishers built over `rtmp` test conns, an `io.Pipe` of the fixture TS, and a scripted record session.

```go
func TestParsePublish(t *testing.T)            // "publish://" ok, Spec{Live, Passive}; "publish://x", "publish:///a", "publish://?a=1", "PUBLISH://" → errors naming the form; program/pids/headers refused with R-TP7's text
func TestPublishRTMP(t *testing.T)             // an RTMP publisher offered to the slot: frames match the FLV fixture's (MatchFrames as rtmp_listen_test does)
func TestPublishTS(t *testing.T)               // a TS publisher: frames match the TS fixture's
func TestPublishRTP(t *testing.T)              // a record session's packets: frames as TestRTSPPull's for the same RTP
func TestPublishSequence(t *testing.T)         // publisher 1 ends, publisher 2 (another protocol) follows: one ErrDiscontinuity between, Kinds as the second's
func TestPublishTakeover(t *testing.T)         // a silent publisher (> TakeoverIdle) is replaced; a sending one is not (the offer is refused ErrBusy)
func TestPublishStartBudget(t *testing.T)      // no publisher within timeout_sec: Open fails with "ingest: publish: no publisher within …"
func TestPublishMediaStamped(t *testing.T)     // LastMedia advances with each frame
func TestRTSPPullUnchanged(t *testing.T)       // every rtsp_test row passes through rtpSource unchanged
func TestReservedPublish(t *testing.T)         // vod: a mount named "publish" is refused with nameFormat's companion text
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Publish|RTSPPull' ./internal/ingest/`. Expect compile errors.
- [ ] **Step 3: Implement.** `publishReader` holds the slot; `Read` pulls frames from the current publisher's converter (`flvFrames`, `tsReader`, `rtpSource`), stamps `slot.Media()`, and on the publisher's end asks `slot.Next` within the input's budget; the RTMP converter is `rtmpListen`'s session code reused, not copied (a shared helper). The refactor of `rtspPull` is a move: no change of behaviour.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/ingest/ ./internal/vod/`. Expect a pass with every existing test unchanged.
- [ ] **Step 5: Commit** `feat(ingest): publish:// reads the stream's publisher from the shared listeners`

---

### Task 11: `internal/stream`, resolved specs and runtime streams

**Files:**
- Create: `internal/stream/runtime.go`
- Modify: `internal/stream/manager.go` (`Set.Templates`, `entry.raw`/`sp`/`runtime`/`template`, `load`, `plan`, `apply`, `publish`, `Get`, `List`, `AssetUsers`, `RefreshAsset`), `internal/stream/status.go` (`Template`, `Runtime`), `internal/stream/env.go` (`Env.OnRuntimeEnd`), `internal/events/types.go` (`Created.Runtime`/`Template`, `Deleted`, `StreamDeleted`'s type), the README event rows
- Test: `internal/stream/runtime_test.go` (new), `internal/stream/manager_test.go` (template rows)

**Interfaces:**
- Consumes: Task 2.
- Produces:

```go
// Set gains:
Templates []spec.Template
type RuntimeInfo struct {
	Name     string    `json:"name"`
	Template string    `json:"template"`
	Since    time.Time `json:"since"`
}
var (
	ErrNameTaken    = errors.New("stream: the name is taken")
	ErrNoTemplate   = errors.New("stream: no such template, or it takes no publish")
	ErrRuntimeLimit = errors.New("stream: runtime stream limit")
)
// Runtime end reasons.
const (
	EndIdle            = "idle"
	EndReplaced        = "replaced"
	EndTemplateRemoved = "template_removed"
)
func (m *Manager) StartRuntime(name, template string) error // judged as an edit; publishes stream.created{runtime, template}
func (m *Manager) StopRuntime(name, reason string) bool      // false: not a runtime stream; publishes stream.deleted{runtime, reason}
func (m *Manager) Runtime() []RuntimeInfo                    // by name
func (m *Manager) IsRuntime(name string) bool
func (m *Manager) Resolved(name string) (spec.Stream, bool)  // configured or runtime
func (m *Manager) Effective() []spec.Stream                  // resolved, every stream, by name
func (m *Manager) Templates() map[string]spec.Template
// Env gains:
OnRuntimeEnd func(name, template, reason string) // called after the stream left the set, never under edit
// events: type Deleted struct{ Runtime bool `json:"runtime,omitempty"`; Reason string `json:"reason,omitempty" events:"plain"` }
//         Created gains Runtime bool `json:"runtime,omitempty"` and Template string `json:"template,omitempty" events:"plain"`
// Status gains Template string `json:"template,omitempty"`, Runtime bool `json:"runtime,omitempty"`.
```

`Get`/`List` keep returning raw configured streams only. `plan` resolves every fresh stream with `set.Templates`, diffs resolved documents, keeps runtime entries (re-resolved), drops them with `replaced` or `template_removed` per R-TP10, and counts runtime streams in the `spec.MaxStreams` cap. `StartRuntime` takes `edit`, refuses `ErrNameTaken` (a configured or runtime name), `ErrNoTemplate`, `ErrRuntimeLimit` (the set at `spec.MaxStreams`, or the template's `MaxStreams` reached), judges the resolved spec, starts its supervisor.

- [ ] **Step 1: Write the failing tests** with the manager's test env (no real inputs: a `copy://`-free fake input as `manager_test.go` uses).

```go
func TestManagerResolves(t *testing.T)         // a stream with a template runs the resolved spec (Resolved has the template's outputs); Get returns the raw one
func TestManagerTemplateEdit(t *testing.T)
//   a template edit of outputs only: each inheriting running stream "outputs"; of dvr: "live"; of transcode.video: "rebuild";
//   a stream that overrides the edited unit: "unchanged"; ApplyResult-style outcomes list each; stream.updated published per stream
func TestRuntimeStart(t *testing.T)            // StartRuntime: running, IsRuntime, Runtime() lists it with its template; stream.created {runtime:true, template}; List() does not show it
func TestRuntimeRefusals(t *testing.T)         // configured name: ErrNameTaken; second start: ErrNameTaken; unknown template: ErrNoTemplate; max_streams 1 reached: ErrRuntimeLimit; 1000 streams: ErrRuntimeLimit
func TestRuntimeReplacedByConfig(t *testing.T) // a Replace adding the same name: runtime stopped "replaced", configured created; OnRuntimeEnd called once
func TestRuntimeTemplateRemoved(t *testing.T)  // a Replace removing the template's prefixes: stopped "template_removed"; editing its outputs: re-resolved "outputs"
func TestRuntimeStop(t *testing.T)             // StopRuntime "idle": gone, stream.deleted {runtime:true, reason:"idle"}; of a configured name: false
func TestRuntimeRaces(t *testing.T)            // 50 goroutines StartRuntime of one name: one nil, 49 ErrNameTaken; StartRuntime during Replace: serialised, no lost entry
func TestStatusTemplateFields(t *testing.T)    // status of an inheriting stream has template; of a runtime stream also runtime:true
func TestAssetUsersResolved(t *testing.T)      // an asset named only by a template is used by each inheriting stream and runtime stream
func TestConfigDeleteEventUnchanged(t *testing.T) // a configured stream's stream.deleted data is {}
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Manager|Runtime|Status|Asset' ./internal/stream/`. Expect compile errors.
- [ ] **Step 3: Implement** as described.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/stream/ ./internal/events/`. Expect a pass.
- [ ] **Step 5: Commit** `feat(stream): run resolved specs, and runtime streams beside the config's`

---

### Task 12: `internal/autopublish`

**Files:**
- Create: `internal/autopublish/doc.go`, `autopublish.go` (Service, Resolve, Publish), `rtmp.go` (the `rtmpsrv.PublishResolver`), `srt.go` (the `srtout.PublishHandler`), `rtsp.go` (the `Authorize` branch for ANNOUNCE and the `rtsp.Recorder`), `reap.go`, `collect.go`
- Test: `internal/autopublish/*_test.go`

**Interfaces:**
- Consumes: Task 3, Task 4, Task 5, Task 6, Task 7, Task 11.
- Produces:

```go
// Streams is what the service needs of the manager (stream.Manager implements it).
type Streams interface {
	Resolved(name string) (spec.Stream, bool)
	Get(name string) (spec.Stream, bool) // raw configured
	IsRuntime(name string) bool
	Runtime() []stream.RuntimeInfo
	Templates() map[string]spec.Template
	StartRuntime(name, template string) error
	StopRuntime(name, reason string) bool
}
type Options struct {
	Streams  Streams
	Sessions *sessions.Service
	Registry *publish.Registry
	Apps     func(protocol sessions.Output) string // the protocol's server app ("live" by default)
	Now      func() time.Time
}
type Request struct {
	Protocol sessions.Output
	Path     string // normalised, no query; never shown
	Query    sessions.Query
	Remote   netip.AddrPort
	Secure   bool
}
type Ticket struct {
	Name  string
	Grant sessions.Grant
}
var (
	ErrUnknown = errors.New("autopublish: unknown path")
	ErrTaken   = errors.New("autopublish: the name is taken")
	ErrBusy    = errors.New("autopublish: the stream has a live publisher")
	ErrLimit   = errors.New("autopublish: runtime stream limit")
	ErrRefused = errors.New("autopublish: refused") // a token reason; errors.Is finds sessions' error too
)
const (
	IdleTimeout   = 30 * time.Second
	ReapInterval  = 5 * time.Second
)
func New(opt Options) *Service
func (s *Service) Resolve(r Request) (Ticket, error)          // R-TP8 then R-TP9 then R-TP10's create
func (s *Service) Publish(t Ticket, p publish.Publisher) error // OpenPublish (kick = p.Close), Registry.Offer, CloseWith on p.Done
func (s *Service) RTMP() rtmpsrv.PublishResolver
func (s *Service) SRT() srtout.PublishHandler
func (s *Service) AuthorizeRTSP(req rtsp.AuthRequest) (grant any, ok bool) // ANNOUNCE only; any other method returns (nil, true) unchanged for the caller to chain
func (s *Service) Record(ctx context.Context, sess *rtsp.ServerSession)   // the rtsp.Recorder body
func (s *Service) Reap(now time.Time)                                      // one pass of the reaper
func (s *Service) Run(ctx context.Context)                                 // Reap every ReapInterval until ctx ends
func (s *Service) Collect(w *metrics.Writer)
```

Order in `Resolve`: split path (`nameOf`) → classify by R-TP8 → `ErrUnknown`/`ErrTaken` counted, token not read → `AuthorizePublish` (counted by sessions) → `Registry.Busy` (`busy`) → `StartRuntime` for a new name (`ErrRuntimeLimit` → `limit`; `ErrNameTaken` from a lost race → the existing stream's path again, once; any other error → `failed`). `no_reader` is counted when a parked publisher times out, through the registry's expiry callback (Task 3's `Registry.OnExpire`). Refusals are counted through `Sessions.CountRefusedPublish`; nothing is logged. A created runtime stream is logged once at info: `autopublish: runtime stream created` with `stream` and `template` only. `Reap` stops each runtime stream whose `LastMedia` (or creation time, before any) is older than `IdleTimeout` (`EndIdle`). SRT: an encrypted request is refused `encrypted`; an accepted one becomes `publish.TS{R: conn}`. RTSP: the ANNOUNCE grant is the `Ticket` (a `RecordRefusal` with 404 for `unknown`/`taken`); `Record` offers `publish.RTP{S: sess}` and returns when it ends.

- [ ] **Step 1: Write the failing tests** with a fake `Streams`, a real `sessions.Service` (fake clock) and a private registry.

```go
func TestResolveOrder(t *testing.T)
//   apps live; templates cams (prefix "cams") and hd (prefix "x/hd"); configured "cam9" with publish:// and template cams; configured "cam8" without publish://:
//   live/cam9 → cam9; cams/cam9 → cam9; x/hd/cam9 → ErrTaken; live/cam8 → ErrTaken; cams/new1 → StartRuntime(new1, cams); x/hd/new2 → (new2, hd);
//   other/new3, cams/a/b, cams/Bad → ErrUnknown; live/new4 → ErrUnknown (no stream, live no prefix)
func TestResolveRefusals(t *testing.T)         // each token reason and unknown/taken/busy/limit counted once under its protocol; StartRuntime not called for any of them
func TestRefusedCreatesNothing(t *testing.T)   // 10 000 distinct names without a token: StartRuntime never called; a capturing logger saw no line
func TestCreateRace(t *testing.T)              // two Resolves of one new name: one StartRuntime succeeds, the other gets the stream and then ErrBusy at Publish
func TestPublishSessionLifecycle(t *testing.T) // Publish opens a publish session; the publisher's Done ends it with the output's reason; a Kick closes the publisher
func TestReapIdle(t *testing.T)                // LastMedia 29 s old: kept; 31 s: StopRuntime(name, "idle"); configured streams never reaped
func TestRTMPResolver(t *testing.T)            // Resolve via the rtmpsrv adapter: the query reaches the token check; the sink's Busy is the registry's
func TestSRTHandler(t *testing.T)              // an encrypted request: REJ_RESOURCE, "encrypted" counted; a refused token: REJX_UNAUTHORIZED; unknown: REJ_RESOURCE
func TestRTSPAuthorize(t *testing.T)           // ANNOUNCE ok → a Ticket grant; unknown → a 404 RecordRefusal; bad token → 403; DESCRIBE passes through untouched
func TestRequestHidden(t *testing.T)           // %v, %+v, %#v, slog and json of Request and Ticket show protocol and name only; the path is in none
func TestCollect(t *testing.T)                 // R-TP18's runtime series, by template; ended_total by reason
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/autopublish/`. Expect compile errors.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/autopublish/`. Expect a pass, coverage ≥ 85 %.
- [ ] **Step 5: Commit** `feat(autopublish): route every push to its stream, create runtime streams, reap idle ones`

---

### Task 13: `internal/api`

**Files:**
- Modify: `internal/api/api.go` (`Backend`: `Resolved`, `Runtime`; the `/resolved` route; `codeRuntimeStream`), `internal/api/streams.go` (list, delete, resolved), `internal/api/sessions.go` (mint `action`, the `direction` filter, `Sessions.Mint`'s signature), `internal/api/assets.go` (`AssetInUseError.Templates`), `internal/api/openapi.json`, `internal/api/openapi_test.go`
- Test: `internal/api/streams_test.go`, `sessions_test.go` (new rows)

**Interfaces:**
- Consumes: Task 7, Task 11.
- Produces:

```go
// Backend gains:
Resolved(name string) (spec.Stream, bool)
Runtime() []stream.RuntimeInfo
MayMintName(name string) bool // config, runtime, or some template has prefixes (R-TP16)
// The api's Sessions interface already has Task 7's Mint(action, …); the route now passes the body's action.
```

- [ ] **Step 1: Write the failing tests** with the fake backend.

```go
func TestListRuntime(t *testing.T)             // {"streams":[raw…], "runtime":[{"name","template","since"}]}; runtime names not in "streams"
func TestGetRuntimeIs404(t *testing.T)
func TestResolvedRoute(t *testing.T)           // configured and runtime: the resolved document, redacted (an inherited push key masked); unknown: 404; no ETag header; viewer may read
func TestDeleteRuntime(t *testing.T)           // 409 runtime_stream with R-TP16's text; a configured name: as before
func TestMintPublish(t *testing.T)
//   action "publish" → Mint(token.Publish, …); absent → Play; "other" → 400; a name in no config but a prefix template exists → 200;
//   without any prefix template → 404; a token user's allowlist applies to both actions
func TestSessionsDirectionFilter(t *testing.T) // ?direction=publish|play; another value → 400
func TestAssetInUseTemplates(t *testing.T)     // the 409 body lists templates
func TestOpenAPIMatchesRoutes(t *testing.T)    // unchanged test, passes with the new route and schemas
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/api/`. Expect compile errors.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/api/`. Expect a pass.
- [ ] **Step 5: Commit** `feat(api): runtime streams, resolved documents, publish tokens`

---

### Task 14: The server's wiring

**Files:**
- Modify: `internal/server/server.go` (build `autopublish`, `publish.Default`; `RegisterResolver` on both RTMP listeners; `srtout.Options.Publish`; the RTSP handler wrapped as a `Recorder` and `Authorize` chained ANNOUNCE → autopublish, others → sessions; `Run` starts `autopublish.Run` and stops it before the manager; `config.Options.Listens = ingest.Listens`; `Env.OnRuntimeEnd` → `sessions.Forget`, DVR `Configure`), `internal/server/apply.go` (`stream.Set.Templates`; `PutStream` with `Same`; `Forget` for deleted names; `Resolved`, `Runtime`, `MayMintName`), `internal/server/sessions.go` (`collectSessions` over `Manager().Effective()`; mint action), `internal/server/collect.go` (autopublish's series), `internal/server/assets.go` (templates in use), the DVR wiring M6.2 added (`/dvr/` lookup through `Resolved`; `Library.Configure` from `Effective()`), `cmd/openstreamer/openstreamer.example.yaml` (a commented template and `publish://`)
- Test: `internal/server/autopublish_test.go` (new), `internal/server/apply_test.go` (template rows)

**Interfaces:**
- Consumes: every task above. Produces nothing new.

- [ ] **Step 1: Write the failing tests** with the in-process server of `server_test.go` and the M4a fixture.

```go
func TestServerTemplateApply(t *testing.T)       // PUT /config adding a template; a stream naming it runs its outputs; GET /streams/{name} raw; /resolved full
func TestServerRTMPAutopublish(t *testing.T)     // a gortmp-free test publisher (pkg/rtmp client) pushes cams/cam1?token=T: runtime cam1 plays HLS within 10 s; runtime list shows it
func TestServerRTMPSAutopublish(t *testing.T)    // the same over RTMPS with the test certificate
func TestServerSRTAutopublish(t *testing.T)      // a gosrt caller with m=publish: cam2 plays over HTTP-TS
func TestServerRTSPAutopublish(t *testing.T)     // pkg/rtsp-scripted ANNOUNCE/RECORD over TCP: cam3 plays
func TestServerPutOverRuntime(t *testing.T)      // PUT /streams/cam1 while runtime: created, runtime ended "replaced"
func TestServerSessionsMetricRuntime(t *testing.T) // openstreamer_stream_sessions has cam1's series while it lives, none after it ends
func TestServerDVRRuntime(t *testing.T)          // a recording template: /dvr/cam1/ serves while it lives, 404 after; the directory remains
func TestServerEveryMediaRouteGated(t *testing.T) // M6.4's test, unchanged
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Template|Autopublish|Runtime|DVRRuntime|PutOver' ./internal/server/`. Expect failures.
- [ ] **Step 3: Implement.** Stop order: `autopublish.Run` ends and `publish.Default.Close()` runs before the manager stops (no publisher is parked into a stopping stream); then M6.3/M6.4's order.
- [ ] **Step 4: Run** `make test`. Expect a pass; `go test -count=1 ./cmd/openstreamer/` passes with the edited example.
- [ ] **Step 5: Commit** `feat(server): templates, auto-publish on RTMP, RTMPS, SRT and RTSP`

---

### Task 15: The e2e scenarios, peers and CI

**Files:**
- Create: `internal/e2e/m65_test.go`, `internal/e2e/m65_peers_test.go`
- Modify: `scripts/test-ci-peers.sh` (the new scenarios' names, if it lists them), `.github/workflows/*` only if a job lists test names

- [ ] **Step 1: Write the scenarios** on the whole server, the looped fixture, and `internal/testpeer`.

```go
func TestM65Inheritance(t *testing.T)
//   a template (HLS, DASH, a 2-rung ladder, a watermark, DVR 1 h, play_auth); streams: one inheriting all, one with dvr: {}, one with outputs: {httpts: true},
//   one with transcode: {video: {copy: true}} and watermark: {}; each serves exactly what R-TP2 says; the protected ones refuse without a play token;
//   a template edit of outputs reaches the inheriting stream as "outputs" with its HLS viewer kept; the config file still holds the raw entries
func TestM65Lifecycle(t *testing.T)
//   ffmpeg publishes cams/cam1?token=T over RTMP: runtime stream, plays HLS; ffmpeg killed: the stream ends 30±5 s later (stream.deleted reason idle);
//   ffmpeg again within 10 s of the first's end: the same stream continues (one stream.created in all); max_streams 1: a second name refused "limit"
func TestM65Protocols(t *testing.T)            // one row per protocol: RTMP, RTMPS, SRT (both ID forms), RTSP TCP, RTSP UDP; each runtime stream plays on HLS and RTSP
func TestM65ConfiguredPublish(t *testing.T)    // a configured stream with publish:// then a pull backup: ffmpeg publishes live/cam5 over each protocol in turn; with no publisher, the backup is active (R-TP20)
func TestM65Kick(t *testing.T)                 // the publish session listed with direction publish; DELETE it: ffmpeg's connection ends within 2 s, a reconnect is refused for 60 s
func TestM65Expiry(t *testing.T)               // a publish token expiring 5 s in: the publisher ends within 2 s of exp, reason token_expired
func TestM65NoLeak(t *testing.T)
//   debug log, /metrics, the event file target, the session list, the status and /resolved, while publishing with a token and while refused (bad token, a path that
//   is an RTMP key under a prefix): no token text, no refused path, no host path appears
func TestM65Churn(t *testing.T)                // 200 runtime names created and reaped (fake reap through a test hook on the server): sessions' per-name state and the publish registry return to empty; goroutine count returns to baseline (±5)
func TestM65Events(t *testing.T)               // stream.created{runtime,template}, session.started{direction:publish}, session.ended, stream.deleted{runtime,reason}: each reaches an HTTP target (TestM63/EveryKindPublished extended)
```

- [ ] **Step 2: Peers.** `m65_peers_test.go`: Task 0's command forms for ffmpeg (host and 6.1.1) and GStreamer 1.24 sinks, each publish played back by ffprobe within 30 s; the rows Task 0 dropped are absent and named in the hand-over.
- [ ] **Step 3: Run** `go test -count=1 -run M65 ./internal/e2e/` on the host, then `make test-ci-peers ARGS='-run M65'`. Expect a pass in both.
- [ ] **Step 4: Commit** `test(e2e): templates and auto-publish end to end (M6.5)`

---

### Task 16: Docs

**Files:**
- Modify: `README.md` (the stream reference in its new shape with the X13 table of units and off values; the `templates` section key by key; `publish://`; auto-publish per protocol with the token forms of R-TP9 and an OBS example; runtime streams and their 30 s; the API changes; the metrics; the event fields; the migration list of R-TP3), `docs/REBUILD_PLAN.md` (an "M6.5" section in the milestones' style: rulings one line each, "Out of M6.5", the Peers table as measured; the M6 row marked done; Backlog rows of "Out of M6.5"), `docs/superpowers/plans/2026-11-29-m6-cross-rulings.md` (X13, by the controller), `SECURITY.md` (publish tokens, what a runtime stream can cost, DVR on a prefix template), `cmd/openstreamer/openstreamer.example.yaml`, `CLAUDE.md` of the rebuild tree if it lists packages (`internal/publish`, `internal/autopublish`) and the "when adding a Stream field" checklist (add: "and as a unit in `spec.Resolve` and X13")
- [ ] **Step 1: Write them.** Then `go test -count=1 ./cmd/openstreamer/ ./internal/events/` (the example and `TestREADMEListsEvents` pass).
- [ ] **Step 2: Check** every key, route and metric this plan adds is in the README: `grep -n 'templates:\|prefixes\|max_streams\|publish://\|/resolved\|runtime_streams\|publish_refused_total\|publish_sessions\|direction' README.md` shows each.
- [ ] **Step 3: Commit** `docs: templates and auto-publish (M6.5)`

---

## Frozen behaviour: intended exceptions

Listed in Global Constraints (1 to 7). Anything else that changes for a config without templates, `template` keys and `publish://` inputs is a defect.

## Hand-over: M6b, M6c, M7

- **Console (M6b).** Templates are edited in the config editor (no route); a stream page shows the raw record (`GET /streams/{name}`, ETag) and the effective one (`/resolved`) side by side, with `template` and `runtime` from `/status`; the stream list has the `runtime` array; a runtime stream offers "make permanent" (`PUT /streams/{name}` with its resolved document or `{name, template}`) and "kick publisher" (`/sessions?direction=publish&stream=`); the token dialog mints `action: publish` too. The X13 table is the editor's help text for each unit's off value.
- **Docs (M6c).** The X13 table and R-TP8's resolution order are reference pages; the R-TP3 migration list goes in the upgrade guide.
- **M7 soak.** A runtime stream churn row (publishers that come and go every few minutes) belongs in the soak plan.
- **Future stream fields.** Every new stream field is a unit of X13, or says why not, and gets a `Resolve` row in `TestResolveUnits`.

## Open questions for the controller

Each with the default this plan is written on.

1. **Sticky protection** (R-TP2): `play_auth` OR-ed and `srt_passphrase` inherited even when a stream writes its own `outputs`. This departs from the pure module-level rule of the proposal. *Default: sticky.* The alternative (pure module rule) lets `outputs: {hls: true}` silently unprotect a stream of a protected template.
2. **`outputs` is one unit, `push` inside it** (R-TP2). *Default: one unit*, so a push list has an off value. The alternative is field-level outputs, which needs an off form for every field.
3. **Publish always needs a token** (R-TP9); v1 allowed open templates. *Default: always.* An `open_publish: true` template key is a later, additive change.
4. **Schema break without migration** (R-TP3): `transcode.renditions` → `transcode.video.renditions`, `watermark` to the top level, `thumbnail` on only with `interval_sec > 0`, config `version` stays 1. *Default: break* (v2 unreleased).
5. **A runtime stream's name is the path's last segment** (R-TP8), so two templates cannot have a live `cam1` at once. *Default: last segment.* The alternative names it `cams-cam1`.
6. **SRT publish shares `server.srt.listen` and is unencrypted** (R-TP12). *Default: shared, unencrypted; a publish passphrase in the Backlog.*
7. **DVR on runtime streams** (R-TP17). *Default: allowed*, bounded by `max_streams` and the template's `dvr.max_size_mb`.
8. **Viewers cannot list templates** (no `GET /api/v1/templates`; R-TP5). *Default: none*; `/resolved` shows what a stream inherits.
