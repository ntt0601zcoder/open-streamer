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
3. The scratch-repository trial: `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/release-flow-trial.md`. **This file did not exist when the plan was written (2026-12-08): the trial has not run.** See "Trial status" below.
4. The two repositories as read on 2026-12-08: the server at `rebuild` 29427bb (`.github/workflows/ci.yml`, `Makefile`, `scripts/`, `cmd/openstreamer`, `cmd/osconsolesync`, `internal/console/console.lock`) and the console at `origin/main` cea3864 (`.github/workflows/{ci,release}.yml`, `scripts/pack.sh`, `package.json`, `README.md`, `CHANGELOG.md`).
5. Shared constraints: `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/scripts/m6-constraints.md`.
6. Review round 1 (C1: no plan existed; C2: no trial facts existed). See "Resolutions" at the end.
7. House style: `2026-12-07-m6b-console.md`.

### Trial status

The plan was asked to cite, for every design choice that rests on a GitHub behaviour, the trial item that showed it. No trial has run, so no behaviour is cited as shown. Instead:

- The twelve behaviours the design rests on are listed as **T1** to **T12** in "The trial", each with what the plan assumes, which GitHub document or local observation supports the assumption, the fallback if the trial refutes it, and the tasks the fallback changes.
- **Task 1 is the trial.** It runs in a scratch repository (D8) before any other task, and writes the facts file of item 3 above.
- After Task 1 the controller reads the facts file against the table. For each item marked *refuted* it replaces the primary with the fallback in the named tasks before dispatching them, and records that in the ledger. An item marked *shown* needs nothing.
- Nothing touches the two real repositories on GitHub before Task 1 is done.

---

## Rulings (R-RL)

Each ruling ends with what it costs if it is wrong.

- **R-RL1 (scope and exit criterion).** M6r is done when all of these hold:
  1. Each repo has `release`, protected as R-RL3 says, and `main` is untouched.
  2. A merge of `main` into `release` publishes a pre-release `vMAJOR.MINOR.PATCH` with the assets of R-RL7 and R-RL8 and `SHA256SUMS`, and publishes nothing when a guard of R-RL5 refuses.
  3. The console's `v2.0.0` is the one cut by the flow, and the server's `console.lock` pins its sha256.
  4. The server's `v2.0.0` pre-release exists, cut by the flow. This waits for PR open-streamer#53 (R-RL13).
  5. Both `v2.0.0` are promoted by the user, and immutable releases are on in both repos (D5).
  6. Every guard has a test that runs without publishing (R-RL12), and each repo's README says how to release in plain steps.
  - *If wrong:* a criterion is added. Nothing built is undone.

- **R-RL2 (what is tagged).** The Merge button creates a merge commit **M** on `release`: its first parent is the old head of `release`, its second parent **R** is the head of `main` at merge time (GitHub documents that no merge method fast-forwards, E§2.2 F1; T5 confirms the parent order).
  - `plan` requires: M has exactly two parents; R is an ancestor of `origin/main`; the tree of M equals the tree of R.
  - CI, the build and the tag all use M (`GITHUB_SHA` of the push). Since the trees are equal, CI on M tests exactly the files of R.
  - The tag `vX.Y.Z` is created on M by the release API (`gh release create --target`). **The tag is on `release`, not on `main`.** `git describe` on `main` therefore never sees a v2 tag, which is why the server stops using it (R-RL6).
  - This differs from E§2.3, which tagged R and ran CI on R through a `ref` input. E§2.7 item 1 found that design's flaw: after 28 minutes R may be no branch head, and a release that targets such a commit is reported to be refused (E§2.2 F3). M stays the head of `release` for the whole run, and `publish` checks that it still is. The standing rule "tag only what is on a protected branch and green" holds: `release` is protected and M is green.
  - *If wrong:* if the user wants tags on `main`'s own commits, `publish` targets R instead (one variable), CI needs a `ref` input, and T1 must show that a non-head target is accepted.

- **R-RL3 (the `release` branch and its source rule).** Three layers, weakest first.
  1. **A ruleset** on `refs/heads/release` (exact JSON in Task 13): pull request required with 0 approvals and merge commits as the only allowed method; the status check `release-gate` required, "up to date" off; force-push and deletion blocked; no bypass actor. "Up to date" must be off because after the first release `main` is always behind `release` by the merge commits (E§2.3). A ruleset is used, not classic protection, because only a ruleset can limit the merge methods of one branch (T3).
  2. **`release-gate`**, a `pull_request` workflow on PRs into `release`. It runs `plan.sh --pr` on the PR's test merge commit: the source must be this repository's `main`, and every refusal of R-RL5 is judged before the merge. So a forgotten bump is caught before anything lands on `release`.
  3. **`plan`** in the release run repeats the checks on the real merge commit. This is the layer that cannot be talked around: a merge that is not of `main` publishes nothing.
  - **The limit, stated plainly (E§2.7 item 4).** A `pull_request` workflow is read from the PR's own merge commit, so a PR from another branch can carry a gate that always passes. Layer 2 stops mistakes, not intent. Layer 3 stops the release in both cases, but the bad merge is then on `release` and the branch must be reset (R-RL11 row 9).
  - **Never click "Update branch" on a release PR.** It merges `release` into `main`, and `main`'s protection does not bind the owner (`enforce_admins` is off). The README says so.
  - *If wrong:* if the ruleset cannot limit merge methods on a personal repository (T3), the rule is dropped and layer 3's "not a merge commit of main" refusal is the only guard against squash or rebase.

- **R-RL4 (the release workflow).** `.github/workflows/release.yml`, the same shape in both repos.
  - **Triggers:** `push` to `release`, and `workflow_dispatch` for a rehearsal. No tag trigger anywhere (a tag made with `GITHUB_TOKEN` starts no workflow, E§2.2 F2, so everything is one run).
  - **Token:** `permissions: contents: read` at the top. Only `publish` has `contents: write`.
  - **Concurrency:** the group is `release` for a push and `rehearsal` for a run started by hand, with `cancel-in-progress: false`. A running release is never cancelled. GitHub keeps one pending run per group, so a third merge replaces a waiting second one; its commit contains the replaced one. Rehearsals have their own group, so one can never replace a waiting release.
  - **`plan`** (about 20 s): full-history checkout, `sh scripts/release/plan.sh`, outputs `tag` and `todo`. `todo=false` (this commit is already tagged with this version) skips every later job and the run is green.
  - **`ci`**: `uses: ./.github/workflows/ci.yml`. The server passes `release: true`, which skips the `coverage` job (D7).
  - **`build`**: read-only; checks out without credentials, downloads the artifacts CI made in this same run (the console's `site`, the server's two `ostranscoder` bundles; nothing is rebuilt that CI tested), runs `scripts/release/build.sh`, uploads one artifact `release` holding `dist/` and `notes/NOTES.md`.
  - **`publish`**: runs only for a push to `release`. It checks out `scripts/release` alone, without credentials, downloads `release`, and runs `scripts/release/publish.sh`. It builds nothing, installs nothing and runs no other repository code (E§2.7 item 9). The script is the workflow's own logic moved into a file so that it can be tested; it is from the same commit as the workflow that calls it.
  - **`rehearse`**: runs only for `workflow_dispatch`, read-only, the same script with `RELEASE_DRY_RUN=1`: it judges the built assets, reads GitHub, says what a real run would do, and writes nothing. It proves the wiring of the jobs on the real repository without publishing.
  - **Idempotent re-runs:** `publish.sh` re-checks everything `plan` checked that can have changed since (E§2.7 item 7), exits 0 without a write when the release is already public, and deletes a leftover draft of the same tag before creating again.
  - **Actions are pinned by commit**, at the pins the console's `ci.yml` already uses.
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

  - F8 compares numbers, not strings (`v2.0.10` is above `v2.0.9`). Tags of any other form (`v3.0.0-rc.1`, `vfoo`) are ignored. A burned number keeps its tag (R-RL11), so it stays counted.
  - F8 also means there is no maintenance line: once `v2.1.0` is tagged, `v2.0.4` cannot be released. This matches E§7 row 15.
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
    | Does not build: the vendored gosrt uses socket options the target lacks (5) | `js/wasm`, `wasip1/wasm`, `plan9/386`, `plan9/amd64`, `plan9/arm` |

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
  - **The asset list is checked before upload** against the list computed from `platforms.txt`, in `build` and again in `publish` (E§7 row 11: once immutable, a missing file cannot be added).
  - *If wrong:* a platform nobody wants is one line of `platforms.txt`; see open question Q3.

- **R-RL8 (the console's assets, notes and changelog).**
  - **Assets, unchanged:** `open-streamer-console-<tag>-site.tar.gz` (packed by `scripts/pack.sh` from the site CI's `verify` built), `osconsole-<tag>-linux-amd64`, `-linux-arm64`, `-darwin-arm64`, `osconsole-<tag>-windows-amd64.exe`, and `SHA256SUMS`: six files.
  - **`CHANGELOG.md`:** changes collect under `## Unreleased`. The bump PR renames that heading to `## vX.Y.Z (YYYY-MM-DD)` and adds a fresh empty `## Unreleased` above it. F11 refuses a release without the section.
  - **Notes:** the release's body is that section's text, then one line with the tarball's sha256 and the pin command.
  - **`v2.0.0` again (D4).** The entries now under `## Unreleased` move into the `## v2.0.0` section, whose date becomes the day of the re-release. The entry "A release tag must name a commit on `main`" is replaced by one that describes this flow.
  - **Server notes** are generated: the version, the embedded console's version and sha256 from `console.lock`, what each archive holds, what was tested, the `SHA256SUMS` check, and the FFmpeg build the Linux archives bundle (its release name is read from `scripts/ffmpeg-dev.sh`; the libraries are FFmpeg-Builds' GPL build and their licence files are in `LICENSE-ffmpeg/`).
  - *If wrong:* notes are text; nothing depends on them.

- **R-RL9 (promotion and "Latest").**
  - **Created as:** `--prerelease --latest=false`. GitHub's Latest, `/releases/latest` and `/releases/latest/download/…` skip a pre-release (E§2.1, documented).
  - **Promotion** is the user's: Releases → Edit → clear "Set as a pre-release", tick "Set as the latest release", Update. Same tag, same files, same sha256. T9 shows whether Latest moves without the tick; until it has, the README says to tick it.
  - **Console: nothing runs.** No workflow listens to release events.
  - **Server: `.github/workflows/promoted.yml`** runs on `release: types: [released]` (T8) and on `workflow_dispatch` with a `tag` input, the fallback if the event does not fire for a release the bot created. Its one job `check` runs `scripts/release/promoted.sh`: the tag is `vMAJOR.MINOR.PATCH`, its release is neither a draft nor a pre-release, and when it is the highest promoted version, Latest names it. It outputs `tag`.
  - **The hook for M6c.** M6c adds a job `docs` to `promoted.yml` with `needs: check`, which publishes the docs of every promoted release. The contract is in "Hand-over".
  - **No promote-order guard (D9).** Nothing goes red when the server is promoted before the console. The README says: console first.

  | Moment | Latest and `/releases/latest` | The tag and the asset URLs of `vX.Y.Z` |
  |---|---|---|
  | Before the merge into `release` | the previous promoted release | absent |
  | A run that fails before `publish` | unchanged | absent; the number can be used again |
  | The pre-release is published | unchanged | **public**, at their final URLs; watchers are notified |
  | Promoted | `vX.Y.Z` | unchanged |
  | A candidate withdrawn (release deleted, tag kept) | unchanged | the tag stays; the asset URLs answer 404 |

  - *If wrong:* if `released` never fires, promotion needs one more click (the dispatch).

- **R-RL10 (the order between the repos).** The repos share `MAJOR.MINOR` only (D3); PATCH numbers are independent.
  - **What the server's CI accepts.** `osconsolesync -check -require-release` judges the lock's version **string** (`finalRE`: `vMAJOR.MINOR.PATCH`, no suffix) and downloads the tarball anonymously; it never asks GitHub whether the release is a pre-release (`cmd/osconsolesync/main.go`). A console pre-release has a final-form tag and a public URL, so it passes `console-embed`, and `console-smoke` checks out its tag. A draft would not: its URL answers 404.
  - **So the server may pin a console pre-release, and must,** to test the pair before either is promoted. `osconsolesync` does not change.
  - **A console change reaches a server release:**
    1. Console: PR with the change and the bump into `main`.
    2. Console: PR `main` → `release`, Merge. About 10 minutes later the pre-release `vA.B.c` is public.
    3. Server: PR into `main` that runs `make console-sync VERSION=vA.B.c SHA256=<its line in SHA256SUMS>` and bumps `VERSION` (to the same `A.B`). `console-embed` and `console-smoke` prove the pin.
    4. Server: PR `main` → `release`, Merge. About 30 minutes later the pre-release is public.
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
  | 4 | The upload fails half way | A draft is left. Re-run `publish`: it deletes the draft and creates again (T7). |
  | 5 | A re-run after the release is public | `publish` sees it, exits 0, writes nothing. |
  | 6 | `main` moves on during the run | Nothing: the target is the head of `release`. |
  | 7 | `publish` is refused by GitHub (403 or 404; T1) | Nothing is public. New PR `main` → `release`, Merge, which makes a new head. A personal access token is the last resort and needs the user's OK. |
  | 8 | Two merges close together | The older run stops at `publish` (`release has moved on`); the newer one publishes. |
  | 9 | A wrong branch, a squash, or a direct commit lands on `release` | `plan` refuses; nothing is tagged. `release` is dirty and every later run fails F6. The owner disables the ruleset, resets `release` to the last tagged merge commit with a force-push, and enables the ruleset. That push starts a run whose `plan` answers `nothing to do`. |
  | 10 | A `v*` tag pushed by hand to the wrong commit | F7 refuses that number for ever. Delete the stray tag (the tag ruleset must be disabled for it) or bump past it. |
  | 11 | An asset is missing after publication | Cannot happen silently: `build` and `publish` compare the list first. If it happens, withdraw and release the next PATCH. |
  | 12 | A candidate is bad | Delete the release, **keep the tag**, fix on `main`, release the next PATCH (D2). Never move or re-create a tag. |
  | 13 | The server is promoted before the console | Not prevented (D9). Promote the console. |
  | 14 | Latest did not move on promotion | Edit the release and tick "Set as the latest release". On the server, `Promoted` fails with that sentence. |
  | 15 | `released` did not start `Promoted` | Actions → Promoted → Run workflow, with the tag. |
  | 16 | A hotfix | Fix on `main`, bump PATCH, release. What is half done on `main` ships or is reverted first. |

- **R-RL12 (how each guard is proven without publishing).**

  | Guard | Proof |
  |---|---|
  | F0 to F11 of `plan.sh`, the `nothing to do` exit, `--pr`, `--rehearse` | `scripts/release/plan.test.sh`: each row builds a throw-away git repository and asserts the exit code, stdout and stderr exactly (Tasks 2 and 8). |
  | The same checks before the merge | `release-gate` runs `plan.sh --pr` on every PR into `release`. |
  | The asset list, `SHA256SUMS`, the notes | `scripts/release/build.test.sh` on fixture files (Tasks 3 and 9). |
  | The real build | Console: the `go` job runs `build.sh` on every PR and push (Task 3). Server: `vet` compiles every line of `platforms.txt` on every PR (Task 9). |
  | Every `publish.sh` refusal, the `already public` exit, the draft clean-up, the dry run | `scripts/release/publish.test.sh` against `fake-gh.sh`, which records every call: the tests assert that no write call was made (Tasks 4 and 8). |
  | `promoted.sh` | `scripts/release/promoted.test.sh` against the fake (Task 10). |
  | The workflows' shape: triggers, permissions, which job may write, the `publish` condition, pinned actions, no tag trigger, the `coverage` skip | Server: `internal/release/workflow_test.go` parses the YAML (Task 10). Console: `scripts/release-workflow.test.mjs` (Task 5). |
  | The wiring of the four jobs on GitHub | The rehearsal: `workflow_dispatch` runs `plan`, `ci`, `build` and `rehearse` (the dry run, which reads GitHub for real and writes nothing). It can publish nothing: `publish` is skipped and `rehearse` holds a read-only token (Tasks 13 and 16). |
  | The settings | The trial tries every forbidden action in the scratch repository (T3, T4). On the real repositories Tasks 13, 14 and 16 read each setting back with `gh api`, and try nothing that could move a branch or a tag. |

  - The server's shell tests run inside `go test` (`internal/release`), so `make test` and the required `test` check cover them with no new required check. The console's run in `npm run ci` and the `verify` job.
  - *If wrong:* a guard without a row here is a defect.

- **R-RL13 (v1's `release.yml`, and what waits for PR #53).**
  - `main` holds v1's `release.yml` (triggers: `v*` tag pushes and `workflow_dispatch`) and `builder-image.yml`. `rebuild` descends from `main` and has neither, so PR #53 deletes both.
  - M6r adds a **new** `.github/workflows/release.yml` on `rebuild`. When #53 merges, `main`'s file becomes this one. It has no tag trigger, so it cannot fire on a v2 tag. Before #53, v1's file cannot fire on one either: no v2 tag is made on the server before #53, and a tag made by `GITHUB_TOKEN` starts no workflow.
  - **Before #53 merges,** on `rebuild`: every script and its tests, the workflow shape tests, `vet`'s compile of every platform, the PR into `rebuild` with green CI, and the console's whole rollout (Tasks 13 to 15), including the server's re-pin.
  - **Only after #53 merges:** the server's `release` branch and rulesets, its rehearsal, its first pre-release and promotion, immutable releases, and the console's switch of its `e2e` server branch from `rebuild` to `main`. The flow releases what `main` holds, and `main` is v1 until #53.
  - `docs/REBUILD_PLAN.md` puts that merge in M7, after the 7-day soak. **So the server's `v2.0.0` pre-release waits for M7**, unless the user merges #53 earlier (open question Q2).
  - A rehearsal on `rebuild` before #53 is possible only if T12 shows that `gh workflow run release.yml --ref rebuild` runs `rebuild`'s file while `main` holds v1's file at the same path. It is optional.
  - *If wrong:* nothing; this ruling only orders tasks.

- **R-RL14 (immutable releases).** D5: turned on after the first promoted release, in each repo (`PUT /repos/{owner}/{repo}/immutable-releases`; today both answer `enabled: false`). From then on a published release's assets and tag are locked; promotion still works (documented; T10). A `v2.0.0` published before the switch stays mutable.
  - *If wrong:* if a release must be patched in place, the user turns the setting off.

- **R-RL15 (where the procedure is written).** Console: `README.md`, section "Releasing", rewritten. Server: `README.md`, a new section "Releasing" before "Metrics and logs", and two lines in `CLAUDE.md`. Not under `docs/`: M6c's tests scan that tree and its `contribute/release` page (M6c Task 21) will take this text over (Hand-over).
  - *If wrong:* the text moves.

---

## The trial (T1 to T12)

"Assumed from" names what the plan relies on today: **doc** is a GitHub document cited in E§10, **seen** is an observation on the real repositories (read-only), **none** is a guess.

| # | Behaviour the design assumes | Assumed from | If refuted | Tasks changed |
|---|---|---|---|---|
| T1 | `GITHUB_TOKEN` with `contents: write` creates a tag and a release that target the head of `release` (a merge commit not on `main`) after `main` has moved on, also when `main` changed a workflow file meanwhile | doc (partly); a third-party report says a non-head target is refused (E§2.2 F3) | R-RL11 row 7: re-merge and re-run; the README says so. A token needs the user's OK | 6, 11 (text only) |
| T2 | A `pull_request` workflow on PRs into `release` runs even when the base commit has no such file; its checkout is a merge commit whose second parent is the PR head; a required check that is red blocks the Merge button | doc | The gate uses `pull_request_target`, checks the event's fields only, and `release` is created at a commit that has the workflow | 5, 10, 13, 16 |
| T3 | On a personal public repository a ruleset on one branch can require a PR with 0 approvals, allow only merge commits, block force-push and deletion, and bind the owner when the bypass list is empty | doc | Classic branch protection without the merge-method rule; F2 is then the only guard against squash and rebase | 13, 16 |
| T4 | A tag ruleset that blocks update and deletion, and not creation, lets the release API create the tag | doc | No tag ruleset; immutable releases lock tagged releases later | 14, 16 |
| T5 | The Merge button's commit has the base as first parent and the head as second; its tree equals the head's when `release` had nothing of its own; the push starts the workflow with `GITHUB_SHA` on that commit | doc | F2 to F6 read the parents the other way round | 2, 8 |
| T6 | A job after `uses: ./.github/workflows/ci.yml` downloads artifacts the called jobs uploaded; a `workflow_call` boolean input reads as false-ish on a `pull_request` run, so `if: ${{ !inputs.release }}` runs `coverage` on PRs and skips it in a release; jobs behind a skipped `ci` are skipped and the run is green | seen for the artifacts (the console's release run 47829008924 downloaded `site`); doc for the rest | The skip uses `if: ${{ github.workflow != 'Release' }}` | 10 |
| T7 | A failed upload leaves a draft; the REST list of releases shows drafts to a token with `contents: write`; a draft can be deleted by id; a draft creates no tag | doc; the tag part: none | The README tells the owner to delete the draft in the Releases page | 4, 6, 11 |
| T8 | Clearing "Set as a pre-release" on a release the bot created starts a workflow with `on: release: types: [released]`, read from the tag's commit | doc; a third-party report says otherwise (E§3.6) | `Promoted` is run by `workflow_dispatch` with the tag | 11 (text only) |
| T9 | After promotion of a release created with `--latest=false`, Latest is the promoted release only when "Set as the latest release" is ticked | none | The README's sentence changes; `promoted.sh` keeps its check | 6, 11 (text only) |
| T10 | Immutable releases can be turned on for a personal public repository; `gh release create` with assets still works (draft, upload, publish); promotion still works; a deleted release's tag cannot be used again | doc | D5's switch is postponed, and the user is told why | 15, 18 |
| T11 | With immutable releases off, a release and its tag can be deleted and the same tag created again on another commit, and the asset URL then serves the new bytes | doc; the URL part: none | The console cannot be released again as `v2.0.0`: the user is asked whether it becomes `v2.0.1` (D4 reopened) | 14 |
| T12 | `workflow_dispatch` on `release.yml` skips `publish`; and `gh workflow run <file> --ref <branch>` runs that branch's file when the default branch has another file at the same path | doc | The rehearsal runs only on a branch whose file is the default branch's; the server's waits for #53 | 16 |

---

## File structure

**Console (`open-streamer-console`, branch `m6r/release-flow` off `origin/main`):**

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
| `scripts/release-workflow.test.mjs` | The workflows' shape, in Vitest. |
| `.github/workflows/release.yml` | Rewritten. |
| `.github/workflows/release-gate.yml` | New. |
| `.github/workflows/ci.yml` | One step added to `verify`, one to `go`. |
| `package.json`, `README.md`, `CHANGELOG.md` | The `release:check` script; "Releasing"; the conventions. |

**Server (`open-streamer`, branch `m6r/impl` off `rebuild`):**

| File | Responsibility |
|---|---|
| `VERSION` | The version, one line. |
| `scripts/release/platforms.txt` | The platforms. |
| `scripts/release/{lib,plan,publish}.sh`, `fake-gh.sh`, `testlib.sh` | Copies of the console's. |
| `scripts/release/repo.sh`, `fixture.sh` | This repo's functions and fixtures. |
| `scripts/release/archives.sh`, `notes.sh`, `build.sh` | The archives, the body, the `build` job. |
| `scripts/release/promoted.sh` | The `Promoted` workflow's check. |
| `scripts/release/{plan,build,publish,promoted}.test.sh` | The tests. |
| `internal/release/doc.go`, `files_test.go`, `scripts_test.go`, `workflow_test.go` | A test-only Go package: checks `VERSION` and `platforms.txt`, runs the shell tests under `go test`, and checks the workflows' shape. |
| `.github/workflows/release.yml`, `release-gate.yml`, `promoted.yml` | New. |
| `.github/workflows/ci.yml` | `workflow_call` with `release`; `coverage`'s `if`; one step in `vet`. |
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
| Pinning the actions of the server's existing `ci.yml` by commit | Its jobs hold a read-only token; a separate hardening change. |
| A maintenance branch | F8 and E§7 row 15: one line of releases. |
| A personal access token or a GitHub App | The standing rules; only R-RL11 row 7's last resort, with the user's OK. |
| Merging PR #53 | M7. |

---

## Global Constraints

- **Versions are `vMAJOR.MINOR.PATCH`** in both repos; the form is `^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$`. No `-rc` string anywhere (D2).
- **The repos share `MAJOR.MINOR` only** (D3). The server pins a console release by tag and sha256, as today.
- **First releases are `v2.0.0` in both repos** (D4).
- **The server's release run does not run `coverage`** (D7).
- **Tag only what is on a protected branch and green.** A tag is created only by `publish`, after `ci` passed on that commit.
- **No personal access token and no GitHub App.** Only `GITHUB_TOKEN`; only `publish` has `contents: write`.
- **No secret or token value in any workflow log.** No script uses `set -x`. `GH_TOKEN` is set only in the `env` of the step that calls `gh`. A value from an event (`github.head_ref`) reaches a script through `env`, never inside a `run:` string.
- **No host path, secret, header value or token in any message** of a script (the strict leak rule). Messages name the rule or the setting.
- **No new Go dependency** in the server; `go mod tidy` changes nothing. The console's Go stays stdlib only and its `go.mod` has no `require`. No new npm package: `deps.allow` is unchanged.
- **`make openstreamer` and `go build ./...` need no Node** (`build-no-node` stays green).
- **The console stays usable standalone (`osconsole`) and embedded.** Its six release assets keep their names.
- **Scripts are POSIX `sh`** (they run under `dash`), start with `set -eu`, and print refusals as `release: <text>` on stderr.
- **Actions in the new workflows are pinned by commit**, at these pins (the console's `ci.yml`): `actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1` (v7.0.1), `actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5` (v7.1.0), `actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9` (v7.0.2), `actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333` (v8.0.2).
- **Server Go:** the conventions of the server's `CLAUDE.md` (gofumpt, `godot`, error wrapping); `go build ./... && go vet ./...` stay green, also under `GOTOOLCHAIN=go1.26.11`.
- **Containers** are named `osv2-*`, run with `--rm` and are stopped; the homelab's containers are never touched.
- **Agents do not push and do not dispatch subagents.** Scratch files go in the agent's own folder of the session scratchpad.
- **The real repositories on GitHub change only at a stop point,** after the user's yes, asked in Vietnamese. The stop points are listed in "Execution waves".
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
| 0 | 1 the trial | — |
| 1 | 2 [console] `lib`, `repo`, `plan` ‖ 7 [server] `VERSION`, the stamp, `platforms.txt` | 1 |
| 2 | 3 [console] `build` ‖ 4 [console] `publish` | 2 |
| 3 | 5 [console] workflows ‖ 8 [server] the shared scripts, `repo`, the Go wrapper | 5: 3, 4; 8: 2, 4, 7 |
| 4 | 6 [console] README and CHANGELOG ‖ 9 [server] archives and `build` | 6: 5; 9: 8 |
| 5 | 10 [server] workflows and `promoted` | 9 |
| 6 | 11 [server] docs | 10 |
| 7 | 12 [both] the cross-repo check, the gates, the two pull requests | 6, 11 |
| 8 | 13, 14, 15 [console rollout], in order | 12 |
| 9 | 16, 17, 18 [server rollout], in order | 15, and PR #53 merged |

**Stop points.** Each is a question to the user in Vietnamese, asked by the controller; nothing after it runs before the yes.

| # | Task | What the user approves |
|---|---|---|
| S0 | 1 | Creating the public scratch repository `release-flow-scratch` in the user's account (D8 allows it; the question names the repository and says it is left for the user to delete). |
| S1 | 12 | Pushing the console branch `m6r/release-flow`, opening its PR into `main`, and merging it when `verify`, `go` and `e2e` are green. |
| S2 | 13 | Console settings: the branch `release` at `18a73ec`, and the ruleset "release branch" (the JSON is shown). Then one rehearsal run. |
| S3 | 14 | One step: the changelog PR, deleting the console's `v2.0.0` release and tag, the PR `main` → `release` and its Merge, and the server's re-pin. D4 confirmed the deletion; this question confirms the moment. |
| S4 | 14 | Console: the ruleset "release tags". |
| S5 | 15 | The user promotes the console's `v2.0.0` in the Releases page. |
| S6 | 15 | Console: immutable releases on. |
| S7 | 16 | Server, after #53: the branch `release` at `3543c62`, the two rulesets, one rehearsal run. |
| S8 | 17 | Server: the PR `main` → `release` and its Merge. |
| S9 | 18 | The user promotes the server's `v2.0.0`. |
| S10 | 18 | Server: immutable releases on. |

The server's branch `m6r/impl` and its PR into `rebuild` (Task 12) are routine, as pushes to `rebuild` are.

---

### Task 1: [trial] The scratch-repository trial

**Files:**
- Create (outside both repos): `/home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/release-flow-trial.md`
- Create (scratch): a local clone of `release-flow-scratch` in the agent's scratch folder

**Interfaces:**
- Consumes: the table "The trial"; `gh` signed in as the user.
- Produces: the facts file. One section per item `## T<n>`, each with: the commands run, the observation (run URL or API answer, with no token and no personal detail), and one line `Verdict: shown` or `Verdict: refuted` or `Verdict: not settled (<why>)`. The controller reads only the verdict lines to decide (see "Trial status").

**Rules of the trial:** it touches only `release-flow-scratch`. It never prints a token. It makes no personal access token. A step that needs a click in the web page (none is planned) is reported as `not settled`, not done through a browser.

- [ ] **Step 1 (stop point S0): create the repository.** After the user's yes: `gh repo create release-flow-scratch --public --clone` in the scratch folder. Commit 1 on `main` holds only `VERSION` (`v0.1.0`) and a `README.md` saying the repository is a trial and can be deleted. Tag nothing.

- [ ] **Step 2: add the miniature flow as commit 2 on `main`.** Four workflow files, each a cut-down copy of this plan's:
  - `ci.yml`: `on: pull_request: branches: [main]` and `workflow_call` with the boolean input `release` (default false). Job `quick` writes a file and uploads it as artifact `thing`. Job `coverage` has `if: ${{ !inputs.release }}` and echoes.
  - `release.yml`: R-RL4's triggers, permissions and concurrency. `plan` prints `git rev-list --parents -n 1 HEAD`, the trees of `HEAD` and `HEAD^2`, and outputs `tag` from `VERSION` and `todo` (false when the tag exists at `HEAD`). `ci` calls `ci.yml` with `release: true`. `build` downloads `thing`, sleeps `${{ vars.TRIAL_SLEEP || 0 }}` seconds, writes `SHA256SUMS`, uploads `release`. `publish` (push only, `contents: write`) runs `gh release create "$TAG" release/* --target "$GITHUB_SHA" --prerelease --latest=false --title "$TAG" --notes trial`. `rehearse` (dispatch only) echoes.
  - `release-gate.yml`: `on: pull_request: branches: [release]`; job `release-gate` fails unless `github.head_ref` (through `env`) is `main`, and prints the parents of `HEAD`.
  - `promoted.yml`: `on: release: types: [released]` and `workflow_dispatch`; prints `GITHUB_REF`, `GITHUB_SHA` and the event's tag.

- [ ] **Step 3: T2, T3, T5.** Create `release` at commit 1 (`gh api -X POST repos/{owner}/release-flow-scratch/git/refs -f ref=refs/heads/release -f sha=<commit 1>`) and record that no run started. Create the ruleset of Task 13 Step 3. Then record each of:
  - a PR `main` → `release`: does `release-gate` run although commit 1 has no workflow; the parents it prints;
  - a PR from a branch `other` → `release`: the gate is red and `gh pr merge --merge` is refused;
  - on the first PR: `gh pr merge --squash` and `--rebase` are refused, `--merge` works;
  - `git push origin main:release` and `git push --force origin main:release` as the owner are refused;
  - the push run's `plan` output: two parents, base first; the two trees equal.

- [ ] **Step 4: T6 and T1.** In that run record that `build` downloaded `thing` and that `coverage` was skipped; on a PR into `main` record that `coverage` ran. Then set the variable `TRIAL_SLEEP` to 150, bump `VERSION` to `v0.1.1` through a PR into `main`, merge `main` → `release`, and while `build` sleeps merge a PR into `main` that changes a comment in `ci.yml`. Record whether `publish` succeeded and what the tag points at. Repeat as `v0.1.2` with a change to `README.md` only.

- [ ] **Step 5: T4, T7, T11.** Create the tag ruleset of Task 14 Step 6 and release `v0.1.3`: record that the tag was created; that `git push origin :refs/tags/v0.1.3` and a forced tag push are refused. Disable the tag ruleset. Create a draft by hand (`gh api -X POST repos/{owner}/release-flow-scratch/releases -f tag_name=v0.1.4 -F draft=true -f target_commitish=release`): record whether `git ls-remote --tags origin` shows `v0.1.4`, whether `gh api "repos/{owner}/release-flow-scratch/releases?per_page=100"` lists it, and that `gh api -X DELETE …/releases/<id>` removes it. Then `gh release delete v0.1.3 --cleanup-tag --yes`, add a commit to `main`, merge into `release` with `VERSION` still `v0.1.3`: record that the tag now names the new commit, and that the sha256 of the downloaded asset equals the new `SHA256SUMS` line.

- [ ] **Step 6: T8, T9.** `gh release edit v0.1.3 --prerelease=false` (the user's token, no `--latest`). Record whether a `Promoted` run started, its `GITHUB_REF` and `GITHUB_SHA`, and `gh api repos/{owner}/release-flow-scratch/releases/latest --jq .tag_name`. Then `gh release edit v0.1.3 --latest` and read Latest again. Say in the file that the edit was made through the API, not the web page.

- [ ] **Step 7: T10.** `gh api -X PUT repos/{owner}/release-flow-scratch/immutable-releases`, read it back, release `v0.1.4` through the flow and record: `publish` succeeded; `gh release upload v0.1.4 <file>` is refused; `gh release edit v0.1.4 --prerelease=false` works; after `gh release delete v0.1.4 --yes`, a new release of `v0.1.4` is refused.

- [ ] **Step 8: T12.** `gh workflow run release.yml --ref main`: record that `publish` was skipped and `rehearse` ran. Add a branch `other2` whose `promoted.yml` prints `other2`, then `gh workflow run promoted.yml --ref other2`: record which text the run printed.

- [ ] **Step 9: write the facts file** in the form of the Interfaces block, with a first table of the twelve verdicts. Leave the repository as it is; say so in the file. No commit in either real repository.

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
- Consumes: `lib.sh`, `repo.sh` (`release_assets`), `testlib.sh`, `fixture.sh` from Task 2; `scripts/pack.sh VERSION OUTDIR`.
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
- Create: `scripts/release/publish.sh`, `scripts/release/fake-gh.sh`, `scripts/release/publish.test.sh`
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
  DIR:    holds dist/ (the assets and SHA256SUMS) and notes/NOTES.md
  env:    TAG, GITHUB_SHA, GH_REPO; GH_TOKEN is read by gh alone; RELEASE_DRY_RUN=1 makes no write call
  steps, in order (each failure is exit 1 with the message, after "release: "):
    P1  TAG is_final                                   "the version is not vMAJOR.MINOR.PATCH"
    P2  ls of DIR/dist equals release_assets TAG       "the assets are not the expected list"
    P3  (cd DIR/dist && sha256sum -c --quiet SHA256SUMS), and SHA256SUMS names every other file once
                                                       "an asset does not match SHA256SUMS"
    P4  gh_tip equals GITHUB_SHA                       "release has moved on from this commit: nothing is published"
    P5  gh_tag TAG: absent, or "commit GITHUB_SHA"     "TAG is already tagged at another commit"
    P6  gh_releases, the rows of TAG: when one has draft=false and P5 found the tag at this commit:
        stderr "release: TAG is already public: nothing to do", exit 0, no write, drafts left alone
    P7  every other final-form tag of gh_tags is below TAG     F8's message
    P8  each draft row of TAG: gh api -X DELETE "repos/$GH_REPO/releases/<id>"
    P9  gh release create "$TAG" DIR/dist/* --repo "$GH_REPO" --target "$GITHUB_SHA" --prerelease --latest=false
          --title "$TAG" --notes-file DIR/notes/NOTES.md      "GitHub refused the release" when it fails
    P10 gh_release TAG is "false true <number of files in DIR/dist>", and gh_tag TAG is "commit GITHUB_SHA"
                                                       "the published release is not what was built"
  dry run: P1 to P3 as above (the built assets are judged for real). P4, P5 and P7 do not stop: each that
           would refuse prints "release: dry run: a real run would stop: <its message>" on stderr and the script
           goes on. P6 is as above. P8 and P9 print "release: dry run: would delete draft <id>" and
           "release: dry run: would publish TAG at GITHUB_SHA with <n> assets"; P10 is skipped; exit 0
```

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
A 404 is exit 1 with "gh: Not Found (HTTP 404)" on stderr. "release create" appends to calls and, unless
$FAKE_GH/create-fails exists (then exit 1), writes tag-<V> as "commit <the --target value>".
An argument list it does not know is exit 97 with "fake-gh: unexpected call" (a test then fails loudly).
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
  | `tag-annotated` | `tag-v2.0.1` = `tag <40 × 3>` | the same |
  | `already-public` | `tag-v2.0.1` = `commit <40 × 1>`; `releases` = `7 false true v2.0.1` | exit 0, stderr `release: v2.0.1 is already public: nothing to do`; `calls` empty |
  | `draft-left` | `releases` = `8 true false v2.0.1` and `9 true false v2.0.1` | exit 0; `calls` is `DELETE 8`, `DELETE 9`, then one `CREATE` |
  | `draft-beside-public` | `tag-v2.0.1` at this commit; `releases` = `7 false true v2.0.1` and `8 true false v2.0.1` | exit 0, `already public`; `calls` empty |
  | `other-tag-draft` | `releases` = `8 true false v2.0.0` | exit 0; `calls` is one `CREATE` (a draft of another tag is not touched) |
  | `backwards` | `tags` adds `refs/tags/v2.0.5` | exit 1, `v2.0.1 is not above v2.0.5, the highest version tagged`; `calls` empty |
  | `tag-here-no-release` | `tag-v2.0.1` = `commit <40 × 1>`, `tags` adds `refs/tags/v2.0.1`, `releases` empty | exit 0; one `CREATE` (the tag of a half-finished run is its own) |
  | `read-fails` | `break` = `500` | exit 1, `GitHub could not be read`; `calls` empty; stderr holds no `HTTP` |
  | `read-forbidden` | `break` = `403` | the same |
  | `create-fails` | `create-fails` present | exit 1, `GitHub refused the release` |
  | `after-wrong` | `after` = `false false 6` | exit 1, `the published release is not what was built` |
  | `after-short` | `after` = `false true 5` | the same |
  | `dry-run` | `RELEASE_DRY_RUN=1`; `releases` = `8 true false v2.0.1` | exit 0; `calls` empty; stderr holds `dry run: would delete draft 8` and `dry run: would publish v2.0.1 at <40 × 1> with 6 assets` |
  | `dry-run-tip-moved` | `RELEASE_DRY_RUN=1`; `tip` = 40 × `2` | exit 0; `calls` empty; stderr holds `dry run: a real run would stop: release has moved on from this commit: nothing is published` and the `would publish` line |
  | `dry-run-tampered` | `RELEASE_DRY_RUN=1`; one asset changed | exit 1, `an asset does not match SHA256SUMS` |
  | `dry-run-read-fails` | `RELEASE_DRY_RUN=1`; `break` = `500` | exit 1, `GitHub could not be read` |
  | `no-token-printed` | `GH_TOKEN=SENTINEL-TOKEN` in every row above | no row's stdout or stderr holds `SENTINEL-TOKEN` |

- [ ] **Step 2: Run it and see it fail.**

  Run: `sh scripts/release/publish.test.sh`
  Expected: FAIL (`publish.sh` missing).

- [ ] **Step 3: Implement `fake-gh.sh`, the `gh_*` functions and `publish.sh`** to the Interfaces block. `gh_try` captures gh's stderr in a temporary file and reads only whether it holds `(HTTP 404)`. No `set -x`, no `echo` of an environment variable.

- [ ] **Step 4: Run the tests.**

  Run: `npm run release:check`
  Expected: `plan.test.sh`, `build.test.sh` and `publish.test.sh` all `ok`.

- [ ] **Step 5: Commit.**

```bash
git add scripts/release
git commit -m "ci(release): publish.sh re-checks, then creates the pre-release once"
```

---

### Task 5: [console] `release.yml`, `release-gate.yml`, and their shape test

**Files:**
- Rewrite: `.github/workflows/release.yml`
- Create: `.github/workflows/release-gate.yml`, `scripts/release-workflow.test.mjs`

**Interfaces:**
- Consumes: `plan.sh` (Task 2), `build.sh` (Task 3), `publish.sh` (Task 4); `ci.yml`'s `workflow_call` and its artifact `site`.
- Produces: the check name `release-gate` (the ruleset of Task 13 requires it); the workflow name `Release`; the artifact `release`.

- [ ] **Step 1: Write the failing test `scripts/release-workflow.test.mjs`** (`// @vitest-environment node`; it reads the two files as text, since no YAML parser is in `deps.allow`). `job(text, name)` returns the lines of one job: from `  <name>:` to the next line that starts with two spaces and a letter.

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
  it('publishes only for a push to release', () => {
    expect(job(rel, 'publish')).toContain("if: github.event_name == 'push' && github.ref == 'refs/heads/release'");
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
  it('skips everything when plan says there is nothing to do', () => {
    expect(job(rel, 'ci')).toContain("if: needs.plan.outputs.todo == 'true'");
    expect(job(rel, 'build')).toContain('needs: [plan, ci]');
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
```

- [ ] **Step 2: Run it and see it fail.**

  Run: `npx vitest run scripts/release-workflow.test.mjs`
  Expected: FAIL (the old `release.yml` has `tags:`; `release-gate.yml` is missing).

- [ ] **Step 3: Write `.github/workflows/release.yml`.** `<checkout>`, `<setup-go>`, `<upload>` and `<download>` stand for the four pins of Global Constraints, each written with its version comment as in `ci.yml`.

```yaml
name: Release

# Cut by merging main into release with a merge commit (README, "Releasing").
# plan refuses a bad release in seconds; ci runs ci.yml on the merge commit;
# build makes the six assets with a read-only token; publish creates the tag
# and the pre-release. The user promotes it in the Releases page. A run
# started by hand is a rehearsal: it publishes nothing.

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

  publish:
    needs: [plan, build]
    if: github.event_name == 'push' && github.ref == 'refs/heads/release'
    runs-on: ubuntu-24.04
    timeout-minutes: 10
    permissions:
      contents: write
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

- [ ] **Step 5: Run the tests.**

  Run: `npm test -- scripts/release-workflow.test.mjs` and `npm run ci`
  Expected: PASS; `npm run ci` exits 0.

- [ ] **Step 6: Commit.**

```bash
git add .github/workflows/release.yml .github/workflows/release-gate.yml scripts/release-workflow.test.mjs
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
  4. Merge it with "Create a merge commit", the only choice.
  5. About ten minutes later the Releases page shows `vX.Y.Z` as a pre-release with six files. It is public from that moment; "Latest" has not moved. The tag is on the merge commit on `release`.
  6. To release it: Edit, clear "Set as a pre-release", tick "Set as the latest release", Update. Nothing is rebuilt.
  7. The server pins it, before or after promotion: `make console-sync VERSION=vX.Y.Z SHA256=<its line in SHA256SUMS>`.
  - Then the table "When something goes wrong": R-RL11's rows 1 to 12 and 14, in the console's terms.
  - Then "What the workflow does": the four jobs in one sentence each, and that Actions → Release → Run workflow is a rehearsal that publishes nothing.

- [ ] **Step 2: In "CI"** add: `verify` runs the release scripts' tests, `go` runs the release build, and a pull request into `release` runs `release-gate` alone.

- [ ] **Step 3: `CHANGELOG.md`.** Under `## Unreleased` → "Changed", replace the entry "**Releases.** A release tag must name a commit on `main`." with "**Releases.** A release is cut by merging `main` into `release`; it is a pre-release until promoted. Release candidates (`-rc.N`) are gone." Do not rename the heading here: Task 14 does it on the day of the re-release.

- [ ] **Step 4: Check.**

  Run: `grep -n -- '-rc' README.md; npm run lint`
  Expected: the only `-rc` lines are the ones that say there are none; lint passes.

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

```make
# The server, pure Go, at bin/openstreamer. A development build prints
# VERSION's content, "-dev+", the commit, and ".dirty" when the tree differs:
# only the release workflow stamps the bare version.
OS_VERSION := $(shell cat VERSION)
OS_COMMIT := $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)$(shell git diff --quiet HEAD 2>/dev/null || echo .dirty)
openstreamer:
	go build -ldflags "-X main.version=$(OS_VERSION)-dev+$(OS_COMMIT)" -o bin/openstreamer ./cmd/openstreamer
```

- [ ] **Step 5: Verify.**

  Run: `go test ./internal/release/ && make openstreamer && bin/openstreamer -version && make console-sync; echo "exit $?"`
  Expected: the tests pass; the version line matches `^v2\.0\.0-dev\+[0-9a-f]{12}(\.dirty)?$`; `make console-sync` without arguments still prints its usage line and exits 2.

- [ ] **Step 6: Commit.**

```bash
git add VERSION scripts/release/platforms.txt internal/release Makefile .testcoverage.yml
git commit -m "build: VERSION is the server's version; the release platforms are listed"
```

---

### Task 8: [server] The shared scripts, `repo.sh`, and the Go wrapper

**Files:**
- Create (copied byte for byte from the console's `m6r/release-flow`): `scripts/release/lib.sh`, `plan.sh`, `publish.sh`, `fake-gh.sh`, `testlib.sh`
- Create: `scripts/release/repo.sh`, `scripts/release/fixture.sh`, `scripts/release/plan.test.sh`, `scripts/release/publish.test.sh`, `internal/release/scripts_test.go`
- Modify: `Makefile` (target `test-release`)

**Interfaces:**
- Consumes: Tasks 2 and 4 (the five shared files and the test tables); Task 7 (`VERSION`, `platforms.txt`, `internal/release`).
- Produces:

```sh
# scripts/release/repo.sh (server)
release_version     # prints VERSION's content as it is (cat VERSION)
release_checks V    # F9: console.lock's version line is_final; F10: its minor_of equals minor_of V
release_assets V    # "SHA256SUMS" and, for each line of scripts/release/platforms.txt,
                    # open-streamer-V-<name>.tar.gz, or .zip when GOOS is windows; sorted with LC_ALL=C
```

`fixture.sh` (server): `fixture V` writes `VERSION` (`V` and a newline) and `internal/console/console.lock` with `version ${LOCK:-v2.0.0}` and three more lines; `fixture_raw TEXT` writes `VERSION` as `TEXT` with `printf '%s\n'`.

```go
// internal/release/scripts_test.go
// TestReleaseScripts runs each ../../scripts/release/*.test.sh with sh, as a subtest named after the file, and fails
// with the script's output when it exits non-zero. It is skipped on Windows. It needs git, sha256sum, GNU tar, zip,
// unzip and jq on PATH: a missing one skips the test with its name, or fails it when OS_REQUIRE_PEERS=1 (CI sets it).
func TestReleaseScripts(t *testing.T)
```

- [ ] **Step 1: Write the failing tests.** `plan.test.sh` is the console's table (Task 2 Step 1) with these changes:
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

  `publish.test.sh` is the console's (Task 4 Step 1) with `stage` making the files of the server's `release_assets v2.0.1` and `after` = `false true <that count>`.

- [ ] **Step 2: Run them and see them fail.**

  Run: `sh scripts/release/plan.test.sh`
  Expected: FAIL (`repo.sh` missing).

- [ ] **Step 3: Copy the five shared files, write `repo.sh` and `fixture.sh`.** The lock's version is `awk '$1 == "version" { print $2; exit }' internal/console/console.lock`, as `ci.yml` reads it.

- [ ] **Step 4: Write `scripts_test.go` and the Makefile target.**

```make
# The release scripts' tests (scripts/release/*.test.sh), which make test also runs through internal/release.
test-release:
	@for t in scripts/release/*.test.sh; do sh "$$t" || exit 1; done
```

  Add `test-release` to `.PHONY`.

- [ ] **Step 5: Run.**

  Run: `make test-release && OS_REQUIRE_PEERS=1 go test -race -count=1 ./internal/release/`
  Expected: every row `ok`; the Go test passes with one subtest per script.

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
          scripts/release/platforms.txt (the names) and scripts/ffmpeg-dev.sh (the lines release= and asset=)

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
  | `notes` | `notes.sh v2.0.1` in a directory holding a fixture lock (`version v2.0.0`, `sha256 <64 × b>`), a two-line `platforms.txt` and an `ffmpeg-dev.sh` fixture with `release=autobuild-X` | stdout holds `Open Streamer v2.0.1`, `console v2.0.0`, 64 `b`, `autobuild-X`, `sha256sum -c`, and the sentence that only `linux-amd64` and `linux-arm64` carry the transcoder |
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
  Expected: one `ok <name>` per line of `platforms.txt`; exit 0.

- [ ] **Step 6: Run the real build once,** with the bundle of this host: `make ostranscoder`, then tar `dist/ostranscoder-amd64` as CI does (`tar -C dist -cf <scratch>/bundles/ostranscoder-amd64.tar ostranscoder-amd64`), make a stand-in for arm64 from a copy of that directory named `ostranscoder-arm64` (the arm64 archive of this run is then wrong; the whole output is deleted afterwards), and run `sh scripts/release/build.sh "$(cat VERSION)" <scratch>/out <scratch>/bundles`.

  Expected: exit 0; `(cd out/dist && sha256sum -c SHA256SUMS)` prints 37 `OK`; `dist/` holds 38 files. Remove the scratch output.

- [ ] **Step 7: Add the compile to CI's `vet` job,** after `go vet ./...`:

```yaml
      - name: Build openstreamer for every release platform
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
  env:    TAG, GH_REPO; GH_TOKEN for gh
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
  | `latest-not-moved` | as `ok` with `latest` = `v2.0.0` | 1, the `Latest is v2.0.0` sentence |
  | `older-promoted-late` | `TAG=v2.0.0`; `releases` as `ok`; `latest` = `v2.0.1` | 0, `tag=v2.0.0` (an older release need not be Latest) |
  | `bad-tag` | `TAG=v2.0.1-rc.1` | 1, F1's message; the fake was not called |
  | `read-fails` | `break` = `500` | 1, `GitHub could not be read` |

  `internal/release/workflow_test.go` (package `release`; it decodes each file under `../../.github/workflows/` into `map[string]any` with `go.yaml.in/yaml/v3`, where the key `on` stays the string `"on"`):

```go
// TestReleaseTriggers: release.yml's on is exactly {push: {branches: [release]}, workflow_dispatch: nil}.
func TestReleaseTriggers(t *testing.T)
// TestNoTagTrigger: no file under .github/workflows has on.push.tags.
func TestNoTagTrigger(t *testing.T)
// TestReleasePermissions: release.yml's top permissions are exactly {contents: read}; the only job with a
// permissions key is publish, with exactly {contents: write}. promoted.yml and release-gate.yml: {contents: read}, no job override.
func TestReleasePermissions(t *testing.T)
// TestReleaseConcurrency: the group is "${{ github.event_name == 'push' && 'release' || 'rehearsal' }}" and cancel-in-progress is false.
func TestReleaseConcurrency(t *testing.T)
// TestPublishJob: if is "github.event_name == 'push' && github.ref == 'refs/heads/release'"; exactly one step has run,
// and it is `sh scripts/release/publish.sh "$RUNNER_TEMP/release"`; the checkout step has sparse-checkout
// "scripts/release" and persist-credentials false; no step uses setup-go.
func TestPublishJob(t *testing.T)
// TestRehearseJob: if is "github.event_name == 'workflow_dispatch'"; its run step's env has RELEASE_DRY_RUN "1".
func TestRehearseJob(t *testing.T)
// TestEveryCheckoutDropsCredentials: in release.yml, release-gate.yml and promoted.yml every actions/checkout step
// has persist-credentials false.
func TestEveryCheckoutDropsCredentials(t *testing.T)
// TestActionsPinned: in those three files every uses that does not start with "./" matches ^[\w-]+/[\w-]+@[0-9a-f]{40}$.
func TestActionsPinned(t *testing.T)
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

- [ ] **Step 4: Change `ci.yml`.** Two edits and nothing else:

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

- [ ] **Step 5: Write the three workflows.**
  - `release.yml` is the console's (Task 5 Step 3) with these differences: the header comment names the server's assets; the `ci` job adds `with:` / `release: true`; the `build` job is:

```yaml
  build:
    needs: [plan, ci]
    runs-on: ubuntu-24.04
    timeout-minutes: 30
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
```

  - `release-gate.yml` is the console's, unchanged.
  - `promoted.yml`:

```yaml
name: Promoted

# Runs when the user turns a pre-release into a release (Releases → Edit →
# clear "Set as a pre-release"), or by hand with the tag. check proves the
# promotion. M6c adds its docs job here, after check.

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
  4. Merge it with "Create a merge commit".
  5. About 30 minutes later (the whole CI without `coverage`, then the build) the Releases page shows `vX.Y.Z` as a pre-release: one archive per platform and `SHA256SUMS`. It is public; "Latest" has not moved. The tag is on the merge commit on `release`, not on `main`.
  6. Try it with the console. Then promote the console first if it is still a pre-release, then the server: Edit, clear "Set as a pre-release", tick "Set as the latest release", Update. The `Promoted` workflow checks it.
  7. A bad candidate: delete the release, keep the tag, fix on `main`, release the next PATCH.
  - A table "What each archive holds and where it was tested" (R-RL7's two tables, shortened).
  - The table "When something goes wrong": R-RL11, all sixteen rows.
  - "A rehearsal": Actions → Release → Run workflow publishes nothing.
  - One sentence on development builds: `make openstreamer` prints `vX.Y.Z-dev+<commit>`.

- [ ] **Step 2: `CLAUDE.md`.** In Commands add `make test-release  # the release scripts' tests (scripts/release/*.test.sh); make test runs them too (internal/release)` and change `make openstreamer`'s comment to say what it stamps. Add one paragraph "Releases": the version is `VERSION`; a release is a merge of `main` into `release`; the guards are `scripts/release/plan.sh` and `publish.sh`, shared byte for byte with the console repo; never push a `v*` tag by hand.

- [ ] **Step 3: `docs/REBUILD_PLAN.md`.** Add the row `| M6r ([plan](superpowers/plans/2026-12-08-m6r-release-flow.md)) | The release flow of both repos … | M6b | R-RL1's six points |` after the M6b row, and a short section listing R-RL1 to R-RL15 in one line each.

- [ ] **Step 4: Check.**

  Run: `make test` (the README tests of `internal/events` and others read it) `&& make lint`
  Expected: pass.

- [ ] **Step 5: Commit.**

```bash
git add README.md CLAUDE.md docs/REBUILD_PLAN.md
git commit -m "docs: releasing the server through the release branch"
```

---

### Task 12: [both] The cross-repo check, the gates, the pull requests

**Files:** none new.

**Interfaces:**
- Consumes: the console branch `m6r/release-flow` (Tasks 2 to 6) and the server branch `m6r/impl` (Tasks 7 to 11), both local.
- Produces: two pull requests.

- [ ] **Step 1: The shared files are equal.**

  Run: `for f in lib.sh plan.sh publish.sh fake-gh.sh testlib.sh; do cmp <console>/scripts/release/$f <server>/scripts/release/$f || echo "DIFFERS $f"; done`
  Expected: no output. A difference is fixed in the console's copy first, then copied.

- [ ] **Step 2: The console's gate.** `npm run ci` and `OSV2_SERVER_DIR=<server checkout> npm run e2e:local`. Expected: both exit 0.

- [ ] **Step 3: The server's gate.** With the `osv2-mtx-m2c` container running: `sh /home/ntt/Desktop/workplace/open-streamer-rebuild/.superpowers/scripts/gate.sh <the m6r/impl worktree> <an output folder in the scratch folder>` (cover, covercheck, the pinned toolchain, lint, vet for Linux, Windows and macOS, tidy, gosrt, the transcoder tests, the CI peers). Expected: every line of `summary` ends in `rc=0`; `cover.log` lists `internal/release` as `ok`.

- [ ] **Step 4: No secret, no path.**

  Run: `grep -rn 'set -x\|/home/\|ghp_\|github_pat_' scripts/release .github/workflows` in both checkouts.
  Expected: no output.

- [ ] **Step 5 (stop point S1): the console's pull request.** After the user's yes: push `m6r/release-flow`, open the PR into `main`, wait for `verify`, `go` and `e2e`, and merge it (the user, or the controller on the user's word).

- [ ] **Step 6: the server's pull request.** Push `m6r/impl`, open the PR into `rebuild`, wait for every check, merge. `vet` now takes about ten minutes more: note the measured time in the ledger.

---

### Task 13: [console rollout] The `release` branch, its ruleset, a rehearsal

**Files:** none (GitHub settings of `ntt0601zcoder/open-streamer-console`).

**Interfaces:**
- Consumes: Task 12's merged PR; the trial's verdicts on T2, T3 and T12.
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

- [ ] **Step 4: Read it back.** No forbidden push is tried on the real repository: the trial tried them (T3), and a push that got through here would move `release`.

  Run: `gh api repos/ntt0601zcoder/open-streamer-console/rulesets --jq '.[] | "\(.name) \(.enforcement)"'` and `gh api repos/ntt0601zcoder/open-streamer-console/rules/branches/release --jq '.[].type' | sort | tr '\n' ' '`.
  Expected: `release branch active`; `deletion non_fast_forward pull_request required_status_checks`; `release` still names `18a73ec`. The `main` protection is unchanged (`verify`, `e2e`, `go`).

- [ ] **Step 5: One rehearsal.** `gh workflow run release.yml -R ntt0601zcoder/open-streamer-console --ref main`.
  Expected: `plan`, `ci` (three jobs), `build` and `rehearse` green; `publish` skipped. The log of `rehearse` holds `dry run: a real run would stop: release has moved on from this commit` and `v2.0.0 is already public: nothing to do` (the old `v2.0.0` still exists). No release and no tag were created: `gh release list` and `git ls-remote --tags` are as before. Start no other run on `main` meanwhile: `ci.yml`'s concurrency group cancels by ref.

---

### Task 14: [console rollout] `v2.0.0` again, and the server's re-pin

**Files:**
- Console (a PR into `main`): `CHANGELOG.md`
- Server (a PR into `rebuild`): `internal/console/console.lock`, `internal/console/site/**`

**Interfaces:**
- Consumes: Task 13; D4 (the deletion is confirmed; the moment is S3); the trial's verdict on T11.
- Produces: the console's pre-release `v2.0.0` cut by the flow; a server `console.lock` with its sha256; the ruleset "release tags".

**Why one step:** from the deletion until the server's re-pin is on `rebuild`, `console-embed` fails on every server pull request and on PR #53, because the pinned URL answers 404 and then serves other bytes. Every open server branch must take the re-pin from `rebuild` afterwards.

- [ ] **Step 1 (stop point S3):** ask the user, naming every act of Steps 2 to 7 and the red window on the server with its length (about 45 minutes: 10 for the console's run, 35 for the re-pin's CI).

- [ ] **Step 2: The changelog.** In a PR into the console's `main`: move every entry under `## Unreleased` into `## v2.0.0`, set that heading's date to today, leave an empty `## Unreleased`. `package.json` stays `2.0.0`. Merge when `verify`, `go` and `e2e` are green. Nothing is deleted before this is merged.

- [ ] **Step 3: Delete the old release and its tag.**

```bash
gh release delete v2.0.0 -R ntt0601zcoder/open-streamer-console --cleanup-tag --yes
git ls-remote --tags https://github.com/ntt0601zcoder/open-streamer-console.git v2.0.0
```

  Expected: the second command prints nothing.

- [ ] **Step 4: The release pull request.** `gh pr create -R ntt0601zcoder/open-streamer-console --base release --head main --title "Release v2.0.0" --body "The first release cut by the release branch."` Wait for `release-gate`. **The user merges it** with "Create a merge commit" (or the controller runs `gh pr merge --merge` on the user's word).

- [ ] **Step 5: Watch the run.** `gh run watch` on the `Release` run of `release`.
  Expected: four jobs green, `rehearse` skipped. Then:

```bash
gh release view v2.0.0 -R ntt0601zcoder/open-streamer-console --json isPrerelease,isDraft,assets,targetCommitish \
  --jq '"\(.isPrerelease) \(.isDraft) \(.assets | length)"'
gh api repos/ntt0601zcoder/open-streamer-console/releases/latest --jq .tag_name
```

  Expected: `true false 6`; Latest is `v1.1.0` (the v1 console) until Task 15. The tag names the head of `release`.

- [ ] **Step 6: The tag ruleset (stop point S4),** from `release-tags.json`:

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

  `gh api -X POST repos/ntt0601zcoder/open-streamer-console/rulesets --input release-tags.json`. Read it back.

- [ ] **Step 7: Re-pin the server,** on a branch off `rebuild`:

```bash
sum=$(gh release download v2.0.0 -R ntt0601zcoder/open-streamer-console -p SHA256SUMS -O - | awk '$2 == "open-streamer-console-v2.0.0-site.tar.gz" { print $1 }')
make console-sync VERSION=v2.0.0 SHA256="$sum"
make console-check && go test ./internal/console/
```

  Expected: `console.lock`'s `sha256` and `tree` changed, its `version` and `url` did not; both commands pass. Commit `internal/console/`, open the PR into `rebuild`, wait for every check (`console-embed` and `console-smoke` prove the pin), merge.

- [ ] **Step 8: Tell the ledger** that every open server branch (`m6c/impl`, the fix branches, PR #53's head is `rebuild` itself) needs `rebuild` merged in before its `console-embed` is green again.

---

### Task 15: [console rollout] Promotion and immutable releases

**Files:** none.

**Interfaces:**
- Consumes: Task 14 (the pre-release; the server's re-pin green on `rebuild`, which is the pair tested: `console-embed`, `console-smoke` and the whole suite).
- Produces: the console's `v2.0.0` as Latest; immutable releases on.

- [ ] **Step 1 (stop point S5): the user promotes.** The question says: Releases → `v2.0.0` → Edit → clear "Set as a pre-release" → tick "Set as the latest release" → Update. See open question Q1 for when.

- [ ] **Step 2: Verify.**

  Run: `gh api repos/ntt0601zcoder/open-streamer-console/releases/latest --jq .tag_name` and download the tarball again, `sha256sum` it.
  Expected: `v2.0.0`; the sha256 equals `console.lock`'s on `rebuild`.

- [ ] **Step 3 (stop point S6): immutable releases.**

```bash
gh api -X PUT repos/ntt0601zcoder/open-streamer-console/immutable-releases
gh api repos/ntt0601zcoder/open-streamer-console/immutable-releases --jq .enabled
```

  Expected: `true`. If the trial's T10 was refuted, this step is not run and the user is told why.

---

### Task 16: [server rollout] After PR #53: the `release` branch, the rulesets, a rehearsal

**Files:**
- Console (a PR into `main`): `.github/workflows/ci.yml` (the `e2e` job's `ref: ${{ vars.OSV2_SERVER_REF || 'rebuild' }}` becomes `|| 'main'`), `README.md` ("CI": the branch name)

**Interfaces:**
- Consumes: PR open-streamer#53 merged into `main` (not this plan's act: M7, or the user's earlier decision, Q2); Task 15.
- Produces: the server's branch `release` at `3543c62be657cd0ca75b3fba6b324e8619936a7c` (the commit `v1.1.0` names, on `main`; at that commit `ci.yml` runs on pull requests only, `release.yml` on tags and by hand, and `builder-image.yml` on pushes to `main` and `native-transcoder`, so creating the branch starts no run); the two rulesets.

- [ ] **Step 1: Precondition.** `gh pr view 53 -R ntt0601zcoder/open-streamer --json state --jq .state` prints `MERGED`; after `git fetch origin`, `git cat-file -e origin/main:VERSION` succeeds and `git show origin/main:.github/workflows/release.yml | grep -c 'tags:'` prints 0 (the file is this plan's, not v1's). Otherwise stop: this wave waits.

- [ ] **Step 2: The console's `e2e` branch.** The one-line PR above, merged when green. Without it the console's CI and releases break when `rebuild` is deleted.

- [ ] **Step 3 (stop point S7):** ask the user, showing the commands.

- [ ] **Step 4: The branch and the rulesets.** As Task 13 Steps 2 to 4 and Task 14 Step 6, with `repos/ntt0601zcoder/open-streamer` and the sha `3543c62be657cd0ca75b3fba6b324e8619936a7c`. Read both back the same way; confirm `main`'s twelve required checks are unchanged.

- [ ] **Step 5: One rehearsal.** `gh workflow run release.yml -R ntt0601zcoder/open-streamer --ref main`.
  Expected: `plan` green; `ci` green with `coverage` skipped; `build` green with the artifact `release` holding 37 archives and `SHA256SUMS`; `publish` skipped; `rehearse` green, its log ending with `dry run: would publish v2.0.0 at <sha> with 38 assets`. No release, no tag.

---

### Task 17: [server rollout] The first pre-release, `v2.0.0`

**Files:** none.

**Interfaces:**
- Consumes: Task 16; `main` holds `VERSION` `v2.0.0` and a `console.lock` pinning the console's `v2.0.0` of Task 14.
- Produces: the server's pre-release `v2.0.0`.

- [ ] **Step 1 (stop point S8):** ask the user.

- [ ] **Step 2: The release pull request.** `gh pr create -R ntt0601zcoder/open-streamer --base release --head main --title "Release v2.0.0" --body "The first v2 release."` Its diff is the whole of v2 against v1.1.0. Wait for `release-gate`. **The user merges it** with "Create a merge commit".

- [ ] **Step 3: Watch the run** (about 30 minutes). A flake in `ci` is re-run with "Re-run failed jobs".
  Expected afterwards: `gh release view v2.0.0 -R ntt0601zcoder/open-streamer --json isPrerelease,isDraft,assets --jq '"\(.isPrerelease) \(.isDraft) \(.assets | length)"'` prints `true false 38`; Latest is still `v1.1.0`; v1's old workflows started no run.

- [ ] **Step 4: Try one archive.** Download `open-streamer-v2.0.0-linux-amd64.tar.gz` and `SHA256SUMS` into the scratch folder, `sha256sum -c --ignore-missing SHA256SUMS`, unpack, run `./openstreamer -version` (expected: `v2.0.0`) and `./ostranscoder -version`.

---

### Task 18: [server rollout] Promotion and immutable releases

**Files:** none.

**Interfaces:**
- Consumes: Task 17; the console's `v2.0.0` promoted (Task 15).
- Produces: the server's `v2.0.0` as Latest; immutable releases on; M6r's exit criterion.

- [ ] **Step 1 (stop point S9): the user promotes** the server's `v2.0.0`, as in Task 15 Step 1.

- [ ] **Step 2: `Promoted`.** `gh run list -R ntt0601zcoder/open-streamer --workflow promoted.yml --limit 1`.
  Expected: one green run with `tag=v2.0.0`. If no run started (T8), start it: `gh workflow run promoted.yml -R ntt0601zcoder/open-streamer --ref main -f tag=v2.0.0`, and note in the ledger that the event does not fire.

- [ ] **Step 3 (stop point S10): immutable releases,** as Task 15 Step 3 for `repos/ntt0601zcoder/open-streamer`.

- [ ] **Step 4: Close.** Mark the M6r row of `docs/REBUILD_PLAN.md` done (a PR into `main`), and write the report for the user in Vietnamese.

---

## Hand-over: M6c, M6t, M7

- **M6c (docs).** Its plan says "release CI stays as it is: on `main`, `release.yml` runs on `v*` tags" (lines 449, 1445 and 1533) and gives `docs.yml` a `v*` tag trigger (R-DC7). Both are now wrong:
  - `docs.yml` must have no `push: tags` trigger: a tag made by the release run starts no workflow, a candidate must not be published as docs, and `TestNoTagTrigger` (Task 10) fails on one.
  - The per-release publish attaches to `promoted.yml`: a job `docs` with `needs: check` that calls `docs.yml` through `workflow_call` with `needs.check.outputs.tag`. Its push trigger for the development docs stays.
  - `scripts/docs-pages.sh` must build only **promoted** releases, not every tag of the final form: the list is `gh api "repos/$GH_REPO/releases?per_page=100" --paginate --jq '.[] | select(.draft or .prerelease | not) | .tag_name'`, and `latest/` is `gh api "repos/$GH_REPO/releases/latest" --jq .tag_name`. Tags are on `release`, so its worktrees check out tags, not `main`.
  - The `github-pages` environment must allow `v*` tags (already in R-DC7's stop point): a `release` event runs on the tag's ref.
  - `docs/contribute/release.md` (M6c Task 21) takes over README "Releasing" (R-RL15), and `releases/unreleased.md` is renamed in the bump PR. M6c may add `docs/releases/<tag>.md` as a refusal to the server's `repo.sh` (`release_checks`).
- **M6t (the e2e refactor).** Nothing: `internal/release` is not under `internal/e2e`. `ci.yml` gains three small edits (Tasks 9 and 10) that M6t's renames do not touch.
- **M7 (the cut-over).** Merging PR #53 opens Tasks 16 to 18. After it, `rebuild` can be deleted only once Task 16 Step 2 is merged in the console.

---

## Open questions for the controller

Each has the default the plan is written on, and what the default costs if it is wrong.

- **Q0. The trial has not run.** *Default:* it is Task 1, and every GitHub behaviour is treated as unproven until then. *Cost if wrong:* none for the real repositories; a refuted item changes the tasks named in "The trial" before they are dispatched, which can cost one more review of those tasks.
- **Q1. When is the console's `v2.0.0` promoted?** *Default:* as soon as the server's re-pin is green on `rebuild` (Task 15), without waiting for the server's own release. Until then the console's Latest is `v1.1.0`, the v1 console. *Cost if wrong:* if a defect of the pair is found later, the console needs `v2.0.1` and the server re-pins, which is the normal path anyway. Waiting instead leaves `/releases/latest` on v1 for as long as M7 takes.
- **Q2. Does the server's `v2.0.0` wait for M7?** *Default:* yes: it needs PR #53 merged, and `REBUILD_PLAN.md` merges it after the soak. *Cost if wrong:* if the user wants the candidate to be what is soaked, #53 merges first and Tasks 16 and 17 run before the soak; the plan's tasks do not change, only their date.
- **Q3. The platform list.** *Default:* everything that compiles (R-RL7's table), including targets nobody is known to run. *Cost if wrong:* each unwanted platform is one line of `platforms.txt` and about 7 MB per release; the 37 archives are about 260 MB plus the two transcoder bundles.
- **Q4. The tag is on `release`'s merge commit, not on `main`** (R-RL2). *Default:* accepted, as D1 accepts the merge commit. *Cost if wrong:* see R-RL2.
- **Q5. Who clicks Merge on a release pull request?** *Default:* the user (D1 names the Merge button); the controller opens the pull request and may run `gh pr merge --merge` only on the user's word each time. *Cost if wrong:* one more message per release.
- **Q6. The scratch repository afterwards.** *Default:* it is left as it is for the user to delete; the trial does not delete it (that needs a token scope the plan does not ask for). *Cost if wrong:* one stray public repository.

---

## Resolutions

One line per finding of review round 1.

- **C1 (the plan file does not exist):** adopted. This file is the plan, committed on `m6r/plan`.
- **C2 (the trial facts do not exist; run the trial, then write the plan):** adopted in the order of the work, not in the order of the writing. The trial is Task 1, it runs before any other task and before anything touches the real repositories, and every choice that rests on a GitHub behaviour names its trial item and carries its fallback ("The trial"). The plan itself could not wait for the facts: writing it was this step, and running the trial was not. No decision of the user is contradicted.
