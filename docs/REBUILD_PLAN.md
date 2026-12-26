# Rebuild Plan: Open Streamer v2

**Status:** approved direction, design proposed. Each milestone gets its own
task-level plan under `docs/superpowers/plans/` when it starts. M1 is written:
[2026-11-10-m1-media-core.md](superpowers/plans/2026-11-10-m1-media-core.md).

**Decision:** v2 is a new codebase. No compatibility with v1's API, config,
storage layout or internals is kept. v1 stays on `main` until PR #53 merges v2
into it, after M6r and M6c; M7 then soaks v2's first pre-release, cut by the
release flow (M6r).

**Why:** the playback defects in v1 (DASH not playing, A/V drift, corrupted
pictures, failures after failover) come from five properties of its pipeline,
not from isolated bugs. See [bug-review/README.md](bug-review/README.md) for the
175 suspected defects and §1 below for the causes. v2 is designed so that none
of the five can exist.

## 1. What v1 got wrong, and the v2 rule that replaces it

| # | v1 property | Defect family | v2 rule |
|---|---|---|---|
| R1 | The hub carries raw TS chunks and AV packets, and every consumer branches on them | Empty or black outputs | The hub carries one type: `media.Frame` |
| R2 | Timestamps are rewritten in five or six places, at millisecond precision | A/V offset, drift, wrong durations | One `Clock` per stream, at ingest, in 90 kHz `int64`; nothing downstream rewrites time |
| R3 | A new session is a one-shot flag in a lossy channel | Consumers miss failovers | Every frame carries its `Epoch`; a consumer that lost frames still sees the change |
| R4 | A slow subscriber loses single packets | GOPs broken mid-way | A lagging subscriber skips to the next keyframe and is told how much it lost |
| R5 | Eight places demux MPEG-TS, each assuming PTS order | B-frame and codec handling differs per output | One TS demuxer and one TS muxer; containers are written by shared building blocks |

## 2. Scope

**In v2.0 (M1 to M6):**

| Area | Included |
|---|---|
| Inputs | RTMP push and pull, RTSP pull, SRT pull and listen, UDP (unicast and multicast), HLS pull, HTTP-TS, VOD files (MP4, MOV, M4V, TS), always looped, `copy://` |
| Codecs | H.264, H.265, AAC. Any other track is skipped at ingest with a logged reason |
| Transcoding | Per-stream subprocess on libav: decode once, encode an N-rung ladder, NVENC and software, audio AAC re-encode, passthrough per track |
| Picture features (M4c) | Watermark (text with time directives, image from an asset library), applied before the ladder so every encoded rung carries it (a ladder with a copy-video rendition rejects it). Thumbnails: a JPEG every N seconds from the decoder, also for passthrough streams by decoding keyframes only |
| Outputs | HLS (fMP4 and TS), DASH (fMP4), HTTP-TS, SRT, RTMP play, RTSP play, RTMP push-out |
| Control | Declarative stream specs in one YAML config file with the server settings and the users, REST API with Basic auth (viewer and editor), a whole-config editor, reload on SIGHUP, per-stream supervisor, input failover by priority |
| Operations | Prometheus metrics, `slog` JSON logs, pprof, conformance CLI |
| Platforms | The server is pure Go and builds for any OS. The transcoder runs on Linux amd64 and arm64 with glibc 2.39 or later (Ubuntu 24.04+, Debian 13+); `internal/transcode` returns `errors.ErrUnsupported` on non-Unix systems. Encoding is software (libx264) and NVIDIA NVENC (`h264_nvenc`, per rung). macOS, Windows, VAAPI, QSV and VideoToolbox are out of v2.0 (ruling R-M4d) |
| Later in v2.0 (M6) | DVR and timeshift, a VOD library (named mounts, file API, MP4 and TS inputs written `<vod_name>://<path>`), auto-publish by template (RTMP/RTMPS, SRT, RTSP RECORD), templates, playback sessions and tokens, webhooks (HTTP and local file) |

**Dropped:** `mixer://` (audio from another stream; it will come back after
v2.0.1, see the Backlog), S3 input, TS data PIDs (SCTE-35, teletext, KLV), v1's swagger docs.

## 3. Architecture

```
          ┌────────────── stream supervisor (one goroutine per stream) ──────────────┐
input ──► reader ──► demux ──► Clock ──► source hub ──► transcoder ──► rendition hubs ──► outputs
(RTMP, RTSP,      (TS, FLV,   (epochs,      │            (subprocess,        │
 SRT, UDP, HLS,    RTP)        90 kHz)      └──────── passthrough ───────────┘
 HTTP-TS, file)
```

### 3.1 Frame

Package `internal/media`. The only type that crosses a package boundary on the
media path.

| Field | Type | Meaning |
|---|---|---|
| `Track` | `int` | Index within the stream; outputs never assume one video and one audio |
| `Config` | `*TrackConfig` | Codec and parameters: dimensions; every VPS, SPS and PPS in use, keyed by ID; sample rate, channels, AudioSpecificConfig. Immutable; a new pointer means a configuration change |
| `PTS`, `DTS` | `int64` | Stream time in 90 kHz ticks. Never wraps. `PTS >= DTS`. DTS strictly increases per track |
| `Key` | `bool` | Random access point (H.264 IDR, H.265 IDR, CRA or BLA). Always true for audio |
| `RASL` | `bool` | H.265 leading picture that cannot be decoded when decoding starts at the preceding CRA. Anything that starts on a CRA drops these |
| `Data` | `[][]byte` | Video: NAL units without start codes, with no VPS, SPS, PPS or AUD. Audio: one raw AAC frame, no ADTS header |
| `Epoch` | `uint32` | Increases at every timeline break: source restart, failover, transcoder respawn, codec configuration change |

Parameter sets live only in `Config`. Every output whose container carries
them in-band (TS, RTP, FLV for H.265 resends) re-inserts all of them before
each keyframe; fMP4 puts them in the init segment.

Audio timestamps inside one source packet are derived from the sample count
(1024 samples per AAC frame), not by adding a rounded per-frame duration, so
rounding never accumulates. Outputs that need a sample-rate timescale (fMP4
audio) compute durations from sample counts too.

### 3.2 Clock

One per stream, between demux and the source hub. Readers hand it source
timestamps that are already unwrapped (33-bit TS PTS, 32-bit RTMP, RTP), each
frame with its arrival time: when the reader received the bytes that completed
it. `PushAt(frame, arrival)` takes both; `Push` stamps the current time.

- **Within an epoch,** stream time = source time − epoch base + epoch start, so
  deltas between frames and between tracks are kept exactly.
- **At an epoch start,** it drops video until each video track's first
  keyframe (and H.265 RASL frames after it), drops audio that would be
  presented before that keyframe, then holds frames until every known track
  has a usable frame, or for up to 1 s of source time counted from the
  keyframe. If video is expected but no keyframe arrives within 5 s, it
  releases audio alone; the first keyframe after that opens a new epoch, so
  audio and video always start together within an epoch. The epoch base is the
  smallest DTS held. The new epoch starts after the latest *presentation* end
  of the previous one (largest PTS plus frame duration over all tracks), so
  neither decode nor presentation time overlaps across epochs.
- **A jump** opens a new epoch. Jumps are judged against a stream-wide source
  high-water mark, not per track: one track going quiet while others continue
  is a gap, not a jump. A frame that continues its own track's timeline in the
  current epoch is never a jump, so a constant skew between tracks (above the
  2 s backward-jump limit) stays in one epoch; a real loop or jump breaks the
  track's own continuity too. A small backwards step on one track drops that
  frame and counts it.
- **A configuration change** (new `TrackConfig` pointer) opens a new epoch, so
  outputs get one signal for "new init segment or discontinuity". When several
  tracks change together (failover, PMT change), it is one epoch change and the
  new input's first GOP is kept.
- **A configuration-change epoch holds its whole 1 s window,** even when every
  track already has a frame. A track that changes later, inside the window,
  joins the same epoch, so staggered changes are one epoch change.
- **A late-joining track** (one that was not in an epoch when it was released
  and shows up later) opens the next epoch at the next video keyframe. Its
  hold is raised to its lateness plus 200 ms, capped at 5 s, so it starts
  with the others. Each track does this once per input; after that it joins
  the current epoch late, and is counted. An input switch resets it.
- **Drift (live sources).** Per epoch, a frame's offset is its arrival minus
  its stream time since the epoch start. The window is 10 s, or four
  arrival steps when the reader delivers in chunks (`Spec.ArrivalGranularity`:
  an HLS segment arrives whole, so 6 s segments give a 24 s window); four,
  so that it strictly holds three arrivals even when a source falling behind
  spaces them by more than a step. The
  baseline is the smallest offset over the epoch's first window of arrivals;
  bursts and network delay only raise offsets. Once per second after that,
  the drift is the smallest offset over the last window minus the baseline,
  judged only when the window holds three distinct arrival instants, so one
  slow segment fetch is no drift. Above `MaxDrift` (2 s for live inputs;
  paced inputs react only to a source falling behind), the next video keyframe
  opens a drift epoch. It keeps the epoch's constant offset and removes only
  the drift; frames that would overlap the previous epoch are dropped and
  counted.
- **Lead (input switches, since v2.0.2).** An input that takes over hands
  over a backlog at once (a relay's last GOP, a copy from the hub's last
  keyframe, an origin's buffer). An epoch that starts where the previous one
  ends, as the anchors below require, would end one backlog further ahead of
  arrival at every switch, without end: the soak's rehearsal of 2026-12-24
  found a stream whose HLS playlists answered 404 after nine switches, since
  a segment is listed only once its wall has passed. So the first epoch of a
  new input (a stream's only input, reopened after a failure, is one too)
  from a live source that is not paced starts at the first video keyframe
  whose own time (the input's timing counted from its first arrival, and no
  earlier than the frame's own arrival) is at most 1 s
  (`media.MaxAnchorLead`) before the previous epoch's presentation end, and
  is placed at the later of its arrival and that end. Meanwhile it keeps the
  newest keyframe that is at most 4 s early (`clock.maxHeldLead`) in hand,
  with the frames after it, and starts there when none better has arrived by
  that end: dropping by time alone left a pause of up to a GOP at switches
  that had none, also when the new input had no backlog. Epochs neither
  overlap nor step back, and the lead is at most 1 s plus the input's own
  backlog, or 4 s plus that backlog after a start at the keyframe in hand,
  however often the input changes. A pause is left when the last keyframe
  before the end is more than 4 s early (longer GOPs, on a stream further
  ahead than that): keeping it would leave a source with few keyframes ahead
  without bound. The hub gets nothing while frames are in hand, so a push
  viewer that buffered less than the lead stalls for the difference. A
  stream within 1 s of arrival keeps the new input's whole backlog. A paced
  input (a file, HLS pull) keeps the chain rule: the pipeline holds its
  frames until their wall, so it waits the lead out and loses nothing. So
  does a reader's discontinuity or a loop, which is no new input (Backlog: a
  publisher replaced on a listening input). Dropped frames are counted
  (`Stats.DroppedLead`).
- Each epoch records a wallclock anchor: the arrival time of its first frame.
  DASH and DVR use it to map stream time to wallclock, never letting a period
  start before the previous one ends, which matters for bursty sources such as
  HLS pull and VOD loop. Outputs never use wallclock for media timing.

### 3.3 Hub

One per (stream, rendition). Writes never block.

- Each subscriber has a bounded queue. When it is full, the subscriber enters
  skip mode: each video track resumes at its own next keyframe, and audio
  resumes once every live video track has (any frame for audio-only
  streams), so it always resumes on whole GOPs.
  RASL frames after a resume CRA are dropped too, up to its first trailing
  picture.
- Each delivery carries `Lost`, the number of frames skipped before it. Outputs
  treat `Lost > 0` like an epoch change.
- The hub keeps the current GOP. A new subscriber starts with it, so it starts
  on a keyframe and gets the current `TrackConfig` with the first frame.
- Drops are counted per subscriber, under the subscriber's name.
- The frames of a Clock release that nothing separates (an anchor, a pacing
  sleep) are written as one step (`WriteAll`) into a hub that is not live
  yet, so a reader of the hub's state never sees them half written: a
  stream whose audio arrived before its first keyframe is not live on the
  audio alone. The hub's lock is held for a step, so once the hub is live
  (and has its subscribers) the pipeline's writer ends a step at 64 frames
  (`writeRun`).

### 3.4 Output kit

Shared by every output, in `internal/ts` (TS muxer), `internal/mux` (fMP4 writer), `internal/segment`, and the protocol libraries `pkg/rtmp` and `pkg/rtsp`:

- **Segmenter:** cuts the frame sequence into segments and parts on video
  keyframes, from stream time only. It decides timing once; HLS-TS, HLS-fMP4,
  DASH and DVR consume the same segments. Audio is cut at the cut's PTS K,
  not by arrival order (rulings R-F3 and R-T1d, M4a): at a keyframe,
  MaxDuration or anchor-change cut, audio presented at or after K moves to
  the next segment, and the closed segment is held until every other audio
  track of the epoch reaches K or any track is 1 s past it (later audio
  below K is counted by `Late()`). Video tracks other than the anchor stay
  in arrival order, since their decode order differs from PTS order. Closes
  at an epoch change, `Lost` or `Flush` move nothing, so a segment closed by
  an epoch change or `Lost` may hold audio past its end.
- **TS muxer** (our `pkg/mpegts` writer), **fMP4 writer** (mp4ff `mp4`), **FLV tag
  codec** with enhanced RTMP for H.265 (`pkg/rtmp`), **RTP** packetisers, all
  our own in `pkg/rtsp` (M3b2): H.264 (RFC 6184, single NAL unit and FU-A),
  H.265 (RFC 7798, single NAL unit and FU) and RFC 3640 AAC; `pion/rtp` only
  marshals the packets. pion's payloaders take Annex B input and keep their
  own parameter-set cache, while ours take the frame's NAL units and send the
  parameter sets of `Config`, with one meaning of MTU (the RTP payload size)
  across codecs.
- **Epoch handling:** what an output does at an epoch change or `Lost > 0`
  (discontinuity tag, new period or init segment, sequence headers resent)
  lives in each muxer rather than in one shared helper, since the actions
  differ per container. The FLV muxer (`internal/mux/flv`, M3b1) sends one
  `onMetaData` and each carried track's sequence header per epoch and after
  every resync, and resumes after a loss at the next video keyframe. The RTP
  muxer (`internal/mux/rtp`, M3b2) needs nothing at an epoch change beyond the
  new parameter sets, which go in band before every keyframe anyway: RTP
  timestamps follow hub stream time, which is continuous across epochs, so
  they stay continuous. After a loss it resumes at the next video keyframe,
  with its parameter sets, and drops the audio presented before it. A codec
  change on a carried track, a new AAC config, or a frame of a kind the
  session's SDP lacks ends the session with a BYE per track (the SDP cannot
  follow; players reconnect and DESCRIBE again).
- **Parameter sets:** TS, RTP and FLV writers re-insert every parameter set
  from `Config` before each keyframe. No muxer or packetiser library does this
  for us.
- **HLS renditions stay aligned** (M3b3, closing the M3a rulings R4, R9 and R7,
  which are not §1's rules of the same number): every CMAF per-track playlist
  lists one entry per segment in the window, the track's part or an
  `EXT-X-GAP` placeholder (`gap-{track}-{seq}.m4s`, answered 404 and never
  loaded). Media sequence numbers and discontinuity counts are therefore equal
  across renditions by construction, also across a stretch where a track is
  absent, across window eviction, and when loss merges discontinuities in one
  rendition. A gap entry's `EXT-X-MAP` is that of the track's latest real part
  so far, so no listed entry changes between refreshes (RFC 8216 §6.2.1).
  DASH needs no placeholders: periods carry their adaptation sets.
- **ABR presentation (M4b).** A transcoder ladder is served as one ABR
  presentation, whose segments align across rungs by construction:
  - *One hub, one packager* (ruling R-B1). The transcoder writes the
    *presentation* hub (§3.5): rendition i's video is track i, in ladder
    order, and each source audio track a is track (number of renditions) +
    a. One `live.Packager` in ABR mode packages it, so media sequence
    numbers and discontinuities are the same in every variant by
    construction. A manifest layer over the per-rendition packagers was
    rejected: their independent segmenters and losses can disagree on
    segment numbers and discontinuities (RFC 8216 §6.2.4).
  - *Alignment comes from the merger* (R-B3). The presentation's merger
    holds a keyframe barrier at every source main-video keyframe K (+D), so
    every rung's frames before its IDR at K come out before any rung's IDR
    at K, rung 0's IDR first, and the unchanged segmenter, cutting on the
    lowest video track, cuts every rung at the same frame. This holds for
    sources whose keyframes are IDRs (closed GOP); an open-GOP copy rung's
    leading pictures land after the barrier, so its segments there do not
    decode on their own. The barrier waits for a late rung, and what it
    waits follows the encoder's delay (M4b final review, finding C1): an
    encoder trails the copy rung by a number of frames (about 30 with
    x264), which is 1.2 s of stream time at 25 fps, 2 s at 15 fps and 3 s
    at 10 fps, so a fixed 2 s hold released the copy rung ahead of the
    barrier at every keyframe from 15 fps down, and the encoded rungs were
    out of every segment. The merger measures each track's lag behind the
    furthest frame pushed and holds 1.5 × the largest, at least `MergeHold`
    (2 s; 25 fps is unchanged) and at most 4 × `MergeHold` (8 s); a new
    epoch's first frame waits, in wall time, 1.5 × the largest lag learnt
    in an earlier epoch for the rungs announced for it, or that cap when
    none is known (the first epoch). A track's lag is forgotten once it has
    been silent for more than the cap of stream time. The costs: the
    presentation runs as far behind its source as its slowest rung (it did
    already, for every rung but the copy); a rung that falls
    silent, or a respawned child that never delivers, stalls it for up to
    the hold once (2 s at 25 fps, at most 8 s) before the rung is given up
    until it delivers again; and the copy rung's frames wait in the merger
    for that long. An encoder more than 8 s of stream time behind (below
    about 4 fps with x264's defaults) is beyond the cap: the copy rung is
    then released ahead of *every* barrier, and the rungs that miss it are
    out of every segment, not one, for as long as the lag lasts; the copy
    rung can also open the epoch and keep the anchor. That is accepted,
    and visible: `live.Packager.Rungs` counts each rung's gaps and frames
    left out, and the packager warns about them (below).
  - *A rung that misses the segment start is left out* (R-B8,
    `segment.Options.AlignVideo`). (1) A lower video track takes the anchor
    only at a keyframe at or above the open segment's Start (strictly above
    the newest closed segment's Start when none is open; any keyframe before
    the epoch's first segment), and its earlier frames are dropped; at
    Start the open segment is taken back and reopened by the new anchor. No
    segment ever starts at or below its predecessor's Start. (2) In a
    segment that is not Forced, a video track other than the epoch's anchor
    enters only at a keyframe whose PTS equals the segment's Start; until
    then its frames are dropped, and a track whose first keyframe in the
    segment has another PTS is left out of it. (3) A rung that leads the
    anchor (its IDR at K reached the segmenter before rung 0's): at a cut
    at K, its frames from its keyframe at K on move to the next segment,
    as audio does, so its part of the closing segment ends at K and the
    next starts on its keyframe. A rung that missed the barrier at one K
    (past the merger's hold, swallowed by a slow subscriber, or with no IDR
    at K) therefore costs, at that K: when it trails the anchor, its frames
    below K that came after rung 0's IDR (its previous part is cut short by
    them), or a gap entry for that one segment when its IDR at K is missing
    or lost; when it leads the anchor, nothing. Never a part that does not
    decode from its start, and never a part running past its segment,
    except a leading rung with no keyframe at K, whose frames are not moved
    (Backlog). A rung that misses every barrier (an encoder beyond the
    merger's cap, above) pays that at every segment. The packager counts
    it per rung (`live.Packager.Rungs`: segments without the rung, and
    frames left out, from `segment.Segmenter.LeftOut`) and logs a warning
    when the counts rise, at most once every 10 s; osdev reports them with
    its packager counters. Under AlignVideo a segment closed
    without a cut records each video track's own span where it differs from
    the anchor's (`VideoDurations`).
  - *HLS TS* (R-B4). One TS per segment per video track that has frames in
    it, holding that track and every audio track, muxed with the video at
    track index 0 and audio at 1 + its rank among the window's known audio
    tracks, so every variant has the same PIDs; continuity counters are per
    variant, and no combined TS is muxed. `hls/index.m3u8` is the
    multivariant playlist; `hls/v{track}.m3u8` lists one entry per segment,
    `{track}-{Seq}.ts`, or a `gap-{track}-{Seq}.ts` placeholder when the
    variant's video has no frames in the segment or its mux failed.
    MEDIA-SEQUENCE is the first Seq. A real entry's EXTINF is its variant's
    own duration (`VariantTS.Duration`): the segment's, except in a segment
    closed without a cut, where each rung's own span is used (the anchor
    rung can stop early, as at a respawn, while the copy rung runs on); the
    same duration divides that variant's bytes for BANDWIDTH. All TS
    variants share one TARGETDURATION, the largest over every listed segment
    and variant duration, whichever playlist is fetched first.
  - *HLS fMP4 and the masters* (R-B5). `cmaf/master.m3u8` lists the
    variants `v{track}.m3u8` in rendition order, with the audio as a
    rendition. BANDWIDTH is the window's peak over segments of (variant
    video part bytes + default audio part bytes) × 8 / duration, the
    variant TS's bytes for HLS TS; RESOLUTION is the window's largest. No
    AVERAGE-BANDWIDTH or FRAME-RATE.
  - *DASH* (R-B6). Video tracks of the same codec share one AdaptationSet,
    each Representation with its own SegmentTemplate (init, media,
    startNumber, timeline, presentationTimeOffset). The set carries no
    `segmentAlignment` attribute: part numbers stay per track, since a gap
    cannot be expressed in a `$Number$` timeline, so after a gap the
    Representations' numbers differ by a constant. Alignment holds in time:
    no segment of one Representation straddles another's segment start.
    Audio, and every non-ABR stream, keep one set per track.
  - With ABR off (`live.Options.ABR`, `segment.Options.AlignVideo` and
    `transcode.Options.Presentation` false) every output is byte for byte
    what M4a produced.
- **TS streaming** (M3b3): HTTP-TS and SRT share one loop, `internal/output/tsstream`.
  After hub loss (`Lost > 0`) it drops frames until the next video keyframe
  (audio-only: the next frame), writes PAT and PMT, sets the
  `discontinuity_indicator` on the first packet of every track PID from there
  on, and drops audio presented before the keyframe. HTTP-TS starts from the
  hub's cached GOP (`SubscribeCached`), like the other streaming outputs.
- **SRT output** (M3b3): one gosrt listener; the stream ID selects the stream
  (request mode only, every refusal identical). Writes are cut to 1316-byte
  payloads (fewer whole TS packets when a caller's MSS is lower, so each write
  stays one SRT packet; below 4 packets the connection is closed at once and
  counted as refused) and
  retried when gosrt's send queue is full, and paced by a token
  bucket per connection (2.5 times the stream's bitrate, between 2 Mbit/s and
  256 packets per 5 ms), so a GOP replay at join does not arrive as one burst
  that is too late at 120 ms latency. Vanished receivers are ended by the
  reader goroutine, stalled ones from `conn.Stats`. Stream IDs are taken
  literally, never percent-decoded (ruling R-CI2): ffmpeg 6.1 does not
  URL-decode a URL's `streamid` (ffmpeg 8 does), so with ffmpeg pass the ID
  raw (`?streamid=#!::r=live/name`) or with `-streamid` (clients whose URI
  parser treats `#` as a fragment need their own stream ID setting).
  Since M5c2a a stream may require a passphrase of its SRT players
  (`outputs.srt_passphrase`, R-T5 of the M5c2a plan), asked per connection
  request from the stream ID's stream (gosrt's `ConnRequest.SetPassphrase`,
  the caller's key length taken). Three refusals (R-T9): an unencrypted
  request to a stream with a passphrase is `REJ_UNSECURE` and a wrong
  passphrase `REJ_BADSECRET`, both counted as `reason="secret"`; an address
  (an IPv6 one by its /64) with 5 wrong passphrases inside 10 s has its
  encrypted requests refused unchecked with `REJ_RESOURCE` for 10 s from its
  first failure (`reason="limited"`, at most 4096 addresses tracked). An
  encrypted request to a stream without one is refused as before
  (`reason="mode"`). A changed passphrase ends the stream's SRT sessions
  (the reattach refusal, and a second View read once a connection has
  subscribed).
- DASH maps stream time to wallclock through the epoch anchors, with one fixed
  `availabilityStartTime` for the life of the stream. A period starts at
  `max(anchor, previous period end)`.
- **Epoch anchors reach outputs through the hub** (M3 design note): the
  Clock's `Epoch` (ID, Start, Wall) is registered on the stream's hub before
  that epoch's first frame is written, and outputs look anchors up by epoch
  ID. DASH uses them as above.

### 3.5 Transcoder

- One subprocess per stream (the transcoding child; a stream with no
  transcoding child and thumbnails on runs one thumbnail-only child instead,
  R-C10a): `cmd/ostranscoder`, cgo, go-astiav, so a libav crash cannot take
  down the server. cgo and libav are needed only by
  `internal/transcode/native` and `cmd/ostranscoder`, behind the build tag
  `libav`; without the tag everything else builds, vets and tests with no
  libav, and `ostranscoder` is a stub that exits 2.
- Frames go in and come out over a Unix socketpair passed as fd 3, as
  length-prefixed protobuf messages (`internal/transcode/wire`, hand-coded with
  `protowire`: no code generation, no gRPC server, no socket path, no TS
  re-mux). Each record is a 4-byte length and one envelope that holds exactly
  one message: Hello, Configure, Frame, Discontinuity, Stats, Error, Stop,
  SetWatermark (host to child) or Shot (child to host). Configure, sent once,
  carries the ladder (each rung with its encoder), the audio encode, the
  watermark and the thumbnail settings; one with no rungs and no audio but a
  thumbnail asks for shots only. SetWatermark replaces or removes the
  watermark of a running child, and Shot carries one thumbnail. Each
  `TrackConfig` travels once, by ID, in the first Frame that uses it, and
  later Frames refer to the ID. `Stats` carries the counters `In`, `Out`,
  `EncodeNanos`, `DroppedTracks`, `Reanchors`, `AudioDropped`, `AudioCorrupt`
  and `VideoCorrupt` (ruling R-T6a), and `EncoderFallbacks`, `Thumbnails` and
  `ThumbnailsFailed`. The wire is version 3 (R-C13; M5b1's R-E12): version
  2 added the watermark and the thumbnails, version 3 a rung's `no_fallback`,
  the watermark's font bytes and an Error's code. Every field added since
  version 1 is absent when empty, so a Configure of x264 rungs with no
  watermark and no thumbnail has version 1's bytes. The host rejects a child
  whose Hello version differs, so server and bundle are deployed together.
- **Time.** The host adds the rendition delay D = 45000 ticks (0.5 s, ruling
  R-M4c) to every frame and anchor of every rendition, copy tracks included,
  so renditions stay aligned with each other. D covers the encoder's reorder
  delay (B-frames up to 3 at 8 fps or more), so encoder DTS is never negative,
  also for sources without B-frames; `New` rejects more than 3 B-frames, and a
  source below about 8 fps should use none. Output PTS are the input frame's
  PTS, carried through the encoder. Output DTS come from the encoder and are
  checked against the same conformance rules. Audio is re-anchored to the
  input's PTS when it jumps forward by more than one frame, and input that
  runs behind the prediction is dropped and counted, never re-anchored
  backwards.
- **IDRs at source keyframes.** Every rung encodes an IDR at exactly the PTS of
  every source keyframe (matched by PTS, since the decoder's key flag misses
  H.264 recovery points), so all rungs and the source segment identically.
  libx264 runs with `scenecut=0:keyint=600:min-keyint=1:rc-lookahead=10:b-pyramid=none`;
  `b-pyramid=none` is ruling R-T7b', whose cause M4c found
  ([notes](superpowers/notes/2026-11-25-r-t7b-root-cause.md)). VLC 3 logs
  "buffer deadlock prevented" at a clock reset at the live edge, never at the
  start of a play, when its re-buffer feeds the video decoder fewer packets
  than its frame-threaded H.264 decoder needs for a second picture: with
  VLC's 6 threads, 8 at reorder depth 1 and 9 at depth 2. Our PCR runs 700 ms
  behind the written DTS (`timeOffset` − `pcrOffset`), so of the 1000 ms
  re-buffered only about 300 ms are video of the new segment: 8 access units
  at 25 fps. It is a limit of VLC 3
  reached by a conformant stream, and the line does not stop playback. With
  the pyramid (depth 2) it was logged in 17 of 46 plays on the tree before
  the setting, and in 0 of 16 without it. Depth 1 fits at 25 fps with no
  frame to spare; a lower frame rate feeds fewer frames, and at 15 fps the
  line follows VLC's one reset in every play (Backlog: low frame rates in
  VLC 3). Every encoded rung's SPS announces a reorder depth of at most 1,
  pinned by a test (R-C11).
- **Rendition epochs.** Rendition epoch numbers never collide. The host maps
  each upstream epoch e to e + offset, and a *bump* opens a new rendition
  epoch numbered (largest issued) + 1 and raises the offset. A respawn and the
  loss of the source subscription (`Lost`) cause bumps. A bump takes effect at
  K: the next source video keyframe, or the next frame when the upstream epoch
  has no live video; for a respawn, the first keyframe after the new child's
  Hello. K must lie above every PTS already sent in the old epoch, otherwise
  the next keyframe that does is K. While a bump is pending, audio is held for
  at most 1 s; at K, held audio below K is dropped and counted, and the rest
  joins the new epoch. Bumps requested while one is pending coalesce, and one
  anchor per rendition epoch is registered on every rendition hub before its
  first frame. The host keeps one source subscription across respawns, and the
  child passes epochs through. Child-bound audio is sent only when the child
  queue has room, otherwise it is dropped and counted (ruling R-T5a).
- **DTS merger.** Each rendition hub is written by a merger that merges the
  child's output with the copied tracks of the same rendition into one
  non-decreasing DTS order, holding up to `MergeHold` (2 s) of stream time for
  a quiet track, so a rendition mixing copied video with encoded audio stays
  aligned.
- **Presentation hub (M4b).** With `Options.Presentation` the transcoder also
  writes the ladder's ABR presentation (§3.4) to one more hub, through its
  own merger, which carries the same PTS and DTS as the rendition hubs
  (ruling R-B1). The router announces a barrier at every source main-video
  keyframe PTS K (+D) before the keyframe goes to the child or the copy
  path; the merger releases every rung's frames before K first, then the
  rungs' IDRs at K in track order, waiting for a late rung 1.5 × the lag
  it measures between the tracks, between `MergeHold` and 4 × `MergeHold`
  (R-B3; §3.4 has the reason and the costs). A new epoch's first frame
  waits, in wall time only, for the rungs announced for it: 1.5 × the
  largest lag recorded in an earlier epoch, within the same bounds, or 4 ×
  `MergeHold` when there is none (the first epoch of a run, or every
  earlier track's lag forgotten). Stale lag is pruned: a track's lag is
  forgotten once, in the latest epoch, the furthest frame has moved more
  than 4 × `MergeHold` of stream time past the track's last push, or,
  when the track last pushed in an older epoch, once the latest epoch has
  run that long; so the previous epoch's lag carries into the new epoch's
  start, and a rung that falls silent stops raising the hold. The
  rendition mergers do not use the barrier and keep the fixed `MergeHold`.
  The hub's `GOPCacheFrames` is 1500 × (renditions + 1), so a late
  subscriber gets every rung's IDR of the cached GOP (rung 0's IDR, where
  the cache starts, comes first), and the merger counts into
  `Stats.PresentationOut` and `Stats.PresentationDropped`, not `FramesOut`
  or `MergeDropped` (R-B7).
  The product names it (M5a's R-D3): a stream with a ladder is served as
  `<name>`, which over HLS (TS and fMP4) and DASH is the presentation and
  over HTTP-TS, RTMP, RTSP, SRT and RTMP push is rendition 0, the first in
  the spec; each rendition is also its own stream `<name>_<label>` on every
  enabled output; the source of a laddered stream is not served to players
  (`copy://<name>` reads it), there is no `<name>_abr`, and `abr` is an
  ordinary label. osdev keeps its development names: the presentation is
  `<name>_abr`, on HLS and DASH only, and there the label `abr` is reserved
  (R-B2).
- **Passthrough** (`name=label:copy`) needs no child: copy tracks go from the
  host's subscription to the rendition's merger directly, and a stream whose
  renditions all copy never starts a transcoding child; with thumbnails on it
  runs a thumbnail-only child.
- **Child supervision.** The host feeds a child that has not said Hello yet
  from a backlog of up to 1500 frames, the hub's GOP cache (ruling R-T5c), so
  joining a live hub with a long GOP costs no epoch; only an overflow bumps.
  `HelloTimeout` (10 s) kills a child that never says Hello. A send to a live
  child that blocks for `InputStallTimeout` (10 s) kills it with the cause
  "input stalled", where progress is the child's own report (`Stats.In`
  rising, or any Frame output), not completed host writes (rulings R-T5d and
  R-T5e). A dead child, and a child that cannot be started (a missing
  binary included, so that a binary installed later is picked up), is
  respawned with backoff (250 ms doubling to 5 s), each failure logged and
  counted as an exit; a version mismatch ends `Run` with an error. `Run`
  returns nil when the source hub closes and `ctx.Err()` when ctx ends.
- **Decoder errors.** Corrupt input frames, audio and video, are skipped and
  counted (`AudioCorrupt`, `VideoCorrupt`); a decoder fails the pipeline only
  after 50 consecutive corrupt frames (ruling R-T4b). Encoder errors stay
  fatal.
- **Only the lowest-numbered video track** is encoded and copied; other video
  tracks are dropped, logged once and counted. Every audio track is encoded
  (AAC, native `aac` encoder) or copied.
- **NVENC (M4c).** The encoder is chosen per rung (R-C1):
  `transcode.Video.Encoder` is `""` or `"x264"` (libx264) or `"nvenc"`
  (`h264_nvenc`), and a ladder may mix them; each rung is its own encoder
  context, and the presentation's barrier already orders rungs with
  different decode delays. Frames stay on the CPU (R-C2): the child decodes
  in software, applies the watermark and scales with swscale as for x264,
  and gives `yuv420p` system-memory frames to `h264_nvenc`, which uploads
  them itself; there is no `hwupload`, cuvid decode or `scale_cuda`. The
  options are fixed (R-C3): `preset` is `Video.Preset`, `""` (→ `p4`) or
  `p1`…`p7`, and `New` rejects an x264 preset name on an nvenc rung;
  `tune=hq`; `rc=vbr` with bitrate, maxrate (0 → bitrate) and bufsize
  2 × maxrate, as x264; `profile=high`; GOP 600, as x264's `keyint=600`;
  `forced-idr=1` with an IDR at each source keyframe PTS, as on x264 rungs;
  `no-scenecut=1`, `rc-lookahead=0`, `strict_gop=1`, `delay=0`, `aud=0`.
  B-frames follow the x264 rungs' rule (`BFrames` 0 means 2, −1 none, at
  most 3, under the same D), and `b_ref_mode=disabled` always, NVENC's
  analogue of `b-pyramid=none` under R-T7b'. A failed NVENC open falls back
  to libx264 for that rung and that build (R-C4): same height, rates and
  B-frames, preset `veryfast`. `Stats.Child.EncoderFallbacks` rises by 1 for
  each rung that fell back, the child logs one warning per build naming
  those rungs, and the next build (a source config change, a discontinuity,
  a respawn) tries NVENC again. The driver's session limit, sessions held by
  another process, a resolution below NVENC's minimum, a card without
  B-frames, a missing driver and a build without the encoder all end in this
  fallback; a rung or a stream is never failed for them, unless the rung
  sets `no_fallback` (M5b1's R-E9, valid only with `encoder: nvenc`). Then a
  failed NVENC open fails the build, and since a build opens every rung or
  none, the whole ladder: the child sends `Error{Rung, Code:
  ErrorEncoderRefused, Fatal: true}` and exits 1, and the host counts
  `Stats.EncoderRefusals` (once per refused build; the metric
  `openstreamer_transcoder_encoder_refusals_total{stream}` and the status's
  `transcoder.encoder_refusals`), ends the exit error with the child's
  message and respawns by its backoff. No software frame is produced for any
  rung of that ladder, whose outputs carry nothing until NVENC opens.
  `ostranscoder -probe nvenc` opens and closes one NVENC encoder and exits 0
  (`nvenc: ok`) or 3 (`nvenc: <error>`).
- **Watermark (M4c).** It is drawn once, on the decoded picture before the
  ladder (R-C5), so every encoded rung carries it, scaled with the picture.
  A copy rung cannot carry it, so `New` and `SetWatermark` reject a
  watermark on a ladder with a copy-video rendition. The spec,
  `picture.Watermark` (R-C6), is `Text` or `Image`, never both. Text is at
  most 256 bytes of valid UTF-8 on one line, with the directives
  `%Y %m %d %H %M %S` and `%%` (any other `%x` is rejected), formatted in
  `TimeZone` (an IANA name, `""` = UTC; both binaries embed `time/tzdata`)
  from the child's wall clock and re-rendered when the formatted string
  changes; it is white with a black border of max(1, size/16) px. An image
  is PNG (alpha kept) or JPEG file bytes, at most 1 MiB and 2048 px per side.
  `Position` is top-left (the zero value), top-right, bottom-left,
  bottom-right or centre, with a margin of 2 % of the picture height;
  `OpacityPct` is 1…100 (0 → 100); `SizePct` is the text's glyph height in %
  of the picture height (0 → 5, 1…50) or the image's width in % of the
  picture width (0 → 15, 1…100), its height following the aspect ratio. Text
  is rendered by libavfilter `drawtext` with the embedded DejaVu Sans
  (R-C7), written to a private temp directory (`ostx-wm-<pid>-<random>`,
  removed when the watermark closes; a child killed or crashed cannot, so
  building a text watermark first removes this user's `ostx-wm-<pid>-*`
  directories whose PID no process has), with `expansion=none` and the
  text read from a `textfile` that the child rewrites atomically (`reload=1`
  when the text has a time directive). Since M5b1 the font may be an
  operator's (R-E8): the spec's `font` names a font asset, for text only; the host
  checks it with `picture.CheckFont` and sends its bytes in the watermark
  (wire field 7), never a path, and the child writes them to `font.ttf` in
  that directory, the path the graph already names. The child sets
  `FONTCONFIG_FILE` to a directory, so drawtext never falls back to a system
  font. A font's bytes are immutable and shared, never copied by
  `cloneWatermark` or the supervisor. Operator text never enters a
  filter-graph string: the graph is built only from numbers and the paths
  the child makes, and a temp path with a character outside
  `[A-Za-z0-9_./-]` is refused. Images come from an asset library, a
  directory (R-C8): an asset name matches
  `^[a-z0-9][a-z0-9_-]{0,63}\.(png|jpg|jpeg)$` and the file is read by
  `picture.LoadAsset` at each build, watermark edit or refresh;
  `transcode.Options` and the wire carry the bytes, so the transcoder never
  sees a path. A file replaced through the asset API is reloaded at once
  (R-E7); one changed by hand only at the stream's next build, watermark
  edit (an edit that changes the watermark) or API replacement. Live update
  (R-C9): `Transcoder.SetWatermark` sends one
  SetWatermark message and the child swaps its filter graph at the next
  decoded picture, with no drain, no IDR and no epoch. The host keeps the
  latest watermark and sends it in the next child's Configure, so a
  respawned child starts with it. A watermark the child cannot build is a
  fatal child error: a stream configured with a watermark never goes out
  without it. `internal/transcode/picture` is pure Go.
- **Thumbnails (M4c).** `picture.Thumbnail{IntervalSec, Height, Quality}`
  (R-C10): 0 means 10 s, 180 px and 80; the interval is 1…3600, the height
  even, 2…720 and capped at the source's, the quality 1…100. A shot is taken
  from the decoded picture before the watermark, scaled by swscale to
  full-range YUV 4:2:0 at the display aspect ratio, and encoded with Go's
  `image/jpeg`. The schedule runs in stream time: a shot is due at the first
  picture, at a new epoch, when PTS ≥ last shot + interval, and when PTS is
  below the last shot's (the stream time went back). Only the
  latest shot is kept, in memory; osdev serves it at
  `GET /live/{stream}/thumbnail.jpg` under the source stream's name. A
  stream still runs one subprocess (R-C10a). Whenever it has a transcoding
  child, that child takes the thumbnails: from every decoded picture when it
  encodes video; when it encodes only audio (copy video), the host also
  sends it the main video track's keyframe whenever a shot is due, and the
  child decodes that keyframe alone (*key-only*). On every key-only path the
  host's `picture.Schedule` is the only schedule and the child shoots every
  keyframe it is sent, so one keyframe per interval crosses the socket and
  the interval is N rounded up to the next keyframe. A full child queue
  skips the keyframe (the next one is tried), never the audio, and a
  keyframe that does not decode alone costs a thumbnail, never the child.
  The child reports such failures in `Stats`, and the host retries by one
  rule: the first failure after a success (or after the child's start)
  resets the schedule, so the next keyframe is tried at once; while failures
  stay consecutive the schedule stands, so a source whose keyframes never
  decode alone costs one attempt per interval. The schedule is also reset
  when the child exits. Only a stream with no transcoding child (no ladder,
  or a ladder that copies everything) gets a child of its own, in
  thumbnail-only mode, run by `transcode.Thumbnailer` on the source hub and
  fed keyframes only; `New` rejects thumbnails on a ladder that needs no
  child. The Thumbnailer supervises its child: a
  child without Hello after `HelloTimeout` (10 s), or silent after Hello
  for `SilenceTimeout` (10 s; it sends `Stats` every second), is killed; a
  child that exits, or cannot be started (a missing binary included), is
  respawned with backoff (250 ms doubling to 5 s), as the Transcoder's is,
  and the schedule is reset; a wire-version mismatch ends `Run` with an
  error. Like `Transcoder.Run`, `Run` returns nil when the source hub closes
  and `ctx.Err()` when ctx ends.
- **Build.** FFmpeg 8.1.3 shared, GPL, comes from a pinned FFmpeg-Builds
  release instead of a compiled builder image (ruling R-M4b): release
  `autobuild-2026-10-31-12-59`, archives
  `ffmpeg-n8.1.3-27-g8dca1586f4-linux64-gpl-shared-8.1.tar.xz` (sha256
  `202fe67679a0860b155817a0907ffcc5c1ea82e186acaa21cb87d307f54fd59a`) and
  `ffmpeg-n8.1.3-27-g8dca1586f4-linuxarm64-gpl-shared-8.1.tar.xz` (sha256
  `9d3161962e57f0f621b87c1fe4287ad14b4fd12c74c243436143319e4e14a0a0`).
  `scripts/ffmpeg-dev.sh` verifies the sha256 before unpacking and checks that
  libavcodec is 62.x. The release ships no libfdk-aac, so audio uses the
  native encoder. `scripts/bundle-ostranscoder.sh` builds `ostranscoder` with
  an `$ORIGIN/lib` rpath into `dist/ostranscoder-<arch>/`, with the libav
  libraries and FFmpeg's license files.

### 3.6 Control plane

- **Stream spec and the config file** (M5a's R-D2, R-D4): a stream is a
  declarative document (`internal/spec`: inputs by priority, each a `url`
  with the optional `program`, `pids`, `headers` and `timeout_sec` of M5d,
  layout, transcode ladder, thumbnail, outputs and pushes), with a structural
  `Validate`, a redacted copy and an `ETag`. All configuration is one YAML
  file (`internal/config`, `-config path`, at most 4 MiB, mode 0600 on
  Unix): `version: 1` and three sections, `server` (listeners, apps, the
  transcoder binary, the assets directory, logging), `users` and `streams`;
  M6.1, M6.3 and M6.4 add `vod`, `webhooks` and `sessions`, each applied
  without a restart. It is decoded strictly (unknown and duplicate keys are errors), anchors,
  aliases and merge keys are refused, and every scalar that resolves as a
  number must be a plain decimal integer, so text that looks like a number
  is quoted. Every API edit writes the whole file atomically: a temp file
  `.<base>.<8 hex digits>.tmp` in the same directory, mode 0600, `fsync`,
  rename, `fsync` of the directory (Unix; `EINVAL` and `ENOTSUP`, from a
  file system that cannot `fsync` a directory, are ignored); a leftover
  temp file is removed at the next start. A whole-config `PUT` writes the
  client's exact bytes; a per-stream edit goes through the YAML node tree,
  which keeps the head comments and re-emits the rest of the layout. A
  hand edit is applied by a reload, on SIGHUP or `POST /api/v1/reload`.
  The server remembers the SHA-256 of the text it last loaded, wrote or
  reloaded: an API write that finds the file different is refused with 409
  until a reload, so neither side overwrites the other. A reload and every
  write are all or nothing on the whole document, with every error
  reported. Only the start is lenient: a stream entry that does not decode,
  fails `Validate` or repeats a name is skipped and reported, and blocks
  later writes and reloads until it is fixed; an error in `version`,
  `server` or `users` stops the start. A change in `server` is not applied
  while running and is reported as `restart_required`.
- **Users** (R-D8, `internal/auth`): HTTP Basic auth against the file's
  `users`, each a name, a role and a password hash. `viewer` reads; `editor`
  also writes, edits the whole config (`GET` and `PUT /api/v1/config`) and
  gets process internals (pprof); since M5c2a nobody is shown a stored
  secret, an editor included (R-T3 of the M5c2a plan). M6.4 adds a third
  role, `token`, outside the viewer < editor order: it may call the mint
  route (`POST /api/v1/streams/{name}/token`) and, since M6b, its own
  `GET /api/v1/me`, and since v2.0.2 the login and logout of R-SI2 (the
  four routes with `api.Route.Token`), and gets 403 everywhere else but
  `/healthz`; and a
  user of any role may carry `streams`, the only streams it may mint for
  (R-SE21). A `token` user is not an editor. A hash is
  `pbkdf2-sha256$600000$<salt>$<key>` (PBKDF2-HMAC-SHA-256, a salt of at
  least 16 bytes, a 32-byte key, unpadded standard base64, in canonical
  form), made by `openstreamer hash-password`; any other iteration count, a
  plaintext, an unknown role, more than 64 users or no editor is refused.
  Unknown names are verified against a dummy hash, successes are remembered
  under a per-process HMAC key, at most 2 verifications run at once, and a
  per-address-and-name limiter blocks after 5 failures for 1 s, doubling up
  to 5 min, and at most 4 verifications in flight per client address
  (M5c1's R-S10); a remembered login touches no limiter state. Writes need
  an `X-Requested-By` header. The API's default listener,
  `server.api.listen`, stays plain and on `127.0.0.1:8081`, apart from the
  media listener, because Basic credentials are only base64 there;
  `server.api.tls_listen` is the network-facing API, opt-in and without a
  default (M5c1's R-S5), so a certificate alone never exposes the control
  plane.
- **Play sessions and tokens** (M6.4's R-SE2 to R-SE21, `internal/token`,
  `internal/sessions`): a token is `<exp>[.<id>].<sig>`, an HMAC-SHA-256
  under `sessions.token_secret` (write-only, applied live) over the action,
  the stream's name, the expiry and the ID, carried as the query `token=`
  on every output. One `sessions.Service` per server is both the gate and
  the tracker: each output asks `Authorize` before it subscribes (RTSP
  through `rtsp.ServerConfig.Authorize` at `DESCRIBE` and the first
  `SETUP`, RTMP through `rtmpsrv.PlayGate`) and holds a `*Session` per
  connection, whose `Add` is two atomics; HTTP-TS gates itself
  (`httpts.HandlerWith`), and HLS and DASH go through `Service.HTTP`,
  which `Server.gated` puts in front of the media mux's other route and
  which infers a session per viewer and rewrites each playlist and
  manifest of a request with a verified token so that every URI carries
  it. The service learns about streams through `Manager.PlayInfo` only. A
  1 s sweep revokes sessions whose token expired or that `play_auth` no
  longer admits; a kick holds the viewer for 60 s. Records live in 64
  in-memory shards, at most 100 000, never persisted; `session.started`
  and `session.ended` are opt-in events. `outputs.play_auth` is an
  `outputs` edit; the `sessions` section never enters `restart_required`.
- **Supervisor** (R-D5, `internal/stream`): one goroutine per enabled
  stream owns all of that stream's state (its hubs, pipeline, transcoder or
  thumbnailer, packagers and pushers) and takes edits from a mailbox, in
  order; readers (the output servers' lookups, the status, the metrics) see
  only an immutable `View` and `Status` behind atomic pointers, so there is
  no cross-stream lock. There is no periodic reconciler: a `Manager` runs a
  supervisor for exactly the enabled specs, judges an edit of the set as a
  whole (`stream.Check`, listen claims, `copy://` cycles) before the file
  is written, and never lets two supervisors of one name overlap. Inside a
  generation the pipeline and the transcoder retry on their own; when a
  long-lived part returns, or building fails, the supervisor rebuilds the
  generation after 1 s, doubling up to 30 s, back to 1 s once a generation
  has lived 60 s. A panic is not recovered.
- **Edits** (R-D6; M5b1's R-E2 and R-E3): `spec.Diff` gives a running stream
  one of three outcomes, with no field-by-field routing (v1's diff routing
  caused most lifecycle and config findings): `outputs` when only the output
  set changed (applied in place), `live` when the inputs, the watermark or
  the audio language changed and maybe the outputs, nothing else (the
  supervisor hands the inputs to `Pipeline.SetSources`, the watermark to
  `Transcoder.SetWatermark` and the language to every running packager's
  `SetAudioLanguage`, and reattaches the outputs; M5b2's R-L5), and
  `rebuild` for anything else (the stream's pipeline is rebuilt).
  `SetSources` is applied between two frames and matches old and new entries
  by the whole input, in order (`ingest.Input.SameSource`: the URL, the
  program, the PIDs and the headers; M5d's R-D13): a kept entry keeps its
  reader, its listen socket and its retry time and is never reopened, a
  removed one is closed, and an added one is opened as `Run` would open an
  input in that position. An entry whose URL stays and whose program, PIDs
  or headers change is one removed and one added; an edit of `timeout_sec`
  alone reopens nothing, keeps a failover search going, and applies from
  that input's next open. `SetInputs(urls)` remains as `SetSources` of bare
  URLs, so on inputs with options it strips them. A kept
  active input stays active at its new index with no epoch change, while a
  removed active input is closed as at a failure, without `EventFailed`, and
  the first frame of the input that takes over is exactly one epoch change,
  counted as one switch. Between the two the hub is silent (a new pull
  input's connect time, up to the 10 s retry interval when only inputs in
  backoff are left), so an operator who wants no gap adds the new input
  first, waits for the fail-back, then removes the old one.
- **Assets** (M5b1's R-E5 to R-E7, `internal/asset`): an asset is a regular
  file directly in `server.assets_dir`, either an image (`.png`, `.jpg`,
  `.jpeg`: at most 1 MiB and 2048 px per side, decoding in full as the
  format its extension names) or a font (`.ttf`, `.otf`: at most 24 MiB,
  passing `picture.CheckFont` and, with a configured transcoder,
  `ostranscoder -probe font`, whose own verdict alone refuses a font); there
  is no metadata file and no subdirectory, so files copied in by hand are
  assets too, and the directory holds at most 256 assets and 512 MiB. A
  write is a temp file, `fsync`, rename and directory `fsync`, and the
  entity tag is the first 16 hex digits of the bytes' SHA-256.
  `GET /api/v1/assets` (viewer) lists them, each with the streams that name
  it; `GET`, `PUT` and `DELETE /api/v1/assets/{name}` read one (viewer),
  create or replace it from a raw `application/octet-stream` body with
  optional `If-Match` or `If-None-Match: *` (editor), and remove it
  (editor). A name outside the rule is 404, content the name does not allow
  422, a body over its kind's limit 413, a full directory 507, a probe that
  could not run 503; at most two uploads are read at once, each under its
  own read deadline of 30 s plus 1 s per 256 KiB of its kind's limit. A
  replacement makes every running stream that names the asset build its
  watermark again (`Manager.RefreshAsset`, through `Supervisor.Refresh`) and
  retries the streams left stopped that name it, and the answer reports
  both; a delete is refused with 409 `asset_in_use` while any stream of the
  config names the asset, and the check and the removal run under the apply
  mutex, while an upload's read, checks and probe run outside it.
- **Failover:** the supervisor switches to the next healthy input by priority.
  The switch is an epoch change and nothing else; the transcoder keeps running.
- **Inputs** (M5d's R-D2 to R-D14): an input is `spec.Input` in a document
  and `ingest.Input` at run time, the URL and its options, from
  `ingest.ParseInput` (through `stream.Check`) to the reader
  (`ingest.OpenInput`, `pipeline.Options.Sources`). `program` and `pids`
  apply to the MPEG-TS inputs (`udp`, `srt`, `http`, `https`, `file`) and
  are refused on the others; the demuxer selects (`pkg/mpegts`'s
  `DemuxOptions.Program` and `PIDs`, reached through `internal/ts` by every
  TS reader): it follows the chosen program's PMT, assembles PES for the
  kept streams only, and fails the input with `*mpegts.ProgramError`,
  which lists the PAT's programs, when every section of the current PAT
  has been seen and none lists the program. An HLS input selects in its
  variant's TS segments only, and fails at the first segment with an
  `EXT-X-MAP` (fMP4), at open or in a later run. `pids` is an allowlist of
  the program's elementary streams; PSI is always read, and a listed PID
  the PMT lacks is counted in the reader's `pids_absent`.
  `headers` (`http` and `https` only) travel in `ingest.Headers`, an opaque
  type whose one field is a func, so no formatting verb, marshaller or log
  handler reaches a value; `headerTransport` adds them per hop, only to a
  request whose host and effective port are the input URL's (or `https` on
  443 for an `http` input on 80; never an `http` request for an `https`
  input). `timeout_sec` is that input's start limit (open to first frame)
  in place of `StartTimeout`'s 10 s, per attempt, and each reader's own
  open budget becomes the larger of its default and it, never smaller;
  input 0's claim on the layout stays 10 s. A reader that keeps frames
  before `Read` returns them (`ingest.Holder`: an RTMP session's first
  second) reports when it took the newest one; the start and stall limits
  count such a frame as one `Read` returned (`Pipeline.held`), so an input
  is not failed for starting, or for a publisher coming back, inside a
  hold, and one that goes quiet inside a hold fails one stall limit after
  its last held frame, before its start limit too: until the start limit,
  a Holder that has returned no frame has its hold looked at every stall
  limit (`Pipeline.lookSooner`).
- **API** (R-D7, `internal/api`): REST under `/api/v1` on `net/http.ServeMux`
  method and wildcard patterns, with no router library; auth, the body
  limits and the request counter are hand-written wrappers. M6b adds
  `server.api.cors` as the wrapper's step 0, and `GET /api/v1/me`,
  `/api/v1/status` and `/api/v1/events` for the console (R-CN5, R-CN10 to
  R-CN12). The config
  editor is `GET` and `PUT /api/v1/config` (YAML, `If-Match` required);
  `PUT` and `DELETE /api/v1/streams/{name}` (JSON) are thin wrappers over
  the same apply path. Since M5c2a every response is redacted for every role
  (R-T6 of the M5c2a plan): a query holding the key `secrets` is 400, and
  `GET /api/v1/config` returns the text masked (`config.Mask`). A write that
  carries the mask keeps the stored secret by R-T4's rule: a masked input or
  push URL is replaced by the stored URL of the same stream whose redacted
  form equals the sent text (several stored values of one form by order of
  occurrence when the counts match), a masked `srt_passphrase` by the stored
  one, a masked header value by the stored input with the same URL that
  holds that name (`spec.KeepHeaders`, M5d's R-D10), and anything else is
  422 with one constant text per field;
  `PUT /api/v1/config` resolves the masks of its stream entries
  (`config.Unmask`) and stores the resolved bytes. A stream's `ETag`, a
  push's ID (tagged over the stream's name and the URL) and the config's
  `ETag` are HMAC-SHA-256 tags under a per-process random key, so a client
  cannot test guesses of a secret against them offline; they change when
  the server restarts. The OpenAPI 3.1
  document is written by hand as JSON, embedded and served at
  `/api/v1/openapi.json`; `TestOpenAPIMatchesRoutes` and
  `TestOpenAPIMatchesSpec` keep it equal to the registered routes and the
  spec's fields.
- **Events and webhooks** (M6.3's R-W2 to R-W18, `internal/events`,
  `internal/webhook`): one bus per server. An event kind is one
  declaration (`events.Declare[T]` in `internal/events/types.go`, data of
  safe field types only); `Kind.Publish` stamps the event (`seq`, ID, time)
  and does a non-blocking send into a channel of 4096 under one short
  mutex, so it never waits on a consumer and is safe on the media path;
  one goroutine encodes each event once and hands it to
  `webhook.Service.Handle`, which filters per target and appends to that
  target's bounded queue (the oldest not in flight dropped on overflow).
  One worker per target delivers: HTTP batches (optionally HMAC-signed,
  no redirect followed) or JSON lines appended through `os.Root` in the
  `webhooks.file_root` the server started with, retried with a backoff of
  1 s to 60 s up to `max_attempts`. The queue and counters belong to the
  target's name, so `Service.Apply` reconfigures live without waiting on
  a worker. The events are published where the facts are learnt:
  `Manager.apply` (`stream.created`, `updated`, `deleted`), `Supervisor.Run`
  (`stream.started`, `stopped`, `failed`), the generation's callbacks
  (`input.*` from the pipeline, `transcoder.*`, `push.*` from
  `rtmppush.Options.OnEvent`), the `Server` (`server.*`, `config.*`,
  `tls.*`) and the test route (`webhook.test`, outside the sequence). The
  streams reach the bus through `stream.Env.Events`. Delivery is at least
  once while the process runs and at most once across a restart; the stop
  gives the targets 2 s.

### 3.7 Libraries

**Rule:** only independent libraries. Nothing that is the core of another
streaming product, so no bluenviron (mediacommon, gortsplib, gohlslib: the
core of MediaMTX) and no lal. Where no independent library exists, v2 builds
its own as a reusable library under `pkg/`, which imports nothing from
`internal/`. External servers (MediaMTX, ffmpeg) are still used as test peers,
never as dependencies.

| Concern | Library |
|---|---|
| H.264, H.265, AAC parsing (SPS, PPS, VPS, ASC, ADTS); fMP4 boxes | `Eyevinn/mp4ff` |
| RTP packets; SDP | `pion/rtp`, `pion/sdp/v3`; used from M2c by `pkg/rtsp` (`pion/rtp` parses and marshals RTP everywhere; its payloaders only in tests and `rtsptest`: the H.264, H.265 and AAC packetisers of the RTSP output are our own in `pkg/rtsp`, M3b2) |
| SRT | `datarhei/gosrt` (approved: a standalone library repository); used from M2a by the SRT caller and listener inputs |
| Transcoding | `asticode/go-astiav` v0.41.0 on FFmpeg 8.1.3 shared (libavcodec 62), from FFmpeg-Builds (§3.5); cgo, behind the build tag `libav` (M4a) |
| Transcoder protocol messages | `google.golang.org/protobuf`, `encoding/protowire` only: no codegen and no protoc (M4a) |
| HTTP | `net/http` (`ServeMux` patterns); no router library (R-D7) |
| Metrics | our own text exposition, `internal/metrics` (R-D9) |
| Config file | `go.yaml.in/yaml/v3` (R-D2) |
| Password hashing | `crypto/pbkdf2`, standard library (R-D8) |
| TLS | `crypto/tls`, standard library (R-S2) |
| SRTP | our own `pkg/srtp`, on the standard library only (`crypto/aes`, `crypto/cipher`, `crypto/hmac`, `crypto/sha1`); pion/srtp is not approved (R-P2 of the M5c2b plan) |

Our own libraries:

| Package | Contents | Milestone |
|---|---|---|
| `pkg/mpegts` | 33-bit timestamp unwrapping and ADTS parsing (M1); TS packet reader that resynchronises after loss or garbage, PAT/PMT with CRC and versions, PES assembly, and a TS writer (M3a); the selection of one program and an allowlist of its elementary streams (`DemuxOptions.Program` and `PIDs`, `ProgramError`, `AbsentPIDs`; M5d). It replaces go-astits, whose behaviour on lossy and non-seekable input needed a workaround per case | M1, M3a, M5d |
| `pkg/unwrap` | Timestamp unwrapping for any bit width: 32-bit RTMP milliseconds, 32-bit RTP | M2 (delivered in M2b) |
| `pkg/h26x` | Bounded bit reader and our own H.264/H.265 parameter-set and slice-header parsing (it does not use `mp4ff` for them); picture order counts; DTS from PTS and the reorder depth, for RTP sources, which carry PTS only (POC times the reordered access units packed in one PES in the TS demuxer) | M2 (delivered in M2c) |
| `pkg/rtmp` | Handshake, chunk stream, client and server sessions, FLV tags, enhanced RTMP | M2 (ingest, delivered in M2b), M3 (play, push) |
| `pkg/rtsp` | RTSP client and server, TCP interleaved and UDP, Basic and Digest authentication, RTCP (sender reports, BYE), SDP, our own H.264, H.265 and RFC 3640 AAC packetisers, SRTP with SDES keys on `pkg/srtp` (server on RTSPS, client on any SDP with a key), and `rtsptest`, a scripted server for tests | M2 (client, delivered in M2c), M3 (server, delivered in M3b2), M5c2b (SRTP) |
| `pkg/srtp` | SRTP and SRTCP (RFC 3711) under `AES_CM_128_HMAC_SHA1_80`: the key derivation, index estimation and replay window, and RFC 4568's `a=crypto` text; on the standard library only, with no import of `pkg/rtsp` | M5c2b |
| `pkg/hls` | Media and multivariant playlist parsing and writing | M3 (first), used by M2's HLS pull |
| `pkg/dash` | MPD writing (live, multi-period, SegmentTimeline) and parsing for `osconform` | M3 |

Container conformance checks read output with ffprobe as the independent
oracle, plus our own playlist parser for HLS and DASH timing, so that a writer
is never checked only by the library that wrote it.

Dropped from v1: `bluenviron/*`, `q191201771/lal`, `yapingcat/gomedia`,
`samber/do` (plain constructors in `main`), and the in-house `tsdemux` and
`tsmux`.

## 4. Codebase layout

```
cmd/openstreamer/      server
cmd/ostranscoder/      transcoder subprocess (cgo, tag libav)
cmd/osconform/         conformance CLI: reads an output URL and runs the checks
cmd/osconsolesync/     pins a console release into internal/console (M6b)
internal/media/        Frame, TrackConfig, codecs, timebase
internal/clock/        Clock
internal/hub/          Hub and subscribers
internal/ts/           the only MPEG-TS demuxer and muxer, on pkg/mpegts
internal/e2e/          end-to-end tests across packages (tests only)
internal/conform/      property checks and container readers for tests and the CLI
internal/ingest/...    readers, one package per protocol
internal/rtmpsrv/      the RTMP listener shared by publish inputs and play outputs
internal/redact/       credential and stream-key redaction for URLs and errors
internal/segment/      segmenter
internal/mux/...       fMP4 writer on mp4ff; internal/mux/flv: hub frames to RTMP messages;
                       internal/mux/rtp: hub frames to RTP packets and sender reports
internal/output/...    one package per output protocol (rtmpplay: RTMP players;
                       rtmppush: RTMP push-out; rtspplay: RTSP players;
                       srtout: SRT receivers; tsstream: the MPEG-TS streaming
                       loop shared by httpts and srtout)
internal/transcode/    host side of the transcoder: supervisor, epoch map, DTS merger
  wire/                length-prefixed protobuf protocol, shared with the child
  native/              the libav pipeline (cgo, tag libav): decode once, encode N rungs
  transcodetest/       fake child and fixtures for host tests
internal/spec/         the stream document: validation, redaction, ETag, Diff
internal/config/       the one YAML config file: parse, node edits, atomic writes
internal/auth/         users, PBKDF2 password hashes, the failed-login limiter
internal/asset/        the asset directory: images and fonts, checks, quota, atomic writes
internal/stream/       supervisor and manager
internal/api/          REST API and its OpenAPI document
internal/console/      the embedded console: its pinned site, lock and handler (M6b)
internal/eventfeed/    the live event feed behind GET /api/v1/events (M6b)
internal/server/       the openstreamer process: listeners, wiring, the apply path
internal/metrics/      Prometheus text exposition
internal/logging/      slog with a scrubbing handler
internal/cliflag/      the tools' flag parsing: messages name our flags, never what was typed
pkg/...                our own reusable libraries (§3.7); no imports from internal/
scripts/               FFmpeg-Builds fetch, transcoder bundle, CI-peer test runner
testdata/fixtures/     generated clips and the script that makes them
```

## 5. Milestones

Every milestone ends with green tests in CI. Conformance checks are written
before the code they check. When the host's Go is newer than `go.mod`'s,
run `make test-pinned` (`make test` under `go.mod`'s Go, which CI installs)
before pushing: M5c1's `TestHTTPTSOverTLS` passed on the host's Go 1.27 and
failed every run on 1.26.11. A fuzz run on the development host needs
`-fuzzminimizetime 100x` (M6.2's Task 5, on Go 1.27.2 and 1.26.11 alike):
without it `go test -fuzz` spends its whole time minimizing inputs (20
execs in 60 s for `FuzzRecover`), and with it the same fuzzers run at
thousands of execs a second.

| | Milestone | Depends on | Exit criteria |
|---|---|---|---|
| M1 | Media core: Frame, TS demuxer, Clock, hub, frame checks, fixtures | – | Every fixture goes demux → Clock → hub with no check violation, including the PTS-wrap and looped-source fixtures |
| M2 (done) | Ingest: `pkg/h26x`, `pkg/rtmp` server and client, `pkg/rtsp` client; every input protocol to Frames; input failover; H.264 open GOP in the TS demuxer | M1 | Our RTMP and RTSP libraries interoperate with ffmpeg and MediaMTX as peers; each input, fed by MediaMTX or ffmpeg in tests, produces violation-free frames; failover produces exactly one epoch change; a PMT change remaps the demuxer's tracks as one epoch change; an H.264 open-GOP broadcast feed starts video at its first recovery point |
| M3 (done) | Outputs: `pkg/hls`, `pkg/dash`, segmenter, muxers, `pkg/rtsp` server, RTMP play and push, every output protocol, `osconform` | M1 (M2's `pkg/rtmp` and `pkg/rtsp` for the RTMP and RTSP outputs) | ffmpeg and VLC-class clients play every output, and MediaMTX pulls every output it can take as a source (DASH and HTTP-TS are not MediaMTX sources; see Out of M3b3); for every output, `osconform` passes the steady-state, epoch-change, slow-consumer and B-frame scenarios, and ffprobe reads it. Proved by `TestOutputsMatrix` (every output under the four scenarios), `TestVLCClass` and `TestGStreamerClass` (VLC-class clients), `TestOutputsMediaMTXPull`, `TestSRTOutputFFmpeg`, `TestHLSFFmpegAcrossGap` and `TestHLSAlignment`, with the M3a, M3b1 and M3b2 scenarios for the cells they cover |
| M4a ([plan](superpowers/plans/2026-11-24-m4a-transcoder-core.md), done) | Transcoder core: the segmenter fix that cuts audio at the video keyframe's PTS, `internal/transcode` (host, wire protocol, native libav pipeline, `cmd/ostranscoder`), a software H.264 ladder with AAC re-encode or copy, per-track passthrough, respawn, CI on Linux amd64 and arm64. Each rendition is served as its own stream, `<name>_<label>` | M1, M3 | A 3-rung software ladder plus a copied rendition passes M3's scenarios per rendition; the rungs' keyframes and segments align with the source's; a killed subprocess comes back as exactly one new epoch per rendition; the same on arm64 in CI. Proved by `TestTranscodeMatrix` (every rendition under steady-state, epoch-change, slow-consumer, no-B-frames and B-frames, plus SRT and RTSP on `t180`), `TestTranscodeKeyframesAligned`, `TestTranscodeRespawn`, `TestTranscodeVLC`, `TestSupervisorRealChild`, the native and supervisor suites (`internal/transcode/...`), and the `transcode-e2e-arm64` CI job |
| M4b ([plan](superpowers/plans/2026-11-25-m4b-abr-outputs.md), done) | ABR outputs: the transcoder's presentation hub with its keyframe barrier, the segmenter's `AlignVideo` (a rung that misses a segment start lists a gap), the packager's ABR mode (HLS TS variants under a multivariant playlist, the HLS fMP4 master, DASH Representations in one video set), `osconform`'s ABR rules (variants aligned, BANDWIDTH honest), osdev's `<name>_abr` | M4a | A ladder is served as one ABR presentation that passes M3's scenarios. Proved by `TestABRMatrix` (steady-state, epoch-change, slow-consumer, no-B-frames, B-frames, and 15 fps and 10 fps sources, whose encoders trail by 2 s and 3 s of stream time, each read back over HLS TS, HLS fMP4 and DASH with the ABR rules, every frame once, discontinuities at the same media sequence number in every playlist), `TestABRSwitchTS` (segments from alternating TS variants decode as one stream), `TestABRRespawn` (the clip fed twice; a killed child is exactly one new epoch, at one media sequence number in every variant, opened by rung 0's IDR), `TestABRRungGap` (a rung whose IDR a loss swallowed lists a gap, end to end), `TestABRPlayers` (ffprobe, VLC and GStreamer; GStreamer DASH on 1.28 only, ruling R-B9), the segmenter, transcoder, packager, conform and osdev suites, and the `transcode-e2e-arm64` CI job (`TestABRMatrix`, `TestABRRespawn`, `TestABRSwitchTS`, `TestABRRungGap`) |
| M4c ([plan](superpowers/plans/2026-11-25-m4c-picture-features.md), done) | Picture features: NVENC rungs (`h264_nvenc`, chosen per rung, with a per-rung fallback to libx264), the watermark (text with time directives, or an image from the asset library) drawn before the ladder and updated live, thumbnails from the decoder for transcoded, copy-video and passthrough streams, wire version 2, osdev's `-watermark`, `-thumbnail` and `/live/<name>/thumbnail.jpg`, and the root cause of R-T7b' | M4a | On the GPU host (this machine, a GTX 1650): the same ladder with 3 NVENC rungs, run by a make target and recorded in the PR. The watermark appears on every rung; thumbnails refresh at the configured interval on transcoded and passthrough streams. Proved by `TestNVENCMatrix`, `TestNVENCProbe` and `TestNVENCSessions` (run by `make test-nvenc`, evidence below), `TestWatermarkEveryRung`, `TestWatermarkABR`, `TestThumbnailsTranscoded`, `TestThumbnailsPassthrough` and `TestThumbnailsCopyVideo`, with `TestWatermarkLiveUpdate`, `TestWatermarkRespawn`, `TestPictureFrozen` (no watermark, no thumbnails and x264 rungs give M4b's output), the picture, native, transcode and osdev suites, and the `transcode-e2e-arm64` CI job |
| M5a ([plan](superpowers/plans/2026-11-26-m5a-control-plane-core.md), done) | Control-plane core: the stream document (`internal/spec`), one YAML config file for server settings, users and streams (`internal/config`) with atomic rewrites and reload on SIGHUP, the per-stream supervisor with in-place output edits, the manager, the REST API with Basic auth and two roles (`internal/auth`), its whole-config editor and its OpenAPI document, Prometheus metrics (with `EncoderFallbacks`), redacted JSON logs, `cmd/openstreamer` and its config, and the product names of a ladder (R-D3) | M2, M3, M4 | A spec created over the API serves every output; editing outputs does not interrupt other outputs; a restart restores every stream. Proved by `TestAPIEveryOutput`, `TestAPIEditOutputs` (each output switched off and on while a reader of every other output must hold every hub frame once), `TestAPIConfigPut` (the same through the whole-config editor, comments kept), `TestAPIReload`, `TestAPIHandEditThenWrite`, `TestAPIRebuildIsTheOtherRoute`, `TestAPIRestartRestores`, `TestAPILadder`, `TestAPIPeers`, `TestAPINoSecretsLeak` and `TestAPIRoles`, with the spec, config, auth, stream, api, metrics, logging and server suites |
| M5b1 ([plan](superpowers/plans/2026-11-26-m5b1-live-edits-assets.md), done) | Live edits and assets: a running pipeline's inputs edited in place, the live watermark edit, the asset API (upload, listing, replacement; R-C8) with operator fonts (R-C7), `no_fallback` on an NVENC rung (wire version 3), and M5a's three carry items (`TestManagerConcurrentReplaces` on held sockets, error lists capped, the listener notes in the README) | M5a | Replacing a running stream's inputs is exactly one epoch change and ends no output session; an uploaded image and font appear on every rung; a strict NVENC rung fails instead of falling back and is counted. Proved by `TestLiveEditInputs`, `TestLiveEditInputsLadder`, `TestLiveEditAssets` and `TestLiveEditNoFallback`, with the pipeline, spec, asset, transcode, native, stream, api and server suites |
| M5b2 ([plan](superpowers/plans/2026-11-26-m5b2-audio-language.md), done) | Audio language: the spec field, the HLS masters' `LANGUAGE`, the MPD's `lang` | M5a | `osconform` reads the languages. Proved by `TestAudioLanguage`, `TestAudioLanguageLadder` and `TestAudioLanguagePlayers`, with the media, hls, dash, ingest, spec, live, stream and conform suites |
| Multi-audio | Several audio tracks chosen and labelled by language, languages from the source, the TS language descriptor, M4b's multi-audio minors | M5b2 | Not yet planned |
| M5c1 ([plan](superpowers/plans/2026-11-26-m5c1-tls.md), done) | TLS: one certificate in the config file, reloaded without a restart; HTTPS for the API and the media listener; RTMPS listen, pull and push; RTSPS listen (interleaved) and pull | M5a | ffmpeg publishes over RTMPS and plays over RTMPS, RTSPS and HTTPS (HLS, DASH, HTTP-TS) against our server; our server pulls from and pushes to a peer over RTMPS and pulls RTSPS (R-S1). Proved by `TestTLSFFmpeg`, `TestTLSPullPush`, `TestTLSRotate`, `TestTLSAPI`, `TestTLSPlayers` and `TestTLSNoSecretsLeak`, with the certs, config, redact, rtmp, rtsp, rtmpsrv, rtmppush, ingest, stream, server and auth suites |
| M5c2a ([plan](superpowers/plans/2026-11-27-m5c2-secrets-srtp.md), done) | Secrets: credentials in URL paths, queries and stream IDs redacted; secrets write-only over the API (every response masked, the mask keeps the stored secret, the config editor included); SRT output encryption with a per-stream passphrase | M5c1 | ffmpeg 6.1 and 8 and our own client play an SRT output that requires a passphrase, and a caller without it or with a wrong one is refused; no secret, the credentials embedded in a URL path or query and the write-only field included, appears in any response to any role, in a log or in a metric; an editor's read, change and write of a stream and of the whole config keeps every stored secret without ever being shown one (R-T1). Proved by `TestSRTOutputPassphraseFFmpeg`, `TestSecretsWriteOnly`, `TestSecretsNoLeak` and `TestSRTOutputPassphrasePlayers`, with the redact, logging, spec, config, srtout, conform, stream, api and server suites |
| M5c2b ([plan](superpowers/plans/2026-11-27-m5c2b-srtp.md), done) | SRTP for RTSP: `pkg/srtp`; `RTP/SAVP` with SDES keys inside RTSPS for the server (opt-in, `server.rtsp.srtp`); the pull client decrypts an SDP with an SDES key, and pulls `rtsps://` over UDP with one | M5c1 | With `server.rtsp.srtp` on, ffmpeg 6.1 and 8 play `rtsps://` with SRTP over the interleaved channel against our server (ffmpeg never uses UDP for `rtsps://`), our client pulls the same stream over `rtsps://` interleaved and over UDP and its HLS passes `conform`, every existing test passes with it off, a packet under a wrong key, tampered or replayed is dropped and counted on both sides, and no key appears in a log, a metric, an error, a status or a response (R-P1). Proved by `TestSRTPFFmpeg`, `TestSRTPPull` and `TestSRTPNoKeysLeak`, with the srtp, rtsp, ingest, stream, config, server, redact, pipeline and hub suites |
| M5d ([plan](superpowers/plans/2026-11-29-m5d-input-options.md), done) | Input options, as in v1: `program` (one program of a multi-program TS, selected in `pkg/mpegts.Demux` for every TS input: UDP, SRT, HTTP-TS, HLS with TS segments and file, where v1 had UDP only; nothing rewrites a PAT, since every output writes its own: R-D4), `pids` (an allowlist of the selected program's elementary streams), `headers` (HTTP request headers of HLS and HTTP-TS inputs, sent to the input URL's host and port only; their values are write-only secrets, masked as in M5c2a and resolved only against the stored input with the same URL), `timeout_sec` (per input: the start limit, 1 to 300 s in place of 10 s, and a floor under the readers' own budgets). v1's `params` is not brought back: a query secret goes in the URL, which M5c2a already masks | M5a, M5c2a | A two-program TS from ffmpeg 6.1 and 8 and the committed fixture yields the chosen program only, every frame once, over UDP, SRT, HTTP-TS, HLS with TS segments and file, and `pids` keeps only the listed streams of it; an HLS and an HTTP-TS pull whose origin requires an `Authorization` header play, and the header's value appears in no response to any role, config text, log line, metric, status or error, the mask written back keeps it, the mask with another URL is refused, and it never reaches another host; `timeout_sec: 1` fails a silent origin within 2 s (`TestInputOptionsTimeout`: within 3 s of creation, start-up included); an edit of any of the four fields is `live`; with none set every earlier test passes unchanged (R-D1). Proved by `TestInputOptionsProgram`, `TestInputOptionsPIDs`, `TestInputOptionsFFmpeg`, `TestInputOptionsHeaders`, `TestInputOptionsWriteOnly`, `TestInputOptionsNoHeaderLeak`, `TestInputOptionsTimeout` and `TestInputOptionsFrozen`, with the mpegts, ts, spec, ingest, pipeline, config, stream and api suites |
| M6 (done) | DVR and timeshift ([plan](superpowers/plans/2026-11-29-m6-2-dvr.md), done in M6.2: a stream with `dvr.retention_hours` records its live CMAF output under `dvr.dir`, keeps it for that many hours (and under an optional size cap) by the limits it was recorded under, and plays it back on the media listener under `/dvr/<stream>/` over HLS fMP4 and DASH, delayed, as a rolling window up to 2 h and as closed ranges up to 6 h, across failover, ladders, rebuilds and restarts; the API reports the recorded ranges and the gaps between them), a VOD library ([plan](superpowers/plans/2026-11-29-m6-1-vod.md), done in M6.1) as in v1 (named mounts of host directories in the config file; the API lists, uploads, deletes and serves their files raw; an input written `<vod_name>://<path in the VOD>` (e.g. `movies://clips/a.mp4`, where `net/url` reads `clips` as the host: the path in the VOD is host and path joined) that cannot escape its mount, which becomes the only file input: the bare path and `file://` forms accepted today are refused, with an error that names the VOD mounts; a VOD name may not be an input scheme (`rtmp`, `rtmps`, `rtsp`, `rtsps`, `srt`, `udp`, `http`, `https`, `copy`, `file`, …), so the two never read alike; a VOD input always loops and has no option for it (no `loop` query, no field), as decided with the user on 2026-11-27; MP4, MOV and M4V read with mp4ff as well as TS, always looped), auto-publish by template over RTMP/RTMPS, SRT (a shared SRT ingest listener routed by stream ID, e.g. `publish:<path>`) and RTSP (ANNOUNCE/RECORD on the RTSP server, which today only plays), templates ([plan](superpowers/plans/2026-12-01-m6-5-templates-autopublish.md), done in M6.5: a stream names a template and inherits every unit it does not write (X13); a publisher to `<prefix>/<name>` over RTMP, RTMPS, SRT, RTSP or RTSPS makes a runtime stream named by the whole path, which lives in memory and ends 30 s after its publisher left; a stream's `publish://` input reads the publisher of its name; publish tokens and publish sessions on M6.4's service), play sessions and tokens ([plan](superpowers/plans/2026-11-29-m6-4-sessions.md), done in M6.4: every viewer of every output a session record the API lists and kicks, counts per stream and output, a signed, expiring play token per stream on every output, and a `token` role that only mints), webhooks ([plan](superpowers/plans/2026-11-29-m6-3-webhooks.md), done: HTTP, and local file as in v1: each event appended as one JSON line to an absolute path inside a configured root directory) | M5a | Feature tests; DVR playback passes `osconform` (M6.2: rolling, delayed and range playback, across a failover, a ladder, a rebuild and a restart, `TestDVR*`); webhooks: every declared event reaches an HTTP and a file target as version-1 JSON, while a receiver that holds every request keeps no API call or playlist waiting at all and adds at most 2 s to the stop, nothing secret appears outside the config text, and a file target never writes outside the root the server started with; sessions: a player of each output is listed within 2 s, a kick ends it on every output, and a stream with `play_auth` refuses every bad token and plays a good one on every output, with no token text in any log, metric or response but the mint's (M6.4's R-SE1); templates and auto-publish: R-TP1's ten points, every off value of X13 round-trips, every protocol publishes to a prefix and plays back within 10 s, refusals leave no trace, a rebuild keeps the publishers connected (M6.5) |
| M6b ([plan](superpowers/plans/2026-12-07-m6b-console.md), done) | Console: a web UI for v2, written from scratch against the v2 API in `open-streamer-console` (branch `v2`; not a port of v1's console), whose pinned release is committed under `internal/console/site/` and embedded in `openstreamer` with `go:embed`, served at `/console/` on the API listener (no nginx, no separate container); `osconsole`, its standalone server; `server.api.cors`; `GET /api/v1/me`, `/api/v1/status` and the `/api/v1/events` feed (`internal/eventfeed`) | M5a, M6 | R-CN1's ten points: an editor does every job from the console alone, a viewer only reads and a `token` user only mints; `osconsole` works against a server whose CORS lists it; the slate shows the server and the user; no secret in the browser's storage, the page URL, our console messages, the DOM after a mint, a `<video src>`, or a server log, metric, error, status or event; `xxxxx` written back keeps every secret; `go build ./cmd/openstreamer` with no Node; axe and the keyboard on every page; both smoke suites green; with `server.api.cors` absent every API response is as before. Proved by the console's e2e suite and `TestConsoleSmoke` with the console, eventfeed, api, config, server and osconsolesync suites; see "M6b, the console" below |
| M6r ([plan](superpowers/plans/2026-12-08-m6r-release-flow.md), done) | The release flow of both repos: a pull request from `main` into a protected `release` branch, merged with the Merge button, makes CI cut a GitHub pre-release of the version in the tree (the server's new `VERSION` file, the console's `package.json`), tagged on that merge commit, with every platform's archive and `SHA256SUMS`; the user promotes it in the Releases page. Every guard is a POSIX `sh` script under `scripts/release/` (`plan.sh`, `publish.sh` and their helpers byte-identical in the two repos), with tests that publish nothing; the server's tests run in `internal/release` | M6b | R-RL1's five points: the console's `release` branch protected by its ruleset; a merge into it publishes a pre-release with its assets and `SHA256SUMS`, and nothing when a guard refuses; the console's `v2.0.0` cut by the flow and promoted, its sha256 pinned in `console.lock`, immutable releases on in the console; the server's flow merged into `rebuild` with green CI (`VERSION`, the scripts and their tests, the three workflows, `vet`'s compile of every platform); every guard tested without publishing, and each README says how to release. The server's own first release follows PR #53's merge of v2 into `main`, after M6r and M6c and before M7: Tasks 16 and 17 cut its `v2.0.0` pre-release, which M7 soaks, and Task 18 promotes it (the user's decision of 2026-12-13) |
| M6t ([plan](superpowers/plans/2026-12-07-m6t-e2e-refactor.md), done) | End-to-end test refactor: `internal/e2e` regrouped by feature and protocol (HLS, DASH, RTMP, RTSP, SRT, UDP/TS, transcode, DVR, VOD, templates and autopublish, peers) instead of one file per plan part (`m1_test.go` … `m64_test.go`); shared helpers in named files; Test and helper names lose their milestone prefixes | M6b | Every assertion kept (the set of checks before and after is listed and compared), coverage of `internal/e2e` not lower, CI time not higher; opt-in gates (NVENC, MediaMTX, peer versions) keep their env vars; from now on new e2e files are named by feature (M6.5 Task 15 already is). Proved by `e2etool audit` (`tools/e2etool` at commit 69381be, removed after the proof: at ba6b081 every unit token-identical to the base, the inventory of 180 Tests (`TestMain` and one benchmark included), 220 subtests and 17435 assertion calls identical; the final review's fixes then renamed one helper type, moved three helpers, merged two pairs of identical helpers and relabelled two failure messages (b5dc585, f1fdcd4, 04c42b7), which the same audit reports as those 21 differences only, with 17433 assertion calls: the two `require.NoError` of the merged `clockStepsData`), the coverage of the packages e2e exercises (no stable block lost; 73.5 % in both base runs → 73.5 % and 73.6 % in the two head runs), the e2e package's time (688.6 s and 700.3 s → 702.7 s and 703.0 s, within 1.10 × the larger base), and `TestNamingNoMilestoneIdentifiers`, `TestNamingRefsExist` and `TestNamingFiles`. The first head run failed `TestAutopublishProtocols` and `TestTranscodeMatrix/t120/slow-consumer`, which passed alone and in the second head run; `TestAutopublishProtocols` is a flake of the base (2 of 8 runs failed at the base in the final review; in the backlog) |
| M6c ([plan](superpowers/plans/2026-12-07-m6c-docs.md), done) | Documentation: one documentation site for every audience, written in English as Markdown in `docs/` and built to static pages, embedded in `openstreamer` and served at `/docs` beside the console (the docs of the running version, readable offline), and published to GitHub Pages for people who have not installed it. Sections: for users (getting started, playing a stream, the outputs and their URLs), for admins/operators (install, the config file key by key, TLS, secrets, users and roles, metrics and logs, upgrades, troubleshooting), for developers (architecture, the invariants, a guide to each module and package, the API with its OpenAPI document, the transcoder wire protocol, testing and CI, contributing). Structured the way well-known product docs are (Kubernetes, Docker): the Diátaxis split into Tutorials, How-to guides, Reference and Concepts (Kubernetes' Concepts / Tasks / Tutorials / Reference); a Getting started path that ends with a stream playing; task pages that each solve one job with copy-pasteable steps and an expected result; reference pages generated or checked against the code (config keys, CLI flags, API routes, metrics); release notes and an upgrade guide per version; site search, a version selector, "edit this page" links, and a written style guide (second person, present tense, one idea per sentence, every example runnable). Their structure and conventions are followed, never their text | M6b, M6t | Every config key, API route, metric, event, input scheme and query option, output, CLI flag and subcommand, and package is documented and checked against the code by a test that compares two sets, so a missing or a stale entry fails CI; the site builds with no network; `openstreamer` serves it at `/docs/` on its API listeners (no login, no version string, `server.api.docs: false` turns it off), and `docs.yml` publishes the same pages to GitHub Pages for `dev` and for every promoted release, from `promoted.yml`'s job `docs`, while F12 refuses a release without its notes page; `make build` needs Go alone. Proved by the tests of package `docs` (`TestConfigKeysDocumented`, `TestEveryRouteDocumented`, `TestAPIReferenceUpToDate`, `TestMetricsDocumented`, `TestEventsDocumented`, `TestInputSchemesDocumented`, `TestInputQueryOptionsDocumented`, `TestOutputsDocumented`, `TestFlagsDocumented`, `TestSubcommandsDocumented`, `TestEveryPackageListed`, `TestConfigExamplesValid`, the lint of `lint_test.go`, `TestDocsWorkflow`, `TestPromotedRunsDocs`, `TestReleasePages`, `TestReleaseChecksNeedNotes` and `TestNoStubs`), of `internal/docsite` (`TestBuildTheDocs`, `TestBuildNoRemoteResources`, `TestBuildModesSameContent`, `TestBuildVersionMenu`, `TestHandlerServed`, `TestSiteJSSafe`), of `pkg/markdown` (`TestRawHTMLEscaped`, `TestUnsupported`, `TestRenderLinear`), `internal/server`'s `TestServerDocs*` and `TestAPIHandlerNoBypass`, `internal/transcode/wire`'s `TestWireDocMatches`, M6r's retargeted `internal/release` tests and `plan.test.sh`'s rows `no-notes`, `pr-no-notes` and `rehearse-no-notes`, CI's `docs-offline` and `build-no-node` jobs, and a check of both modes in a headless browser (Task 22 Step 4); see "M6c, the documentation site" below |
| M7 ([plan](superpowers/plans/2026-12-14-m7-soak-cutover.md), in progress) | Cutover | M1–M6c, M6r | A soak plan and tooling written for v2 in M7 (the v1 plan and `bench/soak` were removed on 2026-11-27, with v1 itself) run the server's `v2.0.0` pre-release, cut by the release flow once PR #53 has merged v2 into `main` (M6r plan, Tasks 16 and 17), for 7 days with no S1 or S2 finding; then it is promoted (M6r plan, Task 18). Since M7 resumed on 2026-12-22, the build it soaks is `v2.0.1` |

### Console (M6b)

Added on 2026-11-27 at the user's request. v1's console
(`ntt0601zcoder/open-streamer-console`: React 19, Vite, Radix, TanStack
Query, about 20k lines) speaks v1's API, which v2 replaces (`/api/v1/*`,
Basic auth with viewer and editor roles, write-only secrets, the whole-config
editor). Decided with the user:

- **Written from scratch** against the v2 API and its OpenAPI document. v1's
  console is a reference for what operators use, not code to port.
- **Embedded in the server binary** (`go:embed`) and served by `openstreamer`
  on its own listener, so a deployment stays one binary.
- **Before M7**, so the cutover soak runs v2 with its console.

Left to M6b's plan: the listener and path it is served on (the API listener,
same origin, is the natural choice); how the embedded build is produced so
that a pure-Go `make build` still works (a committed build, or a placeholder
page when the UI was not built); the frontend stack and its dependency rules
(players such as hls.js and dash.js are allowed; the independent-libraries
rule of §2 is about the media server's Go code); CI (Node version, lint,
typecheck, unit tests, a browser smoke test against a real server); and the
console's own auth flow on Basic auth. The console's design work loads the UI/UX design skills available to the
implementer (`frontend-design` and any others installed), at the user's request.

Planned and done in M6b: see "M6b, the console" below, after M6.5.

M3 starts after M1, in parallel with M2, with `pkg/hls` (parser and writer,
which both `osconform` and M2's HLS pull need) and `pkg/dash`, then the
outputs that need no other protocol library of ours (segmenter, HLS, DASH,
HTTP-TS, SRT). M2's HLS pull input comes after `pkg/hls`. M3's RTMP and RTSP
outputs follow M2's `pkg/rtmp` and `pkg/rtsp`.

M3 runs in two parts: M3a ([plan](superpowers/plans/2026-11-11-m3a-hls-dash.md),
done) serves HLS, DASH and HTTP-TS; M3b (RTMP play and push, RTSP server, SRT
output) follows M2b and M2c. M3b is split in three parts:

| Part | Contents |
|---|---|
| M3b1 ([plan](superpowers/plans/2026-11-17-m3b1-rtmp-out.md), done) | `pkg/rtmp` server play and client publish, an RTMP listener shared by publish inputs and play outputs (players address a stream by its name, never by a publish key), the FLV muxer, RTMP play and RTMP push-out outputs, `osconform` for `rtmp://`, M2b's items carried to M3b |
| M3b2 ([plan](superpowers/plans/2026-11-22-m3b2-rtsp-out.md), done) | `pkg/rtsp` server (TCP interleaved and UDP), our own RTP packetisers with parameter sets before keyframes, RTCP sender reports, the RTP muxer, the RTSP play output, `osconform` for `rtsp://` |
| M3b3 ([plan](superpowers/plans/2026-11-23-m3b3-srt-out-m3-done.md), done) | The shared TS streaming loop with resync after loss, the SRT output, per-segment HLS entries with `EXT-X-GAP` placeholders for the R4/R9 rendition alignment, `osconform` for `srt://`, the VLC-class client check and the M3 row's remaining scenarios for every output; M3 done |

M3b1's exit criteria are the M3 row's, for RTMP (VLC-class clients are
checked in M3b3 for every output): ffmpeg/ffprobe and MediaMTX (as a puller)
play our RTMP output for H.264+AAC and H.265+AAC; our push-out is accepted by
ffmpeg's RTMP listener and by MediaMTX; for the RTMP play output and the
push-out, `osconform`/`ReadRTMP` passes the steady-state, epoch-change,
slow-consumer and B-frame scenarios and ffprobe reads it; publishers and
players share one port without exposing publish keys. The scenarios of
`rtmp_output_test.go` in `internal/e2e` prove them, with `TestServerPlayFFmpeg`
and `TestPublishFFmpegListener`/`TestPublishMediaMTX` (`pkg/rtmp`) and
`TestPushFFmpegListener` (`internal/output/rtmppush`) for the exchanges with
each peer. `ReadRTMP` reads only our own output; what passed through MediaMTX
is read back with our RTMP and RTSP inputs and checked as frames (MediaMTX's
RTMP output may resend headers or relay H.265 in the legacy form, which the
strict RTMP rules would flag). CI's host-network RTSP MediaMTX also pulls our
play output on demand from port 19361.

Out of M3b1:

| Item | Reason |
|---|---|
| RTMPS (TLS) | Done in M5c1: `server.rtmp.tls_listen` (R-S6) |
| Play authentication and tokens | Done in M6.4: `outputs.play_auth`, the token on the play path's query, `NetStream.Play.StreamNotFound` on a refusal |
| Seek, pause, `receiveAudio` and `receiveVideo` | Live only: acknowledged and ignored |
| AMF3 | Clients that ask for `objectEncoding` 3 are refused, as in M2b |
| Legacy H.265 with FLV codec ID 12 | Non-standard; enhanced RTMP only |
| More than one target per push-out | Configure several push-outs |
| A mid-session video or audio codec change | Players and push targets cannot follow one: the play session ends with end of stream (players reconnect) and the push republishes |
| VLC-class client checks | M3b3, for every output |

M3b2's exit criteria are the M3 row's, for RTSP (VLC-class clients are
checked in M3b3 for every output): ffmpeg/ffprobe (over TCP and UDP) and
MediaMTX (as a puller) play our RTSP output for H.264+AAC and H.265+AAC; for
the RTSP play output, `osconform`/`ReadRTSP` passes the steady-state,
epoch-change, slow-consumer and B-frame scenarios and ffprobe reads it. The
scenarios of `rtsp_output_test.go` in `internal/e2e` prove them (our RTSP pull
input reads the output with no A/V correction and no offset jump; MediaMTX pulls
it on demand, over TCP, from port 19362 in CI's host-network RTSP MediaMTX),
with `TestServerFFprobeTCP`/`TestServerFFprobeUDP` (`pkg/rtsp`) and
`TestPlayFFmpegDecodes` (`internal/output/rtspplay`) for the exchanges with
each peer. Over TCP a player that falls behind loses hub frames, not RTP
packets (dropped frames consume no sequence numbers), so
`TestRTSPPlaySlowConsumer` maps the frames read back to the hub's to prove each
resume is a keyframe. libavformat outputs the first access unit of an RTSP
stream without a pts (its packets carry no byte position), on our output and on
MediaMTX's alike, so `TestRTSPPlayBFrames` aligns ffprobe's pts at the first
packet that has one.

Out of M3b2:

| Item | Reason |
|---|---|
| RTSPS and SRTP | RTSPS is done in M5c1 (`server.rtsp.tls_listen`; R-S6); SRTP is done in M5c2b, opt-in by `server.rtsp.srtp`: RTSPS without it is still interleaved only, and with it and `server.rtsp.udp` an RTSPS session may use UDP |
| Play authentication and tokens | Done in M6.4: the token at `DESCRIBE` and at the first `SETUP`, `403 Forbidden` on a refusal |
| Multicast; RTSP over HTTP tunnelling | Rare for players; added on demand |
| PAUSE, seek, `Scale` and `Speed` | Live only: PAUSE is answered 455 |
| RECORD and ANNOUNCE | Publishing into us over RTSP is not a v2 input |
| RTSP 2.0 | Players use RTSP 1.0 |
| A mid-session codec change, a new AAC config or a kind appearing | The SDP cannot follow: the session ends with a BYE per track and players reconnect |
| VLC-class client checks | M3b3, for every output |

M3b3's exit criteria are the M3 row's. ffmpeg and a VLC-class client play
every output: HLS fMP4, HLS TS, DASH, HTTP-TS, SRT and RTMP play with VLC 3
(two instances per row, since its `rc` stats count nothing while a `--sout` is
attached: one supplies the decoded counts, one the dump), RTSP play and the
RTMP push-out (read back over MediaMTX's RTSP) with GStreamer, as Ubuntu's VLC
has no RTSP module. MediaMTX pulls every output it can take as a source (HLS
fMP4, HLS TS and SRT; RTMP and RTSP by M3b1 and M3b2), and our RTSP input reads
back violation-free frames in one epoch; ffmpeg with libsrt, independent of
gosrt, decodes the SRT output with `-xerror`. Every output passes `osconform`
and ffprobe under the steady-state, epoch-change, slow-consumer (defined per
output: a slow packager subscriber for segment outputs, hub loss from a slow
writer for streaming ones) and B-frame scenarios. CMAF HLS renditions keep
equal media sequence numbers and discontinuity counts at every refresh, across
a video-only stretch and across window eviction. The scenarios of
`outputs_test.go` (`TestOutputsMatrix` among them), `hls_dash_test.go` and
`srt_test.go` in `internal/e2e` prove them (`TestOutputsMediaMTXPull` pulls from
ports 19363 for SRT and 19364 for HTTP in CI's host-network MediaMTX), with
`TestStreamResyncAfterLoss` (`internal/output/tsstream`),
`TestHLSPerSegmentEntries` and `TestHLSGapEviction` (`internal/output/live`),
and the `internal/output/srtout` tests (`TestSRTStalledReceiverEnded`,
`TestSRTLossyLink`, `TestSRTBurstJoin`) for the parts that need no peer.
Across a video-only stretch only ffmpeg plays on (`TestHLSFFmpegAcrossGap`);
the VLC and GStreamer limitations are in Backlog.

Out of M3b3:

| Item | Reason |
|---|---|
| SRT caller push-out | Add on demand; the RTMP push-out covers pushing today |
| SRT encryption | Done in M5c2a (`outputs.srt_passphrase`); until then encrypted requests were refused |
| Publishing into the SRT output listener | The SRT inputs own publishing |
| DASH placeholders | Periods carry their adaptation sets; there is nothing to align |
| Silent AAC placeholder parts instead of gaps | Backlog: silent AAC placeholder parts |
| LL-HLS changes | Not part of the M3 row |
| Play authentication and tokens | Done in M6.4: the token in the stream ID's resource, `REJX_UNAUTHORIZED` on a refusal |
| VLC-class playback across a video-only stretch | VLC 3 and GStreamer fail on it; see the Backlog's silent AAC placeholder and VLC 3 discontinuity items |
| MediaMTX pulls of DASH and HTTP-TS | They are not MediaMTX sources; ffmpeg and the VLC-class clients cover them |

M4a's rulings are in its plan (R-M4a to R-M4d, and R-T1c to R-T7b' made while
it ran); the design is §3.5. The VLC-class check runs on `t180`'s HLS TS
(`TestTranscodeVLC`, with ruling R-T1c's start-up tolerance). The arm64 job runs
only ffmpeg and ffprobe as peers, so the VLC, GStreamer, SRT and RTSP rows
are amd64-only.

Out of M4a:

| Item | Reason |
|---|---|
| HLS multivariant and DASH representations | M4b (done); M4a proves each rendition as its own stream |
| NVENC, watermark, thumbnails | M4c (done) |
| macOS, Windows, VAAPI, QSV, VideoToolbox | Out of v2.0 (R-M4d) |
| libfdk-aac | FFmpeg-Builds ships none (R-M4b); the native `aac` encoder is used |
| Video encoders other than libx264 | Rungs are H.264 software; NVENC is M4c (done) |
| More than one encoded video track | Only the lowest-numbered video track is encoded or copied; the others are dropped and counted |
| More than 3 B-frames, and B-frames below about 8 fps | Beyond what D covers (R-M4c); use none |
| Merger audio on a long copy-video burst | Backlog |

M4b's rulings are in its plan (R-B1 to R-B8, and R-B9 made while it ran);
the design is §3.4's ABR
presentation and §3.5's presentation hub. Every M4b scenario records one
transcoder run per fixture through the M4a ladder with the presentation on,
requires a clean run (no loss, nothing dropped by the presentation's merger,
every epoch opened by rung 0's IDR followed by the other rungs' IDRs at its
PTS), and packages the presentation in ABR mode. Two conform rules changed
meaning while it ran, both removing false positives with a unit test that
keeps the true positive: `variant-aligned` ends a DASH segment at the earlier
of its own end (S@t + S@d) and the next S@t, since a Representation's
timeline may overlap itself (Backlog: DASH timeline overlapping itself); and
an HLS playlist whose first entry in an epoch is a gap may start late in
that epoch, since R-B8 starts that rung late by design: by the summed
EXTINF of its gaps before its first real entry, plus the usual offset
(bounded by the final review; a track starting later than its gaps declare
is flagged). `TestABRRespawn` feeds h264_aac.ts twice at its pace, so that seven
source keyframes remain after the kill for the respawn's backoff and
start-up. The players
(`TestABRPlayers`) run on the h264_aac.ts presentation replayed four times at
its pace into a live packager per row: ffprobe lists the four rungs and the
audio on every output; VLC 3.0.20 plays all three with M3's pass rule and
ruling R-T1c's start-up tolerance; GStreamer plays HLS TS, and DASH on 1.28.
**Ruling R-B9:** GStreamer 1.24's dashdemux2 cannot play a live DASH
window that slides, so on GStreamers before 1.28 `TestABRPlayers`'
gstreamer/dash row skips naming the limitation, and with `OS_PEER_LIMITS=1`
probes it (a 60 s replay, a 30 s run; it fails if GStreamer still gets video
buffers in the last 10 s, or logs an ERROR). Evidence:

| Live DASH, sliding window | GStreamer 1.24.2 | GStreamer 1.28.2 | VLC 3.0.20 |
|---|---|---|---|
| Ours (the ABR presentation; also plain M3 DASH and a seamless video-only loop) | No buffer, or 225 to 308 video buffers and none after 8.2 s, in 30 s (6 probe runs); asks for fragments ahead of the live edge after each MPD update that evicts segments ("Seek to after last segment") | Passes the 12 s rule when it joins a young window (the row joins with no segment evicted yet), first buffer after 4 to 6 s; over 30 to 40 s, 300 to 390 video buffers and once a 17 s jump forward | Plays (`TestABRPlayers/vlc/dash`) |
| Ours, by the age of the window at the join (M6.4 Task 15, 2026-11-30, the whole server, the looped fixture, with a token and without) | A young window (first segment 0) plays, first buffer in about 0.1 s | A young window plays, first buffer in about 0.1 s; a few evicted segments in (first segment 3) still played, past about 8 evicted no buffer came in 12 s (the boundary is not sharp: one run at first segment 4 got none) | (not run) |
| Reference: ffmpeg 6.1.1's dash muxer (`-window_size 5 -extra_window_size 0 -seg_duration 2 -use_template 1 -use_timeline 1`, two libx264 Representations, AAC) | No buffer in any of 4 sessions (12 s, 30 s and 40 s runs); fetched one segment per stream and stopped | No buffer in 12 s, 30 s and 40 s runs (3 sessions); "Download waiting for 28 s", then "Seek to after last segment" 14 times | Plays segments 3 to 17 in order in 25 s, no decoder error |

The reference stalls both GStreamers, while VLC plays it, so the limit is
GStreamer's live sliding-window handling, not our MPD. **Corrected by
M6.4's Task 15:** both GStreamers (1.24.2 and 1.28.2) play a live DASH
window of ours only when they join it young: a young window plays on both,
and on 1.28.2 a few evicted segments still play while past about 8 none
does. So "1.28.2 passes on ours" held only for young windows, and the limit
is not 1.24's alone; `TestABRPlayers`' and `TestSessionsPeers`' gstreamer/dash
rows join before a segment is evicted. 1.28's long-run
behaviour on our output is in the Backlog, as a gate before M7 if the soak
uses GStreamer. The arm64 job runs `TestABRMatrix`, `TestABRRespawn`,
`TestABRSwitchTS` and `TestABRRungGap`, whose only peers are ffmpeg and
ffprobe; `TestABRPlayers` runs in the amd64 `test` job.

Out of M4b:

| Item | Reason |
|---|---|
| AVERAGE-BANDWIDTH and FRAME-RATE in the masters | R-B5: BANDWIDTH is the window's peak; add on demand |
| I-frame playlists (`EXT-X-I-FRAME-STREAM-INF`) | Trick play is not a v2.0 goal |
| Several audio languages | One declared language is written since M5b2 (`audio_language`: the masters' `LANGUAGE` and the MPD's `lang`, on the lowest audio track), and every TS variant still muxes every audio track; selection among several languages waits for the Multi-audio milestone |
| ABR over RTMP, RTSP, SRT and HTTP-TS | Single-rendition protocols: each rendition stays its own stream, `<name>_<label>`, and the product serves rendition 0 as `<name>` there (M5a's R-D3); R-B2 |
| LL-HLS | Not part of the M4b row, as for M3 |
| Product naming of the presentation | Done in M5a (R-D3): the product serves the presentation as `<name>` on HLS and DASH and has no `<name>_abr`; osdev keeps `<name>_abr` (R-B2) |

M4c's rulings are in its plan (R-C1 to R-C13 and R-C10a); the design is
§3.5's NVENC, watermark and thumbnail bullets, and §3.5's keyframes bullet
states the cause found for R-T7b'. The software scenarios run in CI: the
`test` job runs them all, and `transcode-e2e-arm64` runs
`TestWatermarkEveryRung`, `TestWatermarkABR`,
`TestThumbnailsTranscoded`, `TestThumbnailsPassthrough`,
`TestThumbnailsCopyVideo` and `TestPictureFrozen`. libx264 does not repeat
its bytes between runs of the same input (Backlog), so `TestPictureFrozen`
compares an encoded rung by its PTS, DTS, key flags, epochs, configs and
x264 options SEI exactly and by its decoded pictures within a mean
difference of 4 of 255, and the audio and copied video by their bytes. The
runners have no NVIDIA device: the NVENC scenarios skip there with their
reason, and both transcoder jobs require the bundle's `ostranscoder -probe
nvenc` to exit 3 with an `nvenc: ` line. The GPU proof is `make test-nvenc`
on this host (R-C12): it refuses to start unless `nvidia-smi` reports no
encoder session and no compute process, runs the NVENC scenarios one after
another with `OS_REQUIRE_NVENC=1` (at most 3 sessions open), has VLC 3.0.20
in the peers image play the recorded NVENC presentation with B-frames on
(`TestNVENCRecordedVLC`), and writes `dist/nvenc-report/report.md`.
ffprobe 8 does not finish reading the two-period live DASH of
h264_aac_then_640.ts (ffmpeg's DASH demuxer), so that one cell of
`TestNVENCMatrix` reads DASH with `conform.ReadDASH` instead (no
violation, every frame in order with its key flag, DTS equal to PTS); every
other cell uses ffprobe. The recorded evidence is the body of
`dist/nvenc-report/report.md` from the clean-tree run at 9f13022 (Task 11's
last commit; the same tree was cherry-picked as 219414a), below, with its
level-two headings set in bold and its test names as renamed in M6t. The same
target passed again, 16 of 16 with sessions 0, 3 and 0, at a629ae8 when M4c
closed.

- Date: 2026-11-25T14:55:56Z
- GPU: NVIDIA GeForce GTX 1650, 595.99.02, 4096 MiB
- FFmpeg: ffmpeg-n8.1.3-27-g8dca1586f4-linux64-gpl-shared-8.1.tar.xz
- ostranscoder: ostranscoder wire 2 libavcodec 62.28.103
- Commit: 9f13022ac32acd43bc7890c77269a2e200548acd
- NVENC sessions: before 0; during (TestNVENCSessions) base=0 peak=3 after=0 (51 polls, 49 before the feed ended at 2026-11-25T14:53:52Z); after 0
- The two-period DASH cell of h264_aac_then_640.ts (TestNVENCMatrix/noB no-reorder) is read with conform instead of ffprobe: ffprobe 8 does not finish reading that MPD.

**NVENC rungs (TestNVENCProbe, h264_aac.ts)**

```
nvenc-rung noB t240 h264 High 320x240 has_b_frames=0 kbps=594
nvenc-rung noB t180 h264 High 240x180 has_b_frames=0 kbps=297
nvenc-rung noB t120 h264 High 160x120 has_b_frames=0 kbps=145
nvenc-rung B t240 h264 High 320x240 has_b_frames=1 kbps=601
nvenc-rung B t180 h264 High 240x180 has_b_frames=1 kbps=299
nvenc-rung B t120 h264 High 160x120 has_b_frames=1 kbps=146
```

**Results**

```
--- PASS: TestNVENCMatrix (44.72s)
--- PASS: TestNVENCProbe (14.39s)
--- PASS: TestNVENCSessions (13.12s)
--- PASS: TestNVENCMixed (7.29s)
--- PASS: TestNVENCLongGOP (31.91s)
--- PASS: TestNVENCWatermarkThumbnails (25.58s)
--- PASS: TestNVENCKeep (27.76s)
--- PASS: TestNVENCOptions (0.00s)
--- PASS: TestNVENCFallback (0.35s)
--- PASS: TestNVENCMissingEncoder (0.06s)
--- PASS: TestNVENCRung (0.86s)
--- PASS: TestNVENCBFrames (0.84s)
--- PASS: TestNVENCMixedLadder (1.06s)
--- PASS: TestNVENCAcrossConfigChange (0.95s)
--- PASS: TestProbeNVENC (0.22s)
--- PASS: TestNVENCRecordedVLC (20.34s)
```

<details><summary>Subtests</summary>

```
    --- PASS: TestNVENCMatrix/noB (28.12s)
        --- PASS: TestNVENCMatrix/noB/transcode (28.11s)
            --- PASS: TestNVENCMatrix/noB/transcode/h264_aac.ts (6.54s)
            --- PASS: TestNVENCMatrix/noB/transcode/h264_aac_then_640.ts (8.60s)
            --- PASS: TestNVENCMatrix/noB/transcode/h264_aac_nob.ts (6.47s)
            --- PASS: TestNVENCMatrix/noB/transcode/h264_pyramid.ts (6.50s)
        --- PASS: TestNVENCMatrix/noB/ladder/h264_pyramid.ts (0.61s)
        --- PASS: TestNVENCMatrix/noB/ladder/h264_aac.ts (0.66s)
        --- PASS: TestNVENCMatrix/noB/ladder/h264_aac_nob.ts (0.72s)
        --- PASS: TestNVENCMatrix/noB/ladder/h264_aac_then_640.ts (0.82s)
        --- PASS: TestNVENCMatrix/noB/t180 (0.02s)
            --- PASS: TestNVENCMatrix/noB/t180/steady-state (0.21s)
            --- PASS: TestNVENCMatrix/noB/t180/no-reorder/h264_aac_then_640.ts (0.55s)
            --- PASS: TestNVENCMatrix/noB/t180/no-bframes (0.22s)
            --- PASS: TestNVENCMatrix/noB/t180/no-reorder/h264_pyramid.ts (0.60s)
            --- PASS: TestNVENCMatrix/noB/t180/epoch-change (0.26s)
            --- PASS: TestNVENCMatrix/noB/t180/no-reorder/h264_aac_nob.ts (0.63s)
            --- PASS: TestNVENCMatrix/noB/t180/no-reorder/h264_aac.ts (0.58s)
        --- PASS: TestNVENCMatrix/noB/src (0.01s)
            --- PASS: TestNVENCMatrix/noB/src/no-bframes (0.23s)
            --- PASS: TestNVENCMatrix/noB/src/steady-state (0.26s)
            --- PASS: TestNVENCMatrix/noB/src/epoch-change (0.33s)
            --- PASS: TestNVENCMatrix/noB/src/b-frames (1.39s)
        --- PASS: TestNVENCMatrix/noB/t240 (0.02s)
            --- PASS: TestNVENCMatrix/noB/t240/steady-state (0.27s)
            --- PASS: TestNVENCMatrix/noB/t240/no-bframes (0.27s)
            --- PASS: TestNVENCMatrix/noB/t240/no-reorder/h264_pyramid.ts (0.59s)
            --- PASS: TestNVENCMatrix/noB/t240/no-reorder/h264_aac_then_640.ts (0.57s)
            --- PASS: TestNVENCMatrix/noB/t240/epoch-change (0.33s)
            --- PASS: TestNVENCMatrix/noB/t240/no-reorder/h264_aac.ts (0.60s)
            --- PASS: TestNVENCMatrix/noB/t240/no-reorder/h264_aac_nob.ts (0.61s)
        --- PASS: TestNVENCMatrix/noB/t120 (0.02s)
            --- PASS: TestNVENCMatrix/noB/t120/no-bframes (0.13s)
            --- PASS: TestNVENCMatrix/noB/t120/steady-state (0.13s)
            --- PASS: TestNVENCMatrix/noB/t120/epoch-change (0.12s)
            --- PASS: TestNVENCMatrix/noB/t120/no-reorder/h264_aac.ts (0.48s)
            --- PASS: TestNVENCMatrix/noB/t120/no-reorder/h264_aac_then_640.ts (0.39s)
            --- PASS: TestNVENCMatrix/noB/t120/no-reorder/h264_pyramid.ts (0.45s)
            --- PASS: TestNVENCMatrix/noB/t120/no-reorder/h264_aac_nob.ts (0.46s)
    --- PASS: TestNVENCMatrix/B (13.05s)
        --- PASS: TestNVENCMatrix/B/transcode (13.04s)
            --- PASS: TestNVENCMatrix/B/transcode/h264_pyramid.ts (6.52s)
            --- PASS: TestNVENCMatrix/B/transcode/h264_aac.ts (6.52s)
        --- PASS: TestNVENCMatrix/B/ladder/h264_aac.ts (0.57s)
        --- PASS: TestNVENCMatrix/B/ladder/h264_pyramid.ts (0.57s)
        --- PASS: TestNVENCMatrix/B/t120 (0.01s)
            --- PASS: TestNVENCMatrix/B/t120/steady-state (0.20s)
            --- PASS: TestNVENCMatrix/B/t120/b-frames (1.12s)
        --- PASS: TestNVENCMatrix/B/t180 (0.01s)
            --- PASS: TestNVENCMatrix/B/t180/steady-state (0.20s)
            --- PASS: TestNVENCMatrix/B/t180/b-frames (1.18s)
        --- PASS: TestNVENCMatrix/B/src (0.00s)
            --- PASS: TestNVENCMatrix/B/src/b-frames (1.22s)
        --- PASS: TestNVENCMatrix/B/t240 (0.01s)
            --- PASS: TestNVENCMatrix/B/t240/steady-state (0.38s)
            --- PASS: TestNVENCMatrix/B/t240/b-frames (1.30s)
    --- PASS: TestNVENCProbe/noB (7.00s)
        --- PASS: TestNVENCProbe/noB/transcode (6.52s)
            --- PASS: TestNVENCProbe/noB/transcode/h264_aac.ts (6.52s)
    --- PASS: TestNVENCProbe/B (6.96s)
        --- PASS: TestNVENCProbe/B/transcode (6.52s)
            --- PASS: TestNVENCProbe/B/transcode/h264_aac.ts (6.52s)
    --- PASS: TestNVENCMixed/transcode (6.44s)
        --- PASS: TestNVENCMixed/transcode/h264_pyramid.ts (6.44s)
    --- PASS: TestNVENCKeep/transcode (24.82s)
        --- PASS: TestNVENCKeep/transcode/h264_aac.ts*4 (24.82s)
    --- PASS: TestNVENCFallback/one_rung (0.20s)
    --- PASS: TestNVENCFallback/two_rungs (0.14s)
    --- PASS: TestNVENCBFrames/default_2 (0.31s)
    --- PASS: TestNVENCBFrames/3 (0.29s)
    --- PASS: TestNVENCRecordedVLC/index.m3u8 (10.17s)
    --- PASS: TestNVENCRecordedVLC/v0.m3u8 (10.13s)
```

</details>

Out of M4c:

| Item | Reason |
|---|---|
| NVENC reference B-frames (`b_ref_mode`) | R-C3: disabled always, as `b-pyramid=none` on x264 (R-T7b'); Backlog |
| The full-GPU path (cuvid, `scale_cuda`, `overlay_cuda`) | R-C2: frames stay on the CPU; needs a watermark that renders on the GPU; Backlog |
| HEVC and AV1 NVENC | Rungs encode H.264 only; add on demand |
| An operator font, and non-Latin text | R-C7: the embedded DejaVu Sans only, so CJK and Arabic shaping render as empty boxes; operator fonts done in M5b1 (R-E8) |
| Several watermarks, colours, rotation, tiling | R-C6: one watermark, white text with a black border or an image |
| A watermark on a copy rung | R-C5: `New` rejects it; a branded source resolution needs one more encoded rung |
| Thumbnail history, sprite sheets, files | R-C10: the latest shot only, in memory |
| The asset API (upload, listing, replacement) | Done in M5b1, in front of the same directory (R-C8; R-E5 to R-E7) |
| Metrics for `EncoderFallbacks` | Done in M5a: `openstreamer_transcoder_encoder_fallbacks_total{stream}` (R-D9); refusing the fallback is done in M5b1 (`no_fallback`, R-E9) |
| NVENC in CI | The runners have no NVIDIA device; `make test-nvenc` is run by hand on this host (R-C12) |

M5 runs in three parts (ruling R-D1 of the M5a plan), and M5b in two (ruling
R-E1 of the M5b1 plan). M5a is the control-plane core and delivers the old
M5 row's exit criterion: the spec, the one config file with its users, the
supervisor, the manager, the API with its config editor, metrics (with
`EncoderFallbacks`), logs, `cmd/openstreamer`, and the product names of a
ladder. M5b1, live edits and assets: a running pipeline's inputs changed in
place (`Pipeline.SetInputs`, §3.6), the watermark edited in place over the
API (`Transcoder.SetWatermark`), the asset API (R-C8) with operator fonts
(R-C7), and a rung that refuses the x264 fallback (wire version 3). M5b2,
one declared audio language in the spec, the HLS masters and the MPD (done).
M5c, transport security, is two plans (ruling R-S1 of the M5c1 plan). M5c1,
TLS (done): the certificate in the config file, HTTPS for the API and the
media listener, an RTMPS listener (publish and play), RTMPS pull and push,
an RTSPS listener (play only, TCP only) and RTSPS pull. M5c2 is two plans
too (R-T1 of the M5c2a plan). M5c2a, secrets (done): credentials in URL
paths, queries and stream IDs redacted (the M2c note), secrets write-only
over the API, and SRT output encryption with a per-stream passphrase.
M5c2b, SRTP for RTSP (done): `pkg/srtp`; the RTSP server carries SRTP
with SDES keys inside RTSPS, opt-in by `server.rtsp.srtp`, and the pull
client decrypts a source whose SDP carries a key.
M5d, input options (done): `program` and `pids` select one program of a
multi-program TS and its streams in the demuxer, for every TS input;
`headers` are write-only request headers of HTTP inputs, sent to the input
URL's host and port only; `timeout_sec` is an input's own start limit.
M6.1, the VOD library (done): named mounts of host directories in the
config, an API over their files, and `<mount>://<path>` inputs, always
looped, which are the only file input.
M6.2, DVR and timeshift (done): a stream's live CMAF parts recorded to
disk by a sink of its packager, kept by retention hours and an optional
size cap, and played back under `/dvr/` over HLS fMP4 and DASH.
M6 and the M7 soak need only M5a;
M5b2 and M5c may run beside M6.
Until M5b1 an input edit rebuilt the stream (R-D6), and assets were files
the operator copied into a directory; until M5c1 the Basic credentials and
every stream key crossed the network in clear. The API's plain listener
still listens on loopback by default (R-D8); since M5c1 the network-facing
API is `server.api.tls_listen` (R-S5).

M5a's rulings are in its plan: R-D2 (one binary, one config file), R-D3
(product names), R-D4 (how the file is loaded, written and reloaded), R-D5
(the supervisor), R-D6 (how an edit is applied), R-D7 (the API), R-D8
(auth), R-D9 (metrics), R-D10 (logs), R-D11 (validation and listen claims),
R-D12 (the proof) and R-D13 (RTMP on an ephemeral port); the design is
§3.6. Facts the code settled while it ran, beyond §3.6: a stream's `ETag`
and a push's ID (the metrics' `target` label) are HMAC-SHA-256 tags under a
per-process key (`redact.Tag`), so they change at a restart and a client
holding an old `ETag` gets one 412 and reads again. Since M5c2a (R-T12)
the config's `ETag` is a keyed tag too, `"` + the first 32 hex digits of
`redact.Tag` of the stored text + `"` (`config.ETag`), so it changes at a
restart and no longer serves as an offline oracle beside the masked text;
a push's ID is tagged over the stream's name and the URL. (Until M5c2a the
config's `ETag` was the plain SHA-256 of its text.) Only a real
verification that succeeds clears a limiter entry, and room among the 4096
tracked pairs is made only when a new pair is inserted: pairs under 5
failures first, oldest first, a blocked pair only when nothing else can go,
never one with a login in flight. The API itself refused a stream document
that carried the redaction mask and a viewer's `?secrets=1` was 403 on
every route, until M5c2a resolved the mask and made `?secrets=1` a 400 for
every role (R-T4, R-T6); and a handler's panic after a part of the answer
is written aborts the connection instead of ending it as a whole answer. `server.New` binds every listener and starts the streams
through `Manager.Load`, so a server it returns must be run. The e2e
scenarios run in `make test` and the amd64 `test` job; after M5c1 the
package takes about 357 s on the host (`make test` and `make cover` allow
20 min per package: CI's 2-core runners are slower than a local machine and the
transcode scenarios contend for CPU, which overran the earlier 10 min); `transcode-e2e-arm64` runs `TestAPILadder` against the arm64
bundle; the `test` job builds `cmd/openstreamer` for Linux, Windows and
macOS.

Out of M5a:

| Item | Reason |
|---|---|
| Inputs edited in place, the live watermark edit, the asset API, operator fonts, refusing the x264 fallback | Done in M5b1; until then an input edit rebuilt the stream (R-D6) and assets were files in `server.assets_dir` |
| Audio language | Done in M5b2 (`audio_language`) |
| HTTPS, RTMPS, RTSPS and SRTP, SRT encryption, credentials in URL paths or queries, write-only secrets | HTTPS, RTMPS and RTSPS are done in M5c1; SRT output encryption, credentials in URL paths and queries and write-only secrets are done in M5c2a; SRTP is done in M5c2b (opt-in, `server.rtsp.srtp`). The plain API still listens on loopback by default (R-D8, R-S5) |
| `PATCH` and per-field edits | R-D7: a stream is replaced whole by `PUT`, or the whole config |
| Histograms and per-stream session counts | Histograms: R-D9. Per-stream session counts are done in M6.4 (`sessions` in the status, `openstreamer_stream_sessions`) |
| Applying a `server` change without a restart | R-D4: reported as `restart_required` |
| A user API, more roles, sessions or tokens instead of Basic auth | R-D8: users change only with the whole config. A sign-in token beside Basic auth is done in v2.0.2 (R-SI) |
| Config history | R-D4: an overwritten config is gone |

M5b1's rulings are in its plan: R-E1 (the split of M5b), R-E2 (`ChangeLive`),
R-E3 (`Pipeline.SetInputs`), R-E4 (the live watermark edit), R-E5 to R-E7
(the asset model, its API, replacement and deletion under running streams),
R-E8 (operator fonts), R-E9 (`no_fallback`), R-E10 (the proof), R-E11
(listeners fixed at start) and R-E12 (one wire bump); the design is §3.5 and
§3.6.

Out of M5b1:

| Item | Reason |
|---|---|
| Audio language | Done in M5b2 (`audio_language`) |
| Hot-reloadable listeners | R-E11: a `server` change still needs a restart, so adding a listener and its first output takes two steps |
| Asset versions and metadata | R-E5: the directory is the model; a replaced asset is gone |
| Multipart uploads | R-E6: a raw `PUT` body; a UI uploads with `fetch` |
| A `no_fallback` rung that fails alone | R-E9: a build opens every rung or none, so one strict rung fails the whole ladder |
| Font collections and WOFF | R-E8: `.ttc` and WOFF are refused; a CJK collection needs a single-face file |
| A replace of the active input without a gap | R-E3: add the new input, wait for the fail-back, then remove the old one |

M5b2's rulings are in its plan: R-L1 (the scope: one declared language),
R-L2 (the value: a BCP 47 tag checked for syntax only, kept as given),
R-L3 (which track it labels), R-L4 (where it is written), R-L5 (an edit is
`live`) and R-L6 (what `conform` reads and checks); the design is §3.6's
Edits bullet. `audio_language` labels the stream's lowest audio track. The
fMP4 master's audio rendition gains `LANGUAGE`, and the MPD's
AdaptationSets of that track gain `lang`. Where the audio is inside the
variants (the audio-only fMP4 master and the ABR TS master) the master
gains one `TYPE=AUDIO` entry without a `URI`, in group `aud`, and every
variant names the group. HLS-TS without a ladder is a media playlist, so
it has no master to carry a language. With no language declared every
playlist and MPD is byte for byte what M5b1 wrote. `conform` reports the
languages it read (`Capture.AudioLanguages`) and its rule `audio-language`
checks them against an expected one (`osconform -audio-language`, for
`.m3u8` and `.mpd` URLs only); it compares tags without regard to case, and
judges an MPD as a whole across its periods. `TestAudioLanguagePlayers` plays
the URI-less entry over a live sliding window with ffprobe 6.1 and 8, VLC
3.0.20 and GStreamer 1.24. `transcode-e2e-arm64` runs
`TestAudioLanguageLadder`, whose only peers are ffmpeg and ffprobe;
`TestAudioLanguagePlayers` runs in the amd64 `test` job.

Out of M5b2 (R-L1), and its known limits:

| Item | Reason |
|---|---|
| Several audio tracks, chosen or labelled by language | The Multi-audio milestone (§5) |
| Languages from the source (the PMT, the HLS rendition list, the SDP) | The Multi-audio milestone |
| An `ISO_639_language_descriptor` in TS (HLS-TS, HTTP-TS, SRT, push) | The Multi-audio milestone |
| RTMP and RTSP metadata | The Multi-audio milestone |
| An `osdev` flag | The Multi-audio milestone |
| Known limit: when the lowest known audio track has left the window while a higher one continues, the MPD drops `lang`, while the CMAF master still labels the gap-only track | R-L3 as written: both label the lowest known audio track, which has no set in the MPD; the Multi-audio milestone |
| Known limit: no player or e2e row covers the audio-only CMAF master's URI-less entry | Conform covers it (`TestAudioLanguageConforms`); players are proved on the ABR TS master's entry (`TestAudioLanguagePlayers`) |

M5c1's rulings are in its plan: R-S1 (the split of M5c and M5c1's exit
criterion), R-S2 (one certificate), R-S3 (the certificate reloads without a
restart), R-S4 (HTTPS is a second listener; plain HTTP stays), R-S5 (the
API's default does not move), R-S6 (the RTMPS and RTSPS listeners), R-S7
(TLS clients verify; the opt-out is in the scheme), R-S8 (closing a TLS
connection never waits on the peer), R-S9 (secrets) and R-S10 (the login
limiter's per-address cap).

R-S1, in full: M5c is two plans. M5c1 is TLS: the certificate in the config
file; HTTPS for the API and the media listener; an RTMPS listener (publish
and play); RTMPS pull and push; an RTSPS listener (play only, TCP only) and
RTSPS pull. M5c2 is SRTP for RTSP over UDP, SRT output encryption,
credentials in URL paths, and secrets as write-only spec fields. M5c1's
exit criterion: ffmpeg publishes over RTMPS and plays over RTMPS, RTSPS and
HTTPS (HLS, DASH, HTTP-TS) against our server; our server pulls from and
pushes to a peer over RTMPS and pulls RTSPS. (M5c2 was split again into
M5c2a and M5c2b: R-T1 of the M5c2a plan, below.)

Facts the code settled while it ran, beyond the rulings:

- **R-S10 was revised twice.** The cap is one rule, at most 4 verifications
  in flight per client address; the per-address failure block was dropped,
  because behind a shared address it is a remote lockout. And R-S10's
  sentence "guessing one name's password stays bounded … by PBKDF2" no
  longer holds for a remembered name: a guess that does not match the
  remembered login is charged as a failure at once and answered 401 without
  a verification, before the cap. So guessing at a remembered name is
  bounded by the name backoff alone, and a fast 401 reveals that a name is
  remembered. A mismatch while the pair is blocked answers 429.
- **Closing.** A TLS close waits at most 100 ms for `close_notify` when no
  write is in flight (`closeConn` in `pkg/rtmp` and `pkg/rtsp`, which
  returns nil for a TLS connection). A close that races a write may skip
  `close_notify`, which is accepted: each protocol has its own end of
  stream. pkg/rtmp closes without its write mutex: a close that lands
  inside a write sends no close_notify (measured: none in 300 closes of a
  live-paced writer). Accepted; pkg/rtsp differs because it already had a
  timed write lock for its BYE.
- **The handshake-failure counter** counts every connection that did not
  complete a handshake: TCP probes, plain HTTP to the HTTPS port and silent
  clients, as well as TLS errors. `https`, `api`, `rtmps` and `rtsps` are
  the handshake line's and the counter's labels; what else `net/http`
  reports is logged under the server's name, `server: media:` or `server:
  api:`.
- **The key file's mode.** The server warns on a key file with any of the
  `0o077` bits set and never refuses it.
- **A plain and a TLS listen on one address** are refused with "listen
  address tcp :1936 conflicts with the RTMPS listener tcp :1936 of the
  server".
- **`SSL_CERT_FILE`** names extra roots on Linux and the BSDs only.
- **The certificate store** also sees a replaced inode (`os.SameFile`), so
  on Windows the `unchanged` counter may run high.
- **The cmd usage text** did not change (exception 7 permitted it, and did
  not require it).
- **`pkg/tlstest`** is the test CA (the pre-flight moved it out of
  `internal/`, so that `pkg/rtmp` and `pkg/rtsp` can use it), and
  `conform.ReadOptions.TLS` is the client config of an `rtmps://` or
  `rtsps://` read.
- `TestTLSFFmpeg` runs in the `transcode-e2e-arm64` job too; the other
  M5c1 scenarios run in the amd64 `test` job.

Known limits of the peers, found by the M5c1 scenarios:

| Peer | Limit | Evidence |
|---|---|---|
| ffmpeg 6.1 and 8 | Cannot listen on `rtmps://`, so peer tests put ffmpeg's plain `-listen 1` behind a TLS terminator (`testpeer.TLSFront`) | "rtmp_listen not available for rtmps" |
| ffmpeg 6.1 | Cannot verify an `rtsps://` server: its RTSP demuxer has no `tls_verify` and no `ca_file` (ffmpeg 8 has both, and its rows verify) | `ffprobe -h demuxer=rtsp` |
| GStreamer 1.24 with libsoup 3 | Cannot verify an HTTPS read against a CA file from `gst-launch-1.0`: `souphttpsrc`'s `ssl-ca-file` is not applied, and the element verifies against the system's store alone. The row "GStreamer reads `stream.ts` verified" was dropped; the read runs with `ssl-strict=false` | With `ssl-ca-file=<the CA> ssl-strict=true`: "Unacceptable TLS certificate", for our chain and for one made by openssl, both of which `openssl s_client -CAfile` verifies; with the CA installed in the container's system store (as root) the same read plays |
| GStreamer | `rtspsrc` and `rtmp2src` take a CA only as a `GTlsDatabase` object, which `gst-launch-1.0` cannot make, and its HLS client fetches by itself: those rows run with `tls-validation-flags=0`, and there is no HLS row | The elements' properties |
| VLC 3.0.20 | No RTSP at all (no live555): its rows are HTTPS only, verified with `--gnutls-dir-trust` | Its module list |

Out of M5c1:

| Item | Where |
|---|---|
| SRTP for RTSP over UDP (`RTP/SAVP`, SDES keys, inside RTSPS only) | Done in M5c2b, opt-in by `server.rtsp.srtp`: RTSPS without it is still interleaved only, and an `rtsps://` pull is TCP unless `transport=udp` and the SDP carries SRTP |
| SRT output encryption (the input passphrase exists since M2a) | Done in M5c2a |
| Credentials embedded in URL paths redacted | Done in M5c2a |
| Secrets as write-only spec fields | Done in M5c2a, as write-only over the API (R-T3 of the M5c2a plan) |
| A certificate per listener or per SNI name; client certificates; an encrypted key file; built-in ACME | Backlog (R-S2) |
| HTTP/2 on the TLS listeners | Backlog (R-S4) |
| `https+insecure://` inputs | Done in v2.0.1, for HLS and HTTP-TS |
| A config key for extra roots | Backlog (R-S7: the system store or `SSL_CERT_FILE`) |
| An RTMPS listen input on an address other than the server's | Backlog (R-S6) |
| Redirecting HTTP to HTTPS; HSTS | Backlog (R-S4) |
| A trusted-proxy setting for the login limiter | Backlog (R-S10) |
| TLS flags for `cmd/osdev` | Not planned: `osdev` stays plain |

M5c2a's rulings are in its plan: R-T1 (the split of M5c2 and both exit
criteria), R-T2 (what a credential in a URL is), R-T3 (write-only, and where
a secret lives), R-T4 (how the mask is resolved), R-T5 (the one new field,
`outputs.srt_passphrase`), R-T6 (the API), R-T7 (the file), R-T8 (the config
editor), R-T9 (SRT output encryption), R-T10 (migration), R-T11 (peers) and
R-T12 (the config's ETag is keyed). Each states what it costs if it is wrong.

R-T1, in full: M5c2 is two plans, as M5b and M5c were; its four items are
two independent subsystems with no shared file but the docs. M5c2a, secrets:
credentials in URL paths and queries redacted; secrets write-only over the
API; SRT output encryption, which needs the first write-only field. M5c2b,
SRTP: `pkg/srtp` (SRTP and SRTCP on the standard library, RFC 3711 Appendix
B vectors), `RTP/SAVP` with SDES keys inside RTSPS for the RTSP server and
the pull client. M5c2a's exit criterion: ffmpeg 6.1 and 8 and our own client
play an SRT output that requires a passphrase, and a caller without it or
with a wrong one is refused; no secret, the credentials embedded in a URL
path or query and the write-only field included, appears in any response to
any role, in a log or in a metric; an editor's read, change and write of a
stream and of the whole config keeps every stored secret without ever being
shown one. M5c2b's exit criterion (proposed): ffmpeg 6.1 and 8 play
`rtsps://` with SRTP over UDP and over the interleaved channel against our
server, and our client pulls the same from our server. M5c2a did not touch
`pkg/rtsp`, `rtspplay` or `internal/ingest/rtsp.go`, so nothing in it closes
a door for SRTP. (M5c2b's R-P1 replaced that proposal once its Task 0 found
that ffmpeg never uses UDP for `rtsps://`: ffmpeg plays SRTP interleaved,
and SRTP over UDP on RTSPS is proved by our client against our server.)

Facts the code settled while it ran, beyond the rulings:

- **R-T2's costs, as built.** The rule hides more names than R-T2 first
  listed: `authorization`, `cred`, `credential(s)`, `sessionid`, `sid`,
  `accesskeyid` and `signature`. An escaped `=` (`%3D`) after a secret name
  hides the value for every scheme, so `sid=` and `signature=` values are
  hidden in non-secret uses too. A `streamid` secret that holds an escaped
  `,name=` or `/name=` shows its tail, as a camera password that holds
  `_name=` does. A name is the text back to the previous `=`, so a value
  that ends in a secret name before a second `=` is over-masked: base64
  padding after `…KEY`, as in `?data=abcKEY==`, shows `?data=abcKEY=xxxxx`
  (frozen exception 5's over-masking; only what is shown changes).
- **R-T2, a URL inside a URL** (final review). In a query piece, in the
  path or the opaque part and in the fragment, the text from a scheme and
  `://` to the end of that part is a URL too, and is redacted by the same
  rules where it stands: `http://gw/fetch?url=rtsp://admin:pw@cam/s` shows
  `http://gw/fetch?url=rtsp://admin:xxxxx@cam/s`, and so does a second URL
  after a space, which is part of the first one's path or query. When the
  scheme or the `://` shows only once the part is percent-decoded
  (`?url=rtsp%3A%2F%2Fadmin%3Apw%40cam%2Fs`) and the decoded URL has
  something to hide, the whole value is the mask (`?url=xxxxx`): the text
  after the last `/` or `=` before it, to the end of the part. So is a
  nested URL that parses neither way, and one nested more than 8 deep.
  `redact.Masked` follows: it reads the nested URL, and it reports a whole
  value that is the mask (the last path segment, a query value or the
  fragment being exactly `xxxxx`, after a `/` or an `=`), whatever the
  name. The cost: `http://h/x?mode=xxxxx` and `http://h/xxxxx`, which hold
  those five letters of their own, are refused as masks (422), where
  before they were stored. A string that is no URL by its start and whose
  only `://` was in a value hidden whole is shown as the bare `xxxxx`.
- **R-T3's residual oracles, corrected.** (a) The input count rule is an
  oracle beside `repeated`: a `PUT` of {mask, guess} and then of {mask}
  resolves exactly when the guess is the stored URL. Conceded, as
  `repeated` is: the camera is an oracle anyway. (b) R-T3's bullet "A stream
  left stopped" is corrected: for a stream left stopped at load, a `PUT`
  with a guessed real URL in place of the mask answers 200 `unchanged` when
  the guess is the stored URL and 422 (nothing stored) when it is not, so
  an editor can confirm a guess of the stored secret without a trace in the
  config. Editor-only and online; accepted. (c) The 409 of the listen
  claims (`internal/stream/claims.go:192`, "listen address … has the RTMP
  publish path of an input of <stream>") tells an editor that a guessed
  RTMP publish path, which holds the stream key, is taken by another
  stream; nothing is stored by the refused write. Editor-only and online;
  accepted, as the device is an oracle for the same guess.
- **Frozen exception 12.** A config that uses an explicit `!!binary` tag
  anywhere is refused at start and at reload ("!!binary is not supported"),
  since `config.Mask` cannot judge the bytes of a binary scalar. So R-T10
  has one exception: a config that works at HEAD loads unchanged unless it
  holds `!!binary`.
- **Frozen exception 13.** `spec.Stream.Redacted` shows a URL in which
  nothing is hidden as it is stored, not as `redact.URL` normalises it:
  `RTSP://h/s` keeps its case in `GET /api/v1/streams`, where HEAD showed
  `rtsp://h/s`. What a response shows, written back, is the stored
  document.
- **Frozen exception 14.** One URL with a space in or after it and a
  secret is shown differently by the two views: the stream API shows
  `redact.URL`'s form, the space as `%20` (`rtsp://u:xxxxx@h/s%20`), and
  the config view keeps the space (`rtsp://u:xxxxx@h/s `). Each view's form
  written back unchanged through its own route keeps the secret; an edited
  config round trip of such a URL is 422, since the config's form is not
  the form the stored URL is matched by (R-T4), and the URL is retyped.
  Either form is a mask to both routes, so neither is ever stored. A value
  that is more than one URL (a second URL after white space, or a URL after
  other text) is not under this exception: both views show it by one rule
  (`redact.Value`), each URL-shaped token judged and then the whole, and
  its shown form resolves through both routes (final review, finding 9).
- **Frozen exception 15** (controller ruling on the final fix wave). A URL
  whose query value, last path segment or fragment is exactly `xxxxx` is
  read as the mask (`redact.Masked`): that is what an encoded URL inside a
  URL is shown as (R-T2 above), and the two cannot be told apart. A stream
  or config write that holds one is refused with 422 unless it resolves to
  a stored URL shown as that text, and a config file that holds one is
  refused at a reload; at the start the stream's entry is skipped and
  reported, as any entry that fails validation is. So R-T10 has a second
  exception: the operator must change such a literal value
  (`http://h/x?mode=xxxxx`, `http://h/xxxxx`), which HEAD stored and ran.
- **R-T8's residuals, all accepted** (each costs a rare tail of a secret
  shown to an editor, or text masked that held none):
  - a URL with white space inside it and a secret must be retyped after an
    edit of the config (frozen exception 14);
  - a value that does not start with a URL keeps the token view (prose), so
    under a key other than `url` a secret that holds a space can show its
    tail (a password or user that holds one no longer does since M6.1's
    final fix wave, `redact.Ahead`: the value is the bare mask);
  - a password that holds a space and, before that space, one of `/`, `#`,
    `?` or `@` still shows its tail in `logging.Scrub`, since a token with a
    path gets no look-ahead (M6.1's final re-review):
    `rtsp://u:pa/ss word@cam/s` → `<invalid url> word@cam/s`,
    `rtsp://u:pa#ss wo@cam/s` → `<invalid url> wo@cam/s`,
    `rtsp://u:p@ss wo@cam/s` → `rtsp://u:xxxxx@ss wo@cam/s` (also from
    `Value(…,false)`); url keys and ingest errors are safe for all three
    (Backlog: a look-ahead for path tokens; and `Scrub`'s look-ahead branch
    writes `<invalid url>` instead of the scheme when the scheme is not a
    `redact.NetworkScheme`);
  - a comment line with more than 4 URLs or over 4 KiB is judged token by
    token;
  - in comments, a token that redacts to `<invalid url>` drops the rest of
    its line. When a URL is followed by a rest that does not parse and
    holds `@`, the URL may itself be the start of a password
    (`# - url: rtsp://admin:1234 5678@cam/s`, whose first token reads as a
    host and a port), so the line ends with `<invalid url>` in the URL's
    place (final review, finding 2):
    `# http://h/x is 100% up, ask ops@example.org` becomes
    `# <invalid url>`. When the URL itself hid something, the rest of the
    line is dropped after it. A comment URL that holds `xxxxx` is taken as
    masked;
  - tokens glued by a ZWSP or a U+FEFF, and the visible rows of
    `TestMaskAdversarial` (`advVisible`: an `rtsp:` without `//`, a
    passphrase under another key or in a comment that does not repeat the
    key, `old.rtmp://` in comments), are pinned as shown. A URL nested in
    another's query and a URL after `#` in a scalar were on that list until
    the final review: `redact.URL` now reads a URL inside a URL (R-T2
    above);
  - the users' password hashes stayed readable to editors (salted PBKDF2,
    600 000 iterations) until v2.0.1, which masks them.
- **R-T9's known limit.** gosrt marks the retransmissions around a key
  refresh so that, on a lossy link, a rare retransmission near a refresh
  cannot be decrypted. Backlog: report it upstream, or patch it in our
  wrapper.
- **VLC 3.0.20's SRT options** are `--passphrase` and `--streamid` (`vlc -p
  access_srt`); it refuses `--srt-passphrase` as an unknown option and
  exits. `TestSRTOutputPassphrasePlayers` passes `--passphrase` and the stream
  ID in the URL, as M3b3's VLC row does.
- `TestSRTOutputPassphraseFFmpeg` runs in the `transcode-e2e-arm64` job too (it
  needs only ffmpeg); the other M5c2a scenarios run in the amd64 `test` job.

Peers: what the M5c2a plan checked (2026-11-27, the host's ffmpeg 8.0.1 and
`osv2-ci-peers:m4a`: ffmpeg 6.1, GStreamer 1.24.2, VLC 3.0.20, with a
scratch gosrt listener that requires a passphrase and sends a 40 s TS clip
of 1000 frames), and what its scenarios proved against the server:

| Peer | Checked | Result |
|---|---|---|
| ffmpeg 8 | `srt://…?passphrase=<13 bytes>` | 1000 of 1000 frames |
| ffmpeg 8 and 6.1 | the same with the listener's `KMRefreshRate` 1024 (five refreshes in 5123 packets) | 1000 of 1000 frames |
| ffmpeg 8 | `-pbkeylen 32` | 1000 frames: the caller's key length is taken |
| ffmpeg 8 | a wrong passphrase, with `REJ_BADSECRET` | "ERROR:BADSECRET … Incorrect passphrase", exit 251 |
| ffmpeg 8 | no passphrase, with `REJ_UNSECURE` | "ERROR:UNSECURE … Password required or unexpected", exit 251 |
| ffmpeg 8 | passphrases of 79 and 80 bytes | both play |
| ffmpeg 6.1 and 8 against the server (`TestSRTOutputPassphraseFFmpeg`) | ffprobe, 5 s decoded with and without `-pbkeylen 32`, no passphrase, a wrong one, a changed one | h264 and aac; 117 to 125 frames and audio, no "corrupt"; "ERROR:UNSECURE" and "ERROR:BADSECRET" with exit 251 and no frame; the player of the old passphrase ends within 0.4 s of the edit |
| GStreamer 1.24 | `srtsrc uri=… passphrase=…` | Connects encrypted and takes every packet; decoding was not asserted (†) |
| GStreamer 1.24 against the server (`TestSRTOutputPassphrasePlayers`) | `srtsrc … passphrase=… ! tsdemux`, gstPlays' rule | Plays: both sinks get buffers within 1.2 s |
| VLC 3.0.20 against the server (`TestSRTOutputPassphrasePlayers`) | `--passphrase`, vlcPlays' rule | Plays: video and audio decoded, a dump of 10 s of each |
| host and image | `which srt-live-transmit` | Absent in both (R-T11) |

No † row was dropped.

Out of M5c2a:

| Item | Where |
|---|---|
| SRTP for RTSP over UDP and interleaved (`pkg/srtp`, SDES `a=crypto`, `AES_CM_128_HMAC_SHA1_80`), server and pull client | Done in M5c2b (R-T1), opt-in by `server.rtsp.srtp`: RTSPS without it is still interleaved only, and an `rtsps://` pull is TCP unless `transport=udp` and the SDP carries SRTP |
| MIKEY key management for SRTP (what GStreamer and MediaMTX speak) | Backlog, not in M5c2b (R-P3 of its plan) |
| Separate secret fields for inputs and pushes (`password`, `key`) | Not planned (R-T3) |
| Masking the users' password hashes in `GET /api/v1/config` | Done in v2.0.1 (R-T8's mechanism, resolved by the user's name) |
| Secrets encrypted at rest; a secrets file or environment references | Backlog (R-T7) |
| A server-wide SRT passphrase; a configured key length | Not planned (R-T5) |
| An SRT input passphrase outside the URL | Not planned (R-T3): it stays `?passphrase=`, redacted and kept by the mask like every URL secret |
| `srt-live-transmit` as a peer | Not planned (R-T11) |
| Scrubbing bare `name=value` text outside URLs in logs | Backlog: nothing logs a bare request path today (R-T2) |
| A passphrase for `cmd/osdev`'s SRT output (`cmd/osdev/main.go:938`) | Not planned: `osdev` passes no `Secure` and stays plain, as it stays without TLS |

M5c2b starts from these facts, the hand-over of the M5c2a plan. The first group was measured on 2026-11-27 with a scripted RTSP server that answers `DESCRIBE` with an SDP carrying `a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:<key>` and relays SRTP made by `ffmpeg -f rtp -srtp_out_suite AES_CM_128_HMAC_SHA1_80 -srtp_out_params <key> srtp://…`.

| Peer | Checked | Result |
|---|---|---|
| ffmpeg 8 and 6.1 | `m=video … RTP/SAVP` with `a=crypto`, `-rtsp_transport udp` | Plays (51 frames in 2 s). Its `SETUP` still offers `RTP/AVP/UDP;unicast;client_port=…`, never `RTP/SAVP` |
| ffmpeg 8 and 6.1 | the same, `-rtsp_transport tcp` | Plays: it decrypts SRTP on the interleaved channel too, offering `RTP/AVP/TCP` |
| ffmpeg 8 | `m=video … RTP/AVP` with `a=crypto` | Plays: the `a=crypto` line alone turns decryption on. ffmpeg's own SDP writer puts `a=crypto` under `RTP/AVP` |
| ffmpeg 8 | `RTP/SAVP` without `a=crypto`, the packets still SRTP | No frame decodes: the rows above are real decryption |
| ffmpeg 6.1 and 8 | `-h protocol=srtp` | `srtp_in_suite`, `srtp_in_params`, `srtp_out_suite`, `srtp_out_params`: ffmpeg is an SRTP packet source and sink for `pkg/srtp`'s own interop rows, without RTSP |
| GStreamer 1.24 | `RTP/SAVP` with `a=crypto` | Sends `SETUP` with `Transport: RTP/SAVP;…` and a `KeyMgmt: prot=mikey;…` header, ignores the SDES key, and never delivers a buffer. It speaks MIKEY only |

What follows from them, as proposals for M5c2b's own rulings:
- **The server must accept `RTP/AVP` and `RTP/AVP/TCP` in `SETUP` for a session whose SDP said `RTP/SAVP`**, or ffmpeg cannot play. The profile in `SETUP` cannot be what selects SRTP; the SDP the session was described with is.
- **An SDP with `a=crypto` makes ffmpeg decrypt on TCP too**, so one RTSPS listener cannot serve SRTP to UDP players and plain RTP to interleaved ones from the same SDP. Either every session of an SRTP-enabled RTSPS listener carries SRTP (interleaved included), or SRTP is chosen per request.
- **GStreamer cannot play an SDES SDP at all**, so turning SRTP on for the RTSPS listener takes M5c1's GStreamer RTSPS row away. That argues for an opt-in (`server.rtsp.srtp`, off by default, so M5c1's behaviour stays frozen) and for MIKEY as a named backlog item.
- **No peer serves SDES over RTSP** (ffmpeg has no RTSP server with it; MediaMTX and GStreamer use MIKEY), so the pull client is proved against our own server, `rtsptest`, and ffmpeg's `srtp://` output as a packet source.
- ffmpeg's receiver reports were not inspected. Whether an SRTP session must accept plain RTCP from its player is M5c2b's to measure; RTSP keep-alives hold an ffmpeg session open either way.
- From M5c1, unchanged: an RTSPS session refuses UDP with 461 (`pkg/rtsp/server.go:922-930`), which is the branch SRTP opens; `rtsps://` with `transport=udp` is refused at parse in the pull client.

M5c2b ruled on each of these proposals; its section follows.

M5c2b's rulings are in its plan: R-P1 (scope and exit criterion), R-P2 (the
library: `pkg/srtp` on the standard library, one suite), R-P3 (opt-in,
`server.rtsp.srtp`), R-P4 (an RTSPS connection of a server with SRTP carries
it on every session, interleaved included; the plain listener never does),
R-P5 (`SETUP`: the SDP selects SRTP, not the offered profile), R-P6 (one UDP
pair for the plain listener and the SRTP connections, and the host rule),
R-P7 (one fresh key per track, drawn at `DESCRIBE`, never shown), R-P8 (no
MKI, no rekey, ROC 0 and a first sequence number below 2^15), R-P9 (an SSRC
and a context per track, at most 8 sources each way), R-P10 (every RTCP the
server sends is SRTCP), R-P11 (only an authenticated SRTCP packet is a sign
of life), R-P12 (what the pull client decrypts), R-P13 (an `rtsps://` pull
over UDP needs SRTP in the SDP), R-P14 (failures are dropped and counted),
R-P15 (the counters), R-P16 (the API does not change), R-P17 (no
multicast), R-P18 (the parked N1, fixed in `redact` and `config`), R-P19
(proof without an SDES server), R-P20 (sizes) and R-P21 (two carried fixes:
`hub.Refuse` ignores an empty prefix, and the fake-clock helper waits for
`Run`). Each states what it costs if it is wrong.

R-P1, in full: M5c2b is done when, with `server.rtsp.srtp` on, ffmpeg 6.1
and 8 play `rtsps://` with SRTP over the interleaved channel against our
server, whatever `-rtsp_transport` says, and decode every frame with
`-xerror`; our client pulls the same stream from our server over `rtsps://`
with `transport=tcp` and with `transport=udp`, and the pulled stream's HLS
passes `conform` (the one proof of SRTP over UDP, since ffmpeg never uses
UDP for `rtsps://`); with `server.rtsp.srtp` off every earlier test passes
unchanged; a packet under a wrong key, a tampered packet and a replayed
packet are dropped and counted on both sides, and no input of any shape
panics; and no key appears in a log (debug level included), a metric, an
error, a status or an API response. R-T1's proposal (ffmpeg playing
`rtsps://` over UDP) could not be met by any peer, and was replaced after
Task 0 by a ruling the user confirmed.

Facts the code settled while it ran, beyond the rulings:

- **The pull counter's label is `stream`** (pre-flight F1), as on every
  per-stream series, not R-P15's `name`:
  `openstreamer_stream_input_srtp_dropped_total{stream,reason}`. It is
  written from the active reader's stats, so it counts from zero for every
  reader and starts again at each failover or reopen. A key that is wrong
  for every SRTP media of the source never feeds it: such an input yields no
  frame and never becomes active, and the key's failure shows only in the
  stream's `last_error` (`rtsp: read: srtp: no packet passed
  authentication`). A key that is wrong for one media while another
  authenticates does feed it: one bad track shows as a steady
  `reason="auth"` count. `reason="auth"` also counts a packet too malformed
  to carry a tag, an authentic packet of a ninth SSRC, a complete plain SR
  or RR on an SRTP track and RTCP sent as the client's own report SSRC (the
  final fix wave, below). The server's
  `openstreamer_output_srtcp_dropped_total{output="rtsp",reason}` is
  written only while `server.rtsp.srtp` is on, from 0.
- **R-P5, as built.** Its 455 row applies where the connection has no
  session yet (no `DESCRIBE`, one of another path, or one that failed); a
  `SETUP` of another path on a connection whose SRTP session exists stays
  404, as at HEAD. Either way no session runs under a key its client was not
  given. The TCP reply echoes the offered profile on every connection; on a
  plain one only `RTP/AVP/TCP` is TCP, so its bytes are unchanged.
- **A reflected report is no sign of life** (the final review's finding 1,
  a controller ruling under R-P11). SDES gives both ends one key, and a
  context unprotects what it protected itself, so the server's own sender
  reports, sent back from the client's RTCP address with the fresh index
  each carries, passed authentication and held a UDP session open. The
  server now refuses, before any context sees it, SRTCP whose sender SSRC is
  one of the session's own track SSRCs, on the RTCP socket and on the
  interleaved channel, and counts it `reason="auth"`
  (`SRTCPAuthFailures`); the pull client refuses in the same way SRTCP sent
  as its own report SSRC and counts it in `srtp_auth_failures`, and such a
  packet is not "a packet that passed authentication" for
  `rtsp: read: srtp: no packet passed authentication`. Proved by
  `TestServerSRTCPInbound` (the session times out although its own reports
  come back every 4 s), `TestServerSRTCPInRule` and
  `TestClientUnprotectHostile`.
- **Frozen exception 8** (controller ruling on the final fix wave; it
  follows the plan's seven). An empty UDP datagram on the RTSP server's RTCP
  port is ignored, whoever sent it, with `server.rtsp.srtp` on or off:
  `ProtocolErrors` no longer counts a client's punch (our own pull client
  sends one per track at `SETUP`), and `UDPStrangers` no longer counts a
  stranger's. It is no sign of life, as before. Nothing else changes with
  srtp off. Proved by `TestServerUDPEmptyDatagram`, and by `TestServerPlayUDP`
  and the SRTP pair tests, which now see no protocol error at all.
- **The host rule compares hosts, not spellings** (finding 17). With udp,
  srtp and both listeners, `listen` and `tls_listen` name the same host when
  their hosts are the same address: `""`, `0.0.0.0` and `::` are one (every
  interface), an IP address is compared in its canonical text with its zone,
  and a host that is no IP address is compared as written.
- **The pull client takes the twin reply** (finding 13). A UDP `SETUP` that
  offered `RTP/AVP` for a media with a key (ffmpeg writes its keys under
  `RTP/AVP`) and is answered `RTP/SAVP` is UDP, with no fallback to TCP; for
  a media without a key that answer stays no UDP answer.
- **Protection errors on the server.** In `WritePackets` any error of the
  protecting pass ends the session (only `ErrExhausted` can happen). In
  `WriteRTCP` only `ErrExhausted` does: bytes that are no RTCP packet, which
  HEAD sent as they were, and a ninth SSRC are refused with an error and the
  session goes on. An authentic SRTCP packet of a ninth SSRC from a player is
  counted in `ProtocolErrors` and is no sign of life.
- **The server's UDP pair is consecutive** (RTP even, RTCP the next port):
  ffmpeg sends its RTCP to the first `server_port` plus 1 and ignores the
  second number (Task 0). ffmpeg's 12-byte header-only RTP punch to the RTP
  port at `SETUP` is tolerated.
- **The pull client.** It reads `RTP/SAVPF` as `RTP/SAVP`, so a key-less
  media under it is skipped rather than read as plain RTP. A media whose
  `a=crypto` lines are all malformed is skipped with `SRTP suite not
  supported` (pre-flight F14), and a media unsupported for its codec keeps
  its codec reason. Its report SSRC is redrawn against every SSRC known for
  any SRTP track of the session, also after a mid-session SSRC change; a
  plain session draws once, as at HEAD.
- **`pkg/srtp`.** A sender whose sequence number would be estimated below
  ROC 0 is refused with `ErrMalformed` and no state moves (Task 2's review
  found it adopting ROC 2^32−1). It is proved against ffmpeg's `srtp://`
  output across a wrap (`TestFFmpegSource`, `-seq 65400 -g 1`), and against
  RFC 3711's Appendix B vectors byte for byte. A protected packet costs one
  allocation of 512 B, `cipher.NewCTR`'s stream: a counter loop over
  `Block.Encrypt` would avoid it but loses the vectorised CTR.
  `BenchmarkProtectRTP` (1212-byte packets) measured 1.75 to 2.86 µs and
  1 allocation per packet on the host's Ryzen 7 3750H (423 to 691 MB/s).
  The server protects a batch where `WritePackets` marshalled it, each
  packet followed by the room of its tag, so SRTP adds no second buffer a
  batch (the final fix wave), and an inbound interleaved SRTCP frame is
  unprotected into one scratch buffer a connection.
- **Listeners on a failed start.** `rtsp.Server.Serve` and `ServeTLS` on a
  closed server, and those whose UDP pair fails to bind (the final fix
  wave), close the listener they were given, and a `server.New` that
  fails after `startRTSPBoth` closes the RTSP listeners its `Serve` had not
  taken. That leak, not a port race, was what made `TestServerBindFailure`
  fail (5 of 14 runs at HEAD).
- **R-P18, as built.** The whole-value rule also hides a nested secret that
  holds white space that is not ASCII (a no-break or an em space), and
  `settle` judges the whole with its trailing ASCII white space first, then
  trimmed. A value that holds a control character keeps the token view (rule
  4), which is in the Backlog.
- **R-P21, as built.** `pipeline`'s fake-clock helper `stepTo` waits until
  `Run` is idle and no attempt owes an item, before each step (500 of 500
  runs twice, the second under load); `TestSetInputsKeepsActive` had passed
  at HEAD only by a late step, and its input C's keys moved to phase 15.
- `TestSRTPFFmpeg` runs in the `transcode-e2e-arm64` job too (it needs only
  ffmpeg); the other M5c2b scenarios run in the amd64 `test` job.

Peers: what the M5c2a hand-over measured (above), and what M5c2b's Task 0
measured on 2026-11-27 with a scratch responder that relays ffmpeg's
`srtp://` output, against ffmpeg 8.0.1 (host) and ffmpeg 6.1.1
(`osv2-ci-peers:m4a`), the same on both unless said:

| # | Question | Result |
|---|---|---|
| P1 | What ffmpeg sends back on an SRTP session | Plain RTCP only, never SRTCP. Over UDP: per track at `SETUP` an 8-byte RR to the RTCP port and a 12-byte header-only RTP packet (`pt=0`) to the RTP port, then a 76-byte RR+SDES every 7 to 10 s, the first at about 6.6 s. Over TCP: nothing |
| P2 | An RTSP request at least every half timeout over UDP (`timeout=4`) | Yes: `GET_PARAMETER` every 2.00 to 2.05 s |
| P3 | Plays on with SRTCP sender reports | Yes, and it authenticates them: the LSR of its RRs is the SR's NTP middle. A plain SR is dropped with `HMAC mismatch` and playback goes on |
| P4 | Plays with a reply profile of `RTP/AVP` under an `RTP/SAVP` SDP | Yes, over `rtsp://` (302 and 309 video frames, exit 0) |
| P5 | ffmpeg 6.1's RTP muxer takes `-seq` | Yes, as ffmpeg 8's |
| P6 | UDP over `rtsps://` | **No.** With `-rtsp_transport udp`, `tcp` or none, the `SETUP` of an `rtsps://` URL offers `RTP/AVP/TCP;unicast;interleaved=…`. It plays interleaved SRTP (exit 0) |
| P7 | One key per track | Yes. With the audio media given the video key, audio reads 0 packets and ffmpeg never ends: it waits past `-t` until killed |

What follows from it: ffmpeg rows over `rtsps://` are interleaved rows, on
6.1 and 8, and SRTP over UDP is proved by our client against our server
only; the server's UDP pair must be consecutive; every ffmpeg peer test
carries its own deadline and kills the process at it, since with a wrong
key ffmpeg hangs. Not peers: VLC 3.0.20 in the image has no RTSP, MediaMTX
and GStreamer speak MIKEY, and no peer serves SDES over RTSP, so the pull
client is proved against `rtsptest`, our own server, and transitively
against ffmpeg (R-P19).

Out of M5c2b:

| Item | Where |
|---|---|
| MIKEY key management (GStreamer, MediaMTX) | Backlog |
| `AES_CM_128_HMAC_SHA1_32`, AES-256, AES-GCM suites; MKI; rekey; a non-zero key derivation rate | Backlog (R-P2, R-P8) |
| SRTP on the plain RTSP listener | Not planned (R-P4) |
| `auto` trying UDP on `rtsps://` | Backlog (R-P13) |
| SRTP chosen per stream or per request | Not planned (R-P4) |
| `logging.Scrub` judging the rest of a line | Backlog, the existing `logging` row (R-P18); M6.1's final fix wave reads past a token whose authority is open only (`redact.Ahead`), to the last `@` of its line |
| The five costs of R-P18's rule (a bare mask under a `url` key that is retyped after an edit; prose before a URL; a tab outside a `url` key; a tail that reads as a clean continuation; a URL after a `#` in a fragment value) | Backlog |
| A GStreamer row with SRTP on | Not planned: it cannot play (R-P3) |

What M6 starts from is the M5c2b plan's "Hand-over: M6": the hub sees no
SRTP; a key is handed out at `DESCRIBE`, so an RTSP play token must be
checked there as well as at `SETUP`; SRTP is a server key, not a stream
key; and `rtsp.ServerSession.SRTP()` tells a session record whether it is
SRTP.

M5d's rulings are in its plan: R-D1 (scope and exit criterion), R-D2 (the
four fields beside `url`, and no `params`), R-D3 (where `program` and
`pids` apply: the MPEG-TS inputs, refused elsewhere), R-D4 (selection in
the demuxer, and no PAT rewritten), R-D5 (an absent or dropped program
fails the input), R-D6 (PAT and PMT changes), R-D7 (`pids`, an allowlist of
the program's elementary streams), R-D8 (headers go to the input URL's host
and port only), R-D9 (the headers' grammar and caps), R-D10 (header values
are write-only, and a mask resolves against the input with the same URL),
R-D11 (headers in the config's comments), R-D12 (`timeout_sec`), R-D13
(live edits), R-D14 (no leak by construction), R-D15 (the API) and R-D16
(the two fixtures). Each states what it costs if it is wrong.

Facts the code settled while it ran, beyond the rulings:

- **R-D5, as built.** An input with `program` set fails at once when the
  first complete PAT lacks the program, also when a later PAT version
  would add it: the pipeline's retry is what picks it up later. The text
  lists at most 16 programs, ascending (`… (it lists 101, 303)`, then
  `, …`). Failover moves on; a passive UDP input retries at the backoff
  cadence. An SRT listener input fails too, rather than dropping the
  publisher and waiting for the next one (Task 7, a ruling: waiting ends
  in the start or stall limit with that limit's text, which R-D5 rejects).
  A PAT that shrinks under one version drops its higher sections (Task 1's
  review). The status lists no source's programs otherwise: they are in
  `last_error` only.
- **`pids`, as built.** PIDs are decimal: the config's number rule refuses
  `0x100`. A listed PID absent from the program's current PMT is the TS
  reader's stat `pids_absent`, present only when `pids` is set, a gauge of
  the current reader: read at the open and at each PMT generation, never
  summed over the readers a file loop, an SRT listener or an HLS run has
  retired, and absent while there is none. A PMT that keeps no listed
  stream holds the last value until the stall rule ends the reader. The
  supervisor writes one debug line when an input becomes active with any
  (`stream: listed pids absent from the PMT`, with the input's index and
  the count, never a PID or a URL). The stat is in neither the status nor
  the metrics. A selection of the audio PID alone starts its timeline at
  the first audio PTS, so its timestamps are offset from a full demux's.
- **HLS.** `program` and `pids` apply to the variant playlist's TS
  segments; the audio rendition is not filtered; a segment with an
  `EXT-X-MAP` fails the input with `program and pids need MPEG-TS
  segments`, at open or in a later run, before its init segment is
  fetched.
- **Headers on the wire.** Hosts are compared by ASCII case only (Task 5's
  review: `strings.EqualFold` folds `σ` with `ς` and the Kelvin sign with
  `k`, which net/http dials apart). A redirect or a playlist URI to
  another host or port, or an `http` URI under an `https` input, gets no
  header, so an origin whose segments live on another host that needs the
  same header does not play (Backlog). `headerTransport` refuses a name
  that is no token and a value with a control byte before anything is
  sent, with a text that quotes neither, since a transport that is not
  `*http.Transport` checks nothing and Go's quotes an invalid name.
- **Header errors and the operator's caution.** No error quotes a value.
  A refused name is quoted only when it is a token of at most 64 bytes:
  `spec.HeaderField` applies the rule itself, since `server.PutStream`
  runs `Unmask` before `Validate`. Header names are never secret: a bare
  secret of at most 64 bytes pasted into a name's place is a valid token,
  is stored as a name and shown in the clear; one over 64 bytes, or with a
  byte outside `tchar`, is never quoted. `spec.Decode` maps a type error
  under `headers` to the fixed text `spec: decode: inputs: headers must map
  names to strings` (Go 1.27's `UnmarshalTypeError.Field` carries the map
  key, a header name). `Validate` refuses a value that is the mask, and
  one of whose space- or tab-separated words is (`Bearer xxxxx`, `holds
  the redaction mask as a word`; the final review). `Unmask`, which runs
  before `Validate`, refuses an
  input of more than 16 headers whose masks stand for nothing once, with
  `Validate`'s text, rather than once per mask.
- **`timeout_sec`, as built.** Its error is `want 0 to 300` (0 is the
  default 10 s), and the OpenAPI minimum is 0. The start limit is per
  attempt: an attempt in flight keeps the limit it started with, and its
  failure text names that limit. An HTTP reader's own response-header
  budget equals the start limit when `timeout_sec` is unset (both 10 s) or
  over 10 s. Its timer starts after the attempt's start deadline is set,
  so it never fires before it: an open error that arrives at or after the
  deadline is the start timeout (the final review), and a silent HTTP
  origin's failure names the start limit (`start timeout (10s)` by
  default) whichever timer fires first
  (`TestInputOptionsTimeout`, `TestPipelineOpenErrAtStartDeadline`; a passive
  input's open error keeps its own text). A
  `timeout_sec` edit alone keeps the input, its reader and its retry
  state, and keeps a one-at-a-time
  failover search going (Task 4's review); it applies at the next open, and
  an `input N:` error stays in `last_error`, since it still names a live
  input. A reader's budgets are the larger of its default and
  `timeout_sec`: an `Env.HTTP` client's own longer or unlimited timeouts
  are never shortened (0 stays unlimited), a client with a nil `Transport`
  is lengthened through a clone of `http.DefaultTransport`, and a dialer is
  replaced only on a transport `NewHTTPClient` made, so a custom dialer is
  kept (documented on `Env.HTTP`).
- **`ingest.Input` in logs.** It formats as `Input(<redacted URL>, 2
  headers)`. `json.Marshal` of an `ingest.Input`, and slog's JSON handler
  of a slice of them, write the exported URL with its password, as
  `json.Marshal` of any URL does; headers are hidden in every form. Inputs
  compare with `Equal` or `SameSource`: `reflect.DeepEqual` is false
  whenever `Headers` is set.
- **The config editor** (Task 6). Every scalar under a `headers` key is
  masked, the names excepted, and a comment beside the key, after its flow
  mapping or after the opening brace on the key's line is hidden whole. In
  a comment, rule (a) hides what follows `headers` and its `:` or `=`, and
  rule (b') hides the value of a lone `name: value` or `name = value`,
  commented out once or more (`# # X-Api-Key: …`, `# - - Cookie: …`), whose
  name has no `_` and holds a `-`, is `Cookie`, or is a secret-like name
  other than the bare `key`. Both apply only where yaml.v3 starts a comment
  (a line's start, after a blank, a flow indicator, a closing quote, or a
  directive), so a URL fragment such as `#a-b=c` is no comment. The pinned
  costs, shown as written: a one-word name with no secret-like part
  (`# Custom: …`, `# Accept: …`), a commented flow line
  (`# {X-Api-Key: …}`), a value on a comment line of its own (`# Bearer …`
  under a commented `headers:`), and a comment the parser drops inside a
  flow collection that only the line before marks as a header's
  (`Authorization: [ # …`, `{ # …` on the line after `headers:`, and
  `? headers` then `: { # …`). `# password: x`, `# token = x` and
  `# X-Anything: x`, which are no headers, show the mask (frozen exception
  4). An entry without a `url` scalar never resolves a header mask, and
  `config.Unmask`'s refusals, one per masked header, are capped at
  `MaxErrors`.
- **Segment retention (the final review; a frozen-behaviour exception).**
  A segment that leaves the live window is no longer listed but stays
  served by URL, with the init it needs, for its duration plus the longest
  total duration of a window that held it, counted from its eviction on the
  packager's clock (RFC 8216 §6.2.2); until then an evicted segment was 404
  at once. One store serves HLS-TS, ABR HLS-TS, CMAF HLS and DASH, so all
  four have it. Eviction counters and media sequence numbers are unchanged.
  The evicted segments are purged by time at the next segment, and also,
  oldest first, while they hold more than twice the oldest one's grace of
  media: the grace is media time spent on the wall clock, so an input read
  faster than real time (`pace=0`) would otherwise multiply the store's
  memory. At real time the second rule never fires and the store holds
  about one grace of media beyond its window, roughly twice the window;
  at any speed, at most two graces (`TestStoreRetention`,
  `TestStoreRetentionFast`, `TestHTTPRetention`).
- **The hub sees one program.** `TestProgramThroughPipeline` found the hub
  writing from the program's first video frame: the one audio frame
  before it is not written.
- `TestInputOptionsFFmpeg` runs in the `transcode-e2e-arm64` job too (it needs
  only ffmpeg, so apt's ffmpeg on arm64 is the two-program source); the other
  M5d scenarios run in the amd64 `test` job.

Peers: what the M5d plan measured on 2026-11-29 with the host's ffmpeg
8.0.1, and what Task 1 measured with ffmpeg 6.1.1 in `osv2-ci-peers:m4a`:

| # | Question | Result |
|---|---|---|
| P1 | Does `-program` write several programs? | Yes, on 8.0.1 and 6.1.1 alike: `ffmpeg -i a.ts -i b.ts -map 0:v -map 0:a -map 1:v -map 1:a -c copy -program program_num=101:title=one:st=0:st=1 -program program_num=202:title=two:st=2:st=3 -f mpegts out.ts` gives programs 101 and 202, PMT PIDs 4096 and 4097, streams 0x100/0x101 and 0x102/0x103, PCR PIDs 256 and 258. On 6.1.1, P1's output from the committed inputs is byte-identical to the committed `mpts_2prog.ts` (md5 `91841c49e6e06e0cd43ad2d0d8565f37`) |
| P2 | `-mpegts_service_id` | Sets the first service's ID only; `program_num=` is what numbers each program |
| – | ffprobe 6.1.1 on the committed `mpts_2prog.ts` | The same programs, PIDs and packet counts as ffprobe 8 (150 and 283, 150 and 260) |
| – | `gen.sh`'s tone command on 6.1.1 | Runs, but its AAC encoder writes other bytes than 8.0.1's; the committed `h264_640_tone.ts` is the host's |

What follows from it: the PIDs of a live ffmpeg feed are the same on 6.1
and 8; the ffmpeg row (`TestInputOptionsFFmpeg`) selects by `program` alone all
the same, and the `pids` rows (`TestInputOptionsPIDs`) use the committed
fixture. Each program of `mpts_2prog.ts` is its source clip's elementary streams
byte for byte, and the two programs differ in both tracks. Not peers: VLC and
GStreamer do not send an MPTS.

Out of M5d:

| Item | Where |
|---|---|
| `params` | Not coming back (R-D2) |
| Headers sent to another host (a CDN's segment host); a cookie jar | Backlog (R-D8) |
| A raw PID filter for a source without a usable PMT | Not planned (R-D7) |
| `program` chosen by service name (SDT) | Backlog |
| `program` and `pids` on an HLS audio rendition | Backlog (R-D3) |
| A per-input stall limit, retry interval or fail-back hold | Backlog (R-D12) |
| An edit of `program`, `pids` or `headers` without a reconnect | Not planned (R-D13); a `timeout_sec` edit does not reconnect |
| A commented-out header whose name is one word with no secret-like part (`Custom`) | Backlog (R-D11) |
| The programs a source lists, in the status | Backlog; today they are in `last_error` when the chosen one is absent |
| `osdev` flags for the four fields | Not planned |
| Skipping certificate verification for an `https` input (v1's `insecure_tls`) | Backlog |

What M6 starts from is the M5d plan's "Hand-over: M6": an input is
`spec.Input` in a document and `ingest.Input` at run time, and a template
that fills inputs fills all five fields, its headers masked and resolved
by `spec.KeepHeaders`; a mask resolves against the same URL only, so a
template's masks resolve against the stored template before
instantiation; an auto-published RTMP stream takes `timeout_sec` and none
of the other three; webhooks and session records are built from
`Redacted()` and never carry a header; the hub sees one program; and
`Pipeline.SetSources` is the input edit.

M6 is split in five sub-milestones, each with its own plan
([the split](superpowers/plans/2026-11-29-m6-split.md)): M6.1 (the VOD
library), M6.2 (DVR and timeshift), M6.3 (webhooks), M6.4 (sessions and
tokens) and M6.5 (templates and auto-publish). They merge in the order
M6.1, M6.3, M6.4, M6.2, M6.5.

M6.1, the VOD library ([plan](superpowers/plans/2026-11-29-m6-1-vod.md),
done): named mounts of host directories in the config file (`vod:`), an
API that lists, uploads, deletes and serves their files raw
(`/api/v1/vod/`), and inputs written `<vod_name>://<path in the VOD>` that
always loop, read MP4, MOV, M4V and TS, can never leave their mount, and
are the only file input: a bare path and a `file://` URL are refused with
an error that names the mounts. Proved by `TestVODContainers`,
`TestVODFFmpeg`, `TestVODEscapes`, `TestVODRefusal`, `TestVODLibrary`,
`TestVODLiveEdits` and `TestVODRoundTrip`, with the vod, fmp4, redact,
ingest, config, api, stream and server suites.

M6.1's rulings are in its plan: R-V1 (scope and exit criterion), R-V2 (the
`vod` section, and the system-directory guard), R-V3 (names, and the
reserved schemes), R-V4 (the input, and the one path rule), R-V5 (never out
of the mount: `os.Root`, and the whitelist that maps an escape to "no such
file"), R-V6 (the only file input), R-V7 (local files for tools and
harnesses: `ingest.ParseDev`/`OpenDev`), R-V8 (always looped, paced, one
epoch per pass), R-V9 (MP4, MOV and M4V: the in-place sound-entry patch,
timing, bounds), R-V10 (TS), R-V11 (live edits), R-V12 (the API, and the
raw-read bound), R-V13 (uploads), R-V14 (ETags and raw serving), R-V15
(shown as written: `redact.URLWhole`), R-V16 (the mounts in an edit, and a
delete refused by name or by identity), R-V17 (fixtures), R-V18 (no config
path inside another) and R-V19 (the e2e harness). Each states what it
costs if it is wrong.

Facts the code settled while it ran, beyond the rulings:

- **R-V16, as built: three identity rules.** A delete is refused when a
  VOD input of any stream, in any state, (a) names the target, the same
  mount and path as written; (b) reaches the same file
  (`os.SameFile(Lstat(target), Stat(input))`); or (c) is the same entry
  with neither link followed (`os.SameFile(Lstat(target), Lstat(input))`:
  a link a stream names, deleted through a second mount over the same
  directory; Task 9, accepted, since it only refuses more). An unknown
  mount or a refused path is 404 before the name rule; a `vod.ErrIO` from
  any of the stats is 503 and nothing is deleted; an input that cannot be
  stated otherwise matches by name only. Not protected: a link in the
  middle of a chain of links (only the input's first entry and its final
  file are compared), and a directory symlink that an input's path goes
  through: deleting either breaks the stream at its next pass, and it
  recovers when the link is restored. A delete racing an upload that
  creates a missing target compares names only (the identity check runs
  before `Library.Delete`, not under its mutex). The stats run under
  `server.cfg`, so a hung mount holds every edit, reload and VOD listing
  (`GET /api/v1/vod`, `…/files`) while a delete waits on it; raw file
  reads take no lock.
- **R-V18's texts.** `<key> and <key>: one contains the other (move the
  file out of the directory)`, or `(move one directory out of the other)`
  when both are directories, or `(move one of them)` when the two paths
  are the same (final fix wave); the later entry of `pathsOf` is named first
  (the config file, `server.tls.cert_file`, `server.tls.key_file`,
  `server.assets_dir`, then each `vod[i].path`), and the config file's key
  is `the config file`. The check is lexical (`filepath.Abs`, links not
  followed) and case-sensitive. A mount is marked by `namedPath.Mount`, not
  by its key's text. The upgrade note is in the README.
- **Errors, as built.** No error of `internal/vod` is an `*fs.PathError`
  or holds a host path, and `vod.Cause` strips the path wrappers from any
  error for the log. `os.OpenRoot` failing with EMFILE, ENFILE, EIO or
  ENOMEM is `vod.ErrIO` too, not "the directory cannot be opened". The API
  answers a permission error with 503 `unavailable` (`the server has no
  permission for this VOD path`: a server-side misconfiguration, not the
  role refusal's 403), and a missing listing directory with `no such VOD
  directory`. An input's open reasons are fixed: `no such file`, `not a
  regular file`, `permission denied`, `the file system failed`, `the
  directory of the mount cannot be opened`, else `the file cannot be
  opened`; a demux failure reads `ingest: vod: <url>: ingest: mp4: fmp4:
  file: …`. `last_error` carries the pipeline's prefix: `input 0:
  pipeline: open: ingest: vod: movies://a.mp4: no such file`, and
  `pipeline: read:` when the next pass of a running reader fails. A
  `vod.ErrIO` is logged by `stream: input failed` at warn with `cause`.
- **The file-input refusal.** `ingest.Parse` refuses a URL without `://`,
  one whose text before `://` is `file` in any case, and, after
  `url.Parse`, any URL whose scheme is `file` (`file:/a.ts?x=://`, Task
  10b's review). A bare path with a later `://` is refused as `unsupported
  scheme ""`, as at HEAD, without `ErrFileInput`. `stream.Check` runs the
  mount check before `ParseInput`, so an input with a bad option and a
  missing mount reports the mount. `TestDevOnlyInTools` also flags a
  `parseURL`, `parseInput` or `openInput` called with `true` outside
  `dev.go`.
- **Reading MP4, as built.** `decodeBox` refuses nesting beyond 16 levels
  and more than 1024 occurrences of recursing box types in one box before mp4ff decodes
  it, for every caller (HLS fMP4 pull too: mp4ff's recursion was a fatal
  stack overflow on a hostile init). An empty parameter set in an
  `avcC`/`hvcC` is skipped (a pre-existing panic of the fragment demuxer).
  A fragmented file whose `moov` holds samples (ffmpeg's `frag_keyframe`
  without `empty_moov`) reads them first with the progressive cursors;
  fragments are merged by DTS while a track holds at most two fragments
  and 64 MiB, beyond which frames come in arrival order and
  `FileStats.FragmentOrderOverflow` counts them; explicit `tfhd` base
  offsets, which count from the file's start, are rebased; a fragmented
  file with no sample at all fails at open. At most 4096 boxes are walked
  before the `moov` and in a fragment. `fmp4test.MatchTS` allows 4 ticks
  per frame (the TS rounds per PES; measured 2089 to 2092 against 2090 on
  44.1 kHz AAC) and ignores trailing zero bytes of a NAL unit (ffmpeg
  6.1.1 leaves one on H.265 remuxed to MP4). A `moov` with more than 64
  `trak`s is refused, and an open error lists the first 8 skip reasons
  and counts the rest (final review, finding 1: a moov of empty traks made
  an error text of hundreds of megabytes, logged and stored in
  `last_error` at every retry).
- **Equal DTS (Task 2's review, Task 7, final fix wave).** The pipeline
  paces by DTS, so a file whose DTS does not advance would loop as fast as
  the disk reads. A VOD reader's pass has done n units (its frames, and
  the steps of an MP4 that gave no frame, handed back to the floor every
  64 by `fmp4.FileOptions.IdleSteps`) and read b bytes from its file; it
  holds the next frame, or step, until `start + n × 1 ms + b / 128 MiB/s
  − 32 ms − the DTS advance of the pass`, and a pass lasts at least
  100 ms minus that advance, on the real clock (never `Env.Now`), from
  before its file is opened. A file whose DTS advances never waits; one
  that does not is read at most at 1000 units, 128 MiB and 10 passes a
  second; a file shorter than about 100 ms can loop slower than real
  time. The passes after the first open with a context `Close` cancels.
- **Shown as written.** `redact.URL` keeps HEAD's behaviour for the pieces
  of a longer text (Task 3's review found the literal rule inside it
  showed a spaced password in `Value`, `Scrub` and `config.Mask`); the
  rule is `redact.URLWhole`, used for whole fields only. Its costs: a VOD
  path with a `:` in its first segment (`movies://a:b/c.ts`) is shown as
  written by the stream, the config and the listing, but as `<invalid
  url>` in `last_error` and in the log (the `:` after it is kept since the
  final fix wave); an input refused for a `%` or a `\` is shown as
  `<invalid url>` in its 422; a path whose last segment is exactly the
  mask `xxxxx` reads as a mask on a write (it is no VOD path anyway: it
  has no file type).
- **The token walk (final fix wave, findings 2 to 4).** `logging.Scrub`
  keeps a token's own bytes when `redact.URL` hides nothing new in it, so
  a log line, `last_error`, `load_errors` and a 422 show a VOD URL as
  written (`movies://tập/a.mp4`, not `movies://t%E1%BA%ADp/a.mp4`); a
  token it only re-spelled (an upper-case scheme, an escape) keeps its
  spelling too. `redact.Ahead` closes the pre-existing spaced-userinfo
  leak: a token whose authority is open (no `/`, `?` or `#`, and no `@`
  or one `redact.URL` cannot read) followed on its line, before the next
  token, by an `@` is read through the last such `@`: `Scrub` writes
  `<scheme>://xxxxx@` and judges what follows with `redact.URL`
  (`rtsp://tok en@cam/s?token=abc` → `rtsp://xxxxx@cam/s?token=xxxxx`),
  `redact.Value` and a plain `config.Mask` scalar give the bare mask, and a
  config comment already ended with `<invalid url>`. Its cost: a URL of a
  host alone followed on its line by an `@` (`rtsp://cam failed, mail
  ops@example.org`) loses what lies between them. A token with a path, a
  query or a userinfo it reads has no look-ahead, so R-P18's objection to
  judging the rest of a line does not apply.
- **The API, as built.** The raw-read bound is a counted wait with a user
  map that holds only users with a read running; a `HEAD` holds a place
  for its call. A served file's read or seek error is answered with a
  fixed text and logged through `vod.Cause` (Task 6's review: the 416 of
  a failed ranged seek showed the host path), which also fixed the same
  pre-existing exposure in `GET /api/v1/assets/{name}`; the wrapper costs
  raw VOD and asset downloads Go's sendfile path. The mounts list and the
  listings read the mounts and the refs together under `server.cfg`, so
  they wait for an apply in progress.
- **The manager, as built.** A running stream that the edit does not
  touch, on a mount the edit removes, is judged by the mount rule alone,
  not a whole `Check`, so it is never refused for something else. An edit
  that renames a mount and the stream's input together can cost that
  input one failed pass (the mounts are stored first). Store-first is
  pinned by a `slog.Handler` that records the mounts when a supervisor's
  logger is derived inside `m.start`.
- `TestVODFFmpeg` runs in the `transcode-e2e-arm64` job too (it needs
  only ffmpeg); the other M6.1 scenarios run in the amd64 `test` job, about
  45 s with `-race`.

Peers: what the M6.1 plan measured on 2026-11-29 with the host's ffmpeg
8.0.1 and mp4ff v0.52.0, remuxing `h264_aac.ts` and `h265_aac51.ts` with
`-c copy`, and what its reviewer and Tasks 2 and 11 measured with ffmpeg
6.1.1 in `osv2-ci-peers:m4a`:

| # | Question | Result |
|---|---|---|
| P1 | MOV audio | `ftyp qt  `, a `wide` box, `mdat` before `moov`. `mp4a` is a QuickTime sound description **version 1** (167 bytes) holding `wave` { `frma`, `mp4a`, `esds`, a terminator box of size 8 } and a `chan` box; `minf` has a second `hdlr`. `mp4.DecodeFile` fails on it: `non-matching children box sizes, parentSize=167`. The same for H.265 with `-tag:v hvc1` |
| P2 | MP4 and M4V | `ftyp isom` and `ftyp M4V `; `mp4a` version 0 with `esds`; mp4ff decodes both. Video `elst`: an empty edit of 21 (movie timescale 1000), then media time 7200 (two frames of B-frame delay at 90000); audio `elst`: media time 0 |
| P1, P2 on 6.1.1 | The same commands | The same structures and the same mp4ff failure. After R-V9's in-place patch every `trak` decodes, `Esds` object type 0x40, AudioSpecificConfig `1190` (H.264 clip) and `1230` (H.265 clip). All five remuxes of `TestVODFFmpeg` pass `MatchTS` on 6.1.1, the H.265 MOV only with the trailing-zero rule above |

Out of M6.1:

| Item | Where |
|---|---|
| MKV, WebM, AVI, FLV, MPEG-PS and other containers; `.m2ts`/`.mts` (192-byte packets) | Backlog |
| Audio other than AAC in MP4 (MP3, AC-3, Opus) | Outside §2's codec scope: skipped with a reason |
| A start offset, seeking, or playing once (no loop) | Not planned (the user's decision: always loops) |
| A playlist of several files in one input | Backlog |
| Edit lists beyond the first media time and the leading empty edits | Backlog (R-V9; counted as `edits_ignored`) |
| `#` in a VOD path | Backlog: the first relaxation of R-V4 |
| Renaming or moving files, creating or deleting directories through the API; a recursive listing or search | Backlog |
| Read-only mounts, per-mount quotas | Backlog |
| Resumable uploads (ranged `PUT`) | Backlog |
| VOD events for webhooks | M6.3 may add them on its bus |
| VOD support in `osdev` (it keeps local files, R-V7) | Backlog |

What M6.2 to M6.5, M6b and M6c start from is the M6.1 plan's "Hand-over":
a file is a VOD input, `<mount>://<path>`, checked by `vod.CheckPath` and
opened through `os.Root`, and nothing else in the server reads a local
media file; an edit is a `stream.Set` (streams and mounts) that
`Manager.ReplaceSet` takes whole; M6.2 appends `dvr.dir` and M6.3
`webhooks.file_root` to `config.pathsOf`, each with its rows in
`TestCheckPaths`; a scenario's file source is `fixtureSource` or `scratchURL`,
and `internal/e2e/main_test.go` exists; the VOD routes are API reads under
Basic auth that open no play session, and M6.4's `token` role is to get
403 on them; the console never sees a host path and has 8 raw reads per user.

M6.3, webhooks and the event bus
([plan](superpowers/plans/2026-11-29-m6-3-webhooks.md), done): the server
publishes its lifecycle (20 event types: `server.*`, `config.*`, `tls.*`,
`stream.*`, `input.*`, `transcoder.*`, `push.*`, `webhook.test`) as
version-1 JSON on an in-process bus that never blocks its caller, and
delivers it to the targets of the config's `webhooks` section: HTTP
receivers (batched, retried with backoff up to `max_attempts`, optionally
HMAC-signed, custom headers, every secret write-only) and JSON-lines files
inside the root directory the server started with, rotated by size. v2
uses its own event names only; the README lists every v1 name, kept,
renamed or dropped (X4). Proved by `TestWebhooks` (`HTTP`, `File`, `Failover`,
`Filters`, `HungReceiver`, `NoLeak`, `WriteOnly`, `TestRoute`, `Shutdown`
and `EveryKindPublished`), with the events, webhook, config, pipeline,
rtmppush, stream, api and server suites; R-W1.4's file containment is
proved by `internal/webhook/file_test.go` (`TestFileOutsideRoot`,
`TestFileSymlinkEscape`, `TestFileProtected`, `TestFileRotate`),
`file_unix_test.go` (`TestFileNotRegularFIFO`) and
`internal/server/webhooks_test.go` (`TestApplyRefusesProtectedTargets`).
`TestREADMEListsEvents` keeps the README's event table equal to the
declared events.

M6.3's rulings are in its plan: R-W1 (scope and exit criterion), R-W2 (the
bus: stamp and non-blocking send under one mutex, so `seq` is the
delivery order), R-W3 (an event is one declaration), R-W4 (the JSON,
version 1, and its versioning rule), R-W5 (the event list and the v1
names), R-W6 (no leak by construction: the data's field types), R-W7 (the
config section), R-W8 (write-only secrets: header masks bound to the URL,
the secret to the URL's origin), R-W9 (the file target: the started root,
containment three times, rotation), R-W10 (HTTP delivery; amended on
2026-11-30 by the user's decision: a batch gets at most `max_attempts`
attempts, 0 or absent meaning 20, an explicit value 1 to 1000, on HTTP and
file targets alike; `Retry-After` is not honoured and the backoff has no
setting), R-W11 (queues and the guarantee: at least once while running,
at most once across a restart), R-W12 (live edits; nothing waits on a
worker), R-W13 (filters), R-W14 (metrics; the drop reason `attempts`
added with the cap), R-W15 (the API), R-W16 (a bounded shutdown of 2 s),
R-W17 (the pipeline's and the pusher's event seams) and R-W18 (a webhook
URL is shown as its origin). Each states what it costs if it is wrong.

Facts the code settled while it ran, beyond the rulings:

- **The attempt cap, as built (Task 10x).** A failed batch is retried as
  it was: it can shrink, never grow, so an event gets at most
  `max_attempts` attempts in its batch; this supersedes Task 5's decision
  6, under which a retry re-pinned up to `batch_max`. A `batch_max`
  lowered by an edit shrinks the retry, and the events left out start
  with no attempt. The tries belong to the queue and carry across every
  edit: a batch at 19 of 20 gets one attempt at a corrected URL, and a
  head that already failed a lowered `max_attempts` is dropped without
  another attempt. After the last attempt the batch is dropped
  (`dropped{attempts}`), `last_error` stays, and the next batch waits the
  backoff, which only a success or an edit of the target (a new worker)
  resets (so `max_attempts: 1` on a dead target does not spin). A
  cancelled attempt, or a stale worker's, counts no try. With the defaults a batch is dropped after about 14 minutes of
  backoff plus its timeouts.
- **Rejections and the stop (Task 5).** A rejected batch (400, 413, 415,
  422) is dropped at once and also counts `failures{status_4xx}` and sets
  `last_error`, since it was a failed attempt. In the stop, a failed
  attempt ends the worker instead of retrying with no backoff, and what it
  held is counted `shutdown`; a `Handle` or `Test` after the stop is
  counted `shutdown` too. A new target's queue counts as empty before its
  first event, so its first events wait `batch_wait` whether or not the
  worker had started; the worker waits `batch_wait` after any event that
  found the queue empty (a flag set by the push, Task 5's third round).
  A worker that returns passes the queue's wakeup on (`defer q.notify()`),
  since a stale worker may have taken the next generation's (Task 5's
  first round).
- **Shown, as built.** A file target is shown in the status, the logs (the
  key `origin`) and every error by its path relative to the started root,
  and by its base name when it lies outside that root, never by a host
  path (F4). `config.reload_failed` and `tls.reload_failed` name the
  config file as `the config file` and the TLS files by their keys
  (`server.tls.cert_file`, `key_file`), in every form the error spells
  them (as given, absolute, links resolved), while the status and the log
  keep the paths (Task 9's review). An event's `url` is
  `spec.RedactURL`'s text, byte for byte the stream status's (Task 1's
  review). `tls.reloaded`'s `names` are the certificate's DNS names, IP
  SANs included, as the status shows them.
- **The file sink, as built (Task 6).** An entry that is neither a regular
  file nor a symlink is refused at the `Lstat`, before any open; a symlink
  goes to the non-blocking open and the `Stat` after it. A target equal to
  the root is outside it. The config's temporary names are refused by
  base name. A rotation is refused when the target or any rotation name is
  the same file as a protected one. A failed `Close` after the write is a
  failure, so the batch is sent again. Two writers of one file can leave
  an empty line (a cut-line check that sees the other's write half done;
  no `flock`): one target per file is the documented rule, and a
  symlinked directory inside the root can alias two targets onto one file
  (the config compares paths as written). `O_NONBLOCK` cannot be proved
  necessary on Linux, where an `O_RDWR` open of a FIFO never blocks.
- **Event semantics, as built (Tasks 2 and 7).** `Previous` is meaningful
  only with `Switched`. An input's `AfterEOF` mark is cleared only by a
  failure. `transcoder.started`'s `spawns` counts per child and per
  generation. `push.connected` comes again at each republish, a codec
  change included, and push events stop once the generation's context has
  ended. `stream.started` is not ordered against `stream.deleted`: a
  delete within microseconds of the start can put `stream.started` and
  `stream.stopped` after `stream.deleted`. `server.started` precedes every
  loaded stream's `stream.started`. `Publish` copies the data's slices (a
  nil one encodes as `[]`), and a zero `Kind` is counted dropped.
- **The server, as built (Task 9).** The bus and the service are created
  before the TLS load and the binds. The stop ends the bus before the
  service (R-W16); a test cannot tell the reverse order apart without a
  seam inside the bus, so that one mutant survives. A test event dropped
  at once is 503 `unavailable`.
- **The scenarios (Task 10).** `TestWebhooks/Failover` builds its two-input
  stream by a live edit, since the file input always wins the start;
  `HTTP` proves one `input.active` across a loop by a second epoch on the
  hub (a VOD input loops inside its reader; `TestLoopingInputOnce` covers
  the reopen after `io.EOF`). `HTTP`, `Failover`, `NoLeak` and
  `Shutdown` run a file target beside the HTTP one, and the file holds
  exactly the receiver's ids, in order.
- An SRT `streamid` of the form `publish:live/<key>` is shown unredacted
  by the URL rules (before M6.3 too): M6.5, which routes by `streamid`,
  must redact publish keys there. Closed in M6.5 (R-TP12): `internal/redact`
  hides the key of a `publish:` or `read:` resource, and of an
  access-control ID with `m=publish`, cut to its first 2 characters as an
  RTMP key is.

Peers: none. The receivers are in-process `httptest` servers on
127.0.0.1:0, and the file targets write into `t.TempDir()`.

Out of M6.3:

| Item | Where |
|---|---|
| A queue that survives a restart (disk spool) | Backlog (R-W11) |
| `Retry-After` honoured; a per-target backoff setting | Backlog (the user chose `max_attempts` only, 2026-11-30) |
| Client certificates (mTLS), OAuth, secret rotation | Backlog |
| A per-target delivery counter | Backlog (R-W4) |
| Rotation by time; compression of rotated files | Backlog (R-W9) |
| The webhook URL's path hidden in the config text | Backlog (R-W18) |
| A test that proves the stop ends the bus before the service | Backlog (needs a seam inside the bus) |
| `flock` for two writers of one file; an alias check through symlinked directories | Not planned: one target per file |
| An event stream for the console (SSE or WebSocket over the bus) | Done in M6b: `GET /api/v1/events`, Server-Sent Events from `internal/eventfeed`, the bus's second handler (R-CN12) |
| Per-frame events (losses, packager errors) | Not planned: they are metrics (R-W5) |
| v1's `metadata` merged into payloads | Not planned |
| Webhook CRUD routes | Not planned (R-W15) |
| v1 event-name aliases | Not planned (X4) |
| Session, publish, runtime-stream, recording and VOD events | M6.4, M6.5, M6.2 (the plan's hand-over) |
| The containment of `webhooks.file_root` against `dvr.dir` | M6.2 adds `dvr.dir` to X9's check (X11) |

What M6.4, M6.2, M6.5 and M6b start from is the M6.3 plan's "Hand-over":
an event is one declaration in `internal/events/types.go` (R-W6's field
types, `events.RedactURL` for a URL, `events.ErrorOf` for an error, each
new `plain` field in `TestPlainFieldsReviewed`), one row in the README's
event table (`TestREADMEListsEvents`) and one publish call with a test
that sees it (`TestWebhooks/EveryKindPublished`); no config change is needed,
since the `events` filter accepts a declared type and its family at once.
The streams reach the bus through `stream.Env.Events` and the server holds
it as `s.bus`; `Publish` never waits and is safe from any goroutine, and
the envelope's `stream` must be a valid stream name or the event is
dropped. M6.4's events are `session.started` and `session.ended` (X7),
with no token value in them, and it appends `tokenSecretKey` to `mask.go`'s
`secretKeys` and one resolver to `resolvers` (X6a). M6.5 publishes its
runtime streams' and publishes' events (a runtime stream's
`stream.started`/`stopped` come from its supervisor; `stream.created` is
`Manager.apply`'s, so a path that bypasses `Replace` publishes its own),
and shows that a runtime stream's name, taken from a publish path, never
holds a key. M6.2 adds `dvr.dir` to `config.CheckPaths` beside
`webhooks.file_root`, and recording events, if wanted, by the same three
steps. M6b can add a live event feed as a second handler on the bus
(done: `internal/eventfeed`, behind `GET /api/v1/events`).

M6.4, play sessions and tokens
([plan](superpowers/plans/2026-11-29-m6-4-sessions.md), done): every
viewer of every output (HLS, DASH, HTTP-TS, RTMP and RTMPS, RTSP and RTSPS
with or without SRTP, SRT) is a session record that `GET /api/v1/sessions`
lists and `DELETE /api/v1/sessions/{id}` ends, each stream's status and
`/metrics` count them by output, and a stream with `outputs.play_auth`
refuses, on every output, a viewer without a signed, expiring play token
(HMAC-SHA-256 under `sessions.token_secret`, carried as `?token=`), which
`openstreamer sign-token`, `POST /api/v1/streams/{name}/token` (an editor,
or a user of the new `token` role, limited by its `streams`) and one
`openssl` line mint. `internal/token` is the format, `internal/sessions`
the gate and the tracker; the outputs ask the gate before they subscribe,
through `rtsp.ServerConfig.Authorize` and `rtmpsrv.PlayGate` for RTSP and
RTMP. Sessions are in memory only; `session.started` and `session.ended`
are opt-in webhook events. Proved by the `TestSessions*` scenarios of
`internal/e2e` (`TestSessions`, `TestSessionsKick`, `TestSessionsGate`,
`TestSessionsExpiry`, `TestSessionsMassExpiry`, `TestSessionsLiveEdit`,
`TestSessionsNoTokenLeak`, `TestSessionsSecretMasked`,
`TestSessionsCountsAgree`, `TestSessionsUnprotected`, `TestSessionsTokenRole`,
`TestSessionsEvents`, `TestSessionsEventFlood`, `TestSessionsProxy` and
`TestSessionsPeers`, with the end-to-end sanity benchmark
`BenchmarkSessionsSegmentRequest`), with the token, sessions, config, auth,
rtsp, rtmpsrv, httpts, rtmpplay, rtspplay, srtout, stream, api and server
suites.

M6.4's rulings are in its plan:

- R-SE1: scope and the exit criterion, ten points (listed within 2 s, kicked, counted, refused, expired, no token leaked, the secret masked, the budgets, every media route gated, frozen behaviour without a `sessions` section).
- R-SE2: the token, `<exp>[.<id>].<sig>` of `[A-Za-z0-9._-]`, at most 121 bytes, the action and the stream inside the MAC, no clock skew, one MAC one text.
- R-SE3: the `sessions` section (`token_secret` write-only, `idle_timeout_sec`, `trusted_proxies`, `max_token_ttl_sec`), applied live; one secret.
- R-SE4: `outputs.play_auth` per stream, an `outputs` edit; a verified token on an open stream is kept, so its holder survives turning `play_auth` on.
- R-SE5: the token travels as the query `token=` on every output; on SRT in the stream ID's resource, with a literal `#` in the access-control form.
- R-SE6: HLS playlists and DASH manifests are rewritten per request so that every URI carries the request's token, whenever that token verifies (on a stream with `play_auth`, and on an open stream, so token holders keep one session when `play_auth` is turned on); a token that does not verify on an open stream leaves the playlist untouched; a document with a URI the rewrite does not reach is 500.
- R-SE7: an HLS or DASH session is inferred from (served name, output, timeshift, client IP, User-Agent, token tag), opened by a playlist `GET`, ended by the idle timeout.
- R-SE8: RTSP is asked at `DESCRIBE` and at the first `SETUP`, which inherits the query of the connection's last `DESCRIBE` of the same path; `RTP-Info` carries no query.
- R-SE9: a refusal says nothing of why (HTTP 403 `forbidden`, RTSP 403, RTMP `StreamNotFound`, SRT `REJX_UNAUTHORIZED`) and is counted by reason, never logged.
- R-SE10: a kick ends the session and holds (stream, output, client IP, token tag) for 60 s, lock-free; it revokes no token.
- R-SE11: what ends a session: the output, or the service with `kicked`, `token_expired` or `auth`; the 1 s sweep; a kick func only signals; a token's expiry ends the viewing on every output.
- R-SE12: the record, in memory, at most 100 000; never a token, query, URL, User-Agent, SDP or key.
- R-SE13: the three session routes and the mint route; the mint body is the one place a token is written; `openstreamer_tokens_minted_total{user}`.
- R-SE14: `sessions` in the status, `openstreamer_stream_sessions` and the service's counters; the HLS, DASH and HTTP-TS session gauges.
- R-SE15: a viewer lists, an editor kicks and mints, a `token` user mints only; nobody reads the secret.
- R-SE16: the hot-path budgets, measured below.
- R-SE17: `token.Publish` and `Service.VerifyToken` for M6.5.
- R-SE18: `session.started` and `session.ended`, opt-in (`DeclareOptIn`), 50 a second with a burst of 200 for inferred and HTTP-TS sessions (the outputs a client opens a session of per request; amended by the final review's I1), `closed` for an output that gives no reason, `shutdown` at the stop, one start per session.
- R-SE19: the client address on the HTTP outputs, from `X-Forwarded-For` only behind `trusted_proxies`.
- R-SE20: the gate covers every route of the media mux: HTTP-TS gates itself (`httpts.HandlerWith`) and the other route goes through `Server.gated`, which `TestServerEveryMediaRouteGated` enforces; M6.2's `/dvr/` registers through `Server.gated`.
- R-SE21: the `token` role and a user's `streams` allowlist, which limits minting only.

Facts the code settled while it ran, beyond the rulings:

- **The rewrite (Task 6, controller ruling F4).** It runs whenever the
  request's token verified, not only under `play_auth`, which is what
  R-SE4's promise needs: a token holder's playlist already carries the
  token when `play_auth` is turned on. Without a verified token nothing is
  rewritten, so an open stream played without one is byte for byte the
  packager's. The rewrite fails closed: an M3U8 attribute named `…URI`
  other than `URI` (`SERVER-URI`), an unquoted `URI`, an MPD
  `SegmentURL`, `Location` or `PatchLocation`, a `sourceURL`, `index` or
  `href`, a `bitstreamSwitching` URL template, a character reference in
  `media` or `initialization`, a `DOCTYPE` and a body over 4 MiB are each
  a 500 that quotes nothing, as is an answer whose write deadline cannot
  be set. The server logs it at error level at most once every 10 s, with
  `reason` `size`, `content` or `deadline` and nothing of the request
  (`Server.rewriteFailed`, Task 14). A 4 KiB playlist went
  from about 54 µs to under 20 µs with a pooled buffer and one pass over
  untouched lines.
- **Refusals on shared files.** A token refusal of a `cmaf/` file, which
  both HLS and DASH read, counts under `hls`; a hold refusal counts under
  the held output.
- **SRT (Task 12).** The gate is asked after the stream is found live and
  before the passphrase, so a caller without a token learns nothing of a
  passphrase's correctness; an encrypted caller without a token still
  learns whether the stream has a passphrase (`REJ_RESOURCE` without one,
  `REJX_UNAUTHORIZED` with one), and any caller without a token learns
  whether a protected stream is live (not live is `REJ_RESOURCE`, before
  the gate; RTMP refuses both alike, HTTP and RTSP tell existence only).
  A revoke the service made counts as the connection's end
  (`EndedRevoked`) even when the hub ended the stream first, as on RTMP
  and RTSP. A refused caller counts in
  `openstreamer_play_refused_total`, not in the SRT output's rejections.
- **Mint (Task 6).** The expiry is rounded up to the second, so a token
  never lives less than `ttl_sec` (`token.ExpiresAfter`, which
  `sign-token` uses too). The route checks, in order: the name's
  form (404), the user's allowlist (403, whether or not the stream exists),
  the stream (404), the body (400), the secret (409).
- **`sign-token` (Task 8)** reads the config with `config.ReadFile`, never
  `config.Open`, so it removes no temp file of a write in flight beside a
  running server, and no message quotes the secret or a flag's value.
- **The placeholder secret.** A `token_secret` that starts with
  `replace-with` (any case), as the example config's and the README's do,
  is refused: a published key would let anyone mint.
- **Session events of HTTP-TS (final review I1).** HTTP-TS has no
  connection cap, so its sessions ask the same bucket as the inferred ones;
  a client that opens one per `GET` in a loop puts at most the burst and
  the rate on the bus (`TestServerHTTPTSEventsLimited`).
- **Session end reasons.** An output that ends a session without a reason
  (`CloseWith("")`) is reported as `closed`; `shutdown` is the service's
  last pass, and also some outputs' own reason when their server stops.
- **`openstreamer_tokens_minted_total`'s overflow.** Past 256 user names
  the mints count under `user="other"`, which a config user named `other`
  shares.

Peers, measured by Task 0 on 2026-11-30 (on the host ffmpeg 8.0.1; in
`osv2-ci-peers:m4a` ffmpeg 6.1.1, VLC 3.0.20 and GStreamer 1.24.2 with
libsrt 1.5.4; commands and raw request lines in the task's report):

| # | Question | Result |
|---|---|---|
| P1 | What URL does each peer send in `SETUP` after `DESCRIBE rtsp://h/live/s?token=T`, given our `Content-Base` (no query)? | ffmpeg 8.0.1 and 6.1.1 (`-rtsp_transport tcp` and `udp`) and GStreamer 1.24.2 `rtspsrc` (`protocols=tcp` and `udp`) all send `OPTIONS` and `DESCRIBE …/live/s?token=T`, then `SETUP …/live/s/trackID=0` and `…/trackID=1` and `PLAY …/live/s/`, **none with a query**, all on the `DESCRIBE`'s connection: GStreamer resolves the track against our `Content-Base` as ffmpeg does and does not move the query behind the suffix. R-SE8's inheritance from the last `DESCRIBE` of the same path admits every one. GStreamer plays and syncs on HEAD's `RTP-Info` (no query; both sinks get buffers, tcp and udp), so Task 4's GStreamer re-run is a confirmation only. **Task 4 re-run (2026-11-30, this build with `Authorize` set, a request-line proxy in front):** GStreamer 1.24.2 in `osv2-ci-peers:m4a` and 1.28.2 on the host, `rtspsrc location=rtsp://h/live/cam?token=abc`, `protocols=tcp` and `udp`: the same requests as above (`SETUP …/trackID=0` and `…/trackID=1` without a query, on the `DESCRIBE`'s connection); the hook was asked `DESCRIBE live/cam "token=abc"` and, once, `SETUP live/cam "token=abc"` (inherited); `RTP-Info` echoes `url=…/live/cam/trackID=0;…,url=…/live/cam/trackID=1;…` with no query; both sinks got buffers (about 195 video and 380 audio in 8 s), tcp and udp. VLC 3.0.20 cannot play RTSP: Ubuntu builds it with `--disable-live555`; its `satip` module sends `SETUP …/live/s?token=T` with no `DESCRIBE` (459 at HEAD) and `access_realrtsp` gives up. VLC has no RTSP row, as today |
| P2 | What does each peer send as app and play path for `rtmp://h/live/s?token=T`? | The same from all four (ffmpeg 8.0.1, ffmpeg 6.1.1, GStreamer 1.24.2 `rtmp2src`, VLC 3.0.20, which plays RTMP through libavformat): `connect` app `live`, tcUrl `rtmp://h:p/live` (no query), `play` stream name `s?token=T`, so `rtmp.Request` is App `live`, Stream `s`, Query `token=T`. ffmpeg with the query on the app (`rtmp://h/live?token=T/s`, or `-rtmp_app 'live?token=T'`): app and tcUrl end in `?token=T`, play `s`, and Query is `token=T` too |
| P3 | Does each peer follow a playlist URI and an MPD `media`/`initialization` template that ends in `?token=T` (the `$Number$` before the query)? | Yes for all, with no query dropped: behind a scratch front of HEAD that rewrites as R-SE6 says and answers 403 without the token, every playlist, `EXT-X-MAP`, init and segment request carried `?token=T` and none was refused: ffmpeg 8.0.1 and 6.1.1 (HLS TS, the fMP4 master and its media playlists, DASH), VLC 3.0.20 (the same three), GStreamer 1.24.2 `uridecodebin3` (HLS TS and fMP4). `$Number$` is filled before the query (`0-172.m4s?token=T`) and `initialization` keeps it, in ffmpeg (both), VLC and GStreamer's `dashdemux2`. GStreamer was checked on a static copy of the MPD only: GStreamer 1.24's live DASH asks HEAD's sliding window for no segment at all, token or not (R-B9's known limit) |
| P4 | Does ffmpeg carry `?` inside `streamid` (`srt://h:p?streamid=live/s?token=T`), and the `#!::r=…?token=T` form? | The first form arrives unescaped on both (`live/s?token=T`). The access-control form: a literal `#` (`?streamid=#!::r=live/s?token=T,m=request`, quoted in a shell) works on both. `%23` works on ffmpeg 8 only: ffmpeg 8 percent-decodes the value, and 6.1.1 passes `%23!::r=…` (and `%26`) through verbatim. `-srt_streamid` works on both. Also: GStreamer 1.24.2 `srtsrc` decodes `%23`, and VLC 3.0.20's `--streamid=` is sent verbatim. HEAD refuses both forms as an unknown resource, which frozen exception 7 changes |
| P5 | A `403` at `DESCRIBE`, a `403` on a playlist, an RTMP rejection and SRT 1401: does each peer exit non-zero within its deadline, without a retry loop? | **Not for every peer.** `403` at `DESCRIBE`: ffmpeg 8.0.1 and 6.1.1 exit 8, GStreamer exits 1 (`Forbidden (403)`), in under 1 s, after one `DESCRIBE` (VLC: no RTSP). `403` on the first playlist or MPD: ffmpeg exits 8, GStreamer (`uridecodebin3`, `playbin`) exits 1, and VLC exits **0** (cvlc's exit status never reports a failure; its log says `HTTP 403 error`), all in under 1 s after one or two GETs. RTMP `StreamNotFound`: ffmpeg exits 255, GStreamer 1, VLC 0 (log error), in under 1 s after one `play`. SRT 1401: ffmpeg exits 251 after one handshake (libsrt names it `ERROR:UNKNOWN`), but **VLC 3.0.20 and GStreamer `srtsrc` never exit**: they reconnect at about 85 handshakes a second until killed, as they do against HEAD's refusal of an unknown stream (1003). A `403` that starts mid-play (expiry, kick): on HLS TS and fMP4, ffmpeg exits 0 and GStreamer 1 within 0.3 s, and VLC exits 0 within 6 s (after 4 to 8 playlist 403s, about 1 s apart); on DASH, **ffmpeg (both) retries the MPD and segments with no pause until killed**, and VLC hangs until killed |


The hot-path budgets of R-SE16, measured by the benchmarks of Tasks 1, 2
and 6 on 2026-11-30 on the development host (AMD Ryzen 7 3750H, 8 threads,
`GOMAXPROCS` 8). Task 6's runs shared the host with other worktrees' test
and fuzz runs (load average 4 to 10), so its ranges are high:

| Path | Benchmark | Measured | Budget |
|---|---|---|---|
| `token.Verify` | `BenchmarkVerify-8` | 2.0 to 2.6 µs/op (2472 ns/op typical), 896 B/op, 7 allocs/op (all in `crypto/hmac`) | ≤ 3 µs |
| `Session.Add` | `BenchmarkSessionAdd-8` (`-cpu 8`, one session per goroutine) | 2.0 to 2.6 ns/op, 0 allocs/op | ≤ 10 ns, no allocation |
| An inferred session's touch | `BenchmarkTouch-8` (10 000 sessions) | 25 to 48 ns/op, 0 allocs/op | no allocation |
| The sweep | `BenchmarkSweep-8` (100 000 sessions) | 7.9 to 9.1 ms/op, 0 allocs/op | ≤ 20 ms |
| The bare media handler | `BenchmarkHTTPBare-8` | 3.3 to 3.8 ns/op | (the reference) |
| `Service.HTTP`, a segment of an open session, no `play_auth` | `BenchmarkHTTPSegmentOpen-8` | 393 to 868 ns/op, 0 B/op, 0 allocs/op | ≤ 1 µs over the bare handler, no allocation |
| The same with `play_auth` | `BenchmarkHTTPSegmentProtected-8` | 3.2 to 4.6 µs/op, 896 B/op, 7 allocs/op (`token.Verify`'s) | ≤ 5 µs over the bare handler |
| A playlist rewrite | `BenchmarkRewrite4K-8` (4 KiB) | 8.9 to 10.7 µs/op at load 4, 11 to 19 µs/op at load 10, 0 allocs/op | ≤ 20 µs |

End to end over loopback, `BenchmarkSessionsSegmentRequest` (Task 15,
2026-11-30, same host, Linux 7.0.0-44, Go 1.27.2, load average 0.8; `go
test -run '^$' -bench M64 -benchmem ./internal/e2e/`) serves a 1 MiB
segment in 944 µs/op bare (6117 B/op, 71 allocs/op), 890 µs/op behind
`Service.HTTP` with an open session (6106 B/op, 71 allocs/op) and 910
µs/op with `play_auth` and a token on every request (7150 B/op, 79
allocs/op): the gate is inside the noise of the transfer.

The zero-allocation claims are pinned in the gate by
`testing.AllocsPerRun` tests (`TestAddAllocs`, `TestHTTPSegmentAllocs`).
The protected path's margin is thin on a loaded host (`token.Verify` is
about half of it); the fix, if a slower host misses it, is a cache in
`internal/sessions` per secret generation (Backlog).

Out of M6.4:

| Item | Where |
|---|---|
| GeoIP (a country per session), which v1 did with MaxMind | Done in v2.0.1 (`sessions.geoip_db`, read by `oschwald/maxminddb-golang/v2`) |
| `Forwarded` (RFC 7239) and the PROXY protocol | Backlog (R-SE19) |
| Minting a `publish` token, or a token of a name the config lacks, over the API | `openstreamer sign-token`; done in M6.5 (R-TP16: editors mint publish tokens; a play token for a runtime stream or a name a prefix can make) |
| v1's allow and deny lists (IP, country, User-Agent, Referer domain) and named policies | Done in v2.0.1 (`policies`, which a stream or template names in `playback_policy`) |
| A session event per refused request | Not planned (R-SE18) |
| Publish tokens | Done in M6.5, on R-SE17 |
| Two secrets at once for rotation; a token bound to an IP; a wildcard stream | Backlog |
| RTSP Basic or Digest as a token carrier | Backlog (R-SE8) |
| A limiter for players that retry a refusal without a pause | Backlog (R-SE5, Task 0's P5) |
| Session history, persistence across restarts | Not planned (R-SE12) |
| The User-Agent in a record | Not planned (R-SE12) |
| A maximum session lifetime (v1's `max_lifetime_sec`) | Not planned: a token's expiry is the limit |
| The DASH elements the rewriter leaves alone (`BaseURL`, `SegmentURL`, `Location`, …) | Not planned: nothing served writes them (R-SE6) |
| The `/dvr/` routes behind the gate, and their test | M6.2 (R-SE20) |

What M6.2, M6.5 and M6b start from is the M6.4 plan's "Hand-over":
M6.2 registers `/dvr/` on the media mux through `Server.gated` with a
target that sets `Timeshift`; M6.5 verifies publish tokens with
`Service.VerifyToken(token.Publish, …)`, decides what `stream` is for an
auto-published path and adds the publish side of the RTSP and RTMP hooks,
and makes `Manager().List()` include runtime streams for
`openstreamer_stream_sessions`; M6b's sessions page lists and kicks
through the three routes, plays a protected stream with a minted token
(which a viewer cannot mint), and shows the third role and `streams` in
its users editor.

M6.2, DVR and timeshift
([plan](superpowers/plans/2026-11-29-m6-2-dvr.md), done): a stream with
`dvr.retention_hours` records the CMAF parts and init segments of its
packager (the ABR presentation with a ladder) to `<dvr.dir>/<stream>/`,
through a non-blocking sink of the live packager (`live.Options.Sink`,
`Packager.SetSink`), so DVR and live share one set of segments, timings and
bytes (§3.4). `internal/dvr` owns the disk: one `Library` per server, one
recording per stream directory, made of chunks of about an hour (an
append-only `.dat`, an append-only `.idx` of CRC-framed JSON records, and a
`.sum` once sealed), synced every 10 s and recovered after a crash. It
plays the recording back on the media listener under `/dvr/<stream>/`,
through M6.4's gate, over HLS fMP4 (renditions `v0`, `v1`, …, `a0`) and
DASH: rolling (`delay`, `window`), and closed ranges (`from`, `dur`) that
are final, with a 302 to the recorded end. Retention retires by age (the
recording's own hours, kept in `limits.json`, so an archive whose stream
is turned off or removed ages out by them) and by size, and deletes whole
chunks after the RFC 8216 §6.2.2 grace, writing nothing. `GET
/api/v1/streams/{name}/dvr` reports the archive and its recorded ranges
and gaps; `recording.started`, `recording.stopped` and `recording.dropped`
are published; eight `openstreamer_dvr_*` families are in `/metrics`.
Proved by the `TestDVR*` scenarios of `internal/e2e` (`TestDVRNoFlap`,
`TestDVRRolling`, `TestDVRRange`, `TestDVREqualsLive`, `TestDVRFailover`,
`TestDVRLadderRungs`, `TestDVRLadderChange`, `TestDVRPlaybackAcrossRebuild`,
`TestDVRStopStart`, `TestDVRAcrossRestart`, `TestDVRKill`,
`TestDVRDiskFull`, `TestDVRRetention`, `TestDVRToggle`,
`TestDVROffKeepsArchive`, `TestDVRProtected`, `TestDVRRecordingEvents` and
`TestDVRPeers`; `TestDVRLadderRungs` and `TestDVRLadderChange` in `make
test-transcode`), with the dvr, live, hls, dash, conform, spec, config,
stream, sessions, events, api and server suites.

M6.2's rulings are in its plan:

- R-DV1: scope and the exit criterion, eight points (conform on rolling, delayed and range playback; across a failover, a ladder, a rebuild and a restart; SIGKILL; a full disk; retention; the timeline, as amended; the gate; frozen behaviour without a `dvr` key).
- R-DV2: what is recorded: the CMAF parts of the stream's own packager, every rung and the audio with a ladder (the rungs `dvr.renditions` chooses, since v2.0.1; an edit of it starts a new period of the session); not the `<name>_<label>` packagers, not TS.
- R-DV3: the recorder is a non-blocking sink of the live packager; the packagers run while HLS, DASH or DVR is on, and a DVR-only stream serves no `/live/` file.
- R-DV4: config: `dvr.dir` (absolute, clean, not `/`, created at start, restart only, in `config.CheckPaths`) and per stream `dvr.retention_hours` (1 to 8760, 0 or absent off) and `max_size_mb` (0 or 100 to 104857600), and since v2.0.1 `renditions` (`all`, `first` or labels of the resolved ladder); no `enabled`, no default, no forever; a stream with DVR on a server without `dvr.dir` runs, with `last_error`.
- R-DV5: a `dvr` edit is `live`; setting it starts the packagers if needed and attaches the sink; the hours and the cap reach the library through `Configure` after every apply.
- R-DV6: the archive outlives its stream: each recording keeps the limits it was last recorded under in `limits.json`; turning DVR off deletes nothing; no delete route; a name used again appends to the old archive.
- R-DV7: the on-disk format: `meta.json`, `limits.json`, `state.json`, and chunks `<20-digit seq>.dat`, `.idx`, `.sum`; records `h`, `p`, `k`, `s`, `y` (the `e` record dropped by the scope change); a newer version's chunk is refused and left as it is.
- R-DV8: crash safety: appends, a sync every 10 s on each recording's own phase; recovery truncates a torn tail; after an unclean stop every track's `n` skips 64 and the period 1, so no URL is served with other bytes; the newest summary is kept as the counters' witness.
- R-DV9: never block: 16 segments and 64 MiB queued at most; a drop is counted (`queue`, `write`); a failed write is retried 5 s later with a discontinuity; the recorder never deletes media.
- R-DV10: numbering, periods and walls: `seq` with no holes, `n` per track, a period per (session, epoch) with the epoch's own mapping, so DVR's program date-times are live's; the stored parts are live's, and media time resets at a session.
- R-DV11: routes and modes: `index.m3u8`, `v{rank}.m3u8`, `a0.m3u8`, `index.mpd`, inits and parts; rolling (`delay` 0 to 31536000, `window` 1 to 7200) and final ranges (`from`, `dur` 1 to 21600, a 302 to the recorded end that keeps every other query key); the range end rule as amended by Task 9's review.
- R-DV12: HLS renditions, not tracks; gap entries with a map fixed at record time and an `EXTINF` of their kind's part (amended); the program date-time of a discontinuity is its segment's start (amended); a VOD playlist's target duration from its own segments (amended).
- R-DV13: MPD rules: a Period per period; dynamic with `availabilityStartTime` = AST − 1 s + `delay` (amended); static with back-to-back Periods; `S@r` runs (amended).
- R-DV14: retention: a sweep every 10 s by age and by size, the open chunk never retired; a grace of one target plus the longest rolling window or range (capped at 15 min) served; a delete writes nothing and removes `.idx`, `.dat`, `.sum` (amended).
- R-DV15: who may play: a stream in the config in force, running or not, with `retention_hours` above 0 and the file's output on; through `Server.gated`, with a timeshift-aware lookup (ruling I-1).
- R-DV16: the API route and its document (gaps `{start, end}`, as amended).
- R-DV17: the eight metric families, labelled `stream` only.
- R-DV18: live's past-segment grace is untouched; a rolling `/dvr/` playlist keeps its numbering across a rebuild; the M5d backlog item is reworded "without DVR".
- R-DV19: `osconform`: `vod-final` on explicit static MPDs and VOD playlists, `timeshift-depth` opt-in, and `-time-resets` (a reset: every shared track's first DTS at or below its first DTS of the epoch before plus 1 s and at or below its last), used only by the session-crossing rows.
- R-DV20: the tail of a session: stop the packager, `Flush`, `SetSink(nil)`, close the feed.
- R-DV21: media ahead of the clock is recorded as packaged and listed when the wall reaches it.
- R-DV22: the cost of a request: a body cache (1 s rolling, a final range until retention reaches it; 256 bodies and 64 MiB), 8 indexes kept per recording, single-flight index loads, a recording opened by its own writer at first use.
- R-DV23: the recorded ranges and gaps (X12), amended by the user's scope change: no reason, no open gap; ranges merged by the 1 s rule from the chunks' existing metadata; an ongoing outage is `recording: false`.
- R-DV24: three events, `recording.started`, `recording.stopped{reason}` and `recording.dropped{reason}`, published on `Env.Events` and from `dvr.Options.OnDrop` (ruling I-7).

Facts the code settled while it ran, beyond the rulings:

- **No gap reasons (the user, 2026-11-30, amending X12, R-DV16 and
  R-DV23).** The timeline is `oldest`, `newest`, `ranges` `{from, to}`,
  `gaps` `{start, end}` and `truncated`, derived from the `ranges` each
  chunk's summary already holds and from the open chunk's index, with no
  new file. There is no open gap: an outage that is going on shows only as
  `recording: false`, and `recording` stays true until the newest media is
  older than the open-gap threshold (1 s plus twice the largest of the
  target, the longest indexed segment and the longest arrival lag, at most
  60 s; so at least 5 s). `Feed.Close`'s reason feeds `recording.stopped`
  only.
- **`attached: false` can come before the last segment.** `Feed.Close`
  returns before the writer has written the segment the teardown flushed,
  so one more segment may appear after the route said `attached: false`
  (Task 13).
- **Who plays (I-1, Task 12).** The sessions service gained an optional
  `TimeshiftLookup`, so a `/dvr/` request finds a stopped, disabled or
  backing-off stream in the config in force and plays its archive under its
  own `play_auth`; a DVR viewer is a session of its own, keyed by (served
  name, timeshift). The gate answers before the handler, so a protected
  stream in the config is 403 without a token under `/dvr/` even when it
  records nothing, where `/live/` is 404 for a stream that is not running.
- **A DVR-only stream** (HLS and DASH off) records but serves nothing
  until an output is on (ruling M-16); with a ladder every rendition's
  packager runs for it, though only the presentation is recorded.
- **A rolling master drops renditions that slid out** of its window, so
  an older master's `v1.m3u8` is a 404 once an ABR session is out of a
  rolling window (Task 9's review).
- **Delete order (Task 8).** `.idx`, then `.dat`, then `.sum`: a delete
  cut short leaves a sealed chunk or a summary without an index, which
  gives counters only.
- **The shared-code fixes of Task 13 and its review** (7171e56, f87a26e,
  5ede582, 28c138f). conform's `gap-duration` compares a gap entry with
  the entries of its own kind (a video rendition's gap with video entries,
  an audio rendition's with audio) when that media sequence number has a
  real (non-gap) entry of that kind, and with every other entry otherwise.
  DVR and live's CMAF playlists (`live.gapDuration`) both list a gap at the
  duration of another rendition's part of its kind, else the segment's, so
  live and DVR agree, and a range across a ladder change, whose last
  flushed segment has video and audio of different lengths, passes. Live's
  HLS-TS ABR variants (`buildTSVariant`) still list a gap at the segment's
  duration (Backlog).
- **Requests.** A query value is canonical decimal; `dur` needs `from`;
  `from` is at most 253402300799; `delay`, `window`, `from` or `dur`
  given twice is a 400 (any other key is ignored); a request
  that waits for a recording's open past its own context is 503; the API
  route refuses any key but `from`, `to` and `limit`, and answers 503 with
  `Retry-After: 1` after a 5 s wait for an opening recording.
- **Format versions.** `"v":1` is in `meta.json`, the chunk headers and
  the summaries; `limits.json` and `state.json` carry none.

Measured, on the development host (AMD Ryzen 7 3750H, 8 threads, Linux
7.0.0-44):

| What | Measured | When |
|---|---|---|
| `selectRun` over a 6 h range of 1 s segments in 18 chunks (`BenchmarkSelect1hChunks`/`20mChunks`, `-benchtime=20x`) | 0.54 ms with 18 chunks (277 ms before the boundary-chunk walk), 1.45 ms with 1 h chunks; a rolling 2 h selection about 2 to 3 µs | Task 9, 2026-11-30 |
| A rolling 2 h rebuild over more sealed chunks than the 8 kept (`BenchmarkRolling2hManyChunks`, `-benchtime=50x`) | 30.3 ms and 3.02 index loads per rebuild, 0 per part (75.7 ms, 10.02 and 1.00 before `run` read uncached chunks without keeping them); one index load of 10 min (300 segments) about 6.5 ms | Task 11, 2026-11-30 |
| A 6 h range MPD of the largest ladder | 246 KB with `S@r` runs (4.38 MB without, over M6.4's 4 MiB rewrite cap) | Task 11's review, 2026-12-01 |
| The largest real summary | 370 KB, 35 % of the 1 MiB cap | Task 5's review, 2026-11-30 |
| `TestDVR*` (`go test -race -shuffle=on -count=1`) | 49 to 55 s on the host, 149 to 154 s under `taskset -c 0,1` | Task 13, 2026-12-01 |

Peers, measured by Task 13 on 2026-12-01 (`TestDVRPeers`; on the host
ffmpeg 8.0.1 and GStreamer 1.28.2, no VLC; in `osv2-ci-peers:m4a` ffmpeg
6.1.1, VLC 3.0.20 and GStreamer 1.24.2; each run under 30 s, killed by
process group; the rows read `-f framecrc -` to count packets per stream,
against conform's frames per track of the same URL). P1 is an 8 s range
from the oldest (two epochs: the fixture's 6 s passes are epochs); P2 and
P4 a 2 s range inside one epoch; P5 and P5d about 9 s across a rebuild
(one time reset, three Periods):

| # | Run | ffmpeg 8.0.1 (host) | ffmpeg 6.1.1 / VLC 3.0.20 / GStreamer 1.24.2 |
|---|---|---|---|
| P1 | `ffmpeg -i <range index.m3u8> -map 0 -c copy` | exit 0; every frame of each track (250 video + 470 audio of 720) | the same |
| P2 | `ffmpeg -i <range index.mpd>`, one Period | exit 0; 100 of 100 video; audio 187 of 188 read with the video, 188 of 188 alone | the same |
| P3 | `ffmpeg -t 4 -i <rolling index.m3u8?delay=6>` | exit 0; 100 video + 188 audio packets | the same |
| P4 | VLC and GStreamer on a range `index.m3u8` of one session | GStreamer 1.28.2: to EOS, exit 0, no ERROR, both sinks get buffers; no VLC | VLC plays to the end and exits by itself, video and audio decoded; GStreamer 1.24.2 to EOS, exit 0, no ERROR |
| P5 | `ffmpeg -i <range index.m3u8 across a rebuild>` | exit 0; every frame of both sessions (520 video + 281 audio of 801) | exit 0; every frame of both sessions (536 + 290 of 826) |
| P5d | the same range's `index.mpd` | exit 0; 150 video (the first Period's alone), 281 audio (every Period's) of 801 | exit 0; 150 video, 281 audio of 826 |

P2's missing audio frame is ffmpeg's DASH demuxer's own, on both versions:
the MPD's audio read alone, the same parts over HLS and the parts
concatenated into one MP4 all give 188 of 188, and no change of the MPD's
durations or offsets changes it. P5d confirms that ffmpeg's DASH demuxer
plays the first Period's video only, and adds that it goes on with every
Period's audio. GStreamer's fakesink counts are not one per frame, so P4
judges the end and the absence of an ERROR. VLC 3 and GStreamer across a
discontinuity stay the known limit (the VLC 3 discontinuity item in the
Backlog), and GStreamer's live DASH join limit (R-B9 as corrected by M6.4)
applies to a rolling `/dvr/` MPD, whose window is seldom young.

Out of M6.2:

| Item | Where |
|---|---|
| HLS-TS timeshift | Not planned (R-DV2) |
| Recording the `<name>_<label>` packagers separately | Not planned (R-DV2) |
| A route that deletes a recording; listing archives of removed streams | Not planned: the user's decision (X3, R-DV6) |
| "Keep forever"; a server-wide default retention | Not planned (X3) |
| A gap's reason, and an open gap in the timeline | Not planned: the user's scope change (X12 and R-DV23 as amended) |
| A free-space floor that stops recording | Backlog (R-DV9) |
| An open range as an `EVENT` playlist | Backlog (R-DV11) |
| Rebasing timestamps across sessions | Backlog (R-DV10) |
| A packager that muxes no TS for a DVR-only stream | Backlog (R-DV2) |
| A grace for ranges longer than 15 minutes | Backlog (R-DV14) |
| Export of a range as a file (MP4, TS, M4A) | Backlog: will be done (the user, 2026-12-22) |
| A lock against two servers on one `dvr.dir` | Backlog |
| `Cache-Control` on VOD playlists and segments | Backlog |
| Single flight per body-cache key; a cached merge of the sealed chunks' ranges | Backlog (Tasks 11 and 6) |
| Live segments of a previous generation, without DVR | Backlog, reworded (R-DV18) |
| An event per deleted chunk or written segment | Not planned (R-DV24) |
| Templates and runtime streams with DVR | M6.5 (X13, its R-TP17) |

What M6.5 and M6b start from is the M6.2 plan's "Hand-over", as amended:
`spec.Stream.DVR` is a pointer (nil inherits, X13); the server's DVR
lookups (`timeshiftInfo`, `dvrAllowed`, `Server.DVR`, `dvrStreams`) find a
stream with `Manager.Get` and the config's streams, so a runtime stream
must be found there, resolved, or its archive is a 404 (M6.5's R-TP17
switches them to the resolved set); a runtime stream's archive outlives it
and the next stream of that name appends to it. M6b draws the route's
`ranges` and `gaps` as they come, shows an ongoing outage from
`recording: false`, plays a range at
`/dvr/<name>/index.m3u8?from=<unix>&dur=<s>` (with `token=` for a
protected stream), and has no delete to offer.

M6.5, templates and auto-publish
([plan](superpowers/plans/2026-12-01-m6-5-templates-autopublish.md),
done): a stream may name a template (`template: <name>`, the config's new
`templates` section) and inherits every unit it does not write, each whole
(X13: `inputs`, `layout`, `audio_language`, `transcode.renditions`,
`transcode.audio`, `transcode.watermark`, `thumbnail`, `dvr`, `outputs`),
resolved on a copy at read time by `spec.Resolve`: the config file, `GET
/api/v1/streams` and the ETags keep the raw record, `GET
/api/v1/streams/{name}/resolved` shows the merged one, and a template edit
reaches every inheriting stream as the same edit of its resolved document.
The stream schema is unchanged; `thumbnail: {}` is now off (D1). A
publisher that pushes to `<prefix>/<name>` over RTMP, RTMPS, SRT (the
shared listener, `m=publish` or `publish:` stream IDs), RTSP or RTSPS
(`ANNOUNCE` and `RECORD`) makes a runtime stream named by the whole path
joined by `-` (`cams/cam1` is `cams-cam1`), with a publish token when the
template has `publish_auth`; it lives in memory only and ends 30 s after
its publisher left. A configured stream's `publish://` input reads the
publisher of its name at `<app>/<name>`, always with a token.
`internal/publish` is the rendezvous of named slots, in which each
publisher owns its read loop, so a rebuild keeps its publishers connected;
`internal/autopublish` routes every push, makes and reaps the runtime
streams; publishers are sessions of M6.4's service (`direction:
publish`), listed, kicked, held, ended at their token's expiry. Proved by
the `TestAutopublish*` scenarios of `internal/e2e`
(`TestAutopublishInheritance`, `TestAutopublishLifecycle`,
`TestAutopublishSurvivesRebuild`, `TestAutopublishReplacedDropsTokenless`,
`TestAutopublishProtocols`, `TestAutopublishPublishAuth`,
`TestAutopublishConfiguredPublish`, `TestAutopublishPublishAuthOn`,
`TestAutopublishKick`, `TestAutopublishExpiry`, `TestAutopublishNoLeak`,
`TestAutopublishChurn`, `TestAutopublishEvents`, and the peer rows of
`autopublish_peers_test.go`), with the spec, config, publish, autopublish,
rtmpsrv, rtsp, rtspplay, srtout, redact, sessions, ingest, stream, api and
server suites.

M6.5's rulings are in its plan (and X13 in
[the cross rulings](superpowers/plans/2026-11-29-m6-cross-rulings.md)):

- R-TP1: scope and the exit criterion, ten points (inheritance and template edits, off values round-trip, every protocol publishes and plays within 10 s, refusals leave no trace, runtime streams listed and reaped at 30 s, kick and expiry, a rebuild keeps publishers, configured `publish://` streams, DVR behind the resolved `play_auth`, frozen behaviour).
- R-TP2: the inheritance model of X13: whole units, lists never merged, `outputs` one unit with its protection (no sticky field), no chains, cross-unit rules on the resolved stream.
- R-TP3: pointers and off values on the unchanged schema; `thumbnail: {}` off (D1), absent units omitted from responses (D2), `renditions: []` no ladder (D3), a copy audio with other fields accepted (D4).
- R-TP4: raw for the file, `GET`, ETags and `PutStream`'s "unchanged" (`Same`); resolved for the manager, status, outputs, sessions, metrics, DVR and a `PUT`'s masks; `/resolved` without an ETag.
- R-TP5: the `templates` section: shape checks per unit, a prefix template holds one `publish://` and no listen input or push, a probe runtime stream must validate, an open template needs `max_streams`, lenient start, `resolveTemplates`, no route.
- R-TP6: a template edit is planned by `spec.Diff` of the resolved documents, runtime streams included.
- R-TP7: `publish://`, exactly so, once per stream; a configured stream with it needs `sessions.token_secret`; `publish` joins `vod.Reserved`.
- R-TP8: app routes `<app>/<name>` and prefix routes `<prefix>/<seg>`, the name the whole path joined by `-`; prefix segments without `-`, no overlap, so a name belongs to one template; nothing logs a publish path.
- R-TP9: a runtime stream follows its template's `publish_auth` (default off), a configured stream always needs a token; turning it on ends tokenless publishers; refusals by protocol, counted, never logged.
- R-TP10: runtime streams: made after auth, capped by `max_streams` and `spec.MaxStreams`, memory only, ended `idle`, `replaced`, `template_removed` or `limit`; an apply never fails because of them; events in step order.
- R-TP11: `rtmpsrv.RegisterResolver`, the publish twin of `PlayGate`, asked in `reserve` when no exact route matches.
- R-TP12: SRT publish on the shared listener, both stream ID forms, unencrypted, answered outside the accept loop (16 at once); publish and read keys redacted.
- R-TP13: RTSP `ANNOUNCE`, `SETUP` with `mode=record` and `RECORD`, TCP everywhere and UDP on the plain listener; `rtspplay` forwards.
- R-TP14: `internal/publish`: pumps of `PumpDepth` units, slots, park (5 s) and re-park (15 s), takeover after 2 s, replacement by token ID of a parked publisher, the hand-over (RTMP replays its configuration and its pump drops nothing, the new generation starting at the next key frame; TS and RTP discard and resync), `Retire`.
- R-TP15: publish sessions (`direction`), `AuthorizePublish`, `OpenPublish`, the hold without the protocol, `Forget` of ended names.
- R-TP16: the API: `runtime` in the list, `/resolved`, `template` and `runtime` in the status, `PUT` of a runtime name, `DELETE` 409 `runtime_stream`, publish tokens minted by editors only.
- R-TP17: every DVR lookup reads the resolved stream; a runtime stream records and serves `/dvr/` while it exists; an archive follows the current `play_auth`.
- R-TP18: the metrics (`openstreamer_runtime_streams*`, `openstreamer_publish_refused_total`, `openstreamer_publish_sessions*`).
- R-TP19: no host path, secret, key, token or publish path in any log, metric, error, status, event or response.
- R-TP20: failover with `publish://` is the existing fail-over to a backup input and fail-back.

Facts the code settled while it ran, beyond the rulings (the controller's
rulings of 2026-12-06, and one of Task 8, the last below):

- **`timeout_sec` on `publish://`** works as on an RTMP listen input: the
  reader ignores it and has no start budget of its own, and the pipeline
  uses it as the passive input's start deadline while no input is active;
  when it passes with no publisher, `input.failed` reports "start timeout"
  and the input keeps listening. A malformed form is
  `ingest: parse: a publish input is exactly publish://, in lower case,
  with no host, path, query or userinfo`, and an option is `stream: check:
  inputs[0]: ingest: parse publish://: publish:// takes no program, pids
  or headers`.
- **The TS read-ahead of a hand-over: the last gap wins.** At a sequence
  gap what is held is dropped and the scan goes on, until a slow read or
  the cap; packets withheld by the read-ahead wait for the next packet or
  the close.
- **A publish session's end reason** is `closed` when the publisher ends
  by itself: `publish.Publisher` exposes no cause.
- **GStreamer `rtmp2sink`** gives up about 9 s into a rebuild's pause with
  its default `timeout` of 5 s (Task 0's P7); the README asks for a
  `timeout` at least as long as the rebuild (`ReparkTimeout` is 15 s).
  ffmpeg and VLC stay connected.
- **A kicked token holder on an open route** is held as on the play side:
  the hold is on that token, so the holder can drop the token and publish
  without one at once.
- **Publish tokens** are minted by editors only; a name of an open
  template's prefix is 404 for a publish token, since that route needs
  none.
- **A silent RTSP publisher** is closed after `IdleTimeout` (30 s) by
  `autopublish`'s `Record`, since the RTSP server times no TCP record
  session out; this holds for a configured stream too.
- **`srt_passphrase` and `play_auth`** follow the pure module rule: they
  are inherited with `outputs` and replaced by a stream that writes
  `outputs`.
- **A prefix template's `outputs.play_auth`** needs
  `sessions.token_secret`, as `publish_auth` does (not one of the rulings
  of 2026-12-06: the controller's ruling during Task 8, fix 14cfd58).

Peers, measured by Task 0 on 2026-12-06 (on the host ffmpeg 8.0.1; in
`osv2-ci-peers:m4a` ffmpeg 6.1.1, GStreamer 1.24.2 and VLC 3.0.20; each run
bounded, its process group killed; commands and raw lines in the task's
report):

| # | Question | Result |
|---|---|---|
| P1 | RTSP publish `rtsp://h/cams/cam1?token=T` (ffmpeg `-f rtsp -rtsp_transport tcp`, and `udp`; GStreamer `rtspclientsink`, if the image has it), and `rtsps://` with TCP: the ANNOUNCE URL, each SETUP URL (where does the query go: kept, dropped, or before `/streamid=0`?), the Transport offered (`mode=record`? `mode="RECORD"`?), the default lower transport and what each does on a `461` | ffmpeg 8.0.1 and 6.1.1 send byte-identical requests: `OPTIONS` and `ANNOUNCE rtsp://h/cams/cam1?token=T` (`Content-Type: application/sdp`, controls `streamid=0` and `streamid=1`), then `SETUP rtsp://h/cams/cam1?token=T/streamid=0` and `…?token=T/streamid=1`: **the query is kept and the control is appended after it**, so `url.Parse` sees the ANNOUNCE's path with the control inside the query (`RawQuery` `token=T/streamid=0`), and a track URL built from the query-less base (`…/cams/cam1/streamid=0`) never equals it; the track must be matched by the control suffix. `RECORD` and `TEARDOWN` carry the ANNOUNCE URL (query kept, `Range: npt=0.000-` on `RECORD`), all on one connection; the second `SETUP` and later carry `Session`. Transport: `RTP/AVP/TCP;unicast;interleaved=0-1;mode=record` (`2-3` for track 1) and `RTP/AVP/UDP;unicast;client_port=a-b;mode=record`: lower-case `mode=record`, unquoted, and `RTP/AVP/UDP` (with `/UDP`, as HEAD's parser already takes). Default lower transport: UDP; on `461` it re-sends `SETUP …/streamid=0` with TCP on the same connection and records over TCP. `-rtsp_transport udp` on a `461`: exits 163 after that one `SETUP`. Over UDP, RTP and RTCP come from the `client_port` pair it offered. `rtsps://`: always TCP interleaved, even with `-rtsp_transport udp` (never offers UDP), otherwise the same requests. No peer names another path: no RTSP row is dropped. GStreamer: no `rtspclientsink` in either image (no `gstreamer1.0-rtsp`), and VLC cannot record (its RTSP output is a server): **ffmpeg is the only RTSP publisher.** ffmpeg cannot copy the TS fixture into RTSP (`AAC with no global headers is currently not supported`, exit 183): RTSP rows publish `h264_aac.mp4`, as M2c's e2e does |
| P2 | RTMP publish `rtmp://h/cams/cam1?token=T` (ffmpeg both, `rtmp2sink`): app, tcUrl and stream name; and with the query on the app | As M6.4's P2, on ffmpeg 8.0.1, 6.1.1 and GStreamer 1.24.2 `rtmp2sink`: `connect` app `cams`, tcUrl `rtmp://h:p/cams` (no query); `releaseStream`, `FCPublish` and `publish` name `cam1?token=T` (publish type `live`), so `rtmp.Request` is App `cams`, Stream `cam1`, Query `token=T`. Query on the app (`rtmp://h/cams?token=T/cam1`, or ffmpeg's `-rtmp_app 'cams?token=T' -rtmp_playpath cam1`): app and tcUrl end in `?token=T`, publish name `cam1`, Query `token=T`, on all three. `rtmp2sink` sends no `flashVer` and transaction 0 for `releaseStream`, `FCPublish` and `publish`; ffmpeg sends `flashVer` `FMLE/3.0 (compatible; Lavf…)` |
| P3 | SRT publish with `streamid=#!::r=cams/cam1?token=T,m=publish` and `streamid=publish:cams/cam1?token=T` (ffmpeg both, quoted literally; GStreamer `srtsink`): the stream ID that arrives | ffmpeg 8.0.1 and 6.1.1: both forms arrive literally (`#!::r=cams/cam1?token=T,m=publish`, `publish:cams/cam1?token=T`); `%23!::r=…`: decoded to `#` by ffmpeg 8, **verbatim `%23!::r=…` on 6.1.1**, as M6.4's P4. GStreamer 1.24.2 `srtsink uri=…`: `publish:cams/cam1?token=T` arrives literally, `%23` is decoded, but **a literal `#` in the URI arrives as an empty stream ID** (the URI parser takes it as a fragment); the `streamid=` property carries the `#!::` form literally. So GStreamer rows use the `publish:` form, `%23` or the property. All requests unencrypted, HSv5 |
| P4 | Each publisher refused (RTMP `BadName`, SRT 1401, RTSP 403 at ANNOUNCE): exits non-zero within its deadline, or retries in a loop? | One attempt and a non-zero exit for ffmpeg: RTMP `BadName` exit 255 (`Server error: stream not available`), SRT 1401 exit 251, RTSP 403 at `ANNOUNCE` exit 8, ffmpeg 8.0.1 and 6.1.1, each run over in at most 0.22 s on the host (0.61 s in the container, its start included). GStreamer 1.24.2 `rtmp2sink`: exit 1 (`Failed to connect`) after one `publish`, under 1 s. **GStreamer `srtsink` never exits**: it reconnects about 87 times a second (1683 refused handshakes in 20 s) until killed, as M6.4's P5 found for `srtsrc`. VLC 3.0.20: RTMP refused, exit **0** after one `publish` (cvlc never reports a failure); SRT 1401, retries about 3 times a second until its input ends, then exit 0. The e2e refusal rows assert the server side for GStreamer SRT and VLC |
| P5 | RTSP record: does each publisher send RTCP sender reports, on both transports, within 5 s? | Yes for ffmpeg (the only RTSP publisher), both versions, TCP and UDP (and RTSPS): one SR per track right at the start (ffmpeg 8: about 41 ms (video) and 80 ms (audio) after `RECORD`'s reply; 6.1.1: 1 ms and 1 to 42 ms; over UDP the first SR precedes the first RTP packet), then about one per 5 s per track (the second video SR 5.0 to 5.1 s after `RECORD`): exactly 1 per track within 5 s, 2 per track in a 7 s run. No other RTCP type |
| P6 | Can VLC 3.0.20 publish RTMP or SRT from the CLI (`--sout`)? | **Both work.** RTMP: `--sout '#std{access=avio,mux=avformat{mux=flv},dst=rtmp://h/cams/cam1?token=T}'` (`access=rtmp` is the same module), whose requests are those of P2 (app `cams`, publish `cam1?token=T`). SRT: `--sout '#std{access=srt,mux=ts,dst=h:p}' '--streamid=publish:cams/cam1?token=T'` (the global option, sent verbatim); `access=srt{streamid=…}` sends an empty stream ID, `--sout-srt-streamid` is unknown, and a `dst=srt://…?streamid=` URL does not connect. VLC's SRT payload is one TS packet (188 bytes) per SRT packet, about 5000 packets a second at 6 Mbit/s, and gosrt lost packets at its start burst (367 gaps in the first 0.6 s) with no pause at all. VLC rows exist only for RTMP, or SRT at a low rate; it exits 0 whatever happens (P4) |
| P7 | An RTMP publisher (ffmpeg both, `rtmp2sink`) and an SRT caller (ffmpeg both, `srtsink`) whose conn is not read for 15 s (a rebuild's re-park), then read again: does each keep publishing, and what arrives? | **RTMP:** at the fixture's 0.42 Mbit/s nothing blocks: the kernel's socket buffers (about 150 to 280 KB of server `Recv-Q` and up to 450 KB of client `Send-Q`) hold the whole 15 s, every peer keeps sending in real time, and the reader then gets every message, contiguous (no timestamp gap), 15 s late, and is live again 2 s later. At 6 Mbit/s the buffers fill 3 to 5 s into the pause and the writer blocks: ffmpeg 8.0.1 and 6.1.1 block (11 to 13 s), stay connected and lose nothing; ffmpeg 8 then resumes about 11 s behind live and stays behind (its `-re` catches up at 1.05x), ffmpeg 6.1.1, VLC and GStreamer, reading a file, burst back to live within 2 s (a camera cannot). **GStreamer 1.24.2 `rtmp2sink` gives up**: `Connection error: Socket I/O timed out`, exit 1, about 5 s after its writes block (9 s into the pause), because its `timeout` property defaults to 5 s; with `timeout=30` it survives the 15 s. So a park that stops an RTMP pump for more than its 256-unit channel (about 3.4 s of media at 25 fps with AAC) plus the socket buffers plus 5 s drops a default `rtmp2sink` at camera bitrates: **this contradicts the expected "RTMP: stays connected" for `rtmp2sink`, and `ReparkTimeout = 15 s` is the controller's call (below)**. VLC 3.0.20 (avio) stays connected at 6 Mbit/s. **SRT:** every caller (ffmpeg both, `srtsink`, VLC) keeps sending in real time and stays connected (no flow control). At 0.42 Mbit/s (about 55 packets a second) the 15 s fit in gosrt's 1024-packet read queue: nothing lost, read 15 s late, then live. At 6 Mbit/s the reader gets the queue's 1024 packets from the pause's start (stale, about 1.8 s of media), then one sequence gap of 7600 to 7900 packets (a PCR jump of about 13.4 s and one continuity error per PID), then live; gosrt's `PktRecvDrop` stays 0 (the read queue's drops are only logged, never counted), as R-TP14's TS discard assumes |

Out of M6.5:

| Item | Where |
|---|---|
| A publish passphrase on the shared SRT listener; RTP/SAVP (SRTP) record; RTSP Basic/Digest as a publish credential | Backlog (R-TP12, R-TP13) |
| Publish-token minting by the `token` role | Not planned (the user's answer 9) |
| Remembering that an archive was recorded under `play_auth` | Not planned (the user's answer 11: the current config decides) |
| Template CRUD routes, `GET /api/v1/templates` | Backlog (R-TP5); the config editor and `/resolved` cover it |
| Template chains, a stream with several templates | Not planned (R-TP2) |
| WebRTC/WHIP publish | Backlog |
| A per-template idle timeout | Backlog (R-TP10) |
| Persisting runtime streams across a restart | Not planned (R-TP10, `docs/concepts/invariants.md`) |
| A migration of configs that write `thumbnail: {}` | Not planned (R-TP3, D1): the README says to set `interval_sec` |

What M6b, M6c and M7 start from is the M6.5 plan's "Hand-over": the
console edits templates in the config editor, shows a stream's raw record
beside `/resolved` with `template` and `runtime` from `/status`, lists the
`runtime` array, offers "make permanent" (`PUT` of the resolved document)
and "kick publisher" (`/sessions?direction=publish&stream=`), and mints
`action: publish` for editors, with the X13 table as each unit's help; the
documentation site makes the X13 table and the route and name rules
reference pages, and its upgrade guide names `thumbnail: {}` off and the
omitted absent units; M7's soak plan gets a runtime stream churn row and a
template rebuild row. Every new stream field is a unit of X13, or says why
not, and gets a `Resolve` row.

M6b, the console
([plan](superpowers/plans/2026-12-07-m6b-console.md), done): a web
console for v2, written from scratch against the v2 API in the console
repo ([open-streamer-console](https://github.com/ntt0601zcoder/open-streamer-console),
branch `v2`). The server embeds one release of it, committed under
`internal/console/site/` and pinned by `console.lock`, and serves it at
`/console/` on the API listener, same-origin with `/api/v1`; so a pure-Go
`make openstreamer` needs no Node. `osconsole`, a stdlib-only binary of the
console repo, serves the same files standalone, with a named server list
from `OPENSTREAMER_CONSOLE_SERVERS`, which nothing else reads. The browser
always calls a server directly: another origin needs the server's new
`server.api.cors` block (restart-required; with it absent every API
response is as before). Auth is Basic, held in the tab's memory only. The
server gained three routes, `GET /api/v1/me` (the token role reaches it),
`/api/v1/status` and `/api/v1/events`, a Server-Sent Events feed from
`internal/eventfeed`, the bus's second handler, with a 256-event replay
ring. Proved by the console's e2e suite in its CI (standalone mode, axe on
every page in both themes) and `TestConsoleSmoke` (embedded mode, in the
pinned Playwright image, with the secret post-checks), with the console,
eventfeed, api (`TestCORS*`, `TestEvents*`, `TestMe*`,
`TestTokenRoleOnlyMints`), config, server (`TestServerConsole*`,
`TestServerEvents*`, `TestServerCORS`, `TestServerReadsNoConsoleEnv`) and
osconsolesync suites, and CI's `build-no-node`, `console-embed` and
`console-smoke` jobs.

The server embedded console
[v2.0.0](https://github.com/ntt0601zcoder/open-streamer-console/releases/tag/v2.0.0)
(Task 24, `make console-sync VERSION=v2.0.0`, tarball sha256
`a73e220409e0f464a87c2e7e857c089d1fd2bc5d2d982ae9a0f4631fd8a0c2db`). The
plan's `v2.0.0-rc.1` step was skipped by the user's decision of 2026-12-07:
the console was released directly as `v2.0.0`, so the server pinned it
once, with no rc. `console-embed` runs `osconsolesync -check
-require-release`, and `console-smoke` is required: it checks out the
console repo at the lock's version (R-CN17) and serves the embedded site,
with no site build while the lock is a release.

Frozen behaviour with `server.api.cors` absent: every API response is as
before M6b, apart from what M6b added and these exceptions (named by the
final review):

- **The console's paths.** With `server.api.console` true (the default,
  Task 25), `/`, `/console` and `/console/…` on the API listener are the
  console's (R-CN3), where they were the API's 404. With it false they
  are the API's again, exactly as before M6b; a change is
  `restart_required`.
- **The mask and redact hardening** (M6b's redact fixes): `GET
  /api/v1/config` and the stream views (`GET /api/v1/streams`,
  `/streams/{name}` and `/resolved`) mask more than before (a credential
  after a `://` with no scheme, a nested RTMP key, a bare URL whose form
  would not settle, a comment's secret), never less. Only what is shown
  changes: `xxxxx` written back keeps each value.

M6b's rulings are in its plan:

- R-CN1: scope and the exit criterion, ten points (every editor job in the console, viewer reads only and the token role only mints, `osconsole` with CORS, the server picker and the slate, no secret in the browser or the server's outputs, masks round-trip, no Node to build, axe and keyboard, both smoke suites green, frozen behaviour with CORS absent).
- R-CN2: the release build is committed under `internal/console/site/` with a four-line `console.lock` (version, URL, sha256, tree hash), synced by `osconsolesync` from a sha256 the person pinning copies; a placeholder and `version none` before the first release, `v2.0.0` since Task 24.
- R-CN3: served on the API listener only (`/` 302, `/console` 301, `/console/…`), routed before the API's wrapper; GET and HEAD, no listing, 404 for a missing file, immutable `assets/`, gzip once, a generated `config.json` with no server list.
- R-CN4: `osconsole` in the console repo, stdlib only: `-listen` (default `127.0.0.1:8090`), TLS, `-hosts` and the DNS-rebinding `Host` check on `/config.json`; no proxy, which would be SSRF.
- R-CN5: `server.api.cors` (origins, methods, headers, expose_headers, credentials, max_age_sec), defaults and 422 rules, restart-required; `Vary: Origin` on every API response while origins are listed and no CORS header at all without; `Authorization` and `X-Requested-By` always allowed; preflight 204 or 403, never charged to the login limiter.
- R-CN6: `OPENSTREAMER_CONSOLE_SERVERS` is `osconsole`'s only: `name=address` entries, at most 32, errors that name the entry and never the value; a typed address follows the same grammar.
- R-CN7: Basic credentials in one module variable of the tab, `credentials: 'omit'`, `AbortSignal.timeout`; a reload signs out; `osc.prefs` holds conveniences only; idle sign-out off by default; the cleartext warning judged by the server's URL.
  **Amended by the user on 2026-12-23 (issue #125):** every reload asked for the password again, and the user asked for one mechanism for both kinds of console, naming a bearer token. So "a reload signs out" is no longer the rule. The server issues a sign-in token and the console sends it as `Authorization: Bearer`; no cookie anywhere, in either mode. The server's part is v2.0.2's (R-SI below). The console's part follows in its own repository: until it is released, the pinned console v2.0.1 keeps Basic credentials in the tab's memory as written above, and the rest of R-CN7 (`credentials: 'omit'`, `osc.prefs`, the cleartext warning) stands.
- R-CN8: roles in the UI from `/me`: viewer reads, editor everything, token the Tokens page only; the server still decides.
- R-CN9: a token exists only in the mint dialog's state and a player's own state; the preview mints 900 s with ID `console`; the browser's devtools logging is a known limit.
- R-CN10: `GET /api/v1/me`, viewer role with `Route.Token`: name, role, streams, version and the bound media ports, never an IP or a path; play URLs are wrong behind a reverse proxy (README).
- R-CN11: `GET /api/v1/status`, every configured and runtime stream's status in one read, sorted by name.
- R-CN12: `GET /api/v1/events`, viewer role: `?types=`, resume by `?last_id=` or `Last-Event-ID`, a reset frame, a 15 s keep-alive, 16 feeds and 4 per user, a slow client cut; in the browser one feed per (server, user) shared over a Web Lock and a `BroadcastChannel`.
- R-CN13: the pages and what each reads and writes; users edited in the config editor with PBKDF2 in the browser; inherited units, template changes and saves with their confirms.
- R-CN14: the frontend stack: 13 runtime and 16 dev npm packages at exact versions, no UI kit, Node 24 LTS, hash routing, generated API types, a bundle budget, `check-forbidden`.
- R-CN15: the design, "the broadcast slate": the slate header, tally lamps (shape, colour and word), the palette and type, the rundown dashboard.
- R-CN16: WCAG 2.1 AA, keyboard only, axe on every page in both themes.
- R-CN17: CI in both repos: the console's `verify`, `go`, `e2e` and `release`; the server's `build-no-node`, `console-embed` and `console-smoke`.
- R-CN18: console releases `v2.MINOR.PATCH`; the server pins only `vMAJOR.MINOR.PATCH`, one exactly; no rc (user, 2026-12-07); MIT.
- R-CN19: the same security headers in both modes: the CSP, `X-Frame-Options`, `Referrer-Policy`, `nosniff`, `Cross-Origin-Opener-Policy`.
- R-CN20: MSE first (hls.js, dash.js), native `<video src>` only without MSE and only for an open stream; Task 0 chose Playwright's bundled Chromium in `mcr.microsoft.com/playwright:v1.65.1-noble`, amd64.
- `server.api.console` (default true) turns the embedded console off (user, 2026-12-07).

Facts the code settled, where they correct the plan's text (the plan file
is left as reviewed):

- **Playwright's fake clock does fire `AbortSignal.timeout`.** R4-4 and
  R-CN7 assumed it did not. Production is unaffected, and the watchdog
  e2e runs on the real clock.
- **R-CN20's "Firefox is not the fallback" reason** was contradicted by
  Task 0's data: Firefox 159 plays H.264/AAC through MSE (P1 to P3). The
  rule stands for its other reasons.
- **R-CN7's sign-in copy gained a hedged hint for an https page and an
  http server:** "Safari blocks that… Otherwise, add the origin to
  cors.origins…". WebKit blocks an https page calling an http server even
  on loopback, where Chromium and Firefox allow it.

Out of M6b:

| Item | Where |
|---|---|
| A proxy in `osconsole` | Not planned (R-CN4) |
| Live reload of `server.api.cors` | Not planned (R-CN5: restart-required, as all of `server`) |
| A server-side console session; staying signed in across reloads | By a sign-in token, never a cookie (the user's ruling of 2026-12-23, which replaces "Not planned"; issue #125). The server's part is done in v2.0.2 (R-SI below); the console's part follows |
| A named server list in the embedded console | Not planned (the user's decision: `osconsole` only) |
| Templates and users routes in the API | Backlog (M6.5 R-TP5); the config editor covers them |
| A conditional create of a stream (`If-None-Match: *` on `PUT /streams/{n}`) | Backlog |
| Playing HTTP-TS, RTMP, RTSP or SRT in the browser | Not possible natively: their URLs are shown |
| VOD file download and preview | Backlog |
| A container image of `osconsole` | Backlog |
| Translating the UI (it is English) | Backlog |
| The API's forwarded client address behind a proxy; play URLs behind a proxy | Backlog (README) |
| `/docs` beside `/console/` | M6c |

R-SI, the API's sign-ins (v2.0.2, the server's part of issue #125; the
user's ruling of 2026-12-23 that amends R-CN7):

- R-SI1: the name. The new credential is a "sign-in token" and what it
  stands for a "sign-in", in code, API and docs. "Session" stays the
  play or publish session of `/api/v1/sessions` and `internal/sessions`,
  "play token" and "publish token" stay `internal/token`'s, and `token`
  stays a role. No kind stands for another: `internal/token` refuses a
  sign-in token's form as malformed, and the API answers a play or a
  publish token 401.
- R-SI2: the routes. `POST /api/v1/login`, let in by Basic credentials
  through the wrapper's ordinary steps (limiter included), answers the
  token, `expires_at`, `idle_sec` and the user's `/me` document;
  `POST /api/v1/logout` ends the sign-in of the token that calls it and
  is safe to repeat (a well-formed token that is no live sign-in's is a
  204 there, and a request let in by a password ends nothing). Both take
  every role (`Route.Token`). A sign-in token opens no sign-in: 403.
- R-SI3: the credential. Every authenticated route takes
  `Authorization: Bearer <sign-in token>` in place of Basic, with the
  role and the `streams` list of the user in the set in force. Basic
  keeps working. The token is read from the first `Authorization` header
  only: never from a query, a cookie, a body or another header, and no
  response sets a cookie.
- R-SI4: the token. `ossi_` and 43 base64url characters of 32 bytes from
  `crypto/rand`, new at every sign-in. `auth.SignIns` keeps only
  HMAC-SHA-256 of it under a key drawn at start, in memory, and compares
  in constant time: a restart signs everybody out.
- R-SI5: the limits, constants and no config key: 12 h without a use, 7
  days in all, 16 sign-ins per user and 256 in all, the one unused the
  longest dropped. A use is every request that presents the token,
  whatever its answer, and each keep-alive of an event feed it opened: a
  page's own polling keeps its sign-in alive, and the 7 days end it.
- R-SI6: a sign-in dies at once when its user's password hash, role or
  `streams` list changes or the user is removed, by any path that
  replaces the users set (the API's edits, a reload). The store judges a
  sign-in against the set in force at every use, and the apply path tells
  it of every replaced set (`SignIns.Sync`), so a password changed and
  changed back revives nothing. An open event feed follows the rule it
  had: it ends at the keep-alive after the users set was replaced; and it
  ends at the keep-alive after its sign-in ended.
- R-SI7: a refused token is a 401 with `WWW-Authenticate: Bearer` (never
  Basic: no browser dialog over the page) and one fixed message. It is
  not charged to the login limiter and logs no failed login: a guess of
  256 bits needs no limit, and a limit by address would lock out the
  honest browser whose sign-in ended, with everyone behind its address.
  `openstreamer_api_sign_in_refused_total` counts them, and
  `openstreamer_api_sign_ins` the live sign-ins.
- R-SI8: nothing of a token or its hash is in a log, a metric, an event,
  a status, an error or a document other than the sign-in's answer, which
  is `Cache-Control: no-store`; `redact.SignInTokens`, in
  `logging.Scrub`, masks one wherever a client put it. The access log
  names the user as for a password.
- R-SI9: CORS is unchanged (R-CN5): `Authorization` is always an allowed
  header and a token needs no `credentials`, so a standalone console on a
  listed origin needs no new setting, and an origin that is not listed
  gets no further than before. The media listeners never take the token.

What M6t, M6c and M7 start from is the M6b plan's "Hand-over": M6t
keeps `internal/e2e/console_test.go`, named by feature, and its opt-in
env (`OS_CONSOLE_SMOKE`, `OS_CONSOLE_SMOKE_SITE`); M6c adds `/docs` beside
`/console/` as one more prefix in `internal/server/console.go`'s
`apiHandler`, and its docs cover the console's pages, the
`server.api.cors` block, `osconsole` and its env grammar, and what the
browser keeps; M7's soak plan gets a row for a console tab open on the
rundown for 24 h with idle sign-out Off (bounded memory, one `/events`
connection, one reset after a server restart). The "redact hardening"
backlog stays open (M6b deferred minors below): rare pre-existing URL
forms, none of which the server emits today.

M6r, the release flow
([plan](superpowers/plans/2026-12-08-m6r-release-flow.md)): both
repositories release the same way, decided with the user on 2026-12-08
and tried first in a scratch repository (the plan's trial, T1a to T17).
A release is a merge of `main` into `release` with the Merge button; CI
cuts a pre-release of the version in the tree, tagged on that merge
commit, and the user promotes it. `docs/contribute/release.md` is the procedure
(README "Releasing" until M6c moved it there).
The server's flow is on `rebuild`; its `release` branch, its first
pre-release and its promotion need v2 in `main`. PR #53 merges it after
M6r and M6c, before M7 (the user's decision of 2026-12-13): Tasks 16 and
17 then cut the server's `v2.0.0` pre-release, M7 soaks it, and Task 18
promotes it. Its rulings, one line each:

- R-RL1: scope and the exit criterion, five points; the server's own release is cut once PR #53 has merged v2 into `main`, before M7 (Tasks 16 and 17), and promoted after M7's soak (Task 18).
- R-RL2: the tag is on the merge commit M at the head of `release`, whose second parent is on `main` and whose tree is that parent's; CI, the build and the tag all use M.
- R-RL3: `release` is guarded by a ruleset (a pull request, merge commits only, the required check `release-gate`, no force-push or deletion, no bypass), by `release-gate` on its pull requests, and by `plan` in the run.
- R-RL4: `release.yml` runs `plan`, `ci` (the whole CI, without `coverage`), `build` (read-only) and `publish` (the one writer), one run at a time; `publish` checks again before it creates, and on a re-run it only checks that the tag has a public release; a run by hand is a rehearsal that publishes nothing.
- R-RL5: `plan.sh`'s refusals F0 to F11, each one line `release: …`, and its `nothing to do` exit; M6c added F12, the server's refusal of a version without its release notes page (M6c's R-DC6).
- R-RL6: versions are `vMAJOR.MINOR.PATCH`, no `-rc`; the server's is the file `VERSION`; a release binary prints it, `make openstreamer` stamps `-dev+<commit>`.
- R-RL7: 37 platforms, every Go target that builds the server without cgo, in `scripts/release/platforms.txt`; one deterministic archive each, `ostranscoder` on Linux amd64 and arm64 only; `SHA256SUMS`.
- R-RL8: the console's assets, notes and changelog; the server's notes are generated.
- R-RL9: created as a pre-release that is not Latest; promotion is the user's, in the Releases page; the server's `promoted.yml` checks it and is where M6c's docs publish attaches; no workflow edits or promotes a release.
- R-RL10: the repos share `MAJOR.MINOR` only; the server may pin a console pre-release, and a new MINOR is cut in the console first.
- R-RL11: what to do when something goes wrong, nineteen rows with M6c's F12 row (`docs/contribute/release.md`, Troubleshooting).
- R-RL12: how each guard is proven without publishing.
- R-RL13: v1's tag-triggered `release.yml` stays live on v1's commits, so nobody pushes a `v*` tag by hand; the server's `release` branch waits for v2 in `main`.
- R-RL14 (amended on 2026-12-24, the user's ruling): immutable releases stay off in both repos, so that a candidate that was never promoted can be built again under its own number.
- R-RL15: the procedure is in each README's "Releasing" (and `CLAUDE.md` here), not under `docs/`, until M6c takes it over. M6c took the server's over: `docs/contribute/release.md`, which `internal/release`'s tests now read, and README's "Releasing" is one line linking it.

M6c, the documentation site
([plan](superpowers/plans/2026-12-07-m6c-docs.md), done): one site for
users, operators and developers, written in English as Markdown under
`docs/` (Getting started, Tutorials, How-to guides, Concepts, Reference,
Contribute and Release notes), built by our own stdlib-only code, served
by `openstreamer` at `/docs/` on its API listeners, and published to
GitHub Pages at <https://ntt0601zcoder.github.io/open-streamer/>, one
directory per promoted release plus `dev`. The reference pages are checked
against the code as sets, so a new key, route, metric, event, input,
output, flag or package fails `go test ./docs/` until its entry is written.
README became a landing page, and `CLAUDE.md` points at the site for
operator facts. M6r merged into `rebuild` first, so M6c's last task merged
`rebuild` in and added the `docs` job and F12 itself (R-DC7's M6r check),
and moved README's "Releasing" to `docs/contribute/release.md`. Its
rulings, one line each:

- R-DC1: the toolchain is our own and stdlib-only, `pkg/markdown`, `internal/docsite` and `cmd/osdocs`; the server builds the site in memory, and only `reference/api.md` is generated and committed (the user's decision (a) of 2026-12-07).
- R-DC2: the tree is type-first, as in Kubernetes, with the audiences as entry paths of the home page; `<section>/<page>.md` is served at `<section>/<page>/`; links are relative `.md` paths.
- R-DC3: each reference page is generated or checked against the code, and every check compares two sets.
- R-DC4: the style guide, `contribute/style-guide.md`, with the lint that enforces it: page types and their headings, fences with a language, example values, placeholders and banned words.
- R-DC5: example values are documentation addresses and hosts, the style guide's placeholders, and paths of the install layout only.
- R-DC6: one page per release, `releases/<version>.md`, renamed from `releases/unreleased.md` by the bump; the version menu, with "This server" and no version on `/docs/`; F12 refuses a release without its page.
- R-DC7: `docs.yml` builds every promoted release and `dev` into one Pages artifact, by hand, from `promoted.yml`'s job `docs`, and on a push to the development branch once Pages is on; never on a tag; the M6r check settles which branch adds the job and F12.
- R-DC8: `/docs/` on both API listeners, outside the API's wrapper, GET and HEAD only, with the console's headers and a stricter CSP; built once on the first request, and no login.
- R-DC9: README is a landing page, `SECURITY.md` is policy only, `docs/REBUILD_PLAN.md` stays the design record outside the site, and `CLAUDE.md` stays the agents' file.
- R-DC10: search from a built `search-index.json` and one script, with a sitemap for readers without JavaScript.
- R-DC11: M6c and M6t ran independently, and the second to merge took the other's changes.
- R-DC12: `server.api.docs`, default on and restart-required, mirrors `server.api.console`.

Out of M6c:

| Item | Where |
|---|---|
| A "Docs" link in the console's header | The console repo's backlog: the console is pinned by release |
| Translations | Backlog: the site is English |
| Docs for v1 | Not planned: v1 is retired at M7 |
| A server release workflow | M6r's; M6c added only the `docs` job and F12 |
| Diagrams beyond static SVG files | Backlog (R-DC1's cost) |
| Removing v1's `docs/ARCHITECTURE.md`, `docs/APP_FLOW.md` and `api/` from `main` | Done: absent from `main` since `e235fb8` ("chore: start v2 on a clean tree"), which PR #53 carried |
| Edit links on `main` instead of `rebuild` (`docsite.DefaultEditURL`, `apiref`) | Done before v2.0.0, with the default-branch switch (Hand-over to M7) |
| A server-side refusal of a secret that is exactly a documented placeholder | Backlog (`TestSecretPlaceholdersRefused` names the gap) |
| Citing the console repo's `main` instead of `v2` | Done: the console's PR #2 merged on 2026-12-07, and the docs link its `main` |

Hand-over to M7 (the M6c plan's "Hand-over: M7" has the details):

- **The default branch.** When `rebuild` becomes `main`: `docsite.DefaultEditURL` and `apiref`'s edit link name `main` (then `make docs-gen`), and `docs.yml` pushes on `main` with `DOCS_DEV_BRANCH: main`, before v2.0.0's release pull request, since a promoted tag runs its own `docs.yml`. Then, a stop point asked of the user in Vietnamese: drop `rebuild` from the `github-pages` environment's deployment policies, keeping `main` and the tags `v*`. *Done in the tree before v2.0.0 (with `scripts/docs-pages.sh`'s default, the pages and `CLAUDE.md`; README needed no change); the branch `rebuild` and its environment policy are gone, and `ci.yml` names `main` alone since M7.*
- **The Pages settings.** If Task 10 Step 4's settings (Pages from GitHub Actions, the policies for `rebuild` and the tags `v*`) and Step 5's push trigger are still open, they are preconditions of the first promotion that should publish docs.
- **v1's files.** *Done: `docs/ARCHITECTURE.md`, `docs/APP_FLOW.md`, `api/docs/` and `api/openapi.json` are absent from `main` since `e235fb8` ("chore: start v2 on a clean tree"), which PR #53 carried.*
- **The first release.** `VERSION` is already `v2.0.0`, so its bump pull request only renames `docs/releases/unreleased.md` to `docs/releases/v2.0.0.md`. It merges into `main` after PR #53 and before M6r's first rehearsal (its Task 16 Step 5): F12 refuses that rehearsal, `release-gate` and the release without the page. Its promotion runs `promoted.yml`'s job `docs`, which publishes the first versioned docs and `latest/`. *The rename is made, dated 2026-12-14, in the pull request that also switches the default branch.*
- **The console repo's branch.** Once its PR #2 is merged, the docs' console links and the console page's source citation move from branch `v2` to `main`. *Done: every link to the console repo's files names `main`.*
- **The soak.** The soak plan reads `/docs/` once an hour for 7 days; the built site's memory stays constant after the first build.

M2 is split in three parts:

| Part | Contents |
|---|---|
| M2a ([plan](superpowers/plans/2026-11-12-m2a-ts-inputs-failover.md), done) | TS-family inputs (file, UDP and RTP-wrapped UDP, SRT caller and listener, HTTP-TS pull), HLS pull (TS and fMP4 segments, separate audio rendition), `copy://`, failover and fail-back, TS demuxer completion, fMP4 demuxer, HE-AAC in the TS muxer's ADTS writer, the Clock's carried fixes, ingest CPU measurement |
| M2b ([plan](superpowers/plans/2026-11-16-m2b-rtmp.md), done) | `pkg/unwrap`, `pkg/rtmp` (handshake, chunk stream, AMF0, server and client sessions, FLV, enhanced RTMP), RTMP push and pull inputs |
| M2c ([plan](superpowers/plans/2026-11-17-m2c-rtsp.md), done) | `pkg/h26x` (DTS from PTS and the reorder depth; POC also recovers reordered access units packed in one PES), `pkg/rtsp` client (TCP interleaved and UDP, Basic and Digest, RTCP, RFC 3640 AAC, `pion/rtp` depacketisers, `pion/sdp`), RTSP pull input |

M2a's exit criteria are the M2 row's, for its inputs: each, fed by ffmpeg,
produces violation-free frames; failover is exactly one epoch change; a PMT
change is one epoch change; an H.264 open-GOP feed starts video at its first
recovery point. The scenarios of `ts_inputs_test.go` and `failover_test.go` in
`internal/e2e` prove them.

HE-AAC in the TS muxer's ADTS writer was deferred from M3a to M2b, then
done in M2a, whose fMP4 HLS pull is the first HE-AAC input.

Out of M2a:

| Item | Reason |
|---|---|
| Source-specific multicast (232/8) | Needs `golang.org/x/net`; revisit on demand |
| H.264 intra-refresh (GDR) feeds | They never produce a `Key`; needs decoder-side recovery tracking; revisit on demand |
| Encrypted HLS | `EXT-X-KEY` other than `NONE` is refused |
| Packed-audio HLS renditions | `.aac` segments with ID3 timestamps |
| Single-file fMP4 HLS | `EXT-X-MAP` with `BYTERANGE` |
| A video-only mode when an HLS audio rendition stalls | The stall fails the whole input |
| Changing a running pipeline's inputs in place | §3.6; done in M5b1 (`Pipeline.SetInputs`, R-E3; in M5a an input edit rebuilt the stream) |
| Reordered access units packed in one PES | Dropped until M2c's `pkg/h26x` gives their picture order counts (done in M2c) |
| Dropping video to the next keyframe after a TS loss | Frames after the lost one pass through: decoders conceal, and a lossy feed would otherwise freeze |
| A late join with an inter-track skew above the 2 s backward-jump limit | Loses one GOP once, at start-up |
| Live-source epochs placed by the chain lead (R10) | Stay as ruled: bounded, and they do not accumulate. Amended in v2.0.2: the chain bounds the lead over the source's own timing, and a backlog handed over at each input switch moved that timing itself ahead, without bound. The first epoch of a new input from an unpaced live source is placed by the lead rule of §3.2 instead; every other epoch keeps the chain |

M2b's exit criteria are the M2 row's, for RTMP: our RTMP library
interoperates with ffmpeg and MediaMTX as peers (we accept ffmpeg's publish;
we pull from ffmpeg and from MediaMTX); each RTMP input fed by them produces
violation-free frames; failover between an RTMP input and an M2a input is
exactly one epoch change; H.265 over enhanced RTMP works end to end with an
independent writer (an ffmpeg-made enhanced-FLV fixture, and MediaMTX). The
scenarios of `rtmp_input_test.go` and `failover_test.go` in `internal/e2e` prove
them, with `TestRTMPFFmpegServerPull` (`internal/ingest`) and
`TestClientFFmpegServer` (`pkg/rtmp`) for the pull from ffmpeg; CI runs MediaMTX
as a service container.

Out of M2b:

| Item | Reason |
|---|---|
| RTMPS (RTMP over TLS) | Done in M5c1: `rtmps://` listen, pull and push (R-S6, R-S7) |
| RTMPT and RTMPE | Obsolete |
| Enhanced RTMP v2 multitrack, and codecs other than H.264, H.265 and AAC (AV1, VP9, Opus, MP3) | Outside §2's codec scope |
| AMF3 command encoding | Clients that ask for `objectEncoding` 3 are refused |
| Publish authentication beyond an exact path match | Done in M6.5, on M6.4's token format (`token.Publish`, R-SE17) |
| Server play and client publish | M3b, on the same session core |

M2c's exit criteria are the M2 row's, for RTSP: our RTSP client
interoperates with MediaMTX over TCP and UDP, fed by ffmpeg; RTSP inputs
produce violation-free frames for H.264 with B-pyramids, H.265 open GOP and
AAC; failover between an RTSP input and an RTMP input is exactly one epoch
change; `pkg/h26x`'s DTS equals ffmpeg's minus one constant on the fixtures;
the TS demuxer recovers reordered access units packed in one PES. The
scenarios of `rtsp_input_test.go`, `ts_inputs_test.go` and
`failover_test.go` in `internal/e2e` prove them (CI runs a second MediaMTX
on the host network for RTSP, so that UDP works), with `pkg/h26x`'s DTS
tests against ffmpeg for the DTS criterion. MediaMTX's RTP-Info carries
`rtptime` over UDP but only URLs over TCP, it
builds its sender reports from packet arrival, and video with B-frames has RTP
timestamps that lead their arrival by the reorder depth. The RTSP input
therefore places video by DTS on arrival, evaluates sender-report offsets only
on fresh pairs (each track's SR newer than the last pair), and moves an offset
only when two consecutive fresh pairs confirm it, against 50 ms for the first
correction and 100 ms for later moves, each plus the video reorder lead;
unconfirmed candidates are counted (`sync_unconfirmed`). With that the tracks
meet the 40 ms start-offset rule against MediaMTX, in one epoch, once the
test publisher stops delaying audio (ffmpeg's RTP muxer aggregates AAC frames
for up to its `max_delay`, 0.7 s for RTSP, which put audio 120 to 200 ms
behind in the relay's arrival-based sender reports; the scenarios publish with
`-max_delay 0`).

The M2 row's DTS ruling changed in M2c: DTS is derived from the PTS and the
reorder depth, not from the picture order count (RTP carries the PTS, and the extractor
follows the reorder depth); POC is used for the TS case of several access
units in one PES, which has no per-unit timestamps.

Out of M2c:

| Item | Reason |
|---|---|
| RTSP 2.0; RTSPS and SRTP | RTSPS pull is done in M5c1 (`rtsps://`; R-S7); SRTP is done in M5c2b: a media whose SDP carries an SDES key is decrypted, and an `rtsps://` pull is TCP unless `transport=udp` and the SDP carries SRTP; RTSP 2.0 is not planned |
| UDP multicast transport; RTSP over HTTP tunnelling | Rare for pull |
| MP4A-LATM, G.711, Opus, PCM | Outside §2's codec scope; such tracks are skipped with a reason |
| H.264 packetization-mode 2; H.265 with `sprop-max-don-diff` above 0 | Interleaved, DON reordering; skipped with a reason |
| Credentials in the URL path or query (`?user=&password=`) | Done in M5c2a (R-T2 of its plan) |
| The RTSP server | M3b |
| ONVIF | Outside M2c |

### Backlog

Items accepted for later, not yet placed in a milestone:

- **Split `internal/e2e` by milestone, or run the transcode scenarios in their
  own job.** Done in v2.0.1: CI deals the package's tests out to shards
  (`cmd/osci`), and `make test` and `make cover` allow 40 min for a whole run.
  Before that, the package alone took over 10 min on the 2-core runners (CI run
  45755846031), so `make test` and `make cover` allowed 20 min; a split
  would bring the per-package time back down. With M5b1's four scenarios
  the package took 672 s in the `test` job of CI run 45822908337, and the
  `transcode-e2e-arm64` job's e2e step took 123 s, under its 10 min
  timeout, so that job needs no change; R-E10 splits it before a merge
  when CI reads above 17 min. After M5c1 the package took about 357 s on
  the host.

- **Per-input RTSP sync mode** (`?sync=sr|initial`): `sr` (the default) keeps
  M2c's confirmed sender-report rule; `initial` uses sender reports only for
  the first alignment and then trusts the RTP clocks, for relays whose
  arrival-based sender reports move with their publisher's pacing (a client
  that joins MediaMTX while its publisher starts gets one discontinuity; the
  e2e scenarios that pull from MediaMTX join after it settles, see
  `TestRTSPMediaMTXH264`, M3b1's `TestRTMPPlayMediaMTXPull` and M3b2's
  `TestRTSPPlayMediaMTXPull`).

- **Silent AAC placeholder parts instead of `EXT-X-GAP` entries.** GStreamer's
  hlsdemux2 (1.24 and 1.28) loads consecutive gap URIs, gets 404 and stops
  (`TestGStreamerClass/hls-fmp4-across-gap` is skipped with this evidence;
  `OS_PEER_LIMITS=1` probes the limitation). It would very likely make
  GStreamer play across an audio-less stretch, and also help hls.js if stalls
  are reported there.
- **VLC 3's start-up "no reference clock" pair on HLS fMP4 and DASH.** On
  HLS fMP4 it appears in about 20 % of runs whether or not segments are
  aligned (30-run R-F3 A/B: 7/30 before, 6/30 after). DASH was not part of
  that A/B; with R-F3 it appeared in 2 of 3 runs. `TestVLCClass` tolerates
  it on the `hls-fmp4`, `hls-ts` and `dash` rows, and `TestTranscodeVLC` on HLS
  TS (rulings R-T1c and R-T7a'). Next: investigate VLC's fMP4/DASH clock
  start, and measure DASH as HLS fMP4 was. Normal priority.
- **VLC 3 HLS-TS: R-F3 adds one deterministic clock reset at live start** (in
  `TestVLCClass` it lands on the loop seam of the 4× concatenated source,
  `hls/6.ts`; the 'no reference clock' pair follows in 1 of 30 runs).
  Measure with a seamless source. If the reset is real, start each TS
  segment's audio at or before the keyframe PTS (a TS-only layout; CMAF keeps
  R-F3's cut). Normal priority; before M7 if the soak uses a looping source
  with VLC.
- **Transcoder merger drops a child track it has not seen yet in an epoch**
  (`internal/transcode/merge.go`). The merger waits only for tracks already
  seen in the hub's current epoch. Since the M4a final fix wave, a burst of
  new-epoch copy frames no longer counts as stream time for the old epoch's
  hold, so late child output of an epoch the child has already delivered to
  is kept within `MergeHold` wall time (`TestMergerHoldAcrossEpochs`). What
  remains: when the copy path runs through a whole epoch, and into the next,
  before the child's first output of that epoch arrives, nothing makes the
  merger wait, and that output is dropped (`MergeDropped`). Seen only with
  unpaced input: unpaced `h264_aac_then_640.ts` with copy video and a child
  1 ms per frame drops all 282 epoch-1 audio frames. Live paced sources are
  not affected. Fix: seed each epoch's expected set with the child's audio
  tracks too, as the router already does with an encoded rung's video.
  Related (found reviewing the CI fix, not reproduced): with copy audio and
  a child respawn, the new epoch's first copied audio frame can still reach
  the hub before the child's IDR, because `merger.missing` checks only the
  hub's current epoch's expected set until the new epoch's first frame is
  written. Fix: when a candidate's epoch is above the hub's, check the union
  of both epochs' expected sets; add a copy-audio respawn subtest.
- **Root cause of VLC 3's "buffer deadlock prevented" on B-pyramid rungs
  (closed in M4c**, ruling R-T7b', Task 9:
  [notes](superpowers/notes/2026-11-25-r-t7b-root-cause.md), `Outcome: (a)`).
  It is a limit of VLC 3 reached by a conformant stream, not a defect in our
  output. At a clock reset at the live edge VLC flushes its decoders and
  re-buffers 1000 ms of PCR time; with our PCR 700 ms behind the written DTS
  (`timeOffset` − `pcrOffset` in `internal/ts/mux.go`) that feeds the decoder about 300 ms of the new segment's video, 8 access units
  at 25 fps, and with 6 frame threads libavcodec needs 8 packets for the
  second picture at reorder depth 1 and 9 at depth 2. With 8 fed and 9
  needed the line is logged; playback goes on. Proved both ways on the tree
  before the setting: on the pyramid with 5 decoder threads, or with the PCR
  400 ms behind the DTS, 0 of 16; without the pyramid with 7 threads 4 of
  16, or with the PCR 780 ms behind, 16 of 16. The earlier reading is superseded: the copied
  source has depth 2 too and passes because, with no encoder lag, its passes
  start without an audio lead, which moves VLC's reset one frame later;
  sliced threads only shortened that lead. `b-pyramid=none` (x264) and
  `b_ref_mode=disabled` (NVENC) stay. Why VLC resets at the live edge, and
  what a viewer sees at a reset, are VLC's side and stay under "Not
  determined" in the notes. Follow-ups: the PCR lead, low frame rates in
  VLC 3 and NVENC reference B-frames, below.
- **PCR lead: proposal to shorten it** (R-T7b'). In `internal/ts/mux.go`
  the written DTS is the stream DTS + `timeOffset` (126000) and the PCR is
  the stream DTS + `pcrOffset` (63000), so the lead = `timeOffset` −
  `pcrOffset`, 700 ms today; shortening it raises `pcrOffset`. A shorter
  lead feeds VLC 3 more video after a live-edge reset: one cell at 400 ms
  (`pcrOffset` 90000) gave 0 of 16 plays with the line on pyramid rungs. Not changed in M4c (controller ruling): it changes every TS
  output and narrows the A/V skew the mux tolerates, and one 16-play cell is
  its only evidence. Weigh those costs, and measure more cells, before
  taking it.
- **Low frame rates in VLC 3** (R-T7b'). At 15 fps with shipping settings
  (`b-pyramid=none`, the audio hold on) every VLC 3 play resets its clock
  once, at about 6 s, and logs "buffer deadlock prevented" (16 of 16 plays),
  since only 4 to 6 packets are fed against the 8 needed; at that reset the
  dump instance also logs about 5 pictures too late to be displayed, 544 to
  833 ms late. What a viewer sees there was not observed (no display
  capture). `TestABRMatrix`'s 15 and 10 fps rows have no VLC play, and a VLC
  row there would fail on the line today. The lever on our side is the PCR
  lead above.
- **NVENC reference B-frames (`b_ref_mode`), once R-T7b' is understood.**
  NVENC rungs run `b_ref_mode=disabled` always (R-C3), NVENC's analogue of
  `b-pyramid=none`: reference B-frames raise the announced reorder depth as
  the pyramid does, and depth 2 needs one packet more than VLC 3's
  live-edge re-buffer feeds at 25 fps. R-T7b''s cause is known; what is not
  is a margin that would admit depth 2 (the PCR lead and low frame rates,
  above), and `b_ref_mode` itself was not measured. Turning it on gives back
  NVENC's efficiency on cards that have it, and needs the VLC rows
  (`TestTranscodeVLC`, `TestABRPlayers`, `TestNVENCRecordedVLC`) and a ruling
  on R-C11's depth limit.
- **Full-GPU transcode path: decode, scale and watermark on the GPU**
  (R-C2). Will be done (the user, 2026-12-22), as a milestone of its own
  after v2.0.1. cuvid decode → `scale_cuda` → `h264_nvenc`, with
  `overlay_cuda`, so the decode, the scalers and the per-rung upload leave
  the CPU and the bus. It needs a watermark that renders on the GPU, and
  thumbnails taken from GPU frames. The comparison with v1 calls it the
  biggest real loss of the transcoder: with `hw: nvenc` v1 decoded and
  scaled on the GPU, and only a watermark brought each rendition's frames
  back to the CPU; v2 decodes, scales and overlays on the CPU, and NVENC
  only encodes. So a host sized for many NVENC streams of v1 should need
  more CPU here, most for 1080p50, 4K and H.265 sources. That is read from
  the code, not measured: measure the CPU per stream against v1 first.
- **`mixer://`: the video of one stream with the audio of another.** Will be
  done (the user, 2026-12-22), after v2.0.1, as a feature with its own
  design. v1's input was `mixer://<video>,<audio>`, with
  `?audio_failure=continue` or `down` (the default) for when the audio stops;
  v2.0 dropped it on purpose. The comparison with v1: nothing in v2 replaces
  it, and a radio channel with a picture or a camera without sound misses it;
  the effort is large.
- **Encoders of Intel and AMD GPUs (VAAPI, QSV)** (R-M4d). Will be done (the
  user, 2026-12-22), after v2.0.1. The comparison with v1: only hosts with
  an Intel or AMD GPU and no NVIDIA card gain, and nothing that worked is
  lost, since v1 accepted and advertised `vaapi` and `qsv` but created no
  device for them, so by its code the encoder failed to open and the
  transcoder respawned for ever ([flow-config-29](bug-review/flow-config-29-vaapi-qsv-advertised.md)).
  The effort is large, and it needs such hardware to test on.
- **Operator fonts for the watermark (closed in M5b1**, R-E8). The
  watermark's `font` names a font asset, uploaded through the asset API and
  probed by the child's FreeType; shaping and glyph coverage are the font's
  and the FFmpeg build's.
- **A fallback to libx264 can overload a host sized for NVENC** (R-C4):
  the overflow silently pays CPU for every rung that fell back. The count is
  exported since M5a (`openstreamer_transcoder_encoder_fallbacks_total`,
  beside `Stats.Child.EncoderFallbacks` and the child's warning). Letting a
  stream refuse the fallback is closed in M5b1 (`no_fallback`, R-E9); what
  remains is the overload on a host whose rungs allow the fallback.
- **A replaced active input leaves the hub silent until its successor
  delivers (R-E3).** A new pull input's connect time, nothing when the
  successor was already probing, up to `RetryInterval` (10 s) when only kept
  inputs in backoff are left; players see a discontinuity. The workaround is
  to add the new input, wait for the fail-back hold, then remove the old one.
- **A font that passes the probe and fails later respawns the child until
  the watermark is edited (R-E8).** A watermark the child cannot build is
  fatal (R-C9), so FreeType failing on later text crash-loops the ladder.
- **A refused ladder retries every 5 s for ever (R-E9).** On a host whose
  GPU is gone, a `no_fallback` ladder spawns, decodes to its first picture
  and exits every 5 s; `encoder_refusals` and `last_error` are the signs.
- **Hand-copied assets reach a running stream only at its next build, edit
  or API replacement (R-E7).** Nothing watches the directory.
- **HLS `MEDIA-SEQUENCE` and the DASH timeline go backwards on the same
  URL** (M5a's R-D5, R-D6). A rebuild, for an edit or a failure, and a
  process restart start a new packager, so a player that stayed on the URL
  must reload. Carry the sequence numbers and the availability start across
  generations.
- **A switch that stops serving a ladder's renditions as their own streams**
  (R-D3). Each rung is also `<name>_<label>`, which costs N packagers when
  HLS or DASH is on; a stream that serves only the presentation saves them.
- **A panic in one stream's goroutines takes the process down** (R-D5). The
  service manager restarts it and the config file brings every stream back;
  decide on per-stream recovery after the soak.
- **A per-stream API edit goes through a YAML node round trip** (R-D4): it
  drops blank lines, re-indents sequences, normalises the spacing of line
  comments, and loses the comments inside the edited entry and a line
  comment on its `name:`. A text-level splice of the one entry would keep
  the rest byte for byte. (A `PUT` of the document the stream already has
  writes nothing, since the M5a final fix wave.)
- **The login limiter and one address that invents names** (R-D8; M5c1's
  R-S10). Done in M5c1, before `server.api.tls_listen` exposed the API: at
  most 4 verifications are in flight per client address, so invented names
  can no longer hold the verification slots. Left, as R-S10's cost says: a
  spray of many names from one address is slowed only by each name's
  backoff and by PBKDF2's cost; there is no per-address failure block,
  because behind a shared address it would be a remote lockout; and behind
  a proxy all clients share the one cap.
- **Writers queue behind a slow apply and cannot be cancelled** (M5a final
  review). `server.apply` runs under one mutex, and a writer waiting for it
  does not watch its request's context. A teardown that hangs during a
  SIGHUP reload therefore blocks every API write until the process exits.
  Make the wait for the mutex cancellable, and bound the apply's wait for
  the supervisors.
- **`stopPackagers` runs before the View is published** (M5a final review).
  When an edit turns HLS and DASH off, `reattach` stops the packagers first
  and publishes the View after, so for some milliseconds a request still
  finds the stopped packager and gets its last playlist. Publish first.
- **Behind a reverse proxy every API client shares one IP for the login
  limiter** (R-D8, R-S10): a trusted-proxy setting that reads the forwarded
  client address for the login limiter. Until it exists the clients share
  the per-name limits and the one in-flight cap of 4.
- **A certificate per listener or per SNI name; client certificates; an
  encrypted key file; built-in ACME** (R-S2). Until then a TLS proxy in
  front; the key names leave room (`server.http.tls` beside
  `server.http.tls_listen`).
- **HTTP/2 on the TLS listeners** (R-S4). Off (`TLSNextProto` is empty), so
  a browser uses up to six HTTP/1.1 connections. Its proof is the HTTP-TS
  per-write deadline under HTTP/2's flow control.
- **A config key for extra roots** (R-S7; `https+insecure://` inputs came
  with v2.0.1).
  Until then the system's store, or `SSL_CERT_FILE` on Linux and the BSDs.
- **An RTMPS listen input on an address other than the server's** (R-S6):
  needs a certificate per listener.
- **Redirecting HTTP to HTTPS, and HSTS** (R-S4).
- **ffmpeg cannot listen on rtmps**: peer tests put it behind a TLS
  terminator (`testpeer.TLSFront`). A peer that is an RTMPS server by
  itself would remove the front.
- **A listen address handed from one stream to another in one edit** (R-D11):
  delete `a` and give `b` its URLs, or rebuild `a` off a port that `b`
  takes; the new owner may bind before the old one has let go, and gets one
  transient bind error that the supervisor's retry heals.
- **The listen-claim rule compares hosts as text** (R-D11): `localhost` and
  `127.0.0.1` are different hosts to it, host names are case-sensitive, and
  the multicast exemption needs an IP literal.
- **Per-generation counters hide crash loops.** A stream's `input_switches`,
  unmapped-track and clock-drift counters, and the transcoder's series,
  start again at 0 with each generation, which Prometheus reads as a reset;
  cumulative counters per stream would show a crash loop. **Revisit before
  M7's dashboards**: a panel built on the per-generation series would have
  to be rebuilt. M7 builds no dashboard, and the soak judge reads these
  counters reset-aware (M7 Task 11a: the bounds `stream-restart`, over
  `openstreamer_stream_restarts_total{reason="failure"}`, and
  `transcoder-exit`), so a crash loop stops the soak's clock, and the item
  stays open for the first dashboard.
- **RTMP: ffprobe sees an extra `subtitle:text` stream** when an
  `onMetaData` arrives mid-stream at an epoch change (M3 behaviour, seen by
  `TestAPIPeers`).
- **JSON stream bodies decode looser than YAML**: `encoding/json` matches
  keys case-insensitively and accepts duplicate keys, while the config file
  refuses both.
- **Transcoder: drop and count a persistently failing audio track instead of
  failing the pipeline.** An audio track the child cannot decode (or encode)
  makes the child exit; it is respawned and fails again, so one bad track
  crash-loops the whole ladder, video included. Drop that track after
  repeated failures, count it, and keep the video rungs running (M4a final
  review, M3).
- **`TestTranscodeRespawn`: add an HTTP-TS read** of the respawned rendition.
  The merger now waits for an encoded rung's video in every new epoch (the
  router announces it when it sends the epoch's first video frame to the
  child), so a direct output no longer gets the new child's first second
  of audio ahead of the IDR; an HTTP-TS read would pin that end to end.
- **DASH MPD stays `type="dynamic"` after the stream ends** (pre-existing;
  M3a). Players keep polling an MPD that will not change.
- **VLC 3 stops at any fMP4 HLS discontinuity**, not only at gaps: every
  failover ends playback (`Failed to create demuxer (nil) MP4`, then end of
  input). Reproduced with an ffmpeg-made playlist carrying one
  `EXT-X-DISCONTINUITY` (VLC 3.0.20), so it is a VLC defect, not ours. The
  docs should recommend HLS TS for VLC 3 users.
- ~~**PCR during audio-only stretches (`internal/ts/mux.go`). High priority for
  SRT, before the M7 soak** (ruling R-F2). The PCR PID is the first video
  track and the muxer sends PCR only on that PID's frames, so while video is
  absent (an A/V to audio-only failover) the TS carries no PCR, where
  ISO/IEC 13818-1 wants one at least every 100 ms. VLC plays through it
  (M3b3 Task 7 audio-only-stretch rows); broadcast IRDs may lose lock. Fix: move the PCR
  PID to a live track, or send PCR-only adaptation-field packets on the PCR
  PID while its track is silent; add a conform PCR-interval rule.~~ (Done on
  `fix/pcr-audio-only`: PCR-only packets on the unchanged PCR PID carry the
  PCR forward by the flowing tracks' elapsed DTS, PCRs never decrease within
  a time base and come at most 100 ms apart while frames up to 60 ms apart
  flow, and conform's `ts-pcr-interval` judges the HTTP-TS and SRT streams
  it reads, not HLS TS segments, between PCRs and from PCR to PES. Without a
  clock, audio written D behind the video holds the PCR for about D when
  the video stops. Landed, then reverted: CI's `TestLiveEditInputs/httpts`
  and `/srt` saw a 160 ms PCR step at the input switch, where the old
  input's audio ran on 200 ms below the video's last PCR before the hole.
  The video's PCR now steps 100 ms there and catches up, as after an
  audio-only stretch. Limits that remain, all for want of a clock: a hole
  of more than 400 ms (100 ms plus `pcrMaxLag`) after more than 100 ms of
  other tracks' frames is one step; video frames more than 100 ms apart
  with their audio written behind them (below the PCR, so no PCR-only
  packet) step by their own interval after one 100 ms lag, kept rather
  than grown; and frames more than 100 ms apart with nothing else flowing,
  such as video alone at a low rate or 8 kHz AAC alone, bring no PCR
  between them. A hole in which no track ran on more than 100 ms is one
  step by design, as conform's rule expects.)
- **PAT and PMT during a silent PCR PID track** (`internal/ts/mux.go`,
  found in the R-F2 review). Tables are written only before PCR PID frames
  (on video keyframes, or every 100 ms when the PCR PID is audio), so an A/V
  output whose video is silent (an audio-only stretch) carries no PAT or PMT
  until the video comes back. Nothing is affected today: HTTP-TS and SRT
  start each viewer's output with tables, and HLS each segment. An output
  that shares one TS among receivers who join at any time (UDP, multicast,
  an SRT push) would need it. Fix: let a PCR-only packet bring tables when
  the PCR PID's track has been silent for a while, then every 100 ms.

- **In-band SPS/PPS in the fMP4 video track** (`avc3`/`hev1`, or the
  parameter sets repeated in keyframe samples), so that decoders which ignore
  a new init segment decode resolution changes cleanly. ffmpeg's HLS demuxer
  (6.1 and 8) feeds every `EXT-X-MAP` into one mov demuxer, which skips the
  new `moov` ("Found duplicated MOOV Atom"), and decodes the 640x360 stretch
  of `TestHLSFFmpegAcrossGap` with the 320x240 parameter sets ("Reference N
  >= M", "corrupt decoded frame").
- **Timing-sensitive tests to watch in CI**: `TestSRTOpenContextAbortsListener`,
  `TestSRTLossyLink` (299 of 300 video frames) and `TestRTSPPlaySteadyState`'s
  UDP player (273 of 275 video frames, 0 RTP lost) each failed once locally,
  only under soak load, and passed alone and in CI.
  `TestShotsFromAudioOnlyChild`'s respawn row (M4c, `internal/transcode`)
  compares two paced runs, so it is a flake risk under load; it has not failed
  yet.
- **Flakes seen around v2.0.0**:
  - `TestKeyRefreshFFmpeg` (`internal/output/srtout`): being triaged (M7 Task 5).
  - `TestConcurrentWriters` (`internal/server`): being triaged (M7 Task 5).
  - `TestFailoverRTSPtoRTMP` (`internal/e2e`): being triaged (M7 Task 5).
  - `TestSupervisorRealChild` (`internal/transcode`): being triaged (M7 Task 5).
  - `TestServerDVROpenGap` (`internal/server`): being triaged (M7 Task 5).
  - `TestPeerCommandImageCancel` (`internal/testpeer`): being triaged (M7 Task 5).
  - `TestAPIEditOutputs` (`internal/e2e`): being triaged (M7 Task 5).
  - `TestOutputsMatrix/srt/slow-consumer` (`internal/e2e`), only under one
    starved CPU: being triaged (M7 Task 5).
- ~~**`TestStreamResyncAfterLoss` flake** (`internal/output/tsstream`, from
  M3b3): under load it now and then found one resync where it expects at
  least two ("1 is not greater than or equal to 2", once 0, sometimes with
  `DroppedEarlyAudio` 0); it passed alone.~~ (Done on
  `fix/flake-resync-after-loss`: a test defect, not a product one, and not
  from the PCR-only resume of `fix/pcr-audio-only`. The test paced its
  writes by waiting until the sink had written nothing for 20 ms of
  wallclock, which is not "the stream has caught up": before the first write
  the sink counted as idle at once, and a stream goroutine descheduled for
  more than 20 ms looked idle too. With a temporary marker (not committed),
  every failing run showed the stream making no progress across the paced
  stretch between the two bursts (no byte written from the first burst to
  the second, or none at all before the end), so the hub stayed in skip mode
  and reported both bursts as one `Lost`, or none before `Close`; passing
  runs wrote between the bursts. The test now runs in lockstep: after every
  frame outside a burst it waits until the sink has written all the stream
  was delivered (the hub's `Delivered` counter and the resync rules give
  the exact count), and a burst fills the queue only once the stream is
  blocked in the stalled `Write`; it asserts exactly two resyncs and the
  exact frame and early-audio counts. Under a whole-tree `-race` run plus
  10 CPU burners on 8 cores, alternated runs failed 11 of 100 before and 0
  of 100 after, with 60 of 60 more after under the `-race` load alone and
  40 of 40 on go1.26.12.)
- ~~**`TestAutopublishProtocols` flake** (`internal/e2e`, from M6.5): one
  RTSP row (cams-rtmp, cams-rtmps or cams-rtsp-udp) fails `probeAV`: ffmpeg
  6.1's ffprobe reports "Invalid data found when processing input" 0.8 to
  0.9 s after the publishers start. In osv2-ci-peers:m4a, with
  `-race -shuffle=off`, it failed 2 of 8 runs at M6t's base and 1 of 8 at
  its head (M6t final review), and once in M6t's first head run of the
  whole suite. That run also failed `TestTranscodeMatrix/t120/slow-consumer`
  (a reader that did not start at a keyframe), which passed alone, in the
  second head run and in 8 runs of the final review. Neither comes from
  M6t, whose code was token-identical when it failed; the cause of the
  first is not yet known.~~ (Done on `fix/autopublish-protocols-flake`: a
  test defect, not a product one. The test ran its seven RTSP ffprobes at
  once, all from 127.0.0.1, and the RTSP listener refuses a connection of
  an address that already holds 4 not yet playing (pkg/rtsp's
  `MaxPendingPerIP`, a deliberate cap) by closing it. On a slow machine
  four probes were still before PLAY when a fifth connected; its OPTIONS
  was unread when the server closed, so the kernel sent a reset, and
  ffprobe 6.1 reports the `ECONNRESET` (`ret=-104`) of the OPTIONS reply as
  "Invalid data found when processing input". Reproduced in
  osv2-ci-peers:m4a limited to 2 CPUs (4 of 16 failed) and 1.5 CPUs (2 of
  24); with a refusal marker in `pkg/rtsp` (a scratch change, not
  committed) each failure matched one refusal at pending 4 for 127.0.0.1,
  and the 38 passing runs had none. The test now runs at most
  `apRTSPPlayers` (3, one spare, as `srtpClients`) RTSP players at once:
  32 of 32 at 1.5 CPUs with no refusal, 16 of 16 at 2 CPUs and 16 of 16 in
  `make test-ci-peers`' container, all `-race -shuffle=off`, for about
  0.7 s more per run. `TestTranscodeMatrix/t120/slow-consumer`'s
  failure is another matter, not looked at here. V13 (v2.0.1): it was
  the server after all. `TestAVSyncOutputs` met the same cap, and so does a
  wall of 9 silent cameras, whose DESCRIBE waits 1 s for audio. The cap is
  now 32 per address and 512 in all, a refused connection is answered 503,
  and the test runs its seven RTSP players at once again. The RTMP
  listeners, which held 4 per address and 64 in all that neither play nor
  publish yet, follow the same rule since V16 (v2.0.1): 32 and 512, and one
  more is answered `NetConnection.Connect.Rejected`, or closed over RTMPS.)
- ~~**`TestABRRespawn` flake** (`internal/e2e`, from M4b): failed once in
  CI (PR #55, -race) with conform's `gap-duration` on hls-ts:
  `gap-1-1.ts` EXTINF 3600 ticks against `2-1.ts`'s 14400 (1 missing
  part).~~ (Done on `fix/flake-abr-respawn`: a test-side defect, in
  conform's rule and the test's completeness check, not a packager one.
  The kill lands right after rung 0's keyframe at K reaches the hub; the
  other encoders run on their own threads, so on a loaded runner a rung
  whose keyframe at K the kill beat has no frame in epoch 1's last
  segment, which closes uncut at the epoch change. R-B8 lists a gap for
  it, at the segment's Duration (rung 0's one frame), while each real
  entry lists its own media's span (R-B4: rung 0 3600 ticks, the copy
  rung up to 2 s; see "the respawn segment can raise TARGETDURATION").
  `gap-duration` compared the gap with every real entry within a frame,
  which no EXTINF can meet when they disagree; RFC 8216bis section 6.2.1
  asks only that gap durations add up to the absent media's, and section
  4.4.3.2 that clients not assume same-number segments match, so the gap
  matching one of them is right. The rule now asks that only when the
  real entries disagree (still every one when some EXTINF is within
  tolerance of all, and other gaps always), proved by
  `TestGapDurationUncutSegment` and `TestABRRespawnRungGap` (live), both
  failing before with the CI message. The gap variant's TS also lacks
  that segment's audio, which `assertCompleteABR` expected in every
  hls-ts variant: `TestABRRespawn` now allows a gap only there (epoch 1's
  last segment, never rung 0) and expects that audio missing from that
  variant only. Reproduced with the bundled transcoder pinned to 2 CPUs
  beside 3 busy loops: 5 of 20 failed, each with a rung at 50 epoch-1
  frames (its keyframe at K missing), the 15 passes all at 51; 0 of 25
  failed on 8 CPUs beside 8 busy loops. After the fix, under the 2-CPU
  load: 82 of 82 passed (12, 40, then 30 on the final code), 21 of them
  with the gaps that failed before.)
- ~~**`TestRTSPPlaySlowConsumer` flake** (`internal/e2e`): failed in CI (PR
  #55's coverage job, `-race -cover`) and once locally under load with
  "video 0 key" (expected false, actual true) in `resumesAtKeys`.~~ (Done
  on `fix/flake-rtsp-slow-consumer`: a test defect, not a product one.
  `resumesAtKeys` aligned the throttled player's capture to the hub's
  frames by their last video frames, assuming the player read to the
  hub's end. It need not: the slow proxy's 4 KiB receive buffer keeps the
  player slower than the stream after its 4 s pause too (about 18 to
  37 KB/s relayed against the stream's 48), so it skips again and again,
  and when the subscriber is still skipping at the hub's last keyframe
  (its skip began after it, or the send of that keyframe failed too) it
  is still skipping when the hub closes and never gets the rest (the
  hub's documented skip mode; no delivery carries that loss). The capture then
  ended early (22 and 13 hub video frames in the two failures), the
  alignment was off by as many frames, and the player's first keyframe
  was compared with a hub P-frame. Reproduced without load (2 of 9
  `-race` runs); with skip and close markers in `internal/hub` (a scratch
  change, not committed) for six of them, the one failure had the
  player's subscriber closed while skipping (41 frames lost) and the five
  passes did not, and, aligned at the start, every resume in both failing
  captures was a keyframe. `resumesAtKeys` now aligns at the
  session's start keyframe, the one hub keyframe under whose DTS every
  captured video and audio frame is a hub frame (exactly one is required);
  replayed on the nine captures, the old helper failed the two failing
  ones and the new one passed all nine with the same gap counts, and it
  still fails a capture edited to resume on a P-frame. Under load (other
  jobs plus a looping `go test -race` of `pkg/...`, `internal/pipeline/...`
  and `internal/timeline/...`, load average 7 to 22), all `-race`: 32 of
  32 with the markers, 6 of them with the subscriber still skipping at the
  close, then 32 of 32 on the committed code (1 to 5 gaps a run); 10 of 10
  in osv2-ci-peers:m4a. Review round 1: aligning at the start dropped the
  old helper's implicit check that the player keeps receiving to near the
  end (a scratch hub mutant that drops a subscriber's deliveries 50 after
  its first resume passed, 151 of 450 video frames read). `resumesAtKeys`
  now shares `tsOffset` with the TS readers (DTS compared only for TS, key
  flags always, so a GOP-multiple offset no longer fits) and, like
  `tsResumes`, requires the player's last video frame in the hub's last
  two GOPs (`requireNearEnd`); the mutant then fails 2 of 2, and the
  mutants that resume on a P-frame or start a session on one still fail.
  Its margin: a scratch 2 s relay stall 15.5 s in (not committed) left
  the last frame at hub video 436 to 438 of 450 (bound 400) in 4 of 4.
  All `-race`: 32 of 32 under the loop above (load average 2 to 6, no
  end loss), then 32 of 32 with ten CPU burners added (load average up to
  20, mean 14), 6 of them with the tail lost (last frame 420 to 444) and
  1 to 5 gaps a run; 10 of 10 in osv2-ci-peers:m4a.)
- ~~**`TestFailoverSearchSkipsRunningProbe` flake** (internal/pipeline, from
  M2a): about 1–2 % under parallel race load (7 of 320), before and after the
  arm fix; `stepTo` (failback_test.go) syncs with `Run` only by waiting for
  the readers and a 50 µs sleep, so `Run` can fall behind the fake clock. Fix:
  a handshake that `Run` is idle after each step (13 call sites); raise if CI
  hits it.~~ (Done in M5c2b, R-P21: `stepTo` waits until `Run` is idle and
  no attempt owes an item.) M4a runs added three that failed once under
  full parallel load and passed alone: `TestFailoverRTMPtoSRT`,
  `TestRTMPSharedPort` ("connection starts at hub video frame 274") and
  rtspplay's tests. `TestRTMPSharedPort`'s was not a load failure but a
  product defect, fixed on `fix/session-start-order` (next item).
- ~~**The start of a stream reached the hub out of order and in pieces**
  (three recurring test failures, diagnosed 2026-12-08; two were product
  defects that a viewer joining at the instant a stream starts could hit).~~
  (Fixed on `fix/session-start-order`.)
  - *An RTMP session's first second was not interleaved*
    (`TestRTMPSharedPort`, "connection starts at hub video frame 274", and
    its sibling "video received"). `flvFrames` held the first second of
    video to learn the DTS shift and passed audio through, so the hub got
    about 44 audio frames, then 26 video frames in a row. An RTMP player
    that subscribed inside that second was served video only (the FLV
    muxer's start hold is the same second) and ended at the first audio
    frame with a codec change the stream never had. Fix: the audio that
    arrives while video is held is held behind it and released in arrival
    order; an audio frame one second after the first one held, and the
    frame and byte bounds, end the hold too. The time to the first frame
    at the hub is unchanged (1.003 s for a 1 s GOP, before and after).
    One side effect: the first frame the Clock holds is now the keyframe,
    so the epoch's wall is the keyframe's arrival, where it was the arrival
    of the first audio frame kept (83 ms after the publisher's start for
    the fixture, 2 ms now); every wall time an RTMP-fed stream advertises
    is that much earlier.
    Proved by `TestFLVFramesHoldKeepsArrivalOrder`,
    `TestFLVFramesHoldAudioBound` and `TestRTMPSessionStartPlayerGetsAudio`.
    Fix round 1 (both reviews) changed four things around it:
    - *The limits.* With the audio held, an RTMP reader returns nothing for
      a session's first second, where the audio used to pass: an input with
      `timeout_sec: 1` was failed at 1 s and reopened without end while it
      delivered, and a publisher that came back 3 to 4 s after the last
      frame was taken for a stall, so a backup took over for a reconnect.
      The RTMP readers now report the frames they hold (`ingest.Holder`),
      and the pipeline counts them for both limits (§3.6, "Inputs").
      A video-only RTMP input with `timeout_sec: 1`, which never started,
      starts too. Proved by `TestStartLimitCountsHeldFrames`,
      `TestHeldFramesStall`, `TestStallLimitCountsHeldFrames`,
      `TestRTMPReadersReportTheirHold`, `TestRTMPPullStartsInsideItsHold`
      and `TestRTMPPublisherReturnsInsideTheStallLimit`.
    - *Audio that already flows is not held.* When a second of audio was
      returned before the session's first video frame (a publisher whose
      video starts late), the audio is on its way to the hub and is not
      held. The threshold is the Clock's align window: audio out for less
      is still held by the Clock. For a video+audio layout whose audio
      leads by 1 to 5 s (the Clock still holds it, waiting for a keyframe)
      this gives the start's order up again; the output-side guard below
      keeps a player that joins there. `TestFLVFramesAudioAlreadyOut`.
    - *The audio's bound does not end the shift's learning.* The audio's
      second releases what is held and lets the audio flow; video is still
      held, alone, until the second keyframe or a second after the
      session's first video frame, as before the audio was held, so a
      publisher with negative composition offsets whose video stops for a
      second after its first frame no longer loses a B frame.
      `TestFLVFramesAudioBoundKeepsLearning`.
    - *The output-side guard.* `flv.Muxer.Expect` takes the hub's tracks at
      subscribe: a start hold that ends on a second of video alone carries
      the hub's audio track all the same, so the audio that follows is not
      a codec change. rtmpplay and rtmppush call it. Such a connection
      still starts with up to a second of video before its audio.
      `TestMuxExpectedAudioIsCarried`, `TestPlayAudioBehindASecondOfVideo`,
      `TestPushAudioBehindASecondOfVideo`.
    Fix round 2 (review 3's three Minors):
    - *Quiet inside the hold before the start limit.* An input that held
      half a second and went quiet was judged only at its start limit
      (10 s), with an error naming the stall limit. Until its start limit,
      a Holder that has returned no frame has its hold looked at every
      stall limit (`Pipeline.lookSooner`), so it fails one stall limit
      after its last held frame, as at 29427bb.
      `TestHeldFramesStallBeforeTheStartLimit`,
      `TestHolderWithoutFramesFailsAtTheStartLimit`.
    - *A wall bound on the hold.* Frozen video timestamps with no second
      keyframe kept the hold, and so the input, alive for up to 512
      frames. The hold now also ends 2 s of wall time after the session's
      first video frame. `TestFLVFramesHoldWallBound`.
    - *Expect only flowing audio.* `hub.TrackConfig` carries the track's
      `LastDTS`, and `Expect` takes the audio only when its last frame is
      at most 1.5 s behind the newest video frame: a stream that went on
      with video alone is not announced to a joiner with audio.
      `TestMuxExpectSkipsStoppedAudio`.
    Still open (by reading, not measured): an audio-only layout fed by a
    publisher that sends video too starts later than before by the time
    its video began after its audio, under a second (the audio is held
    behind video that the layout drops; the ingest does not know the
    layout).
  - *A fresh hub's first release was not one step* (`TestTLSOutputs`,
    "publish over RTMPS, play over RTSPS": an SDP with the audio track
    alone, about 3% of runs). A Clock release reached the hub one
    `Hub.Write` at a time, audio first, so the hub was live with only its
    audio track listed until the keyframe was written; an RTSP DESCRIBE
    there got a frozen audio-only SDP and its session ended at the first
    video frame. Fix: `Hub.WriteAll` writes a run of frames under one hold
    of the hub's lock, and the pipeline's writer sends each run with no
    anchor, pacing sleep or context error inside it that way. That test is
    phase-locked to the window (the fixture's 1000 ms GOP ends the FLV
    hold on one of its 100 ms DESCRIBE ticks), which is what makes it a
    good detector: keep the GOP and the tick. Proved by
    `TestWriterReleaseReachesTheHubWhole`,
    `TestPipelineStartNeverLiveOnAudioAlone`, `TestHubWriteAll*` and
    `TestDescribeNeverAudioAloneAtStart`. Fix round 1: the one step is for
    a hub that is not live yet; into a live hub, which has its subscribers
    and whose lock a step holds, the writer ends a step at 64 frames
    (`TestWriterBoundsAStepIntoALiveHub`). Left open: a paced input whose
    audio at or after the keyframe's PTS arrives before the keyframe with
    a pacing sleep in between (none of the file fixtures does it).
  - *`stepTo` called the pipeline idle during a Read that returns at
    once* (`TestSourcesLayoutClaim`, 0 or 26 to 49 of 50 frames; test
    harness only, no viewer could hit it). `countedReader` now keeps
    `reading` and `acked`, and a reading fake reader with a ready step is
    behind. Proved by `TestStepToWaitsForAReadyRead`. Fix round 1: `acked`
    is also read when a Read begins, for a reader that was read before its
    wrapper had it (`TestCountedReaderStartsWhereItsReaderIs`).

- **ABR: the respawn segment can raise TARGETDURATION** (M4b). While the
  child respawns, the copy rung goes on in the old epoch but rung 0, the
  encoded anchor, is silent, so the presentation's last old-epoch segment
  closes only at the epoch change or `MaxDuration`, without a cut. Each TS
  variant lists it with its own span (R-B4; in `TestABRRespawn` rung 0's
  part held one frame and the copy's 2 s), so a variant's EXTINF and
  BANDWIDTH are honest, but when the copy rung runs past the target the
  shared TARGETDURATION of the TS variants (and the CMAF one) rises, and it
  never shrinks. Before M4b Task 7's fix the segment carried the anchor's
  short duration for every variant, which was the real defect. Fix if it
  matters: close the old epoch's segment when the anchor rung's child
  exits, or cut it at the target for the rungs still running.
- **ABR: rung 0's extra x264 IDR at `keyint=600`** (M4b). x264 places an
  IDR on its own 600 frames after the last one. A source GOP above 600
  frames therefore gives rung 0 an IDR where the source, and so the copy
  rung, has no keyframe; the segmenter cuts the presentation there, and
  R-B8 leaves every rung without a keyframe at that PTS out of the segment,
  so it lists a gap for one segment. Fix: raise `keyint` above any accepted
  source GOP, or let only the forced IDRs at source keyframes cut
  (`keyint=infinite`).
- **ABR: an encoder beyond the presentation merger's cap** (M4b final
  review, C1; ruled). The presentation merger's hold follows the encoded
  rungs' lag up to 4 × `MergeHold` (8 s). An encoder further behind in
  stream time (x264's default delay of about 30 frames below about 4 fps,
  or a longer lookahead) misses every barrier: the rungs that miss are out
  of every segment while it lasts, and when the copy rung opens the epoch
  it keeps the anchor (R-B8 (1) lets rung 0 in only at a keyframe at or
  above the open segment's Start, which a rung more than a segment late
  never has). Visible in `live.Packager.Rungs` and its warning. Fix if it
  matters: have the child report its encoder delay in Hello and size the
  hold from it, bound the encoder's delay at low frame rates
  (`rc-lookahead`, `sync-lookahead`), or delay the copy rung by the
  measured lag instead of holding it.
- **ABR: the presentation waits up to 8 s for the first epoch's rungs**
  (M4b final review, C1; ruled; narrowed in M4c). Since M4c a new epoch's
  first frame waits 1.5 × the lag learned in an earlier epoch (§3.5), so
  only an epoch with no lag learned before it waits the full 4 × `MergeHold`
  of wall time for the encoded rungs announced for it: the first epoch of a
  run, or one after every earlier track's lag was pruned, since a 10 fps
  encoder needs 3 s. A child that says Hello and is fed but never delivers
  in that epoch stalls the presentation for 8 s before the copy rung opens
  it. Fix if it matters: have the child report its encoder delay in Hello
  and size the first hold from it.
- **Low-fps A/V interleave in the rendition hubs** (M4b final review). The
  rendition mergers keep the fixed `MergeHold` (M4a is frozen). Where an
  encoded rung trails its audio by 2 s or more of stream time (15 fps and
  below), the rendition hub's audio is written ahead of its video, up to
  the encoder's delay, and can open the epoch (`requireVideoFirst` is off
  for the M4b low-fps fixtures' rendition hubs). Cost: outputs that
  interleave by arrival (HTTP-TS, RTMP, SRT) carry audio that far ahead of
  video; the packagers place audio by PTS. Fix: give the rendition mergers
  the presentation merger's lag-following hold.
- **ABR segmenter and packager, degraded paths** (M4b final review, ruled
  Backlog):
  - the take-back (`uncut` then `openAt`) drops audio below the new Start
    that the taken-back segment had kept as Late. Cost: an audio blip
    after a take-back;
  - the promote-cut path closes the segment with `duration` −1, so
    `finish` fills `VideoDurations` there although the doc says a cut
    never does. Cost: a variant EXTINF from the rung's own span at that
    one segment;
  - `buildTSMaster`'s BANDWIDTH is inflated by a one-frame variant part (a
    part's bytes over a one-frame duration). Cost: a briefly over-stated
    BANDWIDTH after a respawn;
  - a rung that leads the anchor and has no keyframe at the cut K keeps
    its frames past K in the closing segment (R-B8 (3) moves only from a
    keyframe at K) and is left out of the next. Cost: one part running
    past its segment, flagged by conform (`extinf-matches`,
    `variant-aligned`); needs a merger miss and a missing IDR at once;
  - when copy audio opens an epoch the barrier's rung-0-first step is
    skipped, so a copy IDR can precede rung 0's (R-B8 (1) and (3) catch
    it, degraded).
- **osdev tests: `free()` has a port race** (M4b final review). The helper
  closes a listener to learn a free port, which another test can take
  before osdev binds it. Cost: a rare osdev test flake. Fix: let osdev
  bind `:0` and report the port.
- **HLS fMP4 gap EXTINF after heavy loss** (pre-existing M3b3 behaviour,
  ruled outside M4b's frozen non-ABR scope). After a slow consumer on a tiny
  queue loses every audio frame of a segment, the audio playlist's gap
  entry gets EXTINF = the segment's duration, a PTS span (14400 ticks),
  while the encoded rung's part, a B-frame part cut short by the loss, has a
  DTS-sum duration (7200): conform's `gap-duration` fires. Needs B-frames, a
  segment truncated by a loss and an audio gap. Repro (M4b Task 7):
  `packABR(t, loopSteps(pres, 3), 8, &handBursts{every: 10, n: 8})`. Cost
  if left: strict validators flag a gap EXTINF off by up to a part.
- **A publisher replaced on a listening input, and the lead** (v2.0.2). The
  lead rule of §3.2 applies to the first epoch of an input the pipeline
  activates. A listening reader (`publish://`, RTMP, SRT and RTSP in
  `mode=listen`) that takes a new publisher within its stall limit reports a
  discontinuity instead, which keeps the chain rule: a publisher that hands
  over a backlog longer than the gap it left (a relay that pushes its GOP
  cache at each connect) still moves the stream ahead by the difference, at
  each reconnect. An encoder hands over none, and a publisher that comes
  back after the stall limit is a new activation, under the lead rule. To
  close it, the readers would tell a new publisher from a break of the
  timeline, and the pipeline would pass it to `Clock.Break` as a new input.
  Found beside it, in the Clock, and not fixed here: a track that joined a
  pending epoch which holds no frame yet (video alone, before its keyframe)
  takes a jump back of its timestamps for back steps. A looped TS source
  without audio that is joined after the last keyframe of a pass, and whose
  passes repeat the same timestamps, emits nothing from then on (five passes
  of 75 frames with one keyframe, joined at frame 50: 375 back steps and no
  epoch). The lead rule keeps its own drop clear of it: the frames it drops
  do not join (`TestLeadDropAcrossLoop`).
- **DASH timeline overlapping itself across an in-epoch PTS jump** (ruling
  in M4b, accepted; non-ABR too). S@t is a segment's earliest presentation
  time and S@d its media's decode duration (`timeline-matches-media`
  requires that). Where an encoder reorders across a source PTS jump inside
  an epoch, the decode duration is short in the segment before the jump and
  long in the one after, so a Representation's S@t + S@d passes the next
  S@t, by up to the jump (x264 at `TestABRRespawn`'s loop seam: 8640 ticks,
  96 ms). conform's `variant-aligned` ends a segment at the earlier of S@t +
  S@d and the next S@t. Cost if wrong: a player that does not trim at the
  next S@t could render up to the jump twice. Making S@d the presentation
  span instead would break `timeline-matches-media`; a ruling for DASH as a
  whole.
- **GStreamer on a sliding live DASH window** (ruling R-B9; found by
  `TestABRPlayers`, not ABR-specific, and M3 had no GStreamer DASH row).
  GStreamer 1.24.2's dashdemux2 skips segments after each MPD update that
  evicts some, asks for fragments ahead of the live edge and stalls, on our
  output and on ffmpeg's dash muxer alike (`TestABRPlayers/gstreamer/dash`
  skips on GStreamers before 1.28; `OS_PEER_LIMITS=1` probes it). With a
  window that does not slide it plays ours, but its first buffer comes 8.5
  to over 12 s in (it finds new segments only at each 2 s MPD refresh while
  joining 6 s behind the edge with a 10 s buffer). Both 1.24.2 and 1.28.2
  play a window they join young (M6.4 Task 15: first segment 0, first buffer
  in about 0.1 s); on 1.28.2 a window a few evicted segments in still
  played and one past about 8 evicted got no buffer in 12 s, so what
  decides a join is how far eviction has gone, not the number of Periods.
  1.28.2 passes the 12 s pass rule on ours only when it joins young (first
  buffer after 4 to 8 s; `TestABRPlayers` now joins with four of the
  window's six segments listed: joined at five it failed 2 runs in 8 on
  1.28.2, at four it passed 12 of 12, first buffer after 6 to 8 s), but
  over 30 to 40 s runs
  it decoded 300 to 390 video buffers and once jumped forward 17 s (PTS
  14.4 to 31.8), and it stalled on ffmpeg's reference altogether. Our MPDs
  were checked across refreshes (fixed `availabilityStartTime`,
  `startNumber` advancing with each evicted S, every S@t unchanged,
  segments listed after their availability time). **Gate before M7 if the
  soak uses GStreamer:** settle 1.28's long-run behaviour on our live DASH
  (check whether the replay's loop-seam gaps, S@t above the previous S@t +
  S@d by 96 ms for video and 80 ms for audio, explain the jump, and run it
  against a seamless source); otherwise the soak's GStreamer clients use
  HLS. VLC 3.0.20 and ffprobe play the same output.
- **libx264 output varies between runs of the same input** (M4c Task 10).
  Two transcodes of the same clip gave byte-identical t180 frames in
  150 of 150 in some runs and 5 to 60 of 150 in others, with every PTS, DTS,
  key flag and epoch equal and the decoded pictures within a mean difference
  under 1 (at most 0.99). libx264 is meant to repeat its output for the same input and
  settings with threads (its `non-deterministic` option is off), so the
  encoder's input may vary between runs (the decoder, the scaler or side
  data). `TestPictureFrozen` and the native rung tests compare encoded rungs by
  timing exactly and by decoded picture within 4 of 255 for that reason.
  Find what varies; a deterministic path would let them compare bytes.
- **Thumbnails read BT.709 sources with the BT.601 matrix** (M4c Task 6).
  The shot scaler converts the range to full but keeps the source's YUV
  samples, and a JPEG (JFIF) is decoded with the BT.601 matrix, so an HD
  (BT.709) source's thumbnail has a slight hue shift. Fix: convert the
  matrix in the scaler (`sws_setColorspaceDetails` with the frame's colour
  space as source and BT.601 as destination).
- **`make test-nvenc`: shared mode and the refusal guard** (M4c Task 11).
  `OS_NVENC_SHARED=1` (warn instead of refusing when other NVENC sessions
  exist; session assertions become "rose by 3") is untested. The opt-in
  gate is done (M4c final review): the NVENC device tests (e2e
  `testpeer.NVENC`, native `nvencOrSkip`, and `cmd/ostranscoder`'s
  `TestProbeFlag/device` and `TestChildEncoderFallbacks`, which skip only
  where `/dev/nvidiactl` exists) skip without opening a session unless
  `OS_NVENC=1` or `OS_REQUIRE_NVENC=1`, which only the script sets after
  its refusal check, so a plain `go test` or `make test` on the GPU host no
  longer bypasses the refusal.

- **M5c2a's backlog** (the plan's "Out of M5c2a", and the costs its rulings
  accept):
  - MIKEY key management for SRTP, which GStreamer and MediaMTX speak:
    not in M5c2b, whose SRTP is SDES only (R-P3), so with
    `server.rtsp.srtp` on they cannot play the RTSPS listener. Listed again
    in M5c2b's backlog below.
  - Masking the users' password hashes in `GET /api/v1/config` with R-T8's
    mechanism: done in v2.0.1.
  - Secrets encrypted at rest with an external key, a secrets file, or
    environment references (R-T7): whoever reads the config file reads
    every stream secret.
  - Scrubbing bare `name=value` text outside URLs in logs (R-T2): nothing
    logs a bare request path today.
  - R-T2: a credential under a name the rule does not know (`?p=`, `?k=`) is
    shown until the name is added to `redact.SecretName` (one line and one
    table row each).
  - R-T3: the device is always an oracle: an editor who can create streams
    tests a guessed password through a probe stream against the camera or
    the platform; no API design removes that.
  - R-T8: a secret in a YAML comment is masked for good by a round trip
    through the editor; a URL the
    parser cannot read is shown as `xxxxx` and must be retyped.
  - R-T9: the two distinct refusals tell someone without the passphrase
    that a stream name is live, and the limiter is per address, so players
    behind one NAT share it (five typos by one refuse the others' encrypted
    requests for up to 10 s).
  - gosrt's key-refresh retransmissions: a rare retransmission around a key
    refresh cannot be decrypted on a lossy link. Report it upstream or patch
    it in our wrapper.
  - `srtout`'s limiter scans the whole table on each untracked failure once
    it holds 4096 keys.
  - `conform`'s SRT read quotes the raw URL when an `srt://` URL does not
    parse (before M5c2a too).

- **M5c2b's backlog** (the plan's "Out of M5c2b", and the costs its rulings
  accept):
  - MIKEY key management for SRTP (GStreamer, MediaMTX): not in M5c2b
    (R-P3). With `server.rtsp.srtp` on, a MIKEY-only player cannot play the
    RTSPS listener and is served by the plain one; a MIKEY source cannot be
    pulled with SRTP.
  - The `AES_CM_128_HMAC_SHA1_32`, AES-256 and AES-GCM (RFC 7714) suites,
    MKI, rekey and a non-zero key derivation rate (R-P2, R-P8). Until then a
    source that offers only those is skipped with `SRTP suite not
    supported`, and a pull that joins a source whose key has run past 65536
    packets fails authentication, since SDES signals no rollover counter.
  - `auto` trying UDP on `rtsps://` (R-P13): today it is TCP, as at M5c1.
  - `logging.Scrub` judging the rest of a line (R-P18): see `logging` under
    M5a's deferred minors.
  - The five costs of R-P18's rule (Task 1 of the M5c2b plan): under a `url`
    key, a value that rule 3 shows as the bare mask does not resolve on
    write-back when the stream API shows another form of it, so it is
    retyped after an edit of the config, as under frozen exception 14; a
    scalar that is not under a `url` key and does not start with a URL keeps
    the token view (`see http://gw/f?u=rtsp://admin:p wSECRET@cam/s` still
    shows ` wSECRET@cam/s`); a tab in place of the space in such a scalar
    still shows the tail; a secret whose tail reads as a clean continuation
    of the token round's form still shows that tail; and, a gap of the token
    round that predates the rule, a URL after a `#` inside another URL's
    fragment value keeps its secret in a scalar.
  - R-P9: a source with more than 8 SSRCs under one key has the packets of
    the ninth dropped and counted (on a pull as `reason="auth"`, at the
    server as a protocol error); the cap is a constant.

- **M5d's backlog** (the plan's "Out of M5d", and the costs its rulings
  accept):
  - Headers for a second host (R-D8): a per-input list of further hosts,
    so that an origin whose segments live on a CDN host that needs the
    same header plays; a cookie jar. Until then a redirect or a playlist
    URI to another host or port gets no header, and such an origin fails
    with its own status.
  - `program` chosen by service name (the SDT).
  - `program` and `pids` on an HLS audio rendition (R-D3): today they
    apply to the variant's playlist, and the rendition is not filtered.
  - A per-input stall limit, retry interval or fail-back hold (R-D12):
    `timeout_sec` is the start limit only.
  - Comments that `config.Mask` shows (R-D11, Task 6's pinned costs): a
    commented-out header whose name is one plain word with no secret-like
    part (`# Custom: …`, `# Accept: …`), a commented flow line
    (`# {X-Api-Key: …}`), a value on a comment line of its own, and a
    comment dropped inside a flow collection that only the line before
    marks as a header's (`Authorization: [ # …`, `{ # …` on the line after
    `headers:`, `? headers` then `: { # …`). Hiding them needs the line
    before, state across lines.
  - Rule (b') for `_` names: a commented-out header whose name holds a `_`
    (`# api_key: …`, `# access_token: …`, `# X_Api_Key: …`) is shown even
    when it is a secret name; extend the rule to the `_` secret names that
    are no config keys (`tls_key` and `srt_passphrase` are), over-masking
    a comment being the safe side.
  - The programs a source lists, in the status: today they are in
    `last_error` when the chosen one is absent, and nowhere otherwise.
  - Skipping certificate verification for an `https` input (v1's
    `insecure_tls`).
  - R-D10: an edit of a URL's path or query means retyping its headers,
    since a mask resolves only against the stored input with the same URL.
  - An unknown input-level JSON key is echoed by `DisallowUnknownFields`
    (`unknown field "…"`) in a 400: before M5d too, and outside R-D9.
  - The number of inputs is not capped before `Unmask`: a 1 MiB body of
    many inputs, each with one mask, gets one refusal per input (before
    M5d too, for URL masks).
  - `stream.checkErr`'s scrub drops the `:` after a redacted RTMP stream
    key (`…/live/sexxxxx program …`); cosmetic, and before M5d too.
  - Segments of a previous generation still 404 after a rebuild, without
    DVR: a rebuild makes a new packager, and the evicted-segment grace
    lives in the old one. A stream with DVR closes it for the players that
    need it: a rolling `/dvr/` playlist keeps its numbering across a
    rebuild (M6.2's R-DV18); `/live/` stays per generation.

- **M6.1's backlog** (the plan's "Out of M6.1", and the costs its rulings
  and reviews accept):
  - Containers: MKV, WebM, AVI, FLV, MPEG-PS; `.m2ts`/`.mts` (192-byte
    packets). A playlist of several files in one input. Edit lists beyond
    the first media time and the leading empty edits (counted as
    `edits_ignored`).
  - `#` in a VOD path, the first relaxation of R-V4 (no redaction rule
    fires on a fragment without `=` or a nested URL).
  - File management beyond upload and delete: rename, move, create and
    delete directories, a recursive listing or a search; resumable
    (ranged) uploads; read-only mounts and per-mount quotas; VOD support
    in `osdev`.
  - Zero-copy raw downloads that keep the fixed error texts: VOD files and
    assets are served through a wrapper that answers a read or seek error
    with a fixed text, which loses Go's sendfile path (an `io.WriterTo` on
    the wrapper that delegates the copy alone to the `*os.File`). Until
    then a large raw download costs a CPU copy.
  - Deletes through a chain of links: a delete compares the target with an
    input's first entry and its final file only, so a link in the middle
    of a chain, or a link to a directory an input's path goes through, can
    be deleted while a stream reads through it (the stream fails at its
    next pass and recovers when the link is back). A hop walk with
    `os.Root.Readlink` would refuse them.
  - The identity check of a delete inside `Library.Delete`, under its
    mutex: today a delete racing an upload that creates a missing target
    compares names only.
  - A minimum pass time aware of the file's duration, so a file shorter
    than 100 ms loops at real time. (The byte term of the equal-DTS floor
    was done in the final fix wave.)
  - A cap on `last_error` in `Supervisor.fail` (for example 2 KiB, cut at
    a rune), a second line of defence behind the count bounds where an
    error text is built from a list a file or a peer controls (the final
    review's hand-over note for M6.2 to M6.5).
  - A TS pass's packets that give no frame are charged to the floor by
    their bytes only (128 MiB/s), not as steps: the TS reader returns
    only frames.

- **M6.3's backlog** (the plan's "Out of M6.3", and the costs its rulings
  and reviews accept):
  - A webhook queue that survives a restart (a disk spool): delivery is at
    most once across a restart (R-W11); the file target is the durable
    local journal meanwhile.
  - `Retry-After` honoured, and a per-target backoff setting: on
    2026-11-30 the user chose `max_attempts` alone (R-W10 as amended).
  - Client certificates (mTLS), OAuth and secret rotation for HTTP
    targets; a receiver accepts two secrets while one is changed.
  - A per-target delivery counter (`X-OpenStreamer-Delivery`), so a
    filtered receiver can detect a drop (R-W4).
  - Rotation by time, and compression of rotated files (R-W9).
  - The webhook URL's path and query hidden in the config text too
    (R-W18): today an editor reads a capability URL's secret path there.
  - A seam inside `events.Bus` to prove that the stop ends the bus before
    the webhook service (Task 9's surviving mutant).
  - A hard link inside `webhooks.file_root` to a file of the assets
    directory is not detected (R-W1.4's accepted cost).

- **M6.4's backlog** (the plan's "Out of M6.4", and the costs its rulings
  and reviews accept):
  - GeoIP, a country per session (v1 read a MaxMind file). Done in v2.0.1:
    `sessions.geoip_db`, read by `oschwald/maxminddb-golang/v2`.
  - v1's playback policies: allow and deny lists by IP, country,
    User-Agent and Referer domain, named and shared by streams. Done in
    v2.0.1: the top-level `policies` section, which a stream or template
    names in `playback_policy`.
  - `Forwarded` (RFC 7239) and the PROXY protocol as sources of the client
    address (R-SE19): one more reader in `ClientIP`.
  - Two token secrets at once, for a rotation with an overlap (`Verify`
    tries each); a token bound to an IP; a token of a stream wildcard.
  - RTSP Basic or Digest as a token carrier, for a player that sends the
    query neither at `DESCRIBE` nor at `SETUP` (R-SE8).
  - A limiter for players that retry a refusal without a pause: VLC and
    GStreamer `srtsrc` reconnect about 85 times a second after an SRT
    rejection, and ffmpeg's DASH reader retries a mid-play 403 at about
    3000 requests a second (Task 0's P5); each attempt is one gate check
    and one count of `openstreamer_play_refused_total`.
  - A counter for a playlist the rewrite refuses with 500: today the log
    line, at most once every 10 s, and the 500s show it (Task 14).
  - **HTTP-TS has no connection cap.** Done in v2.0.1: the limits of
    `sessions` (`max_players` and the two beside it) hold for it when their
    key is set, and only then. Without one, the media listener and `httpts`
    accept as many `stream.ts` requests as the host does, so neither the
    HTTP-TS sessions nor their events (which the inferred sessions' rate
    limit does not cover) are bounded, as the RTMP, RTSP and SRT ones are.
  - A cache of verified tokens, or a pooled keyed HMAC, per secret
    generation, if a slower host misses R-SE16's 5 µs budget for a
    protected request (Tasks 1 and 6 measured 3.2 to 4.6 µs on a loaded
    host).

- **M6.2's backlog** (the plan's "Out of M6.2", and the costs its rulings
  and reviews accept):
  - A free-space floor (`dvr.min_free_mb`) that stops recording before the
    disk is full (R-DV9): today a full disk drops and counts segments, and
    retention alone frees it.
  - An open range as an `EVENT` playlist (R-DV11); rebasing timestamps
    across sessions at record time (R-DV10), so a session boundary is no
    timestamp reset; a packager that muxes no TS for a DVR-only stream
    (R-DV2); a grace for ranges longer than 15 minutes (R-DV14);
    `Cache-Control` on VOD playlists and segments.
  - **Export of a recorded range as a file: will be done** (the user,
    2026-12-22). What v2.0.1 records is enough, with nothing decoded: the
    parts are CMAF, and the index names each rendition by its label
    (`trackRec.Name`, v2.0.1; an older recording falls back to the height).
    - *Routes.* `GET /api/v1/streams/{name}/dvr/export` for the `viewer`
      role, and `GET /dvr/{stream}/export.{mp4,m4s,ts,m4a}` for viewers,
      behind the stream's `play_auth` and policy and off unless a switch of
      the stream allows it, with an `export` token action of its own.
      Parameters: `from`, `dur` (at most 21600 s), `rendition` (`first`, a
      label or `none`), `format`, `cut` (`keyframe` or `exact`) and `gaps`
      (`refuse`, `join` or `keep`).
    - *Formats.* Fragmented MP4 and progressive MP4 (both with `Range`),
      M4A or ADTS for the audio alone, and MPEG-TS for H.264 and H.265 (no
      `Range`: it is muxed as it is sent); AV1 in TS is a 422. A job with a
      spool directory only for TS with `Range` and for uploads.
    - *What the exporter must do.* Pin its chunks in memory, since the
      sweep's grace covers 15 minutes at most; rebase the media time of each
      period by its wall, since it resets at a session; start at a segment
      that is neither `forced` nor `open`, and drop or hide by an edit list
      what lies before the first keyframe; join periods only when their
      inits are the same bytes, else answer 409 with the ranges that can be
      exported.
    - *Limits.* Exports at once per server, stream and user, a byte rate, a
      longest pin, and a write deadline that rolls: the API server's 60 s
      and DVR's 10 s per response would cut a long download.
  - A lock against two servers on one `dvr.dir`: nothing stops two writers
    today, and the README warns.
  - Single flight per body-cache key: two concurrent misses of one rolling
    key both build (Task 11's review); a burst on a cold key costs a few
    builds, then the 1 s TTL holds. The builds of a library are bounded at
    four at once, and a request waiting for a slot takes a body built
    meanwhile from the cache (the final review's I-2); a compact per-chunk
    listing kept in memory, so a build decodes no index, would cut each
    build's cost too.
  - The grace does not survive a restart: chunks below the floor in their
    grace are listed again at the open (the floor starts at 0), and the
    first sweep retires and deletes them at once when nothing was served
    since the start; a player from before the restart may lose its oldest
    segments. The first request also races the first sweep between `run`
    and `served` (the final review's Minor 4).
  - The timeline's `oldest` falls back to the floor's chunk's start when
    the floor's wall is not known (an index that could not be read, or a
    floor in a hole a recovery cut), so it can be below the floor (the
    final review's Minor 10); keeping the wall of every listed segment's
    start in the summaries would remove it.
  - Only one period is skipped after an unclean stop, so two failovers in
    the last 10 s before a power cut can hand an init URL out again; R-DV8
    as written (the final review's Minor 13).
  - A cached merge of the sealed chunks' ranges for the timeline: today each
    route call merges every listed chunk's summary ranges under the
    recording's lock (Task 6's review).
  - Re-checking at each apply that the `dvr.dir` in use, the one the
    process started with, is still clear of the config's other paths;
    `CheckPaths` judges the new document only, and `webhooks.file_root`
    has the same gap (Task 12's review).
  - Two spec clones per `/dvr/` request (the gate's lookup and
    `dvrAllowed`); one would do (Task 12's review).
  - One exported predicate for control and bidirectional characters in
    paths, used by `vod`, `redact` and `config` (three copies today), and
    `webhooks.file_root` refusing the same set as `dvr.dir` (Task 4's
    review).
  - Live DASH's `timeShiftBufferDepth` (window × the longest listed
    segment, at least the target, since v2.0.1) can still fall short of
    the span its timeline lists by an audio track's overhang, or by the
    wall time between two epochs; `osconform`'s `timeshift-depth` stays
    opt-in until it covers those too (preflight I-4).
  - The index cache's eviction race: a load and an eviction of one chunk
    at once can load it twice (Task 8's review; harmless).
  - A live HLS-TS ABR variant's gap entry (`buildTSVariant`) still lists
    the segment's duration, not the duration of its kind's part, as the
    CMAF playlists and DVR now do (Task 13's review): equal whenever a
    segment's video and audio agree, off by tens of milliseconds (the
    difference between its video and its audio) on a session's last,
    flushed segment.
  - A rolling rebuild over many sealed chunks still loads the ones not
    kept, about 6.5 ms each (Task 11's measurement), once a second per
    rolling key; a larger index cache or summaries that carry the walls
    would remove it.

- **M6.5's backlog** (the plan's "Out of M6.5", and the costs its rulings
  and reviews accept):
  - A publish passphrase on the shared SRT listener (R-TP12): today an
    encrypted publish request is refused, and a publish token travels in
    clear over SRT, as over plain RTMP and RTSP.
  - RTP/SAVP (SRTP) record, the decrypt side of M5c2b's contexts, and
    RTSP Basic or Digest as a publish credential (R-TP13).
  - Template CRUD routes and `GET /api/v1/templates` (R-TP5); the config
    editor and `/resolved` cover them meanwhile.
  - WebRTC/WHIP publish.
  - A per-template idle timeout (R-TP10): `IdleTimeout` is 30 s for every
    runtime stream.
  - A rebuild longer than `ReparkTimeout` (15 s; open question 13) closes
    its publishers; a publisher without a token `id` whose own connection
    broke during a rebuild is refused for up to 15 s (R-TP14). GStreamer's
    `rtmp2sink` needs `timeout` raised (Task 0's P7).
  - The DVR library keeps an in-memory entry per name it handed a
    recorder in this process, so churning runtime names on a recording
    template grow it by one small entry per name until a restart (R-TP17).
  - A refusal tells whether a prefix or a configured publish stream exists
    (an unknown path and a taken name are answered apart from a token
    refusal), as the play side tells whether a stream exists (R-TP9).

#### M3b3 deferred minors

- `tsstream.Stream`'s doc comment has a stray line break.
- After hub loss while video has ended, up to 10 s of audio is dropped
  waiting for a keyframe (`maxKeyWait` is `hub.LiveWindow`).
- SRT pacing keeps the join-time rate when resets come more often than the
  2 s bitrate window covers, so it may go stale.
- HLS adds `EXT-X-PROGRAM-DATE-TIME` to the new first entry after eviction
  (pre-existing, HLS TS too); fix by writing it on every entry.
- conform drops a leftover pending rendition disagreement when polling stops.
- `TestReadHLSRenditionLag` does not exercise the spacing (its
  `TargetDuration` is 0).
- conform flags a recovery-point SEI that follows another SEI message (seen
  only on third-party streams).
- Strict TS rules (continuity, start) for HTTP-TS as an opt-in
  `ReadOptions` field.
- testpeer's host peers survive Ctrl-C; set `Pdeathsig` on Linux.
- procgroup's `Cancel` should map `ESRCH` to `os.ErrProcessDone`.
- `TestVLCClass` should assert VLC's `lost` stats delta.
- `store.learn` keeps a nil `Init` when a track's first part in an epoch had
  none, so the gap's `EXT-X-MAP` gets 404 (only if `fmp4.Init` fails).

#### M4a deferred minors

- wire: an empty-body Discontinuity or Stop is not rejected; unknown fixed32
  and fixed64 fields count as malformed rather than skipped; the child exits
  on an output frame the Writer refuses (`wire.ErrLimit`; not seen
  from libav's encoders).
- ostranscoder main: a dead nil branch after `os.NewFile(3)`;
  `TestMainOverFD3` waits on the child without a bound (kill it after
  `childTimeout`).
- Build: add `xz-utils` and `CGO_ENABLED` to the arm64 job's environment; the
  stub test's `.exe` suffix matters on Windows only;
  `testpeer.OSTranscoder` should use `Output()`, not `CombinedOutput()`.
- native: one skipped AAC frame leaves audio about 21 ms early until the next
  re-anchor (the threshold is more than one frame; pin it with an assertion
  or use at least one); `isCorruptData` could exclude `EINVAL` and
  `AVERROR_BUG`.
- supervisor: `New` should reject an `InputStallTimeout` below 2 s; add a
  `SlowChildNotKilled` subtest with the child's output muted, to isolate the
  Stats path; start-up catch-up can exceed `MergeHold` (consistent with the
  rule).
- segmenter: no tests pin the audio-only restriction of `toHeld`, `waitsFor`
  and `place` (a lagging second video track: no hold, `Late()` 0), nor the
  promote cut with nothing moved (the `carry` case); a non-anchor video track
  is now carried at a non-key promote (harmless).

#### M4b deferred minors

- segmenter (R-B8): no test for `belowAnchor`'s no-segment-yet branch, for
  AlignVideo's take-back with a sub-Start carry or a lost restore, nor for a
  Forced opener by a non-anchor video track; comment that the take-back
  drops Forced on purpose.
- presentation hub: the copy-audio path into the presentation is untested;
  when copy audio opens an epoch the barrier's rung-0-first step is skipped,
  so a copy IDR may precede rung 0's (R-B8 (1) catches it, degraded);
  audio before the barrier sits ahead of rung 0's IDR, where the GOP cache
  misses it (re-keying in `barrier()` needs a ruling); no end-to-end
  barrier test with per-rung timestamps in the fake child (`TestABRMatrix`
  covers it with the real child).
- conform: in once mode an extra master read feeds the CODECS union
  (benign); the open-GOP DASH test could say why mutating frame 2 works;
  the `track-start-offset` exemption could still compare the exempt
  tracks among themselves.
- packager: an ABR variant for a track with no codec string; an all-gap rung's BANDWIDTH is the audio's
  only (fMP4) or 1 (TS); the TS variants' audio PID can shift when a lower
  audio track appears later (R-B4's rank rule); variant muxers are never
  pruned; the TS TARGETDURATION includes the segment's Duration even when
  no variant lists a gap there (it can only raise it).
- osdev: the `copy://` lookup-exclusion test lacks a positive control;
  optionally reject `copy://<ladder>_abr` at config time; the presentation
  URL list is hard-coded separately; no SRT lookup-exclusion test.
- e2e: `assertCompleteABR` joins all audio tracks (fixtures with several
  audio tracks would need per-track checks); `TestABRSwitchTS` reruns a
  transcode `TestABRMatrix` already does; `TestABRRungGap` checks hls-ts
  audio by counts only.

#### M4c deferred minors

- picture: `DecodeImage`'s errors are prefixed `image:`, not `picture:`;
  `LoadAsset` does not check that the asset is a regular file;
  `NewSchedule` with an interval of 0 or less is always due (document it);
  no test for `EncodeJPEG` over `MaxShotBytes` or `ShotSize`'s zero guard;
  `TimeZone` is validated for image watermarks too, where it is unused.
- wire: the field numbers of Watermark (5, 6), Thumbnail (1, 3) and Shot
  (1, 4) are pinned only by round trips (add hex goldens); a watermark text
  with a newline would split the fake child's log line (the e2e tests use
  no multi-line text); the fake child's tests duplicate fixtures.
- merger and rtspplay tests (M4c Task 1): rtspplay's no-H.265 tag check
  misses a trailing access unit in the drop branch; one `require.Less` is
  vacuous; the drop rule's audio-only edge is a flake risk; a poller may
  outlive its test after `Fatal`; `merge.go`'s doc at line 72 is imprecise.
- native NVENC: no check for options an NVENC open leaves unused;
  `TestChildEncoderFallbacks` probes, then opens, so a session freed or
  taken between the two can flip it; the two-rungs subtest of
  `TestNVENCFallback` would panic on an `IndexFunc` of −1 instead of
  failing; High profile is not asserted with B-frames on.
- native thumbnails: in key-only mode, extra video tracks count into
  `DroppedTracks`.
- transcode host: `TestShotsFromAudioOnlyChild` proves a negative with a
  20 ms sleep; an oversize key for the Thumbnailer's child is lost silently
  after `Took`; a SetWatermark sent while the pre-Hello backlog is full
  adds 1 to `DroppedBeforeKey`; `KeysSkipped` and `ShotKeysSkipped` count
  differently (document it); `helloFailed` is missing from the plan's list
  of shared helpers.
- osdev: `If-Modified-Since` has 1 s resolution, so a newer shot in the same
  second can get 304; the thumbnail counters are printed only when not zero;
  the usage text says opacity is 1-100 while 0 means the default; "until the
  stream ends" in the doc, while the last shot stays served; the 404 before
  the first shot of `TestThumbnailHTTP` is proved only by a unit test;
  `TestThumbnailFromChild` waits 300 ms for a Stats (flake risk).
- e2e: the watermark's text band check scales with the picture width.

#### M5a deferred minors

- metrics: the doc should say that label values come from configuration
  only, and that collectors may run concurrently; `metricstest.Parse` has
  no tests of its own (negatives) and its scope (our own output only) is
  undocumented; the `__` prefix and duplicate-label checks are untested;
  `process_open_fds` counts the directory descriptor that reads it (one
  too many).
- logging: scrubbing is tested in the JSON format only; a URL password
  with a literal space leaves its tail unscrubbed (such a URL is invalid
  anyway); the doc should say that struct fields are not scrubbed by name
  (a `Password` field in a URL-less struct passes). R-P18 of M5c2b keeps
  `logging.Scrub` by token, since a log line is prose and judging the rest
  of a line would swallow the reason after every URL: a log line that
  quotes one of the four N1 shapes unredacted (a URL whose secret holds a
  space, and runs on past it) shows the tail of its secret. Every URL that
  reaches a log today goes through `redact.URL` on the whole value, which
  hides it; judging the rest of a line in `logging.Scrub` is the backlog
  item.
- spec: `redact.Masked` refuses any RTMP stream key that ends in the mask
  (a false positive); ~~a full
  `layout` list (`video` and `audio`) is not normalised to the empty one, so
  that edit rebuilds needlessly~~ (done in M5b1, R-E2).
- hub: ~~`Refuse("")` refuses everything and is unguarded (no caller passes
  it)~~ (done in M5c2b, R-P21: an empty prefix is ignored); `TestRefuseRace`
  asserts only that nothing panics.
- auth: `TestLimiterRefusedReserveEvictsNothing` passes trivially.
- config: the branch of a real directory `fsync` failure is untested; the
  same fault is a
  `SyntaxError` (400) under `server` or `users` but `Errors` (422) inside a
  stream; a FIFO at the
  config path hangs `Open`; the `Unwrap` of its errors relies on how
  `spec.Validate` wraps.
- stream: a thumbnail-only child reports PID 0; an 8-hex push ID collision
  would make the scrape fail with 500; ~~a stale input error may survive an
  edit that clears it~~ (done in M5b1); `serve` drains the whole mailbox before it checks
  its context; the manager takes two
  snapshots per scrape; the claim normalisation lacks tests for a reserved
  `::` and for `localhost`.
- api: `openapi.json` was generated by a script that is not committed (the
  tests pin the result); a `Verify` that ends with the request's context
  counts as a 503 and inflates that series.

**Note for the user:** make the `transcoder-amd64`, `transcoder-arm64` and
`transcode-e2e-arm64` CI jobs required checks on the `main` branch. That is a repository setting, which no commit can change.

#### M5b1 deferred minors

- spec:
  - an image error is reported before a font's "needs text".
- pipeline:
  - other `stepTo` tests may share the fake-clock timer race (unaudited);
  - an edit during the layout wait (nil `Layout` only) parks a moved
    attempt until `layoutAt`;
  - `SetInputs` before `Run` opens the original inputs first;
  - test gap: removing an active passive input (verified correct by
    overlay in the final review);
  - test gaps: duplicates with one copy active, and `SetInputs` under a
    paced active input;
  - `SetInputs(nil)` after `Run` returns "no input" rather than
    `ErrNotRunning`.
- picture:
  - seed `FuzzCheckFont` with the fixture, an `OTTO` and a 12-byte header;
  - `CheckFont` accepts overlapping or duplicate tables (directory only).
- native and cmd/ostranscoder:
  - the NVENC opt-in gate exists in four copies;
  - the child's own `transcode: set watermark: watermark: …` doubles the word, and reaches `last_error` on a child temp-dir or font-write failure.
- transcode host:
  - a test note on the wire carriage of `NoFallback`;
  - control characters in a child's fatal message are not stripped;
  - `TestRefusalCounted` takes zero `FramesOut` as "no software frame".
- asset:
  - `Delete`'s doc should say an `ErrWrite` can follow the remove;
  - Windows reserved names (`con.png`) are allowed.
- stream, live edits:
  - comment the window of the `input ` prefix clear (in `applyLive`);
  - a successful `SetInputs` does not clear an `inputs: ` error;
  - `applyWatermark` logs and returns;
  - no test of a watermark failure and an inputs success in one edit;
  - `plan` calls `spec.Diff` twice.
- stream, assets:
  - `Refreshed.OK`'s comment: the transcoder took the bytes, not the child;
  - the concurrent test should count outcomes per kind;
  - no scrub test, no stopped-at-load `AssetUsers` row;
  - the watermark log is not per child;
  - `loaded_at` moves on a retry (consistent with `PutStream`);
  - a refresh answers ok when the spec has no watermark (harmless).
- stream, test helpers (`leases`):
  - the `held()` comment overstates;
  - the initial create is not routed through the `inUse` watch;
  - the port-prefix heuristic;
  - `Live()` lags the holder briefly.
- api:
  - a duplicate `capped` helper (config has one);
  - no slot-wait timeout test, no guard that `WriteTimeout` exceeds 30 s;
  - a waiter on a real connection misses its client's hang-up;
  - the deadline tests' margins (base 2 s);
  - release upload slots in `t.Cleanup`;
  - `ErrTooLarge` on `GET` and `DELETE` (404 or 409?);
  - a `MaxBytesReader` comment;
  - no test that a panic releases the slot.
- testpeer:
  - filter the peer list by an untagged `go list`, not a guard test.

#### M5b2 deferred minors

- media, pkg/hls and ingest:
  - name the subtests of the ingest row for the URI-less audio entry;
  - add a 35-byte tag to `ValidLanguageSyntax`'s accepted rows.
- spec and config:
  - reflow `Diff`'s doc comment;
  - pin that the syntax error comes before "the layout has no audio", with
    a bad tag under a layout of `[video]`;
  - a config round-trip test for `audio_language`.

#### M5c1 deferred minors

- certs and pkg/tlstest:
  - `Reload` holds the reload mutex across its file I/O;
  - `tlstest` is an ordinary package that imports `testing` (the
    convention of `rtmptest`).
- pkg/rtmp:
  - no row for a TLS read deadline that expires;
  - the stalled-close rows have 200 ms of timing headroom;
  - a ragged line in `PlayWith`'s doc;
  - a close that runs beside a write may send no `close_notify` (accepted
    by ruling; `pkg/rtsp` closes under its write mutex): judge whether
    `pkg/rtmp` needs the same.
- pkg/rtsp:
  - no client-side stalled-close row.
- rtmpsrv:
  - doc sentences for `TLSOptions.OnError` (it must not block or
    unregister its own listener) and `Config` (not modified after
    registering; not cloned; nil is refused);
  - the "unless closing" wording;
  - a row comment at `registry_test.go:1830`;
  - `RegisterPublishTLS`'s kind marker;
  - the nil-`Config` error quotes the raw address.
- rtmppush:
  - a comment on the colon index;
  - a `MinVersion` note for ingest's twin of the `+insecure` rule.
- ingest:
  - pin that `NewHTTPClient(nil)` has keep-alives off;
  - reword `Open`'s unreachable default;
  - align the twins' config on a nil base (`MinVersion` TLS 1.2 in both);
  - a 2 s wall-clock bound in a test.
- stream:
  - the `rtmps+insecure` listen row should name ingest's text fragment;
  - the raw-address fallback of the listen key could be simpler.
- server:
  - `net/http`'s semicolon warning is now one error line per request;
  - fixed ports in tests that predate M5c1: 19359 (`apply_test.go:1115`)
    and 19351 (`server_test.go:495`);
  - the `certReload` comment overstates;
  - `certLoaded` should skip when `info.Changed == certShown` (a `SIGHUP`
    before `Run` logs the line twice);
  - minors 2, 5 and 6 of Task 9b's review.
- e2e and conform (Task 11):
  - `TestTLSRotate`'s ffprobe row comes after the row's end, not between
    the rotations, since a player that comes and goes moves the counters
    the row compares;
  - ffprobe's HLS and DASH rows pass `-tls_verify 1 -ca_file`, but which
    of their requests ffmpeg verifies with them was not measured (the
    HTTP-TS and RTMPS rows are proved to verify by a row with another CA);
  - the "rtsps without `-rtsp_transport`" row does not assert that ffmpeg
    offered UDP first: the 461 branch is pinned by `pkg/rtsp`'s tests;
  - a push's failure is in its status and is not logged at info, so
    `TestTLSNoSecretsLeak` finds its x509 reason in the status only.

#### M5c2a deferred minors

- config (Task 4):
  - a clean URL in a comment, and the prose after it, is lost when an `@`
    follows on a rest that does not parse;
  - a comment URL that holds `xxxxx` is taken as masked;
  - the UTF-16 re-encode is documented, not changed.
- redact (final review): `FuzzNoSecretSurvives` escapes a secret twice
  where a value is walked decoded, and has no template with a URL inside a
  URL; `TestURLNested` and `FuzzURL`'s seeds cover those.
- server (final review): only two lines are logged at debug level (a
  failed TLS handshake, a skipped asset retry), so the leak scans that run
  at debug level read few lines the default level does not write.
- config and spec (pre-flight F7): `config.Unmask` re-implements the
  `srt_passphrase` mask rule and R-T4's refusal text beside
  `spec.Stream.Unmask` (the duplication is accepted).
- e2e (Task 8):
  - in a scrubbed text the `:` right after a URL whose last query value is
    hidden is swallowed (`…?user=admin&password=xxxxx rtsp: dial`), since
    the URL token runs to the next white space; cosmetic, and so before
    M5c2a for `?password=`;
  - `TestSecretsWriteOnly`'s two push ids come from two streams pushing to
    one unreachable URL, not from cam's push: sink's listen path takes one
    publisher.

#### M5c2b deferred minors

- redact and config (Task 1): a URL value that holds a control character
  (below 0x20, or 0x7f, other than a tab) is judged by its tokens (rule 4),
  so the tail of a secret that holds a space after it can show, as at base.
- config (Task 1): the `#srt` scalar shape is kept as a `FuzzMask` seed. It
  is the fifth of R-P18's costs, in M5c2b's backlog above, and is not a
  second item.
- pkg/srtp (Task 2): a `Context` keeps its six raw session keys for life,
  since `export_test.go` needs them.
- pkg/rtsp (Task 3): a datagram spoofed from a session's claimed RTCP
  address costs the server at most 8 HMACs: it is tried under the context of
  each of the session's tracks at that address, and a failed tag is one HMAC
  a context. Nothing is tried for an address that is no session's.
- pipeline (Task 1b): the optional third delay test for the acked window of
  the fake-clock helper, and a test of the exact `>=` boundary of the
  fail-back hold, are not written.

#### M5d deferred minors

The final fix wave closed the others. What stays:

- config (Task 6): a tree-driven mask of every comment region under a
  `headers` key, which would also hide the pinned comment costs listed in
  M5d's backlog.
- ingest (Task 7): the `pids_absent` gauge is not re-read when a PMT PID
  moves before an access unit is returned (the debug line is its only
  reader).
- spec (Task 2's ruling): a secret of at most 64 token bytes pasted in a
  header name's place is stored and shown as a name; README and
  SECURITY.md carry the caution.
- Pre-existing, in M5d's backlog: the unknown input-level key echoed by
  `DisallowUnknownFields`, inputs not capped before `Unmask`, and
  `stream.checkErr`'s scrub dropping the `:` after a redacted RTMP key.

#### M6.1 deferred minors

Accepted by the reviews and left as they are:

- vod (Task 1): the tests have never run on Windows (only `go vet` does
  there); `os.Root` on Windows refuses reserved device names such as
  `NUL.mp4`, which then read as "no such file".
- vod (Task 1): a listing and an upload's temp-file sweep each read the
  whole directory, in batches of 256: memory stays bounded by
  `MaxListed`, but a directory of millions of entries costs a full scan
  on every listing and every upload into it.
- vod (Task 1): between a delete's `Lstat` and its `Remove` an entry
  replaced by hand with an empty directory would be removed (nothing
  else, and nothing outside the mount).
- fmp4 (Task 2): the sound-entry patch does not handle a version-0 entry
  whose `esds` is only inside `wave` (that track is skipped, `mp4a without
  decoder specific info`), and drops `wave`, `chan` and `btrt` into the
  `free` box; `MatchTS` cannot compare a file with `ctts` version 1
  (`negative_cts_offsets`) or a `frag_keyframe` file without an edit
  list to its TS source; the box-type bound refuses a box whose table
  bytes spell a container type more than 1024 times.
- ingest (Task 7, final fix wave): the floor's constants (1 ms, a 32 ms
  burst, 100 ms per pass, 128 MiB/s, 64 steps) are a design, not measured
  against a peer.
- redact (Task 3): a VOD path whose last segment is exactly `xxxxx` reads
  as the mask on a write (narrowed by the extension rule; README).
- ingest (Task 10b): a bare path with a later `://` is refused as
  `unsupported scheme ""`, as at HEAD, without `ErrFileInput`.
- e2e: `TestSRTLossyLink` is a known flake (pre-existing, not M6.1's).
- stream (Task 8): the join order of an edit's errors, and `ioFailure`
  read through `bare`, are noted and change no behaviour.
- stream (Task 8): an edit that renames a mount and the stream's input
  together can cost that input one failed pass (store-first, R-V16).
- server (Task 9): the VOD listings wait for an apply in progress, as
  they read the mounts and the refs under `server.cfg`.
- api (Task 6): a `HEAD` of a VOD file holds a raw-read place for its
  call.
- e2e (Task 11): `TestVODContainers` is not parallel (30 readers and a
  pacing bound); the M6.1 scenarios add about 45 s to the package.

#### M6.3 deferred minors

The final fix wave closed the review's findings 1 to 10 (a transcoder's
path hidden in `transcoder.exited` and `stream.failed`, the file target's
`max_attempts` wording, a `.secret:` key path in a comment masked, the
server's 503 test, the drop log written after the unlock, and the doc
wordings). Accepted by the reviews and left as they are:

- events (Task 1): a Kind declared after the bus was made has no
  published counter (declarations are init-time); the tests' walker over
  the data types does not follow a recursive type (test-only).
- events (Task 1): an SRT `streamid` of the form `publish:live/<key>` is
  shown unredacted by the URL rules (before M6.3 too): M6.5 redacts it
  (the M6.3 section above).
- config (Task 3): a file target nested under another target's file
  fails at delivery, shown in its status, and writes nothing outside the
  root; a port above 65535 or a trailing space in a URL fails at the dial
  with a clear `last_error`; `RotationNames` is nil outside `keep` 1 to
  50; an empty name's error prefix differs between paths; a target with
  both or neither of `url` and `file` skips the kind's checks.
- config (Task 3): the mask texts are the copies `msgMask` and
  `msgMaskWord`, not exported from `spec`; doc wording in the section's
  comments.
- config (Task 4): the comment boundary is wider than the plan's (a
  quote, a `#` or a `.` before `secret` still masks); the refusal order
  is url, secret, headers.
- webhook (Task 5): a rejected batch also counts
  `failures{status_4xx}` and sets `last_error`; in the stop a failing
  worker ends instead of retrying; a new target's first events wait
  `batch_wait`; the review's note (its Minor 5) needs no change.
- webhook (Task 6): the umask fallback for the file modes; `O_NONBLOCK`
  on the open cannot be proved on Linux, where a FIFO is refused by the
  regular-file check first.
- webhook (Task 10x): `max_attempts` applies to file targets too, and a
  drop does not reset the backoff (only a success or an edit does).
- stream (Task 7): no push event is published after its generation's
  context ends.
- server (Task 9): no unit test proves the stop's order (`TestWebhooks/Shutdown`
  receives `server.stopping` and every `stream.stopped` on both targets,
  which only that order gives); a short config file name is replaced
  wherever it occurs in `config.reload_failed` (it only removes text);
  `tls.reloaded`'s `names` include IP SANs.
- e2e (Task 10): the review's Minor 7, accepted.
- Not judged by the final review, accepted by the controller: events
  published between `server.New` and `Run` beyond the bus's 4096 slots
  are dropped and counted (`Run` follows `New` at once); a malformed proxy
  URL in a `last_error` goes through `logging.Scrub`; other host paths a
  stream-level error might carry (a child's last word) were not traced,
  beyond the transcoder's path.

#### M6b deferred minors

- **Redact hardening** (found by the review of M6b's redact fixes; each
  form is older than those fixes, and the server emits none of them
  today): a full-width colon or slash in a URL
  (`rtsp：//u:pw@cam`); a double-escaped nested URL (`%253A`);
  `srt:?passphrase=` and `rtsp:/u:pw@h` in config notes and comments; a
  passphrase that holds a space, and a no-break space after an RTMP key,
  in `logging.Scrub`; `?streamName=` not yet a secret name; slow nested
  RTMP chains (`config.Mask` of a 4 MiB config could take about a
  minute); a password whose second half is a URL with a scheme of its own
  (`rtsp://u:pw a://x@cam/s`: closing it would also hide the first of two
  plain URLs, which needs a decision); a `%q`-quoted tab or no-break space
  before a nested RTMP key, and `+` as a separator after one; a `://` in
  an authority whose host ends in `:`; an `@` on the next line (by
  design); and two views that differ on a URL value that does not parse,
  with no secret shown.

#### M6c deferred minors

- **The CLI scan's holes** (`docs/cli_test.go`; each needs a contrived
  source, and `TestSubcommandsDocumented`'s pinned lists catch any change
  to today's dispatch): a flag set used as a composite literal's key is
  followed unreported (`follow(n.Key)` takes every key for a field name);
  parameters are keyed by bare function or method name, so a method
  `parse(fs *flag.FlagSet)` makes a call to an unrelated function `parse`
  count as followed; the subcommand and argument scan misses a literal
  compared through a variable or another index form of `os.Args`
  (`cmd := os.Args[1]; switch cmd`); and `cliDocFlags` compares flags per
  binary, not per subcommand.
- **`scripts/docs-pages.sh` has no automated test.** Its six-row trial
  (M6c Task 10 Step 2) was manual; a `scripts/docs-pages.test.sh` with a
  fake `gh`, like M6r's `scripts/release/*.test.sh`, would catch a later
  change to the `DOCS_TAG` check or the copy of `latest/`.
- **`docs.yml`'s Go comes from the checked-out ref's `go.mod`,** which is
  the tag in a `Promoted` run, and the same toolchain then builds `dev`. If
  `dev`'s `go.mod` later needs a newer Go, the build depends on Go's
  toolchain switch. No risk while every ref is on the same Go.
- **ffplay on a delayed DVR playlist.** ffplay 8.0.1 prints
  `Invalid NAL unit size` and `missing picture in access unit` on
  `/dvr/<name>/index.m3u8?delay=60`, while ffprobe reads it clean. Not a
  docs change: a question for the DVR packager.

### Carried from M1

The M2 items are done in M2a.

- **M2, H.264 open GOP (done):** an I-slice carrying a recovery point SEI is
  `Key`, and the frames after it presented before it (PTS below its PTS) are
  marked RASL-equivalent, so a broadcast feed starts video at its first
  recovery point (`TestTSOpenGOP`).
- **M2, readers (done):** pass `Kinds` to the Clock, and keep `Config`
  pointers stable across repeated identical sequence headers, segments,
  demuxer instances and file loops.
- **M2, tests (done):** failover tests assert both the epoch count and the
  frames lost (`TestFailoverSRTtoUDP`); frames lost to continuity-counter
  discontinuities are counted (`pkg/mpegts` reports them); the
  one-PES-per-access-unit and PES-without-PTS assumptions have broadcast-style
  tests.
- **M2, Clock (done):** a track that joins an epoch after its `AlignWindow`
  release opens a late-join epoch (§3.2).

### Conformance checks

Written in M1 (frame level) and M3 (container level), used in every later
milestone and by `osconform`:

- DTS strictly increasing per track; PTS ≥ DTS.
- The first frame of each epoch per video track is a keyframe.
- Track start offset within an epoch, measured on first PTS, under 40 ms *(initial)*.
- No RASL frame directly after the first keyframe of an epoch. (After a hub gap the same rule is checked by the hub's own tests, because frame checks cannot see `Lost`.)
- Audio frames are keyframes and never RASL; video data carries no VPS, SPS,
  PPS or AUD; a track's `Config` changes only at its first frame of an epoch.
- Every segment starts on a keyframe; EXTINF and MPD durations match media
  duration within one frame.
- Codec strings match the content.
- A discontinuity, period or init change appears at every epoch change, and
  nowhere else.
- ABR presentations (M4b). `variant-aligned`: in HLS, with
  `ReadOptions.AlignedSequences` (`osconform -aligned`), the first video
  frame of a media sequence number has the same PTS in every playlist that
  carries video there; a media sequence number is compared only when every
  one of its video entries starts with a keyframe, and skipped otherwise
  (a Forced segment). In DASH, always (the rule is not gated by
  `AlignedSequences`): no segment of a video Representation contains
  another's segment start strictly inside it, a segment ending at the
  earlier of S@t + S@d and the next S@t (with `segmentAlignment` the
  timelines must be equal). `variant-bandwidth` (HLS, with
  `AlignedSequences`): a variant's measured peak bitrate, with its default
  audio rendition, is at most 1.1 times its BANDWIDTH, checked against the
  final master. A playlist whose first entry in an epoch is a gap may
  start late in that epoch by the summed EXTINF of its leading gaps there,
  plus the usual track start offset; the other tracks are not measured
  from it.

## 6. Risks

| Risk | Mitigation |
|---|---|
| Two systems in parallel for months | v1 receives only critical fixes the user asks for; v2 has a fixed milestone order |
| Demuxing every TS input costs CPU | Measured in M2 against v1's 4 cores for 10 streams; demuxing is the same work v1's tsnorm already does |
| Our own RTMP, RTSP and HLS libraries take time and miss real-world quirks | Each is test-first against recorded sessions and live peers (ffmpeg, OBS, MediaMTX, VLC); M2 and M3 are sized for them; the protocol RFCs and specs are the reference, not another product's code |
| `pkg/h26x` DTS-from-POC is subtle (B-pyramids, H.265 open GOP) | Checked against the DTS that ffmpeg writes for the same fixtures |
| Scope creep | §2 is the scope; anything else is a new milestone |
