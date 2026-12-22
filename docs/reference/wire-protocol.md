---
title: Wire protocol
description: The messages between the server and the transcoder.
type: reference
audience: [developers]
---

The server and its transcoder, `ostranscoder`, talk over one socket with the protocol of package `internal/transcode/wire`.
The server side is `internal/transcode`, and the child side is `cmd/ostranscoder`.
Both sides use the same package, so the protocol has no other implementation.

This page describes version 4 of the protocol.
`TestWireDocMatches`, in package `wire`, checks that this line names the package's `Version`, and that the message table below lists exactly the message types of `wire.go`.

## The socket

On a Unix system, the server makes a pair of connected Unix stream sockets for each child.
It passes one end to the child as file descriptor 3, and keeps the other.
The child runs in a process group of its own. The server logs the lines of its stderr, at most 10 a second.
On a system that is not Unix, the server cannot start a child: making a transcoder fails with an error that wraps `errors.ErrUnsupported`.

## Framing

The byte stream is a sequence of records.
Each record is a 4-byte big-endian length, then that many bytes of one envelope.
The length is at most 32 MiB (`MaxMessage`), and a length of 0 is malformed.

The envelope is a protobuf message with exactly one field, written with the length-delimited wire type.
The field's number says which message the field's bytes hold.
A reader refuses an envelope with another wire type, an unknown field number, or bytes after the field.

The messages are coded by hand with `google.golang.org/protobuf/encoding/protowire`.
There is no `.proto` file and no generated code.

## Messages

| Number | Message | Direction | What it does |
|---|---|---|---|
| 1 | `Hello` | Child to host | The first message of a child: the protocol version and its process ID. |
| 2 | `Configure` | Host to child | Sent once, after the Hello: the ladder, the audio encoding, the watermark and the thumbnails. |
| 3 | `Frame` | Both | One access unit. From the host, a source frame. From the child, an encoded frame of one rung, or of the audio. |
| 4 | `Discontinuity` | Host to child | Drain the pipeline, and resume at the next key frame. It has no fields. |
| 5 | `Stats` | Child to host | The child's counters, every second and once more at the end. |
| 6 | `Error` | Child to host | A failure, of one rung or of the whole child. |
| 7 | `Stop` | Host to child | Flush and exit. It has no fields. |
| 8 | `SetWatermark` | Host to child | Replace the watermark of a running child, or remove it. |
| 9 | `Shot` | Child to host | One thumbnail, as a JPEG. |
| 10 | `SetAudioGain` | Host to child | Replace the audio gain of a running child. |

## A child's life

1. The server starts the child, and the child writes a `Hello`.
2. The server checks the Hello's version against its own. A child of another version is a fatal error of the transcoder, which stops rather than start the same binary again. A version 3 child is refused too, although version 4 changed no byte of a message that leaves its new fields out. Such a child would ignore them, and encode H.264 at the source's rate where another codec or rate was asked for.
3. The server sends one `Configure`, then the source frames of the tracks the child encodes.
4. The child writes the encoded frames, a `Stats` every second, and a `Shot` whenever a thumbnail is due.
5. The server sends a `Discontinuity` when its feed of the source lost frames, a `SetWatermark` when the watermark changes, and a `SetAudioGain` when the audio gain does.
6. To stop the child, the server sends `Stop`, waits 2 seconds, then kills the child's process group. On a `Stop`, or when the socket ends, the child flushes and exits 0.

A child that sends no Hello within 10 seconds, or sends bytes the server cannot decode, is killed.
The server counts that as an exit, and starts a new child after a backoff.
After a fatal `Error`, the child exits 1.
The [CLI reference](cli.md#ostranscoder) lists the child's exit codes.

## Field types

The fields inside a message use four protobuf types:

| Type | Encoding |
|---|---|
| varint | An unsigned varint. |
| sint64 | A zigzag-encoded varint, for a value that may be negative. |
| bool | A varint, 1 for true. A false bool is not written, and any value other than 0 or 1 is malformed. |
| bytes, string | Length-delimited bytes. A string is UTF-8 text. |

A field of a fixed-width or group wire type is malformed.
A reader skips a field number it does not know inside a message, so a new optional field does not break an older reader.
A field written "only when set" is left out when it is empty or zero, so a message that does not use it keeps the bytes of the version before the field existed.

## Fields of each message

### `Hello`

| Field | Name | Type |
|---|---|---|
| 1 | `version` | varint |
| 2 | `pid` | sint64 |

### `Configure`

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `rung` | bytes, repeated | One rung of the ladder, at most 64. |
| 2 | `audio` | bytes | Absent: no audio to encode. |
| 3 | `watermark` | bytes | Absent: no watermark. |
| 4 | `thumbnail` | bytes | Absent: no thumbnails. |
| 5 | `deinterlace` | varint | Only when set. 0 off, 1 auto, 2 top field first, 3 bottom field first; at most 255 on the wire. |
| 6 | `keyframe_ticks` | varint | Only when set. The host's keyframe interval in 90 kHz ticks, at most 2,147,483,647: each encoder adds a key of its own only after twice that. Absent: the rungs key where the host's frames set `force_key`, and at least every 600 frames. |

A Configure with no rung and no audio, but with a thumbnail, asks for thumbnails only.

A rung:

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `height` | varint | |
| 2 | `bitrate_kbps` | varint | |
| 3 | `max_bitrate_kbps` | varint | |
| 4 | `bframes` | sint64 | -1 means none, 0 the encoder's default. |
| 5 | `preset` | string | |
| 6 | `encoder` | string | `x264`, `x265`, `svtav1` or `nvenc`, at most 16 bytes. Only when set: empty means the codec's software encoder. |
| 7 | `no_fallback` | bool | An NVENC rung that cannot open its encoder fails instead of falling back to the codec's software encoder. |
| 8 | `width` | varint | Only when set. 0: the width follows the source's aspect. |
| 9 | `resize` | varint | Only when set. 0 keeps the source's aspect (one dimension), 1 pad, 2 crop, 3 stretch, 4 fit; at most 255 on the wire. |
| 10 | `fps_num` | varint | Only when set. The framerate's numerator; 0 with `fps_den` 0 is the source's rate. |
| 11 | `fps_den` | varint | Only when set. The framerate's denominator. |
| 12 | `codec` | varint | Only when set. 1 H.264, 2 H.265, 4 AV1, as in a track config; absent means H.264. At most 255 on the wire. |
| 13 | `profile` | string | Only when set, at most 16 bytes. Empty: the codec's default profile. |
| 14 | `level` | string | Only when set, at most 16 bytes. Empty: the encoder picks the level. |

The wire checks only sizes and ranges: the child refuses a value it cannot encode with a fatal `Error` of code 0. Code 2 is kept for a field that the child does not implement.

The audio:

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `bitrate_kbps` | varint | |
| 2 | `sample_rate` | varint | |
| 3 | `channels` | varint | |
| 4 | `gain_tenths` | sint64 | Only when set. The gain on the decoded samples, in tenths of a dB. |

A watermark, in `Configure` and in `SetWatermark`:

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `text` | string | At most 256 bytes. |
| 2 | `image` | bytes | At most 1 MiB. |
| 3 | `position` | varint | 0 top left, 1 top right, 2 bottom left, 3 bottom right, 4 centre; at most 255 on the wire. |
| 4 | `opacity_pct` | sint64 | |
| 5 | `size_pct` | sint64 | |
| 6 | `time_zone` | string | |
| 7 | `font` | bytes | At most 24 MiB. |
| 8 | `margin_x_pct` | varint | The 64 bits of an IEEE 754 double, in percent of the picture's width. Absent: 2 % of its height. |
| 9 | `margin_y_pct` | varint | The same, in percent of the picture's height. |

Each field of a watermark is written only when set. A margin of 0 is one that is set.
The wire checks only these sizes: the host and the child each validate the watermark's values on their own side.

A thumbnail:

| Field | Name | Type |
|---|---|---|
| 1 | `interval_sec` | sint64 |
| 2 | `height` | sint64 |
| 3 | `quality` | sint64 |

Each field of a thumbnail is written only when set.

### `Frame`

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `rung` | sint64 | From the host, -1. From the child, the rung's index, or -1 for audio. |
| 2 | `track` | varint | |
| 3 | `epoch` | varint | |
| 4 | `pts` | sint64 | In 90 kHz ticks. |
| 5 | `dts` | sint64 | In 90 kHz ticks. |
| 6 | `key` | bool | |
| 7 | `rasl` | bool | |
| 8 | `data` | bytes, repeated | One NAL unit each, without start codes, or one audio frame; at most 65,536. |
| 9 | `config_id` | varint | 0 means no track config. |
| 10 | `config` | bytes | The track config, on the first frame that uses its ID only. |
| 11 | `force_key` | bool | Host to child, only when set: encode an IDR at this frame's PTS in every rung. |

A writer numbers each distinct track config from 1, and sends it once, with the first frame that uses it.
Later frames carry the ID alone.
One writer sends at most 65,536 distinct configs; after that, both sides must start over with a new writer and reader.

A track config:

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `codec` | varint | 1 H.264, 2 H.265, 3 AAC, 4 AV1. |
| 2 | `vps` | bytes, repeated | At most 256. |
| 3 | `sps` | bytes, repeated | At most 256. |
| 4 | `pps` | bytes, repeated | At most 256. |
| 5 | `asc` | bytes | The AAC AudioSpecificConfig. |
| 6 | `seq_header` | bytes | AV1's sequence header OBU, whole. An AV1 config without one is malformed. |

### `Stats`

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `in` | varint | Frames read. |
| 2 | `out` | varint, repeated | Video frames written, one entry per rung. |
| 3 | `encode_nanos` | sint64, repeated | Time spent in the pipeline, one entry per rung. |
| 4 | `dropped_tracks` | varint | Video tracks other than the first. |
| 5 | `reanchors` | varint | Forward audio re-anchors. |
| 6 | `audio_dropped` | varint | Audio samples dropped for backward drift. |
| 7 | `audio_corrupt` | varint | Audio frames the decoder refused. |
| 8 | `video_corrupt` | varint | Video frames the decoder refused. |
| 9 | `encoder_fallbacks` | varint | Rungs that fell back from NVENC to the codec's software encoder. |
| 10 | `thumbnails` | varint | Thumbnails sent. |
| 11 | `thumbnails_failed` | varint | Thumbnails that could not be made. |
| 12 | `bframes_capped` | varint | NVENC rungs whose B-frames were capped at the device's maximum. |

Every counter covers the child's whole life.
Fields 4 to 12 are written only when set, and `out` and `encode_nanos` have at most 64 entries each.

### `Error`

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `rung` | sint64 | |
| 2 | `message` | string | |
| 3 | `fatal` | bool | |
| 4 | `code` | varint | Only when set. 0 is any other failure, 1 an NVENC rung with `no_fallback` whose encoder did not open, and 2 a `Configure` that sets a field the child does not implement. The child of this version implements every field and never sends 2. A reader takes a code it does not know as 0. |

### `SetWatermark`

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `watermark` | bytes | A watermark, as in `Configure`. Absent: remove the watermark. |

### `SetAudioGain`

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `gain_tenths` | sint64 | As in the audio of `Configure`. Absent: no gain. |

The child moves to the new gain evenly over its next audio frame, so that the change makes no click.

### `Shot`

| Field | Name | Type | Notes |
|---|---|---|---|
| 1 | `pts` | sint64 | In the rendition's time. |
| 2 | `epoch` | varint | |
| 3 | `width` | varint | |
| 4 | `height` | varint | |
| 5 | `jpeg` | bytes | At most 4 MiB. Only when set. |

### `Discontinuity` and `Stop`

These two messages have no fields: the envelope's field holds empty bytes.

## Limits

A reader refuses a message that breaks one of these limits, so a peer cannot force a large allocation:

- an integer outside the range of its Go field, which for most fields is a 32-bit `int`;
- more than 64 rungs, 65,536 NAL units in a frame, 256 parameter sets of one kind in a config, or 64 entries in a list of `Stats`;
- an encoder name, profile or level, a watermark's text, image or font, or a shot's JPEG over its size above.

A writer refuses the same message before it writes a byte, with an error that wraps `wire.ErrLimit`, and the stream stays usable.

## Versions

| Version | What it added |
|---|---|
| 1 | The first version. |
| 2 | A rung's `encoder`, the watermark and the thumbnail of `Configure`, `SetWatermark`, `Shot`, and the `Stats` counters `encoder_fallbacks`, `thumbnails` and `thumbnails_failed`. |
| 3 | A watermark's `font`, a rung's `no_fallback`, and an error's `code`. |
| 4 | A rung's `width`, `resize`, `fps_num`, `fps_den`, `codec`, `profile` and `level`, the `deinterlace` and `keyframe_ticks` of `Configure`, a frame's `force_key`, a track config's `seq_header`, a watermark's `margin_x_pct` and `margin_y_pct`, the audio's `gain_tenths` and `SetAudioGain`, the `Stats` counter `bframes_capped`, and the error code 2. |

Each version added only message types and fields that are left out when empty, so a message that uses none of the new fields has the bytes of the version before.
The server still refuses a child of another version: build `openstreamer` and `ostranscoder` from the same source.

To change the protocol, raise `Version` in `wire.go`, update this page, and add a row to the table above.
`TestWireDocMatches` fails until the page states the new version.
