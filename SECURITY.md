# Security Policy

## Supported Versions

Open Streamer is under active development. Security fixes land on `main` and
the latest tagged release. Older releases are not backported — please upgrade
to the latest release.

| Version | Supported          |
| ------- | ------------------ |
| 4.x     | :white_check_mark: |
| < 4.0   | :x:                |

## Reporting a Vulnerability

Please report security vulnerabilities **privately**. Do **not** open a
public issue, pull request, or discussion for a suspected vulnerability.

Use GitHub's private vulnerability reporting:

1. Open the repository's **Security** tab.
2. Click **Report a vulnerability**.
3. Describe the issue with as much detail as possible — affected version or
   commit, reproduction steps, impact, and any suggested fix.

We aim to acknowledge a report within **5 business days** and to share a
remediation timeline after triage. When a fix ships we publish a security
advisory and credit the reporter, unless you ask to remain anonymous.

## Where secrets are stored

Every stream secret (the credentials inside input and push URLs, stream keys,
SRT passphrases) is stored in clear in the one YAML config file, because the
server must use them; nothing else holds them. The file's protection is the
operating system's: on Unix the server refuses a config file on which its group
or others have any permission, and writes it 0600, so whoever can read that
file, the service user and root, reads the secrets. Through the API nobody
reads them: every response is masked for every role, the config editor
included, and a write that sends the mask back keeps the stored value. The
API users' passwords are stored as salted PBKDF2-SHA256 hashes (600 000
iterations) in the same file, and an editor can read those hashes through
`GET /api/v1/config`; masking them, and encrypting secrets at rest, are
backlog items.

`sessions.token_secret`, the HMAC key play and publish tokens are signed
with, is stored in the same file in clear and is write-only like the
others: every role sees `xxxxx`, in the config editor's values and
comments too, and `xxxxx` written back keeps it. Whoever reads the file, or
learns the secret, can mint a token for any stream, to play it or to
publish to it, for as long as they like.

A template's secrets (URL credentials, header values, push keys, its
`outputs.srt_passphrase`) are stored and masked as a stream's are, and a
mask written back resolves only against the stored template of the same
name. `GET /api/v1/streams/{name}/resolved` shows a stream with its
template's parts filled in, those secrets masked; a mask in a document
taken from there resolves against what the stream runs with, so an editor
can make an inherited secret a stream's own without ever being shown it.

An input's HTTP request headers (`headers`) are stored in the config file in
clear, as URL credentials are, and their values are shown masked to every
role. A masked value written back resolves only against the stored input of
the same stream with the same URL, so changing the URL means retyping the
headers. They are sent only to that URL's host and port (and from an
`http://` input on port 80 to `https://` on 443 of the same host), never on
an `http` request for an `https` input, and never on a redirect or a
playlist URI to another host or port. An `http://` input's headers travel
in clear, through an `HTTP_PROXY` too: use `https` for a header that holds
a secret. In the config editor's view, a comment beside a `headers` key is
masked, and so is a comment line that looks like a header's `name: value`
when the name has no `_` and either holds a `-` (`X-Api-Key`), is
`Cookie`, or is a secret name other than `key` (`Authorization`,
`Token`). Other free text in a comment is not guaranteed to be masked: a
commented-out header with a one-word name such as `Custom`, or with a `_`
in its name such as `api_key` or `access_token`, stays visible, so delete
such a comment rather than keep a secret in it. Header names are never
secret: a secret pasted in place of a name is shown as one.

## Play tokens and sessions

A play token is a bearer credential for one stream: an expiry, an optional
ID and an HMAC-SHA-256 over the action (`play`), the stream's name, the
expiry and the ID, under `sessions.token_secret`. Whoever holds it plays
that stream, on every output and from any address, until it expires: it is
not bound to a viewer, an address or a device, and it carries no claim the
server trusts beyond those four fields. It is not encrypted (its expiry and
ID are readable), it is not a login to the API, and a play token is never
a publish token, since the action is inside the signature. A kick ends one
session and refuses that viewer for 60 s; it does not revoke the token.
The only revocation is a new `token_secret`, which ends every token at
once. There is no clock-skew allowance: a token is valid while the
server's clock is before its expiry, and an expiry ends a viewing in
progress on every output.

A token travels in the URL's `token=` query, so it reaches whatever sees
that URL: the player's history, a proxy's or a CDN's access log, a shared
link. The server itself never writes one: the `token=` value of a URL it
logs or shows is masked, refusals are not logged, and no metric, status,
error, session record, event or API response holds one, with one exception:
the answer of `POST /api/v1/streams/{name}/token`, which mints it, sent
with `Cache-Control: no-store`. HLS playlists and DASH manifests rewritten
to carry a viewer's token are served to that request only, with
`Cache-Control: no-store` and `Referrer-Policy: no-referrer`. A refusal
says nothing of its reason, but a 403 (or an RTSP 403, an RTMP or SRT
rejection) tells that the stream exists, where an unknown name is answered
as unknown. On SRT, an encrypted request without a token also learns
whether the stream has a passphrase: a stream without one refuses it as an
unknown resource (`REJ_RESOURCE`), a stream with one as unauthorized
(`REJX_UNAUTHORIZED`). SRT also answers a stream that is not live as an
unknown resource before it asks the gate, so a caller without a token
learns whether a protected stream is live there (RTMP refuses both alike;
HTTP and RTSP tell only that the stream exists). A wrong guess costs one HMAC and the MAC is 256
bits, so there is no limiter on failed tokens; a player that retries a
refusal without a pause (VLC and GStreamer on SRT, ffmpeg on DASH) costs
one check per attempt.

Minting a play token through the API takes an editor or a user of the
`token` role. A
`token` user reaches the mint route and its own `GET /api/v1/me`, which
tells it its role and the streams it may mint for, and nothing else:
every other route, the viewer's reads, `/metrics`, the OpenAPI document
and pprof included, answers it 403, and the open `/healthz` answers it
200. A user's
`streams` list limits the streams it may mint for (absent, or `streams:`
with no value, which is null, means every stream; `[]` is refused), and `sessions.max_token_ttl_sec` (at most 24 h) the lifetime of
any minted token; `openstreamer sign-token` reads the secret from the
config file and has neither limit. Give a backend that mints a `token`
user with its own `streams`, never an editor's password. A viewer cannot
mint, and cannot read the secret; an editor can mint, and could already
turn `play_auth` off.

## Templates and auto-publish

A template's units reach every stream that names it, and a stream that
writes a unit replaces the template's whole unit. **`outputs` is one unit,
`play_auth` and `srt_passphrase` inside it**: a stream that writes its own
`outputs` under a protected template is served without a token and without
the template's passphrase unless it writes them again, its DVR archive
included. There is no sticky protection; `/resolved` shows what each
stream ends up with.

**Publish auth is per template, and off by default.** A template with
`prefixes` lets a publisher on the server's RTMP, RTMPS, SRT or RTSP
listener push to `<prefix>/<name>` and so create a runtime stream. Without
`publish_auth: true`, anyone who reaches one of those listeners can do it.
Such an open template must set `max_streams` (1 to 1000), the number of
runtime streams it may have at once, and the config refuses it otherwise.
Each runtime stream costs what its template asks for: a transcoder for a
ladder, the packagers of its outputs, and with `dvr` up to
`dvr.max_size_mb` of disk, so an open template lets strangers spend up to
`max_streams` times that, and serve whatever they publish on every output
the template turns on. On an open template a stranger can also replace a
publisher that has been silent for 2 s. Turn `publish_auth` on for any
listener that untrusted networks reach, keep `max_streams` low, and bound
the disk with `max_size_mb`. Turning `publish_auth` on ends every tokenless
publisher of that template when the edit applies. The total of configured
and runtime streams is capped at 1000, and an edit of the config never
fails because of runtime streams: the newest end instead.

**A stream of the config always needs a publish token**, on its
`<app>/<name>` route and on its template's prefix route, even when that
template is open: its name is in every play URL, so an open route would let
anyone replace its source.

**Publish tokens are minted by editors only.** A publish token has the
play token's format with the action `publish` inside the signature: it
never plays, and a play token never publishes. It injects content, creates
runtime streams and fills DVR disks, so the `token` role cannot mint one
(403), whatever its `streams` list says. The API mints one only for a
configured stream that reads `publish://` or a name a prefix of a
`publish_auth` template makes (404 otherwise); `openstreamer sign-token`
mints any. A token's expiry ends its publisher within 2 s; a new
`token_secret` ends every publisher whose token it no longer verifies. A
token on an open route binds its holder the same way when it verifies, and
is ignored when it does not.

A publish token travels as the `token` query of the publish URL, in clear
on plain RTMP, SRT (whose publishing has no passphrase: an encrypted
publish request is refused) and plain RTSP; use RTMPS or RTSPS where the
network is not trusted. The server never shows it: no log line, metric,
error, status, event or session record holds a token or a publish path,
and a refused publish logs nothing. A refusal says nothing of why, but an
unknown path and a taken name are answered apart from a token refusal (RTSP
`404` against `403`, SRT `REJ_RESOURCE` against `REJX_UNAUTHORIZED`), so a
caller learns whether a prefix or a configured publish stream exists, as a
player learns whether a stream exists.

A kick of a publisher holds its (stream, client address, token) for 60 s
on every protocol. As for players, the hold is per token: on an open route
a kicked holder of a token can publish again at once without one, and only
`publish_auth` keeps a stranger out for good.

Runtime streams live in memory only and are never written to the config.
Their names come from the whole publish path (`cams/cam1` makes
`cams-cam1`), and only a valid stream name is ever made, so a name carries
its template's prefix and no key. Churning names leave nothing behind in
the sessions, but the DVR library keeps a small entry per name it recorded
until a restart.

**DVR on a template, and old recordings.** A runtime stream of a template
with `dvr` records like any stream, and its archive outlives it on disk
(it ages out by the limits it was recorded under); `/dvr/<name>/` serves
it only while a stream of that name exists. Who may play an archive is
decided by the stream in force now, for the whole archive: **turning
`play_auth` off opens what was recorded while it was on**, and a later
stream of the same name with weaker protection (one that writes its own
`outputs`, or a configured stream given a runtime stream's name) serves
what was recorded under protection. Nothing remembers that a recording was
made under `play_auth`. To keep an old recording protected, keep
`play_auth` on, or remove its directory with the server stopped.

Session records hold each viewer's remote address, which is personal data,
and every API user who can read (the viewer role included) can list them.
They are kept in memory only and forgotten at a restart; `session.started`
and `session.ended` reach only a webhook target that asks for them.
`sessions.trusted_proxies` makes the server believe `X-Forwarded-For` from
the listed peers: a client that connects from inside an entry chooses the
address it is recorded, counted, kicked and held under. A wrong entry or a
too-wide one, `0.0.0.0/0` or `::/0` above all, gives that choice to every
client; list only your own proxies, as narrowly as you can.

## SRTP keys

With `server.rtsp.srtp` on, the RTSPS listener protects every session with
SRTP under the one suite `AES_CM_128_HMAC_SHA1_80`. Its keys are per track
and per session: a fresh master key and salt for each track, drawn from
`crypto/rand` when the server answers `DESCRIBE`, sent only inside TLS in
that answer's SDP (SDES), and never stored or logged; no metric, error,
status or API response holds one. A key lives as long as its session: there
is no rekey and no MKI, and a session ends when its key would be exhausted.
A plain RTCP report from a player is dropped and counted, and never keeps a
session alive. With `server.rtsp.udp` on too, SRTP over UDP on RTSPS is used
only by Open Streamer's own pull client: no player we measured sets up UDP
over `rtsps://` (ffmpeg 6.1 and 8 always play it interleaved), so that path
is proved against ourselves alone.

## VOD mounts

A mount in the config's `vod` section exposes its directory's `.mp4`,
`.m4v`, `.mov` and `.ts` files, in every subdirectory, to every API user
who can read (listing and raw download) and to every editor for writing
(upload, replace, delete). Nothing leaves the mount: a path with a `..`
or `.` segment, a leading `/`, a `\`, a `%` or a control character is
refused by the path rule before any file is touched ("no VOD file can have
this path"), every file operation goes through `os.Root`, so a symbolic
link that resolves outside the mount is refused as "no such file", and a
FIFO never blocks a read. The list of system directories a mount may not
touch (`/etc`, `/sys`, `/proc`, `/boot`, `/root`, `/dev`, `/run`) guards
against a typo, not an attacker: the boundary is that only an editor
writes the config. No path of the config may contain another (a mount,
`server.assets_dir`, the TLS files, the config file). That check is
lexical: it compares the paths as written, so a mount that reaches the
config, the TLS key or the assets through a symbolic link or a bind mount
is not caught. Even then only `.mp4`, `.m4v`, `.mov` and `.ts` files are
listed, served or written, and an upload must start with its type's bytes,
so a config, a key or a certificate is never shown or replaced through a
mount. The API never shows a mount's directory, and no log line names it:
only the config text, which editors read, holds it. Raw reads
are bounded to 8 at once per user and 64 in all. The service user needs
write access to a mount only for uploads and deletes; a read-only
directory serves and plays.

## Webhooks

A webhook target's HMAC `secret` and its header values are stored in the
config file in clear, as stream secrets are, and shown masked to every
role. A masked header value written back resolves only while the target's
URL is the same text, and the masked secret only while the URL keeps its
origin (scheme, host and port), so an editor cannot repoint a target at a
host of their own and receive them. Outside the config text a webhook URL
appears as its origin only (the status, the logs, every error), since many
receivers take their secret in the URL's path; the config text an editor
reads shows that path. Redirects are never followed, so the headers and
the signature go only to the configured URL; through a proxy an `http`
target's headers and signature travel in clear, so use `https`. Events
never carry a credential: URLs in them are masked as in the status, and
errors are scrubbed. Nor do they carry a host path: the config file is
named by its role, the TLS files and the transcoder by their config keys.
Requests are signed with HMAC-SHA256 over the timestamp and the body; a
receiver should check the timestamp's freshness to refuse replays. There
is no client certificate, OAuth or secret rotation. A file target is confined to the `file_root` the server started
with, by `os.Root` (no `..`, no symbolic link out of it, no FIFO or other
non-regular file), and never writes the config file or the TLS files, by
name or through a link, nor the assets directory or a VOD mount, which
cannot lie inside the root (a hard link to an asset is not detected). A changed root is written with the config and
takes effect only at the next restart, which the API cannot trigger. So the
root protects against mistakes and against moving it live; it does not
confine whoever chooses the root and restarts the server: an editor who
writes it through the API and waits for a restart, or anyone who edits the
file on disk.

## The console

The console that `openstreamer` serves at `/console/`, and `osconsole`,
the standalone one, are a static site: the browser calls each server's
API itself. The console's own notes are in the SECURITY.md of the
[console repo](https://github.com/ntt0601zcoder/open-streamer-console).
Operators who don't want a web UI on the API listener can turn the
embedded one off with `server.api.console: false`.

**Passwords live in the tab's memory only.** The console holds the Basic
credential in one variable of the page: never in `localStorage`,
`sessionStorage`, IndexedDB, a cookie or the page URL. A reload or a
closed tab signs out. It sends every request with `credentials: 'omit'`,
so the browser never adds a cookie or a login it remembers. The one
`localStorage` key, `osc.prefs`, holds conveniences: the last server
address and user name, typed addresses, the theme and the idle setting.

**CORS lists exact origins.** `server.api.cors.origins` names each origin
that may call the API from a browser, compared as a string. It costs
nothing while it is off, the default: then the API sends no CORS header
at all.

- `*` lets a script on any web site that someone opens call the API from
  that person's browser and read the answers. That reaches a server on a
  private network the site itself cannot reach. Without a password it
  reads `/healthz` and learns that the server is there, and it can try
  passwords, which the login limits slow down but do not stop. List the
  console's origins instead.
- `credentials: true` lets a listed page send the browser's own cookies
  and any login it remembers (from the browser's own login dialog), and
  read the answers. Any script on that origin then acts as that user. The
  console never needs it, and the server refuses it together with `*`.
  Keep it `false`.

**Tokens are shown once.** A token minted in the console is shown in the
mint dialog only, and forgotten when it closes. The console never puts a
token in the page URL, in storage, in a `<video src>` or in a log; it
logs nothing at all. An editor's in-page player of a protected stream
mints its own token, 900 s for that one stream, with the ID `console`.
Two places outside the console's control still show that token:

- **The browser's devtools.** When a player request that carries the
  token fails, the browser prints an error whose source location is the
  full URL, token included. Page code cannot stop that. Anyone who can
  open devtools while a protected stream plays can read it.
- **Resource Timing.** The browser records the URL of every playlist and
  segment request, token included, and any script running on the
  console's origin can read them (`performance.getEntries()`). The
  console's Content-Security-Policy allows only its own scripts. The
  token lasts 900 s and plays one stream: it cannot publish and cannot
  reach the API.

**`osconsole`'s server list.** `OPENSTREAMER_CONSOLE_SERVERS` is read by
`osconsole` alone; `openstreamer` reads no console variable. The list
names servers and their addresses, so `osconsole` serves it
(`/config.json`) only when the request's `Host` is an IP literal,
`localhost` or a name given in `-hosts`, and a 404 otherwise. A hostile
page that points its own DNS name at the console's address (DNS
rebinding) sends that name in `Host`, and so cannot read the list. A bad
list stops `osconsole` with an error that names the entry and the rule,
never the value.

**Use `server.api.tls_listen` beyond loopback.** On the plain
`server.api.listen`, the console's page and every password cross the
network in clear: anyone on the path can read the password and change the
page. Reach the console and the API from another machine over
`server.api.tls_listen`, and serve `osconsole` beyond loopback with
`-tls-cert` and `-tls-key`; it logs a warning at start when it does not.

**The cleartext warning.** The console judges by the server the password
goes to, not by the page. When that server is `http://` and its host is
not loopback (`127.0.0.0/8`, `::1` or `localhost`), the login form and the
header of every page say "Not encrypted: your password crosses the
network in clear."

**The event feed** (`GET /api/v1/events`) is open to viewers. Its events
are the webhooks' JSON, which never holds a secret or a host path. A feed
ends when the config's `users` change, so a removed user stops receiving
events at the next keep-alive (at most 15 s).

## Scope

In scope: the server, the native transcoder, and the ingest and publish
pipelines in this repository.

Out of scope: vulnerabilities in third-party dependencies (report those to
the upstream project), and issues that require access the operator already
controls — the host filesystem, or the management HTTP API, which is expected
to be deployed on a trusted network behind the operator's own authenticated
reverse proxy.
