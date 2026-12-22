package dvr

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestSetTarget changes the segment target inside a session, 2 s to 10 s to
// 1 s: the recording goes on in the same period with no discontinuity, the
// recording reads as live while it waits for a longer segment, each segment
// keeps its target across a reopen, and a rolling manifest goes by the last
// segments while a playlist's target duration covers every one it lists.
func TestSetTarget(t *testing.T) {
	dir := t.TempDir()
	env, clk := testEnv(t)
	rec := open(t, dir, env)
	f := rec.begin(twoSec, day)
	s := newSrc(epoch(0, 0, t0, vid(0), aud(1)))
	feed(clk, f, s, 3, 2*sec)
	assert.Equal(t, 5*time.Second, rec.openGapAfter())
	f.SetTarget(10 * sec)
	assert.Equal(t, 21*time.Second, rec.openGapAfter(), "a segment of 10 s is on its way")
	feed(clk, f, s, 3, 10*sec)
	f.SetTarget(sec)
	feed(clk, f, s, 8, sec)
	drain(t, rec)

	check := func(rec *recording) {
		t.Helper()
		w, ok := rec.run(0, 13)
		require.True(t, ok)
		targets := make([]int64, 0, len(w.Segs))
		for i, s := range w.Segs {
			targets = append(targets, s.Target)
			assert.False(t, s.Disc, "segment %d", i)
		}
		assert.Equal(t, []int64{0, 0, 0, 10 * sec, 10 * sec, 10 * sec, sec, sec, sec, sec, sec, sec, sec, sec}, targets, "0: the period's")
		assert.Len(t, w.Periods, 1)
		assert.EqualValues(t, 10*sec, w.Target)
		assert.EqualValues(t, sec, w.EdgeTarget)
		assert.Equal(t, 10, w.TargetDur)
		m := parseMPD(t, buildMPD(w, rolling, clk.Now(), ""))
		assert.Equal(t, time.Second, time.Duration(m.MinimumUpdatePeriod))
		assert.Equal(t, 3*time.Second, time.Duration(m.SuggestedPresentationDelay))

		w, ok = rec.run(0, 5)
		require.True(t, ok)
		assert.EqualValues(t, 10*sec, w.EdgeTarget)
		m = parseMPD(t, buildMPD(w, rolling, clk.Now(), ""))
		assert.Equal(t, 30*time.Second, time.Duration(m.SuggestedPresentationDelay))
		assert.Equal(t, 10*time.Second, rec.longestSegment())
	}
	check(rec)
	f.Close(StopStreamStopped)
	f.SetTarget(5 * sec)
	assert.EqualValues(t, sec, rec.target, "a closed feed changes nothing")
	closeRec(t, rec)
	check(open(t, dir, env))
}

// TestLongestSegment: the library answers for a recording it has open, and
// 0, without opening it, for any other.
func TestLongestSegment(t *testing.T) {
	sv := newServed(t, Options{})
	assert.Zero(t, sv.l.LongestSegment("none"))
	r, err := sv.l.Recorder("cam")
	require.NoError(t, err)
	r.Begin(Session{Target: 10 * sec}, day).Close(StopDVROff)
	assert.Equal(t, 10*time.Second, sv.l.LongestSegment("cam"))
}

// deadlineWriter records the write deadline of a response.
type deadlineWriter struct {
	*httptest.ResponseRecorder
	left time.Duration
}

func (w *deadlineWriter) SetWriteDeadline(at time.Time) error {
	w.left = time.Until(at)
	return nil
}

// TestSegmentWriteDeadline: in a recording with segments of 10 s a segment
// has twice the time a playlist has to be read.
func TestSegmentWriteDeadline(t *testing.T) {
	sv := newServed(t, Options{})
	deadline := func(name string) float64 {
		w := &deadlineWriter{ResponseRecorder: httptest.NewRecorder()}
		sv.h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/dvr/cam/"+name, nil))
		require.Equal(t, http.StatusOK, w.Code, name)
		return w.left.Seconds()
	}
	base := sv.h.timeout.Seconds()
	assert.InDelta(t, base, deadline("0-0.m4s"), 5)
	r, err := sv.l.Recorder("cam")
	require.NoError(t, err)
	r.Begin(Session{Target: 10 * sec}, day).Close(StopDVROff)
	assert.InDelta(t, 2*base, deadline("0-0.m4s"), 5)
	assert.InDelta(t, base, deadline("v0.m3u8"), 5)
}
