---
title: Style guide
description: A fixture copy of the style guide's tables.
type: reference
---

## Example values

| Kind | Values | Notes |
|---|---|---|
| Networks | `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24`, `233.252.0.0/24`, `2001:db8::/32` | The documentation ranges for IPv4 and IPv6, and the multicast one. |
| Addresses | `127.0.0.1`, `::1`, `0.0.0.0`, `::` | Loopback, and the listen-all addresses. |
| Hosts | `localhost`, `example.net`, `example.com`, `example.org` | Their subdomains too. |
| Project URLs | `https://github.com/ntt0601zcoder/open-streamer`, `https://ntt0601zcoder.github.io/open-streamer/` | Allowed in code, as prefixes. The first one covers the console repository and a clone URL ending in `.git`. |
| File paths | `/etc/openstreamer/`, `/var/lib/openstreamer/`, `/srv/media/`, `/usr/local/bin/`, `/usr/local/lib/openstreamer/`, `/etc/systemd/system/openstreamer.service`, `/dev/null` | The install layout: the only absolute file paths an example may use. A directory may be written without its trailing slash. |
| URL paths | `/api/v1/`, `/live/`, `/dvr/`, `/console/`, `/docs/`, `/metrics`, `/healthz`, `/debug/pprof/` | The server's own paths, each with or without its trailing slash, and the root path alone. |
| System directories | `/etc`, `/sys`, `/proc`, `/boot`, `/dev`, `/run`, `/root` | The roots that `vod.path` refuses. Each is allowed bare only, with nothing after its name, not even a slash. A path below one is judged like any other. |
| Refused paths | `/home/`, `/Users/`, `/root/`, `~/`, `C:\` | Never allowed, and any drive letter is refused, not only C. |

## Placeholders

| Placeholder | Meaning | Substituted by |
|---|---|---|
| `<password-hash>` | The output of `openstreamer hash-password`. | `auth.NewHash("docs-example-pw", salt, n).String()`, where `n` is the `config.Options.RequiredIterations` the test parses with. |
| `<password>` | A user's password, typed by the reader. | `docs-example-pw` |
| `<user>` | A user name. | `ops` |
| `<token>` | A minted play or publish token. | `docs-example-token` |
| `<token-secret>` | The value of `sessions.token_secret`. | 32 times `k` |
| `<srt-passphrase>` | A stream's `outputs.srt_passphrase`. | `docs-example-passphrase` |
| `<hook-secret>` | A webhook target's `secret`. | 32 times `w` |
| `<header-value>` | The value of an input's or a webhook's header. | `Bearer docs-example` |
| `<version>` | A release tag, `vMAJOR.MINOR.PATCH`. | `v2.0.0` |
| `<sha256>` | A hexadecimal SHA-256 digest. | 64 times `0` |
| `<arch>` | `amd64` or `arm64`. | `amd64` |
| `<stream>`, `<name>` | A stream name. | `demo`, `demo` |
| `<mount>` | A VOD mount name. | `movies` |
| `<path>` | A path inside a mount. | `clips/a.mp4` |
| `<label>` | A rendition label. | `720p` |
| `<app>` | An RTMP or RTSP app. | `live` |
| `<prefix>`, `<seg>` | A template prefix and a path segment. | `cams`, `cam1` |
| `<id>` | A session or token ID. | `s1` |
| `<file>` | A file of an output. | `index.m3u8` |
| `<scheme>` | An input scheme. | `rtmp` |
| `<host>` | A host. | `example.net` |
