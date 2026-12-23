---
title: Manage users
description: Add users, choose their roles and hash their passwords.
type: how-to
audience: [operators]
---

The users of the API, of the console and of `/metrics` are the entries of `users` in the config file.
Each one has a name, a role and the hash of a password.
This guide adds a user, limits the streams a user may mint tokens for, changes a password, and explains the limits on failed logins.

## Before you begin

- A running server, and a way to edit its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A shell on a machine that has the `openstreamer` binary, to hash a password.
- `curl` and `jq`, to check the result.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Choose the role

| Role | What the user may do | Use it for |
|---|---|---|
| viewer | Read the streams, their status, the thumbnails, the sessions and `/metrics`. A viewer cannot read the config file. | Dashboards and monitoring. |
| editor | Everything: read and write the streams and the config file, end sessions, mint play and publish tokens, and reach the profiling routes. | Operators. |
| token | Mint play tokens, read `GET /api/v1/me`, and sign in and out. Every other route that takes credentials answers 403. | A backend that hands play tokens to viewers, so that it never holds an editor's password. |

These rules apply to the whole list:

- It holds at most 64 users, and at least one editor. A user of the token role is not an editor.
- A name starts with a lower-case letter or a digit. It holds at most 32 of the characters `a` to `z`, `0` to `9`, `.`, `_` and `-`, and it is unique.

No role is shown a stored secret. [Manage secrets](manage-secrets.md) explains what each role sees instead.

### Hash the password

The config file holds the hash of a password, never the password.
Make the hash on a terminal:

```sh
openstreamer hash-password
```

The command asks for the password twice, without showing it, and prints one line: the hash.
It can also read the password from a file or a pipe. The password is then the whole input, without the line end that closes it:

```sh
openstreamer hash-password < password.txt
```

- A password has at least 12 bytes, and at most 1024.
- The command takes the password from its input only. It refuses any argument, so that a password never appears in the list of processes or in the shell's history.
- The hash is PBKDF2 with SHA-256, 600000 iterations and a random salt. Two hashes of one password differ.

### Add the user

Add an entry to `users`, with the hash as its `password`:

```yaml fragment
users:
  - name: ops
    role: editor
    password: <password-hash>
  - name: grafana
    role: viewer
    password: <password-hash>
  - name: minter
    role: token
    streams: [cam1, cam2]
    password: <password-hash>
```

Each `<password-hash>` here stands for a hash of its own.

`streams` is optional, for a user of any role. It lists the only streams the user may mint tokens for:

- Without the key, the user may mint for every stream. An empty list is refused.
- The list holds 1 to 1000 stream names, none repeated. A name need not be a stream of the config.
- It limits minting alone. An editor with a list still edits every stream.

### Apply the config

Reload the file:

```sh
kill -HUP "$(pidof openstreamer)"
```

The server replaces the whole set of users at once, without a restart:

- The next request is checked against the new users.
- The server forgets the logins that it remembered, so each user's next request is verified again.
- An open event feed, such as the console's, ends within 15 seconds, and its client signs in again.

[Reload the config](reload-the-config.md) shows how to read what a reload did.
An editor can make the same edit through the API, as [Use the API](use-the-api.md) shows for the whole config.
There each `password` reads as the mask `xxxxx`. Leave the mask, and the user of that name keeps its hash, also when you move the entry or change its role. A new or a renamed user needs a hash.

### Change a password, or remove a user

To change a password, hash the new one, put the hash in place of the old one, and apply the config.
The old password stops working at the apply, and the apply ends every [sign-in](../concepts/security-model.md#sign-ins) of that user.
A new hash of the same password ends them too, and so does a change of the user's role or `streams`.

To remove a user, delete its entry and apply the config. Its sign-ins end with it.
The server refuses a config that is left without an editor.

### Know the login limits

The server limits failed logins in two ways, and blocks no address for its failures.

| Limit | What happens |
|---|---|
| A client address with one user name | After 5 failed logins the pair waits: 1 second, then twice as long after each further failure, up to 5 minutes. During the wait every login of the pair gets 429 with a `Retry-After` header, the right password included. The server forgets the pair 15 minutes after its last failure. |
| A client address | The server verifies at most 4 logins of one address at a time, whatever their user names. A fifth gets 429 with `Retry-After: 1`. An IPv6 address counts by its /64 network. |

A login that the server remembers is not verified again, and takes none of the 4 places.
A wrong password for a name whose login the server remembers is refused at once, and counts as a failure.

The address is the one of the connection.
Behind a reverse proxy every client has the proxy's address, so the clients share both limits. [Run behind a reverse proxy](run-behind-a-reverse-proxy.md) says what that means.

Two counters follow the limits: `openstreamer_api_auth_failures_total` counts the logins refused for bad credentials, and `openstreamer_api_auth_blocked_total` counts the requests that got 429.

## Check it worked

Sign in as the new user, and read who the server says you are:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/me | jq '{name, role, streams}'
```

For the user `minter` of the example, the answer is:

```json
{
  "name": "minter",
  "role": "token",
  "streams": [
    "cam1",
    "cam2"
  ]
}
```

`streams` is `null` for a user without a list, and always `null` for a viewer, who cannot mint.

Then check that the role holds. Read the streams as that user:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/streams
```

A viewer and an editor get the list. A user of the token role gets 403:

```json
{"error":{"code":"forbidden","message":"a user of the token role may only mint play tokens"}}
```

## Troubleshooting

**The server refuses the config and says `users: no editor`.**
The list has no user with the editor role. Add one, or keep the one you were removing.

**The server refuses the config and names a `password`, such as `users[1].password`.**
The value is not a hash that `openstreamer hash-password` printed.
The message says what is wrong with it: a hash has four fields separated by dollar signs, and exactly 600000 iterations.
When it says that the field holds the redaction mask, the value is `xxxxx`. Through the API, that is a user whose name has no stored hash. In the file, it is text copied from an answer of the API. Write a hash in its place.

**`hash-password` says that the password is shorter than 12 bytes.**
Choose a longer password.

**A login answers 401.**
The name or the password is wrong, or the config with the new user is not applied yet. Read `last_reload_error` of `GET /api/v1/config/status` as another user.

**A login answers 429.**
The address and the user name are in a wait after failed logins. The `Retry-After` header holds the seconds to wait.
The right password is refused too until the wait ends.

**A request answers 403.**
The user's role may not call the route. The message says which role the route needs, or what the user's role is limited to.

**Minting answers 403, and says that the user may not mint a token for this stream.**
The stream is not in the user's `streams` list.

## See also

- [Config file](../reference/config.md#users.name) has the entries of `users`.
- [Command line](../reference/cli.md) describes `openstreamer hash-password`.
- [Require play tokens](require-play-tokens.md) mints tokens with a user of the token role.
- [Monitor with Prometheus](monitor-with-prometheus.md) adds a viewer for the scrapes.
