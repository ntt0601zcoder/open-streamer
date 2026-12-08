package vod

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// Container is the format of a VOD file, which picks its reader.
type Container uint8

// The containers of VOD files.
const (
	// ContainerTS is an MPEG-TS file: .ts.
	ContainerTS Container = iota + 1
	// ContainerMP4 is the MP4 family: .mp4, .m4v, .mov.
	ContainerMP4
)

func (c Container) String() string {
	switch c {
	case ContainerTS:
		return "ts"
	case ContainerMP4:
		return "mp4"
	}
	return "none"
}

// PathError is a path no VOD file can have. Reason is one of R-V4's fixed
// texts; it never quotes the path.
type PathError struct{ Reason string }

func (e *PathError) Error() string { return "vod: path: " + e.Reason }

// ConflictError is an upload whose target is a directory, or whose parent
// segment is a file (R-V13).
type ConflictError struct{ Reason string }

func (e *ConflictError) Error() string { return "vod: conflict: " + e.Reason }

// The reasons of a PathError (R-V4). A refused byte's reason is
// `the path holds "<c>"`.
const (
	reasonEmpty        = "the path is empty"
	reasonSlash        = "the path starts with /: write it from the mount's root"
	reasonEmptySegment = "the path has an empty segment"
	reasonDot          = "a segment starts with ."
	reasonControl      = "the path holds a control or invisible formatting character"
	reasonUTF8         = "the path is not valid UTF-8"
	reasonLong         = "the path is longer than 1024 bytes"
	reasonLongSegment  = "a segment is longer than 255 bytes"
	reasonDeep         = "the path is deeper than 32 segments"
	reasonType         = "the file type must be .mp4, .m4v, .mov or .ts"
)

// The reasons of a ConflictError (R-V13).
const (
	conflictDir    = "the path is a directory"
	conflictParent = "a parent of the path is a file"
)

// CheckPath reports why rel, a '/'-separated path from a mount's root, can
// be no VOD file, and returns its container when it can be one.
func CheckPath(rel string) (Container, error) {
	if err := checkSegments(rel); err != nil {
		return 0, err
	}
	c := containerOf(rel)
	if c == 0 {
		return 0, &PathError{Reason: reasonType}
	}
	return c, nil
}

// CheckDir reports why rel, a '/'-separated path from a mount's root, can be
// no directory of a VOD: the segment rules of CheckPath, without the
// extension rule. "" is the mount's root.
func CheckDir(rel string) error {
	if rel == "" {
		return nil
	}
	return checkSegments(rel)
}

// checkSegments applies the rules of R-V4 but the extension's.
func checkSegments(rel string) error {
	switch {
	case rel == "":
		return &PathError{Reason: reasonEmpty}
	case len(rel) > MaxPathBytes:
		return &PathError{Reason: reasonLong}
	case !utf8.ValidString(rel):
		return &PathError{Reason: reasonUTF8}
	case rel[0] == '/':
		return &PathError{Reason: reasonSlash}
	case strings.Count(rel, "/") >= MaxDepth:
		return &PathError{Reason: reasonDeep}
	}
	for seg := range strings.SplitSeq(rel, "/") {
		if err := checkSegment(seg); err != nil {
			return err
		}
	}
	return nil
}

// checkSegment applies R-V4's rules to one segment of a valid UTF-8 path.
func checkSegment(seg string) error {
	switch {
	case seg == "":
		return &PathError{Reason: reasonEmptySegment}
	case len(seg) > MaxSegmentBytes:
		return &PathError{Reason: reasonLongSegment}
	case seg[0] == '.':
		return &PathError{Reason: reasonDot}
	}
	for _, r := range seg {
		if r < utf8.RuneSelf && strings.IndexByte(refusedBytes, byte(r)) >= 0 {
			return &PathError{Reason: `the path holds "` + string(r) + `"`}
		}
		if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || isBidi(r) {
			return &PathError{Reason: reasonControl}
		}
	}
	return nil
}

// isBidi reports whether r is a bidirectional control: U+061C, U+200E,
// U+200F, U+202A to U+202E, U+2066 to U+2069.
func isBidi(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E, r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// containerOf returns the container of rel's extension, ASCII case
// ignored, or 0.
func containerOf(rel string) Container {
	i := strings.LastIndexByte(rel, '.')
	if i < 0 || strings.IndexByte(rel[i:], '/') >= 0 {
		return 0
	}
	switch asciiLower(rel[i:]) {
	case ".ts":
		return ContainerTS
	case ".mp4", ".m4v", ".mov":
		return ContainerMP4
	}
	return 0
}

// asciiLower lowers the ASCII letters of s only: Unicode folding would read
// ".tſ" as ".ts".
func asciiLower(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}
