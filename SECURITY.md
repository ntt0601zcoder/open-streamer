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

`sessions.token_secret`, the HMAC key play tokens are signed with, is
stored in the same file in clear and is write-only like the others: every
role sees `xxxxx`, in the config editor's values and comments too, and
`xxxxx` written back keeps it. Whoever reads the file, or learns the
secret, can mint a token for any stream for as long as they like.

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

Minting through the API takes an editor or a user of the `token` role. A
`token` user reaches the mint route and nothing else: every other route,
the viewer's reads, `/metrics`, the OpenAPI document and pprof included,
answers it 403, and only the open `/healthz` answers it 200. A user's
`streams` list limits the streams it may mint for (absent, or `streams:`
with no value, which is null, means every stream; `[]` is refused), and `sessions.max_token_ttl_sec` (at most 24 h) the lifetime of
any minted token; `openstreamer sign-token` reads the secret from the
config file and has neither limit. Give a backend that mints a `token`
user with its own `streams`, never an editor's password. A viewer cannot
mint, and cannot read the secret; an editor can mint, and could already
turn `play_auth` off.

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

## Scope

In scope: the server, the native transcoder, and the ingest and publish
pipelines in this repository.

Out of scope: vulnerabilities in third-party dependencies (report those to
the upstream project), and issues that require access the operator already
controls — the host filesystem, or the management HTTP API, which is expected
to be deployed on a trusted network behind the operator's own authenticated
reverse proxy.
