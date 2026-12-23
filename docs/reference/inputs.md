---
title: Inputs
description: Every input URL scheme and its options.
type: reference
audience: [operators]
---

An input is where a stream reads its media from. Each entry of a stream's `inputs` holds a `url`, and the scheme of that URL picks how the server reads it.
This page has one entry for each scheme.
[Pull a stream](../how-to/pull-a-stream.md) writes a stream around one input, and [Fail over between inputs](../how-to/fail-over-between-inputs.md) adds backups.

The server carries H.264 and H.265 video and AAC audio.
It encodes AV1 renditions but never reads AV1 from an input: an RTMP source's AV1 video is skipped, and its audio goes on.

## How an input is written

```yaml stream
name: cam1
inputs:
  - url: rtsp://<user>:<password>@camera.example.net/stream1
  - url: udp://233.252.0.1:5000
    program: 202
outputs:
  hls: true
```

- A stream has 1 to 8 inputs. The first one that works is used, and the next ones are fallbacks, in order.
- A URL is at most 2048 bytes.
- The server reads a scheme without regard to case. The two exceptions are `publish://` and the name of a VOD mount, which are lower case only.
- The server checks every URL before it runs the stream. It refuses a stream with an input that does not parse, and its answer gives the reason.
- No response shows a secret of a URL. [`streams.inputs.url`](config.md#streams.inputs.url) lists the parts that are shown as `xxxxx`.

### Options beside the URL

An input has four more keys beside its `url`. The server refuses a key on an input that does not take it.

| Key | Inputs that take it | Entry |
|---|---|---|
| `program` | `udp://`, `srt://`, `http://`, `https://`, `https+insecure://` and a `.ts` file of a VOD mount | [`streams.inputs.program`](config.md#streams.inputs.program) |
| `pids` | The same inputs as `program` | [`streams.inputs.pids`](config.md#streams.inputs.pids) |
| `headers` | `http://`, `https://` and `https+insecure://` | [`streams.inputs.headers`](config.md#streams.inputs.headers) |
| `timeout_sec` | Every input | [`streams.inputs.timeout_sec`](config.md#streams.inputs.timeout_sec) |

### Options in the query of the URL

Some schemes read options from the query of the URL, the part after its `?`.
Each such scheme has a table under the heading "Query options".
The server reads only the keys of those tables.

- A pull over HTTP, RTMP or RTSP also sends the query to its source, as its entry says. The source may read any key, so the server ignores one it does not know.
- `udp://`, `srt://`, `copy://` and an `rtmp://` or `rtmps://` input with `mode=listen` send their query nowhere, so the server refuses a key it does not know. The API answers the write with 422, which names the keys that the input takes.

### Inputs that listen

Most inputs connect to a source. Three kinds wait for a sender instead:

- a `udp://` input;
- an `srt://` input with `mode=listener`;
- an `rtmp://` or `rtmps://` input with `mode=listen`.

Each of them takes an address of the server for as long as its stream runs.
The server refuses a stream whose listening input takes an address that another input, or one of the server's own listeners, already holds. The API answers such a write with 409.
A template with `prefixes` holds no listening input.

A `publish://` input also waits for a sender, on the server's shared listeners, and takes no address of its own.

## MPEG-TS over UDP and SRT

### `udp://`

Listens on a UDP address and reads the MPEG-TS that a sender sends to it. The datagrams hold MPEG-TS packets, alone or inside RTP.

- `udp://233.252.0.1:5000` joins the multicast group 233.252.0.1 and reads port 5000.
- `udp://0.0.0.0:5000` reads what is sent to port 5000 of any address of the server.

The URL needs a port, from 1 to 65535.
Any number of inputs may join one multicast group. An address that is not a multicast group belongs to one input.

On Linux, an input takes only the group it joined. Inputs on different groups may share one port, and so may other programs on the host, when they share it as most readers of multicast do.

- An IPv4 group is taken only from the interface on which the input joined it.
- For IPv6 groups this needs Linux 4.20 or later. An older kernel mixes the groups that share a port.
- Two inputs that join one IPv6 group on two interfaces each read both of them, because Linux compares only the address of the group. Give each network a group address of its own.

macOS, FreeBSD and Windows also give an input only the group it joined. No other system was checked.
A datagram sent to the port on an address of the server itself is still read.

The port is not shared with a socket that wants it alone: `server.srt.listen`, an SRT listen input, or a `udp://` input on an address that is no group, one of the same stream included. The server refuses such a stream with 409, and the error names the other side.
An IPv6 group and an SRT listener on `0.0.0.0`, which is for IPv4 alone, do share a port.

The server refuses a URL with another query key than those of the table below, such as `fifo_size`, or with a password.
It also refuses `source`: it does not support source-specific multicast.

#### The receive buffer

The server asks for a receive buffer of 16 MiB for each `udp://` input. It holds what arrives while the server is busy, and what does not fit is lost.
Linux gives at most `net.core.rmem_max`, which is far lower by default on many systems, such as 212992 bytes. The server runs on with what it got.
When the picture of a UDP input breaks up under load, raise the limit to 16 MiB:

```sh
sudo sysctl -w net.core.rmem_max=16777216
```

Set `net.core.rmem_max = 16777216` in the sysctl configuration of the host too, so that a restart of the host keeps it.
An input takes the new limit when it opens again.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `iface` | The name of a network interface, such as `eth0`. | The interface the system chooses. | The interface on which the server joins a multicast group. The server reads it only for a multicast address. |

The name of the interface may also stand before an `@` in front of the address, as some players write it. An `@` with nothing before it names none.
The server refuses a URL that names two interfaces that differ. Responses show a name before the `@` as `xxxxx`, so prefer `iface`.

### `srt://`

Reads MPEG-TS over SRT. The input either calls a sender or listens for one.

- `srt://encoder.example.net:9000` calls the SRT listener at that address.
- `srt://0.0.0.0:9000?mode=listener` listens on UDP port 9000 and waits for a caller.

The URL needs a port, from 1 to 65535. A URL without a host needs `mode=listener`.
A listening input reads one caller at a time, and rejects another caller while it reads one.

The server refuses a URL that holds a `#`. Write `%23` in its place, as in a `streamid` of the access-control form.
It also refuses a query key that is not in the table below, such as `pbkeylen`, `maxbw`, `conntimeo` or another option of libsrt.
To bound the start of the input, set its [`timeout_sec`](config.md#streams.inputs.timeout_sec).

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `mode` | `caller` or `listener`. | `caller`, when the URL has a host. | Whether the input calls the address or listens on it. |
| `latency` | A whole number of milliseconds, 0 or more. | `120` | The SRT latency of the connection. |
| `streamid` | Text. | None. | A calling input sends it as its stream ID. A listening input accepts only a caller that sends the same stream ID. |
| `passphrase` | 10 to 80 bytes. | None: no encryption. | A calling input encrypts the connection with it. A listening input accepts only a caller that encrypts with it. A value of another length fails when the input opens. |

## HTTP

### `http://`

Reads HLS or a continuous MPEG-TS response from an HTTP server.

- `http://origin.example.net/live/cam1/index.m3u8` reads HLS.
- `http://origin.example.net/live/cam1/stream.ts` reads one endless MPEG-TS response.

The URL needs a host. The input is HLS when the path of the URL ends in `.m3u8`, or when the response is a playlist. Any other response is read as MPEG-TS.

An HLS input reads segments of MPEG-TS or of fragmented MP4, and it follows a separate audio playlist of the variant it reads.
It joins a live playlist three segments before its end.
It does not read encrypted HLS.
A playlist is at most 4 MiB, and a segment at most 64 MiB.

The server sends the query of the URL to the origin as it is written. The one exception is `variant` on a URL whose path ends in `.m3u8`, which the server removes.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `variant` | A whole number, counted from 0 in the order of the playlist. | The variant with the highest `BANDWIDTH`. | The variant to read from a multivariant playlist. A number the playlist does not have fails the input. |

### `https://`

Reads what `http://` reads, over TLS, as in `https://origin.example.net/live/cam1/index.m3u8`.
The server checks the certificate of the origin against the system's roots.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `variant` | A whole number, counted from 0 in the order of the playlist. | The variant with the highest `BANDWIDTH`. | The variant to read from a multivariant playlist. A number the playlist does not have fails the input. |

### `https+insecure://`

Reads what `https://` reads, without checking the certificate of the origin, as in `https+insecure://camera.example.net/live/cam1/index.m3u8`.

The check is off for the host and port of the URL alone. The variant playlists, audio playlists and segments of an HLS input at that host and port are read without it too.
A redirect or a playlist that leads to another host or port is read as `https://` is, with the check.
An input that needs an `https://` proxy fails, because the proxy's own certificate would go unchecked.

> **Caution:** Without the check, the connection is still encrypted, but anyone who can get between the server and the origin can read the stream and the `headers` of the input, and replace the stream.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `variant` | A whole number, counted from 0 in the order of the playlist. | The variant with the highest `BANDWIDTH`. | As for `https://`. |

## RTMP

The path of an RTMP URL holds an app and a stream key. The key is the last segment, and the app is every segment before it.
Responses show the key cut to its first two characters.

### `rtmp://`

Plays a stream from an RTMP server, or with `mode=listen` waits for a publisher.

- `rtmp://origin.example.net/live/cam1` plays the key `cam1` of the app `live`.
- `rtmp://0.0.0.0:1935/ingest/cam1?mode=listen` waits for a publisher that publishes to `ingest/cam1` on port 1935.

The port is 1935 when the URL has none. A URL without a host needs `mode=listen`.
A pull sends the query of the URL to the server, without `mode`. A listening input sends it nowhere, so the server refuses any other key there.

A listening input shares the server's RTMP listener when its address is that of [`server.rtmp.listen`](config.md#server.rtmp.listen). On another address it opens a listener of its own.
On the server's RTMP listener it may not publish under the app of [`server.rtmp.app`](config.md#server.rtmp.app), which is for players.
It reads one publisher at a time. Another publisher of the same path takes over once the first one has sent nothing for 2 seconds, and is refused before that.
A listening input asks for no token: whoever knows its path can publish to it. A [`publish://`](#publish) input asks for one.
Its listener refuses too many connections at once that do not publish yet, as the [`rtmp` output](outputs.md#rtmp) describes.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `mode` | `pull`, or `listen`, which is also written `listener`. | `pull`, when the URL has a host. | Whether the input plays from the address or waits for a publisher on it. |

### `rtmps://`

Does what `rtmp://` does, over TLS, as in `rtmps://origin.example.net/live/cam1`. The port is 443 when the URL has none.

A pull checks the certificate of the server against the system's roots.
A listening input, such as `rtmps://0.0.0.0:1936/ingest/cam1?mode=listen`, must name the address of [`server.rtmp.tls_listen`](config.md#server.rtmp.tls_listen). It uses the server's certificate, so it cannot open a listener of its own.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `mode` | `pull`, or `listen`, which is also written `listener`. | `pull`, when the URL has a host. | Whether the input plays from the address or waits for a publisher on it. |

### `rtmps+insecure://`

Plays a stream as `rtmps://` does, without checking the certificate of the server, as in `rtmps+insecure://origin.example.net/live/cam1`.
The server refuses this scheme on a listening input.

> **Caution:** Without the check, the connection is still encrypted, but anyone who can get between the server and the origin can read the stream and replace it.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `mode` | `pull`. | `pull` | This scheme only plays from the address. |

## RTSP

### `rtsp://`

Plays a stream from an RTSP server, such as a camera.

- `rtsp://camera.example.net/stream1` plays over TCP.
- `rtsp://<user>:<password>@camera.example.net:8554/stream1?transport=udp` logs in, and receives RTP over UDP.

The URL needs a host. The port is 554 when the URL has none.
The server answers a Basic or a Digest challenge with the user and password of the URL, and removes them from what it sends as the address.
It sends the rest of the query to the RTSP server, without `transport`.
It decrypts a media that the RTSP server describes with an SRTP key.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `transport` | `tcp`, `udp` or `auto`, written once. | `tcp` | How RTP travels. `tcp` interleaves it on the RTSP connection. `udp` receives it on UDP ports. `auto` tries UDP, and opens a new session over TCP when UDP is refused or brings no packet within 3 seconds. |

### `rtsps://`

Plays a stream as `rtsp://` does, over TLS, as in `rtsps://camera.example.net/stream1`. The port is 322 when the URL has none.
The server checks the certificate of the RTSP server against the system's roots.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `transport` | `tcp`, `udp` or `auto`, written once. | `tcp` | How RTP travels. `tcp` and `auto` interleave it on the TLS connection. `udp` receives it on UDP ports, and only when the RTSP server gives an SRTP key for every media: otherwise the input fails. |

### `rtsps+insecure://`

Plays a stream as `rtsps://` does, without checking the certificate of the RTSP server, as in `rtsps+insecure://camera.example.net/stream1`.

> **Caution:** Without the check, the connection is still encrypted, but anyone who can get between the server and the camera can read the stream and replace it.

#### Query options

| Key | Values | Default | Meaning |
|---|---|---|---|
| `transport` | `tcp`, `udp` or `auto`, written once. | `tcp` | As for `rtsps://`. |

## Streams of this server

### `copy://`

Reads another stream of the same server, inside the process.

- `copy://<name>` reads the stream as its inputs deliver it, before any transcoding.
- `copy://<name>_<label>` reads one rendition of its ladder.

The server refuses a URL with a query.
The stream it names need not have an output on.
The server refuses a set of streams that copy each other in a circle.
A copy asks for no play token, also when the stream it reads has `play_auth`.

### `publish://`

Reads the stream's own publisher: a sender that publishes to the server's shared RTMP, RTSP or SRT listener under the name of the stream.

The URL is exactly `publish://`, with nothing after it. A stream holds it at most once, and it needs `sessions.token_secret`.
It takes no `program`, `pids` or `headers`.
[Publish to the server](../how-to/publish-to-the-server.md) sets one up, and [Publish paths](publish-paths.md) lists where a publisher connects.

## Files

### `<mount>://`

Reads a file of a VOD mount, in a loop. `<mount>` is the `name` of an entry of `vod`, and what follows `://` is the path of the file below the directory of the mount: `<mount>://<path>`.
With a mount named `movies`, `movies://clips/a.ts` reads the file `clips/a.ts` of its directory.

- The file is `.mp4`, `.m4v`, `.mov` or `.ts`.
- The path is taken as it is written, and never percent-decoded. It does not start with `/`, and no segment of it starts with a dot.
- The URL takes no query: a VOD input has no options.
- The mount is a mount of the config, or the server refuses the stream. A file that is missing fails the input when it opens, and the input is tried again.
- The input never ends. Each pass over the file is one discontinuity for the players.

[Serve a VOD library](../how-to/serve-a-vod-library.md) adds a mount and its files.

### `file://`

The server knows this scheme and refuses it, as it refuses a path without a scheme.
An input such as `file:///srv/media/clips/a.ts` gets the answer that a file is read through a VOD mount. Write it as a [`<mount>://`](#mount) input.
The name `file` stays reserved, so no VOD mount has it.
