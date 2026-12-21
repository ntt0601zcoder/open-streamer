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
- The policy routes: [`GET /api/v1/policies`](../reference/api.md#get-api-v1-policies), and `GET`, `PUT` and `DELETE` of [`/api/v1/policies/{code}`](../reference/api.md#put-api-v1-policies-code). A response shows a policy's `token_secret` as `xxxxx`, and a `PUT` that sends `xxxxx` back keeps the stored secret. A policy that a stream or a template names is refused removal with `409 policy_in_use`.
- [`openstreamer sign-token -policy CODE`](../reference/cli.md#openstreamer-sign-token) signs a policy's play token with the policy's own `token_secret`, in the token format of Open Streamer v1, so v1's external minters keep working.

## Upgrade guide

Nothing to do yet.
