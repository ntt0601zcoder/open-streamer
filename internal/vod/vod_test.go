package vod

import (
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// abs returns p, a '/'-separated absolute Unix path, as an absolute path of
// this system.
func abs(p string) string {
	if runtime.GOOS == "windows" {
		return `C:` + filepath.FromSlash(p)
	}
	return p
}

func TestValidName(t *testing.T) {
	for _, name := range []string{"movies", "a", "clip-2", "a" + strings.Repeat("b", 31), "z9-"} {
		assert.NoError(t, ValidName(name), name)
	}
	const format = "a VOD name must match ^[a-z][a-z0-9-]{0,31}$"
	for _, name := range []string{"", "a" + strings.Repeat("b", 32), "Movies", "1a", "a_b", "a.b", "a+b", "-a", "mövies", "a b"} {
		err := ValidName(name)
		require.Error(t, err, name)
		assert.Equal(t, format, err.Error(), name)
	}
	require.True(t, slices.IsSorted(Reserved), "Reserved is sorted")
	require.Len(t, slices.Compact(slices.Clone(Reserved)), len(Reserved), "Reserved has no repeat")
	for _, name := range Reserved {
		err := ValidName(name)
		require.Error(t, err, name)
		assert.Equal(t, fmt.Sprintf("%q is an input scheme or reserved for one: a VOD name may not be one", name), err.Error())
	}
	assert.Equal(t, `"rtmp" is an input scheme or reserved for one: a VOD name may not be one`, ValidName("rtmp").Error())
	for _, base := range []string{"copy", "file", "http", "https", "publish", "rtmp", "rtmps", "rtsp", "rtsps", "srt", "udp"} {
		assert.Contains(t, Reserved, base, "a base input scheme is reserved")
	}
}

func TestNew(t *testing.T) {
	m, errs := New([]Mount{{Name: "movies", Path: abs("/srv/movies")}, {Name: "clips", Path: abs("/srv/clips")}})
	require.Empty(t, errs)
	assert.Equal(t, []string{"clips", "movies"}, m.Names())
	root, ok := m.Root("movies")
	assert.True(t, ok)
	assert.Equal(t, abs("/srv/movies"), root)
	root, ok = m.Root("clips")
	assert.True(t, ok)
	assert.Equal(t, abs("/srv/clips"), root)
	_, ok = m.Root("films")
	assert.False(t, ok)

	// The names a caller gets are a copy.
	m.Names()[0] = "x"
	assert.Equal(t, []string{"clips", "movies"}, m.Names())

	// Two mounts may share or nest directories.
	_, errs = New([]Mount{{Name: "a", Path: abs("/srv/m")}, {Name: "b", Path: abs("/srv/m")}, {Name: "c", Path: abs("/srv/m/x")}})
	assert.Empty(t, errs)

	var zero Mounts
	assert.Empty(t, zero.Names())
	_, ok = zero.Root("a")
	assert.False(t, ok)
	empty, errs := New(nil)
	assert.Empty(t, errs)
	assert.True(t, empty.Equal(zero))

	cases := []struct {
		list []Mount
		want []string
	}{
		{[]Mount{{Name: "Movies", Path: abs("/srv/a")}}, []string{"vod[0].name: a VOD name must match ^[a-z][a-z0-9-]{0,31}$"}},
		{[]Mount{{Name: "rtmp", Path: abs("/srv/a")}}, []string{`vod[0].name: "rtmp" is an input scheme or reserved for one: a VOD name may not be one`}},
		{
			[]Mount{{Name: "movies", Path: abs("/srv/a")}, {Name: "clips", Path: abs("/srv/b")}, {Name: "movies", Path: abs("/srv/c")}},
			[]string{`vod[2].name: "movies" is repeated (vod[0])`},
		},
		{[]Mount{{Name: "a", Path: "relative/x"}}, []string{"vod[0].path: is not absolute"}},
		{[]Mount{{Name: "a", Path: ""}}, []string{"vod[0].path: is not absolute"}},
		{[]Mount{{Name: "a", Path: abs("/srv/../x")}}, []string{`vod[0].path: is not clean (no ".", "..", empty segment or trailing separator)`}},
		{[]Mount{{Name: "a", Path: abs("/srv/x/")}}, []string{`vod[0].path: is not clean (no ".", "..", empty segment or trailing separator)`}},
		{[]Mount{{Name: "a", Path: abs("/" + strings.Repeat("x", MaxRootBytes))}}, []string{"vod[0].path: is longer than 4096 bytes"}},
		{
			[]Mount{{Name: "a", Path: "relative"}, {Name: "B", Path: abs("/srv/b")}},
			[]string{"vod[0].path: is not absolute", "vod[1].name: a VOD name must match ^[a-z][a-z0-9-]{0,31}$"},
		},
	}
	if runtime.GOOS != "windows" {
		cases = append(cases,
			struct {
				list []Mount
				want []string
			}{[]Mount{{Name: "a", Path: "/"}}, []string{"vod[0].path: overlaps the system directory /etc"}},
			struct {
				list []Mount
				want []string
			}{[]Mount{{Name: "a", Path: "/etc"}}, []string{"vod[0].path: overlaps the system directory /etc"}},
			struct {
				list []Mount
				want []string
			}{[]Mount{{Name: "a", Path: "/etc/videos"}}, []string{"vod[0].path: overlaps the system directory /etc"}},
			struct {
				list []Mount
				want []string
			}{[]Mount{{Name: "a", Path: "/run/media"}}, []string{"vod[0].path: overlaps the system directory /run"}},
			struct {
				list []Mount
				want []string
			}{[]Mount{{Name: "a", Path: "/srv/x"}, {Name: "b", Path: "/proc/1"}}, []string{"vod[1].path: overlaps the system directory /proc"}},
		)
		// A name that only starts like a system directory is not one.
		_, errs := New([]Mount{{Name: "a", Path: "/rootfs/x"}, {Name: "b", Path: "/etcetera"}, {Name: "c", Path: "/srv/run"}})
		assert.Empty(t, errs)
	}
	for _, c := range cases {
		m, errs := New(c.list)
		got := make([]string, 0, len(errs))
		for _, err := range errs {
			got = append(got, err.Error())
		}
		assert.Equal(t, c.want, got, "%v", c.list)
		assert.Empty(t, m.Names(), "a set with an error has no mount")
	}

	many := make([]Mount, MaxMounts+1)
	for i := range many {
		many[i] = Mount{Name: fmt.Sprintf("m%d", i), Path: abs(fmt.Sprintf("/srv/m%d", i))}
	}
	_, errs = New(many)
	require.Len(t, errs, 1)
	assert.Equal(t, "vod: 65 mounts, want at most 64", errs[0].Error())
	m, errs = New(many[:MaxMounts])
	assert.Empty(t, errs)
	assert.Len(t, m.Names(), MaxMounts)
}

func TestEqual(t *testing.T) {
	a, _ := New([]Mount{{Name: "a", Path: abs("/srv/a")}, {Name: "b", Path: abs("/srv/b")}})
	b, _ := New([]Mount{{Name: "b", Path: abs("/srv/b")}, {Name: "a", Path: abs("/srv/a")}})
	c, _ := New([]Mount{{Name: "a", Path: abs("/srv/a")}, {Name: "b", Path: abs("/srv/c")}})
	d, _ := New([]Mount{{Name: "a", Path: abs("/srv/a")}})
	e, _ := New([]Mount{{Name: "a", Path: abs("/srv/a")}, {Name: "c", Path: abs("/srv/b")}})
	assert.True(t, a.Equal(b))
	assert.False(t, a.Equal(c), "a path differs")
	assert.False(t, a.Equal(d), "a mount is missing")
	assert.False(t, a.Equal(e), "a name differs")
	assert.False(t, a.Equal(Mounts{}))
}

func TestRemoved(t *testing.T) {
	old, _ := New([]Mount{{Name: "a", Path: abs("/srv/a")}, {Name: "b", Path: abs("/srv/b")}})
	cur, _ := New([]Mount{{Name: "b", Path: abs("/srv/b")}, {Name: "c", Path: abs("/srv/c")}})
	assert.Equal(t, []string{"a"}, Removed(old, cur))
	moved, _ := New([]Mount{{Name: "a", Path: abs("/srv/x")}, {Name: "b", Path: abs("/srv/y")}})
	assert.Empty(t, Removed(old, moved), "a path change alone removes nothing")
	assert.Equal(t, []string{"a", "b"}, Removed(old, Mounts{}))
	assert.Empty(t, Removed(Mounts{}, cur))
}

func TestList(t *testing.T) {
	m, _ := New([]Mount{{Name: "movies", Path: abs("/srv/movies")}, {Name: "clips", Path: abs("/srv/clips")}})
	assert.Equal(t, "the VOD mounts are: clips, movies", List(m))
	assert.Equal(t, "no VOD mount is configured (add one under vod: in the config)", List(Mounts{}))

	err := &NoMountError{Name: "films", Names: m.Names()}
	assert.Equal(t, `no VOD mount is named "films"; the VOD mounts are: clips, movies`, err.Error())
	err = &NoMountError{Name: "films"}
	assert.Equal(t, `no VOD mount is named "films"; no VOD mount is configured (add one under vod: in the config)`, err.Error())
}
