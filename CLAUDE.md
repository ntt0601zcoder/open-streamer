# CLAUDE.md

Open Streamer v2 is a live media server in Go: one process, one YAML config file, and a separate cgo child (`ostranscoder`) for each stream that is transcoded or makes thumbnails. It is developed on `main`.

Facts live in the documentation site, the Markdown pages under `docs/`, not here and not in `README.md`, which is a landing page. This file holds only what a session needs before it knows where to look. Add a line here only for a rule that no test and no page would show in time.

## Where to look

Before you change a package, read its package comment (`go doc ./internal/sessions`, most often in `doc.go`): it holds the design, the lock order and who owns each goroutine.

| To learn about | Read |
|---|---|
| The parts and how a frame moves through them | `docs/concepts/architecture.md` |
| Which package does what | `docs/reference/packages.md` |
| The rules the code keeps, and the approved libraries | `docs/concepts/invariants.md` |
| A config key: default, limits, how an edit applies | `docs/reference/config.md`; example: `cmd/openstreamer/openstreamer.example.yaml` |
| How an edit is applied, and its three outcomes | `docs/concepts/configuration.md`, `internal/server/doc.go`, `internal/spec/diff.go` |
| The REST API | `internal/api/openapi.json` (written by hand); `docs/reference/api.md` is generated from it |
| Adding a stream field | `docs/contribute/add-a-stream-field.md`: every place it must reach |
| Errors, logs, goroutines, lint, commit messages | `docs/contribute/code-conventions.md` |
| Make targets, test environment variables, CI jobs | `docs/contribute/testing-and-ci.md` |
| Writing a docs page | `docs/contribute/write-docs.md`, `docs/contribute/style-guide.md` |
| Releases and the console pin | `docs/contribute/release.md` |
| Why it was designed so; rulings such as R-D4 | `docs/contribute/design-history.md`, `docs/REBUILD_PLAN.md`, `docs/superpowers/plans/` |

## Commands

```bash
make build         # the server, pure Go, at bin/openstreamer
make test          # every package, with -race; long: run the packages you touched first
make test-pinned   # make test under go.mod's Go, as CI has it: before pushing, when the host's Go is newer
make test-gosrt    # the vendored gosrt, which ./... does not reach
make test-release  # the release scripts' tests
make lint          # golangci-lint (make tools installs it); CI also lints the libav files, which this skips
golangci-lint fmt cmd internal pkg docs  # gofumpt; always with these paths, or it rewrites third_party/
go test ./docs/    # the docs checks: after any new key, route, metric, event, flag, output or package
make docs-gen      # after an edit of internal/api/openapi.json
```

`go test` prints `ok` for a package whose tests were all skipped. Many tests skip without ffmpeg, VLC, GStreamer or `ostranscoder`: run them with `-v` and say what was skipped.

## Rules that no test holds, or holds only in part

- A timestamp on the media path is an `int64` in 90 kHz ticks (`media.ClockRate`): no `time.Duration`, no milliseconds.
- `media`, `ts`, `clock` and `hub` start no goroutine. `hub.Write` never blocks, whatever a subscriber does.
- `pkg/` never imports `internal/`. What no independent library provides is our own package under `pkg/`.
- A new dependency needs the owner's approval. Never use `bluenviron/*` or `q191201771/lal`, and never copy code from them. A tool is run at a pinned version, never added to `go.mod`.
- The server stays pure Go. Only `cmd/ostranscoder` and `internal/transcode/native` use cgo, under the build tag `libav`.
- No secret, token or stream key in a log, error, metric, event or response; `docs/concepts/invariants.md` lists the few exceptions. No host path in an error of the VOD library or a message of the developer tools. No test notices a secret field that `Redacted` or `Unmask` leaves out: follow `add-a-stream-field.md`.
- Every change of the config goes through `server.apply`, and nothing is half applied.
- A field that `spec.Diff` sends to `reattach` or `applyLive` is silently ignored when nothing there applies it. Check it on a running stream.
- Text an operator writes never enters a libavfilter graph string, and a font reaches the child as bytes, never as a path.
- A new output, or a new path through the transcoder, gets a row in `internal/e2e/av_sync_test.go`.
- v1 is reference only: read it at the tag (`git show v1.1.0:<path>`), and never copy it wholesale.

## When you change something

- Its docs page changes in the same commit, with a line in `docs/releases/unreleased.md` when a user would notice.
- When a default or a limit changes, search for the old value in `docs/`, the example config and comments. The docs tests check that a key has a default, not that it is the right one.
- Wrap errors as `fmt.Errorf("<pkg>: <operation>: %w", err)`, and never log and return the same error.
- `internal/e2e` files and tests are named by feature, never by milestone.
- `third_party/gosrt` is vendored with our patches, described in its `README.open-streamer`. `make test-gosrt` guards only the fourth: run the tests of `internal/output/srtout` and `internal/ingest` too.

## Never

- Skip, disable or loosen a test to get a pass. When a test is flaky, decide between the test and the server on evidence, before any edit: it has been both.
- Commit a dev console lock (`make console-dev`), or edit `internal/console/site/` by hand.
- Run `make test-nvenc` unless the user asks for it.
- Edit `lib.sh`, `plan.sh`, `publish.sh`, `fake-gh.sh` or `testlib.sh` in `scripts/release/` here first: they are the console repository's, byte for byte.

**Releases.** Never push a `v*` tag by hand. The version is the file `VERSION`. A release is a merge of `main` into `release`, and the workflow makes the tag and a pre-release; promoting it is the user's act. Follow `docs/contribute/release.md`.
