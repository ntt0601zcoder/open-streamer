---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

A query that holds the key secrets is refused: ?secrets=1 is gone, since secrets are write-only.
The same holds for `?secrets=0`, `?secrets=true` and `?secrets=false`.

```sh
curl 'http://127.0.0.1:8081/api/v1/config?secrets=1'
curl "http://127.0.0.1:8081/api/v1/streams?secrets=0&token=false"
```
