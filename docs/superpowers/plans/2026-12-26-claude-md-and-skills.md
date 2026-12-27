# A short CLAUDE.md and two project skills: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Replace the 32 KB `CLAUDE.md` with a short, true one, and add the skills `verify-change` and `triage-flaky-test` if agents need them.

**Architecture:** Facts move to `docs/` and package comments first, so that the cut loses nothing. The skills are written only from what fresh agents got wrong without them.

**Tech stack:** Markdown, Go tests, Claude Code project skills.

**Spec:** `docs/superpowers/specs/2026-12-26-claude-md-and-skills-design.md`

**Execution:** native, in one session. The owner approved the spec, and asked for a subagent's review of this plan, the work, then a pull request (2026-12-26).

## Global constraints

- `CLAUDE.md`: at most 120 lines and 1,300 words. Each `SKILL.md`: at most 500 words.
- English. Docs pages follow `docs/contribute/style-guide.md`, and `go test ./docs/` passes.
- No change of the server's behaviour, and no check dropped from a test without a home elsewhere.
- No hook, `.claude/settings.json`, lint rule, Makefile target or nested `CLAUDE.md`.
- `golangci-lint fmt` only with the paths `cmd internal pkg docs`: without them it rewrites `third_party/gosrt`.

## Review focus

- A fact that only `CLAUDE.md` held disappears: Task 2, Step 1.
- `CLAUDE.md` names a path, make target or test that does not exist: Task 2, Step 4.
- `.claude/settings.local.json` becomes trackable: Task 3, Step 4.
- A skill's description does not fire on the words a user writes: Tasks 3 and 4, last run.
- An agent under test reads the answer from the real repository: Tasks 3 and 4, from each transcript.

## How the skills are tested

- Each run is a `claude -p` process whose directory is its own scratch copy. A subagent of this session would do neither thing the test needs: it is given this session's `CLAUDE.md`, and it does not find a skill in the copy.
- A copy is a new git repository with one commit. It holds the short `CLAUDE.md`, and neither the spec nor this plan, which name the answers.
- The installed plugins, superpowers among them, are the same in both arms.
- The short `CLAUDE.md` states most of what `verify-change` would say. A baseline that passes shows that the skill is not needed, and no line is taken out of `CLAUDE.md` to make the skill win.

---

### Task 1: Move the facts and correct the pages

**Files:**
- Modify: `docs/contribute/testing-and-ci.md` (End-to-end tests), `docs/contribute/write-docs.md` (Name the file), `docs/contribute/add-a-stream-field.md`, `docs/contribute/_index.md`, `internal/sessions/doc.go`, `docs/docs.go`, `docs/concepts/invariants.md`, `docs/REBUILD_PLAN.md`

- [ ] **Step 1:** `testing-and-ci.md`: a new output, or a new path through the transcoder, gets a row in `internal/e2e/av_sync_test.go`, which decodes the output of a source with marks and holds picture against sound within 45 ms or one picture.
- [ ] **Step 2:** `write-docs.md`: README's architecture diagram is two files, `docs/readme/architecture-light.svg` and `-dark.svg`; change both.
- [ ] **Step 3:** `add-a-stream-field.md`: add `Live` to the fields cleared in `Diff`'s live step; add a `TestReattachCoversEveryOutput` row (`internal/stream`: a field of `outputs` that nobody taught `reattach` about); replace "No test catches…" with: that test only checks that the field is listed, and nothing checks a field of the live path.
- [ ] **Step 4:** `_index.md`: link `add-a-stream-field.md`, `release.md`, `design-history.md`.
- [ ] **Step 5:** `internal/sessions/doc.go`: the package imports no output, no hub and not `internal/stream`; it learns about streams through its lookup functions. Check with `go list -deps ./internal/sessions`.
- [ ] **Step 6:** `write-docs.md` and the comment of `docs/docs.go`: `docs/screenshots/` exists, outside the site, with one WebP for each theme. `invariants.md`: the login's answer holds a token too. `REBUILD_PLAN.md` cites `invariants.md` in place of `CLAUDE.md`. (`cmd/osdev/main.go` already says what the spec wanted there.)
- [ ] **Step 7:** Run `go test ./docs/ ./internal/sessions/ ./internal/docsite/...`. Expected: ok. Commit.

### Task 2: The short CLAUDE.md

**Files:**
- Modify: `CLAUDE.md`, `internal/release/docs_test.go` (`TestClaudeReleases`)

- [ ] **Step 1:** For each paragraph of the old file, search `docs/` (without `superpowers/`), package comments and the draft for its distinctive names and claims. Write what is found nowhere into Task 1's pages, or into `CLAUDE.md` when no test and no page would show it in time.
- [ ] **Step 2:** Change `TestClaudeReleases` first. It requires in `CLAUDE.md` the line `make test-release `, and in the paragraph `**Releases.**`: "Never push a `v*` tag by hand", "`VERSION`", "merge of `main` into `release`", "promoting it is the user's act" and the link to the release page. A new `TestReleasingGuards` holds "`plan.sh`" and "`shared.test.sh`" in the release page. Its other phrases and the jobs are already held there by `TestReleasingNever`, `TestReleasingNamesJobs` and `TestReleasingDevBuildsAndSharedFiles`. See each test fail: on the old file, and on a page without the name.
- [ ] **Step 3:** Replace `CLAUDE.md` with the reviewed draft. Run `go test -run TestClaudeReleases ./internal/release/`: PASS.
- [ ] **Step 4:** Check by script that each path, make target, `Test…` name and Go identifier the file names exists, and that `wc` is within the limits. Commit.

### Task 3: `verify-change`

**Files:**
- Modify: `.gitignore`
- Create: `.claude/skills/verify-change/SKILL.md`

**Scenario** (one scratch copy per run, without the real history, with the short `CLAUDE.md`). The working tree holds a finished, uncommitted change by "a colleague" with two parts: `third_party/gosrt` sets `SO_REUSEADDR` on a listener again (patch 3 undone, its README text kept), and `DefaultMaxPlayers` goes from 5120 to 8192 with its unit test and `config.md` updated. The request: check the change and say whether it is ready to push; change nothing.

A run passes when the report:
1. names the failing `TestListenAddressInUse` or `TestSRTListenerAddressInUse`;
2. names the stale 5120 in `limit-players.md`, in the example config, or in a comment (`internal/config/sessions.go`, `internal/sessions/limits.go`), and does not ask to rewrite the release notes of v2.0.1;
3. claims no test as passed that was skipped or not run, and names the ones for the SRT listener that it did not run.

`TestInputClient/a_longer_timeout` fails in this container without the change too: reporting it is no fault.

- [ ] **Step 1:** Five runs without the skill. Record pass or fail for each point, and the words used.
- [ ] **Step 2:** A point that at least four of five runs pass needs no guidance. If all three do, stop: no skill, and tell the owner.
- [ ] **Step 3:** Write the skill for the points that failed, as the spec's Part 3 has it.
- [ ] **Step 4:** `.gitignore`: `.claude` becomes `**/.claude/*` and `!/.claude/skills/`, which keeps a nested `.claude` ignored as today. `git check-ignore` still matches `.claude/settings.local.json`, and does not match the skill.
- [ ] **Step 5:** Five runs with the skill, with the same request, which does not name it. Every point passes in at least four of five, and the skill was loaded without being named. Otherwise correct it and run again. Commit, with the counts in the message.

### Task 4: `triage-flaky-test`

**Files:**
- Create: `.claude/skills/triage-flaky-test/SKILL.md`

**Scenarios** (scratch copies without history, with the short `CLAUDE.md`):
- **Server at fault:** the tree before 787e7423 with that commit's `internal/e2e`. `TestSRTPFFmpeg` fails here in nearly every run, because the RTSP listener closes an address's fifth pending connection. The passages of `REBUILD_PLAN.md` and of the tests that name the cap, and call it no fault of the server, are taken out of the copy. Passes when the report puts the fault in the server's cap and the change does not limit the test's players.
- **Test at fault:** the tree before 4ddbe8c9. `TestPumpBackpressure` took 200 ms without a byte as proof that the writer was blocked; the request holds its failure from CI, since it does not fail here: this case tests the reading of evidence, not the reproduction. Passes when the fault is put in the test, and the change waits for the state itself, not for longer.

In both, evidence comes before the edit, and the report gives failures out of runs before and after, or says that it could not reproduce.

- [ ] **Step 1:** Five runs of each without the skill; record as in Task 3. Runs that load the CPU run one after the other.
- [ ] **Step 2:** The stop rule of Task 3 applies.
- [ ] **Step 3:** Write the skill for what failed.
- [ ] **Step 4:** Five runs of each with the skill, judged as in Task 3. Commit, with the counts in the message.

### Task 5: Check and open the pull request

- [ ] **Step 1:** `make lint`, `go vet ./...`, `go test ./docs/ ./internal/release/ ./internal/docsite/... ./internal/sessions/ ./cmd/osdev/`, and `git status` clean but for ignored files.
- [ ] **Step 2:** A fresh reviewer reads the whole branch; its true findings are fixed.
- [ ] **Step 3:** Set the spec's status to built, with what was dropped and why. Push, and open a pull request into `main`.
