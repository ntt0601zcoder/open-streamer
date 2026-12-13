---
title: Rewind a live stream
description: Record a stream with DVR and play it back from the past.
type: tutorial
weight: 40
audience: [users, operators]
---

A stream with DVR records what it plays, and keeps the recording for a number of hours.
A player then watches the stream as it was some time ago, or plays a fixed range of it, while the stream goes on live.
This tutorial records the stream `demo`, and plays it back twice: with a delay, and as a range of one minute.

## Objectives

- Give the server a directory for recordings, and turn on DVR for a stream.
- Read what the stream has recorded through the API.
- Play the recording one minute behind live.
- Play a closed range of one minute from the recording.

## Before you begin

- The server of [Getting started](../getting-started/_index.md), with its config file, `openstreamer.yaml`. This tutorial restarts it.
- FFmpeg's `ffprobe` and `ffplay`, `curl`, and the user and password of the config.
- A user that may run `sudo`, to make the directory of the recordings.

Run the commands from the directory that holds `openstreamer.yaml`.

## Make the directory of the recordings

The server keeps every recording in one directory, which it makes at start, with any parent it lacks.
The server runs as your user, so make the parent directory, owned by you:

```sh
sudo install -d -o "$(id -un)" -m 0750 /var/lib/openstreamer
```

## Turn on DVR

In `openstreamer.yaml`, add the `dvr` section, and replace the `streams` section with this one:

```yaml fragment
dvr:
  dir: /var/lib/openstreamer/dvr
streams:
  - name: demo
    inputs:
      - url: publish://
      - url: movies://demo.mp4
    dvr:
      retention_hours: 1
    outputs:
      hls: true
      dash: true
```

| Key | Meaning |
|---|---|
| `dvr.dir` | The directory of the server's recordings. Without it no stream records. |
| `streams.dvr.retention_hours` | How long the stream's recording is kept, in hours. The stream records while it runs. |

The server reads `dvr.dir` only when it starts, so restart it.
Press Ctrl+C in the terminal of the server, then start it again:

```sh
chmod 600 openstreamer.yaml
openstreamer -config openstreamer.yaml
```

The stream starts again, and records from its first segment.
The recording is the stream's fragmented MP4 segments, the ones that `/live/demo/cmaf/master.m3u8` and `/live/demo/cmaf/index.mpd` list. The `.ts` segments of `/live/demo/hls/index.m3u8` are not recorded.

## Read the recording

Wait three minutes, so that the recording holds something to rewind into. Then ask the API what the stream has recorded:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/demo/dvr
```

The answer is one line of JSON. These fields say that the recording grows:

| Field | Value |
|---|---|
| `recording` | `true`: media arrives, and the server writes it. |
| `ranges` | The times that are recorded, each a `from` and a `to`. The last `to` follows the clock. |
| `segments` | The number of segments in the recording, one every 2 seconds. |

## Play one minute behind live

A recording plays under `/dvr/` on the media listener. `delay` puts the edge of the playlist that many seconds behind now:

```sh
ffplay "http://127.0.0.1:8080/dvr/demo/index.m3u8?delay=60"
```

The window shows the stream as it was 60 seconds ago, and goes on playing.
Without `delay`, the playlist ends at now, and reaches 30 minutes back.

## Play a range

`from` and `dur` ask for a fixed range: a start time, in Unix seconds, and a length in seconds.
Play the minute that started two minutes ago:

```sh
FROM=$(( $(date +%s) - 120 ))
ffplay "http://127.0.0.1:8080/dvr/demo/index.m3u8?from=$FROM&dur=60"
```

The range plays to its end and stops, as a file does. The same address gives the same minute until the recording ages out of the retention.
A range that reaches past what is recorded gets a redirect to the part that is.

The DASH manifest of the recording, `/dvr/demo/index.mpd`, takes the same queries.

## Check it worked

1. The delayed playlist plays. `ffprobe` reads it:

   ```sh
   ffprobe -v error -show_entries program_stream=codec_name -of csv=p=0 "http://127.0.0.1:8080/dvr/demo/index.m3u8?delay=60"
   ```

   It prints `aac` and `h264`.
2. The range lasts one minute. Ask `ffprobe` for its duration:

   ```sh
   ffprobe -v error -show_entries format=duration -of csv=p=0 "http://127.0.0.1:8080/dvr/demo/index.m3u8?from=$FROM&dur=60"
   ```

   It prints about `60`. The range starts and ends on whole segments, so it may run a segment longer.

## Troubleshooting

**The playlist answers 404.** Nothing was recorded in the window or the range that you asked for. A `delay` that reaches before the first segment of the recording gets 404 too. Wait until the recording is longer than the delay.

**The `dvr` route answers `"recording":false`.** The stream does not run, or the server started without `dvr.dir`. Then the status of the stream holds `dvr: the server runs without dvr.dir` in `last_error`. Restart the server.

**The server does not start, and its line holds `dvr: open: permission denied`.** The server could not make or write the directory of `dvr.dir`. Check that `/var/lib/openstreamer` exists and that you own it.

## Clean up

Close `ffplay`. Then stop the server with Ctrl+C, and remove the `dvr` section and the stream's `dvr` block from `openstreamer.yaml`.
Turning DVR off deletes nothing, so remove the recordings while the server is stopped, and start the server again:

```sh
rm -r /var/lib/openstreamer/dvr
openstreamer -config openstreamer.yaml
```

When you no longer want the directory, remove it too, with `sudo rmdir /var/lib/openstreamer`.

## What's next

- [Record and play back](../how-to/record-and-play-back.md) covers retention, size caps and the timeline of a recording.
- [Outputs](../reference/outputs.md#recordings) lists the queries of a recording.
- [Protect a stream](protect-a-stream.md) asks for a token, which a recording asks for too.
