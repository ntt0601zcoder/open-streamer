---
title: Use the console
description: Manage the server from its web console.
type: how-to
audience: [operators]
---

Every `openstreamer` binary carries a web console and serves it at `/console/` on the API listener.
The console shows what every stream is doing, edits streams, playback policies and the config file, plays streams in the page, mints tokens and follows the server's events live.
This guide opens the console, signs in, walks through its pages, and turns the console off.
[The console](../concepts/console.md) explains how it works and what the browser keeps.

## Before you begin

- A running server. The examples use the API listener's default address, `127.0.0.1:8081`.
- A user of the config's `users`, with its password. [Manage users](manage-users.md) adds one.
- A browser on the machine that runs the server, or a way to reach the API listener from yours. The console needs Chrome or Edge 119, Firefox 128, or Safari 16.4, or a later version of one of them.
- `curl`, to check the result.

The console is served on `server.api.listen` and `server.api.tls_listen` only, never on the media listener.
To reach it from another machine, use `server.api.tls_listen`: on the plain listener the password crosses the network in clear.
[Enable TLS](enable-tls.md) turns that listener on.

## Steps

### Open the console

Open the API listener's address in a browser, here `http://127.0.0.1:8081/`.

The server answers these paths on the API listener, besides the API:

| Path | Answer |
|---|---|
| `/` | A 302 redirect to `/console/`. |
| `/console` | A 301 redirect to `/console/`. |
| `/console/` | The console's page. |
| `/console/config.json` | `{"mode":"embedded","version":"v2.0.2"}`: the mode and the console's version. The embedded console has no list of servers. |

These paths need no login, and the API's log and request metrics do not count them.
The page asks for a login itself.
They answer `GET` and `HEAD` only, and any other method gets a 405.

### Sign in

1. Under **Server**, pick **This server**, which names the address of the page. It is the page's own origin, so it needs no CORS.
2. Type your **User name** and **Password**, and press **Sign in**.

The console sends your user name and password once, to [`POST /api/v1/login`](../reference/api.md#post-api-v1-login), with no cookie and a timeout of 10 seconds.
The answer holds a [sign-in token](../concepts/security-model.md#sign-ins), which the console sends with every later call in place of the password.
It also gives your role, the streams you may mint tokens for, the server's version and the ports of its media listeners.

When a sign-in fails, the login page says why:

| Case | Message |
|---|---|
| A wrong user name or password | "That user name and password don't match." |
| Too many failed logins (429) | "Too many attempts. Try again in 3 s.", with the wait the server asked for. |
| No answer, a refusal by CORS, or a timeout | "Can't reach", then the server's name or address. For a server on another origin, the message adds the origin to list in its `server.api.cors.origins`. |
| A server without `/api/v1/me` | "This server doesn't support this console. Use the console it serves at /console/." |

When the password would cross the network in clear, the login form says "Not encrypted: your password and your session cross the network in clear." A notice under the top bar repeats it.
That is the case for an `http://` server whose host is neither a loopback address nor `localhost`.

You stay signed in after a reload, in a new tab and after a restart of the browser:

- One browser has one sign-in for each server address. Signing in there as another user signs the other tabs out.
- The server ends the sign-in after 12 hours without a request and 7 days after you signed in. A page that you can see and that shows live data sends requests, which counts as use. A page in a background tab soon stops doing so.
- The server also ends it when it restarts, and when your password, your role or your list of streams changes.
  After you sign in again, the console returns to the page you were on.
- **Sign out**, in the user menu, ends it on the server and in every tab of that server. Do so on a shared machine.

With a server older than v2.0.2 the password stays in the tab's memory only: each tab signs in on its own, and a reload or **Switch server** signs out.

The top bar of every page shows the server, a switch between the light and the dark theme, and the user with the role.
A click on the user opens the user menu. It shows the versions of the console and of the server, and the ports of the media listeners.
It holds **Settings**, **Switch server** and **Sign out**.

### Know what your role shows

The console reads your role from `/api/v1/me`, and shows only what that role can do.
The server still decides every request. When it refuses one, the console says "Your role (viewer) can't do this.", with your role.

| Role | What the console shows |
|---|---|
| `viewer` | Every page that reads. Write controls are not shown, and the top bar says "viewer: read-only". |
| `editor` | Everything: edit, create, restart and disable streams, switch their inputs, edit the policies and the config file, kick sessions, upload assets and VOD files, and mint tokens. |
| `token` | The Tokens page only, which is its landing page. It mints play tokens and does nothing else. |

A user's `streams` list limits the streams it may mint tokens for. It limits minting only: an editor with a list still edits every stream.

### Find your way around the pages

The bar under the top bar holds the pages: **Dashboard** and **Streams**, then the groups **Live** (Sessions, Events and Metrics), **Library** (VOD, DVR and Assets) and **Admin** (Config, Users, Tokens, Policies, Webhooks and Settings).
It shows only the pages that your role can open. In a window narrower than 768 pixels, the **Navigation** button opens it.

Each page but **Settings**, which is a dialog, has its own address: the console's address, then `#` and the page's route.
So you can bookmark a page, or send its address to another user.
A page that your role cannot open sends you to your landing page.

| Page | Roles | What it does |
|---|---|---|
| Sign in | anyone | Pick a server and sign in. |
| Dashboard | viewer, editor | Four cards: the streams that run, the viewers, the bitrate of the inputs and the transcoders. Then **Needs attention**, such as a stream with no input, a failing push, a stale config file or a certificate near its expiry. |
| Streams | viewer, editor | Every configured and runtime stream, as a list or a grid of cards, with its state, its outputs, its viewers and its last error. You filter it by text, state, kind and tag. |
| Stream | viewer, editor | One stream: its player, a **Now** card with the live state, its whole configuration, its sessions, its recent events, and its documents as written and as it runs. |
| New stream | editor | Create a stream. |
| Edit a stream | editor | Every field of a stream on one page, in sections. **Advanced (JSON)** edits the same draft as JSON. |
| Sessions | viewer, editor | Play and publish sessions, filtered by stream, output and direction, with their counts. An editor can kick one. |
| Events | viewer, editor | The server's events, live. |
| Metrics | viewer, editor | The server's `/metrics`, the scrape URL and a snippet of Prometheus config. |
| VOD | viewer, editor | Browse the VOD mounts. An editor uploads and deletes files, and uses a file as a stream's input. |
| DVR | viewer, editor | The streams that record. Each opens its recordings: a timeline, a table of ranges, and playback from any point. |
| Assets | viewer, editor | The server's assets, with a preview of each image. An editor uploads, replaces and deletes them. |
| Config | editor | Edit the whole config file as YAML. Beside the text are its outline, the users, the templates and the secrets. |
| Users | editor | The users panel of Config: add a user, or change a password. |
| Tokens | editor, token | Mint a play or publish token for a stream. The role `token` mints play tokens only. |
| Policies | viewer, editor | The playback policies. The page of one shows its rules, the streams and templates that use it, and its refusals by reason. An editor creates, edits and deletes them. |
| Webhooks | viewer, editor | The state of each webhook target. An editor can send a test. |
| Settings | anyone signed in | The theme, the sign-out after inactivity and the automatic previews of this browser. |

### Manage one stream

The page of a stream opens with its player and the **Now** card.
The card shows the viewers, the bitrate that comes in, the inputs with the active one, the tracks, what each rendition delivers, and the state of each push target.
Below, one card for each part of the configuration shows the values that the stream runs, each part marked as the stream's own or as inherited from its template.

An editor also finds these controls:

| Control | What it does |
|---|---|
| **Edit** | Opens the editor. The **Edit** of a card opens it at that part. |
| **Switch input** | Puts the stream on another input and pins it there. **Back to automatic** returns to the first input, and to failover. [Switch inputs by hand](switch-inputs-by-hand.md) explains the pin. |
| **Restart** | Builds the stream again from the same configuration, after a question that says what viewers notice. |
| **Disable** or **Enable** | Stops the stream and keeps it in the config, or starts it again. |
| **Delete** | Deletes the stream from the config. |
| The switch of a push target | Turns one target off and on, and touches no viewer and no other target. |
| **Kick publisher** | Ends the stream's publisher. |
| **Make permanent** | Writes a runtime stream into the config. |

### Save an edit

A save takes two steps, for a stream, for a policy and for the config file:

1. Edit freely, then press **Save**, or **Create stream** or **Create policy** for a new one. The console checks the whole draft and shows each error on its field. Without an error, it shows a review: what changes, what should happen, and a diff with the secrets hidden. Nothing is sent yet.
2. Press the button of the review to send the edit: **Confirm save** for a stream or a policy that exists, **Create stream** or **Create policy** once more for a new one, **Apply** for the config file. **Back to edit** returns to your draft.

The console guards what you edit:

- A stream is saved with its `ETag` in `If-Match`. When someone changed the stream after you opened it, you see both versions and choose "Overwrite with mine" or "Discard mine".
- A page with an edit that is not saved asks before you leave it.
- A secret shows as the mask `xxxxx`. **Replace** empties the field so that you can type a new value. **Keep** puts the mask back, and the server keeps the stored value.
- A part that a stream inherits is marked "inherited from", with the template's name. Editing it makes the stream stop inheriting that part, and the review says so. **Reset to template** makes the stream inherit the part again.
- The users panel hashes a new password in the browser, with PBKDF2-SHA-256 and 600000 iterations. Only the hash goes into the config file.

The console follows the server's event feed, [`GET /api/v1/events`](../reference/api.md#get-api-v1-events), and reads again what each event changes, so its pages stay current.
The browser opens one feed for each server and user, and its tabs share it.

### Play a stream

The player is at the top of a stream's page.
A stream that needs no token starts at once, muted, and **Unmute** turns its sound on.

- **The protocol.** The tabs above the picture list what the stream serves. HLS, DASH and HTTP-TS play in the page. RTMP, RTSP and SRT do not play in a browser, so their tabs show the address and how to open it in `ffplay` or VLC.
- **The rendition.** For a stream with a ladder, **Play as** chooses between the whole ladder and one rendition.
- **The addresses.** **All play URLs** lists the address of every output, with a button that copies it.
- **The recording.** On a stream that records, the tab **DVR** plays the last 6 hours, with a timeline to click or drag. At the end of the recording, **Go live** leads back.
- **The codec.** The player offers only what your browser decodes, and names the codec when nothing plays.

In the grid of **Streams**, a stream that needs no token and names no playback policy plays in its card while the pointer is on it.
Each of these previews is a viewer session like any other.
To stop these previews and the player of a stream's page from starting by themselves, turn **Autoplay previews** off in **Settings**.

The player uses hls.js, dash.js and mpegts.js, in a browser that has `MediaSource` or `ManagedMediaSource` (iOS Safari 17.1 and later).
Without either, as on iOS Safari 16.4 to 17.0, the browser's own player plays HLS only, and only a stream that needs no token.

A stream needs a token when it sets `outputs.play_auth`, or when its playback policy requires one:

- It never plays by itself. An editor presses **Play preview (mints a 15-min token)**, and the player mints a token of 900 seconds, for that stream, with the ID `console`. Every protocol of the page uses that token.
- When the token expires, the player stops with "Preview ended: its token expired. Play again."
- A viewer cannot mint, so the page says "This stream needs a play token. An editor or a token user can mint one."

The Tokens page shows a minted token once, with its play or publish URLs. Copy it before you press **Done**: the console keeps no copy.

The console builds play URLs from the host you signed in to and the ports of the media listeners.
Behind a reverse proxy those URLs can be wrong, and [Run behind a reverse proxy](run-behind-a-reverse-proxy.md) explains how to correct them.

### Sign out after a time without activity

Sign-out after inactivity is off by default.

1. Open the user menu, and choose **Settings**.
2. Under **Sign out after inactivity**, choose 15 min, 30 min, 60 min or 120 min. **Off** turns it off again.

The setting applies at once, and this browser keeps it.
That many minutes without pointer, key or wheel input, in any tab of the server, then sign out all of its tabs.
The time goes on over a reload and with the browser closed.
The login page then says how long that was, as in "You were signed out after 30 minutes without activity."

The same dialog sets the theme, System, Light or Dark, and turns **Autoplay previews** on or off.

### Switch to another server

1. Open the user menu, and choose **Switch server**. The console drops every answer it cached, and keeps your sign-in to the server you leave.
2. On the login page, pick **Other address…**, and type the other server's API address.
3. Sign in to it. For a server that you are still signed in to, press **Continue as** with your user name instead.

The address is `host:port`, with an optional `http://` or `https://` in front, and `http://` is the default:

- the host is an IPv4 address, an IPv6 address in brackets, or a DNS name;
- the port is required, from 1 to 65535;
- no path, query, user name or trailing `/` is allowed.

The browser then calls that server directly, so that server must list this page's origin in its `server.api.cors.origins`.
For a console opened at `http://192.0.2.10:8081/console/`, the origin is `http://192.0.2.10:8081`.
[Allow another origin](allow-another-origin.md) shows how to list it.

The login page offers up to 5 addresses that you typed recently. **Forget this address** removes the one you picked, and signs out of its server.
To pick a server from a named list instead, run the standalone console, as [Run osconsole](run-osconsole.md) shows.

### Turn the embedded console off

`server.api.console` turns the console on or off on both API listeners. It is `true` by default.

```yaml fragment
server:
  api:
    listen: "127.0.0.1:8081"
    console: false
```

Like every `server.api` key, the change takes effect at the next start.
A reload stores it and lists `server.api.console` under `restart_required`.
Restart the server, as [Run as a service](run-as-a-service.md) does:

```sh
sudo systemctl restart openstreamer
```

With `false`, neither API listener serves the console:

- `/console/`, `/console` and every path under them answer as any unknown path of the API does, with a 404;
- `/` no longer redirects;
- none of the console's headers is sent.

The API, `/healthz`, `/metrics` and this documentation are unchanged.

## Check it worked

Ask the API listener for its root, without following the redirect:

```sh
curl -sI http://127.0.0.1:8081/
```

With the console on, the answer is a 302 to `/console/`:

```text
HTTP/1.1 302 Found
Content-Security-Policy: default-src 'none'; script-src 'self'; …
Cross-Origin-Opener-Policy: same-origin
Location: /console/
Referrer-Policy: no-referrer
X-Content-Type-Options: nosniff
X-Frame-Options: DENY
```

Ask for the console's version:

```sh
curl -s http://127.0.0.1:8081/console/config.json
```

```json
{"mode":"embedded","version":"v2.0.2"}
```

With `server.api.console: false`, both requests answer 404.

In the browser, the top bar shows the server, your user name and your role after you sign in.

## Troubleshooting

**"Can't reach" a server on another origin.**
That server does not list the page's origin in `server.api.cors.origins`, or it is down or slow.
List the origin, as [Allow another origin](allow-another-origin.md) shows, and restart that server.

**"This server doesn't support this console."**
The address does not answer `GET /api/v1/me`, so it is no Open Streamer v2 server, or no API listener.
Use the console that the server serves at `/console/`, or check the port.

**"Live updates paused: too many open feeds".**
A server holds at most 16 event feeds, 4 for each user.
The console retries.
Close other consoles that are signed in as the same user, or sign in as another user.

**"each tab opens its own live feed".**
On a page that is served neither over HTTPS nor from `localhost`, the browser cannot share one feed between tabs.
Each tab then opens its own feed, and more than 4 tabs of one user pause the live updates.
Serve the API over `server.api.tls_listen`, or open fewer tabs.

**"You were signed out: the server no longer accepts your sign-in."**
The sign-in reached its end, the server restarted, the user's password, role or list of streams changed, the user was removed, or newer sign-ins took its place.
Sign in again, with the new password if it was changed. A removed user cannot sign in.

## See also

- [The console](../concepts/console.md) explains the embedded and the standalone console, and what the browser keeps.
- [Run osconsole](run-osconsole.md) serves the console on its own, with a named list of servers.
- [Allow another origin](allow-another-origin.md) lets a console on another origin call the API.
- [`server.api.console`](../reference/config.md#server.api.console) in the config reference.
- The [console repository's README](https://github.com/ntt0601zcoder/open-streamer-console/blob/main/README.md) covers the console's development.
