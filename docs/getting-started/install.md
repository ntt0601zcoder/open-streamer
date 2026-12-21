---
title: Install
description: Build Open Streamer from source and put its binaries in place.
type: tutorial
weight: 10
audience: [operators]
---

Open Streamer is two binaries.
`openstreamer` is the server, and `ostranscoder` is the transcoder that the server starts for each stream with a ladder or a thumbnail.
This page builds both from the source code and installs them, so that the next pages can start the server.

## Objectives

- Get the source code.
- Build the server, `bin/openstreamer`.
- Build the transcoder's bundle, `dist/ostranscoder-<arch>`.
- Install both binaries in the install layout, and check that they run.

## Before you begin

- A Linux machine on `amd64` or `arm64`, and a user that may run `sudo`.
- Go 1.26.12 or newer, `git` and `make`.
- For the transcoder: Docker, which your user can run without `sudo`; `curl`, `sha256sum`, `tar` with `xz`, and `pkg-config`, which fetch and check the FFmpeg libraries on the host; and access to the network the first time you build it.

The server alone builds with Go, `git` and `make`, on any system that Go supports.
The transcoder links the FFmpeg 8.1 libraries, so its build runs on Linux, in a container.
A stream without a ladder or a thumbnail needs no transcoder.
You can skip the transcoder now, and build it before the tutorial [Build a ladder](../tutorials/build-a-ladder.md).

## Get the source code

Clone the repository at the tag of a release, such as `v2.0.0`:

```sh
git clone --branch <version> https://github.com/ntt0601zcoder/open-streamer.git
cd open-streamer
```

> **Note:** To build the development version instead, the head of the branch `main`, leave out `--branch <version>`.

Run the commands of the next sections from the `open-streamer` directory.

## Build the server

```sh
make build
```

The build writes the server to `bin/openstreamer`.
It needs no network once Go has the modules, and no tool beyond Go, `git` and `make`: the console and this documentation are part of the binary.

Ask the binary for its version:

```sh
bin/openstreamer -version
```

It prints the version of the build. A build from a checkout prints the content of the file `VERSION`, `-dev+` and the first 12 hex digits of the commit, such as `v2.0.0-dev+0123456789ab`, with `.dirty` when the work tree differs from the commit. A release prints its bare version.

## Build the transcoder

```sh
make ostranscoder
```

The build runs in a Docker container of Ubuntu 24.04, which it removes when it is done.
The first build makes the container's image, `osv2-ci-peers:m4a`, and downloads the FFmpeg 8.1 libraries into a cache in your home directory. A later build reuses both.

The build writes the bundle to `dist/ostranscoder-<arch>`, where `<arch>` is `amd64` or `arm64`:

| Path | What it is |
|---|---|
| `ostranscoder` | The transcoder. |
| `lib` | The FFmpeg libraries that `ostranscoder` loads. They stay beside it. |
| `LICENSE-ffmpeg` and `LICENSE-dejavu` | The licences of FFmpeg and of the font of text watermarks. |
| `LICENSE-libraries` | The licence notice of every library built into the bundled FFmpeg, one folder each, with the list (`linux64.list` or `linuxarm64.list`) naming each library, its licence and the exact source it was built from. `THIRD-PARTY` files hold the code vendored in a library and, for rav1e and librsvg, every Rust crate and Rust's standard library. |

The transcoder's software codecs are among those libraries: x264 and x265 (GPL-2.0-or-later), SVT-AV1 (BSD-3-Clause-Clear, with the Alliance for Open Media Patent License 1.0) and dav1d (BSD-2-Clause).

The bundle runs on any Linux with glibc 2.39 or newer, from any directory.

## Install the binaries

The install layout puts the binaries in these places:

| Path | What it holds |
|---|---|
| `/usr/local/bin/openstreamer` | The server. |
| `/usr/local/lib/openstreamer/` | The transcoder's bundle. |
| `/usr/local/bin/ostranscoder` | A link to the bundle's `ostranscoder`. |

Install the server:

```sh
sudo install -m 0755 bin/openstreamer /usr/local/bin/openstreamer
```

Install the transcoder, if you built it. Replace `<arch>` with `amd64` or `arm64`:

```sh
sudo install -d -m 0755 /usr/local/lib/openstreamer
sudo cp -r dist/ostranscoder-<arch>/. /usr/local/lib/openstreamer/
sudo ln -sf /usr/local/lib/openstreamer/ostranscoder /usr/local/bin/ostranscoder
```

The server looks for `ostranscoder` next to its own binary when it starts, unless the config names another with [`server.transcoder.binary`](../reference/config.md#server.transcoder.binary).
The link puts it there, and the bundle keeps the libraries beside the real file.

## Check it worked

Run both binaries from your `PATH`:

```sh
openstreamer -version
ostranscoder -version
```

The first command prints the version of the build. The second prints one line that starts with `ostranscoder wire`.

## Clean up

The next pages use these binaries, so keep them.
When you no longer want them, remove them:

```sh
sudo rm /usr/local/bin/openstreamer /usr/local/bin/ostranscoder
sudo rm -r /usr/local/lib/openstreamer
```

## What's next

- [Write a first config](first-config.md) writes the config file and starts the server.
- [Run as a service](../how-to/run-as-a-service.md) runs the server under systemd, with the rest of the install layout.
