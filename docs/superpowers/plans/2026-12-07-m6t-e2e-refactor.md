# M6t: End-to-End Test Refactor Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Regroup `internal/e2e` from one file per plan part (`m1_test.go` … `m64_test.go`) into files named by feature or protocol, drop every milestone prefix from Test and helper names, and prove that no check was lost.

**Architecture:** A throwaway stdlib-only tool (`tools/e2etool`, its own Go module, deleted in the last task) applies one committed map, `2026-12-07-m6t-e2e-map.tsv` (every top-level unit: old file, old name, new file, new name), and audits the result against the base commit token by token. The whole package is renamed first in one atomic task, then the shared helpers move to `helpers_<area>_test.go`, then the feature files move in waves of up to three tasks that own disjoint files. Code never changes: only identifiers named in the map, Test names inside string literals, comments, import blocks and file placement do.

**Tech Stack:** Go 1.26.11 standard library (`go/ast`, `go/parser`, `go/scanner`, `go/format`), testify (already a dependency) for the naming guard, golangci-lint v2.14.0 (gofumpt, godot, exhaustive), `scripts/test-ci-peers.sh` with `osv2-ci-peers:m4a` for the before/after runs.

**Spec:** `docs/REBUILD_PLAN.md`, the M6t row (line 951), which is the authority; the M6b hand-over (`docs/REBUILD_PLAN.md`, "What M6t, M6c and M7 start from", about line 3061); the user's ruling of 2026-12-06/07 (files named by feature or protocol, never by milestone; Test and helper names lose their milestone prefixes; every assertion kept, no lost coverage).

**Base:** the `rebuild` branch after M6b closes (M6b's final review may still touch `internal/e2e/console_test.go`). Cut the M6t branch from that commit; Task 1 records it in `tools/e2etool/BASE`. The map was generated from `rebuild` at 5915247; Task 1 checks it against the real base.

## Global Constraints

- Ports in tests: `127.0.0.1:0` only. Never 554, 1935 or 8554. (M6t adds no listener; the moved code keeps its own.)
- No new dependency: `go.mod` and `go.sum` unchanged. `tools/e2etool` is its own module with no `require`.
- `go build ./... && go vet ./...` stay green after every task, also with `GOTOOLCHAIN=go1.26.11`.
- e2e files are named by feature or protocol, never by milestone. Test and helper names lose their milestone prefixes. Every assertion is kept (the set of checks before and after is listed and compared).
- Coverage of `internal/e2e` and the packages it exercises is not lower; CI time is not higher.
- Opt-in gates keep their env vars: `OS_NVENC`, `OS_REQUIRE_NVENC`, `OS_NVENC_SHARED`, `OS_NVENC_FFMPEG`, `OS_NVENC_MEDIA`, `OS_MEDIAMTX_RTMP`, `OS_MEDIAMTX_RTSP`, `OS_MEDIAMTX_PULL`, `OS_REQUIRE_MEDIAMTX`, `OS_REQUIRE_PEERS`, `OS_FFMPEG8`, `OS_FFMPEG8_ON_HOST`, `OS_PEER_LIMITS`, `OS_TRANSCODE_E2E_ARM`, `OS_TRANSCODER`, `OS_CONSOLE_SMOKE`, `OS_CONSOLE_SMOKE_SITE`.
- `internal/e2e/console_test.go`, `autopublish_test.go`, `autopublish_peers_test.go`, `drift_test.go`, `heaac_test.go`, `longgop_test.go`, `main_test.go` and `doc.go` keep their names.
- `scripts/test-ci-peers.sh` finds the ffmpeg 8 host rows by a `testpeer.FFmpeg8(` call inside a top-level `func Test…`: that call stays in its Test (today only `TestHLSFFmpegAcrossGap`).
- Lint is a required CI job: `golangci-lint run ./internal/e2e/...` reports 0 issues after every task; formatting is gofumpt (`golangci-lint fmt`).
- Containers are named `osv2-*`, run with `--rm` and are stopped afterwards; never touch the homelab containers. The machine is shared: full e2e runs go one at a time.
- No secret, key, token or host path in any log, metric, error or response (M6t moves code only; nothing new may print one).
- Scratch: only your own subfolder of the session scratchpad (`$SCRATCH` below). Do not push. Do not dispatch subagents from inside a task.

## Review Focus

1. **A renamed test that no selector runs.** `go test -run` passes when its pattern matches nothing, so a stale name in `ci.yml`'s `E2E_TESTS`, `scripts/test-nvenc.sh`'s `^TestM4cNVENC` or a Makefile comment would drop tests silently. Expected: every Test name in `.github/workflows/*.yml`, `Makefile` and `scripts/*.sh` names a test (or prefixes one). Pinned by `TestNamingRefsExist` (Task 2) and by running CI's "Check the tests exist" snippet locally (Task 2).
2. **A test name inside a string.** `m63Elsewhere` cites `"internal/e2e TestM64Events"`; a rename that misses it leaves a lie in a failure message. Expected: every old Test name in a string literal becomes the new one, and no other string changes. Pinned by the audit's token rule (Task 1 `TestAuditStringRule`) and Task 2's `git grep` for `TestM[0-9]`.
3. **A unit across a build constraint.** `m61Mkfifo` has a `unix` and a `!unix` twin; `TestM62Kill` and its helpers are `unix` only. Moving an untagged helper into a tagged file (or the reverse) breaks Windows and macOS builds that CI does not run for tests. Expected: tagged units land in `*_unix_test.go` / `*_other_test.go` with the same `//go:build` line; untagged units never do. Pinned by Task 1 `TestMoveBuildTag` and by `GOOS=windows go vet ./internal/e2e/` and `GOOS=darwin go vet ./internal/e2e/` in every move task.
4. **The ffmpeg 8 host row.** If `testpeer.FFmpeg8(` left the top-level Test, `make test-ci-peers` would stop running that row on the host without a failure. Expected: the script's awk finds the same Tests (mapped) at base and head. Pinned in Task 6 Step 6 and Task 11 Step 5.
5. **Opt-in gates.** A changed env name would turn a gate off silently. The main gates (`OS_NVENC`, `OS_REQUIRE_NVENC`, `OS_MEDIAMTX_*`, `OS_REQUIRE_PEERS`, `OS_FFMPEG8`, `OS_TRANSCODER`) are read through `testpeer.Env*` constants: `internal/testpeer` does not change, and each reference to a constant is an identifier that the token identity of D2 item 1 protects. The rest are literals in `internal/e2e` (`OS_CONSOLE_SMOKE`, `OS_CONSOLE_SMOKE_SITE`, `OS_PEER_LIMITS`, `OS_TRANSCODE_E2E_ARM`, `OS_NVENC_*`). Expected: the set of `OS_[A-Z0-9_]+` matches inside string literals of `internal/e2e` is identical at base and head. Pinned by the audit's `env:` line (Task 1 `TestInventoryEnv`), run in every task.

---

## Decisions

### D1. Target files and the map

The full map is committed beside this plan: `docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv`, tab-separated, header `# old_file old_name kind new_file new_name`, one row per unit, ordered by new file and then by source order. A unit is a top-level func, a method (`Recv.name`), a type spec, or one name of a const or var spec. It has 1330 rows: 1329 units and one local constant (`m64FloodEvery` → `floodEvery`, kind `local`). 615 identifiers change (614 declared names and that local); the rest only move or stay. A row whose `new_file` equals its `old_file` stays where it is. The same old identifier always maps to the same new one (the type `m62` and the method `m62Proc.m62` both become `dvrHarness`).

Rules the map follows (and that Task 1 applies to any unit the base adds after 5915247):

- **Tests** go to the feature file in the table below, renamed `Test<Feature><Rest>`. No new name equals a Test name of another package (checked against every `_test.go` in the repository: `TestAssets`, `TestDVRAcrossRebuild`, `TestDVRLadder` and `TestDVREvents` exist elsewhere, hence `TestLiveEditAssets`, `TestDVRPlaybackAcrossRebuild`, `TestDVRLadderRungs`, `TestDVRRecordingEvents`).
- **A helper** lives in the one feature file whose Tests reach it (by the type-checked reference graph). Files of one feature count as one (`dvr`/`dvr_unix`, `vod`/`vod_unix`/`vod_other`, `autopublish`/`autopublish_peers`).
- **A helper reached from two or more features** goes to a shared file by area: `helpers_pipeline` (from `m1`, `m2a`, `m2b`, `m2c`), `helpers_packager` (`m3a`), `helpers_outputs` (`m3b1`, `m3b2`, `m3b3`), `helpers_peers` (`vlc`, plus ffmpeg, MediaMTX, ports and processes from any file), `helpers_transcode` (`m4a`, `m4b`, `m4c`), `helpers_server` (`m5a`, `m5b1`, `m5c1`, `m5c2a`, `m5c2b`, `m5d`, `m61`, `m62`), `helpers_webhooks` (`m63`), `helpers_sessions` (`m64`, `autopublish`), `helpers_fixtures` (fixtures, clips and the scratch directory from any file).
- **A method** defined in its type's file moves with the type; a method defined elsewhere (`m5a`'s methods in `m5c2a_test.go` and `m61_test.go`) is placed by its own users.
- **No shared helper depends on a feature file.** Two units that only a shared method uses go with it: `m5aOwnEnds` (used by `m5aRow.ownEnds`) to `helpers_server` as `srvOwnEnds`, and `m64Output` (used by `m64Row.url`) to `helpers_sessions` as `sessOutput`.
- **Method names.** The map's identifier table is keyed by the bare name, so a method's own name changes only where its bare name is an old name. Seven method rows rename the method itself: `m5a.m5c2aPut` → `harness.putStream`, `m5a.m5c2aRejected` → `harness.srvRejected`, `m5a.m5c2aCreate` → `harness.createStream`, `m5a.m5c2aSRTURL` → `harness.srtPassURL`, `m5a.m61PutFile` → `harness.putFile`, `m5a.m61Listing` → `harness.vodListing`, `m5a.m61Mounts` → `harness.vodMounts`. (`m62Proc.m62` → `dvrProc.dvrHarness` follows from the type `m62`'s bare name.) Every other method keeps its name; only its receiver type is renamed.
- **Already feature-named files** keep their units unless a unit is shared (only `apFLV`, `apList` and `apList.runtimeNames` leave `autopublish_test.go`, for `helpers_peers` and `helpers_sessions`).
- **Build tags:** a unit of a tagged file goes to the same feature's tagged file (`m61_unix` → `vod_unix`, `m61_other` → `vod_other`, `m62_unix` → `dvr_unix`); an untagged unit never enters a tagged file.
- **Names:** the milestone prefix (`m5a`, `M5a`, `TestM5a`, `testM4a`, …) is dropped and the first acronym lower-cased (`m3b3HTTPAddr` → `httpAddr`). When that leaves nothing, one bare word, a predeclared name, or a name already used anywhere in the package (locals, fields and package names included), the target file's feature word is prefixed instead (`api`, `abr`, `dvr`, `edit`, `hook`, `lang`, `opt`, `pic`, `secret`, `sess`, `srt`, `srtp`, `tls`, `tx`, `vod`; in shared files `fx`, `out`, `pack`, `peer`, `run`, `srv`, `sess`, `hook`, `tx`). Hand-picked names: `m5a` → `harness`, `m5aStart` → `startServer`, `m5aStartWith` → `startServerWith`, `m5aServer` → `serverWithStreams`, `m5b1Server` → `serverWithTranscoder`, `m5c1` → `tlsHarness`, `m5c1Server` → `startTLSServer`, `m5c1ServerEdit` → `tlsServerEdit`, `m5aSource` → `fixtureSource`, `m5aWait` → `serverWait`, `m5aRead` → `readLimit`, `m5aUntil` → `pollUntil`, `m5aOnce` → `replaceOnce`, `m5aConfig` → `serverConfig`, `m5aAV` → `avEpochs`, `m5c1AV` → `probeAV`, `m5c1Budget` → `scenarioBudget`, `m5c2aBudget` → `testBudget`, `m5aEditor`/`m5aEditorPW`/`m5aViewer`/`m5aViewerPW` → `editorUser`/`editorPW`/`viewerUser`/`viewerPW`, `m5aIter` → `hashIter`, `m5aHash` → `passwordHash`, `m5aDo` → `doRequest`, `m5aDoWith` → `doRequestWith`, `m5aResp` → `apiResp`, `m5aClient` → `apiClient`, `m5aSpec` → `allOutputsSpec`, `m5aOpen` → `openRow`, `m5aRow` → `outputRow`, `m5aRowOpt` → `outputRowOpt`, `m5aEditRow` → `editRow`, `m5aWatch` → `packagerWatch`, `m5aHLSFMP4`/`m5aHLSTS`/`m5aDASH` → `pathHLSFMP4`/`pathHLSTS`/`pathDASH`, `m5aRTSPEpochs` → `rtspEpochs`, `m3b1App`/`m3b2App`/`m3b3App` → `rtmpOutApp`/`rtspOutApp`/`tsOutApp`, `m3b1Read`/`m3b2Read`/`m3b3Read` → `rtmpOutRead`/`rtspOutRead`/`tsOutRead`, `m4aLadder`/`m4bLadder`/`m4cLadder` → `baseLadder`/`abrLadder`/`pictureLadder`, `m4aRun`/`m4aRuns` → `txRun`/`txRuns`, `m4bRun`/`m4bRuns` → `abrRun`/`abrRuns`, `m2aRun` → `pipelineRun`, `m62` → `dvrHarness`, `m62HookSecret` → `dvrHookSecret`, `m63Secret` → `hookSecret`, `m62URIRE` → `uriRE`, `m5b1Put`/`m5b1Create` → `putApplied`/`putCreated`, `m5c2aPut`/`m5c2aCreate` → `putStream`/`createStream`, `m5c2aSRTURL` → `srtPassURL`, `m5c2aPass`/`m5c2aWrongPass` → `srtPassphrase`/`wrongPassphrase`, `m5c2aRTSPPW` → `secretRTSPPW`, `m5c2bSRTPLine` → `srtpLine`, `m61FFmpegWindow` → `ffmpegWindow`, `m64FFArgs` → `sessFFArgs`, `m64RTSPUDP` → `sessRTSPUDP`, `m5aOwnEnds` → `srvOwnEnds`, `m61Mkfifo` → `vodMkfifo`. Names with no milestone prefix (`apPush`, `fixtureBytes`, `feed`, …) keep their names.
- **Not renamed:** subtest names (`t.Run` strings), string payloads that look like milestones (`"M5B1"`, the drawn watermark text; `"M5D"` header values), stream names and MediaMTX paths (`m3b1pull`, `m3b2pullhevc`, `m3b3srt`, `m3b3push`, …, which `ci.yml`'s MediaMTX env names), env var names, and locals that are not milestones (`m2`, `m3`: a second and third server).

The resulting files (doc.go and the new `naming_test.go` aside):

| New file | Units | Lines | From |
|---|---|---|---|
| `abr_test.go` | 19 | 583 | `m4b` |
| `api_test.go` | 19 | 872 | `m5a` |
| `audio_language_test.go` | 7 | 272 | `m5b2` |
| `autopublish_test.go` | 83 | 1256 | stays |
| `autopublish_peers_test.go` | 4 | 140 | stays |
| `console_test.go` | 33 | 479 | stays |
| `core_test.go` | 9 | 121 | `m1` |
| `drift_test.go`, `heaac_test.go`, `longgop_test.go`, `main_test.go` | 3, 3, 2, 1 | | stay |
| `dvr_test.go` | 82 | 1320 | `m62` |
| `dvr_unix_test.go` | 6 | 180 | `m62_unix` |
| `failover_test.go` | 4 | 288 | `m2a` (1), `m2b` (1), `m2c` (2) |
| `helpers_fixtures_test.go` | 18 | 159 | `m2a`, `m2c`, `m3a`, `m3b1`, `m4c`, `m5a` (9), `m5b1` (2), `m61` (2) |
| `helpers_outputs_test.go` | 74 | 1010 | `m3b1` (22), `m3b2` (13), `m3b3` (39) |
| `helpers_packager_test.go` | 31 | 316 | `m3a` |
| `helpers_peers_test.go` | 88 | 741 | `vlc` (51), `m2a` (6), `m2b` (9), `m2c` (12), `m64` (9), `autopublish` (1) |
| `helpers_pipeline_test.go` | 44 | 400 | `m1` (1), `m2a` (36), `m2b` (7) |
| `helpers_server_test.go` | 143 | 1644 | `m5a` (91), `m5b1` (19), `m5c1` (17), `m5c2a` (10), `m5c2b` (4), `m5d` (1), `m62` (1) |
| `helpers_sessions_test.go` | 38 | 333 | `m64` (36), `autopublish` (2) |
| `helpers_transcode_test.go` | 66 | 1013 | `m4a` (22), `m4b` (29), `m4c` (15) |
| `helpers_webhooks_test.go` | 28 | 234 | `m63` |
| `hls_dash_test.go` | 25 | 627 | `m3a` (18), `m3b3` (7) |
| `input_options_test.go` | 53 | 850 | `m5d` |
| `live_edits_test.go` | 17 | 534 | `m5b1` |
| `nvenc_test.go` | 38 | 702 | `m4c_nvenc` |
| `outputs_test.go` | 14 | 365 | `m3b3` |
| `peers_test.go` | 12 | 334 | `vlc` (11), `m3b3` (1) |
| `picture_test.go` | 25 | 590 | `m4c` |
| `rtmp_input_test.go` | 10 | 233 | `m2b` |
| `rtmp_output_test.go` | 20 | 472 | `m3b1` |
| `rtsp_input_test.go` | 7 | 198 | `m2c` |
| `rtsp_output_test.go` | 13 | 415 | `m3b2` |
| `secrets_test.go` | 6 | 325 | `m5c2a` |
| `sessions_test.go` | 86 + 1 local | 1652 | `m64` |
| `srt_test.go` | 16 | 264 | `m3b3` (3), `m5c2a` (13) |
| `srtp_test.go` | 42 | 723 | `m5c2b` |
| `tls_test.go` | 19 | 788 | `m5c1` |
| `transcode_test.go` | 13 | 358 | `m4a` |
| `ts_inputs_test.go` | 22 | 517 | `m2a` (20), `m2c` (2) |
| `vod_test.go` | 36 | 892 | `m61` |
| `vod_unix_test.go`, `vod_other_test.go` | 1, 1 | | `m61_unix`, `m61_other` |
| `webhooks_test.go` | 48 | 774 | `m63` |

The Tests (old → new; a bare name is unchanged):

| New file | Tests |
|---|---|
| `abr_test.go` | `TestM4bMatrix` → `TestABRMatrix`, `TestM4bSwitchTS` → `TestABRSwitchTS`, `TestM4bRespawn` → `TestABRRespawn`, `TestM4bRungGap` → `TestABRRungGap`, `TestM4bPlayers` → `TestABRPlayers` |
| `api_test.go` | `TestM5aEveryOutput` → `TestAPIEveryOutput`, `TestM5aEditOutputs` → `TestAPIEditOutputs`, `TestM5aRebuildIsTheOtherRoute` → `TestAPIRebuildIsTheOtherRoute`, `TestM5aConfigPut` → `TestAPIConfigPut`, `TestM5aReload` → `TestAPIReload`, `TestM5aHandEditThenWrite` → `TestAPIHandEditThenWrite`, `TestM5aRestartRestores` → `TestAPIRestartRestores`, `TestM5aLadder` → `TestAPILadder`, `TestM5aPeers` → `TestAPIPeers`, `TestM5aNoSecretsLeak` → `TestAPINoSecretsLeak`, `TestM5aRoles` → `TestAPIRoles` |
| `audio_language_test.go` | `TestM5b2AudioLanguage` → `TestAudioLanguage`, `TestM5b2AudioLanguageLadder` → `TestAudioLanguageLadder`, `TestM5b2Players` → `TestAudioLanguagePlayers` |
| `autopublish_test.go`, `autopublish_peers_test.go`, `console_test.go`, `drift_test.go`, `heaac_test.go`, `main_test.go` | all unchanged (`TestAutopublish*`, `TestConsoleSmoke`, `TestPacedLoopDoesNotDrift`, `TestHEAACThroughOutputs`, `TestMain`) |
| `core_test.go` | `TestM1Fixtures` → `TestCoreFixtures`, `TestM1LoopEpochs` → `TestCoreLoopEpochs`, `TestM1ConfigChangeEpochs` → `TestCoreConfigChangeEpochs`, `TestM1WrapStartsAtZero` → `TestCoreWrapStartsAtZero`, `TestM1SlowConsumer` → `TestCoreSlowConsumer` |
| `dvr_test.go` | `TestM62NoFlap` → `TestDVRNoFlap`, `TestM62Rolling` → `TestDVRRolling`, `TestM62Range` → `TestDVRRange`, `TestM62EqualsLive` → `TestDVREqualsLive`, `TestM62StopStart` → `TestDVRStopStart`, `TestM62AcrossRebuild` → `TestDVRPlaybackAcrossRebuild`, `TestM62AcrossRestart` → `TestDVRAcrossRestart`, `TestM62DiskFull` → `TestDVRDiskFull`, `TestM62Events` → `TestDVRRecordingEvents`, `TestM62Toggle` → `TestDVRToggle`, `TestM62OffKeepsArchive` → `TestDVROffKeepsArchive`, `TestM62Retention` → `TestDVRRetention`, `TestM62Protected` → `TestDVRProtected`, `TestM62Failover` → `TestDVRFailover`, `TestM62Ladder` → `TestDVRLadderRungs`, `TestM62LadderChange` → `TestDVRLadderChange`, `TestM62Peers` → `TestDVRPeers` |
| `dvr_unix_test.go` | `TestM62Kill` → `TestDVRKill` |
| `failover_test.go` | `TestM2aFailoverSRTtoUDP` → `TestFailoverSRTtoUDP`, `TestM2bFailoverRTMPtoSRT` → `TestFailoverRTMPtoSRT`, `TestM2cFailoverRTSPtoRTMP` → `TestFailoverRTSPtoRTMP` |
| `helpers_peers_test.go` | `TestDelayArgs` (the unit test of `delayArgsFrom`, which lives there) |
| `hls_dash_test.go` | `TestM3aSteady` → `TestPackagerSteady`, `TestM3aLoop` → `TestPackagerLoop`, `TestM3aConfigChange` → `TestPackagerConfigChange`, `TestM3aSlowPackager` → `TestPackagerSlow`, `TestM3aSlowPackagerAudio` → `TestPackagerSlowAudio`, `TestM3aGarbageInput` → `TestPackagerGarbageInput`, `TestM3aFFprobe` → `TestPackagerFFprobe`, `TestHLSFFmpegAcrossGap`, `TestM3b3HLSAlignment` → `TestHLSAlignment` |
| `input_options_test.go` | `TestM5dProgram` → `TestInputOptionsProgram`, `TestM5dPIDs` → `TestInputOptionsPIDs`, `TestM5dFFmpeg` → `TestInputOptionsFFmpeg`, `TestM5dHeaders` → `TestInputOptionsHeaders`, `TestM5dWriteOnly` → `TestInputOptionsWriteOnly`, `TestM5dNoHeaderLeak` → `TestInputOptionsNoHeaderLeak`, `TestM5dTimeout` → `TestInputOptionsTimeout`, `TestM5dFrozen` → `TestInputOptionsFrozen` |
| `live_edits_test.go` | `TestM5b1ReplaceInputs` → `TestLiveEditInputs`, `TestM5b1ReplaceInputsLadder` → `TestLiveEditInputsLadder`, `TestM5b1Assets` → `TestLiveEditAssets`, `TestM5b1NoFallback` → `TestLiveEditNoFallback` |
| `longgop_test.go` | `TestM3aKeyframesStop` → `TestKeyframesStop` |
| `nvenc_test.go` | `TestM4cNVENCMatrix` → `TestNVENCMatrix`, `TestM4cNVENCProbe` → `TestNVENCProbe`, `TestM4cNVENCSessions` → `TestNVENCSessions`, `TestM4cNVENCMixed` → `TestNVENCMixed`, `TestM4cNVENCEpochChangeABR` → `TestNVENCEpochChangeABR`, `TestM4cNVENCLongGOP` → `TestNVENCLongGOP`, `TestM4cNVENCWatermarkThumbnails` → `TestNVENCWatermarkThumbnails`, `TestM4cNVENCKeep` → `TestNVENCKeep`, `TestM4cNVENCRecordedVLC` → `TestNVENCRecordedVLC` |
| `outputs_test.go` | `TestM3Matrix` → `TestOutputsMatrix`, `TestM3b3MediaMTXPull` → `TestOutputsMediaMTXPull` |
| `peers_test.go` | `TestM3VLCClass` → `TestVLCClass`, `TestM3GStreamerClass` → `TestGStreamerClass`, `TestVLCLogTolerance` |
| `picture_test.go` | `TestM4cWatermarkEveryRung` → `TestWatermarkEveryRung`, `TestM4cWatermarkABR` → `TestWatermarkABR`, `TestM4cWatermarkLiveUpdate` → `TestWatermarkLiveUpdate`, `TestM4cWatermarkRespawn` → `TestWatermarkRespawn`, `TestM4cWatermarkTextTempDir` → `TestWatermarkTextTempDir`, `TestM4cThumbnailsTranscoded` → `TestThumbnailsTranscoded`, `TestM4cThumbnailsPassthrough` → `TestThumbnailsPassthrough`, `TestM4cThumbnailsCopyVideo` → `TestThumbnailsCopyVideo`, `TestM4cFrozen` → `TestPictureFrozen` |
| `rtmp_input_test.go` | `TestM2bRTMPListenFFmpeg` → `TestRTMPListenFFmpeg`, `TestM2bRTMPListenHEVC` → `TestRTMPListenHEVC`, `TestRTMPMediaMTX`, `TestRTMPMediaMTXHEVC`, `TestM2bRTMPReconnect` → `TestRTMPReconnect` |
| `rtmp_output_test.go` | `TestM3b1SteadyState` → `TestRTMPPlaySteadyState`, `TestM3b1EpochChange` → `TestRTMPPlayEpochChange`, `TestM3b1SlowConsumer` → `TestRTMPPlaySlowConsumer`, `TestM3b1BFrames` → `TestRTMPPlayBFrames`, `TestM3b1MediaMTXPull` → `TestRTMPPlayMediaMTXPull`, `TestM3b1PushToMediaMTX` → `TestRTMPPushToMediaMTX`, `TestM3b1SharedPort` → `TestRTMPSharedPort` |
| `rtsp_input_test.go` | `TestM2cRTSPMediaMTXH264` → `TestRTSPMediaMTXH264`, `TestM2cRTSPMediaMTXH265UDP` → `TestRTSPMediaMTXH265UDP`, `TestM2cRTSPLossyUDP` → `TestRTSPLossyUDP` |
| `rtsp_output_test.go` | `TestM3b2SteadyState` → `TestRTSPPlaySteadyState`, `TestM3b2EpochChange` → `TestRTSPPlayEpochChange`, `TestM3b2SlowConsumer` → `TestRTSPPlaySlowConsumer`, `TestM3b2BFrames` → `TestRTSPPlayBFrames`, `TestM3b2MediaMTXPull` → `TestRTSPPlayMediaMTXPull` |
| `secrets_test.go` | `TestM5c2aWriteOnly` → `TestSecretsWriteOnly`, `TestM5c2aNoSecretsLeak` → `TestSecretsNoLeak` |
| `sessions_test.go` | `TestM64Sessions` → `TestSessions`, `TestM64Kick` → `TestSessionsKick`, `TestM64Gate` → `TestSessionsGate`, `TestM64Expiry` → `TestSessionsExpiry`, `TestM64MassExpiry` → `TestSessionsMassExpiry`, `TestM64LiveEdit` → `TestSessionsLiveEdit`, `TestM64NoTokenLeak` → `TestSessionsNoTokenLeak`, `TestM64SecretMasked` → `TestSessionsSecretMasked`, `TestM64CountsAgree` → `TestSessionsCountsAgree`, `TestM64Unprotected` → `TestSessionsUnprotected`, `TestM64TokenRole` → `TestSessionsTokenRole`, `TestM64Events` → `TestSessionsEvents`, `TestM64EventFlood` → `TestSessionsEventFlood`, `TestM64Proxy` → `TestSessionsProxy`, `TestM64Peers` → `TestSessionsPeers`, `BenchmarkM64SegmentRequest` → `BenchmarkSessionsSegmentRequest` |
| `srt_test.go` | `TestM3b3SRTFFmpeg` → `TestSRTOutputFFmpeg`, `TestM5c2aSRTFFmpeg` → `TestSRTOutputPassphraseFFmpeg`, `TestM5c2aPlayers` → `TestSRTOutputPassphrasePlayers` |
| `srtp_test.go` | `TestM5c2bFFmpeg` → `TestSRTPFFmpeg`, `TestM5c2bPull` → `TestSRTPPull`, `TestM5c2bNoKeysLeak` → `TestSRTPNoKeysLeak` |
| `tls_test.go` | `TestM5c1FFmpeg` → `TestTLSFFmpeg`, `TestM5c1PullPush` → `TestTLSPullPush`, `TestM5c1Rotate` → `TestTLSRotate`, `TestM5c1API` → `TestTLSAPI`, `TestM5c1Players` → `TestTLSPlayers`, `TestM5c1NoSecretsLeak` → `TestTLSNoSecretsLeak` |
| `transcode_test.go` | `TestM4aMatrix` → `TestTranscodeMatrix`, `TestM4aKeyframesAligned` → `TestTranscodeKeyframesAligned`, `TestM4aRespawn` → `TestTranscodeRespawn`, `TestM4aVLC` → `TestTranscodeVLC` |
| `ts_inputs_test.go` | `TestM2aEveryInput` → `TestTSEveryInput`, `TestM2aPMTChange` → `TestTSPMTChange`, `TestM2aOpenGOP` → `TestTSOpenGOP`, `TestM2cTSReorderedPES` → `TestTSReorderedPES` |
| `vod_test.go` | `TestM61Containers` → `TestVODContainers`, `TestM61FFmpeg` → `TestVODFFmpeg`, `TestM61Escapes` → `TestVODEscapes`, `TestM61Refusal` → `TestVODRefusal`, `TestM61Library` → `TestVODLibrary`, `TestM61LiveEdits` → `TestVODLiveEdits`, `TestM61RoundTrip` → `TestVODRoundTrip` |
| `webhooks_test.go` | `TestM63` → `TestWebhooks` |

Each feature file uses one Test prefix (`hls_dash` two: `TestPackager*` and `TestHLS*`; `picture` three: `TestWatermark*`, `TestThumbnails*`, `TestPictureFrozen`; `peers` two: `TestVLC*` and `TestGStreamer*`), so a prefix selects a whole feature. `'^TestRTMP'` and `'^TestRTSP'` each span the input and the output file of their protocol on purpose (`TestRTMPListen*`/`TestRTMPPlay*`, `TestRTSPMediaMTX*`/`TestRTSPPlay*`), so one pattern runs a whole protocol: `-run '^TestNVENC'` is exactly the NVENC suite, and likewise `'^TestDVR'`, `'^TestSessions'`, `'^TestTLS'`, `'^TestSRTP'` (note: `'^TestSRT'` also matches `TestSRTP*`, while `'^TestSRTP'` matches only `srtp_test.go`'s three), `'^TestVOD'`, `'^TestAPI'`, `'^TestABR'`, `'^TestLiveEdit'`, `'^TestInputOptions'`, `'^TestOutputs'`, `'^TestTS'`, `'^TestCore'`.

Outside `internal/e2e`, the ruling of review round 1 adds one rename: `TestM64GateDVR` (`internal/server/dvr_test.go:558`) → `TestServerDVRPlayAuthGate`, a name no test of the repository uses (Task 2). It is not in the map, whose scope is `internal/e2e`.

### D2. How "every assertion kept" is proven

1. **Token identity (the gate).** `e2etool audit` scans every unit of the base (`git archive $(cat tools/e2etool/BASE) internal/e2e`) and of the head with `go/scanner`, comments dropped and newline-inserted semicolons ignored, so formatting is irrelevant. In the base stream it renames each IDENT by the map and, inside STRING tokens, each whole-word old Test name. Every base unit must then appear exactly once in the head, in its `new_file` (or still in its `old_file` with `-partial`), with an identical token stream and the same `//go:build` line; the head may hold no unit the base lacks except those of the `-allow-new` files (`naming_test.go`). Each unit also carries the (name, path) pairs of the imports through which its own source file resolves the package names it uses (three packages are named `rand`: `crypto/rand`, `math/rand`, `math/rand/v2`); those pairs must be equal at base and head, so a move cannot rebind `rand.X` to another package. This proves no statement, literal, assertion or skip changed.
2. **The checks, listed and compared** (what the spec asks for). The audit writes `inventory-base.txt` (base names mapped) and `inventory-head.txt`: per top-level Test, its `t.Run` names and the count of each assertion call (`assert.X`, `require.X`, `t.Error`, `t.Errorf`, `t.Fatal`, `t.Fatalf`, `t.Fail`, `t.FailNow`, `t.Skip`, `t.Skipf`, `t.SkipNow`) in the Test and every unit it reaches; one `tests:` line with the sorted Test and Benchmark names; one `env:` line with the sorted `OS_[A-Z0-9_]+` matches inside string literals. Units of the `-allow-new` files are left out of `inventory-head.txt` (they have no base counterpart). The two files must be byte-identical. Task 11 reports the totals of the filtered inventory.
3. **Coverage.** `internal/e2e` has no statements of its own (only `doc.go`), so its coverage means the module packages it exercises: `-coverpkg` = the module packages in `go list -deps -test ./internal/e2e`, e2e itself excluded (57 at 5915247). Task 11 runs the e2e package in `osv2-ci-peers:m4a` twice at base and once at head, with the same flags (`-timeout=60m` on both sides; the script's default is 20m) and environment. A block covered in every base run (stable) must be covered in the union of the head runs; `e2etool runs` lists any that is not and fails. On a coverage failure, one more head run is added (`head-2`); a block still lost over both head runs is BLOCKED. MediaMTX and NVENC rows skip on both sides (no MediaMTX is started; `OS_NVENC` unset); their code identity is item 1's.
4. **CI time.** The Test set, the bodies (item 1) and every `t.Parallel` call are identical, and CI runs with `-shuffle=on`: the order is random either way, and the distribution of orders over the same set of tests is unchanged, so the expected time cannot change. Measured as well: the e2e package's `Elapsed` in the same runs; the smaller head elapsed must be at most 1.10 × the larger base elapsed. On a time failure both sides run once more (a third base run, a second head run) and the rule is applied again over all runs; a second failure is BLOCKED. When the PR's CI runs, the `test` and `transcode-e2e-arm64` job durations are recorded next to the last `rebuild` run's for information.
5. **Nothing outside the tests changed:** `git diff --stat $BASE -- . ':!internal/e2e' ':!internal/server/dvr_test.go' ':!tools' ':!docs' ':!scripts/test-nvenc.sh' ':!.github/workflows/ci.yml' ':!CLAUDE.md' ':!testdata/fixtures/README.md' ':!testdata/peers/Dockerfile.vlc'` is empty, so the coverage profiles compare the same production code.

### D3. Order of moves

Every task leaves `go build ./... && go vet ./...` green: all files are one package, the rename is applied to the whole package at once, and a move only changes which file of that package holds a unit.

| Wave | Tasks (parallel, disjoint files) | Owns |
|---|---|---|
| 1 | Task 1 | `tools/e2etool/` |
| 2 | Task 2 | every `internal/e2e/*.go`, `internal/server/dvr_test.go`, `ci.yml`, `scripts/test-nvenc.sh`, new `naming_test.go` |
| 3 | Task 3 ∥ Task 4 | T3: every `helpers_*_test.go` and every source that gives one a unit (all `m*` files, `autopublish_test.go`); T4: docs only |
| 4 | Task 5 ∥ Task 6 ∥ Task 7 | T5: `m1`, `m2a`, `m2b`, `m2c` → `core`, `ts_inputs`, `failover`, `rtmp_input`, `rtsp_input`; T6: `m3a`, `m3b1`, `m3b2`, `m3b3`, `vlc`, `m5c2a` → `hls_dash`, `rtmp_output`, `rtsp_output`, `outputs`, `peers`, `srt`, `secrets`; T7: `m4a`, `m4b`, `m4c`, `m4c_nvenc` → `transcode`, `abr`, `picture`, `nvenc` |
| 5 | Task 8 ∥ Task 9 ∥ Task 10 | T8: `m5a`, `m5b1`, `m5b2`, `m5c1`, `m5c2b` → `api`, `live_edits`, `audio_language`, `tls`, `srtp`; T9: `m5d`, `m61`, `m61_unix`, `m61_other`, `m62`, `m62_unix` → `input_options`, `vod`, `vod_unix`, `vod_other`, `dvr`, `dvr_unix`; T10: `m63`, `m64` → `webhooks`, `sessions` |
| 6 | Task 11 | final audit, runs, guards, `doc.go`, REBUILD_PLAN row, tool removal |

Each wave starts from the branch tip with the previous wave merged; each parallel task works in its own worktree. Within a wave no two tasks write the same file (each feature target receives units from one task's sources only).

### D4. References updated

- **`.github/workflows/ci.yml`:** `E2E_TESTS` becomes `TestTranscodeMatrix TestTranscodeKeyframesAligned TestTranscodeRespawn TestABRMatrix TestABRRespawn TestABRSwitchTS TestABRRungGap TestSupervisorRealChild TestWatermarkEveryRung TestWatermarkABR TestThumbnailsTranscoded TestThumbnailsPassthrough TestThumbnailsCopyVideo TestPictureFrozen TestAPILadder TestLiveEditInputsLadder TestLiveEditAssets TestLiveEditNoFallback TestAudioLanguageLadder TestTLSFFmpeg TestSRTOutputPassphraseFFmpeg TestSRTPFFmpeg TestInputOptionsFFmpeg TestVODFFmpeg TestAutopublishInheritance TestAutopublishSurvivesRebuild`; every Test name in its comments is renamed (whole word); "The RTSP peer of the TestM2c scenarios" (twice) becomes "The RTSP peer of TestRTSPMediaMTXH264, TestRTSPMediaMTXH265UDP, TestFailoverRTSPtoRTMP and TestTLSPullPush's MediaMTX row". MediaMTX path names stay.
- **`scripts/test-nvenc.sh`:** `-run '^TestM4cNVENC' -skip '^TestM4cNVENCRecordedVLC$'` → `-run '^TestNVENC' -skip '^TestNVENCRecordedVLC$'`; `-run '^TestM4cNVENCRecordedVLC$'` → `'^TestNVENCRecordedVLC$'`; "TestM4cNVENC* scenarios" → "TestNVENC* scenarios"; other names whole word. Its `-run 'NVENC|NoFallback' ./internal/transcode/native/` is another package and stays.
- **`scripts/test-ci-peers.sh`, `scripts/console-smoke.sh`, `Makefile`:** no e2e name changes (`TestConsoleSmoke` keeps its name; the awk rule keeps working, Review Focus 4).
- **`.testcoverage.yml`:** unchanged (`^internal/e2e` is excluded by path).
- **`docs/REBUILD_PLAN.md`:** every old Test name whole word, helper names inside backticks, and the group references: "`TestM2a` scenarios" → "scenarios of `ts_inputs_test.go` and `failover_test.go`"; "`TestM2b` and `TestRTMPMediaMTX` scenarios" → "scenarios of `rtmp_input_test.go` and `failover_test.go`"; "`TestM2c` scenarios" → "scenarios of `rtsp_input_test.go`, `ts_inputs_test.go` and `failover_test.go`"; "`TestM3b1`" (scenarios) → "scenarios of `rtmp_output_test.go`"; "`TestM3b2` scenarios" → "scenarios of `rtsp_output_test.go`"; "`TestM3b3` scenarios" → "scenarios of `outputs_test.go`, `hls_dash_test.go` and `srt_test.go`"; "`TestM62` scenarios" → "`TestDVR*` scenarios"; "`TestM62*`" → "`TestDVR*`"; "`TestM64` scenarios" → "`TestSessions*` scenarios". The M6t row's description of the old layout (`m1_test.go` … `m64_test.go`) stays; its status column changes in Task 11.
- **`CLAUDE.md`:** `TestM63/` → `TestWebhooks/`, and one Conventions bullet (exact text in Task 4; Task 11 adds the file-name check to it).
- **`internal/server/dvr_test.go`:** `TestM64GateDVR` → `TestServerDVRPlayAuthGate` (Task 2).
- **`testdata/fixtures/README.md`, `testdata/peers/Dockerfile.vlc`:** whole-word Test names.
- **`README.md`:** no change (its only e2e name, `TestConsoleSmoke`, stays; it has no test section).
- **Not changed:** `docs/superpowers/plans/*` and `docs/superpowers/notes/*` are records as reviewed; the map TSV translates their names.

### D5. Comment conventions in the new files

- Each `*_test.go` is `//go:build` line (tagged files only), blank line, `package e2e`, imports, then one free overview comment (followed by a blank line, attached to nothing) saying what the file proves or holds. Never a comment directly above `package e2e`: `doc.go` holds the package comment.
- A feature file with several sources opens with one line of its own, then each source's overview below it: `failover_test.go` "Failover between inputs of different protocols: each scenario kills the primary's publisher and expects exactly one epoch change."; `ts_inputs_test.go` "The TS-family inputs (file, UDP, RTP, SRT, HTTP-TS, HLS pull, our own outputs) and the TS demuxer's PMT, open-GOP and reordered-PES cases."; `hls_dash_test.go` "HLS and DASH: the packager on a fake clock, and HLS read by ffmpeg across a gap and refreshed across window eviction."; `srt_test.go` "The SRT output: read by ffmpeg with libsrt and, with a passphrase, played by ffmpeg and the VLC-class clients."; `peers_test.go` "Every output played by a VLC-class client (VLC 3 or GStreamer), by the pass rules of ruling R-T1c."; `secrets_test.go` "Write-only secrets over the real API, and no secret in any response, log or metric."
- A feature file's overview is its source's overview, reworded to the feature: "The M5a scenarios run the whole server…" becomes "The API scenarios run the whole server…". A helpers file's overview is one paragraph: `helpers_fixtures` "Fixtures, the looped and live clips, and the package's scratch directory.", `helpers_peers` "The peer programs: ffmpeg runs and their arguments, MediaMTX, VLC and GStreamer players and their pass rules, free ports and process groups.", `helpers_pipeline` "In-process pipeline runs: the run harness, its row bounds and the frame and epoch counts.", `helpers_packager` "The packager on a fake clock: steps, feeds, the HTTP server of a run and its playlists.", `helpers_outputs` "Readers of the RTMP, RTSP, HTTP-TS and SRT outputs, and their comparison with the hub.", `helpers_transcode` "Transcoder runs: the ladders, the recorded renditions and their checks.", `helpers_server` "The whole server from one config file, driven over its API: the harness, its config and users, requests, polling bounds and the output rows.", `helpers_webhooks` "Webhook receivers, targets and the events they hold.", `helpers_sessions` "Play and publish sessions: listing, kicking, signing and the session client."
- Top-level doc comments start with the declared (new) name and end with a period (`godot`, scope `declarations`). The rename rewrites old identifiers and old Test names inside comments whole word; nothing else in a comment needs to change. Provenance in prose (M5a, Task 12, R-xx rulings) may stay; a reference to a test or helper uses its new name.
- Formatting is gofumpt via `golangci-lint fmt ./internal/e2e/...`; imports in three groups (standard library; third-party; `github.com/ntt0601zcoder/open-streamer/...`).
- `exhaustive`: no switch changes (D2 item 1), so nothing new to list.

### Open questions (the plan is written on the default)

1. Historical plans and notes under `docs/superpowers/` keep the old names. Default: untouched; the map TSV is the lookup.
2. *(Ruled in review round 1: `TestM64GateDVR` is renamed `TestServerDVRPlayAuthGate` in Task 2.)*
3. Wire names in strings (MediaMTX paths `m3b1pull`…, stream names, the `"M5B1"` watermark text) stay. Default: kept as data.
4. The Peers-table tests (`TestAPIPeers`, `TestDVRPeers`, `TestSessionsPeers`, `TestAutopublishPeers`) stay in their feature's file; `peers_test.go` holds the VLC/GStreamer class suites. Default: as mapped.
5. CI time is gated locally (D2 item 4); the PR's CI durations are recorded, not gated. Default: as written.
6. Near-identical helpers (`scenarioBudget`/`testBudget`, `putCreated`/`createStream`) are not merged, so that the token proof holds. Default: kept; a merge is a later change of its own.
7. `tools/e2etool` is deleted at the end; `naming_test.go` stays as the permanent guard. Default: as written.

---

## Tasks

In every task, `$SCRATCH` is your own subfolder of the session scratchpad, `MAP` is `docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv`, and commands run from the repository root unless they `cd`.

**Standard verification** (named "the gate" below; each line must hold):

```bash
go build ./... && go vet ./...                                        # no output
GOTOOLCHAIN=go1.26.11 go build ./... && GOTOOLCHAIN=go1.26.11 go vet ./...   # no output
GOOS=windows go vet ./internal/e2e/ && GOOS=darwin go vet ./internal/e2e/    # no output
golangci-lint run --allow-parallel-runners ./internal/e2e/...         # 0 issues. (gofumpt is a formatter here, so unformatted code is an issue too)
go test -count=1 -run '^(TestNaming|TestVLCLogTolerance|TestDelayArgs)' ./internal/e2e/   # ok
sh tools/e2etool/audit.sh partial $SCRATCH/audit                      # last line: "audit: identical"
```

`TestNaming*` exists from Task 2 on; before it, that line runs the other two. Every task formats with `golangci-lint fmt ./internal/e2e/...` before the gate.

### Task 1: The e2etool and the map check

**Files:**
- Create: `tools/e2etool/go.mod` (`module github.com/ntt0601zcoder/open-streamer/tools/e2etool`, `go 1.26.11`, no `require`)
- Create: `tools/e2etool/main.go`, `mapfile.go`, `scan.go`, `rename.go`, `move.go`, `audit.go`, `runs.go`
- Create: `tools/e2etool/e2etool_test.go` (tests build small packages in `t.TempDir()` from string literals)
- Create: `tools/e2etool/audit.sh`, `tools/e2etool/BASE`
- Modify (only on drift): `docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv`

**Interfaces:**
- Consumes: the map TSV.
- Produces (CLI, run as `cd tools/e2etool && go run . <cmd>`):
  - `check -map MAP -dir DIR`: the map covers DIR exactly (every unit one row, every row one unit, `old_file`/`old_name` as found); the same old identifier never maps to two names; no new name is predeclared, a keyword, or an identifier already used in DIR other than its own old name. Prints `map ok: <rows> rows, <units> units, <renames> renames`.
  - `rename -map MAP -dir DIR`: in every `.go` file of DIR except `naming_test.go`, every identifier whose name is an old name becomes the new name; inside comments, whole-word old identifiers and old Test names; inside string literals, whole-word old Test/Benchmark names only. Writes with `go/format`.
  - `rename -map MAP -text FILE...`: whole-word old Test/Benchmark names everywhere; other old identifiers only inside `` `backtick` `` spans, a span never crossing a line end.
  - `move -map MAP -dir DIR -to F1,F2,...`: moves every unit whose `new_file` is listed (found in `old_file` under its new name, or its old name before a rename) to that file, in map order; a row whose `new_file` equals its `old_file` is left in place.
  - `audit -map MAP -base DIR -head DIR [-partial] [-allow-new F,...] -out DIR`: D2 items 1 and 2 (import pairs included; `-allow-new` units left out of the inventory); last line `audit: identical` (exit 0) or the differences (exit 1).
  - `runs -base A.out,B.out[,…] -head C.out[,…] -base-json A.json,B.json[,…] -head-json C.json[,…]`: D2 items 3 and 4. Stable blocks = covered in every base profile; head coverage = the union of the head profiles; time passes when min(head elapsed) ≤ 1.10 × max(base elapsed). Exit 1 on a lost block or a time failure, saying which.
- Produces (Go): `type Row struct{ OldFile, OldName, Kind, NewFile, NewName string }`; `func LoadMap(path string) (*Map, error)` with `Map{ Rows []Row; Ident map[string]string; Tests map[string]string }` (`Tests`: old → new Test and Benchmark names); `Map.Ident` is keyed by the bare identifier (a method row contributes its receiver's and its own bare names separately); `type Tok struct{ Tok token.Token; Lit string }`; `func UnitTokens(src []byte, start, end int, m *Map) []Tok` (`start`, `end`: byte offsets into `src`; `m` nil: no renaming).
- `audit.sh partial|final OUTDIR [HEAD_DIR]`: extracts `git archive $(cat tools/e2etool/BASE) internal/e2e` into `OUTDIR/base` (removing only that folder first) and runs `audit` with `-head HEAD_DIR` (default: the repository's `internal/e2e`), `-allow-new naming_test.go`, `-partial` for `partial`, `-out OUTDIR`.

- [ ] **Step 1: Record the base.** On the M6t branch, freshly cut from `rebuild` after M6b closed: `git rev-parse HEAD > tools/e2etool/BASE`.

- [ ] **Step 2: Write the failing tests** in `tools/e2etool/e2etool_test.go`:
  - `TestLoadMapRejectsTwoNames`: rows `a.go m5aX func b.go x` and `c.go m5aX var d.go y` → error naming `m5aX`.
  - `TestCheckFindsDrift`: a dir with a unit the map lacks → error naming file and unit; a row whose unit is gone → error; a new name that a local variable already uses → error.
  - `TestRenameGo`: source `func m5aWait() {}` / `func TestM5aRoles(t *testing.T) { m5aWait(); t.Log("TestM5aRoles m5aWait") } // m5aWait waits` with map `m5aWait → serverWait`, `TestM5aRoles → TestAPIRoles` → the decl, the call and the comment say `serverWait`, the string reads `"TestAPIRoles m5aWait"`.
  - `TestRenameText`: ``"`m5aWait` and TestM5aRoles, m5aWait, TestM5aRolesX"`` → ``"`serverWait` and TestAPIRoles, m5aWait, TestM5aRolesX"``; in ``"a `b\nm5aWait` c"`` (a backtick pair across a line end) `m5aWait` is not renamed.
  - `TestRenameSkipsNamingTest`: a `naming_test.go` holding the token `m5aWait` is left byte-identical by `rename -dir`.
  - `TestMoveFunc`: unit with doc comment moves to a new file; the new file is `package e2e`, imports only what it uses, three import groups; the source keeps the rest, with unused imports removed.
  - `TestMoveGroupSplit`: `const ( a = 1 // x` / `b = 2 )` with `a` and `b` mapped to two files → each file holds its spec with its comment; the group's doc goes with the first spec.
  - `TestMoveMethodElsewhere`: a method declared in another file than its type moves on its own row.
  - `TestMoveFreeComment`: a comment block separated by blank lines before a unit travels with that unit; one at the end of a file travels with the preceding unit.
  - `TestMoveBuildTag`: a unit of a `//go:build unix` file to `x_unix_test.go` → the new file starts with `//go:build unix`; an untagged unit mapped into a tagged file → error.
  - `TestMoveDeletesEmptySource`: the last unit leaves → the source file is removed.
  - `TestMoveImportNames`: an import whose package name differs from its last element (`srt "github.com/datarhei/gosrt"`, `math/rand/v2`) is kept with its name when used. Two source files, one importing `crypto/rand` and one `math/rand`, each with a unit calling `rand.X`: both moved into one new file → error (one file cannot import both as `rand`); moved into two files → each target imports its own unit's `rand`.
  - `TestMoveTrailingComment`: `func f() int { return 1 } //nolint:forcetypeassert // why` moves with its trailing comment; a unit's range runs to the end of its last line.
  - `TestAuditIdentical`: base, then rename + move + reformat + a comment edit → `audit: identical`.
  - `TestAuditStringRule`: a string with an old helper name renamed in head → difference reported; an old Test name left unrenamed in a head string → difference reported.
  - `TestAuditChanged`: one changed literal in head → exit 1, output names the unit and the file.
  - `TestAuditImportPairs`: a head in which a moved unit's `rand` resolves to `math/rand` instead of the base's `crypto/rand` (the token stream unchanged) → difference reported.
  - `TestAuditAllowNewInventory`: head = base plus `naming_test.go` with `func TestNamingX(t *testing.T) { require.True(t, true) }`, run with `-allow-new naming_test.go` → `audit: identical`, and `inventory-head.txt` holds no `TestNamingX`.
  - `TestAuditMissingExtraWrongFile`: a removed unit, an added unit (not allowed), and a unit in a third file → each reported; with `-partial` a unit still in its `old_file` passes.
  - `TestInventoryEnv`: a base `"OS_FOO"` literal changed to `"OS_BAR"` in head → the `env:` lines differ and the audit fails.
  - `TestInventoryCounts`: a Test calling a helper with two `require.NoError` and one `t.Run("x", …)` → its line lists `subtests=x` and `require.NoError=2`.
  - `TestRunsStableBlocks`: base profiles A (blocks 1, 2) and B (blocks 1, 3), head C (block 1) → no loss (stable = {1}); head without block 1 → loss reported, exit 1; head elapsed 111 against base 100 and 90 → time failure; 109 → pass.
  - `TestRunsTwoHeadRuns`: base A (blocks 1, 2), B (blocks 1, 2); head C (block 1) and D (block 2) → no loss (union {1, 2}); base elapsed 100 and 90, head 120 and 105 → pass (105 ≤ 110); head 120 and 115 → time failure.

- [ ] **Step 3: Run them to see them fail.** `cd tools/e2etool && go test ./...` → FAIL (undefined functions).

- [ ] **Step 4: Implement the tool.** Decisions the tests leave open:
  - Units and their source ranges come from `go/parser` with `ParseComments`; methods are keyed `Recv.name` with the receiver's type name (pointer stripped).
  - A unit's range starts at its doc comment (or its first token) and runs to the end of its last line, so a trailing comment (`} //nolint:…` at `m5c2b_test.go:779`) moves with it.
  - `UnitTokens` uses `go/scanner` without `ScanComments` and drops `SEMICOLON` tokens whose literal is `"\n"`. A const or var name's unit is its spec's tokens (names, type, `=`, values); a func's runs from `func` to its closing brace without the doc.
  - Import names: run `go list -f '{{.ImportPath}} {{.Name}}'` once on every import path found in DIR (from the repository root, `-dir`'s module). A spec is used in a file when some selector `X.Sel` has an `X` that the parser left unresolved (`X.Obj == nil`) and whose name is the import's name. Each unit carries the (name, path) pairs that its own source file gives the package names it uses; a target's import block is built from its own pairs and the moved units', and two paths under one name in one file are an error.
  - A free comment group (top level, not a doc, not inside a decl) travels with the next unit in its file, or with the previous one at the end of the file.
  - A target that does not exist gets the source's `//go:build` line (tagged source) or none; an existing target must have the same constraint as the source, else error. Never print a host path in an error: name the file by its base name.
  - Inventory reach is by identifier name within the package (the same rule on both sides).
  - `runs`: cover profile lines `file:sl.sc,el.ec stmts count` keyed by `file:sl.sc,el.ec`; a JSON stream's elapsed is the `Elapsed` of the `pass` or `fail` action whose `Package` ends in `/internal/e2e` and has no `Test`. It also lists every test with a `fail` action per run.

- [ ] **Step 5: Run the tests.** `cd tools/e2etool && go test ./... && go vet ./... && gofmt -l .` → `ok`, no other output.

- [ ] **Step 6: Check the map against the base.** `cd tools/e2etool && go run . check -map ../../docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv -dir ../../internal/e2e` → `map ok: 1330 rows, 1329 units, 615 renames`. If the only drift is in `console_test.go` (M6b's final review), add a row per new unit (`console_test.go <name> <kind> console_test.go <name>`), remove rows of units that are gone, keep the order rule, and rerun until `map ok`. Any other drift: stop and report BLOCKED with the `check` output.

- [ ] **Step 7: Dry-run the whole refactor on a throwaway worktree.**

```bash
MAP_REL=docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv
git worktree add $SCRATCH/dry HEAD          # HEAD is still the base: the tool is not committed yet
(cd tools/e2etool &&
  go run . rename -map ../../$MAP_REL -dir $SCRATCH/dry/internal/e2e &&
  go run . move -map ../../$MAP_REL -dir $SCRATCH/dry/internal/e2e \
    -to $(awk -F'\t' '!/^#/ && $3 != "local" {print $4}' ../../$MAP_REL | sort -u | paste -sd, -))
(cd $SCRATCH/dry && go build ./... && go vet ./... && GOOS=windows go vet ./internal/e2e/ && GOOS=darwin go vet ./internal/e2e/)
sh tools/e2etool/audit.sh final $SCRATCH/dry-audit $SCRATCH/dry/internal/e2e
```

Expected: build and vet silent; the audit's last line `audit: identical`; `(cd $SCRATCH/dry/internal/e2e && ls m[0-9]*_test.go vlc_test.go)` → No such file or directory for both; `(cd $SCRATCH/dry && go test -count=1 -list '.*' ./internal/e2e/ | grep -vc '^ok')` → 174. Fix the tool until this holds, then `git worktree remove --force $SCRATCH/dry`.

- [ ] **Step 8: Commit.**

```bash
git add tools/e2etool docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv
git commit -m "test(e2e): add the M6t move and audit tool"
```

### Task 2: Rename everywhere, CI and scripts, and the naming guard

**Files:**
- Create: `internal/e2e/naming_test.go`
- Modify: every `internal/e2e/*.go` (by the tool), `internal/e2e/m62_test.go:844,968,1296,1415` (by hand), `internal/server/dvr_test.go:558`, `.github/workflows/ci.yml`, `scripts/test-nvenc.sh`

**Interfaces:**
- Consumes: `rename` (Task 1).
- Produces: every new name of the map in the code; `TestNamingNoMilestoneIdentifiers`, `TestNamingRefsExist` (Task 11 adds a third to the same file).

- [ ] **Step 1: Write the guard tests** in `internal/e2e/naming_test.go` (overview comment per D5):
  - `TestNamingNoMilestoneIdentifiers`: parses every `.go` file of the package directory; collects every `FuncDecl` name (methods included), and every `TypeSpec` and `ValueSpec` name at any depth; `assert.Empty` of those matching `^(Test|Benchmark|test)?[mM][0-9]+[a-z]?[0-9]*[a-z]?([A-Z_]|$)` and not starting with `m3u8`/`M3U8`, the message listing `file:line name`.
  - `TestNamingRefsExist`: reads `../../.github/workflows/*.yml`, `../../Makefile` and `../../scripts/*.sh`; collects tokens `\bTest[A-Z][A-Za-z0-9_]*`; collects the names of the top-level `func Test…` declarations of every `_test.go` under `../..`, parsed with `go/parser` (so a test name inside a string, as in `tools/e2etool`'s fixtures, never counts) and skipping `.git`, `node_modules`, `dist`, `tools` and `testdata`; `require.NotEmpty` of both sets; `assert.Empty` of the tokens that are neither a test name nor a prefix of one, except `TestX` (the Makefile's placeholder in `ARGS='-run ^TestX$ …'`), the message listing `file: token`.
  - `naming_test.go` cites no old name of the map (its regexps and messages are generic), and `rename -dir` skips it anyway.

- [ ] **Step 2: Run them.** `go test -count=1 -run '^TestNaming' ./internal/e2e/` → `TestNamingNoMilestoneIdentifiers` FAILs listing `m5a`, `TestM5aRoles`, …; `TestNamingRefsExist` passes (the old names still exist). After Step 3's `-dir` rename alone it would fail on `ci.yml`'s and `test-nvenc.sh`'s old names: that is what it guards.

- [ ] **Step 3: Rename.**

```bash
cd tools/e2etool
go run . rename -map ../../docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv -dir ../../internal/e2e
go run . rename -map ../../docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv -text ../../.github/workflows/ci.yml ../../scripts/test-nvenc.sh
```

Then the edits the tool cannot make:
  - `ci.yml`'s two "TestM2c scenarios" lines, and `test-nvenc.sh`'s `'^TestM4cNVENC'` and "TestM4cNVENC* scenarios" (D4). Check that `E2E_TESTS` reads exactly as in D4.
  - Four doc comments in `internal/e2e/m62_test.go` that name their methods by stale names found in no map row: line 844 `m62Rebuild` → `rebuild`, 968 `m62LiveSeq` → `liveSeq`, 1296 `m62Master` → `master`, 1415 `m62OneEpoch` → `oneEpoch` (each comment's first word becomes the method declared under it).
  - `internal/server/dvr_test.go:558`: first `git grep -n 'TestServerDVRPlayAuthGate'` → no output (no collision), then rename `TestM64GateDVR` → `TestServerDVRPlayAuthGate`; `go test -count=1 -run '^TestServerDVRPlayAuthGate$' ./internal/server/` → ok.

- [ ] **Step 4: Format and run the guard.** `golangci-lint fmt ./internal/e2e/...`; `go test -count=1 -run '^TestNaming' ./internal/e2e/` → ok.

- [ ] **Step 5: Verify.**
  - The gate (with `audit.sh partial`).
  - `git grep -nE '\bTestM[0-9]' -- internal/e2e .github scripts Makefile` → no output.
  - `go test -count=1 -list '.*' ./internal/e2e/ | grep -vc '^ok'` → 176 (174 + the two guards).
  - CI's existence check, locally: `E2E_TESTS="<D4 list>"; listed=$(go test -list '.*' ./internal/e2e/ ./internal/transcode/); for n in $E2E_TESTS; do echo "$listed" | grep -qx "$n" || echo "missing $n"; done` → no output.
  - `git grep -noE '\b(Test|test)?[mM][0-9]+[a-z]?[0-9]*[a-z]?[A-Z]\w*' -- internal/e2e ':!internal/e2e/naming_test.go'` prints only these matches: `M3U8` (3), `M4V` (1), `M5B1` (3), `M5D` (12), which are media-format names or string payloads; none of `m62Rebuild`, `m62LiveSeq`, `m62Master`, `m62OneEpoch` (fixed in Step 3). `git grep -n 'TestM64GateDVR' -- internal cmd pkg` → no output. Comment lines where the rename produced an awkward phrase (`git diff -U0 | grep -E '^\+\s*//' | grep -E '\b(\w+) \1\b'`) are fixed by hand.

- [ ] **Step 6: Commit.**

```bash
git add internal/e2e internal/server/dvr_test.go .github/workflows/ci.yml scripts/test-nvenc.sh
git commit -m "test(e2e): drop milestone prefixes from test and helper names"
```

### Task 3: Shared helpers into `helpers_<area>_test.go`

**Files:**
- Create: `internal/e2e/helpers_fixtures_test.go`, `helpers_outputs_test.go`, `helpers_packager_test.go`, `helpers_peers_test.go`, `helpers_pipeline_test.go`, `helpers_server_test.go`, `helpers_sessions_test.go`, `helpers_transcode_test.go`, `helpers_webhooks_test.go`
- Modify: every `internal/e2e/m*_test.go` that gives a helper (per D1's table), `internal/e2e/autopublish_test.go`, `internal/e2e/vlc_test.go`

**Interfaces:**
- Consumes: `move` (Task 1); the names of Task 2.
- Produces: the 530 shared units in the nine helpers files (unit counts in D1). Tasks 5 to 10 move only what is left.

- [ ] **Step 1: Move.**

```bash
cd tools/e2etool && go run . move -map ../../docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv -dir ../../internal/e2e \
  -to helpers_fixtures_test.go,helpers_outputs_test.go,helpers_packager_test.go,helpers_peers_test.go,helpers_pipeline_test.go,helpers_server_test.go,helpers_sessions_test.go,helpers_transcode_test.go,helpers_webhooks_test.go
```

- [ ] **Step 2: Overview comments.** Each helpers file gets D5's overview. Free comments that travelled with a helper but describe a source file's scenarios (for example `m5a_test.go`'s "The M5a scenarios run the whole server…" if it followed a helper) go back above the first remaining unit of their source file, unchanged; the audit ignores comments.

- [ ] **Step 3: Format, then the gate.** `golangci-lint fmt ./internal/e2e/...`, then the gate with `audit.sh partial` → `audit: identical`. Also `vlc_test.go` and the `m*` files still build (the gate's `go vet` covers it).

- [ ] **Step 4: Commit.**

```bash
git add -A internal/e2e
git commit -m "test(e2e): move shared helpers into helpers files by area"
```

### Task 4: Documentation references

**Files:**
- Modify: `docs/REBUILD_PLAN.md`, `CLAUDE.md`, `testdata/fixtures/README.md`, `testdata/peers/Dockerfile.vlc`

**Interfaces:**
- Consumes: `rename -text` (Task 1).
- Produces: docs that name the new tests.

- [ ] **Step 1: Rename the text.** `cd tools/e2etool && go run . rename -map ../../docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv -text ../../docs/REBUILD_PLAN.md ../../CLAUDE.md ../../testdata/fixtures/README.md ../../testdata/peers/Dockerfile.vlc`.

- [ ] **Step 2: The group references** of D4 in `docs/REBUILD_PLAN.md`, by hand. Set the M6t row's status to `M6t ([plan](superpowers/plans/2026-12-07-m6t-e2e-refactor.md), in progress)`.

- [ ] **Step 3: CLAUDE.md's convention.** Under `## Conventions`, add: "- `internal/e2e` files are named by feature or protocol (`rtmp_input_test.go`, `dvr_test.go`, …), never by milestone; helpers used by several features live in `helpers_<area>_test.go`; build-tagged twins end in `_unix_test.go` / `_other_test.go`. Test and helper names carry no milestone prefix; `naming_test.go` enforces the names, and checks that every test name in CI, the Makefile and the scripts exists."

- [ ] **Step 4: Verify.** `git grep -nE '\bTestM[0-9]' -- docs/REBUILD_PLAN.md CLAUDE.md README.md testdata` → no output. `git diff --stat` touches only the four files.

- [ ] **Step 5: Commit.**

```bash
git add docs/REBUILD_PLAN.md CLAUDE.md testdata/fixtures/README.md testdata/peers/Dockerfile.vlc
git commit -m "docs: name the end-to-end tests by feature"
```

### Tasks 5 to 10: feature moves

The awk check (the program of `scripts/test-ci-peers.sh`, run on a directory `D`):

```bash
find D -maxdepth 1 -name '*_test.go' -exec awk '
	FNR == 1 { name = "" }
	match($0, /^func Test[A-Za-z0-9_]+\(/) { name = substr($0, 6, RLENGTH - 6) }
	/testpeer\.FFmpeg8\(/ && name != "" { print name; name = "" }
' {} + | sort -u
```

Each of these tasks is the same four steps over its own files; the table gives the files and the overview source.

| Task | Sources (removed at the end) | `-to` targets | Overview comments from |
|---|---|---|---|
| 5 Inputs | `m1`, `m2a`, `m2b`, `m2c` | `core_test.go,ts_inputs_test.go,failover_test.go,rtmp_input_test.go,rtsp_input_test.go` | `m1` → core; `m2a` → ts_inputs and failover; `m2b` → rtmp_input; `m2c` → rtsp_input |
| 6 Outputs | `m3a`, `m3b1`, `m3b2`, `m3b3`, `vlc`, `m5c2a` | `hls_dash_test.go,rtmp_output_test.go,rtsp_output_test.go,outputs_test.go,peers_test.go,srt_test.go,secrets_test.go` | `m3a` → hls_dash; `m3b1` → rtmp_output; `m3b2` → rtsp_output; `m3b3` → outputs; `vlc` → peers; `m5c2a` → srt and secrets |
| 7 Transcode | `m4a`, `m4b`, `m4c`, `m4c_nvenc` | `transcode_test.go,abr_test.go,picture_test.go,nvenc_test.go` | one to one |
| 8 Control plane | `m5a`, `m5b1`, `m5b2`, `m5c1`, `m5c2b` | `api_test.go,live_edits_test.go,audio_language_test.go,tls_test.go,srtp_test.go` | one to one |
| 9 Options, VOD, DVR | `m5d`, `m61`, `m61_unix`, `m61_other`, `m62`, `m62_unix` | `input_options_test.go,vod_test.go,vod_unix_test.go,vod_other_test.go,dvr_test.go,dvr_unix_test.go` | one to one; `vod_unix`/`vod_other` get one sentence ("vodMkfifo where FIFOs exist." / "vodMkfifo skips: FIFOs need Unix.") |
| 10 Events | `m63`, `m64` | `webhooks_test.go,sessions_test.go` | one to one |

**Files (per task):** Create the task's targets in `internal/e2e/`; Delete its sources (`internal/e2e/<source>_test.go`).

**Interfaces:**
- Consumes: `move` (Task 1); the helpers files of Task 3 (unchanged by these tasks).
- Produces: the task's feature files with the Tests of D1.

- [ ] **Step 1: Move.** `cd tools/e2etool && go run . move -map ../../docs/superpowers/plans/2026-12-07-m6t-e2e-map.tsv -dir ../../internal/e2e -to <the task's targets>`. Then `ls internal/e2e/<each source>_test.go` → No such file or directory.

- [ ] **Step 2: Overview comments** per D5, from the sources in the table's last column; a file with several sources (`ts_inputs`, `failover` in Task 5; `hls_dash`, `peers`, `srt`, `secrets` in Task 6) opens with its D5 line; a free comment that describes one Test stays above that Test.

- [ ] **Step 3: Format, then the gate** (`audit.sh partial` → `audit: identical`). Task 6 also: the ffmpeg 8 host rows, found as `scripts/test-ci-peers.sh` finds them (the awk check above), print exactly `TestHLSFFmpegAcrossGap`. Task 9 also: `head -1 internal/e2e/dvr_unix_test.go internal/e2e/vod_unix_test.go internal/e2e/vod_other_test.go` → `//go:build unix`, `//go:build unix`, `//go:build !unix`.

- [ ] **Step 4: Commit.** `git add -A internal/e2e && git commit -m "test(e2e): <feature> tests by feature"` with `<feature>` the task's name (inputs, outputs, transcode, control plane, input options, VOD and DVR, webhooks and sessions).

Wave 4 runs Tasks 5, 6 and 7 at once and wave 5 Tasks 8, 9 and 10, each in its own worktree from the branch tip; after a wave's merge, rerun the gate on the merged tip.

### Task 11: Final proof, guards and cleanup

**Files:**
- Modify: `internal/e2e/naming_test.go`, `internal/e2e/doc.go`, `docs/REBUILD_PLAN.md`, `CLAUDE.md`
- Delete: `tools/e2etool/`

**Interfaces:**
- Consumes: `audit` and `runs` (Task 1), every earlier task.
- Produces: the permanent guard `TestNamingFiles`; the recorded proof.

- [ ] **Step 1: Write `TestNamingFiles`** in `naming_test.go`: for every `.go` file of the package, `assert.Regexp` `^[a-z0-9]+(_[a-z0-9]+)*\.go$`, `assert.NotRegexp` `^m[0-9]`; a file whose first line is `//go:build unix` ends in `_unix_test.go` and one with `//go:build !unix` in `_other_test.go`. Run `go test -count=1 -run '^TestNaming' ./internal/e2e/` → ok (it would fail at the base: `m1_test.go`). In `CLAUDE.md`'s bullet of Task 4, "enforces the names" becomes "enforces the names and the file names".

- [ ] **Step 2: `doc.go`.** Package comment: "Package e2e runs the media core and the whole server end to end. Its files are named by feature or protocol (`ts_inputs_test.go`, `rtmp_output_test.go`, `dvr_test.go`, …); helpers that several features use live in `helpers_<area>_test.go`, and build-tagged twins end in `_unix_test.go` or `_other_test.go`. naming_test.go keeps file and identifier names free of milestones."

- [ ] **Step 3: The final audit.** `sh tools/e2etool/audit.sh final $SCRATCH/final` → `audit: identical`; `ls internal/e2e` → exactly D1's files plus `doc.go` and `naming_test.go`; `go test -count=1 -list '.*' ./internal/e2e/ | grep -vc '^ok'` → 177. Keep `$SCRATCH/final/inventory-head.txt` (it leaves out `naming_test.go`'s Tests) and note its totals (Tests, subtests, assertion calls) for Step 7; they equal `inventory-base.txt`'s.

- [ ] **Step 4: Nothing else changed.** D2 item 5's `git diff --stat` → empty.

- [ ] **Step 5: The ffmpeg 8 host rows** (Review Focus 4): the awk check (Tasks 5 to 10) on `internal/e2e` prints `TestHLSFFmpegAcrossGap`, as it does on `$SCRATCH/final/base/internal/e2e`. Then on the host: `OS_REQUIRE_PEERS=1 go test -race -count=1 -v -run '^TestHLSFFmpegAcrossGap$' ./internal/e2e/ | grep -- '--- PASS: TestHLSFFmpegAcrossGap'` → one line (a skip, or no ffmpeg 8, fails the step).

- [ ] **Step 6: Coverage and time** (D2 items 3 and 4). Build the transcoder once: `make ostranscoder` (uses the cached FFmpeg). Base tree: `git worktree add $SCRATCH/base $(cat tools/e2etool/BASE)`. In each tree, one run at a time:

```bash
mkdir -p dist/m6t
pkgs=$(go list -deps -test -f '{{.ImportPath}}' ./internal/e2e | grep '^github.com/ntt0601zcoder/open-streamer/' \
  | grep -v -e '/internal/e2e' -e ' ' -e '\.test$' | sort -u | paste -sd, -)   # compute once, in the head tree; 57 packages at 5915247
OS_TRANSCODER=<head tree>/dist/ostranscoder-amd64/ostranscoder sh scripts/test-ci-peers.sh \
  -shuffle=off -timeout=60m -json -skip '^TestHLSFFmpegAcrossGap$' -coverpkg=$pkgs -coverprofile=/src/dist/m6t/<run>.out ./internal/e2e/ > $SCRATCH/<run>.json
cp dist/m6t/<run>.out $SCRATCH/
```

Use the same `$pkgs` in both trees. Runs: `base-1`, `base-2` in the base tree, `head-1` in the head tree. Then `cd tools/e2etool && go run . runs -base $SCRATCH/base-1.out,$SCRATCH/base-2.out -head $SCRATCH/head-1.out -base-json $SCRATCH/base-1.json,$SCRATCH/base-2.json -head-json $SCRATCH/head-1.json` → exit 0. On a lost block, run `head-2` and pass both head runs; a block still lost is BLOCKED. On a time failure, run `base-3` and `head-2` and pass all runs; a second time failure is BLOCKED. A test that fails only at head is rerun alone (`-run '^Name$'`) to tell load from a regression, and a regression is BLOCKED. Remove the base worktree and `dist/m6t` afterwards.

- [ ] **Step 7: Record and remove the tool.** Note the tool's commit: `TOOL=$(git log -1 --format=%h -- tools/e2etool/audit.go)`. In `docs/REBUILD_PLAN.md`, the M6t row's status becomes `M6t ([plan](superpowers/plans/2026-12-07-m6t-e2e-refactor.md), done)`. Its last column keeps its criteria, drops "Not yet planned (user, 2026-12-06). Proposed:", and appends "Proved by `e2etool audit` (`tools/e2etool` at commit <TOOL>, removed after the proof: every unit token-identical to the base, the inventory of <N> Tests, <S> subtests and <A> assertion calls identical), the coverage of the packages e2e exercises (no stable block lost; <base %> → <head %>), the e2e package's time (<base s> → <head s>), and `TestNamingNoMilestoneIdentifiers`, `TestNamingRefsExist` and `TestNamingFiles`", with the measured numbers. Then `git rm -r tools/e2etool`, and the gate's first five lines and `go test -count=1 -run '^TestNaming' ./internal/e2e/` once more.

- [ ] **Step 8: Commit.**

```bash
git add -A internal/e2e docs/REBUILD_PLAN.md CLAUDE.md tools
git commit -m "test(e2e): close M6t with the naming guard and the recorded proof"
```

When the PR's CI has run, add its `test` and `transcode-e2e-arm64` durations beside the last `rebuild` run's to the PR description (D2 item 4).
