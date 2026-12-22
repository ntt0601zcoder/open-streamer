package native

import "testing"

// TestOptionRefusedWordings: the lines libav and the encoders' wrappers log
// through av_log when an option is unknown or its value invalid, as the
// pinned FFmpeg 8.1 words them, are recognised; ordinary warnings are not.
// The "x265 [warning]" and "Svt[warn]" rows are pure-function cases only:
// those libraries print their lines to stderr themselves, not through
// av_log, so a capture never sees them; the rows pin that optionRefused
// would not act on them.
func TestOptionRefusedWordings(t *testing.T) {
	for _, tc := range []struct {
		line string
		want bool
	}{
		// libx265, an x265-params key it does not know (a warning only).
		{"Unknown option: bogus.", true},
		// libx265, an x265-params value it refuses (a warning only).
		{"Invalid value for level-idc: 9.9.", true},
		// libsvtav1, an svtav1-params entry (an error with err_detect
		// explode, a warning without).
		{"Error parsing option bogus: 1.", true},
		// libx264, an x264-params entry (a warning only).
		{"Error parsing option 'bogus = 1'.", true},
		// libavutil's options.
		{"Option foo not found.", true},
		{"Option 'foo' not found", true},
		// Surrounding blanks and the line's end do not matter.
		{"  Unknown option: bogus.\n", true},

		{"", false},
		{"Max B-frames 2 exceed 0", false},
		{"Codec not supported", false},
		{"No capable devices found", false},
		{"Invalid Level", false},
		{"deprecated pixel format used, make sure you did set range correctly", false},
		{"-qscale is ignored, -crf is recommended.", false},
		{"Option", false},
		{"Options were found", false},
		{"an Unknown option: in the middle", false},
		{"x265 [warning]: Unknown option: bogus.", false},
		{"x265 [warning]: Source height < 720p; disabling lookahead-slices", false},
		{"Svt[warn]: Error parsing option bogus: 1.", false},
		{"Svt[warn]: Failed to set thread priority", false},
	} {
		if got := optionRefused(tc.line); got != tc.want {
			t.Errorf("optionRefused(%q) = %v, want %v", tc.line, got, tc.want)
		}
	}
}
