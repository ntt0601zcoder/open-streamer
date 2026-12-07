---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

A response shows the input as `rtsp://<user>:xxxxx@camera.example.net/stream1`.

```json
{"inputs": [{"url": "rtsp://<user>:xxxxx@camera.example.net/stream1"}]}
```

```sh
ffprobe "rtsp://$CAM_USER:xxxxx@camera.example.net/stream1"
```
