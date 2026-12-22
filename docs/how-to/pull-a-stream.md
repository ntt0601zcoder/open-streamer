---
title: Pull a stream
description: Make a stream from a remote source.
type: how-to
audience: [operators]
---

A stream reads its media from an input, and the input's URL says where from.
This guide makes a stream that reads a camera over RTSP, and shows the URL to write for other kinds of source.
[Inputs](../reference/inputs.md) lists every URL scheme and its options.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- `curl`, and a user with the `editor` role.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.
- A source that the server's host can reach, and the user and password that the source asks for, if any. The examples use a camera at `camera.example.net`.

## Steps

### Choose the URL of the input

The scheme of the URL picks how the server reads the source:

| Source | URL |
|---|---|
| A camera, or any RTSP server | `rtsp://<user>:<password>@camera.example.net/stream1` |
| An HLS playlist | `https://origin.example.net/live/cam1/index.m3u8` |
| An endless MPEG-TS response over HTTP | `http://origin.example.net/live/cam1/stream.ts` |
| An RTMP server | `rtmp://origin.example.net/live/cam1` |
| An encoder that listens for SRT | `srt://encoder.example.net:9000` |
| An encoder that calls with SRT | `srt://0.0.0.0:9000?mode=listener` |
| MPEG-TS on a multicast group | `udp://233.252.0.1:5000` |

With the last two URLs the server listens, and the source sends to it.
On a server with several networks, name the interface that carries the group: `udp://233.252.0.1:5000?iface=eth1`.

### Add the stream to the config file

Add the stream to the `streams` list of the config file, with the URL as its input and at least one output:

```yaml stream
name: cam1
inputs:
  - url: rtsp://<user>:<password>@camera.example.net/stream1
outputs:
  hls: true
```

Then reload the file:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The answer lists `cam1` with `"applied": "created"`. [Reload the config](reload-the-config.md) covers the reload, and what its answer means.

### Or add the stream through the API

The API adds a stream without an edit of the file: the server applies the stream and writes the file itself.
Save the stream as `cam1.json`:

```json stream
{
  "name": "cam1",
  "inputs": [{"url": "rtsp://<user>:<password>@camera.example.net/stream1"}],
  "outputs": {"hls": true}
}
```

Send it:

```sh
curl -u <user>:<password> -X PUT http://127.0.0.1:8081/api/v1/streams/cam1 \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/json' \
  --data-binary @cam1.json
```

The server answers 201 with the stream as stored. The password of the camera shows as `xxxxx` there, and in every later answer.
[Use the API](use-the-api.md) covers credentials, conditional writes and errors.

### Give the source what it asks for

An input has options beside its `url`, for a source that needs more than an address.

An HTTP origin that wants a header gets it through `headers`. The server sends the header to the host of the URL only:

```yaml stream
name: cam1
inputs:
  - url: https://origin.example.net/live/cam1/index.m3u8
    headers:
      Authorization: <header-value>
outputs:
  hls: true
```

An HTTPS origin whose certificate the server cannot check, such as a camera that signs its own, is read with `https+insecure://` in place of `https://`.
RTMPS and RTSPS sources have `rtmps+insecure://` and `rtsps+insecure://`.

> **Caution:** Without the check, anyone who can get between the server and the source can read the stream and replace it. Use these schemes only for a source whose certificate you cannot fix. [`https+insecure://`](../reference/inputs.md#https-insecure) says what the check is off for.

An MPEG-TS source that carries several programs gives one of them through `program`. `pids` keeps only some of the program's elementary streams:

```yaml stream
name: cam1
inputs:
  - url: udp://233.252.0.1:5000
    program: 202
    pids: [258, 259]
outputs:
  hls: true
```

A source that is slow to start gets more time through `timeout_sec`, in seconds. Without it, an input has 10 seconds to deliver its first frame:

```yaml stream
name: cam1
inputs:
  - url: rtsp://<user>:<password>@camera.example.net/stream1
    timeout_sec: 30
outputs:
  hls: true
```

The [config reference](../reference/config.md#streams.inputs.url) gives the range of each option.

## Check it worked

Read the status of the stream:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status
```

A stream that reads its input answers with these values, among others:

```json
{
  "name": "cam1",
  "state": "running",
  "active_input": 0,
  "tracks": [
    {"track": 0, "kind": "video", "codec": "h264"},
    {"track": 1, "kind": "audio", "codec": "aac"}
  ]
}
```

- `state` is `running` once an input delivers media. Before that it is `starting`.
- `active_input` is the index of the input in use, counted from 0. It is -1 while no input delivers.
- `tracks` lists what the stream carries.

Then play the stream: [Play a stream](play-a-stream.md).

## Troubleshooting

**The server refuses the stream with 422 `invalid_spec`.** The `errors` of the answer give the reason. Three common ones:

- An option on an input that does not take it, such as `program` on an `rtsp://` input.
- A path of a file in place of a URL. The server reads a file only through a VOD mount: see the [`<mount>://`](../reference/inputs.md#mount) entry.
- A `#` in an `srt://` URL. Write it as `%23`.

**The server refuses the stream with 409 `conflict`.** A listening input asks for an address that another stream, or a listener of the server, already holds. Choose another port.

**The state stays `starting`.** No input has delivered media yet. `last_error` in the status gives the reason of the last failure:

- An error of the connection, such as `connection refused`, names an address that does not answer. Check the host and the port of the URL from the server's host.
- `no frame within the start timeout (10s)` means that the input opened, or listens, and no media came. For a listening input, check that the source sends to the address of the URL.

The server tries a failed input again by itself: first after half a second, then after waits that double up to 10 seconds.

**The state is `no_input`.** An input delivered media before, and none does now. The server keeps trying, as above. [Fail over between inputs](fail-over-between-inputs.md) adds a backup for that case.

## See also

- [Inputs](../reference/inputs.md): every scheme, with its options.
- [Fail over between inputs](fail-over-between-inputs.md): backup inputs.
- [Publish to the server](publish-to-the-server.md): a source that pushes to the server's shared listeners, with a token.
- [Serve a VOD library](serve-a-vod-library.md): a stream that reads a file.
