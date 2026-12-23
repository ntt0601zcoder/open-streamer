---
title: Enable TLS
description: Serve HTTPS, RTMPS and RTSPS with one certificate pair.
type: how-to
audience: [operators]
---

One certificate pair secures every TLS listener of the server: HTTPS for the media, HTTPS for the API, RTMPS and RTSPS.
This guide puts the pair in place, turns the TLS listeners on, and checks them.
It then replaces the certificate without a restart.

## Before you begin

- A running server, its config file, and a way to restart it. The examples use the service and the paths of [Run as a service](run-as-a-service.md).
- A certificate and its private key, as two PEM files. The examples name them `fullchain.pem` and `privkey.pem`.
- `curl`, to check the result.

The certificate file holds the certificate first, then its chain.
Every TLS listener presents this one certificate, so it carries every name that clients use for the server.
The examples use the name `media.example.net`.

To try the guide without a certificate authority, make a pair that signs itself, for the names `localhost` and `127.0.0.1`:

```sh
openssl req -x509 -newkey rsa:2048 -nodes -days 30 -batch \
  -addext 'subjectAltName=DNS:localhost,IP:127.0.0.1' \
  -keyout privkey.pem -out fullchain.pem
```

No client trusts such a pair. Use it for a test only.

## Steps

### Put the pair in place

```sh
install -o openstreamer -g openstreamer -m 0644 fullchain.pem /etc/openstreamer/tls/fullchain.pem
install -o openstreamer -g openstreamer -m 0600 privkey.pem /etc/openstreamer/tls/privkey.pem
```

The user that runs the server must be able to read both files.
On Unix, a key file that its group or others can read gets one warning in the log at start, and the server still starts.

### Name the pair and the listeners

Name the two files under `server.tls`, and give a `tls_listen` to each listener that should have TLS, beside its `listen`:

```yaml fragment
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
  rtmp:
    listen: ":1935"
    tls_listen: ":1936"
    app: live
  rtsp:
    listen: ":554"
    tls_listen: ":322"
    app: live
```

| Key | What the TLS listener serves |
|---|---|
| `server.http.tls_listen` | HLS, DASH, HTTP-TS and the recordings, over HTTPS. |
| `server.api.tls_listen` | The API, the console and this documentation, over HTTPS. |
| `server.rtmp.tls_listen` | RTMPS, to play and to publish. |
| `server.rtsp.tls_listen` | RTSPS, to play and to publish. |

These rules apply:

- No `tls_listen` has a default. Set only the ones you want.
- A `tls_listen` opens a second listener that serves what its plain listener serves. The plain listener stays: plain HTTP is not redirected, and gets no HSTS header.
- `server.rtmp` and `server.rtsp` may have either listener, or both.
- A `tls_listen` without the pair is a config error, and so is one of the two files without the other.
- The lowest version is TLS 1.2. HTTPS is HTTP/1.1. The server asks for no client certificate.

`server.api.listen` stays plain HTTP, whatever the pair. Keep it on loopback, and reach the API from the network through `server.api.tls_listen`.

SRT has no TLS listener. [Protect SRT with a passphrase](protect-srt-with-a-passphrase.md) encrypts an SRT output.

### Restart the server

The server reads the paths of `server.tls`, and every `server.api` key, only when it starts. A `tls_listen` needs the certificate the server started with, so the first one always waits for a restart:

```sh
systemctl restart openstreamer
```

### Turn on SRTP for RTSPS

This step is optional.
Without it, an RTSPS session carries its RTP interleaved on the TLS connection, and a player that offers only UDP gets status 461.

`server.rtsp.srtp` makes every session of the RTSPS listener carry SRTP.
The server gives each track its own key in the session description, which only travels inside TLS. So the key needs `server.rtsp.tls_listen`.

```yaml fragment
server:
  tls:
    cert_file: /etc/openstreamer/tls/fullchain.pem
    key_file: /etc/openstreamer/tls/privkey.pem
  rtsp:
    listen: ":554"
    tls_listen: ":322"
    app: live
    udp: true
    srtp: true
```

With `udp` as well, an RTSPS session may be set up over UDP, with its RTP and RTCP under SRTP.
One pair of UDP ports then serves both listeners, so `listen` and `tls_listen` must name the same host.
The plain listener never carries SRTP.

> **Note:** The keys are exchanged with SDES. A player that speaks only MIKEY, such as GStreamer, cannot play the RTSPS listener while `srtp` is on. Give such a player the plain listener, or leave `srtp` off.

Restart the server after this edit too.

### Replace the certificate

Only the content of the two files is live. Put the new pair over the old one, under the same names:

```sh
install -o openstreamer -g openstreamer -m 0644 fullchain.pem /etc/openstreamer/tls/fullchain.pem
install -o openstreamer -g openstreamer -m 0600 privkey.pem /etc/openstreamer/tls/privkey.pem
kill -HUP "$(pidof openstreamer)"
```

The server looks at the two files every 30 seconds, and takes a new pair without a restart.
`SIGHUP` and `POST /api/v1/reload` read the pair at once, so the last command is optional.

- New handshakes get the new certificate. Sessions in progress are not touched.
- A pair that does not load keeps the certificate in force. The server logs `server: tls: reload failed` once, and tries again at every look.
- The two paths may be symbolic links. The server follows them, and a link that points to a new file counts as a change.
- A change of `cert_file` or of `key_file` needs a restart, and so does `server.api.tls_listen`. The `tls_listen` of `server.http`, `server.rtmp` and `server.rtsp` is applied by a reload, in a server that started with a certificate.

## Check it worked

Read what the server wrote when it started:

```sh
journalctl -u openstreamer -o cat -n 20
```

The server prints one line for each TLS listener, named `https`, `api-tls`, `rtmps` or `rtsps`, with its address.
The log also has the line of the certificate:

```json
{"time":"2026-12-08T10:00:22.418305127Z","level":"INFO","msg":"server: tls: certificate loaded","not_after":"2027-03-08T10:00:00Z","names":["media.example.net"]}
```

Ask the API over HTTPS. `/healthz` takes no credentials:

```sh
curl https://media.example.net:8444/healthz
```

```json
{"status":"ok"}
```

With the pair that signs itself, tell `curl` to trust it: `curl --cacert fullchain.pem https://localhost:8444/healthz`.

The status of the config describes the certificate in force:

```sh
curl -u <user>:<password> https://media.example.net:8444/api/v1/config/status
```

```json
{
  "etag": "\"…\"",
  "loaded_at": "2026-12-08T10:00:22.417527197Z",
  "stale": false,
  "load_errors": [],
  "restart_required": [],
  "certificate": {
    "not_after": "2027-03-08T10:00:00Z",
    "names": ["media.example.net"],
    "loaded_at": "2026-12-08T10:00:22.418232809Z"
  }
}
```

| Field of `certificate` | Meaning |
|---|---|
| `not_after` | When the certificate expires. |
| `names` | The names and the IP addresses that the certificate is for. |
| `loaded_at` | When the server first read this certificate. A replaced certificate has a new time. |
| `last_error` | Present while the latest read of the files failed. The certificate in force is then the one before it. |

A stream named `demo` now also plays at these addresses:

| Output | Address |
|---|---|
| HLS | `https://media.example.net:8443/live/demo/hls/index.m3u8` |
| RTMPS | `rtmps://media.example.net:1936/live/demo` |
| RTSPS | `rtsps://media.example.net:322/live/demo` |

Three metrics follow the certificate, and the [metrics reference](../reference/metrics.md#tls) describes them:

- `openstreamer_tls_certificate_not_after_seconds` is the time of expiry. Alert on it before the certificate runs out.
- `openstreamer_tls_certificate_reloads_total` counts the reads of the files by result.
- `openstreamer_tls_handshake_failures_total` counts every connection that did not finish a handshake. A health check that connects and sends nothing counts too, so do not alert on its raw rate.

## Troubleshooting

**The server does not start, and says that a `tls_listen` needs `server.tls.cert_file` and `server.tls.key_file`.**
The config sets a `tls_listen` and no pair. Add `server.tls`, or remove the `tls_listen`.

**The server does not start, and says that a file holds a certificate, not a private key.**
`key_file` names the certificate. Swap the two keys.

**The server does not start, and says that the private key does not match the public key.**
The two files come from different pairs. Install the key that belongs to the certificate.

**The log warns that a certificate is set and no `tls_listen` is.**
The pair loads, and nothing is served over TLS. Set at least one `tls_listen`, then restart.

**After a replacement, the log has `server: tls: reload failed`.**
The server kept the old certificate. `certificate.last_error` of the status holds the reason, and names the file by its key, such as `server.tls.key_file`.
Install both files of the new pair again. The server reads them at its next look.

**`curl` refuses the certificate.**
The name in the address is not one of `names`, or the client does not trust the authority that signed the certificate.

**A player cannot play RTSPS.**
Without `server.rtsp.srtp`, RTSPS is interleaved only: set the player to TCP.
With `server.rtsp.srtp`, the player must speak SDES.

## See also

- [Config file](../reference/config.md#server.tls.cert_file) has the entries of the keys of this guide.
- [Play a stream](play-a-stream.md) lists the address of every output.
- [Pull a stream](pull-a-stream.md) and [Publish to the server](publish-to-the-server.md) cover inputs over RTMPS and RTSPS.
- [Reload the config](reload-the-config.md) explains `restart_required`.
