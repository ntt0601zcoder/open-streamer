---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

Use `192.0.2.10:1935`, `[2001:db8::1]:8554`, `233.252.0.1`, `198.51.100.7` and `203.0.113.9`.

```yaml other
listen: "0.0.0.0:8080"
rtsp: "[::]:8554"
loop: ["127.0.0.1", "::1", localhost]
trusted_proxies: [192.0.2.0/24, 2001:db8::/48]
```

Versions such as v2.0.0 and 1.26.11 are no addresses, nor is 12:30:45.
