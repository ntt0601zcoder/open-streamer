package load

import (
	"bytes"
	"context"
	"errors"
	"os"
	"slices"
	"strconv"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync/avdash"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

const (
	// MinPairs is how many pairs a measure takes: with fewer, one mark that is
	// off would look like a drift.
	MinPairs = 3
	// MeasureCap is how many bytes of a probe's stdout are kept. 20 s print
	// about 0.4 MB.
	MeasureCap = 4 << 20
)

// AV is a measure of an output's sound against its picture.
type AV struct {
	// Got is "paired", "unpaired" (fewer than MinPairs pairs), "no-sound" or
	// "error" (what ffmpeg printed cannot be read, or shows no picture).
	Got string
	// Median is the median offset of the pairs in ms, positive when the sound
	// is late, and 0 unless Got is "paired".
	Median float64
	Pairs  int
	// Lines is how many lines ffmpeg printed on stderr in the runs of
	// MeasureDASH, one that failed included: the decode errors of a DASH
	// output. ReadAV leaves it 0, for the lines of its probe are the Proc's.
	Lines int
}

// ReadAV is the measure of a probe, from what it printed. A mark whose half
// is missing costs that mark alone.
func ReadAV(stdout []byte) AV {
	if len(stdout) > MeasureCap {
		return AV{Got: "error"}
	}
	c, err := avsync.Parse(bytes.NewReader(stdout))
	if err != nil {
		return AV{Got: "error"}
	}
	return measure(c)
}

func measure(c avsync.Capture) AV {
	switch {
	case len(c.Pictures) == 0:
		return AV{Got: "error"}
	case len(c.Blocks) == 0:
		return AV{Got: "no-sound"}
	}
	// The error says which mark has no partner. What counts is how many have
	// one, and those come with it.
	pairs, _ := marks.Pair(c)
	if len(pairs) < MinPairs {
		return AV{Got: "unpaired", Pairs: len(pairs)}
	}
	off := make([]float64, 0, len(pairs))
	for _, p := range pairs {
		off = append(off, float64(p.Offset().Microseconds())/1000)
	}
	slices.Sort(off)
	n := len(off)
	return AV{Got: "paired", Median: (off[(n-1)/2] + off[n/2]) / 2, Pairs: n}
}

// MeasureDASH is the measure of a DASH row, from what avdash.Fetch read
// beside its probe. Call it once the probe has ended: it decodes the joined
// segments in the container probe-<slot>, one run a period. dir, an absolute
// path that the call has to itself, is made for the files and removed at the
// end; what a crash left there goes first. A failure is Got "error". Lines
// counts what ffmpeg printed over all the runs.
func MeasureDASH(ctx context.Context, r Runner, p soak.Plan, slot int, pres *avdash.Presentation, dir string) AV {
	if pres == nil || os.RemoveAll(dir) != nil || os.Mkdir(dir, 0o700) != nil {
		return AV{Got: "error"}
	}
	defer func() { _ = os.RemoveAll(dir) }()
	lines := 0
	c, err := pres.Decode(dir, func(args []string) ([]byte, error) {
		s := ffmpeg(p, probeName+strconv.Itoa(slot), args)
		s.KeepStdout, s.CountStderr = true, true
		s.Mounts = []Mount{{Host: dir, Container: dir, ReadOnly: true}}
		run, err := r.Start(ctx, s)
		if err != nil {
			return nil, err
		}
		err = run.Wait()
		lines += run.StderrLines()
		if err != nil {
			return nil, err
		}
		out := run.Stdout()
		if len(out) > MeasureCap {
			return nil, errors.New("load: measure: more output than a measure prints")
		}
		return out, nil
	})
	if err != nil {
		return AV{Got: "error", Lines: lines}
	}
	av := measure(c)
	av.Lines = lines
	return av
}
