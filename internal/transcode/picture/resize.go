package picture

// Resize is how a rendition with both a width and a height is shaped from
// the source's picture (D1 of the v2.0.1 rendition amendment). It travels
// on the wire as a varint.
type Resize uint8

// Resize modes. ResizeAspect, the zero value, is the mode of a rendition
// with one dimension: the other follows the source's aspect.
const (
	ResizeAspect  Resize = iota // one dimension: keep the source's aspect
	ResizePad                   // fit inside, keep the aspect, centre, fill with black
	ResizeCrop                  // cover, keep the aspect, centre, cut the excess
	ResizeStretch               // scale to the size, ignoring the aspect
	ResizeFit                   // fit inside, keep the aspect, no padding
)

// ParseResize returns the mode a rendition's resize_mode names: "" is
// ResizeAspect (which, with both dimensions, the caller takes as pad, the
// default), and "pad", "crop", "stretch" and "fit" their modes. Any other
// text is refused.
func ParseResize(s string) (Resize, bool) {
	switch s {
	case "":
		return ResizeAspect, true
	case "pad":
		return ResizePad, true
	case "crop":
		return ResizeCrop, true
	case "stretch":
		return ResizeStretch, true
	case "fit":
		return ResizeFit, true
	default:
		return ResizeAspect, false
	}
}

// Deinterlace is the transcode's deinterlacing mode (D5 of the v2.0.1
// rendition amendment). It travels on the wire as a varint.
type Deinterlace uint8

// Deinterlace modes. DeinterlaceOff, the zero value, leaves every picture
// as it is.
const (
	DeinterlaceOff  Deinterlace = iota // progressive: no deinterlacing
	DeinterlaceAuto                    // only pictures flagged interlaced, with their own parity
	DeinterlaceTFF                     // every picture, top field first
	DeinterlaceBFF                     // every picture, bottom field first
)

// ParseDeinterlace returns the mode a transcode's deinterlace names: "" and
// "progressive" are DeinterlaceOff, and "auto", "tff" and "bff" their modes.
// Any other text is refused.
func ParseDeinterlace(s string) (Deinterlace, bool) {
	switch s {
	case "", "progressive":
		return DeinterlaceOff, true
	case "auto":
		return DeinterlaceAuto, true
	case "tff":
		return DeinterlaceTFF, true
	case "bff":
		return DeinterlaceBFF, true
	default:
		return DeinterlaceOff, false
	}
}
