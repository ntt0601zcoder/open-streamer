---
title: Fail over between inputs
description: Give a stream backup inputs that take over when the first one fails.
type: how-to
audience: [operators]
---

A stream has up to 8 inputs, in order of priority.
The server uses the first one that delivers media, switches to another when that one fails, and goes back once it works again.
This guide gives a stream backup inputs, and shows when the server switches, what a player sees at a switch, and how to watch the switches.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- `curl`, and a user with the `editor` role. A user with the `viewer` role is enough to read the status.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.
- Two sources of the same programme, and the URL of each. [Pull a stream](pull-a-stream.md) shows the URL for each kind of source.
- For a slate: a VOD mount with a video file. [Serve a VOD library](serve-a-vod-library.md) sets one up.

## Steps

### List the inputs by priority

Write the inputs of the stream in the order you prefer them. The first one is the main input, and each next one is a backup for those above it:

```yaml stream
name: cam1
inputs:
  - url: rtsp://<user>:<password>@camera.example.net/stream1
  - url: https://origin.example.net/live/cam1/index.m3u8
  - url: <mount>://<path>
outputs:
  hls: true
```

The last input here is a file of a VOD mount, which the server plays in a loop. Such a slate always delivers, so the stream keeps playing something when every source is down.

Give the backups the same codecs as the main input. A switch to another codec ends the connection of the players on HTTP-TS, RTMP, RTSP and SRT.

Then reload the config file:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

An edit of the inputs of a running stream is applied live: the inputs that did not change keep their connections.

### Know when the server switches

**At the start,** the server opens every input at once, and the first one that delivers a frame becomes the active input. So a stream may start on a backup that connects faster than the main input.

**An input fails** in one of these ways:

- It does not open: the source refuses the connection, or answers with an error.
- It delivers no frame within its start limit, which is 10 seconds, or the input's `timeout_sec`.
- It is the active input and delivers no frame for 5 seconds, or for 10 seconds when the stream has no other input. An HLS input has one and a half times the target duration of its playlist instead, when that is longer.
- Its source ends the connection.

**When the active input fails,** the server tries the other inputs one at a time, the highest priority first, until one delivers. That one becomes the active input.
The server tries a failed input again by itself: first after half a second, then after waits that double up to 10 seconds.

**While a backup is active,** the server keeps trying every input above it. Once such an input has delivered for 10 seconds without a stall, it takes over at its next video keyframe.
A file of a VOD mount above the active input plays in a loop at its own pace meanwhile, and its loops are not stalls.
So the stream goes back to the main input by itself, 10 seconds or more after the source came back.
An editor can hold a stream on a backup instead: [Switch inputs by hand](switch-inputs-by-hand.md) pins an input until it fails.

An input that listens, such as a `udp://` input, keeps listening the whole time, whichever input is active.

> **Note:** During the search for a working input, each input that the server tries gets its whole start limit. A long `timeout_sec` on one input delays the inputs that the server tries after it.

### Know what a player sees

Each switch is one discontinuity in the stream:

- An HLS playlist marks it with one `EXT-X-DISCONTINUITY` tag.
- A DASH manifest starts a new Period at it.
- A player on HTTP-TS, RTMP, RTSP or SRT keeps its connection, as long as the new input has the same codecs.

The player sees no media from the moment the active input failed until another input delivers. When a source goes silent, that is at least the 5 seconds after which the server calls the input failed.
An HLS or a DASH player holds about 6 seconds of media, so it shows most of that time from its buffer. A player on RTMP, RTSP, SRT or HTTP-TS holds less, and freezes for longer.

### Watch the switches

The status of the stream names the active input and counts the switches:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status
```

| Field | Meaning |
|---|---|
| `active_input` | The index of the input in use, counted from 0. It is -1 while no input delivers. |
| `pinned_input` | The index of the input that an editor pinned, and -1 when none is. |
| `input_stats` | What each input does and delivers: its state, bitrate, packet loss and last errors. [Read stream statistics](read-stream-statistics.md#read-the-inputs) explains them. |
| `input_switches` | How many times the active input changed since the stream was last built. |
| `last_error` | The last failure of the stream. The failure of an input starts with its index, as in `input 0`. |

The server also reports each switch in three other places:

- The events `input.switched` and `input.failed`, which a webhook delivers. The `reason` of a switch is `failover`, `failback`, `manual` or `edit`. [Events](../reference/events.md) lists their fields.
- The metrics `openstreamer_stream_active_input` and `openstreamer_stream_input_switches_total`, with the stream as a label. [Metrics](../reference/metrics.md) lists them.
- The log line `stream: input failed`, at the `warn` level, with the stream, the index of the input and the error.

## Check it worked

1. Read the status of the stream, with the command above. With the main source up, `active_input` is 0.
2. Stop the main source, or disconnect it from the network.
3. Read the status again after 15 seconds. `active_input` is 1, `input_switches` is one more, and `last_error` names input 0.
4. Start the main source again, and read the status after 30 seconds. `active_input` is 0 again, and `input_switches` is one more.

## Troubleshooting

**The stream starts on a backup.** At the start every input opens at once, and the fastest one wins. The main input takes over after it has delivered for 10 seconds.

**The backup does not take over when the picture of the main source freezes.** The server judges an input by the frames that arrive, not by what they show. A source that keeps sending frames is a working input.

**A switch takes longer than expected.** Look for a long `timeout_sec` on an input above the one that took over: the server waited for it first.

**The stream never goes back to the main input.** The main input must deliver for 10 seconds without a gap of 5 seconds. Read `input_stats` in the status for the state and the errors of input 0.
When `pinned_input` names a backup, an editor pinned it: activate input 0 to make the stream automatic again.

## See also

- [Inputs](../reference/inputs.md): every URL scheme and its options.
- [Streams and failover](../concepts/streams-and-failover.md): how a stream runs its inputs.
- [Switch inputs by hand](switch-inputs-by-hand.md): choose the active input yourself.
- [Send webhooks](send-webhooks.md): deliver `input.switched` to a receiver.
- [Monitor with Prometheus](monitor-with-prometheus.md): alert on the switches.
