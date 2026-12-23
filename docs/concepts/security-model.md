---
title: Security model
description: Roles, secrets, tokens, and what the server never reveals.
type: concept
weight: 40
audience: [operators, developers]
---

This page says what the server protects, from whom, and where its protection ends.
It covers the users and their roles, the sign-ins of the API, the secrets of the config, the play and publish tokens, and each feature that opens a door: publishing, VOD mounts, webhooks and the console.
To report a vulnerability, follow the [security policy](https://github.com/ntt0601zcoder/open-streamer/security/policy).

## What the server trusts

The server trusts three things:

- **The host.** Whoever can read the config file reads every secret in it. Whoever can write it, or restart the server, controls the server.
- **The editors.** An editor can change any setting, read the config, mint any token and turn any protection off. An editor is an administrator.
- **The network of the plain API listener.** That listener has no TLS, so it belongs on loopback.

Everyone else gets only what a role or a token allows: a viewer of the API, a player, a publisher, a page in a browser, or anyone on the network between them.

## Listeners and TLS

The API listener, `server.api.listen`, is plain HTTP on `127.0.0.1:8081` by default.
A Basic login there is only base64, so a password crosses the network in clear, and so do a sign-in token and the config an editor reads.
The server logs a warning at start when that listener is not on a loopback address.

The API for the network is `server.api.tls_listen`.
It has no default: a certificate alone never puts the API on the network.

One certificate pair serves every TLS listener: HTTPS, the API over HTTPS, RTMPS and RTSPS.
Each accepts TLS 1.2 and later.
The server reads the pair again every 30 seconds, on `SIGHUP` and on `POST /api/v1/reload`, so a renewal needs no restart.
[Enable TLS](../how-to/enable-tls.md) sets it up.

## Users and roles

The API asks for the credentials of a user on every route but `/healthz`.
They are the user's name and password, as HTTP Basic authentication, or the token of a [sign-in](#sign-ins).
The console and these pages, on the same listener, ask for none.
Each user of the config has one role:

| Role | What it may do |
|---|---|
| `viewer` | Read: the streams, their status, the sessions, the assets, the VOD files, the events and the metrics. |
| `editor` | Everything a viewer does, and write: edit the config and the streams, upload and delete files, kick sessions, mint play and publish tokens, and read the profiles at `/debug/pprof/`. |
| `token` | Mint play tokens, read its own `GET /api/v1/me`, and sign in and out. Every other route answers it 403. |

A `token` user is no editor and no viewer: give it to a backend that mints tokens for players.
Its `streams` list limits the streams it may mint for, and it can never mint a publish token.
No role is ever shown a stored secret, the editor included.

### Passwords

A user's password is stored as a hash: PBKDF2 with SHA-256, a random salt and 600000 iterations.
`openstreamer hash-password` makes one, from a password of at least 12 bytes.
No answer of the API, log line or event holds a hash: the config text shows the mask `xxxxx` in its place, so an editor cannot take the hashes away and guess passwords offline.

The server slows down a guess of a password:

- After 5 failed logins of one client address with one user name, the pair waits, from 1 second up to 5 minutes.
- The server checks at most 2 password hashes at once, and holds at most 4 logins of one address in flight.
- A user name that does not exist costs as much time as one that does, so a failure does not tell which names exist.

A login that succeeded is remembered, under a key that is new at each start, so the next request of that user costs no new hash.
[Manage users](../how-to/manage-users.md) adds users and gives the exact limits.

### Sign-ins

A client that does not want to keep a password signs in once.
`POST /api/v1/login`, with the name and password, opens a sign-in and answers its sign-in token.
The client then sends `Authorization: Bearer` with that token on each request, in place of the name and password.
The token stands for the user that signed in: the same role, and the same `streams` list.
`POST /api/v1/logout` ends the sign-in of the token that calls it, and is safe to repeat.
Basic authentication keeps working on every route, so a script needs no sign-in.

The server uses the word token for three things, and none of them stands for another:

| Kind | What it is | Where it counts |
|---|---|---|
| A sign-in token | The credential of one sign-in of one API user. | On the API only. It never plays and never publishes: the media listeners refuse it. |
| A play or a publish token | A signed text for one stream, which the mint route or `openstreamer sign-token` makes. | On the media listeners only. It is no credential of the API, which answers it 401. |
| The `token` role | A role of a user, whatever credential that user sends. | In the config. |

A sign-in token is 256 random bits, new at every sign-in, and nothing can be read from it.
Only the name and password open a sign-in: a request that sends a sign-in token to `POST /api/v1/login` gets 403.
So a stolen token cannot make itself a successor.

The server keeps the sign-ins in memory, and of each token only a keyed hash.
Nothing of them is written to the config file or to any other file.

> **Note:** A restart of the server signs everybody out. Each client signs in again with its password.

A sign-in ends in one of these ways:

- **A sign-out**, by `POST /api/v1/logout`.
- **12 hours without a use.** Every request that sends the token is a use, whatever its answer, and so is each keep-alive of an event feed that the token opened. A page that polls the API on its own therefore keeps its sign-in alive while it is open.
- **7 days after it was opened**, however much it is used. This limit ends the sign-in of a page that polls and is never closed.
- **Too many sign-ins.** A user has at most 16, and the server 256. One more ends the sign-in that was unused the longest.
- **A change of its user.** A sign-in ends with the edit or the reload that changes the user's password hash, role or `streams` list, or removes the user. A new hash of the same password counts as a change. The sign-ins of the other users go on.

None of these limits is a setting.
A sign-in that ended does not come back, also when a password is changed and then changed back.

The server reads a sign-in token from the `Authorization` header alone:

- Never from a query, a cookie, a request body or another header. So a token has no reason to be in a URL, and the server sets no cookie.
- The answer of `POST /api/v1/login` is the only answer that holds one, and has `Cache-Control: no-store`.
- No log line, metric, event, status or error holds a sign-in token or its hash. The filter of the logs and of the errors masks one wherever a client put it.
- The access log names the user of a request, whichever credential it sent.

A token that is not valid gets 401 with one fixed message, whatever is wrong with it.
The answer has a `WWW-Authenticate: Bearer` header, never the `Basic` one, so a browser does not open its own login dialog over the page that sent the token.

A wrong sign-in token is not counted as a failed login, and never gets 429:

- A guess of 256 random bits needs no limit, and a refusal costs the server one HMAC.
- A limit by client address would lock out an honest browser whose sign-in ended while its page still polls, and everyone who shares its address.

A wrong name or password on `POST /api/v1/login` is a failed login like any other, with the limits above.
The server counts the refused tokens in `openstreamer_api_sign_in_refused_total`.

### Writes from a browser

Every write through the API needs an `X-Requested-By` header, with any value.
A plain form of another site cannot set that header, so it cannot make a logged-in browser change the server.

## Secrets in the config

### Where they are stored

Every secret the server uses is stored in clear in the one config file, because the server must use it:

- the credentials and the stream keys inside the URLs of inputs, pushes and webhooks;
- the values of the headers of an input or a webhook;
- the passphrase of a stream's SRT output;
- the key that signs play and publish tokens, `sessions.token_secret`;
- the key that signs a playback policy's own tokens, its `token_secret`;
- the key that signs webhooks.

On Unix the server refuses a config file on which its group or others have any permission, and writes the file with mode 0600.
So the user that runs the server and the root user read the secrets, and nobody else on the host.
The server does not encrypt the file.

### Where an input's headers go

The `headers` of an input go only to the host and port of the input's URL.
From an `http://` input on port 80, they also go to `https://` on port 443 of the same host.
They never go on an `http` request for an `https` input, nor on a redirect or a playlist URI to another host or port.
An `http://` input's headers cross the network in clear, through a proxy too: use `https` for a header that holds a secret.
An `https+insecure://` input checks no certificate at its own host and port, so its headers can reach whoever gets between the server and the origin.

### The mask

No answer of the API holds a stored secret, for any role.
Where one is stored, the answer shows the mask `xxxxx`.

A write that sends the mask back keeps the stored secret, so you can edit a stream without knowing its secrets.
The mask stands only for the secret it was shown for:

- A masked URL keeps its secret only while it is the same URL, of the same stream, apart from the secret.
- A masked header value keeps its secret only while its input or webhook has the same URL.
- A playback policy's masked signing key keeps its secret only for the policy of the same `code`.
- A webhook's masked signing key keeps its secret only while the webhook's URL keeps its scheme, host and port.
- A user's masked password hash stays with the user's name, whatever else of the user changes. A new or a renamed user needs a hash.

So an editor cannot point a secret at a host of their own without typing the secret again.
A template's secrets work the same way, and `GET /api/v1/streams/<name>/resolved` masks the secrets that a stream takes from its template.

The ETag of a stream, the ETag of the config and the ID of a push are keyed tags, not hashes of the text.
Their key is new at each start, so nobody can test a guess of a secret against them.

### Comments in the config

`GET /api/v1/config` returns the whole file with its comments, masked.
A comment beside a `headers` key or a user's `password` is masked, and so is a comment line that looks like a header with a secret name, such as `Authorization` or `X-Api-Key`.
A password hash is masked wherever a comment holds it.
Other free text in a comment is not guaranteed to be masked: delete a secret from a comment rather than keep it there.

[Manage secrets](../how-to/manage-secrets.md) protects the file, and makes, writes and replaces secrets.

## What the server never shows

No log line, metric, error, status, event or answer of the API holds a secret, a token, a header value, a key or a path of the host.
Where it needs to name one, it names the config key instead, such as `server.tls.key_file`.

- The logs pass through a filter that masks credentials, keys and tokens in every line.
- A URL in a log, a status or an event has its secrets masked. A webhook URL appears as its scheme, host and port alone outside the config text.
- An error never quotes a secret.

Two exceptions are deliberate, and neither covers a secret:

- An answer of 422 to a config may quote a value you wrote.
- The config text that `GET /api/v1/config` returns shows the paths of the host as the operator wrote them, such as `server.assets_dir`, `dvr.dir`, `server.tls.key_file` and `vod.path`. Whoever edits the config needs them, and only an editor may read the text.

Two answers show a token, and each shows only the token it made:

- the answer of the route that mints a play or a publish token;
- the answer of `POST /api/v1/login`, which holds the sign-in token.

## Play tokens and sessions

### Play tokens

A stream with `play_auth: true` asks each player for a play token.
A token holds an expiry, an optional ID and a signature: HMAC-SHA-256 over the action, the stream's name, the expiry and the ID, keyed by `sessions.token_secret`.
[Require play tokens](../how-to/require-play-tokens.md) turns it on and mints tokens.

A play token is a bearer credential for one stream:

- Whoever holds it plays that stream, on every output and from any address, until it expires.
- It is not bound to a viewer, an address or a device.
- It is not encrypted: anyone who holds it can read its expiry and its ID.
- It is not a login to the API, and a play token never publishes. A [sign-in token](#sign-ins) of the API, in turn, never plays.
- It is valid while the server's clock is before its expiry, with no allowance for clock skew. An expiry ends a viewing in progress, on every output.

A kick ends one session, and refuses that viewer for 60 seconds. It does not revoke the token.
The one way to revoke tokens is a new `token_secret`, which ends every token at once.

A wrong guess of a token costs one HMAC, and the signature is 256 bits, so no limit applies to failed tokens.

### Playback policies

A playback policy decides who may play the streams that name it, on every output and for the recordings.
It judges the client's address and country, its user agent and `Referer`, and a token. [Restrict playback with policies](../how-to/restrict-playback-with-policies.md) writes one.

How much a rule protects depends on who controls what it reads:

- **The address** comes from the connection, or from `X-Forwarded-For` for a peer in `sessions.trusted_proxies`. Many viewers can share one address, and a viewer can change its own through a VPN.
- **The country** is a guess from the address, as good as the database.
- **The user agent and the `Referer`** are text that the client writes. Any client can send any value, so these rules stop only the honest ones.
- **A token** is the only rule that proves something: whoever signed it holds the secret.

A policy fails closed.
A stream whose policy is not in force refuses every viewer, and so does a country rule, a deny list included, while the server has no country database.

A policy with a `token_secret` has tokens of its own, in the format of Open Streamer v1.
They hold only an expiry and a signature: HMAC-SHA-256 over the stream's name and the expiry.
They are bearer credentials as a server token is, with two differences: each stays valid for 60 seconds past its expiry, and it counts only on the streams of that policy.
A policy token never satisfies `play_auth`.
Whoever holds the secret signs tokens for any stream under the policy, so a backend needs that secret alone and never `sessions.token_secret`.

An edit of a policy reaches the open sessions within about a second, except the rules on the user agent and the `Referer`.
The server judges those two when a session opens, and never stores or logs them.

### Who mints them

An editor and a user of the `token` role mint play tokens through the API.
`sessions.max_token_ttl_sec` limits the life of every token the API mints, to at most 24 hours, and a user's `streams` limits the streams it may mint for.
`openstreamer sign-token` reads the secret from the config file, and has neither limit.
A viewer cannot mint, and cannot read the secret.

### Where a token travels

A token travels in the URL, as the query key `token`.
So it reaches whatever sees that URL: the player's history, the access log of a proxy or a CDN, or a shared link.

The server itself never writes a token down:

- It masks the token of every URL it logs or shows.
- It does not log a refusal. The opt-in event `session.refused` reports one, with the client's address and the reason, and never the token, the user agent or the `Referer`.
- The answer of the mint route, which holds the token, is sent with `Cache-Control: no-store`.
- An HLS playlist or a DASH manifest that carries a viewer's token goes to that request only, with `Cache-Control: no-store` and `Referrer-Policy: no-referrer`.
- The redirect of a recording's range keeps the token in its address, which is on the same server, and has `Cache-Control: no-store`. The browser's next request names the page in its `Referer`, never the redirected address.

A refusal does not say why.
Over HTTP, RTSP and SRT it does tell that the stream exists: a known stream refuses the player, and an unknown one answers as unknown.
RTMP answers both alike.

### Sessions

The server keeps a record of each play session in memory: the stream, the output, the player's remote address and, with `sessions.geoip_db`, its country.
That address is personal data, and every API user who can read, the viewer role included, can list the sessions.
The server forgets the records at a restart.
The events `session.started`, `session.ended` and `session.refused` reach only a webhook or an event feed that asks for them.

`sessions.trusted_proxies` makes the server believe the `X-Forwarded-For` header of the peers it lists.
A client that connects from an address inside an entry chooses the address it is recorded, counted, kicked and refused under.

> **Caution:** A wide entry gives that choice to many clients, and an entry that covers every address gives it to all of them. List only your own proxies, as narrowly as you can.

## Publishing and templates

### Publish tokens

A publisher sends a stream to the server's RTMP, RTSP or SRT listener.
A publish token has the play token's form, with the action `publish` inside the signature: it never plays, and a play token never publishes.

A publish token injects content, creates runtime streams and fills disks, so only an editor mints one.
The `token` role cannot, whatever its `streams` list says.
`openstreamer sign-token` mints any token.

The API mints a publish token only for a stream of the config that reads `publish://`, or for a name that a prefix of a template with `publish_auth` makes.
It answers 404 for any other name.

A token's expiry ends its publisher within 2 seconds, and a new `token_secret` ends every publisher whose token it no longer verifies.
A token travels in the publish URL, in clear on plain RTMP, RTSP and SRT: use RTMPS or RTSPS where the network is not trusted.

A refused publish logs nothing, and the refusal does not say why.
But an unknown path and a taken name are answered apart from a token refusal: RTSP answers `404` against `403`, and SRT `REJ_RESOURCE` against `REJX_UNAUTHORIZED`.
So a caller learns whether a prefix or a configured publish stream exists, as a player learns whether a stream exists.

A kick of a publisher refuses its stream, client address and token for 60 seconds, on every protocol.
As for players, the hold is per token: on an open route, a kicked holder of a token can publish again at once without one.
Only `publish_auth` keeps a stranger out for good.

### Streams of the config

A stream of the config that reads `publish://` always needs a publish token, also under its template's prefix.
Its name is in every play URL, so an open route would let anyone replace its source.

### Templates that take publishers

A template with `prefixes` lets a publisher create a runtime stream, by pushing to `<prefix>/<seg>`.
Its `publish_auth` is off by default.
Without it, anyone who reaches one of the shared listeners can create a stream, and serve what they publish on every output the template turns on.

Such an open template must set `max_streams`, the number of runtime streams it may have at once.
Each runtime stream costs what its template asks for: a transcoder for a ladder, the packagers, and with a `dvr` block up to its `max_size_mb` of disk.

> **Caution:** Turn `publish_auth` on for any listener that an untrusted network reaches. Keep `max_streams` low, and bound the disk with the `max_size_mb` of the template's `dvr` block.

Turning `publish_auth` on ends every publisher of that template that has no token.
On an open template, a stranger can also replace a publisher that has sent nothing for 2 seconds.
A token on an open route binds its holder as on a protected one when it verifies, and is ignored when it does not.

### What a template passes on

A stream takes each unit it leaves out from its template, and a unit it writes replaces the template's whole unit.
`outputs` is one unit, and `play_auth` and `srt_passphrase` are inside it.
So a stream that writes its own `outputs` under a protected template plays with no token and no passphrase, unless it writes them again.
`GET /api/v1/streams/<name>/resolved` shows what each stream ends up with. [Inheritance](../reference/inheritance.md) lists the units.

### Recordings

The stream in force now decides who may play a recording, for the whole recording.
Turning `play_auth` off opens what was recorded while it was on.
A later stream of the same name with weaker protection serves what was recorded under the stronger one too.
To keep an old recording protected, keep `play_auth` on, or remove its directory with the server stopped.

A runtime stream of a template with a `dvr` block records like any stream, and its recording outlives it on disk, until the limits it was recorded under age it out.
`/dvr/<name>/` serves that recording only while a stream of that name exists.
The DVR library keeps a small entry for each name it recorded, until a restart.

## SRT

A stream's `srt_passphrase` encrypts its SRT output, and every SRT player must know it.
An address that sends 5 wrong passphrases within 10 seconds has its encrypted requests refused, unchecked, until 10 seconds after its first failure. An IPv6 address counts by its /64 network.
A changed passphrase ends the stream's SRT sessions.
[Protect SRT with a passphrase](../how-to/protect-srt-with-a-passphrase.md) sets one.

SRT tells a caller more than the other protocols do:

- An encrypted request without a token learns whether the stream has a passphrase.
- A stream that is not live is answered as unknown before the token check, so a caller learns whether a protected stream is live.

A publisher's SRT connection takes no passphrase: the server refuses an encrypted publish request.

## SRTP

With `server.rtsp.srtp` on, the RTSPS listener protects every session with SRTP, under the one suite `AES_CM_128_HMAC_SHA1_80`.

- The keys are per track and per session: a new master key and salt for each track, drawn at random when the server answers `DESCRIBE`.
- They travel only inside TLS, in that answer's SDP.
- The server never stores or logs them, and no metric, error, status or answer holds one.
- A key lives as long as its session. There is no rekey, and a session ends when its key would wear out.

A plain RTCP report from a player is dropped and counted, and never keeps a session alive.
With `server.rtsp.udp` on too, only Open Streamer's own pull client uses SRTP over UDP on RTSPS: no player tested sets that up.

## VOD mounts

A mount of the `vod` section exposes the `.mp4`, `.m4v`, `.mov` and `.ts` files of its directory, in every subdirectory.
Every API user who can read lists and downloads them, and every editor uploads, replaces and deletes them.

Nothing leaves the mount:

- The server refuses a path with a `.` or `..` segment, a leading `/`, a `\`, a `%` or a control character, before it touches any file.
- Every file operation goes through Go's `os.Root`, so a symbolic link that leads out of the mount is refused as "no such file".
- A FIFO never blocks a read.

No path of the config may lie inside another: a mount, `server.assets_dir`, the TLS files and the config file.
That check compares the paths as written, so a symbolic link or a bind mount can get past it.
Even then, only the four kinds of media file are listed, served or written, and an upload must start with its kind's own bytes.
So a config, a key or a certificate is never shown or replaced through a mount.

The list of system directories that a mount may not use, such as `/etc` and `/proc`, guards against a typing mistake, not against an attacker.
The boundary is that only an editor writes the config.

The API never shows a mount's directory, and no log line names it.
Raw downloads are limited to 8 at once for each user and 64 in all.
The user that runs the server needs write access to a mount only for uploads and deletes.
[Serve a VOD library](../how-to/serve-a-vod-library.md) sets up a mount.

## Webhooks

A webhook's signing key and its header values are stored in clear in the config, and shown masked to every role.
With a signing key, the server signs each request with HMAC-SHA-256 over its timestamp and its body.
A receiver should refuse a request whose timestamp is too old, to stop a replay.

- The server never follows a redirect, so the headers and the signature go only to the configured URL.
- Through a proxy, an `http` target's headers and signature travel in clear: use `https`.
- An event never holds a credential or a path of the host.

There is no client certificate, no OAuth, and no rotation of the key.

A file target writes inside the `webhooks.file_root` the server started with, through `os.Root`.
It never writes the config file, the TLS files, the assets or a VOD mount, which cannot lie inside that root.
A hard link to an asset inside the root is not detected.

A changed root takes effect only at the next start, which the API cannot trigger.
So the root guards against mistakes, not against whoever chooses it and restarts the server.
[Send webhooks](../how-to/send-webhooks.md) sets up both kinds of target.

## The console and CORS

The console at `/console/` is a static site: the browser calls the API itself.
It sends the password once, to the login, and keeps the token of the [sign-in](#sign-ins) in the browser's `localStorage`, never the password. It sends every request without cookies.
`server.api.console: false` turns it off. [Console](console.md) describes it.

The console's own security notes are on that page and in [Run osconsole](../how-to/run-osconsole.md):

- what the browser keeps: the sign-in to each server, and `osc.prefs`, which holds conveniences only;
- a minted token, shown once in the mint dialog, and where the browser can still show it: the devtools and Resource Timing;
- `osconsole`'s check of the `Host` header, which stops DNS rebinding;
- the warning that the console shows when a password would cross the network in clear.

`server.api.cors.origins` names each origin whose pages may call the API from a browser.
CORS is off by default, and then the API sends no CORS header at all.

- `*` lets a script on any site that someone opens call the API from that person's browser, and read the answers. It reaches a server on a private network that the site itself cannot reach. Without a password, it reads `/healthz`, learns that the server is there, and can try passwords, which the login limits slow down but do not stop.
- `credentials: true` lets a listed page send the browser's cookies and remembered logins. The console never needs it, and the server refuses it together with `*`.

A page on a listed origin signs in and sends its sign-in token with no further setting.
The `Authorization` header is always allowed, and a sign-in token is no cookie, so it needs no `credentials: true`.
A browser never sends a sign-in token on its own: only the page that holds it sets the header.
So a page of another site cannot use the sign-in of a page that is open in the same browser.
A page on an origin that is not listed gets no further than before: the browser gives it no answer of the API, the answer of a sign-in included.

[Allow another origin](../how-to/allow-another-origin.md) lists an origin.

The event feed, `GET /api/v1/events`, is open to viewers.
Its events never hold a secret or a path of the host.
A feed ends when the users of the config change, so a removed user stops receiving events within 15 seconds.
A feed that a sign-in token opened also ends within 15 seconds of the end of that sign-in.

## The environment

The server takes every setting from its config file, and its own code reads no environment variable.
Go's standard library reads some on its behalf:

- `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` send the pulls of HLS and HTTP-TS inputs, and the webhooks, through a proxy. An `http` request crosses that proxy in clear, its headers included.
- `SSL_CERT_FILE` and `SSL_CERT_DIR` replace the trusted roots of every TLS client of the server, on Linux and the BSDs.
- `TMPDIR` is where the transcoder writes the font of a watermark, in a private directory.
- Go's runtime and standard library read their own variables, such as `GOMAXPROCS` and `GODEBUG`. `GODEBUG` can turn back defaults of TLS and of certificate checks, so set it only on purpose.

The server passes its whole environment on to each `ostranscoder` it starts, so a secret in the server's environment reaches the transcoder too.
[The CLI reference](../reference/cli.md#environment) lists the variables.

## Scope

The security policy covers the server, the transcoder, and the paths that read and publish media, all in this repository.

It does not cover:

- a fault of a library that Open Streamer uses: report it to that project;
- what needs access that the operator already controls, such as the host's file system, the config file or an editor's password.
