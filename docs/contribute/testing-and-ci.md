---
title: Testing and CI
description: The test targets, the opt-in tests and the CI jobs.
type: reference
audience: [developers]
---

This page lists the Make targets that build and test Open Streamer, the environment variables that turn on the tests that need more than Go, and the jobs that CI runs on a pull request.
[Build from source](build-from-source.md) sets up a checkout, and [Code conventions](code-conventions.md) says how tests are written.

## Make targets

| Target | What it does |
|---|---|
| `make test` | `go test -race -shuffle=on -count=1 -timeout=40m ./...`: every package of the module, in random order. |
| `make test-shard` | One shard of `make test`, as CI runs it, with a coverage profile. `SHARD` names it. |
| `make test-pinned` | `make test` under the Go version of `go.mod`, through `GOTOOLCHAIN`. |
| `make test-gosrt` | The tests of the vendored gosrt in `third_party/gosrt`, a module of its own that `./...` does not reach. They run without `-race`, because one upstream test races on its own hook. |
| `make test-ci-peers` | The tests that use ffmpeg, ffprobe, VLC or GStreamer, in a container that holds the versions CI has. |
| `make test-transcode` | `go test -race -tags libav` of the two cgo packages, in the same container, with the pinned FFmpeg 8.1. `ARGS` replaces the list of packages, and may hold `go test` flags too. |
| `make test-nvenc` | The NVENC proof, on a host with an NVIDIA GPU only. It probes NVENC for each codec, runs the tests that open a device, and writes `dist/nvenc-report/report.md`. |
| `make vet` | `go vet ./...`. |
| `make lint` | `golangci-lint run ./...`. `make tools` installs the pinned `golangci-lint` v2.14.0. |
| `make fmt` | Formats `cmd`, `internal`, `pkg` and `docs` with `gofumpt`, or `gofmt` when `gofumpt` is missing. |
| `make tidy` | `go mod tidy`. |
| `make check` | `tidy`, `vet`, `lint`, `test` and `test-gosrt`, in that order. |
| `make cover` | `make test` with a coverage profile, written to `coverage.out`. |
| `make covercheck` | Checks `coverage.out` against `.testcoverage.yml`: 80 % for each file, 85 % for each package and 90 % in total. |
| `make fixtures` | Makes the media fixtures of `testdata/fixtures/` again, with `testdata/fixtures/gen.sh`. |
| `make docs-offline` | Builds this site in a container with no network. |
| `make console-smoke` | The console's browser tests against a server of this checkout, in Docker. `CONSOLE_DIR` names a checkout of the console, and defaults to `../open-streamer-console`. |
| `make console-check` | Checks the embedded console against `console.lock`, and a release lock against its release. It downloads the release. |
| `make test-release` | The tests of the release scripts, `scripts/release/*.test.sh`, and of the check that every library inside the bundled FFmpeg has its licence notice and that the bundle has its encoders, `scripts/ffmpeg-notices.test.sh`. `make test` runs them too, in `internal/release`. |

The targets that build rather than test are `make build`, `make openstreamer` and `make ostranscoder`, which [Build from source](build-from-source.md) describes.
`make docs`, `make docs-gen` and `make docs-serve` build, generate and preview this site, as [Write the docs](write-docs.md) describes.
`make console-sync` and `make console-dev` install a build of the console into `internal/console`.

### `make test-shard`

CI runs the suite once, in seven shards that run at the same time.
To repeat a failure of the job `test-shard (e2e-2-of-4)`, run that shard:

```sh
make test-shard SHARD=e2e-2-of-4
```

- `SHARD=packages-I-of-N` runs part `I` of the `N` parts of every package of no other shard.
- `SHARD=soak-I-of-N` runs part `I` of the `N` parts of `internal/soak` and the packages below it.
- `SHARD=e2e-I-of-N` runs part `I` of the `N` parts of the tests of `internal/e2e`.
- The coverage profile goes to the file that `PROFILE` names, `coverage-` and the shard's name and `.out` by default.

The parts are dealt out from the lists of packages and tests that Go prints, so a new test lands in one of them by itself, and may move others to another part.
[`osci`](../reference/cli.md#osci), in `cmd/osci`, does the work.

### `make test-pinned`

CI installs Go at the version that `go.mod` names.
When your Go is newer, a test can pass on your machine and fail in CI, so run `make test-pinned` before you push.
It sets `GOTOOLCHAIN` to that version, and Go downloads that toolchain the first time.

### `make test-ci-peers`

The tests that talk to ffmpeg, VLC or GStreamer depend on those programs' versions.
`make test-ci-peers` runs them against the versions of CI's Ubuntu 24.04: ffmpeg 6.1, VLC 3 and GStreamer 1.24.

- It builds the image `osv2-ci-peers:m4a` from `testdata/peers/Dockerfile.ci` the first time.
- It runs the tests in a throwaway container, `osv2-ci-peers-` and a process ID, on the host's network, as your user, with your Go toolchain and module cache mounted read-only.
- Without `ARGS`, it runs every package whose tests name a peer program or `internal/testpeer`.
- `ARGS` takes `go test` flags and packages, split on spaces and passed as written, such as `ARGS='-run ^TestSRTFFprobe$ ./internal/output/srtout/'`.
- It sets `OS_REQUIRE_PEERS=1`, and passes on every other `OS_` variable of your environment, except the peer-image ones and those it sets itself: `OS_FFMPEG8`, `OS_FFMPEG8_ON_HOST`, `OS_FFMPEG_CACHE` and `OS_TRANSCODER`. A program or directory those name is mounted read-only at the same path, and the variable is passed again as that absolute path.
- MediaMTX is not started, so the tests that need it skip unless its variables are set.

The rows that need ffmpeg 8 run in the container when `OS_FFMPEG8` names one.
Without it, the container skips them, and the target runs them on your host afterwards, when you give no `-run` or `-skip`.

## Environment variables of the tests

A test that needs something outside Go skips without it, so that `make test` passes on a machine with Go alone.
These variables give the tests what they need, or turn a skip into a failure.
`make test` reads none of them unless you set them, and CI sets the ones its jobs can serve.

### Peers and the transcoder

| Variable | What it does |
|---|---|
| `OS_REQUIRE_PEERS` | `1` turns a missing peer program, such as ffmpeg, VLC, GStreamer or `ostranscoder`, from a skip into a failure. CI sets it. |
| `OS_TRANSCODER` | The path of an `ostranscoder` built with the tag `libav`, for the tests that run the real child. Unset, the tests look for one on `PATH`. |
| `OS_FFMPEG8` | The path of an ffmpeg of version 8 or later, for the rows that version 6.1 cannot prove. Unset, the tests use the ffmpeg on `PATH` when it is version 8. |
| `OS_FFMPEG8_ON_HOST` | `1` makes the ffmpeg 8 rows skip. `make test-ci-peers` sets it in its container, then runs those rows on the host. |
| `OS_PEER_IMAGE` | A Docker image of VLC and GStreamer, built from `testdata/peers/Dockerfile.vlc`, for a host that lacks them. |
| `OS_PEER_FORCE_IMAGE` | `1` runs VLC and GStreamer from that image even when the host has them. |
| `OS_PEER_LIMITS` | `1` turns the skips of the known limits of VLC 3 and GStreamer into probes: fMP4 HLS across a discontinuity, HLS gaps, and a live DASH window that slides. A probe fails once the program no longer has the limit, so that an upgrade that fixes it shows. |
| `OS_CI_PEERS_IMAGE` | The image that `make test-ci-peers` uses, in place of `osv2-ci-peers:m4a`. |
| `OS_FFMPEG_CACHE` | The directory where `scripts/ffmpeg-dev.sh` keeps the pinned FFmpeg 8.1, in place of the default cache. |

### MediaMTX

| Variable | What it does |
|---|---|
| `OS_MEDIAMTX_RTMP` | The host and port of a MediaMTX RTMP listener, as the RTMP peer. CI sets `127.0.0.1:19350`, which keeps port 1935 free. |
| `OS_MEDIAMTX_RTSP` | The host and port of a MediaMTX RTSP listener, as the RTSP peer. CI sets `127.0.0.1:18554`. |
| `OS_MEDIAMTX_PULL` | `1` says that the RTSP MediaMTX was started with the paths that pull the server's own outputs, as CI starts it in its `test-shard` jobs. |
| `OS_REQUIRE_MEDIAMTX` | `1` turns a missing MediaMTX from a skip into a failure. CI sets it. |

### Ports and platforms

| Variable | What it does |
|---|---|
| `OS_TEST_BIND_1935` | `1` lets the tests of the RTMP default port bind `127.0.0.1:1935`. Only CI sets it: on a development machine, that port may belong to a running server. |
| `OS_TRANSCODE_E2E_ARM` | `1` skips the SRT and RTSP rows of `TestTranscodeMatrix`, whose peers the `arm64` job lacks. That job sets it. |

### NVENC

The tests that open an NVENC encoder are opt-in, so that a plain `make test` never opens a session on a GPU that other processes may use.

| Variable | What it does |
|---|---|
| `OS_NVENC` | `1` turns on the tests that open an NVENC device. `make test-nvenc` sets it after it checks that the GPU is free. |
| `OS_REQUIRE_NVENC` | `1` turns them on too, and turns a missing NVENC device from a skip into a failure. A test of a codec that the GPU has no NVENC encoder for still skips: `make test-nvenc` lists it in its report, and fails on any other skip. Only `make test-nvenc` sets it: CI has no GPU. |
| `OS_NVENC_SHARED` | `1` lets `make test-nvenc` run while other processes use the GPU, as a warning rather than a refusal. The session check then expects a rise of 3. |
| `OS_NVENC_MEDIA` | The directory where the NVENC scenarios record their output, and from which the VLC row plays it. |
| `OS_NVENC_FFMPEG` | The ffmpeg that makes the long-GOP clip of the NVENC scenarios. `make test-nvenc` sets it to the pinned build. Unset, the tests use the one on `PATH`. |

### The console's browser tests

| Variable | What it does |
|---|---|
| `OS_CONSOLE_SMOKE` | A checkout of the console, for `TestConsoleSmoke`. `make console-smoke` sets it. Unset, the test skips. |
| `OS_CONSOLE_SMOKE_SITE` | A built `site/` of the console, served in place of the embedded one. `make console-smoke` sets it when `console.lock` pins no release, or a prerelease. |

### Other variables

| Variable | What it does |
|---|---|
| `CI` | `TestConsoleSmoke` passes it on to the console's tests, which then refuse a test marked to run alone. |
| `UPDATE_GOLDEN` | Any value rewrites the golden files of the HTTP-TS output's tests, in `internal/output/httpts`. |

Some tests set variables for child processes of their own, and you never set them by hand.
`OS_TRANSCODE_FAKE` and the variables whose names start with `OS_TRANSCODE_FAKE_` make a test binary run as the fake transcoder of `internal/transcode/transcodetest`.
`OS_SERVER_FAKE_PROBE` makes the test binary of `internal/server` answer as a font probe, and `OS_SERVER_FAKE_ENCODERS` as an encoder probe.

## End-to-end tests

`internal/e2e` holds the tests that run whole streams and whole servers, often against real peers.
Its files and tests are named by the feature they test, such as `transcode_test.go` and `TestTranscodeMatrix`, never by a milestone.
Shared helpers live in files whose names start with `helpers_`, such as `helpers_server_test.go`.
Three tests enforce the naming.
`TestNamingFiles` refuses a milestone in a file name and a GOOS or GOARCH suffix.
It allows one build line only: `//go:build unix` in a file named `*_unix_test.go`, `//go:build !unix` in one named `*_other_test.go`, and each of those names needs its line.
`TestNamingNoMilestoneIdentifiers` refuses a milestone in an identifier.
`TestNamingRefsExist` refuses a test name in a workflow, the `Makefile` or a script that is neither a test nor the prefix of one.

`av_sync_test.go` plays a source with marks, a white flash and a tone that start together, and decodes the server's outputs.
It holds the offset between picture and sound to the source's, within 45 ms or one picture.
A new output, or a new path through the transcoder, gets a row there. No test notices a missing one.

Most of them run in `make test` and in CI's `test-shard` jobs, and skip a peer they cannot find.
The ones that need the real transcoder on `arm64` are listed by name in `ci.yml`, in the `E2E_TESTS` variable of the `transcode-e2e-arm64` job.
That job checks that each name is still a test before it runs them, so a renamed test cannot drop out of the list unseen.

## CI

`.github/workflows/ci.yml` runs on every pull request into `main`, with read access to the repository only.
The release run calls it too, on the merge commit it is about to tag, and skips `coverage` there, since the pull request into `main` passed it ([Make a release](release.md)).
Each job uses Go at the version of `go.mod`.

| Job | What it checks |
|---|---|
| `tidy` | `go mod tidy` changes neither `go.mod` nor `go.sum`. |
| `vet` | `go vet ./...`, then builds `openstreamer` for every platform of `scripts/release/platforms.txt`. |
| `lint` | `golangci-lint` v2.14.0. |
| `build-no-node` | In an image with Go and nothing else, no Node and no npm: the server builds, and the tests of `internal/console`, `internal/docsite` and `docs` pass. |
| `docs-offline` | `make docs-offline`: the site builds with no network. |
| `console-embed` | The embedded console matches `console.lock`, and the lock pins a version of the form `vMAJOR.MINOR.PATCH` whose published archive matches both. A console pre-release passes, since its tag has that form. |
| `console-smoke` | `make console-smoke`, with the console checked out at the version that `console.lock` pins. |
| `gosrt` | The tests of the vendored gosrt. |
| `transcoder-amd64` | Builds `ostranscoder` with the pinned FFmpeg 8.1 on Ubuntu 24.04, vets, lints and tests the cgo packages, and checks that the bundle runs `-version` from another directory. It uploads the bundle for the next jobs. |
| `transcoder-arm64` | The same on `arm64`, without the lint. |
| `transcode-e2e-arm64` | The end-to-end tests of `E2E_TESTS` against the `arm64` bundle and ffmpeg, with `OS_REQUIRE_PEERS=1`. |
| `test-shard` | One job for each shard of the suite: `packages-1-of-2`, `packages-2-of-2`, `soak-1-of-1`, and `e2e-1-of-4` to `e2e-4-of-4`. Each runs `make test-shard` with the `amd64` bundle, ffmpeg and a MediaMTX server for RTMP, every peer required, and uploads its coverage profile. The `e2e` shards add a pinned ffmpeg 8, VLC, GStreamer and a MediaMTX server for RTSP. `packages-1-of-2` first builds the server for Linux, Windows and macOS. |
| `test` | Every `test-shard` job passed. It fails when one failed, was cancelled or was skipped. |
| `coverage` | The same, then it merges the shards' profiles with `osci merge`, runs `make covercheck` and uploads the merged profile. |
| `govulncheck` | `govulncheck ./...`, for known vulnerabilities. |
| `govulncheck-libav` | `govulncheck -tags libav ./...`. No other job waits for it, so a newly published vulnerability does not hold the bundle or the tests back. |

The branch `main` requires `test` and `coverage`. GitHub takes a skipped check for a passed one, so both run whatever became of the shards.
To add a shard, change the names in the matrix of `test-shard`: `TestShardMatrix` fails until every part of the new number is there.

The `test-shard` jobs set `OS_TEST_BIND_1935`, `OS_REQUIRE_PEERS`, `OS_MEDIAMTX_RTMP`, `OS_MEDIAMTX_RTSP`, `OS_MEDIAMTX_PULL` and `OS_REQUIRE_MEDIAMTX`.
They set `OS_TRANSCODER` to the bundle, and the `e2e` shards set `OS_FFMPEG8` to the ffmpeg 8 they install.

### Coverage on Codecov

`.github/workflows/codecov.yml` runs on every push to `main` and shows the coverage of `main` on [Codecov](https://codecov.io/gh/ntt0601zcoder/open-streamer).
It runs no test: it takes the profile that `coverage` uploaded for the merged pull request, and sends it for the merge commit.
A push that merged no pull request, or whose profile has expired after 30 days, uploads nothing and leaves a warning in the run.

`codecov.yml`, at the root of the repository, holds the settings.
Codecov judges nothing: the thresholds are those of `.testcoverage.yml`, and `TestCodecovSettings` holds the excluded paths of the two files equal.
Codecov counts lines where `make covercheck` counts statements, so the two totals can differ a little.

## The docs checks

This site is checked by Go tests, so `make test` runs them, and CI runs them in its `test-shard` and `build-no-node` jobs.

- The tests of package `docs` read the Markdown sources. Some hold the pages to the [style guide](style-guide.md): front matter, page structure, fences, example values and words. Others check the reference pages against the code, as `TestEveryPackageListed` does for the [package list](../reference/packages.md).
- The tests of `internal/docsite` build the site, and fail on a broken link or anchor.
- `TestWireDocMatches`, in `internal/transcode/wire`, checks the [wire protocol](../reference/wire-protocol.md) page.
- The `docs-offline` job builds the site with no network.

Run them alone while you write a page:

```sh
go test -count=1 ./docs/ ./internal/docsite/
```
