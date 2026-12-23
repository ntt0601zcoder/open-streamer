---
title: Allow another origin
description: Let a console on another origin call the API.
type: how-to
audience: [operators]
---

A browser lets a page call an API on another origin only when that API allows the page's origin, through CORS.
The embedded console needs no CORS: its page and the API share an origin.
A console on another origin does: `osconsole`, or the embedded console of another server.
This guide lists such an origin in `server.api.cors`, restarts the server, and checks what the API sends.

CORS is off by default.

## Before you begin

- The origin of the console's page: the scheme, host and port in the browser's address bar when the console is open. The examples use `osconsole` on its default address, `http://127.0.0.1:8090`.
- A running server, a way to edit its config file, and a way to restart it. The examples use the service and the paths of [Run as a service](run-as-a-service.md).
- `curl`, to check the result.

## Steps

### Write the origin as a browser sends it

The server compares an origin as a string with the `Origin` header that the browser sends.
So write each origin exactly in that form, `scheme://host:port`:

- the scheme is `http` or `https`;
- the host is in lower case, an IPv4 address is four numbers separated by dots, and an IPv6 address is in brackets, in its shortest form;
- the port is left out when it is the scheme's default, 80 for `http` and 443 for `https`;
- there is no path, not even `/`, and no query, fragment or user name.

| The page's address | Its origin |
|---|---|
| `http://127.0.0.1:8090/` | `http://127.0.0.1:8090` |
| `https://console.example.net/` | `https://console.example.net` |
| `http://[2001:db8::1]:8081/console/` | `http://[2001:db8::1]:8081` |

### List the origin

Add the origin to `server.api.cors.origins` in the config file.
The block below shows each key with its default, apart from `origins` and `expose_headers`:

```yaml fragment
server:
  api:
    listen: "127.0.0.1:8081"
    cors:
      origins: [http://127.0.0.1:8090]
      methods: [GET, HEAD, PUT, DELETE, POST]
      headers: [Authorization, If-Match, If-None-Match, Content-Type]
      expose_headers: [ETag, Retry-After]
      credentials: false
      max_age_sec: 600
```

| Key | What it sets | Default |
|---|---|---|
| [`origins`](../reference/config.md#server.api.cors.origins) | The origins whose pages may call the API: at most 16, none repeated. `*` allows any origin, and must then be the only entry. | None: CORS is off. |
| [`methods`](../reference/config.md#server.api.cors.methods) | The methods that a preflight allows. Only the API's methods may be listed, none repeated. | `GET`, `HEAD`, `PUT`, `DELETE`, `POST` |
| [`headers`](../reference/config.md#server.api.cors.headers) | The request headers that a preflight allows, none repeated, compared without case. | `Authorization`, `If-Match`, `If-None-Match`, `Content-Type` |
| [`expose_headers`](../reference/config.md#server.api.cors.expose_headers) | The response headers that the page may read. | `ETag` |
| [`credentials`](../reference/config.md#server.api.cors.credentials) | `true` lets a page send the browser's own cookies or remembered login. It is refused with `*`. The console never needs it. | `false` |
| [`max_age_sec`](../reference/config.md#server.api.cors.max_age_sec) | How long a browser caches a preflight answer, from 0 to 86400 seconds. `0` means not at all. | `600` |

An empty or absent list takes its default.
`Authorization` and `X-Requested-By` are always allowed, whatever `headers` holds: every route that takes credentials needs the first, and every write needs the second.

Add `Retry-After` to `expose_headers` for a console, as the example does.
The console needs `ETag`, the default, to save a stream with `If-Match`.
Without `Retry-After`, the page cannot read how long a 429 asks it to wait.
It then also tells a full event feed apart from another 503 by the body's text only, and retries after its own 5 seconds.

> **Caution:** List exact origins.
> With `*`, a script on any web site that you visit can call the API from your browser and read its answers, even on a server in your private network.
> Keep `credentials` at `false`.

### Restart the server

Like every `server.api` key, `server.api.cors` takes effect at the next start.
A reload stores the change and lists the changed keys under `restart_required`, such as `server.api.cors.origins`.
Restart the server:

```sh
sudo systemctl restart openstreamer
```

A config with a wrong origin does not start, and an edit through the API answers 422.
The error names the entry, and for an origin spelled another way than a browser sends it, gives the form to write:

```text
server.api.cors.origins[0]: write it as scheme http, host console.example.net, port 8090
```

## Check it worked

Send a preflight, as a browser does before a write, from the listed origin:

```sh
curl -s -i -X OPTIONS \
  -H 'Origin: http://127.0.0.1:8090' \
  -H 'Access-Control-Request-Method: PUT' \
  http://127.0.0.1:8081/api/v1/streams/demo
```

The answer is a 204 with the preflight's headers. A preflight needs no login:

```text
HTTP/1.1 204 No Content
Access-Control-Allow-Headers: Authorization, If-Match, If-None-Match, Content-Type, X-Requested-By
Access-Control-Allow-Methods: GET, HEAD, PUT, DELETE, POST
Access-Control-Allow-Origin: http://127.0.0.1:8090
Access-Control-Expose-Headers: ETag, Retry-After
Access-Control-Max-Age: 600
Cache-Control: no-store
Vary: Origin
X-Content-Type-Options: nosniff
```

Send the same preflight from an origin that is not listed, such as `http://192.0.2.9:8090`.
The answer is a 403:

```json
{"error":{"code":"forbidden","message":"this origin is not in server.api.cors.origins"}}
```

Then sign in from the console on the listed origin.

## What the API sends

- **CORS off**, with `origins` empty or absent: no response has a `Vary` or an `Access-Control-*` header.
- **CORS on**: every response of the API has `Vary: Origin`, even to a request with no `Origin` header or one that is not listed.
- **A listed origin** gets `Access-Control-Allow-Origin` and `Access-Control-Expose-Headers` on every status, a 401 and a 429 included, so that the page can read the error. With `credentials`, it also gets `Access-Control-Allow-Credentials: true`.
- **Any other origin** is served without those headers, so the browser keeps the answer from the page.
- **A preflight** is an `OPTIONS` request with `Access-Control-Request-Method`. It needs no login, and never counts against the limits on failed logins. From a listed origin it is a 204 with `Access-Control-Allow-Methods`, `Access-Control-Allow-Headers` and `Access-Control-Max-Age`. From any other origin it is a 403 `forbidden`.

The request metrics count a preflight under the route `preflight`, whatever its path, as [the API's metrics](../reference/metrics.md) say.

## Local Network Access and https pages

- **Local Network Access.** Chrome may ask the user once before a page on a public address, such as `https://console.example.net`, reaches a server on a private or loopback address. Allow it. When a preflight asks for it with `Access-Control-Request-Private-Network: true`, a listed origin also gets `Access-Control-Allow-Private-Network: true`.
- **An https page and an http server.** A console served over `https` cannot call an `http://` server that is not on loopback: browsers block it as mixed content, and the console refuses it before it tries. Serve that server's API over `server.api.tls_listen`, as [Enable TLS](enable-tls.md) shows.
- **Loopback.** Chromium and Firefox let an `https` page call a loopback server such as `http://127.0.0.1:8081`. Safari does not: it blocks the call even on loopback.

## Troubleshooting

**The console says "Can't reach" the server.**
The server does not list the page's origin, it was not restarted after the edit, or it is down.
Send the preflight above with the page's origin. A 403 means the origin is not listed in the form the browser sends it.

**`write it as scheme …` at start or on an edit.**
The origin is spelled another way than a browser sends it, such as with a capital letter or a default port.
Write it as the error says.

**`is not an origin`.**
The entry has a path, a trailing `/`, a query or credentials, or a scheme other than `http` and `https`.
The error names the entry by its position. It quotes the entry only when the entry holds neither `://` nor `@`, so a URL with credentials never shows in it.

**An error about `*`.**
`*` must be the only origin, and `credentials` cannot be `true` while `origins` holds it.

## See also

- [`server.api.cors.origins`](../reference/config.md#server.api.cors.origins) and the other keys of the block in the config reference.
- [Run osconsole](run-osconsole.md) serves the console on its own origin.
- [Use the console](use-the-console.md) shows how to switch to another server.
- [Reload the config](reload-the-config.md) explains `restart_required`.
