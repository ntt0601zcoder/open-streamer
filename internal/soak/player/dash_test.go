package player

import (
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

// rep is a representation of AAC whose timeline holds the given segments,
// numbered from first; its media is addressed by number.
func rep(id string, first uint64, segs ...dash.S) dash.Representation {
	return dash.Representation{ID: id, SegmentTemplate: &dash.SegmentTemplate{
		Timescale: 48000, Initialization: "i.mp4", Media: "$RepresentationID$-$Number%03d$.m4s", StartNumber: &first,
		Timeline: &dash.SegmentTimeline{S: segs},
	}}
}

// ten is the length of every segment here: about 10 s, in whole AAC frames.
const ten = 10 * 48000 / 1024 * 1024

func seg(t uint64) dash.S { return dash.S{T: &t, D: ten} }

func period(id string, at time.Duration, reps ...dash.Representation) dash.Period {
	return dash.Period{ID: id, Start: dash.Duration(at), AdaptationSets: []dash.AdaptationSet{{Representations: reps}}}
}

// manifest is a live manifest whose timeline starts begin ago.
func manifest(begin, delay time.Duration, periods ...dash.Period) []byte {
	ast := time.Now().Add(-begin)
	return dash.MPD{
		Type: "dynamic", AvailabilityStartTime: &ast, MinimumUpdatePeriod: dash.Duration(200 * time.Millisecond),
		SuggestedPresentationDelay: dash.Duration(delay), Periods: periods,
	}.Encode()
}

// media sets segment n of a representation, at a time in ticks of 48 kHz.
func (f *files) media(t *testing.T, id string, n int, at uint64) {
	t.Helper()
	f.set(fmt.Sprintf("/%s-%03d.m4s", id, n), aacSegment(t, int64(at*90/48), ten/1024))
}

func TestDASHPlayerCountsSegments(t *testing.T) {
	f := newFiles()
	f.set("/i.mp4", initOf(t, aacConfig(t)))
	line := make([]dash.S, 0, 10)
	for i := range uint64(9) {
		line = append(line, seg(i*ten))
	}
	for _, id := range []string{"a", "b"} {
		for i := range uint64(10) {
			f.media(t, id, int(i)+4, i*ten)
		}
	}
	base := serve(t, f.ServeHTTP)

	// The last segment ended about 10 s ago, as when the next is not whole.
	f.set("/6.mpd", manifest(100*time.Second, 6*time.Second, period("e1", 0, rep("a", 4, line...))))
	past := start(t, Target{URL: base + "/6.mpd"})
	f.set("/30.mpd", manifest(100*time.Second, 30*time.Second, period("e1", 0, rep("a", 4, line...), rep("b", 4, line...))))
	r := start(t, Target{URL: base + "/30.mpd"})
	// 100 - 30 = 70 s in: segment 7 of 0 to 8 covers it, and 8 follows.
	p := r.until("two segments of both", units(4))
	assert.EqualValues(t, 4, p.Units)

	line = append(line, seg(9*ten))
	// Representation a's list starts later now, and its numbers with it.
	f.set("/30.mpd", manifest(100*time.Second, 30*time.Second, period("e1", 0, rep("a", 9, line[5:]...), rep("b", 4, line...))))
	p = r.until("the new segment of both", units(6))
	assert.EqualValues(t, 6, p.Units)
	assert.Zero(t, p.Jumps)
	assert.Zero(t, p.Errors, p.Err)

	all := past.all()
	p = all[len(all)-1]
	assert.True(t, p.Connected)
	assert.Zero(t, p.Units, "sent past the last segment, it waits")
	assert.Zero(t, p.Errors, p.Err)
	f.set("/6.mpd", manifest(97*time.Second, 6*time.Second, period("e1", 0, rep("a", 4, line...))))
	past.until("a segment that covers now less 6 s", units(1))
}

// Each S@t is where the entry before ended. The timeline and the media tell
// of one jump together, and it counts once.
func TestDASHTimelineContinuity(t *testing.T) {
	const gap = 20 * 48000
	for name, tc := range map[string]struct {
		line, tfdt uint64 // how far the third segment is off
		next       bool   // it opens a period
		want       uint64
	}{
		"continuous": {},
		"timeline":   {line: gap, want: 1},
		"media":      {tfdt: gap, want: 1},
		"both":       {line: gap, tfdt: gap, want: 1},
		"period":     {line: gap, tfdt: gap, next: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFiles()
			f.set("/i.mp4", initOf(t, aacConfig(t)))
			f.media(t, "a", 1, 0)
			f.media(t, "a", 2, ten)
			f.media(t, "a", 3, 2*ten+tc.tfdt)
			line := []dash.S{seg(0), seg(ten), seg(2*ten + tc.line)}
			periods := []dash.Period{period("e1", 0, rep("a", 1, line...))}
			if tc.next {
				periods = []dash.Period{period("", 0, rep("a", 1, line[:2]...)), period("", 20*time.Second, rep("a", 3, line[2]))}
			}
			f.set("/x.mpd", manifest(35*time.Second, 30*time.Second, periods...))
			p := start(t, Target{URL: serve(t, f.ServeHTTP) + "/x.mpd"}).until("three segments", units(3))
			assert.Equal(t, tc.want, p.Jumps)
		})
	}
}

func TestDASHPlayerEnds(t *testing.T) {
	f := newFiles()
	f.set("/i.mp4", initOf(t, aacConfig(t)))
	for n := 1; n < 5; n++ {
		f.media(t, "a", n, uint64(n-1)*ten)
	}
	base := serve(t, f.ServeHTTP)
	line := []dash.S{seg(0), seg(ten)}

	// The period that it played left the window: the next one is a break.
	f.set("/next.mpd", manifest(12*time.Second, 7*time.Second, period("e1", 0, rep("a", 1, line...))))
	r := start(t, Target{URL: base + "/next.mpd"})
	r.until("the first period", units(2))
	f.set("/next.mpd", manifest(12*time.Second, 7*time.Second, period("e2", time.Minute, rep("a", 3, seg(2*ten+40*48000)))))
	p := r.until("the next period", units(3))
	assert.Zero(t, p.Jumps)
	assert.Zero(t, p.Errors, p.Err)
	// What it played last left its period's list: it was left behind.
	f.set("/next.mpd", manifest(12*time.Second, 7*time.Second, period("e2", time.Minute, rep("a", 4, seg(3*ten+40*48000)))))
	p = r.until("the move", func(p soak.Progress) bool { return p.Errors == 1 })
	assert.Equal(t, "protocol", p.Err)

	f.set("/static.mpd", dash.MPD{Type: "static", Periods: []dash.Period{period("e1", 0, rep("a", 1, line...))}}.Encode())
	f.set("/text.mpd", []byte("hello"))
	bare := rep("a", 1)
	bare.SegmentTemplate = nil
	f.set("/bare.mpd", manifest(time.Minute, 0, period("e1", 0, bare)))
	wide := rep("a", 1, line...)
	wide.SegmentTemplate.Media = "$Number%0999d$"
	f.set("/wide.mpd", manifest(12*time.Second, 7*time.Second, period("e1", 0, wide)))
	for path, want := range map[string]string{
		"/static.mpd": "eof", "/text.mpd": "protocol", "/bare.mpd": "protocol", "/wide.mpd": "protocol", "/gone.mpd": "http-4xx",
	} {
		p := start(t, Target{URL: base + path}).until(path, func(p soak.Progress) bool { return p.Errors > 0 })
		assert.Equal(t, want, p.Err, path)
		if path == "/static.mpd" {
			assert.EqualValues(t, 2, p.Units, "a recording plays from its start")
		}
	}
}

// A player asks for a manifest twice in its update period.
func TestDASHPlayerPolls(t *testing.T) {
	f := newFiles()
	ast := time.Now()
	f.set("/x.mpd", dash.MPD{
		Type: "dynamic", AvailabilityStartTime: &ast, MinimumUpdatePeriod: dash.Duration(time.Second),
		Periods: []dash.Period{period("e1", time.Hour, rep("a", 1, seg(0)))},
	}.Encode())
	assertPoll(t, f, "/x.mpd", 500*time.Millisecond)
}
