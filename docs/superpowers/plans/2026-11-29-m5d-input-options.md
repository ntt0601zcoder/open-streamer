# M5d: Input Options Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An input gains four optional fields beside `url`: `program` (one program of a multi-program TS), `pids` (an allowlist of that program's elementary streams), `headers` (HTTP request headers, write-only) and `timeout_sec` (the input's own start budget); with none set nothing changes.

**Architecture:**
- **Selection is in the demuxer, not before it.** `pkg/mpegts.Demux` takes the program number and the PID allowlist: it follows the chosen program's PMT and assembles PES only for the kept streams. Every TS reader (UDP, SRT, HTTP-TS, HLS with TS segments, file) reaches it through `internal/ts` and `tsreader.go`, so one change covers all five.
- **An input is `ingest.Input`,** the URL and its options, from the spec to the reader. `pipeline` carries it (`Options.Sources`, `SetSources`) and matches inputs by the whole value, so an option edit is M5b1's in-place input replacement.
- **Headers are added by a `RoundTripper`** on the reader's own client, per hop, to the input URL's host and port only, and travel in an opaque type that nothing can print. They are masked and resolved by M5c2a's model: `spec.Redacted`/`Unmask` and `config.Mask`/`Unmask`.
- **`timeout_sec` is the pipeline's start limit for that input,** and a floor under each reader's own connect and request budgets: it lengthens them and never shortens them.

**Tech Stack:** Go 1.26, stdlib `net/http`, `net/textproto`; go.yaml.in/yaml/v3 as today. Peers: ffmpeg 8 on the host; ffmpeg 6.1 in `osv2-ci-peers:m4a`.

**Spec:**
- `docs/REBUILD_PLAN.md`: the M5d row (line 856); §3.1 Frame, §3.2 Clock, §3.7 Libraries; the M5c2a section (1440–1580: R-T2, R-T3, R-T4, R-T8, R-T12).
- `docs/superpowers/plans/2026-11-27-m5c2-secrets-srtp.md`: R-T3 (write-only), R-T4 (how a mask is resolved), R-T8 (the config editor).
- `docs/superpowers/plans/2026-11-26-m5b1-live-edits-assets.md`: R-E3 (`SetInputs`).
- v1, for behaviour only, never for code: `internal/domain/input.go` (`Headers`, `Program`, `Pids`, `Net.TimeoutSec`), `internal/ingestor/pull/mpts_filter.go`, and the header loops of `pull/hls.go` and `pull/httpts.go`, in `/home/ntt/Desktop/workplace/open-streamer`.
- The controller's ten binding decisions for M5d, recorded below as rulings.

## Rulings (R-D)

Each ruling ends with what it costs if it is wrong.

- **R-D1 (scope and exit criterion).** M5d is done when:
  1. a two-program TS over UDP, from ffmpeg 6.1 and 8, with `program` set yields that program only; the committed two-program fixture sent over UDP yields every frame of the chosen program once (the frame count and each frame's payload equal the program's own), and the same selection holds on SRT, HTTP-TS, HLS with TS segments and file;
  2. `pids` keeps only the listed elementary streams of the selected program: with the video PID alone the stream has no audio frame, and the dropped streams are never assembled;
  3. an HLS pull and an HTTP-TS pull whose origin requires an `Authorization` header on every request play; the header's value appears in no API response to any role, in no config response, log line (debug included), metric, status or error; the mask written back keeps it; the mask written back with another URL is refused; the header is never sent to another host;
  4. `timeout_sec: 1` on an origin that accepts and never answers fails that input within 2 s, where the default takes 10 s;
  5. a change of any of the four fields on a running stream is applied `live`: players of the stream's outputs keep their sessions and the hub changes epoch at most once;
  6. with none of the four set, every test that exists at HEAD 169270f passes unchanged.
  - *If wrong:* a criterion is added; nothing built here is undone.
- **R-D2 (the fields).** `inputs: [{url, program, pids, headers, timeout_sec}]`, all but `url` optional and `omitempty`. There is no `params`: a query secret goes in the URL, which M5c2a masks.
- **R-D3 (`program`: where it applies).** 1–65535; absent or 0 is "the first program of the PAT", as at HEAD. It applies to the MPEG-TS inputs: `udp`, `srt`, `http`, `https` and `file` (a bare path too). On `rtmp`, `rtmps`, `rtsp`, `rtsps` and `copy` (their `+insecure` forms too) it is refused, by `ingest.ParseInput` through `stream.Check`, as an unparseable URL is. `pids` follows the same rule.
  - *Why refuse:* a field that is silently ignored reads as working.
  - *The one case known only at open:* an `http(s)` input that turns out to be HLS with fMP4 segments. Its open, or the run that meets the first `EXT-X-MAP`, fails with `program and pids need MPEG-TS segments`.
  - *An HLS audio rendition* (a second playlist) is not filtered: `program` and `pids` apply to the variant's playlist. Backlog.
  - *If wrong:* the refusal is one condition in `ParseInput`.
- **R-D4 (`program`: where it is selected).** In `pkg/mpegts.Demux`, not in a packet filter before it, and nothing rewrites a PAT.
  - *Why:* v1 filtered packets and rewrote the PAT because it forwarded TS bytes. v2 demuxes once to frames and every output writes its own single-program PAT, so there is no PAT of the source left to rewrite. The demuxer already holds the PAT's sections, the PMT PID and the continuity state; a filter in front would parse the same PSI a second time and would have to rebuild sections that span packets (v1's filter could not).
  - *If wrong:* a packet filter is an `io.Reader` wrapper in `tsreader.go`; the option stays.
- **R-D5 (`program`: absent, or gone).** The input fails. As soon as every section of the current PAT version has been seen and none lists the program, the demuxer flushes what is pending and returns `*mpegts.ProgramError`: `mpegts: demux: program 202 is not in the PAT (it lists 101, 303)`. That holds at open and later, when a new PAT version drops the program. The pipeline then does what it does with any failed input: `last_error` carries the text, the backoff runs, failover moves on.
  - *Why not wait:* waiting ends 4 s later in the stall rule with a worse message, and holds the stream on a feed that no longer carries the channel while a backup input is idle.
  - *A PAT that lists the program whose PMT never comes* is the start limit's case, as at HEAD.
  - *If wrong:* "keep waiting" is the same state without the error return.
- **R-D6 (PAT and PMT changes).** A new PAT version that lists the program on the same PMT PID changes nothing; on another PMT PID it is the switch `selectProgram` makes today, and the next PMT counts as a change. A PMT change is handled as at HEAD (`Remap`: slots by kind and ordinal), over the streams `pids` kept. With `program` unset the code path is HEAD's: the first program, and a new PAT version may choose another.
- **R-D7 (`pids`).** An allowlist of *elementary-stream* PIDs of the selected program (the first program when `program` is unset). PSI is always read. A listed PID that is not an elementary stream of the program's current PMT (the PAT's 0, the PMT's own, a PCR-only PID, another program's) selects nothing and is no error, so a v1 list, which had to name the PAT and PMT PIDs, still works. It is reported: the reader's stat `pids_absent` counts the listed PIDs the current PMT lacks, and the supervisor writes one debug line when an input becomes active with any. 0–8191, decimal (the config's number rule refuses `0x100`), no repeats, at most 32.
  - *Why not v1's raw PID filter:* it existed to cut packets out of a forwarded TS, and to read a source whose PSI was broken. v2 needs the PMT for the stream types, so a source without a usable PMT has no tracks whatever is listed.
  - *No listed PID in the PMT:* at open, `ts: demux: no supported track among the listed pids`; after a later PMT, no frames, and the stall rule fails the input.
  - *Slots:* the first PMT fixes one slot per kind and ordinal among the kept streams, so `pids: [audio 2]` makes that audio ordinal 0.
  - *If wrong:* a raw filter is R-D4's wrapper; this allowlist stays as the ES selection.
- **R-D8 (`headers`: where and to whom).** `http` and `https` inputs only; refused elsewhere, as R-D3. They are set on every request the reader makes for that input (the first GET, playlists, segments, init segments, redirects) **whose host and port are the input URL's**: the hostname (ASCII case ignored) and the effective port (the scheme's default when none is written) both equal. The one exception is the default-port upgrade: an input `http://h/…` on port 80 also sends them to `https://h/…` on port 443. They never go on an `http` request when the input URL is `https`. Anything else gets the request without them.
  - *Why:* Go forwards every header but `Authorization` and `Cookie` across a redirect to another host, and v1 sent the headers to whatever host a playlist named. A playlist, or a redirect, must not be able to send a stored secret to a host the operator never wrote, nor to another service on another port of the same host (curl's CVE-2022-27776).
  - *Cost:* an origin whose segments live on another host and need the same header does not play. Backlog: a per-input list of further hosts.
  - *If wrong:* the rule is one function, `sendsTo`.
- **R-D9 (`headers`: grammar and caps).** At most 16 per input.
  - A name is 1–64 bytes of RFC 9110 `tchar`; two names equal but for ASCII case are a repeat.
  - Forbidden names, in any case: `Host`, `Content-Length`, `Transfer-Encoding`, `Connection`, `Keep-Alive`, `Proxy-Connection`, `Proxy-Authorization`, `Upgrade`, `TE`, `Trailer`, `Expect`, `Range`, `Accept-Encoding`, and every name that starts with `If-`. They are framing and hop-by-hop headers, or ones the reader sets itself (`Range`) or relies on (`Accept-Encoding`: Go's transparent gzip; a conditional request would answer 304).
  - A value is 1–2048 bytes, each `0x21`–`0x7E`, a space or a tab, and neither starts nor ends with a space or a tab. No CR, LF, NUL or byte over `0x7E`.
  - Names go on the wire in canonical form (`textproto.CanonicalMIMEHeaderKey`).
  - No error quotes a value. A refused name is quoted only when it is a token (`headerName` holds); otherwise the error says `a header name is not a token` and echoes nothing: a value pasted into the name's place must not come back.
  - *If wrong:* obs-text (`0x80`–`0xFF`) is one range in `headerValue`.
- **R-D10 (`headers`: write-only).** Every value is a write-only secret; names are shown in the clear. No name is exempt: `Accept` and `User-Agent` are masked too.
  - `Redacted` shows `xxxxx` for every value. `Validate` refuses a value that is the mask.
  - **Resolution, R-T4 extended.** A value equal to the mask, in sent input `i` under name `N`, stands for a stored header only of a stored input **with the same URL** (the sent URL after `KeepSecrets` resolved it, compared as text). The candidates are the stored inputs with that URL that hold `N` (ASCII case ignored). Stored input `i`, when a candidate, gives the value; otherwise the candidates' one distinct value does; otherwise the mask is refused with `inputs[i].headers["N"]: ` and `MaskRefusal`'s text.
  - *Why the same URL:* an editor is never shown a header. If the mask survived a change of URL, an editor could point the input at a host of their own and receive the stored secret.
  - *Cost:* an edit of the URL's path or query means retyping the headers.
  - `config.Mask` hides every scalar under a `headers` key, the names of its mapping excepted, and `config.Unmask` resolves by the same function (`spec.KeepHeaders`).
  - *If wrong:* the rule is `KeepHeaders`; loosening it to "the same host" is one comparison.
- **R-D11 (`headers`: comments in the config).** In a comment's line `config.Mask` also hides, per line and without state, as `commentLine` is judged (at `mask.go:401`, `:860` and `:1100`, and cached by the line's text):
  - (a) what follows the key `headers` and its `:` or `=`, as it does for `srt_passphrase`;
  - (b') the value of a line that is one lone pair, `name: value` or `name = value` after the `#`s, blanks, an optional `- ` and optional quotes round the name, when the name is a token **without `_`** and either holds a `-`, or is `Cookie`, or is a `redact.SecretName` other than the bare `key`.
  - *Why (b') and not a block rule:* a rule that remembers the `headers:` line above is state across lines, the class of rule M5c2b's N1 failed on. No config key holds a `-` and every config key of several words holds a `_`, so a hyphenated name is a header's, and `tls_key:` or `srt_passphrase:` are never taken by this rule.
  - *Case:* names are compared by ASCII folding of substrings, as `passRests` does (`mask.go:119`). `strings.ToLower` changes the byte length of invalid UTF-8 and the spans then index the wrong text (the reviewer's fuzzing found the panic in 14 s).
  - *Cost, pinned by a test:* a commented-out header whose name is one word with no secret-like part (`Custom: …`, `Accept: …`) is shown. And a comment line such as `# password: …` or `# token = …`, which is no header, now shows the mask (frozen exception 4).
  - *If wrong:* the rules are one function, `headerRest`; without it the node rule of R-D10 stands alone.
- **R-D12 (`timeout_sec`).** 1–300; absent or 0 keeps today's limits. It is allowed on every scheme. When set, for that input:
  - the pipeline's start limit (open until the first frame) is `timeout_sec` in place of `StartTimeout`'s 10 s: the attempt's deadline, a waiting attempt's renewed deadline and the failure's text. At that limit the pipeline cancels the open's context (`pipeline.go:508`, `:527`), which is what shortens an open: a `timeout_sec` below a reader's own budget needs nothing from the reader.
  - each reader's own open budget is **the larger of its default and `timeout_sec`**, never smaller: HTTP dial, TLS handshake and response header (10 s), RTSP `Config.Timeout` (10 s), RTMP `HandshakeTimeout` and `CommandTimeout` (5 s and 10 s), and an SRT caller's `ConnectionTimeout` (3 s).
  - *Why never smaller:* `rtsp.Config.Timeout` is also the keep-alive's response deadline and tick and the RTCP and interleaved write deadlines for the session's whole life (`pkg/rtsp/interleaved.go:306`, `:369`; `client.go:779`; `udp.go:208`), and the HTTP response-header timeout bounds every playlist reload. `timeout_sec: 1` must not turn a healthy session into one that fails on a 1.1 s hiccup.
  - Input 0's claim on the layout (`pipeline.go:246`, only when `Options.Layout` is nil, which the supervisor never leaves it) stays `StartTimeout`'s 10 s: a `timeout_sec: 300` on input 0 must not hold every other input's frames for 300 s.
  - It does not touch the stall limit, the retry backoff or the fail-back hold.
  - *Failover:* while the active input has failed, the others are tried one at a time, so an input with `timeout_sec: 300` can hold the search for 300 s. That is what the operator asked for; the README says so.
  - *If wrong:* the reader budgets and the start limit split into two fields.
- **R-D13 (live edits).** `spec.Diff` already puts any difference in `inputs` in `ChangeLive`. The supervisor compares inputs whole, not by URL. The pipeline matches an input to an old one by `ingest.Input.SameSource`: the URL, the program, the PIDs and the headers. An input whose URL stays and whose program, PIDs or headers change is an input that goes and one that comes: its reader is closed and reopened, and when it was active the hub changes epoch once, when its successor delivers. A change of `timeout_sec` alone keeps the reader and its retry state; the new value is stored and applies from that input's next open.
  - `SetInputs` on a pipeline whose inputs have options replaces them by bare URLs, so it strips the options; the supervisor calls `SetSources`.
- **R-D14 (no leak by construction).** At run time the headers travel in `ingest.Headers`, an opaque type whose only field is a func: no formatting verb, no `json.Marshal`, no slog handler and no reflection walk can reach a value, whoever holds it (`parsed`, the pipeline's `[]ingest.Input`, its `edit`, a struct in an unexported field). Only `headerTransport` calls the func. `ingest.Input` formats as `Input(<redacted URL>, 2 headers)`, for readable logs. The pipeline's `Inputs()`, events and stats carry URLs only. A status shows `inputs` as redacted URLs, as at HEAD. No metric has a header in a label. In a document the headers are a plain map (`spec.Input`), as a URL's password is plain text there: a `spec.Stream` leaves the process only through `Redacted()` or into the config file.
- **R-D15 (API).** The OpenAPI `Input` schema gains the four properties; no route, status code or other schema changes. `GET` shows header values masked; `PUT` with a mask resolves by R-D10 or answers 422 `invalid_config`, as a masked URL does.
- **R-D16 (fixture).** Two committed fixtures written by `gen.sh` with the host's ffmpeg 8. `h264_640_tone.ts` is `h264_aac_640.ts`'s video with another audio: a mono 880 Hz tone, AAC. `mpts_2prog.ts` carries `h264_aac.ts` as program 101 and `h264_640_tone.ts` as program 202. The two programs must differ in both tracks: the AAC of `h264_aac.ts` and of `h264_aac_640.ts` is byte-identical (one md5), so with those two an audio assertion would pass on the wrong program's audio. PAT cases that ffmpeg cannot write (several sections, a version change, a program that goes) are built in the tests with the packet builders `pkg/mpegts`'s and `internal/ts`'s tests already have.

## Peers

Measured on 2026-11-29 with ffmpeg 8.0.1 (host):

| # | Question | Result |
|---|---|---|
| P1 | Does `-program` write several programs? | Yes. `ffmpeg -i a.ts -i b.ts -map 0:v -map 0:a -map 1:v -map 1:a -c copy -program program_num=101:title=one:st=0:st=1 -program program_num=202:title=two:st=2:st=3 -f mpegts out.ts` gives programs 101 and 202, PMT PIDs 4096 and 4097, streams 0x100/0x101 and 0x102/0x103, PCR PIDs 256 and 258 (`ffprobe -show_entries program=program_num,pmt_pid:stream=id,codec_name`) |
| P2 | `-mpegts_service_id` | Sets the first service's ID only; `program_num=` is what numbers each program. The tests use `program_num=` |
| P1 on 6.1 | P1's command and `ffprobe` line in `osv2-ci-peers:m4a` (ffmpeg 6.1.1), measured by Task 1 | The same: programs 101 and 202, PMT PIDs 4096 and 4097, streams 0x100/0x101 and 0x102/0x103, PCR PIDs 256 and 258. From the committed inputs its output is byte-identical to the committed `mpts_2prog.ts` (md5 `91841c49e6e06e0cd43ad2d0d8565f37`), and ffprobe 6.1.1 reads that fixture with the same programs, PIDs and packet counts. `gen.sh`'s tone command runs on 6.1.1, but its AAC encoder writes other bytes: the committed `h264_640_tone.ts` is the host's |

To measure in Task 1, in `osv2-ci-peers:m4a` (ffmpeg 6.1.1): P1's command and `ffprobe` line. If its PIDs differ, no test may name a PID of a live ffmpeg feed: the ffmpeg row selects by `program` alone, and the `pids` rows use the committed fixture, whose PIDs are fixed.

- **The MPTS source of the ffmpeg row:** P1's command with `-re -stream_loop -1` before each `-i` and `"udp://127.0.0.1:<port>?pkt_size=1316"` as the output, under a deadline, killed by process group.
- **The header origin:** an in-process `httptest.Server` (it binds `127.0.0.1:0`). In `internal/ingest` it serves a fixture as HTTP-TS and as a small HLS playlist; in `internal/e2e` it is an `httputil.ReverseProxy` in front of the server's own HLS and HTTP-TS output. It answers 401 without the exact `Authorization` value and records, per request path, whether the header came.
- **Another host, without DNS:** a fake `http.RoundTripper` as `Env.HTTP`'s transport, which answers a redirect, or a playlist whose segments are on `other.example`, and records the headers of each request.

Not peers: VLC and GStreamer do not send an MPTS.

## Out of M5d

| Item | Where |
|---|---|
| `params` | Not coming back (R-D2) |
| Headers sent to another host (a CDN's segment host); a cookie jar | Backlog (R-D8) |
| A raw PID filter for a source without a usable PMT | Not planned (R-D7) |
| `program` chosen by service name (SDT) | Backlog |
| `program` and `pids` on an HLS audio rendition | Backlog (R-D3) |
| A per-input stall limit, retry interval or fail-back hold | Backlog (R-D12) |
| An edit of `program`, `pids` or `headers` without a reconnect | Not planned (R-D13); a `timeout_sec` edit does not reconnect |
| A commented-out header whose name is one word with no secret-like part (`Custom`) | Backlog (R-D11) |
| The programs a source lists, in the status | Backlog; today they are in `last_error` when the chosen one is absent |
| `osdev` flags for the four fields | Not planned |
| Skipping certificate verification for an `https` input (v1's `insecure_tls`) | Not in the M5d row; Backlog |

## Global Constraints

- **Libraries:** stdlib, plus the approved dependencies already in `go.mod`: mp4ff, pion/rtp, pion/sdp, datarhei/gosrt, testify, go-astiav, protowire, go.yaml.in/yaml/v3. No new module; `go mod tidy` changes nothing. Never bluenviron or lal, and never another product's code, v1's included: v1 is a reference for behaviour only.
- **Frozen behaviour:** with none of `program`, `pids`, `headers` and `timeout_sec` set on any input, the server reads, serves, logs and reports exactly what it does at HEAD 169270f, and every existing test passes unchanged. The intended exceptions:
  1. the OpenAPI document's `Input` schema has four more properties;
  2. `spec.Input` holds a slice and a map, so it no longer compares with `==`; a test helper that must set every field (`full()` in `spec_test.go`) gains the four; the supervisor's copy of a spec (`supervisor.go:152`) copies each input's `PIDs` and `Headers` too;
  3. `newTSReader` and `openTS` take one more argument: `file_test.go:402` and `:438` and `minor_internal_test.go:45` pass `selection{}`;
  4. `config.Mask` shows the mask for every scalar under a `headers` key, and for the comment lines of R-D11, which are not only headers': `# password: x`, `# token = x` and `# X-Anything: x` now show the mask. A config that already had such a key or such a comment is shown differently. `FuzzMask` gains seeds;
  5. `pipeline.Options` gains `Sources` and `OpenInput`, and `SetInputs` is `SetSources` of bare URLs; `mpegts.DemuxOptions` and `ts.DemuxOptions` gain `Program` and `PIDs`; a TS reader's `Stats()` has the key `pids_absent` only when `pids` is set;
  6. `stream.Check` reads an input through `ingest.ParseInput`; for an input without options its errors are `ingest.Parse`'s, text for text.
- **House rules:**
  - the hub is the only data source and hub writes never block;
  - errors are `module: op: %w`, never both logged and returned;
  - every goroutine has a cancel path;
  - no header value in a log, a metric, an error, a status or a response.
- **Lint:** `exhaustive`, `godot`, gofumpt.
- **Tests:**
  - bind `127.0.0.1:0` only; never 554, 1935 or 8554;
  - a test that waits on a counter, a status or a clock polls with a deadline (`require.Eventually`, `m5aUntil`) or drives the fake clock; it never sleeps a fixed time and then asserts;
  - every peer test passes on the host (ffmpeg 8) and in `make test-ci-peers` (ffmpeg 6.1) before any push;
  - the arm64 job has only ffmpeg and sets `OS_REQUIRE_PEERS=1`;
  - every ffmpeg or ffprobe run of a test has its own deadline (a context of at most 30 s), and the process, with its group (`testpeer`'s process group), is killed at it;
  - `make test-pinned` (go.mod's Go 1.26.11) passes before any push.
- **Process:** each task's implementer runs only its own checks; the fix loop is capped at 10 rounds; the full gate runs once, after the final review.
- **Commits:** each ends with the trailer `Co-Authored-By:` naming the model that wrote it.
- **Environment:** own containers are named `osv2-*` and run with `--rm`. No GPU work.

## Review Focus

1. **A header that follows a request elsewhere.** A redirect to another host; a playlist whose segments or init segment are on another host; the same host on another port; the same host over `http` when the input was `https`; the host in another case; a userinfo or a suffix that spells the host. The header goes to the input's host and port only, and the pull fails with the origin's status rather than leak. *Pinned by Task 5's `TestSendsTo` (the port, downgrade and spelling cases), `TestHeaderHosts` and `TestHeadersRedirect`.*
2. **An editor who cannot see a header.** The mask written back with the URL changed, with the URL's host changed and the path kept, on another input of the stream, on a new stream of another name, under a name the stored input lacks, and through the config editor with the entry moved or copied: refused each time, and nothing is stored. *Pinned by Task 2's `TestKeepHeaders` and `TestUnmaskHeaders`, Task 6's `TestUnmaskConfigHeaders`, and Task 9's `TestM5dWriteOnly`.*
3. **A real MPTS.** A program 0 entry (the NIT); a PAT of several sections with the program in the last; a PAT version that moves the PMT PID; the program dropped by a new version; two programs that share a PID; other programs' packets with continuity gaps; a `pids` list that names PSI PIDs or PIDs of another program. The chosen program plays, the gaps of other programs count nothing, and an absent program fails with a text that names what the PAT lists. *Pinned by Task 1's `TestDemuxProgram*` and `TestDemuxPIDs*`.*
4. **A value that leaks sideways.** A commented-out `headers` block in the config; `%v`, `%+v`, `%#v`, `json.Marshal` and slog (text and JSON) of an `ingest.Input`, of a slice of them and of a struct that holds one in an unexported field; the error of a 401, of a refused value, of a refused name that is really a value, and of a failed redirect; the status, `/metrics` and the debug log while the pull plays and while it fails. *Pinned by Task 3's `TestInputHidden`, Task 2's `TestValidateInputOptions`, Task 5's `TestHeaderErrorsQuoteNothing`, Task 6's `TestMaskHeaderComments`, and Task 9's `TestM5dNoHeaderLeak`.*
5. **An edit that changes an option and not the URL.** On the active input, on an idle one, on one of two inputs with the same URL, and back again: exactly the input whose program, PIDs or headers changed reopens, a `timeout_sec` edit reopens nothing and still takes effect at the next open, the others keep their readers and their backoff, the hub changes epoch at most once, and an edit that changes nothing reopens nothing (nil against empty `pids` and `headers` included). *Pinned by Task 4's `TestSetSourcesOptionOnly`, `TestSetSourcesTimeoutOnly` and `TestSetSourcesSameURL`, and Task 8's `TestSupervisorOptionEdit`.*

---

## Execution waves

| Wave | Tasks | Why |
|---|---|---|
| 1 | 1 (`pkg/mpegts`, `internal/ts`, the fixture), 2 (`internal/spec`, `internal/api/openapi.json`), 3 (`internal/ingest/input.go`, `ingest.go`) | Disjoint files |
| 2 | 4 (`internal/pipeline`), 5 (`internal/ingest`: `httpts.go`, `hls.go`, `headers.go`, `rtsp.go`, `rtmp_pull.go`, `srt.go`'s config), 6 (`internal/config`) | 4 and 5 need Task 3; 6 needs Task 2. Disjoint files |
| 3 | 7 (`internal/ingest`: `tsreader.go`, `udp.go`, `srt.go`, `file.go`, and the TS call sites of `hls.go` and `httpts.go`), 8 (`internal/stream`) | 7 needs 1, 3, 4 and 5 (it edits files 5 edited, and one test runs a pipeline with `Sources`); 8 needs 2, 3 and 4. Disjoint packages |
| 4 | 9 (e2e, CI) | Needs all |
| 5 | 10 (docs) | Last |

Each task runs in its own worktree, branched from `rebuild` after the wave before it has merged. A fix to a merged task is a new commit, never an amend. The gate (after Task 10 and the final review, run by the controller): `make check`, `make covercheck` on a fresh `make cover`, `make test-pinned`, `make test-ci-peers`, `make test-transcode`, `GOOS=windows`, `darwin` and `linux go vet`, and `go mod tidy` with no change.

---

### Task 1: Program and PID selection in the demuxers

**Files:**
- Modify: `pkg/mpegts/demux.go` (`DemuxOptions` 52, `Demux` 92, `Next` 154, `onPAT` 249, `onPMT` 299), `pkg/mpegts/psi.go` (`longSection` 133, `parsePAT` 172)
- Modify: `internal/ts/demux.go` (`DemuxOptions` 69, `NewDemuxerWithOptions` 216, `Read` 503)
- Modify: `testdata/fixtures/gen.sh`, `testdata/fixtures/README.md`; Create: `testdata/fixtures/h264_640_tone.ts`, `testdata/fixtures/mpts_2prog.ts`
- Test: `pkg/mpegts/demux_select_test.go` (new), `internal/ts/select_test.go` (new)

**Interfaces:**
- Produces:

```go
// pkg/mpegts
type DemuxOptions struct {
	MaxPES, MaxTotal int // as today
	// Program is the program_number to demultiplex; 0 means the first program of the PAT.
	Program uint16
	// PIDs, when not empty, are the elementary-stream PIDs kept of the program's PMT: a PMT event lists
	// only those, and no other PID is tracked or assembled.
	PIDs []uint16
}

// ProgramError reports that the complete PAT does not list the selected program. Listed holds the
// program numbers it does list, ascending, at most 16.
type ProgramError struct {
	Program uint16
	Listed  []uint16
	More    bool // the PAT lists more than Listed holds
}
func (e *ProgramError) Error() string
//   "mpegts: demux: program 202 is not in the PAT (it lists 101, 303)"
//   "mpegts: demux: program 202 is not in the PAT (it lists 1, 2, …)"   with More
//   "mpegts: demux: program 202 is not in the PAT (it lists no program)"

// AbsentPIDs returns the PIDs of DemuxOptions.PIDs that the program's current PMT does not list, ascending; nil before
// the first PMT and without PIDs.
func (d *Demux) AbsentPIDs() []uint16

// internal/ts
type DemuxOptions struct {
	// … as today, and:
	Program uint16   // mpegts.DemuxOptions.Program
	PIDs    []uint16 // mpegts.DemuxOptions.PIDs
}
func (d *Demuxer) AbsentPIDs() []uint16 // the mpegts.Demux's
```

- [ ] **Step 1: The fixtures.** Add to `gen.sh`, in the style of its other clips: `h264_640_tone.ts` (the video of `h264_aac_640.ts` copied, with `-f lavfi -i sine=frequency=880` encoded as mono AAC, cut with `-t 6`, not `-shortest`; measured to work on ffmpeg 6.1.1 and 8.0.1; the committed file is the host's 8), then the Peers table's P1 command over `h264_aac.ts` and `h264_640_tone.ts`, writing `mpts_2prog.ts`. Run it with the host's ffmpeg 8; add two README rows (the tone clip; the programs 101 and 202 with their PMT, stream and PCR PIDs as `ffprobe` prints them). Check that the two programs' audio elementary streams differ (their md5), and say so in the README row. Run P1's command and the `ffprobe` line in `osv2-ci-peers:m4a` too and put both results in the task report, for the Peers table.
- [ ] **Step 2: Write the failing tests.**

```go
// pkg/mpegts/demux_select_test.go, with demux_test.go's tsBuilder (psi, pes, raw)
func TestDemuxProgramSelects(t *testing.T)
//   PAT {0→NIT pid 16, 1→pid 100, 2→pid 200}; PMT 1 {256 h264}; PMT 2 {512 h264}; one PES on 256 and on 512.
//   Program 2: one PMT event (Program 2, PID 200, Streams {512}), one PES, PID 512. Program 0: the PMT of program 1 (HEAD).
func TestDemuxProgramLastSection(t *testing.T)   // a PAT of 2 sections, program 7 in section 1: selected, no error after section 0 alone
func TestDemuxProgramTwoSections(t *testing.T)   // program 7 in section 0 on PID 100 and in section 1 on PID 200: PID 100, in either arrival order
func TestDemuxProgramNewTSID(t *testing.T)       // sections held for (tsid 1, v0); a section of (tsid 2, v0) that lacks the program and is complete alone: ProgramError
func TestDemuxProgramAbsent(t *testing.T)
//   one-section PAT {1, 3}, Program 2: Next returns *ProgramError{2, [1 3], false}, and again on the next call;
//   a 2-section PAT whose section 1 never comes: no error (io.EOF at the end);
//   18 programs, none the chosen: Listed has 16, More is true; a PAT with only program 0: "it lists no program"
func TestDemuxProgramGone(t *testing.T)
//   PAT v0 {1, 2}, Program 2 plays; a PES of length 0 is pending on 512; PAT v1 {1}: the pending PES is returned first, then
//   *ProgramError{2, [1], false}
func TestDemuxProgramMovesPMT(t *testing.T)      // PAT v1 lists program 2 on PID 201: the next PMT is an event again, and PES go on
func TestDemuxProgramSameVersionRepeat(t *testing.T) // the same PAT repeated 50 times: one PMT event, no error
func TestDemuxOtherProgramsCostNothing(t *testing.T)
//   Program 2; packets of program 1's PMT and ES with continuity gaps and a 2 MiB PES: Stats().CCErrors == 0, LostPES == 0,
//   and no PES of PID 256 is returned
func TestDemuxPIDsKeep(t *testing.T)
//   PMT {256 h264, 257 aac, 258 aac}; PIDs {0, 100, 258}: the PMT event lists {258} only; PES of 256 and 257 never come and
//   count nothing; a second PMT of the same version that differs only in 257's type is no event (PMT.equal compares the
//   version, psi.go:47: a new version is an event as at HEAD); AbsentPIDs() is {0, 100}
func TestDemuxPIDsNone(t *testing.T)             // PIDs {999}: a PMT event with no stream; AbsentPIDs() is {999}
func TestDemuxSharedPID(t *testing.T)            // programs 1 and 2 both list PID 300: each selection gets its PES
func TestDemuxFixturePrograms(t *testing.T)      // mpts_2prog.ts: Program 101 and 202 give different PMT PIDs and stream PIDs; 0 gives 101's;
//   the audio PES payloads of the two programs differ
func FuzzDemuxSelect(f *testing.F)               // (data, program uint16, pid uint16): never panics; a PES's PID is always in the last PMT event

// internal/ts/select_test.go
func TestDemuxerProgram(t *testing.T)
//   mpts_2prog.ts with Program 202, Remap: the frames equal, in count per kind and in payload, the frames of h264_640_tone.ts's
//   demux; with Program 101, those of h264_aac.ts; with 0, 101's
func TestDemuxerProgramAbsent(t *testing.T)      // Program 7: NewDemuxerWithOptions fails; errors.As finds *mpegts.ProgramError; the text starts "ts: demux: mpegts: demux: program 7"
func TestDemuxerProgramGone(t *testing.T)
//   an mpegts.Writer stream: SetProgram{Program: 5}, frames, then SetProgram{Program: 6}, frames; Program 5: every frame before the
//   switch is returned, then an error that is a *ProgramError, on every later Read
func TestDemuxerPIDs(t *testing.T)
//   h264_aac.ts with PIDs {its video PID}: TrackKinds is {video}, no audio frame; with {its audio PID}: {audio};
//   with {8000}: the open fails with "ts: demux: no supported track among the listed pids"
```

- [ ] **Step 3: Run** `go test -count=1 -run 'DemuxProgram|DemuxPIDs|DemuxOther|DemuxShared|DemuxFixture|DemuxerProgram|DemuxerPIDs' ./pkg/mpegts/ ./internal/ts/`. Expect compile errors, then failures.
- [ ] **Step 4: Implement in `pkg/mpegts`.**
  - `longSection` gains `last uint8` (`last_section_number`, `sec[7]`). `parsePAT` stays; beside it `patPrograms(body []byte) (list []patEntry, err error)` returns every entry with a non-zero number and a usable PMT PID, in order.
  - With `Program == 0`, `onPAT` is HEAD's code, untouched.
  - With `Program == N`, for a current section of version `v`, number `k`, last `l`:

```
if (transport_stream_id, v) is not the pair the held sections belong to: forget them
hold section k's entries
the program's PMT PID is that of the lowest-numbered held section that lists N
if there is one, p:
    if no program is selected, or p is not the selected PMT PID: selectProgram(N, p)
    return
if sections 0..l are all held: fail(&ProgramError{…})
```

  - `fail` ends the pending PES in ascending PID order, as the end of input does, and keeps the error; `Next` returns the queued events and then the error, on every call, and reads no further.
  - `onPMT` drops, before `applyPMT`, every stream whose PID is not in `PIDs` when `PIDs` is not empty. Everything after (`equal`, `es`, `cc`) sees the kept streams only. `AbsentPIDs` is computed there, from the PMT before the cut.
  - `Demux`'s doc comment: "the first program", or the program `DemuxOptions.Program` names.
- [ ] **Step 5: Implement in `internal/ts`.** `NewDemuxerWithOptions` builds its `mpegts.Demux` with `mpegts.NewDemuxWithOptions(r, mpegts.DemuxOptions{Program: opt.Program, PIDs: opt.PIDs})`. A `*mpegts.ProgramError` from `Next` is wrapped as `ts: demux: %w` at open and in `Read` (not `ts: demux: read:`), and is final as every error is. With `PIDs` set, "no supported track in PMT" reads `ts: demux: no supported track among the listed pids`.
- [ ] **Step 6: Run** the command of Step 3, then `go test -race -count=1 ./pkg/mpegts/ ./internal/ts/` and `go test -run '^$' -fuzz FuzzDemuxSelect -fuzztime 30s ./pkg/mpegts/`. Expect a pass, no crasher, and every test that existed unchanged.
- [ ] **Step 7: Commit** `feat(mpegts): demultiplex a chosen program and an allowlist of its streams`

---

### Task 2: The spec's four fields

**Files:**
- Modify: `internal/spec/spec.go` (`Input` 40, the limits 17, `Redacted` 150, `clone` 262, `normal` 283), `internal/spec/validate.go` (`validate` 30), `internal/spec/unmask.go` (`Unmask` 124)
- Modify: `internal/api/openapi.json` (`Input`, 1391)
- Test: `internal/spec/input_test.go` (new), `internal/spec/spec_test.go` (`full()` only)

**Interfaces:**
- Produces:

```go
// Limits on one input's options.
const (
	MaxPIDs             = 32
	MaxHeaders          = 16
	MaxHeaderNameBytes  = 64
	MaxHeaderValueBytes = 2048
	MaxTimeoutSec       = 300
)

type Input struct {
	URL        string            `json:"url" yaml:"url"`
	Program    int               `json:"program,omitempty" yaml:"program,omitempty"`         // of a multi-program TS; 0: the first
	PIDs       []int             `json:"pids,omitempty" yaml:"pids,omitempty"`               // the program's elementary streams to keep; empty: all
	Headers    map[string]string `json:"headers,omitempty" yaml:"headers,omitempty"`         // of an http(s) input; values are write-only (R-D10)
	TimeoutSec int               `json:"timeout_sec,omitempty" yaml:"timeout_sec,omitempty"` // the start budget; 0: 10 s
}

// HeaderRef names one header of one input of a list.
type HeaderRef struct {
	Input int
	Name  string
}

// KeepHeaders resolves the masked header values of an inputs list by R-D10. sent are the inputs as written, their URLs
// already resolved by KeepSecrets; stored are the stored stream's (nil when none). out is a deep copy of sent with every
// value equal to the mask replaced by the stored value it stands for; bad names the masks that stand for none, by input,
// then by name; out keeps the mask for them.
func KeepHeaders(sent, stored []Input) (out []Input, bad []HeaderRef)

// HeaderField is the field name of a header in an error: inputs[1].headers["X-Key"].
func HeaderField(input int, name string) string
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestValidateInputOptions(t *testing.T)
//   accepted: program 1 and 65535; pids [0], [8191], 32 distinct; timeout_sec 1 and 300; 16 headers; a 64-byte name; a 2048-byte
//   value; a value with inner spaces and a tab; name "X-Api_Key.v2~"
//   refused, each with its field and without the value in the text:
//     program -1, 65536                        "inputs[0].program: …, want 0 to 65535"
//     pids [8192], [-1], [5, 5], 33 of them    "inputs[0].pids[0]: …" / "inputs[0].pids: 33 pids, want at most 32" / "… is repeated"
//     timeout_sec -1, 301                      "inputs[0].timeout_sec: …, want 1 to 300"
//     17 headers; names "", "a b", "é", "a:b", 65 bytes; "X-A" beside "x-a" (repeated)
//     a name that is no token is not echoed: for the name "Bearer SECRETVALUE" the text is
//       `inputs[0].headers: a header name is not a token` and does not hold "SECRETVALUE"; a forbidden or repeated name, being
//       a token, is quoted
//     each forbidden name of R-D9 in upper, lower and mixed case, and "If-None-Match", "if-range"
//     values "", " x", "x ", "a\r\nb", "a\nb", "a\x00b", "é", 2049 bytes, and the mask "xxxxx" (maskNotSecret)
//   the text for value "SECRETVALUE\r\n" does not hold "SECRETVALUE"
func TestRedactedHeaders(t *testing.T)
//   every value is "xxxxx", names and the other three fields as stored; the receiver's map still holds the real values
//   (Redacted copies deeply); an input without headers has a nil map
func TestKeepHeaders(t *testing.T)
//   stored: [{U1, {A: s1}}, {U2, {A: s2}}]
//   sent [{U1,{A: mask}}]                         → s1
//   sent [{U2,{A: mask}}, {U1,{A: mask}}]         → s2, s1 (reordered: by URL, not by index)
//   sent [{U1,{a: mask}}]                         → s1 (the name's case is ignored; the sent spelling is kept)
//   sent [{U3,{A: mask}}]                         → bad {0, "A"}: another URL
//   sent [{U1,{B: mask}}]                         → bad: the stored input has no B
//   sent [{U1,{A: "new"}}]                        → "new", nothing resolved
//   stored [{U1,{A: s1}}, {U1,{A: s9}}]: sent [{U1,{A: mask}}, {U1,{A: mask}}] → s1, s9 (by index);
//     sent [{U1,{A: mask}}] at index 0 → s1; sent [{X,{}}, {X,{}}, {U1,{A: mask}}] → bad (index 2 is no candidate; two values)
//   stored nil                                    → bad
//   a URL whose own mask KeepSecrets resolved to U1 counts as U1 (the caller passes the resolved URL)
func TestUnmaskHeaders(t *testing.T)
//   Stream.Unmask resolves URL masks first, then headers against the resolved URL; a refusal's text is
//   `inputs[0].headers["A"]: holds the redaction mask and the stored stream has no one secret it stands for; send the real value`;
//   Redacted().Unmask(&stored) of a stream with masked URLs and headers is the stored stream (Diff: ChangeNone)
func TestDiffInputOptions(t *testing.T)
//   a change of each of the four fields alone is ChangeLive; nil against empty pids and headers is ChangeNone and the same ETag;
//   another header value is another ETag
func TestInputYAMLAndJSON(t *testing.T)
//   {url, program: 2, pids: [256, 257], headers: {Authorization: "Bearer x"}, timeout_sec: 30} round-trips through encoding/json
//   and yaml.v3; an input with only a url encodes to exactly `{"url":"…"}`
```

- [ ] **Step 2: Run** `go test -count=1 -run 'InputOptions|RedactedHeaders|KeepHeaders|UnmaskHeaders|InputYAML' ./internal/spec/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.**
  - `validate`: after `checkURL`, `in.checkOptions()` with R-D3's range, R-D7's, R-D9's and R-D12's rules, in the order program, pids, headers (names sorted, so the first failure is stable), timeout. A header's field in an error is `HeaderField(i, name)` when `headerName(name)` holds and `inputs[i].headers` otherwise (R-D9). The grammar helpers are `headerName(s string) bool` (RFC 9110 `tchar`: `!#$%&'*+-.^_` and `` ` `` `|~`, digits, letters), `forbiddenHeader(s string) bool` and `headerValue(s string) bool`. Scheme rules are not here: they are `ingest.ParseInput`'s (Task 3).
  - `clone` copies each input's `PIDs` and `Headers`; `normal` makes an empty `PIDs` and an empty `Headers` nil.
  - `Redacted` masks every header value on the copy.
  - `Unmask`: after the input URLs resolve, `KeepHeaders` runs on the inputs with their resolved URLs; each `bad` becomes `MaskRefusal(HeaderField(i, name))`, after the URL refusals of the inputs and before the pushes'.
- [ ] **Step 4: `openapi.json`.** `Input` gains:
  - `program`: integer, 0–65535; what it selects, that it is for MPEG-TS inputs (udp, srt, http, https, file), and that an absent program fails the input;
  - `pids`: array of integers 0–8191 (decimal), at most 32, unique; elementary streams of the selected program, PSI always read;
  - `headers`: object of strings, at most 16 properties; http and https inputs; sent to the URL's host and port only; the values are write-only, shown as `xxxxx`, and the mask written back keeps the stored value of the input with the same URL;
  - `timeout_sec`: integer, 1–300; what it bounds (R-D12).
- [ ] **Step 5: Run** `go test -race -count=1 ./internal/spec/ ./internal/api/`. Expect a pass; `TestOpenAPIMatchesSpec` passes unchanged.
- [ ] **Step 6: Commit** `feat(spec): an input's program, pids, headers and timeout_sec`

---

### Task 3: `ingest.Input`

**Files:**
- Create: `internal/ingest/input.go`
- Modify: `internal/ingest/ingest.go` (`parsed` 113, `Open` 307)
- Test: `internal/ingest/input_test.go` (new)

**Interfaces:**
- Produces:

```go
// Headers are an HTTP input's request headers. The type is opaque (R-D14): its only field is a func, so nothing that
// formats, marshals or walks a value that holds a Headers can reach a header. The zero Headers has none.
type Headers struct{ get func() http.Header }

// NewHeaders returns the headers of m, copied, their names canonical (textproto.CanonicalMIMEHeaderKey).
func NewHeaders(m map[string]string) Headers
func (h Headers) Len() int
func (h Headers) Equal(o Headers) bool // the same names, ASCII case ignored, with the same values
func (h Headers) header() http.Header  // a copy; nil for none. Its one caller is headerTransport (Task 5)

// Input is one input as a reader opens it: the URL and its options.
type Input struct {
	URL     string
	Program int           // the program of an MPEG-TS input; 0: the first of the PAT
	PIDs    []int         // the program's elementary-stream PIDs to keep; empty: all
	Headers Headers       // of an http(s) input, sent to the URL's host and port
	Timeout time.Duration // the start limit, and a floor under the reader's own open budgets; 0: the defaults
}

// SameSource reports whether in and o read the same thing the same way: the URL and the program equal, the PIDs equal
// in order, the headers Equal; nil and empty are equal. The timeout is not compared.
func (in Input) SameSource(o Input) bool

// Equal is SameSource and an equal Timeout.
func (in Input) Equal(o Input) bool

// String, Format and LogValue show the redacted URL and counts:
// "Input(http://h/x.m3u8, program 2, 3 pids, 2 headers, 30s)"; unset options are left out.
func (in Input) String() string
func (in Input) Format(f fmt.State, verb rune)
func (in Input) LogValue() slog.Value

// ParseInput is Parse of in.URL, and the rules of the options (R-D3, R-D8): no I/O.
func ParseInput(in Input) (Spec, error)

// OpenInput is Open with the input's options. Open(ctx, u, env) is OpenInput(ctx, Input{URL: u}, env).
func OpenInput(ctx context.Context, in Input, env Env) (Reader, error)

// unexported, for Tasks 5 and 7:
//   parsed.in Input                      // set by OpenInput; the zero Input but for URL when Open was called
//   type selection struct{ program uint16; pids []uint16 }
//   func (p parsed) selection() selection
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestParseInput(t *testing.T)
//   Program 2 and PIDs {256}: accepted on udp://:5000, srt://h:9000, http://h/x, https://h/x.m3u8, file:///a.ts and "/a.ts";
//   refused on rtmp://h/a/b, rtmps://…, rtmps+insecure://…, rtsp://h/s, rtsps://…, copy://cam, with
//   "ingest: parse <redacted url>: program and pids are for MPEG-TS inputs: udp, srt, http, https and file"
//   Headers {A: x}: accepted on http and https; refused on every other scheme, a file included, with
//   "ingest: parse <redacted url>: headers are for http and https inputs"
//   Timeout 5 s: accepted on every scheme; Timeout -1: refused
//   Program -1, 65536 and PID 8192, -1: refused ("invalid program", "invalid pid"), without I/O
//   an Input with only a URL: ParseInput's Spec and error are Parse's, for every row of TestParse's table
//   a refusal on rtsp://u:pw@h/s does not hold "pw"
func TestInputEqual(t *testing.T)
//   nil vs empty PIDs and zero vs NewHeaders(nil) equal; PID order matters; one header value differs; "x-a" equals "X-A";
//   Timeout differs: SameSource true, Equal false
func TestInputHidden(t *testing.T)
//   in := Input{URL: "http://u:pw@h/x", Headers: NewHeaders({"Authorization": "Bearer SECRETVALUE"})}
//   type holder struct{ in Input; list []Input; p *Input }   // unexported fields, as parsed and the pipeline's edit hold it
//   For each of in, &in, []Input{in}, holder{in, []Input{in}, &in}, &holder{…} and in.Headers:
//     fmt.Sprintf of %v, %+v, %#v, %s, %q, %x; json.Marshal (no error required, only its bytes); slog with the text handler
//     and with the JSON handler, as an attr value and inside slog.Any of the holder
//   none holds "SECRETVALUE"; none of in's own forms holds "pw". The map given to NewHeaders, changed afterwards, does not
//   change in.Headers; the http.Header that header() returns, changed, does not either
func TestOpenInputIsOpen(t *testing.T) // OpenInput(Input{URL: file fixture}) reads the frames Open reads; Open's signature compiles as before
```

- [ ] **Step 2: Run** `go test -count=1 -run 'ParseInput|InputEqual|InputHidden|OpenInputIsOpen' ./internal/ingest/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.** `Open`'s body moves to `OpenInput`, which parses, applies `ParseInput`'s rules, stores `in` in `parsed`, and dispatches as today; `Open` calls it. No reader reads `parsed.in` yet. `NewHeaders` closes over its own copy; nothing but `header()` calls `get`. `Format` and `LogValue` exist for readable output, not for safety: the func field is what hides.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/ingest/`. Expect a pass, every existing test unchanged.
- [ ] **Step 5: Commit** `feat(ingest): an input is its URL and its options`

---

### Task 4: `pipeline`, inputs with options

**Files:**
- Modify: `internal/pipeline/pipeline.go` (`Options` 44, `New` 146–162, `Run` 229–247, the start limit at 429, 508 and 675, `start` 512–527), `internal/pipeline/setinputs.go`
- Test: `internal/pipeline/sources_test.go` (new)

**Interfaces:**
- Consumes: `ingest.Input`, `Input.SameSource`, `Input.Equal`, `ingest.OpenInput` (Task 3).
- Produces:

```go
type Options struct {
	Inputs []string // URLs by priority; the short form of Sources
	// Sources are the inputs with their options, by priority. When it is not empty it is used and Inputs is ignored.
	Sources []ingest.Input
	Open    func(ctx context.Context, url string) (ingest.Reader, error) // tests: it opens in.URL and sees no option
	// OpenInput opens an input; nil means Open when the caller set that, else ingest.OpenInput with Env.
	OpenInput func(ctx context.Context, in ingest.Input) (ingest.Reader, error)
	// … the rest as today
}

// SetSources is SetInputs for inputs with options. An input is kept when it is the SameSource as an old one (duplicates
// in order): it keeps its reader and its retry state, and takes the new Timeout, which applies from its next open. An
// input whose program, PIDs or headers changed is closed and reopened. The list in force again (Equal) changes nothing.
// SetInputs(ctx, urls) is SetSources of bare URLs: on a pipeline whose inputs have options it strips them.
func (p *Pipeline) SetSources(ctx context.Context, inputs []ingest.Input) error

// Sources returns the inputs in force. Inputs still returns their URLs.
func (p *Pipeline) Sources() []ingest.Input
```

- [ ] **Step 1: Write the failing tests,** with the fake clock and readers of `failback_test.go` and `fake_test.go` (`timedSet`, `stepTo`, `startRun`).

```go
func TestSourcesStartLimit(t *testing.T)
//   two pull inputs that never deliver: input 0 with Timeout 3 s, input 1 without. At 3 s input 0 fails with
//   "pipeline: start: no frame within the start timeout (3s)" and its open's context is cancelled; input 1 at 10 s with
//   "(10s)". With Timeout 30 s on input 0 it is still open at 29 s
func TestSourcesLayoutClaim(t *testing.T)
//   no Layout; input 0 has Timeout 300 s and never opens; input 1 opens at once: input 1's frames wait until 10 s, not 300 s,
//   and then the layout is input 1's kinds, as at HEAD with no Timeout
func TestSetSourcesOptionOnly(t *testing.T)
//   [A, B], A active. SetSources([A with Program 2, B]): A's reader is closed, opened once more with Program 2 (OpenInput saw
//   it), B's reader is the same one; one epoch change when the new A delivers. SetSources with the list in force (nil PIDs
//   against empty) opens and closes nothing. Changing B's headers only leaves A's reader, the epoch and Stats().Switches
func TestSetSourcesTimeoutOnly(t *testing.T)
//   [A, B], A active. SetSources([A with Timeout 3 s, B]): no reader is closed or opened, no epoch change, Sources() shows 3 s.
//   A then fails; its next attempt, which never delivers, fails 3 s after it starts with "(3s)"
func TestSetSourcesSameURL(t *testing.T)
//   [A{Program 1}, A{Program 2}] → [A{Program 2}, A{Program 1}]: both readers are kept, their order swapped, as with two URLs
func TestSetInputsStripsOptions(t *testing.T) // Sources [A{Program 2}]; SetInputs([A's URL]): A reopens without a program; Sources() is bare
func TestSourcesOpenInput(t *testing.T)
//   OpenInput set: it is called with the whole Input and Open is not. Only Open set: it gets in.URL.
//   Neither set, so that a default that dropped the options would fail the row: Sources [{URL: a file, Headers: one}] fails
//   Run's parse or the open with "headers are for http and https inputs" (ingest.OpenInput was reached with the whole Input;
//   the readers honour Program only from Task 7, which has the program row)
func TestInputsShortForm(t *testing.T) // Options.Inputs alone behaves as at HEAD; Sources() returns bare inputs; Inputs() the URLs
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Sources|SetInputsStrips|InputsShortForm' ./internal/pipeline/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.**
  - The pipeline holds `[]ingest.Input` where it held `[]string`; `New` fills it from `Sources`, else from `Inputs`, and keeps `opt.Inputs` as its URLs. `Parse` is still called with the URL: no option changes `Passive`.
  - `New` (159–161) today defaults `opt.Open` to `ingest.Open`, which would drop every option. It must decide `OpenInput` first, from what the caller passed: the caller's `OpenInput`; else the caller's `Open` on `in.URL`; else `ingest.OpenInput` with `Env`. `start` (527) calls `OpenInput` with the stored input. `opt.Open` is not read after `New`.
  - One method, `limit(in int) time.Duration`, returns the input's `Timeout` when it is over 0 and `opt.StartTimeout` otherwise, and replaces `p.opt.StartTimeout` at lines 429, 508 and 675. Line 246, input 0's claim on the layout, keeps `opt.StartTimeout` (R-D12).
  - `setInputs`: "nothing to change" is `slices.EqualFunc` with `Equal`; the match of a new input to an old one is `SameSource`; the stored list becomes the new one, so a kept input takes its new `Timeout`. A running attempt's deadline is not moved.
  - Nothing else in `Run` changes.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/pipeline/`. Expect a pass, every existing test unchanged.
- [ ] **Step 5: Commit** `feat(pipeline): inputs carry options, and each has its own start limit`

---

### Task 5: Headers, and the readers' budgets

**Files:**
- Create: `internal/ingest/headers.go`
- Modify: `internal/ingest/httpts.go` (`newTransport` 46, `httpReader` 116, `openHTTP` 122, `doHTTP` 153), `internal/ingest/hls.go` (`hlsReader` 92, `openHLS` 132, `open` 193–198, `closeIdle` 575), `internal/ingest/rtsp.go` (173), `internal/ingest/rtmp_pull.go` (40), `internal/ingest/srt.go` (`srtConfig` 23)
- Test: `internal/ingest/headers_test.go` (new)

**Interfaces:**
- Consumes: `parsed.in`, `Headers.header()` (Task 3).
- Produces, unexported:

```go
// sendsTo reports whether the headers of an input whose URL is origin go on a request to u (R-D8).
func sendsTo(origin, u *url.URL) bool

// headerTransport adds an input's headers to each request it carries to the input's host and port. It never changes the
// request it is given: it sends a clone, with Header.Set for each name.
type headerTransport struct { /* base http.RoundTripper; origin *url.URL; headers Headers */ }
func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error)

// withHeaders returns rt itself when in has no header, else a headerTransport over it.
func withHeaders(rt http.RoundTripper, in Input, origin *url.URL) http.RoundTripper

// budget is a reader's open budget under R-D12: the larger of def and timeout.
func budget(def, timeout time.Duration) time.Duration

// newTransport returns a transport whose dial (a new DialContext), TLS handshake and response header timeouts are
// budget(httpTimeout, timeout). newTransport(0) is HEAD's transport.
func newTransport(timeout time.Duration) *http.Transport

// inputClient returns base itself, and a closeIdle that does nothing, when in sets no header and in.Timeout is at most
// httpTimeout. Otherwise it returns a copy of base whose transport is withHeaders of: base's transport, or, when
// in.Timeout is over httpTimeout and base's transport is an *http.Transport, a Clone of it with a new DialContext (the
// dial timeout lives in that closure, httpts.go:49, and Clone copies the old one) and the two timeout fields, all at
// in.Timeout. closeIdle closes that clone's idle connections; the reader calls it from Close and when its open fails.
func inputClient(base *http.Client, in Input, origin *url.URL) (c *http.Client, closeIdle func())

// openHLS takes the parsed input where it took rawURL (p.in.URL is that text, p.u the origin):
func openHLS(rctx context.Context, cancel context.CancelFunc, client *http.Client, closeIdle func(), p parsed,
	playlistURL *url.URL, body []byte, final *url.URL, loaded time.Time, env Env) (*hlsReader, error)
// hlsReader gains: in Input; origin *url.URL; closeClient func(). (*hlsReader).open keeps its signature.
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestSendsTo(t *testing.T)
//   origin https://Origin.example/live/x.m3u8:
//     yes: https://origin.example/seg1.ts, https://ORIGIN.EXAMPLE:443/k
//     no:  https://origin.example:8443/k (another port), http://origin.example/seg1.ts (downgrade),
//          http://origin.example:443/s, https://cdn.origin.example/s, https://origin.example.evil.test/s,
//          https://evil.test/origin.example, https://origin.example@evil.test/s
//   origin http://h/x: yes to http://h:80/y and to https://h/y (the default-port upgrade); no to http://h:81/y and to
//     https://h:8443/y
//   origin http://h:8080/x: yes to http://h:8080/y; no to https://h/y, to https://h:8080/y and to http://h/y
//   origin https://[::1]:8443/x: yes to https://[::1]:8443/y; no to https://[::1]/y
func TestHeaderHosts(t *testing.T)
//   Env.HTTP's transport is a fake that serves a media playlist at http://origin.test/live/x.m3u8 listing
//   http://origin.test/a.ts, http://origin.test:81/b.ts and http://other.example/c.ts (bodies: a fixture cut in three), and
//   records each request's headers. Headers {authorization: "Bearer T", X-Extra: "1"}: both reached every origin.test
//   request on port 80 (the playlist, its reloads, a.ts), under the names Authorization and X-Extra, and neither reached
//   port 81 or other.example, whose segments are read without them. The request given to the fake's caller is unchanged
func TestHeadersRedirect(t *testing.T)
//   the fake answers the first GET with 302 to http://other.example/x.ts, which serves TS: other.example saw no header;
//   a 302 to http://origin.test/y.ts: y.ts saw both; a 302 from http://origin.test/x to https://origin.test/x: it saw both
func TestHeadersHLSAndHTTPTS(t *testing.T)
//   an httptest.Server that answers 401 without "Authorization: Bearer T": OpenInput with the header reads frames from its
//   HTTP-TS route and from its HLS route (playlist and segments each required it); Open without it fails with
//   "status 401 Unauthorized"
func TestHeaderErrorsQuoteNothing(t *testing.T)
//   the 401 above with a wrong value "Bearer WRONGSECRET"; a server that closes the connection; an Input whose value holds
//   "\r\n" (past Validate): no error text, and no Stats key, holds "WRONGSECRET" or the value
func TestBudget(t *testing.T)
//   budget(10s, 0) = 10s; (10s, 3s) = 10s; (10s, 30s) = 30s; (3s, 5s) = 5s
//   newTransport(0) and newTransport(3s): 10 s for the handshake and response header; newTransport(30s): 30 s
func TestInputClient(t *testing.T)
//   no headers, Timeout 0 or 3 s: the same pointer as base, and the HLS reader builds its own transport as at HEAD
//   Timeout 30 s: the clone has 30 s in the two fields and a DialContext that is not base's (its dial of a blackholed
//   address, under a 50 ms context, ends with the context's error); base's transport still has 10 s; closeIdle may be
//   called twice
//   headers only: base's transport, wrapped; Env.HTTP's transport that is no *http.Transport: wrapped, never cloned
func TestReaderBudgets(t *testing.T)
//   the rtsp.Config, the rtmp.Config and the gosrt config the readers build (seams that return them without dialling):
//   Timeout 0 and 2 s give HEAD's values (the zero fields, and gosrt's 3 s); 30 s gives 30 s in rtsp Timeout, rtmp
//   HandshakeTimeout and CommandTimeout, and srt ConnectionTimeout
func TestShortTimeoutIsThePipelines(t *testing.T)
//   a listener that accepts and never answers; OpenInput{URL: http://…, Timeout: 300ms} under a context of 400 ms fails when
//   the context ends, not before, and under a 5 s context is still pending at 1 s
```

- [ ] **Step 2: Run** `go test -count=1 -run 'SendsTo|HeaderHosts|HeadersRedirect|HeadersHLS|HeaderErrors|Budget|InputClient|ShortTimeout' ./internal/ingest/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.**
  - `sendsTo`: the hostnames equal by `strings.EqualFold`; and either the schemes equal and the effective ports equal (`u.Port()`, or 80 for `http` and 443 for `https`), or `origin` is `http` on port 80 and `u` is `https` on port 443. Nothing else.
  - `openHTTP` takes its client from `inputClient(env.HTTP or defaultClient, p.in, p.u)`; `doHTTP` and `openHLS` use it as they use `client` today; `httpReader` and `hlsReader` keep `closeIdle` and call it from `Close`, and `openHTTP` calls it when the open fails. The headers are never put on a `*http.Request` the reader builds: only `headerTransport` adds them, per hop, so Go's own redirect copying has nothing to carry.
  - The HLS reader's own transport (`hls.go:194`, built when `Env.HTTP` is nil) becomes `newTransport(r.in.Timeout)`, keeps its keep-alive settings, and its client's transport is `withHeaders(r.transport, r.in, r.origin)`; `r.transport` stays the `*http.Transport`, for `closeIdle`.
  - `rtsp.Config.Timeout`, `rtmp.Config.HandshakeTimeout` and `CommandTimeout`, and an SRT caller's `cfg.ConnectionTimeout` are set only when `p.in.Timeout` is over their default (10 s, 5 s and 10 s, 3 s), to `p.in.Timeout`. Otherwise each call is HEAD's, byte for byte.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/ingest/`. Expect a pass, every existing test unchanged.
- [ ] **Step 5: Commit** `feat(ingest): request headers for HTTP inputs, to the input's host and port only, and per-input budgets`

---

### Task 6: `config`, the `headers` key

**Files:**
- Modify: `internal/config/mask.go` (`node` 255, `comment` 401, `commentLine` 424–437, `maskPassText` 576, `item` 1463, `items` 1511, `strayMask` 1533–1546, `resolve`'s `keep` 1400–1433)
- Test: `internal/config/headers_test.go` (new), `internal/config/mask_test.go` (seeds of `FuzzMask` only)

**Interfaces:**
- Consumes: `spec.KeepHeaders`, `spec.HeaderField`, `spec.MaskRefusal` (Task 2).
- Produces, unexported:

```go
// headersKey is the key under which Mask hides every value.
const headersKey = "headers"

// headerRest finds, in a comment's line (from its '#'), what R-D11 hides: what follows the word headers and its ':' or
// '=' (rule a), or the value of a lone pair whose name credentialName reports (rule b'). ok is false when the line has
// neither, or when the rest is blank or already the mask.
func headerRest(line string) (rest span, ok bool)

// credentialName is rule b' of R-D11: a token without '_' that holds a '-', or is Cookie, or is a redact.SecretName other
// than the bare "key"; ASCII case ignored.
func credentialName(name string) bool

// headerValue is one value scalar of an inputs entry's headers mapping.
type headerValue struct {
	name string     // the key's text
	n    *yaml.Node // the value scalar
}
// item gains: headers []headerValue // the scalar values, not !!binary, of the entry's headers mapping, in order
```

The shape of `headerRest`, in two rules:
- **rule a's word boundary:** `headers` is not preceded by a token character other than `'` and `#`, so `response_headers:` and `x-headers:` are not taken; an optional closing quote and blanks may stand before the `:` or `=`;
- **rule b's pair:** after the `#`s, blanks, an optional `- ` and an optional opening quote, the name runs over token characters to an optional closing quote and blanks; a `:` must be followed by a blank or the line's end (`X-Time:12` is no pair), a `=` need not be.

An aid, not a source: the round-2 reviewer ran this rule inside the real `mask.go` (the config, server, api and cmd suites unchanged, `FuzzMask` clean for 55 s with 240 header seeds, a header value that is a URL with a secret settling in one pass) and left that file at `.superpowers/sdd/m5d-aids/headerrest_integrated.go`. `.superpowers` is git-ignored, so the file is on this machine only and a worktree does not have it: read it from the main checkout.

- [ ] **Step 1: Write the failing tests.**

```go
func TestMaskHeaders(t *testing.T)
//   block form, flow form ({Authorization: Bearer SECRETVALUE}), quoted values, a value that is a number, a list or a mapping,
//   a key written HEADERS, an alias as the value: every value under the key reads xxxxx, the names read as written, a line
//   comment beside a value reads "# xxxxx", and url, program, pids and timeout_sec are untouched
//   Mask of the result is the result; a text without the key and without R-D11's comment lines is returned as the same slice
func TestMaskHeaderComments(t *testing.T)
//   hidden (the mask after the ':' or '='):
//     "#     headers: {Authorization: Bearer SECRETVALUE}"   → "#     headers: xxxxx"
//     "#       Authorization: Bearer SECRETVALUE"            → "#       Authorization: xxxxx"
//     "#     - Cookie: sid=SECRETVALUE", "#  'X-Custom': SECRETVALUE", "# X-Api-Key: SECRETVALUE",
//     "# x-auth-token = SECRETVALUE", "## Token: SECRETVALUE", "# password: SECRETVALUE"
//     "#   Authorization: Bearer http://u:SECRETVALUE@h/x"   (a URL in the value: the line settles, to the mask)
//     "#   X-Url: rtsp://u:p wSECRETVALUE@cam/s"             (a secret with a space: nothing of it is left)
//   unchanged:
//     "#     headers:", "# Authorization: xxxxx", "# see the Authorization header: it is required" (the name is not the
//     line's first word), "# tls_key: /etc/key.pem", "# srt-passphrase", "# key: value", "# response_headers: none",
//     "# X-Time:12" (no blank after the ':'), "# listen: :8080"
//   the cost, pinned so that a change of it is seen: "# Custom: SECRETVALUE" and "# Accept: SECRETVALUE" are shown
//   bytes that are not UTF-8 before, inside and after the name ("# \xffX-A\xc3: v", "# \xc4\xb0-Key: v"): no panic, and
//   the span replaced is the value's
//   every hidden row: commentLine of the result is the result (one pass settles); and the row placed in a config as a head
//   comment, a line comment, a foot comment and a comment the parser drops: Mask's output holds no "SECRETVALUE" and
//   Mask of it is itself
//   the commented-out block of the README's example, URL line included, shows neither its password nor its header
func TestUnmaskConfigHeaders(t *testing.T)
//   Unmask(Mask(stored), stored) is stored, byte for byte, for a config with two streams with headers
//   sent with one header value typed and the other left as the mask: the typed one is stored, the other kept, and the entry's
//   url, masked too, resolves in the same write
//   refused, with `streams[0] (cam): inputs[0].headers["Authorization"]: …` in entryRef's form: the mask with the entry's url
//   changed; with the entry copied under another name; under a name the stored input lacks; in an inputs list longer than
//   maxList
//   still stray, refused as `inputs[0]`: the mask as a header's *name*; the mask as the whole headers value (a scalar); the
//   mask under any other key of the entry; a masked URL token as a header's value
func TestHeadersYAMLScalars(t *testing.T)
//   Parse: a value written 123 is the text "123"; a value written 0123 or 1e3 is refused by the number rule ("quote it if it is
//   text"); a null value is refused by Validate (empty); two names equal but for case are refused; pids: [0x100] is refused
//   by the number rule
// FuzzMask: seeds with a headers block, a flow mapping, and each hidden line of TestMaskHeaderComments,
//   the planted secret as the header's value
```

- [ ] **Step 2: Run** `go test -count=1 -run 'MaskHeaders|MaskHeaderComments|UnmaskConfigHeaders|HeadersYAMLScalars' ./internal/config/`. Expect failures.
- [ ] **Step 3: Implement.**
  - `node`: for a mapping pair whose key is `headersKey` as `passKey` reads a key (any case, behind an alias, in base64): when the value, after its aliases, is a mapping, `under` runs on each of its values and the line comment of each name is hidden; otherwise `under` runs on the value whole. The names are then walked as every scalar is.
  - `commentLine`: `headerRest` is applied in the loop where `maskPassText` is, replacing the rest by `" " + redact.Mask`. The early returns of `comment` and `commentLine` (no `://` and no `_`) also let a line through when `headerRest` finds something in it; that test reads the line once. `rawClean` (860) and `patch` (1100) need no change: each judges a comment's line by `commentLine`. Names are folded byte by byte over ASCII, never with `strings.ToLower` (R-D11).
  - `strayMask` (1533): the value scalars of the entry's `headers` mapping, the ones `item.headers` lists, are exempt when they are the bare mask, as the `url` scalar is. Everything else stays stray: a header's name, a `headers` value that is not a mapping, a masked URL token in a header's value, and the mask under any other key.
  - `keep` builds `[]spec.Input` of the resolved URLs and the `item.headers` values, for the sent and the stored entries, calls `spec.KeepHeaders`, sets each resolved scalar (a `change`), and refuses each `bad` with `spec.HeaderField`. In the branch over `maxList` every header value that is the mask is refused.
  - Every existing row passes unchanged. If one does not, stop and report the row; do not edit it.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/config/ ./internal/server/`, then `GOMAXPROCS=2 go test -run '^$' -fuzz FuzzMask -fuzztime 30s ./internal/config/` three times. Expect a pass and no new crasher.
- [ ] **Step 5: Commit** `feat(config): header values are masked and resolved, in the text and in its comments`

---

### Task 7: Selection in the TS readers

**Files:**
- Modify: `internal/ingest/tsreader.go` (`newTSReader` 70, `openTS` 105), `internal/ingest/udp.go` (145), `internal/ingest/srt.go` (69, 225, `retire` 305–306), `internal/ingest/file.go` (60, `Stats` 147–153), `internal/ingest/httpts.go` (192), `internal/ingest/hls.go` (`startRun` 807–835, `endRun` 933–934)
- Test: `internal/ingest/select_test.go` (new, package `ingest_test`: it imports `pipeline`, which imports `ingest`, so an in-package test would be an import cycle); `file_test.go:402`, `:438` and `minor_internal_test.go:45` gain the argument `selection{}`

**Interfaces:**
- Consumes: `ts.DemuxOptions.Program`, `PIDs` and `*mpegts.ProgramError` (Task 1); `parsed.selection()` (Task 3); `pipeline.Options.Sources` (Task 4), in `TestProgramThroughPipeline`; Task 5's `hls.go` and `httpts.go`.
- Produces:

```go
func newTSReader(rc io.ReadCloser, now func() time.Time, spec Spec, cache *media.ConfigCache, dec *mpegts.TimeDecoder, sel selection) (*tsReader, error)
func openTS(ctx context.Context, rc io.ReadCloser, now func() time.Time, spec Spec, cache *media.ConfigCache, sel selection) (*tsReader, error)
// NewTSReader(rc, now) is unchanged: no selection.
```

- [ ] **Step 1: Write the failing tests.** `want(n)` is the frames of the fixture that made program `n` (`h264_aac.ts` for 101, `h264_640_tone.ts` for 202), demuxed alone; "equal" is the count per kind and each frame's payload, in order.

```go
func TestProgramEveryTSInput(t *testing.T)
//   mpts_2prog.ts, Program 202, through: a file; file with loop=1 (two passes); UDP (sent in 1316-byte datagrams to
//   127.0.0.1:0's port); an SRT caller against a gosrt listener; an SRT listener input; HTTP-TS from httptest; HLS with the
//   file cut at PAT boundaries into 3 TS segments, EXT-X-ENDLIST. Each reads frames equal to want(202); with Program 101,
//   want(101); with no Program, want(101)
func TestPIDsEveryTSInput(t *testing.T)
//   the same seven, PIDs {program 101's video PID}: Kinds() is {video}, no audio frame is read, and Stats() has pids_absent 0;
//   PIDs {0, 4096, the video PID}: pids_absent is 2; without PIDs, Stats() has no such key
//   pids_absent is a gauge, not a count: it is still 2 after the file's second pass (loop=1), after the SRT listener's second
//   connection and after the HLS reader's second run (a playlist with a discontinuity), where a summed stat would read 4
func TestProgramAbsentFailsInput(t *testing.T)
//   Program 7 on the file and on UDP: OpenInput fails well within the context's 5 s; errors.As finds *mpegts.ProgramError; the
//   text holds "program 7 is not in the PAT (it lists 101, 202)"
func TestProgramGoneFailsRead(t *testing.T)
//   HTTP-TS whose body is an mpegts.Writer stream that switches from program 5 to program 6: Read returns the frames before the
//   switch, then an error that is a *ProgramError
func TestProgramHLSFMP4(t *testing.T)
//   an HLS playlist with EXT-X-MAP and Program 2: OpenInput fails with "program and pids need MPEG-TS segments"; a playlist
//   whose second run has a map: Read fails with it after the first run's frames; without Program both play as at HEAD
func TestProgramThroughPipeline(t *testing.T)
//   a pipeline with neither Open nor OpenInput set and Sources [{URL: mpts_2prog.ts, Program: 202}]: the hub holds want(202)'s
//   frames (640 wide, the tone's audio), none of program 101's
func TestProgramHLSRendition(t *testing.T) // a variant with a separate audio rendition and Program set on a single-program variant: the rendition's audio is still read (R-D3)
```

- [ ] **Step 2: Run** `go test -count=1 -run 'ProgramEvery|PIDsEvery|ProgramAbsent|ProgramGone|ProgramThrough|ProgramHLS' ./internal/ingest/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.** `newTSReader` passes `sel` into `ts.DemuxOptions`; with PIDs in `sel`, `tsReader.Stats` gains `pids_absent`, the length of the demuxer's `AbsentPIDs()` at the last snapshot (R-D7). It is a gauge of the current reader. Three wrappers sum the stats of the readers they retired: `fileReader.Stats` adds `r.done` (`file.go:147–153`), `srtListener.retire` sums into `doneStat` (`srt.go:305–306`) and `hlsSource.endRun` sums into `done` (`hls.go:933–934`). None of them carries `pids_absent` into its retired totals: the key they report is the current reader's alone, and it is absent while there is none. Every `openTS` and `newTSReader` call passes `p.selection()` (the file reader and the SRT listener keep it in their struct, for later passes and connections); the HLS source passes it for the variant's runs and `selection{}` for an audio rendition's. In `startRun`, a segment with a map and a selection that is set returns `errors.New("program and pids need MPEG-TS segments")` before any fetch of the init segment. A `*ProgramError` needs no special path: it is a read error, and every reader already ends on one.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/ingest/`. Expect a pass; the three edited call sites are the only change to an existing test.
- [ ] **Step 5: Commit** `feat(ingest): program and pids on every MPEG-TS input`

---

### Task 8: `stream`, options from the spec to the pipeline

**Files:**
- Modify: `internal/stream/env.go` (`Check` 146–154, `inputsOf` 322), `internal/stream/generation.go` (236–257), `internal/stream/live.go` (`applyLive` 108–129), `internal/stream/supervisor.go` (the spec copy, 149–152)
- Test: `internal/stream/options_test.go` (new)

**Interfaces:**
- Consumes: `spec.Input` (Task 2), `ingest.Input`, `ingest.NewHeaders`, `ingest.ParseInput` (Task 3), `pipeline.Options.Sources`, `Pipeline.SetSources` (Task 4).
- Produces, unexported: `func sourcesOf(sp spec.Stream) []ingest.Input` (`TimeoutSec` seconds as `Timeout`; `PIDs` copied; `Headers` through `ingest.NewHeaders`, which copies).

- [ ] **Step 1: Write the failing tests,** with the supervisor helpers of `helpers_test.go` and `live_test.go`.

```go
func TestCheckInputOptions(t *testing.T)
//   program on rtsp://, pids on copy://, headers on udp://: Check fails with "stream: check: inputs[0]: ingest: parse …" and
//   ingest's text; each accepted on its own schemes; an input without options: the errors of HEAD, text for text
func TestSourcesOf(t *testing.T)
//   every field carried; timeout_sec 30 is 30 s; changing the spec's map or pids afterwards changes neither the result nor
//   the supervisor's own copy of the spec (supervisor.go:152 copies both per input)
func TestSupervisorOptionEdit(t *testing.T)
//   a running stream; an edit that changes only inputs[0].program: the outcome is live; the pipeline's Sources() show it; the
//   generation is the same one (no rebuild); the reader was reopened once. The same for pids and headers. For timeout_sec the
//   outcome is live, Sources() show it, and the reader is the same one (R-D13)
//   an edit that writes an empty pids list and an empty headers map where there was none: ChangeNone, nothing called
//   with the setInputs seam set, an option-only edit still calls it, with the URLs
//   an input with pids [0, its video PID] that becomes active: one debug line "stream: listed pids absent from the PMT" with
//   input and count 1, and none for an input whose pids are all present. The env.Open fake sees no option, so the row's
//   fake reader returns the key itself: Stats() is {"pids_absent": 1}, and {"pids_absent": 0} for the second input
func TestStatusHidesHeaders(t *testing.T)
//   a stream whose input has Authorization: "Bearer SECRETVALUE" and fails with 401: the Status JSON, the log and
//   the stream's metrics text hold no "SECRETVALUE"; Status.Inputs is the redacted URL
```

- [ ] **Step 2: Run** `go test -count=1 -run 'CheckInputOptions|SourcesOf|SupervisorOptionEdit|StatusHidesHeaders' ./internal/stream/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.** `Check` calls `ingest.ParseInput` on the input's `sourcesOf` form where it called `ingest.Parse(in.URL)`. The generation's `pipeline.Options` sets `Sources: sourcesOf(sp)` in place of `Inputs`; `Open: s.env.Open` and the test `Parse` stay. `applyLive`'s step 3 runs when the old and new sources differ by `slices.EqualFunc` with `ingest.Input.Equal`, and calls `g.pipe.SetSources(g.ctx, sources)`; the `setInputs` seam, when set, is called with the URLs as today. `inputsOf` stays for the status. The spec copy at `supervisor.go:152` copies each input's `PIDs` and `Headers`. On `EventActive`, when the pipeline's `Stats().Input` holds `pids_absent` over 0, the supervisor writes the debug line of R-D7 (the count and the input's index, no PID list and no URL). `Stats()` is never called under `s.mu`: it takes the pipeline's lock and the reader's.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/stream/ ./internal/server/`. Expect a pass, every existing test unchanged.
- [ ] **Step 5: Commit** `feat(stream): input options reach the pipeline, and an option edit is live`

---

### Task 9: The e2e scenarios, and CI

**Files:**
- Create: `internal/e2e/m5d_test.go`
- Modify: `.github/workflows/ci.yml` (`E2E_TESTS`, 241, and the job's comment)

**Interfaces:**
- Consumes: the harness of `m5a_test.go` (`m5aServer`, `m5aDebugServer`'s twin `m5c2aDebugServer`, `put`, `status`, `running`, `scrape`, `configText`, `putConfigRaw`, `m5aUntil`, `tap`), `m2a_test.go` (`freeUDPPort`, `waitBound`, `sendTS`, `demuxCounts`), `m5c2b_test.go` (`m5c2bExecFor`, `m5c2bConform`), `testpeer`.

- [ ] **Step 1: Write the scenarios.**

```go
// TestM5dProgram: a server; stream "p202" reads udp://127.0.0.1:<port> with program 202 and "p101" another port with 101.
// mpts_2prog.ts is sent to both ports once (sendTS; if its PCR pacing misreads two PCR PIDs, a local sender paces by the
// chosen program's PCR PID). Each stream's hub recorder holds exactly the frames of that program (count per kind and
// payload, video and audio, against the source fixture demuxed alone), each once. A third stream has two inputs: the
// fixture's port with program 7, and a file. Its input 0 never becomes active and last_error holds "input 0: " and
// "program 7 is not in the PAT (it lists 101, 202)"; the stream itself is live on input 1, the file.
func TestM5dProgram(t *testing.T)
// TestM5dPIDs: the fixture over UDP with program 101 and pids [its video PID]: the status lists one video track and no
// audio, the hub holds no audio frame, and the stream's HLS passes conform. A live edit to pids [video, audio] is applied
// "live" and audio frames arrive after the fixture is sent again.
func TestM5dPIDs(t *testing.T)
// TestM5dFFmpeg (a peer row; the host's ffmpeg 8, ffmpeg 6.1 in make test-ci-peers, apt's on arm64): ffmpeg sends the Peers
// section's two-program feed over UDP for 12 s. With program 202 the stream goes live with a 640-wide video track and mono audio;
// with program 101, with the other clip's width and channels; conform reads each stream's HLS without a violation. The ffmpeg run has a 30 s
// deadline and is killed by group.
func TestM5dFFmpeg(t *testing.T)
// TestM5dHeaders: a debug-level server with stream "src" (a file, HLS and HTTP-TS on). The header origin of the Peers
// section fronts it; the proxy removes Authorization before it forwards, so the server's own outputs never see it. Stream "hls" pulls <origin>/live/src/hls/index.m3u8 (the path m.url gives) and "ts" the HTTP-TS route,
// each with headers {Authorization: "Bearer M5D-SECRET-1"}; a third pulls without the header.
//   - "hls" and "ts" become live and conform passes; the origin saw the header on every request, playlists and segments;
//   - the third stays down with "status 401 Unauthorized" in last_error.
func TestM5dHeaders(t *testing.T)
// TestM5dWriteOnly: on the server of TestM5dHeaders' shape.
//   - GET /api/v1/streams/hls as viewer and as editor shows headers {"Authorization": "xxxxx"};
//   - PUT of that body changes nothing ("unchanged") and the pull goes on; PUT with outputs changed keeps the header (the
//     origin still sees it after the edit);
//   - PUT with the mask and the url's path changed is 422 naming inputs[0].headers["Authorization"], and nothing is stored;
//   - PUT with a new value "Bearer M5D-SECRET-2", after the origin is told to require it, is "live" and plays;
//   - GET /api/v1/config shows the mask; the text written back unchanged is accepted and the file still holds the real
//     value; the text with the entry's url edited and the mask kept is 422.
func TestM5dWriteOnly(t *testing.T)
// TestM5dNoHeaderLeak: after TestM5dWriteOnly's steps, and with one more stream whose header is wrong (401 forever) and one
// commented-out input with a headers block in the file (hand edit, then reload): neither secret, nor "Bearer M5D", is in the
// log, in /metrics, in any GET of /api/v1/streams, /api/v1/streams/<name>, any status, or /api/v1/config. The config file
// holds them, and only it.
func TestM5dNoHeaderLeak(t *testing.T)
// TestM5dTimeout: a TCP listener that accepts and never answers. Stream "slow" has inputs [http://<it>/x.ts with
// timeout_sec: 1, a file]; "dflt" the same without timeout_sec. Both go live on the file at once: the supervisor always
// passes a layout, so every input opens together and the first to deliver is active. Within 3 s "slow" has
// "input 0: " and "start timeout (1s)" in last_error; at that moment "dflt" has no input-0 error, and it has one with
// "(10s)" by 12 s. A live edit of "slow" to timeout_sec: 2 is applied "live", its file input keeps its session (no epoch
// change), and input 0's next failure says "(2s)".
func TestM5dTimeout(t *testing.T)
// TestM5dFrozen: a stream with a bare input, and the same stream written with program: 0, pids: [], headers: {} and
// timeout_sec: 0: the second PUT is "unchanged", the ETag is the same, and GET shows no new key.
func TestM5dFrozen(t *testing.T)
```

- [ ] **Step 2: Run** `go test -race -count=1 -run 'TestM5d' ./internal/e2e/` on the host and `make test-ci-peers ARGS='-run TestM5d ./internal/e2e/'`. Expect a pass on ffmpeg 8 and 6.1. Then `go test -race -count=1 -run 'TestM5a|TestM5b1|TestM5c2a|TestM2a' ./internal/e2e/`: the earlier input and secret scenarios pass unchanged.
- [ ] **Step 3: CI.** Add `TestM5dFFmpeg` to `E2E_TESTS`, and one sentence to the job's comment: M5d's ffmpeg scenario (about 15 s, ffmpeg only) runs here so that apt's ffmpeg on arm64 is the two-program source; the other M5d scenarios run in the test job.
- [ ] **Step 4: Commit** `test(e2e): the M5d scenarios`

---

### Task 10: Docs

**Files:**
- Modify: `docs/REBUILD_PLAN.md`, `README.md`, `SECURITY.md`, `cmd/openstreamer/openstreamer.example.yaml`, `CLAUDE.md`, and this plan's Peers and Hand-over sections

- [ ] **Step 1: `docs/REBUILD_PLAN.md`.**
  - The M5d row (856): linked to this plan, "done", with R-D1's exit criterion in one sentence and the tests that prove it. "Rewrite the PAT" goes: v2 selects in the demuxer (R-D4).
  - A section for M5d in the style of M5c2a's: the rulings by number in one paragraph, the Peers table with Task 1's ffmpeg 6.1 result, "Out of M5d", and "Facts the code settled" (what the tasks' reviews turned up).
  - §3 where the demuxer and the inputs are described: the program and PID selection, `ingest.Input`, the per-input start limit.
  - Backlog: the rows of "Out of M5d", and an "M5d deferred minors" list from the task reviews.
- [ ] **Step 2: `README.md`.** A subsection "Input options" where the config file's streams are described:
  - the four fields, their ranges, and the schemes each applies to;
  - an MPTS example (`udp://239.0.0.1:5000` with `program: 202`, then with `pids`), saying that an absent program fails the input with the programs the PAT lists, that `pids` names elementary streams in decimal (`256`, not `0x100`), PSI PIDs being harmless, and that a listed PID the PMT lacks is counted (`pids_absent`) and logged at debug;
  - a headers example (an HLS URL with `Authorization`), saying that values are write-only, that they go to the URL's host and port only (and to `https` on 443 from `http` on 80), and which names are refused;
  - `timeout_sec`, saying that it is the input's start limit, that it can lengthen and never shortens a reader's own connect and request timeouts, that during a failover search the next input waits for it, and that editing it alone does not reconnect.
  - In "Secrets" (314): header values join the write-only list, with R-D10's same-URL rule and R-D11's comment rule and its limit.
- [ ] **Step 3: `SECURITY.md`.** One paragraph: request headers are stored in the config file in clear, as URL credentials are; shown masked to every role; resolved only against the input with the same URL; sent only to that URL's host and port and never downgraded to `http`; a commented-out header in the config is masked by R-D11's rule, whose limit (a one-word name such as `Custom`) is stated.
- [ ] **Step 4: Example config.** Under `cam1`'s inputs, commented: a second input `udp://239.0.0.1:5000` with `program` and `pids`, and an `https://…/live.m3u8` input with `headers` (a placeholder value) and `timeout_sec`, each with one line of comment.
- [ ] **Step 5: `CLAUDE.md`.** Line 35's `inputs` gains "(`url`, `program`, `pids`, `headers`, `timeout_sec`)" and one sentence: header values are write-only and resolved by `spec.KeepHeaders`. Line 51's `Pipeline.SetInputs` becomes `SetSources`, "matched by the whole input". Keep the length within five lines of the current one.
- [ ] **Step 6: This plan.** Fill the Peers table's ffmpeg 6.1 row from Task 1's report and the Hand-over's "Measured" line.
- [ ] **Step 7: Run** `go test -count=1 ./internal/config/ ./cmd/openstreamer/` (the example config still parses, and `config.Mask` of it shows no placeholder header value). Do not run the gate: the controller runs it after the final review.
- [ ] **Step 8: Commit** `docs: M5d is done`

---

## Hand-over: M6

M6 (DVR and timeshift, auto-publish, templates, sessions and tokens, webhooks) starts from these facts.

- **An input is `spec.Input` in a document and `ingest.Input` at run time.** A template that fills a stream's inputs fills all five fields; `headers` are secrets, so a template that holds them is masked and resolved as a stream is, and `spec.KeepHeaders` is the one resolver.
- **A mask resolves against the same URL only.** A template whose URL is built per stream (a prefix plus a name) changes the URL, so a header written as the mask in the template's instance resolves against nothing: M6 resolves a template's masks against the stored template, before instantiation.
- **An auto-published stream** comes from an RTMP push. None of `program`, `pids` and `headers` applies to it (`ParseInput` refuses them on `rtmp`); `timeout_sec` does.
- **Webhooks and session records must never carry an input's headers.** `ingest.Headers` is opaque: nothing that prints or marshals a value holding one can reach a header. A `spec.Stream` holds them as a plain map, so a webhook body is built from `Redacted()`.
- **The hub sees one program.** DVR, timeshift and every packager get frames of the selected program and the kept streams only; nothing downstream knows an input was an MPTS.
- **`Pipeline.SetSources` is the input edit;** `SetInputs` remains as its short form. An input is matched by `ingest.Input.SameSource`; a `timeout_sec` edit alone keeps the reader. `SetInputs` on inputs with options strips them.
- **An absent program is an error of the input,** `*mpegts.ProgramError`, with the programs the PAT lists; the status does not list a source's programs otherwise. The console (M6b) can only show them from `last_error`.
- **Left open, in the Backlog:** headers for a second host; `program` by service name; `program` and `pids` on an HLS audio rendition; per-input stall and retry limits; commented-out headers whose name is one plain word.
- **Measured:** P1 and P2 on ffmpeg 8.0.1, and P1 on ffmpeg 6.1.1 (Task 1, the Peers table): the same programs and PIDs on both, so a live ffmpeg feed's PIDs do not differ between CI and the host.
