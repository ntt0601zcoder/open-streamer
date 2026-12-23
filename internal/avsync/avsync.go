// Package avsync measures how far apart the picture and the sound of a stream
// are, on what a decoder shows and plays and not on the timestamps alone.
//
// A source with marks (Marks.Filter) shows a white flash and plays a tone
// burst that start at the same instant, again and again. ffmpeg decodes any
// output of that source (Args) and prints the brightness of each picture and
// the level of each few milliseconds of sound, with their times. Parse reads
// what it printed, and Marks.Pair finds the marks in it and says how long
// after its flash each burst starts.
//
// The package runs nothing itself: the caller runs ffmpeg, 6.1 or later, and
// hands over what it wrote to stdout. Offsets below half of the marks' period
// are measured; one near a whole number of periods looks like none.
package avsync

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	// MarkLength is how long a flash and its burst last.
	MarkLength = 200 * time.Millisecond
	// Guard is how long the picture is black and the sound silent on each
	// side of a mark, so that no programme hides it or looks like one.
	Guard = 500 * time.Millisecond
	// MaxOffset is the largest difference between an output's offset and its
	// source's that counts as in step (see Capture.Bound).
	MaxOffset = 45 * time.Millisecond

	defaultPeriod = 10 * time.Second
	// minPeriod keeps the guards of two marks apart.
	minPeriod = 2 * time.Second
	// markTone and markLevel are the burst: a sine far above the levels that
	// tell it from silence, whatever a codec does to it.
	markTone  = 1000
	markLevel = 0.5

	// pictureRate and blockRate are the time bases that the times are printed
	// in: ffmpeg prints seconds with six digits only, too few for a stream
	// that has run for hours.
	pictureRate = 90000
	blockRate   = 48000
	// blockSamples is a block of sound, 5 ms.
	blockSamples = 240
	keyVideo     = "lavfi.signalstats.YAVG"
	keyAudio     = "lavfi.astats.Overall.RMS_level"
)

// Marks says when a source's marks come. The zero value is a mark every
// 10 s, the first after 5 s. Check tells whether the times are in range.
type Marks struct {
	// Period is the time from one mark to the next, 10 s when 0. It is at
	// least 2 s, so that the guards of two marks never meet.
	Period time.Duration
	// First is the time of the first mark, half a period when 0. It is
	// between Guard and Period. On the start of a picture the flash and the
	// burst start together; elsewhere the flash waits for the next picture.
	First time.Duration
}

func (m Marks) timing() (period, first time.Duration) {
	period, first = m.Period, m.First
	if period == 0 {
		period = defaultPeriod
	}
	if first == 0 {
		first = period / 2
	}
	return period, first
}

// Check returns an error when the marks are out of the ranges that Marks
// gives. Filter places such marks wrongly and says nothing, so Pair asks too.
func (m Marks) Check() error {
	period, first := m.timing()
	if period < minPeriod {
		return fmt.Errorf("avsync: marks: a period of %v, under %v", period, minPeriod)
	}
	if first < Guard || first > period {
		return fmt.Errorf("avsync: marks: a first mark at %v, not between %v and the period of %v", first, Guard, period)
	}
	return nil
}

// Filter is the ffmpeg filter graph (-filter_complex) that puts the marks on
// the video of the pad videoIn and on the audio of audioIn (such as "0:v" and
// "1:a"), whose timestamps start at 0, and hands them on as videoOut and
// audioOut. The audio comes out as 48 kHz stereo, the same in both channels.
func (m Marks) Filter(videoIn, audioIn, videoOut, audioOut string) string {
	period, first := m.timing()
	// in is 1 for the times from start, for length, of each period. A
	// picture's time is a rounded quotient, so half a millisecond keeps the
	// picture on the edge inside.
	in := func(start, length, slack time.Duration) string {
		return "lt(mod(t+" + seconds(period-start+slack) + "," + seconds(period) + ")," + seconds(length) + ")"
	}
	const slack = 500 * time.Microsecond
	guarded := MarkLength + 2*Guard
	box := func(color, when string) string {
		return "drawbox=x=0:y=0:w=iw:h=ih:color=" + color + ":t=fill:enable='" + when + "'"
	}
	// The expression is evaluated for each sample, so it runs once, on mono,
	// and pan copies the result. aformat would make stereo of mono 3 dB lower,
	// and aeval's own output has no named layout, which some encoders refuse.
	tone := "val(0)*(1-" + in(first-Guard, guarded, 0) + ")+" +
		strconv.FormatFloat(markLevel, 'f', -1, 64) + "*sin(2*PI*" + strconv.Itoa(markTone) + "*t)*" + in(first, MarkLength, 0)
	return "[" + videoIn + "]" + box("black", in(first-Guard, guarded, slack)) + "," + box("white", in(first, MarkLength, slack)) + "[" + videoOut + "];" +
		"[" + audioIn + "]aformat=sample_rates=48000:channel_layouts=mono,aeval=exprs='" + tone + "':c=mono,pan=stereo|c0=c0|c1=c0[" + audioOut + "]"
}

// seconds is d as an ffmpeg expression takes it.
func seconds(d time.Duration) string { return strconv.FormatFloat(d.Seconds(), 'f', -1, 64) }

// Args are the arguments of an ffmpeg run that decodes the first video and
// the first audio track of input for d, or to its end when d is 0, and prints
// what Parse reads to stdout; stderr has its errors alone. opts go before the
// input, such as "-rtsp_transport", "tcp". The times printed are the stream's
// own (-copyts).
//
// Do not give it a live DASH manifest: ffmpeg's reader of one, seen with 8.0,
// can ask again for a segment it has read, and leave others out, so Marks.Pair
// reports a time that goes back. Give it the joined segments (SplitArgs).
func Args(input string, d time.Duration, opts ...string) []string {
	args := slices.Clone(opts)
	if d > 0 {
		args = append(args, "-t", seconds(d))
	}
	return runArgs(append(args, "-i", input), Output("0:v:0", "0:a:0"))
}

// SplitArgs is Args for a video and an audio track in files of their own,
// such as the joined segments of a DASH presentation, read to their ends.
func SplitArgs(video, audio string) []string {
	return runArgs([]string{"-i", video, "-i", audio}, Output("0:v:0", "1:a:0"))
}

// runArgs are the arguments around the inputs. -progress ends the output with
// a line of its own. The log would not do: ffmpeg writes a line of it in
// pieces, and those of two threads mix.
func runArgs(inputs, output []string) []string {
	args := append([]string{"-hide_banner", "-nostdin", "-nostats", "-loglevel", "error", "-progress", "pipe:1", "-copyts"}, inputs...)
	return append(args, output...)
}

// Output are the options of one ffmpeg output that measures: it prints what
// Parse reads of the streams that the two -map values name to stdout. Args
// and SplitArgs hold it; it is for a run that has other outputs too, such as
// one that decodes every stream. An audio of "0:a:0?" lets an input without
// sound pass, which then prints pictures alone.
//
// Parse needs two global options that such a run gives itself: "-progress",
// "pipe:1", whose last line ends the text, and "-copyts" for the stream's own
// times. Nothing else may write to stdout.
//
// The two filters that print share stdout, and each writes a line at once
// (direct), but a time's line does not say which of the two it is from: the
// times are doubled, and those of the sound odd.
func Output(video, audio string) []string {
	printed := func(key string) string { return "metadata=print:direct=1:file=-:key=" + key }
	return []string{
		"-map", video, "-map", audio,
		"-vf", "format=yuv420p,signalstats,settb=1/" + strconv.Itoa(pictureRate) + ",setpts=2*PTS," + printed(keyVideo),
		"-af", "aresample=" + strconv.Itoa(blockRate) + ",asetnsamples=n=" + strconv.Itoa(blockSamples) + ":p=0," +
			"astats=metadata=1:reset=1:measure_perchannel=none:measure_overall=RMS_level,asetpts=2*PTS+1,a" + printed(keyAudio),
		"-f", "null", "-",
	}
}

// Sample is a picture and its mean brightness, 16 for black and 235 for
// white, or a block of sound and its level in dB below full scale.
type Sample struct {
	At    time.Duration // when it starts, on the stream's timeline
	Level float64
}

// Capture is what Parse read: every picture and every block of sound.
type Capture struct {
	Pictures, Blocks []Sample
}

// Picture is how long one picture of the capture stays on the screen, 0 for a
// capture of fewer than two.
func (c Capture) Picture() time.Duration { return interval(c.Pictures) }

// Bound is how far an output's offset may be from its source's: MaxOffset, or
// one picture where that is longer, since a flash cannot start between two.
func (c Capture) Bound() time.Duration { return max(MaxOffset, c.Picture()) }

// interval is the median time from one sample to the next.
func interval(s []Sample) time.Duration {
	if len(s) < 2 {
		return 0
	}
	steps := make([]time.Duration, 0, len(s)-1)
	for i := 1; i < len(s); i++ {
		steps = append(steps, s[i].At-s[i-1].At)
	}
	slices.Sort(steps)
	return steps[len(steps)/2]
}

// list is times as an error prints them.
func list(at []time.Duration) string {
	s := make([]string, 0, len(at))
	for _, t := range at {
		s = append(s, t.Round(time.Millisecond).String())
	}
	return strings.Join(s, ", ")
}
