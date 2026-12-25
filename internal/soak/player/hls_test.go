package player

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4/fmp4test"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/hls"
)

// list encodes a live playlist of 1 s segments from sequence number first.
func list(first uint64, segs ...hls.Segment) []byte {
	for i := range segs {
		segs[i].Duration = time.Second
	}
	return hls.MediaPlaylist{Version: 7, TargetDuration: 1, MediaSequence: first, Segments: segs}.Encode()
}

// master encodes a master of the given variants.
func master(uris ...string) []byte {
	m := hls.MultivariantPlaylist{Version: 7}
	for _, u := range uris {
		m.Variants = append(m.Variants, hls.Variant{URI: u, Bandwidth: 1000})
	}
	return m.Encode()
}

// aacConfig is AAC-LC at 48 kHz: one frame is 1920 ticks.
func aacConfig(t *testing.T) *media.TrackConfig {
	t.Helper()
	c, err := media.NewAACConfig([]byte{0x11, 0x90})
	require.NoError(t, err)
	return c
}

// aacSegment is n AAC frames from a time in 90 kHz ticks, as CMAF.
func aacSegment(t *testing.T, at int64, n int) []byte {
	t.Helper()
	cfg := aacConfig(t)
	frames := make([]media.Frame, 0, n)
	for i := range int64(n) {
		frames = append(frames, media.Frame{Config: cfg, PTS: at + i*1920, DTS: at + i*1920, Key: true, Data: [][]byte{{0x21, 0x00}}})
	}
	b, _, err := fmp4.Segment(frames, cfg, 1)
	require.NoError(t, err)
	return b
}

func initOf(t *testing.T, cfg *media.TrackConfig) []byte {
	t.Helper()
	b, err := fmp4.Init(cfg)
	require.NoError(t, err)
	return b
}

func TestHLSPlayerCountsSegments(t *testing.T) {
	f := newFiles()
	o := newTSOut(t)
	segment := func(i int) []byte {
		o.buf.Reset()
		return append([]byte(nil), o.frames(int64(i+1)*second, 25, false).buf.Bytes()...)
	}
	var segs []hls.Segment
	add := func(i int) {
		name := fmt.Sprintf("%d.ts", i)
		f.set("/hls/"+name, segment(i))
		segs = append(segs, hls.Segment{URI: name})
		f.set("/hls/index.m3u8", list(0, segs...))
	}
	for i := range 5 {
		add(i)
	}
	r := start(t, Target{URL: serve(t, f.ServeHTTP) + "/hls/index.m3u8"})
	p := r.until("the last three segments", units(3))
	assert.EqualValues(t, 3, p.Units, "it joins three segments from the end")
	for i := 5; i < 8; i++ {
		add(i)
		p = r.until("one more", units(uint64(i-1)))
		assert.EqualValues(t, i-1, p.Units)
	}
	// A playlist that stops is a player without progress, not an error.
	time.Sleep(700 * time.Millisecond)
	all := r.all()
	p = all[len(all)-1]
	assert.EqualValues(t, 6, p.Units)
	assert.True(t, p.Connected)
	assert.Zero(t, p.Errors)
	assert.Zero(t, p.Lost, "the counters run on from segment to segment")
	assert.Zero(t, p.Jumps)
	assert.Positive(t, p.WrapIn)
	assert.Positive(t, p.Bytes)

	f.set("/hls/index.m3u8", list(0, append(segs, hls.Segment{URI: "none.ts"})...))
	p = r.until("the missing segment", func(p soak.Progress) bool { return p.Errors > 0 })
	assert.Equal(t, "http-4xx", p.Err)
}

func TestHLSPlayerEveryVariant(t *testing.T) {
	av1 := fmp4test.AV1Frames(t, "../../../testdata/fixtures/av1_320.obu", 0, 0)
	seg, _, err := fmp4.Segment(av1[:25], av1[0].Config, 1)
	require.NoError(t, err)
	f := newFiles()
	f.set("/av1.mp4", initOf(t, av1[0].Config))
	f.set("/aac.mp4", initOf(t, aacConfig(t)))
	f.set("/v.m4s", seg)
	f.set("/a.m4s", aacSegment(t, 0, 47))
	f.set("/s.ts", newTSOut(t).frames(second, 25, false).buf.Bytes())
	f.set("/v0.m3u8", list(7, hls.Segment{URI: "v.m4s", Map: "av1.mp4"}))
	f.set("/a0.m3u8", list(7, hls.Segment{URI: "a.m4s", Map: "aac.mp4"}))
	f.set("/v1.m3u8", list(7, hls.Segment{URI: "s.ts"}))
	f.set("/master.m3u8", hls.MultivariantPlaylist{
		Version:    7,
		Renditions: []hls.Rendition{{Type: "AUDIO", GroupID: "a", Name: "a", URI: "a0.m3u8"}, {Type: "AUDIO", GroupID: "b", Name: "b"}},
		Variants:   []hls.Variant{{URI: "v0.m3u8", Audio: "a", Bandwidth: 1}, {URI: "v0.m3u8", Audio: "b", Bandwidth: 1}},
	}.Encode())
	r := start(t, Target{URL: serve(t, f.ServeHTTP) + "/master.m3u8"})
	r.until("the AV1 variant and the sound", units(2))
	// A variant that appears later is played, and one that goes is no error.
	f.set("/master.m3u8", master("v1.m3u8"))
	p := r.until("the new variant", units(3))
	assert.EqualValues(t, 3, p.Units)
	assert.Zero(t, p.Errors, p.Err)
}

// The tfdt of each segment is where the one before ended.
func TestCMAFTfdtContinuity(t *testing.T) {
	const length = 50 * 1920
	for name, tc := range map[string]struct {
		gap  int64
		seg  hls.Segment
		want uint64
	}{
		"continuous": {},
		"9 s":        {gap: 9 * second},
		"20 s":       {gap: 20 * second, want: 1},
		"back":       {gap: -20 * second, want: 1},
		"signalled":  {gap: 20 * second, seg: hls.Segment{Discontinuity: true}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFiles()
			f.set("/i.mp4", initOf(t, aacConfig(t)))
			f.set("/0.m4s", aacSegment(t, 100*second, 50))
			f.set("/1.m4s", aacSegment(t, 100*second+length, 50))
			f.set("/2.m4s", aacSegment(t, 100*second+2*length+tc.gap, 50))
			tc.seg.URI, tc.seg.Map = "2.m4s", "i.mp4"
			f.set("/x.m3u8", list(3, hls.Segment{URI: "0.m4s", Map: "i.mp4"}, hls.Segment{URI: "1.m4s", Map: "i.mp4"}, tc.seg))
			p := start(t, Target{URL: serve(t, f.ServeHTTP) + "/x.m3u8"}).until("three segments", units(3))
			assert.Equal(t, tc.want, p.Jumps)
			assert.InDelta(t, -1, p.WrapIn, 0, "fMP4 time does not wrap")
		})
	}
}

// The variants of one master use the same PIDs with counters of their own;
// a counter that starts again is a loss unless EXT-X-DISCONTINUITY says so;
// and what a gap entry leaves out is declared.
func TestPlayersCountLostHLS(t *testing.T) {
	seg := func(at int64, frames int) []byte { return newTSOut(t).frames(at, frames, false).buf.Bytes() }
	f := newFiles()
	f.set("/a.ts", seg(second, 30))
	f.set("/b.ts", seg(second, 21))
	f.set("/c.ts", seg(30*60*second, 30)) // counters from 0, and another time
	f.set("/v0.m3u8", list(0, hls.Segment{URI: "a.ts"}, hls.Segment{URI: "c.ts", Discontinuity: true}))
	f.set("/v1.m3u8", list(0, hls.Segment{URI: "b.ts"}, hls.Segment{URI: "none.ts", Gap: true}, hls.Segment{URI: "c.ts"}))
	f.set("/master.m3u8", master("v0.m3u8", "v1.m3u8"))
	f.set("/bare.m3u8", list(0, hls.Segment{URI: "b.ts"}, hls.Segment{URI: "b.ts"}))
	base := serve(t, f.ServeHTTP)
	p := start(t, Target{URL: base + "/master.m3u8"}).until("both variants", units(4))
	assert.Zero(t, p.Lost)
	assert.Zero(t, p.Jumps)
	assert.Zero(t, p.Errors, p.Err)

	p = start(t, Target{URL: base + "/bare.m3u8"}).until("the untagged restart", units(2))
	assert.EqualValues(t, 2, p.Lost, "the pictures and the sound; the tables pass for repeated ones")
}

// A player that the window left behind, or whose playlist went back, starts
// again: it cannot tell what it missed from a jump.
func TestHLSPlayerMoved(t *testing.T) {
	for name, next := range map[string]uint64{"past": 9, "back": 0} {
		f := newFiles()
		f.set("/a.ts", newTSOut(t).frames(second, 5, false).buf.Bytes())
		f.set("/x.m3u8", list(5, hls.Segment{URI: "a.ts"}))
		r := start(t, Target{URL: serve(t, f.ServeHTTP) + "/x.m3u8"})
		r.until("the first segment", units(1))
		f.set("/x.m3u8", list(next, hls.Segment{URI: "a.ts"}))
		p := r.until("the move", func(p soak.Progress) bool { return p.Errors == 1 })
		assert.Equal(t, "protocol", p.Err, name)
		p = r.until("the segment there", units(2))
		assert.EqualValues(t, 1, p.Reconnects, name)
	}
}

func TestHLSPlayerErrors(t *testing.T) {
	ended := hls.MediaPlaylist{Version: 3, TargetDuration: 1, Ended: true, Segments: []hls.Segment{{URI: "a.ts", Duration: time.Second}}}
	f := newFiles()
	f.set("/a.ts", newTSOut(t).frames(second, 5, false).buf.Bytes())
	f.set("/empty.ts", nil)
	f.set("/i.mp4", initOf(t, aacConfig(t)))
	f.set("/ended.m3u8", ended.Encode())
	f.set("/text.m3u8", []byte("hello"))
	f.set("/none.m3u8", []byte("#EXTM3U\n# no #EXT-X-STREAM-INF here\n"))
	f.set("/lost.m3u8", master("text.m3u8"))
	f.set("/void.m3u8", list(0, hls.Segment{URI: "empty.ts"}))
	f.set("/noinit.m3u8", list(0, hls.Segment{URI: "a.ts", Map: "a.ts"}))
	f.set("/nomoof.m3u8", list(0, hls.Segment{URI: "i.mp4", Map: "i.mp4"}))
	base := serve(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/busy.m3u8":
			w.WriteHeader(http.StatusTooManyRequests)
		case "/down.m3u8":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			f.ServeHTTP(w, r)
		}
	})
	for path, want := range map[string]string{
		"/ended.m3u8": "eof", "/text.m3u8": "protocol", "/none.m3u8": "protocol", "/lost.m3u8": "protocol",
		"/void.m3u8": "protocol", "/noinit.m3u8": "protocol", "/nomoof.m3u8": "protocol",
		"/busy.m3u8": "rate-limited", "/down.m3u8": "http-5xx", "/gone.m3u8": "http-4xx",
	} {
		p := start(t, Target{URL: base + path}).until(path, func(p soak.Progress) bool { return p.Errors > 0 })
		assert.Equal(t, want, p.Err, path)
	}
}

// A player asks for a playlist twice in the shortest target duration of
// those it plays.
func TestHLSPlayerPolls(t *testing.T) {
	f := newFiles()
	f.set("/a.ts", newTSOut(t).frames(second, 5, false).buf.Bytes())
	f.set("/x.m3u8", master("slow.m3u8", "fast.m3u8"))
	for name, target := range map[string]int{"slow": 9, "fast": 1} {
		f.set("/"+name+".m3u8", hls.MediaPlaylist{
			Version: 3, TargetDuration: target, Segments: []hls.Segment{{URI: "a.ts", Duration: time.Second}},
		}.Encode())
	}
	assertPoll(t, f, "/x.m3u8", 500*time.Millisecond)
}
