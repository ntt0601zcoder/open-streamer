package avsync

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	// timeRE is the first of the two lines of a sample: its number and its
	// time, doubled, and odd for the sound (runArgs).
	timeRE = regexp.MustCompile(`^frame:(\d+) +pts:(-?\d+) +pts_time:\S+$`)
	// progressRE is a line of -progress, such as "out_time=00:00:03.01".
	progressRE = regexp.MustCompile(`^[a-z0-9_]+=`)
)

// endLine is the last line of -progress, after every sample.
const endLine = "progress=end"

// ErrCut is the error of an output without its last line: ffmpeg was killed or
// has failed, or what it wrote was cut.
var ErrCut = errors.New("the output of ffmpeg is cut: its last line is missing")

// reading is one track as its lines come: the time of a sample, then its
// level.
type reading struct {
	rate    int64
	out     *[]Sample
	next    uint64 // the number that the next sample carries
	at      time.Duration
	pending bool // the time came, and the level has not
}

// time takes the number and the doubled time of a sample.
func (r *reading) time(number string, pts int64) error {
	if r.pending {
		return errors.New("a time with no level after the one before it")
	}
	n, err := strconv.ParseUint(number, 10, 63)
	if err != nil {
		return errors.New("a number out of range")
	}
	// ffmpeg builds its filters again when the picture's size or the sound's
	// format changes, and they count from 0 again.
	if n != r.next && n != 0 {
		return fmt.Errorf("sample %d where %d comes next", n, r.next)
	}
	pts >>= 1
	r.at = time.Duration(pts/r.rate)*time.Second + time.Duration(pts%r.rate*int64(time.Second)/r.rate)
	r.next, r.pending = n+1, true
	return nil
}

func (r *reading) level(text string) error {
	level, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(level) || math.IsInf(level, 1) {
		return errors.New("a level that is no number")
	}
	if !r.pending {
		return errors.New("a level with no time before it")
	}
	r.pending = false
	*r.out = append(*r.out, Sample{At: r.at, Level: level})
	return nil
}

// Parse reads what an ffmpeg run with Args or SplitArgs wrote to stdout. An
// output that is cut (ErrCut), or that has a line which is not theirs or not
// in its place, is an error, never a shorter capture.
func Parse(r io.Reader) (Capture, error) {
	var c Capture
	video := reading{rate: pictureRate, out: &c.Pictures}
	audio := reading{rate: blockRate, out: &c.Blocks}
	line := func(text string) error {
		if m := timeRE.FindStringSubmatch(text); m != nil {
			// 48 bits are 46 years of doubled 48 kHz.
			pts, err := strconv.ParseInt(m[2], 10, 48)
			if err != nil {
				return errors.New("a time out of range")
			}
			if pts&1 == 0 {
				return video.time(m[1], pts)
			}
			return audio.time(m[1], pts)
		}
		if v, ok := strings.CutPrefix(text, keyVideo+"="); ok {
			return video.level(v)
		}
		if v, ok := strings.CutPrefix(text, keyAudio+"="); ok {
			return audio.level(v)
		}
		if !progressRE.MatchString(text) {
			return errors.New("a line that is neither a time nor a level")
		}
		return nil
	}
	ended := false
	sc := bufio.NewScanner(r)
	n := 0
	for sc.Scan() {
		n++
		if ended {
			return Capture{}, fmt.Errorf("avsync: parse: line %d: a line after the last", n)
		}
		if err := line(sc.Text()); err != nil {
			return Capture{}, fmt.Errorf("avsync: parse: line %d: %w", n, err)
		}
		ended = sc.Text() == endLine
	}
	if err := sc.Err(); err != nil {
		return Capture{}, fmt.Errorf("avsync: parse: line %d: %w", n+1, err)
	}
	if !ended || video.pending || audio.pending {
		return Capture{}, fmt.Errorf("avsync: parse: %w", ErrCut)
	}
	return c, nil
}
