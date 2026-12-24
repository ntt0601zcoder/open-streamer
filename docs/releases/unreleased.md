---
title: Unreleased
description: The changes since the last release, and how to upgrade to them.
type: release
version: unreleased
---

These are the notes of the next release.
The pull request that bumps the version renames this page after the release's tag and dates it, as [Make a release](../contribute/release.md) describes.

## Highlights

Nothing yet.

## Changes

- For developers: [`ossoak`](../reference/cli.md#ossoak) runs the [soak](../contribute/soak-plan.md) of a release and judges it. No archive holds it.

### Fixed

- A stream no longer runs further ahead of the clock at each switch of its input. An input that takes over hands over what it has buffered at once: a relay its last GOP, a `copy://` input the frames since the last keyframe, an HTTP origin its buffer. Since v2.0.0 the stream's time ran that much further ahead of real time at every switch, for as long as the stream ran. HLS and DASH list a segment only once its time has come, so they listed fewer segments after each switch. After about ten switches the playlists and the manifest answered 404, on and off, although the input was fine. The program date-times, the DASH periods and the times of a recording were ahead by as much, and a player on RTMP, RTSP, SRT or HTTP-TS got each backlog on top of what it held. Now a live input that takes over a stream that is more than a second ahead drops its own start instead, and begins at a later keyframe. So does the only input of a stream, when it is opened again after a failure. The players see the old input to its end and the new one right after it, with no overlap. There is a pause only when the stream is more than 4 seconds ahead and the new input's keyframes are more than 4 seconds apart: the stream then waits for the next one. A player on RTMP, RTSP, SRT or HTTP-TS that has buffered less than the stream is ahead can stop for a moment at such a switch. A stream that is not ahead keeps the new input's whole backlog, as before, and nothing changes for a stream that never switches. See [what a switch changes](../concepts/streams-and-failover.md#what-a-switch-changes).

## Upgrade guide

Nothing to do.
