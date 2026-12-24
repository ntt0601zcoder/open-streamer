---
title: Soak plan
description: What the two seven-day soak runs of a release candidate run, what they measure, and what it takes to pass.
type: reference
audience: [developers]
---

The soak runs a published release candidate in two runs of seven days each, one after the other, on one build.
Together the two runs use every kind of input and output.
A candidate that passes both is promoted. A finding of severity S1 or S2 stops the clock of its run, and the build that fixes it starts the seven days again.

The server under test is installed from its release archive, as the [install guide](../getting-started/install.md) and [Run Open Streamer as a service](../how-to/run-as-a-service.md) say.
The tool `ossoak` drives the load, samples the server every 10 s and judges what it recorded.
Its packages are in the [package list](../reference/packages.md#soak).

[Run a soak](run-a-soak.md) has the commands, from the rehearsal to the verdict.

This page is tied to the code. `internal/soak` holds the runs, ports, players, rows, bounds, churn options and timetable as data, and `TestSoakPlanMatchesCode` compares them with the tables below.

## What runs

Everything runs on one host.
Every listener is on `127.0.0.1`, and only the API can be moved to another address, when the soak is set up.
Containers run ffmpeg, MediaMTX and the browser of the console's tab. Their images are pinned by digest in `internal/soak/plan.go`.

### Runs

One host cannot carry the whole load for a week beside other work.
So the soak has two runs. Each has a part of the streams, and its own install of the same build.

| Run | Order | Streams | NVENC |
|---|---|---|---|
| `ladders` | first | `s-rtmp`, `s-srtl`, `s-vod`, `abr-sw`, `abr-nv` and `s-av1` | yes |
| `protocols` | second | `s-rtmp`, `s-rtmps`, `s-rtsp`, `s-hls`, `s-srtc`, `s-udp`, `s-rtp`, `s-httpts`, `s-vod`, `s-fo`, `abr-churn`, `s-tpl`, `s-churn` and `abr-loop` | no |

- A row runs in a run that has every stream it needs. A row that needs no stream runs in both.
- `s-rtmp` and its seven players are the same in both runs. A difference between the runs on those rows comes from the load.
- Each run has its own install, calibration hour, 168 counted hours, epilogue and removal.
- A rehearsal with every stream comes before the first run. It is the one time that the whole load runs together.
- Between the runs, the first install is removed and its data directory is moved aside.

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
| `25556` | TCP | Reserved: `listener-move` puts the RTSPS listener here for a minute |

### Streams

| Stream | Input | Outputs and features |
|---|---|---|
| `s-rtmp` | RTMP, listening on a port of its own | HLS, DASH, HTTP-TS, RTMP, RTSP and SRT, with one player on every kind. It has the policy `soak-rules`, a title, a description and tags. Only `edit-meta` edits it, which touches nothing that runs, so its generation can live all week. |
| `s-rtmps` | RTMPS, on the shared listener | HLS, RTMP and RTSP, each played over TLS. |
| `s-rtsp` | RTSP pull from MediaMTX, with a user and a password | RTSP and DASH, and an RTMP push back to MediaMTX, which has a name. A second push target is switched off. |
| `s-hls` | HLS pull from MediaMTX, with an `Authorization` header | DASH. |
| `s-srtl` | SRT listener, encrypted | HLS. `edit-outputs` turns its HTTP-TS output on and off. |
| `s-srtc` | SRT caller, with a stream ID that holds a secret | SRT with a passphrase, and HTTP-TS. Its policy `soak-token` asks both for a token. One SRT session of it lasts the whole run. |
| `s-udp` | MPEG-TS over UDP | HTTP-TS and HLS. `edit-timeout` changes its input timeout. |
| `s-rtp` | MPEG-TS over RTP | RTSP, played over UDP. |
| `s-httpts` | HTTP-TS pull of the server's own `s-udp`, over HTTPS with `https+insecure://` | RTMP. `edit-rebuild` changes its layout between video with audio and video alone. |
| `s-vod` | `loop.mp4`, a VOD file of 10 minutes that loops | HLS and SRT. `edit-live` changes its audio language. Once a day, `player-limit` fills its SRT output. |
| `s-fo` | RTSP pull from MediaMTX, then a copy of `s-vod` as its backup | HLS, HTTP-TS and RTMP, and a recording that keeps one hour. It has the policy `soak-rules`. |
| `abr-sw` | SRT listener, 720p | HLS and DASH behind play tokens. Its ladder has 480p in H.264 from x264 and 360p in H.265 from x265 at 12.5 fps. It also has deinterlacing, a keyframe every 4 s, a text watermark and a thumbnail. It is never rebuilt. |
| `abr-nv` | A copy of `abr-sw`, before transcoding | HLS and RTMP. NVENC makes 720p in H.264 and 360p in H.265, with no fallback allowed, and SVT-AV1 makes 240p at 12.5 fps. It has an image watermark. It is never rebuilt, and it runs only when the soak has a free NVIDIA card. |
| `abr-churn` | A copy of `s-rtmp` | HLS. One 240p rendition from x264 and a thumbnail. `edit-rebuild` changes its bitrate, which rebuilds it. |
| `s-tpl` | A copy of `s-vod`, from the template `soak-edit` | HLS and a thumbnail. `template-rebuild` changes the template. |
| `s-churn` | A copy of `s-vod`, then `short.mp4`, a 6 s file that loops, above it | HLS. `stream-churn` deletes it and makes it again, and `restart-stream` restarts it. |
| `abr-loop` | `loop.mp4`, read by a ladder | HLS, and a recording of its first rendition that keeps one hour. x264 makes 240p, and 144p at 12.5 fps. The sound is encoded with a gain of -6 dB. It has a text watermark with margins, and segments of 4 s in a window of 8. It is never rebuilt. |
| `s-av1` | A copy of the 240p rendition of `abr-nv`, which is AV1 | DASH. It decodes nothing. |
| `soakrt-c0`, `soakrt-c1`, `soakrt-c2`, `soakrt-c3` | An RTMP publisher, through the prefix of the template `soak-rt` | HLS and RTMP. Runtime streams that `runtime-churn` makes and lets end. |

The config has two API users: an editor, which the tool uses for its edits, and a viewer.
Both also sign in: the tool keeps two sign-ins of the viewer for the whole run, and opens and ends others.
`sessions.max_players_per_stream` is 48, which only `player-limit` reaches.

There are two webhook targets, and both take session events too.
The HTTP target is `ossoak`'s receiver. Its `except_streams` leaves out `s-tpl` and `s-srtl`, and it takes every other event.
The file target takes the events of `s-rtmp` alone, by its `streams`, and keeps three rotated files of 1 MiB.
The tool also reads the event feed of the API. So each event has a delivery to match, or must have none.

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
A server sends a player that connects the media that it still holds. So after a read timeout the first 2 s of a new connection are no progress: a player that comes back again and again to a stream without a source would otherwise look alive.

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
| `out-srt-long` | `s-srtc` | `srt` | none | no | The same, with one token for the whole run. `storm` leaves it connected, so its session lasts past the changes of its SRT key. |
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
| `play-s-vod` | `s-vod` | `hls-cmaf` | `av-offset` | no | HLS with fMP4 segments, whose master playlist names the audio language |
| `play-s-fo` | `s-fo` | `hls-ts` | `av-offset-relay` | yes | HLS with TS segments |
| `play-s-tpl` | `s-tpl` | `hls-ts` | `av-offset` | no | HLS with TS segments |
| `play-abr-churn` | `abr-churn` | `hls-ts` | `av-offset` | no | HLS with TS segments |
| `play-abr-loop` | `abr-loop` | `hls-ts` | `av-offset` | no | Every variant of the master playlist |
| `play-s-av1` | `s-av1` | `dash` | `av-offset` | no | DASH, with an AV1 picture |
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

The four DASH rows, `out-dash`, `play-s-hls`, `play-s-rtsp` and `play-s-av1`, are measured beside their probe and not by it.
The tool fetches 20 s of segments, each once, while the probe runs, and ffmpeg then decodes the joined files.
The reason is ffmpeg's live DASH reader, which asks for some segments twice and leaves others out.
It also prints lines of its own for that, so the decode errors of a DASH row are the lines that ffmpeg prints as it decodes the joined files.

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
| `in-httpts` | input | none | The HTTP-TS pull of `s-httpts`, over HTTPS without a check of the certificate. |
| `in-vod` | input | none | The looping file of `s-vod`. |
| `in-copy` | input | none | The copies of another stream, judged on `s-vod` and `s-fo`. |
| `in-copy-av1` | input | none | The copy of one rendition of another stream, in AV1: `s-av1` reads the 240p of `abr-nv`. |
| `out-hls-ts` | output | 10 s | A long-lived player: its progress, its reconnects, and the wraps and jumps of the output time. So is every output row. |
| `out-hls-cmaf` | output | 10 s | A long-lived player. |
| `out-dash` | output | 10 s | A long-lived player. |
| `out-httpts` | output | 10 s | A long-lived player. |
| `out-rtmp` | output | 10 s | A long-lived player. |
| `out-rtsp` | output | 10 s | A long-lived player. |
| `out-srt` | output | 10 s | A long-lived player. |
| `out-rtsp-udp` | output | 10 s | A long-lived player. |
| `out-srt-pass` | output | 10 s | A long-lived player. It plays on policy tokens that last 2 h and are signed again at 75 % of that. |
| `out-srt-long` | output | 10 s | A long-lived player. Its policy token lasts 30 days, and nothing of the soak ends its session. |
| `out-https` | output | 10 s | A long-lived player. |
| `out-rtmps` | output | 10 s | A long-lived player. |
| `out-rtsps` | output | 10 s | A long-lived player. |
| `out-push` | output | 10 s | A long-lived player of MediaMTX. It is judged by its progress, its output time and the decode probes, whose lines are reported and not judged. |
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
| `play-abr-loop` | output | 10 s | A long-lived player. |
| `play-s-av1` | output | 10 s | A long-lived player. |
| `play-s-udp` | output | 10 s | A long-lived player. |
| `play-s-httpts` | output | 10 s | A long-lived player. |
| `abr-x264` | feature | none | The software ladder, x264 and x265, and its transcoder child. |
| `abr-nvenc` | feature | none | The NVENC ladder, with AV1 in software, its child and its two NVENC sessions. |
| `abr-churn` | feature | none | The ladder that is rebuilt, and its children. |
| `abr-loop` | feature | none | The ladder on a looping file, and its transcoder child, which lives all week. Each loop starts a new epoch: the case in which the transcoder of v2.0.0 grew. |
| `thumbnail` | feature | 1 h | The age of `abr-sw`'s thumbnail. |
| `watermark` | feature | 1 h | The status of `abr-sw` and of `abr-nv` holds no watermark error. |
| `dvr` | feature | 1 h | The recording of `s-fo`: its size, its gaps, and a playback of 10 minutes. On even hours the 10 minutes hold the failover's hole, and at 04:54 a second playback holds the flap. |
| `dvr-ladder` | feature | 1 h | The recording of `abr-loop`. Its master playlist has the first rendition alone, and the span it lists is its hour of retention and at most 5 minutes more. 2 minutes of it play back. |
| `settings` | feature | 1 h | Settings that cost nothing, read back where they show: the watermark and the live window of `abr-loop`, and the two push targets of `s-rtsp`. |
| `play-token` | feature | none | The play tokens of `abr-sw`, which last 2 h and are minted again at 75 %, and a play without a token, which must be refused. |
| `policy` | feature | 1 h | The plays that the policies must refuse, by address, country, user agent and missing token, and one that they must admit. Every refusal must be counted. |
| `webhook-http` | feature | none | Every event of the feed reaches the receiver, signed and with its header. |
| `webhook-file` | feature | none | The file target gets the events, and stays bounded. |
| `event-feed` | feature | none | One subscription to the live events for the whole run. |
| `sessions` | feature | 10 s | The sessions that the API lists, against the players and the metrics, and the live statistics of the status against the load. |
| `auth` | feature | 1 h | An API request without credentials is refused with 401. |
| `sign-ins` | feature | 1 h | Two standing sign-ins of the viewer. The one in use is admitted until its 7 days end. The one left idle is refused after 12 h. The server counts both in time awake, and so does the tool: a suspend adds nothing. A token that is no sign-in is refused, and the count of live sign-ins stays small. |
| `failover` | schedule | 2 h | The primary of `s-fo` pauses for 3 min: the switch, then the fail-back. Then a manual switch pins the backup, which must hold for 20 s, and a second one clears the pin. |
| `flap` | schedule | 24 h | The primary of `s-fo` stops and starts every 10 s for 2 min. Then the stream must settle on it. |
| `storm` | schedule | 6 h | Every long-lived player but `out-srt-long` drops and reconnects at once. Within 60 s, 30 short sessions of each protocol connect, read for 2 s and leave. |
| `edit-outputs` | schedule | 30 min | The HTTP-TS output of `s-srtl` toggles. Then the denied user agent of `soak-rules` changes, and a play with the newly denied one is refused at once. |
| `edit-live` | schedule | 1 h | The audio language of `s-vod` and the watermark text of `abr-sw` change. Both must apply live. |
| `edit-timeout` | schedule | 2 h | The input timeout of `s-udp` changes between 10 s and 12 s. It applies live and reopens nothing. |
| `edit-meta` | schedule | 1 h | The title, the description and the tags of `s-rtmp` change between two sets. The server answers `metadata`, and touches nothing that runs. |
| `edit-rebuild` | schedule | 3 h | The layout of `s-httpts` changes, and every 6 h the bitrate of `abr-churn` too. Both are rebuilds. |
| `template-rebuild` | schedule | 1 h | The whole config is written with another thumbnail interval in the template `soak-edit`, which rebuilds `s-tpl`. |
| `config-put` | schedule | 10 min | The config is written back as it is. Nothing may change. |
| `reload` | schedule | 10 min | The unchanged config file is reloaded. Nothing may change. |
| `asset-refresh` | schedule | 2 h | The watermark image of `abr-nv` is replaced, by one of two images in turn. |
| `stream-churn` | schedule | 1 h | `s-churn` is deleted and made again, and then gets a looping file above its input. The file must take over within 30 s. |
| `runtime-churn` | schedule | 15 min | A publisher runs for 4 min. Its runtime stream appears, and is gone within 60 s of the publisher's end. |
| `session-kick` | schedule | 15 min | A session of `abr-sw` with a token of its own is kicked and then refused for 60 s, while `out-abr-sw` goes on. |
| `restart-stream` | schedule | 1 h | The editor restarts `s-churn`, which must run again within 30 s. |
| `sign-in` | schedule | 30 min | The viewer signs in, sends a request with the token and signs out. The server refuses the token after that. |
| `sign-in-revoke` | schedule | 24 h | Another hash of the same password replaces the editor's. The editor's sign-in ends at once, and the viewer's goes on. |
| `player-limit` | schedule | 24 h | 48 SRT players connect to `s-vod` over 15 s, which fills it up to `max_players_per_stream`. Once all are there, the server refuses the next one and counts it with the reason `limit`. |
| `listener-move` | schedule | 24 h | The RTSPS listener moves to the spare port, closes, and opens again on its own port, each without a restart. The port that is open plays, and the other one refuses. Each change replaces the RTSP server, so every RTSP player reconnects. |
| `log-level` | schedule | 24 h | An edit sets `server.log.level` to `warn`, and a reload keeps it. The server then stops logging each request of the API, so a minute of the journal holds under a quarter of the bytes of the minute before. Then `info` comes back, and the lines with it: a minute holds at least half of the bytes of the minute before the edit, or at least four times those of the quiet minute. |
| `cli-token` | schedule | 24 h | `openstreamer sign-token -policy` signs a token of `soak-token`, and `s-srtc` plays with it. |
| `srt-rekey` | schedule | none | The sender changes the SRT key of a session every 16.8 million packets. The player counts the packets of its session. The row records each change that the session of `out-srt-long` lived through with its player going on, and each one that cut it. |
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
`conform-long` takes its turn from the wall clock, so a restart of the tool goes on with it. With every stream it has 27 rows, and each comes about every 7 h 20 min. A run has fewer: 13 in `ladders`, each about every 3 h 30 min, and 22 in `protocols`, each about every 6 h.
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
| `decode-errors` | lines | 1 | 0 | The lines that the ffmpeg of one decode probe printed, by the span rule. Of a DASH output they are the lines printed while the segments that the tool fetched are decoded. ffmpeg's own reader of live DASH prints hundreds of lines at times, with its own muxer's output too, so only how it ends counts. The lines of `out-push` are reported and never judged: MediaMTX starts a reader in the middle of a GOP, and ffmpeg prints a few lines for it. |
| `av-offset` | ms | 45 | 125 | The offset of sound against picture in one probe of a direct row, early or late, by the span rule. Viewers notice early sound from about 45 ms and late sound from about 125 ms. |
| `av-offset-relay` | ms | 440 | 0 | The same for the three rows whose streams read MediaMTX, which places the sound late. |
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
| `dvr-size` | ratio | 1.25 | 2 | `openstreamer_dvr_bytes` of `s-fo` over the bytes expected of the retention plus one chunk of an hour, at the byte rate measured on `play-s-fo`. `dvr-ladder` judges the recording of `abr-loop` by its span. |
| `dvr-disk` | ratio | 1.25 | 2 | The recordings' bytes on disk, as the final measure reads them, over `openstreamer_dvr_bytes` of the same minute, summed over the streams. |
| `dvr-gap` | s | 1 | 60 | A gap of a recording, or a recording that has stopped. A gap that touches no excusing window is graded by its whole length. Of one that touches a window, only the part outside every window counts: up to 30 s of it files nothing, and a longer part is graded whole. |
| `disk-free` | GB, below | 40 | 20 | The free space of the filesystem that holds the state directory. |
| `state-other` | MiB | 16 | 256 | What the state directory holds beside the recording and the webhook files, and what the transcoder left in its temporary directories, from the final measure. |
| `log-volume` | MB/day | 100 | 1000 | The server's journal. A heartbeat in which journald suppressed messages of the server is an S2 of its own, whatever the volume. |
| `secret` | count | 1 | 1 | A known secret, a canary, a token, a hash, a key block, a home path or a path of the install layout, found by a scan. A record that the tool refused to write for that reason counts too. |
| `scan-blind` | count | 1 | 0 | An hourly scan with a place it could not read. |
| `sample-blind` | min | 10 | 0 | How long one read of the heartbeat has failed without a break: the server's process, its journal, or the child of a running ladder. |
| `auth-open` | count | 1 | 1 | An API request without credentials, or with a sign-in that had ended, was answered with success. |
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
| `nvenc-sessions` | over expected | 1 | 3 | NVENC sessions of the host above the two that a run with `abr-nv` holds. |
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
| `restart-recovery` | s | 120 | 300 | From the planned restart, not from its mark, until every stream runs and every player progresses. |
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
| `play-s-tpl`, `play-abr-churn`, `play-abr-loop` | yes | yes | 40 ms | no |
| `play-s-vod` | yes | yes | 40 ms | yes |
| `play-s-fo` | yes | yes | 400 ms | no |
| `play-s-rtsp` | no | no | 400 ms | no |
| `dvr` | no | yes | 400 ms | no |
| `dvr-ladder` | no | yes | 40 ms | no |
| `out-dash`, `play-s-hls`, `play-s-av1` | no | no | 40 ms | no |
| `out-httpts`, `out-rtmp`, `out-rtsp`, `out-srt`, `out-rtsp-udp`, `out-srt-pass`, `out-srt-long`, `out-rtmps`, `out-rtsps`, `play-s-udp`, `play-s-httpts` | no | no | 40 ms | no |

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
| `sign-in` | 30 min | 00:26:30 | none | Nothing. |
| `edit-live` | 1 h | 00:27:30 | none | Nothing. |
| `edit-meta` | 1 h | 00:28:30 | none | Nothing. |
| `stream-churn` | 1 h | 00:37:30 | Q38 | A planned window of 52 s. |
| `storm` | 6 h | 03:46:30 | Q47 to Q48 | A planned window on every stream, and the sessions of its bursts. |
| `flap` | 24 h | 04:46:30 | Q47 to Q48 | A planned window of 2 min 45 s. |
| `listener-move` | 24 h | 05:46:30 | Q47 to Q48 | A planned window of 2 min on `s-rtmp`, `s-rtp` and `s-rtmps`, whose RTSP players reconnect. |
| `sign-in-revoke` | 24 h | 06:46:30 | none | Nothing. |
| `player-limit` | 24 h | 07:46:30 | none | 48 SRT sessions of `s-vod`, gone after 50 s. |
| `log-level` | 24 h | 08:46:30 | none | Nothing. |
| `cli-token` | 24 h | 10:46:30 | none | One session of `s-srtc`, for at most 20 s. |
| `thumbnail`, `watermark`, `dvr`, `dvr-ladder`, `settings`, `auth`, `sign-ins`, `policy`, `docs`, `console-read`, `secret-scan` | 1 h | 00:54:40 | Q55 | The hourly checks run one after another, for about 50 s. The playback of a recording leaves a session. |
| `template-rebuild` | 1 h | 00:57:30 | none | A planned window of 30 s. |
| `restart-stream` | 1 h | 00:58:30 | none | A planned window of 30 s. |
| `churn-players` | 1 min | 00:00:25 | none | A connection for at most 20 s, and an HLS or DASH session for 31 s more. It is gone 4 s before the next quiet beat. |

The refused play of `play-token` runs with the hourly checks. `conform-wrap` follows the wraps, and `srt-rekey` follows the packets of its session.
`planned-restart` and `console-tab` follow the run. So none of these four is in the table.

### Quiet beats

`op-leak` compares two heartbeats, one before an operation and one after it, so nothing else may differ between them.
It reads quiet beats only, and the timetable keeps those beats clear:

- An operation starts at second 30 of its minute. Every window, probe and check starts at second 25 or later. What each leaves is gone by the next quiet beat, or covers only beats that `op-leak` does not use.
- A unit of `op-leak` runs from the last quiet beat before the operation to the first one at least 60 s after its end. For a short operation at minute X, those are the beats of X and X+2.
- `config-put` and `reload` at minutes 1, 2, 31 and 32 run while a publisher of `runtime-churn` is connected. Both beats of such a unit see the same runtime stream, so they agree.
- The operations of once a day start at minute 46, each in an hour of its own, as `storm` and `flap` do. No unit ends on the beats of minutes 46 to 49, so what they leave disturbs none.

A toggle row alternates between states, so its unit runs from an operation that leaves a state to the one that comes back to it: two operations as a rule.
The toggle rows are `edit-outputs`, `edit-live`, `edit-timeout`, `edit-rebuild`, `template-rebuild`, `asset-refresh` and `edit-meta`.
A row is judged once it has 100 valid units, or 50 for a toggle row. `edit-timeout`, `asset-refresh` and `edit-rebuild` never reach 50 in a week, so the report lists them and only the growth bounds judge them.
The same holds for the operations of once a day, which have 7 units in a run.

A unit is valid when its two beats agree on the stream names and on the play sessions, and no planned or recovery window is open at either.
Any other unit is dropped and listed in the report.
That is what happens when a wrap window, a fresh token or a reconnect falls on a beat.

One thing this rule cannot see: a unit of `edit-outputs` or `template-rebuild` holds one toggle of `edit-live`, and a unit of `edit-live` holds one of `template-rebuild`.
A unit of `edit-meta` holds one of each, and a unit of `sign-in` holds one of either.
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

Each run has a clock of its own.
It starts at an explicit `clock-start` mark, after a calibration hour in which every part of the run's load is checked.
It counts heartbeat time, without pauses and starved minutes, and it is done at 168 counted hours.

### Runs and resumes

Every record is one line of a ledger, with one file for each UTC day.
A run begins with a `run-start` mark. The tool writes one at its first start on a data directory. For a new run, as after a PATCH, a command of its own writes the mark and starts nothing.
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

There were two rehearsals, both on 2026-12-24: the first on the first build of v2.0.2, the second on its second build. Each probed all 25 outputs without a secret at least twice. The values rest on these readings:

| Bound | S2 | Rehearsal | What it read |
|---|---|---|---|
| `docs-read` | 1000 ms | Both | The slowest judged check took 15 ms. The slowest check of all took 339 ms, in the second and on a first build of the site, which is not judged. |
| `decode-errors` | 1 | Both | No output but `out-push` and the DASH ones printed a line. `out-push` printed 5 lines in one probe of the first and 3 in one of the second. The lines of the DASH rows came from ffmpeg's own reader. Neither kind is judged any more. What is judged of a DASH row now, the lines of decoding its fetched segments, was counted in no rehearsal. The first probes of a run read it first. |
| `av-offset-relay` | 440 ms | First | `play-s-fo` read 348.6 ms, the most of the three relay rows. 1.25 times that, rounded up to 10 ms, is 440 ms. It is a single reading: the other five of `play-s-fo`, over both rehearsals, were between 270.8 and 271.7 ms. |
| `av-offset-push` | 800 ms | Both | `out-push` read at most 144.2 ms in the first and 140.9 ms in the second. |
| `av-creep` | 20 ms | Both | Two measures of one direct row were at most 4.7 ms apart. |
| `player-reconnects`, `player-lost`, `output-resyncs`, `rung-gaps` | 1 | Second | Nothing rose outside the planned windows and the kill of the server. In the first, `play-s-fo` reconnected 62 times in the 3 min before that kill, on 4xx answers after a fail-back of its stream, so the value of `player-reconnects` does not rest on it. That build was withdrawn. The other three counted nothing in either. |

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
The restart ends the uptime, every generation, every child's life and every sign-in, so it comes only when nothing else is missing.
Its window opens at the `planned-restart` mark. It closes when every stream runs and every player progresses, or 300 s after the server's new start.
`restart-recovery` is timed from the last heartbeat that read the old process, so the time between the mark and the restart is not part of it.
Without a new start within 10 min of the mark, the window closes as an S1 of `restart-recovery`, and the planned restart is still to be made.

### A fix and a new run

An S1 or an S2 stops the clock and leaves the load running, so that more findings can join the same fix.
The fix reaches `main` by pull request, and ships as the next PATCH through the [release flow](release.md).
The PATCH is installed over the build under test, as [the upgrade guide](../how-to/upgrade.md) says, and the seven days of that run start again from zero.
A run that had passed on the older build is owed again on the PATCH, since a PATCH is another build.
It stands only when the files that the PATCH changed cannot run in it, and the owner of the release says so.
The build that passed both runs is the one that is promoted.

From the release of the candidate to the verdict of the second run, the product code on `main` is frozen: only fixes of the soak's findings reach it.
Before each PATCH, the files that changed since the clock started are listed, and each must belong to a fix.
The soak's own code, the conform rules, the measure of sound against picture (`internal/avsync`), the tests and the docs that no binary holds are outside the freeze.

### Pass conditions

A run passes when all of this holds:

- 168 hours are counted, and one server process lived at least 96 h of heartbeat time, with every growth bound computed for it.
- No S1 or S2 is left after grading, and none is under review, counted from `clock-start`.
- Every row that runs has evidence.
- Every timestamp boundary below was crossed.
- `tab-day`: the samples in which the console's tab shows the dashboard span at least 24 h. This is needed before the planned restart.
- `sign-in-life`: the server refused the standing sign-in in use once its 7 days had ended, counted in time awake. A run whose server started again before that, or whose tool was down for about 12 h in all, cannot show it, and its report says so.
- The bounds are those that `clock-start` recorded, and the tool could read the server's journal at each of its starts.
- The epilogue is done.

A pause adds nothing to a span. It ends one only when what the span measures changed across it.

**Evidence** depends on the kind of the row:

| Kind | Evidence |
|---|---|
| input | Every stream of the row was `running` at the end of at least 95 % of the counted hours, and of the last one. |
| output | The player progressed in at least 95 % of the counted hours, and in the last one. |
| feature | The row's check gave what it reads in every counted day. For `settings`, `dvr-ladder` and `sign-ins`, it did so in at least 95 % of the counted hours instead. |
| schedule | At least one operation had the expected outcome. |
| measure | The row's fields were read in at least 95 % of the counted hours, and in the last one, each against its own cadence. `secret-scan` is counted by the day. |

Two schedule rows have conditions of their own instead: `planned-restart` has the epilogue's condition of the same name, and `console-tab` has `tab-day` and the epilogue's `tab-after-restart`.

Two feature rows also need one check in the run that found the filter of their target working: `webhook-http` that events were left out, and `webhook-file` that the deliveries were the filtered ones. Deliveries alone would not show a filter that is never checked.

**Timestamp boundaries.** A field that is too short for a week wraps, and v1 lost every transcoded stream at one such wrap:

- MPEG-TS time has 33 bits and wraps every 26.5 h. The sources of `in-rtsp`, `in-hls`, `in-srt-listener`, `in-srt-caller`, `in-udp`, `in-rtp` and `in-httpts` each ran at least 27 h without a break.
- `s-rtmp`, `s-fo`, `abr-sw` and `abr-nv` each had one generation of at least 27 h.
- On `abr-sw` and on `abr-nv`, one transcoder child lived at least 27 h, and one at least 96 h, which its growth bounds need.
- On `abr-loop`, one transcoder child lived at least 96 h. Its time starts again with every loop, so it has no wrap to cross.
- Each row that sees a wrap saw one without a `pts-jump`, and passed one `conform-wrap` window across it.
- RTMP time leaves its 24 bits after about 4.66 h. `src-rtmp` ran for at least 5 h, and one session of `out-rtmp` lived past that point, both without a jump.
- SRT time has 32 bits of microseconds and wraps every 71.6 min. One session of `out-srt` and one connection of `src-srtc` each lived at least 2 h.
- An SRT connection with a passphrase changes its key every 16.8 million packets. The server ends a packet with each frame and sends about 182 a second here, so a key lasts about 26 h. The session of `out-srt-long` lived through one change at least, which is the evidence of `srt-rekey`.

A boundary is asked of the run that has its rows.

The span of a source, the 27 h or the 5 h, counts from the latest of three times: the start of its container, the start of the server's process, and `clock-start`.
A source that was already running when a PATCH was installed must therefore wrap in front of the new server.

**The epilogue** adds five conditions that no run can meet before it:

- `planned-restart`: the server was restarted after the mark, and recovered. A mark alone does not meet it.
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

**The soak passes** when both runs passed on the same build and under the same bounds.
The two `run-start` marks record the same version and archive, and the two `clock-start` marks the same hash of the bounds.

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
- a thumbnail or a ladder made from a copied AV1 rendition: `s-av1` copies one and decodes nothing, because `ladders` has no CPU left for another decoder;
- the level of the sound after `gain_db`, which no probe measures: the gain runs all week on `abr-loop`;
- the limits `max_players_per_address` and `max_players`: `player-limit` reaches the limit of one stream alone;
- a listener other than RTSPS moved or closed under load;
- the lines that the file target of the webhooks writes: the tool reads their count, not the lines. The HTTP target has `except_streams` and no `streams`;
- a sign-in that a changed role, a changed list of streams or a removed user ends, and the caps of 16 sign-ins for a user and 256 for the server;
- a change of an SRT key whose answer is lost, which the tests of `internal/output/srtout` cover;
- the log level changed in the config file and applied by `SIGHUP`: `log-level` changes it through the API;
- an HTTP-TS pull over plain HTTP, since `s-httpts` pulls over HTTPS;
- the policy rules `allow_user_agents`, `allowed_domains` and `deny_countries`, and a changed `token_secret`;
- a country database replaced under load, which only the rehearsal does;
- an interlaced source, `deinterlace: auto` and `deinterlace: bff`;
- the resize modes `crop`, `stretch` and `fit`, and the profiles `baseline` and `main10`;
- H.265 over RTMP, RTSP, SRT and HTTP-TS, AV1 over RTMP, and a keyframe interval above 4 s;
- NVENC sessions closed and opened again inside a living server, which only the rehearsal sees;
- two scheduled operations within the same seconds.

What only the rehearsal runs together, for about an hour:

- the whole load at once, with the contention that a lighter load hides;
- the two large ladders beside the recording of `s-fo`, the failover, a template rebuild or the pulls through MediaMTX;
- the server's play tokens beside the tokens of a policy;
- `edit-live` of `s-vod` beside the streams of `protocols` that copy `s-vod`.

Time:

- `timeShiftBufferDepth` of live DASH, a known limit of the server: it can fall short of the span that the timeline lists;
- the lines that the server writes before the first start of `ossoak run`: the tool reads the journal from that start on. The measure at the end of a run searches the whole journal for secrets;
- a play token in a log of the server for up to 2 h after a restart of the tool: the scan for secrets does not know the tokens that the tool held before it;
- latency that creeps up over days, which only a player with a playback clock can measure. The marks say that a picture and a sound belong together, not how old they are.

Sound against picture:

- `out-srt-pass` and `out-abr-sw`, which no probe reads because they need a secret. No decoder sees the H.265 rendition of `abr-sw`;
- every rendition of a master playlist but the first;
- `s-churn`, `short.mp4` and the runtime streams, which no long-lived player plays;
- an offset of a whole number of 4 s periods, which reads as zero;
- what a player's own clock makes of correct timestamps;
- on the three rows that read the relay, a change from one session of the relay to the next, unless it passes 440 ms;
- on `out-push`, every change below 800 ms.

So the soak says little about sound after a failover: a fail-back that left it 100 ms late on `s-fo` would pass. `TestAVSyncFailover` in `internal/e2e` holds every mark around both switches to 45 ms.

Packets that an input lost, by `openstreamer_stream_input_packets_lost_total`, are reported for each stream and day, and are not judged. `conform`, `decode-errors` and `player-lost` judge what a loss does to viewers.

## Day by day

Each run goes through the days below, `ladders` first. T0 is the time of the run's `clock-start` mark.
With the rehearsal, the two runs take about 18 days when nothing pauses and nothing fails.

| When | What happens |
|---|---|
| Before the first run | A rehearsal of the whole load for at least an hour, from a temporary layout and without root. It kills the server, the transcoder child of `abr-nv` and the tool once each, and calibrates the bounds for both runs. |
| Day 0 | The checks of the host, the install and a first measure. Then the calibration hour, which lasts until the hourly checks have run twice, up to two hours: the budgets hold, the host's CPU stays under 85 % busy, and every row that is due within the hour has evidence. Then T0. |
| T0 to T0+6 h | The warm-up of the first server process. The time counts. |
| About T0+5 h | The first RTMP times beyond 24 bits, on the input and on `out-rtmp`. |
| T0+6 h to T0+12 h | The growth base of the first server process. |
| Every 12 h | A report, with the pass conditions still missing and the earliest time for each. Every 24 h, a report of the day. |
| About T0+25.5 h, then every 26.5 h | The output time wraps on the rows that see a wrap, within seconds of one another. `play-s-fo` wraps apart from them, because of its failovers. |
| About T0+25 h, then every 26 h | In `protocols`, the sender changes the SRT key of the session of `out-srt-long`. |
| T0+144 h | The console's tab opens. |
| About T0+167 h | The standing sign-in in use reaches the end of its 7 days, and the server refuses it. |
| T0+168 h, once the clock is done | The epilogue: the first verdict, the planned restart, the second verdict, the measure and the final verdict. Only after a pass is the load stopped and the install removed. |
| Between the runs | The data directory of `ladders` is moved aside, and `protocols` starts from a fresh install of the same build. |
| After the verdict of the second run | The promotion of the build that passed both runs. |

## Budgets

Each run is sized for a host with 8 CPUs and 14 GiB of memory that runs no other Open Streamer and has other work to do.

| Resource | Budget |
|---|---|
| CPU | At most 3 cores as an hourly mean, for the server, its transcoder children, the sources, MediaMTX and `ossoak` together. The console's tab adds 0.2 core on a run's last day. |
| Memory | At most 3 GiB for the same processes together, the console's tab included. The rehearsal, which runs every stream, has 5 GiB. |
| Memory of the host | At least 3 GiB available. |
| Disk | Less than 4 GB for a run's data and its recordings. |
| Free disk | At least 40 GB. |
| NVENC | Exactly two sessions in `ladders` and in the rehearsal, and none in `protocols`. |

Short encodes on a busy host gave these estimates: about 3.0 cores and 2.3 GB for `ladders`, and about 2.8 cores and 2.5 GB for `protocols`.
Neither run has a margin worth the name: `ladders` on its CPU, and `protocols` on its memory once the console's tab is open.
No figure is proven before the rehearsal, which reads the CPU and the memory of each part.
A run whose calibration hour reads above a budget does not start its clock.
