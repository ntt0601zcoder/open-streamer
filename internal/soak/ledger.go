package soak

import (
	"io"
	"time"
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
// appending, so other processes may append too.
type Ledger struct{}

// OpenLedger opens the ledger of a data directory for writing, its files
// with mode 0600. g reads every line before it is written. now is nil for
// time.Now.
func OpenLedger(dir string, g *Guard, now func() time.Time) (*Ledger, error) { panic(errPending) } // Task 4b

// Write appends one record. When the guard refuses its line it returns
// ErrGuard and writes a guard record in its place, and for a sample also the
// sample without Metrics, Streams and Children, so that the heartbeat stays.
func (l *Ledger) Write(r Record) error { panic(errPending) } // Task 4b

// Close closes the day file.
func (l *Ledger) Close() error { panic(errPending) } // Task 4b

// ScanLedger reads the ledger from a position, every day file in the order
// of their names, one line at a time, and calls fn with each record and the
// position after its line. It returns the position after the last whole
// line, from which the next call goes on.
func ScanLedger(dir string, from Position, fn func(Position, Record) error) (Position, error) { // Task 4b
	panic(errPending)
}

// scanLines is ScanLedger over one reader: its parameters are r, file, from
// and fn, and the first byte of r is at the offset from of file. A line may
// be 4 MiB long. A last line with no newline is a write in progress: it is
// not read, and the offset returned is before it.
func scanLines(_ io.Reader, _ string, _ int64, _ func(Position, Record) error) (int64, error) { // Task 4b
	panic(errPending)
}

// LastRunStart returns the last run-start mark that the index of marks
// holds, and the position of its line, where a new reading of the run
// starts. It checks the index against the line.
func LastRunStart(dir string) (Mark, Position, error) { panic(errPending) } // Task 4b

// AppendMark writes a mark from another process than the run's: its line in
// the day file first, then one in ledger/marks.jsonl that points at it. When
// g refuses the line, it returns ErrGuard and writes nothing.
func AppendMark(dir string, g *Guard, m Mark) error { panic(errPending) } // Task 4b
