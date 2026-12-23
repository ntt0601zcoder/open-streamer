---
title: Troubleshoot
description: Find the cause of a problem from the status fields and the metrics.
type: how-to
audience: [operators]
---

The server says why something does not work in four places: the line it writes when it cannot start, the status of the config, the status of each stream, and the metrics.
This guide reads them in that order, and then lists frequent symptoms with their cause and their fix.

## Before you begin

- A shell on the server's host, to read the journal of the service. The examples use the service of [Run as a service](run-as-a-service.md).
- A user of the API. A viewer reads every status and the metrics.
- `curl` and `jq`.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Check that the server runs

```sh
systemctl is-active openstreamer
curl http://127.0.0.1:8081/healthz
```

A server that runs prints `active`, and answers `{"status":"ok"}` without credentials.

A server that cannot start writes one line that starts with `openstreamer:`, and exits. Read it in the journal:

```sh
journalctl -u openstreamer -o cat -n 20
```

| The line holds | Cause | Fix |
|---|---|---|
| `the config file must be mode 0600` | The file's group or others have a permission on it. | Run `chmod 600` on the file. |
| `no such file or directory`, after `the config file` | The path after `-config` names no file. | Correct the path in the unit. |
| `yaml:`, or a key with `line` and a number | The file is not valid: an unknown key, a wrong type or a refused value, at that place. | Correct the file at that line. |
| `users: no editor` | No user has the editor role. | [Manage users](manage-users.md) adds one. |
| `users[0].password` | The first user's `password` is not a hash. | Make a hash with `openstreamer hash-password`. |
| `bind: address already in use` | Another process holds a listen address. The line names the key, such as `api.listen`. | Stop the other process, or change the key. |
| `bind: permission denied` | The server may not bind a port below 1024. | Add the `AmbientCapabilities` line to the unit, or choose a higher port. |
| `needs server.tls.cert_file and server.tls.key_file` | A `tls_listen` is set without the certificate pair. | [Enable TLS](enable-tls.md) sets the pair. |
| `one contains the other` | Two paths of the config overlap. The line names both keys, such as `server.assets_dir` and `the config file`. | Move one of the two, as the line says. |
| `server.assets_dir` or `server.transcoder.binary`, then `no such file or directory` | The key names a path that does not exist. | Create the directory, or correct the key. |

The exit code says which kind of end it was:

| Code | Meaning |
|---|---|
| 0 | The server stopped in order, after `SIGTERM` or `SIGINT`. |
| 1 | The server ended on an error while it ran, such as a listener that failed. |
| 2 | The server did not start: a wrong command line, a config it refuses, or a start-up error. |

### Read the status of the config

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/config/status
```

```json
{
  "etag": "\"…\"",
  "loaded_at": "2026-12-08T10:00:22.418305127Z",
  "stale": false,
  "load_errors": [
    "streams[3] (lobby): line 33: outputs.play_auth: needs sessions.token_secret",
    "stream \"ladder\": check: transcode: encoding needs the transcoder, which is not configured"
  ],
  "restart_required": ["server.log.format"]
}
```

| Field | When it shows a problem | What it means | Fix |
|---|---|---|---|
| `load_errors` | It is not empty. | Each entry is a part of the config that does not run, with the reason. | See the two forms below. |
| `last_reload_error` | It is present. | The latest reload failed, and the server kept the config it ran. | Correct the file, then reload. |
| `stale` | It is `true`. | The file on disk is not the config in force: an edit by hand waits for a reload. Until then the API refuses every write with 409 `config_changed`. | Reload. |
| `restart_required` | It is not empty. | The keys it lists are stored, and take effect only at the next start. | Restart the server. |
| `certificate.last_error` | It is present. | The latest read of the TLS files failed, and the server kept the certificate it had. | Install both files again. |

An entry of `load_errors` has one of two forms:

- **`streams[3] (lobby): line 33: …`** names an entry that the server refused when it started, by its place in the file. The server skipped the entry and started the rest, so the stream is in no status. While the file holds the entry, every reload and every write of another stream is refused with the same error. Correct the entry in the file and reload, or write the stream again through the API.
- **`stream "ladder": check: …`** names a stream that the server accepted and could not run. The stream is `stopped`, and its `last_error` holds the same reason. Remove what stands in its way. Every later edit and every reload try the stream again, and answer `started` for it once it runs.

[Reload the config](reload-the-config.md) explains the other fields.

### Read the status of a stream

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/demo/status | jq '{state, last_error, last_error_at, active_input, restarts}'
```

```json
{
  "state": "starting",
  "last_error": "input 0: pipeline: open: ingest: rtsp: open rtsp://<user>:xxxxx@camera.example.net/stream1: rtsp: dial: dial tcp 192.0.2.10:554: connect: connection refused",
  "last_error_at": "2026-12-08T10:00:35.366040183Z",
  "active_input": -1,
  "restarts": 0
}
```

`GET /api/v1/status` returns the same document for every stream in one answer.

`state` says where the stream is:

| State | Meaning | Look at |
|---|---|---|
| `running` | An input is active. | Nothing: the stream works. |
| `starting` | No input has been active since the stream was built. | `last_error`: the inputs fail, or have not connected yet. |
| `no_input` | An input was active, and none is now. | `last_error`, and the source itself. |
| `backoff` | The stream failed, and waits to be built again. | `last_error`, and `restarts`, which counts those rebuilds. |
| `stopped` | Nothing runs the stream: it is disabled, or the server left it stopped. | `load_errors` of the config's status. |

`last_error` starts with the part of the stream that failed:

| It starts with | The part |
|---|---|
| `input` and a number | One input, by its index in `inputs`, counted from 0. |
| `inputs:` | The inputs as a whole. |
| `transcoder:` or `thumbnailer:` | The transcoder that makes the renditions, or the thumbnails. |
| `watermark:` | The watermark. The stream keeps the watermark it had. |
| `dvr:` | The recording. |
| `build:` or `check:` | The build of the stream, or the check before it. |

The error is kept after the stream recovers, until an edit rebuilds the stream or an editor restarts it. `last_error_at` says when it happened: on a stream that is `running`, an old time is a problem that passed.

The other fields narrow a problem down: `active_input` is the index of the input in use, or -1; `input_switches` counts the changes of input; `outputs` and `served` say what the stream serves, and under which names.

### Follow the stream in the log

The log has more than the last error. Read the lines of one stream:

```sh
journalctl -u openstreamer -o cat | jq -cR 'fromjson? | select(.stream == "demo")'
```

[Read the logs](read-the-logs.md) explains the fields, and how to turn on the `debug` level.

### Restart one stream

When a source or a player hangs and the status shows nothing wrong, restart the stream alone. The other streams run on.
It takes a user of the editor role:

```sh
curl -s -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/streams/demo/restart | jq '{state, generation}'
```

The server ends the running generation of the stream and builds it again from the same config: the inputs reconnect, and the transcoder is a new process.
The players of the stream reconnect. A publisher that sends to the stream stays connected.

The answer is 202 with the status of that moment, before the new generation is up. Read the status again: `generation` is higher than before, and `state` becomes `running`.
A `backoff` ends at once. A stream that is disabled, or that still cannot run, answers 409 `not_running`.
For a stream that the server left stopped, the call applies the config again. A fault elsewhere in the config then refuses the call: 409 `config_invalid_entries` while the config holds entries that the start skipped, and 422 `invalid_config` when the config is refused.

A restart is no cure for a fault in the source or in the config. When the problem comes back, look for its cause with the steps above.

### Read the metrics

The metrics show what a status cannot: how often something happens.

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/metrics | grep -E '^openstreamer_(streams|stream_up|config_)'
```

| Metric | What a problem looks like |
|---|---|
| `openstreamer_streams` | Streams counted under a `state` other than `running`. |
| `openstreamer_stream_up` | 0: the stream has no active input. |
| `openstreamer_stream_restarts_total` | The series with `reason="failure"` grows: the stream fails and is rebuilt, again and again. An editor's restarts count under `reason="operator"`. |
| `openstreamer_stream_input_switches_total` | It grows: the stream moves between its inputs. |
| `openstreamer_config_load_errors` | Above 0: `load_errors` has entries. |
| `openstreamer_config_reloads_total` | The series with `result="error"` grows: reloads fail. |
| `openstreamer_config_restart_required` | 1: a key waits for a restart. |
| `openstreamer_transcoder_exits_total` | It grows: transcoders exit, or fail to start. |
| `openstreamer_transcoder_encoder_fallbacks_total` | It grows: a rendition fell back to the software encoder. |
| `openstreamer_push_up` | 0: the push does not publish, though it is switched on. `openstreamer_push_failures_total` counts its failed attempts. |
| `openstreamer_play_refused_total` | It grows: the token check, a playback policy or a [player limit](limit-players.md) refuses play requests. Its `reason` says why. |
| `openstreamer_publish_refused_total` | It grows: the server refuses publishers. Its `reason` says why. |
| `openstreamer_api_auth_blocked_total` | It grows: logins wait after failures, and get 429. |
| `openstreamer_tls_certificate_reloads_total` | The series with `result="error"` grows: the certificate files do not load. |
| `openstreamer_webhook_failures_total` | It grows: deliveries to a webhook target fail. Its `reason` says how. |

The [metrics reference](../reference/metrics.md) lists each metric with its labels, and the meaning of each `reason`.
[Monitor with Prometheus](monitor-with-prometheus.md) turns the first ones into alerts.

### Find the symptom

#### The server and its config

| Symptom | Cause | Fix |
|---|---|---|
| The service starts again every few seconds. | The server refuses to start. | Read its line in the journal, as in the first step. |
| The API does not answer from another machine. | `server.api.listen` is on loopback by default. | Reach the API through `server.api.tls_listen`. |
| An edit of the file changed nothing. | The file was not reloaded: `stale` is `true`. | Reload. |
| A reload changed nothing for one key. | The key is in `restart_required`. | Restart the server. |
| A write answers 409 `config_changed`. | An edit by hand waits for a reload. | Reload, then write again. |
| A write answers 412. | The `ETag` is old. Every tag is new after a restart. | Read again, then write. |
| A write answers 422. | The server refuses the content, and applied nothing. | Read `errors` in the answer: it lists every problem. |
| A write answers 500 `config_write_failed`. | The server cannot write in the directory of the config file. | Give the directory to the user that runs the server. |
| A reload answers 409 `config_unreadable`. | The server cannot read the file, or the file's mode is not 0600. | Run `chmod 600` on the file. |

#### A stream

| Symptom | Cause | Fix |
|---|---|---|
| The stream is `stopped`, and says that the server's `rtmp`, `rtsp` or `srt` listener is off. | The stream has an output whose listener the server does not have. | Set the listener and reload, or turn the output off. |
| The stream is `stopped`, and says that encoding needs the transcoder. | The server found no `ostranscoder` at start. | Install the transcoder, then restart. |
| The stream is `stopped`, and says that a file is read through a VOD mount. | An input is a file path. | [Serve a VOD library](serve-a-vod-library.md) reads the file through a mount. |
| The stream is `stopped`, and says `unknown query key` or that a `copy://` input takes no query. | The URL of a `udp://`, `srt://` or `copy://` input, or of an `rtmp://` or `rtmps://` input with `mode=listen`, has an option the server does not know. Version 2.0.0 ignored it. | Remove the option. [Inputs](../reference/inputs.md#options-in-the-query-of-the-url) says which ones each input takes. |
| The stream is `stopped`, and says that `source` is not supported, that a UDP URL takes no password, that the part before `@` is the name of a network interface, or that the URL names two interfaces. | A `udp://` URL has a sender's address, a password or two interfaces. Version 2.0.0 ignored them. | Keep the group, the port and at most one interface, as in `udp://233.252.0.1:5000?iface=eth1`. [Inputs](../reference/inputs.md#udp) has the form. |
| The picture of a `udp://` input breaks up under load. | The socket's receive buffer is too small for the bursts of the source. | Raise `net.core.rmem_max`, as [Inputs](../reference/inputs.md#the-receive-buffer) shows. |
| The stream is in no status, and `load_errors` names it by its place in the file. | The server refused the entry at start. | Correct the entry, then reload. |
| The stream stays `starting`. | No input opens: a wrong address, wrong credentials, or a source that is down. `last_error` has the reason, with the URL's secrets masked. | Correct the input, or the source. |
| The stream is `no_input`. | The source stopped, and no other input works. | Bring the source back. [Fail over between inputs](fail-over-between-inputs.md) adds a backup. |
| The stream moves between `backoff` and `starting`. | The stream fails after each build. `last_error` names the part. | Correct that part of the stream. |
| An HLS or DASH player gets 403. | The stream requires a play token, and the request has none, or one that does not verify. | [Require play tokens](require-play-tokens.md) mints a token. |
| A publisher is refused. | The path, the token or a limit. `openstreamer_publish_refused_total` has the reason. | [Publish to the server](publish-to-the-server.md) covers the paths and the tokens. |

#### Logins

| Symptom | Cause | Fix |
|---|---|---|
| A request answers 401. | The name or the password is wrong, the user is not in the config in force, or the sign-in token has ended. | Check the user, and that the config was applied. With a token, sign in again. |
| A request answers 429. | The address and the user name wait after failed logins. | Wait as the `Retry-After` header says. |
| A request answers 403. | The user's role may not call the route. | Use a user with the role that the message names. |
| A write answers 400, and names `X-Requested-By`. | Every write needs that header. | Add `-H 'X-Requested-By: curl'`. |

## Check it worked

The problem is gone when the three sources agree. List every stream with its state:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/status | jq -r '.streams[] | "\(.name) \(.state)"'
```

```text
demo running
```

Read the fields of the config's status that report a problem:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/config/status | jq '{stale, load_errors, last_reload_error, restart_required}'
```

```json
{
  "stale": false,
  "load_errors": [],
  "last_reload_error": null,
  "restart_required": []
}
```

`jq` prints `null` for `last_reload_error` when the status does not hold the field.

Then check the stream's metric, which is 1 while an input of the stream is active:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/metrics | grep '^openstreamer_stream_up'
```

```text
openstreamer_stream_up{stream="demo"} 1
```

## See also

- [Reload the config](reload-the-config.md) reads the status of the config after a reload.
- [Read the logs](read-the-logs.md) reads the log of the service.
- [Use the API](use-the-api.md#read-an-error) lists the error codes of the API.
- [Metrics](../reference/metrics.md) lists every metric.
