---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

```yaml other
headers:
  Authorization: "Bearer <token>"
  X-Api-Key: '<header-value>'
sessions:
  token_secret: <token-secret>
  max_token_ttl_sec: 86400
outputs:
  srt_passphrase: "<srt-passphrase>"
  play_auth: true
server:
  api:
    cors:
      credentials: false
  tls:
    key_file: /etc/openstreamer/tls/privkey.pem
# the token: is written in a comment
```

```json
{"headers":{"Authorization":"Bearer ${TOKEN}"}, "password": "<password>"}
```

```sh
TOKEN=$(openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream demo -ttl 1h)
ffplay "srt://192.0.2.10:9000?streamid=play/demo&passphrase=<srt-passphrase>"
ffplay "http://127.0.0.1:8080/live/demo/hls/index.m3u8?token=${TOKEN}"
curl -u "$OS_USER:$OS_PASSWORD" http://127.0.0.1:8081/api/v1/me
ffmpeg -i rtmp://$OS_USER:$OS_PASSWORD@192.0.2.1/live/x -f null -
```

Pull `<mount>://film.mp4`, `movies://film.mp4` or `file:///srv/media/film.mp4`; see https://example.net/home/x.

> **Note:** pull it like this:
>
> ```sh
> ffmpeg -i rtmp://cdn.example.net/live/x -f null -
> ```
