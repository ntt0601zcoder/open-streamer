---
title: Invariants
description: The rules the code keeps everywhere.
type: concept
audience: [developers]
---

An invariant is a rule that holds in every package, at every commit.
Where a test guards a rule, the rule names it.
The design behind these rules is in `docs/REBUILD_PLAN.md`, which [Design history](../contribute/design-history.md) links: its first section lists the faults of v1 that several of them answer.

## The module

- The module path is `github.com/ntt0601zcoder/open-streamer/v2`: Go wants the major version in the path from v2 on, and refuses a release tag without it.
- `go build ./...`, `go vet ./...` and `go test ./...` work on a machine with Go alone. The only code that needs cgo, `cmd/ostranscoder` and `internal/transcode/native`, builds only with the build tag `libav`, and without it `cmd/ostranscoder` is a stub.
- The server, `openstreamer`, is pure Go and builds for any system that Go supports.
- A package under `pkg/` never imports a package under `internal/`.
- What no independent library provides is written as a reusable package under `pkg/`.

## Libraries

The module depends only on libraries that are not the core of another streaming product.
The approved set is:

| Library | What it is for |
|---|---|
| `github.com/Eyevinn/mp4ff` | H.264, H.265 and AAC parsing, and fMP4 boxes. |
| `github.com/pion/rtp` and `github.com/pion/sdp/v3` | RTP packets and SDP. |
| `github.com/datarhei/gosrt` | SRT, vendored with four patches under `third_party/gosrt`. |
| `github.com/asticode/go-astiav` | FFmpeg's libraries, in the transcoder only. |
| `google.golang.org/protobuf` | Its `encoding/protowire` package only, for the [wire protocol](../reference/wire-protocol.md). |
| `go.yaml.in/yaml/v3` | The config file. |
| `github.com/oschwald/maxminddb-golang/v2` | The GeoIP country lookup of playback policies (`sessions.geoip_db`), read whole into memory. |
| `github.com/stretchr/testify` | Tests. |

The standard library covers the rest:

- HTTP routing is `net/http`'s `ServeMux`, with no router library.
- Metrics are the project's own text exposition, in `internal/metrics`, with no Prometheus client library.
- Password hashing is `crypto/pbkdf2`.
- SRTP is the project's own `pkg/srtp`.

The libraries of `bluenviron` (mediacommon, gortsplib and gohlslib) and `q191201771/lal` are never used, and no code is copied from them.
A tool runs with `go run` at a pinned version, and is never added to `go.mod`.
A new dependency needs the maintainer's approval first.

## The media path

- A timestamp on a `media.Frame` is an `int64` in 90 kHz ticks (`media.ClockRate`). The media path uses no `time.Duration` and no milliseconds.
- One clock per stream, in `internal/clock`, turns source time into stream time.
- Every frame carries its epoch, so a consumer that lost frames still sees a change of source.
- The packages `internal/media`, `internal/ts`, `internal/clock` and `internal/hub` start no goroutine.
- `hub.Write` never blocks, whatever a subscriber does. A subscriber that falls behind skips to the next whole group of pictures, and is told how many frames it lost. `TestHubWriteNeverBlocks` guards it.
- An audio frame always has `Key` true and `RASL` false.
- A video frame's `Data` never holds a VPS, SPS, PPS or AUD NAL unit. They live only in the frame's `TrackConfig`.
- An AV1 video frame's `Data` never holds a temporal delimiter or a sequence header OBU; the sequence header lives only in its `TrackConfig`.
- One MPEG-TS demuxer and one muxer serve the whole server, in `internal/ts`. Other packages use `pkg/mpegts` for its smaller parts only, such as the packet size and the timestamp decoder.

## The transcoder

- `internal/transcode/picture` is pure Go, and never imports cgo.
- Text that an operator writes never enters a libavfilter graph string.
- An operator's font reaches the child as bytes in a message, never as a path.

## The control plane

- Every change of the config, from the API or from a reload, goes through one function, `server.apply`, under one lock. Nothing is ever half applied.
- A stream runs resolved against its template, but the config file and the API keep the stream as it was written. Only `GET /api/v1/streams/<name>/resolved` shows the merged form.
- A runtime stream lives in memory only, and never reaches the config file.
- A stream field that is new must reach every place [Add a stream field](../contribute/add-a-stream-field.md) lists. `TestResolveCoversEveryField` fails for one that does not reach `spec.Resolve`.
- Every route of the media listener goes through the play gate. `TestServerEveryMediaRouteGated` guards it.
- Publishing an event never waits on a consumer, so the media path may publish.

## Secrets and paths

- No secret, token, password, key or stream key reaches a log, a metric, an error, an event or a response. The exceptions are answers to the client that needs it:
  - The route that mints a play or publish token, and the login, answer with the token.
  - A playlist or MPD of a protected stream carries the viewer's own token in each URI.
  - A `DESCRIBE` answer under SRTP carries the session's keys.
- No error of the VOD library holds a host path.
- A secret field is masked in every response, and a mask written back keeps the stored secret.
- The handler of the server's logger scrubs every record, so a URL that carries credentials is redacted before it is written.
- A file of a VOD mount, or of a webhook's file root, is opened through `os.Root`, so no name leaves its directory.
- The tools and harnesses read a local file through `ingest.ParseDev` and `ingest.OpenDev`, and the server never does. `TestDevOnlyInTools` guards it.

## Tests

- A test opens a fixture as `../../testdata/fixtures/` and the file's name, or with one more `../` from a deeper package.
- A test binds `127.0.0.1:0`, or a free high port. Only CI binds the RTMP default port, under `OS_TEST_BIND_1935`.
- No private key is committed. Tests make their certificates with `pkg/tlstest`.

[Code conventions](../contribute/code-conventions.md) covers how the code is written, and the [package list](../reference/packages.md) says where each rule lives.
