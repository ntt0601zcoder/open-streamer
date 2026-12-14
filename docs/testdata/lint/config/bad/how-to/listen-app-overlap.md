---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

```yaml fragment
server:
  rtmp:
    listen: ":1935"
templates:
  - name: cams
    prefixes: [cams]
    max_streams: 10
    inputs:
      - url: publish://
streams:
  - name: demo
    inputs:
      - url: rtmp://0.0.0.0:1935/cams/key?mode=listen
```
