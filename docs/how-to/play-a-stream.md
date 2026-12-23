---
title: Play a stream
description: Play a stream over HLS, DASH, HTTP-TS, RTMP, RTSP or SRT.
type: how-to
audience: [users]
---

A stream plays at one address for each output it has on.
This guide builds those addresses and plays them with `ffplay` and with VLC. It also plays a stream in a browser through the console, picks the address of an H.265 or AV1 rendition, and adds a play token to an address.
[Outputs](../reference/outputs.md) lists every address and what each one serves.

## Before you begin

- A stream that runs, with the output you want on. [Pull a stream](pull-a-stream.md) makes one. The examples use a stream named `cam1`.
- The host of the server and the ports of its listeners. The examples use `media.example.net`, with HTTP on port 8080, RTMP on 1935, RTSP on 554 and SRT on 9999.
- A player: `ffplay`, which comes with FFmpeg, or VLC.
- For the status and for a token: `curl`, a user of the API, and the address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Build the address

Each output that the stream has on gives one address. For `cam1`:

| Output | Address |
|---|---|
| `hls`, with MPEG-TS segments | `http://media.example.net:8080/live/cam1/hls/index.m3u8` |
| `hls`, with fragmented MP4 segments | `http://media.example.net:8080/live/cam1/cmaf/master.m3u8` |
| `dash` | `http://media.example.net:8080/live/cam1/cmaf/index.mpd` |
| `httpts` | `http://media.example.net:8080/live/cam1/stream.ts` |
| `rtmp` | `rtmp://media.example.net:1935/live/cam1` |
| `rtsp` | `rtsp://media.example.net:554/live/cam1` |
| `srt` | `srt://media.example.net:9999?streamid=live/cam1` |

`live` in the last three addresses is the app of the listener, which is `live` unless the config sets another.
A rendition of a stream with a ladder plays at the same addresses under the name `<name>_<label>`, such as `cam1_720p`.

The status of the stream says which outputs are on, in `outputs`:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status
```

### Play with ffplay

Give `ffplay` the address:

```sh
ffplay http://media.example.net:8080/live/cam1/hls/index.m3u8
```

Every address of the table plays the same way. Two of them need more care:

```sh
ffplay -rtsp_transport tcp rtsp://media.example.net:554/live/cam1
ffplay 'srt://media.example.net:9999?streamid=live/cam1'
```

- Over RTSP, `-rtsp_transport tcp` asks for the media on the RTSP connection. Without it `ffplay` asks for UDP first, which the server offers only with `server.rtsp.udp`. The server answers `461 Unsupported Transport`, and `ffplay` then asks again over TCP.
- An SRT address holds a `?`, so quote it for the shell.

`ffprobe` reads an address without a window, and prints the tracks it finds:

```sh
ffprobe http://media.example.net:8080/live/cam1/stream.ts
```

### Play with VLC

Give VLC the address on its command line:

```sh
vlc http://media.example.net:8080/live/cam1/hls/index.m3u8
```

VLC 3 plays the HLS, DASH, HTTP-TS, RTMP and SRT addresses of the table this way.
The VLC 3 package of Ubuntu has no RTSP client. Play the RTSP address with `ffplay`.

### Play in a browser, through the console

A browser plays HLS and DASH through a player in a page. The console has one:

1. Open the address of the API listener in a browser, such as `http://127.0.0.1:8081/`, and sign in.
2. Open the stream.

The console plays the stream in the page over HLS, DASH or HTTP-TS, and lists the play addresses of the stream.
It builds those addresses from the host you opened and the ports of the media listeners. When players reach the media listeners through another host, replace the host before you hand an address out.
[Use the console](use-the-console.md) covers the console.

### Play H.265 and AV1

A rendition encoded as H.265 or AV1 does not play at every address. Give each player the address that carries its codec:

| Player | H.265 | AV1 |
|---|---|---|
| Safari, and other players of Apple's | `cmaf/master.m3u8` | `cmaf/master.m3u8`, on a device that decodes AV1 |
| A player in a page, such as hls.js or dash.js | `cmaf/master.m3u8` or `cmaf/index.mpd`, in a browser that decodes H.265 | `cmaf/master.m3u8` or `cmaf/index.mpd`, in a browser that decodes AV1 |
| `ffplay` | Any address | `cmaf/master.m3u8`, `cmaf/index.mpd` or the RTMP address |

- Safari and hls.js do not play H.265 from `hls/index.m3u8`, whose segments are MPEG-TS: give them `cmaf/master.m3u8`.
- `hls/index.m3u8` leaves the AV1 renditions out, and the server refuses `httpts`, `srt` and `rtsp` beside an AV1 rendition, so AV1 plays only from `cmaf/`, DASH and RTMP.
- Over RTMP, H.265 and AV1 go out as Enhanced RTMP, which `ffplay` reads from FFmpeg 6.1 on.

A browser says whether it decodes a rendition when a page asks `MediaSource.isTypeSupported` with the rendition's codecs. The status of the stream gives them for each rendition, in the `codecs` of `renditions`, as the `CODECS` of `cmaf/master.m3u8` does:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status
```

### Add a play token

A stream with `play_auth` refuses a player that brings no play token.
On the server's host, `openstreamer sign-token` mints a token for one stream from the config file:

```sh
TOKEN=$(openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream cam1 -ttl 1h)
```

The API mints one too, for a user with the editor or the token role. The token is valid for one hour unless the request asks for another time:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/streams/cam1/token
```

The answer holds the token in its `token` field, and no later answer shows it again.

Add the token to the query of the address, as the key `token`:

```sh
ffplay "http://media.example.net:8080/live/cam1/hls/index.m3u8?token=$TOKEN"
ffplay "rtmp://media.example.net:1935/live/cam1?token=$TOKEN"
ffplay -rtsp_transport tcp "rtsp://media.example.net:554/live/cam1?token=$TOKEN"
ffplay "srt://media.example.net:9999?streamid=live/cam1?token=$TOKEN"
```

- Over HLS and DASH, the first address is the only one that needs the token: the server writes it into the playlists it answers with.
- Over SRT, the token follows the name of the stream inside the stream ID, after a second `?`.
- A token of `cam1` plays every name of `cam1`, its renditions included, and no other stream.

[Require play tokens](require-play-tokens.md) turns `play_auth` on and covers tokens in full.

## Check it worked

`ffplay` and VLC open a window with the picture and play the sound. `ffprobe` lists a video and an audio track.

On the server, the status of the stream counts the players of each output, in `sessions`:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status
```

## Troubleshooting

**The player gets 404, or is told that the stream does not exist.** One of these holds:

- The name in the address is not the name of a stream that runs. Read the `state` in the status of the stream.
- The output of the address is off. Turn it on in the stream's `outputs`.
- The stream started a moment ago. A playlist answers 404 until its first segment is ready, a few seconds after the stream starts, or longer with a long `live.segment_sec`.

**The player gets 403 over HTTP or RTSP, or is rejected over SRT.** The stream has `play_auth`, and the address holds no valid token. An RTMP player is told that the stream does not exist in that case.

**An SRT player is rejected, and the stream has no `play_auth`.** Check that the stream ID is the app, a slash and the name of the stream, as in `live/cam1`. A stream with `srt_passphrase` also needs that value from the player: [Protect SRT with a passphrase](protect-srt-with-a-passphrase.md).

## See also

- [Outputs](../reference/outputs.md): every output and address.
- [Require play tokens](require-play-tokens.md): tokens, and who may mint them.
- [Record and play back](record-and-play-back.md): the addresses of a recording.
