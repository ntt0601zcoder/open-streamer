---
title: Outputs
description: Every output and its URLs.
type: reference
audience: [users, operators]
---

An output is a way a stream leaves the server: a player reads it, or the server pushes it on.
A stream turns each output on in its `outputs` block, and an output that the block does not name is off.
This page has one entry for each output, with the addresses it plays at.
[Play a stream](../how-to/play-a-stream.md) plays each of them, and the [config reference](config.md#streams.outputs.hls) lists the keys.

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  hls: true
  dash: true
  rtmp: true
```

## Where each output plays

| Output | Listener | Address of the stream `<stream>` |
|---|---|---|
| [`hls`](#hls) | `server.http.listen`, `server.http.tls_listen` | `/live/<stream>/hls/index.m3u8` and `/live/<stream>/cmaf/master.m3u8` |
| [`dash`](#dash) | `server.http.listen`, `server.http.tls_listen` | `/live/<stream>/cmaf/index.mpd` |
| [`httpts`](#httpts) | `server.http.listen`, `server.http.tls_listen` | `/live/<stream>/stream.ts` |
| [`rtmp`](#rtmp) | `server.rtmp.listen`, `server.rtmp.tls_listen` | `rtmp://media.example.net:1935/<app>/<stream>` |
| [`rtsp`](#rtsp) | `server.rtsp.listen`, `server.rtsp.tls_listen` | `rtsp://media.example.net:554/<app>/<stream>` |
| [`srt`](#srt) | `server.srt.listen` | `srt://media.example.net:9999?streamid=<app>/<stream>` |
| [`push`](#push) | None: the server connects to the target. | The target's own. |

The examples of this page use a server at `media.example.net` with these listeners: HTTP on port 8080, RTMP on 1935, RTSP on 554 and SRT on 9999.
Only the HTTP listener has a default address, `:8080`. A server without a `listen` for RTMP, RTSP or SRT has no such listener.
`<app>` is the `app` of the listener's section of the config, and `live` by default.

## The names a stream plays under

A stream plays under its name: `<stream>` in the addresses of this page is `<name>`.

A stream with a ladder of renditions plays under one more name for each rendition, `<name>_<label>`, where `<label>` is the rendition's `label`.

| Name | Over HLS and DASH | Over the other outputs |
|---|---|---|
| `<name>` | The adaptive presentation: every rendition, for the player to choose from. | The first rendition of the ladder. |
| `<name>_<label>` | That one rendition. | That one rendition. |

Every name plays on every output that is on. So `/live/<name>_<label>/hls/index.m3u8` and `rtmp://media.example.net:1935/<app>/<name>_<label>` play one rendition.
[Transcode](../how-to/transcode.md) builds a ladder.

A runtime stream plays under its own name, at the same addresses.

## The codecs each output carries

A rendition's `codec` is H.264, H.265 or AV1. Not every output carries every codec:

| Output | H.264 | H.265 | AV1 |
|---|---|---|---|
| [`hls`](#hls), the fragmented MP4 form (`cmaf/`) | Yes | Yes, as `hvc1` | Yes, as `av01` |
| [`hls`](#hls), the MPEG-TS form (`hls/`) | Yes | Yes. Safari and hls.js do not play it. | No: the rendition is left out. |
| [`dash`](#dash) | Yes | Yes, as `hvc1` | Yes, as `av01` |
| [Recordings](#recordings) | Yes | Yes | Yes |
| [`httpts`](#httpts), [`srt`](#srt) | Yes | Yes | No |
| [`rtmp`](#rtmp), [`push`](#push) | Yes | Yes, over Enhanced RTMP | Yes, over Enhanced RTMP |
| [`rtsp`](#rtsp) | Yes | Yes | No |

One rule covers every output:

- A codec that an output carries in none of its forms is refused when the stream is written. A ladder with an AV1 rendition and `httpts`, `srt` or `rtsp` on gets 422, which names the output and the codec.
- A form of an output that cannot carry a rendition leaves that rendition out. The `hls` output has one switch for two forms, and its MPEG-TS form cannot carry AV1. So `/live/<name>/hls/index.m3u8` lists only the renditions it carries, and under the name of an AV1 rendition, `/live/<name>_<label>/hls/` answers 404. `/live/<name>/cmaf/master.m3u8` lists every rendition. A presentation in which no rendition can go out over MPEG-TS answers 404 under `hls/`.
- A codec that shows only while the stream runs, as with an input that copies an AV1 rendition of another stream, cannot be refused when the stream is written. Each output then leaves out a track it cannot carry, and each session of `httpts`, `srt` or `rtsp` logs one warning that names the output, the stream and the codec.

The playlists of the renditions the server encodes carry `EXT-X-INDEPENDENT-SEGMENTS` whatever their codec, since every segment starts with a picture that needs no picture before it. The playlists of a stream that is not transcoded, or that has a `copy` rendition, carry it only for H.264, and only while every segment they list starts with an IDR picture. A source with open groups of pictures starts most segments on a recovery point instead. The first pictures of such a segment need the segment before it, so the playlists do not carry the tag.
[Codecs and outputs](../concepts/transcoding.md#codecs-and-outputs) explains the rule, and [Play a stream](../how-to/play-a-stream.md#play-h.265-and-av1) gives the address for each player.

## Outputs over HTTP

The media listener serves these three outputs, at `server.http.listen` and, over HTTPS, at `server.http.tls_listen`.
Every answer that holds a file of a stream allows any origin, so a player in a page of another site can read it.
A name that no running stream plays under gets 404, and so does a file of an output that is off.

### `hls`

HLS, in two forms. One switch turns both on.

| Address | What it is |
|---|---|
| `/live/<stream>/hls/index.m3u8` | HLS with MPEG-TS segments. |
| `/live/<stream>/cmaf/master.m3u8` | HLS with fragmented MP4 segments, which the `dash` output shares. |

- A segment ends at the first keyframe at least [`live.segment_sec`](config.md#streams.live.segment_sec) after its start, 2 seconds by default. A playlist lists the last [`live.window_segments`](config.md#streams.live.window_segments), 6 by default. It lists more where those last less than three times its `EXT-X-TARGETDURATION`, and for a while after an edit of `segment_sec`, so that no player misses a segment.
- `EXT-X-TARGETDURATION` is `segment_sec`, or the longest segment listed when that is longer. It falls again only after an edit to shorter segments, once the playlist lists none from before it.
- A segment that left the playlist stays served for its own length and that of the longest playlist that listed it, so a slow player can finish it.
- A playlist answers 404 until it has a first segment to list.
- Under the name of a stream with a ladder, `/live/<stream>/hls/index.m3u8` is a multivariant playlist over the renditions. Under any other name it is a media playlist.
- A playlist names its segments by addresses relative to its own. A player needs only the address of the playlist.

### `dash`

DASH, at `/live/<stream>/cmaf/index.mpd`. Its segments are the fragmented MP4 segments that the `hls` output also lists.
The manifest answers 404 until it has a first segment to list.
It asks a player to stay three segments behind the live edge, and says that `live.window_segments` stay available. Both count segments of the longest one it lists, and of `live.segment_sec` at least. The delay is at most what its last six listed segments last together, but never under three times `live.segment_sec`, even when the manifest lists less.
It asks a player to read it again every `live.segment_sec`.

[Set the segment length and the window](../how-to/set-the-segment-length.md) shows what the two keys do to the delay, the stability and the memory.

### `httpts`

One endless MPEG-TS response, at `/live/<stream>/stream.ts`. It answers `GET` and `HEAD`.
The response starts once the server has buffered one second of the stream.
The [player limits](config.md#sessions.max_players_per_stream) cover it only when a key sets them: a `GET` over one gets 503 with a `Retry-After`.

## Outputs on the shared listeners

Each of these three outputs plays on a listener that every stream shares.
The server refuses a stream that turns one of them on while the output's listeners are off.
The [player limits](config.md#sessions.max_players_per_stream) bound the players of all three.

### `rtmp`

RTMP, at `rtmp://media.example.net:1935/<app>/<stream>`. `<app>` is `server.rtmp.app`.
With `server.rtmp.tls_listen`, the same path plays over RTMPS, as in `rtmps://media.example.net:1936/<app>/<stream>`.
A player that asks for a name before its stream has media is told that there is no such stream.

One address, or one IPv6 `/64`, may have 32 connections that neither play nor publish yet, and one listener 512. A wall of players that opens at once needs one for each picture, and an encoder one for each stream it pushes.
One connection more is answered with `NetConnection.Connect.Rejected` and the text `too many connections, try again later`. Over RTMPS it is closed without an answer.

### `rtsp`

RTSP, at `rtsp://media.example.net:554/<app>/<stream>`. `<app>` is `server.rtsp.app`.
With `server.rtsp.tls_listen`, the same path plays over RTSPS, as in `rtsps://media.example.net:322/<app>/<stream>`.

RTP is interleaved on the RTSP connection. With `server.rtsp.udp`, a player may also ask for RTP over UDP.
An unknown name, another app and a stream that has no media yet all get 404.

One address, or one IPv6 `/64`, may have 32 connections that do not play yet, and one listener 512. A wall of players that opens at once needs one for each picture.
One connection more is answered with 503 and a `Retry-After` of 10 seconds. Over RTSPS it is closed without an answer.

### `srt`

MPEG-TS over SRT. A player calls the listener and names the stream in its stream ID, in one of two forms:

- the path alone, as in `srt://media.example.net:9999?streamid=<app>/<stream>`;
- the access-control form, `#!::r=<app>/<stream>`, which may also hold `m=request`.

`<app>` is `server.srt.app`. The server reads a stream ID as it arrives, and never percent-decodes it.
SRT has no TLS. A stream with `srt_passphrase` encrypts its SRT output, and a player must give the same value: [Protect SRT with a passphrase](../how-to/protect-srt-with-a-passphrase.md).
The server rejects a call for an unknown name, and one for a stream that has no media yet.

### `push`

The server publishes the stream to another server. `push` is a list of at most 8 targets, each with a `url`: an `rtmp://`, `rtmps://` or `rtmps+insecure://` address whose path holds an app and a stream key.

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  push:
    - url: rtmp://relay.example.net/live/<name>
```

- A push sends what plays under `<name>` over RTMP: the stream, or the first rendition of its ladder.
- A push connects once the stream has media. After a failure it connects again, first after 1 second, then after waits that double up to 30 seconds.
- A push needs no listener of the server, and asks for no play token.
- A target with `disabled: true` stays in the list and is not connected to. `name` is a name for people, which the status shows.

[`streams.outputs.push.url`](config.md#streams.outputs.push.url) lists the rules of a target, and [Push to another server](../how-to/push-to-another-server.md) sets one up.

## Play tokens

With `play_auth: true`, every output of the stream asks each player for a play token, under every name the stream plays under.
The token goes in the query of the address the player opens, as the key `token`:

| Output | Address with a token |
|---|---|
| `hls` | `/live/<stream>/hls/index.m3u8?token=<token>` |
| `dash` | `/live/<stream>/cmaf/index.mpd?token=<token>` |
| `httpts` | `/live/<stream>/stream.ts?token=<token>` |
| `rtmp` | `rtmp://media.example.net:1935/<app>/<stream>?token=<token>` |
| `rtsp` | `rtsp://media.example.net:554/<app>/<stream>?token=<token>` |
| `srt` | `srt://media.example.net:9999?streamid=<app>/<stream>?token=<token>` |

- Over HLS and DASH, the player needs the token on the first address only. The server writes it into every address of the playlists and the manifest it answers with.
- Over SRT, the stream ID holds the path, a `?` and the token. In the access-control form the token follows the path too: `#!::m=request,r=<app>/<stream>?token=<token>`.
- A player without a valid token gets 403 over HTTP and RTSP, and is rejected over SRT. Over RTMP it is told that there is no such stream.

`play_auth` needs `sessions.token_secret`. It does not cover a push, or a `copy://` input of another stream.
[Require play tokens](../how-to/require-play-tokens.md) turns it on and mints tokens.
A stream's [playback policy](../how-to/restrict-playback-with-policies.md) can ask for a token too, in the same place, and restrict its viewers by address, country, user agent and website.

## Recordings

A stream with `dvr.retention_hours`, on a server with `dvr.dir`, also plays its recording, on the media listener:

| Address | What it is |
|---|---|
| `/dvr/<stream>/index.m3u8` | The recording over HLS. It needs the `hls` output. |
| `/dvr/<stream>/index.mpd` | The recording over DASH. It needs the `dash` output. |

Both offer the renditions that the stream recorded, which [`dvr.renditions`](config.md#streams.dvr.renditions) chooses, and the audio.

Without a query, each plays the last 30 minutes up to now. The query moves that window, in whole seconds:

| Key | Values | Meaning |
|---|---|---|
| `delay` | 0 to 31536000 | How far behind now the window ends. |
| `window` | 1 to 7200 | How far back the window reaches. The default is 1800. |
| `from` | A Unix time | The start of a fixed range, in place of `delay` and `window`. |
| `dur` | 1 to 21600 | The length of the range that starts at `from`. |

A stream with `play_auth` asks for the token here too.
[Record and play back](../how-to/record-and-play-back.md) turns recording on and plays it.

## Routes of the media listener

The media listener has three routes, shown here as their patterns: a word in braces stands for one path segment.

| Pattern | Serves |
|---|---|
| `/live/{stream}/stream.ts` | The `httpts` output. |
| `/live/{stream}/{dir}/{file}` | The files of the `hls` and `dash` outputs. `{dir}` is `hls` or `cmaf`. |
| `/dvr/{stream}/{file}` | The files of a recording. |

Any other path of the listener gets 404. The API, the console and this documentation are on the API listeners, never on this one.
