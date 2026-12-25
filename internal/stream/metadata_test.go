package stream

import (
	"bytes"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// titled is the stream name with a title, a description and tags, which
// hold markup, a quote and a line break.
func titled(name string) spec.Stream {
	sp := named(name)
	sp.Title = `Tin <b>"tức"</b>`
	sp.Description = "zq-first line\nzq-second line"
	sp.Tags = []string{"zq-news", "HD"}
	return sp
}

// TestMetadataEditTouchesNothing: an edit of the title, the description or
// the tags alone is "metadata": the document, the resolved one and the
// status have it, stream.updated says so, and the supervisor and its
// generation are the same. Beside another edit, the answer is that edit's.
func TestMetadataEditTouchesNothing(t *testing.T) {
	rec := recorder(t)
	r := newMrig(t, func(e *Env) { e.Events = rec.bus })
	a := named("a")
	r.replace(a)
	r.waitRunning("a")
	sup, before, view := r.sup("a"), r.status("a"), r.sup("a").View()
	assert.Empty(t, before.Title)
	assert.Empty(t, before.Tags)

	want := titled("a")
	assert.Equal(t, outcomes("a", "metadata"), r.replace(want))
	assert.Equal(t, outcomes("a", "unchanged"), r.replace(want), "the same document again")
	got, _ := r.m.Get("a")
	assert.Equal(t, want, got)
	res, _ := r.m.Resolved("a")
	assert.True(t, res.SameMetadata(want))
	st := r.status("a")
	assert.Equal(t, want.Title, st.Title)
	assert.Equal(t, want.Tags, st.Tags)
	st.Tags[0] = "changed"
	assert.Equal(t, want.Tags, r.status("a").Tags, "the status holds a copy")
	assert.Same(t, sup, r.sup("a"))
	assert.Same(t, view, sup.View(), "nothing served was replaced")
	assert.Equal(t, before.Generation, st.Generation)
	assert.Equal(t, before.Rebuilds, st.Rebuilds)
	assert.Equal(t, before.Restarts, st.Restarts)

	want.Title, want.Outputs.RTSP = "Other", false
	assert.Equal(t, outcomes("a", "outputs"), r.replace(want))
	st = r.status("a")
	assert.Equal(t, "Other", st.Title)
	want.Title, want.Tags, want.Description = "", nil, ""
	assert.Equal(t, outcomes("a", "metadata"), r.replace(want), "cleared")
	st = r.status("a")
	assert.Empty(t, st.Title)
	assert.Empty(t, st.Tags)

	rec.sync(t)
	assert.Equal(t, []string{
		"stream.created:false", "stream.started",
		"stream.updated:metadata", "stream.updated:outputs", "stream.updated:metadata",
	}, rec.lifecycle("a"))
}

// TestMetadataEditWithoutSupervisor: the same edit of a disabled stream is
// "metadata" too, and the status has it; a stream left stopped is tried
// again by it, as by every edit: it stays stopped, or starts.
func TestMetadataEditWithoutSupervisor(t *testing.T) {
	rec := recorder(t)
	r := newMrig(t, func(e *Env) { e.Events = rec.bus })
	a, b := named("a"), named("b")
	a.Disabled = true
	a.Inputs = []spec.Input{{URL: "udp://127.0.0.1:41234"}}
	b.Inputs = []spec.Input{{URL: "udp://127.0.0.1:41235"}}
	c := named("c")
	c.Inputs = b.Inputs // it cannot run beside b
	_, err := r.m.Load([]spec.Stream{a, b, c})
	require.NoError(t, err)
	require.Equal(t, "stopped", r.status("c").State)

	with := func(sp spec.Stream, title string) spec.Stream {
		sp.Title = title
		return sp
	}
	assert.Equal(t, outcomes("a", "metadata", "b", "unchanged", "c", "metadata"), r.replace(with(a, "A"), b, with(c, "C")))
	for name, title := range map[string]string{"a": "A", "c": "C"} {
		st := r.status(name)
		assert.Equal(t, "stopped", st.State, name)
		assert.Equal(t, title, st.Title, name)
	}
	assert.NotEmpty(t, r.status("c").LastError, "why it is stopped")

	// The status hides a URL's secret in either, as Redacted does.
	secret := with(a, "rtsp://ops:zq-pw@cam.example/1")
	secret.Tags = []string{"http://u:zq@h/"}
	r.replace(secret, b, with(c, "C"))
	assert.Equal(t, "rtsp://ops:xxxxx@cam.example/1", r.status("a").Title)
	assert.Equal(t, []string{"http://u:xxxxx@h/"}, r.status("a").Tags)
	r.replace(with(a, "A"), b, with(c, "C"))

	assert.Equal(t, outcomes("a", "unchanged", "b", "deleted", "c", "started"), r.replace(with(a, "A"), with(c, "C2")))
	assert.Equal(t, "C2", r.status("c").Title)
	rec.sync(t)
	assert.Empty(t, rec.of(events.StreamStarted.Type(), "a"))
}

// TestMetadataEditAnswersForListeners: a stream whose title alone an edit
// changes is kept running as it is, so it still refuses that edit when it
// closes the listener of an output the stream has on.
func TestMetadataEditAnswersForListeners(t *testing.T) {
	r := newMrig(t)
	a := named("a")
	r.replace(a)
	r.waitRunning("a")
	sup, want := r.sup("a"), titled("a")

	_, err := r.replaceLis(lisOf(func(l *Listeners) { l.SRTPlay = "" }), want)
	require.ErrorIs(t, err, ErrInvalid)
	assert.ErrorContains(t, err, "the server's srt listener is off")
	assert.Empty(t, r.status("a").Title, "nothing of a refused edit is applied")

	out, err := r.replaceLis(lisOf(func(l *Listeners) { l.RTMPPlay = "192.0.2.1:19351" }), want)
	require.NoError(t, err)
	assert.Equal(t, outcomes("a", "metadata"), out)
	assert.Equal(t, want.Title, r.status("a").Title)
	assert.Same(t, sup, r.sup("a"))
}

// TestMetadataNeverLeaves: no metric and no log line holds the title, the
// description or a tag.
func TestMetadataNeverLeaves(t *testing.T) {
	var logs bytes.Buffer
	r := newMrig(t, func(e *Env) {
		e.Logger = slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	})
	sp := titled("a")
	sp.Title = "zq-title"
	r.replace(sp)
	r.waitRunning("a")
	var reg metrics.Registry
	reg.Register(r.m.Collect)
	w := httptest.NewRecorder()
	reg.Handler().ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	assert.Contains(t, w.Body.String(), `stream="a"`)
	assert.NotContains(t, w.Body.String(), "zq-")
	r.stop()
	assert.NotContains(t, logs.String(), "zq-")
}
