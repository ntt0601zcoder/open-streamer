---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

Each form here is the nearest one to a failing fixture of the option rule that passes: the value is a placeholder, a shell variable, or no secret at all.

Run tool -v --password <password> on the server, or `docker login -q --password "$PW"`.
Publish with `tool -v --stream-key $KEY`, and name a key file with `tool --key /etc/openstreamer/tls/key.pem`.

```sh
tool --verbose --password <password>
tool --verbose --password "$PW"
tool --token --password <password>
tool --rm --token $TOKEN
tool --api-key <token>
tool -v --api-key "$KEY"
tool --verbose --secrets 1
tool --verbose --password-stdin
tool -v --token-ttl 60
tool --key /etc/openstreamer/tls/key.pem
tool -v --password \
  -u ops
```

```text
mysql -v --password <password> -u ops
```

```yaml other
command: tool --rm --token <token>
```

```json
{"command": "ffmpeg -y -passphrase <srt-passphrase> -i x"}
```
