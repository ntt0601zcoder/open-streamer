---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

```yaml other
password: <password-hash>
url: rtmp://<user>:<password>@192.0.2.1/live
headers:
  Authorization: <header-value>
```

```sh
curl -u <user>:<password> http://127.0.0.1:8081/api/v1/config
curl -u <user> http://127.0.0.1:8081/api/v1/config
curl -H 'Authorization: Bearer <token>' http://127.0.0.1:8081/api/v1/me
sudo -u openstreamer openstreamer hash-password
ffplay 'http://127.0.0.1:8080/live/demo/hls/index.m3u8?token=<token>'
ffplay "http://127.0.0.1:8080/live/demo/hls/index.m3u8?token=$TOKEN"
```

```http
HTTP/1.1 401 Unauthorized
WWW-Authenticate: Basic realm="openstreamer"
```

A play URL takes `?token=`, and a hash starts with `pbkdf2-sha256`; a digest is `<sha256>`.
