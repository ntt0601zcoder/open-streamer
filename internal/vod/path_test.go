package vod

import (
	"errors"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCheckPath(t *testing.T) {
	accepted := map[string]Container{
		"a.mp4":              ContainerMP4,
		"clips/a.MP4":        ContainerMP4,
		"Phim Hay/tập 1.mov": ContainerMP4,
		"x.m4v":              ContainerMP4,
		"y.ts":               ContainerTS,
		"Y.Ts":               ContainerTS,
		"a/b/c/d.mov":        ContainerMP4,
		"a.b.c.mp4":          ContainerMP4,
		"a-b_c (1).ts":       ContainerTS,
		strings.Repeat("a/", MaxDepth-1) + "z.ts":      ContainerTS,
		strings.Repeat("x", MaxSegmentBytes-3) + ".ts": ContainerTS,
	}
	if runtime.GOOS != "windows" {
		accepted["Movie: 2.mp4"] = ContainerMP4
	}
	for p, want := range accepted {
		c, err := CheckPath(p)
		require.NoError(t, err, p)
		assert.Equal(t, want, c, p)
	}

	const (
		empty    = "the path is empty"
		slash    = "the path starts with /: write it from the mount's root"
		emptySeg = "the path has an empty segment"
		dot      = "a segment starts with ."
		control  = "the path holds a control or invisible formatting character"
		utf      = "the path is not valid UTF-8"
		long     = "the path is longer than 1024 bytes"
		longSeg  = "a segment is longer than 255 bytes"
		deep     = "the path is deeper than 32 segments"
		ext      = "the file type must be .mp4, .m4v, .mov or .ts"
	)
	refused := map[string]string{
		"":                                empty,
		"/a.mp4":                          slash,
		"//a.mp4":                         slash,
		"a//b.mp4":                        emptySeg,
		"a.mp4/":                          emptySeg,
		"./a.mp4":                         dot,
		".":                               dot,
		"..":                              dot,
		"../a.mp4":                        dot,
		"a/../b.mp4":                      dot,
		"a/./b.mp4":                       dot,
		".hidden.mp4":                     dot,
		"d/.hidden.mp4":                   dot,
		".a.mp4.0123abcd.vodtmp":          dot,
		`a\b.mp4`:                         `the path holds "\"`,
		`..\a.mp4`:                        dot,
		`a\..\b.mp4`:                      `the path holds "\"`,
		"a%20b.mp4":                       `the path holds "%"`,
		"%2e%2e/a.mp4":                    `the path holds "%"`,
		"a%2Fb.mp4":                       `the path holds "%"`,
		"a%5Cb.mp4":                       `the path holds "%"`,
		"a?.mp4":                          `the path holds "?"`,
		"a#.mp4":                          `the path holds "#"`,
		"me@h.mp4":                        `the path holds "@"`,
		"k=v.mp4":                         `the path holds "="`,
		"a\x00.mp4":                       control,
		"a\x1f.mp4":                       control,
		"a\t.mp4":                         control,
		"a\n.mp4":                         control,
		"a\x7f.mp4":                       control,
		"a\u0085.mp4":                     control,
		"a\u009b.mp4":                     control,
		"a\u2028.mp4":                     control,
		"a\u2029.mp4":                     control,
		"a\u202e4pm.ts":                   control,
		"a\u202a.ts":                      control,
		"a\u061c.ts":                      control,
		"a\u200e.ts":                      control,
		"a\u200f.ts":                      control,
		"a\u2066.mp4":                     control,
		"a\u2069.mp4":                     control,
		"\xff.mp4":                        utf,
		"a/\xc3.mp4":                      utf,
		"/" + strings.Repeat("a", 1100):   long,
		strings.Repeat("a", 1022) + ".ts": long, // 1025 bytes
		strings.Repeat("x", MaxSegmentBytes-2) + ".ts": longSeg,
		strings.Repeat("x", 256) + "/a.ts":             longSeg,
		strings.Repeat("a/", MaxDepth) + "z.ts":        deep,
		"a.mkv":                                        ext,
		"a":                                            ext,
		"a.":                                           ext,
		"a.mp4.x":                                      ext,
		"mp4":                                          ext,
		"a.tſ":                                         ext, // ſ folds to s in Unicode, not in ASCII
		"a.\u212as":                                    ext,
	}
	if runtime.GOOS == "windows" {
		refused["C:/a.mp4"] = `the path holds ":"`
		refused["a:b.mp4"] = `the path holds ":"`
		refused["a.mp4:stream"] = `the path holds ":"`
	}
	for p, reason := range refused {
		c, err := CheckPath(p)
		var pe *PathError
		require.True(t, errors.As(err, &pe), "%q: %v", p, err)
		assert.Equal(t, reason, pe.Reason, "%q", p)
		assert.Equal(t, "vod: path: "+reason, err.Error(), "%q", p)
		assert.Zero(t, c, "%q", p)
	}
}

func TestCheckDir(t *testing.T) {
	for _, d := range []string{"", "clips", "clips/2024", "Phim Hay", "a.mp4", "no-extension", strings.Repeat("a/", MaxDepth-1) + "a"} {
		assert.NoError(t, CheckDir(d), "%q", d)
	}
	refused := map[string]string{
		"/clips":                             "the path starts with /: write it from the mount's root",
		"clips/":                             "the path has an empty segment",
		"a//b":                               "the path has an empty segment",
		".":                                  "a segment starts with .",
		"..":                                 "a segment starts with .",
		"a/..":                               "a segment starts with .",
		"a/.git":                             "a segment starts with .",
		`a\b`:                                `the path holds "\"`,
		"a%2F..":                             `the path holds "%"`,
		"a\u202e":                            "the path holds a control or invisible formatting character",
		"\xff":                               "the path is not valid UTF-8",
		strings.Repeat("a", 1025):            "the path is longer than 1024 bytes",
		strings.Repeat("a", 256):             "a segment is longer than 255 bytes",
		strings.Repeat("a/", MaxDepth) + "a": "the path is deeper than 32 segments",
	}
	for d, reason := range refused {
		err := CheckDir(d)
		var pe *PathError
		require.True(t, errors.As(err, &pe), "%q: %v", d, err)
		assert.Equal(t, reason, pe.Reason, "%q", d)
	}
}

func TestContainerString(t *testing.T) {
	assert.Equal(t, "ts", ContainerTS.String())
	assert.Equal(t, "mp4", ContainerMP4.String())
	assert.Equal(t, "none", Container(0).String())
}

func FuzzCheckPath(f *testing.F) {
	for _, s := range []string{
		"a.mp4", "clips/a.MP4", "Phim Hay/tập 1.mov", "x.m4v", "y.ts", "Movie: 2.mp4", "", "/a.mp4", "a//b.mp4",
		"./a.mp4", "a/../b.mp4", ".hidden.mp4", `a\b.mp4`, "a%20b.mp4", "a\u202e4pm.ts", "\xff.mp4", "a.mkv",
		"a.mp4/", "C:/a.mp4", "a:b.mp4", "a\u0085.mp4", "a.tſ",
	} {
		f.Add(s)
	}
	root := filepath.FromSlash("/srv/mount")
	if runtime.GOOS == "windows" {
		root = `C:\srv\mount`
	}
	f.Fuzz(func(t *testing.T, p string) {
		c, err := CheckPath(p)
		if err != nil {
			// A reason is one of the fixed texts: it never quotes the path.
			var pe *PathError
			if !errors.As(err, &pe) || !isReason(pe.Reason) {
				t.Fatalf("CheckPath(%q): %v", p, err)
			}
			if c != 0 {
				t.Fatalf("CheckPath(%q) refused with container %v", p, c)
			}
			return
		}
		if c != ContainerTS && c != ContainerMP4 {
			t.Fatalf("CheckPath(%q): container %v", p, c)
		}
		if err := CheckDir(p); err != nil {
			t.Fatalf("CheckPath(%q) accepts it as a file, CheckDir refuses it: %v", p, err)
		}
		j := filepath.Join(root, filepath.FromSlash(p))
		if !strings.HasPrefix(j, root+string(filepath.Separator)) {
			t.Fatalf("CheckPath(%q): %q leaves %q", p, j, root)
		}
		if !utf8.ValidString(p) || len(p) > MaxPathBytes {
			t.Fatalf("CheckPath(%q): invalid or long", p)
		}
		segs := strings.Split(p, "/")
		if len(segs) > MaxDepth {
			t.Fatalf("CheckPath(%q): %d segments", p, len(segs))
		}
		for _, s := range segs {
			if s == "" || strings.HasPrefix(s, ".") || len(s) > MaxSegmentBytes {
				t.Fatalf("CheckPath(%q): segment %q", p, s)
			}
		}
		for _, r := range p {
			if unicode.Is(unicode.Cc, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || isBidi(r) || strings.ContainsRune(`\%?#@=`, r) {
				t.Fatalf("CheckPath(%q): rune %U", p, r)
			}
			if runtime.GOOS == "windows" && r == ':' {
				t.Fatalf("CheckPath(%q): ':' on Windows", p)
			}
		}
		switch e := asciiLower(path.Ext(p)); e {
		case ".mp4", ".m4v", ".mov", ".ts":
		default:
			t.Fatalf("CheckPath(%q): extension %q", p, e)
		}
		d := path.Dir(p)
		if d == "." {
			d = ""
		}
		if err := CheckDir(d); err != nil {
			t.Fatalf("CheckPath(%q) accepted, CheckDir(%q): %v", p, d, err)
		}
	})
}

// isReason reports whether s is one of CheckPath's fixed reasons.
func isReason(s string) bool {
	switch s {
	case reasonEmpty, reasonSlash, reasonEmptySegment, reasonDot, reasonControl, reasonUTF8, reasonLong,
		reasonLongSegment, reasonDeep, reasonType:
		return true
	}
	for _, b := range refusedBytes {
		if s == `the path holds "`+string(b)+`"` {
			return true
		}
	}
	return false
}
