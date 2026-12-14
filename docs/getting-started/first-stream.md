---
title: Play a first stream
description: Publish a stream to the server and play it.
type: tutorial
weight: 30
audience: [users, operators]
---

The server of [Write a first config](first-config.md) runs a stream named `demo`, which plays a video file until somebody publishes to it.
This page plays that stream, then publishes a stream of your own to it with `ffmpeg`, and watches the server switch to it.

## Objectives

- Play the stream `demo` over HLS.
- Sign a publish token, and publish to `demo` over RTMP with it.
- See the stream switch from the file to your publisher, in a player and in the console.

## Before you begin

- The server of [Write a first config](first-config.md), running, and its config file, `openstreamer.yaml`.
- FFmpeg's `ffmpeg` and `ffplay`.
- `curl`, and the user and password of the config.
- A web browser on the same machine, for the console.
- A third terminal, beside the server's and your own, for `ffmpeg`.

Run the commands from the directory that holds `openstreamer.yaml`.

## Play the stream

Open the stream's HLS address in `ffplay`:

```sh
ffplay http://127.0.0.1:8080/live/demo/hls/index.m3u8
```

A window opens with the test picture of the file, and plays its tone.
The address is the media listener, then `/live/`, the name of the stream, and the playlist of its `hls` output.
[Outputs](../reference/outputs.md) lists the address of every output.

Leave `ffplay` open.

## Publish to the stream

The server takes a publisher of `demo` only with a publish token of that stream.
In the third terminal, sign one with the secret of the config file:

```sh
TOKEN=$(openstreamer sign-token -config openstreamer.yaml -stream demo -ttl 1h -action publish)
```

The token is valid for one hour. The variable keeps it off your screen.

Publish a test picture of another kind, with a higher tone:

```sh
ffmpeg -re -f lavfi -i smptebars=size=1280x720:rate=30 -re -f lavfi -i sine=frequency=1000:sample_rate=48000 -c:v libx264 -preset veryfast -pix_fmt yuv420p -g 60 -c:a aac -f flv "rtmp://127.0.0.1:1935/live/demo?token=$TOKEN"
```

The address is the RTMP listener, the app `live`, the name of the stream and the token in the query.
`-re` sends the media in real time, as a camera does. `ffmpeg` runs until you stop it.

The stream's first input, `publish://`, takes the publisher.
Once the publisher has sent media for 10 seconds, the stream switches to it, because the first input has the highest priority.

## Check it worked

1. Watch the `ffplay` window. Some 10 to 20 seconds after `ffmpeg` started, the picture becomes colour bars, and the tone rises. The player is a few segments behind the server, which adds to the 10 seconds.
2. Read the status of the stream:

   ```sh
   curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/demo/status
   ```

   `active_input` is `0`, the publisher, and `input_switches` is `1`.
3. Open the console in the browser, at `http://127.0.0.1:8081/console/`, and sign in with your user and password.
   The console lists `demo`, and plays it in the page when you open it.

Then stop `ffmpeg` with Ctrl+C in its terminal.
A few seconds later the stream switches back to the file, and `active_input` is `1` again.

## Troubleshooting

**`ffplay` says that the server answered 404.** A playlist answers 404 until it has its first segment, a few seconds after the stream starts. Read `state` in the status of the stream: it is `running` once the stream plays.

**`ffmpeg` fails at once, with `Operation not permitted`.** The server refused the publisher. Check that the address holds the token, and that the token is for the stream `demo` and the action `publish`. A token signed with another secret fails too.

**The picture does not change.** The publisher must send media for 10 seconds before the stream switches to it. Check that `ffmpeg` still runs, and read `last_error` in the status of the stream.

## Clean up

Close `ffplay`, and stop `ffmpeg` if it still runs.
Keep the server running for the [tutorials](../tutorials/_index.md), which start from it.

When you are done with the server, stop it with Ctrl+C in its terminal, and remove the files of [Write a first config](first-config.md#clean-up).

## What's next

- The [tutorials](../tutorials/_index.md) add one feature at a time to this server: a ladder, play tokens, publishing through a template, and a recording.
- [Play a stream](../how-to/play-a-stream.md) plays every output, with other players.
- [Use the console](../how-to/use-the-console.md) covers the console.
