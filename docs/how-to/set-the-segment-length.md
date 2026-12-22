---
title: Set the segment length and the window
description: Trade delay against stability and memory on the live HLS and DASH outputs.
type: how-to
audience: [operators]
---

HLS and DASH cut a stream into segments, and their playlists list the last few.
Two keys of a stream's `live` block set both: `segment_sec`, the least length of a segment, and `window_segments`, how many the playlists list.
This guide chooses the two values, matches the keyframes of the stream to them, and changes them while the stream plays.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A stream with the `hls` or `dash` output on. The examples use `cam1`.
- `curl` and `jq`, and a user with the `editor` role.
- The address of the API listener, and the one of the media listener. The examples use `127.0.0.1:8081` and `media.example.net:8080`.

## Steps

### Choose the length of the segments

A player starts about three segments behind the live edge, so the length of a segment sets the delay:

| `segment_sec` | About how far behind live a player is | It suits |
|---|---|---|
| `1` | 3 to 4 seconds | A stream whose viewers react to it, on good networks. |
| `2`, the default | 6 to 8 seconds | Most streams. |
| `4` to `6` | 12 to 24 seconds | Viewers on mobile or busy networks. |
| `10` | 30 to 40 seconds | A stream where the delay does not matter, and few requests do. |

- Short segments cost requests: a player asks for each segment, and for a playlist about as often.
- Long segments are steadier. A player holds more seconds of media, so it rides out a longer hiccup of its network.
- A stream that starts answers 404 until its first segment is ready, which takes the length of one segment.

For less delay than segments of 1 second give, play the stream over SRT, RTSP, RTMP or HTTP-TS. The `live` block does not touch those outputs.

### Match the keyframes

A segment ends only at a keyframe: the first one at or after `segment_sec`.
So a segment lasts a whole number of keyframe intervals, and is never shorter than one.

For a stream with a ladder, [`transcode.video.keyframe_interval_sec`](../reference/config.md#streams.transcode.video.keyframe_interval_sec) sets the interval. Read the length of a segment where the two keys meet:

| `keyframe_interval_sec` | `segment_sec: 1` | `segment_sec: 2` | `segment_sec: 4` | `segment_sec: 10` |
|---|---|---|---|---|
| `1` | 1 s | 2 s | 4 s | 10 s |
| `2` | 2 s | 2 s | 4 s | 10 s |
| `3` | 3 s | 3 s | 6 s | 12 s |
| `4` | 4 s | 4 s | 4 s | 12 s |
| `10` | 10 s | 10 s | 10 s | 10 s |

- An interval longer than `segment_sec` is no error: the segments then last the interval.
- For segments of 1 second, set `keyframe_interval_sec: 1`. For any other length, take an interval that divides it, such as `2`.
- Without `keyframe_interval_sec`, the renditions have their keyframes where the source has them, and the same rule holds with the source's interval.

A stream without a ladder plays the source's keyframes as they come, so set the interval at the source. With `ffmpeg` at 30 frames per second, `-g 30` makes a keyframe every second.

A source with rare keyframes cannot hold a segment open for ever. The server cuts one without a keyframe after 10 seconds, or after twice `segment_sec` when that is longer.

### Choose the window

The window is the media that the playlists list: `window_segments` times the length of a segment, which is `segment_sec` or more, as [the keyframes](#match-the-keyframes) have it.
It is how far a viewer can go back, and how long a player may lose its network and still go on where it stopped.

- `6`, the default, suits most streams.
- `3`, the least, saves memory. A player that starts three segments behind then starts at the oldest one listed.
- The playlists list more than `window_segments` where the window would last less than three times their `EXT-X-TARGETDURATION`, which HLS asks for. With a keyframe every 2.5 seconds the target duration is 3 seconds, and a window of 3 lists 4 segments. One long segment raises the target duration for good.
- `60` is the most, and `segment_sec` times `window_segments` may not be above 300 seconds.
- That limit counts `segment_sec`, not the keyframes, so rare keyframes make a longer window than the two keys say. With one every 10 seconds, the default 6 segments last 60 seconds, not 12, and 60 segments last 600.

To go back further than a few minutes, [record the stream](record-and-play-back.md).

### Count the memory

The server keeps the segments in memory: the window, and about as much again of segments that left it, so that a slow player can finish them.
Take the window from the real length of the segments: with keyframes every 10 seconds, the default window lasts 60 seconds and not 12.
The server keeps each segment as MPEG-TS and as fragmented MP4. A stream with a ladder also keeps each rendition twice, for the stream's own name and for the rendition's.

| The stream | Memory of its segments, about |
|---|---|
| Without a ladder | bitrate × window × 4 |
| With a ladder | bitrate of all the renditions × window × 8 |

| Bitrate | Window | Without a ladder | With a ladder |
|---|---|---|---|
| 5 Mbit/s | 12 s, the default | 30 MB | 60 MB |
| 5 Mbit/s | 60 s | 150 MB | 300 MB |
| 5 Mbit/s | 300 s | 750 MB | 1.5 GB |

### Write the block

This stream has segments of 1 second for a short delay, and a window of 12 seconds:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 720p
      height: 720
      bitrate_kbps: 2500
    - label: 480p
      height: 480
      bitrate_kbps: 1200
  video:
    keyframe_interval_sec: 1
live:
  segment_sec: 1
  window_segments: 12
outputs:
  hls: true
  dash: true
```

The block covers HLS, in both its forms, and DASH together, under the stream's name and under each rendition's.
A template takes the same block. A stream that writes `live` takes none of its template's, so write both keys.

### Apply the change

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

A change of the `live` block alone is applied to the running stream: the answer lists the stream as `live`.
No player is disconnected, and a recording goes on:

- The segment that is open ends by the new length, and so does every later one.
- A shorter `window_segments` alone drops the oldest segments from the playlists at once. They stay served to the players that are reading them.
- After a change of `segment_sec`, the playlists list more than `window_segments` for a while, so that no player misses a segment between two reads. They keep at least three times the longer of the two lengths until the segments from before the change have left, and for as long again. From 3 segments of 10 seconds to 3 of 1 second, that takes a little over a minute.
- After a change to shorter segments, the HLS playlists keep their `EXT-X-TARGETDURATION` until the longer segments have left them. A player that starts before then keeps the longer delay.
- A player that plays further behind live than the new window lasts, and has not read ahead, skips to the window when it comes down.

> **Note:** Players built on an older FFmpeg, such as 6.1, can lose a track when the segments become longer: their HLS reader gives up on a playlist that gains nothing in three reads. Start such a player again after the change, or give `ffmpeg` and `ffplay` the option `-max_reload 100` before the address.

A change of `keyframe_interval_sec` rebuilds the stream, and its viewers reconnect.

## Check it worked

Read a media playlist of the stream:

```sh
curl -s http://media.example.net:8080/live/cam1/cmaf/v0.m3u8 | grep -E 'TARGETDURATION|EXTINF'
```

The `EXTINF` lines give the length of each segment, and there are as many as `window_segments`, or more as [the window](#choose-the-window) says, once the window is full, or a minute or two after a change of `segment_sec`.

## Troubleshooting

**The segments are longer than `segment_sec`.**
The stream has no keyframe where the segment should end. [Match the keyframes](#match-the-keyframes).

**The config is refused with `segment_sec 10 times window_segments 60 is 600 s, want at most 300`.**
The window is too long to keep in memory. Lower one of the two values, or record the stream.

**The segments are shorter than `segment_sec` now and then.**
A segment also ends where the source changes: at a failover, a reconnection of the input, or a loss of frames.

## See also

- [Config file](../reference/config.md#streams.live.segment_sec) has the two keys.
- [Outputs](../reference/outputs.md#hls) says what the playlists and the manifest hold.
- [Keyframes and segments](../concepts/transcoding.md#keyframes-and-segments) explains the keyframes of a ladder.
