package dvr

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/media"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/mux/fmp4"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
)

// t0 is the wall at which the tests' first epoch is anchored: not a whole millisecond.
var t0 = time.UnixMicro(1_764_400_000_123_456)

// sec is one second in 90 kHz ticks.
const sec int64 = media.ClockRate

// fakeClock is a clock the test moves.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newClock(t time.Time) *fakeClock { return &fakeClock{t: t} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// trk is a track of a test epoch: its number and whether it is video.
type trk struct {
	n     int
	video bool
}

func vid(n int) trk { return trk{n, true} }
func aud(n int) trk { return trk{n, false} }

// initOf is the init a test epoch carries for a track: 600 bytes fixed by (epoch, track).
func initOf(epoch uint32, track int) []byte {
	return randBytes(rand.New(rand.NewPCG(uint64(epoch)+1, uint64(track)+100)), 600)
}

// epoch returns an epoch anchored at stream time anchor and wall, with the given tracks: video H.264 1280x720
// ("avc1.64001f"), audio AAC 48 kHz stereo ("mp4a.40.2"), each with its init.
func epoch(id uint32, anchor int64, wall time.Time, tracks ...trk) live.EpochInfo {
	ep := live.EpochInfo{Epoch: id, Anchor: media.Anchor{Epoch: id, Start: anchor, Wall: wall}, Wall: wall}
	for _, tr := range tracks {
		et := live.EpochTrack{Track: tr.n, Init: initOf(id, tr.n)}
		if tr.video {
			et.Config = &media.TrackConfig{Codec: media.CodecH264, Width: 1280, Height: 720}
			et.Codec = "avc1.64001f"
		} else {
			et.Config = &media.TrackConfig{Codec: media.CodecAAC, SampleRate: 48000, Channels: 2}
			et.Codec = "mp4a.40.2"
		}
		ep.Tracks = append(ep.Tracks, et)
	}
	return ep
}

// seg builds segment seq of ep from stream time start, dur ticks long, with a part of random bytes for each given
// track (all of ep's when none is given), each part's n the segment's seq.
func seg(seq uint64, ep live.EpochInfo, start, dur int64, tracks ...int) live.SegmentInfo {
	if len(tracks) == 0 {
		for _, t := range ep.Tracks {
			tracks = append(tracks, t.Track)
		}
	}
	rng := rand.New(rand.NewPCG(seq+1, uint64(start)))
	s := live.SegmentInfo{Seq: seq, Epoch: ep.Epoch, Start: start, Duration: dur, End: start + dur}
	for _, tr := range tracks {
		et, _ := ep.Track(tr)
		scale := int64(90000)
		if et.Config != nil {
			scale = int64(fmp4.Timescale(et.Config))
		}
		s.Parts = append(s.Parts, live.CMAFPart{
			Track: tr, N: seq,
			Timing: fmp4.Timing{
				BaseTime: uint64(start * scale / sec), Earliest: uint64(start * scale / sec),
				Duration: uint64(dur * scale / sec),
			},
			Data: randBytes(rng, 200+rng.IntN(600)),
		})
	}
	return s
}

// src is a test source: an epoch and the stream time of its next segment.
type src struct {
	ep  live.EpochInfo
	pts int64
	seq uint64
}

func newSrc(ep live.EpochInfo) *src { return &src{ep: ep, pts: ep.Anchor.Start} }

// next returns the source's next segment, dur ticks long, and moves past it.
func (s *src) next(dur int64, tracks ...int) live.SegmentInfo {
	g := seg(s.seq, s.ep, s.pts, dur, tracks...)
	s.seq++
	s.pts += dur
	return g
}

// end is the wall end of the source's last segment.
func (s *src) end() time.Time { return s.ep.WallAt(s.pts) }

// feed sends n segments of dur ticks from s into f, the clock at each one's wall end (on time), each after the
// writer handled the one before (as a real source paces them).
func feed(clk *fakeClock, f *Feed, s *src, n int, dur int64) {
	for range n {
		g := s.next(dur)
		clk.Set(s.end())
		f.Segment(g, s.ep)
		settle(f.rec)
	}
}

// settle waits until the writer is idle, for at most 10 s.
func settle(rec *recording) {
	for deadline := time.Now().Add(10 * time.Second); !rec.idle(); {
		if time.Now().After(deadline) {
			panic("the writer did not go idle")
		}
		time.Sleep(20 * time.Microsecond)
	}
}

// testEnv returns an environment on the real file system with a fake clock at t0.
func testEnv(t testing.TB) (recEnv, *fakeClock) {
	t.Helper()
	clk := newClock(t0)
	return recEnv{fs: osFiles, now: clk.Now, log: slog.New(slog.DiscardHandler)}, clk
}

// open returns a recording on dir, open, and closes it at the end of the test.
func open(t testing.TB, dir string, env recEnv) *recording {
	t.Helper()
	rec := newRecording("cam", dir, env)
	t.Cleanup(func() { closeRec(t, rec) })
	select {
	case <-rec.ready():
	case <-time.After(10 * time.Second):
		t.Fatal("the recording did not open")
	}
	return rec
}

func closeRec(t testing.TB, rec *recording) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	require.NoError(t, rec.close(ctx))
}

// drain waits, with a deadline, until the queue is empty and the writer idle.
func drain(t testing.TB, rec *recording) {
	t.Helper()
	require.Eventually(t, rec.idle, 10*time.Second, time.Millisecond, "the writer did not go idle")
}

// tickNow ticks and waits for the writer.
func tickNow(t testing.TB, rec *recording) {
	t.Helper()
	rec.tick()
	drain(t, rec)
}

// readPath reads a span of a file.
func readPath(t testing.TB, path string, sp span) []byte {
	t.Helper()
	f, err := os.Open(path)
	require.NoError(t, err)
	defer f.Close()
	b := make([]byte, sp.Len)
	_, err = f.ReadAt(b, sp.Off)
	require.NoError(t, err)
	return b
}

// idxRecords returns the records of a chunk's .idx.
func idxRecords(t testing.TB, dir string, id uint64) []record {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, chunkName(id, "idx")))
	require.NoError(t, err)
	rr := newRecReader(strings.NewReader(string(b)), int64(len(b)))
	var out []record
	for {
		r, err := rr.next()
		if err != nil {
			return out
		}
		out = append(out, r)
	}
}

// chunkIDs lists the chunks on disk by extension.
func chunkIDs(t testing.TB, dir, ext string) []uint64 {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	var out []uint64
	for _, e := range entries {
		if id, x, ok := parseChunkName(e.Name()); ok && x == ext {
			out = append(out, id)
		}
	}
	return out
}

// sweepDelete removes a chunk's files as Task 8's sweep does: .idx, .dat, .sum.
func sweepDelete(t testing.TB, dir string, id uint64) {
	t.Helper()
	for _, ext := range []string{"idx", "dat", "sum"} {
		require.NoError(t, removeIfExists(osFiles, filepath.Join(dir, chunkName(id, ext))))
	}
}

// failingFiles is the real file system with chosen calls failing with ENOSPC: fail is asked with the operation
// ("open", "create", "write", "rename", "remove", "mkdir", "readdir", "syncdir", "sync", "truncate"), the file's
// name and how many calls of that operation came before (from 0). The error carries the path, as the os package's
// do.
type failingFiles struct {
	mu    sync.Mutex
	calls map[string]int
	fail  func(op, name string, n int) bool
}

func newFailing(fail func(op, name string, n int) bool) *failingFiles {
	return &failingFiles{calls: map[string]int{}, fail: fail}
}

func (f *failingFiles) set(fail func(op, name string, n int) bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = fail
}

func (f *failingFiles) check(op, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := f.calls[op]
	f.calls[op]++
	if f.fail != nil && f.fail(op, name, n) {
		return &fs.PathError{Op: op, Path: name, Err: syscall.ENOSPC}
	}
	return nil
}

func (f *failingFiles) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	op := "open"
	if flag&os.O_CREATE != 0 {
		op = "create"
	}
	if err := f.check(op, name); err != nil {
		return nil, err
	}
	fl, err := osFiles.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &failingFile{file: fl, fs: f, name: name}, nil
}

func (f *failingFiles) Rename(old, new string) error {
	if err := f.check("rename", new); err != nil {
		return &os.LinkError{Op: "rename", Old: old, New: new, Err: syscall.ENOSPC}
	}
	return osFiles.Rename(old, new)
}

func (f *failingFiles) Remove(name string) error {
	if err := f.check("remove", name); err != nil {
		return err
	}
	return osFiles.Remove(name)
}

func (f *failingFiles) MkdirAll(dir string, perm os.FileMode) error {
	if err := f.check("mkdir", dir); err != nil {
		return err
	}
	return osFiles.MkdirAll(dir, perm)
}

func (f *failingFiles) ReadDir(dir string) ([]os.DirEntry, error) {
	if err := f.check("readdir", dir); err != nil {
		return nil, err
	}
	return osFiles.ReadDir(dir)
}

func (f *failingFiles) SyncDir(dir string) error {
	if err := f.check("syncdir", dir); err != nil {
		return err
	}
	return osFiles.SyncDir(dir)
}

type failingFile struct {
	file
	fs   *failingFiles
	name string
}

func (f *failingFile) Write(b []byte) (int, error) {
	if err := f.fs.check("write", f.name); err != nil {
		return 0, err
	}
	return f.file.Write(b)
}

func (f *failingFile) Sync() error {
	if err := f.fs.check("sync", f.name); err != nil {
		return err
	}
	return f.file.Sync()
}

func (f *failingFile) Truncate(size int64) error {
	if err := f.fs.check("truncate", f.name); err != nil {
		return err
	}
	return f.file.Truncate(size)
}

// spyFiles is the real file system recording every path opened and every truncate. When gate is set, every call
// waits for it to be closed before it is recorded and done.
type spyFiles struct {
	mu        sync.Mutex
	gate      chan struct{}
	opened    []string
	truncates map[string]int
}

func newSpy(gate chan struct{}) *spyFiles {
	return &spyFiles{gate: gate, truncates: map[string]int{}}
}

func (s *spyFiles) wait() {
	if s.gate != nil {
		<-s.gate
	}
}

func (s *spyFiles) paths() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.opened...)
}

// opens counts the opens of files with that base name.
func (s *spyFiles) opens(base string) int {
	n := 0
	for _, p := range s.paths() {
		if filepath.Base(p) == base {
			n++
		}
	}
	return n
}

func (s *spyFiles) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	s.wait()
	s.mu.Lock()
	s.opened = append(s.opened, name)
	s.mu.Unlock()
	fl, err := osFiles.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &spyFile{file: fl, s: s, name: name}, nil
}

func (s *spyFiles) Rename(old, new string) error { s.wait(); return osFiles.Rename(old, new) }
func (s *spyFiles) Remove(name string) error     { s.wait(); return osFiles.Remove(name) }
func (s *spyFiles) MkdirAll(dir string, perm os.FileMode) error {
	s.wait()
	return osFiles.MkdirAll(dir, perm)
}

func (s *spyFiles) ReadDir(dir string) ([]os.DirEntry, error) {
	s.wait()
	s.mu.Lock()
	s.opened = append(s.opened, dir)
	s.mu.Unlock()
	return osFiles.ReadDir(dir)
}
func (s *spyFiles) SyncDir(dir string) error { s.wait(); return osFiles.SyncDir(dir) }

type spyFile struct {
	file
	s    *spyFiles
	name string
}

func (f *spyFile) Truncate(size int64) error {
	f.s.mu.Lock()
	f.s.truncates[filepath.Base(f.name)]++
	f.s.mu.Unlock()
	return f.file.Truncate(size)
}

// blockingFiles is the real file system whose calls wait while blocked is set: every call, or with writesOnly the
// writes to a chunk only.
type blockingFiles struct {
	mu         sync.Mutex
	release    chan struct{}
	writesOnly bool
}

func newBlocking(writesOnly bool) *blockingFiles {
	return &blockingFiles{release: make(chan struct{}), writesOnly: writesOnly}
}

func (b *blockingFiles) wait() {
	b.mu.Lock()
	ch := b.release
	b.mu.Unlock()
	<-ch
}

func (b *blockingFiles) unblock() {
	b.mu.Lock()
	defer b.mu.Unlock()
	select {
	case <-b.release:
	default:
		close(b.release)
	}
}

func (b *blockingFiles) call() {
	if !b.writesOnly {
		b.wait()
	}
}

func (b *blockingFiles) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	b.call()
	fl, err := osFiles.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &blockingFile{file: fl, b: b, chunk: strings.HasSuffix(name, ".dat") || strings.HasSuffix(name, ".idx")}, nil
}

func (b *blockingFiles) Rename(old, new string) error { b.call(); return osFiles.Rename(old, new) }
func (b *blockingFiles) Remove(name string) error     { b.call(); return osFiles.Remove(name) }
func (b *blockingFiles) MkdirAll(dir string, perm os.FileMode) error {
	b.call()
	return osFiles.MkdirAll(dir, perm)
}

func (b *blockingFiles) ReadDir(dir string) ([]os.DirEntry, error) {
	b.call()
	return osFiles.ReadDir(dir)
}
func (b *blockingFiles) SyncDir(dir string) error { b.call(); return osFiles.SyncDir(dir) }

type blockingFile struct {
	file
	b     *blockingFiles
	chunk bool
}

func (f *blockingFile) Write(p []byte) (int, error) {
	if f.chunk || !f.b.writesOnly {
		f.b.wait()
	}
	return f.file.Write(p)
}

// killFS is the real file system until kill: then every call fails and nothing more reaches the disk, so a close
// leaves the files as a SIGKILL would.
type killFS struct {
	fileOps
	mu     sync.Mutex
	killed bool
}

var errKilled = errors.New("killed")

func (k *killFS) dead() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.killed
}

func (k *killFS) kill() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.killed = true
}

func (k *killFS) OpenFile(name string, flag int, perm os.FileMode) (file, error) {
	if k.dead() {
		return nil, errKilled
	}
	fl, err := k.fileOps.OpenFile(name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &killFile{file: fl, k: k}, nil
}

func (k *killFS) Rename(old, new string) error {
	if k.dead() {
		return errKilled
	}
	return k.fileOps.Rename(old, new)
}

func (k *killFS) Remove(name string) error {
	if k.dead() {
		return errKilled
	}
	return k.fileOps.Remove(name)
}

func (k *killFS) MkdirAll(dir string, perm os.FileMode) error {
	if k.dead() {
		return errKilled
	}
	return k.fileOps.MkdirAll(dir, perm)
}

type killFile struct {
	file
	k *killFS
}

func (f *killFile) Write(b []byte) (int, error) {
	if f.k.dead() {
		return 0, errKilled
	}
	return f.file.Write(b)
}

func (f *killFile) Sync() error {
	if f.k.dead() {
		return errKilled
	}
	return f.file.Sync()
}

func (f *killFile) Truncate(size int64) error {
	if f.k.dead() {
		return errKilled
	}
	return f.file.Truncate(size)
}

// abandon kills rec's files and closes it: the directory is left as a SIGKILL leaves it.
func abandon(t testing.TB, rec *recording, k *killFS) {
	t.Helper()
	k.kill()
	closeRec(t, rec)
}
