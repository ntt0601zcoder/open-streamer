---
title: Inheritance
description: What a stream takes from its template.
type: reference
audience: [operators]
---

A stream that names a template in its `template` key takes from that template each unit it leaves out.
This page lists the units, the value that turns each one off, and the rules the server checks on the result.
[Use templates](../how-to/use-templates.md) puts them to use, and the [config reference](config.md#templates.name) lists the keys of a template.

## How a stream inherits

- A stream names at most one template, and a template names none: templates do not chain.
- `name`, `title`, `description`, `tags`, `disabled` and `template` are always the stream's own. A template refuses the keys `title`, `description` and `tags`.
- A unit that the stream writes replaces the template's whole unit, with no exception. A unit that the stream leaves out comes from the template, whole.
- Lists are never merged. A stream that writes `inputs` or `transcode.renditions` replaces the template's whole list.
- The server fills the template in each time it reads the stream, on a copy, and never stores the result.

The config file, `GET /api/v1/streams`, `GET /api/v1/streams/<name>` and the stream's `ETag` keep the stream as it is written, with its `template` key.
`GET /api/v1/streams/<name>/resolved` shows the stream as it runs, with the template filled in and its secrets masked, and has no `ETag`.
`GET /api/v1/streams/<name>/status` names the stream's template in `template`.

## Units

To turn off a unit that the template gives, the stream writes the unit's off value.

| Unit | The stream writes it when | Off value | What the off value does |
|---|---|---|---|
| `inputs` | the list is not empty | None | A stream that writes no inputs runs its template's. |
| `layout` | the list is not empty | `layout: [video, audio]` | Both tracks, as with no layout. |
| `audio_language` | the key is there, `""` included | `audio_language: ""` | No language is declared. |
| `transcode.renditions` | the key is there, `[]` included | `transcode: {renditions: []}` | No ladder: no transcoder runs, and the source is served as it comes. |
| `transcode.audio` | the key is there | `transcode: {audio: {copy: true}}` | The source's audio, copied. |
| `transcode.watermark` | the key is there | `transcode: {watermark: {}}` | No watermark. |
| `transcode.video` | the key is there | `transcode: {video: {}}` | No deinterlacing, and keyframes where the source has them. |
| `thumbnail` | the key is there | `thumbnail: {}` | No thumbnail: one is made only with `interval_sec` above 0. |
| `dvr` | the key is there | `dvr: {}` or `dvr: {retention_hours: 0}` | No recording. |
| `live` | the key is there | `live: {}` | The default segments: 2 seconds, and 6 of them listed. |
| `outputs` | the key is there | `outputs: {}` | Every output off, no push and no protection. |
| `playback_policy` | the key is there, `""` included | `playback_policy: ""` | No playback policy: the viewers are judged by `outputs` alone. |

An empty `inputs` or `layout` list is the same as no list: the stream takes the template's.
`inputs` has no off value, because a stream runs with at least one input.
`playback_policy` must name a policy that the config keeps, both in a template and in a stream that writes it.

### The `transcode` block

The `transcode` block is four units, never one: `renditions`, `audio`, `watermark` and `video`.
A stream that writes one of them keeps the template's other three.
So a stream that writes `transcode: {audio: {copy: true}}` under a template with renditions keeps the template's renditions, watermark and video settings.

`renditions: []`, `watermark: {}` and `video: {}` are accepted only as off values, since the rules below judge the stream as it runs:

- With no ladder, an audio that is encoded is refused: `transcode.audio: encoding audio needs transcode.renditions; add a copy rendition to keep the source video`.
- With no ladder, a watermark that draws is refused: `transcode.watermark: needs transcode.renditions`.
- With no ladder, a `video` block that is not off is refused: `transcode.video: needs transcode.renditions`.

A stream with renditions and no `audio` encodes AAC with the defaults.
So under a template whose `transcode.audio` encodes, `transcode: {renditions: []}` alone is refused, because the stream still takes that audio.
Turn the ladder off with `transcode: {renditions: [], audio: {copy: true}}` instead.

### The `outputs` block

`outputs` is one unit, with `push`, `play_auth` and `srt_passphrase` inside it.

> **Caution:** A stream that writes `outputs` replaces the template's protection too. Under a template with `play_auth: true` and an `srt_passphrase`, a stream that writes `outputs: {hls: true}` plays with no token and no passphrase, its recording included. Write the protection again in the stream's own `outputs` to keep it.

A stream that leaves `outputs` out plays its SRT output with the template's passphrase, and asks for a token when the template has `play_auth`.
A stream that writes `outputs` has its own passphrase, or none when it writes none, and the same goes for `play_auth`.

## Rules on the stream as it runs

A rule that spans units is checked on each stream with its template filled in, never on the template:

| Rule | The refusal |
|---|---|
| A stream has 1 to 8 inputs. | `inputs: 0 inputs, want 1 to 8` for a stream that writes no inputs under a template that has none. |
| An audio that is encoded, a watermark that draws, or a `video` block that is not off needs renditions. | The three refusals of [the `transcode` block](#the-transcode-block). |
| `transcode.video.keyframe_interval_sec` takes no copy rendition. | `transcode.video.keyframe_interval_sec: a copy rendition keeps the source's keyframes; remove the copy rendition or the interval` |
| An output that is on carries the codec of every rendition, as [Outputs](outputs.md) lists. | `transcode.renditions[0].codec: av1 cannot go out on outputs.srt, which is MPEG-TS; turn outputs.srt off, or encode h264 or h265` |
| The labels in `dvr.renditions` are labels of the ladder, if the stream has one. | `dvr.renditions[0]: "720p" is not a label of transcode.renditions`, for example for a stream that writes its own renditions and takes the template's `dvr`. |
| `audio_language` needs a layout with audio, when the layout is set. | `audio_language: the layout has no audio` |
| `outputs.play_auth` needs `sessions.token_secret`. | `outputs.play_auth: needs sessions.token_secret` |
| A `publish://` input of a stream of the config needs `sessions.token_secret`. | `inputs[0].url: publish:// needs sessions.token_secret` |

The server checks each unit of a template by that unit's own rules only, such as the ranges of the thumbnail.
A template with `prefixes` is also checked as a stream of it alone: its units must make a valid stream.

## An edit of a template

An edit of a template reaches every stream that takes a unit from it.
The server judges each such stream by what differs between the stream as it ran and as it runs now, and applies `outputs`, `live` or `rebuild`, as the same edit of the stream's own keys does.
A stream that writes the changed unit itself is `unchanged`.
A stream whose `template` key names another template is judged the same way.

The runtime streams of a template are judged in the same way, as [Publish paths](publish-paths.md) explains.

## Example

The template `studio` gives a ladder, three outputs with play tokens, and a recording.
`news` takes all of it. `lobby` takes all of it but the recording, which it turns off:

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

streams:
  - name: news
    template: studio
    inputs:
      - url: rtsp://camera.example.net/news
  - name: lobby
    template: studio
    inputs:
      - url: rtsp://camera.example.net/lobby
    dvr: {}
```

`GET /api/v1/streams/lobby/resolved` shows `lobby` with the ladder and the outputs of `studio`, and without a recording.
