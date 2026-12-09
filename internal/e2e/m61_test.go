package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/api"
	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/internal/media"
	"github.com/ntt0601zcoder/open-streamer/internal/mux/fmp4/fmp4test"
	"github.com/ntt0601zcoder/open-streamer/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/internal/vod"
)

// The M6.1 scenarios prove the VOD library's done criterion (R-V1) on the
// whole server: every container plays through HLS and DASH across passes,
// every escape is refused, a local file form is refused with the mounts
// named, the API manages the files, live edits behave as R-V11 rules, and a
// VOD path with a space and UTF-8 survives both PUTs as written. A file of
// a scenario is in the fixtures mount or in a directory of the scratch
// mount (scratchDir); TestVODLiveEdits alone mounts its own directory.

const (
	// vodWindow is the media TestVODContainers reads per format: more
	// than two 6 s passes, so that every capture crosses two epoch changes.
	vodWindow = 14 * time.Second
	// ffmpegWindow is the media TestVODFFmpeg reads per format.
	ffmpegWindow = 8 * time.Second
	// vodSeam bounds the wall from the presentation end of an epoch to the
	// first frame of the next: one frame at 25 fps.
	vodSeam = 40 * time.Millisecond
	// vodPass is one pass of a fixture, 6 s, with the margin a pass's
	// open, the reader's place in it and a loaded machine take: what
	// "within one pass" waits for. It is a deadline, never a sleep.
	vodPass = 12 * time.Second
	// vodPeer is the deadline of one ffmpeg run.
	vodPeer = 30 * time.Second
)

// vodRow is one stream of TestVODContainers or TestVODFFmpeg.
type vodRow struct {
	name string     // the stream's name
	in   spec.Input // its only input
	// width and channels are the video's width and the audio's channel
	// count of every epoch.
	width, channels int
}

// vodError is the error document of an API answer.
func vodError(t *testing.T, r apiResp) (code, message string, errs []string) {
	t.Helper()
	var body struct {
		Error struct {
			Code    string   `json:"code"`
			Message string   `json:"message"`
			Errors  []string `json:"errors"`
		} `json:"error"`
	}
	require.NoError(t, json.Unmarshal(r.body, &body), "%d %s", r.code, e2eShow(r.body))
	return body.Error.Code, body.Error.Message, body.Error.Errors
}

// vodSpec is a stream reading in, with the given outputs.
func vodSpec(name string, in spec.Input, out spec.Outputs) spec.Stream {
	return spec.Stream{Name: name, Inputs: []spec.Input{in}, Outputs: &out}
}

// putFile is PUT /api/v1/vod/<mount>/files/<rel> with body as the raw
// octet stream, and the header pairs hdr.
func (m *harness) putFile(t *testing.T, mount, rel string, body []byte, hdr ...string) apiResp {
	t.Helper()
	return m.do(t, http.MethodPut, "/api/v1/vod/"+mount+"/files/"+rel, body,
		append([]string{"Content-Type", "application/octet-stream"}, hdr...)...)
}

// vodListing is GET /api/v1/vod/scratch/files?dir=<dir>, which must answer
// 200.
func (m *harness) vodListing(t *testing.T, dir string) api.VODListing {
	t.Helper()
	code, body := m.get(t, "/api/v1/vod/scratch/files?dir="+url.QueryEscape(dir))
	require.Equal(t, http.StatusOK, code, "the listing of %s: %s", dir, e2eShow(body))
	var ls api.VODListing
	require.NoError(t, json.Unmarshal(body, &ls), "%s", e2eShow(body))
	return ls
}

// vodMounts is GET /api/v1/vod, which must answer 200.
func (m *harness) vodMounts(t *testing.T) []api.VODMount {
	t.Helper()
	code, body := m.get(t, "/api/v1/vod")
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var res struct {
		Mounts []api.VODMount `json:"mounts"`
	}
	require.NoError(t, json.Unmarshal(body, &res), "%s", e2eShow(body))
	return res.Mounts
}

// vodEntry is the entry name of a listing, which must hold it.
func vodEntry(t *testing.T, ls api.VODListing, name string) api.VODEntry {
	t.Helper()
	for _, e := range ls.Entries {
		if e.Name == name {
			return e
		}
	}
	require.Failf(t, "not listed", "%s in %s: %+v", name, ls.Dir, ls.Entries)
	return api.VODEntry{}
}

// vodNames are the names of a listing's entries, in its order.
func vodNames(ls api.VODListing) []string {
	out := make([]string, 0, len(ls.Entries))
	for _, e := range ls.Entries {
		out = append(out, e.Name)
	}
	return out
}

// fxCopy writes the file src to dst, its directory made, through a hidden
// temporary file and a rename, so that a reader sees no partial file.
func fxCopy(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(dst), 0o755))
	tmp := filepath.Join(filepath.Dir(dst), "."+filepath.Base(dst)+".part")
	require.NoError(t, os.WriteFile(tmp, b, 0o644))
	require.NoError(t, os.Rename(tmp, dst))
}

// fxFixture is the path of a fixture.
func fxFixture(name string) string {
	return filepath.Join(e2eFixtures(), name)
}

// passKinds reads one pass of the VOD input in as a stream's reader
// does, through the harness's mounts, and counts its frames per kind.
func passKinds(t *testing.T, in spec.Input) map[media.Kind]int {
	t.Helper()
	mounts, errs := vod.New(srvMounts())
	require.Empty(t, errs)
	env := ingest.Env{VOD: func() vod.Mounts { return mounts }}
	r, err := ingest.OpenInput(context.Background(), ingest.Input{URL: in.URL, Program: in.Program, PIDs: in.PIDs}, env)
	require.NoError(t, err, in.URL)
	defer func() { require.NoError(t, r.Close()) }()
	counts := map[media.Kind]int{}
	for {
		f, err := r.Read()
		if errors.Is(err, ingest.ErrDiscontinuity) {
			return counts
		}
		require.NoError(t, err, in.URL)
		counts[f.Kind()]++
	}
}

// vodEpoch is the frames a tap recorded in one epoch, and the epoch's
// anchor.
type vodEpoch struct {
	anchor media.Anchor
	frames []media.Frame
}

// kinds counts the epoch's frames per kind.
func (e vodEpoch) kinds() map[media.Kind]int {
	out := map[media.Kind]int{}
	for _, f := range e.frames {
		out[f.Kind()]++
	}
	return out
}

// presentationEnd is the epoch's presentation end in stream time: over its
// tracks, the largest PTS plus the track's frame duration (its most common
// DTS step).
func (e vodEpoch) presentationEnd() int64 {
	byTrack := map[int][]media.Frame{}
	for _, f := range e.frames {
		byTrack[f.Track] = append(byTrack[f.Track], f)
	}
	var end int64
	for _, frames := range byTrack {
		steps := map[int64]int{}
		var maxPTS int64
		for i, f := range frames {
			maxPTS = max(maxPTS, f.PTS)
			if i > 0 && f.DTS > frames[i-1].DTS {
				steps[f.DTS-frames[i-1].DTS]++
			}
		}
		var dur int64
		for s, n := range steps {
			if n > steps[dur] || (n == steps[dur] && s < dur) {
				dur = s
			}
		}
		end = max(end, maxPTS+dur)
	}
	return end
}

// firstDTS is the smallest DTS of the epoch.
func (e vodEpoch) firstDTS() int64 {
	first := e.frames[0].DTS
	for _, f := range e.frames {
		first = min(first, f.DTS)
	}
	return first
}

// wall is the wall at which the epoch presents stream time ts.
func (e vodEpoch) wall(ts int64) time.Time {
	return e.anchor.Wall.Add(media.ToDuration(ts - e.anchor.Start))
}

// vodEpochs are a tap's recorded epochs in the order they came, which must
// be lossless, anchored and never interleaved.
func vodEpochs(t *testing.T, name string, r *hubRecorder) []vodEpoch {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	require.Zero(t, r.lost, "%s: the tap lost frames", name)
	require.Empty(t, r.missing, "%s: epochs without an anchor", name)
	var out []vodEpoch
	var last uint32
	for _, s := range r.steps {
		if e := s.f.Epoch; len(out) == 0 || e != last {
			require.Greater(t, e, last, "%s: epoch %d after epoch %d", name, e, last)
			require.Len(t, s.anchors, 1, "%s: epoch %d's anchor", name, e)
			out = append(out, vodEpoch{anchor: s.anchors[0]})
			last = e
		}
		out[len(out)-1].frames = append(out[len(out)-1].frames, s.f)
	}
	return out
}

// streamTime is the largest DTS a tap has recorded so far.
func streamTime(r *hubRecorder) int64 {
	var hi int64
	for _, f := range srvFrames(r) {
		hi = max(hi, f.DTS)
	}
	return hi
}

// vodMedia is the video width and the audio channels of the last frames a
// tap recorded, 0 when it has none of a kind.
func vodMedia(r *hubRecorder) (width, channels int) {
	frames := srvFrames(r)
	for i := len(frames) - 1; i >= 0 && (width == 0 || channels == 0); i-- {
		f := frames[i]
		switch f.Kind() {
		case media.KindVideo:
			if width == 0 {
				width = f.Config.Width
			}
		case media.KindAudio:
			if channels == 0 {
				channels = f.Config.Channels
			}
		default:
		}
	}
	return width, channels
}

// assertLoop is the rule of a looped VOD input on its tap: every epoch
// but the first and the last holds one whole pass (one epoch change per
// pass, no more), and there are at least two; the first frame of every
// epoch after the first is presented within vodSeam of the previous
// epoch's presentation end; each track keeps one Config pointer over every
// epoch; and every epoch has the row's width and channel count.
func assertLoop(t *testing.T, row vodRow, eps []vodEpoch, pass map[media.Kind]int) {
	t.Helper()
	require.GreaterOrEqual(t, len(eps), 4, "%s: the tap holds two whole passes", row.name)
	var counts []map[media.Kind]int
	for i, e := range eps {
		k := e.kinds()
		counts = append(counts, k)
		if i == 0 || i == len(eps)-1 {
			continue
		}
		assert.Equal(t, pass[media.KindVideo], k[media.KindVideo], "%s: epoch %d's video frames are one pass's", row.name, e.anchor.Epoch)
		// The Clock drops the audio that precedes an epoch's first video
		// keyframe; an epoch holds at most one pass's audio.
		assert.LessOrEqual(t, k[media.KindAudio], pass[media.KindAudio], "%s: epoch %d's audio frames", row.name, e.anchor.Epoch)
		assert.Equal(t, counts[1], k, "%s: epoch %d holds what epoch %d holds", row.name, e.anchor.Epoch, eps[1].anchor.Epoch)
	}
	for i := 1; i < len(eps); i++ {
		prev, cur := eps[i-1], eps[i]
		gap := cur.wall(cur.firstDTS()).Sub(prev.wall(prev.presentationEnd()))
		assert.LessOrEqual(t, gap.Abs(), vodSeam, "%s: epoch %d's first frame against epoch %d's presentation end",
			row.name, cur.anchor.Epoch, prev.anchor.Epoch)
		if i == 1 || i == len(eps)-1 {
			t.Logf("%s: seam %d→%d %v", row.name, prev.anchor.Epoch, cur.anchor.Epoch, gap)
		}
	}
	configs := map[int]*media.TrackConfig{}
	for i, e := range eps {
		width, channels := 0, 0
		for _, f := range e.frames {
			if c, ok := configs[f.Track]; !ok {
				configs[f.Track] = f.Config
			} else if c != f.Config {
				assert.Failf(t, "a new Config", "%s: track %d of epoch %d", row.name, f.Track, e.anchor.Epoch)
				configs[f.Track] = f.Config
			}
			switch f.Kind() {
			case media.KindVideo:
				width = f.Config.Width
			case media.KindAudio:
				channels = f.Config.Channels
			default:
			}
		}
		// The last epoch may hold only its first frames.
		if last := i == len(eps)-1; !last || width != 0 {
			assert.Equal(t, row.width, width, "%s: epoch %d's width", row.name, e.anchor.Epoch)
		}
		if last := i == len(eps)-1; !last || channels != 0 {
			assert.Equal(t, row.channels, channels, "%s: epoch %d's channels", row.name, e.anchor.Epoch)
		}
	}
	assert.Len(t, configs, 2, "%s: tracks", row.name)
	t.Logf("%s: %d epochs, per inner epoch %v, a pass %v", row.name, len(eps), counts[1], pass)
}

// vodRead is one segmented read of a row.
type vodRead struct {
	row    string
	format string
	ch     <-chan srvSeg
}

// vodReadAll reads every format of every row for d of media at once, and
// requires each capture to hold video and audio, no violation and, when
// minEpochs > 0, at least that many epochs.
func vodReadAll(t *testing.T, m *harness, rows []vodRow, formats []string, d time.Duration, minEpochs int) {
	t.Helper()
	reads := make([]vodRead, 0, len(rows)*len(formats))
	for _, row := range rows {
		for _, f := range formats {
			reads = append(reads, vodRead{row.name, f, m.readSegmented(f, row.name, d)})
		}
	}
	for _, r := range reads {
		select {
		case s := <-r.ch:
			what := r.row + " " + r.format
			n := avEpochs(t, what, s.c, s.err)
			if minEpochs > 0 {
				assert.GreaterOrEqual(t, n, minEpochs, "%s: capture epochs", what)
			}
			t.Logf("%s: %d frames, %d epochs", what, len(s.c.Frames), n)
		case <-time.After(runLimit + time.Minute):
			require.Fail(t, "a reader did not return", "%s %s", r.row, r.format)
		}
	}
}

// TestVODContainers runs one stream per container on one server, each a
// VOD input of the fixtures mount with HLS and DASH: TS, MP4 with moov last
// and first, MOV, M4V, H.265 in MOV and MP4, a fragmented MP4, and a
// two-program TS read by program and by PIDs. For each, conform reads HLS
// TS, HLS fMP4 and DASH over 14 s of media (more than two 6 s passes)
// without a violation; the tap holds one epoch per pass, each epoch's first
// frame within 40 ms of the previous epoch's presentation end, the same
// Config pointer per track over the epochs; and the stream time advances
// with the wall, ±1 s.
func TestVODContainers(t *testing.T) {
	rows := []vodRow{
		{"ts", spec.Input{URL: "fixtures://h264_aac.ts"}, 320, 2},
		{"mp4", spec.Input{URL: "fixtures://h264_aac.mp4"}, 320, 2},
		{"faststart", spec.Input{URL: "fixtures://h264_aac_faststart.mp4"}, 320, 2},
		{"mov", spec.Input{URL: "fixtures://h264_aac.mov"}, 320, 2},
		{"m4v", spec.Input{URL: "fixtures://h264_aac.m4v"}, 320, 2},
		{"h265-mov", spec.Input{URL: "fixtures://h265_aac.mov"}, 320, 6},
		{"h265-mp4", spec.Input{URL: "fixtures://h265_aac.mp4"}, 320, 6},
		{"frag", spec.Input{URL: "fixtures://h264_aac_frag.mp4"}, 320, 2},
		// A .ts VOD file with program and pids: each pass opens the
		// file again with the same selection (Task 7's review, minor 6).
		{"program", spec.Input{URL: "fixtures://mpts_2prog.ts", Program: 202}, 640, 1},
		{"pids", spec.Input{URL: "fixtures://mpts_2prog.ts", PIDs: []int{0x100, 0x101}}, 320, 2},
	}
	m := serverWithStreams(t, "")
	taps := map[string]*hubRecorder{}
	for _, row := range rows {
		code, applied := m.put(t, vodSpec(row.name, row.in, spec.Outputs{HLS: true, DASH: true}))
		require.Equal(t, http.StatusCreated, code, row.name)
		require.Equal(t, "created", applied, row.name)
		taps[row.name] = m.tap(t, row.name)
	}
	for _, row := range rows {
		m.running(t, row.name)
	}
	start := time.Now()
	from := map[string]int64{}
	for name, r := range taps {
		from[name] = streamTime(r)
	}
	for _, row := range rows {
		m.listed(t, row.name, 3)
	}
	vodReadAll(t, m, rows, []string{pathHLSTS, pathHLSFMP4, pathDASH}, vodWindow, 3)
	// Two whole passes on every tap.
	for _, row := range rows {
		pollUntil(t, vodPass, func() bool { return len(srvEpochs(taps[row.name])) >= 4 }, "%s: four epochs", row.name)
	}
	wall := time.Since(start)
	for _, row := range rows {
		advanced := media.ToDuration(streamTime(taps[row.name]) - from[row.name])
		assert.InDelta(t, wall.Seconds(), advanced.Seconds(), 1, "%s: stream time %v over %v of wall", row.name, advanced, wall)
		t.Logf("%s: stream time %v over %v of wall", row.name, advanced.Round(time.Millisecond), wall.Round(time.Millisecond))
	}
	// The taps end with the server.
	m.stop()
	for _, row := range rows {
		assertLoop(t, row, vodEpochs(t, row.name, taps[row.name]), passKinds(t, row.in))
	}
}

// vodRemux has ffmpeg copy the fixture src into dst, under its own deadline
// and killed with its process group.
func vodRemux(t *testing.T, ffmpeg testpeer.Peer, src, dst string, extra ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), vodPeer)
	defer cancel()
	args := append([]string{
		"-nostdin", "-v", "error", "-y", "-i", src,
		"-c", "copy", "-threads", "1", "-fflags", "+bitexact", "-flags:v", "+bitexact", "-flags:a", "+bitexact",
	}, extra...)
	args = append(args, dst)
	started := time.Now()
	out, err := ffmpeg.Command(ctx, t, testpeer.Run{Dirs: []string{filepath.Dir(src), filepath.Dir(dst)}}, args...).CombinedOutput()
	require.NoError(t, ctx.Err(), "ffmpeg ran into its deadline: %s", e2eShow(out))
	require.NoError(t, err, "ffmpeg %v: %s", e2eShow(args), e2eShow(out))
	t.Logf("%s → %s in %v", filepath.Base(src), filepath.Base(dst), time.Since(started).Round(time.Millisecond))
}

// TestVODFFmpeg (the Peers' live row): ffmpeg (8 on the host, 6.1 in make
// test-ci-peers, apt's on arm64) remuxes h264_aac.ts into the scratch mount
// as .mp4 (moov last and +faststart), .mov and .m4v, and h265_aac51.ts as
// .mov with hvc1. Each file holds its TS source's frames (fmp4test.MatchTS),
// plays as a VOD input, and conform reads its HLS fMP4 and DASH over 8 s
// without a violation.
func TestVODFFmpeg(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Host(testpeer.Require(t, "ffmpeg"))
	ctx, cancel := context.WithTimeout(context.Background(), vodPeer)
	version, err := ffmpeg.Command(ctx, t, testpeer.Run{}, "-hide_banner", "-version").Output()
	cancel()
	require.NoError(t, err, "ffmpeg -version")
	line, _, _ := strings.Cut(string(version), "\n")
	t.Logf("%s", e2eShow(line))
	dir := scratchDir(t)
	files := []struct {
		row   vodRow
		src   string
		base  string
		extra []string
	}{
		{vodRow{name: "mp4", width: 320, channels: 2}, "h264_aac.ts", "a.mp4", nil},
		{vodRow{name: "faststart", width: 320, channels: 2}, "h264_aac.ts", "a_faststart.mp4", []string{"-movflags", "+faststart"}},
		{vodRow{name: "mov", width: 320, channels: 2}, "h264_aac.ts", "a.mov", nil},
		{vodRow{name: "m4v", width: 320, channels: 2}, "h264_aac.ts", "a.m4v", nil},
		{vodRow{name: "h265-mov", width: 320, channels: 6}, "h265_aac51.ts", "b.mov", []string{"-tag:v", "hvc1"}},
	}
	rows := make([]vodRow, 0, len(files))
	for _, f := range files {
		dst := filepath.Join(dir, f.base)
		vodRemux(t, ffmpeg, fxFixture(f.src), dst, f.extra...)
		t.Run("match/"+f.base, func(t *testing.T) { fmp4test.MatchTS(t, dst, fxFixture(f.src)) })
		row := f.row
		row.in = spec.Input{URL: scratchInput(dir, f.base)}
		rows = append(rows, row)
	}

	m := serverWithStreams(t, "")
	taps := map[string]*hubRecorder{}
	for _, row := range rows {
		code, _ := m.put(t, vodSpec(row.name, row.in, spec.Outputs{HLS: true, DASH: true}))
		require.Equal(t, http.StatusCreated, code, row.name)
		taps[row.name] = m.tap(t, row.name)
	}
	for _, row := range rows {
		m.running(t, row.name)
		m.listed(t, row.name, 3)
	}
	vodReadAll(t, m, rows, []string{pathHLSFMP4, pathDASH}, ffmpegWindow, 2)
	for _, row := range rows {
		width, channels := vodMedia(taps[row.name])
		assert.Equal(t, row.width, width, "%s: width", row.name)
		assert.Equal(t, row.channels, channels, "%s: channels", row.name)
	}
}

// TestVODEscapes: every input of Review Focus 1 that leaves its mount is
// refused by a stream's PUT (422, with its reason); the escaping API paths
// (encoded) are 404 on GET, PUT and DELETE; in a scratch directory, a
// symlink to a file outside, a symlinked directory outside, a symlink that
// points out through "..", a Windows drive and a FIFO are not listed, are
// 404, and an input naming one fails its open ("no such file", "not a
// regular file" for the FIFO, within 2 s). No answer, status or last_error
// holds the scratch directory's path or the outside one's. A lone %2F is
// a "/" inside the mount, and a literal ".." the mux's 307 to the cleaned
// path inside it (F17).
func TestVODEscapes(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	dir := scratchDir(t)
	base := filepath.Base(dir)
	outside := t.TempDir()
	mp4 := fixtureBytes(t, "h264_aac.mp4")
	require.NoError(t, os.WriteFile(filepath.Join(dir, "in.mp4"), mp4, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "x.mp4"), mp4, 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(outside, "d"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(outside, "d", "a.mp4"), mp4, 0o644))
	require.NoError(t, os.Symlink(filepath.Join(outside, "x.mp4"), filepath.Join(dir, "link.mp4")))
	require.NoError(t, os.Symlink(filepath.Join(outside, "d"), filepath.Join(dir, "linkdir")))
	up, err := filepath.Rel(dir, filepath.Join(outside, "x.mp4"))
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(up, ".."+string(filepath.Separator)), up)
	require.NoError(t, os.Symlink(up, filepath.Join(dir, "up.mp4")))
	fifo := vodMkfifo(t, filepath.Join(dir, "fifo.ts"))

	var answers []string // every body, header and status text, for the path check
	keep := func(r apiResp) apiResp {
		answers = append(answers, string(r.body), fmt.Sprint(r.header))
		return r
	}

	// The inputs: each refused by its path rule.
	const (
		dot     = "a segment starts with ."
		control = "the path holds a control or invisible formatting character"
	)
	for _, row := range []struct{ url, reason string }{
		{"scratch://../x.ts", dot},
		{"scratch://" + base + "/../../x.ts", dot},
		{"scratch://./x.ts", dot},
		{"scratch://" + base + "/./in.mp4", dot},
		{"scratch:///etc/x.ts", "the path starts with /: write it from the mount's root"},
		{"scratch://" + base + "//in.mp4", "the path has an empty segment"},
		{`scratch://a\..\x.ts`, `the path holds "\"`},
		{"scratch://a%2F..%2Fx.ts", `the path holds "%"`},
		{"scratch://%2e%2e/x.ts", `the path holds "%"`},
		{"scratch://a%5Cx.ts", `the path holds "%"`},
		{"scratch://u:pw@host/x.ts", `the path holds "@"`},
		{"scratch://a\x00.ts", control},
		{"scratch://a\u0085.ts", control},
		{"scratch://a\u202e.ts", control},
		{"scratch://" + strings.Repeat("a", 253) + ".ts", "a segment is longer than 255 bytes"},
	} {
		body, err := json.Marshal(vodSpec("esc", spec.Input{URL: row.url}, spec.Outputs{HLS: true}))
		require.NoError(t, err)
		r := keep(m.do(t, http.MethodPut, "/api/v1/streams/esc", body, "Content-Type", "application/json"))
		require.Equal(t, http.StatusUnprocessableEntity, r.code, "%q: %s", e2eShow(row.url), e2eShow(r.body))
		code, _, errs := vodError(t, r)
		assert.Equal(t, "invalid_spec", code, "%q", e2eShow(row.url))
		if assert.Len(t, errs, 1, "%q", e2eShow(row.url)) {
			// The text ends "<url>: <reason>"; a URL that net/url cannot read
			// is "<invalid url>" there, and the ':' after it stays.
			assert.True(t, strings.HasPrefix(errs[0], `stream "esc": check: inputs[0]: ingest: parse `), "%q: %s", e2eShow(row.url), errs[0])
			assert.True(t, strings.HasSuffix(errs[0], ": "+row.reason), "%q: %s", e2eShow(row.url), errs[0])
		}
		assert.NotContains(t, string(r.body), "pw", "%q: the password stays hidden", e2eShow(row.url))
	}
	code, _ := m.get(t, "/api/v1/streams/esc")
	require.Equal(t, http.StatusNotFound, code, "no stream was created")

	// The API paths, encoded: the mux decodes them, the path check refuses.
	for _, row := range []struct{ path, reason string }{
		{"a%2F..%2Fb.mp4", dot},
		{base + "%2F..%2F..%2Fx.mp4", dot},
		{"%2e%2e/x.ts", dot},
		{base + "/%2e%2e/%2e%2e/x.ts", dot},
		{"a%5Cb.mp4", `the path holds "\"`},
		{"%2Fetc%2Fx.ts", "the path starts with /: write it from the mount's root"},
		{"a%00.mp4", control},
	} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			var r apiResp
			if method == http.MethodPut {
				r = keep(m.putFile(t, "scratch", row.path, mp4))
			} else {
				r = keep(m.do(t, method, "/api/v1/vod/scratch/files/"+row.path, nil))
			}
			require.Equal(t, http.StatusNotFound, r.code, "%s %s: %s", method, row.path, e2eShow(r.body))
			code, msg, _ := vodError(t, r)
			assert.Equal(t, "not_found", code, "%s %s", method, row.path)
			assert.Equal(t, "no VOD file can have this path: "+row.reason, msg, "%s %s", method, row.path)
		}
	}
	_, err = os.Stat(filepath.Join(filepath.Dir(e2eScratch()), "x.mp4"))
	require.ErrorIs(t, err, os.ErrNotExist, "no PUT wrote outside the mount")
	for _, q := range []string{"..%2Fx", base + "%2F..%2F..", "%2Fetc"} {
		r := keep(m.do(t, http.MethodGet, "/api/v1/vod/scratch/files?dir="+q, nil))
		require.Equal(t, http.StatusNotFound, r.code, "dir=%s: %s", q, e2eShow(r.body))
	}

	// A lone %2F is a "/" inside the mount; a literal ".." is the mux's
	// redirect to the cleaned path, inside the mount.
	r := keep(m.do(t, http.MethodGet, "/api/v1/vod/scratch/files/"+base+"%2Fin.mp4", nil))
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	assert.Equal(t, mp4, r.body)
	noFollow := &http.Client{Timeout: time.Minute, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	r = keep(doRequestWith(t, noFollow, http.MethodGet, "http://"+m.addrs.API+"/api/v1/vod/scratch/files/"+base+"/x/../in.mp4",
		viewerUser, viewerPW, nil))
	require.Equal(t, http.StatusTemporaryRedirect, r.code, "%s", e2eShow(r.body))
	assert.Equal(t, "/api/v1/vod/scratch/files/"+base+"/in.mp4", r.header.Get("Location"))

	// The symlinks out, the drive and the FIFO: not listed, 404, and an
	// input on each fails its open.
	ls := m.vodListing(t, base)
	assert.Equal(t, []string{"in.mp4"}, vodNames(ls), "only the file inside is listed")
	answers = append(answers, fmt.Sprint(ls))
	for _, row := range []struct{ name, rel, reason string }{
		{"esc-link", base + "/link.mp4", "no such file"},
		{"esc-dir", base + "/linkdir/a.mp4", "no such file"},
		{"esc-up", base + "/up.mp4", "no such file"},
		{"esc-drive", "C:/x.ts", "no such file"},
		{"esc-fifo", base + "/" + filepath.Base(fifo), "not a regular file"},
	} {
		r := keep(m.do(t, http.MethodGet, "/api/v1/vod/scratch/files/"+row.rel, nil))
		require.Equal(t, http.StatusNotFound, r.code, "GET %s: %s", row.rel, e2eShow(r.body))
		_, msg, _ := vodError(t, r)
		assert.Equal(t, "no such VOD file", msg, "GET %s", row.rel)

		code, applied := m.put(t, vodSpec(row.name, spec.Input{URL: "scratch://" + row.rel}, spec.Outputs{HLS: true}))
		require.Equal(t, http.StatusCreated, code, row.name)
		require.Equal(t, "created", applied, row.name)
		limit := serverWait
		if row.name == "esc-fifo" {
			// A FIFO never blocks the open: 2 s from the moment the stream
			// started (its first generation, whose pipeline opens the
			// input), not from the PUT, which a loaded machine may follow
			// late. (Its state stays "starting": no input was ever active.)
			pollUntil(t, serverWait, func() bool { return m.status(t, row.name).Generation >= 1 },
				"%s starts", row.name)
			limit = 2 * time.Second
		}
		var st stream.Status
		pollUntil(t, limit, func() bool {
			st = m.status(t, row.name)
			return strings.Contains(st.LastError, ": "+row.reason)
		}, "%s fails its open with %q", row.name, row.reason)
		assert.True(t, strings.HasPrefix(st.LastError, "input 0: pipeline: open: ingest: vod: "), st.LastError)
		assert.NotEqual(t, "running", st.State, row.name)
		answers = append(answers, st.LastError, fmt.Sprint(st))
		t.Logf("%s: %s", row.name, st.LastError)
	}

	for _, a := range answers {
		require.NotContains(t, a, e2eScratch(), "an answer holds the scratch directory's path")
		require.NotContains(t, a, outside, "an answer holds the outside directory's path")
	}
}

// TestVODRefusal: a bare path and a file:// URL, as a stream's PUT, are 422
// invalid_spec whose text names the mounts, or says that there is none on a
// server without a vod section; in the config file at start, such a stream
// stays stopped with that text in load_errors.
func TestVODRefusal(t *testing.T) {
	t.Parallel()
	refusal := func(u string) string {
		return "ingest: parse " + u + ": a file is read through a VOD mount: write <vod_name>://<path in the VOD>"
	}
	streams := "streams:\n" +
		"  - name: bare\n    inputs:\n      - url: \"/srv/a.ts\"\n    outputs: {hls: true}\n" +
		"  - name: fileurl\n    inputs:\n      - url: \"file:///srv/a.ts\"\n    outputs: {hls: true}\n"
	for _, tc := range []struct {
		name, text, tail string
	}{
		{"mounts", serverConfig(streams, ""), "; the VOD mounts are: fixtures, scratch"},
		{"no vod section", replaceOnce(t, serverConfig(streams, ""), srvVOD(), ""), "; no VOD mount is configured (add one under vod: in the config)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "openstreamer.yaml")
			require.NoError(t, os.WriteFile(path, []byte(tc.text), 0o600))
			m := startServer(t, path)

			// At start: stopped, with the reason in load_errors.
			assert.Equal(t, []string{
				`stream "bare": check: inputs[0]: ` + refusal("/srv/a.ts") + tc.tail,
				`stream "fileurl": check: inputs[0]: ` + refusal("file:///srv/a.ts") + tc.tail,
			}, m.configStatus(t).LoadErrors)
			for _, name := range []string{"bare", "fileurl"} {
				assert.Equal(t, "stopped", m.status(t, name).State, name)
			}

			// A stream's PUT.
			for _, u := range []string{"/srv/a.ts", "file:///srv/a.ts"} {
				body, err := json.Marshal(vodSpec("cam", spec.Input{URL: u}, spec.Outputs{HLS: true}))
				require.NoError(t, err)
				r := m.do(t, http.MethodPut, "/api/v1/streams/cam", body, "Content-Type", "application/json")
				require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s: %s", u, e2eShow(r.body))
				code, _, errs := vodError(t, r)
				assert.Equal(t, "invalid_spec", code, u)
				if assert.Len(t, errs, 1, u) {
					assert.True(t, strings.HasSuffix(errs[0], refusal(u)+tc.tail), "%s: %s", u, errs[0])
				}
			}
		})
	}
}

// TestVODLibrary: the VOD API's routes on the scratch mount, as the editor
// and as the viewer: an upload into new directories, the listings, ranges
// and conditional GETs, the upload conditions, the path, content and
// conflict refusals, the roles, and a delete refused while a stream reads
// the file and done once it is gone.
func TestVODLibrary(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	viewer := m.as(viewerUser, viewerPW)
	unique := "lib-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(filepath.Join(e2eScratch(), unique))) })
	data := fixtureBytes(t, "h264_aac.mp4")
	rel := unique + "/a/b.mp4"
	input := "scratch://" + rel

	r := m.putFile(t, "scratch", rel, data)
	require.Equal(t, http.StatusCreated, r.code, "%s", e2eShow(r.body))
	var ent api.VODEntry
	require.NoError(t, json.Unmarshal(r.body, &ent))
	assert.Equal(t, "b.mp4", ent.Name)
	assert.Equal(t, rel, ent.Path)
	assert.Equal(t, input, ent.Input)
	assert.Equal(t, int64(len(data)), ent.Size)
	assert.Equal(t, []string{}, ent.UsedBy)
	tag := r.header.Get("ETag")
	require.NotEmpty(t, tag)
	assert.Equal(t, tag, ent.ETag)
	assert.DirExists(t, filepath.Join(e2eScratch(), unique, "a"), "the directories are created")
	stored, err := os.ReadFile(filepath.Join(e2eScratch(), unique, "a", "b.mp4"))
	require.NoError(t, err)
	assert.Equal(t, data, stored)

	// The listings, as the viewer.
	assert.Equal(t, []api.VODMount{
		{Name: "fixtures", Available: true, UsedBy: []string{}},
		{Name: "scratch", Available: true, UsedBy: []string{}},
	}, viewer.vodMounts(t))
	ls := viewer.vodListing(t, unique)
	assert.Equal(t, "scratch", ls.Mount)
	assert.Equal(t, unique, ls.Dir)
	require.Len(t, ls.Entries, 1)
	d := ls.Entries[0]
	assert.Equal(t, "a", d.Name)
	assert.True(t, d.Dir)
	assert.Equal(t, unique+"/a", d.Path)
	assert.Zero(t, d.Size)
	assert.Empty(t, d.ETag)
	assert.Empty(t, d.Input)
	assert.Equal(t, []string{}, d.UsedBy)
	f := vodEntry(t, viewer.vodListing(t, unique+"/a"), "b.mp4")
	assert.Equal(t, input, f.Input)
	assert.Equal(t, tag, f.ETag)
	assert.Equal(t, int64(len(data)), f.Size)
	assert.False(t, f.Dir)

	// Raw reads: a range, and a conditional GET.
	r = viewer.do(t, http.MethodGet, "/api/v1/vod/scratch/files/"+rel, nil, "Range", "bytes=100-199")
	require.Equal(t, http.StatusPartialContent, r.code, "%s", e2eShow(r.body))
	assert.Equal(t, data[100:200], r.body)
	assert.Equal(t, "bytes 100-199/"+strconv.Itoa(len(data)), r.header.Get("Content-Range"))
	assert.Equal(t, "video/mp4", r.header.Get("Content-Type"))
	r = viewer.do(t, http.MethodGet, "/api/v1/vod/scratch/files/"+rel, nil, "If-None-Match", tag)
	assert.Equal(t, http.StatusNotModified, r.code)
	assert.Empty(t, r.body)

	// The upload conditions.
	r = m.putFile(t, "scratch", rel, data, "If-None-Match", "*")
	require.Equal(t, http.StatusPreconditionFailed, r.code, "%s", e2eShow(r.body))
	code, _, _ := vodError(t, r)
	assert.Equal(t, "precondition_failed", code)
	r = m.putFile(t, "scratch", rel, data, "If-Match", tag)
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	tag2 := r.header.Get("ETag")
	assert.NotEmpty(t, tag2)
	assert.NotEqual(t, tag, tag2, "a replacement has a new ETag")
	r = m.putFile(t, "scratch", rel, data, "If-Match", tag)
	require.Equal(t, http.StatusPreconditionFailed, r.code, "the old version: %s", e2eShow(r.body))

	// The refusals: a path, the content, the conflicts.
	r = m.putFile(t, "scratch", unique+"/a/c.mkv", data)
	require.Equal(t, http.StatusNotFound, r.code, "%s", e2eShow(r.body))
	code, msg, _ := vodError(t, r)
	assert.Equal(t, "not_found", code)
	assert.Equal(t, "no VOD file can have this path: the file type must be .mp4, .m4v, .mov or .ts", msg)
	r = m.putFile(t, "scratch", unique+"/a/bad.mp4", []byte("these bytes are no MP4 file at all"))
	require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	code, _, _ = vodError(t, r)
	assert.Equal(t, "invalid_vod_file", code)
	assert.NoFileExists(t, filepath.Join(e2eScratch(), unique, "a", "bad.mp4"))
	// "a" has no file type, so a PUT onto it is refused by its path first:
	// the directory conflicts are a file under b.mp4, and a PUT onto a
	// directory whose name has a file type.
	r = m.putFile(t, "scratch", unique+"/a", data)
	require.Equal(t, http.StatusNotFound, r.code, "%s", e2eShow(r.body))
	r = m.putFile(t, "scratch", rel+"/c.mp4", data)
	require.Equal(t, http.StatusConflict, r.code, "%s", e2eShow(r.body))
	code, msg, _ = vodError(t, r)
	assert.Equal(t, "conflict", code)
	assert.Equal(t, "a parent of the path is a file", msg)
	r = m.putFile(t, "scratch", unique+"/d.mp4/e.mp4", data)
	require.Equal(t, http.StatusCreated, r.code, "%s", e2eShow(r.body))
	r = m.putFile(t, "scratch", unique+"/d.mp4", data)
	require.Equal(t, http.StatusConflict, r.code, "%s", e2eShow(r.body))
	code, msg, _ = vodError(t, r)
	assert.Equal(t, "conflict", code)
	assert.Equal(t, "the path is a directory", msg)

	// The roles: a viewer reads, never writes.
	r = viewer.putFile(t, "scratch", rel, data)
	assert.Equal(t, http.StatusForbidden, r.code, "%s", e2eShow(r.body))
	r = viewer.do(t, http.MethodDelete, "/api/v1/vod/scratch/files/"+rel, nil)
	assert.Equal(t, http.StatusForbidden, r.code, "%s", e2eShow(r.body))
	assert.FileExists(t, filepath.Join(e2eScratch(), unique, "a", "b.mp4"))

	// In use: the delete is refused, naming the stream.
	code2, _ := m.put(t, vodSpec("cam", spec.Input{URL: input}, spec.Outputs{HLS: true}))
	require.Equal(t, http.StatusCreated, code2)
	m.running(t, "cam")
	assert.Equal(t, []string{"cam"}, vodEntry(t, m.vodListing(t, unique+"/a"), "b.mp4").UsedBy)
	assert.Equal(t, []api.VODMount{
		{Name: "fixtures", Available: true, UsedBy: []string{}},
		{Name: "scratch", Available: true, UsedBy: []string{"cam"}},
	}, m.vodMounts(t))
	r = m.do(t, http.MethodDelete, "/api/v1/vod/scratch/files/"+rel, nil)
	require.Equal(t, http.StatusConflict, r.code, "%s", e2eShow(r.body))
	code, _, errs := vodError(t, r)
	assert.Equal(t, "vod_file_in_use", code)
	assert.Equal(t, []string{"cam"}, errs)
	assert.FileExists(t, filepath.Join(e2eScratch(), unique, "a", "b.mp4"))

	// The stream gone: deleted, and no longer listed.
	m.del(t, "cam")
	r = m.do(t, http.MethodDelete, "/api/v1/vod/scratch/files/"+rel, nil)
	require.Equal(t, http.StatusNoContent, r.code, "%s", e2eShow(r.body))
	assert.NoFileExists(t, filepath.Join(e2eScratch(), unique, "a", "b.mp4"))
	assert.Equal(t, []string{}, vodNames(m.vodListing(t, unique+"/a")))
	r = viewer.do(t, http.MethodGet, "/api/v1/vod/scratch/files/"+rel, nil)
	assert.Equal(t, http.StatusNotFound, r.code)
}

// whenWidth waits, within d, until the last video frame of a tap is w
// wide.
func whenWidth(t *testing.T, r *hubRecorder, w int, d time.Duration, what string) {
	t.Helper()
	start := time.Now()
	pollUntil(t, d, func() bool {
		width, _ := vodMedia(r)
		return width == w
	}, "%s: %d wide", what, w)
	t.Logf("%s: %d wide after %v", what, w, time.Since(start).Round(time.Millisecond))
}

// vodHLS requires a new reader of cam's HLS-TS playlist to get video and
// audio without a violation over 4 s.
func vodHLS(t *testing.T, m *harness, step string) {
	t.Helper()
	select {
	case s := <-m.readSegmented(pathHLSTS, "cam", 4*time.Second):
		avEpochs(t, "cam's HLS "+step, s.c, s.err)
	case <-time.After(runLimit + time.Minute):
		require.Fail(t, "the reader did not return", step)
	}
}

// TestVODLiveEdits walks R-V11's table on a running stream: cam reads
// live://a.ts, a directory mounted as "live" (h264_aac.ts), with HLS, and
// other reads fixtures://h264_aac.ts. The mount removed is refused while
// cam names it and accepted with cam's input in the same text; its path
// moved to a directory whose a.ts is h264_aac_640.ts is "unchanged" and
// takes effect at the next pass; a.ts removed by hand fails the next pass
// with "no such file" and recovers by itself when it is back; a.ts replaced
// through the API is read at the next pass. other keeps its reader
// throughout, and each step's HLS passes conform.
func TestVODLiveEdits(t *testing.T) {
	t.Parallel()
	dir1, dir2 := scratchDir(t), scratchDir(t)
	fxCopy(t, fxFixture("h264_aac.ts"), filepath.Join(dir1, "a.ts"))
	fxCopy(t, fxFixture("h264_aac_640.ts"), filepath.Join(dir2, "a.ts"))
	m := serverWithStreams(t, "")
	res := m.mount(t, "live", dir1)
	assert.Equal(t, []stream.Outcome{}, res.Streams, "no stream yet")
	for _, sp := range []spec.Stream{
		vodSpec("cam", spec.Input{URL: "live://a.ts"}, spec.Outputs{HLS: true}),
		vodSpec("other", spec.Input{URL: fixtureSource(t)}, spec.Outputs{HLS: true}),
	} {
		code, _ := m.put(t, sp)
		require.Equal(t, http.StatusCreated, code, sp.Name)
	}
	camTap, otherTap := m.tap(t, "cam"), m.tap(t, "other")
	m.running(t, "cam")
	other := m.running(t, "other")
	m.listed(t, "cam", 2)
	width, _ := vodMedia(camTap)
	assert.Equal(t, 320, width)

	// The mount removed while cam names it: refused, naming cam and the
	// mounts; nothing is applied.
	entry := "  - name: live\n    path: " + strconv.Quote(dir1) + "\n"
	text, etag := m.configText(t)
	r := m.putConfigRaw(t, replaceOnce(t, text, entry, ""), etag)
	require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	code, _, errs := vodError(t, r)
	assert.Equal(t, "invalid_spec", code)
	assert.Equal(t, []string{`stream "cam": check: inputs[0]: ingest: vod: live://a.ts: no VOD mount is named "live"; ` +
		"the VOD mounts are: fixtures, scratch"}, errs)
	assert.NotContains(t, string(r.body), dir1)

	// Renamed, with cam's input in the same text: cam reopens live.
	text = replaceOnce(t, text, entry, "  - name: film\n    path: "+strconv.Quote(dir1)+"\n")
	text = replaceOnce(t, text, "live://a.ts", "film://a.ts")
	status, applied := m.putConfig(t, text, etag)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, []stream.Outcome{{Name: "cam", Applied: "live"}, {Name: "other", Applied: "unchanged"}}, applied.Streams)
	m.running(t, "cam")
	vodHLS(t, m, "after the rename")

	// The mount's path moved: unchanged for both, and the next pass of cam
	// reads the other directory's a.ts.
	res = m.mount(t, "film", dir2)
	assert.Equal(t, []stream.Outcome{{Name: "cam", Applied: "unchanged"}, {Name: "other", Applied: "unchanged"}}, res.Streams)
	whenWidth(t, camTap, 640, vodPass, "cam after the path moved")
	vodHLS(t, m, "after the path moved")

	// a.ts removed by hand: the next pass fails, last_error says why, and
	// it recovers by itself once the file is back.
	require.NoError(t, os.Remove(filepath.Join(dir2, "a.ts")))
	var st stream.Status
	pollUntil(t, vodPass, func() bool {
		st = m.status(t, "cam")
		return strings.Contains(st.LastError, "ingest: vod: film://a.ts: no such file")
	}, "cam's next pass fails")
	assert.Regexp(t, "^input 0: pipeline: (read|open): ingest: vod: film://a.ts: no such file$", st.LastError)
	assert.NotContains(t, st.LastError, dir2)
	t.Logf("cam: %s (%s)", st.LastError, st.State)
	before := len(videoFrames(srvFrames(camTap)))
	fxCopy(t, fxFixture("h264_aac_640.ts"), filepath.Join(dir2, "a.ts"))
	back := time.Now()
	pollUntil(t, 15*time.Second, func() bool {
		return len(videoFrames(srvFrames(camTap))) > before+25 && m.status(t, "cam").State == "running"
	}, "cam plays again with no edit")
	t.Logf("cam plays again %v after the file is back", time.Since(back).Round(time.Millisecond))
	vodHLS(t, m, "after the file came back")

	// a.ts replaced through the API by h264_aac.ts: the next pass is 320
	// wide.
	r = m.putFile(t, "film", "a.ts", fixtureBytes(t, "h264_aac.ts"))
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	var ent api.VODEntry
	require.NoError(t, json.Unmarshal(r.body, &ent))
	assert.Equal(t, []string{"cam"}, ent.UsedBy)
	whenWidth(t, camTap, 320, vodPass, "cam after the API replaced the file")
	vodHLS(t, m, "after the API replaced the file")

	// other kept its reader: the same generation, and every epoch but its
	// first and its last is one whole pass.
	now := m.status(t, "other")
	assert.Equal(t, other.Generation, now.Generation, "other's generation")
	assert.Equal(t, other.Restarts, now.Restarts, "other's restarts")
	assert.Equal(t, other.Rebuilds, now.Rebuilds, "other's rebuilds")
	m.stop()
	pass := passKinds(t, spec.Input{URL: fixtureSource(t)})
	eps := vodEpochs(t, "other", otherTap)
	require.GreaterOrEqual(t, len(eps), 3)
	for _, e := range eps[1 : len(eps)-1] {
		assert.Equal(t, pass[media.KindVideo], e.kinds()[media.KindVideo], "other: epoch %d is one whole pass", e.anchor.Epoch)
	}
	t.Logf("other: %d epochs", len(eps))
}

// TestVODRoundTrip: a stream on "scratch://Phim Hay <unique>/tập 1.mp4" (a
// space in the first segment, Vietnamese letters) is shown as written by
// the stream's GET, the config's GET, the status, the listing's input and
// last_error and the log once the file is gone, and written back unchanged
// by both PUTs. No answer holds the scratch directory's path. The second
// case, "scratch://Tập <unique>/tập 1.mp4", has letters outside ASCII
// before the first space, inside the token a log line's scrub judges: it
// keeps them as written (final review, finding 3).
func TestVODRoundTrip(t *testing.T) {
	t.Parallel()
	for _, prefix := range []string{"Phim Hay ", "Tập "} {
		t.Run(strings.TrimSpace(prefix), func(t *testing.T) {
			t.Parallel()
			roundTrip(t, prefix)
		})
	}
}

// roundTrip is TestVODRoundTrip on a scratch directory whose name
// starts with prefix.
func roundTrip(t *testing.T, prefix string) {
	dir, err := os.MkdirTemp(e2eScratch(), prefix)
	require.NoError(t, err)
	t.Cleanup(func() { assert.NoError(t, os.RemoveAll(dir)) })
	fxCopy(t, fxFixture("h264_aac.mp4"), filepath.Join(dir, "tập 1.mp4"))
	in := "scratch://" + filepath.Base(dir) + "/tập 1.mp4"
	require.Contains(t, in, " ")

	m := serverWithStreams(t, "")
	code, _ := m.put(t, vodSpec("rt", spec.Input{URL: in}, spec.Outputs{HLS: true}))
	require.Equal(t, http.StatusCreated, code)
	m.running(t, "rt")
	var answers []string

	// The stream's GET, and its PUT back.
	r := m.do(t, http.MethodGet, "/api/v1/streams/rt", nil)
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	answers = append(answers, string(r.body))
	var got spec.Stream
	require.NoError(t, json.Unmarshal(r.body, &got))
	require.Len(t, got.Inputs, 1)
	assert.Equal(t, in, got.Inputs[0].URL)
	tag := r.header.Get("ETag")
	require.NotEmpty(t, tag)
	r = m.do(t, http.MethodPut, "/api/v1/streams/rt", r.body, "Content-Type", "application/json", "If-Match", tag)
	require.Equal(t, http.StatusOK, r.code, "%s", e2eShow(r.body))
	assert.Contains(t, string(r.body), `"applied":"unchanged"`)
	assert.Equal(t, tag, r.header.Get("ETag"))

	// The config's GET, and its PUT back. (Its text is the editor's and
	// holds the mounts' paths, R-V12.)
	text, etag := m.configText(t)
	assert.Contains(t, text, in)
	code, res := m.putConfig(t, text, etag)
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, []stream.Outcome{{Name: "rt", Applied: "unchanged"}}, res.Streams)
	assert.Contains(t, m.fileText(t), in)

	// The status and the listing.
	st := m.status(t, "rt")
	assert.Equal(t, []string{in}, st.Inputs)
	ls := m.vodListing(t, filepath.Base(dir))
	e := vodEntry(t, ls, "tập 1.mp4")
	assert.Equal(t, in, e.Input)
	assert.Equal(t, []string{"rt"}, e.UsedBy)
	answers = append(answers, fmt.Sprint(st), fmt.Sprint(ls))

	// The file removed: last_error shows the input as written, and so does
	// the log.
	require.NoError(t, os.Remove(filepath.Join(dir, "tập 1.mp4")))
	pollUntil(t, vodPass, func() bool {
		st = m.status(t, "rt")
		return strings.Contains(st.LastError, "no such file")
	}, "rt's next pass fails")
	// "read" when the next pass of the open reader failed, "open" when a
	// retry did.
	assert.Regexp(t, "^input 0: pipeline: (read|open): ingest: vod: "+regexp.QuoteMeta(in)+": no such file$", st.LastError)
	answers = append(answers, st.LastError)
	logged := false
	for line := range strings.SplitSeq(m.logs.String(), "\n") {
		logged = logged || strings.Contains(line, in) && strings.Contains(line, "no such file")
	}
	assert.True(t, logged, "a log line shows the input as written with the failure")

	for _, a := range answers {
		require.NotContains(t, a, e2eScratch(), "an answer holds the scratch directory's path")
	}
}
