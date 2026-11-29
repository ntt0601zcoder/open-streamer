# M5d: Input Options Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** An input gains four optional fields beside `url`: `program` (one program of a multi-program TS), `pids` (an allowlist of that program's elementary streams), `headers` (HTTP request headers, write-only) and `timeout_sec` (the input's own start budget); with none set nothing changes.

**Architecture:**
- **Selection is in the demuxer, not before it.** `pkg/mpegts.Demux` takes the program number and the PID allowlist: it follows the chosen program's PMT and assembles PES only for the kept streams. Every TS reader (UDP, SRT, HTTP-TS, HLS with TS segments, file) reaches it through `internal/ts` and `tsreader.go`, so one change covers all five.
- **An input is `ingest.Input`,** the URL and its options, from the spec to the reader. `pipeline` carries it (`Options.Sources`, `SetSources`) and matches inputs by the whole value, so an option edit is M5b1's in-place input replacement.
- **Headers are added by a `RoundTripper`** on the reader's own client, per hop, to the input URL's host only. They are masked and resolved by M5c2a's model: `spec.Redacted`/`Unmask` and `config.Mask`/`Unmask`.
- **`timeout_sec` is the pipeline's start limit for that input** and each reader's own connect and request budget.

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
- **R-D7 (`pids`).** An allowlist of *elementary-stream* PIDs of the selected program (the first program when `program` is unset). PSI is always read. A listed PID that is not an elementary stream of the program's current PMT (the PAT's 0, the PMT's own, a PCR-only PID, another program's) selects nothing and is no error, so a v1 list, which had to name the PAT and PMT PIDs, still works. 0–8191, no repeats, at most 32.
  - *Why not v1's raw PID filter:* it existed to cut packets out of a forwarded TS, and to read a source whose PSI was broken. v2 needs the PMT for the stream types, so a source without a usable PMT has no tracks whatever is listed.
  - *No listed PID in the PMT:* at open, `ts: demux: no supported track among the listed pids`; after a later PMT, no frames, and the stall rule fails the input.
  - *Slots:* the first PMT fixes one slot per kind and ordinal among the kept streams, so `pids: [audio 2]` makes that audio ordinal 0.
  - *If wrong:* a raw filter is R-D4's wrapper; this allowlist stays as the ES selection.
- **R-D8 (`headers`: where and to whom).** `http` and `https` inputs only; refused elsewhere, as R-D3. They are set on every request the reader makes for that input (the first GET, playlists, segments, init segments, redirects) **whose host is the input URL's host** (the hostname, ASCII case ignored; any port), and never on an `http` request when the input URL is `https`. Anything else gets the request without them.
  - *Why:* Go forwards every header but `Authorization` and `Cookie` across a redirect to another host, and v1 sent the headers to whatever host a playlist named. A playlist, or a redirect, must not be able to send a stored secret to a host the operator never wrote.
  - *Cost:* an origin whose segments live on another host and need the same header does not play. Backlog: a per-input list of further hosts.
  - *If wrong:* the rule is one function, `sendsTo`.
- **R-D9 (`headers`: grammar and caps).** At most 16 per input.
  - A name is 1–64 bytes of RFC 9110 `tchar`; two names equal but for ASCII case are a repeat.
  - Forbidden names, in any case: `Host`, `Content-Length`, `Transfer-Encoding`, `Connection`, `Keep-Alive`, `Proxy-Connection`, `Proxy-Authorization`, `Upgrade`, `TE`, `Trailer`, `Expect`, `Range`, `Accept-Encoding`, and every name that starts with `If-`. They are framing and hop-by-hop headers, or ones the reader sets itself (`Range`) or relies on (`Accept-Encoding`: Go's transparent gzip; a conditional request would answer 304).
  - A value is 1–2048 bytes, each `0x21`–`0x7E`, a space or a tab, and neither starts nor ends with a space or a tab. No CR, LF, NUL or byte over `0x7E`.
  - Names go on the wire in canonical form (`textproto.CanonicalMIMEHeaderKey`).
  - No error quotes a value; a name may be quoted.
  - *If wrong:* obs-text (`0x80`–`0xFF`) is one range in `headerValue`.
- **R-D10 (`headers`: write-only).** Every value is a write-only secret; names are shown in the clear. No name is exempt: `Accept` and `User-Agent` are masked too.
  - `Redacted` shows `xxxxx` for every value. `Validate` refuses a value that is the mask.
  - **Resolution, R-T4 extended.** A value equal to the mask, in sent input `i` under name `N`, stands for a stored header only of a stored input **with the same URL** (the sent URL after `KeepSecrets` resolved it, compared as text). The candidates are the stored inputs with that URL that hold `N` (ASCII case ignored). Stored input `i`, when a candidate, gives the value; otherwise the candidates' one distinct value does; otherwise the mask is refused with `inputs[i].headers["N"]: ` and `MaskRefusal`'s text.
  - *Why the same URL:* an editor is never shown a header. If the mask survived a change of URL, an editor could point the input at a host of their own and receive the stored secret.
  - *Cost:* an edit of the URL's path or query means retyping the headers.
  - `config.Mask` hides every scalar under a `headers` key, the names of its mapping excepted, and `config.Unmask` resolves by the same function (`spec.KeepHeaders`).
  - *If wrong:* the rule is `KeepHeaders`; loosening it to "the same host" is one comparison.
- **R-D11 (`headers`: comments in the config).** In a comment's line `config.Mask` also hides: (a) what follows the key `headers` and its `:` or `=`, as it does for `srt_passphrase`; (b) the value of a line that is one `name: value` pair whose name is a credential header's: `Authorization`, `Proxy-Authorization` or `Cookie`, or a name that holds a `-` and that `redact.SecretName` reports (`X-Api-Key`, `X-Auth-Token`). Both rules are per line, as `commentLine` is.
  - *Why:* an operator comments an input out, headers included; the URL's line is already redacted.
  - *Cost:* a commented-out header with another name (`Token: …`, `X-Custom: …`) is shown. Backlog.
  - *If wrong:* the rules are one function, `headerRest`; without it the node rule of R-D10 stands alone.
- **R-D12 (`timeout_sec`).** 1–300; absent or 0 keeps today's limits. It is allowed on every scheme. When set, for that input:
  - the pipeline's start limit (open until the first frame) is `timeout_sec` in place of `StartTimeout`'s 10 s, everywhere that limit is used: the attempt's deadline, a waiting attempt's renewed deadline, the failure's text, and input 0's claim on the layout;
  - each reader's own open budgets are `timeout_sec`: HTTP dial, TLS handshake and response header (10 s today; for the reader's whole life, so an HLS playlist reload and a segment's response header too), RTSP `Config.Timeout` (10 s), RTMP `HandshakeTimeout` and `CommandTimeout` (5 s and 10 s), and an SRT caller's `ConnectionTimeout` (3 s).
  - It does not touch the stall limit, the retry backoff or the fail-back hold.
  - *Failover:* while the active input has failed, the others are tried one at a time, so an input with `timeout_sec: 300` can hold the search for 300 s. That is what the operator asked for; the README says so.
  - *If wrong:* the reader budgets and the start limit split into two fields.
- **R-D13 (live edits).** `spec.Diff` already puts any difference in `inputs` in `ChangeLive`. The supervisor compares inputs whole, not by URL, and the pipeline matches by `ingest.Input.Equal`: an input whose URL stays and whose options change is an input that goes and one that comes. Its reader is closed and reopened; when it was active the hub changes epoch once, when its successor delivers.
  - *Cost:* a change of `timeout_sec` alone reconnects that input. Backlog.
- **R-D14 (no leak by construction).** `ingest.Input` formats as `Input(<redacted URL>, 2 headers)` under every verb and as a slog value. The pipeline's `Inputs()`, events and stats carry URLs only. A status shows `inputs` as redacted URLs, as at HEAD. No metric has a header in a label. The fields are in the stream document and the config, nowhere else.
- **R-D15 (API).** The OpenAPI `Input` schema gains the four properties; no route, status code or other schema changes. `GET` shows header values masked; `PUT` with a mask resolves by R-D10 or answers 422 `invalid_config`, as a masked URL does.
- **R-D16 (fixture).** One committed fixture, `testdata/fixtures/mpts_2prog.ts`, written by `gen.sh` with the host's ffmpeg 8 from `h264_aac.ts` (program 101) and `h264_aac_640.ts` (program 202). PAT cases that ffmpeg cannot write (several sections, a version change, a program that goes) are built in the tests with the packet builders `pkg/mpegts`'s and `internal/ts`'s tests already have.

## Peers

Measured on 2026-11-29 with ffmpeg 8.0.1 (host):

| # | Question | Result |
|---|---|---|
| P1 | Does `-program` write several programs? | Yes. `ffmpeg -i a.ts -i b.ts -map 0:v -map 0:a -map 1:v -map 1:a -c copy -program program_num=101:title=one:st=0:st=1 -program program_num=202:title=two:st=2:st=3 -f mpegts out.ts` gives programs 101 and 202, PMT PIDs 4096 and 4097, streams 0x100/0x101 and 0x102/0x103 (`ffprobe -show_entries program=program_num,pmt_pid:stream=id,codec_name`) |
| P2 | `-mpegts_service_id` | Sets the first service's ID only; `program_num=` is what numbers each program. The tests use `program_num=` |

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
| An edit of `timeout_sec` without a reconnect | Backlog (R-D13) |
| A commented-out header whose name is not a credential's | Backlog (R-D11) |
| The programs a source lists, in the status | Backlog; today they are in `last_error` when the chosen one is absent |
| `osdev` flags for the four fields | Not planned |
| Skipping certificate verification for an `https` input (v1's `insecure_tls`) | Not in the M5d row; Backlog |

## Global Constraints

- **Libraries:** stdlib, plus the approved dependencies already in `go.mod`: mp4ff, pion/rtp, pion/sdp, datarhei/gosrt, testify, go-astiav, protowire, go.yaml.in/yaml/v3. No new module; `go mod tidy` changes nothing. Never bluenviron or lal, and never another product's code, v1's included: v1 is a reference for behaviour only.
- **Frozen behaviour:** with none of `program`, `pids`, `headers` and `timeout_sec` set on any input, the server reads, serves, logs and reports exactly what it does at HEAD 169270f, and every existing test passes unchanged. The intended exceptions:
  1. the OpenAPI document's `Input` schema has four more properties;
  2. `spec.Input` holds a slice and a map, so it no longer compares with `==`; a test helper that must set every field (`full()` in `spec_test.go`) gains the four;
  3. `newTSReader` and `openTS` take one more argument: `file_test.go:402` and `:438` and `minor_internal_test.go:45` pass `selection{}`;
  4. `config.Mask` shows the mask for every scalar under a `headers` key, and for the comment lines of R-D11: a config that already had such a key or such a comment is shown differently. `FuzzMask` gains seeds;
  5. `pipeline.Options` gains `Sources` and `OpenInput`, and `SetInputs` is `SetSources` of bare URLs; `mpegts.DemuxOptions` and `ts.DemuxOptions` gain `Program` and `PIDs`;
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

1. **A header that follows a request to another host.** A redirect to another host; a playlist whose segments, key or init segment are on another host; the same host over `http` when the input was `https`; the host in another case or on another port. The header goes to the input's host only, and the pull fails with the origin's status rather than leak. *Pinned by Task 5's `TestHeaderHosts` and `TestHeadersRedirect`.*
2. **An editor who cannot see a header.** The mask written back with the URL changed, with the URL's host changed and the path kept, on another input of the stream, on a new stream of another name, under a name the stored input lacks, and through the config editor with the entry moved or copied: refused each time, and nothing is stored. *Pinned by Task 2's `TestKeepHeaders` and `TestUnmaskHeaders`, Task 6's `TestUnmaskConfigHeaders`, and Task 9's `TestM5dWriteOnly`.*
3. **A real MPTS.** A program 0 entry (the NIT); a PAT of several sections with the program in the last; a PAT version that moves the PMT PID; the program dropped by a new version; two programs that share a PID; other programs' packets with continuity gaps; a `pids` list that names PSI PIDs or PIDs of another program. The chosen program plays, the gaps of other programs count nothing, and an absent program fails with a text that names what the PAT lists. *Pinned by Task 1's `TestDemuxProgram*` and `TestDemuxPIDs*`.*
4. **A value that leaks sideways.** A commented-out `headers` block in the config; `%v`, `%+v`, `%#v` and slog of an `ingest.Input`; the error of a 401, of a refused value and of a failed redirect; the status, `/metrics` and the debug log while the pull plays and while it fails. *Pinned by Task 3's `TestInputHidden`, Task 5's `TestHeaderErrorsQuoteNothing`, Task 6's `TestMaskHeaderComments`, and Task 9's `TestM5dNoHeaderLeak`.*
5. **An edit that changes an option and not the URL.** On the active input, on an idle one, on one of two inputs with the same URL, and back again: exactly the changed input reopens, the others keep their readers and their backoff, the hub changes epoch at most once, and an edit that changes nothing reopens nothing (nil against empty `pids` and `headers` included). *Pinned by Task 4's `TestSetSourcesOptionOnly` and `TestSetSourcesSameURL`, and Task 8's `TestSupervisorOptionEdit`.*

---

## Execution waves

| Wave | Tasks | Why |
|---|---|---|
| 1 | 1 (`pkg/mpegts`, `internal/ts`, the fixture), 2 (`internal/spec`, `internal/api/openapi.json`), 3 (`internal/ingest/input.go`, `ingest.go`) | Disjoint files |
| 2 | 4 (`internal/pipeline`), 5 (`internal/ingest`: `httpts.go`, `hls.go`, `headers.go`, `rtsp.go`, `rtmp_pull.go`, `srt.go`'s config), 6 (`internal/config`) | 4 and 5 need Task 3; 6 needs Task 2. Disjoint files |
| 3 | 7 (`internal/ingest`: `tsreader.go`, `udp.go`, `srt.go`, `file.go`, and the TS call sites of `hls.go` and `httpts.go`), 8 (`internal/stream`) | 7 needs 1, 3 and 5 (it edits files 5 edited); 8 needs 2, 3 and 4. Disjoint packages |
| 4 | 9 (e2e, CI) | Needs all |
| 5 | 10 (docs) | Last |

Each task runs in its own worktree, branched from `rebuild` after the wave before it has merged. A fix to a merged task is a new commit, never an amend. The gate (after Task 10 and the final review, run by the controller): `make check`, `make covercheck` on a fresh `make cover`, `make test-pinned`, `make test-ci-peers`, `make test-transcode`, `GOOS=windows`, `darwin` and `linux go vet`, and `go mod tidy` with no change.

---

### Task 1: Program and PID selection in the demuxers

**Files:**
- Modify: `pkg/mpegts/demux.go` (`DemuxOptions` 52, `Demux` 92, `Next` 154, `onPAT` 249, `onPMT` 299), `pkg/mpegts/psi.go` (`longSection` 133, `parsePAT` 172)
- Modify: `internal/ts/demux.go` (`DemuxOptions` 69, `NewDemuxerWithOptions` 216, `Read` 503)
- Modify: `testdata/fixtures/gen.sh`, `testdata/fixtures/README.md`; Create: `testdata/fixtures/mpts_2prog.ts`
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

// internal/ts
type DemuxOptions struct {
	// … as today, and:
	Program uint16   // mpegts.DemuxOptions.Program
	PIDs    []uint16 // mpegts.DemuxOptions.PIDs
}
```

- [ ] **Step 1: The fixture.** Add to `gen.sh` the Peers table's P1 command over `h264_aac.ts` and `h264_aac_640.ts`, writing `mpts_2prog.ts`; run it with the host's ffmpeg 8; add one README row (programs 101 and 202, their PMT and stream PIDs as `ffprobe` prints them). Run P1's command and the `ffprobe` line in `osv2-ci-peers:m4a` too and put both results in the task report, for the Peers table.
- [ ] **Step 2: Write the failing tests.**

```go
// pkg/mpegts/demux_select_test.go, with demux_test.go's tsBuilder (psi, pes, raw)
func TestDemuxProgramSelects(t *testing.T)
//   PAT {0→NIT pid 16, 1→pid 100, 2→pid 200}; PMT 1 {256 h264}; PMT 2 {512 h264}; one PES on 256 and on 512.
//   Program 2: one PMT event (Program 2, PID 200, Streams {512}), one PES, PID 512. Program 0: the PMT of program 1 (HEAD).
func TestDemuxProgramLastSection(t *testing.T)   // a PAT of 2 sections, program 7 in section 1: selected, no error after section 0 alone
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
//   count nothing; a second PMT that differs only in 257's type is no event
func TestDemuxPIDsNone(t *testing.T)             // PIDs {999}: a PMT event with no stream
func TestDemuxSharedPID(t *testing.T)            // programs 1 and 2 both list PID 300: each selection gets its PES
func TestDemuxFixturePrograms(t *testing.T)      // mpts_2prog.ts: Program 101 and 202 give different PMT PIDs and stream PIDs; 0 gives 101's
func FuzzDemuxSelect(f *testing.F)               // (data, program uint16, pid uint16): never panics; a PES's PID is always in the last PMT event

// internal/ts/select_test.go
func TestDemuxerProgram(t *testing.T)
//   mpts_2prog.ts with Program 202, Remap: the frames equal, in count per kind and in payload, the frames of h264_aac_640.ts's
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
if v is not the version of the sections held: forget them
hold section k's entries
if section k lists N on PID p:
    if no program is selected, or p is not the selected PMT PID: selectProgram(N, p)
    return
if sections 0..l are all held and none lists N: fail(&ProgramError{…})
```

  - `fail` ends the pending PES in ascending PID order, as the end of input does, and keeps the error; `Next` returns the queued events and then the error, on every call, and reads no further.
  - `onPMT` drops, before `applyPMT`, every stream whose PID is not in `PIDs` when `PIDs` is not empty. Everything after (`equal`, `es`, `cc`) sees the kept streams only.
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
  - `validate`: after `checkURL`, `in.checkOptions()` with R-D3's range, R-D7's, R-D9's and R-D12's rules, in the order program, pids, headers (names sorted, so the first failure is stable), timeout. The grammar helpers are `headerName(s string) bool` (RFC 9110 `tchar`: `!#$%&'*+-.^_` and `` ` `` `|~`, digits, letters), `forbiddenHeader(s string) bool` and `headerValue(s string) bool`. Scheme rules are not here: they are `ingest.ParseInput`'s (Task 3).
  - `clone` copies each input's `PIDs` and `Headers`; `normal` makes an empty `PIDs` and an empty `Headers` nil.
  - `Redacted` masks every header value on the copy.
  - `Unmask`: after the input URLs resolve, `KeepHeaders` runs on the inputs with their resolved URLs; each `bad` becomes `MaskRefusal(HeaderField(i, name))`, after the URL refusals of the inputs and before the pushes'.
- [ ] **Step 4: `openapi.json`.** `Input` gains:
  - `program`: integer, 0–65535; what it selects, that it is for MPEG-TS inputs (udp, srt, http, https, file), and that an absent program fails the input;
  - `pids`: array of integers 0–8191, at most 32, unique; elementary streams of the selected program, PSI always read;
  - `headers`: object of strings, at most 16 properties; http and https inputs; sent to the URL's host only; the values are write-only, shown as `xxxxx`, and the mask written back keeps the stored value of the input with the same URL;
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
// Input is one input as a reader opens it: the URL and its options.
type Input struct {
	URL     string
	Program int               // the program of an MPEG-TS input; 0: the first of the PAT
	PIDs    []int             // the program's elementary-stream PIDs to keep; empty: all
	Headers map[string]string // of an http(s) input, sent to the URL's host
	Timeout time.Duration     // the start limit and the reader's own open budgets; 0: the defaults
}

// Equal reports whether in and o are the same input: the URL, the program and the timeout equal, the PIDs equal in
// order, the headers equal; nil and empty are equal.
func (in Input) Equal(o Input) bool

// Format, String and LogValue show the redacted URL and counts, never a header:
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
func TestInputEqual(t *testing.T)   // nil vs empty PIDs and Headers equal; PID order matters; one header value differs; Timeout differs
func TestInputHidden(t *testing.T)
//   in := Input{URL: "http://u:pw@h/x", Headers: {"Authorization": "Bearer SECRETVALUE"}}
//   fmt.Sprintf of %v, %+v, %#v, %s, %q, and of a struct and a slice holding in; slog (text and JSON handlers) of in as an
//   attr value: none holds "SECRETVALUE" or "pw"
func TestOpenInputIsOpen(t *testing.T) // OpenInput(Input{URL: file fixture}) reads the frames Open reads; Open's signature compiles as before
```

- [ ] **Step 2: Run** `go test -count=1 -run 'ParseInput|InputEqual|InputHidden|OpenInputIsOpen' ./internal/ingest/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.** `Open`'s body moves to `OpenInput`, which parses, applies `ParseInput`'s rules, stores `in` in `parsed`, and dispatches as today; `Open` calls it. No reader reads `parsed.in` yet. For a JSON slog handler, `LogValue` returns a group of the redacted URL and the counts, so the struct itself is never marshalled.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/ingest/`. Expect a pass, every existing test unchanged.
- [ ] **Step 5: Commit** `feat(ingest): an input is its URL and its options`

---

### Task 4: `pipeline`, inputs with options

**Files:**
- Modify: `internal/pipeline/pipeline.go` (`Options` 44, `New` 146, `Run` 229–247, the start limit at 429, 508 and 675, `start` 512–527), `internal/pipeline/setinputs.go`
- Test: `internal/pipeline/sources_test.go` (new)

**Interfaces:**
- Consumes: `ingest.Input`, `ingest.Input.Equal`, `ingest.OpenInput` (Task 3).
- Produces:

```go
type Options struct {
	Inputs []string // URLs by priority; the short form of Sources
	// Sources are the inputs with their options, by priority. When it is not empty it is used and Inputs is ignored.
	Sources []ingest.Input
	Open    func(ctx context.Context, url string) (ingest.Reader, error) // tests; with OpenInput nil it opens in.URL
	// OpenInput opens an input; nil means Open when that is set, else ingest.OpenInput with Env.
	OpenInput func(ctx context.Context, in ingest.Input) (ingest.Reader, error)
	// … the rest as today
}

// SetSources is SetInputs for inputs with options: an input is kept when it is Equal to an old one (duplicates in
// order), so an input whose options changed is closed and reopened. SetInputs(ctx, urls) is SetSources of bare URLs.
func (p *Pipeline) SetSources(ctx context.Context, inputs []ingest.Input) error

// Sources returns the inputs in force. Inputs still returns their URLs.
func (p *Pipeline) Sources() []ingest.Input
```

- [ ] **Step 1: Write the failing tests,** with the fake clock and readers of `failback_test.go` and `fake_test.go` (`timedSet`, `stepTo`, `startRun`).

```go
func TestSourcesStartLimit(t *testing.T)
//   two pull inputs that never deliver: input 0 with Timeout 3 s, input 1 without. At 3 s input 0 fails with
//   "pipeline: start: no frame within the start timeout (3s)"; input 1 at 10 s with "(10s)". With Timeout 30 s on input 0 it is
//   still open at 29 s
func TestSourcesLayoutClaim(t *testing.T)
//   no Layout; input 0 has Timeout 30 s and opens at 20 s; input 1 opens at once: input 1's frames wait, and the layout is
//   input 0's kinds
func TestSetSourcesOptionOnly(t *testing.T)
//   [A, B], A active. SetSources([A with Program 2, B]): A's reader is closed, opened once more with Program 2 (OpenInput saw
//   it), B's reader is the same one; one epoch change when the new A delivers. SetSources with the list in force (nil PIDs
//   against empty) opens and closes nothing. Changing B only leaves A's reader, the epoch and Stats().Switches as they were
func TestSetSourcesSameURL(t *testing.T)
//   [A{Program 1}, A{Program 2}] → [A{Program 2}, A{Program 1}]: both readers are kept, their order swapped, as with two URLs
func TestSourcesOpenInput(t *testing.T)
//   OpenInput set: it is called with the whole Input and Open is not. Only Open set: it gets in.URL. Neither: ingest.OpenInput
//   (a file fixture plays)
func TestInputsShortForm(t *testing.T) // Options.Inputs alone behaves as at HEAD; Sources() returns bare inputs; Inputs() the URLs
```

- [ ] **Step 2: Run** `go test -count=1 -run 'Sources|InputsShortForm' ./internal/pipeline/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.** The pipeline holds `[]ingest.Input` where it held `[]string`; `New` fills it from `Sources`, else from `Inputs`, and keeps `opt.Inputs` as its URLs. `Parse` is still called with the URL: no option changes `Passive`. One method, `limit(in int) time.Duration`, returns the input's `Timeout` when it is over 0 and `opt.StartTimeout` otherwise, and replaces `p.opt.StartTimeout` at lines 246 (input 0's), 429, 508 and 675. `setInputs` matches with `Equal` where it compared strings. Nothing else in `Run` changes.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/pipeline/`. Expect a pass, every existing test unchanged.
- [ ] **Step 5: Commit** `feat(pipeline): inputs carry options, and each has its own start limit`

---

### Task 5: Headers, and the readers' budgets

**Files:**
- Create: `internal/ingest/headers.go`
- Modify: `internal/ingest/httpts.go` (`newTransport` 46, `openHTTP` 122, `doHTTP` 153), `internal/ingest/hls.go` (`hlsReader` 92, `openHLS` 132, `open` 193–198), `internal/ingest/rtsp.go` (173), `internal/ingest/rtmp_pull.go` (40), `internal/ingest/srt.go` (`srtConfig` 23)
- Test: `internal/ingest/headers_test.go` (new)

**Interfaces:**
- Consumes: `parsed.in` (Task 3).
- Produces, unexported:

```go
// sendsTo reports whether the headers of an input whose URL is origin go on a request to u (R-D8).
func sendsTo(origin, u *url.URL) bool

// headerTransport adds an input's headers to each request it carries to the input's host. It never changes the request it
// is given: it sends a clone.
type headerTransport struct { /* base http.RoundTripper; origin *url.URL; header http.Header */ }
func (t *headerTransport) RoundTrip(req *http.Request) (*http.Response, error)

// withHeaders returns rt itself when in has no header, else a headerTransport over it.
func withHeaders(rt http.RoundTripper, in Input, origin *url.URL) http.RoundTripper

// inputClient returns base itself when in sets neither headers nor a timeout; else a copy of base whose transport has
// in.Timeout as its dial, TLS handshake and response header timeouts (a clone, when base's transport is an *http.Transport
// and in.Timeout > 0) and is wrapped by withHeaders.
func inputClient(base *http.Client, in Input, origin *url.URL) *http.Client

// newTransport(timeout time.Duration): the three timeouts; 0 means httpTimeout.
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestSendsTo(t *testing.T)
//   origin https://Origin.example/live/x.m3u8:
//     yes: https://origin.example/seg1.ts, https://ORIGIN.EXAMPLE:8443/k
//     no:  http://origin.example/seg1.ts (downgrade), https://cdn.origin.example/s, https://origin.example.evil.test/s,
//          https://evil.test/origin.example, https://origin.example@evil.test/s
//   origin http://h/x: yes to http://h:81/y and to https://h/y
func TestHeaderHosts(t *testing.T)
//   Env.HTTP's transport is a fake that serves a media playlist at http://origin.test/live/x.m3u8 listing
//   http://origin.test/a.ts and http://other.example/b.ts (bodies: a fixture cut in two), and records each request's headers.
//   Headers {Authorization: "Bearer T", X-Extra: "1"}: both headers reached every origin.test request (the playlist, its
//   reloads, a.ts) and neither reached other.example, whose segment is read without them
func TestHeadersRedirect(t *testing.T)
//   the fake answers the first GET with 302 to http://other.example/x.ts, which serves TS: other.example saw no header;
//   a 302 to http://origin.test/y.ts: y.ts saw both
func TestHeadersHLSAndHTTPTS(t *testing.T)
//   an httptest.Server that answers 401 without "Authorization: Bearer T": OpenInput with the header reads frames from its
//   HTTP-TS route and from its HLS route (playlist and segments each required it); Open without it fails with
//   "status 401 Unauthorized"; the server recorded the header's canonical name for a header written "authorization"
func TestHeaderErrorsQuoteNothing(t *testing.T)
//   the 401 above with a wrong value "Bearer WRONGSECRET"; a server that closes the connection; an Input whose value holds
//   "\r\n" (past Validate): no error text, and no Stats key, holds "WRONGSECRET" or the value
func TestInputClientIdentity(t *testing.T)
//   no headers and no timeout: inputClient returns base, the same pointer, and the HLS reader builds its own transport as at
//   HEAD; with Timeout 30 s the clone has 30 s for the three timeouts and base's transport still has 10 s
func TestTimeoutBudgets(t *testing.T)
//   a listener that accepts and never answers: OpenInput{URL: http://…, Timeout: 300ms} under a 5 s context fails in under
//   2 s with a timeout error; without Timeout it is still pending at 1 s (then the context ends it)
//   rtsp, rtmp and srt (caller) against the same kind of silent listener, Timeout 300ms: each fails in under 2 s
```

- [ ] **Step 2: Run** `go test -count=1 -run 'SendsTo|HeaderHosts|HeadersRedirect|HeadersHLS|HeaderErrors|InputClient|TimeoutBudgets' ./internal/ingest/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.**
  - `sendsTo`: `strings.EqualFold(origin.Hostname(), u.Hostname())` and not (`origin.Scheme` is `https` and `u.Scheme` is not).
  - `openHTTP` takes its client from `inputClient(env.HTTP or defaultClient, p.in, p.u)`; `doHTTP` and `openHLS` use it as they use `client` today. The headers are never put on a `*http.Request` the reader builds: only `headerTransport` adds them, per hop, so Go's own redirect copying has nothing to carry.
  - The HLS reader's own transport (`hls.go:194`, built when `Env.HTTP` is nil) becomes `newTransport(p.in.Timeout)`, keeps its keep-alive settings, and its client's transport is `withHeaders` of it; `r.transport` stays the `*http.Transport`, for `closeIdle`. `openHLS` gains the parameters it needs for that (`in Input`, `origin *url.URL`).
  - With `p.in.Timeout > 0`: `rtsp.Config.Timeout`, `rtmp.Config.HandshakeTimeout` and `CommandTimeout`, and for an SRT caller `cfg.ConnectionTimeout`, are that value. Otherwise each call is HEAD's, byte for byte.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/ingest/`. Expect a pass, every existing test unchanged.
- [ ] **Step 5: Commit** `feat(ingest): request headers for HTTP inputs, to the input's host only, and per-input budgets`

---

### Task 6: `config`, the `headers` key

**Files:**
- Modify: `internal/config/mask.go` (`node` 255, `comment` 401, `commentLine` 424, `maskPassText` 576, `items` 1511, `item` 1463, `resolve`'s `keep` 1400)
- Test: `internal/config/headers_test.go` (new), `internal/config/mask_test.go` (`FuzzMask`'s seeds only)

**Interfaces:**
- Consumes: `spec.KeepHeaders`, `spec.HeaderField`, `spec.MaskRefusal` (Task 2).
- Produces, unexported:

```go
// headersKey is the key under which Mask hides every value.
const headersKey = "headers"

// headerRest finds, in a comment's line, what R-D11 hides: what follows the key headers and its ':' or '=' (rule a), or the
// value of a lone `name: value` pair whose name is a credential header's (rule b). ok is false when the line has neither,
// or when the rest is blank or already the mask.
func headerRest(line string) (rest span, ok bool)

// credentialHeader reports whether name is Authorization, Proxy-Authorization or Cookie, or holds a '-' and is a
// redact.SecretName; in any ASCII case.
func credentialHeader(name string) bool
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestMaskHeaders(t *testing.T)
//   block form, flow form ({Authorization: Bearer SECRETVALUE}), quoted values, a value that is a number, a list or a mapping,
//   a key written HEADERS, an alias as the value: every value under the key reads xxxxx, the names read as written, a line
//   comment beside a value reads "# xxxxx", and url, program, pids and timeout_sec are untouched
//   Mask of the result is the result; a text without the key and without R-D11's comment lines is returned as the same slice
func TestMaskHeaderComments(t *testing.T)
//   "#     headers: {Authorization: Bearer SECRETVALUE}"   → "#     headers: xxxxx"
//   "#       Authorization: Bearer SECRETVALUE"            → "#       Authorization: xxxxx"
//   "#     - Cookie: sid=SECRETVALUE"                      → "#     - Cookie: xxxxx"
//   "# X-Api-Key: SECRETVALUE", "# x-auth-token = SECRETVALUE" → the mask after the name
//   unchanged: "#     headers:", "# Authorization: xxxxx", "# see the Authorization header: it is required" (not a lone pair:
//   the name is the line's first word), "# tls_key: /etc/key.pem", "# key: value", "# response_headers: none",
//   "# X-Custom: SECRETVALUE" (R-D11's cost, pinned so that a change of it is seen)
//   the commented-out block of the README's example, URL line included, shows neither its password nor its header
func TestUnmaskConfigHeaders(t *testing.T)
//   Unmask(Mask(stored), stored) is stored, byte for byte, for a config with two streams with headers
//   sent with one header value typed and the other left as the mask: the typed one is stored, the other kept
//   refused, with `streams[0] (cam): inputs[0].headers["Authorization"]: …` in entryRef's form: the mask with the entry's url
//   changed; with the entry copied under another name; under a name the stored input lacks; in an inputs list longer than
//   maxList
func TestHeadersYAMLScalars(t *testing.T)
//   Parse: a value written 123 is the text "123"; a value written 0123 or 1e3 is refused by the number rule ("quote it if it is
//   text"); a null value is refused by Validate (empty); two names equal but for case are refused
// FuzzMask: seeds with a headers block, a flow mapping, and each comment line of TestMaskHeaderComments, the planted secret
//   as the header's value
```

- [ ] **Step 2: Run** `go test -count=1 -run 'MaskHeaders|MaskHeaderComments|UnmaskConfigHeaders|HeadersYAMLScalars' ./internal/config/`. Expect failures.
- [ ] **Step 3: Implement.**
  - `node`: for a mapping pair whose key is `headersKey` as `passKey` reads a key (any case, behind an alias, in base64): when the value, after its aliases, is a mapping, `under` runs on each of its values and the line comment of each name is hidden; otherwise `under` runs on the value whole. The names are then walked as every scalar is.
  - `commentLine`: `headerRest` is applied in the loop where `maskPassText` is, replacing the rest by `" " + redact.Mask`. The early returns of `comment` and `commentLine` (no `://` and no `_`) also let a line through when `headerRest` finds something in it; that test must not read the line more than twice. `rawClean` needs no change: it judges a comment region by `commentLine`.
  - `item` gains the header value scalars of its entry (`headers`, when a mapping with scalar values that are not `!!binary`), by name. `keep` builds `[]spec.Input` of the resolved URLs and those values for the sent and the stored entries, calls `spec.KeepHeaders`, sets each resolved scalar (a `change`), and refuses each `bad` with `spec.HeaderField`. In the branch over `maxList` every header value that is the mask is refused.
  - Every existing row passes unchanged. If one does not, stop and report the row; do not edit it.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/config/ ./internal/server/` and `go test -run '^$' -fuzz FuzzMask -fuzztime 60s ./internal/config/` twice. Expect a pass and no new crasher.
- [ ] **Step 5: Commit** `feat(config): header values are masked and resolved, in the text and in its comments`

---

### Task 7: Selection in the TS readers

**Files:**
- Modify: `internal/ingest/tsreader.go` (`newTSReader` 70, `openTS` 105), `internal/ingest/udp.go` (145), `internal/ingest/srt.go` (69, 225), `internal/ingest/file.go` (60), `internal/ingest/httpts.go` (192), `internal/ingest/hls.go` (`startRun` 807–835)
- Test: `internal/ingest/select_test.go` (new); `file_test.go:402`, `:438` and `minor_internal_test.go:45` gain the argument `selection{}`

**Interfaces:**
- Consumes: `ts.DemuxOptions.Program`, `PIDs` and `*mpegts.ProgramError` (Task 1); `parsed.selection()` (Task 3); Task 5's `hls.go` and `httpts.go`.
- Produces:

```go
func newTSReader(rc io.ReadCloser, now func() time.Time, spec Spec, cache *media.ConfigCache, dec *mpegts.TimeDecoder, sel selection) (*tsReader, error)
func openTS(ctx context.Context, rc io.ReadCloser, now func() time.Time, spec Spec, cache *media.ConfigCache, sel selection) (*tsReader, error)
// NewTSReader(rc, now) is unchanged: no selection.
```

- [ ] **Step 1: Write the failing tests.** `want(n)` is the frames of the fixture that made program `n` (`h264_aac.ts` for 101, `h264_aac_640.ts` for 202), demuxed alone; "equal" is the count per kind and each frame's payload, in order.

```go
func TestProgramEveryTSInput(t *testing.T)
//   mpts_2prog.ts, Program 202, through: a file; file with loop=1 (two passes); UDP (sent in 1316-byte datagrams to
//   127.0.0.1:0's port); an SRT caller against a gosrt listener; an SRT listener input; HTTP-TS from httptest; HLS with the
//   file cut at PAT boundaries into 3 TS segments, EXT-X-ENDLIST. Each reads frames equal to want(202); with Program 101,
//   want(101); with no Program, want(101)
func TestPIDsEveryTSInput(t *testing.T)  // the same seven, PIDs {program 101's video PID}: Kinds() is {video} and no audio frame is read
func TestProgramAbsentFailsInput(t *testing.T)
//   Program 7 on the file and on UDP: OpenInput fails well within the context's 5 s; errors.As finds *mpegts.ProgramError; the
//   text holds "program 7 is not in the PAT (it lists 101, 202)"
func TestProgramGoneFailsRead(t *testing.T)
//   HTTP-TS whose body is an mpegts.Writer stream that switches from program 5 to program 6: Read returns the frames before the
//   switch, then an error that is a *ProgramError
func TestProgramHLSFMP4(t *testing.T)
//   an HLS playlist with EXT-X-MAP and Program 2: OpenInput fails with "program and pids need MPEG-TS segments"; a playlist
//   whose second run has a map: Read fails with it after the first run's frames; without Program both play as at HEAD
func TestProgramHLSRendition(t *testing.T) // a variant with a separate audio rendition and Program set on a single-program variant: the rendition's audio is still read (R-D3)
```

- [ ] **Step 2: Run** `go test -count=1 -run 'ProgramEvery|PIDsEvery|ProgramAbsent|ProgramGone|ProgramHLS' ./internal/ingest/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.** `newTSReader` passes `sel` into `ts.DemuxOptions`. Every `openTS` and `newTSReader` call passes `p.selection()` (the file reader and the SRT listener keep it in their struct, for later passes and connections); the HLS source passes it for the variant's runs and `selection{}` for an audio rendition's. In `startRun`, a segment with a map and a selection that is set returns `errors.New("program and pids need MPEG-TS segments")` before any fetch of the init segment. A `*ProgramError` needs no special path: it is a read error, and every reader already ends on one.
- [ ] **Step 4: Run** `go test -race -count=1 ./internal/ingest/`. Expect a pass; the three edited call sites are the only change to an existing test.
- [ ] **Step 5: Commit** `feat(ingest): program and pids on every MPEG-TS input`

---

### Task 8: `stream`, options from the spec to the pipeline

**Files:**
- Modify: `internal/stream/env.go` (`Check` 146–154, `inputsOf` 322), `internal/stream/generation.go` (236–239), `internal/stream/live.go` (`applyLive` 108–129)
- Test: `internal/stream/options_test.go` (new)

**Interfaces:**
- Consumes: `spec.Input` (Task 2), `ingest.Input`, `ingest.ParseInput` (Task 3), `pipeline.Options.Sources`, `Pipeline.SetSources` (Task 4).
- Produces, unexported: `func sourcesOf(sp spec.Stream) []ingest.Input` (`TimeoutSec` seconds as `Timeout`; `PIDs` and `Headers` copied).

- [ ] **Step 1: Write the failing tests,** with the supervisor helpers of `helpers_test.go` and `live_test.go`.

```go
func TestCheckInputOptions(t *testing.T)
//   program on rtsp://, pids on copy://, headers on udp://: Check fails with "stream: check: inputs[0]: ingest: parse …" and
//   ingest's text; each accepted on its own schemes; an input without options: the errors of HEAD, text for text
func TestSourcesOf(t *testing.T) // every field carried; timeout_sec 30 is 30 s; changing the result's map does not change the spec
func TestSupervisorOptionEdit(t *testing.T)
//   a running stream; an edit that changes only inputs[0].program: the outcome is live; the pipeline's Sources() show it; the
//   generation is the same one (no rebuild); the reader was reopened once. The same for pids, headers and timeout_sec
//   an edit that writes an empty pids list and an empty headers map where there was none: ChangeNone, nothing called
//   with the setInputs seam set, an option-only edit still calls it, with the URLs
func TestStatusHidesHeaders(t *testing.T)
//   a stream whose input has Authorization: "Bearer SECRETVALUE" and fails with 401: the Status JSON, the log and
//   the stream's metrics text hold no "SECRETVALUE"; Status.Inputs is the redacted URL
```

- [ ] **Step 2: Run** `go test -count=1 -run 'CheckInputOptions|SourcesOf|SupervisorOptionEdit|StatusHidesHeaders' ./internal/stream/`. Expect compile errors, then failures.
- [ ] **Step 3: Implement.** `Check` calls `ingest.ParseInput` on the input's `sourcesOf` form where it called `ingest.Parse(in.URL)`. The generation's `pipeline.Options` sets `Sources: sourcesOf(sp)` in place of `Inputs`; `Open: s.env.Open` and the test `Parse` stay. `applyLive`'s step 3 runs when the old and new sources differ by `slices.EqualFunc` with `ingest.Input.Equal`, and calls `g.pipe.SetSources(g.ctx, sources)`; the `setInputs` seam, when set, is called with the URLs as today. `inputsOf` stays for the status.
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
// payload, against the source fixture demuxed alone), each once. A third stream with program 7 on a third port stays down
// with "program 7 is not in the PAT (it lists 101, 202)" in last_error, and its second input, a file, becomes active.
func TestM5dProgram(t *testing.T)

// TestM5dPIDs: the fixture over UDP with program 101 and pids [its video PID]: the status lists one video track and no
// audio, the hub holds no audio frame, and the stream's HLS passes conform. A live edit to pids [video, audio] is applied
// "live" and audio frames arrive after the fixture is sent again.
func TestM5dPIDs(t *testing.T)

// TestM5dFFmpeg (a peer row; the host's ffmpeg 8, ffmpeg 6.1 in make test-ci-peers, apt's on arm64): ffmpeg sends the Peers
// section's two-program feed over UDP for 12 s. With program 202 the stream goes live with a 640-wide video track; with
// program 101, with the other clip's width; conform reads each stream's HLS without a violation. The ffmpeg run has a 30 s
// deadline and is killed by group.
func TestM5dFFmpeg(t *testing.T)

// TestM5dHeaders: a debug-level server with stream "src" (a file, HLS and HTTP-TS on). The header origin of the Peers
// section fronts it. Stream "hls" pulls <origin>/live/src/hls/index.m3u8 (the path m.url gives) and "ts" the HTTP-TS route,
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
// timeout_sec: 1, a file]; "dflt" the same without timeout_sec. Within 3 s "slow" has "start timeout (1s)" in last_error and
// plays its file; "dflt" is not live yet at that moment. A live edit of "slow" to timeout_sec: 2 is applied "live".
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
  - an MPTS example (`udp://239.0.0.1:5000` with `program: 202`, then with `pids`), saying that an absent program fails the input with the programs the PAT lists, and that `pids` names elementary streams, PSI PIDs being harmless;
  - a headers example (an HLS URL with `Authorization`), saying that values are write-only, that they go to the URL's host only, and which names are refused;
  - `timeout_sec`, saying that during a failover search the next input waits for it.
  - In "Secrets" (314): header values join the write-only list, with R-D10's same-URL rule and R-D11's comment rule and its limit.
- [ ] **Step 3: `SECURITY.md`.** One paragraph: request headers are stored in the config file in clear, as URL credentials are; shown masked to every role; resolved only against the input with the same URL; sent only to that URL's host and never downgraded to `http`.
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
- **Webhooks and session records must never carry an input's headers.** `ingest.Input` hides them under every verb and as a slog value; a `spec.Stream` does not, so a webhook body is built from `Redacted()`.
- **The hub sees one program.** DVR, timeshift and every packager get frames of the selected program and the kept streams only; nothing downstream knows an input was an MPTS.
- **`Pipeline.SetSources` is the input edit;** `SetInputs` remains as its short form. An input is matched by `ingest.Input.Equal`.
- **An absent program is an error of the input,** `*mpegts.ProgramError`, with the programs the PAT lists; the status does not list a source's programs otherwise. The console (M6b) can only show them from `last_error`.
- **Left open, in the Backlog:** headers for a second host; `program` by service name; `program` and `pids` on an HLS audio rendition; per-input stall and retry limits; a `timeout_sec` edit without a reconnect; commented-out headers with other names.
- **Measured:** P1 and P2 on ffmpeg 8.0.1 (the Peers table); ffmpeg 6.1.1's result is filled in by Task 10 from Task 1's report.
