# M7: Soak and Cutover Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Write a v2 soak plan and its tooling, soak the published `v2.0.0` pre-release on this laptop for 7 days with no S1 or S2 finding (a PATCH that fixes a finding restarts the 7 days), then promote the build that passed and retire what v1 and the `rebuild` branch left behind.

**Architecture:** The soak plan is a page of the docs site (`docs/contribute/soak-plan.md`, a reference page), and the code holds the same rows and bounds as data (`internal/soak`): a docs test compares the two as sets. One Go tool, `cmd/ossoak`, built from `main`, drives the load against a server installed from the release archive under systemd, exactly as the operator docs say. The load is ffmpeg sources and MediaMTX in `osv2-soak-*` containers, and long-lived and churn players written in Go on the repo's own clients and conform readers. It samples `/metrics`, the API and `/proc` every 10 s into JSONL outside the repo, and judges each day and the whole run against measured bounds. Root steps are POSIX `sh` scripts that the user runs with `sudo`, at stop points.

**Tech Stack:** Go 1.26.12 (`go.mod`; host Go 1.27.2, so `make test-pinned` before each push), the standard library, this module's packages (`internal/conform`, `internal/metrics/metricstest`, `internal/config`, `internal/spec`, `internal/auth`, `internal/redact`, `internal/cliflag`, `pkg/hls`, `pkg/dash`, `pkg/mpegts`, `pkg/rtmp`, `pkg/rtsp`) and its approved dependencies only (gosrt, `go.yaml.in/yaml/v3`); POSIX `sh`; Docker with images already present, pinned by digest: `linuxserver/ffmpeg:8.0.1`, `bluenviron/mediamtx:1.21.3`, `mcr.microsoft.com/playwright:v1.65.1-noble`, `node:24.22.3-bookworm`; the console repo for its two follow-ups.

**Spec:** `docs/REBUILD_PLAN.md`: the M7 row (section 5), "Hand-over to M7", the backlog. The M6c plan's "Hand-over: M7" (`docs/superpowers/plans/2026-12-07-m6c-docs.md`). The M6r plan's Task 18 and "Hand-over: M6c, M6t, M7" (`docs/superpowers/plans/2026-12-08-m6r-release-flow.md`). The M6.5 and M6b hand-overs' soak rows (runtime-stream churn, template rebuild, a console tab for 24 h). The controller's rulings of 2026-12-14, recorded below as Decisions D1 to D8. v1's soak plan (`git show 13e955d:docs/SOAK_TEST_PLAN.md`) and tooling (`d33cc2e`) are reference for **what** to measure only.

## Global Constraints

- Never bind ports 554, 1935 or 8554. Tests use `127.0.0.1:0` or a free high port. Every listener of the soaked server and of the soak's containers is on `127.0.0.1`, on the ports of the Ports table below. None is in the kernel's ephemeral range (32768 to 60999). None is a fixed port of the test suite (18000, 18001, 18554, 19350, 19361 to 19364).
- Containers: named `osv2-soak-<name>`, run with `--rm`, `--network host` and `--pull never`, from images given by digest. `ossoak` removes them at its exit, and `ossoak stop` removes any it left. Never touch caddy, grafana, prometheus, alloy, vector, pyroscope, victorialogs, cadvisor, node-exporter, nvidia-gpu-exporter, or another session's `osv2-*` container, such as `osv2-mtx-m2c`. Any change to the homelab stack is a stop point.
- NVENC: before any NVENC use, `nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader` prints `0`. Otherwise stop (stop point SP-B). The GTX 1650 has a per-host session limit. The soak holds exactly 2 sessions. `make test-nvenc` is not run while the soak runs.
- No secret, token, header value, password hash or host path in any log, metric, report, record, error, doc or committed file. Only a 422 may echo an operator-written config value. `ossoak` never records a URL. It records row IDs and fixed category words only. Its writer refuses any line that holds a value it knows to be secret.
- The user's email and host paths never appear in committed files. The plan and the docs write the soak data directory as `$SOAK`, which is `$HOME/osv2-soak`.
- Never copy v1 code or text. v1's soak plan and `bench/soak` are reference for what to measure only. Never use bluenviron or lal libraries (the MediaMTX image as a peer is allowed).
- No new Go or npm dependency.
- Claude cannot run `sudo`. Anything that needs root is a script under `scripts/soak/` that the user runs at a stop point. Each such script prints what it changed and never prints a path or a secret.
- Process: subagent-driven, implement → review → fix, at most 10 rounds per task. Waves of at most three tasks with disjoint files. Every task has a test-first step and an exact gate. Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Work merges into `main` by pull request with a merge commit. CI runs on pull requests into `main`.
- Docs: every page holds to `docs/contribute/style-guide.md` (`go test ./docs/`). A new binary, package, flag or subcommand gets its entries in `docs/reference/cli.md` and `docs/reference/packages.md`. No digest, being 64 hex digits, may appear on a page: pages name the file that pins it.
- Questions to the user are asked in Vietnamese. Never push a `v*` tag by hand. A release goes through the release flow only (`docs/contribute/release.md`).
- While the soak clock runs, every test run on this host runs as `nice -n 19 env GOMAXPROCS=3 …`. Full suites run in CI whenever they can.
- Bug workflow: a bug that the user reports gets an issue, then a fix. A finding of the soak, found by Claude, is fixed directly, with no issue.

## Review Focus

1. **The laptop sleeps or reboots, or `ossoak` stops.** Closing the lid suspends the host: wall time jumps, the monotonic clock does not, and every socket breaks. The expected result is a pause of the clock and a recovery check, not a storm of S1 stalls. A reboot is the same, plus a new boot ID. *Pinned by:* Task 4's `TestClockSuspendPauses` and `TestClockRebootPauses`, and Task 11's `TestJudgeSuspendIsPauseNotStall`.
2. **A secret reaches the soak's own records through a library's error text.** The conform readers, `pkg/rtmp`, `pkg/rtsp` and gosrt quote URLs, some redacted and some not, and a URL carries a play token or an SRT passphrase. The expected result: records hold category words only, and the writer refuses a line with a known secret. *Pinned by:* Task 4's `TestGuardRefusesKnownSecrets` and Task 8's `TestCategoryNeverQuotes`.
3. **Counters that reset.** The per-generation counters start at 0 at each rebuild (REBUILD_PLAN backlog), and every counter starts at 0 after a restart. Read naively, a reset is a huge negative or positive jump. The expected result: increases are counted the Prometheus way, where a drop is a reset. *Pinned by:* Task 11's `TestIncreaseAcrossReset`.
4. **Developer work on the same host during the soak.** Tests at full CPU starve the server, e2e tests bind fixed ports, and test containers are also `osv2-*`. The expected result: no port of the soak is a test port, a stall during host starvation waits for the controller's grade instead of stopping the clock, and `ossoak stop` removes only `osv2-soak-*`. *Pinned by:* Task 4's `TestPortsAvoidReserved`, Task 11's `TestJudgeHostStarvedNeedsGrade` and Task 9's `TestStopRemovesOnlySoakContainers`.
5. **The soak itself grows.** Seven days of JSONL, players that keep frames, and the conform readers' captures, which hold every frame. The expected result: records are rotated by day and stay under 2 GB, players keep no frames, and conform windows are bounded in time. *Pinned by:* Task 4's `TestLedgerDailyFiles`, Task 8's `TestTSPlayerKeepsNoFrames` and `TestChurnBounded`.

---

## Decisions

Each is the controller's ruling (D1 to D8) or this plan's (D9 onward). Each has its cost if wrong, so the user can overturn it.

- **D1. Where.** The soak runs on this laptop, against the published `v2.0.0` linux-amd64 archive, downloaded and checked against `SHA256SUMS`. It is installed the way `docs/how-to/run-as-a-service.md` and `docs/getting-started/install.md` say: the systemd unit, the user `openstreamer` and the install layout. `scripts/soak/install.sh` and `uninstall.sh` hold the root parts, and the user runs them with `sudo` (SP-A, SP-H). Today's docs install only a build from source, so Task 2 adds the archive path first. Any other awkward step found during the install is an S3 finding, fixed in the docs. *Cost if wrong:* a laptop is not a server. Sleep, Wi-Fi and the homelab share the host. A dedicated host would give cleaner numbers but needs hardware this plan does not have.
- **D2. Load.** A mix sized for 8 CPUs and 14 GiB, with headroom: every input kind, every output, one x264 ladder and one NVENC ladder, DVR, failover, templates, an autopublished runtime stream, play tokens, webhooks, the console and `/docs/`, scheduled edits and reloads, and long-lived plus churn players (the Soak design section below). Budgets: the soak as a whole, server, transcoders, sources, MediaMTX and `ossoak`, averages at most 4.5 cores and at most 5 GiB. Host `MemAvailable` stays at or above 3 GiB. The soak's data and DVR stay under 4 GB, and the host keeps at least 40 GB free. *Cost if wrong:* a lighter load hides contention bugs, and a heavier one makes host starvation the main finding.
- **D3. Tooling.** Go, in this repository: `cmd/ossoak` and `internal/soak` with its subpackages `sample`, `player`, `load` and `control`. Not `bench/soak`: `TestEveryPackageListed` and the layout rule allow only `cmd/`, `internal/` and `pkg/`, and the tool reuses `internal/conform` and `internal/config`, which `pkg/` may not import. It is unit-tested and covered like any package (file 80, package 85), and Task 15 runs a short soak end to end in `internal/e2e`. *Cost if wrong:* a script would be quicker to write, but it could not share the conform rules, and its correctness would be unproved.
- **D4. Severity.** S1: a crash or unplanned restart, data loss or corruption, a stream that does not recover within its bound, unbounded growth of memory, FDs, goroutines, threads, series or disk, or a security rule broken. S2: a degradation with a workaround, such as a recoverable stall beyond its bound, a conform violation, a leak trend below the S1 bound, a wrong metric, or a missed webhook. S3: cosmetic, docs, log noise. Every class has a measured bound (the Bounds table). The 7 days pass only with no S1 or S2 left after grading. *Cost if wrong:* bounds too tight stop the clock on noise, and the controller's grade (D11) is the relief valve. Bounds too loose pass a leak that a 30-day run would show.
- **D5. Restart rule, and the build promoted.** An S1 or S2 finding stops the clock. The fix lands on `main` by pull request, ships as the next PATCH (`v2.0.1`, …) through the release flow as a pre-release, and is installed over the soaked one with `docs/how-to/upgrade.md`'s procedure (`scripts/soak/upgrade.sh`, SP-F2). The soak then restarts its 7 days from zero on that PATCH, with a new baseline. The build that completes 7 clean days is the one promoted (M6r Task 18), with every `v2.0.0` in Task 18's commands replaced by its version. A failed candidate is withdrawn as `contribute/release`'s "Withdraw a candidate" says (SP-F3), so no later build's version menu lists a version whose docs Pages never built. An S3 finding goes to the backlog or to a docs fix on `main`, and does not touch the clock. No other server release is cut while the soak runs. *Cost if wrong:* keeping a failed `v2.0.0` as a pre-release instead leaves a 404 link in every later docs version menu. Restarting only the remaining days would promote a build that never ran 7 days.
- **D6. Monitoring.** The soak's own samples are the record. Scraping the soaked server from the homelab Prometheus is optional and a homelab change (SP-C). Its exact scrape config is shown under SP-C and is not applied. *Cost if wrong:* no Grafana panels during the soak. Every number is still in the daily report.
- **D7. Cutover order.** After a passing soak: M6r Task 18 (S9 promotion, S10 immutable releases, its closing pull request), then retiring `rebuild`: `ci.yml`'s trigger and the docs that state it, then the stop points for the `github-pages` policy and the remote branch. Removing v1's files, the console follow-ups and the flake triage come early, in waves 1 and 2, since none of them changes the soaked binary. **Finding while planning:** v1's `docs/ARCHITECTURE.md`, `docs/APP_FLOW.md`, `api/docs/` and `api/openapi.json` are already absent from `main`. Commit `e235fb8` ("chore: start v2 on a clean tree") removed them, and PR #53 carried that commit. Task 1 only checks and records it. *Cost if wrong:* none. The check is the whole task.
- **D8. Daily operation.** Once a day the controller runs `ossoak report`. On an S1 or S2 that it confirms, it stops the clock and fixes the finding directly (bug workflow: no issue for a finding Claude made). A finding the user reports gets an issue first. **A host reboot pauses the clock and does not reset it**, but only when the server comes back by itself (the unit is enabled) and every stream and player recovers within the `reboot-recovery` bound after `ossoak` resumes. Suspend and an `ossoak` outage are pauses too, under the same recovery rule. Justification: the reboot exercises the restart path the docs promise, and a pause loses no evidence. But leak judgment needs one long uninterrupted process, so the verdict also needs one server uptime of at least 96 h (D10). *Cost if wrong:* resetting on reboot would make a 7-day run on a laptop fragile, while counting a reboot as clean without the uptime rule would hide slow leaks.
- **D9. Players are Go, decoders are sampled.** Long-lived players are written in Go on the repo's clients. They read bytes, segments and packets, count, and keep no frames. Churn players are the conform readers on short windows, so the repo's conform rules judge every output many times a day. A real decoder, ffmpeg 8 in a container, decodes 20 s of each output without a secret every 3 h. Tokens and the SRT passphrase never reach a command line, so the token-gated and passphrase outputs are played by Go only. *Cost if wrong:* a Go player is not a real decoder. The decode probes and conform windows cover that, but a decoder-only defect that takes hours to appear could be missed between probes.
- **D10. Clock and verdict.** The clock starts at an explicit `clock-start` mark after a clean calibration hour. It counts sampled time, excluding pauses. It passes at 168 counted hours, with one server uptime of at least 96 h, no S1 or S2 after grading, every row with evidence, and the epilogue done: a planned restart that recovers, the console tab, and the final scans of the uninstall. *Cost if wrong:* without the uptime rule, a reboot every day would pass a slow leak.
- **D11. The controller grades.** The judge stops the clock by itself on every S1 or S2. A finding that coincides with host starvation (host CPU busy at or above 95 %, or `MemAvailable` under 512 MiB, in the same minute) waits for a grade instead. The controller grades with a fixed reason: `host-starved`, `gpu-busy`, `source-fault`, `tool-fault`, `by-design` or `confirmed`. A grade below S2 un-stops the clock, as if it had never stopped. Every grade is listed in the reports the user sees. *Cost if wrong:* a wrong `by-design` hides a real defect. The reason codes and the reports make every grade visible.
- **D12. Listeners on loopback, API on `127.0.0.1:28081`.** The laptop is on Wi-Fi: nothing of the soak is reachable from the LAN. SP-C's scrape would move the API to the docker bridge address (`ossoak init -api 172.17.0.1:28081`), decided before the install, since the key is restart-required. *Cost if wrong:* the homelab scrape needs a re-install with the new address.
- **D13. UDP is unicast.** MPEG-TS over UDP and RTP-wrapped TS are sent to `127.0.0.1`. Multicast over loopback from a host-network container is fragile and would test the host, not the server. *Cost if wrong:* the multicast join path (`iface`) is not soaked. The e2e tests still cover it.
- **D14. The planned restart comes after the 168 h.** The epilogue restarts the server at hour 168 or later, with the console tab open across it. It proves that every stream comes back from the config file, and the M6b row's "one reset after a server restart". It does not cut the 7-day uptime. *Cost if wrong:* a restart mid-run would split the uptime.
- **D15. Flakes are triaged before day 0.** If triage finds a product defect in `v2.0.0`, its PATCH is cut before the soak starts, so the soak runs on that PATCH. *Cost if wrong:* triaging during the soak would load the host, and a defect found then would restart the clock.
- **D16. `ossoak` runs as a transient user unit** (`systemd-run --user`), without linger. A logout stops it, which is a pause under D8. *Cost if wrong:* enabling linger (SP-D, optional) avoids that pause but is a persistent account setting.
- **D17. The soak install is removed after the verdict** (SP-H), freeing the ports and the GPU. *Cost if wrong:* if the user wants it running longer, SP-H is skipped. Nothing else depends on the uninstall except the final scans of D10.

## Soak design

This section holds the values that Task 4 writes into `internal/soak` and `docs/contribute/soak-plan.md`, and that Task 6 writes into the config.

### Ports (all on `127.0.0.1`; `DefaultPorts`)

| Field | Port | Use |
|---|---|---|
| `HTTP`, `HTTPS` | 28080, 28443 | `server.http.listen`, `tls_listen` |
| `API`, `APITLS` | 28081, 28444 | `server.api.listen`, `tls_listen` |
| `RTMP`, `RTMPS` | 21935, 21936 | shared RTMP listeners. `RTMPS` is also `s-rtmps`'s listen input, app `ingest` |
| `RTSP`, `RTSPS` | 25554, 25555 | shared RTSP listeners, `udp: true` (its pair is ephemeral) |
| `SRT` | 29999 | shared SRT listener |
| `RTMPListen`, `LadderListen` | 21937, 21938 | RTMP listen inputs of `s-rtmp` and `abr-sw` |
| `UDP`, `RTP` | 25000, 25002 | UDP inputs of `s-udp` and `s-rtp` |
| `SRTListener`, `SRTCallerTarget` | 29000, 29100 | `s-srtl` listens, and ffmpeg listens for `s-srtc` |
| `MTXRTSP`, `MTXRTP`, `MTXRTCP`, `MTXRTMP`, `MTXHLS` | 28554, 28000, 28001, 21945, 28888 | `osv2-soak-mtx` |
| `Hooks` | 28090 | `ossoak`'s webhook receiver |

### Streams (Task 6 builds them as `spec.Stream`s; outputs listed are on)

| Stream | Inputs | Outputs and features |
|---|---|---|
| `s-rtmp` | `rtmp://127.0.0.1:21937/ingest/s-rtmp?mode=listen` | hls, dash, httpts, rtmp, rtsp, srt: one player on every kind |
| `s-rtmps` | `rtmps://127.0.0.1:21936/ingest/s-rtmps?mode=listen` | hls (played over HTTPS), rtmp (played over RTMPS), rtsp (played over RTSPS) |
| `s-rtsp` | `rtsp://127.0.0.1:28554/soak-rtsp` | rtsp, dash, `push: [{url: rtmp://127.0.0.1:21945/live/soak-push}]` |
| `s-hls` | `http://127.0.0.1:28888/soak-rtsp/index.m3u8` | dash |
| `s-srtl` | `srt://127.0.0.1:29000?mode=listener` | hls. httpts is toggled by `edit-outputs` |
| `s-srtc` | `srt://127.0.0.1:29100` | srt with `srt_passphrase`, httpts |
| `s-udp` | `udp://127.0.0.1:25000` | httpts, hls. `timeout_sec` is toggled by `edit-timeout` |
| `s-rtp` | `udp://127.0.0.1:25002` | rtsp (played over UDP) |
| `s-httpts` | `http://127.0.0.1:28080/live/s-udp/stream.ts` | rtmp. `layout` is toggled by `edit-rebuild` |
| `s-vod` | `soak://loop.mp4` (VOD mount `soak` at `MediaDir`) | hls, srt. `audio_language` is toggled by `edit-live` |
| `s-fo` | `rtsp://127.0.0.1:28554/soak-fo` with `timeout_sec: 5`, then `copy://s-vod` | hls, httpts, rtmp; `dvr: {retention_hours: 1}` |
| `abr-sw` | `rtmp://127.0.0.1:21938/ingest/abr-sw?mode=listen` (720p source) | hls, dash, `play_auth: true`. Renditions `720p` copy, `480p` x264 900 kb/s, `360p` x264 600 kb/s; audio copy; text watermark; `thumbnail: {interval_sec: 10}` |
| `abr-nv` | `copy://abr-sw` | hls, rtmp. Renditions `720p` nvenc 2500 kb/s and `360p` nvenc 700 kb/s, both `no_fallback: true`; image watermark from asset `mark.png`. Only with `Plan.NVENC` |
| `s-tpl` | from template `soak-edit` (`copy://s-vod`) | from the template: hls, `thumbnail.interval_sec` toggled 10 ↔ 20 by `template-rebuild` |
| `s-churn` | `copy://s-vod` | hls. Deleted and created again by `stream-churn` |
| `soakrt-c<N>` | runtime, template `soak-rt` (`prefixes: [soakrt]`, `max_streams: 4`) | hls, rtmp |

Users: `soak-editor` (editor) and `soak-viewer` (viewer). `sessions.token_secret` is set. Webhooks: HTTP target `hooks` to `http://127.0.0.1:28090/hooks` with a `secret`, and file target `hookfile` with `max_bytes: 1048576`, `keep: 3`, under `webhooks.file_root` = `<StateDir>/webhooks`. `dvr.dir` = `<StateDir>/dvr`, `server.assets_dir` = `<StateDir>/assets`. The TLS pair is in `/etc/openstreamer/tls`. Logs: `level: info`, `format: json`.

### Sources (`load.Sources`; ffmpeg 8.0.1, `-re`, lavfi `testsrc2` and `sine`, libx264 `superfast` with `-bf 2 -g 50`, 25 fps, AAC 64 kb/s)

| Name | Height | Sends to |
|---|---|---|
| `src-rtmp`, `src-rtmps` | 360 | `s-rtmp`, `s-rtmps` |
| `src-mtx` | 360 | MediaMTX path `soak-rtsp` over RTSP, which `s-rtsp` and `s-hls` read |
| `src-fo` | 360 | MediaMTX path `soak-fo`. Paused by `failover` |
| `src-srtc` | 360 | calls `s-srtl` on 29000 |
| `src-srtl` | 360 | listens on 29100 for `s-srtc`. It exits when its caller leaves, and the supervisor restarts it after 5 s |
| `src-udp`, `src-rtp` | 360 | `udp://127.0.0.1:25000?pkt_size=1316`, and `-f rtp_mpegts` to 25002 |
| `src-ladder` | 720 | `abr-sw` |
| `pub-c<N>` | 360 | `rtmp://127.0.0.1:21935/soakrt/c<N>`, 5 min every 15 min (`runtime-churn`) |
| `osv2-soak-mtx` | – | MediaMTX: RTSP, RTMP and HLS on the ports above. WebRTC, SRT, API, metrics, pprof, playback and MoQ off |

### Rows (`soak.Rows()`; the page's Rows table holds exactly these IDs)

| ID | Kind | Every | What |
|---|---|---|---|
| `in-rtmp` `in-rtmps` `in-rtsp` `in-hls` `in-srt-listener` `in-srt-caller` `in-udp` `in-rtp` `in-httpts` `in-vod` `in-copy` | input | – | one per input kind, judged by the stream's state and its players |
| `out-hls-ts` `out-hls-cmaf` `out-dash` `out-httpts` `out-rtmp` `out-rtsp` `out-srt` | output | – | long-lived players on `s-rtmp` |
| `out-rtsp-udp` | output | – | `s-rtp` over RTSP with UDP transport |
| `out-srt-pass` | output | – | `s-srtc` with the passphrase |
| `out-https` `out-rtmps` `out-rtsps` | output | – | `s-rtmps` over TLS, trusting the soak's CA |
| `out-push` | output | – | `soak-push` read back from MediaMTX over RTSP |
| `out-abr-sw` `out-abr-nv` | output | – | every variant of the multivariant HLS. `abr-sw` with a token |
| `play-s-hls` `play-s-srtl` `play-s-udp` `play-s-httpts` `play-s-vod` `play-s-fo` `play-s-tpl` | output | – | one player for each remaining stream |
| `abr-x264` `abr-nvenc` | feature | – | the ladders, their children, the NVENC sessions |
| `thumbnail` `watermark` | feature | 1 h | thumbnail age. The watermark edits answer `live` |
| `dvr` | feature | 1 h | size against retention, gaps, a 10-minute playback window |
| `play-token` | feature | – | `abr-sw`'s tokens (TTL 2 h), and a token-less play refused |
| `webhook-http` `webhook-file` | feature | – | every event of the feed reaches the receiver. The file target is bounded |
| `event-feed` | feature | – | one SSE subscription for the whole run |
| `sessions` `auth` | feature | 1 h | API, metric and players agree. No credentials gives 401 |
| `failover` | schedule | 2 h | `src-fo` paused for 3 min: switch, then fail-back |
| `edit-outputs` | schedule | 30 min | `s-srtl` httpts toggled: `outputs` |
| `edit-live` | schedule | 1 h | `s-vod` audio language, `abr-sw` watermark text: `live` |
| `edit-timeout` | schedule | 2 h | `s-udp` `timeout_sec` 10 ↔ 12: `live`, reopens nothing |
| `edit-rebuild` | schedule | 3 h | `s-httpts` layout both ↔ `[video]`, and every 6 h `abr-sw`'s `360p` bitrate 600 ↔ 650: `rebuild` |
| `template-rebuild` | schedule | 1 h | `PUT /api/v1/config` toggling `soak-edit`'s thumbnail: `s-tpl` rebuilds |
| `config-put` `reload` | schedule | 6 h | `PUT` of the same config, and `POST /api/v1/reload`: nothing changes |
| `asset-refresh` | schedule | 24 h | `PUT /api/v1/assets/mark.png`, alternating two images |
| `stream-churn` | schedule | 24 h | `DELETE` and `PUT` of `s-churn` |
| `runtime-churn` | schedule | 15 min | a runtime stream made, then reaped within 60 s of its publisher's end |
| `session-kick` | schedule | 1 h | one churn session kicked, then refused for its 60 s hold |
| `churn-players` | schedule | 1 min | one output at random, conform-read for 10 to 30 s |
| `conform-long` | schedule | 6 h | a 120 s conform window on every output |
| `decode-probe` | schedule | 3 h | ffmpeg 8 decodes 20 s of each output without a secret |
| `docs` | schedule | 1 h | `/docs/`, five pages and `search-index.json` (the M6c hand-over's row) |
| `console-read` | schedule | 1 h | `/console/` and its assets |
| `console-tab` | schedule | once, 25 h | the console's rundown open in Chromium from hour 144 to after the planned restart (the M6b row) |
| `planned-restart` | schedule | once | the epilogue's restart |
| `process` `children` `series` `disk` `host` `gpu` `clock` | measure | 10 s (gpu 60 s) | the samples |
| `secret-scan` | measure | 1 h | journal, `/metrics`, API bodies, events, webhook bodies, own records |

### Bounds (`soak.Bounds()`; the page's Bounds table holds exactly these)

A value at or above `S1` is S1, else at or above `S2` is S2. `0` means that the class has no such level. `below` bounds are judged downward.

| ID | Unit | S2 | S1 | Measures |
|---|---|---|---|---|
| `server-restart` | count | 1 | 1 | an unplanned restart: a new start time on the same boot, or `NRestarts` up |
| `stream-down` | s | 30 | 120 | a configured stream not `running`, outside planned windows |
| `stall` | s | 20 | 120 | a long-lived player with no progress, outside planned windows |
| `recovery` | s | 30 | 120 | a planned window's end to progress again |
| `switch` | s | 20 | 60 | the primary's loss to the backup active |
| `failback` | s | 45 | 180 | the primary's return to the primary active |
| `conform` | violations | 1 | 0 | per window |
| `conform-persist` | windows | 0 | 3 | one rule failing on one row, windows in a row |
| `decode-errors` | lines | 1 | 0 | per probe |
| `rss-growth` | MiB | 128 | 512 | the growth algorithm (Task 11) |
| `heap-growth` | MiB | 64 | 256 | as above, `go_memstats_heap_inuse_bytes` |
| `goroutine-growth` | count | 200 | 1000 | `go_goroutines` |
| `fd-growth` | count | 50 | 250 | `process_open_fds` |
| `thread-growth` | count | 20 | 100 | `Threads` of `/proc/<pid>/status` |
| `child-rss-growth` | MiB | 64 | 256 | each `ostranscoder` |
| `series-growth` | % | 10 | 100 | the number of `/metrics` series |
| `trend-days` | days | 4 | 0 | a growth that rose every day this many days running |
| `rss` | MiB | 2048 | 3072 | absolute |
| `fds` | count | 2048 | 4096 | absolute |
| `dvr-size` | ratio | 1.25 | 2 | `openstreamer_dvr_bytes` over retention × measured bitrate |
| `dvr-gap` | s | 1 | 60 | a gap in `/api/v1/streams/s-fo/dvr` outside planned windows |
| `disk-free` | GB, below | 40 | 20 | the filesystem of `/var/lib` |
| `log-volume` | MB/day | 100 | 1000 | the unit's journal |
| `secret` | count | 1 | 1 | a known secret, token, hash, key block or home path found |
| `auth-open` | count | 1 | 1 | an API request with no credentials answered 2xx |
| `token-bypass` | count | 1 | 1 | a token-less play of `abr-sw` served |
| `webhook-missing` | count | 1 | 0 | an event of the feed not received within 120 s |
| `webhook-dropped` | count | 1 | 0 | `openstreamer_webhook_dropped_total` up |
| `webhook-file-size` | ratio | 1.01 | 2 | the file target's directory over (keep + 1) × `max_bytes`, from the uninstall |
| `edit-outcome` | count | 1 | 0 | an answer other than the expected `applied`, or an unexpected error |
| `runtime-reap` | s | 60 | 300 | a runtime stream still listed after its publisher ended |
| `feed-overflow` | count | 1 | 0 | `openstreamer_event_feed_overflows_total` up |
| `session-mismatch` | min | 10 | 0 | the sessions route, the metric and the players disagree |
| `metric-mismatch` | min | 5 | 0 | a metric disagrees with the API (streams up, active input, sessions) |
| `transcoder-exit` | per 24 h | 1 | 3 | a child exit not explained by a planned window |
| `encoder-fallback` | count | 1 | 0 | fallbacks or refusals up |
| `nvenc-sessions` | over expected | 1 | 3 | sessions above the 2 the soak holds |
| `drift-breaks` | per stream per 24 h | 1 | 0 | `openstreamer_stream_drift_breaks_total` |
| `thumbnail-age` | s | 60 | 600 | `Last-Modified` of `abr-sw`'s thumbnail |
| `docs-read` | ms | 1000 | 0 | a `/docs/` read after the first one: the site was built again |
| `console-heap` | ratio | 1.5 | 3 | the tab's JS heap, last hour over the first |
| `row-silent` | cadences | 2 | 0 | a row with no record for this many of its cadences |
| `restart-recovery` | s | 120 | 300 | the planned restart to every stream running and every player progressing |
| `reboot-recovery` | s | 300 | 900 | a pause's end to the same |

The pass conditions also need **PTS-wrap evidence**: every input row's source ran uninterrupted for at least 27 h once, past one 33-bit wrap (26.5 h). v1's soak lost every transcoded stream at a wrap.

### Day by day

| When | What |
|---|---|
| Day 0 | Preflight, download, install (SP-A), `ossoak run`, one calibration hour (budgets, every row has evidence, no finding), then `ossoak mark -kind clock-start`: T0 |
| T0 to T0+6 h | Warm-up: counted, but outside the growth baseline |
| T0+6 h to T0+12 h | The growth baseline |
| Each T0+24k h | `ossoak report -day k`, read by the controller (Task 17) |
| T0+144 h | The console tab starts (25 h) |
| T0+168 h and the clock done | `ossoak mark -kind planned-restart`, SP-G, recovery, then stop and SP-H, then `ossoak verdict` |

---

## File structure

| Path | Task | Responsibility |
|---|---|---|
| `docs/REBUILD_PLAN.md` | 1, 5, 19, 20 | records: hand-over done, flakes, M7 row |
| `docs/getting-started/install.md`, `docs/how-to/run-as-a-service.md`, `docs/how-to/upgrade.md`, `docs/install_test.go` | 2 | installing from a release archive |
| `docs/releases/unreleased.md` | 2, 12 | notes |
| `internal/soak/{doc,severity,rows,bounds,plan,records,ledger,guard,clock}.go` | 4 | the soak as data: rows, bounds, ports, layout, images, record types, the ledger, the guard, the clock |
| `internal/soak/{sample,player,load,control}/doc.go` | 4 | scaffolds, so packages.md lists every package once |
| `docs/contribute/soak-plan.md`, `docs/soak_test.go`, `docs/contribute/_index.md`, `docs/reference/packages.md` | 4 | the soak plan page, and its tie to the code |
| `internal/soak/{init,streams,tls,images}.go` | 6 | `ossoak init`: secrets, config, TLS, watermark images, plan.json |
| `internal/soak/sample/*.go` | 7 | `/metrics`, status, `/proc`, statfs, host, GPU, systemd, the journal and the scans |
| `internal/soak/player/*.go` | 8 | long-lived players, churn windows, error categories |
| `internal/soak/load/*.go` | 9 | containers: runner, sources, MediaMTX, supervisor, VOD file maker, decode probe |
| `internal/soak/control/*.go` | 10 | API client, setup, scheduler, webhook receiver, SSE consumer |
| `internal/soak/{judge,growth,report,verdict}.go` | 11 | findings, the growth algorithm, reports, the verdict |
| `internal/soak/control/orchestrate.go`, `cmd/ossoak/*.go`, `docs/reference/cli.md`, `docs/contribute/run-a-soak.md` | 12 | the wiring of a run, the binary and its docs |
| `scripts/soak/{install,uninstall,upgrade,lib}.sh`, `scripts/soak/*.test.sh`, `internal/soak/scripts_test.go` | 13 | the root scripts and their tests |
| `internal/e2e/soak_test.go` | 15 | a short soak against an in-process server |
| `.github/workflows/ci.yml`, `internal/release/workflow_test.go`, `docs/contribute/testing-and-ci.md`, `docs/contribute/release.md` | 20 | retiring `rebuild` |
| Console: `api/openapi.json`, `api/SOURCE`, `src/api/schema.ts`, `e2e/README.md` | 3 | the console's API copy |
| Console: `e2e/soak-tab.spec.ts` | 14 | the 24 h tab |

## Execution waves

| Wave | Tasks | Merges |
|---|---|---|
| 1 | 1, 2 (server, branch `m7/handover`), 3 (console, branch `m7/api-sync`) | two pull requests: `m7/handover` into the server's `main`, `m7/api-sync` into the console's `main` |
| 2 | 4 (branch `m7/soak`, from `main` after wave 1), 5 (flake triage, branches `fix/flake-<name>` from `main`) | 4 into `m7/soak`. Each fix of 5 is its own pull request into `main` |
| 3 | 6, 7, 8 | task branches into `m7/soak` |
| 4 | 9, 10, 11 | into `m7/soak` |
| 5 | 12, 13, 14 (console, branch `m7/soak-tab`) | 12 and 13 into `m7/soak`. 14 is a console pull request |
| 6 | 15, then the whole-branch gate | `m7/soak` into `main` |
| 7 | 16 (day 0) | – |
| 8 | 17 (days 1 to 7, and the PATCH loop) | fixes into `main` |
| 9 | 18 (epilogue, verdict, uninstall) | – |
| 10 | 19 (promotion: M6r Task 18) | its closing pull request |
| 11 | 20 (retire `rebuild`) | one pull request, then SP-K and SP-L |

Each task branch merges `m7/soak` in before review, never rebases, and is merged with `git merge --no-ff`. A wave starts once the wave before it has merged.

## Stop points

Each is asked of the user in Vietnamese, with exactly what is asked. Nothing after a stop point runs before the user's yes.

| ID | Where | What is asked |
|---|---|---|
| SP-A | Task 16 | Run `sudo sh scripts/soak/install.sh "$SOAK"` from the checkout. It creates the user `openstreamer` (comment `osv2 soak`), `/etc/openstreamer`, `/var/lib/openstreamer` with `assets` and `webhooks`, `/srv/media`, `/usr/local/bin/openstreamer`, `/usr/local/lib/openstreamer`, the link `/usr/local/bin/ostranscoder` and the unit, then enables and starts it. Also: keep the laptop on AC power and turned off suspend for 8 days, which the user changes in their own settings, or accepts the pauses |
| SP-B | Tasks 16 and 17 | Only when NVENC's `sessionCount` is not 0 at preflight, or other sessions appear during the soak: wait, or soak without `abr-nv` (the verdict then states that the NVENC row was not soaked) |
| SP-C | Task 16, before `ossoak init` | Optional: scrape the soaked server from the homelab Prometheus. If yes, `init -api 172.17.0.1:28081`, then the user adds the scrape job below and the password file, and reloads Prometheus |
| SP-D | Task 16 | Optional: `loginctl enable-linger` for the user, so that a logout does not pause `ossoak` |
| SP-E | Task 17 | The user tells the controller before a planned reboot |
| SP-F1 | Task 17 | A PATCH's release pull request: the user clicks Merge (M6r's Q5) |
| SP-F2 | Task 17 | Run `sudo sh scripts/soak/upgrade.sh "$SOAK" v2.0.N` |
| SP-F3 | Task 17 | Withdraw the failed candidate: delete its GitHub release and keep its tag (`gh release delete vX.Y.Z --yes`) |
| SP-G | Task 18 | Run `sudo systemctl restart openstreamer` at the controller's signal |
| SP-H | Task 18 | Run `sudo sh scripts/soak/uninstall.sh "$SOAK" --yes \| tee "$SOAK/uninstall.txt"`. It permanently deletes the soak install, its recordings, VOD files and webhook files, and the user `openstreamer` |
| S9 | Task 19 | The user promotes the build that passed (pre-approved for `v2.0.0`; a PATCH is a deviation, so it is asked) |
| S10 | Task 19 | Immutable releases (pre-approved). For a PATCH, the same note: an earlier candidate stays mutable |
| SP-J | Task 19 | Only when the `github-pages` environment lacks the tag policy `v*`: add it (a repo setting) |
| SP-K | Task 20 | Drop the branch policy `rebuild` from the `github-pages` environment |
| SP-L | Task 20 | Delete the remote branch `rebuild` |
| SP-M | Task 20 | GitGuardian: add `.gitguardian.yaml` that ignores `docs/testdata/lint/**`, or leave it |

Nothing in this plan costs money: the host is the user's, and GitHub Actions is free for this public repository.

SP-C's scrape job, for the homelab's `prometheus.yml` (not applied by this plan):

```yaml
  - job_name: osv2-soak
    scrape_interval: 15s
    metrics_path: /metrics
    basic_auth:
      username: soak-viewer
      password_file: /etc/prometheus/osv2-soak-viewer.pass
    static_configs:
      - targets: ['host.docker.internal:28081']
```

The `prometheus` container is on the `homelab_monitoring` bridge with `host.docker.internal` mapped to the host gateway, so the API must listen on the docker bridge address. The password file holds `soak-viewer`'s password from `$SOAK/secrets.json`, mounted read-only.

---

### Task 1: Records of the hand-over and the flakes

**Files:**
- Modify: `docs/REBUILD_PLAN.md`

**Interfaces:**
- Consumes: nothing.
- Produces: the backlog bullet whose bold title is exactly `**Flakes seen around v2.0.0**`, which Task 5 updates.

- [ ] **Step 1: Check what the record states (the test).**
  Run: `git fetch origin && git merge-base --is-ancestor e235fb8 origin/main && ! git ls-tree -r --name-only origin/main | grep -Eq '^(docs/ARCHITECTURE\.md|docs/APP_FLOW\.md|api/)'`
  Expected: exit 0. If it fails, stop: the files are back, and this task becomes their removal.
- [ ] **Step 2: Edit `docs/REBUILD_PLAN.md`.**
  - The M7 row of section 5 links `([plan](superpowers/plans/2026-12-14-m7-soak-cutover.md), in progress)`.
  - The "v1's files" bullet of "Hand-over to M7", and the "Out of M6c" row about removing v1's files, say: done, absent from `main` since `e235fb8` ("chore: start v2 on a clean tree"), which PR #53 carried.
  - The backlog gets `**Flakes seen around v2.0.0**`, listing `TestKeyRefreshFFmpeg` (`internal/output/srtout`), `TestConcurrentWriters` (`internal/server`), `TestFailoverRTSPtoRTMP` (`internal/e2e`), `TestSupervisorRealChild` (`internal/transcode`) and `TestServerDVROpenGap` (`internal/server`), each "not yet triaged: M7 Task 5".
  - The "Per-generation counters hide crash loops" bullet gains one sentence: M7 builds no dashboard, and the soak judge reads these counters reset-aware (M7 Task 11), so the item stays open for the first dashboard.
- [ ] **Step 3: Run the gate.**
  Run: `go test -count=1 ./internal/release/ ./docs/`
  Expected: PASS.
- [ ] **Step 4: Commit.** `git commit -am "docs(plan): M7's records: v1's files gone since e235fb8, the flakes to triage"`

---

### Task 2: Install from a release archive

The soak installs the archive. Today's docs build from source only.

**Files:**
- Create: `docs/install_test.go`
- Modify: `docs/getting-started/install.md`, `docs/how-to/run-as-a-service.md`, `docs/how-to/upgrade.md`, `docs/releases/unreleased.md`

**Interfaces:**
- Consumes: `scripts/release/build.sh`'s staging (`openstreamer`, `LICENSE`, `openstreamer.example.yaml`, and on Linux `ostranscoder`, `lib`, `LICENSE-ffmpeg`, `LICENSE-dejavu`) and the archive name `open-streamer-<version>-<platform>.tar.gz`.
- Produces: the section `## Install a release archive` of `install.md`, which `scripts/soak/install.sh` (Task 13) follows step by step.

- [ ] **Step 1: Write the failing test** `TestInstallArchiveMatchesRelease` in `docs/install_test.go` (`package docs_test`). It reads `getting-started/install.md` and asserts:
  - a `## Install a release archive` heading;
  - the archive name `open-streamer-<version>-linux-<arch>.tar.gz`;
  - `sha256sum -c --ignore-missing SHA256SUMS`;
  - each of `openstreamer`, `ostranscoder`, `lib` and `openstreamer.example.yaml` as a code span in that section;
  - every file that `scripts/release/build.sh` copies into a Linux stage, read from the script's `cp -- … "$stage/$name/…"` and `cp -R -- "$d/…"` lines (so a new file in the archive fails the test until the page names it).
- [ ] **Step 2: Run it.** `go test -count=1 -run '^TestInstallArchiveMatchesRelease$' ./docs/` → FAIL, the heading is missing.
- [ ] **Step 3: Write the section and its links.**
  - `install.md`: a section before "Install the binaries". It downloads the archive and `SHA256SUMS` from `https://github.com/ntt0601zcoder/open-streamer/releases/download/<version>/` with `curl -fsSLO`, checks them, unpacks with `tar -xzf`, then installs the same layout from the unpacked directory: the binary, and the bundle as `ostranscoder` plus `lib` plus the licences. "Objectives" names both paths.
  - `run-as-a-service.md` "Before you begin" accepts either build, and its install steps name the archive's directory as the alternative to `bin` and `dist/ostranscoder-<arch>`.
  - `upgrade.md` does the same for "Replace the binaries".
  - `unreleased.md` "Changes": one line on the new section.
  Run every new `sh` block by hand in a scratch directory, except the `sudo` lines.
- [ ] **Step 4: Run the gate.** `go test -count=1 ./docs/` → PASS.
- [ ] **Step 5: Commit.** `git add docs && git commit -m "docs(install): install from a release archive (M7)"`. Then open the pull request of `m7/handover` (Tasks 1 and 2) into `main`, and merge it when CI is green.

---

### Task 3: [console] The API copy and the e2e README

**Files (console repo, branch `m7/api-sync` from its `origin/main`):**
- Modify: `api/openapi.json`, `api/SOURCE`, `src/api/schema.ts` (generated), `e2e/README.md`, and any `src/` file that `typecheck` then names.

**Interfaces:**
- Consumes: the server's `internal/api/openapi.json` at `C=$(git -C <server checkout> rev-parse origin/main)`.
- Produces: `api/SOURCE` with `ref: main` and `commit: <C>`.

- [ ] **Step 1: Copy the document and see the check fail (the test).** Copy the server's `internal/api/openapi.json` at C over `api/openapi.json`, and set `api/SOURCE`'s `ref` and `commit`. Run `npm run api:check` in `node:24.22.3-bookworm` (`docker run --rm --name osv2-console-m7-api -u "$(id -u):$(id -g)" -v "$PWD":/work -w /work node:24.22.3-bookworm sh -c 'npm ci --ignore-scripts && npm run api:check'`).
  Expected: FAIL, `git diff --exit-code -- src/api/schema.ts` reports the drift. If it passes, the copy changed nothing in the types: go on.
- [ ] **Step 2: Regenerate and fix.** `npm run api:types`, then `npm run typecheck`. Fix only what it names.
- [ ] **Step 3:** In `e2e/README.md`, the sentence "(during M6b, the `m6b/impl` worktree)" goes. The server checkout is used "at whatever branch is checked out there".
- [ ] **Step 4: Run the gate** in the same image: `npm run ci` → exit 0.
- [ ] **Step 5: Commit** `chore(api): copy the server's openapi.json from main (M7)`, open the pull request, and merge it when `verify`, `go` and `e2e` are green.

---

### Task 4: The soak as data, and its page

**Files:**
- Create: `internal/soak/{doc,severity,rows,bounds,plan,records,ledger,guard,clock}.go` and their `_test.go`; `internal/soak/{sample,player,load,control}/doc.go`; `docs/contribute/soak-plan.md`; `docs/soak_test.go`
- Modify: `docs/contribute/_index.md` (link), `docs/reference/packages.md` (five rows: `internal/soak` and its four subpackages, in a new "Soak" group)

**Interfaces:**
- Consumes: nothing new.
- Produces (every later task uses these names):

```go
package soak

type Severity uint8 // SeverityNone, S3, S2, S1; String "none", "S3", "S2", "S1"; MarshalText, UnmarshalText
func ParseSeverity(s string) (Severity, error)

type RowKind uint8 // RowInput, RowOutput, RowFeature, RowSchedule, RowMeasure; String "input", …
type Row struct{ ID string; Kind RowKind; Every time.Duration; What string; Streams []string /* the streams it needs */ }
func Rows() []Row                      // the Rows table, sorted by ID
func (p Plan) Active(r Row) bool       // every stream of r is in p.Streams
func RowByID(id string) (Row, bool)

type Bound struct{ ID, Unit string; S2, S1 float64; Below bool }
func Bounds() []Bound                  // the Bounds table, sorted by ID
func BoundByID(id string) (Bound, bool)
func (b Bound) Grade(v float64) Severity

const (
	ClockLength = 168 * time.Hour
	MinUptime   = 96 * time.Hour
	WarmUp      = 6 * time.Hour
	Baseline    = 6 * time.Hour  // from WarmUp to WarmUp+Baseline
	SampleEvery = 10 * time.Second
	GapPause    = 60 * time.Second // a gap between samples above this is a pause
	SuspendSkew = 30 * time.Second // wall minus monotonic above this is a suspend
	WrapRun     = 27 * time.Hour
)

type Ports struct{ HTTP, HTTPS, API, APITLS, RTMP, RTMPS, RTSP, RTSPS, SRT, RTMPListen, LadderListen, UDP, RTP, SRTListener, SRTCallerTarget, MTXRTSP, MTXRTP, MTXRTCP, MTXRTMP, MTXHLS, Hooks int }
func DefaultPorts() Ports
type PortUse struct{ Port int; Proto string /* "tcp", "udp" */; Use string }
func (p Ports) List() []PortUse
type Layout struct{ ConfigFile, TLSDir, StateDir, MediaDir string }
func InstallLayout() Layout           // /etc/openstreamer/openstreamer.yaml, /etc/openstreamer/tls, /var/lib/openstreamer, /srv/media
type Images struct{ FFmpeg, MediaMTX, Playwright string }
func PinnedImages() Images            // repo:tag@sha256:<digest>, the three digests of Tech Stack
type User struct{ Name, Password string }
type Plan struct {
	Version string; APIHost string; Ports Ports; Layout Layout; Images Images
	NVENC bool; SourceHeight int; Streams []string
}
func LoadPlan(dir string) (Plan, error)  // dir/plan.json
func (p Plan) Save(dir string) error

// Records: each is one JSON line of its kind; At is wall time, Mono the
// monotonic nanoseconds since the run's start.
type Proc struct{ Name string; PID int; RSS uint64; Threads int; FDs int /* -1 unreadable */; Start float64 }
type StreamState struct{ Name, State string; Runtime bool; Generation, Restarts, Rebuilds, Switches uint64; Active int }
type Host struct{ CPUBusy float64; MemAvail uint64; Load1 float64; OnAC bool }
type Sample struct {
	At time.Time; Mono int64; Boot string /* 8 hex of boot_id */
	Server Proc; NRestarts int; Children []Proc /* Name = stream */
	Metrics map[string]float64 /* "name" or "name{k=v,…}" sorted labels; the series Task 7 lists */
	Series int; Streams []StreamState; Host Host; NVENC int /* -1 not sampled */
	DiskFree uint64; LogBytes int64 /* the unit's journal since the last sample */
}
type Progress struct{ At time.Time; Mono int64; Row string; Connected bool; Units, Bytes, Errors, Lost, Reconnects uint64; Err string /* a category */ }
type EventKind string // "planned", "edit", "source-exit", "source-start", "probe"
type Event struct{ At time.Time; Mono int64; Row string; Kind EventKind; Streams []string; Window time.Duration; Expect, Got string; Value float64 }
type Window struct{ At time.Time; Mono int64; Row string; Long bool; Frames int; Rules map[string]int; Resets int; Err string }
type Scan struct{ At time.Time; Where string; Kinds map[string]int; Bytes int64 }
type MarkKind string // "run-start", "clock-start", "stop-clock", "planned-restart", "grade"
type Mark struct{ At time.Time; Kind MarkKind; Version, Tool, Finding, Reason string; Severity Severity }
type Finding struct{ ID string; At time.Time; Row, Bound string; Severity Severity; Review bool; Value float64; Text string }
type Records struct{ Samples []Sample; Progress []Progress; Events []Event; Windows []Window; Scans []Scan; Marks []Mark; Findings []Finding }

type Ledger struct{ /* … */ }
func OpenLedger(dir string, g *Guard) (*Ledger, error) // dir/ledger/<kind>-YYYYMMDD.jsonl, mode 0600, appended
func (l *Ledger) Write(rec any) error                  // one of the record types; ErrGuard when g refuses the line
func (l *Ledger) Close() error
func ReadLedger(dir string) (Records, error)           // the records after the last run-start mark
var ErrGuard = errors.New("soak: a record holds a secret or a host path")

type Guard struct{ /* … */ }
func NewGuard(secrets ...string) *Guard
func (g *Guard) Add(secret string)          // a token minted at run time
func (g *Guard) Find(text []byte) []string  // kinds: "secret", "pbkdf2-hash", "pem-key", "authorization", "home-path"
func (g *Guard) Check(line []byte) error    // ErrGuard when Find finds anything

type Span struct{ From, To time.Time; Why string /* "gap", "suspend", "reboot" */ }
type Clock struct {
	Version string; Start time.Time; Counted, LongestUptime time.Duration
	Pauses []Span; Stopped bool; Done bool
}
func ComputeClock(r Records, now time.Time) Clock
```

- [ ] **Step 1: Write the failing tests.**
  - `TestRowsTable`: the IDs are unique, sorted and match `^[a-z0-9]+(-[a-z0-9]+)*$`. Every Rows table row of the Soak design section is there with its kind and cadence, for example `RowByID("failover")` has `Every == 2*time.Hour` and `Streams == []string{"s-fo", "s-vod"}`. Every stream a row names is in the Streams table, and `Plan{Streams: all but s-rtsp}.Active` is false for `out-push` and `in-rtsp`.
  - `TestBoundsGrade`: for `stall`, `Grade(19.9) == SeverityNone`, `Grade(20) == S2` and `Grade(120) == S1`. For `conform`, `Grade(5) == S2`, since S1 is 0. For `disk-free` (`Below`), `Grade(41) == SeverityNone`, `Grade(40) == S2` and `Grade(20) == S1`. For `secret`, `Grade(1) == S1`.
  - `TestPortsAvoidReserved`: no port in `DefaultPorts().List()` is below 1024, in 32768 to 60999, or one of 554, 1935, 8554, 18000, 18001, 18554, 19350 or 19361 to 19364; no two are equal for one protocol.
  - `TestPinnedImages`: each image ends in `@sha256:` and 64 hex digits, with the tags `8.0.1`, `1.21.3` and `v1.65.1-noble`.
  - `TestGuardRefusesKnownSecrets`: `NewGuard("k3y-secret-value-0001")` finds `secret` in a line holding it, also inside a URL query (`?token=…`) or percent-encoded. It finds `pbkdf2-hash` in `pbkdf2-sha256$600000$…`, `pem-key` in a PEM BEGIN line, `home-path` in a home directory path, and `authorization` in `Authorization: Basic …`. A line of row IDs and numbers passes. A token added with `Add` is found afterwards.
  - `TestLedgerDailyFiles`: records written on two wall dates land in two files per kind. Mode 0600. `ReadLedger` returns them in order, and only those after the last `run-start`. A refused line is not written, and `Write` returns `ErrGuard`.
  - `TestClockCounts`: samples every 10 s for 2 h after a `clock-start` count 2 h. A 5 min gap counts 0 for the gap and adds a `gap` pause.
  - `TestClockSuspendPauses`: two samples 10 min apart in wall time and 10 s apart in `Mono` add a `suspend` pause and count 10 s.
  - `TestClockRebootPauses`: a new `Boot` adds a `reboot` pause, and the uptime starts again.
  - `TestClockDone`: 168 counted hours with one 100 h uptime give `Done`. With every uptime under 96 h, it is not done. An S1 finding at or after Start, not graded below S2, gives `Stopped` and not `Done`. A `grade` mark that sets it to S3 un-stops it.
- [ ] **Step 2: Run them.** `go test -count=1 ./internal/soak/` → FAIL (undefined).
- [ ] **Step 3: Implement** the files above. Rows and Bounds are literal tables, copied from this plan's Soak design. `Guard.Find` also matches each secret's `url.QueryEscape` and `url.PathEscape` forms, uses `redact.SecretName`'s vocabulary for `authorization`, and matches `home-path` on `/home/`, `/Users/`, `/root/` and `~/`. The scaffolds are one package comment each, naming the package's job as in the File structure table. `Row.Streams`: an input row names the stream of that input kind (`in-copy`: `s-fo` and `s-vod`); an output row names the stream it plays and the stream that one copies (`out-abr-nv`: `abr-nv`, `abr-sw`); a feature or schedule row names the streams it touches; a measure row names none.
- [ ] **Step 4: Write `docs/contribute/soak-plan.md`** (`type: reference`, `audience: [developers]`). Sections:
  - "What runs": the streams, sources, players and ports tables;
  - "Rows": a table whose first column is the row ID as a code span;
  - "Bounds": `| ID | Unit | S2 | S1 | What it measures |`, with the ID as a code span and the numbers as plain text;
  - "Severity": S1, S2 and S3 in words, from D4;
  - "The clock": D8, D10 and D11, the reason codes, PATCH restarts from D5;
  - "Day by day";
  - "Budgets": D2's numbers.

  No digest on the page: it says the images are pinned in `internal/soak/plan.go`. Link it from `contribute/_index.md`.
- [ ] **Step 5: Write `TestSoakPlanMatchesCode`** in `docs/soak_test.go`. It parses the page's Rows and Bounds tables. The row IDs must equal the set of `soak.Rows()` IDs, and each bound row must equal `soak.BoundByID`'s unit, S2 and S1. It reports the missing and the stale entries both ways, as R-DC3's checks do. Add the five packages.md rows.
- [ ] **Step 6: Run the gate.** `go test -race -count=1 ./internal/soak/... ./docs/ && go vet ./internal/soak/... && golangci-lint run ./internal/soak/... ./docs/ && go test -count=1 -cover ./internal/soak/` → PASS, `internal/soak` coverage ≥ 85 %.
- [ ] **Step 7: Commit.** `feat(soak): the soak as data, and its plan page (M7)`

---

### Task 5: Flake triage

**Files:**
- Modify: the five tests' files, only when one is a test defect (`internal/output/srtout/srtout_test.go`, `internal/server/apply_test.go`, `internal/e2e/failover_test.go`, `internal/transcode/transcode_test.go`, `internal/server/dvr_test.go`); `docs/REBUILD_PLAN.md`, the flakes bullet only.

**Interfaces:**
- Consumes: Task 1's bullet.
- Produces: each flake classified as a test defect (fixed) or a product defect (graded on the soak scale).

- [ ] **Step 1: Reproduce (the test).** For each test, run it 30 times with its peers. Use `make ostranscoder` and `OS_TRANSCODER` for `TestSupervisorRealChild`. For `TestFailoverRTSPtoRTMP`, use `OS_MEDIAMTX_RTSP` at an already running MediaMTX on `127.0.0.1:18554`, read-only, never stopped. Otherwise start `osv2-m7-mtx` with CI's command and stop it after. Also run with `make test-ci-peers ARGS='-count=30 -run ^TestKeyRefreshFFmpeg$ ./internal/output/srtout/'` for the ffmpeg 6.1 peer.
  `go test -race -count=30 -run '^TestName$' ./pkg/`, and under load: the same run alongside `go test -race -count=1 ./internal/e2e/` in another shell.
  Record the failure rate of each.
- [ ] **Step 2: Classify** with superpowers:systematic-debugging. A test defect gets a fix on `fix/flake-<name>` with the failing reproduction first. A product defect is graded with the soak's scale. If it is S1 or S2 in the build `v2.0.0` ships, its fix and a PATCH go before Task 16 (D15). An S3 goes to the backlog.
- [ ] **Step 3: Gate of each fix:** `go test -race -count=50 -run '^TestName$' <pkg>` → 50/50 PASS, then `make test-pinned` → PASS.
- [ ] **Step 4:** Strike each triaged flake in the REBUILD_PLAN bullet with its outcome, in the fix's pull request. A flake that does not reproduce in 30 plus 30 runs stays listed as "not reproduced (M7)".
- [ ] **Step 5: Commit and merge each fix** by its own pull request into `main`.

---

### Task 6: `ossoak init`: secrets, config, TLS, plan

**Files:**
- Create: `internal/soak/{init,streams,tls,images}.go`, `internal/soak/init_test.go`, `internal/soak/streams_test.go`

**Interfaces:**
- Consumes: Task 4's `Plan`, `User`, `Ports`, `Layout`, `PinnedImages`; `auth.HashPassword`; `config.Document`, `config.Parse`, `config.CheckPaths`, `config.Options`; `ingest.Listens`, `ingest.ListenApp`; `spec.Stream`, `spec.Template`.
- Produces:

```go
type Secrets struct{ Editor, Viewer User; TokenSecret, HookSecret, SRTPassphrase string }
type InitOptions struct{ Dir, Version, APIHost string; NVENC bool; Layout Layout; Ports Ports; SourceHeight int; Without []string /* streams left out: Task 15 only */ }
func Init(o InitOptions) (Plan, error)
func LoadSecrets(dir string) (Secrets, error)       // dir/secrets.json, refused unless mode 0600
func (s Secrets) List() []string                    // every secret value, for NewGuard and scan.list
func StreamDocs(p Plan, s Secrets) []spec.Stream    // the Streams table, in its order
func Templates(p Plan) []spec.Template              // soak-edit, soak-rt
func ConfigText(p Plan, s Secrets) ([]byte, error)  // the whole config file
```

`Init` writes into `o.Dir`, which must be empty or absent:
- `secrets.json` (0600; passwords 24 random bytes base64url, token secret 48, hook secret 48, passphrase 32);
- `scan.list` (0600, one secret per line, for `uninstall.sh`);
- `openstreamer.yaml` (0600);
- `tls/cert.pem`, `tls/key.pem` (0600), `tls/ca.pem`: an ECDSA P-256 CA and a leaf for `127.0.0.1`, `localhost` and `APIHost`, valid 60 days, made with `crypto/x509`;
- `assets/mark-a.png`, `assets/mark-b.png` (64×32, `image/png`, two colours);
- `console-tab.json` (0600; `OSC_SOAK_URL`, `OSC_SOAK_USER`, `OSC_SOAK_PASSWORD`, `OSC_SOAK_HOURS` `"25"`, `OSC_SOAK_OUT` `"/out"`; the env contract of Task 14);
- `plan.json`.

- [ ] **Step 1: Write the failing tests.**
  - `TestInitWritesFiles`: modes as above. `ConfigText` parses with `config.Parse` at 600000 iterations, and `config.CheckPaths(doc, layout.ConfigFile)` returns nothing. A second `Init` on the same directory fails and changes nothing.
  - `TestStreamDocsMatchTable`: the names, inputs, outputs, `play_auth`, `dvr`, renditions and encoders of the Streams table. Without `NVENC`, there is no `abr-nv`.
  - `TestConfigListensOnLoopback`: every listen key of the config has host `127.0.0.1`, or `APIHost` for `server.api.listen`.
  - `TestInitNoSecretInPlan`: `plan.json` and the config's comments hold none of `Secrets.List()`. Checked with `NewGuard(s.List()...).Find`.
- [ ] **Step 2: Run.** `go test -count=1 -run 'TestInit|TestStreamDocs|TestConfigListens' ./internal/soak/` → FAIL.
- [ ] **Step 3: Implement.** `ConfigText` fills a `config.Document` and marshals it with `go.yaml.in/yaml/v3`. The VOD mount `soak` is `Layout.MediaDir`.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/ && golangci-lint run ./internal/soak/ && go test -cover ./internal/soak/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): init writes the soak's secrets, config, TLS pair and plan (M7)`

---

### Task 7: Samplers and scans

**Files:**
- Create: `internal/soak/sample/{sampler,metrics,status,procfs,procfs_linux,procfs_other,host,system,journal,scan}.go` and tests, with fixtures under `internal/soak/sample/testdata/proc/`

**Interfaces:**
- Consumes: Task 4's records, `User` and `Guard`; `metricstest.Parse`.
- Produces:

```go
type Options struct {
	API      string        // "http://127.0.0.1:28081"
	User     soak.User     // the viewer
	HTTP     *http.Client
	Proc     string        // "/proc"
	DiskPath string        // "/var/lib"
	Unit     string        // "openstreamer"; "" means PID and NRestarts come from PID
	PID      func(ctx context.Context) (int, error)
	Exec     func(ctx context.Context, name string, args ...string) ([]byte, error) // systemctl, nvidia-smi, journalctl
	NVENC    bool
}
type Sampler struct{ /* … */ }
func New(o Options) *Sampler
func (s *Sampler) Take(ctx context.Context, start time.Time) (soak.Sample, error) // start = the run's start, for Mono
func (s *Sampler) Scan(ctx context.Context, g *soak.Guard, since time.Time) ([]soak.Scan, error)
func ReadProc(root string, pid int) (soak.Proc, error)
func KeptSeries() []string // the families kept in Sample.Metrics
```

- `Take` reads `/metrics` and `/api/v1/status` as the viewer. It reads `/proc/<pid>/status` (`VmRSS`, `Threads`) of the server and of every `transcoder.pid` that the status lists, and `/proc/<pid>/fd` when readable, else -1 (another user's process: `process_open_fds` gives the server's). It reads `/proc/stat` and `/proc/meminfo` (host), `/proc/sys/kernel/random/boot_id`, `/sys/class/power_supply/*/online`, and `syscall.Statfs(DiskPath)`. With a unit, it runs `systemctl show <unit> -p MainPID -p NRestarts`. With NVENC, at most once a minute, `nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader`. It also reads `journalctl -u <unit> -o cat --since @<unix>`, byte count only.
- `KeptSeries`: `process_*`, `go_goroutines`, `go_memstats_heap_inuse_bytes`, `openstreamer_stream_up`, `openstreamer_stream_active_input`, `openstreamer_stream_drift_breaks_total`, `openstreamer_stream_restarts_total`, `openstreamer_output_sessions`, `openstreamer_runtime_streams`, `openstreamer_dvr_bytes`, `openstreamer_webhook_*`, `openstreamer_event_feed_*`, `openstreamer_transcoder_*`, `openstreamer_push_up`, `openstreamer_play_refused_total`, `openstreamer_sessions_revoked_total`, `openstreamer_output_rejected_total`. `Series` is the count of every series.
- `Scan` runs the guard over the journal since `since`, over one `/metrics` body, and over the bodies of `/api/v1/status`, `/api/v1/sessions`, `/api/v1/streams` and `/api/v1/config`. On `/api/v1/config` only `pbkdf2-hash` is ignored, as REBUILD_PLAN's R-T8 backlog item allows. It returns one `Scan` per place: counts and byte totals, never text.

- [ ] **Step 1: Write the failing tests** against `httptest` servers, a fixture `/proc` tree and a fake `Exec`:
  - `TestTakeReadsEverything`: the fields of `Sample` from the fixtures.
  - `TestReadProcUnreadableFDs`: FDs is -1 for a `fd` directory with mode 0.
  - `TestTakeMonoAndBoot`: `Mono` is from `time.Since(start)`, and `Boot` is 8 hex digits.
  - `TestScanCountsNotText`: a journal line holding the secret yields `Kinds["secret"]==1`, and the `Scan`'s JSON holds no part of that line.
  - `TestScanConfigAllowsHash`.
  - `TestKeptSeriesFiltered`.
- [ ] **Step 2: Run.** `go test -count=1 ./internal/soak/sample/` → FAIL.
- [ ] **Step 3: Implement.** Linux reads live in `procfs_linux.go`. `procfs_other.go` returns an error naming no path, so `go build ./...` works elsewhere.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/sample/ && GOOS=darwin go vet ./internal/soak/sample/ && golangci-lint run ./internal/soak/sample/ && go test -cover ./internal/soak/sample/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): samplers of the server, its children and the host (M7)`

---

### Task 8: Players

**Files:**
- Create: `internal/soak/player/{player,hls,dash,httpts,rtmp,rtsp,srt,churn,category}.go` and tests

**Interfaces:**
- Consumes: Task 4's `Progress` and `Window`; `pkg/hls`, `pkg/dash`, `pkg/mpegts.NewReader`, `rtmp.PlayWith`, `rtsp.Dial`, gosrt; `conform.ReadHLS`, `ReadDASH`, `ReadTS`, `ReadRTMP` and `ReadRTSP` for churn.
- Produces:

```go
type Target struct {
	Row   string
	URL   string                                     // never recorded
	TLS   *tls.Config                                // the soak's CA for https, rtmps, rtsps
	Token func(ctx context.Context) (string, error)  // nil: none; called at each connect
	Every time.Duration                              // Progress period; 10 s
}
type Player interface{ Run(ctx context.Context, report func(soak.Progress)) error } // reconnects until ctx ends
func New(t Target) (Player, error)  // .m3u8 → HLS (every variant of a master), .mpd → DASH, .ts → HTTP-TS, rtmp(s), rtsp(s) (?transport=udp), srt
type ChurnOptions struct{ Duration time.Duration; Aligned, TimeResets, TimeshiftDepth bool; AudioLanguage string }
func Churn(ctx context.Context, t Target, o ChurnOptions) soak.Window
func Category(err error) string // "timeout", "refused", "eof", "http-4xx", "http-5xx", "tls", "protocol", "canceled", "other"
```

- [ ] **Step 1: Write the failing tests** with in-process peers: `httptest` for HLS, DASH and HTTP-TS, `rtmptest` and `rtsptest`, and a gosrt listener.
  - `TestHLSPlayerCountsSegments`: a playlist that adds one segment a second reports `Units` rising. A playlist that stops reports no new units. A 404 counts `Errors`, with `Err` `http-4xx`.
  - `TestDASHPlayerCountsSegments`, `TestRTMPPlayerReconnects`, `TestRTSPPlayerUDP` and `TestSRTPlayerPassphrase` do the same per protocol.
  - `TestTSPlayerKeepsNoFrames`: `testing.AllocsPerRun` of the HTTP-TS player's per-packet path is 0.
  - `TestTokenAtEachConnect`: the token func is called again after a server-side close.
  - `TestCategoryNeverQuotes`: `Category` of errors whose text holds `?token=abc…`, `passphrase=…` and a userinfo URL returns one of the fixed words, and `Churn`'s `Window` JSON holds none of the URL.
  - `TestChurnBounded`: `Churn` returns within `Duration` + 5 s on a stream that never ends, and its `Window.Rules` counts each violated rule's name.
- [ ] **Step 2: Run.** `go test -count=1 ./internal/soak/player/` → FAIL.
- [ ] **Step 3: Implement.** HLS and DASH poll at half the target duration. RTSP over UDP sets `rtsp.Config.Transport = "udp"`. The players read into reused buffers and count TS continuity errors as `Lost`. `Churn` calls the conform reader with `ReadOptions{Duration, Timeout: 15 s, AlignedSequences, TimeResets, TimeshiftDepth, AudioLanguage, Client and TLS from the target}`. It keeps only `len(Frames)`, the rule counts and `Resets`, and drops the capture at once.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/player/ && golangci-lint run ./internal/soak/player/ && go test -cover ./internal/soak/player/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): long-lived and churn players (M7)`

---

### Task 9: Containers: runner, sources, supervisor

**Files:**
- Create: `internal/soak/load/{runner,docker,host,sources,mediamtx,supervisor,vodfile,probe}.go` and tests, with `internal/soak/load/testdata/fake-docker.sh`

**Interfaces:**
- Consumes: Task 4's `Plan`, `Event`, `PinnedImages`, `Ports`.
- Produces:

```go
const Prefix = "osv2-soak-"
type Mount struct{ Host, Container string; ReadOnly bool }
type Spec struct{ Name string; Image, Entrypoint string; Args, Env []string /* Env: KEY=VALUE, passed as -e */; Mounts []Mount }
type Proc interface{ Wait() error; Stop(ctx context.Context) error }
type Runner interface{ Start(ctx context.Context, s Spec) (Proc, error) }
func Docker(bin string) Runner // docker run --rm --name osv2-soak-<Name> --network host --pull never -u <uid>:<gid> [--entrypoint E] [-v …] IMAGE ARGS
func Host(bin string) Runner   // runs bin ARGS (the e2e test), ignoring Image and Mounts
func Sources(p soak.Plan) []Spec // the Sources table, without pub-c<N>
func Publisher(p soak.Plan, n int) Spec
func MediaMTX(p soak.Plan) Spec
func VODFile(p soak.Plan, outDir string) Spec // a 20 s 640x360 MP4, +faststart, as outDir/loop.mp4
func Probe(p soak.Plan, url string) Spec      // ffmpeg -v error -t 20 -i URL -f null -
func StopAll(ctx context.Context, docker string) (int, error) // removes osv2-soak-* only
type Supervisor struct{ /* … */ }
func Supervise(ctx context.Context, r Runner, specs []Spec, rec func(any)) *Supervisor // restarts an exited spec after 5 s; records source-exit, source-start
func (s *Supervisor) Pause(name string, d time.Duration) error // planned: stops, waits d, starts
```

- [ ] **Step 1: Write the failing tests** with `fake-docker.sh` on `PATH`, which appends its argv to a file and runs `sleep`:
  - `TestDockerArgs`: the exact argv of `src-rtmp`, `MediaMTX` and `Probe`. It holds `--rm`, `--pull never`, `--network host`, the name with the prefix, and the image by digest.
  - `TestSourcesTable`: each source of the Sources table, with its destination port from `Plan.Ports` and its `-vf scale=-2:<SourceHeight>`, and `src-ladder` at 720.
  - `TestSupervisorRestarts`: an exiting spec is started again after 5 s, and both events are recorded.
  - `TestSupervisorPause`.
  - `TestStopRemovesOnlySoakContainers`: `StopAll` names only containers whose name starts with `osv2-soak-` in the fake's `ps` output, leaving `osv2-mtx-m2c` and `grafana`.
  - `TestNoSecretInArgs`: no source argv holds a value of a `Secrets` from `Init`.
- [ ] **Step 2: Run.** `go test -count=1 ./internal/soak/load/` → FAIL.
- [ ] **Step 3: Implement.** MediaMTX takes its settings as `Spec.Env` (`MTX_RTSPADDRESS=:28554`, …, the servers it does not need set to `no`) and no `Args`. The probe's stderr is counted by lines, never stored.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/load/ && golangci-lint run ./internal/soak/load/ && go test -cover ./internal/soak/load/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): sources, MediaMTX and their supervisor in osv2-soak containers (M7)`

---

### Task 10: Control: API client, setup, scheduler, webhooks, events

**Files:**
- Create: `internal/soak/control/{client,setup,schedule,edits,receiver,events}.go` and tests

**Interfaces:**
- Consumes: Task 4's records and `Plan`; Task 6's `Secrets`, `StreamDocs` and `Templates`. Task 9's `Supervisor` through a local interface `type Sources interface{ Pause(name string, d time.Duration) error }`, so Tasks 9 and 10 do not import each other.
- Produces:

```go
type Client struct{ Base string; User soak.User; HTTP *http.Client }
func (c *Client) Get(ctx context.Context, path string) (int, []byte, error)
func (c *Client) PutStream(ctx context.Context, s spec.Stream) (applied string, err error)
func (c *Client) DeleteStream(ctx context.Context, name string) error
func (c *Client) Config(ctx context.Context) (body []byte, etag string, err error)
func (c *Client) PutConfig(ctx context.Context, body []byte, etag string) (map[string]string, error) // stream → applied
func (c *Client) Reload(ctx context.Context) error
func (c *Client) Mint(ctx context.Context, stream string, ttl time.Duration) (string, error) // POST /api/v1/streams/{name}/token, action play
func (c *Client) PutVOD(ctx context.Context, mount, path string, body io.Reader) error
func (c *Client) PutAsset(ctx context.Context, name string, body []byte) error
func (c *Client) Sessions(ctx context.Context) ([]Session, error)
func (c *Client) Kick(ctx context.Context, id string) error
type Session struct{ ID, Stream, Output, Direction string }
func Setup(ctx context.Context, c *Client, dir string) error // uploads loop.mp4 and mark.png; idempotent
type Options struct{ Plan soak.Plan; Editor, Viewer *Client; Sources Sources; Record func(any); Guard *soak.Guard; Speed float64 /* 1 in production */; Now func() time.Time }
func Run(ctx context.Context, o Options) error // every schedule row of the Rows table, except churn-players, conform-long, decode-probe and console-tab, which cmd/ossoak runs
func Receiver(addr, secret string, g *soak.Guard, rec func(any)) (*http.Server, error)
func Events(ctx context.Context, c *Client, rec func(any)) error // SSE, reconnecting with Last-Event-ID
```

The scheduler runs each row at its cadence divided by `Speed`, with fixed offsets: `failover` at :10, the edits at :20, `template-rebuild` at :40, `config-put` and `reload` at :50, `runtime-churn` at :05, :20, :35 and :50. It serializes rows that touch one stream. Before each perturbation it records an `Event{Kind: "planned", Streams, Window}` whose window is the row's recovery bound plus its length. `edit-rebuild` of `abr-sw` lists `abr-nv` too. After each edit it records an `Event{Kind: "edit", Expect, Got}`. Every mutation goes as the editor, every read as the viewer.

- [ ] **Step 1: Write the failing tests** against a fake API built on `httptest` that records requests and answers like `openapi.json`:
  - `TestScheduleOrder`: at `Speed` 3600, one simulated day issues each row's count of operations (48 `edit-outputs`, 12 `failover`, …), never two on one stream at once.
  - `TestEditOutcomeRecorded`: an answer `live` where `outputs` was expected is recorded with `Expect` and `Got`.
  - `TestReceiverVerifiesSignature`: a body signed per `send-webhooks.md` (`X-OpenStreamer-Timestamp`, `X-OpenStreamer-Signature: sha256=…`) is counted, and a bad signature is refused and counted as such.
  - `TestEventsResume`: after a cut, it reconnects with `Last-Event-ID` and counts a `reset` frame.
  - `TestMintAddsToGuard`: each minted token is passed to `Guard.Add`.
  - `TestSetupIdempotent`.
  - `TestNoWrongPasswords`: no request ever carries a wrong password. The failed-login limiter is keyed by client IP and would lock out the soak itself.
- [ ] **Step 2: Run.** `go test -count=1 ./internal/soak/control/` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/control/ && golangci-lint run ./internal/soak/control/ && go test -cover ./internal/soak/control/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): the API client, the schedule, the webhook receiver and the event feed (M7)`

---

### Task 11: Judge, reports, verdict

**Files:**
- Create: `internal/soak/{judge,growth,report,verdict}.go` and tests

**Interfaces:**
- Consumes: Task 4's records, `Bounds`, `ComputeClock`.
- Produces:

```go
func Judge(r Records, p Plan, now time.Time) []Finding        // pure; IDs "F" + 4 digits, stable across calls
func Increase(v []float64) float64                            // counter increase, a drop is a reset
type Growth struct{ Base float64; Days []float64; Rising int }
func GrowthOf(at []time.Time, v []float64, start time.Time) Growth
func DailyReport(r Records, p Plan, day int, now time.Time) ([]byte, Severity) // Markdown; the worst severity open
type Verdict struct{ Pass bool; Reasons []string; Clock Clock; Findings []Finding }
func FinalVerdict(r Records, p Plan, uninstall []byte, now time.Time) (Verdict, []byte)
```

Rules:
- **Growth.** Take the hourly minimum of each series. `Base` is the median over [WarmUp, WarmUp+Baseline) after T0. `Days[d]` is the median of day d minus `Base`. Grade the largest day with its growth bound. `Rising` is the run of days, up to the last, each above the one before. `Rising ≥ 4` with the last day at or above a quarter of its S2 bound is S2, and S1 when that day is also at or above S2.
- **Planned windows.** A stall, a stream down, a conform window or a child exit inside a planned window of its stream is expected. After the window, `recovery` applies.
- **Failover.** `switch` and `failback` are read from `openstreamer_stream_active_input` of `s-fo` around each `failover` event.
- **Pauses.** After each pause span, `reboot-recovery` applies.
- **Restarts.** A new server `Start` on the same `Boot` without a `planned-restart` mark is `server-restart`.
- **Host starvation.** A finding in a minute with host `CPUBusy ≥ 0.95` or `MemAvail < 512 MiB` gets `Review: true` and does not stop the clock until a `grade` mark.
- **Sources.** An exit of `src-srtl` inside a planned window of `s-srtc` is expected. Any other finding of a stream whose source had a `source-exit` within 30 s before it gets `Review: true`, so the controller decides between `source-fault` and `confirmed`: a server defect can also end a source's connection.

The report has: clock (counted hours, pauses, uptime), rows (evidence, findings), growth tables, recovery times (max, p99), conform and decode counts, webhooks, sessions, scans, budgets (CPU, memory, disk, NVENC), grades, findings. It holds row IDs and numbers only.

`FinalVerdict` passes on D10's conditions, PTS-wrap evidence, and `uninstall`'s `webhook-file-size` and `secret` lines, which are the `key value` lines of Task 13.

- [ ] **Step 1: Write the failing tests** on synthetic records:
  - `TestIncreaseAcrossReset`: `Increase([]float64{5, 9, 2, 4})` is 4 + 2 + 2 = 8.
  - `TestGrowthFlat`: a flat RSS with a GC sawtooth gives growth near 0.
  - `TestGrowthLeak`: 2 MiB/h over 7 days gives S1 for `rss-growth`, about 300 MiB. 0.2 MiB/h with `Rising` 6 gives S2.
  - `TestJudgeStallOutsideWindow` and `TestJudgeStallInsideWindow`.
  - `TestJudgeSwitchAndFailback`: 25 s gives S2 `switch`.
  - `TestJudgeSuspendIsPauseNotStall`: a suspend span yields no `stall` and one `reboot-recovery` check.
  - `TestJudgeUnplannedRestartS1`.
  - `TestJudgeHostStarvedNeedsGrade`: `Review` is set. The clock is not stopped by it, and after a `grade` mark with `confirmed`, it is stopped.
  - `TestJudgeSecretS1`, `TestJudgeRowSilent`.
  - `TestReportNoSecret`: a report built from records whose findings came from a guarded scan holds no secret, checked with the guard.
  - `TestVerdictNeedsUptimeAndEpilogue`.
- [ ] **Step 2: Run.** `go test -count=1 -run 'TestIncrease|TestGrowth|TestJudge|TestReport|TestVerdict' ./internal/soak/` → FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/ && golangci-lint run ./internal/soak/ && go test -cover ./internal/soak/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): the judge, the daily report and the verdict (M7)`

---

### Task 12: `cmd/ossoak` and its docs

**Files:**
- Create: `internal/soak/control/orchestrate.go`, `internal/soak/control/orchestrate_test.go`, `cmd/ossoak/{main,init,preflight,run,report,mark,stop}.go`, `cmd/ossoak/main_test.go`, `docs/contribute/run-a-soak.md`
- Modify: `docs/reference/cli.md` (a `## ossoak` section with a `### ossoak <sub>` entry per subcommand), `docs/reference/packages.md` (row `cmd/ossoak`; the `internal/cliflag` row names `ossoak` too), `docs/contribute/_index.md` (link), `docs/releases/unreleased.md` (one line)

**Interfaces:**
- Consumes: Tasks 4, 6, 7, 8, 9, 10, 11; `cliflag.NewFlagSet`, `cliflag.Parse`.
- Produces the wiring of a run, which `ossoak run` and Task 15 share:

```go
package control

type Deps struct {
	Runner   load.Runner                 // load.Docker("docker"), or load.Host(ffmpeg) in Task 15
	Docker   string                      // "" skips StopAll and MediaMTX
	Exec     func(ctx context.Context, name string, args ...string) ([]byte, error)
	HTTP     *http.Client                // trusts $DATA/tls/ca.pem
	Unit     string                      // "openstreamer", or "" with PID
	PID      func(ctx context.Context) (int, error)
	Proc     string                      // "/proc"
	DiskPath string                      // "/var/lib"
	Speed    float64                     // 1 in production
}
func Orchestrate(ctx context.Context, dir string, newRun bool, d Deps) error
```

- Produces the command line:

| Subcommand | Flags | Does |
|---|---|---|
| `ossoak init` | `-data DIR -version V [-api HOST] [-nvenc] [-source-height N]` | `soak.Init` |
| `ossoak preflight` | `-data DIR` | checks: every port of `Plan.Ports.List()` free (bound and released at once on `127.0.0.1`); the three images present (`docker image inspect`); no `osv2-soak-*` container; no install (`/usr/local/bin/openstreamer`, `/etc/openstreamer`, `/var/lib/openstreamer`, `/srv/media` absent, and no user `openstreamer`); NVENC `sessionCount` 0 when `Plan.NVENC`; on AC power; ≥ 40 GB free; `MemAvailable` ≥ 6 GiB; 8 CPUs. One line per check, `ok` or `FAIL`; exit 1 on a FAIL |
| `ossoak run` | `-data DIR [-new-run]` | `control.Orchestrate` with the production `Deps`. It refuses unless the API's `/api/v1/version` equals the version of the current run (the last `run-start`, or `Plan.Version` for the first), or `-new-run` and a different version. Runs `StopAll`, MediaMTX, `Sources`, `Setup`, the players of every output row, `control.Run`, the churn players (1 min), `conform-long` (6 h), `decode-probe` (3 h, outputs without a token or passphrase), `docs` and `console-read` (1 h), the sampler (10 s), `Scan` (1 h) and `Judge` (1 min, new findings written), all into the ledger. Stops everything on SIGTERM |
| `ossoak report` | `-data DIR [-day N]` | prints `DailyReport` and writes `$DATA/reports/day-N.md`; exit 0 when no S1 or S2 is open, else 1 |
| `ossoak verdict` | `-data DIR` | prints `FinalVerdict`, reading `$DATA/uninstall.txt` when present; exit 0 PASS, 1 FAIL |
| `ossoak mark` | `-data DIR -kind clock-start\|stop-clock\|planned-restart` | writes a `Mark` |
| `ossoak grade` | `-data DIR -finding ID -severity none\|S3\|S2\|S1 -reason host-starved\|gpu-busy\|source-fault\|tool-fault\|by-design\|confirmed` | writes a `grade` mark |
| `ossoak stop` | none | `StopAll` |

The run records its own version from `debug.ReadBuildInfo` (`vcs.revision`, 12 hex) in `run-start`. Messages name a flag or a step, never a value or a path. Exit 2 is a usage error.

- [ ] **Step 1: Write the failing tests** in `cmd/ossoak/main_test.go`, through `run(ctx, args, stdout, stderr) int` with fakes:
  - `TestUsage`: exit 2, and the message names the flag, never its value (a host-path value is not echoed).
  - `TestInitThenPreflight` (fake exec and a temp layout).
  - `TestRunRefusesWrongVersion`.
  - `TestGradeNeedsReason`.
  - `TestReportExitCodes`.
  - `TestMarkKinds`.
  - `TestOrchestrateWithFakes` in `internal/soak/control/orchestrate_test.go`: a fake API (`httptest`, answering `/api/v1/version`, `/status`, `/metrics`, the edits), a fake runner, a fake exec and `Speed` 3600, for 5 s. The ledger then holds a `run-start` mark with the tool's revision, samples, progress of every output row, events of the schedule, and no secret. A second call with the API's version changed and `newRun` false is refused.
- [ ] **Step 2: Run.** `go test -count=1 ./cmd/ossoak/ ./internal/soak/control/` → FAIL.
- [ ] **Step 3: Implement**, then write the docs. `cli.md` gets the flags and subcommands (`TestFlagsDocumented`, `TestSubcommandsDocumented`). `run-a-soak.md` (`type: how-to`) has "Before you begin", "Steps" and "Check it worked": Task 16's commands with `$SOAK`, the daily check, a pause, a PATCH (D5), the epilogue and the uninstall. It links `soak-plan.md`.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./cmd/ossoak/ ./internal/soak/... ./docs/ && go vet ./... && golangci-lint run ./cmd/ossoak/ ./internal/soak/... ./docs/ && go test -cover ./cmd/ossoak/ ./internal/soak/control/` → PASS, ≥ 85 % each.
- [ ] **Step 5: Commit.** `feat(ossoak): the soak's command line, and how to run a soak (M7)`

---

### Task 13: The root scripts

**Files:**
- Create: `scripts/soak/{lib,install,uninstall,upgrade}.sh`, `scripts/soak/{install,uninstall,upgrade}.test.sh`, `internal/soak/scripts_test.go`

**Interfaces:**
- Consumes: Task 2's documented steps (`install.md`, `run-as-a-service.md`, `upgrade.md`); Task 6's `$SOAK` files (`openstreamer.yaml`, `tls/`, `scan.list`); the unpacked archive at `$SOAK/release/open-streamer-<version>-linux-amd64/`.
- Produces:
  - `install.sh SOAK`: as root only. It refuses when any target of the layout exists or the user `openstreamer` exists, and when the archive's `openstreamer -version` differs from `plan.json`'s version. Then, in the docs' order: `useradd --system --user-group --home-dir /var/lib/openstreamer --no-create-home --comment 'osv2 soak' openstreamer`; the directories, plus `/var/lib/openstreamer/assets` and `/var/lib/openstreamer/webhooks`; the binary; the bundle; the config, 0600; the TLS pair; the unit, exactly the page's, without `AmbientCapabilities`, since every port is high; `systemctl daemon-reload`; `systemctl enable --now openstreamer`; the `healthz` check.
  - `upgrade.sh SOAK VERSION`: `upgrade.md`'s steps from `$SOAK/release/open-streamer-VERSION-linux-amd64/`.
  - `uninstall.sh SOAK --yes`: refuses unless the user's comment is `osv2 soak`. Then stops and disables the unit, and prints `key value` lines: `dvr-bytes`, `webhook-file-bytes`, `webhook-file-limit` (4 × 1048576), and `secret` (the count of files holding a line of `scan.list`, from `grep -rlF -f`). Then it removes exactly what `install.sh` created.

  Each script prints one line per step done, never a path or a value. The paths are prefixed by `$OSSOAK_ROOT`, which is empty in production, for the tests. Commands are found on `PATH`.

- [ ] **Step 1: Write the failing tests.** Each `.test.sh` builds a fake root and shims (`useradd`, `userdel`, `getent`, `id`, `systemctl`, `chown`, `curl`), then asserts:
  - the order of steps, which mirrors the docs' code blocks, read from the pages: a docs change fails the test until the script follows;
  - the refusals: not root, the layout exists, another user's comment, a version mismatch;
  - that nothing is changed after a refusal;
  - that uninstall removes nothing outside the list;
  - that the `key value` output is as specified.

  `TestSoakScripts` in `internal/soak/scripts_test.go` runs every `scripts/soak/*.test.sh` with `sh`.
- [ ] **Step 2: Run.** `go test -count=1 -run '^TestSoakScripts$' ./internal/soak/` → FAIL.
- [ ] **Step 3: Implement** in POSIX `sh` (`set -eu`, `LC_ALL=C`), with the shared helpers in `lib.sh`.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/ && sh -n scripts/soak/*.sh` → PASS.
- [ ] **Step 5: Commit.** `feat(soak): install, upgrade and uninstall scripts that follow the docs (M7)`

---

### Task 14: [console] The 24-hour tab

**Files (console repo, branch `m7/soak-tab` from its `origin/main`):**
- Create: `e2e/soak-tab.spec.ts`

**Interfaces:**
- Consumes: Task 6's `console-tab.json` keys (`OSC_SOAK_URL`, `OSC_SOAK_USER`, `OSC_SOAK_PASSWORD`, `OSC_SOAK_HOURS`, `OSC_SOAK_OUT`), loaded through `OSC_E2E_ENV_FILE` and `e2e/envfile.ts`.
- Produces: `$OSC_SOAK_OUT/console-tab.jsonl`, one line each 10 min: `{"at":…,"heap":<usedJSHeapSize>,"nodes":<DOM nodes>,"rundown":<rows shown>,"reconnects":<count>}`. Task 11's `console-heap` bound reads it.

- [ ] **Step 1: Write the spec** (it is its own test). It is skipped unless `OSC_SOAK_URL` is set. It signs in as the viewer, sets idle sign-out to Off, opens the rundown, and samples every 10 min for `OSC_SOAK_HOURS`. Its timeout is set from the hours. It asserts that the rundown is visible at every sample, and after a server restart again within 60 s.
- [ ] **Step 2: Run it short** against `npm run e2e:local`'s harness server with `OSC_SOAK_HOURS=0.05` → PASS, with 1 line written. Without the env, it is reported as skipped in `npm run e2e`.
- [ ] **Step 3: Gate.** `npm run ci` in `node:24.22.3-bookworm` → exit 0.
- [ ] **Step 4: Commit** `test(e2e): a soak tab that samples the console for hours (M7)`, open the pull request, and merge it when green.

---

### Task 15: A short soak end to end, and the merge into `main`

**Files:**
- Create: `internal/e2e/soak_test.go`

**Interfaces:**
- Consumes: Task 12's `control.Orchestrate` and Tasks 4 to 11; e2e's `startServer`, `testpeer.Require(t, "ffmpeg", "srt")`, `testpeer.OSTranscoder`.

- [ ] **Step 1: Write `TestSoakShort`.**
  - `soak.Init` with free high ports, the temp layout, no NVENC and `SourceHeight` 240. Start the server in-process from its config.
  - `control.Orchestrate` with `Deps{Runner: load.Host(ffmpeg), Docker: "", Unit: "", PID: the test process, Speed: 240}` for 45 s. There is no MediaMTX, so `soak.Init`'s `Without` leaves out `s-rtsp`, `s-hls` and `s-fo`, and `Plan.Active` turns off the rows that need them, `out-push` among them.
  - With `OS_TRANSCODER` set, `abr-sw` runs, otherwise `Without` leaves it out too.
  - Then `soak.Judge`: no finding. A source stopped outside any planned window gives a `stall` finding. The ledger holds no secret: `Guard.Find` over every file is empty.
- [ ] **Step 2: Run.** `go test -race -count=1 -run '^TestSoakShort$' ./internal/e2e/` → PASS, about 60 s. Also run it on the CI peers: `make test-ci-peers ARGS='-run ^TestSoakShort$ ./internal/e2e/'` → PASS.
- [ ] **Step 3: The whole-branch gate** on `m7/soak`: `make check && make test-pinned && make cover && make covercheck` → PASS. Then a final review of the branch (superpowers:requesting-code-review), with fix rounds up to 10.
- [ ] **Step 4: Commit and merge.** `test(e2e): a short soak against the server (M7)`. Open the pull request `m7/soak` into `main`, and merge it when CI is green.

---

### Task 16: Day 0

**Files:** none in the repo. Everything goes to `$SOAK`.

**Interfaces:**
- Consumes: Task 15 merged; the release `v2.0.0` (or the PATCH of D15); stop points SP-A to SP-D.
- Produces: an installed server, a running `ossoak`, the `clock-start` mark.

- [ ] **Step 1: Build the tool** from a clean checkout of `origin/main`: `go build -o bin/ossoak ./cmd/ossoak`.
- [ ] **Step 2: Ask SP-C and SP-D** (both optional; default no to each).
- [ ] **Step 3: Download and check** (an in-plan download):
  ```sh
  SOAK=$HOME/osv2-soak
  gh release download v2.0.0 -R ntt0601zcoder/open-streamer -p 'open-streamer-v2.0.0-linux-amd64.tar.gz' -p SHA256SUMS -D "$SOAK/release"
  (cd "$SOAK/release" && sha256sum -c --ignore-missing SHA256SUMS && tar -xzf open-streamer-v2.0.0-linux-amd64.tar.gz)
  "$SOAK/release/open-streamer-v2.0.0-linux-amd64/openstreamer" -version
  ```
  Expected: `OK`, then `v2.0.0`.
- [ ] **Step 4: Init and preflight.** `bin/ossoak init -data "$SOAK" -version v2.0.0 -nvenc`, then `bin/ossoak preflight -data "$SOAK"` → every line `ok`. If the NVENC line fails, go to SP-B. Re-run `init` without `-nvenc` only on the user's answer, after removing `$SOAK`'s init files, which hold no evidence yet.
- [ ] **Step 5: SP-A.** The user runs the install. Then `systemctl is-active openstreamer` → `active`, and `curl -s http://127.0.0.1:28081/healthz` → `{"status":"ok"}`.
- [ ] **Step 6: Start the tool:**
  `systemd-run --user --unit=osv2-soak --collect -p Restart=on-failure -p RestartSec=10 "$PWD/bin/ossoak" run -data "$SOAK"`
- [ ] **Step 7: Calibrate.** After 60 min, `bin/ossoak report -data "$SOAK" -day 0` → exit 0, every row with evidence, budgets within D2. If over budget: `systemctl --user stop osv2-soak`, set `SourceHeight` to 270 in `plan.json` (the one edit allowed by hand, recorded in the next `run-start`), and start again. If still over, ask the user, in Vietnamese, which rows to drop.
- [ ] **Step 8: Start the clock.** `bin/ossoak mark -data "$SOAK" -kind clock-start`. Report T0 to the user, in Vietnamese.

---

### Task 17: Days 1 to 7, and the PATCH loop

**Files:** fixes on `main`, by pull request, as each finding needs.

- [ ] **Each day k, at T0 + 24k h:**
  1. `bin/ossoak report -data "$SOAK" -day k`, and `systemctl --user is-active osv2-soak`.
  2. For each finding with `Review`, grade it with `ossoak grade`, with the reason and the evidence the report shows. For each S1 or S2, confirm it or grade it down, with the reason.
  3. Each S3 becomes a backlog bullet or a docs fix pull request.
  4. Tell the user, in Vietnamese: the day, counted hours, findings, grades and budgets.
- [ ] **On a confirmed S1 or S2 (the clock stops):**
  1. `ossoak mark -kind stop-clock`. Keep the server running. Take `/debug/pprof/heap` and `/debug/pprof/goroutine?debug=2` as the editor into `$SOAK/profiles/`, which is never committed.
  2. Fix on a branch from `main` with superpowers:systematic-debugging and superpowers:test-driven-development: a failing test first. Open the pull request into `main` and merge it when green.
  3. Withdraw the failed candidate (SP-F3), and in the same or the next pull request move its notes back (`contribute/release`, "Withdraw a candidate").
  4. Bump: `VERSION` to `v2.0.N`, and rename `docs/releases/unreleased.md` (`contribute/release`, "Bump the version"). Then the release pull request into `release`: SP-F1, where the user merges it. Watch the run (45 to 70 min). Download and check the PATCH as in Task 16 Step 3.
  5. SP-F2, the upgrade. Then `systemctl --user stop osv2-soak`, and Task 16 Step 6's `systemd-run` line again with `-new-run` added. After the calibration hour, `clock-start` again: the 7 days start from zero on the PATCH (D5).
- [ ] **On a pause** (a reboot, suspend, logout or tool crash): restart `osv2-soak` if it is not running. The next report shows the `reboot-recovery` result. A planned reboot is announced by the user (SP-E).
- [ ] **On a tool defect:** fix it on `main`. When the fix changes a judge rule, `ossoak report` judges the stored records again with the new rule. Restarting `ossoak` is a pause, and the clock goes on.

---

### Task 18: Epilogue, verdict, uninstall

- [ ] **Step 1: The console tab, at T0 + 144 h or later:**
  `docker run --rm --name osv2-soak-console --network host -u "$(id -u):$(id -g)" -v <console checkout>:/work -v "$SOAK/console-tab.json":/env.json:ro -v "$SOAK/console":/out -w /work -e OSC_E2E_ENV_FILE=/env.json <PinnedImages().Playwright> npx playwright test e2e/soak-tab.spec.ts --project main`
  The console checkout is at its `origin/main` with `npm ci` done, and the console repo's `scripts/e2e-local.sh` has the exact form.
- [ ] **Step 2: Planned restart, once the clock is Done** (at hour 168 or later): `ossoak mark -kind planned-restart`, then SP-G. Expected in the next report: `restart-recovery` under 120 s, the tab back within 60 s, and `openstreamer_event_feed_subscribers` back to its value before.
- [ ] **Step 3: Stop the load** once the tab has ended: `systemctl --user stop osv2-soak`, then `bin/ossoak stop` → prints `0` containers left.
- [ ] **Step 4: SP-H**, the uninstall, its output saved to `$SOAK/uninstall.txt`.
- [ ] **Step 5: Verdict.** `bin/ossoak verdict -data "$SOAK"` → `PASS`, exit 0. If FAIL, the reason decides: a server finding goes back to Task 17's PATCH loop, and a missing condition such as the uptime extends the run. Give the user the verdict and the day reports, in Vietnamese. `$SOAK` stays on the host as the evidence. Nothing of it is committed.

---

### Task 19: Promotion (M6r Task 18)

**Interfaces:**
- Consumes: Task 18's PASS for version V (`v2.0.0` or the PATCH).

- [ ] **Step 1: Precheck.** `gh api repos/ntt0601zcoder/open-streamer/environments/github-pages/deployment-branch-policies --jq '.branch_policies[] | "\(.type) \(.name)"'` lists `tag v*`. If not, SP-J first.
- [ ] **Step 2: Run M6r Task 18 as that plan says,** with V in place of `v2.0.0`: S9 (the user promotes), `Promoted` green with `tag=V`, S10 (immutable releases), and its closing pull request marking the release done in the M7 row. When V is a PATCH, S9 and S10 are asked, not taken as pre-approved, and S10's text says that the earlier candidates stay mutable.
- [ ] **Step 3: Check.** `gh release view V -R ntt0601zcoder/open-streamer --json isPrerelease,isLatest` gives `false` and `true`. `https://ntt0601zcoder.github.io/open-streamer/latest/` serves V's docs.

---

### Task 20: Retire `rebuild`, and close M7

**Files:**
- Modify: `.github/workflows/ci.yml` (`pull_request: branches: [main]`), `internal/release/workflow_test.go`, `docs/contribute/testing-and-ci.md` (line "into `main` or `rebuild`"), `docs/contribute/release.md` ("into `main` and `rebuild`"), `docs/REBUILD_PLAN.md` (M7 row done, with the soak's summary; the backlog's "A panic in one stream's goroutines" item gets the soak's evidence, such as "no panic in 7 days of V", and stays open)

- [ ] **Step 1: Write the failing test** `TestCITriggers` in `internal/release/workflow_test.go`: `ci.yml`'s `on.pull_request.branches` is exactly `[main]`.
- [ ] **Step 2: Run.** `go test -count=1 -run '^TestCITriggers$' ./internal/release/` → FAIL.
- [ ] **Step 3: Edit** the four files above. Then `grep -rn` for the branch name: `rebuild` remains only as the edit outcome, in REBUILD_PLAN's history and in the plans.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/release/ ./docs/ && make test-pinned` → PASS.
- [ ] **Step 5: Commit** `ci: pull requests into main only; rebuild is retired (M7)`, open the pull request into `main`, and merge it when green.
- [ ] **Step 6: Stop points.**
  - Check `gh pr list -R ntt0601zcoder/open-streamer --base rebuild --state open` → empty, and that the console's `e2e` job names `main`: its PR #7 merged, which is M6r Task 16 Step 3.
  - SP-K, with M6c's commands. Read the policies back.
  - SP-L: `git push origin --delete rebuild`, only on the user's yes.
  - SP-M: ask again about `.gitguardian.yaml`.
- [ ] **Step 7:** Tell the user, in Vietnamese, that M7 is done.

---

## Open questions for the user

Each has the default the plan is written on, and its cost if wrong.

1. **Q1. Soak `v2.0.0` exactly, or a PATCH first?** *Default:* `v2.0.0`, unless Task 5 finds an S1 or S2 product defect (D15). *Cost if wrong:* a known defect soaked for 7 days restarts the clock anyway.
2. **Q2. Withdraw a candidate that fails the soak?** *Default:* yes, with "Withdraw a candidate" (SP-F3). *Cost if wrong:* keeping it leaves a 404 in every later version menu.
3. **Q3. Homelab scrape (SP-C)?** *Default:* no. *Cost if wrong:* no Grafana panels. The reports hold every number, and saying yes later needs a re-install.
4. **Q4. Linger (SP-D)?** *Default:* no. *Cost if wrong:* a logout pauses the soak and lengthens it.
5. **Q5. Suspend and power.** *Default:* the user keeps the laptop on AC power with suspend off for about 8 days. Otherwise each sleep is a pause. *Cost if wrong:* many pauses lengthen the soak, and a sleep at the wrong moment can split the 96 h uptime.
6. **Q6. NVENC during the soak.** *Default:* `abr-nv` holds 2 sessions for 7 days, and `make test-nvenc` waits. *Cost if wrong:* if the user needs the GPU, `abr-nv` falls (no fallback) and a finding follows. SP-B's answer can drop the row.
7. **Q7. Keep the soak install after the verdict?** *Default:* no, it is uninstalled (D17). *Cost if wrong:* a re-install for any later look.
8. **Q8. GitGuardian (SP-M).** *Default:* leave it, as today. *Cost if wrong:* every pull request keeps a red, non-required GitGuardian check.
9. **Q9. Laptop or another host (D1).** *Default:* the laptop. *Cost if wrong:* as D1.

## Self-review

- **Spec coverage.**
  - Every M7 item has a task: the soak plan and tooling (4, 6 to 15), the 7 days (16 to 18), promotion (19), v1's files (1: already gone), `rebuild` (20), the console follow-ups (3, 14), the backlog and the flakes (1, 5, 20).
  - The rows the hand-overs require are named rows: `docs` (M6c), `runtime-churn` and `template-rebuild` (M6.5), `console-tab` (M6b).
  - GitGuardian is SP-M. The REBUILD_PLAN gates "before M7 if the soak uses VLC" and "if it uses GStreamer" do not fire, since the soak uses neither (D9).
- **Types.** The names in the Interfaces blocks are used as written by later tasks: `soak.Records`, `Plan`, `Guard.Add`, `load.Spec`, `control.Sources`, `player.Target`, `ComputeClock`, `FinalVerdict`. `control.Orchestrate` (Task 12) is the one place that wires them, for `ossoak run` and for Task 15 alike.
- **Proportion.** The code blocks are signatures. The only bodies are the root scripts' steps, which the docs fix, and the growth rule.
