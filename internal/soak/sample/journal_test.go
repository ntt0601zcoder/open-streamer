package sample_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/internal/soak/soaktest"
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
