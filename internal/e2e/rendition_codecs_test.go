package e2e

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// The codecs of a ladder: H.265 and AV1 renditions, and the profiles and
// levels of H.264, asked for over the API and read back from every output
// with ffprobe; a ladder that sends AV1 to an output that cannot carry it is
// refused.

// independent is the tag that says every segment starts with a picture that
// needs no other.
const independent = "#EXT-X-INDEPENDENT-SEGMENTS"

// codecsCam is cam reading the fixture through the rungs, with the audio
// encoded, every output on and a recording.
func codecsCam(t *testing.T, rungs ...spec.Rendition) spec.Stream {
	t.Helper()
	cam := allOutputsSpec("cam", fixtureSource(t))
	cam.Transcode = &spec.Transcode{Renditions: rungs}
	cam.DVR = &spec.DVR{RetentionHours: 1}
	return cam
}

// cmafListed waits until the fMP4 playlist of the first variant of served
// lists n segments: a served name whose rendition the MPEG-TS form leaves
// out has no hls/ playlist for listed to wait on.
func (m *harness) cmafListed(t *testing.T, served string, n int) { //nolint:unparam // any served name; the AV1 scenarios' is cam_av
	t.Helper()
	pollUntil(t, serverWait, func() bool {
		r := m.mediaGet(t, m.live(served)+"cmaf/master.m3u8")
		if r.code != http.StatusOK {
			return false
		}
		pl := m.mediaGet(t, m.live(served)+"cmaf/"+firstURI(r.body))
		return pl.code == http.StatusOK && bytes.Count(pl.body, []byte("#EXTINF")) >= n
	}, "%s's fMP4 playlist lists %d segments", served, n)
}

// requireIndependent requires the tag in each playlist at the URLs.
func requireIndependent(t *testing.T, urls ...string) {
	t.Helper()
	for _, u := range urls {
		assert.Contains(t, string(get(t, u)), independent, "%s", e2eScrub(u))
	}
}

// dvrPlaylists are the URLs of the DVR's time-shifted master of name and of
// every media playlist it lists.
func (m *dvrHarness) dvrPlaylists(t *testing.T, name string) []string {
	t.Helper()
	variants, audio := m.master(t, name, "")
	urls := make([]string, 0, 1+len(variants)+len(audio))
	urls = append(urls, m.dvrURL(name, "index.m3u8", ""))
	for _, f := range append(variants, audio...) {
		urls = append(urls, m.dvrURL(name, f, ""))
	}
	return urls
}

// TestRenditionCodecsHEVC encodes two H.265 renditions, 8-bit Main and
// 10-bit Main 10 at level 4.1, with every output on and a recording. Every
// output carries H.265 at the rendition's size; the fMP4 form tags it hvc1
// with the profile, the bit depth and the level asked for; and every HLS
// playlist of the encoded renditions, the recording's included, says that
// each segment starts on a picture that needs no other.
func TestRenditionCodecsHEVC(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffprobe := testpeer.Require(t, "ffprobe", "srt")
	m := dvrStart(t, dvrOpt{transcoder: bin})
	cam := codecsCam(t,
		spec.Rendition{Label: "main", Codec: "h265", Width: 640, Height: 360, BitrateKbps: 600},
		spec.Rendition{Label: "main10", Codec: "h265", Profile: "main10", Level: "4.1", Width: 640, Height: 360, BitrateKbps: 600})
	m.createStream(t, cam)

	for _, w := range []struct {
		served, profile, pixFmt string
		level                   int // 0: the encoder's choice
	}{
		{"cam_main", "Main", "yuv420p", 0},
		{"cam_main10", "Main 10", "yuv420p10le", 123},
	} {
		t.Run(w.served, func(t *testing.T) {
			t.Parallel()
			m.listed(t, w.served, 2)
			p := probeRendition(t, ffprobe, m.live(w.served)+"cmaf/master.m3u8")
			assert.Equal(t, "hevc", p.Codec, "cmaf: the codec")
			assert.Equal(t, "hvc1", p.Tag, "cmaf: the sample entry")
			assert.Equal(t, w.profile, p.Profile, "cmaf: the profile")
			assert.Equal(t, w.pixFmt, p.PixFmt, "cmaf: the pixel format")
			if w.level != 0 {
				assert.Equal(t, w.level, p.Level, "cmaf: general_level_idc")
			}
			for _, out := range []struct{ name, url string }{
				{"hls ts", m.url(stream.OutHLS, w.served)},
				{"dash", m.url(stream.OutDASH, w.served)},
				{"http-ts", m.url(stream.OutHTTPTS, w.served)},
				{"rtmp", m.url(stream.OutRTMP, w.served)},
				{"rtsp", m.url(stream.OutRTSP, w.served)},
				{"srt", m.url(stream.OutSRT, w.served)},
			} {
				p := probeRendition(t, ffprobe, out.url)
				assert.Equal(t, "hevc", p.Codec, "%s: the codec", out.name)
				assert.Equal(t, []int{640, 360}, []int{p.Width, p.Height}, "%s: the size", out.name)
			}
			requireIndependent(t, append(cmafPlaylists(t, m.live(w.served)), m.live(w.served)+"cmaf/master.m3u8")...)
		})
	}
	t.Run("recording", func(t *testing.T) {
		t.Parallel()
		m.recorded(t, "cam", 6*time.Second)
		p := probeRendition(t, ffprobe, m.dvrURL("cam", "index.m3u8", ""))
		assert.Equal(t, "hevc", p.Codec, "the recording: the codec")
		assert.Equal(t, []int{640, 360}, []int{p.Width, p.Height}, "the recording: the size")
		requireIndependent(t, m.dvrPlaylists(t, "cam")...)
	})
}

// TestRenditionCodecsAV1 encodes an AV1 rendition beside an H.264 one, with
// the outputs that carry AV1 and a recording. The fMP4 form, DASH, RTMP and
// the recording carry it; the MPEG-TS form of HLS leaves it out, so the
// presentation's hls/ lists the H.264 rendition alone and the AV1
// rendition's own hls/ is 404. The master's CODECS of each rendition is the
// status's.
func TestRenditionCodecsAV1(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffprobe := testpeer.Require(t, "ffprobe")
	m := dvrStart(t, dvrOpt{transcoder: bin})
	cam := codecsCam(t,
		spec.Rendition{Label: "avc", Height: 240, BitrateKbps: 500},
		spec.Rendition{Label: "av", Codec: "av1", Width: 640, Height: 360, BitrateKbps: 600})
	cam.Outputs = &spec.Outputs{HLS: true, DASH: true, RTMP: true}
	m.createStream(t, cam)
	m.listed(t, "cam", 2)
	m.cmafListed(t, "cam_av", 2)

	p := probeRendition(t, ffprobe, m.live("cam_av")+"cmaf/master.m3u8")
	assert.Equal(t, "av1", p.Codec, "cmaf: the codec")
	assert.Equal(t, "av01", p.Tag, "cmaf: the sample entry")
	assert.Equal(t, "Main", p.Profile, "cmaf: the profile")
	assert.Equal(t, []int{640, 360}, []int{p.Width, p.Height}, "cmaf: the size")
	requireIndependent(t, append(cmafPlaylists(t, m.live("cam_av")), m.live("cam_av")+"cmaf/master.m3u8")...)
	requireIndependent(t, append(cmafPlaylists(t, m.live("cam")), m.live("cam")+"cmaf/master.m3u8")...)

	ts := multivariant(t, m.url(stream.OutHLS, "cam"))
	require.Len(t, ts.Variants, 1, "hls/ of the presentation: the H.264 rendition alone")
	assert.True(t, strings.HasPrefix(ts.Variants[0].Codecs, "avc1."), "hls/: %s", ts.Variants[0].Codecs)
	assert.Equal(t, http.StatusNotFound, m.mediaGet(t, m.url(stream.OutHLS, "cam_av")).code, "hls/ of the AV1 rendition")

	var av01 int
	for _, per := range mpd(t, m.live("cam")).Periods {
		for _, as := range per.AdaptationSets {
			for _, rep := range as.Representations {
				if strings.HasPrefix(rep.Codecs, "av01.") {
					av01++
				}
			}
		}
	}
	assert.Positive(t, av01, "the MPD's av01 representations")
	assert.Equal(t, "av1", probeRendition(t, ffprobe, m.url(stream.OutDASH, "cam_av")).Codec, "dash: the codec")
	assert.Equal(t, "av1", probeRendition(t, ffprobe, m.url(stream.OutRTMP, "cam_av")).Codec, "rtmp: the codec")

	master := multivariant(t, m.live("cam")+"cmaf/master.m3u8")
	require.Len(t, master.Variants, 2)
	var st stream.Status
	pollUntil(t, serverWait, func() bool {
		st = m.status(t, "cam")
		return len(st.Renditions) == 2 && st.Renditions[0].Codecs != "" && st.Renditions[1].Codecs != ""
	}, "the codecs of both renditions in the status")
	for i, rd := range st.Renditions { // the master's variants are in rendition order
		assert.Equal(t, master.Variants[i].Codecs, rd.Codecs, "%s: the master's CODECS", rd.Name)
	}
	assert.True(t, strings.HasPrefix(st.Renditions[1].Codecs, "av01."), "the status: %s", st.Renditions[1].Codecs)

	m.recorded(t, "cam", 6*time.Second)
	variants, _ := m.master(t, "cam", "")
	rec := multivariant(t, m.dvrURL("cam", "index.m3u8", ""))
	require.Len(t, rec.Variants, len(variants))
	found := false
	for i, v := range rec.Variants {
		if strings.HasPrefix(v.Codecs, "av01.") {
			found = true
			assert.Equal(t, "av1", probeRendition(t, ffprobe, m.dvrURL("cam", variants[i], "")).Codec, "the recording's AV1 variant")
		}
	}
	assert.True(t, found, "the recording lists the AV1 rendition")
	requireIndependent(t, m.dvrPlaylists(t, "cam")...)
}

// TestRenditionCodecsH264Profiles asks libx264 for each profile, with a
// level: ffprobe reads the profile and the level back, and the baseline
// rendition, whose b_frames 0 means none, has no B-frames.
func TestRenditionCodecsH264Profiles(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	cam := shapeSpec(fixtureSource(t),
		spec.Rendition{Label: "base", Profile: "baseline", Height: 240, BitrateKbps: 500},
		spec.Rendition{Label: "main", Profile: "main", Level: "3.1", Height: 240, BitrateKbps: 500},
		spec.Rendition{Label: "high", Profile: "high", Level: "4.1", Height: 240, BitrateKbps: 500})
	cam.Outputs.HLS = true
	m.createStream(t, cam)
	for _, w := range []struct {
		served   string
		profiles []string
		level    int
	}{
		{"cam_base", []string{"Constrained Baseline", "Baseline"}, 0},
		{"cam_main", []string{"Main"}, 31},
		{"cam_high", []string{"High"}, 41},
	} {
		m.listed(t, w.served, 2)
		p := probeRendition(t, ffprobe, m.live(w.served)+"cmaf/master.m3u8")
		assert.Equal(t, "h264", p.Codec, "%s: the codec", w.served)
		assert.Contains(t, w.profiles, p.Profile, "%s: the profile", w.served)
		if w.level != 0 {
			assert.Equal(t, w.level, p.Level, "%s: level_idc", w.served)
		} else {
			assert.Zero(t, p.BFrames, "%s: has_b_frames", w.served)
		}
	}
}

// TestRenditionCodecsRefusedOutputs writes a ladder with an AV1 rendition
// beside each output that carries AV1 in none of its forms: each PUT of the
// stream is a 422 that names the output and the codec and holds no path,
// and a PUT of the whole config that holds such a stream changes nothing.
func TestRenditionCodecsRefusedOutputs(t *testing.T) {
	t.Parallel()
	m, _ := serverWithTranscoder(t, testpeer.OSTranscoder(t), false, server.Options{})
	const (
		ts   = "transcode.renditions[1].codec: av1 cannot go out on outputs.%s, which is MPEG-TS; turn outputs.%s off, or encode h264 or h265"
		rtsp = "transcode.renditions[1].codec: av1 cannot go out on outputs.rtsp, which has no AV1 payload here; turn outputs.rtsp off, or encode h264 or h265"
	)
	cam := shapeSpec(fixtureSource(t),
		spec.Rendition{Label: "avc", Height: 240, BitrateKbps: 500},
		spec.Rendition{Label: "av", Codec: "av1", Height: 240, BitrateKbps: 500})
	for _, c := range []struct {
		name string
		out  spec.Outputs
		want string
	}{
		{"httpts", spec.Outputs{HLS: true, HTTPTS: true}, strings.ReplaceAll(ts, "%s", "httpts")},
		{"srt", spec.Outputs{SRT: true}, strings.ReplaceAll(ts, "%s", "srt")},
		{"rtsp", spec.Outputs{RTSP: true}, rtsp},
	} {
		cam.Outputs = &c.out
		r := m.putStream(t, cam)
		require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s: %s", c.name, e2eShow(r.body))
		code, errs := srvError(t, r)
		assert.Equal(t, "invalid_config", code, c.name)
		require.Len(t, errs, 1, c.name)
		assert.Contains(t, errs[0], c.want, c.name)
		for _, dir := range []string{os.TempDir(), e2eFixtures()} {
			assert.NotContains(t, string(r.body), dir, "%s: a path in the answer", c.name)
		}
	}
	assert.Equal(t, http.StatusNotFound, m.do(t, http.MethodGet, "/api/v1/streams/cam", nil).code, "a refused stream")

	text, etag := m.configText(t)
	edited := replaceOnce(t, text, "streams: []\n", "streams:\n"+
		"  - name: cam\n"+
		"    inputs: [{url: \"fixtures://h264_aac.ts\"}]\n"+
		"    transcode:\n"+
		"      renditions:\n"+
		"        - {label: avc, height: 240, bitrate_kbps: 500}\n"+
		"        - {label: av, codec: av1, height: 240, bitrate_kbps: 500}\n"+
		"    outputs: {srt: true}\n")
	r := m.putConfigRaw(t, edited, etag)
	require.Equal(t, http.StatusUnprocessableEntity, r.code, "%s", e2eShow(r.body))
	code, errs := srvError(t, r)
	assert.Equal(t, "invalid_config", code)
	assert.Contains(t, strings.Join(errs, "\n"), "codec: av1 cannot go out on outputs.srt")
	after, afterTag := m.configText(t)
	assert.Equal(t, etag, afterTag, "the config's ETag")
	assert.Equal(t, text, after, "the config")
	assert.Equal(t, http.StatusNotFound, m.do(t, http.MethodGet, "/api/v1/streams/cam", nil).code, "the stream of a refused config")
}

// TestRenditionCodecsCopyOfAV1 has a second stream copy the AV1 rendition
// of the first, with HTTP-TS on: a codec that shows only while it runs.
// Its MPEG-TS carries the audio alone, the session logs one warning that
// names the output and the codec, and its thumbnails are made from the AV1
// pictures, which libdav1d decodes.
func TestRenditionCodecsCopyOfAV1(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	ffprobe := testpeer.Require(t, "ffprobe")
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	cam := shapeSpec(fixtureSource(t), spec.Rendition{Label: "av", Codec: "av1", Height: 240, BitrateKbps: 500})
	cam.Outputs.HLS = true
	m.createStream(t, cam)
	m.cmafListed(t, "cam_av", 1)
	cp := spec.Stream{
		Name:      "copy",
		Inputs:    []spec.Input{{URL: "copy://cam_av"}},
		Outputs:   &spec.Outputs{HTTPTS: true},
		Thumbnail: &spec.Thumbnail{IntervalSec: 2},
	}
	m.createStream(t, cp)
	m.running(t, "copy")

	u := m.url(stream.OutHTTPTS, "copy")
	r := execFor(t, time.Minute, ffprobe, "-v", "error", "-show_entries", "stream=codec_type,codec_name", "-of", "json", u)
	require.NoError(t, r.err, "ffprobe %s: %s", e2eScrub(u), e2eShow(r.stderr))
	var probe struct {
		Streams []struct {
			Type  string `json:"codec_type"`
			Codec string `json:"codec_name"`
		} `json:"streams"`
	}
	require.NoError(t, json.Unmarshal([]byte(r.stdout), &probe), "%s", e2eShow(r.stdout))
	kinds := make([]string, 0, len(probe.Streams))
	for _, s := range probe.Streams {
		kinds = append(kinds, s.Type+" "+s.Codec)
	}
	assert.Equal(t, []string{"audio aac"}, kinds, "the streams of copy's HTTP-TS")

	warned := func() int {
		n := 0
		for line := range strings.Lines(m.logs.String()) {
			if strings.Contains(line, "a track is left out") && strings.Contains(line, `"output":"httpts"`) &&
				strings.Contains(line, `"stream":"copy"`) && strings.Contains(line, `"codec":"av1"`) {
				n++
			}
		}
		return n
	}
	pollUntil(t, 5*time.Second, func() bool { return warned() >= 1 }, "the warning of the HTTP-TS session")
	assert.Equal(t, 1, warned(), "the warnings of one HTTP-TS session")

	pollUntil(t, serverWait, func() bool {
		st := m.status(t, "copy")
		return st.Transcoder != nil && st.Transcoder.Thumbnails >= 2
	}, "two thumbnails of copy")
	shot := m.do(t, http.MethodGet, "/api/v1/streams/copy/thumbnail.jpg", nil)
	require.Equal(t, http.StatusOK, shot.code)
	assert.Equal(t, "image/jpeg", http.DetectContentType(shot.body), "the thumbnail is a JPEG")
}
