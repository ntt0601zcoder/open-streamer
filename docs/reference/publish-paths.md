---
title: Publish paths
description: The paths a publisher may use, per protocol.
type: reference
audience: [users, operators]
---

A publisher, such as an encoder, a camera, OBS or `ffmpeg`, sends a stream to the server's shared RTMP, SRT or RTSP listener.
Each protocol names what it publishes as a path, and the path decides which stream takes the publisher.
This page lists the two kinds of path, how a path becomes a stream name, and the address of each protocol.
[Publish to the server](../how-to/publish-to-the-server.md) walks through a publish.

## The path of each protocol

| Protocol | The path is |
|---|---|
| RTMP and RTMPS | The app and the stream key, joined by `/`. |
| SRT | The resource of the stream ID. |
| RTSP and RTSPS | The path of the `ANNOUNCE` request's URL. |

The server cuts the query off first: it carries the token, and takes no part in the match.
Over RTMP it also trims the slashes at either end of the app and of the stream key.
The path is then matched exactly, and upper and lower case differ.

## Two kinds of path

| Path | Reaches | Token |
|---|---|---|
| `<app>/<name>` | The stream `<name>` of the config. | Always. |
| `<prefix>/<seg>` | The stream `<prefix>-<seg>`, which the server makes when it does not exist. | The template's `publish_auth` decides for a runtime stream. A stream of the config always needs one. |

On RTMP, the exact path of a [listen input](inputs.md#rtmp), one with `?mode=listen`, is matched before both.
A path of neither kind is unknown, and the publish is refused.

### The app path

`<app>` is the protocol's whole app: `server.rtmp.app`, `server.srt.app` or `server.rtsp.app`, each `live` unless the config sets another.
An app may hold a `/` of its own.
`<name>` is the one segment after it.

The path reaches the stream `<name>` of the config when the stream is enabled and its inputs hold `publish://`, with its template filled in.
The publisher always needs a publish token of `<name>`, because the stream's name is public: it is in every address the stream plays at.

| The stream `<name>` | The publish |
|---|---|
| Of the config, enabled, and its inputs hold `publish://` | Goes to the stream, with a token. |
| Of the config, but disabled or without `publish://` | Refused as `taken`. |
| A runtime stream | Refused as `taken`. |
| No stream of that name | Refused as `unknown`. |

### The prefix path

`<prefix>` is a prefix of a template, from its `prefixes`, and `<seg>` is the one segment after it.
The name of the stream is the whole path with each `/` turned into `-`:

| Prefix | Path | Stream name |
|---|---|---|
| `cams` | `cams/cam1` | `cams-cam1` |
| `x/hd` | `x/hd/cam9` | `x-hd-cam9` |

The name must be a valid stream name, matching `^[a-z0-9][a-z0-9-]{0,62}$`. A path that makes no valid name, such as `cams/Cam1`, is unknown.

| The stream of that name | The publish |
|---|---|
| None | The server makes a runtime stream of the template, which takes the publisher. The template's `publish_auth` decides whether it needs a token. |
| A runtime stream of the same template | Goes to the stream. The template's `publish_auth` decides whether it needs a token. |
| A stream of the config whose `template` is the same template, enabled, whose inputs hold `publish://` | Goes to the stream, always with a token. |
| Any other stream | Refused as `taken`. |

A new runtime stream is refused as `limit` while its template has `max_streams` runtime streams, or while the config's streams and the runtime streams number 1000 together.
It is refused as `failed` when it cannot start.

## Prefix rules

A template has at most 8 prefixes. Each one follows these rules:

- It is 1 to 4 segments joined by `/`.
- A segment is 1 to 61 lower-case letters and digits, `a` to `z` and `0` to `9`. It holds no `-`.
- The whole prefix is at most 61 bytes.
- It does not overlap a prefix of any template: it is not equal to one, and neither one is the other's first segments. `cams` and `cams/hd` overlap. `cams` and `camsx` do not.
- It does not overlap the app of `server.rtmp.app`, `server.rtsp.app` or `server.srt.app`, so a path is never of both kinds.

Since a segment of a prefix holds no `-` and no two prefixes overlap, a stream name tells which prefix it came from.
So a publish token names its template too: a token of `private-cam1` cannot publish to `public/cam1`, whose stream is `public-cam1`.

## Address of each protocol

The addresses below publish to the prefix `cams` with the segment `cam1`, so to the stream `cams-cam1`.
They use a server at `media.example.net` whose listeners use these ports: RTMP 1935, RTMPS 1936, SRT 9999, RTSP 554 and RTSPS 322.
The app path is written the same way, as `live/<name>` in place of `cams/cam1`.

| Protocol | Listener | Address |
|---|---|---|
| RTMP | `server.rtmp.listen` | `rtmp://media.example.net:1935/cams/cam1?token=<token>` |
| RTMPS | `server.rtmp.tls_listen` | `rtmps://media.example.net:1936/cams/cam1?token=<token>` |
| SRT | `server.srt.listen` | `srt://media.example.net:9999?streamid=publish:cams/cam1?token=<token>` |
| RTSP | `server.rtsp.listen` | `rtsp://media.example.net:554/cams/cam1?token=<token>` |
| RTSPS | `server.rtsp.tls_listen` | `rtsps://media.example.net:322/cams/cam1?token=<token>` |

The token is the key `token` of the address's query, as for a player. A publish that needs no token leaves the query out.
A protocol whose listener is off takes no publisher.

### RTMP

- The query may follow the stream key or the app.
- In OBS, choose the service Custom, with the server `rtmp://media.example.net:1935/cams` and the stream key `cam1?token=<token>`.

### SRT

- A stream ID asks to publish in two forms: one that starts with `publish:`, as in the table, and the access-control form with `m=publish`, as in `#!::m=publish,r=cams/cam1?token=<token>`. Every other stream ID asks to play.
- The resource of the stream ID ends at its first `?`.
- Write the access-control form's `#` as it is, not as `%23`, and quote the address in a shell. `ffmpeg` 6.1 sends `%23` without decoding it, and the stream ID then names no stream.
- Publishing over SRT is not encrypted: a publish with a passphrase is refused, and counted as `encrypted`. The token travels in clear, as over plain RTMP and RTSP.
- `server.srt.latency_ms` applies to the publisher.

### RTSP

- The server takes `ANNOUNCE` with a session description, `SETUP` with `mode=record`, and `RECORD`.
- Over RTSP the media travels interleaved on the connection, or over UDP when `server.rtsp.udp` is set. Over RTSPS it travels interleaved only.
- A `SETUP` that asks for SRTP, or for UDP over RTSPS, gets `461`. `ffmpeg` then sets up TCP on its own, unless it was told `-rtsp_transport udp`.
- The server closes a publisher that sends nothing for 30 seconds.

## Refusals

A refusal says nothing of why:

| Protocol | Unknown path, or a taken name | Any other refusal |
|---|---|---|
| RTMP and RTMPS | `NetStream.Publish.BadName` | `NetStream.Publish.BadName`, the answer to an unknown key. |
| SRT | `REJ_RESOURCE` | `REJX_UNAUTHORIZED` (1401) for a refused token or a publisher held after a kick, `REJ_RESOURCE` otherwise. |
| RTSP and RTSPS | `404` at `ANNOUNCE` | `403` at `ANNOUNCE` |

The server counts each refusal once in `openstreamer_publish_refused_total`, by protocol and reason, and logs none of them.
[Metrics](metrics.md#publishing-and-runtime-streams) lists the reasons.
A `403` or a 1401 tells that the path exists, as a player's refusal tells that a stream exists.

Nothing logs a publish path, since it may be a stream key typed wrong. Once a path reaches a stream, only the stream's name is shown.

## Where a runtime stream plays

A runtime stream plays under its name at the addresses of any stream, such as `/live/cams-cam1/hls/index.m3u8` and `rtmp://media.example.net:1935/live/cams-cam1`.
[Outputs](outputs.md) lists them.

It lives in memory only: it is never written to the config file, and a restart forgets it.
It ends in four cases:

- 30 to 35 seconds after its publisher stopped sending, with no publisher waiting to come back;
- when an edit adds a stream of its name to the config, which then takes the publisher if it holds a token;
- when an edit removes its template, leaves the template without prefixes or without `publish://`, or makes the stream unable to run under it;
- when an edit leaves more than 1000 streams in all, the config's and the runtime ones together: the newest runtime streams end first.

An edit of its template reaches it as it reaches a stream of the config that names the template, as [Inheritance](inheritance.md#an-edit-of-a-template) says.
