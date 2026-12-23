package soak

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sync"
	"time"
)

const (
	ledgerDir   = "ledger"      // of a data directory
	ledgerMarks = "marks.jsonl" // the index of marks, beside the day files

	// ledgerLineMax is the length of the longest line, without its newline.
	ledgerLineMax = 4 << 20

	// ledgerTorn ends a line that a crash or a full disk cut short. The next
	// writer of the file puts it there with a newline, and a reader skips
	// the line. No JSON holds the character, so no whole line ends in it.
	ledgerTorn = '\x18'
)

// ledgerDay are the names of the day files.
var ledgerDay = regexp.MustCompile(`^[0-9]{8}\.jsonl$`)

var (
	errLedgerLong   = errors.New("a line is over 4 MiB")
	errLedgerDecode = errors.New("a line is no record")
	errLedgerGone   = errors.New("the ledger ends before it")
)

// Position is a place in the ledger: a day file and the byte offset after
// the last whole line read of it, from which the next read starts. The zero
// Position is the start of the ledger.
type Position struct {
	File   string // YYYYMMDD.jsonl
	Offset int64
}

// Ledger appends records to the day files of a data directory,
// ledger/YYYYMMDD.jsonl. The file is that of the UTC date of the write,
// never of the record. Each line is one write to a descriptor opened for
// appending, so other processes may append too. It is safe for concurrent
// use.
type Ledger struct {
	dir   string
	guard *Guard
	now   func() time.Time
	write func(f *os.File, b []byte) (int, error) // tests: replaces f.Write

	mu     sync.Mutex
	file   *os.File // the day file, nil before the first write
	name   string   // its name
	closed bool
}

// OpenLedger opens the ledger of a data directory for writing, its files
// with mode 0600. g reads every line before it is written. now is nil for
// time.Now.
func OpenLedger(dir string, g *Guard, now func() time.Time) (*Ledger, error) {
	if now == nil {
		now = time.Now
	}
	l := &Ledger{dir: dir, guard: g, now: now, write: (*os.File).Write}
	if err := l.turnTo(ledgerFileAt(now())); err != nil {
		return nil, err
	}
	return l, nil
}

// Write appends one record. When the guard refuses its line it returns
// ErrGuard and writes a guard record in its place, and for a sample also the
// sample without Metrics, Streams and Children, so that the heartbeat stays.
func (l *Ledger) Write(r Record) error {
	line, err := ledgerLine(r)
	if err != nil {
		return err
	}
	kinds := l.guard.Find(line)

	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return fmt.Errorf("soak: write the ledger: %w", os.ErrClosed)
	}
	now := l.now()
	if err := l.turnTo(ledgerFileAt(now)); err != nil {
		return err
	}
	if len(kinds) == 0 {
		return l.append(line)
	}

	hit := ledgerHit(r, kinds, now)
	instead := []Record{{Kind: "guard", Guard: &hit}}
	if r.Sample != nil {
		s := *r.Sample
		s.Metrics, s.Streams, s.Children = nil, nil, nil
		instead = append(instead, Record{Kind: r.Kind, Sample: &s})
	}
	for _, r := range instead {
		line, err := ledgerLine(r)
		if err == nil && l.guard.Check(line) == nil {
			err = l.append(line)
		}
		if err != nil {
			return fmt.Errorf("%w; %w", ErrGuard, err)
		}
	}
	return ErrGuard
}

// Close closes the day file. A record that is written after it is refused.
func (l *Ledger) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.closed = true
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	if err != nil {
		return fmt.Errorf("soak: close the ledger: %w", pathless(err))
	}
	return nil
}

// turnTo makes a day file the one that is written.
func (l *Ledger) turnTo(name string) error {
	if l.file != nil && l.name == name {
		return nil
	}
	f, err := ledgerOpen(l.dir, name)
	if err != nil {
		return err
	}
	if l.file != nil {
		_ = l.file.Close() // every line of it is written
	}
	l.file, l.name = f, name
	return nil
}

func (l *Ledger) append(line []byte) error {
	_, err := ledgerAppend(l.file, line, l.write)
	return err
}

// ledgerFileAt is the name of the day file of a time.
func ledgerFileAt(at time.Time) string { return at.UTC().Format("20060102") + ".jsonl" }

// ledgerOpen opens a file of the ledger for appending, and makes it and the
// ledger's directory when they are missing.
func ledgerOpen(dir, name string) (*os.File, error) {
	err := os.Mkdir(filepath.Join(dir, ledgerDir), 0o700)
	if err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, fmt.Errorf("soak: open the ledger: %w", pathless(err))
	}
	f, err := os.OpenFile(filepath.Join(dir, ledgerDir, name), os.O_RDWR|os.O_CREATE|os.O_APPEND, 0o600)
	if err != nil {
		return nil, fmt.Errorf("soak: open the ledger's %s: %w", name, pathless(err))
	}
	return f, nil
}

// ledgerLine is the line of a value, without its newline.
func ledgerLine(v any) ([]byte, error) {
	line, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("soak: write the ledger: %w", err)
	}
	if len(line) > ledgerLineMax {
		return nil, fmt.Errorf("soak: write the ledger: %w", errLedgerLong)
	}
	return line, nil
}

// ledgerAppend appends one line and its newline in one write, and returns
// the offset at which the line starts. A file that ends in half a line gets
// the end of a torn one first. When that half was only another process's
// write in progress, the end is a line of its own, which readers skip too.
func ledgerAppend(f *os.File, line []byte, write func(*os.File, []byte) (int, error)) (int64, error) {
	start, err := func() (int64, error) {
		var b []byte
		size, err := f.Seek(0, io.SeekEnd)
		if err != nil {
			return 0, err
		}
		if size > 0 {
			var last [1]byte
			if _, err := f.ReadAt(last[:], size-1); err != nil {
				return 0, err
			}
			if last[0] != '\n' {
				b = append(b, ledgerTorn, '\n')
			}
		}
		b = append(append(b, line...), '\n')
		if _, err := write(f, b); err != nil {
			return 0, err
		}
		end, err := f.Seek(0, io.SeekCurrent) // after the write, wherever other writers had left the end
		return end - int64(len(line)) - 1, err
	}()
	if err != nil {
		return 0, fmt.Errorf("soak: write the ledger: %w", pathless(err))
	}
	return start, nil
}

// ledgerHit is the guard record that stands for a refused one, with the
// time of that one, or now when it has none.
func ledgerHit(r Record, kinds []string, now time.Time) GuardHit {
	hit := GuardHit{At: r.Time(), Record: r.Kind, Kinds: kinds}
	if hit.At.IsZero() {
		hit.At = now.UTC()
	}
	switch {
	case r.Sample != nil:
		hit.Mono = r.Sample.Mono
	case r.Snapshot != nil:
		hit.Mono = r.Snapshot.Mono
	case r.Progress != nil:
		hit.Mono = r.Progress.Mono
	case r.Event != nil:
		hit.Mono = r.Event.Mono
	case r.Window != nil:
		hit.Mono = r.Window.Mono
	}
	return hit
}

// ScanLedger reads the ledger from a position, every day file in the order
// of their names, one line at a time, and calls fn with each record and the
// position after its line. It returns the position after the last whole
// line, from which the next call goes on. An error of fn ends the scan and
// is returned as it is, with the position before that record.
//
// A scan never goes back to an earlier day's file. When the clock is set back
// over midnight UTC, or a mark is written just as the day turns, a line can
// land in a file that a reader has left: the next call does not see it, and a
// scan from the start does.
func ScanLedger(dir string, from Position, fn func(Position, Record) error) (Position, error) {
	entries, err := os.ReadDir(filepath.Join(dir, ledgerDir)) // sorted by name
	if err != nil {
		return from, fmt.Errorf("soak: read the ledger: %w", pathless(err))
	}
	pos, found := from, from.File == ""
	for _, e := range entries {
		name := e.Name()
		if !ledgerDay.MatchString(name) || name < from.File {
			continue
		}
		var offset int64
		if name == from.File {
			offset, found = from.Offset, true
		}
		if !found {
			break
		}
		end, err := ledgerScanFile(dir, name, offset, fn)
		if end > offset {
			pos = Position{File: name, Offset: end}
		}
		if err != nil {
			return pos, err
		}
	}
	if !found {
		return from, ledgerError(from.File, from.Offset, errLedgerGone)
	}
	return pos, nil
}

// ledgerScanFile is scanLines over a day file from an offset.
func ledgerScanFile(dir, name string, offset int64, fn func(Position, Record) error) (int64, error) {
	f, err := ledgerOpenAt(dir, name, offset)
	if err != nil {
		return offset, err
	}
	defer func() { _ = f.Close() }()
	return scanLines(f, name, offset, fn)
}

// ledgerOpenAt opens a file of the ledger for reading from an offset, which
// must not be after its end.
func ledgerOpenAt(dir, name string, offset int64) (*os.File, error) {
	f, err := os.Open(filepath.Join(dir, ledgerDir, name))
	if err != nil {
		return nil, ledgerError(name, offset, pathless(err))
	}
	size, err := f.Seek(0, io.SeekEnd)
	if err == nil && offset > size {
		err = errLedgerGone
	}
	if err == nil {
		_, err = f.Seek(offset, io.SeekStart)
	}
	if err != nil {
		_ = f.Close()
		return nil, ledgerError(name, offset, pathless(err))
	}
	return f, nil
}

// scanLines is ScanLedger over one reader, whose first byte is at the
// offset from of file. A line may be 4 MiB long. A last line with no newline
// is a write in progress: it is not read, and the offset returned is before
// it.
func scanLines(r io.Reader, file string, from int64, fn func(Position, Record) error) (int64, error) {
	return ledgerLines(r, file, from, func(at, end int64, line []byte) error {
		var rec Record
		if json.Unmarshal(line, &rec) != nil { // its text may quote the line
			return ledgerError(file, at, errLedgerDecode)
		}
		return fn(Position{File: file, Offset: end}, rec)
	})
}

// ledgerLines calls fn with each whole line of r, without its newline, and
// with the offsets of its start and of its end. The line is valid during the
// call only. It returns the offset after the last line that fn took. A torn
// line is skipped.
func ledgerLines(r io.Reader, file string, from int64, fn func(at, end int64, line []byte) error) (int64, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	for {
		line, err := br.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			long := bytes.Clone(line)
			for errors.Is(err, bufio.ErrBufferFull) && len(long) <= ledgerLineMax {
				line, err = br.ReadSlice('\n')
				long = append(long, line...)
			}
			line = long
		}
		if len(bytes.TrimSuffix(line, []byte{'\n'})) > ledgerLineMax {
			return from, ledgerError(file, from, errLedgerLong)
		}
		if errors.Is(err, io.EOF) {
			return from, nil
		}
		if err != nil {
			return from, ledgerError(file, from, pathless(err))
		}
		end := from + int64(len(line))
		if line = line[:len(line)-1]; !bytes.HasSuffix(line, []byte{ledgerTorn}) {
			if err := fn(from, end, line); err != nil {
				return from, err
			}
		}
		from = end
	}
}

// ledgerError is an error at a place of the ledger. It names the day file
// alone, never a path or a line's text.
func ledgerError(file string, at int64, err error) error {
	return fmt.Errorf("soak: ledger %s at %d: %w", file, at, err)
}

// ledgerIndexed is a line of the index of marks: a mark, and where its line
// in its day file starts.
type ledgerIndexed struct {
	Pos  Position `json:"pos"`
	Mark Mark     `json:"mark"`
}

// LastRunStart returns the last run-start mark that the index of marks
// holds, and the position of its line, where a new reading of the run
// starts. It checks the index against the line. With no run-start in the
// index, or no index, the error is fs.ErrNotExist.
func LastRunStart(dir string) (Mark, Position, error) {
	m, pos, err := ledgerLastStart(dir)
	if err != nil {
		return Mark{}, Position{}, fmt.Errorf("soak: read the index of marks: %w", err)
	}
	return m, pos, nil
}

func ledgerLastStart(dir string) (Mark, Position, error) {
	f, err := os.Open(filepath.Join(dir, ledgerDir, ledgerMarks))
	if err != nil {
		return Mark{}, Position{}, pathless(err)
	}
	defer func() { _ = f.Close() }()
	var last *ledgerIndexed
	_, err = ledgerLines(f, ledgerMarks, 0, func(at, _ int64, line []byte) error {
		var x ledgerIndexed
		if json.Unmarshal(line, &x) != nil {
			return ledgerError(ledgerMarks, at, errLedgerDecode)
		}
		if x.Mark.Kind == "run-start" {
			last = &x
		}
		return nil
	})
	if err != nil {
		return Mark{}, Position{}, err
	}
	if last == nil {
		return Mark{}, Position{}, fmt.Errorf("no run-start: %w", fs.ErrNotExist)
	}
	if !ledgerHolds(dir, *last) {
		return Mark{}, Position{}, errors.New("its last run-start is not where it says")
	}
	return last.Mark, last.Pos, nil
}

// ledgerHolds reports whether the line at an index line's position is its
// mark.
func ledgerHolds(dir string, x ledgerIndexed) bool {
	if !ledgerDay.MatchString(x.Pos.File) || x.Pos.Offset < 0 {
		return false
	}
	want, err := json.Marshal(x.Mark)
	if err != nil {
		return false
	}
	same, errOne := false, errors.New("one line is enough")
	_, _ = ledgerScanFile(dir, x.Pos.File, x.Pos.Offset, func(_ Position, r Record) error {
		if r.Mark != nil {
			got, err := json.Marshal(r.Mark)
			same = err == nil && bytes.Equal(got, want)
		}
		return errOne
	})
	return same
}

// AppendMark writes a mark from another process than the run's: its line in
// the day file first, then one in ledger/marks.jsonl that points at it. When
// g refuses the line, it returns ErrGuard and writes nothing.
func AppendMark(dir string, g *Guard, m Mark) error {
	return ledgerAppendMark(dir, g, m, time.Now, (*os.File).Write)
}

// ledgerAppendMark is AppendMark with its clock and the write of the index.
func ledgerAppendMark(dir string, g *Guard, m Mark, now func() time.Time, writeIndex func(*os.File, []byte) (int, error)) error {
	line, err := ledgerLine(Record{Kind: "mark", Mark: &m})
	if err != nil {
		return err
	}
	if err := g.Check(line); err != nil {
		return err
	}
	name := ledgerFileAt(now())
	day, err := ledgerOpen(dir, name)
	if err != nil {
		return err
	}
	defer func() { _ = day.Close() }()
	at, err := ledgerAppend(day, line, (*os.File).Write)
	if err != nil {
		return err
	}
	// The index must not outlive the line when the host loses its power.
	if err := day.Sync(); err != nil {
		return fmt.Errorf("soak: write the ledger: %w", pathless(err))
	}
	line, err = ledgerLine(ledgerIndexed{Pos: Position{File: name, Offset: at}, Mark: m})
	if err != nil {
		return err
	}
	index, err := ledgerOpen(dir, ledgerMarks)
	if err != nil {
		return err
	}
	defer func() { _ = index.Close() }()
	_, err = ledgerAppend(index, line, writeIndex)
	return err
}
