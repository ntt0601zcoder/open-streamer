# M6.5: Templates and Auto-publish Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A stream may name a template and inherit every module it does not write; a publisher that pushes to `<prefix>/<name>` over RTMP/RTMPS, SRT or RTSP RECORD gets a runtime stream named by the whole path joined with `-` (`cams/cam1` → `cams-cam1`), built from the prefix's template (with a publish token when the template asks for one), which lives in memory only and ends 30 s after its publisher has gone.

**Architecture:**
- **One inheritance rule, applied on a copy at read time** (`spec.Resolve`). The config file, `GET /api/v1/streams` and every ETag keep the raw record; the manager runs, diffs and reports the resolved one. Templates are a config section (`templates`), edited through `/api/v1/config` like every section.
- **The stream schema stays as it is (the user, 2026-12-06).** `internal/spec` changes only Go types where the JSON/YAML users write is unchanged: a unit that can be absent becomes a pointer (absent = inherit), each unit gets an off value a stream can write, and `transcode` is three units (`renditions`, `audio`, `watermark`) (Task 1, a pointer and off-value change).
- **`publish://` is a new input:** "the publisher of this stream's name on the server's shared listeners". `internal/publish` is a server-owned rendezvous of named slots: the protocol servers offer publishers (an RTMP conn, an SRT conn carrying TS, an RTSP record session), the `publish://` reader takes them. Each publisher owns its read loop (a pump into a bounded channel, with backpressure on the peer), so a reader that closes (a rebuild) detaches from the channel only and leaves its publisher parked for the next reader.
- **`internal/autopublish` decides every push:** it maps the path to a stream (configured, runtime, or a runtime stream to create), applies the route's publish auth, creates the runtime stream through the manager, hands the publisher to the slot and opens a publish session. It reaps idle runtime streams.
- **The three protocol servers each get one hook:** `rtmpsrv` a per-listener publish resolver (the publish twin of `PlayGate`, asked in `reserve`), `srtout` a publish handler for `m=publish` stream IDs on the shared SRT listener, `pkg/rtsp` ANNOUNCE/SETUP(record)/RECORD with `Authorize` asked for `ANNOUNCE` and an optional `Recorder` handler, which `rtspplay` forwards.
- **Publishers are sessions** (direction `publish`) in M6.4's service: listed, kicked, held, ended at their token's expiry, announced by `session.started`/`session.ended` with a `direction` field.

**Tech Stack:** Go 1.26, stdlib; pion/rtp, pion/sdp, datarhei/gosrt, go.yaml.in/yaml/v3 as today. Peers: ffmpeg 8 on the host; ffmpeg 6.1, GStreamer 1.24 (and VLC 3.0.20 where it can publish) in `make test-ci-peers`.

**Spec:**
- `docs/REBUILD_PLAN.md`: the M6 row (line ~938), §3 (architecture, invariants), the Backlog, and the hand-overs of M6.1 ("a VOD name may not be an input scheme"), M6.3 (~2418, ~3734: runtime streams' and publishes' events; "M6.5, which routes by `streamid`, must redact publish keys there") and M6.4 (publish tokens).
- `docs/superpowers/plans/2026-11-29-m6-split.md`: the M6.5 row and the seams.
- `docs/superpowers/plans/2026-11-29-m6-4-sessions.md`, "Hand-over: M6.2, M6.5 and M6b" (R-SE17, R-SE2, R-SE5, R-SE8, R-SE10, R-SE11, X10).
- `docs/superpowers/plans/2026-11-29-m6-2-dvr.md` and its server wiring on `m6.2/impl` (8e27d93: `internal/server/dvr.go`'s `dvrStreams`, `dvrAllowed`, `timeshiftInfo`, `DVR`), merged before this plan (X11); the user's amendment of the timeline (no gap reasons).
- `docs/superpowers/plans/2026-11-29-m6-cross-rulings.md` (X1–X12). This plan adds **X13** (below), which the controller copies there.
- The user's decision of 2026-12-06 (the stream schema stays; `thumbnail: {}` becomes off, D1) and the controller's rulings D2–D4; the pre-flight scan `.superpowers/sdd/2026-12-01-m6-5-templates-autopublish/preflight.md`.
- The user's proposal for template inheritance (2026-12-01) and the user's answers of 2026-12-01 to this plan's first open questions (pure module rule, per-template publish auth, names from the whole path, DVR on runtime streams), recorded as rulings below.
- Review rounds 1 to 6: `.superpowers/plan-review-r1.md` to `-r6.md`; the user's answers of 2026-12-01 to open questions 9 to 11 and the controller's ruling on r2's N4.
- v1, for behaviour only, never for code: `internal/domain/template.go` (`ResolveStream`, prefixes, `TemplateAcceptsPush`), `internal/autopublish` (matcher, `ResolveOrCreate`, the 30 s idle reaper), `publish://` inputs, `internal/mediaauth`.

---

## X13 (cross-ruling, for the cross-rulings doc)

- **X13 (M6.5, from the user's proposal and answers; units revised 2026-12-06 when the user kept the stream schema as it is) Template inheritance.** A stream names at most one template (`template: <name>`); templates do not chain. Resolution is a pure function on a copy (`spec.Resolve`), done at read time; the store, `GET /api/v1/streams` and ETags keep the raw record, and nothing ever persists or returns the merged form except `GET /api/v1/streams/{name}/resolved`. The stream schema is unchanged: units are existing fields. The stream inherits **every module** of its template, `dvr` included. A module is an **override unit**: a unit the stream writes replaces the template's whole unit, with no exception; a unit it omits comes from the template. The units are `inputs`, `layout`, `audio_language`, `transcode.renditions` (the video ladder), `transcode.audio`, `transcode.watermark` (the `transcode` block is three units, never one), `thumbnail`, `dvr`, `outputs` (with `push`, `play_auth` and `srt_passphrase` inside it: a stream that writes `outputs` replaces the template's protection too). Disabling an inherited unit is writing its off value: `dvr: {}` (or `{retention_hours: 0}`), `thumbnail: {}` (a thumbnail is on only with `interval_sec > 0`), `transcode: {renditions: []}` (no ladder), `transcode: {audio: {copy: true}}`, `transcode: {watermark: {}}`, `audio_language: ""`, `layout: [video, audio]`, `outputs: {}`. `inputs` and `layout` are written when non-empty (an empty list is the same as an absent one); `renditions` is written when present, `[]` included. `inputs` has no off value. `name`, `disabled` and `template` are the stream's own. Every M6 module that adds a stream field adds it as a unit here (or says why not).

---

## Rulings (R-TP)

Each ruling ends with what it costs if it is wrong.

- **R-TP1 (scope and exit criterion).** M6.5 is done when:
  1. a stream with `template: t` runs with t's modules except those it writes, a template edit reaches every running stream that inherits from it with the smallest change (`outputs`, `live` or `rebuild`, as for a direct edit of the resolved document), and the config file and `GET /api/v1/streams` still hold and show the raw record;
  2. every off value of X13 round-trips: written through `PUT /api/v1/streams/{name}`, stored by `config.SetStream`, read back by `GET`, it turns the inherited unit off, and absent it inherits again;
  3. ffmpeg (8 and 6.1) and GStreamer 1.24 publishing to `<prefix>/<name>` (with `?token=T` when the template has `publish_auth`) over RTMP, RTMPS, SRT (both stream-ID forms), RTSP RECORD (TCP; UDP on the plain listener) and RTSPS RECORD each create the runtime stream `<prefix joined>-<name>` that plays on every output its template serves, within 10 s of the publisher's start;
  4. on a `publish_auth` template, a push with no token, a bad, expired, play-action or other-stream token is refused; on any template, a push to an unknown path or to a name a configured stream holds without `publish://` is refused; each creates nothing and leaves no log line, no event and no metric label holding the path or the token;
  5. the runtime stream is never written to the config file, appears in `GET /api/v1/streams`' `runtime` list, `/status`, `/resolved`, `openstreamer_stream_sessions` and `GET /api/v1/sessions` (its publisher as a `publish` session), ends 30 s (±5 s) after its publisher stopped sending, and comes back on the next push;
  6. kicking the publish session disconnects the publisher on every protocol and refuses it, from that address for that stream on every protocol, for 60 s; a publish token's expiry ends it within 2 s;
  7. a template edit that rebuilds an inheriting runtime stream (a transcoding one included) keeps its RTMP, SRT and RTSP publisher connected (R-TP14); an RTMP publisher's pump drops nothing and the new generation starts at the first key frame after the old one's last frame (the clock's key gate drops the rest of that GOP), an SRT or UDP RTP one resumes after one discontinuity;
  8. a configured stream with a `publish://` input takes a publisher at `<app>/<name>` on each protocol, with a token;
  9. a template's `play_auth` protects its streams' `/dvr/` archives: every DVR lookup reads the resolved stream (R-TP17);
  10. with no `templates` section, no `template` key and no `publish://` input, every test that exists when Task 1 starts passes after Task 1's edits of Go literals and of the texts that expect a thumbnail from `thumbnail: {}` (frozen behaviour), and every playlist, manifest and segment is byte-identical.
  - *If wrong:* a criterion is added; nothing built is undone.
- **R-TP2 (the inheritance model; X13; the user's proposal and answer 1).** As X13. The rulings it needed:
  - **Units.** `inputs`, `layout`, `audio_language`, `transcode.renditions`, `transcode.audio`, `transcode.watermark`, `thumbnail`, `dvr`, `outputs`. Every pointer unit is written when it is non-nil; `inputs` and `layout` when non-empty; `renditions` when non-nil (`[]` is written: no ladder, ruling D3). A stream that writes `transcode: {audio: {copy: true}}` under a template with renditions keeps the template's renditions and watermark.
  - **`inputs` and `renditions` are never merged by index or key**: a stream that writes `inputs` or `renditions` replaces the whole list. *Why:* a merge by index would make a reordering in the template change which source a stream reads.
  - **`outputs` is one unit, `push`, `play_auth` and `srt_passphrase` included** (the user's answer 1: no sticky field; the controller, 2026-12-06: a template's or a stream's `srt_passphrase` follows this pure module rule, inherited with `outputs` and replaced by a stream that writes `outputs`, and the README says how). A stream that writes `outputs` replaces the template's switches, pushes and protection. *Cost:* `outputs: {hls: true}` under a protected template serves that stream without a token; the README says so beside the X13 table, and `/resolved` shows it. Its `/dvr/` archive follows the same resolved `play_auth` (R-TP17).
  - **No chains, one template.** A template has no `template` key. *Why:* resolution stays one step and its errors name one place.
  - **Validation.** A template is checked for shape only (each field's own rules); the cross-field rules (inputs 1 to 8, the watermark needs a ladder, encoded audio needs renditions, `play_auth` needs a secret, …) are checked on every **resolved** stream, configured or runtime. A template with `prefixes` is also checked by resolving a probe runtime stream from it (R-TP5).
  - A reflective test (`TestResolveCoversEveryField`) fails when a `spec.Stream` field other than `name`, `disabled` and `template`, or a `spec.Transcode` field, has no `Resolve` row.
  - *If wrong (a unit should be finer):* a unit splits into two in `Resolve` and X13; documents stay valid.
- **R-TP3 (pointers and off values on the unchanged schema; Task 1; the user's decision of 2026-12-06, D1, and the controller's D2–D4).** The JSON/YAML a user writes is unchanged: every text HEAD accepts decodes to the same document. Only Go types and two meanings change:
  - **Pointers** where "absent" must differ from "written off": `AudioLanguage *string`, `Transcode.Audio *Audio`, `Outputs *Outputs`, all `omitempty`; `inputs` gains `omitempty` (output only). `renditions` stays a slice whose nil (absent) and `[]` (written) differ: `clone`, `normal` and `Redacted` keep the two apart.
  - **Off values that HEAD refused are now accepted** (additive): `transcode: {renditions: []}` is no ladder (D3; HEAD wanted 1 to 8), `transcode.watermark: {}` is off (HEAD wanted exactly one of text and image).
  - **A resolved transcode with no renditions is no ladder:** no transcoder runs; an encoded audio is refused (`transcode.audio: encoding audio needs transcode.renditions; add a copy rendition to keep the source video`); a drawing watermark is refused (`transcode.watermark: needs transcode.renditions`); a copy audio, or none, is accepted. With renditions and no audio, audio is encoded with HEAD's defaults (`AudioOf()`). A copy audio that sets other fields is accepted as at HEAD (D4).
  - **`thumbnail: {}` is off (D1, the user):** a thumbnail is on only when `interval_sec > 0`. A written thumbnail is validated whether on or off (`{quality: 1000}` is still refused), so an out-of-range value never hides behind the off form. This is a **meaning change** of a text users write (HEAD: on, every 10 s), frozen exception 1; every repo text that writes `thumbnail: {}` or a Go `&spec.Thumbnail{…}` without `IntervalSec` and expects a thumbnail sets `interval_sec` (Task 1). `picture.Thumbnail.Resolved`'s 10 s default becomes unreachable from a spec and stays.
  - **Responses may omit absent units (D2):** `GET /streams` and `/{name}` no longer write `"outputs": {}`, `"audio": {}` or `"inputs": []` for a unit the record does not hold; a written `audio_language: ""` is now shown. Frozen exception 1.
  - **Helpers** replace every presence test the compiler cannot find: `Ladder()` (renditions, nil when none) for every `sp.Transcode != nil`, `AudioOf()`, `Language()`, `Out()` (a raw `Outputs` read safely), `Thumbnails()` for every `sp.Thumbnail != nil`, `Watermarked()` (`Transcode.Watermark` sets text or image).
  - *Cost:* every config text that wrote `thumbnail: {}` stops making thumbnails until it sets `interval_sec`; Go literals of the three pointers change. *If wrong (D1):* `IntervalSec *int` makes `{}` on again and `{interval_sec: 0}` the off form, with the same JSON.
- **R-TP4 (raw and resolved).**
  - `spec.Resolve(s Stream, t *Template) Stream` is pure and returns a deep copy; `t == nil` returns a copy of `s` with `Outputs` filled. The resolved copy keeps `Template` (for display).
  - **What sees which.** Raw: the config file and `config.SetStream`, `GET /api/v1/streams` and `/{name}`, the ETag, `If-Match`, the "unchanged" test of `PutStream`. Resolved: the manager (runs, judges, diffs, reports), `/status`, `/resolved`, the outputs, the sessions lookups (live and `/dvr/`), metrics, assets in use, DVR (`dvrStreams`, `dvrAllowed`, `timeshiftInfo`, the DVR route), and the masks of a `PUT`: `PutStream` resolves a mask against the stored stream's **resolved** document (`Manager().Resolved(name)`, runtime included), so a document taken from `/resolved` (inherited push keys and passphrase masked) can be written back as the stream's own.
  - **Two normal forms.** `normal()` (ETag, `Same`) keeps the presence of every unit and folds only empty slices and maps to nil: `dvr: {}` and no `dvr` differ, and `layout: [video, audio]` and no `layout` differ, so their ETags differ and a `PUT` of either is not "unchanged". `Diff` folds the off values and the defaults before comparing (no DVR = `dvr: {}`; any thumbnail with `interval_sec` 0 = none; a transcode with no renditions = none, its audio and watermark ignored; `transcode.watermark: {}` = none; no language = `""`; `layout` `[video, audio]` = none; nil `Outputs` = `&Outputs{}`) and ignores `Template`. Its live set is HEAD's: inputs, `audio_language`, `dvr`, and `transcode.watermark` when both have a ladder. M6.2's rule "no DVR and a DVR that sets nothing are equal" holds in `Diff`, no longer in `normal`.
  - `spec.Stream.Same(o) bool` is `reflect.DeepEqual` of the two `normal()` forms. `server.PutStream` uses it where it used `spec.Diff(cur, sp) != ChangeNone`.
  - **Manager.** It holds both per stream (`entry.raw`, `entry.sp`); `Get`/`List` return raw configured streams (unchanged meaning, so the API is unchanged); `Resolved`, `Effective`, `Status` give resolved ones, runtime streams included.
  - **`GET /api/v1/streams/{name}/resolved`** (viewer): the resolved document, `Redacted()`, for a configured or a runtime stream; 404 otherwise. No ETag (it is no stored document).
  - *If wrong:* the manager is the only consumer of the resolved form; moving resolution elsewhere is local.
- **R-TP5 (the `templates` section).**

  ```yaml
  templates:
    - name: cams                 # spec.ValidName; unique among templates (may equal a stream name)
      prefixes: [cams]           # auto-publish paths (R-TP8); optional
      publish_auth: true         # prefix publishes need a publish token (R-TP9); default false: open
      max_streams: 50            # runtime streams of this template at once; required (1 to 1000) when publish_auth is off (R-TP10)
      inputs: [{url: "publish://"}]
      transcode: {renditions: [...]}
      outputs: {hls: true, dash: true, play_auth: true}
      dvr: {retention_hours: 24, max_size_mb: 4096}
      # and layout, audio_language, thumbnail; transcode's audio and watermark
  ```

  - `spec.Template` has the units of a stream plus `Name`, `Prefixes`, `PublishAuth`, `MaxStreams`; no `disabled`, no `template`. At most `MaxTemplates = 100`; `MaxPrefixes = 8` per template; `max_streams` 0 to `spec.MaxStreams`.
  - **An open template needs a cap (controller ruling on r2's N4).** A template with `prefixes` and without `publish_auth` must set `max_streams` from 1 to `spec.MaxStreams`: `templates[0] (cams).max_streams: an open template needs a cap (1 to 1000)`. *Cost:* one more key for an open template. *Why:* open is the default (the user's answer 10), and open with no cap lets anyone who reaches a listener start up to 1000 transcoders.
  - `publish_auth` and `max_streams` mean nothing without `prefixes`, and are refused there: `templates[0] (t).publish_auth: needs prefixes`, `templates[0] (t).max_streams: needs prefixes`.
  - **A template with `prefixes`** must hold exactly one `publish://` input, no listen input (an `rtmp(s)://…?mode=listen`, an `srt://…?mode=listener`, a `udp://` listen: `templates[0] (cams).inputs[1]: a template with prefixes cannot hold a listen input: every runtime stream would claim it`), and no push (`templates[0] (cams).outputs.push: a template with prefixes cannot push: every runtime stream would push to the same target`). A probe runtime stream `Resolve(Stream{Name: "probe-x", Template: name}, &t)` must pass `Validate`: `templates[0] (cams): a runtime stream of it would be invalid: <the field's error>`; what only the manager judges (VOD mounts, claims) is judged by `StartRuntime` and counted `failed` (R-TP18). With `publish_auth` it needs `sessions.token_secret`: `templates[0] (cams).publish_auth: needs sessions.token_secret`; so does its `outputs.play_auth` (`templates[0] (cams).outputs.play_auth: needs sessions.token_secret`, the controller's ruling during Task 8, fix 14cfd58). A prefix may not overlap a protocol app, whole apps compared segment by segment (`PrefixesOverlap`; an app may hold an inner `/`, `media/live`): `templates[0] (cams).prefixes[0]: overlaps server.rtmp.app`.
  - **A stream's `template`** must name a template of the same config: `streams[3] (cam): template: no template named "camz"`. Removing a template that streams name is refused (422) for the same reason; the error names each stream.
  - **Lenient start (R-D4's rule extended).** A template that fails its checks is left out and reported (`templates[1] (cams): …`), and every stream naming it is left out and reported (`streams[3] (cam): template: cams was left out`). Strict `Parse` reports both.
  - **Secrets.** `config.Mask` already masks the document by key and URL rules, so templates are masked with no change. `config.Unmask` gains one resolver, `resolveTemplates`: masks in a template entry resolve against the stored template of the same name exactly as a stream entry's do (`resolve`, parametrised by the entry-reference prefix), and are refused as `templates[0] (cams).outputs.srt_passphrase: …` (X6a: one resolver appended, no new secret key).
  - **Assets.** A template that names an asset blocks its delete like a stream does: `AssetInUseError` gains `Templates []string`; `RefreshAsset` reaches the resolved streams (runtime included) that use it.
  - No CRUD route: the section is edited through `/api/v1/config` (brief: one YAML file, whole-config edits).
  - *If wrong (a CRUD route):* additive, beside the config editor.
- **R-TP6 (template edits).** An apply resolves every stream against the templates of the new text; the manager plans by `spec.Diff(oldResolved, newResolved)`, so a template edit produces, per inheriting stream, the outcome a direct edit of the resolved document would (`outputs`, `live`, `rebuild`, `unchanged`), with its `stream.updated` event, and `ApplyResult.Streams` lists every stream it touched. A runtime stream is re-resolved the same way (R-TP10). A stream whose `template` key changes to another template is the same: the difference of the resolved documents decides. A rebuild keeps the publishers connected (R-TP14).
  - *Cost:* one template edit can rebuild many streams at once; the operator sees each in the outcome list. *If wrong:* staggering is a manager option.
- **R-TP7 (`publish://`).** An input URL that is exactly `publish://`: no host, path, query or userinfo; scheme in lower case. It reads the publisher of its stream's name from the server's shared listeners (R-TP8), whichever protocol it arrives on, and is passive and live as an RTMP listen input is (`timeout_sec` works as on an RTMP listen input (controller ruling, 2026-12-06): the reader itself ignores it and has no start budget, while the pipeline uses it (default 10 s) as the passive input's start deadline while no input is active: when it passes with no publisher, `input.failed` is reported with reason "start timeout" and the input keeps listening; a passive input listening while another is active has no deadline; `program`, `pids`, `headers` are refused: `stream: check: inputs[0]: ingest: parse publish://: publish:// takes no program, pids or headers`; any other form than exactly `publish://` is `ingest: parse: a publish input is exactly publish://, in lower case, with no host, path, query or userinfo`). At most one per stream or template (`inputs[1].url: publish:// is repeated`). A resolved **configured** stream with one needs `sessions.token_secret` (`inputs[0].url: publish:// needs sessions.token_secret`): a configured stream always takes a token (R-TP9). The probe runtime stream of R-TP5 is not a configured stream: a runtime stream needs the secret only through its template's `publish_auth`. `publish` joins `vod.Reserved` (in sorted order: the list is binary-searched; a VOD mount may no longer be named `publish`). It claims nothing in `stream.Check`: stream names are unique.
  - The reader keeps its slot across publishers as `rtmpListen` keeps its path: a publisher that ends is followed by the next one with a discontinuity (a new session, `SessionStart`), a newer publisher takes over one that sent nothing for 2 s (`publish.TakeoverIdle`), and the reader never gives up on its own: the pipeline judges it as it judges an RTMP listen input (a start timeout reported and the input still listening), and a backup below it runs while no publisher sends (R-TP20).
  - *If wrong (options on it):* one more case in `checkOptions`.
- **R-TP8 (publish paths and names; the user's answer 5).** Every protocol names what it publishes as a path (RTMP: `rtmp.NormalizePath(app, stream)`; SRT: the stream ID's resource; RTSP: the ANNOUNCE URL's path), the query cut off first. There are two kinds of route, told apart by the first segment:
  - **App route** `<app>/<name>`, `<app>` the protocol's whole app (`server.rtmp.app`, `server.srt.app`, `server.rtsp.app`; default `live`; it may hold an inner `/`, as `media/live`) and `name` the one segment after it: it reaches the **configured** stream `name` when that stream is enabled and its resolved inputs hold `publish://`. A token is always required (R-TP9).
  - **Prefix route** `<prefix>/<seg>`, `<prefix>` a template prefix (1 to 4 segments) and `seg` one segment: the stream name is **the whole path joined by `-`**: `nameOf("cams", "cam1") = "cams-cam1"`, `nameOf("x/hd", "cam9") = "x-hd-cam9"`. It must be `spec.ValidName` (`^[a-z0-9][a-z0-9-]{0,62}$`, at most 63 bytes); otherwise the push is `unknown`. The stream of that name, if it exists, is reached when its resolved inputs hold `publish://` and it is a runtime stream of the prefix's template or a configured stream whose raw `template` is that template; any other stream of that name makes the push `taken`. With no stream of that name, a runtime stream of the prefix's template is created (R-TP10). Auth is the template's `publish_auth` for a runtime stream, and always a token for a configured stream (R-TP9).
  - **Prefix rules.** 1 to 4 segments, each `^[a-z0-9]{1,61}$` (letters and digits, **no `-`**), joined by `/`; the prefix joined by `-` is at most 61 bytes (room for `-` and one byte of `seg`); no prefix equals or is a segment-prefix of another, across all templates (`cams` and `cams/hd` overlap; `cams` and `camsx` do not); no prefix overlaps a protocol app (so the two kinds of route never read one path). Matching is exact and case-sensitive.
  - **Why the names are unique across templates.** Prefix segments hold no `-` and prefixes do not overlap, so a name `<joined prefix>-<seg>` begins with the joined prefix of exactly one template: reading it segment by segment, two prefixes whose joins are both string-prefixes of one name (followed by `-`) would be segment-prefixes of each other. So a publish token, whose stream claim is the name, names its template too: a token for `private-cam1` cannot publish `public/cam1` (`public-cam1`).
  - **Play URLs** are those of any stream: `/live/cams-cam1/index.m3u8`, `rtmp://h/live/cams-cam1`, `rtsp://h/live/cams-cam1`, SRT `live/cams-cam1`.
  - RTMP only: an exact publish route of an `rtmp(s)://…?mode=listen` input is matched first, unchanged (its path is a secret key).
  - A disabled configured stream refuses its publishers (`taken`): it has no reader.
  - **Nothing logs a publish path.** A path may be a secret RTMP key typed wrong; it appears in no log, error, event or metric label. Once resolved, only the stream name is shown.
  - *Cost:* a name is longer than the publisher's last segment (`cams-cam1`, not `cam1`), and a prefix segment cannot hold `-`. *If wrong:* `nameOf` is one function.
- **R-TP9 (publish auth; the user's answer 3; M6.4's R-SE17).**
  - **A runtime stream follows its template's `publish_auth`** (the user's answer 10: off by default, with the README and SECURITY.md warnings and R-TP5's required cap). Off: anyone may publish a matching path; the publish session is `authorized: false`. On: a token (`token.Publish`, its stream the resolved name) verified by `sessions.Service.AuthorizePublish` with the secret in force.
  - **A configured stream always needs a token, on every route** (its app route, and its template's prefix route even when that template is open; r2 Minor 2). A configured stream's name is public (it is in every play URL), so an open route would let anyone replace its source after 2 s of silence. *Cost:* a configured `publish://` stream needs `sessions.token_secret`.
  - **Turning `publish_auth` on reaches connected publishers** (r3 Minor 3). `publish_auth` is no stream unit, so the edit changes no resolved document and rebuilds nothing. After every apply the server calls `autopublish.Configure(templates)`, which ends, with reason `auth` and no hold (`sessions.Service.Revoke`), every live publish session that is unauthorized and whose stream now needs a token; new publishers are judged by the template in force (R-TP8). A reader's `PublishRequired` stays as it was built until its next rebuild, which matters only for adopting a parked publisher, and the revoke closes those first. Turning it off ends nothing.
  - **The rule follows the publisher into the slot** (r2 Minor 3): a reader whose stream needs a token takes no unauthorized publisher. A tokenless publisher of a runtime stream, parked when a configured stream replaced it, is closed when that stream's reader attaches (R-TP14).
  - Carrier: the `token` query (`sessions.TokenOf`), as R-SE5: RTMP `rtmp://h/cams/cam1?token=T` (the query on the app or the stream key; OBS: server `rtmp://h/cams`, key `cam1?token=T`), SRT `#!::r=cams/cam1?token=T,m=publish` or `publish:cams/cam1?token=T`, RTSP `rtsp://h/cams/cam1?token=T` on ANNOUNCE. A token on an open route is verified when present (so its expiry and ID apply) and ignored when it fails.
  - Refusals: no token `missing`, bad MAC/format/no secret `invalid`, expired `expired`, kicked within 60 s `held` (also on an open route: the hold is per address); a play token is `invalid` (the action is in the MAC). Each counted in `openstreamer_publish_refused_total{protocol,reason}` and answered with the protocol's "not available" (RTMP `NetStream.Publish.BadName`, the same as an unknown key), SRT `REJX_UNAUTHORIZED` (1401), RTSP `403`. An unknown path or a taken name is refused the same way before the token is looked at, counted as `unknown` or `taken` (SRT `REJ_RESOURCE`, RTSP `404`). So a refusal tells whether a prefix exists, as the play side tells whether a stream exists (R-SE9); accepted.
  - **Expiry ends the publisher** within 2 s, as R-SE11 ends a player; a new secret ends every publisher whose token it no longer verifies (`auth`). `openstreamer sign-token --action publish` mints any lifetime; the mint route mints publish tokens for editors (R-TP16).
  - *If wrong:* the route's rule is one function (`authOf`).
- **R-TP10 (runtime streams).**
  - **Created** by a prefix route (R-TP8) after its auth passed: raw `Stream{Name: name, Template: t}`, resolved from t. Refused (`limit`) when the set already holds `spec.MaxStreams` streams, configured and runtime together, or t already has `max_streams` runtime streams. Two publishers racing on one new name create one stream; the second meets a busy slot.
  - **Memory only.** Never in the config text, `config.SetStream`, `GET /api/v1/streams`' `streams` list or the store; they are lost at restart (the publisher reconnects and makes it again).
  - **Ends** (`Manager.StopRuntime`) when (a) its slot is idle: no media for `IdleTimeout = 30 s` and no publisher parked (checked every 5 s, retired atomically, R-TP14): reason `idle`; (b) an apply adds a configured stream of the same name: `replaced` (the configured stream wins; its own `publish://`, if any, takes the parked publisher); (c) an apply removes t, or leaves t without prefixes or without `publish://`: `template_removed`; (d) an apply whose configured streams plus the runtime ones exceed `spec.MaxStreams`: the newest runtime streams end, `limit`, until the total fits. **An apply never fails because of runtime streams** (the configured set is capped by `config` alone), so publishers cannot block config edits. A t that changes otherwise re-resolves the stream (R-TP6). A new `max_streams` below the count ends nothing.
  - **Shutdown** stops runtime streams with every other stream, publishing no `stream.deleted`.
  - **Events.** `stream.created` with `runtime: true, template: t` (published by the manager's runtime path, which bypasses `apply`); `stream.started`/`stopped` from its supervisor as for any stream; `stream.deleted` with `runtime: true, reason`. A config stream's `stream.deleted` data stays `{}` (both fields `omitempty`). **Every event is published under `edit`, in step order, as `apply` does** (r2 N3): `stream.deleted{runtime, replaced}` precedes the configured stream's `stream.created`, and every `stream.deleted` precedes its supervisor's `stream.stopped`. Only `Env.OnRuntimeEnd`, which does work (`Forget`, the DVR configure), is queued under `edit` and called after it is released.
  - *If wrong (idle 30 s):* `IdleTimeout` becomes a template key.
- **R-TP11 (RTMP/RTMPS).** `rtmpsrv.Registry.RegisterResolver(addr, r PublishResolver)` attaches one resolver to the listener already open on `addr` (it never opens one: `ErrNoListener`; a second: `ErrResolverSet`). The resolver counts as a registration: `detach` keeps the listener open while a resolver is attached. `reserve`, when no exact route matches, asks `r.Resolve(path, query, remote, secure)` outside every lock; it returns an ephemeral `PublishSink` (its `Busy` is the slot's; its `Offer` hands the conn to `autopublish`) or refuses with the same `errStreamNotAvailable` and `rejectedUnknown` count as an unknown path. The server registers the resolver on `server.rtmp.listen` and `server.rtmp.tls_listen` after their play handlers. Without either, RTMP takes no auto-publish.
  - The pre-publish caps of the listener apply before the resolver is asked; nothing else changes for exact routes or players. `admit`'s "a play of a publish path" check stays exact-route only.
  - *If wrong:* the resolver is one `if` in `reserve`.
- **R-TP12 (SRT).** The shared SRT listener is `server.srt.listen` (the players' listener; one port). A stream ID asks to publish in two forms: the access-control form with `m=publish` (`#!::r=cams/cam1?token=T,m=publish`) and the plain `publish:<path>[?query]` (MediaMTX's spelling, the M6 row's example). Every other form stays a play request, as at HEAD. `srtout.Options.Publish`, when set, receives the request with its resource and query: `srtout` counts nothing for it and applies none of its player caps. Without it, a publish request is refused as at HEAD (`REJ_RESOURCE`, `RejectedMode`).
  - **Never in the accept loop.** `srtout` answers connection requests serially in its accept loop, so `AnswerPublish` must return at once: the handler resolves and calls `req.Accept`/`Reject` from a goroutine of its own, at most 16 in flight (`maxSRTPending`), refusing beyond that (`REJ_RESOURCE`, counted `limit`). A publish that waits on the manager (a config apply holds `edit` through its fsync) never delays a player's connect.
  - **Unencrypted only.** An encrypted publish request is refused (`REJ_RESOURCE`, counted `encrypted`); a publish passphrase is the Backlog's. A token travels in clear, as on plain RTMP. `server.srt.latency_ms` applies.
  - The accepted connection's bytes are MPEG-TS, read by the `publish://` reader through `ingest`'s TS reader.
  - **Redaction (M6.3's hand-over).** `internal/redact` hides the last segment of a `publish:` or `read:` stream ID's resource as `RTMPKey` hides an RTMP key (its first 2 characters kept), so an operator's push or input URL `srt://peer?streamid=publish:live/<key>` or `read:live/<key>` (another server's key forms) is redacted in status, events and the API. v2's own publish credentials are tokens, already hidden by rule 4.
  - *If wrong (a separate port):* `server.srt.publish_listen` is one listener more with the same handler.
- **R-TP13 (RTSP RECORD).** `pkg/rtsp`'s server learns ANNOUNCE, `SETUP` with `mode=record`, and RECORD:
  - `ANNOUNCE` with an `application/sdp` body (parsed by `ParseSDP`, the URL without its query as base, at most 16 media) is asked of `Authorize` with `Method: "ANNOUNCE"` (M6.4's hook; R-SE8's hint) before anything is kept. A refusal is `403`, or `404` when the hook's returned grant implements `RecordRefusal` with `Status() == 404` (an unknown path or a taken name, R-TP9). A body over `Limits` closes the connection with `ProtocolErrors` +1, as at HEAD for any oversized request. Without a `Recorder` handler, ANNOUNCE stays `405` as at HEAD.
  - `SETUP` of an announced connection with `mode=record` (any case, quoted or not) creates a record session on the announced path; its URL may carry the query again or none (Task 0's P1 decides which forms the peers send; all are accepted: the grant is the ANNOUNCE's, never asked again). A record session takes `RTP/AVP/TCP` (interleaved, any listener) and `RTP/AVP` UDP (plain listener with `server.rtsp.udp` only); `RTP/SAVP` and UDP on RTSPS are `461`.
  - `RECORD` answers 200 and calls `Recorder.Record(ctx, s)` in its own goroutine; `s.ReadPacket(ctx)` yields `rtsp.Packet` (the client's type: track, RTP or RTCP, arrival) from a queue of 1024 packets, dropping (counted `RecordDropped`) when full. Over UDP, the server's pair accepts a record session's packets only from the client address and ports its `SETUP` gave; others count in `UDPStrangers` as at HEAD, and a record client's sender reports are not protocol errors. A record session ends on `TEARDOWN`, the connection's close, `SessionTimeout` without packets (UDP), or `Record` returning; its close sends no RTCP BYE.
  - One `ANNOUNCE` per connection; a second, or `PLAY` on a record session, is `455`. Record sessions count in the listener's session caps.
  - **Idle record sessions** (controller ruling, 2026-12-06): the server times no TCP record session out, so `autopublish`'s `Record` closes a publisher that sent nothing for `IdleTimeout` (30 s) since its offer or its last packet, on a configured stream as on a runtime one.
  - **`rtspplay` forwards.** The server's RTSP handler is `*rtspplay.Server`, whose `New` sets `Authorize`. `rtspplay.Options` gains `Announce func(rtsp.AuthRequest) (any, bool)` and `Record rtsp.Recorder`: its `authorize` sends a `Method == "ANNOUNCE"` request to `Announce` (refused, 403, when nil), and it implements `Recorder` by delegating to `Record` (when nil it is not a `Recorder`: the server answers `405`).
  - *If wrong (SRTP record):* RTP/SAVP is the decrypt side of M5c2b's contexts, added later.
- **R-TP14 (`internal/publish`, pumps and slots; r2 N1).** The server owns one `Registry` (`publish.NewRegistry`), handed to every supervisor through `stream.Env.Publish` → `ingest.Env.Publish`; there is no process-wide default. Slots are by stream name.
  - **Each publisher owns its read loop.** `publish.NewRTMP(conn)`, `publish.NewTS(conn, remote)` and `publish.NewRTP(sess)` start one goroutine (the pump) that reads the transport (`rtmp.ServerConn.ReadMedia`; the gosrt conn's `ReadPacket`, each packet's payload into whole 188-byte TS packets, the remainder kept, the packet's sequence number tracked; `ServerSession.ReadPacket`) into a channel of `PumpDepth = 256` units. The pump sends with `select { case ch <- u: case <-done: }`, and `Close` closes `done` before it closes the transport, so a pump blocked on a full channel ends at `Close` as surely as one blocked in a read. The pump ends at `Close` or at the transport's end, whose error is the last `Next` result. A reader consumes with `Publisher.Next(ctx)`; no read of the transport ever runs in a reader's goroutine, so a reader that closes leaves no read in flight.
  - **What a pause costs, by transport (r3 P2).** When the channel is full the pump stops reading. **RTMP** (TCP) holds the peer: acknowledgements are written only by reads, so the encoder blocks and nothing is lost; the stream then resumes behind live by the length of the pause (at most `ReparkTimeout`) and stays so until the publisher reconnects. *Accepted (r3 Minor 2):* a rebuild that costs a few seconds of delay is better than one that drops the camera; the README says so. **SRT** has no flow control: gosrt hands received data to a 1024-packet queue and drops what does not fit, while the connection stays up. **RTP** (an RTSP record session) drops at its own 1024-packet queue (over TCP too: the server's interleaved reader never blocks). Each of those has a queue of its own **below** the pump (gosrt's `readQueue`; the record session's queue), which keeps filling while the pump waits, and gosrt cannot be drained without blocking (its `SetReadDeadline` does nothing). So (r4 Q1):
    - **The TS and RTP pumps do the hand-over, in their own goroutine** (r5 Q1). `Slot.Next` giving a TS or RTP publisher to a second reader only signals the pump (`handOver()` sets a capacity-1 channel). Their send is `select { case ch <- u: case <-done: return; case <-handover: }`; on the signal, whether blocked sending or after its current read, the pump drops the unit in hand, empties its channel, does its transport's discard (below), queues one `Unit{Resync: true}`, and goes on.
    - **The RTMP pump drops nothing at a hand-over** (r6: TCP lost nothing, so nothing is stale, only late). `handOver()` on an RTMP publisher sets, under the publisher's small mutex, a replay list of its three config messages; `Next` serves that list first, under the same mutex, then the channel as before. The pump's send stays `select { case ch <- u: case <-done: return }`; the unit in hand and the channel are kept whole. So R-TP1.7's "an RTMP publisher's pump drops nothing" holds; the new generation still starts at the first key frame after the old one's last frame, since the clock's key gate drops the rest of that GOP (final wave W1).
    - No goroutine but the pump ever reads the transport; the only pump state another goroutine touches is the RTMP replay list (and the config messages it copies), always under that mutex.
    - **A sequence gap in steady state is not a resync** (r5 Q2). A TS pump passes packets on across a gap, as `ingest`'s SRT listener input does today (the demuxer absorbs continuity errors), and counts it (`seq_gaps` in `Publisher.Counters()`, shown in the reader's `Stats`). A late packet gosrt skipped never becomes a timeline break.
    - **A TS hand-over's discard.** Drop the partial-packet remainder, then read ahead and hold packets until one of: the first `ReadPacket` that took more than 1 ms (a read from gosrt's queue takes microseconds and gosrt delivers on a 10 ms tick, so a slower read means the queue was empty: what is held is kept, late as RTMP's is); 1024 packets and one more since the last gap (gosrt's queue size, a cap: kept); 4096 reads in all. **The last gap wins** (controller ruling, 2026-12-06): at every sequence gap (gosrt dropped there) what is held before it is stale and dropped, and the read-ahead goes on, so what is kept is the newest contiguous run. Packets the read-ahead withholds wait until the next packet arrives (the slow read that ends the scan) or the close. So a park with drops resumes live after them, and one without drops loses nothing and resumes behind live by at most gosrt's queue.
    - **An RTP hand-over's discard.** The pump calls `ServerSession.DiscardQueued` (Task 5; it never blocks).
    - The reader turns `Resync` into `ErrDiscontinuity` (a new session) and resyncs on the next PAT/PMT or RTP key frame, never on stale media.
  - **Codec configuration is replayed.** An RTMP pump keeps the last data (metadata) message, as `ReadMedia` yields it with its `@setDataFrame` wrapper already stripped, the last video sequence header and the last audio sequence header it read; the first `Next` after the publisher is handed to a new reader returns those again before the next queued unit. TS needs nothing more (it repeats its PAT/PMT), and an RTP reader starts from the announced SDP.
  - The `publish://` reader `Attach`es its stream's slot (one reader per name: `ErrAttached`), saying whether its stream needs a token, and takes publishers with `Next`; the protocol side `Offer`s each with its grant's `Authorized`. A slot without a reader parks one publisher: a fresh offer for at most `ParkTimeout = 5 s` (a stream being created), a publisher whose reader closed for at most `ReparkTimeout = 15 s` (a rebuild waits for the transcoder's 2 s grace, the packagers and the build before the next reader attaches); then it is closed (`ErrNoReader`, reported through `OnExpire`).
  - **A reader that closes re-parks its current publisher**, which the next reader of the name (a rebuild's, a fail-back's, a configured stream that replaced a runtime one) continues with no new handshake and no new publish session. A reader whose stream needs a token closes, instead of taking, a publisher offered without one. *Why:* a template edit that rebuilds fifty inheriting streams must not disconnect fifty cameras (ffmpeg does not reconnect).
  - `Busy(name)` is true while the slot's current publisher sent within `TakeoverIdle = 2 s` (the pump stamps each unit's arrival, one atomic store) **and while a publisher is parked** (r3 Minor 1: a parked pump reads nothing, so its idle clock is paused until its park ends); a newer publisher otherwise replaces the current one (the older is closed). So neither an encoder's duplicate reconnect nor anyone on an open template can take over a camera kept through a rebuild.
  - **A reconnect with the same token ID replaces a parked publisher** (r4 Minor 2, narrowed by r5 Minor 1): an offer whose grant is authorized with a non-empty token ID equal to the **parked** publisher's closes it and takes its place; its holder already owns that entitlement. A current, sending publisher is never replaced by ID (two encoders sharing one token would kick each other in a loop); a silent one is already replaceable after `TakeoverIdle`. *Cost:* a camera without a token ID (an open template, or a token minted without `id`) whose own connection broke during a rebuild is refused for up to `ReparkTimeout` (15 s); OBS retries, ffmpeg exits. The README advises a token `id` per camera.
  - `Retire(name, idle)` is the reaper's atomic test-and-set: true when no publisher is parked and the last unit (or offer) is older than `idle`; the slot then refuses offers (`ErrBusy`) and closes, rather than re-parks, its current publisher when its reader closes. A slot with neither reader nor publisher is removed.
  - `Offer` after `Close` returns `ErrClosed` and closes nothing (the caller closes its publisher).
  - `ingest.Env.Publish *publish.Registry` is declared by Task 3 (with `internal/publish`), so `internal/stream` can set it before the reader exists (r3 P3).
  - **GStreamer `rtmp2sink`** (Task 0's P7; controller ruling, 2026-12-06): with its default `timeout` of 5 s it gives up about 9 s into a rebuild's pause; the README says that a GStreamer RTMP publisher needs `timeout` at least as long as the rebuild time (`ReparkTimeout` is 15 s). ffmpeg and VLC stay connected.
  - *Cost:* one goroutine and up to 256 queued units per publisher; SRT and RTP lose what their transport dropped while parked and resume after one discontinuity (an SRT park without drops resumes late by up to gosrt's queue, as RTMP by the pause). *If wrong:* the registry is the only rendezvous; its constants are four.
- **R-TP15 (publish sessions; M6.4's hand-over).** A publisher is a session record with `direction: "publish"` (and every play record gains `direction: "play"`), `output` its protocol (`rtmp`, `srt`, `rtsp`), `remote`, `secure`, `authorized`, `token_id`, `token_expires_at`, `bytes` (what the publisher sent: FLV tag payloads, TS bytes, RTP packets).
  - `AuthorizePublish` is the gate (token, hold), `OpenPublish(g, kick)` the record, opened only after the slot took the publisher (no start/end pair for a refused publish); the sweep ends publish sessions at the token's expiry (`token_expired`) and, for a token route, when the secret in force no longer verifies them (`auth`); a kick ends the publisher (the kick func closes it) and holds **(stream, direction, IP, token tag)** for 60 s, with no protocol in the key, so a kicked publisher cannot come back over another protocol.
  - They are not in a stream's play counts (`sessions` in the status, `openstreamer_stream_sessions`); `openstreamer_publish_sessions{protocol}` and `…_started_total{protocol}` count them. `GET /api/v1/sessions` gains the filter `direction`.
  - `session.started`/`session.ended` gain `direction` (plain; M6.4's hand-over: reuse the two kinds). Publish sessions are not rate-limited (one per stream at most).
  - **End reasons** (controller ruling, 2026-12-06): `kicked`, `token_expired`, `auth`, or `closed` when the publisher ends by itself (it left, its transport broke, a newer publisher replaced it): `publish.Publisher` exposes no cause.
  - **A kicked token holder on an open route** (controller ruling, 2026-12-06) is held as a player is: the kick ends the session and the hold applies to that token, so the holder can drop the token and publish tokenless on an open route at once; a kicked tokenless publisher is held for 60 s from its address.
  - **Per-name state is pruned** (M6.4's note): `Service.Forget(stream)` marks the name forgotten; its counts and its served names' state are removed when its last session closes, or by the sweep once none is open (an inferred HLS session ends at the idle timeout, after the stream is gone). The server calls it for every name an apply deletes and every runtime stream that ends. So churning runtime names leaves nothing behind.
  - *If wrong (not listed):* the records are additive; the gate stays.
- **R-TP16 (the API).**
  - `GET /api/v1/streams` gains a key: `{"streams": [...raw, as today], "runtime": [{"name", "template", "since"}]}`, by name.
  - `GET /api/v1/streams/{name}` and its ETag stay the config's raw record; a runtime name is 404 there (it has no document; `/status` and `/resolved` show it).
  - `/status` gains `template` (the raw `template`, or the runtime stream's) and `runtime` (`omitempty`). `/resolved`: R-TP4.
  - `PUT /api/v1/streams/{name}` of a runtime name creates the configured stream (`created`); the runtime stream ends `replaced`. A runtime stream has no stored document, so an empty `If-Match` is the only one that passes (`*` and any ETag are 412, as for a name the config lacks). Masks resolve against the resolved stored document (R-TP4).
  - `DELETE /api/v1/streams/{name}` of a runtime name is `409` `runtime_stream`, "a runtime stream is not in the config; kick its publisher (DELETE /api/v1/sessions/{id})".
  - **The mint route (M6.4's X1) mints publish tokens for editors only.** Body `action`, `"play"` (default) or `"publish"`, else 400. A `token`-role user asking for `publish` gets 403 (the user's answer 9): X10 scoped that role to play tokens, and a publish token is a larger power (it injects content, creates runtime streams, fills DVR disks). A name is minted for, `play`: when the config has it, a runtime stream has it, or it is a name some prefix route can make (`<joined prefix>-<seg>`, valid); `publish`: a configured stream with `publish://`, or a name a prefix route of a `publish_auth` template can make. Else 404: a publish token for a name of an open template's prefix is 404, since an open route needs no token (controller ruling, 2026-12-06).
  - The OpenAPI document gains `/resolved`, `Template`, the new stream shape (R-TP3), `runtime` in the list, the status fields, `direction` in `Session` and the mint body's `action`.
  - *If wrong:* each is additive.
- **R-TP17 (DVR for runtime streams and templates; the user's answers 7 and 11; M6.2's hand-over).**
  - **Every DVR lookup reads the resolved stream** (C1 of review r1): M6.2's `timeshiftInfo` (the sessions service's `TimeshiftLookup`, the `play_auth` decision of every `/dvr/` request), `dvrAllowed` (which outputs serve the archive), `DVR` (the `GET /api/v1/streams/{name}/dvr` route) and `dvrStreams` (what `Library.Configure` takes) switch from `Manager().Get`/`parsed.Doc.Streams` to `Manager().Resolved`/`Manager().Effective()`. At start, `Configure` is called after `LoadSet`, from `Effective()`. `Configure` is called under one server mutex (`dvrMu`) after every apply, after every runtime start (autopublish calls the server's hook after `StartRuntime` succeeds) and from `OnRuntimeEnd`. A runtime stream's limits also reach its recording at its first feed through `Begin` (M6.2's `limitsOf`), but the `/dvr/` playlists' audio language comes only from `Configure` (`Library.streams[name].AudioLanguage`), hence the start call.
  - **An archive follows the current config** (the user's answer 11): the resolved stream in force decides `play_auth` for its whole archive, old recordings included. Turning `play_auth` off opens the old archive too. *Cost:* a later stream of the same name with weaker protection serves what was recorded under protection; since a runtime name carries its prefix (R-TP8), that needs the same template edited, or a configured stream given a runtime stream's name. The README says so.
  - A runtime stream whose resolved `dvr.retention_hours` is above 0 records like any stream, into `<dvr.dir>/<name>/` (R-DV6). While it exists, `/dvr/<name>/` and the DVR route serve; once it ends, both are 404 (R-DV15 asks for a stream in force), and the recording ages out by the limits it was recorded under; a later stream of that name, runtime or configured, appends to it and the time between is a gap.
  - *Costs:* publishers can fill a disk up to `max_streams` × the template's `dvr.max_size_mb`; the README says to set both on a recording template. The library keeps an in-memory entry per name it handed a `Recorder` in this process, so churning runtime names on a recording template grows it by one small entry per name until restart. *If wrong (forbidden):* one rule in the probe check of R-TP5.
- **R-TP18 (metrics).** `openstreamer_runtime_streams{template}` (gauge), `openstreamer_runtime_streams_created_total{template}`, `openstreamer_runtime_streams_ended_total{template,reason}` (`idle`, `replaced`, `template_removed`, `limit`), `openstreamer_publish_refused_total{protocol,reason}` (`unknown`, `taken`, `busy`, `limit`, `failed`, `missing`, `invalid`, `expired`, `held`, `encrypted`, `no_reader`), `openstreamer_publish_sessions{protocol}`, `openstreamer_publish_sessions_started_total{protocol}`. A template label is a config template name (bounded by `MaxTemplates`; a removed one's series stays until restart). No label holds a path, a name of a refused publish, an address or a token.
- **R-TP19 (security, the user's rule).** No host path, secret, key or token in any log, metric, error, status, event or response; a 422 may echo only a value the operator wrote in the config. In particular: a refused publish logs nothing; the publish path appears nowhere before it resolves to a stream name; `autopublish.Request`, `Ticket` and every publisher type format as their protocol and stream name only (`String`, `Format`, `LogValue`, `MarshalText`, as `sessions.Request`); an RTSP record session keeps no query (the ANNOUNCE URL is stored without it, as R-SE8 stores track URLs); `ParseSDP`'s errors on an announced body quote nothing of it.
- **R-TP20 (failover with `publish://`).** A `publish://` input is an input like any other in the priority list: a template may put a pull input after it as a backup, and the stream fails over to it while no publisher sends and back when one does (the supervisor's existing fail-back), as for an RTMP listen input today. Nothing new is built for it; Task 15 proves it once.

## Peers

Measured by Task 0 on 2026-12-06 at d6b32f4, against HEAD's protocol code with scratch prints (a copy of `pkg/rtmp` printing every command; gosrt v0.13.0 configured as `srtout.Listen` does), a request-line proxy and a scratch RTSP record responder (none committed): on the host, ffmpeg 8.0.1 (the host's GStreamer 1.28.2 has no `rtmp2sink`, `srtsink` or `rtspclientsink`, and no VLC); in `osv2-ci-peers:m4a`, ffmpeg 6.1.1, GStreamer 1.24.2 and VLC 3.0.20. Every peer run was bounded (at most 28 s, its process group killed). Commands and raw lines: `.superpowers/sdd/2026-12-01-m6-5-templates-autopublish/task-0-report.md`.

| # | Question | Result |
|---|---|---|
| P1 | RTSP publish `rtsp://h/cams/cam1?token=T` (ffmpeg `-f rtsp -rtsp_transport tcp`, and `udp`; GStreamer `rtspclientsink`, if the image has it), and `rtsps://` with TCP: the ANNOUNCE URL, each SETUP URL (where does the query go: kept, dropped, or before `/streamid=0`?), the Transport offered (`mode=record`? `mode="RECORD"`?), the default lower transport and what each does on a `461` | ffmpeg 8.0.1 and 6.1.1 send byte-identical requests: `OPTIONS` and `ANNOUNCE rtsp://h/cams/cam1?token=T` (`Content-Type: application/sdp`, controls `streamid=0` and `streamid=1`), then `SETUP rtsp://h/cams/cam1?token=T/streamid=0` and `…?token=T/streamid=1`: **the query is kept and the control is appended after it**, so `url.Parse` sees the ANNOUNCE's path with the control inside the query (`RawQuery` `token=T/streamid=0`), and a track URL built from the query-less base (`…/cams/cam1/streamid=0`) never equals it; the track must be matched by the control suffix. `RECORD` and `TEARDOWN` carry the ANNOUNCE URL (query kept, `Range: npt=0.000-` on `RECORD`), all on one connection; the second `SETUP` and later carry `Session`. Transport: `RTP/AVP/TCP;unicast;interleaved=0-1;mode=record` (`2-3` for track 1) and `RTP/AVP/UDP;unicast;client_port=a-b;mode=record`: lower-case `mode=record`, unquoted, and `RTP/AVP/UDP` (with `/UDP`, as HEAD's parser already takes). Default lower transport: UDP; on `461` it re-sends `SETUP …/streamid=0` with TCP on the same connection and records over TCP. `-rtsp_transport udp` on a `461`: exits 163 after that one `SETUP`. Over UDP, RTP and RTCP come from the `client_port` pair it offered. `rtsps://`: always TCP interleaved, even with `-rtsp_transport udp` (never offers UDP), otherwise the same requests. No peer names another path: no RTSP row is dropped. GStreamer: no `rtspclientsink` in either image (no `gstreamer1.0-rtsp`), and VLC cannot record (its RTSP output is a server): **ffmpeg is the only RTSP publisher.** ffmpeg cannot copy the TS fixture into RTSP (`AAC with no global headers is currently not supported`, exit 183): RTSP rows publish `h264_aac.mp4`, as M2c's e2e does |
| P2 | RTMP publish `rtmp://h/cams/cam1?token=T` (ffmpeg both, `rtmp2sink`): app, tcUrl and stream name; and with the query on the app | As M6.4's P2, on ffmpeg 8.0.1, 6.1.1 and GStreamer 1.24.2 `rtmp2sink`: `connect` app `cams`, tcUrl `rtmp://h:p/cams` (no query); `releaseStream`, `FCPublish` and `publish` name `cam1?token=T` (publish type `live`), so `rtmp.Request` is App `cams`, Stream `cam1`, Query `token=T`. Query on the app (`rtmp://h/cams?token=T/cam1`, or ffmpeg's `-rtmp_app 'cams?token=T' -rtmp_playpath cam1`): app and tcUrl end in `?token=T`, publish name `cam1`, Query `token=T`, on all three. `rtmp2sink` sends no `flashVer` and transaction 0 for `releaseStream`, `FCPublish` and `publish`; ffmpeg sends `flashVer` `FMLE/3.0 (compatible; Lavf…)` |
| P3 | SRT publish with `streamid=#!::r=cams/cam1?token=T,m=publish` and `streamid=publish:cams/cam1?token=T` (ffmpeg both, quoted literally; GStreamer `srtsink`): the stream ID that arrives | ffmpeg 8.0.1 and 6.1.1: both forms arrive literally (`#!::r=cams/cam1?token=T,m=publish`, `publish:cams/cam1?token=T`); `%23!::r=…`: decoded to `#` by ffmpeg 8, **verbatim `%23!::r=…` on 6.1.1**, as M6.4's P4. GStreamer 1.24.2 `srtsink uri=…`: `publish:cams/cam1?token=T` arrives literally, `%23` is decoded, but **a literal `#` in the URI arrives as an empty stream ID** (the URI parser takes it as a fragment); the `streamid=` property carries the `#!::` form literally. So GStreamer rows use the `publish:` form, `%23` or the property. All requests unencrypted, HSv5 |
| P4 | Each publisher refused (RTMP `BadName`, SRT 1401, RTSP 403 at ANNOUNCE): exits non-zero within its deadline, or retries in a loop? | One attempt and a non-zero exit for ffmpeg: RTMP `BadName` exit 255 (`Server error: stream not available`), SRT 1401 exit 251, RTSP 403 at `ANNOUNCE` exit 8, ffmpeg 8.0.1 and 6.1.1, each run over in at most 0.22 s on the host (0.61 s in the container, its start included). GStreamer 1.24.2 `rtmp2sink`: exit 1 (`Failed to connect`) after one `publish`, under 1 s. **GStreamer `srtsink` never exits**: it reconnects about 87 times a second (1683 refused handshakes in 20 s) until killed, as M6.4's P5 found for `srtsrc`. VLC 3.0.20: RTMP refused, exit **0** after one `publish` (cvlc never reports a failure); SRT 1401, retries about 3 times a second until its input ends, then exit 0. The e2e refusal rows assert the server side for GStreamer SRT and VLC |
| P5 | RTSP record: does each publisher send RTCP sender reports, on both transports, within 5 s? | Yes for ffmpeg (the only RTSP publisher), both versions, TCP and UDP (and RTSPS): one SR per track right at the start (ffmpeg 8: about 41 ms (video) and 80 ms (audio) after `RECORD`'s reply; 6.1.1: 1 ms and 1 to 42 ms; over UDP the first SR precedes the first RTP packet), then about one per 5 s per track (the second video SR 5.0 to 5.1 s after `RECORD`): exactly 1 per track within 5 s, 2 per track in a 7 s run. No other RTCP type |
| P6 | Can VLC 3.0.20 publish RTMP or SRT from the CLI (`--sout`)? | **Both work.** RTMP: `--sout '#std{access=avio,mux=avformat{mux=flv},dst=rtmp://h/cams/cam1?token=T}'` (`access=rtmp` is the same module), whose requests are those of P2 (app `cams`, publish `cam1?token=T`). SRT: `--sout '#std{access=srt,mux=ts,dst=h:p}' '--streamid=publish:cams/cam1?token=T'` (the global option, sent verbatim); `access=srt{streamid=…}` sends an empty stream ID, `--sout-srt-streamid` is unknown, and a `dst=srt://…?streamid=` URL does not connect. VLC's SRT payload is one TS packet (188 bytes) per SRT packet, about 5000 packets a second at 6 Mbit/s, and gosrt lost packets at its start burst (367 gaps in the first 0.6 s) with no pause at all. VLC rows exist only for RTMP, or SRT at a low rate; it exits 0 whatever happens (P4) |
| P7 | An RTMP publisher (ffmpeg both, `rtmp2sink`) and an SRT caller (ffmpeg both, `srtsink`) whose conn is not read for 15 s (a rebuild's re-park), then read again: does each keep publishing, and what arrives? | **RTMP:** at the fixture's 0.42 Mbit/s nothing blocks: the kernel's socket buffers (about 150 to 280 KB of server `Recv-Q` and up to 450 KB of client `Send-Q`) hold the whole 15 s, every peer keeps sending in real time, and the reader then gets every message, contiguous (no timestamp gap), 15 s late, and is live again 2 s later. At 6 Mbit/s the buffers fill 3 to 5 s into the pause and the writer blocks: ffmpeg 8.0.1 and 6.1.1 block (11 to 13 s), stay connected and lose nothing; ffmpeg 8 then resumes about 11 s behind live and stays behind (its `-re` catches up at 1.05x), ffmpeg 6.1.1, VLC and GStreamer, reading a file, burst back to live within 2 s (a camera cannot). **GStreamer 1.24.2 `rtmp2sink` gives up**: `Connection error: Socket I/O timed out`, exit 1, about 5 s after its writes block (9 s into the pause), because its `timeout` property defaults to 5 s; with `timeout=30` it survives the 15 s. So a park that stops an RTMP pump for more than its 256-unit channel (about 3.4 s of media at 25 fps with AAC) plus the socket buffers plus 5 s drops a default `rtmp2sink` at camera bitrates: **this contradicts the expected "RTMP: stays connected" for `rtmp2sink`, and `ReparkTimeout = 15 s` is the controller's call (below)**. VLC 3.0.20 (avio) stays connected at 6 Mbit/s. **SRT:** every caller (ffmpeg both, `srtsink`, VLC) keeps sending in real time and stays connected (no flow control). At 0.42 Mbit/s (about 55 packets a second) the 15 s fit in gosrt's 1024-packet read queue: nothing lost, read 15 s late, then live. At 6 Mbit/s the reader gets the queue's 1024 packets from the pause's start (stale, about 1.8 s of media), then one sequence gap of 7600 to 7900 packets (a PCR jump of about 13.4 s and one continuity error per PID), then live; gosrt's `PktRecvDrop` stays 0 (the read queue's drops are only logged, never counted), as R-TP14's TS discard assumes |

If P1 finds a peer whose SETUP URLs name another path than its ANNOUNCE, that peer's RTSP row is dropped from Task 15 and listed in the hand-over. If P7 finds a publisher giving up within 15 s, R-TP14's `ReparkTimeout` is the controller's call before Task 3 starts.

## Seams

- **Order (X11):** M6.1, M6.3, M6.4 and M6.2 are merged when Task 1 starts; this plan's line numbers were read at a0bd9fa, M6.2's at 8e27d93, so find each place by its name. M6.2 adds `Stream.DVR` (pointer, nil inherits), `Recorded()`, `normal()`'s DVR fold, `Diff`'s DVR clause, `internal/dvr`, and `internal/server/dvr.go`: Tasks 1, 2 and 14 edit those; `internal/dvr` is not edited. Names checked again at c86f9c8 (the pre-flight's W6).
- **Config:** the `templates` section (`internal/config/templates.go`, new) and the `template` key of a stream entry. `document.go` is shared (X8). `mask.go` gains one resolver (X6a) and a parametrised entry reference.
- **OpenAPI (X8):** `internal/api/openapi.json` is edited by Tasks 1, 2, 7, 11 and 13, each for the fields its own types add (`TestOpenAPIMatchesSpec` reflects over them), each in a different wave (1, 2a, 2b, 3a, 3b), so no two tasks of one wave share it.
- **Spec:** Task 1's schema change touches every package that reads a spec; it is alone in its wave.
- **Events:** `internal/events/types.go`: `Session.Direction` (Task 7, wave 2b), `Created.Runtime`/`Template` and the new `Deleted` data type of `stream.deleted` (Task 11, wave 3a), with their README rows and `TestPlainFieldsReviewed` entries.
- **Sessions (M6.4):** `internal/sessions` gains the publish side (Task 7); `Output` gains no value (publishers use `rtmp`, `srt`, `rtsp`); `Outputs` and the `[6]` play counts are unchanged.
- **Protocol packages:** `internal/rtmpsrv` (resolver, Task 4), `pkg/rtsp` (record, Tasks 5 and 9), `internal/output/rtspplay` (forwarding, Task 9), `internal/output/srtout` (publish hook, Task 6), `internal/redact` (the `publish:`/`read:` key, Task 6).
- **VOD (M6.1):** `vod.Reserved` gains `publish`.
- **DVR (M6.2):** the server's four DVR lookups take the resolved set (Task 14); `internal/dvr` is unchanged.
- **New packages:** `internal/publish`, `internal/autopublish`.

## Out of M6.5

| Item | Where |
|---|---|
| A publish passphrase on the shared SRT listener; RTP/SAVP (SRTP) record; RTSP Basic/Digest as a publish credential | Backlog (R-TP12, R-TP13) |
| Publish-token minting by the `token` role | Not planned (the user's answer 9) |
| Remembering that an archive was recorded under `play_auth` | Not planned (the user's answer 11: the current config decides) |
| Template CRUD routes, `GET /api/v1/templates` | Backlog (R-TP5); the config editor and `/resolved` cover it |
| Template chains, a stream with several templates | Not planned (R-TP2) |
| WebRTC/WHIP publish | Backlog |
| A per-template idle timeout | Backlog (R-TP10) |
| Persisting runtime streams across a restart | Not planned (R-TP10, CLAUDE.md) |
| A migration of configs that write `thumbnail: {}` | Not planned (R-TP3, D1): the README says to set `interval_sec` |

## Global Constraints

- **Libraries:** stdlib, plus the approved dependencies already in `go.mod`: mp4ff, pion/rtp, pion/sdp, datarhei/gosrt, testify, go-astiav, protowire, go.yaml.in/yaml/v3. No new module; `go mod tidy` changes nothing. Never bluenviron or lal, never pion/srtp, and never another product's code, v1's included: v1 is a reference for behaviour only.
- **Frozen behaviour:** with no `templates` section, no `template` key and no `publish://` input, the server reads, serves, logs and reports what it does at the head of `rebuild` when Task 1 starts (M6.2 merged), and every existing test passes, after Task 1's edits of Go literals (the three pointers) and of the texts that expect a thumbnail from `thumbnail: {}` (D1). The intended exceptions:
  1. R-TP3 on the unchanged schema: `thumbnail: {}` (and any thumbnail without `interval_sec > 0`) is **off** (D1, a meaning change; the repo's texts and Go literals that expect a thumbnail set `interval_sec`); `renditions: []` and `transcode.watermark: {}` are accepted as off values; `GET` omits absent `outputs`, `audio` and `inputs` and shows a written `audio_language: ""` (D2); the OpenAPI `Stream.required` loses `inputs` and `Transcode.required` loses `renditions`; `spec.Stream`'s Go types (`AudioLanguage`, `Transcode.Audio`, `Outputs` pointers) and helpers (`Ladder`, `AudioOf`, `Language`, `Out`, `Thumbnails`, `Watermarked`, `Same`) change;
  2. `normal()` no longer folds `dvr: {}` into nil nor `layout: [video, audio]` into nil (R-TP4), so such documents' ETags differ from those without the key (M6.2's `internal/spec/dvr_test.go` row asserting equal ETags flips); `Diff` still treats them as equal;
  3. the OpenAPI document (R-TP16); a stream's status has `template`, `runtime`; a session record has `direction`; the stream list has `runtime`; `stream.created` may carry `runtime`/`template` and `stream.deleted`'s data type is `Deleted` (`{}` for a config stream, as before);
  4. `config.Document` has `Templates`; `config.Unmask` has `resolveTemplates`; `AssetInUseError` has `Templates`;
  5. `vod.Reserved` has `publish`; `ingest` accepts `publish://`; `ingest.Env` has `Stream`, `PublishRequired` and `Publish`; `internal/redact` hides the last segment of a `publish:` or `read:` stream ID resource;
  6. `rtmpsrv` has `PublishResolver` and `RegisterResolver`; the shipped server's RTSP `OPTIONS` `Public` lists ANNOUNCE and RECORD, and an ANNOUNCE is answered `404` (no route) or `403` instead of `405`; `pkg/rtsp` answers ANNOUNCE/RECORD only with a `Recorder` handler, and `AuthRequest.Method` may be `ANNOUNCE`; the shipped server's SRT listener sends `m=publish` and `publish:` stream IDs to autopublish (refused `REJ_RESOURCE`, counted in `openstreamer_publish_refused_total`, no longer in `RejectedMode`);
  7. `/metrics` has the series of R-TP18; `sessions.Filter` has `Direction`; `sessions.Service.Mint` takes an action; `server.PutStream` compares with `Same` and unmasks against the resolved stored document; M6.2's four DVR lookups read the resolved stream;
  8. (final wave M1, I3 and the residual round, by the strict secret rule) `ingest` refuses an `srt://` URL holding a `#` ("a '#' starts the fragment: write it as %23"), which it took before with the fragment dropped, so such a stream is left stopped; `internal/redact` shows a network URL with no `//` after its scheme (`rtsp:/user:pw@h/x`), or with an empty authority and a userinfo in its path (`rtsp:///user:pw@h/x`), as `<scheme>:xxxxx`, reads a scheme followed by `?` or `#` (`srt:?passphrase=…`) by rules 2 to 4, judges such a whole field trimmed (the bare mask with white space around it), hides the rest of such a URL nested in a query value, a path or a fragment (`?u=rtsp:xxxxx`), and hides a `#!::` fragment's key by rule 4; errors, status, the stream API, `/config` and the log show these forms so (`stream.TestCheckRefusesFiles` now expects `file:xxxxx`); `logging.Scrub` also hides such a URL quoted raw.
- **House rules:**
  - the hub is the only data source and hub writes never block; no protocol hook runs under a hub lock;
  - errors are `module: op: %w`, never both logged and returned;
  - every goroutine has a cancel path: `autopublish.Service.Run` (the reaper) returns when its context ends; the SRT publish goroutines are bounded (16) and end with their handshake; a publisher's pump ends at its `Close` or its transport's end, and every parked or current publisher is closed by its slot's park timer (which `Registry.Close` stops) or by `Registry.Close`; a record session's goroutines end with its connection;
  - lock order: `Manager.edit` is never taken under a `publish.Registry`, `autopublish` or `sessions` lock; a protocol server calls `autopublish` with no lock of its own held (as `PlayGate` and `Authorize` are called), and never from an accept loop;
  - **no host path, secret, key, token or publish path in any log, metric, error, status, event or response** (R-TP19); a 422 may echo a value the operator wrote in the config.
- **Config:** one YAML file, whole-config edits through `/api/v1/config`; `templates` has no CRUD route; live edits by diff (R-TP6).
- **Every task leaves its wave green:** after each task, `go build ./...`, `go vet ./...` and its package tests pass in its worktree; after each wave merges, `make test` passes. A task that adds a field a test elsewhere enumerates edits that test in the same commit.
- **Lint:** `exhaustive` (a `switch` on an enum lists every value even with a `default`), `godot`, gofumpt.
- **Tests:**
  - bind `127.0.0.1:0` only; never 554, 1935 or 8554;
  - a test that waits on a counter, a status or a clock polls with a deadline (`require.Eventually`) or drives a fake clock (`autopublish.Options.Now`, `Service.Reap`, `publish.NewRegistry`'s clock, the server's `Options.ReapHook`, which receives `autopublish.Reap`); it never sleeps a fixed time and then asserts;
  - every peer test passes on the host (ffmpeg 8) and in `make test-ci-peers` (ffmpeg 6.1, VLC 3.0.20, GStreamer 1.24) before any push; every peer run has a context of at most 30 s and is killed with its process group (`internal/testpeer`);
  - coverage: 85 % per package, 90 % total (`.testcoverage.yml`); `internal/publish` and `internal/autopublish` get no exclusion;
  - `make test-pinned` (go.mod's Go) passes before any push.
- **Process:** each task's implementer runs only its own checks and never dispatches a subagent; the fix loop is capped at 10 rounds; the full gate runs once, after the final review.
- **Commits:** each ends with the trailer `Co-Authored-By:` naming the model that wrote it.
- **Environment:** own containers are named `osv2-*` and run with `--rm`. No GPU work.

## Review Focus

1. **A protected stream or archive that plays without a token.** A template with `play_auth` and DVR and an inheriting stream `{name, template}`: live and `/dvr/` refuse without a token, and `GET /api/v1/streams/{name}/dvr` reports `enabled`; a runtime stream of a recording protected template: the same while it lives, 404 after; a stream that writes `outputs` without `play_auth` under a protected template: live and its archive are open (the user's rules 1 and 11). *Pinned by Task 14's `TestServerDVRTemplateProtected`, `TestServerDVRFollowsConfig`, Task 2's `TestResolveNotSticky`.*
2. **An inherited unit that does not come back, or does not go.** `dvr: {}` then written without `dvr`; `outputs: {}`; `audio_language: ""` beside a template's `vi`; `layout: []` (inherits) against `[video, audio]` (overrides); `transcode: {renditions: []}` under a template with renditions and a watermark (a 422 naming the stream: `transcode.watermark: needs transcode.renditions`); `transcode: {audio: {copy: true}}` under a template with renditions (renditions and watermark kept); `thumbnail: {height: 360}` (off); each through `PUT` then `GET` then the config text then a reload. The resolved document and the running stream match the rule each time, and the ETag changes exactly when the raw record does. *Pinned by Task 2's `TestResolveOffValues`, `TestSameKeepsPresence`, Task 8's `TestTemplatesRoundTrip`, Task 11's `TestManagerTemplateEdit`, Task 14's `TestServerPutOffValues`, Task 15's `TestAutopublishInheritance`.*
3. **A rebuild that drops the cameras.** A template rendition edit with ten runtime streams publishing over RTMP and SRT, their readers blocked waiting for media when they close, and their pumps blocked on a full channel when a publisher is closed; a failover to a backup and back; a configured stream replacing a runtime one of its name (a tokenless publisher must then go). Publishers stay connected through a rebuild, with no new publish session; RTMP's codec configuration is replayed and its pump drops nothing, the new generation starting at the first key frame after the old one's last frame (the clock's key gate drops the GOP's tail); SRT and RTP resume after one discontinuity, never with a stale backlog or a misaligned TS packet; media flows again within 5 s of the new generation; a closed publisher leaks no goroutine or session. *Pinned by Task 3's `TestPumpBackpressure`, `TestPumpCloseWhileFull`, `TestTSHandOverAfterDrop`, `TestSlotCloseReparks`, `TestRTMPReplaysConfig`, `TestAttachRequiresAuth`, Task 10's `TestPublishReaderHandOver`, Task 15's `TestAutopublishSurvivesRebuild`.*
4. **A push that leaks or slips through.** A path that is a wrong RTMP key under a template prefix; a token for `private-cam1` on `public/cam1`; a play token; a token in the RTSP `SETUP` URL after `/streamid=0`; a publish to a configured stream through another template's prefix; an RTMP exact route that shadows a prefix; a `token`-role user minting a publish token; the debug log, `/metrics`, events and the session list after each. *Pinned by Task 12's `TestResolveOrder`, `TestResolveRefusals`, `TestRequestHidden`, Task 5's `TestRecordSetupQueryForms`, Task 6's `TestPublishStreamIDForms`, Task 13's `TestMintPublishRole`, Task 15's `TestAutopublishNoLeak`.*
5. **Publishers against the control plane and memory.** SRT players connecting during a config apply while a publisher's request waits; 10 000 pushes of distinct names to a `publish_auth` template without a token; an open template filled to `max_streams` and then a config edit adding 1000 streams; an RTSP publisher flooding RTP over UDP from another address; 200 runtime names created, played once over HLS and reaped. Players never wait on a publish, no apply fails because of runtime streams, nothing is created without auth, memory stays bounded. *Pinned by Task 6's `TestPublishDoesNotBlockPlayers`, Task 11's `TestRuntimeCapOnApply`, Task 7's `TestForgetAfterIdle`, Task 9's `TestRecordUDPForeignSource`, Task 12's `TestRefusedCreatesNothing`, Task 15's `TestAutopublishChurn`.*

---

## Execution waves

| Wave | Tasks (files owned) | Needs |
|---|---|---|
| 0 | 0 (Peers table only) | — |
| 1 | 1 (`internal/spec` pointers and off values, every reader of a spec across the tree, `internal/api/openapi.json`, `ingest.Env.Stream` and `PublishRequired`) | 0; M6.2 merged |
| 2a | 2 (`internal/spec`: `template.go`, `resolve.go`, `spec.go`'s `normal`, `diff.go`, `validate.go`; `openapi.json`'s `template`), 3 (`internal/publish`, new; the one `Env.Publish` field of `internal/ingest/ingest.go`), 5 (`pkg/rtsp`: `server.go`, `server_record.go` new, `server_session.go`) | 1 |
| 2b | 4 (`internal/rtmpsrv`), 6 (`internal/output/srtout`, `internal/redact`), 7 (`internal/sessions`, `internal/events/types.go`'s `Session`, `internal/api/sessions.go`'s one `Mint` call, `openapi.json`'s `Session`) | 1 |
| 3a | 8 (`internal/config`), 9 (`pkg/rtsp`: `server_udp.go`, `server_record.go`; `internal/output/rtspplay`), 11 (`internal/stream`, `internal/events/types.go`'s stream data, `openapi.json`'s `Status`) | 8: 2; 9: 5; 11: 2, 3 |
| 3b | 10 (`internal/ingest`, `internal/vod/vod.go`), 12 (`internal/autopublish`, new), 13 (`internal/api`) | 10: 3, 5; 12: 3, 4, 6, 7, 9, 11; 13: 7, 11 |
| 4 | 14 (`internal/server`, `cmd/openstreamer`) | all above |
| 5 | 15 (`internal/e2e`, CI) | 14 |
| 6 | 16 (docs) | last |

No wave has more than three tasks (the standing limit of three concurrent implementers). Waves 2a and 2b may run one after the other or interleaved by the controller, three at a time; Tasks 2 and 7, which both touch `openapi.json`, are in different waves.

Each task runs in its own worktree, branched from `rebuild` after the wave before it merged; a wave's tasks own disjoint files (Seams). A fix to a merged task is a new commit, never an amend. The gate (after Task 16 and the final review, run by the controller): `make check`, `make covercheck` on a fresh `make cover`, `make test-pinned`, `make test-ci-peers`, `make test-transcode`, `GOOS=windows`, `darwin` and `linux go vet`, and `go mod tidy` with no change.

---

### Task 0: Peer measurements

**Files:**
- Modify: this plan's Peers table only.

No production code, no committed test; throwaway scripts in the scratch directory.

- [ ] **Step 1: P1.** A 60-line TCP proxy that prints RTSP request lines in front of a scratch RTSP responder that answers `ANNOUNCE`, `SETUP` and `RECORD` with 200 (and once `461` for UDP). Publish the M4a fixture with ffmpeg 8 and 6.1.1 (`-re -i fx.ts -c copy -f rtsp -rtsp_transport tcp 'rtsp://127.0.0.1:P/cams/cam1?token=abc'`, then `udp`, then no `-rtsp_transport`, then `rtsps://` with TCP) and `gst-launch-1.0 … ! rtspclientsink location=…` if present. Record every request line and Transport header.
- [ ] **Step 2: P2, P3.** As M6.4's P2/P4, with ffmpeg publishing (`-f flv`, `-f mpegts`) and `rtmp2sink`/`srtsink`; print the `publish` command and the SRT stream ID in a scratch copy of the handlers.
- [ ] **Step 3: P4–P7.** Refuse each publisher at the earliest point and time its exit; count RTCP SRs per track in 5 s; try VLC's `--sout`; stop reading an RTMP and an SRT publisher for 15 s and resume.
- [ ] **Step 4:** Fill the table, the report file, and commit `docs(m6.5): peer measurements`.

---

### Task 1: Pointers and off values on the unchanged schema

**Files:**
- Modify: `internal/spec/spec.go` (`Stream`, `Transcode`, `clone`, `normal`, `Served`, `Assets`, `Redacted`, the helpers), `internal/spec/validate.go`, `internal/spec/diff.go`, `internal/spec/unmask.go` (nil `Outputs`), `internal/config/document.go` (`s.Outputs.PlayAuth` of a raw entry → `s.Out().PlayAuth`), `internal/ingest/ingest.go` (`Env.Stream`, `Env.PublishRequired`), `internal/api/openapi.json` (only `Stream.required` loses `inputs`, `Transcode.required` loses `renditions`, descriptions name the off values; no property changes), `internal/stream/supervisor.go` (`cloneSpec`: it copies `Transcode` into a local today (`supervisor.go:176-184`), with a shallow `Audio` and `append(nil, …)` that would turn a written `renditions: []` into nil; it becomes a call of `spec.Stream`'s deep `clone` (exported as `Clone`), then fills a nil `Outputs`), `internal/stream/env.go` (`ladderOf`, `env.go:423`, reads `t.Audio.Copy` from a local copy of `Transcode`: a nil dereference when `audio` is absent; it reads `sp.AudioOf()`), `internal/stream/status.go` (`Status.Outputs` stays a value: dereference the redacted pointer), and every hit of Step 3's grep (at c86f9c8: `internal/stream/{env,live,supervisor,generation,manager,status}.go`, `internal/server/dvr.go` (5 hits), `internal/server/sessions.go` (`collectSessions`, `statusSessions`))
- Modify (texts, D1 only): every repo text and Go literal that writes `thumbnail: {}` or `&spec.Thumbnail{…}` without `IntervalSec` and expects a thumbnail: `cmd/openstreamer/openstreamer.example.yaml`, `internal/config/document_test.go`, `internal/server/apply_test.go`, `internal/stream/check_test.go:139,142,148` (so "a thumbnail out of range" and "without the binary" still fail), and every other hit of `grep -rn 'thumbnail: {}\|Thumbnail{}\|Thumbnail{Height\|Thumbnail{Quality' internal cmd`. Go literals of the pointers: `Outputs: spec.Outputs{` → `&spec.Outputs{`, `Audio: spec.Audio{` → `&spec.Audio{`, `AudioLanguage: "vi"` → `spec.Lang("vi")`.
- Not edited: the grep's other types in `cmd/osconform`, `internal/conform`, `internal/dvr/library.go`, `internal/output/live`, `internal/transcode/native` (false positives).
- Test: `internal/spec/spec_test.go`, `validate_test.go`, `diff_test.go`; `internal/stream/manager_test.go` and `internal/config/document_test.go` (the stream-level rows below)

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
	Thumbnail     *Thumbnail `json:"thumbnail,omitempty" yaml:"thumbnail,omitempty"`
	DVR           *DVR       `json:"dvr,omitempty" yaml:"dvr,omitempty"`
	Outputs       *Outputs   `json:"outputs,omitempty" yaml:"outputs,omitempty"`
}
type Transcode struct {
	Renditions []Rendition `json:"renditions" yaml:"renditions"` // nil: absent; []: written, no ladder (D3)
	Audio      *Audio      `json:"audio,omitempty" yaml:"audio,omitempty"`
	Watermark  *Watermark  `json:"watermark,omitempty" yaml:"watermark,omitempty"` // {}: off
}
func Lang(tag string) *string        // a pointer to tag, for literals
func (s Stream) Ladder() []Rendition // Transcode.Renditions, or nil
func (s Stream) AudioOf() Audio      // the audio of a ladder: *Transcode.Audio, or HEAD's defaults when nil
func (s Stream) Language() string    // *AudioLanguage, or ""
func (s Stream) Out() Outputs        // *Outputs, or the zero Outputs
func (s Stream) Thumbnails() bool    // Thumbnail != nil && IntervalSec > 0
func (s Stream) Watermarked() bool   // Transcode.Watermark sets text or image
func (s Stream) Clone() Stream       // the deep copy (today's unexported clone): nil and [] renditions, nil and non-nil pointers kept as they are
// in ingest.Env:
Stream          string // the stream's name, for publish:// (M6.5); "" none
PublishRequired bool   // the stream's publishers need a token (R-TP9); internal/stream sets it in Task 11
```

`omitempty` would drop a written `[]` (both encoders omit an empty slice), so `Transcode` gets `MarshalJSON` and `MarshalYAML` that omit a nil `Renditions` and write a non-nil empty one as `[]`; decoding needs nothing (both decoders give `[]` as an empty non-nil slice), and every HEAD text re-encodes as before. `Diff` keeps its four results and HEAD's live set (inputs, `audio_language`, `dvr`, and `transcode.watermark` when both have a ladder). Its comparison folds, already in this task, a nil `Outputs` into `&Outputs{}`, thumbnails off into none, `transcode.watermark: {}` into none, language `""` into none and a transcode with no renditions into none (Task 2 adds `layout` and the DVR move). `cloneSpec` (`internal/stream/supervisor.go`, shared by the manager and the supervisor) fills a nil `Outputs` with `&Outputs{}`, so every spec the manager and every supervisor holds has one; `plan` compares `cloneSpec(fresh)` with `old.sp`, never a raw spec, and so do the supervisor's two `Diff` calls. `internal/stream` sets `ingest.Env.Stream` to the supervisor's name.

- [ ] **Step 1: Write the failing tests.**

```go
// internal/spec
func TestValidateTranscodeUnits(t *testing.T)
//   renditions [] alone: ok, Ladder() nil; renditions [] + audio {bitrate_kbps:128} → "transcode.audio: encoding audio needs transcode.renditions; add a copy rendition to keep the source video";
//   renditions [] + audio {copy} ok; no renditions key + audio {copy} ok; renditions [] + watermark {text:"x"} → "transcode.watermark: needs transcode.renditions";
//   audio {copy, bitrate_kbps:128} with renditions: ok (D4, as HEAD); 9 renditions: HEAD's error
func TestValidateWatermarkOff(t *testing.T)   // transcode.watermark {} ok with or without renditions; {position:"tr"} alone → "transcode.watermark: set exactly one of text and image, or nothing"
func TestThumbnailOff(t *testing.T)           // nil, {} and {height:180}: Thumbnails() false; {interval_sec:1}: true; a written thumbnail is validated on or off: {quality: 1000} and {interval_sec: 0, height: 1} still refused with HEAD's texts
func TestLanguagePointer(t *testing.T)        // nil and "" → Language() ""; "vi" ok; "xx-!!" → the HEAD error text
func TestOutputsNil(t *testing.T)             // Out() of nil is zero; Redacted, Validate, Unmask, clone of a nil-Outputs stream do not panic
func TestRenditionsEmptyKept(t *testing.T)    // clone, normal and Redacted keep renditions [] apart from nil; their ETags differ
func TestDiffFoldsOff(t *testing.T)
//   Outputs nil vs &Outputs{}: ChangeNone; thumbnail nil vs {} vs {height:360}: ChangeNone; transcode nil vs {renditions: []} vs {renditions: [], audio: {copy}}: ChangeNone;
//   watermark nil vs {} (ladder on both): ChangeNone; language nil vs "": ChangeNone
func TestDiffLiveSet(t *testing.T)            // HEAD's rows unchanged, same results
func TestShapeUnchanged(t *testing.T)
//   every HEAD config and JSON text of the repo's tests (a table of 20, the example config included) decodes to the same Stream as at HEAD and re-encodes byte-identically
//   but for D2's omitted absent units; the written off values (renditions [], watermark {}, audio_language "", outputs {}, dvr {}) round-trip in YAML and JSON
// internal/stream
func TestThumbnailOffRunsNone(t *testing.T)   // a stream with thumbnail: {} has no thumbnailer (status, and no child spawned); with {interval_sec: 10}: one
func TestAudioCopyNoLadder(t *testing.T)      // transcode: {audio: {copy: true}} with no renditions runs no transcoder: one hub "<name>", Served() = [name]
func TestReplaceUnchangedWithoutOutputs(t *testing.T) // a stream without an outputs key, replaced by the same text: "unchanged", no stream.updated
func TestCloneSpecKeepsOffValues(t *testing.T) // cloneSpec of a spec with renditions [], audio nil, watermark {}, audio_language "", dvr {}: each kept as written (DeepEqual), no pointer shared; a nil Outputs filled
func TestLadderWithoutAudio(t *testing.T)      // a ladder with no audio key: ladderOf does not panic and encodes audio with HEAD's defaults (AudioOf); audio {copy}: copied
// internal/config
func TestParseNoOutputs(t *testing.T)         // a stream entry without outputs parses, no panic, PlayAuth false
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/spec/`. Expect compile errors.
- [ ] **Step 3: Implement the spec changes, then clear this grep** (the edits the compiler cannot find, because each still compiles):

  ```
  grep -rn 'Transcode != nil\|Transcode == nil\|Thumbnail != nil\|Thumbnail == nil\|\.Outputs\.\|\.AudioLanguage\|Transcode\.Watermark\|Transcode\.Renditions\|Transcode\.Audio' internal cmd --include='*.go'
  grep -rn ':= \*[a-z.]*Transcode\|= \*[a-z.]*Transcode\b\|\bt\.Audio\b\|\bt\.Renditions\b\|\bt\.Watermark\b\|append(\[\]spec\.Rendition(nil)\|append(\[\]Rendition(nil)' internal cmd --include='*.go'   # a Transcode copied into a local (an alias the first grep misses)
  ```

  Each hit becomes: `sp.Ladder() != nil` / `sp.Ladder()`; `sp.AudioOf()`; `sp.Transcode.Watermark` gated by `Watermarked()`; `sp.Thumbnails()`; `sp.Language()`; on a raw spec (`config`, `api`, `Unmask`, `Redacted`, anything reading `Doc.Streams` or `Manager().Get`) `sp.Out().X`; on a manager- or supervisor-held spec `sp.Outputs.X` stays. Every hit file joins this task's Files list in the commit message. The hits in `cmd/osconform`, `internal/conform`, `internal/dvr`, `internal/output/live` and `internal/transcode/native` are other types: not edited. No behaviour changes but R-TP3's.
- [ ] **Step 4: Rewrite the texts** of the Files list (D1's thumbnails; the three pointers' Go literals). No other YAML or JSON text changes. A test whose assertion changes meaning is a bug in this step, not a frozen exception.
- [ ] **Step 5: Run** `go build ./... && go vet ./... && make test`. Expect a pass; `git diff --stat` shows no test deleted.
- [ ] **Step 6: Commit** `refactor(spec): absent and off told apart on the unchanged schema; thumbnail: {} is off`

---

### Task 2: Templates and `Resolve`

**Files:**
- Create: `internal/spec/template.go`, `internal/spec/resolve.go`
- Modify: `internal/spec/spec.go` (`Stream.Template`, `normal`, `Same`, `clone`), `internal/spec/diff.go` (`effective()`: ignore `Template`, fold DVR and layout), `internal/spec/validate.go` (`template` key shape; `publish://` at most once per stream), `internal/api/openapi.json` (`template` in `Stream`)
- Test: `internal/spec/template_test.go`, `internal/spec/resolve_test.go` (new), `internal/spec/dvr_test.go` (M6.2's equal-ETag row flips: frozen exception 2)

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
	MaxPrefixJoined   = 61 // bytes of the prefix joined by "-"
	PublishURL        = "publish://"
)
type Template struct {
	Name        string   `json:"name" yaml:"name"`
	Prefixes    []string `json:"prefixes,omitempty" yaml:"prefixes,omitempty"`
	PublishAuth bool     `json:"publish_auth,omitempty" yaml:"publish_auth,omitempty"`
	MaxStreams  int      `json:"max_streams,omitempty" yaml:"max_streams,omitempty"`
	// the units, with Stream's field names, types and tags:
	Inputs []Input; Layout []string; AudioLanguage *string; Transcode *Transcode // renditions, audio and watermark: three units
	Thumbnail *Thumbnail; DVR *DVR; Outputs *Outputs
}
func (t Template) Validate() error // ValidateWith(nil)
// ValidateWith checks shape only ("spec: validate: <field>: ..."), with R-TP5's prefix-template rules
// (publish:// once, no listen input, no push); listen reports a listen input URL (config passes
// ingest.Listens; spec cannot import ingest); nil knows none.
func (t Template) ValidateWith(listen func(url string) bool) error
func (t Template) AcceptsPublish() bool       // len(Prefixes) > 0
func (t Template) Redacted() Template         // as Stream.Redacted
func (t Template) Assets() []string
func ValidPrefix(p string) error              // R-TP8's prefix rules (apps are config's check)
func PrefixesOverlap(a, b string) bool        // equal, or one is a segment-prefix of the other
func JoinName(prefix, seg string) string      // strings.ReplaceAll(prefix, "/", "-") + "-" + seg; the caller checks ValidName
func Resolve(s Stream, t *Template) Stream    // X13, a deep copy
func (s Stream) Same(o Stream) bool           // DeepEqual of normal(); keeps unit presence
func (s Stream) Publishes() bool              // an input is exactly PublishURL
func IsPublishURL(u string) bool
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestResolveUnits(t *testing.T)
//   table over the nine units (transcode.renditions, transcode.audio, transcode.watermark each a row): a stream that writes the unit keeps its own, whole (a template rendition list of 3 vs the stream's of 1 → 1);
//   one that omits it gets the template's; a stream that writes transcode {audio} keeps the template's renditions and watermark; the result shares no slice, map or pointer with either input (mutate both after, the result is unchanged)
func TestResolveCoversEveryField(t *testing.T) // reflect over spec.Stream and spec.Transcode: every field but Name, Disabled, Template (and the Transcode pointer itself) has a row in TestResolveUnits' table (by field path)
func TestResolveOffValues(t *testing.T)
//   template dvr {retention_hours:24}: stream dvr {} → resolved not Recorded(); stream no dvr → Recorded();
//   template thumbnail {interval_sec:5}: stream {} → !Thumbnails();
//   template language "vi": stream "" → Language() ""; template outputs {hls,dash}: stream {} → Out() zero;
//   template transcode {renditions, audio {bitrate_kbps}}: stream transcode {renditions: []} → Ladder() nil, the template's audio resolves and Validate refuses it (encoded audio needs renditions); with audio {copy} in the template: accepted;
//   template transcode.watermark {text}: stream transcode {watermark: {}} → !Watermarked()
func TestResolveLists(t *testing.T)           // stream inputs [] or nil → template's; layout [] → template's; layout [video,audio] → its own
func TestResolveNotSticky(t *testing.T)
//   template outputs {hls, play_auth, srt, srt_passphrase P}: stream outputs {hls} → PlayAuth false, no passphrase, no srt;
//   stream with no outputs → the template's whole, PlayAuth true, passphrase P
func TestResolveNil(t *testing.T)             // Resolve(s, nil): equal to s but Outputs non-nil; Template kept
func TestSameKeepsPresence(t *testing.T)
//   dvr nil vs {}: Same false, ETag differs, Diff ChangeNone; layout nil vs [video,audio]: Same false, ETag differs, Diff ChangeNone;
//   nil vs empty inputs: Same true
func TestDiffIgnoresTemplate(t *testing.T)    // resolved docs equal but Template differs: ChangeNone
func TestValidatePublishOnce(t *testing.T)    // a stream with two publish:// inputs → "inputs[1].url: publish:// is repeated"
func TestTemplateValidate(t *testing.T)
//   name invalid; a unit's own errors ("outputs.push[1].url: repeated"); no inputs ok (shape only);
//   prefixes with 0 publish:// → "inputs: a template with prefixes needs one publish:// input"; 2 → "inputs[1].url: publish:// is repeated";
//   a listen input (ValidateWith returning true) → R-TP5's text; a push with prefixes → R-TP5's text; 9 prefixes; max_streams -1 and 1001
func TestValidPrefix(t *testing.T)            // "cams", "a/b/c/d" ok; "", "/cams", "cams/", "a//b", "Cams", "a-b", "a/b/c/d/e", joined over 61 bytes refused
func TestPrefixesOverlap(t *testing.T)        // cams/cams, cams/cams/hd: true; cams/camsx, cams/hd vs cams/sd: false
func TestJoinNameUnique(t *testing.T)         // for every pair of non-overlapping valid prefixes in a generated set and segs, JoinName is injective
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Resolve|Same|Template|Prefix|DiffIgnores|PublishOnce|JoinName' ./internal/spec/`. Expect compile errors.
- [ ] **Step 3: Implement.** `Resolve` copies `s.clone()`, fills each unit absent in `s` from a clone of `t`'s, building a fresh `Transcode` field by field when either side has one (renditions absent = nil, audio and watermark absent = nil pointers), and fills `Outputs`. M6.2's `dvr_test.go` row asserting equal ETags for nil and `{}` DVR is edited in place to assert they differ (frozen exception 2), not deleted. `normal()` stops folding `dvr: {}` and `layout: [video, audio]`; those folds move into `Diff`'s `effective()` beside Task 1's.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/spec/ ./internal/api/` and `make test`. Expect a pass (M6.2's diff tests keep their results through `Diff`; `TestOpenAPIMatchesSpec` passes with `template`).
- [ ] **Step 5: Commit** `feat(spec): templates and resolution at read time`

---

### Task 3: `internal/publish`, pumps and slots

**Files:**
- Create: `internal/publish/publish.go` (registry, slots), `internal/publish/pump.go` (the three publishers), `internal/publish/doc.go`
- Modify: `internal/ingest/ingest.go` (one field: `Env.Publish *publish.Registry`, with its doc; nothing reads it yet)
- Test: `internal/publish/publish_test.go`, `internal/publish/pump_test.go`, `internal/publish/srt_test.go` (a real gosrt pair on 127.0.0.1:0)
- Uses: nothing of Task 5 (same wave): `NewRTP` takes a narrow `RecordSource` interface that `*rtsp.ServerSession` will satisfy once Task 5 merges (pre-flight P3); its tests use a fake

**Interfaces:**
- Produces:

```go
// Unit is one item a publisher read: exactly one of RTMP, TS, RTP is set, by its protocol, or
// Resync alone: the first unit after a TS or RTP publisher was handed over, data having been dropped.
type Unit struct {
	RTMP    *rtmp.Media  // an audio, video or AMF0 data message
	TS      []byte       // whole 188-byte TS packets
	RTP     *rtsp.Packet // one RTP or RTCP packet of a record session
	Resync  bool
	Arrival time.Time
}
// in ingest.Env (internal/ingest/ingest.go), declared here:
Publish *publish.Registry // the server's slots, for publish:// (M6.5); nil: publish:// fails to open
// Publisher is one connected publisher whose pump reads its transport. Next returns the next unit,
// the transport's end error once the pump ended (io.EOF on a clean end), or ctx.Err() with nothing
// consumed. Close ends it (idempotent, never blocks on the peer); Done closes when the pump ended.
// String/LogValue show "publish.<Protocol>" only.
type Publisher interface {
	Protocol() string // "rtmp", "srt", "rtsp"
	Next(ctx context.Context) (Unit, error)
	Close() error
	Done() <-chan struct{}
	LastUnit() time.Time // the arrival of the newest unit read (the pump's atomic stamp), or the start
	Counters() map[string]uint64 // TS: seq_gaps; RTP: discarded; RTMP: none. Safe from any goroutine
}
func NewRTMP(conn *rtmp.ServerConn) Publisher
func NewTS(conn srt.Conn, remote net.Addr) Publisher // reads with ReadPacket only (never Read), to see gosrt's sequence numbers
// RecordSource is what NewRTP needs of an RTSP record session (*rtsp.ServerSession after Task 5; Task 10's TestDiscarderIsReal asserts it).
type RecordSource interface {
	ReadPacket(ctx context.Context) (rtsp.Packet, error)
	DiscardQueued() int
	Close() // as rtsp.ServerSession.Close, which returns nothing; the publisher's Close() error calls it and returns nil
}
func NewRTP(sess RecordSource) Publisher

const (
	PumpDepth     = 256
	TakeoverIdle  = 2 * time.Second
	ParkTimeout   = 5 * time.Second
	ReparkTimeout = 15 * time.Second
)
var (
	ErrAttached = errors.New("publish: the stream already has a reader")
	ErrBusy     = errors.New("publish: the stream has a live publisher")
	ErrNoReader = errors.New("publish: no reader took the publisher")
	ErrClosed   = errors.New("publish: closed")
)
type Registry struct{ /* unexported */ }
func NewRegistry(now func() time.Time) *Registry                    // nil now: time.Now
func (r *Registry) Attach(name string, requireAuth bool) (*Slot, error)
// OfferInfo is what the registry knows of a publisher's grant.
type OfferInfo struct {
	Authorized bool
	TokenID    string // "" without a token or without an id
}
func (r *Registry) Offer(name string, p Publisher, info OfferInfo) error // returns at once; ErrBusy, ErrClosed refuse p (the caller closes it)
func (r *Registry) Busy(name string) bool                           // the registry's own clock
func (r *Registry) Retire(name string, idle time.Duration) bool     // R-TP14's atomic idle test-and-set
func (r *Registry) LastMedia(name string) (time.Time, bool)         // false: no slot
func (r *Registry) OnExpire(f func(name string, p Publisher))       // called, outside the lock, for each parked publisher closed at its park timeout
func (r *Registry) Close()                                          // closes every parked publisher and stops its timers; later Offers: ErrClosed
type Slot struct{ /* … */ }
func (s *Slot) Next(ctx context.Context) (Publisher, error) // the parked or next publisher; an unauthorized one is closed instead when the slot requires auth
func (s *Slot) Close()                                      // detaches; the current publisher is re-parked for ReparkTimeout (closed instead when retired)
```

Takeover: `Offer` while the current publisher's `LastUnit` (or its offer, before any) is within `TakeoverIdle` → `ErrBusy`; otherwise the current one is closed and the new one becomes current. A publisher whose `Done` closed stops being current.

- [ ] **Step 1: Write the failing tests** with a fake clock, `rtmp` test conns, an `io.Pipe` and a fake record session.

```go
// pump_test.go
func TestPumpBackpressure(t *testing.T)    // no consumer: the RTMP pump stops after PumpDepth units and the peer's writes block (a counting test conn); a consumer then gets every unit in order
func TestPumpTSWholePackets(t *testing.T)  // a TS stream written in 100-byte pieces: every Unit.TS is a multiple of 188 bytes, the remainder carried, the bytes in order; after a hand-over the remainder is gone and the next TS unit starts on a packet boundary (0x47)
func TestPumpEnd(t *testing.T)             // the peer closes: Next returns the queued units, then io.EOF; Done closed; a read error is returned as is, once queued units are taken;
//   a fake srt.Conn returning io.EOF for one out-of-order packet between two good ones: not the end, both good packets delivered; 64 io.EOF in a row: the end;
//   a fake whose payload buffers are reused after Decommission: the delivered TS bytes are unchanged (copied first)
func TestPumpCloseUnblocks(t *testing.T)   // a Next blocked on an empty channel returns at Close; Close never waits on the peer
func TestPumpCloseWhileFull(t *testing.T)  // each of the three pumps with a full channel and no consumer: Close, Done closes within 1 s, the goroutine count is back to baseline
func TestRTPHandOverResync(t *testing.T)   // a record publisher whose pump is blocked on a full channel with 300 more in the session's queue (a fake RecordSource), handed over, under -race: DiscardQueued called from the pump's goroutine, the new reader's first Next is Resync, and no unit read before the hand-over follows it
// srt_test.go
func TestTSHandOverAfterDrop(t *testing.T)
//   a real gosrt caller writing 3 MB at once to a parked TS publisher whose pump is blocked on a full channel (gosrt drops past its readQueue), then more after 1 s;
//   handed over, under -race: the first Next is Resync, and the first data unit's packet follows the sequence gap (a test hook exposes each unit's sequence number)
func TestTSHandOverNoDrop(t *testing.T)    // a fake srt.Conn, a short park with nothing dropped: after Resync the data continues from the first queued packet, nothing lost, whole packets
func TestTSHandOverScanStops(t *testing.T) // a fake srt.Conn whose ReadPacket returns 10 queued packets at once, then blocks 5 ms: the scan stops at the 11th read, keeps the 10, and delivers them within 20 ms
func TestTSHandOverNoDropLive(t *testing.T) // a real gosrt caller sending TS at about 2 Mb/s, parked 1 s (no drop), handed over: after Resync the first data unit arrives within 100 ms, not withheld until 1024 packets, and no packet is lost
func TestTSGapNoResync(t *testing.T)       // a single lost packet mid-stream (no hand-over): no Resync, the data passes on, Counters()["seq_gaps"] is 1
func TestRTMPReplaysConfig(t *testing.T)   // after @setDataFrame, video and audio sequence headers and 10 frames read by reader A, with 300 more queued and the pump blocked on the full channel, the publisher is re-parked and taken by reader B: B's next three Next are the three config units, then frame 11, 12, … with none dropped; -race clean
func TestNextCtx(t *testing.T)             // a cancelled ctx: ctx.Err(), no unit consumed
func TestPublisherHidden(t *testing.T)     // %v, %+v, %#v, slog and json.Marshal of each publisher and of a Unit show the protocol only
// publish_test.go
func TestAttachOnce(t *testing.T)          // a second Attach of a name: ErrAttached; after Close, Attach succeeds
func TestOfferThenAttach(t *testing.T)     // Offer with no reader parks; Attach then Next returns it at once
func TestSlotCloseReparks(t *testing.T)    // a reader with a Next of the publisher blocked closes: the Next returns, a new Attach's Next returns the same publisher, nothing closed, no unit lost
func TestSlotCloseNoReader(t *testing.T)   // re-parked and no new reader within ReparkTimeout: closed, OnExpire once; a fresh offer's park ends at ParkTimeout
func TestAttachRequiresAuth(t *testing.T)  // a publisher offered with authorized false, parked; Attach(name, true): Next closes it and waits for the next; Attach(name, false) takes it
func TestBusyTakeover(t *testing.T)
//   current sent 1 s ago: Offer → ErrBusy, Busy true; 3 s ago: the new one replaces, the old is closed; re-parked 5 s ago (pump idle): Offer → ErrBusy until the park ends;
//   re-parked with token ID "cam-1": an authorized offer with ID "cam-1" replaces it at once (the old closed); ID "cam-2" or no ID: ErrBusy;
//   a current publisher with ID "cam-1" that sent 1 s ago: an offer with ID "cam-1" → ErrBusy (no replacement by ID while it sends)
func TestRetire(t *testing.T)              // last unit 31 s old, nothing parked: Retire(30 s) true, then Offer → ErrBusy and Close closes the current; 29 s old or a parked publisher: false
func TestSlotRemoved(t *testing.T)         // no reader, no publisher: the name is gone from the registry
func TestOfferAfterClose(t *testing.T)     // Registry.Close then Offer: ErrClosed, the publisher not closed by the registry
func TestParkTimers(t *testing.T)          // after Registry.Close no timer is live (an internal count is 0)
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/publish/`. Expect compile errors.
- [ ] **Step 3: Implement.** The TS read-ahead's 1 ms threshold is a field of the TS pump (`scanStall`) that the drop test may raise, so a loaded CI host does not cut the scan short. The RTMP replay serves the newest config messages; a frame queued before a mid-park codec change then decodes against the newer header: accepted and stated in the package doc (an encoder changes codec config only at a restart, which is a new publisher). A pump is one goroutine: read, stamp `LastUnit`, send with `select { case ch <- u: case <-done: return; case <-handover: }` (TS, RTP) or `select { case ch <- u: case <-done: return }` (RTMP), until the read fails or `done` closes; `Close` closes `done`, then the transport. `handOver()` (called by `Slot.Next` when a publisher gets a second reader) only signals `handover`; for TS and RTP the pump then, in its own goroutine, drops the unit in hand, empties its channel and does R-TP14's discard (the TS pump drops its remainder and scans: first gap, a read that took over 1 ms, or 1024 packets; the RTP pump calls `RecordSource.DiscardQueued`), and queues one `Unit{Resync: true}`. For RTMP, `handOver()` instead sets the replay list under the publisher's mutex, which `Next` serves first; the RTMP pump keeps its unit in hand and its channel. The TS pump copies `p.Data()` into its own buffer before `p.Decommission()` (gosrt pools the payload), never calls `Read`, and treats `io.EOF` from `ReadPacket` as an out-of-order packet gosrt skipped unless 64 come in a row with no packet between (a closed conn returns it at once). The registry has one mutex for the map and the slots' fields; per slot, a channel of capacity 1 for the parked publisher; timers via an unexported `afterFunc` field (tests replace it); `OnExpire` and publishers' `Close` are called with no lock held.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/publish/`. Expect a pass, coverage ≥ 85 %.
- [ ] **Step 5: Commit** `feat(publish): publishers with their own read loop, and named slots`

---

### Task 4: `internal/rtmpsrv`, the publish resolver

**Files:**
- Modify: `internal/rtmpsrv/registry.go` (`listener`, `reserve`, `detach`, new `RegisterResolver`)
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
func TestResolverKeepsListener(t *testing.T) // the play handler unregistered while a resolver is attached: the listener stays open and still resolves; the resolver's unregister then closes it
func TestResolverUnregisterWaits(t *testing.T) // unregister returns after an in-flight Resolve and Offer return; none is called after
func TestPlayUnchanged(t *testing.T)          // with a resolver set, a play of "live/cam1" goes to the play handler as before
```

- [ ] **Step 2: Run** `go test -count=1 -run Resolver ./internal/rtmpsrv/`. Expect compile errors.
- [ ] **Step 3: Implement.** `reserve` gains the TCP conn's `RemoteAddr()` and `l.tls != nil` as arguments (it has neither today; `serve`'s `decide` closure passes them), and the query is `joinQuery(req.Query, query)` as `admit` builds it. The listener holds `resolver PublishResolver` and a `sync.WaitGroup` for its calls (unregister waits, as a play route's); `detach`'s close test also requires no resolver. In `reserve`, when `rt == nil` and a resolver is set: call it outside `l.reg.mu` with `rtmp.NormalizePath`'s query joined to `req.Query` (`joinQuery`), then `sink.Busy(l.now())`. A resolved publish holds an ephemeral `*route{sink}` that is never in `routes`, so `release` and `serve` work unchanged.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/rtmpsrv/`. Expect a pass with every existing test unchanged.
- [ ] **Step 5: Commit** `feat(rtmpsrv): a publish resolver for paths without a route`

---

### Task 5: `pkg/rtsp`, ANNOUNCE and RECORD over TCP

**Files:**
- Create: `pkg/rtsp/server_record.go`
- Modify: `pkg/rtsp/server.go` (`handle`, `ServerConfig.Authorize` doc, `AuthRequest` doc, `ServerStats`, the `Public` header, `serverConn.readFrame` for a record session's channels), `pkg/rtsp/server_session.go` (record state, `ReadPacket`, `Close` without BYE for a record session)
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
func (s *ServerSession) DiscardQueued() int // empties the record queue without blocking; returns how many packets it dropped
// ServerStats gains: RecordSessions int; RecordDropped uint64.
const recordQueue = 1024
```

- [ ] **Step 1: Write the failing tests** with a scripted client over loopback and the M2c fixture's SDP.

```go
func TestRecordTCP(t *testing.T)
//   ANNOUNCE (H.264 + AAC SDP, URL ?token=abc) → Authorize sees Method ANNOUNCE, path "cams/cam1", query "token=abc";
//   SETUP …/streamid=0 and /streamid=1 mode=record RTP/AVP/TCP interleaved=0-1, 2-3 → 200 with the same channels;
//   RECORD → 200; Record is called; interleaved RTP on 0 and RTCP on 1 arrive by ReadPacket with Track 0, and on 2 with Track 1; TEARDOWN ends ReadPacket with ErrTeardown
func TestRecordTLS(t *testing.T)             // the same over ServeTLS (tlstest certificate)
func TestRecordSetupQueryForms(t *testing.T)
//   SETUP URLs "…/cams/cam1/streamid=0", "…/cams/cam1?token=abc/streamid=0", "…/cams/cam1/streamid=0?token=abc" all bind to the announced media; Authorize is asked once (at ANNOUNCE)
func TestRecordRefused(t *testing.T)         // hook false → 403, nothing kept; grant with Status 404 → 404; no Recorder handler → 405 as at HEAD, Public without ANNOUNCE
func TestRecordProtocolErrors(t *testing.T)
//   ANNOUNCE without body or with another Content-Type → 400; 17 media → 400; body over Limits → the connection closes, ProtocolErrors +1 (HEAD's handling);
//   RECORD before SETUP → 455; SETUP record on an unannounced path → 455; RTP/SAVP → 461; UDP on a server without UDPHost → 461;
//   a second ANNOUNCE → 455; PLAY on a record session → 455; interleaved data on channel 6 → dropped, ProtocolErrors +1
func TestRecordQueueDrops(t *testing.T)      // a Record that never reads: past 1024 packets RecordDropped grows, the connection is not blocked; DiscardQueued then returns 1024 and the next ReadPacket waits for a new packet
func TestRecordNoQueryKept(t *testing.T)     // the session's stored URLs and Announced().Media[i].Control hold no query; an SDP parse error's text holds nothing of the body
func TestRecordCloseNoBye(t *testing.T)      // ending a record session writes no RTCP BYE
func TestPlayUnchanged(t *testing.T)         // DESCRIBE/SETUP/PLAY rows of server_test pass as before with a Recorder handler set
```

- [ ] **Step 2: Run** `go test -count=1 -run Record ./pkg/rtsp/`. Expect compile errors.
- [ ] **Step 3: Implement.** ANNOUNCE stores `announced{path, desc}` on the connection after the hook admits it (the grant kept for the session); `setup` branches on `mode=record` to a record session (TCP interleaved only in this task); `serverConn.readFrame` routes a record session's even channel to RTP and odd to RTCP into the session's queue (non-blocking send, drop and count) and counts a channel no session holds as a protocol error. The pending-cap release happens at RECORD as at PLAY. The `Public` header of OPTIONS and the `Allow` header of a 405 (both the constant `publicMethods` today) are computed per handler: ANNOUNCE and RECORD only when it is a `Recorder`. The whole record SETUP, its transport choice included, lives in `server_record.go` (`setup` only branches to it), so Task 9 stays in its files.
- [ ] **Step 4: Run** `go test -race -count=1 ./pkg/rtsp/`. Expect a pass with every existing test unchanged.
- [ ] **Step 5: Commit** `feat(rtsp): ANNOUNCE and RECORD over TCP on the server`

---

### Task 6: `internal/output/srtout` publish requests, and the `publish:`/`read:` key in `redact`

**Files:**
- Modify: `internal/output/srtout/srtout.go` (`Options`, `parseStreamID`, `answer`, the package doc), `internal/redact/redact.go` (rule 4's `publish:` resource)
- Test: `internal/output/srtout/publish_test.go` (new), `internal/redact/redact_test.go` (rows)

**Interfaces:**
- Produces:

```go
// PublishHandler takes the publish requests of the listener: an access-control stream ID with
// m=publish, or a plain one starting "publish:". resource is the stream ID's resource cut at its
// first "?", query what follows (it may hold a credential and must not be logged). AnswerPublish is
// called from the accept loop and must return at once: the handler Accepts or Rejects req later,
// from a goroutine of its own, and owns the accepted connection.
type PublishHandler interface {
	AnswerPublish(req srt.ConnRequest, resource, query string)
}
// in Options:
Publish PublishHandler // nil: a publish request is refused as a bad mode, as at HEAD
```

`parseStreamID` returns a mode (`modeRequest`, `modePublish`) beside resource and query; a `t` other than `stream` stays refused. `redact`: in a stream ID (`streamid=` of an SRT URL), a resource after `publish:` or `read:` has its last `/`-segment shown as `RTMPKey` shows a key.

- [ ] **Step 1: Write the failing tests** with gosrt callers on loopback.

```go
func TestPublishStreamIDForms(t *testing.T)
//   "#!::r=cams/cam1?token=T,m=publish" and "publish:cams/cam1?token=T" reach AnswerPublish with resource "cams/cam1", query "token=T";
//   "#!::r=live/cam1,m=request", "live/cam1" and "cams/cam1" stay play requests; "#!::m=publish" (no r) → resource ""
func TestPublishWithoutHandler(t *testing.T)  // REJ_RESOURCE, RejectedMode +1, as at HEAD
func TestPublishNotCounted(t *testing.T)      // with a handler: no field of Stats moves, no player cap is taken, for an accepted and a rejected publish
func TestPublishDoesNotBlockPlayers(t *testing.T) // a handler that holds its request for 3 s in its own goroutine: a play request on the same listener is admitted within 1 s
func TestPublishQueryNotKept(t *testing.T)    // nothing of the query reaches Stats, logs (a capturing slog handler) or errors
// internal/redact
func TestRedactPublishStreamID(t *testing.T)  // "srt://h:1?streamid=publish:live/abcdef" and "…read:live/abcdef" show "…:live/ab" + mask as RTMPKey does; "publish:live/cam?token=T" hides the token as before; a plain play stream ID is unchanged
```

  New tests mint tokens only through the package's existing helper in `session_test.go`, which Task 7 rewrites (wave 2b, same package, another file); a direct `svc.Mint(stream, …)` would break after that merge.
- [ ] **Step 2: Run** `go test -count=1 -run Publish ./internal/output/srtout/ ./internal/redact/`. Expect compile errors.
- [ ] **Step 3: Implement.** In `answer`, before `stream`: parse the ID; a publish mode goes to `opt.Publish.AnswerPublish` (or the HEAD refusal) and returns.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/output/srtout/ ./internal/redact/`. Expect a pass with every existing test unchanged (`FuzzRedact*` seeds gain the new form).
- [ ] **Step 5: Commit** `feat(srtout): hand publish requests of the shared listener to a handler`

---

### Task 7: `internal/sessions`, the publish side

**Files:**
- Modify: `internal/sessions/session.go` (`Record.Direction`, `Grant.Publish`), `gate.go` (`PublishRequest`, `AuthorizePublish`, the four errors, `Mint` with an action), `tracker.go` (`OpenPublish`, sweep, `Forget`, `Filter.Direction`, counts), `shard.go` (the publish hold key), `collect.go` (R-TP18's two series and `openstreamer_publish_refused_total`), `internal/events/types.go` (`Session.Direction`), `internal/api/sessions.go` (its `Sessions` interface's `Mint` and its one call, passing `token.Play`; Task 13 adds the body's `action`), `internal/api/openapi.json` (`direction` in `Session`, required); every other caller of `Mint` (pre-flight P7): `internal/output/{httpts,rtmpplay,rtspplay,srtout}/session_test.go`, `internal/api/sessions_test.go` (`fakeSessions.Mint`), `internal/sessions/gate_test.go`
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
var (
	ErrMissing = errors.New("sessions: no token")
	ErrInvalid = errors.New("sessions: invalid token")
	ErrExpired = errors.New("sessions: expired token")
	ErrHeld    = errors.New("sessions: held after a kick")
) // each wraps ErrForbidden (errors.Is), so Authorize's callers are unchanged
type PublishRequest struct {
	Protocol Output // RTMP, SRT or RTSP
	Stream   string // the resolved stream name
	Query    Query
	Remote   netip.AddrPort
	Secure   bool
	Required bool   // the route needs a token (R-TP9); false: a token is verified when present, else the grant is unauthorized
}
// AuthorizePublish verifies the request's token for token.Publish and Stream with the secret in force
// and refuses a held publisher. A refusal is counted in openstreamer_publish_refused_total{protocol,reason}.
func (s *Service) AuthorizePublish(r PublishRequest) (Grant, error)
func (s *Service) OpenPublish(g Grant, kick func()) *Session // never rate-limited; Session.Add counts received bytes
func (s *Service) Forget(stream string)                       // R-TP15
func (s *Service) Revoke(id, reason string) bool             // ends a session with reason through the revoked-first path Kick uses (its kick func run; a later CloseWith keeps the revoke's reason), with no hold; false: no such live session
func (s *Service) CountRefusedPublish(proto Output, reason string) // autopublish's non-token reasons (unknown, taken, busy, limit, failed, encrypted, no_reader)
// Mint (M6.4's R-SE13) takes the action; the mint route passes token.Play until Task 13.
func (s *Service) Mint(action token.Action, stream string, ttl time.Duration, id string) (text string, expires time.Time, err error)
// Filter gains: Direction string ("", DirPlay, DirPublish).
```

- [ ] **Step 1: Write the failing tests** with the fake clock and `Sweep`.

```go
func TestAuthorizePublish(t *testing.T)
//   Required: a publish token of "cams-cam1": ok, Grant.Publish, Authorized, TokenID; for "public-cam1": ErrInvalid; a play token: ErrInvalid; expired: ErrExpired;
//   none: ErrMissing; no secret configured: ErrInvalid; each counted under its protocol and reason, nothing else counted
func TestAuthorizePublishOpen(t *testing.T)     // Required false: no token → ok, Authorized false; a good token → Authorized, its expiry kept; a bad token → ok, Authorized false
func TestPublishSessionRecord(t *testing.T)     // OpenPublish: listed with direction "publish", output "rtmp"; play records have direction "play"; Filter{Direction} selects
func TestPublishNotInPlayCounts(t *testing.T)   // Counts("cams-cam1") and Totals ignore it; openstreamer_publish_sessions{protocol="rtmp"} is 1
func TestPublishKickHolds(t *testing.T)         // Kick: the kick func runs once, the record ends "kicked"; AuthorizePublish from the same IP for that stream: ErrHeld for 60 s over rtmp, srt and rtsp; a play of the same viewer is not held
func TestPublishExpiry(t *testing.T)            // Sweep past exp: ended "token_expired", kick func run; a new secret: a Required session ended "auth", an open one without a token kept
func TestPublishEvents(t *testing.T)            // session.started and session.ended carry direction "publish"; never suppressed by the inferred-session bucket
func TestRevoke(t *testing.T)                   // Revoke(id, "auth"): ended "auth", kick func run once; the output's CloseWith("closed") after it changes nothing (one session.ended, reason auth); no hold (the same viewer is admitted at once); unknown id: false
func TestForget(t *testing.T)                   // no session open: Forget drops the name's counts and served state at once (an internal size probe is 0)
func TestForgetAfterIdle(t *testing.T)          // an inferred HLS session open: Forget keeps it; Sweep past the idle timeout ends it and the probe is 0
func TestPublishRequestHidden(t *testing.T)     // %v etc. of PublishRequest show protocol and stream only
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Publish|Forget' ./internal/sessions/`. Expect compile errors.
- [ ] **Step 3: Implement.** Publish sessions share the shards, the sweep and the kick machinery; the sweep's `auth` rule for a publish session of a token route is "its token no longer verifies under the secret in force"; the publish hold key is (stream, direction, IP, token tag), no output, built by `holdOf` with the direction in the output's place (`shard.go`). Publish refusals get their own counter array: `refusedN` is indexed by the six play outputs. A forgotten name's state goes when `removeLocked` drops its last session, or at the sweep. `TestPlainFieldsReviewed` gains `direction`.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/sessions/ ./internal/events/ ./internal/api/`. Expect a pass; M6.4's allocation tests (`TestAddAllocs`, `TestHTTPSegmentAllocs`) unchanged; `TestOpenAPIMatchesSpec` passes.
- [ ] **Step 5: Commit** `feat(sessions): publish tokens, publish sessions and pruning of names`

---

### Task 8: `internal/config`, the `templates` section

**Files:**
- Create: `internal/config/templates.go`
- Modify: `internal/config/document.go` (`Document.Templates`, `rawDocument`, `parse`: templates before streams, each stream resolved before `Validate`, R-TP5's errors), `internal/config/mask.go` (`resolveTemplates`, `resolve` parametrised by its entry reference, `resolvers`), `internal/config/edit.go` (`SetStream` keeps `template`)
- Test: `internal/config/templates_test.go` (new), `internal/config/mask_test.go` (resolver rows)

**Interfaces:**
- Consumes: Task 2 (`Template.ValidateWith`, `Resolve`, `ValidPrefix`, `PrefixesOverlap`). `config` does not import `ingest`: it takes the listen test as `Options.Listens` (nil: none known), which Task 14 sets to `ingest.Listens` (Task 10).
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

Checks, in this order, collected (R-TP5): each template (`templates[i] (name): …`), `publish_auth` or `max_streams` without `prefixes`, an open prefix template without `max_streams` (1 to 1000), repeated names, overlapping prefixes (`templates[2] (b).prefixes[0]: overlaps templates[0] (a).prefixes[1]`), a prefix that `PrefixesOverlap`s `server.rtmp.app`, `server.rtsp.app` or `server.srt.app` (resolved, whole apps), more than `MaxTemplates`, a `publish_auth` template without `sessions.token_secret`, the probe runtime stream (its `Validate` only: the `publish://` secret rule is a configured stream's); then each stream: raw shape, unknown template, `Validate` of the resolved document, `play_auth` and `publish://` against the secret on the resolved document, repeated names.

- [ ] **Step 1: Write the failing tests.**

```go
func TestTemplatesParse(t *testing.T)          // a config with two templates and three streams: Parsed.Templates has both; Doc.Streams are raw (no inherited field filled)
func TestStreamValidatedResolved(t *testing.T)
//   a stream with no inputs and template t (inputs [udp://…]) parses; without the template → "streams[0] (a): inputs: 0 inputs, want 1 to 8";
//   template transcode.watermark {text} + stream transcode {renditions: []} → "streams[0] (a): line N: transcode.watermark: needs transcode.renditions"
func TestTemplateRefs(t *testing.T)            // unknown template → "streams[1] (b): line N: template: no template named \"x\""; removing a named template in a write: the same, one per stream
func TestTemplateErrors(t *testing.T)
//   every R-TP5 text, each naming "templates[i] (name)"; a prefix "live" with the default apps; prefix "media" with server.rtmp.app "media/live";
//   an open prefix template without max_streams, and with 1001; publish_auth and max_streams on a template without prefixes; the probe error names the probe's field
func TestListensUsed(t *testing.T)             // Options.Listens reporting rtmp://…?mode=listen: a prefix template holding it → R-TP5's text; Listens nil: accepted
func TestTemplatesLenient(t *testing.T)        // ParseLenient: a bad template and the two streams naming it are skipped and reported; the rest kept
func TestPublishNeedsSecret(t *testing.T)      // a stream resolved with publish:// and no token_secret → "inputs[0].url: publish:// needs sessions.token_secret"; a publish_auth template the same for "publish_auth"; an open prefix template (max_streams set) without a secret: accepted, its probe not held to the secret rule
func TestTemplatesRoundTrip(t *testing.T)      // SetStream of a raw stream with template, dvr: {} and layout: [video, audio] writes them; Parse reads them back Same
func TestUnmaskTemplates(t *testing.T)
//   the masked text of a template with input headers and srt_passphrase, written back: resolved to the stored values;
//   the template renamed: "templates[0] (u).outputs.srt_passphrase: holds the redaction mask …"; a stream entry's resolution is unchanged
func TestMaskTemplates(t *testing.T)           // config.Mask hides a template's secrets exactly as a stream's (no code change; the test pins it)
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/config/`. Expect compile errors.
- [ ] **Step 3: Implement.** `templatesNode` beside `streamsNode`; `resolve(seq, stored, ref func(i int, e *yaml.Node) string)` (`mask.go`'s `resolve`), with `resolveTemplates` appended to `resolvers`; `entryRef` stays the streams' ref; `templateRef` writes `templates[i] (name)`. Strict and lenient paths as R-TP5.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/config/` (and `FuzzMask` for 30 s). Expect a pass.
- [ ] **Step 5: Commit** `feat(config): the templates section, streams checked as resolved`

---

### Task 9: `pkg/rtsp` RECORD over UDP, and `rtspplay`'s forwarding

**Files:**
- Modify: `pkg/rtsp/server_udp.go` (`udpPair.drainRTP` hands a record session's RTP to it instead of discarding; `readRTCP` hands a record session's RTCP, sender reports included, to it, never counting them as protocol errors), `pkg/rtsp/server_record.go` (UDP SETUP), `internal/output/rtspplay/rtspplay.go` (`Options.Announce`, `Options.Record`, `authorize`, `Record`)
- Test: `pkg/rtsp/server_record_udp_test.go` (new), `internal/output/rtspplay/record_test.go` (new)

**Interfaces:**
- Consumes: Task 5's record session.
- Produces: `SETUP mode=record` with `RTP/AVP;unicast;client_port=a-b` answered with the server's pair as `server_port` on a plain listener with `UDPHost`; and

```go
// in rtspplay.Options:
Announce func(rtsp.AuthRequest) (grant any, ok bool) // asked for ANNOUNCE; nil: ANNOUNCE refused (403)
Record   rtsp.Recorder                               // nil: the server is no Recorder (ANNOUNCE 405)
```

`rtspplay.Server` implements `rtsp.Recorder` only through a wrapper type chosen in `New` when `Record` is set, so a server without it keeps HEAD's 405; the wrapper forwards `DescribeGranted`. `New` installs `s.authorize` when `Sessions` or `Record` is set (today only with `Sessions`): `(*sessions.Service)(nil).Authorize` is nil-safe, so DESCRIBE and SETUP behave as without a hook, and an ANNOUNCE with no `Announce` func is refused.

- [ ] **Step 1: Write the failing tests.**

```go
func TestRecordUDP(t *testing.T)                // RTP from the client's port a to the server's RTP port and RTCP (SR) from b to the RTCP port arrive by ReadPacket with the right Track; ProtocolErrors 0
func TestRecordUDPForeignSource(t *testing.T)   // the same packets from another port or address: dropped, UDPStrangers +N, never read
func TestRecordUDPTimeout(t *testing.T)         // no packet for SessionTimeout (fake clock): the session ends, ReadPacket returns ErrTeardown
func TestRecordUDPOnTLS(t *testing.T)           // a record SETUP over UDP on a ServeTLS connection: 461
func TestRecordUDPProtocolErrors(t *testing.T)  // two media with the same client ports: 461; client_port missing: 461
// internal/output/rtspplay
func TestAnnounceForwarded(t *testing.T)        // Options.Announce sees Method ANNOUNCE and its path, even outside the play app; its grant reaches Record's session
func TestAnnounceWithoutHook(t *testing.T)      // Record set, Announce nil: an ANNOUNCE to a non-app path is 403, never admitted
func TestNoRecordIs405(t *testing.T)            // Options without Record: ANNOUNCE 405 and Public as at HEAD
func TestPlayGateUnchanged(t *testing.T)        // DESCRIBE/SETUP of the play app still go through Sessions.Authorize and DescribeGranted
```

- [ ] **Step 2: Run** `go test -count=1 -run 'RecordUDP|Announce|NoRecord|PlayGateUnchanged' ./pkg/rtsp/ ./internal/output/rtspplay/`. Expect failures.
- [ ] **Step 3: Implement.** A map of record sessions' expected sources (`ip:port` of RTP and RTCP, filled at SETUP, removed at the end) consulted first by `drainRTP` and `readRTCP`.
- [ ] **Step 4: Run** `go test -race -count=1 ./pkg/rtsp/ ./internal/output/rtspplay/`. Expect a pass.
- [ ] **Step 5: Commit** `feat(rtsp): RECORD over UDP on the plain listener; rtspplay forwards publishes`

---

### Task 10: `internal/ingest`, the `publish://` reader

**Files:**
- Create: `internal/ingest/publish.go`
- Modify: `internal/ingest/ingest.go` (`schemePublish`, `parse`, `openInput`, `Listens`; `Env.Publish` exists since Task 3), `internal/ingest/input.go` (`checkOptions` for `publish://`), `internal/ingest/rtsp.go` and `rtpframes.go` (the packet→frame loop of `rtspPull` factored into one type both a pull and a record session feed), `internal/ingest/flv.go` (`flvFrames` takes `rtmp.Media` from a func, so both readers share it), `internal/vod/vod.go` (`Reserved` gains `publish`, in sorted order), `internal/ingest/vod.go` (`inputSchemes` gains `publish`, sorted, so `Schemes()` and `TestSchemesReserved` know it)
- Test: `internal/ingest/publish_test.go` (new), `internal/vod/vod_test.go` (one row)

**Interfaces:**
- Consumes: Task 3 (`publish.Registry`, `Slot`, `Publisher.Next`, `Unit`), Task 5 (`ServerSession.Announced`), Task 1 (`Env.Stream`, `Env.PublishRequired`).
- Produces:

```go
// Listens reports whether rawURL is an input that listens: rtmp(s) mode=listen, srt mode=listener, udp. For config (R-TP5).
func Listens(rawURL string) bool
// rtpSource turns the packets of one RTSP session, pull or record, into frames (the body of today's rtspPull:
// observe, handleRTP, handleRTCP, pushAUs, awaitSync), given the session's Description and a packet func.
type rtpSource struct{ /* … */ }
func newRTPSource(desc rtsp.Description, next func(ctx context.Context) (rtsp.Packet, error), now func() time.Time) *rtpSource
```

The reader takes its stream's name from `Env.Stream` (empty fails to open: `ingest: publish: no stream name`) and attaches with `Attach(name, Env.PublishRequired)`. It never reads a transport: it converts the units `Publisher.Next` gives, through a converter it builds per publisher it takes (`flvFrames` fed `rtmp.Media`, `tsReader` fed whole packets through an in-memory reader, `rtpSource` fed `rtsp.Packet`). A rebuild's reader builds a new converter; the RTMP pump replays the codec configuration first (R-TP14); a `Unit{Resync: true}` makes `Read` return `ErrDiscontinuity` once, and the converter is rebuilt, so TS resyncs on its next tables and RTP from the SDP. A nil `Env.Publish` fails to open: `ingest: publish: no registry`.

- [ ] **Step 1: Write the failing tests** with a private registry, fake publishers built over `rtmp` test conns, an `io.Pipe` of the fixture TS, and a scripted record session.

```go
func TestParsePublish(t *testing.T)            // "publish://" ok (matched exactly, before url.Parse lower-cases a scheme), Spec{Live, Passive}; ingest.Schemes() lists publish; "publish://x", "publish:///a", "publish://?a=1", "PUBLISH://" → errors naming the form; program/pids/headers refused with R-TP7's text
func TestPublishRTMP(t *testing.T)             // an RTMP publisher offered to the slot: frames match the FLV fixture's (with `fixtureTags`, `sourceFrames` and `mediaFrames`, as `rtmp_listen_test.go` does)
func TestPublishTS(t *testing.T)               // a TS publisher: frames match the TS fixture's
func TestPublishRTP(t *testing.T)              // a record session's packets: frames as TestRTSPPull's for the same RTP; a hand-over over a real record session (Task 5's server) drains its queue: after the ErrDiscontinuity, no packet sent before the hand-over
func TestDiscarderIsReal(t *testing.T)         // var _ publish.RecordSource = (*rtsp.ServerSession)(nil): the real record session satisfies Task 3's whole interface
func TestPublishStatsGaps(t *testing.T)        // a TS publisher's seq_gaps appears in the reader's Stats
func TestPublishSequence(t *testing.T)         // publisher 1 ends, publisher 2 (another protocol) follows: one ErrDiscontinuity between, Kinds as the second's
func TestPublishTakeover(t *testing.T)         // a silent publisher (> TakeoverIdle) is replaced; a sending one is not (the offer is refused ErrBusy)
func TestPublishReaderHandOver(t *testing.T)   // reader A closes while its Read waits for media; reader B attaches: the same RTMP publisher's next frames come out of B with their codec config (replayed), and for an SRT/TS publisher one ErrDiscontinuity then frames of the live stream; no read races (-race)
func TestPublishStartBudget(t *testing.T)      // no publisher within timeout_sec: Open fails with "ingest: publish: no publisher within …"
func TestRTSPPullUnchanged(t *testing.T)       // every rtsp_test row passes through rtpSource unchanged
func TestListens(t *testing.T)                 // the three listen forms true; pulls, copy://, publish:// false
func TestReservedPublish(t *testing.T)         // vod: a mount named "publish" is refused; Reserved stays sorted (slices.IsSorted)
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Publish|RTSPPull|Listens' ./internal/ingest/`. Expect compile errors.
- [ ] **Step 3: Implement.** `publishReader` holds the slot; `Read` takes units from the current publisher with a context its `Close` cancels, converts them, and on the publisher's end asks `slot.Next` within the input's budget; `Close` cancels and calls `slot.Close()`. The refactor of `rtspPull` is a move: no change of behaviour; `rtmpListen` keeps its own read path (it owns its conns).
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/ingest/ ./internal/vod/`. Expect a pass with every existing test unchanged.
- [ ] **Step 5: Commit** `feat(ingest): publish:// reads the stream's publisher from the shared listeners`

---

### Task 11: `internal/stream`, resolved specs and runtime streams

**Files:**
- Create: `internal/stream/runtime.go`
- Modify: `internal/stream/manager.go` (`Set.Templates`, `entry.raw`/`sp`/`runtime`/`template`/`since`, `load`, `plan`, `apply`, `publish`, `Get`, `List`, `AssetUsers`, `RefreshAsset`), `internal/stream/status.go` (`Template`, `Runtime`), `internal/stream/env.go` (`Env.OnRuntimeEnd`, `Env.Publish`), `internal/stream/generation.go` (`ingest.Env.Publish` from `Env.Publish`; `ingest.Env.PublishRequired`: true for a configured stream, the template's `publish_auth` for a runtime one), `internal/events/types.go` (`Created.Runtime`/`Template`, `Deleted`, `StreamDeleted`'s type), the README event rows (the v1 row at README.md:1110 included), `internal/api/openapi.json` (`Status`)
- Test: `internal/stream/runtime_test.go` (new), `internal/stream/manager_test.go` (template rows)

**Interfaces:**
- Consumes: Task 2; Task 3 (`*publish.Registry` type).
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
	EndLimit           = "limit"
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
Publish      *publish.Registry                   // copied into every generation's ingest.Env
// events: type Deleted struct{ Runtime bool `json:"runtime,omitempty"`; Reason string `json:"reason,omitempty" events:"plain"` }
//         Created gains Runtime bool `json:"runtime,omitempty"` and Template string `json:"template,omitempty" events:"plain"`
// Status gains Template string `json:"template,omitempty"`, Runtime bool `json:"runtime,omitempty"`.
```

- [ ] **Step 1: Write the failing tests** with the manager's test env.

```go
func TestManagerResolves(t *testing.T)         // a stream with a template runs the resolved spec (Resolved has the template's outputs); Get returns the raw one
func TestManagerTemplateEdit(t *testing.T)
//   a template edit of outputs only: each inheriting running stream "outputs"; of dvr: "live"; of transcode.renditions: "rebuild";
//   a stream that overrides the edited unit: "unchanged"; outcomes list each; stream.updated published per stream
func TestRuntimeStart(t *testing.T)            // StartRuntime: running, IsRuntime, Runtime() lists it with its template and since; stream.created {runtime:true, template}; List() does not show it
func TestRuntimeRefusals(t *testing.T)         // configured name: ErrNameTaken; second start: ErrNameTaken; unknown template: ErrNoTemplate; max_streams 1 reached: ErrRuntimeLimit; 1000 streams: ErrRuntimeLimit
func TestRuntimeCapOnApply(t *testing.T)       // 10 runtime streams, then a Replace with 995 configured streams: the edit succeeds; the 5 newest runtime streams end "limit"
func TestRuntimeReplacedByConfig(t *testing.T) // a Replace adding the same name: runtime stopped "replaced", configured created; events in order stream.deleted{runtime, replaced}, stream.created, then stream.stopped (runtime) and stream.started; OnRuntimeEnd called once, after edit is released; the new supervisor's ingest.Env.PublishRequired is true
func TestRuntimeTemplateRemoved(t *testing.T)  // a Replace removing the template's prefixes: stopped "template_removed"; editing its outputs: re-resolved "outputs"
func TestRuntimeStop(t *testing.T)             // StopRuntime "idle": gone, stream.deleted {runtime:true, reason:"idle"} published before its stream.stopped; of a configured name: false
func TestRuntimeShutdownNoDeleted(t *testing.T) // Run's context ends with runtime streams: stream.stopped for each, no stream.deleted
func TestRuntimeRaces(t *testing.T)            // 50 goroutines StartRuntime of one name: one nil, 49 ErrNameTaken; StartRuntime during Replace: serialised, no lost entry
func TestStatusTemplateFields(t *testing.T)    // status of an inheriting stream has template; of a runtime stream also runtime:true
func TestAssetUsersResolved(t *testing.T)      // an asset named only by a template is used by each inheriting stream and runtime stream
func TestConfigDeleteEventUnchanged(t *testing.T) // a configured stream's stream.deleted data is {}
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Manager|Runtime|Status|Asset|ConfigDelete' ./internal/stream/`. Expect compile errors.
- [ ] **Step 3: Implement.**
  - `entry` holds `raw` (nil for a runtime stream: its raw is `{Name, Template}`) and `sp` (resolved). `raw` is stored as `spec.Stream.Clone()` of the given document (never `cloneSpec`, whose `Outputs` fill would make `Get` differ from the stored text), and `Get`/`List` return a further `Clone()`; `sp` is `cloneSpec(spec.Resolve(raw, t))`. `load` and `plan` resolve every fresh stream with `set.Templates` (`spec.Resolve`, replacing Task 1's `cloneSpec` fill) and diff resolved documents.
  - **`plan`'s runtime steps.** For each runtime entry of `cur`: a fresh configured stream of its name → `actDrop` with end reason `replaced`; its template absent from `set.Templates`, or with no prefixes, or without `publish://` → `actDrop` with `template_removed`; otherwise re-resolve against the new template and classify like a configured stream (`actKeep` or `actSubmit` with `outputs`/`live`/`rebuild`). After all steps, if configured plus kept runtime entries exceed `spec.MaxStreams`, drop runtime entries newest `since` first with `limit` until it fits. Runtime steps are judged like touched streams but never fail the edit: a runtime stream whose judge fails is dropped `template_removed`.
  - **Events and hooks.** `stream.deleted{runtime, reason}` and `stream.created{runtime, template}` are published under `edit`, in step order, before any cancel or start, exactly where `apply` publishes its other events (`Publish` never waits). Only `Env.OnRuntimeEnd` is deferred: `apply` and `StopRuntime` append `(name, template, reason)` to a pending list under `edit`, and the caller runs them after `edit.Unlock()`, in order.
  - A runtime stream replaced by a configured one of its name is **one step** (the steps are by name): it emits `stream.deleted{runtime, replaced}` then `stream.created`, cancels the runtime supervisor and starts the configured one.
  - `cloneSpec` keeps its nil-`Outputs` fill (the supervisor's `NewSupervisor` and `Submit` take raw literals in tests); `Resolve` replaces only the manager's use.
  - Manager tests open inputs through `Env.Open`, so `publish://` needs no ingest parse here. In production, `Check` refuses `publish://` until Task 10 merges (wave 3b): wave 3a is never shipped alone.
  - The README's v1 event row ("`stream.runtime_created`, `stream.runtime_expired` … Dropped; may come with templates and auto-publish") becomes: renamed to `stream.created`/`stream.deleted` with `runtime` (and `reason: idle` for the expiry); `template.*` still dropped.
  - `StartRuntime` takes `edit`, refuses as listed, judges the resolved spec against held claims and running streams, starts the supervisor, and stores the entry with `since = now`.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/stream/ ./internal/events/ ./internal/api/`. Expect a pass.
- [ ] **Step 5: Commit** `feat(stream): run resolved specs, and runtime streams beside the config's`

---

### Task 12: `internal/autopublish`

**Files:**
- Create: `internal/autopublish/doc.go`, `autopublish.go` (Service, Resolve, Publish), `rtmp.go` (the `rtmpsrv.PublishResolver`), `srt.go` (the `srtout.PublishHandler`), `rtsp.go` (the `Announce` func and the `rtsp.Recorder` for `rtspplay`), `reap.go`, `collect.go`
- Test: `internal/autopublish/*_test.go`

**Interfaces:**
- Consumes: Tasks 3, 4, 5, 6, 7, 9, 11.
- Produces:

```go
// Streams is what the service needs of the manager (stream.Manager implements it). The server passes
// a late-binding adapter that reads s.Manager() at each call, since the listeners are built first.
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
	OnStart  func(name string)                     // after StartRuntime succeeded (the server's DVR configure); nil: none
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
	ErrFailed  = errors.New("autopublish: the runtime stream could not start")
	ErrRefused = errors.New("autopublish: refused") // a token reason; errors.Is finds sessions' error too
)
const (
	IdleTimeout   = 30 * time.Second
	ReapInterval  = 5 * time.Second
	maxSRTPending = 16
)
func New(opt Options) *Service
func (s *Service) Resolve(r Request) (Ticket, error)          // R-TP8, R-TP9, then R-TP10's create
func (s *Service) Publish(t Ticket, p publish.Publisher) error // Registry.Offer, then OpenPublish (kick = p.Close), CloseWith on p.Done
func (s *Service) RTMP() rtmpsrv.PublishResolver
func (s *Service) SRT() srtout.PublishHandler
func (s *Service) Announce(req rtsp.AuthRequest) (grant any, ok bool) // for rtspplay.Options.Announce
func (s *Service) Recorder() rtsp.Recorder                            // for rtspplay.Options.Record
func (s *Service) Configure(templates map[string]spec.Template)       // after every apply: revokes ("auth") the unauthorized publish sessions of runtime streams whose template now has publish_auth (R-TP9)
func (s *Service) Reap(now time.Time)                                 // one pass of the reaper
func (s *Service) Run(ctx context.Context)                            // Reap every ReapInterval until ctx ends
func (s *Service) Collect(w *metrics.Writer)
```

- [ ] **Step 1: Write the failing tests** with a fake `Streams`, a real `sessions.Service` (fake clock) and a private registry.

```go
func TestResolveOrder(t *testing.T)
//   apps live; templates cams (prefix "cams", open) and hd (prefix "x/hd", publish_auth); configured "cams-cam9" with publish:// and template cams,
//   "cam8" without publish://, "cam7" with publish:// (no template), "cam6" disabled with publish://:
//   live/cam7 + token → cam7; live/cam7 without token → missing; live/cam8 → ErrTaken; live/cam6 → ErrTaken; live/cams-cam9 + token → cams-cam9;
//   cams/cam9 without token → missing (a configured stream needs one on every route), with a token → cams-cam9;
//   x/hd/cam9 → StartRuntime("x-hd-cam9", hd) only with a token; cams/new1 → StartRuntime("cams-new1", cams) with no token;
//   other/new3, cams/a/b, cams/Bad, live/new4, cams/<62 chars> → ErrUnknown; with server.rtmp.app "media/live": media/live/cam7 → cam7, media/cam7 → ErrUnknown
func TestResolveRefusals(t *testing.T)
//   each token reason on hd, and unknown/taken/busy/limit/failed, counted once under its protocol; StartRuntime not called for any of them;
//   a publish token for "cams-cam1" used on x/hd/cam1: invalid
func TestRefusedCreatesNothing(t *testing.T)   // 10 000 distinct names under x/hd without a token: StartRuntime never called; a capturing logger saw no line
func TestOfferCarriesAuth(t *testing.T)        // an open runtime publish offers Authorized false, no token ID; a token publish Authorized true with the token's ID
func TestCreateRace(t *testing.T)              // two Resolves of one new name: one StartRuntime succeeds, the other gets the stream and then ErrBusy at Publish, with no session.started for it
func TestPublishSessionLifecycle(t *testing.T) // Publish offers then opens a publish session; the publisher's Done ends it with the output's reason; a Kick closes the publisher; a refused Offer opens no session
func TestReapIdle(t *testing.T)                // LastMedia 29 s old: kept; 31 s: Retire then StopRuntime(name, "idle"); a publisher parked meanwhile: not retired; configured streams never reaped
func TestRTMPResolver(t *testing.T)            // Resolve via the rtmpsrv adapter: the query reaches the token check; the sink's Busy is the registry's; the sink's Offer calls Publish with an RTMP publisher
func TestSRTHandler(t *testing.T)
//   AnswerPublish returns at once (a Resolve that blocks on StartRuntime does not hold it); an encrypted request: REJ_RESOURCE, "encrypted";
//   a refused token: REJX_UNAUTHORIZED; unknown: REJ_RESOURCE; a 17th concurrent request: REJ_RESOURCE, "limit"
func TestRTSPAnnounce(t *testing.T)            // ANNOUNCE ok → a Ticket grant; unknown → a 404 RecordRefusal; bad token → (nil, false); Record offers an RTP publisher and returns when it ends
func TestRequestHidden(t *testing.T)           // %v, %+v, %#v, slog and json of Request and Ticket show protocol and name only; the path is in none
func TestPublishAuthTurnedOn(t *testing.T)
//   an open template with two tokenless publishers and one with a token; Configure with publish_auth on: the two end "auth" (one session.ended each, reason auth, not their protocol's) and their publishers close, the third stays;
//   a new tokenless push is refused "missing"; a tokenless push resolved under the open template whose Publish runs after Configure: revoked "auth" at once
func TestCollect(t *testing.T)                 // R-TP18's runtime series, by template; ended_total by reason; no_reader counted through Registry.OnExpire
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/autopublish/`. Expect compile errors.
- [ ] **Step 3: Implement.**
  - **`Resolve`:** the path is an app route when it is the protocol's whole app (`Apps(protocol)`, which may hold `/`) followed by exactly one segment: a configured enabled stream with `publish://`, `Required: true`. Otherwise find the template whose prefix is a segment-prefix of the path with exactly one segment left (`unknown` otherwise), `name = spec.JoinName(prefix, seg)`, `ValidName` (`unknown`), existing stream checks (`taken`); `Required` is true for a configured stream and `t.PublishAuth` for a runtime one (existing or to create). Then `Sessions.AuthorizePublish` (token reasons are counted there), then `Registry.Busy` (`busy`), then `StartRuntime` for a new name (`ErrRuntimeLimit` → `limit`; `ErrNameTaken` from a lost race → classify the existing stream once more; any other error → `failed`). Refusals other than token ones go through `Sessions.CountRefusedPublish`; nothing is logged. A created runtime stream is logged once at info: `autopublish: runtime stream created` with `stream` and `template` only.
  - **`Publish`:** `Registry.Offer(name, p, publish.OfferInfo{Authorized: t.Grant.Authorized, TokenID: t.Grant.TokenID})`; on `ErrBusy`/`ErrClosed` count `busy` and return the error (the adapter closes `p`); else `OpenPublish(t.Grant, func() { p.Close() })` and a goroutine waiting on `p.Done()` that ends the session with its protocol's end reason. Then, closing the race with `Configure` (r4 Minor 1), it re-reads `Streams.Templates()`: a runtime stream whose template now has `PublishAuth`, with a grant not `Authorized`, is revoked at once (`Sessions.Revoke(id, "auth")`). The adapters wrap the transport first: `publish.NewRTMP(conn)`, `publish.NewTS(conn, remote)`, `publish.NewRTP(sess)`.
  - **RTMP adapter:** `Resolve(path, query, remote, secure)` builds the `Request`, calls `Resolve`, and returns a sink whose `Busy` is `Registry.Busy(name)` and whose `Offer(conn)` calls `Publish(t, publish.NewRTMP(conn))` and, on error, closes that publisher and returns false.
  - **SRT adapter:** `AnswerPublish` takes a semaphore slot or rejects (`limit`) and returns; the goroutine refuses an encrypted request, calls `Resolve`, rejects with R-TP9's reason, or `req.Accept()` and `Publish(t, publish.NewTS(conn, remote))`, closing it on error.
  - **RTSP adapter:** `Announce` returns the `Ticket` as the grant, a `refusal{404}` for `unknown`/`taken`, `(nil, false)` for the rest; `Record(ctx, sess)` reads the `Ticket` from `sess.Grant()`, calls `Publish(t, publish.NewRTP(sess))`, and waits for its `Done` or `ctx`.
  - **`Configure`:** for each live publish session (kept by stream in the service), when the stream is a runtime stream whose template in `templates` has `PublishAuth` and the session is not `Authorized`, `Sessions.Revoke(id, "auth")`.
  - **`Reap`:** for each runtime stream, `Registry.Retire(name, IdleTimeout)` (or its creation older than `IdleTimeout` when it never had a slot) → `StopRuntime(name, stream.EndIdle)`.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/autopublish/`. Expect a pass, coverage ≥ 85 %.
- [ ] **Step 5: Commit** `feat(autopublish): route every push to its stream, create runtime streams, reap idle ones`

---

### Task 13: `internal/api`

**Files:**
- Modify: `internal/api/api.go` (`Backend`: `Resolved`, `Runtime`, `MayMintName`; the `/resolved` route), `internal/api/errors.go` (`codeRuntimeStream`, `ErrRuntimeStream`), `internal/api/streams.go` (list, delete, resolved), `internal/api/sessions.go` (mint `action`, the editor-only publish rule, the `direction` filter), `internal/api/assets.go` (`AssetInUseError.Templates`), `internal/api/dvr.go` (its doc: "`ErrNotFound` for a stream not in the config" becomes "for no configured or runtime stream of that name"), `internal/api/openapi.json`, `internal/api/openapi_test.go`
- Test: `internal/api/streams_test.go`, `sessions_test.go` (new rows)

**Interfaces:**
- Consumes: Task 7, Task 11.
- Produces:

```go
// Backend gains:
Resolved(name string) (spec.Stream, bool)
Runtime() []stream.RuntimeInfo
MayMintName(action token.Action, name string) bool // R-TP16's name rules
// errors.go:
var ErrRuntimeStream = errors.New("api: runtime stream") // DeleteStream of a runtime name; answered 409 runtime_stream
```

- [ ] **Step 1: Write the failing tests** with the fake backend.

```go
func TestListRuntime(t *testing.T)             // {"streams":[raw…], "runtime":[{"name","template","since"}]}; runtime names not in "streams"
func TestGetRuntimeIs404(t *testing.T)
func TestResolvedRoute(t *testing.T)           // configured and runtime: the resolved document, redacted (an inherited passphrase masked); unknown: 404; no ETag header; viewer may read
func TestDeleteRuntime(t *testing.T)           // backend returns ErrRuntimeStream: 409 runtime_stream with R-TP16's text; a configured name: as before
func TestMintPublish(t *testing.T)
//   editor, action "publish" → Mint(token.Publish, …) when MayMintName(Publish, name); else 404; absent action → Play; "other" → 400
func TestMintPublishRole(t *testing.T)         // a token-role user: action "play" as before; action "publish" → 403 whatever the name and allowlist
func TestSessionsDirectionFilter(t *testing.T) // ?direction=publish|play; another value → 400
func TestAssetInUseTemplates(t *testing.T)     // the 409 body lists templates
func TestOpenAPIMatchesRoutes(t *testing.T)    // unchanged test, passes with the new route and schemas
```

- [ ] **Step 2: Run** `go test -count=1 ./internal/api/`. Expect compile errors.
- [ ] **Step 3: Implement.** `mintToken`'s `Backend.Get(name)` existence check becomes `Backend.MayMintName(action, name)`.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/api/`. Expect a pass.
- [ ] **Step 5: Commit** `feat(api): runtime streams, resolved documents, publish tokens`

---

### Task 14: The server's wiring

**Files:**
- Modify: `internal/server/server.go` (build `publish.NewRegistry` and `autopublish.New` **before** `s.listen`, with a late-binding `Streams` adapter over `s.Manager()`; `RegisterResolver` on both RTMP listeners after their play handlers; `srtout.Options.Publish`; `rtspplay.Options.Announce` and `.Record`; `stream.Env.Publish`; `Env.OnRuntimeEnd` → `sessions.Forget`, autopublish's counters and `configureDVR`; `config.Options.Listens = ingest.Listens`; `Run` starts `autopublish.Run` and, at the stop, ends it and closes the registry before the manager stops; `Options.ReapHook func(reap func(time.Time))`, tests only: `New` calls it once with `autopublish.Reap`), `internal/server/apply.go` (`stream.Set.Templates`; `autopublish.Configure(Manager().Templates())` after every apply; `PutStream`: `Same` for "unchanged", unmask against `Manager().Resolved(name)`; `DeleteStream`: `IsRuntime` → `api.ErrRuntimeStream` before `config.DeleteStream`; `matchStream` for a runtime name passes only an empty `If-Match` (R-TP16); `Forget` for deleted names; `Resolved`, `Runtime`, `MayMintName`), `internal/server/dvr.go` (M6.2's: `timeshiftInfo`, `dvrAllowed` and `DVR` through `Manager().Resolved`; `dvrStreams` over `Manager().Effective()`; `configureDVR` under `dvrMu`, called after `LoadSet` in `New` (today `New` calls `Configure` from `parsed.Doc.Streams` before `s.listen` and `LoadSet`: that call and its comment move), after every apply, from autopublish's runtime-start hook (`autopublish.Options.OnStart`, called after `StartRuntime` succeeds) and from `OnRuntimeEnd`), `internal/server/sessions.go` (`collectSessions` over `Manager().Effective()`; the mint action), `internal/server/collect.go` (autopublish's series), `internal/server/assets.go` (templates in use: `DeleteAsset` adds `Templates` from `Manager().Templates()`; `stoppedNaming` reads `Manager().Resolved`, so a stream left stopped whose template names the asset is retried), `cmd/openstreamer/openstreamer.example.yaml` (a commented template and `publish://`)
- Test: `internal/server/autopublish_test.go` (new), `internal/server/apply_test.go` (template rows), `internal/server/dvr_test.go` (rows)

**Interfaces:**
- Consumes: every task above. Produces `Options.ReapHook func(reap func(time.Time))` (tests).

- [ ] **Step 1: Write the failing tests** with the in-process server of `server_test.go` and the M4a fixture.

```go
func TestServerTemplateApply(t *testing.T)       // PUT /config adding a template; a stream naming it runs its outputs; GET /streams/{name} raw; /resolved full
func TestServerListenTemplateRefused(t *testing.T) // PUT /config with a prefix template holding rtmp://…?mode=listen: 422 with R-TP5's text (Listens is wired)
func TestServerPutOffValues(t *testing.T)        // PUT dvr: {} over an inheriting stream without dvr: applied ("live"), ETag changes, the file holds "dvr: {}"; the same for layout: [video, audio]
func TestServerPutResolvedBack(t *testing.T)     // GET /resolved of a stream whose template has an srt_passphrase, PUT back as the stream's own: 200, the passphrase stored, no mask
func TestServerRTMPAutopublish(t *testing.T)     // a pkg/rtmp client publishes cams/cam1 (open template): runtime cams-cam1 plays HLS within 10 s; runtime list shows it
func TestServerRTMPSAutopublish(t *testing.T)    // the same over RTMPS with the test certificate, on a publish_auth template with a token
func TestServerSRTAutopublish(t *testing.T)      // a gosrt caller with m=publish: cams-cam2 plays over HTTP-TS
func TestServerRTSPAutopublish(t *testing.T)     // pkg/rtsp-scripted ANNOUNCE/RECORD over TCP: cams-cam3 plays
func TestServerPutOverRuntime(t *testing.T)      // PUT /streams/cams-cam1 while runtime: created, runtime ended "replaced"
func TestServerDeleteRuntime(t *testing.T)       // DELETE /streams/cams-cam1 while runtime: 409 runtime_stream; the config file unchanged
func TestServerSessionsMetricRuntime(t *testing.T) // openstreamer_stream_sessions has the runtime stream's series while it lives, none after it ends (ReapHook)
func TestServerDVRTemplateProtected(t *testing.T)
//   a template with play_auth and dvr.retention_hours 1; a stream {name, template}: /dvr/<s>/index.m3u8 403 without a token, 200 with one;
//   GET /api/v1/streams/<s>/dvr enabled true; a runtime stream of a recording template: the route 200 while it lives, 404 after
func TestServerDVRFollowsConfig(t *testing.T)   // an archive recorded under a protected template; the stream rewritten with outputs without play_auth: /dvr/ 200 without a token (the user's answer 11); written back with play_auth: 403 again
func TestServerDVRConfiguredAtStart(t *testing.T) // an inheriting recording stream in the file at start: Library.Configure got its limits (the recording begins)
func TestServerDVRRuntimeLanguage(t *testing.T) // a runtime stream of a recording template with audio_language vi: its /dvr/ playlist names the language without any apply after its start
func TestServerPutOverRuntimeIfMatch(t *testing.T) // PUT of a runtime name with If-Match "*": 412; with none: 201
func TestServerEveryMediaRouteGated(t *testing.T) // M6.4's test, unchanged
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Template|Autopublish|Runtime|DVR|PutOver|PutOff|PutResolved|ListenTemplate' ./internal/server/`. Expect failures.
- [ ] **Step 3: Implement.** Stop order: `autopublish.Run` ends and the registry closes (no publisher is parked into a stopping stream), then M6.3/M6.4/M6.2's order.
- [ ] **Step 4: Run** `make test`. Expect a pass; `go test -count=1 ./cmd/openstreamer/` passes with the edited example.
- [ ] **Step 5: Commit** `feat(server): templates, auto-publish on RTMP, RTMPS, SRT and RTSP`

---

### Task 15: The e2e scenarios, peers and CI

**Files:**
- Create: `internal/e2e/autopublish_test.go`, `internal/e2e/autopublish_peers_test.go` (named by feature, not milestone: user, 2026-12-06; see the M6t row in docs/REBUILD_PLAN.md)
- Modify: `scripts/test-ci-peers.sh` (the new scenarios' names, if it lists them), `.github/workflows/*` only if a job lists test names

- [ ] **Step 1: Write the scenarios** on the whole server, the looped fixture, and `internal/testpeer`.

```go
func TestAutopublishInheritance(t *testing.T)
//   a template (HLS, DASH, a 2-rung ladder, a watermark, DVR 1 h, play_auth); streams: one inheriting all, one with dvr: {}, one with outputs: {httpts: true},
//   one with transcode: {renditions: [], watermark: {}}, one with transcode: {audio: {copy: true}} (keeps the ladder); each serves exactly what X13 says (the outputs-writer is open, the rest protected);
//   a template edit of outputs reaches the inheriting stream as "outputs" with its HLS viewer kept; the config file still holds the raw entries
func TestAutopublishLifecycle(t *testing.T)
//   ffmpeg publishes cams/cam1 over RTMP to an open template: runtime cams-cam1, plays HLS; ffmpeg killed: the stream ends 30±5 s later (stream.deleted reason idle);
//   ffmpeg again within 10 s of the first's end: the same stream continues (one stream.created in all); max_streams 1: a second name refused "limit"
func TestAutopublishSurvivesRebuild(t *testing.T)
//   on the transcoding template, ffmpeg publishing cams/cam1 over RTMP and cams/cam2 over SRT; a rendition edit: one stream.updated{rebuild} each,
//   both ffmpeg still connected, no new session.started, HLS media of the new generation within 5 s of its start (RTMP: no frame missing; SRT: one discontinuity); the measured gap from the old reader's close
//   to the new reader's attach is logged by the test and stays under ReparkTimeout
func TestAutopublishReplacedDropsTokenless(t *testing.T) // an open runtime publisher; PUT a configured stream of that name with publish://: the tokenless publisher is closed when the new reader attaches
func TestAutopublishProtocols(t *testing.T)            // one row per protocol: RTMP, RTMPS, SRT (both ID forms), RTSP TCP, RTSP UDP, RTSPS TCP; each runtime stream plays on HLS and RTSP
func TestAutopublishPublishAuth(t *testing.T)          // a publish_auth template: no token refused, a good token admitted, a token of another template's name refused
func TestAutopublishConfiguredPublish(t *testing.T)    // a configured stream with publish:// then a pull backup: ffmpeg publishes live/cam5?token=T over each protocol in turn; with no publisher, the backup is active (R-TP20)
func TestAutopublishPublishAuthOn(t *testing.T)        // ffmpeg publishing tokenless to an open template; PUT /config turning publish_auth on: ffmpeg's connection ends within 2 s, session.ended reason auth
func TestAutopublishKick(t *testing.T)                 // the publish session listed with direction publish; DELETE it: ffmpeg's connection ends within 2 s, a reconnect over another protocol is refused for 60 s
func TestAutopublishExpiry(t *testing.T)               // a publish token expiring 5 s in: the publisher ends within 2 s of exp, reason token_expired
func TestAutopublishNoLeak(t *testing.T)
//   debug log, /metrics, the event file target, the session list, the status and /resolved, while publishing with a token and while refused (bad token, a path that
//   is an RTMP key under a prefix): no token text, no refused path, no host path appears
func TestAutopublishChurn(t *testing.T)                // 200 runtime names created, each played once over HLS, and reaped (ReapHook): sessions' per-name state and the publish registry return to empty; goroutine count returns to baseline (±5)
func TestAutopublishEvents(t *testing.T)               // stream.created{runtime,template}, session.started{direction:publish}, session.ended, stream.deleted{runtime,reason}: each reaches an HTTP target (TestM63/EveryKindPublished extended)
```

- [ ] **Step 2: Peers.** `autopublish_peers_test.go`: Task 0's command forms for ffmpeg (host and 6.1.1) and GStreamer 1.24 sinks, each publish played back by ffprobe within 30 s; the rows Task 0 dropped are absent and named in the hand-over.
- [ ] **Step 3: Run** `go test -count=1 -run M65 ./internal/e2e/` on the host, then `make test-ci-peers ARGS='-run M65'`. Expect a pass in both.
- [ ] **Step 4: Commit** `test(e2e): templates and auto-publish end to end (M6.5)`

---

### Task 16: Docs

**Files:**
- Modify: `README.md` (the stream reference, unchanged in shape, with the X13 table of units and off values on the current schema, `thumbnail: {}` now off as the one meaning change (D1) and D2's omitted absent units, and the warning that writing `outputs` replaces a template's protection; the `templates` section key by key; `publish://`; auto-publish per protocol with names from the whole path, play URLs, `publish_auth` and the token forms of R-TP9, an OBS example, and what an open template costs; runtime streams and their 30 s; what a rebuild does to a publisher (kept; RTMP resumes late by the pause, SRT and RTSP after one discontinuity); that turning `publish_auth` on ends tokenless publishers; a token `id` per camera, so a camera that reconnects during a rebuild replaces its parked self; that a `/dvr/` archive follows the current `play_auth`, old recordings included; that an open template needs `max_streams`; the API changes; the metrics; the event fields; the v1 runtime-event row, if Task 11 did not rewrite it), `docs/REBUILD_PLAN.md` (an "M6.5" section in the milestones' style: rulings one line each, "Out of M6.5", the Peers table as measured; the M6 row marked done; Backlog rows of "Out of M6.5"; M6.3's `publish:` hand-over closed), `docs/superpowers/plans/2026-11-29-m6-cross-rulings.md` (X13, by the controller), `SECURITY.md` (publish auth per template and its default off, the required cap of an open template, what an open template and a runtime stream can cost, DVR on a prefix template, that turning `play_auth` off opens old recordings, publish tokens minted by editors only, configured streams always needing a token), `cmd/openstreamer/openstreamer.example.yaml`, `internal/config/doc.go` (the templates section; controller ruling, 2026-12-06), `CLAUDE.md` of the rebuild tree if it lists packages (`internal/publish`, `internal/autopublish`) and the "when adding a Stream field" checklist (add: "and as a unit in `spec.Resolve` and X13")
- [ ] **Step 1: Write them.** Then `go test -count=1 ./cmd/openstreamer/ ./internal/events/` (the example and `TestREADMEListsEvents` pass).
- [ ] **Step 2: Check** every key, route and metric this plan adds is in the README: `grep -n 'templates:\|prefixes\|publish_auth\|max_streams\|publish://\|/resolved\|runtime_streams\|publish_refused_total\|publish_sessions\|direction' README.md` shows each.
- [ ] **Step 3: Commit** `docs: templates and auto-publish (M6.5)`

---

## Frozen behaviour: intended exceptions

Listed in Global Constraints (1 to 8). Anything else that changes for a config without templates, `template` keys and `publish://` inputs is a defect.

## Hand-over: M6b, M6c, M7

- **Console (M6b).** Templates are edited in the config editor (no route); a stream page shows the raw record (`GET /streams/{name}`, ETag) and the effective one (`/resolved`) side by side, with `template` and `runtime` from `/status`; the stream list has the `runtime` array; a runtime stream offers "make permanent" (`PUT /streams/{name}` with its resolved document, whose masks resolve against the resolved stored document, or with `{name, template}`) and "kick publisher" (`/sessions?direction=publish&stream=`); the token dialog mints `action: publish` for editors. The X13 table is the editor's help text for each unit's off value.
- **Docs (M6c).** The X13 table and R-TP8's routes and name rule are reference pages; the upgrade guide names R-TP3's one meaning change (`thumbnail: {}` off) and D2's omitted absent units.
- **M7 soak.** A runtime stream churn row (publishers that come and go every few minutes) and a template rebuild row (publishers kept) belong in the soak plan.
- **Future stream fields.** Every new stream field is a unit of X13, or says why not, and gets a `Resolve` row (`TestResolveCoversEveryField` fails otherwise).

## Open questions for the controller

Decided by the user on 2026-12-06: the stream schema stays as it is, and `thumbnail: {}` is off (D1); by the controller: GET may omit absent units (D2), `renditions: []` is the video off value (D3), a copy audio that sets other fields stays accepted (D4) (R-TP3, X13). Decided by the user on 2026-12-01 and planned as ruled: no sticky protection (R-TP2), per-template `publish_auth` defaulting to off with warnings (R-TP9), names from the whole path (R-TP8), DVR on runtime streams with `/dvr/` only while the stream lives (R-TP17), publish tokens minted by editors only (R-TP16), an archive following the current config (R-TP17). The controller's ruling: an open template needs `max_streams` (R-TP5). Defaults kept for: `outputs` as one unit (R-TP2), no migration of configs that write `thumbnail: {}` (R-TP3), SRT publish on the shared listener, unencrypted (R-TP12), no templates route (R-TP5).

Still open, each with the default this plan is written on:

12. **A configured stream needs a token on every route** (R-TP9, r2 Minor 2), its template's open prefix route included. *Default: so*, since a configured stream's name is public. The alternative lets an open template's prefix route publish its configured streams without a token, so anyone may replace their source after 2 s of silence.
13. **`ReparkTimeout` is 15 s** (R-TP14). A rebuild that takes longer (a slow transcoder start under load) disconnects its publishers. *Default: 15 s*, to be confirmed by Task 0's P7 and Task 15's measured gap.
