// Package avdash reads a live DASH presentation so that avsync can measure
// it. ffmpeg's own reader of a live manifest asks again for segments it has
// read and leaves others out (avsync.Args), so Fetch reads each listed segment
// once, as a player does, and Decode hands the joined segments to ffmpeg and
// puts what it printed where they belong on the presentation's timeline.
//
// The package starts no process: the caller of Decode runs ffmpeg. No error
// holds a URL or a path.
package avdash

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

const (
	// pollEvery is the time from one read of the manifest to the next.
	pollEvery = 500 * time.Millisecond
	// maxBody bounds a manifest or a segment.
	maxBody = 64 << 20
)

// Presentation is a stretch of a presentation as Fetch read it: per period,
// the joined segments of the first representation of each kind, and where
// they belong on the presentation's timeline.
type Presentation struct {
	periods []*period
}

type period struct {
	id     string
	start  time.Duration
	tracks map[string]*track // by contentType
}

// track is one track of a period.
type track struct {
	file       bytes.Buffer
	shift      time.Duration // from the media's time to the presentation's
	next       uint64        // the number after the last segment in file
	start, end time.Duration // of what file holds, on the presentation's timeline
}

// Fetch reads the live presentation whose manifest is at u: every segment
// that the manifest lists, once and in order, until the video spans d. It
// starts with what the manifest lists already, so it takes less time than d;
// ctx bounds it. A segment that left the server before it was read is an
// error, and so is a read that fails. c is the caller's to choose, and its
// idle connections are closed at the end.
func Fetch(ctx context.Context, c *http.Client, u string, d time.Duration) (*Presentation, error) {
	defer c.CloseIdleConnections()
	base, err := url.Parse(u)
	if err != nil {
		return nil, errors.New("avdash: fetch: the manifest's URL is not valid")
	}
	f := fetcher{client: c, base: base}
	p := &Presentation{}
	poll := time.NewTicker(pollEvery)
	defer poll.Stop()
	for {
		if err := f.round(ctx, p); err != nil {
			return nil, fmt.Errorf("avdash: fetch: %w", err)
		}
		if p.video() >= d {
			return p, nil
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("avdash: fetch: %w", ctx.Err())
		case <-poll.C:
		}
	}
}

// video is how long the video is that p holds, over all its periods.
func (p *Presentation) video() time.Duration {
	if len(p.periods) == 0 {
		return 0
	}
	from, to := p.periods[0].tracks["video"], p.periods[len(p.periods)-1].tracks["video"]
	if from == nil || to == nil {
		return 0
	}
	return to.end - from.start
}

// period is the period with an ID, a new one at the end when p has none.
func (p *Presentation) period(id string, start time.Duration) *period {
	for _, pd := range p.periods {
		if pd.id == id {
			return pd
		}
	}
	pd := &period{id: id, start: start, tracks: map[string]*track{}}
	p.periods = append(p.periods, pd)
	return pd
}

type fetcher struct {
	client *http.Client
	base   *url.URL
}

// round reads the manifest, and the segments it lists that p has not.
func (f fetcher) round(ctx context.Context, p *Presentation) error {
	b, err := f.get(ctx, f.base)
	if err != nil {
		return fmt.Errorf("the manifest: %w", err)
	}
	doc, err := dash.Parse(b)
	if err != nil {
		return errors.New("the manifest does not parse")
	}
	for i, pd := range doc.Periods {
		into := p.period(pd.ID, time.Duration(pd.Start))
		for _, as := range pd.AdaptationSets {
			if err := f.set(ctx, into, as); err != nil {
				return fmt.Errorf("period %d of the manifest, %s: %w", i+1, kindOf(as.ContentType), err)
			}
		}
	}
	return nil
}

// kindOf is a contentType as an error names it: a manifest's own text is not
// repeated.
func kindOf(contentType string) string {
	switch contentType {
	case "video", "audio":
		return contentType
	}
	return "another track"
}

// set reads the new segments of an adaptation set's first representation.
func (f fetcher) set(ctx context.Context, p *period, as dash.AdaptationSet) error {
	tm := as.SegmentTemplate
	if tm == nil || tm.StartNumber == nil || tm.Timeline == nil || tm.Timescale == 0 || len(as.Representations) == 0 {
		return errors.New("no numbered timeline")
	}
	first, segs := *tm.StartNumber, tm.Timeline.Resolve()
	at := func(ticks uint64) time.Duration {
		return time.Duration(float64(ticks) / float64(tm.Timescale) * float64(time.Second))
	}
	read := func(pattern string, number uint64) ([]byte, error) {
		ref, err := f.base.Parse(strings.NewReplacer(
			"$RepresentationID$", as.Representations[0].ID, "$Number$", strconv.FormatUint(number, 10)).Replace(pattern))
		if err != nil {
			return nil, errors.New("a segment's URL is not valid")
		}
		return f.get(ctx, ref)
	}
	tr := p.tracks[as.ContentType]
	if tr == nil {
		if len(segs) == 0 {
			return nil
		}
		b, err := read(tm.Initialization, 0)
		if err != nil {
			return fmt.Errorf("the initialization segment: %w", err)
		}
		tr = &track{shift: p.start - at(tm.PresentationTimeOffset), next: first}
		tr.start = tr.shift + at(segs[0].T)
		tr.end = tr.start
		tr.file.Write(b)
		p.tracks[as.ContentType] = tr
	}
	if first > tr.next {
		return fmt.Errorf("the list starts at segment %d, and %d was not read", first, tr.next)
	}
	for n := tr.next; n < first+uint64(len(segs)); n++ {
		b, err := read(tm.Media, n)
		if err != nil {
			return fmt.Errorf("segment %d: %w", n, err)
		}
		tr.file.Write(b)
		seg := segs[n-first]
		tr.next, tr.end = n+1, tr.shift+at(seg.T+seg.D)
	}
	return nil
}

// get reads the body at u.
func (f fetcher) get(ctx context.Context, u *url.URL) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, errors.New("the URL is not valid")
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, bare(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, bare(err)
	}
	if len(b) > maxBody {
		return nil, errors.New("a body over the limit")
	}
	return b, nil
}

// bare is err without the URL or the path that it names.
func bare(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err
	}
	return err
}

// Decode writes the joined segments into dir, two files a period, and gives
// run the arguments of an ffmpeg run over each period in turn
// (avsync.SplitArgs). run returns what ffmpeg wrote to stdout. The samples
// are moved to the presentation's timeline, and those outside their period
// are left out. The files stay in dir, which is the caller's.
func (p *Presentation) Decode(dir string, run func(args []string) ([]byte, error)) (avsync.Capture, error) {
	if len(p.periods) == 0 {
		return avsync.Capture{}, errors.New("avdash: decode: nothing was read")
	}
	var out avsync.Capture
	for i, pd := range p.periods {
		video, audio := pd.tracks["video"], pd.tracks["audio"]
		if video == nil || audio == nil {
			return avsync.Capture{}, fmt.Errorf("avdash: decode: period %d has not both tracks", i+1)
		}
		files := [2]string{filepath.Join(dir, fmt.Sprintf("v%d.mp4", i)), filepath.Join(dir, fmt.Sprintf("a%d.mp4", i))}
		for j, tr := range []*track{video, audio} {
			if err := os.WriteFile(files[j], tr.file.Bytes(), 0o600); err != nil {
				return avsync.Capture{}, fmt.Errorf("avdash: decode: write period %d: %w", i+1, bare(err))
			}
		}
		text, err := run(avsync.SplitArgs(files[0], files[1]))
		if err != nil {
			return avsync.Capture{}, fmt.Errorf("avdash: decode: period %d: %w", i+1, err)
		}
		c, err := avsync.Parse(bytes.NewReader(text))
		if err != nil {
			return avsync.Capture{}, fmt.Errorf("avdash: decode: period %d: %w", i+1, err)
		}
		end := time.Duration(math.MaxInt64)
		if i+1 < len(p.periods) {
			end = p.periods[i+1].start
		}
		out.Pictures = append(out.Pictures, placed(c.Pictures, video.shift, pd.start, end)...)
		out.Blocks = append(out.Blocks, placed(c.Blocks, audio.shift, pd.start, end)...)
	}
	return out, nil
}

// placed is s moved by shift, without what is outside [start, end).
func placed(s []avsync.Sample, shift, start, end time.Duration) []avsync.Sample {
	out := make([]avsync.Sample, 0, len(s))
	for _, x := range s {
		if x.At += shift; x.At >= start && x.At < end {
			out = append(out, x)
		}
	}
	return out
}
