package spec

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// A stream's live block: segments of 1 to 10 s, 3 to 60 of them listed, and
// 300 s listed at most.
func TestLiveValidate(t *testing.T) {
	for _, l := range []*Live{
		nil,
		{},
		{SegmentSec: 1, WindowSegments: 3},
		{SegmentSec: 10, WindowSegments: 30},
		{SegmentSec: 5, WindowSegments: 60},
		{WindowSegments: 60},
		{SegmentSec: 10},
	} {
		s := full()
		s.Live = l
		require.NoError(t, s.Validate(), "%+v", l)
		tm := Template{Name: "t", Live: l}
		require.NoError(t, tm.Validate(), "a template: %+v", l)
	}
	for _, c := range []struct {
		live Live
		want string
	}{
		{Live{SegmentSec: -1}, "live.segment_sec: -1, want 0 to 10"},
		{Live{SegmentSec: 11}, "live.segment_sec: 11, want 0 to 10"},
		{Live{WindowSegments: -1}, "live.window_segments: -1, want 0 or 3 to 60"},
		{Live{WindowSegments: 2}, "live.window_segments: 2, want 0 or 3 to 60"},
		{Live{WindowSegments: 61}, "live.window_segments: 61, want 0 or 3 to 60"},
		{
			Live{SegmentSec: 10, WindowSegments: 31},
			"live: segment_sec 10 times window_segments 31 is 310 s, want at most 300: segments are kept in memory; use dvr to look back further",
		},
	} {
		s := full()
		l := c.live
		s.Live = &l
		require.EqualError(t, s.Validate(), "spec: validate: "+c.want)
		require.EqualError(t, Template{Name: "t", Live: &l}.Validate(), "spec: validate: "+c.want, "a template")
	}
}

func TestLiveDefaults(t *testing.T) {
	for _, c := range []struct {
		live *Live
		want Live
	}{
		{nil, Live{2, 6}},
		{&Live{}, Live{2, 6}},
		{&Live{SegmentSec: 4}, Live{4, 6}},
		{&Live{WindowSegments: 12}, Live{2, 12}},
		{&Live{SegmentSec: 1, WindowSegments: 3}, Live{1, 3}},
	} {
		assert.Equal(t, c.want, Stream{Live: c.live}.LiveOf())
	}
}

func TestLiveDiff(t *testing.T) {
	with := func(l *Live) Stream {
		s := full()
		s.Live = l
		return s
	}
	for _, c := range []struct {
		name     string
		old, new *Live
		want     Change
	}{
		{"set", nil, &Live{SegmentSec: 4}, ChangeLive},
		{"cleared", &Live{SegmentSec: 4}, nil, ChangeLive},
		{"the window", &Live{SegmentSec: 4}, &Live{SegmentSec: 4, WindowSegments: 12}, ChangeLive},
		{"nil and empty", nil, &Live{}, ChangeNone},
		{"nil and the defaults", nil, &Live{SegmentSec: 2, WindowSegments: 6}, ChangeNone},
		{"one default written", &Live{SegmentSec: 4}, &Live{SegmentSec: 4, WindowSegments: 6}, ChangeNone},
	} {
		assert.Equal(t, c.want, Diff(with(c.old), with(c.new)), c.name)
	}
	old, outputs := with(nil), with(&Live{SegmentSec: 4})
	outputs.Outputs.HLS = false
	assert.Equal(t, ChangeLive, Diff(old, outputs), "live and outputs")
	thumb := with(&Live{SegmentSec: 4})
	thumb.Thumbnail.Quality = 70
	assert.Equal(t, ChangeRebuild, Diff(old, thumb), "live and thumbnail")
	assert.Equal(t, &Live{SegmentSec: 4}, thumb.Live, "Diff leaves its arguments as they were")

	assert.Equal(t, with(&Live{SegmentSec: 4}).ETag(), with(&Live{SegmentSec: 4}).ETag())
	assert.NotEqual(t, with(&Live{SegmentSec: 4}).ETag(), with(&Live{SegmentSec: 5}).ETag())
	assert.NotEqual(t, with(nil).ETag(), with(&Live{}).ETag(), "live {} turns a template's off: it is no absent block")
}

func TestLiveCloneIsDeep(t *testing.T) {
	s := full()
	c := s.Clone()
	require.NotNil(t, c.Live)
	assert.NotSame(t, s.Live, c.Live)
	assert.NotSame(t, s.Live, s.Redacted().Live)
	assert.Equal(t, *s.Live, *s.Redacted().Live)
}

func TestLiveJSONAndYAML(t *testing.T) {
	s, err := Decode(strings.NewReader(`{"name":"cam","inputs":[{"url":"udp://:5000"}],"live":{"segment_sec":4,"window_segments":12}}`))
	require.NoError(t, err)
	assert.Equal(t, &Live{SegmentSec: 4, WindowSegments: 12}, s.Live)
	_, err = Decode(strings.NewReader(`{"name":"cam","live":{"window":12}}`))
	require.Error(t, err)

	y, err := yaml.Marshal(s)
	require.NoError(t, err)
	assert.Contains(t, string(y), "live:\n    segment_sec: 4\n    window_segments: 12\n")
	var back Stream
	require.NoError(t, yaml.Unmarshal(y, &back))
	assert.Equal(t, s, back)

	y, err = yaml.Marshal(Stream{Name: "cam", Live: &Live{}})
	require.NoError(t, err)
	assert.Contains(t, string(y), "live: {}", "a written off value stays written")
}
