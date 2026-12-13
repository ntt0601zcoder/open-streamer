---
title: Make thumbnails
description: Take a picture of a stream at an interval.
type: how-to
audience: [operators]
---

A thumbnail is a small JPEG picture of a stream's source, taken again at an interval.
The API serves the latest one, so that a dashboard or the console can show what each stream carries.
This guide turns thumbnails on for a stream, and fetches them.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- The transcoder, `ostranscoder`, installed as [Run as a service](run-as-a-service.md) installs it. The transcoder takes the pictures, also for a stream without a ladder.
- A stream with video. The examples use `cam1`.
- `curl`, a user with the `editor` role to change the stream, and a user with the `viewer` role or above to fetch the pictures.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Turn thumbnails on

Add a `thumbnail` block to the stream, with the interval in seconds:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
thumbnail:
  interval_sec: 10
  height: 360
  quality: 90
outputs:
  hls: true
```

| Key | What it sets |
|---|---|
| `interval_sec` | How often a picture is taken, from 1 to 3600 seconds. Without it, or with `0`, the stream takes no thumbnail. |
| `height` | The height of the picture, in pixels: an even number from 2 to 720. The default is 180. The picture is never taller than the source, and its width keeps the source's aspect ratio. |
| `quality` | The JPEG quality, from 1 to 100. The default is 80. |

The picture is of the source, as it is decoded: a watermark is not on it.

### Apply the change

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

A change of the `thumbnail` block rebuilds the stream: the server stops it, and starts it again at once.

### Fetch the latest picture

```sh
curl -u <user>:<password> -o cam1.jpg http://127.0.0.1:8081/api/v1/streams/cam1/thumbnail.jpg
```

- The route answers 404 with `no thumbnail` until the first picture is taken, and for a stream without thumbnails.
- The answer has a `Last-Modified` header, the time the picture arrived, and an `ETag`.
- It has `Cache-Control: no-cache`, so a browser asks again each time.

To fetch a picture only when it changed, send the `ETag` of the last one back:

```sh
curl -u <user>:<password> -H 'If-None-Match: "2-780870"' -o cam1.jpg \
  http://127.0.0.1:8081/api/v1/streams/cam1/thumbnail.jpg
```

The server answers 304, with no body, while the picture is the same.

### Turn thumbnails off

Remove the `thumbnail` block, or set `interval_sec` to `0`, and reload the config.

## Check it worked

Read the stream's status:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status | jq .transcoder.thumbnails
```

The number counts the pictures taken since the stream last started or was rebuilt, and rises about once for each interval.
The counter `openstreamer_transcoder_thumbnails_total` counts them too, by `result`: `ok` for a picture that was made, and `failed` for one that was not.

Open `cam1.jpg` in an image viewer. It shows the stream as it was about one interval ago, or less.

## Troubleshooting

**The server refuses the stream, or leaves it stopped, and says that thumbnails need the transcoder.**
The server found no transcoder at start. Install it, or set `server.transcoder.binary`, and restart the server.

**The route answers 404 for a long time.**
The stream has no picture yet: it has no video, or its input is not active. Read `state` and `tracks` in the stream's status.

**The stream's `last_error` starts with `thumbnailer:`.**
The transcoder that takes the pictures of a stream without a ladder stopped, and the server started it again. The rest of the message says why.

## See also

- [Config file](../reference/config.md#streams.thumbnail.interval_sec) has the keys of `thumbnail`.
- [API](../reference/api.md) has the thumbnail route.
- [Metrics](../reference/metrics.md) lists the transcoder's metrics.
