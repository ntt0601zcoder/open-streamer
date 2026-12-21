package native

import "strings"

// refusedPrefixes begin the lines that libav and the encoders' wrappers
// log through av_log when an option is unknown or its value invalid, as
// the pinned FFmpeg 8.1 words them: libx265's "Unknown option: …" and
// "Invalid value for …" (warnings only: the encoder opens), libsvtav1's
// and libx264's "Error parsing option …" (libsvtav1's an error with
// err_detect explode), and libavutil's "Option … not found".
var refusedPrefixes = []string{"Unknown option:", "Invalid value for ", "Error parsing option "}

// optionRefused reports whether a captured libav log line says that an
// option was unknown or its value invalid. Lines the encoder libraries
// print themselves ("x265 [warning]: …", "Svt[warn]: …") never reach
// libav's log, and do not match.
func optionRefused(line string) bool {
	line = strings.TrimSpace(line)
	for _, p := range refusedPrefixes {
		if strings.HasPrefix(line, p) {
			return true
		}
	}
	return strings.HasPrefix(line, "Option ") && strings.HasSuffix(strings.TrimSuffix(line, "."), " not found")
}
