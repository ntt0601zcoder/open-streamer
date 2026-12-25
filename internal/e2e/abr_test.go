package e2e

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ts"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// The ABR scenarios run the transcode scenarios' ladder with the presentation
// hub on (abrLadder, ruling R-B1): one transcoder run per fixture is recorded,
// its presentation is packaged in ABR mode and read back as one aligned ABR
// presentation over HLS-TS, HLS fMP4 and DASH, with every read checking the ABR
// rules (variant-aligned, variant-bandwidth).

// assertABRManifests checks that both masters list the ladder's variants
// in rendition order (v0..v{n-1}.m3u8), and that every period of the MPD
// has exactly one video AdaptationSet, H.264, with n Representations.
func assertABRManifests(t *testing.T, base string, n, periods int) {
	t.Helper()
	want := make([]string, 0, n)
	for i := range n {
		want = append(want, fmt.Sprintf("v%d.m3u8", transcode.PresentationTrack(i)))
	}
	for _, u := range []string{base + "hls/index.m3u8", base + "cmaf/master.m3u8"} {
		var got []string //nolint:prealloc // the variant count is known only once the range expression parses the master
		for _, v := range multivariant(t, u).Variants {
			got = append(got, v.URI)
		}
		assert.Equal(t, want, got, "%s: variants", u)
	}
	m := mpd(t, base)
	require.Len(t, m.Periods, periods)
	for pi, p := range m.Periods {
		var sets []dash.AdaptationSet
		for _, s := range p.AdaptationSets {
			if s.ContentType == "video" {
				sets = append(sets, s)
			}
		}
		require.Len(t, sets, 1, "period %d: one video set", pi)
		reps := sets[0].Representations
		require.Len(t, reps, n, "period %d: one Representation per rung", pi)
		for _, r := range reps {
			assert.True(t, strings.HasPrefix(r.Codecs, "avc1."), "period %d: rep %s codecs %q", pi, r.ID, r.Codecs)
		}
	}
}

// assertPresentationIsRenditions checks that presentation track i holds
// exactly rendition i's video frames (PTS, DTS, Key, Epoch, Data), in
// order, and the audio track once.
func assertPresentationIsRenditions(t *testing.T, run abrRun) {
	t.Helper()
	pres := stepFrames(run.presentation)
	type frameID struct {
		pts, dts int64
		key      bool
		epoch    uint32
		data     string
	}
	id := func(f media.Frame) frameID {
		return frameID{f.PTS, f.DTS, f.Key, f.Epoch, string(bytes.Join(f.Data, nil))}
	}
	ids := func(frames []media.Frame) []frameID {
		out := make([]frameID, len(frames))
		for i, f := range frames {
			out[i] = id(f)
		}
		return out
	}
	n := len(run.renditions)
	for i, steps := range run.renditions {
		want := videoFrames(stepFrames(steps))
		got := presentationTrackFrames(pres, transcode.PresentationTrack(i))
		require.NotEmpty(t, want, "rendition %d", i)
		assert.Equal(t, ids(want), ids(got), "presentation track %d is rendition %d's video", transcode.PresentationTrack(i), i)
	}
	// The audio once, as rendition 0 has it.
	var want []media.Frame
	for _, f := range stepFrames(run.renditions[0]) {
		if f.Kind() == media.KindAudio {
			want = append(want, f)
		}
	}
	var got []media.Frame
	for _, f := range pres {
		if f.Kind() == media.KindAudio {
			got = append(got, f)
			assert.Equal(t, transcode.PresentationAudioTrack(n, want[0].Track), f.Track, "audio track")
		}
	}
	assert.Equal(t, ids(want), ids(got), "the presentation's audio is the renditions'")
}

// The slow-consumer row's packager: a subscription of slowABRQueue handed
// slowABRBurst deliveries every slowABREvery writes of a 3× replay, so the
// queue gains 8 frames a burst and the hub drops frames for it every one or
// two GOPs (12 losses in the replay's 18.6 s, for the recordings seen).
const (
	slowABRQueue = 64
	slowABREvery = 64
	slowABRBurst = 56
)

// TestABRMatrix runs the presentation of abrLadder (t240, t180, t120, src)
// through the output scenarios, packaged in ABR mode and read back as hls-ts,
// hls-fmp4 and dash with the ABR rules:
//
//   - steady-state: h264_aac.ts; no violation, every frame once, 1 epoch;
//     both masters list the 4 variants; the MPD has one H.264 video set
//     with 4 Representations.
//   - epoch-change: h264_aac_then_640.ts; epochs [1 2] in every format, and
//     one discontinuity, at the same msn, in every playlist.
//   - slow-consumer: h264_aac.ts's presentation replayed 3× into a packager
//     subscription of slowABRQueue handed bursts, as TestPackagerSlow
//     does: Lost > 0, no violation, every playlist's discontinuities at the
//     same msn (completeness is not asserted: the hub dropped frames).
//   - no-bframes (h264_aac_nob.ts), b-frames (h264_pyramid.ts): no
//     violation, every frame once, and presentation track i holds exactly
//     rendition i's video frames of the same run.
//   - 15-fps (h264_aac_15fps.ts), 10-fps (h264_aac_10fps.ts): the same,
//     for sources whose encoded rungs trail the copy rung by 2 s and 3 s of
//     stream time, MergeHold and more (finding C1): the presentation's
//     merger follows that lag, so every epoch still starts on rung 0's IDR
//     (abrRuns) and no rung is left out of any segment (Packager.Rungs).
func TestABRMatrix(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	runs := abrRuns(t, bin, "h264_aac.ts", "h264_aac_then_640.ts", "h264_aac_nob.ts", "h264_pyramid.ts",
		"h264_aac_15fps.ts", "h264_aac_10fps.ts")
	n := len(abrLadder(bin).Renditions)
	t.Run("steady-state", func(t *testing.T) {
		t.Parallel()
		steps := runs["h264_aac.ts"].presentation
		p, base, caps := feedABR(t, steps, 0)
		assertCompleteABR(t, caps, stepFrames(steps))
		assert.Len(t, p.Snapshot().Epochs, 1)
		for _, f := range abrFormats {
			assert.Equal(t, []uint32{1}, epochs(caps[f.name].Frames), f.name)
		}
		assert.Empty(t, assertDiscontinuitiesAligned(t, base))
		assertABRManifests(t, base, n, 1)
	})
	t.Run("epoch-change", func(t *testing.T) {
		t.Parallel()
		steps := runs["h264_aac_then_640.ts"].presentation
		p, base, caps := feedABR(t, steps, 0)
		assertCompleteABR(t, caps, stepFrames(steps))
		assert.Len(t, p.Snapshot().Epochs, 2)
		for _, f := range abrFormats {
			assert.Equal(t, []uint32{1, 2}, epochs(caps[f.name].Frames), f.name)
		}
		assert.Len(t, assertDiscontinuitiesAligned(t, base), 1)
		assertABRManifests(t, base, n, 2)
	})
	t.Run("slow-consumer", func(t *testing.T) {
		t.Parallel()
		r := packABR(t, loopSteps(runs["h264_aac.ts"].presentation, 3), slowABRQueue,
			&handBursts{every: slowABREvery, n: slowABRBurst})
		assert.Positive(t, r.lost, "the packager subscription lost frames")
		disc := assertDiscontinuitiesAligned(t, r.base)
		assert.NotEmpty(t, disc, "a discontinuity after a loss")
		t.Logf("discontinuities at msn %v", disc)
	})
	for _, row := range []struct{ name, fixture string }{
		{"no-bframes", "h264_aac_nob.ts"},
		{"b-frames", "h264_pyramid.ts"},
		{"15-fps", "h264_aac_15fps.ts"},
		{"10-fps", "h264_aac_10fps.ts"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			run := runs[row.fixture]
			assertPresentationIsRenditions(t, run)
			p, base, caps := feedABR(t, run.presentation, 0)
			assertCompleteABR(t, caps, stepFrames(run.presentation))
			assert.Empty(t, assertDiscontinuitiesAligned(t, base))
			// Every rung is in every segment: none left out, no gap.
			rungs := p.Rungs()
			assert.Len(t, rungs, n)
			for track, r := range rungs {
				assert.Zero(t, r, "rung %d", track)
			}
		})
	}
}

// TestABRSwitchTS switches variants at every segment boundary: segment n
// of the h264_aac.ts presentation, looped twice (loopSteps) so that its six
// segments reach every variant, the copy included, is fetched from variant
// n%4 of hls/index.m3u8 (the next variant with a real entry when that one
// lists a gap), and the files, listed for ffmpeg's concat demuxer, decode
// with no error, every video frame once, their PTS strictly increasing.
func TestABRSwitchTS(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	ffprobe := testpeer.Require(t, "ffprobe")
	steps := loopSteps(abrRuns(t, bin, "h264_aac.ts")["h264_aac.ts"].presentation, 2)
	_, base, _ := feedABR(t, steps, 0)

	variants := multivariant(t, base+"hls/index.m3u8").Variants
	lists := make([]hls.MediaPlaylist, 0, len(variants))
	uris := make([]string, 0, len(variants))
	for _, v := range variants {
		uris = append(uris, v.URI)
		lists = append(lists, mediaPlaylist(t, base+"hls/"+v.URI))
	}
	require.Len(t, lists, len(abrLadder(bin).Renditions))
	for i, pl := range lists[1:] {
		require.Equal(t, lists[0].MediaSequence, pl.MediaSequence, uris[i+1])
		require.Len(t, pl.Segments, len(lists[0].Segments), uris[i+1])
	}
	dir := t.TempDir()
	var list strings.Builder
	used := map[int]bool{}
	picks := make([]string, 0, len(lists[0].Segments))
	for j := range lists[0].Segments {
		msn := lists[0].MediaSequence + uint64(j)
		v := -1
		for k := range lists {
			c := (int(msn%uint64(len(lists))) + k) % len(lists)
			if !lists[c].Segments[j].Gap {
				v = c
				break
			}
		}
		require.GreaterOrEqual(t, v, 0, "msn %d: a variant with a real entry", msn)
		used[v] = true
		path := filepath.Join(dir, fmt.Sprintf("seg-%03d.ts", j))
		require.NoError(t, os.WriteFile(path, get(t, base+"hls/"+lists[v].Segments[j].URI), 0o600))
		fmt.Fprintf(&list, "file '%s'\n", path)
		picks = append(picks, fmt.Sprintf("%d:%s", msn, lists[v].Segments[j].URI))
	}
	require.GreaterOrEqual(t, len(used), 3, "at least 3 distinct variants used: %v", picks)
	listPath := filepath.Join(dir, "list.txt")
	require.NoError(t, os.WriteFile(listPath, []byte(list.String()), 0o600))
	t.Logf("segments %v", picks)

	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-f", "concat", "-safe", "0", "-i", listPath, "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), e2eShow(stderr.String()))
	assert.Empty(t, stderr.String(), "ffmpeg stderr")

	cmd = exec.CommandContext(ctx, ffprobe, "-v", "error", "-f", "concat", "-safe", "0", "-i", listPath,
		"-select_streams", "v", "-show_entries", "frame=pts", "-of", "csv=p=0")
	stderr.Reset()
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	require.NoError(t, err, e2eShow(stderr.String()))
	assert.Empty(t, stderr.String(), "ffprobe stderr")
	lines := strings.Fields(string(out))
	pts := make([]int64, 0, len(lines))
	for _, line := range lines {
		v, err := strconv.ParseInt(strings.TrimSuffix(line, ","), 10, 64)
		require.NoError(t, err, "frame pts %q", e2eShow(line))
		pts = append(pts, v)
	}
	// Every rung has the same frames per segment (they key at the same PTS).
	assert.Len(t, pts, len(presentationTrackFrames(stepFrames(steps), transcode.PresentationTrack(0))),
		"ffprobe decoded every video frame")
	for i := 1; i < len(pts); i++ {
		require.Greater(t, pts[i], pts[i-1], "video frame %d PTS increases", i)
	}
	t.Logf("%d segments from %d variants decoded; %d video frames, PTS %d..%d", len(picks), len(used), len(pts),
		pts[0], pts[len(pts)-1])
}

// TestABRRespawn kills the child with SIGKILL once, after its 3rd output
// keyframe on t240, while h264_aac.ts is fed twice at its pace
// (loopSteps, pacedSteps: one upstream epoch, the second pass shifted). The
// presentation gets exactly one new epoch, which starts with rung 0's IDR: its
// epochs are [1 2]; read back, every frame is there once; in hls-ts and
// hls-fmp4 every playlist has exactly one discontinuity, at the same msn; the
// MPD has 2 periods, each with the 4 video Representations.
//
// A rung whose keyframe at the kill's PTS the kill beat (its encoder lags
// rung 0's on a loaded runner) has no frame in epoch 1's last segment, so
// its variants list a gap there (respawnGapAudio): its hls-ts variant then
// lacks that segment's audio, and the gap's EXTINF matches rung 0's entry,
// not the copy rung's longer one (conform's gap-duration, in an uncut
// segment).
//
// Timing budget: the source keys every second from 1.48 s. t240's 3rd
// output keyframe is source key 3.48 s, reached about 2 s after the feed
// starts plus the encoder's latency; the 2× feed lasts about 10 s, so 7
// source keyframes (and about 7.5 s of wall time) remain after the kill
// for the backoff (RespawnMin 250 ms), the new child's start-up and Hello,
// and its first IDR. A single pass would leave one keyframe, at 5.48 s,
// which a loaded runner (arm64, -race, parallel children) can miss.
func TestABRRespawn(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	opt := abrLadder(bin)
	var killed <-chan time.Time
	src := pacedSteps(loopSteps(clockSteps(t, "h264_aac.ts", newFakeClock(packT0).Now), 2))
	run := recordTranscode(t, src, opt, func(tr *transcode.Transcoder) {
		killed = killAfterKeys(t, tr, tr.Hubs()[0], 3)
	})
	at, ok := <-killed
	require.True(t, ok, "the child was killed")
	st := run.stats
	t.Logf("killed at %v; stats %+v", at.Format(time.TimeOnly), st)
	assert.EqualValues(t, 2, st.Spawns)
	assert.EqualValues(t, 1, st.Exits)
	assert.Zero(t, st.Losses)

	pres := stepFrames(run.presentation)
	t.Logf("presentation: %s", trackCounts(pres))
	require.Equal(t, []uint32{1, 2}, epochs(pres), "one new epoch, after the respawn")
	requireRungZeroFirst(t, pres, len(opt.Renditions))
	for i, steps := range run.renditions {
		assert.Equal(t, []uint32{1, 2}, epochs(stepFrames(steps)), opt.Renditions[i].Name)
	}

	p, base, caps := feedABR(t, run.presentation, 0)
	snap := p.Snapshot()
	gapped := respawnGapAudio(t, snap, len(opt.Renditions))
	t.Logf("rungs %+v; audio frames under a TS gap, per variant: %v", p.Rungs(), gapped)
	assertCompleteABRGaps(t, caps, pres, gapped)
	assert.Len(t, snap.Epochs, 2)
	for _, f := range abrFormats {
		assert.Equal(t, []uint32{1, 2}, epochs(caps[f.name].Frames), f.name)
	}
	for f, urls := range abrPlaylists(t, base) {
		for _, u := range urls {
			assert.Len(t, discMSNs(mediaPlaylist(t, u)), 1, "%s: %s has one discontinuity", f, u)
		}
	}
	disc := assertDiscontinuitiesAligned(t, base)
	assertABRManifests(t, base, len(opt.Renditions), 2)
	t.Logf("discontinuity at msn %v", disc)
}

// respawnGapAudio checks that a TS variant lists a gap only where a
// respawn can leave one, and returns, per variant of the n rungs that
// lists one, the number of audio frames its gap left out. The kill comes
// right after rung 0's keyframe at K reaches the hub, and the other
// encoders run on their own threads, so a rung whose keyframe at K the
// kill beat has no frame in the segment at K, which closes uncut at the
// epoch change: R-B8 leaves it out of that segment, and its variant lists
// a gap there. So a gap is only in epoch 1's last segment, never of rung
// 0, the anchor, and the gap's TS, never served, would have held that
// segment's audio, which rung 0's TS holds: epoch 1's last audio frames.
func respawnGapAudio(t *testing.T, snap live.Snapshot, n int) map[int]int {
	t.Helper()
	out := map[int]int{}
	for i, seg := range snap.Segments {
		for r := range n {
			tr := transcode.PresentationTrack(r)
			if slices.ContainsFunc(seg.VariantTS, func(v live.VariantTS) bool { return v.Track == tr }) {
				continue
			}
			require.NotZero(t, r, "segment %d: rung 0, the anchor, lists a gap", seg.Seq)
			require.Less(t, i+1, len(snap.Segments), "segment %d: a gap in the last segment", seg.Seq)
			require.True(t, seg.Epoch == 1 && snap.Segments[i+1].Epoch == 2,
				"segment %d (epoch %d): rung %d lists a gap away from the respawn", seg.Seq, seg.Epoch, r)
			out[r] = tsAudioFrames(t, seg, transcode.PresentationTrack(0))
		}
	}
	return out
}

// assertCompleteABRGaps is assertCompleteABR for a presentation whose TS
// variants may list a gap at the end of epoch 1 (respawnGapAudio):
// hls-fmp4 and dash, and the hls-ts video, as assertCompleteABR; the hls-ts
// audio of variant i (in variant order) is the written audio but for
// epoch 1's last gapped[i] frames.
func assertCompleteABRGaps(t *testing.T, caps map[string]conform.Capture, written []media.Frame, gapped map[int]int) {
	t.Helper()
	isAudio := func(f media.Frame) bool { return f.Kind() == media.KindAudio }
	video := slices.DeleteFunc(slices.Clone(written), isAudio)
	wv, _ := byTrack(video)
	var audio []media.Frame
	for _, f := range written {
		if isAudio(f) {
			audio = append(audio, f)
		}
	}
	require.NotEmpty(t, audio)
	slices.SortStableFunc(audio, func(a, b media.Frame) int {
		return cmp.Or(cmp.Compare(a.Epoch, b.Epoch), cmp.Compare(a.DTS, b.DTS))
	})
	end1 := slices.IndexFunc(audio, func(f media.Frame) bool { return f.Epoch > 1 })
	require.Positive(t, end1, "epoch 1 has audio, and epoch 2")
	for _, f := range abrFormats {
		c, ok := caps[f.name]
		if !ok {
			continue
		}
		if f.name != "hls-ts" {
			assertCompleteABR(t, map[string]conform.Capture{f.name: c}, written)
			continue
		}
		cv := c
		cv.Frames = slices.DeleteFunc(slices.Clone(c.Frames), isAudio)
		assertCompleteABR(t, map[string]conform.Capture{f.name: cv}, video)
		_, ca := byTrack(c.Frames)
		ctracks := sortedKeys(ca)
		if !assert.Len(t, ctracks, len(wv), "hls-ts: one audio capture per variant") {
			continue
		}
		for i, tr := range ctracks {
			k := gapped[i]
			require.LessOrEqual(t, k, end1, "variant %d", i)
			want := slices.Delete(slices.Clone(audio), end1-k, end1)
			assert.Equal(t, shapes(want), shapes(ca[tr]), "hls-ts: variant %d's audio (capture track %d), less %d under its gap", i, tr, k)
		}
	}
}

// tsAudioFrames counts the audio frames of segment seg's TS variant of
// video track tr.
func tsAudioFrames(t *testing.T, seg live.SegmentInfo, tr int) int {
	t.Helper()
	i := slices.IndexFunc(seg.VariantTS, func(v live.VariantTS) bool { return v.Track == tr })
	require.GreaterOrEqual(t, i, 0, "segment %d has variant %d", seg.Seq, tr)
	d, err := ts.NewDemuxer(bytes.NewReader(seg.VariantTS[i].Data))
	require.NoError(t, err)
	n := 0
	for {
		f, err := d.Read()
		if errors.Is(err, io.EOF) {
			return n
		}
		require.NoError(t, err)
		if f.Kind() == media.KindAudio {
			n++
		}
	}
}

// gapRung is the rung TestABRRungGap leaves out: t120.
const gapRung = 2

// TestABRRungGap shows ruling R-B8's other half end to end (Review Focus
// 2): a rung whose IDR a loss swallowed lists a gap rather than a part
// that starts mid-GOP. The h264_aac.ts presentation is handed to an ABR
// packager directly, with rung 2's frames dropped from its IDR at the
// second segment's start K up to its next keyframe (1 s later), and the
// delivery of rung 0's IDR at K, the first at that barrier, carrying Lost,
// as a hub loss just before K signals it. The segment at K is
// discontinuous and has no rung-2 part: hls/v2.m3u8 lists gap-2-{Seq}.ts
// and cmaf/v2.m3u8 a gap entry there, every other variant a real entry;
// every format reads back with no violation, rung 2's frames from its next
// keyframe on and every other frame once; and ffmpeg decodes hls/v2.m3u8
// with no error.
func TestABRRungGap(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	steps := abrRuns(t, bin, "h264_aac.ts")["h264_aac.ts"].presentation
	rung := transcode.PresentationTrack(gapRung)

	// K: the second segment's start, as the barrier makes it, two
	// keyframes after the first.
	keys := keySet(presentationTrackFrames(stepFrames(steps), transcode.PresentationTrack(0)))
	require.GreaterOrEqual(t, len(keys), 4)
	k := keys[2]
	var kept []hub.Delivery
	dropping, lostAt := false, -1
	for _, s := range steps {
		f := s.f
		if f.Track == rung && f.Kind() == media.KindVideo && f.Key {
			dropping = f.PTS == k
		}
		if dropping && f.Track == rung {
			continue
		}
		if lostAt < 0 && f.Track == transcode.PresentationTrack(0) && f.Key && f.PTS == k {
			lostAt = len(kept)
		}
		kept = append(kept, hub.Delivery{Frame: f})
	}
	require.GreaterOrEqual(t, lostAt, 0)
	dropped := len(steps) - len(kept)
	require.Positive(t, dropped)
	kept[lostAt].Lost = uint64(dropped)

	clk := newFakeClock(packT0)
	h := hub.New(hub.Options{})
	for _, s := range steps {
		for _, a := range s.anchors {
			h.SetAnchor(a)
		}
	}
	p := live.NewPackager(h, live.Options{Window: packWindow, Now: clk.Now, ABR: true})
	for _, d := range kept {
		p.Handle(d)
	}
	p.End()
	require.Zero(t, p.Errors())
	require.Zero(t, p.FallbackAnchors())
	base, caps := serveABR(t, p, clk, stepsFeed(steps),
		fmt.Sprintf("rung %d: %d frames dropped from K = %d", rung, dropped, k))

	snap := p.Snapshot()
	at := slices.IndexFunc(snap.Segments, func(seg live.SegmentInfo) bool { return seg.Start == k })
	require.GreaterOrEqual(t, at, 0, "a segment starts at K")
	seg := snap.Segments[at]
	assert.True(t, seg.Discontinuity, "the segment at K follows the loss")
	msn := seg.Seq
	for track := range len(abrLadder(bin).Renditions) {
		for _, f := range []struct{ dir, ext string }{{"hls", "ts"}, {"cmaf", "m4s"}} {
			pl := mediaPlaylist(t, fmt.Sprintf("%s%s/v%d.m3u8", base, f.dir, track))
			i := int(msn - pl.MediaSequence)
			require.Less(t, i, len(pl.Segments))
			e := pl.Segments[i]
			if track == gapRung {
				assert.True(t, e.Gap, "%s v%d: a gap at msn %d", f.dir, track, msn)
				assert.Equal(t, fmt.Sprintf("gap-%d-%d.%s", track, msn, f.ext), e.URI, "%s v%d", f.dir, track)
			} else {
				assert.False(t, e.Gap, "%s v%d: a real entry at msn %d", f.dir, track, msn)
			}
		}
	}
	// The other segments list rung 2 for real.
	for _, other := range snap.Segments {
		if other.Seq != msn {
			assert.True(t, slices.ContainsFunc(other.VariantTS, func(v live.VariantTS) bool { return v.Track == rung }),
				"segment %d has rung %d", other.Seq, rung)
		}
	}

	// Read back: rung 2 without the GOP dropped and without the rest of
	// the segment at K (its first keyframe in it was not at K), everything
	// else once. HLS epochs count discontinuities, so the loss splits them
	// at K; compared over the stream, as the one DASH period.
	flat := func(frames []media.Frame) []media.Frame {
		out := slices.Clone(frames)
		for i := range out {
			out[i].Epoch = 1
		}
		return out
	}
	var want []media.Frame
	for _, d := range kept {
		f := d.Frame
		if f.Track == rung && f.PTS >= seg.Start && f.PTS < seg.Start+seg.Duration {
			continue
		}
		want = append(want, f)
	}
	// hls-fmp4 and dash: everything once, the audio in its own rendition.
	// hls-ts: the video likewise, and the audio in every variant but v2,
	// whose TS the gap left out at K.
	checked := map[string]conform.Capture{}
	for name, c := range caps {
		c.Frames = flat(c.Frames)
		if name == "hls-ts" {
			c.Frames = slices.DeleteFunc(c.Frames, func(f media.Frame) bool { return f.Kind() == media.KindAudio })
		}
		checked[name] = c
	}
	videoOnly := slices.DeleteFunc(flat(want), func(f media.Frame) bool {
		return f.Kind() == media.KindAudio
	})
	for _, f := range abrFormats {
		w := flat(want)
		if f.name == "hls-ts" {
			w = videoOnly
		}
		assertCompleteABR(t, map[string]conform.Capture{f.name: checked[f.name]}, w)
	}
	audio := len(want) - len(videoOnly)
	inK := tsAudioFrames(t, seg, transcode.PresentationTrack(0))
	require.Positive(t, inK)
	_, ca := byTrack(caps["hls-ts"].Frames)
	counts := make([]int, 0, len(ca))
	for _, tr := range sortedKeys(ca) {
		counts = append(counts, len(ca[tr]))
	}
	want4 := []int{audio, audio, audio - inK, audio} // per variant, in order
	assert.Equal(t, want4, counts, "hls-ts audio per variant: v2 lacks the %d frames of the segment at K", inK)
	es := map[uint32]bool{}
	for _, f := range caps["hls-ts"].Frames {
		es[f.Epoch] = true
	}
	assert.Equal(t, map[uint32]bool{1: true, 2: true}, es, "hls-ts: the loss is a discontinuity")

	ffmpeg := testpeer.Require(t, "ffmpeg")
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-i", fmt.Sprintf("%shls/v%d.m3u8", base, gapRung), "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	require.NoError(t, cmd.Run(), e2eShow(stderr.String()))
	assert.Empty(t, stderr.String(), "ffmpeg stderr")
}

// gstDASHWindowLimit is GStreamer 1.24's defect with a live DASH
// SegmentTimeline whose window slides (TestABRPlayers' gstreamer/dash row,
// ruling R-B9).
const gstDASHWindowLimit = "GStreamer 1.24's dashdemux2 (1.24.2) skips segments of a live DASH SegmentTimeline " +
	"after each MPD update that evicted segments: it asks for fragments ahead of the live edge (Download waiting " +
	"for 5 s, Seek to after last segment) and stalls, with no buffer at all or none after its first 8 s. Seen on " +
	"the ABR presentation and on the plain M3 DASH of h264_aac.ts and of a seamless video-only loop; and on the " +
	"reference, ffmpeg 6.1's own live DASH muxer (2 video Representations and AAC, window 5, 2 s segments), it " +
	"got no buffer in 12 s and 40 s runs while VLC 3.0.20 played that MPD's segments in order (ruling R-B9). " +
	"Both 1.24.2 and 1.28.2 play a window they join young (no segment evicted yet); 1.28.2 passes the pass rule " +
	"on ours only then (first buffer after 6 to 8 s, joined with four of six segments listed); see the Backlog for what it does over 30 s"

// gstYoungListed is how many segments TestABRPlayers' gstreamer/dash row
// waits for before GStreamer joins: fewer than the packager's window of
// six, so that the window has not slid when GStreamer joins it.
const gstYoungListed = 4

// The gstreamer/dash limit probe (OS_PEER_LIMITS=1 on GStreamers before
// 1.28) replays the presentation gstLimitPasses times (60 s), so that the
// window slides for all of its gstLimitRun run: with a short replay the
// window stops sliding when the replay ends and GStreamer 1.24 then fills
// its buffer and plays. GStreamer 1.24.2 got no buffer, or 225 to 308
// video buffers and none after 8.2 s (6 runs); 1.28.2, though it also
// skipped ahead once, still got video buffers 24 s in (2 runs).
const (
	gstLimitPasses = 12
	gstLimitRun    = 30 * time.Second
	gstLimitTail   = 10 * time.Second
)

// probeABR runs ffprobe on u and returns the heights of the video streams
// it lists, sorted, the number of audio streams, and its stderr.
func probeABR(t *testing.T, ffprobe, u string) (heights []int, audio int, stderr string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffprobe, "-v", "error", "-show_entries", "stream=index,codec_type,height",
		"-of", "json", u)
	var errb bytes.Buffer
	cmd.Stderr = &errb
	out, err := cmd.Output()
	require.NoError(t, err, "ffprobe %s: %s", u, e2eShow(errb.String()))
	var v struct {
		Streams []struct {
			Type   string `json:"codec_type"`
			Height int    `json:"height"`
		} `json:"streams"`
	}
	require.NoError(t, json.Unmarshal(out, &v), "ffprobe %s: %s", u, e2eShow(out))
	for _, s := range v.Streams {
		switch s.Type {
		case "video":
			heights = append(heights, s.Height)
		case "audio":
			audio++
		}
	}
	slices.Sort(heights)
	return heights, audio, errb.String()
}

// gstBefore128 reports whether gst-launch-1.0 ("gst-launch-1.0 version
// 1.24.2") is a GStreamer before 1.28; a major version of 2 or more counts
// as 1.28 or later. ok is false when the version does not parse.
func gstBefore128(t *testing.T, gst testpeer.Peer) (before, ok bool) {
	t.Helper()
	_, v, found := strings.Cut(gst.Version(t), " version ")
	if !found {
		return false, false
	}
	parts := strings.SplitN(v, ".", 3)
	if len(parts) < 2 {
		return false, false
	}
	major, err1 := strconv.Atoi(parts[0])
	minor, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil {
		return false, false
	}
	return major < 1 || major == 1 && minor < 28, true
}

// TestABRPlayers plays the ABR presentation of h264_aac.ts (abrLadder: t240,
// t180, t120 and src, a copy of the 320x240 source), replayed playerPasses
// times at its pace into a live ABR packager per row, with real players:
//
//   - ffprobe on hls/index.m3u8, cmaf/master.m3u8 and cmaf/index.mpd lists
//     4 video streams, of heights 240, 180, 120 and the source's (240), and
//     audio, with nothing on stderr.
//   - VLC plays each of the three with TestVLCClass's pass rule (6 s to
//     the stats, the dump of at least 4 s of each kind), tolerating its
//     start-up pair as that test's adaptive rows and TestTranscodeVLC do
//     (ruling R-T1c); any other decoder error fails.
//   - GStreamer (uridecodebin3, as TestGStreamerClass) plays
//     hls/index.m3u8 and cmaf/index.mpd with the GStreamer pass rule: each
//     sink gets a buffer within 10 s, and no ERROR in 12 s. GStreamer 1.24
//     cannot play a live DASH window that slides (gstDASHWindowLimit): on
//     GStreamers before 1.28 the gstreamer/dash row skips naming it, or with
//     OS_PEER_LIMITS=1 probes it (gstLimitPasses, gstLimitRun) and fails if
//     that GStreamer still gets video buffers in the run's last
//     gstLimitTail, or logs an ERROR (ruling R-B9).
//
// The VLC rows run one after the other (as TestVLCClass's); the ffprobe
// and GStreamer rows overlap them, each on its own replay.
func TestABRPlayers(t *testing.T) {
	bin := testpeer.OSTranscoder(t)
	ffprobe := testpeer.Require(t, "ffprobe")
	steps := abrRuns(t, bin, "h264_aac.ts")["h264_aac.ts"].presentation
	srcHeight := 0
	for _, f := range stepFrames(steps) {
		if f.Track == transcode.PresentationTrack(len(abrLadder(bin).Renditions)-1) && f.Config != nil {
			srcHeight = f.Config.Height
			break
		}
	}
	require.Equal(t, 240, srcHeight, "h264_aac.ts is 320x240")
	want := []int{120, 180, 240, srcHeight}
	slices.Sort(want)

	for _, f := range abrFormats {
		t.Run("ffprobe/"+f.name, func(t *testing.T) {
			t.Parallel()
			p, base := liveABR(t, steps, playerPasses)
			waitListed(t, p, 3)
			heights, audio, stderr := probeABR(t, ffprobe, base+f.path)
			t.Logf("%s: video heights %v, %d audio streams; stderr %q", f.path, heights, audio, e2eShow(stderr))
			assert.Equal(t, want, heights, "the 4 rungs' video")
			assert.Positive(t, audio, "audio")
			assert.Empty(t, stderr, "ffprobe stderr")
		})
	}
	t.Run("vlc", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, path string
			modules    []string
		}{
			{"hls-ts", "hls/index.m3u8", []string{"adaptive", "ts", "avcodec"}},
			{"hls-fmp4", "cmaf/master.m3u8", []string{"adaptive", "mp4", "avcodec"}},
			{"dash", "cmaf/index.mpd", []string{"adaptive", "mp4", "avcodec"}},
		} {
			t.Run(row.name, func(t *testing.T) {
				vlc := testpeer.VLC(t, row.modules...)
				p, base := liveABR(t, steps, playerPasses)
				// A window of five segments (10 s), as TestVLCClass:
				// VLC's DASH client starts suggestedPresentationDelay (6 s)
				// behind the live edge.
				waitListed(t, p, 5)
				vlcPlays(t, vlc, ffprobe, base+row.path, true)
			})
		}
	})
	hlsTS := []string{"uridecodebin3", "hlsdemux2", "tsdemux", "avdec_h264", "avdec_aac", "queue", "fakesink"}
	dash := []string{"uridecodebin3", "dashdemux2", "qtdemux", "avdec_h264", "avdec_aac", "queue", "fakesink"}
	for _, row := range []struct {
		name, path string
		elements   []string
	}{
		{"hls-ts", "hls/index.m3u8", hlsTS},
		{"dash", "cmaf/index.mpd", dash},
	} {
		t.Run("gstreamer/"+row.name, func(t *testing.T) {
			t.Parallel()
			gst := testpeer.GStreamer(t, row.elements...)
			limited, passes := false, playerPasses
			if row.name == "dash" {
				before, ok := gstBefore128(t, gst)
				require.True(t, ok, "%s: version %q", gst, gst.Version(t))
				if before {
					peerLimit(t, gstDASHWindowLimit)
					limited, passes = true, gstLimitPasses
				}
			}
			p, base := liveABR(t, steps, passes)
			if !limited {
				// GStreamer (1.24 and 1.28) plays a live DASH window only
				// when it joins it young (ruling R-B9, as corrected by
				// M6.4's Task 15), so the row joins with four of the six
				// segments the window holds listed, and none evicted yet,
				// as TestSessionsPeers' row does: joined at five, a sixth and a
				// seventh came within GStreamer's start-up and 2 runs in 8
				// failed on 1.28.2 (12 of 12 passed joined at four, on
				// 2026-11-30). dashdemux2 joins suggestedPresentationDelay
				// (6 s) behind the live edge and buffers 10 s
				// (adaptivedemux2's low watermark) before its first buffer,
				// which came after 8 s of the pass rule's 10 with three
				// segments listed, after 6 to 8 s with four and after 4 to
				// 6 s with five.
				waitListed(t, p, gstYoungListed)
				require.Zero(t, p.Snapshot().Segments[0].Seq, "the window has not slid yet")
				gstPlays(t, gst, hlsPipeline(base+row.path))
				return
			}
			// Five segments, as for VLC. The probe's window slides for all
			// of its run.
			waitListed(t, p, 5)
			// The probe: a window that slides for all of a gstLimitRun run;
			// a GStreamer that plays it still gets video buffers in the
			// run's last gstLimitTail.
			res := <-runGst(t, gst, hlsPipeline(base+row.path), gstLimitRun)
			var last time.Duration
			if ts := res.times["v"]; len(ts) > 0 {
				last = ts[len(ts)-1].Sub(res.start)
			}
			t.Logf("%s: buffers %v in %v, the last video buffer after %v, errors %q (limit probe)", gst,
				res.counts(), gstLimitRun, last.Round(time.Millisecond), res.errLines)
			if last > gstLimitRun-gstLimitTail {
				t.Errorf("%s now plays a sliding live DASH window: lift the skip (ruling R-B9)", gst)
				return
			}
			// The known failure mode is a silent stall: no ERROR (a 404, a
			// missing element or a pipeline error is another failure), and
			// no video buffer in the run's last gstLimitTail.
			assert.Empty(t, res.errLines, "the known failure mode: a stall without ERROR")
		})
	}
}
