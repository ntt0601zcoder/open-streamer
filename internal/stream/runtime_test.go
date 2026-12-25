package stream

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/events"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/publish"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// tmplCams is an open prefix template: its runtime streams read publish://
// and serve HLS and HTTP-TS.
func tmplCams() spec.Template {
	return spec.Template{
		Name: "cams", Prefixes: []string{"cams"}, MaxStreams: 50,
		Inputs:  []spec.Input{{URL: spec.PublishURL}},
		Outputs: &spec.Outputs{HLS: true, HTTPTS: true},
	}
}

// withTemplates makes specs and tmpls the set, which must be accepted;
// each spec, resolved, passes Validate.
func (r *mrig) withTemplates(tmpls []spec.Template, specs ...spec.Stream) []Outcome {
	r.t.Helper()
	byName := templateMap(tmpls)
	for _, sp := range specs {
		require.NoError(r.t, resolveIn(sp, byName).Validate(), sp.Name)
	}
	out, err := r.m.ReplaceSet(context.Background(), Set{Streams: specs, VOD: r.m.VOD(), Templates: tmpls}, r.commit)
	require.NoError(r.t, err)
	return out
}

// endRec records Env.OnRuntimeEnd's calls, and whether edit was free and
// the stream gone from the set at each.
type endRec struct {
	m   *Manager // set once the manager is built, before any call
	mu  sync.Mutex
	got []string
	bad []string
}

func (e *endRec) hook(env *Env) {
	env.OnRuntimeEnd = func(name, template, reason string, _ uint64) {
		free := e.m.edit.TryLock()
		if free {
			e.m.edit.Unlock()
		}
		e.mu.Lock()
		defer e.mu.Unlock()
		e.got = append(e.got, name+":"+template+":"+reason)
		if !free {
			e.bad = append(e.bad, name+": called under edit")
		}
		if e.m.IsRuntime(name) {
			e.bad = append(e.bad, name+": still in the set")
		}
	}
}

func (e *endRec) calls() ([]string, []string) {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.got...), append([]string(nil), e.bad...)
}

// runtimeLife returns the stream.* events of stream, with the runtime
// fields of stream.created and stream.deleted.
func (r *busRec) runtimeLife(stream string) []string {
	var out []string
	for _, e := range r.all() {
		if e.ev.Stream != stream || !strings.HasPrefix(string(e.ev.Type), "stream.") {
			continue
		}
		s := string(e.ev.Type)
		switch d := e.ev.Data.(type) {
		case events.Created:
			if d.Runtime {
				s += ":runtime:" + d.Template
			}
		case events.Deleted:
			if d.Runtime {
				s += ":runtime:" + d.Reason
			}
		case events.Updated:
			s += ":" + d.Applied
		}
		out = append(out, s)
	}
	return out
}

// A runtime stream runs its template resolved, beside the config's
// streams but not among them.
func TestRuntimeStart(t *testing.T) {
	rec := recorder(t)
	reg := publish.NewRegistry(nil)
	r := newMrig(t, func(e *Env) { e.Events, e.Publish = rec.bus, reg })
	r.withTemplates([]spec.Template{tmplCams()}, named("a"))

	before := time.Now()
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	after := time.Now()
	r.waitRunning("cams-cam1")
	assert.True(t, r.m.IsRuntime("cams-cam1"))
	assert.False(t, r.m.IsRuntime("a"))
	assert.False(t, r.m.IsRuntime("nope"))

	rt := r.m.Runtime()
	require.Len(t, rt, 1)
	assert.Equal(t, "cams-cam1", rt[0].Name)
	assert.Equal(t, "cams", rt[0].Template)
	assert.False(t, rt[0].Since.Before(before) || rt[0].Since.After(after), "since %v", rt[0].Since)

	created := rec.wait(t, events.StreamCreated.Type(), "cams-cam1", 1)
	assert.Equal(t, events.Created{Runtime: true, Template: "cams"}, created[0].Data)
	rec.wait(t, events.StreamStarted.Type(), "cams-cam1", 1)
	assert.Equal(t, []string{"stream.created:runtime:cams", "stream.started"}, rec.runtimeLife("cams-cam1"))

	// Not a document of the config: Get and List do not show it.
	_, ok := r.m.Get("cams-cam1")
	assert.False(t, ok)
	require.Len(t, r.m.List(), 1)
	assert.Equal(t, "a", r.m.List()[0].Name)
	// Resolved and Effective do.
	sp, ok := r.m.Resolved("cams-cam1")
	require.True(t, ok)
	assert.Equal(t, []spec.Input{{URL: spec.PublishURL}}, sp.Inputs)
	assert.Equal(t, &spec.Outputs{HLS: true, HTTPTS: true}, sp.Outputs)
	assert.Equal(t, "cams", sp.Template)
	eff := r.m.Effective()
	names := make([]string, 0, len(eff))
	for _, s := range eff {
		names = append(names, s.Name)
	}
	assert.Equal(t, []string{"a", "cams-cam1"}, names)

	// An open template: its publishers need no token; the registry is the
	// server's.
	in := genIngestEnv(t, r.sup("cams-cam1"))
	assert.False(t, in.PublishRequired)
	assert.Same(t, reg, in.Publish)
	assert.Equal(t, "cams-cam1", in.Stream)
	assert.True(t, genIngestEnv(t, r.waitSup(t, "a")).PublishRequired, "a configured stream")
}

// waitSup waits for name's current generation and returns its supervisor.
func (r *mrig) waitSup(t testing.TB, name string) *Supervisor {
	t.Helper()
	r.waitRunning(name)
	return r.sup(name)
}

// StartRuntime refuses a taken name, a template that takes no publish, and
// starts over its caps, changing nothing.
func TestRuntimeRefusals(t *testing.T) {
	r := newMrig(t)
	one := tmplCams()
	one.Name, one.Prefixes, one.MaxStreams = "one", []string{"one"}, 1
	plain := spec.Template{Name: "plain", Inputs: []spec.Input{{URL: spec.PublishURL}}}
	pull := tmplCams()
	pull.Name, pull.Prefixes = "pull", []string{"pull"}
	pull.Inputs = []spec.Input{{URL: "http://source.test/pull.ts"}}
	r.withTemplates([]spec.Template{tmplCams(), one, plain, pull}, named("cams-x"))

	assert.ErrorIs(t, r.m.StartRuntime("cams-x", "cams"), ErrNameTaken, "a configured name")
	require.NoError(t, r.m.StartRuntime("cams-y", "cams"))
	assert.ErrorIs(t, r.m.StartRuntime("cams-y", "cams"), ErrNameTaken, "a second start")
	assert.ErrorIs(t, r.m.StartRuntime("camz-y", "camz"), ErrNoTemplate, "an unknown template")
	assert.ErrorIs(t, r.m.StartRuntime("plain-y", "plain"), ErrNoTemplate, "no prefixes")
	assert.ErrorIs(t, r.m.StartRuntime("pull-y", "pull"), ErrNoTemplate, "no publish://")
	require.NoError(t, r.m.StartRuntime("one-a", "one"))
	assert.ErrorIs(t, r.m.StartRuntime("one-b", "one"), ErrRuntimeLimit, "max_streams 1 reached")
	err := r.m.StartRuntime("cams-Bad", "cams")
	assert.ErrorIs(t, err, ErrInvalid, "an invalid name")
	assert.Equal(t, []string{"cams-y", "one-a"}, runtimeNames(r.m))

	// Over the set's cap: 1000 streams, configured and runtime together.
	many := []spec.Stream{named("cams-x")}
	for i := len(many); i < spec.MaxStreams-2; i++ {
		d := named(fmt.Sprintf("d%03d", i))
		d.Disabled = true
		many = append(many, d)
	}
	r.withTemplates([]spec.Template{tmplCams(), one, plain, pull}, many...)
	require.Len(t, r.m.Effective(), spec.MaxStreams)
	assert.ErrorIs(t, r.m.StartRuntime("cams-z", "cams"), ErrRuntimeLimit, "1000 streams")
	assert.Equal(t, []string{"cams-y", "one-a"}, runtimeNames(r.m))

	r.stop()
	assert.ErrorIs(t, r.m.StartRuntime("cams-w", "cams"), ErrClosed)
}

// After CloseRuntime no runtime stream is made, and the ones that run go
// on until the stop (final wave M5).
func TestCloseRuntime(t *testing.T) {
	r := newMrig(t)
	r.withTemplates([]spec.Template{tmplCams()})
	require.NoError(t, r.m.StartRuntime("cams-a", "cams"))
	r.m.CloseRuntime()
	assert.ErrorIs(t, r.m.StartRuntime("cams-b", "cams"), ErrClosed)
	assert.Equal(t, []string{"cams-a"}, runtimeNames(r.m))
	r.m.CloseRuntime() // idempotent
	assert.ErrorIs(t, r.m.StartRuntime("cams-b", "cams"), ErrClosed)
}

// runtimeNames returns the names of m's runtime streams.
func runtimeNames(m *Manager) []string {
	rts := m.Runtime()
	out := make([]string, 0, len(rts))
	for _, rt := range rts {
		out = append(out, rt.Name)
	}
	return out
}

// An edit whose configured streams and the runtime ones are over the cap
// succeeds: the newest runtime streams end "limit".
func TestRuntimeCapOnApply(t *testing.T) {
	rec := recorder(t)
	ends := &endRec{}
	r := newMrig(t, func(e *Env) { e.Events = rec.bus }, ends.hook)
	ends.m = r.m
	tm := tmplCams()
	tm.MaxStreams = 0
	tm.PublishAuth = true
	r.withTemplates([]spec.Template{tm})
	// Started from c9 down to c0: the newest are c4 .. c0, the first by name.
	for i := 9; i >= 0; i-- {
		require.NoError(t, r.m.StartRuntime(fmt.Sprintf("cams-c%d", i), "cams"))
	}
	conf := make([]spec.Stream, 0, spec.MaxStreams-5)
	for i := range spec.MaxStreams - 5 {
		d := named(fmt.Sprintf("d%03d", i))
		d.Disabled = true
		conf = append(conf, d)
	}
	out := r.withTemplates([]spec.Template{tm}, conf...)
	assert.Len(t, out, len(conf)+5, "the configured streams and the ended runtime ones")
	for i := range 5 {
		assert.Contains(t, out, Outcome{Name: fmt.Sprintf("cams-c%d", i), Applied: appliedDeleted})
	}
	assert.Equal(t, []string{"cams-c5", "cams-c6", "cams-c7", "cams-c8", "cams-c9"}, runtimeNames(r.m))
	assert.Len(t, r.m.Effective(), spec.MaxStreams)
	got, bad := ends.calls()
	assert.Equal(t, []string{
		"cams-c0:cams:limit", "cams-c1:cams:limit", "cams-c2:cams:limit", "cams-c3:cams:limit", "cams-c4:cams:limit",
	}, got)
	assert.Empty(t, bad)
	for i := range 5 {
		name := fmt.Sprintf("cams-c%d", i)
		rec.wait(t, events.StreamStopped.Type(), name, 1)
		assert.Equal(t, []string{
			"stream.created:runtime:cams", "stream.started", "stream.deleted:runtime:limit", "stream.stopped",
		}, rec.runtimeLife(name), name)
	}
}

// A configured stream that takes a runtime stream's name wins: one step
// ends the one and creates the other.
func TestRuntimeReplacedByConfig(t *testing.T) {
	rec := recorder(t)
	ends := &endRec{}
	r := newMrig(t, func(e *Env) { e.Events = rec.bus }, ends.hook)
	ends.m = r.m
	r.withTemplates([]spec.Template{tmplCams()})
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	r.waitRunning("cams-cam1")
	old := r.sup("cams-cam1")
	require.False(t, genIngestEnv(t, old).PublishRequired)

	conf := spec.Stream{Name: "cams-cam1", Template: "cams"}
	assert.Equal(t, outcomes("cams-cam1", "created"), r.withTemplates([]spec.Template{tmplCams()}, conf))
	assert.False(t, r.m.IsRuntime("cams-cam1"))
	assert.Empty(t, r.m.Runtime())
	got, ok := r.m.Get("cams-cam1")
	require.True(t, ok)
	assert.Equal(t, conf, got)
	calls, bad := ends.calls()
	assert.Equal(t, []string{"cams-cam1:cams:replaced"}, calls)
	assert.Empty(t, bad)

	r.waitRunning("cams-cam1")
	require.NotSame(t, old, r.sup("cams-cam1"))
	assert.True(t, genIngestEnv(t, r.sup("cams-cam1")).PublishRequired, "a configured stream always needs a token")
	rec.wait(t, events.StreamStarted.Type(), "cams-cam1", 2)
	rec.sync(t)
	assert.Equal(t, []string{
		"stream.created:runtime:cams", "stream.started",
		"stream.deleted:runtime:replaced", "stream.created", "stream.stopped", "stream.started",
	}, rec.runtimeLife("cams-cam1"))
}

// A runtime stream follows its template: re-resolved on an edit of it,
// ended when it is gone or takes no publish.
func TestRuntimeTemplateRemoved(t *testing.T) {
	rec := recorder(t)
	ends := &endRec{}
	r := newMrig(t, func(e *Env) { e.Events = rec.bus }, ends.hook)
	ends.m = r.m
	tm := tmplCams()
	r.withTemplates([]spec.Template{tm}, named("a"))
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	r.waitRunning("cams-cam1")
	sup := r.sup("cams-cam1")

	// Its outputs edited: in place.
	tm.Outputs = &spec.Outputs{HLS: true, HTTPTS: true, DASH: true}
	assert.Equal(t, outcomes("a", "unchanged", "cams-cam1", "outputs"), r.withTemplates([]spec.Template{tm}, named("a")))
	sp, _ := r.m.Resolved("cams-cam1")
	assert.True(t, sp.Out().DASH)
	assert.Same(t, sup, r.sup("cams-cam1"))
	assert.True(t, sup.View().Outputs.DASH)
	// An unchanged edit lists only the configured streams.
	assert.Equal(t, outcomes("a", "unchanged"), r.withTemplates([]spec.Template{tm}, named("a")))

	// publish_auth on: the next build's publishers need a token.
	tm.PublishAuth = true
	r.withTemplates([]spec.Template{tm}, named("a"))
	assert.False(t, (*r.m.streams.Load())["cams-cam1"].open.Load())
	assert.True(t, sup.env.publishRequired(), "the supervisor's flag")

	// The template removed.
	assert.Equal(t, outcomes("a", "unchanged", "cams-cam1", "deleted"), r.withTemplates(nil, named("a")))
	assert.False(t, r.m.IsRuntime("cams-cam1"))
	rec.wait(t, events.StreamStopped.Type(), "cams-cam1", 1)

	// Without prefixes, or without publish://.
	r.withTemplates([]spec.Template{tm}, named("a"))
	require.NoError(t, r.m.StartRuntime("cams-cam2", "cams"))
	require.NoError(t, r.m.StartRuntime("cams-cam3", "cams"))
	noPrefix := tm
	noPrefix.Prefixes = nil
	noPrefix.MaxStreams, noPrefix.PublishAuth = 0, false
	assert.Equal(t, outcomes("a", "unchanged", "cams-cam2", "deleted", "cams-cam3", "deleted"),
		r.withTemplates([]spec.Template{noPrefix}, named("a")))
	r.withTemplates([]spec.Template{tm}, named("a"))
	require.NoError(t, r.m.StartRuntime("cams-cam4", "cams"))
	pull := tm
	pull.Inputs = []spec.Input{{URL: "http://source.test/pull.ts"}}
	assert.Equal(t, outcomes("a", "unchanged", "cams-cam4", "deleted"), r.withTemplates([]spec.Template{pull}, named("a")))
	assert.Empty(t, r.m.Runtime())

	got, bad := ends.calls()
	assert.Equal(t, []string{
		"cams-cam1:cams:template_removed",
		"cams-cam2:cams:template_removed", "cams-cam3:cams:template_removed",
		"cams-cam4:cams:template_removed",
	}, got)
	assert.Empty(t, bad)
	rec.sync(t)
	assert.Equal(t, []string{
		"stream.created:runtime:cams", "stream.started", "stream.updated:outputs",
		"stream.deleted:runtime:template_removed", "stream.stopped",
	}, rec.runtimeLife("cams-cam1"))
}

// A runtime stream that cannot run beside the edited set ends; the edit
// does not fail.
func TestRuntimeJudgedLast(t *testing.T) {
	ends := &endRec{}
	r := newMrig(t, ends.hook)
	ends.m = r.m
	tm := tmplCams()
	r.withTemplates([]spec.Template{tm})
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	// The template's outputs turn on RTMP, which the server does not
	// serve: the runtime stream cannot run under it.
	r.m.lis.RTMPPlay, r.m.lis.RTMPApp = "", ""
	tm.Outputs = &spec.Outputs{HLS: true, RTMP: true}
	assert.Equal(t, outcomes("cams-cam1", "deleted"), r.withTemplates([]spec.Template{tm}))
	got, _ := ends.calls()
	assert.Equal(t, []string{"cams-cam1:cams:template_removed"}, got)
	assert.ErrorIs(t, r.m.StartRuntime("cams-cam1", "cams"), ErrInvalid)
}

// StopRuntime ends a runtime stream, and only one.
func TestRuntimeStop(t *testing.T) {
	rec := recorder(t)
	ends := &endRec{}
	r := newMrig(t, func(e *Env) { e.Events = rec.bus }, ends.hook)
	ends.m = r.m
	r.withTemplates([]spec.Template{tmplCams()}, named("a"))
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	r.waitRunning("cams-cam1")

	assert.False(t, r.m.StopRuntime("a", EndIdle), "a configured stream")
	assert.False(t, r.m.StopRuntime("nope", EndIdle))
	assert.True(t, r.m.StopRuntime("cams-cam1", EndIdle))
	assert.False(t, r.m.StopRuntime("cams-cam1", EndIdle), "twice")
	assert.False(t, r.m.IsRuntime("cams-cam1"))
	_, ok := r.m.Status("cams-cam1")
	assert.False(t, ok)
	_, ok = r.m.Status("a")
	assert.True(t, ok)

	deleted := rec.wait(t, events.StreamDeleted.Type(), "cams-cam1", 1)
	assert.Equal(t, events.Deleted{Runtime: true, Reason: EndIdle}, deleted[0].Data)
	rec.wait(t, events.StreamStopped.Type(), "cams-cam1", 1)
	assert.Equal(t, []string{
		"stream.created:runtime:cams", "stream.started", "stream.deleted:runtime:idle", "stream.stopped",
	}, rec.runtimeLife("cams-cam1"))
	got, bad := ends.calls()
	assert.Equal(t, []string{"cams-cam1:cams:idle"}, got)
	assert.Empty(t, bad)

	// The name is free again.
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	r.waitRunning("cams-cam1")
}

// Shutdown stops the runtime streams with the others, without
// stream.deleted.
func TestRuntimeShutdownNoDeleted(t *testing.T) {
	rec := recorder(t)
	ends := &endRec{}
	r := newMrig(t, func(e *Env) { e.Events = rec.bus }, ends.hook)
	ends.m = r.m
	r.withTemplates([]spec.Template{tmplCams()}, named("a"))
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	require.NoError(t, r.m.StartRuntime("cams-cam2", "cams"))
	for _, name := range []string{"a", "cams-cam1", "cams-cam2"} {
		rec.wait(t, events.StreamStarted.Type(), name, 1)
	}
	r.stop()
	for _, name := range []string{"a", "cams-cam1", "cams-cam2"} {
		rec.wait(t, events.StreamStopped.Type(), name, 1)
	}
	assert.False(t, r.m.StopRuntime("cams-cam1", EndIdle), "closed")
	rec.sync(t)
	assert.Empty(t, rec.of(events.StreamDeleted.Type(), ""))
	got, _ := ends.calls()
	assert.Empty(t, got)
}

// StartRuntime and edits are serialised: one start per name wins, and no
// edit loses a runtime stream started beside it.
func TestRuntimeRaces(t *testing.T) {
	r := newMrig(t)
	tm := tmplCams()
	tm.MaxStreams = 0
	tm.PublishAuth = true
	r.withTemplates([]spec.Template{tm}, named("a"))

	var wg sync.WaitGroup
	errs := make([]error, 50)
	for i := range errs {
		wg.Go(func() { errs[i] = r.m.StartRuntime("cams-one", "cams") })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else {
			assert.ErrorIs(t, err, ErrNameTaken)
		}
	}
	assert.Equal(t, 1, won)

	const n = 40
	started := make([]error, n)
	wg.Go(func() {
		for i := range 10 {
			a := named("a")
			if i%2 == 1 {
				a.Outputs.DASH = !a.Outputs.DASH
			}
			_, err := r.m.ReplaceSet(context.Background(),
				Set{Streams: []spec.Stream{a, named(fmt.Sprintf("b%d", i))}, Templates: []spec.Template{tm}}, nil)
			assert.NoError(t, err)
		}
	})
	for i := range n {
		wg.Go(func() { started[i] = r.m.StartRuntime(fmt.Sprintf("cams-r%02d", i), "cams") })
	}
	wg.Wait()
	want := make([]string, 0, 1+n)
	want = append(want, "cams-one")
	for i, err := range started {
		require.NoError(t, err, i)
		want = append(want, fmt.Sprintf("cams-r%02d", i))
	}
	assert.Equal(t, want, runtimeNames(r.m))
	for _, name := range want {
		assert.NotNil(t, r.sup(name), name)
	}
	list := r.m.List()
	require.Len(t, list, 2)
	assert.Equal(t, []string{"a", "b9"}, []string{list[0].Name, list[1].Name})
}

// Templates returns copies: editing one changes nothing the manager holds.
func TestTemplatesCopies(t *testing.T) {
	r := newMrig(t)
	tm := fullTemplate()
	r.withTemplates([]spec.Template{tm})
	got := r.m.Templates()
	require.Len(t, got, 1)
	assert.Equal(t, tm, got["full"])
	scribbleTemplate(t, got["full"])
	assert.Equal(t, tm, r.m.Templates()["full"])
	// And the manager does not keep the caller's.
	tm2 := fullTemplate()
	r.withTemplates([]spec.Template{tm2})
	scribbleTemplate(t, tm2)
	assert.Equal(t, fullTemplate(), r.m.Templates()["full"])
}

// fullTemplate is a template that writes every field.
func fullTemplate() spec.Template {
	lang := "vi"
	return spec.Template{
		Name: "full", Prefixes: []string{"full", "x/hd"}, PublishAuth: true, MaxStreams: 3,
		Inputs:        []spec.Input{{URL: spec.PublishURL}, {URL: "http://source.test/b.ts", TimeoutSec: 3, Headers: map[string]string{"A": "b"}}},
		Layout:        []string{"video", "audio"},
		AudioLanguage: &lang,
		Transcode: &spec.Transcode{
			Renditions: []spec.Rendition{{Label: "720", Height: 720, BitrateKbps: 1000}},
			Audio:      &spec.Audio{BitrateKbps: 96},
			Watermark:  &spec.Watermark{Text: "x"},
		},
		Thumbnail: &spec.Thumbnail{IntervalSec: 10},
		DVR:       &spec.DVR{RetentionHours: 1},
		Live:      &spec.Live{SegmentSec: 4, WindowSegments: 12},
		Outputs:   &spec.Outputs{HLS: true, Push: []spec.Push{{URL: "rtmp://h/app/key"}}},

		PlaybackPolicy: spec.Lang("geo"),
	}
}

// scribbleTemplate writes through every pointer, slice and map of t's
// fields (one level of slices of structs and of pointers to structs), so a
// copy that shares any of them shows it. Every field of spec.Template must
// be one it knows.
func scribbleTemplate(t *testing.T, tm spec.Template) {
	t.Helper()
	v := reflect.ValueOf(tm)
	for i := range v.NumField() {
		f := v.Field(i)
		name := v.Type().Field(i).Name
		if k := f.Kind(); k == reflect.String || k == reflect.Bool || k == reflect.Int {
			continue // copied with the struct
		}
		require.Contains(t, []reflect.Kind{reflect.Slice, reflect.Pointer}, f.Kind(),
			"scribbleTemplate does not know the field %s", name)
		require.False(t, f.IsZero(), "fullTemplate writes %s", name)
		require.True(t, scribbleValue(f), "%s holds nothing to scribble", name)
	}
}

// scribbleValue changes what v, a slice or a pointer of a value it was
// handed by value, points to, and the slices and pointers in it, and
// reports whether it changed anything.
func scribbleValue(v reflect.Value) bool {
	k := v.Kind()
	switch {
	case k == reflect.String && v.CanSet():
		v.SetString(v.String() + "!")
		return true
	case k == reflect.Int && v.CanSet():
		v.SetInt(v.Int() + 7)
		return true
	case k == reflect.Bool && v.CanSet():
		v.SetBool(!v.Bool())
		return true
	case k == reflect.Struct:
		changed := false
		for i := range v.NumField() {
			changed = scribbleValue(v.Field(i)) || changed
		}
		return changed
	case k == reflect.Slice:
		changed := false
		for i := range v.Len() {
			changed = scribbleValue(v.Index(i)) || changed
		}
		return changed
	case k == reflect.Pointer && !v.IsNil():
		return scribbleValue(v.Elem())
	case k == reflect.Map && v.Type().Elem().Kind() == reflect.String:
		for _, key := range v.MapKeys() {
			v.SetMapIndex(key, reflect.ValueOf(v.MapIndex(key).String()+"!"))
		}
		return v.Len() > 0
	}
	return false
}

// One template edit that turns publish_auth on and rebuilds a runtime
// stream builds the new generation for a token: the flag is stored before
// the supervisor gets the edit, never after.
func TestRuntimePublishAuthWithRebuild(t *testing.T) {
	r := newMrig(t)
	tm := tmplCams()
	r.withTemplates([]spec.Template{tm})
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	sup := r.waitSup(t, "cams-cam1")
	require.False(t, genIngestEnv(t, sup).PublishRequired)
	gen := r.status("cams-cam1").Generation

	// The seam lets the supervisor rebuild before apply goes on: what
	// apply stores after Submit would come too late for that build.
	r.m.submitted = func(name string) {
		if name != "cams-cam1" {
			return
		}
		require.Eventually(t, func() bool { return sup.View().Gen > gen }, waitFor, time.Millisecond, "the rebuild")
	}
	tm.PublishAuth = true
	tm.Layout = []string{"video"}
	assert.Equal(t, outcomes("cams-cam1", "rebuild"), r.withTemplates([]spec.Template{tm}))
	r.m.submitted = nil
	assert.Greater(t, sup.View().Gen, gen)
	assert.True(t, genIngestEnv(t, sup).PublishRequired, "the rebuilt generation needs a token")
}

// Replace keeps the templates in force: the streams that inherit and the
// runtime streams keep running, resolved as before.
func TestReplaceKeepsTemplates(t *testing.T) {
	r := newMrig(t)
	a := spec.Stream{Name: "a", Template: "t", Inputs: []spec.Input{{URL: "http://source.test/a.ts"}}}
	r.withTemplates([]spec.Template{tmplT(), tmplCams()}, a)
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	r.waitRunning("a", "cams-cam1")
	before := r.m.Effective()
	supA, supR := r.sup("a"), r.sup("cams-cam1")

	out, err := r.m.Replace(context.Background(), []spec.Stream{a, named("b")}, nil)
	require.NoError(t, err)
	assert.Equal(t, outcomes("a", "unchanged", "b", "created"), out)
	assert.Equal(t, map[string]spec.Template{"t": tmplT(), "cams": tmplCams()}, r.m.Templates())
	assert.Equal(t, []string{"cams-cam1"}, runtimeNames(r.m))
	assert.Same(t, supA, r.sup("a"))
	assert.Same(t, supR, r.sup("cams-cam1"))
	res, _ := r.m.Resolved("a")
	assert.Equal(t, before[0], res)
	res, _ = r.m.Resolved("cams-cam1")
	assert.Equal(t, before[1], res)
}

// An end reaches OnRuntimeEnd after the edit lock, so a stream of the same
// name may have started in between: the hook gets the ended stream's
// creation number, and Runtime shows the newer stream's, so a consumer can
// ignore the stale end.
func TestRuntimeEndSeq(t *testing.T) {
	type call struct {
		reason  string
		seq     uint64
		current []RuntimeInfo // Runtime() as the hook ran
	}
	entered, release := make(chan struct{}), make(chan struct{})
	calls := make(chan call, 4)
	var m *Manager
	r := newMrig(t, func(e *Env) {
		e.OnRuntimeEnd = func(_, _, reason string, seq uint64) {
			if reason == EndIdle {
				close(entered)
				<-release // the test starts the name again meanwhile
			}
			calls <- call{reason: reason, seq: seq, current: m.Runtime()}
		}
	})
	m = r.m
	r.withTemplates([]spec.Template{tmplCams()})
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	first := r.m.Runtime()[0].Seq
	require.NotZero(t, first)

	stopped := make(chan bool)
	go func() { stopped <- r.m.StopRuntime("cams-cam1", EndIdle) }()
	<-entered
	// The old stream left the set and edit is free: the name restarts
	// before the old end's hook has run.
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	second := r.m.Runtime()[0].Seq
	assert.Greater(t, second, first, "a new creation number")
	close(release)
	require.True(t, <-stopped)

	c := <-calls
	assert.Equal(t, EndIdle, c.reason)
	assert.Equal(t, first, c.seq, "the hook names the stream that ended")
	require.Len(t, c.current, 1)
	assert.Equal(t, second, c.current[0].Seq, "the stream of the name now is the newer one: the end is stale")

	// An edit's ends carry their seq too.
	r.withTemplates(nil)
	c = <-calls
	assert.Equal(t, call{reason: EndTemplateRemoved, seq: second, current: nil}, c)

	// The API's runtime list has no seq.
	r.withTemplates([]spec.Template{tmplCams()})
	require.NoError(t, r.m.StartRuntime("cams-x", "cams"))
	js, err := json.Marshal(r.m.Runtime())
	require.NoError(t, err)
	assert.NotContains(t, strings.ToLower(string(js)), "seq")
}
