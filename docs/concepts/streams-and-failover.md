---
title: Streams and failover
description: How a stream runs, fails over and rebuilds.
type: concept
weight: 20
audience: [operators, developers]
---

A stream is a document of the config: its inputs, its outputs, and maybe a ladder, a recording and a template.
This page explains how the server runs that document: the supervisor and its generations, the switch between inputs, the epochs that mark each break, and the runtime streams that publishers create.
[Architecture](architecture.md) shows where these parts sit.

## The supervisor

The server runs each stream with one supervisor: a goroutine that owns all of the stream's parts.
The manager starts a supervisor for each stream of the config that is not `disabled`, and for each runtime stream.

A stream runs as its resolved document: the stream as written, with each unit it leaves out taken from its template.
[Inheritance](../reference/inheritance.md) lists the units.

The status of a stream, `GET /api/v1/streams/<name>/status`, names its state:

| State | Meaning |
|---|---|
| `starting` | The supervisor builds the stream, or no input has delivered a frame yet. |
| `running` | An input is active and feeds the stream. |
| `no_input` | An input was active, and none is now. The supervisor waits for one to come back. |
| `backoff` | The stream failed, and the supervisor waits before it builds it again. |
| `stopped` | No supervisor runs the stream: it is `disabled`, or it could not start. |

A stream that the server could not start is `stopped`, with the reason in `last_error`.
Every later edit and reload tries it again, even when its own entry did not change.

## Generations

A generation is one build of a stream: its source hub, its pipeline, its transcoder, its packagers and its pushes.
The status counts them in `generation`, and gives the start of the current one in `since`.

The parts of a generation recover from most faults on their own:

- A pipeline retries each input that fails, and switches to another one meanwhile. The stream stays up.
- A transcoder starts its process again when the process ends. The stream stays up, and its outputs keep their players.

A generation ends when one of its long-lived parts ends, or when the supervisor cannot build it.
A watermark whose image has gone from the assets directory is one such fault.
Then the supervisor tears the generation down, waits, and builds a new one.
The wait starts at 1 second, and doubles at each failure in a row up to 30 seconds.
A generation that lived for 60 seconds resets it to 1 second.

The status counts these rebuilds in `restarts`.
It gives the last fault of any part in `last_error`, whether or not the fault ended the generation.
That text starts with the part that failed, such as `input 0: ` for the first input, `transcoder: ` or `build: `.

An editor can restart a stream by hand, with [`POST /api/v1/streams/{name}/restart`](../reference/api.md#post-api-v1-streams-name-restart).
The supervisor then ends the generation and builds a new one from the same config, with no wait.
It publishes [`stream.restarted`](../reference/events.md#stream-events), and counts the restart in neither `restarts` nor `rebuilds`.

## Edits

An edit of a running stream has one of three outcomes:

- `outputs`: only the outputs changed. The supervisor edits them in place, and the outputs that did not change keep their players.
- `live`: the inputs, the watermark, the gain or the language of the audio, the segments (`live`) or the recording (`dvr`) changed, and maybe the outputs. The supervisor applies the change while the stream runs.
- `rebuild`: anything else changed, such as the ladder. The supervisor ends the generation and builds a new one at once, with no wait. Its players reconnect.

The status counts the rebuilds for an edit in `rebuilds`.
[Configuration](configuration.md#how-an-edit-reaches-a-stream) shows the answer to an edit, and [the config reference](../reference/config.md#applies-values) names the outcome of each key.

A `live` edit of the inputs matches each new input with an old one of the same URL and options.
An input that stays keeps its connection, even when it moves in the list, and a change of its `timeout_sec` alone reopens nothing.
An input whose program, PIDs or headers changed reopens, and an input that is new opens as it would at the start.
An input that goes away is closed. When it was the active input, the next input that delivers takes over, as at a failure.

## Failover

### The active input

The pipeline of a stream reads one input at a time: the active input.
At the start, it opens every input at once, and the first one that delivers a frame becomes active.

An input fails when it does not open, when it delivers no frame within its start limit, or when its source ends the connection.
The start limit is 10 seconds, or the input's `timeout_sec`.
The active input also fails when no frame arrives for 5 seconds, or for 10 seconds when the stream has no other input. An HLS input waits longer when its segments are long.

The two limits differ because a failure does two different things.
With another input, it brings the picture back from there, so a short wait means a short freeze. The 5 seconds leave room for a source whose network was down for up to about 3.
With none, it only opens the same source again. That helps when the connection died without a sign, but a source that merely paused loses its late frames, and its players see a break. So the server gives it more time.

### The switch

When the active input fails, the pipeline tries the other inputs one at a time, the highest priority first.
The first one that delivers becomes active.
The pipeline tries a failed input again by itself: after half a second, then after waits that double up to 10 seconds.
An input that reads for 10 seconds without a failure starts that wait from half a second again.

An input that listens, such as `udp://`, keeps listening while another input is active, and a silence does not close it.

### The fail-back

While a backup is active, the pipeline keeps trying each input above it.
An input above the active one takes over once it has read for 10 seconds with no stall, at its next video keyframe.
So the stream goes back to its first input by itself.

An input that waits to take over is read at its own pace, as it would be if it were active.
A file of a VOD mount plays no faster than real time, and each of its loops counts toward the 10 seconds: a loop is not a stall, so a file shorter than 10 seconds takes over too.

### The manual switch

An editor can make any input the active one, over the API.
The switch takes the path of a fail-back: the input opens beside the active one, and takes over at its first video keyframe.

The input is then pinned.
While a pinned input is active, the pipeline neither opens nor retries the pull inputs above it, so no fail-back happens.
The pin ends when the pinned input fails, when input 0 is active, and with the generation. The config never holds it.

A pinned input that does not deliver leaves the active one alone.
It fails at its own start limit. A backstop covers the inputs that have none, such as a listening one without a publisher: the start limit and 5 more seconds, counted from the request.
[Switch inputs by hand](../how-to/switch-inputs-by-hand.md) does it, and [Events](../reference/events.md#input-events) tells a manual switch from the others by its `reason`.

### What a switch changes

A switch of input starts a new epoch, and changes nothing else.
The transcoder keeps running, the packagers keep their segments, and the players keep their connections as long as the codecs stay the same.

An input that takes over often hands over a backlog at once: a relay sends its last GOP, a `copy://` input starts at the last keyframe of the stream it copies, and an HTTP origin sends its buffer.
The stream shows that backlog from the moment it came, so its time runs ahead of real time by the length of the backlog.
A stream may not run further ahead at every switch, or its HLS playlists and its DASH manifest, which list a segment only once its time has come, would list fewer and fewer segments.
So a live input that takes over a stream that is more than a second ahead drops its own start, and begins at a later keyframe.
The same holds for the only input of a stream, when it is opened again after a failure.

The new input begins at its first keyframe that comes within a second of the old input's end.
If none has come by that end, it begins at the last keyframe before it, and the stream stays as far ahead as that keyframe was early: 4 seconds at most, and the new input's own backlog.
The players, which are that far behind, see the old input to its end and the new one right after it, with no overlap.
A stream that is within a second of real time keeps the whole backlog of the new input.

There is a pause between the two when the new input has no keyframe to begin at: a stream that is more than 4 seconds ahead, and an input whose keyframes are more than 4 seconds apart.
The stream then waits for the input's next keyframe.
A player on RTMP, RTSP, SRT or HTTP-TS receives nothing while the stream waits for the old input's end, and plays what it has buffered. One that has buffered less than the stream is ahead stops for the difference.

An input that the server reads at the pace of its timestamps, a file of a VOD mount or an HLS playlist, drops nothing: its first frame waits until the old input has ended.
[Fail over between inputs](../how-to/fail-over-between-inputs.md) shows what a player sees, and how to watch the switches.

## Stream time and epochs

### Stream time

A source's timestamps start anywhere, wrap around, and jump at each restart.
The readers undo the wrap, and the Clock of the stream turns the result into stream time: a 90 kHz count that only goes forward.
Inside an epoch, stream time keeps the source's own spacing between frames, so audio and video stay in step.

### Epochs

An epoch is one stretch of unbroken timeline.
The Clock starts a new one at each of these breaks:

- an input becomes active, at the start or at a switch;
- the timestamps jump: more than 5 seconds forward, or more than 2 seconds back;
- the codec settings of a track change, such as the picture size;
- a track that was missing appears, such as audio that starts late;
- a live source's clock drifts more than 2 seconds from the time its frames arrive.

A file of a VOD mount starts an epoch at each pass, since the server plays it in a loop.

A new epoch starts on a video keyframe, with the audio that belongs to it.
The Clock drops the audio that would play before that keyframe, and waits up to a second for every track, so all of them start together.
Without a keyframe for 5 seconds, it lets the audio through alone.
The new epoch starts after the last frame of the previous one ends, so stream time never runs back.

### What a player sees

A player sees each epoch as one break.
An HLS playlist marks it with a discontinuity, and a DASH manifest starts a new period.
On the other outputs, stream time runs on, so the player keeps playing, as long as the codecs stay the same.

A player that falls behind loses frames up to the next keyframe.
Its output treats that gap as a break too.

## Publishers

A stream with the input `publish://` reads a sender that publishes to the server's shared RTMP, RTSP or SRT listener under its name.
The sender connects to the server, and the stream takes its media from it.

A publisher survives a rebuild of its stream.
While the stream builds its next generation, the publisher waits for it for up to 15 seconds, and stays connected.

A second publisher of the same name replaces the first one only when the first one has sent nothing for 2 seconds.
[Publish paths](../reference/publish-paths.md) lists where a publisher connects.

## Runtime streams

A template with `prefixes` lets a publisher create a stream: a runtime stream.
A publisher that pushes to `<prefix>/<seg>` creates a runtime stream from the template that owns the prefix.
The stream is named after the whole path, with `-` in place of each `/`: the path `cams/cam1` makes the stream `cams-cam1`.

A runtime stream runs as a stream of the config does, with the units of its template.
It differs in four ways:

- It lives in memory only. The server never writes it to the config file, and a restart forgets it.
- It ends when it has received no media for 30 seconds, whether or not a publisher is still connected. The server checks every 5 seconds.
- It ends when its template is removed, or no longer takes publishers.
- A stream of the config with the same name replaces it.

The status of a runtime stream says `"runtime": true`, and names its template.
The total of the streams of the config and the runtime streams is at most 1000.
When an edit of the config would go over, the newest runtime streams end, and the edit never fails for them.
[Use templates](../how-to/use-templates.md) creates a template, and [Auto-publish](../tutorials/auto-publish.md) creates runtime streams from it.
