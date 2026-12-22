---
title: Configuration
description: One config file, how an edit is applied, and what needs a restart.
type: concept
audience: [operators]
---

Open Streamer has one source of configuration: a YAML file.
The file holds the listeners, the users, the streams and every other setting of the server.
This page explains how the server reads that file, how an edit reaches a running stream, and when an edit is refused.
The [config file reference](../reference/config.md) lists every key.

## One file

You name the file when you start the server, with `openstreamer -config /etc/openstreamer/openstreamer.yaml`.
Every setting is a key of that file: the server has no second config file, and no flag that sets a key.

The file holds every secret in clear: stream keys, passphrases, header values and the users' password hashes.
So on Unix its mode must be 0600, and the server does not start on a file that its group or others can reach.

The server also writes the file. An edit through the API replaces it with a temporary file in the same directory and a rename.
So the user that runs the server must be able to write the file's directory, not only the file.

## Strict decoding

The server refuses a text that it does not understand in full, so that a typing mistake never passes as a setting.

- The text is one YAML document of at most 4 MiB.
- An unknown key is an error, and so is a key written twice.
- Anchors, aliases and merge keys are refused. They make one entry depend on another place in the file, which an edit of one stream cannot keep whole.
- A number is a plain decimal integer. YAML itself reads `0720` as 464 and `1.5` as 1, so the server refuses both. The few keys that take a fraction, such as `gain_db`, take a plain decimal.
- Text that looks like a number must be quoted: a stream named `007` is written `"007"`.

Every error names its place, such as `server.srt.latency_ms` or the third entry of `streams` with its line.
An error never quotes a secret.

The start is more lenient than an edit, in one way.
At start, a stream entry that fails its checks is left out and reported, so that one bad stream does not keep every other stream offline.
The same goes for a template that fails, with every stream that names it.
An error anywhere else stops the start.
After the start, every edit is checked in full, and one error refuses the whole text.

## The apply path

The config changes in three ways:

- A write of the whole file, `PUT /api/v1/config`, with the exact text you send.
- A write or a delete of one stream, `PUT` or `DELETE` on `/api/v1/streams/<name>`. The server edits that entry in the text in force.
- A reload, by `SIGHUP` or `POST /api/v1/reload`, which reads the file as it is on disk.

All three end in the same path, one at a time:

1. The server parses the whole text and checks every section.
2. It checks that no path of the config lies inside another: the VOD mounts, the assets directory, the webhook root, the DVR directory, the TLS files and the config file itself.
3. It binds the media listeners that the new text adds or changes, beside the ones in force.
4. It judges every stream of the new text against the streams that run and against the listeners the text leaves.
5. For an API write, it writes the file.
6. It changes the streams, and applies the VOD mounts, the recordings' limits, the webhook targets and the sessions section.
7. It puts the new listeners in force, closes the ones that left, and sets the log level.
8. It replaces the users, when their section changed.
9. It records which keys need a restart.

A failure in steps 1 to 5 changes nothing: no stream is touched, no listener changes and the file is not written.
Nothing is ever half applied.

When the text changed, the server publishes a `config.applied` event. A reload that fails publishes `config.reload_failed`.
[Events](../reference/events.md) lists both.

## How an edit reaches a stream

The server compares each stream of the new text with the stream that runs, and does the least that makes them equal.
The answer to an edit lists every stream with what was done to it:

| Answer | What happened |
|---|---|
| `unchanged` | The stream is the same, and it is not touched. |
| `metadata` | Only its title, its description or its tags changed. Nothing that runs reads them, so the stream is not touched. |
| `outputs` | Only its outputs changed. They are edited in place, and the outputs that did not change keep their viewers. |
| `live` | Its inputs, its watermark, its audio gain, its audio language, its live segments or its DVR changed, and maybe its outputs. The change is applied while the stream runs: no output session ends, and the transcoder is not restarted. |
| `rebuild` | Something else changed, such as the renditions, the layout or the thumbnail. The stream is torn down and built again, and its viewers reconnect. |
| `created` | The name is new. |
| `deleted` | The name is gone. |
| `stopped` | The stream changed and no longer runs, because it is now disabled. |
| `started` | The stream existed without running, and it runs now. |

`outputs`, `live` and `rebuild` are the three ways a running stream changes.
Each stream key in the [config file reference](../reference/config.md#applies-values) names the one it causes.
Some keys cause none of the three. `title`, `description` and `tags` are only stored, `disabled` stops or starts the stream, and a new `name` deletes one stream and creates another.

A `live` change of the input in use is one discontinuity for the players.
A `rebuild` keeps the publishers of a stream that reads `publish://` connected.

A stream that could not run at start stays stopped, with the reason as its `last_error`.
Every later edit and reload tries it again, even when its own entry did not change.

## Keys that need a restart

Some keys are read only when the server starts: `server.api`, the paths of `server.tls`, `server.transcoder.binary`, `server.assets_dir`, `server.log.format`, `webhooks.file_root` and `dvr.dir`.
A change of one is not refused. The server stores the new text and goes on with the value it started with.
It lists the key in `restart_required`, in the answer to the edit and in `GET /api/v1/config/status`, and it logs a warning.
The list is a comparison with the values the server started with, so a key that is changed back leaves it.

The API listener is among those keys on purpose: an edit never takes the API from the operator who makes it.

The rest of `server` is live.

- `server.log.level` changes with the edit.
- The media listeners, which are the keys of `server.http`, `server.rtmp`, `server.rtsp` and `server.srt`, open, close and move with the edit. The server judges a stream's `rtmp`, `rtsp` and `srt` outputs against the listeners the edit leaves, so one edit may add a listener and turn on its output. An address that cannot be bound refuses the edit. [Change a listener](../how-to/reload-the-config.md#change-a-listener) has the rules.
- A TLS listener and `server.rtsp.srtp` need the certificate the server started with. In a server that started without `server.tls`, they wait for a restart.
- The content of the TLS certificate files is read again every 30 s, on `SIGHUP` and on `POST /api/v1/reload`.

## When an edit is refused

An edit that the server refuses changes nothing. The status code says why:

| Status | Code | Why |
|---|---|---|
| 400 | `bad_request` | The text is not one YAML document of the expected shape. |
| 422 | `invalid_config` | The text parses and a value is wrong. The answer lists every error. |
| 422 | `invalid_spec` | A stream cannot run as written, such as an output whose listener is off. |
| 409 | `config_changed` | The file on disk differs from the text in force: a hand edit waits for a reload. Reload first. |
| 409 | `config_unreadable` | A reload found a file that it cannot read, or whose mode is no longer 0600. |
| 409 | `conflict` | A stream claims a listen address that another stream or the server holds, or reads itself through `copy://` inputs. |
| 412 | `precondition_failed` | The `If-Match` header does not hold the current `ETag`. |
| 428 | `precondition_required` | A write of the whole file has no `If-Match` header. |
| 500 | `config_write_failed` | The file could not be written, for example on a full disk. |

`config_changed` and `config_unreadable` protect the two ways of editing from each other.
The server remembers the text it last loaded or wrote.
While the file on disk is another text, it refuses every write through the API, so that neither side overwrites the other.
`GET /api/v1/config/status` shows that state as `stale`, and a reload that succeeds ends it.

A reload that fails keeps the running config. The reason stays in `last_reload_error` of the status until a reload succeeds.

## Secrets and masks

The file holds the secrets, and no response does.
Wherever a response shows a secret, it shows the mask `xxxxx`:

- the value of a write-only key, such as `sessions.token_secret`, `streams.outputs.srt_passphrase` or `users.password`, which holds a hash;
- every value under a `headers` key, while the names are shown;
- the secret parts of a URL: a password, an RTMP stream key, and the value of a query pair such as `token=`.

`GET /api/v1/config` returns the whole file with those masks, comments included.
It shows the paths of the host as they are written, because an editor needs them. That is one reason why only an editor may read it.

The mask also works on the way back.
A write that still holds `xxxxx` where a secret is stored keeps the stored secret, so you can edit a stream or the whole file without holding any secret.
A mask stands only for the secret it was shown for.
Change the host or the path of a masked URL, or move a masked value to another stream, and the server refuses the write: type the secret again.
A user's masked `password` belongs to the user's name: rename the user, and the write needs a hash.

The `ETag` of the config is a keyed tag, not a hash of the text.
It changes when the server restarts, so read the config again after a restart before you write it.

## Templates

A stream may name a template, and takes from it every unit that it leaves out. [Inheritance](../reference/inheritance.md) lists the units.

The server fills the template in when it reads a stream, not when it stores one.
The file, `GET /api/v1/streams` and a stream's `ETag` keep the stream as it is written, with its `template` key.
The stream runs as the filled-in document, which `GET /api/v1/streams/<name>/resolved` shows.

So an edit of a template is an edit of every stream that inherits from it.
The server judges each of those streams by what differs in the document it runs, and lists it in the answer as `outputs`, `live` or `rebuild`.
A stream that writes the unit the template changed is `unchanged`.
