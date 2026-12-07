---
title: Reload the config
description: Apply an edited config file without a restart.
type: how-to
audience: [operators]
---

The server reads its config file at start, and again only when you tell it to.
After you edit the file by hand, the server keeps running the old config until a reload.
This guide reloads the file with a signal or through the API, and then reads what the reload did.

An edit made through the API needs no reload: the server applies it and writes the file itself.

## Before you begin

- A running server, and its config file edited and saved. The examples use `/etc/openstreamer/openstreamer.yaml`.
- For the signal: a shell on the server's host, as the user that runs the server or as root.
- For the API: `curl`, and a user with the `editor` role. A user with the `viewer` role is enough to read the status.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Check the file's mode

The server refuses a config file that its group or others can reach. An editor that saves a new file can change the mode, so set it again:

```sh
chmod 600 /etc/openstreamer/openstreamer.yaml
```

### Reload with a signal

On Unix, send the server `SIGHUP`:

```sh
kill -HUP "$(pidof openstreamer)"
```

The signal has no answer. The server logs `server: config: reloaded`, or `server: config: reload failed` with the reason.
Signals that arrive during a reload are joined into one more reload, and none is lost.

### Or reload through the API

`POST /api/v1/reload` does the same, on every system, and answers with what changed:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

Every write to the API needs an `X-Requested-By` header, with any value.

The answer lists each stream with what the reload did to it, and the keys that need a restart.
It is one line of JSON, laid out here over several:

```json
{
  "streams": [
    {"name": "cam1", "applied": "live"},
    {"name": "cam2", "applied": "created"}
  ],
  "restart_required": ["server.log.level"],
  "etag": "\"…\""
}
```

[Configuration](../concepts/configuration.md#how-an-edit-reaches-a-stream) explains each value of `applied`.

Both ways also read the TLS certificate files again, when the config names a pair.

## Check it worked

Read the status of the config:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/config/status
```

```json
{
  "etag": "\"…\"",
  "loaded_at": "2026-12-08T10:00:22.418305127Z",
  "stale": false,
  "load_errors": [],
  "last_reload_at": "2026-12-08T10:00:22.418391544Z",
  "restart_required": ["server.log.level"]
}
```

The two times are the server's clock, written with the fraction of the second, in the server's time zone. `Z` stands for UTC.

The reload worked when all of these hold:

| Field | What to look for |
|---|---|
| `last_reload_at` | The time of your reload. Every reload sets it, a failed one too. |
| `loaded_at` | A fraction of a second before `last_reload_at`: the reload made your file the config in force. After a failed reload it keeps an earlier time. |
| `stale` | `false`: the file on disk is the text in force. |
| `last_reload_error` | Absent. It holds the reason while the latest reload failed. |
| `load_errors` | Empty, or the streams that cannot run, each with its reason. |
| `restart_required` | The keys of your edit that take effect only at the next start. Restart the server to apply them. |

With a `server.tls` pair in the config, the status also has a `certificate` block, which describes the certificate in force.

## Troubleshooting

**The reload answers 422 `invalid_config`, or 400 `bad_request`.**
The file is refused and the running config is kept.
The answer names every error with its place, and `last_reload_error` of the status keeps the text.
Fix the file and reload again.
Until then `stale` stays `true`, and the server refuses every write through the API.

**The reload answers 409 `config_unreadable`.**
The server cannot read the file, or the file's mode is no longer 0600. The message says which.
Set the mode as in the first step, then reload.

**A write through the API answers 409 `config_changed`.**
The file on disk is not the text in force: a hand edit waits for a reload.
Reload, then send the write again.

**The request answers 400 and says that the `X-Requested-By` header is required.**
Add `-H 'X-Requested-By: curl'` to the command.

**The edit is in the file and nothing changed.**
Look at `restart_required`. A key listed there is stored, and the server uses it from its next start.
Every key marked `restart` in the [config file reference](../reference/config.md) behaves that way.

## See also

- [Configuration](../concepts/configuration.md) explains the apply path and the answers.
- [Config file](../reference/config.md) lists every key, and how a change of it is applied.
- [Use the API](use-the-api.md) covers the requests that edit the config without a reload.
