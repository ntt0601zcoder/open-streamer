package stream

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// The mount directories of these tests. Nothing opens them: the streams
// read through Env.Open.
const (
	clipsDir   = "/srv/vod/clips"
	moviesDir  = "/srv/vod/movies"
	movies2Dir = "/srv/vod/movies2"
)

// mountsOf returns the mounts of name, path pairs.
func mountsOf(t testing.TB, pairs ...string) vod.Mounts {
	t.Helper()
	var list []vod.Mount
	for i := 0; i+1 < len(pairs); i += 2 {
		list = append(list, vod.Mount{Name: pairs[i], Path: pairs[i+1]})
	}
	m, errs := vod.New(list)
	require.Empty(t, errs)
	return m
}

// replaceSet makes set the manager's, which must be accepted.
func (r *mrig) replaceSet(set Set) []Outcome {
	r.t.Helper()
	for _, sp := range set.Streams {
		require.NoError(r.t, sp.Validate(), sp.Name)
	}
	out, err := r.m.ReplaceSet(context.Background(), set, r.commit)
	require.NoError(r.t, err)
	return out
}

// refuseSet makes set the manager's, which must be refused without a
// commit.
func (r *mrig) refuseSet(set Set) error {
	r.t.Helper()
	before := r.commits.Load()
	out, err := r.m.ReplaceSet(context.Background(), set, r.commit)
	require.Error(r.t, err)
	require.Nil(r.t, out)
	require.Equal(r.t, before, r.commits.Load(), "commit was called for a refused edit")
	return err
}

// assertNoMountDir fails if text holds one of the mount directories.
func assertNoMountDir(t testing.TB, text string) {
	t.Helper()
	assert.NotContains(t, text, "/srv/vod", "a mount's host path in %q", text)
}

// A VOD input names a mount of Env.VOD, whatever Env.Open is; its file is
// not looked at (R-V6).
func TestCheckVOD(t *testing.T) {
	m := mountsOf(t, "clips", clipsDir, "movies", moviesDir)
	for _, seam := range []bool{false, true} {
		env := served(Env{VOD: m})
		if seam {
			env.Open = newScript(t).Open
		}
		err := Check(withInputs(camSpec(), "films://a.mp4"), env)
		require.EqualError(t, err, `stream: check: inputs[0]: ingest: vod: films://a.mp4: no VOD mount is named "films"; the VOD mounts are: clips, movies`, "seam %v", seam)
		var nm *vod.NoMountError
		require.ErrorAs(t, err, &nm)
		assert.Equal(t, "films", nm.Name)

		err = Check(withInputs(camSpec(), "http://source.test/a.ts", "films://a.mp4"), env)
		require.ErrorContains(t, err, "stream: check: inputs[1]: ingest: vod: films://a.mp4: no VOD mount", "seam %v", seam)

		// No I/O: the file does not exist, nor does the directory.
		require.NoError(t, Check(withInputs(camSpec(), "movies://missing.mp4"), env), "seam %v", seam)

		env.VOD = vod.Mounts{}
		err = Check(withInputs(camSpec(), "movies://missing.mp4"), env)
		require.EqualError(t, err, `stream: check: inputs[0]: ingest: vod: movies://missing.mp4: no VOD mount is named "movies"; no VOD mount is configured (add one under vod: in the config)`, "seam %v", seam)
	}

	// Through the manager: ErrInvalid, the edit is refused.
	r := newMrig(t, func(e *Env) { e.VOD = m })
	err := r.refuse(withInputs(named("a"), "films://a.mp4"))
	require.ErrorIs(t, err, ErrInvalid)
	assert.EqualError(t, err, `stream "a": check: inputs[0]: ingest: vod: films://a.mp4: no VOD mount is named "films"; the VOD mounts are: clips, movies`)
	assert.Equal(t, outcomes("a", "created"), r.replace(withInputs(named("a"), "movies://a.mp4")))
}

// A bare path and a file:// input are refused by Check, whatever Env.Open is, with R-V6's text and the mounts there
// are; through the manager the edit is refused.
func TestCheckRefusesFiles(t *testing.T) {
	const refusal = "a file is read through a VOD mount: write <vod_name>://<path in the VOD>"
	m := mountsOf(t, "clips", clipsDir, "movies", moviesDir)
	for _, seam := range []bool{false, true} {
		env := served(Env{VOD: m})
		if seam {
			env.Open = newScript(t).Open
		}
		for _, row := range []struct{ u, shown string }{
			{"/srv/a.ts", "/srv/a.ts"},
			{"file:///srv/a.ts?loop=1", "file:///srv/a.ts?loop=1"},
			// A file URL with no authority shows its scheme alone
			// (redact's rule 6).
			{"file:/etc/passwd?x=://", "file:xxxxx"},
			{"file:/etc/passwd#://", "file:xxxxx"},
		} {
			u := row.u
			err := Check(withInputs(camSpec(), u), env)
			require.EqualError(t, err, "stream: check: inputs[0]: ingest: parse "+row.shown+": "+refusal+
				"; the VOD mounts are: clips, movies", "seam %v", seam)
			require.ErrorIs(t, err, ingest.ErrFileInput)
		}
		err := Check(withInputs(camSpec(), "http://source.test/a.ts", "/srv/a.ts"), env)
		require.EqualError(t, err, "stream: check: inputs[1]: ingest: parse /srv/a.ts: "+refusal+
			"; the VOD mounts are: clips, movies", "seam %v", seam)

		env.VOD = vod.Mounts{}
		err = Check(withInputs(camSpec(), "/srv/a.ts"), env)
		require.EqualError(t, err, "stream: check: inputs[0]: ingest: parse /srv/a.ts: "+refusal+
			"; no VOD mount is configured (add one under vod: in the config)", "seam %v", seam)
	}

	// The mounts are checked before the options: a VOD input with a missing mount and an option its file refuses
	// reports the mount.
	sp := camSpec()
	sp.Inputs = []spec.Input{{URL: "films://a.mp4", Program: 2}}
	err := Check(sp, served(Env{VOD: m}))
	require.EqualError(t, err, `stream: check: inputs[0]: ingest: vod: films://a.mp4: no VOD mount is named "films"; `+
		"the VOD mounts are: clips, movies")
	sp.Inputs[0].URL = "movies://a.mp4"
	require.ErrorContains(t, Check(sp, served(Env{VOD: m})), "program and pids are for MPEG-TS inputs",
		"with the mount there, the option is refused")

	r := newMrig(t, func(e *Env) { e.VOD = m })
	err = r.refuse(withInputs(named("a"), "/srv/a.ts"))
	require.ErrorIs(t, err, ErrInvalid)
	require.ErrorIs(t, err, ingest.ErrFileInput)
	assert.EqualError(t, err, `stream "a": check: inputs[0]: ingest: parse /srv/a.ts: `+refusal+
		"; the VOD mounts are: clips, movies")
}

// startHandler is a slog.Handler that discards every record and, each time
// a logger is derived from it with a "stream" attribute, records the mounts
// in force then.
type startHandler struct {
	slog.Handler
	mounts func() vod.Mounts
	mu     *sync.Mutex
	seen   *[][]string
}

func (h startHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	for _, a := range attrs {
		if a.Key == "stream" {
			h.mu.Lock()
			*h.seen = append(*h.seen, h.mounts().Names())
			h.mu.Unlock()
		}
	}
	return h
}

func (h startHandler) WithGroup(string) slog.Handler { return h }

// A stream on a mount that LoadSet's mounts lack is left stopped; an edit
// that adds the mount starts it, and its first open is on the new mounts:
// they are stored before any supervisor starts (R-V16).
//
// The starts are pinned through the logger: NewSupervisor derives its
// logger with Env.Logger.With("stream", name) synchronously, inside
// m.start, while edit is held. So the mounts the handler sees there are
// the ones in force when the supervisor was created, whatever its
// goroutine does later; the opens are recorded as well.
func TestLoadSetUnknownMount(t *testing.T) {
	clips := mountsOf(t, "clips", clipsDir)
	both := mountsOf(t, "clips", clipsDir, "films", moviesDir)

	// newRecorded returns a manager, not running, whose supervisor starts
	// and opens record the mounts in force at each.
	newRecorded := func(first vod.Mounts) (r *mrig, starts, opens func() [][]string) {
		sc := newScript(t)
		var mu sync.Mutex
		var started, opened [][]string
		r = &mrig{t: t, sc: sc}
		open := func(ctx context.Context, url string) (ingest.Reader, error) {
			mu.Lock()
			opened = append(opened, r.m.VOD().Names())
			mu.Unlock()
			return sc.Open(ctx, url)
		}
		logger := slog.New(startHandler{
			Handler: slog.DiscardHandler,
			mounts:  func() vod.Mounts { return r.m.VOD() },
			mu:      &mu, seen: &started,
		})
		r.m = NewManager(served(Env{Open: open, VOD: first, Logger: logger}))
		read := func(p *[][]string) func() [][]string {
			return func() [][]string {
				mu.Lock()
				defer mu.Unlock()
				return append([][]string(nil), *p...)
			}
		}
		return r, read(&started), read(&opened)
	}
	assertNew := func(t *testing.T, what string, got [][]string) {
		t.Helper()
		require.NotEmpty(t, got, "no %s recorded", what)
		for _, names := range got {
			assert.Equal(t, []string{"clips", "films"}, names, "a %s before the mounts were stored", what)
		}
	}
	a := withInputs(named("a"), "films://a.mp4")
	reason := `check: inputs[0]: ingest: vod: films://a.mp4: no VOD mount is named "films"; the VOD mounts are: clips`

	t.Run("added by an edit", func(t *testing.T) {
		r, starts, opens := newRecorded(vod.Mounts{})
		left, err := r.m.LoadSet(Set{Streams: []spec.Stream{a}, VOD: clips})
		require.NoError(t, err)
		require.Len(t, left, 1)
		assert.Equal(t, "a", left[0].Name)
		assert.ErrorIs(t, left[0].Err, ErrInvalid)
		assert.EqualError(t, left[0].Err, `stream "a": `+reason)
		assert.True(t, r.m.VOD().Equal(clips), "LoadSet's mounts are in force")
		r.run()
		st := r.status("a")
		assert.Equal(t, "stopped", st.State)
		assert.Equal(t, reason, st.LastError)
		assert.Zero(t, r.sc.Opens())
		assert.Empty(t, starts(), "a supervisor was created for a stream left stopped")

		assert.Equal(t, outcomes("a", "started"), r.replaceSet(Set{Streams: []spec.Stream{a}, VOD: both}))
		assertNew(t, "start", starts())
		r.waitRunning("a")
		assertNew(t, "open", opens())
		assert.Equal(t, []string{"clips", "films"}, genIngestEnv(t, r.sup("a")).VOD().Names())
		assert.Empty(t, r.m.Stopped())
	})

	t.Run("in LoadSet's own mounts", func(t *testing.T) {
		r, starts, opens := newRecorded(clips)
		left, err := r.m.LoadSet(Set{Streams: []spec.Stream{a}, VOD: both})
		require.NoError(t, err)
		require.Empty(t, left)
		assertNew(t, "start", starts())
		r.run()
		r.waitRunning("a")
		assertNew(t, "open", opens())
	})
}

// A mount that a running stream names cannot go unless the stream's inputs
// change with it; a disabled stream or one left stopped does not hold it
// (R-V11).
func TestReplaceSetMountRemovedInUse(t *testing.T) {
	both := mountsOf(t, "clips", clipsDir, "movies", moviesDir)
	clips := mountsOf(t, "clips", clipsDir)
	a := withInputs(named("a"), "http://source.test/a.ts", "movies://a.mp4")
	b := withInputs(named("b"), "movies://Phim Hay/tập 1.mp4")
	c := withInputs(named("c"), "clips://c.ts")

	t.Run("running", func(t *testing.T) {
		r := newMrig(t, func(e *Env) { e.VOD = both })
		assert.Equal(t, outcomes("a", "created", "b", "created", "c", "created"), r.replace(a, b, c))
		r.waitRunning("a", "b", "c")
		sups := map[string]*Supervisor{"a": r.sup("a"), "b": r.sup("b"), "c": r.sup("c")}

		err := r.refuseSet(Set{Streams: []spec.Stream{a, b, c}, VOD: clips})
		require.ErrorIs(t, err, ErrInvalid)
		assert.EqualError(t, err, `stream "a": check: inputs[1]: ingest: vod: movies://a.mp4: no VOD mount is named "movies"; the VOD mounts are: clips`+"\n"+
			`stream "b": check: inputs[0]: ingest: vod: movies://Phim Hay/tập 1.mp4: no VOD mount is named "movies"; the VOD mounts are: clips`)
		assertNoMountDir(t, err.Error())
		assert.True(t, r.m.VOD().Equal(both), "the mounts changed for a refused edit")
		for name, sup := range sups {
			assert.Same(t, sup, r.sup(name), "%s restarted", name)
		}

		// One of them moves off the mount in the same edit: the other one
		// still holds it.
		err = r.refuseSet(Set{Streams: []spec.Stream{withInputs(a, "clips://a.mp4"), b, c}, VOD: clips})
		assert.EqualError(t, err, `stream "b": check: inputs[0]: ingest: vod: movies://Phim Hay/tập 1.mp4: no VOD mount is named "movies"; the VOD mounts are: clips`)

		// Both move, or go: accepted.
		assert.Equal(t, outcomes("a", "live", "b", "deleted", "c", "unchanged"),
			r.replaceSet(Set{Streams: []spec.Stream{withInputs(a, "clips://a.mp4"), c}, VOD: clips}))
		assert.True(t, r.m.VOD().Equal(clips))
		assert.Same(t, sups["c"], r.sup("c"))
	})

	t.Run("disabled", func(t *testing.T) {
		r := newMrig(t, func(e *Env) { e.VOD = both })
		off := b
		off.Disabled = true
		assert.Equal(t, outcomes("b", "created", "c", "created"), r.replace(off, c))
		assert.Equal(t, outcomes("b", "unchanged", "c", "unchanged"), r.replaceSet(Set{Streams: []spec.Stream{off, c}, VOD: clips}))
		assert.True(t, r.m.VOD().Equal(clips))

		// Enabling it later is refused by Check.
		err := r.refuse(b, c)
		require.ErrorIs(t, err, ErrInvalid)
		assert.EqualError(t, err, `stream "b": check: inputs[0]: ingest: vod: movies://Phim Hay/tập 1.mp4: no VOD mount is named "movies"; the VOD mounts are: clips`)
	})

	t.Run("left stopped", func(t *testing.T) {
		r := &mrig{t: t, sc: newScript(t)}
		r.m = NewManager(served(Env{Open: r.sc.Open}))
		// Left stopped for another input: films is no mount.
		s := withInputs(named("s"), "movies://a.mp4", "films://b.mp4")
		left, err := r.m.LoadSet(Set{Streams: []spec.Stream{s, c}, VOD: both})
		require.NoError(t, err)
		require.Len(t, left, 1)
		r.run()
		assert.Contains(t, r.status("s").LastError, `inputs[1]: ingest: vod: films://b.mp4`)

		assert.Equal(t, outcomes("c", "unchanged", "s", "unchanged"), r.replaceSet(Set{Streams: []spec.Stream{s, c}, VOD: clips}))
		st := r.status("s")
		assert.Equal(t, "stopped", st.State)
		assert.Equal(t, `check: inputs[0]: ingest: vod: movies://a.mp4: no VOD mount is named "movies"; the VOD mounts are: clips`, st.LastError)
		assert.Nil(t, r.sup("s"))
		assert.True(t, r.m.VOD().Equal(clips))
	})
}

// A mount renamed with the inputs that name it, in one edit: accepted, the
// stream's inputs are edited in place.
func TestReplaceSetMountRename(t *testing.T) {
	r := newMrig(t, func(e *Env) { e.VOD = mountsOf(t, "clips", clipsDir, "movies", moviesDir) })
	a := withInputs(named("a"), "movies://a.mp4")
	assert.Equal(t, outcomes("a", "created"), r.replace(a))
	r.waitRunning("a")
	sup := r.sup("a")

	renamed := mountsOf(t, "clips", clipsDir, "films", moviesDir)
	assert.Equal(t, outcomes("a", "live"), r.replaceSet(Set{Streams: []spec.Stream{withInputs(a, "films://a.mp4")}, VOD: renamed}))
	assert.Same(t, sup, r.sup("a"))
	assert.Equal(t, []string{"clips", "films"}, r.m.VOD().Names())
	require.Eventually(t, func() bool { return r.sc.opened("films://a.mp4") > 0 }, waitFor, time.Millisecond)
	r.waitRunning("a")
}

// A mount's path changes: accepted, nothing restarts, and the readers reach
// the new directory through the generation's ingest.Env at their next pass
// (R-V11).
func TestReplaceSetMountPath(t *testing.T) {
	r := newMrig(t, func(e *Env) { e.VOD = mountsOf(t, "clips", clipsDir, "movies", moviesDir) })
	a := withInputs(named("a"), "movies://a.mp4")
	assert.Equal(t, outcomes("a", "created"), r.replace(a))
	r.waitRunning("a")
	sup := r.sup("a")
	g := currentGen(sup)
	in := genIngestEnv(t, sup)
	root, _ := in.VOD().Root("movies")
	require.Equal(t, moviesDir, root)

	assert.Equal(t, outcomes("a", "unchanged"),
		r.replaceSet(Set{Streams: []spec.Stream{a}, VOD: mountsOf(t, "clips", clipsDir, "movies", movies2Dir)}))
	assert.Same(t, sup, r.sup("a"))
	assert.Same(t, g, currentGen(sup), "the stream was rebuilt")
	root, _ = r.m.VOD().Root("movies")
	assert.Equal(t, movies2Dir, root)
	root, _ = genIngestEnv(t, sup).VOD().Root("movies")
	assert.Equal(t, movies2Dir, root, "the generation's getter returns the mounts in force")
	root, _ = in.VOD().Root("movies")
	assert.Equal(t, movies2Dir, root, "the getter taken before the edit")
}

// VODRefs lists every VOD input of every stream, in any state, by name and
// input index, the path as written.
func TestVODRefs(t *testing.T) {
	r := &mrig{t: t, sc: newScript(t)}
	r.m = NewManager(served(Env{Open: r.sc.Open}))
	a := withInputs(named("a"), "http://source.test/a.ts", "movies://a.mp4", "clips://Phim Hay/tập 1.ts")
	b := withInputs(named("b"), "movies://b.mp4")
	b.Disabled = true
	c := withInputs(named("c"), "alias://a.mp4")
	d := named("d")
	left, err := r.m.LoadSet(Set{Streams: []spec.Stream{d, c, b, a}, VOD: mountsOf(t, "clips", clipsDir, "movies", moviesDir)})
	require.NoError(t, err)
	require.Len(t, left, 1)
	r.run()
	r.waitRunning("a")
	assert.Equal(t, []VODRef{
		{Stream: "a", Input: 1, Mount: "movies", Path: "a.mp4"},
		{Stream: "a", Input: 2, Mount: "clips", Path: "Phim Hay/tập 1.ts"},
		{Stream: "b", Input: 0, Mount: "movies", Path: "b.mp4"},
		{Stream: "c", Input: 0, Mount: "alias", Path: "a.mp4"},
	}, r.m.VODRefs())

	assert.Empty(t, NewManager(Env{}).VODRefs())
}

// Load and Replace keep the mounts in force: NewManager's first, then the
// last edit's.
func TestLoadReplaceUnchanged(t *testing.T) {
	both := mountsOf(t, "clips", clipsDir, "movies", moviesDir)
	r := &mrig{t: t, sc: newScript(t)}
	r.m = NewManager(served(Env{Open: r.sc.Open, VOD: both}))
	assert.True(t, r.m.VOD().Equal(both))
	a := withInputs(named("a"), "movies://a.mp4")
	left, err := r.m.Load([]spec.Stream{a})
	require.NoError(t, err)
	assert.Empty(t, left)
	r.run()
	r.waitRunning("a")
	assert.True(t, r.m.VOD().Equal(both))

	b := withInputs(named("b"), "clips://b.ts")
	assert.Equal(t, outcomes("a", "unchanged", "b", "created"), r.replace(a, b))
	assert.True(t, r.m.VOD().Equal(both))

	three := mountsOf(t, "clips", clipsDir, "films", movies2Dir, "movies", moviesDir)
	assert.Equal(t, outcomes("a", "unchanged", "b", "unchanged"), r.replaceSet(Set{Streams: []spec.Stream{a, b}, VOD: three}))
	f := withInputs(named("f"), "films://f.mp4")
	assert.Equal(t, outcomes("a", "unchanged", "b", "unchanged", "f", "created"), r.replace(a, b, f))
	assert.True(t, r.m.VOD().Equal(three), "Replace kept NewManager's mounts, not the last edit's")
	r.waitRunning("a", "b", "f")

	// Without mounts, a VOD input is left stopped at Load, as any input
	// Check refuses.
	m := NewManager(served(Env{Open: r.sc.Open}))
	left, err = m.Load([]spec.Stream{a})
	require.NoError(t, err)
	require.Len(t, left, 1)
	assert.ErrorContains(t, left[0].Err, "no VOD mount is configured")
}

// A supervisor outside a manager reads Env.VOD.
func TestEnvVODMounts(t *testing.T) {
	m := mountsOf(t, "movies", moviesDir)
	assert.True(t, Env{VOD: m}.vodMounts()().Equal(m))
	assert.Empty(t, Env{}.vodMounts()().Names())
}

// ioFailure is an input failure that holds vod.ErrIO, as ingest's VOD
// reader returns it: its text says only that the file system failed, and a
// path wrapper deeper in its chain holds a host path.
type ioFailure struct{}

func (ioFailure) Error() string { return "ingest: vod: movies://a.mp4: the file system failed" }
func (ioFailure) Unwrap() []error {
	return []error{vod.ErrIO, &fs.PathError{Op: "open", Path: moviesDir + "/a.mp4", Err: errors.New("input/output error")}}
}

// An input failure that holds vod.ErrIO is logged at warn with its cause,
// which holds no host path (R-V5).
func TestInputFailedLogsCause(t *testing.T) {
	var logs syncBuffer
	logger, err := logging.New(&logs, "debug", "json")
	require.NoError(t, err)
	r := newMrig(t, func(e *Env) {
		e.Logger = logger
		e.VOD = mountsOf(t, "movies", moviesDir)
	})
	r.sc.set(func(s *script) { s.openErr = ioFailure{} })
	r.replace(withInputs(named("a"), "movies://a.mp4"))
	const msg = "stream: input failed"
	require.Eventually(t, func() bool { return len(logLines(t, &logs, msg)) > 0 }, waitFor, time.Millisecond)
	line := logLines(t, &logs, msg)[0]
	assert.Equal(t, "WARN", line["level"])
	assert.Equal(t, "input/output error", line["cause"])
	assert.Equal(t, "pipeline: open: ingest: vod: movies://a.mp4: the file system failed", line["err"])
	assert.Equal(t, "input 0: pipeline: open: ingest: vod: movies://a.mp4: the file system failed", r.status("a").LastError)
	assertNoMountDir(t, logs.String())

	// Any other failure has no cause.
	r.sc.set(func(s *script) { s.openErr = errors.New("ingest: vod: movies://a.mp4: no such file") })
	require.Eventually(t, func() bool {
		for _, l := range logLines(t, &logs, msg) {
			if l["err"] == "pipeline: open: ingest: vod: movies://a.mp4: no such file" {
				_, has := l["cause"]
				return !has
			}
		}
		return false
	}, waitFor, time.Millisecond)
}
