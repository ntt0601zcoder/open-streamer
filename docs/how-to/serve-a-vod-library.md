---
title: Serve a VOD library
description: Play the files of a mounted directory as streams.
type: how-to
audience: [operators]
---

A VOD mount is a named directory of video files on the server's disk.
A stream reads a file of a mount as its input, in a loop, and the API lists, uploads, serves and deletes the files.
This guide adds a mount, uploads a file to it, and makes a stream that plays the file.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A video file: MP4, MOV or M4V, or MPEG-TS with 188-byte packets, with H.264 or H.265 video and AAC audio.
- `curl` and `jq`, and a user with the `editor` role.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Create the directory

Create the mount's directory, owned by the user that runs the server:

```sh
install -d -o openstreamer -g openstreamer -m 0750 /srv/media/movies
```

### Add the mount

Add the mount to the `vod` section of the config file:

```yaml fragment
vod:
  - name: movies
    path: /srv/media/movies
```

- `name` is the scheme of the mount's inputs. It is 1 to 32 characters of `a` to `z`, `0` to `9` and `-`, a letter first. It may not be an input scheme such as `http` or `srt`, or a name kept for a later one.
- `path` is an absolute directory with no `.` or `..` segment and no trailing `/`. It may not be, hold or lie inside `/etc`, `/sys`, `/proc`, `/boot`, `/root`, `/dev` or `/run`.
- No other path of the config may lie inside a mount, or hold one: `server.assets_dir`, `dvr.dir`, `webhooks.file_root`, the TLS files and the config file. Two mounts may share or nest directories.
- The config holds at most 64 mounts.

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The `vod` section applies without a restart, with the streams, as one edit.
The server does not look at the directory when it reads the config: a mount whose directory is missing is not available, and it works as soon as the directory is there.

### Upload a file

Send the file's bytes to its path in the mount:

```sh
curl -u <user>:<password> -T a.mp4 \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/octet-stream' \
  http://127.0.0.1:8081/api/v1/vod/movies/files/clips/a.mp4
```

The server answers 201 with the file's entry, or 200 when it replaced a file.
It makes the directories of the path that are missing, here `clips`.

- A file is `.mp4`, `.m4v`, `.mov` or `.ts`, in any case, and at most 32 GiB.
- Its first bytes must be of its type, or the server answers 422 with `invalid_vod_file`. Nothing deeper is checked.
- The bytes go to a temporary file that replaces the old file at the end. A stream that plays the old file reads it to the end of its pass, and reads the new one at the next.

You can also copy files into the directory by hand.

### List the files

List one directory of the mount, here `clips`:

```sh
curl -s -u <user>:<password> 'http://127.0.0.1:8081/api/v1/vod/movies/files?dir=clips' \
  | jq '.entries[] | {name, size, input, used_by}'
```

```json
{
  "name": "a.mp4",
  "size": 278041,
  "input": "movies://clips/a.mp4",
  "used_by": []
}
```

Without `dir`, the route lists the root of the mount.
It lists the directories first, then the files, at most 10000 entries.
It shows only the files that an input could read: a hidden file, a link that leaves the mount, or a file of another type is not listed.

### Make a stream that plays the file

Write the file's `input` as the stream's input:

```yaml stream
name: film
inputs:
  - url: movies://clips/a.mp4
outputs:
  hls: true
```

Reload the config, as above.

- The URL is the mount's name, `://`, and the path of the file from the mount's root. The path is taken as written: a space is a space, and nothing is percent-decoded.
- A VOD input always loops, and is read at real time. It takes no query, so a URL with `?` is refused.
- Each pass over the file is one discontinuity for the players, as a failover is.
- A file that is missing does not stop the stream from being written. The input fails when it opens, and the server tries it again until the file is there.

A VOD input after a live one is a backup slate: the stream plays the file while the live input is down. [Fail over between inputs](fail-over-between-inputs.md) sets up such a list.

### Delete a file

```sh
curl -u <user>:<password> -X DELETE -H 'X-Requested-By: curl' \
  http://127.0.0.1:8081/api/v1/vod/movies/files/clips/a.mp4
```

The server answers 204.
While a stream's input names the file, running or not, it answers 409 with `vod_file_in_use`, and lists the streams.
A delete removes one file, never a directory.

## Check it worked

List the mounts:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/vod
```

```json
{"mounts":[{"name":"movies","available":true,"used_by":["film"]}]}
```

`available` is true when the server can open the mount's directory.
`used_by` lists the streams that read a file of the mount.

Then play the stream:

```sh
ffplay http://media.example.net:8080/live/film/hls/index.m3u8
```

A viewer can also fetch the file itself, with ranges, from `GET /api/v1/vod/movies/files/clips/a.mp4`.

## Troubleshooting

**The server refuses the stream, and says that a file is read through a VOD mount.**
The input is a path, or a `file://` URL. Write it as `<mount>://<path>`, with the name of a mount.

**The server refuses the stream with `no VOD mount is named`, or says that a VOD input names its mount in lower case.**
The mount is not in the config, or its name is written in another case. The first message lists the mounts of the config.

**The stream's `last_error` ends in `no such file`.**
The file is missing from the mount. The input recovers by itself once the file is there.

**A route answers 503 with `unavailable`.**
The server cannot open the mount's directory, or the file system failed. The server's log has the cause, and the answer never holds the directory.

**An upload answers 409 with `conflict`.**
The path is a directory, or lies under a file.

## See also

- [Inputs](../reference/inputs.md#mount) describes the `<mount>://` input.
- [Config file](../reference/config.md#vod.name) has the keys of `vod`.
- [API](../reference/api.md) has the VOD routes.
