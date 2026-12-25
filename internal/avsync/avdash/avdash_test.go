package avdash_test

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync/avdash"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

// Every video segment here lasts 2 s, in 90 kHz ticks, and every audio one
// 2.048 s, in samples at 48 kHz: 96 frames of AAC, so the audio starts off the
// whole seconds.
const (
	videoTicks = 180000
	audioTicks = 98304
)

// listed is a period of a manifest: the segments [from, to) of both tracks,
// numbered from 1.
type listed struct {
	id          string
	start       time.Duration
	media       uint64 // the media time of the period's start, in segments
	from, to    uint64
	noAudio     bool
	noStart     bool
	initialName string
}

func (l listed) set(kind, rep string, scale uint32, ticks uint64) dash.AdaptationSet {
	tl := &dash.SegmentTimeline{}
	for n := l.from; n < l.to; n++ {
		t := (l.media + n - 1) * ticks
		tl.S = append(tl.S, dash.S{T: &t, D: ticks})
	}
	from := l.from
	tm := &dash.SegmentTemplate{
		Timescale: scale, PresentationTimeOffset: l.media * ticks, StartNumber: &from, Timeline: tl,
		Initialization: l.initialName + "init-$RepresentationID$.mp4", Media: l.id + "-$RepresentationID$-$Number$.m4s",
	}
	if l.noStart {
		tm.StartNumber = nil
	}
	return dash.AdaptationSet{ContentType: kind, SegmentTemplate: tm, Representations: []dash.Representation{{ID: rep}, {ID: "other"}}}
}

func manifest(periods ...listed) string {
	doc := dash.MPD{Type: "dynamic", Profiles: dash.ProfileLive}
	for _, l := range periods {
		p := dash.Period{ID: l.id, Start: dash.Duration(l.start), AdaptationSets: []dash.AdaptationSet{l.set("video", "v", 90000, videoTicks)}}
		if !l.noAudio {
			p.AdaptationSets = append(p.AdaptationSets, l.set("audio", "a", 48000, audioTicks))
		}
		doc.Periods = append(doc.Periods, p)
	}
	return string(doc.Encode())
}

// live serves one manifest after the other, the last one again and again,
// and any segment but those in gone, whose body is its name.
type live struct {
	url       string
	mu        sync.Mutex
	manifests []string
	gone      []string
	asked     []string
}

func serve(t *testing.T, manifests ...string) *live {
	t.Helper()
	l := &live{manifests: manifests}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		defer l.mu.Unlock()
		name := strings.TrimPrefix(r.URL.Path, "/live/cam/")
		switch {
		case name == "index.mpd":
			_, _ = w.Write([]byte(l.manifests[0]))
			if len(l.manifests) > 1 {
				l.manifests = l.manifests[1:]
			}
			return
		case slices.Contains(l.gone, name):
			http.NotFound(w, r)
		default:
			_, _ = w.Write([]byte(name + ";"))
		}
		l.asked = append(l.asked, name)
	}))
	t.Cleanup(srv.Close)
	l.url = srv.URL + "/live/cam/index.mpd?token=hidden"
	return l
}

func (l *live) requests(sub string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, a := range l.asked {
		if strings.Contains(a, sub) {
			out = append(out, a)
		}
	}
	return out
}

func fetch(t *testing.T, l *live, d time.Duration) (*avdash.Presentation, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	return avdash.Fetch(ctx, &http.Client{Transport: &http.Transport{}}, l.url, d)
}

// files decodes p with a run that keeps each file's text.
func files(t *testing.T, p *avdash.Presentation) [][2]string {
	t.Helper()
	var out [][2]string
	_, err := p.Decode(t.TempDir(), func(args []string) ([]byte, error) {
		var pair [2]string
		n := 0
		for i, a := range args {
			if a == "-i" {
				b, err := os.ReadFile(args[i+1])
				if err != nil {
					return nil, err
				}
				pair[n] = string(b)
				n++
			}
		}
		out = append(out, pair)
		return []byte("progress=end\n"), nil
	})
	require.NoError(t, err)
	return out
}

func TestFetch(t *testing.T) {
	t.Parallel()
	one := func(from, to uint64) listed { return listed{id: "p0", from: from, to: to, media: 5} }
	t.Run("a growing manifest", func(t *testing.T) {
		t.Parallel()
		// The second poll repeats the first, and the list slides.
		l := serve(t, manifest(one(1, 3)), manifest(one(1, 3)), manifest(one(2, 5)), manifest(one(4, 6)), manifest(one(6, 9)))
		p, err := fetch(t, l, 10*time.Second)
		require.NoError(t, err)
		assert.Equal(t, []string{"init-v.mp4", "p0-v-1.m4s", "p0-v-2.m4s", "p0-v-3.m4s", "p0-v-4.m4s", "p0-v-5.m4s"}, l.requests("-v"))
		assert.Equal(t, []string{"init-a.mp4", "p0-a-1.m4s", "p0-a-2.m4s", "p0-a-3.m4s", "p0-a-4.m4s", "p0-a-5.m4s"}, l.requests("-a"))
		assert.Equal(t, [][2]string{{
			"init-v.mp4;p0-v-1.m4s;p0-v-2.m4s;p0-v-3.m4s;p0-v-4.m4s;p0-v-5.m4s;",
			"init-a.mp4;p0-a-1.m4s;p0-a-2.m4s;p0-a-3.m4s;p0-a-4.m4s;p0-a-5.m4s;",
		}}, files(t, p))
	})
	t.Run("a second period", func(t *testing.T) {
		t.Parallel()
		two := listed{id: "p1", start: 6 * time.Second, from: 1, to: 1}
		first := manifest(one(1, 4), two) // announced, with no segment yet
		two.to = 3
		l := serve(t, first, manifest(one(3, 4), two))
		p, err := fetch(t, l, 10*time.Second)
		require.NoError(t, err)
		assert.Equal(t, [][2]string{
			{"init-v.mp4;p0-v-1.m4s;p0-v-2.m4s;p0-v-3.m4s;", "init-a.mp4;p0-a-1.m4s;p0-a-2.m4s;p0-a-3.m4s;"},
			{"init-v.mp4;p1-v-1.m4s;p1-v-2.m4s;", "init-a.mp4;p1-a-1.m4s;p1-a-2.m4s;"},
		}, files(t, p))
	})
	for _, tt := range []struct {
		name      string
		manifests []string
		gone      string
		want      string
	}{
		{"a segment that is gone", []string{manifest(one(1, 9))}, "p0-a-2.m4s", "avdash: fetch: period 1 of the manifest, audio: segment 2: status 404"},
		{"no initialization segment", []string{manifest(one(1, 9))}, "init-v.mp4", "avdash: fetch: period 1 of the manifest, video: the initialization segment: status 404"},
		{"a list that moved on", []string{manifest(one(1, 3)), manifest(one(4, 6))}, "", "avdash: fetch: period 1 of the manifest, video: the list starts at segment 4, and 3 was not read"},
		{"no manifest", []string{"<html>"}, "", "avdash: fetch: the manifest does not parse"},
		{"no numbers", []string{manifest(listed{id: "p0", from: 1, to: 3, noStart: true})}, "", "avdash: fetch: period 1 of the manifest, video: no numbered timeline"},
		{"a name that is no URL", []string{manifest(listed{id: "p0", from: 1, to: 3, initialName: "%zz"})}, "", "avdash: fetch: period 1 of the manifest, video: the initialization segment: a segment's URL is not valid"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := serve(t, tt.manifests...)
			l.gone = []string{tt.gone}
			_, err := fetch(t, l, 10*time.Second)
			require.EqualError(t, err, tt.want)
		})
	}
	t.Run("a context that ends", func(t *testing.T) {
		t.Parallel()
		l := serve(t, manifest(one(1, 3)))
		ctx, cancel := context.WithTimeout(t.Context(), 800*time.Millisecond)
		defer cancel()
		_, err := avdash.Fetch(ctx, &http.Client{Transport: &http.Transport{}}, l.url, 10*time.Second)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.NotContains(t, err.Error(), "hidden")
	})
	t.Run("no server", func(t *testing.T) {
		t.Parallel()
		srv := httptest.NewServer(http.NotFoundHandler())
		srv.Close()
		_, err := avdash.Fetch(t.Context(), &http.Client{Transport: &http.Transport{}}, srv.URL+"/x.mpd?token=hidden", time.Second)
		require.ErrorContains(t, err, "avdash: fetch: the manifest: ")
		assert.NotContains(t, err.Error(), "hidden")
		_, err = avdash.Fetch(t.Context(), &http.Client{}, "http://h/%zz?hidden", time.Second)
		require.EqualError(t, err, "avdash: fetch: the manifest's URL is not valid")
	})
}

// printed is what ffmpeg prints of pictures and blocks at these times of the
// media, in seconds.
func printed(pictures, blocks []float64) []byte {
	var b strings.Builder
	for i, at := range pictures {
		fmt.Fprintf(&b, "frame:%d    pts:%d  pts_time:0\nlavfi.signalstats.YAVG=%d\n", i, int64(math.Round(at*90000))*2, 100+i)
	}
	for i, at := range blocks {
		fmt.Fprintf(&b, "frame:%d    pts:%d  pts_time:0\nlavfi.astats.Overall.RMS_level=%d\n", i, int64(math.Round(at*48000))*2+1, -i)
	}
	return []byte(b.String() + "progress=end\n")
}

func times(s []avsync.Sample) []string {
	out := make([]string, 0, len(s))
	for _, x := range s {
		out = append(out, strconv.FormatFloat(x.At.Seconds(), 'f', 3, 64))
	}
	return out
}

func TestDecodePlaces(t *testing.T) {
	t.Parallel()
	// The first period's media starts 5 segments in: 10 s of video and 10.24 s
	// of audio are the presentation's 0. The second starts at 6 s, 3 in.
	doc := manifest(
		listed{id: "p0", from: 1, to: 4, media: 5},
		listed{id: "p1", start: 6 * time.Second, from: 1, to: 3, media: 3},
	)
	p, err := fetch(t, serve(t, doc), 10*time.Second)
	require.NoError(t, err)
	dir := t.TempDir()
	texts := [][]byte{
		printed([]float64{9.96, 10, 11, 15.96, 16}, []float64{10.2, 10.24, 12.24, 16.24}),
		printed([]float64{5.96, 6, 9}, []float64{6.1, 6.144, 9.144}),
	}
	var runs [][]string
	c, err := p.Decode(dir, func(args []string) ([]byte, error) {
		runs = append(runs, args)
		return texts[len(runs)-1], nil
	})
	require.NoError(t, err)
	assert.Equal(t, [][]string{
		avsync.SplitArgs(filepath.Join(dir, "v0.mp4"), filepath.Join(dir, "a0.mp4")),
		avsync.SplitArgs(filepath.Join(dir, "v1.mp4"), filepath.Join(dir, "a1.mp4")),
	}, runs)
	assert.Equal(t, []string{"0.000", "1.000", "5.960", "6.000", "9.000"}, times(c.Pictures))
	assert.Equal(t, []string{"0.000", "2.000", "6.000", "9.000"}, times(c.Blocks))
}

func TestDecodeErrors(t *testing.T) {
	t.Parallel()
	ok := func([]string) ([]byte, error) { return printed([]float64{10}, []float64{10.24}), nil }
	_, err := (&avdash.Presentation{}).Decode(t.TempDir(), ok)
	require.EqualError(t, err, "avdash: decode: nothing was read")

	p, err := fetch(t, serve(t, manifest(listed{id: "p0", from: 1, to: 4, noAudio: true})), 4*time.Second)
	require.NoError(t, err)
	_, err = p.Decode(t.TempDir(), ok)
	require.EqualError(t, err, "avdash: decode: period 1 has not both tracks")

	p, err = fetch(t, serve(t, manifest(listed{id: "p0", from: 1, to: 4, media: 5})), 4*time.Second)
	require.NoError(t, err)
	missing := filepath.Join(t.TempDir(), "missing")
	_, err = p.Decode(missing, ok)
	require.ErrorContains(t, err, "avdash: decode: write period 1: ")
	assert.NotContains(t, err.Error(), missing)
	failed := errors.New("exited")
	_, err = p.Decode(t.TempDir(), func([]string) ([]byte, error) { return nil, failed })
	require.ErrorIs(t, err, failed)
	_, err = p.Decode(t.TempDir(), func([]string) ([]byte, error) { return []byte("cut"), nil })
	require.ErrorContains(t, err, "avdash: decode: period 1: avsync: parse: ")
}
