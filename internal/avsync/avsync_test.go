package avsync

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

const ms = time.Millisecond

// programme is the picture and the sound between marks: neither dark nor
// silent.
const (
	programmeLight = 122
	programmeLoud  = -12
)

// made is a capture of d with the marks of m, the sound late by offset: 25
// pictures a second and 5 ms blocks, from start on.
func made(m Marks, start, d, offset time.Duration) Capture {
	period, first := m.timing()
	level := func(t time.Duration, on, off, programme float64) float64 {
		at := t - first + Guard
		for at < 0 {
			at += period
		}
		switch at %= period; {
		case at >= Guard && at < Guard+MarkLength:
			return on
		case at < MarkLength+2*Guard:
			return off
		default:
			return programme
		}
	}
	var c Capture
	for t := start; t < start+d; t += 40 * ms {
		c.Pictures = append(c.Pictures, Sample{t, level(t, 235, 16, programmeLight)})
	}
	for t := start; t < start+d; t += 5 * ms {
		c.Blocks = append(c.Blocks, Sample{t, level(t-offset, -9, math.Inf(-1), programmeLoud)})
	}
	return c
}

// cutOut is s without its samples from a to b.
func cutOut(s []Sample, a, b time.Duration) []Sample {
	var out []Sample
	for _, x := range s {
		if x.At < a || x.At >= b {
			out = append(out, x)
		}
	}
	return out
}

// at sets the level of the samples from a to b.
func at(s []Sample, a, b time.Duration, level float64) {
	for i := range s {
		if s[i].At >= a && s[i].At < b {
			s[i].Level = level
		}
	}
}

func offsets(pairs []Pair) []time.Duration {
	out := make([]time.Duration, 0, len(pairs))
	for _, p := range pairs {
		out = append(out, p.Offset())
	}
	return out
}

func TestPairOffsets(t *testing.T) {
	t.Parallel()
	m := Marks{Period: 4 * time.Second, First: time.Second}
	for _, offset := range []time.Duration{0, 5 * ms, 45 * ms, 300 * ms, 1500 * ms, -20 * ms, -700 * ms} {
		pairs, err := m.Pair(made(m, 0, 14*time.Second, offset))
		if offset.Abs() < Guard/2 {
			require.NoError(t, err, "%v", offset)
			assert.Len(t, pairs, 4, "%v: the marks at 1, 5, 9 and 13 s", offset)
		}
		require.NotEmpty(t, pairs, "%v", offset)
		for _, p := range pairs {
			assert.Equal(t, offset, p.Offset(), "the mark at %v", p.Flash)
		}
	}
	// The zero value is a mark every 10 s, the first after 5 s.
	pairs, err := Marks{}.Pair(made(Marks{}, 0, 27*time.Second, 0))
	require.NoError(t, err)
	assert.Equal(t, []Pair{{5 * time.Second, 5 * time.Second}, {15 * time.Second, 15 * time.Second}, {25 * time.Second, 25 * time.Second}}, pairs)
}

// TestPairEdges: a mark that the capture's edge or a hole cuts, on one track
// or on both, is no mark and no error.
func TestPairEdges(t *testing.T) {
	t.Parallel()
	m := Marks{Period: 4 * time.Second, First: time.Second}
	for _, start := range []time.Duration{600 * ms, 800 * ms, 1000 * ms, 1040 * ms, 1160 * ms, 1240 * ms} {
		pairs, err := m.Pair(made(m, start, 9*time.Second, 0))
		require.NoError(t, err, "from %v", start)
		assert.GreaterOrEqual(t, len(pairs), 2, "from %v", start)
	}
	// The sound ends in the middle of the last mark, and the picture goes on.
	c := made(m, 0, 10*time.Second, 0)
	c.Blocks = cutOut(c.Blocks, 9100*ms, time.Minute)
	pairs, err := m.Pair(c)
	require.NoError(t, err)
	assert.Len(t, pairs, 2)
	// Both have a hole over the mark at 5 s, not the same one.
	c = made(m, 0, 10*time.Second, 0)
	c.Pictures, c.Blocks = cutOut(c.Pictures, 4600*ms, 5400*ms), cutOut(c.Blocks, 5100*ms, 5600*ms)
	pairs, err = m.Pair(c)
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{0, 0}, offsets(pairs))
	assert.Equal(t, []time.Duration{time.Second, 9 * time.Second}, []time.Duration{pairs[0].Flash, pairs[1].Flash})
}

// TestPairProgramme: a loud or bright stretch of the programme is no mark, a
// short one without its guard included, and an edge that an encoder smears
// still is one.
func TestPairProgramme(t *testing.T) {
	t.Parallel()
	m := Marks{Period: 4 * time.Second, First: time.Second}
	c := made(m, 0, 10*time.Second, 0)
	for i, p := range c.Pictures {
		if p.At >= 2900*ms && p.At < 3100*ms {
			c.Pictures[i].Level = 235
		}
	}
	for i, b := range c.Blocks {
		switch {
		case b.At >= 2*time.Second && b.At < 2200*ms:
			c.Blocks[i].Level = -5 // louder, but the programme is loud too
		case b.At >= 980*ms && b.At < time.Second:
			c.Blocks[i].Level = -30 // a pre-echo of the burst
		}
	}
	pairs, err := m.Pair(c)
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{0, 0, 0}, offsets(pairs))
}

// TestPairOneGuard: a stretch as long as a mark with its guard on one side
// only is no mark, whichever the side and the track.
func TestPairOneGuard(t *testing.T) {
	t.Parallel()
	m := Marks{Period: 5 * time.Second, First: time.Second}
	const from, to = 3200 * ms, 3400 * ms
	for _, tt := range []struct {
		name      string
		dark, end time.Duration // the guard
	}{
		{"the front alone", from - Guard, from},
		{"the back alone", to, to + Guard},
	} {
		c := made(m, 0, 10*time.Second, 0)
		at(c.Pictures, tt.dark, tt.end, 16)
		at(c.Pictures, from, to, 235)
		pairs, err := m.Pair(c)
		require.NoError(t, err, "a flash with %s", tt.name)
		assert.Equal(t, []time.Duration{0, 0}, offsets(pairs), "a flash with %s", tt.name)

		c = made(m, 0, 10*time.Second, 0)
		at(c.Blocks, tt.dark, tt.end, math.Inf(-1))
		at(c.Blocks, from, to, -9)
		pairs, err = m.Pair(c)
		require.NoError(t, err, "a burst with %s", tt.name)
		assert.Equal(t, []time.Duration{0, 0}, offsets(pairs), "a burst with %s", tt.name)
	}
	// With both it is one, and has no partner.
	c := made(m, 0, 10*time.Second, 0)
	at(c.Pictures, from-Guard, to+Guard, 16)
	at(c.Pictures, from, to, 235)
	_, err := m.Pair(c)
	require.ErrorContains(t, err, "a flash without its burst at 3.2s")
}

// TestPairJoinsInGuard: a track that starts, or ends, inside a guard of the
// other's mark cannot show its own half whole, so nothing is missing.
func TestPairJoinsInGuard(t *testing.T) {
	t.Parallel()
	m := Marks{Period: 4 * time.Second, First: time.Second}
	for _, tt := range []struct {
		name string
		a, b time.Duration // what one track lacks
	}{
		{"the front", 0, 900 * ms},
		{"the back", 9300 * ms, time.Minute},
	} {
		c := made(m, 0, 10*time.Second, 0)
		c.Blocks = cutOut(c.Blocks, tt.a, tt.b)
		pairs, err := m.Pair(c)
		require.NoError(t, err, "sound cut in %s", tt.name)
		assert.Len(t, pairs, 2, "sound cut in %s", tt.name)
		c = made(m, 0, 10*time.Second, 0)
		c.Pictures = cutOut(c.Pictures, tt.a, tt.b)
		pairs, err = m.Pair(c)
		require.NoError(t, err, "pictures cut in %s", tt.name)
		assert.Len(t, pairs, 2, "pictures cut in %s", tt.name)
	}
}

// TestMarksCheck: marks that Filter could not place as documented are
// refused, by Pair too.
func TestMarksCheck(t *testing.T) {
	t.Parallel()
	for _, m := range []Marks{
		{},
		{Period: 2 * time.Second},
		{Period: 4 * time.Second, First: Guard},
		{Period: 4 * time.Second, First: 4 * time.Second},
		{First: 1200 * ms},
	} {
		require.NoError(t, m.Check(), "%+v", m)
	}
	for _, tt := range []struct {
		m    Marks
		want string
	}{
		{Marks{Period: 1999 * ms}, "a period of 1.999s, under 2s"},
		{Marks{Period: -4 * time.Second}, "a period of -4s, under 2s"},
		{Marks{Period: 4 * time.Second, First: 499 * ms}, "a first mark at 499ms, not between 500ms and the period of 4s"},
		{Marks{Period: 4 * time.Second, First: 4001 * ms}, "a first mark at 4.001s, not between 500ms and the period of 4s"},
		{Marks{First: -time.Second}, "a first mark at -1s, not between 500ms and the period of 10s"},
	} {
		require.EqualError(t, tt.m.Check(), "avsync: marks: "+tt.want)
		_, err := tt.m.Pair(made(Marks{}, 0, 10*time.Second, 0))
		require.EqualError(t, err, "avsync: marks: "+tt.want)
	}
}

// TestOutput: Args and SplitArgs end with the options of one measuring
// output, which a run with other outputs takes by themselves.
func TestOutput(t *testing.T) {
	t.Parallel()
	out := Output("0:v:0", "0:a:0?")
	assert.Equal(t, []string{"-map", "0:v:0", "-map", "0:a:0?", "-vf"}, out[:5])
	assert.Equal(t, "-af", out[6])
	assert.Equal(t, []string{"-f", "null", "-"}, out[8:])
	assert.Equal(t, append([]string{
		"-hide_banner", "-nostdin", "-nostats", "-loglevel", "error", "-progress", "pipe:1", "-copyts",
		"-rtsp_transport", "tcp", "-t", "2.5", "-i", "in",
	}, Output("0:v:0", "0:a:0")...), Args("in", 2500*ms, "-rtsp_transport", "tcp"))
	assert.Equal(t, append([]string{
		"-hide_banner", "-nostdin", "-nostats", "-loglevel", "error", "-progress", "pipe:1", "-copyts", "-i", "v", "-i", "a",
	}, Output("0:v:0", "1:a:0")...), SplitArgs("v", "a"))
}

func TestPairErrors(t *testing.T) {
	t.Parallel()
	m := Marks{Period: 4 * time.Second, First: time.Second}
	for _, tt := range []struct {
		name  string
		edit  func(c *Capture)
		want  string
		pairs int
	}{
		{"no burst", func(c *Capture) { at(c.Blocks, 4500*ms, 5700*ms, math.Inf(-1)) }, "a flash without its burst at 5s", 2},
		{"no flash", func(c *Capture) { at(c.Pictures, 4500*ms, 5700*ms, 16) }, "a burst without its flash at 5s", 2},
		{"no burst at all", func(c *Capture) { at(c.Blocks, 0, time.Minute, -90) }, "a flash without its burst at 1s, 5s, 9s", 0},
		{"a burst cut short", func(c *Capture) { at(c.Blocks, 5050*ms, 5200*ms, math.Inf(-1)) }, "a flash without its burst at 5s", 2},
		{"no marks", func(c *Capture) {
			at(c.Pictures, 0, time.Minute, 100)
			at(c.Blocks, 0, time.Minute, -15)
		}, "no whole mark in 250 pictures (0 holes) and 2000 blocks of sound (0 holes)", 0},
		{"no pictures", func(c *Capture) { c.Pictures = nil }, "no picture was decoded", 0},
		{"no sound", func(c *Capture) { c.Blocks = nil }, "no block of sound was decoded", 0},
		{"back in time", func(c *Capture) { c.Pictures[100].At = c.Pictures[99].At }, "the time goes back: a picture at 3.96s after one at 3.96s", 0},
		{"back in time, sound", func(c *Capture) { c.Blocks[100].At = 0 }, "the time goes back: a block of sound at 0s", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := made(m, 0, 10*time.Second, 0)
			tt.edit(&c)
			pairs, err := m.Pair(c)
			require.ErrorContains(t, err, "avsync: pair: "+tt.want)
			assert.Len(t, pairs, tt.pairs)
		})
	}
}

func TestCaptureBound(t *testing.T) {
	t.Parallel()
	assert.Zero(t, Capture{}.Picture())
	assert.Equal(t, MaxOffset, Capture{}.Bound())
	c := made(Marks{}, 0, 3*time.Second, 0)
	assert.Equal(t, 40*ms, c.Picture())
	assert.Equal(t, MaxOffset, c.Bound())
	assert.Equal(t, 100*ms, Capture{Pictures: []Sample{{0, 0}, {100 * ms, 0}, {200 * ms, 0}, {900 * ms, 0}}}.Bound())
}

// The lines of one ffmpeg run, as 6.1 and 8.0 print them.
const (
	logV0  = "frame:0    pts:540000  pts_time:6\n"
	logV0L = "lavfi.signalstats.YAVG=234.985\n"
	logV1  = "frame:1    pts:547200  pts_time:6.08\n"
	logV1L = "lavfi.signalstats.YAVG=16\n"
	logA0  = "frame:0    pts:285953  pts_time:5.95735\n"
	logA0L = "lavfi.astats.Overall.RMS_level=-inf\n"
	logAt  = "frame=12\nfps=0.00\nstream_0_0_q=-0.0\nbitrate=N/A\nout_time=00:00:03.01\nspeed=2.69x\nprogress=continue\n"
	logEnd = "frame=25\nspeed=   1x\nprogress=end\n"
)

func TestParse(t *testing.T) {
	t.Parallel()
	c, err := Parse(strings.NewReader(logV0 + logA0 + logV0L + logAt + logA0L + logV1 + logV1L + logEnd))
	require.NoError(t, err)
	assert.Equal(t, []Sample{{3 * time.Second, 234.985}, {3040 * ms, 16}}, c.Pictures)
	assert.Equal(t, []Sample{{time.Duration(142976) * time.Second / 48000, math.Inf(-1)}}, c.Blocks)

	// The filters start again; a time of 20 years, one before 0.
	late := strings.Replace(logV0, "pts:540000 ", "pts:113529600540000 ", 1)
	early := strings.Replace(logV1, "pts:547200 ", "pts:-18000 ", 1)
	c, err = Parse(strings.NewReader(logV0 + logV0L + late + logV0L + early + logV1L + logEnd))
	require.NoError(t, err)
	assert.Equal(t, []time.Duration{3 * time.Second, 630720003 * time.Second, -100 * ms},
		[]time.Duration{c.Pictures[0].At, c.Pictures[1].At, c.Pictures[2].At})
}

func TestParseErrors(t *testing.T) {
	t.Parallel()
	whole := logV0 + logV0L + logA0 + logA0L + logAt + logV1 + logV1L + logEnd
	// Cut anywhere before its end, the output is an error.
	for i := range len(whole) - 1 {
		_, err := Parse(strings.NewReader(whole[:i]))
		require.Error(t, err, "cut after %d bytes", i)
	}
	for _, tt := range []struct{ name, log, want string }{
		{"empty", "", "is cut"},
		{"no level at the end", logV0 + logEnd, "is cut"},
		{"no level", logV0 + logV1 + logEnd, "line 2: a time with no level after the one before it"},
		{"no time", logV0L + logEnd, "line 1: a level with no time before it"},
		{"the other track's time", logA0 + logV0L + logEnd, "line 2: a level with no time before it"},
		{"a lost sample", logV1 + logV1L + logEnd, "line 1: sample 1 where 0 comes next"},
		{"no time stamp", strings.Replace(logV0, "pts:540000 ", "pts:NOPTS ", 1), "line 1: a line that is neither a time nor a level"},
		{"a time out of range", strings.Replace(logV0, "pts:540000 ", "pts:900000000000000000 ", 1), "line 1: a time out of range"},
		{"a number out of range", strings.Replace(logV0, "frame:0 ", "frame:99999999999999999999 ", 1), "line 1: a number out of range"},
		{"nan", logV0 + strings.Replace(logV0L, "234.985", "nan", 1), "line 2: a level that is no number"},
		{"no number", logV0 + strings.Replace(logV0L, "234.985", "23x", 1), "line 2: a level that is no number"},
		{"another line", "Opening 'http://h/secret'\n", "line 1: a line that is neither a time nor a level"},
		{"two lines in one", "Opening 'http://h/secret'" + logV0, "line 1: a line that is neither a time nor a level"},
		{"more after the end", logEnd + logV0, "line 4: a line after the last"},
		{"a line without an end", logV0 + strings.Repeat("x", 2<<20), "line 2: bufio.Scanner: token too long"},
	} {
		_, err := Parse(strings.NewReader(tt.log))
		require.ErrorContains(t, err, "avsync: parse: ", tt.name)
		require.ErrorContains(t, err, tt.want, tt.name)
		assert.NotContains(t, err.Error(), "secret", tt.name)
	}
	_, err := Parse(strings.NewReader(logV0 + logV0L))
	require.ErrorIs(t, err, ErrCut)
}

// ffmpegRun runs ffmpeg and returns what it wrote to stdout. A failure shows
// its log without the directories of the files it was given.
func ffmpegRun(t *testing.T, ffmpeg string, args ...string) *bytes.Buffer {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	var out, log bytes.Buffer
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	cmd.Stdout, cmd.Stderr = &out, &log
	err := cmd.Run()
	said := log.String()
	for _, a := range args {
		if filepath.IsAbs(a) {
			said = strings.ReplaceAll(said, filepath.Dir(a), "…")
		}
	}
	require.NoError(t, err, "%s", said)
	assert.Empty(t, said)
	return &out
}

// TestFFmpeg makes sources with ffmpeg, shifts the sound of each by a known
// time and measures it back: the filter, the arguments and the parser against
// the program itself. The programme is loud and bright, mono at 44.1 kHz and
// stereo at 48 kHz, and the pictures come at 25 and at 30000/1001 a second.
func TestFFmpeg(t *testing.T) {
	t.Parallel()
	ffmpeg := testpeer.Require(t, "ffmpeg")
	m := Marks{Period: 3 * time.Second, First: time.Second}
	for _, tt := range []struct {
		rate, sound string
		late        time.Duration
		slack       time.Duration // a block, and a picture where the marks fall between two
	}{
		{"25", "sample_rate=48000,aformat=channel_layouts=stereo", 0, 5 * ms},
		{"25", "sample_rate=44100", 120 * ms, 5 * ms},
		{"25", "sample_rate=48000", -80 * ms, 5 * ms},
		{"30000/1001", "sample_rate=48000", 0, 39 * ms},
	} {
		t.Run(fmt.Sprintf("%s fps %v", tt.rate, tt.late), func(t *testing.T) {
			t.Parallel()
			clip := filepath.Join(t.TempDir(), "clip.nut")
			// Both tracks start a second later, since no muxer takes a time before 0.
			shift := ";[v0]setpts=PTS+1/TB[v];[a0]asetpts=PTS+" + seconds(time.Second+tt.late) + "/TB[a]"
			ffmpegRun(t, ffmpeg, "-hide_banner", "-nostdin", "-loglevel", "error",
				"-f", "lavfi", "-i", "color=white:size=160x120:rate="+tt.rate,
				"-f", "lavfi", "-i", "sine=frequency=300:"+tt.sound,
				"-filter_complex", m.Filter("0:v", "1:a", "v0", "a0")+shift,
				"-map", "[v]", "-map", "[a]", "-t", "9.5", "-c:v", "mpeg4", "-c:a", "pcm_s16le", clip)
			c, err := Parse(ffmpegRun(t, ffmpeg, Args(clip, 0)...))
			require.NoError(t, err)
			whole := c
			loud := math.Inf(-1)
			for _, b := range c.Blocks {
				if b.At >= 2*time.Second+tt.late+20*ms && b.At < 2*time.Second+tt.late+180*ms {
					loud = max(loud, b.Level)
				}
			}
			assert.InDelta(t, -9.03, loud, 0.1, "the burst's level")
			pairs, err := m.Pair(c)
			require.NoError(t, err)
			require.Len(t, pairs, 3)
			for i, p := range pairs {
				assert.InDelta(t, time.Duration(2+3*i)*time.Second, p.Flash, float64(tt.slack), "flash %d", i)
				assert.InDelta(t, tt.late, p.Offset(), float64(tt.slack), "mark %d", i)
			}

			c, err = Parse(ffmpegRun(t, ffmpeg, Args(clip, 3*time.Second)...))
			require.NoError(t, err)
			assert.InDelta(t, 4*time.Second, c.Pictures[len(c.Pictures)-1].At, float64(200*ms), "-t bounds the read")
			pairs, err = m.Pair(c)
			require.NoError(t, err)
			assert.Len(t, pairs, 1)

			// The tracks in two files, here the same one: the same times.
			split, err := Parse(ffmpegRun(t, ffmpeg, SplitArgs(clip, clip)...))
			require.NoError(t, err)
			assert.Equal(t, whole, split)
		})
	}
}
