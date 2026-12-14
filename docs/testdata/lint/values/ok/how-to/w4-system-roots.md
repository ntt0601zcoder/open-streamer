---
title: A fixture
description: A fixture page of the docs lint.
type: how-to
---

A mount's `path` may not be `/etc`, `/sys`, `/proc`, `/boot`, `/dev`, `/run` or `/root`.

The server refuses a mount at /etc, at /proc and at /root.

```text
/etc
/sys
/proc
/boot
/dev
/run
/root
```
