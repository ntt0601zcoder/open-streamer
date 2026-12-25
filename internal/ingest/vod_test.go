package ingest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/mpegts"
)

// mounts returns the mounts of name to dir.
func mounts(t *testing.T, name, dir string) vod.Mounts {
	t.Helper()
	m, errs := vod.New([]vod.Mount{{Name: name, Path: dir}})
	require.Empty(t, errs)
	return m
}

// fixtureMounts returns Env.VOD with the mount "fixtures" on testdata/fixtures.
func fixtureMounts(t *testing.T) func() vod.Mounts {
	t.Helper()
	dir, err := filepath.Abs(fixturePath(""))
	require.NoError(t, err)
	m := mounts(t, "fixtures", dir)
	return func() vod.Mounts { return m }
}

// copyFixture copies the fixture name to path.
func copyFixture(t *testing.T, name, path string) {
	t.Helper()
	b, err := os.ReadFile(fixturePath(name))
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(path, b, 0o600))
}

// replaceWith renames a copy of the fixture name over path, as a hand replacement does.
func replaceWith(t *testing.T, name, path string) {
	t.Helper()
	tmp := path + ".new"
	copyFixture(t, name, tmp)
	require.NoError(t, os.Rename(tmp, path))
}

// readPass reads r's frames up to the ErrLoop that ends the pass; any other error, another ErrDiscontinuity
// included, fails the test.
func readPass(t *testing.T, r Reader) []Frame {
	t.Helper()
	var out []Frame
	for {
		f, err := r.Read()
		if errors.Is(err, ErrDiscontinuity) {
			require.ErrorIs(t, err, ErrLoop, "a pass ends with a loop")
			return out
		}
		require.NoError(t, err)
		out = append(out, f)
	}
}

func TestParseVOD(t *testing.T) {
	for _, u := range []string{"movies://clips/a.mp4", "movies://a.mp4", "movies://Phim Hay/tập 1.mov", "m://x.ts", "m://A.TS"} {
		spec, err := Parse(u)
		require.NoError(t, err, u)
		assert.Equal(t, Spec{Pace: true}, spec, u)
	}
	p, err := parse("movies://Phim Hay/tập 1.mov")
	require.NoError(t, err)
	assert.Equal(t, "movies", p.vod)
	assert.Equal(t, "Phim Hay/tập 1.mov", p.path, "taken literally")
	assert.Equal(t, vod.ContainerMP4, p.box)
	assert.Nil(t, p.u, "url.Parse never runs")

	for _, row := range []struct{ url, want string }{
		{"movies://", "ingest: parse movies://: the path is empty"},
		{"movies:///a.mp4", "ingest: parse movies:///a.mp4: the path starts with /: write it from the mount's root"},
		{"movies://a.mp4?loop=1", "ingest: parse movies://a.mp4?loop=1: a VOD input has no options: it always loops"},
		{"movies://a.mkv", "ingest: parse movies://a.mkv: the file type must be .mp4, .m4v, .mov or .ts"},
		{"movies://../x.ts", "ingest: parse movies://../x.ts: a segment starts with ."},
		{"movies://a/./b.ts", "ingest: parse movies://a/./b.ts: a segment starts with ."},
		{"movies://a//b.ts", "ingest: parse movies://a//b.ts: the path has an empty segment"},
		{"movies://cl%2F../a.ts", `ingest: parse <invalid url>: the path holds "%"`}, // redact cannot read it
		{"Movies://a.mp4", "ingest: parse Movies://a.mp4: a VOD input names its mount in lower case: write movies://"},
		{"MOVIES://a.mp4", "ingest: parse MOVIES://a.mp4: a VOD input names its mount in lower case: write movies://"},
		// As at HEAD, text for text.
		{"mo_vies://a.ts", "ingest: parse: invalid url <invalid url>"},
		{"ftp://x/y", `ingest: parse ftp://x/y: unsupported scheme "ftp"`},
		{"FTP://x/y", `ingest: parse FTP://x/y: unsupported scheme "ftp"`},
		{"udp+insecure://:5000", `ingest: parse udp+insecure://:5000: unsupported scheme "udp+insecure"`},
	} {
		_, err := Parse(row.url)
		require.Error(t, err, row.url)
		assert.Equal(t, row.want, err.Error(), row.url)
	}

	// The password stays hidden, and the reason is the "@" one.
	_, err = Parse("gopher://u:pw@h/x")
	require.Error(t, err)
	assert.Contains(t, err.Error(), `: the path holds "@"`)
	assert.NotContains(t, err.Error(), "pw")
	var pe *vod.PathError
	assert.ErrorAs(t, err, &pe, "the path error stays in the chain")
}

func TestVODOptions(t *testing.T) {
	_, err := ParseInput(Input{URL: "m://a.ts", Program: 2, PIDs: []int{0x100}})
	require.NoError(t, err)
	_, err = ParseInput(Input{URL: "m://a.ts", Timeout: 30 * time.Second})
	require.NoError(t, err)
	_, err = ParseInput(Input{URL: "m://a.mp4", Timeout: 30 * time.Second})
	require.NoError(t, err)
	for _, in := range []Input{{URL: "m://a.mp4", Program: 2}, {URL: "m://a.mov", PIDs: []int{0x100}}} {
		_, err = ParseInput(in)
		require.Error(t, err, in)
		assert.Contains(t, err.Error(), "program and pids are for MPEG-TS inputs", in)
	}
	_, err = ParseInput(Input{URL: "m://a.ts", Headers: NewHeaders(map[string]string{"X-A": "b"})})
	require.Error(t, err)
	assert.Contains(t, err.Error(), "headers are for http and https inputs")
}

func TestCheckMounts(t *testing.T) {
	err := CheckMounts(Input{URL: "films://a.mp4"}, vod.Mounts{})
	var nm *vod.NoMountError
	require.ErrorAs(t, err, &nm)
	assert.Equal(t, `ingest: vod: films://a.mp4: no VOD mount is named "films"; `+
		"no VOD mount is configured (add one under vod: in the config)", err.Error())

	dir := t.TempDir()
	m, errs := vod.New([]vod.Mount{{Name: "movies", Path: dir}, {Name: "clips", Path: dir}})
	require.Empty(t, errs)
	err = CheckMounts(Input{URL: "films://a.mp4"}, m)
	require.ErrorAs(t, err, &nm)
	assert.Equal(t, `ingest: vod: films://a.mp4: no VOD mount is named "films"; the VOD mounts are: clips, movies`,
		err.Error())

	assert.NoError(t, CheckMounts(Input{URL: "movies://Phim Hay/tập 1.mp4"}, m))
	assert.NoError(t, CheckMounts(Input{URL: "udp://:5000"}, m))
	assert.NoError(t, CheckMounts(Input{URL: "movies://"}, m), "a URL that does not parse is Check's other error")
}

func TestVODRef(t *testing.T) {
	mount, rel, ok := VODRef("movies://clips/a.mp4")
	assert.True(t, ok)
	assert.Equal(t, "movies", mount)
	assert.Equal(t, "clips/a.mp4", rel)
	for _, u := range []string{"udp://:5000", "movies://", "/a.ts", "file:///a.ts", "Movies://a.mp4"} {
		_, _, ok := VODRef(u)
		assert.False(t, ok, u)
	}
}

func TestVODLoop(t *testing.T) {
	now := time.Unix(1000, 0)
	env := Env{VOD: fixtureMounts(t), Now: func() time.Time { return now }}
	for _, name := range []string{"h264_aac.ts", "h264_aac.mp4"} {
		t.Run(name, func(t *testing.T) {
			r, err := Open(context.Background(), "fixtures://"+name, env)
			require.NoError(t, err)
			defer func() { require.NoError(t, r.Close()) }()
			assert.Equal(t, Spec{Pace: true}, r.Spec())
			assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, r.Kinds())
			// A file whose DTS advances never waits on the floor.
			var waits atomic.Int32
			lr, ok := r.(*loopReader)
			require.True(t, ok)
			wait := lr.floor.wait
			lr.floor.wait = func(q <-chan struct{}, d time.Duration) bool { waits.Add(1); return wait(q, d) }

			var passes [3][]Frame
			for i := range passes {
				passes[i] = readPass(t, r)
			}
			assert.EqualValues(t, 3, r.Stats()["passes"])
			assert.Zero(t, waits.Load())

			want := wantFrames(t, name)
			for i, frames := range passes {
				require.Len(t, frames, want, "pass %d: one ErrDiscontinuity, at the end", i+1)
			}
			for _, f := range passes[0] {
				require.Equal(t, now, f.Arrival)
			}
			// Per track, the Config pointer of pass 3 is pass 1's.
			cfg := map[int]*media.TrackConfig{}
			for _, f := range passes[0] {
				cfg[f.Track] = f.Config
			}
			require.Len(t, cfg, 2)
			for _, f := range passes[2] {
				require.Same(t, cfg[f.Track], f.Config, "track %d", f.Track)
			}
			for i := range passes[0] {
				a, b := passes[0][i], passes[1][i]
				require.Equal(t, a.Data, b.Data, "frame %d", i)
				require.Equal(t, a.DTS-passes[0][0].DTS, b.DTS-passes[1][0].DTS, "frame %d", i)
				require.Equal(t, a.Track, b.Track, "frame %d", i)
			}
		})
	}
}

// wantFrames returns the frames of one read of the fixture name.
func wantFrames(t *testing.T, name string) int {
	t.Helper()
	if filepath.Ext(name) == ".ts" {
		return len(demuxFrames(t, name))
	}
	f, err := os.Open(fixturePath(name))
	require.NoError(t, err)
	defer f.Close()
	fi, err := f.Stat()
	require.NoError(t, err)
	file, err := fmp4.OpenFile(f, fi.Size(), fmp4.FileOptions{})
	require.NoError(t, err)
	n := 0
	for {
		_, err := file.Next()
		if errors.Is(err, io.EOF) {
			return n
		}
		require.NoError(t, err)
		n++
	}
}

func TestVODFileChanges(t *testing.T) {
	dir := t.TempDir()
	a := filepath.Join(dir, "a.ts")
	copyFixture(t, "h264_aac.ts", a)
	other := t.TempDir()
	copyFixture(t, "h264_aac.mp4", filepath.Join(other, "a.mp4"))
	copyFixture(t, "h264_aac.ts", filepath.Join(other, "a.ts"))

	var mu sync.Mutex
	cur := mounts(t, "m", dir)
	env := Env{VOD: func() vod.Mounts {
		mu.Lock()
		defer mu.Unlock()
		return cur
	}}
	r, err := Open(context.Background(), "m://a.ts", env)
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Close()) }()

	// Removed after the first frame: the pass reads to its end, the next open fails.
	_, err = r.Read()
	require.NoError(t, err)
	require.NoError(t, os.Remove(a))
	frames := readPass(t, r)
	assert.Len(t, frames, len(demuxFrames(t, "h264_aac.ts"))-1)
	_, err = r.Read()
	require.Error(t, err)
	assert.Equal(t, "ingest: vod: m://a.ts: no such file", err.Error())
	assert.ErrorIs(t, err, fs.ErrNotExist)
	assert.NotContains(t, err.Error(), dir)

	// Back, at another resolution: the next pass's video is 640 wide.
	replaceWith(t, "h264_aac_640.ts", a)
	frames = readPass(t, r)
	require.NotEmpty(t, frames)
	widths := map[int]bool{}
	for _, f := range frames {
		if f.Track == 0 {
			widths[f.Config.Width] = true
		}
	}
	assert.Equal(t, map[int]bool{640: true}, widths)

	// Without audio: the next pass's kinds are [video], and it yields no audio frame.
	replaceWith(t, "h264_640.ts", a)
	frames = readPass(t, r)
	require.NotEmpty(t, frames)
	assert.Equal(t, []media.Kind{media.KindVideo}, r.Kinds())
	for _, f := range frames {
		require.Equal(t, media.KindVideo, f.Config.Codec.Kind(), "frame of track %d", f.Track)
	}

	// The mount's path edited: the next pass reads the other directory's a.ts.
	mu.Lock()
	cur = mounts(t, "m", other)
	mu.Unlock()
	frames = readPass(t, r)
	assert.Len(t, frames, len(demuxFrames(t, "h264_aac.ts")))
	assert.Equal(t, []media.Kind{media.KindVideo, media.KindAudio}, r.Kinds())

	// The mount gone from the set: the next open names the mounts there are.
	mu.Lock()
	cur = mounts(t, "n", other)
	mu.Unlock()
	_, err = r.Read()
	require.Error(t, err)
	assert.Equal(t, `ingest: vod: m://a.ts: no VOD mount is named "m"; the VOD mounts are: n`, err.Error())

	// The directory of the mount gone.
	mu.Lock()
	cur = mounts(t, "m", filepath.Join(dir, "gone"))
	mu.Unlock()
	_, err = r.Read()
	require.Error(t, err)
	assert.Equal(t, "ingest: vod: m://a.ts: the directory of the mount cannot be opened", err.Error())
	assert.ErrorIs(t, err, vod.ErrUnavailable)
}

func TestVODNoMount(t *testing.T) {
	_, err := Open(context.Background(), "m://a.ts", Env{})
	require.Error(t, err)
	assert.Equal(t, `ingest: vod: m://a.ts: no VOD mount is named "m"; `+
		"no VOD mount is configured (add one under vod: in the config)", err.Error())
	var nm *vod.NoMountError
	assert.ErrorAs(t, err, &nm)
}

func TestVODEmptyPass(t *testing.T) {
	// A PAT and a PMT, no PES.
	var buf bytes.Buffer
	w := mpegts.NewWriter(&buf)
	require.NoError(t, w.SetProgram(mpegts.PMT{PCRPID: 0x100, Streams: []mpegts.Stream{{PID: 0x100, Type: 0x1B}}}))
	require.NoError(t, w.WriteTables())
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "a.ts"), buf.Bytes(), 0o600))
	m := mounts(t, "m", dir)

	r, err := Open(context.Background(), "m://a.ts", Env{VOD: func() vod.Mounts { return m }})
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Close()) }()
	done := make(chan error, 1)
	go func() {
		_, err := r.Read()
		done <- err
	}()
	select {
	case err := <-done:
		require.Error(t, err)
		assert.Equal(t, "ingest: vod: loop m://a.ts: pass produced no frame", err.Error())
	case <-time.After(2 * time.Second):
		t.Fatal("Read spun on an empty looping file")
	}
}

func TestVODOpenErrors(t *testing.T) {
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bad.mp4"), []byte("not an mp4 file at all"), 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "bad.ts"), []byte("not a ts file"), 0o600))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "d.ts"), 0o700))
	m := mounts(t, "m", dir)
	env := Env{VOD: func() vod.Mounts { return m }}
	for _, row := range []struct{ url, want string }{
		{"m://missing.mp4", "ingest: vod: m://missing.mp4: no such file"},
		{"m://d.ts", "ingest: vod: m://d.ts: not a regular file"},
		{"m://bad.mp4", "ingest: vod: m://bad.mp4: ingest: mp4: fmp4: file: "},
		{"m://bad.ts", "ingest: vod: m://bad.ts: ingest: ts reader: "},
	} {
		_, err := Open(context.Background(), row.url, env)
		require.Error(t, err, row.url)
		assert.Contains(t, err.Error(), row.want, row.url)
		assert.NotContains(t, err.Error(), dir, row.url)
	}
}

// TestOpenReason pins the texts of the errors vod.Mounts.Open can give, each kept in the chain.
func TestOpenReason(t *testing.T) {
	ioErr := func() error {
		// A real ErrIO is an unexported type of vod; one wrapped by errors.Join matches it as well.
		return errors.Join(vod.ErrIO)
	}()
	for _, row := range []struct {
		err    error
		want   string
		target error
	}{
		{ioErr, "the file system failed", vod.ErrIO},
		{fs.ErrPermission, "permission denied", fs.ErrPermission},
		{vod.ErrNotRegular, "not a regular file", vod.ErrNotRegular},
		{vod.ErrUnavailable, "the directory of the mount cannot be opened", vod.ErrUnavailable},
		{fs.ErrNotExist, "no such file", fs.ErrNotExist},
		{errors.New("vod: something else"), "the file cannot be opened", nil},
	} {
		got := openReason(row.err)
		assert.Equal(t, row.want, got.Error())
		if row.target != nil {
			assert.ErrorIs(t, got, row.target)
		}
	}
	nm := &vod.NoMountError{Name: "m"}
	assert.Same(t, error(nm), openReason(nm))
}

// fakePass yields n frames, all at one DTS, as a file with zero stts deltas does.
// fakePass is a pass of n frames at one DTS, after idle runs of steps
// without a frame (errIdle).
type fakePass struct{ n, idle int }

func (p *fakePass) Read() (Frame, error) {
	if p.idle > 0 {
		p.idle--
		return Frame{}, errIdle
	}
	if p.n == 0 {
		return Frame{}, io.EOF
	}
	p.n--
	return Frame{Frame: media.Frame{DTS: 9000, PTS: 9000, Data: [][]byte{{1}}}}, nil
}

func (p *fakePass) Kinds() []media.Kind      { return []media.Kind{media.KindVideo} }
func (p *fakePass) Stats() map[string]uint64 { return map[string]uint64{} }
func (p *fakePass) Close() error             { return nil }

// fakeWall is a clock that only waits move.
type fakeWall struct {
	mu     sync.Mutex
	t      time.Time
	waited time.Duration
}

func (w *fakeWall) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.t
}

func (w *fakeWall) wait(quit <-chan struct{}, d time.Duration) bool {
	select {
	case <-quit:
		return false
	default:
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.t = w.t.Add(d)
	w.waited += d
	return true
}

// TestVODEqualDTS pins the floor under a file whose DTS does not advance: the pipeline paces by DTS, so without it
// the passes would be read and looped as fast as the disk serves them.
func TestVODEqualDTS(t *testing.T) {
	const n = 500
	wall := &fakeWall{t: time.Unix(5000, 0)}
	r := &loopReader{what: "vod", id: "m://a.mp4", loop: true, done: map[string]uint64{}, floor: newPassFloor()}
	r.floor.wall, r.floor.wait = wall.now, wall.wait
	r.open = func(context.Context) (pass, error) { return &fakePass{n: n}, nil }
	require.NoError(t, r.openPass(context.Background()))

	frames := readPass(t, r)
	require.Len(t, frames, n)
	// Frame n waits until n ms less the burst; the pass ends there too, n ms being over passMinWall.
	assert.Equal(t, time.Duration(n)*passFrameSpacing-passBurst, wall.waited)

	// One frame a pass: at most 10 passes a second.
	r.open = func(context.Context) (pass, error) { return &fakePass{n: 1}, nil }
	before := wall.now()
	for range 10 {
		require.Len(t, readPass(t, r), 1)
	}
	assert.Equal(t, 10*passMinWall, wall.now().Sub(before))
	assert.EqualValues(t, 11, r.Stats()["passes"])

	// Close ends a wait.
	r.open = func(context.Context) (pass, error) { return &fakePass{n: n}, nil }
	blocked := make(chan struct{})
	var once sync.Once
	r.floor.wait = func(quit <-chan struct{}, _ time.Duration) bool {
		once.Do(func() { close(blocked) })
		<-quit
		return false
	}
	done := make(chan error, 1)
	go func() {
		for {
			if _, err := r.Read(); err != nil {
				done <- err
				return
			}
		}
	}()
	select {
	case <-blocked:
	case err := <-done:
		t.Fatalf("Read ended before waiting: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("Read never waited")
	}
	require.NoError(t, r.Close())
	select {
	case err := <-done:
		assert.ErrorIs(t, err, errClosed)
		assert.EqualError(t, err, "ingest: vod: closed", "a VOD reader's prefix")
	case <-time.After(time.Second):
		t.Fatal("Read did not stop after Close")
	}
}

// TestVODFloorWork pins the floor's other terms: a step of the file without
// a frame costs what a frame does, the bytes a pass read from its file cost
// at passByteRate, and the pass's clock starts before its file is opened.
func TestVODFloorWork(t *testing.T) {
	wall := &fakeWall{t: time.Unix(5000, 0)}
	r := &loopReader{what: "vod", id: "m://a.mp4", loop: true, done: map[string]uint64{}, floor: newPassFloor()}
	r.floor.wall, r.floor.wait = wall.now, wall.wait
	run := func(t *testing.T, frames int, open func(context.Context) (pass, error)) time.Duration {
		t.Helper()
		r.open = open
		wall.mu.Lock()
		before := wall.waited
		wall.mu.Unlock()
		require.Len(t, readPass(t, r), frames)
		wall.mu.Lock()
		defer wall.mu.Unlock()
		return wall.waited - before
	}

	// 10 runs of passIdleSteps steps without a frame, then one frame.
	got := run(t, 1, func(context.Context) (pass, error) { return &fakePass{n: 1, idle: 10}, nil })
	assert.Equal(t, time.Duration(10*passIdleSteps+1)*passFrameSpacing-passBurst, got)

	// One frame after 128 MiB read: one second more.
	got = run(t, 1, func(context.Context) (pass, error) {
		r.read = func() uint64 { return passByteRate }
		return &fakePass{n: 1}, nil
	})
	r.read = nil
	assert.Equal(t, time.Second+passFrameSpacing-passBurst, got)

	// An open that took 300 ms of the pass's 500 frames' bound.
	got = run(t, 500, func(context.Context) (pass, error) {
		wall.mu.Lock()
		wall.t = wall.t.Add(300 * time.Millisecond)
		wall.mu.Unlock()
		return &fakePass{n: 500}, nil
	})
	assert.Equal(t, 500*passFrameSpacing-passBurst-300*time.Millisecond, got)
}

// TestVODCloseEndsOpen pins that Close ends the open of a later pass (a .ts
// file without a PMT is scanned to its end), and that Read then returns
// the reader's closed error.
func TestVODCloseEndsOpen(t *testing.T) {
	r := &loopReader{what: "vod", id: "m://a.ts", loop: true, done: map[string]uint64{}}
	r.open = func(context.Context) (pass, error) { return &fakePass{n: 1}, nil }
	require.NoError(t, r.openPass(context.Background()))
	require.Len(t, readPass(t, r), 1)
	entered := make(chan struct{})
	r.open = func(ctx context.Context) (pass, error) {
		close(entered)
		<-ctx.Done()
		return nil, fmt.Errorf("scan: %w", ctx.Err())
	}
	done := make(chan error, 1)
	go func() {
		_, err := r.Read()
		done <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the next pass was not opened")
	}
	require.NoError(t, r.Close())
	select {
	case err := <-done:
		assert.EqualError(t, err, "ingest: vod: closed")
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not end the open")
	}
	// A reader closed before its next pass opens it with a done context.
	r = &loopReader{what: "file", id: "a.ts", loop: true, done: map[string]uint64{}}
	require.NoError(t, r.Close())
	assert.Error(t, r.passContext().Err())
	_, err := r.Read()
	assert.EqualError(t, err, "ingest: file: closed")
}

// TestVODReadError pins a pass's read error: the input's URL first, and no host path.
func TestVODReadError(t *testing.T) {
	b, err := os.ReadFile(fixturePath("h264_aac_faststart.mp4"))
	require.NoError(t, err)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "t.mp4"), b[:len(b)/2], 0o600))
	m := mounts(t, "m", dir)
	r, err := Open(context.Background(), "m://t.mp4", Env{VOD: func() vod.Mounts { return m }})
	require.NoError(t, err)
	defer func() { require.NoError(t, r.Close()) }()
	for {
		_, err = r.Read()
		if err != nil {
			break
		}
	}
	require.NotErrorIs(t, err, ErrDiscontinuity)
	assert.Contains(t, err.Error(), "ingest: vod: m://t.mp4: fmp4: file: ")
	assert.NotContains(t, err.Error(), dir)
}

func TestWaitOrQuit(t *testing.T) {
	assert.True(t, waitOrQuit(make(chan struct{}), time.Microsecond))
	quit := make(chan struct{})
	close(quit)
	assert.False(t, waitOrQuit(quit, time.Hour))
}
