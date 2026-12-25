package e2e

import (
	"bytes"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// The live-edit scenarios prove R-E10 on the whole server, over its API: an
// input replaced under a running stream (passthrough, and a ladder with the
// real child), the asset lifecycle with a watermark refreshed while the stream
// runs, and no_fallback. They are on the server harness and the picture
// helpers.
//
// They count epochs, discontinuities and encoder opens, so their sources make
// none of their own: every stream reads an fxClip, a VOD file that loops but
// whose first paced pass outlasts the scenario, and every scenario ends with a
// check that its hubs hold the epochs its own edits account for and no other.

const (
	// A pixel is lit by a text watermark, whose glyphs are white in a black
	// border, when every channel is at least editLit and its row has a
	// pixel with no channel above editDark within editStroke pixels on
	// either side. The fixture's picture has bright pixels of its own
	// (where two colour bars meet, in its squares), but none between two
	// dark ones: no pixel of its 150 pictures is lit by this rule at
	// 240x180 or at 160x120.
	editLit    = 160
	editDark   = 90
	editStroke = 4
)

// editVideo is how many video frames a tap has recorded so far.
func editVideo(r *hubRecorder) int {
	return len(videoFrames(srvFrames(r)))
}

// TestLiveEditInputs is clause 1 of R-E10 on a passthrough stream: cam,
// every output on, reads clip A with a reader on every session output, the
// packager's samplers and a tap. An edit that replaces its inputs with
// clip B is applied in place: the hub goes to its second epoch and stays
// there, the generation is the same, no session ended and every session
// reader holds every hub frame once across the epoch change; the HLS
// playlist went on with exactly one discontinuity. A second edit adds A
// below the active input and changes nothing a reader sees.
func TestLiveEditInputs(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	a, b := fxClip(t, ffmpeg), fxClip(t, ffmpeg)
	require.NotEqual(t, a, b, "two clips, two URLs")
	m := serverWithStreams(t, "")
	cam := allOutputsSpec("cam", a)
	m.createStream(t, cam)

	// No segmented reader: assertSegmented needs a whole inner epoch of
	// a looping source. The playlist poller and the two samplers hold HLS
	// and DASH instead.
	r := openRow(t, m, "cam", outputRowOpt{segmented: []string{}, watch: stream.OutHLS})
	dash := m.watchPackager(stream.OutDASH, "cam")
	t.Cleanup(dash.end)
	playlist := watchPlaylist(m.url(stream.OutHLS, "cam"))
	t.Cleanup(playlist.end)
	tap := r.taps[0]
	before := m.status(t, "cam")
	endedBefore := srvEnded(t, m)

	// The guard: the source made no epoch of its own.
	time.Sleep(3 * time.Second)
	require.Len(t, srvEpochs(tap), 1, "epochs before the edit")

	cam.Inputs = []spec.Input{{URL: b}}
	putApplied(t, m, cam, "live")
	r.edited()
	st := m.status(t, "cam")
	assert.Equal(t, before.Generation, st.Generation, "the generation")
	assert.True(t, before.Since.Equal(st.Since), "since: %v, then %v", before.Since, st.Since)
	assert.Zero(t, st.Rebuilds, "rebuilds")
	epochsStay(t, tap, 2, 10*time.Second, "after the inputs were replaced")
	st = m.running(t, "cam")
	assert.EqualValues(t, 1, st.Switches, "input_switches")
	assert.Equal(t, 0, st.ActiveInput)
	text := m.fileText(t)
	assert.Contains(t, text, b, "the config file holds B")
	assert.NotContains(t, text, a, "the config file no longer holds A")

	// An input added below the active one.
	cam.Inputs = []spec.Input{{URL: b}, {URL: a}}
	putApplied(t, m, cam, "live")
	r.edited()
	time.Sleep(3 * time.Second)
	require.Len(t, srvEpochs(tap), 2, "epochs after an input was added below the active one")
	st = m.status(t, "cam")
	assert.Equal(t, before.Generation, st.Generation, "the generation")
	assert.True(t, before.Since.Equal(st.Since), "since: %v, then %v", before.Since, st.Since)
	assert.Zero(t, st.Rebuilds+st.Restarts, "rebuilds and restarts")
	assert.EqualValues(t, 1, st.Switches, "input_switches")
	assert.Len(t, st.Inputs, 2)

	// The media sequence goes on once the window is full.
	pollUntil(t, serverWait, playlist.slid, "the HLS window slides")

	// The one counter the first edit moves itself: the switch to B.
	r.base["input_switches"] = 1
	playlist.end()
	dash.end()
	// Read last, just before the row ends the stream: it covers the whole
	// run.
	assert.Equal(t, endedBefore, srvEnded(t, m), "no openstreamer_output_sessions_ended_total series moved")
	r.end(t)
	assertUninterrupted(t, r)
	t.Run("dash packager", dash.check)
	playlist.check(t, 1)
	assert.Len(t, epochs(r.hubs[0]), 2, "the hub's epochs from the tap's start to the stream's end: the one edit that changed the source")
}

// editChild requires a status with a running transcoder and returns its
// pid and spawns.
func editChild(t *testing.T, st stream.Status) (pid int, spawns uint64) {
	t.Helper()
	require.NotNil(t, st.Transcoder, "the status has a transcoder")
	require.NotZero(t, st.Transcoder.PID, "the transcoder's pid")
	return st.Transcoder.PID, st.Transcoder.Spawns
}

// TestLiveEditInputsLadder is invariant 3 under the real child: cam
// reads clip A through one x264 rung. Replacing its inputs with clip B is
// applied in place and the child is the same process: the rendition's hub
// goes to its second epoch and stays there, and an HTTP-TS reader of the
// rendition that was reading before the edit reads on across it, without a
// violation.
func TestLiveEditInputsLadder(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	a, b := fxClip(t, ffmpeg), fxClip(t, ffmpeg)
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	cam := srvLadder(a, 180)
	m.createStream(t, cam)
	m.running(t, "cam")
	tap := m.tap(t, "cam_180")
	pollUntil(t, serverWait, func() bool { return editVideo(tap) > 0 }, "cam_180 has video")
	reader := rawHTTP(m.url(stream.OutHTTPTS, "cam_180"))
	subscribers := func() float64 { return m.metric(t, "openstreamer_hub_subscribers", "name", "cam_180") }
	pollUntil(t, serverWait, func() bool { return subscribers() == 2 }, "the tap and the reader are on cam_180's hub")
	time.Sleep(2 * time.Second)
	require.Len(t, srvEpochs(tap), 1, "epochs before the edit")
	before := m.status(t, "cam")
	pid, spawns := editChild(t, before)

	cam.Inputs = []spec.Input{{URL: b}}
	putApplied(t, m, cam, "live")
	edited := time.Now()
	epochsStay(t, tap, 2, 15*time.Second, "after the inputs were replaced")
	sleepUntil(edited.Add(3 * time.Second))
	select {
	case res := <-reader:
		require.Fail(t, "the HTTP-TS reader of cam_180 ended", "%d bytes, error %v", len(res.b), e2eShow(res.err))
	default:
	}
	assert.EqualValues(t, 2, subscribers(), "the reader is still on the hub")
	st := m.running(t, "cam")
	nowPID, nowSpawns := editChild(t, st)
	assert.Equal(t, pid, nowPID, "the child is the same process")
	assert.Equal(t, spawns, nowSpawns, "spawns")
	assert.Zero(t, st.Transcoder.Exits, "exits")
	assert.Equal(t, before.Generation, st.Generation, "the generation")
	assert.Zero(t, st.Rebuilds+st.Restarts, "rebuilds and restarts")
	assert.EqualValues(t, 1, st.Switches, "input_switches")

	m.del(t, "cam")
	got := waitRawResult(t, reader)
	c := conformBytes(t, got)
	assert.Empty(t, c.Violations, "the capture of cam_180's HTTP-TS")
	// TS never signals a hub epoch, for any stream: the hub's stream time
	// is continuous across one, and the output goes on in it. So the
	// capture is one run, whose largest video DTS step, the one at the
	// epoch change included, is under 1 s; it is held to the hub's two
	// epochs frame for frame below.
	assert.Zero(t, tsGaps(t, got), "resumes after loss")
	captured, _ := byKind(tsFrames(t, got), media.KindVideo)
	require.NotEmpty(t, captured, "video in the capture")
	var step int64
	for i := 1; i < len(captured); i++ {
		step = max(step, captured[i].DTS-captured[i-1].DTS)
	}
	t.Logf("the capture's largest video DTS step: %d ticks over %d frames", step, len(captured))
	assert.Less(t, step, int64(media.ClockRate), "the capture's largest video DTS step: continuous across the epoch change")
	select {
	case <-tap.done:
	case <-time.After(serverWait):
		require.Fail(t, "the tap did not end with the stream")
	}
	frames := stepFrames(tap.wait(t, "the tap of cam_180"))
	assert.Len(t, epochs(frames), 2, "the rendition hub's epochs from the tap's start to the stream's end")
	assertTSMatchesHub(t, frames, tsFrames(t, got))
}

// editPNG is a 64×64 opaque PNG of one colour, as magentaPNG is.
func editPNG(c color.NRGBA) []byte {
	img := image.NewNRGBA(image.Rect(0, 0, 64, 64))
	for y := range 64 {
		for x := range 64 {
			img.SetNRGBA(x, y, c)
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		panic(err) // an in-memory encode of a valid image does not fail
	}
	return b.Bytes()
}

// litWidth is the width of the bounding box of the pixels a text
// watermark lit (see editLit) in the upper 30 % of img, which a text of
// 20 % at the top left lies in, over img's whole width; 0 when none is lit.
func litWidth(img image.Image) int {
	bd := img.Bounds()
	at := func(x, y int) color.NRGBA { return color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA) }
	dark := func(x, y int) bool {
		if x < bd.Min.X || x >= bd.Max.X {
			return false
		}
		c := at(x, y)
		return max(c.R, c.G, c.B) <= editDark
	}
	lo, hi := bd.Max.X, bd.Min.X-1
	for y := bd.Min.Y; y < bd.Min.Y+bd.Dy()*30/100; y++ {
		for x := bd.Min.X; x < bd.Max.X; x++ {
			if c := at(x, y); min(c.R, c.G, c.B) < editLit {
				continue
			}
			var left, right bool
			for k := 1; k <= editStroke; k++ {
				left, right = left || dark(x-k, y), right || dark(x+k, y)
			}
			if left && right {
				lo, hi = min(lo, x), max(hi, x)
			}
		}
	}
	if hi < lo {
		return 0
	}
	return hi - lo + 1
}

// editRung is one rung of TestLiveEditAssets: its tap, and the last GOP whose
// first picture was decoded.
type editRung struct {
	name   string
	tap    *hubRecorder
	ffmpeg string
	seen   int64 // the PTS of the last keyframe decoded, -1 before the first
	img    image.Image
}

// picture decodes the first picture of the rung's latest GOP; fresh is
// false when it is the GOP of the call before, whose picture is returned
// again.
func (r *editRung) picture(t *testing.T) (img image.Image, fresh bool) {
	t.Helper()
	video := videoFrames(srvFrames(r.tap))
	last := len(video) - 1
	for last >= 0 && !video[last].Key {
		last--
	}
	if last < 0 {
		return nil, false
	}
	if r.img != nil && video[last].PTS == r.seen {
		return r.img, false
	}
	r.seen, r.img = video[last].PTS, firstPicture(t, r.ffmpeg, video[last:])
	return r.img, true
}

// until waits, for at most d, for a GOP of the rung whose first picture
// satisfies ok, and returns the picture.
func (r *editRung) until(t *testing.T, d time.Duration, ok func(image.Image) bool, format string, args ...any) image.Image {
	t.Helper()
	var img image.Image
	pollUntil(t, d, func() bool {
		var fresh bool
		img, fresh = r.picture(t)
		if img == nil {
			return false
		}
		if !ok(img) {
			if fresh {
				cr, cg, cb := markRegion(img, picture.TopLeft, markPct)
				t.Logf("%s: the GOP at PTS %d: mark region %.0f,%.0f,%.0f, lit width %d", r.name, r.seen, cr, cg, cb, litWidth(img))
			}
			return false
		}
		return true
	}, "%s: "+format, append([]any{r.name}, args...)...)
	return img
}

// editNear reports whether a mark region's colour is within markTol of
// want on every channel.
func editNear(img image.Image, want [3]float64) bool {
	r, g, b := markRegion(img, picture.TopLeft, markPct)
	return math.Abs(r-want[0]) <= markTol && math.Abs(g-want[1]) <= markTol && math.Abs(b-want[2]) <= markTol
}

// assetPut decodes the answer to an upload, whose three lists must be
// there: [] when empty, never null.
func assetPut(t *testing.T, r apiResp) api.AssetPut {
	t.Helper()
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(r.body, &raw), "%s", e2eShow(r.body))
	for _, k := range []string{"used_by", "refreshed", "retried"} {
		require.Contains(t, raw, k, "%s", e2eShow(r.body))
		assert.True(t, bytes.HasPrefix(raw[k], []byte("[")), "%s is a list: %s", k, raw[k])
	}
	var res api.AssetPut
	require.NoError(t, json.Unmarshal(r.body, &res), "%s", e2eShow(r.body))
	return res
}

// TestLiveEditAssets is clause 2 of R-E10 and the live watermark edit, on one
// server with an assets directory and the real child: cam reads a clip
// through two x264 rungs with a text watermark. An image is uploaded, named
// by the watermark, replaced (which redraws it on the running stream with
// no stream PUT), refused a delete while it is named, and deleted once it
// is not; a font asset widens a text. Every picture is checked on both
// rungs, and from start to end the child, the generation and the epoch of
// both rendition hubs are the same.
func TestLiveEditAssets(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	font, err := os.ReadFile(filepath.Join("..", "..", "testdata", "fixtures", "fonts", "DejaVuSansMono.ttf"))
	require.NoError(t, err)
	m, assetsDir := serverWithTranscoder(t, bin, true, server.Options{})
	viewer := m.as(viewerUser, viewerPW)
	cam := srvLadder(fxClip(t, ffmpeg), 180, 120)
	cam.Transcode.Watermark = &spec.Watermark{Text: "M5B1"}
	m.createStream(t, cam)
	first := m.running(t, "cam")
	rungs := []*editRung{
		{name: "cam_180", tap: m.tap(t, "cam_180"), ffmpeg: ffmpeg, seen: -1},
		{name: "cam_120", tap: m.tap(t, "cam_120"), ffmpeg: ffmpeg, seen: -1},
	}
	var pid int
	var spawns uint64
	// same requires the child, the generation and the rendition hubs'
	// epochs that the scenario started with.
	same := func(step string) {
		t.Helper()
		st := m.status(t, "cam")
		nowPID, nowSpawns := editChild(t, st)
		require.Equal(t, pid, nowPID, "%s: the child is the same process", step)
		require.Equal(t, spawns, nowSpawns, "%s: spawns", step)
		require.Equal(t, first.Generation, st.Generation, "%s: the generation", step)
		require.Zero(t, st.Rebuilds+st.Restarts, "%s: rebuilds and restarts", step)
		require.Empty(t, st.LastError, "%s: last_error", step)
		for _, r := range rungs {
			require.Len(t, srvEpochs(r.tap), 1, "%s: %s: epochs", step, r.name)
		}
	}
	// each waits, for at most d in all, for a GOP of every rung whose
	// first picture satisfies ok, and returns the pictures.
	each := func(d time.Duration, ok func(i int, img image.Image) bool, format string, args ...any) []image.Image {
		t.Helper()
		by := time.Now().Add(d)
		out := make([]image.Image, len(rungs))
		for i, r := range rungs {
			out[i] = r.until(t, max(time.Until(by), 0), func(img image.Image) bool { return ok(i, img) }, format, args...)
		}
		return out
	}

	// 1. The plain text, in the embedded font.
	dejavu := each(serverWait, func(_ int, img image.Image) bool { return litWidth(img) > 0 }, "the text M5B1 is drawn")
	pid, spawns = editChild(t, m.status(t, "cam"))
	for i, r := range rungs {
		ok, c := marked(dejavu[i], picture.TopLeft)
		require.False(t, ok, "%s: no image mark yet: %v", r.name, c)
		// Four glyphs of the default 5 %: narrower than eight i's of 20 %
		// in either font, which step 6 measures.
		t.Logf("%s: lit width of M5B1 in the embedded font: %d", r.name, litWidth(dejavu[i]))
	}
	same("1")

	// 2. The upload: an editor's, and a viewer may read it.
	res := srvAsset(t, viewer, http.MethodPut, "logo.png", magentaPNG())
	require.Equal(t, http.StatusForbidden, res.code, "a viewer's upload: %s", e2eShow(res.body))
	res = srvAsset(t, m, http.MethodPut, "logo.png", magentaPNG())
	require.Equal(t, http.StatusCreated, res.code, "the editor's upload: %s", e2eShow(res.body))
	put := assetPut(t, res)
	assert.Equal(t, "logo.png", put.Name)
	assert.Equal(t, "image", put.Kind)
	assert.Empty(t, put.UsedBy, "used_by")
	assert.Empty(t, put.Refreshed, "refreshed")
	assert.Empty(t, put.Retried, "retried")
	res = srvAsset(t, viewer, http.MethodGet, "logo.png", nil)
	require.Equal(t, http.StatusOK, res.code, "a viewer's download")
	assert.Equal(t, magentaPNG(), res.body, "the bytes")
	same("2")

	// 3. The watermark names the image.
	cam.Transcode.Watermark = &spec.Watermark{Image: "logo.png", SizePct: markPct}
	putApplied(t, m, cam, "live")
	each(10*time.Second, func(_ int, img image.Image) bool { ok, _ := marked(img, picture.TopLeft); return ok },
		"the magenta mark is drawn within 10 s of the edit")
	same("3")

	// 4. New bytes under the same name: the running stream redraws, with
	// no stream PUT.
	res = srvAsset(t, m, http.MethodPut, "logo.png", editPNG(color.NRGBA{0, 255, 0, 255}))
	require.Equal(t, http.StatusOK, res.code, "the second upload: %s", e2eShow(res.body))
	put = assetPut(t, res)
	assert.Equal(t, []string{"cam"}, put.UsedBy, "used_by")
	assert.Equal(t, []stream.Refreshed{{Stream: "cam", OK: true}}, put.Refreshed, "refreshed")
	assert.Empty(t, put.Retried, "retried")
	each(10*time.Second, func(_ int, img image.Image) bool { return editNear(img, [3]float64{0, 255, 0}) },
		"the mark is green within 10 s of the upload")
	same("4")

	// 5. An asset a stream names is not deleted.
	res = srvAsset(t, m, http.MethodDelete, "logo.png", nil)
	require.Equal(t, http.StatusConflict, res.code, "DELETE of an asset in use: %s", e2eShow(res.body))
	code, errs := srvError(t, res)
	assert.Equal(t, "asset_in_use", code)
	assert.Equal(t, []string{"cam"}, errs)
	assert.NotContains(t, string(res.body), assetsDir, "the assets directory in the asset_in_use answer")
	status, body := viewer.get(t, "/api/v1/assets")
	require.Equal(t, http.StatusOK, status, "%s", e2eShow(body))
	var list struct {
		Assets []api.Asset `json:"assets"`
	}
	require.NoError(t, json.Unmarshal(body, &list), "%s", e2eShow(body))
	require.Len(t, list.Assets, 1, "%s", e2eShow(body))
	assert.Equal(t, "logo.png", list.Assets[0].Name)
	assert.Equal(t, []string{"cam"}, list.Assets[0].UsedBy)
	same("5")

	// 6. A font asset: the transcoder probed it, and eight i's are wider
	// in a monospaced font.
	res = srvAsset(t, m, http.MethodPut, "mono.ttf", font)
	require.Equal(t, http.StatusCreated, res.code, "the font's upload: %s", e2eShow(res.body))
	assert.Equal(t, "font", assetPut(t, res).Kind)
	cam.Transcode.Watermark = &spec.Watermark{Text: "iiiiiiii", Font: "mono.ttf", SizePct: 20}
	putApplied(t, m, cam, "live")
	// The first picture that has a text and no green mark is the mono one:
	// the watermark changes between two pictures.
	mono := each(10*time.Second, func(_ int, img image.Image) bool {
		return !editNear(img, [3]float64{0, 255, 0}) && litWidth(img) > 0
	}, "the text is drawn in the font within 10 s of the edit")
	same("6: the font")
	cam.Transcode.Watermark = &spec.Watermark{Text: "iiiiiiii", SizePct: 20}
	putApplied(t, m, cam, "live")
	sans := each(10*time.Second, func(i int, img image.Image) bool {
		w := litWidth(img)
		return w > 0 && float64(litWidth(mono[i])) >= 1.5*float64(w)
	}, "the text with the font is at least 1.5 times as wide as without it, within 10 s of the edit")
	for i, r := range rungs {
		t.Logf("%s: lit width: %d with mono.ttf, %d with the embedded font", r.name, litWidth(mono[i]), litWidth(sans[i]))
	}
	same("6: the embedded font")

	// 7. No stream names them now.
	for _, name := range []string{"logo.png", "mono.ttf"} {
		res = srvAsset(t, m, http.MethodDelete, name, nil)
		require.Equal(t, http.StatusNoContent, res.code, "DELETE %s: %s", name, e2eShow(res.body))
	}

	// 8. What is not an asset.
	res = srvAsset(t, m, http.MethodPut, "evil.png", []byte("<!DOCTYPE html><html><script>alert(1)</script></html>"))
	require.Equal(t, http.StatusUnprocessableEntity, res.code, "an HTML body as a PNG: %s", e2eShow(res.body))
	code, _ = srvError(t, res)
	assert.Equal(t, "invalid_asset", code)
	assert.NotContains(t, string(res.body), assetsDir, "the assets directory in the invalid_asset answer")
	res = srvAsset(t, m, http.MethodPut, "..%2Fx.png", magentaPNG())
	require.Equal(t, http.StatusNotFound, res.code, "a name with a path: %s", e2eShow(res.body))
	assert.Empty(t, editNames(t, assetsDir), "the assets directory")
	assert.Equal(t, []string{"assets", "openstreamer.yaml"}, editNames(t, filepath.Dir(assetsDir)), "the assets directory's parent")
	status, body = m.get(t, "/api/v1/assets")
	require.Equal(t, http.StatusOK, status)
	assert.JSONEq(t, `{"assets":[]}`, string(body))
	same("8")

	m.del(t, "cam")
	for _, r := range rungs {
		select {
		case <-r.tap.done:
		case <-time.After(serverWait):
			require.Fail(t, "a tap did not end with the stream", r.name)
		}
		assert.Len(t, epochs(stepFrames(r.tap.wait(t, "the tap of "+r.name))), 1,
			"%s: the hub's epochs from the tap's start to the stream's end: no edit here changes the epoch", r.name)
	}
}

// editNames are the names of a directory's entries, sorted.
func editNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// volumeRE is the mean level that ffmpeg's volumedetect prints.
var volumeRE = regexp.MustCompile(`mean_volume: (-?[0-9.]+) dB`)

// TestLiveEditGainAndMargins edits the audio's gain and the watermark's
// margins of a running stream. One that plays an output hears the audio 12
// dB quieter and sees the mark at its new place, while the child, the
// generation and the epoch stay the same, and one that connected before the
// edits is still served. The rendition that writes b_frames 0 has no
// B-frames, the one that writes none has them, and the API shows both as
// they were written.
func TestLiveEditGainAndMargins(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg, ffprobe := testpeer.Require(t, "ffmpeg"), testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, true, server.Options{})
	res := srvAsset(t, m, http.MethodPut, "logo.png", magentaPNG())
	require.Equal(t, http.StatusCreated, res.code, "the upload: %s", e2eShow(res.body))
	cam := srvLadder(fxClip(t, ffmpeg), 240, 180)
	cam.Transcode.Audio = nil
	cam.Transcode.Renditions[0].BFrames = new(0)
	cam.Transcode.Watermark = &spec.Watermark{Image: "logo.png", SizePct: markPct, Position: "br"}
	m.createStream(t, cam)
	first := m.running(t, "cam")

	code, body := m.get(t, "/api/v1/streams/cam")
	require.Equal(t, http.StatusOK, code)
	assert.Equal(t, 1, strings.Count(string(body), `"b_frames":0`), "%s", e2eShow(body))
	assert.Equal(t, 1, strings.Count(string(body), `"b_frames"`), "%s", e2eShow(body))

	rung := &editRung{name: "cam_240", tap: m.tap(t, "cam_240"), ffmpeg: ffmpeg, seen: -1}
	rung.until(t, serverWait, func(img image.Image) bool {
		ok, _ := marked(img, picture.BottomRight)
		return ok
	}, "the mark is in its corner")
	pid, spawns := editChild(t, m.status(t, "cam"))
	url := m.live("cam_240") + "stream.ts"
	assert.Zero(t, probeRendition(t, ffprobe, url).BFrames, "has_b_frames of b_frames 0")
	assert.NotZero(t, probeRendition(t, ffprobe, m.live("cam_180")+"stream.ts").BFrames, "has_b_frames of no b_frames")

	// volume is the mean level of 2 s of the output.
	volume := func() float64 {
		r := execFor(t, time.Minute, ffmpeg, "-hide_banner", "-nostdin", "-i", url, "-vn", "-t", "2", "-af", "volumedetect", "-f", "null", "-")
		require.NoError(t, r.err, "%s", e2eShow(r.stderr))
		sub := volumeRE.FindStringSubmatch(r.stderr)
		require.NotNil(t, sub, "%s", e2eShow(r.stderr))
		db, err := strconv.ParseFloat(sub[1], 64)
		require.NoError(t, err)
		return db
	}
	before := volume()
	cam.Transcode.Audio = &spec.Audio{GainDB: -12}
	putApplied(t, m, cam, "live")
	var after float64
	pollUntil(t, serverWait, func() bool {
		after = volume()
		return math.Abs(before-12-after) <= 0.5
	}, "the output is 12 dB quieter than %.1f dB", before)
	t.Logf("mean level: %.1f dB, then %.1f dB", before, after)

	// 25 % of 320 and 50 % of 240 pixels from the bottom right corner.
	cam.Transcode.Watermark.MarginXPct, cam.Transcode.Watermark.MarginYPct = new(25.0), new(50.0)
	putApplied(t, m, cam, "live")
	rung.until(t, serverWait, func(img image.Image) bool {
		size := img.Bounds().Size()
		side := size.X * markPct / 100
		ok, _ := isMark(regionAt(img, size.X*3/4-side, size.Y/2-side, side))
		old, _ := marked(img, picture.BottomRight)
		return ok && !old
	}, "the mark is at its margins")

	st := m.status(t, "cam")
	nowPID, nowSpawns := editChild(t, st)
	assert.Equal(t, pid, nowPID, "the child is the same process")
	assert.Equal(t, spawns, nowSpawns, "spawns")
	assert.Equal(t, first.Generation, st.Generation, "the generation")
	assert.Empty(t, st.LastError)
	assert.Len(t, srvEpochs(rung.tap), 1, "epochs")
	select {
	case <-rung.tap.done:
		assert.Fail(t, "a player of before the edits was cut off")
	default:
	}

	// What does not fit is refused, and names its key.
	cam.Transcode.Watermark.Position = "c"
	body, err := json.Marshal(cam)
	require.NoError(t, err)
	res = m.do(t, http.MethodPut, "/api/v1/streams/cam", body, "Content-Type", "application/json")
	assert.Equal(t, http.StatusUnprocessableEntity, res.code)
	assert.Contains(t, string(res.body), "transcode.watermark.margin_x_pct: the centre takes no margin")
}

// TestLiveEditNoFallback is clause 3 of R-E10: cam has an NVENC rung with
// no_fallback and a second, software rung, on a server whose children
// cannot open NVENC. The ladder is refused as a whole and tried again: the
// refusals are counted and said, nothing falls back, neither rung delivers
// a video frame, and the source and a second stream of the server run on.
// Without no_fallback the stream is rebuilt, the NVENC rung falls back to
// x264 and both rungs deliver.
//
// NVENC is hidden from the children with CUDA_VISIBLE_DEVICES= in
// server.Options.TranscoderEnv (ruling F5, verified in Task 5): where there
// is no device it changes nothing, and on a GPU host no NVENC session is
// opened.
func TestLiveEditNoFallback(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{TranscoderEnv: []string{"CUDA_VISIBLE_DEVICES="}})
	cam := spec.Stream{
		Name:   "cam",
		Inputs: []spec.Input{{URL: fxClip(t, ffmpeg)}},
		Transcode: &spec.Transcode{
			Renditions: []spec.Rendition{
				{Label: "hi", Height: 180, BitrateKbps: 400, Encoder: "nvenc", NoFallback: true},
				{Label: "lo", Height: 120, BitrateKbps: 200},
			},
			Audio: &spec.Audio{Copy: true},
		},
		Outputs: &spec.Outputs{HTTPTS: true},
	}
	other := spec.Stream{Name: "other", Inputs: []spec.Input{{URL: fxClip(t, ffmpeg)}}, Outputs: &spec.Outputs{HTTPTS: true}}
	m.createStream(t, cam)
	m.createStream(t, other)
	m.running(t, "cam")
	source := m.tap(t, "cam")
	served := []string{"cam_hi", "cam_lo"}
	taps := map[string]*hubRecorder{}
	for _, name := range served {
		taps[name] = m.tap(t, name)
	}

	const (
		refusals  = "openstreamer_transcoder_encoder_refusals_total"
		fallbacks = "openstreamer_transcoder_encoder_fallbacks_total"
	)
	var st stream.Status
	pollUntil(t, 20*time.Second, func() bool {
		n := m.metric(t, refusals, "stream", "cam")
		st = m.status(t, "cam")
		return n >= 2 && st.Transcoder != nil && float64(st.Transcoder.EncoderRefusals) == n &&
			m.metric(t, refusals, "stream", "cam") == n
	}, "at least 2 refusals, the same in the metric and the status")
	t.Logf("refused: %+v, last_error %q", *st.Transcoder, st.LastError)
	assert.Zero(t, m.metric(t, fallbacks, "stream", "cam"), "nothing fell back")
	assert.Zero(t, st.Transcoder.EncoderFallbacks, "the status' encoder_fallbacks")
	assert.True(t, strings.HasPrefix(st.LastError, "transcoder: "), "last_error: %q", st.LastError)
	assert.Contains(t, st.LastError, "no_fallback", "last_error")
	assert.Equal(t, "running", st.State, "the source is running")
	assert.EqualValues(t, 1, st.Generation, "the generation: a refusal does not rebuild the stream")
	for _, name := range served {
		assert.Zero(t, editVideo(taps[name]), "%s: video frames while the ladder is refused", name)
	}
	n := len(srvFrames(source))
	pollUntil(t, 5*time.Second, func() bool { return len(srvFrames(source)) > n+25 }, "copy://cam delivers")
	m.running(t, "other")
	m.fresh(t, stream.OutHTTPTS, "other")
	require.Len(t, srvEpochs(source), 1, "the source hub's epochs while the ladder is refused")

	// Without no_fallback the rung falls back.
	cam.Transcode.Renditions[0].NoFallback = false
	putApplied(t, m, cam, "rebuild")
	select {
	case <-source.done:
	case <-time.After(serverWait):
		require.Fail(t, "the tap of cam did not end with the generation")
	}
	assert.Len(t, epochs(stepFrames(source.wait(t, "the tap of cam"))), 1, "the first generation's source hub: epochs")
	for _, name := range served {
		select {
		case <-taps[name].done:
		case <-time.After(serverWait):
			require.Fail(t, "a tap did not end with the generation", name)
		}
		assert.Zero(t, editVideo(taps[name]), "%s: video frames of the refused generation", name)
	}
	m.running(t, "cam")
	source = m.tap(t, "cam")
	for _, name := range served {
		taps[name] = m.tap(t, name)
	}
	pollUntil(t, 20*time.Second, func() bool {
		for _, name := range served {
			if editVideo(taps[name]) == 0 {
				return false
			}
		}
		return m.metric(t, fallbacks, "stream", "cam") >= 1
	}, "both rungs deliver and the NVENC rung fell back")
	for _, name := range served {
		select {
		case <-taps[name].done:
			require.Fail(t, "a tap of the second generation ended", name)
		default:
		}
	}
	st = m.status(t, "cam")
	require.NotNil(t, st.Transcoder)
	t.Logf("rebuilt: %+v, last_error %q", *st.Transcoder, st.LastError)
	assert.EqualValues(t, 2, st.Generation)
	assert.EqualValues(t, 1, st.Rebuilds)
	assert.GreaterOrEqual(t, st.Transcoder.EncoderFallbacks, uint64(1), "the status' encoder_fallbacks")
	m.fresh(t, stream.OutHTTPTS, "cam_hi")
	m.fresh(t, stream.OutHTTPTS, "cam_lo")
	assert.Len(t, srvEpochs(source), 1, "the second generation's source hub: epochs")
	// A respawned child builds its encoders again, which is an epoch of
	// its own: the count is held only for a child that was not respawned.
	if st.Transcoder.Spawns == 1 && st.Transcoder.Exits == 0 {
		assert.Len(t, srvEpochs(taps["cam_hi"]), 1, "cam_hi: epochs, with a child that was not respawned")
	} else {
		t.Logf("cam_hi: epochs %v not held to 1: the child was respawned (%+v)", srvEpochs(taps["cam_hi"]), *st.Transcoder)
	}
}
