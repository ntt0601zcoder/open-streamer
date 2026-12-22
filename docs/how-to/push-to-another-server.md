---
title: Push to another server
description: Send a stream to another server over RTMP or RTMPS.
type: how-to
audience: [operators]
---

A push publishes a stream to another server over RTMP or RTMPS, as an encoder would: a CDN's ingest, a restreaming service, or another Open Streamer server.
The server connects to the target itself, and connects again after every failure.
This guide adds a push target to a stream, over RTMP and over RTMPS, and reads how the push is doing.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A stream that plays. The examples use `cam1`.
- The target's RTMP address: its host, its app and the stream key it expects. The examples use `relay.example.net`.
- `curl` and `jq`, and a user with the `editor` role.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Add the target

Add the target's URL to the stream's `outputs.push` list:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  hls: true
  push:
    - url: rtmp://relay.example.net/live/<name>
```

- The URL's path holds the app and then the stream key, which is its last segment. The app may have more than one segment.
- `<name>` stands for the stream key that the target gave you. For another Open Streamer server, that key is the stream's name there.
- The URL's query is sent to the target as it is written.
- Without a port, RTMP uses 1935, and RTMPS uses 443.
- A stream has at most 8 targets, none repeated, and each URL has at most 2048 bytes.

A push needs no listener of the server, and asks for no play token.

### Push over RTMPS

Write `rtmps://` to push over TLS:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  push:
    - url: rtmps://relay.example.net/live/<name>
```

The server checks the target's certificate against the system's roots, with the URL's host as its name.
A certificate that fails the check is a failed push, and its error says why.

> **Caution:** `rtmps+insecure://` pushes over TLS without the check, for that one target. The stream is still encrypted, but anyone who can get between the two servers can read it and replace it. Use it only for a target whose certificate you cannot fix.

### Push to another Open Streamer server

On the other server, the stream that takes the push has a `publish://` input, and every publisher needs a publish token for it.
Mint the token on the other server, for its stream's name, with a lifetime longer than the push runs:

```sh
openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream cam1 -ttl 720h -id relay -action publish
```

Then put the token in the target's query, as the key `token`:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  push:
    - url: rtmp://relay.example.net/live/cam1?token=<token>
```

The other server ends a publisher within 2 seconds of its token's expiry, and refuses it from then on. Mint a new token, and change the URL, before that.

### Name a target, and switch it off

`name` is a name for people, which the status shows. `disabled: true` keeps the target in the config, with its key, and does not connect to it:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  push:
    - name: main
      url: rtmp://relay.example.net/live/<name>
    - name: backup
      url: rtmp://backup.example.net/live/<name>
      disabled: true
```

Remove `disabled`, or set it to `false`, to switch the target on again.

### Apply the change

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

A change of `push` is an `outputs` edit: a new or changed target connects, a removed one disconnects, and nothing else of the stream is touched.
So a target that is switched off disconnects, one that is switched on connects, and a new `name` or place in the list reconnects none.

### Know what a push sends

- A push sends what the stream plays under its own name over RTMP: the stream, or the first rendition of its ladder.
- It connects once the stream has media, and starts at the latest keyframe.
- After a failure it connects again after 1 second, then after waits that double up to 30 seconds. A connection that sent for 30 seconds starts the waits again at 1 second.
- When the source changes its codec, the push publishes again at once on a new connection. After 3 such changes within 60 seconds, it waits first, as after a failure.
- A target that reads too slowly loses frames, and the push resumes at the next keyframe. It never holds up the stream or its players.

## Check it worked

Read the stream's pushes:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status | jq .pushes
```

```json
[
  {
    "id": "be3cae7f",
    "target": "rtmp://relay.example.net/live/caxxxxx?token=xxxxx",
    "state": "publishing",
    "connects": 1,
    "failures": 0
  }
]
```

- `state` is `publishing` while the push sends. It is `waiting` until the stream has media, `connecting`, or `backoff` between two tries. It is `disabled` for a target that is switched off, which has no error and no counts.
- `name` is there when the target has one.
- `target` hides the secrets of the URL: the password of its user information, a value of the query whose name is secret, such as `token`, and the stream key, cut to its first two characters.
- `id` names the push in its metrics and events. It changes when the server restarts.

The API's answers show the URL that way, in the config too.
An edit that writes the URL back as it was shown keeps the stored secrets, as long as the rest of the URL is the same.

The metrics `openstreamer_push_up`, `openstreamer_push_connects_total` and `openstreamer_push_failures_total` follow each push that is switched on, with its `id` as the label `target`.
The events `push.connected` and `push.failed` report each publish that the target accepted, and each failure.

## Troubleshooting

**The server refuses the stream, and says that the URL needs an app and a stream key.**
The path of the URL has one segment. Write the app, a `/` and the stream key.

**The server refuses the stream, and says that the URL is not an `rtmp://` or `rtmps://` URL.**
A push speaks RTMP only. Use the target's RTMP or RTMPS address.

**`state` stays `backoff`, and `failures` rises.**
`last_error` of the push says why, such as `connection refused`, a name that does not resolve, a certificate that fails the check, or the target refusing the stream key.

**`state` stays `waiting`.**
The stream has no media. Read `state` of the stream's status.

## See also

- [Outputs](../reference/outputs.md#push) describes the `push` output.
- [Config file](../reference/config.md#streams.outputs.push.url) has the rules of a target.
- [Metrics](../reference/metrics.md#pushes) lists the push metrics.
- [Events](../reference/events.md) has `push.connected` and `push.failed`.
