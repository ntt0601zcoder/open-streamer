package dvr

import (
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// recoverChunk is R-DV8's recovery of a chunk without a summary. It reads records until one is torn or names
// bytes past the end of .dat, and checks the CRC of every span named after the last y marker; it truncates .idx
// after the last good record and .dat after the last byte a good record names, deletes a chunk left without a
// segment (ok false), and seals the rest with a summary whose Next is computed from the chunk's own records. cut
// reports whether anything was truncated or removed beyond the good records. The chunk's own .sum.tmp is removed.
// Recovering a recovered chunk changes nothing. A chunk whose header's v is above formatVersion is errNewer, and
// nothing on disk changes. Neither file is opened through a symlink where the platform can refuse it.
func recoverChunk(dir string, id uint64, fs fileOps) (sum summary, ok, cut bool, err error) {
	idxName := filepath.Join(dir, chunkName(id, "idx"))
	datName := filepath.Join(dir, chunkName(id, "dat"))
	idx, err := fs.OpenFile(idxName, os.O_RDWR|oNoFollow, 0)
	if errors.Is(err, os.ErrNotExist) {
		// No index, so no header: whatever .dat holds, nothing names it.
		cut := false
		if dat, err := fs.OpenFile(datName, os.O_RDONLY|oNoFollow, 0); err == nil {
			n, err := fileSize(dat)
			cut = err == nil && n > 0
			_ = dat.Close() // read only
		}
		return summary{}, false, cut, removeChunk(dir, id, fs)
	}
	if err != nil {
		return summary{}, false, false, fmt.Errorf("dvr: chunk: recover: %w", noPath(err))
	}
	rc := &recovery{dir: dir, id: id, fs: fs, idx: idx}
	defer rc.close()
	if rc.idxSize, err = fileSize(idx); err != nil {
		return summary{}, false, false, fmt.Errorf("dvr: chunk: recover: %w", err)
	}
	rc.dat, err = fs.OpenFile(datName, os.O_RDWR|oNoFollow, 0)
	switch {
	case errors.Is(err, os.ErrNotExist):
		rc.dat = nil
	case err != nil:
		return summary{}, false, false, fmt.Errorf("dvr: chunk: recover: %w", noPath(err))
	default:
		if rc.datSize, err = fileSize(rc.dat); err != nil {
			return summary{}, false, false, fmt.Errorf("dvr: chunk: recover: %w", err)
		}
	}
	return rc.run()
}

// recovery is one recoverChunk's open files.
type recovery struct {
	dir      string
	id       uint64
	fs       fileOps
	idx, dat file // dat is nil when .dat does not exist
	idxSize  int64
	datSize  int64
}

func (rc *recovery) close() {
	if rc.idx != nil {
		_ = rc.idx.Close() // every change was synced, or the call failed
		rc.idx = nil
	}
	if rc.dat != nil {
		_ = rc.dat.Close()
		rc.dat = nil
	}
}

func (rc *recovery) run() (sum summary, ok, cut bool, err error) {
	// First pass: the records that are whole, of a known kind, in order and inside .dat, and where the last y
	// marker among them ends. Nothing has changed on disk yet, so errNewer leaves the chunk as it is.
	_, good, lastY, err := scan(rc.idx, rc.idxSize, rc.id, rc.datSize, nil)
	if err != nil {
		return summary{}, false, false, err
	}
	if err := removeIfExists(rc.fs, filepath.Join(rc.dir, chunkName(rc.id, "sum.tmp"))); err != nil {
		return summary{}, false, false, fmt.Errorf("dvr: chunk: recover: %w", err)
	}
	// Second pass: the same records, up to the first one after the last marker whose bytes in .dat are not the
	// bytes it names. Everything before the marker was synced and is trusted, not read again.
	buf := make([]byte, 64<<10)
	ix, good, _, err := scan(rc.idx, good, rc.id, rc.datSize, func(r *record, off int64) (bool, error) {
		if off < lastY {
			return true, nil
		}
		return verify(rc.dat, r, buf)
	})
	if err != nil {
		return summary{}, false, false, err
	}
	cut = good < rc.idxSize || ix.datEnd < rc.datSize
	if len(ix.c.segs) == 0 {
		rc.close() // a file open for reading cannot be removed on Windows
		return summary{}, false, cut, removeChunk(rc.dir, rc.id, rc.fs)
	}
	if err := rc.truncate(good, ix.datEnd); err != nil {
		return summary{}, false, false, err
	}
	sum = ix.summarize(good + ix.datEnd)
	sum.Next = ix.next()
	if err := writeSummary(rc.dir, rc.id, sum, rc.fs); err != nil {
		return summary{}, false, false, err
	}
	return sum, true, cut, nil
}

// truncate cuts .idx and .dat to the good records, then fsyncs and closes both: the summary must not claim bytes
// that a power cut could still take away.
func (rc *recovery) truncate(idxEnd, datEnd int64) error {
	if idxEnd < rc.idxSize {
		if err := rc.idx.Truncate(idxEnd); err != nil {
			return fmt.Errorf("dvr: chunk: recover: %w", noPath(err))
		}
	}
	if err := rc.idx.Sync(); err != nil {
		return fmt.Errorf("dvr: chunk: recover: %w", noPath(err))
	}
	if rc.dat != nil {
		if datEnd < rc.datSize {
			if err := rc.dat.Truncate(datEnd); err != nil {
				return fmt.Errorf("dvr: chunk: recover: %w", noPath(err))
			}
		}
		if err := rc.dat.Sync(); err != nil {
			return fmt.Errorf("dvr: chunk: recover: %w", noPath(err))
		}
	}
	rc.close()
	return nil
}

// verify reports whether every span r names holds the bytes of its CRC. It reads through buf, so a span costs no
// more memory than buf whatever its length.
func verify(dat file, r *record, buf []byte) (bool, error) {
	switch r.kind {
	case kindTrack:
		return verifySpan(dat, r.k.Init, buf)
	case kindSegment:
		for _, p := range r.s.Parts {
			if ok, err := verifySpan(dat, p.Data, buf); !ok || err != nil {
				return ok, err
			}
		}
	case kindHeader, kindPeriod, kindEnd, kindSync:
	}
	return true, nil
}

// verifySpan reports whether the bytes of sp in dat match its CRC. sp lies inside dat (scan checked it).
func verifySpan(dat file, sp span, buf []byte) (bool, error) {
	var crc uint32
	for off, end := sp.Off, sp.Off+sp.Len; off < end; {
		b := buf[:min(int64(len(buf)), end-off)]
		n, err := dat.ReadAt(b, off)
		if n < len(b) {
			if err == nil || errors.Is(err, io.EOF) {
				err = io.ErrUnexpectedEOF // .dat shrank since its size was read
			}
			return false, fmt.Errorf("dvr: chunk: recover: %w", noPath(err))
		}
		crc = crc32.Update(crc, crc32.IEEETable, b)
		off += int64(n)
	}
	return crc == sp.CRC, nil
}

// removeChunk deletes a chunk that holds no segment: its .sum.tmp, .idx, then .dat, in R-DV14's order, then syncs
// the directory. A file that does not exist is not an error.
func removeChunk(dir string, id uint64, fs fileOps) error {
	for _, ext := range []string{"sum.tmp", "idx", "dat"} {
		if err := removeIfExists(fs, filepath.Join(dir, chunkName(id, ext))); err != nil {
			return fmt.Errorf("dvr: chunk: recover: %w", err)
		}
	}
	if err := fs.SyncDir(dir); err != nil {
		return fmt.Errorf("dvr: chunk: recover: %w", noPath(err))
	}
	return nil
}

// removeIfExists removes a file; one that does not exist is not an error.
func removeIfExists(fs fileOps, name string) error {
	if err := fs.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
		return noPath(err)
	}
	return nil
}

// removeTemps removes every *.tmp file in a recording's directory: what a write cut by a crash left (R-DV8).
func removeTemps(dir string, fsys fileOps) error {
	entries, err := fsys.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("dvr: chunk: remove temps: %w", noPath(err))
	}
	var errs []error
	for _, e := range entries {
		// A symlink is removed too (the link, never its target); a directory is left alone.
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".tmp") {
			continue
		}
		if err := removeIfExists(fsys, filepath.Join(dir, e.Name())); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("dvr: chunk: remove temps: %w", errors.Join(errs...))
	}
	return nil
}
