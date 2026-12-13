---
title: Code conventions
description: How the Go code is written, from errors and locks to goroutines and lint.
type: reference
audience: [developers]
---

These conventions hold in every package of the module.
The rules about what the code may do at all, such as the media path's time base and the approved libraries, are on the [Invariants](../concepts/invariants.md) page.

## Errors

- Wrap an error with the name of the package and of the operation that failed, in the form `fmt.Errorf("wire: read: %w", err)`. The text then reads `wire: read:` and the cause, and `transcode: spawn:` in another package.
- Never both log an error and return it. The caller that decides what to do with it logs it, once.
- A condition a caller tests for is a package-level sentinel, such as `wire.ErrLimit` or `config.ErrUnreadable`, matched with `errors.Is`. Its text starts with the package's name too.
- An error never quotes a secret, a token, a password, a key or a stream key. Hide the credentials of a URL with `internal/redact` before it reaches an error.

## Logs

- Log with `log/slog`, through the logger that `internal/logging` builds. Its handler scrubs secrets from every record, but that is a net, not a licence: never pass a secret to it.
- Name a config key rather than its value when a log line is about a setting, as `transcode.BinaryKey` names `server.transcoder.binary` in place of the binary's path.

## Goroutines and locks

- Every goroutine that a package starts has an explicit way to stop: a context, a closed channel, or a `Close` that waits for it.
- Where a package takes one lock while it holds another, its comments give the order, as `internal/sessions` does for its shards. A lock that is a leaf, under which no other lock is taken, says so, as `eventfeed.Feed.mu` does.
- Code on the media path never blocks on a slow consumer. A send to a consumer is `select` with a `default` that drops or counts, as `hub.Write` does.

## Comments

- Every package has a package comment, most often in a `doc.go` file of its own. The [package list](../reference/packages.md) summarises them.
- Every top-level declaration that is exported has a comment, and every top-level comment ends with a period. `godot` checks the period, and `revive`'s `exported` rule checks the comment.
- A comment says why the code is as it is. A ruling that a comment cites, such as R-D4, is in one of the milestone plans that [Design history](design-history.md) links.

## Formatting and lint

`make fmt` formats the code with `gofumpt`, or with `gofmt` when `gofumpt` is not installed.
It leaves `third_party/` alone, which keeps upstream's code as published.

`make lint` runs `golangci-lint` v2.14.0, which `make tools` installs, with the settings of `.golangci.yml`:

| Linter | What it checks |
|---|---|
| `errcheck` | Every error is handled. It is off in test files. |
| `govet` and `staticcheck` | The usual Go checks. |
| `revive` | A comment on every exported name, under its `exported` rule. |
| `exhaustive` | A `switch` on an enum lists every value. A `default` case does not count as listing them. |
| `godot` | Top-level comments end with a period. |
| `misspell` | Common misspellings of English words. |
| `bodyclose`, `noctx` and `contextcheck` | HTTP response bodies are closed, and requests and calls carry a context. |
| `unparam`, `prealloc` and `nilerr` | Unused parameters, slices that could be allocated once, and a nil returned in place of an error. |

The formatter is `gofumpt`, with the module path of `go.mod`.

## Files for one system

Code that differs by system lives in a pair of files with build constraints, named for the systems they serve, such as `spawn_unix.go` and `spawn_other.go`.
The pair declares the same names, so the rest of the package does not know which one it got.

## Tests

- Tests use the standard library's `testing`, with `testify`'s `assert` and `require`.
- A test binds `127.0.0.1:0`, or a free high port. Only CI binds the RTMP default port, under `OS_TEST_BIND_1935`.
- A test that needs an outside program, such as ffmpeg or VLC, finds it through `internal/testpeer`. It skips when the program is missing, and fails instead when `OS_REQUIRE_PEERS=1`.
- MediaMTX is a running server, not a program, so `OS_REQUIRE_PEERS` does not apply to it. A test finds it through `OS_MEDIAMTX_RTMP` or `OS_MEDIAMTX_RTSP`, skips when the variable is unset, and fails instead when `OS_REQUIRE_MEDIAMTX=1`.
- A container a test or a script starts is named `osv2-` and a suffix, runs with `--rm`, and is stopped when the test ends.
- Coverage must stay at or above the thresholds of `.testcoverage.yml`: 80 % for each file, 85 % for each package and 90 % in total. Each path the file excludes carries a comment that says why.
- An end-to-end test lives in `internal/e2e`. A new file there is named for the feature it tests, not for a milestone.

[Testing and CI](testing-and-ci.md) lists the targets that run the tests and the variables that turn on the tests that need more.

## Commits

A commit message starts with a type and an optional scope, such as `feat(osdocs):`, `fix(api):` or `docs:`, then a summary in lower case.
A change of the code and the pages it changes go in the same commit, so that the docs tests pass at every commit.
