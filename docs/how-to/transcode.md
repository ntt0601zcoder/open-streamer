---
title: Transcode
description: Encode a stream into renditions with the transcoder.
type: how-to
audience: [operators]
---

A stream plays its source as it arrives, unless it has a ladder.
A ladder is a list of renditions: the transcoder decodes the source once, and encodes each rendition at its own size and bitrate.
This guide checks the transcoder, writes a ladder, sets the shape and the rate of its renditions, deinterlaces the source, encodes H.265 and AV1, chooses the audio, and encodes on an NVIDIA card.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- The transcoder, `ostranscoder`, installed as [Run as a service](run-as-a-service.md) installs it.
- A stream that plays. The examples use `cam1`, which reads a camera over RTSP.
- `curl` and `jq`, and a user with the `editor` role.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.
- To encode on an NVIDIA card: the card and its driver on the server's host.

## Steps

### Check that the server has a transcoder

The transcoder is a separate program, `ostranscoder`: the server runs one transcoder process for each stream that encodes.
The server looks for it once, at start:

- at the path of [`server.transcoder.binary`](../reference/config.md#server.transcoder.binary), when the config sets it;
- otherwise next to its own executable.

Check that the transcoder runs:

```sh
ostranscoder -version
```

It prints one line that starts with `ostranscoder wire`.
To name the transcoder in the config, set the key, and restart the server:

```yaml fragment
server:
  transcoder:
    binary: /usr/local/lib/openstreamer/ostranscoder
```

The file must exist when the server starts, be a regular file and be executable.
The key is restart-required: a reload stores it, and lists it in `restart_required`, until the restart.

### Write the ladder

Add a `transcode` block with the renditions to the stream:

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
      max_bitrate_kbps: 1500
outputs:
  hls: true
  dash: true
```

Each encoded rendition sets these keys:

| Key | What it sets |
|---|---|
| `label` | The rendition's name: a lower-case letter or a digit, then up to 62 lower-case letters, digits and `-`, and not a Windows device name such as `con`, `nul`, `com1` or `lpt9`. Each label of a stream is unique. |
| `height` | The height of the picture, in pixels: an even number from 2 to 4320. Without a `width`, the width keeps the source's aspect ratio. |
| `width` | Optional: the width of the picture. [Set the size and the resize mode](#set-the-size-and-the-resize-mode) uses it. |
| `framerate` | Optional: the frames per second. [Lower the framerate](#lower-the-framerate) uses it. |
| `bitrate_kbps` | The target bitrate of the video, in kilobits per second. |
| `max_bitrate_kbps` | Optional: the peak bitrate. Without it, the peak is the target. |
| `b_frames` | Optional: the B-frames in a row, at most 3. Without it the encoder uses 2, and `0` turns them off. |
| `preset` | Optional: the encoder's preset. Without it, libx264 and libx265 use `veryfast`, and SVT-AV1 `10`. |
| `codec` | Optional: `h264`, the default, `h265` or `av1`. [Encode H.265 and AV1](#encode-h.265-and-av1) uses it. |
| `profile`, `level` | Optional: the profile and the level of the codec, such as `main` and `"4.1"`. |

A stream has at most 8 renditions.
Order the renditions with care: the stream's own name plays the first one on the outputs that carry one picture.

### Keep the source's picture as a rendition

A rendition with `copy: true` passes the source's video through, with no encode.
It sets nothing but its label:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: source
      copy: true
    - label: 480p
      height: 480
      bitrate_kbps: 1200
outputs:
  hls: true
```

A stream with a watermark cannot hold a copy rendition, since the watermark is drawn on every picture.

### Set the size and the resize mode

A rendition with a `width` alone keeps the source's aspect ratio, as one with a `height` alone does.
With both, the picture is exactly that size, and `resize_mode` says how the source meets it.
This ladder has one rendition padded with black to 16:9, and a square one cut from the centre of the picture:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 720p
      width: 1280
      height: 720
      resize_mode: pad
      bitrate_kbps: 2500
    - label: square
      width: 480
      height: 480
      resize_mode: crop
      bitrate_kbps: 1000
outputs:
  hls: true
```

The modes are `pad`, which is the default, `crop`, `stretch` and `fit`. [Transcoding](../concepts/transcoding.md#the-size) shows what each one does to a picture.
The server refuses a `resize_mode` on a rendition that sets only one side.

### Lower the framerate

A rendition with a `framerate` below the source's drops pictures evenly.
Give the small renditions of a source of 50 frames per second half its rate:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 720p50
      height: 720
      bitrate_kbps: 4000
    - label: 480p25
      height: 480
      framerate: 25
      bitrate_kbps: 1200
outputs:
  hls: true
```

Write a rate with a decimal point in quotes, such as `framerate: "29.97"`, or as a fraction, such as `framerate: 30000/1001`.
A rate above the source's has no effect: the rendition has the source's rate, since no picture is ever repeated.

### Set the keyframe interval

Without an interval, the renditions have a keyframe wherever the source has one.
Set one for a source whose keyframes are rare or irregular, or to choose how long the HLS and DASH segments are.
The key is in the `video` block, and holds for the whole ladder:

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
    keyframe_interval_sec: 2
outputs:
  hls: true
  dash: true
```

The interval is a whole number of seconds, from 1 to 10.
A segment lasts at least [`live.segment_sec`](../reference/config.md#streams.live.segment_sec), 2 seconds by default, so an interval above it makes longer segments, and players start further behind the live edge.
A ladder with a copy rendition takes no interval, since a copy keeps the source's keyframes.

### Deinterlace the source

A source whose pictures are interlaced, such as a broadcast feed, shows combs on everything that moves.
Have the transcoder deinterlace it before it encodes. The key is in the `video` block too, and holds for every rendition:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 576p
      height: 576
      bitrate_kbps: 1500
  video:
    deinterlace: auto
outputs:
  hls: true
```

`auto` deinterlaces the pictures that the source marks as interlaced. For a source that does not mark them, write `tff` or `bff`, for top or bottom field first. [Deinterlacing](../concepts/transcoding.md#deinterlacing) explains the values.

### Encode H.265 and AV1

A rendition with `codec: h265` is encoded by libx265, and one with `codec: av1` by SVT-AV1, unless it sets `encoder: nvenc`.
Both need a lower bitrate than H.264 for the same picture, but not every player decodes them.
This ladder has two H.265 renditions, the first with 10 bits for each sample:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 1080p
      codec: h265
      profile: main10
      level: "4.1"
      height: 1080
      bitrate_kbps: 3000
    - label: 720p
      codec: h265
      height: 720
      bitrate_kbps: 1500
outputs:
  hls: true
  dash: true
  rtsp: true
```

Every output carries H.265. Safari and hls.js play it from `cmaf/master.m3u8` only, not from `hls/index.m3u8`.

AV1 goes out over HLS's fragmented MP4 form, DASH, RTMP and the recordings, and not over MPEG-TS or RTSP.
Give AV1 to the players that decode it, beside an H.264 rendition for the others:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 720p
      height: 720
      bitrate_kbps: 2500
    - label: 720p-av1
      codec: av1
      height: 720
      bitrate_kbps: 1200
outputs:
  hls: true
  dash: true
  rtmp: true
```

The server refuses this stream with `httpts`, `srt` or `rtsp` on: its answer, 422, names the output and the codec.
`hls/index.m3u8` of `cam1` lists the H.264 rendition alone, and `cmaf/master.m3u8` lists both.
[Codecs and outputs](../concepts/transcoding.md#codecs-and-outputs) gives the reasons, and [Play a stream](play-a-stream.md#play-h.265-and-av1) the address for each player.

### Set the same keys over the API

The body of a `PUT` holds the same keys in JSON.
In JSON a `framerate` is always a string. Save this stream as `cam1.json`:

```json stream
{
  "name": "cam1",
  "inputs": [{"url": "rtsp://camera.example.net/stream1"}],
  "transcode": {
    "renditions": [
      {"label": "720p", "width": 1280, "height": 720, "resize_mode": "pad", "bitrate_kbps": 2500},
      {"label": "480p", "height": 480, "framerate": "25", "bitrate_kbps": 1200}
    ],
    "video": {"keyframe_interval_sec": 2, "deinterlace": "auto"}
  },
  "outputs": {"hls": true, "dash": true}
}
```

Send it:

```sh
curl -u <user>:<password> -X PUT http://127.0.0.1:8081/api/v1/streams/cam1 \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/json' \
  --data-binary @cam1.json
```

A `PUT` replaces the whole stream, and applies at once: the reload below is for a change of the config file.

### Choose the audio

Every rendition carries the same audio.
Without an `audio` block, the transcoder encodes the source's audio to AAC at 128 kilobits per second, 48000 hertz and 2 channels.
Set the keys that differ:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 720p
      height: 720
      bitrate_kbps: 2500
  audio:
    bitrate_kbps: 96
    channels: 1
outputs:
  hls: true
```

`channels` is 1, 2, 6 or 8.
To make a quiet source louder, or a loud one quieter, add `gain_db`, from -30 to 30 decibels in steps of 0.1: `gain_db: 6` doubles the level.
A gain that is too high distorts the peaks, so raise it in small steps. A change of `gain_db` alone is applied to the running stream, with no break.
To keep the source's audio as it is, write `copy: true` in the `audio` block instead.

### Encode on an NVIDIA card

A rendition with `encoder: nvenc` is encoded by the card's NVENC encoder of its [`codec`](../reference/config.md#streams.transcode.renditions.codec), with the presets `p1` to `p7`. The default is `p4`.

Not every card encodes every codec. Ask yours, with a free encode session on the card:

```sh
ostranscoder -probe nvenc h264
ostranscoder -probe nvenc h265
ostranscoder -probe nvenc av1
```

Each command prints one line. `ok` means that the card encodes the codec, and `max b-frames` is the most B-frames in a row it opened with, where 3 means at least 3.
A command that exits 4 found that the card has no encoder for the codec. One that exits 3 could not open NVENC, whatever the codec, or could not open the codec's encoder for another reason.
A GTX 1650 of the Turing chip TU117, for example, prints `nvenc h264: ok, max b-frames 3` and `nvenc h265: ok, max b-frames 0`, and exits 4 for `av1`.
[Command line](../reference/cli.md#ostranscoder) lists every probe.

A ladder with an `nvenc` rendition:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 1080p
      height: 1080
      bitrate_kbps: 5000
      encoder: nvenc
      preset: p5
    - label: 720p
      height: 720
      bitrate_kbps: 2500
outputs:
  hls: true
```

When NVENC cannot be opened for its codec, the rendition keeps the codec and falls back to the software encoder of it:

| `codec` | NVENC encoder | Falls back to | With the preset |
|---|---|---|---|
| `h264` | `h264_nvenc` | libx264 | `veryfast` |
| `h265` | `hevc_nvenc` | libx265 | `veryfast` |
| `av1` | `av1_nvenc` | SVT-AV1 | `10` |

Each rendition falls back on its own: on a card with no AV1 encoder, an `av1` rendition goes to SVT-AV1 while the `h264` and `h265` ones stay on the card.
The fallback counts in `encoder_fallbacks` of the stream's status, and in `openstreamer_transcoder_encoder_fallbacks_total`.
A card can refuse a picture size that the codec allows, and that is such a failure. Each card has its own minimum size for each codec: a GTX 1650 refuses an H.265 picture of 64 by 64 pixels or one 32 pixels high, and takes one of 66 by 64.

A card that encodes fewer B-frames than `b_frames` asks for is not a failure: the rendition stays on NVENC, with the most B-frames the card encodes.
It counts in `bframes_capped` of the stream's status, and in `openstreamer_transcoder_bframes_capped_total`.
The GTX 1650 above encodes H.265 without B-frames. An `h265` rendition asks for 2 unless it sets `b_frames`, so there it counts as capped, and has none. Set `b_frames: 0` to ask for none.

To refuse the fallback, add `no_fallback: true` to the rendition.

> **Warning:** A ladder opens all of its renditions or none. When an NVENC rendition with `no_fallback` cannot open its encoder, every rendition of the stream stops, the software ones included. The outputs of the ladder carry nothing until NVENC opens.

The server then starts the transcoder again, after 250 milliseconds, then after waits that double up to 5 seconds.
Each refusal counts in `encoder_refusals` of the stream's status and in `openstreamer_transcoder_encoder_refusals_total`, and `last_error` gives the reason.

### Apply the change

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

A change of the ladder or of the audio rebuilds the stream: the server stops it, and starts it again at once with the new ladder.
[Reload the config](reload-the-config.md) explains the answer.

## Check it worked

Read the stream's status:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status | jq '{state, served, transcoder}'
```

For the first ladder of this guide, the answer is:

```json
{
  "state": "running",
  "served": [
    "cam1",
    "cam1_720p",
    "cam1_480p"
  ],
  "transcoder": {
    "pid": 3311861,
    "spawns": 1,
    "exits": 0,
    "encoder_fallbacks": 0,
    "bframes_capped": 0,
    "encoder_refusals": 0,
    "thumbnails": 0
  }
}
```

`served` lists the names the stream plays under:

- `cam1` plays every rendition over HLS and DASH, for the player to choose from, and the first rendition on the other outputs.
- `cam1_720p` and `cam1_480p` each play one rendition, on every output that is on.

The HLS playlist of `cam1` lists one entry for each rendition. With a source of 1280 by 720 pixels, it reads:

```sh
curl -s http://media.example.net:8080/live/cam1/hls/index.m3u8
```

```text
#EXTM3U
#EXT-X-VERSION:3
#EXT-X-INDEPENDENT-SEGMENTS
#EXT-X-STREAM-INF:BANDWIDTH=3258416,RESOLUTION=1280x720,CODECS="avc1.64001F,mp4a.40.2"
v0.m3u8
#EXT-X-STREAM-INF:BANDWIDTH=1560400,RESOLUTION=854x480,CODECS="avc1.64001E,mp4a.40.2"
v1.m3u8
```

## Troubleshooting

**The stream is `stopped`, and says that encoding needs the transcoder.**
The server found no transcoder at start. Install it, or set `server.transcoder.binary`, and restart the server.

**The server refuses the stream, and names a key of a rendition.**
The message names the stream, the key and the rule that the value breaks, such as `transcode.renditions[1].height: 481, want 0 or an even height from 2 to 4320`.

**`exits` of the status rises, and `last_error` starts with `transcoder:`.**
The transcoder stopped, and the server started it again. `last_error` gives the reason, and the server's log has the transcoder's own messages.

**`encoder_fallbacks` is above 0.**
NVENC could not be opened, and the software encoder took the rendition. Check the card and its driver, the number of encode sessions the card allows, or the smallest picture it takes.
`ostranscoder -probe nvenc` says whether NVENC opens at all, and `ostranscoder -probe nvenc h265` whether it does for one codec, as [Encode on an NVIDIA card](#encode-on-an-nvidia-card) describes.

**`bframes_capped` is above 0.**
The card encodes fewer B-frames than a rendition asks for, which is no failure. Lower the rendition's `b_frames` to the `max b-frames` that the probe of its codec prints.

## See also

- [Config file](../reference/config.md#streams.transcode.renditions.label) has every key of `transcode`.
- [Outputs](../reference/outputs.md#the-names-a-stream-plays-under) lists the names a stream plays under.
- [Add a watermark](add-a-watermark.md) draws a picture or a text on every rendition.
- [Metrics](../reference/metrics.md) lists the transcoder's metrics.
