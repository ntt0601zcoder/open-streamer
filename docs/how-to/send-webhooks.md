---
title: Send webhooks
description: Deliver events to an HTTP endpoint or to a file.
type: how-to
audience: [operators, developers]
---

The server publishes what happens to it and to its streams as events.
A webhook target is a place the server delivers them to: an HTTP receiver, which gets them as signed `POST` requests, or a local file, which gets one JSON line for each event.
This guide adds a target of each kind, checks the signature in the receiver, chooses the events of a target, and sends a test event.
The targets live in the config file: the API has no route that creates or deletes one.

[Events](../reference/events.md) lists every event and its fields, and states the delivery rules in full.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- `curl`, and a user with the `editor` role. A user with the `viewer` role is enough to read the status of the targets.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.
- For an HTTP target: a receiver that takes a `POST` at a URL you choose. The examples use `https://hooks.example.net/openstreamer`.
- For a file target: a directory that the user that runs the server can write. The examples use `/var/lib/openstreamer/hooks`.

## Steps

### Make a secret

The server signs each request of an HTTP target with a secret that the receiver knows too.
Make one of 32 random bytes:

```sh
openssl rand -hex 32
```

The output is the value that `<hook-secret>` stands for below. Give the receiver the same value.

### Add an HTTP target

Add the target to the `webhooks` section of the config file:

```yaml fragment
webhooks:
  targets:
    - name: ops
      url: https://hooks.example.net/openstreamer
      secret: <hook-secret>
```

- `name` labels the target in the status, the metrics and the logs.
- `url` is where the requests go. Use an `https` URL: over `http`, the headers and the signature cross the network in clear.
- `secret` is the key of the signature: 16 to 1024 bytes of printable ASCII. Without it the requests are not signed.

The server refuses `<hook-secret>` as written, so replace it with your secret.

A receiver that wants a credential of its own gets it through `headers`:

```yaml fragment
webhooks:
  targets:
    - name: ops
      url: https://hooks.example.net/openstreamer
      secret: <hook-secret>
      headers:
        Authorization: <header-value>
```

The secret and the header values are write-only: the API never shows them again.

### Check the signature in the receiver

A signed request carries two more headers:

| Header | Value |
|---|---|
| `X-OpenStreamer-Timestamp` | The Unix time of the attempt, in seconds, such as `1796724000`. |
| `X-OpenStreamer-Signature` | `sha256=` and 64 hexadecimal digits: the HMAC-SHA256, under the secret, of the timestamp, a `.` and the body. |

In the receiver, compute it over the body exactly as it arrived, and compare it in constant time.
Refuse a timestamp that is more than 5 minutes from the receiver's clock, so that nobody can send a recorded request again later.

In Go:

```go
import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"time"
)

// verified reports whether a request was signed with secret. body is the
// request's body exactly as it arrived.
func verified(secret []byte, header http.Header, body []byte) bool {
	stamp := header.Get("X-OpenStreamer-Timestamp")
	seconds, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return false
	}
	if age := time.Since(time.Unix(seconds, 0)); age > 5*time.Minute || age < -5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(stamp + "."))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(header.Get("X-OpenStreamer-Signature")))
}
```

The body is a JSON array of one or more events.
The server may send an event again when the answer to a request is lost, so drop an event whose `id` the receiver has already taken.
Answer with a 2xx status once the events are safe.

The server has no key rotation. To change a secret, let the receiver accept both the old one and the new one for a while.

### Add a file target

A file target writes inside one directory, `webhooks.file_root`.
Create it, and make sure that the user that runs the server can write in it:

```sh
mkdir -p /var/lib/openstreamer/hooks
```

Then name the directory and add the target:

```yaml fragment
webhooks:
  file_root: /var/lib/openstreamer/hooks
  targets:
    - name: audit
      file: /var/lib/openstreamer/hooks/events.jsonl
```

The file of a target goes inside the directory. Nothing else of the config may share it.
The server refuses a config in which the directory is one of these paths, contains one, or lies inside one:

- the config file;
- the TLS files, `server.tls.cert_file` and `server.tls.key_file`;
- `server.assets_dir`;
- the `path` of a `vod` mount;
- `dvr.dir`.

The server creates the file, and rotates it at 100 MiB, keeping 5 rotated files.
[`max_bytes`](../reference/config.md#webhooks.targets.max_bytes) and [`keep`](../reference/config.md#webhooks.targets.keep) change that.

> **Note:** `webhooks.file_root` is restart-required. A file target delivers nothing until the server has started with the directory.

### Choose the events

Without filters, a target gets every event of every stream, but for the `session.*` events.
Three keys narrow that down:

```yaml fragment
webhooks:
  targets:
    - name: ops
      url: https://hooks.example.net/openstreamer
      secret: <hook-secret>
      events: [stream.*, input.switched]
      streams: [cam1]
```

- `events` lists what the target gets: a type, such as `input.switched`, a family, such as `stream.*`, or `*`.
- `streams` lists the streams whose events the target gets. An event that belongs to no stream, such as `config.applied`, passes every `streams` list.

To get the events of every stream but a few, such as noisy test streams, name those in `except_streams` instead:

```yaml fragment
webhooks:
  targets:
    - name: ops
      url: https://hooks.example.net/openstreamer
      secret: <hook-secret>
      except_streams: [test1, test2]
```

A target takes one of the two lists, not both. A stream that you add later is delivered without an edit of the target.

The `session.*` events are opt-in, because any viewer can cause them.
`*` does not match them: a target gets them only when its `events` names them.
To send a target every event, sessions included, name both:

```yaml fragment
webhooks:
  targets:
    - name: everything
      url: https://hooks.example.net/openstreamer
      secret: <hook-secret>
      events: ["*", "session.*"]
```

### Apply the config

Reload the config file:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

The server applies the targets at once, with no restart.
A new target starts, a changed one keeps the events it holds, and a removed one drops them.

When the answer lists `webhooks.file_root` in `restart_required`, restart the server.
[Reload the config](reload-the-config.md) covers the reload and its answers.

### Send a test event

Ask the server for one `webhook.test` event to the target `ops`:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/webhooks/ops/test
```

The server answers 202 with the `id` of the event:

```json
{"id":"6f1c2a9e04b3d7a1-t1"}
```

The answer means that the event is queued, not that it is delivered.
The event goes to that target alone, whatever its filters.

So test the file target with a request of its own:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/webhooks/audit/test
```

The `id` ends with a count of the test events since the server started, so this answer holds `6f1c2a9e04b3d7a1-t2`.

## Check it worked

Read the status of the targets:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/webhooks
```

The answer is one line of JSON, laid out here over several:

```json
{
  "targets": [
    {
      "name": "ops",
      "kind": "http",
      "target": "https://hooks.example.net",
      "disabled": false,
      "queued": 0,
      "delivered": 2,
      "failures": 0,
      "dropped": 0,
      "last_delivered_at": "2026-12-08T10:00:05.528168504Z"
    },
    {
      "name": "audit",
      "kind": "file",
      "target": "events.jsonl",
      "disabled": false,
      "queued": 0,
      "delivered": 2,
      "failures": 0,
      "dropped": 0,
      "last_delivered_at": "2026-12-08T10:00:04.976517609Z"
    }
  ],
  "events": {"published": 3, "dropped": 0}
}
```

A target works when all of these hold:

| Field | What to look for |
|---|---|
| `delivered` | It grew by one after the test event. An HTTP target can take a second to send: an event waits up to `batch_wait_ms` for others to join its request. |
| `queued` | `0`, once the events are sent. |
| `last_delivered_at` | The time of your test. |
| `last_error` | Absent, or older than `last_delivered_at`. It keeps the text of the latest failed attempt. |

For the HTTP target, the receiver has taken a request whose body holds the test event.
For the file target, the last line of the file is the test event:

```sh
tail -n 1 /var/lib/openstreamer/hooks/events.jsonl
```

```json
{"version":1,"id":"6f1c2a9e04b3d7a1-t2","seq":0,"server":"edge-1","type":"webhook.test","time":"2026-12-08T10:00:04.976117974Z","data":{"target":"audit"}}
```

## Troubleshooting

**The server refuses the config and names `webhooks.targets[0] (ops).secret`.**
The secret is shorter than 16 bytes. A `<hook-secret>` left as written is one such value.
Put your own secret there.

**The test answers 404 `not_found`.**
No enabled target has that name.
Reload the config, and check that the target is not `disabled`.

**The test answers 503.**
The queue of the target is full, and every event in it is being sent. Try again.

**`failures` grows, and `last_error` holds a status such as `status 503`.**
The receiver answers with an error, and the server tries the batch again after a backoff.
The server logs `webhook: target failing` when a target starts to fail, and `webhook: target recovered` at its next success.

**`last_error` is `redirect not followed (status 301)`.**
The server follows no redirect. Write the final URL in `url`.

**`dropped` grows.**
The server gave events up: the queue overflowed, the receiver rejected a batch, or a batch failed its last attempt.
The log line `webhook: events dropped` names the reason, at most once every 10 s for one target.
[Events](../reference/events.md#the-queue) lists the reasons.

**The receiver computes another signature.**
Compute the HMAC over the bytes of the body as they arrived, before any JSON decoding.
Check that both sides hold the same secret, with no line break at its end, and that the receiver's clock is right.

**A file target fails with `outside the root in force`.**
The server has not started with the `webhooks.file_root` of the config yet. Restart it.

**A file target fails with `the file_root cannot be opened`.**
The directory is missing, or the user that runs the server cannot reach it. Create it as in the step above.

**The target gets no `session.started`.**
The `session.*` events are opt-in. Add `session.*` to the `events` of the target.

## See also

- [Events](../reference/events.md) lists every event, its fields, and the delivery rules.
- [Config file](../reference/config.md#webhooks) lists every key of a target.
- [`GET /api/v1/webhooks`](../reference/api.md#get-api-v1-webhooks) and [`POST /api/v1/webhooks/{name}/test`](../reference/api.md#post-api-v1-webhooks-name-test) are the two routes of this guide.
- [Monitor with Prometheus](monitor-with-prometheus.md) reads the metrics of the targets.
