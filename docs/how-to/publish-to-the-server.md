---
title: Publish to the server
description: Send a stream to the server over RTMP, SRT or RTSP.
type: how-to
audience: [users, operators]
---

An encoder, a camera, OBS or `ffmpeg` can push a stream to the server, on the same RTMP, SRT and RTSP listeners that players use.
A publisher reaches one of two things:

- a stream of the config whose inputs hold `publish://`, at `<app>/<name>`, always with a publish token;
- a template's prefix, at `<prefix>/<seg>`, which makes a runtime stream of the template, with a token when the template has `publish_auth`.

This guide sets up a stream that takes a publisher, signs a publish token, and publishes to it over each protocol.

## Before you begin

- A running server whose config has the listener of each protocol you publish over, and a `sessions.token_secret`. The examples use the listeners below, on a server at `media.example.net`.
- A shell on the server's host, with the `openstreamer` binary, to sign a token. Or a user of the editor role, to mint one through the API.
- `ffmpeg`, and `curl` and `jq` to check the result.

```yaml fragment
server:
  rtmp:
    listen: ":1935"
  rtsp:
    listen: ":554"
  srt:
    listen: ":9999"

sessions:
  token_secret: <token-secret>
```

Each `app` is `live` unless the config sets another. [Require play tokens](require-play-tokens.md#set-a-token-secret) makes a secret.

## Steps

### Add a stream that takes a publisher

Give the stream the input `publish://`. Here a file of the VOD library is a backup, which plays while nobody publishes:

```yaml stream
name: studio
inputs:
  - url: publish://
  - url: movies://slate.mp4
outputs:
  hls: true
```

- The URL is exactly `publish://`, in lower case, with nothing after it. A stream holds it at most once.
- It reads the publisher of the stream's name, whichever protocol it came on.
- It is an input like any other in the list. While nobody publishes, the next input runs. When a publisher sends again, the stream goes back to it once it has sent for 10 seconds, as [Fail over between inputs](fail-over-between-inputs.md) explains.

Apply the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

### Sign a publish token

A publish token is a play token's format with the action `publish` inside its signature: a play token never publishes, and a publish token never plays.
It is for one stream name. Sign one on the server's host:

```sh
TOKEN=$(openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream studio -ttl 720h -id cam1 -action publish)
```

Or mint one through the API, as an editor:

```sh
curl -s -u <user>:<password> -X POST -H 'X-Requested-By: curl' -d '{"action":"publish","ttl_sec":86400,"id":"cam1"}' http://127.0.0.1:8081/api/v1/streams/studio/token | jq -r .token
```

- A user of the token role cannot mint a publish token: it gets 403.
- Through the API, the name must be a stream of the config whose inputs hold `publish://`, or a name that a prefix of a template with `publish_auth` makes. Any other name gets 404.
- `sessions.max_token_ttl_sec` caps the lifetime of a token that the API mints, at most 24 hours. `sign-token` signs any lifetime.

> **Warning:** The token's expiry ends the publisher within 2 seconds, on every protocol. Give a camera a token that outlives its publishing.

Give each camera a token with its own ID, through `-id` or `id`.
After a rebuild of its stream, a camera whose connection broke may find its earlier self still waiting for the stream, for up to 15 seconds.
A reconnect whose token has the same ID replaces that earlier self at once, where another publisher is refused until it is gone.

### Publish over RTMP

```sh
ffmpeg -re -i camera.mp4 -c copy -f flv "rtmp://media.example.net:1935/live/studio?token=$TOKEN"
```

In OBS, choose the service Custom, with the server `rtmp://media.example.net:1935/live` and the stream key `studio?token=<token>`.
Over RTMPS, use the port of `server.rtmp.tls_listen` and the scheme `rtmps`.

### Publish over SRT

```sh
ffmpeg -re -i camera.ts -c copy -f mpegts "srt://media.example.net:9999?streamid=publish:live/studio?token=$TOKEN"
```

The stream ID asks to publish because it starts with `publish:`. The access-control form asks with `m=publish`:

```sh
ffmpeg -re -i camera.ts -c copy -f mpegts 'srt://media.example.net:9999?streamid=#!::m=publish,r=live/studio?token='"$TOKEN"
```

- Write the `#` as it is, and quote the address. `ffmpeg` 6.1 sends `%23` without decoding it, and the stream ID then names no stream.
- Publishing over SRT is not encrypted: a publisher with a passphrase is refused.

### Publish over RTSP

```sh
ffmpeg -re -i camera.mp4 -c copy -f rtsp -rtsp_transport tcp "rtsp://media.example.net:554/live/studio?token=$TOKEN"
```

- Over RTSPS, use the port of `server.rtsp.tls_listen` and the scheme `rtsps`. RTSPS takes interleaved TCP only.
- `ffmpeg` cannot copy the AAC audio of an MPEG-TS file into RTSP. Publish an MP4 file, or encode the audio.

### Publish under a template's prefix

A template with `prefixes` makes a runtime stream for each publisher under a prefix.
A publisher to `cams/cam1` makes the stream `cams-cam1`, and its token, when it needs one, is for that name:

```yaml fragment
templates:
  - name: cams
    prefixes: [cams]
    publish_auth: true
    max_streams: 50
    inputs:
      - url: publish://
    outputs:
      hls: true
```

```sh
TOKEN=$(openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream cams-cam1 -ttl 720h -id cam1 -action publish)
ffmpeg -re -i camera.mp4 -c copy -f flv "rtmp://media.example.net:1935/cams/cam1?token=$TOKEN"
```

`publish_auth` is off by default.

> **Caution:** A template with `prefixes` and without `publish_auth` lets anyone who reaches the RTMP, SRT or RTSP listener publish under its prefixes. Each new name starts a runtime stream with the template's ladder, outputs and recording, up to `max_streams` at once. Turn `publish_auth` on for every listener that an untrusted network reaches.

On such an open template a token is optional. A token that verifies binds the publisher as it does on a route that needs one: its ID shows in the session, and its expiry ends the publisher.
Turning `publish_auth` on ends every publisher of the template's runtime streams that holds no token, so hand out tokens first and turn it on second.

[Publish paths](../reference/publish-paths.md) has every rule of the paths, the names and the prefixes.
[Publish to a template](../tutorials/auto-publish.md) builds a template step by step.

## Check it worked

1. Read the stream's status while `ffmpeg` publishes:

   ```sh
   curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/studio/status | jq '{state, active_input}'
   ```

   `state` is `"running"`, and `active_input` is `0`: the publisher, the stream's first input.
2. List the publish sessions of the stream:

   ```sh
   curl -s -u <user>:<password> 'http://127.0.0.1:8081/api/v1/sessions?direction=publish&stream=studio' | jq '.sessions[] | {output, remote, authorized, token_id}'
   ```

   The publisher's session has its protocol as `output`, `"authorized": true` and the ID of its token.
3. Play the stream, at `http://media.example.net:8080/live/studio/hls/index.m3u8` for the example.

## Troubleshooting

A refusal says nothing of why. RTMP answers `NetStream.Publish.BadName`, SRT rejects the caller, and RTSP answers `404` or `403` to `ANNOUNCE`.
The server counts each refusal in `openstreamer_publish_refused_total` by its reason, and logs nothing about it:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/metrics | grep '^openstreamer_publish_refused_total' | grep -v ' 0$'
```

The common reasons:

| Reason | Cause | Fix |
|---|---|---|
| `unknown` | No route matches the path, or the path makes no valid stream name. | Check the app, the prefix and the segment. A name is lower case. |
| `taken` | The stream of that name takes no publisher: it is disabled, has no `publish://` input, or belongs to another template. | Add `publish://` to the stream, or publish under another name. |
| `busy` | The stream already has a publisher that sent in the last 2 seconds, or one that waits for the stream during a rebuild. | Stop the other publisher. Once it is silent for 2 seconds, a new one takes its place. Give each camera a token with its own ID, so that its reconnect replaces its waiting self. |
| `missing` | The route needs a token, and the address has none. | Add `?token=` to the address. |
| `invalid` | The token is malformed, is a play token, or is for another stream or another secret. | Sign a token of the action `publish` for the stream's name. |
| `expired` | The token has expired. | Sign a new one. |
| `held` | The publisher was kicked in the last 60 seconds. | Wait for the hold to end. |
| `limit` | A cap on runtime streams is reached: the template's `max_streams`, or 1000 streams in all. Over SRT, also more than 16 publish requests at once. | Raise `max_streams`, or end other runtime streams. |
| `failed` | The runtime stream could not start. | Read the template's units: its runtime streams must be able to run. |
| `encrypted` | An SRT publisher came with a passphrase. | Publish over SRT without a passphrase. |
| `no_reader` | The stream did not take the publisher in time: within 5 seconds of its arrival, or within 15 seconds when a rebuild paused it. | Read the stream's status and `last_error`, then publish again. |

**GStreamer's `rtmp2sink` drops the connection while the stream rebuilds.**
A rebuild keeps its publishers connected, and pauses them for up to 15 seconds. Set the sink's `timeout` property to 30 seconds, since its default of 5 is too short.

**`ffmpeg` is refused over SRT with the access-control form.**
`ffmpeg` 6.1 sends a `%23` of the address as it is, and the server then reads the stream ID as a request to play. Write the `#` itself, in single quotes, or use the `publish:` form.

## See also

- [Publish paths](../reference/publish-paths.md) lists the paths and the address of each protocol.
- [Inputs](../reference/inputs.md#publish) describes the `publish://` input.
- [List and kick sessions](list-and-kick-sessions.md) ends a publisher.
- [Use templates](use-templates.md) shares the settings of the runtime streams.
