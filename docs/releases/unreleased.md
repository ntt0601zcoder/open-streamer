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

### Changed

- [`GET /api/v1/config`](../reference/api.md#get-api-v1-config) shows each user's password hash as `xxxxx`, as it shows the other secrets, a hash in a comment included. A `PUT` that sends `xxxxx` back keeps the stored hash of the user with the same name. For a new or a renamed user it is refused with `422 invalid_config`, which names `users[i].password`. A log line, an error or an event that quoted a hash from a mistyped config shows `xxxxx` too. See [`users.password`](../reference/config.md#users.password). A client that adds or renames a user through `PUT /api/v1/config` must send a password hash for that user. One that copied hashes out of `GET /api/v1/config`, as a backup for example, must read the config file instead.

### Added

- Playback policies: the config's new `policies` section holds named rules on addresses, countries, user agents, referring sites and tokens. A stream or a template names one in its new `playback_policy` key, which a stream inherits from its template as the other units. See [`policies`](../reference/config.md#policies) and [`streams.playback_policy`](../reference/config.md#streams.playback_policy).
- The policy routes: [`GET /api/v1/policies`](../reference/api.md#get-api-v1-policies), and `GET`, `PUT` and `DELETE` of [`/api/v1/policies/{code}`](../reference/api.md#put-api-v1-policies-code). A response shows a policy's `token_secret` as `xxxxx`, and a `PUT` that sends `xxxxx` back keeps the stored secret. A policy that a stream or a template names is refused removal with `409 policy_in_use`.
- [`openstreamer sign-token -policy CODE`](../reference/cli.md#openstreamer-sign-token) signs a policy's play token with the policy's own `token_secret`, in the token format of Open Streamer v1, so v1's external minters keep working.
- The play gate enforces a stream's playback policy on every output: its rules first, then the token check, where `require_token` accepts a server play token or a token of the policy, and `play_auth` still accepts only a server token. A refusal counts in [`openstreamer_play_refused_total`](../reference/metrics.md#play-sessions-and-tokens) with the new reason `policy` (or `missing`, `invalid` or `expired` for `require_token`), and in the new `openstreamer_policy_refused_total{policy,reason}`. HTTP-TS, RTMP, RTSP and SRT sessions that a policy edit no longer admits end with the new reason `policy`. A session's record gains `token_kind`, `server` or `policy`, and `authorized` is true for either kind.
- [`GET /api/v1/policies/{code}/status`](../reference/api.md#get-api-v1-policies-code-status) lists the streams (configured and runtime) and the templates that use a policy, and its refusals by reason. The play gate takes the user agent from HTTP's `User-Agent` header, RTSP's `User-Agent` request header and RTMP's connect `flashVer`, and the Referer from HTTP only; neither is logged or kept.
- The opt-in event [`session.refused`](../reference/events.md#session-events) reports each refused play request, rate-limited apart from the other session events. The new `openstreamer_sessions_refused_events_suppressed_total` counts the ones its limit left out.
- A rendition takes a `width`, alone or with a `height`. With both, `resize_mode` pads, crops, stretches or fits the source's picture, by the aspect ratio a screen shows. See [Shape and rate](../concepts/transcoding.md#shape-and-rate).
- A rendition takes a `framerate`: a rate below the source's drops pictures evenly, and no picture is ever duplicated. See [Lower the framerate](../how-to/transcode.md#lower-the-framerate).
- `transcode.video.keyframe_interval_sec` gives every rendition of a ladder a keyframe at the same times, every 1 to 10 seconds, whatever the source's keyframes and the renditions' framerates. See [Keyframes and alignment](../concepts/transcoding.md#keyframes-and-alignment).
- The keys of a rendition `codec`, `width`, `resize_mode`, `framerate`, `profile` and `level`, the encoders `x265` and `svtav1`, and the block `transcode.video` with `deinterlace` and `keyframe_interval_sec`, which a stream inherits from its template as the other units. A ladder that sends AV1 to an output that cannot carry it is refused with a 422 that names the output. See [`streams.transcode.renditions.codec`](../reference/config.md#streams.transcode.renditions.codec) and the entries after it.
- The server asks its transcoder at start which encoders it has, and refuses a rendition whose software encoder is missing, in place of a transcoder that fails at every start. See [the transcoder's process](../concepts/transcoding.md#the-process).

### Fixed

- The DASH manifest of a stream whose segments are longer than 2 seconds, such as one with rare keyframes, now suggests a delay of three of its longest listed segment, and says that six of them stay available. Both counted segments of 2 seconds before, so at 10 second segments a player was sent past the last segment and stalled. DVR's rolling DASH suggests the same delay. Streams with 2 second segments keep their manifest.
- The release archives now carry the licence notice of every library built into the bundled FFmpeg (`LICENSE-libraries/`), including the code vendored in them and the Rust crates of rav1e and librsvg with Rust's standard library. Since v2.0.0 they carried only FFmpeg's own licence.

## Upgrade guide

- The server now checks the `preset` of an `x264` rendition when it reads the config, and refuses one that libx264 does not know. Such a rendition was accepted before, and its transcoder failed at every start. [`streams.transcode.renditions.preset`](../reference/config.md#streams.transcode.renditions.preset) lists the presets.
