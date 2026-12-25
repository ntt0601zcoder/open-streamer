package server

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/api"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/vod"
)

// The VOD backend (R-V12, R-V16). Every error returned here is one of
// internal/vod's, wrapped so that errors.Is and errors.As still find it, or
// api.VODInUseError, or api.ErrSkippedEntries; none carries a host path,
// and neither does a log line: a mount is named by its name, which the
// operator finds in the config.

// The stats of a delete's identity rule (R-V16), and the delete itself.
// They are seams: a test makes them fail with vod.ErrIO or
// vod.ErrUnsynced, which no file system here produces at will.
var (
	vodLstat  = vod.Mounts.Lstat
	vodStat   = vod.Mounts.Stat
	vodDelete = (*vod.Library).Delete
)

// libraryOf returns a library over the fixed set mounts, for the reads that
// must agree with a set read under s.cfg (Available, List). Writes go
// through s.vod, whose mutex they share.
func libraryOf(mounts vod.Mounts) *vod.Library {
	return vod.NewLibrary(func() vod.Mounts { return mounts })
}

// warnMounts logs, once per mount, every mount of cur that is new or whose
// directory changed since before and whose directory cannot be opened. New
// calls it with no before, and apply with the mounts it replaced.
func (s *Server) warnMounts(before, cur vod.Mounts) {
	lib := libraryOf(cur)
	for _, name := range cur.Names() {
		root, _ := cur.Root(name)
		if old, ok := before.Root(name); ok && old == root {
			continue
		}
		if !lib.Available(name) {
			s.log.Warn("server: vod: the directory of a mount cannot be opened", "mount", name)
		}
	}
}

// vodView returns the mounts in force and every stream's VOD inputs, read
// under s.cfg: they are separate atomics, and an edit holds s.cfg.
func (s *Server) vodView() (vod.Mounts, []stream.VODRef) {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	m := s.Manager()
	return m.VOD(), m.VODRefs()
}

// usersByName returns the streams that name each file, keyed by
// fileKey(mount, path), each list sorted and without repeats; refs come
// sorted by stream (stream.Manager.VODRefs).
func usersByName(refs []stream.VODRef) map[string][]string {
	out := make(map[string][]string)
	for _, r := range refs {
		k := fileKey(r.Mount, r.Path)
		if l := out[k]; len(l) == 0 || l[len(l)-1] != r.Stream {
			out[k] = append(l, r.Stream)
		}
	}
	return out
}

// fileKey is the key of a VOD file by name: its mount and path as written.
func fileKey(mount, rel string) string { return mount + "\x00" + rel }

// nonNil returns l, or [] when it is nil.
func nonNil(l []string) []string {
	if l == nil {
		return []string{}
	}
	return l
}

// vodEntry is the API document of a library entry of mount.
func vodEntry(mount string, e vod.Entry, users []string) api.VODEntry {
	out := api.VODEntry{
		Name: e.Name, Path: e.Path, Dir: e.Dir, Size: e.Size, Modified: e.Modified, ETag: e.ETag,
		UsedBy: nonNil(users),
	}
	if !e.Dir {
		out.Input = mount + "://" + e.Path
	}
	return out
}

// VODMounts returns every mount by name, whether its directory can be
// opened, and the streams whose inputs name a file of it, by name (R-V12).
func (s *Server) VODMounts() []api.VODMount {
	mounts, refs := s.vodView()
	byMount := make(map[string][]string)
	for _, r := range refs {
		if l := byMount[r.Mount]; len(l) == 0 || l[len(l)-1] != r.Stream {
			byMount[r.Mount] = append(l, r.Stream)
		}
	}
	lib := libraryOf(mounts)
	names := mounts.Names()
	out := make([]api.VODMount, len(names))
	for i, name := range names {
		out[i] = api.VODMount{Name: name, Available: lib.Available(name), UsedBy: nonNil(byMount[name])}
	}
	return out
}

// VODList returns one level of the directory dir of mount, each file with
// its input and the streams that name it, by name (R-V12).
func (s *Server) VODList(mount, dir string) (api.VODListing, error) {
	mounts, refs := s.vodView()
	entries, truncated, err := libraryOf(mounts).List(mount, dir)
	if err != nil {
		return api.VODListing{}, fmt.Errorf("server: vod list: %w", err)
	}
	users := usersByName(refs)
	out := make([]api.VODEntry, len(entries))
	for i, e := range entries {
		var u []string
		if !e.Dir {
			u = users[fileKey(mount, e.Path)]
		}
		out[i] = vodEntry(mount, e, u)
	}
	return api.VODListing{Mount: mount, Dir: dir, Entries: out, Truncated: truncated}, nil
}

// VODFile opens the file rel of mount (vod.Library.Open); the caller
// closes it.
func (s *Server) VODFile(mount, rel string) (api.VODEntry, io.ReadSeekCloser, error) {
	f, e, err := s.vod.Open(mount, rel)
	if err != nil {
		return api.VODEntry{}, nil, fmt.Errorf("server: vod open: %w", err)
	}
	return vodEntry(mount, e, nil), f, nil
}

// PutVODFile stores body as the file rel of mount (vod.Library.Put). The
// upload is long, so it runs without s.cfg; the streams that name the file
// are read after it.
func (s *Server) PutVODFile(ctx context.Context, mount, rel string, body io.Reader, ifMatch string, ifNoneMatch bool) (api.VODEntry, bool, error) {
	e, created, err := s.vod.Put(ctx, mount, rel, body, ifMatch, ifNoneMatch)
	if err != nil {
		return api.VODEntry{}, false, fmt.Errorf("server: vod put: %w", err)
	}
	_, refs := s.vodView()
	return vodEntry(mount, e, usersByName(refs)[fileKey(mount, rel)]), created, nil
}

// DeleteVODFile removes the file rel of mount (vod.Library.Delete), under
// s.cfg, so that it cannot cross an edit that starts using it. It is
// refused while the text in force holds an entry the start skipped (the
// manager cannot see what such an entry names), and while a stream, in any
// state, uses the file by R-V16's identity (vodUsers). A delete that
// removed the file and could not sync its directory is done: it is logged
// and answered as a success (vod.ErrUnsynced).
func (s *Server) DeleteVODFile(_ context.Context, mount, rel, ifMatch string) error {
	s.cfg.Lock()
	defer s.cfg.Unlock()
	if s.skipped {
		return api.ErrSkippedEntries
	}
	m := s.Manager()
	users, err := vodUsers(m.VOD(), m.VODRefs(), mount, rel)
	if err != nil {
		return fmt.Errorf("server: vod delete: %w", err)
	}
	if len(users) > 0 {
		return &api.VODInUseError{Streams: users}
	}
	if err := vodDelete(s.vod, mount, rel, ifMatch); err != nil {
		if errors.Is(err, vod.ErrUnsynced) {
			s.log.Warn("server: vod: a file was removed, but its directory could not be synced",
				"mount", mount, "error", vod.Cause(err))
			return nil
		}
		return fmt.Errorf("server: vod delete: %w", err)
	}
	return nil
}

// vodUsers returns the streams, sorted and without repeats, with a VOD
// input that uses the file rel of mount by R-V16's rule: (a) it names it,
// the same mount and path as written; or (b) the target, not followed
// (Lstat: what a delete removes, a link itself), is the input's file,
// followed (Stat: what its reader opens); or (c) the target is the input's
// own entry, not followed either: a link a stream names, reached through
// another mount of its directory, which (a) and (b) would let go. An input
// whose file cannot be stated matches by name only, and so does every input
// when the target cannot be stated. An ErrIO of any stat is returned: a
// failing file system must never let a delete skip the rule. A target path
// or mount the library refuses is returned too, since the delete fails with
// it anyway.
func vodUsers(mounts vod.Mounts, refs []stream.VODRef, mount, rel string) ([]string, error) {
	target, err := vodLstat(mounts, mount, rel)
	if err != nil {
		var noMount *vod.NoMountError
		var bad *vod.PathError
		switch {
		case errors.Is(err, vod.ErrIO), errors.As(err, &noMount), errors.As(err, &bad):
			return nil, err
		}
		target = nil // matched by name only
	}
	var out []string
	for _, r := range refs {
		if len(out) > 0 && out[len(out)-1] == r.Stream {
			continue // this stream is in already
		}
		same := r.Mount == mount && r.Path == rel
		if !same && target != nil {
			if same, err = sameFile(mounts, target, r); err != nil {
				return nil, err
			}
		}
		if same {
			out = append(out, r.Stream)
		}
	}
	return out, nil
}

// sameFile reports whether target is the entry the input r names (c) or
// the file it reads (b). Only an ErrIO is an error; an input that cannot be
// stated is no match. When the input's last segment is a regular file, its
// Stat is its Lstat, so a link costs two stats and a file one.
func sameFile(mounts vod.Mounts, target os.FileInfo, r stream.VODRef) (bool, error) {
	entry, err := vodLstat(mounts, r.Mount, r.Path)
	switch {
	case errors.Is(err, vod.ErrIO):
		return false, err
	case err != nil:
		return false, nil //nolint:nilerr // an input that cannot be stated matches by name only
	case os.SameFile(target, entry):
		return true, nil
	case entry.Mode()&fs.ModeSymlink == 0:
		return false, nil // a file (Stat would be the same) or no file to read
	}
	file, err := vodStat(mounts, r.Mount, r.Path)
	switch {
	case errors.Is(err, vod.ErrIO):
		return false, err
	case err != nil:
		return false, nil //nolint:nilerr // a link to nothing readable matches by name only
	}
	return os.SameFile(target, file), nil
}
