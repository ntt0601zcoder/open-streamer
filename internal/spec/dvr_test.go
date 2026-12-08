package spec

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"
)

// A stream's DVR: the retention is 0 to 8760 hours, the size cap 0 or 100
// MB to 100 TiB, and a cap needs a retention.
func TestDVRValidate(t *testing.T) {
	for _, d := range []*DVR{
		nil,
		{},
		{RetentionHours: 1},
		{RetentionHours: 24, MaxSizeMB: 100},
		{RetentionHours: MaxRetentionHours, MaxSizeMB: MaxDVRSizeMB},
	} {
		s := full()
		s.DVR = d
		require.NoError(t, s.Validate(), "%+v", d)
	}
	for _, c := range []struct {
		dvr  DVR
		want string
	}{
		{DVR{RetentionHours: -1}, "dvr.retention_hours: -1, want 0 to 8760"},
		{DVR{RetentionHours: 8761}, "dvr.retention_hours: 8761, want 0 to 8760"},
		{DVR{RetentionHours: 24, MaxSizeMB: 99}, "dvr.max_size_mb: 99, want 0 or 100 to 104857600"},
		{DVR{RetentionHours: 24, MaxSizeMB: -1}, "dvr.max_size_mb: -1, want 0 or 100 to 104857600"},
		{DVR{RetentionHours: 24, MaxSizeMB: 104857601}, "dvr.max_size_mb: 104857601, want 0 or 100 to 104857600"},
		{DVR{MaxSizeMB: 2048}, "dvr.max_size_mb: needs dvr.retention_hours"},
	} {
		s := full()
		d := c.dvr
		s.DVR = &d
		err := s.Validate()
		if assert.Error(t, err, "%+v", c.dvr) {
			assert.Equal(t, "spec: validate: "+c.want, err.Error())
		}
	}
}

func TestDVRRecorded(t *testing.T) {
	s := full()
	s.DVR = nil
	assert.False(t, s.Recorded(), "nil")
	s.DVR = &DVR{}
	assert.False(t, s.Recorded(), "empty")
	s.DVR = &DVR{RetentionHours: 1}
	assert.True(t, s.Recorded())
}

func TestDVRDiff(t *testing.T) {
	with := func(d *DVR) Stream {
		s := full()
		s.DVR = d
		return s
	}
	for _, c := range []struct {
		name     string
		old, new Stream
		want     Change
	}{
		{"turned on", with(nil), with(&DVR{RetentionHours: 24}), ChangeLive},
		{"turned off", with(&DVR{RetentionHours: 24}), with(nil), ChangeLive},
		{"retention", with(&DVR{RetentionHours: 24}), with(&DVR{RetentionHours: 48}), ChangeLive},
		{"cap", with(&DVR{RetentionHours: 24}), with(&DVR{RetentionHours: 24, MaxSizeMB: 2048}), ChangeLive},
		{"nil and empty", with(nil), with(&DVR{}), ChangeNone},
		{"empty and nil", with(&DVR{}), with(nil), ChangeNone},
	} {
		assert.Equal(t, c.want, Diff(c.old, c.new), c.name)
	}

	old := with(&DVR{RetentionHours: 24})
	outputs := with(&DVR{RetentionHours: 48})
	outputs.Outputs.HLS = false
	assert.Equal(t, ChangeLive, Diff(old, outputs), "dvr and outputs")
	thumb := with(&DVR{RetentionHours: 48})
	thumb.Thumbnail.Quality = 70
	assert.Equal(t, ChangeRebuild, Diff(old, thumb), "dvr and thumbnail")
	assert.Equal(t, &DVR{RetentionHours: 24}, old.DVR, "Diff leaves its arguments as they were")

	assert.Equal(t, with(&DVR{RetentionHours: 24}).ETag(), with(&DVR{RetentionHours: 24}).ETag(), "equal documents")
	// Frozen exception 2 (R-TP4): dvr {} is a written off value, which
	// turns a template's DVR off, so its ETag differs from no dvr; Diff
	// still finds the two equal (above).
	assert.NotEqual(t, with(nil).ETag(), with(&DVR{}).ETag(), "nil and empty")
	assert.NotEqual(t, with(nil).ETag(), with(&DVR{RetentionHours: 24}).ETag(), "on and off")
	assert.NotEqual(t, old.ETag(), with(&DVR{RetentionHours: 24, MaxSizeMB: 2048}).ETag(), "the cap")
}

func TestDVRCloneIsDeep(t *testing.T) {
	s := full()
	r := s.Redacted()
	require.NotNil(t, r.DVR)
	assert.Equal(t, *s.DVR, *r.DVR)
	assert.NotSame(t, s.DVR, r.DVR, "Redacted")
	c := s.clone()
	assert.NotSame(t, s.DVR, c.DVR, "clone")
	c.DVR.RetentionHours++
	assert.Equal(t, full().DVR, s.DVR, "the receiver is unchanged")
	assert.Nil(t, Stream{}.clone().DVR, "nil stays nil")
	// Frozen exception 2 (R-TP4): normal keeps dvr {}, a written off
	// value; Diff's effective form drops it.
	assert.Equal(t, &DVR{}, Stream{DVR: &DVR{}}.normal().DVR, "normal keeps an empty DVR")
	assert.Nil(t, Stream{DVR: &DVR{}}.normal().effective().DVR, "effective drops an empty DVR")
	assert.Equal(t, &DVR{RetentionHours: 1}, Stream{DVR: &DVR{RetentionHours: 1}}.normal().DVR)
}

func TestDVRJSONAndYAML(t *testing.T) {
	s, err := Decode(strings.NewReader(`{"name":"cam","inputs":[{"url":"udp://:5000"}],"dvr":{"retention_hours":24},"outputs":{"hls":true}}`))
	require.NoError(t, err)
	assert.Equal(t, &DVR{RetentionHours: 24}, s.DVR)
	require.NoError(t, s.Validate())
	assert.True(t, s.Recorded())

	for _, key := range []string{"enabled", "retention_sec"} {
		_, err := Decode(strings.NewReader(`{"name":"cam","inputs":[{"url":"udp://:5000"}],"dvr":{"retention_hours":24,"` + key + `":1},"outputs":{}}`))
		assert.Error(t, err, key)
	}

	y, err := yaml.Marshal(full())
	require.NoError(t, err)
	assert.Contains(t, string(y), "dvr:\n    retention_hours: 24\n    max_size_mb: 2048\n")
	var back Stream
	require.NoError(t, yaml.Unmarshal(y, &back))
	assert.Equal(t, full(), back)

	y, err = yaml.Marshal(Stream{Name: "cam"})
	require.NoError(t, err)
	assert.NotContains(t, string(y), "dvr")
}
