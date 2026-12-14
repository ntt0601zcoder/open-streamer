---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

A publisher of a template connects to `<prefix>/<seg>?token=<token>` or `<app>/<name>#t`.
In prose the route is \<prefix\>/\<seg\>.
A response shows `rtsp://<user>:xxxxx@camera.example.net/stream1`.
A VOD input is `<mount>://<path>`, and a file is `file:///srv/media/film.mp4`.

Add `?secrets=1`, as in `("?secrets=1")`. A span in two backticks: ``curl "http://127.0.0.1:8081/api/v1/config?secrets=1"``. The rewrite appends (`token=<token>`).

```sh
tool --token=<token> --stream demo
tool -token='<token>'
tool --token "$TOKEN" --stream demo
mysql --password <password> -u ops
tool login --password-stdin --token-ttl 60 registry.example.net
mysql --password \
  -u ops
openssl req -x509 -newkey rsa:2048 -nodes -keyout /etc/openstreamer/tls/key.pem -out /etc/openstreamer/tls/cert.pem
curl "http://127.0.0.1:8081/api/v1/config?secrets=1"
curl 'http://127.0.0.1:8081/api/v1/config?secrets=1' -o /dev/null
curl -d '{"password": null}' http://127.0.0.1:8081/healthz
curl -d '{"name":"ops","password":"<password>"}' http://127.0.0.1:8081/healthz
_PASSWORD=$PW
```

```yaml other
password: "$(cat /etc/openstreamer/admin.pw)"
secret: ""  # none
target: {name: ops, secret: <hook-secret>} # a flow mapping
targets: [{secret: <hook-secret>}, {secret: xxxxx, name: ops}]
```

```json
{"password":"<password>","name":"ops"}
{"password": null, "name": "ops"}
{"url":"rtmp://example.net/live/a?token=<token>","timeout_sec":5}
```

```go
// A comment, and a build line.
//go:build linux
```
