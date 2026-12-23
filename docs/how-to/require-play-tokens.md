---
title: Require play tokens
description: Let only viewers with a signed token play a stream.
type: how-to
audience: [operators]
---

A stream with `outputs.play_auth` plays only for a viewer that brings a play token of that stream, on every output and under every name it plays under.
A token is signed with the config's `sessions.token_secret`, names one stream, and expires.
This guide sets a secret, mints tokens, turns `play_auth` on, and gives the token to each kind of player.
To admit viewers by address, country, player or website, or to sign tokens with a secret for a few streams only, use a playback policy: [Restrict playback with policies](restrict-playback-with-policies.md).

## Before you begin

- A running server, and a way to edit its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A user of the editor role, or of the token role, to mint tokens through the API. Or a shell on the server's host, to sign them with `openstreamer`.
- `openssl`, `curl` and `jq`.

## Steps

### Set a token secret

Make a secret:

```sh
openssl rand -hex 32
```

Put the line it prints in the `sessions` section of the config file, in place of `<token-secret>`:

```yaml fragment
sessions:
  token_secret: <token-secret>
  max_token_ttl_sec: 86400
```

- The secret is 16 to 256 bytes of printable ASCII without the space. A value that starts with `replace-with`, in any case, is refused, and so is one that holds the mask `xxxxx`.
- It is write-only: every response shows it as `xxxxx`.
- `max_token_ttl_sec` is the longest token that the API mints, from 1 to 86400 seconds. `sign-token` does not apply it.

The `sessions` section applies without a restart.

> **Caution:** Anyone who holds the secret can mint a token of any stream. A new secret makes every token signed with the old one invalid at once, so replace it to revoke every token.
>
> Within 2 seconds, a new secret also ends the HTTP-TS, RTMP, RTSP and SRT sessions that play with an old token, with the reason `auth`, on every stream that asks for a token: by `play_auth`, or by the `require_token` of its playback policy. An HLS or DASH viewer gets 403 at its next request. A stream that asks for no token keeps its viewers.

### Mint a token

A token names one stream, and plays every name that stream plays under, such as `cam1` and its rendition `cam1_720`.
Mint one in one of three ways. Each gives the same kind of token.

On the server's host, sign one from the config file. No running server is needed:

```sh
openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream cam1 -ttl 4h -id viewer-7
```

Through the API, as an editor or a user of the token role:

```sh
curl -s -u <user>:<password> -X POST -H 'X-Requested-By: curl' -d '{"ttl_sec":14400,"id":"viewer-7"}' http://127.0.0.1:8081/api/v1/streams/cam1/token
```

The answer is the only place a play token is ever written:

```json
{"token":"<token>","expires_at":"2026-12-08T14:00:00Z"}
```

- The body is optional. `ttl_sec` is 1 to `max_token_ttl_sec`. Left out or `0`, it is one hour, or `max_token_ttl_sec` when that is shorter.
- `id` is optional: 1 to 64 of `A-Z`, `a-z`, `0-9`, `_` and `-`. It labels the viewer, and the session shows it as `token_id`. It is the only part of a token that the server ever shows, so an `id` that holds a sign-in token of the API gets 400.
- The stream need not have `play_auth`. It may be a stream of the config, a runtime stream, or a name that a template's prefix can make, which need not exist yet.
- Any other name gets 404, and a stream outside the user's `streams` gets 403. Without a secret the route answers 409 `no_token_secret`.
- A body that is not one JSON object of `ttl_sec`, `id` and `action`, or a value out of its range, gets 400.

Without the server, with `openssl`, the same token:

```sh
SECRET='<token-secret>'
stream=cam1 id=viewer-7 exp=$(( $(date +%s) + 4*3600 ))
mac=$(printf 'openstreamer-token-v1\nplay\n%s\n%s\n%s' "$stream" "$exp" "$id" | openssl dgst -sha256 -hmac "$SECRET" -binary | openssl base64 -A | tr '+/' '-_' | tr -d '=')
echo "$exp.${id:+$id.}$mac"
```

With `id=` left empty it prints a token without an ID.

> **Caution:** `-hmac` puts the secret on the command line of `openssl`, where other users of the host can read it in the list of processes. On a shared host, use `sign-token` or the API.

### Turn on play_auth

Hand the tokens out first, then turn `play_auth` on. Viewers that already play with a token that verifies keep their sessions.

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
outputs:
  hls: true
  dash: true
  httpts: true
  rtmp: true
  rtsp: true
  srt: true
  play_auth: true
```

Apply the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

For a stream that was already running, the answer says `outputs`: the server changed the outputs in place, and the input kept playing.
Within 2 seconds, the server ends every session of the stream that holds no token that verifies, with the reason `auth`.

`play_auth` covers the recordings under `/dvr/` too.
It does not cover the stream's pushes, a `copy://` input of another stream, or the thumbnail of the API.

A stream with `play_auth` and a playback policy needs both: the policy's rules admit the viewer, and a server token verifies.
A token signed with the policy's own secret does not satisfy `play_auth`, even where the policy has `require_token`.

### Give the token to each player

The token is the key `token` of the query of the address that the player opens: the first such key, and nowhere else.
These addresses use a server at `media.example.net` with HTTP on port 8080, RTMP on 1935, RTSP on 554 and SRT on 9999:

| Output | Address |
|---|---|
| HLS | `http://media.example.net:8080/live/cam1/hls/index.m3u8?token=<token>` |
| DASH | `http://media.example.net:8080/live/cam1/cmaf/index.mpd?token=<token>` |
| HTTP-TS | `http://media.example.net:8080/live/cam1/stream.ts?token=<token>` |
| RTMP | `rtmp://media.example.net:1935/live/cam1?token=<token>` |
| RTSP | `rtsp://media.example.net:554/live/cam1?token=<token>` |
| SRT | `srt://media.example.net:9999?streamid=live/cam1?token=<token>` |

- **HLS and DASH.** The player needs the token on the first address only. The server writes the same `token=` into every address of each playlist and manifest it answers with, and serves them with `Cache-Control: no-store` and `Referrer-Policy: no-referrer`. The redirect that answers [a range of a recording](record-and-play-back.md) keeps the token in its address. It has `Cache-Control: no-store` but no `Referrer-Policy`, so that the browser still sends the page's `Referer` with the next request, for a policy's `allowed_domains`. A CDN in front must pass the query through and keep it in its cache key.
- **RTMP.** The query may also follow the app, as with `ffmpeg`'s `-rtmp_app` option.
- **RTSP.** The server checks the token at `DESCRIBE`, before it sends any session description, and again at the first `SETUP`. A `SETUP` without the query takes it from the connection's last `DESCRIBE` of the same path.
- **SRT.** The resource of the stream ID ends at its first `?`. In the access-control form the token follows the path too: `#!::m=request,r=live/cam1?token=<token>`. Write the `#` as it is, and quote the address in a shell.

> **Warning:** The token's expiry ends the viewing on every output, within 2 seconds. Give each viewer a token that outlives the viewing.

### Give your backend a user of the token role

A backend that hands tokens to viewers should sign in as a user of its own with the token role, limited to its streams, and never with an editor's password:

```yaml fragment
users:
  - name: ops
    role: editor
    password: <password-hash>
  - name: minter
    role: token
    streams: [cam1, cam2]
    password: <password-hash>
```

That user may mint play tokens of `cam1` and `cam2`, read `GET /api/v1/me`, and sign in and out. Every other route that takes credentials answers 403, and so does a publish token.
Without `streams`, a user may mint for every stream. [Manage users](manage-users.md) adds users and hashes their passwords.

## Check it worked

1. Without a token, a player is refused:

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' http://media.example.net:8080/live/cam1/hls/index.m3u8
   ```

   It prints `403`.
2. With a token, the stream plays:

   ```sh
   TOKEN=$(openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream cam1 -ttl 1h)
   curl -s -o /dev/null -w '%{http_code}\n' "http://media.example.net:8080/live/cam1/hls/index.m3u8?token=$TOKEN"
   ```

   It prints `200`.
3. While a player plays, its session shows the token's ID and expiry, never the token:

   ```sh
   curl -s -u <user>:<password> 'http://127.0.0.1:8081/api/v1/sessions?stream=cam1' | jq '.sessions[] | {output, authorized, token_id, token_expires_at}'
   ```

## Troubleshooting

A refusal says nothing of why: HTTP and RTSP answer `403`, SRT rejects the caller, and RTMP answers as for a stream that does not exist.
The server counts each one in `openstreamer_play_refused_total`, by output and reason, and logs nothing about it.

| Reason | Cause | Fix |
|---|---|---|
| `missing` | The address has no `token=`. | Add the token to the query of the address. |
| `invalid` | The token is malformed, is a publish token, is for another stream, or was signed with another secret. | Mint a play token of the stream with the secret in force. A playback policy's token does not count here. |
| `expired` | The token has expired. A player that was playing stops within 2 seconds of the expiry. | Mint a token that outlives the viewing. |
| `held` | The viewer was kicked in the last 60 seconds. | Wait for the hold to end. |
| `policy` | A rule of the stream's playback policy refused the viewer. | Read which rule in [the policy's status](restrict-playback-with-policies.md#troubleshooting). |

To see refusals with their address and reason, ask the event feed or a webhook for the opt-in event [`session.refused`](../reference/events.md#session-events). Its rate is limited, so count refusals with the metric.

**The reload answers 422, and the error ends in `outputs.play_auth: needs sessions.token_secret`.**
Set a token secret first, as above.

**Minting answers 409 `no_token_secret`.**
The config has no `sessions.token_secret`.

**Minting answers 400 and says `ttl_sec is over sessions.max_token_ttl_sec`.**
Ask for a shorter lifetime, or raise `max_token_ttl_sec`.

**HLS plays its first playlist, then stops with 403.**
The player dropped the query from a later address. A CDN in front must keep the query, and keep it in its cache key.

**Some players retry at once after a refusal.**
VLC and GStreamer's `srtsrc` reconnect many times a second after an SRT rejection, until they are stopped. Each attempt counts as a refusal, so the metric can climb fast.

## See also

- [Outputs](../reference/outputs.md#play-tokens) lists the address of each output with a token.
- [Config file](../reference/config.md#sessions.token_secret) has the entries of `sessions` and of `outputs.play_auth`.
- [Command line](../reference/cli.md) describes `openstreamer sign-token`.
- [Restrict playback with policies](restrict-playback-with-policies.md) adds rules on addresses, countries, players and websites.
- [List and kick sessions](list-and-kick-sessions.md) ends one viewer.
- [Protect a stream](../tutorials/protect-a-stream.md) turns `play_auth` on step by step.
