package e2e

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// A stream's live block: the length of its HLS and DASH segments and how
// many the playlists list, on a source as it comes and on a ladder, with the
// recording beside them, and an edit of both while a player plays.

const (
	// segTol is the tolerance of a segment's length. The source has 25
	// frames a second and a keyframe every second, but where its clip starts
	// over, every 6 s, a frame lasts 61 ms.
	segTol = 100 * time.Millisecond
	// segWait bounds the wait for a window of 30 s to fill on a busy host.
	segWait = 2 * time.Minute
)

// segStream is stream name on input with the live block l, HLS, DASH and a
// recording on.
func segStream(name, input string, l spec.Live) spec.Stream {
	return spec.Stream{
		Name:    name,
		Inputs:  []spec.Input{{URL: input}},
		Live:    &l,
		DVR:     &spec.DVR{RetentionHours: 1},
		Outputs: &spec.Outputs{HLS: true, DASH: true},
	}
}

// segLadder is a small ladder with a keyframe every second.
func segLadder() *spec.Transcode {
	tr := srvLadder("", 180, 120).Transcode
	tr.Video = &spec.VideoOptions{KeyframeIntervalSec: 1}
	return tr
}

// segPlaylists are the URLs of the media playlists of a served name, in
// HLS's both forms.
func segPlaylists(t *testing.T, m *harness, served string) []string {
	t.Helper()
	urls := cmafPlaylists(t, m.live(served))
	ts := m.live(served) + "hls/"
	body := string(m.mediaGet(t, ts+"index.m3u8").body)
	if !strings.Contains(body, "#EXT-X-STREAM-INF") {
		return append(urls, ts+"index.m3u8")
	}
	for _, v := range multivariant(t, ts+"index.m3u8").Variants {
		urls = append(urls, ts+v.URI)
	}
	return urls
}

// segFull waits until the HLS playlist of a served name has slid with
// l's segments alone, so that it lists a whole window.
func segFull(t *testing.T, m *harness, served string, l spec.Live) {
	t.Helper()
	m.listed(t, served, 1)
	u := segPlaylists(t, m, served)[0]
	pollUntil(t, segWait, func() bool {
		pl, err := readPlaylist(t.Context(), u)
		return err == nil && len(pl.Segments) == l.WindowSegments && !slices.ContainsFunc(pl.Segments, func(s hls.Segment) bool {
			return (s.Duration - time.Duration(l.SegmentSec)*time.Second).Abs() > segTol
		})
	}, "%s lists %d segments of %d s", served, l.WindowSegments, l.SegmentSec)
}

// segPlay has ffmpeg copy d of the stream at u and returns the frames. What
// ffmpeg says is logged, not judged: its parser complains of the first
// packets of a multivariant fMP4 playlist whatever the segments, and segNoHole
// and the conform readers judge the media.
func segPlay(t *testing.T, ffmpeg, u string, d time.Duration) []framecrcLine {
	t.Helper()
	r := execFor(t, d+time.Minute, ffmpeg, "-nostdin", "-hide_banner", "-v", "error", "-i", u, "-t", strconv.Itoa(int(d.Seconds())),
		"-map", "0:v:0", "-map", "0:a:0", "-c", "copy", "-f", "framecrc", "-")
	require.NoError(t, r.err, "ffmpeg %s: %s", u, e2eShow(r.stderr))
	t.Logf("ffmpeg %s: %s", u, e2eShow(r.stderr))
	return parseFramecrc(t, []byte(r.stdout))
}

// segNoHole requires that a player got d of video and audio with no hole.
// The last half second is left out: ffmpeg stops at a decode time, before
// some of the pictures shown there.
func segNoHole(t *testing.T, lines []framecrcLine, d time.Duration, what string) {
	t.Helper()
	require.NotEmpty(t, lines, what)
	from, end := lines[0].at, lines[0].at
	for _, l := range lines {
		from, end = min(from, l.at), max(end, l.at)
	}
	assert.GreaterOrEqual(t, end-from, d.Seconds()-0.5, "%s: the media played", what)
	lines = slices.DeleteFunc(slices.Clone(lines), func(l framecrcLine) bool { return l.at > end-0.5 })
	for s, name := range []string{"video", "audio"} {
		gap, from, to, n := largestGap(lines, s)
		assert.Positive(t, n, "%s: %s frames", what, name)
		assert.LessOrEqual(t, gap, segTol.Seconds(), "%s: the largest %s step, from %.3f to %.3f s", what, name, from, to)
	}
}

// segCheck checks what a served name lists under l, a whole window, and has
// the conform readers and ffmpeg read it.
func segCheck(t *testing.T, m *harness, ffmpeg, served string, l spec.Live) {
	segFull(t, m, served, l)
	every := time.Duration(l.SegmentSec) * time.Second
	for _, u := range segPlaylists(t, m, served) {
		pl := mediaPlaylist(t, u)
		assert.Len(t, pl.Segments, l.WindowSegments, u)
		assert.Equal(t, l.SegmentSec, pl.TargetDuration, u)
		keySegments(t, pl, every, segTol, u)
	}
	man := mpd(t, m.live(served))
	assert.Equal(t, every, time.Duration(man.MinimumUpdatePeriod), "minimumUpdatePeriod")
	assert.InDelta(t, 3*every.Seconds(), time.Duration(man.SuggestedPresentationDelay).Seconds(), 3*segTol.Seconds(), "suggestedPresentationDelay")
	assert.InDelta(t, float64(l.WindowSegments)*every.Seconds(), time.Duration(man.TimeShiftBufferDepth).Seconds(),
		float64(l.WindowSegments)*segTol.Seconds(), "timeShiftBufferDepth")

	// A window and one more segment, so that every reader polls.
	d := time.Duration(l.WindowSegments+1) * every
	reads := map[string]<-chan srvSeg{}
	for _, f := range []string{pathHLSTS, pathHLSFMP4, pathDASH} {
		reads[f] = m.readSegmented(f, served, d)
	}
	for _, f := range []string{"cmaf/master.m3u8", "cmaf/index.mpd"} {
		segNoHole(t, segPlay(t, ffmpeg, m.live(served)+f, 3*every), 3*every, served+" "+f)
	}
	for f, ch := range reads {
		r := <-ch
		assert.Equal(t, 1, avEpochs(t, served+" "+f, r.c, r.err), "%s %s: epochs", served, f)
	}
	assert.Zero(t, m.status(t, strings.SplitN(served, "_", 2)[0]).Restarts)
}

// segRecorded checks that the recording of a stream lists segments of
// sec seconds with no gap, and that the conform readers read it.
func segRecorded(t *testing.T, m *dvrHarness, name string, sec int, aligned bool) {
	t.Helper()
	pl, es := m.v0(t, name, "")
	assert.Equal(t, sec, pl.TargetDuration, "the recording's target duration")
	require.NotEmpty(t, es)
	assert.Zero(t, dvrDiscs(es))
	assert.Empty(t, dvrJumps(es))
	keySegments(t, pl, time.Duration(sec)*time.Second, segTol, "the recording of "+name)
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		dvrConform(t, m.dvrURL(name, f, ""), true, false, aligned)
	}
}

// segCases are the live blocks the scenarios run. Unit tests cover the
// longest windows, which take minutes to fill.
var segCases = []spec.Live{
	{SegmentSec: 1, WindowSegments: 3},
	{SegmentSec: 1, WindowSegments: 12},
	{SegmentSec: 4, WindowSegments: 3},
	{SegmentSec: 10, WindowSegments: 3},
}

// segName names the stream of a case.
func segName(l spec.Live) string { return fmt.Sprintf("s%dx%d", l.SegmentSec, l.WindowSegments) }

// TestLiveSegments plays a source with a keyframe every second as it comes,
// in segments of 1, 4 and 10 s and windows of 3 and 12.
func TestLiveSegments(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := dvrStart(t, dvrOpt{})
	input := clipInput(t, ffmpeg, "h264_aac.ts")
	for _, l := range segCases {
		t.Run(segName(l), func(t *testing.T) {
			t.Parallel()
			hookCreate(t, m.harness, segStream(segName(l), input, l))
			segCheck(t, m.harness, ffmpeg, segName(l), l)
			segRecorded(t, m, segName(l), l.SegmentSec, false)
		})
	}
}

// TestLiveSegmentsLadder plays a ladder the same way: the presentation, whose
// rungs are cut together, and one rendition.
func TestLiveSegmentsLadder(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := dvrStart(t, dvrOpt{transcoder: bin})
	input := clipInput(t, ffmpeg, "h264_aac.ts")
	for _, l := range segCases {
		if l.WindowSegments == 12 {
			continue // the window is the packager's, as without a ladder
		}
		t.Run(segName(l), func(t *testing.T) {
			t.Parallel()
			name := segName(l)
			sp := segStream(name, input, l)
			sp.Transcode = segLadder()
			hookCreate(t, m.harness, sp)
			segCheck(t, m.harness, ffmpeg, name, l)
			segCheck(t, m.harness, ffmpeg, name+"_120", l)
			segRecorded(t, m, name, l.SegmentSec, true)
			samples := m.scrape(t)
			for _, track := range []string{"0", "1"} {
				assert.Zero(t, srvFind(t, samples, "openstreamer_packager_rung_gaps_total", "stream", name, "name", name, "track", track),
					"segments without the rung %s", track)
			}
		})
	}
}

// TestLiveSegmentsLongerInterval: a ladder whose keyframes are farther apart
// than segment_sec has segments of the keyframe interval, and one whose
// interval does not divide it segments of the next multiple.
func TestLiveSegmentsLongerInterval(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	input := clipInput(t, ffmpeg, "h264_aac.ts")
	for _, c := range []struct{ segment, interval, want int }{{1, 2, 2}, {4, 3, 6}} {
		name := fmt.Sprintf("s%dk%d", c.segment, c.interval)
		sp := srvLadder(input, 120)
		sp.Name = name
		sp.Transcode.Video = &spec.VideoOptions{KeyframeIntervalSec: c.interval}
		sp.Live = &spec.Live{SegmentSec: c.segment, WindowSegments: 3}
		sp.Outputs = &spec.Outputs{HLS: true}
		m.createStream(t, sp)
		segFull(t, m, name, spec.Live{SegmentSec: c.want, WindowSegments: 3})
	}
}

// TestLiveSegmentsEdit edits the live block while ffmpeg plays the stream
// over HLS and DASH: 4 s segments, then 1 s in a longer window, then 4 s
// again. The edit is live, ffmpeg and the conform reader read on with no
// hole, no playlist shows a discontinuity, and the recording goes on.
func TestLiveSegmentsEdit(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	for _, ladder := range []bool{false, true} {
		name := map[bool]string{false: "source", true: "ladder"}[ladder]
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			o := dvrOpt{}
			if ladder {
				o.transcoder = testpeer.OSTranscoder(t)
			}
			m := dvrStart(t, o)
			long, short := spec.Live{SegmentSec: 4, WindowSegments: 3}, spec.Live{SegmentSec: 1, WindowSegments: 12}
			sp := segStream("cam", clipInput(t, ffmpeg, "h264_aac.ts"), long)
			if ladder {
				sp.Transcode = segLadder()
			}
			hookCreate(t, m.harness, sp)
			segFull(t, m.harness, "cam", long)
			before := m.status(t, "cam")

			watch := watchPlaylist(m.live("cam") + "cmaf/v0.m3u8")
			t.Cleanup(watch.end)
			const play = 44 * time.Second
			type played struct {
				path string
				run  srvRun
			}
			players := make(chan played, 2)
			// ffmpeg's HLS reader ends a track whose playlist gained nothing
			// in max_reload reads: 100 in ffmpeg 8, and 3 in 6.1, which lie
			// within the first of the longer segments.
			for f, opts := range map[string][]string{"cmaf/master.m3u8": {"-max_reload", "100"}, "cmaf/index.mpd": nil} {
				go func() {
					args := append([]string{"-nostdin", "-hide_banner", "-v", "error"}, opts...)
					args = append(args, "-i", m.live("cam")+f,
						"-t", strconv.Itoa(int(play.Seconds())), "-map", "0:v:0", "-map", "0:a:0", "-c", "copy", "-f", "framecrc", "-")
					players <- played{f, execFor(t, play+time.Minute, ffmpeg, args...)}
				}()
			}
			read := m.readSegmented(pathHLSFMP4, "cam", play)
			readDASH := m.readSegmented(pathDASH, "cam", play)
			time.Sleep(3 * time.Second)

			sp.Live = &short
			putApplied(t, m.harness, sp, "live")
			assert.Equal(t, 4, mediaPlaylist(t, m.live("cam")+"cmaf/v0.m3u8").TargetDuration, "the segments of before are listed")
			segFull(t, m.harness, "cam", short)
			for _, u := range segPlaylists(t, m.harness, "cam") {
				assert.Equal(t, 1, mediaPlaylist(t, u).TargetDuration, u)
			}
			sp.Live = &long
			putApplied(t, m.harness, sp, "live")
			pl := mediaPlaylist(t, m.live("cam")+"cmaf/v0.m3u8")
			assert.Equal(t, 4, pl.TargetDuration)
			assert.GreaterOrEqual(t, len(pl.Segments), 9, "the playlist keeps three target durations, not three segments of 1 s")
			segFull(t, m.harness, "cam", long)

			for range 2 {
				p := <-players
				require.NoError(t, p.run.err, "ffmpeg %s: %s", p.path, e2eShow(p.run.stderr))
				t.Logf("ffmpeg %s: %s", p.path, e2eShow(p.run.stderr))
				segNoHole(t, parseFramecrc(t, []byte(p.run.stdout)), play, p.path)
			}
			for f, ch := range map[string]<-chan srvSeg{pathHLSFMP4: read, pathDASH: readDASH} {
				r := <-ch
				assert.Equal(t, 1, avEpochs(t, f, r.c, r.err), "%s: epochs", f)
			}
			watch.end()
			watch.check(t, 0)

			st := m.status(t, "cam")
			assert.Equal(t, before.Generation, st.Generation, "the generation")
			assert.Zero(t, st.Rebuilds+st.Restarts, "rebuilds and restarts")
			_, es := m.v0(t, "cam", "")
			assert.Zero(t, dvrDiscs(es), "discontinuities in the recording")
			assert.Len(t, m.doc(t, "cam").Ranges, 1)
			for _, f := range []string{"index.m3u8", "index.mpd"} {
				dvrConform(t, m.dvrURL("cam", f, ""), true, false, ladder)
			}
		})
	}
}

// TestLiveSegmentsEditShorter edits 3 segments of 10 s to 3 of 1 s, while
// ffmpeg plays the stream over HLS, in both its forms, and over DASH: the
// playlists come down to 3 s of media from 30 s, and only once every player
// has read of the shorter segments, so none loses media.
func TestLiveSegmentsEditShorter(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := dvrStart(t, dvrOpt{})
	long, short := spec.Live{SegmentSec: 10, WindowSegments: 3}, spec.Live{SegmentSec: 1, WindowSegments: 3}
	// 180 s, not clipInput's 120: at its end a clip starts again, a new epoch,
	// and the players below read for almost two minutes.
	sp := segStream("cam", scratchURL(t, loopClip(t, ffmpeg, "h264_aac.ts", 30, 0)), long)
	hookCreate(t, m.harness, sp)
	segFull(t, m.harness, "cam", long)
	watch := watchPlaylist(m.live("cam") + "cmaf/v0.m3u8")
	t.Cleanup(watch.end)

	// The players start 30 s behind, and the window comes down about 70 s
	// after the edit.
	const play = 115 * time.Second
	runs := map[string]<-chan srvRun{}
	for f, opts := range map[string][]string{
		"hls/index.m3u8": {"-max_reload", "100"}, "cmaf/master.m3u8": {"-max_reload", "100"}, "cmaf/index.mpd": nil,
	} {
		ch := make(chan srvRun, 1)
		runs[f] = ch
		go func() {
			args := append([]string{"-nostdin", "-hide_banner", "-v", "error"}, opts...)
			args = append(args, "-i", m.live("cam")+f,
				"-t", strconv.Itoa(int(play.Seconds())), "-map", "0:v:0", "-map", "0:a:0", "-c", "copy", "-f", "framecrc", "-")
			ch <- execFor(t, play+time.Minute, ffmpeg, args...)
		}()
	}
	reads := map[string]<-chan srvSeg{}
	for _, f := range []string{pathHLSTS, pathHLSFMP4, pathDASH} {
		reads[f] = m.readSegmented(f, "cam", play)
	}
	time.Sleep(3 * time.Second)

	sp.Live = &short
	putApplied(t, m.harness, sp, "live")
	segFull(t, m.harness, "cam", short)
	for f, ch := range runs {
		r := <-ch
		require.NoError(t, r.err, "ffmpeg %s: %s", f, e2eShow(r.stderr))
		t.Logf("ffmpeg %s: %s", f, e2eShow(r.stderr))
		segNoHole(t, parseFramecrc(t, []byte(r.stdout)), play, f)
	}
	for f, ch := range reads {
		r := <-ch
		assert.Equal(t, 1, avEpochs(t, f, r.c, r.err), "%s: epochs", f)
	}
	watch.end()
	watch.check(t, 0)
	assert.Equal(t, short.SegmentSec, mediaPlaylist(t, m.live("cam")+"cmaf/v0.m3u8").TargetDuration)
}

// TestLongSegmentsKeepSession: a viewer of 10 s segments asks for a playlist
// every 10 s, and keeps its session under an idle_timeout_sec of 5; once it
// is gone, the session ends.
func TestLongSegmentsKeepSession(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := dvrStart(t, dvrOpt{sessions: []string{"idle_timeout_sec: 5"}})
	hookCreate(t, m.harness, segStream("cam", clipInput(t, ffmpeg, "h264_aac.ts"), spec.Live{SegmentSec: 10, WindowSegments: 3}))
	pollUntil(t, segWait, func() bool {
		return m.mediaGet(t, m.live("cam")+"cmaf/v0.m3u8").code == http.StatusOK && m.doc(t, "cam").Newest != nil
	}, "a first segment, live and recorded")
	for _, u := range []string{m.live("cam") + "cmaf/v0.m3u8", m.dvrURL("cam", "v0.m3u8", "")} {
		require.Equal(t, http.StatusOK, m.mediaGet(t, u).code, u)
	}
	ids := func() (out []string) {
		for _, r := range sessList(t, m.harness, "?stream=cam") {
			out = append(out, r.ID)
		}
		slices.Sort(out)
		return out
	}
	first := ids()
	require.Len(t, first, 2, "one live, one of the recording")
	time.Sleep(11 * time.Second)
	assert.Equal(t, first, ids(), "between two requests of a player")
	pollUntil(t, 20*time.Second, func() bool { return len(ids()) == 0 }, "the viewer is gone")
}
