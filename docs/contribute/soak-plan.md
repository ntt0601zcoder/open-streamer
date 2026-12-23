---
title: Soak plan
description: What the seven-day soak of a release candidate runs, what it measures, and what it takes to pass.
type: reference
audience: [developers]
---

The soak runs a published release candidate for seven days, under a load that uses every kind of input and output.
A candidate that passes is promoted. A finding of severity S1 or S2 stops the clock, and the build that fixes it starts the seven days again.

The server under test is installed from its release archive, as the [install guide](../getting-started/install.md) and [Run Open Streamer as a service](../how-to/run-as-a-service.md) say.
The tool `ossoak` drives the load, samples the server every 10 s and judges what it recorded.
Its packages are in the [package list](../reference/packages.md#soak).

This page is tied to the code. `internal/soak` holds the ports, players, rows, bounds, churn options and timetable as data, and `TestSoakPlanMatchesCode` compares them with the tables below.

## What runs

Everything runs on one host.
Every listener is on `127.0.0.1`, and only the API can be moved to another address, when the soak is set up.
Containers run ffmpeg, MediaMTX and the browser of the console's tab. Their images are pinned by digest in `internal/soak/plan.go`.

### Ports

No port here is a standard media port, a fixed port of the test suite, or in the kernel's range of ephemeral ports.

| Port | Protocol | Use |
|---|---|---|
| `28080` | TCP | HTTP: HLS, DASH and MPEG-TS |
| `28443` | TCP | The same over HTTPS |
| `28081` | TCP | The API, the metrics, the console and the docs |
| `28444` | TCP | The same over HTTPS |
| `21935` | TCP | The shared RTMP listener |
| `21936` | TCP | The shared RTMPS listener, which also takes the input of `s-rtmps` |
| `25554` | TCP | The shared RTSP listener, with UDP delivery on |
| `25555` | TCP | The shared RTSPS listener |
| `29999` | UDP | The shared SRT listener |
| `21937` | TCP | The RTMP listen input of `s-rtmp` |
| `29001` | UDP | The SRT listener input of `abr-sw` |
| `25000` | UDP | The input of `s-udp` |
| `25002` | UDP | The input of `s-rtp` |
| `25003` | UDP | Reserved: ffmpeg sends the RTCP of `s-rtp`'s source here, and nothing listens |
| `29000` | UDP | The SRT listener input of `s-srtl` |
| `29100` | UDP | The source that `s-srtc` calls |
| `28554` | TCP | MediaMTX, RTSP |
| `21945` | TCP | MediaMTX, RTMP |
| `28888` | TCP | MediaMTX, HLS |
| `28090` | TCP | The webhook receiver of `ossoak` |

### Streams

| Stream | Input | Outputs and features |
|---|---|---|
| `s-rtmp` | RTMP, listening on a port of its own | HLS, DASH, HTTP-TS, RTMP, RTSP and SRT, with one player on every kind. It has the policy `soak-rules`. It is never edited, so its generation can live all week. |
| `s-rtmps` | RTMPS, on the shared listener | HLS, RTMP and RTSP, each played over TLS. |
| `s-rtsp` | RTSP pull from MediaMTX, with a user and a password | RTSP and DASH, and an RTMP push back to MediaMTX. |
| `s-hls` | HLS pull from MediaMTX, with an `Authorization` header | DASH. |
| `s-srtl` | SRT listener, encrypted | HLS. `edit-outputs` turns its HTTP-TS output on and off. |
| `s-srtc` | SRT caller, with a stream ID that holds a secret | SRT with a passphrase, and HTTP-TS. Its policy `soak-token` asks both for a token. |
| `s-udp` | MPEG-TS over UDP | HTTP-TS and HLS. `edit-timeout` changes its input timeout. |
| `s-rtp` | MPEG-TS over RTP | RTSP, played over UDP. |
| `s-httpts` | HTTP-TS pull of the server's own `s-udp` | RTMP. `edit-rebuild` changes its layout between video with audio and video alone. |
| `s-vod` | `loop.mp4`, a VOD file of 10 minutes that loops | HLS and SRT. `edit-live` changes its audio language. |
| `s-fo` | RTSP pull from MediaMTX, then a copy of `s-vod` as its backup | HLS, HTTP-TS and RTMP, and a recording that keeps one hour. It has the policy `soak-rules`. |
| `abr-sw` | SRT listener, 720p | HLS and DASH behind play tokens. Its ladder has 480p in H.264 from x264 and 360p in H.265 from x265 at 12.5 fps. It also has deinterlacing, a keyframe every 4 s, a text watermark and a thumbnail. It is never rebuilt. |
| `abr-nv` | A copy of `abr-sw`, before transcoding | HLS and RTMP. NVENC makes 720p in H.264 and 360p in H.265, with no fallback allowed, and SVT-AV1 makes 240p at 12.5 fps. It has an image watermark. It is never rebuilt, and it runs only when the soak has a free NVIDIA card. |
| `abr-churn` | A copy of `s-rtmp` | HLS. One 240p rendition from x264 and a thumbnail. `edit-rebuild` changes its bitrate, which rebuilds it. |
| `s-tpl` | A copy of `s-vod`, from the template `soak-edit` | HLS and a thumbnail. `template-rebuild` changes the template. |
| `s-churn` | A copy of `s-vod`, then `short.mp4`, a 6 s file that loops, above it | HLS. `stream-churn` deletes it and makes it again. |
| `soakrt-c0`, `soakrt-c1`, `soakrt-c2`, `soakrt-c3` | An RTMP publisher, through the prefix of the template `soak-rt` | HLS and RTMP. Runtime streams that `runtime-churn` makes and lets end. |

The config has two API users: an editor, which the tool uses for its edits, and a viewer.
Two webhook targets take every event, session events included: an HTTP target, which is `ossoak`'s receiver, and a file target that keeps three rotated files of 1 MiB.
The tool also reads the event feed of the API, so each event has a delivery to match.

### Policies

Two playback policies run all week:

- `soak-rules` allows loopback and one country, and denies one loopback address and one user agent. `edit-outputs` changes the denied user agent. The country database is a small one made for the soak, which places loopback in that country and one address of it in another.
- `soak-token` needs a token signed with a secret of its own. The tool signs those tokens itself.

An edit of the denied user agents ends no open session. The server judges only addresses, countries and tokens again.

### MediaMTX

MediaMTX is the soak's relay. It takes two RTSP publishers and the server's push, and serves RTSP over TCP, RTMP and HLS.
Publishers on the host need no login. The server's pulls of `s-rtsp` and `s-hls` log in as `soak-mtx`, and its push logs in as `soak-pub`.
Every other protocol of the relay, its API and its metrics are off.

### Canaries

A canary is a secret value that the soak plants where a leak could come from.
Hourly scans look for the canaries, and for the soak's real secrets, in everything the server shows.
The canaries are:

- a header value of the HTTP webhook target;
- the relay's read password, in the user information of `s-rtsp`'s pull and in the `Authorization` header of `s-hls`'s input;
- the relay's publish password, in the query of `s-rtsp`'s push URL;
- the passphrase of `s-srtl`'s SRT input;
- the secret part of the stream ID that `s-srtc` calls with.

The real secrets are the users' passwords, the two token secrets, the webhook secret and the SRT output passphrase.
Of all these values, only the passphrase of `s-srtl`'s input reaches a command line, because ffmpeg takes it no other way.

### Sources

The sources are ffmpeg containers that generate a test picture and a tone.
They send H.264 at 25 fps with two B-frames, and AAC at 48 kHz.
Keyframes are 2 s apart, and 4 s apart in `src-mtx`, so the DASH outputs that read it have 4 s segments.

| Source | Height | Sends to |
|---|---|---|
| `src-rtmp`, `src-rtmps` | 360 | `s-rtmp` and `s-rtmps` |
| `src-mtx` | 360 | MediaMTX over RTSP, for `s-rtsp` and `s-hls` |
| `src-fo` | 360 | MediaMTX over RTSP, for `s-fo`. `failover` pauses it and `flap` stops and starts it. |
| `src-srtc` | 360 | Calls `s-srtl`, with the passphrase |
| `src-srtl` | 360 | Listens for `s-srtc`. It exits when its caller leaves, and the tool starts it again after 5 s. |
| `src-udp`, `src-rtp` | 360 | `s-udp` and `s-rtp` |
| `src-ladder` | 720 | `abr-sw` |
| `pub-c0`, `pub-c1`, `pub-c2`, `pub-c3` | 360 | The shared RTMP listener, for 4 minutes at a time |

The standing sources and MediaMTX outlive the tool.
A tool that starts again adopts each container whose label matches the hash of its spec, starts the missing ones and removes the rest.
The `pub-c` publishers and the decode probes live only as long as the tool that started them.

### Players

Each row below is one long-lived player, written in Go on the clients of this repository.
It reads its output for the whole run, checks the output time and keeps no frames.
It reports its progress every 10 s, also while a read blocks.

| Row | Stream | Output | Sound against picture | Sees a wrap | How it plays |
|---|---|---|---|---|---|
| `out-hls-ts` | `s-rtmp` | `hls-ts` | `av-offset` | yes | HLS with TS segments |
| `out-hls-cmaf` | `s-rtmp` | `hls-cmaf` | `av-offset` | no | HLS with fMP4 segments, whose time has 64 bits |
| `out-dash` | `s-rtmp` | `dash` | `av-offset` | no | DASH |
| `out-httpts` | `s-rtmp` | `httpts` | `av-offset` | yes | MPEG-TS over HTTP |
| `out-rtmp` | `s-rtmp` | `rtmp` | `av-offset` | no | RTMP |
| `out-rtsp` | `s-rtmp` | `rtsp` | `av-offset` | no | RTSP over TCP |
| `out-srt` | `s-rtmp` | `srt` | `av-offset` | yes | SRT |
| `out-rtsp-udp` | `s-rtp` | `rtsp-udp` | `av-offset` | no | RTSP over UDP |
| `out-srt-pass` | `s-srtc` | `srt` | none | no | SRT with the output passphrase and a token of the policy `soak-token` |
| `out-https` | `s-rtmps` | `https` | `av-offset` | no | HLS over HTTPS. The three TLS players trust the soak's own CA. |
| `out-rtmps` | `s-rtmps` | `rtmps` | `av-offset` | no | RTMPS |
| `out-rtsps` | `s-rtmps` | `rtsps` | `av-offset` | no | RTSPS |
| `out-push` | `soak-push` | `push` | `av-offset-push` | no | The server's push, read from MediaMTX over RTSP |
| `out-abr-sw` | `abr-sw` | `hls-ts` | none | yes | Every variant of the master playlist, with a play token |
| `out-abr-nv` | `abr-nv` | `hls-ts` | `av-offset` | yes | Every variant of the master playlist |
| `out-abr-cmaf` | `abr-nv` | `hls-cmaf` | `av-offset` | no | Every variant of the fMP4 master playlist: H.264, H.265 and AV1 |
| `play-s-hls` | `s-hls` | `dash` | `av-offset-relay` | no | DASH |
| `play-s-rtsp` | `s-rtsp` | `dash` | `av-offset-relay` | no | DASH |
| `play-s-srtl` | `s-srtl` | `hls-ts` | `av-offset` | no | HLS with TS segments |
| `play-s-vod` | `s-vod` | `hls-ts` | `av-offset` | no | HLS with TS segments |
| `play-s-fo` | `s-fo` | `hls-ts` | `av-offset-relay` | yes | HLS with TS segments |
| `play-s-tpl` | `s-tpl` | `hls-ts` | `av-offset` | no | HLS with TS segments |
| `play-abr-churn` | `abr-churn` | `hls-ts` | `av-offset` | no | HLS with TS segments |
| `play-s-udp` | `s-udp` | `httpts` | `av-offset` | no | MPEG-TS over HTTP |
| `play-s-httpts` | `s-httpts` | `rtmp` | `av-offset` | no | RTMP |

The column "Sound against picture" names the bound that judges the offset, or none for an output that no decode probe reads.
The column "Sees a wrap" marks the rows of 33-bit time whose stream is never rebuilt, so that each sees its output time wrap.

The conform rules never read `out-push`. Its packets are MediaMTX's own, so they would judge the relay and not the server.

### Marks

Every source and both VOD files carry marks: a white flash in the picture and a tone burst in the sound, which start together.
The first mark comes 1.2 s after the source starts, and then one comes every 4 s.
For half a second on each side of a mark the picture is black and the sound is silent.
No mark stands on a keyframe, so none is the first picture of a segment.

A decode probe is one ffmpeg run that decodes 20 s of an output.
Beside the decode, it prints the brightness of each picture and the level of each few milliseconds of sound.
It does this for the first picture stream and the first sound stream of the output.
Those 20 s hold four or five marks. The probe pairs each flash with its burst, and its measure is the median offset of the pairs, sound minus picture, in milliseconds.
Fewer than three pairs give no measure.

The three DASH rows, `out-dash`, `play-s-hls` and `play-s-rtsp`, are measured beside their probe and not by it.
The tool fetches 20 s of segments, each once, while the probe runs, and ffmpeg then decodes the joined files.
The reason is ffmpeg's live DASH reader, which asks for some segments twice and leaves others out.

Every output that needs no token and no passphrase is probed and measured, about every 3 h. They fall into three groups:

- Direct rows are judged against zero, because a source starts its flash and its burst together.
- `play-s-fo`, `play-s-hls` and `play-s-rtsp` play streams that read MediaMTX. The relay places the sound of a publish late against its picture, so these rows have a wider bound, and what is judged closely is a change.
- `out-push` passed the relay twice: once into `s-rtsp`, and once more as the push was read back. It has the widest bound, and no change is judged on it, because each probe is a new session of the relay.

The measure does not see everything. [What is not soaked](#what-is-not-soaked) lists the gaps.

## Rows

A row is one thing that the soak runs or reads. Its kind decides what counts as its evidence, as [Pass conditions](#pass-conditions) says.
A cadence of none is for a row that is judged all the time, or that an event starts.

| ID | Kind | Every | What runs or is read |
|---|---|---|---|
| `in-rtmp` | input | none | The RTMP listen input of `s-rtmp`. Every input row is judged by the state of its streams and by their players. |
| `in-rtmps` | input | none | The RTMPS listen input of `s-rtmps`. |
| `in-rtsp` | input | none | The RTSP pull of `s-rtsp`. |
| `in-hls` | input | none | The HLS pull of `s-hls`. |
| `in-srt-listener` | input | none | The SRT listener inputs of `s-srtl` and `abr-sw`. |
| `in-srt-caller` | input | none | The SRT caller input of `s-srtc`. |
| `in-udp` | input | none | The MPEG-TS over UDP of `s-udp`. |
| `in-rtp` | input | none | The MPEG-TS over RTP of `s-rtp`. |
| `in-httpts` | input | none | The HTTP-TS pull of `s-httpts`. |
| `in-vod` | input | none | The looping file of `s-vod`. |
| `in-copy` | input | none | The copies of another stream, judged on `s-vod` and `s-fo`. |
| `out-hls-ts` | output | 10 s | A long-lived player: its progress, its reconnects, and the wraps and jumps of the output time. So is every output row. |
| `out-hls-cmaf` | output | 10 s | A long-lived player. |
| `out-dash` | output | 10 s | A long-lived player. |
| `out-httpts` | output | 10 s | A long-lived player. |
| `out-rtmp` | output | 10 s | A long-lived player. |
| `out-rtsp` | output | 10 s | A long-lived player. |
| `out-srt` | output | 10 s | A long-lived player. |
| `out-rtsp-udp` | output | 10 s | A long-lived player. |
| `out-srt-pass` | output | 10 s | A long-lived player. It plays on policy tokens that last 2 h and are signed again at 75 % of that. |
| `out-https` | output | 10 s | A long-lived player. |
| `out-rtmps` | output | 10 s | A long-lived player. |
| `out-rtsps` | output | 10 s | A long-lived player. |
| `out-push` | output | 10 s | A long-lived player of MediaMTX. It is judged by its progress, its output time and the decode probes. |
| `out-abr-sw` | output | 10 s | A long-lived player. |
| `out-abr-nv` | output | 10 s | A long-lived player. |
| `out-abr-cmaf` | output | 10 s | A long-lived player. |
| `play-s-hls` | output | 10 s | A long-lived player. |
| `play-s-rtsp` | output | 10 s | A long-lived player. |
| `play-s-srtl` | output | 10 s | A long-lived player. |
| `play-s-vod` | output | 10 s | A long-lived player. |
| `play-s-fo` | output | 10 s | A long-lived player. |
| `play-s-tpl` | output | 10 s | A long-lived player. |
| `play-abr-churn` | output | 10 s | A long-lived player. |
| `play-s-udp` | output | 10 s | A long-lived player. |
| `play-s-httpts` | output | 10 s | A long-lived player. |
| `abr-x264` | feature | none | The software ladder, x264 and x265, and its transcoder child. |
| `abr-nvenc` | feature | none | The NVENC ladder, with AV1 in software, its child and its two NVENC sessions. |
| `abr-churn` | feature | none | The ladder that is rebuilt, and its children. |
| `thumbnail` | feature | 1 h | The age of `abr-sw`'s thumbnail. |
| `watermark` | feature | 1 h | The status of `abr-sw` and of `abr-nv` holds no watermark error. |
| `dvr` | feature | 1 h | The recording of `s-fo`: its size, its gaps, and a playback of 10 minutes. On even hours the 10 minutes hold the failover's hole, and at 04:54 a second playback holds the flap. |
| `play-token` | feature | none | The play tokens of `abr-sw`, which last 2 h and are minted again at 75 %, and a play without a token, which must be refused. |
| `policy` | feature | 1 h | The plays that the policies must refuse, by address, country, user agent and missing token, and one that they must admit. Every refusal must be counted. |
| `webhook-http` | feature | none | Every event of the feed reaches the receiver, signed and with its header. |
| `webhook-file` | feature | none | The file target gets the events, and stays bounded. |
| `event-feed` | feature | none | One subscription to the live events for the whole run. |
| `sessions` | feature | 10 s | The sessions that the API lists, against the players and the metrics, and the live statistics of the status against the load. |
| `auth` | feature | 1 h | An API request without credentials is refused with 401. |
| `failover` | schedule | 2 h | The primary of `s-fo` pauses for 3 min: the switch, then the fail-back. Then a manual switch pins the backup, which must hold for 20 s, and a second one clears the pin. |
| `flap` | schedule | 24 h | The primary of `s-fo` stops and starts every 10 s for 2 min. Then the stream must settle on it. |
| `storm` | schedule | 6 h | Every long-lived player drops and reconnects at once. Within 60 s, 30 short sessions of each protocol connect, read for 2 s and leave. |
| `edit-outputs` | schedule | 30 min | The HTTP-TS output of `s-srtl` toggles. Then the denied user agent of `soak-rules` changes, and a play with the newly denied one is refused at once. |
| `edit-live` | schedule | 1 h | The audio language of `s-vod` and the watermark text of `abr-sw` change. Both must apply live. |
| `edit-timeout` | schedule | 2 h | The input timeout of `s-udp` changes between 10 s and 12 s. It applies live and reopens nothing. |
| `edit-rebuild` | schedule | 3 h | The layout of `s-httpts` changes, and every 6 h the bitrate of `abr-churn` too. Both are rebuilds. |
| `template-rebuild` | schedule | 1 h | The whole config is written with another thumbnail interval in the template `soak-edit`, which rebuilds `s-tpl`. |
| `config-put` | schedule | 10 min | The config is written back as it is. Nothing may change. |
| `reload` | schedule | 10 min | The unchanged config file is reloaded. Nothing may change. |
| `asset-refresh` | schedule | 2 h | The watermark image of `abr-nv` is replaced, by one of two images in turn. |
| `stream-churn` | schedule | 1 h | `s-churn` is deleted and made again, and then gets a looping file above its input. The file must take over within 30 s. |
| `runtime-churn` | schedule | 15 min | A publisher runs for 4 min. Its runtime stream appears, and is gone within 60 s of the publisher's end. |
| `session-kick` | schedule | 15 min | A session of `abr-sw` with a token of its own is kicked and then refused for 60 s, while `out-abr-sw` goes on. |
| `churn-players` | schedule | 1 min | One output, at random, is read for 10 to 15 s under the conform rules. |
| `conform-long` | schedule | 30 min | Two windows of 120 s under the conform rules, one after the other, on the two outputs whose turn it is. |
| `conform-wrap` | schedule | none | A window of 120 s across each wrap of the output time, on every row that sees one. |
| `decode-probe` | schedule | 15 min | ffmpeg decodes 20 s of two outputs, in turn, and the sound of each is measured against its picture. |
| `docs` | schedule | 1 h | `/docs/`, five of its pages and the search index. |
| `console-read` | schedule | 1 h | `/console/` and its assets. |
| `console-tab` | schedule | 10 min | The console's dashboard, open in Chromium for at least 24 h from hour 144 on, and across the planned restart. |
| `planned-restart` | schedule | none | The one restart of the server that the soak makes, at the end. |
| `heartbeat` | measure | 10 s | A sample of the server and the host, written whatever fails. |
| `process` | measure | 10 s | The server's memory with its swap, CPU, threads and descriptors. |
| `children` | measure | 10 s | The memory, CPU and threads of each transcoder child. |
| `series` | measure | 10 s | The metrics that the judge reads, and the number of series. |
| `disk` | measure | 10 s | The free space of the filesystem that holds the state directory. |
| `host` | measure | 10 s | The host's CPU, memory and pressure. |
| `gpu` | measure | 1 min | The NVENC sessions. |
| `clock` | measure | 1 min | Whether NTP is synchronised, and how far wall time has moved from monotonic time. |
| `tool` | measure | 10 s | The memory, CPU and goroutines of `ossoak` itself. |
| `snapshot` | measure | 5 min | The whole body of `/metrics`. |
| `secret-scan` | measure | 1 h | The journal, the metrics, the API's bodies, the events, the webhook bodies and the soak's own records, searched for secrets. |

### Capture windows

`churn-players`, `conform-long` and `conform-wrap` capture an output and run the conform rules on it.
A capture holds every frame it reads, so only a few run at once:

- `churn-players` and `conform-long` share one slot. Where both are due, `conform-long` takes it, and the churn window is recorded as skipped.
- `conform-wrap` has a slot of its own. The rows of one wrap are due together, and each gets a window, six at most.

A window never starts on a row whose stream a scheduled operation touches while it runs. `conform-long` passes such a row over and takes it first at its next slot.
`conform-long` takes its turn from the wall clock, so a restart of the tool goes on with it. Each of its 24 rows comes about every 6 h 30 min.
A `conform-wrap` window starts when the player's time is less than 90 s from its wrap, so the wrap falls inside it.

## Bounds

A value at or above S1 is an S1 finding. Otherwise, a value at or above S2 is an S2 finding. A level of 0 does not exist.
A unit that says `below` is judged downward: a value at or below the level is the finding.
A unit that says `review` marks a review bound, which [Severity](#severity) explains.
A bound per 24 h counts over heartbeat time, from the start of the clock on.

| ID | Unit | S2 | S1 | What it measures |
|---|---|---|---|---|
| `server-restart` | count | 1 | 1 | An unplanned restart: a new start time on the same boot, or a higher restart count in systemd. After a reboot, any count above 0 is one too. |
| `api-down` | s | 20 | 60 | `/healthz`, `/metrics` or the status route fails while the heartbeat goes on. |
| `stream-down` | s | 30 | 120 | A configured stream is not `running`. |
| `stall` | s | 20 | 120 | A long-lived player makes no progress. |
| `recovery` | s | 30 | 120 | From the end of a planned window until there is progress again. |
| `switch` | s | 20 | 60 | From the loss of the primary input until the backup is active. |
| `failback` | s | 45 | 180 | From the return of the primary input, or the end of the flap, until it is active. |
| `conform` | violations | 1 | 0 | Violations of the conform rules in one capture window, by the span rule. |
| `conform-persist` | windows | 0 | 3 | Windows in a row of one row in which the same rule failed. |
| `pts-jump` | count | 1 | 0 | A step of the output time over 10 s, or a wrap that is none, away from a session's start and a signalled discontinuity. A discontinuity within 10 s of a wrap counts. |
| `decode-errors` | lines | 1 | 0 | The lines that the ffmpeg of one decode probe printed, by the span rule. |
| `av-offset` | ms | 45 | 125 | The offset of sound against picture in one probe of a direct row, early or late, by the span rule. Viewers notice early sound from about 45 ms and late sound from about 125 ms. |
| `av-offset-relay` | ms | 400 | 0 | The same for the three rows whose streams read MediaMTX, which places the sound late. |
| `av-offset-push` | ms | 800 | 0 | The same for `out-push`, whose media passed MediaMTX twice. |
| `av-creep` | ms | 20 | 0 | How far the offset of a row stands from its base, in two judged probes in a row, on the same side. |
| `av-marks` | count | 1 | 0 | A probe that ran and gave no measure: too few pairs, no sound, or output that the tool cannot read, by the span rule. No sound is right for `play-s-httpts` while its layout is video alone. |
| `av-silent` | h | 24 | 0 | The counted hours since a probed row last had a measure: eight probes in a row without one. |
| `rss-growth` | MiB | 128 | 512 | Growth of the server's resident memory plus its swap. |
| `heap-growth` | MiB | 64 | 256 | Growth of `go_memstats_heap_inuse_bytes`. |
| `goroutine-growth` | count | 200 | 1000 | Growth of `go_goroutines`. |
| `fd-growth` | count | 50 | 250 | Growth of `process_open_fds`. |
| `thread-growth` | count | 20 | 100 | Growth of the server's threads. |
| `cpu-growth` | % of a core | 25 | 100 | Growth of the server's CPU time per hour. |
| `cpu` | cores | 3 | 4.5 | The CPU of the server and its children, as an hourly mean. |
| `child-rss-growth` | MiB | 64 | 256 | Growth of one transcoder child's memory plus its swap, for each process. |
| `child-cpu-growth` | % of a core | 25 | 100 | Growth of one child's CPU time per hour. |
| `child-thread-growth` | count | 20 | 100 | Growth of one child's threads. |
| `children-extra` | count | 1 | 3 | Transcoder children beyond the streams that have one, for more than 2 min without a break. A child that a rebuild left behind is one. |
| `op-leak` | per op | 1 | 0 | The median rise of goroutines, or of descriptors, over one operation of a schedule row, read at quiet beats. |
| `hub-subscriber-growth` | count | 20 | 100 | Growth of the sum of `openstreamer_hub_subscribers`. |
| `series-growth` | % | 10 | 100 | Growth of the number of series in `/metrics`. |
| `trend-days` | days | 4 | 4 | Days in a row on which a growth series rose. It is S2 when the last day is at a quarter of the series' own S2 or above, and S1 at that S2 or above. |
| `rss` | MiB | 2048 | 3072 | The server's memory plus its swap, at any moment. |
| `fds` | count | 2048 | 4096 | The server's open descriptors, at any moment. |
| `events-dropped` | count | 1 | 0 | A rise of `openstreamer_events_dropped_total`. |
| `dvr-dropped` | count | 1 | 0 | A rise of `openstreamer_dvr_dropped_segments_total`. |
| `packager-errors` | per 24 h | 1 | 0 | The rise of `openstreamer_packager_errors_total`. |
| `rung-gaps` | per stream per 24 h, review | 1 | 0 | The rise of `openstreamer_packager_rung_gaps_total`: segments of a ladder packaged without one rendition. The playlist lists such a gap, so the conform rules pass it. |
| `metrics-parse` | count | 1 | 0 | A `/metrics` body that does not parse. |
| `dvr-size` | ratio | 1.25 | 2 | `openstreamer_dvr_bytes` over the bytes expected of the retention plus one chunk of an hour, at the byte rate measured on `play-s-fo`. |
| `dvr-disk` | ratio | 1.25 | 2 | The recording's bytes on disk, as the final measure reads them, over `openstreamer_dvr_bytes` of the same minute. |
| `dvr-gap` | s | 1 | 60 | A gap of the recording, or a recording that has stopped. A gap that touches no excusing window is graded by its whole length. Of one that touches a window, only the part outside every window counts: up to 30 s of it files nothing, and a longer part is graded whole. |
| `disk-free` | GB, below | 40 | 20 | The free space of the filesystem that holds the state directory. |
| `state-other` | MiB | 16 | 256 | What the state directory holds beside the recording and the webhook files, and what the transcoder left in its temporary directories, from the final measure. |
| `log-volume` | MB/day | 100 | 1000 | The server's journal. A heartbeat in which journald suppressed messages of the server is an S2 of its own, whatever the volume. |
| `secret` | count | 1 | 1 | A known secret, a canary, a token, a hash, a key block, a home path or a path of the install layout, found by a scan. A record that the tool refused to write for that reason counts too. |
| `scan-blind` | count | 1 | 0 | An hourly scan with a place it could not read. |
| `sample-blind` | min | 10 | 0 | How long one read of the heartbeat has failed without a break: the server's process, its journal, or the child of a running ladder. |
| `auth-open` | count | 1 | 1 | An API request without credentials was answered with success. |
| `token-bypass` | count | 1 | 1 | A play that must be refused was served. |
| `webhook-missing` | count | 1 | 0 | An event of the feed that did not reach the receiver within 120 s. |
| `webhook-dropped` | count | 1 | 0 | A rise of `openstreamer_webhook_dropped_total`. |
| `webhook-signature` | count | 1 | 0 | A delivery with a bad signature, or without the header of its target. |
| `webhook-file-size` | ratio | 1.01 | 2 | The size of the file target's directory over the most that its rotation allows, from the final measure. |
| `edit-outcome` | count | 1 | 0 | An edit, or a check without a bound of its own, with another answer than the expected one. A failed playback of the recording and a decode probe whose ffmpeg failed count too. |
| `runtime-reap` | s | 60 | 300 | From the end of a publisher until its runtime stream is no longer listed. |
| `feed-overflow` | count | 1 | 0 | A rise of `openstreamer_event_feed_overflows_total`. |
| `session-mismatch` | min | 10 | 0 | How long a connected long-lived player has had no play session of its stream and output in the API, for each player. `out-push` has none by design. |
| `metric-mismatch` | min | 5 | 0 | How long the metrics have disagreed with the status or the session list, or the live statistics with the load. A rendition whose speed is outside 0.9 to 1.1 is one example. |
| `transcoder-exit` | per 24 h | 1 | 3 | Exits of a stream's transcoder children. |
| `stream-restart` | per stream per 24 h | 1 | 3 | Generations of a stream that failed and were built again: the rise of `openstreamer_stream_restarts_total` with the reason `failure`. A child that dies is replaced inside its generation, so it is `transcoder-exit` alone. |
| `encoder-fallback` | count | 1 | 0 | A rendition that fell back to software, that was refused its encoder, or that got fewer B-frames than it asked for. |
| `nvenc-sessions` | over expected | 1 | 3 | NVENC sessions of the host above the two that the soak holds. |
| `drift-breaks` | per stream per 24 h | 1 | 0 | The rise of `openstreamer_stream_drift_breaks_total`. |
| `thumbnail-age` | s | 60 | 600 | The age of `abr-sw`'s thumbnail at the hourly check. |
| `docs-read` | ms | 1000 | 0 | The slowest read of an hourly check of `/docs/`. The first check of each server process is not judged, because it builds the site. |
| `console-heap` | ratio | 1.5 | 3 | The JavaScript heap of the console's tab, its last hour over its first. |
| `console-down` | samples | 1 | 3 | Samples in a row in which the tab does not show the dashboard. |
| `row-silent` | cadences | 2 | 0 | How many of its cadences a row has had no record for, from its first record on. A skipped window is a record. The `heartbeat` row is not judged here. |
| `window-error` | windows | 2 | 6 | Capture windows in a row, of one row, that ended with an error. |
| `player-reconnects` | per row per 24 h, review | 1 | 0 | Reconnects of a long-lived player after an error. A storm and a new token are none. |
| `player-lost` | per row per 24 h, review | 1 | 0 | Losses that a long-lived player saw: TS continuity errors and gaps of RTP sequence numbers. |
| `output-resyncs` | per output per 24 h, review | 1 | 0 | The rise of `openstreamer_output_resyncs_total`, while no planned window of any stream is open. |
| `restart-recovery` | s | 120 | 300 | From the planned restart until every stream runs and every player progresses. |
| `reboot-recovery` | s | 300 | 900 | From the end of a pause until every stream runs and every player progresses. |
| `tool-rss` | MiB, review | 512 | 0 | The memory of `ossoak`. |
| `tool-restarts` | per 24 h, review | 3 | 0 | Starts of `ossoak`. |
| `paused-hours` | h, review | 24 | 0 | The paused time of the run. |
| `pauses` | count, review | 10 | 0 | The number of pauses of the run. |
| `starved-hours` | h, review | 12 | 0 | The starved time of the run. |
| `heartbeat-sparse` | heartbeats per counted hour, below, review | 323 | 0 | The heartbeats in a whole counted hour, of the 360 that are due. |

### Growth

A growth bound compares a process with itself, from hourly minima, so that a short peak is no growth:

- The first 6 h of a process are its warm-up, and are not judged.
- The median of the next 6 h is its base.
- The median of each later day, less the base, is graded, and the largest day counts.

A process that lived less than 36 h is not judged. Each server process and each transcoder child has a base of its own.
Memory is resident memory plus swap, because a host that swaps moves leaked pages out first.

### The base of a creep

`av-creep` needs a base for each row:

- A direct row's base is the median of its first three judged measures after the clock starts, and it stays for the run.
- The base of a row that reads the relay is its first judged measure. It is dropped whenever the server may have read the relay again, because the relay may then place the sound anew.

Five things drop the base of a relay row: a planned window of its stream other than a storm's, a pause, a new server process, a new start of a container that feeds it, and its stream not `running`.
`play-s-fo` fails over every 2 h and is probed every 3 h, so its base rarely lasts, and in practice only `av-offset-relay` judges it.

### Excused bounds

The soak's own operations open a planned window on the streams they touch, such as the 4 min 30 s of a failover.
The planned restart and the end of every pause open a recovery window on every stream and on the server.
Inside such a window, the bounds below file nothing for what the window explains.

| Bound | Planned window | Planned restart | End of a pause |
|---|---|---|---|
| `children-extra`, `console-down`, `metric-mismatch`, `output-resyncs`, `packager-errors`, `player-lost`, `player-reconnects`, `rung-gaps`, `sample-blind`, `session-mismatch`, `stall`, `stream-down` | yes | yes | yes |
| `stream-restart`, `transcoder-exit` | yes | yes | after a reboot |
| `drift-breaks`, `thumbnail-age` | yes | no | no |
| `api-down`, `edit-outcome`, `failback`, `recovery`, `row-silent`, `scan-blind`, `switch`, `webhook-dropped`, `webhook-missing`, `window-error` | no | yes | yes |
| `server-restart` | no | yes | no |

`server-restart` is never excused by a pause, and `stream-restart` and `transcoder-exit` only by a reboot. So a crash while the tool was down is still found.
The two webhook bounds stay excused for at least 120 s after the server's new start or the pause's end.

The span rule covers what is judged over a span of time: a capture window, a decode probe with its measure, and a playback of the recording.
Its finding is excused when the span overlaps a planned window of its stream, the planned restart's window, a pause or a recovery window.
The span of a playback is the time in which it reads, never the media that it reads back, so a failover's hole in the recording does not excuse it.
A capture window or a probe that starts after a recovery window closed is judged.
`av-silent` needs no excuse: it counts counted hours, and a pause adds none.

## Churn options

The conform readers are told what each row may show, and refuse everything else.
A row that is not told of a restart of its media time, for one, fails when that time starts again.

| Rows | Variants aligned | Time may start again | Track starts apart | Audio language in force |
|---|---|---|---|---|
| `out-hls-ts`, `out-hls-cmaf`, `out-https`, `out-abr-sw`, `out-abr-nv`, `out-abr-cmaf`, `play-s-srtl` | yes | no | 40 ms | no |
| `play-s-tpl`, `play-abr-churn` | yes | yes | 40 ms | no |
| `play-s-vod` | yes | yes | 40 ms | yes |
| `play-s-fo` | yes | yes | 400 ms | no |
| `play-s-rtsp` | no | no | 400 ms | no |
| `dvr` | no | yes | 400 ms | no |
| `out-dash`, `play-s-hls` | no | no | 40 ms | no |
| `out-httpts`, `out-rtmp`, `out-rtsp`, `out-srt`, `out-rtsp-udp`, `out-srt-pass`, `out-rtmps`, `out-rtsps`, `play-s-udp`, `play-s-httpts` | no | no | 40 ms | no |

- "Variants aligned" asks that the variants of a master playlist have the same segment numbers.
- "Time may start again" is for a stream that a rebuild, a failover or a looping file gives a new epoch.
- "Track starts apart" is how far apart the first timestamps of an epoch's tracks may be. The rows with 400 ms read MediaMTX over RTSP, which places the audio of a publish late.
- "Audio language in force" checks the language against the value that `edit-live` last set.

The readers of TS, RTMP, RTSP and SRT ignore these options.

## Timetable

The heartbeat fires on the multiples of 10 s of the wall clock.
The one at second 20 of each minute is a quiet beat, written Q and its minute: Q20 is the beat at 20 min 20 s past the hour.

A row starts at its first start of the day, in UTC, and then at every multiple of its cadence after it.
The quiet beats are those of the row's first start, counted in its hour, at which something of the row can still show.

| Row | Every | First start | Quiet beats | What it leaves in a heartbeat |
|---|---|---|---|---|
| `runtime-churn` | 15 min | 00:00:30 | Q1 to Q4 | Its runtime stream, until the server ends it at most 36 s after the publisher. |
| `config-put` | 10 min | 00:01:30 | none | Nothing. |
| `reload` | 10 min | 00:02:30 | none | Nothing. |
| `snapshot` | 5 min | 00:03:30 | none | Nothing. |
| `decode-probe` | 15 min | 00:04:25 | Q5 | Two sessions for about 30 s, and one more for each DASH row. The server shows an HLS or DASH session for 31 s after its last request. |
| `edit-rebuild` | 3 h | 00:06:30 | none | A planned window of 30 s. |
| `edit-timeout` | 2 h | 00:07:30 | none | Nothing. |
| `asset-refresh` | 2 h | 01:07:30 | none | Nothing. |
| `session-kick` | 15 min | 00:09:30 | Q10 | The session that it kicks, and then the check that it stays refused, 80 s in all. |
| `edit-outputs` | 30 min | 00:13:30 | none | A planned window of 30 s. |
| `conform-long` | 30 min | 00:15:25, 00:17:25 | Q16 to Q19 | A connection for each of its two windows. |
| `failover` | 2 h | 00:15:30 | Q16 to Q19 | A planned window of 4 min 30 s: the switch, the fail-back and the manual switch. |
| `edit-live` | 1 h | 00:27:30 | none | Nothing. |
| `stream-churn` | 1 h | 00:37:30 | Q38 | A planned window of 52 s. |
| `storm` | 6 h | 03:46:30 | Q47 to Q48 | A planned window on every stream, and the sessions of its bursts. |
| `flap` | 24 h | 04:46:30 | Q47 to Q48 | A planned window of 2 min 45 s. |
| `thumbnail`, `watermark`, `dvr`, `auth`, `policy`, `docs`, `console-read`, `secret-scan` | 1 h | 00:54:40 | Q55 | The hourly checks run one after another, for about 50 s. The playback of the recording leaves a session. |
| `template-rebuild` | 1 h | 00:57:30 | none | A planned window of 30 s. |
| `churn-players` | 1 min | 00:00:25 | none | A connection for at most 20 s, and an HLS or DASH session for 31 s more. It is gone 4 s before the next quiet beat. |

The refused play of `play-token` runs with the hourly checks. `conform-wrap` follows the wraps, and `planned-restart` and `console-tab` follow the run, so none of them is in the table.

### Quiet beats

`op-leak` compares two heartbeats, one before an operation and one after it, so nothing else may differ between them.
It reads quiet beats only, and the timetable keeps those beats clear:

- An operation starts at second 30 of its minute. Every window, probe and check starts at second 25 or later. What each leaves is gone by the next quiet beat, or covers only beats that `op-leak` does not use.
- A unit of `op-leak` runs from the last quiet beat before the operation to the first one at least 60 s after its end. For a short operation at minute X, those are the beats of X and X+2.
- `config-put` and `reload` at minutes 1, 2, 31 and 32 run while a publisher of `runtime-churn` is connected. Both beats of such a unit see the same runtime stream, so they agree.

A toggle row alternates between states, so its unit runs from an operation that leaves a state to the one that comes back to it: two operations as a rule.
The toggle rows are `edit-outputs`, `edit-live`, `edit-timeout`, `edit-rebuild`, `template-rebuild` and `asset-refresh`.
A row is judged once it has 100 valid units, or 50 for a toggle row. `edit-timeout`, `asset-refresh` and `edit-rebuild` never reach 50 in a week, so the report lists them and only the growth bounds judge them.

A unit is valid when its two beats agree on the stream names and on the play sessions, and no planned or recovery window is open at either.
Any other unit is dropped and listed in the report.
That is what happens when a wrap window, a fresh token or a reconnect falls on a beat.

One thing this rule cannot see: a unit of `edit-outputs` or `template-rebuild` holds one toggle of `edit-live`, and a unit of `edit-live` holds one of `template-rebuild`.
Were the two states of such a row to differ in goroutines or descriptors, the median of the other row could be off by that much.

A recovery window, and a wrap that is near, hold an operation back.
It then starts at the first second 30 after the hold ends, and the delay is recorded.

The fixed timetable has a price: two operations do not meet within the same seconds unless a hold moves one.

## Severity

| Severity | What it is | What it does |
|---|---|---|
| S1 | A crash, an unplanned restart, or a server that does not answer for 60 s. Lost or corrupt data, a stream that does not recover, growth without a limit, or a broken security rule. | Stops the clock. |
| S2 | A degradation with a way around it: a stall that ends, a violation of a conform rule, a jump of the output time, a slow leak, a wrong metric, or a lost event. | Stops the clock. |
| S3 | A cosmetic fault, a docs fault, or noise in the log. No bound files one. | Goes to the backlog or to a docs fix. The clock goes on. |

A finding waits for a grade, and does not stop the clock by itself, in three cases:

- Its bound is a review bound. These watch the soak itself, or losses whose cause needs a look.
- It started in a starved minute, when the host was too busy or too short of memory.
- The source of its stream exited within 30 s before it.

A person grades it with a fixed reason:

| Reason | Meaning |
|---|---|
| `host-starved` | The host had no CPU or memory left for the server. |
| `gpu-busy` | Something else used the card. |
| `source-fault` | A source or the relay caused it. |
| `tool-fault` | `ossoak` caused it. |
| `by-design` | The server is meant to do this. |
| `confirmed` | It is a fault of the server. |

A grade can also lower a finding that stopped the clock. The clock then counts as if it had never stopped.
Every grade is in the reports. A finding still under review at the end fails the verdict.

## The clock

The clock starts at an explicit `clock-start` mark, after a calibration hour in which every part of the load is checked.
It counts heartbeat time, without pauses and starved minutes, and it is done at 168 counted hours.

### Runs and resumes

Every record is one line of a ledger, with one file for each UTC day.
A run begins with a `run-start` mark. The tool writes one at its first start on a data directory, and when it is told to begin a new run, as after a PATCH.
Every other start writes a `resume` mark and goes on with the same run.
The judge reads the ledger while the run goes on, and stops the clock by itself.
The reports and the verdict judge the whole run again from the ledger, so a restart of the tool changes nothing in them.

### Calibration findings

A finding that starts before `clock-start` is a calibration finding. The reports list it, and the verdict does not count it.
At `clock-start` every open finding closes. A condition that is still there opens a new one, which counts: a stream that never came up is not exempt.
Counts per 24 h start again at 0.

The bounds may change only before `clock-start`.
The mark records a hash of the bounds and of the excused lists, and the tool refuses to resume a run under others.
The rehearsal calibrates `docs-read`, `decode-errors`, `av-creep`, `av-offset-relay`, `av-offset-push` and the four delivery bounds: `player-reconnects`, `player-lost`, `output-resyncs` and `rung-gaps`.

### Pauses

A pause is one of four things: a gap of more than 60 s between heartbeats, a suspend of the host, a reboot, or a `resume` of the tool, however short.
A server that does not answer while the heartbeat goes on is never a pause. It is `api-down`.

A pause is not counted, and it does not reset the clock.
Its end opens a recovery window, until every stream runs and every player progresses, for at most 900 s. `reboot-recovery` grades that time.
A server that crashed on the same boot during the pause is still `server-restart`.
While a recovery window is open, the soak starts no operation of its own, so that it never lengthens the recovery it measures.

`paused-hours`, `pauses` and `tool-restarts` give the pauses a budget. Past it, a finding waits for a grade.

### Starvation

A minute is starved when the host's CPU is at least 95 % busy, or when less than 512 MiB of memory is available.
Work at a raised `nice` value does not count as busy, because it yields to the server.
A starved minute is not counted.

A cause that the server makes itself does not starve a minute:

- a busy host, when the server and its children use 3 cores or more;
- a host short of memory, when the server is at the S2 of `rss` or above, or the server and its children together use more than 5 GiB.

So a server that spins or bloats cannot send its own findings to review.

### The planned restart

The soak restarts the server once, after the 168 counted hours, with the console's tab open.
The restart ends the uptime, every generation and every child's life, so it comes only when nothing else is missing.
Its window opens at the `planned-restart` mark. It closes when every stream runs and every player progresses, or 300 s after the server's new start.
Without a new start within 10 min, it closes as an S1 of `restart-recovery`.

### A fix and a new run

An S1 or an S2 stops the clock and leaves the load running, so that more findings can join the same fix.
The fix reaches `main` by pull request, and ships as the next PATCH through the [release flow](release.md).
The PATCH is installed over the build under test, as [the upgrade guide](../how-to/upgrade.md) says, and the seven days start again from zero.
The build that completes them is the one that is promoted.

From the release of the candidate to the verdict, the product code on `main` is frozen: only fixes of the soak's findings reach it.
Before each PATCH, the files that changed since the clock started are listed, and each must belong to a fix.
The soak's own code, the conform rules, the measure of sound against picture (`internal/avsync`), the tests and the docs that no binary holds are outside the freeze.

### Pass conditions

A run passes when all of this holds:

- 168 hours are counted, and one server process lived at least 96 h of heartbeat time, with every growth bound computed for it.
- No S1 or S2 is left after grading, and none is under review, counted from `clock-start`.
- Every row that runs has evidence.
- Every timestamp boundary below was crossed.
- `tab-day`: the samples in which the console's tab shows the dashboard span at least 24 h. This is needed before the planned restart.
- The bounds are those that `clock-start` recorded, and the tool could read the server's journal at each of its starts.
- The epilogue is done.

A pause adds nothing to a span. It ends one only when what the span measures changed across it.

**Evidence** depends on the kind of the row:

| Kind | Evidence |
|---|---|
| input | Every stream of the row was `running` at the end of at least 95 % of the counted hours, and of the last one. |
| output | The player progressed in at least 95 % of the counted hours, and in the last one. |
| feature | The row's check gave what it reads in every counted day. |
| schedule | At least one operation had the expected outcome. |
| measure | The row's fields were read in at least 95 % of the counted hours, and in the last one, each against its own cadence. `secret-scan` is counted by the day. |

Two schedule rows have conditions of their own instead: `planned-restart` has the epilogue's condition of the same name, and `console-tab` has `tab-day` and the epilogue's `tab-after-restart`.

**Timestamp boundaries.** A field that is too short for a week wraps, and v1 lost every transcoded stream at one such wrap:

- MPEG-TS time has 33 bits and wraps every 26.5 h. The sources of `in-rtsp`, `in-hls`, `in-srt-listener`, `in-srt-caller`, `in-udp`, `in-rtp` and `in-httpts` each ran at least 27 h without a break.
- `s-rtmp`, `s-fo`, `abr-sw` and `abr-nv` each had one generation of at least 27 h.
- On `abr-sw` and on `abr-nv`, one transcoder child lived at least 27 h, and one at least 96 h, which its growth bounds need.
- Each row that sees a wrap saw one without a `pts-jump`, and passed one `conform-wrap` window across it.
- RTMP time leaves its 24 bits after about 4.66 h. `src-rtmp` ran for at least 5 h, and one session of `out-rtmp` lived past that point, both without a jump.
- SRT time has 32 bits of microseconds and wraps every 71.6 min. One session of `out-srt` and one connection of `src-srtc` each lived at least 2 h.

The span of a source, the 27 h or the 5 h, counts from the latest of three times: the start of its container, the start of the server's process, and `clock-start`.
A source that was already running when a PATCH was installed must therefore wrap in front of the new server.

**The epilogue** adds five conditions that no run can meet before it:

- `planned-restart`: the planned restart recovered.
- `tab-after-restart`: the console's tab shows the dashboard again after it.
- `uninstall-dvr-disk`: the measure gives the disk use of the recording and of the rest of the state directory.
- `uninstall-webhook-file`: the measure gives the size of the webhook files.
- `uninstall-secret`: the measure gives the number of files and journal lines that hold a secret.

The measure is a script that reads the install as root while the server and the load still run. It stops nothing and removes nothing, so it can be run again.
One taken more than 3 h before the last heartbeat is stale, and counts as not taken.

**The verdict** is asked three times, each time while everything that it could send the run back for is still there:

| Stage | Asked before | What may still be missing |
|---|---|---|
| `before-restart` | The planned restart | The five conditions of the epilogue |
| `before-uninstall` | The measure | The three conditions of the measure |
| `final` | The load stops and the install is removed | Nothing |

So a failed verdict always finds the install in place: a span can go on, a finding can be graded, or a PATCH can be installed.

### What is not soaked

These parts of the server are outside the soak. Its end-to-end tests cover some of them.

The host and the network:

- a change of daylight saving time, a step of the wall clock, and a network other than loopback;
- multicast: MPEG-TS over UDP and over RTP is sent to `127.0.0.1`;
- a rotation of the TLS certificate;
- the 32-bit millisecond time of RTMP, which rolls over after 49.7 days;
- the descriptors of each transcoder child, which another user cannot read. The size of each child's descriptor table is reported, without a bound.

Features:

- DASH of a ladder: `abr-sw` packages it all week, and no player reads it;
- AV1 on NVENC, which the soak's card cannot encode;
- the policy rules `allow_user_agents`, `allowed_domains` and `deny_countries`, and a changed `token_secret`;
- a country database replaced under load, which only the rehearsal does;
- an interlaced source, `deinterlace: auto` and `deinterlace: bff`;
- the resize modes `crop`, `stretch` and `fit`, and the profiles `baseline` and `main10`;
- H.265 over RTMP, RTSP, SRT and HTTP-TS, AV1 over RTMP, and a keyframe interval above 4 s;
- NVENC sessions closed and opened again inside a living server, which only the rehearsal sees;
- two scheduled operations within the same seconds.

Time:

- `timeShiftBufferDepth` of live DASH, a known limit of the server: it can fall short of the span that the timeline lists;
- latency that creeps up over days, which only a player with a playback clock can measure. The marks say that a picture and a sound belong together, not how old they are.

Sound against picture:

- `out-srt-pass` and `out-abr-sw`, which no probe reads because they need a secret. No decoder sees the H.265 rendition of `abr-sw`;
- every rendition of a master playlist but the first;
- `s-churn`, `short.mp4` and the runtime streams, which no long-lived player plays;
- an offset of a whole number of 4 s periods, which reads as zero;
- what a player's own clock makes of correct timestamps;
- on the three rows that read the relay, a change from one session of the relay to the next, unless it passes 400 ms;
- on `out-push`, every change below 800 ms.

So the soak says little about sound after a failover: a fail-back that left it 100 ms late on `s-fo` would pass. `TestAVSyncFailover` in `internal/e2e` holds every mark around both switches to 45 ms.

Packets that an input lost are reported for each stream and day, and are not judged. `conform`, `decode-errors` and `player-lost` judge what a loss does to viewers.

## Day by day

T0 is the time of the `clock-start` mark.

| When | What happens |
|---|---|
| The day before | A rehearsal of the whole load for at least an hour, from a temporary layout and without root. It kills the server, the transcoder child of `abr-nv` and the tool once each, and calibrates the bounds. |
| Day 0 | The checks of the host, the install and a first measure. Then one calibration hour: the budgets hold, the host's CPU stays under 85 % busy, and every row that is due within the hour has evidence. Then T0. |
| T0 to T0+6 h | The warm-up of the first server process. The time counts. |
| About T0+5 h | The first RTMP times beyond 24 bits, on the input and on `out-rtmp`. |
| T0+6 h to T0+12 h | The growth base of the first server process. |
| Every 12 h | A report, with the pass conditions still missing and the earliest time for each. Every 24 h, a report of the day. |
| About T0+25.5 h, then every 26.5 h | The output time wraps on the rows that see a wrap, within seconds of one another. `play-s-fo` wraps apart from them, because of its failovers. |
| T0+144 h | The console's tab opens. |
| T0+168 h, once the clock is done | The epilogue: the first verdict, the planned restart, the second verdict, the measure and the final verdict. Only after a pass is the load stopped and the install removed. |
| After the verdict | The promotion of the build that passed. |

## Budgets

The load is sized for a host with 8 CPUs and 14 GiB of memory that runs no other Open Streamer.

| Resource | Budget |
|---|---|
| CPU | At most 4.5 cores on average, for the server, its transcoder children, the sources, MediaMTX and `ossoak` together. |
| Memory | At most 5 GiB for the same processes together. |
| Memory of the host | At least 3 GiB available. |
| Disk | Less than 4 GB for the soak's data and the recording. |
| Free disk | At least 40 GB. |
| NVENC | Exactly two sessions. |

Short encodes on a busy host gave an estimate of 3.3 cores for the sources and the ladders together.
The marks add up to 0.6 cores to that. The server, the players, MediaMTX and `ossoak` come on top, and the rehearsal reads them.
The memory budget is not proven before the rehearsal, which reads the memory of each transcoder child.
