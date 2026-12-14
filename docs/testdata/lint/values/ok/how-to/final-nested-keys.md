---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

Each form here is the nearest one to a failing fixture of the key rule that passes: the value is the mask, a placeholder or a shell variable.

The body is `{"sessions":{"token_secret":"<token-secret>"}}`, and a response shows `{"sessions":{"token_secret":"xxxxx"}}`.
A stream may set `outputs: {srt_passphrase: <srt-passphrase>}`.

```json
{"outputs":{"srt_passphrase":"xxxxx"}}
{"outputs":{"srt_passphrase":"<srt-passphrase>"}}
{"streams":[{"srt_passphrase":"xxxxx"}]}
{"outputs": {"srt_passphrase": "<srt-passphrase>"}}
{"outputs":{"srt_passphrase":null}}
```

```text
{"name":"demo","sessions":{"token_secret":"$SECRET"}}
sessions: {token_secret: ${SECRET}}
```

```yaml other
{"targets":[{"secret":"<hook-secret>"}]}
target: {secret: xxxxx, name: ops}
targets: [{secret: <hook-secret>}]
users: [{password: <password-hash>, name: ops}]
password: "$(</etc/openstreamer/admin.pw)"
password: "$($HASH_COMMAND)"
```

```sh
curl -d '{"outputs":{"srt_passphrase":"<srt-passphrase>"}}' http://127.0.0.1:8081/api/v1/streams/demo
```
