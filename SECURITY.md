# Security policy

## Supported versions

Security fixes land on `main` and in the latest release. Older releases get
no backported fix: upgrade to the latest release.

| Version | Supported          |
| ------- | ------------------ |
| 2.x     | :white_check_mark: |
| < 2.0   | :x:                |

## Reporting a vulnerability

Report a security vulnerability **privately**. Do **not** open a public
issue, pull request or discussion for a suspected vulnerability.

Use GitHub's private vulnerability reporting:

1. Open the repository's **Security** tab.
2. Click **Report a vulnerability**.
3. Describe the issue in as much detail as you can: the affected version or
   commit, the steps to reproduce it, its impact, and any fix you suggest.

The maintainers aim to acknowledge a report within **5 business days**, and
to share a timeline for the fix after triage. When a fix ships, they publish
a security advisory and credit the reporter, unless you ask to stay
anonymous.

## Security model

The [security model](docs/concepts/security-model.md) of the documentation
says what the server protects, from whom, and where that protection ends. A
running server serves the same page at `/docs/concepts/security-model/` on
its API listener, unless `server.api.docs` is off. In short:

- Every secret lives in clear in the one config file, mode 0600; no answer,
  log line, metric, error or event shows one, for any role.
- The API has three roles: `viewer` reads, `editor` administers, and `token`
  only mints play tokens. Passwords are PBKDF2-SHA-256 hashes.
- The plain API listener belongs on loopback; `server.api.tls_listen` is the
  API for the network.
- Play and publish tokens are bearer credentials for one stream, signed with
  `sessions.token_secret`; a new secret revokes them all.
- Auto-publish by template is open unless `publish_auth` is on.
- VOD mounts and webhook file targets stay inside their directories,
  through `os.Root`.

## Scope

In scope: the server, the native transcoder, and the paths that read and
publish media, in this repository.

Out of scope: vulnerabilities in third-party dependencies (report those to
the upstream project), and issues that need access the operator already
controls, such as the host's file system, the config file or an editor's
password.
