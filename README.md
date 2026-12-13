# Open Streamer v2

This branch is the v2 rebuild of Open Streamer, started from a clean tree.
The design and milestones are in [docs/REBUILD_PLAN.md](docs/REBUILD_PLAN.md).

## Running the server

```sh
make openstreamer        # bin/openstreamer, pure Go
make ostranscoder        # dist/ostranscoder-<arch>/: the transcoder and its libraries (Linux)
bin/openstreamer -config /srv/openstreamer/openstreamer.yaml
```

The server prints the address of each listener it bound (`http 0.0.0.0:8080`,
`api 127.0.0.1:8081`, …) and runs until SIGINT or SIGTERM, which stop it in
order; a second one ends it at once. Streams with a
ladder or a thumbnail need the transcoder: set `server.transcoder.binary` to
the bundle's `ostranscoder` (keep its `lib/` beside it), or put `ostranscoder`
next to `openstreamer`. Passthrough streams need no transcoder.

### Upgrading to this version

Three changes can stop a config that ran before:

- **A file input is a VOD input.** A bare path (`/srv/media/a.ts`) or a
  `file://` URL as an input is refused: at start such a stream is left
  `stopped` with the reason in `load_errors`, and a write is 422. Add a
  mount over the file's directory and write the input on it
  ([VOD library](#vod-library)):

  ```yaml
  vod:
    - name: media
      path: /srv/media
  streams:
    - name: slate
      inputs:
        - url: media://a.ts     # was /srv/media/a.ts
  ```

  The `?loop=` and `?pace=` queries are gone: a VOD input always loops,
  at real time.
- **No path of the config may contain another.** A server whose
  `server.assets_dir` holds the config file or a TLS file no longer
  starts, with
  `server.assets_dir and server.tls.key_file: one contains the other (move the file out of the directory)`
  (or `server.tls.cert_file`, or `the config file`). Move the assets into
  a directory of their own and point `server.assets_dir` at it, or move
  the file out of the assets directory.
- **A VOD mount may not be named `publish`.** `publish://` is now an
  input ([Publishing to the server](#publishing-to-the-server)), so a
  mount of that name is refused, as a mount named after any input scheme
  is. Rename the mount and its inputs.

Two changes keep a config running but change what it does or shows:

- **`thumbnail: {}` is off.** A thumbnail is made only when
  `thumbnail.interval_sec` is above 0; before, `thumbnail: {}` made one
  every 10 s. A stream that wrote `thumbnail: {}` (or a thumbnail without
  `interval_sec`) makes no thumbnail until it sets one:

  ```yaml
      thumbnail:
        interval_sec: 10    # 1 to 3600; absent or 0: no thumbnail
  ```

  The other fields are still checked when the thumbnail is off
  (`{quality: 1000}` is refused). Nothing migrates the file for you.
- **The API leaves absent parts out.** `GET /api/v1/streams` and
  `GET /api/v1/streams/{name}` no longer write `"outputs": {}`,
  `"audio": {}` or `"inputs": []` for a part the stream does not write
  (a stream that names a [template](#templates) may write no inputs and no
  outputs at all), and they now show a written `"audio_language": ""`.
  Read a missing `outputs` as every output off, a missing
  `transcode.audio` as the default (AAC, encoded when the stream has a
  ladder), and a missing `inputs` as "from the template".
  `GET /api/v1/streams` also gains a `runtime` list beside `streams`
  ([Runtime streams](#runtime-streams)).

### The config file

All configuration is one YAML file. Start from
[cmd/openstreamer/openstreamer.example.yaml](cmd/openstreamer/openstreamer.example.yaml),
which documents every key. Besides `version: 1` it has eight sections:

- `server`: the listeners (`http`, `api`, `rtmp`, `rtsp`, `srt`), their TLS
  siblings and the certificate ([TLS](#tls)), their apps, the origins
  that may call the API from a browser (`api.cors`,
  [`server.api.cors`](#serverapicors)), the transcoder binary, the assets
  directory and logging. A change here needs a restart: until then it is
  reported as `restart_required`.
- `users`: the API's users, each a `name`, a `role`, a password hash and,
  optionally, the `streams` it may mint play tokens for.
- `vod`: the [VOD mounts](#vod-library), named directories whose video
  files the streams loop and the API manages. Applied without a restart.
- `webhooks`: where [events](#webhooks) are sent, HTTP receivers and
  local files. The targets are applied without a restart, the files'
  root directory at a restart.
- `sessions`: the play tokens' secret, how long an HLS or DASH viewer may
  stay silent, the trusted reverse proxies and the longest token the API
  mints ([Play sessions and tokens](#play-sessions-and-tokens)). Applied
  without a restart.
- `dvr`: the directory recordings are kept in
  ([DVR and timeshift](#dvr-and-timeshift)). Applied at a restart.
- `templates`: what the streams that name one inherit, and the prefixes
  under which a publisher makes a stream of its own
  ([Templates](#templates)). Applied without a restart.
- `streams`: one document per stream (inputs by priority, each with its
  [options](#input-options), an optional transcode ladder and thumbnail, an
  optional `dvr` retention, the outputs and the push targets), and the
  `template` it inherits the rest from.

**Users and roles.** A `viewer` reads streams, status, thumbnails, play
and publish sessions and `/metrics`. An `editor` also writes, reads and
writes the config file through the API, kicks sessions, mints play and
publish tokens and reaches pprof. A `token` user mints play tokens and does
nothing else: it gets 403 on
every route but `POST /api/v1/streams/{name}/token`, its own
`GET /api/v1/me` and the open `/healthz`. It is the account for a backend that hands out tokens,
so that the backend never holds an editor's password
([Play tokens](#play-tokens)). Nobody is ever shown a secret ([Secrets](#secrets)).
A user of any role may have `streams: [cam1, cam2]`, the only streams it may
mint for (absent: every stream); the list limits minting alone, so an editor
with one still edits every stream. A name need not be a stream of the config;
an empty list, a repeat or a name that is no stream name is refused.
The config needs at least one editor; a `token` user is not one. The
`password` field holds a hash, never the password:

```sh
bin/openstreamer hash-password       # asks twice on a terminal, echo off
bin/openstreamer hash-password < password.txt          # or reads a file or a pipe
```

It prints `pbkdf2-sha256$600000$…`, which goes into the file as the user's
`password`. Passwords are at least 12 bytes and never go on the command line.

**File and directory.** The file holds every stream secret in clear (URL
passwords, stream keys, SRT passphrases, header values), the webhook
secrets and the password hashes, so on
Unix it must be mode 0600 or the server does not start. The server rewrites it
when the API edits the config (a temp file in the same directory, then a
rename), so the service user must own the file **and its directory**: keep it
in a directory such as `/srv/openstreamer`, not a root-owned `/etc`. In a
container, mount that directory, not the single file: a bind-mounted file
cannot be renamed over. When the file cannot be written, an API edit answers 500
`config_write_failed` with the reason, and nothing is applied.

**YAML rules.** Anchors, aliases and merge keys (`&a`, `*a`, `<<:`) are not
supported. Numbers are plain decimal integers (`720`, not `0720`, `720.0` or
`7_20`). Text that looks like a number must be quoted: a stream named `007`
is `name: "007"`, a watermark text `24.7` is `text: "24.7"`. Unknown keys are
errors, and every error is reported with its place.

### Input options

An input is a `url` and, optionally, four fields beside it. An input with
none of them reads as it always did.

| Field | Range | Inputs it applies to |
|---|---|---|
| `program` | 1 to 65535; absent or 0 is the first program of the PAT | the MPEG-TS inputs: `udp`, `srt`, `http` and `https` (HTTP-TS, and HLS with TS segments), and a `.ts` [VOD file](#vod-library) (`<vod_name>://<path>.ts`) |
| `pids` | at most 32 PIDs, each 0 to 8191, in decimal, no repeats | the same as `program` |
| `headers` | at most 16; a name is 1 to 64 bytes of an HTTP token, a value 1 to 2048 bytes of visible ASCII, spaces and tabs, neither starting nor ending with a space or a tab | `http` and `https` |
| `timeout_sec` | 1 to 300 (seconds); absent or 0 is the default 10 s | every input |

A field on an input it does not apply to (`program` on an `rtsp://` input,
`headers` on a `udp://` one) is refused when the stream is written, as a URL
that does not parse is; it is never silently ignored.

**One program of a multi-program TS.** A multicast that carries several
channels yields one of them:

```yaml
    inputs:
      - url: udp://239.0.0.1:5000
        program: 202
```

The stream gets program 202's video and audio; nothing downstream sees the
other programs. When the PAT does not list the program the input fails at
once, and `last_error` names the programs the PAT lists:
`mpegts: demux: program 202 is not in the PAT (it lists 101, 303)`. The same
happens when a later PAT drops it. Then the next input takes over, as on any
failure, and this one is tried again after its backoff; an SRT listener input
fails too, rather than waiting for another publisher.

To keep only some of the program's streams, list their PIDs:

```yaml
      - url: udp://239.0.0.1:5000
        program: 202
        pids: [258]
```

`pids` names elementary streams of the selected program (the first program
when `program` is not set), in decimal: `256`, not `0x100`, which the config
file refuses as a number. When 258 is the program's video, the stream has no
audio. The PAT and the PMT are always read, so listing their PIDs, as v1
needed, is harmless. A listed PID that the program's PMT does not carry
selects nothing and is no error: the input reader counts it internally
(the count is in neither the status nor the metrics) and the server logs it
once, at debug level, when the input becomes active (`stream: listed pids
absent from the PMT`, with the count). When no listed PID is a supported
stream of the program, the open fails with `ts: demux: no supported track
among the listed pids`. On an HLS input, `program` and `pids` apply to the
variant playlist's TS segments; a separate audio rendition is not filtered,
and an HLS input whose segments are fMP4 fails with `program and pids need
MPEG-TS segments`.

**Request headers.** An HLS or HTTP-TS input may send headers with its
requests, for an origin that wants a token:

```yaml
      - url: https://origin.example/live/index.m3u8
        headers:
          Authorization: "Bearer replace-with-the-token"
```

They go on every request for that input (the first one, playlists, segments,
init segments and redirects) whose host and port are the input URL's: the
host name compared without ASCII case, and the port the URL writes or its
scheme's default. The one exception: an `http://` input on port 80 also sends
them to `https://` on port 443 of the same host. They never go over `http`
when the input is `https`, and a redirect or a playlist that names another
host or another port gets its request without them, so an origin whose
segments live on another host (a CDN) that needs the same header does not
play. Names go out in canonical form (`x-api-key` as `X-Api-Key`), and two
names that differ only in case are a repeat. These names are refused, in any
case, since they frame the request, are hop by hop, or are set by the reader
itself: `Host`, `Content-Length`, `Transfer-Encoding`, `Connection`,
`Keep-Alive`, `Proxy-Connection`, `Proxy-Authorization`, `Upgrade`, `TE`,
`Trailer`, `Expect`, `Range`, `Accept-Encoding`, and every name that starts
with `If-`.

Header values are write-only secrets ([Secrets](#secrets)): every response,
to every role, shows `xxxxx`, and `xxxxx` written back keeps the stored value
of the input with the same URL. A value that holds `xxxxx` beside other
words (`Bearer xxxxx`) is refused: send the whole value, or `xxxxx` alone. Header names are shown, and are never a
secret: a secret pasted where the name goes is a valid name when it is at
most 64 bytes of HTTP token characters (no space, `/`, `=` or `:`), and is
then stored and shown in the clear; a longer one, or one that is no token,
is refused without being quoted.

**`timeout_sec`.** The input's start limit: how long one open may take to
deliver the first frame before the input fails, in place of the default
10 s. `timeout_sec: 2` gives up on a silent origin after 2 s; `timeout_sec:
60` waits a minute for a slow one. It also lengthens a reader's own connect
and request timeouts (an HTTP dial, TLS handshake and response header, RTSP,
RTMP, an SRT caller's connect) when it is longer than they are, and never
shortens them: a shorter limit is the start limit's alone, which ends the
open. When the two are equal (an HTTP input without `timeout_sec`: both
10 s), `last_error` says `start timeout (10s)` whichever ends the open
first, since the start limit is what ran out. An RTMP input (pull, listen or
`publish://`) keeps a session's first second of frames before it hands them
on; the frames it has received count as delivered, so `timeout_sec: 1` does
not fail an RTMP input that is sending, and one that stops sending inside
that second fails one stall limit (4 s by default) after the last frame it
sent, with a stall error, whether that is before or after its start
limit. It changes neither the stall limit, nor the retry interval, nor the
fail-back hold. While the active input has failed the other inputs are tried
one at a time, so during that failover search the next input waits for this
one's whole `timeout_sec`: an input with `timeout_sec: 300` can hold the
search for 5 minutes.

**Editing the options.** A change of any of the four is a `live` edit. A
change of `url`, `program`, `pids` or `headers` reconnects that input alone;
a change of `timeout_sec` alone reconnects nothing, and applies from the
input's next open.

### The API

The API has two listeners. `server.api.listen` is plain HTTP and is
`127.0.0.1:8081` by default: Basic credentials are only base64-encoded, so
anyone who can see the traffic can read them, and configuring a certificate
does not move this listener. `server.api.tls_listen` is the same API over
HTTPS (see [TLS](#tls)): it has no default, and it is the listener to reach
the API from the network. A plain `server.api.listen` beyond loopback is
allowed, for a reverse proxy or a container network, and the server logs a
warning at start that names `server.api.tls_listen` as the fix. Every request
but `/healthz` uses HTTP Basic auth (`curl -u ops` asks for the password), and
every `PUT`, `DELETE` and `POST` must carry an `X-Requested-By` header (any
value). The OpenAPI document is at `/api/v1/openapi.json`.

Logins are limited in two ways:

- **Per client address and user name.** After 5 failures that pair waits (1 s,
  doubling to 5 min) and gets 429 with `Retry-After`. A wrong password for a
  name whose login the server remembers is refused at once, without being
  verified, and counts as a failure; so guessing at such a name is bounded by
  this backoff alone, and a fast 401 reveals that the name is remembered.
- **Per client address.** At most 4 logins are being verified at a time for
  one address (an IPv6 address counts by its /64); a fifth gets 429 with
  `Retry-After: 1`. No address is ever blocked for its failures, so nobody
  can lock other users out by failing on purpose. Requests of a user who is
  already logged in are not verified again and take no place.

Behind a reverse proxy every client has the proxy's address: they share the
per-name limits, so one client's failures can make a user name wait for
everyone, and they share the one cap of 4, so a burst of first logins sees
429s with `Retry-After: 1`. There is no setting yet that reads the forwarded
client address for the API (it is in the backlog): `sessions.trusted_proxies`
applies to the media outputs only.

**Cross-origin requests.** A page served from another origin, such as a
standalone console, may call the API only from an origin listed in
`server.api.cors`. It is off by default, and then no API response carries
a `Vary` or an `Access-Control-*` header. The block, key by key, is in
[`server.api.cors`](#serverapicors).

Create or replace a stream, served on every output:

```sh
curl -u ops -X PUT http://127.0.0.1:8081/api/v1/streams/cam1 \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/json' \
  -d '{"inputs":[{"url":"rtsp://camera.example/stream1"}],
       "outputs":{"hls":true,"dash":true,"httpts":true,"rtmp":true,"rtsp":true,"srt":true}}'
```

It answers 201 for a new stream and 200 for a replaced one, with the stream
(its secrets masked, [Secrets](#secrets)) and how the edit was applied. A `PUT` of the document the
stream already has is `unchanged` and does not rewrite the file. An output
whose listener is off (`rtmp`, `rtsp` or `srt` while that `server.*.listen`
is empty) is refused with 422 `invalid_spec`: turn the output off, or set the
listener and restart. `GET /api/v1/streams/cam1/status` shows its state;
`DELETE /api/v1/streams/cam1` removes it.

The stream routes at a glance, with the three the [console](#the-console)
starts from:

| Route | Role | |
|---|---|---|
| `GET /api/v1/me` | viewer, and the `token` role | `{"name","role","streams","version","endpoints"}`: who signed in, the role, its `streams` list (`null` without one, which means every stream; always `null` for a viewer, who cannot mint), the server's version, and the ports the media listeners that are on are bound to, with the apps ([Play URLs behind a reverse proxy](#play-urls-behind-a-reverse-proxy)) |
| `GET /api/v1/status` | viewer | `{"streams":[…]}`: the status of every configured and runtime stream in one read, each as `/streams/{name}/status` gives it, sorted by name |
| `GET /api/v1/events` | viewer | the server's events, live, as Server-Sent Events ([The live event feed](#the-live-event-feed)) |
| `GET /api/v1/streams` | viewer | `{"streams":[…],"runtime":[…]}`: the config's streams as written, and the [runtime streams](#runtime-streams) (`name`, `template`, `since`), each by name |
| `GET /api/v1/streams/{name}` | viewer | the stream as written, with an `ETag`; 404 for a runtime stream |
| `GET /api/v1/streams/{name}/resolved` | viewer | the document the stream runs, its [template](#templates)'s parts filled in, for a configured or a runtime stream; no `ETag` |
| `GET /api/v1/streams/{name}/status` | viewer | its state, with `template` and, for a runtime stream, `runtime: true` |
| `PUT /api/v1/streams/{name}` | editor | creates or replaces it; for a runtime stream's name, creates the configured stream that replaces it |
| `DELETE /api/v1/streams/{name}` | editor | removes it; 409 `runtime_stream` for a runtime stream |

Listeners are fixed at start:

- Removing a server listener (`server.rtmp.listen`, `rtsp` or `srt`) and
  restarting leaves every stream that has that output `stopped`, with a load
  error that names the output, until the output is turned off or the listener
  is back.
- Adding a listener and turning on its output takes two steps: set the
  listener and restart, then turn the output on. One whole-config `PUT` that
  does both is refused with 422, because the output is judged against the
  listeners the server started with.

`If-Match` makes a write conditional. It takes one tag exactly as an `ETag`
header gave it (or `*`, for "the stream exists"): a list of tags and weak
tags (`W/"…"`) do not match. It is optional on a stream's `PUT` and `DELETE`
and required on the config's `PUT`. A `DELETE` with `If-Match` on a name
that does not exist is 412, not 404: the condition is checked first.

Edit the whole config in one round trip. `GET` returns the file, comments
included, with every secret masked ([Secrets](#secrets)) and an `ETag`; `PUT`
takes the whole file back with that `ETag` in `If-Match`, puts the stored
secret back wherever the text still holds its mask, applies it and writes
the bytes as sent, with those masks resolved:

```sh
curl -u ops -D headers.txt -o openstreamer.yaml http://127.0.0.1:8081/api/v1/config
etag=$(sed -n 's/^[Ee][Tt]ag: *//p' headers.txt | tr -d '\r')
"$EDITOR" openstreamer.yaml
curl -u ops -X PUT http://127.0.0.1:8081/api/v1/config \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/yaml' \
  -H "If-Match: $etag" --data-binary @openstreamer.yaml
```

The answer lists each stream's outcome (`unchanged`, `outputs`, `live`,
`rebuild`, `created`, `started`, `stopped`, `deleted`) and any
`restart_required` keys. An invalid document is 422 with every error and
changes nothing; a stale `If-Match` is 412. Streams that did not change are not
touched. A running stream that changed is edited in one of three ways:

- `outputs`: only its outputs changed. They are edited in place, and the
  other outputs keep their viewers.
- `live`: its inputs, its watermark, its `audio_language` or its `dvr`
  changed (and maybe its outputs, and nothing else). They are applied
  while it runs: no output session ends and the transcoder is not
  restarted. Replacing the
  input in use is one discontinuity for the players (HLS shows one
  `EXT-X-DISCONTINUITY`). To switch inputs without a gap, add the new input
  first, above the old one, wait for the fail-back hold of 10 s so that it
  takes over, then remove the old one.
- `rebuild`: anything else (the ladder's renditions, `no_fallback`, adding or
  removing the whole `transcode`, `layout`, `thumbnail`): the stream is
  rebuilt, and its viewers reconnect. Its publishers, if it reads
  `publish://`, stay connected
  ([What a rebuild does to a publisher](#what-a-rebuild-does-to-a-publisher)).

A stream is judged as it runs, its [template](#templates)'s parts filled
in, so an edit of a template reaches every stream that inherits from it
as the same edit of each stream's own document would: each is listed with
its outcome, the [runtime streams](#runtime-streams) included, and a
stream that writes the part the template changed is `unchanged`.

A stream that could not run when the server started (its listen address was
taken by another stream, an asset was missing) is left `stopped`, with the
reason as its `last_error` and in `load_errors` of
`GET /api/v1/config/status`. Every later edit and reload tries it again, even
when its own document did not change: it answers `started` once nothing stands
in its way, and until then it stays stopped with the reason refreshed, which
never fails the edit. So after removing what was in the way, a `PUT` of the
same document or a reload is enough.

**Editing the file by hand.** Save the file, then reload it:

```sh
kill -HUP "$(pidof openstreamer)"
curl -u ops -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload   # the same, also on Windows
```

Until the reload, every API write is refused with 409 `config_changed` ("the
config file changed on disk; reload first"), so neither side overwrites the
other. An invalid file at reload keeps the running config; the error is in the
log and in `GET /api/v1/config/status`. A file that cannot be read at reload,
or whose mode is no longer 0600, is 409 `config_unreadable` with the reason.

### The console

The server carries a web console and serves it at `/console/` on the API
listener. Open the API's address in a browser: with the default
`server.api.listen` that is `http://127.0.0.1:8081/`, and `/` redirects to
`/console/`. The console covers the streams (each as written and as
resolved), the runtime streams, sessions, tokens, the DVR timeline, assets
and VOD files, the config file with its templates and users, live events,
webhooks and metrics.

The console is built in its own repository,
[open-streamer-console](https://github.com/ntt0601zcoder/open-streamer-console)
(branch `v2`). Its README covers the pages, `osconsole` and development.
This section covers what the server does for it.

It is served on `server.api.listen` and `server.api.tls_listen` only,
never on the media listener. The page and the API share an origin, so it
needs no CORS. To reach it from another machine, use
`server.api.tls_listen`: on the plain listener the password crosses the
network in clear ([The API](#the-api)).

`server.api.console` turns it on or off; it is `true` by default. With
`false`, neither API listener serves the console: `/console/`, `/console`
and every path under them answer as any unknown path of the API does (a
`..` path resolves as the API resolves any), `/` no longer redirects, and
none of the console's headers is sent. The API, `/healthz` and `/metrics`
are unchanged. Like every `server` key, a change takes effect at a restart
(`restart_required`).

What the API listener answers besides the API:

- `GET /` is a 302 to `/console/`, and `/console` a 301 to `/console/`.
- `/console/` is the page, and `/console/<file>` the console's files.
  `/console/config.json` is
  `{"mode":"embedded","version":"<console version>"}`: the embedded
  console has no list of servers.
- Only `GET` and `HEAD` are answered (405 otherwise). There is no
  directory listing, and a missing file is a 404, never the page.
- Files under `assets/` are cached for a year (`immutable`); the page and
  `config.json` are `no-cache`. Text files are sent gzipped when the
  browser asks for it.
- Every answer carries a `Content-Security-Policy` (`script-src 'self'`,
  `frame-ancestors 'none'` and the rest), `X-Frame-Options: DENY`,
  `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` and
  `Cross-Origin-Opener-Policy: same-origin`.
- These paths are not API requests: they need no login, are not logged
  and are not counted in the API's request metrics. The page asks for a
  login itself.

#### Signing in

Sign in with a user of the config's `users`. The console sends it as HTTP
Basic auth, as `curl -u` does, and calls `GET /api/v1/me` to learn the
user's role, the streams it may mint for and the media ports.

The password lives in the tab's memory only. Reloading or closing the tab
signs out, and each tab signs in on its own. The browser keeps one
`localStorage` key, `osc.prefs`, with conveniences only: the last server
address and user name, up to 5 typed addresses, the theme and the idle
setting. It never holds a password, a header value or a token. Sign-out
after a time without activity is off by default; Settings turns it on for
that browser.

The console shows each role only what it can do. The server still decides
every request, and a 403 reads "Your role (viewer) can't do this."

| Role | In the console |
|---|---|
| `viewer` | Every page that reads. No write control is shown. |
| `editor` | Everything: streams, the config file, kicks, uploads, tokens. |
| `token` | The Tokens page only. It mints play tokens and reads its own `/api/v1/me`, nothing else. |

#### Another server

The login page offers **This server**, the page's own origin, the
addresses you typed recently, and **Other address…**, where you type
another server's API address as `[http://|https://]host:port`. The host
is an IPv4 address, an IPv6 address in brackets or a DNS name; the port is
required; `http://` is the default. The browser then calls that server directly, so it
must list this page's origin in its
[`server.api.cors.origins`](#serverapicors). For a console opened at
`http://10.0.0.5:8081/console/`, that server lists:

```yaml
server:
  api:
    cors:
      origins: [http://10.0.0.5:8081]
```

Switching server signs out first. The slate at the top of every page
shows the server and the user, with the role.

#### `osconsole`, the standalone console

`osconsole` is a small Go binary from the console repository. It serves
the same console on its own address (`127.0.0.1:8090` by default) and
offers a named list of servers, read from `OPENSTREAMER_CONSOLE_SERVERS`:

```sh
OPENSTREAMER_CONSOLE_SERVERS='edge-1=192.0.2.10:8081,edge-2=https://edge-2.example.net:8444' \
  ./osconsole
```

Only `osconsole` reads that variable. `openstreamer` reads no console
variable, and its embedded console has no list. Each server picked in
`osconsole` must list its origin, here `http://127.0.0.1:8090`, in
`server.api.cors.origins`, and restart. `osconsole` has no proxy: the
browser calls each server itself. Its flags, the list's grammar, `-hosts`
and its releases are in the console repository's README.

#### `server.api.cors`

`server.api.cors` lists the origins whose pages may call the API from a
browser: a standalone console, or another server's embedded one. It is
off by default. Like every `server` key, a change takes a restart.

```yaml
server:
  api:
    cors:
      origins: [http://127.0.0.1:8090]          # empty or absent: CORS off
      methods: [GET, HEAD, PUT, DELETE, POST]   # the default
      headers: [Authorization, If-Match, If-None-Match, Content-Type]  # the default
      expose_headers: [ETag, Retry-After]       # the default is [ETag]
      credentials: false                        # the default
      max_age_sec: 600                          # the default; 0 to 86400
```

| Key | Value | Default |
|---|---|---|
| `origins` | At most 16 origins, none repeated. Each is `*` or `scheme://host[:port]` exactly as a browser sends it in `Origin`: `http` or `https`, a lower-case host, an IPv4 address as a dotted quad, an IPv6 address in brackets, no default port, and no path (not even `/`), query, fragment or user name. `*` allows any origin and goes alone | none: CORS off |
| `methods` | The methods a preflight allows: only the API's, `GET`, `HEAD`, `PUT`, `DELETE` and `POST`, as written, none repeated | all five |
| `headers` | The request headers a preflight allows: header names, none repeated ignoring case. `Authorization` and `X-Requested-By` are always added, whatever the list holds: every protected route needs the first, and every write the second | `Authorization`, `If-Match`, `If-None-Match`, `Content-Type` |
| `expose_headers` | The response headers a page may read | `ETag` |
| `credentials` | `true` lets a page send the browser's own cookies or remembered login. Refused with `*`. The console never needs it | `false` |
| `max_age_sec` | How long a browser caches a preflight, 0 to 86400; 0 means not at all | 600 |

An empty or absent list takes its default. An origin spelled another way
than a browser sends it is refused with the one to write:
`server.api.cors.origins[0]: write it as scheme http, host 127.0.0.1, port 8090`.

**Add `Retry-After` to `expose_headers`** for a console on another origin,
as the example does. Without it, the page cannot read how long a 429 asks
it to wait, and a full event feed (503) is told from other 503s only by
the body's text.

What the API sends:

- **CORS off** (`origins` empty or absent): no response has a `Vary` or an
  `Access-Control-*` header. The API answers exactly as it did before the
  block existed.
- **CORS on:** every API response has `Vary: Origin`, also to a request
  with no `Origin` or one that is not listed. A request whose `Origin` is
  listed (compared as a string; `*` allows any) gets
  `Access-Control-Allow-Origin` and `Access-Control-Expose-Headers`, and
  `Access-Control-Allow-Credentials: true` with `credentials`, on every
  status, a 401 and a 429 included, so the page can read the error. A
  request from any other origin is served without them.
- **A preflight** (`OPTIONS` with `Access-Control-Request-Method`) needs no
  login. From a listed origin it is a 204 with
  `Access-Control-Allow-Methods`, `Access-Control-Allow-Headers` and
  `Access-Control-Max-Age`; from any other, a 403 `forbidden`, "this
  origin is not in server.api.cors.origins". Either way it is counted
  under the route `preflight`, and never against the login limits.

#### Local Network Access and https pages

- **Local Network Access.** Chrome may ask the user once before a page on
  a public address (`https://console.example.net`) reaches a server on a
  private or loopback address. Allow it. When a preflight asks for it
  (`Access-Control-Request-Private-Network: true`), a listed origin also
  gets `Access-Control-Allow-Private-Network: true`.
- **An https page and an http server.** A console served over https
  cannot call a non-loopback `http://` server: browsers block it as
  mixed content, and the console refuses it before trying. Serve that
  server's API over `server.api.tls_listen`. Loopback is the exception in
  Chromium and Firefox, which let an https page call
  `http://127.0.0.1:8081`. Safari does not: WebKit blocks it even on
  loopback.

#### The live event feed

`GET /api/v1/events` (viewer) sends the server's events as they happen,
as Server-Sent Events. Each event is the same JSON a webhook receives
([Events](#events)):

```sh
curl -N -u ops 'http://127.0.0.1:8081/api/v1/events?types=stream.*,input.switched'
```

```text
id: 6f1c2a9e04b3d7a1-42
event: input.switched
data: {"version":1,"id":"6f1c2a9e04b3d7a1-42","seq":42,…}

```

- **`types`** is a comma list of types and families, as a webhook's
  `events` takes them, at most 64. The default `*` leaves out the opt-in
  `session.*`. A bad entry is 400 `bad_request`, which names its position
  and never quotes it.
- **Resuming.** Send the last ID you read as `?last_id=` or as the
  `Last-Event-ID` header; the query wins when both are sent. The server
  holds the last 256 events of this run and sends those after that ID
  first. When the ID is from an earlier run, or older than the oldest event
  held, or one the server cannot place, the first frame is a reset instead, `event: reset` with
  `data: {}` and no `id`: fetch everything again.
- **Keep-alive.** A comment line, `: keep-alive`, every 15 s. The response
  has `Cache-Control: no-store` and `X-Accel-Buffering: no`, so a proxy
  such as nginx does not buffer it.
- **Limits.** At most 16 feeds are open, 4 per user. Beyond that the
  answer is 503 `unavailable`, "too many event feeds are open", with
  `Retry-After: 5`.
- **A slow reader** whose 256-frame buffer is full is cut, and resumes from
  the last ID it read. Publishing never waits on a feed.
- **A feed ends** at the next keep-alive after the config's `users`
  change (sign in again), and when the server stops.

Two series count the feeds, on `/metrics`:

- `openstreamer_event_feed_subscribers`: the feeds open now;
- `openstreamer_event_feed_overflows_total`: the feeds cut because their
  buffer was full.

#### Play URLs behind a reverse proxy

The console builds play, publish and DVR URLs from two parts: the host of
the server address you signed in to, and the ports in `/me`'s
`endpoints`, which are the ports the media listeners are bound to. That
is right when players reach the media listeners on the API's host. It is
wrong when the API is behind a reverse proxy, or when the media listener
binds another interface than the API (the API on `127.0.0.1:8081`, the
media on a public address). Then the URLs shown, and the in-page player,
use the wrong host or port: fix them by hand when you copy a URL. There is
no setting for a public media address yet (it is in the backlog).

#### The pinned build

`openstreamer` embeds one release of the console, committed under
`internal/console/site/` and pinned by `internal/console/console.lock`:
four lines, its `version`, the release tarball's `url`, the tarball's
`sha256` and the `tree` hash of `site/`. So `make openstreamer` needs no
Node, no npm and no network. `make test` proves that `site/` matches the
lock (`TestSiteMatchesLock`). The server embeds console
[v2.0.0](https://github.com/ntt0601zcoder/open-streamer-console/releases/tag/v2.0.0).

| Target | What it does |
|---|---|
| `make console-sync VERSION=v2.0.0 SHA256=<hex>` | Downloads the release, checks it against the sha256 copied from the release's `SHA256SUMS`, and replaces `site/` and the lock. Commit both. |
| `make console-check` | Checks `site/` against the lock and, for a release, the lock against the published tarball (it downloads it). CI's `console-embed` job runs it with `-require-release`, which also fails a lock that is not a release (`dev`, or a version with anything after `vMAJOR.MINOR.PATCH`). A console pre-release passes: its tag has that form. |
| `make console-dev CONSOLE_DIR=<checkout>` | Installs the `site/` built in a console checkout as version `dev`, to try an unreleased console. Never commit a dev lock. |
| `make console-smoke CONSOLE_DIR=<checkout>` | Runs the console's Playwright suite against a fresh in-process server, in embedded mode, in the pinned Playwright image (Docker needed). |

`make console-smoke` takes a checkout of the console at the version the
lock pins (`v2.0.0`) and never writes to it; `CONSOLE_DIR` defaults to
`../open-streamer-console`. With a release lock it serves the embedded
site and builds nothing. Only with a lock that is not a release (a `dev`
lock from `console-dev`) does it first build the checkout's `site/` in
`node:<.nvmrc>-bookworm`. It runs `TestConsoleSmoke` in `internal/e2e`
with two variables, which a direct `go test` run can set too:

- `OS_CONSOLE_SMOKE`: the console checkout. Without it the test is
  skipped.
- `OS_CONSOLE_SMOKE_SITE`: a built `site/` to serve in place of the
  embedded one.

In CI, `build-no-node` builds the server in a container with no Node,
`console-embed` runs the same check as `make console-check` with
`-require-release` (a lock that is not a release fails it), and the
required `console-smoke` job checks out the console repo at the lock's
version and runs the smoke test against the embedded site.

### TLS

One certificate secures every TLS listener. Name its PEM files in
`server.tls` and give each listener that should have TLS a `tls_listen`
beside its `listen`:

```yaml
server:
  tls:
    cert_file: /etc/openstreamer/tls/fullchain.pem   # the certificate, then its chain
    key_file: /etc/openstreamer/tls/privkey.pem
  http: {listen: ":8080", tls_listen: ":8443"}             # HLS, DASH and HTTP-TS over HTTPS
  api: {listen: "127.0.0.1:8081", tls_listen: ":8444"}     # the API over HTTPS
  rtmp: {listen: ":19350", tls_listen: ":19351", app: live}   # RTMPS, publish and play
  rtsp: {listen: ":5554", tls_listen: ":5555", app: live}     # RTSPS, play and publish
```

- **The plain listeners stay.** A `tls_listen` opens a second listener that
  serves exactly what its plain sibling serves; plain HTTP is not redirected
  and gets no HSTS header. `rtmp` and `rtsp` may have either listener, or
  both: an `rtmp` or `rtsp` output needs at least one of the two. No
  `tls_listen` has a default. A `tls_listen` without `server.tls`, or one of
  the two files without the other, is a config error.
- **One certificate.** Every TLS listener presents the same pair; a
  certificate for several names carries them as SANs. The minimum version is
  TLS 1.2, HTTPS is HTTP/1.1, and no client certificate is asked for.
- **The key file's mode.** On Unix, a key file that its group or others can
  read gets one warning at start (`server: tls: key_file can be read by its group or
  by others`), and the server still starts: a Kubernetes secret mount is
  0444.
- **RTSPS is interleaved, unless srtp and udp are on.** Without `server.rtsp.srtp`,
  RTP is interleaved on the TLS connection, and a player that offers only
  UDP gets 461, whatever `server.rtsp.udp` says. With `srtp` and `udp`, an
  RTSPS session may also be set up over UDP, its RTP and RTCP under SRTP.
  The plain listener never carries SRTP.

**SRTP on RTSPS.** `server.rtsp.srtp: true` (off by default) makes every
session of the RTSPS listener carry SRTP: the `DESCRIBE` answer says
`RTP/SAVP` and gives each track its own key in an `a=crypto` line (SDES,
suite `AES_CM_128_HMAC_SHA1_80`), and the session's RTP and RTCP are
protected, on the interleaved channel too, where they are then encrypted
twice. It needs `tls_listen`, since a key travels only inside TLS, and like
every `server` key it takes a restart. With `udp` as well, an RTSPS session
may be set up over UDP; the one UDP pair serves both listeners, so `listen`
and `tls_listen` must then name the same host (an empty host, `0.0.0.0`
and `::` are one, and an address is compared by value, not by spelling). No
player we measured does that: ffmpeg 6.1 and 8 always play
`rtsps://` interleaved, whatever `-rtsp_transport` says. Today only Open
Streamer's own pull client uses it, with `?transport=udp`. GStreamer,
MediaMTX and other players that speak only MIKEY cannot play the RTSPS
listener while `srtp` is on: give them the plain listener, or leave `srtp`
off. Plain RTCP reports from a player on an SRTP session (ffmpeg's are
plain) are dropped and counted, and never keep a UDP session alive; an
RTSP request does, and ffmpeg sends one every half timeout.

```yaml
server:
  rtsp: {listen: ":5554", tls_listen: ":5555", app: live, udp: true, srtp: true}
```

**Rotation.** Replace the two files (certbot's `live/` symlinks work) and the
server takes the new pair without a restart: it looks at the files every
30 s, and `SIGHUP` and `POST /api/v1/reload` read them at once, before
anything else they do. New handshakes get the new certificate; sessions in
progress are not touched. A pair that does not load (a rotation half done, an
unreadable file) keeps the certificate in force, is logged once (`server:
tls: reload failed`) and is tried again at every look. `GET
/api/v1/config/status` shows the certificate in force as `certificate`:
`not_after`, `names`, `loaded_at`, and `last_error` while the latest read
failed; it and the log line name the files `server.tls.cert_file` and
`server.tls.key_file`, never their paths, as `last_reload_error`, the
reload's log line and the API's answers name the config file "the config
file". `/metrics` has `openstreamer_tls_certificate_not_after_seconds` and
`openstreamer_tls_certificate_reloads_total{result="ok"|"unchanged"|"error"}`.
Only the files' content is live: changing `cert_file`, `key_file` or a
`tls_listen` needs a restart, like every `server` key.

**Streams over TLS.** The URL's scheme says it:

| Use | URL |
|---|---|
| Publish to the server over RTMPS | an input `rtmps://<the server's RTMPS address>/<app>/<key>?mode=listen`, with an app other than the play app (`ingest/cam1`, not `live/cam1`) |
| Pull over RTMPS or RTSPS | an input `rtmps://host/app/name` (default port 443) or `rtsps://host/path` (default port 322; TCP, or UDP with `?transport=udp` when the source's SDP carries an SDES key) |
| Push over RTMPS | a push `rtmps://host/app/key` |
| Play | `rtmps://host:19351/live/cam1`, `rtsps://host:5555/live/cam1`, `https://host:8443/live/cam1/hls/index.m3u8` |

An RTMPS listen input must name the server's own RTMPS listener, since the
certificate is the server's; an `rtmp://` listen input on that address is
refused ("listen address tcp :19351 conflicts with the RTMPS listener tcp
:19351 of the server"). A pull or a push verifies the peer's certificate
against the system's roots, with the URL's host as its name, and a failure
is an ordinary input or push failure whose error gives the x509 reason. For
a peer with a private CA, add the CA to the system's store; on Linux and the
BSDs `SSL_CERT_FILE=/path/ca.pem` in the server's environment also works (Go
ignores it on macOS and Windows, where it uses the platform's store).

`rtmps+insecure://` and `rtsps+insecure://` turn the verification off for
that one URL, for a camera with a self-signed certificate. **`+insecure`
gives up the peer's identity:** the stream is still encrypted, but anyone
who can get between the server and the peer can read and replace it. There
is no global switch, and `+insecure` on any other scheme or on a listen
input is refused.

**SRTP sources.** An RTSP pull, `rtsp://` or `rtsps://`, decrypts each media
whose SDP gives it an `a=crypto` line with `AES_CM_128_HMAC_SHA1_80`: the
first such line is the key. A media whose `a=crypto` lines are all of
another suite (`AES_CM_128_HMAC_SHA1_32`, AES-256, AES-GCM), carry an MKI,
a key derivation rate or several keys, or do not parse, is skipped with
`SRTP suite not supported`; one that says `RTP/SAVP` with no key is skipped
with `SRTP without an SDES key`; the other media play. MIKEY is not
supported. An `rtsps://` pull is TCP, also with `?transport=auto`; with
`?transport=udp` it plays over UDP only when every media it sets up carries
a key, and otherwise fails with `rtsps over udp needs SRTP in the SDP`, so
RTP never leaves TLS in clear. A key that is wrong for every SRTP media
ends the input at the idle timeout with `rtsp: read: srtp: no packet passed
authentication` in the stream's `last_error`, and it is retried as any
failed input is; one that is wrong for a single media while another
authenticates shows as a steady `reason="auth"` count, not as this error.

**Failed handshakes.** A TLS handshake that fails is one line at debug level
(`server: tls: handshake failed`, with `listener`: `https`, `api`, `rtmps`
or `rtsps`, the remote address and the reason) and one count in
`openstreamer_tls_handshake_failures_total{listener}`. The counter counts
every connection that did not complete a handshake: a TCP probe that
connects and sends nothing, such as a load balancer's health check, plain
HTTP sent to the HTTPS port, and a client that goes silent, as well as real
TLS errors. So do not alert on its raw rate. Anything else `net/http`
reports (a handler's panic, an accept error) is logged at error level as
`server: media: …` or `server: api: …`.

### Secrets

A secret is stored in the config file and never shown again, to any role:
no API response, log line, metric or error text holds one. The secrets are
the credentials inside input and push URLs, each stream's
`outputs.srt_passphrase`, the values of an input's
[`headers`](#input-options) (their names are shown), each
[webhook](#webhooks) target's `secret`, header values and URL credentials,
and `sessions.token_secret`, the key [play tokens](#play-tokens) are signed
with. A play token is not a stored secret: it is shown once, in the answer
of the route that mints it, and appears in no log line, metric, status,
session record or other response. In a URL that is shown or logged, its
`?token=` value is `xxxxx`.

**What is hidden in a URL.** Everywhere a URL is shown, these parts become
`xxxxx`:

- the password of `user:password@` (or a lone user);
- the value of a query pair whose name is a secret name, also when the
  value is empty: `?password=xxxxx`, `?token=xxxxx`, `?api_key=xxxxx`;
- the value of such a pair inside a path segment or the fragment, which is
  how many cameras take their credentials. Two Xiongmai forms:
  `rtsp://cam/user=admin_password=S3cret_channel=1_stream=0.sdp?real_stream`
  shows `rtsp://cam/user=admin_password=xxxxx_channel=1_stream=0.sdp?real_stream`,
  and `rtsp://cam/x?user=admin&password=S3cret` shows
  `rtsp://cam/x?user=admin&password=xxxxx`;
- in an SRT `streamid`, the same pairs, the password of MediaMTX's
  `publish:<path>:<user>:<pass>` and `read:…`, and the key of a publish
  or read resource (the last segment of `publish:<path>`, `read:<path>`,
  or the `r` of an access-control ID with `m=publish`), cut to its first
  two characters as an RTMP key is: `publish:live/abcdef` shows
  `publish:live/abxxxxx`;
- the stream key of an RTMP URL, cut to its first two characters
  (`rtmp://host/live/abxxxxx`);
- the same parts of a URL inside the URL, in its query, path or fragment:
  `http://gw/fetch?url=rtsp://admin:S3cret@cam/s` shows
  `http://gw/fetch?url=rtsp://admin:xxxxx@cam/s`. When the inner URL is
  percent-encoded (`?url=rtsp%3A%2F%2Fadmin%3AS3cret%40cam%2Fs`) its whole
  value becomes `xxxxx` (`?url=xxxxx`);
- everything after the scheme of a network URL with no `//` after it
  (`rtsp:/admin:S3cret@cam/s`, `srt:host?passphrase=…`) or with an empty
  host and a userinfo in its path (`rtsp:///admin:S3cret@cam/s`), which no
  server reads as written: it shows `rtsp:xxxxx`, and so does such a URL
  inside another one's value (`?u=rtsp:/admin:S3cret@cam/s` shows
  `?u=rtsp:xxxxx`). A scheme followed by `?` (`srt:?passphrase=…`) has
  its query read as any other. Such a URL with white space around it is
  shown as `xxxxx`.

A secret name is one that contains `pass`, `pwd`, `psw`, `secret`, `token`,
`signature`, `credential`, `hmac`, `jwt`, `authorization`, `sessionid` or
`accesskeyid`, or is `key`, `pw`, `sig`, `auth`, `authbasic`, `loginpas`,
`hash`, `md5`, `hdnts`, `hdnea`, `wmsauthsign`, `cred` or `sid`, or ends in
`key`, in any case. A user name is never hidden. The rule over-masks on
purpose: `?passthrough=1` and a path `/media/pass=1/x.ts` show `xxxxx` too,
and so does base64 padding after a value that ends in such a name
(`?data=abcKEY==` shows `?data=abcKEY=xxxxx`).
Only what is shown changes; the server uses the URL as written. A credential
under a name the rule does not know (`?p=`, `?k=`) is shown: report it, it is
one line to add.

A password with a space in it (`rtsp://admin:my pw@cam/s`, which no
server parses but an editor may type) is hidden whole: a log line or an
error shows `rtsp://xxxxx@cam/s`, a config value or stream field `xxxxx`.
To find its end, a URL that is a host alone (no path, query or user of its
own) followed on its line by an `@` is read through that `@`, so such a
line loses what lies between them: `rtsp://cam failed, mail
ops@example.org` is logged as `rtsp://xxxxx@example.org`.

**Writing with the mask.** `?secrets=1` is gone: any query with a `secrets`
key is 400, for every role. Instead, a write that sends `xxxxx` back keeps the
stored value, so a client edits a stream or the whole config without ever
holding a secret: `GET`, change what you need, `PUT` it back. The mask is
matched by the whole URL around it, in the same stream: change the host, the
port, the user, the path or the query of a masked URL, or copy it into
another stream, and the write is 422 ("holds the redaction mask and the stored
stream has no one secret it stands for; send the real value"), so retype the
whole URL with its secret. A URL the server cannot parse is shown as the bare
`xxxxx` and must be retyped too. A URL may not hold `xxxxx` as a whole query
value, as its last path segment or as its fragment (`?mode=xxxxx`): that is
what a masked inner URL looks like, so it is taken for a mask. A config file
written by hand that holds such a URL is refused at a reload, and at the
start that stream is skipped and reported: change the literal value. A value that
holds two URLs (a second one after a space) is shown with each one masked,
and is a mask as a whole. One URL with a space in it and a secret is the
exception: the stream API shows the space as `%20` and the config editor
keeps it, so after editing the config such a URL must be retyped. Two pushes to one platform whose keys look
alike when masked (`rtmp://a.example/live/abxxxxx` twice) are resolved in
their order, the first mask to the first stored key; a third push with a new
key can be added beside them. Sending no secret where one was stored (a URL
without its password, no `srt_passphrase`) removes it.

A header value sent as `xxxxx` is resolved by its input's URL: it stands for
the value under the same name (compared without case) in a stored input of
the same stream with the same URL, compared as text once the URL's own mask
is resolved. Change anything in that URL, its path or query included, or
move the header to an input with another URL, and the write is 422 naming
the header (`inputs[0].headers["Authorization"]: holds the redaction
mask …`): retype the headers with the URL. Otherwise an editor, who is never
shown a header, could point the input at a host of their own and receive the
stored secret.

A webhook target's masks are resolved against the stored target of the
same `name`. The masks in its `url` follow the rule of a stream's URL.
Its header values resolve only while its `url` is the same text, as an
input's do. Its `secret` resolves only while the URL keeps its origin: the
same scheme, host and port (`https://h` and `https://h:443` are one
origin). A path or query fix keeps the secret; a move to another host,
port or scheme needs the secret retyped, since an editor could otherwise
point the target at a host of their own and collect signed requests to
guess a short key from, or to replay. A mask that cannot be resolved is
422 naming the field (`webhooks.targets[0] (ops).secret: holds the
redaction mask and the stored target has no one secret it stands for;
send the real value`), and a mask in any other field of a target (its
name, `file`, `events`, `streams`, a header's name) is refused whole. A
file written by hand with a mask left in a `url`, `secret` or header value
is refused at a reload, and stops the start.

**A webhook URL's path is shown to editors only.** Many receivers take
their secret in the URL's path (`https://hooks.slack.com/services/…`),
which the URL rules above do not recognise. So outside the config text,
in the webhook status, the logs and every error, a webhook URL is shown as
its origin, `scheme://host[:port]`, and nothing else. The config text
that `GET /api/v1/config` returns to an editor shows the path and query,
with only their recognised secrets masked.

**The config editor.** `GET /api/v1/config` masks the same URLs in every
value and every comment, every `srt_passphrase` and `token_secret`, every
value under a key named `secret` (in any case, anywhere in the file), and
every value under a `headers` key (the names are shown). A
`sessions.token_secret` sent back as `xxxxx` keeps the stored one; with
none stored it is 422 (`sessions.token_secret: holds the redaction mask and
no secret is stored; send the real value`). What follows `token_secret:` or
`token_secret =` in a comment is masked too, as for `srt_passphrase`. A
comment beside a `headers` key is masked too, and so are whatever follows `headers:` in a comment and a
comment line that looks like a header's `name: value` whose name has no `_`
and either holds a `-` (`# X-Api-Key: …`), is `Cookie` (`# Cookie = …`), or
is a secret name other than `key` (`# Authorization: …`). Other free text
in a comment is not guaranteed to be (a one-word name such as
`# Custom: …`, a name with a `_` such as `# api_key: …`, a commented flow
mapping, a value on a line of its own), so delete such a comment rather
than keep a secret in it. A comment such as `# password: x` or `# token = x`, which is no header,
shows the mask too, and so does what follows `secret:` or `secret =` in a
comment, unless it ends a longer name: `# client_secret: x` is shown as
written, while a key path such as `# targets[0].secret: x` is masked.
After a round trip through the editor a comment that was masked holds
`xxxxx` for good: the secret it held is gone from the file. The users'
password hashes are not masked: an editor can read them. The config's `ETag`
is a keyed tag, not a hash of the file: compute nothing from the file, and
expect a new one after every restart (an old one gets 412; read again).

**The file.** The config file holds the secrets in clear: whoever can read it
reads them. On Unix the server refuses a file on which its group or others
have any permission, and writes it 0600.

### Assets

Watermark images and fonts are assets: regular files directly in
`server.assets_dir`, which the API manages. A watermark names them
(`watermark.image`, `watermark.font`).

| Route | Role | |
|---|---|---|
| `GET /api/v1/assets` | viewer | every asset: `name`, `kind`, `type`, `size`, `modified`, `etag`, and `used_by`, the streams that name it |
| `GET /api/v1/assets/{name}` | viewer | the bytes, with an `ETag` |
| `PUT /api/v1/assets/{name}` | editor | creates (201) or replaces (200) it |
| `DELETE /api/v1/assets/{name}` | editor | removes it (204) |

A name is lower case: a letter or digit, then up to 63 letters, digits, `_` or
`-`, then `.png`, `.jpg` or `.jpeg` for an image, `.ttf` or `.otf` for a font.
Any other name is 404. An image is at most 1 MiB and 2048 pixels a side and
must be what its extension says; a font is at most 24 MiB. The directory holds
at most 256 assets and 512 MiB in all (507 `assets_full` beyond). Without
`server.assets_dir` every route answers 409 `assets_off`.

Upload the raw bytes:

```sh
curl -u ops -X PUT http://127.0.0.1:8081/api/v1/assets/logo.png \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/octet-stream' \
  --data-binary @logo.png
```

`If-Match` (a tag, or `*`) makes it a replacement of that version, and
`If-None-Match: *` a creation only; a failed condition is 412. Content the
name does not allow is 422 `invalid_asset` with the reason, and a body over
the limit is 413; a refused upload stores nothing. The answer is the asset
with two lists:

- `refreshed`: one entry per running stream that names the asset, with `ok`
  when its picture took the new bytes (and `error` when not). The upload
  reaches those streams without an edit or a restart.
- `retried`: the streams that were left stopped because the asset was missing
  are tried again, and start with the upload (`started`; `unchanged` when
  something else still stands in their way).
  Nothing is tried again while the config holds an entry that was skipped at
  start: fix or remove that entry, and the edit tries them.

A `DELETE` of an asset that a stream names, running or disabled, or that a
[template](#templates) names, is 409 `asset_in_use` with the stream names
and `template <name>` for each template: take it out of their watermarks
first. A stream that inherits a watermark from its template uses the
template's assets, and an upload refreshes it as well.
While the config holds an entry that was skipped at start it is 409
`config_invalid_entries`, since nobody can tell what that entry names.

An upload has 30 s plus 1 s per 256 KiB of its kind's limit to arrive (34 s
for an image, 126 s for a font), so a link slower than about 2 Mbit/s cannot
upload the largest font. At most two uploads are read at once; a third waits
up to 30 s, then gets 503.

Files copied into the directory by hand are assets too, but a running stream
takes them only at its next rebuild or edit; upload through the API to reach
it at once. An asset must be a regular file: a symbolic link is not one, so a
Kubernetes ConfigMap or Secret mount, which is made of links, does not work as
an assets directory; copy the files in instead. A hand edit is outside the
API's contract: a file replaced by hand with one of the same size within the
same timestamp tick may keep its old `ETag`, so an `If-Match` taken before the
hand edit can still pass.

**Fonts.** `watermark.font` names a font asset for a text watermark; without
it the text is drawn in DejaVu Sans. A font is a TTF or OTF file with one face:
collections (`.ttc`) and WOFF are refused, so extract the face you need. When
the server has a transcoder, an upload is also checked by it
(`ostranscoder -probe font`, at most 10 s), which loads the font and draws
with it: a font it cannot use is 422 `invalid_asset` with its reason. A check
that cannot run (an old transcoder bundle, a timeout) says nothing about the
font: it is 503 `probe_failed`, logged, and nothing is stored.

**`no_fallback`.** A rendition with `encoder: nvenc` falls back to the software
encoder (libx264) when NVENC cannot be opened, and counts it in
`openstreamer_transcoder_encoder_fallbacks_total`. With `no_fallback: true` it
does not: the transcoder fails instead, and since a ladder opens all its
renditions or none, **the stream's other renditions go down with it**, the
software ones included. The stream keeps reading its source, its ladder
outputs carry nothing, and the transcoder is retried (250 ms, doubling to
5 s) until NVENC opens. Each refusal counts in
`openstreamer_transcoder_encoder_refusals_total{stream}` and in
`transcoder.encoder_refusals` of the stream's status, with the reason in its
`last_error`.

### VOD library

Video files on the server's disk are read through **VOD mounts**: named
directories in the config's `vod` section. A stream reads a file as an
input, looped, and the API lists, uploads, serves and deletes the files.

```yaml
vod:
  - name: movies
    path: /srv/media/movies
```

- `name`: 1 to 32 bytes of `a`–`z`, `0`–`9` and `-`, a letter first, unique.
  It may not be an input scheme or one kept for a later input (`copy`,
  `dash`, `data`, `file`, `ftp`, `hls`, `http`, `https`, `mixer`, `pipe`,
  `publish`, `rist`, `rtmp`, `rtmps`, `rtp`, `rtsp`, `rtsps`, `s3`, `sftp`, `srt`,
  `tcp`, `udp`, `vod`, `webrtc`, `whip`, `ws`, `wss`), so that an input
  never reads two ways. At most 64 mounts.
- `path`: an absolute, clean directory (no `.`, `..`, empty segment or
  trailing `/`), at most 4096 bytes. On Unix it may neither be, contain
  nor lie inside `/etc`, `/sys`, `/proc`, `/boot`, `/root`, `/dev` or
  `/run`. That list guards against a typo; it is not a security boundary
  (only an editor writes the config). It also refuses
  `/run/media/<user>/<disk>`, where desktop Linux mounts removable disks:
  bind such a disk elsewhere, under `/srv` or `/mnt`. Two mounts may share
  or nest directories.
- **No path of the config may contain another**: a mount, `server.assets_dir`,
  `webhooks.file_root`, `dvr.dir`, the TLS files and the config file itself
  (two mounts excepted). Otherwise the VOD API could list or overwrite
  them. A start or an edit that breaks the rule fails with the keys and
  what to move, never the paths:
  `vod[0].path and server.assets_dir: one contains the other (move one directory out of the other)`,
  or `(move one of them)` when the two paths are the same.
  The check reads the paths as written: it does not follow links or bind
  mounts, and it tells case apart even on a file system that does not.

The section is applied without a restart, with the streams, all or
nothing. The server does not look at the directory when it reads the
config: a missing directory is a mount that is not `available`, logged by
its name (never its path) once at start and at each edit that adds or
changes it, and it works as soon as the directory is there.

**The input** is `<mount>://<path in the mount>`:

```yaml
    inputs:
      - url: movies://clips/a.mp4
      - url: movies://Phim Hay/tập 1.mp4
```

The path is written from the mount's root with `/` and taken literally: a
space is a space, nothing is percent-decoded, and the API shows it as
written. Spaces and any UTF-8 letters are allowed. Refused when the
stream is written, with 422 `invalid_spec` and a fixed reason:

- an empty path, a leading `/`, an empty segment (`//`), a segment that
  starts with `.` (`.`, `..`, hidden files);
- any of `%`, `?`, `#`, `@`, `=` and `\` (and `:` on Windows); control
  and invisible formatting characters (C0, DEL, C1, line and paragraph
  separators, bidirectional controls); invalid UTF-8;
- more than 1024 bytes, a segment of more than 255, more than 32 segments;
- any file type but `.mp4`, `.m4v`, `.mov` and `.ts` (in any case).

The mount's name is written in lower case (`Movies://a.mp4` is refused:
`write movies://`). A VOD input **always loops** and is paced at real time:
it has no option for that, and a `?` is refused (`a VOD input has no
options: it always loops`). Each pass is one discontinuity for the players,
as a failover is. `program` and `pids` apply to a `.ts` file,
`timeout_sec` applies, `headers` are refused.

What is read: MPEG-TS (`.ts`, 188-byte packets: `.m2ts` and `.mts` are not
read), and MP4, MOV and M4V with the `moov` first or last, or fragmented.
The codecs are H.264, H.265 and AAC; another track (MP3, AC-3 or Opus
audio, a timecode track) is skipped with a reason, and a file with no track
left fails. An MP4 file's leading empty edits and first media edit are
applied, so the tracks keep their sync; later edits are ignored. A `moov`
or a fragment is at most 64 MiB, a sample at most 32 MiB.

A bare path and a `file://` URL are refused, and the refusal names the
mounts: `ingest: parse /srv/a.ts: a file is read through a VOD mount:
write <vod_name>://<path in the VOD>; the VOD mounts are: clips, movies`
(or `no VOD mount is configured (add one under vod: in the config)`). So is
an input whose mount is not configured (`no VOD mount is named "films";
the VOD mounts are: clips, movies`). A missing file is not refused: the
input fails when it opens, with `last_error`
`input 0: pipeline: open: ingest: vod: movies://a.mp4: no such file`, is
retried (0.5 s, doubling to 10 s, with failover to the stream's other
inputs) and recovers by itself when the file is there.

**The routes.** Viewers read, editors write:

| Route | Role | |
|---|---|---|
| `GET /api/v1/vod` | viewer | the mounts: `name`, `available` (its directory can be opened) and `used_by` |
| `GET /api/v1/vod/{mount}/files?dir=<path>` | viewer | one level of a directory (the mount's root without `dir`): directories first, then files, each by name; each entry has `name`, `path`, `dir`, `size`, `modified`, `etag`, `input` (the URL to put in a stream) and `used_by`; at most 10000, with `truncated` beyond |
| `GET /api/v1/vod/{mount}/files/{path}` | viewer | the bytes (also `HEAD`) |
| `PUT /api/v1/vod/{mount}/files/{path}` | editor | creates (201) or replaces (200) the file |
| `DELETE /api/v1/vod/{mount}/files/{path}` | editor | removes it (204) |

A listing shows directories and the files an input could read: names that
start with `.`, names the path rule refuses, other file types and links
that leave the mount are not shown. In a request URL the path is
percent-encoded as usual (`Phim%20Hay/t%E1%BA%ADp%201.mp4`); an escaped
`/`, `..` or `\` is refused like a plain one. An unknown mount is 404 `no
such VOD mount`, a refused path 404 `no VOD file can have this path:
<reason>`, a missing file 404 `no such VOD file`; a mount whose directory
cannot be opened, a file-system error and a permission error are 503
`unavailable`, the cause in the log. No answer, status, `last_error` or
log line holds a mount's directory: only the config (`GET
/api/v1/config`, for editors) does.

**Serving.** `GET` serves the file with ranges, `If-None-Match` (304),
`If-Range`, an `ETag`, the type by extension (`video/mp2t`, `video/mp4`,
`video/x-m4v`, `video/quicktime`) and an inline `Content-Disposition`, so
a `<video>` element plays it. At most 8 reads run at once per user and 64
in all (a paused `<video>` keeps one): a further one waits 5 s, then gets
503 with `Retry-After: 1`.

**Uploads** send the raw bytes, as for assets:

```sh
curl -u ops -X PUT http://127.0.0.1:8081/api/v1/vod/movies/files/clips/a.mp4 \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/octet-stream' \
  --data-binary @a.mp4
```

A file is at most 32 GiB (413), and its first 512 bytes must be of its
type: a `.ts` starts with the sync byte 0x47 and, when it holds two
packets, has it again at byte 188; an `.mp4`, `.m4v` or `.mov`
with an `ftyp`, `styp`, `moov`, `mdat`, `free`, `skip`, `wide` or `pnot`
box; else 422 `invalid_vod_file`. Nothing deeper is checked: a file that
does not demux fails as an input, with its reason. Missing directories are
made. `If-Match` (a tag, or `*`) and `If-None-Match: *` work as for assets
(412). A path that is a directory, or under a file, is 409 `conflict`; a
full disk is 507 `vod_full`. The bytes go to a temp file that is renamed
over the target, so a stream playing the file reads the old bytes to the
end of its pass and the new file at the next. The answer is the entry,
with `used_by`. An upload has 30 s plus 1 s per 256 KiB of its
`Content-Length` to arrive (about 36 h for 32 GiB); two run at once, and a
third waits up to 30 s, then gets 503.

**Deletes and `used_by`.** `used_by` lists the streams whose inputs name
the file as written (`<mount>://<path>`). A file reached by another
spelling (an inner link, a second mount over the same directory, a hard
link, a case-insensitive file system) may list `used_by: []` and still be
refused on delete. A `DELETE` is 409 `vod_file_in_use` with the streams
(running, disabled or stopped) when an input names the file, reaches the
same file through links, or names the same link through another mount. A
link in the middle of a chain of links, and a link to a directory an
input's path goes through, are not protected: deleting one breaks those
streams at their next pass, and they recover when it is restored. A delete
removes one file, or a link itself and never its target, never a
directory; it takes `If-Match`, and is 409 `config_invalid_entries` while
the config holds an entry skipped at start. A delete that removed the file
and could not sync its directory to the disk is 204 all the same, with a
warning in the log: the file is gone, but a crash right after may bring it
back. To check, a delete reads every
VOD input of every stream from the disk while it holds the config: on a
slow network file system it holds edits, reloads and the VOD listings
that long, and on a hung one until the file system answers (raw reads do
not wait). An I/O error in those checks is 503, and nothing is deleted.

**Live edits.**

| Change | What happens |
|---|---|
| A mount that a running stream names is removed or renamed | 422 naming the stream, unless the same edit changes its inputs. A disabled stream does not hold the mount (enabling it is then refused); a stream left stopped stays stopped with the new reason |
| A mount's `path` changes | `unchanged`: each reader takes the new directory at its next pass, which for a two-hour film is up to two hours later. To take it at once, edit the stream's inputs or toggle `disabled` |
| An edit adds a mount a stopped stream names | the stream starts |
| A file is deleted by hand | the pass plays to its end, then the input fails with `no such file`, is retried and recovers when the file is back |
| A file is replaced (`PUT`, or a rename by hand) | the next pass reads the new file. With other tracks, the stream keeps the tracks it started with until a rebuild: a kind the file lacks stays empty, an extra track is dropped |
| A file is truncated or rewritten in place by hand | outside the contract: the pass may end early or fail; the next one reads what is there |
| A mount's directory disappears | every next pass fails (`the directory of the mount cannot be opened`) and recovers when it is back; the mount lists as not `available` |

**Limits.** A file whose frames do not advance in time (one DTS for many
frames), or whose samples give no frame, is read at most 1000 frames or
samples, 128 MiB and 10 passes a second; a file whose time advances never
waits on that. Every pass takes at least 100 ms, so a file shorter than
that loops slower than real time. An MP4 with more than 64 tracks is
refused. A path with a `:` in its first segment (`movies://a:b/c.ts`) is
shown as written by the stream, the config and the listing, but as
`<invalid url>` in `last_error` and in the log (the text after it stays). A path whose last segment is exactly `xxxxx` reads as the
secret mask on a write; it is no VOD path anyway (it has no file type).
`#` is not allowed in a path yet.

### Webhooks

The server publishes what happens to it and to its streams as **events**,
versioned JSON objects, and delivers them to the **targets** of the config's
`webhooks` section: HTTP receivers and local files. Publishing never waits:
no stream, edit or API call waits on a target. A target that is slow or
down holds and drops events in its own queue, counted, and never delays
another target. The same events also go, live, to the API's event feed
([The live event feed](#the-live-event-feed)).

```yaml
webhooks:
  file_root: /var/log/openstreamer
  targets:
    - name: ops
      url: https://hooks.example.com/openstreamer
      secret: "<32 or more random bytes: openssl rand -hex 32>"
      headers:
        Authorization: "Bearer <token>"
      events: [stream.*, input.switched]
      streams: [cam1]
    - name: audit
      file: /var/log/openstreamer/events.jsonl
```

| Key | Targets | Value | Default |
|---|---|---|---|
| `file_root` | | The directory every file target writes in: absolute, clean, not `/`. A file target needs it. Takes effect at the next restart | none |
| `name` | both | `^[a-z0-9][a-z0-9._-]{0,31}$`, unique; the `target` label of the metrics | required |
| `url` | http | `http` or `https`, a host, no fragment, at most 2048 bytes. A target has exactly one of `url` and `file` | |
| `file` | file | Absolute, clean, strictly inside `file_root` | |
| `secret` | http | The HMAC key: 16 to 1024 bytes of printable ASCII, no space at its ends; 32 or more random bytes advised. Write-only | none: unsigned |
| `headers` | http | At most 16, sent with every request. Values write-only | none |
| `events` | both | At most 64: a type (`input.switched`), a family (`stream.*`) or `*`, which leaves out the opt-in `session.*` | every event but the opt-in `session.*` |
| `streams` | both | At most 256 stream names; a name need not exist yet | every stream |
| `timeout_sec` | http | 1 to 60: bounds each attempt whole (connect, TLS, request, response headers, and up to 64 KiB of body, read and discarded) | 10 |
| `batch_max` | http | 1 to 1000 events per request | 100 |
| `batch_wait_ms` | http | 1 to 60000: how long an event that finds the queue empty waits for others to join its request | 1000 |
| `queue` | both | 1 to 100000 events held for the target | 10000 |
| `max_attempts` | both | 1 to 1000 attempts per batch ([Delivery](#delivery)) | 20 |
| `max_bytes` | file | 1 MiB to 1 TiB: the size at which the file rotates | 104857600 (100 MiB) |
| `keep` | file | 1 to 50 rotated files kept | 5 |
| `disabled` | both | Keeps the target in the config with no queue and no metrics | `false` |

There are at most 32 targets. Zero means the default for every number, and
there is no "send at once" value: `batch_max: 1` does that. A key of the
other kind is refused (`applies to http targets only`). Header names follow
an input's rules ([Input options](#input-options)) and also refuse
`Content-Type`, `User-Agent`, `X-Requested-By` and every name starting
`X-OpenStreamer-`, which the server sets itself. Two file targets may not
name one file, nor one the other's rotation name (`<file>.1` to
`<file>.<keep>`). Errors name the target and never quote a secret, a
header value, a URL or a path:
`webhooks.targets[0] (ops).timeout_sec: 61, want 1 to 60`.

The targets are applied live, by every config write and reload. A new
target starts at once. A removed or disabled one drops what it held
(counted `removed`). A changed one keeps its queue: what was queued under
the old settings, the batch in flight included, goes to the new URL or
file, and an attempt in flight is cancelled. `file_root` is different: a
change is written with the config, listed in `restart_required`, and takes
effect only at the next restart. Until then file targets write inside the
root the server started with, and one outside it fails each delivery with
`outside the root in force (webhooks.file_root takes effect at restart)`.
Its events are not kept until the restart: each batch is retried up to
`max_attempts` times, then dropped and counted `attempts` (about 14
minutes for the first batch with the defaults, as for any failing target,
[Delivery](#delivery)). So restart soon after changing `file_root`, or
raise the target's `max_attempts` in the same edit. The root may not
contain or lie inside `server.assets_dir` or a VOD mount, nor contain the
config file or a TLS file, at start and at every apply alike.

#### Events

One event:

```json
{"version":1,"id":"6f1c2a9e04b3d7a1-42","seq":42,"server":"edge-1","type":"input.switched","time":"2026-11-29T10:00:00.123456789Z","stream":"cam1","data":{"from":0,"to":1,"url":"rtsp://cam/main"}}
```

- `version` is 1. Within version 1 fields and events are only added;
  removing or renaming a field, or changing its meaning, makes version 2.
  Ignore fields you do not know.
- `id` is the process's boot ID (16 hex digits, new at every start), a
  `-` and `seq`: unique across restarts. Deduplicate by it.
- `seq` is the server-wide order of the events of one process, and the
  order in which every target receives them. A gap proves a drop only on
  a target that receives every event, that is, one whose `events` filter
  is `["*", "session.*"]` and that has no `streams` list; on any other
  target a gap may be an event it does not receive. It starts again at 1
  after a restart.
- `server` is the host name, left out when it cannot be read, so several
  servers can share one receiver or one file.
- `time` is UTC, RFC 3339 with up to 9 fractional digits (trailing zeros
  are left out, so the number of digits varies).
- `stream` is left out for a server-wide event. A server-wide event passes
  every `streams` filter; use `events` to leave such events out.
- `data` is always an object, `{}` for an event without data. An `error`
  is the text the status shows, for people: it is not part of the
  contract. It is at most 1024 bytes, plus a `…` when it was cut, and the
  transcoder is named in it by its config key, `server.transcoder.binary`,
  never by its path, as in the status. A `url` is shown as the stream status shows it,
  its secrets masked ([Secrets](#secrets)).

An HTTP request's body is a JSON array of one or more events; a file line
is one event. The events:

| Type | `stream` | `data` | When |
|---|---|---|---|
| `server.started` | | `version` | The server started. It is the first event of a process, before any stream's `stream.started` |
| `server.stopping` | | | The server's stop began |
| `config.applied` | | `source` (`api` or `file`), `etag`, `restart_required` (config keys) | The config text in force changed, by the API or a reload; after the streams' `stream.created`, `stream.updated` and `stream.deleted` |
| `config.reload_failed` | | `error` | A reload failed. The error names the config file by role, never by its path |
| `tls.reloaded` | | `not_after`, `names` | A new certificate was taken, by the 30 s poll or a reload |
| `tls.reload_failed` | | `error` | Reading the certificate failed, once per distinct error. The error names `server.tls.cert_file` or `key_file`, never a path |
| `stream.created` | name | `disabled`; for a runtime stream also `runtime: true` and `template` | A stream was created by an edit, or a runtime stream by an auto-publish |
| `stream.updated` | name | `applied`: `outputs`, `live`, `rebuild`, `stopped` or `started` | A stream was edited, with how it was applied |
| `stream.deleted` | name | none for a stream of the config; for a runtime stream `runtime: true` and `reason`: `idle`, `replaced`, `template_removed` or `limit` | A stream was deleted, or a runtime stream ended (not at shutdown) |
| `stream.started` | name | | The stream's supervisor started, once its predecessor stopped |
| `stream.stopped` | name | | The supervisor stopped: deleted, disabled or shutdown. Only after a `stream.started` |
| `stream.failed` | name | `error`, `restarts`, `retry_in_ms` | The stream's pipeline failed, or could not be built; it is rebuilt after `retry_in_ms` |
| `input.active` | name | `input`, `url` | An input became active, other than by a switch |
| `input.switched` | name | `from`, `to`, `url` (of `to`) | The stream switched inputs: exactly when the status counts a switch |
| `input.failed` | name | `input`, `url`, `error`, `active` (it was the active input) | An input failed, for any reason but its end (`io.EOF`) |
| `transcoder.started` | name | `child` (`transcoder` or `thumbnailer`), `pid`, `spawns` | A transcoder or thumbnailer started; `spawns` above 1 is a respawn |
| `transcoder.exited` | name | `child`, `pid`, `error` | A transcoder or thumbnailer exited with an error |
| `push.connected` | name | `push` (the push's ID), `target` | A push target accepted the publish |
| `push.failed` | name | `push`, `target`, `error` | A push failed; it retries after a backoff |
| `session.started` | name | `id`, `direction` (`play` or `publish`), `served`, `output`, `remote`, `secure`, `transport`, `srtp`, `inferred`, `timeshift`, `authorized`, `token_id`, `token_expires_at`, `started_at` | A play or publish session began. Opt-in |
| `session.ended` | name | `session.started`'s, and `reason`, `bytes`, `duration_ms` | A play or publish session ended. Opt-in |
| `recording.started` | name | | The stream's recording began a session: the stream started recording, or a new generation of it did |
| `recording.stopped` | name | `reason`: `dvr_off`, `stream_restarted`, `stream_stopped` or `server_stopped` | The stream's recording ended a session; at a shutdown the reason is `server_stopped` |
| `recording.dropped` | name | `reason`: `queue` or `write` | The recording dropped a segment: once per run of drops, at its first. The cause of a `write` drop is the DVR route's `last_error` |
| `webhook.test` | | `target` (the target's name) | `POST /api/v1/webhooks/{name}/test`, to that target alone |

What the table leaves out:

- `stream.updated` with `stopped` means the stream is disabled now, also
  when it already was; `stream.stopped` follows only when a supervisor
  ran. `started` means it runs now: enabled, or no longer blocked. At
  start, the streams of the file get no `stream.created`: they were loaded,
  not created.
- Per stream, an add, an edit and a delete give `stream.created`,
  `stream.started`, `stream.updated`, `stream.deleted` and
  `stream.stopped`, in that order. `stream.started` is not ordered against
  `stream.deleted`: a stream deleted within microseconds of its creation
  can show `stream.started` and `stream.stopped` after `stream.deleted`.
- A [runtime stream](#runtime-streams) gives `stream.created` (with
  `runtime: true` and its `template`) when a publisher makes it, then its
  supervisor's `stream.started`; when it ends, `stream.deleted` (with
  `runtime: true` and the `reason`) comes before its `stream.stopped`.
  When a configured stream takes its name, the runtime stream's
  `stream.deleted` (`replaced`) comes before the configured stream's
  `stream.created`. A shutdown gives a runtime stream `stream.stopped`
  and no `stream.deleted`, as every stream.
- A looping input says `input.active` once, not at each pass, and so does
  an input that ends and is opened again: its reopening is no event.
- `input.switched` has `from` -1 when the input that was active was removed
  by an edit.
- `push` is the push's ID in the stream status. It is a keyed tag, new at
  every start, so a push's ID changes when the server restarts.
  `push.connected` comes again each time the push publishes again, after a
  failure or when the source's codecs change.
- `transcoder.exited` has `pid` 0 when the child failed to start. `spawns`
  counts within one build of the stream: it starts again at 1 when the
  stream is rebuilt.
- `webhook.test` is outside the order: its `seq` is 0 and its `id` is
  `<boot>-t<n>`.
- `session.started` and `session.ended` are opt-in: a target receives them
  only when its `events` names one of them or `session.*`. `*`, and a
  target without `events`, leave them out, since any viewer can cause them;
  `events: ["*", "session.*"]` is every event. A session's
  `session.ended` never comes before its `session.started`. `remote` is
  `ip:port`, or the IP alone for an HLS or DASH session and for an address
  taken from `X-Forwarded-For`; `token_id` is the token's ID, never the
  token. `reason` is the output's own end reason (for RTMP, RTSP and SRT
  the reasons of `openstreamer_output_sessions_ended_total`, such as
  `left`, `teardown` or `hub_closed`; for HTTP-TS, which has no ended
  counter, `left`, `closed` (the stream stopped), `codec_change`, `error`
  or `context`; and `closed` when the output gave none), or `kicked`,
  `token_expired`, `auth`, `idle` or `shutdown`
  ([what ends a session](#what-ends-a-session)). At most 50
  HLS, DASH and HTTP-TS sessions a second (a burst of 200, shared) get
  their two events; the others get neither, though they are listed and
  counted as any session, and each is counted in
  `openstreamer_sessions_events_suppressed_total`. Those are the outputs a
  client opens a session of with each request, HTTP-TS having no
  connection cap. Sessions of RTMP, RTSP and SRT are not limited: their
  listeners' caps bound them. Nor are publish sessions (`direction:
  publish`), one per stream at most; their `output` is the protocol the
  publisher came on (`rtmp`, `srt` or `rtsp`), and a publisher that ends
  by itself ends with `closed`
  ([Publish sessions](#publish-sessions)).
- When the server stops, every session still open ends: most connection
  sessions with their output's own reason (`hub_closed`, as their streams
  stop), and the rest, every HLS and DASH session among them, with
  `shutdown`. Those `session.ended` share the bus's queue of 4096 events
  with nothing but each other, since `server.stopping` and every
  `stream.stopped` were queued before them: past what the queue takes they
  are dropped and counted in `openstreamer_events_dropped_total`. A restart
  forgets every session; a player that comes back starts a new one.
- Not events: per-frame facts (losses, drops, timestamp breaks), which are
  [metrics](#metrics-and-logs), an input's end and reopening, a refused
  play request and a refused publish (counted in
  `openstreamer_publish_refused_total`). A template's edit is no event of
  its own: `config.applied` covers it, and each stream it reaches has its
  `stream.updated`.

#### v1 event names

v2 uses its own names only; no v1 name is kept as an alias.

| v1 name | v2 |
|---|---|
| `stream.created`, `stream.updated`, `stream.started`, `stream.stopped`, `stream.deleted` | Kept, with v2's meanings above |
| `input.connected` | Renamed `input.active` |
| `input.failover` | Renamed `input.switched` |
| `input.failed` | Kept; published for every failure but an input's end, with `active` |
| `input.reconnecting`, `input.degraded`, `input.recovered` | Dropped: v2 has no fact behind them; `input.failed` and `input.switched` carry them |
| `transcoder.started` | Kept |
| `transcoder.error` | Renamed `transcoder.exited` |
| `transcoder.stopped` | Dropped: a transcoder stops with its stream (`stream.stopped`) |
| `push.active` | Renamed `push.connected` |
| `push.started`, `push.reconnecting` | Dropped: `push.failed` precedes each retry |
| `push.failed` | Kept; published before each retry, not only at a final failure |
| `config.changed` | Renamed `config.applied` |
| `recording.started`, `recording.stopped` | Kept, with v2's meanings above; `recording.stopped` says why |
| `recording.failed` | Replaced by `recording.dropped` and the `last_error` of `GET /api/v1/streams/{name}/dvr` |
| `segment.written`, `dvr.segment_pruned` | Dropped: a written segment and a deleted chunk publish nothing |
| `session.opened`, `session.closed` | Renamed `session.started` and `session.ended`, which are opt-in |
| `watermark.asset_created`, `watermark.asset_deleted` | Dropped: the assets API has no events |
| `hook.created`, `hook.updated`, `hook.deleted` | Dropped: targets are config, and `config.applied` covers their edits |
| `stream.runtime_created`, `stream.runtime_expired` | Renamed `stream.created` and `stream.deleted`, with `runtime: true` (and `reason: idle` for the expiry) |
| `template.created`, `template.updated`, `template.deleted` | Dropped: templates are config, and `config.applied` covers their edits |
| `policy.created`, `policy.updated`, `policy.deleted` | Dropped: v2 has no policy objects |

#### Delivery

An HTTP target gets a `POST` of 1 to `batch_max` events, with
`Content-Type: application/json`, `User-Agent: openstreamer/<version>` and
its `headers`. With a `secret` it also gets:

- `X-OpenStreamer-Timestamp`: the Unix time in seconds;
- `X-OpenStreamer-Signature`: `sha256=` and the hex HMAC-SHA256, under the
  secret, of the timestamp, a `.` and the body.

Every attempt is signed afresh, a retry included. A receiver computes the
HMAC over the raw body as received, compares it in constant time, and
refuses a timestamp more than 5 minutes from its own clock, so that a
recorded request cannot be replayed later:

```python
import hashlib, hmac, time

def verified(secret: bytes, headers, body: bytes) -> bool:
    ts = headers.get("X-OpenStreamer-Timestamp", "")
    sig = headers.get("X-OpenStreamer-Signature", "")
    if not ts.isdigit() or abs(time.time() - int(ts)) > 300:
        return False
    mac = hmac.new(secret, ts.encode() + b"." + body, hashlib.sha256)
    return hmac.compare_digest("sha256=" + mac.hexdigest(), sig)
```

Make the secret 32 or more random bytes, for example
`openssl rand -hex 32`. Use an `https` URL: through a proxy, an `http`
target's headers and signature cross it in clear. There is no client
certificate, no OAuth and no secret rotation: to change a secret, give the
receiver both for a while.

The answer decides:

- **2xx**: delivered.
- **400, 413, 415, 422**: rejected. The receiver refused this content, so
  the batch is dropped at once (`dropped`, reason `rejected`), counted as a
  failed attempt and shown as `last_error`.
- **Anything else** (1xx, 3xx, 401, 403, 404, 408, 429, any other 4xx, 5xx,
  a timeout, a connection error): retried after a backoff of 1 s that
  doubles up to 60 s and goes back to 1 s only after a success or an edit
  of the target (which starts a new worker). 401, 403 and 404 are retried
  because a receiver being redeployed, or rotating a token, answers them
  for a while. `Retry-After` is not honoured, and the
  backoff has no setting.
- A batch gets at most `max_attempts` attempts (20 by default). When the
  last one fails the batch is dropped (`dropped`, reason `attempts`),
  `last_error` keeps the last failure, and the next batch is tried after
  the backoff. With the defaults that is about 14 minutes of backoff,
  plus the timeouts, before a dead receiver's first batch is dropped.
- A retried batch keeps its events: it never grows, so each event has at
  most `max_attempts` attempts in its batch. An edit that lowers
  `batch_max` shrinks the retry, and the events it leaves out start again
  with no attempt.
- The attempts belong to the batch, not to the settings: after an edit
  (a corrected URL, say) the next attempt counts on from where the batch
  was, so a batch that had failed 19 of 20 gets one attempt at the new URL;
  raise `max_attempts` in the same edit to give it more. A batch that has
  already failed the new, lower `max_attempts` is dropped without another
  attempt.

No redirect is followed, not even from `http` to `https` on the same host:
it would carry the headers and the signature to the new place. A 3xx is
retried with `last_error` `redirect not followed (status 301)`: fix the
URL. Proxies come from `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`.
Loopback and private addresses are allowed. A target may point at this
server: `X-Requested-By` is reserved, so its requests can never pass the
API's write check (`/test`, `/reload`), whatever its headers.

**The guarantee.** While the server runs, delivery is **at least once**
for every event that stays in its queue: a request whose answer was lost is
sent again, so deduplicate by `id`. An event is dropped only by an overflow
(the oldest events not in flight go first, so a receiver that comes back
gets the latest state), a rejection, the last attempt, the target's removal
or the stop, each counted by reason. Across a restart delivery is **at
most once**: the queues are in memory, so what is queued at a crash, or
left when the stop's budget ends, is lost. Events reach each target in
`seq` order, and a dead receiver holds up only its own target. Whoever
needs a durable local journal has the file target.

**The stop.** The server publishes `server.stopping`, after which no
runtime stream is made (a publish that comes then is refused, counted
`failed`, and no `stream.created` follows), stops the API and the
streams (each gives its `stream.stopped`), then gives the targets 2 s,
together, to send what they hold. What is left is counted `shutdown`. A
hung receiver holds the stop 2 s longer at most.

#### File targets

A file target appends each event as one JSON line, a batch at a time (up
to 1000 events: one open, one write, one close), so a reader can `tail -f`
it. It writes only inside the `file_root` the server started with:

- The path is checked as written, and then every file operation goes
  through `os.Root` on that root: `..`, and a symbolic link inside the root
  that points out of it, are refused.
- Only a regular file is written. A FIFO, a device or a directory at the
  path fails the delivery, and the open never blocks.
- It never writes the config file, its temporary files or the TLS files:
  after the open, the file is compared with them by identity, so a hard
  link or a symbolic link to one of them is refused too. The assets
  directory and the VOD mounts cannot lie inside the root (see above); a
  hard link to an asset is not detected.
- Missing directories under the root are created (mode 0750) and the file
  is made 0640, both less the umask.
- A cut last line (a full disk, a crash) is ended before the next batch,
  which is written whole: lines before the cut may then appear twice.
  There is no `fsync`, so a crash loses what the kernel had not written.

Before a write that would take the file past `max_bytes`, it is rotated:
`<file>.<keep>` is removed, each `<file>.<n>` becomes `<file>.<n+1>`, and
`<file>` becomes `<file>.1`. A batch larger than `max_bytes` is written
whole into the new file. The file is opened again for every batch, so
logrotate or a script may move it away instead, with no signal and no
`copytruncate`: the next batch makes a new file. Give `max_bytes` a value
logrotate never lets the file reach then, since both use the names
`<file>.1`, `<file>.2`, ….

Use one file per target, written by one server. Rotating a file another
process writes is not supported, and two writers of one file can leave an
empty line between two events (lines are never cut or interleaved). The
config check compares paths as written, so a symbolic link to a directory
inside the root can make two targets write one file.

A file target is shown by its path inside the root (`events.jsonl`), in
the status, the logs and every error: never by a host path. One outside
the root in force is shown by its file name alone.

#### Status and metrics

`GET /api/v1/webhooks` (viewer or editor) shows the targets in config order,
disabled ones included with zero counts, and the bus's own counters:

```json
{"targets":[{"name":"ops","kind":"http","target":"https://hooks.example.com","disabled":false,"queued":0,"delivered":120,"failures":2,"dropped":0,"last_error":"status 503","last_error_at":"2026-11-29T10:00:00Z","last_delivered_at":"2026-11-29T10:00:05Z"}],"events":{"published":131,"dropped":0}}
```

`target` is an HTTP target's origin (`scheme://host[:port]`) and never its
path or query, which often hold the receiver's secret; the same goes for
the logs and every error. `failures` counts failed attempts, `dropped` the
events given up.

`POST /api/v1/webhooks/{name}/test` (editor, with `X-Requested-By`) queues
one `webhook.test` event to that target, whatever its filters, and answers
202 with the event's `id`. An unknown or disabled target is 404
`not_found`; a full queue whose every event is in flight is 503: try
again. Each call counts one `webhook.test` in
`openstreamer_events_published_total` and the bus's `published`, also one
answered 404.
There are no routes that create or delete targets: edit the config.

The metrics, on `/metrics`:

- `openstreamer_events_published_total{type}`: events published, one series
  per type;
- `openstreamer_events_dropped_total`: events dropped before any target
  saw them: the server's own queue of 4096 events was full, the server was
  stopping, the stream's name was not valid, the event did not encode, or
  it had no declared type (a programming error);
- `openstreamer_webhook_delivered_total{target}`: events delivered;
- `openstreamer_webhook_failures_total{target,reason}`: failed attempts;
  `reason` is `timeout`, `transport`, `status_4xx`, `status_5xx`,
  `status_other` or `file`;
- `openstreamer_webhook_dropped_total{target,reason}`: events given up;
  `reason` is `overflow`, `rejected`, `removed`, `shutdown` or `attempts`;
- `openstreamer_webhook_queued{target}`: events queued, the batch in flight
  included.

A disabled target has no series; an enabled one has every reason, at 0
too. The log has `webhook: target failing` (with `target`, `origin`,
`reason` and `error`) when a target starts failing, `webhook: target
recovered` at its next success, and `webhook: events dropped` at most once
every 10 s per target. For a file target, `origin` is its path inside the
root.

### Running it as a service

Run `openstreamer` under a service manager that restarts it (systemd with
`Restart=always`, a container with a restart policy). There is no per-stream
panic recovery: a panic in one stream's code ends the whole process, and the
restart brings every stream back from the config file. SIGTERM stops it in
order; a second SIGTERM, or the manager's kill after its timeout, ends it at
once.

### Playing a stream

With the example config's listeners, stream `cam1` plays at:

| Output | URL |
|---|---|
| HLS (TS) | `http://host:8080/live/cam1/hls/index.m3u8` |
| HLS (fMP4) | `http://host:8080/live/cam1/cmaf/master.m3u8` |
| DASH | `http://host:8080/live/cam1/cmaf/index.mpd` |
| HTTP-TS | `http://host:8080/live/cam1/stream.ts` |
| RTMP | `rtmp://host:19350/live/cam1` |
| RTSP | `rtsp://host:5554/live/cam1` |
| SRT | `srt://host:9999?streamid=live/cam1` |

A stream with a ladder is served as `cam1` (the ABR presentation over HLS and
DASH, the first rendition elsewhere), and each rendition also as
`cam1_<label>`. The thumbnail is an operator preview behind the API:
`/api/v1/streams/cam1/thumbnail.jpg`. Playback needs no credentials, unless
the stream has `outputs.play_auth`: then each URL carries a play token
([Play sessions and tokens](#play-sessions-and-tokens)). A stream with
`dvr.retention_hours` also plays, delayed or as a range, under
`/dvr/cam1/` ([DVR and timeshift](#dvr-and-timeshift)). With TLS
listeners the same paths play over `https://`, `rtmps://` and `rtsps://`
([TLS](#tls)); SRT has no TLS, but a stream's SRT output can require a
passphrase, and is then encrypted ([The SRT passphrase](#the-srt-passphrase)).
A [runtime stream](#runtime-streams) plays at the same URLs under its
name: `cams-cam1` at `http://host:8080/live/cams-cam1/hls/index.m3u8`,
`rtmp://host:19350/live/cams-cam1` and so on.

`audio_language` declares the language of a stream's audio. It is a BCP 47
tag such as `vi` or `en-US` (a primary subtag of 2 or 3 letters, then
subtags of 1 to 8 letters or digits, 35 bytes at most), checked for its
form only and written as given. It appears as `LANGUAGE` in the HLS masters
(`cmaf/master.m3u8`, and the `<name>/hls/index.m3u8` of a stream with a
ladder, whose per-rendition `<name>_<label>/hls/index.m3u8` are media
playlists and carry none, though their CMAF master and MPD do) and as
`lang` in the DASH MPD. HLS (TS) of a stream without a ladder is a single
media playlist with no master, so it carries no language. A stream whose
`layout` has no audio refuses the field. Changing it is a `live` edit: the
next master or MPD a player fetches has the new value.

### The SRT passphrase

`outputs.srt_passphrase` makes a stream's SRT output encrypted: a player must
give the passphrase, and it covers every name the stream is served under, its
renditions included. It needs `srt: true` and is 10 to 79 characters, each one
of `A-Z a-z 0-9 . _ ~ -`: players pass it in a URL, and ffmpeg mangles `+`,
`&` and `#` there. In the YAML file, quote a value with a leading zero or a
dot (`"0123456789"`, `"1234567890.5"`), which YAML reads as a number
otherwise; quoting is always safe. The key length (16, 24 or 32 bytes) is
the player's choice.

```yaml
    outputs:
      srt: true
      srt_passphrase: "replace-with-a-long-passphrase"
```

Players:

| Player | How |
|---|---|
| ffmpeg, ffplay | `ffplay 'srt://host:9999?streamid=live/cam1&passphrase=replace-with-a-long-passphrase'` (add `-pbkeylen 32` for AES-256) |
| GStreamer | `gst-launch-1.0 srtsrc uri='srt://host:9999?streamid=live/cam1' passphrase=replace-with-a-long-passphrase ! tsdemux ! …` |
| VLC 3 | `vlc --passphrase=replace-with-a-long-passphrase 'srt://host:9999?streamid=live/cam1'` (VLC 3's option is `--passphrase`, not `--srt-passphrase`) |

A player without the passphrase is refused, and libsrt tells it "Password
required or unexpected" (`ERROR:UNSECURE`); one with a wrong passphrase hears
"Incorrect passphrase" (`ERROR:BADSECRET`). Both count in
`openstreamer_output_rejected_total{output="srt",reason="secret"}`. An address
that sends 5 wrong passphrases inside 10 s has its encrypted requests refused
unchecked until 10 s after its first failure
(`openstreamer_output_rejected_total{output="srt",reason="limited"}`); players
behind one NAT share that limit. A stream without a passphrase refuses an
encrypted request, as before. Setting, changing or removing the passphrase is
an `outputs` edit: the stream's SRT players are disconnected and must
reconnect with the new one, and nothing else is touched.

On a stream with `outputs.play_auth` the [play token](#play-tokens) is
checked first, before the passphrase, so a player without a token is
refused with `REJX_UNAUTHORIZED` whatever passphrase it gives. An encrypted
request without a token still learns whether the stream has a passphrase:
a stream without one refuses it as above, one with a passphrase refuses it
as unauthorized. A stream that is not live is refused as an unknown
resource (`REJ_RESOURCE`) before the token is checked, so a caller without
a token learns whether a protected stream is live.

### Play sessions and tokens

Every viewer of every output is a play session: one per connection on
HTTP-TS, RTMP(S), RTSP(S) and SRT, and one per viewer, inferred from its
requests, on HLS and DASH. Every publisher that pushes to the server is a
publish session ([Publish sessions](#publish-sessions)). The API lists the
sessions and can end one, each stream's status counts its viewers, and a
stream may require a signed, expiring play token on every output. Sessions
live in memory only: a restart forgets them.

#### Sessions

| Route | Role | |
|---|---|---|
| `GET /api/v1/sessions` | viewer | `{"sessions":[…],"total":N}`, ordered by `started_at` then `id`. The query takes `stream` (a stream name, matched exactly), `output` (`hls`, `dash`, `httpts`, `rtmp`, `rtsp` or `srt`), `direction` (`play` or `publish`) and `limit` (1 to 10000, default 1000), each once; `total` counts every match, beyond the limit too. Any other key, a repeated key, a `stream` that is no stream name, another output or direction, or a bad limit is 400 |
| `GET /api/v1/sessions/{id}` | viewer | one record, or 404 |
| `DELETE /api/v1/sessions/{id}` | editor | kicks the session (below): 204, or 404 for an ID that is no live session |
| `POST /api/v1/streams/{name}/token` | editor, `token` | mints a play token ([Play tokens](#play-tokens)), or, for an editor, a publish token ([Publish tokens](#publish-tokens)) |

A record:

```json
{"id":"5f0c0e1d9a7b4c3e8f2a6b1d0c9e8f7a","direction":"play","stream":"cam1","served":"cam1_720","output":"rtsp","remote":"192.0.2.10:51234","secure":false,"transport":"tcp","authorized":true,"token_id":"viewer-7","token_expires_at":"2026-11-30T14:00:00Z","started_at":"2026-11-30T10:00:00Z","last_seen_at":"2026-11-30T10:05:12Z","bytes":48211904}
```

- `direction` is `play`, or `publish` for a publisher.
- `served` is the name played: each rendition of a ladder (`cam1_720`) is
  served under its own name, and `stream` is the stream's.
- `remote` is `ip:port`, or the IP alone for an HLS or DASH session and for
  an address taken from `X-Forwarded-For` ([`trusted_proxies`](#the-sessions-section)).
  A viewer-role user sees it.
- `secure` is true over HTTPS, RTMPS and RTSPS, and for SRT when the stream
  has a passphrase. It describes the hop the server sees: a viewer behind a
  proxy that terminates TLS shows `false`.
- `transport` (`tcp` or `udp`) and `srtp` are RTSP's; `inferred` is true
  for HLS and DASH; `timeshift` marks a DVR viewer.
- `authorized` is true when the session holds a token that verified,
  whether or not the stream requires one; `token_id` and
  `token_expires_at` are that token's ID and expiry.
- `last_seen_at` has a resolution of 1 s. `bytes` is what the output wrote
  to the viewer: response bodies (HLS, DASH, HTTP-TS), FLV tag payloads
  (RTMP), RTP packets (RTSP, without SRTP's tag) and TS (SRT); for a
  publisher, what it sent, counted the same way as its packets are read
  (RTCP included over RTSP), and `last_seen_at` is when its last one came.

A record never holds a token, a query, a URL, a User-Agent, a Referer, an
SDP, a key or a header. `GET /api/v1/streams/cam1/status` has `sessions`,
the live play sessions of each output that is on (publishers are not
counted there), zeros included
(`{"hls":3,"dash":0,"httpts":1,"rtmp":0,"rtsp":2,"srt":0}`), and `{}` for a
stopped stream. At most 100 000 sessions are recorded: past that an HLS or
DASH viewer is served without a record
(`openstreamer_sessions_untracked_total`), while a connection is always
recorded: the RTMP, RTSP and SRT listeners' own caps bound those. HTTP-TS
is the exception: the media listener has no connection cap, so its
sessions are bounded only by what the host accepts.

**HLS and DASH sessions are inferred.** No connection lasts as long as an
HLS or DASH viewing, so a session is the requests of one viewer: the served
name, the output, the client address, the `User-Agent` and the token (its
expiry and ID, when one verified). A `GET` of a playlist or a manifest
opens it (`.m3u8` is `hls`, `.mpd` is `dash`), and every later request of
the same viewer adds its bytes; a segment request never opens one, and
`HEAD` and `OPTIONS` open none and count nothing. A file under `cmaf/`,
which HLS (fMP4) and DASH both read, counts for whichever of the viewer's
two sessions was seen last; a segment with neither is served and counted in
`openstreamer_sessions_unattributed_requests_total`. The session ends when
the viewer asked for nothing for `idle_timeout_sec`. That is the limit of
inference: two viewers behind one NAT with the same player and no token, or
the same token, are one session; `cam1` and `cam1_720` are two; and the
`User-Agent` and the token are never stored, only a hash of them. **Without
`trusted_proxies`, every viewer behind a reverse proxy or a CDN has the
proxy's address**: HLS and DASH viewers with the same player are one
session, and counts and kicks are per proxy, not per viewer.

**Kick.** `DELETE /api/v1/sessions/{id}` ends the session at once (reason
`kicked`) and holds the viewer for 60 s on that output: the stream, the
output, the client address (an IPv6 address by its /64) and the token's
expiry and ID. A held viewer's requests are refused, so a player's
automatic reconnect does not undo the kick. The hold has no `User-Agent`
and no port in it: every player of that stream and output at that address
with the same token (or with none, when the kicked session had none) is
refused for those 60 s, and behind a proxy without `trusted_proxies` that
is every such viewer behind the proxy. A connection is closed within 2 s,
or, when its player has stopped reading, by its output's write timeout
(10 s) at the latest; an HLS or DASH viewer's next request is 403.
On the `cmaf/` files both outputs share, a viewer held on one output is
refused unless it has a live session on the other. At most 4096 viewers are
held; past that the oldest hold is dropped. A kick does not revoke a token:
after 60 s, from another address or on another output, the token plays
again. On a stream without `play_auth`, a kicked viewer that held a token
also plays again at once by dropping `?token=` from its URL: the token is
part of the hold, and a request without one is another viewer (a player's
own reconnect keeps its URL, and is refused). To revoke every token at
once, replace `token_secret`.

#### What ends a session

- **The output**, with its own reason: the player left, a write missed its
  deadline, the stream stopped (`hub_closed`; `closed` for HTTP-TS), and so on, as counted in
  `openstreamer_output_sessions_ended_total` for RTMP, RTSP and SRT
  (HTTP-TS's reasons are in its `session.ended` only).
- **`idle`**: an HLS or DASH viewer that asked for nothing for
  `idle_timeout_sec`.
- **`kicked`**: `DELETE /api/v1/sessions/{id}`.
- **`token_expired`**: the session's token expired. **A token's expiry ends
  the viewing on every output, so a token must outlive the viewing.** The
  record ends within 2 s of the expiry, with `token_expired`, and a
  connection (HTTP-TS, RTMP, RTSP, SRT) is closed within 2 s of it. On a
  stream with `play_auth` an HLS or DASH viewer's next request with the
  expired token is 403, and so is a reconnect. On a stream without
  `play_auth` an expired token is ignored like any token that does not
  verify: the next request is served (200) and opens a new session with
  no token, and a reconnect plays without one. This differs from v1, which
  checked a token when the viewing started only.
- **`auth`**: the stream has `play_auth` and the session holds no token
  that verified, or holds one signed with a secret that is no longer the one
  in force: `play_auth` was turned on, or `token_secret` was replaced.
- **`shutdown`**: the server stopped.

The service checks expiry, `auth` and idleness every second. While a
stream is being rebuilt (after an edit or a failure) it checks neither
expiry nor `auth` for it and ends only its idle HLS and DASH sessions, so a
rebuild keeps the viewers that keep polling. A connection that the service
ends (kicked, expired, `auth`) is counted `revoked` in
`openstreamer_output_sessions_ended_total` of `rtmp`, `rtsp` and `srt`,
and every such end in `openstreamer_sessions_revoked_total{output,reason}`.

#### The sessions section

```yaml
sessions:
  token_secret: "replace-with-the-output-of-openssl-rand-hex-32"
  idle_timeout_sec: 30
  trusted_proxies: ["10.0.0.0/8", "::1/128"]
  max_token_ttl_sec: 86400
```

| Key | Range | Default | |
|---|---|---|---|
| `token_secret` | empty, or 16 to 256 bytes of printable ASCII without the space (0x21 to 0x7E) | empty: no token verifies, and no stream may have `play_auth` | The HMAC key play tokens are signed with. Write-only ([Secrets](#secrets)); `openssl rand -hex 32` makes one. A value that starts with `replace-with` (any case), as the placeholder above and the example config's do, is refused: a published key would let anyone mint |
| `idle_timeout_sec` | 5 to 3600; 0 is the default | 30 | How long an HLS or DASH viewer may ask for nothing before its session ends |
| `trusted_proxies` | at most 64 CIDRs | none | The reverse proxies whose `X-Forwarded-For` names the client on HLS, DASH and HTTP-TS |
| `max_token_ttl_sec` | 1 to 86400; 0 is the default | 86400 | The longest token the API mints |

The section is applied without a restart. A new `token_secret` makes every
token signed with the old one invalid at once: on a stream with
`play_auth`, every session of such a token ends within 2 s with `auth`,
and the old tokens are refused from then on. A config that removes the
secret while a stream has `play_auth` is refused (422,
`outputs.play_auth: needs sessions.token_secret`); at the start such a
stream is skipped and reported in `load_errors`. A shorter
`idle_timeout_sec` applies at the next check.

**`trusted_proxies`.** Empty, the default, reads no header: anyone can send
`X-Forwarded-For`, so it is ignored. When the peer (the TCP connection's
address) is inside an entry, the client is the right-most address of the
request's `X-Forwarded-For` (every line of it, in order) that is not itself
inside an entry; when every address is trusted, or that right-most
untrusted entry is no IP, the peer's own address stands. An entry is a CIDR
(`10.0.0.0/8`, `::1/128`); a bare address, a host name, an IPv4-mapped
prefix, a prefix with bits set past its length and a repeat are refused.
**List only your own proxies, as narrowly as you can: a client that
connects from inside an entry chooses its own address by sending the
header.** A wrong entry or a too-wide one (`0.0.0.0/0` or `::/0` above
all) lets every client choose the address it is counted, kicked and held
under, and so walk out of a kick's hold. The address applies to HLS, DASH
and HTTP-TS; RTMP, RTSP and SRT always use the peer's, and the API's login
limits never read the header.

#### Play tokens

`outputs.play_auth: true` makes a stream refuse, on every output and under
every name it is served as (its renditions included), a viewer without a
valid play token. It needs `sessions.token_secret`. It does not cover a
`copy://` input of another stream, the stream's pushes, or the API's
thumbnail. Editing it is an `outputs` edit, applied in place: turning it on
ends, within 2 s and with `auth`, every session that holds no token that
verified, and keeps every session that holds a good one, with the same
session ID. So hand out tokens first and turn `play_auth` on second. On a
stream without `play_auth` a token is neither required nor checked for
admission; one that verifies is still held by the session (`authorized`,
`token_id`, its expiry ends the session, and HLS playlists and DASH
manifests are rewritten to carry it, so the viewer keeps its session when
`play_auth` is turned on), and one that does not verify is ignored.

**The format.** A token is `<exp>.<sig>`, or `<exp>.<id>.<sig>` with an ID:

- `exp`: the expiry in Unix seconds. The token is valid while the server's
  clock is before it; there is no clock-skew allowance, so keep the
  clocks of the server and of whatever mints in sync.
- `id`, optional: 1 to 64 of `A-Z a-z 0-9 _ -`, the operator's label of
  the viewer, shown as the session's `token_id`. It is the only part of a
  token that is ever shown.
- `sig`: the unpadded base64url of HMAC-SHA-256 with `token_secret` as the
  key, over `openstreamer-token-v1`, the action (`play`), the stream's name,
  `exp` and `id` (empty without one), each followed by a newline but the
  last.

The stream's name is inside the signature, so a token of `cam1` plays every
name `cam1` is served as (`cam1`, `cam1_720`) and no other stream. A token
is at most 121 bytes of `A-Z a-z 0-9 . _ -`, so it needs no escaping in a
URL, an RTMP play path or an SRT stream ID.

**Minting.** Three ways give the same token:

- On the server's host, from the config file (any stream name, in the
  config or not; it reads the secret from the file and needs no running
  server):

  ```sh
  bin/openstreamer sign-token -config /srv/openstreamer/openstreamer.yaml -stream cam1 -ttl 4h -id viewer-7
  ```

  It prints the token. `-id` is optional; `-action publish` signs a
  [publish token](#publish-tokens).
- Through the API, as an editor or a `token` user:

  ```sh
  curl -u minter -X POST http://127.0.0.1:8081/api/v1/streams/cam1/token \
    -H 'X-Requested-By: curl' -H 'Content-Type: application/json' \
    -d '{"ttl_sec":14400,"id":"viewer-7"}'
  ```

  It answers 200 `{"token":"…","expires_at":"…"}` with
  `Cache-Control: no-store`; this answer is the only place a token is ever
  written, and the request's log line has the route's pattern, not the
  token. The body is optional: `ttl_sec` is 1 to `max_token_ttl_sec`, and
  absent or 0 it is one hour (or `max_token_ttl_sec`, when that is
  shorter); the expiry is rounded up to the second; `action` is `play`
  (the default) or `publish` (an editor's only:
  [Publish tokens](#publish-tokens)). The stream need not have
  `play_auth`. A play token is minted for a stream of the config, a
  [runtime stream](#runtime-streams), or a name a template's prefix can
  make (`cams-cam1` under the prefix `cams`), which need not exist yet. It
  answers 403 for a stream outside the user's `streams`, whether or not it
  exists, 404 for any other name, 409 `no_token_secret` without a secret,
  and 400 for a bad body, a `ttl_sec` over the maximum, an `action` that
  is neither or a bad `id`. A viewer cannot mint.
- Without the server, with `openssl`:

  ```sh
  SECRET='replace-with-the-token-secret'   # sessions.token_secret
  stream=cam1 id=viewer-7 exp=$(( $(date +%s) + 4*3600 ))
  sig=$(printf 'openstreamer-token-v1\nplay\n%s\n%s\n%s' "$stream" "$exp" "$id" |
    openssl dgst -sha256 -hmac "$SECRET" -binary | openssl base64 -A | tr '+/' '-_' | tr -d '=')
  echo "$exp.${id:+$id.}$sig"
  ```

  With `id=` empty it prints `<exp>.<sig>`. `-hmac` puts the secret on
  `openssl`'s command line, where other users of the host can see it in
  the process list: on a shared host use `sign-token` or the API.

**The `token` role.** A backend that hands tokens to viewers should hold a
user of its own with `role: token`, limited to its streams, not an
editor's password:

```yaml
users:
  - name: minter
    role: token
    streams: [cam1, cam2]
    password: "REPLACE-WITH-OUTPUT-OF-openstreamer-hash-password"
```

Without `streams`, or with `streams:` and no value (null), a user may mint
for every stream; `streams: []` is refused. It can mint play tokens for `cam1` and
`cam2` and do nothing else (a publish token is 403): every other route
but its own `GET /api/v1/me`, the viewer's reads, `/metrics` and the
OpenAPI document included, is 403.
Its logins go through the same limits as every user's.
`sessions.max_token_ttl_sec` caps every mint, its own included. Mints are
counted per user in `openstreamer_tokens_minted_total{user}`; past 256 user
names the rest count under `user="other"`, which a config user literally
named `other` shares.

**The token on each output.** It is the query key `token` (the first one)
of the URL the player opens, and nowhere else: not a header, a cookie or a
path segment.

| Output | URL |
|---|---|
| HLS | `http://host:8080/live/cam1/hls/index.m3u8?token=T` (and `cmaf/master.m3u8?token=T`) |
| DASH | `http://host:8080/live/cam1/cmaf/index.mpd?token=T` |
| HTTP-TS | `http://host:8080/live/cam1/stream.ts?token=T` |
| RTMP | `rtmp://host:19350/live/cam1?token=T` |
| RTSP | `rtsp://host:5554/live/cam1?token=T` |
| SRT | `srt://host:9999?streamid=live/cam1?token=T`, or the access-control form `srt://host:9999?streamid=#!::r=live/cam1?token=T,m=request` |

- **HLS and DASH.** The player needs the token on the first URL only: for a
  request that carries a token that verifies, the server rewrites each
  playlist and manifest it serves so that every URI in it carries the same
  `token=`. A rewritten answer is served whole (a `Range` is ignored), with
  `Cache-Control: no-store` and `Referrer-Policy: no-referrer`; a CDN in
  front must pass the query through and keep it in its cache key. A
  playlist or manifest the server cannot serve safely with the token is
  answered 500 rather than served without it, and logged at error level
  at most once every 10 s (`server: sessions: a protected playlist could
  not be served with its token and was answered 500`, with `reason`:
  `size` for one over 4 MiB, `content` for one holding a URI the rewrite
  does not reach, which nothing the server writes today has, and
  `deadline` when no write deadline could be set for the answer). A stream
  without `play_auth`, played without a token, is served byte for byte as
  before.
- **RTMP.** The query may also be on the app (`rtmp://host:19350/live?token=T/cam1`,
  or ffmpeg's `-rtmp_app 'live?token=T'`).
- **RTSP.** The token is checked at `DESCRIBE`, before any SDP (and so any
  SRTP key) is sent, and again at the first `SETUP`. ffmpeg and GStreamer
  send `SETUP` without the query; it is taken from the connection's last
  `DESCRIBE` of the same path. A player that sends `SETUP` without a
  `DESCRIBE` must put the token on the `SETUP` URL. The server's
  `Content-Base` and `RTP-Info` never echo the query.
- **SRT.** The resource of the stream ID ends at its first `?`. Write the
  access-control form's `#` literally and quote the URL in a shell (a
  player's URL; an `srt://` input or push URL of the config that holds a
  literal `#` is refused, `write it as %23`, since the URL would end its
  stream ID there):
  ffmpeg 6.1 sends `%23` undecoded, and that stream ID names no stream
  (ffmpeg 8 decodes it). GStreamer's `srtsrc` takes the stream ID as its
  `streamid` property and VLC 3 as `--streamid=…`. With a passphrase:
  `srt://host:9999?streamid=live/cam1?token=T&passphrase=…`.

**A refusal** says nothing of why:

| Output | Refusal |
|---|---|
| HLS, DASH, HTTP-TS | `403` with the body `forbidden`, `Cache-Control: no-store` and `Access-Control-Allow-Origin: *`, so a browser player on another origin can read the status |
| RTSP | `403 Forbidden`, at `DESCRIBE` or at the first `SETUP` |
| RTMP | `NetStream.Play.StreamNotFound`, as for an unknown stream |
| SRT | rejected with `REJX_UNAUTHORIZED` (1401; libsrt prints `ERROR:UNKNOWN`) |

Each refusal counts once in `openstreamer_play_refused_total{output,reason}`:
`missing` (no token), `invalid` (malformed, of another stream, a publish
token, signed with another secret, or no secret configured), `expired`, or
`held` (a kicked viewer). Nothing is logged per refusal. A name no stream
serves is answered as unknown, as before, and not counted, so a 403 tells
that the stream exists. Not every player stops at a refusal: VLC exits with
status 0 after a 403 (its log says why); VLC and GStreamer's `srtsrc`
reconnect about 85 times a second after an SRT rejection until they are
stopped, and ffmpeg's DASH reader retries the manifest and the segments
with no pause (about 3000 requests a second) after a 403 that comes mid-play,
on an expiry or a kick. Each attempt is a refusal, so one such player can
make `openstreamer_play_refused_total` climb fast; there is no limiter.

#### Session metrics

- `openstreamer_stream_sessions{stream,output}`: the live sessions of every
  enabled stream, for each of its outputs that is on; the status's
  `sessions`.
- `openstreamer_output_sessions{output}` and
  `openstreamer_output_sessions_started_total{output}` now cover `hls`,
  `dash` and `httpts` too; `openstreamer_output_sessions_ended_total` has
  `reason="revoked"` for `rtmp`, `rtsp` and `srt`.
- `openstreamer_play_refused_total{output,reason}`: refused play requests.
  A refused SRT caller is counted here, not in
  `openstreamer_output_rejected_total`.
- `openstreamer_sessions_revoked_total{output,reason}`: sessions the
  service ended, `reason` `kicked`, `token_expired` or `auth`.
- `openstreamer_sessions_unattributed_requests_total`: HLS and DASH segment
  requests served without a session of their viewer.
- `openstreamer_sessions_untracked_total`: HLS and DASH sessions served
  without a record, past 100 000.
- `openstreamer_sessions_events_suppressed_total`: HLS, DASH and HTTP-TS
  sessions whose `session.started` and `session.ended` the rate limit left out
  ([Events](#events)).
- `openstreamer_tokens_minted_total{user}`: play and publish tokens
  minted through the API.

Publishers have series of their own ([Publish metrics](#publish-metrics)).
No label holds a session ID, an address or a token ID.

### DVR and timeshift

A stream with `dvr.retention_hours` records its live CMAF output, the fMP4
parts that its HLS (fMP4) and DASH outputs serve, byte for byte, to disk.
It plays the recording back over HLS (fMP4) and DASH on the media listener
under `/dvr/<stream>/`, in three ways: a delayed live edge, a rolling window
up to 2 h deep, and a closed range of up to 6 h. HLS (TS) is not recorded
and has no timeshift. A stream with a ladder records its ABR presentation:
every rung and the audio. The rendition names `<name>_<label>` are not
recorded, and `/dvr/<name>_<label>/` is a 404.

#### Turning it on

Two blocks: the server's directory, and each stream's retention.

```yaml
dvr:
  dir: /var/lib/openstreamer/dvr

streams:
  - name: cam1
    inputs:
      - url: rtsp://camera.example/stream1
    dvr:
      retention_hours: 24     # 1 to 8760 (365 days); 0 or absent: no DVR
      max_size_mb: 20480      # optional: 0 (no cap) or 100 to 104857600
    outputs:
      hls: true
      dash: true
```

- `dvr.dir` is absolute and clean (no `.`, `..`, empty segment or trailing
  `/`). It is not `/` and holds no control character. The server creates
  it (mode 0750) at start, and a directory that cannot be created or
  written fails the start. Without the key, or with `""`, DVR is off.
- `dvr.dir` may neither hold nor lie inside another path of the config: a
  VOD mount, `webhooks.file_root`, `server.assets_dir`, the config file or
  a TLS file. Such a config is refused with the keys and never the paths:
  `dvr.dir and vod[0].path: one contains the other (move one directory out of the other)`.
- A change of `dvr.dir` needs a restart: it is reported as
  `restart_required`, and until then the server records into the
  directory it started with. Never point two servers at one `dvr.dir`:
  nothing locks it.
- `retention_hours` absent or 0 means no DVR for the stream. Above 0 the
  stream records while it runs, and its recordings are kept for that many
  hours. There is no `enabled` flag, no server-wide default and no "keep
  forever".
- `max_size_mb` caps the recording's size on disk, and needs
  `retention_hours`. Retention deletes the oldest media at whichever limit
  is reached first.
- v1's `retention_sec` is gone, and so is its `0`, which meant "forever".
  v2 counts in hours and has no value for forever.
- A stream with `retention_hours` on a server without `dvr.dir` runs and
  records nothing. Its `last_error` is `dvr: the server runs without dvr.dir`.
  One config `PUT` can add `dvr.dir` and the streams' `dvr` blocks, and the
  restart then starts recording.
- A change of a stream's `dvr` is a `live` edit: no output session ends.
  Turning DVR on starts recording at the next segment. A change of the
  hours or of the cap reaches the recording at the next sweep.

A stream that records with both `hls` and `dash` off records, but serves
nothing, under `/live/` or under `/dvr/`, until one of the two is turned on.
Its packagers run all the same, for the recording. With a ladder that means
every rendition's packager, `<name>_<label>` included, although only the
presentation is recorded.

#### The archive outlives the setting

Turning DVR off (`retention_hours: 0`, or no `dvr` block) stops recording
and playback at once, and deletes nothing. The archive on disk ages out by
the hours it was recorded under, which each recording keeps beside its
media. So does the archive of a stream that was removed, renamed, or left
out at start for an error in its entry. There is no route that deletes a
recording. To free the disk sooner while the stream records, lower its
`retention_hours`: the next sweep, within 10 s, ages the archive by the new
number. A lower number reaches only a stream whose entry has a `dvr`
block, running or not (a stopped or disabled stream's archive ages by it
too): setting it on a stream whose DVR is off turns recording back on, and
an archive whose stream was removed takes no new number at all. For those, stop the server
and remove `<dvr.dir>/<stream>/`.

A stream created again under an old name continues the old archive: its
recording starts a new session in the same directory, and a range from
before that moment plays the old stream's media. Wait for it to age out,
or remove the directory with the server stopped, if the old media must not
be served. A directory in `dvr.dir` whose name is no stream name is
ignored, with one warning at start, and never deleted.

#### Playing it back

With the example config's HTTP listener, `cam1`'s recording plays at:

| What | URL |
|---|---|
| Rolling, the last 30 min up to now (HLS) | `http://host:8080/dvr/cam1/index.m3u8` |
| Rolling (DASH) | `http://host:8080/dvr/cam1/index.mpd` |
| Delayed: live as it was 30 min ago | `http://host:8080/dvr/cam1/index.m3u8?delay=1800` |
| A deep window: the last 2 h | `http://host:8080/dvr/cam1/index.m3u8?window=7200` |
| A range: 10 min from 2026-12-01 10:00:00 UTC | `http://host:8080/dvr/cam1/index.m3u8?from=1796119200&dur=600` |
| The same range (DASH) | `http://host:8080/dvr/cam1/index.mpd?from=1796119200&dur=600` |

The query takes whole seconds, written as plain digits (no sign, no
leading zero):

- Rolling (no `from`): `delay`, 0 (the default) to 31536000, puts the
  edge at now minus `delay`; `window`, 1 to 7200 (default 1800), is how
  far back from the edge the playlist reaches. The playlist has no
  `EXT-X-PLAYLIST-TYPE` and no `EXT-X-ENDLIST`, and the MPD is `dynamic`.
- Range: `from`, a Unix time from 0 to 253402300799, and `dur`, 1 to 21600.
  The playlist is `EXT-X-PLAYLIST-TYPE:VOD` with `EXT-X-ENDLIST`, the MPD is
  `static`, and the same URL reads the same until retention reaches it.
- `from` with `delay` or `window`, `dur` without `from`, one of the four
  keys given twice or a value out of its range is a 400 with a one-line
  reason. Any other key is ignored, so `token` passes through.
- A range whose end has not been recorded yet (no `dur`, or `from + dur`
  after the newest recorded media) is a `302` to the same path with `dur`
  set to the whole seconds that are recorded, at most 21600. The
  `Location` keeps every other key of the query, in order, and replaces or
  appends only `from` and `dur`. With under 1 s recorded after `from` the
  range is a 404.
- A request that lists nothing (a window or a range where nothing was
  recorded, a `delay` reaching before the oldest media) is a 404. A request
  that comes while the recording is still being opened after a start, and
  whose client gives up first, is a 503. So is a playlist or MPD that is
  not kept and waits, until its client gives up, for one of the four
  builds the server runs at once (`Retry-After: 1`).

A range lists the segments that overlap it: the first is the one whose end
is after `from`, and the last the first one whose end is at or after
`from + dur`, when it starts before `from + dur`. So a range may begin and
end up to one segment outside its bounds, and a range that ends inside a
hole ends before the hole.

The files under `/dvr/<stream>/`: the master `index.m3u8`, the media
playlists `v0.m3u8`, `v1.m3u8`, … and `a0.m3u8`, the MPD `index.mpd`, and
the segments `init-<track>-<period>.mp4` and `<track>-<n>.m4s`. A playlist
is a *rendition*, not a track, so its name survives a change of the ladder:
`v0` is the stream's video (a ladder's first rung), `v1`, `v2`, … the other
rungs, and `a0` the audio. Where a rendition had no media (the rungs of a
ladder before the ladder was added) its playlist lists a gap
(`EXT-X-GAP`, URI `gap-<rendition>-<seq>.m4s`, which is never served). A
rolling master lists the renditions that have media in its window: once a
ladder session has slid out of the window, `v1` leaves the master, and a
player still holding an older master gets a 404 for `v1.m3u8`.

A playlist or an MPD is served only while its output is on: `*.m3u8`
needs `outputs.hls`, `index.mpd` needs `outputs.dash`, and a segment needs
either. A stream that is stopped, disabled or failing, but in the config
with `retention_hours`, plays its archive. A stream that is not in the
config does not: its archive is a 404 until it ages out.

**What a player sees.** The parts are the live ones, timestamps included,
so the recording shows each change the stream went through:

- An input failover, and each pass of a VOD input, is one
  `EXT-X-DISCONTINUITY` in HLS and a new Period in DASH. Media time goes on
  rising.
- A restart of the server, a rebuild of the stream for an edit, a stream
  stopped and started again, and DVR turned off and on are a new session:
  one `EXT-X-DISCONTINUITY` with a new `EXT-X-MAP` and a program
  date-time, or a new Period. Media time starts again near 0 there: a
  timestamp reset, which HLS players handle at a discontinuity. A rolling
  playlist keeps its numbering across a rebuild, which `/live/` does not.
- A ladder change is a rebuild. On top of the reset, `v0` and `a0` change
  track and map at the boundary, and the rungs that did not exist on one
  side are gaps there.
- A time when nothing was recorded is not filled: an HLS range plays the
  media on both sides with one discontinuity between them, and a range's
  static MPD ends a Period at every hole of more than 1 s, a session's or
  one inside a session (a dropped segment), and puts its Periods back to
  back, so no such hole is in its presentation. Program date-times (HLS) and the API's timeline give the
  wall-clock times.
- The program date-time of a discontinuity's entry is its segment's start,
  where live writes the start of the entry's own part. The two differ by
  up to the few milliseconds by which a segment's audio begins before its
  video.

Players, measured on ranges and a rolling playlist of a recording (Task 13
of the [plan](docs/superpowers/plans/2026-11-29-m6-2-dvr.md#peers)):
ffmpeg 8 and 6.1 play every frame of an HLS range, across a rebuild's
timestamp reset too. ffmpeg's DASH reader plays only the first Period's
video of an MPD with several Periods, though it goes on with the audio of
every Period. Even inside one Period, reading video and audio together, it
drops the last audio frame. VLC 3 and GStreamer play an HLS range of one
session to its end; neither is trusted across a discontinuity. GStreamer's
DASH reader joins a sliding live window only while few segments have left
it (ruling R-B9 in [docs/REBUILD_PLAN.md](docs/REBUILD_PLAN.md)), which a
rolling `/dvr/` MPD seldom is: use HLS there.

#### Play authentication

A stream with `outputs.play_auth` requires a [play token](#play-tokens)
under `/dvr/` too, on every playlist, MPD and segment:
`http://host:8080/dvr/cam1/index.m3u8?from=1796119200&dur=600&token=T`.
The master's media playlist URIs, and the MPD's, carry the token, and a
`302` of a range keeps it in its `Location`. A DVR viewer is a play session
of its own, with `timeshift: true`, apart from the same client's live
session. Without a good token the answer is 403 whenever the stream is in
the config, even when it is stopped, records nothing or has its output
off, so a 403 under `/dvr/` does not mean that a recording exists; `/live/`
answers 404 for a stream that is not running. A
[runtime stream](#runtime-streams)'s archive is served only while the
stream exists; once it ended, `/dvr/<name>/` is 404 until a stream of
that name is in force again.

**The archive follows the stream in force.** Whether `/dvr/<name>/` asks
for a token is decided by the `play_auth` the stream has now, as it runs
(its [template](#templates)'s, when it inherits its outputs), for the
whole archive, old recordings included. Turning `play_auth` off opens
what was recorded while it was on; a stream that writes its own `outputs`
under a protected template, or a later stream of the same name with
weaker protection, serves what was recorded under protection. To keep an
old recording protected, keep `play_auth` on, or remove
`<dvr.dir>/<name>/` with the server stopped.

#### Retention

A sweep runs every 10 s, for each recording by its own limits:

- **By age**, on the wall clock: everything that ended more than
  `retention_hours` ago leaves the playlists, whether the stream runs or
  not, so a stopped stream's archive ages out too.
- **By size**: while what the playlists can list holds more than
  `max_size_mb`, the oldest whole chunk leaves them. The media is stored in
  chunks of about an hour each and about 1 GiB; with a cap, about
  `max_size_mb`/8, but never under 64 MiB (so between 64 MiB and 1 GiB). A
  new chunk starts with the first segment that starts an hour or more
  after the chunk's first, or that comes once the chunk holds the size, so
  a chunk may pass either bound by up to one segment.
  The chunk being written is never removed, even when it alone exceeds the
  cap.
- Media that left the playlists stays on disk for a grace, so a player
  that already has a playlist listing it can still fetch it. The grace is
  one segment duration plus the longest rolling window, or the longest
  range up to 15 minutes, that the recording has served since the server
  started. When nothing has been served it is deleted at once.
- A delete writes nothing: it works on a full disk.

So the disk may hold `max_size_mb` plus one chunk plus the media of the
grace, at most about 2 h of it. A range longer than 15 minutes that starts
at the oldest edge may lose its first segments while it plays.

#### Failures

- **A full disk, or a write that fails.** The segment is dropped and
  counted (`dropped.write` in the route below), the route's `last_error`
  says why (never with a path), and `recording.dropped` is published once
  per run of drops. Live HLS and DASH go on. The recorder tries again with
  the first segment 5 s or more after the failure, and resumes by itself,
  with a discontinuity. It never deletes media to make room: retention
  alone does.
- **A writer that falls behind** (at most 16 segments and 64 MiB queued)
  drops the segment, as `dropped.queue`.
- **A crash or a power cut.** A recording is synced every 10 s, so up to
  the last 10 s may be lost; nothing torn is ever served, and what was
  synced plays after the restart. No segment URL is ever served with other
  bytes than before; only the playlists' media sequence numbers of those
  lost seconds may name other segments than a player saw before the cut.
- **Media ahead of the clock.** A source that bursts (an HLS pull catching
  up) is recorded as it is packaged, and its segments are listed, and age,
  once the wall clock reaches them. No input of the server is read faster
  than real time by design: a VOD input is always paced.

#### The recording over the API

`GET /api/v1/streams/{name}/dvr` (a viewer) gives a stream's recording and
its timeline: which times are recorded, for a timeline that a player UI
draws as it comes.

```sh
curl -u grafana 'http://127.0.0.1:8081/api/v1/streams/cam1/dvr?from=1796112000&to=1796119200&limit=100'
```

```json
{"enabled":true,"attached":true,"recording":true,"size_bytes":734003200,"retention_hours":24,"max_size_mb":20480,"oldest":"2026-12-01T08:00:00.120Z","newest":"2026-12-01T10:00:00.000Z","ranges":[{"from":"2026-12-01T08:00:00.120Z","to":"2026-12-01T09:12:30.040Z"},{"from":"2026-12-01T09:14:02.300Z","to":"2026-12-01T10:00:00.000Z"}],"gaps":[{"start":"2026-12-01T09:12:30.040Z","end":"2026-12-01T09:14:02.300Z"}],"truncated":false,"segments":3554,"dropped":{"queue":0,"write":0,"empty":0}}
```

- `ranges` are the recorded times, ascending: media 1 s or less apart is
  one range. They are clipped to what retention still lists and to the
  window `from`, `to`.
- `gaps` are the holes between consecutive ranges, each `{start, end}`.
  A gap says when nothing was recorded, not why. A hole comes from the
  stream stopped or disabled, DVR turned off, a server down or restarting,
  a rebuild or an input outage longer than 1 s, or segments dropped (a full
  disk). The time before `oldest` is what retention removed, or came
  before the recording began: it is never a gap.
- `oldest` and `newest` are the start of the first range returned and the
  end of the last; absent when none is.
- **An outage that is going on shows as `recording: false`**, and only
  there: its hole becomes a gap once media comes back. `recording` means
  media is arriving: a running stream feeds the recording (`attached`),
  and its newest media is recent. "Recent" is 1 s plus twice the largest
  of the segment duration (at least 2 s), the longest segment recorded and
  the longest delivery delay seen since the start (at most 60 s), so
  `recording` stays true for at least 5 s after media stops, and a source
  that delivers in bursts does not make it flap. The gauge
  `openstreamer_dvr_recording` follows it.
- `attached` turns false when the stream stops feeding the recording,
  which can be a moment before the last segment of the session is
  written: one more segment may still appear right after.
- `from` and `to` are Unix seconds (absent: the whole archive), `to` after
  `from`. `limit` is 1 to 5000 ranges, 1000 by default; with more, the
  newest `limit` are returned, `truncated` is true, and `oldest` is then
  the start of the oldest one returned.
- `retention_hours` and `max_size_mb` are the archive's own limits: the
  stream's while it records, the last ones it recorded under otherwise
  (0 with no archive). `enabled` is the stream's own `retention_hours`
  above 0. `size_bytes` is what the archive holds on disk, the media in
  its grace included; `segments` counts the segments the playlists can
  list; `dropped` counts since the server started, by reason (`queue`,
  `write`, and `empty` for a segment with no media to record).
- A stream that is not in the config is a 404; one without an archive (it
  never recorded, or the server runs without `dvr.dir`) has zero counts
  and `[]` lists. Any other query key, a key given twice or a bad value is
  a 400. A recording still being opened after a start is a 503 with
  `Retry-After: 1` once the route has waited 5 s for it. No route writes
  or deletes a recording.

The events `recording.started`, `recording.stopped` (with `reason`
`dvr_off`, `stream_restarted`, `stream_stopped` or `server_stopped`) and
`recording.dropped` (`reason` `queue` or `write`) are in [Events](#events).
A deleted chunk and a written segment publish nothing.

#### DVR metrics

One series per recording opened since the start, labelled `stream` (never
a path):

- `openstreamer_dvr_recording`: 1 while `recording` is true.
- `openstreamer_dvr_bytes`: the bytes on disk, as `size_bytes`.
- `openstreamer_dvr_span_seconds`: from the oldest to the newest listed
  media.
- `openstreamer_dvr_segments_total`: the recording's next segment number,
  so the segments written since its archive began, including those
  retention removed. It starts at that number after a restart, and starts
  again at 0 (a counter reset) when an emptied archive's directory was
  removed.
- `openstreamer_dvr_dropped_segments_total{reason}`: `queue`, `write` or
  `empty`.
- `openstreamer_dvr_retired_segments_total{reason}`: segments retention
  took out of the playlists, `age` or `size`.
- `openstreamer_dvr_deleted_bytes_total`: bytes retention deleted.
- `openstreamer_dvr_recoveries_total`: recoveries that cut a torn tail
  after a crash.

### Templates

A template is a set of stream parts that the streams naming it inherit.
A stream writes `template: <name>` and leaves out what it takes from the
template:

```yaml
templates:
  - name: studio
    transcode:
      renditions:
        - {label: "720", height: 720, bitrate_kbps: 2500}
        - {label: "360", height: 360, bitrate_kbps: 800}
    outputs:
      hls: true
      dash: true
      play_auth: true          # needs sessions.token_secret
    dvr:
      retention_hours: 24      # needs the dvr section

streams:
  - name: news
    template: studio
    inputs:
      - url: rtsp://camera.example/news
  - name: lobby
    template: studio
    inputs:
      - url: rtsp://camera.example/lobby
    dvr: {}                    # everything of studio but its recording
```

Each stream runs **resolved**: a copy of its own document in which every
part it leaves out is the template's. The config file, `GET
/api/v1/streams`, `GET /api/v1/streams/{name}` and its `ETag` keep the
**raw** document, what the stream writes with its `template` key; nothing
ever stores the resolved one. `GET /api/v1/streams/{name}/resolved` (a
viewer) shows what a stream runs, its secrets masked and with no `ETag`,
and the stream's `/status` has its `template`. A document taken from
`/resolved` can be written back with `PUT /api/v1/streams/{name}` as the
stream's own: its masks resolve against what the stream runs with, the
inherited secrets included.

A stream names at most one template, and a template names none: they do
not chain. `name`, `disabled` and `template` are always the stream's own.

#### What a stream inherits

A template's parts are **units**. A unit the stream writes replaces the
template's whole unit, with no exception; a unit it leaves out comes from
the template. Lists are never merged: a stream that writes `inputs` or
`renditions` replaces the whole list. To turn an inherited unit off, the
stream writes its off value:

| Unit | The stream writes it when | Off value | What the off value does |
|---|---|---|---|
| `inputs` | the list is not empty | none | A stream that writes no inputs runs its template's |
| `layout` | the list is not empty | `layout: [video, audio]` | Both tracks, as with no layout |
| `audio_language` | the key is there, `""` included | `audio_language: ""` | No language declared |
| `transcode.renditions` | the key is there, `[]` included | `transcode: {renditions: []}` | No ladder: no transcoder runs and the source is served as it comes |
| `transcode.audio` | the key is there | `transcode: {audio: {copy: true}}` | The source's audio, copied |
| `transcode.watermark` | the key is there | `transcode: {watermark: {}}` | No watermark |
| `thumbnail` | the key is there | `thumbnail: {}` | No thumbnail: one is made only with `interval_sec` above 0 |
| `dvr` | the key is there | `dvr: {}` or `dvr: {retention_hours: 0}` | No recording |
| `outputs` | the key is there | `outputs: {}` | Every output off, no push and no protection |

The `transcode` block is three units, never one: a stream that writes
`transcode: {audio: {copy: true}}` under a template with renditions keeps
the template's renditions and watermark. `renditions: []` and
`watermark: {}` are accepted only as off values: with no ladder, an
encoded audio is refused (`transcode.audio: encoding audio needs
transcode.renditions; add a copy rendition to keep the source video`), and
so is a watermark that draws (`transcode.watermark: needs
transcode.renditions`). A stream with renditions and no `audio` encodes
AAC with the defaults, as before. So under a template whose
`transcode.audio` encodes, `transcode: {renditions: []}` alone is
refused, since the stream still inherits that audio: turn the ladder off
with `transcode: {renditions: [], audio: {copy: true}}`.

> **Writing `outputs` replaces the template's protection.** `outputs` is
> one unit, with `push`, `play_auth` and `srt_passphrase` inside it. A
> stream that writes `outputs: {hls: true}` under a template with
> `play_auth: true` and an `srt_passphrase` is served with no token and no
> passphrase, its `/dvr/` archive included. Write the protection again in
> the stream's own `outputs` to keep it; `/resolved` shows what each
> stream ends up with.

So `srt_passphrase` is inherited with the rest of `outputs`, never on its
own: a stream that leaves `outputs` out plays its SRT output with the
template's passphrase; one that writes `outputs` has its own passphrase,
or none when it writes none. The same goes for `play_auth`.

Every rule that spans units is checked on each resolved stream, not on the
template: 1 to 8 inputs, a watermark or an encoded audio that needs a
ladder, `audio_language` that needs an audio layout, `play_auth` and
`publish://` that need `sessions.token_secret`. A stream that writes no
inputs is refused unless its template gives some (`inputs: 0 inputs, want
1 to 8`).

#### The templates section

```yaml
templates:
  - name: cams
    prefixes: [cams]           # publishers to cams/<name> make the stream cams-<name>
    publish_auth: true         # they need a publish token
    max_streams: 50            # at most 50 such streams at once
    inputs:
      - url: publish://
    outputs:
      hls: true
      dash: true
```

| Key | Range | Default | |
|---|---|---|---|
| `name` | a stream name (`^[a-z0-9][a-z0-9-]{0,62}$`), unique among the templates; it may equal a stream's | required | What a stream's `template` names |
| `prefixes` | at most 8; each 1 to 4 segments joined by `/`, a segment 1 to 61 of `a-z` and `0-9` (no `-`), at most 61 bytes in all | none | The paths under which a publisher makes a [runtime stream](#runtime-streams) |
| `publish_auth` | `true` or `false`; needs `prefixes` and `sessions.token_secret` | `false`: open | Publishers under the prefixes need a [publish token](#publish-tokens) |
| `max_streams` | 0 to 1000; needs `prefixes`; **1 to 1000 when `publish_auth` is off** | 0: no cap of the template's own | Runtime streams of the template at once |
| `inputs`, `layout`, `audio_language`, `transcode`, `thumbnail`, `dvr`, `outputs` | as a stream's | none | The units its streams inherit |

At most 100 templates. Each unit of a template is checked by its own rules
only (the thumbnail's ranges among them); a template without `prefixes`
needs none of the rest. A template with `prefixes` also:

- holds exactly one `publish://` input (`templates[0] (cams).inputs: a
  template with prefixes needs one publish:// input`); a pull input after
  it is a backup ([The publish:// input](#the-publish-input));
- holds no listen input (`templates[0] (cams).inputs[1]: a template with
  prefixes cannot hold a listen input: every runtime stream would claim
  it`) and no push (`templates[0] (cams).outputs.push: a template with
  prefixes cannot push: every runtime stream would push to the same
  target`);
- makes valid streams: a stream of it alone is checked as a runtime stream
  would be (`templates[0] (cams): a runtime stream of it would be invalid:
  …`);
- has no prefix that overlaps a protocol's app (`templates[0]
  (cams).prefixes[0]: overlaps server.rtmp.app`, or `rtsp`, `srt`) or a
  prefix of another template (`cams` and `cams/hd` overlap, `cams` and
  `camsx` do not);
- needs `sessions.token_secret` for `publish_auth` and for its
  `outputs.play_auth`;
- without `publish_auth`, sets `max_streams` (`templates[0]
  (cams).max_streams: an open template needs a cap (1 to 1000)`).

A stream's RTMP or RTMPS listen input (`?mode=listen`) whose app overlaps
a template's prefix is refused on the stream (`streams[3] (cam): line …:
inputs[0].url: the listen input's app overlaps templates[0]
(cams).prefixes[0]: publish under another app`), whatever its address and
whether it is disabled: while its reader is not registered (the stream
disabled or stopped, between two builds, or its key rotated) a publish to
its path would reach the prefix route and make a runtime stream named
after its key.

`publish_auth` and `max_streams` on a template without prefixes are
refused (`templates[0] (t).publish_auth: needs prefixes`). A stream's
`template` must name a template of the same config (`streams[3] (cam):
line …: template: no template named "camz"`, a stream's error carrying
its line), so a config that removes a template
some stream names is refused (422), with an error per such stream. At the
start a template that fails its checks is left out and reported in
`load_errors`, and so is every stream that names it (`streams[3] (cam):
line …: template: cams was left out`), as a bad stream entry is.

There is no templates route: edit the section through
[`/api/v1/config`](#the-api), like every section. It applies without a
restart, and an edit of a template reaches every stream that inherits from
it, each as the same edit of its resolved document would (`outputs`,
`live` or `rebuild`), with its `stream.updated` event. A stream whose
`template` changes is edited the same way: what differs between the two
resolved documents decides. A template's secrets (URL credentials, header
values, push keys, `srt_passphrase`) are masked in the config editor as a
stream's are, and a mask written back resolves against the stored template
of the same name (`templates[0] (cams).outputs.srt_passphrase: holds the
redaction mask and the stored template has no one secret it stands for;
send the real value` when it stands for nothing). An asset a template names
cannot be deleted ([Assets](#assets)).

### Publishing to the server

An encoder, a camera, OBS or ffmpeg can push a stream to the server over
RTMP, RTMPS, SRT, RTSP (`ANNOUNCE` and `RECORD`) and RTSPS, on the same
listeners the players use. A publisher reaches one of two things:

- a stream of the config whose inputs hold `publish://`, at
  `<app>/<name>` (the protocol's `server.*.app`, `live` by default), always
  with a [publish token](#publish-tokens);
- a template's prefix, at `<prefix>/<name>`, which makes a
  [runtime stream](#runtime-streams) of that template, with a token when
  the template has `publish_auth`.

#### The `publish://` input

```yaml
streams:
  - name: studio
    inputs:
      - url: publish://                    # rtmp://host:19350/live/studio?token=T, and the other protocols
      - url: movies://slate.mp4            # a backup while nobody publishes
    outputs:
      hls: true
```

The URL is exactly `publish://`, in lower case, with no host, path, query
or user (anything else is refused: `ingest: parse: a publish input is
exactly publish://, in lower case, with no host, path, query or
userinfo`), at most once per stream (`inputs[1].url: publish:// is
repeated`). It reads the publisher of its stream's name, whichever
protocol it came on. It takes no `program`, `pids` or `headers`
(`stream: check: inputs[0]: ingest: parse publish://: publish:// takes no
program, pids or headers`). `timeout_sec` works as on an RTMP listen
input: the reader itself never gives up, but while no input of the stream
is active, `timeout_sec` (10 s when absent) is its start deadline. When the
deadline passes with no publisher, the input is reported failed
(`input.failed` with `pipeline: start: no frame within the start timeout
(10s)`) and goes on listening: the next publisher that sends still makes
it active. While another input is active, a listening `publish://`
input has no deadline. A stream of the config
with `publish://` needs `sessions.token_secret` (`inputs[0].url:
publish:// needs sessions.token_secret`), since its publishers always take
a token.

It is an input like any other in the priority list: a pull input after it
is a backup that runs while nobody publishes, and the stream fails back to
the publisher when one sends again, after the 10 s hold. One publisher
feeds a stream at a time. A second one is refused (`busy`) while the first
sent within the last 2 s; once the first is silent for 2 s a newer one
takes its place and the older is closed. A publisher that leaves is
followed by the next one with one discontinuity.

#### Paths and names

Every protocol names what it publishes as a path, its query cut off:
RTMP's app and stream key joined, SRT's stream ID resource, RTSP's
`ANNOUNCE` URL path. The path is matched exactly and case-sensitively:

- **`<app>/<name>`**, the protocol's whole app and one segment, reaches the
  configured stream `name` when it is enabled and its resolved inputs hold
  `publish://`; a disabled one, or one without `publish://`, refuses its
  publishers (`taken`). An exact route of an RTMP listen input
  (`?mode=listen`) is matched before it, as before.
- **`<prefix>/<segment>`**, a template prefix and one segment, names the
  stream **of the whole path joined by `-`**: `cams/cam1` is `cams-cam1`,
  `x/hd/cam9` (prefix `x/hd`) is `x-hd-cam9`. The name must be a stream
  name (`^[a-z0-9][a-z0-9-]{0,62}$`), or the path is unknown. A runtime
  stream of that template, or an enabled configured stream whose
  `template` is that template, takes the publisher, as long as its
  resolved inputs hold `publish://`; any other stream of that name (one
  without `publish://`, of another template, or a disabled configured
  one) makes the publish `taken`; with no stream of that name, a runtime
  stream is made.

Since a prefix segment holds no `-` and no two prefixes overlap, a name
belongs to one template only: a token for `private-cam1` cannot publish
`public/cam1` (`public-cam1`). Nothing logs a publish path: it may be a
stream key typed wrong. Once it resolves, only the stream's name is shown.

| Protocol | Listener | Publish to |
|---|---|---|
| RTMP | `server.rtmp.listen` | `rtmp://host:19350/cams/cam1?token=T` (the query on the key or on the app) |
| RTMPS | `server.rtmp.tls_listen` | `rtmps://host:19351/cams/cam1?token=T` |
| SRT | `server.srt.listen` | `srt://host:9999?streamid=publish:cams/cam1?token=T`, or `streamid=#!::r=cams/cam1?token=T,m=publish` |
| RTSP | `server.rtsp.listen` | `rtsp://host:5554/cams/cam1?token=T`: TCP interleaved, or UDP with `server.rtsp.udp` |
| RTSPS | `server.rtsp.tls_listen` | `rtsps://host:5555/cams/cam1?token=T`: TCP interleaved only |

A runtime stream then plays at the URLs of [Playing a stream](#playing-a-stream)
under its name (`/live/cams-cam1/…`, `rtmp://host:19350/live/cams-cam1`).
Without a listener its protocol takes no publisher. More on each:

- **RTMP.** OBS: Settings, Stream, service Custom, server
  `rtmp://host:19350/cams`, stream key `cam1?token=T`.
- **SRT.** A publish request is a stream ID with `m=publish`, or one that
  starts `publish:`; every other stream ID is a play request, as before.
  Publishing is unencrypted: a request with a passphrase is refused
  (`REJ_RESOURCE`, counted `encrypted`), so the token travels in clear,
  as on plain RTMP and RTSP. `server.srt.latency_ms` applies. Write the
  access-control form's `#` literally and quote the URL (ffmpeg 6.1 sends
  `%23` undecoded).
- **RTSP.** The server answers `ANNOUNCE` (an SDP body), `SETUP` with
  `mode=record` and `RECORD`; its `OPTIONS` lists them. SRTP
  (`RTP/SAVP`), and UDP on RTSPS, are refused with `461`; ffmpeg then
  sets up TCP on its own, unless it was told `-rtsp_transport udp`. A
  publisher that sends nothing for 30 s is closed.

Publishers we measured (ffmpeg 6.1 and 8, GStreamer 1.24, VLC 3):

```sh
ffmpeg -re -i camera.mp4 -c copy -f flv 'rtmp://host:19350/cams/cam1?token=T'
ffmpeg -re -i camera.ts -c copy -f mpegts 'srt://host:9999?streamid=publish:cams/cam1?token=T'
ffmpeg -re -i camera.mp4 -c copy -f rtsp -rtsp_transport tcp 'rtsp://host:5554/cams/cam1?token=T'
gst-launch-1.0 … ! flvmux streamable=true ! rtmp2sink location='rtmp://host:19350/cams/cam1?token=T' timeout=30
gst-launch-1.0 … ! mpegtsmux ! srtsink uri='srt://host:9999?streamid=publish:cams/cam1?token=T'
cvlc camera.mp4 --sout '#std{access=avio,mux=avformat{mux=flv},dst=rtmp://host:19350/cams/cam1?token=T}'
cvlc camera.mp4 --sout '#std{access=srt,mux=ts,dst=host:9999}' '--streamid=publish:cams/cam1?token=T'
```

- ffmpeg cannot copy the AAC of a TS file into RTSP (`AAC with no global
  headers is currently not supported`): publish an MP4, or encode the
  audio.
- GStreamer's `srtsink` reads a literal `#` in its `uri` as a fragment and
  sends an empty stream ID: use the `publish:` form, `%23`, or its
  `streamid` property. Ubuntu's GStreamer has no RTSP publisher
  (`rtspclientsink`).
- **GStreamer's `rtmp2sink` needs `timeout`** at least as long as a
  rebuild may take: with its default of 5 s it gives up about 9 s into a
  rebuild's pause, where ffmpeg and VLC stay connected
  ([What a rebuild does to a publisher](#what-a-rebuild-does-to-a-publisher)).
  `timeout=30` outlasts the longest pause, 15 s.
- On a refusal ffmpeg exits non-zero after one attempt and `rtmp2sink`
  exits 1; VLC exits 0 whatever happens, and GStreamer's `srtsink` and
  VLC's SRT output retry in a loop (`srtsink` about 87 times a second)
  until they are stopped.

#### Publish auth

- **A runtime stream follows its template's `publish_auth`.** Off (the
  default), anyone who reaches the listener may publish under the
  template's prefixes, and the publish session is `authorized: false`.
  On, the publisher needs a publish token of the stream's name.
- **A configured stream always needs a token**, on every route: its app
  route, and its template's prefix route even when that template is open.
  Its name is public (it is in every play URL), so an open route would let
  anyone replace its source after 2 s of silence.
- **A token on an open route** is optional. When it verifies it binds the
  publisher as on a token route: the session shows its `token_id`, its
  expiry ends the publisher, and a new `token_secret` ends it with
  `auth`. One that does not verify is ignored, and the publisher is let in
  without a token.
- **Turning `publish_auth` on ends the tokenless publishers.** When the
  edit applies, every publisher of that template's runtime streams that
  holds no verified token is closed, its session ended with `auth` and no
  hold; it must come back with a token. Turning it off ends nothing. So
  hand out tokens first and turn `publish_auth` on second.

The token is the URL's `token` query, as for players. A refusal says
nothing of why:

| Protocol | Unknown path, taken name | Any other refusal |
|---|---|---|
| RTMP | `NetStream.Publish.BadName` | `NetStream.Publish.BadName`, the answer to an unknown key |
| SRT | `REJ_RESOURCE` | `REJX_UNAUTHORIZED` (1401) for a token refusal, `REJ_RESOURCE` otherwise |
| RTSP | `404` at `ANNOUNCE` | `403` at `ANNOUNCE` |

Each refusal counts once in
`openstreamer_publish_refused_total{protocol,reason}` and is logged
nowhere: `unknown` (no route, or a name that is no stream name), `taken`,
`busy` (a publisher sent within 2 s, or is parked), `limit` (a cap of
[runtime streams](#runtime-streams), or more than 16 SRT publish requests
being answered at once), `failed` (the runtime stream could not start),
`missing`, `invalid` (a bad token, a play token, a token of another
stream, or no secret), `expired`, `held` (kicked within 60 s),
`encrypted` (SRT) and `no_reader` (no stream took the publisher within its
wait). As on the play side, a 403 or a 1401 tells that the path exists.

> **What an open template costs.** `publish_auth` is off by default. A
> template with `prefixes` and no `publish_auth` lets anyone who can reach
> the RTMP, SRT or RTSP listener publish under its prefixes: each new name
> starts a runtime stream with the template's ladder (one transcoder each),
> outputs and DVR (disk), up to `max_streams` at once, which is why such a
> template must set it. Such a publisher can also take a runtime stream
> over from its own camera once that camera is silent for 2 s. Turn
> `publish_auth` on for every listener that untrusted networks reach, and
> keep `max_streams` as low as the use needs.

#### Publish tokens

A publish token has the play token's format ([Play tokens](#play-tokens))
with the action `publish` inside the signature, so a play token never
publishes and a publish token never plays. It is for one stream name:

- `bin/openstreamer sign-token -config … -stream cams-cam1 -ttl 720h -id cam1 -action publish`
  (any name and lifetime);
- `POST /api/v1/streams/cams-cam1/token` with
  `{"action":"publish","ttl_sec":86400,"id":"cam1"}`, **by an editor
  only**: a `token` user gets 403. The name must be a configured stream
  whose resolved inputs hold `publish://`, or a name a prefix of a
  template with `publish_auth` can make; any other name is 404, a name of
  an open template's prefix included, since that route needs no token.
  `sessions.max_token_ttl_sec` caps the lifetime, at most 24 h;
- `openssl`, as for a play token, with `publish` in place of `play`.

**A token's expiry ends the publisher** within 2 s, on every protocol: a
camera's token must outlive its publishing, and a new `token_secret` ends
every publisher whose token it no longer verifies.

**Give each camera a token with its own `id`.** A camera whose connection
broke while its stream was being rebuilt finds its earlier self parked
(see below), and a parked publisher keeps the stream busy: its reconnect
is refused for up to 15 s. A reconnect whose token has the same `id` as
the parked publisher's replaces it at once instead. OBS retries a refused
publish; ffmpeg exits. A publisher that is sending is never replaced by
`id`, so two encoders sharing one token do not kick each other in a loop.

#### Runtime streams

A publisher to `<prefix>/<segment>` whose auth passed, and whose name no
stream holds, makes a runtime stream: the raw document `{"name":
"cams-cam1", "template": "cams"}`, resolved from the template in force. It
plays within seconds of the publisher's start and lives **in memory
only**: it is never written to the config file, it is not in `GET
/api/v1/streams`' `streams` list, and a restart forgets it (the publisher
reconnects and makes it again). It shows in:

- `GET /api/v1/streams`' `runtime` list:
  `{"streams":[…],"runtime":[{"name":"cams-cam1","template":"cams","since":"2026-12-06T10:00:00Z"}]}`;
- `GET /api/v1/streams/cams-cam1/status`, with `"runtime": true` and its
  `template`, and `/resolved`; `GET /api/v1/streams/cams-cam1` is 404,
  since it has no stored document;
- the sessions (its publisher with `direction: publish`), the metrics, the
  events (`stream.created` with `runtime: true`) and the log
  (`autopublish: runtime stream created`, with `stream` and `template`).

A runtime stream ends:

- `idle`: **30 s after its publisher stopped sending**, with none parked
  (the reaper looks every 5 s, so 30 to 35 s). A publisher that comes back
  before then continues the same stream.
- `replaced`: an edit adds a configured stream of its name. The
  configured stream wins and takes the publisher when it reads
  `publish://`, but only one that holds a token: a configured stream always
  needs one, so a tokenless publisher is closed when it starts.
- `template_removed`: an edit removes its template, leaves it without
  prefixes or without `publish://`, or makes the stream unable to run.
- `limit`: an edit leaves more than 1000 configured and runtime streams
  together: the newest runtime streams end until they fit. An edit never
  fails because of runtime streams.

A new runtime stream is refused (`limit`) while the config's and the
runtime streams are 1000 together, or its template has `max_streams`
runtime streams; a lower `max_streams` ends none. Each other template edit
re-resolves the template's runtime streams, as for configured ones.

**Making one permanent.** `PUT /api/v1/streams/cams-cam1` creates the
configured stream (`created`) and the runtime stream ends (`replaced`).
Send its `/resolved` document, or `{"name":"cams-cam1","template":"cams"}`
to keep inheriting. It has no stored document, so only a `PUT` without
`If-Match` passes (`*` or a tag is 412). From then on its publishers need a
token, and the config `sessions.token_secret`. **`DELETE /api/v1/streams/{name}`** of a runtime stream is 409
`runtime_stream` ("a runtime stream is not in the config; kick its
publisher (DELETE /api/v1/sessions/{id})"): kick its publisher, and it
ends 30 s later.

**DVR.** A runtime stream whose resolved `dvr.retention_hours` is above 0
records like any stream, into `<dvr.dir>/<name>/`. Its `/dvr/<name>/` and
`GET /api/v1/streams/{name}/dvr` answer while it exists, and are 404 once
it ended; the archive ages out by the limits it was recorded under, and a
later stream of that name appends to it, the time between a gap. A
recording template can fill up to `max_streams` × `dvr.max_size_mb` of
disk: set both on it. The server also keeps a small entry in memory per
name it recorded, until it restarts.

#### Publish sessions

Every publisher a stream took is a session (`direction: publish`), listed
by `GET /api/v1/sessions?direction=publish` (with `&stream=cams-cam1` for
one stream). Its `output` is the protocol it came on (`rtmp`, `srt`,
`rtsp`), `secure` is true over RTMPS and RTSPS, `authorized` and
`token_id` are its token's, and `bytes` what it sent. A stream has at most
one; it is not counted in the stream's play `sessions` nor in
`openstreamer_stream_sessions`. `session.started` and `session.ended`
carry `direction`.

- **Kick.** `DELETE /api/v1/sessions/{id}` closes the publisher at once
  (`kicked`) and holds it for 60 s: the stream, the direction, the client
  address and the token, on **every** protocol, so it cannot come back
  over another one. As for a player, the hold is per token: on an open
  route a kicked holder of a token can drop the token and publish without
  one at once, and a kicked publisher without a token is refused for 60 s
  from that address. An RTSP publisher is judged at `RECORD` too, so one
  that announced on a second connection before the kick cannot record on
  it within the hold (a connection that never records is closed 30 s
  after it opened). To stop a camera on an open template for good, turn
  `publish_auth` on.
- **Ends** with `kicked`, `token_expired`, `auth` (`publish_auth` turned
  on for a tokenless publisher, or a new `token_secret` for a token
  holder), or `closed` when the publisher ended by itself: it left, its
  connection broke, or a newer publisher replaced it.

#### What a rebuild does to a publisher

A rebuild of a stream that reads `publish://` (a `rebuild` edit of the
stream, or of a template it inherits from) **keeps its publisher
connected**. The publisher is parked for up to 15 s while the next build
starts, and the new build continues it with no new handshake and no new
publish session:

- **RTMP**: the publisher's reader drops nothing, since TCP holds the
  encoder while nobody reads; the new build starts at the first key frame
  after the last frame the old one took, so the rest of that frame's group
  of pictures is not played. The stream resumes **behind live by the
  length of the pause**, and stays so until the publisher reconnects.
- **SRT and RTSP** lose what arrived beyond their queues during the pause
  and resume live after **one discontinuity**. An SRT publisher whose pause
  dropped nothing resumes late by at most that queue, as RTMP does.

A rebuild that takes longer than 15 s closes its publishers (`no_reader`).
A publisher whose own connection broke meanwhile is refused while its
earlier self is parked, unless their tokens share an `id`
([Publish tokens](#publish-tokens)).

#### Publish metrics

- `openstreamer_publish_refused_total{protocol,reason}`: refused
  publishes, `protocol` `rtmp`, `srt` or `rtsp` (RTMPS and RTSPS count as
  `rtmp` and `rtsp`), each reason above at 0 too.
- `openstreamer_publish_sessions{protocol}` and
  `openstreamer_publish_sessions_started_total{protocol}`: live and
  started publish sessions.
- `openstreamer_runtime_streams{template}`,
  `openstreamer_runtime_streams_created_total{template}` and
  `openstreamer_runtime_streams_ended_total{template,reason}` (`idle`,
  `replaced`, `template_removed`, `limit`): by template with prefixes. A
  removed template's series stay until a restart.

No label holds a path, the name of a refused publish, an address or a
token.

### Releasing

This is how the server is released once v2 is merged into `main` (PR #53,
after M6r and M6c).
Until then `main` holds v1, and the repository has no `release` branch.
The console repository releases the same way; its README says how.

Versions are `vMAJOR.MINOR.PATCH`, written in the file `VERSION`, and share
`MAJOR.MINOR` with the console release that `internal/console/console.lock`
pins; PATCH numbers are independent. There are no release candidates (no
`-rc.N`): a bad candidate is withdrawn, and the fix is the next PATCH.

1. In a pull request into `main`, edit the file `VERSION`: one line, such
   as `v2.0.1`. To embed a newer console, pin it in the same pull request:

   ```sh
   make console-sync VERSION=vA.B.C SHA256=<sha256>
   ```

   Here `VERSION=` is the console's version, and `<sha256>` is its site
   tarball's line in the console release's `SHA256SUMS`; the console's
   release notes end with this command filled in. A console pre-release can
   be pinned: its tag has the final form and its files are public. A new
   MINOR is cut in both repositories, the console first: `release-gate`
   refuses a `VERSION` whose `MAJOR.MINOR` is not the lock's. Merge the pull
   request when CI passes.
2. Open a pull request from `main` into `release`, titled `Release vX.Y.Z`.
   Its check `release-gate` must be green; until it is, `release` refuses
   the merge. Never click "Update branch" on it: that merges `release` into
   `main`.
3. Merge it with "Create a merge commit", the only method `release` allows,
   and keep the Merge button's message. Work on `main` can go on meanwhile:
   the release is cut from the merge commit, whatever is merged into `main`
   during the run.
4. About 45 to 70 minutes later (the whole CI without `coverage`, then the
   build of every platform) the Releases page shows `vX.Y.Z` as a
   pre-release with 37 archives and `SHA256SUMS`. Its notes name the
   embedded console, what each archive holds, the FFmpeg build and what was
   tested. It is public from that moment, but "Latest" has not moved. The
   tag is on the merge commit on `release`, not on `main`.
5. Try it with the console it embeds. To release it, promote the console
   first if its release is still a pre-release, then the server: Edit, clear
   "Set as a pre-release", tick "Set as the latest release", Update. Nothing
   is rebuilt: the tag, the files and their sha256 stay the same. The
   promotion starts the `Promoted` workflow, whose job `check` reads the
   release and writes nothing. It fails with
   `release: vX.Y.Z is not promoted: it is still a pre-release or a draft`,
   or, when `vX.Y.Z` is the highest promoted version and Latest still does
   not name it after about 25 seconds, with
   `release: vX.Y.Z is promoted but Latest is vA.B.C: edit the release, tick "Set as the latest release", then run this again`
   (in place of `vA.B.C`, the tag Latest names, `none` or `another tag`).
   To run it again: Actions → Promoted → Run workflow, with the tag. Given a
   tag that has no release, or whose release is still a draft (the
   workflow's token is read-only and sees no drafts), it fails with
   `release: vX.Y.Z has no release`.
6. A bad candidate: Delete the release (Delete in the Releases page, or
   `gh release delete vX.Y.Z --yes`) and **keep the tag**. Fix it on `main`
   and release the next PATCH. Immutable releases are turned on after the
   first promoted release; from then on a published pre-release's files are
   final, and a deleted candidate's number can never be used again on
   GitHub either.

**Never push a `v*` tag by hand.** The release run makes the tag. A tag
pushed by hand onto a v1 commit (all of `main` before v2 was merged into it,
and `3543c62`, the commit `release` starts at) starts v1's release workflow,
which that commit still carries, and publishes a v1 build as a full release
and as Latest, with none of these checks. Nothing on GitHub refuses such a
tag. Before any `git push --tags`, check `git tag -l 'v*'` against
`git ls-remote --tags origin`.

**`GitHub refused the release`.** When `publish` ends with
`release: GitHub refused the release (HTTP nnn): nothing is published` and
nnn is 403 or 404, GitHub refused the release run's own token. It does that
only for a commit that no branch reaches, and every merge commit of
`release` is on `release`, so it is not expected here. Nothing was
published, no tag was made, and the number is free. Use "Re-run failed
jobs" once; if it is refused again, stop and report it with the run's link.
Another status, or none, is a failure while creating: see "The upload fails
half way" below. Look at the Releases page before re-running: if `vX.Y.Z`
is there as a pre-release, `gh` failed after GitHub published it and the
message is wrong. "Re-run failed jobs" then ends green with
`vX.Y.Z is already public: nothing to do`, unless a newer merge has moved
`release` on: then the re-run stops at `release has moved on`, and the
Releases page is what counts.

**A run that fails with `tagged at this commit but has no release`.** The
whole line is
`release: vX.Y.Z is tagged at this commit but has no release: it was withdrawn or tagged by hand; release the next PATCH`.
The commit carries the version's tag but no public release: a withdrawn
candidate, or a tag pushed by hand onto the head of `release`. Nothing is
published, and while the tag stays no re-run publishes it: a withdrawn
candidate is never published again. Bump `VERSION` on `main` and release
the next PATCH.

#### What each archive holds and where it was tested

A release has 37 archives and `SHA256SUMS`: one archive per line of
`scripts/release/platforms.txt`, named `open-streamer-vX.Y.Z-<platform>.tar.gz`,
or `.zip` on Windows. Each holds one directory,
`open-streamer-vX.Y.Z-<platform>/`, with `openstreamer` (`openstreamer.exe`
on Windows), `LICENSE` and `openstreamer.example.yaml`. Go's `linux/arm`
is named `linux-armv6`: it is built for ARMv6 and runs on ARMv7 and 32-bit
ARMv8 too. Check a download with `sha256sum -c --ignore-missing SHA256SUMS`
in the directory that holds both.

| Platform | Also in the archive | Tested in CI |
|---|---|---|
| `linux-amd64` | The transcoder as `transcoder-amd64` built it: `ostranscoder`, the FFmpeg libraries in `lib/`, their licences in `LICENSE-ffmpeg/`, and `LICENSE-dejavu`. It needs glibc 2.39 or later, and `openstreamer` finds it beside itself with no setting. | The whole suite with the race detector, the peers (ffmpeg 6.1 and 8, VLC 3, GStreamer 1.24, MediaMTX), the transcoder's own tests and the console smoke test. The release `openstreamer` is run once (`-version`), and the archive's `ostranscoder` runs from the unpacked archive. |
| `linux-arm64` | The same, as `transcoder-arm64` built it. | The transcoder's tests natively, and the end-to-end tests of `transcode-e2e-arm64` with the real child. The rest of the suite is not run on arm64, and the release `openstreamer` is cross-compiled and not run. |
| every other platform | Nothing more. Without the transcoder a stream with renditions or thumbnails cannot run there; passthrough streams can. | Compiled on every pull request (the `vet` job) and in the release run. Never run. |

#### When something goes wrong

Every refusal is a line `release: …` in the failed job's log.

| Situation | What happens, and what to do |
|---|---|
| `release-gate` is red on the pull request | Nothing is on `release`. Its line says why, for example `the version is not vMAJOR.MINOR.PATCH`, `the pull request's source is not this repository's main`, `vX.Y.Z is already tagged: bump the version on main`, `vX.Y.Z is not above vA.B.C, the highest version tagged`, `console.lock does not pin a release` or `console.lock pins vA.B.C, which does not share MAJOR.MINOR with vX.Y.Z`. Fix it on `main`; the pull request updates itself. |
| `ci` fails on a flake | "Re-run failed jobs": the same commit. No tag exists yet. |
| `ci` fails on a real defect | Fix it on `main`, open a new pull request from `main` into `release`, and merge it. The number is used again: nothing was published. |
| The upload fails half way | `publish` ends with `GitHub refused the release`, with a status other than 403 or 404, or none. A draft is left, and no tag. "Re-run failed jobs": `publish` deletes the draft and creates the release again. If it ends with `a draft of vX.Y.Z could not be deleted: nothing is published`, re-run it again. |
| A re-run after the release is public | "Re-run all jobs": `plan` answers `vX.Y.Z is already tagged at this commit: nothing to do`, `ci` and `build` are skipped, and `publish` finds the public release, prints `vX.Y.Z is already public: nothing to do` and writes nothing. A re-run of `publish` alone does the same. |
| `main` moves on during the run, whatever it changes | Nothing: the release is cut from the merge commit on `release`. |
| `publish` ends with `GitHub refused the release (HTTP nnn): nothing is published` | See "`GitHub refused the release`" above. |
| Two merges close together | The second run waits for the first. The first stops at `publish` with `release has moved on from this commit: nothing is published`; the second publishes. |
| A wrong branch, a squash or a direct commit lands on `release` | `plan` refuses, with `the head of release is not a merge commit of main: merge the pull request with "Create a merge commit"`, `the merged branch is not main` or `release holds content that main does not`; nothing is tagged. Every later merge fails too (`release holds content that main does not`) until `release` is reset: disable the ruleset "release branch", force-push `release` back to the last tagged merge commit (before the first release through this flow, `3543c62`, the commit the branch starts at), and enable the ruleset again. A reset to a tagged commit starts a run that ends green with `nothing to do`; a reset to `3543c62` starts none. |
| A `v*` tag was pushed by hand | **Onto a v1 commit** (all of `main` before v2 was merged into it, and `3543c62`): v1's release workflow, which that commit carries, publishes a v1 build as a full release and as Latest, with none of these checks. Cancel that run at once; if it published, delete the release and release the next PATCH. **Onto the head of `release`:** `plan` answers `nothing to do`, and `publish` fails with `tagged at this commit but has no release`. **Anywhere else:** `plan` refuses that number for ever (`vX.Y.Z is already tagged: bump the version on main`). In the last two cases, delete the stray tag on GitHub (disable the ruleset "release tags" for that one deletion, then enable it again) and use "Re-run all jobs", or bump past the number. A run that was going while the tag was deleted fails with `vX.Y.Z was tagged when the run began and is not now: re-run all jobs`: do that. |
| A file is missing after publication | It cannot happen silently: `build` and `publish` both compare the files with the expected list first. If it happens, withdraw the candidate and release the next PATCH. With immutable releases on, GitHub refuses any upload after publication anyway. |
| A candidate is bad | Delete the release (Delete in the Releases page, or `gh release delete vX.Y.Z --yes`) and **keep the tag**. Fix it on `main` and release the next PATCH. Never move or re-create a tag. Never pass `--cleanup-tag`: the ruleset "release tags" refuses the tag's deletion, so the call deletes the release and then fails. A later re-run of that release's run fails in `publish` with `tagged at this commit but has no release`. Once immutable releases are on, the number is burned on GitHub too: the tag of a deleted immutable release can never be used again. |
| The server is promoted before the console | Nothing prevents it. Promote the console. |
| "Latest" did not move on promotion | Edit the release and tick "Set as the latest release". `Promoted` fails with `vX.Y.Z is promoted but Latest is …: edit the release, tick "Set as the latest release", then run this again` after retrying for about 25 seconds; then run it again: Actions → Promoted → Run workflow, with the tag. |
| The promotion started no `Promoted` run | Actions → Promoted → Run workflow, with the tag. |
| A hotfix | Fix it on `main`, bump the PATCH, and release. What is half done on `main` ships with it or is reverted first. |
| An old release run is re-run while a newer run waits | The re-run takes the waiting place and the newer run is cancelled. Do not re-run an old release run while another is queued. If it happened: when no release run is going, use "Re-run all jobs" on the cancelled run. |
| The merge commit's message holds `[skip ci]`, `[ci skip]`, `[no ci]`, `[skip actions]` or `[actions skip]` | GitHub starts no Release run: nothing is published, and there is no run to re-run. Keep the Merge button's message. The cure is the next merge into `release`: a new commit on `main`, then a new release pull request. The same markers in the last commit message on `main` stop `release-gate` from running, and a required check that never reports blocks the merge: keep ordinary commit messages on `main` too; the cure is a new commit on `main`. |

Do not draft a release by hand in the Releases page for a version you will
release: the release run deletes every draft of its tag just before it
publishes, and a draft published by hand in that second can be deleted with
it. Edit the notes after publication instead.

#### What the workflows do

`.github/workflows/release.yml` (Release) runs on every push to `release`.
Runs go one at a time: a running release is never cancelled, a later run
waits, and a still newer one takes the waiting one's place.

- `plan` runs `scripts/release/plan.sh` on the merge commit, and refuses in
  seconds a release that must not be cut. When the commit already carries
  the version's tag, it answers `nothing to do`, and `ci` and `build` are
  skipped.
- `ci` runs `ci.yml` on the merge commit, every job but `coverage` (`test`
  runs the same suite).
- `build` makes the archives, `SHA256SUMS` and the notes with a read-only
  token (`scripts/release/build.sh`). It builds `openstreamer` for every
  platform, stamped with the bare version, and packs the two `ostranscoder`
  bundles that `ci` built and tested in this run, as they are.
- `publish`, the one job that may write, checks again what can have changed
  since `plan`, then creates the tag and the pre-release with one
  `gh release create` (`scripts/release/publish.sh`). When `plan` answered
  `nothing to do`, it only checks that the tag has a public release, and
  fails when it has none.

`.github/workflows/release-gate.yml` runs its job `release-gate`
(`plan.sh --pr`) on every pull request into `release`, on the pull
request's test merge commit. A pull request into `release` runs it alone,
never `ci.yml`, which runs on pull requests into `main` and `rebuild`.
`.github/workflows/promoted.yml` (Promoted) runs its job `check`
(`scripts/release/promoted.sh`) when a release is promoted, or by hand with
a tag, then its job `docs`, which publishes the docs of every promoted
release (`.github/workflows/docs.yml`). By policy no job edits, promotes or deletes a published release:
`publish` deletes only the drafts of its own tag, just before it creates,
and promotion is the user's act.

Actions → Release → Run workflow is a rehearsal: it publishes nothing.
`plan` checks the version and the console lock, `ci` and `build` run as in
a release, and `rehearse` says, with a read-only token, what a real run
would do. Until v2 is in `main`, pick the branch `rebuild` in Run
workflow's list (`gh workflow run release.yml --ref rebuild`): `main`'s
Release is v1's.

A development build is never mistaken for a release: `make openstreamer`
stamps `vX.Y.Z-dev+<commit>` (the first 12 hex digits of HEAD, with
`.dirty` when the work tree differs), or `vX.Y.Z-dev+unknown` outside a git
checkout of this repository, and a plain `go build` prints `dev`.
`openstreamer -version` prints it.

`make test-release` runs the release scripts' tests
(`scripts/release/*.test.sh`); `make test` runs them too
(`internal/release`), with the workflows' shape tests and the tests of this
section. `lib.sh`, `plan.sh`, `publish.sh`, `fake-gh.sh` and `testlib.sh`
under `scripts/release/` are the console repository's, byte for byte: a
change is made there first, with `shared.sha256`, and copied here.
`shared.test.sh` checks the copies on every pull request.

### Metrics and logs

`/metrics` on the API listener is in the Prometheus text format and needs a
viewer. Scrape it with `basic_auth`:

```yaml
scrape_configs:
  - job_name: openstreamer
    basic_auth:
      username: grafana
      password_file: /etc/prometheus/openstreamer-password
    static_configs:
      - targets: ["127.0.0.1:8081"]
```

Two series exist only with SRTP:

- `openstreamer_output_srtcp_dropped_total{output="rtsp",reason}`, present
  (at 0) only while `server.rtsp.srtp` is on: RTCP from the players of SRTP
  sessions that was dropped, server-wide. `reason` is `auth` (failed
  authentication, or sent as one of the session's own SSRCs: the server's
  own report coming back), `replay`, or `plain` (a plain receiver report,
  which ffmpeg sends). An empty datagram on the RTCP port, a player's NAT
  punch, is ignored and counted nowhere.
- `openstreamer_stream_input_srtp_dropped_total{stream,reason}`, present
  only while the stream's active input is an RTSP pull with an SRTP media:
  its RTP and RTCP packets that were dropped. `reason="auth"` counts failed
  authentication, which includes a packet too malformed to carry a tag, an
  authentic packet of a ninth SSRC, a complete plain SR or RR on an SRTP
  track, and RTCP sent as the reader's own SSRC; `reason="replay"` counts
  replays. It counts from zero for every reader, so it starts again at each
  failover and reopen. A key that is wrong for every SRTP media of the
  source never feeds it, since such an input yields no frame and never
  becomes active: it shows only in the stream's `last_error`. A key that is
  wrong for one media while another authenticates does feed it: that one bad
  track shows as a steady `reason="auth"` count.

Logs go to stderr as JSON, one object per line with `time`, `level`, `msg`
and attributes such as `stream`, `input` and the error;
`server.log.format: text` gives `key=value` lines for a terminal. The API
logs one line per request (`api: request`: method, route pattern, status,
duration, remote address and user), never a header, a query or a body.
URLs are redacted, and attributes named like a secret are masked.
