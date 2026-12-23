---
title: Add a watermark
description: Draw an image or text over a transcoded stream.
type: how-to
audience: [operators]
---

A watermark is an image or a line of text that the transcoder draws on every picture it encodes.
The image, and the font of a text, are assets: files that you upload to the server's assets directory through the API.
This guide sets up the assets directory, uploads a logo and a font, and draws them on a stream.

## Before you begin

- A running server, and its config file. The examples use `/etc/openstreamer/openstreamer.yaml`.
- A stream with a ladder, since only an encoded picture carries a watermark. [Transcode](transcode.md) builds one. The examples use `cam1`.
- The image to draw: a PNG or JPEG file of at most 1 MiB and 2048 pixels on each side.
- For a text in another font than the built-in DejaVu Sans: a TrueType or OpenType file with one face.
- `curl` and `jq`, and a user with the `editor` role.
- The address of the API listener. The examples use its default, `127.0.0.1:8081`.

## Steps

### Turn on the assets directory

The assets live in the directory that [`server.assets_dir`](../reference/config.md#server.assets_dir) names.
Without the key, every asset route answers 409 with the code `assets_off`.

Create the directory, owned by the user that runs the server:

```sh
install -d -o openstreamer -g openstreamer -m 0750 /var/lib/openstreamer/assets
```

Set the key in the config file:

```yaml fragment
server:
  assets_dir: /var/lib/openstreamer/assets
```

The key is restart-required, and the directory must exist when the server starts. Restart the server:

```sh
systemctl restart openstreamer
```

### Upload the image

Send the file's bytes to the asset's name:

```sh
curl -u <user>:<password> -T logo.png \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/octet-stream' \
  http://127.0.0.1:8081/api/v1/assets/logo.png
```

The server answers 201 with the new asset, or 200 when it replaced one of that name.

An asset's name follows these rules:

- It is lower case: a letter or a digit, then up to 63 letters, digits, `_` or `-`.
- It ends in `.png`, `.jpg` or `.jpeg` for an image, and in `.ttf` or `.otf` for a font.
- Its content is what its extension says. A PNG named `logo.jpg` is refused.

The directory holds at most 256 assets, and 512 MiB in all.
A font is at most 24 MiB.
An upload whose content the server refuses stores nothing.

### Draw the image

Add a `watermark` block to the stream's `transcode`, with the asset's name as its `image`:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 720p
      height: 720
      bitrate_kbps: 2500
    - label: 480p
      height: 480
      bitrate_kbps: 1200
  watermark:
    image: logo.png
    position: br
    opacity_pct: 70
    size_pct: 10
outputs:
  hls: true
```

| Key | What it sets |
|---|---|
| `position` | The corner: `tl` (the default), `tr`, `bl` or `br`, or `c` for the centre. |
| `margin_x_pct`, `margin_y_pct` | The distance from the sides of that corner, in percent of the picture's width and of its height, such as `2.5`. The default is 2 percent of the height for both. The centre takes neither. |
| `opacity_pct` | The opacity, from 1 to 100. The default is 100. |
| `size_pct` | For an image, its width against the picture's width, from 1 to 100. The default is 15. |

Each rendition draws the watermark at its own size, so it looks the same on every rendition.
A watermark never leaves the picture: one that its margin leaves no room for stops at the opposite side.
With a rendition of `resize_mode: crop` in the ladder, that holds for the part of the picture that every rendition keeps. The watermark sits in the corner of that part, on every rendition, so none cuts it off. In a ladder of 16:9 and a square, it is drawn inside the square.
Only a watermark larger than that part is cut, in the rendition that crops: it starts at the part's left or top side. Give it a smaller `size_pct`, or a shorter text.
A stream with a watermark cannot hold a rendition with `copy: true`.

### Or draw a text

A watermark draws either an image or a text, never both.
A text is at most 256 bytes. It can show the date and time with `%Y`, `%m`, `%d`, `%H`, `%M` and `%S`, and `%%` draws a percent sign:

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 720p
      height: 720
      bitrate_kbps: 2500
  watermark:
    text: "cam1 %Y-%m-%d %H:%M:%S"
    time_zone: Europe/Berlin
    position: bl
    size_pct: 4
outputs:
  hls: true
```

- `time_zone` is an IANA name. Without it, the time is UTC.
- For a text, `size_pct` is the height of the letters against the picture's height, from 1 to 50. The default is 5.

To draw the text in a font of your own, upload the font as an asset, and name it in `font`:

```sh
curl -u <user>:<password> -T mono.ttf \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/octet-stream' \
  http://127.0.0.1:8081/api/v1/assets/mono.ttf
```

```yaml stream
name: cam1
inputs:
  - url: rtsp://camera.example.net/stream1
transcode:
  renditions:
    - label: 720p
      height: 720
      bitrate_kbps: 2500
  watermark:
    text: "cam1 %Y-%m-%d %H:%M:%S"
    font: mono.ttf
outputs:
  hls: true
```

The server checks a font when it is uploaded: it must be TrueType or OpenType with one face, so a collection (`.ttc`) or a WOFF file is refused.
When the server has a transcoder, the transcoder also loads the font and draws with it, for at most 10 seconds.

### Apply the change

Reload the config:

```sh
curl -u <user>:<password> -X POST -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/reload
```

A change of the watermark is applied to the running stream: no player is disconnected, and the stream answers `live` in the reload's list.
The server refuses a watermark whose asset is missing, and leaves the stream as it was.

### Replace the picture

Upload new bytes under the same name. Every running stream that names the asset draws them at once, with no edit of the config:

```sh
curl -s -u <user>:<password> -T logo.png \
  -H 'X-Requested-By: curl' -H 'Content-Type: application/octet-stream' \
  http://127.0.0.1:8081/api/v1/assets/logo.png | jq '{name, used_by, refreshed}'
```

```json
{
  "name": "logo.png",
  "used_by": [
    "cam1"
  ],
  "refreshed": [
    {
      "stream": "cam1",
      "ok": true
    }
  ]
}
```

`refreshed` has one entry for each running stream that names the asset. An entry with `ok: false` holds the `error` that kept that stream on its old picture.

### Remove an asset

Take the asset out of every watermark that names it first. Then delete it:

```sh
curl -u <user>:<password> -X DELETE -H 'X-Requested-By: curl' http://127.0.0.1:8081/api/v1/assets/logo.png
```

The server answers 204.
While a stream or a template names the asset, it answers 409 with the code `asset_in_use`, and lists the streams and templates that name it.

## Check it worked

List the assets, and the streams that use each one:

```sh
curl -s -u <user>:<password> http://127.0.0.1:8081/api/v1/assets | jq '.assets[] | {name, kind, used_by}'
```

```json
{
  "name": "logo.png",
  "kind": "image",
  "used_by": [
    "cam1"
  ]
}
```

Then look at one picture of a rendition:

```sh
ffmpeg -i http://media.example.net:8080/live/cam1_720p/hls/index.m3u8 -frames:v 1 frame.png
```

`frame.png` shows the watermark in its corner.

## Troubleshooting

**An asset route answers 409 with `assets_off`.**
The server started without `server.assets_dir`. Set it, and restart the server.

**An upload answers 422 with `invalid_asset`.**
The content is not what the name says, or the image or the font cannot be used. The message gives the reason, such as `image: config: image: unknown format`.

**An upload answers 413.**
The file is larger than its kind allows: 1 MiB for an image, 24 MiB for a font.

**An upload answers 507 with `assets_full`.**
The directory holds 256 assets, or 512 MiB. Delete the assets that no stream uses.

**A font upload answers 503 with `probe_failed`.**
The transcoder could not check the font, for example in 10 seconds. That says nothing about the font, and nothing is stored. Try again, and read the server's log.

**The server refuses the stream, and says that a watermark needs `transcode.renditions`.**
Only a stream with a ladder carries a watermark. Add a rendition first.

**The stream's `last_error` starts with `watermark:`.**
The new watermark could not be drawn, and the stream kept its old one. The rest of the message says why.

## See also

- [Config file](../reference/config.md#streams.transcode.watermark.text) has every key of the watermark.
- [API](../reference/api.md) has the asset routes.
- [Transcode](transcode.md) builds the ladder that the watermark is drawn on.
