---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

The config is `/etc/openstreamer/openstreamer.yaml`, the data `/var/lib/openstreamer`, and the media `/srv/media/movies`.

```sh
sudo install -m 0755 bin/openstreamer /usr/local/bin/
sudo cp -r lib /usr/local/lib/openstreamer/lib
sudo cp openstreamer.service /etc/systemd/system/openstreamer.service
openstreamer hash-password < /dev/null
curl http://127.0.0.1:8081/api/v1/streams
```

Play `/live/<stream>/hls/index.m3u8`; read `/docs`, `/docs/`, `/console`, `/metrics`, `/healthz` and `/debug/pprof/`, or `/` alone.

Relative paths such as `bin/openstreamer` and [the config](../reference/config.md) are fine, and so is TCP/UDP.
