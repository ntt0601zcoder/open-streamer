---
title: Protect SRT with a passphrase
description: Require a passphrase from SRT players.
type: how-to
audience: [operators]
---

SRT has no TLS, but it has encryption of its own, keyed by a passphrase.
A stream with `outputs.srt_passphrase` encrypts its SRT output, and refuses an SRT player that does not give the same passphrase.
This guide sets a passphrase on a stream, and plays the stream with ffmpeg, GStreamer and VLC.

## Before you begin

- A running server whose config sets `server.srt.listen`. The examples use a server at `media.example.net`, with SRT on port 9999.
- A stream with the `srt` output on. The examples use `cam1`.
- `curl`, and a user with the `editor` role.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.
- A player: `ffplay` or `ffprobe`, which come with FFmpeg, GStreamer with its SRT plugin, or VLC 3.

## Steps

### Choose a passphrase

A passphrase is 10 to 79 characters, each a letter, a digit, or one of `.`, `_`, `~` and `-`.
Players pass it in a URL, so other characters are refused.
Make one at random:

```sh
openssl rand -hex 20
```

The command prints 40 hexadecimal digits, which make a valid passphrase.

### Set the passphrase

Add the passphrase to the stream's outputs, beside `srt: true`:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  srt: true
  srt_passphrase: "<srt-passphrase>"
```

Quote the value. Unquoted, a passphrase with a leading zero or a dot, such as `0123456789` or `1234567890.5`, reads as a number, and the server refuses the config. Quoting is always safe.

The passphrase covers every name the stream plays under, the names of its renditions included.
It is write-only: the API shows it as `xxxxx`, and an edit that writes `xxxxx` back keeps the stored passphrase.

### Apply the change

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

Setting, changing or removing the passphrase is an `outputs` edit.
The stream's SRT players are disconnected, and must connect again with the new passphrase. No other output of the stream is touched.

### Play the stream

Give the player the passphrase with the address. With `ffplay`:

```sh
ffplay 'srt://media.example.net:9999?streamid=live/cam1&passphrase=<srt-passphrase>'
```

The player chooses the length of the key: 16, 24 or 32 bytes.
To encrypt with AES-256, add `&pbkeylen=32` to the address.

With GStreamer, the passphrase is a property of `srtsrc`. This pipeline records the stream to `cam1.ts`:

```sh
gst-launch-1.0 srtsrc uri='srt://media.example.net:9999?streamid=live/cam1' passphrase=<srt-passphrase> ! filesink location=cam1.ts
```

With VLC 3, the option is `--passphrase`, not `--srt-passphrase`:

```sh
vlc --passphrase=<srt-passphrase> 'srt://media.example.net:9999?streamid=live/cam1'
```

### Know what a player without the passphrase sees

- A player that gives no passphrase is refused. libsrt reports `Password required or unexpected`, as the reason `ERROR:UNSECURE`.
- A player that gives a wrong one is refused with `Incorrect passphrase`, as the reason `ERROR:BADSECRET`.
- An address that sends 5 wrong passphrases within 10 seconds has its encrypted requests refused unchecked, until 10 seconds after its first failure. Players behind one NAT share that limit.
- A stream without a passphrase refuses a player that asks for encryption.

### Use a passphrase with play tokens

A stream may also have `outputs.play_auth`. The server then checks the play token first, and the passphrase after it.
A player without a valid token is refused with the code `REJX_UNAUTHORIZED`, whatever passphrase it gives. libsrt reports that code as `Unknown or erroneous`.
The token goes in the stream ID, after the path:

```sh
ffplay "srt://media.example.net:9999?streamid=live/cam1?token=$TOKEN&passphrase=<srt-passphrase>"
```

[Require play tokens](require-play-tokens.md) mints the tokens.

## Check it worked

Ask `ffprobe` for the stream's tracks, with the passphrase:

```sh
ffprobe -v error -show_entries stream=codec_type -of compact 'srt://media.example.net:9999?streamid=live/cam1&passphrase=<srt-passphrase>'
```

It lists the tracks:

```text
program|stream|codec_type=video
stream|codec_type=audio

stream|codec_type=video
stream|codec_type=audio
```

Then ask again without the passphrase:

```sh
ffprobe -v error 'srt://media.example.net:9999?streamid=live/cam1'
```

It fails, and its log holds `ERROR:UNSECURE`.
Each refusal counts in `openstreamer_output_rejected_total{output="srt",reason="secret"}`, and a refusal for the limit in `reason="limited"`.

## Troubleshooting

**The server refuses the stream, and says that the passphrase needs `outputs.srt`.**
Turn the `srt` output on beside the passphrase.

**The server refuses the stream, and gives the passphrase's length in bytes.**
The passphrase is shorter than 10 characters or longer than 79.

**The server refuses the stream, and says that the passphrase holds a character outside the allowed ones.**
Use letters, digits, `.`, `_`, `~` and `-` only.

**A player with the right passphrase is refused for a while.**
Its address sent 5 wrong passphrases within 10 seconds. Wait 10 seconds, and try again.

**A player with the right passphrase is refused, and libsrt reports `Unknown or erroneous`.**
The stream has `play_auth`, and the player's token is missing or not valid. A name that no live stream plays under is refused with `Resource allocation failure` instead.

## See also

- [Outputs](../reference/outputs.md#srt) describes the `srt` output and its stream IDs.
- [Config file](../reference/config.md#streams.outputs.srt_passphrase) has the key `srt_passphrase`.
- [Play a stream](play-a-stream.md) plays every output.
- [Metrics](../reference/metrics.md#outputs) lists the refusals of the SRT output.
