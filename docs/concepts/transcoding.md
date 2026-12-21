---
title: Transcoding
description: How the transcoder decodes once and encodes each rendition.
type: concept
weight: 30
audience: [operators, developers]
---

A stream with a ladder plays its source as several renditions, each at its own size and bitrate.
This page explains how the server makes them: one transcoder process for each stream, which decodes the source once and encodes every rendition from the same pictures.
[Transcode](../how-to/transcode.md) writes a ladder, and [the config reference](../reference/config.md#streams.transcode.renditions.label) lists its keys.

## Decode once, encode N

The transcoder reads the stream's source hub, and decodes each frame of the source once.
It encodes each rendition from the same decoded pictures, scaled to the rendition's size.
So a ladder of four renditions costs one decode and four encodes, not four of each.

A watermark is drawn once, on the decoded picture, before the ladder.
Every encoded rendition carries it, scaled with the picture.

The audio is encoded once, to AAC, and every rendition carries the same audio.
With `copy: true` in the `audio` block, the source's audio passes through instead.

### Renditions that copy

A rendition with `copy: true` passes the source's video through, with no decode and no encode.
Its frames go from the source hub to the rendition's hub inside the server.

A ladder whose renditions all copy, with audio that copies too, needs no transcoder process at all.
A watermark cannot go with a rendition that copies, since the server would have to draw on a picture it never decodes.

## Shape and rate

Each encoded rendition has its own size and its own framerate, made from the pictures the decoder gives.

### The size

A rendition sets a `height`, a `width` or both.
With one of them, the other side follows from the source, and the picture keeps its aspect ratio.
With both, the rendition is exactly that size, and [`resize_mode`](../reference/config.md#streams.transcode.renditions.resize_mode) says how the source's picture meets it:

| Mode | A 4:3 source in a rendition of 640 by 360 |
|---|---|
| `pad`, the default | 640 by 360: the picture is 480 by 360 in the centre, with black at its left and right. |
| `crop` | 640 by 360: the picture fills the width, and its top and bottom are cut off. |
| `stretch` | 640 by 360: the picture is stretched, so a circle becomes an ellipse. |
| `fit` | 480 by 360: the picture alone, inside the size. |

Every side is an even number of pixels, since the codecs store colour at half the size.

Some sources have pixels that are not square: a broadcast picture of 720 by 576 can stand for a 16:9 screen.
The ratio of such a pixel's sides is the sample aspect ratio, SAR.

- With one side set, the rendition keeps the source's SAR, so it looks the same on a screen. That source at a height of 360 is 450 by 360, shown as 16:9.
- With both sides set, the server scales the picture as a screen shows it, and the rendition has square pixels. That source with `pad` in 960 by 720 is a 16:9 picture with black above and below.

### The framerate

A rendition without a [`framerate`](../reference/config.md#streams.transcode.renditions.framerate) has the source's.
A lower rate drops pictures evenly: at 25 frames per second, a source of 50 loses every other picture.
The pictures that stay keep their times, and the audio is not touched, so the two stay in step.

A rate above the source's encodes at the source's rate. The transcoder never duplicates a picture: a duplicate costs bits, shows nothing new, and no player needs renditions of equal rates.
The server cannot refuse such a rate in the config, since it learns the source's rate only from its pictures.

## Deinterlacing

Some sources, such as broadcast and older cameras, are interlaced: each picture weaves two half pictures, its fields, taken a moment apart.
A screen that shows such a picture whole shows combs on everything that moves.
[`transcode.video.deinterlace`](../reference/config.md#streams.transcode.video.deinterlace) turns the fields back into whole pictures.

The transcoder deinterlaces once, on the decoded picture, before the thumbnail, the watermark and every rendition, so every encoded rendition gets the same pictures.
It uses FFmpeg's bwdif filter, on the processor: the source is decoded there, so a filter on the card would only add two copies of each picture.
Each picture gives one picture, so the framerate stays the source's: a source of 25 interlaced pictures a second gives 25 whole ones.

| Value | What the transcoder does |
|---|---|
| `auto` | It deinterlaces each picture that the source marks as interlaced, in the order of fields the picture gives, and leaves the other pictures as they are. |
| `tff` | It deinterlaces every picture, top field first. |
| `bff` | It deinterlaces every picture, bottom field first. |
| `progressive`, or no value | It deinterlaces nothing. |

`auto` suits most sources. `tff` and `bff` are for a source that does not mark its interlaced pictures, or marks them wrongly.
A rendition that copies is not deinterlaced, since its pictures are never decoded.

## The process

The transcoder runs as its own process, `ostranscoder`, one for each stream that encodes.
It links the FFmpeg libraries, so a fault in a codec ends that one process, and never the server or another stream.

The server finds the binary once, at start: at `server.transcoder.binary`, or else next to its own executable.
On a server without one, the server refuses a stream that encodes, and its answer says that encoding needs the transcoder.

At the same time the server asks the binary once which encoders it has, with `ostranscoder -probe encoders`.
It then refuses a stream with a rendition whose software encoder is missing, and names the encoder.
A rendition for NVENC needs its codec's software encoder too, to fall back to, unless it sets `no_fallback`.
A binary that gives no list within 10 seconds, such as one built without FFmpeg, leaves the encoders unknown. The server then logs a warning and checks no rendition against them.

The server and the process talk over a pair of connected Unix sockets, which the process receives as its file descriptor 3.
No socket file exists on disk, and no other process can connect to it.
Frames travel as length-prefixed messages of a protocol of the repository.
A process that sends a message the server cannot decode is killed.
The process announces the version of that protocol first, and a process of any other version fails the stream's generation.
So the server and `ostranscoder` always come from the same release. [Wire protocol](../reference/wire-protocol.md) describes the messages.

The server passes its own environment on to each process it starts.

### When the process ends

The server watches each process, and starts it again when it ends:

- A process that does not announce itself within 10 seconds of its start is killed.
- A process that takes no input for 10 seconds, while the server has frames to send it, is killed.
- A process that crashes, or that cannot start, is started again after a wait. The wait starts at 250 milliseconds and doubles up to 5 seconds. A process that ran for 30 seconds resets it.

A new process takes over without a rebuild of the stream.
Its renditions start at the next keyframe of the source, as one new epoch, and the outputs keep their players.
The status of the stream counts the processes in `spawns` and `exits`, under `transcoder`.

To stop a process, the server asks it to stop, and kills it 2 seconds later if it has not.

### Damaged input

A damaged frame of the source, such as one from a lossy UDP input, is skipped and counted.
After 50 damaged frames in a row on one decoder, the process gives up and ends, and the server starts a new one.
An error of an encoder ends the process at once.

## Keyframes and alignment

### The server decides the keyframes

The server decides where the renditions key, not the transcoder process and not each encoder.
It marks a picture of the source as it sends it to the process, and every rendition encodes a keyframe at exactly the time of that picture.
A rendition with a lower framerate never drops a marked picture.
Every keyframe closes the group of pictures before it, so a player can start at any of them.

Which pictures it marks is one setting of the whole ladder, [`transcode.video.keyframe_interval_sec`](../reference/config.md#streams.transcode.video.keyframe_interval_sec):

- Without it, the renditions key where the source does. The encoders add no keyframe of their own, apart from one every 600 frames when the source has none for that long.
- With it, the first keyframe is one of the source's, since the decoder can start only there. The next is the first picture at least that many seconds later, and so on.

The interval is in seconds, not in frames: two renditions of different framerates would reach the same number of frames at different times.
It belongs to the ladder, not to one rendition, since a player switches only where every rendition has a keyframe.
A rendition that copies keeps the source's keyframes, so the server refuses an interval beside one.

### Keyframes and segments

HLS and DASH segments start at a keyframe and aim at 2 seconds: the packager closes a segment at the first keyframe at least 2 seconds after its start.
So the interval sets how long a segment is:

| Interval | A segment lasts |
|---|---|
| 1 second | 2 seconds, two groups of pictures. |
| 2 seconds | 2 seconds. |
| 3 to 10 seconds | The interval. |

A keyframe falls on a picture, so an interval that is no whole number of pictures makes a segment up to one picture longer: 10.01 seconds, for 10 seconds at 29.97 frames per second.
When no keyframe comes, the packager cuts a segment after 10 seconds, or 1 second after the interval when that is later.

A player starts some segments behind the live edge, so longer segments mean a longer delay.
A shorter interval costs bitrate, since a keyframe is the largest picture.
Two seconds suits most live streams.

### The rendition delay

The renditions run half a second behind the source, in stream time.
That margin covers the reordering of B-frames by the encoder, so no rendition ever needs a timestamp before its start.
It is also why a rendition has at most 3 B-frames in a row.

### The keyframe barrier

An adaptive player switches between renditions at segment boundaries, so every rendition must start each segment on the same frame.
The transcoder writes one more hub for that, the presentation, which holds every rendition and its audio.

At each keyframe of the renditions, the presentation sets a barrier.
It lets every rendition's frames from before the keyframe out first, then the keyframes of every rendition together, the first rendition's first.
The packager then cuts every rendition at that keyframe.

An encoder trails the source by some frames, more at a lower frame rate.
So the barrier waits for a late rendition: one and a half times the lag it measures, at least 2 seconds and at most 8.
A rendition that misses the barrier anyway is left out of that one segment, and its HLS playlist lists a gap in its place.
The metric `openstreamer_packager_rung_gaps_total` counts such segments, and the server logs a warning, at most once every 10 seconds.

## The names of a laddered stream

A stream with a ladder plays under its own name and under one name for each rendition, `<name>_<label>`.

| Name | Over HLS and DASH | Over the other outputs |
|---|---|---|
| `<name>` | The presentation: every rendition, for the player to choose from. | The first rendition of the ladder. |
| `<name>_<label>` | That one rendition. | That one rendition. |

No player reads the source of a laddered stream.
Another stream can read it, with the input `copy://<name>`.
[Outputs](../reference/outputs.md#the-names-a-stream-plays-under) gives the addresses.

## Live changes

A change of the watermark reaches a running process as one message.
The process swaps the picture at the next decoded frame, with no new keyframe and no new epoch, and a new process starts with the latest watermark.
A watermark that the process cannot draw ends the process, so a stream with a watermark never goes out without it.
[Add a watermark](../how-to/add-a-watermark.md) sets one.

Any other change of the ladder or of its audio rebuilds the stream.

## Thumbnails

The transcoder also takes the thumbnails of a stream: a JPEG picture every `thumbnail.interval_sec` seconds, from the decoded picture before the watermark.
A stream that encodes takes them from the process that encodes it.
A stream that does not encode runs a process of its own for them, which decodes only the keyframes it is sent.
[Make thumbnails](../how-to/make-thumbnails.md) turns them on.

## Encoders

Each rendition names its encoder: the software encoder of its codec by default, or an NVIDIA card's NVENC.
A rendition that cannot open NVENC for its codec falls back to that software encoder, unless it sets `no_fallback`.
One that asks the card for more B-frames than it encodes stays on NVENC, with the most the card does.
[Transcode](../how-to/transcode.md#encode-on-an-nvidia-card) explains the fallback, and [Metrics](../reference/metrics.md#the-transcoder) lists the counters of the transcoder.
