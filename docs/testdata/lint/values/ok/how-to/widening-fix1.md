---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

A publisher of a template connects to `<prefix>/<seg>`, with a token to `<app>/<name>?token=<token>`.
A playlist is at `/live/<stream>/index.m3u8`, and a resolved stream at `/api/v1/streams/<name>/resolved`.
The media files are in /srv/media/. A stream has video and/or audio.
The API's document names the same route `/api/v1/streams/{name}/resolved`.

The playlist rewrite appends `token=`. The "token=" parameter is in every URI.

Pull from `rtsp://<user>:<password>@camera.example.net/s?x=1#t`.

```sh
#!/bin/sh
export OPENSTREAMER_ADMIN_PASSWORD="<password>"
export OPENSTREAMER_ADMIN_PASSWORD='<password>'
PASSWORD="$PW"
PASSWORD=""
PASSWORD="$(cat /etc/openstreamer/admin.pw)"
TOKEN=`openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream demo -ttl 1h`
curl "http://127.0.0.1:8081/live/demo/index.m3u8?token=<token>"
curl -o /dev/null http://127.0.0.1:8081/healthz
ls ${MEDIA}/films ./films ../films
```

```yaml other
password: <password-hash>  # the output of hash-password
secret: '<hook-secret>'
srt_passphrase: "<srt-passphrase>"
target: {secret: <hook-secret>, name: ops}
```

```json
{"password":"<password>","name":"ops"}
{"token": null, "name": "ops"}
```

```text
</MPD>
```
