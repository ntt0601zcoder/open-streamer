package config

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// TestLiveBlock: the live block of a template and of a stream is read,
// inherited whole, kept as written by an edit of the stream, and refused by
// its keys.
func TestLiveBlock(t *testing.T) {
	text := head() + "templates:\n" +
		tmplYAML("t1", udpInput, "    live: {segment_sec: 4, window_segments: 12}") +
		"streams:\n" +
		bareStream("a", "    template: t1") +
		bareStream("b", "    template: t1", "    live: {segment_sec: 1}") +
		bareStream("c", "    template: t1", "    live: {}")
	p := parseOK(t, text)
	want := []spec.Live{{SegmentSec: 4, WindowSegments: 12}, {SegmentSec: 1, WindowSegments: 6}, {SegmentSec: 2, WindowSegments: 6}}
	for i, s := range p.Doc.Streams {
		assert.Equal(t, want[i], p.Resolved(s).LiveOf(), s.Name)
	}
	assert.Nil(t, p.Doc.Streams[0].Live, "the document keeps the stream as written")

	c := p.Doc.Streams[2]
	out, err := SetStream([]byte(text), c)
	require.NoError(t, err)
	assert.Equal(t, p.Doc.Streams, parseOK(t, string(out)).Doc.Streams, "live {} is kept")
	c.Live = &spec.Live{SegmentSec: 10, WindowSegments: 3}
	out, err = SetStream([]byte(text), c)
	require.NoError(t, err)
	assert.Equal(t, c, parseOK(t, string(out)).Doc.Streams[2])

	errs := errTexts(t, head()+"templates:\n"+tmplYAML("t1", udpInput, "    live: {segment_sec: 10, window_segments: 60}")+
		"streams:\n"+streamYAML("a", "    live: {window_segments: 2}"), testOpt)
	require.Len(t, errs, 2)
	assert.Contains(t, errs[0], "templates[0] (t1).live: segment_sec 10 times window_segments 60 is 600 s, want at most 300")
	assert.Contains(t, errs[1], "live.window_segments: 2, want 0 or 3 to 60")
}
