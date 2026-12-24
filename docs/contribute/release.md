---
title: Make a release
description: Release the server through the release branch, then promote it and publish its docs.
type: how-to
audience: [developers]
---

A release of the server is a merge of `main` into the protected branch `release`.
That merge's run checks the version, runs the whole CI, builds every platform, then makes the tag and a pre-release.
You try the pre-release and promote it, and the promotion publishes its docs on GitHub Pages.
No step makes a tag by hand.
The console's repository releases the same way, and its README says how.

Versions are `vMAJOR.MINOR.PATCH`, written in the file `VERSION` at the root of the repository.
A version shares `MAJOR.MINOR` with the console release that `internal/console/console.lock` pins, and PATCH numbers are independent.
There are no release candidates such as `-rc.1`: a bad candidate is withdrawn, and the fix is the next PATCH.

## Before you begin

- Write access to the repository, and the `gh` command signed in to it.
- The notes of the changes since the last release, in `docs/releases/unreleased.md`. [Write the docs](write-docs.md) shows how a page is written.
- When the release embeds a newer console: that console release's version, and the line of its site tarball in its `SHA256SUMS`. A new MINOR is cut in the console's repository first.
- About an hour and a half: the release run takes 45 to 70 minutes, and you try the pre-release before you promote it.

## Steps

### Bump the version

From a branch such as `bump-<version>`, open a pull request into `main` that does three things.

1. Edit the file `VERSION`. It holds one line, such as `v2.0.1`.
2. Rename the notes after the version, and start a new page for the next changes:

   ```sh
   git mv docs/releases/unreleased.md docs/releases/<version>.md
   ```

   In the renamed page, replace the front matter, so that the title and `version` are the tag and the date is the day of the release:

   ```yaml other
   title: v2.0.1
   description: The changes in v2.0.1, and how to upgrade to it.
   type: release
   version: v2.0.1
   date: 2026-12-20
   ```

   Then delete the paragraph above `## Highlights`, which speaks of the next release and of this rename. A sentence about this release may take its place.

   Last, write a new `docs/releases/unreleased.md` for the changes to come:

   ```text
   ---
   title: Unreleased
   description: The changes since the last release, and how to upgrade to them.
   type: release
   version: unreleased
   ---

   These are the notes of the next release.
   The pull request that bumps the version renames this page after the release's tag and dates it, as [Make a release](../contribute/release.md) describes.

   ## Highlights

   None yet.

   ## Changes

   None yet.

   ## Upgrade guide

   Nothing to do yet.
   ```

   `TestReleasePages` checks both pages. It refuses a dated page whose title is not its version, whose description does not name its version, or that still holds the paragraph about the next release.
3. To embed a newer console, pin it in the same pull request:

   ```sh
   make console-sync VERSION=vA.B.C SHA256=<sha256>
   ```

   Here `VERSION=` is the console's version, and `<sha256>` is the line of its site tarball in the console release's `SHA256SUMS`. The console's release notes end with this command filled in. A console pre-release can be pinned, since its tag has its final form and its files are public.

   Then write the docs of that console, in the same pull request. The pages below describe the console that the lock pins:

   - `docs/how-to/use-the-console.md`: the table of pages with their roles, what each page does, and the console's version in the two examples.
   - `docs/concepts/console.md`: the version that this server embeds, with its link.
   - The renamed release notes: an entry under `## Highlights` or `### Changed` that names the embedded console and links its release notes.

   `TestConsolePagesMatchLock` fails while the two pages name another version than the lock. It cannot tell whether the table is right: open each page of the new console beside it.

Merge the pull request when CI passes.

The bump comes before anything else.
The release run, the check `release-gate` and a rehearsal all refuse a version whose page `docs/releases/<version>.md` is missing.
`release-gate` also refuses a `VERSION` whose `MAJOR.MINOR` is not the console lock's.

> **Note:** From this merge until the promotion, the version menus of the `dev` docs and of the new build list the new version.
> Its link answers 404 until the promotion publishes that version's docs.

### Open the release pull request

Open a pull request from `main` into `release`, titled `Release vX.Y.Z`.
Its check `release-gate` must be green: until it is, `release` refuses the merge.
Never click "Update branch" on it, since that merges `release` into `main`.

### Merge it

Merge the pull request with "Create a merge commit", the only method that `release` allows, and keep the message that the Merge button offers.
Work on `main` can go on meanwhile: the release is cut from the merge commit, whatever is merged into `main` during the run.

About 45 to 70 minutes later, the Releases page shows `vX.Y.Z` as a pre-release, with 37 archives and `SHA256SUMS`.
The run first runs the whole CI except `coverage`, then builds every platform.
The notes name the embedded console, what each archive holds, the FFmpeg build and what was tested.
The pre-release is public from that moment, but Latest has not moved.
The tag is on the merge commit on `release`, not on `main`.

### Try it and promote it

Try the pre-release with the console that it embeds.

To release it, promote the console first if its release is still a pre-release, then the server:

1. Open the release in the Releases page, and click Edit.
2. Clear "Set as a pre-release", and tick "Set as the latest release".
3. Click Update.

Nothing is rebuilt: the tag, the files and their SHA-256 sums stay the same.
The promotion starts the workflow `Promoted`, which has two jobs:

- `check` runs `scripts/release/promoted.sh`, which reads the release and writes nothing. It proves that the release is promoted and, when it is the highest promoted version, that Latest names it.
- `docs` then builds the docs of every promoted release and of the development branch, and publishes them on GitHub Pages. When this release is Latest, `latest/` moves to it.

No workflow promotes or edits a release: the promotion is yours.
A pre-release is never published as docs.

## Check it worked

Check that the release is promoted, and that the `Promoted` run is green:

```sh
gh release view <version> --json isPrerelease,isDraft --jq '"\(.isPrerelease) \(.isDraft)"'
gh run list --workflow promoted.yml --branch <version> --limit 1 --json status,conclusion --jq '.[0] | .status + " " + .conclusion'
```

The first command prints `false false`: the release is neither a pre-release nor a draft. The second one prints `completed success`.
It reads the run that the promotion started, which GitHub files under the tag. A run that you dispatched by hand is filed under the default branch instead: look for it in Actions → Promoted.

Then check that the release's docs are published, and that a download matches its sum, in the directory that holds both:

```sh
curl -s -o /dev/null -w '%{http_code}\n' https://ntt0601zcoder.github.io/open-streamer/<version>/
sha256sum -c --ignore-missing SHA256SUMS
```

The first command prints `200`. The second one, `sha256sum -c --ignore-missing SHA256SUMS`, prints `OK` after the name of each archive in the directory.

## Troubleshooting

Every refusal of the release scripts is a line `release: …` in the failed job's log.

| Situation | What happens, and what to do |
|---|---|
| `release-gate` is red on the pull request | Nothing is on `release`. Its line says why, such as `the version is not vMAJOR.MINOR.PATCH`, `the pull request's source is not this repository's main`, `vX.Y.Z is already tagged: bump the version on main`, `vX.Y.Z is not above vA.B.C, the highest version tagged`, `console.lock does not pin a release` or `console.lock pins vA.B.C, which does not share MAJOR.MINOR with vX.Y.Z`. Fix it on `main`, and the pull request updates itself. |
| `plan` or `release-gate` refuses with `docs/releases/vX.Y.Z.md is missing: rename docs/releases/unreleased.md in the bump pull request` | Nothing is tagged. Rename the notes in a pull request into `main`, as the first step says, then open the release pull request again. A merge that the run refused stays on `release` untagged, and the next merge releases. |
| `ci` fails on a flake | Use "Re-run failed jobs": it runs the same commit, and no tag exists yet. |
| `ci` fails on a real defect | Fix it on `main`, open a new pull request from `main` into `release`, and merge it. The number is used again, since nothing was published. |
| The upload fails half way | `publish` ends with `GitHub refused the release`, with a status other than 403 or 404, or none: it failed while creating the release. A draft is left, and no tag. Use "Re-run failed jobs": `publish` deletes the draft and creates the release again. If it ends with `a draft of vX.Y.Z could not be deleted: nothing is published`, re-run it again. |
| `publish` ends with `GitHub refused the release (HTTP nnn): nothing is published`, where nnn is 403 or 404 | See [GitHub refused the release](#github-refused-the-release) below. |
| A re-run after the release is public | "Re-run all jobs": `plan` answers `vX.Y.Z is already tagged at this commit: nothing to do`, `ci` and `build` are skipped, and `publish` finds the public release, prints `vX.Y.Z is already public: nothing to do` and writes nothing. A re-run of `publish` alone does the same. |
| `main` moves on during the run | Nothing happens: the release is cut from the merge commit on `release`. |
| Two merges close together | The second run waits for the first. The first stops at `publish` with `release has moved on from this commit: nothing is published`, and the second publishes. |
| A wrong branch, a squash or a direct commit lands on `release` | `plan` refuses, with `the head of release is not a merge commit of main: merge the pull request with "Create a merge commit"`, `the merged branch is not main` or `release holds content that main does not`, and nothing is tagged. See [Reset the release branch](#reset-the-release-branch) below. |
| A `v*` tag was pushed by hand | See [A tag pushed by hand](#a-tag-pushed-by-hand) below. |
| A file is missing after publication | It cannot happen silently: `build` and `publish` both compare the files with the expected list first. If it happens, [build the candidate again](#build-a-candidate-again). |
| A candidate is bad | Before its promotion, [build it again](#build-a-candidate-again) with the fix, under the same number. After it, release the next PATCH. |
| The server is promoted before the console | Nothing prevents it. Promote the console. |
| Latest did not move on promotion | Edit the release, and tick "Set as the latest release". `Promoted` retries for about 25 seconds, then fails with `vX.Y.Z is promoted but Latest is vA.B.C: edit the release, tick "Set as the latest release", then run this again`. In place of `vA.B.C` it names the tag that Latest names, `none` or `another tag`. Run it again from Actions → Promoted → Run workflow, with the tag. |
| The promotion started no `Promoted` run | Run it from Actions → Promoted → Run workflow, with the tag. |
| A hotfix | Fix it on `main`, bump the PATCH, and release. What is half done on `main` ships with it, or is reverted first. |
| An old release run is re-run while a newer run waits | The re-run takes the waiting place, and the newer run is cancelled. Do not re-run an old release run while another one is queued. If it happened, use "Re-run all jobs" on the cancelled run once no release run is going. |
| The merge commit's message holds `[skip ci]`, `[ci skip]`, `[no ci]`, `[skip actions]` or `[actions skip]` | GitHub starts no release run, so nothing is published and nothing can be re-run. Keep the message that the Merge button offers. The cure is the next merge into `release`: a new commit on `main`, then a new release pull request. |
| The last commit message on `main` holds one of those markers | `release-gate` does not run, and a required check that never reports blocks the merge. Push a new commit with an ordinary message to `main`, and keep ordinary commit messages on `main` too. |
| The `docs` job of `Promoted` fails | See [A failed docs deploy](#a-failed-docs-deploy) below. |

`Promoted` fails with `release: vX.Y.Z is not promoted: it is still a pre-release or a draft` when it runs before the promotion.
Given a tag that has no release, or whose release is still a draft (the workflow's token is read-only and sees no drafts), it fails with `release: vX.Y.Z has no release`.

Do not draft a release by hand in the Releases page for a version that you mean to release.
The release run deletes every draft of its tag right before it publishes, and a draft published by hand in that second can be deleted with it.
Edit the notes after publication instead.

### GitHub refused the release

When `publish` ends with `release: GitHub refused the release (HTTP nnn): nothing is published`, and nnn is 403 or 404, GitHub refused the release run's own token.
It does that only for a commit that no branch reaches, and every merge commit of `release` is on `release`, so it is not expected.
Nothing was published, no tag was made, and the number is free.
Use "Re-run failed jobs" once. If GitHub refuses it again, stop and report it with the run's link.
Another status, or none, is a failure while creating: see the row "The upload fails half way" in the table above.

Look at the Releases page before you re-run.
If `vX.Y.Z` is there as a pre-release, `gh` failed after GitHub published it, and the message is wrong.
"Re-run failed jobs" then ends green with `vX.Y.Z is already public: nothing to do`.
If a newer merge has moved `release` on, the re-run stops at `release has moved on` instead, and the Releases page is what counts.

### A run that fails with tagged at this commit but has no release

The whole line is `release: vX.Y.Z is tagged at this commit but has no release: it was withdrawn or tagged by hand; release the next PATCH`.
The commit carries the version's tag but no public release: a withdrawn candidate, or a tag pushed by hand onto the head of `release`.
Nothing is published, and while the tag stays, no re-run publishes it.
Bump `VERSION` on `main` and release the next PATCH, or [build the candidate again](#build-a-candidate-again).

### Build a candidate again

A candidate that was never promoted can be built again under its own number, with the fix in it.
A promoted version never can: its fix is the next PATCH.

1. Merge the fix into `main`. `VERSION` stays, and the fix goes into the notes that exist, `docs/releases/vX.Y.Z.md`, with a new date. When `VERSION` has moved on already, put it back.
2. Delete the release, with Delete in the Releases page or with `gh release delete vX.Y.Z --yes`. Its files are gone for good.
3. Delete the tag. The ruleset "release tags" refuses that, so disable it for this one deletion, and enable it again at once. While it is off, nothing protects any other `v*` tag:

   ```sh
   git push origin --delete refs/tags/vX.Y.Z
   git tag -d vX.Y.Z
   ```

4. Open the pull request from `main` into `release` and merge it, as for any release. Before the tag is gone, `release-gate` refuses with `vX.Y.Z is already tagged: bump the version on main`: then run it again.

The new files have other checksums than the old ones.
Tell whoever installed the first build to install the second one, and build a soak's data directory again.
For the console, copy the new checksum into the server with `make console-sync`.

This works because the repositories do not use GitHub's immutable releases. Leave them off, in Settings under Releases: while they are on, the number of a deleted release can never be used again.

### Withdraw a candidate

1. Delete the release, with Delete in the Releases page or with `gh release delete vX.Y.Z --yes`. Keep the tag.
2. In the pull request that fixes it on `main`, move the candidate's notes back into `docs/releases/unreleased.md`, and remove `docs/releases/vX.Y.Z.md`.
3. Release the next PATCH. Its bump renames the notes again.

This gives the candidate up for good. The notes move back so that no later build's version menu lists a version whose docs Pages never built.
Keep the tag, and never pass `--cleanup-tag`: the ruleset "release tags" refuses the tag's deletion, so that call deletes the release and then fails.
A later re-run of the candidate's release run fails in `publish` with `tagged at this commit but has no release`.

### Reset the release branch

After a wrong branch, a squash or a direct commit lands on `release`, every later merge fails too, with `release holds content that main does not`, until you reset `release`:

1. Disable the ruleset "release branch".
2. Force-push `release` back to the last tagged merge commit. Before the first release through this flow, that is `3543c62`, the commit the branch starts at.
3. Enable the ruleset again.

A reset to a tagged commit starts a run that ends green with `nothing to do`. A reset to `3543c62` starts none.

### A tag pushed by hand

> **Caution:** Never push a `v*` tag by hand. The release run makes the tag, and nothing on GitHub refuses a tag pushed by hand.
> Before any `git push --tags`, compare `git tag -l 'v*'` with `git ls-remote --tags origin`.

What a tag pushed by hand does depends on its commit:

- **Onto a v1 commit,** which is any commit of `main` before v2 was merged into it, and `3543c62`. v1's release workflow, which that commit carries, publishes a v1 build as a full release and as Latest, with none of these checks. Cancel that run at once. If it published, delete the release and release the next PATCH.
- **Onto the head of `release`.** `plan` answers `nothing to do`, and `publish` fails with `tagged at this commit but has no release`.
- **Anywhere else.** `plan` refuses that number for ever, with `vX.Y.Z is already tagged: bump the version on main`.

In the last two cases, delete the stray tag on GitHub, and use "Re-run all jobs", or bump past the number.
To delete it, disable the ruleset "release tags" for that one deletion, then enable it again.
A run that was going while the tag was deleted fails with `vX.Y.Z was tagged when the run began and is not now: re-run all jobs`: do that.

### A failed docs deploy

Start a new run with a dispatch, with the release's tag:

```sh
gh workflow run promoted.yml -f tag=<version>
```

Actions → Promoted → Run workflow, with the tag, does the same.

Never use "Re-run failed jobs" on a docs deploy.
The deploy then finds the first attempt's artifact too, and fails with `Multiple artifacts named "github-pages" were unexpectedly found`.

To publish the `dev` docs alone, dispatch the docs workflow on the branch that `DOCS_DEV_BRANCH` in `.github/workflows/docs.yml` names, `main`:

```sh
gh workflow run docs.yml --ref main
```

Actions → Docs → Run workflow, on `main`, does the same.

A `docs` job that ends `cancelled` was replaced by a later docs run, from a push to the development branch.
That run builds every promoted release too, so it publishes the same site.
Once it is green, open the release's docs, and dispatch only when the page is missing or that run failed.

A deploy that fails with `Tag "vX.Y.Z" is not allowed to deploy to github-pages due to environment protection rules.` needs a setting.
Add the deployment policy for the tags `v*` to the `github-pages` environment, in the repository's settings, then dispatch.

## Rehearse a release

Actions → Release → Run workflow is a rehearsal, which publishes nothing.
`plan` checks the version, the console lock and the release notes. `ci` and `build` run as in a release, and `rehearse` says, with a read-only token, what a real run would do.

The rehearsal refuses a version whose page `docs/releases/<version>.md` is missing, as a release does.
So rehearse a version after its bump has merged into `main`:

```sh
gh workflow run release.yml --ref main
```

To rehearse a bump before it merges, run the rehearsal from the branch of its pull request, which holds the renamed notes, such as `bump-<version>`:

```sh
gh workflow run release.yml --ref bump-<version>
```

A dispatch runs the workflow and the scripts of the branch it names.

## What each archive holds

A release has 37 archives and `SHA256SUMS`, one archive for each line of `scripts/release/platforms.txt`.
Each is named after the version and the platform, such as `open-streamer-vX.Y.Z-linux-amd64.tar.gz`, or `.zip` on Windows.
Each holds one directory of the same name, with these entries:

| Entry | What it is |
|---|---|
| `openstreamer` | The server, `openstreamer.exe` on Windows. |
| `openstreamer.example.yaml` | The documented example config. |
| `LICENSE` | Open Streamer's own licence. |
| `LICENSE-go/` | The licences of Go and of every Go module in the archive's programs, the vendored `gosrt` included. [`osci notices`](../reference/cli.md#osci-notices) collects them, and the build fails when a module has none. |
| `LICENSE-console/` | The licences that the embedded console ships in its site. |

Go's `linux/arm` is named `linux-armv6`: it is built for ARMv6, and runs on ARMv7 and 32-bit ARMv8 too.

| Platform | Also in the archive | Tested in CI |
|---|---|---|
| `linux-amd64` | The transcoder that the job `transcoder-amd64` built: `ostranscoder`, the FFmpeg libraries in `lib/`, FFmpeg's licence in `LICENSE-ffmpeg/`, the notices of the libraries built into it in `LICENSE-libraries/`, and `LICENSE-dejavu`. It needs glibc 2.39 or later, and `openstreamer` finds it beside itself with no setting. | The whole suite with the race detector, the peers, the transcoder's own tests and the console's smoke test. The release's `openstreamer` runs once with `-version`, and the archive's `ostranscoder` runs from the unpacked archive. |
| `linux-arm64` | The same, as `transcoder-arm64` built it. | The transcoder's tests natively, and the end-to-end tests of `transcode-e2e-arm64` with the real transcoder. The rest of the suite is not run on arm64, and the release's `openstreamer` is cross-compiled and not run. |
| Every other platform | Nothing. Without the transcoder, a stream with renditions or thumbnails cannot run there, and a passthrough stream can. | Compiled on every pull request, by the job `vet`, and in the release run. Never run. |

The peers of the `linux-amd64` tests are ffmpeg 6.1 and 8, VLC 3, GStreamer 1.24 and MediaMTX.

### Changing the FFmpeg archive

`LICENSE-libraries/` comes from `third_party/ffmpeg-notices/`, which describes one archive for each architecture.
A new pin in `scripts/ffmpeg-dev.sh` makes those lists out of date, and `scripts/bundle-ostranscoder.sh` fails, in CI too, until the notices are done again:

1. Draft both lists. `derive` prints a list with no licences and an empty `encoders:` line. Keep its `# derived` line, a digest of the archive and of every entry but its licence: most libraries leave no trace in the archive that a check could find, and the digest fails the build when an entry is lost. `derive` runs the recipe of the FFmpeg build and needs the network:

   ```sh
   bash scripts/ffmpeg-notices.sh derive amd64
   bash scripts/ffmpeg-notices.sh derive arm64
   ```

2. Fill in the licence of each library as its source states it at the commit of the list, and the `encoders:` line with what this prints for each architecture:

   ```sh
   p=$(sh scripts/ffmpeg-dev.sh amd64)
   LC_ALL=C tr '\0' '\n' < "$p/lib/libavcodec.so.62" | grep -x -E 'libx264|libx265|libsvtav1' | sort -u
   ```

3. Add a folder of notices for every new library. For every library whose commit changed, read its licence files again and update its folder.
4. Collect again the notices of the code vendored in those libraries, and of the Rust crates of rav1e and librsvg. Do the same for Rust's standard library, which both hold: its version is that of the toolchain that built the archive, and it can change when neither library does. `third_party/ffmpeg-notices/TOOLS` says how, with which tool, and how to find the toolchain's commit in the libraries.
5. Check both lists against the recipe. It names each entry that differs, and gives the `# derived` line of a list whose entries are right:

   ```sh
   bash scripts/ffmpeg-notices.sh derive --verify amd64 third_party/ffmpeg-notices/linux64.list
   bash scripts/ffmpeg-notices.sh derive --verify arm64 third_party/ffmpeg-notices/linuxarm64.list
   ```

6. Run `make ostranscoder`. It checks that each list is as `derive` printed it, and that no library of the list lacks its notice, nor any Rust crate or standard library whose path is in the archive. It also checks that the built transcoder has every encoder of the `encoders:` line. CI does the same for the other architecture.

## What the workflows do

`.github/workflows/release.yml`, the workflow Release, runs on every push to `release`.
Its runs go one at a time: a running release is never cancelled, a later run waits, and a still newer one takes the waiting one's place.

| Job | What it does |
|---|---|
| `plan` | Runs `scripts/release/plan.sh` on the merge commit, and refuses in seconds a release that must not be cut. When the commit already carries the version's tag, it answers `nothing to do`, and `ci` and `build` are skipped. |
| `ci` | Runs every job of `ci.yml` on the merge commit but `coverage`, which passed in the pull request into `main`. |
| `build` | Runs `scripts/release/build.sh`, which makes the archives, `SHA256SUMS` and the notes, with a read-only token. It builds `openstreamer` for every platform, stamped with the bare version, and packs the two `ostranscoder` bundles that `ci` built and tested in this run, as they are. |
| `publish` | The one job that may write. It runs `scripts/release/publish.sh`, which checks again what can have changed since `plan`, then creates the tag and the pre-release with one `gh release create`. When `plan` answered `nothing to do`, it only checks that the tag has a public release, and fails when it has none. |

`.github/workflows/release-gate.yml` runs its job `release-gate`, which is `plan.sh --pr`, on every pull request into `release`, on the pull request's test merge commit.
A pull request into `release` runs it alone, and never `ci.yml`, which runs on pull requests into `main`.

`.github/workflows/promoted.yml`, the workflow Promoted, runs its jobs `check` and `docs` when a release is promoted, or by hand with a tag.
`.github/workflows/docs.yml` builds the docs: `docs` calls it with the tag, and a push to the development branch runs it for `dev`.

By policy no job edits, promotes or deletes a published release.
`publish` deletes only the drafts of its own tag, right before it creates the release.

## Development builds

A development build is never mistaken for a release.
`make openstreamer` stamps the version from `VERSION` with `-dev+` and the first 12 hex digits of the commit, such as `v2.0.1-dev+0123456789ab`.
It adds `.dirty` when the work tree differs from the commit, and writes `-dev+unknown` outside a git checkout of this repository.
A plain `go build` prints `dev`.
`openstreamer -version` prints the version.

## The release scripts

`make test-release` runs the tests of the release scripts, `scripts/release/*.test.sh`, and of the bundle's checks, of the licence notices and of the encoders, `scripts/ffmpeg-notices.test.sh`.
`make test` runs them too, in `internal/release`, with the workflows' shape tests.

`lib.sh`, `plan.sh`, `publish.sh`, `fake-gh.sh` and `testlib.sh` under `scripts/release/` are the console repository's, byte for byte.
A change to them is made there first, with `shared.sha256`, and then copied here.
`shared.test.sh` checks the copies on every pull request.

## See also

- [Release notes](../releases/_index.md) holds the notes of each release.
- [Upgrade](../how-to/upgrade.md) moves a server to a new release.
- [Testing and CI](testing-and-ci.md) describes the jobs of `ci.yml`.
