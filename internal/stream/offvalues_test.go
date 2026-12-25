package stream

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode"
)

// thumbnail: {} is off (D1): no thumbnailer is built and no child spawned;
// an interval_sec above 0 turns one on.
func TestThumbnailOffRunsNone(t *testing.T) {
	r := newRig(t)
	fakeChild(t, &r.env)
	sp := camSpec()
	sp.Thumbnail = &spec.Thumbnail{}
	s := r.start(sp)
	waitRunning(t, s)
	g := currentGen(s)
	require.NotNil(t, g)
	assert.Nil(t, g.nailer, "a thumbnailer")
	assert.Nil(t, g.tr)
	assert.Nil(t, g.shot)
	assert.Nil(t, s.Status().Transcoder, "a child")

	on := newRig(t)
	fakeChild(t, &on.env)
	sp = camSpec()
	sp.Thumbnail = &spec.Thumbnail{IntervalSec: 10}
	s = on.start(sp)
	waitRunning(t, s)
	g = currentGen(s)
	require.NotNil(t, g)
	assert.NotNil(t, g.nailer)
	require.Eventually(t, func() bool {
		tr := s.Status().Transcoder
		return tr != nil && tr.Spawns >= 1
	}, waitFor, time.Millisecond, "no child was spawned")
}

// A transcode with a copy audio and no renditions is no ladder: no
// transcoder, which need not be configured, and one hub of the stream's
// name.
func TestAudioCopyNoLadder(t *testing.T) {
	r := newRig(t)
	require.Empty(t, r.env.Transcoder)
	sp := camSpec()
	sp.Transcode = &spec.Transcode{Audio: &spec.Audio{Copy: true}}
	assert.Equal(t, []string{"cam"}, sp.Served())
	s := r.start(sp)
	waitRunning(t, s)
	g := currentGen(s)
	require.NotNil(t, g)
	assert.Nil(t, g.tr, "a transcoder")
	v := s.View()
	assert.Len(t, v.Single, 1)
	assert.Contains(t, v.Single, "cam")
	assert.Same(t, v.Source, v.Single["cam"])
	assert.Equal(t, []string{"cam"}, s.Status().Served)

	sp.Transcode.Renditions = []spec.Rendition{}
	require.NoError(t, Check(sp, r.env), "renditions []")
}

// A stream without an outputs key, replaced by the same document, is
// unchanged: the manager runs it resolved, with an empty Outputs, and
// compares the fresh one in the same form; Get shows the document as it
// was given, the last one included when only an off value changed.
func TestReplaceUnchangedWithoutOutputs(t *testing.T) {
	rec := recorder(t)
	r := newMrig(t, func(e *Env) { e.Events = rec.bus })
	doc := func() spec.Stream {
		sp := named("bare")
		sp.Outputs = nil
		return sp
	}
	assert.Equal(t, outcomes("bare", "created"), r.replace(doc()))
	rec.wait(t, events.StreamStarted.Type(), "bare", 1)
	got, ok := r.m.Get("bare")
	require.True(t, ok)
	assert.Nil(t, got.Outputs, "Get: the document as given")
	res, ok := r.m.Resolved("bare")
	require.True(t, ok)
	require.NotNil(t, res.Outputs, "run with an empty Outputs")
	assert.Equal(t, spec.Outputs{}, *res.Outputs)

	assert.Equal(t, outcomes("bare", "unchanged"), r.replace(doc()))
	withEmpty := doc()
	withEmpty.Outputs = &spec.Outputs{}
	assert.Equal(t, outcomes("bare", "unchanged"), r.replace(withEmpty), "outputs {}")
	got, _ = r.m.Get("bare")
	assert.Equal(t, &spec.Outputs{}, got.Outputs, "Get: the unchanged edit's document")
	rec.sync(t)
	assert.Empty(t, rec.of(events.StreamUpdated.Type(), "bare"))
}

// cloneSpec keeps every off value as written and shares no pointer with
// its argument; only a nil Outputs is filled.
func TestCloneSpecKeepsOffValues(t *testing.T) {
	sp := camSpec()
	sp.Outputs = nil
	sp.AudioLanguage = spec.Lang("")
	sp.Transcode = &spec.Transcode{Renditions: []spec.Rendition{}, Watermark: &spec.Watermark{}}
	sp.DVR = &spec.DVR{}
	sp.Thumbnail = &spec.Thumbnail{}
	c := cloneSpec(sp)

	require.NotNil(t, c.Outputs)
	assert.Equal(t, spec.Outputs{}, *c.Outputs)
	assert.Nil(t, sp.Outputs, "the argument is unchanged")
	c.Outputs = nil
	assert.True(t, reflect.DeepEqual(sp, c), "each off value kept as written")
	require.NotNil(t, c.Transcode.Renditions)
	assert.Empty(t, c.Transcode.Renditions)
	assert.Nil(t, c.Transcode.Audio)
	assert.NotSame(t, sp.AudioLanguage, c.AudioLanguage)
	assert.NotSame(t, sp.Transcode, c.Transcode)
	assert.NotSame(t, sp.Transcode.Watermark, c.Transcode.Watermark)
	assert.NotSame(t, sp.DVR, c.DVR)
	assert.NotSame(t, sp.Thumbnail, c.Thumbnail)

	full := ladderSpec("720")
	full.Transcode.Audio = &spec.Audio{Copy: true}
	fc := cloneSpec(full)
	assert.Equal(t, full, fc)
	assert.NotSame(t, full.Outputs, fc.Outputs)
	assert.NotSame(t, full.Transcode.Audio, fc.Transcode.Audio)
}

// A ladder without an audio key encodes its audio with the defaults; a
// copy audio is copied.
func TestLadderWithoutAudio(t *testing.T) {
	env := Env{Transcoder: "ostranscoder"}
	sp := ladderSpec("720")
	require.Nil(t, sp.Transcode.Audio)
	opt, err := ladderOf(sp, env)
	require.NoError(t, err)
	assert.Equal(t, transcode.Audio{}, opt.Audio)
	require.Len(t, opt.Renditions, 1)
	assert.Equal(t, "cam_720", opt.Renditions[0].Name)
	assert.True(t, encodes(sp))

	sp.Transcode.Audio = &spec.Audio{Copy: true}
	opt, err = ladderOf(sp, env)
	require.NoError(t, err)
	assert.Equal(t, transcode.Audio{Copy: true}, opt.Audio)

	cp := camSpec()
	cp.Transcode = &spec.Transcode{Renditions: []spec.Rendition{{Label: "src", Copy: true}}, Audio: &spec.Audio{Copy: true}}
	assert.False(t, encodes(cp), "a copy ladder with a copy audio")
	cp.Transcode.Audio = nil
	assert.True(t, encodes(cp), "a copy ladder encodes the audio with the defaults")
	cp.Transcode.Renditions = []spec.Rendition{}
	assert.False(t, encodes(cp), "no ladder")
}

// An off thumbnail and an off watermark on an encoding ladder give the
// transcoder neither; an interval_sec above 0 is what turns a thumbnail on.
func TestLadderOffThumbnailWatermark(t *testing.T) {
	env := Env{Transcoder: "ostranscoder"}
	sp := ladderSpec("720")
	sp.Transcode.Watermark = &spec.Watermark{}
	require.True(t, encodes(sp))
	for _, th := range []*spec.Thumbnail{{}, {Height: 360, Quality: 80}} {
		sp.Thumbnail = th
		opt, err := ladderOf(sp, env)
		require.NoError(t, err)
		assert.Nil(t, opt.Thumbnail, "thumbnail %+v", *th)
		assert.Nil(t, opt.Watermark, "watermark {}")
	}
	sp.Thumbnail = &spec.Thumbnail{IntervalSec: 5}
	opt, err := ladderOf(sp, env)
	require.NoError(t, err)
	require.NotNil(t, opt.Thumbnail, "interval_sec 5")
	assert.Equal(t, 5, opt.Thumbnail.IntervalSec)
	assert.Nil(t, opt.Watermark)
}
