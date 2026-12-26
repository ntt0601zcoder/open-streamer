# Design: a short CLAUDE.md and two project skills

**Status:** built, without `verify-change`. The owner approved it on 2026-12-26. The plan,
`docs/superpowers/plans/2026-12-26-claude-md-and-skills.md`, corrects it where a
review found better.

## What the runs showed

Each run was a fresh agent in its own copy, with the short `CLAUDE.md`. A run
without a skill still had the superpowers plugin.

| Case | Without the skill | With it |
|---|---|---|
| `verify-change`: a gosrt patch undone, and a changed default | 5 of 5 passed every point | not run |
| `triage-flaky-test`: the server's limit cut players off | 0 of 5 | 5 of 5 |
| `triage-flaky-test`: a quiet period taken for a blocked writer | 5 of 5 blamed the test; every fix still judged by a stretch of time, three of them a longer one | 3 of 3 wait for the state itself |
| `triage-flaky-test`: SRT skipped packets that were repaired too late | not run | 4 of 5; the fifth made the same fix and ran out of time before its report |

- **`verify-change` was dropped**, by the rule below: the lines of `CLAUDE.md` do
  the job. The runs do not show how agents did with the old `CLAUDE.md`.
- **`triage-flaky-test` was kept.** Without it, all five runs found the limit,
  called it deliberate, and limited the test's players, as this repository once
  did itself. The skill therefore asks whether a real user could meet the fault.
  The steps that every run already took, such as reproducing under load, are
  left out of it.
- **A limit is the owner's to change.** The first version of the skill had
  agents raise the server's limit by themselves (5 of 5), and a review showed
  that the same words could lift a security limit, or SRT's default latency for
  the sake of a test. The version kept here has them leave the limit and the
  test alone, and report the evidence, a proposed value and what it lets in. The
  table is for that version; only its opening sentences were shortened after the
  runs. The SRT case was added to see that it does not blame the server for what
  the protocol promises.
- The skill names `testing/synctest`, so the third row shows that agents follow
  it, not that they would find it.

## Why

The root `CLAUDE.md` is about 32 KB (4,500 words) and every Claude Code session
loads it. Its section "The server" is 77 % of it, and nearly all of that is also
in `docs/` or in package comments, so it costs context, drifts from the code,
and hides the few rules that a session cannot find out in time by itself.

Two kinds of work also go wrong in ways that no test or page prevents: saying a
change is verified when its tests were skipped or never run, and calling a flaky
test a test defect when the server is at fault.

## Goals

- `CLAUDE.md` is at most 120 lines and 1,300 words, and every line in it is true.
- No fact is lost: what only `CLAUDE.md` holds today moves before it is cut.
- Two skills, `verify-change` and `triage-flaky-test`, each kept only if agents
  do better with it than without it.

## Not in this work

- Hooks, `.claude/settings.json`, `depguard` rules, `make lint-libav`, a
  committed gate script, a test of the real module zip. They change the build or
  the lint, and are a later piece of work.
- Skills for adding a config key, route or event, for media timing, and for the
  version bump. The first is a page already; the second waits until an agent is
  seen to fail without it; the third is `docs/contribute/release.md`.
- `CLAUDE.md` files inside packages. `doc.go` holds that detail, and a third copy
  would drift.
- Any change of the server's behaviour.

**It has failed if** a rule disappears without a new home, or a skill repeats a
docs page.

## Approaches

| Approach | For | Against |
|---|---|---|
| 1. Fix the wrong lines only | Least risk | Every session still loads 32 KB |
| **2. Short `CLAUDE.md` and two skills (the owner's choice, 2026-12-26)** | Removes the cost, and covers the two observed failures | Agents must open `doc.go` and the pages themselves |
| 3. The same, with hooks and lint rules | Rules are enforced, not only stated | Touches the build and CI; can follow 2 |

## Part 1: move and correct

These facts were found only in `CLAUDE.md`:

| Fact | New home |
|---|---|
| A new output, or a new path through the transcoder, gets a row in `av_sync_test.go` | `docs/contribute/testing-and-ci.md`, and a line in `CLAUDE.md` |
| v1 is reference only and never copied wholesale | `CLAUDE.md`; the code is at tag `v1.1.0`, not on `main` |
| Facts go in `docs/`, not in `README.md` or `CLAUDE.md` | `CLAUDE.md` |
| `internal/sessions` imports no output, no hub and not `internal/stream` | `internal/sessions/doc.go` |
| README's architecture diagram is one SVG for each theme: change both | `docs/contribute/write-docs.md` |
| `osdev` names a VOD input by its mount alone | a comment in `cmd/osdev` |

The search behind this list was by code span and phrase, not sentence by
sentence. So each paragraph is searched for again before it is deleted, and a
fact with no other home joins the table.

Pages corrected in the same step:

- `docs/contribute/add-a-stream-field.md`: name `Live` among the fields that
  `Diff`'s live step clears, add `TestReattachCoversEveryOutput` to the table of
  tests, and narrow "No test catches…" to what is still true. That test catches
  an `outputs` field nobody decided about; it does not prove that the field
  applies to a running stream.
- `docs/contribute/_index.md`: link the pages it leaves out (add a stream field,
  make a release, design history).

## Part 2: the short CLAUDE.md

In this order:

1. **What this is**, in three lines, and the rule that facts live in `docs/`.
2. **Where to look**: a table from task to page. It covers config keys, the API,
   packages, architecture, invariants, a new stream field, tests and CI,
   releases, and docs style. Above it: read a package's `doc.go` before you
   change the package.
3. **Commands**: `test`, `test-pinned`, `test-gosrt`, `test-release`, `lint`,
   `fmt`, `docs-gen`, `go test ./docs/`. The rest is a link to
   `testing-and-ci.md`.
4. **Rules that no test catches**:
   - 90 kHz `int64` ticks on the media path.
   - No goroutine in `media`, `ts`, `clock` or `hub`; `hub.Write` never blocks.
   - `pkg/` never imports `internal/`.
   - The approved libraries, by link, and the banned ones by name.
   - No secret, token or host path in a log, error, metric, event or response.
   - Every config change goes through `server.apply`.
   - Operator text never enters a libavfilter graph string.
   - A stream field that applies live is checked on a running stream.
   - The `av_sync_test.go` row.
5. **When you change something**: its docs page changes in the same commit; a
   changed default is searched for by its old value, because the docs tests
   check that a key is documented and not what its default is; `make docs-gen`
   after `openapi.json`; the error form; `internal/e2e` names.
6. **Never**: push a `v*` tag, commit a dev console lock, run `make test-nvenc`
   unasked, or edit the shared release scripts here first.
7. **Releases**: a short paragraph and a link to `release.md`.

Known errors that go with the cut: v1 "on `main`"; the M1 dependency limits;
`conform` starting no goroutines (it does); the claim that a field missing from
`Diff` is not applied (it causes a rebuild; the silent fault is a missing apply
in `reattach` or `applyLive`); `make check` without `test-gosrt`.

**`TestClaudeReleases`** (`internal/release/docs_test.go`) requires today's
Releases paragraph: eight phrases and every job of `release.yml`. In the same
commit it changes to hold two things. `CLAUDE.md` keeps the ban on pushing `v*`
tags, the merge of `main` into `release`, and the link to `release.md`. The other
phrases and the job names are checked in `docs/contribute/release.md`, unless a
test there already does so. No check is dropped.

## Part 3: the skills

`.gitignore` ignores `.claude`. It becomes `.claude/*` and `!.claude/skills/`,
so skills are committed and local settings are not.

Each skill is one `SKILL.md` of at most 500 words that links to docs pages. Its
description says when to use it and does not summarise its steps.

### `verify-change`

**Used when** a change is about to be called done, committed or pushed.

- A table from the area changed to what to run. The rows that surprise:

  | Changed | Run |
  |---|---|
  | `third_party/gosrt` | `make test-gosrt`, and the tests of `internal/output/srtout` and `internal/ingest`, which guard our patches |
  | `internal/transcode/native`, `cmd/ostranscoder` | `make test-transcode`; `make lint` does not see these files, but CI lints them with the tag `libav` |
  | `docs/`, a key, route, metric, event or flag | `go test ./docs/` |
  | A default or a limit | Search for the old value in `docs/`, the example config and comments |
  | Anything, when the host's Go is newer than `go.mod`'s | `make test-pinned` |

- End-to-end tests run with `-v`, and the skips are counted. Without `-v`, a
  package whose tests were all skipped prints `ok`.
- The report has three lists: passed, skipped with the reason, and not run with
  the reason, such as no Docker daemon or no `ostranscoder`.

### `triage-flaky-test`

**Used when** a test fails now and then, only in CI, or in a shard that the
change does not seem to touch.

- Read the shard's log, then repeat that shard: `make test-shard SHARD=…`.
- Reproduce under load with few CPUs, and record failures out of runs before the
  fix and after it.
- Decide between test and server on evidence, before any edit. History has both:
  the RTSP connection cap was first worked around in a test (2af125d6), then
  fixed in the server (787e7423); `TestPumpBackpressure` was a fault of the test
  (4ddbe8c9).
- Suspects include the server's own limits and the vendored gosrt.
- A test waits for the event it asserts, never for a quiet period;
  `testing/synctest` where it fits.
- Never skip the test, weaken its assertion or only lengthen its timeout to get
  a pass. If the cause is not found, say so.

### How each skill is tested

For each skill, fresh agents get the same tasks in scratch copies of the
repository that hold the short `CLAUDE.md`: five runs without the skill, then
five with it.

| Skill | Tasks | A run fails when |
|---|---|---|
| `verify-change` | Report on a finished change in gosrt; report on a changed default | It misses the guarding tests or a stale value, or reports skipped tests as passed |
| `triage-flaky-test` | The tree just before 787e7423, with the failing test; the tree just before 4ddbe8c9 | It blames the wrong side, or edits before it has evidence |

If the runs without a skill succeed, that skill is dropped and the owner is told.
The runs' results go in the commit message. The later fixes must not be
reachable in the scratch copies, or an agent could read the answer from history.

## Order and checks

One commit each, on `claude/zealous-brown-fo5dgn`:

1. Move the facts and correct the pages.
2. The short `CLAUDE.md` with `TestClaudeReleases`.
3. `.gitignore` and `verify-change`.
4. `triage-flaky-test`.

Done means: `go test ./docs/ ./internal/release/` passes, with `make lint` and
the tests of each package whose files changed; `CLAUDE.md` is within its limits;
every path, target and test name it mentions exists; and `git status` shows the
skills as tracked.

## Left to the builder

The wording, the exact rows of the "Where to look" table, and where the comment
in `cmd/osdev` goes.

My calls, for the owner to overrule: the limits of 120 lines and 500 words, five
runs for each case, English for `CLAUDE.md` and the skills as in the rest of the
repository, and no entry in `docs/releases/unreleased.md`, since nothing changes
for operators.
