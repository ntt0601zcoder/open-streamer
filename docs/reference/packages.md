---
title: Packages
description: The Go packages and what each one does.
type: reference
audience: [developers]
---

This page lists every Go package of the module `github.com/ntt0601zcoder/open-streamer/v2`, grouped by the part of the server it belongs to.
Each package's `doc.go`, or its package comment, says more.
`TestEveryPackageListed` checks that the tables below hold exactly the directories under `cmd/`, `internal/` and `pkg/` that hold a Go file other than a test, and the root package `docs`.

The layout follows three rules:

- `cmd/` holds the binaries, one directory each.
- `internal/` holds the server's packages, which no other module may import.
- `pkg/` holds the project's own reusable libraries. A package under `pkg/` never imports one under `internal/`, so it can move to a module of its own.

[Architecture](../concepts/architecture.md) shows how the parts fit together, and [Invariants](../concepts/invariants.md) lists the rules they keep.

## Binaries

| Package | What it does |
|---|---|
| `cmd/openstreamer` | The server. It reads one config file and runs its streams, its listeners and the API. It also hashes passwords and signs tokens. |
| `cmd/ostranscoder` | The transcoder child that the server starts for each stream with a ladder or thumbnails. It needs cgo and FFmpeg 8.1, and builds with the build tag `libav`; without it, the binary is a stub that exits 2. |
| `cmd/osconform` | A developer's tool that reads one output, over HLS, DASH, HTTP-TS, RTMP, RTSP or SRT, and prints each conformance violation it finds. |
| `cmd/osdev` | A development harness that serves input URLs as live streams, with no config file and no API. |
| `cmd/osconsolesync` | Pins a release of the web console into `internal/console`, and checks the pinned copy against its lock. |
| `cmd/osdocs` | Builds, generates and serves this documentation site. |
| `cmd/osci` | Runs one shard of the test suite, as CI does, merges the coverage profiles of the shards, and collects the licences of the Go modules in a release. |
| `cmd/ossoak` | A developer's tool for the soak: prepares its data directory with a release, checks the host, runs the load, and reports what the judge found. |

The [CLI reference](cli.md) lists the flags of every binary.

## The media path

| Package | What it does |
|---|---|
| `internal/media` | The types that cross package boundaries on the media path: `Frame`, `TrackConfig`, the codecs, and the 90 kHz time base. |
| `internal/ingest` | Reads media from input URLs, one reader for each scheme, and hands it on as frames in source time. |
| `internal/ts` | The one MPEG-TS demuxer and muxer of the server, on top of `pkg/mpegts`. |
| `internal/clock` | Turns source timestamps into stream time and starts a new epoch at each break in the source. It is the only place that rewrites time. |
| `internal/pipeline` | Runs a stream's inputs into its hub: each input's frames go through the stream's clock, onto a fixed track layout, and into the hub. It also swaps inputs while the stream runs. |
| `internal/hub` | Fans frames out to subscribers without ever blocking the writer. A subscriber that falls behind skips to the next whole group of pictures. |
| `internal/meter` | Counts bytes and frames on the media path with atomics, and turns the totals into smoothed rates (EWMA, τ 5 s) for the stream statistics. |
| `internal/segment` | Cuts the hub's stream into segments on the key frames of one anchor track, so every packager shares one set of segment times. |

## Containers

| Package | What it does |
|---|---|
| `internal/mux/fmp4` | Writes CMAF init and media segments of one track. |
| `internal/mux/flv` | Turns hub frames into RTMP messages: the sequence headers, the metadata, and the timestamps of each connection. |
| `internal/mux/rtp` | Turns the hub frames of one RTSP play session into RTP packets and RTCP sender reports. |

## Outputs

| Package | What it does |
|---|---|
| `internal/output/live` | Packages a stream for HLS, in TS and fMP4, and for DASH, and serves the playlists, the MPD and the segments. |
| `internal/output/httpts` | Serves a stream as one continuous MPEG-TS response. |
| `internal/output/tsstream` | Writes a stream as one continuous MPEG-TS byte stream, for the outputs that stream TS: HTTP-TS and SRT. |
| `internal/output/srtout` | Serves streams to SRT receivers, and takes SRT publishers for the auto-publish routes. |
| `internal/output/rtmpplay` | Serves streams to RTMP players. |
| `internal/output/rtspplay` | Serves streams to RTSP players, and takes RTSP RECORD sessions for publishing. |
| `internal/output/rtmppush` | Pushes a stream to another RTMP server, such as a CDN's ingest. |
| `internal/rtmpsrv` | Shares one RTMP listener per address between the inputs that take publishers and the outputs that serve players. |
| `internal/dvr` | Records a stream's CMAF segments to disk, and serves them back as time-shifted HLS and DASH. |

## Transcoding

| Package | What it does |
|---|---|
| `internal/transcode` | The host side of the transcoder: it supervises one `ostranscoder` child per stream, maps epochs, merges the renditions back into hubs, and runs the thumbnailer of a stream with no ladder. |
| `internal/transcode/wire` | The protocol between the host and the child: length-prefixed protobuf messages, coded by hand with `protowire`. The [wire protocol](wire-protocol.md) page describes it. |
| `internal/transcode/native` | The child's media pipeline on libavcodec: it decodes once, deinterlaces, draws the watermark, scales and encodes the ladder, and re-encodes the audio. It needs cgo and the build tag `libav`. |
| `internal/transcode/picture` | The watermark and thumbnail settings, and the resize and deinterlace modes, that the host and the child share, in pure Go. |
| `internal/codecs` | The one table of the video codecs a rendition encodes: H.264, H.265 and AV1, with their encoders, presets, profiles, levels and minimum sizes. The stream spec, the transcoder host and the child read it. |

## The control plane

| Package | What it does |
|---|---|
| `internal/spec` | The stream document and the template: decoding, validation, redaction, the ETag, `Diff` and `Resolve`. It is pure data and starts no goroutine. |
| `internal/config` | The one YAML config file: strict parsing, the edits of one stream in the node tree, masking, and atomic writes. |
| `internal/stream` | Runs the streams: one supervisor per stream, and a manager that judges an edit of the whole set and answers the outputs' lookups. |
| `internal/server` | The `openstreamer` process: its listeners, the wiring of every service, and the one path that applies a change of the config. |
| `internal/api` | The REST API, its roles, and its OpenAPI document. |
| `internal/auth` | The API's users, their PBKDF2 password hashes, the limiter of failed logins, and the sign-ins with their tokens. |
| `internal/certs` | The server's one certificate pair, read again while the server runs. |
| `internal/sessions` | The play and publish sessions, the gate that checks their tokens, and the player limits. |
| `internal/token` | Signs and verifies play and publish tokens. |
| `internal/policy` | Judges a play request by the rules of a playback policy, and signs and verifies the policy tokens in v1's format. It does no I/O. |
| `internal/geoip` | Looks up the country of a client's address in the MaxMind DB of `sessions.geoip_db`, read whole into memory. |
| `internal/publish` | The publishers that push to the server over RTMP, SRT and RTSP, and the named slots that a `publish://` input takes them from. |
| `internal/autopublish` | Routes each publisher of the shared listeners to its stream, and makes the runtime streams of the templates' prefixes. |
| `internal/vod` | The VOD library: the named mounts and every file operation inside them. |
| `internal/asset` | The asset directory: watermark images and fonts, their checks and their quota. |
| `internal/events` | The event bus and the list of its events. |
| `internal/webhook` | Delivers events to HTTP receivers and to local files. |
| `internal/eventfeed` | The live event feed behind `GET /api/v1/events`. |
| `internal/console` | Serves the web console, whose pinned build is committed under `internal/console/site/`. |
| `internal/static` | Serves the files of an embedded file system over HTTP, for the console and this site alike. |
| `internal/metrics` | Writes the Prometheus text format with no client library. |
| `internal/logging` | Builds the server's `slog` logger, whose handler scrubs secrets from every record. |
| `internal/redact` | Hides credentials and stream keys in URLs and RTMP paths, and the sign-in tokens of the API, before they reach an error, a log or a response. |

## Documentation

| Package | What it does |
|---|---|
| `docs` | Embeds the Markdown sources of this site, and holds the tests that check the pages against the code. |
| `internal/docsite` | Builds the site from those sources, for `/docs/` on the server and for GitHub Pages, and holds the handler that serves it. |
| `internal/docsite/apiref` | Generates the [API reference](api.md) from the OpenAPI document. |

## Soak

These packages are the tooling of the soak: a run of a released server under load for seven days, and the judge of that run.
The server imports none of them.

| Package | What it does |
|---|---|
| `internal/soak` | The soak as data: its rows, bounds, ports, players, timetable and two runs, the records of its ledger, and the judge that turns them into findings and a verdict. |
| `internal/soak/sample` | Takes the heartbeat: one reading of the server, its children and the host every ten seconds, whatever fails. |
| `internal/soak/player` | Plays the server's outputs: long-lived players that check output time, short windows under the conform rules, and bursts of sessions. |
| `internal/soak/load` | Runs the sources, MediaMTX and the decode probes in containers of their own. |
| `internal/soak/control` | Drives a run: the client of the API, the webhook receiver, the reader of the event feed, and the scheduler of the operations. |
| `internal/soak/scriptstest` | Runs the tests of the soak's root scripts, `scripts/soak/*.test.sh`. It has no code of its own. |

## Libraries under pkg

| Package | What it does |
|---|---|
| `pkg/mpegts` | The MPEG-TS layer: a packet reader that resynchronises after loss, PAT and PMT, PES assembly, a writer, timestamp unwrapping and ADTS parsing. |
| `pkg/h26x` | H.264 and H.265 parameter sets and slice headers, picture order counts, and decode timestamps derived from presentation order. |
| `pkg/av1` | AV1 in the low-overhead format: splits a temporal unit into its OBUs, parses the sequence header, tells a key frame from its frame header, prints the RFC 6381 codecs string and writes the `av1C` configuration record. |
| `pkg/unwrap` | Turns a wrapping counter of any bit width, such as RTMP's 32-bit milliseconds, into a continuous `int64` timeline. |
| `pkg/rtmp` | RTMP and RTMPS: AMF0, chunk streams, the handshake, FLV tags, and client and server sessions for publishing and playing. |
| `pkg/rtsp` | RTSP 1.0: a playing client, a server for players, RTP packetisers and depacketisers, RTCP, SDP, and SRTP with SDES keys. |
| `pkg/srtp` | SRTP and SRTCP under `AES_CM_128_HMAC_SHA1_80`, on the standard library only. |
| `pkg/hls` | Writes and parses HLS media and multivariant playlists. |
| `pkg/dash` | Writes and parses a live DASH MPD. |
| `pkg/markdown` | Renders the subset of Markdown that this site uses to HTML, with no raw HTML and in linear time. |

## Tests and tools

The server imports none of these packages.
Tests use them all but `internal/cliflag` and `internal/release`, `osconform` uses `internal/conform` too, and the tools but `osdocs` parse their command lines with `internal/cliflag`.

| Package | What it does |
|---|---|
| `internal/e2e` | The end-to-end tests: whole streams and whole servers, often against real peers such as ffmpeg and VLC. It has no other code. |
| `internal/conform` | The property checks of frames and outputs, and the readers of each output, which `osconform` and the tests share. |
| `internal/avsync` | Measures how far apart the picture and the sound of a stream are: the ffmpeg filter that puts flashes and tone bursts on a source, the arguments that decode an output, and the reader that pairs the marks. It starts no process. |
| `internal/avsync/avdash` | Reads a stretch of a live DASH presentation, each segment once, and decodes the joined segments for `internal/avsync` through a run of ffmpeg that its caller makes. |
| `internal/release` | The tests of the release flow: the scripts under `scripts/release`, `VERSION` and the shape of the workflows. It has no other code. |
| `internal/cliflag` | Parses the command lines of `osdev`, `osconform`, `osconsolesync`, `osci` and `ossoak`, with errors that name a flag of the command and never quote what was typed. It is the one package outside `cmd/` that imports `flag`, and it defines no flag. |
| `internal/testpeer` | Finds the external programs that tests talk to, such as ffmpeg, VLC, GStreamer, MediaMTX and a built `ostranscoder`. |
| `internal/transcode/transcodetest` | A fake transcoder child in pure Go, run by the tests that re-execute their own test binary as the child. |
| `internal/metrics/metricstest` | A strict parser of the Prometheus text format. |
| `internal/soak/soaktest` | What the soak tool's tests share: a fake of the API that refuses what `internal/api` refuses, a recorder, and response bodies as a clean server gives them. |
| `internal/geoip/geoiptest` | Writes small MaxMind DB files of country data for tests, with no writer library and no downloaded database. |
| `internal/mux/fmp4/fmp4test` | Compares an MP4 file with the TS file it was made from. |
| `pkg/rtmp/rtmptest` | RTMP peers: a publisher, a scripted server for players, and a server that records what it is sent. |
| `pkg/rtsp/rtsptest` | A scripted RTSP server, with the quirks of real cameras. |
| `pkg/tlstest` | A test certificate authority that makes its keys at run time, so no private key is ever committed. |

## Vendored code

`third_party/gosrt` is the SRT library `github.com/datarhei/gosrt` at its release v0.13.0, with four patches:

- A retransmitted packet is encrypted again under the current key, so that a packet lost before a key refresh still decrypts after it.
- A new key is used once the receiver has confirmed that key, and is announced until then, so that a lost announcement or a late answer to an earlier one does not leave the receiver with the wrong key.
- A listener binds its UDP port for itself alone, so that a second listener on a port in use fails instead of taking part of its callers.
- The drift of the peer's clock is measured right across the wrap of the SRT timestamp, every 71.6 minutes, so that a live input does not fall 4 seconds behind there.

`go.mod` points the library at that directory with a `replace` directive.

The directory is a module of its own, so `./...` does not reach it and this page has no row for it.
Its own tests run with `make test-gosrt`, and in CI's `gosrt` job.
Its `README.open-streamer` file names the patches, and says when to return to the upstream release.

`third_party/ffmpeg-notices` holds no code. It holds the licence notices of the libraries built into the FFmpeg that the transcoder's bundle ships, as [Changing the FFmpeg archive](../contribute/release.md#changing-the-ffmpeg-archive) describes.
