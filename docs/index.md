---
title: Open Streamer documentation
description: Run a live media server, play its streams, and work on its code.
type: landing
---

Open Streamer is a live media server written in Go.
It takes streams in over RTMP, RTSP, SRT, HTTP and UDP, and from files.
It can transcode them, and it plays them out over HLS, DASH, HTTP-TS, RTMP, RTSP and SRT.
One YAML file configures it, and a REST API and a web console manage it while it runs.

## Watch a stream

You have a play URL, or you want to send a stream to a server.

- [Play a stream](how-to/play-a-stream.md)
- [Publish to the server](how-to/publish-to-the-server.md)
- [Outputs](reference/outputs.md)

## Run the server

You install the server, configure it, and keep it running.

- [Getting started](getting-started/_index.md)
- [How-to guides](how-to/_index.md)
- [Config file](reference/config.md)

## Work on the code

You build the server from source, change it, or write these pages.

- [Build from source](contribute/build-from-source.md)
- [Architecture](concepts/architecture.md)
- [Write the docs](contribute/write-docs.md)

## The sections

- [Getting started](getting-started/_index.md) takes you from the install to a stream that plays.
- [Tutorials](tutorials/_index.md) build one feature at a time on that server.
- [How-to guides](how-to/_index.md) do one task each.
- [Concepts](concepts/_index.md) explain how the server works.
- [Reference](reference/_index.md) lists every key, route, metric, input, output and flag.
- [Contribute](contribute/_index.md) is for people who change the code or these pages.
- [Release notes](releases/_index.md) say what changed in each version.
