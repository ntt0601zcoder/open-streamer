---
title: A fixture
description: A fixture page of the docs lint.
type: reference
---

### `POST /api/v1/streams/{name}/tokens`

| Property | Type | Meaning |
|---|---|---|
| `token` | string | The minted token. |
| `token_id` | string | Its ID. |
| `srt_passphrase` | string | Write-only. |

The response holds `token` (string) and `token_expires_at` (string, RFC 3339).
