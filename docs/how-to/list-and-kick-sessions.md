---
title: List and kick sessions
description: See who plays or publishes a stream, and end a session.
type: how-to
audience: [operators]
---

Every viewer of every output is a play session, and every publisher is a publish session.
The API lists the sessions, shows one, and ends one, which is a kick.
This guide lists the sessions of a stream, reads a record, kicks a viewer or a publisher, and explains what else ends a session.

## Before you begin

- A running server, and the address of its API listener. The examples use its default, `127.0.0.1:8081`.
- A user of the viewer role to list sessions, and of the editor role to kick one.
- `curl` and `jq`.

Sessions live in memory only: a restart forgets them, and a player that comes back starts a new one.

## Steps

### List the sessions

```sh
curl -s -u <user>:<password> 'http://127.0.0.1:8081/api/v1/sessions?stream=cam1&direction=play'
```

The answer holds the sessions, ordered by `started_at` then by `id`, and `total`, which counts every match, beyond the limit too:

```json
{"sessions":[{"id":"<id>","direction":"play","stream":"cam1","served":"cam1_720","output":"rtsp","remote":"192.0.2.10:51234","secure":false,"transport":"tcp","authorized":true,"token_id":"viewer-7","token_expires_at":"2026-12-08T14:00:00Z","started_at":"2026-12-08T10:00:00Z","last_seen_at":"2026-12-08T10:05:12Z","bytes":48211904}],"total":1}
```

The query takes four keys, each at most once. A repeated key, any other key, or a value outside the table gets 400.

| Key | Values | Default |
|---|---|---|
| `stream` | A stream name, matched exactly. | Every stream. |
| `output` | `hls`, `dash`, `httpts`, `rtmp`, `rtsp` or `srt`. | Every output. |
| `direction` | `play` or `publish`. | Both. |
| `limit` | 1 to 10000. | `1000` |

To count the viewers of a stream instead, read its status. `sessions` counts the live play sessions of each output that is on:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/cam1/status | jq .sessions
```

### Read a record

| Field | Meaning |
|---|---|
| `id` | The session's ID, 32 lower-case hexadecimal digits. |
| `direction` | `play`, or `publish` for a publisher. |
| `stream` | The stream's name. |
| `served` | The name that is played. Each rendition of a ladder plays under its own name, such as `cam1_720`. |
| `output` | The output that is played. For a publisher, the protocol it came on: `rtmp`, `rtsp` or `srt`. |
| `remote` | The client's address and port. It is the address alone for an HLS or DASH session, and for an address taken from `X-Forwarded-For`. |
| `country` | The country of that address when the session started, as an ISO 3166-1 alpha-2 code such as `VN`. It is left out without [`sessions.geoip_db`](../reference/config.md#sessions.geoip_db), and for an address that the database does not know. |
| `secure` | `true` over HTTPS, RTMPS and RTSPS, and for SRT when the stream has a passphrase. It describes the hop the server sees. |
| `transport`, `srtp` | Over RTSP only: `tcp` or `udp`, and whether the media is under SRTP. |
| `inferred` | `true` for an HLS or DASH session. |
| `timeshift` | `true` for a viewer of a recording, under `/dvr/`. |
| `authorized` | `true` when the session holds a token that verified, whether or not the stream asks for one. |
| `token_kind` | Which token that is: `server`, or `policy` for a token of the stream's [playback policy](restrict-playback-with-policies.md). |
| `token_id`, `token_expires_at` | That token's ID and expiry. A policy token has no ID. |
| `started_at`, `last_seen_at` | When the session started, and when it was last seen. `last_seen_at` has a resolution of one second. For a publisher, it is when its last packet came. |
| `bytes` | What the output wrote to the viewer, or what the publisher sent. |

A record never holds a token, a query, a URL, a `User-Agent`, a `Referer`, a key or a header.
A user of the viewer role sees every field, the address included.

**HLS and DASH sessions are inferred.** No connection lasts as long as an HLS or DASH viewing, so the server makes a session of the requests of one viewer.
A viewer is told apart by the name it plays, whether it plays a recording, the output, the client address, the `User-Agent` and the token. The server stores no `User-Agent` and no token, only a hash of them.
A playlist or a manifest opens the session, and it ends once the viewer asks for nothing for `sessions.idle_timeout_sec`, 30 seconds by default, or for twice the length of the stream's segments when that is longer.

So two viewers behind one NAT with the same player and no token are one session.
Behind a reverse proxy, every viewer has the proxy's address unless `sessions.trusted_proxies` lists it, as [Run behind a reverse proxy](run-behind-a-reverse-proxy.md) explains.

### Read one session

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/sessions/<id>
```

It answers the record, or 404 for an ID that is no live session.

### Kick a session

As an editor, end the session:

```sh
curl -u <user>:<password> -X DELETE -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/sessions/<id>
```

It answers 204, or 404 for an ID that is no live session. The session ends at once, with the reason `kicked`.

- A connection is closed within 2 seconds. A player that stopped reading is closed by its output's write timeout, 10 seconds, at the latest.
- An HLS or DASH viewer gets 403 at its next request.

The server then holds the viewer for 60 seconds, so that a player's automatic reconnect does not undo the kick.
The hold is the stream, the output, the client address, with an IPv6 address by its /64, and the token's expiry and ID, or no token.
During the hold, every player of that stream and output at that address is refused when it holds the same token as the kicked session, or no token when the kicked session held none.

- A kick does not revoke the token. After 60 seconds, from another address or on another output, the token plays again.
- On a stream without `play_auth`, a kicked viewer that held a token plays again at once by dropping `?token=` from its address. A request without the token is another viewer.
- To revoke every token at once, replace `sessions.token_secret`. To keep a viewer out for good on an open stream, turn `play_auth` on.

The server holds at most 4096 viewers. Past that, it drops the oldest hold.

### Kick a publisher

List the publishers of a stream:

```sh
curl -s -u <user>:<password> 'http://127.0.0.1:8081/api/v1/sessions?direction=publish&stream=cams-cam1' | jq -r '.sessions[].id'
```

A stream has at most one publish session. Kick it with the same `DELETE`.
The publisher is closed at once and held for 60 seconds on every protocol, so it cannot come back over another one.

- On a template without `publish_auth`, a kicked publisher that held a token can publish again at once without one. To stop a camera on such a template for good, turn `publish_auth` on.
- A runtime stream whose publisher was kicked ends 30 to 35 seconds later, unless a publisher comes back.
- A runtime stream is not in the config, so `DELETE /api/v1/streams/<name>` of one answers 409 `runtime_stream`. Kick its publisher instead.

## Check it worked

1. Read the kicked session again:

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' -u <user>:<password> http://127.0.0.1:8081/api/v1/sessions/<id>
   ```

   It prints `404`.
2. The kicked player's next request is refused during the hold. The server counts the refusal in `openstreamer_play_refused_total` with the reason `held`, or in `openstreamer_publish_refused_total` for a publisher.
3. The kick of a play session counts in `openstreamer_sessions_revoked_total` with the reason `kicked`. A publisher's kick does not count there:

   ```sh
   curl -s -u <user>:<password> http://127.0.0.1:8081/metrics | grep 'openstreamer_sessions_revoked_total{.*reason="kicked"' | grep -v ' 0$'
   ```

A webhook target that asks for `session.ended` receives the event with the reason `kicked`, within the limits that [Events](../reference/events.md#session-events) describes.

## What ends a session

| Reason | When |
|---|---|
| The output's own | The player left, a write missed its deadline, or the stream stopped, such as `hub_closed`. HTTP-TS says `closed`. |
| `idle` | An HLS or DASH viewer asked for nothing for `sessions.idle_timeout_sec`. |
| `kicked` | `DELETE /api/v1/sessions/<id>` ended it. |
| `token_expired` | Its token expired. The server ends the session within 2 seconds of the expiry, and closes its connection. A [playback policy's token](restrict-playback-with-policies.md) stays valid for 60 seconds past the expiry that the session shows, and the session ends after that. |
| `auth` | The stream has `play_auth` and the session holds no token that verifies under the secret in force: `play_auth` was turned on, or `token_secret` was replaced. The stream's playback policy has `require_token`, and `sessions.token_secret` was replaced since the session's server token verified. The session holds a token of the stream's playback policy, and the policy's `token_secret` was replaced. For a publisher: `publish_auth` was turned on for a publisher without a token, or `token_secret` was replaced. |
| `policy` | The stream's [playback policy](restrict-playback-with-policies.md) no longer admits a viewer on HTTP-TS, RTMP, RTSP or SRT, after an edit. |
| `closed` | A publisher ended by itself: it left, its connection broke, or a newer publisher took its place. |
| `shutdown` | The server stopped. |

The server checks the expiries, `auth` and the idle sessions every second.
While a stream is being rebuilt, after an edit or a failure, the server checks neither the expiries nor `auth` for that stream, and ends only its idle HLS and DASH sessions.

## Troubleshooting

**Every HLS viewer shows the same address, and one kick refuses them all.**
The server sees a reverse proxy or a CDN, whose address every viewer shares. List the proxy in `sessions.trusted_proxies`.

**A kicked viewer plays again at once.**
It dropped its token, on a stream without `play_auth`, or connects from another address or over another output. Turn `play_auth` on for the stream.

**The list stops at 1000 sessions.**
`total` counts them all. Raise `limit`, up to 10000, or filter by stream and output.

**`GET /api/v1/sessions/<id>` answers 404 for an ID that the list showed.**
The session ended meanwhile.

## See also

- [API](../reference/api.md#get-api-v1-sessions) has the routes of the sessions.
- [Metrics](../reference/metrics.md#play-sessions-and-tokens) lists the session metrics and their reasons.
- [Events](../reference/events.md#session-events) has `session.started` and `session.ended`.
- [Require play tokens](require-play-tokens.md) asks each viewer for a token.
- [Limit the players](limit-players.md) bounds how many players connect at once.
