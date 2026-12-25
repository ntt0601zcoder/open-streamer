//go:build libav

package native

import (
	"errors"
	"fmt"

	"github.com/asticode/go-astiav"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// deinterlaceGraph is the filter graph of a mode, one of three fixed texts,
// or "" for none. send_frame gives one picture for each: 25 fps of
// interlaced pictures stay 25 fps.
func deinterlaceGraph(mode picture.Deinterlace) string {
	switch mode {
	case picture.DeinterlaceAuto:
		return "bwdif=mode=send_frame:parity=auto:deint=interlaced"
	case picture.DeinterlaceTFF:
		return "bwdif=mode=send_frame:parity=tff:deint=all"
	case picture.DeinterlaceBFF:
		return "bwdif=mode=send_frame:parity=bff:deint=all"
	case picture.DeinterlaceOff:
	}
	return ""
}

// deinterlacer runs libavfilter's bwdif on the decoded pictures. bwdif reads
// the pictures before and after the one it gives, so it holds one: push
// returns the picture before the one pushed, none for the first, and drain
// the one held. Every picture comes out once, at its own PTS and size and in
// its own format. One that auto finds progressive comes out untouched, as
// late as the others.
//
// A graph drained after a single picture gives it back as it is: bwdif has
// nothing to compare it with. alone deinterlaces such a picture.
//
// The graph is built at the first picture, and again when the size, format,
// SAR or colours of the pictures change.
type deinterlacer struct {
	desc string // the graph string

	graph *astiav.FilterGraph // nil until the next picture
	key   graphKey
	src   *astiav.BuffersrcFilterContext
	sink  *astiav.BuffersinkFilterContext
}

// newDeinterlacer returns the deinterlacer of mode, nil for
// picture.DeinterlaceOff. It builds nothing yet.
func newDeinterlacer(mode picture.Deinterlace) *deinterlacer {
	desc := deinterlaceGraph(mode)
	if desc == "" {
		return nil
	}
	return &deinterlacer{desc: desc}
}

// push takes the next picture, which must have a PTS, and returns the ones
// that are ready, which the caller frees, those returned with an error too.
// fr is not changed.
func (d *deinterlacer) push(fr *astiav.Frame) ([]*astiav.Frame, error) {
	var out []*astiav.Frame
	k := keyOf(fr)
	if d.graph != nil && k != d.key {
		held, err := d.drain()
		out = held
		if err != nil {
			return out, err
		}
	}
	if d.graph == nil {
		if err := d.build(k); err != nil {
			d.free()
			return out, err
		}
		d.key = k
	}
	if err := d.src.AddFrame(fr, astiav.NewBuffersrcFlags(astiav.BuffersrcFlagKeepRef)); err != nil {
		return out, fmt.Errorf("deinterlace: add frame: %w", err)
	}
	return d.receive(out)
}

// drain returns the picture held, if any, as push does, and frees the
// graph: the next picture starts over.
func (d *deinterlacer) drain() ([]*astiav.Frame, error) {
	if d.graph == nil {
		return nil, nil
	}
	defer d.free()
	if err := d.src.AddFrame(nil, astiav.NewBuffersrcFlags()); err != nil {
		return nil, fmt.Errorf("deinterlace: flush: %w", err)
	}
	return d.receive(nil)
}

// alone deinterlaces one picture without its neighbours, from its own lines.
// The caller frees the result.
//
// bwdif interpolates in space alone only in a graph's first picture, and only
// when another follows it: one with nothing after it is compared with itself,
// found still, and left combed. So the picture is pushed again behind itself.
func (d *deinterlacer) alone(fr *astiav.Frame) (*astiav.Frame, error) {
	defer d.free()
	out, err := d.push(fr)
	if err == nil {
		var next []*astiav.Frame
		next, err = d.push(fr)
		out = append(out, next...)
	}
	if err == nil && len(out) != 1 {
		err = fmt.Errorf("deinterlace: %d pictures for one", len(out))
	}
	if err != nil {
		for _, o := range out {
			o.Free()
		}
		return nil, err
	}
	return out[0], nil
}

// receive appends every picture the graph has ready to out.
func (d *deinterlacer) receive(out []*astiav.Frame) ([]*astiav.Frame, error) {
	for {
		fr := astiav.AllocFrame()
		err := d.sink.GetFrame(fr, astiav.NewBuffersinkFlags())
		if err != nil {
			fr.Free()
			if errors.Is(err, astiav.ErrEagain) || errors.Is(err, astiav.ErrEof) {
				return out, nil
			}
			return out, fmt.Errorf("deinterlace: get frame: %w", err)
		}
		// bwdif counts in half ticks of its input.
		fr.SetPts(astiav.RescaleQ(fr.Pts(), d.sink.TimeBase(), timeBase))
		out = append(out, fr)
	}
}

// build makes the graph for pictures of k. On an error the caller frees
// what was built.
func (d *deinterlacer) build(k graphKey) error {
	g := astiav.AllocFilterGraph()
	if g == nil {
		return errors.New("deinterlace: alloc filter graph")
	}
	d.graph = g
	// One thread is enough: bwdif takes about 5 ms for a picture of
	// 1920×1080.
	g.SetThreadCount(1)
	src, err := newSource(g, "in", k)
	if err != nil {
		return fmt.Errorf("deinterlace: %w", err)
	}
	d.src = src
	d.sink, err = g.NewBuffersinkFilterContext(astiav.FindFilterByName("buffersink"), "out")
	if err != nil {
		return fmt.Errorf("deinterlace: buffersink: %w", err)
	}
	outputs := astiav.AllocFilterInOut()
	defer outputs.Free()
	outputs.SetName("in")
	outputs.SetFilterContext(src.FilterContext())
	outputs.SetPadIdx(0)
	outputs.SetNext(nil)
	inputs := astiav.AllocFilterInOut()
	defer inputs.Free()
	inputs.SetName("out")
	inputs.SetFilterContext(d.sink.FilterContext())
	inputs.SetPadIdx(0)
	inputs.SetNext(nil)
	if err := g.Parse(d.desc, inputs, outputs); err != nil {
		return fmt.Errorf("deinterlace: parse graph: %w", err)
	}
	if err := g.Configure(); err != nil {
		return fmt.Errorf("deinterlace: configure graph: %w", err)
	}
	return nil
}

// free frees the graph and the picture it holds; the next picture builds a
// new one.
func (d *deinterlacer) free() {
	if d.graph != nil {
		d.graph.Free()
	}
	d.graph, d.src, d.sink, d.key = nil, nil, nil, graphKey{}
}
