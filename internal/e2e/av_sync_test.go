package e2e

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/pkg/dash"
)

// Picture and sound in step: what a decoder shows and plays from every output
// of a source with marks (internal/avsync), a white flash and a tone burst
// that start together, against what it shows and plays from the source.

// syncMarks are the marks of every source here. A keyframe comes at each whole
// second, so the black and the silence around a mark, 1.1 s to 2.3 s into each
// period of 5 s, start right after one: a reader or an input that joins at a
// keyframe never cuts the front of a mark.
var syncMarks = avsync.Marks{Period: 5 * time.Second, First: 1600 * time.Millisecond}

// syncClear is a time of each period with no part of a mark for 2.6 s after
// it: when an input is stopped or left.
const syncClear = 2500 * time.Millisecond

// The videos of the sources: H.264, H.264 coded interlaced, top field first,
// with true 50 Hz motion, and H.265.
const (
	syncAVC   = "h264"
	syncWoven = "h264 interlaced"
	syncHEVC  = "h265"
)

// syncClip writes a source with marks of the length d into a new directory of
// the scratch mount: one of the videos above, 320x240 at 25 pictures a second
// with B-frames and a keyframe each second, and AAC. It returns the file's
// path.
func syncClip(t *testing.T, ffmpeg string, d time.Duration, video string) string {
	t.Helper()
	rate, weave := "25", "[v0]null[v]"
	coded := []string{"-c:v", "libx264", "-preset", "veryfast", "-profile:v", "main", "-bf", "2", "-g", "25", "-keyint_min", "25", "-sc_threshold", "0"}
	switch video {
	case syncWoven:
		rate, weave = "50", "[v0]tinterlace=mode=interleave_top,setfield=tff[v]"
		coded = append(coded, "-flags", "+ildct+ilme", "-x264-params", "tff=1")
	case syncHEVC:
		coded = []string{"-c:v", "libx265", "-preset", "ultrafast", "-x265-params", "keyint=25:min-keyint=25:scenecut=0:open-gop=0:bframes=2:log-level=error"}
	}
	out := filepath.Join(scratchDir(t), "marks.ts")
	r := execFor(t, time.Minute, ffmpeg, slices.Concat([]string{
		"-hide_banner", "-loglevel", "error", "-nostdin",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=" + rate,
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-filter_complex", syncMarks.Filter("0:v", "1:a", "v0", "a") + ";" + weave, "-map", "[v]", "-map", "[a]",
		"-t", strconv.FormatFloat(d.Seconds(), 'f', -1, 64), "-pix_fmt", "yuv420p", "-b:v", "400k",
	}, coded, []string{"-c:a", "aac", "-b:a", "96k", "-f", "mpegts", out})...)
	require.NoError(t, r.err, "%s", srvLast(r.stderr, 6))
	return out
}

// syncInput is the VOD input of a file that syncClip wrote.
func syncInput(file string) string {
	return scratchInput(filepath.Dir(file), filepath.Base(file))
}

// syncCase is one read of an output.
type syncCase struct {
	name   string
	marks  int           // how many whole marks it holds at least
	source time.Duration // the source's own offset
	run    <-chan syncResult
}

// syncResult is what a read decoded, and its marks.
type syncResult struct {
	c     avsync.Capture
	pairs []avsync.Pair
	err   error
}

// syncStall is how much longer than its media a read may take: the joins and
// the holes of a failover, on a loaded machine.
const syncStall = 40 * time.Second

// syncDecode runs ffmpeg with args, avsync's, and reads what it decoded.
func syncDecode(ctx context.Context, t *testing.T, ffmpeg string, args []string) (avsync.Capture, error) {
	t.Helper()
	cmd := testpeer.Host(ffmpeg).Command(ctx, t, testpeer.Run{}, args...)
	var out, log bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &log
	if err := cmd.Run(); err != nil {
		return avsync.Capture{}, fmt.Errorf("ffmpeg: %w: %s", err, srvLast(log.String(), 6))
	}
	return avsync.Parse(&out)
}

// syncRead decodes d of u and pairs its marks, on a goroutine that ends
// with the read, at most syncStall late. ffmpeg 6.1 stops reading a playlist
// for good once three reloads brought no new segment, as during a failover;
// 8 waits for a hundred.
func syncRead(t *testing.T, ffmpeg, u string, d time.Duration) <-chan syncResult {
	t.Helper()
	opts := probeArgs(u)
	if strings.Contains(u, ".m3u8") {
		opts = append(opts, "-max_reload", "100")
	}
	return syncGo(t, d, func(ctx context.Context) (avsync.Capture, error) {
		return syncDecode(ctx, t, ffmpeg, avsync.Args(u, d, opts...))
	})
}

// syncGo runs read, of d of media, and pairs the marks it returns.
func syncGo(t *testing.T, d time.Duration, read func(ctx context.Context) (avsync.Capture, error)) <-chan syncResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), d+syncStall)
	ch := make(chan syncResult, 1)
	go func() {
		defer cancel()
		var res syncResult
		if res.c, res.err = read(ctx); res.err == nil {
			res.pairs, res.err = syncMarks.Pair(res.c)
		}
		ch <- res
	}()
	return ch
}

// syncSource is the offset of a source file itself, read from its start: the
// same at every mark but for a block of sound.
func syncSource(t *testing.T, ffmpeg, file string) time.Duration {
	t.Helper()
	r := <-syncRead(t, ffmpeg, file, 14*time.Second)
	require.NoError(t, r.err)
	all := make([]time.Duration, 0, len(r.pairs))
	for _, p := range r.pairs {
		all = append(all, p.Offset())
	}
	slices.Sort(all)
	assert.LessOrEqual(t, all[len(all)-1]-all[0], 5*time.Millisecond, "the source's marks agree: %v", all)
	return all[len(all)/2]
}

// check requires that the case's marks were all found, and each as far apart
// as the source's, and logs the numbers.
func (c syncCase) check(t *testing.T) []avsync.Pair {
	t.Helper()
	r := <-c.run
	at := make([]string, 0, len(r.pairs))
	for _, p := range r.pairs {
		at = append(at, fmt.Sprintf("%+.1f ms at %.2f s", float64((p.Offset()-c.source).Microseconds())/1000, p.Flash.Seconds()))
	}
	if p := r.c.Pictures; len(p) > 0 {
		t.Logf("%s, %.2f s to %.2f s, against the source (bound %v): %s",
			c.name, p[0].At.Seconds(), p[len(p)-1].At.Seconds(), r.c.Bound(), strings.Join(at, ", "))
	}
	assert.NoError(t, r.err, "%s", c.name)
	assert.GreaterOrEqual(t, len(r.pairs), c.marks, "%s: the marks", c.name)
	for _, p := range r.pairs {
		assert.LessOrEqual(t, (p.Offset() - c.source).Abs(), r.c.Bound(), "%s: the mark at %v", c.name, p.Flash)
	}
	return r.pairs
}

// syncPeriod is one period of a live DASH presentation as it was fetched: the
// joined segments of the first representation of each kind.
type syncPeriod struct {
	start  time.Duration
	tracks map[string]*syncTrack // by contentType
}

// syncTrack is one track of a period.
type syncTrack struct {
	file       bytes.Buffer
	shift      time.Duration // from the media's time to the presentation's
	next       uint64        // the number after the last segment in file
	start, end time.Duration // of what file holds, on the presentation's timeline
}

// syncDASH reads d of the live presentation whose manifest is at u, as a DASH
// player does: each segment that the manifest lists, once, at the time that
// its period and its presentationTimeOffset give it, and no longer than its
// period. ffmpeg's own reader of a live manifest is not used: it asks for
// segments again that it has read (avsync.Args).
func syncDASH(t *testing.T, ffmpeg, u string, d time.Duration) <-chan syncResult {
	t.Helper()
	dir := t.TempDir()
	return syncGo(t, d, func(ctx context.Context) (avsync.Capture, error) {
		var periods []*syncPeriod
		byID := map[string]*syncPeriod{}
		for {
			if err := syncFetch(ctx, u, &periods, byID); err != nil {
				return avsync.Capture{}, err
			}
			if n := len(periods); n > 0 {
				from, to := periods[0].tracks["video"], periods[n-1].tracks["video"]
				if from != nil && to != nil && to.end-from.start >= d {
					break
				}
			}
			select {
			case <-ctx.Done():
				return avsync.Capture{}, ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
		var out avsync.Capture
		for i, p := range periods {
			video, audio := p.tracks["video"], p.tracks["audio"]
			if video == nil || audio == nil {
				return avsync.Capture{}, fmt.Errorf("period %d has not both tracks", i)
			}
			files := []string{filepath.Join(dir, fmt.Sprintf("v%d.mp4", i)), filepath.Join(dir, fmt.Sprintf("a%d.mp4", i))}
			for j, tr := range []*syncTrack{video, audio} {
				if err := os.WriteFile(files[j], tr.file.Bytes(), 0o600); err != nil {
					return avsync.Capture{}, e2ePathless(err)
				}
			}
			c, err := syncDecode(ctx, t, ffmpeg, avsync.SplitArgs(files[0], files[1]))
			if err != nil {
				return avsync.Capture{}, fmt.Errorf("period %d: %w", i, err)
			}
			end := time.Duration(math.MaxInt64)
			if i+1 < len(periods) {
				end = periods[i+1].start
			}
			out.Pictures = append(out.Pictures, syncPlaced(c.Pictures, video.shift, p.start, end)...)
			out.Blocks = append(out.Blocks, syncPlaced(c.Blocks, audio.shift, p.start, end)...)
		}
		return out, nil
	})
}

// syncPlaced is s moved by shift, without what is outside [start, end).
func syncPlaced(s []avsync.Sample, shift, start, end time.Duration) []avsync.Sample {
	out := make([]avsync.Sample, 0, len(s))
	for _, x := range s {
		if x.At += shift; x.At >= start && x.At < end {
			out = append(out, x)
		}
	}
	return out
}

// syncFetch reads the manifest at u and fetches the segments it lists that
// periods has not.
func syncFetch(ctx context.Context, u string, periods *[]*syncPeriod, byID map[string]*syncPeriod) error {
	b, err := syncGet(ctx, u)
	if err != nil {
		return err
	}
	doc, err := dash.Parse(b)
	if err != nil {
		return err
	}
	for _, pd := range doc.Periods {
		p := byID[pd.ID]
		if p == nil {
			p = &syncPeriod{start: time.Duration(pd.Start), tracks: map[string]*syncTrack{}}
			byID[pd.ID] = p
			*periods = append(*periods, p)
		}
		for _, as := range pd.AdaptationSets {
			tm := as.SegmentTemplate
			if tm == nil || tm.StartNumber == nil || tm.Timeline == nil || tm.Timescale == 0 {
				return fmt.Errorf("period %s has no numbered timeline", pd.ID)
			}
			first, segs := *tm.StartNumber, tm.Timeline.Resolve()
			at := func(ticks uint64) time.Duration {
				return time.Duration(float64(ticks) / float64(tm.Timescale) * float64(time.Second))
			}
			name := func(pattern string, number uint64) string {
				file := strings.NewReplacer("$RepresentationID$", as.Representations[0].ID, "$Number$", strconv.FormatUint(number, 10)).Replace(pattern)
				return sessResolve(u, file)
			}
			tr := p.tracks[as.ContentType]
			if tr == nil {
				if len(segs) == 0 {
					continue
				}
				tr = &syncTrack{shift: p.start - at(tm.PresentationTimeOffset), next: first}
				tr.start = tr.shift + at(segs[0].T)
				if b, err = syncGet(ctx, name(tm.Initialization, 0)); err != nil {
					return err
				}
				tr.file.Write(b)
				p.tracks[as.ContentType] = tr
			}
			if first > tr.next {
				return fmt.Errorf("period %s starts at segment %d, and %d was not read", pd.ID, first, tr.next)
			}
			for n := tr.next; n < first+uint64(len(segs)); n++ {
				if b, err = syncGet(ctx, name(tm.Media, n)); err != nil {
					return err
				}
				tr.file.Write(b)
				seg := segs[n-first]
				tr.next, tr.end = n+1, tr.shift+at(seg.T+seg.D)
			}
		}
	}
	return nil
}

// syncGet fetches a URL of the media listener.
func syncGet(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: %d", e2eScrub(u), resp.StatusCode)
	}
	return io.ReadAll(resp.Body)
}

// syncLive reads d of an output of a served name; "cmaf" is the fMP4 form of
// HLS.
func (m *dvrHarness) syncLive(t *testing.T, ffmpeg, served, out string, d time.Duration) <-chan syncResult {
	t.Helper()
	switch out {
	case "cmaf":
		return syncRead(t, ffmpeg, m.live(served)+"cmaf/master.m3u8", d)
	case string(stream.OutDASH):
		return syncDASH(t, ffmpeg, m.url(stream.OutDASH, served), d)
	default:
		return syncRead(t, ffmpeg, m.url(stream.Output(out), served), d)
	}
}

// syncServer starts a server with the transcoder and recordings, whose log a
// failed test prints without its API requests.
func syncServer(t *testing.T) *dvrHarness {
	t.Helper()
	m := dvrStart(t, dvrOpt{transcoder: testpeer.OSTranscoder(t)})
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		var said strings.Builder
		for line := range strings.Lines(m.logs.String()) {
			if !strings.Contains(line, `"msg":"api: request"`) {
				said.WriteString(line)
			}
		}
		t.Logf("the server's log: %s", srvLast(said.String(), 40))
	})
	return m
}

// TestAVSyncOutputs reads every output of streams whose source has marks, all
// at the same time, decodes what it reads, and requires each burst as far from
// its flash as in the source, within 45 ms or one picture.
func TestAVSyncOutputs(t *testing.T) {
	t.Parallel()
	start := time.Now()
	ffmpeg := testpeer.Require(t, "ffmpeg", "srt")
	// All but the short one hold whole periods, so a loop on a slow machine
	// cuts no mark.
	long, short := syncClip(t, ffmpeg, 60*time.Second, syncAVC), syncClip(t, ffmpeg, 8*time.Second, syncAVC)
	woven, hevc := syncClip(t, ffmpeg, 40*time.Second, syncWoven), syncClip(t, ffmpeg, 40*time.Second, syncHEVC)
	source, wovenSource, hevcSource := syncSource(t, ffmpeg, short), syncSource(t, ffmpeg, woven), syncSource(t, ffmpeg, hevc)
	t.Logf("the sources' own offsets: %v, interlaced %v, H.265 %v", source, wovenSource, hevcSource)
	m := syncServer(t)

	pass := allOutputsSpec("pass", syncInput(long))
	pass.DVR = &spec.DVR{RetentionHours: 1}
	m.createStream(t, pass)
	m.createStream(t, allOutputsSpec("loop", syncInput(short)))
	rung := func(label string, r spec.Rendition) spec.Rendition {
		r.Label, r.Height, r.Preset, r.BitrateKbps = label, 240, "ultrafast", 500
		return r
	}
	copied := allOutputsSpec("copied", syncInput(long))
	copied.Transcode = &spec.Transcode{
		Renditions: []spec.Rendition{rung("avc", spec.Rendition{}), rung("slow", spec.Rendition{Framerate: "10"})},
		Audio:      &spec.Audio{Copy: true},
	}
	m.createStream(t, copied)
	encoded := allOutputsSpec("encoded", syncInput(long))
	encoded.Transcode = &spec.Transcode{Renditions: []spec.Rendition{rung("avc", spec.Rendition{}), rung("hevc", spec.Rendition{Codec: "h265"})}}
	m.createStream(t, encoded)
	flat := allOutputsSpec("flat", syncInput(woven))
	flat.Transcode = &spec.Transcode{Renditions: []spec.Rendition{rung("avc", spec.Rendition{})}, Video: &spec.VideoOptions{Deinterlace: "auto"}}
	m.createStream(t, flat)
	// The server pulls its own H.265 over Enhanced RTMP.
	m.createStream(t, allOutputsSpec("hevc", syncInput(hevc)))
	m.listed(t, "hevc", 1)
	m.createStream(t, allOutputsSpec("pulled", m.url(stream.OutRTMP, "hevc")))
	for _, served := range []string{"pass", "loop", "copied_avc", "copied_slow", "encoded_avc", "encoded_hevc", "flat_avc", "hevc", "pulled"} {
		m.listed(t, served, 3)
	}

	const read = 14 * time.Second // two whole marks at least, wherever it starts
	var cases []syncCase
	rtsp := 0 // the RTSP readers so far
	live := func(served, out string, d time.Duration, marks int, source time.Duration) {
		cases = append(cases, syncCase{served + " " + out, marks, source, m.syncLive(t, ffmpeg, served, out, d)})
		if out != string(stream.OutRTSP) {
			return
		}
		// One after the other: the server closes a connection, unanswered,
		// while its address has 4 that do not play yet (rtsp.ServerConfig's
		// MaxPendingPerIP), and here are 5.
		rtsp++
		pollUntil(t, serverWait, func() bool {
			return m.metric(t, "openstreamer_output_sessions_started_total", "output", out) >= float64(rtsp)
		}, "%s rtsp plays", served)
	}
	for _, out := range []string{"hls", "cmaf", "dash", "httpts", "rtmp", "rtsp", "srt"} {
		live("pass", out, read, 2, source)
	}
	for _, out := range []string{"cmaf", "dash", "httpts", "rtsp"} {
		live("loop", out, 18*time.Second, 4, source)
	}
	for _, c := range [][2]string{
		{"copied_avc", "cmaf"},
		{"copied_avc", "rtsp"},
		{"copied_slow", "httpts"},
		{"copied_slow", "cmaf"},
		{"encoded_avc", "httpts"},
		{"encoded_avc", "rtsp"},
		{"encoded_hevc", "hls"},
		{"encoded_hevc", "dash"},
		{"encoded_hevc", "rtmp"},
		{"encoded_hevc", "rtsp"},
	} {
		live(c[0], c[1], read, 2, source)
	}
	for _, c := range [][2]string{{"hevc", "cmaf"}, {"hevc", "rtmp"}, {"pulled", "httpts"}, {"pulled", "cmaf"}} {
		live(c[0], c[1], read, 2, hevcSource)
	}
	live("flat_avc", "httpts", read, 2, wovenSource)
	live("flat_avc", "cmaf", read, 2, wovenSource)

	// A recording, played from a time in its middle while it goes on.
	in := m.recorded(t, "pass", 18*time.Second)
	q := fmt.Sprintf("from=%d&dur=12", in.Oldest.Time().Unix()+5)
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		cases = append(cases, syncCase{"recording " + f, 2, source, syncRead(t, ffmpeg, m.dvrURL("pass", f, q), 0)})
	}
	for _, c := range cases {
		c.check(t)
	}
	t.Logf("wall time %v", time.Since(start).Round(time.Second))
}

// TestAVSyncFailover reads the outputs of a stream, and of a ladder with
// encoded audio that copies it, while its first input stops, the second takes
// over and the first comes back: each is an epoch change, after which the
// marks are as far apart as before it.
func TestAVSyncFailover(t *testing.T) {
	t.Parallel()
	start := time.Now()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	clip := syncClip(t, ffmpeg, 60*time.Second, syncAVC)
	source := syncSource(t, ffmpeg, clip)
	data, err := os.ReadFile(clip)
	require.NoError(t, err)
	m := syncServer(t)

	port := freeUDPPort(t)
	cam := allOutputsSpec("cam", "udp://127.0.0.1:"+strconv.Itoa(port))
	cam.Inputs = append(cam.Inputs, spec.Input{URL: syncInput(clip)})
	// The file would open first and be the active input, so it joins later.
	both := cam.Inputs
	cam.Inputs = both[:1]
	m.createStream(t, cam)
	waitBound(t, port)
	sent := time.Now()
	stop := sendLoop(t, port, data)
	m.running(t, "cam")
	cam.Inputs = both
	putApplied(t, m.harness, cam, "live")
	coded := allOutputsSpec("coded", "copy://cam")
	coded.Transcode = &spec.Transcode{Renditions: []spec.Rendition{{Label: "avc", Height: 240, Preset: "ultrafast", BitrateKbps: 500}}}
	m.createStream(t, coded)
	m.listed(t, "cam", 2)
	m.listed(t, "coded_avc", 2)

	// The media of the whole scenario. The hole while no input delivers is on
	// a DASH presentation's timeline alone.
	const (
		read = 42 * time.Second
		hole = 6 * time.Second
	)
	reads := [][2]string{
		{"cam", "hls"},
		{"cam", "cmaf"},
		{"cam", "dash"},
		{"cam", "httpts"},
		{"cam", "rtmp"},
		{"cam", "rtsp"},
		{"coded_avc", "hls"},
		{"coded_avc", "dash"},
		{"coded_avc", "httpts"},
		{"coded_avc", "rtmp"},
		{"coded_avc", "rtsp"},
	}
	cases := make([]syncCase, 0, len(reads))
	for _, c := range reads {
		d := read
		if c[1] == string(stream.OutDASH) {
			d += hole
		}
		cases = append(cases, syncCase{c[0] + " " + c[1], 6, source, m.syncLive(t, ffmpeg, c[0], c[1], d)})
	}
	active := func(input int, d time.Duration) time.Time {
		pollUntil(t, d, func() bool {
			st := m.status(t, "cam")
			return st.State == "running" && st.ActiveInput == input
		}, "input %d is active", input)
		return time.Now()
	}
	// Each input is left at a time of its own with no mark near.
	const period = 5 * time.Second
	played := time.Since(sent) + 7*time.Second - syncClear
	sleepUntil(sent.Add(played - played%period + period + syncClear))
	stop()
	over := active(1, 10*time.Second)
	// The first input takes over 10 s and up to a keyframe after it is back.
	sleepUntil(over.Add(period + syncClear))
	sendLoop(t, port, data)
	back := active(0, failbackHold+failbackGOP+failbackSlack)
	t.Logf("input 1 took over at %v, and input 0 again at %v", over.Sub(start).Round(time.Millisecond), back.Sub(start).Round(time.Millisecond))
	for _, c := range cases {
		select {
		case <-c.run:
			require.Fail(t, "the read ended before the fail-back", c.name)
		default:
		}
	}
	for _, c := range cases {
		// The marks of one input are a period apart, and those around a switch
		// are not: the read holds both switches, with marks on each side.
		switches := 0
		pairs := c.check(t)
		for i := 1; i < len(pairs); i++ {
			if (pairs[i].Flash - pairs[i-1].Flash - period).Abs() > avsync.MarkLength {
				switches++
			}
		}
		assert.Equal(t, 2, switches, "%s: the switches between marks", c.name)
	}
	t.Logf("wall time %v", time.Since(start).Round(time.Second))
}
