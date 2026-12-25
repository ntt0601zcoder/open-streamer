package picture_test

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// kept runs the pictures of n frames at srcNum/srcDen fps, from PTS start,
// through the gate, and returns the indexes it keeps.
func kept(g *picture.RateGate, start int64, n int, srcNum, srcDen int64) []int {
	var out []int
	for i := range n {
		if g.Keep(start+int64(i)*90000*srcDen/srcNum, false) {
			out = append(out, i)
		}
	}
	return out
}

// every returns the indexes 0 to n−1 but those drop refuses.
func every(n int, drop func(i int) bool) []int {
	var out []int
	for i := range n {
		if drop == nil || !drop(i) {
			out = append(out, i)
		}
	}
	return out
}

// TestRateGateHalves: a 50 fps source at 25 fps keeps every other picture,
// from the first one, whatever PTS it starts at.
func TestRateGateHalves(t *testing.T) {
	odd := func(i int) bool { return i%2 == 1 }
	for _, start := range []int64{0, 45000, -7200, 1 << 40} {
		g := picture.NewRateGate(25, 1, 1800)
		assert.Equal(t, every(200, odd), kept(&g, start, 200, 50, 1), "start %d", start)
	}
}

// TestRateGateNTSC: the gate keeps exact time at rates whose frame is no
// whole number of ticks, so it never drifts, and spreads what it drops.
func TestRateGateNTSC(t *testing.T) {
	g := picture.NewRateGate(30000, 1001, 1501) // 1501.5 ticks, cut
	assert.Equal(t, every(10000, func(i int) bool { return i%2 == 1 }), kept(&g, 0, 10000, 60000, 1001), "59.94 to 29.97")

	// 3753.75 ticks a picture.
	g = picture.NewRateGate(24000, 1001, 750)
	assert.Equal(t, every(100000, func(i int) bool { return i%5 != 0 }), kept(&g, 0, 100000, 120000, 1001), "119.88 to 23.976")

	// 30 to 25 drops one picture in six, each six after the last.
	g = picture.NewRateGate(25, 1, 3000)
	got := kept(&g, 0, 6000, 30, 1)
	assert.Len(t, got, 5000, "30 to 25")
	first := got[0]
	for i, f := range got {
		if f != i {
			first = i
			break
		}
	}
	assert.Equal(t, every(6000, func(i int) bool { return i%6 == first%6 }), got, "30 to 25")

	// 7 fps: 12857.14 ticks. 7 pictures of each second's 25, with gaps of
	// 3 and 4.
	g = picture.NewRateGate(7, 1, 3600)
	got = kept(&g, 0, 25*3600, 25, 1)
	assert.Len(t, got, 7*3600, "25 to 7")
	for i := 1; i < len(got); i++ {
		if d := got[i] - got[i-1]; d != 3 && d != 4 {
			t.Fatalf("25 to 7: a gap of %d pictures at %d", d, got[i])
		}
	}
}

// TestRateGateKeepsForcedKeys (Review Focus 9): a picture the host forced is
// kept even when it is not due, and the next due time counts from it.
func TestRateGateKeepsForcedKeys(t *testing.T) {
	g := picture.NewRateGate(25, 1, 1800)
	var got []int
	for i := range 20 {
		if g.Keep(int64(i)*1800, i == 7) {
			got = append(got, i)
		}
	}
	assert.Equal(t, []int{0, 2, 4, 6, 7, 9, 11, 13, 15, 17, 19}, got)

	// Every rung keeps the same forced pictures, whatever its rate.
	for _, rate := range [][2]int{{50, 1}, {25, 1}, {30, 1}, {24000, 1001}, {7, 1}, {1, 1}} {
		g := picture.NewRateGate(rate[0], rate[1], 1800)
		for i := range 1000 {
			if keep := g.Keep(int64(i)*1800, i%33 == 0); i%33 == 0 {
				assert.True(t, keep, "%v: forced picture %d", rate, i)
			}
		}
	}
}

// TestRateGateAboveSourceKeepsAll: a rate at or above the source's keeps
// every picture, with timestamps rounded to milliseconds too; the gate says
// yes or no once per picture, so it never repeats one. No rate keeps all.
func TestRateGateAboveSourceKeepsAll(t *testing.T) {
	for _, rate := range [][2]int{{25, 1}, {30, 1}, {30000, 1001}, {120, 1}, {0, 0}} {
		g := picture.NewRateGate(rate[0], rate[1], 3600)
		assert.Equal(t, every(5000, nil), kept(&g, 45000, 5000, 25, 1), "%v", rate)
	}
	// 29.97 fps in whole milliseconds, 33 or 34 ms a picture.
	g := picture.NewRateGate(30000, 1001, 3003)
	for i := range int64(5000) {
		assert.True(t, g.Keep(i*1001/30*90, false), "picture %d", i)
	}
}

// TestRateGateAfterGap: after a hole in the source the gate does not catch
// up: it goes on at the rung's rate.
func TestRateGateAfterGap(t *testing.T) {
	g := picture.NewRateGate(25, 1, 1800)
	assert.Equal(t, every(20, func(i int) bool { return i%2 == 1 }), kept(&g, 0, 20, 50, 1))
	after := kept(&g, 900000, 200, 50, 1)
	assert.InDelta(t, 100, len(after), 1)
	for i := 2; i < len(after); i++ {
		assert.Equal(t, 2, after[i]-after[i-1], "picture %d", after[i])
	}
}

// TestRateGateFasterThanEstimated: a source faster than its estimate is
// still held to the rung's rate.
func TestRateGateFasterThanEstimated(t *testing.T) {
	g := picture.NewRateGate(30, 1, 3600) // estimated at 25 fps, runs at 60
	assert.InDelta(t, 300, len(kept(&g, 0, 600, 60, 1)), 2)
}
