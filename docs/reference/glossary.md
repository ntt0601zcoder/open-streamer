---
title: Glossary
description: The terms these pages use.
type: reference
weight: 90
audience: [users, operators, developers]
---

The terms these pages use, in alphabetical order.
A term in a definition that has an entry of its own is in italics.

## Active input

The one *input* of a *stream* that feeds it now.
The status of a stream gives its index as `active_input`. [Streams and failover](../concepts/streams-and-failover.md#the-active-input) explains how the server picks it.

## Apply path

The one way a change of the config takes effect, whether it comes from the API, from `SIGHUP` or from `POST /api/v1/reload`.
It checks the whole text before it changes anything. [Configuration](../concepts/configuration.md#the-apply-path) lists its steps.

## Asset

An image or a font in the directory of `server.assets_dir`, which a *watermark* names.
The API lists, uploads and deletes assets under `/api/v1/assets`.

## Clock

The part of a *stream* that turns the timestamps of its source into *stream time*, and starts each *epoch*.
[Architecture](../concepts/architecture.md#the-clock) places it.

## Copy rendition

A *rendition* with `copy: true`, which passes the source's video through with no encode.

## Editor

The *role* that reads and writes everything: the config, the streams, the files, the sessions and the tokens.
An editor is an administrator of the server.

## Epoch

One stretch of unbroken timeline of a *stream*.
A switch of *input*, a jump of the timestamps or a change of codec settings starts a new one, and each player sees it as one break.
[Streams and failover](../concepts/streams-and-failover.md#epochs) lists the causes.

## Failover

The switch from a failed *active input* to the next input that works.
Its return, once the input above it works again, is the fail-back.
[Fail over between inputs](../how-to/fail-over-between-inputs.md) sets it up.

## Frame

One video picture or one audio frame, with its timestamps in ticks of a 90 kHz clock.
Everything between the *input* and the *output* handles frames.

## Generation

One build of a *stream*: its *hubs*, its pipeline, its *transcoder*, its packagers and its *pushes*.
A *rebuild* ends one generation and starts the next.

## Hub

The part that hands each *frame* of a *stream* to every reader, such as a player or the *transcoder*, without ever waiting for one.
A stream has one hub for its source, and one for each *rendition* and the *presentation* when it has a *ladder*.

## Input

A source that a *stream* reads, written as a URL with its options.
A stream has 1 to 8 inputs, in order of priority. [Inputs](inputs.md) lists every scheme.

## Keyframe

A picture that a decoder can start from on its own.
Segments start on keyframes, a player starts on one, and every *rendition* has one where the source has one.

## Ladder

The list of *renditions* of a *stream*, under `transcode.renditions`.

## Mask

The text `xxxxx`, which an answer of the API shows in place of a stored *secret*.
A write that sends the mask back keeps the stored secret. [Security model](../concepts/security-model.md#the-mask) gives the rules.

## Mint

To make a *play token* or a *publish token*, through `POST /api/v1/streams/<name>/token` or `openstreamer sign-token`.

## Mount

A named directory of the `vod` section, whose media files the server plays and serves.
An *input* reads one of its files as `<mount>://<path>`. [Serve a VOD library](../how-to/serve-a-vod-library.md) adds one.

## Open Streamer

The product: a live media server that reads streams over many protocols, transcodes them, and serves them as HLS, DASH, HTTP-TS, RTMP, RTSP and SRT.

## `openstreamer`

The server's binary. [CLI](cli.md#openstreamer) lists its flags and commands.

## `osconsole`

The console's own binary, which serves the console apart from any server. It comes from the console's repository.

## `ostranscoder`

The *transcoder*'s binary. The server starts one process of it for each *stream* that encodes or makes thumbnails.

## Output

A way a *stream* leaves the server: HLS, DASH, HTTP-TS, RTMP, RTSP, SRT, or a *push*.
[Outputs](outputs.md) lists each one.

## Play token

A signed text that lets its holder play one *stream* until it expires.
A stream with `play_auth: true` asks every player for one. [Require play tokens](../how-to/require-play-tokens.md) mints them.

## Presentation

The *hub* of a *ladder* that holds every *rendition*, aligned on the same *keyframes*, for adaptive players.
HLS and DASH serve it under the stream's own name.

## Publish token

A signed text that lets its holder publish to one *stream* until it expires. Only an *editor* mints one.

## Publisher

A sender that pushes a *stream* to the server's RTMP, RTSP or SRT listener.
A stream reads its publisher through the *input* `publish://`. [Publish paths](publish-paths.md) lists where a publisher connects.

## Push

An *output* that sends a *stream* to another RTMP or RTMPS server, under `outputs.push`.

## Rebuild

The end of a *stream*'s *generation* and the build of the next one.
An edit of the ladder or the layout, a failure, and an editor's restart cause one. The players reconnect.

## Rendition

One encoding of a *stream*: a picture height and a bitrate, or a copy of the source.
It plays under the name `<name>_<label>`.

## Restart-required

Said of a key that takes effect only at the next start of the server, such as every key of `server.api`, or `server.log.format`.
The server lists a changed one in `restart_required`.

## Role

What a user of the API may do: *viewer*, *editor* or *token*.
[Manage users](../how-to/manage-users.md) chooses one.

## Runtime stream

A *stream* that a *publisher* creates through a *template*'s prefix.
It lives in memory only, and ends after 30 seconds without media from a publisher. [Streams and failover](../concepts/streams-and-failover.md#runtime-streams) describes it.

## Secret

A stored value that the server never shows again, such as a stream key, a passphrase or `sessions.token_secret`.
Every answer of the API shows the *mask* in its place, also when the secret sits inside a URL.

## Session

One player, or one *publisher*, of one *stream* on one *output*, which the server tracks in memory.
Every API user who can read lists the sessions, and an *editor* kicks them. [List and kick sessions](../how-to/list-and-kick-sessions.md) shows how.

## Stream

The unit the server runs: a name, its *inputs*, its *outputs*, and maybe a *ladder*, a recording and a *template*.

## Stream time

The time of a *stream*'s *frames* after the *Clock*: a count of 90 kHz ticks that only goes forward.

## Supervisor

The goroutine that runs one *stream*: it builds each *generation*, applies each edit, and rebuilds after a failure.

## Template

A set of settings that *streams* share. A stream that names it takes from it each unit that it leaves out.
With prefixes, a template also lets *publishers* create *runtime streams*. [Use templates](../how-to/use-templates.md) writes one.

## Token

The *role* that only *mints* *play tokens*, for a backend that hands them to players.

## Transcoder

The part that decodes a *stream*'s source once and encodes each *rendition* of its *ladder*.
It runs as a process of `ostranscoder`. [Transcoding](../concepts/transcoding.md) explains it.

## Viewer

The *role* that reads the streams, their status, the sessions, the files and the metrics, and writes nothing.

## Watermark

A text or an image that the *transcoder* draws on every encoded picture of a *stream*.
[Add a watermark](../how-to/add-a-watermark.md) sets one.
