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
When a rendition crops the picture, the watermark is placed inside the part that all the renditions keep.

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
A rendition that is a copy stays interlaced. A ladder of copies alone still has its thumbnails deinterlaced.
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

### Memory

A process holds the pictures that its decoder and its encoders work on, and little besides.
On a host with 8 processors, a 720p source with H.264 renditions of 720p and 480p holds about 0.4 GB.
A third rendition of 360p adds about 0.05 GB.
Larger pictures and more renditions raise that, and so do more processors: an encoder runs more threads on them, and keeps pictures for each thread.

A process reaches that amount within its first dozen epochs, and stays there, however long it runs.
Each new epoch, such as each loop of a file, closes the decoder and the encoders and opens them again.
The process gives the memory of the closed ones back to the system before it opens the new ones.
A process whose input has stopped keeps its last decoder and encoders, and their memory, until the next epoch starts.
So a transcoded stream that waits for its input, in the state `no_input`, holds as much as one that plays.
Giving the memory back costs about a tenth of a second of processor time at each epoch, and nothing at a picture.

On Linux the process also keeps the C library's allocator, glibc's malloc, to one arena, on any number of processors.
With more arenas, the threads of one epoch do not find the memory that the threads of the last one freed, and the process grows with every epoch.
To choose the number yourself, set `MALLOC_ARENA_MAX`, or `glibc.malloc.arena_max` in `GLIBC_TUNABLES`, to a number above zero in the server's environment: the process then leaves the arenas to it.
[The CLI reference](../reference/cli.md#ostranscoder) lists what the process reads from its environment.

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

HLS and DASH segments start at a keyframe. The packager closes a segment at the first keyframe at least [`live.segment_sec`](../reference/config.md#streams.live.segment_sec) after its start, which is 2 seconds by default.
So a segment lasts the least whole number of intervals that reaches `segment_sec`:

| Interval | A segment of `segment_sec: 2` lasts | Of `segment_sec: 4` | Of `segment_sec: 10` |
|---|---|---|---|
| 1 second | 2 seconds, two groups of pictures | 4 seconds | 10 seconds |
| 2 seconds | 2 seconds | 4 seconds | 10 seconds |
| 3 seconds | 3 seconds | 6 seconds | 12 seconds |
| 10 seconds | 10 seconds | 10 seconds | 10 seconds |

Segments of 1 second need an interval of 1 second.

A keyframe falls on a picture, so an interval that is no whole number of pictures makes a segment up to one picture longer: 10.01 seconds, for 10 seconds at 29.97 frames per second.
When no keyframe comes, the packager cuts a segment after the longest of 10 seconds, twice `segment_sec`, and the interval and 1 second.

A player starts some segments behind the live edge, so longer segments mean a longer delay.
A shorter interval costs bitrate, since a keyframe is the largest picture.
Two seconds suits most live streams. [Set the segment length and the window](../how-to/set-the-segment-length.md) helps to choose.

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

A change of the audio's gain, `gain_db`, reaches it in the same way, and the audio moves to the new level over one frame of sound.

Any other change of the ladder or of its audio rebuilds the stream.

## Thumbnails

The transcoder also takes the thumbnails of a stream: a JPEG picture every `thumbnail.interval_sec` seconds, from the decoded picture before the watermark.
A stream that encodes takes them from the process that encodes it.
A stream that does not encode runs a process of its own for them, which decodes only the keyframes it is sent.
[Make thumbnails](../how-to/make-thumbnails.md) turns them on.

## Encoders

Each rendition has a codec, and an encoder of that codec: the software encoder by default, or an NVIDIA card's NVENC.

| `codec` | Software encoder | NVENC encoder | Profiles, the default first | Levels |
|---|---|---|---|---|
| `h264`, the default | `x264`, libx264 | `h264_nvenc` | `high`, `main`, `baseline` | `3.0` to `5.2` |
| `h265` | `x265`, libx265 | `hevc_nvenc` | `main`, `main10` | `3.0` to `6.2` |
| `av1` | `svtav1`, SVT-AV1 | `av1_nvenc` | `main` | None: the encoder chooses. |

A `main10` rendition carries 10 bits for each sample, every other one 8.
A level is a promise to the player, written in the stream: the encoder never lowers a size, a framerate or a bitrate to keep it.
`baseline` and AV1 have no B-frames.
[The config reference](../reference/config.md#streams.transcode.renditions.profile) lists every value, and the presets of each encoder.

### Options that the encoders check

The transcoder hands each encoder the options of its rendition, and checks that the encoder took them all.
An option that an encoder does not take fails the encoder's opening, as a refused NVENC does, in place of a rendition encoded without it.
The libraries report such an option in different ways: libx264 and NVENC leave it unused, SVT-AV1 fails, and libx265 only prints a warning, which the transcoder reads.
Since the server checks every value when the config is written, such a failure points at a fault of the server or of the encoder library. Its details go to the server's log, never to an answer of the API.

### NVENC and its fallback

What a card encodes depends on the card.
The transcoder learns it when it opens the encoder, and the server asks it once of a binary, at start, with `ostranscoder -probe encoders`: that list says which encoders are built in, not which a card opens.
`ostranscoder -probe nvenc h265`, for one codec, opens the card's encoder, and says whether it opened and with how many B-frames. [Transcode](../how-to/transcode.md#encode-on-an-nvidia-card) runs it.

- A rendition that cannot open NVENC for its codec falls back to that codec's software encoder, with its default preset. It counts in `encoder_fallbacks` of the stream's status. Each rendition falls back on its own, so on a card without AV1, an AV1 rendition goes to SVT-AV1 while the H.264 ones stay on the card.
- With `no_fallback`, the whole ladder stops instead, and the server starts it again after a wait. It counts in `encoder_refusals`.
- A card may encode a codec with fewer B-frames than a rendition asks for. The rendition then stays on the card, with the most B-frames the card encodes, and counts in `bframes_capped`. The transcoder learns that most once for each codec, and logs it once. Falling back for that would move every such rendition to the processor for no gain in what a player sees.

[Metrics](../reference/metrics.md#the-transcoder) lists the counters of the transcoder.

## Codecs and outputs

An output carries a codec only when its format and its players do. For the three codecs of a rendition:

| Output | H.264 | H.265 | AV1 |
|---|---|---|---|
| HLS, fragmented MP4 (`cmaf/`) | Yes | Yes, as `hvc1` | Yes, as `av01` |
| HLS, MPEG-TS (`hls/`) | Yes | Yes, but Safari and hls.js do not play it | No: the rendition is left out |
| DASH | Yes | Yes, as `hvc1` | Yes, as `av01` |
| Recordings | Yes | Yes | Yes |
| HTTP-TS, SRT | Yes | Yes | No |
| RTMP, and its push | Yes | Yes, over Enhanced RTMP | Yes, over Enhanced RTMP |
| RTSP | Yes | Yes | No |

AV1 has no place in MPEG-TS: a way to carry it is drafted, but no common player, ffmpeg 6.1 or VLC 3 among them, reads it. Nor does the server send AV1 over RTP, which RTSP needs, and ffmpeg before 7.1 and VLC 3 could not read it.

One rule covers every output:

- When the server knows the codec as the stream is written, which it does for every encoded rendition, it refuses an output that cannot carry the codec in any of its forms. The answer is a 422 that names the output and the codec, so no player meets a broken stream.
- One switch, `hls`, turns on two forms, and only its MPEG-TS form cannot carry AV1. Refusing the switch would keep AV1 out of HLS altogether, so the MPEG-TS form leaves the AV1 renditions out instead, and `cmaf/` lists them.
- A codec that shows only while the stream runs, such as that of an input that copies an AV1 rendition of another stream, cannot be refused when the stream is written. An output then leaves out the track it cannot carry, and each session of HTTP-TS, SRT or RTSP logs one warning that names the output and the codec.

For H.265, a player of Apple's needs the `hvc1` form of fragmented MP4, so Safari plays an H.265 rendition from `cmaf/` only.
The playlists of every encoded rendition say that each segment starts on a picture that needs no other, `EXT-X-INDEPENDENT-SEGMENTS`, since the encoders start each group of pictures with one.
A `copy` rendition has the source's own keyframes, so a ladder with one says it only for an H.264 source, and only while every segment listed starts on an IDR picture.
[Outputs](../reference/outputs.md#the-codecs-each-output-carries) gives the addresses, and [Play a stream](../how-to/play-a-stream.md#play-h.265-and-av1) the players.
