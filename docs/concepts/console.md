---
title: The console
description: The embedded and the standalone console, and what the browser keeps.
type: concept
audience: [operators]
---

The console is the server's web interface.
It is a static site: it holds no state on any server, and the browser calls each server's API directly.
It works with a v2 server that answers [`GET /api/v1/me`](../reference/api.md#get-api-v1-me).
This page explains the two ways to run it, what the browser keeps, and how the server pins the build it carries.
[Use the console](../how-to/use-the-console.md) walks through its pages.

## Embedded and standalone

The same console runs in two ways.

| | Embedded | Standalone |
|---|---|---|
| What serves it | Every `openstreamer` binary, at `/console/` on its API listener. | `osconsole`, a small Go binary from the console's repository. |
| Its address | `server.api.listen` and `server.api.tls_listen`, never the media listener. | `-listen`, `127.0.0.1:8090` by default. |
| The servers it offers | **This server**, the page's own origin, and the addresses you type. | The named list of `OPENSTREAMER_CONSOLE_SERVERS`, and the addresses you type. |
| CORS | None for its own server: the page and the API share an origin. Another server must list the page's origin. | Every server must list the page's origin in `server.api.cors.origins`. |
| Its switch | `server.api.console`, on by default and restart-required. | Run it or not. |

Each mode serves a file, `config.json`, that tells the page which mode it is in.
The embedded one holds the mode and the console's version, and never a list of servers.
The standalone one also holds the named list, and `osconsole` serves it only to a request whose `Host` is an IP address, `localhost` or a name of `-hosts`.
[Run osconsole](../how-to/run-osconsole.md) explains why: a page that rebinds its DNS name to the console's address must not read the list.

Neither mode proxies the API.
So a console on one origin reaches a server on another only through that server's CORS, which is off by default.
[Allow another origin](../how-to/allow-another-origin.md) turns it on.

The embedded console is routed before the API's own handling of a request.
So its paths need no login, are not logged, and are not counted in the API's request metrics, and no CORS header is sent with them.
The page asks for a login itself, and every call it then makes is an ordinary API request.

Both modes send the same headers with every file:

- a `Content-Security-Policy` that allows only the console's own scripts (`script-src 'self'`), and no framing (`frame-ancestors 'none'`);
- `X-Frame-Options: DENY`, `Referrer-Policy: no-referrer`, `X-Content-Type-Options: nosniff` and `Cross-Origin-Opener-Policy: same-origin`.

They answer `GET` and `HEAD` only, list no directory, and answer a missing file with a 404, never with the page.
Files under `assets/` are cached for a year, and the page and `config.json` are revalidated on every load.

## What the browser keeps

The console sends your password once, to the login of the server you picked, and drops it.
It keeps the token of the [sign-in](security-model.md#sign-ins) that the server answers, and sends it with every later call as `Authorization: Bearer`.

- It never writes the password to storage, to the page's address, or to a message it shows.
- It sends the token only to the server that made it, and never in an address. It sends no cookie, and asks the browser not to send its own login either.

The browser's `localStorage` holds two kinds of entry.
`osc.session:` and a server's address, one for each server you are signed in to, holds the sign-in: its token, the user's name, when it ends and when you were last active.
So a reload, a new tab and a restart of the browser stay signed in.
The entry goes when you sign out, when you remove the server's address from the login page, when the server refuses the token, when the sign-in ends, and with the sign-out after inactivity.

Any script that runs on the console's origin can read the token, and so can whoever can read the browser's profile.
Three things limit that:

- The `Content-Security-Policy` allows only the console's own scripts.
- The token reaches the API with your role, never the media listeners, and it ends as [Sign-ins](security-model.md#sign-ins) describes.
- It is not your password. Signing out ends it, and changing the password ends every sign-in of the user.

`osc.prefs` holds conveniences only:

- the last server address and the last user name;
- up to 5 recently typed addresses;
- the theme;
- the settings of sign-out after inactivity and of the automatic previews;
- whether the streams show as a list or as a grid.

The storage never holds a password, a header value, or a play or publish token.
The console uses no `sessionStorage`, no IndexedDB and no cookies.

A server older than v2.0.2 has no login.
With one, the console keeps the password in the tab's memory only: each tab signs in on its own, and reloading or closing the tab signs out.

A play or publish token appears in two places only:

- **The result of a mint.** The Tokens page, or the dialog of a stream's page, shows a minted token once, with its URLs. Closing the result forgets it.
- **The in-page player.** For a stream that needs a token, an editor's player mints a play token when the editor asks for the preview, for 900 seconds and that stream only. The token is kept in the player's memory, and never in the page's address, in storage or in a `<video src>`.

The console itself never logs.

## What the browser can still show

Two limits remain, and the console cannot remove them.
Both are about the player's token, and neither is about a password or a sign-in.

- **Devtools.** When a player request that carries the token fails, the browser's developer tools print an error whose source is the request's full URL, token included. Anyone who can open devtools on your screen while a protected stream plays can read that token.
- **Resource Timing.** The browser records the URL of every playlist and segment request in its Resource Timing API. Any script that runs on the console's origin can read the token there.

What limits the second:

- The `Content-Security-Policy` allows only the console's own scripts: no inline script, and no script from another origin.
- The token lasts 900 seconds and plays one stream. It cannot publish, and it cannot reach the API.

Treat a browser extension that can read the console's pages as able to read that token.
The console repository's [security notes](https://github.com/ntt0601zcoder/open-streamer-console/blob/main/SECURITY.md) give the details.

## Live updates

The console follows the server's event feed, [`GET /api/v1/events`](../reference/api.md#get-api-v1-events), to keep its pages current.
A server holds at most 16 feeds, 4 for each user, so the console opens one feed for each browser, server and user.
One tab reads it and shares each event with the other tabs.

Sharing needs what browsers call a secure context, such as a page served over HTTPS or from `localhost`.
On a plain `http` page from another host, each tab opens its own feed, and the console says so in the user menu.
More than 4 such tabs of one user then pause the live updates.

## The pinned build

`openstreamer` embeds one release of the console.
Its files are committed under `internal/console/site/`, and `internal/console/console.lock` pins them in four lines:

| Line | What it holds |
|---|---|
| `version` | The release tag, such as `v2.0.0`. |
| `url` | The address of the release's site tarball. |
| `sha256` | The tarball's SHA-256 digest. |
| `tree` | A hash of the files under `site/`. |

So building the server needs no Node, no npm and no network.
A test proves that `site/` matches the lock, and CI builds the server in a container with no Node.
This server embeds console [v2.0.2](https://github.com/ntt0601zcoder/open-streamer-console/releases/tag/v2.0.2).

A newer console reaches the server only through a new pin, made with the Make targets below.

| Target | What it does |
|---|---|
| `make console-sync VERSION=<version> SHA256=<sha256>` | Downloads the release, checks it against the digest from the release's `SHA256SUMS`, and replaces `site/` and the lock. |
| `make console-check` | Checks `site/` against the lock and, for a release, the lock against the published tarball. |
| `make console-dev CONSOLE_DIR=../open-streamer-console` | Installs the `site/` built in a checkout of the console as version `dev`, to try a console that is not released. A `dev` lock is never committed. |
| `make console-smoke` | Runs the console's browser tests against a fresh server that serves the embedded site, in Docker. |

CI checks the pin on every change: its `console-embed` job refuses a lock whose version is not `vMAJOR.MINOR.PATCH`, such as `dev` or `v2.1.0-rc.1`, and its `console-smoke` job runs the console's browser tests against the embedded site.
A console pre-release on GitHub passes, since its tag has that form.

## See also

- [`server.api.console`](../reference/config.md#server.api.console) and [`server.api.cors.origins`](../reference/config.md#server.api.cors.origins) in the config reference.
- [Use the console](../how-to/use-the-console.md), [Run osconsole](../how-to/run-osconsole.md) and [Allow another origin](../how-to/allow-another-origin.md).
- The [console repository's README](https://github.com/ntt0601zcoder/open-streamer-console/blob/main/README.md).
