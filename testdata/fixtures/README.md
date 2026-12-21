# Media fixtures

Generated MPEG-TS, MP4 (progressive and fragmented), MOV, M4V and FLV clips used by the media, demuxer, Clock and end-to-end tests.
Output is bitexact, so regenerating changes no file.

Regenerate (needs ffmpeg with libx264, libx265 and libsvtav1):

```
make fixtures
```

| File | Contents | Exercises |
|------|----------|-----------|
| `h264_aac.ts` | 6 s, H.264 Main 320x240 25 fps, AAC-LC stereo 48 kHz | B-frames (`-bf 2`) and closed GOP (25 frames, no scenecut); baseline demux |
| `h264_aac_nob.ts` | 6 s, same as `h264_aac.ts` but `-bf 0` (ffmpeg 8.0.1): no B-frames, so video DTS = PTS | A source without B-frames: the transcoder's encoders add their own reorder delay, which the rendition delay D must cover (M4a `TestPipelineNoBFrames`, `TestTranscodeMatrix/*/no-bframes`) |
| `h264_aac_15fps.ts`, `h264_aac_10fps.ts` | 8 s, as `h264_aac.ts` but 15 and 10 fps with 2 s GOPs (`-g 30`, `-g 20`; ffmpeg 8.0.1) | Low frame rates: an x264 encoder's delay of about 30 frames is 2 s and 3 s of stream time, at and past the merger's 2 s hold, so the ABR presentation's merger must follow the encoder's lag to keep the rungs aligned (M4b finding C1, `TestABRMatrix/15-fps`, `/10-fps`) |
| `h265_aac51.ts` | 6 s, HEVC 320x240 25 fps, AAC 5.1 44.1 kHz | Open GOP (CRA plus RASL pictures); HEVC parameter sets; 6-channel AAC |
| `av1_320.obu` | 2 s, AV1 Main 320x240 25 fps, 8-bit 4:2:0, no audio: libsvtav1 `-preset 10 -g 25 -svtav1-params lp=1:scd=0`, written by the `obu` muxer as raw low-overhead OBUs (ffmpeg 8.0.1, SVT-AV1 2.3.0). 50 temporal units, each starting with a temporal delimiter; a sequence header in the first; 1 s GOPs. `ffprobe -show_entries stream=level` prints 0 (`seq_level_idx` 0, level 2.0) and `color_primaries` prints `unknown` (no colour description). Two runs gave the same bytes | OBU splitting, the sequence header, the AV1 codecs string (`pkg/av1`); `media.NewAV1Config` |
| `h264_aacmono_wrap.ts` | 6 s, H.264 320x240, AAC mono 44.1 kHz, timestamps offset by 95440 s | PTS wrap about 2.4 s into the clip (33-bit 90 kHz rollover) |
| `h264_640.ts` | 2 s, H.264 640x360, no audio | Video-only stream; second resolution |
| `h264_aac_640.ts` | 6 s, H.264 Main 640x360 25 fps (same encoder settings as `h264_aac.ts`), AAC-LC stereo 48 kHz (ffmpeg 8.0.1) | A failover to a second resolution that keeps the audio track: the RTMP outputs resend onMetaData and both sequence headers |
| `h264_aac_sar.ts` | 4 s, H.264 Main 720x576 25 fps with sample aspect ratio 64:45 (`-vf setsar=64/45`), so a 16:9 display aspect (anamorphic PAL), AAC-LC stereo 48 kHz (ffmpeg 8.0.1, bitexact flags). 100 video and 189 audio frames | A source whose pixels are not square: a rendition's resize modes work on the display aspect and give square pixels, and a rendition with one dimension keeps the storage aspect and the SAR (`TestRungShapesOutput`, `TestRungShapesMain10`; e2e `TestRenditionShapeAnamorphic`) |
| `h264_aac_interlaced.ts` | 4 s, H.264 Main 720x576, true interlaced PAL: 50 moments a second woven into 25 fps pictures, top field first (`tinterlace=mode=interleave_top`), coded interlaced (`+ildct+ilme`, `tff=1`), closed GOPs of 25, AAC-LC stereo 48 kHz (ffmpeg 8.0.1, bitexact flags). 100 video and 189 audio frames; `ffprobe -show_entries stream=field_order` prints `tt`, and `idet` finds 100 TFF pictures | A source to deinterlace: every picture is flagged interlaced and combed (`TestDeinterlaceInterlacedFixture`, `TestDeinterlaceDrainKeepsLast`, `TestThumbnailAfterDeinterlace`; e2e `TestDeinterlaceRemovesCombing`) |
| `h264_aac_50fps.ts` | 4 s, H.264 Main 320x240 50 fps with 1 s GOPs (`-g 50`), AAC-LC stereo 48 kHz (ffmpeg 8.0.1, bitexact flags). 200 video and 189 audio frames | A source faster than a rendition's framerate: at 25 fps the rendition keeps every other picture, and rungs of 50 and 25 fps key at the same PTS (`TestRungFramerate`, `TestForcedKeysFromHost`; e2e `TestRenditionFramerate`, `TestKeyframeIntervalAlignedRates`) |
| `h264_640_tone.ts` | 6 s, the video of `h264_aac_640.ts` copied (`-c:v copy`), with another audio: an 880 Hz tone (`sine=frequency=880`), AAC-LC mono 44.1 kHz, cut with `-t 6` (ffmpeg 8.0.1). 150 video and 260 audio frames | The second program of `mpts_2prog.ts`: it differs from `h264_aac.ts` in both tracks. The AAC of `h264_aac.ts` and of `h264_aac_640.ts` is byte-identical, so those two could not tell one program's audio from the other's |
| `mpts_2prog.ts` | Two programs in one TS, remuxed with `-c copy` and `-program program_num=…` (ffmpeg 8.0.1; 6.1.1 writes the same bytes). As `ffprobe -show_entries program=program_num,pmt_pid,pcr_pid:stream=id,codec_name` prints them: program 101 is `h264_aac.ts`, PMT PID 4096, PCR PID 256, streams 0x100 (h264) and 0x101 (aac); program 202 is `h264_640_tone.ts`, PMT PID 4097, PCR PID 258, streams 0x102 (h264) and 0x103 (aac). Each program's elementary streams are its source clip's, byte for byte (150 video frames each; 283 and 260 audio frames), and the two audio streams differ: md5 of the ADTS stream `f17e2d07…` for 101 and `630a0343…` for 202 | Program and PID selection (`program`, `pids`): the demuxers pick one program, or one stream of it, and a program the PAT lacks fails with the list of those it has (M5d `TestDemuxFixturePrograms`, `TestDemuxerProgram`, `TestDemuxerPIDs`) |
| `h264_mp2.ts` | 2 s, H.264 320x240, MP2 audio 48 kHz | Unsupported audio codec |
| `h264_aac_loop.ts` | `h264_aac.ts` twice back to back | One backwards timestamp jump |
| `h264_aac_then_640.ts` | `h264_aac.ts` then `h264_640.ts` | One resolution change plus a timestamp jump |
| `h264_aac_midgop.ts` | `h264_aac.ts` cut at 3/8 of its packets | Mid-GOP start: begins without a keyframe or parameter sets |
| `h264_aac_pmtchange.ts` | `h264_aac.ts` then a 3 s clip with the same codecs on all-new PIDs (0x200 and up, PMT on 0x1100), timeline continuing | PMT change that remaps every track, timestamps unbroken |
| `h264_aac_audiopid.ts` | `h264_aac.ts` then a 3 s clip whose video PID is unchanged and whose audio PID is 0x120, timeline continuing | PMT change that remaps only the audio track |
| `h264_opengop.ts` | 6 s, H.264 Main 320x240 25 fps, `-x264-params open-gop=1:keyint=25:min-keyint=25:scenecut=0 -bf 2`, AAC-LC stereo 48 kHz | H.264 open GOP: IDR first, then non-IDR I slices with a recovery point SEI |
| `h264_opengop_midgop.ts` | `h264_opengop.ts` cut at 3/8 of its packets | Open-GOP feed that starts mid-GOP: the first usable key is a recovery point |
| `h264_pyramid.ts` | 6 s, H.264 Main 320x240 25 fps, `-x264-params b-pyramid=normal:bframes=3:keyint=25:min-keyint=25:scenecut=0`, AAC-LC stereo 48 kHz | B-pyramid with up to 3 B frames: a decode delay larger than `h264_aac.ts`, which already has delay 2 (x264's default b-pyramid) |
| `h264_aac_dts.txt`, `h264_aac_nob_dts.txt`, `h264_pyramid_dts.txt`, `h264_opengop_dts.txt`, `h265_aac51_dts.txt` | Reference video timestamps of the matching `.ts`: `ffprobe -select_streams v -show_entries packet=pts,dts,flags -of csv=p=0`, one packet per line in decode order (`pts,dts,flags`, flags `K__` for a keyframe), no header | Expected DTS for the reference DTS test; generated by `gen.sh` right after each `.ts` |
| `h264_aac_frag.mp4` | 6 s, same sources and encoder settings as `h264_aac.ts`, fragmented MP4 (`-movflags frag_keyframe+empty_moov+default_base_moof`): one init with both traks (video track 1 at timescale 12800, audio track 2 at 48000), then one `moof`+`mdat` per video keyframe with a `traf` per track; trun version 0, no edit list; ffmpeg gives the first audio sample a duration of 3840 | fMP4 demuxer: muxed init, multi-traf fragments, default-base-is-moof offsets. ffprobe counts 150 video and 283 audio packets |
| `h264_aac.flv` | `h264_aac.ts` remuxed with `ffmpeg -c copy -f flv` (ffmpeg 8.0.1, bitexact flags) | FLV/RTMP tags: legacy AVC. 150 video frames, 283 raw AAC frames; two AAC sequence-header tags (the first is empty, ffmpeg learns the ASC from the stream) |
| `h264_aac.mp4` | `h264_aac.ts` remuxed with `ffmpeg -c copy` (ffmpeg 8.0.1, bitexact flags); frames are the source's. MP4, `ftyp isom`, `moov` last (after `free` and `mdat`); `avc1`, `mp4a` sound description version 0 with `esds`. Video `elst`: an empty edit of 21 (movie timescale 1000), then media time 7200 (timescale 90000); audio `elst`: media time 0 (48000). `stco`, `stss`, `ctts` (version 0) on video | The MP4 file reader (`fmp4.OpenFile`, `TestFileMatchesTS`): edit lists, `moov` after `mdat`. 150 video and 283 audio frames |
| `h264_aac_faststart.mp4` | The same with `-movflags +faststart`: `moov` first, then `free` and `mdat`; otherwise as `h264_aac.mp4` | `moov` before `mdat` |
| `h264_aac.mov` | The same remux to MOV: `ftyp qt  `, a `wide` box, `mdat` before `moov`; `mp4a` is a QuickTime sound description **version 1** (167 bytes) holding `wave` { `frma`, `mp4a`, `esds`, an 8-byte terminator } and a `chan` box; `minf` has a second `hdlr`. mp4ff cannot decode the entry as written | The in-place sound-entry patch (R-V9, `TestPatchSoundEntry`): AudioSpecificConfig `1190` |
| `h264_aac.m4v` | The same remux to M4V: `ftyp M4V `, `moov` last, `mp4a` version 0 with `esds` | The M4V brand |
| `h265_aac.mov` | `h265_aac51.ts` remuxed to MOV with `-tag:v hvc1` (ffmpeg 8.0.1, bitexact flags); frames are the source's. `ftyp qt  `, `moov` last, `hvc1`, `mp4a` sound description version 1 with `esds` in `wave` (as `h264_aac.mov`), audio timescale 44100; video `elst`: an empty edit of 23, then media time 7200 | HEVC in MOV and the sound-entry patch: AudioSpecificConfig `1230`. 150 video and 260 audio frames |
| `h265_aac.mp4` | `h265_aac51.ts` remuxed to MP4 without a tag: `ftyp isom`, `moov` last, `hev1`, `mp4a` version 0 with `esds` | HEVC `hev1` in MP4 |
| `h264_aac_fragmoov.mp4` | `h264_aac.ts` remuxed to fragmented MP4 with `-bsf:a aac_adtstoasc -movflags frag_keyframe` (ffmpeg 8.0.1, bitexact flags): no `empty_moov`, so the `moov` holds the first fragment's samples (25 video, 45 audio, in the `mdat` after it), then five `moof`+`mdat`, then `mfra`. No edit list: ffmpeg gives the first audio sample a duration of 3840 instead; frames are the source's | A fragmented file with samples in its `moov`: read with the progressive cursors before the fragments (`TestFileFragmentedMoovSamples`). 150 video and 283 audio frames |
| `h264_aac_sepmoof.mp4` | The same with `-movflags frag_keyframe+delay_moov+separate_moof`: one `moof`+`mdat` per track and keyframe interval, video then audio, each fragment's audio starting where the previous video fragment started; video `elst`: an empty edit of 21, then media time 7200 | Ordering frames across fragments (`TestFileFragmentOrder`) |
| `h265_aac.flv` | `h265_aac51.ts` remuxed the same way (ffmpeg 8.0.1) | Enhanced RTMP HEVC (`hvc1` FourCC): one SequenceStart, 150 coded frames; 260 raw AAC 5.1 frames plus two enhanced-audio multichannel-config tags (sound format 9) that `ParseAudioTag` rejects as unsupported |

## Fonts

`fonts/DejaVuSansMono.ttf` is DejaVu Sans Mono 2.37, copied unchanged from this host's `/usr/share/fonts/truetype/dejavu/DejaVuSansMono.ttf` (Ubuntu `fonts-dejavu-mono` 2.37-8build1, split from `fonts-dejavu-core`, source package `fonts-dejavu`; 343140 bytes), sha256 `a54dca07c76d6289e717e75e0a58c0128f6d7269ef3faf76417c9d7d3bba37ab`. It is a test fixture only: a real TrueType font, other than the embedded DejaVu Sans, for the font checks (`picture.CheckFont`, `picture.LoadFont`) and the operator-font tests. `fonts/LICENSE` is its licence (the package's `copyright` file, the same as `internal/transcode/native/font/LICENSE`). The 2.37-8 build in `osv2-ci-peers:m4a` has other bytes (sha256 `c805f943…`); this one is the host's, like the embedded font.

## Generated by tests

`internal/e2e` (`TestTSEveryInput`, `TestFailoverSRTtoUDP`) builds a 36 s live clip in a temporary directory: `h264_aac.ts` six times through ffmpeg's concat demuxer (`-f concat -c copy`), which keeps the timestamps continuous and every keyframe (900 video and 1698 audio frames). `-stream_loop` is not used because it drops the first keyframe of every loop.

## H.264 open-GOP fixtures

Check (every key after the first is a non-IDR I slice, `slice_type` 7, preceded by an SEI with `recovery_frame_cnt` 0):

```
ffmpeg -i h264_opengop.ts -map 0:v -c copy -bsf:v trace_headers -f null - -v trace
```

Key PTS in `h264_opengop.ts` as the demuxer reports them (90 kHz, first frame at 0; `ffprobe` shows these plus the container start of 133200):
`0` (IDR), `90000`, `180000`, `270000`, `360000`, `450000` (recovery points).
Leading B frames (RASL) in decode order, PTS: `86400`, `172800`, `176400`, `262800`, `266400`.

`h264_opengop_midgop.ts`: the first recovery point after the cut is at PTS `57600` (demuxer time, whose zero is the first PTS in this file); its leading B frames are at `50400` and `54000`. The next keys are at `147600` and `237600`.
