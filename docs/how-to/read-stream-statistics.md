---
title: Read stream statistics
description: See the bitrate, frame rate, packet loss and errors of a running stream.
type: how-to
audience: [operators]
---

The status of a stream holds live numbers: what each input delivers and loses, what each track carries, and how each rendition keeps up.
The server measures them once a second.
This guide reads them for one stream and for all of them, and names the metric behind each one.

## Before you begin

- A running stream. The examples use `cam1`.
- A user of the viewer role or higher.
- `curl` and `jq`, and the address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Read one stream

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status | jq
```

These are the fields that hold statistics, for a stream with two inputs and one rendition:

```json
{
  "active_input": 0,
  "pinned_input": -1,
  "input_stats": [
    {"index": 0, "state": "active", "bitrate_kbps": 4210, "errors": [], "packet_loss": {"lost": 0, "received": 48211}},
    {"index": 1, "state": "idle", "bitrate_kbps": 0, "errors": [{"at": "2026-12-20T10:00:00Z", "message": "pipeline: start: no frame within the start timeout (10s)"}]}
  ],
  "tracks": [
    {"track": 0, "kind": "video", "codec": "h264", "bitrate_kbps": 4080, "width": 1920, "height": 1080, "fps": 25},
    {"track": 1, "kind": "audio", "codec": "aac", "bitrate_kbps": 130, "channels": 2, "sample_rate": 48000}
  ],
  "renditions": [
    {"name": "cam1_720", "label": "720", "target_bitrate_kbps": 2500, "bitrate_kbps": 2630, "fps": 25, "speed": 1, "restarts": 0,
     "tracks": [
       {"track": 0, "kind": "video", "codec": "h264", "bitrate_kbps": 2500, "width": 1280, "height": 720, "fps": 25},
       {"track": 1, "kind": "audio", "codec": "aac", "bitrate_kbps": 130, "channels": 2, "sample_rate": 48000}
     ]}
  ],
  "sessions": {"hls": 12, "rtsp": 1}
}
```

Each `bitrate_kbps` counts the media alone, without the container or the network, in 1000 bits a second.
The rates are averages that follow a change within a few seconds. They read `0` until the server has two samples.

### Read the inputs

`input_stats` has one entry for each input, in the order of `inputs`:

| Field | Meaning |
|---|---|
| `index` | The input's place in `inputs`, counted from 0. |
| `state` | What the input does now, from the table below. |
| `bitrate_kbps` | What the server reads from the input, and `0` when nothing arrives. A `standby` input is read at its own pace, so a file shows its own bitrate. |
| `errors` | The input's last failures since the stream was last built, oldest first and at most 5. An input that reaches its end and is opened again, such as a looping file, has not failed. A message never holds a password, a header value or a path of the host. |
| `packet_loss` | The packets `lost` and `received` since the current connection opened. It is there only while the connection measures loss. |

| State | Meaning |
|---|---|
| `active` | The input feeds the stream. |
| `standby` | The input is open and delivers, but another one is active. |
| `opening` | The input is open or listens, and has delivered no frame yet. |
| `backoff` | The input failed, and the server waits to try it again. |
| `idle` | The input is not open, and the server does not try it while the active input plays. This is normal for an input below the active one, and for one above a pinned input. |

`packet_loss` exists for an `srt://` input while it is connected, an `rtsp://` input, and a `publish://` input whose publisher came over SRT.
For SRT, a packet counts as lost only when it never arrived in time: a packet that was sent again in time is not lost.
For RTSP, `lost` counts the gaps in the RTP sequence numbers.

### Read the tracks and the renditions

`tracks` describes the source: its codecs, its picture size and frame rate, and its audio.
`fps` is left out until the server has measured it.

`renditions` is there for a stream with a ladder, with one entry for each rendition:

| Field | Meaning |
|---|---|
| `name`, `label` | The name the rendition plays under, and its label. |
| `target_bitrate_kbps` | The video bitrate that the config asks for. A copy rendition has none. |
| `bitrate_kbps` | The measured bitrate of all its tracks. |
| `fps` | The measured frame rate of its video. |
| `speed` | Seconds of media written in each second. `1` keeps up with a live source, and a value that stays below `1` falls behind. It is `null` until it is known. |
| `restarts` | How often the transcoder started again. One transcoder encodes every rendition of a stream, so they all show the same number. |
| `tracks` | The rendition's own tracks, as in `tracks` above. |

### Read every stream at once

`GET /api/v1/status` answers the same document for every stream, runtime streams included:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/status | jq -r '.streams[] | [.name, .state, .active_input, (.input_stats | map(.bitrate_kbps) | add)] | @tsv'
```

Ask for it at most once a second, since the numbers change no faster.
To keep a history, scrape the metrics instead.

### Find the metric behind a number

| Status field | Metric |
|---|---|
| `input_stats[].bitrate_kbps` | `rate()` of `openstreamer_stream_input_bytes_total`, times 8 and divided by 1000 |
| `input_stats[].packet_loss` | `openstreamer_stream_input_packets_lost_total` and `openstreamer_stream_input_packets_received_total` |
| `tracks[].bitrate_kbps` | `rate()` of `openstreamer_track_bytes_total` with `hub="source"`, times 8 and divided by 1000 |
| `tracks[].fps` | `rate()` of `openstreamer_track_frames_total` with `hub="source"` and `kind="video"` |
| `renditions[].bitrate_kbps`, `renditions[].fps` | The same two metrics, with the rendition's label as `hub` |
| `sessions` | `openstreamer_stream_sessions` |

[Monitor with Prometheus](monitor-with-prometheus.md#watch-the-inputs-of-a-stream) has queries and alerts for them.

## Check it worked

Read the rate of the active input twice, a few seconds apart:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status | jq '.input_stats[] | select(.state == "active") | .bitrate_kbps'
```

It prints one number above 0, close to the bitrate of the source.

## Troubleshooting

**`input_stats` shows every input as `idle`.**
The stream does not run. Read `state` and `last_error`.

**`packet_loss` is missing.**
The protocol measures none, as UDP, HLS and RTMP do not, or the listening input waits for its publisher.

**`lost` grows on an SRT input.**
Packets arrive later than the SRT latency allows. Raise `latency` in the input's URL, as [Inputs](../reference/inputs.md) describes.

**`speed` stays below 1.**
The transcoder cannot encode the ladder as fast as the source plays. Lower the ladder, or choose a faster `preset`, as [Transcode](transcode.md) describes.

## See also

- [The status route](../reference/api.md#get-api-v1-streams-name-status) and [its list](../reference/api.md#get-api-v1-status).
- [Metrics](../reference/metrics.md#streams) says when each series exists.
- [Switch inputs by hand](switch-inputs-by-hand.md) acts on what the inputs show.
