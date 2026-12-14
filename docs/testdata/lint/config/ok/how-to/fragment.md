---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

```yaml fragment
templates:
  - name: cams
    outputs:
      hls: true
streams:
  - name: demo
    template: cams
    inputs:
      - url: https://example.net/live/a.m3u8
```
