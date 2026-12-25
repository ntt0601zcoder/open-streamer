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

- The Go module path is `github.com/ntt0601zcoder/open-streamer/v2`. Without the major version at its end, Go refused every release of version 2, and pkg.go.dev still showed version 1.

## Upgrade guide

A server needs nothing.
Go code that imports a package under `pkg/` writes `github.com/ntt0601zcoder/open-streamer/v2/pkg/` in its imports.
