package api

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// VODBackend is the VOD library behind the VOD routes (R-V12). Its errors
// are those of internal/vod, VODInUseError and ErrSkippedEntries; none may
// carry a host path in its text, and the handlers never show the text of an
// error they do not know.
type VODBackend interface {
	VODMounts() []VODMount
	VODList(mount, dir string) (VODListing, error)
	// VODFile returns the file as an open regular file (vod.Library.Open);
	// the handler closes it.
	VODFile(mount, rel string) (VODEntry, io.ReadSeekCloser, error)
	PutVODFile(ctx context.Context, mount, rel string, body io.Reader, ifMatch string, ifNoneMatch bool) (VODEntry, bool, error)
	DeleteVODFile(ctx context.Context, mount, rel, ifMatch string) error
}

// VODMount is one mount of the VOD library, without its directory.
type VODMount struct {
	Name      string   `json:"name"`
	Available bool     `json:"available"` // the mount's directory can be opened
	UsedBy    []string `json:"used_by"`   // the streams whose inputs name a file of the mount; [] when none
}

// VODEntry is one listed file or directory of a mount.
type VODEntry struct {
	Name     string    `json:"name"`
	Path     string    `json:"path"` // from the mount's root, '/'-separated
	Dir      bool      `json:"dir"`
	Size     int64     `json:"size"`     // 0 for a directory
	Modified time.Time `json:"modified"` // the modification time
	ETag     string    `json:"etag"`     // "" for a directory
	Input    string    `json:"input"`    // "<mount>://<path>" for a file, "" for a directory
	UsedBy   []string  `json:"used_by"`  // the streams whose inputs name the file as written; [] when none
}

// VODListing is one level of a mount's directory tree.
type VODListing struct {
	Mount     string     `json:"mount"`
	Dir       string     `json:"dir"`
	Entries   []VODEntry `json:"entries"`   // directories first, then files, each by name in byte order
	Truncated bool       `json:"truncated"` // the directory holds more than vod.MaxListed shown entries
}

// VODInUseError is DeleteVODFile's error while streams use the file.
type VODInUseError struct{ Streams []string }

// Error says how many streams use the file; the names are in Streams.
func (e *VODInUseError) Error() string {
	return fmt.Sprintf("api: the VOD file is in use by %d streams", len(e.Streams))
}

// The VOD paths.
const (
	pathVOD      = "/api/v1/vod"
	pathVODFiles = "/api/v1/vod/{mount}/files"
	pathVODFile  = "/api/v1/vod/{mount}/files/{path...}"
)

// The bounds of the VOD routes (R-V12, R-V13).
const (
	vodUploadSlots  = 2  // VOD uploads at once
	vodReadsPerUser = 8  // raw reads at once by one user
	vodReadsTotal   = 64 // raw reads at once for the server
)

// errReadBusy is a raw read that found no place within its wait.
var errReadBusy = errors.New("api: too many VOD reads")

// readBound bounds the raw reads that run at once, per user and in all.
// Its map holds only the users with a read running, so it holds at most
// total entries.
type readBound struct {
	perUser, total int // seams: the tests lower them

	mu      sync.Mutex
	n       int            // the reads running
	users   map[string]int // the reads running per user; no entry at zero
	wake    chan struct{}  // closed, and replaced, at each release
	waiting int            // the reads waiting for a place
}

func newReadBound(perUser, total int) *readBound {
	return &readBound{perUser: perUser, total: total, users: map[string]int{}, wake: make(chan struct{})}
}

// acquire takes a place for user: it waits at most wait, and never past
// ctx. errReadBusy when the wait ends, ctx's error when it is done.
func (b *readBound) acquire(ctx context.Context, user string, wait time.Duration) error {
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		b.mu.Lock()
		if b.n < b.total && b.users[user] < b.perUser {
			b.n++
			b.users[user]++
			b.mu.Unlock()
			return nil
		}
		wake := b.wake
		b.waiting++
		b.mu.Unlock()
		var err error
		select {
		case <-wake:
		case <-ctx.Done():
			err = fmt.Errorf("api: vod read: %w", ctx.Err())
		case <-t.C:
			err = errReadBusy
		}
		b.mu.Lock()
		b.waiting--
		b.mu.Unlock()
		if err != nil {
			return err
		}
	}
}

// release gives user's place back and wakes the waiting reads.
func (b *readBound) release(user string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.n--
	if b.users[user] <= 1 {
		delete(b.users, user)
	} else {
		b.users[user]--
	}
	close(b.wake)
	b.wake = make(chan struct{})
}

// running returns the reads running and the users that hold them.
func (b *readBound) running() (reads, users int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.n, len(b.users)
}

// waiters returns the reads waiting for a place.
func (b *readBound) waiters() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.waiting
}

// vodBackend returns the VOD library; without one it answers 404.
func (a *API) vodBackend(w http.ResponseWriter) (VODBackend, bool) {
	if a.opt.VOD == nil {
		writeError(w, http.StatusNotFound, codeNotFound, "no VOD library", nil)
		return nil, false
	}
	return a.opt.VOD, true
}

// vodMount returns the path's mount name; a name no mount can have is
// answered 404, and the backend is not asked.
func vodMount(w http.ResponseWriter, r *http.Request) (string, bool) {
	name := r.PathValue("mount")
	if vod.ValidName(name) != nil {
		writeError(w, http.StatusNotFound, codeNotFound, "no such VOD mount", nil)
		return "", false
	}
	return name, true
}

// vodEntryDoc is e with its list as [] when it is empty.
func vodEntryDoc(e VODEntry) VODEntry {
	if e.UsedBy == nil {
		e.UsedBy = []string{}
	}
	return e
}

func (a *API) listVODMounts(w http.ResponseWriter, _ *http.Request) {
	be, ok := a.vodBackend(w)
	if !ok {
		return
	}
	list := be.VODMounts()
	out := make([]VODMount, len(list))
	for i, m := range list {
		if m.UsedBy == nil {
			m.UsedBy = []string{}
		}
		out[i] = m
	}
	slices.SortFunc(out, func(x, y VODMount) int { return cmp.Compare(x.Name, y.Name) })
	writeJSON(w, http.StatusOK, map[string][]VODMount{"mounts": out})
}

func (a *API) listVODFiles(w http.ResponseWriter, r *http.Request) {
	be, ok := a.vodBackend(w)
	if !ok {
		return
	}
	mount, ok := vodMount(w, r)
	if !ok {
		return
	}
	dir := r.URL.Query().Get("dir")
	ls, err := be.VODList(mount, dir)
	if err != nil {
		a.vodFail(w, r, err, "no such VOD directory")
		return
	}
	out := make([]VODEntry, len(ls.Entries))
	for i, e := range ls.Entries {
		out[i] = vodEntryDoc(e)
	}
	slices.SortStableFunc(out, func(x, y VODEntry) int {
		if x.Dir != y.Dir {
			if x.Dir {
				return -1
			}
			return 1
		}
		return strings.Compare(x.Name, y.Name)
	})
	ls.Entries = out
	writeJSON(w, http.StatusOK, ls)
}

// vodTypes are the media types of the VOD files, by extension (R-V14).
var vodTypes = map[string]string{
	".ts":  "video/mp2t",
	".mp4": "video/mp4",
	".m4v": "video/x-m4v",
	".mov": "video/quicktime",
}

// vodType returns the media type of a VOD file by its extension, ASCII
// case ignored.
func vodType(name string) string {
	if t, ok := vodTypes[strings.ToLower(path.Ext(name))]; ok {
		return t
	}
	return "application/octet-stream"
}

// contentDisposition returns the inline Content-Disposition of a file
// named name: filename* with every byte that is no RFC 8187 attr-char
// percent-encoded.
func contentDisposition(name string) string {
	const hexDigits = "0123456789ABCDEF"
	var b strings.Builder
	b.WriteString("inline; filename*=UTF-8''")
	for i := range len(name) {
		c := name[i]
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9', strings.IndexByte("!#$&+-.^_`|~", c) >= 0:
			b.WriteByte(c)
		default:
			b.WriteByte('%')
			b.WriteByte(hexDigits[c>>4])
			b.WriteByte(hexDigits[c&15])
		}
	}
	return b.String()
}

// The errors a servedFile returns in place of its file's, whose texts hold
// the host path: http.ServeContent writes a seek's error into a 416.
var (
	errFileRead = errors.New("api: the file cannot be read")
	errFileSeek = errors.New("api: the file cannot seek")
)

// servedFile is an open file under http.ServeContent (a VOD file or an
// asset): it returns fixed errors, never its file's, and keeps the first of
// those for the operator's log.
type servedFile struct {
	f   io.ReadSeeker
	err error
}

// Read reads the file; an error that is no io.EOF is kept and answered
// errFileRead.
func (r *servedFile) Read(p []byte) (int, error) {
	n, err := r.f.Read(p)
	if err != nil && !errors.Is(err, io.EOF) {
		r.keep(err)
		return n, errFileRead
	}
	return n, err
}

// Seek seeks the file; an error is kept and answered errFileSeek.
func (r *servedFile) Seek(offset int64, whence int) (int64, error) {
	n, err := r.f.Seek(offset, whence)
	if err != nil {
		r.keep(err)
		return n, errFileSeek
	}
	return n, nil
}

func (r *servedFile) keep(err error) {
	if r.err == nil {
		r.err = err
	}
}

// serveFile serves f with http.ServeContent and logs, through vod.Cause
// (which strips the host paths), the first error of the file; msg and
// attrs name it in the log.
func (a *API) serveFile(w http.ResponseWriter, r *http.Request, modified time.Time, f io.ReadSeeker, msg string, attrs ...any) {
	sf := &servedFile{f: f}
	http.ServeContent(w, r, "", modified, sf)
	if sf.err != nil {
		a.log.Error(msg, append(attrs, "error", logging.HidePaths(vod.Cause(sf.err), "a file"))...)
	}
}

// takeRead waits for a raw read's place (R-V12). On false it has answered.
func (a *API) takeRead(ctx context.Context, w http.ResponseWriter, user string) bool {
	err := a.vodReads.acquire(ctx, user, a.timing.readWait)
	switch {
	case err == nil:
		return true
	case errors.Is(err, errReadBusy):
		w.Header().Set("Retry-After", "1")
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "too many VOD files are being read", nil)
	default:
		writeError(w, http.StatusServiceUnavailable, codeUnavailable, "the request was cancelled", nil)
	}
	return false
}

// getVODFile serves a file's bytes (R-V14) under the read bound: the write
// deadline grows with its size, and http.ServeContent answers ranges and
// the conditional requests. HEAD is served here too.
func (a *API) getVODFile(w http.ResponseWriter, r *http.Request) {
	be, ok := a.vodBackend(w)
	if !ok {
		return
	}
	mount, ok := vodMount(w, r)
	if !ok {
		return
	}
	rel := r.PathValue("path")
	user := sessionOf(r).user
	if !a.takeRead(r.Context(), w, user) {
		return
	}
	defer a.vodReads.release(user)
	ent, f, err := be.VODFile(mount, rel)
	if err != nil {
		a.vodFail(w, r, err, "no such VOD file")
		return
	}
	defer func() { _ = f.Close() }() // read only
	// A writer without deadlines (a test's recorder) has nothing to extend.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(a.timing.deadline(ent.Size)))
	name := ent.Name
	if name == "" {
		name = path.Base(rel)
	}
	h := w.Header()
	if ent.ETag != "" {
		h.Set("ETag", ent.ETag)
	}
	h.Set("Content-Type", vodType(name))
	h.Set("Content-Disposition", contentDisposition(name))
	h.Set("Cache-Control", "no-cache")
	a.serveFile(w, r, ent.Modified, f, "api: a VOD file could not be read", "mount", mount)
}

func (a *API) putVODFile(w http.ResponseWriter, r *http.Request) {
	be, ok := a.vodBackend(w)
	if !ok {
		return
	}
	mount, ok := vodMount(w, r)
	if !ok {
		return
	}
	rel := r.PathValue("path")
	if !isMedia(r, "application/octet-stream") {
		writeError(w, http.StatusUnsupportedMediaType, codeMediaType, "the body must be application/octet-stream", nil)
		return
	}
	var noneMatch bool
	switch v := r.Header.Get("If-None-Match"); v {
	case "":
	case "*":
		noneMatch = true
	default:
		writeError(w, http.StatusBadRequest, codeBadRequest, "the If-None-Match header of an upload can only be *", nil)
		return
	}
	limit := a.vodLimit
	if r.ContentLength > limit {
		vodTooLarge(w, limit)
		return
	}
	if !a.takeSlot(r.Context(), w, a.vodSlots) {
		return
	}
	defer func() { <-a.vodSlots }()
	// The deadlines start once the slot is held: the read deadline is the
	// asset rule over the Content-Length, or over the limit when it is
	// unknown, and the answer gets 60 s more (R-V13). A writer without
	// deadlines (a test's recorder) has nothing to extend.
	n := r.ContentLength
	if n < 0 {
		n = limit
	}
	rc := http.NewResponseController(w)
	readBy := time.Now().Add(a.timing.deadline(n))
	_ = rc.SetReadDeadline(readBy)
	_ = rc.SetWriteDeadline(readBy.Add(a.timing.writeMore))
	// A body longer than the limit fails its read past the limit, so that
	// nothing cut is stored.
	body := http.MaxBytesReader(w, r.Body, limit)
	ent, created, err := be.PutVODFile(r.Context(), mount, rel, body, r.Header.Get("If-Match"), noneMatch)
	// The commit may wait for the library's mutex: a fresh deadline.
	_ = rc.SetWriteDeadline(time.Now().Add(a.timing.writeMore))
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			vodTooLarge(w, limit)
			return
		}
		a.vodFail(w, r, err, "no such VOD file")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	if ent.ETag != "" {
		w.Header().Set("ETag", ent.ETag)
	}
	writeJSON(w, status, vodEntryDoc(ent))
}

func (a *API) deleteVODFile(w http.ResponseWriter, r *http.Request) {
	be, ok := a.vodBackend(w)
	if !ok {
		return
	}
	mount, ok := vodMount(w, r)
	if !ok {
		return
	}
	if err := be.DeleteVODFile(r.Context(), mount, r.PathValue("path"), r.Header.Get("If-Match")); err != nil {
		a.vodFail(w, r, err, "no such VOD file")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func vodTooLarge(w http.ResponseWriter, limit int64) {
	writeError(w, http.StatusRequestEntityTooLarge, codeTooLarge, fmt.Sprintf("a VOD file is at most %d bytes", limit), nil)
}
