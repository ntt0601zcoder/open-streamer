package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// vodMP4 is the body of a VOD file: 100 bytes that start with an ftyp box.
var vodMP4 = append([]byte("\x00\x00\x00\x18ftypisom"), bytes.Repeat([]byte{0xab}, 88)...)

// vodModified is every fake VOD file's modification time.
var vodModified = time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)

// vodArgs is one call of the fake VOD backend.
type vodArgs struct {
	Op, Mount, Path, Dir, IfMatch string
	NoneMatch                     bool
}

// fakeVOD is a VODBackend that keeps files in memory, records its calls
// (also in the fake backend's call list) and runs vod.CheckPath and
// vod.CheckDir as the library does.
type fakeVOD struct {
	mu       sync.Mutex
	be       *fakeBackend // the calls are recorded in its list too
	files    map[string][]byte
	mounts   []VODMount
	listing  VODListing
	err      error                                                    // what every method but VODMounts returns when set
	putHook  func(ctx context.Context, rel string)                    // runs in PutVODFile before the body is read, outside mu
	openHook func(rel string, rc io.ReadSeekCloser) io.ReadSeekCloser // wraps the file VODFile returns
	args     []vodArgs
	noTag    bool // the entries have no tag
}

func newFakeVOD() *fakeVOD { return &fakeVOD{files: map[string][]byte{}} }

// seed stores the file rel of the mount m.
func (f *fakeVOD) seed(rel string, b []byte) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.files["m/"+rel] = b
}

func (f *fakeVOD) record(a vodArgs) {
	f.args = append(f.args, a)
	if f.be != nil {
		f.be.mu.Lock()
		f.be.call(strings.TrimSpace(a.Op + " " + a.Mount + " " + a.Path))
		f.be.mu.Unlock()
	}
}

func (f *fakeVOD) argList() []vodArgs {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]vodArgs(nil), f.args...)
}

func (f *fakeVOD) has(mount, rel string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.files[mount+"/"+rel]
	return ok
}

func vodTag(b []byte) string {
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func vodEntryOf(mount, rel string, b []byte) VODEntry {
	return VODEntry{
		Name: path.Base(rel), Path: rel, Size: int64(len(b)), Modified: vodModified,
		ETag: vodTag(b), Input: mount + "://" + rel,
	}
}

func (f *fakeVOD) VODMounts() []VODMount {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(vodArgs{Op: "VODMounts"})
	return append([]VODMount(nil), f.mounts...)
}

func (f *fakeVOD) VODList(mount, dir string) (VODListing, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(vodArgs{Op: "VODList", Mount: mount, Dir: dir})
	if f.err != nil {
		return VODListing{}, f.err
	}
	if err := vod.CheckDir(dir); err != nil {
		return VODListing{}, err
	}
	ls := f.listing
	ls.Mount, ls.Dir = mount, dir
	ls.Entries = append([]VODEntry(nil), f.listing.Entries...)
	return ls, nil
}

type nopSeekCloser struct{ io.ReadSeeker }

func (nopSeekCloser) Close() error { return nil }

func (f *fakeVOD) VODFile(mount, rel string) (VODEntry, io.ReadSeekCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(vodArgs{Op: "VODFile", Mount: mount, Path: rel})
	if f.err != nil {
		return VODEntry{}, nil, f.err
	}
	if _, err := vod.CheckPath(rel); err != nil {
		return VODEntry{}, nil, err
	}
	b, ok := f.files[mount+"/"+rel]
	if !ok {
		return VODEntry{}, nil, fmt.Errorf("vod: open: %w", fs.ErrNotExist)
	}
	var rc io.ReadSeekCloser = nopSeekCloser{bytes.NewReader(b)}
	if f.openHook != nil {
		rc = f.openHook(rel, rc)
	}
	ent := vodEntryOf(mount, rel, b)
	if f.noTag {
		ent.ETag = ""
	}
	return ent, rc, nil
}

func (f *fakeVOD) PutVODFile(ctx context.Context, mount, rel string, body io.Reader, ifMatch string, ifNoneMatch bool) (VODEntry, bool, error) {
	f.mu.Lock()
	f.record(vodArgs{Op: "PutVODFile", Mount: mount, Path: rel, IfMatch: ifMatch, NoneMatch: ifNoneMatch})
	hook, fail := f.putHook, f.err
	f.mu.Unlock()
	if hook != nil {
		hook(ctx, rel)
	}
	if fail != nil {
		return VODEntry{}, false, fail
	}
	if _, err := vod.CheckPath(rel); err != nil {
		return VODEntry{}, false, err
	}
	b, err := io.ReadAll(body)
	if err != nil {
		return VODEntry{}, false, fmt.Errorf("%w: %w", vod.ErrBody, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	_, existed := f.files[mount+"/"+rel]
	f.files[mount+"/"+rel] = b
	ent := vodEntryOf(mount, rel, b)
	if f.noTag {
		ent.ETag = ""
	}
	return ent, !existed, nil
}

func (f *fakeVOD) DeleteVODFile(_ context.Context, mount, rel, ifMatch string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.record(vodArgs{Op: "DeleteVODFile", Mount: mount, Path: rel, IfMatch: ifMatch})
	if f.err != nil {
		return f.err
	}
	if _, err := vod.CheckPath(rel); err != nil {
		return err
	}
	if _, ok := f.files[mount+"/"+rel]; !ok {
		return fmt.Errorf("vod: delete: %w", fs.ErrNotExist)
	}
	delete(f.files, mount+"/"+rel)
	return nil
}

const vodFileA = "/api/v1/vod/m/files/a.mp4"

func TestVODRoles(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	gets := []string{"/api/v1/vod", "/api/v1/vod/m/files", vodFileA}
	for _, target := range gets {
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, target, viewer...).Code, target)
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, target, editor...).Code, target)
		rec := e.do(http.MethodGet, target)
		assert.Equal(t, http.StatusUnauthorized, rec.Code, target)
		assert.Equal(t, codeUnauthorized, errOf(t, rec).Code)
	}
	e.be.reset()
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		rec := e.do(method, vodFileA, with(viewer, octet(vodMP4))...)
		assert.Equal(t, http.StatusForbidden, rec.Code, method)
		assert.Equal(t, codeForbidden, errOf(t, rec).Code)
		assert.Equal(t, http.StatusUnauthorized, e.do(method, vodFileA, xrb, octet(vodMP4)).Code, method)
	}
	assert.Empty(t, e.be.callList(), "a refused request reaches no backend")
	assert.Equal(t, http.StatusOK, e.do(http.MethodPut, vodFileA, with(editor, octet(vodMP4))...).Code)
	assert.Equal(t, http.StatusNoContent, e.do(http.MethodDelete, vodFileA, editor...).Code)
}

func TestVODNoLibrary(t *testing.T) {
	e := newEnv(t)
	e.api.opt.VOD = nil
	for _, rt := range Routes() {
		if !strings.HasPrefix(rt.Path, pathVOD) {
			continue
		}
		target, opts := routeRequest(rt)
		rec := e.do(rt.Method, target, with(editor, opts...)...)
		require.Equal(t, http.StatusNotFound, rec.Code, "%s %s", rt.Method, target)
		doc := errOf(t, rec)
		assert.Equal(t, codeNotFound, doc.Code)
		assert.Equal(t, "no VOD library", doc.Message)
	}
	assert.Empty(t, e.vod.argList())
}

func TestVODMountName(t *testing.T) {
	e := newEnv(t)
	for _, target := range []string{"/api/v1/vod/RTMP/files", "/api/v1/vod/rtmp/files/a.mp4", "/api/v1/vod/a_b/files/a.mp4"} {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			if method != http.MethodGet && strings.HasSuffix(target, "/files") {
				continue
			}
			rec := e.do(method, target, with(editor, octet(vodMP4))...)
			require.Equal(t, http.StatusNotFound, rec.Code, "%s %s", method, target)
			assert.Equal(t, "no such VOD mount", errOf(t, rec).Message)
		}
	}
	assert.Empty(t, e.vod.argList(), "the backend is not asked")
}

func TestVODList(t *testing.T) {
	e := newEnv(t)

	// The mounts, sorted, with used_by as [].
	e.vod.mounts = []VODMount{{Name: "tv", Available: false}, {Name: "movies", Available: true, UsedBy: []string{"cam"}}}
	rec := e.do(http.MethodGet, "/api/v1/vod", viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	var mounts struct {
		Mounts []VODMount `json:"mounts"`
	}
	decodeStrict(t, rec.Body.Bytes(), &mounts)
	assert.Equal(t, []VODMount{
		{Name: "movies", Available: true, UsedBy: []string{"cam"}},
		{Name: "tv", Available: false, UsedBy: []string{}},
	}, mounts.Mounts)
	e.vod.mounts = nil
	rec = e.do(http.MethodGet, "/api/v1/vod", viewer...)
	assert.JSONEq(t, `{"mounts":[]}`, rec.Body.String())

	// An empty directory lists as [].
	rec = e.do(http.MethodGet, "/api/v1/vod/m/files", viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.JSONEq(t, `{"mount":"m","dir":"","entries":[],"truncated":false}`, rec.Body.String())

	// ?dir is passed through; directories first, then files, by name.
	file := vodEntryOf("m", "clips/2024/b.mp4", vodMP4)
	e.vod.listing = VODListing{Truncated: true, Entries: []VODEntry{
		file,
		{Name: "z", Path: "clips/2024/z", Dir: true, Modified: vodModified},
		{Name: "a.ts", Path: "clips/2024/a.ts", Size: 1, Modified: vodModified, ETag: `"t"`, Input: "m://clips/2024/a.ts", UsedBy: []string{"x"}},
		{Name: "c", Path: "clips/2024/c", Dir: true, Modified: vodModified},
	}}
	e.vod.args = nil
	rec = e.do(http.MethodGet, "/api/v1/vod/m/files?dir=clips/2024", viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, []vodArgs{{Op: "VODList", Mount: "m", Dir: "clips/2024"}}, e.vod.argList())
	var ls VODListing
	decodeStrict(t, rec.Body.Bytes(), &ls)
	assert.Equal(t, "m", ls.Mount)
	assert.Equal(t, "clips/2024", ls.Dir)
	assert.True(t, ls.Truncated)
	names := make([]string, 0, len(ls.Entries))
	for _, en := range ls.Entries {
		names = append(names, en.Name)
		assert.NotNil(t, en.UsedBy, en.Name)
	}
	assert.Equal(t, []string{"c", "z", "a.ts", "b.mp4"}, names)
	assert.Equal(t, "m://clips/2024/b.mp4", ls.Entries[3].Input)
	assert.Equal(t, []string{"x"}, ls.Entries[2].UsedBy)
	assert.Contains(t, rec.Body.String(), `"name":"c","path":"clips/2024/c","dir":true,"size":0,`)
	assert.Contains(t, rec.Body.String(), `"etag":"","input":"","used_by":[]`)
}

func TestVODGet(t *testing.T) {
	e := newEnv(t)
	body := make([]byte, 100)
	for i := range body {
		body[i] = byte(i)
	}
	e.vod.seed("tập 1.mp4", body)
	const target = "/api/v1/vod/m/files/t%E1%BA%ADp%201.mp4"

	rec := e.do(http.MethodGet, target, viewer...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, body, rec.Body.Bytes())
	h := rec.Header()
	assert.Equal(t, "video/mp4", h.Get("Content-Type"))
	assert.Equal(t, vodTag(body), h.Get("ETag"))
	assert.Equal(t, "inline; filename*=UTF-8''t%E1%BA%ADp%201.mp4", h.Get("Content-Disposition"))
	assert.Equal(t, "no-cache", h.Get("Cache-Control"))
	assert.Equal(t, "nosniff", h.Get("X-Content-Type-Options"))
	assert.Equal(t, "bytes", h.Get("Accept-Ranges"))
	assert.Equal(t, []vodArgs{{Op: "VODFile", Mount: "m", Path: "tập 1.mp4"}}, e.vod.argList())

	rec = e.do(http.MethodGet, target, with(viewer, hdr("Range", "bytes=10-19"))...)
	require.Equal(t, http.StatusPartialContent, rec.Code)
	assert.Equal(t, body[10:20], rec.Body.Bytes())
	assert.Equal(t, "bytes 10-19/100", rec.Header().Get("Content-Range"))

	rec = e.do(http.MethodGet, target, with(viewer, hdr("If-None-Match", vodTag(body)))...)
	assert.Equal(t, http.StatusNotModified, rec.Code)
	assert.Empty(t, rec.Body.Bytes())

	// If-Range with another tag: the whole file.
	rec = e.do(http.MethodGet, target, with(viewer, hdr("Range", "bytes=10-19"), hdr("If-Range", `"other"`))...)
	assert.Equal(t, http.StatusOK, rec.Code)
	assert.Len(t, rec.Body.Bytes(), 100)

	rec = e.do(http.MethodHead, target, viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Body.Bytes())
	assert.Equal(t, "100", rec.Header().Get("Content-Length"))
	assert.Equal(t, "video/mp4", rec.Header().Get("Content-Type"))

	for name, typ := range map[string]string{
		"a.ts": "video/mp2t", "a.mp4": "video/mp4", "a.m4v": "video/x-m4v", "a.mov": "video/quicktime",
		"B.MOV": "video/quicktime", "c.Ts": "video/mp2t",
	} {
		e.vod.seed("d/"+name, body)
		rec := e.do(http.MethodGet, "/api/v1/vod/m/files/d/"+name, viewer...)
		require.Equal(t, http.StatusOK, rec.Code, name)
		assert.Equal(t, typ, rec.Header().Get("Content-Type"), name)
		assert.Equal(t, "inline; filename*=UTF-8''"+name, rec.Header().Get("Content-Disposition"), name)
	}

	rec = e.do(http.MethodGet, "/api/v1/vod/m/files/missing.mp4", viewer...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "no such VOD file", errOf(t, rec).Message)
	r, u := e.api.vodReads.running()
	assert.Zero(t, r)
	assert.Zero(t, u)
}

func TestContentDisposition(t *testing.T) {
	assert.Equal(t, "inline; filename*=UTF-8''a.mp4", contentDisposition("a.mp4"))
	assert.Equal(t, "inline; filename*=UTF-8''Movie%3A%202%20%28final%29%3B%22x%22%27.mp4",
		contentDisposition(`Movie: 2 (final);"x"'.mp4`))
	assert.Equal(t, "inline; filename*=UTF-8''!#$&+-.^_`|~", contentDisposition("!#$&+-.^_`|~"))
	assert.Equal(t, "application/octet-stream", vodType("a.mkv"))
	assert.Equal(t, "api: the VOD file is in use by 2 streams", (&VODInUseError{Streams: []string{"a", "b"}}).Error())
}

// heldReader blocks its first Read until release is closed, and says on
// started that it is held.
type heldReader struct {
	io.ReadSeekCloser
	started chan<- struct{}
	release <-chan struct{}
	once    sync.Once
}

func (h *heldReader) Read(p []byte) (int, error) {
	h.once.Do(func() {
		h.started <- struct{}{}
		<-h.release
	})
	return h.ReadSeekCloser.Read(p)
}

func TestVODGetSlots(t *testing.T) {
	e := newEnv(t)
	e.seedCam()
	e.vod.seed("hold.mp4", vodMP4)
	u, err := auth.NewUsers([]auth.User{
		{Name: "ops", Role: auth.Editor, Hash: testHash(edPass)},
		{Name: "eye", Role: auth.Viewer, Hash: testHash(viPass)},
		{Name: "kim", Role: auth.Viewer, Hash: testHash(viPass)},
	})
	require.NoError(t, err)
	e.users.Store(u)
	kim := []reqOpt{basic("kim", viPass)}
	ops := []reqOpt{basic("ops", edPass)}
	eye := []reqOpt{basic("eye", viPass)}
	// Every user logged in once, so that a later cancelled request is
	// remembered and never verified.
	for _, who := range [][]reqOpt{kim, ops, eye} {
		require.Equal(t, http.StatusOK, e.do(http.MethodGet, vodFileA, who...).Code)
	}

	e.api.vodReads = newReadBound(1, 2)
	e.api.timing.readWait = 50 * time.Millisecond
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	e.vod.openHook = func(rel string, rc io.ReadSeekCloser) io.ReadSeekCloser {
		if rel != "hold.mp4" {
			return rc
		}
		return &heldReader{ReadSeekCloser: rc, started: started, release: release}
	}
	var wg sync.WaitGroup
	hold := func(who []reqOpt) {
		wg.Go(func() {
			rec := e.do(http.MethodGet, "/api/v1/vod/m/files/hold.mp4", who...)
			assert.Equal(t, http.StatusOK, rec.Code)
			assert.Equal(t, vodMP4, rec.Body.Bytes())
		})
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("the read was not held")
		}
	}
	busy := func(who []reqOpt) {
		t.Helper()
		start := time.Now()
		rec := e.do(http.MethodGet, vodFileA, who...)
		require.Equal(t, http.StatusServiceUnavailable, rec.Code)
		assert.Equal(t, "1", rec.Header().Get("Retry-After"))
		doc := errOf(t, rec)
		assert.Equal(t, codeUnavailable, doc.Code)
		assert.Equal(t, "too many VOD files are being read", doc.Message)
		assert.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond, "after the wait")
	}

	hold(eye)
	busy(eye) // one per user
	assert.Equal(t, http.StatusOK, e.do(http.MethodGet, vodFileA, ops...).Code, "another user meanwhile")
	hold(ops)
	busy(kim) // two in all

	// A wait ends with its request.
	e.api.timing.readWait = 30 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	rec := e.doCtx(ctx, http.MethodGet, vodFileA, kim...)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "the request was cancelled", errOf(t, rec).Message)

	// A read that waits takes the place a release frees.
	waited := make(chan int, 1)
	go func() { waited <- e.do(http.MethodGet, vodFileA, kim...).Code }()
	require.Eventually(t, func() bool { return e.api.vodReads.waiters() == 1 }, 10*time.Second, time.Millisecond, "the read waits")
	close(release)
	wg.Wait()
	select {
	case code := <-waited:
		assert.Equal(t, http.StatusOK, code)
	case <-time.After(10 * time.Second):
		t.Fatal("the waiting read was not woken")
	}
	for _, who := range [][]reqOpt{kim, eye, ops} {
		assert.Equal(t, http.StatusOK, e.do(http.MethodGet, vodFileA, who...).Code)
	}
	reads, users := e.api.vodReads.running()
	assert.Zero(t, reads)
	assert.Zero(t, users, "no user is kept once its reads end")
}

func TestVODReadBound(t *testing.T) {
	ctx := context.Background()
	b := newReadBound(vodReadsPerUser, vodReadsTotal)
	assert.Equal(t, 8, b.perUser)
	assert.Equal(t, 64, b.total)
	for range 8 {
		require.NoError(t, b.acquire(ctx, "a", time.Millisecond))
	}
	assert.ErrorIs(t, b.acquire(ctx, "a", time.Millisecond), errReadBusy, "8 per user")
	for i := range 56 {
		require.NoError(t, b.acquire(ctx, fmt.Sprintf("u%d", i), time.Millisecond))
	}
	assert.ErrorIs(t, b.acquire(ctx, "z", time.Millisecond), errReadBusy, "64 in all")
	reads, users := b.running()
	assert.Equal(t, 64, reads)
	assert.Equal(t, 57, users)

	// A waiter is woken by a release.
	done := make(chan error, 1)
	go func() { done <- b.acquire(ctx, "z", time.Minute) }()
	require.Eventually(t, func() bool { return b.waiters() == 1 }, 10*time.Second, time.Millisecond)
	b.release("u0")
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(10 * time.Second):
		t.Fatal("the waiter was not woken")
	}
	b.release("z")
	for i := 1; i < 56; i++ {
		b.release(fmt.Sprintf("u%d", i))
	}
	for range 8 {
		b.release("a")
	}
	reads, users = b.running()
	assert.Zero(t, reads)
	assert.Zero(t, users, "the map holds only users with reads")

	// A cancelled context ends the wait with its error.
	for range 8 {
		require.NoError(t, b.acquire(ctx, "a", time.Millisecond))
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	assert.ErrorIs(t, b.acquire(cctx, "a", time.Minute), context.Canceled)
}

// unknownLength makes the request's body of unknown length.
func unknownLength(r *http.Request) { r.ContentLength = -1 }

func TestVODPut(t *testing.T) {
	e := newEnv(t)
	const target = "/api/v1/vod/m/files/clips/a.mp4"

	rec := e.do(http.MethodPut, target, with(editor, body("text/plain", vodMP4))...)
	require.Equal(t, http.StatusUnsupportedMediaType, rec.Code)
	assert.Equal(t, codeMediaType, errOf(t, rec).Code)

	rec = e.do(http.MethodPut, target, with(editor, octet(vodMP4), hdr("If-None-Match", `"abc"`))...)
	require.Equal(t, http.StatusBadRequest, rec.Code)
	assert.Equal(t, "the If-None-Match header of an upload can only be *", errOf(t, rec).Message)
	assert.Empty(t, e.vod.argList())

	e.api.vodLimit = 100
	over := append(append([]byte(nil), vodMP4...), 0)
	rec = e.do(http.MethodPut, target, with(editor, octet(over))...)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	doc := errOf(t, rec)
	assert.Equal(t, codeTooLarge, doc.Code)
	assert.Equal(t, "a VOD file is at most 100 bytes", doc.Message)
	assert.Empty(t, e.vod.argList(), "refused by its Content-Length, before the backend")

	rec = e.do(http.MethodPut, target, with(editor, octet(over), unknownLength)...)
	require.Equal(t, http.StatusRequestEntityTooLarge, rec.Code)
	assert.Equal(t, codeTooLarge, errOf(t, rec).Code)
	assert.False(t, e.vod.has("m", "clips/a.mp4"), "nothing stored")

	rec = e.do(http.MethodPut, target, with(editor, octet(vodMP4), unknownLength, hdr("If-None-Match", "*"))...)
	require.Equal(t, http.StatusCreated, rec.Code, rec.Body.String())
	var ent VODEntry
	decodeStrict(t, rec.Body.Bytes(), &ent)
	want := vodEntryOf("m", "clips/a.mp4", vodMP4)
	want.UsedBy = []string{}
	assert.Equal(t, want, ent)
	assert.Equal(t, ent.ETag, rec.Header().Get("ETag"))
	assert.Contains(t, rec.Body.String(), `"used_by":[]`)

	rec = e.do(http.MethodPut, target, with(editor, octet(vodMP4), hdr("If-Match", ent.ETag))...)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, ent.ETag, rec.Header().Get("ETag"))
	args := e.vod.argList()
	assert.Equal(t, vodArgs{Op: "PutVODFile", Mount: "m", Path: "clips/a.mp4", NoneMatch: true}, args[len(args)-2])
	assert.Equal(t, vodArgs{Op: "PutVODFile", Mount: "m", Path: "clips/a.mp4", IfMatch: ent.ETag}, args[len(args)-1])

	// Both upload slots held: the third waits, then 503.
	e.api.timing.slotWait = 50 * time.Millisecond
	started := make(chan struct{}, vodUploadSlots)
	release := make(chan struct{})
	e.vod.putHook = func(_ context.Context, rel string) {
		if strings.HasPrefix(rel, "hold") {
			started <- struct{}{}
			<-release
		}
	}
	var wg sync.WaitGroup
	for i := range vodUploadSlots {
		wg.Go(func() {
			rec := e.do(http.MethodPut, fmt.Sprintf("/api/v1/vod/m/files/hold%d.mp4", i), with(editor, octet(vodMP4))...)
			assert.Equal(t, http.StatusCreated, rec.Code)
		})
		select {
		case <-started:
		case <-time.After(10 * time.Second):
			t.Fatal("the upload was not held")
		}
	}
	start := time.Now()
	rec = e.do(http.MethodPut, target, with(editor, octet(vodMP4))...)
	require.Equal(t, http.StatusServiceUnavailable, rec.Code)
	assert.Equal(t, "1", rec.Header().Get("Retry-After"))
	assert.Equal(t, "too many uploads are running", errOf(t, rec).Message)
	assert.GreaterOrEqual(t, time.Since(start), 50*time.Millisecond)
	// The asset uploads have their own slots.
	assert.Equal(t, http.StatusCreated, e.do(http.MethodPut, "/api/v1/assets/logo.png", with(editor, octet(logoPNG))...).Code)
	close(release)
	wg.Wait()
	assert.Equal(t, http.StatusOK, e.do(http.MethodPut, target, with(editor, octet(vodMP4))...).Code)

	// An entry without a tag sets no ETag header.
	e.vod.noTag = true
	rec = e.do(http.MethodPut, target, with(editor, octet(vodMP4))...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Values("ETag"))
	rec = e.do(http.MethodGet, target, viewer...)
	require.Equal(t, http.StatusOK, rec.Code)
	assert.Empty(t, rec.Header().Values("ETag"))
}

func TestVODDelete(t *testing.T) {
	e := newEnv(t)
	e.vod.seed("clips/a.mp4", vodMP4)
	const target = "/api/v1/vod/m/files/clips/a.mp4"
	rec := e.do(http.MethodDelete, target, with(editor, hdr("If-Match", `"abc"`))...)
	require.Equal(t, http.StatusNoContent, rec.Code, rec.Body.String())
	assert.Empty(t, rec.Body.Bytes())
	assert.Equal(t, []vodArgs{{Op: "DeleteVODFile", Mount: "m", Path: "clips/a.mp4", IfMatch: `"abc"`}}, e.vod.argList())
	assert.False(t, e.vod.has("m", "clips/a.mp4"))

	rec = e.do(http.MethodDelete, target, editor...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "no such VOD file", errOf(t, rec).Message)
}

// secretIOErr is an ErrIO whose cause carries a host path, as the
// library's does before Cause strips it.
type secretIOErr struct{ cause error }

func (e *secretIOErr) Error() string        { return "vod: open: the file system failed" }
func (e *secretIOErr) Is(target error) bool { return target == vod.ErrIO } //nolint:errorlint // a sentinel
func (e *secretIOErr) Unwrap() error        { return e.cause }

const hostSecret = "/srv/root-secret"

func secretPathErr(errno error) error {
	return &fs.PathError{Op: "open", Path: hostSecret + "/movies/a.mp4", Err: errno}
}

func TestVODErrors(t *testing.T) {
	type row struct {
		name, method, target string
		err                  error
		status               int
		code, message        string
		errors               []string
		logged               string // a part of the log's error, when the cause is logged
	}
	const file, list = vodFileA, "/api/v1/vod/m/files"
	rows := []row{
		{"no mount", http.MethodGet, file, &vod.NoMountError{Name: "m", Names: []string{"tv"}}, 404, codeNotFound, "no such VOD mount", nil, ""},
		{"no mount list", http.MethodGet, list, &vod.NoMountError{Name: "m"}, 404, codeNotFound, "no such VOD mount", nil, ""},
		{"path", http.MethodPut, file, &vod.PathError{Reason: "a segment starts with ."}, 404, codeNotFound, "no VOD file can have this path: a segment starts with .", nil, ""},
		{"missing", http.MethodGet, file, fmt.Errorf("vod: open: %w", fs.ErrNotExist), 404, codeNotFound, "no such VOD file", nil, ""},
		{"missing dir", http.MethodGet, list, fmt.Errorf("vod: list: %w", fs.ErrNotExist), 404, codeNotFound, "no such VOD directory", nil, ""},
		{"not regular", http.MethodDelete, file, vod.ErrNotRegular, 404, codeNotFound, "no such VOD file", nil, ""},
		{"permission", http.MethodGet, file, fmt.Errorf("vod: open: %w", fs.ErrPermission), 503, codeUnavailable, "the server has no permission for this VOD path", nil, ""},
		{"unavailable", http.MethodGet, list, vod.ErrUnavailable, 503, codeUnavailable, "the directory of the VOD mount cannot be opened", nil, ""},
		{"io get", http.MethodGet, file, &secretIOErr{secretPathErr(syscall.EMFILE)}, 503, codeUnavailable, "the file system failed; the cause is in the server's log", nil, "too many open files"},
		{"io delete identity", http.MethodDelete, file, fmt.Errorf("server: delete vod file: %w", &secretIOErr{secretPathErr(syscall.EIO)}), 503, codeUnavailable, "the file system failed; the cause is in the server's log", nil, "input/output error"},
		{"conflict dir", http.MethodPut, file, &vod.ConflictError{Reason: "the path is a directory"}, 409, codeConflict, "the path is a directory", nil, ""},
		{"conflict parent", http.MethodPut, file, &vod.ConflictError{Reason: "a parent of the path is a file"}, 409, codeConflict, "a parent of the path is a file", nil, ""},
		{"in use", http.MethodDelete, file, &VODInUseError{Streams: []string{"a", "b"}}, 409, codeVODInUse, "the VOD file is in use by 2 streams; take it out of them first", []string{"a", "b"}, ""},
		{"skipped", http.MethodDelete, file, ErrSkippedEntries, 409, codeSkipped, "the config holds entries that were skipped at start; fix or remove them first", nil, ""},
		{"precondition", http.MethodPut, file, fmt.Errorf("%w: the file has changed", vod.ErrPrecondition), 412, codePrecondition, "the If-Match or If-None-Match condition does not hold", nil, ""},
		{"too large", http.MethodPut, file, fmt.Errorf("%w: at most 5 bytes", vod.ErrTooLarge), 413, codeTooLarge, fmt.Sprintf("a VOD file is at most %d bytes", vod.MaxFileBytes), nil, ""},
		{"content", http.MethodPut, file, fmt.Errorf("%w: a .ts file starts with the sync byte 0x47", vod.ErrContent), 422, codeInvalidVOD, "a .ts file starts with the sync byte 0x47", nil, ""},
		{"content bare", http.MethodPut, file, vod.ErrContent, 422, codeInvalidVOD, "the bytes are not of the file's type", nil, ""},
		{"body", http.MethodPut, file, fmt.Errorf("%w: %w", vod.ErrBody, context.DeadlineExceeded), 400, codeBadRequest, "the body could not be read", nil, ""},
		{"full", http.MethodPut, file, fmt.Errorf("%w: %w", vod.ErrFull, syscall.ENOSPC), 507, codeVODFull, "the file system of the VOD mount is full", nil, "no space left on device"},
		{"write", http.MethodPut, file, fmt.Errorf("%w: %w", vod.ErrWrite, secretPathErr(syscall.EIO)), 500, codeVODWrite, "the VOD file could not be written; the cause is in the server's log", nil, "input/output error"},
		{"closed", http.MethodDelete, file, fmt.Errorf("server: %w", stream.ErrClosed), 503, codeUnavailable, "the server is stopping", nil, ""},
		{"other", http.MethodDelete, file, fmt.Errorf("server: vod: %w", secretPathErr(syscall.ENOTSUP)), 500, codeInternal, msgInternal, nil, "operation not supported"},
		{"other get", http.MethodGet, file, secretPathErr(syscall.ENOTSUP), 500, codeInternal, msgInternal, nil, "operation not supported"},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.seedCam()
			e.vod.err = tc.err
			rec := e.do(tc.method, tc.target, with(editor, octet(vodMP4))...)
			require.Equal(t, tc.status, rec.Code, rec.Body.String())
			doc := errOf(t, rec)
			assert.Equal(t, tc.code, doc.Code)
			assert.Equal(t, tc.message, doc.Message)
			assert.Equal(t, tc.errors, doc.Errors)
			assert.NotContains(t, rec.Body.String(), hostSecret)
			assert.NotContains(t, e.logs.String(), hostSecret)
			if tc.logged != "" {
				assert.Contains(t, e.logs.String(), tc.logged)
				assert.Contains(t, e.logs.String(), `"mount":"m"`, "the mount is named by its name")
			}
		})
	}
}

// failingFile fails its reads after the first n bytes, or its seeks, with
// an error that carries the file's host path, as an *os.File's do. With
// failSeek every seek fails (ServeContent stops at its size seek); with
// failPosSeek only a seek to a position past the start (a range's).
type failingFile struct {
	io.ReadSeekCloser
	n                     int
	failSeek, failPosSeek bool
}

func (f *failingFile) Read(p []byte) (int, error) {
	if f.n <= 0 {
		return 0, &fs.PathError{Op: "read", Path: hostSecret + "/movies/a.mp4", Err: syscall.EIO}
	}
	p = p[:min(len(p), f.n)]
	n, err := f.ReadSeekCloser.Read(p)
	f.n -= n
	return n, err
}

func (f *failingFile) Seek(off int64, whence int) (int64, error) {
	if f.failSeek || (f.failPosSeek && whence == io.SeekStart && off > 0) {
		return 0, &fs.PathError{Op: "seek", Path: hostSecret + "/movies/a.mp4", Err: syscall.EIO}
	}
	return f.ReadSeekCloser.Seek(off, whence)
}

// TestVODNoHostPath: an error of the open file, mid-read, at its size seek
// or at a range's seek (which ServeContent answers 416 with the error's
// text), never shows its host path; its cause goes to the log alone.
func TestVODNoHostPath(t *testing.T) {
	rows := []struct {
		name   string
		file   func(io.ReadSeekCloser) io.ReadSeekCloser
		opts   []reqOpt
		status int
		body   []byte // when not nil, the bytes before the failure
	}{
		{
			"mid-read", func(rc io.ReadSeekCloser) io.ReadSeekCloser { return &failingFile{ReadSeekCloser: rc, n: 10} },
			nil, http.StatusOK, vodMP4[:10],
		},
		{"size seek", func(rc io.ReadSeekCloser) io.ReadSeekCloser {
			return &failingFile{ReadSeekCloser: rc, n: 100, failSeek: true}
		}, nil, http.StatusInternalServerError, nil},
		{"range seek", func(rc io.ReadSeekCloser) io.ReadSeekCloser {
			return &failingFile{ReadSeekCloser: rc, n: 100, failPosSeek: true}
		}, []reqOpt{hdr("Range", "bytes=10-19")}, http.StatusRequestedRangeNotSatisfiable, nil},
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			e.seedCam()
			e.vod.openHook = func(_ string, rc io.ReadSeekCloser) io.ReadSeekCloser { return tc.file(rc) }
			rec := e.do(http.MethodGet, vodFileA, with(viewer, tc.opts...)...)
			assert.Equal(t, tc.status, rec.Code, rec.Body.String())
			if tc.body != nil {
				assert.Equal(t, tc.body, rec.Body.Bytes(), "the bytes before the failure")
			}
			if tc.status == http.StatusRequestedRangeNotSatisfiable {
				assert.Contains(t, rec.Body.String(), "api: the file cannot seek", "the fixed error")
			}
			assert.NotContains(t, rec.Body.String(), hostSecret)
			assert.NotContains(t, e.logs.String(), hostSecret)
			lines := e.logs.lines(t, "api: a VOD file could not be read")
			require.Len(t, lines, 1)
			assert.Equal(t, "input/output error", lines[0]["error"])
			assert.Equal(t, "m", lines[0]["mount"])
			reads, _ := e.api.vodReads.running()
			assert.Zero(t, reads)
		})
	}
}

// TestAssetNoHostPath: the same for an asset's file, whose errors carry
// the assets directory.
func TestAssetNoHostPath(t *testing.T) {
	for _, mode := range []string{"mid-read", "range seek"} {
		t.Run(mode, func(t *testing.T) {
			e := newEnv(t)
			e.seedCam()
			e.be.openHook = func(rc io.ReadSeekCloser) io.ReadSeekCloser {
				if mode == "mid-read" {
					return &failingFile{ReadSeekCloser: rc, n: 10}
				}
				return &failingFile{ReadSeekCloser: rc, n: 1 << 20, failPosSeek: true}
			}
			var opts []reqOpt
			if mode == "range seek" {
				opts = append(opts, hdr("Range", "bytes=10-19"))
			}
			rec := e.do(http.MethodGet, "/api/v1/assets/logo.png", with(viewer, opts...)...)
			if mode == "range seek" {
				assert.Equal(t, http.StatusRequestedRangeNotSatisfiable, rec.Code)
			} else {
				assert.Equal(t, http.StatusOK, rec.Code)
				assert.Equal(t, logoPNG[:10], rec.Body.Bytes())
			}
			assert.NotContains(t, rec.Body.String(), hostSecret)
			assert.NotContains(t, e.logs.String(), hostSecret)
			lines := e.logs.lines(t, "api: an asset could not be read")
			require.Len(t, lines, 1)
			assert.Equal(t, "input/output error", lines[0]["error"])
			assert.Equal(t, "logo.png", lines[0]["asset"])
		})
	}
}

// TestVODPathEscapes: the mux decodes an escaped path before the handler
// (R-V1(2), preflight F17): the escaped separators that matter are
// %2F..%2F and %5C, since a lone %2F is a separator that stays inside the
// mount, and a literal ".." or "//" is redirected by the mux to the cleaned
// path. Each reaches the backend decoded, and the library's PathError is a
// 404 with its reason.
func TestVODPathEscapes(t *testing.T) {
	rows := []struct{ target, rel, reason string }{
		{"/api/v1/vod/m/files/a%2F..%2Fb.mp4", "a/../b.mp4", "a segment starts with ."},
		{"/api/v1/vod/m/files/%2e%2e/x.ts", "../x.ts", "a segment starts with ."},
		{"/api/v1/vod/m/files/a%5Cb.mp4", `a\b.mp4`, `the path holds "\"`},
		{"/api/v1/vod/m/files/%2Fetc%2Fx.ts", "/etc/x.ts", "the path starts with /: write it from the mount's root"},
		{"/api/v1/vod/m/files/a%00.mp4", "a\x00.mp4", "the path holds a control or invisible formatting character"},
	}
	for _, tc := range rows {
		for _, method := range []string{http.MethodGet, http.MethodPut, http.MethodDelete} {
			e := newEnv(t)
			rec := e.do(method, tc.target, with(editor, octet(vodMP4))...)
			require.Equal(t, http.StatusNotFound, rec.Code, "%s %s: %s", method, tc.target, rec.Body.String())
			doc := errOf(t, rec)
			assert.Equal(t, codeNotFound, doc.Code)
			assert.Equal(t, "no VOD file can have this path: "+tc.reason, doc.Message, "%s %s", method, tc.target)
			args := e.vod.argList()
			require.Len(t, args, 1, "%s %s", method, tc.target)
			assert.Equal(t, tc.rel, args[0].Path, "%s %s", method, tc.target)
		}
	}
	// The dir of a listing, decoded by the query's rules.
	e := newEnv(t)
	rec := e.do(http.MethodGet, "/api/v1/vod/m/files?dir=..%2Fx", viewer...)
	require.Equal(t, http.StatusNotFound, rec.Code)
	assert.Equal(t, "no VOD file can have this path: a segment starts with .", errOf(t, rec).Message)
	assert.Equal(t, "../x", e.vod.argList()[0].Dir)

	// A literal ".." is the mux's redirect, inside the mount.
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/v1/vod/m/files/a/../b.mp4", nil)
	r.SetBasicAuth("eye", viPass)
	w := httptest.NewRecorder()
	e.api.ServeHTTP(w, r)
	assert.Equal(t, http.StatusTemporaryRedirect, w.Code)
	assert.Equal(t, "/api/v1/vod/m/files/b.mp4", w.Header().Get("Location"))
	assert.Len(t, e.vod.argList(), 1, "the backend is not asked")
}
