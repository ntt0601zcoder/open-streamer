package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/dvr"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/token"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// The DVR scenarios prove R-DV1's exit criterion against the whole server (the
// server harness): a stream with dvr.retention_hours records its live CMAF
// output under dvr.dir and plays it back at /dvr/<stream>/ over HLS and DASH,
// rolling, delayed and as closed ranges, across a failover, a ladder, a
// rebuild, a restart and a SIGKILL; every such playback passes conform, and the
// API route reports the recorded ranges and the gaps between them exactly (the
// user's scope change: a gap is {start, end}, with no reason).
//
// Each test starts its own server whose dvr.dir is a directory of its own
// t.TempDir(), beside the harness's VOD mounts; its stream s reads the
// fixture through the fixtures mount (a VOD input: looped, paced, one hub
// epoch per 6 s pass, so every playlist has a discontinuity per pass). A
// range that crosses a session (a rebuild, a restart, a stop and start, a
// kill) is read with conform's TimeResets and has exactly one time reset;
// every other read is plain. Nothing sleeps and then asserts: every wait
// polls the route, a playlist or the clock with a deadline.

const (
	// dvrName is every scenario's stream.
	dvrName = "s"
	// dvrWait bounds every wait for the recording to reach a state.
	dvrWait = 40 * time.Second
	// dvrRead bounds each request of a conform read.
	dvrRead = 15 * time.Second
	// dvrSpan is the media a conform read of a rolling playlist captures.
	dvrSpan = 6 * time.Second
	// dvrSeg is the packager's target, one segment.
	dvrSeg = 2 * time.Second
	// dvrBound is the tolerance of a range's or a gap's bounds against the
	// entries a playlist lists there: they differ by the audio's lead over
	// the video (observed within 20 ms).
	dvrBound = 300 * time.Millisecond
	// dvrPeer is the deadline of every peer run.
	dvrPeer = 30 * time.Second
	// dvrHookSecret signs the webhooks of the scenarios that have them.
	dvrHookSecret = "m62-hook-secret-0123456789"
)

// dvrOpt is what a scenario's server has beside serverConfig's.
type dvrOpt struct {
	transcoder string   // the transcoder binary; "" for none
	sessions   []string // the sessions section's lines (sessSection)
	hooks      string   // a webhooks section (hookHooks)
	tuning     dvr.Tuning
	now        func() time.Time // the library's clock; nil for the wall clock
}

// dvrHarness is a running server with a dvr section.
type dvrHarness struct {
	*harness
	dir string         // dvr.dir
	opt server.Options // what it was started with, for restart
	// asEditor reads the route as the editor rather than the viewer (a
	// server process of TestDVRKill has the editor alone).
	asEditor bool
}

// dvrStart starts a server from serverConfig with o applied and a dvr section
// whose dir is new under t.TempDir().
func dvrStart(t *testing.T, o dvrOpt) *dvrHarness {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "dvr")
	text := serverConfig("", o.transcoder) + sessSection(o.sessions) + o.hooks +
		"\n# The recordings.\ndvr:\n  dir: " + strconv.Quote(dir) + "\n"
	path := filepath.Join(root, "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(text), 0o600))
	opt := server.Options{DVRTuning: o.tuning, DVRNow: o.now}
	return &dvrHarness{harness: startServerWith(t, path, opt), dir: dir, opt: opt}
}

// restart stops the server and starts another on the same config file and
// dvr.dir.
func (m *dvrHarness) restart(t *testing.T) {
	t.Helper()
	m.stop()
	m.harness = startServerWith(t, m.path, m.opt)
}

// dvrCam is stream s: the fixture, HLS and DASH on, recorded for 24 h.
func dvrCam(t *testing.T) spec.Stream {
	t.Helper()
	return spec.Stream{
		Name:    dvrName,
		Inputs:  []spec.Input{{URL: fixtureSource(t)}},
		Outputs: &spec.Outputs{HLS: true, DASH: true},
		DVR:     &spec.DVR{RetentionHours: 24},
	}
}

// doc is GET /api/v1/streams/<name>/dvr as the viewer.
func (m *dvrHarness) doc(t *testing.T, name string) api.DVRInfo {
	t.Helper()
	reader := m.as(viewerUser, viewerPW)
	if m.asEditor {
		reader = m.harness
	}
	code, body := reader.get(t, "/api/v1/streams/"+name+"/dvr")
	require.Equal(t, http.StatusOK, code, "%s", e2eShow(body))
	var in api.DVRInfo
	require.NoError(t, json.Unmarshal(body, &in), "%s", e2eShow(body))
	return in
}

// waitDoc polls the route until ok holds and returns that document.
func (m *dvrHarness) waitDoc(t *testing.T, name, what string, ok func(api.DVRInfo) bool) api.DVRInfo {
	t.Helper()
	deadline := time.Now().Add(dvrWait)
	for {
		in := m.doc(t, name)
		if ok(in) {
			return in
		}
		if time.Now().After(deadline) {
			require.Failf(t, "not reached in "+dvrWait.String(), "%s: %s; the last document: %s", name, what, dvrShow(in))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// dvrShow is a document's timeline, for a failure message.
func dvrShow(in api.DVRInfo) string {
	b, _ := json.Marshal(struct {
		Recording, Attached bool
		Oldest, Newest      *api.Millis
		Ranges              []api.DVRRange
		Gaps                []api.DVRGap
		Segments            uint64
		Dropped             api.DVRDropped
		LastError           string
	}{in.Recording, in.Attached, in.Oldest, in.Newest, in.Ranges, in.Gaps, in.Segments, in.Dropped, in.LastError})
	return string(b)
}

// dvrSpanned is how much the document's timeline spans.
func dvrSpanned(in api.DVRInfo) time.Duration {
	if in.Oldest == nil {
		return 0
	}
	return in.Newest.Time().Sub(in.Oldest.Time())
}

// recorded waits until name records and its timeline spans at least d.
func (m *dvrHarness) recorded(t *testing.T, name string, d time.Duration) api.DVRInfo {
	t.Helper()
	return m.waitDoc(t, name, "records "+d.String(), func(in api.DVRInfo) bool {
		return in.Recording && dvrSpanned(in) >= d
	})
}

// newestPast waits until name's newest recorded time is at or after at.
func (m *dvrHarness) newestPast(t *testing.T, name string, at time.Time) api.DVRInfo {
	t.Helper()
	return m.waitDoc(t, name, "records past "+at.Format(time.RFC3339Nano), func(in api.DVRInfo) bool {
		return in.Newest != nil && !in.Newest.Time().Before(at)
	})
}

// dvrURL is the URL of a file under /dvr/<name>/ with the query q.
func (m *dvrHarness) dvrURL(name, file, q string) string {
	u := "http://" + m.addrs.HTTP + "/dvr/" + name + "/" + file
	if q != "" {
		u += "?" + q
	}
	return u
}

// dvrCover is the query of the shortest resolved-style range over [a, b]:
// from a's whole second, dur up to b's next whole second.
func dvrCover(a, b time.Time) string {
	from := a.Unix()
	dur := int64(math.Ceil(b.Sub(time.Unix(from, 0)).Seconds()))
	return fmt.Sprintf("from=%d&dur=%d", from, max(dur, 1))
}

// noRedirect hands a redirect back.
var noRedirect = &http.Client{
	Timeout:       time.Minute,
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

// raw fetches a media URL without following a redirect.
func (m *dvrHarness) raw(t *testing.T, u string) apiResp {
	t.Helper()
	return doRequestWith(t, noRedirect, http.MethodGet, u, "", "", nil)
}

// body fetches a media URL, following a redirect, which must answer 200.
func (m *dvrHarness) body(t *testing.T, u string) []byte {
	t.Helper()
	r := m.mediaGet(t, u)
	require.Equal(t, http.StatusOK, r.code, "%s: %s", e2eScrub(u), e2eShow(r.body))
	return r.body
}

// dvrConform reads u (a playlist or an MPD) with conform: Once when once,
// else dvrSpan of media. DASH reads judge timeShiftBufferDepth; resets
// reads allow time resets and must have exactly one, the others none.
// There must be no violation and frames of both kinds.
func dvrConform(t *testing.T, u string, once, resets, aligned bool) conform.Capture {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), runLimit)
	defer cancel()
	opt := conform.ReadOptions{Once: once, Timeout: dvrRead, TimeResets: resets, AlignedSequences: aligned, TimeshiftDepth: true}
	if !once {
		opt.Duration = dvrSpan
	}
	var (
		c   conform.Capture
		err error
	)
	if strings.Contains(u, ".mpd") {
		c, err = conform.ReadDASH(ctx, u, opt)
	} else {
		c, err = conform.ReadHLS(ctx, u, opt)
	}
	// u may hold a play token (TestDVRProtected): only its scrubbed form
	// is printed.
	shown := e2eScrub(u)
	require.NoError(t, e2eScrubErr(err), shown)
	for _, v := range c.Violations {
		assert.Fail(t, "a conform violation", "%s: %s", shown, e2eScrub(fmt.Sprint(v)))
	}
	v, _ := byKind(c.Frames, media.KindVideo)
	a, _ := byKind(c.Frames, media.KindAudio)
	require.NotEmpty(t, v, "%s: video frames", shown)
	require.NotEmpty(t, a, "%s: audio frames", shown)
	want := 0
	if resets {
		want = 1
	}
	assert.Equal(t, want, c.TimeResets, "%s: time resets", shown)
	t.Logf("%s: %d frames, %d epochs, %d time resets, %d gap entries", shown, len(c.Frames), dvrEpochs(c.Frames), c.TimeResets, c.HLSGaps)
	return c
}

// dvrEpochs is the number of distinct epochs of frames.
func dvrEpochs(frames []media.Frame) int {
	seen := map[uint32]bool{}
	for _, f := range frames {
		seen[f.Epoch] = true
	}
	return len(seen)
}

// dvrEntry is one entry of a media playlist, its tags as printed.
type dvrEntry struct {
	msn     uint64
	uri     string
	extinf  string // the EXTINF line
	pdtText string // the EXT-X-PROGRAM-DATE-TIME line, "" when none
	disc    bool
	gap     bool
	dur     time.Duration
	start   time.Time // the entry's wall start: its date-time, or the end of the entry before
}

// end is the entry's wall end.
func (e dvrEntry) end() time.Time { return e.start.Add(e.dur) }

// dvrEntries parses a media playlist into its entries. Every entry that
// opens a discontinuity carries a program date-time (R-DV12), and so does
// the first.
func dvrEntries(t *testing.T, body []byte) (hls.MediaPlaylist, []dvrEntry) {
	t.Helper()
	p, err := hls.ParseMedia(body)
	require.NoError(t, err, "%s", e2eShow(body))
	var (
		out []dvrEntry
		cur dvrEntry
	)
	sc := bufio.NewScanner(strings.NewReader(string(body)))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		switch {
		case line == "":
		case strings.HasPrefix(line, "#EXTINF:"):
			cur.extinf = line
		case strings.HasPrefix(line, "#EXT-X-PROGRAM-DATE-TIME:"):
			cur.pdtText = line
		case line == "#EXT-X-DISCONTINUITY":
			cur.disc = true
		case line == "#EXT-X-GAP":
			cur.gap = true
		case strings.HasPrefix(line, "#"):
		default:
			cur.uri = line
			out = append(out, cur)
			cur = dvrEntry{}
		}
	}
	require.Len(t, out, len(p.Segments), "%s", e2eShow(body))
	for i := range out {
		s := p.Segments[i]
		e := &out[i]
		e.msn, e.dur = p.MediaSequence+uint64(i), s.Duration
		switch {
		case !s.ProgramDateTime.IsZero():
			e.start = s.ProgramDateTime
		case i > 0:
			e.start = out[i-1].end()
		}
		if i == 0 || e.disc {
			assert.NotEmpty(t, e.pdtText, "entry %d (%s) opens the playlist or a discontinuity and carries a date-time", i, e.uri)
		}
	}
	return p, out
}

// dvrJumps returns the indexes of the entries that start more than 1 s of
// wall after the entry before ends: the holes a playlist spans.
func dvrJumps(es []dvrEntry) []int {
	var out []int
	for i := 1; i < len(es); i++ {
		if es[i].start.Sub(es[i-1].end()) > time.Second {
			out = append(out, i)
		}
	}
	return out
}

// dvrDiscs counts the entries that open a discontinuity.
func dvrDiscs(es []dvrEntry) int {
	n := 0
	for _, e := range es {
		if e.disc {
			n++
		}
	}
	return n
}

// dvrPeriods counts an MPD's Periods.
func dvrPeriods(t *testing.T, body []byte) int {
	t.Helper()
	mpd, err := dash.Parse(body)
	require.NoError(t, err, "%s", e2eShow(body))
	return len(mpd.Periods)
}

// v0 fetches the media playlist v0 of name with the query q, following a
// 302, and returns its entries.
func (m *dvrHarness) v0(t *testing.T, name, q string) (hls.MediaPlaylist, []dvrEntry) {
	t.Helper()
	return dvrEntries(t, m.body(t, m.dvrURL(name, "v0.m3u8", q)))
}

// checkTimeline requires the document's timeline to be consistent and
// exact. Consistent: oldest and newest are the first range's start and the
// last range's end, and each gap, over 1 s, lies between two consecutive
// ranges. Exact: the rolling playlist over the whole recording
// (v0.m3u8?window=7200, asked for nothing the document says) split at its
// holes (over 1 s of wall between two entries) has one run per range, and
// each run's first entry starts and last entry ends within dvrBound of its
// range's bounds (the newest range's end only when nothing is recording:
// it moves).
func (m *dvrHarness) checkTimeline(t *testing.T, in api.DVRInfo) {
	t.Helper()
	require.NotEmpty(t, in.Ranges, "%s", dvrShow(in))
	require.Len(t, in.Gaps, len(in.Ranges)-1, "%s", dvrShow(in))
	require.NotNil(t, in.Oldest)
	assert.Equal(t, in.Ranges[0].From.Time(), in.Oldest.Time(), "oldest")
	assert.Equal(t, in.Ranges[len(in.Ranges)-1].To.Time(), in.Newest.Time(), "newest")
	for i, g := range in.Gaps {
		assert.Equal(t, in.Ranges[i].To.Time(), g.Start.Time(), "gap %d starts where range %d ends", i, i)
		assert.Equal(t, in.Ranges[i+1].From.Time(), g.End.Time(), "gap %d ends where range %d starts", i, i+1)
		assert.Greater(t, g.End.Time().Sub(g.Start.Time()), time.Second, "gap %d is over 1 s", i)
	}
	_, es := m.v0(t, dvrName, "window=7200")
	require.NotEmpty(t, es)
	cuts := append(append([]int{0}, dvrJumps(es)...), len(es))
	runs := len(cuts) - 1
	require.Len(t, in.Ranges, runs, "one range per run of the rolling playlist; %s", dvrShow(in))
	for i, r := range in.Ranges {
		first, last := es[cuts[i]], es[cuts[i+1]-1]
		from, to := r.From.Time(), r.To.Time()
		t.Logf("range %d [%s, %s]: its run lists %d entries [%s, %s]", i, srvStamp(from), srvStamp(to),
			cuts[i+1]-cuts[i], srvStamp(first.start), srvStamp(last.end()))
		assert.WithinDuration(t, from, first.start, dvrBound, "range %d starts at its run's first entry", i)
		if i < len(in.Ranges)-1 || !in.Recording {
			assert.WithinDuration(t, to, last.end(), dvrBound, "range %d ends at its run's last entry", i)
		}
	}
}

// dvrReader reads a session URL (HTTP-TS) until cancelled, counting bytes.
type dvrReader struct {
	cancel context.CancelFunc
	bytes  atomic.Int64
	done   chan struct{}
	err    error
}

// dvrReading starts reading u.
func dvrReading(t *testing.T, u string) *dvrReader {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	r := &dvrReader{cancel: cancel, done: make(chan struct{})}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	require.NoError(t, err)
	go func() {
		defer close(r.done)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			r.err = err
			return
		}
		defer func() { _ = res.Body.Close() }()
		buf := make([]byte, 64<<10)
		for {
			n, err := res.Body.Read(buf)
			r.bytes.Add(int64(n))
			if err != nil {
				r.err = err
				return
			}
		}
	}()
	t.Cleanup(r.stop)
	return r
}

// ended reports whether the read has ended.
func (r *dvrReader) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// stop ends the read and waits for it.
func (r *dvrReader) stop() {
	r.cancel()
	<-r.done
}

// dvrFail is a FailWrites switch: while on, every write to a chunk fails
// with ENOSPC, as on a full disk.
type dvrFail struct{ on atomic.Bool }

// tuning returns t with the switch as its FailWrites.
func (f *dvrFail) tuning(t dvr.Tuning) dvr.Tuning {
	t.FailWrites = func() error {
		if f.on.Load() {
			return syscall.ENOSPC
		}
		return nil
	}
	return t
}

// dvrFiles returns the names of the files of a recording's directory with
// the extension ext, sorted.
func dvrFiles(t *testing.T, dir, ext string) []string {
	t.Helper()
	des, err := os.ReadDir(dir)
	require.NoError(t, err)
	var out []string
	for _, de := range des {
		if strings.HasSuffix(de.Name(), ext) {
			out = append(out, de.Name())
		}
	}
	slices.Sort(out)
	return out
}

// partRE is a part URI: the track and the part number.
var partRE = regexp.MustCompile(`^(\d+)-(\d+)\.m4s$`)

// dvrPart parses a part URI (its query dropped).
func dvrPart(t *testing.T, uri string) (track int, n uint64) {
	t.Helper()
	u, err := url.Parse(uri)
	require.NoError(t, err)
	m := partRE.FindStringSubmatch(u.Path)
	require.NotNil(t, m, "a part URI: %s", uri)
	tr, err := strconv.Atoi(m[1])
	require.NoError(t, err)
	n, err = strconv.ParseUint(m[2], 10, 64)
	require.NoError(t, err)
	return tr, n
}

// dvrRefs returns the absolute URLs of the files a playlist or an MPD at u
// lists (body): an M3U8's URIs but its gap entries, and an MPD's inits and
// every segment its timelines name.
func dvrRefs(t *testing.T, u string, body []byte) []string {
	t.Helper()
	base, err := url.Parse(u)
	require.NoError(t, err)
	var out []string
	add := func(ref string) {
		r, err := base.Parse(ref)
		require.NoError(t, err)
		out = append(out, r.String())
	}
	if !strings.Contains(base.Path, ".mpd") {
		for _, ref := range uris(body) {
			if !strings.Contains(ref, "gap-") {
				add(ref) // a gap entry is never fetched
			}
		}
		return out
	}
	mpd, err := dash.Parse(body)
	require.NoError(t, err)
	for _, p := range mpd.Periods {
		for _, as := range p.AdaptationSets {
			for _, rep := range as.Representations {
				st := rep.SegmentTemplate
				if st == nil {
					st = as.SegmentTemplate
				}
				require.NotNil(t, st, "a SegmentTemplate")
				require.NotNil(t, st.Timeline, "a SegmentTimeline")
				add(strings.ReplaceAll(st.Initialization, "$RepresentationID$", rep.ID))
				num := uint64(1)
				if st.StartNumber != nil {
					num = *st.StartNumber
				}
				for _, s := range st.Timeline.S {
					for range s.R + 1 {
						ref := strings.ReplaceAll(st.Media, "$RepresentationID$", rep.ID)
						add(strings.ReplaceAll(ref, "$Number$", strconv.FormatUint(num, 10)))
						num++
					}
				}
			}
		}
	}
	return out
}

// copyAll reads a playlist or an MPD of the media listener and every file
// it lists, recursively, into into, keyed by URL; each must answer 200.
func (m *dvrHarness) copyAll(t *testing.T, u string, into map[string][]byte) {
	t.Helper()
	body := m.body(t, u)
	into[u] = body
	for _, r := range dvrRefs(t, u, body) {
		if strings.Contains(r, ".m3u8") {
			m.copyAll(t, r, into)
			continue
		}
		if _, ok := into[r]; !ok {
			into[r] = m.body(t, r)
		}
	}
}

// uris returns the URIs of an M3U8, in order: its URI lines and its URI
// attributes.
func uris(body []byte) []string {
	var out []string
	for line := range strings.SplitSeq(string(body), "\n") {
		line = strings.TrimSpace(line)
		switch {
		case line == "":
		case strings.HasPrefix(line, "#"):
			for _, mt := range uriRE.FindAllStringSubmatch(line, -1) {
				out = append(out, mt[1])
			}
		default:
			out = append(out, line)
		}
	}
	return out
}

// uriRE is a URI attribute of an M3U8 tag.
var uriRE = regexp.MustCompile(`URI="([^"]+)"`)

// TestDVRNoFlap: a stream that has recorded for 20 s reads recording true
// and no gap at each of 50 reads 200 ms apart, and its gauge is 1 at each
// scrape.
func TestDVRNoFlap(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	hookCreate(t, m.harness, dvrCam(t))
	m.recorded(t, dvrName, 20*time.Second)
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for i := range 50 {
		in := m.doc(t, dvrName)
		require.True(t, in.Recording, "read %d: %s", i, dvrShow(in))
		require.Empty(t, in.Gaps, "read %d: %s", i, dvrShow(in))
		require.Len(t, in.Ranges, 1, "read %d: %s", i, dvrShow(in))
		require.EqualValues(t, 1, m.metric(t, "openstreamer_dvr_recording", "stream", dvrName), "scrape %d", i)
		<-tick.C
	}
	m.checkTimeline(t, m.doc(t, dvrName))
}

// TestDVRRolling (R-DV1.1): after 12 s of recording, the rolling and the
// delayed playlists and MPDs are conform.
func TestDVRRolling(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	hookCreate(t, m.harness, dvrCam(t))
	m.recorded(t, dvrName, 12*time.Second)
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		for _, q := range []string{"", "delay=6"} {
			dvrConform(t, m.dvrURL(dvrName, f, q), false, false, false)
		}
	}
	// The MPDs are dynamic and the playlists open (R-DV11).
	mpd, err := dash.Parse(m.body(t, m.dvrURL(dvrName, "index.mpd", "")))
	require.NoError(t, err)
	assert.Equal(t, "dynamic", mpd.Type)
	p, _ := m.v0(t, dvrName, "delay=6")
	assert.False(t, p.Ended)
	assert.Empty(t, p.Type)
}

// TestDVRRange (R-DV1.1): a closed range from the recording's oldest time
// is conform over HLS and DASH, VOD and final; its frames are the hub's;
// a range without dur is a 302 to a final range that is conform too.
func TestDVRRange(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	hookCreate(t, m.harness, dvrCam(t))
	m.running(t, dvrName)
	tap := m.tap(t, dvrName)
	// 14 s, not 8: assertSegmented counts the capture's whole inner
	// epochs, and the fixture's epochs are 6 s.
	const dur = 14
	in := m.waitDoc(t, dvrName, "an oldest", func(in api.DVRInfo) bool { return in.Oldest != nil })
	from := in.Oldest.Time()
	m.newestPast(t, dvrName, time.Unix(from.Unix()+dur, 0))
	q := fmt.Sprintf("from=%d&dur=%d", from.Unix(), dur)

	hlsURL, mpdURL := m.dvrURL(dvrName, "index.m3u8", q), m.dvrURL(dvrName, "index.mpd", q)
	c := dvrConform(t, hlsURL, true, false, false)
	dvrConform(t, mpdURL, true, false, false)
	assertSegmented(t, c, [][]media.Frame{srvFrames(tap)})

	// VOD and final: the same bytes once the recording has grown by 3 s.
	before := m.body(t, m.dvrURL(dvrName, "v0.m3u8", q))
	p, es := dvrEntries(t, before)
	assert.Equal(t, "VOD", p.Type)
	assert.True(t, p.Ended)
	assert.WithinDuration(t, from, es[0].start, dvrBound, "the range starts at the oldest")
	mpd, err := dash.Parse(m.body(t, mpdURL))
	require.NoError(t, err)
	assert.Equal(t, "static", mpd.Type)
	grown := m.doc(t, dvrName).Newest.Time().Add(3 * time.Second)
	m.newestPast(t, dvrName, grown)
	assert.Equal(t, string(before), string(m.body(t, m.dvrURL(dvrName, "v0.m3u8", q))), "a range reads the same later")

	// No dur: a 302 to the same path with dur, which is conform.
	r := m.raw(t, m.dvrURL(dvrName, "index.m3u8", fmt.Sprintf("from=%d", from.Unix())))
	require.Equal(t, http.StatusFound, r.code, "%s", e2eShow(r.body))
	loc, err := url.Parse(r.header.Get("Location"))
	require.NoError(t, err)
	assert.Equal(t, "/dvr/"+dvrName+"/index.m3u8", loc.Path)
	assert.Equal(t, strconv.FormatInt(from.Unix(), 10), loc.Query().Get("from"))
	assert.NotEmpty(t, loc.Query().Get("dur"))
	dvrConform(t, "http://"+m.addrs.HTTP+loc.String(), true, false, false)
}

// TestDVREqualsLive: for the media sequence numbers both list, the DVR's
// v0 playlist and live's cmaf/v0.m3u8 print the same EXTINF and program
// date-times, and their parts are the same bytes (R-DV3: DVR is live's
// output, later).
func TestDVREqualsLive(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	hookCreate(t, m.harness, dvrCam(t))
	m.recorded(t, dvrName, 12*time.Second)
	liveURL := m.live(dvrName) + "cmaf/v0.m3u8"
	_, live := dvrEntries(t, m.body(t, liveURL))
	_, rec := m.v0(t, dvrName, "")
	byMSN := map[uint64]dvrEntry{}
	for _, e := range rec {
		byMSN[e.msn] = e
	}
	common := 0
	for _, l := range live {
		d, ok := byMSN[l.msn]
		if !ok {
			continue
		}
		common++
		assert.Equal(t, l.extinf, d.extinf, "MSN %d: EXTINF", l.msn)
		assert.Equal(t, l.start, d.start, "MSN %d: the wall start", l.msn)
		if l.pdtText != "" && d.pdtText != "" {
			assert.Equal(t, l.pdtText, d.pdtText, "MSN %d: the date-time as printed", l.msn)
		}
		lb := m.body(t, m.live(dvrName)+"cmaf/"+l.uri)
		db := m.body(t, m.dvrURL(dvrName, d.uri, ""))
		assert.Equal(t, lb, db, "MSN %d: the part's bytes (%s, %s)", l.msn, l.uri, d.uri)
	}
	require.GreaterOrEqual(t, common, 3, "the media sequence numbers both list: live %d entries from %d, DVR %d from %d",
		len(live), live[0].msn, len(rec), rec[0].msn)
	t.Logf("%d media sequence numbers in both: live %d entries from %d, DVR %d from %d", common, len(live), live[0].msn, len(rec), rec[0].msn)
}

// put applies a per-stream PUT of sp, which must answer 200 with applied.
func (m *dvrHarness) put(t *testing.T, sp spec.Stream, applied string) {
	t.Helper()
	code, got := m.harness.put(t, sp)
	require.Equal(t, http.StatusOK, code, "PUT %s", sp.Name)
	require.Equal(t, applied, got, "PUT %s", sp.Name)
}

// dvrAcross is the query of a range over a session boundary: 4 s on each
// side of the gap between the two ranges of in, or of the wall at when in
// has one range (the boundary took under 1 s of wall).
func dvrAcross(in api.DVRInfo, at time.Time) (q string, end time.Time) {
	a, b := at.Add(-4*time.Second), at.Add(4*time.Second)
	if len(in.Ranges) == 2 {
		a, b = in.Ranges[0].To.Time().Add(-4*time.Second), in.Ranges[1].From.Time().Add(4*time.Second)
	}
	return dvrCover(a, b), b
}

// across reads the range over the session boundary of in (dvrAcross) with
// conform's TimeResets, HLS and DASH (aligned for a ladder): exactly one
// reset each. It returns the range's query, the HLS capture and the
// range's v0 entries.
func (m *dvrHarness) across(t *testing.T, in api.DVRInfo, at time.Time, aligned bool) (string, conform.Capture, []dvrEntry) {
	t.Helper()
	q, end := dvrAcross(in, at)
	m.newestPast(t, dvrName, end.Add(time.Second))
	c := dvrConform(t, m.dvrURL(dvrName, "index.m3u8", q), true, true, aligned)
	dvrConform(t, m.dvrURL(dvrName, "index.mpd", q), true, true, aligned)
	_, es := m.v0(t, dvrName, q)
	return q, c, es
}

// dvrHole requires that the range playlist es spans exactly one hole, the
// gap g (its edges within dvrBound), opened by a discontinuity, with
// nothing listed inside it (within dvrBound too).
func dvrHole(t *testing.T, es []dvrEntry, g api.DVRGap) {
	t.Helper()
	jumps := dvrJumps(es)
	require.Len(t, jumps, 1, "one hole in the range playlist")
	j := jumps[0]
	assert.True(t, es[j].disc, "the entry after the hole opens a discontinuity")
	assert.WithinDuration(t, g.Start.Time(), es[j-1].end(), dvrBound, "the hole starts where the gap starts")
	assert.WithinDuration(t, g.End.Time(), es[j].start, dvrBound, "the hole ends where the gap ends")
	for i, e := range es {
		inside := e.end().After(g.Start.Time().Add(dvrBound)) && e.start.Before(g.End.Time().Add(-dvrBound))
		assert.False(t, inside, "entry %d (%s, %s) lies inside the gap", i, e.uri, srvStamp(e.start))
	}
}

// TestDVRStopStart (R-DV1.6): the stream disabled, 3 s of wall waited
// out, then enabled: while it is disabled the timeline is the one range
// with recording and attached false; after, exactly two ranges and the gap
// between them; a range across the gap plays both sides with one hole and
// one reset (a new session).
func TestDVRStopStart(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	sp := dvrCam(t)
	hookCreate(t, m.harness, sp)
	m.recorded(t, dvrName, 6*time.Second)
	sp.Disabled = true
	m.put(t, sp, "stopped")
	off := m.settled(t, dvrName)
	assert.False(t, off.Recording)
	assert.Len(t, off.Ranges, 1, "%s", dvrShow(off))
	assert.Empty(t, off.Gaps, "%s", dvrShow(off))
	m.checkTimeline(t, off)
	newest := off.Newest.Time()
	pollUntil(t, dvrWait, func() bool { return time.Since(newest) > 3*time.Second }, "3 s past the newest")
	again := m.doc(t, dvrName)
	assert.Equal(t, dvrShow(off), dvrShow(again), "nothing changes while it is disabled")

	sp.Disabled = false
	m.put(t, sp, "started")
	in := m.waitDoc(t, dvrName, "two ranges", func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 })
	require.Len(t, in.Gaps, 1)
	assert.Equal(t, off.Ranges[0], in.Ranges[0], "the first range is as it was")
	assert.GreaterOrEqual(t, in.Gaps[0].End.Time().Sub(in.Gaps[0].Start.Time()), 3*time.Second, "the gap holds the 3 s")
	m.checkTimeline(t, in)
	_, _, es := m.across(t, in, time.Time{}, false)
	dvrHole(t, es, in.Gaps[0])
}

// settled waits until name's feed is detached and the segment the
// teardown flushed has been written: the feed's close does not wait for
// the writer, so the timeline is read until five reads 100 ms apart agree.
func (m *dvrHarness) settled(t *testing.T, name string) api.DVRInfo {
	t.Helper()
	m.waitDoc(t, name, "detached", func(in api.DVRInfo) bool { return !in.Attached })
	last, same := "", 0
	return m.waitDoc(t, name, "a settled timeline", func(in api.DVRInfo) bool {
		if cur := dvrShow(in); cur == last {
			same++
		} else {
			last, same = cur, 0
		}
		time.Sleep(100 * time.Millisecond)
		return same >= 4
	})
}

// rebuild records for 8 s, applies an edit that rebuilds (a layout that
// keeps both kinds and is not the default), and waits until the new
// session has recorded 8 s; it returns the document and when the edit
// was answered.
func (m *dvrHarness) rebuild(t *testing.T, sp spec.Stream) (api.DVRInfo, time.Time) {
	t.Helper()
	m.recorded(t, sp.Name, 8*time.Second)
	sp.Layout = []string{"audio", "video"}
	m.put(t, sp, "rebuild")
	at := time.Now()
	in := m.newestPast(t, sp.Name, at.Add(8*time.Second))
	return in, at
}

// TestDVRPlaybackAcrossRebuild (R-DV1.2): an edit that rebuilds: the rolling
// playlist keeps its numbering across it; a range across it is conform with
// one reset; the timeline is one range when the rebuild took under 1 s of
// wall, else two ranges and the gap, as the range playlist's walls say.
func TestDVRPlaybackAcrossRebuild(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	sp := dvrCam(t)
	hookCreate(t, m.harness, sp)
	m.recorded(t, dvrName, 6*time.Second)
	_, before := m.v0(t, dvrName, "")
	in, at := m.rebuild(t, sp)
	_, after := m.v0(t, dvrName, "")
	// The rolling window holds both sessions, numbered as one run: every
	// entry read before is listed after with the same URI, and the
	// numbers go on without a hole.
	byMSN := map[uint64]dvrEntry{}
	for i, e := range after {
		byMSN[e.msn] = e
		if i > 0 {
			require.Equal(t, after[i-1].msn+1, e.msn)
		}
	}
	for _, b := range before {
		a, ok := byMSN[b.msn]
		if assert.True(t, ok, "MSN %d is still listed", b.msn) {
			assert.Equal(t, b.uri, a.uri, "MSN %d", b.msn)
		}
	}
	assert.Greater(t, after[len(after)-1].msn, before[len(before)-1].msn, "the media sequence rises")

	_, _, es := m.across(t, in, at, false)
	in = m.doc(t, dvrName)
	m.checkTimeline(t, in)
	switch jumps := dvrJumps(es); len(jumps) {
	case 0:
		assert.Len(t, in.Ranges, 1, "no hole in the walls: one range; %s", dvrShow(in))
	case 1:
		require.Len(t, in.Ranges, 2, "a hole in the walls: two ranges; %s", dvrShow(in))
		dvrHole(t, es, in.Gaps[0])
	default:
		assert.Fail(t, "more than one hole across a rebuild", "%v", jumps)
	}
	t.Logf("the rebuild's timeline: %s", dvrShow(in))
}

// TestDVRAcrossRestart (R-DV1.2, R-DV1.6): the server stopped and started
// again on the same files: the old range plays byte-identically, a range
// across the restart is conform with one reset, and the second server's
// timeline is exactly two ranges and the gap.
func TestDVRAcrossRestart(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	hookCreate(t, m.harness, dvrCam(t))
	first := m.recorded(t, dvrName, 10*time.Second)
	old := dvrCover(first.Oldest.Time(), first.Oldest.Time().Add(6*time.Second))
	oldPath := map[string][]byte{}
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		m.copyAll(t, m.dvrURL(dvrName, f, old), oldPath)
	}
	m.stop()
	stopped := time.Now()
	pollUntil(t, dvrWait, func() bool { return time.Since(stopped) > 1500*time.Millisecond }, "1.5 s past the stop")
	m.restart(t)

	// The old range: the same files under the second server's address.
	for u, b := range oldPath {
		ref, err := url.Parse(u)
		require.NoError(t, err)
		again := m.body(t, "http://"+m.addrs.HTTP+ref.RequestURI())
		assert.Equal(t, b, again, "%s reads the same after the restart", ref.RequestURI())
	}
	in := m.waitDoc(t, dvrName, "two ranges", func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 })
	assert.Equal(t, first.Oldest.Time(), in.Oldest.Time(), "the oldest is kept")
	m.checkTimeline(t, in)
	_, _, es := m.across(t, in, time.Time{}, false)
	dvrHole(t, es, in.Gaps[0])
	in = m.doc(t, dvrName)
	require.Len(t, in.Ranges, 2, "%s", dvrShow(in))
	m.checkTimeline(t, in)
}

// dvrHooked starts a signing receiver and a server that sends it every
// event at once, with o's other settings.
func dvrHooked(t *testing.T, o dvrOpt) (*dvrHarness, *hookRecv) {
	t.Helper()
	r := hookReceiver(t).signed(dvrHookSecret)
	o.hooks = hookHooks("", hookTarget("ops", r.url, `secret: "`+dvrHookSecret+`"`))
	return dvrStart(t, o), r
}

// dvrReasons returns the reason of each event of typ for s, in order.
func dvrReasons(t *testing.T, r *hookRecv, typ string) []string {
	t.Helper()
	var out []string
	for _, ev := range r.all() {
		if string(ev.Type) != typ || ev.Stream != dvrName {
			continue
		}
		b, err := json.Marshal(ev.Data)
		require.NoError(t, err)
		var d struct {
			Reason string `json:"reason"`
		}
		require.NoError(t, json.Unmarshal(b, &d), "%s", b)
		out = append(out, d.Reason)
	}
	return out
}

// liveSeq is the media sequence number of the newest segment that live
// HLS-TS lists.
func (m *dvrHarness) liveSeq(t *testing.T, name string) uint64 {
	t.Helper()
	p, err := hls.ParseMedia(m.body(t, m.url(stream.OutHLS, name)))
	require.NoError(t, err)
	require.NotEmpty(t, p.Segments)
	return p.MediaSequence + uint64(len(p.Segments)) - 1
}

// TestDVRDiskFull (R-DV1.4): while every chunk write fails with ENOSPC,
// segments are dropped and counted, the route says why and that nothing
// is recording, and live HLS keeps its cadence; once writes succeed again
// the recording resumes by itself, a range across the hole is conform
// with one hole and no reset, the timeline is exactly two ranges and the
// gap, and the receiver got one recording.dropped{write}.
func TestDVRDiskFull(t *testing.T) {
	t.Parallel()
	var fail dvrFail
	m, r := dvrHooked(t, dvrOpt{tuning: fail.tuning(dvr.Tuning{})})
	hookCreate(t, m.harness, dvrCam(t))
	m.recorded(t, dvrName, 6*time.Second)

	fail.on.Store(true)
	on, seq := time.Now(), m.liveSeq(t, dvrName)
	in := m.waitDoc(t, dvrName, "dropping, not recording", func(in api.DVRInfo) bool {
		return in.Dropped.Write > 0 && !in.Recording && in.Attached
	})
	assert.True(t, strings.HasPrefix(in.LastError, "dvr: "), "last_error %q", in.LastError)
	assert.NotNil(t, in.LastErrorAt)
	assert.Len(t, in.Ranges, 1, "%s", dvrShow(in))
	assert.Empty(t, in.Gaps, "%s", dvrShow(in))
	assert.Positive(t, m.metric(t, "openstreamer_dvr_dropped_segments_total", "stream", dvrName, "reason", "write"))
	// Live HLS gains a segment per target duration meanwhile.
	pollUntil(t, dvrWait, func() bool { return time.Since(on) > 3*dvrSeg }, "three target durations")
	gained, elapsed := m.liveSeq(t, dvrName)-seq, time.Since(on)
	assert.GreaterOrEqual(t, int64(gained), int64(elapsed/dvrSeg)-1, "live gained %d segments in %v", gained, elapsed)

	fail.on.Store(false)
	in = m.waitDoc(t, dvrName, "two ranges", func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 })
	in = m.newestPast(t, dvrName, in.Ranges[1].From.Time().Add(5*time.Second))
	require.Len(t, in.Ranges, 2, "%s", dvrShow(in))
	m.checkTimeline(t, in)
	q := dvrCover(in.Ranges[0].To.Time().Add(-4*time.Second), in.Ranges[1].From.Time().Add(4*time.Second))
	dvrConform(t, m.dvrURL(dvrName, "index.m3u8", q), true, false, false)
	dvrConform(t, m.dvrURL(dvrName, "index.mpd", q), true, false, false)
	_, es := m.v0(t, dvrName, q)
	dvrHole(t, es, in.Gaps[0])
	r.waitFor(t, "recording.dropped", dvrName, 1)
	assert.Equal(t, []string{"write"}, dvrReasons(t, r, "recording.dropped"), "one recording.dropped per run of drops")
}

// TestDVRRecordingEvents (R-DV24): recording.started, recording.dropped{write}
// and recording.stopped{stream_stopped} reach the webhook receiver, signed, in
// that order: a start, a run of failed writes, a disable.
func TestDVRRecordingEvents(t *testing.T) {
	t.Parallel()
	var fail dvrFail
	m, r := dvrHooked(t, dvrOpt{tuning: fail.tuning(dvr.Tuning{})})
	sp := dvrCam(t)
	hookCreate(t, m.harness, sp)
	m.recorded(t, dvrName, 2*time.Second)
	fail.on.Store(true)
	m.waitDoc(t, dvrName, "a dropped write", func(in api.DVRInfo) bool { return in.Dropped.Write > 0 })
	r.waitFor(t, "recording.dropped", dvrName, 1)
	fail.on.Store(false)
	sp.Disabled = true
	m.put(t, sp, "stopped")
	r.waitFor(t, "recording.stopped", dvrName, 1)

	var got []string
	for _, q := range r.requests() {
		for _, ev := range q.evs {
			if ev.Stream == dvrName && strings.HasPrefix(string(ev.Type), "recording.") {
				assert.True(t, q.signed, "%s arrived signed", ev.Type)
				got = append(got, string(ev.Type))
			}
		}
	}
	assert.Equal(t, []string{"recording.started", "recording.dropped", "recording.stopped"}, got)
	assert.Equal(t, []string{"write"}, dvrReasons(t, r, "recording.dropped"))
	assert.Equal(t, []string{"stream_stopped"}, dvrReasons(t, r, "recording.stopped"))
}

// TestDVRToggle: DVR turned off and on by PUT while an HTTP-TS client
// reads and HLS stays on: the client's stream never ends; the recording
// has two ranges; the second range's walls are live's (R-DV10: a session
// inside a running epoch); its end is within 6 s of now; the receiver got
// recording.stopped{dvr_off} then recording.started.
func TestDVRToggle(t *testing.T) {
	t.Parallel()
	m, r := dvrHooked(t, dvrOpt{})
	sp := dvrCam(t)
	sp.Outputs.HTTPTS = true
	hookCreate(t, m.harness, sp)
	m.recorded(t, dvrName, 4*time.Second)
	rd := dvrReading(t, m.url(stream.OutHTTPTS, dvrName))

	off := sp
	off.DVR = nil
	m.put(t, off, "live")
	in := m.waitDoc(t, dvrName, "detached", func(in api.DVRInfo) bool { return !in.Attached })
	newest := in.Newest.Time()
	// The segment open when DVR comes back on is recorded whole, so the
	// hole needs a whole segment packaged while it was off: live lists one
	// that ends 1.5 s past the newest recorded time.
	pollUntil(t, dvrWait, func() bool {
		_, live := dvrEntries(t, m.body(t, m.live(dvrName)+"cmaf/v0.m3u8"))
		return live[len(live)-1].end().Sub(newest) > 1500*time.Millisecond
	}, "live packages a segment past the newest recorded time")
	m.put(t, sp, "live")
	in = m.waitDoc(t, dvrName, "two ranges", func(in api.DVRInfo) bool { return in.Recording && len(in.Ranges) == 2 })
	in = m.newestPast(t, dvrName, in.Ranges[1].From.Time().Add(6*time.Second))
	require.Len(t, in.Ranges, 2, "%s", dvrShow(in))
	require.Len(t, in.Gaps, 1)
	assert.WithinDuration(t, time.Now(), in.Newest.Time(), 6*time.Second, "the newest range ends near now")
	m.checkTimeline(t, in)

	// The second range's entries against live's fMP4 playlist, by wall.
	_, live := dvrEntries(t, m.body(t, m.live(dvrName)+"cmaf/v0.m3u8"))
	liveAt := map[time.Time]dvrEntry{}
	for _, l := range live {
		liveAt[l.start] = l
	}
	_, rec := m.v0(t, dvrName, dvrCover(in.Ranges[1].From.Time(), in.Ranges[1].To.Time()))
	matched := 0
	for _, d := range rec {
		if d.start.Before(live[0].start) {
			continue
		}
		l, ok := liveAt[d.start]
		if !assert.True(t, ok, "DVR entry %s at %s is at a live entry's wall", d.uri, srvStamp(d.start)) {
			continue
		}
		matched++
		assert.Equal(t, l.extinf, d.extinf, "the entry at %s", srvStamp(d.start))
		assert.Equal(t, m.body(t, m.live(dvrName)+"cmaf/"+l.uri), m.body(t, m.dvrURL(dvrName, d.uri, "")), "the part at %s", srvStamp(d.start))
	}
	assert.GreaterOrEqual(t, matched, 2, "entries of the second range that live lists too")

	before := rd.bytes.Load()
	pollUntil(t, dvrWait, func() bool { return rd.bytes.Load() > before }, "the HTTP-TS client still gets bytes")
	if rd.ended() {
		assert.Fail(t, "the HTTP-TS client's stream ended", "%v", e2eShow(rd.err))
	}
	r.waitFor(t, "recording.started", dvrName, 2)
	var seq []string
	for _, ev := range r.all() {
		if ev.Stream == dvrName && strings.HasPrefix(string(ev.Type), "recording.") {
			seq = append(seq, string(ev.Type))
		}
	}
	assert.Equal(t, []string{"recording.started", "recording.stopped", "recording.started"}, seq)
	assert.Equal(t, []string{"dvr_off"}, dvrReasons(t, r, "recording.stopped"))
}

// TestDVROffKeepsArchive: DVR turned off: /dvr/ answers 404 at once and
// the chunks stay on disk through sweeps; turned on again, the old range
// plays as it did.
func TestDVROffKeepsArchive(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{tuning: dvr.Tuning{SweepEvery: 100 * time.Millisecond}})
	sp := dvrCam(t)
	hookCreate(t, m.harness, sp)
	in := m.recorded(t, dvrName, 6*time.Second)
	q := dvrCover(in.Oldest.Time(), in.Oldest.Time().Add(4*time.Second))
	old := map[string][]byte{}
	m.copyAll(t, m.dvrURL(dvrName, "index.m3u8", q), old)

	off := sp
	off.DVR = nil
	m.put(t, off, "live")
	for _, f := range []string{"index.m3u8", "index.mpd", "v0.m3u8"} {
		assert.Equal(t, http.StatusNotFound, m.raw(t, m.dvrURL(dvrName, f, "")).code, "%s with DVR off", f)
	}
	rec := filepath.Join(m.dir, dvrName)
	m.waitDoc(t, dvrName, "detached", func(in api.DVRInfo) bool { return !in.Attached })
	dat := dvrFiles(t, rec, ".dat")
	require.NotEmpty(t, dat)
	// Ten sweeps' time: every chunk stays at every look.
	held := time.Now().Add(10 * 100 * time.Millisecond)
	for time.Now().Before(held) {
		require.Equal(t, dat, dvrFiles(t, rec, ".dat"), "the chunks stay")
		time.Sleep(20 * time.Millisecond)
	}
	m.put(t, sp, "live")
	for u, b := range old {
		assert.Equal(t, b, m.body(t, u), "%s plays as it did", u)
	}
	dvrConform(t, m.dvrURL(dvrName, "index.m3u8", q), true, false, false)
}

// TestDVRRetention (R-DV1.5): retention_hours 1, 4 s chunks and a sweep
// every 100 ms; after 14 s of recording the library's clock jumps 3594 s,
// so everything older than 6 s ages out: the oldest moves forward, the
// size falls, chunk files leave the directory, and every URL the rolling
// playlist and the MPD list answers 200. (The library's clock is also the
// rolling edge's, so the reads ask for a window that reaches back past the
// jump.)
func TestDVRRetention(t *testing.T) {
	t.Parallel()
	var skew atomic.Int64
	now := func() time.Time { return time.Now().Add(time.Duration(skew.Load())) }
	m := dvrStart(t, dvrOpt{tuning: dvr.Tuning{ChunkSpan: 4 * time.Second, SweepEvery: 100 * time.Millisecond}, now: now})
	sp := dvrCam(t)
	sp.DVR.RetentionHours = 1
	hookCreate(t, m.harness, sp)
	before := m.recorded(t, dvrName, 14*time.Second)
	rec := filepath.Join(m.dir, dvrName)
	dat := dvrFiles(t, rec, ".dat")
	require.GreaterOrEqual(t, len(dat), 3, "chunks of 4 s: %v", dat)
	skew.Store(int64(3594 * time.Second))
	in := m.waitDoc(t, dvrName, "aged out", func(in api.DVRInfo) bool {
		return in.Oldest != nil && in.Oldest.Time().After(before.Oldest.Time().Add(4*time.Second)) &&
			in.SizeBytes < before.SizeBytes && !slices.Contains(dvrFiles(t, rec, ".dat"), dat[0])
	})
	assert.WithinDuration(t, time.Now().Add(-6*time.Second), in.Oldest.Time(), 4*time.Second, "the floor is an hour before the library's clock")
	assert.Len(t, in.Ranges, 1, "%s", dvrShow(in))
	assert.Equal(t, 1, in.RetentionHours)
	gone := 0
	for _, f := range dat {
		if !slices.Contains(dvrFiles(t, rec, ".dat"), f) {
			gone++
		}
	}
	t.Logf("%d of the chunks %v deleted; oldest %s → %s, size %d → %d", gone, dat, srvStamp(before.Oldest.Time()),
		srvStamp(in.Oldest.Time()), before.SizeBytes, in.SizeBytes)
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		files := map[string][]byte{}
		m.copyAll(t, m.dvrURL(dvrName, f, "window=7200"), files)
		t.Logf("%s?window=7200: %d URLs answered", f, len(files))
	}
}

// TestDVRProtected (R-DV1.7): a play_auth stream with DVR plays its
// recordings with a token, rolling and as a range (whose 302 keeps the
// token), and refuses every one without it.
func TestDVRProtected(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{sessions: sessSecrets()})
	sp := dvrCam(t)
	sp.Outputs.PlayAuth = true
	hookCreate(t, m.harness, sp)
	in := m.recorded(t, dvrName, 10*time.Second)
	tok := sessSign(t, sessSecret, token.Play, dvrName, time.Now().Add(time.Hour), "")
	from := fmt.Sprintf("from=%d", in.Oldest.Time().Unix())
	for _, f := range []string{"index.m3u8", "index.mpd", "v0.m3u8"} {
		for _, q := range []string{"", from} {
			assert.Equal(t, http.StatusForbidden, m.raw(t, m.dvrURL(dvrName, f, q)).code, "%s?%s without a token", f, q)
		}
	}
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		dvrConform(t, m.dvrURL(dvrName, f, "token="+tok), false, false, false)
		r := m.raw(t, m.dvrURL(dvrName, f, from+"&token="+tok))
		require.Equal(t, http.StatusFound, r.code, "%s: %s", f, e2eShow(r.body))
		loc, err := url.Parse(r.header.Get("Location"))
		require.NoError(t, err)
		assert.True(t, loc.Query().Get("token") == tok, "the 302 keeps the token (neither value is printed)")
		require.NotEmpty(t, loc.Query().Get("dur"))
		dvrConform(t, "http://"+m.addrs.HTTP+loc.String(), true, false, false)
		stripped := loc.Query()
		stripped.Del("token")
		assert.Equal(t, http.StatusForbidden, m.raw(t, m.dvrURL(dvrName, f, stripped.Encode())).code, "the range without its token")
	}
}

// TestDVRFailover (R-DV1.2): two inputs, the first a UDP feed the test
// stops: a range across the switch is conform (plain: stream time rises
// across a failover), its playlist opens a discontinuity at every Period
// boundary of its MPD, and its holes are the timeline's gaps. (The
// fixture's passes are epochs too, so the range has more than one
// discontinuity and more than two Periods.)
func TestDVRFailover(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	port := freeUDPPort(t)
	// At the start every input opens at once and the first to deliver a
	// frame is active: the file would win. So the stream starts on the
	// feed alone, and the file is added below it by a live edit.
	sp := dvrCam(t)
	sp.Inputs = []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(port)}}
	hookCreate(t, m.harness, sp)
	waitBound(t, port)
	stop := sendLoop(t, port, fixtureBytes(t, "h264_aac.ts"))
	m.recorded(t, dvrName, 6*time.Second)
	sp.Inputs = append(sp.Inputs, spec.Input{URL: fixtureSource(t)})
	m.put(t, sp, "live")
	require.Equal(t, 0, m.status(t, dvrName).ActiveInput)

	stop()
	stopped := time.Now()
	pollUntil(t, dvrWait, func() bool {
		st := m.status(t, dvrName)
		return st.ActiveInput == 1 && st.Switches == 1
	}, "the switch to input 1")
	switched := time.Now()
	in := m.newestPast(t, dvrName, switched.Add(8*time.Second))
	t.Logf("the feed stopped at %s, the switch seen at %s; %s", srvStamp(stopped), srvStamp(switched), dvrShow(in))
	m.checkTimeline(t, in)

	q := dvrCover(stopped.Add(-6*time.Second), switched.Add(6*time.Second))
	dvrConform(t, m.dvrURL(dvrName, "index.m3u8", q), true, false, false)
	dvrConform(t, m.dvrURL(dvrName, "index.mpd", q), true, false, false)
	_, es := m.v0(t, dvrName, q)
	periods := dvrPeriods(t, m.body(t, m.dvrURL(dvrName, "index.mpd", q)))
	assert.Equal(t, periods-1, dvrDiscs(es), "a discontinuity at every Period boundary")
	assert.GreaterOrEqual(t, periods, 2, "the switch is a Period boundary")
	inside := 0
	for _, g := range in.Gaps {
		if g.Start.Time().After(es[0].start) && g.End.Time().Before(es[len(es)-1].end()) {
			inside++
			dvrHole(t, es, g)
		}
	}
	assert.Len(t, dvrJumps(es), inside, "the range's holes are the timeline's gaps")
}

// dvrLadder is a ladder of two x264 rungs and AAC audio.
func dvrLadder() *spec.Transcode {
	return &spec.Transcode{
		Renditions: []spec.Rendition{
			{Label: "360", Height: 360, BitrateKbps: 800, Encoder: "x264"},
			{Label: "180", Height: 180, BitrateKbps: 300},
		},
		Audio: &spec.Audio{BitrateKbps: 128},
	}
}

// master returns the URIs of the variants and of the audio renditions
// of the DVR's multivariant playlist with the query q.
func (m *dvrHarness) master(t *testing.T, name, q string) (variants, audio []string) {
	t.Helper()
	mv, err := hls.ParseMultivariant(m.body(t, m.dvrURL(name, "index.m3u8", q)))
	require.NoError(t, err)
	for _, v := range mv.Variants {
		u, err := url.Parse(v.URI)
		require.NoError(t, err)
		variants = append(variants, u.Path)
	}
	for _, r := range mv.Renditions {
		u, err := url.Parse(r.URI)
		require.NoError(t, err)
		audio = append(audio, u.Path)
	}
	return variants, audio
}

// TestDVRLadderRungs (R-DV1.2): a ladder's recording lists every rung in its
// master, and plays conform with aligned sequences, rolling and as a
// range. It needs the transcoder (testpeer.OSTranscoder).
func TestDVRLadderRungs(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	m := dvrStart(t, dvrOpt{transcoder: bin})
	sp := dvrCam(t)
	sp.Transcode = dvrLadder()
	hookCreate(t, m.harness, sp)
	in := m.recorded(t, dvrName, 12*time.Second)
	variants, audio := m.master(t, dvrName, "")
	assert.Equal(t, []string{"v0.m3u8", "v1.m3u8"}, variants, "every rung")
	assert.Equal(t, []string{"a0.m3u8"}, audio)
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		c := dvrConform(t, m.dvrURL(dvrName, f, ""), false, false, true)
		v, _ := byTrack(c.Frames)
		assert.Len(t, v, 2, "%s: two video tracks", f)
	}
	q := dvrCover(in.Oldest.Time(), in.Oldest.Time().Add(8*time.Second))
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		c := dvrConform(t, m.dvrURL(dvrName, f, q), true, false, true)
		v, _ := byTrack(c.Frames)
		assert.Len(t, v, 2, "%s?%s: two video tracks", f, q)
	}
	m.checkTimeline(t, m.doc(t, dvrName))
}

// TestDVRLadderChange: an edit that adds a ladder (a rebuild): a range
// across it lists v0, v1 and a0, a0 has audio on both sides, and it is
// conform with one reset. It needs the transcoder.
func TestDVRLadderChange(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	m := dvrStart(t, dvrOpt{transcoder: bin})
	sp := dvrCam(t)
	hookCreate(t, m.harness, sp)
	m.recorded(t, dvrName, 8*time.Second)
	sp.Transcode = dvrLadder()
	m.put(t, sp, "rebuild")
	at := time.Now()
	in := m.waitDoc(t, dvrName, "the ladder records", func(in api.DVRInfo) bool {
		return in.Recording && in.Newest.Time().After(at.Add(6*time.Second))
	})
	q, c, _ := m.across(t, in, at, true)
	variants, audio := m.master(t, dvrName, q)
	assert.Equal(t, []string{"v0.m3u8", "v1.m3u8"}, variants, "the range's master lists every rung")
	assert.Equal(t, []string{"a0.m3u8"}, audio)
	var epochs []uint32
	for _, f := range c.Frames {
		if f.Kind() == media.KindAudio && !slices.Contains(epochs, f.Epoch) {
			epochs = append(epochs, f.Epoch)
		}
	}
	all := dvrEpochs(c.Frames)
	assert.Len(t, epochs, all, "a0 has audio in every epoch of the range, on both sides of the change: %v of %d", epochs, all)
	m.checkTimeline(t, m.doc(t, dvrName))
}

// TestDVROpenGOP: an H.264 source with open groups of pictures: the segments
// that start on a recovery point need the one before them, so no playlist of
// it, live or recorded, has EXT-X-INDEPENDENT-SEGMENTS. The stream beside it,
// whose keyframes are IDRs, has it in each.
func TestDVROpenGOP(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	closed := dvrCam(t)
	closed.Name = "closed"
	hookCreate(t, m.harness, closed)
	open := dvrCam(t)
	open.Inputs = []spec.Input{{URL: "fixtures://h264_opengop.ts"}}
	hookCreate(t, m.harness, open)
	for _, name := range []string{closed.Name, open.Name} {
		m.recorded(t, name, 5*time.Second)
		m.listed(t, name, 3) // one pass of the fixture
		urls := append(cmafPlaylists(t, m.live(name)), m.live(name)+"cmaf/master.m3u8", m.live(name)+"hls/index.m3u8")
		for _, u := range append(urls, m.dvrPlaylists(t, name)...) {
			assert.Equal(t, name == closed.Name, strings.Contains(string(m.body(t, u)), independent), "%s", e2eScrub(u))
		}
	}
}

// TestDVRRenditions: a ladder records the renditions that dvr.renditions
// names. first records the first rendition and the audio; a label that is
// not the ladder's is a 422 that names the key and the label, and changes
// nothing; an edit to a list of labels is live: the transcoder goes on, no
// segment is lost, and a range across it plays both sides without a time
// reset, each rendition a gap where it was not recorded. It needs the
// transcoder.
func TestDVRRenditions(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	m := dvrStart(t, dvrOpt{transcoder: bin})
	sp := dvrCam(t)
	sp.Transcode = dvrLadder()
	sp.DVR.Renditions = &spec.DVRRenditions{Mode: spec.RecordFirst}
	hookCreate(t, m.harness, sp)
	m.recorded(t, dvrName, 8*time.Second)
	variants, audio := m.master(t, dvrName, "")
	assert.Equal(t, []string{"v0.m3u8"}, variants, "the first rendition alone")
	assert.Equal(t, []string{"a0.m3u8"}, audio)
	assert.Equal(t, http.StatusNotFound, m.raw(t, m.dvrURL(dvrName, "v1.m3u8", "")).code, "the second rendition is not recorded")
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		c := dvrConform(t, m.dvrURL(dvrName, f, ""), false, false, true)
		v, _ := byTrack(c.Frames)
		assert.Len(t, v, 1, "%s: one video track", f)
	}

	bad := sp
	bad.DVR = &spec.DVR{RetentionHours: 24, Renditions: &spec.DVRRenditions{Labels: []string{"180", "720p"}}}
	body, err := json.Marshal(bad)
	require.NoError(t, err)
	r := m.do(t, http.MethodPut, "/api/v1/streams/"+dvrName, body, "Content-Type", "application/json")
	require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	assert.Contains(t, string(r.body), `dvr.renditions[1]: \"720p\" is not a label of transcode.renditions`)

	before := m.status(t, dvrName)
	require.NotNil(t, before.Transcoder)
	sp.DVR = &spec.DVR{RetentionHours: 24, Renditions: &spec.DVRRenditions{Labels: []string{"180"}}}
	m.put(t, sp, "live")
	at := time.Now()
	in := m.waitDoc(t, dvrName, "the other rendition records", func(in api.DVRInfo) bool {
		return in.Recording && in.Newest.Time().After(at.Add(6*time.Second))
	})
	now := m.status(t, dvrName)
	require.NotNil(t, now.Transcoder)
	assert.Equal(t, before.Generation, now.Generation)
	assert.Equal(t, before.Transcoder.PID, now.Transcoder.PID, "the transcoder was restarted")
	assert.Zero(t, in.Dropped, "a segment was lost")
	require.Len(t, in.Ranges, 1, "the edit left a hole: %s", dvrShow(in))

	q := dvrCover(at.Add(-6*time.Second), at.Add(5*time.Second))
	variants, _ = m.master(t, dvrName, q)
	assert.Equal(t, []string{"v0.m3u8", "v1.m3u8"}, variants, "a range across the edit")
	v0, _ := dvrEntries(t, m.body(t, m.dvrURL(dvrName, "v0.m3u8", q)))
	v1, _ := dvrEntries(t, m.body(t, m.dvrURL(dvrName, "v1.m3u8", q)))
	require.Len(t, v1.Segments, len(v0.Segments))
	edit := -1
	for i := range v0.Segments {
		assert.NotEqual(t, v0.Segments[i].Gap, v1.Segments[i].Gap, "entry %d: one of the two is recorded", i)
		if edit < 0 && v0.Segments[i].Gap {
			edit = i
			assert.True(t, v0.Segments[i].Discontinuity, "the edit starts a period")
		}
		assert.Equal(t, edit >= 0, v0.Segments[i].Gap, "entry %d: the edit is made once", i)
	}
	assert.Positive(t, edit, "the range has media of before the edit")
	for _, f := range []string{"index.m3u8", "index.mpd"} {
		dvrConform(t, m.dvrURL(dvrName, f, q), true, false, false)
	}
	m.checkTimeline(t, m.doc(t, dvrName))
}

// dvrFFmpeg runs ffmpeg with args under dvrPeer, killed with its process
// group, and returns its exit and the packets it copied, per output stream:
// the frames of its framecrc output on stdout.
func dvrFFmpeg(t *testing.T, ffmpeg string, args ...string) (packets map[int]int, stderr string, err error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), dvrPeer)
	defer cancel()
	cmd := testpeer.Host(ffmpeg).Command(ctx, t, testpeer.Run{}, append([]string{"-nostdin", "-hide_banner", "-v", "error"}, args...)...)
	var out, errb lockedBuffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	packets = map[int]int{}
	for line := range strings.SplitSeq(out.String(), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		idx, _, _ := strings.Cut(line, ",")
		n, cerr := strconv.Atoi(strings.TrimSpace(idx))
		require.NoError(t, cerr, "a framecrc line: %q", e2eShow(line))
		packets[n]++
	}
	return packets, errb.String(), err
}

// dvrSum is the total of per-stream packet counts.
func dvrSum(packets map[int]int) int {
	n := 0
	for _, p := range packets {
		n += p
	}
	return n
}

// dvrVersion is the first line of ffmpeg -version, as e2eShow prints it.
func dvrVersion(t *testing.T, ffmpeg string) string {
	t.Helper()
	out, _ := exec.CommandContext(t.Context(), ffmpeg, "-version").Output() //nolint:gosec // the test peer
	line, _, _ := strings.Cut(string(out), "\n")
	return e2eShow(line)
}

// oneEpoch returns a range of 2 s inside one epoch of name's recording
// (between two of the fixture's passes), from its second segment, so that
// no entry opens a discontinuity: one Period. from is the first whole
// second at least 500 ms into that segment: the segment before it ends
// with its audio, a few milliseconds past this one's start, and a from
// closer than that would list it.
func (m *dvrHarness) oneEpoch(t *testing.T, name string) string {
	t.Helper()
	_, es := m.v0(t, name, "window=7200")
	for i, e := range es {
		// An epoch's first entry, with two more entries of it listed.
		if !e.disc || i+2 >= len(es) || es[i+1].disc || es[i+2].disc {
			continue
		}
		from := es[i+1].start.Add(500*time.Millisecond - time.Nanosecond).Truncate(time.Second).Add(time.Second)
		q := fmt.Sprintf("from=%d&dur=2", from.Unix())
		_, rs := m.v0(t, name, q)
		periods := dvrPeriods(t, m.body(t, m.dvrURL(name, "index.mpd", q)))
		if dvrDiscs(rs) == 0 && periods == 1 {
			return q
		}
		var got []string
		for _, r := range rs {
			got = append(got, fmt.Sprintf("%s %s %s disc %v", r.uri, srvStamp(r.start), r.extinf, r.disc))
		}
		t.Logf("%s: %d Periods, entries %q; the epoch's: %s %s, %s %s, %s %s", q, periods, got,
			e.uri, srvStamp(e.start), es[i+1].uri, srvStamp(es[i+1].start), es[i+2].uri, srvStamp(es[i+2].start))
	}
	require.Fail(t, "no range of one epoch")
	return ""
}

// dvrVLC plays u with VLC to its end under dvrPeer, its rc interface
// asked for stats every 500 ms; it returns the last stats, whether VLC
// exited by itself (--play-and-exit: at the end), and its log.
func dvrVLC(t *testing.T, vlc testpeer.Peer, u string) (last vlcStats, exited bool, log string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), dvrPeer)
	defer cancel()
	cmd := vlc.Command(ctx, t, testpeer.Run{}, "-vv", "-I", "rc", "--rc-fake-tty", "--stats", "--play-and-exit",
		"--vout", "dummy", "--aout", "dummy", u)
	v := &vlcProc{blocks: make(chan vlcStats, 16), done: make(chan struct{})}
	var err error
	v.stdin, err = cmd.StdinPipe()
	require.NoError(t, err)
	stdout, err := cmd.StdoutPipe()
	require.NoError(t, err)
	cmd.Stderr = &v.log
	require.NoError(t, cmd.Start())
	go func() {
		v.parse(stdout)
		v.err = cmd.Wait()
		close(v.done)
	}()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-v.done:
			return last, ctx.Err() == nil, v.log.String()
		case <-tick.C:
			if _, err := io.WriteString(v.stdin, "stats\n"); err == nil {
				select {
				case s := <-v.blocks:
					last = s
				case <-time.After(time.Second):
				case <-v.done:
				}
			}
		}
	}
}

// dvrVLCErrors are the lines of a VLC log that report an error of the
// input, the demuxers or the decoders, each as e2eScrub prints it: not the
// configure line, nor the interfaces a headless VLC cannot load.
func dvrVLCErrors(log string) []string {
	var out []string
	for _, line := range vlcLogLines(log, " error", "failed") {
		if !strings.Contains(line, "configured with") && !strings.Contains(line, "interface") &&
			!strings.Contains(line, "directory-extractor") {
			out = append(out, e2eScrub(line))
		}
	}
	return out
}

// dvrGst plays u with GStreamer (hlsPipeline) to its end under dvrPeer.
func dvrGst(t *testing.T, gst testpeer.Peer, u string) gstResult {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), dvrPeer)
	defer cancel()
	cmd := gst.Command(ctx, t, testpeer.Run{}, append([]string{"-v", "-e"}, hlsPipeline(u)...)...)
	pr, pw, err := os.Pipe()
	require.NoError(t, err)
	cmd.Stdout, cmd.Stderr = pw, pw
	res := gstResult{start: time.Now(), times: map[string][]time.Time{}}
	require.NoError(t, cmd.Start())
	_ = pw.Close()
	sc := bufio.NewScanner(pr)
	sc.Buffer(make([]byte, 64<<10), 4<<20)
	for sc.Scan() {
		line := sc.Text()
		for _, sink := range []string{"v", "a"} {
			if strings.Contains(line, "GstFakeSink:"+sink+": last-message = chain") {
				res.times[sink] = append(res.times[sink], time.Now())
			}
		}
		res.add(line)
	}
	_ = pr.Close()
	res.exit = cmd.Wait()
	return res
}

// TestDVRPeers measures the plan's Peers table: P1 to P3 with ffmpeg, P4
// with VLC and GStreamer on a range of one epoch, P5 and P5d with ffmpeg
// on a range across a rebuild. Each run is bounded by dvrPeer and killed
// with its process group. P5d is logged, not judged.
func TestDVRPeers(t *testing.T) {
	t.Parallel()
	m := dvrStart(t, dvrOpt{})
	sp := dvrCam(t)
	hookCreate(t, m.harness, sp)
	in := m.recorded(t, dvrName, 14*time.Second)
	multi := dvrCover(in.Oldest.Time(), in.Oldest.Time().Add(8*time.Second))
	one := m.oneEpoch(t, dvrName)
	// count is the frames of each track conform reads from u, as ffmpeg's
	// per-stream packets are compared with them.
	count := func(u string, resets bool) []int {
		c := dvrConform(t, u, true, resets, false)
		v, a := byTrack(c.Frames)
		var out []int
		for _, tr := range [](map[int][]media.Frame){v, a} {
			for _, frames := range tr {
				out = append(out, len(frames))
			}
		}
		return out
	}
	streams := func(p map[int]int) []int { return slices.Collect(maps.Values(p)) }

	t.Run("P1", func(t *testing.T) {
		ffmpeg := testpeer.Require(t, "ffmpeg", "http")
		u := m.dvrURL(dvrName, "index.m3u8", multi)
		n, stderr, err := dvrFFmpeg(t, ffmpeg, "-i", u, "-map", "0", "-c", "copy", "-f", "framecrc", "-")
		t.Logf("P1 %s: packets %v, exit %v, stderr %q", dvrVersion(t, ffmpeg), n, err, e2eShow(stderr))
		require.NoError(t, err, e2eShow(stderr))
		assert.ElementsMatch(t, count(u, false), streams(n), "the range's frames per track")
	})
	t.Run("P2", func(t *testing.T) {
		// ffmpeg's DASH demuxer, reading the video and the audio together,
		// stops one audio frame short of the end (8.0 and 6.1 alike); the
		// audio read alone (-map 0:a, or an MPD of the audio set alone) is
		// whole, and so are the same parts over HLS and as one MP4. So
		// the video and the audio alone must be whole, and the audio read
		// with the video at most one frame short.
		ffmpeg := testpeer.Require(t, "ffmpeg", "http")
		u := m.dvrURL(dvrName, "index.mpd", one)
		c := dvrConform(t, u, true, false, false)
		v, _ := byKind(c.Frames, media.KindVideo)
		a, _ := byKind(c.Frames, media.KindAudio)
		n, stderr, err := dvrFFmpeg(t, ffmpeg, "-i", u, "-map", "0", "-c", "copy", "-f", "framecrc", "-")
		t.Logf("P2 %s: packets %v, exit %v, stderr %q; the range has %d video and %d audio frames", dvrVersion(t, ffmpeg),
			n, err, e2eShow(stderr), len(v), len(a))
		require.NoError(t, err, e2eShow(stderr))
		assert.Equal(t, len(v), n[0], "every video frame (stream 0, the MPD's first set)")
		assert.InDelta(t, len(a), n[1], 1, "the audio read with the video (stream 1)")
		assert.LessOrEqual(t, n[1], len(a))
		na, stderr, err := dvrFFmpeg(t, ffmpeg, "-i", u, "-map", "0:a", "-c", "copy", "-f", "framecrc", "-")
		t.Logf("P2 audio alone: packets %v, exit %v, stderr %q", na, err, e2eShow(stderr))
		require.NoError(t, err, e2eShow(stderr))
		assert.Equal(t, map[int]int{0: len(a)}, na, "every audio frame, read alone")
	})
	t.Run("P3", func(t *testing.T) {
		ffmpeg := testpeer.Require(t, "ffmpeg", "http")
		u := m.dvrURL(dvrName, "index.m3u8", "delay=6")
		n, stderr, err := dvrFFmpeg(t, ffmpeg, "-t", "4", "-i", u, "-c", "copy", "-f", "framecrc", "-")
		t.Logf("P3 %s: packets %v, exit %v, stderr %q", dvrVersion(t, ffmpeg), n, err, e2eShow(stderr))
		require.NoError(t, err, e2eShow(stderr))
		assert.Positive(t, dvrSum(n), "frames received")
	})
	t.Run("P4", func(t *testing.T) {
		u := m.dvrURL(dvrName, "index.m3u8", one)
		c := dvrConform(t, u, true, false, false)
		v, _ := byKind(c.Frames, media.KindVideo)
		a, _ := byKind(c.Frames, media.KindAudio)
		t.Run("VLC", func(t *testing.T) {
			vlc := testpeer.VLC(t, "adaptive", "mp4", "avcodec")
			last, exited, log := dvrVLC(t, vlc, u)
			t.Logf("P4 %s: stats %+v at the last read, exited at the end %v; the range has %d video and %d audio frames; errors %q",
				vlc.Version(t), last, exited, len(v), len(a), dvrVLCErrors(log))
			assert.True(t, exited, "VLC reached the end and exited")
			assert.Positive(t, last.video, "video decoded")
			assert.Positive(t, last.audio, "audio decoded")
		})
		t.Run("GStreamer", func(t *testing.T) {
			gst := testpeer.GStreamer(t, hlsElements...)
			res := dvrGst(t, gst, u)
			t.Logf("P4 %s: buffers %v, exit %v, errors %q; the range has %d video and %d audio frames",
				gst.Version(t), res.counts(), res.exit, res.errLines, len(v), len(a))
			assert.NoError(t, res.exit, "gst-launch reached the end and exited")
			assert.NoError(t, res.check())
		})
	})

	in, at := m.rebuild(t, sp)
	q, end := dvrAcross(in, at)
	m.newestPast(t, dvrName, end.Add(time.Second))
	t.Run("P5", func(t *testing.T) {
		ffmpeg := testpeer.Require(t, "ffmpeg", "http")
		u := m.dvrURL(dvrName, "index.m3u8", q)
		n, stderr, err := dvrFFmpeg(t, ffmpeg, "-i", u, "-map", "0", "-c", "copy", "-f", "framecrc", "-")
		t.Logf("P5 %s: packets %v, exit %v, stderr %q", dvrVersion(t, ffmpeg), n, err, e2eShow(stderr))
		require.NoError(t, err, e2eShow(stderr))
		assert.ElementsMatch(t, count(u, true), streams(n), "both sessions' frames per track")
	})
	t.Run("P5d", func(t *testing.T) {
		ffmpeg := testpeer.Require(t, "ffmpeg", "http")
		u := m.dvrURL(dvrName, "index.mpd", q)
		n, stderr, err := dvrFFmpeg(t, ffmpeg, "-i", u, "-map", "0", "-c", "copy", "-f", "framecrc", "-")
		c := dvrConform(t, u, true, true, false)
		t.Logf("P5d %s: packets %v, exit %v, stderr %q; the range has %d frames in %d Periods", dvrVersion(t, ffmpeg),
			n, err, e2eShow(stderr), len(c.Frames), dvrPeriods(t, m.body(t, u)))
	})
}
