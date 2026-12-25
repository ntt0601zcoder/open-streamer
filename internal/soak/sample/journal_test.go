package sample_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// takeJournal is a heartbeat whose journal read gives text.
func takeJournal(t *testing.T, ex *fakeExec, text string) soak.Sample {
	t.Helper()
	api := soaktest.NewAPI(t, cleanAPI())
	ex.journals = map[string]string{"journal.cursor": text}
	o := fixtureOptions(api.URL, 5*time.Second)
	o.Exec = ex.run
	return sample.New(o).Take(context.Background(), time.Now())
}

func TestJournalCursor(t *testing.T) {
	ex := &fakeExec{}
	got := takeJournal(t, ex, entry(t, "1234567", nil)+
		entry(t, "a crash's last line", map[string]any{"_COMM": nil})+
		entry(t, "Started openstreamer.service.", map[string]any{"_TRANSPORT": "journal", "_COMM": "systemd"})+
		entry(t, nil, map[string]any{"_TRANSPORT": "journal"})+ // none of the unit's
		entry(t, []int{0x1b, '[', 'm'}, nil)+ // what is no text comes as its bytes
		entry(t, []string{"ab", "c"}, nil)) // and a field given twice as both
	require.Empty(t, got.JournalErr)
	require.Equal(t, int64(7+19+3+4), got.LogBytes)
	require.Zero(t, got.LogSuppressed)
	calls := ex.calls("journalctl")
	require.Len(t, calls, 1)
	require.Equal(t, filepath.Join("state", "journal.cursor"), cursorOf(calls[0]))
	require.True(t, hasArgs(calls[0], "-u", "openstreamer", "-o", "json"))
	require.Contains(t, calls[0], "--all") // without it a long message is null
	require.False(t, hasArgs(calls[0], "--user"))
	for _, a := range calls[0] {
		require.NotContains(t, a, "--since")
		require.NotContains(t, a, "_COMM")
	}

	got = takeJournal(t, &fakeExec{fails: map[string]error{"journalctl": errors.New("quoted-text")}}, "")
	require.Equal(t, "other", got.JournalErr)
	require.Zero(t, got.LogBytes)

	// What can be read counts: the cursor is past it.
	for _, bad := range []string{"-- No entries --\n", entry(t, nil, nil), entry(t, 5, nil), entry(t, []any{true}, nil)} {
		got = takeJournal(t, &fakeExec{}, bad+entry(t, "1234567", nil))
		require.Equal(t, "parse", got.JournalErr)
		require.Equal(t, int64(7), got.LogBytes)
	}
}

// journalctl is a journal of a unit as journalctl reads it: with a cursor
// file the entries after its cursor, which it then moves, and with --since
// those from a time on. It refuses the two together, as systemd 259 does.
type journalctl struct {
	fakeExec
	t       *testing.T
	entries []string // the i-th was written i seconds after journalStart
}

var journalStart = time.Unix(1798000000, 0)

func (j *journalctl) add(n int) {
	for range n {
		i := len(j.entries)
		j.entries = append(j.entries, entry(j.t, "1234567", map[string]any{"__CURSOR": "s=0a1b;i=" + strconv.Itoa(i)}))
	}
}

func (j *journalctl) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name != "journalctl" {
		return j.fakeExec.run(ctx, name, args...)
	}
	j.Record(append([]string{name}, args...))
	from, file := 0, cursorOf(args)
	for _, a := range args {
		if since, ok := strings.CutPrefix(a, "--since=@"); ok {
			sec, err := strconv.ParseInt(since, 10, 64)
			if err != nil || file != "" {
				return nil, errors.New("exit status 1")
			}
			from = max(0, int(sec-journalStart.Unix()))
		}
	}
	if file != "" {
		if b, err := os.ReadFile(file); err == nil {
			i, err := strconv.Atoi(strings.TrimPrefix(strings.TrimSpace(string(b)), "s=0a1b;i="))
			if err != nil {
				return nil, errors.New("exit status 1")
			}
			from = i + 1
		}
	}
	out := j.entries[min(from, len(j.entries)):]
	out = out[:min(batch, len(out))]
	if file != "" && len(out) > 0 {
		must(j.t, os.WriteFile(file, []byte("s=0a1b;i="+strconv.Itoa(from+len(out)-1)+"\n"), 0o600))
	}
	return []byte(strings.Join(out, "")), nil
}

// TestJournalSince: with no cursor file, a journal is read from the start of
// the data directory's first run on, whatever it holds of a run before it,
// and each reader goes on from there.
func TestJournalSince(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	ex := &journalctl{t: t}
	ex.add(100) // of another run
	o := fixtureOptions(api.URL, 5*time.Second)
	o.Exec, o.ToolUnit, o.StateDir = ex.run, "osv2-soak", t.TempDir()
	o.Since = journalStart.Add(100*time.Second + time.Millisecond)
	take := func() int64 {
		got := sample.New(o).Take(context.Background(), time.Now()) // as after a restart of the tool
		require.Empty(t, got.JournalErr)
		return got.LogBytes / 7
	}
	scans := func() (out [2]int64) {
		for i, sc := range sample.New(o).Scan(context.Background())[:2] {
			require.False(t, sc.Blind, sc.Where)
			out[i] = sc.Bytes / 7
		}
		return out
	}
	require.Zero(t, take(), "the unit has written nothing yet")
	ex.add(3)
	require.EqualValues(t, 3, take())
	require.Zero(t, take())
	require.Equal(t, [2]int64{3, 3}, scans())
	ex.add(batch + 2)
	require.EqualValues(t, batch, take())
	require.EqualValues(t, 2, take())
	require.Equal(t, [2]int64{batch + 2, batch + 2}, scans())
	require.Equal(t, [2]int64{}, scans())

	// Where the cursor cannot be kept, the same entries would be read again.
	o.StateDir = filepath.Join(o.StateDir, "gone")
	got := sample.New(o).Take(context.Background(), time.Now())
	require.Equal(t, "unreadable", got.JournalErr)
	require.Zero(t, got.LogBytes)

	// Nor can entries that name no cursor be told from new ones.
	ex.entries = append(ex.entries[:100:100], entry(t, "1234567", map[string]any{"__CURSOR": ""}))
	o.StateDir = t.TempDir()
	got = sample.New(o).Take(context.Background(), time.Now())
	require.Equal(t, "parse", got.JournalErr)
	require.Zero(t, got.LogBytes)
}

// batch is how many entries one read of a journal may ask for.
const batch = 10000

// backlog is a journalctl whose journals hold more than one read has the time
// for: a read of no more than batch entries gives the next ones and moves its
// cursor, and any other is killed and moves nothing.
type backlog struct {
	fakeExec
	mu        sync.Mutex
	left      map[string][]string // the entries, by the cursor file's base name
	fail      int                 // the read of a journal that fails, from 1; 0 is none
	deadlines []time.Time
}

func (b *backlog) run(ctx context.Context, name string, args ...string) ([]byte, error) {
	if name != "journalctl" {
		return b.fakeExec.run(ctx, name, args...)
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.Record(append([]string{name}, args...))
	deadline, _ := ctx.Deadline()
	b.deadlines = append(b.deadlines, deadline)
	n := 0
	if i := slices.Index(args, "-n"); i >= 0 && i+1 < len(args) {
		if oldest, ok := strings.CutPrefix(args[i+1], "+"); ok { // without the sign: the newest
			n, _ = strconv.Atoi(oldest)
		}
	}
	if n < 1 || n > batch || len(b.deadlines) == b.fail {
		return nil, context.DeadlineExceeded
	}
	cursor := filepath.Base(cursorOf(args))
	n = min(n, len(b.left[cursor]))
	out := strings.Join(b.left[cursor][:n], "")
	b.left[cursor] = b.left[cursor][n:]
	return []byte(out), nil
}

// TestJournalBacklog reads a journal that no single read can: a heartbeat
// takes a part and the next ones the rest, so it is behind and never blind.
func TestJournalBacklog(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	ex := &backlog{left: map[string][]string{"journal.cursor": slices.Repeat([]string{entry(t, "1234567", nil)}, 2*batch+5)}}
	o := fixtureOptions(api.URL, 5*time.Second)
	o.Exec = ex.run
	s := sample.New(o)
	for i, want := range []int64{7 * batch, 7 * batch, 7 * 5, 0} {
		got := s.Take(context.Background(), time.Now())
		require.Empty(t, got.JournalErr, i)
		require.Equal(t, want, got.LogBytes, i)
		require.Len(t, ex.calls("journalctl"), i+1)
	}
	// An entry's other fields are most of its size, and of the time to read it.
	require.Contains(t, ex.calls("journalctl")[0], "--output-fields=MESSAGE,_TRANSPORT")
}

func TestJournalSuppressed(t *testing.T) {
	driver := map[string]any{"_TRANSPORT": "driver", "_COMM": "systemd-journal"}
	got := takeJournal(t, &fakeExec{}, entry(t, "Suppressed 120 messages from openstreamer.service", driver)+
		entry(t, "Suppressed 3 messages from openstreamer.service", driver)+
		entry(t, "Suppressed 5000 messages from a server that says so itself", nil))
	require.Empty(t, got.JournalErr)
	require.Equal(t, int64(123), got.LogSuppressed)
	require.Equal(t, int64(58), got.LogBytes)
}
