---
title: Unreleased
description: The changes since the last release, and how to upgrade to them.
type: release
version: unreleased
---

These are the notes of the next release.
The pull request that bumps the version renames this page after the release's tag and dates it, as [Make a release](../contribute/release.md) describes.

## Highlights

- **Switch inputs by hand.** An editor makes any input of a running stream the active one, and it stays pinned until it fails. The switch keeps the transcoder and the players. [Switch inputs by hand](../how-to/switch-inputs-by-hand.md) shows how.
- **Live statistics for every stream.** The status shows what each input delivers and loses, the bitrate, picture and frame rate of each track, and how each rendition keeps up. [Read stream statistics](../how-to/read-stream-statistics.md) explains the numbers.
- **Playback policies.** A named policy admits viewers by address, country, user agent, website or token, on every output. An edit of it reaches the viewers within about a second and restarts nothing. [Restrict playback with policies](../how-to/restrict-playback-with-policies.md) writes one.
- **H.265 and AV1 renditions.** A rendition encodes H.264, H.265 or AV1, in software or on an NVIDIA card, and goes out on every output that carries its codec. [Encode H.265 and AV1](../how-to/transcode.md#encode-h.265-and-av1) writes a ladder.
- **Segments made to measure.** A stream sets the length of its HLS and DASH segments and how many the playlists list, for a shorter delay or a steadier picture. [Set the segment length and the window](../how-to/set-the-segment-length.md) chooses the two.
- **Renditions made to measure.** Each rendition takes its own width, resize mode, framerate, profile and level, and a ladder takes a keyframe interval and a deinterlacer. [Transcode](../how-to/transcode.md) sets them.

## Changes

### Added

#### Streams

- A stream takes a [`title`](../reference/config.md#streams.title), a [`description`](../reference/config.md#streams.description) and [`tags`](../reference/config.md#streams.tags), in any script. They are for people: the `name` stays the identifier, no template gives them, and no metric carries them. The stream's document holds all three, and its status the title and the tags. An edit of them touches nothing that runs, and the API and the event [`stream.updated`](../reference/events.md#stream-events) say `metadata`, a new value of `applied`.

#### Inputs and statistics

- [`POST /api/v1/streams/{name}/inputs/{index}/activate`](../reference/api.md#post-api-v1-streams-name-inputs-index-activate), for editors: it switches a running stream to an input and pins it. The pin clears when the input fails, once input 0 is active, and at a rebuild or a restart.
- [`POST /api/v1/streams/{name}/restart`](../reference/api.md#post-api-v1-streams-name-restart), for editors: it ends the running generation of one stream and builds it again from the same config, so the inputs reconnect and the transcoder is a new process. The new event [`stream.restarted`](../reference/events.md#stream-events) reports it, and [`openstreamer_stream_restarts_total`](../reference/metrics.md#streams) counts it under `reason="operator"`. [Restart one stream](../how-to/troubleshoot.md#restart-one-stream) shows how.
- An HLS or HTTP-TS input takes [`https+insecure://`](../reference/inputs.md#https-insecure), which reads an HTTPS origin without checking its certificate, as `rtmps+insecure://` and `rtsps+insecure://` do for theirs. The check is off for the host and port of the URL alone.
- The stream status, `GET /api/v1/status` and [`GET /api/v1/streams/{name}/status`](../reference/api.md#get-api-v1-streams-name-status), gains these fields:
  - `pinned_input`: the input that a manual switch pinned, or `-1`.
  - `input_stats`: the `state`, `bitrate_kbps`, last `errors` and `packet_loss` of each input.
  - `bitrate_kbps` for each entry of `tracks`, with `width`, `height` and `fps` for video, and `channels` and `sample_rate` for audio.
  - `renditions`: the measured bitrate, `fps`, `speed`, `restarts` and tracks of each rendition.
- The event [`input.switched`](../reference/events.md#input-events) gains `reason`: `failover`, `failback`, `manual` or `edit`.
- The [metrics](../reference/metrics.md#streams) `openstreamer_stream_input_bytes_total`, `openstreamer_stream_input_frames_total`, `openstreamer_stream_input_packets_lost_total` and `openstreamer_stream_input_packets_received_total` for each input, and `openstreamer_track_bytes_total` and `openstreamer_track_frames_total` for each track of the source and of each rendition.

#### Playback policies

- [`sessions.geoip_db`](../reference/config.md#sessions.geoip_db) names a MaxMind country database for the country rules of policies. A reload reads a file that changed.
- Playback policies: the config's new `policies` section holds named rules on addresses, countries, user agents, referring sites and tokens. A stream or a template names one in its new `playback_policy` key, which a stream inherits from its template as the other units. See [`policies`](../reference/config.md#policies) and [`streams.playback_policy`](../reference/config.md#streams.playback_policy).
- The policy routes: [`GET /api/v1/policies`](../reference/api.md#get-api-v1-policies), and `GET`, `PUT` and `DELETE` of [`/api/v1/policies/{code}`](../reference/api.md#put-api-v1-policies-code). A response shows a policy's `token_secret` as `xxxxx`, and a `PUT` that sends `xxxxx` back keeps the stored secret. A policy that a stream or a template names is refused removal with `409 policy_in_use`.
- [`openstreamer sign-token -policy CODE`](../reference/cli.md#openstreamer-sign-token) signs a policy's play token with the policy's own `token_secret`, in the token format of Open Streamer v1, so v1's external minters keep working.
- The play gate enforces a stream's playback policy on every output: its rules first, then the token check, where `require_token` accepts a server play token or a token of the policy, and `play_auth` still accepts only a server token. A refusal counts in [`openstreamer_play_refused_total`](../reference/metrics.md#play-sessions-and-tokens) with the new reason `policy` (or `missing`, `invalid` or `expired` for `require_token`), and in the new `openstreamer_policy_refused_total{policy,reason}`. HTTP-TS, RTMP, RTSP and SRT sessions that a policy edit no longer admits end with the new reason `policy`, which [`openstreamer_sessions_revoked_total`](../reference/metrics.md#play-sessions-and-tokens) counts them under. A session's record gains `token_kind`, `server` or `policy`, and `authorized` is true for either kind.
- A new `sessions.token_secret` ends the sessions on tokens of the old one under a policy's `require_token` too, as it does under `play_auth`, with the reason `auth`. Sessions on a token of the policy stay. They also stay when the policy, or the stream's move to another policy, asks for no token any more.
- [`GET /api/v1/policies/{code}/status`](../reference/api.md#get-api-v1-policies-code-status) lists the streams (configured and runtime) and the templates that use a policy, and its refusals by reason. The play gate takes the user agent from HTTP's `User-Agent` header, RTSP's `User-Agent` request header and RTMP's connect `flashVer`, and the Referer from HTTP only; neither is logged or kept.
- The opt-in event [`session.refused`](../reference/events.md#session-events) reports each refused play request, rate-limited apart from the other session events. The new `openstreamer_sessions_refused_events_suppressed_total` counts the ones its limit left out.

#### Sessions and player limits

- [`sessions.max_players_per_stream`](../reference/config.md#sessions.max_players_per_stream), `sessions.max_players_per_address` and `sessions.max_players` set the limits on the players of HTTP-TS, RTMP, RTSP and SRT, which were fixed before. HTTP-TS had none, and still has none by default. An edit applies to the next player, and ends nobody. A refusal counts in [`openstreamer_play_refused_total`](../reference/metrics.md#play-sessions-and-tokens) with the new reason `limit`, and `session.refused` names the limit. See [Limit the players](../how-to/limit-players.md).
- Each session record, and the events `session.started`, `session.ended` and `session.refused`, name the `country` of the client's address when [`sessions.geoip_db`](../reference/config.md#sessions.geoip_db) knows it.

#### Transcoding

- A rendition's [`codec`](../reference/config.md#streams.transcode.renditions.codec) is `h264`, the default, `h265` or `av1`. Its software encoder is libx264, libx265 or SVT-AV1, which the new values `x265` and `svtav1` of `encoder` name, and `nvenc` encodes each codec on an NVIDIA card that has its encoder. See [Encoders](../concepts/transcoding.md#encoders).
- A rendition takes a [`profile`](../reference/config.md#streams.transcode.renditions.profile) and a [`level`](../reference/config.md#streams.transcode.renditions.level) of its codec. `main10` encodes H.265 with 10 bits for each sample, and `baseline` H.264 without B-frames.
- A rendition takes a `width`, alone or with a `height`. With both, `resize_mode` pads, crops, stretches or fits the source's picture, by the aspect ratio a screen shows. With a rendition that crops, a watermark sits inside the part of the picture that every rendition keeps. See [Shape and rate](../concepts/transcoding.md#shape-and-rate).
- A rendition takes a `framerate`: a rate below the source's drops pictures evenly, and no picture is ever duplicated. See [Lower the framerate](../how-to/transcode.md#lower-the-framerate).
- The new block `transcode.video` holds the settings of every rendition's video. A stream inherits it from its template as the other units.
  - `keyframe_interval_sec` gives every rendition of a ladder a keyframe at the same times, every 1 to 10 seconds, whatever the source's keyframes and the renditions' framerates. See [Keyframes and alignment](../concepts/transcoding.md#keyframes-and-alignment).
  - `deinterlace` deinterlaces an interlaced source once, before every rendition, with FFmpeg's bwdif filter: `auto` the pictures that the source marks as interlaced, `tff` or `bff` every picture. The framerate stays the source's. See [Deinterlacing](../concepts/transcoding.md#deinterlacing).
- [`transcode.audio.gain_db`](../reference/config.md#streams.transcode.audio.gain_db) makes the audio of a ladder louder or quieter, by -30 to 30 decibels. A change reaches the running stream with no break in the audio.
- The watermark takes [`margin_x_pct`](../reference/config.md#streams.transcode.watermark.margin_x_pct) and [`margin_y_pct`](../reference/config.md#streams.transcode.watermark.margin_y_pct), its distances from its corner in percent of the picture's width and height. A change is applied live, as the watermark's others are.
- An `nvenc` rendition of any codec falls back to that codec's software encoder when the card cannot open it. A card that encodes fewer B-frames than a rendition asks for keeps the rendition, with the most it encodes, and counts it in the stream status's `transcoder.bframes_capped` and in the metric [`openstreamer_transcoder_bframes_capped_total`](../reference/metrics.md#the-transcoder). See [NVENC and its fallback](../concepts/transcoding.md#nvenc-and-its-fallback).
- [`ostranscoder -probe nvenc CODEC`](../reference/cli.md#ostranscoder) says whether the card encodes `h264`, `h265` or `av1`, and with how many B-frames, and `ostranscoder -probe encoders` lists the encoders that the transcoder has.
- The server asks its transcoder at start which encoders it has, and refuses a rendition whose software encoder is missing, in place of a transcoder that fails at every start. See [the transcoder's process](../concepts/transcoding.md#the-process).
- The stream status gives the RFC 6381 codecs of each track, in `tracks[].codecs`, and of each rendition, in `renditions[].codecs`, as the `CODECS` of the HLS master does: a page can ask `MediaSource.isTypeSupported` whether its browser plays a rendition.

#### Configuration

- [`server.log.level`](../reference/config.md#server.log.level) is applied by every reload and every edit through the API, and no longer waits in `restart_required`. `server.log.format` still needs a restart.
- The media listeners change without a restart: the keys of [`server.http`](../reference/config.md#server.http.listen), `server.rtmp`, `server.rtsp` and `server.srt`, with their `tls_listen`, `app`, `udp`, `srtp` and `latency_ms`. An edit opens, closes or replaces one listener, and the other listeners, every stream and every recording go on. See [Change a listener](../how-to/reload-the-config.md#change-a-listener).
  - An address that cannot be bound refuses the edit with `422 invalid_config`, which names the key. Nothing of the edit is applied, and the listener in force stays.
  - One edit may add a listener and turn on its output. An edit that closes a listener under a stream that still has the output on is refused.
  - The players and publishers of a listener that closes end with the new reason `listener_closed`, in [`session.ended`](../reference/events.md#session-events) and in [`openstreamer_sessions_revoked_total`](../reference/metrics.md#play-sessions-and-tokens). A stream that reads `publish://` keeps running while its publisher connects again on the new address.
  - `endpoints` of [`GET /api/v1/me`](../reference/api.md#get-api-v1-me) shows the ports and the apps in force after the edit.
  - `server.api`, the paths of `server.tls`, `server.transcoder.binary`, `server.assets_dir` and `server.log.format` still need a restart. So does a TLS listener, or `server.rtsp.srtp`, in a server that started without `server.tls`.

#### Outputs

- The new block `live` of a stream sets the segments of HLS, in both its forms, and DASH. [`segment_sec`](../reference/config.md#streams.live.segment_sec), 1 to 10 and 2 by default, is the least length of a segment, which ends at the next keyframe. [`window_segments`](../reference/config.md#streams.live.window_segments), 3 to 60 and 6 by default, is how many the playlists list. The two are at most 300 seconds together. An edit is applied while the stream plays: no player is disconnected, and a recording goes on. A stream inherits the block from its template as the other units. Open Streamer v1 set `live_segment_sec` and `live_window` for the whole server.
- H.265 and AV1 renditions go out on every output that can carry them: HLS's fragmented MP4 form and DASH as `hvc1` and `av01`, the recordings, and RTMP over Enhanced RTMP, which now carries AV1 too. HLS's MPEG-TS form leaves the AV1 renditions out, and a ladder that sends AV1 to `httpts`, `srt` or `rtsp` is refused with a 422 that names the output. See [Codecs and outputs](../concepts/transcoding.md#codecs-and-outputs).
- The playlists of every encoded rendition carry `EXT-X-INDEPENDENT-SEGMENTS`, those of H.265 and AV1 included, since the encoders start every segment with a picture that needs no other. Before, only H.264 had it.
- [`dvr.renditions`](../reference/config.md#streams.dvr.renditions) chooses which renditions of a ladder are recorded: `all`, the default, `first`, or a list of labels. A change is applied to the running stream and loses no segment. The guide compares [the disk that each choice uses](../how-to/record-and-play-back.md#choose-the-renditions-to-record).
- The index of a recording keeps the label of each rendition. A recording made before still plays, and v2.0.0 reads one made by this release.
- A stream that copies an AV1 rendition of another stream can encode a ladder of its own from it, and make its thumbnails. The transcoder decodes AV1 with libdav1d.
- A push target can be switched off and named. [`outputs.push[].disabled`](../reference/config.md#streams.outputs.push.disabled) keeps a target in the config with its key and does not connect to it, and [`outputs.push[].name`](../reference/config.md#streams.outputs.push.name) names it for people. Both show in the stream status, where a target that is off has the state `disabled`. An edit of either touches no other target and no viewer. See [Name a target, and switch it off](../how-to/push-to-another-server.md#name-a-target-and-switch-it-off).

#### Webhooks

- [`webhooks.targets.except_streams`](../reference/config.md#webhooks.targets.except_streams) names up to 256 streams whose events a target does not get, in place of `streams`. An edit of it is live, and the target keeps the events it holds.

### Changed

- An HLS or DASH session of a stream with long segments stays open for twice the longest segment, when that is more than [`sessions.idle_timeout_sec`](../reference/config.md#sessions.idle_timeout_sec). A viewer asks for a playlist about once in a segment, so a short timeout ended sessions that were still playing.
- A viewer has more than 10 seconds to read a segment longer than 5 seconds, live or recorded: twice the segment's length. One whose link was barely fast enough was cut off before.
- [`GET /api/v1/config`](../reference/api.md#get-api-v1-config) shows each user's password hash as `xxxxx`, as it shows the other secrets, a hash in a comment included. A `PUT` that sends `xxxxx` back keeps the stored hash of the user with the same name. For a new or a renamed user it is refused with `422 invalid_config`, which names `users[i].password`. A log line, an error or an event that quoted a hash from a mistyped config shows `xxxxx` too. See [`users.password`](../reference/config.md#users.password).
- The server waits longer for a source that goes silent. With a backup, the active input fails after 5 seconds without a frame, and with no other input after 10. Both were 4 seconds before, which a source could reach when its network was down for 3 seconds. The deadline of a switch by hand moves with it, from 14 to 15 seconds by default. See [the active input](../concepts/streams-and-failover.md#the-active-input).
- The wire protocol between the server and `ostranscoder` is at version 4, for the new settings of a rendition. See [Wire protocol](../reference/wire-protocol.md).
- The docs install a release archive, not only a build from source: [Install a release archive](../getting-started/install.md#install-a-release-archive) downloads, checks and installs one, and [Run as a service](../how-to/run-as-a-service.md) and [Upgrade](../how-to/upgrade.md) take either.
- An MPEG-TS output, HLS's MPEG-TS form, HTTP-TS or SRT, leaves out a track whose codec MPEG-TS cannot carry, and goes on with the others. It failed before. An RTSP session leaves such a track out of its SDP in the same way. Only an AV1 track that a stream copies from another one reaches them, and each session of HTTP-TS, SRT or RTSP logs it once.
- A player over a player limit gets an answer of its own: RTMP says `NetStream.Play.Failed`, RTSP answers `PLAY` with 503 and a `Retry-After`, and SRT rejects with the code 1402. Before, RTMP and RTSP answered as for an unknown stream, and SRT with the code 1003.
- The limits on the players of one stream and of one address now count RTSP and RTSPS apart, and no longer count RTSP publishers.
- The redirect that answers a range of a recording asked for with a token no longer carries `Referrer-Policy: no-referrer`. A browser applied it to the request that follows, so a page of a website in a policy's `allowed_domains` was refused. The playlist itself still carries it, and no `Referer` holds the token.

- A rendition's [`b_frames`](../reference/config.md#streams.transcode.renditions.b_frames) of `0` now means no B-frames, as it does for the encoders and as it did in v1. It meant the default before. Leave the key out for the default of 2. `-1` still means none.
- A watermark whose margin leaves no room for it, such as an image of `size_pct: 100`, now stops at the opposite side of the picture. The margin pushed a part of it out of the picture before.

### Fixed

- The DASH manifest of a stream whose segments are longer than 2 seconds, such as one with rare keyframes, now suggests a delay of three of its longest listed segment, and says that six of them stay available. Both counted segments of 2 seconds before, so at 10 second segments a player was sent past the last segment and stalled. The delay is at most what the last six listed segments last together, but never under 6 seconds. DVR's rolling DASH suggests the same delay, judged on its last six segments. Streams with 2 second segments keep their manifest.
- An HLS playlist never loses a segment while the rest lasts less than three times its `EXT-X-TARGETDURATION`, as HLS asks. After one segment longer than twice the others, the window of six was too short for that, and a player could start on the segment that left next. Such a playlist now lists more segments.
- The HLS playlists of an H.264 source with open groups of pictures no longer carry `EXT-X-INDEPENDENT-SEGMENTS`, live or from a recording. Its segments start on a recovery point and not on an IDR picture, and the first pictures of such a segment need the one before it. The tag is written only while every segment listed starts on an IDR picture, or comes from the server's encoders. A recording made before keeps the tag for the media it holds.
- A stream goes back by itself to an input above the active one that is a looping file of a VOD mount, even one shorter than 10 seconds. Since v2.0.0 each loop of the file started the 10 seconds of the fail-back again, so such a stream stayed on its backup. While it waits, the file is now read at its own pace: it was read as fast as the disk served it, and its `input_stats` showed many times its bitrate. See [the fail-back](../concepts/streams-and-failover.md#the-fail-back).
- `GET /api/v1/config` hides a password in a comment written as `# ;password = …`, too. It also keeps the blank lines of a config that has a `#` inside single quotes.
- The release archives now carry the licence notice of every library built into the bundled FFmpeg (`LICENSE-libraries/`), including the code vendored in them and the Rust crates of rav1e and librsvg with Rust's standard library. Since v2.0.0 they carried only FFmpeg's own licence.
- Every release archive now carries the licences of Go and of the Go modules in its programs (`LICENSE-go/`), and those that the console ships (`LICENSE-console/`). The archives of v2.0.0 left them out.
- The transcoder process no longer grows with every epoch of its stream, such as each loop of a file. Since v2.0.0 the process of a looping file with a 720p and a 480p rendition held 2 GB after 60 hours, five times what it needs. The process now stays where its first dozen epochs put it. [The transcoder's memory](../concepts/transcoding.md#memory) gives the amounts.
- An RTSP input whose server ended the session could lose the last media the server had sent. A receiver report or a keepalive sent in that instant failed and ended the session at once, with the error `broken pipe`. The input now reads to the end of what the server sent, and ends as it does at any other end of the session.
- An SRT listener, of `server.srt.listen` or of an SRT listen input, no longer shares its port with an SRT listener of another program on the host, such as a second Open Streamer. Both could bind one port before, and each caller reached only one of the two. The second one now fails with `address already in use`, as every other listener does. Two listeners of one server on one address are refused as before, and so is a multicast `udp://` input on the port of one.
- An SRT session with a passphrase changes its key, every 2^24 packets, only once the receiver has the new one. When an outage lost the announcement of the new key, the receiver could not decrypt the stream until the next change. At 50 Mbit/s an outage of a second at the change was enough, and the next change came an hour later.
- Two `udp://` inputs on different multicast groups with the same port no longer mix. On Linux, each also took the other's datagrams, and those of a group that another program on the host had joined on that port. For IPv6 groups the fix needs Linux 4.20 or later.
- A `udp://` URL no longer ignores what it does not know. The name of the interface may stand before an `@` in front of the address, as in Open Streamer v1. An unknown query key is refused with a 422 that names the key the server reads, `iface`. See [`udp://`](../reference/inputs.md#udp).
- A `udp://` input asks for a receive buffer of 16 MiB in place of 4, so it loses less in a burst. Linux gives at most `net.core.rmem_max`: see [The receive buffer](../reference/inputs.md#the-receive-buffer).
- A new `sessions.token_secret` could end, with the reason `auth`, a session that opened on a new token in the same instant. Only the sessions on an old token end now.

## Upgrade guide

Install the server and `ostranscoder` of the same release. Most installations have nothing more to do: a config file of v2.0.0 behaves as before, with three exceptions. They are the renditions that the second to the fifth points name, the `udp://` inputs that the sixth to the eighth name, and an SRT port that something else also holds, which the next two name.

- The wire protocol of the transcoder is at version 4. A server of this release does not run the `ostranscoder` of v2.0.0, nor the other way round: each stream that encodes or makes thumbnails fails with a version error until both come from the same release.
- The server now checks the `preset` of an `x264` rendition when it reads the config, and refuses one that libx264 does not know, such as `p4`, which is one of `nvenc`. Such a rendition was accepted before, and its transcoder failed at every start. The preset is now a name in lower case: write `veryfast` for `VeryFast` or for the number `2`, which libx264 also takes. [`streams.transcode.renditions.preset`](../reference/config.md#streams.transcode.renditions.preset) lists the presets.
- The server also refuses a rendition whose `b_frames` is not from -1 to 3, or whose `max_bitrate_kbps` is below 0, and names the key. The start accepted such a stream from the config file before, and left it stopped.
- An `nvenc` rendition on a card that encodes fewer B-frames than the rendition asks for is now encoded with fewer, stays on the card, and counts in `transcoder.bframes_capped`. It fell back to libx264 before. Set `b_frames: 0` to ask for none.
- A rendition that writes `b_frames: 0` now has no B-frames. v2.0.0 read it as the default, 2. Take the key out of such a rendition to keep its B-frames: without them the picture needs a little more bitrate for the same quality. A rendition that writes no `b_frames`, or `-1`, is as before.
- The server now refuses a `udp://` URL that holds a query key other than `iface`, such as `fifo_size`, `buffer_size`, `pkt_size` or `source`, or a password. Version 2.0.0 ignored them. A stream with such an input, its own or its template's, as the first or as a fallback, is left `stopped` at the start, and `load_errors` of [`GET /api/v1/config/status`](../reference/api.md#get-api-v1-config-status) names it. Remove the key from the URL before the upgrade.
- A name before the `@` of a `udp://` URL is now the interface on which the server joins the group. Version 2.0.0 ignored it, and joined on the interface the system chose. Check that the name is an interface of the server. An address there is refused.
- A multicast input now takes its group only from the interface it joined it on. One without `iface` that worked only because another program had joined the same group on another interface now needs `iface`.
- The server no longer starts while another program on the host, such as a second Open Streamer, holds the UDP port of `server.srt.listen`. It exits with `bind: address already in use`. Version 2.0.0 could share the port with another SRT program, although each caller reached only one of the two. An SRT listen input on such a port now fails with the same error, and the server tries it again until the port is free. Before the upgrade, give each program a port of its own: as root, `ss -lunp` lists the UDP ports in use, with their programs.
- A `udp://` input on a multicast group can no longer have the UDP port of `server.srt.listen`, or of an SRT listen input. In version 2.0.0 the two shared the port. Such a stream is now left `stopped` at the start, and its status names the other side. An edit that makes one is refused with 409. Before the upgrade, move the SRT listener or the group to another port.
- An MPEG-TS or RTSP output leaves out a track that it cannot carry, and serves the others. The session failed before. Only an AV1 track that a stream copies from another one is left out.
- A ladder that sends AV1 to `httpts`, `srt` or `rtsp` is refused, since none of them can carry it.
- `GET /api/v1/config` no longer shows a password hash. A client that adds or renames a user through `PUT /api/v1/config` must send a password hash for that user. One that copied hashes out of `GET /api/v1/config`, as a backup for example, must read the config file instead.
- A client of the API that refuses unknown fields must accept the new ones in the stream documents, the status, the session records and the data of `input.switched`, and the new value `metadata` of `applied`.
- A reload, or an edit through the API, now applies a change of `server.log.level` and of the media listeners at once. v2.0.0 stored such a change and listed its key in `restart_required` until the restart. Check a config file that holds such a change waiting for a restart before the next reload: the reload closes a listener the file no longer has, and ends its players and publishers.
- An edit that names a listen address the server cannot bind is now refused with `422 invalid_config`. v2.0.0 stored it, and the server then failed at its next start.
- A consumer of `session.ended`, or of `openstreamer_sessions_revoked_total`, meets the new reason `listener_closed`.
- To keep the display names of Open Streamer v1, write a v1 stream's `name` as `title`, and its `description` and `tags` under the same keys. v1 set no limits on them. This server takes a title of up to 128 characters, a description of up to 1024, and up to 16 tags of up to 32 characters each. It refuses a tag that holds a comma or is written twice. Its error names the key.
- A monitor that recognised a full listener by RTMP's `NetStream.Play.StreamNotFound`, RTSP's 404 or SRT's code 1003 must look for the new answers, `NetStream.Play.Failed`, 503 and 1402. The limits themselves are those of v2.0.0 until you set a key.
- To move the player limits of Open Streamer v1, write `publisher.max_playback_conn_per_stream` as `sessions.max_players_per_stream`, and `publisher.max_playback_conn_total` as `sessions.max_players`. A negative number becomes `-1`. v1 counted the players of a stream on every protocol together, and this server counts them on each listener apart.
- v1 had no limit on the players of one address. This server admits 64 from one address on each listener, HTTP-TS left out. When many players share an address, such as behind one NAT or one relay, raise `sessions.max_players_per_address`, or write `-1`.
- A stream that failed over is still switched back by itself. Only an input that an editor pinned stays.
- An input that goes silent fails after 5 seconds when the stream has another input, and after 10 seconds when it has none. No key sets these limits. Open Streamer v1 waited 30 seconds, or its `input_packet_timeout_sec`. In v2.0.0 both limits were 4 seconds, so `input.failed` now comes 1 or 6 seconds later.
- An input of Open Streamer v1 with `insecure_tls` on an `https://` URL is written with the scheme `https+insecure://`.
- A stream moved from Open Streamer v1 records its whole ladder, as in v2.0.0. v1 recorded the best rendition alone, unless its `dvr.profiles` was `all`. Write `dvr.renditions: first`, or the label of the best rendition, to record one.
- To move the push targets of Open Streamer v1, write `disabled: true` for one whose `enabled` was `false` or left out, and put its `comment` in `name`, which takes 64 characters. Here a target pushes unless it is `disabled`.
- To move the viewer rules of Open Streamer v1, write each v1 policy as an entry of `policies`. Its token format is the same, so tokens that v1's minters sign keep working as long as the policy keeps its v1 secret. This server refuses some values that v1 took, and its error names the key of each one. The likely ones are:
  - A `token_secret` that is not 16 to 256 printable ASCII characters without a space, or that starts with `replace-with`. Choose a new secret, and give it to every minter: tokens signed with the old one are refused.
  - A `code` longer than 64 characters.
  - An address range with bits set past its length, such as `192.0.2.7/24`. Write `192.0.2.0/24`.
  - An `allowed_domains` entry that is not a bare host name: one with a scheme, a port, a wildcard or an underscore. Write `example.com`, which also admits its subdomains, not `*.example.com` or `https://example.com`.
  - An address, a country or a domain with spaces around it, which v1 trimmed. Remove the spaces. Remove them from a user agent too: this server takes one with spaces, and matches the spaces as part of the text.
  - A country rule without [`sessions.geoip_db`](../reference/config.md#sessions.geoip_db). In v1 such a rule had no country to match.
- The restart of a stream in Open Streamer v1 is `POST /api/v1/streams/{name}/restart`. It answers 202 at once, not 200 once the pipeline has started. For a disabled stream it answers 409, not 400. A runtime stream is built again and keeps its publisher; v1 removed it, and its encoder had to connect again.
- Write `stream_codes.except` of a v1 hook as `except_streams` of its target, and `stream_codes.only` as `streams`. A target takes one of the two: v1 ignored `except` when `only` was set, and this server refuses both together.
- To move the transcoder settings of Open Streamer v1:
  - An audio `volume` in decibels, such as `+9dB`, is `gain_db: 9`. A `volume` that is a factor is 20 times its decimal logarithm: `2` is `gain_db: 6`, and `0.5` is `gain_db: -6`. A factor of `0`, silence, has no counterpart: the least is -30 decibels.
  - `bframes` is `b_frames`, with the same values.
  - The `offset_x` and `offset_y` of a watermark, in pixels, are `margin_x_pct` and `margin_y_pct`, in percent of the picture's width and height.
- The server has one new dependency, `github.com/oschwald/maxminddb-golang/v2`, under the ISC licence. It ships no country database.
