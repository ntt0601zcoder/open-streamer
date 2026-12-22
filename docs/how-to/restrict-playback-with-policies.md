---
title: Restrict playback with policies
description: Admit viewers by address, country, player, website or token with a named playback policy.
type: how-to
audience: [operators]
---

A playback policy is a named set of rules that decides who may play a stream.
Streams and templates name the policy in `playback_policy`, so one edit of the policy reaches all of them, and no stream restarts for it.
The rules cover the viewer's address, country, user agent and referring website, and a token.
This guide writes a policy, gives it to a stream, sets up the country lookup, signs the policy's tokens, and finds out why a viewer was refused.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A user of the editor role, and the address of the API listener. The examples use its default, `127.0.0.1:8081`.
- `openssl`, `curl` and `jq`, and `basenc` from GNU coreutils to sign tokens in a shell.
- For country rules: a MaxMind country database, an `.mmdb` file such as GeoLite2 Country. Open Streamer ships none.
- Behind a reverse proxy: [`sessions.trusted_proxies`](../reference/config.md#sessions.trusted_proxies), or the rules see the proxy's address for every viewer.

## Steps

### Write a policy

This policy admits two networks but for one address in them, and refuses a player:

```sh
curl -u <user>:<password> -X PUT -H 'X-Requested-By: curl' -H 'Content-Type: application/json' -d '{"code":"office","name":"Office viewers","allow_ips":["192.0.2.0/24","2001:db8::/32"],"deny_ips":["192.0.2.7"],"deny_user_agents":["curl"]}' http://127.0.0.1:8081/api/v1/policies/office
```

The answer is 201 for a new policy, and 200 for an edit of one that exists. It holds the policy as it is stored:

```json
{"policy":{"code":"office","name":"Office viewers","allow_ips":["192.0.2.0/24","2001:db8::/32"],"deny_ips":["192.0.2.7"],"deny_user_agents":["curl"]},"applied":"created"}
```

Or write the same policy in the config file, and reload the file:

```yaml fragment
policies:
  - code: office
    name: Office viewers
    allow_ips: ["192.0.2.0/24", "2001:db8::/32"]
    deny_ips: ["192.0.2.7"]
    deny_user_agents: [curl]
```

A policy holds any of these rules. A list that is left out or empty is no rule:

| Key | What it compares |
|---|---|
| `allow_ips`, `deny_ips` | The client's address, with addresses and CIDR networks. |
| `allow_countries`, `deny_countries` | The country of that address, with two-letter codes such as `VN`. |
| `allow_user_agents`, `deny_user_agents` | A part of the user agent, in any case. |
| `allowed_domains` | The host of the `Referer`. `example.com` covers `play.example.com` too. |
| `require_token`, `token_secret` | A play token of the server or of the policy. |

[`policies`](../reference/config.md#policies) lists the limits of each key.
A `PUT` replaces the whole policy, so send every rule that you want to keep.

> **Caution:** A viewer writes its own `User-Agent` and `Referer`. Those rules keep honest players and websites out, and stop nobody who sets the header. Use the address, or a token, against anyone else.

### Give the policy to a stream

Name the policy in the stream, or in a template whose streams it is for:

```yaml fragment
policies:
  - code: office
    allow_ips: ["192.0.2.0/24"]
templates:
  - name: internal
    outputs:
      hls: true
    playback_policy: office
streams:
  - name: cam1
    inputs:
      - url: rtsp://camera.example.net/stream1
    outputs:
      hls: true
      rtsp: true
    playback_policy: office
  - name: cam2
    template: internal
    inputs:
      - url: rtsp://camera.example.net/stream2
  - name: lobby
    template: internal
    playback_policy: ""
    inputs:
      - url: rtsp://camera.example.net/stream3
```

`cam2` takes the policy from its template, and `lobby` turns it off with `""`.
The runtime streams of a template take its policy too.
An edit of `playback_policy` alone answers `outputs`: it changes the stream in place, and nothing restarts.

### Know how a request is judged

The policy covers HLS, DASH, HTTP-TS, RTMP, RTSP, SRT and the recordings under `/dvr/`, under every name the stream plays under.
It does not cover the stream's pushes, a `copy://` input of another stream, or the thumbnail of the API.

The server judges a request in this order, and the first refusal is the reason:

1. The policy does not exist: `unknown_policy`.
2. `deny_ips` holds the address: `ip_denied`.
3. The policy has a country rule and the server has no country database: `geoip_unavailable`.
4. `deny_countries` holds the country, then `deny_user_agents` matches: `country_denied`, `user_agent_denied`.
5. An allow list does not match, in the order address, country, user agent, website: `ip_not_allowed`, `country_not_allowed`, `user_agent_not_allowed`, `domain_not_allowed`.
6. The token check, described below: `missing`, `invalid`, `expired`.
7. The viewer was kicked in the last 60 seconds: `held`.

Every allow list that is set must match. What a request does not carry never matches a list, so an allow list refuses it and a deny list lets it pass:

- An SRT request has no user agent. The user agent of an RTMP player is its `flashVer`.
- Only an HTTP request has a `Referer`, so `allowed_domains` refuses every RTMP, RTSP and SRT player. It also refuses an HTTP player that sends none, such as VLC. A redirect to a recorded range keeps the `Referer` of the page, so a page of an allowed website can open a recording.
- An address that the database does not know has no country.

### Set up country rules

Put the database where the server can read it, and name it in the config:

```yaml fragment
sessions:
  geoip_db: /var/lib/openstreamer/geoip/country.mmdb
policies:
  - code: vn-only
    allow_countries: [VN]
```

The server reads the whole file into memory. To update it, replace the file and reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

Replace the file with a move, `mv`, from the same file system, so that the server never reads half a file.

A country rule without `sessions.geoip_db` is refused with 422.
A reload that cannot read the file is refused too, and the database in force stays.

> **Warning:** When the server starts and cannot read the file, every policy with a country rule refuses every viewer with `geoip_unavailable`, a deny list included. `load_errors` in `GET /api/v1/config/status` holds the reason. Fix the file, then reload.

### Require a token

With `require_token: true` a viewer needs a play token. The policy may have a secret of its own, which signs tokens for the streams of that policy alone:

```sh
openssl rand -hex 32
```

```yaml fragment
policies:
  - code: members
    require_token: true
    token_secret: <token-secret>
```

The secret is write-only: a response shows it as `xxxxx`, and a `PUT` that sends `xxxxx` back keeps it.
Without a `token_secret`, the policy takes the server's tokens only, and needs `sessions.token_secret`.

Two kinds of token exist: a token of the server, which [Require play tokens](require-play-tokens.md) mints, and a token of the policy.
What the stream asks for depends on its `outputs.play_auth` too:

| The stream has | A viewer needs |
|---|---|
| No `play_auth`, and a policy without `require_token` | No token. |
| A policy with `require_token` | A server token or a token of the policy. |
| `play_auth`, and any policy or none | A server token. A token of the policy alone is refused. |

The rules of the policy come first in each case.

### Sign a policy token

On the server's host, `sign-token` signs one with the secret in the config file:

```sh
openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream cam1 -ttl 4h -policy members
```

Your own backend can sign them too, without the server. The format is the one of Open Streamer v1, so a backend written for v1 keeps working:

- `exp` is the expiry in Unix seconds.
- The signature is HMAC-SHA256 of the stream's name, `|` and `exp`, keyed by the policy's `token_secret`.
- The token is `exp`, a dot, and the signature in base64url without padding.

```sh
SECRET='<token-secret>'
stream=cam1 exp=$(( $(date +%s) + 4*3600 ))
mac=$(printf '%s|%s' "$stream" "$exp" | openssl dgst -sha256 -hmac "$SECRET" -binary | basenc --base64url | tr -d =)
echo "$exp.$mac"
```

> **Caution:** `-hmac` puts the secret on the command line of `openssl`, where other users of the host can read it in the list of processes. On a shared host, use `sign-token`.

- Sign the stream's own name, `cam1`, also for a viewer of a rendition such as `cam1_720`.
- The token stays valid for 60 seconds past `exp`, to allow for clocks that differ. The session it opened ends then, with the reason `token_expired`.
- A token names no policy and has no ID. A new `token_secret` revokes every token that the old one signed.

Give it to the player as `token=` in the address, as a server token: `http://media.example.net:8080/live/cam1/hls/index.m3u8?token=<token>`.
[Outputs](../reference/outputs.md#play-tokens) lists the address of each output.
Over HLS and DASH the server writes the token into every address of the playlist, so the player needs it on the first one only.

### Edit a policy while viewers watch

An edit restarts no stream:

- HLS, DASH and recordings: every request is judged, so a viewer that is no longer admitted gets 403 at its next one.
- HTTP-TS, RTMP, RTSP and SRT: the server judges the open sessions again within about a second, by address, country, and `require_token` for a session without a token. It ends a refused session with the reason `policy`.
- The user agent and the website are judged only when a session opens, because the server never stores them.
- A new `token_secret` ends the sessions that hold a token of the old one, with the reason `auth`. Sessions on server tokens go on.
- Looser rules end no session. A viewer on a token of the policy plays on when you turn `require_token` off, with the `token_secret` kept or removed, or when the stream moves to a policy that asks for no token.
- A new `sessions.token_secret` ends, with the reason `auth`, the sessions that hold a server token of the old one, on every stream whose policy has `require_token`. Sessions on a token of the policy go on.

A new country database counts as an edit.

### Delete a policy

```sh
curl -u <user>:<password> -X DELETE -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/policies/office
```

It answers 204. While a stream or a template of the config names the policy, it answers 409 `policy_in_use`, and `errors` names them: `["stream cam1","template internal"]`. The list stops at 100 names, the streams first, and a longer one ends with `and N more`.
Take the policy off them first, or remove both in one edit of the config.

## Check it worked

1. Read who uses the policy, and what it refused since the server started or the policy was created:

   ```sh
   curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/policies/office/status | jq
   ```

   `streams` holds the streams that run under the policy, runtime streams included, and `templates` the templates that name it. `refused` counts the refused play requests for each reason. A session that an edit ended is not in it: `openstreamer_sessions_revoked_total` counts it, with the reason `policy` or `auth`.
2. Ask for the stream as a viewer that the policy refuses. The example policy denies the user agent `curl`:

   ```sh
   curl -s -o /dev/null -w '%{http_code}\n' http://media.example.net:8080/live/cam1/hls/index.m3u8
   ```

   It prints `403`, and one count under `refused` is higher than before.
3. Play the stream as a viewer that the policy admits.

## Troubleshooting

A refusal tells the viewer nothing of why: HTTP and RTSP answer 403, SRT rejects the caller, and RTMP answers as for a stream that does not exist.
Nothing is logged about it. The reason is in three places:

| Where | What it shows |
|---|---|
| `GET /api/v1/policies/{code}/status` | `refused`: the play requests that the policy refused, by reason. |
| [Metrics](../reference/metrics.md#play-sessions-and-tokens) | `openstreamer_policy_refused_total`, by policy and reason, and `openstreamer_play_refused_total`, by output, where the reasons of a rule are all `policy`. |
| The event `session.refused` | A refusal, with the stream, the output, the client's address, the policy and the reason. Its rate is limited, so use the metrics to count refusals. [Events](../reference/events.md#session-events) gives the limit. |

`session.refused` is opt-in, so name it. Follow it while a viewer tries again:

```sh
curl -sN -u <user>:<password> 'http://127.0.0.1:8081/api/v1/events?types=session.refused'
```

| Reason | Usual cause |
|---|---|
| `ip_denied`, `ip_not_allowed` | Behind a proxy, every viewer has the proxy's address. Set `sessions.trusted_proxies`. |
| `country_denied`, `country_not_allowed` | The database places the address in another country, or does not know it. A private address has no country. |
| `geoip_unavailable` | The server could not read `sessions.geoip_db` at its start. |
| `user_agent_denied`, `user_agent_not_allowed` | The player sends another user agent, or none. |
| `domain_not_allowed` | The page is on another website, or the player or the page's referrer policy leaves the `Referer` out. |
| `missing` | The address has no `token=`. |
| `invalid` | The token is for another stream, or another secret signed it, or it is a policy token on a stream with `play_auth`. |
| `expired` | The token is past its expiry. Sign one that outlives the viewing. |

**The write answers 422 and names `require_token`.**
The policy has no `token_secret` and the config has no `sessions.token_secret`. Set one of them.

**A viewer inside the allowed network is refused with `ip_not_allowed`.**
The viewer may connect over IPv6. Add its IPv6 network to `allow_ips`.

## See also

- [Config file](../reference/config.md#policies) has the entry of each key.
- [The policy routes](../reference/api.md#put-api-v1-policies-code) of the API.
- [Security model](../concepts/security-model.md#playback-policies) says what a policy protects from.
- [Use templates](use-templates.md) gives one policy to many streams.
