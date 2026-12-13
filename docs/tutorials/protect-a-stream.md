---
title: Protect a stream
description: Require a play token for a stream and play it with one.
type: tutorial
weight: 20
audience: [operators]
---

A stream with `play_auth` plays only for a player that brings a play token of that stream.
The server signs each token with its secret, and checks the signature and the expiry of the token at each request.
This tutorial turns `play_auth` on for the stream `demo`, mints a token through the API, and plays the stream with it.

## Objectives

- Turn on `play_auth` for a stream, and see a player without a token refused.
- Mint a play token through the API.
- Play the stream with the token, and find the player's session.

## Before you begin

- The server of [Getting started](../getting-started/_index.md), running, with its config file, `openstreamer.yaml`. Its `sessions.token_secret` signs the tokens.
- FFmpeg's `ffprobe` and `ffplay`, `curl`, and the user and password of the config.

Run the commands from the directory that holds `openstreamer.yaml`.

## Turn on play tokens

In `openstreamer.yaml`, replace the `streams` section with this one:

```yaml fragment
streams:
  - name: demo
    inputs:
      - url: publish://
      - url: movies://demo.mp4
    outputs:
      hls: true
      dash: true
      play_auth: true
```

The new line is `play_auth: true`. It covers every output of the stream, and every name it plays under.

Apply the edit:

```sh
chmod 600 openstreamer.yaml
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The answer says `outputs` for `demo`: the server changed the stream's outputs in place, and its input kept playing.

```json
{"streams":[{"name":"demo","applied":"outputs"}],"restart_required":[],"etag":"\"…\""}
```

## See a player refused

Ask for the playlist without a token, and print the status of the answer:

```sh
curl -s -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/live/demo/hls/index.m3u8
```

It prints `403`. A player that was already playing gets 403 at its next request too.

## Mint a play token

A user with the `editor` role mints a token of one stream through the API:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' -d '{"ttl_sec":600}' http://127.0.0.1:8081/api/v1/streams/demo/token
```

`ttl_sec` is how long the token is valid, in seconds. Without it the token is valid for one hour.
The answer holds the token and the time it expires:

```json
{"token":"<token>","expires_at":"2026-12-01T10:10:00Z"}
```

This answer is the only one that ever shows the token. Keep it in a shell variable, in place of `<token>`:

```sh
TOKEN=<token>
```

A user with the `token` role may mint play tokens too, and nothing else. Give that role to the program that hands tokens to your viewers, rather than an editor's password.

## Play with the token

Add the token to the query of the address, as the key `token`:

```sh
ffplay "http://127.0.0.1:8080/live/demo/hls/index.m3u8?token=$TOKEN"
```

The stream plays.
The player needs the token on this first address only: the server writes it into every address of the playlists it answers with. Look at one:

```sh
curl "http://127.0.0.1:8080/live/demo/hls/index.m3u8?token=$TOKEN"
```

Each segment of the playlist carries the token, as in `12.ts?token=<token>`.

The same query works on the DASH manifest, `/live/demo/cmaf/index.mpd`, and on the address of every other output.
[Outputs](../reference/outputs.md#play-tokens) lists the address of each output with a token.

## Check it worked

1. Without the token, the playlist answers 403, as above.
2. With the token, `ffprobe` reads the stream:

   ```sh
   ffprobe -v error -show_entries program_stream=codec_name -of csv=p=0 "http://127.0.0.1:8080/live/demo/hls/index.m3u8?token=$TOKEN"
   ```

   It prints `h264` and `aac`.
3. List the sessions of the stream, while `ffplay` plays:

   ```sh
   curl -u <user>:<password> 'http://127.0.0.1:8081/api/v1/sessions?stream=demo'
   ```

   The session of `ffplay` has `"authorized":true` and the time its token expires, in `token_expires_at`. No answer shows the token itself.

When the token expires, the server ends the session, and the player gets 403 at its next request.

## Troubleshooting

**The player gets 403 with a token.** The token is for another stream, has expired, or was signed with another `sessions.token_secret`. A new secret makes every older token invalid. Mint a new token.

**The reload answers 422 `invalid_config`, and the error ends in `needs sessions.token_secret`.** The config has no `sessions.token_secret`, which `play_auth` and the `publish://` input of `demo` both need. Add one, as [Write a first config](../getting-started/first-config.md#make-a-token-secret) shows, and reload.

## Clean up

Close `ffplay`. Remove the line `play_auth: true` from `openstreamer.yaml`, and reload:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The answer says `outputs` again, and the stream plays without a token.
The token stays valid until it expires, but nothing asks for it.

## What's next

- [Require play tokens](../how-to/require-play-tokens.md) covers tokens in full: IDs, the token role, and the other outputs.
- [List and kick sessions](../how-to/list-and-kick-sessions.md) ends a player's session.
- [Publish to a template](auto-publish.md) uses publish tokens to let publishers make streams.
