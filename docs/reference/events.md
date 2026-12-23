---
title: Events
description: Every event the server publishes, how a target receives it, and the v1 event names.
type: reference
audience: [operators, developers]
---

The server publishes what happens to it and to its streams as events: versioned JSON objects.
It delivers them to the targets of the config's [`webhooks`](config.md#webhooks) section, which are HTTP receivers and local files.
The same events also go, live, to the API's event feed, [`GET /api/v1/events`](api.md#get-api-v1-events).

Publishing never waits: no stream, edit or API call waits for a target.
A target that is slow or down holds and drops events in its own queue, and never delays another target.
[Send webhooks](../how-to/send-webhooks.md) sets up a target.

## The event object

One event, laid out here over several lines:

```json
{
  "version": 1,
  "id": "6f1c2a9e04b3d7a1-42",
  "seq": 42,
  "server": "edge-1",
  "type": "input.switched",
  "time": "2026-12-08T10:00:00.123456789Z",
  "stream": "cam1",
  "data": {"from": 0, "to": 1, "url": "rtsp://camera.example.net/main", "reason": "failover"}
}
```

| Field | Type | Value |
|---|---|---|
| `version` | integer | `1`. Within a version, fields and events are only added, so ignore the fields you do not know. |
| `id` | string | The boot ID of the process, a `-` and `seq`. The boot ID is 16 hexadecimal digits, new at every start, so an `id` is unique across restarts. |
| `seq` | integer | The order of the events of one process, from 1. It starts again at 1 after a restart. |
| `server` | string | The host name of the server. It is left out when the server cannot read its host name. |
| `type` | string | The event's type, from the [table of events](#events). |
| `time` | string | When the event was published: UTC, as RFC 3339 with up to 9 fractional digits. Trailing zeros are left out, so the number of digits varies. |
| `stream` | string | The name of the stream the event belongs to. It is left out for an event of the server as a whole. |
| `data` | object | The event's own fields. It is always an object, and `{}` for an event without data. |

Every target receives its events in `seq` order.
A gap in `seq` proves a drop only on a target that receives every event: one whose `events` filter is `["*", "session.*"]` and that has no `streams` or `except_streams` list.
On any other target, a gap may be an event that the target does not receive.

Three kinds of value appear in the data of several events:

- An `error` is a text for people, the one the status shows. It is not part of the contract. It holds at most 1024 bytes, plus a `…` when it was cut.
- An `error` never holds a host path. It names the config file by its role, the TLS files by their keys, and the transcoder by its key, `server.transcoder.binary`.
- A `url`, and the `target` of a push event, is a URL as the stream's status shows it, with its secrets masked as `xxxxx`.

## Events

The `session.*` events are opt-in: a target receives them only when its `events` filter names them.

| Type | Has `stream` | Data | When |
|---|---|---|---|
| `server.started` | No | `version` | The server started. It is the first event of a process, before the `stream.started` of any stream. |
| `server.stopping` | No | | The stop of the server began. |
| `config.applied` | No | `source`, `etag`, `restart_required` | The config text in force changed, by the API or by a reload. It follows the `stream.created`, `stream.updated` and `stream.deleted` of that edit. |
| `config.reload_failed` | No | `error` | A reload of the config file failed. |
| `tls.reloaded` | No | `not_after`, `names` | The server took a new TLS certificate, at its 30 s check of the files or at a reload. |
| `tls.reload_failed` | No | `error` | Reading the TLS certificate failed. It is published once for each distinct error. |
| `stream.created` | Yes | `disabled`, `runtime`, `template` | An edit created a stream, or a publisher created a runtime stream. |
| `stream.updated` | Yes | `applied` | An edit changed a stream. |
| `stream.deleted` | Yes | `runtime`, `reason` | An edit deleted a stream, or a runtime stream ended. |
| `stream.started` | Yes | | The stream started to run, after any earlier stream of its name stopped. |
| `stream.stopped` | Yes | | The stream stopped running: it was deleted or disabled, or the server is stopping. It comes only after a `stream.started`. |
| `stream.failed` | Yes | `error`, `restarts`, `retry_in_ms` | The stream's pipeline failed, or could not be built. The server builds it again after `retry_in_ms`. |
| `stream.restarted` | Yes | `reason` | An editor restarted the stream: its pipeline ends, and the server builds it again from the same config at once. |
| `input.active` | Yes | `input`, `url` | An input became the active one, other than by a switch. |
| `input.switched` | Yes | `from`, `to`, `url`, `reason` | The stream switched to another input: exactly when the status counts a switch. |
| `input.failed` | Yes | `input`, `url`, `error`, `active` | An input failed, for any reason but reaching its end. |
| `transcoder.started` | Yes | `child`, `pid`, `spawns` | A transcoder or thumbnailer process started. |
| `transcoder.exited` | Yes | `child`, `pid`, `error` | A transcoder or thumbnailer process exited with an error. |
| `push.connected` | Yes | `push`, `target` | The target of an RTMP push accepted the publish. |
| `push.failed` | Yes | `push`, `target`, `error` | An RTMP push failed. The server tries it again after a backoff. |
| `session.started` | Yes | `id`, `direction`, `served`, `output`, `remote`, `country`, `secure`, `transport`, `srtp`, `inferred`, `timeshift`, `authorized`, `token_id`, `token_expires_at`, `started_at` | A play or publish session began. Opt-in. |
| `session.ended` | Yes | `id`, `direction`, `served`, `output`, `remote`, `country`, `secure`, `transport`, `srtp`, `inferred`, `timeshift`, `authorized`, `token_id`, `token_expires_at`, `started_at`, `reason`, `bytes`, `duration_ms` | A play or publish session ended. Opt-in. |
| `session.refused` | Yes | `served`, `output`, `remote`, `country`, `timeshift`, `reason`, `policy` | A play request was refused. Opt-in. |
| `recording.started` | Yes | | The recording of the stream began a session: the stream started recording, or a new build of it did. |
| `recording.stopped` | Yes | `reason` | The recording of the stream ended a session. |
| `recording.dropped` | Yes | `reason` | The recording dropped a segment. It is published once for each run of drops, at the first one. |
| `webhook.test` | No | `target` | [`POST /api/v1/webhooks/{name}/test`](api.md#post-api-v1-webhooks-name-test) was called. Only that target receives it. |

## Data fields

### Server and config events

| Event | Field | Type | Value |
|---|---|---|---|
| `server.started` | `version` | string | The version of the server. |
| `config.applied` | `source` | string | `api` for a write through the API, `file` for a reload. |
| `config.applied` | `etag` | string | The ETag of the config text now in force, as the `ETag` header of `GET /api/v1/config` carries it. |
| `config.applied` | `restart_required` | list of strings | The config keys whose change takes effect only at the next start. It is `[]` when there is none. |
| `config.reload_failed` | `error` | string | Why the reload failed. |
| `tls.reloaded` | `not_after` | string | When the new certificate expires, as RFC 3339. |
| `tls.reloaded` | `names` | list of strings | The DNS names of the new certificate. |
| `tls.reload_failed` | `error` | string | Why the read failed. |

An apply that leaves the config text as it was publishes no `config.applied`.
An edit of a template is no event of its own: `config.applied` covers it, and each stream that the edit reaches has its `stream.updated`.

### Stream events

| Event | Field | Type | Value |
|---|---|---|---|
| `stream.created` | `disabled` | boolean | Whether the stream is disabled. |
| `stream.created` | `runtime` | boolean | `true` for a runtime stream. Left out otherwise. |
| `stream.created` | `template` | string | The template that the runtime stream was made from. Left out otherwise. |
| `stream.updated` | `applied` | string | How the edit was applied: `metadata`, `outputs`, `live`, `rebuild`, `stopped` or `started`. |
| `stream.deleted` | `runtime` | boolean | `true` for a runtime stream. Left out otherwise. |
| `stream.deleted` | `reason` | string | Why the runtime stream ended: `idle`, `replaced`, `template_removed` or `limit`. Left out otherwise. |
| `stream.failed` | `error` | string | Why the pipeline failed. |
| `stream.failed` | `restarts` | integer | How many times the server has rebuilt the stream after a failure, as the stream's status counts them. |
| `stream.failed` | `retry_in_ms` | integer | How long the server waits before it builds the pipeline again, in milliseconds. |
| `stream.restarted` | `reason` | string | Why the stream restarted: always `operator`, a call of [`POST /api/v1/streams/{name}/restart`](api.md#post-api-v1-streams-name-restart). |

The first three values of `applied` are the three ways an edit reaches a running stream, which [Configuration](../concepts/configuration.md#how-an-edit-reaches-a-stream) explains.
`stopped` means that the stream is disabled now, also when it already was. `stream.stopped` follows it only when the stream ran.
`started` means that the stream runs now: it was enabled, or what blocked it is gone.

The order of the stream events:

- At start, the streams of the config file get `stream.started` and no `stream.created`: they were loaded, not created.
- For one stream, an add, an edit and a delete give `stream.created`, `stream.started`, `stream.updated`, `stream.deleted` and `stream.stopped`, in that order.
- `stream.started` is not ordered against `stream.deleted`. A stream that is deleted right after its creation can show `stream.started` and `stream.stopped` after its `stream.deleted`.
- A runtime stream gives `stream.created` when a publisher makes it, and then `stream.started`. When it ends, its `stream.deleted` comes before its `stream.stopped`.
- When a stream of the config takes the name of a runtime stream, the runtime stream's `stream.deleted`, with the reason `replaced`, comes before the new stream's `stream.created`.
- A shutdown gives every stream, a runtime stream too, `stream.stopped` and no `stream.deleted`.
- A restart by an editor gives `stream.restarted`, and neither `stream.stopped` nor `stream.started`. A disabled stream has none. A stream that the server left stopped, and that the call starts, gives `stream.started` and no `stream.restarted`.

### Input events

| Event | Field | Type | Value |
|---|---|---|---|
| `input.active` | `input` | integer | The index of the input in the stream's `inputs`, from 0. |
| `input.active` | `url` | string | The URL of that input. |
| `input.switched` | `from` | integer | The index of the input that was active. It is `-1` when an edit removed that input. |
| `input.switched` | `to` | integer | The index of the input that is active now. |
| `input.switched` | `url` | string | The URL of the input that is active now. |
| `input.switched` | `reason` | string | Why the stream switched: `failover` (the active input failed and another took over), `failback` (an input above the active one read long enough and took over), `manual` (an editor activated the input: [`POST /api/v1/streams/{name}/inputs/{index}/activate`](api.md#post-api-v1-streams-name-inputs-index-activate)), or `edit` (an edit removed the active input). |
| `input.failed` | `input` | integer | The index of the input that failed. |
| `input.failed` | `url` | string | The URL of that input. |
| `input.failed` | `error` | string | Why the input failed. |
| `input.failed` | `active` | boolean | Whether it was the active input. |

An input that loops publishes `input.active` once, not at each pass.
An input that ends and is opened again publishes nothing: neither its end nor its reopening is an event.

### Transcoder and push events

| Event | Field | Type | Value |
|---|---|---|---|
| `transcoder.started` | `child` | string | `transcoder` or `thumbnailer`. |
| `transcoder.started` | `pid` | integer | The process ID of the child. |
| `transcoder.started` | `spawns` | integer | How many times this child has started. A value above 1 is a respawn. |
| `transcoder.exited` | `child` | string | `transcoder` or `thumbnailer`. |
| `transcoder.exited` | `pid` | integer | The process ID of the child. It is `0` when the child failed to start. |
| `transcoder.exited` | `error` | string | Why the child exited. |
| `push.connected` | `push` | string | The ID of the push, as the stream's status shows it. |
| `push.connected` | `target` | string | The URL that the stream is pushed to. |
| `push.failed` | `push` | string | The ID of the push. |
| `push.failed` | `target` | string | The URL that the stream is pushed to. |
| `push.failed` | `error` | string | Why the push failed. |

`spawns` counts within one build of the stream. It starts again at 1 when the stream is rebuilt.
The ID of a push changes when the server restarts.
`push.connected` comes again each time the push publishes again, after a failure or when the codecs of the source change.

### Session events

`session.started`, `session.ended` and `session.refused` are opt-in.
A target receives them only when its `events` filter names one of them, or `session.*`.
The filter `*`, and a target without an `events` filter, leave them out, because any viewer can cause them.
`["*", "session.*"]` is every event.

`session.ended` carries every field of `session.started`, and three more.

| Field | Type | Value |
|---|---|---|
| `id` | string | The ID of the session, as [`GET /api/v1/sessions`](api.md#get-api-v1-sessions) lists it. |
| `direction` | string | `play` or `publish`. |
| `served` | string | The name that is played or published. Each rendition is served under its own name, and the envelope's `stream` is the stream's. |
| `output` | string | The output that is played: `hls`, `dash`, `httpts`, `rtmp`, `rtsp` or `srt`. For a publish session, the protocol the publisher came on: `rtmp`, `rtsp` or `srt`. |
| `remote` | string | The address and port of the client. It is the address alone for an HLS or DASH session, and for an address taken from `X-Forwarded-For`. |
| `country` | string | The country of that address when the session started, as an ISO 3166-1 alpha-2 code. Left out without [`sessions.geoip_db`](config.md#sessions.geoip_db), and for an address that it does not know. |
| `secure` | boolean | Whether the connection is encrypted: by TLS, or for SRT by a passphrase. |
| `transport` | string | `tcp` or `udp`, for a session that plays over RTSP. Left out otherwise. |
| `srtp` | boolean | `true` for a session that plays over RTSP with its media under SRTP. Left out otherwise. |
| `inferred` | boolean | `true` for an HLS or DASH session, which the server infers from a viewer's requests. Left out otherwise. |
| `timeshift` | boolean | `true` for a session that plays a recording, on a `/dvr/` path. Left out otherwise. |
| `authorized` | boolean | Whether the session came with a token that verified: a server play token, or a token of the stream's playback policy. |
| `token_id` | string | The ID of a server token, never the token. Left out without one, and for a policy token, which has no ID. |
| `token_expires_at` | string | When that token expires, as RFC 3339. Left out without one. |
| `started_at` | string | When the session began, as RFC 3339. |
| `reason` | string | `session.ended` only: why the session ended. |
| `bytes` | integer | `session.ended` only: the bytes sent to the player, or received from the publisher. |
| `duration_ms` | integer | `session.ended` only: how long the session lasted, in milliseconds. |

One `session.started`, as a target receives it:

```json
{
  "version": 1,
  "id": "6f1c2a9e04b3d7a1-57",
  "seq": 57,
  "server": "edge-1",
  "type": "session.started",
  "time": "2026-12-08T10:00:00.5Z",
  "stream": "cam1",
  "data": {
    "id": "<id>",
    "direction": "play",
    "served": "cam1",
    "output": "rtsp",
    "remote": "192.0.2.10:51234",
    "secure": false,
    "transport": "tcp",
    "authorized": true,
    "token_id": "viewer-7",
    "token_expires_at": "2026-12-08T14:00:00Z",
    "started_at": "2026-12-08T10:00:00.5Z"
  }
}
```

The `reason` of a `session.ended` is one of these:

- `kicked`, `token_expired`, `auth`, `policy`, `listener_closed` or `idle`, when the server ended the session. `listener_closed` is a connection session, a player's or a publisher's, whose listener an edit of the config closed or replaced: the viewer is not held, and may come back on the new address at once. `policy` is a connection session (HTTP-TS, RTMP, RTSP or SRT) that the stream's playback policy no longer admits after a change: its IP or country rules, or `require_token` turned on for a session without a token. `auth` also ends a session on a policy token when the policy's `token_secret` changes, and one on a server token when `sessions.token_secret` changes and the policy has `require_token`.
- `shutdown`, for a session that was still open when the server stopped.
- The output's own reason, such as `left`, `teardown` or `hub_closed`, and `closed` when the output gave none.

The server limits the events of HLS, DASH and HTTP-TS sessions together to 50 sessions a second, with a burst of 200.
A session over the limit gets neither event, though the API lists it and the metrics count it as any other session.
The metric `openstreamer_sessions_events_suppressed_total` counts those sessions.
Sessions of RTMP, RTSP and SRT, and publish sessions, are not limited.

`session.refused` is published for each play request that the server refuses, on any output.
It has a rate limit of its own, with the same rate and burst, so a flood of refusals never leaves out a `session.started` or `session.ended`.
The metric `openstreamer_sessions_refused_events_suppressed_total` counts the refusals that it left out.
Nothing about a refusal is logged.

| Event | Field | Type | Value |
|---|---|---|---|
| `session.refused` | `served` | string | The name that was asked for. The envelope's `stream` is the stream's. |
| `session.refused` | `output` | string | `hls`, `dash`, `httpts`, `rtmp`, `rtsp` or `srt`. A refused segment that HLS and DASH both serve counts as `hls`, or as the output that the viewer is held on. |
| `session.refused` | `remote` | string | The IP address of the client, without a port. |
| `session.refused` | `country` | string | The country of that address, as in `session.started`. |
| `session.refused` | `timeshift` | boolean | `true` for a request of a recording, on a `/dvr/` path. Left out otherwise. |
| `session.refused` | `reason` | string | Why: `missing`, `invalid`, `expired` or `held` (the token check and the kick hold), or the playback policy's `ip_denied`, `ip_not_allowed`, `country_denied`, `country_not_allowed`, `user_agent_denied`, `user_agent_not_allowed`, `domain_not_allowed`, `geoip_unavailable` or `unknown_policy`, or a player limit's `address_limit`, `stream_limit` or `server_limit`. |
| `session.refused` | `policy` | string | The stream's playback policy, or `""` when it has none. |

The event holds nothing of the token, the User-Agent or the Referer.

A `session.ended` never comes before the `session.started` of its session.
A restart forgets every session, and a player that comes back starts a new one.
[List and kick sessions](../how-to/list-and-kick-sessions.md) covers the sessions themselves.

### Recording events

| Event | Field | Type | Value |
|---|---|---|---|
| `recording.stopped` | `reason` | string | Why the session of the recording ended: `dvr_off`, `stream_restarted`, `stream_stopped` or `server_stopped`. |
| `recording.dropped` | `reason` | string | Why the segment was dropped: `queue` or `write`. |

At a shutdown, the reason of `recording.stopped` is `server_stopped`.
The cause of a `write` drop is the `last_error` that [`GET /api/v1/streams/{name}/dvr`](api.md#get-api-v1-streams-name-dvr) shows.

### The test event

| Event | Field | Type | Value |
|---|---|---|---|
| `webhook.test` | `target` | string | The name of the target that the event was sent to. |

`webhook.test` is outside the order of the other events: its `seq` is `0`.
Its `id` is the boot ID, `-t` and a count of the test events of the process.
It goes to the named target alone, whatever the filters of that target, and not to the live event feed.

### What is no event

- Per-frame facts, such as losses, drops and timestamp breaks. The [metrics](metrics.md) count them.
- The end of an input, and its reopening.
- A publish that the server refuses. A refused play request is one, `session.refused`, for a target that asks for it.
- A segment that a recording writes, and a chunk that it deletes.

## Event filters

A target filters by event and by stream, and an event must pass every key that the target has.
A target has `streams` or `except_streams`, never both.

| Key | An event passes when |
|---|---|
| [`events`](config.md#webhooks.targets.events) | One entry matches its type. An entry is a type, such as `input.switched`, a family, such as `stream.*`, or `*`. |
| [`streams`](config.md#webhooks.targets.streams) | The list names its stream. An event of the server as a whole, which has no stream, always passes. |
| [`except_streams`](config.md#webhooks.targets.except_streams) | The list does not name its stream. An event of the server as a whole always passes. |

`*` matches every event but the opt-in `session.*` family.
A target without `events` is filtered as `*`, and a target without `streams` and `except_streams` gets the events of every stream.
To leave out the events of the server as a whole, use `events`.

## Delivery

### HTTP targets

An HTTP target gets a `POST` whose body is a JSON array of 1 to `batch_max` events.
An event that finds the queue empty waits up to `batch_wait_ms` for others to join its request.
The request carries these headers:

| Header | Value |
|---|---|
| `Content-Type` | `application/json` |
| `User-Agent` | `openstreamer/` and the version of the server. |
| The target's `headers` | As the config gives them. |
| `X-OpenStreamer-Timestamp` | The Unix time of the attempt, in seconds. Sent only with a `secret`. |
| `X-OpenStreamer-Signature` | `sha256=` and a hexadecimal HMAC-SHA256. Sent only with a `secret`. |

The HMAC is computed with the target's `secret` as its key, over the timestamp, a `.` and the body.
Every attempt is signed afresh, a retry included.

The server follows no redirect, not even from `http` to `https` on the same host: a redirect would carry the headers and the signature to another place.
It takes its proxy from the environment variables `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`.
It sends no client certificate.
A target may use a loopback or a private address.
A target may point at this server too: `X-Requested-By` is a reserved header name, so its requests never pass the check that every write to the API needs.

`timeout_sec` bounds each attempt as a whole: the connection, the TLS handshake, the request, the response headers and the body.
The server reads at most 64 KiB of the response body, and discards it.

### Answers and retries

| Answer | What the server does |
|---|---|
| A 2xx status | The batch is delivered. |
| 400, 413, 415 or 422 | The batch is rejected: the server drops it at once and counts a failed attempt. |
| Any other status, a timeout or a connection error | The server tries the batch again after a backoff. |

- The backoff starts at 1 s and doubles up to 60 s. It goes back to 1 s only after a success, or after an edit of the target.
- The server does not honour `Retry-After`, and the backoff has no setting.
- A 3xx status is retried too, with a `last_error` such as `redirect not followed (status 301)`. Fix the URL.
- 401, 403 and 404 are retried, because a receiver that is being deployed again answers them for a while.
- A batch gets at most `max_attempts` attempts. When the last one fails, the server drops the batch and tries the next one after the backoff.
- With the defaults, a receiver that is down loses its first batch after about 14 minutes of backoff, plus the timeouts.
- A batch that is retried keeps its events and never grows. An edit that lowers `batch_max` shrinks the retry, and the events it leaves out start again with no attempt.
- The attempts belong to the batch, not to the settings. After an edit of the target, the next attempt counts on from where the batch was.
- A batch that has already failed a new, lower `max_attempts` is dropped without another attempt.

A file target follows the same loop: a write that fails is tried again after the backoff, up to `max_attempts` times.

### The queue

Each enabled target has one queue of at most `queue` events, in memory.
When the queue is full, the server drops the oldest events that are not in flight, so a receiver that comes back gets the latest state.
When every queued event is in flight, the new event is dropped.

The server gives an event up only in these cases, and counts each by its reason:

| Reason | Case |
|---|---|
| `overflow` | The queue was full. |
| `rejected` | The receiver rejected the batch. |
| `attempts` | The batch failed its last attempt. |
| `removed` | The target was removed from the config, or disabled. |
| `shutdown` | The server stopped with the event still queued. |

### The guarantee

While the server runs, delivery is at least once for every event that stays in its queue.
A request whose answer was lost is sent again, so deduplicate by `id`.

Across a restart, delivery is at most once.
The queues are in memory, so the server loses what is queued at a crash, and what is left when the time of the stop runs out.
A file target is the durable local journal for whoever needs one.

The server has a queue of its own, of 4096 events, between a publisher and the targets.
An event that finds it full is dropped before any target sees it, and counted in `openstreamer_events_dropped_total`.

### The stop

1. The server publishes `server.stopping`. From then on it makes no runtime stream, and refuses a publish that would make one.
2. It stops the API and the streams. Each stream that ran gives its `stream.stopped`.
3. The stop of the streams ends most connection sessions with the reason of their output, such as `hub_closed`. The server then ends every session that is still open, every HLS and DASH session among them, with `shutdown`.
4. It gives the targets 2 s, together, to send what they hold.
5. It counts what is left as dropped, with the reason `shutdown`.

A receiver that hangs holds the stop for 2 s longer at most.

The `session.ended` events of a stop share the server's own queue of 4096 events with nothing but each other.
Past what that queue takes, they are dropped and counted in `openstreamer_events_dropped_total`.

## File targets

A file target appends each event as one JSON line, a batch at a time.
A batch holds up to 1000 events and costs one open, one write and one close.

It writes only inside the `webhooks.file_root` that the server started with:

- The server checks the path as written, and then does every file operation through that root. It refuses `..`, and a symbolic link inside the root that points out of it.
- It writes only a regular file. A FIFO, a device or a directory at the path fails the delivery, and the open never blocks.
- It never writes the config file, the temporary files of a config write, or the TLS files. After the open it compares the file with them by identity, so it refuses a hard link or a symbolic link to one of them too.
- It does not detect a hard link to an asset or to a file of a VOD mount. The config check only keeps the root apart from those directories: [`webhooks.file_root`](config.md#webhooks.file_root) has the rule.
- It creates the missing directories under the root with mode 0750, and the file with mode 0640, both less the umask.
- It does not create the root itself. While the root is missing, each delivery fails with a `last_error` that says `the file_root cannot be opened`.
- It ends a last line that was cut, by a full disk or a crash, before the next batch, which it writes whole. Lines before the cut may then appear twice.
- It does not sync the file to disk, so a crash of the host loses what the kernel had not written.

The server rotates the file before a write that would take it past `max_bytes`.
It removes the oldest rotated file, moves each other rotated file up by one, and renames the file to its own name with `.1` added.
It keeps `keep` rotated files, numbered from `.1`, the newest.
A batch larger than `max_bytes` is written whole into the new file.

The server opens the file again for every batch.
So another tool, such as logrotate, may move the file away instead, with no signal: the next batch makes a new file.
Give `max_bytes` a value that the file never reaches then, since both use the same names for the rotated files.

Use one file for each target, written by one server.
Two writers of one file can leave an empty line between two events, though no line is cut or mixed with another.
The config check compares the paths as written, so a symbolic link to a directory inside the root can make two targets write one file.

The status, the logs and every error show a file target by its path inside the root, such as `events.jsonl`, and never by a host path.
A target outside the root in force is shown by its file name alone.

### A changed root

A change of `webhooks.file_root` is written with the config, listed in `restart_required`, and takes effect at the next start.
Until then, a file target outside the root in force fails each delivery with this `last_error`:

```text
webhook: file: outside the root in force (webhooks.file_root takes effect at restart)
```

The server does not keep that target's events until the restart: it tries each batch `max_attempts` times and then drops it.
So restart soon after a change of the root, or raise the `max_attempts` of the target in the same edit.

## Target status

[`GET /api/v1/webhooks`](api.md#get-api-v1-webhooks) answers the state of every target, and the counters of the events.
Its `targets` are in config order, with the disabled ones included.

| Field | Type | Value |
|---|---|---|
| `targets.name` | string | The name of the target. |
| `targets.kind` | string | `http` or `file`. |
| `targets.target` | string | For an HTTP target, the scheme, host and port of its URL, never the path or the query. For a file target, its path inside the root. |
| `targets.disabled` | boolean | Whether the target is disabled. A disabled target has zero counts. |
| `targets.queued` | integer | The events in the queue, the batch in flight included. |
| `targets.delivered` | integer | The events delivered. |
| `targets.failures` | integer | The attempts that failed. |
| `targets.dropped` | integer | The events given up, for every reason together. |
| `targets.last_error` | string | The text of the latest failed attempt. Left out before the first failure. |
| `targets.last_error_at` | string | When that attempt failed, as RFC 3339. Left out before the first failure. |
| `targets.last_delivered_at` | string | When the latest batch was delivered, as RFC 3339. Left out before the first delivery. |
| `events.published` | integer | The events published since the server started, test events included. |
| `events.dropped` | integer | The events dropped before any target saw them. |

The counts of a target belong to its name, so an edit of the target keeps them.
They start again at zero after a restart, and when the target is removed or disabled and then comes back.
A `last_error` holds neither the URL of the target, nor a header value, a response body or the secret.

The [metrics](metrics.md) carry the same counts, with the failed attempts and the dropped events split by reason.

## v1 event names

The server uses its own names only. It keeps no v1 name as an alias.

| v1 name | Now |
|---|---|
| `stream.created`, `stream.updated`, `stream.started`, `stream.stopped`, `stream.deleted` | Kept, with the meanings of the [table of events](#events). |
| `input.connected` | Renamed `input.active`. |
| `input.failover` | Renamed `input.switched`. |
| `input.failed` | Kept. It is published for every failure but the end of an input, with `active`. |
| `input.reconnecting`, `input.degraded`, `input.recovered` | Dropped: the server has no fact behind them. `input.failed` and `input.switched` carry what they said. |
| `transcoder.started` | Kept. |
| `transcoder.error` | Renamed `transcoder.exited`. |
| `transcoder.stopped` | Dropped: a transcoder stops with its stream, which gives `stream.stopped`. |
| `push.active` | Renamed `push.connected`. |
| `push.started`, `push.reconnecting` | Dropped: `push.failed` comes before each retry. |
| `push.failed` | Kept. It is published before each retry, not only at a final failure. |
| `config.changed` | Renamed `config.applied`. |
| `recording.started`, `recording.stopped` | Kept, with the meanings of the table of events. `recording.stopped` says why. |
| `recording.failed` | Replaced by `recording.dropped`, and by the `last_error` of `GET /api/v1/streams/{name}/dvr`. |
| `segment.written`, `dvr.segment_pruned` | Dropped: a written segment and a deleted chunk publish nothing. |
| `session.opened`, `session.closed` | Renamed `session.started` and `session.ended`, which are opt-in. |
| `watermark.asset_created`, `watermark.asset_deleted` | Dropped: the assets API has no events. |
| `hook.created`, `hook.updated`, `hook.deleted` | Dropped: targets are config, and `config.applied` covers their edits. |
| `stream.runtime_created`, `stream.runtime_expired` | Renamed `stream.created` and `stream.deleted`, with `runtime` set to `true`. The expiry has the reason `idle`. |
| `template.created`, `template.updated`, `template.deleted` | Dropped: templates are config, and `config.applied` covers their edits. |
| `policy.created`, `policy.updated`, `policy.deleted` | Dropped: policies are config, and `config.applied` covers their edits. |
