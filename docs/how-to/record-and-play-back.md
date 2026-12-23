---
title: Record and play back
description: Record a stream with DVR and play a past range of it.
type: how-to
audience: [operators]
---

A stream with DVR records its live HLS (fMP4) and DASH output to disk, byte for byte, and keeps it for a number of hours.
Players read the recording on the media listener under `/dvr/`: behind the live edge, as a rolling window up to 2 hours deep, or as a fixed range of up to 6 hours.
This guide turns recording on, plays the recording back, and reads which times are recorded.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- Disk space for the recordings, under `/var/lib/openstreamer`.
- A stream with the `hls` or `dash` output on. The examples use `cam1`.
- `curl` and `jq`, and a user with the `editor` role.
- The address of the API listener, and the one of the media listener. The examples use `127.0.0.1:8081` and `media.example.net:8080`.

## Steps

### Choose the directory of the recordings

Set [`dvr.dir`](../reference/config.md#dvr.dir) in the config file:

```yaml fragment
dvr:
  dir: /var/lib/openstreamer/dvr
```

- The server creates the directory at start, with the mode 0750, and does not start when it cannot create it or write to it.
- No other path of the config may lie inside it or hold it, such as a VOD mount or `server.assets_dir`.
- Never point two servers at one directory: nothing locks it.

The key is restart-required. Restart the server:

```sh
systemctl restart openstreamer
```

### Turn recording on for a stream

Add a `dvr` block to the stream, with the hours to keep:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
dvr:
  retention_hours: 24
  max_size_mb: 20480
outputs:
  hls: true
  dash: true
```

- `retention_hours` is 1 to 8760, a year. Without it, or with `0`, the stream does not record.
- `max_size_mb` is optional: a cap on the recording's size on disk, from 100 to 104857600. The oldest media is deleted at whichever limit comes first.

HLS with MPEG-TS segments is not recorded.
The recording holds the live segments as they are, so [`live.segment_sec`](../reference/config.md#streams.live.segment_sec) sets their length in it too. The recording's window is its own: `live.window_segments` does not shorten it.

### Choose the renditions to record

A stream with a ladder records every rendition, and the audio. To save disk, set [`renditions`](../reference/config.md#streams.dvr.renditions) in the `dvr` block:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 1080p
      height: 1080
      bitrate_kbps: 4500
    - label: 720p
      height: 720
      bitrate_kbps: 2500
    - label: 480p
      height: 480
      bitrate_kbps: 1200
dvr:
  retention_hours: 24
  renditions: first
outputs:
  hls: true
```

- `all`, the default, records the whole ladder. A viewer of the recording gets the choice of renditions that a live viewer has.
- `first` records the first rendition of the list alone. A viewer on a slow network has nothing smaller to change to.
- A list of labels, such as `[1080p, 480p]`, records those.

The audio is always recorded. This is what the ladder above writes, with its audio at 128 kbps:

| `renditions` | Recorded | Disk for one day | Disk for 30 days |
|---|---|---|---|
| `all` | 8328 kbps | 90 GB | 2.7 TB |
| `first` | 4628 kbps | 50 GB | 1.5 TB |
| `[720p]` | 2628 kbps | 28 GB | 0.85 TB |

For another ladder, add up the `bitrate_kbps` of the renditions recorded and of the audio: each 1000 kbps is 10.8 GB a day.

You can change `renditions` while the stream records. The next segment is recorded with the new choice, no segment is lost, and what is recorded already keeps its renditions.
A viewer of a rendition that the edit drops sees gaps from that segment on, then a 404, and must open the address again.

### Apply the change

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

A change of the `dvr` block is applied to the running stream, and no player is disconnected.
The recording starts at the next segment.

### Play the recording

The recording of `cam1` plays at these addresses:

| What | Address |
|---|---|
| The last 30 minutes up to now, over HLS | `http://media.example.net:8080/dvr/cam1/index.m3u8` |
| The same, over DASH | `http://media.example.net:8080/dvr/cam1/index.mpd` |
| Live as it was 30 minutes ago | `http://media.example.net:8080/dvr/cam1/index.m3u8?delay=1800` |
| The last 2 hours | `http://media.example.net:8080/dvr/cam1/index.m3u8?window=7200` |
| 10 minutes from 2026-12-01 10:00:00 UTC | `http://media.example.net:8080/dvr/cam1/index.m3u8?from=1796119200&dur=600` |

The query takes whole seconds, written as digits only:

| Key | Values | Meaning |
|---|---|---|
| `delay` | 0 to 31536000 | How far behind now the window ends. The default is 0. |
| `window` | 1 to 7200 | How far back from its end the window reaches. The default is 1800. |
| `from` | A Unix time | The start of a fixed range, in place of `delay` and `window`. |
| `dur` | 1 to 21600 | The length of the range. It needs `from`. |

- A rolling playlist moves with the time, as a live one does. A range is a finished playlist, and its address plays the same media until retention removes it.
- When the end of a range is not recorded yet, the server answers 302 to the same address, with `dur` cut to what is recorded.
- The playlists need the stream's `hls` output, and the manifest its `dash` output.

Play a range with `ffplay`:

```sh
ffplay 'http://media.example.net:8080/dvr/cam1/index.m3u8?from=1796119200&dur=600'
```

An edit of `live.segment_sec` shows in the recording as longer or shorter segments, with no break. The rolling playlists then keep the `EXT-X-TARGETDURATION` of the longest segment until the server restarts.
Each failover, rebuild, restart and change of `renditions` that the stream went through shows in the recording as a discontinuity.
A time when nothing was recorded is skipped, not filled.

### Read which times are recorded

```sh
curl -s -u <user>:<password> 'http://127.0.0.1:8081/api/v1/streams/cam1/dvr?from=1796112000&to=1796119200' \
  | jq '{recording, size_bytes, ranges, gaps}'
```

```json
{
  "recording": true,
  "size_bytes": 734003200,
  "ranges": [
    {"from": "2026-12-01T08:00:00.120Z", "to": "2026-12-01T09:12:30.040Z"},
    {"from": "2026-12-01T09:14:02.300Z", "to": "2026-12-01T10:00:00.000Z"}
  ],
  "gaps": [
    {"start": "2026-12-01T09:12:30.040Z", "end": "2026-12-01T09:14:02.300Z"}
  ]
}
```

- `ranges` are the recorded times, oldest first. Media 1 second or less apart is one range.
- `gaps` are the holes between the ranges: the stream was stopped, the server was down, or segments were dropped.
- `recording` is true while media arrives at the recording.
- `from` and `to` are Unix seconds, and optional. `limit` caps the ranges, from 1 to 5000 and 1000 by default: with more, the newest are returned, and `truncated` is true.

Any user with the `viewer` role can read the route. No route writes or deletes a recording.

### Free the disk

A sweep runs every 10 seconds, and removes what is older than `retention_hours` or beyond `max_size_mb`.
To free the disk sooner, lower `retention_hours` and reload the config: the next sweep ages the recording by the new number.

Turning DVR off, with `retention_hours: 0` or no `dvr` block, stops recording and playback under `/dvr/` at once, and deletes nothing.
The recording then ages out by the hours it was recorded under. So does the recording of a stream that was removed.

> **Warning:** To remove a recording at once, stop the server, and delete the stream's directory under `dvr.dir`, which has the stream's name. A stream created again under an old name continues the old recording.

### Protect the recording

A stream with `outputs.play_auth` asks for a play token under `/dvr/` too, on every playlist, manifest and segment:

```sh
ffplay "http://media.example.net:8080/dvr/cam1/index.m3u8?delay=1800&token=$TOKEN"
```

The playlists that the server answers with carry the token on to the segments.
Whether `/dvr/` asks for a token follows the stream's `play_auth` as it is now, for the whole recording.
[Require play tokens](require-play-tokens.md) mints the tokens.

## Check it worked

Read the recording's state:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/dvr | jq '{enabled, recording, segments, dropped}'
```

```json
{
  "enabled": true,
  "recording": true,
  "segments": 19,
  "dropped": {
    "queue": 0,
    "write": 0,
    "empty": 0
  }
}
```

`segments` rises as the stream records. Then play the first address of the table above.

## Troubleshooting

**The stream's `last_error` is `dvr: the server runs without dvr.dir`.**
The server started without `dvr.dir`. Set it, and restart the server.

**A recording address answers 404.**
Nothing is recorded in the window or the range, or `delay` reaches before the oldest media.
The name of a rendition, such as `cam1_720p`, is not recorded either: play the stream's own name.

**The config is refused with `dvr.renditions[0]: "720p" is not a label of transcode.renditions`.**
The ladder that the stream runs, its own or its template's, has no such rendition. Correct the label, or remove it when you remove the rendition.

**A recording address answers 400.**
The query is wrong. The answer's one line names the key, such as `dvr: query: from cannot be given with delay`.

**`dropped.write` rises.**
The disk is full, or a write failed. Live HLS and DASH go on, and the recording resumes by itself after the cause is gone. `recording.dropped` is published, and `last_error` of the route says why.

**`recording` is false while the stream runs.**
No media arrives at the recording, for example while the input is down. The hole becomes a gap once media comes back.

## See also

- [Outputs](../reference/outputs.md#recordings) lists the addresses of a recording.
- [Config file](../reference/config.md#streams.dvr.retention_hours) has the keys of `dvr`.
- [Metrics](../reference/metrics.md#recordings) lists the recording's metrics.
- [Events](../reference/events.md) has `recording.started`, `recording.stopped` and `recording.dropped`.
