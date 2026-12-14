# M7: Soak and Cutover Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Write a v2 soak plan and its tooling, soak the published `v2.0.0` pre-release on this laptop for 7 days with no S1 or S2 finding (a PATCH that fixes a finding restarts the 7 days), then promote the build that passed and retire what v1 and the `rebuild` branch left behind.

**Architecture:** The soak plan is a page of the docs site (`docs/contribute/soak-plan.md`, a reference page), and the code holds the same rows and bounds as data (`internal/soak`): a docs test compares the two as sets. One Go tool, `cmd/ossoak`, built from `main`, drives the load against a server installed from the release archive under systemd, exactly as the operator docs say. The load is ffmpeg sources and MediaMTX in `osv2-soak-*` containers, and long-lived and churn players written in Go on the repo's own clients and conform readers. A heartbeat sample every 10 s, on the wall clock's multiples of 10 s and whatever fails, goes into one JSONL ledger per day outside the repo; one streaming, incremental judge reads it, live and for every report, with memory that does not grow with the run. Root steps are POSIX `sh` scripts that the user runs with `sudo`, at stop points, after a rehearsal of the whole load without root.

**Tech Stack:** Go 1.26.12 (`go.mod`; host Go 1.27.2, so `make test-pinned` before each push, and the soak tool is built with `GOTOOLCHAIN=go1.26.12`), the standard library, this module's packages (`internal/conform`, `internal/metrics/metricstest`, `internal/config`, `internal/spec`, `internal/auth`, `internal/redact`, `internal/cliflag`, `pkg/hls`, `pkg/dash`, `pkg/mpegts`, `pkg/unwrap`, `pkg/rtmp`, `pkg/rtsp`) and its approved dependencies only (gosrt, mp4ff, `go.yaml.in/yaml/v3`); POSIX `sh`; Docker with images already present, pinned by digest (`soak.PinnedImages`):

| Image | Digest |
|---|---|
| `linuxserver/ffmpeg:8.0.1` | `sha256:c72eaf699cb104e84c5292ee9b2a65bf3110738dec113d7cfcef02d7bc21b056` |
| `bluenviron/mediamtx:1.21.3` | `sha256:59e43552f3be43695b70c19424dc2a42fcec18075f88d91561a24ac5d70a586c` |
| `mcr.microsoft.com/playwright:v1.65.1-noble` | `sha256:1507cbfc550a63a6b7396791ca4f00df17beb56342d2447b3f106c306f525579` |
| `node:24.22.3-bookworm` (console tasks only) | `sha256:49f7adaf9f1574bc45c20ea317139b39a59d7e758d0e93745e112fd85cb42623` |

The console repo for its two follow-ups.

**Spec:** `docs/REBUILD_PLAN.md`: the M7 row (section 5), "Hand-over to M7", the backlog. The M6c plan's "Hand-over: M7" (`docs/superpowers/plans/2026-12-07-m6c-docs.md`). The M6r plan's Task 18 and "Hand-over: M6c, M6t, M7" (`docs/superpowers/plans/2026-12-08-m6r-release-flow.md`). The M6.5 and M6b hand-overs' soak rows (runtime-stream churn, template rebuild, a console tab for 24 h). The controller's rulings of 2026-12-14, recorded below as Decisions D1 to D8. v1's soak plan (`git show 13e955d:docs/SOAK_TEST_PLAN.md`) and tooling (`d33cc2e`) are reference for **what** to measure only. Review rounds 1 to 7 of this plan, resolved in "Resolutions" at the end.

## Global Constraints

- Never bind ports 554, 1935 or 8554. Tests use `127.0.0.1:0` or a free high port. Every listener of the soaked server, of the soak's containers and of every listening input URL is on `127.0.0.1`, on the ports of the Ports table below. None is in the kernel's ephemeral range (32768 to 60999). None is a fixed port of the test suite (11935, 15000, 15001, 18000, 18001, 18554, 19000, 19350 to 19355, 19359, 19361 to 19364, 19999).
- Containers: named `osv2-soak-<name>` from a fixed, reused set of names, run with `--rm`, `--network host`, `--pull never` and `--log-driver none`, from images given by digest. ffmpeg runs with `-nostats -loglevel error`. The sources and MediaMTX run detached, labelled with their spec's hash, and outlive a restart of `ossoak`, which adopts them (D21). Publishers and probes live only as long as the `ossoak` that started them; at its start, `ossoak` removes every `osv2-soak-*` container it cannot adopt, and `ossoak stop` removes them all. The one container of the soak outside that prefix is the console tab, `osv2-console-soak-tab` (Task 18), so that a restart of `ossoak` never stops it; it is started and stopped by hand. Never touch caddy, grafana, prometheus, alloy, vector, pyroscope, victorialogs, cadvisor, node-exporter, nvidia-gpu-exporter, or another session's `osv2-*` container, such as `osv2-mtx-m2c`. Any change to the homelab stack is a stop point.
- NVENC: at the moment of each NVENC use (the rehearsal, `install.sh`, `upgrade.sh`), `nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader` prints `0`; the scripts refuse otherwise (stop point SP-B). The GTX 1650 has a per-host session limit. The soak holds exactly 2 sessions. `make test-nvenc` is not run while the soak runs.
- No secret, token, header value, password hash or host path in any log, metric, report, record, error, doc or committed file. Only a 422 may echo an operator-written config value. `ossoak` never records a URL. It records row IDs and fixed category words only. Its writer refuses any line that holds a value it knows to be secret, or a path of the install layout.
- The user's email and host paths never appear in committed files. The plan and the docs write the soak data directory as `$SOAK`, which is `$HOME/osv2-soak`, and the rehearsal's as `$SOAKR`, which is `$HOME/osv2-soak-rehearsal`.
- Never copy v1 code or text. v1's soak plan and `bench/soak` are reference for what to measure only. Never use bluenviron or lal libraries (the MediaMTX image as a peer is allowed).
- No new Go or npm dependency.
- Claude cannot run `sudo`. Anything that needs root is a script under `scripts/soak/` that the user runs at a stop point. Each such script prints what it changed and never prints a path or a secret.
- Process: subagent-driven, implement → review → fix, at most 10 rounds per task. Waves of at most three tasks with disjoint files. In `internal/soak`, Task 4 owns `helpers_test.go`; every later task keeps its test helpers in its own `_test.go` files, named with its prefix (`lt` for Task 4b, `it` for 6, `jt` for 11, `st` for 13), so parallel tasks never declare one name twice. Every task has a test-first step and an exact gate. After each wave merges into `m7/soak`, `make cover && make covercheck` passes there, so a package under 90 % cannot pull the repository's total under its threshold late. Commits end with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`. Work merges into `main` by pull request with a merge commit. CI runs on pull requests into `main`.
- Docs: every page holds to `docs/contribute/style-guide.md` (`go test ./docs/`). A new binary, package, flag or subcommand gets its entries in `docs/reference/cli.md` and `docs/reference/packages.md`. No digest, being 64 hex digits, may appear on a page: pages name the file that pins it.
- Questions to the user are asked in Vietnamese. Never push a `v*` tag by hand. A release goes through the release flow only (`docs/contribute/release.md`).
- While the soak clock counts, every test run on this host runs as `nice -n 19 env GOMAXPROCS=3 …`, and the Docker test targets are not run at all: `make test-ci-peers`, `make test-transcode`, `make ostranscoder`, `make console-smoke`, `make docs-offline` and `make test-nvenc` (`nice` does not reach a container). Full suites run in CI. While the clock is stopped they may run, and the judge's host-starvation rule (D11) grades what they cause.
- Freeze (D19): from Task 16 to the verdict, product code reaches `main` only as a soak fix.
- One Open Streamer on the host. While the rehearsal or the soak runs, no other `openstreamer` or `ostranscoder` process runs here, and no user unit file named `openstreamer*` exists that could start one at the next login or reboot. The `v2.0.0` preview (the user unit `openstreamer-preview.service`) is uninstalled first (SP-R, D24), and `ossoak preflight` fails otherwise. The plan and the docs name that unit, never its paths.
- Bug workflow: a bug that the user reports gets an issue, then a fix. A finding of the soak, found by Claude, is fixed directly, with no issue.

## Review Focus

1. **The server hangs, the laptop sleeps or reboots, or `ossoak` stops.** A deadlocked server stays alive, so systemd does not restart it, and every read times out. Closing the lid suspends the host: wall time jumps, the monotonic clock does not, and every socket breaks. The expected result: a hang is an `api-down` finding while the heartbeat goes on, never a pause; a suspend, a reboot or a restart of `ossoak` is a pause plus a recovery check, not a storm of stalls; a restart of `ossoak` neither restarts the sources nor splits the run, nor forgets what the scheduler had toggled; a deadlocked `ossoak` exits, so systemd restarts it. *Pinned by:* Task 4b's `TestClockAPIDownIsNotPause`, `TestClockSuspendPauses`, `TestClockRebootPauses` and `TestClockResumePauses`, Task 7's `TestTakeAlwaysReturnsHeartbeat`, Task 9's `TestAdoptMatchingContainer`, Task 10's `TestSchedulerDerivesStateAtStart`, Task 11's `TestJudgeAPIDownS1`, `TestJudgeSuspendIsPauseNotStall`, `TestJudgeRebootWindow`, `TestJudgePauseHidesNoCrash` and `TestRejudgeSpansResumes`, and Task 12's `TestWatchdogExits`.
2. **A secret reaches the soak's own records through a library's error text.** The conform readers, `pkg/rtmp`, `pkg/rtsp` and gosrt quote URLs, some redacted and some not, and a URL carries a play token, an SRT passphrase or a canary. The expected result: records hold category words only; the writer refuses a line with a known secret or a layout path and writes a `guard` record in its place, which the judge grades as `secret` S1 (a refused heartbeat is written without the offending fields, so it is never a pause); the soak's own vocabulary (`play-token`, `secret-scan`, `token-expired`) passes; and so does the server's own redaction (`redact.Mask`, `xxxxx`) and the API's field names (`token_id`, `token_expires_at`), so a clean server files no `secret` by construction. *Pinned by:* Task 4b's `TestGuardRefusesKnownSecrets`, `TestGuardPassesSoakVocabulary`, `TestGuardPassesServerRedaction`, `TestGuardPassesAPIBodies` and `TestRefusedHeartbeatIsSecretNotPause`, and Task 8's `TestCategoryNeverQuotes`.
3. **Timestamps that wrap and counters that reset.** MPEG-TS time wraps every 26.5 h and RTP time every 13.25 h; the per-generation counters start at 0 at each rebuild, and every counter at a restart. Read naively, each is a huge jump. The expected result: wraps are unwrapped and counted, a jump in output time is a finding, and counter increases are counted the Prometheus way. *Pinned by:* Task 8's `TestTSPlayerCountsWrapNotJump` and `TestTSPlayerCountsJump`, and Task 11's `TestIncreaseAcrossReset`.
4. **Developer work on the same host during the soak.** Tests at full CPU starve the server, e2e tests bind fixed ports, and test containers are also `osv2-*`. The expected result: no port of the soak is a test port, a starved minute does not count toward the clock, a finding during starvation waits for the controller's grade, and `ossoak stop` removes only `osv2-soak-*`. *Pinned by:* Task 4's `TestPortsAvoidReserved`, Task 4b's `TestClockStarvedMinutesNotCounted`, Task 11's `TestJudgeHostStarvedNeedsGrade` and Task 9's `TestStopRemovesOnlySoakContainers`.
5. **The soak itself grows.** Seven days of JSONL (about 1.5 GB), players that could keep frames, conform captures that hold every frame, and a judge that could load the ledger whole. The expected result: the judge and the reports stream the ledger, their heap does not scale with the sample count, `ossoak`'s own RSS is a bound, players keep no frames, and conform windows are bounded in time and in number: at most two at once outside a wrap, and at a wrap one more for each `WrapRows` row whose wrap is due (seven at most, for under 3 minutes about every 26.5 h, about 150 MB in all, well under `tool-rss`). *Pinned by:* Task 4b's `TestScanLedgerStreams`, Task 11's `TestJudgeMemoryFlat`, Task 8's `TestTSPlayerKeepsNoFrames` and `TestChurnBounded`, and Task 12's `TestConformWindowsAtMostTwo` and `TestConformWrapCoincident`.
6. **The verdict logic around boundaries.** A run spans tool restarts (resumes) and starts at a new run only; findings before `clock-start` are calibration, not verdict, but a condition still present at `clock-start` counts from then; a planned restart excuses the recovery list until `restart-recovery` closes its window, and the end of every pause excuses the same list less `server-restart` (and less `transcoder-exit` on the same boot) until `reboot-recovery` closes it, so a crash while `ossoak` was down is still filed, on the same boot or on a new one (`NRestarts` above 0 in its first heartbeat), and the soak starts no operation of its own inside either window; marks written by another process (`ossoak mark`, `grade`) reach the live judge; DVR's chunk rotation is inside its bound; a dead player is no evidence. And two steps of the epilogue cannot be undone: the planned restart ends the uptime, every generation and every child's span, and the uninstall removes the install. So the verdict is asked before each of them, and must then lack nothing but what that step itself adds; a verdict first asked after them finds a short span when nothing can be extended any more. Read wrong, each makes the verdict pass or fail by construction. *Pinned by:* Task 11's `TestRejudgeSpansResumes`, `TestJudgeIgnoresPreClockStart`, `TestJudgeEpisodeSpanningClockStartCounts`, `TestJudgePlannedRestartWindow`, `TestJudgeRebootWindow`, `TestJudgePauseHidesNoCrash`, `TestJudgeDVRSize`, `TestVerdictEvidencePerKind`, `TestVerdictBeforeEpilogue` and `TestJudgeCheckpointEqualsRejudge`, Task 10's `TestSchedulerHoldsInRecovery`, and Task 12's `TestGateHoldsRows`, `TestLiveJudgeSeesForeignMarks` and `TestVerdictStages`.
7. **Checks that pass with no data, or fail on every run.** A wrong PID makes every `/proc` read fail: RSS, threads and CPU read as flat zeros, every growth bound passes, and a run of samples with `Start` 0 looks like one long uptime. The sessions route lists publishers, the soak's own sources, and inferred sessions that outlive their players, so "route equals players" fails every hour. And `op-leak` compares two heartbeats around an operation: read beside another row's edge (a runtime stream that starts a minute later, a churn player's session that the server keeps for 30 s), their difference is that row's, so the bound files a false S2 on every run, or hides the leak it exists to show. And a bound that no rule reads never files: the hourly checks wrote records that the judge had no rule for, so two S1 security bounds (`auth-open`, `token-bypass`) could pass unjudged, while a check that judged itself, without the marks, the pauses and the windows of the ledger, filed the planned restart's DVR hole on every run, and the first `/docs/` read of a restarted server, which builds the site, as a slow read. The expected result: a measure row has evidence only when its fields were read, the uptime counts only samples whose `/proc` read succeeded, `sample-blind` grades a persistent failure, and the session rules compare what must agree: players ⊆ play sessions, and the route's play sessions = `openstreamer_stream_sessions`, per stream and output; and `op-leak` reads only quiet beats that the timetable keeps clear, and drops a unit whose two ends do not agree (D23); every bound of the table has a rule that files it, a check records and only the judge judges, a DVR gap is judged once against the windows and pauses of the whole run, and the first `/docs/` read of each server process is not graded. The same holds for evidence that a clean run cannot collect: a read that comes once a minute (`gpu`, `clock`) is counted against its own cadence, not against every heartbeat; and the `WrapRows` rows wrap within seconds of one another, so each of them gets its `conform-wrap` window at the same wrap, or the verdict fails on day 7 by construction. *Pinned by:* Task 4's `TestTimetableQuietBeats`, Task 4b's `TestClockDone` (its blind case), Task 10's `TestScheduleOpWindowsClear`, Task 11's `TestJudgeSampleBlind`, `TestVerdictProcBlindFails`, `TestJudgeSessionsIgnoreForeignSessions`, `TestJudgeSessionsMissingPlayer`, `TestJudgeOpLeak`, `TestEveryBoundFiles`, `TestJudgeChecks`, `TestJudgeDVRGap`, `TestJudgeDocsFirstRead` and `TestVerdictEvidencePerKind`'s minute rows, Task 7's `TestTakeMinuteReads`, and Task 12's `TestHourlyChecks` and `TestConformWrapCoincident`.

---

## Decisions

Each is the controller's ruling (D1 to D8) or this plan's (D9 to D24). Each has its cost if wrong, so the user can overturn it.

- **D1. Where.** The soak runs on this laptop, against the published `v2.0.0` linux-amd64 archive, downloaded and checked against `SHA256SUMS`. It is installed the way `docs/how-to/run-as-a-service.md` and `docs/getting-started/install.md` say: the systemd unit, the user `openstreamer` and the install layout. `scripts/soak/install.sh` and `uninstall.sh` hold the root parts, and the user runs them with `sudo` (SP-A, SP-H). Today's docs install only a build from source, so Task 2 adds the archive path first. Any other awkward step found during the install is an S3 finding, fixed in the docs. *Cost if wrong:* a laptop is not a server. Sleep, Wi-Fi and the homelab share the host, and it upgrades itself: `unattended-upgrades` is on with the security origins and Docker's live-restore is off, so a Docker upgrade ends every source at once and an NVIDIA driver upgrade breaks new NVENC sessions until a reboot (SP-A asks the user to hold them; Task 17 says how each is graded). A dedicated host would give cleaner numbers but needs hardware this plan does not have.
- **D2. Load.** A mix sized for 8 CPUs and 14 GiB, with headroom: every input kind, every output, one x264 ladder and one NVENC ladder that are never rebuilt, one small x264 ladder that is (`abr-churn`), DVR, failover and its flapping, templates, an autopublished runtime stream, play tokens, webhooks, the console and `/docs/`, scheduled edits and reloads, reconnect storms, and long-lived plus churn players (the Soak design section below). Budgets: the soak as a whole, server, transcoders, sources, MediaMTX and `ossoak`, averages at most 4.5 cores and at most 5 GiB. Host `MemAvailable` stays at or above 3 GiB. The soak's data and DVR stay under 4 GB, and the host keeps at least 40 GB free. The budgets are for a host that runs no other Open Streamer: the `v2.0.0` preview's x264 ladder alone took about 2 of the 8 cores, so it goes first (D24). *Cost if wrong:* a lighter load hides contention bugs, and a heavier one makes host starvation the main finding.
- **D3. Tooling.** Go, in this repository: `cmd/ossoak` and `internal/soak` with its subpackages `sample`, `player`, `load` and `control`. Not `bench/soak`: `TestEveryPackageListed` and the layout rule allow only `cmd/`, `internal/` and `pkg/`, and the tool reuses `internal/conform` and `internal/config`, which `pkg/` may not import. It is unit-tested and covered like any package (file 80, package 85, and `make covercheck` after each wave so that the total stays at 90), and Task 15 runs a short soak end to end in `internal/e2e`. *Cost if wrong:* a script would be quicker to write, but it could not share the conform rules, and its correctness would be unproved.
- **D4. Severity.** S1: a crash or unplanned restart, a server that does not answer for 60 s, data loss or corruption, a stream that does not recover within its bound, unbounded growth of memory, CPU, FDs, goroutines, threads, series or disk, or a security rule broken. S2: a degradation with a workaround, such as a recoverable stall beyond its bound, a conform violation, a jump in output time, a leak trend below the S1 bound, a wrong metric, or a missed or dropped event. S3: cosmetic, docs, log noise. Every class has a measured bound (the Bounds table). The 7 days pass only with no S1 or S2 left after grading, and no finding left ungraded under review. *Cost if wrong:* bounds too tight stop the clock on noise, and the controller's grade (D11) is the relief valve. Bounds too loose pass a leak that a 30-day run would show.
- **D5. Restart rule, and the build promoted.** An S1 or S2 finding stops the clock. The load keeps running while the fix is prepared, so the soak goes on harvesting findings, which the same PATCH fixes (D19). The fix lands on `main` by pull request, ships as the next PATCH (`v2.0.1`, …) through the release flow as a pre-release, and is installed over the soaked one with `docs/how-to/upgrade.md`'s procedure (`scripts/soak/upgrade.sh`, SP-F2). The soak then restarts its 7 days from zero on that PATCH, with a new baseline. The build that completes 7 clean days is the one promoted (M6r Task 18), with every `v2.0.0` in Task 18's commands replaced by its version. A failed candidate is withdrawn as `contribute/release`'s "Withdraw a candidate" says (SP-F3), so no later build's version menu lists a version whose docs Pages never built. An S3 finding goes to the backlog or to a docs fix on `main`, and does not touch the clock. No other server release is cut while the soak runs. *Cost if wrong:* each confirmed S1 or S2 costs about 8 more days (a day for the fix and the PATCH, then 7 days from zero), so two rare S2s turn one week into four. Keeping a failed `v2.0.0` as a pre-release instead leaves a 404 link in every later docs version menu. Restarting only the remaining days would promote a build that never ran 7 days.
- **D6. Monitoring.** The soak's own samples are the record. Scraping the soaked server from the homelab Prometheus is optional and a homelab change (SP-C). Its exact scrape config is shown under SP-C and is not applied. *Cost if wrong:* no Grafana panels during the soak. Every number is still in the daily report.
- **D7. Cutover order.** After a passing soak: M6r Task 18 (S9 promotion, S10 immutable releases, its closing pull request), then retiring `rebuild`: `ci.yml`'s trigger and the docs that state it, then the stop points for the `github-pages` policy and the remote branch. Removing v1's files, the console follow-ups and the flake triage come early, in waves 1 and 2, since none of them changes the soaked binary. **Finding while planning:** v1's `docs/ARCHITECTURE.md`, `docs/APP_FLOW.md`, `api/docs/` and `api/openapi.json` are already absent from `main`. Commit `e235fb8` ("chore: start v2 on a clean tree") removed them, and PR #53 carried that commit. Task 1 only checks and records it. *Cost if wrong:* none. The check is the whole task.
- **D8. Daily operation.** Twice a day, at T0 + 12k h, the controller runs `ossoak report`, and restarts the tool if a reboot left it down (the tool adopts or restarts the sources, D21). **The trigger** is a scheduled task that the controller session creates at `clock-start` (the session's scheduled-task tool, every 12 h from T0, its prompt naming Task 17's check). If the controller session ends, nothing of the soak stops: the server, the load and the live judge keep running, and the live judge, which tails the ledger and so also sees the marks that `ossoak mark` and `ossoak grade` append from another process (D20), stops the clock by itself on every S1 or S2 and writes `$SOAK/status.txt` on every change, at most once per `SampleEvery` (counted hours, open S1, S2 and review findings, and the pass conditions still missing, as numbers and IDs). The user then starts a new session with "continue the M7 soak", which reads `run-a-soak.md`'s "Daily check" and the reports; a missed check costs time, never evidence. On an S1 or S2 that it confirms, it stops the clock and fixes the finding directly (bug workflow: no issue for a finding Claude made). A finding the user reports gets an issue first. **A host reboot pauses the clock and does not reset it**, but only when the server comes back by itself (the unit is enabled) and every stream and player recovers within the `reboot-recovery` bound after `ossoak` resumes. Suspend and an `ossoak` outage are pauses too, under the same recovery rule. The end of every pause, a `resume` included, opens a recovery window on every stream and on the server that excuses `soak.PauseExcused`: the planned restart's list (`soak.RecoveryExcused`) without `server-restart`, and without `transcoder-exit` when the boot did not change, until `reboot-recovery` closes it (at most 900 s). The judge compares the boot, the server's start, `NRestarts` and the increase of `openstreamer_transcoder_exits_total` across the pause, so a server that crashed on the same boot while `ossoak` was down, or around a suspend, is still `server-restart` S1; after a reboot the boot is new, which is no restart, and the counters start again at 0, so `NRestarts` above 0 in the first readable heartbeat of the new boot is a crash that systemd restarted before `ossoak` came back: `server-restart` S1 too. While a recovery window is open, the planned restart's included, the scheduler and `ossoak`'s own rows start nothing: they wait for it to close and record the delay, so the soak's own storm, failover or edit never lengthens the recovery it measures. The rest of the list is excused because after a reboot the sources and MediaMTX come back only when `ossoak` resumes, and the server's pulls are in their retry backoff, so a stream down or a stall in those minutes is recovery, not a finding. A pause is only a missing heartbeat, a wall-to-monotonic skew, a new boot ID, or a `resume` mark (a restart of `ossoak`, however short the gap: the span runs from the last heartbeat before it): a server that does not answer while the heartbeat goes on is `api-down`, never a pause. Pauses have a budget (`paused-hours`, `pauses`, `tool-restarts`): past it, a finding under review asks the controller, and the user sees it. Justification: the reboot exercises the restart path the docs promise, and a pause loses no evidence. But leak judgment needs one long uninterrupted process, so the verdict also needs one server uptime of at least 96 h (D10). *Cost if wrong:* resetting on reboot would make a 7-day run on a laptop fragile, while counting a reboot as clean without the uptime rule would hide slow leaks. A check once a day would leave the load down for up to 24 h after a reboot.
- **D9. Players are Go, decoders are sampled.** Long-lived players are written in Go on the repo's clients. They read bytes, segments and packets, count, unwrap and check output time, and keep no frames. Churn players are the conform readers on short windows, so the repo's conform rules judge every output many times a day, and once across each predicted wrap. A real decoder, ffmpeg 8 in a container, decodes 20 s of each output without a secret about every 3 h (two outputs every 15 min, in turn: D23). Play tokens and the output passphrase never reach a command line, so the token-gated and passphrase outputs are played by Go only. *Cost if wrong:* a Go player is not a real decoder. The decode probes and conform windows cover that, but a decoder-only defect that takes hours to appear could be missed between probes.
- **D10. Clock and verdict.** The clock starts at an explicit `clock-start` mark after a clean calibration hour. A finding that starts before the run's `clock-start` is a calibration finding: the reports list it, and the verdict does not count it (the first minutes of a run, before Setup's uploads and reload, are stream-down by design). At `clock-start` every open episode closes, and a condition still present then opens a new finding at `clock-start`, which counts: a stream that never came up, or a dead player, is not exempt for 7 days. An aggregate finding (growth, `trend-days`, `op-leak`, `cpu`, `dvr-size`, `log-volume`) starts at the time of the record that first graded it, never at its process's start. It counts heartbeat time, excluding pauses and starved minutes (D11). It passes at 168 counted hours with: one server uptime of at least 96 h, summed in heartbeat time (a suspend inside a process's life adds nothing to it) and counted only over samples whose `/proc` read succeeded (`ProcErr` empty and `Server.Start` > 0), of a process whose growth was computed for every growth bound (a blind process is no uptime); the wrap evidence (Soak design, "Pass conditions"); no S1 or S2 after grading; no finding left ungraded under review; every active row with evidence, as defined per row kind in Task 11 (an output row needs `Units` rising in at least 95 % of counted hours and in the last one, so a dead player that still reports is no evidence; a measure row needs its fields actually read in at least 95 % of counted hours and in the last one, each read counted against its own cadence, so a heartbeat written while every read fails is no evidence); the epilogue done (a planned restart that recovers, the console tab after it, and the uninstall's checks of disk, webhook files and secrets). **The verdict is asked three times,** because two steps of the epilogue cannot be undone. Before the planned restart, and again before the uninstall, `ossoak verdict -stage …` must show no missing condition but those that the epilogue itself adds (`Verdict.Pending`: the five of `soak.EpilogueConditions()`, then the uninstall's three); only then does the step run, and the third verdict follows the uninstall. `status.txt` and every report list the conditions still missing from day 1, with the earliest time at which each span can be met, so a child's span that an exit at hour 80 cut short shows that day, not at the verdict. *Cost if wrong:* without the uptime rule, a reboot every day would pass a slow leak; without the wrap evidence, a rebuild schedule could keep every generation short of a wrap; and a verdict first asked after the uninstall turns one short span into a whole new run.
- **D11. The controller grades.** The judge stops the clock by itself on every S1 or S2. A finding in a starved minute (host CPU busy at or above 95 %, or `MemAvailable` under 512 MiB) and a finding of a review-only bound wait for a grade instead. Starved minutes never count toward the clock. A minute is not starved when the soaked server and its children cause it: when their CPU in that minute is at or above the `cpu` bound's S2 (3 cores), or their RSS is at or above the `rss` bound's S2, the minute counts and its findings stand, since a spinning or bloating server must not send its own findings to review. The controller grades with a fixed reason: `host-starved`, `gpu-busy`, `source-fault`, `tool-fault`, `by-design` or `confirmed`. A grade below S2 un-stops the clock, as if it had never stopped. Every grade is listed in the reports the user sees. A finding still under review at the end fails the verdict. *Cost if wrong:* a wrong `by-design` hides a real defect. The reason codes and the reports make every grade visible.
- **D12. Listeners on loopback, API on `127.0.0.1:28081`.** The laptop is on Wi-Fi: by default nothing of the soak is reachable from the LAN, MediaMTX included. SP-C's scrape would move the API to the docker bridge address (`ossoak init -api 172.17.0.1:28081`), decided before the install, since the key is restart-required; `install.sh` then adds a drop-in that orders the unit after `docker.service`, so the bridge address exists at boot. With SP-C the default no longer holds for the API: 172.17.0.1 is not loopback, so every container on the host's Docker networks reaches it, and so does a LAN host that routes to that address when the host forwards and no firewall rule drops it; and it is Basic auth over plain HTTP. SP-C's question says so. *Cost if wrong:* the homelab scrape needs a re-install with the new address.
- **D13. UDP is unicast.** MPEG-TS over UDP and RTP-wrapped TS are sent to `127.0.0.1`. Multicast over loopback from a host-network container is fragile and would test the host, not the server. *Cost if wrong:* the multicast join path (`iface`) is not soaked. The e2e tests still cover it.
- **D14. The planned restart comes after the 168 h.** The epilogue restarts the server at hour 168 or later, with the console tab open across it, and only once `ossoak verdict -stage before-restart` shows nothing missing but the epilogue's own conditions (D10): the restart ends the uptime, every generation and every child's span, so a span still short at that moment could never be met after it. It proves that every stream comes back from the config file, and the M6b row's "one reset after a server restart". It does not cut the 7-day uptime. *Cost if wrong:* a restart mid-run would split the uptime.
- **D15. Flakes are triaged before day 0.** If triage finds a product defect in `v2.0.0`, its PATCH is cut before the soak starts, so the soak runs on that PATCH. *Cost if wrong:* triaging during the soak would load the host, and a defect found then would restart the clock.
- **D16. `ossoak` runs as a transient user unit** (`systemd-run --user`, `Restart=on-failure`, `RestartSec=10`), without linger. A logout stops it, which is a pause under D8. A crash or a restart is a pause too, however short, since every start after the run's first writes a `resume` mark (D20), and the sources it adopts are not disturbed (D21). A watchdog in `ossoak run` exits it non-zero after 6 missed heartbeats (60 s), so a deadlocked tool is restarted by systemd. *Cost if wrong:* enabling linger (SP-D, optional) avoids that pause but is a persistent account setting.
- **D17. The soak install is removed after the verdict** (SP-H), freeing the ports and the GPU, and the soak's secret files are deleted. *Cost if wrong:* if the user wants it running longer, SP-H is skipped. Nothing else depends on the uninstall except the final checks of D10.
- **D18. A rehearsal without root comes before the install** (Task 15b). The archive's own binaries run as the user from a temporary layout on the soak's ports, with the real containers, MediaMTX, the NVENC ladder, every row once and every output without a secret probed once, for at least 60 minutes, with one kill of the server, of `abr-nv`'s transcoder child and of the tool. It also calibrates the two noisy bounds (`docs-read`, and `decode-errors` over every output). Bounds may change only before `clock-start`: the mark records a hash of the Bounds table and of the excused lists (`RecoveryExcused`, `PauseExcused`), and `ossoak run` refuses to resume with another. *Cost if wrong:* skipping it puts the first meeting of the docker runner, the ffmpeg 8 command lines, MediaMTX's settings and NVENC on day 0, after a `sudo` install.
- **D19. Freeze, and harvest.** From Task 16 to the verdict, nothing but soak fixes changes the product code on `main`. The baseline is `origin/main` at the current run's `clock-start`, which Task 16 Step 7 records in `$SOAK/freeze-base` (a commit ID only). Before each PATCH, `git diff --name-only "$(cat "$SOAK/freeze-base")" origin/main -- cmd/openstreamer cmd/ostranscoder internal pkg go.mod go.sum VERSION Makefile scripts/release docs ':!internal/soak' ':!*_test.go'` lists only the fixes' files and the docs pages of S3 fixes (the docs are embedded in the binary, so each one is named in the PATCH's pull request). What reached `main` between the soaked tag and T0 (M7's own docs, `REBUILD_PLAN`, the release notes, this plan, D15's fixes) is reviewed once, at Task 16 Step 7, with the same pathspec from the tag; diffing every PATCH from the tag would list those files every time and stop each PATCH for a question. While a fix is prepared, the load keeps running, so later findings join the same PATCH. *Cost if wrong:* other product work waits for the soak, one to four weeks. Without the freeze, a PATCH would ship unsoaked changes along with the fix.
- **D20. One ledger file per day, one streaming judge, runs and resumes.** Every record is one JSON line in `$SOAK/ledger/YYYYMMDD.jsonl`, in write order, with its kind; the file is chosen by the UTC date of the write's wall time, never by the record's own time, so a rollup or a window written after midnight lands in the new day's file and the files concatenate in write order. A run starts with a `run-start` mark, written only by the first `ossoak run` on a data directory and by `ossoak run -new-run` (a PATCH, D5). Every other start writes a `resume` mark: a pause boundary, counted by `tool-restarts`. A run spans its resumes, so the reports and the verdict judge from the last `run-start`, whatever the restarts. The judge is incremental: `ossoak run` feeds it live by tailing the ledger (every `SampleEvery`, from the byte offset after the last whole line it read), so the marks that another process appends (`ossoak mark`, `ossoak grade`) reach it like its own records, and checkpoints it hourly with that offset; the judge treats every `run-start` mark it meets as the start of a new run, so a `run-start` whose index line was lost still splits runs; `report` and `verdict` always run a fresh judge over the ledger, so stored findings are only a cache and a rule change applies to the whole run. Growth reads hourly rollups that the judge builds as it streams. *Cost if wrong:* a re-judge of 7 days takes minutes, not seconds; loading the ledger whole would need several GB and could starve the soaked server.
- **D21. Sources outlive the tool.** The sources and MediaMTX run as detached containers (`docker run -d --rm`), labelled `osv2.soak.spec=<hash of the spec and its mounted files>`. At its start, `ossoak run` adopts each running container whose name and label match its spec, starts the missing ones, and removes any `osv2-soak-*` container it cannot adopt (a changed spec, a publisher or a probe left by a crash). Only `ossoak stop` removes them all. A restart of `ossoak` therefore keeps the 27 h wrap evidence, which is measured from each container's `StartedAt`. *Cost if wrong:* restarting the sources with the tool would reset the wrap evidence at every tool fix or crash and lengthen the run by up to 27 h each time, and would plant stalls outside any window.
- **D22. Control-plane churn often enough to show a per-operation leak.** `config-put` and `reload` run every 10 min (about 1000 each in 7 days), `session-kick` every 15 min, `stream-churn` hourly, `asset-refresh` every 2 h. The report states the smallest per-operation leak each row could show (the growth bound's S2 over the row's count), and `op-leak` judges the median settled goroutine and FD delta of each row once it has 100 valid units (D23 says where a unit's two samples are read, and which units are valid). A toggle row (`Row.Toggle`: `edit-outputs`, `edit-live`, `edit-timeout`, `edit-rebuild`, `template-rebuild`, `asset-refresh`) is judged on units that return to the state they started from, from 50 valid units on, since a single toggle's delta alternates in sign: each operation's end event records the state it leaves, and a unit runs from an operation that starts in state A to the end of the first operation that leaves A again (a failed edit that leaves A unchanged is a unit of one), so one failed edit, or a `LoadState` that finds the other state, never shifts the pairing (`edit-timeout` and `asset-refresh` reach about 42 units in 7 days and `edit-rebuild`, whose joined state returns every fourth operation, about 14, so these three are listed in the report with their counts and left to the growth bounds, not judged by `op-leak`); the idempotent rows (`config-put`, `reload`, `session-kick`, `stream-churn`, `runtime-churn`) are judged per operation. *Cost if wrong:* a leak of one goroutine or FD per operation would hide below `goroutine-growth` and `fd-growth` at the old cadences (28 operations a week); the faster cadence adds about one reload every 10 min, which is cheap.
- **D23. A timetable with quiet beats.** `op-leak` compares two heartbeats, so nothing else may differ between them. The heartbeat fires on the wall clock's multiples of 10 s, and the one at second :20 of each minute is the **quiet beat**, the only one `op-leak` reads. Every scheduled operation starts at second :30 of its minute, and every capture window, probe and hourly check at second :25 or later. What each leaves behind (a churn player's connection, its inferred session, which the server keeps for its idle timeout of 30 s, a 30 s planned window) is then gone by the next quiet beat, and what lasts longer (a runtime stream, a failover, a 120 s conform window, the kick's refusal check) covers only beats that no unit ends on (the Timetable of the Soak design). For that, the churn windows last 10 to 15 s, `conform-long` runs as two 120 s windows every 30 min instead of one 48-minute block every 6 h (each row still about once in 6 h), the decode probes as two outputs every 15 min instead of one batch every 3 h, and a publisher of `runtime-churn` runs 4 min. The soak's own connections are part of the picture, since an idle keep-alive connection is one FD and one goroutine of the server: the sampler reads `/metrics` first and alone, over a pool of connections that is the same from beat to beat (Task 7), and every other client of the API closes its connection with each request, as a churn window closes its own when it ends (Tasks 8, 10 and 12). A unit counts only when its two quiet beats agree on the stream names and on the play sessions and no planned window is open at either (`soak.EndsAgree`, Task 11); any other unit is dropped, listed in the report, and counts toward nothing. *Cost if wrong:* with samples beside another row's edge, `op-leak` files a false S2 after 100 operations (about T0+25 h) or hides a one-per-operation leak, and a 48-minute block of `conform-long` would drop a quarter of the hourly toggles' units. The price is a fixed timetable: two operations of the soak no longer meet at random phases, so a defect that needs them within the same seconds (an edit during a kick) is seen only when a hold shifts one. And one thing the rule cannot see: a unit of one toggle row holds a toggle of another (every `edit-outputs` and every `template-rebuild` unit holds exactly one `edit-live` toggle, and every `edit-live` unit one `template-rebuild` toggle), and `EndsAgree` compares streams and sessions, not config states. If the two states of such a row differed in goroutines or FDs, the deltas of the other row's units would alternate by that difference, and an odd count of units would leave its median off by it. Today those states differ in a language label, a watermark text and a thumbnail interval only, and the report says so beside these rows (Task 11).
- **D24. The preview goes before the rehearsal, and comes back after M7.** A `v2.0.0` preview runs on this host as the user unit `openstreamer-preview.service` (enabled, loopback listeners, one x264 ladder), installed on 2026-12-14 so that the user could look at the release. The user decided the same day that it is uninstalled before the soak and installed again after M7. It goes before the rehearsal's preflight, by its own uninstall script, at a stop point (SP-R), because that script deletes the preview's config, recordings and password file for good. After the promotion the user is asked how the promoted build comes back: as the user service, or by the docs' root install (SP-S). Measured on 2026-12-14: its `ostranscoder` at about 190 % of a core and its `openstreamer` at about 10 %, about 2 of 8 cores, which is most of the load average of 2.2 to 3.3 that the host showed that day; and its RTMP port, 19350, is one of the test suite's fixed ports. *Cost if wrong:* soaking beside it puts the host near the calibration hour's 85 % line and inside starved minutes, calibrates `docs-read` and `decode-errors` under a load the soak week does not have, and the unit comes back at every login or reboot. Removing it costs the user the preview for the rehearsal and the soak, 10 days or more.

## Soak design

This section holds the values that Task 4 writes into `internal/soak` and `docs/contribute/soak-plan.md`, and that Task 6 writes into the configs.

### Ports (all on `127.0.0.1`; `DefaultPorts`)

| Field | Port | Proto | Use |
|---|---|---|---|
| `HTTP`, `HTTPS` | 28080, 28443 | tcp | `server.http.listen`, `tls_listen` |
| `API`, `APITLS` | 28081, 28444 | tcp | `server.api.listen`, `tls_listen` |
| `RTMP`, `RTMPS` | 21935, 21936 | tcp | shared RTMP listeners. `RTMPS` is also `s-rtmps`'s listen input, app `ingest` |
| `RTSP`, `RTSPS` | 25554, 25555 | tcp | shared RTSP listeners, `udp: true` (its RTP pair is ephemeral) |
| `SRT` | 29999 | udp | shared SRT listener |
| `RTMPListen` | 21937 | tcp | `s-rtmp`'s RTMP listen input |
| `LadderSRT` | 29001 | udp | `abr-sw`'s SRT listener input |
| `UDP`, `RTP`, `RTPRTCP` | 25000, 25002, 25003 | udp | `s-udp` and `s-rtp`. `RTPRTCP` is reserved: `rtp_mpegts` sends RTCP there, and nothing listens |
| `SRTListener`, `SRTCallerTarget` | 29000, 29100 | udp | `s-srtl` listens, and ffmpeg listens for `s-srtc` |
| `MTXRTSP`, `MTXRTMP`, `MTXHLS` | 28554, 21945, 28888 | tcp | `osv2-soak-mtx`, RTSP over TCP only |
| `Hooks` | 28090 | tcp | `ossoak`'s webhook receiver |

### Secrets and canaries (`soak.Secrets`, Task 6)

Real secrets: the two users' passwords, `sessions.token_secret`, the webhook `secret`, and `s-srtc`'s output `srt_passphrase`. Canaries are values the soak plants where a leak would come from, so that the guard finds them if the server shows them: `HookHeader` (a webhook `headers` value), `MTXReadPass` (the userinfo of `s-rtsp`'s RTSP pull, and inside `s-hls`'s `Authorization` input header), `MTXPubPass` (the `pass` query of `s-rtsp`'s push URL), `SRTInPassphrase` (`s-srtl`'s input `passphrase`) and `SRTStreamS` (the `s` of `s-srtc`'s input `streamid`). `Secrets.List()` returns every value and the Basic form of `soak-mtx:<MTXReadPass>`. Only `SRTInPassphrase` reaches a command line, `src-srtc`'s, since ffmpeg has no other way to take it (`Secrets.SourceArgs()`).

### Streams (Task 6 builds them as `spec.Stream`s; outputs listed are on)

| Stream | Inputs | Outputs and features |
|---|---|---|
| `s-rtmp` | `rtmp://127.0.0.1:21937/ingest/s-rtmp?mode=listen` | hls, dash, httpts, rtmp, rtsp, srt: one player on every kind. Never edited |
| `s-rtmps` | `rtmps://127.0.0.1:21936/ingest/s-rtmps?mode=listen` | hls (played over HTTPS), rtmp (played over RTMPS), rtsp (played over RTSPS) |
| `s-rtsp` | `rtsp://soak-mtx:<MTXReadPass>@127.0.0.1:28554/soak-rtsp` | rtsp, dash, `push: [{url: rtmp://127.0.0.1:21945/live/soak-push?user=soak-pub&pass=<MTXPubPass>}]` |
| `s-hls` | `http://127.0.0.1:28888/soak-rtsp/index.m3u8`, `headers: {Authorization: Basic <soak-mtx:MTXReadPass>}` | dash |
| `s-srtl` | `srt://127.0.0.1:29000?mode=listener&passphrase=<SRTInPassphrase>` | hls. httpts is toggled by `edit-outputs` |
| `s-srtc` | `srt://127.0.0.1:29100?streamid=%23!::r=soak-srtc,s=<SRTStreamS>` | srt with `srt_passphrase`, httpts |
| `s-udp` | `udp://127.0.0.1:25000` | httpts, hls. `timeout_sec` is toggled by `edit-timeout` |
| `s-rtp` | `udp://127.0.0.1:25002` | rtsp (played over UDP) |
| `s-httpts` | `http://127.0.0.1:28080/live/s-udp/stream.ts` | rtmp. `layout` is toggled by `edit-rebuild` |
| `s-vod` | `soak://loop.mp4` (VOD mount `soak` at `MediaDir`; a 10-minute file) | hls, srt. `audio_language` is toggled `en` ↔ `vi` by `edit-live` |
| `s-fo` | `rtsp://127.0.0.1:28554/soak-fo` with `timeout_sec: 5`, then `copy://s-vod` | hls, httpts, rtmp; `dvr: {retention_hours: 1}` |
| `abr-sw` | `srt://127.0.0.1:29001?mode=listener` (a 720p MPEG-TS source, so its input crosses 2^33) | hls, dash, `play_auth: true`. Renditions `480p` x264 900 kb/s and `360p` x264 600 kb/s, no copy rendition (a stream with a watermark cannot hold one, R-C5); audio copy; text watermark; `thumbnail: {interval_sec: 10}`. Only live edits: never rebuilt |
| `abr-nv` | `copy://abr-sw` (the 720p input before transcoding) | hls, rtmp. Renditions `720p` nvenc 2500 kb/s and `360p` nvenc 700 kb/s, both `no_fallback: true`; image watermark from asset `mark.png`. Only with `Plan.NVENC`. Never rebuilt |
| `abr-churn` | `copy://s-rtmp` | hls. Rendition `240p` x264 300 kb/s, audio copy, `thumbnail: {interval_sec: 10}`. Its bitrate is toggled 300 ↔ 320 by `edit-rebuild` every 6 h: the transcoder rebuild path, about 0.15 core |
| `s-tpl` | from template `soak-edit` (`copy://s-vod`) | from the template: hls, `thumbnail.interval_sec` toggled 10 ↔ 20 by `template-rebuild` |
| `s-churn` | `copy://s-vod` | hls. Deleted and created again by `stream-churn` |
| `soakrt-c<N>` | runtime, template `soak-rt` (`prefixes: [soakrt]`, `max_streams: 4`) | hls, rtmp |

Users: `soak-editor` (editor) and `soak-viewer` (viewer). `sessions.token_secret` is set. Webhooks: HTTP target `hooks` to `http://127.0.0.1:28090/hooks` with a `secret` and `headers: {X-Soak-Key: <HookHeader>}`, and file target `hookfile` with `max_bytes: 1048576`, `keep: 3`, under `webhooks.file_root` = `<StateDir>/webhooks`. Both targets have `events: ["*", "session.*"]` (the `session.*` events are opt-in, so `*` alone leaves them out) and no `streams`, and the SSE subscription asks for `types=*,session.*`, so every event of the feed is one that both targets deliver, by construction. `server.transcoder.binary` is left unset: the server finds `ostranscoder` beside itself, as the install layout puts it. `dvr.dir` = `<StateDir>/dvr`, `server.assets_dir` = `<StateDir>/assets`. The TLS pair is in `<TLSDir>`. Logs: `level: info`, `format: json`. `sessions.idle_timeout_sec` is left unset: the default, 30 s, is what an operator runs, and the timetable's quiet beat relies on it (D23).

### MediaMTX (`soak.MediaMTXConfig`, mounted read-only as `/mediamtx.yml`)

`logLevel: warn`; `rtspAddress: 127.0.0.1:28554`, `rtspTransports: [tcp]`, `rtspEncryption: "no"`; `rtmpAddress: 127.0.0.1:21945`, `rtmpEncryption: "no"`; `hlsAddress: 127.0.0.1:28888`, `hlsVariant: mpegts`, `hlsAlwaysRemux: yes`; `webrtc`, `srt`, `api`, `metrics`, `pprof`, `playback` and `moq` off. `authMethod: internal` with three users: `any` from `127.0.0.1/32` may publish `~^soak-(rtsp|fo)$` and read `soak-fo` and `live/soak-push`; `soak-mtx` (`MTXReadPass`) may read every path; `soak-pub` (`MTXPubPass`) may publish `live/soak-push`. Paths: `all_others`. The file holds two canaries, so it is `$SOAK/mediamtx.yml`, mode 0600, never on a command line.

### Sources (`load.Sources`; ffmpeg 8.0.1, `-nostats -loglevel error -re`, lavfi `testsrc2` and `sine`, libx264 `superfast` with `-bf 2 -g 50`, 25 fps, AAC 64 kb/s)

| Name | Height | Sends to |
|---|---|---|
| `src-rtmp`, `src-rtmps` | 360 | `s-rtmp`, `s-rtmps` |
| `src-mtx` | 360 | MediaMTX path `soak-rtsp` over RTSP/TCP, which `s-rtsp` and `s-hls` read |
| `src-fo` | 360 | MediaMTX path `soak-fo` over RTSP/TCP. Paused by `failover`, toggled by `flap` |
| `src-srtc` | 360 | calls `s-srtl` on 29000 with `SRTInPassphrase` |
| `src-srtl` | 360 | listens on `127.0.0.1:29100` for `s-srtc`. It exits when its caller leaves, and the supervisor restarts it after 5 s |
| `src-udp`, `src-rtp` | 360 | `udp://127.0.0.1:25000?pkt_size=1316`, and `-f rtp_mpegts` to 25002 (RTCP to 25003) |
| `src-ladder` | 720 | `-f mpegts srt://127.0.0.1:29001?mode=caller`, to `abr-sw` |
| `pub-c0` … `pub-c3` | 360 | `rtmp://127.0.0.1:21935/soakrt/c<N>`, 4 min every 15 min (`runtime-churn`, `soak.PublisherRun`); the name is reused |
| `osv2-soak-mtx` | – | MediaMTX, as above |
| `probe-0`, `probe-1` | – | the decode probes; at most two at once |
| `vodfile` | – | makes `loop.mp4` once, when `$SOAK/vod/loop.mp4` is absent |

The sources and `osv2-soak-mtx` are detached and adopted across restarts of `ossoak` (D21). `pub-c<N>`, the probes and `vodfile` are attached to the `ossoak` that started them.

### Players (`soak.Players`; one long-lived player per row, `Target.Row` = the row ID)

| Row | Stream | Output |
|---|---|---|
| `out-hls-ts` `out-hls-cmaf` `out-dash` `out-httpts` `out-rtmp` `out-rtsp` `out-srt` | `s-rtmp` | each kind once, RTSP over TCP |
| `out-rtsp-udp` | `s-rtp` | RTSP with `?transport=udp` |
| `out-srt-pass` | `s-srtc` | SRT with the passphrase |
| `out-https` `out-rtmps` `out-rtsps` | `s-rtmps` | over TLS, trusting the soak's CA |
| `out-push` | `soak-push` on MediaMTX | RTSP/TCP |
| `out-abr-sw` | `abr-sw` | every variant of the HLS-TS multivariant playlist, with a token |
| `out-abr-nv` | `abr-nv` | every variant of the HLS-TS multivariant playlist |
| `play-s-hls` `play-s-rtsp` | `s-hls`, `s-rtsp` | DASH |
| `play-s-srtl` `play-s-vod` `play-s-fo` `play-s-tpl` `play-abr-churn` | as named | HLS-TS |
| `play-s-udp` | `s-udp` | HTTP-TS |
| `play-s-httpts` | `s-httpts` | RTMP |

`WrapRows` are the TS rows of the four streams that are never rebuilt: `out-hls-ts`, `out-httpts`, `out-srt`, `out-abr-sw`, `out-abr-nv` and `play-s-fo`.

### Rows (`soak.Rows()`; the page's Rows table holds exactly these IDs)

| ID | Kind | Every | What |
|---|---|---|---|
| `in-rtmp` `in-rtmps` `in-rtsp` `in-hls` `in-srt-listener` `in-srt-caller` `in-udp` `in-rtp` `in-httpts` `in-vod` `in-copy` | input | – | one per input kind, judged by the stream's state and its players |
| the 24 player rows of the Players table | output | 10 s | long-lived players: progress, reconnects, wraps and jumps of output time. A player reports every 10 s from a ticker, also while a read blocks |
| `abr-x264` `abr-nvenc` `abr-churn` | feature | – | the ladders, their children, the NVENC sessions |
| `thumbnail` `watermark` | feature | 1 h | two of the hourly checks: the age of `abr-sw`'s thumbnail, and no `watermark:` error in the status of `abr-sw` and of `abr-nv` (the watermark edits themselves are `edit-live` and `asset-refresh`) |
| `dvr` | feature | 1 h | size against retention, gaps, and a 10-minute playback window: on even hours the one that holds the failover's hole, on odd hours a plain one, and at 04:54 also the one that holds the flap |
| `play-token` | feature | – | `abr-sw`'s tokens (TTL 2 h, minted again at 75 %), and a token-less play refused |
| `webhook-http` `webhook-file` | feature | – | every event of the feed reaches the receiver, signed and with its header. The file target is bounded |
| `event-feed` | feature | – | one SSE subscription for the whole run |
| `sessions` | feature | 10 s | from the heartbeat: every connected long-lived player has its play session, and the route's play sessions equal `openstreamer_stream_sessions` (Task 11, "Sessions and metrics") |
| `auth` | feature | 1 h | no credentials gives 401 |
| `failover` | schedule | 2 h | `src-fo` paused for 3 min: switch, then fail-back, polled every second |
| `flap` | schedule | 24 h | `src-fo` stopped and started every 10 s for 2 min; then `s-fo` settles on its primary |
| `storm` | schedule | 6 h | every long-lived player drops and reconnects at once, plus 30 short sessions (connect, read 2 s, leave) per protocol within 60 s, each with a User-Agent of its own, so that each HLS and DASH one is a session of its own on the server (Task 8) |
| `edit-outputs` | schedule | 30 min | `s-srtl` httpts toggled: `outputs` |
| `edit-live` | schedule | 1 h | `s-vod` audio language, `abr-sw` watermark text: `live` |
| `edit-timeout` | schedule | 2 h | `s-udp` `timeout_sec` 10 ↔ 12: `live`, reopens nothing |
| `edit-rebuild` | schedule | 3 h | `s-httpts` layout both ↔ `[video]`, and every 6 h `abr-churn`'s bitrate 300 ↔ 320: `rebuild` |
| `template-rebuild` | schedule | 1 h | `PUT /api/v1/config` toggling `soak-edit`'s thumbnail: `s-tpl` rebuilds |
| `config-put` `reload` | schedule | 10 min | `PUT` of the same config, and `POST /api/v1/reload`: nothing changes, and neither opens a planned window (D22) |
| `asset-refresh` | schedule | 2 h | `PUT /api/v1/assets/mark.png`, alternating two images |
| `stream-churn` | schedule | 1 h | `DELETE` and `PUT` of `s-churn` |
| `runtime-churn` | schedule | 15 min | a publisher for 4 min: a runtime stream made, then reaped within 60 s of its publisher's end |
| `session-kick` | schedule | 15 min | a churn session of `abr-sw` with its own minted token (token ID `soak-kick-<n>`) is kicked, then refused for its 60 s hold; `out-abr-sw`, with another token, keeps progressing. The hold is keyed by stream, output, address and token, and every soak client is `127.0.0.1`, so a tokenless kick would hold the long-lived players |
| `churn-players` | schedule | 1 min | one output row at random among those whose streams no operation of the Timetable touches during the window (`soak.Touched`), conform-read for 10 to 15 s from second :25. A window that its slot cannot take is skipped and recorded as skipped, which is a record of the row |
| `conform-long` | schedule | 30 min | two 120 s conform windows, back to back, each on the output row whose turn it is, so every row has one about every 6 h. The turn is taken from the wall clock, so a restart of the tool goes on with it (Task 12). The reader captures for 115 s, so that with the 5 s it may take to return it has left its slot when the next window starts. A row whose stream has a planned window open, or an operation of the Timetable due before the window ends (`soak.Touched`), is passed over and comes first at the next slot; so does a row whose window ended across a planned window all the same (a held operation). A capture holds every frame, about 50 MB for 120 s of `abr-sw`, so captures take one of two slots: slot A runs `churn-players` and `conform-long` serially (a churn window is skipped, and recorded as skipped, while `conform-long` holds it; where both start at the same second, :15:25 and :45:25, `conform-long` takes the slot), slot B runs `conform-wrap` only, one capture for each `WrapRows` row whose wrap is due. Outside a wrap at most two captures exist at once; at a wrap, one more for each `WrapRows` row, so seven at most, for under 3 minutes about every 26.5 h (about 150 MB by the figures above) |
| `conform-wrap` | schedule | per wrap | a 120 s conform window on each `WrapRows` row, started when its player's `WrapIn` drops under 90 s, so that the wrap falls inside it. The rows wrap together: `out-hls-ts`, `out-httpts` and `out-srt` play one stream, whose time started at 0 with its generation and is written modulo 2^33; the two ladders' generations started within seconds of it; only `play-s-fo` drifts away, by its failover holes. So the windows of one wrap run at once, one per row, and none waits for another. A row that is due and cannot run is recorded as skipped, with the row as its `Target` |
| `decode-probe` | schedule | 15 min | ffmpeg 8 decodes 20 s of two outputs without a secret, in a turn taken from the wall clock (Task 12), so every such output is decoded about every 3 h, whatever the tool's restarts |
| `docs` | schedule | 1 h | `/docs/`, five pages and `search-index.json` (the M6c hand-over's row) |
| `console-read` | schedule | 1 h | `/console/` and its assets |
| `console-tab` | schedule | 10 min, from its first sample | the console's rundown open in Chromium from hour 144, at least 24 h and until its stop file, across the planned restart (the M6b row). `row-silent` judges it from its first `ConsoleTab` record |
| `planned-restart` | schedule | once | the epilogue's restart |
| `heartbeat` `process` `children` `series` `disk` `host` `gpu` `clock` `tool` | measure | 10 s (`gpu`, and `clock`'s NTP read, 60 s) | the samples. `clock`: NTP synchronised (`timedatectl show -p NTPSynchronized`), and wall time minus monotonic time against the tool process's start |
| `snapshot` | measure | 5 min | the whole `/metrics` body, parsed |
| `secret-scan` | measure | 1 h | journal, `/metrics`, API bodies, events, webhook bodies, own records |

### Churn options (`soak.ChurnOptionsFor(row)`)

| Rows | `Aligned` | `TimeResets` | `TimeshiftDepth` | `AudioLanguage` |
|---|---|---|---|---|
| every HLS row | yes | – | – | – |
| every DASH row | – | – | yes | – |
| HLS and DASH rows of `s-vod`, `s-fo`, `s-tpl`, `abr-churn` (VOD passes, failover, rebuilds) | as above | yes | as above | – |
| `play-s-vod` | yes | yes | – | the value in force, from the scheduler's state |
| TS, RTMP, RTSP and SRT rows | – | – | – | – (those readers ignore the options) |

### Timetable (`soak.Timetable()`; the page's Timetable table names exactly these rows; D23)

The heartbeat fires on the wall clock's multiples of `SampleEvery`. The heartbeat at second :20 of a minute is a quiet beat (`soak.QuietBeat`), written Q and its minute below: Q20 is the beat at :20:20. Times are minutes and seconds past the hour, UTC. The beats named are those of the first occurrence in an hour; a row that runs every 15 min leaves the same ones 15, 30 and 45 min later.

| Row | Every | Starts at | Leaves in a heartbeat (`Busy`) |
|---|---|---|---|
| `runtime-churn` | 15 min | :00:30 | its runtime stream, until the reaper ends it at most 36 s after the 4 min run (a 30 s idle timeout and a 5 s pass): Q1 to Q4 see it with its publisher, and it is gone by :05:06 |
| `config-put` | 10 min | :01:30 | nothing |
| `reload` | 10 min | :02:30 | nothing |
| `edit-rebuild` | 3 h | :06:30 of hours 0, 3, 6, … | a 30 s planned window: no beat |
| `edit-timeout` | 2 h | :07:30 of even hours | nothing |
| `asset-refresh` | 2 h | :07:30 of odd hours | nothing |
| `session-kick` | 15 min | :09:30 | its victim session, then its 60 s refusal check, 80 s in all: Q10 |
| `edit-outputs` | 30 min | :13:30 | a 30 s planned window: no beat |
| `failover` | 2 h | :15:30 of even hours | a planned window of 3 min 45 s, and the fail-back: Q16 to Q19 |
| `edit-live` | 1 h | :27:30 | nothing |
| `stream-churn` | 1 h | :37:30 | a 30 s planned window: no beat |
| `storm` | 6 h | :46:30 of hours 3, 9, 15 and 21 | a planned window on every stream (60 s plus its hold) and its bursts' sessions for 31 s after them: Q47, Q48 |
| `flap` | 24 h | 04:46:30 | a planned window of 2 min 45 s: Q47 to Q49 |
| `template-rebuild` | 1 h | :57:30 | a 30 s planned window: no beat |
| `churn-players` | 1 min | second :25 | a connection for at most 20 s (15 s, and 5 s for a reader to end), and for an HLS or DASH row an inferred session for 31 s more: gone by second :16 |
| `conform-long` | 30 min | :15:25 and :17:25, then :45:25 and :47:25 | Q16 to Q19, then Q46 to Q49 |
| `decode-probe` | 15 min | :04:25 | two sessions for about 30 s, and 31 s more: Q5 |
| `thumbnail` `watermark` `dvr` `auth` `docs` `console-read` `secret-scan` | 1 h | :54:40, one after another (the hourly checks) | the DVR reads' sessions (one read, two at 04:54), about 50 s: Q55. The refused token-less play of the `play-token` row runs with them |
| `snapshot` | 5 min | :03:30 | nothing |

What follows from the table, and what `TestTimetableQuietBeats` checks from the table alone:

- A unit of `op-leak` runs from the last quiet beat before its first start to the first quiet beat at least 60 s after its last end. For an operation at minute X that ends within 50 s, those are the beats of minutes X and X+2; for `session-kick`, Q9 and Q12; for `runtime-churn`, Q0 and Q6.
- No such beat lies in another row's `Busy` time, with one exception by design: `config-put` at :01:30 and :31:30 and `reload` at :02:30 and :32:30 run during a publisher's run, and both of their beats see the same runtime stream with its publisher connected, so the two ends agree.
- The beats that no unit ends on take what cannot be made shorter: Q5, Q20, Q35 and Q50 (the decode probes), Q10, Q25, Q40 and Q55 (the kick's refusal check, the hourly checks), Q16 to Q19 and Q46 to Q49 (`failover`, `flap`, `storm`, `conform-long`, all inside a publisher's run, where only `runtime-churn`'s own unit has its ends, at Q15 and Q21 or Q45 and Q51).
- `churn-players` and `conform-long` both start at :15:25 and :45:25: `conform-long` takes slot A, and that minute's churn window is skipped and recorded. Every operation starts 5 s into its minute's churn window, so a churn window never plays a row whose stream an operation of that minute touches, and a `conform-long` window looks ahead over its 120 s in the same way (`soak.Touched`): a window that a reader was told what to expect of is not changed under it.
- An operation that a hold delays (near a wrap, or in a recovery window: Task 10) starts at the first second :30 after the hold ends. A unit that then has an end which does not agree is dropped.
- `conform-wrap` (at each wrap, up to six windows at once: about three minutes, six times in 168 h), a long-lived player's token minted again (every 90 min) and a reconnect after an error fall where they fall. A unit they touch is dropped.

### Bounds (`soak.Bounds()`; the page's Bounds table holds exactly these)

A value at or above `S1` is S1, else at or above `S2` is S2. `0` means that the class has no such level. `below` bounds are judged downward. A `review` bound's finding is S2 with `Review` set: it never stops the clock by itself, and it fails the verdict while ungraded.

| ID | Unit | S2 | S1 | Measures |
|---|---|---|---|---|
| `server-restart` | count | 1 | 1 | an unplanned restart: a new start time on the same boot, `NRestarts` up, or `NRestarts` above 0 in the first readable heartbeat of a new boot |
| `api-down` | s | 20 | 60 | `/healthz`, `/metrics` or `/api/v1/status` failing while the heartbeat goes on |
| `stream-down` | s | 30 | 120 | a configured stream not `running`, outside planned windows |
| `stall` | s | 20 | 120 | a long-lived player with no progress, outside planned windows |
| `recovery` | s | 30 | 120 | a planned window's end to progress again |
| `switch` | s | 20 | 60 | the primary's loss to the backup active, from the 1 s poll |
| `failback` | s | 45 | 180 | the primary's return (or the flap's end) to the primary active |
| `conform` | violations | 1 | 0 | per window, unless its span overlaps a planned window of its stream, a pause or a recovery window. The `dvr` read is excused only by a window open while it reads, never by one over the span it reads back |
| `conform-persist` | windows | 0 | 3 | one rule failing on one row, windows in a row |
| `pts-jump` | count | 1 | 0 | a step of output time over 10 s, or a wrap that is not one, outside a session start or a signalled discontinuity; a discontinuity within 10 s of a wrap counts |
| `decode-errors` | lines | 1 | 0 | per probe, the lines its ffmpeg printed, unless the probe's span overlaps a planned window of its stream, a pause or a recovery window (calibrated in Task 15b, over every output) |
| `rss-growth` | MiB | 128 | 512 | the growth algorithm (Task 11), per server process |
| `heap-growth` | MiB | 64 | 256 | as above, `go_memstats_heap_inuse_bytes` |
| `goroutine-growth` | count | 200 | 1000 | `go_goroutines` |
| `fd-growth` | count | 50 | 250 | `process_open_fds` |
| `thread-growth` | count | 20 | 100 | `Threads` of `/proc/<pid>/status` |
| `cpu-growth` | % of a core | 25 | 100 | the server's `utime + stime` per hour |
| `cpu` | cores | 3 | 4.5 | absolute: the server plus its children, hourly mean, against D2's budget |
| `child-rss-growth` | MiB | 64 | 256 | each `ostranscoder`, per PID |
| `child-cpu-growth` | % of a core | 25 | 100 | each `ostranscoder`, per PID |
| `child-thread-growth` | count | 20 | 100 | each `ostranscoder`'s `Threads`, per PID |
| `children-extra` | count | 1 | 3 | the `ostranscoder` children of the server beyond the streams whose status has a `transcoder` block (a stream has one child at most), when the excess holds for over 2 min without a break, on heartbeats that read the status, outside planned and recovery windows (it is also in `soak.RecoveryExcused`). A child that a rebuild left behind is this, whatever its own growth: `template-rebuild` replaces a thumbnailer 168 times in the run, and `edit-rebuild` a ladder's child 28 times |
| `op-leak` | per op | 1 | 0 | the median, over a schedule row's valid units once it has 100, of `go_goroutines` and of `process_open_fds` at the first quiet beat at least 60 s after the unit's end minus the last quiet beat before its start; on a toggle row the unit is a pair of operations (state A to B and back to A), judged from 50 valid units on (D22). A unit is valid when its two beats agree on the stream names and the play sessions and no planned window is open at either (D23) |
| `hub-subscriber-growth` | count | 20 | 100 | the sum of `openstreamer_hub_subscribers` |
| `series-growth` | % | 10 | 100 | the number of `/metrics` series |
| `trend-days` | days | 4 | 4 | a growth series that rose every day this many days running: S2 when its last day is at or above a quarter of its own S2, S1 when at or above its own S2 |
| `rss` | MiB | 2048 | 3072 | absolute |
| `fds` | count | 2048 | 4096 | absolute |
| `events-dropped` | count | 1 | 0 | `openstreamer_events_dropped_total` up |
| `dvr-dropped` | count | 1 | 0 | `openstreamer_dvr_dropped_segments_total` up |
| `packager-errors` | per 24 h | 1 | 0 | `openstreamer_packager_errors_total` up, outside planned windows |
| `metrics-parse` | count | 1 | 0 | a `/metrics` body that `metricstest.Parse` refuses |
| `dvr-size` | ratio | 1.25 | 2 | `openstreamer_dvr_bytes` over the expected bytes, (retention × 3600 s + the chunk span of 3600 s) × the measured byte rate, judged hourly. The chunk span is R-DV7's (`internal/dvr`'s default, one hour): the sweep deletes only sealed chunks wholly below the floor, so the disk holds between one and two chunk spans past retention, and a retired chunk stays for R-DV14's grace of at most 15 min plus a target duration. The measured byte rate is `play-s-fo`'s `Bytes` increase over the last hour divided by 3600 s |
| `dvr-disk` | ratio | 1.25 | 2 | the uninstall's `dvr-bytes` over the last `openstreamer_dvr_bytes`, and over the expected bytes of `dvr-size`, (retention × 3600 s + the chunk span of 3600 s) × the measured byte rate of the run's last hour |
| `dvr-gap` | s | 1 | 60 | each gap that `/api/v1/streams/s-fo/dvr` lists, by its length, one finding per gap start, unless its span overlaps a planned window of `s-fo`, the planned restart's window, or a pause and its recovery window. The route merges ranges less than 1 s apart, so every listed gap is at least 1 s |
| `disk-free` | GB, below | 40 | 20 | the filesystem of the state directory (`/var/lib`) |
| `log-volume` | MB/day | 100 | 1000 | the unit's journal. Any journald `Suppressed N messages` entry of the unit is an S2 of its own, since what it suppressed is not in the bytes |
| `secret` | count | 1 | 1 | a known secret, canary, token, hash, key block, home path or layout path found by a scan, or a `guard` record (the ledger's writer refused a line of the soak's own) |
| `scan-blind` | count | 1 | 0 | an hourly scan with a place it could not read (the journal above all) |
| `sample-blind` | min | 10 | 0 | a heartbeat read left failing this long in a row, outside planned and recovery windows (it is also in `soak.RecoveryExcused`): `ProcErr` or `JournalErr` set, `Server.PID` 0, or an active ABR stream (`abr-sw`, `abr-nv`, `abr-churn`) `running` with no child sample; the child case is not judged while `api-down` holds, since the children's names come from the status |
| `auth-open` | count | 1 | 1 | an API request with no credentials answered 2xx (the hourly `auth` check) |
| `token-bypass` | count | 1 | 1 | a token-less play of `abr-sw` served (2xx at the hourly `play-token` check) |
| `webhook-missing` | count | 1 | 0 | an event of the feed not received within 120 s of its being fed. Excused when the event's own time is in a pause, or at or after a `planned-restart` mark, and before the later of two times: the close of the window that follows (the pause's recovery window, the restart's window), and 120 s after the pause's end or the server's new start |
| `webhook-dropped` | count | 1 | 0 | `openstreamer_webhook_dropped_total` up, excused over the same span as `webhook-missing`, by the heartbeat's time |
| `webhook-signature` | count | 1 | 0 | a delivery with a bad signature or without the `X-Soak-Key` header value |
| `webhook-file-size` | ratio | 1.01 | 2 | the file target's directory over (keep + 1) × `max_bytes`, from the uninstall |
| `edit-outcome` | count | 1 | 0 | an answer other than the expected one, or an unexpected error: of an edit, or of an hourly check that has no bound of its own |
| `runtime-reap` | s | 60 | 300 | the time from a `runtime-churn` publisher's stop to its runtime stream no longer listed (the `Value` of the operation's end event) |
| `feed-overflow` | count | 1 | 0 | `openstreamer_event_feed_overflows_total` up |
| `session-mismatch` | min | 10 | 0 | a connected long-lived player (every player row but `out-push`) with no play session of its stream and output in the sessions route, outside planned and recovery windows. The minutes run per player row |
| `metric-mismatch` | min | 5 | 0 | outside planned and recovery windows, within one heartbeat: the route's play sessions per stream and output differ from `openstreamer_stream_sessions`, `openstreamer_stream_up` from the state `running`, or `openstreamer_stream_active_input` from `active_input`. The minutes run per stream and output for the sessions, and per stream for the other two |
| `transcoder-exit` | per 24 h | 1 | 3 | a child exit not explained by a planned window |
| `encoder-fallback` | count | 1 | 0 | fallbacks or refusals up |
| `nvenc-sessions` | over expected | 1 | 3 | sessions above the 2 the soak holds (`Sample.NVENC`, read once a minute) |
| `drift-breaks` | per stream per 24 h | 1 | 0 | `openstreamer_stream_drift_breaks_total` |
| `thumbnail-age` | s | 60 | 600 | the age of `abr-sw`'s thumbnail by its `Last-Modified`, at the hourly check, outside a planned window of `abr-sw` |
| `docs-read` | ms | 1000 | 0 | the slowest read of an hourly `/docs/` check, except the first check of each server process, which builds the site: a slow one later means the site was built again (calibrated in Task 15b) |
| `console-heap` | ratio | 1.5 | 3 | the tab's JS heap, last hour over the first |
| `console-down` | samples | 1 | 3 | consecutive tab samples with the rundown not shown, outside planned windows |
| `row-silent` | cadences | 2 | 0 | a row with no record for this many of its cadences, counted in heartbeat time (pauses excluded). A window recorded as skipped and a hold are records of their row. The `heartbeat` row is not judged here: its silence is a pause, and its thinness is `heartbeat-sparse` |
| `window-error` | windows | 2 | 6 | consecutive churn or conform windows of one row that ended with `Err` set (no connection, no data), outside planned windows |
| `restart-recovery` | s | 120 | 300 | the planned restart to every stream running and every player progressing. The `planned-restart` mark opens a window on every stream and the server until then (at most 300 s), in which the bounds of `soak.RecoveryExcused` are expected: `api-down`, `server-restart`, `stall`, `stream-down`, `recovery`, `switch`, `failback`, `transcoder-exit`, `session-mismatch`, `metric-mismatch`, `webhook-missing`, `webhook-dropped`, `packager-errors`, `row-silent`, `window-error`, `console-down`, `edit-outcome`, `scan-blind`, `sample-blind` and `children-extra`. The soak starts no operation of its own in the window; the last four are for an edit or a scan that was in flight when it opened, for the samples taken while the server is down, and for the children counted while the streams come back |
| `reboot-recovery` | s | 300 | 900 | a pause's end (a `resume` included) to every stream running and every player progressing. The pause's end opens a window on every stream and the server until then (at most 900 s), in which the bounds of `soak.PauseExcused` are expected: `restart-recovery`'s list without `server-restart`, and without `transcoder-exit` when the boot did not change |
| `tool-rss` | MiB, review | 512 | 0 | `ossoak`'s own RSS |
| `tool-restarts` | per 24 h, review | 3 | 0 | `run-start` and `resume` marks |
| `paused-hours` | h, review | 24 | 0 | the run's total paused time |
| `pauses` | count, review | 10 | 0 | the run's number of pauses |
| `starved-hours` | h, review | 12 | 0 | the run's total starved time |
| `heartbeat-sparse` | heartbeats per counted hour, below, review | 323 | 0 | the heartbeats of a whole counted hour (Task 11, "Evidence"): fewer than 324 of the 360 due (`soak.SparseBeats`). Heartbeat gaps of 20 to 60 s count toward the clock, and nothing else bounds how thinly a counted hour was sampled. Graded `tool-fault` when the tool was slow, `confirmed` when the server's answers were |

### Pass conditions (`soak.FinalVerdict`, besides the bounds)

- 168 counted hours, one server uptime of at least 96 h, the epilogue done (D10). Every span of these conditions (the uptime, and the 27 h, 96 h, 5 h and 2 h spans below) is summed in heartbeat time: a pause adds nothing to a span, and ends it only when what the span measures changed across it (a new server start, generation, PID or container `StartedAt`). Four overnight suspends are therefore no third of the 96 h.
- **Wrap evidence.** Every input row whose timestamps wrap (`in-rtsp`, `in-hls`, `in-srt-listener`, `in-srt-caller`, `in-udp`, `in-rtp`, `in-httpts`) had its source run uninterrupted for at least 27 h once, past one 33-bit wrap (26.5 h; an RTP source wraps every 13.25 h). `s-rtmp`, `s-fo`, `abr-sw` and `abr-nv` each had one generation of at least 27 h (status `generation` unchanged, `since` 27 h back). On `abr-sw` and `abr-nv`, one transcoder PID lived at least 27 h, and one child lived at least 96 h, the span the child growth needs. Each `WrapRows` row saw one wrap with no `pts-jump`, and one `conform-wrap` window across it passed; the rows wrap together, about six times in 168 h (about T0+25.5 h, then every 26.5 h), and every wrap gives each due row its own window (the `conform-wrap` row). v1's soak lost every transcoded stream at a wrap. A source's span counts from the latest of its container's `StartedAt`, the server process's start and the run's `clock-start`, since a source adopted across a PATCH must wrap in front of the new server.
- **Other timestamp boundaries.** RTMP's 24-bit timestamp gives way to the extended timestamp at 16 777 215 ms (about 4.66 h): `src-rtmp` ran uninterrupted for at least 5 h into one server process with no `pts-jump` on `out-hls-ts` and `out-httpts` (the input side), and one `out-rtmp` session lived past 16 777 215 ms of RTMP time with no jump (`Progress.Beyond24`, the output side). SRT's 32-bit microsecond timestamps wrap every 71.6 min: one `out-srt` session and one `src-srtc` connection each lived at least 2 h, which the 27 h spans give.
- No finding of S1 or S2 after grading, and none under review, counting from the run's `clock-start` (calibration findings are listed and not counted, D10).
- The uninstall's lines give `dvr-disk`, `webhook-file-size` and `secret` within bounds (`secret` counts the files under the state and media directories, and the lines of the unit's journal, that hold a line of `scan.list`), and every `run-start` and `resume` mark of the run records the journal as readable by the soak's user.
- **The epilogue's conditions** (`soak.EpilogueConditions()`), which no run can meet before its epilogue: `planned-restart` (a closed `restart-recovery` window), `tab-after-restart` (a tab sample with `OK` after that window closed), and the uninstall's `uninstall-dvr-disk`, `uninstall-webhook-file` and `uninstall-secret`. `FinalVerdict` lists these apart, as `Pending`, and every other missing condition as a reason. Before the planned restart the verdict must show no reason and nothing pending but these five; before the uninstall, no reason and nothing pending but the uninstall's three (Task 18).

### Pauses, starvation and what is not soaked

- A pause is a heartbeat gap over 60 s, a wall-to-monotonic skew over 30 s (suspend), a new boot ID (reboot), or a `resume` mark (a restart of `ossoak`; the span runs from the last heartbeat before it). It is not counted. Its end opens the recovery window on every stream and the server, which excuses `soak.PauseExcused` until every stream runs and every player progresses, at most 900 s; that time is graded with `reboot-recovery`. `server-restart` is never excused across a pause, and `transcoder-exit` only across a reboot: a new server start or a rise of `NRestarts` on the same boot, between the last heartbeat before the pause and the first after it, is `server-restart` S1, and the increase of `openstreamer_transcoder_exits_total` across a same-boot pause counts toward `transcoder-exit`. After a reboot, `NRestarts` above 0 in the first readable heartbeat is `server-restart` S1 as well: the unit restarts a crashed server by itself, so a crash on the new boot before `ossoak` resumed shows only in that count. While a recovery window is open, the planned restart's included, the scheduler and `ossoak`'s own rows start nothing (Task 12's gate). A capture window or a decode probe whose span overlaps a pause or its recovery window is expected, as one over a planned window is: the tool slept or was down inside it, and what it captured is its own gap (Task 11, "Planned windows"). One that starts after the recovery window closed is judged.
- A starved minute (host CPU busy ≥ 95 %, or `MemAvailable` < 512 MiB) is not counted, and its findings wait for a grade, unless the server and its children cause it (D11). Busy leaves out the `nice` column of `/proc/stat`: by rule every test on this host runs at `nice -n 19` and yields to the server, and counted as busy it would make starved minutes that the server never felt. The CPU pressure (`some avg10` of `/proc/pressure/cpu`) is sampled beside it and shown in the report with the starved minutes, for the controller's `host-starved` grades.
- Not soaked: a DST change (the host's zone has none), a step of the wall clock, a certificate rotation (the soak's leaf lasts 60 days), multicast (D13), a network other than loopback, two operations of the soak within the same seconds (the timetable keeps them apart unless a hold shifts one, D23), the NVENC close and reopen inside a living server (`abr-nv` is never rebuilt; the rehearsal's kill of its child is the one time M7 sees it, Task 15b Step 5a), and the transcoder children's FDs one by one (another user's process: `/proc/<pid>/fd` is unreadable to the soak's user; the server's FDs come from `process_open_fds`, and each child's `FDSize` of `/proc/<pid>/status`, the size of its FD table, is sampled and reported as a coarse reading, with no bound).

### Day by day

| When | What |
|---|---|
| Day −1 | The preview uninstalled (SP-R, D24). The rehearsal (Task 15b): 60 minutes or more of the whole load from a temporary layout, without root, with one kill of the server, one of `abr-nv`'s transcoder child and one of the tool and, if the user agrees (SP-P), one 2-minute suspend; calibration of `docs-read`, and of `decode-errors` over every output |
| Day 0 | Preflight (the host's own load included: busy under 30 % over 60 s), install (SP-A), the journal check, `ossoak run`, one calibration hour (budgets, host busy under 85 %, every row has evidence, no S1 or S2 opened in its last 30 min, each earlier calibration finding explained), then `ossoak mark -kind clock-start`: T0 |
| T0 to T0+6 h | Warm-up of the first server process: counted, but outside its growth baseline |
| T0+6 h to T0+12 h | Its growth baseline. Each later process, and each transcoder PID, has its own warm-up and baseline from its start |
| Each T0+12k h | `ossoak report`, read by the controller at its scheduled task's trigger (D8, Task 17), with the pass conditions still missing and the earliest time for each span; a day report at each T0+24k h |
| About T0+5 h | The first RTMP extended-timestamp crossings (input and `out-rtmp`) |
| About T0+25.5 h, then every 26.5 h | The output wraps of the generations that started with the run, an hour before T0: the `WrapRows` rows together, within seconds (`play-s-fo` apart, by its failover holes), each with its `conform-wrap` window. The report after the first cycle lists, per row, the wraps seen and the windows passed, so a row without its window shows while five cycles are left |
| T0+144 h | The console tab starts |
| T0+168 h and the clock done | `ossoak verdict -stage before-restart` (nothing missing but the epilogue's own conditions; otherwise the run goes on), `ossoak mark -kind planned-restart`, SP-G, recovery, the tab's stop file, the load stopped, `ossoak verdict -stage before-uninstall`, SP-H, then `ossoak verdict` |
| After the verdict | The promotion (Task 19), the retirement of `rebuild` (Task 20), and SP-S: how the promoted build is installed on this host again |

---

## File structure

| Path | Task | Responsibility |
|---|---|---|
| `docs/REBUILD_PLAN.md` | 1, 5, 19, 20 | records: hand-over done, flakes, M7 row |
| `docs/getting-started/install.md`, `docs/how-to/run-as-a-service.md`, `docs/how-to/upgrade.md`, `docs/install_test.go` | 2 | installing from a release archive |
| `docs/releases/unreleased.md` | 2, 12 | notes |
| `internal/soak/{doc,severity,rows,bounds,ports,plan,players,records,timetable}.go`, `internal/soak/helpers_test.go` | 4 | the soak as data: rows, bounds, ports, layout, images, players, churn options, the timetable and its quiet beats, record types; the shared test helpers |
| `internal/soak/{sample,player,load,control}/doc.go` | 4 | scaffolds, so packages.md lists every package once |
| `docs/contribute/soak-plan.md`, `docs/soak_test.go`, `docs/contribute/_index.md`, `docs/reference/packages.md` | 4 | the soak plan page, and its tie to the code |
| `internal/soak/{ledger,guard,clock,rollup}.go` | 4b | the ledger and its streaming reader, the guard, the clock, hourly rollups |
| `internal/soak/{init,secrets,streams,mediamtx,tls,images}.go` | 6 | `ossoak init`: secrets and canaries, the server and MediaMTX configs, TLS, watermark images, `plan.json`, `plan.env` |
| `internal/soak/sample/*.go`, `.testcoverage.yml` (the `metricstest` comment) | 7 | the heartbeat sample: `/healthz`, `/metrics`, status, `/proc`, statfs, host, GPU, systemd, the journal, the tool itself; snapshots; scans |
| `internal/soak/player/*.go` | 8 | long-lived players with wrap and jump checks, churn windows, bursts, error categories |
| `internal/soak/load/*.go` | 9 | containers: runner, adoption of detached containers, sources, MediaMTX, supervisor, VOD file maker, decode probe |
| `internal/soak/control/*.go` | 10 | API client, setup, scheduler (its state read back from the API at start, the rehearse timeline, the hold near wraps), storm and flap, the failover poll, webhook receiver, SSE consumer, the matcher of feed events and deliveries, console-tab reader |
| `internal/soak/{judge,growth,report,verdict,uninstall}.go` | 11 | the incremental judge, the growth algorithm, reports, the verdict |
| `internal/soak/control/{orchestrate,watchdog,slots,gate,checks}.go`, `cmd/ossoak/*.go`, `docs/reference/cli.md`, `docs/contribute/run-a-soak.md` | 12 | the wiring of a run, its watchdog, capture slots, recovery gate and hourly checks, the binary and its docs |
| `scripts/soak/{install,uninstall,upgrade,lib}.sh`, `scripts/soak/*.test.sh`, `internal/soak/scripts_test.go` | 13 | the root scripts and their tests |
| `internal/e2e/soak_test.go` | 15 | a short soak against an in-process server |
| `.github/workflows/ci.yml`, `internal/release/workflow_test.go`, `docs/contribute/testing-and-ci.md`, `docs/contribute/release.md` | 20 | retiring `rebuild` |
| Console: `api/openapi.json`, `api/SOURCE`, `src/api/schema.ts`, `e2e/README.md` | 3 | the console's API copy |
| Console: `e2e/soak-tab.spec.ts` | 14 | the long-lived tab |

Task numbers 1 to 20 are those of review round 1; 4b and 15b are new, so the review's references stay valid.

## Execution waves

| Wave | Tasks | Merges |
|---|---|---|
| 1 | 1, 2 (server, branch `m7/handover`), 3 (console, branch `m7/api-sync`) | two pull requests: `m7/handover` into the server's `main`, `m7/api-sync` into the console's `main` |
| 2 | 4 (branch `m7/soak`, from `main` after wave 1), 5 (flake triage, branches `fix/flake-<name>` from `main`) | 4 into `m7/soak`. Each fix of 5 is its own pull request into `main` |
| 3 | 4b, 6, 8 | task branches into `m7/soak` |
| 4 | 7, 9, 10 | into `m7/soak` |
| 5 | 11, 13, 14 (console, branch `m7/soak-tab`) | 11 and 13 into `m7/soak`. 14 is a console pull request |
| 6 | 12 | into `m7/soak` |
| 7 | 15, then the whole-branch gate | `m7/soak` into `main` |
| 8 | 15b (the rehearsal, day −1) | calibration changes, if any, by one pull request into `main` |
| 9 | 16 (day 0) | – |
| 10 | 17 (days 1 to 7, and the PATCH loop) | fixes into `main` |
| 11 | 18 (epilogue, verdict, uninstall) | – |
| 12 | 19 (promotion: M6r Task 18) | its closing pull request |
| 13 | 20 (retire `rebuild`) | one pull request, then SP-K, SP-L and SP-S |

Each task branch merges `m7/soak` in before review, never rebases, and is merged with `git merge --no-ff`. A wave starts once the wave before it has merged, and once `make cover && make covercheck` passes on `m7/soak` after that merge (waves 2 to 7, before the clock counts).

## Stop points

Each is asked of the user in Vietnamese, with exactly what is asked. Nothing after a stop point runs before the user's yes.

| ID | Where | What is asked |
|---|---|---|
| SP-A | Task 16 | Run `sudo sh scripts/soak/install.sh "$SOAK"` from the checkout. It checks NVENC's `sessionCount` is 0 and the archive's SHA-256, unpacks the archive itself, creates the user `openstreamer` (comment `osv2 soak`), `/etc/openstreamer`, `/var/lib/openstreamer` with `assets` and `webhooks`, `/srv/media`, `/usr/local/bin/openstreamer`, `/usr/local/lib/openstreamer`, the link `/usr/local/bin/ostranscoder` and the unit (plus a drop-in after `docker.service` only with SP-C), then enables and starts it. Also: keep the laptop on AC power and turn off suspend for about 9 days, which the user changes in their own settings, or accept the pauses. Also: hold the host's unattended upgrades of Docker and of the NVIDIA driver for those days (the user's own setting, for example `sudo apt-mark hold` on those packages, undone with `apt-mark unhold` after the soak), or accept what an upgrade causes: a Docker upgrade ends every source and MediaMTX at once (live-restore is off), and a driver upgrade breaks new NVENC sessions until a reboot (Task 17 says how each is graded). And a notice: the unit's journal is visible to the homelab's log collectors (vector into victorialogs); it should hold no secret, which the soak checks, and its volume reaches the homelab's log store too: at `level: info` it is expected well under the `log-volume` bound of 100 MB a day, so at most about 0.7 GB over the soak. The user may say that this is too much for the log store, and then the plan sets `level: warn` before the install |
| SP-B | Tasks 15b, 16, 17, 18 | Only when NVENC's `sessionCount` is not 0 where the soak needs it, or other sessions appear during the soak: wait, or soak without `abr-nv` (the verdict then states that the NVENC row was not soaked). Before T0 the answer "without" is a new `init` without `-nvenc`. **Mid-run**, the default is to wait: the controller grades each finding the foreign sessions caused (`nvenc-sessions`, `encoder-fallback`, `abr-nv`'s stalls) with `gpu-busy` and the clock goes on once the sessions are gone. Dropping `abr-nv` mid-run means: `DELETE /api/v1/streams/abr-nv` as the editor, `abr-nv` removed from `plan.json`'s `Streams` and its `NVENC` set false (and `plan.env`'s `nvenc` line to `0`, which `upgrade.sh` reads; this and `SourceHeight` in Task 16 Step 6 are the two edits of `plan.json` by hand that this plan allows, and the next start mark's `PlanHash` records each), then `ossoak run -new-run`, which starts the 7 days again from zero |
| SP-C | Task 16, before `ossoak init` | Optional: scrape the soaked server from the homelab Prometheus. If yes, `init -api 172.17.0.1:28081`, then the user adds the scrape job below and the password file, and reloads Prometheus. The question states what a yes exposes: the API then listens on 172.17.0.1, which is not loopback, so every container on the host's Docker networks reaches it, and so does a LAN host that routes to that address when the host forwards and no firewall rule drops it; and it is Basic auth over plain HTTP |
| SP-D | Task 16 | Optional: `loginctl enable-linger` for the user, so that a logout does not pause `ossoak` |
| SP-E | Task 17 | The user tells the controller before a planned reboot |
| SP-F1 | Task 17 | A PATCH's release pull request: the user clicks Merge (M6r's Q5) |
| SP-F2 | Task 17 | After the controller has stopped `osv2-soak` (so the old run records no upgrade as findings), run `sudo sh scripts/soak/upgrade.sh "$SOAK"`. It reads the new version from `plan.env`, stops the unit, checks `sessionCount` is 0, replaces the binaries and starts the unit |
| SP-F3 | Task 17 | Withdraw the failed candidate: delete its GitHub release and keep its tag (`gh release delete vX.Y.Z --yes`) |
| SP-G | Task 18 | Run `sudo systemctl restart openstreamer` at the controller's signal, within 5 minutes of the `planned-restart` mark (the controller first sees `ossoak verdict -stage before-restart` exit 0, then exactly 2 NVENC sessions and, after the mark, `status.txt` showing the recovery gate closed with no operation in flight). The mark's window is opened by the restart itself: it closes at `restart-recovery`, at most 300 s after the server's new start |
| SP-H | Task 18 | Asked only after `ossoak verdict -stage before-uninstall` has exited 0 on the stopped run's whole ledger: once the install is gone, nothing can be extended, and a FAIL is a new run. Run `sudo sh scripts/soak/uninstall.sh "$SOAK" --yes \| tee "$SOAK/uninstall.txt"`. It permanently deletes the soak install, its recordings, VOD files and webhook files, and the user `openstreamer`. After the verdict Claude also deletes, from `$SOAK`, the soak's secret files: `secrets.json`, `scan.list`, `openstreamer.yaml`, `mediamtx.yml`, `tls/key.pem` and `console-tab.json` |
| SP-O | Task 16 Step 4, only when the journal check prints `0` | Run `sudo usermod -aG systemd-journal <your user>` (or `adm`, which also reads the system journal on Ubuntu), then log out and in again, so that the soak's scans can read the server's journal entries. It changes your account's groups; `sudo gpasswd -d <your user> systemd-journal` undoes it after the soak. Without it every hourly scan is `scan-blind` and the soak cannot pass |
| SP-P | Task 15b Step 5b, optional | Suspend the laptop once for about 2 minutes during the rehearsal (`systemctl suspend`, then wake it by hand), so that the suspend path (a `suspend` pause, its recovery, whether `drift-breaks` follows a suspend, whether `abr-nv`'s NVENC encoders survive one, and what the capture windows, the players' `Jumps` and the decode probes show across it and after it) is seen before day 0. The user may decline; then the first real suspend shows it |
| SP-Q | Tasks 15b Step 3 and 16 Step 3, only when one of preflight's three host lines is `FAIL` | The host is busy at 30 % or more before the soak has started, or another `openstreamer` or `ostranscoder` process runs, or a user unit file named `openstreamer*` exists. The controller reports those `FAIL` lines (counts only, never a command line or a path), and asks what to stop. The preview has its own stop point, SP-R; this one is for anything else, or for a preview that came back. Nothing goes on until preflight is all `ok` |
| SP-R | Task 15b Step 2b, before the rehearsal's preflight | Uninstall the `v2.0.0` preview (D24): its own uninstall script (`UNINSTALL.sh` in the preview's data folder; no root) stops and removes the user unit `openstreamer-preview.service` and the preview's binaries, and **deletes for good the preview's config, its recordings and its admin password file**. On the user's yes the controller runs that script, then checks that no user unit file named `openstreamer*` and no `openstreamer` or `ostranscoder` process is left. The user may first copy the config, or run the script themselves |
| SP-N | Task 16, and at the end | One line in the user's Claude memory index, read by every session on this host: "osv2 soak in progress until <date>: no Docker test targets, no NVENC, tests under nice -n 19 GOMAXPROCS=3, ports 21935–29999 of the soak reserved". The controller removes it after SP-H. The user may decline, and then tells other sessions themselves |
| S9 | Task 19 | The user promotes the build that passed (pre-approved for `v2.0.0`; a PATCH is a deviation, so it is asked) |
| S10 | Task 19 | Immutable releases (pre-approved). For a PATCH, the same note: an earlier candidate stays mutable |
| SP-J | Task 19 | Only when the `github-pages` environment lacks the tag policy `v*`: add it (a repo setting) |
| SP-K | Task 20 | Drop the branch policy `rebuild` from the `github-pages` environment |
| SP-L | Task 20 | Delete the remote branch `rebuild` |
| SP-M | Task 20 | GitGuardian: add `.gitguardian.yaml` that ignores `docs/testdata/lint/**`, or leave it |
| SP-S | Task 20 Step 7, after the promotion | How the promoted build is installed on this host again (the user's decision of 2026-12-14, D24): as the user service the preview was (no root: the controller installs it from the promoted archive, checked against `SHA256SUMS`, with a new config and a new password file of mode 0600 whose content is never printed); or by the docs' root install (`docs/getting-started/install.md` and `docs/how-to/run-as-a-service.md`, whose `sudo` steps the user runs); or not at all |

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
  - every file and directory that `scripts/release/build.sh` copies into a Linux stage, read from the script's `cp -- … "$stage/$name/…"` and `cp -R -- "$d/…"` lines (so a new entry in the archive fails the test until the page names it). `LICENSE-ffmpeg` is a directory, and the page installs it with `cp -R`.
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

- [ ] **Step 1: Copy the document and see the check fail (the test).** Copy the server's `internal/api/openapi.json` at C over `api/openapi.json`, and set `api/SOURCE`'s `ref` and `commit`. Run `npm run api:check` in the Node image pinned by digest in Tech Stack (`docker run --rm --name osv2-console-m7-api -u "$(id -u):$(id -g)" -e HOME=/tmp -v "$PWD":/work -w /work node:24.22.3-bookworm@sha256:49f7adaf9f1574bc45c20ea317139b39a59d7e758d0e93745e112fd85cb42623 sh -c 'npm ci --ignore-scripts && npm run api:check'`). Every later step of this task runs in that same image, by the same digest.
  Expected: FAIL, `git diff --exit-code -- src/api/schema.ts` reports the drift. If it passes, the copy changed nothing in the types: go on.
- [ ] **Step 2: Keep the regenerated types and fix.** `api:check` has already run `api:types` and rewritten `src/api/schema.ts`: keep that file, then `npm run typecheck` in the same image. Fix only what it names.
- [ ] **Step 3:** In `e2e/README.md`, the sentence "(during M6b, the `m6b/impl` worktree)" goes. The server checkout is used "at whatever branch is checked out there".
- [ ] **Step 4: Stage, then run the gate.** `npm run ci` includes `api:check`, which ends with `git diff --exit-code -- src/api/schema.ts` and so fails while the regenerated file is unstaged: first `git add api src e2e`, then in the same image `npm run ci` → exit 0.
- [ ] **Step 5: Commit** `chore(api): copy the server's openapi.json from main (M7)`, open the pull request, and merge it when `verify`, `go` and `e2e` are green.

---

### Task 4: The soak as data, and its page

**Files:**
- Create: `internal/soak/{doc,severity,rows,bounds,ports,plan,players,records,timetable}.go` and their `_test.go`; `internal/soak/{sample,player,load,control}/doc.go`; `docs/contribute/soak-plan.md`; `docs/soak_test.go`
- Modify: `docs/contribute/_index.md` (link), `docs/reference/packages.md` (five rows: `internal/soak` and its four subpackages, in a new "Soak" group)

**Interfaces:**
- Consumes: nothing new.
- Produces (every later task uses these names):

```go
package soak

type Severity uint8 // SeverityNone, S3, S2, S1; String "none", "S3", "S2", "S1"; MarshalText, UnmarshalText
func ParseSeverity(s string) (Severity, error)

type RowKind uint8 // RowInput, RowOutput, RowFeature, RowSchedule, RowMeasure; String "input", …
type Row struct{ ID string; Kind RowKind; Every time.Duration; What string; Streams []string /* the streams it needs */; Toggle bool /* its operations alternate between two states (D22) */ }
func Rows() []Row                      // the Rows table, player rows included (Every 10 s), sorted by ID
func RowByID(id string) (Row, bool)
func (p Plan) Active(r Row) bool       // every stream of r is in p.Streams; a row with no Streams is always active

type Bound struct{ ID, Unit string; S2, S1 float64; Below, Review bool }
func Bounds() []Bound                  // the Bounds table, sorted by ID
func BoundByID(id string) (Bound, bool)
func (b Bound) Grade(v float64) Severity
func BoundsHash() string               // hex SHA-256 of the canonical JSON of the table and of the three excused lists below; clock-start records it
func RecoveryExcused() []string        // the bounds the planned restart's window excuses (restart-recovery's list), sorted
func PauseExcused(sameBoot bool) []string // a pause's window (reboot-recovery's list): RecoveryExcused without server-restart, and also without transcoder-exit when sameBoot

const (
	ClockLength = 168 * time.Hour
	MinUptime   = 96 * time.Hour
	WarmUp      = 6 * time.Hour
	Baseline    = 6 * time.Hour  // from WarmUp to WarmUp+Baseline after a process's start
	SampleEvery = 10 * time.Second
	GapPause    = 60 * time.Second // a heartbeat gap above this is a pause
	SuspendSkew = 30 * time.Second // wall minus monotonic above this is a suspend
	WrapRun     = 27 * time.Hour
	ChildRun    = 96 * time.Hour
	JumpTicks   = 10 * 90000       // a step of output time above 10 s is a jump
	SparseBeats = 324              // of the 360 heartbeats due in a whole counted hour: 90 % of a 10 s row's cadences; fewer is heartbeat-sparse
)

type Ports struct{ HTTP, HTTPS, API, APITLS, RTMP, RTMPS, RTSP, RTSPS, SRT, RTMPListen, LadderSRT, UDP, RTP, RTPRTCP, SRTListener, SRTCallerTarget, MTXRTSP, MTXRTMP, MTXHLS, Hooks int }
func DefaultPorts() Ports
type PortUse struct{ Port int; Proto string /* "tcp", "udp" */; Use string }
func (p Ports) List() []PortUse
func ReservedPorts() []int            // 554, 1935, 8554 and the test suite's fixed ports (Global Constraints), 19359 included

type Layout struct{ ConfigFile, TLSDir, StateDir, MediaDir string }
func InstallLayout() Layout           // /etc/openstreamer/openstreamer.yaml, /etc/openstreamer/tls, /var/lib/openstreamer, /srv/media
func (l Layout) Under(root string) Layout // the same layout below root: the rehearsal's
func (l Layout) Paths() []string      // the four directories, the config's directory and /usr/local/lib/openstreamer
func (p Plan) GuardPaths() []string    // the guard's layout paths: p.Layout.Paths(), and ReleaseDir when set
type Images struct{ FFmpeg, MediaMTX, Playwright string }
func PinnedImages() Images            // repo:tag@sha256:<digest>, the digests of Tech Stack
type User struct{ Name, Password string }
type Plan struct {
	Version, APIHost string; Ports Ports; Layout Layout; Images Images
	NVENC bool; SourceHeight int; Streams []string
	VODSeconds int // the length of loop.mp4: 600, shorter in Task 15
	Archive, ArchiveSHA256, ReleaseDir string // set by ossoak release (Task 12); ReleaseDir is the archive's unpacked top directory
}
func LoadPlan(dir string) (Plan, error)  // dir/plan.json
func (p Plan) Save(dir string) error     // dir/plan.json and dir/plan.env (key=value lines: version, nvenc, archive, archive_sha256, api; no secret), both 0600

type PlayerSpec struct{ Row, Stream, Output string /* "hls-ts", "hls-cmaf", "dash", "httpts", "rtmp", "rtsp", "rtsp-udp", "srt", "https", "rtmps", "rtsps", "push" */; Token, Passphrase bool }
func (p PlayerSpec) SessionOutput() string // the sessions route's output name: hls-ts, hls-cmaf, https → hls; rtmps → rtmp; rtsps, rtsp-udp → rtsp; push → "" (no session on this server)
func Players(p Plan) []PlayerSpec       // the Players table, active streams only
func WrapRows() []string
type ChurnPolicy struct{ Aligned, TimeResets, TimeshiftDepth, LiveAudioLanguage bool }
func ChurnPolicyFor(row string) ChurnPolicy // the Churn options table

// The timetable (D23). A row starts at every UTC multiple of Every plus Offset.
type Cadence struct {
	Row           string
	Every, Offset time.Duration
	Length        time.Duration // nominal time from its start to its end: op-leak's unit ends on it
	Busy          time.Duration // from its start, how long a heartbeat can show its sessions, its runtime stream or its planned window
}
func Timetable() []Cadence                // the Timetable table: every cadence row of the Scheduler and of Orchestrate; conform-long has two entries
const PublisherRun = 4 * time.Minute     // a runtime-churn publisher's run
func QuietBeat(at time.Time) bool         // at's second of the minute is 20 to 29: the heartbeats op-leak reads
func EndsAgree(a, b Sample) bool          // both read the status and the sessions (APIErr empty, Sessions not nil), the same set of stream names
                                          // (runtime streams included) and equal Sessions
func Touched(p Plan, from, to time.Time, speed float64) (streams []string, every bool)
                                          // the operations of the Timetable (its schedule rows that start on second :30, the Scheduler's) with a start in [from, to),
                                          // Every and Offset divided by speed as the Scheduler runs them: the Row.Streams of their rows, sorted, the active ones only.
                                          // every is true when storm is among them. A row with no Streams adds nothing: config-put and reload change nothing,
                                          // and runtime-churn touches only its own runtime streams, which no player row plays

// Records: At is wall time, Mono the monotonic nanoseconds since this ossoak process's start (one time.Now() per process, Task 12).
// Mono is compared only between records of one process, never across a resume or a run-start mark: it starts again at each.
type Proc struct{ Name string; PID int; RSS uint64; Threads int; FDs int /* -1 unreadable */; FDSize int /* FDSize of /proc/<pid>/status, the size of the FD table: world-readable, so a child's too; 0 unread */; CPU float64 /* utime+stime, s */; Start float64 /* s since boot */ }
type ToolStats struct{ RSS, Heap uint64; CPU float64; Goroutines int }
type StreamState struct{ Name, State string; Runtime bool; Generation uint64; Since time.Time; Restarts, Rebuilds, Switches uint64; Active, TranscoderPID int; Transcoder bool /* the status has a transcoder block: a ladder's child or a thumbnailer, one child at most */ }
type Host struct{ CPUBusy float64 /* of /proc/stat, without the nice column */; Pressure float64 /* some avg10 of /proc/pressure/cpu, %; -1 when the file is absent */
	MemAvail uint64; Load1 float64; OnAC bool; NTP int /* 1 synchronised, 0 not, -1 not read at this heartbeat (the read comes once a minute) or the read failed */ }
type Sample struct { // the heartbeat: written every SampleEvery whatever fails
	At time.Time; Mono int64; Boot string /* 8 hex of boot_id */
	Healthz bool; APIErr, MetricsErr, ProcErr, JournalErr string // "" or a category word
	Server Proc; NRestarts int; Children []Proc /* Name = stream */
	Metrics map[string]float64 /* "name" or "name{k=v,…}" sorted labels; the series Task 7 keeps */
	Series int; Streams []StreamState; Host Host; NVENC int /* -1 not read at this heartbeat: the read comes once a minute */
	Sessions map[string]int /* "stream/output" → play sessions of GET /api/v1/sessions?direction=play&limit=10000, read in the same Take as /metrics; nil when unread */
	DiskFree uint64; LogBytes, LogSuppressed int64 /* journald's "Suppressed N messages" entries of the unit: the sum of N */
	Skew float64 /* wall minus monotonic since this process's start, s */; Tool ToolStats
}
type Snapshot struct{ At time.Time; Mono int64; Metrics map[string]float64 } // every series, every 5 min
type Progress struct{ At time.Time; Mono int64; Row string; Connected bool; Units, Bytes, Errors, Lost, Reconnects, Wraps, Jumps uint64; WrapIn float64 /* s to the next predicted wrap; -1 unknown */; SessionAge float64 /* s since this connection began */; Beyond24 bool /* RTMP: this session's time passed 0xFFFFFF ms */; Err string /* a category */ }
type EventKind string // "planned", "edit", "op" (a schedule row's operation: start and end, for op-leak; Got "skipped" for a window its slot could not take; for conform-wrap, Target is the WrapRows row), "hold" (an operation waited: Got "wrap" or "recovery", Value the seconds), "check" (an hourly check: Expect, Got, Value; each DVR gap is one more, Expect and Got "gap", Value its start in Unix s, Window its length), "source-exit", "source-start" (Value: the container's StartedAt, Unix s; Got "adopted" or "started"), "probe" (a decode probe: Target the output's player row, Streams its stream, Expect "ok", Got "ok" or "exit", Value the lines its ffmpeg printed, At its start and Window its length: the span the judge tests), "webhook" and "feed" (Task 10's matcher and readers: counts per minute, a refused delivery, and a missing event with its time as Value), "active-input", "storm", "wrap", "setup"
type Event struct{ At time.Time; Mono int64; Row string; Kind EventKind; Target string /* a probe's player row, or a conform-wrap operation's WrapRows row; "" otherwise */; Streams []string; Window time.Duration; Expect, Got string; Value float64 }
type Window struct{ At time.Time /* the window's start */; Mono int64; Dur time.Duration /* its length: [At, At+Dur) is the span the judge tests against planned windows and pauses; for the dvr check too it is the time of the read, not the span it reads back */
	Row string; Long, Wrap bool; Frames int; Rules map[string]int; Resets int; Err string }
type Scan struct{ At time.Time; Where string; Kinds map[string]int; Bytes int64; Blind bool }
type ConsoleTab struct{ At time.Time; OK bool; Err string /* a category; "stopped" on the tab's last line */; Heap, Nodes uint64; Rundown, Reconnects int }
type MarkKind string // "run-start" (a new run: the first, or -new-run), "resume" (any other start of ossoak run), "clock-start", "stop-clock", "planned-restart", "grade"
type Mark struct{ At time.Time; Kind MarkKind; Version, Tool, Archive, BoundsHash, Finding, Reason string; Journal bool; Severity Severity
	PlanHash string /* run-start and resume: 16 hex of SHA-256 over plan.json */; SourceHeight int /* run-start and resume: Plan.SourceHeight */ }
type Finding struct{ ID string; At, End time.Time; Row, Bound string; Severity Severity; Review, Calibration /* opened before the run's clock-start */ bool; Why string /* why Review is set: "starved", "source-exit", "review-bound"; "" otherwise */; Value float64; Count int; Text string }
type GuardHit struct{ At time.Time; Mono int64; Record string /* the refused record's kind, or "log" for a line of ossoak's own log (Task 12) */; Kinds []string /* the guard's kinds */ } // never the text
func FindingID(bound, row string, start time.Time) string // "<bound>.<row>.<UTC hour of start, 20060102T15>"; one finding per bound, row and hour. The judge appends ".cal" to a calibration finding's ID, so the finding re-opened at clock-start in the same hour has an ID of its own
type Rollup struct{ Hour time.Time; Key string /* "server/<boot>/<start>/<series>", "child/<pid>/<series>", "tool/<series>" */
	Name string /* a child's stream, or thumbnailer: beside the key, never in it, since a child sampled while the API is down has no stream name */; Min, Median, Max float64; N int }
type Record struct { // one ledger line: {"k":"sample",…}
	Kind string `json:"k"`
	Sample *Sample; Snapshot *Snapshot; Progress *Progress; Event *Event; Window *Window
	Scan *Scan; Console *ConsoleTab; Mark *Mark; Finding *Finding; Rollup *Rollup; Guard *GuardHit
}
func (r Record) Time() time.Time
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestRowsTable(t *testing.T) {
	ids := map[string]bool{}
	for _, r := range soak.Rows() { require.Regexp(t, `^[a-z0-9]+(-[a-z0-9]+)*$`, r.ID); require.False(t, ids[r.ID]); ids[r.ID] = true }
	fo, _ := soak.RowByID("failover")
	require.Equal(t, 2*time.Hour, fo.Every)
	require.Equal(t, 10*time.Second, mustRow("out-rtmp").Every)
	require.Equal(t, 10*time.Minute, mustRow("reload").Every); require.Equal(t, 15*time.Minute, mustRow("session-kick").Every)
	require.Equal(t, 10*time.Minute, mustRow("console-tab").Every); require.Equal(t, 10*time.Second, mustRow("sessions").Every)
	require.Equal(t, 30*time.Minute, mustRow("conform-long").Every); require.Equal(t, 15*time.Minute, mustRow("decode-probe").Every)
	require.Equal(t, 15*time.Minute, mustRow("runtime-churn").Every); require.Equal(t, time.Minute, mustRow("churn-players").Every)
	require.Equal(t, []string{"abr-sw"}, mustRow("session-kick").Streams)
	require.Equal(t, []string{"s-fo", "s-vod"}, fo.Streams)
	for _, p := range soak.Players(allStreamsPlan()) { require.True(t, ids[p.Row]) } // 24 player rows
	noRTSP := without(allStreamsPlan(), "s-rtsp") // test helpers: allStreamsPlan, without, mustRow, idsOf
	require.False(t, noRTSP.Active(mustRow("out-push")))
	require.False(t, noRTSP.Active(mustRow("in-rtsp")))
	require.Subset(t, idsOf(soak.Players(allStreamsPlan())), soak.WrapRows())
	noNV := without(allStreamsPlan(), "abr-nv") // SP-B's answer: soak without abr-nv
	for _, id := range []string{"storm", "config-put", "reload"} {
		require.Empty(t, mustRow(id).Streams, id); require.True(t, noNV.Active(mustRow(id)), id)
	}
	for _, id := range []string{"edit-outputs", "edit-live", "edit-timeout", "edit-rebuild", "template-rebuild", "asset-refresh"} {
		require.True(t, mustRow(id).Toggle, id)
	}
	for _, id := range []string{"config-put", "reload", "session-kick", "stream-churn", "runtime-churn"} {
		require.False(t, mustRow(id).Toggle, id)
	}
}
func TestBoundsGrade(t *testing.T) {
	stall, _ := soak.BoundByID("stall")
	require.Equal(t, soak.SeverityNone, stall.Grade(19.9)); require.Equal(t, soak.S2, stall.Grade(20)); require.Equal(t, soak.S1, stall.Grade(120))
	conform, _ := soak.BoundByID("conform"); require.Equal(t, soak.S2, conform.Grade(5))
	disk, _ := soak.BoundByID("disk-free")
	require.Equal(t, soak.SeverityNone, disk.Grade(41)); require.Equal(t, soak.S2, disk.Grade(40)); require.Equal(t, soak.S1, disk.Grade(20))
	secret, _ := soak.BoundByID("secret"); require.Equal(t, soak.S1, secret.Grade(1))
	tool, _ := soak.BoundByID("tool-rss"); require.True(t, tool.Review); require.Equal(t, soak.S2, tool.Grade(600))
	trend, _ := soak.BoundByID("trend-days"); require.Equal(t, 4.0, trend.S1)
	sparse, _ := soak.BoundByID("heartbeat-sparse"); require.True(t, sparse.Review); require.True(t, sparse.Below)
	require.Equal(t, soak.S2, sparse.Grade(323)); require.Equal(t, soak.SeverityNone, sparse.Grade(324)); require.Equal(t, soak.S2, sparse.Grade(0)) // S1 0: no such level
	extra, _ := soak.BoundByID("children-extra"); require.Equal(t, soak.S2, extra.Grade(1)); require.Equal(t, soak.S1, extra.Grade(3))
}
```

  - `TestPortsAvoidReserved`: no port of `DefaultPorts().List()` is below 1024, in 32768 to 60999, or in `ReservedPorts()`, which holds exactly 554, 1935, 8554, 11935, 15000, 15001, 18000, 18001, 18554, 19000, 19350 to 19355, 19359, 19361 to 19364 and 19999; no two are equal for one protocol.
  - `TestPinnedImages`: each image equals `repo:tag@sha256:<digest>` with the Tech Stack's three digests and tags `8.0.1`, `1.21.3`, `v1.65.1-noble`.
  - `TestChurnPolicyTable`: `ChurnPolicyFor("out-hls-ts").Aligned`, `ChurnPolicyFor("out-dash").TimeshiftDepth`, `ChurnPolicyFor("play-s-fo").TimeResets`, `ChurnPolicyFor("play-s-vod").LiveAudioLanguage` are true; `ChurnPolicyFor("out-rtmp")` is the zero value.
  - `TestFindingIDStable`: `FindingID("stall", "out-rtsp", t0)` equals `"stall.out-rtsp.20261215T03"` for `t0` = 03:41 UTC on 2026-12-15, and is the same for 03:02.
  - `TestBoundsHashChanges`: the hash is 64 hex digits, and changes when one S2 value of a copy of the table changes, and when one ID leaves a copy of an excused list (through an unexported helper over a table and the lists).
  - `TestRecordRoundTrip`: each record kind, `guard` included, marshals to one line starting `{"k":"<kind>"` and back to an equal value (an `Event` with `Target`, a `Window` with `Dur` and a `Rollup` with `Name` among them); `Plan.Save` writes `plan.env` with `nvenc=1` and no other key than the five. A `Mark` with `PlanHash` and `SourceHeight` round-trips.
  - `TestGuardPathsIncludeRelease`: `GuardPaths()` is `Layout.Paths()` plus `ReleaseDir` when set.
  - `TestRecoveryExcused`: exactly the 20 IDs of `restart-recovery`'s text, `edit-outcome`, `scan-blind`, `sample-blind` and `children-extra` among them, each a bound of `Bounds()`. `PauseExcused(false)` is those without `server-restart` (19), and `PauseExcused(true)` also without `transcoder-exit` (18).
  - `TestSessionOutput`: the mapping of `PlayerSpec.SessionOutput` for each of the twelve outputs, and every value but `""` is one of the route's outputs (`hls`, `dash`, `httpts`, `rtmp`, `rtsp`, `srt`).
  - `TestTimetableCoversRows`: every schedule row of `Rows()` but `conform-wrap`, `console-tab` and `planned-restart` has an entry in `Timetable()`, and so have `thumbnail`, `watermark`, `dvr`, `auth`, `secret-scan` and `snapshot`; `conform-long` has two. Each entry's `Every` is its row's, and each `Offset` is the Timetable table's "Starts at", written out in the test. Every scheduler row's offset ends on second 30, and every capture, probe and check on second 25 or later.
  - `TestTimetableQuietBeats`: from the table alone, over 24 h from midnight UTC. For each row that `op-leak` judges (`config-put`, `reload`, `session-kick`, `stream-churn`, `runtime-churn`, `edit-outputs`, `edit-live`, `template-rebuild`) and each of its units (one operation; for the three toggle rows, two operations in a row, in both pairings), the two beats are the last quiet beat before the start and the first one at least 60 s after the start plus `Length`. Neither beat lies in `[start, start+Busy)` of any occurrence of another entry, or of the unit's own row outside the unit, except that both may lie in one publisher's run, `[start+10 s, start+PublisherRun)` of one `runtime-churn` occurrence. Every unit passes: the table is built for all of them, and the 80 % of `TestScheduleOpWindowsClear` (Task 10) is the allowance for what a real run adds. The smallest distance from a unit's beat to another entry's `Busy` time is at least 4 s.
  - `TestQuietBeat`: 12:34:20 and 12:34:29.9 are quiet beats; 12:34:19.9, 12:34:30 and 12:34:00 are not.
  - `TestEndsAgree`: two samples with the same stream names and equal `Sessions` agree, also when their `Metrics` differ; one more runtime stream, one more play session of one key, a nil `Sessions` or an `APIErr` at either end do not.
  - `TestTouched`: with every stream active, at `speed` 1: over 12:27:25 to 12:27:40 it is `abr-sw` and `s-vod` (`edit-live`); over 03:46:25 to 03:46:40 `every` is true (`storm`); over 12:00:25 to 12:00:40 and 12:01:25 to 12:01:40 it is empty (`runtime-churn`, `config-put`); over 12:15:25 to 12:17:25 it is `s-fo` and `s-vod` (`failover`, an even hour), and over 13:15:25 to 13:17:25 empty. At `speed` 60, over the second that starts 13 s after midnight UTC it is `s-srtl` alone (`edit-outputs`, due 13.5 s in). Without `abr-sw` in the plan, `edit-live` is not active (`Plan.Active`) and the first case is empty.

  The helpers `allStreamsPlan`, `without`, `mustRow` and `idsOf` live in `helpers_test.go`, which this task owns (Global Constraints).
- [ ] **Step 2: Run them.** `go test -count=1 ./internal/soak/` → FAIL (undefined).
- [ ] **Step 3: Implement** the files above. Rows, Bounds, Ports, Players, the churn table and the Timetable are literal tables, copied from this plan's Soak design. The scaffolds are one package comment each, naming the package's job as in the File structure table. `Row.Streams`: an input row names the stream of that input kind (`in-copy`: `s-fo` and `s-vod`; `in-srt-listener`: `s-srtl` and `abr-sw`); an output row names the stream it plays and the stream that one copies (`out-abr-nv`: `abr-nv`, `abr-sw`); a feature or schedule row names the streams it touches, except `storm`, `config-put` and `reload`, which touch every stream and name none, so that dropping one stream (SP-B's answer without `abr-nv`) never makes them inactive; `watermark` names `abr-sw` alone for the same reason, and its check reads `abr-nv` too while that stream is active; a measure row names none.
- [ ] **Step 4: Write `docs/contribute/soak-plan.md`** (`type: reference`, `audience: [developers]`). Sections:
  - "What runs": the streams, sources, players, MediaMTX and ports tables, and the canaries in words (where each is planted; never its value);
  - "Rows": a table whose first column is the row ID as a code span;
  - "Bounds": `| ID | Unit | S2 | S1 | What it measures |`, with the ID as a code span and the numbers as plain text;
  - "Churn options";
  - "Timetable": the table, the quiet beat, and what follows from it (D23);
  - "Severity": S1, S2 and S3 in words, from D4, and review bounds;
  - "The clock": D8, D10, D11, D20, D21 and D22 in words, runs and resumes, calibration findings, the planned restart's window, pauses and starvation, the reason codes, PATCH restarts from D5, the freeze of D19, "Pass conditions" with the epilogue's conditions and the verdict's three stages (D10), and what is not soaked;
  - "Day by day";
  - "Budgets": D2's numbers.

  No digest on the page: it says the images are pinned in `internal/soak/plan.go`. Link it from `contribute/_index.md`.
- [ ] **Step 5: Write `TestSoakPlanMatchesCode`** in `docs/soak_test.go`. It parses the page's Rows and Bounds tables. The row IDs must equal the set of `soak.Rows()` IDs, and each bound row must equal `soak.BoundByID`'s unit, S2 and S1. The code spans of the Timetable table's first column must be exactly the rows of `soak.Timetable()`, each with its `Every`. It reports the missing and the stale entries both ways, as R-DC3's checks do. Add the five packages.md rows.
- [ ] **Step 6: Run the gate.** `go test -race -count=1 ./internal/soak/... ./docs/ && go vet ./internal/soak/... && golangci-lint run ./internal/soak/... ./docs/ && go test -count=1 -cover ./internal/soak/` → PASS, `internal/soak` coverage ≥ 85 %.
- [ ] **Step 7: Commit.** `feat(soak): the soak as data, and its plan page (M7)`

---

### Task 4b: The ledger, the guard and the clock

**Files:**
- Create: `internal/soak/{ledger,guard,clock,rollup}.go` and their `_test.go`; the fixtures `internal/soak/testdata/api/{sessions.json,streams.json,status.json,config.yaml}` (fixture values only)

**Interfaces:**
- Consumes: Task 4's records, `Bounds` (`cpu` and `rss` for starvation attribution), constants and `Plan.GuardPaths`; `redact.SecretName` and `redact.Mask`; in tests only, `redact.URL` and `config.Mask`.
- Produces:

```go
type Position struct{ File string; Offset int64 } // Offset: the byte offset after the last whole line read
type Ledger struct{ /* … */ }
func OpenLedger(dir string, g *Guard, now func() time.Time) (*Ledger, error) // now nil: time.Now. dir/ledger/YYYYMMDD.jsonl, the UTC date of now() at each write
                                                             // (never the record's time), mode 0600, appended; each line is one write(2) on an O_APPEND descriptor
func (l *Ledger) Write(r Record) error                       // ErrGuard when g refuses the line, which is then not written; a `guard` record is written in its place,
                                                             // and a refused sample is written again without Metrics, Streams and Children (the heartbeat stays)
func (l *Ledger) Close() error
func ScanLedger(dir string, from Position, fn func(Position, Record) error) (Position, error) // streams every day file from `from` in name order, one line at a time,
                                                             // through scanLines; returns the position after the last whole line, which the next call starts from (the live judge's tail)
func scanLines(r io.Reader, file string, from int64, fn func(Position, Record) error) (int64, error) // the seam: one reader, lines up to 4 MiB; a last line without
                                                             // its newline (a write in progress) is not consumed, and the returned offset stays before it
func LastRunStart(dir string) (Mark, Position, error)       // from marks.jsonl: the last indexed run-start (resumes are skipped), verified against the line at its position in its day file
func AppendMark(dir string, m Mark) error                    // ossoak mark and grade, through the same guard: first one line into the day file (O_APPEND; its offset read back
                                                             // from the descriptor after the write), then one index line {"pos":…,"mark":…} into dir/ledger/marks.jsonl
var ErrGuard = errors.New("soak: a record holds a secret or a host path")

type Guard struct{ /* … */ }
func NewGuard(layout []string, secrets ...string) *Guard
func (g *Guard) Add(secret string, until time.Time)          // a token minted at run time; forgotten at until + 2 h
func (g *Guard) Find(text []byte) []string                   // text: the journal, SSE data, webhook bodies, the soak's own lines.
                                                             // kinds: "secret", "pbkdf2-hash", "pem-key", "authorization", "home-path", "layout-path"
func (g *Guard) FindBody(body []byte, allow ...string) []string // API bodies and /metrics: known secrets, "pbkdf2-hash", "pem-key", "home-path" and "layout-path" only,
                                                             // never "authorization" by shape; allow drops kinds (GET /api/v1/config allows pbkdf2-hash and layout-path)
func (g *Guard) Check(line []byte) error                     // ErrGuard when Find finds anything

type Span struct{ From, To time.Time; Why string /* "gap", "suspend", "reboot", "resume" */ }
type Clock struct {
	Version string; Start time.Time
	Counted, LongestUptime, Paused, Starved time.Duration
	Pauses []Span; Stopped bool; StoppedBy []string; Done bool
}
type ClockState struct{ /* … JSON-marshalable, for the checkpoint */ }
func NewClockState() *ClockState
func (c *ClockState) Feed(r Record)          // heartbeat samples and marks; a resume mark opens a pause from the last heartbeat
func (c *ClockState) Stop(findingID string)  // an S1 or S2 that stops the clock
func (c *ClockState) Unstop(findingID string)
func (c *ClockState) Result() Clock
func PauseBetween(prev, cur Sample) (why string, paused bool) // the clock's rule for two heartbeats in a row: "gap", "suspend" or "reboot". Feed uses it,
                                             // and so does Orchestrate's recovery gate (Task 12), which must not wait for the judge to read the heartbeat
                                             // It is for two heartbeats of one ossoak process only: across a resume mark Mono starts again, and the mark itself is the pause

type Roller struct{ /* … */ }
func NewRoller() *Roller
func (r *Roller) Add(key string, at time.Time, v float64) []Rollup // the hours that closed
func (r *Roller) Flush() []Rollup
```

- [ ] **Step 1: Write the failing tests.**

```go
func TestClockAPIDownIsNotPause(t *testing.T) {
	c := soak.NewClockState()
	c.Feed(mark("clock-start", t0))
	for i := 0; i < 360; i++ { // 1 h of heartbeats; minutes 10 to 20 with every read failing
		s := heartbeat(t0.Add(time.Duration(i)*10*time.Second))
		if i >= 60 && i < 120 { s.Healthz, s.APIErr, s.MetricsErr = false, "timeout", "timeout" }
		c.Feed(rec(s))
	}
	r := c.Result()
	require.Empty(t, r.Pauses)
	require.InDelta(t, time.Hour.Seconds(), r.Counted.Seconds(), 10)
}
func TestClockStarvedMinutesNotCounted(t *testing.T) {
	// 2 h of heartbeats; 30 min of them with Host.CPUBusy 0.97: Counted is 1 h 30 min, Starved 30 min, no pause.
}
```

  - `TestGuardRefusesKnownSecrets`: `NewGuard(soak.InstallLayout().Paths(), "k3y-secret-value-0001")` finds `secret` in a line holding it, also inside a URL query (`?token=…`), and percent-encoded; with the Basic form `base64("u:k3y-secret-value-0001")` also given, in `Authorization: Basic <that form>` it finds `secret`; `pbkdf2-hash` in `pbkdf2-sha256$600000$…`; `pem-key` in a PEM BEGIN line; `home-path` in a home directory path; `layout-path` in `/var/lib/openstreamer/dvr`; `authorization` in the header lines `Authorization: Basic dXNlcjpwYXNz` and `Proxy-Authorization: Bearer abc.def`, a bare `Bearer eyJ…`, and the URL query pair `?mode=listener&passphrase=zzzzzzzz`, but not in `Authorization: Basic xxxxx`, `Authorization: xxxxx`, `?token=xxxxx` or `pass=xxxxx` (the server's mask, `redact.Mask`), and not in the JSON pairs `"passphrase":"zzzzzzzz"` or `"token_id":"soak-kick-1"` (a JSON or YAML key is never a shape; a JSON value is found only when it is a known secret), nor in the server's error texts as JSON log lines, `{"msg":"token: expired"}`, `{"error":"auth: no credentials"}` and `{"msg":"sessions: kicked"}` (a word that is a `redact.SecretName`, a colon and a space at the start of a JSON string value is not a header line). `{"msg":"Authorization: Bearer abc.def"}` is found. With a layout under a home directory (the rehearsal's), a path inside it is `layout-path`, not `home-path`. `FindBody(text, "layout-path")` drops that kind only, and `FindBody` never reports `authorization`. A line of row IDs and numbers passes. A token added with `Add(tok, now+2h)` is found until `now+4h`, and not after.
  - `TestGuardPassesServerRedaction`: for every canary placement of the Soak design (`s-rtsp`'s userinfo, the push URL's `pass`, `s-srtl`'s `passphrase`, `s-srtc`'s `streamid` `s`, `s-hls`'s `Authorization` header, the `hooks` target's `X-Soak-Key`) and every real secret of the config (`token_secret`, the webhook `secret`, `srt_passphrase`), the server's own masked forms pass `Find` and `FindBody` with no kind: `redact.URL` of each input and push URL, and `config.Mask` of a config text built like Task 6's with fixed fixture values (only `pbkdf2-hash` and `layout-path`, which `FindBody`'s allow list drops for the config, may appear).
  - `TestGuardPassesAPIBodies`: fixtures under `internal/soak/testdata/api/`, with fixture values: `sessions.json` with `token_id` and `token_expires_at`; `streams.json` with `passphrase=xxxxx` in an input URL and `"headers":{"Authorization":"xxxxx"}`; `status.json` with a `pushes[].target` of `…?user=soak-pub&pass=xxxxx`; `config.yaml`, masked. `FindBody` (with the config's allow list for `config.yaml`) and `Find` find no kind in any of them. The same fixtures with one fixture secret put back in clear find `secret`.
  - `TestGuardPassesSoakVocabulary`: every row ID, bound ID, `Kinds` key, category word, reason code and record kind of the soak (`play-token`, `token-bypass`, `secret`, `secret-scan`, `token-expired`, `webhook-signature`, …, enumerated from `Rows()`, `Bounds()` and the fixed lists), and a whole sample record of a fixture, pass `Find` with no kind.
  - `TestRefusedHeartbeatIsSecretNotPause`: a sample whose `Metrics` holds a label value equal to a secret is refused; the ledger then holds a `guard` record (kind `sample`, kinds `[secret]`, no text) and the heartbeat without `Metrics`, `Streams` and `Children`; a `ClockState` fed that ledger has no pause.
  - `TestLedgerDailyFiles`: with a fake `now`, writes on two UTC dates land in two files, mode 0600; a rollup of the hour 23:00 to 24:00 written at 00:00:05 lands in the new day's file (the file follows the write, not the record). A refused line is not written, and `Write` returns `ErrGuard`.
  - `TestScanLedgerTails`: `ScanLedger` returns the position after the last whole line; a line appended later, by this ledger or by `AppendMark`, is read by the next call from that position, and a trailing half line (written without its newline) is not consumed until its newline arrives.
  - `TestScanLedgerStreams`: through `scanLines` and a generator `io.Reader` (no disk): 2 000 sample lines of 18 KB and one line of 4 MiB in the middle. `runtime.MemStats.HeapInuse`, read after `runtime.GC()` inside the callback at line 100 and at line 1 900, grows by less than 8 MiB. The 4 MiB line decodes; a line over 4 MiB is an error naming its position, not its text. Through `ScanLedger` on two small day files, a scan from a mid-file `Position` starts at that line.
  - `TestLastRunStart`: of two `run-start` marks with `resume` marks between and after them, the second `run-start`, with its position. `AppendMark` while a `Ledger` writes to the same day file leaves every line whole.
  - `TestAppendMarkOrder`: the day file's line is written before the index line, and the index line's position points at it. With the index write failing (an injected error), the day file holds the mark, `LastRunStart` returns the earlier indexed `run-start`, and the error is returned. An index line whose position holds another line makes `LastRunStart` fail with an error naming the index, not a path.
  - `TestClockCounts`: heartbeats every 10 s for 2 h after a `clock-start` count 2 h. A 5 min gap counts 0 for the gap and adds a `gap` pause.
  - `TestClockSuspendPauses`: two heartbeats 10 min apart in wall time and 10 s apart in `Mono` add a `suspend` pause and count 10 s.
  - `TestClockRebootPauses`: a new `Boot` adds a `reboot` pause, and the uptime starts again.
  - `TestClockResumePauses`: a `resume` mark 25 s after the last heartbeat (a crash with `RestartSec=10`) adds a `resume` pause from that heartbeat to the next one, though the gap is under `GapPause`. The first heartbeat after the mark has a `Mono` near 0, far below the last one before it (a new process): no `suspend` pause is added for that step, and the next two heartbeats of the new process are compared as usual.
  - `TestPauseBetween`: two heartbeats 10 s apart give no pause; 70 s apart, `gap`; 10 min apart in wall time and 10 s in `Mono`, `suspend`; another `Boot`, `reboot`, whatever the gap.
  - `TestClockStarvedBySoakCounts`: minutes with `Host.CPUBusy` 0.97 in which the server's and its children's CPU rose by 3.5 core-minutes per minute are counted, not starved.
  - `TestClockDone`: 168 counted hours with one 100 h uptime give `Done`. With every uptime under 96 h it is not done. A process whose life spans 100 h of wall time with four 8 h suspends in it has a `LongestUptime` of 68 h and is not done: the uptime is summed in heartbeat time, and a pause inside a process's life adds nothing to it and does not end it. With `ProcErr` set and `Server.Start` 0 in every sample (the blind case), `LongestUptime` is 0 and it is not done. `Stop("x")` gives `Stopped` and not `Done`; `Unstop("x")` gives `Done` again.
  - `TestClockCheckpoint`: a `ClockState` marshalled to JSON after hour 50 and loaded, then fed the rest, gives the same `Result` as one fed throughout.
  - `TestRollupHourly`: 360 values in one hour give one `Rollup` with the right min, median, max and N when the next hour's first value arrives; memory holds one open hour per key.
- [ ] **Step 2: Run them.** `go test -count=1 -run 'TestGuard|TestRefusedHeartbeat|TestLedger|TestScanLedger|TestLastRunStart|TestAppendMark|TestClock|TestPauseBetween|TestRollup' ./internal/soak/` → FAIL (undefined).
- [ ] **Step 3: Implement.** `Guard.Find` also matches each secret's `url.QueryEscape` and `url.PathEscape` forms (a Basic form is given to it as a secret of its own, by `Secrets.List`), defines `authorization` by shape, never by a bare word, and in `Find` only: a header line (at the start of a line or of a JSON string value: a header name, a colon, a space, a value) whose name is `Authorization` or `Proxy-Authorization`, in any case, with a value other than `redact.Mask` or a scheme followed by it (a `redact.SecretName` is not a header name here: the server's error texts start with such words, `token: expired`, and every other header value the soak sets is a known secret or canary, found as such); a `Bearer` followed by a token; and a URL query pair (after `?` or `&`) whose name is a `redact.SecretName` and whose value is neither empty nor `redact.Mask`. A JSON or YAML key is never a shape, so the API's `token_id` and the soak's own words never match. `FindBody` looks for known secrets, `pbkdf2-hash`, `pem-key`, `home-path` and `layout-path` only. It matches `layout-path` first, on each layout path as a whole segment prefix, and then `home-path` on `/home/`, `/Users/`, `/root/` and `~/` outside the layout paths' matches. `Ledger.Write` on `ErrGuard` writes a `guard` record (the refused record's kind and the kinds found), and for a sample also the sample with `Metrics`, `Streams` and `Children` cleared, refused in turn only if that still fails (then only the `guard` record). `ScanLedger` opens each day file at or after `from.File`, in name order, and hands it to `scanLines`, which uses a `bufio.Reader` with lines up to 4 MiB, decodes one `Record` at a time, and stops before a last line that has no newline yet. `AppendMark` writes the day file's line first and the index line second, so a crash between them leaves a mark that the index lacks; that is safe because the judge starts a new run at every `run-start` it meets (Task 11), so `LastRunStart` is only where a re-judge starts reading. A sample counts toward the clock from the previous heartbeat when the gap is at most `GapPause`, the skew step at most `SuspendSkew` (read from `Mono`, so only between two heartbeats with no start mark between them), the boot unchanged, no `resume` mark between them, and the minute not starved (host busy or short of memory, and the server plus children under the `cpu` and `rss` bounds' S2: the CPU from the rise of `Server.CPU` plus each child's `CPU` over the minute); the uptime is the longest run of one `(Boot, Server.Start)`, summed like the clock, in heartbeat time: the time from one readable heartbeat of the process (`ProcErr` empty and `Server.Start` > 0) to the next, when the two are no pause apart. A pause inside a process's life adds nothing and does not end its run, a starved minute is included (the process ran), and samples whose `/proc` read failed never add to an uptime. The median of a rollup is exact over the hour's values (at most 360 per key).
- [ ] **Step 4: Run the gate.** `go test -race -count=1 ./internal/soak/ && golangci-lint run ./internal/soak/ && go test -count=1 -cover ./internal/soak/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): the ledger, the guard and the clock (M7)`

---

### Task 5: Flake triage

**Files:**
- Modify: the five tests' files, only when one is a test defect (`internal/output/srtout/srtout_test.go`, `internal/server/apply_test.go`, `internal/e2e/failover_test.go`, `internal/transcode/transcode_test.go`, `internal/server/dvr_test.go`); `docs/REBUILD_PLAN.md`, the flakes bullet only.

**Interfaces:**
- Consumes: Task 1's bullet.
- Produces: each flake classified as a test defect (fixed) or a product defect (graded on the soak scale).

- [ ] **Step 1: Reproduce (the test).** For each test, run it 30 times with its peers. Use `make ostranscoder` and `OS_TRANSCODER` for `TestSupervisorRealChild`. For `TestFailoverRTSPtoRTMP`, use `OS_MEDIAMTX_RTSP` at an already running MediaMTX on `127.0.0.1:18554`, read-only, never stopped. Otherwise start `osv2-m7-mtx` with CI's command, from `bluenviron/mediamtx:1.21.3@sha256:59e43552f3be43695b70c19424dc2a42fcec18075f88d91561a24ac5d70a586c` (the digest of Tech Stack) with `--rm --pull never`, and stop it after. Also run with `make test-ci-peers ARGS='-count=30 -run ^TestKeyRefreshFFmpeg$ ./internal/output/srtout/'` for the ffmpeg 6.1 peer.
  `go test -race -count=30 -run '^TestName$' ./pkg/`, and under load: the same run alongside `go test -race -count=1 ./internal/e2e/` in another shell.
  Record the failure rate of each.
- [ ] **Step 2: Classify** with superpowers:systematic-debugging. A test defect gets a fix on `fix/flake-<name>` with the failing reproduction first. A product defect is graded with the soak's scale. If it is S1 or S2 in the build `v2.0.0` ships, its fix and a PATCH go before Task 16 (D15). An S3 goes to the backlog.
- [ ] **Step 3: Gate of each fix:** `go test -race -count=50 -run '^TestName$' <pkg>` → 50/50 PASS, then `make test-pinned` → PASS.
- [ ] **Step 4:** Strike each triaged flake in the REBUILD_PLAN bullet with its outcome, in the fix's pull request. A flake that does not reproduce in 30 plus 30 runs stays listed as "not reproduced (M7)".
- [ ] **Step 5: Commit and merge each fix** by its own pull request into `main`.

---

### Task 6: `ossoak init`: secrets, canaries, configs, TLS, plan

**Files:**
- Create: `internal/soak/{init,secrets,streams,mediamtx,tls,images}.go`, `internal/soak/init_test.go`, `internal/soak/streams_test.go`, `internal/soak/mediamtx_test.go`

**Interfaces:**
- Consumes: Task 4's `Plan`, `User`, `Ports`, `Layout`, `PinnedImages`; `auth.HashPassword`; `config.Document`, `config.Parse`, `config.CheckPaths`, `config.Options`; `ingest.Listens`, `ingest.ListenApp`; `spec.Stream`, `spec.Template`; `go.yaml.in/yaml/v3`.
- Produces:

```go
type Secrets struct {
	Editor, Viewer                                                User
	TokenSecret, HookSecret, SRTPassphrase                        string // real
	HookHeader, MTXReadPass, MTXPubPass, SRTInPassphrase, SRTStreamS string // canaries
}
func (s Secrets) List() []string       // every value above, plus base64("soak-mtx:" + MTXReadPass)
func (s Secrets) SourceArgs() []string // the values a source's argv may hold: SRTInPassphrase
type InitOptions struct {
	Dir, Version, APIHost string; NVENC bool
	Layout Layout; LayoutRoot string // "" for the install; the rehearsal's root otherwise: Layout.Under(root), directories made
	Ports Ports; SourceHeight int
	VODSeconds int   // the VOD file's length, into Plan.VODSeconds; 0 means 600. Task 15 uses 30, so CI makes it in seconds
	Without []string // streams left out: Task 15 only
}
func Init(o InitOptions) (Plan, error)
func LoadSecrets(dir string) (Secrets, error)              // dir/secrets.json, refused unless mode 0600
func StreamDocs(p Plan, s Secrets) []spec.Stream            // the Streams table, in its order
func Templates(p Plan) []spec.Template                      // soak-edit, soak-rt
func ConfigText(p Plan, s Secrets) ([]byte, error)          // the whole server config file
func MediaMTXConfig(p Plan, s Secrets) ([]byte, error)      // the MediaMTX section of the Soak design
```

`Init` writes into `o.Dir`, which may hold `bin/` and `release/` but none of the files it writes:
- `secrets.json` (0600; passwords 24 random bytes base64url, token secret 48, hook secret 48, output passphrase 32; each canary `soakcanary-<16 hex>`, so the SRT ones are within 10 to 80 bytes);
- `scan.list` (0600, one value of `List()` per line, for `uninstall.sh`);
- `openstreamer.yaml` (0600), and with `LayoutRoot` also at `Layout.ConfigFile`;
- `mediamtx.yml` (0600);
- `tls/cert.pem`, `tls/key.pem` (0600), `tls/ca.pem`: an ECDSA P-256 CA and a leaf for `127.0.0.1`, `localhost` and `APIHost`, valid 60 days, made with `crypto/x509`; with `LayoutRoot` also into `Layout.TLSDir`;
- `assets/mark-a.png`, `assets/mark-b.png` (64×32, `image/png`, two colours);
- `console-tab.json` (0600; `OSC_SOAK_URL`, `OSC_SOAK_USER`, `OSC_SOAK_PASSWORD`, `OSC_SOAK_MIN_HOURS` `"24"`, `OSC_SOAK_OUT` `"/out"`; the env contract of Task 14);
- `plan.json` and `plan.env` (`Plan.Save`).

- [ ] **Step 1: Write the failing tests.**
  - `TestInitWritesFiles`: modes as above. `ConfigText` parses with `config.Parse` at 600000 iterations, and `config.CheckPaths(doc, layout.ConfigFile)` returns nothing. A second `Init` on the same directory fails and changes nothing. With `LayoutRoot`, the config is also at `Layout.Under(root).ConfigFile` and every path in it is below the root. Both webhook targets have `events` exactly `["*", "session.*"]` and no `streams`, and `server.transcoder.binary` is empty. `sessions.idle_timeout_sec` is unset, so an inferred session ends 30 s after its last request, which the timetable relies on (D23).
  - `TestStreamDocsMatchTable`: the names, inputs, outputs, `play_auth`, `dvr`, renditions and encoders of the Streams table. `abr-sw`'s input is `srt://127.0.0.1:29001?mode=listener`, and its renditions are exactly `480p` and `360p`, both x264; `abr-churn` has one `240p` x264 rendition. Without `NVENC`, there is no `abr-nv`. Each canary sits where the Secrets section puts it: `s-rtsp`'s userinfo, `s-hls`'s `Authorization` header, the push URL's `pass`, `s-srtl`'s `passphrase`, `s-srtc`'s `streamid` `s`, and the `hooks` target's `X-Soak-Key` header.
  - `TestNoWatermarkWithCopy`: no stream of `StreamDocs` and no template of `Templates` that has a watermark (text or image) has a rendition with `copy: true`, for both values of `NVENC`. Spec validation does not catch this, and the transcoder refuses it at construction (R-C5, `checkWatermark`), so without this test `abr-sw` would never run and `abr-nv`, which copies it, would starve.
  - `TestConfigListensOnLoopback`: every listen key of `server` has host `127.0.0.1` (or `APIHost` for `server.api.listen`), and so does every listening input URL: RTMP `?mode=listen`, SRT `mode=listener` and `udp://`.
  - `TestMediaMTXConfig`: every key ending in `Address` is `127.0.0.1:<port>` from `Plan.Ports`; `rtspTransports` is `[tcp]`; `hlsVariant` is `mpegts` and `hlsAlwaysRemux` true; `webrtc`, `srt`, `api`, `metrics`, `pprof`, `playback` and `moq` are off; three users with the permissions of the Soak design.
  - `TestInitNoSecretInPlan`: `plan.json`, `plan.env` and the config's comments hold none of `Secrets.List()` (`bytes.Contains`).
- [ ] **Step 2: Run.** `go test -count=1 -run 'TestInit|TestStreamDocs|TestNoWatermarkWithCopy|TestConfigListens|TestMediaMTX' ./internal/soak/` → FAIL.
- [ ] **Step 3: Implement.** `ConfigText` fills a `config.Document` and marshals it with `go.yaml.in/yaml/v3`; `MediaMTXConfig` marshals a map in MediaMTX's key names. The VOD mount `soak` is `Layout.MediaDir`.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/ && golangci-lint run ./internal/soak/ && go test -count=1 -cover ./internal/soak/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): init writes the soak's secrets, canaries, configs, TLS pair and plan (M7)`

---

### Task 7: The heartbeat sampler and the scans

**Files:**
- Create: `internal/soak/sample/{sampler,metrics,status,procfs,procfs_linux,procfs_other,host,system,journal,scan,tool,category}.go` and tests, with fixtures under `internal/soak/sample/testdata/proc/`
- Modify: `.testcoverage.yml`: the `^internal/metrics/metricstest` comment says it is a parser shared by the tests and `ossoak`'s sampler, exercised by the `internal/metrics`, `internal/soak/sample` and other tests, which go test does not count towards it without `-coverpkg`

**Interfaces:**
- Consumes: Task 4's records and `User`; Task 4b's `Guard`; `metricstest.Parse`; `api.Routes()` (the fake API's roles, tests only).
- Produces:

```go
type Options struct {
	API        string        // "http://127.0.0.1:28081"
	User       soak.User     // the viewer: every read but one
	Editor     soak.User     // only for GET /api/v1/config, which is an editor route
	HTTP       *http.Client  // its transport keeps at least 8 idle connections per host (MaxIdleConnsPerHost), so no read of a Take dials again
	Timeout    time.Duration // each read; 3.5 s: a Take has two stages, so a heartbeat is still written within 8 s whatever hangs
	Proc       string        // "/proc"
	DiskPath   string        // Plan.Layout.StateDir (its filesystem)
	Unit       string        // "openstreamer"; "" means PID and NRestarts come from PID, and no journal is read
	UserUnit   bool          // systemctl --user (the rehearsal's server)
	ToolUnit   string        // "osv2-soak" ("osv2-soak-rehearsal"): ossoak's own user unit, whose journal Scan also reads; "" in tests that leave it out
	PID        func(ctx context.Context) (int, error)
	Exec       func(ctx context.Context, name string, args ...string) ([]byte, error) // systemctl, nvidia-smi, journalctl, timedatectl
	NVENC      bool
	Now        func() time.Time // nil: time.Now. The once-a-minute reads (NVENC, NTP) are spaced by it
	StateDir   string        // $SOAK/state: the journal cursor files
	Guard      *soak.Guard
}
type Sampler struct{ /* … */ }
func New(o Options) *Sampler
func (s *Sampler) Take(ctx context.Context, start time.Time) soak.Sample // never fails: a failed read leaves its fields zero and sets its category
                                                                         // start: this process's time.Now(), taken once by Orchestrate. Never a time read from a mark or
                                                                         // a checkpoint: such a time has no monotonic reading, so Skew would always be 0 and no suspend seen
func (s *Sampler) Snapshot(ctx context.Context) (soak.Snapshot, error)
func (s *Sampler) Scan(ctx context.Context) []soak.Scan
func ReadProc(root string, pid int) (soak.Proc, error)
func ReadTool(root string) soak.ToolStats                // /proc/self, runtime.NumGoroutine, MemStats.HeapInuse
func KeptSeries() []string                               // the families kept in Sample.Metrics
func Category(err error) string                          // "timeout", "refused", "http-4xx", "http-5xx", "parse", "unreadable", "other"
```

- `Take` reads in two stages, each read under its own `Timeout`, so a heartbeat is written within 8 s whatever hangs. First `/metrics`, alone (parsed with `metricstest.Parse`; a refused body sets `MetricsErr` `parse`): the sampler's other requests are goroutines of the server too, and must not be in `go_goroutines` at the scrape, least of all at a quiet beat, where `op-leak`'s S2 is a median of 1 (D23). Then, concurrently: `/healthz`; `/api/v1/status` and `/api/v1/sessions?direction=play&limit=10000` into `Sessions` (counted per stream and output; a viewer route), all as the viewer; `/proc/<pid>/status` (`VmRSS`, `Threads`, `FDSize`) and `/proc/<pid>/stat` (`utime` + `stime` over `CLK_TCK` 100, which preflight checks) of the server and of every child of it whose `comm` is `ostranscoder`. The children are found by their parent PID, the fourth field of `/proc/<n>/stat`, not from the status, so they are sampled while the API is down too; each is named by the stream whose `transcoder.pid` in the status equals its PID, or `thumbnailer` when none does (a thumbnail-only stream such as `s-tpl` has a `transcoder` block with `pid` 0, since the thumbnailer reports no PID, `internal/stream/status.go`). PID 0 is never read; `/proc/<pid>/fd` when readable, else -1 (another user's process: `process_open_fds` gives the server's); `/proc/stat` (`CPUBusy` is the share of the time between two heartbeats that is neither idle, iowait nor nice: niced work yields to the server, so it is not busy), `/proc/pressure/cpu` (`some avg10`; -1 when the file is absent) and `/proc/meminfo` (host), `/proc/sys/kernel/random/boot_id`, `/sys/class/power_supply/*/online`, and `syscall.Statfs(DiskPath)`. With a unit, `systemctl [--user] show <unit> -p MainPID -p NRestarts`. With NVENC, at most once a minute, `nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader`. Once a minute, `timedatectl show -p NTPSynchronized --value`, into `Host.NTP`: 1 or 0 at the heartbeat that read it, and -1 at the five others of the minute and when the read failed, as `NVENC` is -1 at the heartbeats that did not read it. Each stream's `Transcoder` is whether its status has a `transcoder` block. The journal: `journalctl [--user] -u <unit> -o json --cursor-file <StateDir>/journal.cursor` (`--user` with `UserUnit`), counting the bytes of `MESSAGE` of entries whose `_TRANSPORT` is `stdout`, which is what the unit's processes wrote (never `--since`, and never a filter on `_COMM`: journald leaves `_COMM` out when the writer exited before its metadata was read, and those entries are a crashing process's last lines), and adding to `LogSuppressed` the N of each entry of the unit whose `MESSAGE` is journald's `Suppressed N messages from …`; a failure sets `JournalErr`. With `Unit` empty (Task 15) no journal is read and `JournalErr` stays empty. `Skew` is (At − start) − Mono. `Tool` is `ReadTool("/proc")`.
- `KeptSeries`: `process_*`, `go_goroutines`, `go_memstats_heap_inuse_bytes`, `openstreamer_stream_up`, `openstreamer_stream_generation`, `openstreamer_stream_active_input`, `openstreamer_stream_drift_breaks_total`, `openstreamer_stream_restarts_total`, `openstreamer_stream_input_eof_total`, `openstreamer_hub_subscribers`, `openstreamer_output_sessions`, `openstreamer_stream_sessions`, `openstreamer_output_resyncs_total`, `openstreamer_runtime_streams`, `openstreamer_dvr_bytes`, `openstreamer_dvr_dropped_segments_total`, `openstreamer_dvr_recoveries_total`, `openstreamer_packager_errors_total`, `openstreamer_packager_rung_gaps_total`, `openstreamer_events_dropped_total`, `openstreamer_webhook_*`, `openstreamer_event_feed_*`, `openstreamer_transcoder_*`, `openstreamer_push_up`, `openstreamer_push_failures_total`, `openstreamer_play_refused_total`, `openstreamer_sessions_revoked_total`, `openstreamer_output_rejected_total`. `Series` is the count of every series. `Snapshot` keeps every series.
- `Scan` runs `Guard.Find` over the decoded `MESSAGE` of each journal entry since its own cursor (`scan.cursor`, the same entry filter), never over the whole entry: `journalctl -o json` entries also carry `_CMDLINE`, `_EXE` and `_SYSTEMD_CGROUP`, which hold the layout's paths by design. It does the same for `ToolUnit`'s journal (`journalctl --user -u <ToolUnit> -o json --cursor-file <StateDir>/tool-scan.cursor`, the `MESSAGE` of the entries whose `_TRANSPORT` is `stdout` only), so `ossoak`'s own stderr is scanned too (`Where: "tool-journal"`). The user manager's own lines about the unit (`_TRANSPORT` `journal`, `_COMM` `systemd`) are left out by that filter: "Started osv2-soak.service - …" quotes the unit's description, which by default is its command line with the data directory's path. Tasks 15b and 16 also give the units a fixed `--description`. With `Unit` empty, `Scan` reads no journal and returns no `Scan` for one, so nothing is `Blind` for it. It runs `Guard.FindBody` over one `/metrics` body and over the bodies of `/api/v1/status`, `/api/v1/sessions` and `/api/v1/streams` as the viewer, and of `/api/v1/config` as the editor (`GET /api/v1/config` is `auth.Editor` in `internal/api`; as the viewer it is a 403, which would be `Blind` every hour). On `/api/v1/config` only `pbkdf2-hash` and `layout-path` are allowed (`FindBody`'s allow list), as REBUILD_PLAN's R-T8 backlog item allows the first and the config names the second. The API masks with `redact.Mask` and names fields `token_id`; `FindBody` never matches either (Task 4b). A place it cannot read gives `Blind: true`. It returns one `Scan` per place: counts and byte totals, never text.

- [ ] **Step 1: Write the failing tests** against `httptest` servers, a fixture `/proc` tree and a fake `Exec`:

```go
func TestTakeAlwaysReturnsHeartbeat(t *testing.T) {
	hang := make(chan struct{}); defer close(hang)
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-hang }))
	defer api.Close()
	s := sample.New(fixtureOptions(api.URL, 500*time.Millisecond))
	begin := time.Now()
	got := s.Take(context.Background(), begin.Add(-time.Minute))
	require.Less(t, time.Since(begin), 3*time.Second)
	require.False(t, got.Healthz)
	require.Equal(t, "timeout", got.APIErr); require.Equal(t, "timeout", got.MetricsErr)
	require.NotZero(t, got.Host.MemAvail); require.NotZero(t, got.Tool.RSS); require.Len(t, got.Boot, 8)
}
```

  - `TestTakeReadsEverything`: the fields of `Sample` from the fixtures, `Server.CPU` 20.0 from a `stat` with `utime` 1234 and `stime` 766, `FDSize` 64 from the fixture `status` of the server and of each child, and `Transcoder` true for every stream whose status has the block, `s-tpl` with its `pid` 0 included. The fixture tree has three `ostranscoder` children of the server: two that the status names (`abr-sw`, `abr-churn`) and one that it does not, which is sampled with `Name` `thumbnailer`; a status entry with `transcoder.pid` 0 (`s-tpl`) makes no read of `/proc/0` and sets no `ProcErr`; an `ostranscoder` with another parent and a child of the server with another `comm` are not sampled. With the status unread (`APIErr` set), the three children are still sampled, all named `thumbnailer`.
  - `TestTakeMetricsParseRefused`: a body with a malformed line gives `MetricsErr == "parse"`, and the other fields are still read.
  - `TestReadProcUnreadableFDs`: FDs is -1 for a `fd` directory with mode 0.
  - `TestTakeMonoBootSkew`: `Mono` is from `time.Since(start)`, `Boot` is 8 hex digits, and `Skew` is near 0.
  - `TestJournalCursor`: the fake `Exec` receives `--cursor-file` with a path under `StateDir`, and never `--since`; an entry whose `_TRANSPORT` is not `stdout` is not counted, and one of `stdout` that has no `_COMM` is; an `Exec` error sets `JournalErr`.
  - `TestScanCountsNotText`: a journal entry holding the secret yields `Kinds["secret"]==1`, and the `Scan`'s JSON holds no part of that entry.
  - `TestScanUsesEditorForConfig`: the fake API enforces the role of each route from `api.Routes()` (a request with the viewer's credentials on an editor route is a 403); `Scan` reads `/api/v1/config` with the editor's credentials and every other place with the viewer's, and no `Scan` is `Blind`.
  - `TestJournalSuppressed`: two entries `Suppressed 120 messages from openstreamer.service` and `Suppressed 3 messages …` give `LogSuppressed` 123.
  - `TestScanConfigAllowsHashAndLayout`, `TestScanBlindJournal`, `TestKeptSeriesFiltered`.
  - `TestScanCleanServerFindsNothing`: a fake API that serves Task 4b's `testdata/api` fixtures and a journal of real `journalctl -o json` entries (`__CURSOR`, `_TRANSPORT`, `_COMM`, `_PID`, `_CMDLINE`, `_EXE` and `_SYSTEMD_CGROUP` naming the install layout's paths, and `MESSAGE` a JSON log line) whose messages hold `redact.URL` forms of the canary URLs and the server's error texts (`token: expired`, `auth: no credentials`, `sessions: kicked`) gives every `Scan` empty `Kinds`, the tool journal's included.
  - `TestScanMessageOnly`: the same entry with a canary in `MESSAGE` gives `Kinds["secret"]` 1; with the canary only in `_CMDLINE` it gives nothing.
  - `TestScanToolJournal`: the fake `Exec` receives `--user -u osv2-soak` with `tool-scan.cursor`; a canary in one of its `stdout` messages gives a `tool-journal` scan with `Kinds["secret"]` 1. The fixture also holds the manager's line of a real start, `_TRANSPORT` `journal`, `_COMM` `systemd`, `MESSAGE` "Started osv2-soak.service - " followed by a command line under a home directory: it gives nothing.
  - `TestNoUnitNoJournal`: with `Unit` empty, the fake `Exec` never receives `journalctl`, `Take` leaves `JournalErr` empty, and `Scan` returns no journal `Scan` and none that is `Blind`.
  - `TestTakeReadsSessions`: a fake sessions route with play and publish sessions of two streams gives `Sessions` with the play counts per `stream/output` only; a failing route leaves `Sessions` nil and sets `APIErr`.
  - `TestTakeMetricsFirstAlone`: the fake API records each request's start and end and each new connection (`httptest`'s `Config.ConnState`). In every `Take`, `/metrics` is the first request and no other request is in flight while it is served; the others overlap one another. Over five `Take`s no connection is opened after the second one.
  - `TestTakeMinuteReads`: with a fake `Now` that steps 10 s a `Take`, over 12 `Take`s the fake `Exec` receives `nvidia-smi` twice and `timedatectl` twice; those two samples have `NVENC` ≥ 0 and `Host.NTP` 1, and the ten others -1 for both. A `timedatectl` that fails gives -1 at its heartbeat too, and one that prints `no` gives 0.
  - `TestHostBusyLeavesOutNice`: two `/proc/stat` readings between which only the `nice` column rose give `CPUBusy` 0, and the same rise in `user` gives 1. A fixture `/proc/pressure/cpu` with `some avg10=3.93` gives `Pressure` 3.93, and a tree without that file -1.

  Every fake API of this task answers from a table keyed by `api.Routes()`, so a route that changes role fails these tests.
- [ ] **Step 2: Run.** `go test -count=1 ./internal/soak/sample/` → FAIL.
- [ ] **Step 3: Implement.** Linux reads live in `procfs_linux.go`. `procfs_other.go` returns an error naming no path, so `go build ./...` works elsewhere. Each read runs under `context.WithTimeout(ctx, Timeout)`; `/metrics` is read first and alone, then the other reads of the `Take` run concurrently and are joined before it returns. `New` gives a nil `Options.HTTP` a client whose transport has `MaxIdleConnsPerHost` 8 (the default of 2 would close and dial two of a `Take`'s connections at every beat, which moves `process_open_fds`).
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/sample/ && GOOS=darwin go vet ./internal/soak/sample/ && golangci-lint run ./internal/soak/sample/ && go test -count=1 -cover ./internal/soak/sample/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): a heartbeat sampler of the server, its children, the host and the tool (M7)`

---

### Task 8: Players

**Files:**
- Create: `internal/soak/player/{player,hls,dash,httpts,rtmp,rtsp,srt,timecheck,fmp4time,churn,burst,category}.go` and tests

**Interfaces:**
- Consumes: Task 4's `Progress`, `Window`, `ChurnPolicy` and `JumpTicks`; `pkg/hls`, `pkg/dash`, `pkg/mpegts.NewReader` and `mpegts.TimeDecoder`, `pkg/unwrap`, mp4ff (the `moof` boxes only), `rtmp.PlayWith`, `rtsp.Dial`, gosrt; `conform.ReadHLS`, `ReadDASH`, `ReadTS`, `ReadRTMP` and `ReadRTSP` for churn.
- Produces:

```go
type Target struct {
	Row   string
	URL   string                                                      // never recorded
	TLS   *tls.Config                                                 // the soak's CA for https, rtmps, rtsps
	HTTP  *http.Client
	UserAgent string                                                  // every HTTP request's User-Agent: PlayerAgent(Row) for a long-lived player, a new ChurnAgent() for each Churn and each Hold; Burst sets its own
	Token func(ctx context.Context) (tok string, expiry time.Time, err error) // nil: none; called at each connect
	Every time.Duration                                               // Progress period; 10 s
	ReadTimeout time.Duration                                         // every read's deadline; 15 s at most
}
type Player interface {
	Run(ctx context.Context, report func(soak.Progress)) error // reconnects until ctx ends; reports every Every from its own ticker, over atomic counters, whatever a read is doing
	Drop()                                                    // closes the connection now; the reconnect is planned, not counted
}
func PlayerAgent(row string) string // "ossoak-player/<row>": one inferred session per player row
func ChurnAgent() string            // "ossoak-churn/<n>", n from a counter of the process: one inferred session per window, hold or burst session
func New(t Target) (Player, error) // .m3u8 → HLS (every variant of a master), .mpd → DASH, .ts → HTTP-TS, rtmp(s), rtsp(s) (?transport=udp), srt
type ChurnOptions struct{ Duration time.Duration; Policy soak.ChurnPolicy; AudioLanguage string }
func Churn(ctx context.Context, t Target, o ChurnOptions) soak.Window
func Burst(ctx context.Context, t Target, n int, hold time.Duration) (ok, failed int) // n short sessions within 60 s, each with a ChurnAgent() of its own, whatever t.UserAgent holds
func Category(err error) string // "timeout", "refused", "eof", "http-4xx", "http-5xx", "tls", "protocol", "token-expired", "rate-limited", "canceled", "other"
type TimeCheck struct{ /* … */ }
func NewTimeCheck(bits uint) *TimeCheck // 33: TS PTS and PCR (mpegts.TimeDecoder with AnchorRaw); 32: RTP (unwrap.New(32))
func (c *TimeCheck) Observe(track int, raw int64, discontinuity bool)
func (c *TimeCheck) Start()            // a session start: the next value of each track is a new origin
func (c *TimeCheck) Wraps() uint64
func (c *TimeCheck) Jumps() uint64
func (c *TimeCheck) WrapIn() float64   // seconds until track 0's raw time reaches 2^bits; -1 unknown
```

The time rules: a wrap is a raw value below the previous one by more than half the range. A jump is an unwrapped step on one track above `JumpTicks` either way, except at a session start or a signalled discontinuity (HLS `EXT-X-DISCONTINUITY`, a DASH Period start, a TS `discontinuity_indicator`); a signalled discontinuity within 10 s of a wrap counts as a jump. The TS players (HTTP-TS, HLS-TS, SRT) check PTS per PID and PCR, the RTSP players RTP time per track, the RTMP players the 32-bit millisecond time (jumps only), and the CMAF and DASH players `tfdt` per track (the next `baseMediaDecodeTime` equals the previous one plus the previous segment's sample durations) and the timeline's `S@t` (each equals the previous `t` plus `d` × (`r` + 1)). Each `Progress` carries `Wraps`, `Jumps`, `WrapIn` and `SessionAge`. The RTMP player sets `Beyond24` once a session's time passes 0xFFFFFF ms, the boundary where RTMP's 24-bit timestamp gives way to the extended timestamp; a jump there counts like any other.

The reports and the reads are separate: the read loop only updates atomic counters, and a goroutine per player sends a `Progress` every `Every` from a ticker, so a player blocked on a silent peer still reports (`Connected` true, `Units` unchanged), which `stall` then judges. Every read, of every protocol, runs under a deadline of `ReadTimeout` (`SetReadDeadline` on the connection, a context for HTTP), after which it counts `Errors` with `Err` `timeout` and reconnects.

**The sessions the players make.** The server infers an HLS or DASH session from the client address, the User-Agent and the token (`internal/sessions`: the key is a hash of the served name, the output, the timeshift, the client IP, the User-Agent and the token's tag), and every soak client is `127.0.0.1`. With one User-Agent for all, a churn window on a tokenless HLS or DASH row would only touch the long-lived player's session and never open one. With one for all the churn clients, a storm's 30 short HLS sessions and its 30 DASH ones would be one session each, so the storm would not churn the session table for those outputs; and `out-hls-ts` and `out-hls-cmaf`, both `hls` on `s-rtmp`, would share one session. So every client has its own: a long-lived player sends `PlayerAgent(row)`, each `Churn` window and each `Hold` a new `ChurnAgent()`, and `Burst` a new one for each of its sessions, through a `RoundTripper` that sets the header on `Target.HTTP` (the conform readers take their client from `ReadOptions.Client`). Each churn window on such a row then opens a session of its own, which the server ends 30 s after the window's last request, and `Sample.Sessions` shows it meanwhile. `Churn` and `Burst` close their idle connections when they return (`CloseIdleConnections`), so a window leaves no connection behind, only that session.

- [ ] **Step 1: Write the failing tests** with in-process peers: `httptest` for HLS, DASH and HTTP-TS, `rtmptest` and `rtsptest`, and a gosrt listener. TS bodies are written with `mpegts.NewWriter`.

```go
func TestTSPlayerCountsWrapNotJump(t *testing.T) {
	// 10 s of 25 fps video whose PTS starts at 2^33 - 5*90000: one wrap, no jump.
	body := tsBody(t, 1<<33-5*90000, 250, 3600, noDiscontinuity)
	p := runHTTPTS(t, body)
	require.EqualValues(t, 1, p.Wraps); require.EqualValues(t, 0, p.Jumps)
	require.InDelta(t, 5.0, firstProgress(t).WrapIn, 0.5)
}
func TestTSPlayerCountsJump(t *testing.T) {
	require.EqualValues(t, 1, runHTTPTS(t, tsWithStep(t, 20*90000, false)).Jumps)        // +20 s, unsignalled
	require.EqualValues(t, 0, runHTTPTS(t, tsWithStep(t, 20*90000, true)).Jumps)         // discontinuity_indicator set
	require.EqualValues(t, 1, runHTTPTS(t, tsWrapThenSignalled(t, 3*time.Second)).Jumps) // a signalled break 3 s after a wrap
}
```

  - `TestHLSPlayerCountsSegments`: a playlist that adds one segment a second reports `Units` rising. A playlist that stops reports no new units. A 404 counts `Errors`, with `Err` `http-4xx`.
  - `TestDASHPlayerCountsSegments`, `TestRTMPPlayerReconnects`, `TestRTSPPlayerUDP` and `TestSRTPlayerPassphrase` do the same per protocol.
  - `TestRTSPPlayerUnwraps32`: RTP times across 2^32 give `Wraps` 1, `Jumps` 0.
  - `TestPlayerReportsWhileBlocked`: for RTMP, RTSP and SRT, a peer that accepts, answers the handshake, then sends nothing: with `Every` 100 ms and `ReadTimeout` 1 s, `Progress` arrives every 100 ms with `Units` unchanged, and after 1 s `Errors` is 1 with `Err` `timeout` and the player reconnects.
  - `TestRTMPBeyond24`: an `rtmptest` peer sending timestamps from 0xFFFFF0 ms through the extended form gives `Beyond24` true and `Jumps` 0; a step from 0xFFFFFF to 0 without the extended form gives `Jumps` 1.
  - `TestCMAFTfdtContinuity`: continuous `tfdt` gives 0 jumps; a 20 s gap gives 1; the same gap after `EXT-X-DISCONTINUITY` gives 0. `TestDASHTimelineContinuity` the same with `S@t`.
  - `TestTSPlayerKeepsNoFrames`: `testing.AllocsPerRun` of the HTTP-TS player's per-packet path, wrap check included, is 0.
  - `TestTokenRemintAt75Percent`: with a 40 s TTL the token func is called again at 30 s and the player reconnects with it; that reconnect is not in `Reconnects`. A refusal after the token's expiry is categorised `token-expired`.
  - `TestDropReconnects`: `Drop` closes the connection, the player plays again within 2 s, and `Reconnects` is unchanged.
  - `TestBurst`: 30 sessions of 2 s against an `httptest` HLS server give `ok == 30` within 60 s, and the server saw 30 distinct `User-Agent` values, each starting `ossoak-churn/`.
  - `TestCategoryNeverQuotes`: `Category` of errors whose text holds `?token=abc…`, `passphrase=…` and a userinfo URL returns one of the fixed words, a 429 gives `rate-limited`, and `Churn`'s `Window` JSON holds none of the URL.
  - `TestUserAgents`: against an `httptest` HLS server that records each request's `User-Agent` and connection: every request of the long-lived player of row `out-hls-ts` carries `PlayerAgent("out-hls-ts")`, and that of `out-hls-cmaf` another value; every request of one `Churn` window carries one `ChurnAgent()` value (playlists and segments alike), and a second window another; and after `Churn` returns the server sees its connections closed within 1 s.
  - `TestChurnBounded`: `Churn` returns within `Duration` + 5 s on a stream that never ends, and its `Window.Rules` counts each violated rule's name. Against a refused connection it returns at once with `Window.Err` set to the category, which `window-error` judges.
- [ ] **Step 2: Run.** `go test -count=1 ./internal/soak/player/` → FAIL.
- [ ] **Step 3: Implement.** HLS and DASH poll at half the target duration and fetch every segment, counting its bytes; a TS segment goes through the same packet loop as HTTP-TS, a CMAF segment through `fmp4time.go`, which decodes its `moof` only. RTSP over UDP sets `rtsp.Config.Transport = "udp"`. The players read into reused buffers, count TS continuity errors as `Lost`, and parse a PES header's PTS in place. A token is minted again at 75 % of its life, and the player reconnects on its own schedule (for HLS and DASH, the next playlist request carries the new token). `Churn` calls the conform reader with `ReadOptions{Duration, Timeout: 15 s, AlignedSequences, TimeResets, TimeshiftDepth, AudioLanguage, Client and TLS from the target}` from the policy. It keeps only `len(Frames)`, the rule counts and `Resets`, and drops the capture at once. `Window.At` is the window's start, and `Dur` the time from it to the reader's return.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/player/ && golangci-lint run ./internal/soak/player/ && go test -count=1 -cover ./internal/soak/player/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): long-lived players that check output time, churn windows and bursts (M7)`

---

### Task 9: Containers: runner, sources, supervisor

**Files:**
- Create: `internal/soak/load/{runner,docker,adopt,host,sources,mediamtx,supervisor,vodfile,probe}.go` and tests, with `internal/soak/load/testdata/fake-docker.sh`

**Interfaces:**
- Consumes: Task 4's `Plan`, `Event`, `PinnedImages`, `Ports`; Task 4b's `Guard`; Task 6's `Secrets` (`List`, `SourceArgs`) and `MediaMTXConfig`.
- Produces:

```go
const Prefix = "osv2-soak-"
type Mount struct{ Host, Container string; ReadOnly bool }
type Spec struct{ Name, Image, Entrypoint string; Args []string; Mounts []Mount; CountStderr, Detach bool }
func (s Spec) Hash() (string, error) // 16 hex of SHA-256 over the canonical JSON of s and the bytes of each mounted file: the label osv2.soak.spec
type Proc interface{ Wait() error; Stop(ctx context.Context) error; StderrLines() int; StartedAt() time.Time; Adopted() bool }
type Runner interface{ Start(ctx context.Context, s Spec) (Proc, error) }
// Docker's Start with s.Detach: adopts a running osv2-soak-<Name> whose label equals s.Hash() (Wait is `docker wait`, StartedAt from `docker inspect`);
// otherwise removes any container of that name and runs it with -d and the label. Without Detach the container is attached, as before.
func Docker(bin string) Runner // docker run --rm --name osv2-soak-<Name> --network host --pull never --log-driver none -u <uid>:<gid> [--entrypoint E] [-v …] IMAGE ARGS; stdout dropped, stderr dropped or counted by lines
func Host(bin string) Runner   // runs bin ARGS (the e2e test), ignoring Image and Entrypoint; refuses a spec with a Mount whose Container differs from its Host
func Sources(p soak.Plan, s soak.Secrets) []Spec   // the Sources table, without pub-c<N>, probes and vodfile; only the sources that feed an active stream
                                                   // (src-mtx: s-rtsp or s-hls; src-fo: s-fo; src-ladder: abr-sw; src-rtmp: s-rtmp; …)
func Publisher(p soak.Plan, n int) Spec            // n in 0..3, name pub-c<n>
func MediaMTX(p soak.Plan, dir string) Spec        // name mtx; mounts dir/mediamtx.yml read-only at /mediamtx.yml; no Args
func VODFile(p soak.Plan, outDir string) Spec      // name vodfile; a p.VODSeconds s 640x360 MP4, +faststart, as outDir/loop.mp4; mounts outDir at the identical
                                                   // path, so its arguments name a path valid under either runner
func Probe(p soak.Plan, slot int, url string, g *soak.Guard) (Spec, error) // name probe-<slot>, slot 0 or 1; refused when g finds anything in url
func Reconcile(ctx context.Context, docker string, keep []Spec) (removed int, err error) // removes every osv2-soak-* container that is not a kept spec with its hash; at each start of ossoak run
func StopAll(ctx context.Context, docker string) (int, error)              // removes osv2-soak-* only; ossoak stop
type Supervisor struct{ /* … */ }
func Supervise(ctx context.Context, r Runner, specs []Spec, rec func(soak.Record)) *Supervisor // restarts an exited spec after 5 s; records source-exit, source-start (Value: StartedAt; Got: adopted or started)
// When ctx ends, the Supervisor stops attached specs and leaves detached ones running (D21).
func (s *Supervisor) Pause(name string, d time.Duration) error              // planned: stops, waits d, starts
func (s *Supervisor) Toggle(name string, every, total time.Duration) error  // planned: stop and start every `every` for `total`, ending started
func (s *Supervisor) RunFor(spec Spec, d time.Duration) error               // a publisher for d, then stopped
```

Every ffmpeg spec has `Entrypoint: "ffmpeg"` (the image's own entrypoint is a wrapper) and starts with `-nostats -loglevel error`. Every `Mount` of an ffmpeg spec has `Container` equal to `Host`, so `Docker` and `Host` run the same arguments; only `MediaMTX`, which `Host` never runs (no Docker, no MediaMTX: Task 12), mounts elsewhere. `Sources` and `MediaMTX` set `Detach`; `Publisher`, `Probe` and `VODFile` do not. `VODFile` runs under either runner.

- [ ] **Step 1: Write the failing tests** with `fake-docker.sh` on `PATH`, which appends its argv to a file and runs `sleep`:
  - `TestDockerArgs`: the exact argv of `src-rtmp`, `MediaMTX` and `Probe`. It holds `--rm`, `--pull never`, `--network host`, `--log-driver none`, `--entrypoint ffmpeg` for the ffmpeg images and none for MediaMTX, the name with the prefix, the image by digest, and `-nostats -loglevel error` first in ffmpeg's arguments.
  - `TestSourcesTable`: each source of the Sources table, with its destination port from `Plan.Ports` and its `-vf scale=-2:<SourceHeight>`; `src-ladder` at 720 sending `-f mpegts` to `srt://127.0.0.1:29001?mode=caller`; `src-mtx` and `src-fo` with `-rtsp_transport tcp`.
  - `TestContainersListenOnLoopback`: every listening URL among the sources' arguments (`src-srtl`) names `127.0.0.1`, and so does every `*Address` of `soak.MediaMTXConfig`.
  - `TestSourcesFollowActiveStreams`: with `s-rtsp`, `s-hls` and `s-fo` left out of `Plan.Streams`, `Sources` has no `src-mtx` and no `src-fo`; with `abr-sw` also out, no `src-ladder`.
  - `TestHostRunnerMounts`: `Host` runs `VODFile`'s arguments with the output path under `outDir` (a fake ffmpeg script writes the file it is given), and refuses a spec whose mount's `Container` differs from its `Host`. `VODFile` with `VODSeconds` 30 asks ffmpeg for 30 s.
  - `TestFixedNames`: every name that `Sources`, `Publisher(0..3)`, `MediaMTX`, `VODFile` and `Probe(0..1)` give is in the fixed set of the Sources table.
  - `TestSupervisorRestarts`: an exiting spec is started again after 5 s, and both events are recorded.
  - `TestAdoptMatchingContainer`: with the fake's `ps` listing `osv2-soak-src-rtmp` with the spec's label, `Start` runs no `docker run`, `Adopted()` is true, `StartedAt()` is the fake `inspect`'s time, and the `source-start` event says `adopted`. When the context of `Supervise` ends, no `docker stop` is issued for it.
  - `TestReplaceChangedSpec`: the same name with another label is removed (`docker rm -f`) and run again with `-d` and the new label; a change to the bytes of a mounted file (`mediamtx.yml`) changes `Hash()`.
  - `TestReconcileRemovesStrays`: `Reconcile` with the kept specs removes `osv2-soak-pub-c2` and `osv2-soak-probe-0` left by a crash, keeps the matching ones, and never names a container outside the prefix.
  - `TestSupervisorPause` and `TestSupervisorToggle`: the stop and start times, and the spec ends started.
  - `TestStopRemovesOnlySoakContainers`: `StopAll` names only containers whose name starts with `osv2-soak-` in the fake's `ps` output, leaving `osv2-mtx-m2c`, `osv2-console-soak-tab` and `grafana`.
  - `TestNoSecretInArgs`: no argv of any spec holds a value of `Secrets.List()` other than those of `Secrets.SourceArgs()`, and only `src-srtc`'s holds that one. `Probe` refuses a URL holding a token the guard knows.
- [ ] **Step 2: Run.** `go test -count=1 ./internal/soak/load/` → FAIL.
- [ ] **Step 3: Implement.** The probe's stderr is counted by lines, never stored. The Docker runner resolves `-u` from `os.Getuid` and `os.Getgid`. Adoption reads `docker ps -a --filter name=^osv2-soak- --format '{{.Names}} {{.Label "osv2.soak.spec"}} {{.State}}'` and `docker inspect -f '{{.State.StartedAt}}'`; an exited container of a kept name is removed and run again.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/load/ && golangci-lint run ./internal/soak/load/ && go test -count=1 -cover ./internal/soak/load/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): sources, MediaMTX and their supervisor in osv2-soak containers (M7)`

---

### Task 10: Control: API client, setup, scheduler, webhooks, events

**Files:**
- Create: `internal/soak/control/{client,setup,schedule,state,rehearse,edits,storm,failover,kick,receiver,events,match,console}.go` and tests

**Interfaces:**
- Consumes: Task 4's records, `Plan`, `Rows`, `Timetable`, `PublisherRun`, `QuietBeat` and `EndsAgree`; Task 4b's `Guard`; Task 6's `Secrets`, `StreamDocs` and `Templates`. Tasks 8 and 9 through local interfaces, so the packages do not import each other.
- Produces:

```go
type Client struct{ Base string; User soak.User; HTTP *http.Client }
// Every request retries a 429 up to 3 times after its Retry-After (recorded as rate-limited, never as an error).
// Every PUT, DELETE and POST carries X-Requested-By: ossoak (without it the API answers 400 before it reads the credentials);
// PutConfig sends If-Match with the ETag that Config returned (without it, 428). Every write with a body names its media type, and any other gets 415:
// PutStream application/json (internal/api/streams.go), PutConfig application/yaml (config.go), PutAsset and PutVOD application/octet-stream (assets.go, vod.go).
// NewClient's transport has DisableKeepAlives set: an idle connection to the API is one FD and one goroutine of the server, and one that an
// operation left behind would be at its unit's after-beat and not at its before-beat (D23). Nothing but NewClient builds a Client outside tests.
func NewClient(base string, u soak.User) *Client
func (c *Client) Warm(ctx context.Context) error // one request, so the login is remembered before any concurrency (internal/auth allows 4 unresolved attempts per address)
func (c *Client) Get(ctx context.Context, path string) (int, []byte, error)
func (c *Client) PutStream(ctx context.Context, s spec.Stream) (applied string, err error)
func (c *Client) DeleteStream(ctx context.Context, name string) error
func (c *Client) Config(ctx context.Context) (body []byte, etag string, err error)
func (c *Client) PutConfig(ctx context.Context, body []byte, etag string) (map[string]string, error) // stream → applied
func (c *Client) Reload(ctx context.Context) error
func (c *Client) StreamStatus(ctx context.Context, name string) (soak.StreamState, error)
func (c *Client) Mint(ctx context.Context, stream, id string, ttl time.Duration) (tok string, expiry time.Time, err error) // POST /api/v1/streams/{name}/token, action play, token ID id
func (c *Client) PutVOD(ctx context.Context, mount, path string, body io.Reader) error
func (c *Client) PutAsset(ctx context.Context, name string, body []byte) error
func (c *Client) Sessions(ctx context.Context) ([]Session, error)
func (c *Client) Kick(ctx context.Context, id string) error
type Session struct{ ID, Stream, Output, Direction, TokenID string }
func Setup(ctx context.Context, c *Client, dir string) error // uploads $dir/vod/loop.mp4 and mark.png, then POST /api/v1/reload; idempotent
type Sources interface{ Pause(name string, d time.Duration) error; Toggle(name string, every, total time.Duration) error; RunFor(n int, d time.Duration) error } // Orchestrate adapts Task 9's Supervisor: RunFor(n, d) is Supervisor.RunFor(load.Publisher(p, n), d)
type Players interface {
	DropAll()
	Burst(ctx context.Context, perProtocol int, hold time.Duration) (ok, failed int)
	Hold(ctx context.Context, row, token string, d time.Duration) error // one HLS session of the row's stream with this token, for d: session-kick's victim
	WrapIn(stream string) float64                                      // the smallest WrapIn of the stream's WrapRows players; -1 unknown
}
type Options struct {
	Plan soak.Plan; Editor, Viewer *Client; Sources Sources; Players Players
	Record func(soak.Record); Guard *soak.Guard
	Speed    float64 // 1 in production; see below
	Rehearse bool    // every row of RehearseTimeline once first, then the normal schedule
	Skip     []string // rows not run (TestSoakShort: storm, flap); empty in production
	Clock    Clock    // Now, NewTimer, Sleep: the real clock, or a fake one in tests
	Recovering func() bool // nil: never. Orchestrate's recovery gate (Task 12): true while a planned restart's or a pause's recovery window is open
}
type Clock interface{ Now() time.Time; NewTimer(d time.Duration) Timer; Sleep(ctx context.Context, d time.Duration) error }
type Timer interface{ C() <-chan time.Time; Stop() bool }
type Slot struct{ Row string; At time.Duration }
func RehearseTimeline(p soak.Plan, speed float64, skip []string) []Slot // every active schedule row of the Scheduler and of Orchestrate (churn-players, conform-long, decode-probe, docs,
                                                                         // console-read, secret-scan, snapshot), once, at i × 30 s / speed in the Rows table's order
type Scheduler struct{ /* … */ }
func NewScheduler(o Options) *Scheduler
func (s *Scheduler) Run(ctx context.Context) error           // every schedule row of the Rows table, except churn-players, conform-long, conform-wrap, decode-probe, docs, console-read and console-tab, which Orchestrate runs, and planned-restart, a manual mark
func (s *Scheduler) AudioLanguage(stream string) string      // the value in force, for the churn options
func (s *Scheduler) LoadState(ctx context.Context) error       // Run calls it first: the toggles' current values, read back from the server
func (s *Scheduler) InFlight() int                             // the operations running now, their planned windows included: status.txt shows it (Task 12)
// The feed's events and the deliveries are matched in the tool, by event ID, so that no ID and no data reaches the ledger.
type Matcher struct{ /* … */ }
func NewMatcher(clock Clock, rec func(soak.Record)) *Matcher
func (m *Matcher) Fed(id string, at time.Time)   // Events: an event of the feed, with the event's own time; an ID fed again (a replay after a reconnect) is the same event
func (m *Matcher) Delivered(id string)            // Receiver: an event of a verified delivery; for one event, either call may come first
func (m *Matcher) Run(ctx context.Context) error  // once a minute: Event{Kind: "webhook", Row: "webhook-http", Expect: "delivered", Got: "delivered", Value: the events matched};
                                                  // and for each event not delivered 120 s after it was fed (the matcher's clock, not the event's own time: a replay is fed late):
                                                  // Event{Kind: "webhook", Row: "webhook-http", Expect: "delivered", Got: "missing", Value: the event's own time, Unix s}.
                                                  // It keeps a fed ID until its delivery or those 120 s, and the IDs of the last 1024 delivered events: the feed's replay
                                                  // ring holds 256, so an event replayed after an SSE cut of any length still finds its delivery
func Receiver(addr, secret, header string, g *soak.Guard, m *Matcher, rec func(soak.Record)) (*http.Server, error) // each event of a verified delivery goes to m.Delivered;
                                                  // a refused delivery is Event{Kind: "webhook", Row: "webhook-http", Expect: "delivered", Got: "bad-signature"}
func Events(ctx context.Context, c *Client, g *soak.Guard, m *Matcher, rec func(soak.Record)) error // SSE with types=*,session.* (the webhook targets' events, so feed ⊆ deliveries), reconnecting with Last-Event-ID;
                                                  // each event's id and time go to m.Fed; its data is run through g, and a hit is a Scan{Where: "events"} of counts;
                                                  // once a minute Event{Kind: "feed", Row: "event-feed", Value: the events read}, and for a reset frame one with Got "reset"
func TailConsole(ctx context.Context, path string, rec func(soak.Record)) error // console-tab.jsonl lines into ConsoleTab records; a file that does not exist yet is waited for
                                                  // (the tab starts at hour 144, and a PATCH moves the old run's file aside: Task 17)
```

**Speed** divides every schedule cadence and offset and every perturbation length (the failover pause, the flap's period and length, the storm's hold, a publisher's run). It never scales a bound, a planned window's recovery allowance, the sample period, a player's progress period or the clock. (Orchestrate also divides the capture windows' lengths by it, with a floor of 10 s: Task 12.) `TestScheduleOrder` runs at `Speed` 1 on a fake clock, so the real windows and the per-stream serialization are what it checks.

The scheduler runs each of its rows at the `Every` and `Offset` of `soak.Timetable()` (the Soak design's Timetable, D23), both divided by `Speed`: a row's next start is the next UTC multiple of `Every` plus `Offset` on `Options.Clock`, so at `Speed` 1 every operation starts at second :30 of its minute, 10 s after a quiet beat. A publisher of `runtime-churn` runs `soak.PublisherRun`, and the operation ends when the runtime stream is no longer listed. Its end event has `Expect` `reaped` and, as `Value`, the seconds from the publisher's stop (`Sources.RunFor` returned) to the first status that no longer lists the stream, read once a second from that stop on, which is what `runtime-reap` grades; `Got` is `reaped`, or `listed` when the stream is still there after 300 s, at which the operation ends. `edit-rebuild` toggles `s-httpts`'s layout at each operation and `abr-churn`'s bitrate at every second one. With `Rehearse`, the rows of `RehearseTimeline` run once first, at their slots, then the normal schedule. It serializes rows that touch one stream.

**The config lock.** Every operation that changes the config text, or reads it to write it back, takes one lock for its requests: `config-put`, `reload` and `template-rebuild`, and every `PUT` and `DELETE` of a stream (`edit-outputs`, `edit-live`, `edit-timeout`, `edit-rebuild`, `stream-churn`). Each of those changes the config's ETag, and one that a hold had moved between a `Config` and its `PutConfig` would make that `PutConfig` a 412, an `edit-outcome` S2 of the soak's own making. The lock is taken after the stream locks and held for the requests only, never across a planned window, so it adds no deadlock. With it, a 412 means a writer that is not the soak, and stays a finding: `PutConfig` does not retry one. `storm`, whose `Row.Streams` is empty, takes the lock of every stream of `Plan.Streams` at run time, in sorted order. `config-put` and `reload` record `op` events only: no `planned` event, so they open no window (TestSoakShort's planted stall relies on that).

**State at start.** `LoadState` reads `GET /api/v1/streams` (the viewer), `GET /api/v1/config` (the editor) and the asset `mark.png`, and sets every toggle from what the server holds: `s-srtl`'s httpts output, `s-vod`'s audio language, `abr-sw`'s watermark text, `s-udp`'s `timeout_sec`, `s-httpts`'s layout, `abr-churn`'s bitrate, `soak-edit`'s thumbnail interval and which of `mark-a.png` and `mark-b.png` is in place. A restart of `ossoak` therefore expects what the server will answer.

**Holding near a wrap.** A row whose streams include one with a `WrapRows` player, and `storm`, waits while that stream's `Players.WrapIn` is under 180 s or the wrap passed less than 180 s ago (WrapIn above the wrap period minus 180 s), then runs at the next second :30, recording the delay as `Event{Kind: "hold", Row, Got: "wrap", Value: seconds}`. A discontinuity within 10 s of a wrap counts as `pts-jump`, and a storm across a wrap would cost its `conform-wrap` window.

**Holding in a recovery window.** Before each operation the scheduler asks `Options.Recovering`. While it answers true (a planned restart's window or a pause's recovery window is open: Task 12's gate), the operation waits, asking once a second. When it answers false, the operation runs at the next second :30 and records `Event{Kind: "hold", Row, Got: "recovery", Value: seconds}`. The gate follows the judge's window, which closes when every stream runs and every player progresses or at its cap, so the wait is at most that cap. An operation already running when the gate closes goes on to its end, and may fail there: `edit-outcome` is excused inside the window for that. A `hold` event is a record of its row, so a held row is not silent. Rows held together start at the same second :30 and are serialized by their locks.

**Operations.** Each operation of a schedule row is bracketed by `Event{Kind: "op", Row}` at its start and end, which `op-leak` reads. On a toggle row, the start event's `Expect` is the state the operation starts from and the end event's `Got` the state it leaves, read back from the server's answer (a failed edit leaves the state it started from), as short fixed words, never a value of the config: `edit-outputs` `on`/`off`, `edit-live` `en`/`vi` (the watermark text follows the language), `edit-timeout` `10`/`12`, `edit-rebuild` the layout and the bitrate joined (`both/300`, `video/300`, `both/320`, …), `template-rebuild` `10`/`20`, `asset-refresh` `a`/`b`. `session-kick` mints a token with ID `soak-kick-<n>` for `abr-sw`, opens `Players.Hold` with it, finds the session whose `TokenID` is that ID, kicks it, checks that a new session with that token is refused for 60 s, and checks that `out-abr-sw` progressed meanwhile. Before each perturbation it records an `Event{Kind: "planned", Streams, Window}` whose window is the row's recovery bound plus its length (`storm`: every stream, 60 s plus the hold). `edit-rebuild` of `abr-churn` names only `abr-churn`. After each edit it records an `Event{Kind: "edit", Expect, Got}`. During each `failover` and `flap` window it polls `StreamStatus("s-fo")` every second and records an `Event{Kind: "active-input", Value}` on each change. Every mutation goes as the editor, and so does `GET /api/v1/config`; every other read goes as the viewer.

- [ ] **Step 1: Write the failing tests** against a fake API built on `httptest` that records requests, answers like `openapi.json`, enforces the roles of `api.Routes()`, and enforces `X-Requested-By` on every write and `If-Match` on `PUT /api/v1/config`, as `internal/api` does (this fake is the one Task 12 reuses):

```go
func TestScheduleOrder(t *testing.T) {
	api, clock := newFakeAPI(t), newFakeClock(t0)       // t0 is midnight UTC; the fake clock fires timers as the test advances it
	recorded := newRecorder(t)                          // keeps the records the scheduler writes
	s := control.NewScheduler(opts(api, clock, 1, recorded)) // Speed 1: real windows, real cadences
	advance(t, s, clock, 24*time.Hour)                  // steps the fake clock, waiting for the scheduler to block each time
	for row, n := range map[string]int{"edit-outputs": 48, "edit-live": 24, "edit-timeout": 12, "edit-rebuild": 8, "template-rebuild": 24,
		"config-put": 144, "reload": 144, "session-kick": 96, "stream-churn": 24, "asset-refresh": 12, "runtime-churn": 96,
		"failover": 12, "storm": 4, "flap": 1} {
		require.Equal(t, n, api.count(row), row)
	}
	require.Zero(t, api.overlapsOnOneStream())
	require.Zero(t, recorded.planned("config-put")); require.Zero(t, recorded.planned("reload")) // no window
}
```

  - `TestSpeedScalesCadenceNotBounds`: at `Speed` 60, `failover`'s pause lasts 3 s and its recorded window is 3 s plus the `failback` bound's 45 s.
  - `TestRehearseRunsEveryRowOnce`: `RehearseTimeline(allStreams, 240, nil)` lists exactly the rows named in the test (written out, not computed), each once, at i × 30 s / 240; with `Rehearse` and the fake clock, the scheduler's rows each have one operation by their slot plus their window, before any second one.
  - `TestSchedulerDerivesStateAtStart`: a fake API whose `s-vod` has `audio_language: vi`, whose `s-udp` has `timeout_sec: 12` and whose `mark.png` equals `mark-b.png`: after `LoadState`, `AudioLanguage("s-vod")` is `vi`, the next `edit-live` sets `en`, the next `edit-timeout` sets 10 and expects `live`, and the next `asset-refresh` sends `mark-a.png`.
  - `TestSchedulerHoldsNearWrap`: with `WrapIn("s-fo")` at 120 s, a due `failover` waits until the fake clock passes the wrap plus 180 s, then starts at the next second :30 and records a `hold` event with `Got` `wrap` and the seconds waited; with `WrapIn` unknown it does not wait.
  - `TestSchedulerHoldsInRecovery`: with `Recovering` true from 00:01:00 to 00:09:00 of the fake clock, no operation starts in between, and the `runtime-churn` that started at 00:00:30 runs to its end; at 00:09:30 the rows whose slot fell in between (`config-put`, `reload`, `edit-rebuild`, `edit-timeout`) each run once, serialized by their locks, each with a `hold` event of `Got` `recovery` (480 s for `config-put`), and each row's next slot is its normal one. With `Recovering` nil nothing ever waits.
  - `TestScheduleStartsOnTheGrid`: over 6 h at `Speed` 1, every `op` start event of every row is at second 30 of a minute, at its row's offset of `soak.Timetable()`; at `Speed` 60 the starts are at the offsets divided by 60.
  - `TestScheduleOpWindowsClear`: the scheduler on the fake clock for 24 h from midnight UTC at `Speed` 1, against the fake API, which keeps what a heartbeat would read: the stream names (a runtime stream from 2 s after its publisher's start until 35 s after its end, as the server's reaper does) and the play sessions (the kick's victim, from its `Hold` to its kick). From `soak.Timetable()`'s `Busy` the test adds the sessions of the rows that Orchestrate runs (a churn window each minute on a row drawn from a seeded generator, the `conform-long` windows, the probes, the hourly checks). It builds a `soak.Sample` at every quiet beat, and each unit of the rows that `op-leak` judges (`config-put`, `reload`, `session-kick`, `stream-churn`, `runtime-churn`, `edit-outputs`, `edit-live`, `template-rebuild`) from the recorded `op` events, as Task 11 does. A unit is valid when `soak.EndsAgree` holds for its two beats and no recorded planned window is open at either. At least 80 % of each row's units are valid; the test logs each row's share (the Timetable is built for 100 %, and the 20 % is the allowance for what a real run adds). A second run with one `failover` held for 6 min by a wrap still gives every row 80 %.
  - `TestConfigLock`: with a fake API that delays each write by 200 ms and a `stream-churn` held so that it becomes due while a `config-put` is between its `Config` and its `PutConfig`, the `DELETE` reaches the API only after that `PutConfig`, no request gets a 412, and no `edit-outcome` is recorded. A 412 that the fake gives for another reason is recorded as `edit-outcome`, with no retry.
  - `TestSessionKickOwnToken`: the kick names the session with `TokenID` `soak-kick-1`, never one without a token, and the check of `out-abr-sw`'s progress is recorded.
  - `TestOpEventsBracket`: every operation of `config-put` is bracketed by two `op` events. On `edit-live`, the end events' `Got` alternate `en` and `vi`; with the fake API refusing one edit, that operation's `Got` equals its `Expect`.
  - `TestEditOutcomeRecorded`: an answer `live` where `outputs` was expected is recorded with `Expect` and `Got`.
  - `TestFailoverPolledEverySecond`: a fake status that switches at 7.4 s yields an `active-input` event within 1 s of it.
  - `TestStormDropsAndBursts`: `DropAll` once and `Burst(ctx, 30, 2s)` once per storm, inside one planned window naming every stream.
  - `TestReceiverVerifiesSignature`: a body signed per `send-webhooks.md` (`X-OpenStreamer-Timestamp`, `X-OpenStreamer-Signature: sha256=…`) with the right `X-Soak-Key` is counted; a bad signature, or a wrong or missing header value, is refused and counted as such, and no record holds the header's value.
  - `TestEventsResume`: after a cut, it reconnects with `Last-Event-ID` and counts a `reset` frame.
  - `TestMintAddsToGuard`: each minted token is passed to `Guard.Add` with its expiry.
  - `TestEventsGuarded`: an event whose data holds a known secret yields a `Scan` with `Kinds["secret"]` 1 and no text.
  - `TestSetupIdempotentAndReloads`: two calls upload each file once and reload twice.
  - `TestRetryOn429`: a 429 with `Retry-After: 1` is retried and counted as `rate-limited`; `Warm` makes exactly one request.
  - `TestRuntimeReapRecorded`: with a fake API that lists the runtime stream until 35 s after its publisher's stop, the end `op` event of `runtime-churn` has `Got` `reaped` and a `Value` of 35 within 1 s; with one that lists it for good, the operation ends 300 s after the stop with `Got` `listed`.
  - `TestMatcher`: on the fake clock, an event fed and then delivered, and one delivered and then fed, are both in the minute's `webhook` event (`Value` 2); an event fed and never delivered gives one `missing` event 120 s after it was fed, whose `Value` is the event's own time; an ID fed twice is one event; an event delivered and then fed 300 s later with its own, old time (a replay after an SSE cut) is matched and never `missing`; after 10 000 events the matcher holds only the fed IDs of the last 120 s and 1024 delivered ones; no record holds an ID.
  - `TestClientLeavesNoConnection`: against an `httptest` server that counts its open connections (`Config.ConnState`), the count is back to 0 within 100 ms of the return of each method of a `NewClient` client.
  - `TestClientSendsRequiredHeaders`: the fake API answers 400 to a write without `X-Requested-By`, 428 to `PUT /api/v1/config` without `If-Match`, 412 to a stale one, and 415 to any media type but the route's (`application/json` for a stream, `application/yaml` for the config, `application/octet-stream` for an asset and a VOD file), as `internal/api` does; every method of `Client` that writes succeeds against it, and `PutConfig` sends the ETag that `Config` returned.
  - `TestNoWrongPasswords`: no request ever carries a wrong password. The failed-login limiter is keyed by client IP and would lock out the soak itself.
  - `TestTailConsole`: a file created after the start is read from its first line; lines appended to the file after the start become `ConsoleTab` records; a partial line waits for its end; the tab's last line, with `err` `stopped`, becomes a record like any other.
- [ ] **Step 2: Run.** `go test -count=1 ./internal/soak/control/` → FAIL.
- [ ] **Step 3: Implement.** One goroutine per schedule row, each a timer loop on `Options.Clock` that computes its next start from the wall clock, `soak.Timetable()` and `Speed`; a per-stream mutex is held across a row's operation and its planned window, taken in the order of the row's `Streams`, sorted, so two rows never deadlock. The receiver verifies with `crypto/hmac` and compares the header with `subtle.ConstantTimeCompare`. `Events` parses SSE with a `bufio.Scanner`, hands each event's `id` and `time` to the matcher, and records counts, never an ID or the data. The receiver's bodies are JSON arrays of events (`internal/webhook`), each with the `id` the feed gave it.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/control/ && golangci-lint run ./internal/soak/control/ && go test -count=1 -cover ./internal/soak/control/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): the API client, the schedule, storms and flaps, the webhook receiver and the event feed (M7)`

---

### Task 11: The judge, reports, verdict

**Files:**
- Create: `internal/soak/{judge,growth,report,verdict,uninstall}.go` and tests

**Interfaces:**
- Consumes: Task 4's records, `Bounds`, `Rows`, `WrapRows`, `FindingID`, `BoundsHash`, `QuietBeat`, `EndsAgree`, `RecoveryExcused` and `PauseExcused`; Task 4b's `ScanLedger`, `LastRunStart`, `ClockState`, `Roller`.
- Produces:

```go
type Judge struct{ /* … JSON-marshalable: the checkpoint */ }
func NewJudge(p Plan) *Judge
func (j *Judge) Feed(pos Position, r Record) []Finding // the findings that this record opened or changed
func (j *Judge) Findings() []Finding                    // sorted by ID, grades applied
func (j *Judge) Clock() Clock
func (j *Judge) Position() Position                     // after the last record fed
func (j *Judge) Recovering() bool                       // as of the last record fed, a planned restart's window or a pause's recovery window is open: the gate asks it (Task 12)
func LoadJudge(p Plan, b []byte) (*Judge, error)        // a checkpoint written with json.Marshal(j)
func Rejudge(dir string, p Plan) (*Judge, error)        // a fresh judge over the ledger from the last run-start mark (LastRunStart: resumes are inside the run)
func Increase(v []float64) float64                      // counter increase, a drop is a reset
type Growth struct{ Base float64; Days []float64; Rising int }
func GrowthOf(hourly []Rollup, start time.Time) Growth  // one key's rollups; start = its process's start
type Uninstall struct{ DVRBytes, WebhookFileBytes, WebhookFileLimit int64; SecretFiles, SecretJournalLines int }
func ParseUninstall(b []byte) (Uninstall, error)        // the key value lines of Task 13
func DailyReport(j *Judge, day int) ([]byte, Severity)  // Markdown; the worst severity open
type Verdict struct{ Pass bool /* no reason and nothing pending */; Reasons, Pending []string /* condition IDs, sorted */; Clock Clock; Findings []Finding }
func Conditions() []string          // every condition ID FinalVerdict can name: a word, or a word and a colon before a row, a stream or a finding ID. clock, uptime, bounds-hash,
                                    // journal, finding:, review:, evidence:, source-span:, generation-span:, pid-span:, child-span:, wrap-seen:, wrap-window:, rtmp-input,
                                    // rtmp-output, srt-span, tab-day, and the epilogue's five
func EpilogueConditions() []string  // planned-restart, tab-after-restart, uninstall-dvr-disk, uninstall-webhook-file, uninstall-secret: the only IDs Pending ever holds
func UninstallConditions() []string // the last three of them
func FinalVerdict(j *Judge, u *Uninstall) (Verdict, []byte) // u nil: the uninstall's three conditions are pending
type Stage uint8                    // StageFinal, StageBeforeRestart, StageBeforeUninstall
func ParseStage(s string) (Stage, error) // "final", "before-restart", "before-uninstall"
func (v Verdict) Go(s Stage) bool   // final: Pass. before-restart: no reason, and Pending within EpilogueConditions. before-uninstall: no reason, and Pending within UninstallConditions
```

Rules:
- **Memory.** The judge holds per-row and per-bound state, the open hour of each rollup key (the `Roller`), and the hourly rollups of the growth keys (a float per key per hour). It never holds samples. For the overlap tests below it also holds the planned windows, the planned restart's windows and the pauses with their recovery windows of the last 4 h of record time, and the DVR gap starts it has judged in that time. A finding is one per `FindingID`; a later record of the same bound, row and hour updates its `End`, `Value` and `Count`.
- **What it reads.** Every record of the ledger in write order, whoever wrote it: the marks of `ossoak mark` and `ossoak grade` arrive like the tool's own records (the live judge tails the ledger, Task 12). It skips `finding` and `rollup` records, its own cache. Every `run-start` mark it meets resets it to a fresh run, so a re-judge from an earlier position gives the same result as one from the last `run-start`.
- **Growth.** Per server process (`Boot`, `Server.Start`) and per transcoder PID, from the rollups of its own life: `Base` is the median of the hourly minima over [WarmUp, WarmUp+Baseline) after its start, `Days[d]` the median of day d's hourly minima minus `Base`. Only a process that lived `WarmUp + Baseline + 24 h` is judged. Grade the largest day with its growth bound. CPU growth uses the hourly rate, ΔCPU over the hour as a percentage of a core. `Rising` is the run of days, up to the last, each above the one before. `Rising ≥ 4` files a `trend-days` finding: S2 when the last day is at or above a quarter of the series' S2 bound, S1 when it is at or above that S2. A child's rollups are keyed by its PID alone, and its name (its stream, or `thumbnailer`) is carried beside them as `Rollup.Name`, the last stream name its samples had: a child sampled while the API is down is named `thumbnailer` for those samples, and must stay one series.
- **The heartbeat.** `api-down` is the time of consecutive heartbeats with `Healthz` false or `APIErr` or `MetricsErr` set. A refused `/metrics` body is also `metrics-parse`. A scan with `Blind` is `scan-blind`. A `guard` record is `secret` S1 (row `secret-scan`), never a pause.
- **Calibration.** A finding whose start is before the run's `clock-start` gets `Calibration: true` and the `.cal` suffix on its ID. It never stops the clock, the reports list it apart, and the verdict ignores it. At the `clock-start` mark every open episode closes (its `End` is the mark's time); a condition still present then (a stream still down, a player still without progress, a bound still exceeded) opens a new finding that starts at `clock-start`, which is not a calibration finding.
- **Episodes and aggregates.** A per-record finding (a stall, a stream down, `api-down`, …) starts when its condition starts and is one episode until the condition ends. An aggregate finding (`rss-growth` and every growth bound, `trend-days`, `op-leak`, `cpu`, `dvr-size`, `log-volume`) starts at the time of the record that first graded it at a severity, and later gradings update it while it holds; its start is never its process's start, so a leak of the first server process is never a calibration finding.
- **Evidence.** A row has evidence by its kind, over the counted hours and days. A counted hour is a block of 3600 s of counted heartbeat time, numbered from the run's `clock-start` (from its `run-start` when there is none yet: the rehearsal and the calibration hour). The last block is partial: it is an hour of its own once it holds 10 min, else it is part of the hour before. So a run of under an hour is one hour, and every count below scales with a block's counted time. A counted day is 24 counted hours; a last day of under 2 hours is part of the day before.
  - an output row: its `Progress.Units` rose in at least 95 % of the counted hours and in the last one (a dead player that still reports every 10 s has none);
  - an input row: every stream of the row `running`, by `stream-down`'s reading, at the end of at least 95 % of the counted hours and of the last one; a stream with a planned or a recovery window open at that instant counts as running;
  - a feature row: at least one record that its rule reads in every counted day (a child sample of the ladder, a thumbnail age, a watermark check, a DVR check, a refused token-less play on a day in which `out-abr-sw`, which plays with minted tokens, has evidence, a matched delivery, the file target's `openstreamer_webhook_delivered_total` rising, a `feed` event with events, a session check, a `401`);
  - a schedule row: at least one operation with the expected outcome (`Event.Got` equal to `Expect`; for `conform-wrap` a passing window, and each `WrapRows` row's own window is the wrap evidence's, `wrap-window:<row>`). Two rows have their evidence as conditions of their own, so that the verdict can tell what only the epilogue adds: `planned-restart` is the condition `planned-restart` (a closed `restart-recovery` window), and `console-tab` the conditions `tab-day` (`ConsoleTab` records with `OK` spanning at least 24 h) and `tab-after-restart` (one with `OK` after the planned restart's window closed). Neither row is ever named as `evidence:<row>`;
  - a measure row: its fields actually read in at least 95 % of the counted hours and in the last one. An hour counts as read when the reads in it are at least 90 % of the row's own cadences that fit its counted time, rounded down: for a 10 s row, 324 of the 360 heartbeats of a whole hour (`soak.SparseBeats`); for `gpu` and `clock`, whose reads come once a minute and are -1 at every other heartbeat, 54 of 60; for `snapshot`, 10 of 12. Counted against every heartbeat, a once-a-minute read would be 1 in 6 and those two rows could never have evidence. The fields: `heartbeat`, `Healthz` true and `JournalErr` empty (the heartbeat's journal read feeds `log-volume`); `process`, `ProcErr` empty and `Server.PID` > 0; `children`, one child sample for each active ABR stream (`abr-sw`, `abr-nv`, `abr-churn`) that is `running`; `series`, `MetricsErr` empty and `Series` > 0; `disk`, `DiskFree` > 0; `host`, `MemAvail` > 0; `gpu`, `NVENC` ≥ 0 (only with `Plan.NVENC`); `clock`, `Host.NTP` ≥ 0; `tool`, `Tool.RSS` > 0; `snapshot`, a `Snapshot` with series. `secret-scan`, whose cadence is the hour itself, is counted by the day, since a scan that a hold moved by minutes falls into the next hour: in every counted day, at least as many scans of every place that are not `Blind` as the day has counted hours, less two, and one in the last two counted hours. A heartbeat written while every read fails is therefore no evidence.
- **Planned windows.** A stall, a stream down, a conform window, a window error, a packager error or a child exit inside a planned window of its stream is expected. After the window, `recovery` applies. A `Window` is inside a planned window when its span, `[At, At+Dur)`, overlaps one of its stream, however little: a 120 s window under which a held failover started is expected. A pause counts in the same way: a `Window` whose span overlaps a pause or its recovery window is expected (`conform`, `conform-persist` and `window-error` file nothing for it), because the tool slept or was down inside it and what it captured is its own gap; a churn or `conform-long` window in flight across a suspend is that case, and one that starts after the recovery window closed is judged. The `dvr` check's `Window` has the span of the read itself, like any other: it is expected only when a planned window of `s-fo`, a pause or a recovery window is open while it reads. The span it reads back never excuses it, which is the point of the read: on even hours it plays back across the failover's hole, its reader told to expect a time reset, and it is judged.
- **The planned restart.** A `planned-restart` mark opens a window on every stream and on the server. It closes when, after the server's next start (at most 10 min after the mark), every stream is `running` and every player progresses, or 300 s after that start; that time is `restart-recovery`. Inside it, the bounds of `soak.RecoveryExcused` file nothing. With no new start within 10 min, the window closes then, and `restart-recovery` is S1. The soak starts no operation of its own while this window, or a pause's, is open (Task 12's gate). One that was in flight when it opened may fail: `edit-outcome` is in the list for that, `scan-blind` for a scan in flight, and `sample-blind` because the server's PID and children are unread while it restarts. `webhook-missing` and `webhook-dropped` follow the pause's rule here too: an event whose own time is at or after the mark and before the later of the window's close and 120 s after the server's new start is excused. What the old process published as it stopped can reach the feed's reader and never the receiver, and its 120 s deadline falls after a window that closed within a minute or two of the restart.
- **Silence and window errors.** `row-silent` counts a row's cadences in heartbeat time: the heartbeats since its last record times `SampleEvery`, so a pause never makes a row silent. An `op` event with `Got` `skipped` (a churn or `conform-long` window that its slot could not take or that had no row to play) and a `hold` event (an operation waiting near a wrap or in a recovery window) are records of their row, so neither makes it silent; neither is evidence, which asks for an expected outcome. Output rows have a 10 s cadence. The `heartbeat` row is not judged by `row-silent`, which is counted in heartbeats and so could never fire for it: its silence is a pause, and its thinness `heartbeat-sparse`. `window-error` counts a row's consecutive churn and conform `Window`s with `Err` set, outside planned windows; a window without `Err` resets it.
- **Per-operation leaks.** For each schedule row with `op` events, the judge keeps the deltas of `go_goroutines` and `process_open_fds` over its units (a float per unit, at most about 1000 per row).
  - *The unit.* On an idempotent row the unit is one operation, judged from 100 valid units on. On a toggle row (`Row.Toggle`) the unit returns to its starting state, read from the `op` events' states (Task 10, "Operations"): it starts at an operation whose start state is A and ends with the first operation, that one or a later one, whose end state is A again; the next unit starts at the next operation. It is judged from 50 valid units on. Operations are never paired by their parity, so a failed edit or a run that resumes in the other state does not shift the units. An `op` event with `Got` `skipped` is no operation.
  - *Its two samples* are quiet beats (`soak.QuietBeat`, D23): the last one before the unit's first start, and the first one at least 60 s after its last end. No other heartbeat is read, so a churn player's session, which is gone by second :16, is in neither.
  - *A unit is valid* only when `soak.EndsAgree` holds for its two beats (both read the status and the sessions, the same set of stream names, runtime streams included, and equal `Sessions`), and no planned window of any stream, and no recovery window, is open at either beat. Any other unit is dropped: it files nothing and does not count toward the 100 or the 50. So a unit with a runtime stream, a kick's victim, a conform window or a failover at one end only never reaches the median, whatever moved its operation there.
  - The median delta of either series over the valid units is graded with `op-leak`. The report lists, per row, the operations, the valid units, the dropped ones by reason (`streams`, `sessions`, `window`, `unread`, in that order when several apply), and the smallest leak `goroutine-growth` and `fd-growth` could show (S2 over the count). A row with under 80 % of its units valid over a counted day is named in the day's report as a tool defect to look at (the Timetable is built for all of them), which is no finding. Beside `edit-outputs`, `template-rebuild` and `edit-live` the report also says that each of their units holds one toggle of another row (`edit-live` for the first two, `template-rebuild` for the third), and that the median assumes that row's two states equal in goroutines and FDs: were they not, an odd count of units would leave it off by their difference (D23).
- **Sessions and metrics.** Judged per heartbeat that read both `Sessions` and `/metrics`, outside planned windows and recovery windows (the planned restart's and every pause's), and filed only when the condition holds past the bound's S2 without a break. The time runs per player row for (a), per stream and output for (b) and per stream for (c): two keys that fail for 6 min each, one after the other, are no finding.
  - (a) `session-mismatch`: a long-lived player row other than `out-push` (whose player reads MediaMTX, so this server has no session for it) whose last `Progress` is `Connected` has no play session of its stream and `SessionOutput()` in `Sessions`. Players ⊆ sessions, never equality: the route also lists the soak's own publishers (`direction=play` leaves those out), `s-httpts`'s pull of `s-udp`, `Players.Hold`'s victim, and the inferred HLS, DASH and HTTP-TS sessions that churn windows, bursts, probes and storms leave until their idle timeout.
  - (b) `metric-mismatch`: for each stream and output, `Sessions["stream/output"]` (0 when absent) differs from `openstreamer_stream_sessions{stream,output}` of the same heartbeat. Both count play sessions of one registry, per stream and output; `openstreamer_output_sessions`, which is per output and counts every stream, is not compared.
  - (c) `metric-mismatch`: a stream whose `openstreamer_stream_up` is 1 and whose state is not `running`, or the reverse, or whose `openstreamer_stream_active_input` differs from its `active_input`.
- **Blind samples.** `sample-blind` is the time of consecutive heartbeats with one of its conditions (the Bounds table), outside planned and recovery windows; the child condition is not judged while `api-down` holds. The uptime of `Clock` counts only readable samples (Task 4b).
- **CPU.** `cpu` is the hourly mean of the server's and its children's CPU (the rise of `Server.CPU` plus each child's `CPU`, per hour of heartbeat time), in cores. `child-thread-growth` is graded like `child-rss-growth`, from each child's `Threads`.
- **The console tab.** A `ConsoleTab` with `OK` false outside a planned window counts toward `console-down`; one with `OK` true resets it. A record with `Err` `stopped` is the tab's last line (Task 14): it counts toward nothing, its `Heap` is not read, and `row-silent` stops judging `console-tab` at it. `row-silent` judges `console-tab` from its first `ConsoleTab` record, on its 10 min cadence, so a tab that a reboot stopped is found within 20 min of heartbeat time; its evidence is the Evidence rule's two conditions (`tab-day`, 24 h of `OK` samples, and `tab-after-restart`, one after the planned restart).
- **DVR.** `dvr-size` is judged hourly: `openstreamer_dvr_bytes{stream="s-fo"}` over the expected bytes, (`retention_hours` × 3600 + 3600, the chunk span of R-DV7) × the measured byte rate, the rise of `play-s-fo`'s `Bytes` over the last hour of heartbeat time divided by 3600. `dvr-disk` uses the same expected bytes.
- **Logs.** `log-volume` sums `LogBytes` per day; any rise of `LogSuppressed` is an S2 of `log-volume` of its own.
- **Failover.** `switch` and `failback` are read from the `active-input` events around each `failover` and `flap` window.
- **Checks and probes.** The hourly checks' `check` events and the probes' `probe` events (Task 12) are judged here and nowhere else: only the judge has the marks, the windows and the pauses of the whole run, across every restart of the tool.
  - `auth` answered 2xx is `auth-open`, and `play-token` answered 2xx is `token-bypass`. Neither is ever excused.
  - `thumbnail`'s `Value` is graded with `thumbnail-age`, unless a planned window of `abr-sw` is open at the check.
  - A `dvr` gap event (`Got` `gap`, `Value` its start, `Window` its length) is `dvr-gap`, graded by its length, unless its span overlaps a planned window of `s-fo`, a planned restart's window, or a pause or its recovery window. The finding starts at the gap's start, so a gap from before `clock-start` (an upgrade's, the install's) is a calibration finding. There is one finding per gap start: every hourly check lists the same gap again for as long as the route does (the retention hour, a chunk span and a grace), and it files once; an excused gap stays excused, also after a `resume`, since the windows come from the ledger and not from the process that opened them.
  - `docs`' `Value`, the slowest read in ms, is graded with `docs-read`, except at the first `docs` check of each server process: the first of the run, and the first after each change of the last readable `(Boot, Server.Start)`. The site is built on the first request a process gets, so that read is a build, after the planned restart as after any other.
  - A probe's `Value`, the lines its ffmpeg printed, is graded with `decode-errors` on the row of its `Target`, unless the probe's span, `[At, At+Window)`, overlaps a planned window of its stream, a pause or a recovery window.
  - Any other check whose `Got` differs from its `Expect` is `edit-outcome`: `auth` or `play-token` answered neither as expected nor 2xx, a status other than 200 at `thumbnail`, `dvr`, `docs` or `console-read`, `watermark` answered `error`.
- **The rest of the table.** Every ID of `Bounds()` has a rule that files it (`TestEveryBoundFiles`). Those that no other rule of this list names are read so:
  - `stream-down`: the time a stream of `Plan.Streams` is not `running` over consecutive heartbeats that read the status, outside planned windows. `stall`: the time a long-lived player's `Units` do not rise from one `Progress` to the next, outside planned windows. `conform`: the sum of a `Window`'s `Rules` counts; `conform-persist`: one rule's name in consecutive windows of one row.
  - Counters, by `Increase` from one heartbeat to the next: `events-dropped`, `dvr-dropped`, `feed-overflow`, `webhook-dropped` and `encoder-fallback` (`openstreamer_transcoder_encoder_fallbacks_total` and `openstreamer_transcoder_encoder_refusals_total`) file at each rise; `packager-errors`, `drift-breaks` (per stream) and `transcoder-exit` (`openstreamer_transcoder_exits_total`, per stream) by their rise over the last 24 h of heartbeat time, outside the stream's planned windows.
  - Absolutes, per heartbeat: `rss` (`Server.RSS`), `fds` (`process_open_fds`), `disk-free` (`DiskFree`, downward), `tool-rss` (`Tool.RSS`), and `nvenc-sessions` (`Sample.NVENC` minus the 2 the soak holds, with `Plan.NVENC` and only when the value was sampled).
  - `hub-subscriber-growth` and `series-growth` use the growth algorithm, on the sum of `openstreamer_hub_subscribers` and on `Series` (its days as a percentage of `Base`).
  - `edit-outcome`: an `edit` event whose `Got` differs from its `Expect` (the scheduler's edits, and `session-kick`'s checks), besides the checks above. `runtime-reap`: the `Value` of each `runtime-churn` end event. `webhook-missing`: each `webhook` event with `Got` `missing`, by the event's own time; `webhook-signature`: each with `Got` `bad-signature`. `secret`: a `Scan` with any count in `Kinds`, and a `guard` record.
  - `console-heap`: the median `Heap` of the tab's last hour of `OK` records over that of its first hour. `tool-restarts`: the `run-start` and `resume` marks of the last 24 h. `paused-hours`, `pauses` and `starved-hours`: the `Clock`.
  - `children-extra`: on each heartbeat that read the status, the children sampled minus the streams whose `Transcoder` is set (runtime streams included). An excess above 0 over consecutive such heartbeats for more than 2 min, outside planned and recovery windows, is one finding, graded by its largest value; a rebuild's two children of a moment are far under the 2 min. `heartbeat-sparse`: the heartbeats of each whole counted hour, graded downward (a partial last hour is not judged).
  - `dvr-disk`, `webhook-file-size` and the uninstall's `secret` are filed by `FinalVerdict`, from `Uninstall`.
- **Pauses.** The clock's spans. The end of each, a `resume` included, opens a recovery window on every stream and on the server, in which the bounds of `soak.PauseExcused(sameBoot)` file nothing, `sameBoot` being whether the first heartbeat after the pause has the `Boot` of the last one before it; it closes when every stream is `running` and every player progresses, or at 900 s, and that time is `reboot-recovery`. `webhook-missing` and `webhook-dropped` are excused inside a pause and until the later of the window's close and 120 s after the pause (the receiver's backoff cap is 60 s); for `webhook-missing` the time tested is the event's own, the `Value` of its `missing` record, not the record's.
- **Restarts.** A new server `Start` on the same `Boot`, or a rise of `NRestarts`, outside the window of a `planned-restart` mark is `server-restart`, also across a pause: the judge compares `(Boot, Server.Start, NRestarts)` of the last readable heartbeat before the pause with the first readable one after it, so a crash while `ossoak` was down, or around a suspend, is filed at the pause's end. After a reboot (a new `Boot`) the comparison says nothing, since every process is new; there, `NRestarts` above 0 in the first readable heartbeat is `server-restart` S1: the unit has `Restart=always`, so a server that crashed on the new boot before `ossoak` resumed was started again and shows only in that count. The rule reads the count itself, never `sameBoot`. Across a same-boot pause, the `Increase` of `openstreamer_transcoder_exits_total` between the same two heartbeats counts toward `transcoder-exit`.
- **Output time.** A rise of a row's `Jumps` is `pts-jump`. A rise of `Wraps` on a `WrapRows` row is wrap evidence when the row had no jump in the 10 minutes around it. `Beyond24` on an `out-rtmp` progress with no jump in that session is the RTMP output evidence. A source's uninterrupted span is read from its `source-start` events (`Value`, the container's `StartedAt`, which survives an adoption) and starts at the latest of that time, the server process's start and the run's `clock-start`.
- **Host starvation.** A finding in a starved minute (the clock's definition, with D11's attribution to the server) gets `Review: true` and `Why` `starved`, and every finding of a review bound (`tool-rss`, `tool-restarts`, `paused-hours`, `pauses`, `starved-hours`, `heartbeat-sparse`) gets `Review: true` and `Why` `review-bound`. Such a finding does not stop the clock until a `grade` mark. When more than one reason applies, `Why` takes the first of `source-exit`, `starved`, `review-bound`: a cause the controller can check comes first.
- **Sources.** An exit of `src-srtl` inside a planned window of `s-srtc` is expected. Any other finding of a stream whose source had a `source-exit` within 30 s before it gets `Review: true` and `Why` `source-exit`, so the controller decides between `source-fault` and `confirmed`: a server defect can also end a source's connection.
- **Grades.** A `grade` mark applies to its finding ID whenever that finding appears, so a re-judge with a changed rule keeps the grades of the findings it still finds.

The report has: clock (counted hours, pauses, starved time with the host's CPU pressure beside it, uptime), the pass conditions still missing (`FinalVerdict(j, nil)`'s `Reasons` and `Pending`, and for each span condition the longest span so far, the span running now and the earliest time at which it can be met), rows (evidence, findings), growth tables per process and per child (each child with its PID, its name and its `FDSize` at its first and last sample), the transcoder counters per stream (exits, fallbacks, refusals), recovery times (max, p99), conform and decode counts (the probes per output row, so an output never probed shows; the `dvr` windows with their `Resets`, so the reads that played back across a hole show), wraps and jumps per row, and per `WrapRows` row the wraps seen and the `conform-wrap` windows passed, failed and skipped, generations, webhooks, sessions, scans, budgets (CPU, memory, disk, NVENC, `ossoak`'s own), per-operation counts, valid and dropped units and the smallest leak each row could show (D22, D23), the holds per row with their seconds, grades, findings, and the calibration findings apart. It holds row IDs, condition IDs and numbers only.

`FinalVerdict` passes on D10's conditions and the Pass conditions of the Soak design: the clock, the wrap evidence, the generation and PID spans, the RTMP and SRT timestamp evidence, no S1 or S2 after grading and none under review (calibration findings excluded), every active row with evidence by the Evidence rule above (a row without it is a reason, named), `BoundsHash()` equal to the `clock-start` mark's, the ≥ 96 h uptime belonging to a process whose growth was computed for every growth bound (`rss-growth`, `heap-growth`, `goroutine-growth`, `fd-growth`, `thread-growth`, `cpu-growth`), the console tab's `console-heap` and `console-down`, the `Journal` of the run's `run-start` and of every `resume`, and the uninstall's `dvr-disk`, `webhook-file-size` and `secret`.

Every missing condition is named by its ID of `Conditions()`. It is a reason, except the five of `EpilogueConditions()`, which are `Pending` for as long as the epilogue has not produced them (no `planned-restart` window closed yet, no tab sample after it, `u` nil) and are never reasons. What the epilogue does wrong is a finding, hence a reason: a restart that does not recover (`restart-recovery`), an uninstall line out of bounds (`dvr-disk`, `webhook-file-size`, `secret`). `Pass` needs both lists empty. `Verdict.Go` answers the two questions asked before the steps that cannot be undone (Task 18): before the planned restart, no reason and nothing pending outside the five; before the uninstall, no reason and nothing pending outside the uninstall's three. The same lists go into `status.txt` (Task 12) and into every report, so a condition that is missing shows on the day it starts to be.

- [ ] **Step 1: Write the failing tests** on synthetic records fed through `Feed`:

```go
func TestIncreaseAcrossReset(t *testing.T) { require.Equal(t, 8.0, soak.Increase([]float64{5, 9, 2, 4})) }
func TestGrowthLeak(t *testing.T) {
	g := soak.GrowthOf(hourly(t, 168, 2.0 /* MiB/h */), start)
	require.InDelta(t, 300, g.Days[6], 10) // rss-growth S1
	g = soak.GrowthOf(hourly(t, 168, 0.25), start)
	require.GreaterOrEqual(t, g.Rising, 6); require.GreaterOrEqual(t, g.Days[6], 32.0) // trend-days S2: a quarter of 128
}
func TestJudgeAPIDownS1(t *testing.T) {
	j := soak.NewJudge(plan)
	feedHeartbeats(j, t0, 30*time.Minute, func(i int, s *soak.Sample) { if i >= 60 && i < 67 { s.Healthz, s.APIErr = false, "timeout" } }) // 70 s
	f := findingOf(t, j, "api-down"); require.Equal(t, soak.S1, f.Severity); require.False(t, f.Review)
	require.True(t, j.Clock().Stopped); require.Empty(t, j.Clock().Pauses)
}
func TestJudgeMemoryFlat(t *testing.T) {
	j := soak.NewJudge(plan)
	h2 := feedSyntheticDay(t, j, 2*time.Hour)   // 300 series per sample; returns HeapInuse after runtime.GC
	h24 := feedSyntheticDay(t, j, 22*time.Hour)
	require.Less(t, h24-h2, uint64(16<<20))
}
```

  - `TestGrowthFlat`: a flat RSS with a GC sawtooth gives growth near 0.
  - `TestGrowthPerProcess`: a restart at hour 60 starts a new baseline; each process is judged on its own life, and one that lived less than 36 h is not judged.
  - `TestChildGrowthPerPID`: a child leaking 30 MiB/h that is replaced every 6 h by a new PID is never judged (each life is under 36 h); the same leak in one PID living 96 h gives S1 `child-rss-growth`. A child whose samples are named `abr-sw`, but for two minutes `thumbnailer` (the API was down), is one growth series, reported as `abr-sw`.
  - `TestJudgeChildrenExtra`: five children sampled with four streams whose `Transcoder` is set, for 13 heartbeats in a row (130 s), give S2 `children-extra`; seven children give S1; five for 11 heartbeats (110 s) give nothing; five while a planned window of any stream or a recovery window is open give nothing; heartbeats with `APIErr` neither count nor break the run of the others; four children with four such streams, one of them a thumbnailer with `pid` 0, give nothing.
  - `TestJudgeHeartbeatSparse`: a whole counted hour of heartbeats 20 s apart (180) gives one `heartbeat-sparse` finding with `Review` and `Why` `review-bound`, which does not stop the clock; an hour with 330 heartbeats gives none; a partial last hour of 100 heartbeats gives none; a pause is no thin hour, since its time is not counted.
  - `TestJudgeStallOutsideWindow` and `TestJudgeStallInsideWindow`.
  - `TestJudgeSwitchAndFailback`: `active-input` events 25 s after the pause give S2 `switch`.
  - `TestJudgeSuspendIsPauseNotStall`: a suspend span yields no `stall` and one `reboot-recovery` check.
  - `TestJudgeUnplannedRestartS1`.
  - `TestJudgeHostStarvedNeedsGrade`: `Review` is set; the clock is not stopped by it, and after a `grade` mark with `confirmed` it is stopped.
  - `TestJudgeReviewBounds`: 11 pauses give one `pauses` finding with `Review`; `FinalVerdict` fails while it is ungraded and passes after a grade of `none` with `tool-fault`.
  - `TestJudgeWebhookExcusedInPause`: a missing event during a pause, and up to 120 s after it, is no finding; at 121 s it is.
  - `TestJudgePTSJumpAndWrapEvidence`: a `Jumps` rise gives S2 `pts-jump`; a `Wraps` rise with no jump counts as the row's wrap evidence.
  - `TestJudgeSecretS1`, and `TestJudgeGuardRecordIsSecret`: a `guard` record gives S1 `secret` and no pause.
  - `TestJudgeRowSilentHeartbeatTime`: an output row with no progress for 3 heartbeats gives `row-silent`; the same 30 s inside a pause gives nothing. `churn-players` with five `op` events of `Got` `skipped` in a row, one a minute, and no window gives no `row-silent`, and with nothing at all for 2 min gives it; a `config-put` whose only record in 25 min is a `hold` event gives none. The `heartbeat` row never gives `row-silent`, whatever its gaps.
  - `TestJudgeWindowError`: two errored windows of one row in a row give S2 `window-error`, six give S1; an errored window inside a planned window counts nothing; a clean window resets the count.
  - `TestJudgePlannedRestartWindow`: a `planned-restart` mark, 40 s of heartbeats with `APIErr`, a new server `Start`, then streams `running` and progress after 70 s give exactly one finding-free `restart-recovery` of 70 s, and no `api-down`, `server-restart`, `stall`, `stream-down`, `transcoder-exit`, `session-mismatch`, `metric-mismatch` or webhook finding; an `edit` event with `Got` other than `Expect`, a `Scan` with `Blind` and heartbeats with `ProcErr` inside the window file nothing either, and each files its finding when it comes after the window. An event of the feed published 2 s before the server stopped and never delivered, whose `missing` record comes 120 s later, after the window closed at 70 s, files no `webhook-missing`; one published 130 s after the new start and never delivered files it. With no new start within 10 min, `restart-recovery` is S1.
  - `TestJudgeRecovering`: `Recovering()` is false on a quiet run; true from a `planned-restart` mark to the close of its window; true from the first heartbeat after a pause (a gap, a suspend, a reboot, a `resume`) to the close of its recovery window, and false again 900 s later at the latest.
  - `TestJudgeIgnoresPreClockStart`: a `stream-down` of 5 min starting 10 min after `run-start` and 50 min before `clock-start` is a finding with `Calibration`, does not stop the clock, appears in the report's calibration list, and `FinalVerdict` does not fail on it; the same finding after `clock-start` fails it.
  - `TestRejudgeSpansResumes`: a ledger with `run-start`, 30 h, `resume`, 30 h, `resume`, 20 h gives one run: `Clock().Counted` near 80 h minus the two resume pauses, the findings of the first segment kept, `tool-restarts` counting 2, and `BoundsHash` checked against the one `clock-start`. A second `run-start` (a `-new-run`) starts a new run from it.
  - `TestJudgeOpLeak`: 120 `config-put` operations each followed by one more goroutine give S2 `op-leak`; 120 with deltas of −2 to +2 around 0 give none; 99 operations are not judged. On the toggle row `edit-outputs`, 101 operations whose deltas alternate +3 and −3 give no `op-leak`, and 120 operations whose units each leave one more FD give S2. The same 120 with one refused edit at operation 31 (its `Got` equal to its `Expect`), and a run that starts in state `off`, give the same S2 and the same units after operation 31 (the parity shift that pairing by index would make never happens). Every case above feeds quiet beats that agree, and heartbeats at the other seconds with other values, which change nothing. Then the dropped units: 120 `session-kick` operations that each show two more goroutines, with a runtime stream among the `Streams` of the after-beat only, are all dropped with the reason `streams`: no finding, and the report counts 120 dropped; the same with one more play session at the after-beat only (`sessions`), with a planned window of another stream open at the before-beat (`window`), and with `APIErr` at one beat (`unread`). 150 `config-put` operations of which 40 are dropped that way, the 110 valid ones each leaving one more goroutine, give S2; 150 of which 60 are dropped leave 90 valid, which are not judged. On `edit-outputs`, 60 units of which 12 have a runtime stream at one end and the other 48 leak one FD each are not judged; with 2 more valid units they give S2.
  - `TestJudgeCPU`: an hour with the server and its children at 3.2 cores gives S2 `cpu`, and its minutes are not starved though the host is at 97 %.
  - `TestJudgeConsoleDown`, `TestJudgeLogSuppressed`.
  - `TestJudgeDVRSize`: at a byte rate of 100 kB/s and 1 h retention, `openstreamer_dvr_bytes` of 720 MB files nothing (ratio 1.0) and 900 MB files S2 (1.25). A sawtooth over two rotations, between 450 MB and 810 MB (two chunks, and a retired chunk kept for its grace of 15 min), files nothing.
  - `TestJudgeChecks`: an `auth` check with `Got` 200 gives S1 `auth-open`, with 401 nothing, with 500 S2 `edit-outcome`; a `play-token` check with 200 gives S1 `token-bypass`, with 403 nothing; both S1s are filed inside a recovery window too. A `thumbnail` check with `Value` 70 gives S2 `thumbnail-age`, 700 gives S1, 30 nothing, and 700 with a planned window of `abr-sw` open nothing. A probe with `Value` 2 gives S2 `decode-errors` on its `Target`'s row, and nothing when its span (`At` to `At` plus `Window`) overlaps a planned window of its stream. A `watermark` check with `Got` `error` and a `docs` check with `Got` 404 give S2 `edit-outcome`.
  - `TestJudgeDVRGap`: a 12 s gap whose span lies in a `failover` window of `s-fo`, listed by three hourly checks, the last after a `resume` (a judge loaded from a checkpoint) and after the window is two hours closed: no finding. The planned restart's hole, listed by the check after its window closed: none. A reboot pause's hole: none. A 5 s gap outside every window, listed by three checks: one S2 `dvr-gap` with `Count` 1, starting at the gap's start; a 70 s one: S1. A gap that started before `clock-start`, first listed after it: a calibration finding.
  - `TestJudgeDocsFirstRead`: the run's first `docs` check with `Value` 4000 files nothing, and the second with 1500 gives S2 `docs-read`; after heartbeats with a new `Server.Start` (a planned restart, and again an unplanned one), the next check with 4000 files nothing and the one after it with 1500 gives S2.
  - `TestJudgeWindowSpan`: a `Window` of `play-s-fo` with one violation, whose `At` is 5 s before a planned window of `s-fo` opens and whose `Dur` is 120 s, files nothing; the same window ending 1 s before the planned window opens gives S2 `conform`. A window with one violation whose span holds a suspend (a churn window in flight: `Dur` 135 s for a 15 s capture) files nothing, nor does one that ends inside the pause's recovery window; the same window starting 1 s after that recovery window closed gives S2 `conform`. A `dvr` check's `Window` with one violation, read 8 min after a failover's window of `s-fo` closed (the span it read back held that failover's hole), gives S2 `conform`: the read is judged; the same `Window` read while a planned window of `s-fo` is open files nothing.
  - `TestEveryBoundFiles`: table-driven, one case per ID of `soak.Bounds()`: the smallest ledger (and, for `dvr-disk`, `webhook-file-size` and the uninstall's `secret`, the `Uninstall`) that makes the judge or `FinalVerdict` file that bound at its lowest level (S2, or S1 where the table gives no S2 or the same value for both), and the same ledger one step under the bound, which files nothing. The test fails when a bound has no case, so a bound added to the table without a rule cannot pass by never being judged. It is where `runtime-reap`, `nvenc-sessions`, `drift-breaks`, `feed-overflow`, `webhook-signature` and the other counters and absolutes have their test.
  - `TestGradeSurvivesRejudge`: a `grade` mark for `stall.out-rtsp.20261215T03` applies after a re-judge in which that stall's value changed.
  - `TestJudgeCheckpointEqualsRejudge`: a judge checkpointed at hour 30, loaded, and fed the rest, gives the same `Findings()` and `Clock()` as `Rejudge` over the same ledger. The ledger has foreign marks interleaved (a `clock-start`, a `grade` and a `stop-clock` appended with `AppendMark` between the tool's own records, one of them just before the checkpoint), and both judges see each of them.
  - `TestJudgeRunStartResets`: a judge fed a ledger with two `run-start` marks, the second missing from `marks.jsonl`, gives the same result as one fed from the second.
  - `TestJudgeEpisodeSpanningClockStartCounts`: a stream down from 20 min before `clock-start` to 2 h after it gives one calibration finding that ends at `clock-start` and one S1 `stream-down` that starts at `clock-start` and stops the clock; a dead player (`Progress` every 10 s, `Units` flat) from before `clock-start` gives a `stall` that counts in the same way. The two IDs differ though both start in the same hour. A growth finding of the first server process starts at the record that graded it, after `clock-start`, and is not a calibration finding.
  - `TestJudgeRebootWindow`: a reboot pause, then after the `resume` 200 s in which `s-rtsp` and `s-fo` are `no_input` and then `backoff`, every player stalls, rows are silent, a churn window errs, sessions and metrics disagree, an edit in flight fails, a scan is `Blind`, the children are unread and `s-fo` switches: no finding but `reboot-recovery` of 200 s, graded none. The same with 400 s gives S2 `reboot-recovery` and nothing else. A `conform-long` window with two violations that was in flight when the host went down, and a probe with three lines whose span lies in the recovery window, file nothing either; a churn window with one violation that starts 5 s after the recovery window closed gives S2 `conform`. With no recovery at 900 s, `reboot-recovery` is S1 and the window closes, after which `stream-down` and `stall` apply again. A `resume` after a 25 s tool crash opens the same window.
  - `TestJudgePauseHidesNoCrash`: a `resume` pause on the same boot after which the server's `Start` is new gives S1 `server-restart` at the pause's end; the same with `NRestarts` up by one, `Start` unchanged, gives it too; a rise of `openstreamer_transcoder_exits_total` across the same-boot pause gives a `transcoder-exit` finding; a reboot pause (new `Boot`, new `Start`, counters at 0) gives none of these; a reboot pause whose first readable heartbeat has `NRestarts` 1 gives S1 `server-restart` (a crash on the new boot, before `ossoak` resumed), and so does one whose first heartbeat has `ProcErr` and whose second, readable, has `NRestarts` 2.
  - `TestJudgeSessionsIgnoreForeignSessions`: `Sessions` holding the players' sessions plus `s-httpts`'s pull of `s-udp`, a `Players.Hold` victim and leftover inferred HLS sessions of churn windows, with `openstreamer_stream_sessions` equal to the route per stream and output, for 1 h: no `session-mismatch` and no `metric-mismatch`. `out-push` connected with no session: none.
  - `TestJudgeSessionsMissingPlayer`: a connected `out-rtsp` player with no `s-rtmp/rtsp` play session for 11 min gives S2 `session-mismatch`, for 9 min nothing, and inside a planned or a recovery window nothing; the route at 3 and the metric at 2 for `s-rtmp/hls` for 6 min give S2 `metric-mismatch`; `stream_up` 0 with state `running` for 6 min gives it too.
  - `TestJudgeSampleBlind`: `ProcErr` set for 11 min gives S2 `sample-blind`, for 9 min nothing; `JournalErr` set for 11 min gives it; `abr-sw` `running` with no child sample for 11 min gives it, but not while `api-down` holds; inside a recovery window nothing.
  - `TestVerdictProcBlindFails`: a 170 h run whose every sample has `ProcErr` set and `Server.Start` 0, everything else clean: the verdict fails, naming the uptime and the `process` row's evidence, and `sample-blind` is S2. A run whose only ≥ 96 h process has no growth computed for `rss-growth` fails naming the uptime.
  - `TestJudgeConsoleTabSilent`: `ConsoleTab` records every 10 min from hour 144, then none for 25 min of heartbeat time: S2 `row-silent` on `console-tab`; no record before its first one is ever silent; `OK` samples spanning 23 h leave the condition `tab-day` missing and 24 h meet it; one `OK` sample after the planned restart's window closed meets `tab-after-restart`. After a record with `Err` `stopped`, an hour of heartbeats with no `ConsoleTab` record gives no `row-silent`, and that record adds nothing to `console-down` or to `console-heap`.
  - `TestReportNoSecret`: a report built from records whose findings came from a guarded scan holds no secret, checked with the guard.
  - `TestVerdictNeedsUptimeWrapAndEpilogue`: each missing condition, one at a time, fails the verdict with its own condition ID, as a reason or, for the epilogue's five, as pending; the RTMP `Beyond24` evidence (`rtmp-output`), a `resume` without `Journal` (`journal`), and a `WrapRows` row with its wrap seen and no passed `conform-wrap` window (`wrap-window:out-srt`) are among them. Every ID named is one of `Conditions()`.
  - `TestVerdictBeforeEpilogue`: a clean 170 h ledger with 24 h of tab samples, no `planned-restart` mark and `u` nil gives no reason and exactly the five of `EpilogueConditions()` pending: `Pass` is false, `Go(StageBeforeRestart)` true, `Go(StageBeforeUninstall)` false. The same ledger in which `abr-nv`'s child exited at hour 80 (a `transcoder-exit` graded none with `gpu-busy`), so that its longest child span is 90 h at hour 170, has the reason `child-span:abr-nv`, and `Go(StageBeforeRestart)` is false; so it is with a tab only 20 h old (`tab-day`), and with one `WrapRows` row without a passed window. After the mark, a closed `restart-recovery` window and one tab sample with `OK`, the three of `UninstallConditions()` are pending and `Go(StageBeforeUninstall)` is true; with a restart that did not recover it is false, by a `finding:` reason. With a clean `Uninstall`, `Pass`. No ID outside the five is ever in `Pending`, and none of the five is ever in `Reasons`. Every ID of `Conditions()` passes the guard's `Find`.
  - `TestReportMissingConditions`: at hour 50 of a clean run the report lists `clock`, `uptime`, the spans not yet met and the five pending conditions, and for `child-span:abr-sw` the longest span, the running span and an earliest time of the child's start plus 96 h; after an exit of that child at hour 80 the earliest time moves to hour 176. At hour 30, after the first wrap, it lists per `WrapRows` row one wrap seen and one window passed, and for a row whose window was skipped, the skip.
  - `TestVerdictDVRDisk`: an uninstall `dvr-bytes` of 1.5 × the last `openstreamer_dvr_bytes` gives S2 `dvr-disk`.
  - `TestVerdictEvidencePerKind`: one condition at a time fails the verdict with the row named: a dead player (`Progress` every 10 s, `Units` flat for the last hour); an output row rising in 94 % of the counted hours (96 % and the last hour pass); an input row whose stream was not `running` at the end of the last hour; a feature row with no record on one counted day; a schedule row whose every operation had `Got` other than `Expect`; a measure row with no record. The minute rows: with `NVENC` ≥ 0 at one heartbeat in six, every minute, `gpu` has evidence, and with that read missing in 7 minutes of each hour (53 of 60) it has none; `clock` the same with `Host.NTP`, and a run whose every `Host.NTP` is -1 names `clock`. The scan: 22 scans that are not `Blind` in a counted day pass and 21 do not, wherever they fall in their hours. Short runs: a 50 min run with no `clock-start` is one counted hour and one day, with every count scaled to its 50 min (270 of its 300 heartbeats for a 10 s row); a run of 49 h has two days, the second of 25 hours.
- [ ] **Step 2: Run.** `go test -count=1 -run 'TestIncrease|TestGrowth|TestChildGrowth|TestJudge|TestRejudge|TestGrade|TestReport|TestVerdict|TestEveryBoundFiles' ./internal/soak/` → FAIL.
- [ ] **Step 3: Implement.** `Feed` dispatches on `Record.Kind` to small per-rule state machines, each in `judge.go` beside the rule it owns; every time is taken from the record, never from the wall clock, so a re-judge is deterministic. The ledger's findings are never read back: they are a cache for people.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/ && golangci-lint run ./internal/soak/ && go test -count=1 -cover ./internal/soak/` → PASS, ≥ 85 %.
- [ ] **Step 5: Commit.** `feat(soak): the incremental judge, the daily report and the verdict (M7)`

---

### Task 12: `cmd/ossoak` and its docs

**Files:**
- Create: `internal/soak/control/{orchestrate,watchdog,slots,gate,checks}.go`, `internal/soak/control/{orchestrate,watchdog,slots,gate,checks}_test.go`, `cmd/ossoak/{main,init,release,preflight,run,report,mark,stop}.go`, `cmd/ossoak/main_test.go`, `docs/contribute/run-a-soak.md`
- Modify: `docs/reference/cli.md` (a `## ossoak` section with a `### ossoak <sub>` entry per subcommand), `docs/reference/packages.md` (row `cmd/ossoak`; the `internal/cliflag` row names `ossoak` too), `docs/contribute/_index.md` (link), `docs/releases/unreleased.md` (one line)

**Interfaces:**
- Consumes: Tasks 4 to 11 (among them Task 4's `Timetable`, `Touched` and `QuietBeat`, Task 4b's `PauseBetween`, Task 8's `PlayerAgent` and `ChurnAgent`, Task 10's `NewClient`, `Matcher`, `Options.Recovering` and `Scheduler.InFlight`, Task 11's `Judge.Recovering`, `FinalVerdict`, `ParseStage` and `Verdict.Go`); `conform.ReadHLS`; `cliflag.NewFlagSet`, `cliflag.Parse`.
- Produces the wiring of a run, which `ossoak run`, Task 15 and Task 15b share:

```go
package control

type Deps struct {
	Runner   load.Runner // load.Docker("docker"), or load.Host(ffmpeg) in Task 15
	Docker   string      // "" skips Reconcile, MediaMTX and the probes; VODFile and the sources still run, on Runner
	Exec     func(ctx context.Context, name string, args ...string) ([]byte, error)
	HTTP     *http.Client // trusts $DATA/tls/ca.pem
	Unit     string       // "openstreamer"; the rehearsal's user unit; or "" with PID
	UserUnit bool
	PID      func(ctx context.Context) (int, error)
	Proc     string       // "/proc"
	DiskPath string       // Plan.Layout.StateDir: statfs needs no permission on the directory itself
	Speed    float64      // 1 in production (Task 10's definition)
	Rehearse bool
	Skip     []string     // rows never run: TestSoakShort only (storm, flap)
	SampleEvery time.Duration // 0 means soak.SampleEvery; tests shorten it (Speed never does)
	OnSetup  func()       // called once Setup has returned: TestSoakShort marks clock-start there
}
var ErrWatchdog = errors.New("soak: no heartbeat for 6 sample periods")
func Orchestrate(ctx context.Context, dir string, newRun bool, d Deps) error

// The recovery gate: what the Scheduler (Options.Recovering) and Orchestrate's own rows ask before they start anything.
type Gate struct{ /* … */ }
func NewGate() *Gate
func (g *Gate) Pause(mono int64)                   // a start that wrote resume (mono 0), or a heartbeat that soak.PauseBetween calls a pause:
                                                   // closed at once, until the judge has read a heartbeat of this process at or after mono
func (g *Gate) Judged(own bool, mono int64, recovering bool) // after each tail of the ledger: whether the live judge has read this process's start mark,
                                                   // the Mono of the last heartbeat it read, and its Recovering(). While own is false, mono is another process's and opens nothing
func (g *Gate) Closed() bool                       // a Pause not yet judged by a heartbeat of this process, or recovering
```

`Orchestrate`, in order:
1. Takes `start := time.Now()`, once: every record's `Mono` is `time.Since(start)`, so it is this process's own and starts again at each restart (Task 4). Refuses when a `clock-start` mark of the current run holds another `BoundsHash()`. Refuses unless the API's `/api/v1/version` equals the version of the current run (the last `run-start`, or `Plan.Version` for the first), or `newRun` and a different version. An API that does not answer is not a refusal: the unit restarts on failure six times an hour at most, and a tool that exited while the server was down would use those up within a minute and stay failed until the next check. The run goes on instead: steps 2 to 4 run and the heartbeat of step 6 starts, so `api-down` is judged and the watchdog is fed, while `Warm`, `Setup`, `LoadState`, the players and every other row wait for the first answer of `/api/v1/version`; a wrong version then ends the run with the refusal.
2. Checks that the journal is readable: whether any entry that the unit's processes wrote can be read (`journalctl [--user] -u <unit> _TRANSPORT=stdout -n 1 -o json -q`, one entry or none; it never relies on the start-up `api` line, which journald may have vacuumed, nor on `_COMM`, which journald leaves out of some entries), and writes the start mark; with `Unit` empty (Task 15) there is no journal, the check is skipped, and `Journal` is false, which only `FinalVerdict` reads. The start mark is `run-start` when the data directory holds no `run-start` yet or `newRun` is set, otherwise `resume` (D20). Both carry `Version`, `Tool` (`debug.ReadBuildInfo`'s `vcs.revision`, 12 hex), `Archive` (`Plan.ArchiveSHA256`), `Journal`, `PlanHash` (of `plan.json`'s bytes) and `SourceHeight`, so a hand edit of `plan.json` (Task 16 Step 6) is on record in the mark that follows it, and the report lists each change of `PlanHash` within the run.
3. Opens the ledger with the guard (`Secrets.List()`, `Plan.GuardPaths()`); loads `$DATA/state/judge.json` and its `Position`, or starts a fresh judge from the last `run-start` (a `newRun` always does). Then, every `SampleEvery`, it tails the ledger: `ScanLedger` from the judge's `Position` (the byte offset after the last whole line read), feeding every record, its own and those that `ossoak mark` and `ossoak grade` appended from another process, to the judge. It writes the judge's findings to the ledger as a cache (which the judge skips when it reads them back), writes `$DATA/status.txt` whenever its content changes, at most once per `SampleEvery` (counted hours, open S1, S2 and review finding IDs, whether the clock is stopped, whether the recovery gate is closed, how many operations are in flight, and the pass conditions still missing, as the condition IDs of `FinalVerdict(j, nil)`'s `Reasons` and `Pending`; D8, D10), and checkpoints the judge and its `Position` hourly and at shutdown. The ledger has no write callback: the tail is the only feed.
4. Sources. With `Docker` set: `load.Reconcile` with the kept specs (MediaMTX and `Sources`). With either runner: `VODFile` on `Runner` when `$DATA/vod/loop.mp4` is absent, then `Supervise` the `Sources` of the active streams, and MediaMTX with `Docker` set; the Docker runner adopts the running ones (D21).
5. `Warm`s both clients (each from `NewClient`, so neither keeps a connection); `Setup`, bracketed by `setup` events; one `Matcher`, its `Run` started, the receiver and `Events` (both with the guard and the matcher) and `TailConsole($DATA/console/console-tab.jsonl)`; a long-lived player per `Players` row (`PlayerAgent(row)`); the `Scheduler` (which first calls `LoadState`), with `Options.Recovering` set to the gate's `Closed`.
6. Its own cadence rows, at the `Every` and `Offset` of `soak.Timetable()` (D23), both divided by `Speed`:
   - the heartbeat, on the wall clock's multiples of `SampleEvery`: the next tick is `now.Truncate(SampleEvery).Add(SampleEvery)`, computed again after every sample, so a slow sample, a suspend or a step of the clock never moves the grid, and the heartbeat at second :20 is the quiet beat. The sampler has an HTTP client of its own, whose transport keeps 8 idle connections per host (Task 7). After each sample it calls `soak.PauseBetween` with the one before, and `Gate.Pause` on a pause. The snapshot runs every 5 min at :03:30;
   - the churn players in capture slot A (a new `ChurnAgent()` each; `ChurnOptions` from `ChurnPolicyFor` and `Scheduler.AudioLanguage`): every minute at second :25, for 10 to 15 s, one output row drawn at random from the rows that have no planned window open and whose `Row.Streams` share nothing with `soak.Touched(plan, start, start+window, Speed)`. Every operation starts 5 s into its minute's churn window, and one without a planned window (`edit-live`) would otherwise change what the reader was told to expect while it reads: the other audio language on `play-s-vod` is a `conform` S2 of the soak's own making. A window that slot A cannot take (a `conform-long` window holds it, or starts at the same second, where `conform-long` takes the slot first), or that has no row left to draw (a storm), is skipped and recorded as `Event{Kind: "op", Row: "churn-players", Got: "skipped"}`, never queued;
   - `conform-long` in slot A: at :15:25 and :17:25, :45:25 and :47:25, one 120 s window on the output row whose turn it is (24 rows, so every row about every 6 h). **The turn comes from the wall clock,** not from a counter of the process, so a restart of the tool goes on with it instead of starting at the first row again: the slot's own row is the `(n + d) mod N`-th of the plan's N player rows, in the Players table's order, n being the number of the slot since the Unix epoch (four an hour) and d the number of the UTC day. A day has 96 slots, a multiple of 24, so without d a row would meet the same minutes of the same hours every day. Its reader's `Duration` is 115 s: with the 5 s a reader may take to return (Task 8), it has left slot A when the next window starts. A row cannot be played when a planned window of one of its streams is open at the slot, or when `soak.Touched(plan, start, start+window, Speed)` names one of them: the failover at :15:30 and a storm at :46:30 start inside a window. Such a row is passed over and waits in a queue of the process. At each slot the queued rows come before the slot's own row; the first of them all that can be played is, and every other one waits (the slot's own row too, when a queued row took the slot; the queue never holds a row twice, so it is at most N long). The queue is lost at a restart, and the wall clock's turn brings its rows back within 6 h. With no row that can be played (a storm), the slot is skipped and recorded as `Event{Kind: "op", Row: "conform-long", Got: "skipped"}`; so is a window that finds slot A still held, which is never queued. A window that ended across a planned window all the same (a held operation, which the Timetable does not show) is expected by the judge's span rule (Task 11), and its row joins the queue;
   - `conform-wrap` in slot B: for each `WrapRows` row, one 120 s window (115 s of capture) per wrap, started when its long-lived player's `WrapIn` first drops under 90 s (read from its `Progress`, every 10 s). Slot B holds one capture per row, so the rows that are due together run together, up to six at once. They are due together by construction: `out-hls-ts`, `out-httpts` and `out-srt` play `s-rtmp`, whose stream time started at 0 with its generation (`internal/clock`) and which the TS muxer writes modulo 2^33 (`internal/ts`), so the three wrap in the same instant; `out-abr-sw` and `out-abr-nv` wrap within seconds of them, their generations having started with the same sources; only `play-s-fo` drifts away, by its failover holes. With one capture at a time, the first row to cross 90 s would take every one of the six wraps of a 168 h run and the others would never have a window. A row that is due and cannot run (the gate closed: step 7; its token not minted) is not queued, since the wrap does not wait: it records `Event{Kind: "op", Row: "conform-wrap", Target: the row, Got: "skipped"}`. One that runs records its `op` start and end with the same `Target`, and its `Window` (`Wrap` set, `Row` the player row);
   - `decode-probe`: every 15 min at :04:25, two of the M outputs without a token or passphrase (22 with every stream), both at once. Their turn comes from the wall clock too: the outputs `2k mod M` and `(2k + 1) mod M`, k being the number of the 15-minute slot since the Unix epoch, so a restart of the tool neither probes the first outputs again nor leaves the last ones for hours. Each writes `Event{Kind: "probe", Row: "decode-probe", Target: the output's player row, Streams: its stream, Expect: "ok", Got: "ok" or "exit", Value: the lines its ffmpeg printed}`, with `At` its start and `Window` its length;
   - the hourly checks (`checks.go`) at :54:40, one after another, each recorded as `Event{Kind: "check", Row, Expect, Got, Value}` with the status expected and the status got. A check records what it read and judges nothing: it has neither the marks that another process wrote, nor the pauses, nor the windows that an earlier `ossoak` process recorded, so every bound of these rows is the judge's (Task 11, "Checks and probes"). In order:
     - `thumbnail`: the `Last-Modified` of `GET /api/v1/streams/abr-sw/thumbnail.jpg` as the viewer; `Value` its age in seconds;
     - `watermark`: `GET /api/v1/status` as the viewer; `Expect` `ok`, and `Got` `error` when the `last_error` of `abr-sw`, or of `abr-nv` when it is active, starts with `watermark:` (`internal/stream`'s prefix for a watermark that did not apply), else `ok`. The text of `last_error` is never recorded;
     - `dvr`: `GET /api/v1/streams/s-fo/dvr` as the viewer: one event for the read (`Value` the number of gaps listed), and one more for each entry of its `gaps`, as the route gives it: `Expect` and `Got` `gap`, `Value` the gap's start in Unix seconds, `Window` its length. Then one `conform.ReadHLS` of `/dvr/s-fo/index.m3u8?from=<T>&dur=600` on the media listener with `ReadOptions{Once: true, Timeout: 15 s, TimeResets: true}`, `from` being a Unix time in whole seconds (`internal/dvr`'s `ParseRequest`). On an odd hour T is now − 15 min (:39:40 to :49:40, a span in which no operation makes a hole), and on an even hour now − 42 min (:12:40 to :22:40, across the hole of the failover of :15:30), so 12 reads a day play back across a hole, and are judged. The check of 04:54 makes both reads, the second across the daily flap. A range that ends after the newest recorded time is answered with a 302 to the same range cut short (R-DV11), which the reader's client follows; the read then covers less than 600 s. Each read is recorded as a `Window` of row `dvr` whose `At` is the read's start and whose `Dur` is the time it took, like any other window: the judge excuses it only by a window open while it reads (Task 11, "Planned windows");
     - `auth`: `GET /api/v1/status` with no credentials, 401 expected;
     - `play-token`: a `GET` of `abr-sw`'s HLS playlist without a token, 403 expected;
     - `docs` and `console-read`: the pages of the Rows table; `Value` the slowest read in ms;
     - then `Scan`.

     The checks' HTTP client has `DisableKeepAlives` set, like the control clients (Task 10): no check leaves a connection to the server behind (D23).

   Every one of these but the heartbeat and the snapshot asks the gate first (step 7). With `Rehearse`, every row of `RehearseTimeline(plan, Speed, Skip)` that is its own also runs once at its slot, the snapshot included and the hourly checks all at `docs`'s slot, before its normal cadence. Two rows do more in that pass, for the rehearsal's calibration (Task 15b): at `decode-probe`'s slot every output without a secret is probed once, pair after pair (11 pairs, about 6 min), and at `docs`'s slot the `docs` check runs twice in a row, the first read of a server process being a build that the judge does not grade, and the second a judged read. Rows in `Skip` never run. `Speed` also divides the length of the churn and `conform-long` windows, with a floor of 10 s, so that a short run sees a whole window (at `Speed` 1 nothing changes). With `Speed` above 1, slot A's three entries (`churn-players` and `conform-long`'s two) do not keep their scaled offsets, which would fall inside one another's floored windows (at `Speed` 240: 0.1 s, 3.9 s and 4.4 s, against windows of 10 s), so that every `conform-long` window would find the slot held and be skipped. Each then runs every max(`Every`/`Speed`, 6 × its floored window), a cadence never under 3 times that window, and starts at its index (0, 1, 2) × 2 × the floored window after that cadence's multiple: at `Speed` 240, a churn window at second 0 of each minute and `conform-long` windows at seconds 20 and 40, each with its own length free after it.
7. The recovery gate (`gate.go`). `Orchestrate` makes one `Gate`. It calls `Pause(0)` at its start when it wrote `resume`, and `Pause` with the heartbeat's `Mono` from the heartbeat loop on every pause; after each tail of the ledger it calls `Judged` with whether the live judge has read this process's start mark (the `run-start` or `resume` that step 2 wrote, known by its time), the `Mono` of the last heartbeat the judge read, and the judge's `Recovering()`. `Mono` is per process (step 1), and a judge loaded from a checkpoint up to an hour old first reads the old process's heartbeats again, whose `Mono` is far above this process's: a gate that compared them would open for a tick before the judge had seen this process's first heartbeat. So nothing opens the gate before the judge has read the start mark. The gate is then closed from a pause's first heartbeat, before the judge has seen it, through the judge's recovery window, and from at most one `SampleEvery` after a `planned-restart` mark until `restart-recovery` closes its window. A row of step 6 that finds the gate closed waits, asking once a second, then runs at its next second :25 and records a `hold` event with `Got` `recovery`, as the Scheduler's rows do (Task 10); a churn window is skipped and recorded instead, and so is a `conform-wrap` window, whose wrap does not wait. The heartbeat and the snapshot never wait.
8. The watchdog: a goroutine that checks every `SampleEvery` the time of the last heartbeat written; after 6 missed heartbeats it cancels the run and `Orchestrate` returns `ErrWatchdog`, on which `ossoak run` exits 3, so `Restart=on-failure` restarts a deadlocked tool.
9. On SIGTERM it stops the players, the publishers, the probes and the captures, leaves the detached containers running, and flushes the rollups and the checkpoint.
10. Its own log: every line `ossoak` writes to stderr (which the user unit sends to the user journal) goes through `Guard.Check` first; a refused line is replaced by the fixed line `guard: a log line was refused`, and a `guard` record (kind `log`) is written to the ledger, which the judge grades as `secret` S1. The sampler's `Options.ToolUnit` is the unit `ossoak run` runs in (`osv2-soak`, or `osv2-soak-rehearsal` with `-rehearse`), so the hourly scan also reads that journal (Task 7).

- Produces the command line:

| Subcommand | Flags | Does |
|---|---|---|
| `ossoak init` | `-data DIR -version V [-api HOST] [-nvenc] [-source-height N] [-layout-root DIR]` | `soak.Init` |
| `ossoak release` | `-data DIR -archive FILE -sums FILE` | checks the archive's line of `SHA256SUMS`, then unpacks it into `$DATA/release`, where the archive's single top directory (`open-streamer-<version>-<platform>`) becomes `$DATA/release/open-streamer-<version>-<platform>/`. It refuses, before writing anything: an existing top directory, an archive with more than one top directory, an absolute name, a `..` element, a link whose target is absolute or leaves the top directory, and any entry type other than a file, a directory or such a link. It runs the unpacked `openstreamer -version` as the user, and records `Version`, `Archive`, `ArchiveSHA256` and `ReleaseDir` in `plan.json` and `plan.env`. Prints the version and the SHA-256 |
| `ossoak preflight` | `-data DIR` | checks: every port of `Plan.Ports.List()` free (bound and released at once on `127.0.0.1`); the images present (`docker image inspect`); no `osv2-soak-*` container; no install (`/usr/local/bin/openstreamer`, `/etc/openstreamer`, `/var/lib/openstreamer`, `/srv/media` absent, and no user `openstreamer`); `Plan.ArchiveSHA256` set; NVENC `sessionCount` 0 when `Plan.NVENC`; `getconf CLK_TCK` is 100; on AC power; ≥ 40 GB free; `MemAvailable` ≥ 6 GiB; 8 CPUs; the host's own load, host CPU busy from `/proc/stat` over 60 s under 30 % (`FAIL` at 30 % or more); no other `openstreamer` or `ostranscoder` process (by `/proc/<pid>/comm`; `FAIL` with their count, never their command line: the preview's ladder alone took 2 cores, and a host at 25 % busy would pass the line before); and no user unit file named `openstreamer*` (`systemctl --user list-unit-files 'openstreamer*' --no-legend`; `FAIL` with the count, never a path: an enabled one starts another server at the next login or reboot, D24). One line per check, `ok` or `FAIL`; exit 1 on a FAIL |
| `ossoak run` | `-data DIR [-new-run] [-rehearse] [-unit NAME] [-user-unit]` | `control.Orchestrate` with the production `Deps` (unit `openstreamer` by default) |
| `ossoak report` | `-data DIR [-day N]` | `Rejudge`, then prints `DailyReport` and writes `$DATA/reports/day-N.md` (or `now.md` without `-day`); exit 0 when no S1 or S2 is open, else 1 |
| `ossoak verdict` | `-data DIR [-stage final\|before-restart\|before-uninstall]` | `Rejudge`, then prints `FinalVerdict`, reading `$DATA/uninstall.txt` when present: `PASS` or `FAIL`, then the reasons and the pending conditions, one condition ID a line. Exit 0 when `Verdict.Go` of the stage holds (`final`, the default: PASS), else 1. The two other stages are asked before the planned restart and before the uninstall (Task 18) |
| `ossoak mark` | `-data DIR -kind clock-start\|stop-clock\|planned-restart` | writes a `Mark` with `AppendMark`; `clock-start` records `BoundsHash()` |
| `ossoak grade` | `-data DIR -finding ID -severity none\|S3\|S2\|S1 -reason host-starved\|gpu-busy\|source-fault\|tool-fault\|by-design\|confirmed` | writes a `grade` mark |
| `ossoak stop` | none | `StopAll`: every `osv2-soak-*` container, the detached ones included. Prints the number left (0) |

Messages name a flag or a step, never a value or a path. Exit 2 is a usage error.

**What the docs test reads.** `docs/cli_test.go` reads `cmd/` by its syntax tree, so the shape of `main.go` is fixed: `ossoak` dispatches with `switch args[0]` on string-literal cases, one per subcommand, and each subcommand defines its flags with literal names on a flag set held in a variable (`fs := cliflag.NewFlagSet(…)`, then `fs.String("data", …)`), never through a helper that takes the flag's name as an argument, which the scan cannot see. A flag that several flag sets define has one row per definition in `cli.md`: `-data` has a row under each of the eight `### ossoak <sub>` sections that take it, all but `stop`.

- [ ] **Step 1: Write the failing tests** in `cmd/ossoak/main_test.go`, through `run(ctx, args, stdout, stderr) int` with fakes:
  - `TestUsage`: exit 2, and the message names the flag, never its value (a host-path value is not echoed).
  - `TestInitThenPreflight` (fake exec and a temp layout).
  - `TestReleaseChecksAndRecords`: a fake archive with the top directory `open-streamer-v2.0.0-linux-amd64/` whose `openstreamer` is a script printing `v2.0.0`, with a matching and then a wrong `SHA256SUMS` line: the first unpacks to `$DATA/release/open-streamer-v2.0.0-linux-amd64/openstreamer` (not doubled) and records the SHA-256 and `ReleaseDir` in `plan.json` and `plan.env`, the second exits 1 and changes nothing.
  - `TestReleaseRefusesUnsafeEntries`: archives with `/etc/x`, `a/../../x`, two top directories, a link to `/etc` and a link to `../../x` each exit 1, and nothing is written under `$DATA/release`.
  - `TestRunRefusesWrongVersion` and `TestRunRefusesChangedBounds`.
  - `TestGradeNeedsReason`, `TestReportExitCodes`, `TestMarkKinds`.
  - `TestVerdictStages`: on three ledgers built as in Task 11's `TestVerdictBeforeEpilogue`: before the epilogue, `verdict -stage before-restart` exits 0, `-stage before-uninstall` and the plain `verdict` exit 1, and the output lists the five pending condition IDs, one a line; with a child's span short, `-stage before-restart` exits 1 and prints `child-span:abr-nv` among the reasons; after the restart and the tab's sample, `-stage before-uninstall` exits 0; with a clean `uninstall.txt`, `verdict` prints `PASS` and exits 0. An unknown `-stage` value is a usage error, exit 2, that names the flag.
  - `TestPreflightHostBaseline`: with a fake `/proc` whose `stat` shows 40 % busy over the (shortened) window, the line is `FAIL` and the exit 1; at 10 % it is `ok`; a fake process whose `comm` is `ostranscoder` gives a `FAIL` line with the count 1 and no path, and exit 1; a fake `systemctl --user list-unit-files` that lists `openstreamer-preview.service` gives a `FAIL` line with the count 1 and no path, and exit 1; with neither, both lines are `ok`.
  - `TestLogLinesGuarded` in `orchestrate_test.go`: a log line holding a secret of the guard is not written to stderr; the fixed line is, and the ledger holds a `guard` record of kind `log`.
  - `TestStatusOnChange`: `status.txt` is rewritten within one sample period of a change (a finding opened, the clock stopped, the gate closed or opened, the number of operations in flight, a pass condition met or missing again) and not rewritten while nothing changes; it lists the missing conditions by their IDs, the five pending ones among them from the first heartbeat on; the checkpoint is written hourly and at shutdown.
  - `TestWatchdogExits` in `watchdog_test.go`: with a sampler that blocks forever and `SampleEvery` 50 ms, `Orchestrate` returns `ErrWatchdog` within 1 s, and `ossoak run`'s exit code for it is 3.
  - `TestConformWindowsAtMostTwo` in `slots_test.go`: with fake capture functions that record their overlap, `conform-long` over 24 rows, churn windows every tick and the `conform-wrap` of one row never overlap beyond two at once, and a churn window is skipped, not queued, while `conform-long` holds slot A: each skipped window writes an `op` event of `churn-players` with `Got` `skipped`. A `conform-long` slot whose own row has a planned window open on its stream passes that row over: with nothing in the queue the slot is skipped and recorded, the row passed over is played at the next slot, before that slot's own row, and that one at the slot after it. So is a row that `soak.Touched` names for the window's span. The queue never holds a row twice. A `conform-long` window whose start finds slot A still held is skipped and recorded, never queued; when a churn window and a `conform-long` window start at the same second, the `conform-long` window runs and the churn window is the one skipped. With readers that return 5 s after their `Duration`, the window of :17:25 still finds the slot free.
  - `TestConformWrapCoincident` in `slots_test.go`: five rows (`out-hls-ts`, `out-httpts`, `out-srt`, `out-abr-sw`, `out-abr-nv`) whose `WrapIn` crosses 90 s within 10 s of one another each get a window; the five overlap, none is skipped, and each records its `op` events with its row as `Target`. With a churn window in slot A at that time six captures exist at once, and never more than seven (`play-s-fo` due as well). A row whose `WrapIn` stays under 90 s for nine reports in a row gets one window, not nine, and its next one at its next wrap. With the gate closed at the crossing, each due row records one `op` event with `Got` `skipped` and its `Target`, and nothing is queued. With a fake capture that takes its figures from the Rows table (50 MB for `out-abr-sw` and `out-abr-nv`, 10 MB for a 360p row), the six windows together stay under 160 MB.
  - `TestTurnsFromWallClock` in `slots_test.go`: on the fake clock, a second `Orchestrate` started 40 min after the first was killed plays, at its first `conform-long` slot, the row that the wall clock gives for that slot, not the first row, and probes the pair that the wall clock gives for its first probe slot; over 6 h without a restart every player row has one `conform-long` window and every output without a secret one probe every 2 h 45 min; and the row of the slot at :15:25 of one hour is another row at the same time on the next UTC day.
  - `TestRehearsePass` in `orchestrate_test.go`: with `Rehearse` and the fake runner, the pass probes every output without a secret once (22 `probe` events, two at a time) and records two `docs` checks in a row at `docs`'s slot, before the normal cadence starts; without `Rehearse` neither happens.
  - `TestChurnAvoidsOperations` in `slots_test.go`: over 6 h of the fake clock at `Speed` 1, no churn window plays `play-s-vod`, `out-abr-sw` or `out-abr-nv` in the minute of an `edit-live` (:27), nor `play-s-srtl` at :13 and :43; every output row is still drawn at least once; and in the minute of the storm the window is skipped and recorded.
  - `TestScaledSlotA` in `slots_test.go`: at `Speed` 240, over 3 min of the fake clock, a churn window starts at second 0 of each minute and `conform-long` windows at seconds 20 and 40, each 10 s long; none is skipped for the slot and no two overlap.
  - `TestHeartbeatOnTheGrid` in `orchestrate_test.go`: on a fake clock with `SampleEvery` 10 s, every heartbeat's `At` is a multiple of 10 s, so one in six is a quiet beat; after a sample that took 12 s the next heartbeat is on the next multiple, not 10 s after the late one; the churn windows start at second 25 and last at most 15 s.
  - `TestGateHoldsRows` in `gate_test.go`: on fakes, after an `Orchestrate` that writes `resume`, no row of the Scheduler and no churn window, `conform-long` window, probe, hourly check or scan starts until the judge has read a heartbeat of this process and its recovery window has closed (every fake stream `running`, every player progressing); the heartbeat and the snapshot go on meanwhile; each held row then records a `hold` event with `Got` `recovery`, and each churn window in between a `skipped` one. A `planned-restart` mark appended with `soak.AppendMark` closes the gate within two sample periods. A heartbeat 5 min of wall time and 10 s of `Mono` after the one before (a suspend) closes it in the same tick, before the judge has read that heartbeat. After a KILL of an `Orchestrate` that had run 40 min, with a checkpoint 30 min old: the next one writes `resume`, its judge reads the old process's last 30 min of heartbeats again, whose `Mono` reaches 2400 s, and the gate stays closed through all of them; it opens only after the judge has read the `resume` mark, a heartbeat of the new process and the close of its recovery window. `Gate` alone: `Closed` is true from `Pause(m)` until `Judged(true, m' ≥ m, false)`; `Judged(false, m', false)` leaves it closed whatever m' is; and it is closed whenever the last `Judged` said recovering.
  - `TestHourlyChecks` in `checks_test.go`: against the fake API and an `httptest` media listener, one pass records a `check` event for each of `thumbnail` (age from `Last-Modified`), `watermark` (`Got` `ok`; with a `last_error` of `watermark: …` on `abr-sw`, `Got` `error`, and no event holds that text), `dvr` (the read, and with two gaps in the route's body two gap events, each with its start and its length; a gap is recorded whatever window it lies in, since the check judges nothing) with its `Window` (`At` the read's start and `Dur` the time it took; the reader was given `Once` and `TimeResets`, and a `from` in Unix seconds that is 15 min back on an odd hour and 42 min back on an even one; at 04:54 two reads and two `Window`s; a route that answers 302 with a shorter `dur` is followed, and the read recorded), `auth` (`Got` 401), `play-token` (`Got` 403), `docs` and `console-read`; an API that answers 200 without credentials gives `Got` 200 against `Expect` 401, which the judge files as `auth-open` (Task 11's `TestJudgeChecks`); no event holds a URL; and after the pass the fake servers have no open connection left.
  - `TestOrchestrateResume`: a second `Orchestrate` on the same directory without `newRun` writes `resume`, not `run-start`, adopts the fake runner's running sources (no new `run` call), and its judge continues from the checkpoint; with `newRun` it writes `run-start`.
  - `TestOrchestrateAPIDownAtStart` in `orchestrate_test.go`: with the fake API refusing connections for its first 2 s, `Orchestrate` does not return: the ledger holds its start mark and heartbeats with `APIErr`, and no `setup` event; once the API answers, `Setup` runs and the rows start. With an API that then answers another version, `Orchestrate` returns the refusal.
  - `TestMonoPerProcess` in `orchestrate_test.go`: the first heartbeat of a second `Orchestrate` on the same directory has a `Mono` under two sample periods, though the first process's last one was far above it, and no record of the second process has a `Mono` above the time since that process started.
  - `TestLiveJudgeSeesForeignMarks` in `orchestrate_test.go`: while `Orchestrate` runs on fakes (`SampleEvery` 100 ms), the test appends a `clock-start` mark with `soak.AppendMark`; within two sample periods `status.txt` counts time from it and the judge's findings after it are not calibration findings. A `stop-clock` mark appended next makes `status.txt` show the clock stopped, and a `grade` mark of a review finding is applied. After a checkpoint and a restart of `Orchestrate`, the reloaded judge still holds those marks.
  - `TestOrchestrateWithFakes` in `internal/soak/control/orchestrate_test.go`: Task 10's fake API (`httptest`, answering `/healthz`, `/api/v1/version`, `/status`, `/metrics`, the edits, enforcing `api.Routes()`'s roles, `X-Requested-By` on writes and `If-Match` on `PUT /api/v1/config`), a fake runner, a fake exec, `Speed` 3600 and `SampleEvery` 200 ms, for 5 s, then for 3 s with the API hanging. The ledger then holds a `run-start` mark with the tool's revision, a heartbeat at least every 400 ms through the hang with `APIErr` set, progress of every output row, events of the schedule, a checkpoint in `state/judge.json`, and no secret. A second call with the API's version changed and `newRun` false is refused.
- [ ] **Step 2: Run.** `go test -count=1 ./cmd/ossoak/ ./internal/soak/control/` → FAIL.
- [ ] **Step 3: Implement**, then write the docs. `cli.md` gets the flags and subcommands (`TestFlagsDocumented`, `TestSubcommandsDocumented`). `run-a-soak.md` (`type: how-to`) has "Before you begin", "Steps" and "Check it worked": Tasks 15b and 16's commands with `$SOAKR` and `$SOAK`, the twice-daily check as a `### Daily check` under "Steps" (what the controller's scheduled task runs, `report` and `verdict` under `nice -n 19`, and what a new session reads when the controller's session has ended, D8), `status.txt`, a pause, a PATCH (D5, D19), the epilogue with the verdict's two stages before its restart and before its uninstall (D10), and the uninstall. It links `soak-plan.md`.
- [ ] **Step 4: Gate.** `go test -race -count=1 ./cmd/ossoak/ ./internal/soak/... ./docs/ && go vet ./... && golangci-lint run ./cmd/ossoak/ ./internal/soak/... ./docs/ && go test -count=1 -cover ./cmd/ossoak/ ./internal/soak/control/` → PASS, ≥ 85 % each.
- [ ] **Step 5: Commit.** `feat(ossoak): the soak's command line, and how to run a soak (M7)`

---

### Task 13: The root scripts

**Files:**
- Create: `scripts/soak/{lib,install,uninstall,upgrade}.sh`, `scripts/soak/{install,uninstall,upgrade}.test.sh`, `internal/soak/scripts_test.go`

**Interfaces:**
- Consumes: Task 2's documented steps (`install.md`, `run-as-a-service.md`, `upgrade.md`); Task 6's `$SOAK` files (`openstreamer.yaml`, `tls/`, `scan.list`) and `plan.env` (`version`, `nvenc`, `archive`, `archive_sha256`, `api`), read with `sed`, never sourced; the archive at `$SOAK/release/<archive>`.
- Produces:
  - `install.sh SOAK`: as root only. It refuses when: `nvenc=1` and `nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader` does not print `0`; the archive's `sha256sum` differs from `archive_sha256`; any target of the layout exists; the user `openstreamer` exists. Then it unpacks the archive into a fresh `mktemp -d` of its own and installs from there, never running a binary it installed. In the docs' order: `useradd --system --user-group --home-dir /var/lib/openstreamer --no-create-home --comment 'osv2 soak' openstreamer`; the directories, plus `/var/lib/openstreamer/assets` and `/var/lib/openstreamer/webhooks`; the binary; the bundle; the config, 0600; the TLS pair; the unit, exactly the page's, without `AmbientCapabilities`, since every port is high; when `api` is not `127.0.0.1:28081`, the drop-in `/etc/systemd/system/openstreamer.service.d/soak-docker.conf` with `After=docker.service` and `Wants=docker.service`; `systemctl daemon-reload`; `systemctl enable --now openstreamer`; the `healthz` check. It removes its temporary directory.
  - `upgrade.sh SOAK`: `upgrade.md`'s steps for the version and archive that `plan.env` names now: the SHA-256 check and its own unpack first; then `systemctl stop openstreamer`; with `nvenc=1`, `sessionCount` must reach 0 within 10 s, otherwise it starts the old build again and exits 1; then the binaries are replaced and the unit started, and `healthz` checked.
  - `uninstall.sh SOAK --yes`: refuses unless the user's comment is `osv2 soak`. Then stops and disables the unit, and prints `key value` lines: `dvr-bytes` (of `/var/lib/openstreamer/dvr`), `webhook-file-bytes`, `webhook-file-limit` (4 × 1048576), `secret-files` (the count of files under `/var/lib/openstreamer` and `/srv/media` holding a line of `scan.list`, from `grep -rlF -f`; never `/etc/openstreamer`, which holds the config by design) and `secret-journal-lines` (`journalctl -u openstreamer -o cat | grep -cF -f`). Then it removes exactly what `install.sh` created, the drop-in included.

  Each script prints one line per step done, never a path or a value. The paths are prefixed by `$OSSOAK_ROOT`, which is empty in production, for the tests. Commands are found on `PATH`.

  **Allowed deviations from the docs' blocks**, each a fixed list in `lib.sh` (`SOAK_DEVIATIONS`) that the order test reads, so any other difference fails it:
  1. no `openstreamer -version` or `ostranscoder -version` run as root: the scripts never run a binary they install (`ossoak release` ran it as the user);
  2. `useradd` gets `--comment 'osv2 soak'`, which `uninstall.sh` checks;
  3. the unit has no `AmbientCapabilities` line, since every port of the soak is high;
  4. the drop-in `soak-docker.conf`, only when `api` is not `127.0.0.1:28081` (SP-C);
  5. the archive is unpacked into the script's own `mktemp -d`, not the working directory;
  6. the two extra directories `assets` and `webhooks` under the state directory.

  **Zero matches are not errors.** Under `set -e`, `grep -c` and `grep -rl` exit 1 when nothing matches, which would abort the uninstall before it removes anything. Every count goes through `count_matches`, a `lib.sh` function that runs the `grep` in an `if`, maps exit 1 to `0` and fails only on exit 2 or more.

- [ ] **Step 1: Write the failing tests.** Each `.test.sh` builds a fake root, a fake archive whose `openstreamer` writes a marker file when run, and shims (`useradd`, `userdel`, `getent`, `id`, `systemctl`, `chown`, `curl`, `nvidia-smi`, `journalctl`), then asserts:
  - the order of steps, which mirrors the docs' code blocks, read from the pages: a docs change fails the test until the script follows;
  - the refusals: not root, the layout exists, another user's comment, a SHA-256 mismatch, NVENC busy (install), NVENC still busy after the stop (upgrade, which then starts the old build again);
  - that nothing is changed after a refusal, and the marker file never appears;
  - the drop-in exactly when `api` is not the loopback address;
  - that uninstall removes nothing outside the list, and that a canary planted under the fake `/etc/openstreamer` is not counted while one under the fake `/var/lib/openstreamer` is;
  - that the `key value` output is as specified, also when nothing matches: with no canary anywhere and a clean journal, `secret-files 0` and `secret-journal-lines 0` are printed and the uninstall goes on to remove the layout (the zero case);
  - that the steps differ from the docs' blocks only by `SOAK_DEVIATIONS`.

  `TestSoakScripts` in `internal/soak/scripts_test.go` runs every `scripts/soak/*.test.sh` with `sh`.
- [ ] **Step 2: Run.** `go test -count=1 -run '^TestSoakScripts$' ./internal/soak/` → FAIL.
- [ ] **Step 3: Implement** in POSIX `sh` (`set -eu`, `LC_ALL=C`), with the shared helpers in `lib.sh` (reading `plan.env`, the NVENC check, the SHA-256 check, the unpack).
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/soak/ && sh -n scripts/soak/*.sh` → PASS.
- [ ] **Step 5: Commit.** `feat(soak): install, upgrade and uninstall scripts that follow the docs (M7)`

---

### Task 14: [console] The long-lived tab

**Files (console repo, branch `m7/soak-tab` from its `origin/main`):**
- Create: `e2e/soak-tab.spec.ts`

**Interfaces:**
- Consumes: Task 6's `console-tab.json` keys (`OSC_SOAK_URL`, `OSC_SOAK_USER`, `OSC_SOAK_PASSWORD`, `OSC_SOAK_MIN_HOURS`, `OSC_SOAK_OUT`), loaded through `OSC_E2E_ENV_FILE` and `e2e/envfile.ts`.
- Produces: `$OSC_SOAK_OUT/console-tab.jsonl`, one line each 10 min: `{"at":…,"ok":<bool>,"err":"<category>","heap":<JSHeapUsedSize>,"nodes":<Nodes>,"rundown":<rows shown>,"reconnects":<count>}`, with `heap` and `nodes` from the Chrome DevTools Protocol's `Performance.getMetrics` (`page.context().newCDPSession(page)`), and `err` one of `timeout`, `signed-out`, `no-rundown`, `page-error`, `other` (never a message's text), or `stopped` on the last line, which the spec writes when it ends (`{"at":…,"ok":true,"err":"stopped"}`, nothing else read from it). Task 10's `TailConsole` reads it, and Task 11's `console-heap` and `console-down` judge it.

- [ ] **Step 1: Write the spec** (it is its own test). Two tests in `e2e/soak-tab.spec.ts`:
  - `soak tab`, skipped unless `OSC_SOAK_URL` is set. It signs in as the viewer, sets idle sign-out to Off, opens the rundown, and samples every 10 min until both `OSC_SOAK_MIN_HOURS` have passed and the file `$OSC_SOAK_OUT/stop` exists. Between samples it looks for the stop file every 5 s; when it finds it after the minimum hours, it writes the `stopped` line and ends, so the tab ends within seconds of the file and its last line tells the judge that the silence after it is meant. Its timeout is 10 days. **It never fails before the stop file**: each sample's check (the rundown visible, the page signed in) is caught and written as `ok: false` with its category, and after a failed sample it reloads the page and signs in again. After the stop file it fails only when no line was written or the file could not be written; the judgement of the lines is the soak's (`console-down`, `console-heap`), not the spec's.
  - `soak tab short`, skipped unless `OSC_E2E_CONSOLE_URL` is set (so the real tab of Task 18, whose env file holds only `OSC_SOAK_*`, runs `soak tab` alone), which runs in every `npm run e2e` against the harness: it takes `OSC_SOAK_URL` from `OSC_E2E_CONSOLE_URL`, the user and password from `OSC_E2E_VIEWER` and `OSC_E2E_VIEWER_PASSWORD` (the harness's env file, which `e2e/envfile.ts` loads through `OSC_E2E_ENV_FILE`, as `scripts/e2e-local.sh` passes it), `OSC_SOAK_MIN_HOURS` 0.005 (18 s) and a sample period of 5 s, and `OSC_SOAK_OUT` a fresh directory under the test's output directory with the stop file already in it. It runs the same loop through one shared function and asserts at least 3 lines, each with `ok: true`, and that the last line, and only the last, has `err` `stopped`. `scripts/e2e-local.sh` passes no other variable into the container, which is why the short test reads the harness's keys and needs none of its own.
- [ ] **Step 2: Run it short** with `OSV2_SERVER_DIR=<server checkout> npm run e2e:local -- e2e/soak-tab.spec.ts` → `soak tab short` PASS (about 30 s), `soak tab` skipped.
- [ ] **Step 3: Gate.** `npm run ci` in `node:24.22.3-bookworm@sha256:49f7adaf9f1574bc45c20ea317139b39a59d7e758d0e93745e112fd85cb42623` (as in Task 3, with `-e HOME=/tmp`) → exit 0, and `npm run e2e:local` → exit 0.
- [ ] **Step 4: Commit** `test(e2e): a soak tab that samples the console for days (M7)`, open the pull request, and merge it when green.

---

### Task 15: A short soak end to end, and the merge into `main`

**Files:**
- Create: `internal/e2e/soak_test.go`

**Interfaces:**
- Consumes: Task 12's `control.Orchestrate` and Tasks 4 to 11; e2e's `startServer`, `testpeer.Require(t, "ffmpeg", "srt")`, `testpeer.OSTranscoder`.

- [ ] **Step 1: Write `TestSoakShort`.**
  - `soak.Init` with free high ports, the temp layout, no NVENC, `SourceHeight` 240 and `VODSeconds` 30. There is no MediaMTX, so `Without` leaves out `s-rtsp`, `s-hls` and `s-fo`; without `OS_TRANSCODER` it also leaves out `abr-sw`, `abr-churn` and `s-tpl` (its template's thumbnail needs `ostranscoder`; without it `s-tpl` would be down from the start and near `stream-down`'s S1 in a run this short). Start the server in-process from its config.
  - `control.Orchestrate` with `Deps{Runner: stopper(load.Host(ffmpeg)), Docker: "", Unit: "", PID: the test process, Speed: 240, Rehearse: true, Skip: []string{"storm", "flap"}, SampleEvery: 2 * time.Second, OnSetup: …}`. `storm` and `flap` are left out because their windows cover every stream, or `s-fo`, for 60 s or more, which no short run can hold. With `Unit` empty no journal is read: no sample has `JournalErr` and no scan is `Blind` for it (Task 7), and the start mark's `Journal` is false, which this test does not read. `OnSetup` appends a `clock-start` mark (`soak.AppendMark`, with `BoundsHash()`), so the findings after it are not calibration findings.
  - The planted stall: 30 s after `OnSetup`, the test's runner wrapper `stopper` stops `src-rtp`'s process and refuses to start it again for 30 s. No row of `RehearseTimeline` names `s-rtp`, and no window covering every stream is left once `storm` is skipped, so the stall falls outside every planned window. The run ends 40 s after the source is back (about 2 min 30 s in all, at most 4 min).
  - Then `soak.Rejudge` over the ledger, and it asserts exactly this list:
    1. no S1 finding that is not a calibration finding;
    2. every row of the literal list `shortRows` has at least one record: `in-rtmp in-rtmps in-srt-caller in-udp in-rtp in-httpts in-vod`, the player rows `out-hls-ts out-hls-cmaf out-dash out-httpts out-rtmp out-rtsp out-srt out-rtsp-udp out-srt-pass out-https out-rtmps out-rtsps play-s-srtl play-s-vod play-s-udp play-s-httpts`, `webhook-http webhook-file event-feed sessions auth`, `edit-outputs edit-timeout config-put reload stream-churn runtime-churn churn-players conform-long docs console-read`, and `heartbeat process children series disk host clock tool snapshot secret-scan`; with `OS_TRANSCODER`, also `shortRowsABR`: `in-srt-listener out-abr-sw play-abr-churn play-s-tpl thumbnail watermark play-token edit-live edit-rebuild template-rebuild session-kick`. The lists are written out by hand from the Rows table, not computed from `Plan.Active`, so a row that drops out of the run fails the test. A window recorded as skipped is a record of its row, so the test also asks for one `Window` without `Err` of a churn window (neither `Long` nor `Wrap`) and one of a `conform-long` window (`Long`): the run plays real windows against the server, which `Speed`'s layout of slot A provides (Task 12);
    3. one `stall` finding on `out-rtsp-udp` after `clock-start`, with `Review` and `Why` `source-exit` (its source exited, and `source-exit` takes precedence over `starved` on a busy runner, Task 11), and no `stall` finding on another row after `clock-start` and outside a planned window, leaving out findings with `Why` `starved` (a busy CI runner's starved minutes, which the controller would grade);
    4. `Guard.Find` over every ledger file is empty.

    It asserts nothing about other S2 findings, which noise on a CI runner may add.
- [ ] **Step 2: Run.** `go test -race -count=1 -run '^TestSoakShort$' ./internal/e2e/` → PASS, about 150 s. Also run it on the CI peers: `make test-ci-peers ARGS='-run ^TestSoakShort$ ./internal/e2e/'` → PASS. Then 10 runs in a row (`-count=10`) → 10/10 PASS, so it does not join the flake list. Then on four cores, as a CI runner has, where about nine x264 sources, the race-built server and the players share them: `taskset -c 0-3 go test -race -count=5 -run '^TestSoakShort$' ./internal/e2e/` → 5/5 PASS. If that fails on a `stall` of another row while the host is under 95 % busy (so `Why` is not `starved`), restrict the second half of assertion 3 to rows whose stream had no operation in the 30 s before the stall, and run the three commands again.
- [ ] **Step 3: The whole-branch gate** on `m7/soak`: `make check && make test-pinned && make cover && make covercheck` → PASS. Then a final review of the branch (superpowers:requesting-code-review), with fix rounds up to 10.
- [ ] **Step 4: Commit and merge.** `test(e2e): a short soak against the server (M7)`. Open the pull request `m7/soak` into `main`, and merge it when CI is green.

---

### Task 15b: The rehearsal (day −1)

**Files:** none in the repo, unless a calibration changes a bound (then `internal/soak/bounds.go` and `docs/contribute/soak-plan.md`, by one pull request into `main`). Everything else goes to `$SOAKR`, which is deleted at the end.

**Interfaces:**
- Consumes: Task 15 merged; the release `v2.0.0`; the images; NVENC; SP-R; SP-P (optional); SP-Q when preflight asks for it.
- Produces: evidence that every row runs with the real containers and the archive's binaries, that a real restart of the server and of a child is read as one, and that an NVENC ladder opens again after its child died; the `docs-read` and `decode-errors` bounds, calibrated over every output.

- [ ] **Step 1: Build the tool** from a clean checkout of `origin/main`: `GOTOOLCHAIN=go1.26.12 go build -o "$SOAKR/bin/ossoak" ./cmd/ossoak`.
- [ ] **Step 2: Download** (an in-plan download): `gh release download v2.0.0 -R ntt0601zcoder/open-streamer -p 'open-streamer-v2.0.0-linux-amd64.tar.gz' -p SHA256SUMS -D "$SOAKR/release"`.
- [ ] **Step 2b: SP-R, the preview goes (D24).** Ask the user, in Vietnamese, to confirm the uninstall of the `v2.0.0` preview, saying what it deletes for good: the preview's config, its recordings and its admin password file. On yes, run the preview's own uninstall script (`UNINSTALL.sh` in the preview's data folder; no root). Then check: `systemctl --user list-unit-files 'openstreamer*' --no-legend` prints nothing, and `pgrep -x openstreamer; pgrep -x ostranscoder` print nothing. Step 3's preflight checks both again. Nothing of the rehearsal starts before this: the preview's ladder takes about 2 of the 8 cores, and `docs-read` and `decode-errors` calibrated beside it would be calibrated for a host the soak week does not have.
- [ ] **Step 3: Init, release, preflight.** `"$SOAKR/bin/ossoak" init -data "$SOAKR" -version v2.0.0 -nvenc -layout-root "$SOAKR/root"`, then `ossoak release -data "$SOAKR" -archive "$SOAKR/release/open-streamer-v2.0.0-linux-amd64.tar.gz" -sums "$SOAKR/release/SHA256SUMS"` → prints `v2.0.0`, then `ossoak preflight -data "$SOAKR"` → every line `ok`. If NVENC is busy: SP-B. If the host-load line, the other-process line or the unit-file line is `FAIL`: SP-Q, and nothing goes on until a new preflight is all `ok`.
- [ ] **Step 4: Start the server as the user** from the unpacked archive, its `ostranscoder` and `lib` beside it: `systemd-run --user --unit=osv2-soak-rehearsal-server --description='osv2 soak rehearsal server' --collect -p Restart=always -p RestartSec=5 "$SOAKR/release/open-streamer-v2.0.0-linux-amd64/openstreamer" -config "$SOAKR/root/etc/openstreamer/openstreamer.yaml"`. `Restart=always` and `RestartSec=5` are the installed unit's, so that Step 5a's kill is restarted as the real one would be; the fixed description keeps the command line, and with it a home path, out of the manager's journal lines. Check `healthz`, and `journalctl --user -u osv2-soak-rehearsal-server -o cat` shows `api 127.0.0.1:28081`.
- [ ] **Step 5: Run the load** with every row once, with Task 16 Step 5's properties, so that day 0 is not their first use: `systemd-run --user --unit=osv2-soak-rehearsal --description='osv2 soak tool' --collect -p Restart=on-failure -p RestartSec=10 -p StartLimitIntervalSec=1h -p StartLimitBurst=6 "$SOAKR/bin/ossoak" run -data "$SOAKR" -rehearse -unit osv2-soak-rehearsal-server -user-unit`. The first pass of the rehearse timeline takes about 20 minutes: every row once, the `docs` check twice in a row (a build, then a judged read), and every output without a secret probed once, pair after pair (Task 12).
- [ ] **Step 5a: Three kills,** so that the readings the verdict leans on most meet a real restart before day 0. Each is the rehearsal's own, and Step 6 explains it as such; a reading that does not show one is a tool defect, fixed before day 0.
  1. **The server,** at minute 25, when the first pass has ended: `systemctl --user kill -s KILL osv2-soak-rehearsal-server`. Expected in the next report: one `server-restart` S1 (a new `MainPID` and `NRestarts` 1, read through `systemctl --user show -p MainPID -p NRestarts`, and a new `Server.Start` on the same boot), with the `api-down`, `stream-down` and stalls that a 5 s restart brings; then the children sampled again under their new PIDs, no `sample-blind`, no `children-extra`, and no `tool-journal` scan finding.
  2. **`abr-nv`'s transcoder child,** at minute 30, so that an NVENC ladder is closed and opened again inside a living server once: nothing else in M7 does it, since `abr-nv` is never rebuilt, and a kill of the newest `ostranscoder` would as often hit a thumbnailer. Take the child's PID from the report's child table (`nice -n 19 "$SOAKR/bin/ossoak" report -data "$SOAKR"`), check that it is an `ostranscoder` child of the server (`ps -o ppid=,comm= -p <pid>` prints the server's `MainPID` and `ostranscoder`), then `kill -KILL <pid>`. Expected in the next report: `openstreamer_transcoder_exits_total{stream="abr-nv"}` up by 1 in the transcoder counters and one `transcoder-exit` on `abr-nv`; no fallback and no refusal (its `encoder_fallbacks_total` and `encoder_refusals_total` unchanged, no `encoder-fallback`); `nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader` back at `2` within 60 s; and the new PID sampled under `abr-nv`.
  3. **The tool,** at minute 35: `systemctl --user kill -s KILL osv2-soak-rehearsal`. Expected: the unit is active again within 20 s, the ledger holds a `resume` mark, the sources were adopted (`docker ps` shows the same `StartedAt` for `osv2-soak-src-rtmp`), and the next report shows a `resume` pause and its `reboot-recovery`. The tool's second pass of the rehearse timeline then runs against the restarted server: its `docs` check twice again, so the second server process has its judged read too, and every output probed again. It goes on with the wall clock's turns for `conform-long` and the probes (Task 12), not from their first rows.
- [ ] **Step 5b: Optional, SP-P: one suspend,** once the second pass has ended (about minute 57). Ask the user, in Vietnamese, whether to suspend the laptop once for about 2 minutes now (`systemctl suspend`, woken by hand). If yes, wait 30 minutes after the wake, so that one `conform-long` slot, one probe slot and several churn windows have passed since it, then read in the report: a `suspend` pause, `reboot-recovery` under its S2 and no `server-restart`; the value of `openstreamer_stream_drift_breaks_total` per stream before and after; `abr-nv`'s `openstreamer_transcoder_exits_total` and `openstreamer_transcoder_encoder_refusals_total`, with `nvidia-smi`'s session count (an NVENC encoder often does not survive a suspend, and `abr-nv` has `no_fallback`); the `Rules` of the capture windows, both the one in flight across the suspend, which the span rule expects (Task 11, "Planned windows": listed, not filed), and the first churn, `conform-long` and `dvr` windows that started after the recovery window closed, which are judged, while a playlist may still hold the discontinuity the suspend made; each long-lived player's `Jumps`; and the decode probes after it. A rise of `drift-breaks`, an exit or a refusal of `abr-nv`, a `conform` finding of a window that started after the recovery, a `pts-jump`, or a `decode-errors` finding after the suspend is a rehearsal finding under Step 6: the controller decides, before day 0, whether it is a server defect (a PATCH, D15) or by design, and in the second case asks the user whether its bound joins the list a suspend's recovery window excuses (`soak.PauseExcused`), or, for the capture windows and the probes, whether the span rule holds for longer after a pause than the recovery window. The excused lists are part of `BoundsHash`, so either is a change allowed only before `clock-start` (D18), made with Step 7's pull request. If the user declines, the first real suspend shows it, and its finding is graded then.
- [ ] **Step 6: Exit criterion,** after at least 60 minutes and at most 100 (with SP-P, 30 minutes after the wake): `nice -n 19 "$SOAKR/bin/ossoak" report -data "$SOAKR"` shows every active row with evidence (Task 11's definition, over the run since its `run-start`) except `conform-wrap`, `console-tab` and `planned-restart`, which no rehearsal reaches; the killed tool's `resume` and its recovery within `reboot-recovery`'s S2; Step 5a's `server-restart` and `transcoder-exit`, with the NVENC ladder open again; the hourly checks judged, not only recorded: an `auth` check with 401 and a `play-token` check with 403, at least one judged `docs` check per server process, by the rehearse passes, and no `auth-open`, `token-bypass`, `thumbnail-age` or `dvr-gap` that Step 5a's kills do not explain; the `dvr` windows read, each without a finding or with its finding explained (a window's `Resets` says that it played back across a hole: a pass's failover or flap, or Step 5a's server kill); every output without a secret probed (the report's decode table has a count for each, 22 with every stream); `nvidia-smi` shows exactly 2 sessions; the budgets of D2 hold; no `secret-scan` finding of kind `home-path` (the rehearsal's layout and release directories are under the home directory, and the guard counts them as layout paths, `Plan.GuardPaths`); and every finding is explained. A tool defect is fixed on `main` and the rehearsal run again. A product S1 or S2 gets its PATCH before day 0, as D15 says. An S3 goes to the backlog.
- [ ] **Step 7: Calibrate.** `docs-read`'s S2 becomes the larger of 1000 ms and 5 × the p99 of the judged `docs` checks (the two passes give two, the hourly slots one or two more; with so few values the p99 is the slowest); `decode-errors`' S2 becomes one more than the most lines a probe printed on an output with no other finding. The calibration states how many outputs it rests on, and that number is all of them: every output without a secret has at least one probe in the report's decode table (22 with every stream). An output without one is probed first, by waiting for its slot or its next pass; a bound of 1 line set from half the outputs would file an S2 every 3 h for seven days on the first benign line of the other half. When either bound changes, one pull request changes `bounds.go` and the page (`TestSoakPlanMatchesCode`), merged before Task 16. Bounds never change after `clock-start` (D18).
- [ ] **Step 8: Clean up.** `systemctl --user stop osv2-soak-rehearsal osv2-soak-rehearsal-server`, `"$SOAKR/bin/ossoak" stop` → `0`, then `rm -rf -- "${SOAKR:?}"`, which holds only what this task made, its secrets included.

---

### Task 16: Day 0

**Files:** none in the repo. Everything goes to `$SOAK`.

**Interfaces:**
- Consumes: Tasks 15 and 15b done (calibration merged); the release `v2.0.0` (or the PATCH of D15 or 15b); stop points SP-A to SP-D, SP-N, SP-O when the journal check needs it, and SP-Q when preflight asks for it.
- Produces: an installed server, a running `ossoak`, the `clock-start` mark.

- [ ] **Step 1: Ask SP-C, SP-D and SP-N** (SP-C and SP-D optional, default no; SP-N default yes).
- [ ] **Step 2: Build the tool** from a clean checkout of `origin/main`: `SOAK=$HOME/osv2-soak && mkdir -p "$SOAK/bin" && GOTOOLCHAIN=go1.26.12 go build -o "$SOAK/bin/ossoak" ./cmd/ossoak`. Every later step of Tasks 16 to 18 sets `SOAK=$HOME/osv2-soak` first. The unit below runs this copy, so later checkouts do not change the running tool.
- [ ] **Step 3: Download, init, release, preflight** (an in-plan download):
  ```sh
  gh release download v2.0.0 -R ntt0601zcoder/open-streamer -p 'open-streamer-v2.0.0-linux-amd64.tar.gz' -p SHA256SUMS -D "$SOAK/release"
  "$SOAK/bin/ossoak" init -data "$SOAK" -version v2.0.0 -nvenc
  "$SOAK/bin/ossoak" release -data "$SOAK" -archive "$SOAK/release/open-streamer-v2.0.0-linux-amd64.tar.gz" -sums "$SOAK/release/SHA256SUMS"
  "$SOAK/bin/ossoak" preflight -data "$SOAK"
  ```
  Expected: `v2.0.0` and its SHA-256, then every line `ok`. If the host-load line, the other-process line or the unit-file line is `FAIL`, go to SP-Q: nothing goes on until a new preflight is all `ok` (the preview has been gone since SP-R, so such a line means that something came back). If the NVENC line fails, go to SP-B. Re-run `init` without `-nvenc` only on the user's answer, after removing `$SOAK`'s init files, which hold no evidence yet.
- [ ] **Step 4: SP-A.** The user runs the install. Then `systemctl is-active openstreamer` → `active`; `curl -s http://127.0.0.1:28081/healthz` → `{"status":"ok"}`; and, as the user, `journalctl -u openstreamer _TRANSPORT=stdout -n 1 -o json -q | grep -c '"_TRANSPORT"'` → `1`, which proves the soak can read the server's entries of the journal it scans (it tests for any entry, not the start-up `api` line, which journald may vacuum). If it prints `0`, the user is not in a group that reads the system journal: SP-O, then this check again. Nothing starts before it prints `1`.
- [ ] **Step 5: Start the tool:**
  `systemd-run --user --unit=osv2-soak --description='osv2 soak tool' --collect -p Restart=on-failure -p RestartSec=10 -p StartLimitIntervalSec=1h -p StartLimitBurst=6 "$SOAK/bin/ossoak" run -data "$SOAK"`
  The fixed description is needed: without one, systemd uses the command line, and the manager's "Started …" line in the unit's journal would hold the data directory's path.
- [ ] **Step 6: Calibrate.** After 60 min, `nice -n 19 "$SOAK/bin/ossoak" report -data "$SOAK" -day 0`: every active row with a cadence of at most 1 h with evidence (the rehearsal saw the others), budgets within D2, host CPU busy under 85 % in every minute of the hour (otherwise find what else loads the host, and ask the user, in Vietnamese, before going on), no S1 or S2 opened in the last 30 min, and each earlier calibration finding (the minutes before Setup's reload are stream-down by design) explained in one line to the user. A calibration finding that is not explained is treated like a finding of the rehearsal (Task 15b Step 6). If over budget: `systemctl --user stop osv2-soak`, set `SourceHeight` to 270 in `plan.json` (one of the two edits by hand that this plan allows; the other is SP-B's drop of `abr-nv` mid-run), and start again: the restart writes a `resume` mark whose `PlanHash` and `SourceHeight` record the edit, and the sources whose spec changed are replaced (D21), still before `clock-start`. If still over, ask the user, in Vietnamese, which rows to drop.
- [ ] **Step 7: Start the clock.** First the freeze baseline (D19): `git fetch origin`, then review `git diff --name-only <soaked tag> origin/main -- cmd/openstreamer cmd/ostranscoder internal pkg go.mod go.sum VERSION Makefile scripts/release docs ':!internal/soak' ':!*_test.go'` once: every file is M7's docs, `REBUILD_PLAN`, the release notes, this plan or a D15 fix (otherwise stop and ask the user, in Vietnamese); then `git rev-parse origin/main > "$SOAK/freeze-base"`. Then `"$SOAK/bin/ossoak" mark -data "$SOAK" -kind clock-start`. Report T0 to the user, in Vietnamese. Every later `clock-start` (a PATCH's, Task 17) writes `freeze-base` again the same way, with that PATCH's tag.
- [ ] **Step 8: The trigger of the daily check (D8).** In the controller session, create a scheduled task that fires every 12 h from T0 with the prompt "M7 soak: run Task 17's twice-daily check". Tell the user, in Vietnamese, that if this session ends, the soak goes on and the clock still stops by itself, and that a new session started with "continue the M7 soak" picks it up from `run-a-soak.md`'s "Daily check" and `$SOAK/status.txt`.

---

### Task 17: Days 1 to 7, and the PATCH loop

**Files:** fixes on `main`, by pull request, as each finding needs.

- [ ] **Twice a day, at T0 + 12k h** (the scheduled task of Task 16 Step 8, or a new session, D8):
  1. `systemctl --user is-active osv2-soak`. If a reboot or a logout left it down, start it again with Task 16 Step 5's line, without `-new-run`: it writes a `resume` mark, adopts the sources that still run, and the judge counts the pause (D8, D20, D21).
  2. `nice -n 19 "$SOAK/bin/ossoak" report -data "$SOAK"` (at T0 + 24k h with `-day k`). Read its list of the pass conditions still missing (D10). A span whose earliest time is past T0 + 168 h is told to the user that day: the run will last that much longer, since the planned restart waits for it (Task 18 Step 1b). From the first wrap cycle on (about T0 + 25.5 h), every `WrapRows` row shows one wrap seen and one `conform-wrap` window passed (`play-s-fo` at its own, later wrap); a row whose window was skipped or never started is a tool defect, fixed that day, while five cycles are left.
  3. For each finding with `Review`, grade it with `ossoak grade`, with the reason and the evidence the report shows. For each S1 or S2, confirm it or grade it down, with the reason.
  4. Each S3 becomes a backlog bullet or a docs fix pull request.
  5. At T0 + 24k h, tell the user, in Vietnamese: the day, counted hours, pauses, findings, grades and budgets.
- [ ] **While the clock counts:** no Docker test target runs on this host, and every other test runs under `nice -n 19 env GOMAXPROCS=3` (Global Constraints). Product code merges into `main` only as a soak fix (D19).
- [ ] **On a confirmed S1 or S2 (the clock stops):**
  1. `ossoak mark -kind stop-clock`. Keep the server and the load running: later findings join the same PATCH (D5). Take `/debug/pprof/heap` and `/debug/pprof/goroutine?debug=2` as the editor into `$SOAK/profiles/`, which is never committed. Stop the load early only when the host or the evidence is at risk (the disk filling, a crash loop).
  2. Fix on a branch from `main` with superpowers:systematic-debugging and superpowers:test-driven-development: a failing test first. Open the pull request into `main` and merge it when green. Docker test targets may run now, the clock being stopped.
  3. The freeze check (D19): `git diff --name-only "$(cat "$SOAK/freeze-base")" origin/main -- cmd/openstreamer cmd/ostranscoder internal pkg go.mod go.sum VERSION Makefile scripts/release docs ':!internal/soak' ':!*_test.go'` lists only the fixes' files and the docs pages of S3 fixes. Otherwise stop and ask the user.
  4. Withdraw the failed candidate (SP-F3), and in the same or the next pull request move its notes back (`contribute/release`, "Withdraw a candidate").
  5. Bump: `VERSION` to `v2.0.N`, and rename `docs/releases/unreleased.md` (`contribute/release`, "Bump the version"). Then the release pull request into `release`: SP-F1, where the user merges it. Watch the run (45 to 70 min). Download the PATCH and its `SHA256SUMS` into `$SOAK/release` with Task 16 Step 3's `gh release download` line for the new version and `--clobber` added: without it the download stops at the `SHA256SUMS` that is already there. The old file's line for the old archive stays on record in the old run's `run-start` mark (`Archive`). Then `ossoak release` it as in Task 16 Step 3.
  6. `systemctl --user stop osv2-soak` first, so the old run records no upgrade as findings. If the console tab runs (a PATCH after hour 144), stop it and move its lines aside, since they are the old run's: `docker stop osv2-console-soak-tab`, then `mv -- "$SOAK/console" "$SOAK/console.<old version>"`. Left running, its records would be judged from the new run's start, `console-heap`'s first hour would be the old run's, and its 10-day timeout would end it with no `stopped` line near the new run's end. It starts again at the new T0 + 144 h (Task 18 Step 1); until then the new run has no `ConsoleTab` record, so nothing judges the row. Then SP-F2, the upgrade; then Task 16 Step 5's line again with `-new-run` added, which writes a `run-start` for the PATCH (the sources are adopted, unchanged). After the calibration hour, Task 16 Step 7 again (the freeze review from the PATCH's tag, `freeze-base`, then `clock-start`): the 7 days start from zero on the PATCH (D5).
- [ ] **On a pause** (a reboot, suspend, logout or tool crash): restart `osv2-soak` if it is not running. After a reboot past T0 + 144 h, also restart the console tab with Task 18 Step 1's line (its container ran with `--rm`, so a reboot removed it; its lines so far stay in `$SOAK/console`, and `row-silent` on `console-tab` shows the gap). The next report shows the `reboot-recovery` result and the pause budgets. A planned reboot is announced by the user (SP-E).
- [ ] **On foreign NVENC sessions** (SP-B mid-run): by default wait; grade each finding they caused with `gpu-busy`, after checking with `nvidia-smi` that the extra sessions are not the soak's. Drop `abr-nv` only on the user's answer, by SP-B's steps (a `-new-run`).
- [ ] **On a host upgrade** (SP-A, when the user did not hold them): a Docker upgrade restarts the daemon and ends every source and MediaMTX at once. Their supervisor starts them again; the findings on their streams come with `Why` `source-exit` and are graded `source-fault`, after a look at the host's package log for the upgrade's time; and the sources' 27 h spans start again, which the report's missing conditions show with their new earliest time. An NVIDIA driver upgrade breaks every new NVENC session until a reboot: what follows on `abr-nv` (an exit, a refusal, its stalls) is graded `gpu-busy`, and the reboot it needs is a pause that the user announces (SP-E) and that ends the uptime's span.
- [ ] **On a tool defect:** fix it on `main` (`internal/soak` is outside the freeze), build the tool as in Task 16 Step 2 but into `$SOAK/bin/ossoak.new`, then `mv -f` it over `$SOAK/bin/ossoak` (a running binary is not overwritten in place), and restart `osv2-soak` (`systemctl --user restart osv2-soak`): it writes a `resume`, a pause, adopts the sources, reads the toggles back from the server, and the clock goes on. A changed rule applies to the whole run, since every report re-judges (D20). A changed bound is refused by `ossoak run` (D18): only a new run may change one.

---

### Task 18: Epilogue, verdict, uninstall

- [ ] **Step 1: The console tab, at T0 + 144 h or later.** First `mkdir -p "$SOAK/console"` (Docker would make a missing mount directory as root) and check that it holds no `stop` file. Then:
  `docker run -d --rm --name osv2-console-soak-tab --ipc=host --network host --log-driver none -u "$(id -u):$(id -g)" -e HOME=/tmp -v <console checkout>:/work -v "$SOAK/console-tab.json":/env.json:ro -v "$SOAK/console":/out -w /work -e OSC_E2E_ENV_FILE=/env.json <PinnedImages().Playwright> npx playwright test e2e/soak-tab.spec.ts --project main`
  The console checkout is at its `origin/main` with `npm ci` done, and the console repo's `scripts/e2e-local.sh` has the exact form (it too passes `-e HOME=/tmp` with `--user`, since the image's home directory is not writable by the host's user). Its name is outside `osv2-soak-`, so a restart of `ossoak` never stops it.
- [ ] **Step 1b: The verdict before the restart,** at T0 + 168 h or later and with the tab 24 h old: `nice -n 19 "$SOAK/bin/ossoak" verdict -data "$SOAK" -stage before-restart` → exit 0: no reason, and nothing pending but the epilogue's five conditions (`planned-restart`, `tab-after-restart` and the uninstall's three). Step 2's restart ends the uptime, every generation and every child's span, so nothing that is short now can be met after it. On exit 1, Step 2 does not run, and the reasons decide. A span or a wrap still missing (`clock`, `uptime`, `generation-span:`, `pid-span:`, `child-span:`, `source-span:`, `wrap-seen:`, `wrap-window:`, `rtmp-input`, `rtmp-output`, `srt-span`, `tab-day`) extends the run: the load and the tab go on until the report's earliest time for it, and this step is run again then. An `evidence:` reason is looked into as a finding, of the tool or of the server. A `finding:` or `review:` reason goes to Task 17: a grade, or the PATCH loop. The twice-daily reports have listed these conditions since day 1, so none should be new here.
- [ ] **Step 2: Planned restart, once Step 1b has exited 0.** Between minutes :51 and :53 of an hour, when the Timetable has no long operation in flight: `nvidia-smi --query-gpu=encoder.stats.sessionCount --format=csv,noheader` → `2` (otherwise SP-B), then `ossoak mark -kind planned-restart`. Wait until `$SOAK/status.txt` shows the recovery gate closed and no operation in flight (within 20 s), then SP-G, within 5 minutes of the mark. From the gate's closing to the window's close the soak starts no operation of its own (Task 12 step 7). The mark opens a window on every stream and on the server (Task 11, "The planned restart"), so the restart's own `api-down`, stalls and child exits file nothing. Expected in the next report: `restart-recovery` under 120 s, no `console-down` (the tab's next sample shows the rundown), and `openstreamer_event_feed_subscribers` back to its value before.
- [ ] **Step 3: End the tab** one hour after the restart: `touch "$SOAK/console/stop"`, then `docker wait osv2-console-soak-tab` → `0` within a minute: the spec looks for the stop file every 5 s and writes its last line, `stopped`, at which the judge stops judging the tab's silence (Task 11). Step 4 needs no hurry.
- [ ] **Step 4: Stop the load:** `systemctl --user stop osv2-soak`, then `"$SOAK/bin/ossoak" stop` → prints `0` containers left.
- [ ] **Step 4b: The verdict before the uninstall,** on the stopped run's whole ledger: `nice -n 19 "$SOAK/bin/ossoak" verdict -data "$SOAK" -stage before-uninstall` → exit 0: no reason, and nothing pending but the uninstall's three conditions. On exit 1, SP-H is not asked. The install is still there, so the tool is started again with Task 16 Step 5's line (a `resume`, which is a pause), and the tab with Step 1's line if a tab sample is what is missing; then the reasons decide as in Step 1b. A finding that the restart made (`restart-recovery`, `console-down`, a stream that did not come back) goes to Task 17's PATCH loop.
- [ ] **Step 5: SP-H**, the uninstall, its output saved to `$SOAK/uninstall.txt`.
- [ ] **Step 6: Verdict.** `nice -n 19 "$SOAK/bin/ossoak" verdict -data "$SOAK"` → `PASS`, exit 0. Step 4b judged the same ledger, so a FAIL here can come only from the uninstall's lines: `dvr-disk`, `webhook-file-size` or the uninstall's `secret`, each a finding of the server. The install is gone, so nothing can be extended or read again: a FAIL after the uninstall is a new run, on the PATCH that fixes the finding (Task 17's loop, with a fresh install by SP-A where it has SP-F2's upgrade). Give the user the verdict and the day reports, in Vietnamese.
- [ ] **Step 7: Clean up** after a PASS, as SP-H's answer allowed: `rm -f -- "${SOAK:?}/secrets.json" "${SOAK:?}/scan.list" "${SOAK:?}/openstreamer.yaml" "${SOAK:?}/mediamtx.yml" "${SOAK:?}/tls/key.pem" "${SOAK:?}/console-tab.json"`, and remove the SP-N line. The rest of `$SOAK` stays on the host as the evidence. Nothing of it is committed.

---

### Task 19: Promotion (M6r Task 18)

**Interfaces:**
- Consumes: Task 18's PASS for version V (`v2.0.0` or the PATCH), and the `run-start` mark's archive SHA-256.

- [ ] **Step 1: Precheck.**
  - `gh api repos/ntt0601zcoder/open-streamer/environments/github-pages/deployment-branch-policies --jq '.branch_policies[] | "\(.type) \(.name)"'` lists `tag v*`. If not, SP-J first.
  - Download V's `SHA256SUMS` again into a new scratch directory; its line for the linux-amd64 archive equals the SHA-256 that the soak's `run-start` mark recorded. V stays mutable until S10, so a changed asset stops the promotion and goes to the user.
- [ ] **Step 2: Run M6r Task 18 as that plan says,** with V in place of `v2.0.0`: S9 (the user promotes), `Promoted` green with `tag=V`, S10 (immutable releases), and its closing pull request marking the release done in the M7 row. When V is a PATCH, S9 and S10 are asked, not taken as pre-approved, and S10's text says that the earlier candidates stay mutable.
- [ ] **Step 3: Check.** `gh release view V -R ntt0601zcoder/open-streamer --json isPrerelease,isLatest` gives `false` and `true`. `https://ntt0601zcoder.github.io/open-streamer/latest/` serves V's docs.

---

### Task 20: Retire `rebuild`, and close M7

**Files:**
- Modify: `.github/workflows/ci.yml` (`pull_request: branches: [main]`), `internal/release/workflow_test.go` (`TestCIStillRunsOnPullRequests`), `docs/contribute/testing-and-ci.md` (line "into `main` or `rebuild`"), `docs/contribute/release.md` ("into `main` and `rebuild`"; and its opening two lines, "This procedure applies once pull request #53 has merged v2 into `main` …" and "Until then `main` holds v1, and the repository has no `release` branch.", which are stale since that merge: dropped), `docs/REBUILD_PLAN.md` (M7 row done, with the soak's summary; the backlog's "A panic in one stream's goroutines" item gets the soak's evidence, such as "no panic in 7 days of V", and stays open)

- [ ] **Step 1: Tighten the existing test** `TestCIStillRunsOnPullRequests` in `internal/release/workflow_test.go` (today it asks only that the list holds `main`): `ci.yml`'s `on.pull_request.branches` is exactly `[main]`, and its comment says so. No new test: a second one would duplicate it.
- [ ] **Step 2: Run.** `go test -count=1 -run '^TestCIStillRunsOnPullRequests$' ./internal/release/` → FAIL, the list still holds `rebuild`.
- [ ] **Step 3: Edit** the files above. Then `grep -rn` for the branch name: `rebuild` remains only as the edit outcome, in REBUILD_PLAN's history, in the plans, and in `docs/contribute/design-history.md`'s prose "the rebuild plan" (the name of a document, not the branch).
- [ ] **Step 4: Gate.** `go test -race -count=1 ./internal/release/ ./docs/ && make test-pinned` → PASS.
- [ ] **Step 5: Commit** `ci: pull requests into main only; rebuild is retired (M7)`, open the pull request into `main`, and merge it when green.
- [ ] **Step 6: Stop points.**
  - Check `gh pr list -R ntt0601zcoder/open-streamer --base rebuild --state open` → empty, and that the console's `e2e` job names `main`: its PR #7 merged, which is M6r Task 16 Step 3.
  - SP-K, with M6c's commands. Read the policies back.
  - SP-L: `git push origin --delete rebuild`, only on the user's yes.
  - SP-M: ask again about `.gitguardian.yaml`.
- [ ] **Step 7: SP-S, the build comes back (D24).** Ask the user, in Vietnamese, how the promoted build V is installed on this host again: as the user service the preview was, by the docs' root install, or not at all. For the user service (no root): download V's linux-amd64 archive and `SHA256SUMS` (an in-plan download), check them, unpack under the user's home, write a new config with loopback listeners on ports outside the test suite's fixed ones (the preview's RTMP port, 19350, was one of them) and a new password file of mode 0600, and enable a user unit; then tell the user where the password file is, never what it holds. For the root install: the user runs the steps of `docs/getting-started/install.md` and `docs/how-to/run-as-a-service.md` that need `sudo`. Nothing of either is committed.
- [ ] **Step 8:** Tell the user, in Vietnamese, that M7 is done.

---

## Open questions for the user

Each has the default the plan is written on, and its cost if wrong.

1. **Q1. Soak `v2.0.0` exactly, or a PATCH first?** *Default:* `v2.0.0`, unless Task 5 or the rehearsal (15b) finds an S1 or S2 product defect (D15). *Cost if wrong:* a known defect soaked for 7 days restarts the clock anyway.
2. **Q2. Withdraw a candidate that fails the soak?** *Default:* yes, with "Withdraw a candidate" (SP-F3). *Cost if wrong:* keeping it leaves a 404 in every later version menu.
3. **Q3. Homelab scrape (SP-C)?** *Default:* no. *Cost if wrong:* no Grafana panels. The reports hold every number, and saying yes later needs a re-install. A yes puts the API on the docker bridge address, which is not loopback: every container on the host's Docker networks reaches it, and a LAN host that routes to that address can too unless a firewall drops it, with Basic auth over plain HTTP.
4. **Q4. Linger (SP-D)?** *Default:* no. *Cost if wrong:* a logout pauses the soak and lengthens it.
5. **Q5. Suspend and power.** *Default:* the user keeps the laptop on AC power with suspend off for about 9 days (the rehearsal, day 0 and 8 days of soak and epilogue). Otherwise each sleep is a pause. *Cost if wrong:* many pauses lengthen the soak, and past the pause budget each needs a grade; a sleep at the wrong moment can split the 96 h uptime or the 27 h generations.
6. **Q6. NVENC during the soak.** *Default:* `abr-nv` holds 2 sessions for 7 days, and `make test-nvenc` waits. *Cost if wrong:* if the user needs the GPU, `abr-nv` falls (no fallback) and a finding follows. SP-B's answer can drop the row.
7. **Q7. Keep the soak install after the verdict?** *Default:* no, it is uninstalled and the secret files deleted (D17). *Cost if wrong:* a re-install for any later look.
8. **Q8. GitGuardian (SP-M).** *Default:* leave it, as today. *Cost if wrong:* every pull request keeps a red, non-required GitGuardian check.
9. **Q9. Laptop or another host (D1).** *Default:* the laptop. *Cost if wrong:* as D1.
10. **Q10. The freeze (D19).** *Default:* from day 0 to the verdict, only soak fixes change product code on `main`. *Cost if wrong:* other product work waits one to four weeks; without the freeze a PATCH would ship unsoaked changes.
11. **Q11. The note to other sessions (SP-N).** *Default:* yes, one line in the user's Claude memory index, removed at the end. *Cost if wrong:* another session may run a Docker test target or NVENC during the soak, starving it or taking a session, and the clock loses those minutes or stops.
12. **Q12. Harvest while fixing (D5).** *Default:* the load keeps running while a fix is prepared. *Cost if wrong:* stopping it at once frees the host for the fix's tests but loses the findings a second defect would show, which could cost another 8-day cycle.
13. **Q13. Who triggers the daily check (D8).** *Default:* a scheduled task in the controller session, every 12 h from T0; if the session ends, the user starts a new one with "continue the M7 soak". *Cost if wrong:* a check missed for a day leaves a reboot's downtime or a stopped clock unnoticed for up to 24 h, which costs time, not evidence.
14. **Q14. Log volume into the homelab log store (SP-A).** *Default:* `log.level: info`, expected well under 100 MB a day. *Cost if wrong:* if the log store cannot take it, `level: warn` hides the info lines the soak's `log-volume` and secret scan would read, so less is soaked.
15. **Q15. Control-plane churn cadence (D22).** *Default:* `config-put` and `reload` every 10 min, `session-kick` and `runtime-churn` every 15 min, `stream-churn` hourly, `asset-refresh` every 2 h. *Cost if wrong:* slower cadences hide a one-per-operation leak; faster ones add load and edit noise, and any other cadence needs the Timetable laid out again (D23).
16. **Q16. The short console tab test in every e2e run (Task 14).** *Default:* yes, about 30 s more per console e2e run, as a regression check of the tab. *Cost if wrong:* skipping it leaves the tab's code untested until Task 18.
17. **Q17. Reading the journal (SP-O).** *Default:* asked only if Task 16 Step 4's check prints `0`; then the user joins `systemd-journal` (or `adm`) for the soak and leaves it after. *Cost if wrong:* without it every hourly scan is blind, `scan-blind` fires every hour and the soak cannot pass; with it, the user's account reads every unit's journal until the group is removed.
18. **Q18. One suspend in the rehearsal (SP-P).** *Default:* yes, about 2 minutes, so the suspend path is seen before day 0: `drift-breaks`, `abr-nv`'s encoders, and what the capture windows, the players' `Jumps` and the probes show across it and after it. *Cost if wrong:* declining is free now, but if a suspend does raise `drift-breaks`, a jump or a conform violation, the first real suspend during the soak files an S2 that needs a grade or a PATCH, and a bound change is no longer allowed then.
19. **Q19. Foreign NVENC sessions mid-run (SP-B).** *Default:* wait, and grade what they cause `gpu-busy`; dropping `abr-nv` is a `-new-run` that restarts the 7 days. *Cost if wrong:* waiting while another user holds the GPU for days keeps `abr-nv` failing and each finding needs a grade; dropping it costs the days already counted and leaves NVENC unsoaked.
20. **Q20. A fixed timetable (D23).** *Default:* every operation at a fixed second of a fixed minute, so that `op-leak`'s two samples are clean: churn windows of 10 to 15 s, `conform-long` as two 120 s windows every 30 min (each row still about once in 6 h), the decode probes as two outputs every 15 min (each output about every 3 h). *Cost if wrong:* the soak's own operations no longer meet at random phases, so a defect that needs two of them within the same seconds is seen only when a hold shifts one. The other way, random phases, makes `op-leak` unusable: it would become a review bound, and a one-per-operation leak would show only through the 7-day growth bounds.
21. **Q21. A busy host before the start (SP-Q).** *Default:* preflight fails at 30 % host CPU busy over 60 s, and the controller asks what to stop. *Cost if wrong:* starting on a busy host makes starved minutes, which do not count, and findings that need a grade; the host's load average at review time was 2.0 to 2.9 on 8 CPUs. That was the `v2.0.0` preview, which SP-R removes first; after it the question should not come up, and preflight now also fails outright on another `openstreamer` or `ostranscoder` process and on a user unit file named `openstreamer*`.
22. **Q22. The preview goes before the rehearsal (SP-R, D24).** *Default:* yes, as the user decided on 2026-12-14; the controller runs the preview's own uninstall script on the user's yes at Task 15b Step 2b. It deletes for good the preview's config, recordings and password file. *Cost if wrong:* keeping it takes about 2 of 8 cores from the soak's budget, brings starved minutes and a calibration under a foreign load, and the unit returns at every login or reboot; removing it costs the user the preview for 10 days or more, and its config unless they copy it first.
23. **Q23. How the promoted build comes back (SP-S, D24).** *Default:* asked at Task 20 Step 7; with no preference given, the user service as the preview was (no root), on ports outside the test suite's fixed ones. *Cost if wrong:* the other choice, the docs' root install, is a `sudo` procedure the user runs and a system-wide install to keep up; the wrong one costs an uninstall and an install.
24. **Q24. The host's own upgrades during the soak (SP-A).** *Default:* asked at SP-A, with the advice to hold the Docker and NVIDIA driver packages for the soak's days (the user's own setting, undone after). Without a hold, the plan accepts what an upgrade causes and grades it: `source-fault` for the sources that a Docker restart ended, `gpu-busy` for what a driver upgrade does to `abr-nv`. *Cost if wrong:* without the hold, a Docker upgrade ends every source at once and starts their 27 h spans again, which can lengthen the run by more than a day, and a driver upgrade needs a reboot that ends the 96 h uptime's span; with the hold, the host goes without those updates for about 9 days.
25. **Q25. Captures across a pause (Soak design, "Pauses").** *Default:* a capture window or a decode probe whose span overlaps a pause or its recovery window is expected, as one over a planned window is; one that starts after the recovery is judged. *Cost if wrong:* a server that corrupts its output only across a suspend is then seen by the long-lived players (`pts-jump`, `stall`) and by the first windows after the recovery, not by the window that was in flight; judging that window instead would file the tool's own sleep as a `conform` S2 at every suspend.
26. **Q26. DVR playback across a hole is judged (the `dvr` row).** *Default:* on even hours the hourly read plays back the 10 minutes that hold the failover's hole, with the reader told to expect a time reset, and a violation there is a `conform` S2 that only a window open while it reads excuses. *Cost if wrong:* if a recording across a failover cannot be conform-clean by design, this files an S2 on the first even hour, and the rule (or the conform rule) has to change before `clock-start`; the rehearsal shows it first, where a `dvr` read meets a pass's failover or Step 5a's server kill (Task 15b Step 6). Reading only plain spans, as before, would leave playback across a hole unjudged for the whole soak.

## Self-review

- **Spec coverage.**
  - Every M7 item has a task: the soak plan and tooling (4, 4b, 6 to 15, 15b), the 7 days (16 to 18), promotion (19), v1's files (1: already gone), `rebuild` (20), the console follow-ups (3, 14), the backlog and the flakes (1, 5, 20).
  - The rows the hand-overs require are named rows: `docs` (M6c), `runtime-churn` and `template-rebuild` (M6.5), `console-tab` (M6b).
  - GitGuardian is SP-M. The REBUILD_PLAN gates "before M7 if the soak uses VLC" and "if it uses GStreamer" do not fire, since the soak uses neither (D9).
- **Types.** The names in the Interfaces blocks are used as written by later tasks: `soak.Record`, `Position`, `ScanLedger`, `ClockState`, `Roller`, `Plan`, `Guard.Add(secret, until)`, `Secrets.SourceArgs`, `MediaMTXConfig`, `load.Spec`, `control.Sources`, `control.Players`, `player.Target` (with the token's expiry), `player.ChurnOptions` over `soak.ChurnPolicy`, `Judge`, `Rejudge`, `FinalVerdict(j, u)`. Round 2 added `AppendMark`, `scanLines`, `GuardHit`, `Plan.GuardPaths`, `Spec.Detach` and `Spec.Hash`, `load.Reconcile`, `control.Clock`, `RehearseTimeline`, `Scheduler.LoadState`, `Players.Hold` and `Players.WrapIn`, `Client.Mint`'s token ID, `Session.TokenID`, `Events`' guard, `Deps.Skip` and `Deps.OnSetup`, and `ErrWatchdog`. Round 3 added `Guard.FindBody` (replacing `FindExcept`), `OpenLedger`'s `now`, `ScanLedger`'s returned `Position` (replacing `Ledger.OnWrite`), `RecoveryExcused`, `Row.Toggle`, `Finding.Why`, `Plan.VODSeconds` and `InitOptions.VODSeconds`, and the testdata of `internal/soak/testdata/api`; each is produced in the task that names it and consumed only later. `control.Orchestrate` (Task 12) is the one place that wires them, for `ossoak run`, Task 15 and Task 15b alike.
- **Review Focus.** Each of the seven lines names tests in the task that owns the code.
- **Round 6's holes.** I1 `TestJudgeChecks`, `TestJudgeDVRGap`, `TestJudgeDocsFirstRead`, `TestEveryBoundFiles` (Task 11), `TestHourlyChecks`' gap events (Task 12), and Task 15b Step 6's judged checks. I2 `TestPreflightHostBaseline`'s two `FAIL` lines, SP-R at Task 15b Step 2b, SP-S at Task 20 Step 7. Of the minors: `TestScaledSlotA` and assertion 2 of `TestSoakShort` (m1); `TestMonoPerProcess`, `TestGateHoldsRows`' old checkpoint and `TestClockResumePauses`' new process (m2); `TestTouched`, `TestChurnAvoidsOperations` and `TestJudgeWindowSpan` (m3); `TestTakeMetricsFirstAlone` and `TestClientLeavesNoConnection` (m4); `TestBurst`'s 30 agents and `TestUserAgents` (m6); `TestJudgePlannedRestartWindow`'s undelivered event and `TestMatcher` (m7); `TestOrchestrateAPIDownAtStart` (m8); `TestRuntimeReapRecorded` and `TestHourlyChecks`' `watermark` and `ReadOptions` (m9); `TestConformWindowsAtMostTwo`'s tie and look-ahead and `TestChildGrowthPerPID`'s renamed child (m10). m5 is text: D23's cost and the report. Round 6 added to the types `Touched`, `Event.Target`, `Window.Dur`, `Rollup.Name`, the event kinds `webhook` and `feed`, `control.Matcher`, `control.NewClient`, `player.PlayerAgent(row)` and `player.ChurnAgent()` as functions, and `Gate.Judged`'s `own`; each is produced in the task that names it and consumed only later (Task 4 before 8, 10, 11 and 12; Tasks 8, 10 and 11 before 12). No excused list changed in round 6.
- **Round 7's holes.** I1 `TestVerdictBeforeEpilogue` and `TestReportMissingConditions` (Task 11), `TestVerdictStages` and `TestStatusOnChange`'s conditions (Task 12), and Task 18 Steps 1b and 4b, which stand before the two steps that cannot be undone. I2 `TestConformWrapCoincident` and the restated `TestConformWindowsAtMostTwo` (Task 12), the report's wraps and windows per `WrapRows` row, and Task 17's check after the first wrap cycle. Of the minors: `TestTakeMinuteReads`, and `TestVerdictEvidencePerKind`'s minute rows, scans and short runs (m1, m13); `TestJudgeChildrenExtra`, and `TestTakeReadsEverything`'s `FDSize` and `Transcoder` (m2); `TestJudgeWindowSpan`'s `dvr` cases and `TestHourlyChecks`' two `from`s and its redirect (m3, m13); `TestTurnsFromWallClock` and `TestRehearsePass` (m4, m5); Task 15b Step 5a's kill of `abr-nv`'s child by its PID (m6); the pause cases of `TestJudgeWindowSpan` and `TestJudgeRebootWindow`, and Step 5b's reading list (m7); Task 17's PATCH step 6 and `TestTailConsole`'s late file (m8); `TestJudgeHeartbeatSparse` and `TestClockDone`'s suspended process (m9); `TestMatcher`'s replay and `TestHostBusyLeavesOutNice` (m13). m10, m11 and m12 are text: the Bounds table's webhook rows, SP-A with Q24 and Task 17's upgrade bullet, SP-C with D12 and Q3. Round 7 added to the types `Verdict.Pending`, `Conditions`, `EpilogueConditions`, `UninstallConditions`, `Stage`, `ParseStage` and `Verdict.Go`, `SparseBeats`, `Proc.FDSize`, `StreamState.Transcoder`, `Host.Pressure`, `Host.NTP` as a three-state value, `sample.Options.Now`, `ossoak verdict`'s `-stage`, and the bounds `children-extra` and `heartbeat-sparse`; each is produced in the task that names it and consumed only later (Task 4 before 7 and 11; Task 11 before 12). One excused list changed: `children-extra` joined `RecoveryExcused`, so `TestRecoveryExcused` counts 20, 19 and 18.
- **Round 5's holes.** I1 `TestTimetableQuietBeats`, `TestTimetableCoversRows`, `TestEndsAgree` (Task 4), `TestScheduleOpWindowsClear`, `TestScheduleStartsOnTheGrid` (Task 10), `TestJudgeOpLeak`'s dropped units (Task 11), `TestHeartbeatOnTheGrid` (Task 12), `TestUserAgents` (Task 8). Of the minors: `TestScanToolJournal`'s manager line and `TestJournalCursor`'s entry without `_COMM` (m1, m6), `TestJudgeRowSilentHeartbeatTime`'s skipped windows and `TestConformWindowsAtMostTwo` (m2), `TestSchedulerHoldsInRecovery`, `TestGateHoldsRows`, `TestJudgeRecovering` and `TestRecoveryExcused` (m3), `TestJudgePauseHidesNoCrash`'s new-boot case (m4), `TestTakeReadsEverything`'s children (m5), `TestConfigLock` (m7), Task 15b Step 5a (m9), `TestJudgeConsoleTabSilent`'s `stopped` line (m10), Task 15 Step 2's four-core run (m11), `TestBoundsHashChanges`' excused lists and `TestNoUnitNoJournal` (m12). Round 5 added to the types `Cadence`, `Timetable`, `PublisherRun`, `QuietBeat`, `EndsAgree`, the event kinds `hold` and `check`, `PauseBetween`, `Target.UserAgent`, `Options.Recovering`, `Scheduler.InFlight`, `Judge.Recovering` and `control.Gate`; each is produced in the task that names it and consumed only later (Tasks 4 and 4b before 8, 10 and 11; Tasks 10 and 11 before 12).
- **The timetable was simulated,** not only argued: a script over the Timetable's offsets, lengths and `Busy` times for 24 h gave every unit of the eight judged rows two agreeing quiet beats, in both pairings of the toggle rows, with a smallest margin of 4 s (a churn window's inferred session, at its longest, before the next quiet beat). `TestTimetableQuietBeats` is that script as a test. Round 6 moved no offset and lengthened no `Busy` time: the `watermark` check is one more read in the hourly checks' minute, and a `conform-long` reader now stops 5 s sooner. Round 7 moved none either: the second DVR read of 04:54 falls in the hourly checks' minute, whose beat (Q55) no unit ends on, and the `conform-wrap` windows of one wrap, now up to six at once, fall where they fall as the one did, the units they touch dropped.
- **Round 2's holes.** Each Important finding has a named test: I1 `TestNoWatermarkWithCopy`; I2 `TestRejudgeSpansResumes`, `TestLastRunStart`; I3 `TestClockResumePauses`, `TestAdoptMatchingContainer`, `TestSchedulerDerivesStateAtStart`; I4 `TestJudgePlannedRestartWindow`, `TestJudgeIgnoresPreClockStart`; I5 `TestScheduleOrder` at `Speed` 1, `TestRehearseRunsEveryRowOnce`, `TestSoakShort`'s literal lists; I6 `TestGuardPassesSoakVocabulary`, `TestRefusedHeartbeatIsSecretNotPause`; I7 `TestScanUsesEditorForConfig`; I8 `TestPlayerReportsWhileBlocked`, `TestJudgeWindowError`; I9 `TestJudgeOpLeak`; I10 `TestScanLedgerStreams` through `scanLines`.
- **Round 3's holes.** I1 `TestGuardPassesServerRedaction`, `TestGuardPassesAPIBodies`, `TestScanCleanServerFindsNothing`; I2 `TestLiveJudgeSeesForeignMarks`, `TestScanLedgerTails`, `TestJudgeCheckpointEqualsRejudge` with foreign marks; I3 `TestJudgeEpisodeSpanningClockStartCounts`, `TestVerdictEvidencePerKind`; I4 `TestJudgeDVRSize`'s three cases; I5 `TestJudgeRebootWindow`, `TestRecoveryExcused`. Of the minors: `TestJudgeOpLeak`'s toggle case, `TestRowsTable`'s empty-`Streams` rows, `TestSourcesFollowActiveStreams`, `TestHostRunnerMounts`, `TestClientSendsRequiredHeaders`, `TestLedgerDailyFiles`' midnight case, `TestAppendMarkOrder` and `TestJudgeRunStartResets`.
- **Round 4's holes.** I1 `TestJudgePauseHidesNoCrash`, `TestRecoveryExcused`'s `PauseExcused` cases; I2 `TestJudgeSessionsIgnoreForeignSessions`, `TestJudgeSessionsMissingPlayer`, `TestTakeReadsSessions`, `TestSessionOutput`; I3 `TestJudgeSampleBlind`, `TestVerdictProcBlindFails`, `TestClockDone`'s blind case. Of the minors: `TestScanMessageOnly`, `TestScanToolJournal`, `TestLogLinesGuarded`, `TestStatusOnChange`, `TestPreflightHostBaseline`, `TestJudgeConsoleTabSilent`, `TestJudgeOpLeak`'s refused-edit case, `TestOpEventsBracket`'s states, and `TestClientSendsRequiredHeaders`' media types. Round 4 added to the types `PauseExcused`, `PlayerSpec.SessionOutput`, `Sample.Sessions`, `Mark.PlanHash` and `Mark.SourceHeight`, `sample.Options.ToolUnit`, and the bound `sample-blind`; each is produced in the task that names it and consumed only later (Tasks 4 and 4b before 7, 10 and 11; Task 7 before 11 and 12).
- **Proportion.** The code blocks are signatures and the key tests' assertions. The only bodies are the root scripts' steps, which the docs fix, and the rules of the judge and the time check, which no signature determines.

## Resolutions

Review round 1 (`623cfc6`): every finding was adopted as proposed, with these notes. Task numbers 1 to 20 are kept, so the review's references still point at the right task.

- **C1** adopted: heartbeat `Sample` (Task 4, Task 7 `Take` never fails), pause only on a missing heartbeat, skew or boot (Task 4b), `api-down` (Bounds), `TestClockAPIDownIsNotPause`, `TestJudgeAPIDownS1`.
- **C2** adopted: `abr-churn` takes the rebuild; `abr-sw` fed over SRT as MPEG-TS; child growth per PID; the generation, PID and child spans in the pass conditions.
- **C3** adopted: `ScanLedger`, the incremental `Judge` with its checkpoint, rollups, `ossoak`'s own stats and `tool-rss`, `TestJudgeMemoryFlat` and `TestScanLedgerStreams`. The ledger became one file per day, so a streaming reader keeps write order (D20).
- **I1** adopted, with one change: MediaMTX takes a mounted `mediamtx.yml`, not `MTX_*` variables, since two canaries live in it and must not be on a command line, and its user list does not override well through the environment. `TestContainersListenOnLoopback` checks that file; `TestConfigListensOnLoopback` covers listening input URLs.
- **I2** adopted: `TimeCheck` in the players (TS, RTP, RTMP, `tfdt`, `S@t`), `pts-jump`, `conform-wrap`, and "each `WrapRows` row saw one wrap with no jump".
- **I3** adopted: `Proc.CPU`, `cpu-growth`, `child-cpu-growth`, the kept families, `hub-subscriber-growth`, `events-dropped`, `dvr-dropped`, `packager-errors`, the 5-minute snapshot.
- **I4** adopted: `dvr-disk` from the uninstall; `TailConsole` puts the tab into the ledger; the 1 s failover poll.
- **I5** adopted: starved minutes not counted, review bounds for pauses, starvation and the tool, an ungraded review fails the verdict, SP-N. Of "forbidden, or `--cpus 3`" the plan takes "forbidden": the Make targets have no CPU limit to pass.
- **I6** adopted: `layout-path`, the canaries, the uninstall's named scope, the journal check after the install and `Journal` in `run-start`, `scan-blind`. The input-header canary is `s-hls`'s `Authorization` header to MediaMTX.
- **I7** adopted: `install.sh` and `upgrade.sh` refuse unless `sessionCount` is 0 (`upgrade.sh` after stopping the unit, restoring the old build on refusal); the controller sees 2 before SP-G. The scripts read `plan.env`, written beside `plan.json` with the same values, since POSIX `sh` cannot parse JSON.
- **I8** adopted as Task 15b, with one change: it runs the downloaded archive's `openstreamer` and `ostranscoder`, the exact bytes the install copies, rather than a local `bin/openstreamer` and `make ostranscoder` bundle. `--entrypoint ffmpeg` is pinned in `TestDockerArgs`.
- **I9** adopted: `--log-driver none`, `-nostats -loglevel error`, the fixed names, the SP-A notice.
- **I10** adopted: findings are a cache and every report re-judges; `FindingID` from bound, row and hour; growth per process; `TestGrowthLeak` at 0.25 MiB/h; `trend-days` has S1 4 and its rule.
- **I11** adopted: `storm`, `flap`, the Churn options table, the 10-minute VOD file.
- **I12** adopted: `TestSoakShort` asserts a fixed list, `Speed` is defined in Task 10, D5's cost names the 8 days, D19 is the freeze with its diff check, and the load keeps harvesting while a fix is prepared.
- **M1** adopted (Tech Stack). **M2** adopted (`Orchestrate` runs `VODFile`; `Setup` ends with a reload). **M3** adopted. **M4** adopted (75 %, `token-expired`, `Guard.Add` with an expiry). **M5** adopted (`Warm`, the 429 retry).
- **M6** adopted: `--ipc=host`, the name `osv2-console-soak-tab`, CDP metrics, a stop file with at least 24 h.
- **M7** adopted (`$SOAK/bin`, `GOTOOLCHAIN`, `StartLimitIntervalSec` and `StartLimitBurst`). **M8** adopted as checks twice a day; a user timer is not used, since it needs linger or a persistent user unit (SP-D).
- **M9** adopted: `ossoak release` runs `-version` as the user; `install.sh` checks the SHA-256 and never runs a binary. **M10** adopted (Task 19 Step 1).
- **M11** adopted (`.testcoverage.yml` comment in Task 7, `metrics-parse`). **M12** adopted as the drop-in of D12, only with SP-C. **M13** adopted (`--cursor-file`). **M14** adopted (the `clock` row; "what is not soaked"). **M15** adopted. **M16** adopted (in `mediamtx.yml`; `RTPRTCP` 25003 reserved). **M17** adopted (Tasks 2 and 3).
- **M18** adopted, as part of SP-H's question and Task 18 Step 7. **M19** adopted (Task 15b Step 7, `BoundsHash`).
- **M20** adopted: the key tests are code, Tasks 10 and 11 say how to implement, and Task 4 is split into 4 (data) and 4b (ledger, guard, clock).

Review round 2 (`80d4136`): every finding was adopted as the reviewer proposed. Where the review offered a choice, the choice is named.

- **I1** adopted: `abr-sw` has `480p` and `360p` x264 and no copy rung (Streams table); D2's CPU budget is unchanged, since the two x264 rungs were already there. `TestNoWatermarkWithCopy` (Task 6) asserts that no stream or template with a watermark has a copy rendition.
- **I2** adopted with `MarkKind` `resume`: `run-start` only on the first run and with `-new-run`; `LastRunStart` and `Rejudge` read from the last `run-start`; resumes are pause boundaries and count toward `tool-restarts` (D20, Tasks 4, 4b, 11, 12); `TestRejudgeSpansResumes`.
- **I3** adopted: a `resume` always opens a pause span from the last heartbeat, with `reboot-recovery` after it (`TestClockResumePauses`); sources and MediaMTX run detached with a spec-hash label and are adopted (D21, Task 9's `Reconcile`, `TestAdoptMatchingContainer`); the scheduler reads its toggles back with `LoadState` (`TestSchedulerDerivesStateAtStart`).
- **I4** adopted: the `planned-restart` mark opens a window on every stream and the server, `api-down` included, closed by `restart-recovery` (Bounds, Task 11); the controller stops `osv2-soak` before SP-F2 (SP-F2, Task 17); findings before `clock-start` are calibration findings (D10); `TestJudgePlannedRestartWindow`, `TestJudgeIgnoresPreClockStart`. The calibration hour now asks for no S1 or S2 in its last 30 min and every earlier one explained.
- **I5** adopted: `TestScheduleOrder` at `Speed` 1 on a fake clock (`control.Clock`); `TestSoakShort` leaves `storm` and `flap` out (`Deps.Skip`, the review's second option), plants the stall on `s-rtp`, which no rehearse row names, after `clock-start`, and asserts literal row lists; `RehearseTimeline` computes the slots, the snapshot included, and `TestRehearseRunsEveryRowOnce` checks it against a written-out list. Capture windows are divided by `Speed` with a 10 s floor, so a short run sees a whole `conform-long` window.
- **I6** adopted: on `ErrGuard` the ledger writes a `guard` record and, for a sample, the heartbeat without `Metrics`, `Streams` and `Children`; the judge grades a `guard` record as `secret` S1; `authorization` is defined by header shapes, `Bearer` tokens and `key=value` pairs with a non-mask value; `TestGuardPassesSoakVocabulary`, `TestRefusedHeartbeatIsSecretNotPause`.
- **I7** adopted: `sample.Options.Editor` reads `/api/v1/config` only; every fake API enforces `api.Routes()`'s roles; `TestScanUsesEditorForConfig`.
- **I8** adopted: players report from a ticker over atomic counters; every read has a deadline of at most 15 s; output rows have a 10 s cadence for `row-silent`, judged in heartbeat time; bound `window-error` (S2 2, S1 6); `TestPlayerReportsWhileBlocked`, `TestJudgeWindowError`.
- **I9** adopted, with the optional rule: the new cadences (D22, Rows), the report's smallest detectable per-operation leak, and the `op-leak` bound on the median settled delta over 100 or more operations (`TestJudgeOpLeak`).
- **I10** adopted: `scanLines` is the reader seam; `TestScanLedgerStreams` uses 2 000 lines of 18 KB and one 4 MiB line from a generator, with the heap checked flat.
- **m1** adopted: bound `cpu` (server plus children, hourly mean, S2 3 and S1 4.5 cores) and D11's attribution (`TestClockStarvedBySoakCounts`, `TestJudgeCPU`). **m2** adopted: "Holding near a wrap" (Task 10, `TestSchedulerHoldsNearWrap`), `storm` included. **m3** adopted: "Other timestamp boundaries" in the pass conditions, `Progress.Beyond24`, `TestRTMPBeyond24`.
- **m4** adopted: `session-kick` uses a churn session of `abr-sw` with its own token ID and checks `out-abr-sw` meanwhile (`TestSessionKickOwnToken`). **m5** adopted (D19's pathspec). **m6** adopted: a home path inside a layout path is `layout-path`, and `Plan.GuardPaths` includes the release directory.
- **m7** adopted: `SOAK_DEVIATIONS` lists the six allowed deviations; `count_matches` handles grep's exit 1; the zero case is tested. **m8** adopted: two capture slots (`TestConformWindowsAtMostTwo`). **m9** adopted: D8's scheduled task, `status.txt`, and Task 16 Step 8.
- **m10** adopted (Global Constraints, Task 4's `helpers_test.go`). **m11** adopted as "`make cover && make covercheck` after each wave" rather than raising each package to 90 %. **m12** adopted: `LogSuppressed` and the SP-A notice. **m13** adopted (`Events` takes the guard, `TestEventsGuarded`).
- **m14** adopted: `ossoak release` unpacks into `$DATA/release` and refuses unsafe entries (`TestReleaseRefusesUnsafeEntries`). **m15** adopted: the tab records failures as `ok: false` and fails only after the stop file; the short test reads the harness's `OSC_E2E_*` keys, since `e2e-local.sh` passes no other variable into the container. **m16** adopted (`ErrWatchdog`, exit 3, `TestWatchdogExits`).
- **m17** adopted (Global Constraints names `osv2-console-soak-tab`; Task 16 Step 2 defines `$SOAK`). **m18** adopted (`child-thread-growth`; child FDs listed as not soaked). **m19** adopted (19359). **m20** adopted (`dvr-size`'s measured byte rate, `TestJudgeDVRSize`).

Review round 3 (`2f332cd`): every finding was adopted as the reviewer proposed; none contradicts a binding rule or a default.

- **I1** adopted: a value equal to `redact.Mask` (`xxxxx`) is masked; the `authorization` shapes are header lines, `Bearer` tokens and URL query pairs, never JSON or YAML keys; API bodies and `/metrics` go through `Guard.FindBody` (known secrets, hashes, PEM blocks, paths); `TestGuardPassesServerRedaction`, `TestGuardPassesAPIBodies`; `TestGuardRefusesKnownSecrets` now pins the server's mask. The journal, SSE data, webhook bodies and the soak's own lines keep `Find`, so a URL query pair in clear in a log line is still found.
- **I2** adopted: `Ledger.OnWrite` is gone; the live judge tails the ledger with `ScanLedger` from its `Position` every `SampleEvery`, and the checkpoint holds that offset (D20, Task 12 step 3); `TestLiveJudgeSeesForeignMarks`, `TestScanLedgerTails`, and foreign marks in `TestJudgeCheckpointEqualsRejudge`.
- **I3** adopted: episodes close at `clock-start` and a condition still present re-opens as a counted finding (a `.cal` suffix keeps the two IDs apart within one hour); an aggregate finding starts at the record that graded it; evidence is defined per row kind, an input row's 95 % mirroring the output row's (D10, Task 11); `TestJudgeEpisodeSpanningClockStartCounts`, `TestVerdictEvidencePerKind`. Feature rows, which the review did not name, get "a record their rule reads in every counted day".
- **I4** adopted: expected bytes are (retention × 3600 s + the 3600 s chunk span) × the measured rate, for `dvr-size` and `dvr-disk`, the chunk span and R-DV14's grace named in the bound's text; `TestJudgeDVRSize` has the 720 MB, 900 MB and sawtooth cases.
- **I5** adopted: every pause end, a `resume` included, opens a recovery window that excuses `soak.RecoveryExcused` until `reboot-recovery` closes it (at most 900 s); `switch` and `failback` joined the list, for the planned restart too, since a failover in progress can straddle either; `TestJudgeRebootWindow`.
- **m1** adopted: `freeze-base` at each `clock-start`, the tag-to-T0 diff reviewed once at Task 16 Step 7 (D19, Task 17).
- **m2** adopted: toggle rows are judged on pairs, from 50 pairs (a 100-pair floor would leave every hourly toggle unjudged in 7 days); idempotent rows per operation (`Row.Toggle`, `TestJudgeOpLeak`).
- **m3** adopted: `storm`, `config-put` and `reload` have empty `Streams`; `storm` takes every active stream's lock at run time; `config-put` and `reload` open no window, asserted in `TestScheduleOrder`.
- **m4** adopted: ffmpeg specs mount at identical paths and `Host` refuses others; `Sources` follow the active streams; `VODFile` runs on either runner; `InitOptions.VODSeconds` (30 in Task 15).
- **m5** adopted (`-e HOME=/tmp`, Task 18 Step 1, and in the Node runs of Tasks 3 and 14).
- **m6** adopted: the rehearsal uses Task 16 Step 5's properties and kills the tool once to see a `resume` and adoption.
- **m7** adopted: `X-Requested-By`, `If-Match` and the YAML media type are named in `Client`, enforced by Task 10's fake (reused by Task 12), `TestClientSendsRequiredHeaders`.
- **m8** adopted: the day file follows the write's wall time (`OpenLedger`'s `now`, `TestLedgerDailyFiles`).
- **m9** adopted: the check reads any `_COMM=openstreamer` entry, in Task 16 Step 4 and in `Orchestrate`'s `Journal`; the group change is the new stop point SP-O.
- **m10** adopted: `Finding.Why`; assertion 3 of `TestSoakShort` leaves out `Why` `starved`.
- **m11** adopted: Tasks 3, 5 and 14 run their images by digest.
- **m12** adopted: `AppendMark` writes the day file first and the index second; `LastRunStart` verifies the line at the indexed position; the judge resets at every `run-start`, so a lost index line is harmless (`TestAppendMarkOrder`, `TestJudgeRunStartResets`).

Review round 4 (`be9f1bf`): every finding was adopted as the reviewer proposed; none contradicts a binding rule or a default.

- **I1** adopted: `soak.PauseExcused(sameBoot)` is `RecoveryExcused` without `server-restart`, and without `transcoder-exit` on the same boot; the judge compares `(Boot, Server.Start, NRestarts)` and the increase of `openstreamer_transcoder_exits_total` across each pause (D8, Bounds `reboot-recovery`, "Pauses", Task 11 "Pauses" and "Restarts"); `TestJudgePauseHidesNoCrash`.
- **I2** adopted: the rule "Sessions and metrics" in Task 11, (a) players ⊆ play sessions (`out-push` excluded) as `session-mismatch`, (b) route = `openstreamer_stream_sessions` per stream and output and (c) `stream_up` and `stream_active_input` against the status as `metric-mismatch`, judged only past the bound and outside planned and recovery windows. To read it: `Sample.Sessions` (the play sessions of `GET /api/v1/sessions`, each heartbeat), `openstreamer_stream_sessions` among the kept series, `PlayerSpec.SessionOutput`, and the `sessions` row on the heartbeat's cadence (split from `auth`); `TestJudgeSessionsIgnoreForeignSessions`, `TestJudgeSessionsMissingPlayer`.
- **I3** adopted: measure-row evidence needs the fields actually read in 95 % of counted hours and the last one (an hour counts at 90 % of its heartbeats), per row as listed in Task 11; the uptime counts only samples with `ProcErr` empty and `Start` > 0, and the verdict needs the ≥ 96 h process's growth computed; bound `sample-blind` (S2 10 min); `TestVerdictProcBlindFails`, `TestJudgeSampleBlind`. The journal's read is part of the `heartbeat` row's evidence, since no row of its own reads it.
- **m1** adopted: `Find` runs over the decoded `MESSAGE` only; the fixture is a real entry with `_CMDLINE`, `_EXE` and `_SYSTEMD_CGROUP` and the server's error texts. The header shape now names only `Authorization` and `Proxy-Authorization`: with `redact.SecretName` names, `token: expired` at the start of a JSON string value matched; every other header value the soak sets is a known secret or canary.
- **m2** adopted: `status.txt` on every change, at most once per `SampleEvery`; the checkpoint hourly and at shutdown (`TestStatusOnChange`).
- **m3** adopted with the precedence: `Why` takes `source-exit` before `starved` before `review-bound`; assertion 3 of `TestSoakShort` names it.
- **m4** adopted: without `OS_TRANSCODER`, `s-tpl` is left out too, and `play-s-tpl` and `template-rebuild` moved to `shortRowsABR`.
- **m5** adopted: the media type of each write is named in `Client` and enforced by the fake.
- **m6** adopted: toggle `op` events record the state they start from and leave; a unit runs from A back to A. Also noted in D22: `edit-timeout`, `asset-refresh` and `edit-rebuild` stay under the 50-unit floor in 7 days, so they are listed, not judged by `op-leak` (already true of pairs).
- **m7** adopted: `console-tab` has a 10 min cadence for `row-silent` from its first sample, its evidence needs 24 h of `OK` samples and one after the planned restart, and Task 17's pause steps restart the tab (`TestJudgeConsoleTabSilent`).
- **m8** adopted: SP-B mid-run defaults to waiting with `gpu-busy` grades; dropping `abr-nv` is the stream's deletion, `plan.json`'s `Streams` and a `-new-run` (Q19).
- **m9** adopted with both: `Mark.PlanHash` and `Mark.SourceHeight` on every `run-start` and `resume`.
- **m10** adopted: Task 3 stages before `npm run ci`.
- **m11** adopted: preflight's 60 s host baseline (FAIL at 30 %), a `warn` for other `openstreamer` or `ostranscoder` processes, and the calibration hour's host busy under 85 % (`TestPreflightHostBaseline`).
- **m12** adopted: `ossoak`'s log lines go through `Guard.Check`, and `Scan` reads the tool unit's journal (`sample.Options.ToolUnit`; `TestLogLinesGuarded`, `TestScanToolJournal`).
- **m13** adopted as Task 15b Step 5b, stop point SP-P, which the user may decline (Q18).
- **m14** adopted: both webhook targets have `events: ["*", "session.*"]` and no `streams`, the SSE asks for `types=*,session.*` (the session events are opt-in, so `*` alone would leave them out), and `ConfigText` leaves `server.transcoder.binary` unset.
- **m15** adopted: `no_input` and `backoff` in `TestJudgeRebootWindow`; Task 20 tightens `TestCIStillRunsOnPullRequests` instead of adding `TestCITriggers`; the grep allows `design-history.md`'s "the rebuild plan"; `report` and `verdict` run under `nice -n 19`.

Review round 5 (`720af42`): every finding was adopted; none contradicts a binding rule or a default. Where the review gave an example or a choice, what was taken is named.

- **I1** adopted with (a), (b) and (c), not the fallback. (a) is Task 11's "A unit is valid" with `soak.EndsAgree`, dropped units listed by reason. (c) is `TestScheduleOpWindowsClear` (Task 10) and the extended `TestJudgeOpLeak`. (b) goes further than the review's example offsets, because the example leaves two causes in place. First, the server keeps an inferred HLS or DASH session for its idle timeout of 30 s after a churn window's last request (`internal/sessions`), and a heartbeat with a free phase reads within 10 s of an operation: with churn windows at second :30, most units would still have another churn session at each end and be dropped. Second, a 48-minute block of `conform-long` and a 10-minute row against a 15-minute one each drop a fixed share. So D23 fixes the phase of everything: the heartbeat on the wall clock's 10 s grid, `op-leak` reading only the quiet beat at second :20, every operation at second :30, churn windows at second :25 for 10 to 15 s, `conform-long` as two windows every 30 min and the probes as two outputs every 15 min, a publisher's run of 4 min, and the Timetable of the Soak design, whose offsets differ from the review's (`session-kick` at :09:30, the edits at :13:30 and :27:30, `template-rebuild` at :57:30, `stream-churn` at :37:30). A simulation of it gives every unit two agreeing beats; `TestTimetableQuietBeats` is that check, and `TestUserAgents` pins that a churn window opens a session of its own, which the rule's `Sessions` comparison then sees. Cadences are unchanged except those two rows' shape (Q20).
- **m1** adopted: `--description` on the three `systemd-run` lines; the tool-journal scan reads `_TRANSPORT=stdout` entries only; the manager's line in `TestScanToolJournal`.
- **m2** adopted with the first option: a skipped churn window writes an `op` event with `Got` `skipped`, a record of the row and no evidence (`TestConformWindowsAtMostTwo`, `TestJudgeRowSilentHeartbeatTime`). With `conform-long` no longer a block, at most five windows in a row are skipped.
- **m3** adopted: the recovery gate (`control.Gate`, `Options.Recovering`, `Judge.Recovering`, `soak.PauseBetween`), under which the Scheduler's and Orchestrate's rows start nothing and record a `hold`; `edit-outcome`, `scan-blind` and `sample-blind` joined `RecoveryExcused` (19, 18 and 17 in `TestRecoveryExcused`). Task 18 Step 2 waits for `status.txt` to show the gate closed before SP-G.
- **m4** adopted: `NRestarts` above 0 in the first readable heartbeat of a new boot is `server-restart` S1 (Bounds, "Pauses", Task 11 "Restarts", `TestJudgePauseHidesNoCrash`).
- **m5** adopted with the first option: children are found by their parent PID and `comm`, so the thumbnail-only child is sampled (named `thumbnailer`) and judged per PID like any other, and children are sampled while the API is down too; PID 0 is never read.
- **m6** adopted: `_TRANSPORT=stdout` in the heartbeat's read, the scan, `Orchestrate`'s journal check and Task 16 Step 4's command.
- **m7** adopted with the first option, the config lock over every write that changes the config text. `PutConfig` does not also retry a 412: with the lock held, a 412 means a writer that is not the soak, which should stay a finding (`TestConfigLock`).
- **m8** adopted as stop point SP-Q (Tasks 15b Step 3 and 16 Step 3, Q21).
- **m9** adopted: the rehearsal's server runs with `Restart=always` and `RestartSec=5`; Step 5a kills it once and one transcoder child once; Step 5b also reads `abr-nv`'s exits, refusals and sessions after the suspend. The rehearsal is 45 minutes or more for that.
- **m10** adopted: the spec looks for the stop file every 5 s and writes a last line with `err` `stopped`, at which the judge ends the tab's silence judgment (Tasks 14, 10, 11 and 18 Step 3).
- **m11** adopted (Task 15 Step 2's `taskset -c 0-3` run, and what to do if it fails).
- **m12** adopted: (a) both hand edits of `plan.json` are named, each at the other's place; (b) with the first option, the excused lists are part of `BoundsHash`, so D18's rule covers them and Step 5b's wording is true; (c) Task 20 drops `release.md`'s stale opening; (d) "What the docs test reads" in Task 12; (e) Task 7 and Task 15; (f) the Bounds table and Task 11 say per player row, per stream and output, per stream.
- **Found while writing the Timetable, not in the review:** no task ran the hourly checks of the feature rows (`thumbnail`, `dvr`, `auth`, `play-token`'s refused play). Task 12 now does (`checks.go`, the event kind `check`, `TestHourlyChecks`), at :54:40.

Review round 6 (`6691046`): every finding was adopted as the reviewer proposed; none contradicts a binding rule or a default. Where a fix as proposed left a hole, what was added is named.

- **I1** adopted with all three parts. (1) `checks.go` records and judges nothing: each gap of the route is its own `check` event with its start and its length. (2) Task 11 has the rule "Checks and probes", with the seven cases as proposed; a `dvr-gap` finding starts at the gap's start, so an upgrade's gap is a calibration finding, and the judge keeps 4 h of windows and pauses for the overlap test. (3) `TestJudgeChecks`, `TestJudgeDVRGap`, `TestJudgeDocsFirstRead` and the table-driven `TestEveryBoundFiles`. Added, because that table needs a rule for every ID: the rule "The rest of the table", which says how each bound that no other rule named is read. Writing it showed two records that no task defined: the probe's event (now `Event.Target` and the lines as `Value`) and what `webhook-missing` and `webhook-signature` are filed from. The feed and the deliveries are now matched in the tool by event ID (`control.Matcher`), so the ledger still holds no ID, and a missing event is one `webhook` event with the event's own time.
- **I2** adopted with all four parts: SP-R before the rehearsal's preflight (Task 15b Step 2b), asked in Vietnamese; preflight's line for other `openstreamer` and `ostranscoder` processes is `FAIL`; SP-S at Task 20 Step 7; the plan names the unit `openstreamer-preview.service` and no path of it. Added: preflight also fails on a user unit file named `openstreamer*`, since a stopped but enabled unit starts at the next login or reboot, which the process check cannot see; and the decision is recorded as D24 with Q22 and Q23, and as a Global Constraint.
- **m1** adopted, and stricter than proposed: a cadence of 3 floored windows alone leaves the scaled offsets of slot A's three entries inside one another's windows (0.1 s, 3.9 s and 4.4 s at `Speed` 240), so every `conform-long` window would still be skipped. With `Speed` above 1 each entry runs every 6 floored windows at its own third of that cycle (`TestScaledSlotA`). A `conform-long` window that finds slot A held is skipped and recorded; so that this never happens at `Speed` 1, its reader captures 115 s of the 120 s. Assertion 2 of `TestSoakShort` asks for one real window of each kind.
- **m2** adopted: `start` is one `time.Now()` per process, `Mono` is never compared across a start mark (Tasks 4, 4b, 7, 12), and the gate opens only once the judge has read this process's start mark (`Gate.Judged`'s `own`); the old-checkpoint case is in `TestGateHoldsRows`.
- **m3** adopted: `Window.Dur`, the span-overlap rule (Task 11, "Planned windows"), and `soak.Touched`, from which the churn row is drawn. The draw is over the window's span, which at `Speed` 1 is the review's "that minute".
- **m4** adopted: `/metrics` first and alone, a transport with 8 idle connections per host, the order pinned by `TestTakeMetricsFirstAlone`; a read's timeout is 3.5 s, so the two stages still end within 8 s. Added, from the same cause: an idle connection that a control client or an hourly check left would be at a unit's after-beat only, so those clients close theirs with each request (`NewClient`, `TestClientLeavesNoConnection`).
- **m5** adopted with the first option: D23's cost and the report's text say it.
- **m6** adopted: `PlayerAgent(row)` and `ChurnAgent()`, one User-Agent per client, 30 distinct ones pinned in `TestBurst`.
- **m7** adopted: the planned restart takes the pause's rule for `webhook-missing` and `webhook-dropped`, by the event's own time (`TestJudgePlannedRestartWindow`).
- **m8** adopted: an unreachable API is not a refusal (`TestOrchestrateAPIDownAtStart`).
- **m9** adopted: `watermark` is an hourly check of its own (no `watermark:` error in the status; the text is never recorded), in the Timetable and in the feature rows' evidence; a `runtime-churn` end event carries the seconds to the reap; the `dvr` read has `Once` and `TimeResets`, and its `Window` spans the recording it read. The `play-token` evidence no longer asks for a record of a mint, which no task wrote: it reads the refused play and `out-abr-sw`'s evidence.
- **m10** adopted: `conform-long` takes slot A at :15:25 and :45:25; Task 15b Step 6's exception follows "every active row with evidence"; a child's rollups are keyed by PID with its name beside them; a `conform-long` turn looks ahead in the Timetable, and a row whose window still ended across a planned window gets its turn again (both of the review's options, since a held operation is not in the Timetable).

Review round 7 (`14d2ad6`): every finding was adopted as the reviewer proposed; none contradicts a binding rule or a default. Where the review left a choice or a decision to the plan, what was taken is named.

- **I1** adopted with all five parts. (1) Task 18 Step 1b runs `ossoak verdict -stage before-restart` before the planned restart, and the restart waits for its exit 0. (2) Step 4b runs `-stage before-uninstall` before SP-H, on the stopped run's whole ledger, so the final verdict can differ from it only by the uninstall's lines. (3) `Verdict.Pending` holds the five conditions of `soak.EpilogueConditions()` and nothing else (`TestVerdictBeforeEpilogue`); `Verdict.Go` and the flag `-stage` make each check one exit code (`TestVerdictStages`). (4) `status.txt` and every report list the missing conditions by ID, with the earliest time for each span (`TestReportMissingConditions`). (5) Step 6 says that a FAIL after the uninstall is a new run. Added: conditions have fixed IDs (`soak.Conditions()`), and the evidence of `planned-restart` and `console-tab` became the conditions `planned-restart`, `tab-day` and `tab-after-restart`, since a row's evidence could not say which half only the epilogue adds.
- **I2** adopted with all five parts: slot B holds one capture per due `WrapRows` row; "at most two" is restated in Review Focus 5, the Rows table and `TestConformWindowsAtMostTwo`; a due row that cannot run records a skipped `op` event with its `Target`; `TestConformWrapCoincident`; the report's wraps seen and windows passed, failed and skipped per row. Added: a `conform-wrap` window never waits at a closed gate (the wrap does not wait), and Task 17's check after the first wrap cycle, while five are left.
- **m1** adopted: an hour counts by the row's own cadence (54 of 60 for `gpu` and `clock`), `Host.NTP` has an unread state, and both cases are in `TestVerdictEvidencePerKind`. Added, from the same rule: `snapshot` counts 10 of 12, and `secret-scan` is counted by the day, because an hourly read that a hold moves by minutes falls into the next counted hour.
- **m2** adopted with the option: the bound `children-extra` (S2 1, S1 3, over 2 min), in `RecoveryExcused` like the other rules that are judged outside both windows (20, 19 and 18 in `TestRecoveryExcused`), and `FDSize` per child, sampled and reported with no bound.
- **m3** adopted: the `dvr` `Window` has the span of the read and is excused only by a window open while it reads; even hours read from 42 min back. Added: the check of 04:54 makes both reads, so the read across the daily flap, which is an even hour's, is kept (Q26).
- **m4** adopted: both turns come from the wall clock; the rehearse pass probes every output; Step 7 states the number of outputs. Added: the `conform-long` turn also shifts by one slot per UTC day, since a day's 96 slots are a multiple of 24 and a row would otherwise meet the same minutes of the same hours every day; rows passed over wait in a queue of the process.
- **m5** adopted: with `-rehearse` the `docs` check runs twice in a row, and the criterion asks for one judged check per server process, by the rehearse passes. For the second server process to get a pass, Step 5a's order changed: the server at minute 25, `abr-nv`'s child at minute 30, the tool at minute 35, whose restart runs the second pass. The rehearsal is 60 to 100 minutes for that.
- **m6** adopted: the kill is of `abr-nv`'s child, by the PID in the report's child table (reading the status with `curl` would put a password on a command line), with the four expectations as proposed; "not soaked" says that the NVENC reopen is seen only there.
- **m7** adopted. Step 5b reads the windows' `Rules`, the players' `Jumps` and the probes. The decision the review asks for is taken now, since bounds freeze at `clock-start`: a `Window` or a probe whose span overlaps a pause or its recovery window is expected (Task 11 "Planned windows", `TestJudgeWindowSpan`, `TestJudgeRebootWindow`, Q25). The first window after the recovery is judged, and what Step 5b shows of it is decided before day 0.
- **m8** adopted: PATCH step 6 stops the tab and moves `$SOAK/console` aside; the download uses `--clobber` (the review's second option, which keeps `install.sh`'s archive path as it is). Added: `TailConsole` waits for a file that does not exist yet, and Task 18 Step 1 makes the directory, which Docker would otherwise make as root.
- **m9** adopted: the review bound `heartbeat-sparse` (a whole counted hour under 324 heartbeats), and `LongestUptime`, like every span of the pass conditions, is summed in heartbeat time (`TestClockDone`). `row-silent` no longer names the `heartbeat` row.
- **m10** adopted: the Bounds table's two webhook rows say what the rule and `TestJudgePlannedRestartWindow` say.
- **m11** adopted: SP-A asks for a hold of the Docker and NVIDIA driver upgrades, or accepts them; Task 17 grades them `source-fault` (from `Why` `source-exit`) and `gpu-busy` (Q24, D1's cost).
- **m12** adopted: SP-C's question and Q3 state the exposure; D12's "nothing is reachable from the LAN" is the default's.
- **m13** adopted, each nit. Short runs: a counted hour is a block of counted time, a partial last one scales its counts, and a last day under 2 hours joins the day before. DVR `from` is Unix seconds, and a 302 is followed (Task 12). The matcher times its 120 s from when an event was fed and keeps the last 1024 delivered IDs, four times the feed's replay ring, rather than 10 minutes of them: a cut longer than that would still replay delivered events. `Host.CPUBusy` leaves out the `nice` column, and the CPU pressure is sampled and reported beside the starved minutes; the starved rule itself keeps its two thresholds. A planned or a recovery window open at an hour's end counts as running for an input row.
