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

## Scope

In scope: the server, the native transcoder, and the ingest and publish
pipelines in this repository.

Out of scope: vulnerabilities in third-party dependencies (report those to
the upstream project), and issues that require access the operator already
controls — the host filesystem, or the management HTTP API, which is expected
to be deployed on a trusted network behind the operator's own authenticated
reverse proxy.
