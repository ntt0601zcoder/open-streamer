---
title: Build from source
description: Build the server and the transcoder from a checkout.
type: how-to
audience: [developers]
---

This page builds every binary of Open Streamer from a checkout of its source, for working on the code.
To install a release build on a server instead, follow [Install](../getting-started/install.md).

## Before you begin

- Go at the version that `go.mod` names, 1.26.12, or newer. CI builds with exactly that version.
- `git` and `make`.
- For the transcoder: a Linux machine on `amd64` or `arm64`; Docker, which your user can run without `sudo`; and `curl`, `sha256sum`, `tar` with `xz`, `flock` and `pkg-config`.

Only the transcoder needs more than Go, `git` and `make`.
The server and the other binaries are pure Go, and build on any system that Go supports.

## Steps

### Get the source

```sh
git clone https://github.com/ntt0601zcoder/open-streamer.git
cd open-streamer
```

v2 is developed on the branch `main`, which the clone checks out.
To build a release instead, run `git checkout <version>` with its tag, such as `v2.0.0`.

### Build the server

```sh
make build
```

`make build` is another name for `make openstreamer`.
It writes the server to `bin/openstreamer`, and stamps it with a development version: the content of the file `VERSION`, `-dev+` and the first 12 hex digits of the commit, with `.dirty` when the work tree differs, or `-dev+unknown` outside a git checkout of this repository.
Only the release run stamps the bare version, as [Make a release](release.md) describes.
It needs no network once Go has the modules, and no tool beyond Go: the console and this documentation are embedded in the binary.

The server builds for other systems with Go's own cross build, as CI does for Windows and macOS:

```sh
GOOS=windows go build -o /dev/null ./cmd/openstreamer
GOOS=darwin go build -o /dev/null ./cmd/openstreamer
```

The transcoder runs on Linux only. On a system that is not Unix, a stream that needs it fails with an error that wraps `errors.ErrUnsupported`.

### Build the developer tools

The other binaries under `cmd/` build with `go build`, or run with `go run`:

```sh
go build -o bin/ ./cmd/osdev ./cmd/osconform ./cmd/osdocs ./cmd/osconsolesync ./cmd/osci
```

The [CLI reference](../reference/cli.md) describes each of them.
`make docs-serve` runs `osdocs` to preview these pages.

### Build the transcoder

```sh
make ostranscoder
```

The target works in three stages:

1. `scripts/ffmpeg-dev.sh` downloads the pinned FFmpeg 8.1 shared build for your machine's architecture, checks its SHA-256, and unpacks it into a cache in your home directory. Later builds reuse it with no network.
2. It builds the image `osv2-ci-peers:m4a` from `testdata/peers/Dockerfile.ci`, the first time only. The image is Ubuntu 24.04, as CI's runners are.
3. In a throwaway container of that image, `scripts/bundle-ostranscoder.sh` builds `cmd/ostranscoder` with cgo and the build tag `libav`, and bundles it with the FFmpeg libraries it loads.

The bundle is `dist/ostranscoder-<arch>`, where `<arch>` is your machine's, `amd64` or `arm64`: there is no cross build.
It holds `ostranscoder`, its libraries under `lib`, and the licences of FFmpeg, of the libraries built into it and of the font of text watermarks.
It runs from any directory on a Linux with glibc 2.39 or newer.

A plain `go build ./...` builds `cmd/ostranscoder` without the tag, as a stub that exits 2.
The tests of the two cgo packages run in the same container with `make test-transcode`, which [Testing and CI](testing-and-ci.md) describes.

### Point the server and the tests at the transcoder

The server looks for `ostranscoder` next to its own binary, or where [`server.transcoder.binary`](../reference/config.md#server.transcoder.binary) says.
The tests that need a real child read `OS_TRANSCODER`. On `arm64`, write `arm64` in place of `amd64` here and below:

```sh
export OS_TRANSCODER="${PWD}/dist/ostranscoder-amd64/ostranscoder"
```

### Make the test fixtures again

The media files under `testdata/fixtures/` are committed, so a build never needs them made.
After a change to `testdata/fixtures/gen.sh`, make them again with `make fixtures`.
It needs an `ffmpeg` with `libx264` and `libx265` on your `PATH`, and its output is the same byte for byte at every run.

## Check it worked

```sh
bin/openstreamer -version
dist/ostranscoder-amd64/ostranscoder -version
```

The first command prints the version of your build.
The second prints one line that starts with `ostranscoder wire 4`: the version of the [wire protocol](../reference/wire-protocol.md), then the version of `libavcodec`.

## Troubleshooting

- **`make ostranscoder` fails at the download.** The first build needs the network to fetch FFmpeg. A download whose checksum does not match stops the build before anything is unpacked: check your network, and run it again.
- **`ostranscoder` exits 2 at once, after one line on stderr.** That binary was built by `go build`, without the tag `libav`. Use the bundle that `make ostranscoder` writes.
- **A test skips, naming `ostranscoder`.** It found no transcoder: set `OS_TRANSCODER`, or put the bundle's `ostranscoder` on your `PATH`.

## See also

- [Testing and CI](testing-and-ci.md)
- [Code conventions](code-conventions.md)
- [Packages](../reference/packages.md)
