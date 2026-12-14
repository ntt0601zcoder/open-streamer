---
title: Design history
description: Where the design records and the milestone plans are kept, and what each one holds.
type: concept
audience: [developers]
---

Open Streamer v2 is a new codebase, written from scratch to replace v1.
Its design is written down in the repository, beside this site but outside it: the rebuild plan, one plan for each milestone, and the review of v1's bugs that started the rebuild.
This site says what the code does at its version. The records say why, what was rejected, and what each decision costs if it is wrong.

None of the records is part of this site.
Package `docs` embeds only the site's sections, and never `REBUILD_PLAN.md`, `bug-review/` or `superpowers/`, which live in the same directory.
So this page links each record on GitHub, on the branch `rebuild`, where v2 is developed.

## The rebuild plan

[REBUILD_PLAN.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/REBUILD_PLAN.md) is the design record of v2.
Read it before you add a package. Its sections are:

1. **What v1 got wrong.** Five properties of v1's pipeline, R1 to R5, each with the defects it caused and the v2 rule that replaces it. One example is R2: v1 rewrote timestamps in several places, so v2 has one clock per stream. [Invariants](../concepts/invariants.md) lists those rules as the code keeps them today.
2. **Scope.** What v2.0 holds, and what it leaves out.
3. **Architecture.** One subsection for each part: the frame, the clock, the hub, the output kit, the transcoder, the control plane and the libraries.
4. **Codebase layout.** The directories and the rule for each. The [package list](../reference/packages.md) shows the layout as it is now.
5. **Milestones.** One row for each milestone, from M1 to the cutover, M7, with what it depends on and its exit criteria. Most rows from M4a to M6b link their plans, and most rows that are done name the tests that prove them. The section ends with the backlog and the minor findings each milestone deferred.
6. **Risks.**

The plan also records the decision behind the rebuild: v2 keeps no compatibility with v1's API, config, storage layout or internals.
v1's code stays on the branch `main` until pull request #53 merges v2 into it, after the release flow (M6r) and these docs (M6c) are in. M7 then soaks v2's first pre-release, `v2.0.0`, for 7 days with no finding of severity S1 or S2, before it is promoted.

## The milestone plans

Each milestone gets a plan of its own when it starts, in [`docs/superpowers/plans/`](https://github.com/ntt0601zcoder/open-streamer/tree/rebuild/docs/superpowers/plans).
A plan's file name starts with the date it was written, then the milestone, such as `2026-11-10-m1-media-core.md`.

A milestone's plan holds:

- **The goal**, the architecture and the specification it follows, at its top.
- **Global constraints**, which every task of the milestone keeps, and the **review focus**, what its reviewers check first.
- **Rulings**, the decisions the milestone makes. The later plans give them a section of their own. A ruling's ID is `R-`, a letter code and a number, such as R-D4, the M5a ruling on how the config file is loaded, written and reloaded. A ruling states the decision, and often what it rejects and its cost if it is wrong.
- **Tasks**, each with its files, its tests and its steps.

A code comment that cites a ruling, such as `R-D4` or `R-TP14`, points into one of these plans.
The rebuild plan repeats the main rulings in its own sections, so search both.

| Milestone | Plan |
|---|---|
| M1, the media core | [2026-11-10-m1-media-core.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-10-m1-media-core.md) |
| M2a, TS inputs and failover | [2026-11-12-m2a-ts-inputs-failover.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-12-m2a-ts-inputs-failover.md) |
| M2b, RTMP | [2026-11-16-m2b-rtmp.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-16-m2b-rtmp.md) |
| M2c, RTSP | [2026-11-17-m2c-rtsp.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-17-m2c-rtsp.md) |
| M3a, HLS and DASH | [2026-11-11-m3a-hls-dash.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-11-m3a-hls-dash.md) |
| M3b1, the RTMP output | [2026-11-17-m3b1-rtmp-out.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-17-m3b1-rtmp-out.md) |
| M3b2, the RTSP output | [2026-11-22-m3b2-rtsp-out.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-22-m3b2-rtsp-out.md) |
| M3b3, the SRT output | [2026-11-23-m3b3-srt-out-m3-done.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-23-m3b3-srt-out-m3-done.md) |
| M4a, the transcoder core | [2026-11-24-m4a-transcoder-core.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-24-m4a-transcoder-core.md) |
| M4b, the ABR outputs | [2026-11-25-m4b-abr-outputs.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-25-m4b-abr-outputs.md) |
| M4c, NVENC, watermarks and thumbnails | [2026-11-25-m4c-picture-features.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-25-m4c-picture-features.md) |
| M5a, the control-plane core | [2026-11-26-m5a-control-plane-core.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-26-m5a-control-plane-core.md) |
| M5b1, live edits and assets | [2026-11-26-m5b1-live-edits-assets.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-26-m5b1-live-edits-assets.md) |
| M5b2, the audio language | [2026-11-26-m5b2-audio-language.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-26-m5b2-audio-language.md) |
| M5c1, TLS | [2026-11-26-m5c1-tls.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-26-m5c1-tls.md) |
| M5c2a, secrets | [2026-11-27-m5c2-secrets-srtp.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-27-m5c2-secrets-srtp.md) |
| M5c2b, SRTP | [2026-11-27-m5c2b-srtp.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-27-m5c2b-srtp.md) |
| M5d, the input options | [2026-11-29-m5d-input-options.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-29-m5d-input-options.md) |
| M6, how it is split | [2026-11-29-m6-split.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-29-m6-split.md) |
| M6, the rulings across its parts | [2026-11-29-m6-cross-rulings.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-29-m6-cross-rulings.md) |
| M6.1, the VOD library | [2026-11-29-m6-1-vod.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-29-m6-1-vod.md) |
| M6.2, DVR and timeshift | [2026-11-29-m6-2-dvr.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-29-m6-2-dvr.md) |
| M6.3, webhooks | [2026-11-29-m6-3-webhooks.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-29-m6-3-webhooks.md) |
| M6.4, sessions and tokens | [2026-11-29-m6-4-sessions.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-11-29-m6-4-sessions.md) |
| M6.5, templates and auto-publish | [2026-12-01-m6-5-templates-autopublish.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-12-01-m6-5-templates-autopublish.md) |
| M6b, the console | [2026-12-07-m6b-console.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-12-07-m6b-console.md) |
| M6c, this documentation site | [2026-12-07-m6c-docs.md](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/superpowers/plans/2026-12-07-m6c-docs.md) |

The cross rulings bind every part of M6, and each has an ID such as X13.
X13 is the template inheritance that [Inheritance](../reference/inheritance.md) describes, and that [Add a stream field](add-a-stream-field.md) asks you to extend.

## The bug review

[`docs/bug-review/`](https://github.com/ntt0601zcoder/open-streamer/blob/rebuild/docs/bug-review/README.md) is the review of v1's code that led to the rebuild.
Nine reviewers wrote 210 reports, which its README merges into 175 distinct defects and sorts by severity.
Each defect is a suspicion from reading the code: none was built, run or reproduced.
Each has a file of its own, named for its area and number, such as `core-01-streammainbufferists-transcoder-blackout.md`.
The review is written in Vietnamese.

The first section of the rebuild plan traces those defects to their five causes.
So a v2 rule that seems strict often answers a family of v1 defects that the review lists.

## How to read the records

The records are history, and later records change earlier ones.
A plan says what was decided when it was written, and a later plan, or a row of the rebuild plan, may revise it.
When a record and the code disagree, the code is what runs, and this site follows the code.

To find why a piece of code is as it is, start from the ruling its comment cites, then read that ruling's row in its plan.
