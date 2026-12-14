# M6r: The Release Flow Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Both repositories (`open-streamer`, the Go server, and `open-streamer-console`) release the same way: a pull request from `main` into a protected `release` branch, merged with the Merge button, makes CI cut a GitHub pre-release for the version in the tree, and the user promotes it in the Releases page.

**Architecture:**
- **One shape, two repos.** Each repo gets a `release` branch, a `release-gate` check on pull requests into it, and a `Release` workflow triggered by the push that the Merge button makes. The workflow has four jobs: `plan` refuses early, `ci` runs the repo's whole CI on that commit, `build` makes the assets with a read-only token, and `publish` creates the tag and the pre-release.
- **The guards are shell scripts, not YAML.** Every refusal lives in `scripts/release/*.sh`, POSIX `sh`, with tests that need no network: `plan.sh` reads only the local git repository, and `publish.sh` talks to GitHub only through `gh`, which the tests replace with a fake. `lib.sh`, `plan.sh`, `publish.sh` and the fake are byte-identical in the two repos; each repo's differences are in its own `repo.sh`.
- **The tagged commit is the merge commit** at the head of `release`. `plan` proves that its second parent is on `main` and that its tree equals that parent's tree, so the release holds exactly what `main` held.
- **Promotion changes a flag and builds nothing.** On the server a small `Promoted` workflow checks the promotion and is the place where M6c's docs publish attaches. The console runs nothing.

**Tech Stack:** GitHub Actions; POSIX `sh` with `git`, `gh`, GNU `tar`, `sha256sum`, `zip`, `jq`; Go 1.26.11 (the server's tests use `go.yaml.in/yaml/v3`, already in `go.mod`); Vitest for the console's workflow tests. No new dependency in either repo.

**Spec:**
1. The user's decisions of 2026-12-08, binding: `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/release-flow-decisions.md` (items 1 to 10 and the standing rules). Cited below as **D1** to **D10**.
2. The flow's evaluation (Vietnamese): `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/release-branch-flow-evaluation.md`. The plan takes section 2 (the user's flow made safe), the failure list of section 2.7 and the failure table of section 7. It does **not** take section 3's mechanism (the fast-forward push), which the user declined (D1). Cited as **E§n**.
3. The scratch-repository trial: `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/release-flow-trial.md` (run on 2026-12-08 in `ntt0601zcoder/release-flow-scratch`: the verdicts, their evidence, and 13 design consequences). Cited as **facts §<section>** (`facts §T1c`, `facts §Item 6`). See "Trial status (gate G1)" below.
4. The two repositories as read on 2026-12-08: the server at `rebuild` 29427bb (`.github/workflows/ci.yml`, `Makefile`, `scripts/`, `cmd/openstreamer`, `cmd/osconsolesync`, `internal/console/console.lock`) and the console at `origin/main` cea3864 (`.github/workflows/{ci,release}.yml`, `scripts/pack.sh`, `package.json`, `README.md`, `CHANGELOG.md`).
5. Shared constraints: `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/scripts/m6-constraints.md`.
6. Review round 1 (C1: no plan existed; C2: no trial facts existed), review round 2 (I1 to I7, M1 to M14), and the gate G1 revision with the trial's facts. See "Resolutions" and "G1 resolutions" at the end.
7. House style: `2026-12-07-m6b-console.md`.

### Trial status (gate G1)

**The trial has run (Task 1, 2026-12-08), and this revision is gate G1's first half.** Every choice that rests on a GitHub behaviour now cites the trial item that decided it, in the table "The trial" and in the rulings.

- **Verdicts.** Sixteen `shown` (T1a, T1b, T2 to T8, T10 to T16). Two `refuted`: **T1c** (GitHub published although `main` changed a workflow file during the run) and **T17** (a tag ruleset that restricts creation cannot exempt the GitHub Actions app on a personal repository). **T9** `not settled`, as fixed in advance. The controller's twelve extra items found two hazards that no T-row named: a tag without a release makes "Re-run all jobs" green and silent (facts §Item 6), and Pages refuses a deploy from a tag by default (facts §Item 12).
- **T1a is shown,** so the milestone goes on with `GITHUB_TOKEN` alone.
- **What changed** is listed in "G1 resolutions" at the end, one line per trial item.
- **Still to do before wave 1:** the review of this revision against the facts file (the second half of G1).

The rules G1 applied, as written before the trial:

- The nineteen behaviours the design rests on are listed as **T1a**, **T1b**, **T1c** and **T2** to **T17** in "The trial", each with what the plan assumed, its verdict and evidence, and what the plan does now.
- **Task 1 is the trial.** It ran in a scratch repository (D8) before any other task, and wrote the facts file of item 3 above.
- **Gate G1 follows Task 1, always.** The plan goes back to its writer and then to review, before wave 1:
  - The writer puts each verdict and its evidence (the section of the facts file) into the table "The trial", so that every choice cites the item that showed it.
  - For each verdict that is not `shown`, the writer writes the fallback into the tasks the table names. The controller does not swap fallbacks in alone: the fallbacks of T2 and T1b are redesigns, not one-line edits.
  - `not settled` counts as `refuted`, unless the user rules otherwise on that item.
  - **T1a `refuted` stops the milestone** and returns to the user: without it the flow cannot publish with `GITHUB_TOKEN`, and the only way on is a token the user must approve.
  - **T9 is the one exception.** It is recorded as `not settled` by design (the web form cannot be tried without a browser), and the plan is already written on its fallback: the README says to tick "Set as the latest release" and `promoted.sh` checks that Latest moved (now with a short retry, because Latest lagged a few seconds after an API promotion, facts §T9).
  - The revised plan is reviewed against the facts file. Wave 1 starts after that review passes.
- Nothing touches the two real repositories on GitHub before G1 has passed.

---

## Rulings (R-RL)

Each ruling ends with what it costs if it is wrong.

- **R-RL1 (scope and exit criterion).** M6r is done when all of these hold:
  1. The console has `release`, protected as R-RL3 says. `main`'s protection is untouched in both repos.
  2. In the console a merge of `main` into `release` publishes a pre-release `vMAJOR.MINOR.PATCH` with the assets of R-RL8 and `SHA256SUMS`, and publishes nothing when a guard of R-RL5 refuses.
  3. The console's `v2.0.0` is the one cut by the flow and promoted by the user; the server's `console.lock` pins its sha256; immutable releases are on in the console (D5).
  4. The server's flow is merged into `rebuild` with green CI: `VERSION`, the scripts and their tests, the three workflows, `vet`'s compile of every platform.
  5. Every guard has a test that runs without publishing (R-RL12), and each repo's README says how to release in plain steps.
  - **Not part of M6r's exit.** These need PR open-streamer#53 merged (R-RL13), which merges after M6r and M6c and before M7 (Q2, option B): the server's `release` branch and rulesets, its rehearsal, its `v2.0.0` pre-release cut by the flow, its promotion by the user, and immutable releases on in the server (Tasks 16 to 18, wave 9). M6r closes at the end of Task 15; Tasks 16 and 17 run once #53 is merged, before M7, and Task 18 runs after M7's soak.
  - *If wrong:* a criterion is added, or wave 9 moves with #53's merge if the user moves it (Q2). Nothing built is undone.

- **R-RL2 (what is tagged).** The Merge button creates a merge commit **M** on `release`: its first parent is the old head of `release`, its second parent **R** is the head of `main` at merge time (GitHub documents that no merge method fast-forwards, E§2.2 F1; the parent order, the equal trees and `GITHUB_SHA` = M are shown, T5).
  - `plan` requires: M has exactly two parents; R is an ancestor of `origin/main`; the tree of M equals the tree of R.
  - CI, the build and the tag all use M (`GITHUB_SHA` of the push). Since the trees are equal, CI on M tests exactly the files of R. M itself is a new commit: the pull request's checks ran on GitHub's test merge commit, so the release run's `ci` is the only test of M (facts §Item 9).
  - The tag `vX.Y.Z` is created on M by the release API (`gh release create --target`), with `GITHUB_TOKEN` alone (T1a shown). **The tag is on `release`, not on `main`.** `git describe` on `main` therefore never sees a v2 tag, which is why the server stops using it (R-RL6).
  - This differs from E§2.3, which tagged R and ran CI on R through a `ref` input. E§2.7 item 1 feared that a release targeting a commit that is no longer a branch head is refused (E§2.2 F3). M stays the head of `release` for the whole run, and `publish` checks that it still is. The standing rule "tag only what is on a protected branch and green" holds: `release` is protected and M is green.
  - **GitHub's workflow-file rule does not bite this flow (T1c refuted).** GitHub's REST reference says a release whose target differs from the default branch under `.github/workflows/` needs a caller authorized to modify workflows, which `GITHUB_TOKEN` cannot be. In practice the bot was refused (HTTP 403) only when **both** held: the target was reachable from **no branch**, and it differed from `main` in `.github/workflows/` (facts §T1c, four probes). A release run whose `main` gained a `ci.yml` change during the run published normally (T1c), and so did a run whose commit was no longer the head of `release` but still on it (facts §T14 step 5). M is on protected `release`, and so is every older merge commit, so the refusal cannot happen in the normal flow. The one way to meet it is a re-run of a run whose commit a reset of `release` cut off (R-RL11 rows 7 and 9), and `publish.sh`'s P4 stops that run before any write anyway.
  - *If wrong:* if the user wants tags on `main`'s own commits, `publish` targets R instead (one variable) and CI needs a `ref` input. R is on `main`, so the refusal above would not bite it either (facts §T1c).

- **R-RL3 (the `release` branch and its source rule).** Three layers, weakest first.
  1. **A ruleset** on `refs/heads/release` (exact JSON in Task 13): pull request required with 0 approvals and merge commits as the only allowed method; the status check `release-gate` required, "up to date" off; force-push and deletion blocked; no bypass actor. "Up to date" must be off because after the first release `main` is always behind `release` by the merge commits (E§2.3). This exact JSON was tried on the scratch repository, a personal public one, and it binds the owner (T3 shown; the ruleset answered `current_user_can_bypass: never`). A ruleset is used, not classic protection: only a ruleset limits the merge methods of one branch, and classic protection binds the owner only with "Do not allow bypassing" (facts §Item 8).
  2. **`release-gate`**, a `pull_request` workflow on PRs into `release`. It runs `plan.sh --pr` on the PR's test merge commit: the source must be this repository's `main`, and every refusal of R-RL5 is judged before the merge. So a forgotten bump is caught before anything lands on `release`. It runs even though `release`'s first commit has no workflow, and its checkout is the test merge commit with the base as first parent (T2 shown). GitHub has **no native rule** that limits a pull request's source branch (facts §Item 8), so this check, made required by layer 1, is the source rule.
  3. **`plan`** in the release run repeats the checks on the real merge commit. This is the layer that cannot be talked around: a merge that is not of `main` publishes nothing.
  - **What the owner sees** (the trial acted through `gh` and the REST API, not the web page, so the texts are `gh`'s; facts §T2, §T3):
    - `release-gate` red: the merge is refused (`the base branch policy prohibits the merge`), and also with the admin override (`gh pr merge --admin`, which stands for the web page's bypass box): `Required status check "release-gate" is failing`. The empty bypass list leaves the owner no way past it.
    - Squash or rebase: `Squash merges are not allowed on this repository.`, `Rebase merges are not allowed on this repository.` Only "Create a merge commit" works.
    - A direct push or force-push to `release`: `GH013 … Changes must be made through a pull request. Required status check "release-gate" is expected.` (and `Cannot force-push to this branch` for a non-fast-forward); deleting it: `Cannot delete this branch`.
  - **The limit, stated plainly (E§2.7 item 4).** A `pull_request` workflow is read from the PR's own merge commit, so a PR from another branch can carry a gate that always passes. Layer 2 stops mistakes, not intent. Layer 3 stops the release in both cases, but the bad merge is then on `release` and the branch must be reset (R-RL11 row 9).
  - **Never click "Update branch" on a release PR.** It merges `release` into `main`, and `main`'s protection does not bind the owner (`enforce_admins` is off). The README says so.
  - *If wrong:* a ruleset change is one JSON file; T3 showed the one this plan uses.

- **R-RL4 (the release workflow).** `.github/workflows/release.yml`, the same shape in both repos.
  - **Triggers:** `push` to `release`, and `workflow_dispatch` for a rehearsal. No workflow file written by this plan has a tag trigger (a tag made with `GITHUB_TOKEN` starts no workflow: shown, facts §Item 4, so everything is one run; creating `release` at its first commit started no run either, T1a). Older commits still carry tag-triggered files, and a tag pushed by hand onto one of them runs them (an owner's tag push did start `push: tags` workflows, facts §Item 4): R-RL13 and R-RL11 row 10.
  - **Token:** `permissions: contents: read` at the top. Only `publish` has `contents: write`.
  - **Concurrency:** the group is `release` for a push and `rehearsal` for a run started by hand, with `cancel-in-progress: false`. A running release is never cancelled. GitHub keeps one pending run per group, so a newer pending run replaces the waiting one, whether it is a merge or a re-run (T14 showed a merge run replaced by a re-run, and that re-run replaced by a merge run; a merge replacing a merge is the same mechanism, not seen directly). A replacing merge's commit contains the replaced one; a re-run of an old run does not, which is R-RL11 row 17. Rehearsals have their own group, so one can never replace a waiting release.
    - GitHub's concurrency settings also offer `queue: max` (up to 100 pending runs, none replaced). With it a re-run of an old run would no longer cancel a waiting newer run, but every superseded merge would run its full CI (up to an hour on the server) before P4 stops it. The plan keeps the default: one release at a time is the normal case, and row 17 says how to recover.
  - **The called CI has its own group.** The console's `ci.yml` cancels in progress by group. Its group becomes `ci-${{ github.workflow }}-${{ github.event_name }}-${{ github.ref }}`: in a called workflow both names are the caller's (T6 (iii) shown: the callee printed `Release push` in the release run and `CI pull_request` on a PR), so a release's CI, a rehearsal's CI and `main`'s push CI can never cancel one another. The server's `ci.yml` has no concurrency rule.
  - **`plan`** (about 20 s): full-history checkout, which brings `origin/main` and every tag with no extra fetch (T13 shown, push and PR runs alike), `sh scripts/release/plan.sh`, outputs `tag` and `todo`. `todo=false` (this commit is already tagged with this version) skips `ci` and `build` (T6 (iv) shown); `publish` then runs its check alone (below).
  - **`ci`**: `uses: ./.github/workflows/ci.yml`. The server passes `release: true`, which skips the `coverage` job (D7; `if: ${{ !inputs.release }}` runs `coverage` on a PR and skips it in a release, T6 (ii) shown).
  - **`build`**: read-only; checks out without credentials, downloads the artifacts CI made in this same run (the console's `site`, the server's two `ostranscoder` bundles; nothing is rebuilt that CI tested; a job after the called CI downloads its artifacts, T6 (i) shown with `upload-artifact` v7.0.2 and `download-artifact` v8.0.2. The server's bundles are uploaded by the transcoder jobs with v4.6.2 and downloaded by `build` with v8.0.2, a pair the trial did not try: the first place it is seen is the optional rehearsal on `rebuild` (R-RL13), or else Task 16 Step 5's rehearsal, before anything is published), runs `scripts/release/build.sh`, uploads one artifact `release` holding `dist/` and `notes/NOTES.md`. Its time limit is 20 minutes in the console and 45 in the server (37 cold cross-compiles take 15 to 20 minutes on a runner, then `gzip -9` of two 212 MB bundles).
  - **`publish`**: runs only for a push to `release`, in one of two modes. It checks out `scripts/release` alone, without credentials, and runs `scripts/release/publish.sh`. It builds nothing, installs nothing and runs no other repository code (E§2.7 item 9). The script is the workflow's own logic moved into a file so that it can be tested; it is from the same commit as the workflow that calls it.
    - **Publish mode** (`todo=true`, after `build` succeeded): it downloads `release` and creates the pre-release (P1 to P10 of Task 4).
    - **Check mode** (`todo=false`; any other value except `true` is refused with `the plan job gave no todo`): nothing was built. It checks that the tag GitHub holds is at this commit and that it has a public release, and writes nothing. A tag at this commit without a public release fails the run with P6's message.
    - **Why check mode exists (facts §Item 6).** In the trial a run that left a tag and no release, then "Re-run all jobs", ended **green with nothing published**: `plan` saw the tag at HEAD and answered `nothing to do`, and every later job was skipped. The rule is: **`todo=false` is green only when GitHub holds a public release for that tag at this commit; otherwise the run fails loudly.** It never finishes the release on that tag: "tag here, no public release" is a withdrawn candidate or a hand-pushed tag (next bullet), never a half-finished run, so finishing it would undo a withdrawal.
    - The job's `if` is `${{ !cancelled() && github.event_name == 'push' && github.ref == 'refs/heads/release' && needs.plan.result == 'success' && (needs.plan.outputs.todo != 'true' || needs.build.result == 'success') }}`: `!cancelled()` lets it run while `build` is skipped. The clause is `todo != 'true'`, not `todo == 'false'`: if `plan` ever succeeded with an empty or garbled `todo`, `ci` and `build` would be skipped and a `== 'false'` clause would skip `publish` too, leaving a green push run with nothing published. With `!= 'true'` that value reaches `publish.sh`, which accepts only `false` and refuses anything else (`the plan job gave no todo`). This `if` is GitHub's documented status-function behaviour, not one the trial tried: Task 13's optional Step 6 can try it on the scratch repository first, and Task 14 Step 8 tries it on the console with one "Re-run all jobs" of the published run.
  - **`rehearse`**: runs only for `workflow_dispatch`, read-only, the same script with `RELEASE_DRY_RUN=1`: it judges the built assets, reads GitHub, says what a real run would do, and writes nothing. It proves the wiring of the jobs on the real repository without publishing (T12 (a) shown: a dispatch runs `rehearse` and skips `publish`). A read-only token does not see drafts (facts §T7, information), so the dry run says nothing about drafts.
  - **Idempotent re-runs:** `publish.sh` re-checks everything `plan` checked that can have changed since (E§2.7 item 7), exits 0 without a write when the release is already public, and deletes a leftover draft of the same tag before creating again. Shown on GitHub: a write token lists a draft and deletes it by id (T7 (i)), and "Re-run failed jobs" after a failure that left a draft deleted it and published (facts §Item 6).
  - **A withdrawn candidate is never published again.** `gh release create` makes the tag only when it publishes the draft (T7 (ii) shown: a draft with both assets left no tag). So "the tag is at this commit and no release is public" is never a half-finished run: it is a candidate withdrawn as R-RL11 row 12 says, or a tag pushed by hand. `publish.sh` refuses that state in both modes.
  - **The tag's commit is read from the tag, never from the release.** When the tag already exists, `gh release create --target X` ignores X and the release still reports `targetCommitish: X` (facts §Item 6, run 48069781080). So `publish.sh` resolves the tag itself (`gh_tag`, through `git/ref/tags`) before and after the create and compares commits (P5, P10); no script reads `targetCommitish`.
  - **No other job writes to a release: a policy.** `publish` makes one `gh release create` (and deletes its own leftover drafts). No workflow edits, promotes or deletes a release. GitHub would allow it: `GITHUB_TOKEN` promoted a release in the trial (facts §T1c, run 48062592120). The policy stands because promotion is the user's act (D1), and a promotion by the bot would start no `released` event (facts §Item 3).
  - **Actions are pinned by commit**, at the pins the console's `ci.yml` already uses. In the server's `ci.yml` the two jobs whose artifacts are published (`transcoder-amd64`, `transcoder-arm64`) are pinned too, at the commits their major tags name today (Global Constraints).
  - *If wrong:* each job is one block of YAML and one script; a wrong choice changes that pair.

- **R-RL5 (the refusals).** `plan.sh` prints exactly one line on stderr and exits 1. The order is the order of the checks.

  | # | Condition | Message after `release: ` |
  |---|---|---|
  | F0 | the checkout is shallow | `the checkout is shallow: fetch the whole history` |
  | F1 | the version is not `vMAJOR.MINOR.PATCH` (no leading zero, no suffix, so no `-rc`) | `the version is not vMAJOR.MINOR.PATCH` |
  | — | the tag exists at this very commit (push mode only) | exit 0, `todo=false`, stderr `<v> is already tagged at this commit: nothing to do` |
  | F2 | HEAD is not a commit with exactly two parents | `the head of release is not a merge commit of main: merge the pull request with "Create a merge commit"` |
  | F3 | `--pr` only: the source is not this repo's `main` | `the pull request's source is not this repository's main` |
  | F4 | `main` is not fetched | `main is not in this checkout` |
  | F5 | the second parent is not an ancestor of `main` | `the merged branch is not main` |
  | F6 | the tree of HEAD differs from the second parent's | `release holds content that main does not` |
  | F7 | the tag exists (at another commit) | `<v> is already tagged: bump the version on main` |
  | F8 | the version is not above every `vMAJOR.MINOR.PATCH` tag | `<v> is not above <top>, the highest version tagged` |
  | F9 | server only: `console.lock` is not a release | `console.lock does not pin a release` |
  | F10 | server only: the lock's `MAJOR.MINOR` differs | `console.lock pins <cv>, which does not share MAJOR.MINOR with <v>` |
  | F11 | console only: no changelog section | `CHANGELOG.md has no section "## <v> (YYYY-MM-DD)"` |
  | F12 | server only: docs/releases/<v>.md is not a file | docs/releases/<v>.md is missing: rename docs/releases/unreleased.md in the bump pull request |

  - F8 compares numbers, not strings (`v2.0.10` is above `v2.0.9`). Tags of any other form (`v3.0.0-rc.1`, `vfoo`) are ignored. A burned number keeps its tag (R-RL11), so it stays counted.
  - F8 also means there is no maintenance line: once `v2.1.0` is tagged, `v2.0.4` cannot be released. This matches E§7 row 15.
  - F7 and F8 refuse before `ci` and `build` start, and a refused merge stays on `release` untagged while the next correct bump releases normally (facts §Item 7, shown).
  - The `nothing to do` exit cannot tell who made the tag, and `plan.sh` reads only the local repository. So `publish`'s check mode (R-RL4) asks GitHub: a tag at this commit without a public release (a tag pushed by hand onto the head of `release`, or a withdrawn candidate's commit) makes the run red, never green and silent (facts §Item 6; R-RL11 row 10).
  - *If wrong:* a message or a check changes in `plan.sh` and its test row.

- **R-RL6 (versions).** `vMAJOR.MINOR.PATCH` in both repos, no `-rc` (D2, D3).
  - **Console:** `package.json`'s `version`, as today. The tag is `v` + that string.
  - **Server:** a new file `VERSION` at the repository root, one line, `v2.0.0` now. The server has no version file today, and `git describe` gives `v1.1.0-984-g29427bb` on `rebuild` and can never see a v2 tag (R-RL2).
  - **How the binary gets it.** Nothing changes in Go: `cmd/openstreamer/main.go` keeps `var version = "dev"`, `openstreamer -version` prints it, and `server.Options.Version` carries it to `GET /api/v1/version`, `GET /api/v1/me`, the `openstreamer_build_info` metric and `server.started`.
    - The release build stamps `-X main.version=<VERSION's content>`, so a release binary prints exactly `v2.0.0`.
    - `make openstreamer` stamps `<VERSION>-dev+<12 hex of HEAD>` with `.dirty` appended when the work tree differs, so a development build never prints a bare release version.
    - A plain `go build` or `go test` keeps `dev`.
  - **`ostranscoder`** is not stamped: it is CI's tested artifact, used as built, and its `-version` line (`ostranscoder wire N libavcodec 62.x.y`) is matched exactly by CI.
  - **Bumping** is a normal PR into `main`: the console with `npm version X.Y.Z --no-git-tag-version`, the server by editing `VERSION`.
  - *If wrong:* a reader of `/api/v1/version` who needs a strict semver on development builds gets a build-metadata suffix; the stamp is one Makefile line.

- **R-RL7 (the server's platforms and archives).** D6: every platform the server can be built for.
  - **The list** is every target of `go tool dist list` under Go 1.26.11 for which `CGO_ENABLED=0 go build ./cmd/openstreamer` succeeds. It was found by compiling all 47 targets in a scratch copy of 29427bb on 2026-12-08:

    | Result | Targets |
    |---|---|
    | **Builds (37)** | `aix/ppc64`, `android/arm64`, `darwin/amd64`, `darwin/arm64`, `dragonfly/amd64`, `freebsd/386`, `freebsd/amd64`, `freebsd/arm`, `freebsd/arm64`, `illumos/amd64`, `linux/386`, `linux/amd64`, `linux/arm`, `linux/arm64`, `linux/loong64`, `linux/mips`, `linux/mips64`, `linux/mips64le`, `linux/mipsle`, `linux/ppc64`, `linux/ppc64le`, `linux/riscv64`, `linux/s390x`, `netbsd/386`, `netbsd/amd64`, `netbsd/arm`, `netbsd/arm64`, `openbsd/386`, `openbsd/amd64`, `openbsd/arm`, `openbsd/arm64`, `openbsd/ppc64`, `openbsd/riscv64`, `solaris/amd64`, `windows/386`, `windows/amd64`, `windows/arm64` |
    | Does not build: Go needs cgo to link it (5) | `android/386`, `android/amd64`, `android/arm`, `ios/amd64`, `ios/arm64` |
    | Does not build: the target lacks a syscall constant or socket option the server uses (5). For `plan9` the first failure is `syscall.EPIPE` undefined in `internal/output/rtspplay`; for the two `wasm` targets, the vendored gosrt's socket options | `js/wasm`, `wasip1/wasm`, `plan9/386`, `plan9/amd64`, `plan9/arm` |

    So a release has 37 archives and `SHA256SUMS`: 38 assets. A stripped `openstreamer` is 18.9 MB, 7.3 MB gzipped (measured for `linux/amd64`).

  - **The list lives in `scripts/release/platforms.txt`**, one line per platform: `name GOOS GOARCH [VAR=value]`. Every target is built with Go's defaults, except `linux/arm`, built with `GOARM=6` and named `linux-armv6` as Go's own downloads are: it runs on ARMv6, ARMv7 and 32-bit ARMv8.
  - **The transcoder** (`ostranscoder`, cgo, FFmpeg 8.1) is built natively by CI's `transcoder-amd64` and `transcoder-arm64` jobs with `scripts/bundle-ostranscoder.sh`, which refuses a cross build. So it ships on `linux-amd64` and `linux-arm64` only, and needs glibc 2.39 or later (Ubuntu 24.04's). Everywhere else a stream with a ladder or thumbnails cannot run; passthrough streams can.
  - **What is tested where:**

    | Platform | Tested in CI |
    |---|---|
    | `linux-amd64` | The whole suite with the race detector, the peers (ffmpeg 6.1 and 8, VLC 3, GStreamer 1.24, MediaMTX), the transcoder's own tests, the bundle run from another directory, the console smoke test. The release binary itself is run once (`-version`), and the archive's `ostranscoder` is run from the unpacked archive. |
    | `linux-arm64` | The transcoder's tests natively, and the 26 end-to-end tests of `transcode-e2e-arm64` with the real child. The rest of the suite is not run on arm64. The release `openstreamer` is cross-compiled and not run. |
    | every other | Compiled on every pull request (`vet`'s new step) and in the release run. Never run. |

  - **Archives.** One per platform, named as v1's were: `open-streamer-<tag>-<name>.tar.gz`, and `.zip` for Windows. Each holds one directory `open-streamer-<tag>-<name>/` with `openstreamer` (`openstreamer.exe` on Windows), `LICENSE` and `openstreamer.example.yaml`. The two Linux transcoder platforms add the bundle as CI built it: `ostranscoder`, `lib/`, `LICENSE-ffmpeg/` and `LICENSE-dejavu`. The server finds `ostranscoder` next to its own executable (`transcoderBeside`), so the unpacked archive works with no setting.
  - **Deterministic:** names sorted bytewise, one fixed mtime (`SOURCE_DATE_EPOCH`, the commit's time), owner 0, modes 0755 and 0644, `gzip -n`, `zip -X`. Two runs over one input give one `SHA256SUMS`.
  - **`SHA256SUMS`** has one `sha256sum` line per archive, sorted bytewise by name.
  - **The asset list is checked before upload** against the list computed from `platforms.txt`, in `build` and again in `publish` (E§7 row 11: once immutable, a missing file cannot be added; T10 shown: `Cannot upload assets to an immutable release`, pre-releases included).
  - *If wrong:* a platform nobody wants is one line of `platforms.txt`; see open question Q3.

- **R-RL8 (the console's assets, notes and changelog).**
  - **Assets, unchanged:** `open-streamer-console-<tag>-site.tar.gz` (packed by `scripts/pack.sh` from the site CI's `verify` built), `osconsole-<tag>-linux-amd64`, `-linux-arm64`, `-darwin-arm64`, `osconsole-<tag>-windows-amd64.exe`, and `SHA256SUMS`: six files.
  - **`CHANGELOG.md`:** changes collect under `## Unreleased`. The bump PR renames that heading to `## vX.Y.Z (YYYY-MM-DD)` and adds a fresh empty `## Unreleased` above it. F11 refuses a release without the section.
  - **Notes:** the release's body is that section's text, then one line with the tarball's sha256 and the pin command.
  - **`v2.0.0` again (D4).** The entries now under `## Unreleased` move into the `## v2.0.0` section, whose date becomes the day of the re-release. The entry "A release tag must name a commit on `main`" is replaced by one that describes this flow.
  - **Server notes** are generated: the version, the embedded console's version and sha256 from `console.lock`, what each archive holds, what was tested, the `SHA256SUMS` check, and the FFmpeg build the Linux archives bundle (its release name is read from `scripts/ffmpeg-dev.sh`; the libraries are FFmpeg-Builds' GPL build and their licence files are in `LICENSE-ffmpeg/`).
  - *If wrong:* notes are text; nothing depends on them.

- **R-RL9 (promotion and "Latest").**
  - **Created as:** `--prerelease --latest=false`. GitHub's Latest, `/releases/latest` and `/releases/latest/download/…` skip a pre-release (E§2.1, documented; in the trial Latest moved only on promotion, facts §T9, §T15).
  - **Promotion** is the user's: Releases → Edit → clear "Set as a pre-release", tick "Set as the latest release", Update. Same tag, same files, same sha256. The trial promoted through the API only (T8, T10, T15: `gh release edit --prerelease=false [--latest]` as the owner, which worked), so what the web form does without the tick is still unknown (T9 `not settled`). The plan stays on T9's fallback: the README says to tick it and, on the server, `promoted.sh` checks that Latest moved, retrying for a few seconds because `/releases/latest` lagged a few seconds after the trial's promotion (facts §T9).
  - **No workflow promotes, un-promotes or edits a release: a policy, not a GitHub limit.** `GITHUB_TOKEN` can promote (facts §T1c: the bot promoted a release whose commit changes a workflow file). The policy stands because promotion is the user's decision (D1), and because a promotion by the bot starts no `released` event (facts §Item 3), so `Promoted` would not run. The shape tests hold it: only `publish` has `contents: write`, and `publish` only creates.
  - **Console: nothing runs.** No workflow listens to release events.
  - **Server: `.github/workflows/promoted.yml`** runs on `release: types: [released]` and on `workflow_dispatch` with a `tag` input, the fallback if the event does not fire. T8 is shown: the owner's promotion of a release the bot created started exactly one `released` run (no `prereleased`, `published` or `edited`), read from the tag's commit, with `GITHUB_REF=refs/tags/vX.Y.Z` and `GITHUB_SHA` the tag's commit; the bot's own tags and pre-releases started nothing (facts §T8, §Item 3). Its one job `check` runs `scripts/release/promoted.sh`: the tag is `vMAJOR.MINOR.PATCH`, its release is neither a draft nor a pre-release, and when it is the highest promoted version, Latest names it. It outputs `tag`.
  - **The hook for M6c.** M6c adds a job `docs` to `promoted.yml` with `needs: check`, which publishes the docs of every promoted release. The contract is in "Hand-over".
  - **No promote-order guard (D9).** Nothing goes red when the server is promoted before the console. The README says: console first.

  | Moment | Latest and `/releases/latest` | The tag and the asset URLs of `vX.Y.Z` |
  |---|---|---|
  | Before the merge into `release` | the previous promoted release | absent |
  | A run that fails before `publish` | unchanged | absent; the number can be used again |
  | The pre-release is published | unchanged | **public**, at their final URLs; watchers are notified. With immutable releases on, its files and tag are final at once (T10) |
  | Promoted | `vX.Y.Z` | unchanged |
  | A candidate withdrawn (release deleted, tag kept) | unchanged | the tag stays; the asset URLs answer 404, after about a minute in which they still serve the old bytes (T11) |

  - *If wrong:* if `released` stops firing, promotion needs one more click (the dispatch).

- **R-RL10 (the order between the repos).** The repos share `MAJOR.MINOR` only (D3); PATCH numbers are independent.
  - **What the server's CI accepts.** `osconsolesync -check -require-release` judges the lock's version **string** (`finalRE`: `vMAJOR.MINOR.PATCH`, no suffix) and downloads the tarball anonymously; it never asks GitHub whether the release is a pre-release (`cmd/osconsolesync/main.go`). A console pre-release has a final-form tag and a public URL, so it passes `console-embed`, and `console-smoke` checks out its tag. A draft would not: its URL answers 404.
  - **So the server may pin a console pre-release, and must,** to test the pair before either is promoted. `osconsolesync` does not change.
  - **A console change reaches a server release:**
    1. Console: PR with the change and the bump into `main`.
    2. Console: PR `main` → `release`, Merge. About 10 minutes later the pre-release `vA.B.c` is public.
    3. Server: PR into `main` that runs `make console-sync VERSION=vA.B.c SHA256=<its line in SHA256SUMS>` and bumps `VERSION` (to the same `A.B`). `console-embed` and `console-smoke` prove the pin.
    4. Server: PR `main` → `release`, Merge. About 45 to 70 minutes later (the server's CI took 24 to 45 minutes lately, then the build) the pre-release is public.
    5. The user tries the pair, then promotes the console, then the server.
  - **A server-only patch:** bump `VERSION`'s PATCH, PR into `main`, PR into `release`, Merge, promote. `console.lock` is untouched: F10 only compares `MAJOR.MINOR`.
  - **A console-only patch:** the console releases `vA.B.(c+1)` alone; `osconsole` users have it at once. The server embeds it at its next release, by re-pinning. No server release is needed.
  - **A new MINOR** must be cut in both repos, the console first, even when the console has no change: F10 refuses `VERSION` `v2.1.0` over a lock of `v2.0.x`. The console's version is in its bundle (`src/app/version.ts`), so the "number only" console release has new bytes and the server re-pins.
  - **A withdrawn console candidate** (its release deleted) turns `console-embed` red on every server PR that still pins it. The server re-pins the next PATCH.
  - **API changes** stay additive and server-first: the console's `e2e` job builds the server from a branch, and the server's `console-smoke` runs the pinned console's suite (E§4.4).
  - *If wrong:* tightening to equal versions is one comparison in the server's `repo.sh`.

- **R-RL11 (when something goes wrong).** From E§7, restated for the merge-commit flow.

  | # | Situation | What happens, and what to do |
  |---|---|---|
  | 1 | `release-gate` is red on the PR | Nothing is on `release`. Fix on `main`; the PR updates itself. |
  | 2 | CI in the release run fails on a flake | "Re-run failed jobs": same commit. No tag exists yet. |
  | 3 | CI fails on a real defect | Fix on `main`, open a new PR `main` → `release`, Merge. The number is reused: nothing was published. |
  | 4 | The upload fails half way | A draft is left, and no tag (T7). Re-run `publish` ("Re-run failed jobs"): it deletes the draft and creates again (shown, facts §Item 6). |
  | 5 | A re-run after the release is public | "Re-run all jobs": `plan` answers `nothing to do`, `ci` and `build` are skipped (T6 (iv)), and `publish`'s check mode finds the public release, prints `already public: nothing to do` and writes nothing. A re-run of `publish` alone does the same. |
  | 6 | `main` moves on during the run, whatever it changes | Nothing: the target is a commit on `release`, which GitHub accepts (T1b, T1c; also when that commit is no longer the head, facts §T14). No freeze of `main` is needed. |
  | 7 | `publish` ends with `GitHub refused the release` (HTTP 404 or 403) | **Not expected in this flow.** GitHub refused `GITHUB_TOKEN` only for a target that no branch reaches and that differs from `main` in `.github/workflows/` (facts §T1c); every merge commit of `release` is reachable. A run whose commit a reset (row 9) cut off `release` would meet it, but P4 stops that run first (`release has moved on`). Nothing is public, no tag exists, the number is free. "Re-run failed jobs" once; if it is refused again, stop and report the status: a personal access token is not a cure this plan offers. |
  | 8 | Two merges close together | The second run waits for the first (T14). The first stops at `publish` (`release has moved on`); the second publishes. |
  | 9 | A wrong branch, a squash, or a direct commit lands on `release` | `plan` refuses; nothing is tagged. `release` is dirty and every later run fails F6. The owner disables the ruleset, resets `release` with a force-push, and enables the ruleset (T16 shown, by API). The reset target is the last tagged merge commit; before the first release it is the commit the branch was created at (console `18a73ec`, server `3543c62`). After a reset to a tagged commit the push starts a run whose `plan` answers `nothing to do` and whose `publish` check finds the public release (green); after a reset to the creation commit no run starts (that commit has no `release.yml` for branch pushes). |
  | 10 | A `v*` tag pushed by hand | Three cases. **(a) Onto a commit that still carries a tag-triggered release workflow** (console: the commits of `main` before the merge of this plan's pull request, and from `2de6c29` on they accept `v2.0.0`; server: every v1 commit, which is all of `main` before #53 and the first head of `release`): that old workflow runs (an owner's tag starts `push: tags` workflows, facts §Item 4) and publishes **that commit** as a full release, which also becomes Latest, with none of this plan's guards. Nothing on GitHub stops it: a tag ruleset cannot restrict creation without blocking the release run too (T17 refuted). Cancel the run at once; if it published, delete the release and bump past the number. **(b) Onto the head of `release`:** `plan` answers `nothing to do`, and `publish`'s check fails the run (`tagged at this commit but has no release`). **(c) Anywhere else:** F7 refuses that number for ever. In (b) and (c): delete the stray tag (ruleset "release tags" disabled for that one call, T4, and enabled again) and use "Re-run all jobs", or bump past it. |
  | 11 | An asset is missing after publication | Cannot happen silently: `build` and `publish` compare the list first. If it happens, withdraw and release the next PATCH. With immutable releases on, GitHub refuses any upload after publication anyway (T10). |
  | 12 | A candidate is bad | Delete the release (`gh release delete vX.Y.Z --yes`, or Delete in the Releases page), **keep the tag**, fix on `main`, release the next PATCH (D2). Never move or re-create a tag. Never pass `--cleanup-tag`: ruleset "release tags" refuses the tag's deletion, so the call deletes the release and then fails (T4). A later re-run of that run fails in `publish` (either mode): it cannot publish the withdrawn candidate again. **Once immutable releases are on, the number is burned on GitHub too:** a deleted immutable release's tag can never be used again, by the API or by `git push` (T10). |
  | 13 | The server is promoted before the console | Not prevented (D9). Promote the console. |
  | 14 | Latest did not move on promotion | Edit the release and tick "Set as the latest release" (T9's fallback). On the server, `Promoted` fails with that sentence, after retrying for a few seconds. |
  | 15 | `released` did not start `Promoted` | Actions → Promoted → Run workflow, with the tag. (The trial saw it fire every time, T8; this stays the fallback.) |
  | 16 | A hotfix | Fix on `main`, bump PATCH, release. What is half done on `main` ships or is reverted first. |
  | 17 | An old run is re-run while a newer run waits | The re-run takes the waiting place and the newer run is cancelled (T14). Do not re-run an old release run while another is queued. If it happened: when the group is free, use "Re-run all jobs" on the cancelled run. |
  | 18 | The merge commit's message holds `[skip ci]`, `[ci skip]`, `[no ci]`, `[skip actions]` or `[actions skip]` | GitHub starts no `Release` run: nothing is published and there is no run to re-run. Keep the Merge button's default message. Recovery: the next merge into `release` (a new commit on `main`, then a release pull request). The same markers in the release pull request's head commit message (the last commit on `main`) stop `release-gate` from running, and a required check that never reports blocks the merge: keep ordinary commit messages on `main` too; the cure is a new commit on `main`. |
  | 19 | `plan` or `release-gate` refuses with `docs/releases/<v>.md is missing` (F12, M6c's R-DC6) | Nothing is tagged. Rename the notes in a pull request into `main` (the bump, `docs/contribute/release.md`'s first step), then open the release pull request again. A merge the run refused stays on `release` untagged, and the next merge releases (as after F7 and F8). |

- **R-RL12 (how each guard is proven without publishing).**

  | Guard | Proof |
  |---|---|
  | F0 to F12 of `plan.sh`, the `nothing to do` exit, `--pr`, `--rehearse` | `scripts/release/plan.test.sh`: each row builds a throw-away git repository and asserts the exit code, stdout and stderr exactly (Tasks 2 and 8). |
  | The same checks before the merge | `release-gate` runs `plan.sh --pr` on every PR into `release`. |
  | The asset list, `SHA256SUMS`, the notes | `scripts/release/build.test.sh` on fixture files (Tasks 3 and 9). |
  | The real build | Console: the `go` job runs `build.sh` on every PR and push (Task 3). Server: `vet` compiles every line of `platforms.txt` on every PR (Task 9). |
  | Every `publish.sh` refusal, the `already public` exit, the draft clean-up, the check mode (a tag without a public release fails: rows `check-public`, `check-no-release`, `check-draft-only`, `check-tag-elsewhere`, `check-tag-gone`, `check-read-fails`, `check-tip-moved`), a `todo` that is neither `true` nor `false` (rows `todo-empty`, `todo-garbled`), a `--target` that GitHub ignored (row `create-target-ignored`), the dry run | `scripts/release/publish.test.sh` against `fake-gh.sh`, which records every call: the tests assert that no write call was made (Tasks 4 and 8). |
  | `promoted.sh`, its retry of Latest | `scripts/release/promoted.test.sh` against the fake (Task 10). |
  | The workflows' shape: triggers, permissions, which job may write, the `publish` condition and its two modes, pinned actions, no tag trigger, the `coverage` skip, the called CI's concurrency group | Server: `internal/release/workflow_test.go` parses the YAML (Task 10). Console: `scripts/release-workflow.test.mjs` (Task 5). These tests see only the tree they run in: an older commit's tag trigger is out of their reach (R-RL13). |
  | The shared scripts do not drift between the repos | `scripts/release/shared.test.sh` in both repos checks the five shared files against `scripts/release/shared.sha256` on every pull request (Tasks 4 and 8); Task 12 compares the two repos' copies once more. |
  | The wiring of the four jobs on GitHub | The rehearsal: `workflow_dispatch` runs `plan`, `ci`, `build` and `rehearse` (the dry run, which reads GitHub for real and writes nothing). It can publish nothing: `publish` is skipped and `rehearse` holds a read-only token (T12 (a) shown; Tasks 13 and 16). `publish`'s check mode on GitHub: one "Re-run all jobs" of the console's published run (Task 14 Step 8). |
  | The settings | The trial tried every forbidden action in the scratch repository (T3, T4, T16 shown; T17 showed that a creation rule cannot exempt the release run). On the real repositories Tasks 13, 14 and 16 read each setting back with `gh api`, and try nothing that could move a branch or a tag. |

  - The server's shell tests run inside `go test` (`internal/release`), so `make test` and the required `test` check cover them with no new required check. The console's run in `npm run ci` and the `verify` job.
  - *If wrong:* a guard without a row here is a defect.

- **R-RL13 (v1's `release.yml`, and what waits for PR #53).**
  - `main` holds v1's `release.yml` (triggers: `v*` tag pushes and `workflow_dispatch`) and `builder-image.yml`. `rebuild` descends from `main` and has neither, so PR #53 deletes both.
  - M6r adds a **new** `.github/workflows/release.yml` on `rebuild`. When #53 merges, `main`'s file becomes this one. It has no tag trigger, so a tag on a commit that holds this file starts nothing. The flow's own tags start nothing anywhere: a tag made by `GITHUB_TOKEN` starts no workflow.
  - **The old files stay live on the old commits.** A tag push runs the workflow files of the tagged commit, not `main`'s.
    - Server: every v1 commit (all of `main` before #53, and `3543c62`, the first head of `release`) carries v1's `release.yml`: `on: push: tags: v*`, `contents: write`, a Docker push, `softprops/action-gh-release`. A `v*` tag pushed by hand onto one of them publishes a v1 build as a full release.
    - Console: every commit of `main` from `2de6c29` to the merge of Task 12's pull request carries the tag-triggered `release.yml` with `package.json` at `2.0.0`. A `v2.0.0` tag pushed onto one of them passes the old `check-tag` and is published without `--prerelease`, so it becomes Latest, and F7 then refuses the real release.
    - Task 14 opens exactly that window in the console: the remote tag is deleted while local clones still hold `v2.0.0` at `18a73ec`, and one `git push --tags` would publish the old commit. Task 14 deletes the local tags first.
  - **The guards against a hand-pushed tag** are: the rule "never push a `v*` tag by hand" in both READMEs and the server's `CLAUDE.md`; and Task 14's clean-up of local tags. Nothing on GitHub refuses one (T17 refuted): a personal repository refuses the GitHub Actions app as a bypass actor (`422 … must be part of the ruleset source or owner organization`); a creation rule without that bypass blocks the release run's own tag; and a "Repository admin" bypass would free the owner too. So the tag ruleset is variant A (Task 14 Step 8): it stops a `v*` tag being moved or deleted, by anyone (T4 shown), and the release run still creates its tag under it. `TestNoTagTrigger` proves only that the tree it runs in has no tag trigger. R-RL11 row 10 says what to do when it happened.
  - **Before #53 merges,** on `rebuild`: every script and its tests, the workflow shape tests, `vet`'s compile of every platform, the PR into `rebuild` with green CI, and the console's whole rollout (Tasks 13 to 15), including the server's re-pin.
  - **Only after #53 merges:** the server's `release` branch and rulesets, its rehearsal, its first pre-release and promotion, immutable releases, and the console's switch of its `e2e` server branch from `rebuild` to `main`. The flow releases what `main` holds, and `main` is v1 until #53.
  - `docs/REBUILD_PLAN.md` puts that merge after M6r and M6c, before M7 (Q2, option B). **So Tasks 16 and 17 cut the server's `v2.0.0` pre-release before M7, M7 soaks it, and Task 18 promotes it after the soak.**
  - A rehearsal on `rebuild` before #53 is possible: `gh workflow run <file> --ref <branch>` runs that branch's file while the default branch holds another file at the same path (T12 (b) shown). It is optional and is not a task.
  - *If wrong:* nothing; this ruling only orders tasks.

- **R-RL14 (immutable releases).** D5: turned on after the first promoted release, in each repo (`PUT /repos/{owner}/{repo}/immutable-releases`, which a personal public repository accepts, 204; today both real repositories answer `enabled: false`). What the switch does, all shown (T10, by API):
  - **Pre-releases are immutable too.** D5 says a pre-release need not be; GitHub gives no choice. Every release the flow publishes after the switch is immutable from the moment it is published.
  - Uploading or deleting an asset after publication is refused (`422 Cannot upload assets to an immutable release`). The flow still publishes (`gh release create` makes a draft, uploads, publishes), and editing the notes and promoting still work.
  - The tag cannot be deleted while its release exists. After the release is deleted, its tag can **never** be used again: `gh release create` answers `tag_name was used by an immutable release`, and `git push` of that tag answers `Cannot create ref due to creations being restricted`.
  - **So once it is on, a failed pre-release can never be re-cut under the same number.** A bad candidate's number is burned on GitHub, not only by F7 and the policy of R-RL11 row 12; the fix is the next PATCH (D2).
  - A release published before the switch stays mutable (`isImmutable: false`; it still took an upload). That is the console's `v2.0.0` (S6) and the server's `v2.0.0` (S10).
  - **Order.** The console's `v2.0.0` is deleted and cut again (Task 14) while the setting is off in the console; Task 14 Step 3 checks it, because with it on a deleted `v2.0.0` could never be created again. The switch comes after the promotion (Task 15 Step 3).
  - *If wrong:* if a release must be patched in place, the user turns the setting off (what that does to releases published while it was on was not tried).

- **R-RL15 (where the procedure is written).** Console: `README.md`, section "Releasing", rewritten. Server: `README.md`, a new section "Releasing" before "Metrics and logs", and two lines in `CLAUDE.md`. Not under `docs/`: M6c's tests scan that tree and its `contribute/release` page (M6c Task 21) will take this text over (Hand-over).
  - *If wrong:* the text moves.

---

## The trial (T1a to T17)

Each row states what the plan assumed before the trial, so `shown` means "as the plan assumed" (for T1c, "refused"). **Evidence** names the section of the facts file (facts §…), which holds the commands, run links and outputs. Before the trial, every row was backed only by a GitHub document, an observation on the real repositories, or a guess; that column is replaced by the evidence. Per G1's rules, a verdict other than `shown` puts its fallback into the tasks; the last column says what the plan does now.

| # | Behaviour the design assumed | Verdict (evidence) | What the plan does now | Tasks |
|---|---|---|---|---|
| T1a | `GITHUB_TOKEN` with `contents: write` creates a tag and a pre-release that target the head of `release` (a merge commit that is not on `main`) while `main` has not moved since the merge | **shown** (facts §T1a: `v0.1.0`, pre-release, two assets, tag on the merge commit, `main` unmoved) | The flow publishes with `GITHUB_TOKEN` alone; the milestone goes on | all |
| T1b | The same after `main` has moved on with no change under `.github/workflows/` | **shown** (facts §T1b: a README-only merge into `main` during `build`; `v0.1.1` published) | No freeze for ordinary merges (R-RL11 row 6) | 6, 11, 14, 17 |
| T1c | The same after `main` changed a file under `.github/workflows/`: **refused** with 404 or 403, no tag, nothing public | **refuted** (facts §T1c: `v0.1.2` published; probes: the bot is refused, HTTP 403, only for a target that **no branch reaches** and that differs from `main` in `.github/workflows/`) | Fallback applied: R-RL2 rewritten; R-RL11 row 7 is "not expected"; the freeze of `main` during a release run is dropped (Tasks 14 and 17, S3, S8, Q7), and so is the READMEs' warning (Tasks 6, 11). `publish.sh`'s `GitHub refused the release` message stays | 6, 11, 14, 17 |
| T2 | A `pull_request` workflow on PRs into `release` runs even when the base commit has no such file; its checkout is a merge commit whose second parent is the PR head; a required check that is red blocks the Merge button | **shown** (facts §T2; `gh pr merge` stood for the button: refused, also with `--admin`) | `release-gate` on `pull_request` as planned; R-RL3 says what the owner sees | 5, 10, 13, 16 |
| T3 | On a personal public repository a ruleset on one branch can require a PR with 0 approvals, allow only merge commits, block force-push and deletion, and bind the owner when the bypass list is empty | **shown** (facts §T3, by API; Task 13 Step 3's JSON exactly) | Task 13's ruleset as written; no native source-branch rule exists, so `release-gate` is the source rule (facts §Item 8) | 13, 16 |
| T4 | A tag ruleset that blocks update and deletion, and not creation, lets the release API create the tag | **shown** (facts §T4: `v0.1.8` created under it; the owner can neither delete nor move a `v*` tag; `gh release delete --cleanup-tag` deletes the release, then fails on the tag with 422) | Variant A is the tag ruleset. It is created after the console's `v2.0.0` is cut again and re-pinned (Task 14 Step 8); a withdrawal never passes `--cleanup-tag` (R-RL11 row 12) | 14, 16 |
| T5 | The Merge button's commit has the base as first parent and the head as second; its tree equals the head's when `release` had nothing of its own; the push starts the workflow with `GITHUB_SHA` on that commit | **shown** (facts §T5) | F2 to F6 as written | 2, 8 |
| T6 | (i) A job after `uses: ./.github/workflows/ci.yml` downloads artifacts the called jobs uploaded. (ii) A `workflow_call` boolean input reads as false-ish on a `pull_request` run, so `if: ${{ !inputs.release }}` runs `coverage` on PRs and skips it in a release. (iii) In the called workflow `github.workflow` and `github.event_name` are the caller's. (iv) A run whose `plan` says `todo=false` skips `ci`, `build`, `publish` and `rehearse` and ends green, also as "Re-run all jobs" of a run that published | **shown**, all four clauses (facts §T6) | As planned, except (iv): because a tag with no release also gives `todo=false` and a green, silent run (facts §Item 6), `publish` now runs on `todo=false` in check mode (R-RL4) | 4, 5, 8, 10 |
| T7 | `gh release create` with assets makes a draft, uploads, then publishes, so a failed upload leaves a draft. (i) Inside a job, `GITHUB_TOKEN` with `contents: write` sees drafts in the REST list of releases and can delete one by id. (ii) A draft creates no tag. Information: whether a read-only token sees drafts | **shown** (i) and (ii) (facts §T7; a failed upload left a draft and no tag, facts §Item 6). Information: a read-only token does **not** see drafts | `publish.sh` as planned. The dry run no longer prints `would delete draft` (the rehearsal's token cannot see one) | 4, 8 |
| T8 | Clearing "Set as a pre-release" on a release the bot created starts a workflow with `on: release: types: [released]`, read from the tag's commit | **shown**, by API (facts §T8, §Item 3: one `released` run, `GITHUB_REF=refs/tags/v0.1.7`, `GITHUB_SHA` the tag's commit; the bot's own acts start nothing) | `promoted.yml` on `released`; the dispatch stays as the fallback | 10, 18 |
| T9 | After promotion in the **web form** of a release created with `--latest=false`, Latest is the promoted release only when "Set as the latest release" is ticked | **not settled** (the web form was not tried), as fixed in advance (facts §T9). Information: after an API promotion, `/releases/latest` answered 404 for a few seconds | Fallback kept: "tick it", and `promoted.sh` checks Latest, now with a retry of a few seconds | 6, 10, 11 |
| T10 | Immutable releases can be turned on for a personal public repository; `gh release create` with assets still works; promotion still works; a deleted release's tag cannot be used again. Information: a release published before the switch still accepts an upload | **shown**, by API (facts §T10). Also: a pre-release is immutable too; uploads and asset deletions after publication are refused; the burned tag is refused to `git push` as well. Information: yes, the older release took an upload (`isImmutable: false`) | R-RL14 rewritten with these facts; Task 14 checks the setting is off before the deletion; S6 and S10 say a failed pre-release can never be re-cut under its number | 14, 15, 18 |
| T11 | With immutable releases off, a release and its tag can be deleted and the same tag created again on another commit, and the asset URL then serves the new bytes | **shown**, with a cache caveat (facts §T11: the URL served the **old** bytes for about a minute after the deletion and after the re-creation) | Task 14's re-pin takes the sha256 from the run's own `SHA256SUMS`, checks a fresh download against it, and retries with a delay; it never trusts the URL alone | 14 |
| T12 | `workflow_dispatch` on `release.yml` skips `publish`; and `gh workflow run <file> --ref <branch>` runs that branch's file when the default branch has another file at the same path | **shown**, both (facts §T12) | As planned; a rehearsal on `rebuild` before #53 is possible (optional, R-RL13) | 13, 16 |
| T13 | `actions/checkout` with `fetch-depth: 0` gives, in the push run and in the `pull_request` run alike: a checkout that is not shallow, `origin/main`, and every tag | **shown** (facts §T13) | No extra `git fetch` step | 5, 10 |
| T14 | In the group `release` with `cancel-in-progress: false`: a second merge during a run waits and the running one is not cancelled; a third merge replaces the waiting second; a re-run of an old run takes the waiting place the same way | **shown** (facts §T14): B waited while A ran; a re-run replaced the waiting B; a merge run C replaced the waiting re-run; A was never cancelled. "A merge replaces a waiting merge" was not seen directly; it is the same mechanism. Information: run A, no longer the head of `release`, still published on its own commit | R-RL4 says "a newer pending run replaces the waiting one, whether a merge or a re-run"; R-RL11 rows 8 and 17 as written | 6, 11 |
| T15 | Deleting the release that is Latest makes Latest the highest remaining full release | **shown**, by API (facts §T15) | Task 14 Step 4 asserts Latest after the deletion | 14 |
| T16 | R-RL11 row 9's recovery works for the owner: disable the branch ruleset, force-push `release` back, enable it; the push to a tagged commit starts a run that ends green with nothing to do; force-push is refused again afterwards | **shown**, by API (facts §T16) | R-RL11 row 9 as written | 6, 11, 13, 16 |
| T17 | A tag ruleset on `refs/tags/v*` that restricts **creation** too, with the GitHub Actions app as its only bypass actor, can be created on a personal repository; the owner's push of a `v*` tag is then refused; the release run's `publish` still creates its tag | **refuted** (facts §T17: `422 … Actor GitHub Actions integration must be part of the ruleset source or owner organization`; a creation rule with no bypass blocks the bot too; a "Repository admin" bypass frees the owner) | Fallback applied: variant A only (R-RL13; Task 14 Step 8; Task 16 Step 4); a hand-pushed tag is stopped by nothing but the READMEs' rule and Task 14's clean-up; Q8 dropped | 14, 16 |

The controller's twelve extra items (facts, the rows "1" to "12" and their sections) confirm T1a to T17 above, with two findings no T-row named: **item 6** (a tag without a release makes "Re-run all jobs" green and silent; `gh release create --target` is ignored when the tag exists) and **item 12** (Pages deploys from a tag only with a `v*` tag policy on `github-pages`; a failed deploy is re-run by dispatch). Both are applied (R-RL4, Task 4, "Hand-over").

---

## File structure

**The two worktrees** are made once, before wave 1 (the server's from the clone `/home/ntt/Desktop/workplace/open-streamer`, which holds `m6r/plan`):

```bash
git -C /home/ntt/Desktop/workplace/open-streamer-console fetch origin
git -C /home/ntt/Desktop/workplace/open-streamer-console worktree add -b m6r/release-flow \
  /home/ntt/Desktop/workplace/osv2-m6r-console origin/main
git -C /home/ntt/Desktop/workplace/open-streamer fetch origin
git -C /home/ntt/Desktop/workplace/open-streamer worktree add -b m6r/impl \
  /home/ntt/Desktop/workplace/osv2-m6r origin/rebuild
git -C /home/ntt/Desktop/workplace/osv2-m6r merge --no-edit m6r/plan
```

The console worktree shares the clone's tags, so Task 14 Step 4's deletion of the local `v2.0.0` covers it too.

**Console (`open-streamer-console`, branch `m6r/release-flow` off `origin/main`, in the worktree `/home/ntt/Desktop/workplace/osv2-m6r-console`, made from the clone `/home/ntt/Desktop/workplace/open-streamer-console`):**

| File | Responsibility |
|---|---|
| `scripts/release/lib.sh` | Shared functions, sourced: `fail`, the version form and comparison, the `gh` reads. Identical in both repos. |
| `scripts/release/repo.sh` | This repo's three functions: `release_version`, `release_checks`, `release_assets`. |
| `scripts/release/plan.sh` | The first job and the gate. Identical in both repos. |
| `scripts/release/notes.sh` | The release's body. |
| `scripts/release/build.sh` | The `build` job: pack, build `osconsole`, sums, notes, list check. |
| `scripts/release/publish.sh` | The `publish` and `rehearse` jobs. Identical in both repos. |
| `scripts/release/fake-gh.sh` | The test double of `gh`. Identical in both repos. |
| `scripts/release/testlib.sh`, `fixture.sh` | The test harness (identical) and this repo's fixture writer. |
| `scripts/release/{plan,build,publish}.test.sh` | The tests. |
| `scripts/release/shared.sha256`, `shared.test.sh` | The sha256 of the five shared files (`fake-gh.sh`, `lib.sh`, `plan.sh`, `publish.sh`, `testlib.sh`) and the test that checks them. Both identical in the two repos. |
| `scripts/release-workflow.test.mjs` | The workflows' shape, in Vitest. |
| `.github/workflows/release.yml` | Rewritten. |
| `.github/workflows/release-gate.yml` | New. |
| `.github/workflows/ci.yml` | One step added to `verify`, one to `go`; the concurrency group; the header comment. |
| `package.json`, `README.md`, `CHANGELOG.md` | The `release:check` script; "Releasing"; the conventions. |

**Server (`open-streamer`, branch `m6r/impl` off `rebuild`, in the worktree `/home/ntt/Desktop/workplace/osv2-m6r`):**

| File | Responsibility |
|---|---|
| `VERSION` | The version, one line. |
| `scripts/release/platforms.txt` | The platforms. |
| `scripts/release/{lib,plan,publish}.sh`, `fake-gh.sh`, `testlib.sh`, `shared.sha256`, `shared.test.sh` | Copies of the console's. |
| `scripts/release/repo.sh`, `fixture.sh` | This repo's functions and fixtures. |
| `scripts/release/archives.sh`, `notes.sh`, `build.sh` | The archives, the body, the `build` job. |
| `scripts/release/promoted.sh` | The `Promoted` workflow's check. |
| `scripts/release/{plan,build,publish,promoted}.test.sh` | The tests. |
| `internal/release/doc.go`, `files_test.go`, `scripts_test.go`, `workflow_test.go` | A test-only Go package: checks `VERSION` and `platforms.txt`, runs the shell tests under `go test`, and checks the workflows' shape. |
| `.github/workflows/release.yml`, `release-gate.yml`, `promoted.yml` | New. |
| `.github/workflows/ci.yml` | `workflow_call` with `release`; `coverage`'s `if`; one step in `vet`; the actions of `transcoder-amd64` and `transcoder-arm64` pinned by commit. |
| `Makefile`, `.testcoverage.yml`, `README.md`, `CLAUDE.md`, `docs/REBUILD_PLAN.md` | The stamp and `test-release`; one exclusion; the docs. |

---

## Out of M6r

| Not done | Why |
|---|---|
| The fast-forward variant of E§3 | The user chose the Merge button (D1). |
| A release train with drafts and commit pins (E§3.8, "phase 2") | D10. |
| A promote-order guard | D9. |
| A change to `osconsolesync` or to `console.lock`'s format | Not needed (R-RL10). |
| Publishing docs to GitHub Pages | M6c; M6r provides the hook (R-RL9). |
| Pinning the actions of the server's other CI jobs by commit | Only `transcoder-amd64` and `transcoder-arm64` feed a published file, and M6r pins those two. The other jobs hold a read-only token and publish nothing; pinning them is a separate hardening change. |
| A workflow that promotes, un-promotes or edits a release | A policy (R-RL9): promotion is the user's act (D1), and a promotion by `GITHUB_TOKEN` would start no `released` event. GitHub itself would allow it (facts §T1c). |
| A maintenance branch | F8 and E§7 row 15: one line of releases. |
| A personal access token or a GitHub App | The standing rules; the trial showed none is needed (T1a, and T1c refuted). |
| A tag ruleset that restricts creation | Impossible for the release run on a personal repository (T17 refuted). |
| Merging PR #53 | After M6r and M6c, before M7 (Q2). |

---

## Global Constraints

- **Versions are `vMAJOR.MINOR.PATCH`** in both repos; the form is `^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`. No `-rc` string anywhere (D2).
- **The repos share `MAJOR.MINOR` only** (D3). The server pins a console release by tag and sha256, as today.
- **First releases are `v2.0.0` in both repos** (D4).
- **The server's release run does not run `coverage`** (D7).
- **Tag only what is on a protected branch and green.** A tag is created only by `publish`, after `ci` passed on that commit.
- **Nobody pushes a `v*` tag by hand,** in either repo: not an agent, not a script, not a step of this plan. On an older commit the old tag workflow would publish that commit (R-RL13). The one tag made outside `publish` is the restore of Task 14's abort rule, through `gh release create`, after the user's yes at S3.
- **No personal access token and no GitHub App.** Only `GITHUB_TOKEN`; only `publish` has `contents: write`. No job other than `publish` writes to a release, and `publish` only creates: a policy (R-RL9), since GitHub would let the token promote.
- **Immutable releases are switched on in a repository only after its first promoted release** (D5), and in the console never before its `v2.0.0` is cut again (R-RL14).
- **No secret or token value in any workflow log.** No script uses `set -x`. `GH_TOKEN` is set only in the `env` of the step that calls `gh`. A value from an event (`github.head_ref`) reaches a script through `env`, never inside a `run:` string.
- **No host path, secret, header value or token in any message** of a script (the strict leak rule). Messages name the rule or the setting.
- **No new Go dependency** in the server; `go mod tidy` changes nothing. The console's Go stays stdlib only and its `go.mod` has no `require`. No new npm package: `deps.allow` is unchanged.
- **`make openstreamer` and `go build ./...` need no Node** (`build-no-node` stays green).
- **The console stays usable standalone (`osconsole`) and embedded.** Its six release assets keep their names.
- **Scripts are POSIX `sh`** (they run under `dash`), start with `set -eu`, and print refusals as `release: <text>` on stderr.
- **Actions in the new workflows are pinned by commit**, at these pins (the console's `ci.yml`): `actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1` (v7.0.1), `actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5` (v7.1.0), `actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9` (v7.0.2), `actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333` (v8.0.2).
- **The server's two transcoder jobs keep their action versions and are pinned** at the commits their major tags named on 2026-12-08 (each is its major's newest release and more than 14 days old): `actions/checkout@11d5960a326750d5838078e36cf38b85af677262` (v4.4.0), `actions/setup-go@40f1582b2485089dde7abd97c1529aa768e1baff` (v5.6.0), `actions/upload-artifact@ea165f8d65b6e75b540449e92b4886f43607fa02` (v4.6.2), `golangci/golangci-lint-action@4afd733a84b1f43292c63897423277bb7f4313a9` (v8.0.0). The versions do not change, so the jobs that download these artifacts with `actions/download-artifact@v4` are unaffected.
- **Server Go:** the conventions of the server's `CLAUDE.md` (gofumpt, `godot`, error wrapping); `go build ./... && go vet ./...` stay green, also under `GOTOOLCHAIN=go1.26.11`.
- **Containers** are named `osv2-*`, run with `--rm` and are stopped; the homelab's containers are never touched.
- **Agents do not push and do not dispatch subagents.** Scratch files go in the agent's own folder of the session scratchpad.
- **The real repositories on GitHub change only at a stop point,** after the user's yes, asked in Vietnamese. The stop points are listed in "Execution waves". The one standing exception is the server's work branches and their pull requests into `rebuild`, which the user approved as routine; a setting, a tag, a release, the `release` branch, and anything on either repo's `main` are never routine.
- **The user's email address and other personal details** go into no request to an outside service.

---

## Review Focus

Five conditions the spec implies and no task above would otherwise test, most likely first. Each has a test in the task that owns the code.

1. **A shallow checkout.** With `fetch-depth: 1` a merge commit shows no parents, and `plan.sh` would blame the merge method. A person expects to be told the checkout is shallow. *Test:* `plan.test.sh` row `shallow` (Task 2), F0.
2. **GitHub cannot be read while publishing** (a 5xx, a 403, a rate limit). A person expects the run to stop, never to read "no such tag" and publish. *Test:* `publish.test.sh` rows `read-fails` and `read-forbidden` (Task 4).
3. **The version file written by a Windows editor:** a CR before the newline, a trailing space, a byte order mark, a second line. A person expects F1 with the usual message, not a tag with an invisible character. *Test:* `plan.test.sh` rows `crlf`, `space`, `bom`, `two-lines` (Tasks 2 and 8).
4. **`main` is missing from the checkout** (the fetch was narrowed, or the branch renamed). A person expects F4's sentence, not git's own error text. *Test:* `plan.test.sh` row `no-main` (Task 2).
5. **A draft and a public release of one tag at once** (a half-finished earlier run, then a manual publish). A person expects the public one to be left alone and nothing deleted. *Test:* `publish.test.sh` row `draft-beside-public` (Task 4).

---

## Execution waves

| Wave | Tasks | Needs |
|---|---|---|
| 0 | 1 the trial. **Done** (2026-12-08) | S0 (given) |
| G1 | The plan revised with the verdicts (**done**: this revision), then reviewed against the facts file ("Trial status (gate G1)"). Not a task: the plan writer and a reviewer do it | 1 |
| 1 | 2 [console] `lib`, `repo`, `plan` ‖ 7 [server] `VERSION`, the stamp, `platforms.txt` | G1 passed |
| 2 | 3 [console] `build` ‖ 4 [console] `publish` | 2 |
| 3 | 5 [console] workflows ‖ 8 [server] the shared scripts, `repo`, the Go wrapper | 5: 3, 4; 8: 2, 4, 7 |
| 4 | 6 [console] README and CHANGELOG ‖ 9 [server] archives and `build` | 6: 5; 9: 8 |
| 5 | 10 [server] workflows and `promoted` | 9 |
| 6 | 11 [server] docs | 10 |
| 7 | 12 [both] the cross-repo check, the gates, the two pull requests | 6, 11 |
| 8 | 13, 14, 15 [console rollout], in order. **M6r's exit is the end of Task 15** (R-RL1) | 12 |
| 9 | 16, 17, 18 [server rollout], in order. **Tasks 16 and 17 before M7, Task 18 after its soak** (R-RL1; Q2 option B) | 15, and PR #53 merged |

**Stop points.** Each is a question to the user in Vietnamese, asked by the controller; nothing after it runs before the yes. The numbers are those of the first version of this plan; S4 is folded into S3 and its number is not used again.

| # | Task | What the user approves |
|---|---|---|
| S0 | 1 | Creating the public scratch repository `release-flow-scratch` in the user's account (D8 allows it; the question names the repository and says it is left for the user to delete). **Given; the trial has run.** |
| S1 | 12 | Pushing the console branch `m6r/release-flow`, opening its PR into `main`, and merging it when `verify`, `go` and `e2e` are green. |
| S2 | 13 | Console settings: the branch `release` at `18a73ec`, and the ruleset "release branch" (the JSON is shown). Then one rehearsal run. |
| S2a | 13 | Optional: changing the scratch repository's miniature `publish` job and running one release and one "Re-run all jobs" there (Task 13 Step 6). Nothing touches the real repositories. |
| S3 | 14 | One step, every act of Task 14 named in the question: the changelog PR; the pre-flight, which checks among other things that immutable releases are off in the console and that it has no tag ruleset; saving the old release's files; deleting `v2.0.0` in the local clones, then the console's `v2.0.0` release and tag on GitHub; the PR `main` → `release` and its Merge, which the controller runs with `gh pr merge --merge` under this yes unless the user chooses to click (then the controller confirms the user is present before the deletion); the server's re-pin; after the re-pin is merged, the ruleset "release tags" (variant A, its JSON is shown; from then on no `v*` tag can be deleted or moved without disabling it); one "Re-run all jobs" of the published run, which writes nothing; the abort rule (after two failed runs or 60 minutes the old `v2.0.0` is restored from the saved files, which creates the tag again at `18a73ec`, and the old `Release` run that this tag may start at `18a73ec` is cancelled with `gh run cancel`); and the go-back (deleting the new `v2.0.0` and its tag, then the restore). No freeze of the console's `main` is asked: merges into `main` during the run do not stop the release (T1b, T1c). D4 confirmed the deletion; this question confirms the moment. |
| S4 | — | Folded into S3 (the tag ruleset is asked there, so that no question waits inside the red window). |
| S5 | 15 | The user promotes the console's `v2.0.0` in the Releases page. |
| S6 | 15 | Console: immutable releases on. The question says that `v2.0.0`, published before the switch, stays mutable; and that from then on every release the flow publishes, pre-releases included, is immutable at once: its files cannot change, and once a candidate is deleted its number can never be used again, so a failed pre-release can never be re-cut under the same number (T10). |
| S7 | 16 | After #53. Console: the one-line PR into `main` that points its `e2e` job at the server's `main`, and its merge. Server: the branch `release` at `3543c62`, the two rulesets ("release branch" and "release tags" variant A; the JSON is shown), one rehearsal run. |
| S8 | 17 | Server: the PR `main` → `release` and its Merge. |
| S9 | 18 | The user promotes the server's `v2.0.0`. The question also names Task 18 Step 2's fallback: if no `Promoted` run starts, the controller runs `gh workflow run promoted.yml -R ntt0601zcoder/open-streamer --ref main -f tag=v2.0.0`, which only reads today, and which also publishes the docs to GitHub Pages once M6c's `docs` job is in `promoted.yml`. |
| S10 | 18 | Server: immutable releases on (the question says what S6's says, for the server: `v2.0.0` stays mutable, and every later candidate is immutable at once and its number unrecoverable), and the closing PR into the server's `main` that marks the release done in `docs/REBUILD_PLAN.md`. |

The server's branch `m6r/impl`, its PR into `rebuild` (Task 12), the re-pin's PR into `rebuild` (Task 14, also named in S3) and the PR that marks M6r done (Task 15) are routine, as pushes to `rebuild` are.

---

### Task 1: [trial] The scratch-repository trial

**Status: done on 2026-12-08.** The facts file exists, and gate G1 has applied it to this plan. The steps below are kept as the record of what was asked; where the trial went otherwise (T1c was accepted, so Step 5's re-run and cure did not apply; T17's ruleset was refused, so Step 7 went on to T4; the references to "variant B" and to Task 14 Step 5 are to the plan before G1), the facts file says what was done.

**Files:**
- Create (outside both repos): `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/release-flow-trial.md`
- Create (scratch): a local clone of `release-flow-scratch` in the agent's scratch folder

**Interfaces:**
- Consumes: the table "The trial"; `gh` signed in as the user.
- Produces: the facts file. First a table of the nineteen verdicts (T1a, T1b, T1c, T2 to T17), then one section per item `## T<n>`, each with: the commands run, the observation (run URL or API answer, with no token and no personal detail), and one line `Verdict: shown` or `Verdict: refuted` or `Verdict: not settled (<why>)`. `shown` means "as the item's row in the plan assumes", so for T1c it means "refused". An item with numbered clauses gets one verdict line per clause. Observations the table calls "recorded as information" are written down without a verdict. Gate G1 reads the verdict lines ("Trial status").

**Rules of the trial:**
- It touches only `release-flow-scratch`. It never prints a token. It makes no personal access token.
- A step that needs a click in the web page (none is planned) is reported as `not settled`, not done through a browser.
- **"Bump"** means a pull request into the scratch `main` that sets `VERSION` to the next PATCH above the highest tag, merged at once (the scratch `main` has no protection). When `VERSION` is already above the highest tag, because the last run published nothing, no bump is needed.
- **"Merge into `release`"** means `gh pr create --base release --head main`, then `gh pr merge --merge` when `release-gate` is green.
- **"Release through the flow"** means a bump, then a merge into `release`, then waiting for the `Release` run.
- The miniature has none of this plan's guards. A run it cannot finish cleanly is cancelled with `gh run cancel`, and the file says so.

- [x] **Step 1 (stop point S0): create the repository.** After the user's yes: `gh repo create release-flow-scratch --public --clone` in the scratch folder. Commit 1 on `main` holds only `VERSION` (`v0.1.0`) and a `README.md` saying the repository is a trial and can be deleted. Push the tag `v0.0.1` on commit 1 by hand, so that the jobs of Step 3 have a tag to list (no tag ruleset exists yet).

- [x] **Step 2: add the miniature flow as commit 2 on `main`.** Four workflow files, each a cut-down copy of this plan's:
  - `ci.yml`: `on: pull_request: branches: [main]` and `workflow_call` with the boolean input `release` (default false); the concurrency group of Task 5 Step 5 with `cancel-in-progress: true`. Job `quick` prints `github.workflow` and `github.event_name` (through `env`), writes a file holding `GITHUB_SHA` and uploads it as artifact `thing`. Job `coverage` has `if: ${{ !inputs.release }}` and echoes.
  - `release.yml`: R-RL4's triggers, permissions and concurrency.
    - `plan` (checkout with `fetch-depth: 0` and `persist-credentials: false`) prints `git rev-parse --is-shallow-repository`, `git rev-parse origin/main`, `git tag -l`, `git rev-list --parents -n 1 HEAD`, and the trees of `HEAD` and of `HEAD^2` when there is one. It outputs `tag` from `VERSION` and `todo` (false when the tag exists at `HEAD`).
    - `ci` (`if: needs.plan.outputs.todo == 'true'`) calls `ci.yml` with `release: true`.
    - `build` (`needs: [plan, ci]`) downloads `thing`, sleeps `${{ vars.TRIAL_SLEEP || 0 }}` seconds, writes `SHA256SUMS`, uploads `release`.
    - `publish` (push only, `contents: write`) first prints the releases as its token sees them (`gh api "repos/$GH_REPO/releases?per_page=100" --jq '.[] | "\(.id) \(.draft) \(.tag_name)"'`), deletes by id each draft whose tag is `$TAG`, then runs `gh release create "$TAG" release/* --target "$GITHUB_SHA" --prerelease --latest=false --title "$TAG" --notes trial`, and on a failure prints the status inside gh's `(HTTP nnn)`.
    - `rehearse` (dispatch only, read-only) prints the same list of releases.
  - `release-gate.yml`: `on: pull_request: branches: [release]`; job `release-gate` (checkout with `fetch-depth: 0`) prints the same first four lines as `plan`, and fails unless `github.head_ref` (through `env`) is `main`.
  - `promoted.yml`: `on: release: types: [released]` and `workflow_dispatch`; prints `GITHUB_REF`, `GITHUB_SHA` and the event's tag.

- [x] **Step 3: T2, T3, T5, T13, T1a.** Create `release` at commit 1 (`gh api -X POST repos/{owner}/release-flow-scratch/git/refs -f ref=refs/heads/release -f sha=<commit 1>`) and record that no run started. Create the ruleset of Task 13 Step 3. Then record each of:
  - a PR `main` → `release`: does `release-gate` run although commit 1 has no workflow; the parents it prints (T2);
  - in that gate run: not shallow, `origin/main` resolves, `v0.0.1` is listed (T13, the pull-request half);
  - a PR from a branch `other` → `release`: the gate is red and `gh pr merge --merge` is refused (T2);
  - on the first PR: `gh pr merge --squash` and `--rebase` are refused, `--merge` works (T3);
  - `git push origin main:release` and `git push --force origin main:release` as the owner are refused (T3);
  - the push run's `plan` output: two parents, base first; the two trees equal (T5); not shallow, `origin/main` resolves, `v0.0.1` is listed (T13, the push half);
  - **the first publication (T1a):** `publish` succeeded while `main` had not moved; `gh release view v0.1.0 --json isPrerelease,isDraft` prints a pre-release; `git ls-remote --tags origin v0.1.0` names the merge commit. Keep this run's id: Steps 4 and 6 re-run it.

- [x] **Step 4: T6.** Record:
  - in the run of Step 3: `build` downloaded `thing` (i); `coverage` was skipped (ii); `quick` printed `Release` and `push` (iii);
  - on a pull request into `main`: `coverage` ran (ii); `quick` printed `CI` and `pull_request` (iii);
  - **"Re-run all jobs" of the published run (iv):** `gh run rerun <the run of Step 3>`. Record `plan`'s `todo=false`, the conclusions of `ci`, `build`, `publish` and `rehearse` (expected: all `skipped`), the run's conclusion (expected: `success`), and that the list of releases and tags is unchanged.

- [x] **Step 5: T1b, T1c.** `gh variable set TRIAL_SLEEP -b 240`.
  - **T1b:** bump, merge into `release`, and while `build` sleeps merge into `main` a pull request that changes `README.md` only. Record whether `publish` succeeded and what the tag names.
  - **T1c:** bump, merge into `release`, and while `build` sleeps merge into `main` a pull request that changes one comment in `ci.yml`. Record `publish`'s result and the HTTP status it printed (expected: refused, 404 or 403); that `git ls-remote --tags origin` shows no new tag; whether a draft was left (the list with the user's token).
  - Then `gh run rerun <that run> --failed` and record that it is refused again.
  - Then `gh variable set TRIAL_SLEEP -b 0` and a new merge into `release` with `VERSION` unchanged: record that `publish` succeeded and that the tag names the new merge commit (R-RL11 row 7's cure).

- [x] **Step 6: T14.** `gh variable set TRIAL_SLEEP -b 600`. Read the runs with `gh run list --workflow release.yml --json databaseId,status,conclusion,headSha`.
  1. Bump and merge into `release`: run A. When its `build` is sleeping, `gh variable set TRIAL_SLEEP -b 0`.
  2. Merge a `README.md` change into `main`, then merge into `release`: run B. Record: B is `pending` or `queued`, A is still `in_progress`.
  3. `gh run rerun <the run of Step 3>`. Record B's state (expected: `cancelled`) and the re-run's (expected: waiting).
  4. Bump and merge into `release`: run C. Record: the re-run of 3 is cancelled, C waits, A is still `in_progress`.
  5. When A ends, record what its `publish` did. Its target is by then not the head of `release`: this is information for R-RL2 (E§2.2 F3's report), not a verdict; in the real flow P4 stops such a run before the call.
  6. Record that C then ran and published its version.

- [x] **Step 7: T17, T4, T7, T11, T16.**
  - **T17:** POST variant B of Task 14 Step 5 (the tag ruleset with `creation` and the Actions app as bypass actor). Record the API's answer; a refusal is `refuted`, and the step goes on to T4. If it was accepted: `git push origin <commit 1>:refs/tags/v0.9.9` as the owner (expected: refused); then release through the flow and record whether `publish` created its tag. Delete this ruleset (`gh api -X DELETE repos/{owner}/release-flow-scratch/rulesets/<id>`), and `v0.9.9` if it got through.
  - **T4:** POST variant A of Task 14 Step 5. Release through the flow: record that the tag was created; that `git push origin :refs/tags/<v>` and a forced tag push are refused. Then disable the ruleset (`gh api -X PUT …/rulesets/<id> -f enforcement=disabled`).
  - **T7:** let N be the next PATCH. Create a draft by hand with the user's token (`gh api -X POST repos/{owner}/release-flow-scratch/releases -f tag_name=<N> -F draft=true -f target_commitish=release`). Record: `git ls-remote --tags origin <N>` prints nothing (ii); the list with the user's token shows the draft. Run `gh workflow run release.yml --ref main` and record whether `rehearse`'s list (a read-only token) shows the draft (information), that `publish` was skipped and that `rehearse` ran (T12's first half). Then release N through the flow: record that `publish`'s list shows the draft, that the draft was deleted by id, and that the release was created (i).
  - **T11:** `gh release delete <N> --cleanup-tag --yes`, merge a `README.md` change into `main`, merge into `release` with `VERSION` still N. Record that the tag now names the new merge commit, and that the sha256 of the downloaded asset equals the new `SHA256SUMS` line and differs from the old one (`thing` holds the commit's sha).
  - **T16:** disable the branch ruleset (`gh api -X PUT …/rulesets/<id> -f enforcement=disabled`); push one direct commit onto `release` and cancel the run it starts. Then `git push --force origin <the last tagged merge commit>:release`: record that it is accepted, and that the run it starts has `todo=false`, every later job skipped, and the conclusion `success`. Enable the ruleset (`-f enforcement=active`) and record that `git push --force origin main:release` is refused again.

- [x] **Step 8: T8, T9, T15, T10.** Call the two newest pre-releases X (the lower) and Y.
  - **T8:** `gh release edit X --prerelease=false` (the user's token, no `--latest`). Record whether a `Promoted` run started, and its `GITHUB_REF`, `GITHUB_SHA` and tag.
  - **T9:** record `gh api repos/{owner}/release-flow-scratch/releases/latest --jq .tag_name` after that call, as information, and say in the file that the edit went through the API. The verdict line is fixed: `Verdict: not settled (the web form was not tried)`.
  - **T15:** `gh release edit Y --prerelease=false --latest`; read Latest (Y). `gh release delete Y --yes` (the tag is kept); read Latest again (expected: X).
  - **T10:** `gh api -X PUT repos/{owner}/release-flow-scratch/immutable-releases`, read it back. `gh release upload X <a file>`: record whether a release published before the switch still takes it (information). Release Z through the flow and record: `publish` succeeded; `gh release upload Z <a file>` is refused; `gh release edit Z --prerelease=false` works; after `gh release delete Z --yes`, `gh release create Z --target release --notes again` is refused.

- [x] **Step 9: T12, the second half.** Add a branch `other2` whose `promoted.yml` prints `other2`, then `gh workflow run promoted.yml --ref other2`: record which text the run printed.

- [x] **Step 10: write the facts file** in the form of the Interfaces block. Leave the repository as it is; say so in the file. No commit in either real repository. Report the verdict table to the controller: gate G1 follows.

---

### Task 2: [console] `lib.sh`, `repo.sh`, `plan.sh`

**Files:**
- Create: `scripts/release/lib.sh`, `scripts/release/repo.sh`, `scripts/release/plan.sh`, `scripts/release/testlib.sh`, `scripts/release/fixture.sh`, `scripts/release/plan.test.sh`
- Modify: `package.json` (scripts `release:check` and `ci`), `.github/workflows/ci.yml` (`verify`: one step after "pack twice, one sha256")

**Interfaces:**
- Consumes: nothing.
- Produces:

```sh
# scripts/release/lib.sh: sourced by every script; sourcing it runs nothing.
FINAL='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$'
fail TEXT...        # prints "release: TEXT" on stderr and exits 1
note TEXT...        # prints "release: TEXT" on stderr
is_final V          # status 0 when V matches FINAL and holds no byte outside [v0-9.]
ver_gt A B          # status 0 when A is above B, comparing MAJOR, MINOR, PATCH as numbers
top_tag             # stdin: tag names, bare or as refs/tags/…, one per line; stdout: the highest that is_final, or nothing
minor_of V          # prints MAJOR.MINOR of V
```

```sh
# scripts/release/repo.sh: sourced after lib.sh, with the repository as the current directory.
release_version     # prints the tree's version, unchecked: "v" + package.json's version (jq -r .version)
release_checks V    # this repo's refusals: F11
release_assets V    # prints the six asset names of R-RL8, SHA256SUMS included, sorted with LC_ALL=C
```

```
sh scripts/release/plan.sh [--pr | --rehearse]
  reads:   the git repository in the current directory, at HEAD
  env:     RELEASE_MAIN_REF (default origin/main)
           --pr only: RELEASE_PR_HEAD_REF, RELEASE_PR_HEAD_REPO, GITHUB_REPOSITORY
  stdout:  two lines for $GITHUB_OUTPUT: "tag=<v>" and "todo=true" or "todo=false"; nothing on a refusal
  stderr:  one line "release: …" on a refusal or a note
  exit:    0 go on or nothing to do; 1 refused (R-RL5); 2 usage ("usage: sh scripts/release/plan.sh [--pr | --rehearse]")
  modes:   default  F0 F1, the nothing-to-do exit, F2 F4 F5 F6 F7 F8, then release_checks
           --pr     the same without the nothing-to-do exit (a tag at HEAD is F7), with F3 after F2
           --rehearse  F0 F1 and release_checks only; stderr "release: rehearsal of <v>: nothing will be published"; todo=true
```

```sh
# scripts/release/testlib.sh: sourced by every *.test.sh. T is a fresh temporary directory, removed on exit.
ok NAME; bad NAME [DETAIL]; finish   # as scripts/pack.test.sh; finish exits 1 when bad ran
new_repo            # T/repo: branch main with one commit holding fixture v2.0.0, tags v1.0.0 and v1.1.0 on it,
                    # branch release at that commit; user.name, user.email and commit.gpgsign set in the
                    # repository itself; GIT_CONFIG_GLOBAL and GIT_CONFIG_SYSTEM point at /dev/null; cwd = T/repo on main
bump V              # fixture V, committed on main
raw TEXT            # the version source holding TEXT as it is, committed on main
merge_main          # checks out release and runs git merge --no-ff --no-edit main: the Merge button's shape
plan ARGS...        # runs plan.sh ARGS in the current directory, RELEASE_MAIN_REF defaulting to main; sets CODE, OUT, ERR
want NAME CODE OUT ERR   # ok when all three are equal to the arguments; "-" leaves one unchecked
```

`fixture.sh` (this repo's) defines `fixture V` (writes `package.json` as `{"version": "<V without v>"}` and a `CHANGELOG.md` with `## Unreleased` and `## <V> (2026-12-08)`) and `fixture_raw TEXT` (writes `{"version": "TEXT"}` and leaves the changelog as it is).

- [ ] **Step 1: Write the failing test `scripts/release/plan.test.sh`.** Each row is one `new_repo`, the listed set-up, one `plan` and one `want`. `P` stands for the stdout `tag=v2.0.1` + newline + `todo=true`.

  | Row | Set-up after `new_repo` | Call | Want (code, stdout, stderr after `release: `) |
  |---|---|---|---|
  | `ok` | `bump v2.0.1; merge_main` | `plan` | 0, `P`, empty |
  | `rc` | `raw 2.0.1-rc.1; merge_main` | `plan` | 1, empty, F1 |
  | `two-parts` | `raw 2.0; merge_main` | `plan` | 1, empty, F1 |
  | `leading-zero` | `raw 2.01.0; merge_main` | `plan` | 1, empty, F1 |
  | `v-twice` | `raw v2.0.1; merge_main` | `plan` | 1, empty, F1 |
  | `empty` | `raw ''; merge_main` | `plan` | 1, empty, F1 |
  | `space` | `raw '2.0.1 '; merge_main` | `plan` | 1, empty, F1 |
  | `crlf` | `raw "$(printf '2.0.1\r')"; merge_main` | `plan` | 1, empty, F1 |
  | `nothing-to-do` | `bump v2.0.1; merge_main; git tag v2.0.1` | `plan` | 0, `tag=v2.0.1` + `todo=false`, `v2.0.1 is already tagged at this commit: nothing to do` |
  | `nothing-to-do-annotated` | the same with `git tag -a -m x v2.0.1` | `plan` | the same |
  | `tagged-elsewhere` | `git tag v2.0.1` on main's first commit; `bump v2.0.1; merge_main` | `plan` | 1, empty, F7 with `v2.0.1` |
  | `backwards` | `git tag v2.0.5` on main's first commit; `bump v2.0.1; merge_main` | `plan` | 1, empty, `v2.0.1 is not above v2.0.5, the highest version tagged` |
  | `numeric` | `git tag v2.0.9`; `bump v2.0.10; merge_main` | `plan` | 0, `tag=v2.0.10` + `todo=true`, empty |
  | `numeric-back` | `git tag v2.0.10`; `bump v2.0.9; merge_main` | `plan` | 1, empty, F8 with `v2.0.9` and `v2.0.10` |
  | `other-tags-ignored` | `git tag v3.0.0-rc.1; git tag vfoo; bump v2.0.1; merge_main` | `plan` | 0, `P`, empty |
  | `squash` | `bump v2.0.1; git checkout release; git merge --squash main; git commit -m s` | `plan` | 1, empty, F2 |
  | `direct-commit` | `git checkout release`; one commit there | `plan` | 1, empty, F2 |
  | `octopus` | `bump v2.0.1`; a branch `x` with a commit; `git checkout release; git merge --no-ff --no-edit main x` | `plan` | 1, empty, F2 |
  | `not-main` | a branch `x` off main with `fixture v2.0.1` committed; `git checkout release; git merge --no-ff --no-edit x` | `plan` | 1, empty, F5 |
  | `dirty-release` | one commit on `release` adding a file; `bump v2.0.1; merge_main` | `plan` | 1, empty, F6 |
  | `old-main-commit` | `bump v2.0.1`, note its commit `c`, then `bump v2.0.2`; `git checkout release; git merge --no-ff --no-edit c` | `plan` | 0, `P`, empty (an ancestor of main is on main) |
  | `no-main` | `bump v2.0.1; merge_main` | `RELEASE_MAIN_REF=nosuch plan` | 1, empty, F4 |
  | `shallow` | `bump v2.0.1; merge_main`; `git clone --depth 1 --branch release "file://$T/repo" "$T/shallow"`; run there | `plan` | 1, empty, F0 |
  | `no-changelog` | `bump v2.0.1`, then remove the `## v2.0.1 (…)` line from `CHANGELOG.md` and commit; `merge_main` | `plan` | 1, empty, `CHANGELOG.md has no section "## v2.0.1 (YYYY-MM-DD)"` |
  | `pr-ok` | `bump v2.0.1; merge_main` | `RELEASE_PR_HEAD_REF=main RELEASE_PR_HEAD_REPO=o/r GITHUB_REPOSITORY=o/r plan --pr` | 0, `P`, empty |
  | `pr-other-branch` | the same | the same with `RELEASE_PR_HEAD_REF=fix` | 1, empty, F3 |
  | `pr-fork` | the same | the same with `RELEASE_PR_HEAD_REPO=x/r` | 1, empty, F3 |
  | `pr-unset` | the same | `plan --pr` with the three variables unset | 1, empty, F3 |
  | `pr-tag-at-head` | `bump v2.0.1; merge_main; git tag v2.0.1` | as `pr-ok` | 1, empty, F7 |
  | `rehearse` | no merge; `git tag v2.0.0` on main | `plan --rehearse` | 0, `tag=v2.0.0` + `todo=true`, `rehearsal of v2.0.0: nothing will be published` |
  | `rehearse-bad-form` | `raw 2.0` | `plan --rehearse` | 1, empty, F1 |
  | `usage` | — | `plan --nope` | 2, empty, the usage line (no `release: ` prefix) |

  End the file with `finish`.

- [ ] **Step 2: Run it and see it fail.**

  Run: `sh scripts/release/plan.test.sh`
  Expected: FAIL (`plan.sh` does not exist; `bad` for every row).

- [ ] **Step 3: Implement `lib.sh`, `repo.sh`, `testlib.sh`, `fixture.sh` and `plan.sh`** to the Interfaces block.
  - `is_final` first rejects any byte outside `v`, digits and `.` (`case $1 in *[!v0-9.]*) return 1`), then matches `FINAL` with `grep -Eqx`: a CR, a space or a byte order mark is F1.
  - `release_version` prints what `jq -r .version package.json` prints, prefixed with `v`, and nothing else; `jq` failing is an empty version, so F1.
  - `ver_gt` splits on `.` after dropping `v` and compares three integers.
  - F0 is `[ "$(git rev-parse --is-shallow-repository)" = false ]`.
  - The parents come from `git rev-list --parents -n 1 HEAD`: F2 unless the line has exactly three fields; the second parent is the third field.
  - F4 is `git rev-parse -q --verify "$RELEASE_MAIN_REF^{commit}"`.
  - The tag's commit is `git rev-parse -q --verify "refs/tags/$v^{commit}"`, which also resolves an annotated tag.
  - F8's list is `git tag -l 'v*' | top_tag`.

- [ ] **Step 4: Run it and see it pass.**

  Run: `sh scripts/release/plan.test.sh`
  Expected: every row `ok`, exit 0.

- [ ] **Step 5: Wire it into CI.** In `package.json` add `"release:check": "for t in scripts/release/*.test.sh; do sh \"$t\" || exit 1; done"` and append ` && npm run release:check` to `ci`. In `ci.yml`'s `verify`, after "pack twice, one sha256", add the step `- name: the release scripts` / `run: npm run release:check`. Update the README's script table (one row).

  Run: `npm run release:check`
  Expected: exit 0.

- [ ] **Step 6: Commit.**

```bash
git add scripts/release package.json .github/workflows/ci.yml README.md
git commit -m "ci(release): plan.sh refuses a bad release before CI runs"
```

---

### Task 3: [console] `notes.sh`, `build.sh`, and the build in CI

**Files:**
- Create: `scripts/release/notes.sh`, `scripts/release/build.sh`, `scripts/release/build.test.sh`
- Modify: `.github/workflows/ci.yml` (`go`: one step at the end)

**Interfaces:**
- Consumes: `lib.sh`, `repo.sh` (`release_assets`), `testlib.sh`, `fixture.sh` from Task 2; `scripts/pack.sh VERSION OUTDIR`. This task changes none of the shared files (`lib.sh`, `plan.sh`, `testlib.sh`): Task 4, in the same wave, records their sha256.
- Produces:

```
sh scripts/release/notes.sh TAG DIST
  stdout: the text of CHANGELOG.md's section "## TAG (date)" (the lines after the heading, up to the next "## " line,
          leading and trailing blank lines dropped), a blank line, then:
          "Pin the site tarball in the server: `make console-sync VERSION=TAG SHA256=<hex>`"
          where <hex> is the sha256 of open-streamer-console-TAG-site.tar.gz, read from DIST/SHA256SUMS
  exit:   1 with F11's message when the section is missing; 1 "SHA256SUMS has no line for the site tarball"

sh scripts/release/build.sh TAG OUT
  needs:  site/index.html (CI's verify built it); Go
  writes: OUT/dist/ (the six files of release_assets TAG) and OUT/notes/NOTES.md
  exit:   1 "the version is not vMAJOR.MINOR.PATCH"; 1 "the built assets are not the expected list"
          (stderr then lists both lists); 1 "osconsole prints the wrong version"
```

- [ ] **Step 1: Write the failing test `scripts/release/build.test.sh`.**

  | Row | Set-up | Assert |
  |---|---|---|
  | `assets` | source `lib.sh`, `repo.sh` | `release_assets v2.0.1` prints exactly, in this order: `SHA256SUMS`, `open-streamer-console-v2.0.1-site.tar.gz`, `osconsole-v2.0.1-darwin-arm64`, `osconsole-v2.0.1-linux-amd64`, `osconsole-v2.0.1-linux-arm64`, `osconsole-v2.0.1-windows-amd64.exe` |
  | `notes` | a directory with the fixture `CHANGELOG.md` whose `## v2.0.1 (2026-12-08)` section holds `### Fixed` and `- One.`, followed by `## v2.0.0 (2026-12-07)` and `- Old.`; `DIST/SHA256SUMS` with a line `<64 × a>  open-streamer-console-v2.0.1-site.tar.gz` | stdout is `### Fixed`, `- One.`, a blank line, and the pin line holding 64 `a`; it holds neither `Old.` nor `## ` |
  | `notes-no-section` | the same, asked for `v2.0.2` | exit 1, F11's message for `v2.0.2` |
  | `notes-no-sum` | `SHA256SUMS` without the tarball's line | exit 1, `release: SHA256SUMS has no line for the site tarball` |
  | `build-bad-tag` | — | `sh scripts/release/build.sh v2.0 "$T/out"` exits 1 with F1's message before anything is written (`$T/out` does not exist) |

- [ ] **Step 2: Run it and see it fail.**

  Run: `sh scripts/release/build.test.sh`
  Expected: FAIL (`notes.sh` and `build.sh` missing).

- [ ] **Step 3: Implement `notes.sh` and `build.sh`.** `build.sh` does, in order: the form check; `mkdir -p OUT/dist OUT/notes`; `sh scripts/pack.sh TAG OUT/dist`; the four `CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=TAG"` builds of the old `release.yml` with the same output names; on a `linux/amd64` host, `osconsole-TAG-linux-amd64 -version` must print `osconsole TAG`; `(cd OUT/dist && LC_ALL=C sha256sum -- * > SHA256SUMS)`; the list check (`ls` of `OUT/dist` under `LC_ALL=C` against `release_assets TAG`); `notes.sh TAG OUT/dist > OUT/notes/NOTES.md`.

- [ ] **Step 4: Run the tests.**

  Run: `sh scripts/release/build.test.sh`
  Expected: every row `ok`.

- [ ] **Step 5: Run the real build once.** With a built `site/` (`npm run build`):

  Run: `sh scripts/release/build.sh "v$(jq -r .version package.json)" "$(mktemp -d)"` and list the output directory.
  Expected: exit 0; six files in `dist/`; `(cd dist && sha256sum -c SHA256SUMS)` prints five `OK`; `notes/NOTES.md` ends with the pin line.

- [ ] **Step 6: Add the build to CI's `go` job,** as its last step, so every pull request proves the release build:

```yaml
      - name: the release build (nothing is published)
        run: sh scripts/release/build.sh "v$(jq -r .version package.json)" "$RUNNER_TEMP/release"
```

- [ ] **Step 7: Commit.**

```bash
git add scripts/release .github/workflows/ci.yml
git commit -m "ci(release): build.sh makes the six assets and the notes"
```

---

### Task 4: [console] `publish.sh` and the fake `gh`

**Files:**
- Create: `scripts/release/publish.sh`, `scripts/release/fake-gh.sh`, `scripts/release/publish.test.sh`, `scripts/release/shared.sha256`, `scripts/release/shared.test.sh`
- Modify: `scripts/release/lib.sh` (the `gh` reads)

**Interfaces:**
- Consumes: `lib.sh`, `repo.sh`, `testlib.sh` from Task 2.
- Produces:

```sh
# added to scripts/release/lib.sh. Each runs exactly the gh command shown; GH_REPO is owner/name.
gh_try ARGS...      # runs gh ARGS. Status 0: stdout is gh's. gh failed with "(HTTP 404)" on stderr: status 4, no output.
                    # Any other failure: fail "GitHub could not be read". gh's own stderr is never printed.
gh_tip              # gh api "repos/$GH_REPO/git/ref/heads/release" --jq .object.sha
gh_tag V            # gh api "repos/$GH_REPO/git/ref/tags/V" --jq '.object.type + " " + .object.sha'   (status 4: no such tag)
gh_tags             # gh api --paginate "repos/$GH_REPO/git/matching-refs/tags/v" --jq '.[].ref'
gh_releases         # gh api --paginate "repos/$GH_REPO/releases?per_page=100" --jq '.[] | "\(.id) \(.draft) \(.prerelease) \(.tag_name)"'
gh_release V        # gh api "repos/$GH_REPO/releases/tags/V" --jq '"\(.draft) \(.prerelease) \(.assets | length)"'   (status 4: none)
gh_latest           # gh api "repos/$GH_REPO/releases/latest" --jq .tag_name   (status 4: none)
```

```
sh scripts/release/publish.sh DIR
  DIR:    holds dist/ (the assets and SHA256SUMS) and notes/NOTES.md; not read in check mode
  env:    TAG, GITHUB_SHA, GH_REPO; GH_TOKEN is read by gh alone; RELEASE_DRY_RUN=1 makes no write call;
          RELEASE_TODO: "true" or unset = publish mode, "false" = check mode, anything else (the empty string
          included) = exit 1 "the plan job gave no todo"
  publish mode, in order (each failure is exit 1 with the message, after "release: "):
    P1  TAG is_final                                   "the version is not vMAJOR.MINOR.PATCH"
    P2  ls of DIR/dist equals release_assets TAG       "the assets are not the expected list"
    P3  (cd DIR/dist && sha256sum -c --quiet SHA256SUMS), and SHA256SUMS names every other file once
                                                       "an asset does not match SHA256SUMS"
    P4  gh_tip equals GITHUB_SHA                       "release has moved on from this commit: nothing is published"
    P5  gh_tag TAG: absent, or "commit GITHUB_SHA"     "TAG is already tagged at another commit"
    P6  only when P5 found the tag at this commit: gh_releases, the rows of TAG:
        a row with draft=false: stderr "release: TAG is already public: nothing to do", exit 0, no write,
          drafts left alone
        no such row (drafts or none):                  "TAG is tagged at this commit but has no release: it was
          withdrawn or tagged by hand; release the next PATCH"     (no write, drafts left alone)
    P7  every other final-form tag of gh_tags is below TAG     F8's message
    P8  each draft row of TAG: gh api -X DELETE "repos/$GH_REPO/releases/<id>"
    P9  gh release create "$TAG" DIR/dist/* --repo "$GH_REPO" --target "$GITHUB_SHA" --prerelease --latest=false
          --title "$TAG" --notes-file DIR/notes/NOTES.md
        when it fails: "GitHub refused the release (HTTP <status>): nothing is published", where <status> is the
          three digits of "(HTTP nnn)" on gh's stderr; without one: "GitHub refused the release: nothing is
          published". Nothing else of gh's stderr is printed.
    P10 gh_release TAG is "false true <number of files in DIR/dist>", and gh_tag TAG is "commit GITHUB_SHA"
                                                       "the published release is not what was built"
        P10 reads the tag through gh_tag, never the release's targetCommitish: when the tag already exists,
        GitHub ignores --target and still reports it as the target (facts §Item 6).
  check mode (RELEASE_TODO=false: plan found TAG already tagged at this commit; nothing was built), no write in
           any case:
    C1  P1
    C2  gh_tag TAG: "commit GITHUB_SHA"; absent:       "TAG was tagged when the run began and is not now: re-run all jobs"
                                       other:           P5's message
    C3  P6 as above: a public row of TAG is exit 0 "TAG is already public: nothing to do"; none is exit 1 with P6's
        message. This is the rule of R-RL4: todo=false is green only when the tag has a public release.
  dry run: P1 to P3 as above (the built assets are judged for real). P4, P5, P6's refusal and P7 do not stop:
           each that would refuse prints "release: dry run: a real run would stop: <its message>" on stderr and
           the script goes on. P6's "already public" exit is as above. P8 is skipped: the rehearsal's read-only
           token does not see drafts (facts §T7), so the dry run says nothing about them. P9 prints
           "release: dry run: would publish TAG at GITHUB_SHA with <n> assets"; P10 is skipped; exit 0.
           The dry run is publish mode only: the rehearse job never sets RELEASE_TODO.
```

  Why P6 refuses, in both modes: `gh release create` makes the tag when it publishes the draft, never before (T7 (ii) shown). A tag at this commit without a public release is therefore a withdrawn candidate (R-RL11 row 12) or a tag pushed by hand, never a half-finished run, and publishing it again would undo the withdrawal. Check mode exists because in the trial that state, after "Re-run all jobs", ended green with nothing published (facts §Item 6): `plan` cannot see releases, so `publish` must.

```
scripts/release/fake-gh.sh: installed by the tests as "gh" at the front of PATH. Its state is files in $FAKE_GH:
  tip        the head of release (one line)
  tag-<V>    "<type> <sha>"; a missing file is HTTP 404
  tags       the matching-refs lines ("refs/tags/v1.0.0")
  releases   the gh_releases lines
  after      what gh_release prints after a create; a missing file is HTTP 404
  latest     what gh_latest prints; a missing file is HTTP 404
  break      when present, every read fails: its content is the status ("500" or "403"), printed as
             "gh: <text> (HTTP <status>)" on stderr with exit 1
  calls      every write is appended here, one line: "DELETE <id>" or "CREATE <the arguments after 'release create'>"
  create-tag when present, "release create" writes this content as tag-<V> instead of the --target value: GitHub
             ignoring --target because the tag already existed (facts §Item 6)
A 404 is exit 1 with "gh: Not Found (HTTP 404)" on stderr. "release create" appends to calls and writes tag-<V>
as "commit <the --target value>" (or create-tag's content), unless $FAKE_GH/create-fails exists: then it is
exit 1 with "gh: SECRET-LOOKING-TEXT (HTTP <the file's content>)" on stderr, or with "gh: SECRET-LOOKING-TEXT"
alone when the file is empty.
"latest" may hold several lines: the k-th read of gh_latest prints line k (the last line repeats; the count is
kept in $FAKE_GH/latest-reads), and a line "404" answers HTTP 404. This is how promoted.sh's retry is tested.
No call returns a release's targetCommitish. An argument list it does not know is exit 97 with "fake-gh:
unexpected call" (a test then fails loudly).
```

```
scripts/release/shared.sha256: five lines "<sha256>  <name>", as (cd scripts/release && LC_ALL=C sha256sum
  fake-gh.sh lib.sh plan.sh publish.sh testlib.sh) prints them. The same file in both repositories.
sh scripts/release/shared.test.sh: run from the repository root; two rows, with testlib.sh's ok/bad/finish:
  sums   (cd scripts/release && sha256sum -c --quiet shared.sha256) exits 0
  names  the second fields of shared.sha256 are exactly fake-gh.sh, lib.sh, plan.sh, publish.sh, testlib.sh
A shared file is changed in the console first, with shared.sha256 in the same commit; the server then takes
both. A change made in one repository alone turns that repository's test red.
```

- [ ] **Step 1: Write the failing test `scripts/release/publish.test.sh`.** A helper `stage` makes `$T/rel/dist` with the six files of `release_assets v2.0.1` (any content), a correct `SHA256SUMS`, and `$T/rel/notes/NOTES.md`; it sets `TAG=v2.0.1`, `GITHUB_SHA=<40 × 1>`, `GH_REPO=o/r`, and a `$FAKE_GH` with `tip` = that sha, `tags` = `refs/tags/v1.1.0`, empty `releases`, and `after` = `false true 6`. `pub` runs `publish.sh "$T/rel"` and sets `CODE` and `ERR`. `calls` is the content of `$FAKE_GH/calls` (empty when missing).

  | Row | Change to the staged state | Want |
  |---|---|---|
  | `ok` | — | exit 0; `calls` is one line, `CREATE v2.0.1 … --target <40 × 1> --prerelease --latest=false --title v2.0.1 --notes-file …`, and names the six files |
  | `bad-tag` | `TAG=v2.0.1-rc.1` | exit 1, F1's message; `calls` empty |
  | `missing-asset` | remove one `osconsole-*` and its sums line | exit 1, `the assets are not the expected list`; `calls` empty |
  | `extra-asset` | add `dist/stray` | the same |
  | `tampered` | append a byte to one asset | exit 1, `an asset does not match SHA256SUMS`; `calls` empty |
  | `sums-short` | drop one line of `SHA256SUMS` (the file stays) | the same |
  | `tip-moved` | `tip` = 40 × `2` | exit 1, `release has moved on from this commit: nothing is published`; `calls` empty |
  | `tag-raced` | `tag-v2.0.1` = `commit <40 × 2>` | exit 1, `v2.0.1 is already tagged at another commit`; `calls` empty |
  | `tag-annotated` | `tag-v2.0.1` = `tag <40 × 3>` | the same. The wording is knowingly loose: P5 compares the ref's object, so an annotated tag is reported as "at another commit" even when it points at this one. The flow's own tags are lightweight (the release API makes them; facts §T1a: the remote tag named the merge commit itself, as P10 requires); an annotated `v*` tag is a hand-made one, and refusing it is right |
  | `already-public` | `tag-v2.0.1` = `commit <40 × 1>`; `releases` = `7 false true v2.0.1` | exit 0, stderr `release: v2.0.1 is already public: nothing to do`; `calls` empty |
  | `draft-left` | `releases` = `8 true false v2.0.1` and `9 true false v2.0.1` | exit 0; `calls` is `DELETE 8`, `DELETE 9`, then one `CREATE` |
  | `draft-beside-public` | `tag-v2.0.1` at this commit; `releases` = `7 false true v2.0.1` and `8 true false v2.0.1` | exit 0, `already public`; `calls` empty |
  | `other-tag-draft` | `releases` = `8 true false v2.0.0` | exit 0; `calls` is one `CREATE` (a draft of another tag is not touched) |
  | `backwards` | `tags` adds `refs/tags/v2.0.5` | exit 1, `v2.0.1 is not above v2.0.5, the highest version tagged`; `calls` empty |
  | `tag-here-no-release` | `tag-v2.0.1` = `commit <40 × 1>`, `tags` adds `refs/tags/v2.0.1`, `releases` empty | exit 1, `v2.0.1 is tagged at this commit but has no release: it was withdrawn or tagged by hand; release the next PATCH`; `calls` empty (a withdrawn candidate is not published again) |
  | `tag-here-draft-only` | the same with `releases` = `8 true false v2.0.1` | the same; `calls` empty (the draft is not deleted either) |
  | `read-fails` | `break` = `500` | exit 1, `GitHub could not be read`; `calls` empty; stderr holds no `HTTP` |
  | `read-forbidden` | `break` = `403` | the same |
  | `create-fails` | `create-fails` = `404` | exit 1, stderr is exactly `release: GitHub refused the release (HTTP 404): nothing is published`; it does not hold `SECRET-LOOKING-TEXT` |
  | `create-fails-403` | `create-fails` = `403` | the same with `403` |
  | `create-fails-no-status` | `create-fails` empty | exit 1, stderr is exactly `release: GitHub refused the release: nothing is published` |
  | `after-wrong` | `after` = `false false 6` | exit 1, `the published release is not what was built` |
  | `after-short` | `after` = `false true 5` | the same |
  | `create-target-ignored` | `create-tag` = `commit <40 × 2>` (the tag appeared at another commit between P5 and P9, and GitHub ignored `--target`) | exit 1, `the published release is not what was built`; `calls` is the one `CREATE` |
  | `todo-empty` | `RELEASE_TODO=`; `$T/rel` removed (the workflow reaches this: with `todo` empty the `if` holds through `todo != 'true'` and the download step is skipped) | exit 1, `the plan job gave no todo`; `calls` empty |
  | `todo-garbled` | `RELEASE_TODO=yes`; `$T/rel` removed | the same |
  | `check-public` | `RELEASE_TODO=false`; `$T/rel` removed; `tag-v2.0.1` = `commit <40 × 1>`; `releases` = `7 false true v2.0.1` | exit 0, stderr `release: v2.0.1 is already public: nothing to do`; `calls` empty |
  | `check-no-release` | `RELEASE_TODO=false`; `$T/rel` removed; `tag-v2.0.1` = `commit <40 × 1>`; `releases` empty (the trial's hazard, facts §Item 6) | exit 1, `v2.0.1 is tagged at this commit but has no release: it was withdrawn or tagged by hand; release the next PATCH`; `calls` empty |
  | `check-draft-only` | as `check-no-release` with `releases` = `8 true false v2.0.1` | the same; `calls` empty (the draft is not deleted) |
  | `check-tag-elsewhere` | `RELEASE_TODO=false`; `tag-v2.0.1` = `commit <40 × 2>` | exit 1, `v2.0.1 is already tagged at another commit`; `calls` empty |
  | `check-tag-gone` | `RELEASE_TODO=false`; no `tag-v2.0.1` | exit 1, `v2.0.1 was tagged when the run began and is not now: re-run all jobs`; `calls` empty |
  | `check-read-fails` | `RELEASE_TODO=false`; `break` = `500` | exit 1, `GitHub could not be read`; `calls` empty |
  | `check-tip-moved` | `RELEASE_TODO=false`; `tip` = 40 × `2`; tag and a public release as `check-public` | exit 0, `already public` (check mode does not read the head of `release`: "Re-run all jobs" of an old published run, after `release` moved on, is green) |
  | `dry-run` | `RELEASE_DRY_RUN=1`; `releases` = `8 true false v2.0.1` | exit 0; `calls` empty; stderr holds `dry run: would publish v2.0.1 at <40 × 1> with 6 assets` and does not hold `draft` (the rehearsal's token cannot see drafts, facts §T7) |
  | `dry-run-tip-moved` | `RELEASE_DRY_RUN=1`; `tip` = 40 × `2` | exit 0; `calls` empty; stderr holds `dry run: a real run would stop: release has moved on from this commit: nothing is published` and the `would publish` line |
  | `dry-run-tag-elsewhere` | `RELEASE_DRY_RUN=1`; `tip` = 40 × `2`; `tag-v2.0.1` = `commit <40 × 2>`; `releases` = `7 false false v2.0.1` | exit 0; `calls` empty; stderr holds the two `a real run would stop` lines (`release has moved on…`, `v2.0.1 is already tagged at another commit`) and the `would publish` line, and does not hold `already public` (the first rehearsal on the console's `main` is this case) |
  | `dry-run-withdrawn` | `RELEASE_DRY_RUN=1`; `tag-v2.0.1` = `commit <40 × 1>`; `releases` empty | exit 0; `calls` empty; stderr holds `dry run: a real run would stop: v2.0.1 is tagged at this commit but has no release` |
  | `dry-run-tampered` | `RELEASE_DRY_RUN=1`; one asset changed | exit 1, `an asset does not match SHA256SUMS` |
  | `dry-run-read-fails` | `RELEASE_DRY_RUN=1`; `break` = `500` | exit 1, `GitHub could not be read` |
  | `no-token-printed` | `GH_TOKEN=SENTINEL-TOKEN` in every row above | no row's stdout or stderr holds `SENTINEL-TOKEN` |

- [ ] **Step 2: Run it and see it fail.**

  Run: `sh scripts/release/publish.test.sh`
  Expected: FAIL (`publish.sh` missing).

- [ ] **Step 3: Implement `fake-gh.sh`, the `gh_*` functions and `publish.sh`** to the Interfaces block. `gh_try` captures gh's stderr in a temporary file and reads only whether it holds `(HTTP 404)`. P9 captures it the same way and takes only the three digits (`sed -n 's/.*(HTTP \([0-9][0-9][0-9]\)).*/\1/p'`, first match). No `set -x`, no `echo` of an environment variable.

- [ ] **Step 4: Run the tests.** `build.test.sh` is Task 3's, in the same wave, and is not here yet.

  Run: `sh scripts/release/plan.test.sh && sh scripts/release/publish.test.sh`
  Expected: every row `ok` in both.

- [ ] **Step 5: Record the shared files.** Write `shared.test.sh` to the Interfaces block and run it: it fails (`shared.sha256` is missing). Then write `shared.sha256` with the command of the Interfaces block.

  Run: `sh scripts/release/shared.test.sh`, then append one byte to a copy of the tree's `lib.sh` in place, run it again, and restore the file.
  Expected: both rows `ok`; with the changed `lib.sh` the row `sums` is `bad` and the exit code is 1.

- [ ] **Step 6: Commit.**

```bash
git add scripts/release
git commit -m "ci(release): publish.sh re-checks, then creates the pre-release once"
```

---

### Task 5: [console] `release.yml`, `release-gate.yml`, and their shape test

**Files:**
- Rewrite: `.github/workflows/release.yml`
- Create: `.github/workflows/release-gate.yml`, `scripts/release-workflow.test.mjs`
- Modify: `.github/workflows/ci.yml` (the concurrency group and the header comment)

**Interfaces:**
- Consumes: `plan.sh` (Task 2), `build.sh` (Task 3), `publish.sh` (Task 4); `ci.yml`'s `workflow_call` and its artifact `site`.
- Produces: the check name `release-gate` (the ruleset of Task 13 requires it); the workflow name `Release`; the artifact `release`.

- [ ] **Step 1: Write the failing test `scripts/release-workflow.test.mjs`** (`// @vitest-environment node`; it reads `release.yml`, `release-gate.yml` and `ci.yml` as text into `rel`, `gate` and `ci`, since no YAML parser is in `deps.allow`). `job(text, name)` returns the lines of one job: from `  <name>:` to the next line that starts with two spaces and a letter.

```js
describe('release.yml', () => {
  it('runs on a push to release and by hand, never on a tag', () => {
    expect(rel).toMatch(/^on:\n  push:\n    branches: \[release\]\n  workflow_dispatch:\n/m);
    expect(rel).not.toMatch(/^\s+tags:/m);
  });
  it('is read-only except publish', () => {
    expect(rel).toMatch(/^permissions:\n  contents: read\n/m);
    expect(rel.match(/contents: write/g)).toHaveLength(1);
    expect(job(rel, 'publish')).toMatch(/permissions:\n      contents: write\n/);
  });
  it('never cancels a release', () => {
    expect(rel).toContain("concurrency:\n  group: ${{ github.event_name == 'push' && 'release' || 'rehearsal' }}\n  cancel-in-progress: false\n");
  });
  it('publishes only for a push to release, and checks when plan has nothing to do', () => {
    expect(job(rel, 'publish')).toContain(
      "if: ${{ !cancelled() && github.event_name == 'push' && github.ref == 'refs/heads/release' && needs.plan.result == 'success' && (needs.plan.outputs.todo != 'true' || needs.build.result == 'success') }}",
    );
    expect(job(rel, 'publish')).toContain('RELEASE_TODO: ${{ needs.plan.outputs.todo }}');
    expect(job(rel, 'publish')).toMatch(/- if: needs\.plan\.outputs\.todo == 'true'\n\s+uses: actions\/download-artifact@/);
    expect(job(rel, 'rehearse')).toContain("if: github.event_name == 'workflow_dispatch'");
    expect(job(rel, 'rehearse')).toContain('RELEASE_DRY_RUN: "1"');
    expect(job(rel, 'rehearse')).not.toContain('contents: write');
  });
  it('publish builds nothing and runs one script', () => {
    const p = job(rel, 'publish');
    expect(p.match(/^\s+run: /gm)).toHaveLength(1);
    expect(p).toContain('run: sh scripts/release/publish.sh "$RUNNER_TEMP/release"');
    expect(p).toContain('sparse-checkout: scripts/release');
    expect(p).not.toMatch(/setup-go|setup-node|npm |go build/);
  });
  it('never keeps the token in a checkout', () => {
    const checkouts = rel.match(/uses: actions\/checkout@/g).length;
    expect(rel.match(/persist-credentials: false/g)).toHaveLength(checkouts);
  });
  it('skips the build when plan says there is nothing to do', () => {
    expect(job(rel, 'ci')).toContain("if: needs.plan.outputs.todo == 'true'");
    expect(job(rel, 'build')).toContain('needs: [plan, ci]');
    expect(job(rel, 'rehearse')).not.toContain('RELEASE_TODO');
  });
});
describe('release-gate.yml', () => {
  it('runs on pull requests into release only, as release-gate', () => {
    expect(gate).toMatch(/^on:\n  pull_request:\n    branches: \[release\]\n/m);
    expect(gate).toMatch(/^  release-gate:\n/m);
  });
  it('passes the source through env, never inside a script', () => {
    expect(gate).toContain('RELEASE_PR_HEAD_REF: ${{ github.head_ref }}');
    expect(gate.split('\n').filter((l) => /^\s+run:/.test(l)).join('\n')).not.toContain('${{');
  });
});
describe('both', () => {
  it('pin every action by commit', () => {
    for (const m of (rel + gate).matchAll(/uses: (\S+)/g)) {
      if (!m[1].startsWith('./')) expect(m[1]).toMatch(/^[\w-]+\/[\w-]+@[0-9a-f]{40}$/);
    }
  });
  it('know no release candidate', () => {
    expect(rel + gate).not.toMatch(/-rc|prerelease=|check-tag|ref_name/);
  });
});
describe('ci.yml', () => {
  it('has a group of its own per caller and event', () => {
    expect(ci).toContain(
      'concurrency:\n  group: ci-${{ github.workflow }}-${{ github.event_name }}-${{ github.ref }}\n  cancel-in-progress: true\n',
    );
  });
  it('is no longer described as called on a tag', () => {
    expect(ci).not.toMatch(/on a tag/);
  });
});
```

- [ ] **Step 2: Run it and see it fail.**

  Run: `npx vitest run scripts/release-workflow.test.mjs`
  Expected: FAIL (the old `release.yml` has `tags:`; `release-gate.yml` is missing; `ci.yml`'s group is `ci-${{ github.ref }}`).

- [ ] **Step 3: Write `.github/workflows/release.yml`.** `<checkout>`, `<setup-go>`, `<upload>` and `<download>` stand for the four pins of Global Constraints, each written with its version comment as in `ci.yml`.

```yaml
name: Release

# Cut by merging main into release with a merge commit (README, "Releasing").
# plan refuses a bad release in seconds; ci runs ci.yml on the merge commit;
# build makes the six assets with a read-only token; publish creates the tag
# and the pre-release, or, when the commit is already tagged, checks that its
# release is public. The user promotes it in the Releases page. A run started
# by hand is a rehearsal: it publishes nothing.

on:
  push:
    branches: [release]
  workflow_dispatch:

permissions:
  contents: read

concurrency:
  group: ${{ github.event_name == 'push' && 'release' || 'rehearsal' }}
  cancel-in-progress: false

jobs:
  plan:
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    outputs:
      tag: ${{ steps.plan.outputs.tag }}
      todo: ${{ steps.plan.outputs.todo }}
    steps:
      - uses: <checkout>
        with:
          fetch-depth: 0
          persist-credentials: false
      - id: plan
        env:
          MODE: ${{ github.event_name == 'push' && 'release' || 'rehearse' }}
        run: |
          if [ "$MODE" = release ]; then
            sh scripts/release/plan.sh >> "$GITHUB_OUTPUT"
          else
            sh scripts/release/plan.sh --rehearse >> "$GITHUB_OUTPUT"
          fi

  ci:
    needs: plan
    if: needs.plan.outputs.todo == 'true'
    uses: ./.github/workflows/ci.yml

  build:
    needs: [plan, ci]
    runs-on: ubuntu-24.04
    timeout-minutes: 20
    env:
      TAG: ${{ needs.plan.outputs.tag }}
    steps:
      - uses: <checkout>
        with:
          persist-credentials: false
      - uses: <download>
        with:
          name: site
          path: site/
      - uses: <setup-go>
        with:
          go-version-file: go.mod
          cache: false
      - run: sh scripts/release/build.sh "$TAG" "$RUNNER_TEMP/release"
      - uses: <upload>
        with:
          name: release
          path: ${{ runner.temp }}/release
          if-no-files-found: error
          retention-days: 7

  # Publish mode after a build; check mode when plan found the tag at this
  # commit (todo=false): then publish only proves that the tag has a public
  # release, and fails if it has none, so such a run is never green and silent.
  publish:
    needs: [plan, build]
    if: ${{ !cancelled() && github.event_name == 'push' && github.ref == 'refs/heads/release' && needs.plan.result == 'success' && (needs.plan.outputs.todo != 'true' || needs.build.result == 'success') }}
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    permissions:
      contents: write
    steps:
      - uses: <checkout>
        with:
          sparse-checkout: scripts/release
          persist-credentials: false
      - if: needs.plan.outputs.todo == 'true'
        uses: <download>
        with:
          name: release
          path: ${{ runner.temp }}/release
      - env:
          GH_TOKEN: ${{ github.token }}
          GH_REPO: ${{ github.repository }}
          TAG: ${{ needs.plan.outputs.tag }}
          RELEASE_TODO: ${{ needs.plan.outputs.todo }}
        run: sh scripts/release/publish.sh "$RUNNER_TEMP/release"

  rehearse:
    needs: [plan, build]
    if: github.event_name == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    steps:
      - uses: <checkout>
        with:
          sparse-checkout: scripts/release
          persist-credentials: false
      - uses: <download>
        with:
          name: release
          path: ${{ runner.temp }}/release
      - env:
          GH_TOKEN: ${{ github.token }}
          GH_REPO: ${{ github.repository }}
          TAG: ${{ needs.plan.outputs.tag }}
          RELEASE_DRY_RUN: "1"
        run: sh scripts/release/publish.sh "$RUNNER_TEMP/release"
```

  A rehearsal on `main` is green from end to end: the dispatched commit is not the head of `release`, so `rehearse` logs `dry run: a real run would stop: release has moved on from this commit: nothing is published` and goes on to the `would publish` line.

  `publish`'s `if` must be one `${{ }}` expression: a bare `!` starts a YAML tag. `!cancelled()` is what lets `publish` run while `build` is skipped (todo=false); without a status function GitHub skips a job whose need was skipped. When `ci` or `build` fails with todo=true, `needs.build.result` is not `success` and `publish` is skipped. The clause reads `todo != 'true'` so that a `todo` that is neither `true` nor `false` still reaches `publish.sh`, which refuses it, instead of skipping every job and leaving the run green (R-RL4).

- [ ] **Step 4: Write `.github/workflows/release-gate.yml`.**

```yaml
name: Release gate

# Required on pull requests into release. It judges the pull request's test
# merge commit with the checks the release run repeats after the merge.

on:
  pull_request:
    branches: [release]

permissions:
  contents: read

jobs:
  release-gate:
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    steps:
      - uses: <checkout>
        with:
          fetch-depth: 0
          persist-credentials: false
      - env:
          RELEASE_PR_HEAD_REF: ${{ github.head_ref }}
          RELEASE_PR_HEAD_REPO: ${{ github.event.pull_request.head.repo.full_name }}
        run: sh scripts/release/plan.sh --pr
```

- [ ] **Step 5: Change `ci.yml`.** Two edits:
  - The concurrency group becomes `ci-${{ github.workflow }}-${{ github.event_name }}-${{ github.ref }}`. In a called workflow both are the caller's (T6), so the groups are `ci-CI-push-refs/heads/main` for `main`'s own CI, `ci-Release-workflow_dispatch-refs/heads/main` for a rehearsal on `main`, and `ci-Release-push-refs/heads/release` for a release: none can cancel another. A pull request still cancels its own older run.
  - In the header comment, "release.yml calls this workflow on a tag, so a release runs the same jobs" becomes "release.yml calls this workflow on the merge commit at the head of release, so a release runs the same jobs".

- [ ] **Step 6: Run the tests.** `npm test -- <file>` would fail on the coverage threshold, so the one file is run with `npx vitest run`.

  Run: `npx vitest run scripts/release-workflow.test.mjs` and `npm run ci`
  Expected: PASS; `npm run ci` exits 0.

- [ ] **Step 7: Commit.**

```bash
git add .github/workflows/release.yml .github/workflows/release-gate.yml .github/workflows/ci.yml scripts/release-workflow.test.mjs
git commit -m "ci(release): a merge into release cuts a pre-release; no tag trigger, no rc"
```

---

### Task 6: [console] README "Releasing" and the changelog

**Files:**
- Modify: `README.md` (sections "CI" and "Releasing"), `CHANGELOG.md`

**Interfaces:**
- Consumes: the names of Tasks 2 to 5.
- Produces: the text the user follows; the `## v2.0.0 (YYYY-MM-DD)` heading F11 needs at the re-release.

- [ ] **Step 1: Rewrite "Releasing"** as these steps, in this order, in the README's voice:
  1. Versions are `vMAJOR.MINOR.PATCH`, sharing `MAJOR.MINOR` with the server. There are no release candidates: a bad candidate is withdrawn and the fix is the next PATCH.
  2. In a pull request into `main`: `npm version X.Y.Z --no-git-tag-version`; in `CHANGELOG.md` rename `## Unreleased` to `## vX.Y.Z (YYYY-MM-DD)` and add an empty `## Unreleased` above it; `npm run ci`; `OSV2_SERVER_DIR=../open-streamer npm run e2e:local`.
  3. Open a pull request from `main` into `release`, titled `Release vX.Y.Z`. `release-gate` must be green. Never click "Update branch" on it.
  4. Merge it with "Create a merge commit", the only choice. Work on `main` can go on meanwhile: the release is cut from the merge commit, whatever is merged into `main` during the run.
  5. About ten minutes later the Releases page shows `vX.Y.Z` as a pre-release with six files. It is public from that moment; "Latest" has not moved. The tag is on the merge commit on `release`.
  6. To release it: Edit, clear "Set as a pre-release", tick "Set as the latest release", Update. Nothing is rebuilt. Once immutable releases are on, a published pre-release's files are final, and a deleted candidate's number can never be used again: the fix is always the next PATCH.
  7. The server pins it, before or after promotion: `make console-sync VERSION=vX.Y.Z SHA256=<its line in SHA256SUMS>`.
  - Then a paragraph **"Never push a `v*` tag by hand."** The release run makes the tag. A tag pushed by hand onto an older commit of `main` starts the tag-triggered workflow that commit still carries, which publishes that commit as a full release and as Latest. Before any `git push --tags`, check `git tag -l 'v*'` against `git ls-remote --tags origin`.
  - Then a paragraph **"`GitHub refused the release`"**: what it means (GitHub answered 404 or 403 to the release run's own token; it does that only for a commit that no branch reaches, so it is not expected here), that nothing was published and the number is free, and what to do ("Re-run failed jobs" once; if it is refused again, report it).
  - Then a paragraph **"A run that fails with `tagged at this commit but has no release`"**: the commit carries the version's tag but no public release (a withdrawn candidate, or a tag pushed by hand); nothing is published again; bump and release the next PATCH.
  - Then the table "When something goes wrong": R-RL11's rows 1 to 12, 14, 17 and 18, in the console's terms.
  - Then one sentence: **do not draft a release for a version by hand** in the Releases page: the release run deletes every draft of its tag before it publishes (P8); edit the notes after publication instead.
  - Then "What the workflow does": the four jobs in one sentence each, and that Actions → Release → Run workflow is a rehearsal that publishes nothing.

- [ ] **Step 2: In "CI"** add: `verify` runs the release scripts' tests, `go` runs the release build, and a pull request into `release` runs `release-gate` alone.

- [ ] **Step 3: `CHANGELOG.md`.** Under `## Unreleased` → "Changed", replace the entry "**Releases.** A release tag must name a commit on `main`." with "**Releases.** A release is cut by merging `main` into `release`; it is a pre-release until promoted. Release candidates (`-rc.N`) are gone." Do not rename the heading here: Task 14 does it on the day of the re-release.

- [ ] **Step 4: Check.**

  Run: `grep -n -- '-rc' README.md; grep -c 'GitHub refused the release' README.md; grep -c 'by hand' README.md; grep -c 'has no release' README.md; grep -c 'skip ci' README.md; npm run lint`
  Expected: the only `-rc` lines are the ones that say there are none; every count is at least 1; lint passes.

- [ ] **Step 5: Commit.**

```bash
git add README.md CHANGELOG.md
git commit -m "docs: releasing through the release branch"
```

---

### Task 7: [server] `VERSION`, the stamp, `platforms.txt`

**Files:**
- Create: `VERSION`, `scripts/release/platforms.txt`, `internal/release/doc.go`, `internal/release/files_test.go`
- Modify: `Makefile` (`openstreamer`), `.testcoverage.yml` (one exclusion with its comment)

**Interfaces:**
- Consumes: nothing.
- Produces: `VERSION` (one line, `v2.0.0`); `scripts/release/platforms.txt` (37 lines `name GOOS GOARCH [VAR=value]`, sorted bytewise by name, no comment lines); the Go package `internal/release` (test-only; `doc.go` holds the package comment).

- [ ] **Step 1: Write the failing test `internal/release/files_test.go`** (package `release`).

```go
// TestVersionFile: ../../VERSION is exactly one line that matches
// ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ followed by one "\n", and nothing else.
func TestVersionFile(t *testing.T)

// TestPlatformsFile: every line of ../../scripts/release/platforms.txt has 3 or 4 fields; the names are unique,
// sorted bytewise and match ^[a-z0-9]+-[a-z0-9]+$; a fourth field matches ^GO[A-Z0-9]+=[a-z0-9]+$;
// "linux-amd64 linux amd64" and "linux-arm64 linux arm64" are present (the transcoder's platforms);
// "linux-armv6 linux arm GOARM=6" is present; there are 37 lines.
func TestPlatformsFile(t *testing.T)

// TestPlatformsAreGoTargets: every GOOS/GOARCH pair is printed by `go tool dist list`
// (skipped with a reason when the go command is not on PATH).
func TestPlatformsAreGoTargets(t *testing.T)
```

- [ ] **Step 2: Run it and see it fail.**

  Run: `go test ./internal/release/`
  Expected: FAIL (`VERSION` and `platforms.txt` do not exist).

- [ ] **Step 3: Create the files.** `VERSION` is `v2.0.0` and a newline. `platforms.txt` is exactly these 37 lines:

```
aix-ppc64 aix ppc64
android-arm64 android arm64
darwin-amd64 darwin amd64
darwin-arm64 darwin arm64
dragonfly-amd64 dragonfly amd64
freebsd-386 freebsd 386
freebsd-amd64 freebsd amd64
freebsd-arm freebsd arm
freebsd-arm64 freebsd arm64
illumos-amd64 illumos amd64
linux-386 linux 386
linux-amd64 linux amd64
linux-arm64 linux arm64
linux-armv6 linux arm GOARM=6
linux-loong64 linux loong64
linux-mips linux mips
linux-mips64 linux mips64
linux-mips64le linux mips64le
linux-mipsle linux mipsle
linux-ppc64 linux ppc64
linux-ppc64le linux ppc64le
linux-riscv64 linux riscv64
linux-s390x linux s390x
netbsd-386 netbsd 386
netbsd-amd64 netbsd amd64
netbsd-arm netbsd arm
netbsd-arm64 netbsd arm64
openbsd-386 openbsd 386
openbsd-amd64 openbsd amd64
openbsd-arm openbsd arm
openbsd-arm64 openbsd arm64
openbsd-ppc64 openbsd ppc64
openbsd-riscv64 openbsd riscv64
solaris-amd64 solaris amd64
windows-386 windows 386
windows-amd64 windows amd64
windows-arm64 windows arm64
```

  `doc.go` is the package comment and the package clause: `// Package release holds the tests of the release flow: the scripts under scripts/release, VERSION, and the shape of the workflows. It has no code of its own.` In `.testcoverage.yml` add `- ^internal/release` under the comment `# test-only package; it has no production code`.

- [ ] **Step 4: Change the Makefile's stamp.** The make variable must not be named `VERSION`: `console-sync` reads the command line's `VERSION=`, and a default would defeat its usage check.

  The stamp is computed in the recipe, not in a make variable: a `:=` with `$(shell git …)` would run git on every `make` invocation, whatever the target.

```make
# The server, pure Go, at bin/openstreamer. A development build prints
# VERSION's content, "-dev+", the commit, and ".dirty" when the tree differs:
# only the release workflow stamps the bare version.
openstreamer:
	@c=$$(git rev-parse --short=12 HEAD 2>/dev/null) || c=unknown; \
	if [ "$$c" != unknown ] && ! git diff --quiet HEAD; then c=$$c.dirty; fi; \
	go build -ldflags "-X main.version=$$(cat VERSION)-dev+$$c" -o bin/openstreamer ./cmd/openstreamer
```

- [ ] **Step 5: Verify.**

  Run: `go test ./internal/release/ && make openstreamer && bin/openstreamer -version && make console-sync; echo "exit $?"`, then `grep -c 'shell git' Makefile`
  Expected: the tests pass; the version line matches `^v2\.0\.0-dev\+[0-9a-f]{12}(\.dirty)?$`; `make console-sync` without arguments still prints its usage line and exits 2; the count is 0 (no `$(shell git …)` is left, so no other target runs git for the stamp).

- [ ] **Step 6: Commit.**

```bash
git add VERSION scripts/release/platforms.txt internal/release Makefile .testcoverage.yml
git commit -m "build: VERSION is the server's version; the release platforms are listed"
```

---

### Task 8: [server] The shared scripts, `repo.sh`, and the Go wrapper

**Files:**
- Create (copied byte for byte from the console's `m6r/release-flow`, in `/home/ntt/Desktop/workplace/osv2-m6r-console/scripts/release/`): `scripts/release/lib.sh`, `plan.sh`, `publish.sh`, `fake-gh.sh`, `testlib.sh`, `shared.sha256`, `shared.test.sh`
- Create: `scripts/release/repo.sh`, `scripts/release/fixture.sh`, `scripts/release/plan.test.sh`, `scripts/release/publish.test.sh`, `internal/release/scripts_test.go`
- Modify: `Makefile` (target `test-release`)

**Interfaces:**
- Consumes: Tasks 2 and 4 (the five shared files, `shared.sha256`, `shared.test.sh` and the test tables); Task 7 (`VERSION`, `platforms.txt`, `internal/release`). A defect found here in a shared file is fixed in the console's branch first, with its `shared.sha256`, and copied again: never edited in the server alone.
- Produces:

```sh
# scripts/release/repo.sh (server)
release_version     # prints VERSION's content as it is (cat VERSION)
release_checks V    # F9: console.lock's version line is_final; F10: its minor_of equals minor_of V;
                    # F12 (M6c's R-DC6): docs/releases/V.md is a file
release_assets V    # "SHA256SUMS" and, for each line of scripts/release/platforms.txt,
                    # open-streamer-V-<name>.tar.gz, or .zip when GOOS is windows; sorted with LC_ALL=C
```

`fixture.sh` (server): `fixture V` writes `VERSION` (`V` and a newline) and `internal/console/console.lock` with `version ${LOCK:-v2.0.0}` and three more lines; `fixture_raw TEXT` writes `VERSION` as `TEXT` with `printf '%s\n'`.

```go
// internal/release/scripts_test.go
// TestReleaseScripts runs each scripts/release/*.test.sh with sh, with the repository root (../..) as the working
// directory, as a subtest named after the file, and fails with the script's output when it exits non-zero.
// shared.test.sh is one of them. It is skipped on Windows. It needs git, sha256sum, GNU tar, zip,
// unzip and jq on PATH: a missing one skips the test with its name, or fails it when OS_REQUIRE_PEERS=1 (CI sets it).
func TestReleaseScripts(t *testing.T)
```

- [ ] **Step 1: Write the failing tests.** `plan.test.sh` is the console's table (Task 2 Step 1; the file is `/home/ntt/Desktop/workplace/osv2-m6r-console/scripts/release/plan.test.sh`, read it there) with these changes:
  - `raw` cases write `VERSION`, so `v-twice` becomes `raw vv2.0.1`, `rc` is `raw v2.0.1-rc.1`, `two-parts` `raw v2.0`, `leading-zero` `raw v2.01.0`, `space` `raw 'v2.0.1 '`, `crlf` `raw "$(printf 'v2.0.1\r')"`; add `no-v` (`raw 2.0.1`, F1), `bom` (`VERSION` starting with the bytes EF BB BF, F1) and `two-lines` (`printf 'v2.0.1\nv2.0.2\n'`, F1).
  - Drop `no-changelog`. Add:

  | Row | Set-up | Want |
  |---|---|---|
  | `lock-dev` | `LOCK=dev bump v2.0.1; merge_main` | 1, empty, `console.lock does not pin a release` |
  | `lock-none` | `LOCK=none …` | the same |
  | `lock-rc` | `LOCK=v2.0.1-rc.1 …` | the same |
  | `lock-other-minor` | `LOCK=v2.1.0 bump v2.0.1; merge_main` | 1, empty, `console.lock pins v2.1.0, which does not share MAJOR.MINOR with v2.0.1` |
  | `lock-other-major` | `LOCK=v3.0.0 …` | the same with `v3.0.0` |
  | `lock-older-patch` | `LOCK=v2.0.0 bump v2.0.5; merge_main` | 0, `tag=v2.0.5` + `todo=true`, empty |
  | `lock-newer-patch` | `LOCK=v2.0.9 bump v2.0.1; merge_main` | 0, `P`, empty (PATCH numbers are independent) |
  | `lock-missing` | remove `console.lock`, commit; `merge_main` | 1, empty, `console.lock does not pin a release` |

  `publish.test.sh` is the console's (Task 4 Step 1; `/home/ntt/Desktop/workplace/osv2-m6r-console/scripts/release/publish.test.sh`) with `stage` making the files of the server's `release_assets v2.0.1` and `after` = `false true <that count>`.

- [ ] **Step 2: Run them and see them fail.**

  Run: `sh scripts/release/plan.test.sh`
  Expected: FAIL (`repo.sh` missing).

- [ ] **Step 3: Copy the seven shared files (the five scripts, `shared.sha256`, `shared.test.sh`), write `repo.sh` and `fixture.sh`.** `sh scripts/release/shared.test.sh` must pass on the copies as they are. The lock's version is `awk '$1 == "version" { print $2; exit }' internal/console/console.lock`, as `ci.yml` reads it.

- [ ] **Step 4: Write `scripts_test.go` and the Makefile target.**

```make
# The release scripts' tests (scripts/release/*.test.sh), which make test also runs through internal/release.
test-release:
	@for t in scripts/release/*.test.sh; do sh "$$t" || exit 1; done
```

  Add `test-release` to `.PHONY`.

- [ ] **Step 5: Run.**

  Run: `make test-release && OS_REQUIRE_PEERS=1 go test -race -count=1 -v ./internal/release/`
  Expected: every row `ok`; the Go test passes with one subtest per script, `shared.test.sh` among them.

- [ ] **Step 6: Commit.**

```bash
git add scripts/release internal/release Makefile
git commit -m "ci(release): plan.sh and publish.sh, with the console lock's MAJOR.MINOR rule"
```

---

### Task 9: [server] `archives.sh`, `notes.sh`, `build.sh`, and every platform compiled in CI

**Files:**
- Create: `scripts/release/archives.sh`, `scripts/release/notes.sh`, `scripts/release/build.sh`, `scripts/release/build.test.sh`
- Modify: `.github/workflows/ci.yml` (`vet`: one step)

**Interfaces:**
- Consumes: Task 8's `lib.sh` and `repo.sh`; Task 7's `platforms.txt`; CI's artifacts `ostranscoder-amd64.tar` and `ostranscoder-arm64.tar`, each holding one directory `ostranscoder-<arch>/` with `ostranscoder`, `lib/`, `LICENSE-ffmpeg/` and `LICENSE-dejavu`.
- Produces:

```
sh scripts/release/archives.sh TAG STAGE DIST
  STAGE:  one directory per platform name, holding that platform's files
  env:    SOURCE_DATE_EPOCH (required: "SOURCE_DATE_EPOCH is not set")
  writes: DIST/open-streamer-TAG-<name>.tar.gz, or .zip when STAGE/<name>/openstreamer.exe exists;
          every entry is under open-streamer-TAG-<name>/
  rules:  entries sorted bytewise; mtime SOURCE_DATE_EPOCH; owner and group 0; directories and files with an
          execute bit 0755, other files 0644; gzip -n; zip -X with TZ=UTC and no directory entries;
          a symlink or special file under STAGE is exit 1 "the stage holds a symlink or a special file"

sh scripts/release/notes.sh TAG
  stdout: R-RL8's server notes, read from internal/console/console.lock (version and sha256),
          scripts/release/platforms.txt (the names) and scripts/ffmpeg-dev.sh (the line release=, and both asset= lines, which sit tab-indented in a case on the architecture: each is printed with its arch, amd64 and arm64)

sh scripts/release/build.sh --compile-only
  compiles every line of platforms.txt with CGO_ENABLED=0 to /dev/null; prints "ok <name>" per platform;
  exit 1 "these platforms do not build: <names>" after trying all of them

sh scripts/release/build.sh TAG OUT BUNDLES
  BUNDLES: the directory holding ostranscoder-amd64.tar and ostranscoder-arm64.tar
  does:   for each platform: CGO_ENABLED=0 GOOS GOARCH [VAR] go build -trimpath -ldflags "-s -w -X main.version=TAG"
            into the stage as openstreamer (openstreamer.exe on windows), plus LICENSE and
            cmd/openstreamer/openstreamer.example.yaml as openstreamer.example.yaml;
          for linux-amd64 and linux-arm64: the bundle's four entries beside it;
          archives.sh with SOURCE_DATE_EPOCH = the commit's time (git log -1 --format=%ct);
          (cd OUT/dist && LC_ALL=C sha256sum -- * > SHA256SUMS); the list check against release_assets TAG;
          notes.sh TAG > OUT/notes/NOTES.md
  checks: on a linux/amd64 host: the stage's linux-amd64 openstreamer -version prints exactly TAG; and, from the
          unpacked linux-amd64 archive, in another directory with LD_LIBRARY_PATH unset, ostranscoder -version matches
          ^ostranscoder wire [0-9]+ libavcodec 62\.[0-9]+\.[0-9]+$
  exit 1: F1's message; "a transcoder bundle is missing"; "these platforms do not build: <names>";
          "the built assets are not the expected list"; "openstreamer prints the wrong version";
          "the archive's ostranscoder does not run"
```

- [ ] **Step 1: Write the failing test `scripts/release/build.test.sh`.** A helper `stage3` makes `$T/stage` with `linux-amd64/` (`openstreamer` mode 0700, `LICENSE` mode 0600, `openstreamer.example.yaml`, `ostranscoder` 0755, `lib/libx.so.1`, `LICENSE-ffmpeg/COPYING`, `LICENSE-dejavu`), `darwin-arm64/` (`openstreamer`, `LICENSE`, `openstreamer.example.yaml`) and `windows-amd64/` (`openstreamer.exe`, `LICENSE`, `openstreamer.example.yaml`), every file with a different mtime.

  | Row | Do | Assert |
  |---|---|---|
  | `assets` | `release_assets v2.0.1` | the first line is `SHA256SUMS`; one line per line of `platforms.txt` plus one; `open-streamer-v2.0.1-linux-amd64.tar.gz` and `open-streamer-v2.0.1-windows-amd64.zip` are there; no `windows-*.tar.gz`; the output is sorted (`LC_ALL=C sort -c`) |
  | `names` | `SOURCE_DATE_EPOCH=1765152000 archives.sh v2.0.1 "$T/stage" "$T/d1"` | `ls d1` is exactly `open-streamer-v2.0.1-darwin-arm64.tar.gz`, `…-linux-amd64.tar.gz`, `…-windows-amd64.zip` |
  | `one-top-dir` | `tar -tzf` and `unzip -Z1` of each | every entry starts with `open-streamer-v2.0.1-<name>/` |
  | `linux-content` | `tar -tvzf` of the linux archive | holds `openstreamer`, `ostranscoder`, `lib/libx.so.1`, `LICENSE`, `LICENSE-ffmpeg/COPYING`, `LICENSE-dejavu`, `openstreamer.example.yaml`; `openstreamer` and `ostranscoder` are `-rwxr-xr-x`, `LICENSE` is `-rw-r--r--`; owner `0/0`; every date is `2025-12-08 00:00` (listed with `TZ=UTC`) |
  | `deterministic` | run again into `$T/d2`, after `touch` on every staged file | the sha256 of each of the three files is equal in `d1` and `d2` |
  | `no-epoch` | without `SOURCE_DATE_EPOCH` | exit 1, `release: SOURCE_DATE_EPOCH is not set` |
  | `symlink` | a symlink in the stage | exit 1, `release: the stage holds a symlink or a special file` |
  | `notes` | `notes.sh v2.0.1` in a directory holding a fixture lock (`version v2.0.0`, `sha256 <64 × b>`), a two-line `platforms.txt` and an `ffmpeg-dev.sh` fixture with `release=autobuild-X` and a `case` whose `amd64)` and `arm64)` branches each hold a tab-indented `asset=` line (`asset=ff-amd64.tar.xz`, `asset=ff-arm64.tar.xz`) | stdout holds `Open Streamer v2.0.1`, `console v2.0.0`, 64 `b`, `autobuild-X`, `ff-amd64.tar.xz` beside `amd64` and `ff-arm64.tar.xz` beside `arm64`, `sha256sum -c`, and the sentence that only `linux-amd64` and `linux-arm64` carry the transcoder |
  | `build-bad-tag` | `build.sh v2.0 "$T/o" "$T/b"` | exit 1, F1's message; `$T/o` not created |
  | `build-no-bundle` | `build.sh v2.0.1 "$T/o" "$T/empty"` | exit 1, `release: a transcoder bundle is missing`, before any `go build` (the test puts a `go` that exits 99 first on PATH and asserts it was not run) |

- [ ] **Step 2: Run it and see it fail.**

  Run: `sh scripts/release/build.test.sh`
  Expected: FAIL (the three scripts are missing).

- [ ] **Step 3: Implement the three scripts.** In `archives.sh`, copy each platform's stage into a work directory, set the modes and `touch -d "@$SOURCE_DATE_EPOCH"` there, then `tar --format=ustar --sort=name --mtime="@$SOURCE_DATE_EPOCH" --owner=0 --group=0 --numeric-owner` piped through `gzip -n -9`, and for zip a sorted file list fed to `TZ=UTC zip -X -q -@`. `build.sh` tries every platform before failing, so one run names every platform that broke.

- [ ] **Step 4: Run the tests.**

  Run: `make test-release`
  Expected: every row `ok`.

- [ ] **Step 5: Compile every platform once.**

  Run: `GOTOOLCHAIN=go1.26.11 sh scripts/release/build.sh --compile-only`
  Expected: one `ok <name>` per line of `platforms.txt`; exit 0. With a cold build cache it takes about 26 s per platform on this machine (review round 2 measured 20 minutes for all 47 targets); note the time in the ledger.

- [ ] **Step 6: Run the real build once,** with the bundle of this host: `make ostranscoder`, then tar `dist/ostranscoder-amd64` as CI does (`tar -C dist -cf <scratch>/bundles/ostranscoder-amd64.tar ostranscoder-amd64`), make a stand-in for arm64 from a copy of that directory named `ostranscoder-arm64` (the arm64 archive of this run is then wrong; the whole output is deleted afterwards), and run `sh scripts/release/build.sh "$(cat VERSION)" <scratch>/out <scratch>/bundles`.

  Expected: exit 0; `(cd out/dist && sha256sum -c SHA256SUMS)` prints 37 `OK`; `dist/` holds 38 files. Remove the scratch output.

- [ ] **Step 7: Add the compile to CI's `vet` job,** after `go vet ./...`. Its build cache is a directory of its own: 37 targets' objects must not go into the cache that `setup-go` saves and shares with the other jobs. So this step starts cold on every run and adds 15 to 20 minutes to `vet`, which has no time limit today and gets `timeout-minutes: 40`.

```yaml
      - name: Build openstreamer for every release platform
        env:
          GOCACHE: ${{ runner.temp }}/platforms-gocache
        run: sh scripts/release/build.sh --compile-only
```

- [ ] **Step 8: Commit.**

```bash
git add scripts/release .github/workflows/ci.yml
git commit -m "ci(release): one archive per platform, the transcoder bundle on Linux amd64 and arm64"
```

---

### Task 10: [server] The workflows, `promoted.sh`, and the shape tests

**Files:**
- Create: `.github/workflows/release.yml`, `.github/workflows/release-gate.yml`, `.github/workflows/promoted.yml`, `scripts/release/promoted.sh`, `scripts/release/promoted.test.sh`, `internal/release/workflow_test.go`
- Modify: `.github/workflows/ci.yml` (`on:` and the `coverage` job)

**Interfaces:**
- Consumes: Tasks 8 and 9 (the scripts); `ci.yml`'s artifacts `ostranscoder-amd64` and `ostranscoder-arm64`.
- Produces: the check name `release-gate`; the workflow names `Release` and `Promoted`; the job `check` of `promoted.yml` with the output `tag`, which M6c's `docs` job needs.

```
sh scripts/release/promoted.sh
  env:    TAG, GH_REPO; GH_TOKEN for gh; RELEASE_RETRY_SLEEP (seconds between reads of Latest, default 5;
          the tests set 0)
  Latest: read with gh_latest up to 6 times, RELEASE_RETRY_SLEEP apart, until it names TAG; a 404 counts as
          "not yet". /releases/latest lagged a few seconds after the trial's promotion (facts §T9).
  stdout: "tag=<TAG>" for $GITHUB_OUTPUT
  exit 1, after "release: ":
    "the version is not vMAJOR.MINOR.PATCH"
    "<TAG> has no release"                               (gh_release: status 4)
    "<TAG> is not promoted: it is still a pre-release or a draft"
    "<TAG> is promoted but Latest is <x>: edit the release, tick \"Set as the latest release\", then run this again"
       (only when TAG is above every other promoted release: the rows of gh_releases with draft=false and prerelease=false)
```

- [ ] **Step 1: Write the failing tests.**

  `scripts/release/promoted.test.sh`, against the fake (`after` is what `gh_release` prints, `latest` what `gh_latest` prints, `releases` the list):

  | Row | State | Want |
  |---|---|---|
  | `ok` | `TAG=v2.0.1`; `after` = `false false 5`; `latest` = `v2.0.1`; `releases` = `1 false false v2.0.0`, `2 false false v2.0.1` | 0, stdout `tag=v2.0.1` |
  | `prerelease` | `after` = `false true 5` | 1, `v2.0.1 is not promoted: it is still a pre-release or a draft` |
  | `draft` | `after` = `true false 5` | the same |
  | `none` | no `after` | 1, `v2.0.1 has no release` |
  | `latest-not-moved` | as `ok` with `latest` = `v2.0.0` | 1, the `Latest is v2.0.0` sentence; `latest-reads` is 6 |
  | `latest-lags` | as `ok` with `latest` = the lines `404`, `v2.0.0`, `v2.0.1` | 0, stdout `tag=v2.0.1`; `latest-reads` is 3 |
  | `older-promoted-late` | `TAG=v2.0.0`; `releases` as `ok`; `latest` = `v2.0.1` | 0, `tag=v2.0.0` (an older release need not be Latest) |
  | `bad-tag` | `TAG=v2.0.1-rc.1` | 1, F1's message; the fake was not called |
  | `read-fails` | `break` = `500` | 1, `GitHub could not be read` |

  `internal/release/workflow_test.go` (package `release`; it decodes each file under `../../.github/workflows/` into `map[string]any` with `go.yaml.in/yaml/v3`, where the key `on` stays the string `"on"`):

```go
// TestReleaseTriggers: release.yml's on is exactly {push: {branches: [release]}, workflow_dispatch: nil}.
func TestReleaseTriggers(t *testing.T)
// TestNoTagTrigger: no file under .github/workflows has on.push.tags. (It proves this tree only: a tag pushed
// onto an older commit runs that commit's files, R-RL13.)
func TestNoTagTrigger(t *testing.T)
// TestReleasePermissions: release.yml's top permissions are exactly {contents: read}; the only job with a
// permissions key is publish, with exactly {contents: write}. release-gate.yml: {contents: read}, no job override.
// promoted.yml: top {contents: read}; the one job that may have a permissions key is a job named docs (M6c's),
// with exactly {contents: read, pages: write, id-token: write}; check has none. No job in any of the three files
// other than promoted.yml's docs holds pages or id-token, and no job anywhere in promoted.yml holds contents: write.
// Today promoted.yml has no docs job, so its exemption is tested with a fixture YAML in the test itself (one docs job
// with those three permissions passes; the same job with contents: write, or a job named other with pages: write, fails).
func TestReleasePermissions(t *testing.T)
// TestReleaseConcurrency: the group is "${{ github.event_name == 'push' && 'release' || 'rehearsal' }}" and cancel-in-progress is false.
func TestReleaseConcurrency(t *testing.T)
// TestPublishJob: if is "${{ !cancelled() && github.event_name == 'push' && github.ref == 'refs/heads/release' && needs.plan.result == 'success' && (needs.plan.outputs.todo != 'true' || needs.build.result == 'success') }}";
// exactly one step has run, and it is `sh scripts/release/publish.sh "$RUNNER_TEMP/release"`, with env
// RELEASE_TODO "${{ needs.plan.outputs.todo }}"; the download-artifact step has if
// "needs.plan.outputs.todo == 'true'"; the checkout step has sparse-checkout "scripts/release" and
// persist-credentials false; no step uses setup-go.
func TestPublishJob(t *testing.T)
// TestRehearseJob: if is "github.event_name == 'workflow_dispatch'"; its run step's env has RELEASE_DRY_RUN "1"
// and no RELEASE_TODO.
func TestRehearseJob(t *testing.T)
// TestEveryCheckoutDropsCredentials: in release.yml, release-gate.yml and promoted.yml every actions/checkout step
// has persist-credentials false.
func TestEveryCheckoutDropsCredentials(t *testing.T)
// TestActionsPinned: in those three files every uses that does not start with "./" matches ^[\w-]+/[\w-]+@[0-9a-f]{40}$.
func TestActionsPinned(t *testing.T)
// TestTranscoderJobsPinned: in ci.yml's jobs transcoder-amd64 and transcoder-arm64, whose artifacts a release
// publishes, every uses matches the same pattern, and the four actions are at the commits of Global Constraints.
func TestTranscoderJobsPinned(t *testing.T)
// TestBuildJob: release.yml's build job has timeout-minutes 45, no permissions key, and its checkout has
// persist-credentials false.
func TestBuildJob(t *testing.T)
// TestReleaseRunsCIWithoutCoverage: release.yml's ci job uses ./.github/workflows/ci.yml with {release: true} and
// if "needs.plan.outputs.todo == 'true'"; ci.yml's on.workflow_call.inputs.release is {type: boolean, default: false};
// ci.yml's coverage job has if "${{ !inputs.release }}"; no other job's if mentions inputs.
func TestReleaseRunsCIWithoutCoverage(t *testing.T)
// TestCIStillRunsOnPullRequests: ci.yml's on.pull_request.branches holds main.
func TestCIStillRunsOnPullRequests(t *testing.T)
// TestGate: release-gate.yml's on is exactly {pull_request: {branches: [release]}}; its one job is release-gate;
// no run string holds "${{"; the step's env has RELEASE_PR_HEAD_REF "${{ github.head_ref }}".
func TestGate(t *testing.T)
// TestPromoted: promoted.yml's on is {release: {types: [released]}, workflow_dispatch: {inputs: {tag: …required true}}};
// its job check has the output tag; no run string holds "${{".
func TestPromoted(t *testing.T)
```

- [ ] **Step 2: Run them and see them fail.**

  Run: `sh scripts/release/promoted.test.sh; go test ./internal/release/`
  Expected: FAIL (no `promoted.sh`; the workflow files are missing).

- [ ] **Step 3: Implement `promoted.sh`** to the Interfaces block, with `gh_release`, `gh_latest` and `gh_releases` of `lib.sh`.

- [ ] **Step 4: Change `ci.yml`.** Three edits and nothing else. The third: in the jobs `transcoder-amd64` and `transcoder-arm64` (and in no other job), each `uses:` gets its commit from Global Constraints with the version as a comment, for example `- uses: actions/checkout@11d5960a326750d5838078e36cf38b85af677262 # v4.4.0`. That is seven lines: `checkout`, `setup-go` and `upload-artifact` in each job, and `golangci-lint-action` in `transcoder-amd64`. The first two:

```yaml
on:
  pull_request:
    branches: [main, rebuild]
  # release.yml calls this file on the merge commit it is about to tag.
  workflow_call:
    inputs:
      release:
        description: true in a release run, which skips the coverage job (the test job runs the same suite)
        type: boolean
        default: false
```

  and on the `coverage` job, before `needs:`: `if: ${{ !inputs.release }}`.

- [ ] **Step 5: Write the three workflows.** `<checkout>`, `<setup-go>`, `<upload>` and `<download>` stand for the four pins of Global Constraints' first list (v7.0.1, v7.1.0, v7.0.2, v8.0.2), each written with its version as a comment.
  - `release.yml`, whole. It has the shape of the console's; what differs is the header, `release: true`, and the `build` job.

```yaml
name: Release

# Cut by merging main into release with a merge commit (README, "Releasing").
# plan refuses a bad release in seconds; ci runs ci.yml on the merge commit,
# without the coverage job; build makes one archive per platform of
# scripts/release/platforms.txt with a read-only token, the two Linux
# transcoder platforms with the ostranscoder bundle ci built in this run;
# publish creates the tag and the pre-release, or, when the commit is already
# tagged, checks that its release is public. The user promotes it in the
# Releases page. A run started by hand is a rehearsal: it publishes nothing.

on:
  push:
    branches: [release]
  workflow_dispatch:

permissions:
  contents: read

concurrency:
  group: ${{ github.event_name == 'push' && 'release' || 'rehearsal' }}
  cancel-in-progress: false

jobs:
  plan:
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    outputs:
      tag: ${{ steps.plan.outputs.tag }}
      todo: ${{ steps.plan.outputs.todo }}
    steps:
      - uses: <checkout>
        with:
          fetch-depth: 0
          persist-credentials: false
      - id: plan
        env:
          MODE: ${{ github.event_name == 'push' && 'release' || 'rehearse' }}
        run: |
          if [ "$MODE" = release ]; then
            sh scripts/release/plan.sh >> "$GITHUB_OUTPUT"
          else
            sh scripts/release/plan.sh --rehearse >> "$GITHUB_OUTPUT"
          fi

  ci:
    needs: plan
    if: needs.plan.outputs.todo == 'true'
    uses: ./.github/workflows/ci.yml
    with:
      release: true

  build:
    needs: [plan, ci]
    runs-on: ubuntu-24.04
    timeout-minutes: 45
    env:
      TAG: ${{ needs.plan.outputs.tag }}
    steps:
      - uses: <checkout>
        with:
          persist-credentials: false
      - uses: <setup-go>
        with:
          go-version-file: go.mod
          cache: false
      - uses: <download>
        with:
          pattern: ostranscoder-*
          path: ${{ runner.temp }}/bundles
          merge-multiple: true
      - run: sh scripts/release/build.sh "$TAG" "$RUNNER_TEMP/release" "$RUNNER_TEMP/bundles"
      - uses: <upload>
        with:
          name: release
          path: ${{ runner.temp }}/release
          if-no-files-found: error
          retention-days: 7
          compression-level: 0

  # Publish mode after a build; check mode when plan found the tag at this
  # commit (todo=false): then publish only proves that the tag has a public
  # release, and fails if it has none, so such a run is never green and silent.
  publish:
    needs: [plan, build]
    if: ${{ !cancelled() && github.event_name == 'push' && github.ref == 'refs/heads/release' && needs.plan.result == 'success' && (needs.plan.outputs.todo != 'true' || needs.build.result == 'success') }}
    runs-on: ubuntu-24.04
    timeout-minutes: 15
    permissions:
      contents: write
    steps:
      - uses: <checkout>
        with:
          sparse-checkout: scripts/release
          persist-credentials: false
      - if: needs.plan.outputs.todo == 'true'
        uses: <download>
        with:
          name: release
          path: ${{ runner.temp }}/release
      - env:
          GH_TOKEN: ${{ github.token }}
          GH_REPO: ${{ github.repository }}
          TAG: ${{ needs.plan.outputs.tag }}
          RELEASE_TODO: ${{ needs.plan.outputs.todo }}
        run: sh scripts/release/publish.sh "$RUNNER_TEMP/release"

  rehearse:
    needs: [plan, build]
    if: github.event_name == 'workflow_dispatch'
    runs-on: ubuntu-24.04
    timeout-minutes: 15
    steps:
      - uses: <checkout>
        with:
          sparse-checkout: scripts/release
          persist-credentials: false
      - uses: <download>
        with:
          name: release
          path: ${{ runner.temp }}/release
      - env:
          GH_TOKEN: ${{ github.token }}
          GH_REPO: ${{ github.repository }}
          TAG: ${{ needs.plan.outputs.tag }}
          RELEASE_DRY_RUN: "1"
        run: sh scripts/release/publish.sh "$RUNNER_TEMP/release"
```

  - `release-gate.yml`, whole:

```yaml
name: Release gate

# Required on pull requests into release. It judges the pull request's test
# merge commit with the checks the release run repeats after the merge.

on:
  pull_request:
    branches: [release]

permissions:
  contents: read

jobs:
  release-gate:
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    steps:
      - uses: <checkout>
        with:
          fetch-depth: 0
          persist-credentials: false
      - env:
          RELEASE_PR_HEAD_REF: ${{ github.head_ref }}
          RELEASE_PR_HEAD_REPO: ${{ github.event.pull_request.head.repo.full_name }}
        run: sh scripts/release/plan.sh --pr
```

  - `promoted.yml`:

```yaml
name: Promoted

# Runs when the user turns a pre-release into a release (Releases → Edit →
# clear "Set as a pre-release"), or by hand with the tag. check proves the
# promotion. M6c adds its docs job here, after check. By policy no job here
# edits a release: promotion is the user's act, and a promotion by
# GITHUB_TOKEN would start no released event. This workflow only reads.

on:
  release:
    types: [released]
  workflow_dispatch:
    inputs:
      tag:
        description: the promoted release's tag (vMAJOR.MINOR.PATCH)
        required: true
        type: string

permissions:
  contents: read

concurrency:
  group: promoted
  cancel-in-progress: false

jobs:
  check:
    runs-on: ubuntu-24.04
    timeout-minutes: 5
    outputs:
      tag: ${{ steps.check.outputs.tag }}
    steps:
      - uses: <checkout>
        with:
          sparse-checkout: scripts/release
          persist-credentials: false
      - id: check
        env:
          GH_TOKEN: ${{ github.token }}
          GH_REPO: ${{ github.repository }}
          TAG: ${{ github.event.release.tag_name || inputs.tag }}
        run: sh scripts/release/promoted.sh >> "$GITHUB_OUTPUT"
```

- [ ] **Step 6: Run everything.**

  Run: `make test-release && go test -race -count=1 ./internal/release/ && go build ./... && go vet ./... && GOTOOLCHAIN=go1.26.11 go vet ./...`
  Expected: all pass.

- [ ] **Step 7: Commit.**

```bash
git add .github/workflows scripts/release internal/release
git commit -m "ci(release): the release, gate and promoted workflows; a release run skips coverage"
```

---

### Task 11: [server] The maintainer's docs

**Files:**
- Modify: `README.md` (a new section "### Releasing" before "### Metrics and logs"), `CLAUDE.md` (Commands, and one paragraph), `docs/REBUILD_PLAN.md` (the milestone table and a section "M6r, the release flow")

**Interfaces:**
- Consumes: every name of Tasks 7 to 10.
- Produces: the text the user follows.

- [ ] **Step 1: Write README "Releasing"** as plain steps:
  1. The version is the file `VERSION`, `vMAJOR.MINOR.PATCH`; it shares `MAJOR.MINOR` with the console that `console.lock` pins. No release candidates.
  2. In a pull request into `main`: edit `VERSION`. To embed a newer console, pin it in the same pull request (`make console-sync VERSION=… SHA256=…`); a console pre-release can be pinned.
  3. Open a pull request from `main` into `release`, titled `Release vX.Y.Z`. `release-gate` must be green. Never click "Update branch" on it.
  4. Merge it with "Create a merge commit". Work on `main` can go on meanwhile: the release is cut from the merge commit, whatever is merged into `main` during the run.
  5. About 45 to 70 minutes later (the whole CI without `coverage`, then the build of every platform) the Releases page shows `vX.Y.Z` as a pre-release: one archive per platform and `SHA256SUMS`. It is public; "Latest" has not moved. The tag is on the merge commit on `release`, not on `main`.
  6. Try it with the console. Then promote the console first if it is still a pre-release, then the server: Edit, clear "Set as a pre-release", tick "Set as the latest release", Update. The `Promoted` workflow checks it.
  7. A bad candidate: delete the release (without `--cleanup-tag`: the tag ruleset refuses the tag's deletion), keep the tag, fix on `main`, release the next PATCH. Once immutable releases are on, that number can never be used again on GitHub either.
  - A paragraph **"Never push a `v*` tag by hand."** The release run makes the tag. A tag pushed by hand onto a v1 commit starts v1's release workflow, which that commit still carries, and publishes a v1 build as a full release. Before any `git push --tags`, check `git tag -l 'v*'` against `git ls-remote --tags origin`.
  - A paragraph **"`GitHub refused the release`"**: what it means (GitHub answered 404 or 403 to the release run's own token; it does that only for a commit that no branch reaches, so it is not expected here), that nothing was published and the number is free, and what to do ("Re-run failed jobs" once; if it is refused again, report it).
  - A paragraph **"A run that fails with `tagged at this commit but has no release`"**: the commit carries the version's tag but no public release (a withdrawn candidate, or a tag pushed by hand); nothing is published again; bump and release the next PATCH.
  - A table "What each archive holds and where it was tested" (R-RL7's two tables, shortened).
  - The table "When something goes wrong": R-RL11, all nineteen rows.
  - One sentence: **do not draft a release for a version by hand** in the Releases page: the release run deletes every draft of its tag before it publishes (P8); edit the notes after publication instead.
  - "A rehearsal": Actions → Release → Run workflow publishes nothing.
  - One sentence on development builds: `make openstreamer` prints `vX.Y.Z-dev+<commit>`.
  - One sentence on the shared scripts: `lib.sh`, `plan.sh`, `publish.sh`, `fake-gh.sh` and `testlib.sh` are the console repository's, byte for byte; a change is made there first, with `shared.sha256`, and copied here.

- [ ] **Step 2: `CLAUDE.md`.** In Commands add `make test-release  # the release scripts' tests (scripts/release/*.test.sh); make test runs them too (internal/release)` and change `make openstreamer`'s comment to say what it stamps. Add one paragraph "Releases": the version is `VERSION`; a release is a merge of `main` into `release`; the guards are `scripts/release/plan.sh` and `publish.sh`, shared byte for byte with the console repo and checked by `shared.test.sh`; never push a `v*` tag by hand (on a v1 commit it starts v1's release workflow, and no GitHub setting can refuse it); by policy no workflow job edits or promotes a release.

- [ ] **Step 3: `docs/REBUILD_PLAN.md`.** Add the row `| M6r ([plan](superpowers/plans/2026-12-08-m6r-release-flow.md)) | The release flow of both repos … | M6b | R-RL1's five points; the server's own first release (the plan's Tasks 16 to 18) is carried into M7 |` after the M6b row, a short section listing R-RL1 to R-RL15 in one line each, and in the M7 row's exit criterion the words "then the server's `v2.0.0` is cut by the release flow and promoted (M6r plan, Tasks 16 to 18)".

- [ ] **Step 4: Check.**

  Run: `make test` (the README tests of `internal/events` and others read it) `&& make lint && grep -c 'GitHub refused the release' README.md && grep -c 'has no release' README.md && grep -c 'by hand' README.md CLAUDE.md && grep -c 'skip ci' README.md`
  Expected: pass; every count is at least 1.

- [ ] **Step 5: Commit.**

```bash
git add README.md CLAUDE.md docs/REBUILD_PLAN.md
git commit -m "docs: releasing the server through the release branch"
```

---

### Task 12: [both] The cross-repo check, the gates, the pull requests

**Files:** none new.

**Interfaces:**
- Consumes: the console branch `m6r/release-flow` (Tasks 2 to 6) in `/home/ntt/Desktop/workplace/osv2-m6r-console` and the server branch `m6r/impl` (Tasks 7 to 11) in `/home/ntt/Desktop/workplace/osv2-m6r`, both local.
- Produces: two pull requests.

- [ ] **Step 1: The shared files are equal.**

  Run: `for f in lib.sh plan.sh publish.sh fake-gh.sh testlib.sh shared.sha256 shared.test.sh; do cmp /home/ntt/Desktop/workplace/osv2-m6r-console/scripts/release/$f /home/ntt/Desktop/workplace/osv2-m6r/scripts/release/$f || echo "DIFFERS $f"; done`, and `sh scripts/release/shared.test.sh` in each checkout.
  Expected: no output from the loop; both tests pass. A difference is fixed in the console's copy first, then copied. After this step drift is caught in each repo by its own `shared.test.sh`, on every pull request.

- [ ] **Step 2: The console's gate.** `npm run ci` and `OSV2_SERVER_DIR=/home/ntt/Desktop/workplace/osv2-m6r npm run e2e:local`. Expected: both exit 0.

- [ ] **Step 3: The server's gate.** With the `osv2-mtx-m2c` container running: `sh /home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/scripts/gate.sh /home/ntt/Desktop/workplace/osv2-m6r <an output folder in the scratch folder>` (cover, covercheck, the pinned toolchain, lint, vet for Linux, Windows and macOS, tidy, gosrt, the transcoder tests, the CI peers). Expected: every line of `summary` ends in `rc=0`; `cover.log` lists `internal/release` as `ok`.

- [ ] **Step 4: No secret, no path.**

  Run: `grep -rn 'set -x\|/home/\|ghp_\|github_pat_' scripts/release .github/workflows` in both checkouts.
  Expected: no output.

- [ ] **Step 5 (stop point S1): the console's pull request.** After the user's yes: push `m6r/release-flow`, open the PR into `main`, wait for `verify`, `go` and `e2e`, and merge it (the user, or the controller on the user's word).

- [ ] **Step 6: the server's pull request.** Push `m6r/impl`, open the PR into `rebuild`, wait for every check, merge. `vet` now takes 15 to 20 minutes more (37 cold compiles): note the measured time in the ledger, and tell the user if `vet` has become the longest job of the pull-request CI.

---

### Task 13: [console rollout] The `release` branch, its ruleset, a rehearsal

**Files:** none (GitHub settings of `ntt0601zcoder/open-streamer-console`).

**Interfaces:**
- Consumes: Task 12's merged PR. The trial confirmed what this task rests on: the gate runs on a branch whose first commit has no workflow (T2), Step 3's JSON binds the owner on a personal public repository (T3), a dispatch is a rehearsal that skips `publish` (T12 (a)), and the reset of R-RL11 row 9 works (T16).
- Produces: the branch `release` at `18a73ec189cdbaa7febfebbd46aa6f00a765490a` (the commit `v2.0.0` names today, an ancestor of `main`; at that commit `release.yml` runs on tags only and `ci.yml` on pushes to `main` and `v2` only, so creating the branch starts no run); the ruleset "release branch".

- [ ] **Step 1 (stop point S2):** ask the user, showing the two commands of Steps 2 and 3.

- [ ] **Step 2: Create the branch.**

```bash
gh api -X POST repos/ntt0601zcoder/open-streamer-console/git/refs \
  -f ref=refs/heads/release -f sha=18a73ec189cdbaa7febfebbd46aa6f00a765490a
gh run list -R ntt0601zcoder/open-streamer-console --branch release --limit 5
```

  Expected: the ref is created; the run list is empty.

- [ ] **Step 3: Create the ruleset** from a file `release-branch.json` in the scratch folder:

```json
{
  "name": "release branch",
  "target": "branch",
  "enforcement": "active",
  "conditions": { "ref_name": { "include": ["refs/heads/release"], "exclude": [] } },
  "bypass_actors": [],
  "rules": [
    { "type": "deletion" },
    { "type": "non_fast_forward" },
    { "type": "pull_request", "parameters": {
        "required_approving_review_count": 0,
        "dismiss_stale_reviews_on_push": false,
        "require_code_owner_review": false,
        "require_last_push_approval": false,
        "required_review_thread_resolution": false,
        "allowed_merge_methods": ["merge"] } },
    { "type": "required_status_checks", "parameters": {
        "strict_required_status_checks_policy": false,
        "required_status_checks": [ { "context": "release-gate" } ] } }
  ]
}
```

```bash
gh api -X POST repos/ntt0601zcoder/open-streamer-console/rulesets --input release-branch.json
```

- [ ] **Step 4: Read it back.** No forbidden push is tried on the real repository: the trial tried them (T3, facts §T3), and a push that got through here would move `release`.

  Run: `gh api repos/ntt0601zcoder/open-streamer-console/rulesets --jq '.[] | "\(.name) \(.enforcement)"'` and `gh api repos/ntt0601zcoder/open-streamer-console/rules/branches/release --jq '.[].type' | sort | tr '\n' ' '`.
  Expected: `release branch active`; `deletion non_fast_forward pull_request required_status_checks`; `gh api repos/ntt0601zcoder/open-streamer-console/rulesets/<id> --jq .current_user_can_bypass` prints `never` (as in the trial); `release` still names `18a73ec`. The `main` protection is unchanged (`verify`, `e2e`, `go`).

- [ ] **Step 5: One rehearsal.** `gh workflow run release.yml -R ntt0601zcoder/open-streamer-console --ref main`.
  Expected: `plan`, `ci` (three jobs), `build` and `rehearse` green; `publish` skipped. The log of `rehearse` holds three lines: `dry run: a real run would stop: release has moved on from this commit: nothing is published`, `dry run: a real run would stop: v2.0.0 is already tagged at another commit` (the old `v2.0.0` is an annotated tag, object `4ff1abb`, pointing at `18a73ec`: either way not the dispatched commit), and `dry run: would publish v2.0.0 at <the dispatched sha> with 6 assets`. It holds no line about drafts (its token cannot see them, facts §T7) and no `already public`: that exit needs the tag at the commit of the run. No release and no tag were created: `gh release list` and `git ls-remote --tags` are as before. `main`'s own CI may run at the same time: the two are in different groups (Task 5 Step 5).

- [ ] **Step 6 (optional; stop point S2a): try `publish`'s `if` on the scratch repository first.** The condition of R-RL4 is first run on a real repository in Task 14 Step 8, after the deletion. The scratch repository `release-flow-scratch` still exists (Q6), so it can be tried there first. Ask the user (D8 allows the scratch repository; nothing touches the two real repositories). Skip this step if the user declines; Task 14 Step 8 still tries the condition.
  - In the scratch `main`, change the miniature's `publish` job: its `if` becomes R-RL4's expression exactly, and its one step, when `needs.plan.outputs.todo != 'true'`, prints `check mode todo=<the value>` and exits 0 without calling `gh` (the miniature's own script would try to create the release again); otherwise it publishes as before. Merge it into `main`, then into `release` with `VERSION` bumped, and let that run publish.
  - Then `gh run rerun <that run>` ("Re-run all jobs").
  - Expected: `plan` prints `todo=false`; `ci` and `build` are skipped; `publish` runs and prints `check mode todo=false`; the run is green; the releases and tags are as before. If `publish` was skipped, R-RL4's condition does not work on GitHub: stop, report, and the plan goes back to its writer before Task 14.

---

### Task 14: [console rollout] `v2.0.0` again, and the server's re-pin

**Files:**
- Console (a PR into `main`): `CHANGELOG.md`
- Server (a PR into `rebuild`): `internal/console/console.lock`, `internal/console/site/**`
- Kept outside both repos: `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/console-v2.0.0-old/` (the old release's files; not the scratchpad, which a reboot can clear). Called `<keep>` below.

**Interfaces:**
- Consumes: Task 13; D4 (the deletion is confirmed; the moment is S3). From the trial: deleting a release and its tag, then cutting the same tag on a newer merge commit, works while immutable releases are off (T11 shown), but the asset URL serves the **old** bytes for about a minute after the deletion and after the re-creation (facts §T11); Latest falls back to the highest remaining full release (T15 shown); with tag ruleset A active the owner cannot delete a `v*` tag (T4 shown); with immutable releases on a deleted release's tag can never be used again (T10 shown).
- Produces: the console's pre-release `v2.0.0` cut by the flow; a server `console.lock` with its sha256; the ruleset "release tags" (variant A).

**Why one step:** from the deletion until the server's re-pin is on `rebuild`, `console-embed` fails on every server pull request and on PR #53, because the pinned URL answers 404 and then serves other bytes. Every open server branch must take the re-pin from `rebuild` afterwards.

**The red window** opens at Step 4 (the deletion) and closes when Step 7's re-pin is merged into `rebuild`: about 50 to 75 minutes when all goes well (10 for the console's run, up to 5 for the URL to serve the new bytes, 35 to 60 for the re-pin's CI, which took 24 to 45 minutes on `rebuild` lately). No question to the user waits inside it: everything is asked at Step 1, including who clicks Merge in Step 5 (by default the controller, under S3's yes; Q5).

**No freeze of the console's `main`.** Merges into `main` during the release run do not stop it (T1b, T1c, facts §T14). What must hold is narrower: the release pull request merges the commit that Step 3's pre-flight tested; Step 5 checks it.

**The order of the two settings.** Every deletion and re-creation of `v2.0.0` in this task, the restore and the go-back included, happens while immutable releases are **off** in the console (Step 3 checks it; S6 turns them on only in Task 15): with them on, a deleted `v2.0.0` could never be created again (T10). Tag ruleset A is created only in Step 8, after the re-pin is merged: with A active, the deletion of Step 4 and the go-back's tag deletion would each fail on the tag (T4); the restore only reads and creates a tag, which A does not block. There is no reason to create it earlier: between Step 6 and Step 8 the only tag at risk is the new `v2.0.0`, and nothing in this task moves or deletes it unless the go-back is chosen.

**The abort rule.** Stop trying and restore the old release when one of these is true:
- two attempts of the `Release` run on `release` have failed (a first run and a re-run count as two), or
- 60 minutes have passed since Step 4 and no pre-release `v2.0.0` is published.

The restore, after checking that `git ls-remote --tags https://github.com/ntt0601zcoder/open-streamer-console.git v2.0.0` prints nothing (a tag there means stop and ask the user). Ruleset A does not exist yet when the abort rule applies (Step 8 creates it only after the re-pin is merged), so no ruleset is touched:

```bash
gh release create v2.0.0 -R ntt0601zcoder/open-streamer-console \
  --target 18a73ec189cdbaa7febfebbd46aa6f00a765490a --title v2.0.0 \
  --notes-file <keep>/notes.md <keep>/assets/*
```

- It runs with the user's token, which Step 3 checks holds `repo` and `workflow`, the scopes the trial's owner actions used. GitHub's workflow-file rule is not expected to bite: `18a73ec` is on `main` and `release`, and the rule needs a commit no branch reaches (facts §T1c).
- It makes the tag with the user's token, and `18a73ec` carries the tag-triggered `release.yml`; an owner's tag starts such a workflow (facts §Item 4, shown for `git push`; for a tag made through the release API it was not tried). If an old `Release` run starts there, cancel it at once (`gh run list -R ntt0601zcoder/open-streamer-console --workflow release.yml --event push --limit 1`, then `gh run cancel <id>`). Left alone it would fail at its last step, because the release exists already.
- Expected afterwards: a full release with six files; a fresh download of the tarball has the sha256 `a73e220409e0f464a87c2e7e857c089d1fd2bc5d2d982ae9a0f4631fd8a0c2db`, checked as in Step 7 (retry every 30 s for up to 5 minutes, because the URL may still serve the bytes of the deleted state, T11); a re-run of `console-embed` on a server pull request is green.
- Then stop and report to the user. `release` keeps whatever merge commit it has. A later attempt is a new S3, and a pull request `main` → `release` cannot be opened while `main` has no commit that `release` lacks. So the later attempt is either "Re-run all jobs" of the run at the head of `release`, after the restored `v2.0.0` is deleted again as in Step 4 (`plan` then finds no tag and publishes that merge commit), or, when a fix is needed, a new commit on `main` and a new release pull request.

**If the pre-release is published but the re-pin's CI is red because of the new console** (Step 7), the 60 minutes do not apply. Stop and ask the user, offering: fix forward (the console's `v2.0.1` through the flow, pinned instead; about an hour more of red), or go back. Going back deletes the new `v2.0.0` and its tag (`gh release delete v2.0.0 --cleanup-tag --yes`), then runs the restore above. Ruleset A does not exist yet (Step 8 creates it only after the re-pin is merged), so no ruleset is touched; immutable releases are still off, so `v2.0.0` can be created again. Step 3's pair test exists to make this case unlikely.

- [ ] **Step 1 (stop point S3):** ask the user, naming every act of Steps 2 to 8, the red window and its length, the abort rule with its restore (and the `gh run cancel` of the old `Release` run the restored tag may start) and the go-back, and showing the JSON of the tag ruleset that Step 8 will create. The question also asks who clicks Merge in Step 5: by default the controller runs `gh pr merge --merge` under this yes, because the abort clock runs from Step 4; if the user wants to click, the controller confirms the user is present just before Step 4.

- [ ] **Step 2: The changelog.** First, before anything is written: **the token can restore**: `gh api -i user 2>/dev/null | grep -i '^x-oauth-scopes:'` lists `repo` and `workflow` (the line holds scope names only, no token). A missing scope stops the task here, before any merge. Then, in a PR into the console's `main`: move every entry under `## Unreleased` into `## v2.0.0`, set that heading's date to today, leave an empty `## Unreleased`. `package.json` stays `2.0.0`. Merge when `verify`, `go` and `e2e` are green. Nothing is deleted before this is merged.

- [ ] **Step 3: Pre-flight. Nothing is deleted yet; a failure of any line stops the task here.**
  - **`main` is green:** `gh run list -R ntt0601zcoder/open-streamer-console --branch main --workflow ci.yml --limit 1 --json conclusion,headSha` prints `success` at `main`'s head. Write that sha down: Step 5 compares it.
  - **The server's `rebuild` is green:** the server's CI runs only on pull requests, so `--branch rebuild` lists PR #53's runs. Take `rebuild`'s head (`gh api repos/ntt0601zcoder/open-streamer/git/ref/heads/rebuild --jq .object.sha`) and the run of it: `gh run list -R ntt0601zcoder/open-streamer --branch rebuild --workflow ci.yml --limit 10 --json headSha,status,conclusion --jq '.[] | select(.headSha == "<that sha>")'`. Its `conclusion` must be `success`; while its `status` is `in_progress` or `queued`, wait (`gh run watch`) and read it again; no run for that sha, or any other conclusion, stops the task here. A red `rebuild` would turn Step 7's re-pin into a long red window.
  - **Immutable releases are off:** `gh api repos/ntt0601zcoder/open-streamer-console/immutable-releases --jq .enabled` prints `false`.
  - **No tag ruleset exists:** `gh api repos/ntt0601zcoder/open-streamer-console/rulesets --jq '[.[] | select(.target == "tag")] | length'` prints `0`.
  - **The old release is saved:**

    ```bash
    mkdir -p <keep>/assets
    gh release download v2.0.0 -R ntt0601zcoder/open-streamer-console -D <keep>/assets
    gh release view v2.0.0 -R ntt0601zcoder/open-streamer-console --json body --jq .body > <keep>/notes.md
    (cd <keep>/assets && sha256sum -c SHA256SUMS && sha256sum open-streamer-console-v2.0.0-site.tar.gz)
    ```

    Expected: six files in `<keep>/assets`, `SHA256SUMS` among them; five `OK`; the tarball's sha256 is `a73e220409e0f464a87c2e7e857c089d1fd2bc5d2d982ae9a0f4631fd8a0c2db`, the `sha256` line of `internal/console/console.lock` on `rebuild`.
  - **`plan.sh` will accept the merge:** in a fresh clone of the console in the scratch folder, with pushing disabled (`git remote set-url --push origin DISABLED`): `git checkout --detach origin/release && git merge --no-ff --no-edit origin/main && git tag -d v2.0.0 && RELEASE_MAIN_REF=origin/main sh scripts/release/plan.sh`.
    Expected: exit 0, stdout `tag=v2.0.0` and `todo=true`, nothing on stderr.
  - **The pair works:** in that clone at `origin/main`, `npm ci --ignore-scripts && npm run build`; in a scratch worktree of the server at `rebuild`: `make console-dev CONSOLE_DIR=<the clone> && make console-check && make console-smoke CONSOLE_DIR=<the clone>`.
    Expected: all pass. The `dev` lock this writes is never committed; remove the worktree afterwards.

- [ ] **Step 4: Delete the local tags, then the old release and its tag.** The local clones first: a clone that still holds `v2.0.0` at `18a73ec` could push it back, and at that commit the old workflow would publish it (R-RL13). Today the one clone is `/home/ntt/Desktop/workplace/open-streamer-console`; its worktrees `osv2-console-v2` and `osv2-console-v200` share its tags. Look for others before deleting.

```bash
git -C /home/ntt/Desktop/workplace/open-streamer-console tag -d v2.0.0
git -C /home/ntt/Desktop/workplace/open-streamer-console tag -l v2.0.0     # prints nothing
gh release delete v2.0.0 -R ntt0601zcoder/open-streamer-console --cleanup-tag --yes
git ls-remote --tags https://github.com/ntt0601zcoder/open-streamer-console.git v2.0.0
gh api repos/ntt0601zcoder/open-streamer-console/releases/latest --jq .tag_name
```

  Expected: the `ls-remote` prints nothing; Latest is `v1.1.0`, the v1 console (T15 shown; if it still names `v2.0.0`, read it again after 10 seconds, as Latest lagged a few seconds in the trial). Note the time: the abort rule's 60 minutes start now.

- [ ] **Step 5: The release pull request.** First: `gh api repos/ntt0601zcoder/open-streamer-console/git/ref/heads/main --jq .object.sha` equals the sha written down in Step 3. If `main` moved, repeat Step 3's last two lines on the new head first. Then `gh pr create -R ntt0601zcoder/open-streamer-console --base release --head main --title "Release v2.0.0" --body "The first release cut by the release branch."` Wait for `release-gate`. Merge it with "Create a merge commit": the controller runs `gh pr merge --merge` under S3's yes, unless the user chose to click (Step 1).

- [ ] **Step 6: Watch the run.** `gh run watch` on the `Release` run of `release`.
  Expected: four jobs green, `rehearse` skipped. A failed attempt counts towards the abort rule; `GitHub refused the release` is R-RL11 row 7. Then:

```bash
gh release view v2.0.0 -R ntt0601zcoder/open-streamer-console --json isPrerelease,isDraft,assets \
  --jq '"\(.isPrerelease) \(.isDraft) \(.assets | length)"'
git ls-remote --tags https://github.com/ntt0601zcoder/open-streamer-console.git v2.0.0
git -C /home/ntt/Desktop/workplace/open-streamer-console fetch --tags --force origin
git -C /home/ntt/Desktop/workplace/open-streamer-console rev-parse 'v2.0.0^{commit}'
```

  Expected: `true false 6`; the tag names the head of `release`; after the fetch the local tag names the same commit, so no local clone holds the old `v2.0.0` any more. Latest is as Step 4 left it until Task 15.

- [ ] **Step 7: Re-pin the server,** on a branch off `rebuild`. The sha256 comes from the run's own `SHA256SUMS` (the artifact `release`), never from the release's URL, which may serve the deleted release's bytes for about a minute (T11). The public tarball is then downloaded until it matches, 30 s apart, for up to 5 minutes:

```bash
run=$(gh run list -R ntt0601zcoder/open-streamer-console --workflow release.yml --branch release --event push \
  --limit 1 --json databaseId --jq '.[0].databaseId')
gh run download "$run" -R ntt0601zcoder/open-streamer-console -n release -D <scratch>/rel
sum=$(awk '$2 == "open-streamer-console-v2.0.0-site.tar.gz" { print $1 }' <scratch>/rel/dist/SHA256SUMS)
[ -n "$sum" ]                                                                     # the artifact names the tarball
[ "$sum" != a73e220409e0f464a87c2e7e857c089d1fd2bc5d2d982ae9a0f4631fd8a0c2db ]   # not the old tarball
url=https://github.com/ntt0601zcoder/open-streamer-console/releases/download/v2.0.0
ok=no
for i in 1 2 3 4 5 6 7 8 9 10; do
  got=$(curl -fsSL "$url/open-streamer-console-v2.0.0-site.tar.gz" | sha256sum | cut -d' ' -f1)
  pub=$(curl -fsSL "$url/SHA256SUMS" | awk '$2 == "open-streamer-console-v2.0.0-site.tar.gz" { print $1 }')
  if [ "$got" = "$sum" ] && [ "$pub" = "$sum" ]; then ok=yes; break; fi
  sleep 30
done
[ "$ok" = yes ]
make console-sync VERSION=v2.0.0 SHA256="$sum"
make console-check && go test ./internal/console/
```

  Expected: the loop ends with `ok=yes` (a stale answer only delays it; after 5 minutes stop and report, as the URL then serves something other than what the run built); `console-sync`, which downloads the tarball again and checks it against `$sum`, passes; `console.lock`'s `sha256` and `tree` changed, its `version` and `url` did not; both commands pass. Commit `internal/console/`, open the PR into `rebuild`, wait for every check (`console-embed` and `console-smoke` prove the pin), merge. A `console-embed` sha256 mismatch in the first minutes may be another download-cache edge still serving the old bytes (T11): re-run that job once before treating it as a defect. The red window closes here.

- [ ] **Step 8: The tag ruleset, `publish`'s check mode, and the ledger.**
  - **The tag ruleset, variant A** (T4 shown; T17 refuted, so no variant restricts creation), now that the re-pin is merged and no step of this task deletes a tag any more. From `release-tags.json`, then read it back:

```json
{
  "name": "release tags",
  "target": "tag",
  "enforcement": "active",
  "conditions": { "ref_name": { "include": ["refs/tags/v*"], "exclude": [] } },
  "bypass_actors": [],
  "rules": [ { "type": "deletion" }, { "type": "update" } ]
}
```

```bash
gh api -X POST repos/ntt0601zcoder/open-streamer-console/rulesets --input release-tags.json
gh api repos/ntt0601zcoder/open-streamer-console/rulesets --jq '.[] | "\(.name) \(.target) \(.enforcement)"'
```

  Expected: `release tags tag active` beside `release branch branch active`; the ruleset's `current_user_can_bypass` is `never`. From now on no `v*` tag of the console can be deleted or moved, by the owner either, without disabling this ruleset for that call. The release run still creates its tags (T4).
  - "Re-run all jobs" of Step 6's run: `gh run rerun <run>` with the id of Step 7, **without** `--failed` (`gh run rerun` alone is "Re-run all jobs"; `--failed` would re-run nothing, as no job failed): `plan` answers `v2.0.0 is already tagged at this commit: nothing to do`, `ci` and `build` are skipped, `publish` runs and logs `release: v2.0.0 is already public: nothing to do`, and the run is green. `gh release view v2.0.0` and `git ls-remote --tags` are unchanged. This is the first run on GitHub of the `publish` job's `if` with `!cancelled()` (R-RL4); if `publish` was skipped instead, the rule of R-RL4 does not hold on GitHub: stop and report before Task 15.
  - Tell the ledger that every open server branch (`m6c/impl`, the fix branches; PR #53's head is `rebuild` itself) needs `rebuild` merged in before its `console-embed` is green again. `<keep>` stays until Task 15 is done, then it is removed.

---

### Task 15: [console rollout] Promotion and immutable releases

**Files:** none.

**Interfaces:**
- Consumes: Task 14 (the pre-release; the server's re-pin green on `rebuild`, which is the pair tested: `console-embed`, `console-smoke` and the whole suite).
- Produces: the console's `v2.0.0` as Latest; immutable releases on; M6r's exit criterion (R-RL1).

- [ ] **Step 1 (stop point S5): the user promotes.** The question says: Releases → `v2.0.0` → Edit → clear "Set as a pre-release" → tick "Set as the latest release" → Update. See open question Q1 for when.

- [ ] **Step 2: Verify.**

  Run: `gh api repos/ntt0601zcoder/open-streamer-console/releases/latest --jq .tag_name` and download the tarball again, `sha256sum` it.
  Expected: `v2.0.0` (read again after a few seconds if not yet: Latest lagged after the trial's promotion, facts §T9; if it still does not, the tick was missed: R-RL11 row 14); the sha256 equals `console.lock`'s on `rebuild`.

- [ ] **Step 3 (stop point S6): immutable releases.** The question says, from T10 (shown in the trial, by API):
  - what the switch does not do: `v2.0.0` was published before it and stays mutable (its files can still be replaced, and `console.lock`'s sha256 is what notices);
  - what it does from then on: every release the flow publishes, **pre-releases included**, is immutable at once. Its files cannot be added, replaced or deleted; its tag cannot be deleted while the release exists; and once the release is deleted its number can never be used again, by the release API or by `git push`. **A failed or withdrawn pre-release can therefore never be re-cut under the same number**: the fix is the next PATCH (D2), which the flow already assumes.

```bash
gh api -X PUT repos/ntt0601zcoder/open-streamer-console/immutable-releases
gh api repos/ntt0601zcoder/open-streamer-console/immutable-releases --jq .enabled
gh release view v2.0.0 -R ntt0601zcoder/open-streamer-console --json isImmutable --jq .isImmutable
```

  Expected: `true`, then `false` (the older release stays mutable, as in the trial).

- [ ] **Step 4: Close M6r.** On a branch off `rebuild`, mark the M6r row of `docs/REBUILD_PLAN.md` done (the server's own first release stays in the M7 row), open the PR into `rebuild`, merge when green (routine). Write the report for the user in Vietnamese: what was released, the stop points passed, and that wave 9 waits for PR #53.

---

### Task 16: [server rollout] After PR #53: the `release` branch, the rulesets, a rehearsal

**Files:**
- Console (a PR into `main`): `.github/workflows/ci.yml` (the `e2e` job's `ref: ${{ vars.OSV2_SERVER_REF || 'rebuild' }}` becomes `|| 'main'`), `README.md` ("CI": the branch name)

**Interfaces:**
- Consumes: PR open-streamer#53 merged into `main` (not this plan's act: the user merges it after M6r and M6c, before M7; Q2); Task 15.
- Produces: the server's branch `release` at `3543c62be657cd0ca75b3fba6b324e8619936a7c` (the commit `v1.1.0` names, on `main`; at that commit `ci.yml` runs on pull requests only, `release.yml` on tags and by hand, and `builder-image.yml` on pushes to `main` and `native-transcoder`, so creating the branch starts no run); the two rulesets.

- [ ] **Step 1: Precondition.** `gh pr view 53 -R ntt0601zcoder/open-streamer --json state --jq .state` prints `MERGED`; after `git fetch origin`, `git cat-file -e origin/main:VERSION` succeeds, `git cat-file -e origin/main:docs/releases/v2.0.0.md` succeeds and `! git show origin/main:.github/workflows/release.yml | grep -q 'tags:'` succeeds (the file is this plan's, not v1's; written with `!` and `-q` so that the good case exits 0 under `set -e`). Otherwise stop: this wave waits.

- [ ] **Step 2 (stop point S7):** ask the user. The question names the console's pull request of Step 3 (a push, a pull request and a merge on the console's `main`), the server's branch and the two rulesets with their JSON, and the rehearsal, and shows the commands. Nothing of Steps 3 to 5 runs before the yes.

- [ ] **Step 3: The console's `e2e` branch.** The one-line PR above, merged when `verify`, `go` and `e2e` are green. Without it the console's CI and releases break when `rebuild` is deleted.

- [ ] **Step 4: The branch and the rulesets.** With `repos/ntt0601zcoder/open-streamer` and the sha `3543c62be657cd0ca75b3fba6b324e8619936a7c`:
  - the branch and the ruleset "release branch" as Task 13 Steps 2 to 4;
  - the ruleset "release tags", variant A, with the JSON of Task 14 Step 8 (T4 shown; T17 refuted). It is created now, before the first v2 tag: the server has no tag to delete first, and from now on `v1.0.0` and `v1.1.0` cannot be deleted or moved either. It does not stop a `v*` tag pushed by hand onto a v1 commit: only the READMEs' rule does (R-RL13).
  - Read both back the same way; confirm `main`'s twelve required checks are unchanged, and that `v1.0.0` and `v1.1.0` still exist.

- [ ] **Step 5: One rehearsal.** `gh workflow run release.yml -R ntt0601zcoder/open-streamer --ref main`.
  Expected (about 45 to 70 minutes): `plan` green; `ci` green with `coverage` skipped; `build` green with the artifact `release` holding 37 archives and `SHA256SUMS`; `publish` skipped; `rehearse` green, its log holding `dry run: a real run would stop: release has moved on from this commit: nothing is published` and ending with `dry run: would publish v2.0.0 at <sha> with 38 assets`. No release, no tag. Note the times of `ci` and `build` in the ledger; if `build` came near its 45 minutes, raise the limit in a pull request before Task 17.

---

### Task 17: [server rollout] The first pre-release, `v2.0.0`

**Files:** none.

**Interfaces:**
- Consumes: Task 16; `main` holds `VERSION` `v2.0.0` and a `console.lock` pinning the console's `v2.0.0` of Task 14, and `docs/releases/v2.0.0.md`.
- Produces: the server's pre-release `v2.0.0`.

- [ ] **Step 1 (stop point S8):** ask the user. The question names the pull request and its Merge, and says that the run takes about 45 to 70 minutes and that merges into the server's `main` meanwhile do not affect it (T1b, T1c).

- [ ] **Step 2: The release pull request.** First check that the last pull request merged into `main` passed its required checks: `n=$(gh pr list -R ntt0601zcoder/open-streamer --base main --state merged --limit 1 --json number --jq '.[0].number')`, then `gh pr checks "$n" -R ntt0601zcoder/open-streamer --required` shows every check `pass`. (Nothing runs CI on `main`'s head itself: the server's CI runs on pull requests only, and a pull request into `release` runs `release-gate` alone; the release run's `ci` then tests the merge commit.) Then `gh pr create -R ntt0601zcoder/open-streamer --base release --head main --title "Release v2.0.0" --body "The first v2 release."` Its diff is the whole of v2 against v1.1.0. Wait for `release-gate`. **The user merges it** with "Create a merge commit".

- [ ] **Step 3: Watch the run** (about 45 to 70 minutes). A flake in `ci` is re-run with "Re-run failed jobs". If `publish` ends with `GitHub refused the release`, nothing is public: follow R-RL11 row 7 (not expected, T1c), and report to the user before anything more.
  Expected afterwards: `gh release view v2.0.0 -R ntt0601zcoder/open-streamer --json isPrerelease,isDraft,assets --jq '"\(.isPrerelease) \(.isDraft) \(.assets | length)"'` prints `true false 38`; Latest is still `v1.1.0`; v1's old workflows started no run.

- [ ] **Step 4: Try one archive.** Download `open-streamer-v2.0.0-linux-amd64.tar.gz` and `SHA256SUMS` into the scratch folder, `sha256sum -c --ignore-missing SHA256SUMS`, unpack, run `./openstreamer -version` (expected: `v2.0.0`) and `./ostranscoder -version`.

---

### Task 18: [server rollout] Promotion and immutable releases

**Files:** none.

**Interfaces:**
- Consumes: Task 17; the console's `v2.0.0` promoted (Task 15).
- Produces: the server's `v2.0.0` as Latest; immutable releases on; the part of M7's exit criterion that R-RL1 carried over.

- [ ] **Step 1 (stop point S9): the user promotes** the server's `v2.0.0`, as in Task 15 Step 1.

- [ ] **Step 2: `Promoted`.** `gh run list -R ntt0601zcoder/open-streamer --workflow promoted.yml --limit 1`.
  Expected: one green run with `tag=v2.0.0`. If no run started (the trial saw it start every time, T8; the dispatch stays the fallback), start it: `gh workflow run promoted.yml -R ntt0601zcoder/open-streamer --ref main -f tag=v2.0.0`, and note in the ledger that the event did not fire.

- [ ] **Step 3 (stop point S10):** ask the user for both acts of Steps 4 and 5. The question says that `v2.0.0`, published before the switch, stays mutable, and names the pull request into the server's `main`.

- [ ] **Step 4: Immutable releases,** as Task 15 Step 3 for `repos/ntt0601zcoder/open-streamer`, with the same question text (S10): from now on a failed server pre-release can never be re-cut under its number.

- [ ] **Step 5: Close.** In a pull request into the server's `main`, mark the release done in the M7 row of `docs/REBUILD_PLAN.md`; merge it when its checks are green. Write the report for the user in Vietnamese.

---

## Hand-over: M6c, M6t, M7

- **M6c (docs).** Its plan is `/home/ntt/Desktop/workplace/osv2-m6c-plan/docs/superpowers/plans/2026-12-07-m6c-docs.md` (branch `m6c/plan`). It says "release CI stays as it is: on `main`, `release.yml` runs on `v*` tags" (lines 449, 1445 and 1533) and gives `docs.yml` a `v*` tag trigger (R-DC7; lines 338 and 1177). Both are now wrong:
  - **No job may create, edit or delete a release with `GITHUB_TOKEN`,** in `docs.yml`, in `promoted.yml` or anywhere else. This is a policy (R-RL9), not a GitHub limit: the token could promote (facts §T1c), but promotion is the user's act, and a promotion by the token starts no `released` event (facts §Item 3), so the docs would not follow. A docs job reads releases and writes Pages, nothing more.
  - `docs.yml` must have no `push: tags` trigger: a tag made by the release run starts no workflow, a candidate must not be published as docs, and `TestNoTagTrigger` (Task 10) fails on one.
  - The per-release publish attaches to `promoted.yml`: a job `docs` with `needs: check` that calls `docs.yml` through `workflow_call` with `needs.check.outputs.tag`. Its push trigger for the development docs stays.
  - **Its permissions are already allowed.** `docs.yml` declares `pages: write` and `id-token: write` (M6c plan, R-DC7), so the calling job needs a job-level `permissions`. `TestReleasePermissions` (Task 10) allows exactly that to one job, the job named `docs` in `promoted.yml`, with exactly `{contents: read, pages: write, id-token: write}`; any other job holding `pages` or `id-token`, or `docs` holding `contents: write`, fails the test. M6c does not change the test; it names its job `docs`.
  - **Controller action before M6c's Tasks 10 and 21 run:** revise the M6c plan (R-DC7, Task 10 Step 5, Task 21) to this hand-over. As written, its Task 10 Step 5 adds `push: tags: ['v*']` to `docs.yml`, which `TestNoTagTrigger` refuses, and it says `release.yml` runs on `v*` tags.
  - **Merge order into `rebuild`.** `m6c/impl` is under way and merges first; `m6r/impl` then merges `rebuild` in and resolves `ci.yml` and `README.md` (M6r's edits there are small: Tasks 9 to 11). If `m6r/impl` is ready first, it merges first and `m6c/impl` takes it the same way; either way the second branch's CI runs both sets of tests, so a conflict between `docs.yml` and `TestNoTagTrigger` or `TestReleasePermissions` shows there.
  - `scripts/docs-pages.sh` must build only **promoted** releases, not every tag of the final form: the list is `gh api "repos/$GH_REPO/releases?per_page=100" --paginate --jq '.[] | select(.draft or .prerelease | not) | .tag_name'`, and `latest/` is `gh api "repos/$GH_REPO/releases/latest" --jq .tag_name`. Tags are on `release`, so its worktrees check out tags, not `main`.
  - **The `github-pages` environment needs a deployment policy for tags `v*`** (already in R-DC7's stop point; now shown, facts §Item 12). A `released` run has `GITHUB_REF=refs/tags/vX.Y.Z` (T8), and by default `github-pages` allows only the branch `main`: the trial's first deploy from a promotion failed with `Tag "v0.1.7" is not allowed to deploy to github-pages due to environment protection rules.` After `gh api -X POST repos/{owner}/{repo}/environments/github-pages/deployment-branch-policies -f name='v*' -f type=tag` it deployed, from `released` and from a dispatch with `--ref vX.Y.Z` alike. M6c's stop point adds this policy, read back, before the first promotion that should publish docs.
  - **A failed Pages deploy is re-run with the dispatch, never with "Re-run failed jobs".** In the trial a deploy failed (`No artifacts named "github-pages" were found`), and its "Re-run failed jobs" failed again with `Multiple artifacts named "github-pages" were unexpectedly found`, the first attempt's artifact (that is `actions/deploy-pages@v5`'s behaviour, facts §Item 12). M6c's procedure says: Actions → Promoted → Run workflow with the tag (`gh workflow run promoted.yml -f tag=vX.Y.Z`), which starts a new run with fresh artifacts.
  - `docs/contribute/release.md` (M6c Task 21) takes over README "Releasing" (R-RL15), and `releases/unreleased.md` is renamed in the bump PR. M6c may add `docs/releases/<tag>.md` as a refusal to the server's `repo.sh` (`release_checks`).
- **M6t (the e2e refactor).** Nothing: `internal/release` is not under `internal/e2e`. `ci.yml` gains four small edits (the `vet` step of Task 9; `workflow_call`, `coverage`'s `if` and the pins of the two transcoder jobs in Task 10) that M6t's renames do not touch.
- **M7 (the cut-over).** Merging PR #53 (after M6r and M6c, before M7; Q2) opens Tasks 16 to 18; Task 18 follows M7's soak. After it, `rebuild` can be deleted only once Task 16 Step 3's pull request is merged in the console.

---

## Open questions for the controller

Each has the default the plan is written on, and what the default costs if it is wrong. Q0 (the trial had not run), Q7 (no merge into `main` while a release runs) and Q8 (a tag ruleset that also refuses creation) were settled by the trial and are gone: see "G1 resolutions". The others keep their numbers.

- **Q1. When is the console's `v2.0.0` promoted?** *Default:* as soon as the server's re-pin is green on `rebuild` (Task 15), without waiting for the server's own release. Until then the console's Latest is `v1.1.0`, the v1 console. *Cost if wrong:* if a defect of the pair is found later, the console needs `v2.0.1` and the server re-pins, which is the normal path anyway. Waiting instead leaves `/releases/latest` on v1 for as long as M7 takes.
- **Q2. Does the server's `v2.0.0` wait for M7?** *Default:* yes: it needs PR #53 merged, and `REBUILD_PLAN.md` merges it after the soak. *Cost if wrong:* if the user wants the candidate to be what is soaked, #53 merges first and Tasks 16 and 17 run before the soak; the plan's tasks do not change, only their date. **Decided by the user on 2026-12-13 (option B):** PR #53 merges into `main` after M6r and M6c are merged into `rebuild`, before M7; Tasks 16 and 17 cut `v2.0.0` then, M7 soaks that pre-release, and Task 18 promotes it after the soak. The merge and S7 to S10 still need the user's yes at the time. `docs/REBUILD_PLAN.md` (the M6r and M7 rows, the section "M6r, the release flow") and README "Releasing" say so (Task 11, fix round 1).
- **Q3. The platform list.** *Default:* everything that compiles (R-RL7's table), including targets nobody is known to run. *Cost if wrong:* each unwanted platform is one line of `platforms.txt` and about 7 MB per release; the 37 archives are about 260 MB plus the two transcoder bundles. The list also costs time: every server pull request compiles all 37 in `vet` (15 to 20 minutes, cold each time), and a release run takes about 45 to 70 minutes.
- **Q4. The tag is on `release`'s merge commit, not on `main`** (R-RL2). *Default:* accepted, as D1 accepts the merge commit. *Cost if wrong:* see R-RL2.
- **Q5. Who clicks Merge on a release pull request?** *Default:* the user (D1 names the Merge button); the controller opens the pull request and may run `gh pr merge --merge` only on the user's word each time. **One exception:** in Task 14 the controller merges under S3's yes by default, because the abort clock already runs; S3 asks, and if the user wants to click, the controller confirms the user is present before the deletion. *Cost if wrong:* one more message per release; in Task 14, a needless restore if the user is away.
- **Q6. The scratch repository afterwards.** *Default:* it is left as it is for the user to delete; the trial did not delete it (that needs a token scope the plan does not ask for). Its state is listed at the end of the facts file (immutable releases on, Pages on, rulesets active). *Cost if wrong:* one stray public repository.
- **Q9. The abort rule of the console's re-release (Task 14).** *Default:* after two failed runs or 60 minutes without a published `v2.0.0`, the old release is restored from the saved files at `18a73ec`, so the server's CI is green again, and the step stops. *Cost if wrong:* a restore that was not needed costs a second deletion later (a new S3). Not restoring leaves every server pull request red for as long as the fix takes.

---

## Resolutions

One line per finding. No finding of either round contradicts a decision of the user (D1 to D10), so every one is adopted.

**Round 1.**

- **C1 (the plan file does not exist):** adopted. This file is the plan, committed on `m6r/plan`.
- **C2 (the trial facts do not exist; run the trial, then write the plan):** adopted in the order of the work, not in the order of the writing. The trial is Task 1, it runs before any other task and before anything touches the real repositories, and every choice that rests on a GitHub behaviour names its trial item and carries its fallback ("The trial"). The plan itself could not wait for the facts: writing it was this step, and running the trial was not. **Still open after round 2:** the facts file does not exist, because Task 1 needs the user's yes at S0. No plan edit closes this; gate G1 is where it closes. **Closed at G1:** the trial ran and the facts file exists; see "G1 resolutions".

**Round 2.**

- **I1 (no review gate after the trial):** adopted. Gate G1 ("Trial status", "Execution waves"): the plan is revised with the verdicts and reviewed against the facts file before wave 1, always; `not settled` counts as `refuted` unless the user rules; T1 is split into T1a, T1b and T1c, and T1a refuted stops and returns to the user. T9 is the one stated exception (see I2 g).
- **I2 (the trial does not exercise what the plan relies on):** adopted, all eight. (a) T6 (iv) and Task 1 Step 4; (b) T13 and the prints in the miniature jobs; (c) T7 (ii) and the lists inside `publish` and `rehearse`; (d) T1a, recorded in Step 3; (e) T14 and Step 6; (f) T15 and Step 8; (g) T9's verdict is fixed as `not settled` and "tick it" stays; (h) T16 and Step 7.
- **I3 (T1 contradicts GitHub's documentation):** adopted; superseded at G1 (T1c refuted: the freeze and the READMEs' warning are gone). T1c's assumed behaviour is "refused"; R-RL2 quotes the rule; R-RL11 row 7 is an expected path; both READMEs say not to merge a workflow change into `main` during a run and what `GitHub refused the release` means (Tasks 6 and 11); Tasks 14 and 17 freeze merges into `main`; the M6c hand-over forbids any job that edits a release; R-RL9 says the same of promotion.
- **I4 (a hand-pushed tag publishes the wrong commit):** adopted; its tag ruleset part superseded at G1 (T17 refuted: variant A only). Stated in R-RL13, R-RL11 row 10, R-RL4 and both READMEs; Task 14 deletes the local tags before the remote one and refreshes them afterwards; T17 tries a tag ruleset that refuses creation, adopted when shown (Task 14 Step 5, Task 16 Step 4, Q8).
- **I5 (Task 14 has no way back; S4 sits in the red window):** adopted (the freeze it names superseded at G1). Task 14 has a pre-flight (the old files saved and checked against `console.lock`, `plan.sh` on a simulated merge, `main` green, the freeze) and an abort rule with the restore command. S4 is folded into S3.
- **I6 (`publish.sh` publishes a withdrawn candidate again):** adopted. P6 refuses "tagged at this commit, no public release"; the rows `tag-here-no-release`, `tag-here-draft-only` and `dry-run-withdrawn` assert exit 1 (0 in the dry run) and no write call. T7 (ii) carries the fallback.
- **I7 (changes to the real repositories without a stop point):** adopted. Task 16's console pull request is named in S7 and comes after the question; Task 18's pull request into the server's `main` is named in S10. Global Constraints now names the one standing exception (work branches and pull requests into `rebuild`).
- **M1:** adopted (Task 13 Step 5's expectation; the row `dry-run-tag-elsewhere` pins it).
- **M2:** adopted (`build` 45 minutes, "about 45 minutes" throughout, `vet`'s compile in its own `GOCACHE`, Task 9 Step 7).
- **M3:** adopted as the first of the reviewer's two options: the two transcoder jobs are pinned (Global Constraints, Task 10 Step 4, `TestTranscoderJobsPinned`).
- **M4:** adopted as the second option, and one step further: the group names `github.workflow` and also `github.event_name`, so that a rehearsal started on `release` cannot cancel a release's CI either (Task 5 Step 5; T6 (iii)). The header comment is corrected.
- **M5:** adopted (R-RL11 row 17; T14).
- **M6:** adopted (`shared.sha256` and `shared.test.sh` in both repos, Tasks 4, 8 and 12).
- **M7:** adopted (`npx vitest run` in Task 5; Task 4 Step 4 runs only its own wave's tests).
- **M8:** adopted (R-RL1: M6r ends with Task 15; Tasks 16 to 18 are carried into M7).
- **M9:** adopted (the path is in "Hand-over").
- **M10:** adopted (R-RL11 row 9).
- **M11:** adopted (R-RL5, R-RL11 row 10 b).
- **M12:** adopted (S6 and S10, Task 15 Step 3, Task 18 Step 3).
- **M13:** adopted (Task 10 Step 5 holds the server's `release.yml` and `release-gate.yml` whole).
- **M14:** adopted (Task 7 Step 4: the stamp is computed in the recipe).

## G1 resolutions

One line per trial item that changed something in this plan. Every other verdict (T1a, T1b, T2, T3, T5, T6 (i) to (iii), T8, T12, T13, T14, T15, T16, items 1 to 5 and 7 to 9) confirmed the step that relied on it, and the step now cites it. No change contradicts a decision of the user (D1 to D10).

- **T1c (refuted):** GitHub refused `GITHUB_TOKEN` only for a target no branch reaches that differs from `main` in `.github/workflows/`. R-RL2 rewritten; R-RL11 row 7 is "not expected" and offers no personal access token; R-RL11 row 6 needs no freeze; the freeze of `main` is gone from Tasks 14 and 17, S3, S8 and both READMEs (Tasks 6 and 11); Q7 dropped. `publish.sh`'s `GitHub refused the release` message stays.
- **T1c probe (the bot promoted a release):** R-RL9's "`GITHUB_TOKEN` can never promote" is replaced by a stated policy (no workflow edits, promotes or deletes a release); Global Constraints, "Out of M6r", `promoted.yml`'s header, the server's `CLAUDE.md` paragraph and the M6c hand-over say the same.
- **T17 (refuted):** variant A only (update and deletion, no bypass). Task 14's old Step 5 (variant B) is gone; Task 14 Step 8 creates A after the re-pin is merged, so the deletion of Step 4, the restore and the go-back all happen before A exists and touch no ruleset. Task 16 Step 4, R-RL13, R-RL11 rows 10 and 12, S3, S7; Q8 dropped.
- **T4 (shown, with a side effect):** with A active, `gh release delete --cleanup-tag` deletes the release and fails on the tag: R-RL11 row 12 and the server README withdraw without `--cleanup-tag`; Task 14 Step 3 checks that no tag ruleset exists before the deletion.
- **T6 (iv) with item 6 (a tag without a release makes "Re-run all jobs" green and silent):** `publish` now also runs when `todo` is not `true`: in check mode for `todo=false` (green only when the tag at this commit has a public release, otherwise red with P6's message), and any other value except `true` is refused (`the plan job gave no todo`); it never finishes a release on an existing tag (R-RL4, R-RL5). The job's `if` ends in `(needs.plan.outputs.todo != 'true' || needs.build.result == 'success')`. Tests: `publish.test.sh` rows `check-public`, `check-no-release`, `check-draft-only`, `check-tag-elsewhere`, `check-tag-gone`, `check-read-fails`, `check-tip-moved`, `todo-empty`, `todo-garbled` (Task 4); the `publish` `if` and `RELEASE_TODO` in both shape tests (Tasks 5 and 10); optionally on the scratch repository (Task 13 Step 6, S2a); one "Re-run all jobs" on the console (Task 14 Step 8).
- **Item 6 (`--target` ignored when the tag exists):** `publish.sh` reads the tag's commit through `git/ref/tags` before and after the create and never reads `targetCommitish` (R-RL4, P10); the fake gains `create-tag`, and the row `create-target-ignored` proves it.
- **T7 information (a read-only token sees no drafts):** the dry run no longer prints `would delete draft` (P8 skipped in a dry run; row `dry-run` changed; Task 13 Step 5's expectation).
- **T9 (not settled, as fixed):** the fallback stays ("tick Set as the latest release"; `promoted.sh` checks Latest). Because Latest lagged a few seconds after the trial's promotion, `promoted.sh` reads it up to 6 times, 5 s apart (Task 10; the fake's `latest` takes one line per read; rows `latest-lags`, `latest-not-moved`); Tasks 14 Step 4 and 15 Step 2 read Latest again after a few seconds.
- **T10 (shown):** pre-releases are immutable too, uploads after publication are refused, promotion works, and a deleted release's number is burned for ever, by the API and `git push`. R-RL14 rewritten; Global Constraints; Task 14 checks immutable releases are off before the deletion, the restore and the go-back; S6, S10, Task 15 Step 3 and Task 18 Step 4 state that once it is on a failed pre-release can never be re-cut under its number; R-RL11 rows 11 and 12; Task 15 Step 3's "if T10 was refuted" is gone.
- **T11 (shown, with the cache caveat):** the re-pin (Task 14 Step 7) takes the sha256 from the run's own artifact `SHA256SUMS`, refuses the old tarball's sum, downloads the tarball and `SHA256SUMS` until both match it (30 s apart, up to 5 minutes), and only then runs `console-sync`, which checks the bytes again; the restore's check retries the same way; R-RL9's table notes the minute of old bytes.
- **T15 (shown):** Task 14 Step 4 asserts Latest = `v1.1.0` after the deletion instead of only recording it.
- **T2, T3, item 8 (shown; no native source-branch rule):** R-RL3 says the ruleset's required `release-gate` is the source rule, why a ruleset and not classic protection, and what the owner sees (the refusal texts); Task 13 Step 4 reads `current_user_can_bypass: never` back.
- **T12 (b) (shown):** R-RL13: a rehearsal on `rebuild` before #53 is possible; it stays optional and is not a task.
- **Item 12 (Pages from a tag):** the M6c hand-over requires the `v*` tag policy on `github-pages` (the default allows only `main`), and says to re-run a failed Pages deploy with the dispatch, not "Re-run failed jobs" (`Multiple artifacts named "github-pages"`).

### Round 3 resolutions

Round 3 (`.superpowers/sdd/m6r-plan-review-latest.md`) had no Critical and no Important finding; its sixteen minors, one line each.

- **1 (the user's Merge click inside the red window):** adopted. S3 asks who merges; by default the controller runs `gh pr merge --merge` under S3's yes (Task 14 Steps 1 and 5, Q5); if the user clicks, the controller confirms the user is present before Step 4. The pre-flight stays after S3: it saves files and builds on the real repositories' current state, so moving it before the question would make its results stale in the same way.
- **2 (trial gaps):** overtaken by the trial. (a) Promotion with a differing workflow file: the T1c probes show the rule bites only a commit no branch reaches, and every tag of this flow is on `release`. (b) The restore's tag starting the old workflow: not tried; the restore cancels such a run, and S3 now names that cancel. (c) The `upload-artifact` v4.6.2 / `download-artifact` v8.0.2 pair: not tried; R-RL4 says the rehearsal on `rebuild` or Task 16 Step 5 sees it first, before any publication. (d) `queue: max`: see 8.
- **3 (retry after an abort; go-back under A):** adopted. Task 14 says a later attempt is "Re-run all jobs" of the run at the head of `release` after the restored tag is deleted, or a new commit on `main`; the go-back needs no ruleset change because A is created only after the re-pin (G1 review, Minor 1).
- **4 (acts not named at S3 and S9):** adopted. S3 names the `gh run cancel` of the old run and the go-back; S9 names Task 18 Step 2's dispatch fallback, which publishes the docs once M6c's `docs` job exists.
- **5 (the scope check after the changelog merge):** adopted. The scope check is the first line of Task 14 Step 2, before any write.
- **6 (M6c conflicts):** adopted. `TestReleasePermissions` allows exactly `{contents: read, pages: write, id-token: write}` to the job named `docs` in `promoted.yml` and to no other job, tested with a fixture (Task 10); the M6c hand-over says so, adds the controller action to revise M6c's R-DC7, Task 10 Step 5 and Task 21 before they run (the `v*` tag trigger), and sets the merge order (`m6c/impl` first, as it is under way; the second branch merges `rebuild` in).
- **7 (M7 bullet, Task 16 Step 3):** adopted at G1.
- **8 (`queue: max`):** answered in R-RL4: the default (one pending run, replaced) is kept, because `queue: max` would run a full CI for every superseded merge before P4 stops it; R-RL11 row 17 covers the re-run case.
- **9 (Task 8 cannot see the console's test files):** adopted. "File structure", Task 8 and Task 12 name the worktrees `/home/ntt/Desktop/workplace/osv2-m6r-console` (`m6r/release-flow`) and `/home/ntt/Desktop/workplace/osv2-m6r` (`m6r/impl`) and the exact files to read.
- **10 (P8 deletes a hand-made draft):** adopted. Both READMEs say not to draft a release for a version by hand (Tasks 6 and 11).
- **11 (`[skip ci]` in a merge message):** adopted. R-RL11 row 18; both READMEs carry it, and Steps 4 of Tasks 6 and 11 grep for it.
- **12 (timings):** adopted. Server release runs say 45 to 70 minutes (R-RL10, Task 11, Tasks 16 and 17, Q3); Task 14's red window says 50 to 75 minutes with 35 to 60 for the re-pin's CI; Task 14 Step 3 checks `rebuild` is green before the deletion and Task 17 Step 2 checks `main`.
- **13 (the console's `v2.0.0` is annotated):** adopted. Task 13 Step 5's parenthesis names the annotated tag; the row `tag-annotated` says P5's wording is knowingly loose and why that is right.
- **14 (`asset=` twice in `ffmpeg-dev.sh`):** adopted. `notes.sh` prints both, each with its arch, and the row `notes` checks both.
- **15 (plan9's reason):** adopted. R-RL7's table gives `syscall.EPIPE` in `internal/output/rtspplay` for plan9.
- **16 (`grep -c` exits 1 in the good case):** adopted. Task 16 Step 1 uses `! … | grep -q 'tags:'`.

### G1 review resolutions

The review of 880441d (`.superpowers/sdd/m6r-plan-review-g1.md`): 0 Critical, 3 Important, 9 Minor.

- **Important 1 (a missing `todo` gives a green, silent run):** adopted. The `publish` `if` ends in `todo != 'true'` in both `release.yml` files, both shape tests and R-RL4; Task 5 Step 3's note says why; the rows `todo-empty` and `todo-garbled` now test a path the workflow reaches (the download step stays `todo == 'true'`).
- **Important 2 (acts not named at stop points):** adopted. S9 names the `promoted.yml` dispatch and its Pages deploy after M6c; S3 names the restore's `gh run cancel`.
- **Important 3 (round 3's minors):** adopted: "Round 3 resolutions" above, one line per minor.
- **Minor 1 (ruleset A before the re-pin):** adopted. A moves to Task 14 Step 8, after the re-pin is merged; no concrete reason required it earlier ("The order of the two settings" says so), and the go-back now touches no ruleset.
- **Minor 2 (try the new `if` on the scratch repository):** adopted as an optional step, not done now: Task 13 Step 6, after its own question (S2a); if it shows `publish` skipped, the plan goes back to its writer before Task 14.
- **Minor 3 (the v4.6.2 / v8.0.2 artifact pair):** adopted. R-RL4's `build` bullet names it as untried and the rehearsals that see it first.
- **Minor 4 (R-RL12's `publish.sh` row):** adopted. The row names every `check-*` row, `todo-empty`, `todo-garbled` and `create-target-ignored`.
- **Minor 5 (an empty sum; a cached mismatch in `console-embed`):** adopted. Task 14 Step 7 adds `[ -n "$sum" ]` and says to re-run `console-embed` once on an early mismatch (T11).
- **Minor 6 (`gh run rerun` is "Re-run all jobs"):** adopted in Task 14 Step 8.
- **Minor 7 (I5 still names the freeze):** adopted.
- **Minor 8 (`grep -ci 'merge nothing'` can only be 0):** adopted: dropped from Tasks 6 and 11; they grep for `skip ci` instead.
- **Minor 9 (what T14 showed):** adopted. R-RL4 and the T14 row say a newer pending run replaces the waiting one, whether a merge or a re-run, and that merge-replaces-merge was not seen directly.

### Re-review of 83c1e1d resolutions

The re-review (`.superpowers/sdd/m6r-plan-review-g1.md`, "Re-review of 83c1e1d"): Ready, 0 Critical, 0 Important, 6 Minor, all adopted.

- **Minor 1 (check mode said to cover "any value other than `true`"):** adopted. R-RL4 and the T6 (iv) line of "G1 resolutions" say check mode is `todo=false`, and any other value except `true` is refused.
- **Minor 2 ("the restore's checks" would fail under A):** adopted. "The order of the two settings" names only Step 4's deletion and the go-back's tag deletion, and says A blocks nothing the restore does.
- **Minor 3 (no step creates the worktrees):** adopted. "File structure" gives the `git worktree add` commands for `/home/ntt/Desktop/workplace/osv2-m6r-console` (`m6r/release-flow` from the console's `origin/main`) and `/home/ntt/Desktop/workplace/osv2-m6r` (`m6r/impl` from `origin/rebuild`, then `m6r/plan` merged in), and says the console worktree shares the clone's tags.
- **Minor 4 (`--branch rebuild` lists PR #53's runs; the newest may be in progress):** adopted. Task 14 Step 3 requires the `ci.yml` run whose `headSha` is `rebuild`'s head to be `success`, and waits while it is in progress or queued.
- **Minor 5 (nothing runs CI on `main`'s head):** adopted. Task 17 Step 2 checks the required checks of the last pull request merged into `main` with `gh pr checks --required`.
- **Minor 6 (skip markers in the release pull request's head commit):** adopted. R-RL11 row 18 adds that they stop `release-gate`, which then blocks the merge, and that the cure is a new commit on `main`.
