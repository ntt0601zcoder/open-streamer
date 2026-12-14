---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

```yaml config
version: 1
server:
  http:
    listen: ":8080"
users:
  - name: ops
    role: editor
    password: <password-hash>
streams:
  - name: <stream>
    inputs:
      - url: https://example.net/live/a.m3u8
    outputs:
      hls: true
```
