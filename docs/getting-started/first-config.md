---
title: Write a first config
description: Write a config file with one user and one stream, then start the server.
type: tutorial
weight: 20
audience: [operators]
---

The server reads all of its configuration from one YAML file.
This page writes a small one: a user of the API, a directory of video files, and a stream named `demo` that plays a file from it.
Then it starts the server, which the next page and the tutorials use.

## Objectives

- Make a video file for the stream to play.
- Hash a password for the user of the API, and make a secret for tokens.
- Write the config file, and start the server with it.
- Read the addresses that the server listens on.

## Before you begin

- The server, installed as [Install](install.md) shows: `openstreamer` runs from your `PATH`.
- FFmpeg's `ffmpeg`, to make the video file, and `openssl`, to make the secret.
- `curl`, to ask the server how it is.
- Two terminals. The server runs in the first one, and you type the other commands in the second one.

Run the commands of this page from the directory that [Install](install.md) left you in: the checkout, or the unpacked archive. The config file is written there.

## Make a video file

The stream plays a file of a VOD mount: a directory that the config names.
The server runs as your user, so make that directory, owned by you:

```sh
sudo install -d -o "$(id -un)" -m 0750 /srv/media
```

Make a video of 60 seconds in it, with a test picture and a tone:

```sh
ffmpeg -f lavfi -i testsrc2=size=1280x720:rate=30 -f lavfi -i sine=frequency=440:sample_rate=48000 -t 60 -c:v libx264 -pix_fmt yuv420p -g 60 -c:a aac /srv/media/demo.mp4
```

The server carries H.264 and H.265 video and AAC audio. `-g 60` puts a keyframe every 2 seconds, which is the default length of the server's segments.

## Hash a password

The API asks for a user and a password, and the config file holds the password's hash, never the password.
Choose a password of 12 bytes or more, and hash it:

```sh
openstreamer hash-password
```

The command asks for the password twice, and prints its hash: one line that starts with the name of its algorithm, `pbkdf2-sha256`.
Keep the line for the config file.

## Make a token secret

The stream of this page takes a publisher, which the next page sends, and a publisher needs a token.
The server signs tokens with a secret of the config file. Make one:

```sh
openssl rand -hex 32
```

Keep the line it prints for the config file.

## Write the config file

Save this text as `openstreamer.yaml`:

```yaml config
version: 1
server:
  http:
    listen: ":8080"
  api:
    listen: "127.0.0.1:8081"
  rtmp:
    listen: ":1935"
users:
  - name: <user>
    role: editor
    password: <password-hash>
sessions:
  token_secret: <token-secret>
vod:
  - name: movies
    path: /srv/media
streams:
  - name: demo
    inputs:
      - url: publish://
      - url: movies://demo.mp4
    outputs:
      hls: true
      dash: true
```

Replace the three placeholders:

| Placeholder | Write |
|---|---|
| `<user>` | The name you sign in with, in lower case, such as `ops`. |
| `<password-hash>` | The line that `openstreamer hash-password` printed. |
| `<token-secret>` | The line that `openssl rand -hex 32` printed. |

Each section of the file does one thing:

| Section | What it sets |
|---|---|
| `server` | The listeners. HLS and DASH play on port 8080, and RTMP takes publishers on port 1935. The API listens on port 8081 of the loopback address only, because it has no TLS. |
| `users` | One user with the `editor` role, who may read and change everything. |
| `sessions` | The secret that signs tokens. |
| `vod` | A VOD mount named `movies`, which is the directory `/srv/media`. |
| `streams` | The stream `demo`. Its first input is its publisher, and its second input is the file `demo.mp4` of the mount. It plays over HLS and DASH. |

The inputs of a stream are in order of priority.
While nobody publishes to `demo`, the stream plays the file, in a loop. A publisher takes over once it has sent media for 10 seconds.

The file holds the hash and the secret, so the server starts only when nobody but you may read it:

```sh
chmod 600 openstreamer.yaml
```

> **Caution:** Keep `openstreamer.yaml` out of version control. The repository's `.gitignore` ignores it at the root of the checkout only, so a copy anywhere else, or a forced `git add`, still reaches a commit.

## Start the server

In the first terminal, start the server with the file:

```sh
openstreamer -config openstreamer.yaml
```

The server prints one line for each listener it bound, its name and then its address:

```text
http [::]:8080
api 127.0.0.1:8081
rtmp :1935
```

Then it runs until you stop it, and writes its log on standard error, one JSON object per line.

## Check it worked

In the second terminal, ask the server whether it is up. `/healthz` takes no credentials:

```sh
curl http://127.0.0.1:8081/healthz
```

```json
{"status":"ok"}
```

Then read the status of the stream, with your user and password:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/demo/status
```

The answer is one line of JSON. Three of its fields say that the stream plays the file:

| Field | Value |
|---|---|
| `state` | `running` |
| `active_input` | `1`: the second input, the file. The first input waits for a publisher. |
| `served` | `["demo"]`: the names the stream plays under. |

## Troubleshooting

The server refuses a file that it cannot use, and exits with one line that starts with `openstreamer:`.

| The line holds | Fix |
|---|---|
| `must be mode 0600` | Run `chmod 600 openstreamer.yaml`. |
| `users[0].password` | Paste the whole line that `openstreamer hash-password` printed. |
| `bind: address already in use` | Another program holds the port that the line names. Stop it, or change the `listen` key that the line names. |

`openstreamer hash-password` refuses a password shorter than 12 bytes, and two entries that differ.

## Clean up

Keep the server running for [Play a first stream](first-stream.md).
To stop it, press Ctrl+C in its terminal. The server stops its API, then its streams, then its listeners.

When you no longer want the files of this page, remove them:

```sh
rm openstreamer.yaml
sudo rm -r /srv/media
```

## What's next

- [Play a first stream](first-stream.md) plays `demo`, and publishes to it.
- [Config file](../reference/config.md) lists every key of the file.
