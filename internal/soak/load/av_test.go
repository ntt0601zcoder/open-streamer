package load_test

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync/avdash"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

const ms = time.Millisecond

// probeText is what a probe prints of d of an output, 25 pictures a second
// and blocks of sound of 1 ms, finer than its 5 so that an offset is exact:
// the flashes and the bursts at the given times, each between its guards, and a programme besides.
func probeText(from, d time.Duration, flashes, bursts []time.Duration) string {
	level := func(at time.Duration, marks []time.Duration, on, off, programme float64) float64 {
		for _, m := range marks {
			switch {
			case at >= m && at < m+avsync.MarkLength:
				return on
			case at >= m-avsync.Guard && at < m+avsync.MarkLength+avsync.Guard:
				return off
			}
		}
		return programme
	}
	var b strings.Builder
	n := 0
	for at := from; at < from+d; at += 40 * ms {
		fmt.Fprintf(&b, "frame:%d    pts:%d  pts_time:0\nlavfi.signalstats.YAVG=%g\n", n, at.Milliseconds()*90*2, level(at, flashes, 235, 16, 122))
		n++
	}
	n = 0
	for at := from; at < from+d; at += ms {
		v := level(at, bursts, -9, math.Inf(-1), -12)
		text := fmt.Sprint(v)
		if math.IsInf(v, -1) {
			text = "-inf"
		}
		fmt.Fprintf(&b, "frame:%d    pts:%d  pts_time:0\nlavfi.astats.Overall.RMS_level=%s\n", n, at.Milliseconds()*48*2+1, text)
		n++
	}
	return b.String() + "frame=500\nprogress=end\n"
}

// markTimes are n marks of a source, the sound of each late by its own
// offset, in ms.
func markTimes(offsets ...int) (flashes, bursts []time.Duration) {
	for i, o := range offsets {
		at := load.MarkFirst + time.Duration(i)*load.MarkEvery
		flashes = append(flashes, at)
		bursts = append(bursts, at+time.Duration(o)*ms)
	}
	return flashes, bursts
}

// only is text without the lines of one track.
func only(t *testing.T, text string, picture bool) string {
	t.Helper()
	var b strings.Builder
	lines := strings.SplitAfter(text, "\n")
	for i := 0; i < len(lines); i++ {
		if strings.HasPrefix(lines[i], "frame:") {
			if strings.Contains(lines[i+1], "YAVG") == picture {
				b.WriteString(lines[i] + lines[i+1])
			}
			i++
			continue
		}
		b.WriteString(lines[i])
	}
	return b.String()
}

func TestReadAV(t *testing.T) {
	t.Parallel()
	read := func(from, d time.Duration, flashes, bursts []time.Duration) load.AV {
		return load.ReadAV([]byte(probeText(from, d, flashes, bursts)))
	}
	const span = 20 * time.Second
	f, b := markTimes(3, 4, 5, 6, 90)
	assert.Equal(t, load.AV{Got: "paired", Median: 5, Pairs: 5}, read(0, span, f, b), "one mark off moves nothing")
	f, b = markTimes(-52, -50, -48, -46)
	assert.Equal(t, load.AV{Got: "paired", Median: -49, Pairs: 4}, read(0, span, f, b))

	f, b = markTimes(5, 5, 5, 5, 5)
	assert.Equal(t, load.AV{Got: "paired", Median: 5, Pairs: 4}, read(0, span, f, append(append([]time.Duration{}, b[:2]...), b[3:]...)), "a flash without its burst")
	assert.Equal(t, load.AV{Got: "unpaired", Pairs: 2}, read(0, span, f[:2], b[:2]))
	assert.Equal(t, load.AV{Got: "unpaired"}, read(0, span, f, nil))
	assert.Equal(t, load.AV{Got: "unpaired"}, read(0, span, nil, b))
	// It joins inside the first mark: the picture is white already.
	assert.Equal(t, load.AV{Got: "paired", Median: 5, Pairs: 4}, read(1280*ms, span-1280*ms, f, b))

	whole := probeText(0, span, f, b)
	assert.Equal(t, load.AV{Got: "no-sound"}, load.ReadAV([]byte(only(t, whole, true))))
	assert.Equal(t, load.AV{Got: "error"}, load.ReadAV([]byte(only(t, whole, false))), "no picture")
	assert.Equal(t, load.AV{Got: "error"}, load.ReadAV([]byte(whole[:len(whole)/2])))
	assert.Equal(t, load.AV{Got: "error"}, load.ReadAV(nil))
	assert.Equal(t, load.AV{Got: "error"}, load.ReadAV([]byte("progress=end\n")))
	pad := strings.Repeat("a=b\n", (load.MeasureCap-len(whole))/4) + whole
	pad = strings.Repeat("a", load.MeasureCap-len(pad)) + pad
	require.Len(t, pad, load.MeasureCap)
	assert.Equal(t, "paired", load.ReadAV([]byte(pad)).Got)
	assert.Equal(t, load.AV{Got: "error"}, load.ReadAV([]byte("a"+pad)), "over the cap")
}

// presentation is what avdash.Fetch reads of a server with that many periods
// of 12 s, both tracks in each.
func presentation(t *testing.T, periods int) *avdash.Presentation {
	t.Helper()
	doc := dash.MPD{Type: "dynamic"}
	for i := range periods {
		zero, one := uint64(0), uint64(1)
		set := func(kind string) dash.AdaptationSet {
			return dash.AdaptationSet{
				ContentType: kind, Representations: []dash.Representation{{ID: kind}},
				SegmentTemplate: &dash.SegmentTemplate{
					Timescale: 1000, StartNumber: &one, Initialization: "i.mp4", Media: "$Number$.m4s",
					Timeline: &dash.SegmentTimeline{S: []dash.S{{T: &zero, D: 12000}}},
				},
			}
		}
		doc.Periods = append(doc.Periods, dash.Period{
			ID: fmt.Sprint(i), Start: dash.Duration(time.Duration(i) * 12 * time.Second), AdaptationSets: []dash.AdaptationSet{set("video"), set("audio")},
		})
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".mpd") {
			_, _ = w.Write(doc.Encode())
			return
		}
		_, _ = w.Write([]byte("segment"))
	}))
	defer srv.Close()
	p, err := avdash.Fetch(t.Context(), &http.Client{Transport: &http.Transport{}}, srv.URL+"/index.mpd", time.Second)
	require.NoError(t, err)
	return p
}

func TestMeasureDASH(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "av-1")
	f, b := markTimes(20, 20, 20)
	text := probeText(0, 12*time.Second, f, b)
	r := newFakeRunner()
	r.runsFor = ms
	r.out = func(s load.Spec) string {
		// The files are there while it runs, for nobody else.
		fi, err := os.Stat(dir)
		if assert.NoError(t, err) {
			assert.Equal(t, os.FileMode(0o700), fi.Mode().Perm())
		}
		for _, in := range after(s.Args, "-i") {
			assert.Equal(t, dir, filepath.Dir(in))
			assert.FileExists(t, in)
		}
		return text
	}
	measure := func(pres *avdash.Presentation) load.AV {
		got := load.MeasureDASH(t.Context(), r, testPlan(), 1, pres, dir)
		assert.NoDirExists(t, dir)
		return got
	}
	assert.Equal(t, load.AV{Got: "paired", Median: 20, Pairs: 3}, measure(presentation(t, 1)))
	require.Len(t, r.specs, 1)
	assert.Equal(t, load.Spec{
		Name: "probe-1", Image: soak.PinnedImages().FFmpeg, Entrypoint: "ffmpeg", KeepStdout: true, CountStderr: true,
		Args:   avsync.SplitArgs(filepath.Join(dir, "v0.mp4"), filepath.Join(dir, "a0.mp4")),
		Mounts: []load.Mount{{Host: dir, Container: dir, ReadOnly: true}},
	}, r.specs[0])

	// What a crash left is no obstacle, and two periods are one measure.
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "old"), 0o700))
	assert.Equal(t, load.AV{Got: "paired", Median: 20, Pairs: 6}, measure(presentation(t, 2)))
	assert.Len(t, r.specs, 3)

	// Its lines are those of every run, one that fails included.
	r.lines = 2
	assert.Equal(t, load.AV{Got: "paired", Median: 20, Pairs: 6, Lines: 4}, measure(presentation(t, 2)))
	r.exits = errors.New("exit status 1")
	assert.Equal(t, load.AV{Got: "error", Lines: 2}, measure(presentation(t, 1)))
	r.lines, r.exits = 0, nil

	failed := load.AV{Got: "error"}
	one := presentation(t, 1)
	good := text
	text = good[:len(good)/2]
	assert.Equal(t, failed, measure(one), "a cut text")
	text = strings.Repeat("a=b\n", load.MeasureCap/4) + good
	assert.Equal(t, failed, measure(one), "over the cap")
	text, r.exits = good, errors.New("exit status 1")
	assert.Equal(t, failed, measure(one), "a run that fails")
	r.exits, r.fails = nil, func() error { return errors.New("no daemon") }
	assert.Equal(t, failed, measure(one), "a run that does not start")
	assert.Equal(t, failed, measure(nil))
	dir = filepath.Join(dir, "in", "nothing")
	assert.Equal(t, failed, measure(one), "a directory that cannot be made")
}

// TestFFmpegMeasures is the real ffmpeg: the files of VODFile, marks and
// keyframes, and a probe of one of them.
func TestFFmpegMeasures(t *testing.T) {
	t.Parallel()
	r := load.Host(testpeer.Require(t, "ffmpeg"))
	p := testPlan()
	p.VODSeconds = 16
	dir := t.TempDir()
	run := func(s load.Spec) load.Proc {
		t.Helper()
		s.CountStderr = true
		pr, err := r.Start(t.Context(), s)
		require.NoError(t, err)
		require.NoError(t, pr.Wait(), s.Name)
		assert.Zero(t, pr.StderrLines(), s.Name)
		return pr
	}
	run(load.VODFile(p, dir))
	for name, want := range map[string]struct {
		got   string
		pairs int
	}{"loop.mp4": {"paired", 4}, "short.mp4": {"unpaired", 2}} {
		s, err := load.Probe(p, 0, filepath.Join(dir, name), soak.NewGuard(nil))
		require.NoError(t, err)
		av := load.ReadAV(run(s).Stdout())
		assert.Equal(t, want.got, av.Got, name)
		assert.Equal(t, want.pairs, av.Pairs, name)
		assert.InDelta(t, 0, av.Median, 10, name)
	}
	// An output without sound still decodes, and says so.
	mute := filepath.Join(dir, "mute.mp4")
	run(load.Spec{Name: "mute", Args: []string{"-nostats", "-loglevel", "error", "-i", filepath.Join(dir, "loop.mp4"), "-an", "-c", "copy", mute}})
	s, err := load.Probe(p, 0, mute, soak.NewGuard(nil))
	require.NoError(t, err)
	assert.Equal(t, load.AV{Got: "no-sound"}, load.ReadAV(run(s).Stdout()))
}
