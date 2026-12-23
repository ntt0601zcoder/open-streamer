---
title: Unreleased
description: The changes since the last release, and how to upgrade to them.
type: release
version: unreleased
---

These are the notes of the next release.
The pull request that bumps the version renames this page after the release's tag and dates it, as [Make a release](../contribute/release.md) describes. It also puts the console's redesign first under Highlights.

## Highlights

- **Live statistics for every stream.** The status shows what each input delivers and loses, the bitrate, picture and frame rate of each track, and how each rendition keeps up. [Read stream statistics](../how-to/read-stream-statistics.md) explains the numbers.
- **Inputs switched and streams restarted by hand.** An editor switches a running stream to another input, which keeps the transcoder and the players, or restarts one stream alone. [Switch inputs by hand](../how-to/switch-inputs-by-hand.md) and [Restart one stream](../how-to/troubleshoot.md#restart-one-stream) show how.
- **Playback policies.** A named policy admits viewers by address, country, user agent, website or token, on every output. An edit of it reaches the viewers within about a second and restarts nothing. [Restrict playback with policies](../how-to/restrict-playback-with-policies.md) writes one.
- **H.265 and AV1, and ladders made to measure.** A rendition encodes H.264, H.265 or AV1, in software or on an NVIDIA card, with its own width, resize mode, framerate, profile and level. A ladder takes a keyframe interval and a deinterlacer. [Transcode](../how-to/transcode.md) sets them.
- **Segments made to measure.** A stream sets the length of its HLS and DASH segments and how many the playlists list, for a shorter delay or a steadier picture. [Set the segment length and the window](../how-to/set-the-segment-length.md) chooses the two.
- **Media listeners that change without a restart.** An edit opens, closes or moves the HTTP, RTMP, RTSP or SRT listener while every stream runs on. [Change a listener](../how-to/reload-the-config.md#change-a-listener) shows it.
- **A transcoder that keeps its size.** Its process no longer grows with every loop of a file or every return of a source. In v2.0.0 one held 2 GB after 60 hours.

## Changes

### Added

#### Streams

- A stream takes a [`title`](../reference/config.md#streams.title), a [`description`](../reference/config.md#streams.description) and [`tags`](../reference/config.md#streams.tags), in any script. They are for people: the `name` stays the identifier, no template gives them, and no metric carries them. An edit of them touches nothing that runs, and is reported with `metadata`, a new value of `applied`.
- [`POST /api/v1/streams/{name}/restart`](../reference/api.md#post-api-v1-streams-name-restart), for editors, builds one stream again from the same config: its inputs reconnect, and its transcoder is a new process. The event [`stream.restarted`](../reference/events.md#stream-events) reports it, and [`openstreamer_stream_restarts_total`](../reference/metrics.md#streams) counts it under `reason="operator"`.

#### Inputs and statistics

- [`POST /api/v1/streams/{name}/inputs/{index}/activate`](../reference/api.md#post-api-v1-streams-name-inputs-index-activate), for editors, switches a running stream to an input and pins it. The pin clears when the input fails, once input 0 is active, and at a rebuild or a restart.
- The event [`input.switched`](../reference/events.md#input-events) gains `reason`: `failover`, `failback`, `manual` or `edit`.
- An HLS or HTTP-TS input takes [`https+insecure://`](../reference/inputs.md#https-insecure), which reads an HTTPS origin without checking its certificate. The check is off for the host and port of the URL alone.
- The stream status, `GET /api/v1/status` and [`GET /api/v1/streams/{name}/status`](../reference/api.md#get-api-v1-streams-name-status), gains these fields:
  - `title` and `tags`.
  - `pinned_input`: the input that a manual switch pinned, or `-1`.
  - `input_stats`: the `state`, `bitrate_kbps`, last `errors` and `packet_loss` of each input.
  - For each entry of `tracks`, `bitrate_kbps` and `codecs`, with `width`, `height` and `fps` for video, and `channels` and `sample_rate` for audio.
  - `renditions`: the measured bitrate, `fps`, `speed`, `restarts`, tracks and `codecs` of each rendition.

  A page can give `codecs`, in the form of RFC 6381, to `MediaSource.isTypeSupported` to learn whether its browser plays a rendition.
- [Metrics](../reference/metrics.md#streams) count the bytes, the frames and the lost and received packets of each input, `openstreamer_stream_input_*`, and the bytes and frames of each track, `openstreamer_track_*`.

#### Playback policies

- The config's new section [`policies`](../reference/config.md#policies) holds named rules on addresses, countries, user agents, referring sites and tokens. A stream names one in [`playback_policy`](../reference/config.md#streams.playback_policy), or inherits it from its template.
- A policy holds on every output. Its rules come first, then the token check: `require_token` accepts a play token of the server or of the policy, and `play_auth` still accepts only the server's.
- [`sessions.geoip_db`](../reference/config.md#sessions.geoip_db) names a MaxMind country database for the country rules. A reload reads a file that changed. No database ships with the server.
- [`GET /api/v1/policies`](../reference/api.md#get-api-v1-policies) lists the policies, and `GET`, `PUT` and `DELETE` of [`/api/v1/policies/{code}`](../reference/api.md#put-api-v1-policies-code) read, write and remove one. [`GET /api/v1/policies/{code}/status`](../reference/api.md#get-api-v1-policies-code-status) lists the streams and the templates that use it, and its refusals by reason.
- [`openstreamer sign-token -policy CODE`](../reference/cli.md#openstreamer-sign-token) signs a play token with the policy's own `token_secret`, in the token format of Open Streamer v1.
- A refusal counts in [`openstreamer_play_refused_total`](../reference/metrics.md#play-sessions-and-tokens) with the new reason `policy`, and in the new `openstreamer_policy_refused_total`. An open session that an edited policy no longer admits ends with the new reason `policy`, on HTTP-TS, RTMP, RTSP and SRT.

#### Sessions and player limits

- [`sessions.max_players_per_stream`](../reference/config.md#sessions.max_players_per_stream), `sessions.max_players_per_address` and `sessions.max_players` set the limits on the players of HTTP-TS, RTMP, RTSP and SRT, which were fixed before. HTTP-TS had none, and still has none by default. An edit applies to the next player, and ends nobody. See [Limit the players](../how-to/limit-players.md).
- The opt-in event [`session.refused`](../reference/events.md#session-events) reports each refused play request, at a limited rate, with the reason and the limit it met. A player over a limit counts in `openstreamer_play_refused_total` with the new reason `limit`.
- A session record gains `token_kind`, `server` or `policy`. With a country database, the record and the session events also name the `country` of the client.

#### Transcoding

- A rendition's [`codec`](../reference/config.md#streams.transcode.renditions.codec) is `h264`, the default, `h265` or `av1`. The software encoders are libx264, libx265 and SVT-AV1, which the new values `x265` and `svtav1` of `encoder` name. `nvenc` encodes each codec on an NVIDIA card that has its encoder, and falls back to that codec's software encoder. See [Encoders](../concepts/transcoding.md#encoders).
- A rendition takes a [`profile`](../reference/config.md#streams.transcode.renditions.profile) and a [`level`](../reference/config.md#streams.transcode.renditions.level) of its codec. `main10` encodes H.265 with 10 bits for each sample, and `baseline` H.264 without B-frames.
- A rendition takes a `width`, alone or with a `height`. With both, `resize_mode` pads, crops, stretches or fits the picture. See [Shape and rate](../concepts/transcoding.md#shape-and-rate).
- A rendition takes a `framerate`: a rate below the source's drops pictures evenly, and no picture is ever duplicated. See [Lower the framerate](../how-to/transcode.md#lower-the-framerate).
- The new block `transcode.video` holds the settings of every rendition's video. A stream inherits it from its template.
  - `keyframe_interval_sec` gives every rendition of a ladder a keyframe at the same times, every 1 to 10 seconds. See [Keyframes and alignment](../concepts/transcoding.md#keyframes-and-alignment).
  - `deinterlace` deinterlaces an interlaced source once, before every rendition. See [Deinterlacing](../concepts/transcoding.md#deinterlacing).
- [`transcode.audio.gain_db`](../reference/config.md#streams.transcode.audio.gain_db) makes the audio of a ladder louder or quieter, by -30 to 30 decibels. A change reaches the running stream with no break in the audio.
- The watermark takes [`margin_x_pct`](../reference/config.md#streams.transcode.watermark.margin_x_pct) and [`margin_y_pct`](../reference/config.md#streams.transcode.watermark.margin_y_pct), its distances from its corner in percent of the picture's width and height.
- The server asks its transcoder at start which encoders it has, and refuses a rendition whose software encoder is missing. [`ostranscoder -probe`](../reference/cli.md#ostranscoder) lists them, and says what the NVIDIA card encodes.

#### Outputs

- H.265 and AV1 renditions go out on every output that can carry them: HLS's fragmented MP4 form, DASH, the recordings, and RTMP over Enhanced RTMP. HLS's MPEG-TS form leaves the AV1 renditions out, and a ladder that sends AV1 to `httpts`, `srt` or `rtsp` is refused. See [Codecs and outputs](../concepts/transcoding.md#codecs-and-outputs).
- A stream that copies an AV1 rendition of another stream can encode a ladder of its own from it, and make its thumbnails. Its MPEG-TS and RTSP outputs leave the AV1 track out.
- The new block `live` of a stream sets the segments of HLS, in both its forms, and DASH. [`segment_sec`](../reference/config.md#streams.live.segment_sec), 1 to 10 and 2 by default, is the least length of a segment, which ends at the next keyframe. [`window_segments`](../reference/config.md#streams.live.window_segments), 3 to 60 and 6 by default, is the least number that a playlist or a manifest lists. An edit disconnects no player and stops no recording. A stream inherits the block from its template.
- [`dvr.renditions`](../reference/config.md#streams.dvr.renditions) chooses which renditions of a ladder are recorded: `all`, the default, `first`, or a list of labels. A change loses no segment of a running recording. The guide compares [the disk that each choice uses](../how-to/record-and-play-back.md#choose-the-renditions-to-record). Recordings of v2.0.0 still play, and v2.0.0 reads those of this release.
- [`outputs.push[].disabled`](../reference/config.md#streams.outputs.push.disabled) keeps a push target in the config and does not connect to it, and [`outputs.push[].name`](../reference/config.md#streams.outputs.push.name) names it for people. An edit of either touches no other target and no viewer. See [Name a target, and switch it off](../how-to/push-to-another-server.md#name-a-target-and-switch-it-off).

#### Webhooks

- [`webhooks.targets.except_streams`](../reference/config.md#webhooks.targets.except_streams) names up to 256 streams whose events a target does not get, in place of `streams`.

### Changed

#### Config and API

- The media listeners change without a restart: the keys of [`server.http`](../reference/config.md#server.http.listen), `server.rtmp`, `server.rtsp` and `server.srt`. The other listeners, every stream and every recording go on.
  - An address that cannot be bound refuses the edit with `422 invalid_config`, and nothing of the edit is applied.
  - The players and publishers of a listener that closes end with the new reason `listener_closed`. A stream that reads `publish://` keeps running while its publisher connects again.
  - `server.api`, the paths of `server.tls`, `server.transcoder.binary`, `server.assets_dir` and `server.log.format` still need a restart. So does a TLS listener, or `server.rtsp.srtp`, in a server that started without `server.tls`.
- [`server.log.level`](../reference/config.md#server.log.level) is applied by every reload and every edit through the API.
- [`GET /api/v1/config`](../reference/api.md#get-api-v1-config) shows each user's password hash as `xxxxx`, as it shows the other secrets. A `PUT` that sends `xxxxx` back keeps the stored hash of the user with the same name, and is refused for a new or a renamed user. See [`users.password`](../reference/config.md#users.password).

#### Inputs

- The server waits longer for a source that goes silent. With a backup, the active input fails after 5 seconds without a frame, and with no other input after 10. Both were 4 seconds before, which a source could reach when its network was down for 3 seconds. See [the active input](../concepts/streams-and-failover.md#the-active-input).
- A `udp://` input asks for a receive buffer of 16 MiB in place of 4, so it loses less in a burst. Linux gives at most `net.core.rmem_max`: see [The receive buffer](../reference/inputs.md#the-receive-buffer).
- A `udp://`, an `srt://` or a `copy://` URL, and an `rtmp://` or `rtmps://` URL with `mode=listen`, is refused when its query holds a key that the server does not know. Such an option was ignored and looked as if it worked. See [Options in the query of the URL](../reference/inputs.md#options-in-the-query-of-the-url).
- The name of the interface may stand before an `@` in a `udp://` URL, as in Open Streamer v1. It was ignored before.

#### Players and sessions

- The limit of 1024 players on each of the RTMP, RTMPS, RTSP, RTSPS and SRT listeners is now one of 5120 on the whole server, [`sessions.max_players`](../reference/config.md#sessions.max_players). One listener alone may take them all.
- The limits on the players of one stream and of one address count RTSP and RTSPS apart, and no longer count RTSP publishers.
- A player over a player limit gets an answer of its own: RTMP says `NetStream.Play.Failed`, RTSP answers `PLAY` with 503 and a `Retry-After`, and SRT rejects with the code 1402. Before, it was told that the stream is unknown.
- An HLS or DASH session of a stream with long segments stays open for twice the longest segment, when that is more than [`sessions.idle_timeout_sec`](../reference/config.md#sessions.idle_timeout_sec). A short timeout ended sessions that were still playing.
- A viewer has twice a segment's length to read a segment longer than 5 seconds, live or recorded. One whose link was barely fast enough was cut off after 10 seconds before.
- The redirect that answers a range of a recording asked for with a token no longer carries `Referrer-Policy: no-referrer`, so that a policy's `allowed_domains` can judge the request that follows. No `Referer` holds the token.

#### Transcoding

- The server checks the `preset`, the `b_frames` and the `max_bitrate_kbps` of a rendition when it reads the config. A rendition with a wrong one failed only when its stream started.
- A rendition's [`b_frames`](../reference/config.md#streams.transcode.renditions.b_frames) of `0` means no B-frames, as it does for the encoders and as it did in v1. It meant the default, 2, before.
- An NVIDIA card that encodes fewer B-frames than a rendition asks for keeps the rendition, with the most it encodes. The rendition fell back to libx264 before. The stream status counts it in `transcoder.bframes_capped`, and [`openstreamer_transcoder_bframes_capped_total`](../reference/metrics.md#the-transcoder) does too. See [NVENC and its fallback](../concepts/transcoding.md#nvenc-and-its-fallback).
- A watermark always stays inside the picture. The margin pushed a part of a large one out of it before.
- The [wire protocol](../reference/wire-protocol.md) between the server and `ostranscoder` is at version 4, for the new settings of a rendition.

#### Documentation

- The docs install a release archive, not only a build from source: [Install a release archive](../getting-started/install.md#install-a-release-archive) downloads, checks and installs one.

### Fixed

#### Inputs

- A stream goes back by itself to an input above the active one that is a looping file of a VOD mount, even one shorter than 10 seconds. Since v2.0.0 such a stream stayed on its backup, and read the file as fast as the disk served it while it waited. See [the fail-back](../concepts/streams-and-failover.md#the-fail-back).
- Two `udp://` inputs on different multicast groups with the same port no longer mix. On Linux, each also took the other's datagrams, and those of a group that another program on the host had joined on that port. For IPv6 groups the fix needs Linux 4.20 or later.
- An RTSP input whose server ends the session reads to the end of what the server sent. It could lose the last media, with the error `broken pipe`.

#### Outputs

- An HLS playlist never loses a segment while the rest lasts less than three times its `EXT-X-TARGETDURATION`, as HLS asks. After one segment longer than twice the others, the window of six was too short for that, and a player could start on the segment that left next. Such a playlist now lists more segments.
- The DASH manifest of a stream whose segments are longer than 2 seconds suggests a delay of three of its longest segment, and says that six of them stay available. It counted segments of 2 seconds before, so a player could be sent past the last segment and stall. Streams with 2 second segments keep their manifest.
- The HLS playlists of an H.264 source with open groups of pictures no longer carry `EXT-X-INDEPENDENT-SEGMENTS`, live or from a recording: the first pictures of its segments need the segment before. A recording made before keeps the tag for the media it holds.
- One client address may have 32 connections to an RTSP or an RTMP listener that do not play or publish yet, in place of 4, and one listener 512, in place of 64. A wall of cameras, or an encoder with five pushes, that connected at once lost some of them without a word. One connection more is now told: RTSP answers 503 with a `Retry-After`, and RTMP `NetConnection.Connect.Rejected`. Over RTSPS and RTMPS it is still closed.
- An SRT listener no longer shares its port with an SRT listener of another program on the host. Each caller reached only one of the two. The second one now fails with `address already in use`. A multicast `udp://` input on the port of an SRT listener is refused too, but for an IPv6 group beside a listener on `0.0.0.0`.
- An SRT session with a passphrase changes its key only once the receiver has the new one. An outage of a second at the change was enough to leave the receiver without a picture until the next change, at 50 Mbit/s an hour later.
- A new `sessions.token_secret` ends only the sessions on an old token. It could end one that opened on a new token in the same instant.

#### The transcoder

- The transcoder process no longer grows with every epoch of its stream, such as each loop of a file. Since v2.0.0 the process of a looping file with a 720p and a 480p rendition held 2 GB after 60 hours, five times what it needs. [The transcoder's memory](../concepts/transcoding.md#memory) gives the amounts.

#### Config and archives

- `GET /api/v1/config` hides a password in a comment written as `# ;password = …`, too. It also keeps the blank lines of a config that has a `#` inside single quotes.
- The release archives carry the licence of everything in them: of every library built into the bundled FFmpeg (`LICENSE-libraries/`), of Go and the Go modules (`LICENSE-go/`), and of what the console ships (`LICENSE-console/`). Those of v2.0.0 carried only FFmpeg's own.

## Upgrade guide

### From v2.0.0

Install the server and `ostranscoder` of the same release, as [Upgrade](../how-to/upgrade.md) describes. With one of v2.0.0 and one of this release, each stream that encodes or makes thumbnails fails with a version error.

A config file of v2.0.0 behaves as before, except in the points below. Most files meet none of the first nine; the last two hold for every server.

#### Check before the upgrade

Each of these can keep a stream, or the server, from running.

1. **A rendition with a wrong value is refused.** Look at every stream and template, those that you no longer use too:
   - A `preset` must be one of its encoder's, in lower case: write `veryfast` for `VeryFast` or for the number `2`. `x264` does not take `p4`, and `nvenc` takes only `p1` to `p7`. [`preset`](../reference/config.md#streams.transcode.renditions.preset) lists them.
   - `b_frames` must be from -1 to 3, and `max_bitrate_kbps` not below 0.

   The start skips such a stream: it is in no status, and `load_errors` of [`GET /api/v1/config/status`](../reference/api.md#get-api-v1-config-status) names it by its place in the file. Until you correct the file, every reload and every edit of any stream through the API answers `422 invalid_config`. See [Read the status of the config](../how-to/troubleshoot.md#read-the-status-of-the-config).
2. **An input URL with an unknown query key is refused.** v2.0.0 ignored such a key. The stream is left `stopped`, also when the input is only a fallback or the template's, and `load_errors` names it. Remove these from the URL:
   - `udp://`: every key but `iface`, such as `fifo_size`, `buffer_size`, `pkt_size` or `source`. A password is refused too.
   - `srt://`: every key but `mode`, `latency`, `streamid` and `passphrase`, such as `pbkeylen`, `maxbw` or `rcvlatency`.
   - `rtmp://` and `rtmps://` with `mode=listen`: every key but `mode`.
   - `copy://`: the whole query.
3. **A name before the `@` of a `udp://` URL is an interface.** The server joins the group on it, where v2.0.0 ignored the name. Check that it is an interface of the server. An address there is refused.
4. **An IPv4 multicast group is taken only from the interface it was joined on.** An input without `iface` that worked only because another program had joined the group on another interface now needs `iface`.
5. **A multicast `udp://` input shares its port only with other groups.** The port may no longer be that of `server.srt.listen`, of an SRT listen input, or of a `udp://` input on an address that is no group, one of the same stream included. An IPv6 group beside an SRT listener on `0.0.0.0` is excepted. A stream that breaks this rule is left `stopped`, and its status names the other side. Move one of the two to another port.
6. **The port of `server.srt.listen` must be free.** When another program on the host holds the UDP port, such as a second Open Streamer, the server exits with `bind: address already in use`. An SRT listen input on such a port fails, and is tried again until the port is free. As root, `ss -lunp` lists the UDP ports in use, with their programs.

These change what a running stream does:

7. **`b_frames: 0` means no B-frames.** v2.0.0 read it as the default, 2. Take the key out to keep them: without them the picture needs a little more bitrate for the same quality.
8. **An `nvenc` rendition stays on a card that encodes fewer B-frames than it asks for.** It fell back to libx264 before. Set `b_frames: 0` to ask for none.
9. **A watermark stays inside the picture.** One that reached out of it moves, such as an image of `size_pct: 100` or a text whose border was wider than its margin.
10. **The server takes 5120 players in all, and one listener is no longer limited to 1024.** If you sized a host by the old limit, set `sessions.max_players`.
11. **A silent input fails after 5 seconds, or after 10 when it is the only one.** Both were 4, so `input.failed` comes 1 or 6 seconds later. No key sets these limits.

#### Check your API clients and monitors

- A client that refuses unknown fields must accept the new ones in the stream documents, the status, the session records and the data of `input.switched`, and the new value `metadata` of `applied`.
- A client that adds or renames a user through `PUT /api/v1/config` must send a password hash for that user. One that copied hashes out of `GET /api/v1/config`, as a backup for example, must read the config file instead.
- A reload or an edit that changes a media listener acts at once: it ends the players and publishers of a listener that it closes. v2.0.0 waited for the restart. An edit that names an address the server cannot bind is refused, where v2.0.0 stored it and failed at its next start.
- A consumer of `session.ended`, or of `openstreamer_sessions_revoked_total`, meets the new reasons `listener_closed` and, once you use policies, `policy`.
- A monitor that recognised a full listener by RTMP's `NetStream.Play.StreamNotFound`, RTSP's 404 or SRT's code 1003 must look for `NetStream.Play.Failed`, 503 and 1402.

### From Open Streamer v1

Move the server as the guide of v2.0.0, [From v1](v2.0.0.md#from-v1), describes. This release adds places for these settings of v1:

- **Names.** Write a stream's `name` as `title`, and its `description` and `tags` under the same keys. v1 set no limits on them. This server takes a title of up to 128 characters, a description of up to 1024, and up to 16 tags of up to 32 characters each. It refuses a tag that holds a comma or is written twice, and a control character other than a line break in the description.
- **Inputs.** `insecure_tls` on an `https://` URL is the scheme `https+insecure://`. An `input_packet_timeout_sec`, 30 seconds in v1 by default, has no counterpart: a silent input fails after 5 seconds, or after 10 when it is the only one.
- **Renditions.** The `codec` values `h264`, `h265` and `av1` keep their names, and an encoder's name such as `hevc_nvenc` is `codec: h265` with `encoder: nvenc`. `width`, `resize_mode`, `framerate`, `profile` and `level` keep their names and values, with three differences. A `framerate` of `0` is left out, and one above the source's stays at the source's. A framerate or a level with a decimal point needs quotes. `resize_mode` needs both a `width` and a `height`.
- **Keyframes.** The `keyframe_interval` of each rendition, in whole seconds, is one `transcode.video.keyframe_interval_sec` for the whole ladder, from 1 to 10. v1's `gop`, in frames, has no counterpart.
- **Deinterlacing.** `interlace` is `transcode.video.deinterlace`, with the same values.
- **B-frames.** `bframes` is `b_frames`. `0` is none in both, and the most is 3 here. Leave the key out for a negative value, which was the encoder's default in v1.
- **Audio.** A `volume` in decibels, such as `+9dB`, is `gain_db: 9`. A `volume` that is a factor is 20 times its decimal logarithm: `2` is `gain_db: 6`, and `0.5` is `gain_db: -6`. A factor of `0`, silence, has no counterpart: the least is -30 decibels.
- **Watermark.** `offset_x` and `offset_y`, in pixels, are `margin_x_pct` and `margin_y_pct`, in percent of the picture's width and height. Write `0` for an offset that v1 did not have, to keep the watermark at the edge: without the key it stands 2 percent of the picture's height away.
- **Segments.** v1 set `live_segment_sec` and `live_window` for the whole server. Here each stream has `live.segment_sec` and `live.window_segments`, or inherits them from its template.
- **Recordings.** v1 recorded the best rendition alone, unless `dvr.profiles` was `all`. This server records the whole ladder: write `dvr.renditions: first`, or the label of the best rendition, to record one.
- **Push targets.** Write `disabled: true` for one whose `enabled` was `false` or left out, and put its `comment` in `name`, which takes 64 characters. Here a target pushes unless it is `disabled`.
- **Hooks.** Write `stream_codes.except` as `except_streams` of the target, and `stream_codes.only` as `streams`. v1 ignored `except` when `only` was set, and this server refuses both together.
- **Player limits.** Write `publisher.max_playback_conn_per_stream` as `sessions.max_players_per_stream`, and `publisher.max_playback_conn_total` as `sessions.max_players`. A negative number becomes `-1`. v1 counted the players of a stream on every protocol together, and this server counts them on each listener apart. It also admits only 64 players from one address on each listener, HTTP-TS left out, where v1 had no such limit. When many players share an address, such as behind one NAT, raise `sessions.max_players_per_address`.
- **The restart of a stream** is `POST /api/v1/streams/{name}/restart`. It answers 202 at once, not 200 once the pipeline has started, and 409, not 400, for a disabled stream. A runtime stream keeps its publisher, which had to connect again in v1.
- **Viewer rules.** Write each v1 policy as an entry of `policies`. Tokens that v1's minters sign keep working as long as the policy keeps its secret. This server refuses some values that v1 took, and its error names the key. The likely ones are:
  - A `token_secret` that is not 16 to 256 printable ASCII characters without a space, or that starts with `replace-with`. Choose a new secret, and give it to every minter.
  - A `code` longer than 64 characters.
  - An address range with bits set past its length, such as `192.0.2.7/24`. Write `192.0.2.0/24`.
  - An `allowed_domains` entry that is not a bare host name: one with a scheme, a port, a wildcard or an underscore. Write `example.com`, which also admits its subdomains.
  - An address, a country or a domain with spaces around it, which v1 trimmed. Remove the spaces, also those around a user agent: this server matches them as part of the text.
  - A country rule without `sessions.geoip_db`. In v1 such a rule had no country to match.
