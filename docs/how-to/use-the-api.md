---
title: Use the API
description: Call the REST API with Basic auth and ETags, and read its errors.
type: how-to
audience: [operators, developers]
---

The REST API reads and changes a running server: its streams, its config file, its assets and its sessions.
This guide calls it with `curl`. It sends credentials, makes a write conditional, writes a document back with its secrets masked, and reads an error.
The [API reference](../reference/api.md) lists every route.

## Before you begin

- A running server. [Getting started](../getting-started/_index.md) sets one up.
- A user of the editor role in the server's config file, and its password.
- `curl`.
- The address of the API. The examples use `127.0.0.1:8081`, the default of `server.api.listen`.

> **Caution:** `server.api.listen` is plain HTTP, and Basic credentials are only base64-encoded. Reach the API from another machine through `server.api.tls_listen`, the same API over HTTPS.

## Steps

### Send credentials

Every route but `/healthz` takes the HTTP Basic credentials of a user in the config file.
Ask the server who you are:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/me
```

The answer names the user and its role. With `-u <user>` alone, `curl` asks for the password, which keeps it out of the shell's history.

The role decides which routes the user may call:

| Role | What it may call |
|---|---|
| viewer | Every route that reads, except `GET /api/v1/config` and the profiling routes. |
| editor | Every route. An editor reads, writes, ends sessions and mints tokens. |
| token | `GET /api/v1/me`, `POST /api/v1/streams/{name}/token` for a play token, and the sign-in and sign-out. Nothing else. |

A request without credentials, or with wrong ones, gets 401. A route that the role may not call gets 403.
After 5 failed logins, a client address and user name wait, and get 429 with a `Retry-After` header until the wait ends.

### Sign in once

A client that makes many requests can sign in once, and then send a sign-in token in place of the password:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/signin
```

The answer holds `token`, the sign-in token, and `expires_at` and `idle_sec`, which say when the sign-in ends.
Keep the token in a shell variable, here `SIGNIN`, and send it in the `Authorization` header:

```sh
curl -H "Authorization: Bearer $SIGNIN" http://127.0.0.1:8081/api/v1/me
```

The token has the role of its user on every route. To end the sign-in:

```sh
curl -H "Authorization: Bearer $SIGNIN" -X DELETE -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/signin
```

A sign-in token is not a play or a publish token, and never goes in a URL: the server reads it from that header alone.
A request with a token that is not valid, or that ended, gets 401: sign in again.
[Sign-ins](../concepts/security-model.md#sign-ins) lists what ends a sign-in, a restart of the server included.

### Send a write

Every `PUT`, `POST` and `DELETE` also needs an `X-Requested-By` header, with any value that is not empty. A cross-site form cannot set that header.
The server checks it before the credentials: a write without it gets 400.

Save one stream's document as `demo.json`. Here `<user>` and `<password>` are the camera's, not the API's:

```json stream
{
  "name": "demo",
  "inputs": [{"url": "rtsp://<user>:<password>@camera.example.net/stream1"}],
  "outputs": {"hls": true, "dash": true}
}
```

Create the stream, or replace it:

```sh
curl -u <user>:<password> -X PUT http://127.0.0.1:8081/api/v1/streams/demo \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/json' \
  --data-binary @demo.json
```

The server answers 201 for a new stream and 200 for a replaced one.
The answer holds the stream as stored, and `applied`, which says what the edit did, such as `created`, `unchanged` or `outputs`.
A `name` in the body must be the name in the path.

To give the stream a name for people, add a `title`, a `description` or `tags` to the document:

```json stream
{
  "name": "demo",
  "title": "Front gate",
  "tags": ["outdoor", "HD"],
  "inputs": [{"url": "rtsp://<user>:<password>@camera.example.net/stream1"}],
  "outputs": {"hls": true, "dash": true}
}
```

The answer says `metadata` when nothing else changed, and no viewer notices. `GET /api/v1/status` carries the title and the tags of every stream.

### Make a write conditional

The server sends an `ETag` header with a stream's document, and with the config text. Send that tag back in `If-Match`, and the write happens only if nothing changed since you read.

Read the stream, and keep its tag:

```sh
curl -u <user>:<password> -D headers.txt -o demo.json http://127.0.0.1:8081/api/v1/streams/demo
etag=$(sed -n 's/^[Ee][Tt]ag: *//p' headers.txt | tr -d '\r')
```

Edit `demo.json`, then write it back with the tag:

```sh
curl -u <user>:<password> -X PUT http://127.0.0.1:8081/api/v1/streams/demo \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/json' \
  -H "If-Match: $etag" --data-binary @demo.json
```

The answer carries the stream's new tag. A second write with the old tag gets 412 `precondition_failed`, and changes nothing: read the stream again, and repeat the edit.

`If-Match` follows these rules:

- It takes one tag, exactly as an `ETag` header gave it, quotes included. A list of tags and a weak tag (`W/"…"`) never match.
- On a stream, `*` matches any stream that exists. On the config, `*` never matches.
- It is optional on a stream's `PUT` and `DELETE`.
- It is required on the config's `PUT`. Without it, that write gets 428 `precondition_required`.
- The server checks it first. So a `DELETE` with `If-Match` of a stream that does not exist gets 412, not 404.
- Every tag changes when the server restarts. After a restart, read again.

### Write a document back with its secrets masked

No response shows a stored secret. In the document you read in the last step, the input holds the mask `xxxxx` where the camera's password was:

```json
{"url": "rtsp://<user>:xxxxx@camera.example.net/stream1"}
```

A write that sends `xxxxx` back keeps the stored secret. So the read, the edit and the write of the last step work as they are, and the client never holds the password.

The mask stands for the secret of the whole URL around it, in that stream.
If you change another part of a masked URL, or copy it into another stream, the write gets 422. Type the whole URL again, with its secret.

The whole config works the same way. `GET /api/v1/config` returns the file, comments included, with every secret masked, and an `ETag`:

```sh
curl -u <user>:<password> -D headers.txt -o openstreamer.yaml http://127.0.0.1:8081/api/v1/config
etag=$(sed -n 's/^[Ee][Tt]ag: *//p' headers.txt | tr -d '\r')
```

Edit `openstreamer.yaml`, then send the whole file back:

```sh
curl -u <user>:<password> -X PUT http://127.0.0.1:8081/api/v1/config \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/yaml' \
  -H "If-Match: $etag" --data-binary @openstreamer.yaml
```

The server puts the stored secret back wherever the text still holds its mask, then applies the config and writes the file.
The answer lists what the edit did to each stream, and the `server` keys that need a restart.

### Read an error

An error is a JSON document: a `code` for a program, a `message` for a person and, for some codes, a list of `errors`.
This is the answer to a write that changed the host of a masked URL:

```json
{
  "error": {
    "code": "invalid_config",
    "message": "the config is invalid",
    "errors": [
      "spec: validate: inputs[0].url: holds the redaction mask and the stored stream has no one secret it stands for; send the real value"
    ]
  }
}
```

Branch on the status and the `code`, never on the `message`. These are the codes:

| Status | Codes | Meaning |
|---|---|---|
| 400 | `bad_request` | The request is malformed: a body of the wrong shape, a write without `X-Requested-By`, or a query the route does not take. |
| 401 | `unauthorized` | The request has no credentials, or wrong ones. |
| 403 | `forbidden` | The user may not make the request: its role, or its list of streams, does not allow it. |
| 404 | `not_found` | The stream, asset, file or session does not exist. |
| 409 | `conflict`, `not_running`, `config_changed`, `config_unreadable`, `runtime_stream`, `no_token_secret`, `assets_off`, `asset_in_use`, `vod_file_in_use`, `config_invalid_entries` | The server's state stands in the way of the request. |
| 412 | `precondition_failed` | `If-Match` or `If-None-Match` does not hold. |
| 413 | `too_large` | The body is over the route's limit. |
| 415 | `unsupported_media_type` | The `Content-Type` is not the one the route takes. |
| 422 | `invalid_config`, `invalid_spec`, `invalid_asset`, `invalid_vod_file` | The server read the content and refuses it. For the first two, `errors` lists every problem. |
| 428 | `precondition_required` | The config's `PUT` has no `If-Match`. |
| 429 | `too_many_attempts` | Too many logins failed or are in progress. Wait as `Retry-After` says. |
| 500 | `internal`, `config_write_failed`, `asset_write_failed`, `vod_write_failed` | The server failed. The cause is in its log. |
| 503 | `unavailable`, `probe_failed` | The server is busy or stopping. Try again, after `Retry-After` when the answer has one. |
| 507 | `assets_full`, `vod_full` | The assets directory or the VOD mount has no room. |

A path that no route answers gets a plain-text 404 or 405, not this document.
The [API reference](../reference/api.md) says, for each route, when it answers each status.

### Handle a 409 on a write

Every write of a stream or of the config, and every reload, goes through one apply path. It judges the whole resulting config, and it changes nothing when it refuses.
These are its 409 answers:

| Code | Why | What to do |
|---|---|---|
| `config_changed` | The config file on disk differs from the config in force: someone edited it by hand. The server refuses every write until a reload. | Reload the file, then repeat the write. |
| `config_unreadable` | A reload could not read the config file, or on Unix the file's mode is not 0600. The `message` says which. | Fix the file, then reload. |
| `conflict` | The stream's listen address, or a `copy://` input that makes a cycle, conflicts with another stream or with the server. `errors` lists each conflict. | Change the stream, then repeat the write. |
| `runtime_stream` | A `DELETE` named a runtime stream, which is not in the config. | End its publisher's session with `DELETE /api/v1/sessions/{id}`. |

Reload the config file with:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

## Check it worked

Read the stream's status:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/demo/status
```

The answer is 200, and it holds the stream's `state`. While no camera answers at the example address, the state is not `running`, and `last_error` says why.

Then check that the config in force is the file on disk:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/config/status
```

`stale` is `false`, and `load_errors` is empty.

Remove the example stream when you are done:

```sh
curl -u <user>:<password> -X DELETE -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/streams/demo
```

The server answers 204.

## See also

- [API reference](../reference/api.md)
- [Reload the config](reload-the-config.md)
- [Manage users](manage-users.md)
- [Manage secrets](manage-secrets.md)
- [Enable TLS](enable-tls.md)
- [Allow another origin](allow-another-origin.md)
