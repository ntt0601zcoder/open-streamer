---
title: Unreleased
description: The changes since the last release, and how to upgrade to them.
type: release
version: unreleased
---

These are the notes of the next release.
The pull request that bumps the version renames this page after the release's tag and dates it, as [Make a release](../contribute/release.md) describes.

## Highlights

- **Sign in once to the API.** A client signs in with its name and password, and then sends a sign-in token as `Authorization: Bearer` in place of the password. The same mechanism serves a page on the server's own origin and a page on another, listed origin, with no cookie. [Sign-ins](../concepts/security-model.md#sign-ins) describes it.

## Changes

### Added

- [`POST /api/v1/login`](../reference/api.md#post-api-v1-login) opens a sign-in for the user whose name and password the request carries, of any role. The answer holds the sign-in token, when the sign-in ends, and what `GET /api/v1/me` answers that user.
- [`POST /api/v1/logout`](../reference/api.md#post-api-v1-logout) ends the sign-in of the token that calls it, and is safe to repeat.
- Every route of the API takes `Authorization: Bearer` with a sign-in token in place of Basic authentication, with the same role and the same `streams` list. Basic authentication works as before.
- A sign-in ends after 12 hours without a request, 7 days after it was opened, and at once when its user's password, role or `streams` list changes or the user is removed. A user has at most 16 sign-ins, and the server 256. None of these is a setting.
- The server keeps the sign-ins in memory only: a restart signs everybody out.
- A sign-in token is a credential of the API only. It never plays or publishes, and a play or a publish token is no credential of the API.
- [`openstreamer_api_sign_ins`](../reference/metrics.md#the-api) counts the live sign-ins, and `openstreamer_api_sign_in_refused_total` the requests refused for a token that is not valid.

### Changed

- A request that sends an `Authorization: Bearer` credential that is no valid sign-in token gets 401 with a `WWW-Authenticate: Bearer` header. Before, it got the `Basic` one, as a request without credentials still does.
- `POST /api/v1/streams/{name}/token` refuses an `id` that holds a sign-in token, with 400: a play or a publish token shows its `id` in clear.
- A user of the `token` role may call the login and the logout, besides the mint route and `GET /api/v1/me`.

The embedded console is v2.0.1, unchanged: it signs in with the password.

## Upgrade guide

Nothing to do: no config key is new, and every client that sends Basic authentication works as before.

A server on `server.api.cors.origins` needs no new entry for a page that sends a sign-in token: `Authorization` is always an allowed header, and `credentials` stays off.
