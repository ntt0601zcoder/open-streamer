---
title: Command line
description: The binaries, their flags and their subcommands.
type: reference
audience: [operators, developers]
---

This page lists every binary that the repository builds from `cmd/`, with its flags and subcommands, what it prints and its exit codes.
An operator installs two of them: `openstreamer`, the server, and `ostranscoder`, the transcoder that the server starts.
The other six are tools for developers.

| Binary | For | What it does |
|---|---|---|
| [`openstreamer`](#openstreamer) | Operators | Runs the server, hashes a password, signs a token. |
| [`ostranscoder`](#ostranscoder) | Operators | Encodes the renditions of one stream, started by the server. Probes NVENC and fonts. |
| [`osconform`](#osconform) | Developers | Checks an output of a server against the rules of its protocol. |
| [`osconsolesync`](#osconsolesync) | Developers | Pins a release of the console into the repository. |
| [`osdocs`](#osdocs) | Developers | Builds, generates and serves this documentation site. |
| [`osdev`](#osdev) | Developers | Serves input URLs as live streams, without a config file. |
| [`osci`](#osci) | Developers | Runs one shard of the test suite, merges coverage profiles, and collects the licences of the Go modules in a program. |
| [`ossoak`](#ossoak) | Developers | Runs the soak of a release: prepares it, drives the load, and judges what it recorded. |

`osconsole`, the console's own server, lives in the console's repository: [Run osconsole](../how-to/run-osconsole.md) describes it.

## How flags are read

Every binary but `ostranscoder` reads its flags with Go's `flag` package, so they share these rules:

- A flag starts with one dash or two: `-config` and `--config` are the same flag.
- A value follows its flag as the next argument, or after an `=`: `-ttl 1h` or `-ttl=1h`.
- A flag without a value, such as `-version`, is on when given. Write `-loop=false` to turn one off.
- A duration is written as Go writes one, such as `500ms`, `90s`, `1h` or `1h30m`.
- The flags end at the first argument that is not a flag. A subcommand comes first, before its own flags.

## `openstreamer`

The server.
It reads one config file, serves the streams, the API, the console and these docs, and runs until a signal stops it.

```text
usage: openstreamer -config FILE     run the server
       openstreamer -version         print the version
       openstreamer hash-password    read a password from stdin, print its hash
       openstreamer sign-token -config FILE -stream NAME -ttl DURATION [-id ID] [-action play|publish] [-policy CODE]
```

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-config` | A file path | None | The config file to run. It is required. |
| `-version` | None | Off | Prints the version on stdout and exits 0. |

`-h` prints the usage text on stderr and exits 0.
An unknown flag, or an argument after the flags, prints the usage text on stderr and exits 2.
The message never repeats what you typed, since it may be a password meant for `hash-password`.

```sh
openstreamer -config /etc/openstreamer/openstreamer.yaml
```

### What the server prints

Once every listener is bound, the server prints one line on stdout for each listener that is on: its name and its address.
The address is the one the system bound, such as `[::]:8080` for `:8080`.
An `rtmp` or `rtmps` line shows the address as the config writes it instead.
A port of `0` in the config shows on every line as the port the system chose.
Everything else, the log included, goes to stderr, as [Read the logs](../how-to/read-the-logs.md) describes.

| Line | Listener |
|---|---|
| `http` | [`server.http.listen`](config.md#server.http.listen), always on. |
| `https` | [`server.http.tls_listen`](config.md#server.http.tls_listen). |
| `api` | [`server.api.listen`](config.md#server.api.listen), always on. |
| `api-tls` | [`server.api.tls_listen`](config.md#server.api.tls_listen). |
| `rtmp` | [`server.rtmp.listen`](config.md#server.rtmp.listen). |
| `rtmps` | [`server.rtmp.tls_listen`](config.md#server.rtmp.tls_listen). |
| `rtsp` | [`server.rtsp.listen`](config.md#server.rtsp.listen). |
| `rtsps` | [`server.rtsp.tls_listen`](config.md#server.rtsp.tls_listen). |
| `srt` | [`server.srt.listen`](config.md#server.srt.listen). |

With the default addresses and an RTMP listener at `:1935`, the server prints:

```text
http [::]:8080
api 127.0.0.1:8081
rtmp :1935
```

### Signals

| Signal | What the server does |
|---|---|
| `SIGINT`, `SIGTERM` | Stops the server in order, then exits. A second `SIGINT` or `SIGTERM` ends the process at once, so a stop that hangs can always be cut short. |
| `SIGHUP` | Reads the config file again and applies it, as `POST /api/v1/reload` does. A `SIGHUP` that arrives during a reload starts one more reload after it, and further ones join that one. |

On a system without `SIGHUP`, such as Windows, use `POST /api/v1/reload` instead.
[Reload the config](../how-to/reload-the-config.md) describes what a reload changes.

### Exit codes

| Code | Meaning |
|---|---|
| `0` | The server stopped cleanly after a signal, or `-version` or `-h` printed. |
| `1` | The server stopped on an error while it ran, such as a listener that failed. |
| `2` | The command line is wrong, or the server could not start: the config does not load, or a listener cannot bind. |

A message on stderr says why, and names the config file as "the config file", never by its path.

### `openstreamer hash-password`

Reads a password and prints its hash, the value of a user's [`password`](config.md#users.password).

```sh
openstreamer hash-password
```

- On a terminal, it asks for the password twice on stderr, `Password:` and then `Again:`, with echo turned off. The two must match.
- From a file or a pipe, the password is the whole input, less one line end at its end.
- A password has 12 to 1024 bytes.
- It takes no flag and no argument, so that a password never shows in the list of processes. An argument exits 2, and the message does not repeat it.
- It prints one line on stdout: the hash, PBKDF2 with SHA-256, 600000 iterations and a random salt.
- On a system other than Linux and macOS, it cannot turn echo off, so it refuses to read from a terminal. Pipe the password in there.

```sh
openstreamer hash-password < password.txt
```

| Code | Meaning |
|---|---|
| `0` | The hash is printed. |
| `2` | The password is too short or too long, the two differ, the input cannot be read, or an argument was given. |
| `130`, `143` | A `SIGINT` or a `SIGTERM` arrived while it waited at the terminal: 128 plus the signal's number. Echo is turned back on first. |

[Manage users](../how-to/manage-users.md) adds a user with the hash.

### `openstreamer sign-token`

Signs a play or publish token with the config's [`sessions.token_secret`](config.md#sessions.token_secret), and prints it, then a line end, on stdout.

```sh
openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream <stream> -ttl 1h
```

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-config` | A file path | None | The config file that holds the secret. It is required. |
| `-stream` | A stream name | None | The stream the token is for. It is required. The stream need not be in the config. |
| `-ttl` | A duration | None | How long the token stays valid, at least `1s`. It is required. The expiry is rounded up to the next second. |
| `-id` | 1 to 64 of `A-Z`, `a-z`, `0-9`, `_` and `-` | None | The token's ID, which the session records show. Left out, the token has no ID. An empty `-id` exits 2. |
| `-action` | `play` or `publish` | `play` | What the token allows. |
| `-policy` | A policy's code | None | Signs a play token of that [playback policy](config.md#policies.code) with its own [`token_secret`](config.md#policies.token_secret) instead, in the policy token format below. It takes no `-id`, and `-action` may only be `play`. The config's `sessions.token_secret` is then not needed. |

- It reads the config file, and writes nothing to disk. A running server is not involved.
- On Unix, the config file's group and others may have no permission on it, as for the server: mode 0600 or 0400 is accepted, 0640 exits 2. Other systems do not check the mode.
- The token holds the expiry in Unix seconds, the ID when there is one, and the signature, separated by dots.
- [`sessions.max_token_ttl_sec`](config.md#sessions.max_token_ttl_sec) limits the tokens of the API only: `sign-token` does not apply it.
- A policy token is the expiry in Unix seconds, a dot, and the unpadded base64url of HMAC-SHA256 of the policy's `token_secret` over the stream's name, `|` and the expiry: the format of Open Streamer v1, which external minters can sign too. It stays valid 60 seconds past its expiry. A policy the config leaves out, an unknown code and a policy without a `token_secret` exit 2.
- `-h` prints its usage line on stderr and exits 0.
- Any failure prints one line on stderr and exits 2. The line names the flag, the setting or the config file at fault, and never quotes the secret or a flag's value. An unknown or malformed flag, and an argument after the flags, are reported without a name: `unknown or malformed flag` and `unexpected arguments`.

[Require play tokens](../how-to/require-play-tokens.md) puts the token to use.

## `ostranscoder`

The transcoder.
The server starts an `ostranscoder` child for a stream whose renditions it encodes or whose thumbnails it takes. It talks to the child over a socket on file descriptor 3, as the [wire protocol](wire-protocol.md) describes.
The server finds it through [`server.transcoder.binary`](config.md#server.transcoder.binary), or next to its own executable.
You run it by hand only to check it.

```text
usage: ostranscoder [-version | -probe nvenc [h264|h265|av1] | -probe encoders | -probe font FILE]
```

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-version` | None | Off | Prints one line, `ostranscoder wire`, the version of the wire protocol, `libavcodec` and the library's version, then exits 0. |
| `-probe` | `nvenc`, `nvenc` and a codec, `encoders`, or `font` and a file | None | Runs one check and exits. |

`ostranscoder` reads these flags alone, each as the whole command line: it takes no other argument, in no other order.
It does not use Go's `flag` package and compares its arguments as written, so a flag takes exactly one dash and its value is the next argument: `--version` and `-probe=nvenc` print the usage line and exit 2.
Without arguments, it serves the wire protocol on file descriptor 3, which only the server opens for it.
It writes the log of FFmpeg's libraries to stderr, at warning level.
Each line starts with the name and address of what logged it, as in `[libx265 @ 0x55d0c3a1e2c0] Unknown option: bogus.`, and a repeated line is written each time.
While it opens a rendition's encoder, it also reads that encoder's lines: one that says an option is unknown or invalid fails the open, so an option the encoder would only warn about is never ignored.
It keeps the log SVT-AV1, the AV1 encoder, writes to stderr itself at warning level too, unless the environment sets `SVT_LOG`.
On Linux it keeps glibc's malloc to one arena, unless the environment sets `MALLOC_ARENA_MAX`, or `glibc.malloc.arena_max` in `GLIBC_TUNABLES`, to a number above zero. [Transcoding](../concepts/transcoding.md#memory) says why.

| Command | What it checks | Output on stdout |
|---|---|---|
| `ostranscoder -probe nvenc` | Opens and closes an NVENC encoder. | `nvenc: ok`, or `nvenc:` and the error. |
| `ostranscoder -probe nvenc CODEC` | Opens and closes an NVENC encoder, then the NVENC encoder of the codec, `h264`, `h265` or `av1`, with 3 B-frames, or none for `av1`. A card that encodes fewer B-frames opens with the most it does. | `nvenc CODEC: ok, max b-frames N`, or `nvenc CODEC:` and the error. `N` is the B-frames it opened with, so 3 means at least 3. |
| `ostranscoder -probe encoders` | Looks up the rendition encoders in FFmpeg's libavcodec, opening none: a name says that the encoder is built in, not that a device opens it. | `encoders:` and the names it has among `libx264`, `libx265`, `libsvtav1`, `h264_nvenc`, `hevc_nvenc` and `av1_nvenc`, in that order, on one line. |
| `ostranscoder -probe font FILE` | Reads at most 24 MiB and one byte of the file, checks it as the server does, then draws text with it as a watermark would. | `font: ok`, or `font:` and the reason, without the file's path. |

When the server has a transcoder, it runs the font probe on every font uploaded to the asset routes.
A file that cannot be opened or read prints its reason on stderr, not stdout, and exits 1: that says nothing about the font.

```sh
ostranscoder -version
ostranscoder -probe nvenc
ostranscoder -probe nvenc h265
```

### Exit codes of `ostranscoder`

| Code | Meaning |
|---|---|
| `0` | The version or the encoder list was printed, a probe printed `ok`, or the server ended the wire protocol with a stop or by closing the socket. |
| `1` | A fatal error while serving, which it reports to the server when it can, or a font probe that could not read its file. |
| `2` | The command line is wrong. |
| `3` | A probe failed: no NVENC encoder opens, or the font is refused. |
| `4` | The probe of an NVENC codec found that the card has no encoder for it. |

A binary built without the build tag `libav` exits 2 whatever its arguments, after one line on stderr, `ostranscoder: built without -tags libav`.
The server reads that as no answer, not as a refusal.
[Build from source](../contribute/build-from-source.md) builds the real one with `make ostranscoder`.

## `osconform`

A developer's tool that reads an output and prints each conformance violation it finds, one line each on stdout.
It reads an HLS playlist, a DASH MPD or an MPEG-TS stream over HTTP, and plays an RTMP, RTSP or SRT stream.

```sh
osconform -url http://127.0.0.1:8080/live/<stream>/hls/index.m3u8 -duration 20s
```

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-url` | A URL | None | What to read: a URL ending in `.m3u8`, `.mpd` or `.ts`, or an `rtmp://`, `rtsp://` or `srt://` URL. It is required. An RTSP URL takes `?transport=udp` for UDP. An SRT URL carries `streamid` and `latency` in its query. |
| `-duration` | A duration | `30s` | How much media time to capture. |
| `-once` | None | Off | Reads the playlist or the MPD once instead of polling it. |
| `-timeout` | A duration | `30s` | The limit on each request, and on a stall of an MPEG-TS, RTMP, RTSP or SRT stream. |
| `-aligned` | None | Off | HLS: the master's media playlists must number their segments alike, and the variants must be aligned with an honest `BANDWIDTH`. |
| `-mtu` | A number of bytes | `0` | The largest RTP payload accepted from an RTSP stream. `0` means 1200. |
| `-audio-language` | A BCP 47 tag | None | HLS and DASH: the language that the master's audio renditions or the MPD's audio sets must carry. |
| `-time-resets` | None | Off | HLS and DASH: media time may start again at a discontinuity or a period, and the resets are counted on stderr. |
| `-timeshift-depth` | None | Off | DASH: a dynamic MPD's `timeShiftBufferDepth` must cover the span of its timelines. |

On stderr it prints the audio languages it read, the count of time resets with `-time-resets`, and the RTP packets lost.
A message about the command line names a flag of `osconform`, and never quotes a value or an argument.
A `SIGINT` stops it.

| Code | Meaning |
|---|---|
| `0` | No violation. |
| `1` | At least one violation. |
| `2` | A read error, such as an MPEG-TS stream that ends before its first byte, or a wrong command line. |

## `osconsolesync`

A developer's tool that pins a release of the console into `internal/console/site/` and `internal/console/console.lock`.
The Make targets `console-sync`, `console-check` and `console-dev` run it.

```text
usage: osconsolesync [-root dir] -version V -sha256 H
       osconsolesync [-root dir] -check [-require-release]
       osconsolesync [-root dir] -from-dir D
```

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-version` | A release, `vMAJOR.MINOR.PATCH` with an optional prerelease | None | Downloads that release of the console. It needs `-sha256`. |
| `-sha256` | 64 hexadecimal digits | None | The tarball's digest, copied from the release's `SHA256SUMS`. The tool checks the download against it before it writes anything. |
| `-check` | None | Off | Checks that `site/` matches the lock, and for a release lock that the release's tarball matches both. |
| `-require-release` | None | Off | With `-check`: fails unless the lock pins a release with no prerelease suffix, `vMAJOR.MINOR.PATCH`. A `dev` lock or an rc lock such as `v2.1.0-rc.1` fails. |
| `-from-dir` | A directory | None | Installs the `site/` that a console checkout built there, as version `dev`. |
| `-root` | A directory | `.` | The repository's root. |
| `-base-url` | An `http` or `https` URL | The console's GitHub releases | Where the releases are downloaded from. It is for the tool's tests, and its usage text leaves it out. |

Give exactly one of `-version` with `-sha256`, `-check` and `-from-dir`.
A message about the command line names a flag of `osconsolesync`, and never quotes a value or an argument.
Only `-version`, and `-check` on a release lock, use the network.
A failed install leaves the previous `site/` and lock in place.

```sh
osconsolesync -version <version> -sha256 <sha256>
osconsolesync -check -require-release
```

On success it prints one line on stdout that starts with `osconsolesync:`, such as `osconsolesync: installed console` and the version and tree.

| Code | Meaning |
|---|---|
| `0` | Done, or `-h` printed the usage text. |
| `1` | The download, the check or the install failed. |
| `2` | The command line is wrong. |

## `osdocs`

A developer's tool that builds, generates and serves this documentation site.
It takes a subcommand first, then that subcommand's flags.
The Make targets `docs`, `docs-gen` and `docs-serve` run it.

```text
usage: osdocs build [-mode pages|embedded] [-version V] -out DIR
       osdocs gen [-root DIR]
       osdocs versions -root DIR [-pages-url URL]
       osdocs serve [-listen ADDR] (-src DIR | -site DIR)
```

`osdocs -h` prints the usage text on stderr and exits 0.
An error names a flag or a page, never a host path, and a usage error never repeats what you typed.

### `osdocs build`

Builds the site from the pages inside the binary and writes it to a directory.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-mode` | `pages` or `embedded` | `pages` | `pages` builds one version's directory of the published site. `embedded` builds the site as the server serves it at `/docs/`. |
| `-version` | Letters, digits, `.` and `-` | `dev` | With `-mode pages` only: the label of the version. A release tag needs its release page. |
| `-out` | A directory | None | Where to write the site. It must be absent or empty. It is required. |

```sh
osdocs build -out dist/docs
```

It prints `osdocs: built the pages site, version` and the label, or `osdocs: built the embedded site`, then the number of files.

### `osdocs gen`

Writes the one generated page, `docs/reference/api.md`, from the API's OpenAPI document.
Run it after an edit of `internal/api/openapi.json`.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-root` | A directory | `.` | The repository's root. |

It prints `osdocs: wrote docs/reference/api.md`.

### `osdocs versions`

Writes the root of a published tree: `index.html`, the list of versions, then `404.html` and `.nojekyll`.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-root` | A directory | None | The directory that holds one built site for each version, under its release tag, `dev` or `latest`. It is required. |
| `-pages-url` | An `https` URL | `https://ntt0601zcoder.github.io/open-streamer/` | Where the tree is published. The links of `404.html` start at its path. |

It prints `osdocs: wrote index.html, 404.html and .nojekyll:` and how many versions it found, such as `2 releases and dev`.

### `osdocs serve`

Serves a site at `/docs/` with the server's own handler and headers, until a `SIGINT` or a `SIGTERM`.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-listen` | A host and port | `127.0.0.1:8099` | The address to listen on. |
| `-src` | A directory | None | Builds the pages in this directory, the repository's `docs`, again for every request. A page that breaks the build is named on stderr. |
| `-site` | A directory | None | Serves a site that `osdocs build` wrote, as it is. |

Give exactly one of `-src` and `-site`.
Once it listens, it prints `osdocs: serving` and the URL of `/docs/` on stdout. An address of every interface shows as `localhost`.

```sh
osdocs serve -src docs
```

### Exit codes of `osdocs`

| Code | Meaning |
|---|---|
| `0` | Done, `serve` stopped after a signal, or `-h` printed the usage text. |
| `1` | The subcommand failed, such as a build that broke or an `-out` that is not empty. |
| `2` | The command line is wrong. |

## `osdev`

A developer's harness that serves input URLs as live streams, with no config file and no API.
Each `-stream` is read into its own stream and packaged as HLS, CMAF and DASH, and served as one MPEG-TS response too.

```sh
osdev -stream demo=in.ts -loop -listen 127.0.0.1:8080
```

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-stream` | `name=URL`, repeatable | None | A stream and its input. A bare path is a file, replayed in real time. Repeating a name adds a lower-priority input for failover. At least one is required. |
| `-listen` | A host and port | `:8080` | The HTTP address. |
| `-loop` | None | Off | Replays each file input from its start when it ends. |
| `-layout` | `video`, `audio` or both, comma-separated | `video,audio` | The tracks of every stream, fixed for its life. |
| `-rtmp-play` | A host and port | None | Serves every stream to RTMP players. It may share the port of RTMP listen inputs. |
| `-rtmp-play-app` | An app | `live` | The app of the RTMP play URLs. |
| `-rtmp-push` | `name=URL`, repeatable | None | Pushes a stream to an RTMP server. A failed target is retried, and the URL is shown only redacted. |
| `-rtsp-play` | A host and port | None | Serves every stream to RTSP players over TCP. |
| `-rtsp-play-app` | An app | `live` | The app of the RTSP play URLs. |
| `-rtsp-udp` | None | Off | With `-rtsp-play`: serves RTSP players over UDP too. |
| `-srt-play` | A host and UDP port | None | Serves every stream to SRT receivers. It must not overlap the address of an SRT listen input. |
| `-srt-play-app` | An app | `live` | The app of the SRT stream IDs. |
| `-srt-latency` | A duration | `120ms` | The SRT latency of `-srt-play`, at most `65535ms`. |
| `-ostranscoder` | A file path | None | The transcoder, needed to encode a `-rung`, an `aac` `-audio` or a `-thumbnail`. |
| `-rung` | `name=label:height:kbps`, or `name=label:copy`, repeatable | None | A rendition of a stream, served as the stream `<name>_<label>`. An encoded rung may end in `:nvenc` or `:x264`. The label `abr` is reserved for the adaptive presentation, `<name>_abr`. |
| `-audio` | `name=copy` or `name=aac`, with an optional `:kbps`, once per stream | `aac` at 128 kbps | The audio of every rendition of a stream. The stream needs a `-rung`. |
| `-assets` | A directory | None | The images that a `-watermark` names. |
| `-watermark` | A stream's name and settings, such as `demo=pos=br,opacity=80`, once per stream | None | A watermark on every encoded picture of a stream's renditions. The stream needs a `-rung`, and none of its rungs may copy video. The settings are `pos`, `opacity`, `size`, `tz`, `image` and `text`, which comes last and takes the rest of the value. |
| `-thumbnail` | `name=SECONDS`, with optional `:HEIGHT` and `:QUALITY`, once per stream | None | A JPEG preview of a stream every SECONDS seconds, at `/live/<name>/thumbnail.jpg`. |

Once it listens, `osdev` prints `listening on` and the address, then one URL per line on stdout for every output of every stream.
It reports each stream's counters on stderr every 30 seconds and at the end.
A `SIGINT` stops it.

No message quotes what you typed, which may be a host path or a stream key.
A message names a flag of `osdev`, a stream's name, or a network input's URL with its secrets masked, and calls a file "a file input".
A VOD input, `<mount>://<path>`, is refused, since `osdev` has no VOD mount.

| Code | Meaning |
|---|---|
| `0` | It stopped after a `SIGINT`, and no stream failed. |
| `1` | A stream or a transcoder failed while it ran. `osdev` stops at once when every stream has failed. |
| `2` | The command line is wrong, or a listener cannot start. |

## `osci`

A developer's tool that runs the test suite in parts, called shards, as CI does, and merges their coverage profiles.
It also collects the licence notices of a release's Go code.
It takes a subcommand and that subcommand's arguments, and no flag but `-h`.
Run it in the repository's root.

```text
usage: osci test SHARD PROFILE
       osci merge OUT PROFILE...
       osci notices OUT PROGRAM...
```

`osci -h` prints the usage text on stderr and exits 0.
An error never repeats what you typed.

### `osci test`

Runs one shard with `go test -race`, in random order, and writes its coverage profile to the file `PROFILE`.
[`make test-shard`](../contribute/testing-and-ci.md#make-test-shard) runs it.

| Shard | What it runs |
|---|---|
| `packages-I-of-N` | Part `I`, from 1, of the `N` parts of every package that is in no other shard, such as `packages-1-of-2`. |
| `soak-I-of-N` | Part `I`, from 1, of the `N` parts of `internal/soak` and the packages below it, such as `soak-1-of-1`. |
| `e2e-I-of-N` | Part `I`, from 1, of the `N` parts of the tests of `internal/e2e`, such as `e2e-2-of-4`. |

`osci` reads the packages from `go list` and the tests of `internal/e2e` from `go test -list`, and deals them out.
So each package is in exactly one part, and so is each test, Example and fuzz target of `internal/e2e`.
A part that would hold nothing is an error.

It prints the shard and its number of packages or tests, then what `go test` prints.

### `osci merge`

Adds the counts of the coverage profiles, block by block, and writes the sum to the file `OUT`.

```sh
osci merge coverage.out coverage-packages-1-of-1.out coverage-soak-1-of-1.out coverage-e2e-1-of-1.out
```

It prints `osci: merged`, the number of profiles and the number of blocks.

### `osci notices`

Writes the licences of the Go code in one or more programs into the new directory `OUT`.
A program may be built for any platform. `scripts/release/build.sh` runs it for each release archive.

```sh
osci notices LICENSE-go bin/openstreamer
```

The modules come from the build information inside each program, and their packages from `go list` for its target.
The licences come from the module cache, and Go's own from the toolchain, so run it in the checkout and with the Go version that built the program.

| In `OUT` | What it is |
|---|---|
| `MODULES` | The version of Go, and each module with its version. `(a modified copy)` marks one that `go.mod` replaces. |
| `go/` | The licences of Go's standard library, and of the packages copied into it. |
| `github.com/pion/rtp/` | The licence and notice files of a module, here `pion/rtp`, and of each of its folders that is linked. `LICENSE-from-source.txt` holds a licence that only a comment of the source states. |

It prints `osci: the notices of Go and of` and the number of modules.
A package without a licence is an error, and then `OUT` is not made.

### Exit codes of `osci`

| Code | Meaning |
|---|---|
| `0` | Done, or `-h` printed the usage text. |
| `1` | A test failed, the shard is empty, a profile cannot be read or added, or a package has no licence. |
| `2` | The command line is wrong. |

## `ossoak`

A developer's tool for the soak: a run of a released server under load for seven days.
It takes a subcommand and that subcommand's flags.

```text
usage: ossoak init -data DIR -version VERSION [-run ladders|protocols] [-api IP] [-nvenc] [-source-height N] [-layout-root DIR]
       ossoak release -data DIR -archive FILE -sums FILE
       ossoak preflight -data DIR
       ossoak run -data DIR [-new-run [-again]] [-rehearse] [-unit NAME] [-user-unit]
       ossoak mark -data DIR -kind clock-start|stop-clock|planned-restart [-again]
       ossoak grade -data DIR -finding ID -severity none|S3|S2|S1 -reason REASON
       ossoak report -data DIR [-day N]
       ossoak verdict -data DIR [-stage final|before-restart|before-uninstall]
       ossoak profile -data DIR
       ossoak stop
```

Each subcommand but `stop` works on one data directory, which holds the soak's plan in `plan.json`.
[The soak plan](../contribute/soak-plan.md) says what the soak runs and measures.
`ossoak -h` prints the usage text on stderr and exits 0, and `ossoak release -h` lists the flags of `release`.
A message names a flag, a file of the data directory or a step, never a value or a path.

### `ossoak init`

Makes the data directory of a soak: its secrets, the configs of the server and of MediaMTX, a TLS pair, and the plan.
It refuses to write over a soak that is there, and then changes nothing.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory, which is made when it is missing. It is required. |
| `-version` | A version, such as `v2.0.2` | None | The version of the server to soak. It is required. |
| `-run` | `ladders` or `protocols` | None | Which of the [two runs](../contribute/soak-plan.md#runs) this is. Without it every stream runs, as in the rehearsal. |
| `-api` | An IP address | `127.0.0.1` | The address that the server's API listens on. |
| `-nvenc` | None | Off | Runs the NVENC ladder, and the stream that copies it. The run `protocols` refuses it. |
| `-source-height` | An even number | `360` | The picture height of the sources, but for the ladder's. |
| `-layout-root` | An absolute path | None | The directory below which the server's files are laid out, for a rehearsal. Without it the layout is the [install guide](../getting-started/install.md)'s. |

```sh
ossoak init -data "$SOAK" -version v2.0.2 -nvenc -run ladders
```

It prints how many streams run.

### `ossoak release`

Checks a release archive against its `SHA256SUMS` and unpacks it into `release` in the data directory.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory of the soak. It is required. |
| `-archive` | A file path | None | The archive, under the name it was published with: `open-streamer-`, the version, the platform and `.tar.gz`. It is required. |
| `-sums` | A file path | None | The `SHA256SUMS` of the same release. It is required. |

```sh
ossoak release -data "$SOAK" -archive "$SOAK/release/open-streamer-<version>-linux-amd64.tar.gz" -sums "$SOAK/release/SHA256SUMS"
```

Keep the archive in `release` in the data directory, as here: the scripts that install the server read it there.

It refuses the archive, and changes nothing, when:

- `SHA256SUMS` does not have exactly one line for the archive, or that line has another SHA-256.
- The archive does not hold one top directory, named after the archive, or that directory is already unpacked.
- An entry has an absolute name or a `..` in its name, or a name appears twice.
- An entry is not a file, a directory or a symbolic link.
- A link's target is not a plain relative path inside the top directory. A target with a `..` after a name is not plain.

Then it runs the unpacked `openstreamer -version`, which must print the version that the archive's name has.
It records the version, the archive's name and SHA-256, and the unpacked directory in the plan: `plan.json`, and `plan.env` for the scripts.
It prints the version and the SHA-256, one a line.

### `ossoak preflight`

Checks that the host can run the soak.
It changes nothing, and takes a little over a minute.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory of the soak. It is required. |

```sh
ossoak preflight -data "$SOAK"
```

It prints one line for each check on stdout: `ok` or `FAIL`, the check's name, and what it read.

| Check | What it wants |
|---|---|
| `port` and a number | Each port of the plan is free. There is one line for each. |
| `images` | Docker has the images of the plan. Nothing pulls one. |
| `containers` | No container named `osv2-soak-*` is left, running or not. |
| `install` | No server is installed: no binary, config, state or media directory where the [install guide](../getting-started/install.md) puts them, and no user `openstreamer`. |
| `archive` | `ossoak release` has unpacked an archive. |
| `nvenc` | No NVENC session is open, when the plan has the NVENC ladder. |
| `clock ticks` | The kernel counts CPU time in 100 ticks a second. |
| `power` | A host with a battery is on AC power. |
| `disk` | At least 50 GB are free for the data directory, and for the server's state. |
| `memory` | At least 8 GiB of memory are available. |
| `cpus` | At least 8 CPUs are online. |
| `host load` | The host's CPU is under 30 % busy over 60 seconds. Time at a lowered priority (`nice`) does not count. |
| `other servers` | No process named `openstreamer` or `ostranscoder` runs. |
| `user units` | No systemd user unit file is named `openstreamer*`. |

### `ossoak run`

Runs the soak until it is stopped: the sources, the players, the operations of the timetable, a heartbeat every 10 s, and the live judge.
It writes what it does and reads into the ledger, `ledger` in the data directory.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory of the soak. It is required. |
| `-new-run` | None | Off | Writes the start mark of another run and exits. It makes the checks of any start and drives no load. The next `ossoak run` without it goes on with that run, and the days counted before it are lost. Use it once, while no `ossoak run` runs. It is refused while the clock of the run before has counted hours, unless a `stop-clock` mark ended it. |
| `-again` | None | Off | With `-new-run`: writes the mark all the same, and those hours are lost. |
| `-rehearse` | None | Off | Runs every operation, check and probe once first. |
| `-unit` | A unit name | `openstreamer` | The systemd unit of the server, whose process and journal are read. |
| `-user-unit` | None | Off | `-unit` is a unit of the user's own service manager. |

```sh
ossoak run -data "$SOAK"
```

- It goes on with the last run of the ledger, and starts one only when there is none.
- It refuses a server of another version than the run's, and a run whose clock started under other bounds than this `ossoak` has.
- A server that does not answer is no refusal. The heartbeats begin, and the rest waits for its first answer.
- When it is stopped, the containers of the sources and of MediaMTX go on. The next `ossoak run` adopts them.
- `status.txt` in the data directory shows the state of the run, one item a line: the version, the clock, the counted hours, the open findings, and the pass conditions that are missing. It is written when one of them changes.

### `ossoak mark`

Writes a mark into the ledger. A running `ossoak run` reads it within 10 s.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory of the soak. It is required. |
| `-kind` | `clock-start`, `stop-clock` or `planned-restart` | None | What the mark says. It is required. |
| `-again` | None | Off | Writes a mark that loses the hours counted so far. |

| Mark | Meaning |
|---|---|
| `clock-start` | The seven days begin. What came before is calibration. |
| `stop-clock` | The time no longer counts, until the next `clock-start`. |
| `planned-restart` | The server is about to be restarted by hand. |

```sh
ossoak mark -data "$SOAK" -kind clock-start
```

No mark can be taken back. So without `-again` it refuses two, and says how many counted hours each would lose:

- a `clock-start` when the clock has started, unless a `stop-clock` ended it;
- a `stop-clock` while the clock counts. One that a finding has stopped takes the mark.

To tell, it judges the run, which takes as long as `ossoak report`.

### `ossoak grade`

Gives a finding a severity, with a reason. The last grade of a finding counts.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory of the soak. It is required. |
| `-finding` | The ID of a finding | None | The finding, as a report shows it. It is required. |
| `-severity` | `none`, `S3`, `S2` or `S1` | None | The severity that the finding has from now on. It is required. |
| `-reason` | `host-starved`, `gpu-busy`, `source-fault`, `tool-fault`, `by-design` or `confirmed` | None | Why. It is required. |

```sh
ossoak grade -data "$SOAK" -finding stall.out-srt.20261224T03 -severity none -reason host-starved
```

### `ossoak report`

Judges the last run of the ledger from its start, and prints the report of one day as Markdown.
It keeps the report in `reports` in the data directory, as `now.md`, or as `day-3.md` for day 3.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory of the soak. It is required. |
| `-day` | A number | The day that runs now | The counted day. `0` is the time before the clock started. |

```sh
ossoak report -data "$SOAK" -day 3
```

### `ossoak verdict`

Judges the last run of the ledger from its start, and prints `PASS` or `FAIL`, then the conditions that are missing, one a line.
It reads the measure that `uninstall.sh --measure` printed from `uninstall.txt` in the data directory, when that file is there.
A file that is not such a measure is a usage error.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory of the soak. It is required. |
| `-stage` | `final`, `before-restart` or `before-uninstall` | `final` | What the verdict is asked for. |

| Stage | It exits 0 when |
|---|---|
| `before-restart` | Nothing is missing but what the planned restart, the console's tab after it and the measure bring. |
| `before-uninstall` | Nothing is missing but what the measure brings. |
| `final` | The run passed. |

```sh
ossoak verdict -data "$SOAK" -stage before-restart
```

### `ossoak profile`

Saves a heap profile of the server and the stacks of its goroutines into `profiles` in the data directory, and prints the names of the two files.
It asks the API as the soak's editor.

| Flag | Value | Default | Meaning |
|---|---|---|---|
| `-data` | A directory | None | The data directory of the soak. It is required. |

```sh
ossoak profile -data "$SOAK"
```

A profile is the server's raw output. Read it before you pass it on.

### `ossoak stop`

Removes every container named `osv2-soak-*`, the sources that outlive `ossoak run` included, and prints how many are left: `0`.
Stop `ossoak run` first, or it starts them again.

```sh
ossoak stop
```

### Exit codes of `ossoak`

| Code | Meaning |
|---|---|
| `0` | Done, every check is `ok`, no S1 or S2 finding is open, the verdict's stage holds, or `-h` printed the usage text. |
| `1` | A step failed or was refused, a check is `FAIL`, an S1 or S2 finding is open, or the verdict's stage does not hold. |
| `2` | The command line is wrong, or `uninstall.txt` is not a measure. |
| `3` | `ossoak run` wrote no heartbeat for a minute, so it hangs. |

## Environment

`openstreamer` takes every setting from its config file, and its own code reads no environment variable.
Go's standard library still reads some on its behalf, and on behalf of the other binaries:

- `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY`, or their lower-case forms, send the server's HTTP requests through a proxy. Those are the pulls of HLS and HTTP-TS inputs, and the webhooks.
- On Linux and the BSDs, `SSL_CERT_FILE` and `SSL_CERT_DIR` name the file and the directories of the trusted roots, in place of the system's own. Every TLS client of the server checks its peer against those roots: `https://` inputs, `rtmps://` and `rtsps://` inputs, `rtmps://` pushes and HTTPS webhooks. The one exception is a URL whose scheme ends in `+insecure`, such as `rtmps+insecure://` or `https+insecure://`, which skips the check. To trust a private CA, add it to the system's store, or name a file that holds it and every other root to trust. On macOS and Windows, Go uses the system's store and ignores both.
- `TMPDIR` sets the temporary directory: `ostranscoder` writes the font of a watermark into a private directory there, and `osconsolesync` unpacks a download there.
- Go's runtime reads its own variables in every binary, such as `GOMAXPROCS` and `GOMEMLIMIT`.

The server passes its environment on to each `ostranscoder` it starts.
`ostranscoder` reads three variables of its own there: `SVT_LOG`, `MALLOC_ARENA_MAX` and `GLIBC_TUNABLES`, as [its section](#ostranscoder) describes.
The developer tools read no variable of their own. The HTTP requests of `osconform`, `osconsolesync` and `osdev` go through the same proxy variables.

The tests read variables whose names start with `OS_`, such as `OS_TRANSCODER` and `OS_NVENC`, for their peers, a GPU and a built transcoder. They also read `CI`, which they pass on to the console's browser tests, and `UPDATE_GOLDEN`, which rewrites the golden files of the HTTP-TS output's tests.
[Testing and CI](../contribute/testing-and-ci.md) lists them.
