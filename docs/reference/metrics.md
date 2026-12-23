---
title: Metrics
description: Every metric the server exports.
type: reference
audience: [operators]
---

The server exports its metrics at `/metrics` on the API listeners, in the Prometheus text format, version 0.0.4.
A scrape needs the credentials of a user with the viewer or the editor role.
[Monitor with Prometheus](../how-to/monitor-with-prometheus.md) sets up a scrape and alert rules.

## How to read the tables

Each table has one row per metric.

- **Type** is counter or gauge, and the server exports no other type. The name of every counter ends in `_total`.
- **Labels** lists the label names of the metric's series. The text around a table gives a label's values when they are a fixed list.
- A counter counts from zero when the server starts. Some counters start again more often, and their section says when. Read a counter with `rate()` or `increase()`, which allow for that.
- A series is absent while what it describes is off. Each section says when its series exist.

The server computes every value when it is scraped, and it keeps no history.

No label holds a secret, a token, a URL, an address, a session ID or a file path.
The `route` label is a route's pattern, or one of the fixed words `unmatched` and `preflight`. The two `target` labels are a name from the config and an ID.

## The process and the Go runtime

These series always exist, except the three marked Linux only.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_build_info` | gauge | `version`, `goversion` | Always 1. `version` is the server's version, and `goversion` is the version of Go that built it. |
| `process_start_time_seconds` | gauge | None | When the server started, in seconds since the Unix epoch. |
| `process_cpu_seconds_total` | counter | None | The user and system CPU time that the process used, in seconds. Linux only. |
| `process_resident_memory_bytes` | gauge | None | The resident memory of the process, in bytes. Linux only. |
| `process_open_fds` | gauge | None | The open file descriptors of the process. Linux only. |
| `go_goroutines` | gauge | None | The number of goroutines. |
| `go_memstats_heap_alloc_bytes` | gauge | None | The bytes of allocated heap objects. |
| `go_memstats_heap_inuse_bytes` | gauge | None | The bytes in heap spans that are in use. |
| `go_memstats_sys_bytes` | gauge | None | The bytes of memory obtained from the operating system. |
| `go_gc_cycles_total` | counter | None | The garbage collection cycles completed. |

## The config

These series always exist.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_config_load_errors` | gauge | None | The number of entries in `load_errors` of `GET /api/v1/config/status`: the entries that the start skipped, and the streams that cannot run. |
| `openstreamer_config_reloads_total` | counter | `result` | Reloads of the config file, by `SIGHUP` or by `POST /api/v1/reload`. `result` is `ok` or `error`. |
| `openstreamer_config_restart_required` | gauge | None | 1 while `restart_required` of `GET /api/v1/config/status` lists a key, and 0 otherwise. |

A write of the config through the API is no reload, and it is not counted.
[Reload the config](../how-to/reload-the-config.md) explains the status.

## TLS

These series exist only when the config has a `server.tls` pair.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_tls_certificate_not_after_seconds` | gauge | None | When the certificate in force expires, in seconds since the Unix epoch. |
| `openstreamer_tls_certificate_reloads_total` | counter | `result` | Reads of the certificate files, the read at start included. `result` is `ok` for a new certificate, `unchanged` for the same one, and `error` for a pair that did not load. |
| `openstreamer_tls_handshake_failures_total` | counter | `listener` | TLS handshakes that failed. `listener` is `https`, `api`, `rtmps` or `rtsps`. A TLS listener that is off has no series. |

## Streams

`openstreamer_streams` always has its five series, and it counts runtime streams too.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_streams` | gauge | `state` | The number of streams in each state. |

| State | Meaning |
|---|---|
| `running` | An input is active. |
| `starting` | No input has been active yet in this generation. |
| `no_input` | An input was active, and none is now. |
| `backoff` | The stream failed, and it waits for its next generation. |
| `stopped` | Nothing runs the stream: it is disabled, or the server left it stopped. |

A generation is one build of a stream. The server makes a new one when the stream fails, when an edit needs a rebuild, or when an editor restarts the stream.

Each of the next metrics but the last has series for each stream that the server runs.
A stream that nothing runs, such as a disabled one, has none of them.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_stream_up` | gauge | `stream` | 1 while the stream is `running`, and 0 otherwise. |
| `openstreamer_stream_generation` | gauge | `stream` | The number of the generation that the stream serves, and 0 between two generations. |
| `openstreamer_stream_restarts_total` | counter | `stream`, `reason` | Rebuilds of the stream. `reason` is `failure`, `edit`, or `operator` for a restart that an editor asked for. |
| `openstreamer_stream_active_input` | gauge | `stream` | The index of the active input, counted from 0, and -1 while no input is active. |
| `openstreamer_stream_input_switches_total` | counter | `stream` | Switches of the active input. It starts again in every generation. |
| `openstreamer_stream_input_eof_total` | counter | `stream` | Inputs that ended and were restarted. |
| `openstreamer_stream_unmapped_frames_total` | counter | `stream` | Frames of input tracks that are outside the stream's layout. It starts again in every generation. |
| `openstreamer_stream_drift_breaks_total` | counter | `stream` | Breaks that the server made in the stream's timeline for clock drift. It starts again in every generation. |
| `openstreamer_stream_input_srtp_dropped_total` | counter | `stream`, `reason` | RTP and RTCP packets of the active input's SRTP media that the server dropped. `reason` is `auth` or `replay`. |
| `openstreamer_stream_input_bytes_total` | counter | `stream`, `input` | Media payload bytes that the inputs at each index delivered. `input` is the input's index, counted from 0. It starts again in every generation. |
| `openstreamer_stream_input_frames_total` | counter | `stream`, `input` | Frames that the inputs at each index delivered. It starts again in every generation. |
| `openstreamer_stream_input_packets_lost_total` | counter | `stream`, `input` | Packets the input's open reader lost: SRT packets dropped as never delivered in time, or RTP sequence-number gaps. It counts from zero for every reader. |
| `openstreamer_stream_input_packets_received_total` | counter | `stream`, `input` | Packets the input's open reader received: unique SRT packets delivered, or RTP packets. It counts from zero for every reader. |
| `openstreamer_stream_sessions` | gauge | `stream`, `output` | The live play sessions of the stream on one output. |

`openstreamer_stream_sessions` has a series for every stream that is not disabled, and for each of its outputs that is on.
`output` is `hls`, `dash`, `httpts`, `rtmp`, `rtsp` or `srt`.

`openstreamer_stream_input_srtp_dropped_total` exists only while the stream's active input is an RTSP pull with SRTP media.
It counts from zero for every reader of an input, so it starts again at each failover and each reopen.

`openstreamer_stream_input_bytes_total` and `openstreamer_stream_input_frames_total` have a series for each input while a generation of the stream runs.
The rates that the stream's status shows as `bitrate_kbps` are rates of these counters, so `rate()` over them agrees within the smoothing.
A live edit that moves an input in the list moves its status, but not these counters: the series of an index goes on from its last value, and counts what the input that is now there delivers.

`openstreamer_stream_input_packets_lost_total` and `openstreamer_stream_input_packets_received_total` exist only while the input has an open connection that measures loss.
That is an `srt://` caller, an `srt://` listener with a publisher connected, a `publish://` input whose current publisher came over SRT, or an `rtsp://` pull.
They count from zero for every reader, so they start again at each failover, each reopen and each new publisher.
A live edit that moves an input in the list moves its reader's counts to the new index, so leave the moment of such an edit out of a `rate()` over them.

- For SRT, a lost packet is one that the receiver dropped because it never arrived in time. A packet that went missing and was retransmitted in time is not lost.
- For an RTSP pull, a lost packet is a gap in the RTP sequence numbers.

- `auth` counts the packets that failed authentication. That includes a packet too malformed to carry a tag, an authentic packet of a ninth SSRC, a complete plain sender or receiver report, and RTCP sent as the reader's own SSRC.
- `replay` counts the packets that were replays.

## Hubs and packagers

These series exist while a generation of the stream runs, and their counters start again in every generation.
`name` is a name that the stream is served under: the stream's name or, for one rendition of a ladder, `<stream>_<label>`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_hub_subscribers` | gauge | `stream`, `name` | The subscribers of the hub that is served under `name`. |
| `openstreamer_packager_errors_total` | counter | `stream`, `name`, `kind` | Errors of the packager that makes the HLS and DASH segments of `name`. |
| `openstreamer_packager_rung_gaps_total` | counter | `stream`, `name`, `track` | Segments that the adaptive presentation of a ladder packaged without one rendition. `track` is the number of that rendition's video track. |
| `openstreamer_track_bytes_total` | counter | `stream`, `hub`, `track`, `kind` | Media payload bytes written to a track of a hub. |
| `openstreamer_track_frames_total` | counter | `stream`, `hub`, `track`, `kind` | Frames written to a track of a hub. |

The track series have one series for each live track of the stream's source hub, with `hub` set to `source`, and of each rendition's hub, with `hub` set to the rendition's label.
`track` is the track's number and `kind` is `video` or `audio`.
A rendition labelled `source` has no track series, because its series would be the source hub's.

The packager series exist while HLS or DASH is on, or the stream is recorded.

| Kind | Meaning |
|---|---|
| `mux` | The packager dropped the output of one segment in one format. |
| `codec` | The packager could not build the codec string of a track. The DASH manifest leaves that track out, and the HLS master playlist does not name its codec. |
| `anchor` | The packager placed a new stretch of the timeline without an anchor from the hub. |

## The transcoder

A stream with a ladder or a thumbnail runs a transcoder, a child process of the server.
These series exist while a generation of such a stream runs, and their counters start again in every generation.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_transcoder_up` | gauge | `stream` | 1 while a transcoder child of the stream runs, and 0 otherwise. |
| `openstreamer_transcoder_spawns_total` | counter | `stream` | Transcoder children that the server started. |
| `openstreamer_transcoder_exits_total` | counter | `stream` | Transcoder children that exited or failed to start. |
| `openstreamer_transcoder_thumbnails_total` | counter | `stream`, `result` | Thumbnails. `result` is `ok` for one that was made and `failed` for one that was not. |

Only a stream with a ladder has the next series.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_transcoder_frames_in_total` | counter | `stream` | Frames that the transcoder read from the stream's source. |
| `openstreamer_transcoder_frames_out_total` | counter | `stream`, `rendition` | Frames written to one rendition. `rendition` is the rendition's label. |
| `openstreamer_transcoder_losses_total` | counter | `stream` | Losses on the transcoder's subscription to the stream's source. |
| `openstreamer_transcoder_dropped_frames_total` | counter | `stream`, `reason` | Frames that the transcoder dropped. |
| `openstreamer_transcoder_encoder_fallbacks_total` | counter | `stream` | Renditions that fell back to the software encoder. |
| `openstreamer_transcoder_bframes_capped_total` | counter | `stream` | Renditions whose B-frames were lowered to the most that the NVIDIA card encodes. |
| `openstreamer_transcoder_encoder_refusals_total` | counter | `stream` | Transcoder children that ended because a rendition with `no_fallback` could not open its encoder. |
| `openstreamer_transcoder_media_errors_total` | counter | `stream`, `kind` | Media errors that the transcoder children reported. |

| Reason of a dropped frame | Meaning |
|---|---|
| `before_key` | Frames dropped while the transcoder waited for the keyframe that it starts from, and frames given up on when a child exited or stalled. |
| `merge` | Frames dropped where a rendition's tracks are merged. |
| `oversize` | Frames too large for the protocol between the server and the child. |
| `presentation` | Frames dropped where the renditions are merged into the adaptive presentation. |

| Kind of a media error | Meaning |
|---|---|
| `audio_corrupt` | Audio frames that the decoder rejected and skipped. |
| `video_corrupt` | Video frames that the decoder rejected and skipped. |
| `audio_dropped` | Input audio samples dropped because the audio clock drifted backward. |
| `reanchors` | Times the audio timeline was anchored again after a jump forward. |
| `dropped_tracks` | Video tracks after the first, which a child drops. |

## Pushes

Each push of a running stream has one series per metric, and the counters start again in every generation, and when a target is switched on again.
A target with `disabled: true` has no series, so an alert on `openstreamer_push_up` at 0 does not fire for it.
`target` is the push's ID: eight hexadecimal digits, the `id` of the push in the stream's status. It is never the push URL, and it changes when the server restarts.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_push_up` | gauge | `stream`, `target` | 1 while the push is publishing, and 0 otherwise. |
| `openstreamer_push_connects_total` | counter | `stream`, `target` | Publishes that the push target accepted. |
| `openstreamer_push_failures_total` | counter | `stream`, `target` | Connections and attempts of the push that failed. |
| `openstreamer_push_republishes_total` | counter | `stream`, `target` | Connections of the push that were published again for a codec change. |
| `openstreamer_push_messages_total` | counter | `stream`, `target` | RTMP messages written to the push target. |
| `openstreamer_push_resyncs_total` | counter | `stream`, `target` | Deliveries to the push that reported lost frames. |

## Outputs

These series count players across all streams. `output` is `hls`, `dash`, `httpts`, `rtmp`, `rtsp` or `srt`.
HLS, DASH and HTTP-TS always have their series. RTMP, RTSP and SRT have theirs only while the server's listener for them is on.
A counter keeps its value when an edit of the config replaces its listener, and goes on from there when a listener that was off comes back.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_output_sessions` | gauge | `output` | The players and receivers that the output serves now. |
| `openstreamer_output_sessions_started_total` | counter | `output` | The players that the output served. SRT has no series. |
| `openstreamer_output_sessions_ended_total` | counter | `output`, `reason` | The players and receivers that ended. Only RTMP, RTSP and SRT have series. |
| `openstreamer_output_resyncs_total` | counter | `output` | Deliveries that reported lost frames and were resynced. Only RTMP, RTSP and SRT have series. |
| `openstreamer_output_rejected_total` | counter | `output`, `reason` | Connection requests that the output refused. Only SRT has series. |
| `openstreamer_output_srtcp_dropped_total` | counter | `output`, `reason` | RTCP from the players of SRTP sessions that the server dropped. `output` is `rtsp`. |

An output has a series for every reason that lists it in this table, zero included:

| Reason a session ended | Outputs | Meaning |
|---|---|---|
| `deadline` | `rtmp`, `rtsp` | A write missed the write timeout. |
| `write_error` | `rtmp`, `rtsp` | A write failed in another way. |
| `codec_change` | `rtmp`, `rtsp`, `srt` | The stream's codec changed. |
| `frame_error` | `rtsp` | The server could not send a frame. |
| `hub_closed` | `rtmp`, `rtsp`, `srt` | The hub that the session read was closed, as when the stream stops. |
| `tracks_gone` | `rtsp` | The tracks that the session carried went silent. |
| `teardown` | `rtsp` | The player sent `TEARDOWN`. |
| `timeout` | `rtsp` | A session over UDP timed out. |
| `left` | `rtmp`, `rtsp` | The player closed its connection, or the connection failed outside a write. |
| `stalled` | `srt` | The receiver stopped taking data. |
| `gone` | `srt` | The receiver shut down, or its idle timeout ended it. |
| `error` | `srt` | The session failed in another way, such as an error in writing the MPEG-TS. A track whose codec MPEG-TS cannot carry does not end it: the session leaves that track out. |
| `shutdown` | `rtmp`, `rtsp`, `srt` | The output stopped. |
| `revoked` | `rtmp`, `rtsp`, `srt` | The server ended the session: a kick, an expired token, a change of `play_auth`, or a playback policy that no longer admits it. |

| Reason SRT refused a request | Meaning |
|---|---|
| `unknown` | The stream ID names no live stream of the app. |
| `mode` | The stream ID is empty, or it asks for a mode or a type that the server does not serve. An encrypted request for a stream without a passphrase counts here too. |
| `caps` | A [player limit](config.md#sessions.max_players_per_stream) is reached. The refusal also counts in `openstreamer_play_refused_total`, with the reason `limit`. |
| `mss` | The caller's packet size leaves room for fewer than 4 MPEG-TS packets in one SRT packet. |
| `secret` | The passphrase is missing or wrong. |
| `limited` | The caller gave 5 wrong passphrases in the last 10 s, so the server refused it unchecked. |

A caller that SRT refuses for its play token is counted in `openstreamer_play_refused_total`, not here.

`openstreamer_output_srtcp_dropped_total` exists only while `server.rtsp.srtp` is on. Its `reason` is one of these:

- `auth`: the packet failed authentication, or it was sent as the server's own SSRC.
- `replay`: the packet was a replay.
- `plain`: the packet was not encrypted.

## Play sessions and tokens

These series always exist, except `openstreamer_tokens_minted_total` and `openstreamer_policy_refused_total`. The first two have a series for every output and every reason, zero included.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_play_refused_total` | counter | `output`, `reason` | Play requests that the token check, the kick hold, a playback policy or a player limit refused. |
| `openstreamer_sessions_revoked_total` | counter | `output`, `reason` | Play sessions that the server ended. |
| `openstreamer_sessions_unattributed_requests_total` | counter | None | HLS and DASH segment requests that the server served without a session of their viewer. |
| `openstreamer_sessions_untracked_total` | counter | None | HLS and DASH sessions that the server served without a record, because it already held 100000 records. |
| `openstreamer_sessions_events_suppressed_total` | counter | None | HLS, DASH and HTTP-TS sessions whose `session.started` and `session.ended` events the rate limit left out. |
| `openstreamer_sessions_refused_events_suppressed_total` | counter | None | `session.refused` events that their own rate limit left out. |
| `openstreamer_policy_refused_total` | counter | `policy`, `reason` | Play requests that a playback policy refused, by the policy's code. |
| `openstreamer_tokens_minted_total` | counter | `user` | Play and publish tokens minted through the API, by the user that minted them. |

| Reason a play request was refused | Meaning |
|---|---|
| `missing` | The request has no token. |
| `invalid` | The token is malformed, is a publish token, belongs to another stream or is signed with another secret. A request to a server without `sessions.token_secret` counts here too. |
| `expired` | The token has expired. |
| `held` | The viewer was kicked in the last 60 s. |
| `policy` | The stream's playback policy refused the request by one of its rules, or the stream names a policy that does not exist. `openstreamer_policy_refused_total` says which rule. A policy's `require_token` refuses with `missing`, `invalid` or `expired` instead. |
| `limit` | A [player limit](config.md#sessions.max_players_per_stream) is reached: `sessions.max_players_per_stream`, `sessions.max_players_per_address` or `sessions.max_players`. It is always 0 for `hls` and `dash`, which have none. The event `session.refused` says which limit. |

| Reason a session was revoked | Meaning |
|---|---|
| `kicked` | `DELETE /api/v1/sessions/{id}` ended it. |
| `token_expired` | Its token expired. |
| `auth` | The stream has `play_auth`, and the session holds no token that verifies. Or `sessions.token_secret` changed, and the session holds a server token of the old one on a stream whose playback policy has `require_token`. Or the session holds a token of the policy, and the policy's `token_secret` changed. |
| `policy` | The stream's playback policy, or the policy's rules, changed, and they no longer admit the session: its IP or its country, or `require_token` turned on while the session holds no token. Only HTTP-TS, RTMP, RTSP and SRT sessions end this way. An HLS or DASH viewer's next request is refused instead. |
| `listener_closed` | An edit of the config closed or replaced the listener the session was on. Only HTTP-TS, RTMP, RTSP and SRT sessions end this way. An HLS or DASH viewer goes on when it asks another listener. |

`openstreamer_policy_refused_total` has a series for every policy in the config and every one of its reasons, zero included:

| Reason a policy refused a play request | Meaning |
|---|---|
| `ip_denied` | The client's IP is in `deny_ips`. |
| `ip_not_allowed` | The policy has `allow_ips`, and the client's IP is in none of them. |
| `country_denied` | The client's country is in `deny_countries`. |
| `country_not_allowed` | The policy has `allow_countries`, and the client's country is not one of them, or is unknown. |
| `user_agent_denied` | The client's user agent holds an entry of `deny_user_agents`. |
| `user_agent_not_allowed` | The policy has `allow_user_agents`, and the client's user agent holds none of them, or the client sent none. |
| `domain_not_allowed` | The policy has `allowed_domains`, and the request's Referer is on none of them, or the request has no Referer. |
| `geoip_unavailable` | The policy has a country rule, and no GeoIP database is in force, because the server could not read `sessions.geoip_db` at its start. |
| `missing` | The policy has `require_token`, and the request has no token. |
| `invalid` | The policy has `require_token`, and the token is neither a server play token nor a token of the policy that verifies. |
| `expired` | The policy has `require_token`, and the token has expired. |

A policy's counts run from the server's start, or from when its code was created. They survive every edit of the policy, and go when the policy is removed. A policy created again under the same code counts from zero.

A user has a series in `openstreamer_tokens_minted_total` from its first mint.
At most 256 user names have one. The mints of every further user count under the `user` value `other`.

## Publishing and runtime streams

`protocol` is `rtmp`, `rtsp` or `srt`. RTMPS and RTSPS count as `rtmp` and `rtsp`.
The three publish metrics always exist, with a series for every protocol and every reason, zero included.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_publish_refused_total` | counter | `protocol`, `reason` | Publishes that the server refused. |
| `openstreamer_publish_sessions` | gauge | `protocol` | The live publish sessions. |
| `openstreamer_publish_sessions_started_total` | counter | `protocol` | Publish sessions started. |
| `openstreamer_runtime_streams` | gauge | `template` | The runtime streams of the template that exist now. |
| `openstreamer_runtime_streams_created_total` | counter | `template` | Runtime streams created under the template. |
| `openstreamer_runtime_streams_ended_total` | counter | `template`, `reason` | Runtime streams of the template that ended. |

A template has the three runtime-stream metrics once it has `prefixes`. The series of a template that is removed stay until the server restarts.

| Reason a publish was refused | Meaning |
|---|---|
| `unknown` | No route matches the path, or the path makes no valid stream name. |
| `taken` | The name belongs to a stream that takes no publisher. |
| `busy` | The stream already has a publisher that sent in the last 2 s, or one that waits for the stream. |
| `limit` | A limit on runtime streams is reached, or more than 16 SRT publish requests are being answered at once. |
| `failed` | The runtime stream could not start. |
| `missing` | The publish needs a token and has none. |
| `invalid` | The token is malformed, is a play token, belongs to another stream or is signed with another secret. A publish to a server without `sessions.token_secret` counts here too. |
| `expired` | The token has expired. |
| `held` | The publisher was kicked in the last 60 s. |
| `encrypted` | An SRT publish came with a passphrase. Publishing over SRT is not encrypted. |
| `no_reader` | No stream took the publisher within its wait. |

| Reason a runtime stream ended | Meaning |
|---|---|
| `idle` | Its publisher stopped sending, and none came back in time. |
| `replaced` | An edit added a configured stream with its name. |
| `template_removed` | An edit removed its template, or left the template unable to take a publisher or run the stream. |
| `limit` | An edit left more streams than the server allows, so the newest runtime streams ended. |

## Recordings

These series exist only when the config has `dvr.dir`. Each recording that is open has series of each of these metrics, labelled with its stream's name.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_dvr_recording` | gauge | `stream` | 1 while media arrives at the recording, and 0 otherwise. |
| `openstreamer_dvr_bytes` | gauge | `stream` | The bytes that the recording holds on disk. |
| `openstreamer_dvr_span_seconds` | gauge | `stream` | The seconds from the oldest to the newest media that the recording lists. |
| `openstreamer_dvr_segments_total` | counter | `stream` | Segments written since the recording's archive began: its next segment number. |
| `openstreamer_dvr_dropped_segments_total` | counter | `stream`, `reason` | Segments that the recorder dropped. `reason` is `queue`, `write` or `empty`. |
| `openstreamer_dvr_retired_segments_total` | counter | `stream`, `reason` | Segments that retention took out of the recording's playlists. `reason` is `age` or `size`. |
| `openstreamer_dvr_deleted_bytes_total` | counter | `stream` | Bytes that retention deleted from disk. |
| `openstreamer_dvr_recoveries_total` | counter | `stream` | Recoveries that cut a torn tail off a chunk of the recording. |

`openstreamer_dvr_segments_total` does not start at zero with the server. It continues from the archive's segment number, and it starts again at 0 only for a new archive.

## Assets

These series exist only when the config has `server.assets_dir`, and while the server can read that directory.
`kind` is `image` or `font`.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_assets` | gauge | `kind` | The number of assets of the kind. |
| `openstreamer_assets_bytes` | gauge | `kind` | The bytes of the assets of the kind. |

## Events and webhooks

The four metrics of the first table always exist. `openstreamer_events_published_total` has one series per event type, zero included, and the [events reference](events.md) lists the types.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_events_published_total` | counter | `type` | Events that the server published. |
| `openstreamer_events_dropped_total` | counter | None | Events that the server dropped before it delivered them anywhere: its event queue was full, the server was stopping, the event named no valid stream, the event did not encode, or the event had no declared type. |
| `openstreamer_event_feed_subscribers` | gauge | None | The open subscriptions to the live event feed, `GET /api/v1/events`. |
| `openstreamer_event_feed_overflows_total` | counter | None | Subscriptions to the live event feed that the server cut because their buffer was full. |

Each webhook target that is not disabled has the next series, with every reason, zero included.
`target` is the target's `name` in the config, never its URL.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_webhook_delivered_total` | counter | `target` | Events delivered to the target. |
| `openstreamer_webhook_failures_total` | counter | `target`, `reason` | Delivery attempts that failed. `reason` is `timeout`, `transport`, `status_4xx`, `status_5xx`, `status_other` or `file`. |
| `openstreamer_webhook_dropped_total` | counter | `target`, `reason` | Events that the server gave up delivering to the target. |
| `openstreamer_webhook_queued` | gauge | `target` | Events queued for the target, the batch in flight included. |

| Reason an event was dropped | Meaning |
|---|---|
| `overflow` | The target's queue was full. |
| `rejected` | The receiver rejected the batch. |
| `removed` | The target was removed or disabled. |
| `shutdown` | The server stopped with the event still queued. |
| `attempts` | The batch failed `max_attempts` attempts. |

## The API

These series always exist, except `openstreamer_api_requests_total`, which has a series from the first request with its three labels.

| Metric | Type | Labels | Meaning |
|---|---|---|---|
| `openstreamer_api_requests_total` | counter | `method`, `route`, `code` | Requests to the API, by method, route and status code. |
| `openstreamer_api_auth_failures_total` | counter | None | Logins refused for bad credentials. |
| `openstreamer_api_auth_blocked_total` | counter | None | Requests that the login limiter refused, with status 429. |
| `openstreamer_api_sign_ins` | gauge | None | The sign-ins of the API that are live. A restart of the server sets it to 0. |
| `openstreamer_api_sign_in_refused_total` | counter | None | Requests refused, with status 401, for a sign-in token that is not valid. They are not failed logins, and `openstreamer_api_auth_failures_total` does not count them. |

- `method` is `GET`, `PUT`, `DELETE`, `POST`, `HEAD` or `OPTIONS`, and `other` for any other method.
- `route` is the pattern of the route, such as `/api/v1/streams/{name}`, and never the path of the request. A request that no route answers has the route `unmatched`. With `server.api.cors.origins` set, a CORS preflight has the route `preflight`, whatever its path.
- `code` is the status code of the answer.
