---
title: Config file
description: Every key of the config file, with its type, its default and how a change is applied.
type: reference
audience: [operators]
---

The server reads all of its configuration from one YAML file, named by `openstreamer -config`.
This page lists every key of that file as a dotted path: `streams.inputs.url` is the `url` of an entry of `inputs` in an entry of `streams`.
[Configuration](../concepts/configuration.md) explains how the file is read and applied, and [Reload the config](../how-to/reload-the-config.md) applies an edit made by hand.

Each entry states three things, and a secret states a fourth:

- **Type:** the YAML value the key takes.
- **Default:** the value in force when the key is absent, or `none`.
- **Applies:** how a change of the key reaches the running server, in the values of the table below.
- **Secret:** `write-only` marks a key whose value no response shows. Every response shows `xxxxx` in its place, and `xxxxx` written back keeps the stored value.

## Applies values

| Value | What a change does |
|---|---|
| `restart` | The server reads the key at start only. A change is stored, the key is listed in `restart_required`, and the running server keeps the old value until it starts again. |
| `live` | The change is applied without a restart. On a running stream, no output session ends and the transcoder is not restarted. A key of a media listener replaces that one listener: what plays on it ends, and no stream is touched. |
| `metadata` | A stream's key: only what the stream is called or described by is stored. Nothing that runs reads it, so nothing is touched. |
| `outputs` | A stream's key: only the stream's outputs are edited, in place. The outputs that did not change keep their viewers. |
| `rebuild` | A stream's key: the stream is torn down and built again, and its viewers reconnect. |
| `stopped` | A stream's key: the stream is torn down and not built again. It stays in the config. |
| `started` | A stream's key: a stream that did not run is built. |
| `deleted` | A stream's key: the stream is torn down, and its name is gone from the config. |
| `created` | A stream's key: a stream is added under a new name, and built unless it is disabled. |

The value of a stream's key is also what the API answers for that stream after an edit.
Most keys cause one of `outputs`, `live` and `rebuild`. `metadata` belongs to `streams.title`, `streams.description` and `streams.tags`, and the last four values to `streams.disabled` and `streams.name`.
A stream that did not change is not touched, whatever else the edit changes.

## The file

The file is one YAML document of at most 4 MiB. On Unix its mode is 0600, or the server does not start.

The server decodes it strictly:

- An unknown key is an error, and so is a key written twice.
- Anchors, aliases and merge keys are refused.
- A number is a plain decimal integer: `720`, never `0720`, `720.0` or `0x2d0`. Only a key whose type is `number` takes a fraction, such as `2.5`.
- Text that looks like a number is quoted: a stream named `007` is written `"007"`.

### `version`

The version of the file's format. The only value is `1`, and a file with another value is refused.

- **Type:** integer
- **Default:** none; the key is required
- **Applies:** `live`: the server checks it at every apply

## `server`

The listeners, the TLS certificate, the transcoder, the assets directory and logging.

Two parts of this section are applied while the server runs: `server.log.level`, and the media listeners, which are the keys of `server.http`, `server.rtmp`, `server.rtsp` and `server.srt`.
An edit that changes a media listener opens, closes or replaces that one listener at once. The other listeners, every stream and every recording go on.
What plays on or publishes to a listener that closes ends with the reason `listener_closed`.
An address that cannot be bound refuses the whole edit with `422 invalid_config`, which names the key, and the listener in force stays.
[Change a listener](../how-to/reload-the-config.md#change-a-listener) has the steps and the rules.

Every other key of this section is read at start only: `server.api`, so that an edit never takes the API from the operator who makes it, the paths of `server.tls`, `server.transcoder.binary`, `server.assets_dir` and `server.log.format`.
An edit that changes one of them is stored, and the key is listed in `restart_required` until the server starts again.
A TLS listener and `server.rtsp.srtp` need the certificate the server started with: in a server that started without `server.tls` they wait for a restart too.

A listen address is `host:port` with a port from 0 to 65535. The host may be empty, which listens on every address.
A port of 0 lets the system choose, and it chooses again each time the listener is replaced.

### `server.tls.cert_file`

The certificate that every TLS listener presents: a PEM file that may hold the chain after the certificate.
It needs `server.tls.key_file`, and each `tls_listen` key needs the pair.
At start the file must exist and be a regular file.

The content of the two files is the one part of this section that is live.
The server reads the pair again every 30 s, on `SIGHUP` and on `POST /api/v1/reload`.
A pair that does not load keeps the certificate in force.

- **Type:** string, a file path
- **Default:** none: no TLS
- **Applies:** `restart`

### `server.tls.key_file`

The private key of `server.tls.cert_file`, as a PEM file. It needs `server.tls.cert_file`.
On Unix, a key file that its group or others can read gets one warning at start.

- **Type:** string, a file path
- **Default:** none: no TLS
- **Applies:** `restart`

### `server.http.listen`

The address of the media listener. It serves HLS, DASH and HTTP-TS under `/live/`, and recordings under `/dvr/`.

- **Type:** string, a listen address
- **Default:** `:8080`
- **Applies:** `live`. The listener is replaced on the new address, and its HTTP-TS responses end; an HLS or a DASH player goes on once it asks the new address. The listener is never off: an absent key is the default address.

### `server.http.tls_listen`

A second media listener that serves the same paths over HTTPS. It needs the `server.tls` pair.
Its value may not equal `server.http.listen`, unless the port is 0.

- **Type:** string, a listen address
- **Default:** none: no HTTPS listener
- **Applies:** `live` in a server that started with a certificate, `restart` in one that started without. The HTTPS listener opens, closes or moves, without the plain one.

### `server.api.listen`

The address of the API listener, over plain HTTP. It serves the API, `/metrics`, the profiling routes, the console and this documentation.
Keep it on loopback: Basic credentials cross plain HTTP unencrypted. Use `server.api.tls_listen` to reach the API from the network.

- **Type:** string, a listen address
- **Default:** `127.0.0.1:8081`
- **Applies:** `restart`

### `server.api.tls_listen`

A second API listener that serves the same routes over HTTPS. It needs the `server.tls` pair.
Its value may not equal `server.api.listen`, unless the port is 0.

- **Type:** string, a listen address
- **Default:** none: no HTTPS listener
- **Applies:** `restart`

### `server.api.cors.origins`

The origins whose pages may call the API from a browser, such as a console on another host.
An empty or absent list turns CORS off, and the API then sends no `Vary` and no `Access-Control-*` header.

Each origin is `*` or `scheme://host[:port]`, written exactly as a browser sends it in an `Origin` header:

- the scheme is `http` or `https`;
- the host is in lower case, an IPv4 address is a dotted quad, and an IPv6 address is in brackets;
- the port is left out when it is the scheme's default;
- there is no path (not even `/`), no query, no fragment and no user name.

The list holds at most 16 origins, none repeated. `*` allows every origin and must be the only entry.

- **Type:** list of strings
- **Default:** none: CORS is off
- **Applies:** `restart`

### `server.api.cors.methods`

The methods that a preflight allows. Only the API's own methods may be listed, as written here, none repeated.
An empty list takes the default.

- **Type:** list of strings
- **Default:** `GET`, `HEAD`, `PUT`, `DELETE`, `POST`
- **Applies:** `restart`

### `server.api.cors.headers`

The request headers that a preflight allows: header names, none repeated, compared without case.
`Authorization` and `X-Requested-By` are always allowed, whatever the list holds.
An empty list takes the default.
The list holds names, not values, so responses show it as written.

- **Type:** list of strings
- **Default:** `Authorization`, `If-Match`, `If-None-Match`, `Content-Type`
- **Applies:** `restart`

### `server.api.cors.expose_headers`

The response headers that a page on a listed origin may read: header names, none repeated, compared without case.
An empty list takes the default.
Add `Retry-After` for a console on another origin, so that it can read how long a 429 answer asks it to wait.

- **Type:** list of strings
- **Default:** `ETag`
- **Applies:** `restart`

### `server.api.cors.credentials`

`true` lets a page send the browser's own cookies or remembered login with its requests.
It is refused while `server.api.cors.origins` holds `*`. The console does not need it.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `restart`

### `server.api.cors.max_age_sec`

How long a browser may cache a preflight answer, in seconds, from 0 to 86400. `0` means that a preflight is not cached.

- **Type:** integer
- **Default:** `600`
- **Applies:** `restart`

### `server.api.console`

Turns the embedded console on or off on both API listeners.
With `true`, the console is served under `/console/`, and `/` redirects to it.
With `false`, those paths answer as any unknown path of the API does.

- **Type:** boolean
- **Default:** `true`
- **Applies:** `restart`

### `server.api.docs`

`server.api.docs` turns `/docs` on or off on both API listeners. It is `true` by default.
With `false`, `/docs` and every path under it answer as any unknown path of the API does, none of the docs' headers is sent, and the site is never built.
A change takes effect at a restart (`restart_required`).

With `true`, the API listeners serve this documentation under `/docs/`. Its pages ask for no login and do not show the server's version.

- **Type:** boolean
- **Default:** `true`
- **Applies:** `restart`

### `server.rtmp.listen`

The address of the shared RTMP listener. It serves the RTMP output of every stream, and RTMP publishers connect to it.
An empty value turns the plain listener off.
A stream may turn on its `rtmp` output only while `server.rtmp.listen` or `server.rtmp.tls_listen` is set.

- **Type:** string, a listen address
- **Default:** none: no RTMP listener
- **Applies:** `live`. The listener opens, closes or moves; its players and publishers end.

### `server.rtmp.tls_listen`

The address of the RTMPS listener, which serves what the RTMP listener serves, over TLS. It needs the `server.tls` pair.
Its value may not equal `server.rtmp.listen`, unless the port is 0.

- **Type:** string, a listen address
- **Default:** none: no RTMPS listener
- **Applies:** `live` in a server that started with a certificate, `restart` in one that started without. The RTMPS listener opens, closes or moves, without the plain one; its players and publishers end.

### `server.rtmp.app`

The app that both RTMP listeners serve streams under. A player asks for `<app>/<name>`: the app, a slash and the stream's name, as in `live/cam1`.
It may not start or end with a slash.

- **Type:** string
- **Default:** `live`
- **Applies:** `live`. Both RTMP listeners stay open and take the new app; their players and publishers end, and come back under the new app.

### `server.rtsp.listen`

The address of the shared RTSP listener. It serves the RTSP output of every stream, and RTSP publishers connect to it.
An empty value turns the plain listener off.
A stream may turn on its `rtsp` output only while `server.rtsp.listen` or `server.rtsp.tls_listen` is set.

- **Type:** string, a listen address
- **Default:** none: no RTSP listener
- **Applies:** `live`. The RTSP server is replaced with both of its listeners; its players and publishers end.

### `server.rtsp.tls_listen`

The address of the RTSPS listener, which serves what the RTSP listener serves, over TLS. It needs the `server.tls` pair.
Its value may not equal `server.rtsp.listen`, unless the port is 0.
Without `server.rtsp.srtp`, RTP is interleaved on the TLS connection.

- **Type:** string, a listen address
- **Default:** none: no RTSPS listener
- **Applies:** `live` in a server that started with a certificate, `restart` in one that started without. The RTSP server is replaced with both of its listeners; its players and publishers end.

### `server.rtsp.app`

The app that both RTSP listeners serve streams under: the path of a player's URL is `<app>/<name>`, as for RTMP.
It may not start or end with a slash.

- **Type:** string
- **Default:** `live`
- **Applies:** `live`. The RTSP server is replaced with both of its listeners; its players and publishers end.

### `server.rtsp.udp`

`true` binds one pair of UDP ports, so that an RTSP session may carry RTP over UDP. Without it, RTP is interleaved on the TCP connection.
It needs `server.rtsp.listen`, or `server.rtsp.tls_listen` together with `server.rtsp.srtp`.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `live`. The RTSP server is replaced with both of its listeners; its players and publishers end.

### `server.rtsp.srtp`

`true` puts every session of the RTSPS listener under SRTP, with keys carried inside TLS. The plain listener never carries SRTP.
It needs `server.rtsp.tls_listen`.
With `server.rtsp.udp` and both listeners set, `listen` and `tls_listen` must name the same host, because one pair of UDP ports serves both.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `live` in a server that started with a certificate, `restart` in one that started without. The RTSP server is replaced with both of its listeners; its players and publishers end.

### `server.srt.listen`

The address of the shared SRT listener, a UDP address. It serves the SRT output of every stream, and SRT publishers connect to it.
An empty value turns it off. A stream may turn on its `srt` output only while this key is set.
Its host is an IP address or empty: a host name is refused.

- **Type:** string, a listen address
- **Default:** none: no SRT listener
- **Applies:** `live`. The listener opens, closes or moves; its receivers and publishers end.

### `server.srt.app`

The app that the SRT listener serves streams under: a player's `streamid` is `<app>/<name>`, the app, a slash and the stream's name.
It may not start or end with a slash.

- **Type:** string
- **Default:** `live`
- **Applies:** `live`. The listener is replaced on its port; its receivers and publishers end.

### `server.srt.latency_ms`

The latency of the SRT listener, in milliseconds, from 1 to 65535.

- **Type:** integer
- **Default:** `120`
- **Applies:** `live`. The listener is replaced on its port; its receivers and publishers end.

### `server.transcoder.binary`

The `ostranscoder` executable, which encodes the renditions and takes the thumbnails.
When the key is absent, the server looks once, at start, for `ostranscoder` next to its own executable.
A file named here must exist at start, be a regular file and, on Unix, be executable.
At start the server also asks the executable which encoders it has, and refuses a rendition whose software encoder is missing. [Transcoding](../concepts/transcoding.md#the-process) says when.
Restart the server after you replace the executable.

- **Type:** string, a file path
- **Default:** none: `ostranscoder` next to the server's executable
- **Applies:** `restart`

### `server.assets_dir`

The directory of the watermark images and fonts that the API's asset routes manage.
A directory named here must exist at start.
No other path of the config may lie inside it or contain it.

- **Type:** string, a directory path
- **Default:** none: no assets
- **Applies:** `restart`

### `server.log.level`

The lowest level that the server logs: `debug`, `info`, `warn` or `error`.

- **Type:** string
- **Default:** `info`
- **Applies:** `live`. The next line is judged by the new level.

### `server.log.format`

The format of the log lines: `json` or `text`.

- **Type:** string
- **Default:** `json`
- **Applies:** `restart`

## `users`

The users of the API: a list of at most 64 entries, with at least one editor.
A changed section replaces the whole set of users at once. The next request is checked against the new users, and the logins that the server remembered are forgotten.

### `users.name`

The name the user signs in with. It matches `^[a-z0-9][a-z0-9._-]{0,31}$` and is unique.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `live`: the apply replaces the set of users

### `users.role`

What the user may do:

- `viewer` reads streams, status, sessions and metrics.
- `editor` also writes, reads and writes the config, kicks sessions, mints play and publish tokens, and reaches the profiling routes.
- `token` mints play tokens and does nothing else.

The config needs at least one `editor`, and a `token` user is not one.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `live`: the apply replaces the set of users

### `users.password`

The hash of the user's password, as `openstreamer hash-password` prints it. The file never holds the password itself.
The hash must have exactly 600000 iterations.
A write through the API that sends the mask keeps the stored hash of the user with the same `name`, wherever the user stands in the list. For a new or a renamed user, send a hash: the mask is refused.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `live`: the apply replaces the set of users
- **Secret:** write-only

### `users.streams`

The only streams the user may mint tokens for: 1 to 1000 stream names, none repeated.
Without the key the user may mint for every stream, and an empty list is refused.
A name need not be a stream of the config. The list limits minting alone: an editor with one still edits every stream.

- **Type:** list of strings
- **Default:** none: every stream
- **Applies:** `live`: the apply replaces the set of users

## `sessions`

Play and publish sessions, and the tokens that open them.
The section is applied by every apply, without a restart, and is never listed in `restart_required`.

### `sessions.token_secret`

The key that play and publish tokens are signed with: 16 to 256 bytes of printable ASCII without the space.
Without it no token verifies, and the server refuses a stream with `outputs.play_auth`, a `publish://` input, and a template with `publish_auth`.
A value that starts with `replace-with` is refused.

A new secret makes every token signed with the old one invalid from the next request.

- **Type:** string
- **Default:** none: no tokens
- **Applies:** `live`: the server refuses a token signed with the old secret from the next request
- **Secret:** write-only

### `sessions.idle_timeout_sec`

How long an HLS or DASH viewer may ask for nothing before its session ends, in seconds, from 5 to 3600. `0` is the default.
A viewer of long segments has more time, since it asks less often: a session never ends before twice the longest segment of its stream.

- **Type:** integer
- **Default:** `30`
- **Applies:** `live`: a shorter time counts from the next check of the idle sessions

### `sessions.trusted_proxies`

The reverse proxies whose `X-Forwarded-For` header names the client on HLS, DASH and HTTP-TS: at most 64 networks in CIDR form, such as `192.0.2.0/24`.
A bare address, a host name, a network with bits set past its length and a repeat are refused.
With an empty list the server reads no such header.

> **Caution:** List only your own proxies, as narrowly as you can. A client that connects from inside a listed network chooses the address it is counted and kicked under.

- **Type:** list of strings
- **Default:** none: the header is not read
- **Applies:** `live`: the server reads the header by the new list from the next request

### `sessions.max_token_ttl_sec`

The longest lifetime of a token that the API mints, in seconds, from 1 to 86400. `0` is the default.

- **Type:** integer
- **Default:** `86400`
- **Applies:** `live`: it limits the next token that the API mints

### `sessions.max_players_per_stream`

The most players of one served name on one listener, at least 1, or `-1` for no limit. `0` is refused.
A rendition, such as `cam1_720`, is a name of its own.

The three player limits cover the outputs whose players hold a connection: HTTP-TS, RTMP, RTSP and SRT.
HLS and DASH viewers hold none, and are not counted; neither are publishers and the recordings.
This limit and `max_players_per_address` count on each listener apart: RTMP, RTMPS, RTSP, RTSPS, SRT, HTTP and HTTPS.

Without a key, HTTP-TS has no limit of that kind, and the other listeners have the default. A key that is set limits HTTP-TS too, even when its value is the default.

A player over a limit is refused before it plays, and may try again. [Limit the players](../how-to/limit-players.md) lists each output's answer.

- **Type:** integer
- **Default:** `256`, and none on HTTP-TS
- **Applies:** `live`: the next player is judged by the new limit, and a lower one ends nobody

### `sessions.max_players_per_address`

The most players of one client address on one listener, at least 1, or `-1` for no limit. `0` is refused.
An IPv6 address counts by its /64. It covers the outputs, and counts the listeners, as `max_players_per_stream` does.

On HTTP-TS behind a reverse proxy, the address is the viewer's only when `trusted_proxies` lists the proxy. Otherwise every viewer has the proxy's address and counts under it.

- **Type:** integer
- **Default:** `64`, and none on HTTP-TS
- **Applies:** `live`: the next player is judged by the new limit, and a lower one ends nobody

### `sessions.max_players`

The most players on the whole server, every listener together, at least 1, or `-1` for no limit. `0` is refused.
It covers the outputs that `max_players_per_stream` does. Without the key, HTTP-TS players are neither limited nor counted; with it, they count as the others do.

- **Type:** integer
- **Default:** `5120`, and none on HTTP-TS
- **Applies:** `live`: the next player is judged by the new limit, and a lower one ends nobody

### `sessions.geoip_db`

The MaxMind DB of country data, a `.mmdb` file such as GeoLite2 Country or GeoIP2 Country, that the country rules of playback policies look a client's address up in.
With it, each session record and `session.*` event also names the `country` of the client's address, looked up when the session starts.
It is an absolute, clean path to a regular file of at most 268435456 bytes (256 MiB), and no other path of the config may contain it.
The server reads the whole file into memory, and checks that it is a MaxMind DB with country codes.

An apply reads the file again when its path, size or modification time changed, so a reload after you replace the file takes the new one.
An apply that cannot read it is refused with one of these errors, none of which shows the path, and the DB in force stays:

- `sessions.geoip_db: must be an absolute path`, and the same key's `must be a clean absolute path` or `holds a control byte`
- `sessions.geoip_db: the file cannot be read`
- `sessions.geoip_db: the file is larger than 268435456 bytes`
- `sessions.geoip_db: not a MaxMind DB with country data`

At start, a file that cannot be read is one entry of `load_errors`, and the server runs without a DB until a reload reads it.
Meanwhile every playback policy with a country rule, allow or deny, refuses every play request with the reason `geoip_unavailable`: a deny list never fails open.

- **Type:** string
- **Default:** none: no country lookups
- **Applies:** `live`: the next apply reads a changed file

## `vod`

The VOD mounts: a list of at most 64 named directories of video files.
A stream reads a file of a mount as an input, written `<mount>://<path>`, and the API's VOD routes list, upload, serve and delete the files.

The section is applied with the streams, as one edit, without a restart.
An edit that removes a mount is refused while a stream that the edit leaves running reads the mount.

### `vod.name`

The name of the mount, which is the scheme of its input URLs. It matches `^[a-z][a-z0-9-]{0,31}$` and is unique.
It may not be an input scheme, such as `http` or `srt`, or a name kept for a later one.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `live`: the mounts change with the streams, in one edit

### `vod.path`

The directory of the mount: an absolute, clean path of at most 4096 bytes.
On Unix it may not be, contain or lie inside one of the system directories `/etc`, `/sys`, `/proc`, `/boot`, `/root`, `/dev` and `/run`.
Two mounts may share or nest directories. No other path of the config may lie inside a mount or contain it.

The server does not look at the directory when it reads the config. A mount whose directory is missing is not available, and it works as soon as the directory is there.

- **Type:** string, a directory path
- **Default:** none; the key is required
- **Applies:** `live`: the mounts change with the streams, in one edit

## `webhooks`

Where the server sends its [events](events.md): HTTP receivers and local files.

### `webhooks.file_root`

The directory that every file target writes in: an absolute, clean path that is not the root directory. A file target needs it.
No other path of the config may lie inside it or contain it.

A change is stored and listed in `restart_required`. Until the restart, file targets write inside the directory the server started with.

- **Type:** string, a directory path
- **Default:** none: no file targets
- **Applies:** `restart`

### `webhooks.targets.name`

The name of the target, which labels it in the metrics and the status. It matches `^[a-z0-9][a-z0-9._-]{0,31}$` and is unique.
The section holds at most 32 targets, and each has exactly one of `url` and `file`.

Every apply applies the targets. A new target starts at once, a removed one drops the events it held, and a changed one keeps its queue.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `live`: a target under a new name is a new target, and the old one drops the events it held

### `webhooks.targets.url`

The address of an HTTP target, which gets each batch of events as a `POST`: an `http` or `https` URL with a host and no fragment, of at most 2048 bytes.

Responses show the URL with its secret parts as `xxxxx`: the password of its user information, and the value of a query pair with a secret name, such as `token=` or `key=`.
The mask written back keeps the stored part while the rest of the URL is the same.
Outside the config text, the server shows a webhook URL as its scheme, host and port alone.

- **Type:** string
- **Default:** none
- **Applies:** `live`: the events the target holds go to the new address

### `webhooks.targets.file`

The file of a file target, which gets each event as one JSON line: an absolute, clean path strictly inside `webhooks.file_root`.
Two targets may not name one file, nor may one name a rotated file of another.

- **Type:** string, a file path
- **Default:** none
- **Applies:** `live`: the events the target holds go to the new file

### `webhooks.targets.secret`

The HMAC key that signs each request of an HTTP target: 16 to 1024 bytes of printable ASCII, with no space at either end.
Without it the requests are not signed. A file target refuses the key.
The mask written back keeps the stored key while the target's `url` keeps its scheme, host and port.

- **Type:** string
- **Default:** none: the requests are unsigned
- **Applies:** `live`: the next attempt is signed with the new key
- **Secret:** write-only

### `webhooks.targets.headers`

Headers sent with every request of an HTTP target: at most 16 names, each with its value.
The names follow the rules of `streams.inputs.headers`. `Content-Type`, `User-Agent`, `X-Requested-By` and every name that starts with `X-OpenStreamer-` are refused too, because the server sets them.
Responses show the names, and `xxxxx` for each value. The mask written back keeps the stored value while the target's `url` is the same text.

- **Type:** map of strings to strings
- **Default:** none
- **Applies:** `live`: the next attempt carries the new headers
- **Secret:** write-only

### `webhooks.targets.events`

The events the target gets: at most 64 entries, none repeated. An entry is an event type, such as `input.switched`, a family, such as `stream.*`, or `*`.
Without the key, or with `*`, the target gets every event but the `session.*` family, which a target gets only by naming it.

- **Type:** list of strings
- **Default:** none: every event but `session.*`
- **Applies:** `live`: the target keeps the events it holds

### `webhooks.targets.streams`

The streams whose events the target gets: at most 256 stream names, none repeated. A name need not be a stream of the config.
Events that belong to no stream always pass.
[`except_streams`](#webhooks.targets.except_streams) names the ones to leave out instead.

- **Type:** list of strings
- **Default:** none: every stream
- **Applies:** `live`: the target keeps the events it holds

### `webhooks.targets.except_streams`

The streams whose events the target does not get: at most 256 stream names, none repeated. A name need not be a stream of the config.
Events that belong to no stream always pass.
The key is refused together with `streams`.

- **Type:** list of strings
- **Default:** none: no stream is left out
- **Applies:** `live`: the target keeps the events it holds

### `webhooks.targets.timeout_sec`

The limit of one delivery attempt of an HTTP target, in seconds, from 1 to 60. `0` is the default.

- **Type:** integer
- **Default:** `10`
- **Applies:** `live`: the target keeps its queue

### `webhooks.targets.batch_max`

The most events in one request of an HTTP target, from 1 to 1000. `0` is the default.

- **Type:** integer
- **Default:** `100`
- **Applies:** `live`: a lower value shrinks a batch that is retried

### `webhooks.targets.batch_wait_ms`

How long an event that finds the queue empty waits for others to join its request, in milliseconds, from 1 to 60000. `0` is the default.
It applies to HTTP targets only.

- **Type:** integer
- **Default:** `1000`
- **Applies:** `live`: the target keeps its queue

### `webhooks.targets.queue`

How many events the server holds for the target while it is slow or down, from 1 to 100000. `0` is the default.
When the queue is full, the oldest events are dropped first.

- **Type:** integer
- **Default:** `10000`
- **Applies:** `live`: a lower value drops the oldest events over it

### `webhooks.targets.max_attempts`

How many times the server tries one batch before it drops the batch, from 1 to 1000. `0` is the default.

- **Type:** integer
- **Default:** `20`
- **Applies:** `live`: a batch keeps the attempts it has used

### `webhooks.targets.max_bytes`

The size at which a file target rotates its file, in bytes, from 1048576 (1 MiB) to 1099511627776 (1 TiB). `0` is the default.

- **Type:** integer
- **Default:** `104857600` (100 MiB)
- **Applies:** `live`: the target keeps its queue

### `webhooks.targets.keep`

How many rotated files a file target keeps, from 1 to 50. `0` is the default.
The rotated files are named after the target's file, with `.1` for the newest.

- **Type:** integer
- **Default:** `5`
- **Applies:** `live`: the target keeps its queue

### `webhooks.targets.disabled`

`true` keeps the target in the config and gives it no queue and no metrics.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `live`: a target that is turned off drops the events it held

## `dvr`

Where the recordings are kept. Which streams record, and for how long, is each stream's `streams.dvr.retention_hours`.

### `dvr.dir`

The directory of the recordings: an absolute, clean path that is not the root directory and holds no control character.
The server creates it at start. No other path of the config may lie inside it or contain it.
Without the key no stream records.

A change is stored and listed in `restart_required`. Until the restart the server records into the directory it started with.

- **Type:** string, a directory path
- **Default:** none: DVR is off
- **Applies:** `restart`

## `streams`

The streams: a list of at most 1000 entries.
A stream that names a template takes each unit it leaves out from that template, as [Inheritance](inheritance.md) lists.
The file keeps each stream as it is written, and the server runs it with the template's units filled in.

The server judges each stream of an edit by what differs in the stream it runs, and applies the smallest change that covers it.

### `streams.name`

The name of the stream, which is part of every address it plays at. It matches `^[a-z0-9][a-z0-9-]{0,62}$`, is unique, and is not a Windows device name such as `con` or `nul`.

The name identifies the stream, so no edit renames one. An entry written under a new name is another stream.
The apply tears down the stream of the old name and builds one of the new name, and the answer lists the old name as `deleted` and the new one as `created`.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `deleted` and `created`: the stream of the old name ends, and one of the new name is built

### `streams.title`

A title for people, in any script. The name stays the identifier: no address, metric or log line holds the title.
It has at most 128 characters, none of them a control character, and is kept as it is written.
Quote a title that looks like a number, or that holds a character of YAML's own such as `#` or `: `.

A response hides the secret of a URL written in the title, as it does in `streams.inputs.url`. The text sent back as it was shown keeps the stored one.
A URL that the server cannot read, such as one with a `%` that starts no escape or a port that is no number, is shown as `xxxxx` whole. So is what follows it on its line, where that may belong to a secret of the URL. The rest of the text is shown.

A title is the stream's own: no template gives one, and a runtime stream has none.

- **Type:** string
- **Default:** none: no title
- **Applies:** `metadata`

### `streams.description`

A longer text for people, such as where the source comes from and whom to call. It has at most 1024 characters.
It may hold line breaks and no other control character. A block scalar (`|`) writes several lines.
It is kept, shown and owned as `streams.title` is.

- **Type:** string
- **Default:** none: no description
- **Applies:** `metadata`

### `streams.tags`

Words to find and group streams by: at most 16, none repeated, in the order they are written.
Each has 1 to 32 characters, with no comma and no control character. `HD` and `hd` are two tags.
They are kept, shown and owned as `streams.title` is.

- **Type:** list of strings
- **Default:** none: no tags
- **Applies:** `metadata`

### `streams.disabled`

`true` keeps the stream in the config and does not run it.
Setting it tears the stream down, and the API answers `stopped`. Clearing it builds the stream, and the API answers `started`.
While it is set, an edit of the stream's other keys runs nothing, and the API answers `stopped` for it too, or `metadata` when only the title, the description or the tags changed.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `stopped` or `started`: setting it ends the stream, and clearing it builds the stream

### `streams.template`

The name of the template the stream inherits from, which must be a template of the same config. A stream names at most one template.

A change is judged by what differs between the stream as it ran and as it runs now, each with its template's units filled in.

- **Type:** string
- **Default:** none: no template
- **Applies:** `outputs`, `live` or `rebuild`, by what the two templates give the stream

### `streams.inputs.url`

Where the input reads from. [Inputs](inputs.md) lists the URL forms.
A stream has 1 to 8 inputs once its template is filled in. The first one that works is used, and the next ones are fallbacks, in order.
`publish://` reads the stream's own publisher. A stream holds it at most once, and it needs `sessions.token_secret`.

The URL is at most 2048 bytes. Responses show it with its secret parts as `xxxxx`:

- the password of its user information;
- a user name that stands alone before the `@`, such as the interface of a `udp://` URL;
- the stream key of an RTMP URL, cut to its first two characters;
- the value of a query pair with a secret name, such as `passphrase=`, `token=` or `key=`.

The mask written back keeps the stored part while the rest of the URL is the same.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `live`: the input reconnects, and no other input does

### `streams.inputs.program`

The program to read from an MPEG-TS input that carries several, from 0 to 65535. `0` reads the first program.
It applies to the MPEG-TS inputs only, and the server refuses it on any other input.

- **Type:** integer
- **Default:** `0`
- **Applies:** `live`: the input reconnects

### `streams.inputs.pids`

The elementary streams of the program to keep: at most 32 PIDs, each from 0 to 8191, none repeated. An empty list keeps them all.
It applies to the same inputs as `streams.inputs.program`.

- **Type:** list of integers
- **Default:** none: every elementary stream
- **Applies:** `live`: the input reconnects

### `streams.inputs.headers`

Headers sent with every request of an `http`, `https` or `https+insecure` input, for an origin that wants a token: at most 16 names, each with its value.
A name is 1 to 64 bytes of an HTTP token. A value is 1 to 2048 bytes of visible ASCII, spaces and tabs, with no space or tab at either end.
The server refuses the names that frame a request or that the reader sets itself, such as `Host`, `Range` and every name that starts with `If-`.

Responses show the names, and `xxxxx` for each value. The mask written back keeps the stored value while the input's URL is the same.

- **Type:** map of strings to strings
- **Default:** none
- **Applies:** `live`: the input reconnects
- **Secret:** write-only

### `streams.inputs.timeout_sec`

How long one open of the input may take to deliver its first frame, in seconds, from 0 to 300. `0` is the default.
A change reconnects nothing: it counts from the input's next open.
An RTMP input (pull, listen or `publish://`) holds a session's first second of frames before it hands them on. They count as delivered, so a short `timeout_sec` does not fail an RTMP input that is sending; one that stops inside that second fails one stall limit after its last frame.

- **Type:** integer
- **Default:** `10`
- **Applies:** `live`

### `streams.layout`

The tracks the stream carries: `video`, `audio` or both, none repeated. An empty list is both.

- **Type:** list of strings
- **Default:** none: video and audio
- **Applies:** `rebuild`

### `streams.audio_language`

The language of the stream's audio, as a BCP 47 tag such as `vi` or `en-US`. The HLS master playlists and the DASH manifest carry it.
The server refuses it when `streams.layout` has no audio.

- **Type:** string
- **Default:** none: no language is declared
- **Applies:** `live`

### `streams.transcode.renditions.label`

The label of a rendition. The stream serves each rendition under the name `<name>_<label>`.
It follows the rule of `streams.name` and is unique in the stream.
A stream has at most 8 renditions, and an empty `renditions` list means no ladder: the source is served as it comes.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `rebuild`

### `streams.transcode.renditions.copy`

`true` makes the rendition a copy of the source's video, not an encode. A copy rendition sets nothing but its label.
A stream with a watermark cannot hold one.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `rebuild`

### `streams.transcode.renditions.codec`

The codec of the rendition's video: `h264`, `h265` or `av1`.
Not every output carries AV1: a stream with an `av1` rendition cannot turn on `httpts`, `srt` or `rtsp`, and the MPEG-TS form of HLS leaves the rendition out. [Outputs](outputs.md) lists what each output carries.

- **Type:** string
- **Default:** none: `h264`
- **Applies:** `rebuild`

### `streams.transcode.renditions.width`

The width of the encoded picture, in pixels: an even number up to 7680, and at least 2 for `h264` or 64 for `h265` and `av1`. `0` means that the width follows from the height and keeps the source's aspect ratio.
An encoded rendition sets `width`, `height` or both. With both, `resize_mode` says how the picture meets them.
A side that the server computes is rounded to an even number, and raised to the codec's minimum when it falls below it.

- **Type:** integer
- **Default:** `0`: the width follows from `height`
- **Applies:** `rebuild`

### `streams.transcode.renditions.height`

The height of the encoded picture, in pixels: an even number up to 4320, and at least 2 for `h264` or 64 for `h265` and `av1`. `0` means that the height follows from the width and keeps the source's aspect ratio.

- **Type:** integer
- **Default:** `0`: the height follows from `width`
- **Applies:** `rebuild`

### `streams.transcode.renditions.resize_mode`

How the source's picture meets the size of a rendition that sets both `width` and `height`. The server refuses it on a rendition that sets only one of them.

| Mode | The picture |
|---|---|
| `pad` | Keeps its aspect ratio inside the size, in the centre, with black around it. |
| `crop` | Keeps its aspect ratio and fills the size, and what goes over is cut off evenly. A [watermark](#streams.transcode.watermark.position) moves inside what is left. |
| `stretch` | Is scaled to the size, whatever its aspect ratio. |
| `fit` | Keeps its aspect ratio inside the size with nothing around it, so that one side may be smaller than asked. |

- **Type:** string
- **Default:** none: `pad`
- **Applies:** `rebuild`

### `streams.transcode.renditions.framerate`

The framerate of the rendition, from 1 to 120 frames per second: a whole number such as `25`, a fraction such as `30000/1001`, or one of `"23.976"`, `"29.97"` and `"59.94"`, which mean 24000/1001, 30000/1001 and 60000/1001.
In the config file, put quotes around a value with a decimal point.
A rate below the source's drops pictures evenly. A rate above the source's encodes at the source's rate, since no picture is ever repeated.
An encoder holds a fixed number of pictures before it writes one, so a very low rate comes out late: with `x264`, about 1 second at 25 frames per second, and nearly 5 seconds at 5. Below 6 frames per second, set `b_frames` to `0` as well: with B-frames the rendition can lose its first pictures.

- **Type:** string
- **Default:** none: the source's framerate
- **Applies:** `rebuild`

### `streams.transcode.renditions.bitrate_kbps`

The target bitrate of the rendition's video, in kilobits per second, above 0, and at most 100000 for `av1`. An encoded rendition needs it.

- **Type:** integer
- **Default:** none
- **Applies:** `rebuild`

### `streams.transcode.renditions.max_bitrate_kbps`

The peak bitrate of the rendition's video, in kilobits per second. `0` is the target bitrate.
An AV1 rendition, which `svtav1` encodes, takes no peak: SVT-AV1 encodes it with low delay, at a constant bitrate, the target, with a buffer of two seconds at the target.

- **Type:** integer
- **Default:** `0`: the value of `bitrate_kbps`
- **Applies:** `rebuild`

### `streams.transcode.renditions.b_frames`

The number of consecutive B-frames, from 0 to 3. `0` means none, and so does `-1`. Leave the key out for the default.
An `av1` rendition and an H.264 rendition with the `baseline` profile have no B-frames, so they take no number above 0.
An NVIDIA card may encode fewer than an `nvenc` rendition asks for, or none. The rendition then gets the most the card encodes, and counts in `bframes_capped` of the stream's status.

- **Type:** integer
- **Default:** `2`, or `0` with `av1` and with the `baseline` profile
- **Applies:** `rebuild`

### `streams.transcode.renditions.preset`

The encoder's preset, which trades speed for quality:

| Encoder | Presets | Default |
|---|---|---|
| `x264`, `x265` | `ultrafast`, `superfast`, `veryfast`, `faster`, `fast`, `medium`, `slow`, `slower`, `veryslow` or `placebo` | `veryfast` |
| `svtav1` | `0`, the slowest, to `13`, the fastest | `10` |
| `nvenc` | `p1`, the fastest, to `p7`, the slowest | `p4` |

A slow preset, `placebo` above all, may not keep up with a live stream.

- **Type:** string
- **Default:** none: the encoder's default, from the table
- **Applies:** `rebuild`

### `streams.transcode.renditions.encoder`

The encoder of the rendition: the software encoder of its codec, `x264` for `h264`, `x265` for `h265` or `svtav1` for `av1`, or `nvenc`, on an NVIDIA card, for any codec.
An `nvenc` rendition whose encoder cannot be opened is encoded by the codec's software encoder with its default preset, unless it sets `no_fallback`.
A card can also refuse a picture size that the codec allows, and the rendition then falls back in the same way. Each card has its own minimum size for each codec: a GTX 1650 refuses an H.265 picture of 64 by 64 pixels, and takes one of 66 by 64.

- **Type:** string
- **Default:** none: the codec's software encoder
- **Applies:** `rebuild`

### `streams.transcode.renditions.profile`

The profile of the rendition's codec: `high`, `main` or `baseline` for `h264`, `main` or `main10` for `h265`, and `main` for `av1`.
A `main10` rendition is encoded with 10 bits for each sample, and every other one with 8.

- **Type:** string
- **Default:** none: `high` for `h264`, `main` for `h265` and `av1`
- **Applies:** `rebuild`

### `streams.transcode.renditions.level`

The level that the rendition's video declares, which tells a player what it must be able to decode:

| Codec | Levels |
|---|---|
| `h264` | `3.0`, `3.1`, `3.2`, `4.0`, `4.1`, `4.2`, `5.0`, `5.1` or `5.2` |
| `h265` | `3.0`, `3.1`, `4.0`, `4.1`, `5.0`, `5.1`, `5.2`, `6.0`, `6.1` or `6.2` |
| `av1` | None: the encoder chooses. |

A level never lowers a size, a framerate or a bitrate. When the rendition goes over its level, the transcoder declares the lowest level that holds it, or leaves the choice to the encoder when none does.
In the config file, put quotes around a level, as around every value with a decimal point.

- **Type:** string
- **Default:** none: the encoder's choice
- **Applies:** `rebuild`

### `streams.transcode.renditions.no_fallback`

`true` makes an `nvenc` rendition fail when NVENC cannot be opened. The stream's other renditions fail with it, and the server tries again.
It needs `encoder: nvenc`.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `rebuild`

### `streams.transcode.audio.copy`

`true` copies the source's audio into every rendition, in place of encoding it.
Without an `audio` block, a stream with renditions encodes its audio to AAC with the defaults below.
A stream without renditions may only copy its audio.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `rebuild`

### `streams.transcode.audio.bitrate_kbps`

The bitrate of the encoded audio, in kilobits per second. `0` is the default.

- **Type:** integer
- **Default:** `128`
- **Applies:** `rebuild`

### `streams.transcode.audio.sample_rate`

The sample rate of the encoded audio, in hertz. `0` is the default.

- **Type:** integer
- **Default:** `48000`
- **Applies:** `rebuild`

### `streams.transcode.audio.channels`

The channels of the encoded audio: 1, 2, 6 or 8. `0` is the default.

- **Type:** integer
- **Default:** `2`
- **Applies:** `rebuild`

### `streams.transcode.audio.gain_db`

The gain on the audio before it is encoded, in decibels, from -30 to 30 in steps of 0.1. A positive gain makes the audio louder, and a negative one quieter.
A peak that the gain takes past full scale stays at full scale, which distorts it.
Beside `copy: true` it does nothing, as the other keys of the audio, since a copy is never decoded.

A change moves the running audio to the new level with no break.

- **Type:** number
- **Default:** `0`
- **Applies:** `live`

### `streams.transcode.watermark.text`

A text drawn on every encoded picture, of at most 256 bytes. A watermark sets exactly one of `text` and `image`, and one that sets neither is off.
The directives `%Y`, `%m`, `%d`, `%H`, `%M` and `%S` draw the current date and time, and `%%` draws a percent sign.
A watermark needs renditions.

A change of any watermark key is applied to the running transcoder. When the new watermark cannot be drawn, the old one stays, and the stream's `last_error` says why.

- **Type:** string
- **Default:** none
- **Applies:** `live`

### `streams.transcode.watermark.image`

An image drawn on every encoded picture: the name of a PNG or JPEG asset in `server.assets_dir`.

- **Type:** string
- **Default:** none
- **Applies:** `live`

### `streams.transcode.watermark.position`

The corner the watermark sits in: `tl`, `tr`, `bl` or `br`, or `c` for the centre.
On a ladder with a rendition of `resize_mode: crop`, the corners and the centre are those of the part of the picture that every rendition keeps, so that each rendition shows the watermark whole.

- **Type:** string
- **Default:** none: `tl`, the top left
- **Applies:** `live`

### `streams.transcode.watermark.margin_x_pct`

The distance between the watermark and the left or the right side of the picture, whichever its corner has, in percent of the picture's width, from 0 to 100.
Without the key, the distance is 2 percent of the picture's height, as it is above or below the watermark.
A watermark at the centre takes no margin: the server refuses the key beside `position: c`.

A watermark stays inside the picture. When the margin leaves no room for it, it stops at the opposite side, so with `100` it sits there.
One that is itself larger than the picture starts at the left or the top side, and is cut at the other.
Where a rendition crops, the same holds for the part of the picture that every rendition keeps: a watermark larger than that part is cut in the rendition that crops. The percentages stay those of the whole picture.

- **Type:** number
- **Default:** none: 2 percent of the picture's height
- **Applies:** `live`

### `streams.transcode.watermark.margin_y_pct`

The distance between the watermark and the top or the bottom side of the picture, in percent of the picture's height, from 0 to 100.
Everything else is as for `margin_x_pct`.

- **Type:** number
- **Default:** none: 2 percent of the picture's height
- **Applies:** `live`

### `streams.transcode.watermark.opacity_pct`

The opacity of the watermark, in percent, from 1 to 100. `0` is the default.

- **Type:** integer
- **Default:** `100`
- **Applies:** `live`

### `streams.transcode.watermark.size_pct`

The size of the watermark, in percent. For a text it is the height of the letters against the picture's height, from 1 to 50.
For an image it is the image's width against the picture's width, from 1 to 100. `0` is the default.

- **Type:** integer
- **Default:** `5` for a text, `15` for an image
- **Applies:** `live`

### `streams.transcode.watermark.time_zone`

The time zone of the date and time that a text draws, as an IANA name such as `Europe/Berlin`.

- **Type:** string
- **Default:** none: UTC
- **Applies:** `live`

### `streams.transcode.watermark.font`

The font a text is drawn with: the name of a TTF or OTF asset in `server.assets_dir`. Only a text takes a font.

- **Type:** string
- **Default:** none: the built-in DejaVu Sans
- **Applies:** `live`

### `streams.transcode.video.deinterlace`

Whether the transcoder deinterlaces the source before it encodes: once for all renditions, before the watermark and the thumbnail. The framerate stays the source's.
It needs renditions. A rendition that is a copy keeps the source's pictures as they are, so with copies alone only the thumbnail is deinterlaced.

| Value | What is deinterlaced |
|---|---|
| `auto` | Each picture that the source marks as interlaced, in its own field order. |
| `tff` | Every picture, top field first. |
| `bff` | Every picture, bottom field first. |
| `progressive` | Nothing. |

- **Type:** string
- **Default:** none: nothing is deinterlaced
- **Applies:** `rebuild`

### `streams.transcode.video.keyframe_interval_sec`

The time between two keyframes of every rendition, in seconds, from 1 to 10. `0` means that the renditions have a keyframe wherever the source has one.
Every rendition has its keyframes at the same times, so a player can switch at each. HLS and DASH segments start at a keyframe and last at least `streams.live.segment_sec`, so an interval above it makes them longer.
It needs renditions, and none of them a copy, which keeps the source's keyframes.

- **Type:** integer
- **Default:** `0`: a keyframe at each of the source's
- **Applies:** `rebuild`

### `streams.thumbnail.interval_sec`

How often the server takes a preview picture of the source, in seconds, from 1 to 3600. The API serves the latest one.
`0` or no `thumbnail` block means no thumbnail.

- **Type:** integer
- **Default:** `0`: no thumbnail
- **Applies:** `rebuild`

### `streams.thumbnail.height`

The height of the thumbnail, in pixels: an even number from 2 to 720. `0` is the default.

- **Type:** integer
- **Default:** `180`
- **Applies:** `rebuild`

### `streams.thumbnail.quality`

The JPEG quality of the thumbnail, from 1 to 100. `0` is the default.

- **Type:** integer
- **Default:** `80`
- **Applies:** `rebuild`

### `streams.dvr.retention_hours`

How long the stream's recording is kept, in hours, from 1 to 8760. `0` or no `dvr` block means that the stream does not record.
The stream records while it runs, into `dvr.dir`, and plays the recording back under `/dvr/` while its `hls` or `dash` output is on.
On a server without `dvr.dir` the stream runs and records nothing.

Turning it on starts the recording at the next segment. Turning it off stops the recording and deletes nothing: the archive ages out by the hours it was recorded under.

- **Type:** integer
- **Default:** `0`: no recording
- **Applies:** `live`

### `streams.dvr.max_size_mb`

The cap on the recording's size on disk, in megabytes: `0`, for no cap, or 100 to 104857600. It needs `retention_hours`.
The oldest media is deleted at whichever limit is reached first.

- **Type:** integer
- **Default:** `0`: no cap
- **Applies:** `live`

### `streams.dvr.renditions`

Which renditions of the stream's ladder are recorded. It needs `retention_hours`, and it is one of these:

- `all`: every rendition.
- `first`: the first rendition of `transcode.renditions`, the one that the outputs with one quality send.
- A list of 1 to 8 labels, such as `[1080p, 480p]`. Each must be a label of the ladder that the stream runs, its template's included, or the config is refused with an error that names the label.

The audio is always recorded. On a stream without a ladder the key does nothing.
A change starts at the next segment, and shows in the recording as a discontinuity. What is recorded stays as it is.
A viewer of a rendition that the change drops sees gaps from there on, then a 404, and must open the address again.
[Choose the renditions to record](../how-to/record-and-play-back.md#choose-the-renditions-to-record) gives the disk that each choice uses.

- **Type:** string, or list of strings
- **Default:** `all`
- **Applies:** `live`

### `streams.live.segment_sec`

The least length of an HLS or DASH segment, in seconds, from 1 to 10. `0` is the default.
A segment ends at the first keyframe at or after it, so a source or a `streams.transcode.video.keyframe_interval_sec` with rarer keyframes makes longer segments.
It holds for HLS, in both its forms, and DASH, under the stream's name and under each rendition's. No other output has segments.

`segment_sec` times `window_segments` is at most 300 seconds, the default of a key that is left out counted.
[Set the segment length and the window](../how-to/set-the-segment-length.md) says how to choose the two.

- **Type:** integer
- **Default:** `2`
- **Applies:** `live`: the open segment ends by the new length, and no player is disconnected

### `streams.live.window_segments`

How many segments an HLS playlist or a DASH manifest lists, from 3 to 60. `0` is the default.
The server keeps them in memory.
A playlist lists more where they last less than three times its `EXT-X-TARGETDURATION`, the length of the longest segment in whole seconds, because HLS lets no segment leave before. With segments of 2.5 seconds, a window of 3 lists 4.
After an edit of `segment_sec`, a playlist lists more for a while: the segments from before the edit, and then the ones that were listed beside them, each stay until three times the longer of the two lengths follows.

- **Type:** integer
- **Default:** `6`
- **Applies:** `live`: a shorter window drops the oldest segments from the playlists at once, but for those that an edit of the length keeps

### `streams.outputs.hls`

`true` serves the stream over HLS on the media listener, with TS and with fMP4 segments. [Outputs](outputs.md) lists the addresses.
A stream without an `outputs` block has every output off.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `outputs`

### `streams.outputs.dash`

`true` serves the stream over DASH on the media listener.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `outputs`

### `streams.outputs.httpts`

`true` serves the stream as one endless MPEG-TS response on the media listener.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `outputs`

### `streams.outputs.rtmp`

`true` serves the stream on the RTMP listeners. The server refuses it while both `server.rtmp.listen` and `server.rtmp.tls_listen` are empty.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `outputs`

### `streams.outputs.rtsp`

`true` serves the stream on the RTSP listeners. The server refuses it while both `server.rtsp.listen` and `server.rtsp.tls_listen` are empty.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `outputs`

### `streams.outputs.srt`

`true` serves the stream on the SRT listener. The server refuses it while `server.srt.listen` is empty.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `outputs`

### `streams.outputs.srt_passphrase`

The passphrase an SRT player must give, which also encrypts the stream's SRT output. It covers every name the stream is served under.
It is 10 to 79 characters, each a letter, a digit or one of `.`, `_`, `~` and `-`, and it needs `srt: true`.
Quote a value that starts with a zero or holds a dot, which YAML reads as a number otherwise.

A change disconnects the stream's SRT players, and nothing else.

- **Type:** string
- **Default:** none: no passphrase
- **Applies:** `outputs`
- **Secret:** write-only

### `streams.outputs.play_auth`

`true` makes every output of the stream ask for a play token, its recordings included. It needs `sessions.token_secret`.

- **Type:** boolean
- **Default:** `false`
- **Applies:** `outputs`

### `streams.outputs.push.url`

A target the stream is pushed to: an `rtmp://`, `rtmps://` or `rtmps+insecure://` URL of at most 2048 bytes.
Its path holds an app and a stream key, the key last. A stream has at most 8 targets, none repeated.

`rtmps://` verifies the target's certificate against the system's roots, with the URL's host as its name.
A target that fails the check is a failed push, and its error gives the reason.

> **Caution:** `rtmps+insecure://` turns that check off for the one target. The stream is still encrypted, but anyone who can get between the server and the target can read it and replace it.

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  push:
    - url: rtmp://relay.example.net/live/<name>
```

Responses show the URL with its secret parts as `xxxxx`: the password of its user information, and its stream key, cut to its first two characters.
The mask written back keeps the stored part while the rest of the URL is the same.

- **Type:** string
- **Default:** none; the key is required in each entry of `push`
- **Applies:** `outputs`: the changed push reconnects, and the others stay

### `streams.outputs.push.disabled`

`true` switches the target off: the entry stays in the config with its URL and its key, and the server does not connect to it.
The status of the stream shows it with the `state` `disabled`. It counts as one of the 8 targets, and its URL is checked as any other's.

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  push:
    - name: relay
      url: rtmp://relay.example.net/live/<name>
      disabled: true
```

- **Type:** boolean
- **Default:** `false`
- **Applies:** `outputs`: that push ends or connects, and the others stay

### `streams.outputs.push.name`

A name for people, of at most 64 characters, which the status of the stream shows beside the target. Two targets may have the same one.
It holds no control character and no URL, and is not blank.

Give each target a name when two of them have the same host and app: a response shows their keys alike when they start with the same two characters.
A write then keeps each key with its name when the list is reordered or a target is switched. One that moves names or entries and also switches one target on and another off is refused with 422. [Edit a config around its secrets](../how-to/manage-secrets.md#edit-a-config-around-its-secrets) has the rules.

- **Type:** string
- **Default:** none
- **Applies:** `outputs`: no push reconnects

### `streams.playback_policy`

The code of the playback policy that admits the stream's viewers, on every output and its recordings: an entry of [`policies`](#policies.code).
It must name a policy that the config keeps: `streams[0] (cam1): line 9: playback_policy: no policy named "geo-vn"`, or `… playback_policy: geo-vn was left out` when the start left that policy out.

Left out, the stream takes its template's policy. `playback_policy: ""` turns the template's policy off.

```yaml fragment
policies:
  - code: geo-vn
    deny_ips: ["203.0.113.0/24"]

streams:
  - name: cam1
    inputs:
      - url: rtsp://camera.example.net/stream1
    outputs:
      hls: true
    playback_policy: geo-vn
```

- **Type:** string
- **Default:** none: no policy
- **Applies:** `outputs`: the next request is judged by the new policy, and nothing restarts

## `templates`

The templates: a list of at most 100 entries. A template holds units that the streams naming it inherit.
With `prefixes`, a template also makes a stream for each publisher that publishes under one of them, as [Publish paths](publish-paths.md) lists.

The section is applied by every apply, without a restart.
An edit of a template reaches every stream that inherits from it, as the same edit of that stream's own keys does.

### `templates.name`

The name that a stream's `template` key refers to. It follows the rule of `streams.name` and is unique among the templates. It may equal a stream's name.
An edit that removes or renames a template is refused while a stream still names it.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `live`: the streams that name the template are judged again

### `templates.prefixes`

The paths under which a publisher makes a stream of its own: 1 to 8 prefixes.
A prefix is 1 to 4 segments joined by slashes, each of 1 to 61 lower-case letters and digits, and 61 bytes at most in all.
No prefix may overlap another template's or one of `server.rtmp.app`, `server.rtsp.app` and `server.srt.app`.

A publisher to `<prefix>/<seg>` makes the stream `<prefix>-<seg>`, which lives in memory only: under the prefix `cams`, a publisher to `cams/cam1` makes `cams-cam1`.
A slash inside the prefix becomes a hyphen in the name too.
A template with prefixes holds exactly one `publish://` input, no listen input and no push.

- **Type:** list of strings
- **Default:** none: the template makes no streams
- **Applies:** `live`: a template left without prefixes ends the streams that its prefixes made

### `templates.publish_auth`

`true` makes a publisher under the template's prefixes give a publish token. It needs `prefixes` and `sessions.token_secret`.
Turning it on ends the publishers that hold no token.

- **Type:** boolean
- **Default:** `false`: anyone who reaches a listener may publish
- **Applies:** `live`: the publishers that hold no token end when it is turned on

### `templates.max_streams`

How many streams the template's prefixes may make at once, from 0 to 1000. `0` means no cap of the template's own.
A template with prefixes and without `publish_auth` needs a value from 1 to 1000.
A template without prefixes makes no streams: it leaves the key out, or writes `0`.
A lower value ends no stream.

- **Type:** integer
- **Default:** `0`: no cap
- **Applies:** `live`: it limits the next stream that a publisher makes

### `templates.inputs`

The inputs that a stream without inputs of its own takes: a list of entries with the keys of `streams.inputs`.

- **Type:** see [`streams.inputs`](#streams.inputs.url)
- **Default:** see [`streams.inputs`](#streams.inputs.url)
- **Applies:** see [`streams.inputs`](#streams.inputs.url)

### `templates.layout`

The layout that a stream without a layout of its own takes.

- **Type:** see [`streams.layout`](#streams.layout)
- **Default:** see [`streams.layout`](#streams.layout)
- **Applies:** see [`streams.layout`](#streams.layout)

### `templates.audio_language`

The audio language that a stream without the key takes.

- **Type:** see [`streams.audio_language`](#streams.audio_language)
- **Default:** see [`streams.audio_language`](#streams.audio_language)
- **Applies:** see [`streams.audio_language`](#streams.audio_language)

### `templates.transcode`

The ladder, the audio, the watermark and the video settings that a stream takes, each on its own: four blocks with the keys of `streams.transcode`.
A stream that writes one of the four keeps the template's other three.

- **Type:** see [`streams.transcode`](#streams.transcode.renditions.label)
- **Default:** see [`streams.transcode`](#streams.transcode.renditions.label)
- **Applies:** see [`streams.transcode`](#streams.transcode.renditions.label)

### `templates.thumbnail`

The thumbnail that a stream without a `thumbnail` block takes: a block with the keys of `streams.thumbnail`.

- **Type:** see [`streams.thumbnail`](#streams.thumbnail.interval_sec)
- **Default:** see [`streams.thumbnail`](#streams.thumbnail.interval_sec)
- **Applies:** see [`streams.thumbnail`](#streams.thumbnail.interval_sec)

### `templates.dvr`

The recording that a stream without a `dvr` block takes: a block with the keys of `streams.dvr`.

- **Type:** see [`streams.dvr`](#streams.dvr.retention_hours)
- **Default:** see [`streams.dvr`](#streams.dvr.retention_hours)
- **Applies:** see [`streams.dvr`](#streams.dvr.retention_hours)

### `templates.live`

The live segments that a stream without a `live` block takes, whole: a block with the keys of `streams.live`.

- **Type:** see [`streams.live`](#streams.live.segment_sec)
- **Default:** see [`streams.live`](#streams.live.segment_sec)
- **Applies:** see [`streams.live`](#streams.live.segment_sec)

### `templates.outputs`

The outputs that a stream without an `outputs` block takes, whole: a block with the keys of `streams.outputs`.
A stream that writes its own `outputs` takes none of the template's, its `play_auth` and its `srt_passphrase` included.

- **Type:** see [`streams.outputs`](#streams.outputs.hls)
- **Default:** see [`streams.outputs`](#streams.outputs.hls)
- **Applies:** see [`streams.outputs`](#streams.outputs.hls)

### `templates.playback_policy`

The playback policy that a stream without the key takes, the template's runtime streams included.
It must name a policy that the config keeps, or the template is refused: `templates[0] (cams).playback_policy: no policy named "geo-vn"`.

- **Type:** see [`streams.playback_policy`](#streams.playback_policy)
- **Default:** see [`streams.playback_policy`](#streams.playback_policy)
- **Applies:** see [`streams.playback_policy`](#streams.playback_policy)

## `policies`

The playback policies: a list of at most 100 entries, each a set of rules that admits a viewer to the streams that name it in `playback_policy`.
A list that is left out or empty is no rule.

The server judges every play request of such a stream, on every output and its recordings: a denied address, then a denied country and user agent, then each allow list that is set, then the token.
An allow list refuses a request that does not carry its value, such as an SRT request for `allow_user_agents`, or a request without a `Referer` for `allowed_domains`.

A policy that breaks a rule is refused with the entry's name, such as `policies[0] (geo-vn).allow_ips[1]: "198.51.100.1/24" has bits set past its length, want "198.51.100.0/24"`.
At start, the server leaves such a policy out, and every stream and template that names it.
A policy's JSON encoding, its secret included, is at most 65536 bytes: `policies[0] (geo-vn): the policy is larger than 65536 bytes encoded`.

The section is applied by every apply, without a restart, and an edit of a policy restarts no stream.
The API also edits one policy at a time: [`GET /api/v1/policies`](api.md#get-api-v1-policies) lists them, and `GET`, `PUT` and `DELETE` of [`/api/v1/policies/{code}`](api.md#put-api-v1-policies-code) read, write and remove one; a policy that a stream or a template names cannot be removed. [`GET /api/v1/policies/{code}/status`](api.md#get-api-v1-policies-code-status) shows the streams and templates that use one, and what it refused.

### `policies.code`

The code that `playback_policy` names: 1 to 64 letters, digits, `_` and `-`, unique among the policies.

- **Type:** string
- **Default:** none; the key is required
- **Applies:** `live`: the streams that name the code are judged by the policy from their next request

### `policies.name`

A name for people: at most 128 bytes of UTF-8 without a control character.

- **Type:** string
- **Default:** none
- **Applies:** `live`

### `policies.description`

A description for people: at most 1024 bytes of UTF-8 without a control character.

- **Type:** string
- **Default:** none
- **Applies:** `live`

### `policies.require_token`

`true` makes every viewer give a play token: one signed with `sessions.token_secret`, or one signed with the policy's `token_secret`.
It needs one of the two secrets: `policies[0] (geo-vn).require_token: needs token_secret or sessions.token_secret`.

- **Type:** boolean
- **Default:** `false`: a token that verifies is kept, and none is asked for
- **Applies:** `live`: a viewer without a token is refused from the next request

### `policies.token_secret`

The key that the policy's own play tokens are signed with, by the rules of `sessions.token_secret`: 16 to 256 bytes of printable ASCII without the space, and not a value that starts with `replace-with`.
The mask written back keeps the stored key while the policy keeps its `code`.

- **Type:** string
- **Default:** none: only the server's tokens
- **Applies:** `live`: a token signed with the old key is refused from the next request
- **Secret:** write-only

### `policies.allow_ips`

The only client addresses the policy admits: at most 256 addresses or networks in CIDR form, such as `192.0.2.7` or `198.51.100.0/24`.
A network with bits set past its length, and an IPv4-mapped one, are refused.

- **Type:** list of strings
- **Default:** none: every address
- **Applies:** `live`

### `policies.deny_ips`

The client addresses the policy refuses, before any other rule: at most 256 entries, by the rules of `allow_ips`.

- **Type:** list of strings
- **Default:** none
- **Applies:** `live`

### `policies.allow_countries`

The only countries the policy admits, by the client address's country in `sessions.geoip_db`: at most 256 two-letter codes of ISO 3166-1, such as `VN`, in either case.
An address of no known country is refused. A country rule needs `sessions.geoip_db`: `policies[0] (geo-vn).allow_countries: needs sessions.geoip_db`.

- **Type:** list of strings
- **Default:** none: every country
- **Applies:** `live`

### `policies.deny_countries`

The countries the policy refuses: at most 256 entries, by the rules of `allow_countries`. An address of no known country is not refused by this list.

- **Type:** list of strings
- **Default:** none
- **Applies:** `live`

### `policies.allow_user_agents`

The only user agents the policy admits: at most 256 entries of 1 to 256 bytes of printable ASCII, each matched as a part of the user agent, in any case.
The user agent is the `User-Agent` header of an HTTP request (HLS, DASH, HTTP-TS and recordings) and of an RTSP request, and the `flashVer` of an RTMP connect. SRT carries none, so an allow list refuses every SRT play.

- **Type:** list of strings
- **Default:** none: every user agent
- **Applies:** `live`

### `policies.deny_user_agents`

The user agents the policy refuses: at most 256 entries, by the rules of `allow_user_agents`.

- **Type:** list of strings
- **Default:** none
- **Applies:** `live`

### `policies.allowed_domains`

The only sites whose pages the policy admits, by the host of the request's `Referer`: at most 256 host names of at most 253 bytes, without a scheme, a port, a path or a wildcard.
A name covers its subdomains too, so `example.com` admits `play.example.com`. The names are compared in lower case.
Only HTTP requests carry a `Referer`, so the list refuses every RTMP, RTSP and SRT play, and every HTTP request without one.

- **Type:** list of strings
- **Default:** none: every site
- **Applies:** `live`

## Complete example

This file sets every section. It is checked as the server checks a config file, once each placeholder is filled in.

```yaml config
version: 1

server:
  tls:
    cert_file: /etc/openstreamer/tls/fullchain.pem
    key_file: /etc/openstreamer/tls/privkey.pem
  http:
    listen: ":8080"
    tls_listen: ":8443"
  api:
    listen: "127.0.0.1:8081"
    tls_listen: ":8444"
    cors:
      origins: ["https://console.example.net"]
      methods: [GET, HEAD, PUT, DELETE, POST]
      headers: [Authorization, If-Match, If-None-Match, Content-Type]
      expose_headers: [ETag, Retry-After]
      credentials: false
      max_age_sec: 600
    console: true
    docs: true
  rtmp:
    listen: ":1935"
    tls_listen: ":1936"
    app: live
  rtsp:
    listen: ":554"
    tls_listen: ":322"
    app: live
    udp: true
    srtp: true
  srt:
    listen: ":9999"
    app: live
    latency_ms: 120
  transcoder:
    binary: /usr/local/bin/ostranscoder
  assets_dir: /var/lib/openstreamer/assets
  log:
    level: info
    format: json

users:
  - name: ops
    role: editor
    password: <password-hash>
  - name: grafana
    role: viewer
    password: <password-hash>
  - name: minter
    role: token
    password: <password-hash>
    streams: [cam1]

sessions:
  token_secret: <token-secret>
  idle_timeout_sec: 30
  trusted_proxies: ["192.0.2.0/24", "2001:db8::/32"]
  max_token_ttl_sec: 86400
  max_players_per_stream: 500
  max_players_per_address: 20
  max_players: 2000
  geoip_db: /var/lib/openstreamer/geoip/country.mmdb

vod:
  - name: movies
    path: /srv/media/movies

webhooks:
  file_root: /var/lib/openstreamer/hooks
  targets:
    - name: ops
      url: https://hooks.example.net/openstreamer
      secret: <hook-secret>
      headers:
        Authorization: <header-value>
      events: [stream.*, input.switched]
      streams: [cam1]
      timeout_sec: 10
      batch_max: 100
      batch_wait_ms: 1000
      queue: 10000
      max_attempts: 20
    - name: audit
      file: /var/lib/openstreamer/hooks/events.jsonl
      except_streams: [test1]
      max_bytes: 104857600
      keep: 5
      disabled: false

dvr:
  dir: /var/lib/openstreamer/dvr

policies:
  - code: geo-vn
    name: Vietnam
    description: Viewers in Vietnam on our sites, with a token.
    require_token: true
    token_secret: <token-secret>
    allow_ips: ["192.0.2.0/24", "2001:db8::/32"]
    deny_ips: ["192.0.2.7"]
    allow_countries: [VN]
    deny_countries: [CN]
    allow_user_agents: [Mozilla]
    deny_user_agents: [curl]
    allowed_domains: [example.net]

templates:
  - name: cams
    prefixes: [cams]
    publish_auth: true
    max_streams: 50
    inputs:
      - url: publish://
    layout: [video, audio]
    audio_language: en
    transcode:
      renditions:
        - label: "480"
          height: 480
          bitrate_kbps: 1200
    thumbnail:
      interval_sec: 10
    dvr:
      retention_hours: 24
      max_size_mb: 4096
    live:
      segment_sec: 4
      window_segments: 12
    outputs:
      hls: true
      dash: true
    playback_policy: geo-vn

streams:
  - name: cam1
    title: Front gate
    description: |-
      The camera at the front gate.
      Call the control room when it is dark.
    tags: [outdoor, HD]
    disabled: false
    inputs:
      - url: rtsp://camera.example.net/stream1
        timeout_sec: 20
      - url: udp://233.252.0.1:5000
        program: 202
        pids: [258, 259]
      - url: https://origin.example.net/live/index.m3u8
        headers:
          Authorization: <header-value>
      - url: movies://fallback/slate.mp4
    layout: [video, audio]
    audio_language: en-US
    transcode:
      renditions:
        - label: "1080"
          codec: h265
          width: 1920
          height: 1080
          resize_mode: pad
          framerate: 30000/1001
          bitrate_kbps: 5000
          max_bitrate_kbps: 6000
          b_frames: 2
          preset: p4
          encoder: nvenc
          profile: main10
          level: "5.1"
          no_fallback: false
        - label: "720"
          height: 720
          bitrate_kbps: 2500
      audio:
        bitrate_kbps: 128
        sample_rate: 48000
        channels: 2
        gain_db: -2.5
      watermark:
        text: "LIVE %H:%M"
        position: br
        margin_x_pct: 2.5
        margin_y_pct: 4
        opacity_pct: 80
        size_pct: 5
        time_zone: Europe/Berlin
        font: brand.ttf
      video:
        deinterlace: auto
        keyframe_interval_sec: 2
    thumbnail:
      interval_sec: 10
      height: 180
      quality: 80
    dvr:
      retention_hours: 24
      max_size_mb: 20480
      renditions: first
    live:
      segment_sec: 2
      window_segments: 6
    outputs:
      hls: true
      dash: true
      httpts: true
      rtmp: true
      rtsp: true
      srt: true
      srt_passphrase: <srt-passphrase>
      play_auth: true
    playback_policy: geo-vn
  - name: studio
    inputs:
      - url: publish://
    transcode:
      renditions:
        - label: source
          copy: true
      audio:
        copy: true
    outputs:
      hls: true
  - name: lobby
    template: cams
    outputs:
      hls: true
```

The example sets every key of this page but these:

- `streams.outputs.push`, which the entry of `streams.outputs.push.disabled` shows with all its keys.
- `streams.transcode.watermark.image`: a watermark sets a text or an image, never both.
