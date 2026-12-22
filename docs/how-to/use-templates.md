---
title: Use templates
description: Share settings between streams with a template.
type: how-to
audience: [operators]
---

A template holds settings that several streams share, such as a ladder, the outputs or a recording.
A stream names the template and leaves out what it takes from it.
This guide writes a template, makes streams inherit from it, overrides and turns off what one stream needs otherwise, and checks what each stream runs.

## Before you begin

- A running server, and a way to edit its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A user of the editor role, to reload the config and read what the streams run.
- `curl` and `jq`.
- For `play_auth`, a `sessions.token_secret` in the config. [Require play tokens](require-play-tokens.md) sets one.
- For a recording, a `dvr.dir`. [Record and play back](record-and-play-back.md) sets one.

## Steps

### Write the template

Add a `templates` section to the config file. Each template has a `name`, and the units its streams share, written as a stream writes them:

```yaml fragment
dvr:
  dir: /var/lib/openstreamer/dvr

templates:
  - name: studio
    transcode:
      renditions:
        - {label: "720", height: 720, bitrate_kbps: 2500}
        - {label: "360", height: 360, bitrate_kbps: 800}
    outputs:
      hls: true
      dash: true
      play_auth: true
    dvr:
      retention_hours: 24
```

A template holds any of these units: `inputs`, `layout`, `audio_language`, `transcode`, `thumbnail`, `dvr`, `live`, `outputs` and `playback_policy`.
The config holds at most 100 templates. A template's name follows the rule of a stream's name, and may equal one.

The server checks each unit of a template by that unit's own rules only.
A rule that spans units, such as 1 to 8 inputs, is checked on each stream that names the template.

### Name the template in the streams

A stream names the template in its `template` key, and leaves out each unit it takes from the template.
Here both streams write only their inputs, and take the ladder, the outputs and the recording of `studio`:

```yaml fragment
templates:
  - name: studio
    transcode:
      renditions:
        - {label: "720", height: 720, bitrate_kbps: 2500}
        - {label: "360", height: 360, bitrate_kbps: 800}
    outputs:
      hls: true
      dash: true
      play_auth: true

streams:
  - name: news
    template: studio
    inputs:
      - url: rtsp://camera.example.net/news
  - name: lobby
    template: studio
    inputs:
      - url: rtsp://camera.example.net/lobby
```

A stream names at most one template, and a template names no other template.
A stream that names a template the config does not have is refused.

### Override a unit

A unit that the stream writes replaces the template's whole unit. Lists are never merged.
The stream `sport` below keeps the template's ladder and outputs, and replaces only its own inputs and its audio:

```yaml fragment
templates:
  - name: studio
    transcode:
      renditions:
        - {label: "720", height: 720, bitrate_kbps: 2500}
        - {label: "360", height: 360, bitrate_kbps: 800}
    outputs:
      hls: true
      dash: true

streams:
  - name: sport
    template: studio
    inputs:
      - url: srt://camera.example.net:9000
    transcode:
      audio:
        bitrate_kbps: 192
```

`transcode` is four units, `renditions`, `audio`, `watermark` and `video`. A stream that writes one of them keeps the template's other three.

`outputs` is one unit, with `play_auth`, `srt_passphrase` and `push` inside it.

> **Caution:** A stream that writes `outputs` loses the template's `play_auth` and `srt_passphrase`. Write them again in the stream's `outputs` to keep them.

### Turn off a unit

To turn off a unit that the template gives, the stream writes the unit's off value, such as `dvr: {}` for no recording or `transcode: {renditions: []}` for no ladder.
[Inheritance](../reference/inheritance.md#units) lists the off value of every unit.

```yaml fragment
dvr:
  dir: /var/lib/openstreamer/dvr

templates:
  - name: studio
    outputs:
      hls: true
    dvr:
      retention_hours: 24

streams:
  - name: lobby
    template: studio
    inputs:
      - url: rtsp://camera.example.net/lobby
    dvr: {}
```

### Apply the config

Reload the file:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The answer lists each stream and how the server applied it.
An edit of a template reaches every stream that takes a unit from it, as the same edit of that stream would: `outputs`, `live` or `rebuild`.
A stream that writes the changed unit itself is `unchanged`.

There is no route of its own for templates. Edit them in the config file, or through `/api/v1/config` as [Use the API](use-the-api.md) shows.

## Check it worked

Read a stream as it runs, with its template filled in:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/news/resolved | jq '{template, transcode, outputs}'
```

The answer holds the ladder and the outputs of `studio`. Its secrets are masked as `xxxxx`.

`GET /api/v1/streams/news` shows the stream as it is written instead, with its `template` key and its inputs only.
The config file keeps that form too: the server never stores a stream with its template filled in.

The status of the stream names its template:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/news/status | jq .template
```

It prints `"studio"`.

## Troubleshooting

**The reload answers 422, and names `template: no template named …` for a stream.**
The stream names a template that the config does not have. A config that removes a template is refused while a stream still names it.

**The reload answers 422, and the error holds `needs transcode.renditions`.**
The stream turns the ladder off with `transcode: {renditions: []}`, but still takes an encoded audio or a watermark from the template. Write `transcode: {renditions: [], audio: {copy: true}}`, and `watermark: {}` too when the template draws one.

**The reload answers 422, and names `inputs: 0 inputs, want 1 to 8` for a stream.**
Neither the stream nor its template has inputs. Give one of them at least one input.

**The reload answers 422, and names `the listen input's app overlaps templates[0] (cams).prefixes[0]`.**
A stream has an RTMP listen input whose app is a prefix of a template. Publish the listen input under another app.

**A stream plays without a token, though its template has `play_auth`.**
The stream writes its own `outputs`, which replace the template's. Add `play_auth: true` to them.

**At the start, the server leaves a template out, and the streams that name it.**
The template failed its checks. `GET /api/v1/config/status` lists each one in `load_errors`, with the reason.

## See also

- [Inheritance](../reference/inheritance.md) lists the units, their off values and the rules on the result.
- [Config file](../reference/config.md#templates.name) has the entries of `templates`.
- [Publish to a template](../tutorials/auto-publish.md) uses a template's `prefixes` to let publishers make streams.
- [Publish paths](../reference/publish-paths.md) lists the paths under a prefix.
