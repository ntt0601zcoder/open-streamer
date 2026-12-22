---
title: Limit the players
description: Bound how many players connect to a stream, from one address and to the whole server.
type: how-to
audience: [operators]
---

Every player on HTTP-TS, RTMP, RTSP and SRT holds a connection, and the server sends the stream to each one.
Three keys of the `sessions` section bound those players: for one stream, for one client address and for the whole server.
This guide sets them, and shows what a refused player sees and where the refusals are counted.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- `curl`, a user with the `editor` role to reload the config, and a user with the `viewer` role or above to read the metrics.
- The addresses of the API listener and of a stream. The examples use the default, `127.0.0.1:8081`, and the stream `cam1` with the `httpts` output on.

## Steps

### Choose the limits

| Key | What it bounds | Counted | Without the key |
|---|---|---|---|
| `max_players_per_stream` | The players of one name. A rendition, such as `cam1_720`, is a name of its own. | On each listener apart. | 256, and no limit on HTTP-TS. |
| `max_players_per_address` | The players of one client address, with an IPv6 address by its /64. | On each listener apart. | 64, and no limit on HTTP-TS. |
| `max_players` | The players of every listener. | Together. | 5120, and HTTP-TS is not counted. |

- The listeners are RTMP, RTMPS, RTSP, RTSPS, SRT, HTTP and HTTPS. With `max_players_per_stream: 100`, a stream can have 100 players on RTMP and 100 more on SRT.
- A key that is set limits HTTP-TS too.
- Each value is at least 1, or `-1` for no limit.
- HLS and DASH viewers are not counted, because no connection lasts as long as their viewing. Publishers and the viewers of recordings are not counted either.

Many viewers can share one address, such as those of an office. Choose `max_players_per_address` with them in mind.

> **Note:** Behind a reverse proxy, every HTTP-TS viewer has the proxy's address until `sessions.trusted_proxies` lists the proxy. List it before you set `max_players_per_address`, as [Run behind a reverse proxy](run-behind-a-reverse-proxy.md) shows.

### Set them

Write the keys you need:

```yaml fragment
sessions:
  max_players_per_stream: 500
  max_players_per_address: 20
  max_players: 2000
```

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The new limits judge the next player. A lower limit ends no player: the server refuses new ones until enough have left.

### Know what a refused player sees

The limits come after the play token, the playback policy and the SRT passphrase, so only a player that could play learns of a limit.

| Output | The answer |
|---|---|
| HTTP-TS | `503 Service Unavailable` with a `Retry-After` of 10 seconds. |
| RTMP | `NetStream.Play.Failed`, with the description `too many players`. |
| RTSP | `503 Service Unavailable` to `PLAY`, with a `Retry-After` of 10 seconds. |
| SRT | The rejection code 1402, overload. |

## Check it worked

Set `max_players_per_stream` to `1` on a test server and reload. Play the stream in one terminal:

```sh
curl -s -o /dev/null http://127.0.0.1:8080/live/cam1/stream.ts
```

Play it again in another terminal while the first one runs:

```sh
curl -s -i http://127.0.0.1:8080/live/cam1/stream.ts
```

It answers 503 with the body `too many players`. The server counts the refusal by output, with the reason `limit`:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/metrics | grep 'openstreamer_play_refused_total{.*reason="limit"'
```

The server logs no refusal. The event [`session.refused`](../reference/events.md#session-events) names the limit: `stream_limit`, `address_limit` or `server_limit`.

## Troubleshooting

**HTTP-TS viewers are refused with `address_limit`, though each has one player.**
They come through a reverse proxy that `sessions.trusted_proxies` does not list, or share one public address.

**A player that reconnects at once is refused.**
Its old connection still counts. The server notices a player that vanished without closing its connection only when a write or a keep-alive times out.

## See also

- [Config file](../reference/config.md#sessions.max_players_per_stream) has the three keys.
- [Metrics](../reference/metrics.md#play-sessions-and-tokens) lists the reasons of a refusal.
- [List and kick sessions](list-and-kick-sessions.md) shows who plays, and ends a session.
- [Restrict playback with policies](restrict-playback-with-policies.md) refuses players by address, country, user agent or token.
