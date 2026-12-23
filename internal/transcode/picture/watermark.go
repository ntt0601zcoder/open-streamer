package picture

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"image/png"
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Position is where a watermark sits in the picture.
type Position uint8

// Watermark positions.
const (
	TopLeft Position = iota
	TopRight
	BottomLeft
	BottomRight
	Center
)

// Watermark limits.
const (
	MaxTextBytes  = 256
	MaxImageBytes = 1 << 20
	MaxImageSide  = 2048
)

// Watermark is the overlay drawn on every encoded picture. Text and Image are
// mutually exclusive.
type Watermark struct {
	Text       string   // Exclusive with Image.
	Image      []byte   // PNG or JPEG file bytes.
	Position   Position // Zero value is top-left.
	OpacityPct int      // 1..100; 0 means 100.
	SizePct    int      // Text: 1..50, 0 means 5; image: 1..100, 0 means 15.
	TimeZone   string   // IANA name; "" means UTC.

	// MarginXPct and MarginYPct are the distances from the corner, 0..100
	// percent of the picture's width and height; nil is Margin. Neither goes
	// with Center. See Margins and PositionExpr.
	MarginXPct, MarginYPct *float64

	// Font is a TrueType or OpenType file; text only; nil means the built-in DejaVu Sans. Its bytes are
	// immutable once set: holders share the slice and nobody copies or changes it (R-E8).
	Font []byte
}

// Validate reports whether w can be built. An image is decoded in full, so
// what the host accepts the child can build; a font passes CheckFont. Its
// error reads "watermark: <why>", and errors.Unwrap of it is <why> alone,
// for a caller whose own message already says "watermark".
func (w Watermark) Validate() error {
	if err := w.problem(); err != nil {
		return fmt.Errorf("watermark: %w", err)
	}
	return nil
}

// problem is why w cannot be built, without the word "watermark".
func (w Watermark) problem() error {
	hasText, hasImage := w.Text != "", len(w.Image) > 0
	switch {
	case !hasText && !hasImage:
		return errors.New("neither text nor image")
	case hasText && hasImage:
		return errors.New("text and image are exclusive")
	case len(w.Font) > 0 && !hasText:
		return errors.New("a font needs text")
	}
	if w.Position > Center {
		return fmt.Errorf("position %d out of range", w.Position)
	}
	if w.OpacityPct < 0 || w.OpacityPct > 100 {
		return fmt.Errorf("opacity %d out of range 0..100", w.OpacityPct)
	}
	for _, m := range []*float64{w.MarginXPct, w.MarginYPct} {
		switch {
		case m == nil:
		case w.Position == Center:
			return errors.New("the centre takes no margin")
		case !(*m >= 0 && *m <= 100): // NaN too
			return fmt.Errorf("margin %v out of range 0..100", *m)
		}
	}
	if _, err := w.location(); err != nil {
		return err
	}
	if hasText {
		if w.SizePct < 0 || w.SizePct > 50 {
			return fmt.Errorf("text size %d out of range 0..50", w.SizePct)
		}
		if len(w.Font) > 0 {
			if err := CheckFont(w.Font); err != nil {
				return err
			}
		}
		return validateText(w.Text)
	}
	if w.SizePct < 0 || w.SizePct > 100 {
		return fmt.Errorf("image size %d out of range 0..100", w.SizePct)
	}
	if _, err := DecodeImage(w.Image); err != nil {
		return err
	}
	return nil
}

func validateText(s string) error {
	if len(s) > MaxTextBytes {
		return fmt.Errorf("text is %d bytes, over %d", len(s), MaxTextBytes)
	}
	if !utf8.ValidString(s) {
		return errors.New("text is not valid UTF-8")
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' {
			if i+1 >= len(s) {
				return errors.New("text ends in a lone %")
			}
			i++
			if !isDirective(s[i]) && s[i] != '%' {
				return fmt.Errorf("unknown directive %%%c", s[i])
			}
		}
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return errors.New("text has a control character")
		}
	}
	return nil
}

func isDirective(c byte) bool {
	switch c {
	case 'Y', 'm', 'd', 'H', 'M', 'S':
		return true
	}
	return false
}

// Resolved returns w with defaults filled in. Call it after Validate.
func (w Watermark) Resolved() Watermark {
	if w.OpacityPct == 0 {
		w.OpacityPct = 100
	}
	if w.SizePct == 0 {
		if len(w.Image) > 0 {
			w.SizePct = 15
		} else {
			w.SizePct = 5
		}
	}
	return w
}

// Location returns the time zone of the text clock.
func (w Watermark) Location() (*time.Location, error) {
	loc, err := w.location()
	if err != nil {
		return nil, fmt.Errorf("watermark: %w", err)
	}
	return loc, nil
}

// location is Location without the word "watermark" in its error.
func (w Watermark) location() (*time.Location, error) {
	if w.TimeZone == "" {
		return time.UTC, nil
	}
	if w.TimeZone == "Local" {
		return nil, errors.New("time zone must be an IANA name, not Local")
	}
	loc, err := time.LoadLocation(w.TimeZone)
	if err != nil {
		return nil, fmt.Errorf("time zone %q: %w", w.TimeZone, err)
	}
	return loc, nil
}

// HasTime reports whether text has any directive other than %%.
func HasTime(text string) bool {
	for i := 0; i+1 < len(text); i++ {
		if text[i] != '%' {
			continue
		}
		if text[i+1] != '%' {
			return true
		}
		i++
	}
	return false
}

// FormatText expands the directives of text for t, which is already in the
// watermark's zone. %% becomes %.
func FormatText(text string, t time.Time) string {
	if !strings.Contains(text, "%") {
		return text
	}
	var b strings.Builder
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c != '%' || i+1 >= len(text) {
			b.WriteByte(c)
			continue
		}
		i++
		switch text[i] {
		case 'Y':
			fmt.Fprintf(&b, "%04d", t.Year())
		case 'm':
			fmt.Fprintf(&b, "%02d", int(t.Month()))
		case 'd':
			fmt.Fprintf(&b, "%02d", t.Day())
		case 'H':
			fmt.Fprintf(&b, "%02d", t.Hour())
		case 'M':
			fmt.Fprintf(&b, "%02d", t.Minute())
		case 'S':
			fmt.Fprintf(&b, "%02d", t.Second())
		case '%':
			b.WriteByte('%')
		default:
			b.WriteByte('%')
			b.WriteByte(text[i])
		}
	}
	return b.String()
}

// DecodeImage decodes a PNG or JPEG within the limits (size, then
// DecodeConfig, then a full decode) as straight-alpha NRGBA.
func DecodeImage(b []byte) (*image.NRGBA, error) {
	if len(b) == 0 {
		return nil, errors.New("image: empty")
	}
	if len(b) > MaxImageBytes {
		return nil, fmt.Errorf("image: %d bytes, over %d", len(b), MaxImageBytes)
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil {
		return nil, fmt.Errorf("image: config: %w", err)
	}
	if format != "png" && format != "jpeg" {
		return nil, fmt.Errorf("image: format %q is not PNG or JPEG", format)
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxImageSide || cfg.Height > MaxImageSide {
		return nil, fmt.Errorf("image: %dx%d outside 1..%d per side", cfg.Width, cfg.Height, MaxImageSide)
	}
	var img image.Image
	if format == "png" {
		img, err = png.Decode(bytes.NewReader(b))
	} else {
		img, err = jpeg.Decode(bytes.NewReader(b))
	}
	if err != nil {
		return nil, fmt.Errorf("image: decode: %w", err)
	}
	if n, ok := img.(*image.NRGBA); ok && n.Rect.Min == (image.Point{}) {
		return n, nil
	}
	out := image.NewNRGBA(image.Rect(0, 0, img.Bounds().Dx(), img.Bounds().Dy()))
	draw.Draw(out, out.Bounds(), img, img.Bounds().Min, draw.Src)
	return out, nil
}

// PositionExpr returns the x and y expressions that place a w × h overlay in
// a W × H picture, mx and my pixels from the sides of its corner. edge is
// what is drawn around the overlay, beyond w and h: a text's border. A
// margin the overlay leaves no room for gives way: the overlay, edge
// included, stops at the opposite side of the picture. One larger than the
// picture starts at its left or top side, and what is beyond the other is
// not drawn. The expressions hold commas, which a filter graph takes quoted.
//
// in, when not empty, is a part of the picture that takes the picture's
// place in all of that: the overlay is placed from its corners, and stays in
// it when it fits (Geometry.Kept).
func PositionExpr(p Position, bigW, bigH, w, h string, mx, my, edge int, in image.Rectangle) (x, y string) {
	axis := func(big, small string, m, from, to int) (near, far, mid string) {
		if from == to {
			return fmt.Sprintf("max(%d,min(%d,%s-%s-%d))", edge, m, big, small, edge),
				fmt.Sprintf("max(%d,%s-%s-%d)", edge, big, small, max(m, edge)),
				fmt.Sprintf("(%s-%s)/2", big, small)
		}
		low := from + edge
		return fmt.Sprintf("max(%d,min(%d,%d-%s))", low, from+m, to-edge, small),
			fmt.Sprintf("max(%d,%d-%s)", low, to-max(m, edge), small),
			fmt.Sprintf("max(%d,(%d-%s)/2)", low, from+to, small)
	}
	left, right, centreX := axis(bigW, w, mx, in.Min.X, in.Max.X)
	top, bottom, centreY := axis(bigH, h, my, in.Min.Y, in.Max.Y)
	switch p {
	case TopLeft:
		return left, top
	case TopRight:
		return right, top
	case BottomLeft:
		return left, bottom
	case BottomRight:
		return right, bottom
	case Center:
		return centreX, centreY
	}
	return left, top
}

// Margins returns w's margins in a picture of picW × picH, in pixels: each
// its percentage of its own side, rounded, or Margin when it is not set.
func (w Watermark) Margins(picW, picH int) (x, y int) {
	px := func(pct *float64, side int) int {
		if pct == nil {
			return Margin(picH)
		}
		return int(math.Round(*pct * float64(side) / 100))
	}
	return px(w.MarginXPct, picW), px(w.MarginYPct, picH)
}

// Margin is 2 % of the picture height, rounded, and at least 1.
func Margin(picH int) int {
	return max(1, int(math.Round(0.02*float64(picH))))
}

// LoadAsset reads the image asset name from dir. The name must match the
// image rule (ImageName), so it cannot leave dir; the entry must be a regular
// file (OpenRegular: a symlink, a directory or a FIFO is refused, which M4c
// did not do for a symlink); the file is at most MaxImageBytes.
func LoadAsset(dir, name string) ([]byte, error) {
	if !ImageName(name) {
		return nil, fmt.Errorf("picture: asset name %q is not allowed", name)
	}
	return readAsset(dir, name, MaxImageBytes)
}
