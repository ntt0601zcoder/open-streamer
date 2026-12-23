---
title: Run behind a reverse proxy
description: Serve the play URLs and the API through a reverse proxy.
type: how-to
audience: [operators]
---

A reverse proxy in front of the server's two HTTP listeners gives them a public name, the proxy's certificate and the proxy's port.
The server works behind one, and three things change: which requests reach it, which address it sees for a viewer, and which play URLs the console shows.
This guide sets up the server's side of each. It names what the proxy must do, and leaves the proxy's own config to the proxy's documentation.

## Before you begin

- A running server, its config file, and a way to restart it.
- A reverse proxy that you operate, and the address that its requests to the server come from. For a proxy on the server's host, that is the loopback address, `127.0.0.1`.
- Two host names that the proxy serves over HTTPS. The examples use `ops.example.net` for the API and `media.example.net` for the media.
- A user with the editor role, `curl` and `jq`.

## Steps

### Decide what goes through the proxy

| Listener | Config key | What it serves | In the examples |
|---|---|---|---|
| Media | `server.http.listen` | HLS, DASH and HTTP-TS under `/live/`, and the recordings under `/dvr/`. | `media.example.net` |
| API | `server.api.listen` | The API under `/api/v1/`, `/metrics`, `/healthz`, the profiling routes, the console and this documentation. | `ops.example.net` |
| RTMP, RTSP and SRT | `server.rtmp`, `server.rtsp`, `server.srt` | Players and publishers of those protocols. | Not proxied |

RTMP, RTSP and SRT are not HTTP. Their clients reach the server's own listeners.

Give each listener the root of a host name.
The server answers on its own paths only, and its redirects name those paths from the root, as `/console/` and `/docs/` do.
A proxy that serves the API below a path prefix breaks them.

### Bind the two listeners for the proxy

With the proxy on the server's host, bind both listeners to loopback, so that clients reach them through the proxy only:

```yaml fragment
server:
  http:
    listen: "127.0.0.1:8080"
  api:
    listen: "127.0.0.1:8081"
```

Write the two keys under `server`, beside the keys the section already holds, then restart the server when the proxy is ready to answer.
`server.api.listen` takes effect only at the next start. `server.http.listen` does not wait for one: a reload, or any edit through the API, moves the listener at once, and ends what plays from the old address. Until the restart, reload nothing and edit nothing through the API.

`server.api.listen` is plain HTTP.
With the proxy on another host, the passwords of the API cross the network between the two in clear, and the server logs a warning at start. Point the proxy at `server.api.tls_listen` then, as [Enable TLS](enable-tls.md) sets it.

### Forward the requests

Set the proxy up to do these things:

| The proxy must | Why |
|---|---|
| Pass the path and the query of each request unchanged. | The paths are the server's. On a stream that requires a play token, the query carries the token. |
| Pass the request and response headers unchanged, and add no `Authorization` header of its own. | The API reads `Authorization`, `X-Requested-By`, `If-Match` and `Last-Event-ID`, and answers with `ETag`, `Retry-After` and `WWW-Authenticate`. |
| Set `X-Forwarded-For` on a request to the media listener, with the client's address last. | The server reads the viewer's address from it, as the next step sets up. |
| Send the response of `GET /api/v1/events` as it arrives, and keep it open. | It is an event stream that never ends. The server sends a keep-alive line every 15 seconds, and marks the response with `X-Accel-Buffering: no`. |
| Send the response of an HTTP-TS request, such as `/live/demo/stream.ts`, as it arrives, and keep it open. | It lasts as long as the viewer watches. |
| Accept request bodies as large as the files you upload. | The API takes assets and VOD files as request bodies. |

Playlists and manifests name their segments by relative addresses, so a player that starts at the proxy's host name stays there.

> **Caution:** A play URL of a protected stream carries its token in the query. The server never logs a token. A proxy that logs whole URLs does, so leave the query out of the proxy's access log.

### Tell the server which proxy to trust

By default the server reads no forwarded address: anyone can send an `X-Forwarded-For` header.
Every viewer behind the proxy then has the proxy's address.
HLS and DASH viewers with the same `User-Agent` and the same token are counted as one session.
A kick then holds out, for 60 seconds, every viewer behind the proxy that plays the same stream on the same output with the same token.

Name the proxy's address in `sessions.trusted_proxies`, beside the keys that `sessions` already holds.
This example trusts a proxy on another host, whose requests come from `192.0.2.10`:

```yaml fragment
sessions:
  trusted_proxies: ["192.0.2.10/32"]
```

For a proxy on the server's host, write the loopback address in place of `192.0.2.10`, with the same length of 32.

Then apply the file, as [Reload the config](reload-the-config.md) shows. The key is applied without a restart.

- Each entry is a network in CIDR form, and the list holds at most 64. One address is written with its full length, 32 for IPv4 and 128 for IPv6, as in `2001:db8::10/128`.
- When a request comes from inside an entry, the viewer is the last address of `X-Forwarded-For` that is not inside an entry itself.
- When every address of the header is inside an entry, or that last address is no IP address, the server keeps the address of the connection.
- The header is read on HLS, DASH and HTTP-TS. RTMP, RTSP and SRT always use the address of the connection.

> **Caution:** List only your own proxies, as narrowly as you can. A client that connects from inside an entry chooses the address it is counted, kicked and held under, by sending the header itself.

### Know what the API sees

The API reads no forwarded address, and there is no setting for it yet.
Behind the proxy every client of the API has the proxy's address, with two effects:

- The login limits count by that address, so the clients share them. One client's failed logins can make a user name wait for everyone. A burst of first logins can get 429 with `Retry-After: 1`. [Manage users](manage-users.md#know-the-login-limits) describes the limits.
- The `remote` field of each `api: request` line of the log is the proxy's address.

Restrict at the proxy who may reach the API's host name, as you would restrict the listener itself.

### Correct the play URLs

The console builds the play, publish and DVR URLs that it shows from two parts:

- the host of the address you signed in to;
- the ports that the server's listeners are bound to, which `GET /api/v1/me` returns as `endpoints`.

```sh
curl -s -u <user>:<password> https://ops.example.net/api/v1/me | jq .endpoints
```

```json
{
  "http": 8080
}
```

The answer holds ports only, never a host or a path.
That is right when players reach the media listener on the host of the API, at the port it is bound to.
Behind the proxy it is wrong: the console puts the host `ops.example.net` and a listener's port into each URL, and players reach the stream `demo` at `https://media.example.net/live/demo/hls/index.m3u8`.

So the URLs that the console shows, and its player in the page, use the wrong host or port.
Correct the host and the port by hand when you copy a URL. There is no setting for a public media address yet.

## Check it worked

Ask the server through the proxy. `/healthz` takes no credentials:

```sh
curl https://ops.example.net/healthz
```

```json
{"status":"ok"}
```

Play a stream through the proxy from another machine, here the HLS output of `demo`, then list its sessions:

```sh
curl -s -o /dev/null https://media.example.net/live/demo/hls/index.m3u8
curl -s -u <user>:<password> 'https://ops.example.net/api/v1/sessions?stream=demo' | jq -c '.sessions[] | {output, remote, secure}'
```

```json
{"output":"hls","remote":"203.0.113.7","secure":false}
```

`remote` is the address of your machine, not the proxy's.
`secure` describes the connection that the server sees, so it is `false` when the proxy ends TLS and forwards plain HTTP.

To check the server's side without the proxy, send the header yourself from the proxy's host:

```sh
curl -s -o /dev/null -H 'X-Forwarded-For: 203.0.113.7' http://127.0.0.1:8080/live/demo/hls/index.m3u8
```

The session list then holds a session with that `remote`.

## Troubleshooting

**Every session has the proxy's address as its `remote`.**
The proxy sends no `X-Forwarded-For`, or no entry of `sessions.trusted_proxies` holds the address that the proxy's requests come from.
The `remote` that the session shows is that address.

**The server refuses an entry of `sessions.trusted_proxies`.**
An entry is a network with its length. The server refuses a bare address, a host name, a network with bits set past its length, and an entry written twice.

**The console answers 404, or a redirect leads nowhere.**
The proxy serves the API below a path prefix. Give the API the root of a host name.

**A write answers 400 and says that the `X-Requested-By` header is required.**
The proxy removes the header. Pass request headers unchanged.

**Logins answer 429 for users who typed the right password.**
The clients share the login limits behind the proxy, and someone failed to log in with that user name. The `Retry-After` header holds the seconds to wait.

**The console's live updates stop, or come in bursts.**
The proxy buffers the response of `GET /api/v1/events`, or closes it when it is idle for less than 15 seconds.

**The console shows play URLs that do not play.**
The console builds them from the API's host and the listeners' ports. Correct them by hand, as above.

## See also

- [Config file](../reference/config.md#sessions.trusted_proxies) has the entry of `sessions.trusted_proxies`.
- [List and kick sessions](list-and-kick-sessions.md) reads the session records.
- [Use the console](use-the-console.md) covers the console's pages.
- [Allow another origin](allow-another-origin.md) is for a console that is served from another origin than the API.
