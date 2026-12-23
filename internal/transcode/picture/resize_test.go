package picture

import "testing"

func TestParseResize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Resize
	}{
		{"", ResizeAspect},
		{"pad", ResizePad},
		{"crop", ResizeCrop},
		{"stretch", ResizeStretch},
		{"fit", ResizeFit},
	} {
		got, ok := ParseResize(tc.in)
		if !ok || got != tc.want {
			t.Errorf("ParseResize(%q) = %d, %v; want %d, true", tc.in, got, ok, tc.want)
		}
	}
	for _, in := range []string{"aspect", "Pad", "fill", " crop", "0", "letterbox"} {
		if got, ok := ParseResize(in); ok || got != ResizeAspect {
			t.Errorf("ParseResize(%q) = %d, %v; want refused", in, got, ok)
		}
	}
	if ResizeAspect != 0 {
		t.Errorf("ResizeAspect is %d, want the zero value", ResizeAspect)
	}
}

func TestParseDeinterlace(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want Deinterlace
	}{
		{"", DeinterlaceOff},
		{"progressive", DeinterlaceOff},
		{"auto", DeinterlaceAuto},
		{"tff", DeinterlaceTFF},
		{"bff", DeinterlaceBFF},
	} {
		got, ok := ParseDeinterlace(tc.in)
		if !ok || got != tc.want {
			t.Errorf("ParseDeinterlace(%q) = %d, %v; want %d, true", tc.in, got, ok, tc.want)
		}
	}
	for _, in := range []string{"off", "on", "Auto", "yadif", "bwdif", "interlaced"} {
		if got, ok := ParseDeinterlace(in); ok || got != DeinterlaceOff {
			t.Errorf("ParseDeinterlace(%q) = %d, %v; want refused", in, got, ok)
		}
	}
	if DeinterlaceOff != 0 {
		t.Errorf("DeinterlaceOff is %d, want the zero value", DeinterlaceOff)
	}
}
