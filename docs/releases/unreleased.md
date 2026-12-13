---
title: Unreleased
description: The changes since the last release, and how to upgrade to them.
type: release
version: unreleased
---

These are the notes of the next release, v2.0.0, the first release of Open Streamer v2.
The pull request that bumps the version renames this page after the release's tag and dates it, as [Make a release](../contribute/release.md) describes.

## Highlights

- **A new codebase.** Open Streamer v2 is written from scratch, and it is not an upgrade of v1. Nothing of v1's config, API, storage or console carries over: the [upgrade guide](#from-v1) maps each of them.
- **One media path for every stream.** Every input becomes frames with 90 kHz timestamps, set by one clock for each stream. Each frame carries its epoch, so every output sees a switch of input or a jump of the timestamps. [Architecture](../concepts/architecture.md) follows a frame through the server.
- **Players that fall behind lose nothing but their own frames.** A hub never waits for a reader. A slow reader skips to the next keyframe and resumes on a whole group of pictures, and no other player notices.
- **Every protocol in one pure Go binary.** `openstreamer` reads RTMP, RTSP, SRT, UDP, HLS, HTTP-TS and VOD files, and serves HLS, DASH, HTTP-TS, RTMP, RTSP and SRT, with no cgo.
- **Transcoding in a separate process.** `ostranscoder` decodes once and encodes a ladder of renditions in software or on NVENC, served as one adaptive presentation. A crash in the FFmpeg libraries ends the transcoder and never the server.
- **One config file.** Server settings, users, streams and templates live in one YAML file that the API, a reload and your editor all change the same way. An edit restarts only what it changes.
- **Secure by default.** The API needs a login, secrets are write-only, every listener but SRT's takes TLS, and play and publish tokens guard the streams that need them.
- **The console and these docs ship inside the server,** at `/console/` and `/docs/` on the API listener, so they need nothing but the server.

## Changes

### Added

#### Inputs

- RTMP and RTMPS, pushed to the server's listener or pulled from a source.
- RTSP and RTSPS pulls over TCP or UDP, with Basic and Digest logins, and SRTP when the SDP carries an SDES key.
- SRT as a caller or a listener, MPEG-TS over UDP unicast and multicast, alone or inside RTP, and HTTP-TS.
- HLS pulls of MPEG-TS or fragmented MP4 segments, with a separate audio playlist.
- Files of a VOD mount, MP4, MOV, M4V or MPEG-TS, always played in a loop.
- `copy://`, which reads another stream of the server, and `publish://`, which reads the stream's own publisher.
- Up to 8 inputs for each stream, with failover in order of priority and a return to the first input once it works again.
- The input options `program`, `pids`, `headers` and `timeout_sec`.

[Inputs](../reference/inputs.md) lists every scheme and its options.

#### Outputs

- HLS with MPEG-TS or fMP4 segments, DASH, and HTTP-TS on the media listener, under `/live/`.
- RTMP, RTSP and SRT play on shared listeners, and RTMP push to another server.
- An SRT passphrase for each stream, and SRTP for RTSPS.
- One name for each rendition of a ladder beside the stream's own, adaptive name.

[Outputs](../reference/outputs.md) gives the address of each output.

#### Transcoding

- A ladder of H.264 renditions from libx264, or from NVENC chosen for each rendition, with a fallback to libx264 that `no_fallback` turns off.
- AAC audio encoded or copied, and a copy of the video for a rendition that needs no encoding.
- A watermark of text or of an image, drawn on every rendition and changed while the stream runs.
- Thumbnails, from transcoded streams and from streams that pass their video through.
- The asset library of images and fonts for the watermark, over the API.

[Transcoding](../concepts/transcoding.md) explains the transcoder.

#### Control

- One YAML config file, read strictly, rewritten atomically, and reloaded on SIGHUP or over the API.
- Live edits: an edit of a stream's outputs, inputs, watermark or audio language reaches the running stream without a rebuild.
- The REST API under `/api/v1/` on its own listener, with Basic auth and the roles viewer, editor and token, a whole-config editor, an OpenAPI document and a feed of events.
- Templates that streams inherit from, and runtime streams that a publisher creates under a template's prefix.
- The audio language, written into the HLS playlists and the DASH manifest.

[Configuration](../concepts/configuration.md) explains the file, and [API](../reference/api.md) lists every route.

#### Security

- TLS for the media listener, the API, RTMP and RTSP, from one certificate that the server reads again without a restart.
- Secrets that no response, log or metric shows: a response holds the mask `xxxxx`, and writing the mask back keeps the stored secret.
- Signed, expiring play tokens on every output, and publish tokens for every publishing protocol.
- Play and publish sessions, which the API lists and kicks.

[Security model](../concepts/security-model.md) explains what the server trusts.

#### Recording, files and events

- DVR: a stream records its live HLS (fMP4) and DASH output and plays it back under `/dvr/`, as a rolling window or a fixed range.
- A VOD library of named mounts, with an API to list, upload and delete their files.
- Webhooks to HTTP targets and to files, with batches and retries.

[Events](../reference/events.md) lists every event.

#### Operations

- Prometheus metrics at `/metrics`, JSON or text logs that hold no secret, and profiling on the API listener.
- The embedded console at `/console/`, and `osconsole` to serve it on its own.
- This documentation site at `/docs/`, built into the binary.
- `openstreamer hash-password`, which hashes a user's password, and `openstreamer sign-token`, which signs a token offline.
- Releases cut by a merge into the `release` branch, as pre-releases with an archive for each platform and `SHA256SUMS`.

### Changed

Everything changed from v1: the binaries, the config, the API, the events and the console.
The [upgrade guide](#from-v1) maps each of them to v2.

### Removed

These parts of v1 have no place in v2:

- the `mixer://` input, the S3 input, and the data streams of an MPEG-TS input, such as SCTE-35, teletext and KLV;
- the playback policies, which play tokens replace;
- the storage drivers, which one config file replaces;
- an input as a bare path or a `file://` URL, which a VOD mount replaces;
- an input's `params`: a secret of the query goes in the URL, and the server masks it there;
- the Swagger UI, which the OpenAPI document and the [API reference](../reference/api.md) replace.

### Fixed

v2 answers five families of defects that v1's pipeline had:

- **Empty or black outputs.** v1's hub carried two kinds of data that each consumer handled apart. v2's hub carries frames only.
- **Drift and an offset between audio and video.** v1 rewrote timestamps in several places, at millisecond precision. v2 sets them once, in one clock for each stream.
- **Outputs that missed a failover.** v1 signalled a new session once, on a channel that could drop it. v2 marks every frame with its epoch.
- **Broken groups of pictures.** v1 dropped single packets for a slow reader. v2 skips that reader to the next keyframe.
- **B-frames handled differently on each output.** v1 parsed MPEG-TS in several places. v2 has one demuxer and one muxer.

[Invariants](../concepts/invariants.md) lists the rules that keep these fixed.

## Upgrade guide

### From v1

v2 is not compatible with v1.
It reads none of v1's files, and no client of v1's API works with it unchanged.
You move a server by writing its v2 config by hand, from the settings of the v1 server.

#### The binaries

| v1 | v2 |
|---|---|
| `open-streamer`, the server | `openstreamer` |
| `open-streamer-transcoder` | `ostranscoder`, with its FFmpeg libraries beside it |
| `open-streamer hashpw` | `openstreamer hash-password`, which reads the password from its input |

#### The config

v1 kept a few settings in environment variables or a small file, and the rest in a store that its API edited.
v2 reads one YAML file, named by `-config`, and the API edits that file.
[Configuration](../concepts/configuration.md) explains it, and [Config file](../reference/config.md) lists every key.

| v1 | v2 |
|---|---|
| The storage driver and its directory | None: the config file holds everything. |
| One HTTP listener for the API and the media | `server.http.listen` for the media, and `server.api.listen`, `127.0.0.1:8081` by default, for the API. |
| The RTMP, RTSP and SRT listeners' host and port | `server.rtmp.listen`, `server.rtsp.listen` and `server.srt.listen`, each one address. |
| The API's users, with a bcrypt hash and the role `read` or `write` | `users`, with a PBKDF2 hash from `openstreamer hash-password` and the role `viewer`, `editor` or `token`. |
| Auth off unless turned on | Always on. The file needs at least one editor. |
| A stream's `code` | `name`, which also names the stream in every URL. Display names, descriptions and tags have no field. |
| A stream's `disabled` | `disabled`, which keeps the stream in the file and does not run it. |
| An input's `priority` | The order of `inputs`: the first is preferred. |
| `insecure_tls` on an input | The schemes `rtmps+insecure://` and `rtsps+insecure://`. An `https://` input always checks the certificate. |
| `protocols` | `outputs`, where `mpegts` is now `httpts`. |
| `push` | `outputs.push`. |
| `transcoder` and `watermark` | `transcode`, which holds the `renditions`, the `audio` and the `watermark`. |
| `thumbnail`, turned on by `enabled`, with a width, a height and a JPEG quality from 1 to 31 | `thumbnail`, on only when `interval_sec` is above 0, with a `height` and a JPEG `quality` from 1 to 100. The width keeps the source's aspect ratio. |
| `dvr` | `dvr.retention_hours` on the stream, and the directory in the top-level `dvr.dir`. |
| A stream key | A `publish://` input and a publish token. |
| A playback policy | `outputs.play_auth`, with `sessions.token_secret`. |
| Templates, hooks and watermark files managed over the API | `templates` and `webhooks` in the config file, and images and fonts in `server.assets_dir`. |
| VOD libraries managed over the API | `vod` mounts in the config file. The API still lists, uploads and deletes their files. |

#### The API

Every route of v2 is under `/api/v1/`, on the API listener, and needs a login.
v1 served its management routes at the root of its HTTP listener, beside the media.
The documents that the routes take and answer differ too.
[API](../reference/api.md) lists every route, and [Use the API](../how-to/use-the-api.md) shows how to call it.

#### Events

v2 renames some events, drops others and adds new ones.
[v1 event names](../reference/events.md#v1-event-names) maps each v1 name to what v2 publishes.
A webhook body is v2's own JSON, so a receiver needs changes as well.

#### The console

v1's console does not work with v2, whose API differs.
v2's console is a new application, written against the v2 API.
Each server carries it at `/console/` on the API listener, and `osconsole` serves it on its own, as [The console](../concepts/console.md) explains.

#### Steps

1. Read the v1 server's settings, users, streams, templates, hooks and VOD libraries, and keep them as the record of what to move.
2. Install v2 as [Install](../getting-started/install.md) describes.
3. Hash a password for each user. v2 does not read v1's bcrypt hashes.

   ```sh
   openstreamer hash-password
   ```

4. Write the config file at `/etc/openstreamer/openstreamer.yaml`, with the tables above. [Write a first config](../getting-started/first-config.md) shows a whole file.
5. Stop the v1 server, then start v2 with that file, as [Run as a service](../how-to/run-as-a-service.md) describes:

   ```sh
   openstreamer -config /etc/openstreamer/openstreamer.yaml
   ```

6. Check that `GET /api/v1/config/status` lists no `load_errors`.
7. Point the players at the new addresses, the publishers at the new paths with their tokens, the webhook receivers at the new events, and the API clients at `/api/v1/`.

### From an earlier v2 development build

Three changes can stop a config that a development build ran.

- **A file input is a VOD input.** The server refuses a bare path such as `/srv/media/a.ts` and a `file://` URL as an input. At start such a stream stays `stopped`, with the reason in `load_errors`, and the API answers a write with 422. Add a mount over the file's directory and write the input on it:

  ```yaml fragment
  vod:
    - name: movies
      path: /srv/media
  streams:
    - name: slate
      inputs:
        - url: movies://a.ts
  ```

  The `loop` and `pace` queries are gone: a VOD input always loops, at real time. [Serve a VOD library](../how-to/serve-a-vod-library.md) adds mounts.
- **No path of the config may contain another.** A server whose `server.assets_dir` holds the config file or a TLS file no longer starts. It writes, for example, `server.assets_dir and server.tls.key_file: one contains the other (move the file out of the directory)`. Move the assets into a directory of their own, or move the file out of it.
- **A VOD mount may not be named `publish`.** `publish://` is an input now, so the server refuses a mount of that name, as it refuses a mount named after any input scheme. Rename the mount and its inputs.

Two changes keep a config running, but change what it does or shows.

- **`thumbnail: {}` is off.** The server makes a thumbnail only when `thumbnail.interval_sec` is above 0. Before, `thumbnail: {}` made one every 10 s. Set the interval to keep the thumbnails:

  ```yaml stream
  name: cam1
  inputs:
    - url: rtsp://camera.example.net/stream1
  thumbnail:
    interval_sec: 10
  ```

  The server still checks the other fields of a thumbnail that is off, and nothing rewrites the file for you.
- **The API leaves absent parts out.** `GET /api/v1/streams` and `GET /api/v1/streams/{name}` no longer write `"outputs": {}`, `"audio": {}` or `"inputs": []` for a part that the stream does not write. They now show an `"audio_language": ""` that the stream writes. Read a missing `outputs` as every output off, a missing `transcode.audio` as the default, and a missing `inputs` as the template's. `GET /api/v1/streams` also gains a `runtime` list beside `streams`.

Then upgrade as [Upgrade](../how-to/upgrade.md) describes.
