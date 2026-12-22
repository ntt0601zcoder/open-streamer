---
title: Read the logs
description: Set the log level and format, and read the fields.
type: how-to
audience: [operators]
---

The server writes its log to standard error, one line per record.
This guide sets the level and the format of the log, reads the fields of a line, and filters the lines of one stream.
It also says what the log never holds, so that you can ship it to a log store as it is.

## Before you begin

- A running server, and a way to edit its config file and to restart it.
- A way to read the server's standard error. The examples read the journal of the `openstreamer` service, which [Run as a service](run-as-a-service.md) sets up.
- `jq`, for the examples that filter JSON lines.

## Steps

### Set the level and the format

Two keys of the config file set the log:

| Key | Values | Default |
|---|---|---|
| `server.log.level` | `debug`, `info`, `warn` or `error`: the lowest level that the server logs. | `info` |
| `server.log.format` | `json`, or `text` for a terminal. | `json` |

Write them under `server`, beside the keys the section already holds:

```yaml fragment
server:
  log:
    level: debug
    format: json
```

The level changes while the server runs. [Reload the config](reload-the-config.md), or send the edit through the API, and the next line is judged by the new level:

```sh
kill -HUP "$(pidof openstreamer)"
```

The server says so with the line `server: log: the level changed`, at `info`. Its field `log_level` is the new level.

The format is read at start only. A reload lists `server.log.format` in `restart_required` until you restart the server:

```sh
systemctl restart openstreamer
```

### Read a line

In the `json` format a line is one JSON object:

```json
{"time":"2026-12-08T10:00:22.418305127Z","level":"INFO","msg":"api: request","method":"GET","route":"/api/v1/streams/{name}/status","status":200,"duration":1597562,"remote":"127.0.0.1:33214","user":"ops"}
```

Every line has the first three fields. The others depend on the message.

| Field | Meaning |
|---|---|
| `time` | When the server wrote the line, by its clock and in its time zone. `Z` stands for UTC. |
| `level` | `DEBUG`, `INFO`, `WARN` or `ERROR`. |
| `msg` | The message. It starts with the part of the server that wrote it, such as `api:`, `server:`, `stream:`, `dvr:`, `webhook:` or `transcode:`. |
| `stream` | The name of the stream that the line is about. Every line of a stream's own work has it. |
| `input` | The index of an input in the stream's `inputs`, counted from 0. |
| `err` or `error` | The text of an error. |
| `method`, `route`, `status`, `duration`, `remote`, `user` | The fields of an `api: request` line. |

The server writes one `api: request` line for each request to the API:

- `route` is the pattern of the route, not the path of the request. It is `unmatched` for a request that no route answers. With `server.api.cors.origins` set, it is `preflight` for a CORS preflight, whatever the path.
- `status` is the status code of the answer.
- `duration` is the time the request took, in nanoseconds.
- `remote` is the address and the port of the client.
- `user` is the name of the user. A request that did not log in has no `user`.

The line never holds a header, a query or a body.
A restart of one stream over the API also writes the line `stream: restarting`, whose `stream` names it. A stream that was left stopped is started, not restarted, and has no such line.

The `text` format writes the same fields as `name=value` pairs. It writes the time to the millisecond, and a duration with its unit:

```text
time=2026-12-08T10:00:22.418Z level=INFO msg="api: request" method=GET route=/api/v1/streams/{name}/status status=200 duration=1.597562ms remote=127.0.0.1:33214 user=ops
```

### Filter the lines

Read the lines of one stream, here `demo`:

```sh
journalctl -u openstreamer -o cat | jq -cR 'fromjson? | select(.stream == "demo")'
```

Read the warnings and the errors only:

```sh
journalctl -u openstreamer -o cat | jq -cR 'fromjson? | select(.level == "WARN" or .level == "ERROR")'
```

`fromjson?` skips the lines that are not JSON. The server writes two kinds of them, in either format:

- At start it prints one line per listener on standard output: the listener's name and its address, such as `api 127.0.0.1:8081`.
- A server that cannot start writes one line on standard error that starts with `openstreamer:` and gives the reason.

### Know what the log never holds

The server rewrites every line before it writes it, so the log holds no secret:

- A URL is written with its credentials hidden. The password of its user information, and the value of a query parameter with a secret name such as `token`, are each written as `xxxxx`.
- A field with a secret name, such as `token`, `password`, `passphrase`, `secret`, `authorization` or `key`, has the value `xxxxx`.
- An `api: request` line holds the route's pattern, and no header, query or body.
- An error about a file names the config key that points to the file, such as `server.assets_dir`, and not the file's path on the host.

This is the line of an input that the server cannot reach. The input's URL holds a camera's user name and password:

```json
{"time":"2026-12-08T10:00:35.366040183Z","level":"WARN","msg":"stream: input failed","stream":"demo","input":0,"err":"pipeline: open: ingest: rtsp: open rtsp://<user>:xxxxx@camera.example.net/stream1 rtsp: dial: dial tcp 192.0.2.10:554: connect: connection refused"}
```

The server writes the camera's user name where this example has `<user>`. It hides only the password.

The server logs no line for a play request or a publish that it refuses.
It counts them in `openstreamer_play_refused_total` and `openstreamer_publish_refused_total`, which the [metrics reference](../reference/metrics.md#play-sessions-and-tokens) describes.

## Check it worked

Make a request to the API, then read the newest lines of the log:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/me
journalctl -u openstreamer -o cat -n 5
```

One of them is the `api: request` line of your request, in the format you chose. Its `route` is `/api/v1/me`, its `status` is 200, and its `user` is your user name.

Then check that no key waits for a restart:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/config/status
```

`restart_required` is empty, or it no longer lists `server.log.format`. The level never appears there.

## Troubleshooting

**The format did not change.**
`server.log.format` takes effect only at the next start. A reload stores it and lists it in `restart_required`. Restart the server.

**The level did not change.**
A hand edit of the file waits for a reload. Reload, then read `last_reload_error` of `GET /api/v1/config/status`: a file that is refused changes nothing.

**The server does not start after the edit.**
A value that is not in the table above is refused, and the server writes one line and exits:

```text
openstreamer: server.log.level: "verbose", want debug, info, warn or error
```

Fix the value and start the server again.

**`jq` stops with a parse error.**
A line of the journal is not JSON: one of the server's plain lines, or a line of the `text` format. Use `jq -R` with `fromjson?`, as in the examples.

**The log has no line about a refused viewer.**
The server does not log refusals. Read `openstreamer_play_refused_total`, by `output` and `reason`.

## See also

- [Config file](../reference/config.md#server.log.level) has the entries of the two keys.
- [Monitor with Prometheus](monitor-with-prometheus.md) scrapes the counters that the log leaves out.
- [Reload the config](reload-the-config.md) explains `restart_required`.
- [Run as a service](run-as-a-service.md) runs the server under systemd, which keeps its log in the journal.
