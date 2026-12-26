<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/logo/logo/logo-dark.svg">
  <img src="docs/logo/logo/logo-light.svg" alt="" width="284" height="64">
</picture>

# Open Streamer

[![Go Reference](https://pkg.go.dev/badge/github.com/ntt0601zcoder/open-streamer/v2.svg)](https://pkg.go.dev/github.com/ntt0601zcoder/open-streamer/v2)
[![Release](https://github.com/ntt0601zcoder/open-streamer/actions/workflows/release.yml/badge.svg?branch=release)](https://github.com/ntt0601zcoder/open-streamer/actions/workflows/release.yml)
[![Coverage](https://codecov.io/gh/ntt0601zcoder/open-streamer/branch/main/graph/badge.svg)](https://codecov.io/gh/ntt0601zcoder/open-streamer)
[![License: MIT](https://img.shields.io/badge/License-MIT-yellow.svg)](LICENSE)

Open Streamer is a live media server written in Go.
It takes streams in over RTMP, RTSP, SRT, HTTP and UDP, and from files.
It can transcode them into a ladder of renditions, and it plays them out
over HLS, DASH, HTTP-TS, RTMP, RTSP and SRT, with failover between inputs,
DVR, play tokens and webhooks.
One YAML file configures it, and a REST API and a web console manage it
while it runs.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/readme/architecture-dark.svg">
  <img src="docs/readme/architecture-light.svg" alt="The architecture of Open Streamer: live sources, files and other streams feed a pipeline that fails over between them, and hubs hand the frames to an optional transcoder and to the outputs">
</picture>

[Architecture](docs/concepts/architecture.md) follows a stream through each
of these parts.

## Quick start

With Go and `make`:

```sh
make build                                    # bin/openstreamer, pure Go
bin/openstreamer hash-password                # the hash of the API user's password
install -m 600 cmd/openstreamer/openstreamer.example.yaml openstreamer.yaml
$EDITOR openstreamer.yaml                     # the user, its hash and a stream
bin/openstreamer -config openstreamer.yaml
```

[Getting started](docs/getting-started/_index.md) explains each step,
writes a first config, and plays its first stream. Streams with renditions
or thumbnails also need the transcoder, `make ostranscoder` on Linux.

## Documentation

The documentation is a site built from the Markdown pages under
[`docs/`](docs/index.md):

- on GitHub Pages, for every release and for the development branch:
  <https://ntt0601zcoder.github.io/open-streamer/>;
- on a running server, at `/docs/` on its API listener, such as
  `http://127.0.0.1:8081/docs/`, for the version that server runs.

| You want to | Start at |
|---|---|
| Install the server and run a first stream | [Getting started](docs/getting-started/_index.md) |
| Do one task, such as TLS, DVR or play tokens | [How-to guides](docs/how-to/_index.md) |
| Look up a config key, an API route or a metric | [Reference](docs/reference/_index.md) |
| Understand how the server works | [Concepts](docs/concepts/_index.md) |
| Upgrade from an earlier version | [Release notes](docs/releases/_index.md) |
| Build from source, test, or write these pages | [Contribute](docs/contribute/_index.md) |

`make docs-serve` previews the pages at `http://127.0.0.1:8099/docs/`.

## The console

The server carries a web console at `/console/` on its API listener.
[The console](docs/concepts/console.md) describes it, and
[Use the console](docs/how-to/use-the-console.md) shows how to sign in.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/stream-dark.webp">
  <img src="docs/screenshots/stream-light.webp" alt="A stream's page in the console: the player, its play URLs and the live state">
</picture>

| | |
|---|---|
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/streams-grid-dark.webp"><img src="docs/screenshots/streams-grid-light.webp" alt="The streams as cards with thumbnails" width="400"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/stream-edit-transcoder-dark.webp"><img src="docs/screenshots/stream-edit-transcoder-light.webp" alt="A rendition of the ladder in the stream editor" width="400"></picture> |
| <picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/sessions-dark.webp"><img src="docs/screenshots/sessions-light.webp" alt="The play and publish sessions" width="400"></picture> | <picture><source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/dvr-recording-dark.webp"><img src="docs/screenshots/dvr-recording-light.webp" alt="The timeline of a recording, with a span playing" width="400"></picture> |

[Screenshots](docs/screenshots/README.md) shows every page, in the light and
the dark theme.

## Releasing

[Make a release](docs/contribute/release.md) is the release procedure.

## Security

[SECURITY.md](SECURITY.md) says how to report a vulnerability, and
[Security model](docs/concepts/security-model.md) describes what the server
protects and how.

## Licence

Open Streamer is under the MIT licence: see [LICENSE](LICENSE).
