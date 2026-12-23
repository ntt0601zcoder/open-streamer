---
title: API
description: Every route of the REST API.
type: reference
audience: [operators, developers]
edit: https://github.com/ntt0601zcoder/open-streamer/blob/main/internal/api/openapi.json
---

This page lists every route of the API listeners, `server.api.listen` and `server.api.tls_listen`. It is generated from the server's OpenAPI document, which `GET /api/v1/openapi.json` serves. The schemas that the tables name are in that document.

[Use the API](../how-to/use-the-api.md) shows how to send credentials, make a write conditional and read an error.

Each route names the role it needs. A viewer's route takes a viewer or an editor, and an editor's route takes an editor only. A user of the token role may call only the routes that say so.

## `/api/v1/assets`

### `GET /api/v1/assets`

**Role:** viewer

Every asset, sorted by name.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The assets. |  | `application/json`: object |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

Properties of the 200 `application/json` body:

| Property | Type | Required | Description |
|---|---|---|---|
| `assets` | array of `Asset` | yes | The assets, sorted by name. A file that is not a regular file, has no asset name, or is over its kind's limit is not listed. |

### `GET /api/v1/assets/{name}`

**Role:** viewer

One asset's file.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9_-]{0,63}\.(png\|jpg\|jpeg\|ttf\|otf)$` | The asset's name: an image (.png, .jpg, .jpeg) or a font (.ttf, .otf), lower case. A name no asset can have is a 404, and the server is not asked. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The bytes, streamed. Content-Type is the asset's type, Content-Disposition is attachment, Cache-Control is no-cache; Range requests are served. | `ETag` | `font/otf`, `font/ttf`, `image/jpeg`, `image/png`: string (binary) |
| 304 | If-None-Match holds the asset's ETag. |  |  |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 413 | too\_large: the body is over the limit (an asset: 1048576 bytes for an image, 25165824 for a font; a VOD file: 34359738368 bytes). |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `PUT /api/v1/assets/{name}`

**Role:** editor

Create or replace one asset.

The body is checked (an image must decode as the format its name says, a font must be a single sfnt face that the font probe accepts) and stored whole: a reader sees the old bytes or the new ones. Every stream with a supervisor that names the asset is given the new bytes, and every stream left stopped that names it is tried again. At most 2 uploads run at once: an upload waits up to 30 s for a slot. Once it has one, its body must arrive within 30 s plus 1 s per 256 KiB of its kind's limit (34 s for an image, 126 s for a font).

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9_-]{0,63}\.(png\|jpg\|jpeg\|ttf\|otf)$` | The asset's name: an image (.png, .jpg, .jpeg) or a font (.ttf, .otf), lower case. A name no asset can have is a 404, and the server is not asked. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | no | string | One tag, exactly as an ETag header gave it, or \*: the write is refused with 412 when the asset has another tag, and also when it does not exist. The header is compared as one exact strong tag, so a list of tags or a weak tag (W/"…") answers 412, even when it names the asset's tag. The tag is cached by the file's identity, size and modification time: a file edited in place by hand, at the same size within one tick of the file system's clock, can keep its old tag, and a write with that tag is then accepted (hand edits are outside the API's contract). |
| `If-None-Match` | header | no | string, one of `*` | Only \*: the upload is refused with 412 when the asset exists. Any other value is a 400. |

**Request body** (required)

The file's bytes: at most 1048576 for an image, 25165824 for a font. A larger Content-Length is refused before the body is read.

| Content type | Schema |
|---|---|
| `application/octet-stream` | string (binary) |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The asset was replaced. | `ETag` | `application/json`: `AssetPut` |
| 201 | The asset was created. | `ETag` | `application/json`: `AssetPut` |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 412 | precondition\_failed: the If-Match header does not match; for an asset upload, also If-None-Match: \* on an asset that exists. For a VOD upload, also If-None-Match: \* on a file that exists. |  | `application/json`: `Error` |
| 413 | too\_large: the body is over the limit (an asset: 1048576 bytes for an image, 25165824 for a font; a VOD file: 34359738368 bytes). |  | `application/json`: `Error` |
| 415 | unsupported\_media\_type: the Content-Type is not the one the route takes. |  | `application/json`: `Error` |
| 422 | invalid\_config: the config that would result is invalid, or it names a media listener's address that cannot be bound (the error starts with the key, as server.rtmp.listen); nothing of the edit is applied and the listener in force stays. invalid\_spec: the stream cannot run on this server (for one, it turns on rtmp, rtsp or srt while that server.\*.listen is empty, also when the same edit empties it); it takes precedence over conflict. errors lists every one. invalid\_asset (an asset upload): the bytes are not what the name says; message says why. invalid\_vod\_file (a VOD upload): the first bytes are not of the file's type; message says why. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |
| 507 | assets\_full: the assets directory would hold more than 256 files or 536870912 bytes. vod\_full (a VOD upload): the file system of the mount is full or over its quota. |  | `application/json`: `Error` |

### `DELETE /api/v1/assets/{name}`

**Role:** editor

Delete one asset.

Refused while a stream or a template names the asset (asset\_in\_use) or while the config holds entries the start skipped (config\_invalid\_entries).

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9_-]{0,63}\.(png\|jpg\|jpeg\|ttf\|otf)$` | The asset's name: an image (.png, .jpg, .jpeg) or a font (.ttf, .otf), lower case. A name no asset can have is a 404, and the server is not asked. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | no | string | One tag, exactly as an ETag header gave it, or \*: the write is refused with 412 when the asset has another tag, and also when it does not exist. The header is compared as one exact strong tag, so a list of tags or a weak tag (W/"…") answers 412, even when it names the asset's tag. The tag is cached by the file's identity, size and modification time: a file edited in place by hand, at the same size within one tick of the file system's clock, can keep its old tag, and a write with that tag is then accepted (hand edits are outside the API's contract). |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 204 | The asset is gone. |  |  |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 412 | precondition\_failed: the If-Match header does not match; for an asset upload, also If-None-Match: \* on an asset that exists. For a VOD upload, also If-None-Match: \* on a file that exists. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/config`

### `GET /api/v1/config`

**Role:** editor

The whole config file, masked.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The YAML text as last loaded, reloaded or written, with every stream secret masked as xxxxx (a URL's credentials, an SRT passphrase, and the URLs in comments), and sessions.token\_secret, every policy's token\_secret and every user's password hash masked too; a PUT that sends it back keeps the stored secrets. The paths of the host are shown as written. The ETag is a keyed tag of the stored text, which changes when the server restarts. | `ETag` | `application/yaml`: string, length at most 4194304 |
| 304 | If-None-Match holds the config's ETag. |  |  |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `PUT /api/v1/config`

**Role:** editor

Replace the whole config file.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | yes | string | The config's ETag, one tag exactly as GET /api/v1/config returned it; 428 without it, 412 when the config has another. A list of tags, a weak tag (W/) and \* never match. |

**Request body** (required)

The YAML text, at most 4194304 bytes. A stream's input URL, push URL or srt\_passphrase that holds xxxxx keeps the secret the stored entry of the same name holds for it, a sessions.token\_secret that is xxxxx keeps the stored one, a policy's token\_secret that is xxxxx keeps the stored one of the policy of that code, and a user's password that is xxxxx keeps the stored hash of the user of that name; each is refused (422) when there is none; a text without a mask is written byte for byte as sent.

| Content type | Schema |
|---|---|
| `application/yaml` | string, length at most 4194304 |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The config was written, its masks resolved, and applied. | `ETag` | `application/json`: `ApplyResult` |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 412 | precondition\_failed: the If-Match header does not match; for an asset upload, also If-None-Match: \* on an asset that exists. For a VOD upload, also If-None-Match: \* on a file that exists. |  | `application/json`: `Error` |
| 413 | too\_large: the body is over the limit (an asset: 1048576 bytes for an image, 25165824 for a font; a VOD file: 34359738368 bytes). |  | `application/json`: `Error` |
| 415 | unsupported\_media\_type: the Content-Type is not the one the route takes. |  | `application/json`: `Error` |
| 422 | invalid\_config: the config that would result is invalid, or it names a media listener's address that cannot be bound (the error starts with the key, as server.rtmp.listen); nothing of the edit is applied and the listener in force stays. invalid\_spec: the stream cannot run on this server (for one, it turns on rtmp, rtsp or srt while that server.\*.listen is empty, also when the same edit empties it); it takes precedence over conflict. errors lists every one. invalid\_asset (an asset upload): the bytes are not what the name says; message says why. invalid\_vod\_file (a VOD upload): the first bytes are not of the file's type; message says why. |  | `application/json`: `Error` |
| 428 | precondition\_required: the If-Match header is required. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/config/status`

**Role:** viewer

The state of the config and of the file.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The state. |  | `application/json`: `ConfigStatus` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/events`

### `GET /api/v1/events`

**Role:** viewer

The live event feed.

A text/event-stream of the server's events, the same JSON a webhook receives. Each event is the lines id: \<event id\>, event: \<type\> and data: \<the event's JSON\>, then an empty line. A reset frame, event: reset and data: {} with no id, comes first when the resume point is from another boot or older than the oldest event the feed holds: the client then refetches what it shows. A comment line, : keep-alive, comes every 15 s. The feed resumes after last\_id, else after the Last-Event-ID header; the query wins when both are sent. It ends when the client goes, when the client falls 256 frames behind, at the heartbeat after the users section was replaced (the client signs in again), at the heartbeat after the sign-in whose token opened it ended (a sign-out or a limit), and when the server stops. While it is open, a feed that a sign-in token opened counts as a use of that sign-in at each heartbeat. At most 16 feeds are open, 4 per user. The answer has Cache-Control: no-store and X-Accel-Buffering: no.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `types` | query | no | string, default `*` | A comma list of event types (stream.created), families (stream.\*) and \*, which takes every type but the opt-in session.\*; \* when absent or empty. |
| `last_id` | query | no | string, length at most 64 | The ID of the last event the client received: the feed resumes after it. It wins over Last-Event-ID. |
| `Last-Event-ID` | header | no | string, length at most 64 | The resume point, as an EventSource sends it, when last\_id is not sent. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The feed, until it ends. |  | `text/event-stream`: string |
| 400 | bad\_request: a query key other than types and last\_id, a key given twice, a types entry that is not an event type or family (named by its position, never quoted), a last\_id or Last-Event-ID over 64 bytes, or a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: the server has no event feed. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/login`

### `POST /api/v1/login`

**Role:** viewer. A user of the token role may call it too.

Sign in: open a sign-in and get its token.

Opens a sign-in for the user whose name and password the request carries as HTTP Basic credentials, of any role, and answers its token. The client then sends that token in the Authorization header, with the Bearer scheme, in place of the name and password, on every route, with the same role and the same streams list, and need not keep the password. The token is 32 random bytes, new at every sign-in. The server keeps only a keyed hash of it, in memory: a restart of the server ends every sign-in. A sign-in ends in one of five ways. By POST /api/v1/logout. After 12 hours without a use (idle\_sec): every request that presents the token is a use, whatever its answer, a page's own polling included, and so is each heartbeat of an event feed the token opened, so a sign-in in use lasts until its other limit. 7 days after it was opened, whatever its use (expires\_at). When a user has 16 sign-ins, or the server 256, and one more is opened: the one unused the longest ends. And at once when the user's password hash, role or streams list changes or the user is removed, by an edit of the config or a reload: a new hash of the same password counts as a change, and a list in another order does not. Only the name and password open a sign-in: a request that presents a sign-in token here is a 403. The request has no body. The answer is the only response that ever holds a sign-in token: it has Cache-Control: no-store, the server sets no cookie, and nothing of the token is logged. Keep the token out of URLs: the server never reads one from a query. A wrong name or password is a failed login as on every route (401, then 429).

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The sign-in. |  | `application/json`: `SignedIn` |
| 400 | bad\_request: a request without X-Requested-By, or a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: the request presented a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: too many logins are waiting, or the users changed while the password was verified, each with Retry-After: 1: sign in again. Also: the server is stopping, or the request was cancelled. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/logout`

### `POST /api/v1/logout`

**Role:** viewer. A user of the token role may call it too.

Sign out: end the sign-in of the token that calls.

Ends the sign-in whose token the request presents in its Authorization header, and no other: the user's other sign-ins live on. The token is dead at once, and an event feed it opened ends within 15 s. It is safe to repeat: a well-formed sign-in token that is no live sign-in's, because it was signed out, ended at a limit or was never issued, is answered 204 too, on this route only. A Bearer credential that is no sign-in token is a 401. A request with a name and password has no sign-in to end: with the right ones it is a 204 that ends nothing.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 204 | The sign-in is ended, or there was none to end. |  |  |
| 400 | bad\_request: a request without X-Requested-By, or a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/me`

### `GET /api/v1/me`

**Role:** viewer. A user of the token role may call it too.

The signed-in user, the version and the media endpoints.

Who the credentials, a name and password or a sign-in token, belong to and what a client needs to build play URLs: the user's name, role and mint list (streams: null when the user has none, always null for a viewer), the server's version, and the bound ports of the media listeners that are on with the apps of the shared servers, as they are in force: an edit of the config that moves a listener or changes an app changes them. A user of the token role may call it too. The endpoints hold ports only, never an address or a path: a client puts them after the host it reached the API at, which is wrong behind a reverse proxy or when a media listener binds another interface than the API.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The user's document. |  | `application/json`: `Me` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/openapi.json`

### `GET /api/v1/openapi.json`

**Role:** viewer

This document.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The OpenAPI document. |  | `application/json`: object |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/policies`

### `GET /api/v1/policies`

**Role:** viewer

Every playback policy.

The policies in force, the config's policies section without the entries the start left out, by code. A token\_secret that is set reads xxxxx, for every role.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The policies. |  | `application/json`: `PolicyList` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/policies/{code}`

**Role:** viewer

One playback policy.

The policy, its token\_secret read as xxxxx when set, with its ETag. The tag is of the stored policy, the secret included, and keyed per process: a change of the secret alone changes it, and it tells nothing of the secret.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `code` | path | yes | string, pattern `^[A-Za-z0-9_-]{1,64}$` | The policy's code. A code no policy can have is a 404. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The policy. | `ETag` | `application/json`: `Policy` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no such policy, or a code no policy can have. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `PUT /api/v1/policies/{code}`

**Role:** editor

Create or replace one playback policy.

The edit is written to the config file's policies section and applied; the whole resulting config is judged. A policy edit restarts no stream. The policy's own rules, its compact JSON encoding of at most 65536 bytes included, and the rules across sections (a country rule needs sessions.geoip\_db, require\_token needs token\_secret or sessions.token\_secret, at most 100 policies) are answered 422 invalid\_config.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `code` | path | yes | string, pattern `^[A-Za-z0-9_-]{1,64}$` | The policy's code. A code no policy can have is a 404. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | no | string | One tag, exactly as an ETag header gave it, or \*: the write is refused with 412 when the policy has another tag, and also when no policy of the code is in force. A list of tags and a weak tag (W/) never match. |

**Request body** (required)

The policy's document, at most 131072 bytes; unknown fields are refused. Its code may be left out, and otherwise must be the path's. A token\_secret of xxxxx keeps the stored policy's secret, and is refused (422) when there is none.

| Content type | Schema |
|---|---|
| `application/json` | `Policy` |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The policy was replaced, or nothing differed. | `ETag` | `application/json`: `PutPolicyResult` |
| 201 | The policy was created. | `ETag` | `application/json`: `PutPolicyResult` |
| 400 | bad\_request: the body is not one policy document, or its code is not the path's. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no such policy, or a code no policy can have. |  | `application/json`: `Error` |
| 409 | config\_changed: the config file was edited by hand; reload first. |  | `application/json`: `Error` |
| 412 | precondition\_failed: If-Match is neither \* nor the policy's ETag, or names a policy that is not in force. |  | `application/json`: `Error` |
| 413 | too\_large: the body is over 131072 bytes. A policy over 65536 bytes encoded is a 422. |  | `application/json`: `Error` |
| 415 | unsupported\_media\_type: the Content-Type is not the one the route takes. |  | `application/json`: `Error` |
| 422 | invalid\_config: the config that would result is invalid, or it names a media listener's address that cannot be bound (the error starts with the key, as server.rtmp.listen); nothing of the edit is applied and the listener in force stays. invalid\_spec: the stream cannot run on this server (for one, it turns on rtmp, rtsp or srt while that server.\*.listen is empty, also when the same edit empties it); it takes precedence over conflict. errors lists every one. invalid\_asset (an asset upload): the bytes are not what the name says; message says why. invalid\_vod\_file (a VOD upload): the first bytes are not of the file's type; message says why. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `DELETE /api/v1/policies/{code}`

**Role:** editor

Delete one playback policy.

Refused while a configured stream or a template names the policy in its own document (policy\_in\_use). An entry that the start left out of the config is not looked at for that. While the config still holds such an entry after the delete, the answer is 422 invalid\_config with its errors, and nothing is deleted.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `code` | path | yes | string, pattern `^[A-Za-z0-9_-]{1,64}$` | The policy's code. A code no policy can have is a 404. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | no | string | One tag, exactly as an ETag header gave it, or \*: the write is refused with 412 when the policy has another tag, and also when no policy of the code is in force. A list of tags and a weak tag (W/) never match. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 204 | The policy is gone. |  |  |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no such policy, or a code no policy can have. |  | `application/json`: `Error` |
| 409 | policy\_in\_use: configured streams or templates name the policy; errors lists each as stream \<name\> or template \<name\>, sorted, the streams first; the list stops at 100 names, and a longer one then ends with "and N more". config\_changed: the config file was edited by hand; reload first. |  | `application/json`: `Error` |
| 412 | precondition\_failed: If-Match is neither \* nor the policy's ETag, or names a policy that is not in force. |  | `application/json`: `Error` |
| 422 | invalid\_config: the config that would result is invalid, or it names a media listener's address that cannot be bound (the error starts with the key, as server.rtmp.listen); nothing of the edit is applied and the listener in force stays. invalid\_spec: the stream cannot run on this server (for one, it turns on rtmp, rtsp or srt while that server.\*.listen is empty, also when the same edit empties it); it takes precedence over conflict. errors lists every one. invalid\_asset (an asset upload): the bytes are not what the name says; message says why. invalid\_vod\_file (a VOD upload): the first bytes are not of the file's type; message says why. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/policies/{code}/status`

**Role:** viewer

Who uses a playback policy, and what it refused.

The configured and runtime streams whose resolved spec names the policy, the templates that name it, and its refusals by reason since the server started or the code was created.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `code` | path | yes | string, pattern `^[A-Za-z0-9_-]{1,64}$` | The policy's code. A code no policy can have is a 404. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The policy's users and refusals. |  | `application/json`: `PolicyStatus` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no such policy, or a code no policy can have. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/reload`

### `POST /api/v1/reload`

**Role:** editor

Reload the config file, as SIGHUP does.

No body.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The file was read and applied. |  | `application/json`: `ApplyResult` |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 422 | invalid\_config: the config that would result is invalid, or it names a media listener's address that cannot be bound (the error starts with the key, as server.rtmp.listen); nothing of the edit is applied and the listener in force stays. invalid\_spec: the stream cannot run on this server (for one, it turns on rtmp, rtsp or srt while that server.\*.listen is empty, also when the same edit empties it); it takes precedence over conflict. errors lists every one. invalid\_asset (an asset upload): the bytes are not what the name says; message says why. invalid\_vod\_file (a VOD upload): the first bytes are not of the file's type; message says why. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/sessions`

### `GET /api/v1/sessions`

**Role:** viewer

The live play and publish sessions.

Every live session of every output and of every publish, ordered by started\_at then id: total counts every match, sessions holds the first limit of them. The sessions are in memory only, and a restart forgets them. A record holds the viewer's or the publisher's address, never a token, a query, a URL, a User-Agent or a header.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `stream` | query | no | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | Only the sessions whose stream is this one, by its name exactly. A value that is no stream name is a 400. |
| `output` | query | no | string, one of `hls`, `dash`, `httpts`, `rtmp`, `rtsp`, `srt` | Only the sessions of this output. |
| `direction` | query | no | string, one of `play`, `publish` | Only the sessions of this direction: play (viewers) or publish (publishers). |
| `limit` | query | no | integer, 1 to 10000, default `1000` | The most sessions listed, 1 to 10000; 1000 when absent. total still counts every match. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The sessions. |  | `application/json`: `SessionList` |
| 400 | bad\_request: a query key other than stream, output, direction and limit, a key given twice, a stream that is no stream name, an unknown output, a direction other than play and publish, a limit outside 1 to 10000, or a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/sessions/{id}`

**Role:** viewer

One live session.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `id` | path | yes | string, pattern `^[0-9a-f]{32}$` | The session's ID, as the list gives it. An ID that is not 32 lower-case hex digits is a 404, and the server is not asked. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The session. |  | `application/json`: `Session` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no live session has this ID, the ID is not 32 lower-case hex digits, or the server runs no session service. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `DELETE /api/v1/sessions/{id}`

**Role:** editor

End one live session.

The session ends with the reason kicked, and its viewer is refused for 60 s: the same stream and output, the same address (an IPv6 one by its /64), and the same token or none. A kicked publisher is refused for 60 s on every publish protocol, by the same rule; its runtime stream, if it made one, ends when its publish slot goes idle. A connection output closes its connection; an HLS or DASH player is answered 403 on its next request. The token itself stays valid for other viewers until it expires.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `id` | path | yes | string, pattern `^[0-9a-f]{32}$` | The session's ID, as the list gives it. An ID that is not 32 lower-case hex digits is a 404, and the server is not asked. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 204 | The session was ended. |  |  |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no live session has this ID, the ID is not 32 lower-case hex digits, or the server runs no session service. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/status`

### `GET /api/v1/status`

**Role:** viewer

Every stream's state.

The state of every configured and runtime stream in one read, sorted by name; each entry is the document GET /api/v1/streams/{name}/status answers for that stream.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The states. |  | `application/json`: `StatusList` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/streams`

### `GET /api/v1/streams`

**Role:** viewer

Every stream's document, sorted by name, and the runtime streams.

streams holds the config's raw records, as written: a stream that names a template shows only what it writes (GET /api/v1/streams/{name}/resolved shows what it runs). runtime holds the runtime streams, which an auto-publish made from a template and which exist in memory only: they have no record, so no runtime name is in streams.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The streams. |  | `application/json`: object |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

Properties of the 200 `application/json` body:

| Property | Type | Required | Description |
|---|---|---|---|
| `runtime` | array of `RuntimeStream` | yes | The runtime streams, sorted by name; \[\] when none. |
| `streams` | array of `Stream` | yes | The streams, sorted by name. |

### `GET /api/v1/streams/{name}`

**Role:** viewer

One stream's document, as the config holds it.

The raw record, as written, with its ETag: a unit the stream leaves to its template is absent here (GET /api/v1/streams/{name}/resolved shows it). A runtime stream has no record: its name is a 404 here, and /status and /resolved show it.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The stream. | `ETag` | `application/json`: `Stream` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: a name no stream can have, no stream of that name in the config, or a runtime stream's name. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `PUT /api/v1/streams/{name}`

**Role:** editor

Create or replace one stream.

The edit is written to the config file and applied: only what differs is touched. The whole resulting config is judged. The name of a runtime stream creates the configured stream (201), and the runtime stream ends: it has no stored document, so only an absent If-Match passes for it (\* and any ETag are 412).

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | no | string | One tag, exactly as an ETag header gave it, or \*: the write is refused with 412 when the stream has another tag, and also when the stream does not exist (a DELETE of a missing name with If-Match is 412, not 404). A list of tags and a weak tag (W/) never match. |

**Request body** (required)

The stream's document, at most 1048576 bytes; unknown fields are refused. A URL or srt\_passphrase that holds xxxxx keeps the secret the stream's resolved stored document holds for it (its own, or its template's, so a document taken from /resolved can be written back as the stream's own), and is refused (422) when there is none.

| Content type | Schema |
|---|---|
| `application/json` | `Stream` |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The stream was replaced, or nothing differed. | `ETag` | `application/json`: `PutStreamResult` |
| 201 | The stream was created. | `ETag` | `application/json`: `PutStreamResult` |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 412 | precondition\_failed: the If-Match header does not match; for an asset upload, also If-None-Match: \* on an asset that exists. For a VOD upload, also If-None-Match: \* on a file that exists. |  | `application/json`: `Error` |
| 413 | too\_large: the body is over the limit (an asset: 1048576 bytes for an image, 25165824 for a font; a VOD file: 34359738368 bytes). |  | `application/json`: `Error` |
| 415 | unsupported\_media\_type: the Content-Type is not the one the route takes. |  | `application/json`: `Error` |
| 422 | invalid\_config: the config that would result is invalid, or it names a media listener's address that cannot be bound (the error starts with the key, as server.rtmp.listen); nothing of the edit is applied and the listener in force stays. invalid\_spec: the stream cannot run on this server (for one, it turns on rtmp, rtsp or srt while that server.\*.listen is empty, also when the same edit empties it); it takes precedence over conflict. errors lists every one. invalid\_asset (an asset upload): the bytes are not what the name says; message says why. invalid\_vod\_file (a VOD upload): the first bytes are not of the file's type; message says why. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `DELETE /api/v1/streams/{name}`

**Role:** editor

Delete one stream.

Deletes a stream of the config. A runtime stream is not in the config: its name is a 409 runtime\_stream.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | no | string | One tag, exactly as an ETag header gave it, or \*: the write is refused with 412 when the stream has another tag, and also when the stream does not exist (a DELETE of a missing name with If-Match is 412, not 404). A list of tags and a weak tag (W/) never match. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 204 | The stream is gone. |  |  |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 409 | runtime\_stream: the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). config\_changed: the config file was edited by hand; reload first. |  | `application/json`: `Error` |
| 412 | precondition\_failed: the If-Match header does not match; for an asset upload, also If-None-Match: \* on an asset that exists. For a VOD upload, also If-None-Match: \* on a file that exists. |  | `application/json`: `Error` |
| 422 | invalid\_config: the config that would result is invalid, or it names a media listener's address that cannot be bound (the error starts with the key, as server.rtmp.listen); nothing of the edit is applied and the listener in force stays. invalid\_spec: the stream cannot run on this server (for one, it turns on rtmp, rtsp or srt while that server.\*.listen is empty, also when the same edit empties it); it takes precedence over conflict. errors lists every one. invalid\_asset (an asset upload): the bytes are not what the name says; message says why. invalid\_vod\_file (a VOD upload): the first bytes are not of the file's type; message says why. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/streams/{name}/dvr`

**Role:** viewer

One stream's recording and its timeline.

The recording of a stream in force, configured (whether it runs or not) or runtime (only while it exists), and its timeline within the window from to to: the recorded ranges, ascending and merged (a range that starts within 1 s of the previous one's end continues it), clipped to the retention floor and to the window, and the gaps between consecutive ranges. A gap says when nothing was recorded, not why. With more ranges than limit the newest limit are returned and truncated is true: oldest is then the start of the oldest range returned, not of the archive. Times are RFC 3339 in UTC with milliseconds. retention\_hours and max\_size\_mb are the archive's own limits, which it keeps when the stream's dvr is turned off or the stream is deleted (the archive is never deleted by an edit); enabled is the stream's dvr.retention\_hours above 0. A stream without an archive (none was ever recorded, or the server runs without dvr.dir) has zero counts and empty lists. No route writes or deletes a recording. The recordings are played under /dvr/{stream}/ on the media listener.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |
| `from` | query | no | integer, 0 to 253402300799 | The window's start, in Unix seconds; absent: the archive's oldest. |
| `to` | query | no | integer, 0 to 253402300799 | The window's end, in Unix seconds, after from; absent: the archive's newest. |
| `limit` | query | no | integer, 1 to 5000, default `1000` | The most ranges returned, 1 to 5000; 1000 when absent. When more match, the newest are returned and truncated is true. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The recording. |  | `application/json`: `DVRInfo` |
| 400 | bad\_request: a query key other than from, to and limit, a key given twice, a from or to that is not a whole number of Unix seconds from 0 to 253402300799, a to not after from, a limit outside 1 to 5000, or a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: a name no stream can have, or no configured or runtime stream of that name (a runtime stream's archive is served only while the stream exists). |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the recording is still opening (with Retry-After: 1; the route waits for it 5 s), the server is stopping, or too many logins are waiting. | `Retry-After` | `application/json`: `Error` |

### `POST /api/v1/streams/{name}/inputs/{index}/activate`

**Role:** editor

Switch a running stream to one of its inputs, by hand.

Makes input index the active input as soon as it delivers a key frame, through the fail-back path: the transcoder is not restarted and nothing is rebuilt. No body; one sent is ignored. The input stays pinned: while it is pinned and active, the inputs above it are not probed and no automatic fail-back happens (a pull input above it is neither opened nor retried; a listen input above it keeps listening and drops its frames). When the pinned input fails, before or after it became active, the pin clears and the usual failover and fail-back resume. A pinned input that is not active yet fails at the first of two limits, with input.failed, while the active input goes on playing: its own limits, as for any input (a pull input's start limit, timeout\_sec or 10 s, with the error pipeline: start: no frame within the start timeout (\<d\>), or its stall limit once it delivered), and the switch deadline, its start limit plus the stall limit of an input with a backup (5 s) from the request, which catches a listen input without a publisher and an input that never sends a video key, with the error pipeline: switch: no key frame within \<d\>. A failed pull input then backs off; a failed listen input keeps listening. Activating another input moves the pin; a pending pin's pull input that runs below the active input is then stopped. Activating input 0 returns the stream to automatic behaviour: the pin clears (pinned\_input -1) once input 0 is active, at once when it already is. A rebuild or a restart of the stream, a generation failure or a server restart clears the pin, which is never stored. Runtime streams take it like any running stream.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |
| `index` | path | yes | string, pattern `^(0\|[1-7])$` | The input's index in the stream's inputs, from 0. Anything but a plain decimal from 0 to 7 is a 404, and the server is not asked. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The input was already active; the pin is now set (pinned\_input -1 for input 0). |  | `application/json`: `Activation` |
| 202 | The switch is under way. When it happens, the event is the one any activation publishes: input.switched with reason manual when another input was active last; input.active when the stream had no active input and this input was the one active last, or none ever was. input.failed follows if the input cannot deliver. |  | `application/json`: `Activation` |
| 400 | bad\_request: a write without X-Requested-By. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer, or a user of the token role. |  | `application/json`: `Error` |
| 404 | not\_found: no such stream (a name no stream can have, or no configured or runtime stream of that name), or no such input (an index that is not a plain decimal from 0 to 7, or not below the stream's number of inputs). |  | `application/json`: `Error` |
| 409 | not\_running: the stream is not running: stopped, disabled, left stopped, or between generations (a backoff after a failure, a build starting). |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, or too many logins are waiting. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/streams/{name}/resolved`

**Role:** viewer

The document a stream runs.

The effective document of a configured or a runtime stream: every unit it leaves out (inputs, layout, audio\_language, transcode.renditions, transcode.audio, transcode.watermark, transcode.video, thumbnail, dvr, live, outputs, playback\_policy) filled from its template, outputs never absent. Redacted like every stream document: an inherited secret shows xxxxx too. It has no ETag: it is no stored document, and no write takes it as a precondition.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The resolved document. |  | `application/json`: `Stream` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: a name no stream can have, or no configured or runtime stream of that name. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `POST /api/v1/streams/{name}/restart`

**Role:** editor

Restart one stream.

Ends the running generation of a stream and builds it again from the same config, at once: the inputs reconnect, the transcoder is a new process, and generation rises. It writes nothing. The players reconnect, as after an edit that rebuilds the stream; the publishers of a stream that reads publish:// stay connected. No body; one sent is ignored. The route does not wait for the stream to be up: read the status, or wait for the events. A stream in state backoff is built again at once. Runtime streams restart like any stream, and stay the same runtime stream. Calls made together make one restart or two: those that come before the new generation is being built are served by it. Each restart is one stream.restarted event with the reason operator, and counts in openstreamer\_stream\_restarts\_total under reason="operator", not in the status's restarts or rebuilds. A stream that the server left stopped because it could not run is tried again, by applying the config in force once more, as a reload does; it was not running, so the event is stream.started, with no stream.restarted and nothing counted.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 202 | The restart was asked for. The body is the stream's status now: generation may still be the old one, or 0 between the two. |  | `application/json`: `Status` |
| 400 | bad\_request: a write without X-Requested-By. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer, or a user of the token role. |  | `application/json`: `Error` |
| 404 | not\_found: no such stream (a name no stream can have, or no configured or runtime stream of that name). |  | `application/json`: `Error` |
| 409 | not\_running: the stream is disabled, or it was left stopped and still cannot run; last\_error in its status says why. config\_invalid\_entries: the stream was left stopped, and the config holds entries the start skipped; fix or remove them first. |  | `application/json`: `Error` |
| 422 | invalid\_config: the stream was left stopped, and the config in force is refused when it is applied again (for one, the file of sessions.geoip\_db cannot be read); errors lists every reason. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, or too many logins are waiting. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/streams/{name}/status`

**Role:** viewer

One stream's state.

The state of a configured or a runtime stream; template and runtime say where it comes from.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The state. |  | `application/json`: `Status` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/streams/{name}/thumbnail.jpg`

**Role:** viewer

The stream's latest thumbnail.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The JPEG. Cache-Control is no-cache; the ETag is "\<epoch\>-\<pts\>". | `ETag` | `image/jpeg`: string (binary) |
| 304 | If-None-Match holds the shot's ETag. |  |  |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `POST /api/v1/streams/{name}/token`

**Role:** editor. A user of the token role may call it too.

Mint a play or a publish token of one stream.

Signs a token of the stream under sessions.token\_secret, for an editor or a user of the token role whose streams list, if any, holds the stream. action play (the default) mints a play token, for a name the config has, a runtime stream has, or a prefix route of a template can make (\<prefix joined by -\>-\<segment\>); the stream need not have outputs.play\_auth. action publish mints a publish token, for editors only, for a configured stream with a publish:// input or a name a prefix route of a template with publish\_auth can make. The answer is the only response that ever holds a play or publish token: it has Cache-Control: no-store, and is not to be stored or logged; nothing of the token is logged by the server. Each mint counts in openstreamer\_tokens\_minted\_total{user}. The checks run in this order: the name (404), the user's streams list (403, whether or not the stream exists), the body (400), the action's role (403), the name for the action (404), the secret (409).

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9-]{0,62}$` | The stream's name. A name no stream can have is a 404. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |

**Request body** (optional)

Optional: an empty body is the defaults. At most 4096 bytes; unknown fields are refused.

| Content type | Schema |
|---|---|
| `application/json` | object |

Properties of the `application/json` request body:

| Property | Type | Required | Description |
|---|---|---|---|
| `action` | string, one of `play`, `publish` | no | What the token allows: play (absent or empty: play) or publish. A publish token is an editor's only. |
| `id` | string, pattern `^[A-Za-z0-9_-]{1,64}$` | no | An ID the token carries and its sessions show as token\_id; absent for none. The token holds it in clear, so an ID that holds a sign-in token of this API is refused. |
| `ttl_sec` | integer, 0 to 86400 | no | The token's lifetime in seconds, at most sessions.max\_token\_ttl\_sec; 0 or absent is 3600, or that maximum when it is lower. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The token. |  | `application/json`: `Token` |
| 400 | bad\_request: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec, id and action only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, an id that is not 1 to 64 of A-Z a-z 0-9 \_ - or that holds a sign-in token, an action other than play and publish, or a write without X-Requested-By. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer, a stream outside the user's streams list, whether or not the stream exists, or a user of the token role asking for a publish token, whatever the name. |  | `application/json`: `Error` |
| 404 | not\_found: a name no stream can have, or one the action takes no token for: for play, no configured or runtime stream of that name and no prefix route that can make it; for publish, no configured stream of that name with a publish:// input and no prefix route of a publish\_auth template that can make it. |  | `application/json`: `Error` |
| 409 | no\_token\_secret: sessions.token\_secret is not set. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/version`

### `GET /api/v1/version`

**Role:** viewer

The server's version.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The version. |  | `application/json`: object |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

Properties of the 200 `application/json` body:

| Property | Type | Required | Description |
|---|---|---|---|
| `version` | string | yes | The version of the build. |

## `/api/v1/vod`

### `GET /api/v1/vod`

**Role:** viewer

Every VOD mount, sorted by name.

The mounts of the config's vod section, without their directories: no VOD answer carries a host path. used\_by matches by name: a stream counts when one of its inputs names the mount and the path exactly as written. A file reached through an alias (an inner symlink, two mounts of one directory, a case-folding file system, a hard link) may list used\_by: \[\] and still be refused on delete, which matches by identity.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The mounts. |  | `application/json`: object |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

Properties of the 200 `application/json` body:

| Property | Type | Required | Description |
|---|---|---|---|
| `mounts` | array of `VODMount` | yes | The mounts, sorted by name; \[\] when the config has none. |

### `GET /api/v1/vod/{mount}/files`

**Role:** viewer

One level of a mount's directory.

The directories, then the files, each by name in byte order, at most 10000 entries (truncated says there are more). Shown are the directories and the files a VOD input can name: a name that starts with '.', a name no VOD path can have, another extension, and anything that is no regular file or directory once symlinks are resolved inside the mount (a symlink that leaves it is not shown) are left out. used\_by matches by name: a stream counts when one of its inputs names the mount and the path exactly as written. A file reached through an alias (an inner symlink, two mounts of one directory, a case-folding file system, a hard link) may list used\_by: \[\] and still be refused on delete, which matches by identity.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `mount` | path | yes | string, pattern `^[a-z][a-z0-9-]{0,31}$` | The mount's name, as in the config's vod section. A name no mount can have is a 404, and the server is not asked. |
| `dir` | query | no | string | The directory to list, from the mount's root, '/'-separated; empty or absent is the root. The segment rules of a file's path apply, not the extension rule. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The listing. |  | `application/json`: `VODListing` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `GET /api/v1/vod/{mount}/files/{path}`

**Role:** viewer

One VOD file's bytes.

Served with ranges, If-None-Match (304) and If-Range; HEAD answers the headers alone. At most 8 reads run at once per user and 64 for the server: a read waits up to 5 s for a place, then gets 503 with Retry-After: 1. The write deadline is 30 s plus 1 s per 256 KiB of the file's size.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `mount` | path | yes | string, pattern `^[a-z][a-z0-9-]{0,31}$` | The mount's name, as in the config's vod section. A name no mount can have is a 404, and the server is not asked. |
| `path` | path | yes | string | The file's path from the mount's root, '/'-separated, with its slashes as they are (not escaped): the path of a VOD input \<mount\>://\<path\>, taken literally. Refused with a 404 that says why: an empty path or segment, a leading '/', a segment that starts with '.', a \\, %, ?, \#, @ or =, a control or invisible formatting character, invalid UTF-8, more than 1024 bytes, a segment over 255 bytes, more than 32 segments, or an extension other than .mp4, .m4v, .mov and .ts (ASCII case ignored). Spaces and the rest of UTF-8 are allowed. The path is decoded before it is judged, so an escaped '..' or '\\' is refused like a plain one. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The bytes, streamed. Content-Type is by the extension (video/mp2t, video/mp4, video/x-m4v, video/quicktime), Content-Disposition is inline with the file's name as filename\* (UTF-8, percent-encoded), Cache-Control is no-cache. | `ETag` | `video/mp2t`, `video/mp4`, `video/quicktime`, `video/x-m4v`: string (binary) |
| 206 | The range asked for. | `ETag` | `video/mp2t`, `video/mp4`, `video/quicktime`, `video/x-m4v`: string (binary) |
| 304 | If-None-Match holds the file's ETag. |  |  |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 412 | If-Match or If-Unmodified-Since does not hold for the file. |  |  |
| 416 | The range is outside the file. |  |  |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `PUT /api/v1/vod/{mount}/files/{path}`

**Role:** editor

Create or replace one VOD file.

The body is the file's raw bytes. Its first 512 bytes are checked before the rest is written: a .ts file starts with the sync byte 0x47 and holds it at byte 188, an MP4, MOV or M4V file starts with an ftyp, styp, moov, mdat, free, skip, wide or pnot box; nothing deeper is checked. Missing parent directories are created. The file is written whole beside its target and renamed over it, so a reader sees the old bytes or the new ones; the conditions are checked again right before the rename. A target that is a directory, or a parent that is a file, is a 409 before the body is read. At most 2 VOD uploads run at once: an upload waits up to 30 s for a slot. Once it has one, its body must arrive within 30 s plus 1 s per 256 KiB of its Content-Length (of the limit when it is unknown), and the answer within 60 s more.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `mount` | path | yes | string, pattern `^[a-z][a-z0-9-]{0,31}$` | The mount's name, as in the config's vod section. A name no mount can have is a 404, and the server is not asked. |
| `path` | path | yes | string | The file's path from the mount's root, '/'-separated, with its slashes as they are (not escaped): the path of a VOD input \<mount\>://\<path\>, taken literally. Refused with a 404 that says why: an empty path or segment, a leading '/', a segment that starts with '.', a \\, %, ?, \#, @ or =, a control or invisible formatting character, invalid UTF-8, more than 1024 bytes, a segment over 255 bytes, more than 32 segments, or an extension other than .mp4, .m4v, .mov and .ts (ASCII case ignored). Spaces and the rest of UTF-8 are allowed. The path is decoded before it is judged, so an escaped '..' or '\\' is refused like a plain one. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | no | string | One tag, exactly as an ETag header gave it, or \*: the write is refused with 412 when the file has another tag, and also when it does not exist. A list of tags or a weak tag (W/) answers 412. A symlink's tag is its target's. The tag is a hash of the file's identity, size and modification time: a replacement always changes it, but a file edited in place by hand, at the same size within one tick of the file system's clock, can keep it (hand edits are outside the API's contract). |
| `If-None-Match` | header | no | string, one of `*` | Only \*: the upload is refused with 412 when the file exists. Any other value is a 400. |

**Request body** (required)

The file's bytes: at most 34359738368. A larger Content-Length is refused before the body is read, a longer body with nothing stored.

| Content type | Schema |
|---|---|
| `application/octet-stream` | string (binary) |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The file was replaced. | `ETag` | `application/json`: `VODEntry` |
| 201 | The file was created. | `ETag` | `application/json`: `VODEntry` |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 412 | precondition\_failed: the If-Match header does not match; for an asset upload, also If-None-Match: \* on an asset that exists. For a VOD upload, also If-None-Match: \* on a file that exists. |  | `application/json`: `Error` |
| 413 | too\_large: the body is over the limit (an asset: 1048576 bytes for an image, 25165824 for a font; a VOD file: 34359738368 bytes). |  | `application/json`: `Error` |
| 415 | unsupported\_media\_type: the Content-Type is not the one the route takes. |  | `application/json`: `Error` |
| 422 | invalid\_config: the config that would result is invalid, or it names a media listener's address that cannot be bound (the error starts with the key, as server.rtmp.listen); nothing of the edit is applied and the listener in force stays. invalid\_spec: the stream cannot run on this server (for one, it turns on rtmp, rtsp or srt while that server.\*.listen is empty, also when the same edit empties it); it takes precedence over conflict. errors lists every one. invalid\_asset (an asset upload): the bytes are not what the name says; message says why. invalid\_vod\_file (a VOD upload): the first bytes are not of the file's type; message says why. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |
| 507 | assets\_full: the assets directory would hold more than 256 files or 536870912 bytes. vod\_full (a VOD upload): the file system of the mount is full or over its quota. |  | `application/json`: `Error` |

### `DELETE /api/v1/vod/{mount}/files/{path}`

**Role:** editor

Delete one VOD file.

Removes one regular file, or a symlink itself and never its target; a directory is a 404. Refused with vod\_file\_in\_use while a stream (in any state) uses the file: by name (an input names the mount and the path as written) or by identity (an input's file, symlinks followed, or its own entry, not followed, is the entry this path names, symlink not followed), so an alias of a file in use is refused too; errors lists the streams. Not protected: a symlink in the middle of a chain of symlinks, and a symlink to a directory an input's path goes through (deleting one fails those streams at their next pass; they recover when it is back). Refused with config\_invalid\_entries while the config holds entries the start skipped. Every VOD input's file is stated while the config is held, so on a slow file system a delete takes a while and edits wait for it; an I/O error in those checks answers 503 and deletes nothing.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `mount` | path | yes | string, pattern `^[a-z][a-z0-9-]{0,31}$` | The mount's name, as in the config's vod section. A name no mount can have is a 404, and the server is not asked. |
| `path` | path | yes | string | The file's path from the mount's root, '/'-separated, with its slashes as they are (not escaped): the path of a VOD input \<mount\>://\<path\>, taken literally. Refused with a 404 that says why: an empty path or segment, a leading '/', a segment that starts with '.', a \\, %, ?, \#, @ or =, a control or invisible formatting character, invalid UTF-8, more than 1024 bytes, a segment over 255 bytes, more than 32 segments, or an extension other than .mp4, .m4v, .mov and .ts (ASCII case ignored). Spaces and the rest of UTF-8 are allowed. The path is decoded before it is judged, so an escaped '..' or '\\' is refused like a plain one. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |
| `If-Match` | header | no | string | One tag, exactly as an ETag header gave it, or \*: the write is refused with 412 when the file has another tag, and also when it does not exist. A list of tags or a weak tag (W/) answers 412. A symlink's tag is its target's. The tag is a hash of the file's identity, size and modification time: a replacement always changes it, but a file edited in place by hand, at the same size within one tick of the file system's clock, can keep it (hand edits are outside the API's contract). |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 204 | The file is gone. |  |  |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no such stream or asset, an invalid name in the path, or no thumbnail yet. On a VOD route: no VOD library, no such VOD mount, a path no VOD file can have (message says why), or no such VOD file or directory. On a webhook route: no webhook service, or no enabled target of that name. On a session route: no session service, an ID that is not 32 lower-case hex digits, or no live session of that ID. |  | `application/json`: `Error` |
| 409 | conflict: a listen address or a copy:// cycle conflicts with another stream or the server (errors lists each). config\_changed: the config file was edited by hand; reload first. config\_unreadable (a reload only): the config file cannot be read, or on Unix is not mode 0600; message says why, and nothing changed. assets\_off (the asset routes): server.assets\_dir is not set. asset\_in\_use (an asset DELETE): streams or templates name the asset; errors lists the streams, then each template as template \<name\>. config\_invalid\_entries (an asset DELETE): the config holds entries the start skipped, which could name the asset; fix or remove them first. conflict (a VOD upload): the path is a directory, or a parent of it is a file. vod\_file\_in\_use (a VOD DELETE): streams use the file, by name or by identity; errors lists them. config\_invalid\_entries (a VOD DELETE): the config holds entries the start skipped. no\_token\_secret (POST /api/v1/streams/{name}/token): sessions.token\_secret is not set. runtime\_stream (a stream DELETE): the name is a runtime stream's, which is not in the config; kick its publisher (DELETE /api/v1/sessions/{id}). |  | `application/json`: `Error` |
| 412 | precondition\_failed: the If-Match header does not match; for an asset upload, also If-None-Match: \* on an asset that exists. For a VOD upload, also If-None-Match: \* on a file that exists. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## `/api/v1/webhooks`

### `GET /api/v1/webhooks`

**Role:** viewer

Every webhook target's state, and the event bus's counters.

Targets are edited in the config (webhooks section, PUT /api/v1/config); there is no route that creates or changes one. A target is shown by its URL's origin or by its file's path inside webhooks.file\_root, never by its URL's path or query, its secret, its headers or a host path.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The state. |  | `application/json`: `WebhooksStatus` |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 404 | not\_found: the server runs no webhook service. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

### `POST /api/v1/webhooks/{name}/test`

**Role:** editor

Queue one webhook.test event to one target.

No body. The event goes to the named target alone, whatever its events and streams filters, through its queue like any other event: the 202 says it was queued, not delivered. Its delivery shows in the target's status (delivered, failures, last\_error). Every call, one answered 404 included, counts one webhook.test in openstreamer\_events\_published\_total and in the bus's published.

**Parameters**

| Name | In | Required | Type | Description |
|---|---|---|---|---|
| `name` | path | yes | string, pattern `^[a-z0-9][a-z0-9._-]{0,31}$` | The target's name, as in the config's webhooks.targets. A name no enabled target has is a 404. |
| `X-Requested-By` | header | yes | string, length at least 1 | Any non-empty value. Every PUT, DELETE and POST needs it: a cross-site form cannot set it. Checked before the credentials. |

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 202 | The event was queued. |  | `application/json`: object |
| 400 | bad\_request: a body that is not one document of the expected shape or could not be read, a name other than the path's, an asset upload's If-None-Match other than \*, a write without X-Requested-By, or a query that holds the key secrets: ?secrets=1 is gone, since secrets are write-only. For a VOD upload too: an If-None-Match other than \*, or a body that could not be read. For the sessions list: a query key other than stream, output and limit, a key given twice, a stream that is no stream name, an unknown output, or a limit outside 1 to 10000. For a token: a body that is neither empty nor one JSON object of at most 4096 bytes with ttl\_sec and id only, a ttl\_sec below 0, over 86400 or over sessions.max\_token\_ttl\_sec, or an id that is not 1 to 64 of A-Z a-z 0-9 \_ -. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 403 | forbidden: a viewer on an editor's route; a user of the token role on any route without x-token-role; on POST /api/v1/streams/{name}/token, a stream outside the user's streams list; on POST /api/v1/login, a sign-in token in place of the name and password. |  | `application/json`: `Error` |
| 404 | not\_found: no enabled target has this name (an unknown or a disabled one, or one removed or stopped before the event was queued), or the server runs no webhook service. |  | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the target's queue is full and every event in it is in flight, so the test event was dropped; try again. Also the server is stopping, or too many logins are waiting. | `Retry-After` | `application/json`: `Error` |

Properties of the 202 `application/json` body:

| Property | Type | Required | Description |
|---|---|---|---|
| `id` | string | yes | The id of the queued webhook.test event, as its body carries it. |

## `/healthz`

### `GET /healthz`

**Role:** none. The route takes no credentials.

Whether the server answers.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The server answers. |  | `application/json`: object |

Properties of the 200 `application/json` body:

| Property | Type | Required | Description |
|---|---|---|---|
| `status` | string, always `ok` | yes | Always ok. |

## `/metrics`

### `GET /metrics`

**Role:** viewer

The Prometheus exposition.

**Responses**

| Status | Meaning | Headers | Body |
|---|---|---|---|
| 200 | The metrics, in the text format 0.0.4. |  | `text/plain`: string |
| 400 | bad\_request: a query that holds the key secrets. |  | `application/json`: `Error` |
| 401 | unauthorized: no, malformed or wrong credentials, answered with the Basic challenge. Or a Bearer credential that is no live sign-in's token: a text that is no sign-in token (a play or publish token is one such text), a token that was never issued, one that was signed out or ended at a limit, or one of a user whose password, role or streams list changed or who was removed. That is answered with the Bearer challenge and the message the sign-in token is not valid: sign in again, whatever the reason. A refused sign-in token is no failed login: it is counted against no address and no name, and is never a 429. | `WWW-Authenticate` | `application/json`: `Error` |
| 429 | too\_many\_attempts: this address and user name are in a backoff after failed logins, or have 5 logins counted or in flight, or this address has 4 logins being verified, whatever their user names. No address is blocked for failed logins. The address is the connection's: behind a reverse proxy every client shares the proxy's address and so the per-name limits and the one cap of 4. | `Retry-After` | `application/json`: `Error` |
| 500 | config\_write\_failed (a write only): the edit was valid but the config file could not be written (a read-only directory, a full disk); message says why, and nothing was applied. asset\_write\_failed (an asset write): the asset could not be written or removed; the cause is in the server's log. internal: anything else; the cause is in the server's log. vod\_write\_failed (a VOD write): the file could not be written or removed; the cause is in the server's log. |  | `application/json`: `Error` |
| 503 | unavailable: the server is stopping, too many logins are waiting (then with Retry-After: 1), an asset upload waited 30 s for one of the 2 upload slots (then with Retry-After: 1), or the request was cancelled. probe\_failed (a font upload): the font could not be checked; try again. On a VOD route also: a VOD upload waited 30 s for one of its 2 slots, a raw VOD read waited 5 s for a place (8 per user, 64 for the server), each then with Retry-After: 1; the directory of the mount cannot be opened; the server has no permission for the path; or the file system failed (the cause is in the server's log). On POST /api/v1/webhooks/{name}/test also: the target's queue is full; try again. On GET /api/v1/events also: too many event feeds are open (then with Retry-After: 5), or the event feed is unavailable. | `Retry-After` | `application/json`: `Error` |

## Profiling

These routes serve the profiles of Go's `net/http/pprof` package. The OpenAPI document does not hold them.

### `GET /debug/pprof/`

**Role:** editor

The index of the profiles. A path below it that no other route of this group takes names one profile, such as `/debug/pprof/heap` or `/debug/pprof/goroutine`.

### `GET /debug/pprof/cmdline`

**Role:** editor

The command line of the running server, its arguments separated by NUL bytes.

### `GET /debug/pprof/profile`

**Role:** editor

A CPU profile. The `seconds` query parameter sets how long it runs: 30 when absent.

### `GET /debug/pprof/symbol`

**Role:** editor

Looks up the program counters that the query lists, and answers a table of program counters and function names.

### `GET /debug/pprof/trace`

**Role:** editor

An execution trace. The `seconds` query parameter sets how long it runs: 1 when absent.

## Other paths on the API listeners

The API listeners answer these paths too. They are no routes of the API: they take no credentials, and the OpenAPI document does not hold them.

| Path | What answers |
|---|---|
| `/` | A redirect to `/console/`. |
| `/console/` | The console, a web page that calls this API. |
| `/docs/` | This documentation. |

With `server.api.console` set to `false`, `/` and `/console/` answer as any path that no route has. With `server.api.docs` set to `false`, `/docs/` does too.
