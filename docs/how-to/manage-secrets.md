---
title: Manage secrets
description: Keep the config's secrets write-only and out of sight.
type: how-to
audience: [operators]
---

The server keeps every secret in one place, the config file, in clear, because it must use them.
Nothing shows a stored secret again: no API response, log line, metric or error holds one, for any role.
Where a secret is stored, a response shows the mask `xxxxx`.

This guide protects the file, writes and replaces secrets, and edits a config around the secrets it holds.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml` and the service user of [Run as a service](run-as-a-service.md).
- A user with the editor role, and `curl`.
- `openssl`, to make random secrets.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Know which values are secret

| Secret | Config key |
|---|---|
| The credentials inside an input's URL | [`streams.inputs.url`](../reference/config.md#streams.inputs.url) |
| The values of an input's headers | [`streams.inputs.headers`](../reference/config.md#streams.inputs.headers) |
| The stream key and the credentials inside a push URL | [`streams.outputs.push.url`](../reference/config.md#streams.outputs.push.url) |
| The passphrase of a stream's SRT output | [`streams.outputs.srt_passphrase`](../reference/config.md#streams.outputs.srt_passphrase) |
| The key that signs play and publish tokens | [`sessions.token_secret`](../reference/config.md#sessions.token_secret) |
| The key that signs a playback policy's tokens | [`policies.token_secret`](../reference/config.md#policies.token_secret) |
| The hashes of the users' passwords | [`users.password`](../reference/config.md#users.password) |
| A webhook target's signing key, its header values and the credentials inside its URL | [`webhooks.targets.secret`](../reference/config.md#webhooks.targets.secret), [`webhooks.targets.headers`](../reference/config.md#webhooks.targets.headers), [`webhooks.targets.url`](../reference/config.md#webhooks.targets.url) |

A template holds the same keys as a stream, and its secrets are kept the same way.

Two values are close to these, and are handled another way:

- **Tokens.** A play or publish token is not stored. The route that mints it shows it once, in its answer.
- **The TLS private key.** It is a file of its own, named by `server.tls.key_file`. No route serves it.

### Protect the file

Whoever can read the config file reads every secret in it. Keep the file with the user that runs the server, and closed to everyone else:

```sh
chown openstreamer:openstreamer /etc/openstreamer/openstreamer.yaml
chmod 600 /etc/openstreamer/openstreamer.yaml
```

On Unix the server refuses a config file on which its group or others have any permission, at start and at every reload.
When the server writes the file itself, after an edit through the API, it writes it with mode 0600.

A copy of the file holds the same secrets. Protect a backup as you protect the file.

### Make a secret

A secret that you choose yourself, such as the token secret or a webhook's signing key, is best made at random:

```sh
openssl rand -hex 32
```

The command prints 64 hexadecimal digits.
An SRT passphrase holds at most 79 characters, so `openssl rand -hex 16` makes one of 32.

### Write a secret

Write the value into the config file, in clear:

```yaml fragment
sessions:
  token_secret: <token-secret>
```

Then apply the file, as [Reload the config](reload-the-config.md) shows.

An editor can write the same value through the API, in a stream's document or in the whole config. The server stores it in the file, in clear, and never shows it again.

The server refuses a `sessions.token_secret` that starts with `replace-with`, as the value in the example config does.
It also refuses the secret placeholders of this site, such as `<token-secret>`, where their secret belongs. The one exception is a header's value, which may be any text.
So a config that was copied and not filled in does not run with a secret that anyone can read.

### Read a config without its secrets

Read a stream:

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/streams/demo
```

Every secret is masked:

```json
{
  "name": "demo",
  "inputs": [
    {"url": "rtsp://<user>:xxxxx@camera.example.net/stream1"},
    {"url": "https://origin.example.net/live.m3u8", "headers": {"X-Origin-Key": "xxxxx"}}
  ],
  "outputs": {
    "hls": true,
    "push": [{"url": "rtmp://relay.example.net/live/dexxxxx"}]
  }
}
```

The server writes the URL's own user name where this example has `<user>`.

| Where | What the response shows |
|---|---|
| The password of a URL's user information | `xxxxx`. The user name is shown. |
| The value of a query pair with a secret name, such as `token` or `passphrase` | `xxxxx` |
| The stream key of an RTMP URL | Its first two characters, then `xxxxx`. |
| A URL that the server cannot read, in a stream's title, description or tags | `xxxxx` for the URL and what may belong to it. The rest of the text is shown. |
| A header value | `xxxxx`. The header's name is shown. |
| A value under `secret`, `token_secret` or `srt_passphrase` | `xxxxx` |
| A user's `password`, in the config text | `xxxxx`. No answer shows the hash. |

The same masks apply in the status of a stream and in the log.
`GET /api/v1/config` returns the whole file with those masks, comments included.

Two limits of the masking matter when you write a config:

- **A URL is masked by the names of its parts.** A credential that a URL carries under a name the server does not know, such as a query pair named `p`, is shown as written. Carry a credential in the URL's user information, or in a header of an `http` or `https` input.
- **A comment is free text.** The server masks a URL or a password hash in a comment, and a comment that looks like one of the secret keys. It does not promise to find a secret in any other comment. Do not keep a secret in a comment.

Outside the config text, a webhook's URL is shown as its scheme, host and port alone, because many receivers take a secret in the URL's path.

### Edit a config around its secrets

A write that sends `xxxxx` back keeps the stored secret.
So read a document, change what you need, and write it back: the client never holds a secret. [Use the API](use-the-api.md#write-a-document-back-with-its-secrets-masked) shows the requests.

A mask stands only for the secret it was shown for:

| A mask in | Keeps the stored secret while |
|---|---|
| A URL of a stream | The rest of the URL is the same, in the same stream. |
| The URL of a push target | The rest of the URL is the same, in the same stream. A target that is `disabled` keeps its key too. |
| A URL in a `title`, a `description` or a tag | The rest of the text is the same, in the same stream. When two tags are shown alike and you remove one, type the other again. |
| A header value of an input | The input's URL is the same. |
| A webhook target's `secret` | The target keeps its name, and its URL keeps its scheme, host and port. |
| A header value of a webhook target | The target's URL is the same text. |
| `sessions.token_secret` | A token secret is stored. |
| A policy's `token_secret` | The policy keeps its `code`. |
| A user's `password` | The user keeps its name. Its place in the list, its role and its streams may change. |

When a mask has nothing to stand for, the write is refused with 422, and the message names the field. Send the real value instead.
That keeps an editor, who is never shown a secret, from pointing a stored secret at a host of their own.

Two push targets with the same host and app are shown alike when their keys start with the same two characters. The server then tells the masks apart by what stands beside them:

- An entry whose `name` is the one of a stored target keeps that target's key. The order, `disabled` and the other entries may change. A name that two such targets share tells the server nothing.
- The entries without such a name keep the keys in the order of the stored list, when none was added or removed.
- A write that switches one of those entries on and another off is refused with 422: the server cannot tell targets that moved from targets that were switched.
- The same holds for entries with a name, when one of the two has also left its place: the names may have moved instead, and the push would go to the target that was off. With every entry in its place, the write is accepted.

So give such targets a `name`, and make each of these edits in a write of its own:

- Rename a target, or move or remove one. When one write renames and moves, the new names go to the keys in their stored order, which may be the wrong keys. An entry given the name of a target that the same write removes takes the key of that target.
- Move targets, or switch one on and another off.
- Swap two names in three writes: a name that is not used yet for the first, then the first's old name for the second, then the second's old name for the first. In one write, the server takes it for a new order of the list, so each name stays with its key, or refuses it when one of the two is off.

To make such an edit at once, type the URLs again.

Two more rules follow:

- **Leaving a secret out removes it.** A URL written without its password, or a stream written without its `srt_passphrase`, stores no secret.
- **A file written by hand holds real values.** The server refuses a mask left in such a file at a reload.

### Replace a secret

Write the new value where the old one is, in the file or through the API, and apply the config.

| Secret | What the new value does |
|---|---|
| `sessions.token_secret` | The server refuses every token signed with the old secret from the next request. Within 2 seconds it also ends the open HTTP-TS, RTMP, RTSP and SRT sessions on an old token, on every stream that asks for a token, and every publisher that connected with an old token. Mint new tokens. |
| A policy's `token_secret` | The server refuses every token signed with the policy's old secret from the next request, and ends the open HTTP-TS, RTMP, RTSP and SRT sessions on one within 2 seconds. Give the new secret to everything that mints the policy's tokens. |
| `streams.outputs.srt_passphrase` | The stream's SRT players are disconnected. They need the new passphrase to connect again. |
| An input's URL or headers | That input reconnects, and no other input does. |
| A push URL | That push reconnects, unless it is `disabled`, and the other pushes stay. |
| A webhook's `secret` or headers | The next delivery attempt uses the new value. |

To replace a secret inside a URL, type the whole URL again with the new secret.

## Check it worked

Check the mode and the owner of the file:

```sh
stat -c '%a %U' /etc/openstreamer/openstreamer.yaml
```

It prints `600 openstreamer`.

Then read the whole config as an editor, and list the lines that hold a mask:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/config | grep -n xxxxx
```

Each secret of the file is one of those lines, and no line of the answer holds a secret in clear.
The same request as a viewer gets 403: a viewer cannot read the config.

## Troubleshooting

**The server does not start, or a reload answers 409 `config_unreadable`.**
The message says that the config file must be mode 0600: the file's group or others have a permission on it. An editor that saves a new file can change the mode. Run the `chmod` command above.

**A write answers 422, and says that a field holds the redaction mask.**
The document holds `xxxxx` where the server cannot tell which secret it means.
The URL around the mask changed, the value moved to another stream or target, or a user is new or has a new name.
Type the real value. For a URL, type the whole URL with its secret. For a user, send the hash that `openstreamer hash-password` prints.

**A reload refuses the file because of a mask.**
The file was saved from an API response, and still holds `xxxxx`. A file on disk holds real values: write them in.

**A request answers 400 and says that `?secrets=1` is gone.**
No query shows a secret. Remove `secrets` from the query, and use the mask as above.

**A credential is visible in a response.**
The URL carries it under a name the server does not treat as secret. Move it into the URL's user information or into a header, and report the name.

**After an edit of the whole config through the API, a comment holds `xxxxx`.**
The comment held something the server masked, and the write stored the mask. The value that the comment held is gone from the file, which is where it should not have been.

## See also

- [Security model](../concepts/security-model.md) explains what the server protects, and from whom.
- [Configuration](../concepts/configuration.md#secrets-and-masks) explains the mask in the apply path.
- [Config file](../reference/config.md) marks each write-only key.
- [Read the logs](read-the-logs.md#know-what-the-log-never-holds) lists what the log hides.
- [Manage users](manage-users.md) hashes the users' passwords.
