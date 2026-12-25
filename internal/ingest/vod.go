package ingest

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// inputSchemes are the schemes parse knows, in lower case, the +insecure
// forms included, sorted. file is among them although only ParseDev accepts
// it: it stays reserved, so that no mount is named file.
var inputSchemes = []string{
	schemeCopy, schemeFile, schemeHTTP, schemeHTTPS, schemeHTTPS + insecureSuffix, schemePublish, schemeRTMP, schemeRTMPS,
	schemeRTMPS + insecureSuffix, schemeRTSP, schemeRTSPS, schemeRTSPS + insecureSuffix, schemeSRT, schemeUDP,
}

// Schemes returns every scheme Parse knows, in lower case, the +insecure forms included, sorted: those it accepts,
// and file, which it refuses (R-V6) and ParseDev accepts.
func Schemes() []string { return slices.Clone(inputSchemes) }

// The texts of a VOD input's own refusals (R-V3, R-V4).
const (
	vodNoOptions = "a VOD input has no options: it always loops"
	vodLowerCase = "a VOD input names its mount in lower case: write %s://"
)

// reasonError is a refusal shown by its reason alone, with the error it
// stands for kept in the chain.
type reasonError struct {
	reason string
	err    error
}

func (e *reasonError) Error() string { return e.reason }

func (e *reasonError) Unwrap() error { return e.err }

// parseVOD parses rawURL as a VOD input when scheme, the text before its
// first "://", names a mount (R-V4): ok is false when scheme is an input
// scheme or no VOD name in any case, and HEAD's parse goes on. rel, the text
// after "://", is taken literally: it is never percent-decoded or split into
// a host, and url.Parse never sees it.
func parseVOD(rawURL, scheme, rel string) (p parsed, ok bool, err error) {
	lower := strings.ToLower(scheme)
	if _, input := slices.BinarySearch(inputSchemes, lower); input || !validName(lower) {
		return parsed{}, false, nil
	}
	fail := func(e error) (parsed, bool, error) {
		return parsed{}, true, fmt.Errorf("ingest: parse %s: %w", Redact(rawURL), e)
	}
	if lower != scheme {
		return fail(fmt.Errorf(vodLowerCase, lower))
	}
	if strings.Contains(rel, "?") {
		return fail(errors.New(vodNoOptions))
	}
	box, err := vod.CheckPath(rel)
	if err != nil {
		var pe *vod.PathError
		if errors.As(err, &pe) {
			return fail(&reasonError{reason: pe.Reason, err: err})
		}
		return fail(err)
	}
	return parsed{vod: scheme, path: rel, box: box, spec: Spec{Pace: true}}, true, nil
}

// validName reports whether name is a mount name (vod.ValidName).
func validName(name string) bool { return vod.ValidName(name) == nil }

// VODRef returns the mount and the path of a VOD input that parses; ok is false for any other URL.
func VODRef(rawURL string) (mount, rel string, ok bool) {
	p, err := parse(rawURL)
	if err != nil || p.vod == "" {
		return "", "", false
	}
	return p.vod, p.path, true
}

// CheckMounts judges in against m: a VOD input whose mount m lacks, and a bare path or a file:// URL, which wraps
// ErrFileInput, are errors (R-V6's texts, naming m's mounts); nil otherwise.
func CheckMounts(in Input, m vod.Mounts) error {
	if _, err := parse(in.URL); errors.Is(err, ErrFileInput) {
		return fmt.Errorf("%w; %s", err, vod.List(m))
	}
	name, _, ok := VODRef(in.URL)
	if !ok {
		return nil
	}
	if _, found := m.Root(name); found {
		return nil
	}
	return fmt.Errorf("ingest: vod: %s: %w", Redact(in.URL), &vod.NoMountError{Name: name, Names: m.Names()})
}

// openVOD opens a VOD input (R-V8): a loopReader that always loops and
// opens each pass through the mounts in force at that moment (R-V11), a TS
// pass with the input's selection or an MP4 pass, sharing one config cache.
func openVOD(ctx context.Context, rawURL string, p parsed, env Env) (Reader, error) {
	id := Redact(rawURL)
	r := &loopReader{
		what: "vod", id: id, loop: true, spec: p.spec, done: map[string]uint64{}, floor: newPassFloor(),
		wrap: func(err error) error { return fmt.Errorf("ingest: vod: %s: %w", id, err) },
	}
	now, sel := env.now(), p.selection()
	r.open = func(ctx context.Context) (pass, error) {
		var m vod.Mounts
		if env.VOD != nil {
			m = env.VOD()
		}
		f, fi, err := m.Open(p.vod, p.path)
		if err != nil {
			return nil, fmt.Errorf("ingest: vod: %s: %w", id, openReason(err))
		}
		src := &vodFile{f: f}
		r.read = src.n.Load // the floor's byte term counts the open's reads too
		var cur pass
		switch p.box {
		case vod.ContainerTS:
			cur, err = openTS(ctx, src, now, r.spec, &r.cache, sel)
		case vod.ContainerMP4:
			cur, err = openMP4(src, fi.Size(), now, &r.cache)
		default:
			_ = src.Close() // read only
			err = errors.New("no reader for the file type")
		}
		if err != nil {
			return nil, fmt.Errorf("ingest: vod: %s: %w", id, err)
		}
		return cur, nil
	}
	if err := r.openPass(ctx); err != nil {
		return nil, err
	}
	return r, nil
}

// openReason maps an error of vod.Mounts.Open to R-V11's texts, never an os
// text: the error itself stays in the chain (errors.Is: fs.ErrNotExist,
// vod.ErrIO, …), and a *vod.NoMountError is returned as it is.
func openReason(err error) error {
	var nm *vod.NoMountError
	var reason string
	switch {
	case errors.As(err, &nm):
		return err
	case errors.Is(err, vod.ErrIO):
		reason = "the file system failed"
	case errors.Is(err, vod.ErrNotRegular):
		reason = "not a regular file"
	case errors.Is(err, vod.ErrUnavailable):
		reason = "the directory of the mount cannot be opened"
	case errors.Is(err, fs.ErrPermission):
		reason = "permission denied"
	case errors.Is(err, fs.ErrNotExist):
		reason = "no such file"
	default:
		reason = "the file cannot be opened"
	}
	return &reasonError{reason: reason, err: err}
}

// vodFile is a file of a mount whose errors never carry its host path: each
// passes through vod.Cause (the *os.File's errors are *fs.PathErrors that
// name it). It is never asked its Name. It counts the bytes read from it,
// for the floor's byte term.
type vodFile struct {
	f *os.File
	n atomic.Uint64
}

// Read implements io.Reader.
func (v *vodFile) Read(p []byte) (int, error) {
	n, err := v.f.Read(p)
	v.n.Add(uint64(max(n, 0)))
	return n, vod.Cause(err) //nolint:wrapcheck // io.Reader contract: io.EOF passes through unwrapped.
}

// ReadAt implements io.ReaderAt.
func (v *vodFile) ReadAt(p []byte, off int64) (int, error) {
	n, err := v.f.ReadAt(p, off)
	v.n.Add(uint64(max(n, 0)))
	return n, vod.Cause(err) //nolint:wrapcheck // io.ReaderAt contract: io.EOF passes through unwrapped.
}

// Close implements io.Closer.
func (v *vodFile) Close() error {
	return vod.Cause(v.f.Close()) //nolint:wrapcheck // the bare cause, without the path.
}
