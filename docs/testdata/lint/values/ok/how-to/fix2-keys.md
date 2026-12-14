---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

```yaml other
tokens: [a, b]
key: /etc/openstreamer/tls/key.pem
password_file: /etc/openstreamer/prometheus.pw
token_secret: ${TOKEN_SECRET}
srt_passphrase: xxxxx
secret: |
  <hook-secret>
tokens_list:
  - id: s1
password:
  <password-hash>
secret_size: 32
max_token_ttl_sec: 86400
credentials: false
```

```json
{"tokens": [{"id": "s1"}], "token": "<token>"}
```

```sh
TOKEN=$(openstreamer sign-token -config /etc/openstreamer/openstreamer.yaml -stream demo -ttl 1h)
```
