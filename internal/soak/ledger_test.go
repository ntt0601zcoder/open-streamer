package soak

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// ltClock is a now that the test sets.
type ltClock struct{ at time.Time }

func (c *ltClock) now() time.Time { return c.at }

// ltOpen opens the ledger of dir at t0, with a guard that knows "fixture".
func ltOpen(t *testing.T, dir string) (*Ledger, *ltClock) {
	t.Helper()
	c := &ltClock{at: t0}
	l, err := OpenLedger(dir, NewGuard(InstallLayout().Paths(), "fixture"), c.now)
	require.NoError(t, err)
	t.Cleanup(func() { _ = l.Close() })
	return l, c
}

// ltScan reads the ledger from a position.
func ltScan(t *testing.T, dir string, from Position) ([]Record, Position) {
	t.Helper()
	var out []Record
	pos, err := ScanLedger(dir, from, func(p Position, r Record) error {
		require.True(t, p.File > from.File || p.Offset > from.Offset)
		out = append(out, r)
		return nil
	})
	require.NoError(t, err)
	return out, pos
}

// ltRead is the text of a file of the ledger.
func ltRead(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "ledger", name))
	require.NoError(t, err)
	return string(b)
}

// ltTear appends text to the day file of t0 as it is, with no newline.
func ltTear(t *testing.T, dir, text string) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, "ledger", "20261215.jsonl"), os.O_WRONLY|os.O_APPEND, 0)
	require.NoError(t, err)
	_, err = f.WriteString(text)
	require.NoError(t, err)
	require.NoError(t, f.Close())
}

func ltProgress(at time.Time, units uint64) Record {
	return rec(Progress{At: at, Row: "play-s-hls", Units: units})
}

// ltUnits are the Units of progress records.
func ltUnits(records []Record) []uint64 {
	out := make([]uint64, 0, len(records))
	for _, r := range records {
		out = append(out, r.Progress.Units)
	}
	return out
}

func TestLedgerDailyFiles(t *testing.T) {
	dir := t.TempDir()
	l, c := ltOpen(t, dir)
	before := time.Date(2026, 12, 15, 23, 59, 50, 0, time.UTC)
	c.at = before.In(time.FixedZone("", 7*3600)) // the 16th there, both times
	require.NoError(t, l.Write(rec(heartbeat(before))))

	late := Window{At: before.Add(-5 * time.Second), Dur: 20 * time.Second, Row: "conform-long"}
	c.at = c.at.Add(15 * time.Second)
	require.NoError(t, l.Write(rec(late)))

	for _, name := range []string{"20261215.jsonl", "20261216.jsonl"} {
		require.Equal(t, 1, strings.Count(ltRead(t, dir, name), "\n"), name)
		fi, err := os.Stat(filepath.Join(dir, "ledger", name))
		require.NoError(t, err)
		require.Equal(t, fs.FileMode(0o600), fi.Mode())
	}
	require.Contains(t, ltRead(t, dir, "20261216.jsonl"), `"k":"window"`, "the file follows the write, not the record")
	got, _ := ltScan(t, dir, Position{})
	require.Equal(t, []Record{rec(heartbeat(before)), rec(late)}, got)

	require.NoError(t, l.Close())
	require.NoError(t, l.Close())
	require.ErrorIs(t, l.Write(rec(late)), os.ErrClosed)
}

// TestLedgerConcurrentWrites: two goroutines share a ledger while its days
// turn.
func TestLedgerConcurrentWrites(t *testing.T) {
	dir := t.TempDir()
	var calls atomic.Int64
	l, err := OpenLedger(dir, NewGuard(nil), func() time.Time {
		return t0.Add(time.Duration(calls.Add(1)) * 12 * time.Hour)
	})
	require.NoError(t, err)
	const n = 100
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for i := range uint64(n) {
				assert.NoError(t, l.Write(ltProgress(t0, i)))
			}
		})
	}
	wg.Wait()
	require.NoError(t, l.Close())
	got, _ := ltScan(t, dir, Position{})
	require.Len(t, got, 2*n)
}

func TestLedgerRefusal(t *testing.T) {
	dir := t.TempDir()
	l, _ := ltOpen(t, dir)
	at := t0.Add(-time.Minute)

	require.ErrorIs(t, l.Write(rec(Event{At: at, Mono: 7, Row: "a fixture"})), ErrGuard)
	got, pos := ltScan(t, dir, Position{})
	require.Equal(t, []Record{rec(GuardHit{At: at, Mono: 7, Record: "event", Kinds: []string{"secret"}})}, got)

	// The heartbeat stays, without the fields that may hold the server's text.
	s := heartbeat(at)
	s.Metrics[`x{label="fixture"}`] = 1
	whole := s
	require.ErrorIs(t, l.Write(rec(&s)), ErrGuard)
	require.Equal(t, whole, s, "the caller's sample is unchanged")
	got, pos = ltScan(t, dir, pos)
	require.Len(t, got, 2)
	require.Equal(t, &GuardHit{At: at, Mono: s.Mono, Record: "sample", Kinds: []string{"secret"}}, got[0].Guard)
	s.Metrics, s.Streams, s.Children = nil, nil, nil
	require.Equal(t, &s, got[1].Sample)

	// A secret elsewhere in the sample leaves the guard record alone.
	s.Boot = "fixture"
	require.ErrorIs(t, l.Write(rec(s)), ErrGuard)
	got, _ = ltScan(t, dir, pos)
	require.Len(t, got, 1)
	require.Equal(t, "guard", got[0].Kind)
	require.NotContains(t, ltRead(t, dir, "20261215.jsonl"), "fixture")
}

func TestLedgerGuardHitTimes(t *testing.T) {
	for _, v := range []any{
		heartbeat(t0), Snapshot{At: t0, Mono: 3}, Progress{At: t0, Mono: 3}, Event{At: t0, Mono: 3}, Window{At: t0, Mono: 3},
	} {
		hit := ledgerHit(rec(v), []string{"secret"}, start)
		require.Equal(t, t0, hit.At)
		require.NotZero(t, hit.Mono)
	}
	hit := ledgerHit(rec(Scan{At: t0}), nil, start)
	require.Equal(t, GuardHit{At: t0, Record: "scan"}, hit)
	require.Equal(t, GuardHit{At: start}, ledgerHit(Record{}, nil, start), "a record with no time gets the write's")
}

// TestLedgerErrors: no error names a path or quotes a line.
func TestLedgerErrors(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "missing")
	_, err := OpenLedger(missing, NewGuard(nil), nil)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NotContains(t, err.Error(), dir)
	err = AppendMark(missing, NewGuard(nil), Mark{})
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NotContains(t, err.Error(), dir)
	_, err = ScanLedger(missing, Position{}, nil)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NotContains(t, err.Error(), dir)

	l, c := ltOpen(t, dir)
	require.Error(t, l.Write(Record{Finding: &Finding{Severity: 9}}), "it cannot be encoded")
	require.ErrorContains(t, l.Write(rec(Finding{Text: strings.Repeat("x", ledgerLineMax)})), "4 MiB")
	require.Empty(t, ltRead(t, dir, "20261215.jsonl"))

	require.NoError(t, os.Mkdir(filepath.Join(dir, "ledger", "20261216.jsonl"), 0o700))
	c.at = t0.Add(24 * time.Hour)
	err = l.Write(ltProgress(t0, 1))
	require.Error(t, err)
	require.NotContains(t, err.Error(), dir)
}

// TestLedgerTornLine: a line that a crash or a full disk cut short costs
// that line only.
func TestLedgerTornLine(t *testing.T) {
	dir := t.TempDir()
	l, _ := ltOpen(t, dir)
	require.NoError(t, l.Write(ltProgress(t0, 1)))
	_, before := ltScan(t, dir, Position{})

	l.write = func(f *os.File, b []byte) (int, error) {
		n, _ := f.Write(b[:len(b)/2])
		return n, syscall.ENOSPC
	}
	require.ErrorIs(t, l.Write(ltProgress(t0, 2)), syscall.ENOSPC)
	l.write = (*os.File).Write
	got, pos := ltScan(t, dir, before)
	require.Empty(t, got)
	require.Equal(t, before, pos, "it may still be in progress")

	require.NoError(t, l.Write(ltProgress(t0, 3)))
	got, pos = ltScan(t, dir, pos)
	require.Equal(t, []uint64{3}, ltUnits(got))

	// The process died, and the next one opens the same file.
	require.NoError(t, l.Close())
	ltTear(t, dir, `{"k":"progr`)
	l, _ = ltOpen(t, dir)
	require.NoError(t, l.Write(ltProgress(t0, 4)))
	got, _ = ltScan(t, dir, pos)
	require.Equal(t, []uint64{4}, ltUnits(got))

	// Another process's write that was only in progress is kept.
	ltTear(t, dir, "\x18\n")
	all, _ := ltScan(t, dir, Position{})
	require.Equal(t, []uint64{1, 3, 4}, ltUnits(all))
}

func TestScanLedgerTails(t *testing.T) {
	dir := t.TempDir()
	l, c := ltOpen(t, dir)
	got, pos := ltScan(t, dir, Position{})
	require.Empty(t, got)
	require.Equal(t, Position{}, pos)

	require.NoError(t, l.Write(ltProgress(t0, 1)))
	got, pos = ltScan(t, dir, pos)
	require.Len(t, got, 1)
	require.Equal(t, Position{"20261215.jsonl", int64(len(ltRead(t, dir, "20261215.jsonl")))}, pos)
	got, again := ltScan(t, dir, pos)
	require.Empty(t, got)
	require.Equal(t, pos, again)

	require.NoError(t, l.Write(ltProgress(t0, 2)))
	require.NoError(t, ledgerAppendMark(dir, l.guard, *mark("clock-start", t0).Mark, c.now, (*os.File).Write))
	got, pos = ltScan(t, dir, pos)
	require.Len(t, got, 2)
	require.Equal(t, mark("clock-start", t0), got[1])

	line, err := json.Marshal(ltProgress(t0, 3))
	require.NoError(t, err)
	ltTear(t, dir, string(line[:20]))
	got, again = ltScan(t, dir, pos)
	require.Empty(t, got)
	require.Equal(t, pos, again)
	ltTear(t, dir, string(line[20:]))
	got, again = ltScan(t, dir, pos)
	require.Empty(t, got, "whole but for its newline")
	require.Equal(t, pos, again)
	ltTear(t, dir, "\n")
	got, pos = ltScan(t, dir, pos)
	require.Equal(t, []uint64{3}, ltUnits(got))

	// The next day's file follows; a file that is no day's does not.
	c.at = t0.Add(24 * time.Hour)
	require.NoError(t, l.Write(ltProgress(t0, 4)))
	got, pos = ltScan(t, dir, pos)
	require.Equal(t, []uint64{4}, ltUnits(got))
	require.Equal(t, "20261216.jsonl", pos.File)

	// fn's error ends the scan, before the record it was given.
	boom := errors.New("boom")
	calls := 0
	at, err := ScanLedger(dir, Position{}, func(_ Position, r Record) error {
		if calls++; r.Mark != nil {
			return boom
		}
		return nil
	})
	require.Equal(t, boom, err)
	require.Equal(t, 3, calls)
	got, _ = ltScan(t, dir, at)
	require.Equal(t, "mark", got[0].Kind)

	// A position that the ledger does not have is no empty tail.
	_, err = ScanLedger(dir, Position{"20261216.jsonl", pos.Offset + 1}, nil)
	require.ErrorContains(t, err, "20261216.jsonl")
	_, err = ScanLedger(dir, Position{"20261214.jsonl", 5}, nil)
	require.ErrorContains(t, err, "20261214.jsonl")
}

// ltLines is a reader of n sample lines of 18 KB, with one line of long
// bytes before the line numbered mid. It holds one line at a time.
type ltLines struct {
	line, long []byte
	n, mid, i  int
	rest       []byte
}

func (g *ltLines) Read(p []byte) (int, error) {
	if len(g.rest) == 0 {
		switch {
		case g.i == g.n:
			return 0, io.EOF
		case g.i == g.mid && g.long != nil:
			g.rest, g.long = g.long, nil
		default:
			g.rest = g.line
			g.i++
		}
	}
	n := copy(p, g.rest)
	g.rest = g.rest[n:]
	return n, nil
}

// ltSampleLine is a sample's line of 18 KB, and ltLongLine a finding's of n
// bytes, each with its newline after that.
func ltSampleLine(t *testing.T) []byte {
	t.Helper()
	s := heartbeat(t0)
	for i := 0; ; i++ {
		b, err := json.Marshal(rec(s))
		require.NoError(t, err)
		if len(b) >= 18_000 {
			return append(b, '\n')
		}
		s.Metrics[fmt.Sprintf("openstreamer_track_frames_total{track=%d}", i)] = 1
	}
}

func ltLongLine(t *testing.T, n int) []byte {
	t.Helper()
	b, err := json.Marshal(rec(Finding{Text: "tail"}))
	require.NoError(t, err)
	return append(bytes.Replace(b, []byte("tail"), bytes.Repeat([]byte("x"), n-len(b)+4), 1), '\n')
}

func TestScanLedgerStreams(t *testing.T) {
	line := ltSampleLine(t)
	const lines = 2000
	const longLen = 4 << 20
	inUse := func() uint64 {
		runtime.GC()
		var m runtime.MemStats
		runtime.ReadMemStats(&m)
		return m.HeapInuse
	}
	var early, late uint64
	n, long := 0, 0
	end, err := scanLines(&ltLines{line: line, long: ltLongLine(t, longLen), n: lines, mid: lines / 2}, "20261215.jsonl", 100,
		func(p Position, r Record) error {
			require.Equal(t, "20261215.jsonl", p.File)
			if r.Finding != nil {
				long = len(r.Finding.Text)
				return nil
			}
			switch n++; n {
			case 100:
				early = inUse()
			case 1900:
				late = inUse()
			}
			return nil
		})
	require.NoError(t, err)
	require.Equal(t, lines, n)
	require.Greater(t, long, longLen-1000, "the line of 4 MiB decodes")
	require.Equal(t, int64(100+lines*len(line)+longLen+1), end)
	require.Less(t, int64(late)-int64(early), int64(8<<20))

	// A longer line is an error that names its place, whole or not.
	for _, cut := range []int{0, 1} {
		over := ltLongLine(t, longLen+1)
		r := io.MultiReader(bytes.NewReader(line), bytes.NewReader(over[:len(over)-cut]))
		end, err = scanLines(r, "20261215.jsonl", 100, func(Position, Record) error { return nil })
		require.Equal(t, int64(100+len(line)), end)
		require.ErrorContains(t, err, fmt.Sprintf("20261215.jsonl at %d", end))
		require.NotContains(t, err.Error(), "xxx")
	}
	end, err = scanLines(strings.NewReader(`{"k":"mark","Mark":{"At":"fixture"}}`+"\n"), "20261215.jsonl", 0, nil)
	require.Zero(t, end)
	require.ErrorContains(t, err, "20261215.jsonl at 0")
	require.NotContains(t, err.Error(), "fixture")
	_, err = scanLines(io.MultiReader(strings.NewReader("{"), ltFails{}), "20261215.jsonl", 0, nil)
	require.ErrorIs(t, err, syscall.EIO)

	// From the middle of the first of two files.
	dir := t.TempDir()
	l, c := ltOpen(t, dir)
	at := make([]Position, 0, 3)
	for i := range uint64(3) {
		require.NoError(t, l.Write(ltProgress(t0, i)))
		_, p := ltScan(t, dir, Position{})
		at = append(at, p)
	}
	c.at = t0.Add(24 * time.Hour)
	require.NoError(t, l.Write(ltProgress(t0, 3)))
	got, _ := ltScan(t, dir, at[0])
	require.Equal(t, []uint64{1, 2, 3}, ltUnits(got))
}

// ltFails is a reader of a disk that fails.
type ltFails struct{}

func (ltFails) Read([]byte) (int, error) { return 0, syscall.EIO }

func TestLastRunStart(t *testing.T) {
	dir := t.TempDir()
	_, _, err := LastRunStart(dir)
	require.ErrorIs(t, err, fs.ErrNotExist)
	require.NotContains(t, err.Error(), dir)

	l, c := ltOpen(t, dir)
	put := func(kind MarkKind, at time.Time) {
		t.Helper()
		c.at = at
		require.NoError(t, ledgerAppendMark(dir, l.guard, *mark(kind, at).Mark, c.now, (*os.File).Write))
	}
	put("resume", t0)
	_, _, err = LastRunStart(dir)
	require.ErrorIs(t, err, fs.ErrNotExist, "a run with no start")

	put("run-start", t0.Add(time.Hour))
	put("resume", t0.Add(2*time.Hour))
	put("clock-start", t0.Add(3*time.Hour))
	require.NoError(t, l.Write(ltProgress(c.at, 1)))
	second := t0.Add(25 * time.Hour)
	c.at = second
	require.NoError(t, l.Write(ltProgress(c.at, 2)))
	put("run-start", second)
	put("resume", second.Add(time.Hour))

	m, pos, err := LastRunStart(dir)
	require.NoError(t, err)
	require.Equal(t, *mark("run-start", second).Mark, m)
	require.Equal(t, "20261216.jsonl", pos.File)
	got, _ := ltScan(t, dir, pos)
	require.Len(t, got, 2)
	require.Equal(t, mark("run-start", second), got[0], "a scan from the position begins with the mark")
}

// TestAppendMarkWhole: marks from another process, while the ledger writes.
func TestAppendMarkWhole(t *testing.T) {
	dir := t.TempDir()
	g := NewGuard(nil)
	l, err := OpenLedger(dir, g, nil)
	require.NoError(t, err)
	const n = 50
	var wg sync.WaitGroup
	wg.Go(func() {
		for range n {
			assert.NoError(t, l.Write(rec(heartbeat(t0))))
		}
	})
	wg.Go(func() {
		for range n {
			assert.NoError(t, AppendMark(dir, g, *mark("run-start", t0).Mark))
		}
	})
	wg.Wait()
	require.NoError(t, l.Close())
	kinds := map[string]int{}
	got, _ := ltScan(t, dir, Position{})
	for _, r := range got {
		kinds[r.Kind]++
	}
	require.Equal(t, map[string]int{"sample": n, "mark": n}, kinds)
	_, _, err = LastRunStart(dir)
	require.NoError(t, err)
	fi, err := os.Stat(filepath.Join(dir, "ledger", "marks.jsonl"))
	require.NoError(t, err)
	require.Equal(t, fs.FileMode(0o600), fi.Mode())
}

// TestLedgerAppendOffset: the offset is that of the line, also when another
// process writes between the look at the file's end and the write.
func TestLedgerAppendOffset(t *testing.T) {
	dir := t.TempDir()
	ltOpen(t, dir)
	f, err := ledgerOpen(dir, "20261215.jsonl")
	require.NoError(t, err)
	defer func() { _ = f.Close() }()
	at, err := ledgerAppend(f, []byte(`"mine"`), func(f *os.File, b []byte) (int, error) {
		ltTear(t, dir, `"another's"`+"\n")
		return f.Write(b)
	})
	require.NoError(t, err)
	require.Equal(t, `"mine"`+"\n", ltRead(t, dir, "20261215.jsonl")[at:])
}

func TestAppendMarkOrder(t *testing.T) {
	dir := t.TempDir()
	l, c := ltOpen(t, dir)
	require.NoError(t, l.Write(ltProgress(t0, 1)))
	first, second := *mark("run-start", t0).Mark, *mark("run-start", t0.Add(time.Minute)).Mark

	var atIndex string
	require.NoError(t, ledgerAppendMark(dir, l.guard, first, c.now, func(f *os.File, b []byte) (int, error) {
		atIndex = ltRead(t, dir, "20261215.jsonl")
		return f.Write(b)
	}))
	require.Equal(t, 1, strings.Count(atIndex, `"run-start"`), "the day file has the line before the index")
	m, pos, err := LastRunStart(dir)
	require.NoError(t, err)
	require.Equal(t, first, m)
	require.True(t, strings.HasPrefix(ltRead(t, dir, pos.File)[pos.Offset:], `{"k":"mark"`))

	// The index write fails: the day file has the mark, the index has not.
	err = ledgerAppendMark(dir, l.guard, second, c.now, func(*os.File, []byte) (int, error) { return 0, syscall.ENOSPC })
	require.ErrorIs(t, err, syscall.ENOSPC)
	got, _ := ltScan(t, dir, Position{})
	require.Equal(t, rec(second), got[len(got)-1])
	m, again, err := LastRunStart(dir)
	require.NoError(t, err)
	require.Equal(t, first, m)
	require.Equal(t, pos, again)

	// A refused mark changes neither file.
	day, index := ltRead(t, dir, "20261215.jsonl"), ltRead(t, dir, "marks.jsonl")
	refused := second
	refused.Reason = "fixture"
	require.ErrorIs(t, ledgerAppendMark(dir, l.guard, refused, c.now, (*os.File).Write), ErrGuard)
	require.Equal(t, day, ltRead(t, dir, "20261215.jsonl"))
	require.Equal(t, index, ltRead(t, dir, "marks.jsonl"))

	// An index that points at something else is an error, never a mark.
	for name, p := range map[string]Position{
		"another record":    {"20261215.jsonl", 0},
		"no line's start":   {"20261215.jsonl", pos.Offset + 1},
		"past the end":      {"20261215.jsonl", int64(len(day))},
		"no such day":       {"20261214.jsonl", 0},
		"no day of its own": {"../ledger/20261215.jsonl", pos.Offset},
	} {
		b, err := json.Marshal(ledgerIndexed{Pos: p, Mark: first})
		require.NoError(t, err)
		require.NoError(t, os.WriteFile(filepath.Join(dir, "ledger", "marks.jsonl"), append(b, '\n'), 0o600))
		_, _, err = LastRunStart(dir)
		require.ErrorContains(t, err, "the index of marks", name)
		require.NotErrorIs(t, err, fs.ErrNotExist, name)
		require.NotContains(t, err.Error(), dir, name)
	}
	require.NoError(t, os.WriteFile(filepath.Join(dir, "ledger", "marks.jsonl"), []byte("fixture\n"), 0o600))
	_, _, err = LastRunStart(dir)
	require.ErrorContains(t, err, "the index of marks")
	require.NotContains(t, err.Error(), "fixture")
}
