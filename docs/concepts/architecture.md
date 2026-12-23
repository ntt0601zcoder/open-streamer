---
title: Architecture
description: How a stream flows from its inputs through the server to its players.
type: concept
weight: 10
audience: [operators, developers]
---

Open Streamer is one process, `openstreamer`, that reads streams from their inputs and serves them to players.
This page follows the media through the server, then shows the parts that run it: the config file, the API, the manager and one supervisor for each stream.
[Streams and failover](streams-and-failover.md) and [Transcoding](transcoding.md) go deeper into two of the parts.

![The media path of one stream, from its inputs to its outputs, and the control plane below it](img/pipeline.svg)

## One process, and one transcoder for each stream

The server is written in Go alone, and runs every stream inside that one process.
An input is a goroutine, not a process, and so is each output.

The one other process is the transcoder, `ostranscoder`.
The server starts one for each stream that encodes, and one for each stream that makes thumbnails without encoding.
It links the FFmpeg libraries, so a crash in them ends the transcoder and never the server.
A stream that neither encodes nor makes thumbnails runs no transcoder at all.

## The media path

Every stream runs the same chain of parts, from left to right in the diagram.
Only the transcoder is optional.

### Inputs and the pipeline

A stream has 1 to 8 inputs, in order of priority.
Each input is read by a reader for its protocol: RTMP, RTSP, SRT, UDP, HLS, HTTP-TS, a file of a VOD mount, another stream of the server, or the stream's own publisher.
[Inputs](../reference/inputs.md) lists every scheme.

A reader turns what arrives into frames.
A frame is one video picture or one audio frame, with its timestamps in ticks of a 90 kHz clock.
The server carries H.264 and H.265 video and AAC audio.

The pipeline reads one input at a time, the active input.
When that input fails, the pipeline switches to another one, and comes back to the first once it works again.
[Streams and failover](streams-and-failover.md#failover) gives the rules.

### The Clock

Each stream has one Clock, between its inputs and its hub.
It turns the timestamps of the source into stream time, which runs on without a jump for the whole stream.

A break in the source's timeline starts a new epoch: a switch of input, a jump of the timestamps, or a change of codec settings.
Each frame carries the number of its epoch, so every part after the Clock sees each break.
The Clock is the one part that reads the source's own timestamps: every part after it works in stream time.

### Hubs

A hub hands each frame to every part that reads the stream: the transcoder, the packager, each player and each push.
A stream has one hub for its source. With a ladder it has one more for each rendition, and one for the presentation.

A hub never waits for a reader.
Each reader has a queue of its own, and a reader that falls behind loses frames until the next keyframe, then resumes on a whole group of pictures.
A slow player therefore never slows down the stream, or any other player.

A hub keeps the frames from the last keyframe on.
A player that joins gets them first, so its picture starts at once, on a keyframe.

### The transcoder

With a ladder, the transcoder reads the source hub, decodes the source once, and encodes each rendition from the same pictures.
It writes one hub for each rendition, and one more hub, the presentation, that holds every rendition for adaptive players.
[Transcoding](transcoding.md) explains how it keeps the renditions aligned.

### Outputs

Each output reads a hub:

- The packager makes the HLS playlists, in TS and fMP4, and the DASH manifest. It cuts segments on keyframes, and a recording keeps the same segments on disk.
- HTTP-TS and SRT send one continuous MPEG-TS stream to each player.
- RTMP and RTSP serve each player over their own protocol.
- A push sends the stream to another RTMP or RTMPS server.

At a new epoch, HLS marks a discontinuity, DASH starts a new period, and RTMP sends the codec settings again.
Stream time runs on across the break, so a player of RTMP, RTSP, HTTP-TS or SRT keeps its connection, as long as the codecs stay the same.
[Outputs](../reference/outputs.md) lists each output and its addresses.

## Listeners

The server listens on a few addresses, each set in the `server` section of the config.

| Listener | Key | Default | Serves |
|---|---|---|---|
| Media | `server.http.listen` | `:8080` | HLS, DASH and HTTP-TS at `/live/`, and the recordings at `/dvr/`. |
| API | `server.api.listen` | `127.0.0.1:8081` | The API at `/api/v1/`, `/metrics`, `/healthz`, `/debug/pprof/`, the console at `/console/` and these pages at `/docs/`. |
| RTMP | `server.rtmp.listen` | None | RTMP players, and the publishers that push to the server. |
| RTSP | `server.rtsp.listen` | None | RTSP players, and the publishers that record to the server. |
| SRT | `server.srt.listen` | None | SRT players, and the publishers that send to the server. |

The media, API, RTMP and RTSP listeners each have a TLS twin, set by `tls_listen` beside `listen`.
The players and the publishers of every stream share these listeners, and the stream name in each request picks the stream.
An input that listens, such as `udp://`, takes an address of its own instead.
[The config reference](../reference/config.md#server.http.listen) lists every key.

## The control plane

### One config file

Every setting lives in one YAML file: the listeners, the users, the streams and the rest.
An edit through the API, a reload by `SIGHUP` and a reload through the API all go through one apply path, one at a time.
It checks the whole text before it changes anything, so an edit is applied in full or not at all.
[Configuration](configuration.md) describes the path.

### The manager

The manager holds the set of streams.
It judges an edit of the set as a whole before the server writes the file: every stream must be valid, no two may claim one listening address, and no `copy://` inputs may read each other in a circle.
Then it starts a supervisor for each stream that runs, and stops the supervisor of each stream that no longer does.
A new supervisor of a name waits until the previous one has stopped, so two never build the same stream at once.

### One supervisor for each stream

A supervisor is one goroutine that owns every part of its stream: the hubs, the pipeline, the transcoder, the packagers and the pushes.
It takes the edits of its stream from a mailbox, in order.
It also rebuilds the stream after a failure, and when an editor restarts it.

The status of a stream is a snapshot that the supervisor publishes after each change.
So reading the status, the metrics or the list of streams never waits for a supervisor.

### Events, metrics and logs

The server publishes an event at each change it learns about, such as a stream that starts or an input that fails.
Publishing never waits for a reader, so it is safe on the media path.
Webhooks and the event feed of the API read the events. [Events](../reference/events.md) lists them.

The server writes its metrics at `/metrics` in the Prometheus text format, and its logs as JSON or text lines.
A log line never holds a secret: [Security model](security-model.md#what-the-server-never-shows) says what it hides.
[Metrics](../reference/metrics.md) lists every metric.

## The code

Each part of this page is a Go package:

| Part | Package |
|---|---|
| Readers | `internal/ingest` |
| Pipeline | `internal/pipeline` |
| Clock | `internal/clock` |
| Hub | `internal/hub` |
| Transcoder | `internal/transcode`, and `cmd/ostranscoder` for its process |
| Packager | `internal/output/live` |
| Recordings | `internal/dvr` |
| Other outputs | `internal/output/httpts`, `internal/output/srtout`, `internal/output/rtmpplay`, `internal/output/rtspplay` and `internal/output/rtmppush` |
| Manager and supervisor | `internal/stream` |
| Config file | `internal/config` |
| API | `internal/api` |
| Listeners and the apply path | `internal/server` |

[Packages](../reference/packages.md) lists every package of the repository.
