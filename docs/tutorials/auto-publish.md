---
title: Publish to a template
description: Let publishers create streams under a template's prefix.
type: tutorial
weight: 30
audience: [operators]
---

A template with a prefix makes a stream for each publisher that publishes under that prefix.
Such a stream is a runtime stream: it lives in memory only, plays like any other stream, and ends when its publisher has gone.
This tutorial adds a template with the prefix `cams`, publishes a camera of your own to it with `ffmpeg`, and plays the stream that the server makes.

## Objectives

- Add a template with a prefix, which asks each publisher for a publish token.
- Sign a publish token, and publish under the prefix.
- Play the runtime stream, and see a publisher without a token refused.
- See the runtime stream end after its publisher stops.

## Before you begin

- The server of [Getting started](../getting-started/_index.md), running, with its config file, `openstreamer.yaml`. Its RTMP listener takes the publishers, and its `sessions.token_secret` signs the tokens.
- FFmpeg's `ffmpeg`, `ffprobe` and `ffplay`, `curl`, and the user and password of the config.
- A second terminal for `ffmpeg`, beside the one where you type the other commands.

Run the commands from the directory that holds `openstreamer.yaml`.

## Add the template

Add this section to `openstreamer.yaml`, and leave the rest of the file as it is:

```yaml fragment
templates:
  - name: cams
    prefixes: [cams]
    publish_auth: true
    inputs:
      - url: publish://
    outputs:
      hls: true
```

| Key | Meaning |
|---|---|
| `name` | The template's name. A stream of the config may also name it, to inherit its settings. |
| `prefixes` | The paths that publishers publish under. A publisher to `cams/cam1` makes the stream `cams-cam1`. |
| `publish_auth` | Each publisher must give a publish token of the stream it makes. |
| `inputs` | The input of each stream the template makes: its publisher. |
| `outputs` | The outputs of each stream the template makes. |

Apply the edit:

```sh
chmod 600 openstreamer.yaml
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

No stream of the config names the template, so the answer lists `demo` as `unchanged`.

## Publish under the prefix

The stream that a publisher to `cams/cam1` makes is named `cams-cam1`, and its publish token is for that name.
In the second terminal, sign the token:

```sh
TOKEN=$(openstreamer sign-token -config openstreamer.yaml -stream cams-cam1 -ttl 1h -action publish)
```

Then publish a test picture to `cams/cam1`:

```sh
ffmpeg -re -f lavfi -i smptebars=size=1280x720:rate=30 -re -f lavfi -i sine=frequency=1000:sample_rate=48000 -c:v libx264 -preset veryfast -pix_fmt yuv420p -g 60 -c:a aac -f flv "rtmp://127.0.0.1:1935/cams/cam1?token=$TOKEN"
```

The server checks the token, makes the stream `cams-cam1` from the template, and gives it the publisher. `ffmpeg` runs until you stop it.

## Play the runtime stream

The runtime stream plays at the same addresses as a stream of the config:

```sh
ffplay http://127.0.0.1:8080/live/cams-cam1/hls/index.m3u8
```

The list of streams shows it apart from the streams of the config, under `runtime`:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams
```

The config file does not change: a runtime stream is never written to it.

## See a publisher refused

Publish to `cams/cam2` without a token:

```sh
ffmpeg -re -f lavfi -i smptebars=size=640x360:rate=30 -c:v libx264 -t 5 -f flv rtmp://127.0.0.1:1935/cams/cam2
```

`ffmpeg` fails at once: the server answers that the stream is not available, and makes no stream `cams-cam2`.
The server counts the refusal in the metric `openstreamer_publish_refused_total`, and logs nothing about it.

## Check it worked

1. Read the status of the runtime stream:

   ```sh
   curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cams-cam1/status
   ```

   `state` is `running`, `runtime` is `true` and `template` is `cams`.
2. `ffprobe` reads its HLS:

   ```sh
   ffprobe -v error -show_entries program_stream=codec_name -of csv=p=0 http://127.0.0.1:8080/live/cams-cam1/hls/index.m3u8
   ```

   It prints `h264` and `aac`.
3. Stop the `ffmpeg` that publishes to `cams/cam1`, with Ctrl+C in its terminal. About 30 seconds later the stream ends, and its status answers 404.

## Troubleshooting

**`ffmpeg` fails at once, with a token.** The token is for another name, or for the action `play`. The name of the stream is the prefix and the segment, joined by a hyphen: a publisher to `cams/cam1` needs a token of `cams-cam1`.

**The reload answers `invalid_config`, and names `templates[0].prefixes`.** A prefix may not overlap the app of a listener, which is `live` unless the config sets another, or another template's prefix.

## Clean up

Stop every `ffmpeg` that publishes. Remove the `templates` section from `openstreamer.yaml`, and reload:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

A template that is gone ends the streams that its prefix made, if any still run.

> **Caution:** A template without `publish_auth` lets anyone who reaches the RTMP, RTSP or SRT listener make streams. The server then asks for `max_streams`, which caps how many streams the template makes at once.

## What's next

- [Use templates](../how-to/use-templates.md) shares settings between streams of the config too.
- [Publish to the server](../how-to/publish-to-the-server.md) publishes over SRT and RTSP as well.
- [Publish paths](../reference/publish-paths.md) lists every path a publisher may use.
