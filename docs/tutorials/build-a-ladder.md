---
title: Build a ladder
description: Transcode one input into several renditions and play them as adaptive bitrate.
type: tutorial
weight: 10
audience: [operators]
---

A ladder is a list of renditions: encodes of one stream at several sizes and bitrates.
A player that adapts to its bandwidth picks the rendition that fits, and moves up or down the ladder as the bandwidth changes.
This tutorial gives the stream `demo` a ladder of three renditions, and plays them over HLS and DASH.

## Objectives

- Add a ladder of three renditions to a stream.
- Apply the edit with a reload of the config file.
- Read the HLS playlist that lists the renditions, and play the ladder as adaptive bitrate.
- Play one rendition on its own.

## Before you begin

- The server of [Getting started](../getting-started/_index.md), running, with its config file, `openstreamer.yaml`.
- The transcoder, installed as [Install](../getting-started/install.md#build-the-transcoder) shows. The server looks for it when it starts, so restart the server if you installed the transcoder after that.
- FFmpeg's `ffprobe` and `ffplay`, `curl`, and the user and password of the config.

Run the commands from the directory that holds `openstreamer.yaml`.

## Add the ladder

In `openstreamer.yaml`, replace the `streams` section with this one:

```yaml fragment
streams:
  - name: demo
    inputs:
      - url: publish://
      - url: movies://demo.mp4
    transcode:
      renditions:
        - label: 720p
          height: 720
          bitrate_kbps: 2500
        - label: 480p
          height: 480
          bitrate_kbps: 1200
        - label: 360p
          height: 360
          bitrate_kbps: 600
    outputs:
      hls: true
      dash: true
```

The `transcode` block is the new part. Each rendition has:

| Key | Meaning |
|---|---|
| `label` | The rendition's name. The rendition plays under the stream's name, an underscore and the label, such as `demo_720p`. |
| `height` | The height of the picture, in pixels. The width follows the source's aspect ratio. |
| `bitrate_kbps` | The video bitrate, in kilobits per second. |

The transcoder decodes the input once and encodes every rendition from it, with `x264` unless a rendition names another encoder.
The audio is encoded to AAC once, and every rendition carries it.

Check that the file's mode is still 0600, since some editors change it when they save:

```sh
chmod 600 openstreamer.yaml
```

## Apply the edit

Ask the server to read the file again:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The answer says what the reload did to each stream that changed:

```json
{"streams":[{"name":"demo","applied":"rebuild"}],"restart_required":[],"etag":"\"…\""}
```

A new ladder is a `rebuild`: the server stops `demo`, starts the transcoder for it, and builds the stream again. Its players reconnect.
Every write to the API needs an `X-Requested-By` header, with any value.

## Read the playlist of the ladder

Fetch the HLS playlist of `demo`:

```sh
curl http://127.0.0.1:8080/live/demo/hls/index.m3u8
```

It now lists the three renditions, in the order of the config, each with its bandwidth, its size and its codecs:

```text
#EXTM3U
#EXT-X-VERSION:3
#EXT-X-INDEPENDENT-SEGMENTS
#EXT-X-STREAM-INF:BANDWIDTH=3325344,RESOLUTION=1280x720,CODECS="avc1.64001F,mp4a.40.2"
v0.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=1574688,RESOLUTION=854x480,CODECS="avc1.64001F,mp4a.40.2"
v1.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=834720,RESOLUTION=640x360,CODECS="avc1.64001E,mp4a.40.2"
v2.m3u8
```

The bandwidths are measured, so yours differ.
A player reads this playlist first, then the playlist of the rendition it chooses.

The DASH manifest, `http://127.0.0.1:8080/live/demo/cmaf/index.mpd`, lists the same three renditions, and one audio track.

## Play the ladder

Open the stream in the console, at `http://127.0.0.1:8081/console/`.
Its player adapts: it starts on one rendition, and moves to the largest one that its bandwidth allows.

`ffplay` does not adapt, but it plays the ladder's address too:

```sh
ffplay http://127.0.0.1:8080/live/demo/hls/index.m3u8
```

## Play one rendition

Each rendition also plays on its own, under its name, on every output that the stream has on:

```sh
ffplay http://127.0.0.1:8080/live/demo_360p/hls/index.m3u8
```

The window shows the picture at 640 by 360.

## Check it worked

List the video tracks of the ladder's playlist:

```sh
ffprobe -v error -select_streams v -show_entries program_stream=width,height -of csv=p=0 http://127.0.0.1:8080/live/demo/hls/index.m3u8
```

`ffprobe` reads each rendition as a program of its own. It prints the size of each, with an empty line after each program:

```text
1280,720

854,480

640,360
```

Then read the status of the stream:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/demo/status
```

| Field | Value |
|---|---|
| `served` | `["demo","demo_720p","demo_480p","demo_360p"]`: the stream's own name and one name for each rendition. |
| `transcoder` | The transcoder of the stream, with its process ID in `pid`, and `spawns` at 1. |

## Troubleshooting

**The reload answers `invalid_spec`, and says that encoding needs the transcoder.** The server found no `ostranscoder` next to its binary when it started. It changed nothing, and `demo` plays as before. Install the transcoder, restart the server, and reload.

**The reload answers `invalid_config`.** The server refused the new file, and changed nothing. The answer names the key and the reason. A label is lower-case letters, digits and hyphens, and a height is an even number.

## Clean up

Remove the ladder: put back the `streams` section of [Write a first config](../getting-started/first-config.md#write-the-config-file), without the `transcode` block, and reload:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The answer says `rebuild` again, and the server stops the stream's transcoder.

## What's next

- [Transcode](../how-to/transcode.md) covers every key of a ladder, the audio and NVENC.
- [Protect a stream](protect-a-stream.md) asks the players of `demo` for a token.
- [Transcoding](../concepts/transcoding.md) explains how the transcoder works.
