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

### Added

- Playback policies: the config's new `policies` section holds named rules on addresses, countries, user agents, referring sites and tokens. A stream or a template names one in its new `playback_policy` key, which a stream inherits from its template as the other units. See [`policies`](../reference/config.md#policies) and [`streams.playback_policy`](../reference/config.md#streams.playback_policy).

## Upgrade guide

Nothing to do yet.
