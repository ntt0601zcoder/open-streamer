//go:build libav

package native

import (
	"errors"
	"fmt"
	"strings"

	"github.com/asticode/go-astiav"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/codecs"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/picture"
)

// shapeOf returns the geometry that shapes the picture fr for the rung r,
// with its codec's minimum side.
func shapeOf(r Rung, fr *astiav.Frame) (picture.Geometry, error) {
	return shapeAtLeast(r, fr, codecs.MinSide(r.Codec))
}

// shapeAtLeast is shapeOf with a minimum side of its own; 0 for none.
func shapeAtLeast(r Rung, fr *astiav.Frame, minSide int) (picture.Geometry, error) {
	sar := fr.SampleAspectRatio()
	g, err := picture.Shape(fr.Width(), fr.Height(), sar.Num(), sar.Den(), r.Width, r.Height, r.Resize, minSide)
	if err != nil {
		return g, fmt.Errorf("video shape: %w", err)
	}
	return g, nil
}

// clampText says which side of rung idx's output g was raised to its
// codec's minimum for the picture fr, and from what.
func clampText(idx int, r Rung, fr *astiav.Frame, g picture.Geometry) string {
	side, from, to := "height", 0, g.OutH
	if raw, err := shapeAtLeast(r, fr, 0); err == nil {
		from = raw.OutH
		if raw.OutH == g.OutH {
			side, from, to = "width", raw.OutW, g.OutW
		}
	}
	return fmt.Sprintf("rung %d: %s %d raised to %d, the %s minimum", idx, side, from, to, codecs.Name(r.Codec))
}

// graphString is the filter graph of a rung with both sides: only integers
// and the fixed words scale, crop, pad, setsar and format, and pix's name,
// which is one of yuv420p, yuv420p10le and p010le. pix is the pixel format
// of the encoder the rung opened, after any NVENC fallback.
func graphString(g picture.Geometry, pix astiav.PixelFormat) string {
	var b strings.Builder
	fmt.Fprintf(&b, "scale=w=%d:h=%d:flags=bicubic", g.ScaleW, g.ScaleH)
	switch {
	case g.CropW != 0:
		fmt.Fprintf(&b, ",crop=w=%d:h=%d:x=%d:y=%d", g.CropW, g.CropH, g.CropX, g.CropY)
	case g.OutW != g.ScaleW || g.OutH != g.ScaleH:
		fmt.Fprintf(&b, ",pad=w=%d:h=%d:x=%d:y=%d:color=black", g.OutW, g.OutH, g.PadX, g.PadY)
	}
	if g.Square {
		b.WriteString(",setsar=1")
	}
	fmt.Fprintf(&b, ",format=pix_fmts=%s", pix.Name())
	return b.String()
}

// limitedRange ends the graph of a full-range source: the scale filter
// then converts it to the limited range every rung is encoded and signalled
// in, as libswscale does on the path of one side.
const limitedRange = ",format=color_ranges=tv"

// shaper turns decoded pictures into a rung's, of the size geo gives and in
// the pixel format pix of the encoder the rung opened. A rung with one side
// scales with libswscale, as before the resize modes; one with both runs a
// libavfilter graph (graphString). Either is built at the first picture,
// and again when the picture's size, format, SAR or colours change, as
// when a watermark is set or removed.
type shaper struct {
	rung Rung
	geo  picture.Geometry   // of the last picture; its output size never changes
	pix  astiav.PixelFormat // set once the encoder is open, before apply

	key   graphKey // of what is built; valid with sws or graph
	sws   *astiav.SoftwareScaleContext
	graph *astiav.FilterGraph
	src   *astiav.BuffersrcFilterContext
	sink  *astiav.BuffersinkFilterContext
	out   *astiav.Frame // the graph's last picture
}

// newShaper returns the shaper of r for pictures like fr. It builds nothing
// yet.
func newShaper(r Rung, fr *astiav.Frame) (shaper, error) {
	g, err := shapeOf(r, fr)
	return shaper{rung: r, geo: g}, err
}

// apply shapes fr into a new frame with fr's PTS and nothing else of its
// properties (no side data, no flags), so that every rung's encoder is fed
// alike whatever its shape. The caller frees it.
func (s *shaper) apply(fr *astiav.Frame) (*astiav.Frame, error) {
	if err := s.ensure(fr); err != nil {
		return nil, err
	}
	dst := astiav.AllocFrame()
	dst.SetWidth(s.geo.OutW)
	dst.SetHeight(s.geo.OutH)
	dst.SetPixelFormat(s.pix)
	if err := dst.AllocBuffer(0); err != nil {
		dst.Free()
		return nil, fmt.Errorf("video shape: alloc %dx%d: %w", s.geo.OutW, s.geo.OutH, err)
	}
	fill := s.filter
	if s.sws != nil {
		fill = s.scale
	}
	if err := fill(fr, dst); err != nil {
		dst.Free()
		return nil, err
	}
	dst.SetPts(fr.Pts())
	return dst, nil
}

// scale fills dst with fr through libswscale.
func (s *shaper) scale(fr, dst *astiav.Frame) error {
	if err := s.sws.ScaleFrame(fr, dst); err != nil {
		return fmt.Errorf("video shape: scale to %dx%d: %w", s.geo.OutW, s.geo.OutH, err)
	}
	return nil
}

// filter fills dst with fr through the graph, which gives one picture for
// each.
func (s *shaper) filter(fr, dst *astiav.Frame) error {
	s.out.Unref()
	if err := s.src.AddFrame(fr, astiav.NewBuffersrcFlags(astiav.BuffersrcFlagKeepRef)); err != nil {
		return fmt.Errorf("video shape: add frame: %w", err)
	}
	err := s.sink.GetFrame(s.out, astiav.NewBuffersinkFlags())
	switch {
	case errors.Is(err, astiav.ErrEagain):
		return errors.New("video shape: graph held a frame")
	case err != nil:
		return fmt.Errorf("video shape: get frame: %w", err)
	}
	if err := s.out.Copy(dst); err != nil {
		return fmt.Errorf("video shape: copy frame: %w", err)
	}
	return nil
}

// ensure builds the scaler or the graph for pictures like fr. The output
// keeps the size the encoder was opened at: a source whose size changes has
// a new Config, so a new build and new encoders. Should a decoder still
// find another size within a build, and a rung's output change with it, the
// picture is scaled to the encoder's size: a new one would change the
// rung's Config within an epoch.
func (s *shaper) ensure(fr *astiav.Frame) error {
	k := keyOf(fr)
	if (s.sws != nil || s.graph != nil) && k == s.key {
		return nil
	}
	s.free()
	g, err := shapeOf(s.rung, fr)
	if err != nil {
		return err
	}
	if w, h := s.geo.OutW, s.geo.OutH; g.OutW != w || g.OutH != h {
		g = picture.Geometry{OutW: w, OutH: h, ScaleW: w, ScaleH: h, Square: g.Square}
	}
	s.geo, s.key = g, k
	if g.Square {
		if err := s.build(k); err != nil {
			s.free()
			return err
		}
		return nil
	}
	s.sws, err = astiav.CreateSoftwareScaleContext(k.w, k.h, k.pf, g.OutW, g.OutH, s.pix,
		astiav.NewSoftwareScaleContextFlags(astiav.SoftwareScaleContextFlagBicubic))
	if err != nil {
		s.sws = nil
		return fmt.Errorf("video shape: %dx%d %s to %dx%d: %w", k.w, k.h, k.pf, g.OutW, g.OutH, err)
	}
	return nil
}

// build makes the graph for pictures of k. On an error the caller frees
// what was built.
func (s *shaper) build(k graphKey) error {
	g := astiav.AllocFilterGraph()
	if g == nil {
		return errors.New("video shape: alloc filter graph")
	}
	s.graph = g
	// One thread, as libswscale's own path: a ladder has a graph per rung.
	g.SetThreadCount(1)
	src, err := newSource(g, "in", k)
	if err != nil {
		return fmt.Errorf("video shape: %w", err)
	}
	s.src = src
	s.sink, err = g.NewBuffersinkFilterContext(astiav.FindFilterByName("buffersink"), "out")
	if err != nil {
		return fmt.Errorf("video shape: buffersink: %w", err)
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
	inputs.SetFilterContext(s.sink.FilterContext())
	inputs.SetPadIdx(0)
	inputs.SetNext(nil)
	desc := graphString(s.geo, s.pix)
	if k.cr == astiav.ColorRangeJpeg || strings.HasPrefix(k.pf.Name(), "yuvj") {
		desc += limitedRange
	}
	if err := g.Parse(desc, inputs, outputs); err != nil {
		return fmt.Errorf("video shape: parse graph: %w", err)
	}
	if err := g.Configure(); err != nil {
		return fmt.Errorf("video shape: configure graph: %w", err)
	}
	if s.out == nil {
		s.out = astiav.AllocFrame()
	}
	return nil
}

// free releases the scaler and the graph; the next picture builds one
// again.
func (s *shaper) free() {
	if s.out != nil {
		s.out.Free()
	}
	if s.graph != nil {
		s.graph.Free()
	}
	if s.sws != nil {
		s.sws.Free()
	}
	s.out, s.graph, s.src, s.sink, s.sws = nil, nil, nil, nil, nil
}
