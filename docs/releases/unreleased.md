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

- The server now checks the `preset` of an `x264` rendition when it reads the config, and refuses one that libx264 does not know. Such a rendition was accepted before, and its transcoder failed at every start. [`streams.transcode.renditions.preset`](../reference/config.md#streams.transcode.renditions.preset) lists the presets.
