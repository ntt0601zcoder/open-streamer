package sample_test

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/redact"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

// scan is one Scan, by place, with both journals.
func scan(t *testing.T, handlers map[string]http.HandlerFunc, ex *fakeExec) (map[string]soak.Scan, *soaktest.API) {
	t.Helper()
	api := soaktest.NewAPI(t, handlers)
	o := fixtureOptions(api.URL, 5*time.Second)
	o.Exec, o.ToolUnit = ex.run, "osv2-soak"
	out := map[string]soak.Scan{}
	words := soak.Words()
	list := sample.New(o).Scan(context.Background())
	for _, sc := range list {
		require.Contains(t, words, sc.Where)
		require.WithinDuration(t, time.Now(), sc.At, 10*time.Second)
		out[sc.Where] = sc
	}
	require.Len(t, list, 8)
	require.Len(t, out, 8)
	return out, api
}

func TestScanCountsNotText(t *testing.T) {
	line := `{"level":"info","msg":"opened ` + canary + `"}`
	got, _ := scan(t, cleanAPI(), &fakeExec{journals: map[string]string{"scan.cursor": entry(t, line, nil) + entry(t, "clean", nil)}})
	j := got["journal"]
	require.Equal(t, map[string]int{"secret": 1}, j.Kinds)
	require.Equal(t, int64(len(line)+5), j.Bytes)
	require.False(t, j.Blind)
	text := asJSON(t, j)
	for _, part := range []string{canary, "opened", "level", "info"} {
		require.NotContains(t, text, part)
	}
}

func TestScanUsesEditorForConfig(t *testing.T) {
	got, api := scan(t, cleanAPI(), &fakeExec{})
	for where, sc := range got {
		require.False(t, sc.Blind, where)
	}
	requests := api.Requests()
	paths := make([]string, 0, len(requests))
	for _, r := range requests {
		want := soaktest.Viewer.Name
		if r.Path == "/api/v1/config" {
			want = soaktest.Editor.Name
		}
		require.Equal(t, want, r.User, r.Path)
		require.Equal(t, http.StatusOK, r.Status, r.Path)
		paths = append(paths, r.Path)
	}
	slices.Sort(paths)
	require.Equal(t, []string{"/api/v1/config", "/api/v1/policies", "/api/v1/sessions", "/api/v1/status", "/api/v1/streams", "/metrics"}, paths)
	require.Equal(t, int64(len(soaktest.Body("config.yaml"))), got["config"].Bytes)
}

func TestScanConfigAllowsLayoutOnly(t *testing.T) {
	clean := strings.ReplaceAll(string(soaktest.Body("config.yaml")), "/opt/fixture", soak.InstallLayout().StateDir)
	got, _ := scan(t, with(cleanAPI(), "GET /api/v1/config", answer(clean)), &fakeExec{})
	require.Empty(t, got["config"].Kinds)
	got, _ = scan(t, with(cleanAPI(), "GET /api/v1/streams", answer(clean)), &fakeExec{})
	require.Equal(t, map[string]int{"layout-path": 1}, got["streams"].Kinds) // of the config alone

	hash := "pbkdf2-sha256$600000$" + strings.Repeat("A", 22) + "$" + strings.Repeat("B", 43)
	hashed := strings.Replace(clean, "password: "+redact.Mask, "password: "+hash, 1)
	got, _ = scan(t, with(cleanAPI(), "GET /api/v1/config", answer(hashed)), &fakeExec{})
	require.Equal(t, map[string]int{"pbkdf2-hash": 1}, got["config"].Kinds)
}

func TestScanBlindJournal(t *testing.T) {
	got, _ := scan(t, with(cleanAPI(), "GET /api/v1/policies", nil), &fakeExec{fails: map[string]error{"journalctl": errors.New("quoted-text")}})
	for where, sc := range got {
		require.Equal(t, slices.Contains([]string{"journal", "tool-journal", "policies"}, where), sc.Blind, where)
		require.Empty(t, sc.Kinds, where)
		require.Equal(t, sc.Blind, sc.Bytes == 0, where)
	}
	// An entry that cannot be read may hold anything; the others are searched.
	got, _ = scan(t, cleanAPI(), &fakeExec{journals: map[string]string{"scan.cursor": "{\n" + entry(t, canary, nil)}})
	require.True(t, got["journal"].Blind)
	require.Equal(t, map[string]int{"secret": 1}, got["journal"].Kinds)
}

// TestScanJournalBacklog searches a journal that no single read can, to its
// end: after a gap the scan is late, and never blind for good.
func TestScanJournalBacklog(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	fill := func(n int) []string {
		return append(slices.Repeat([]string{entry(t, "clean", nil)}, n-1), entry(t, canary, nil))
	}
	run := func(ex *backlog) []soak.Scan {
		o := fixtureOptions(api.URL, 5*time.Second)
		o.Exec, o.ToolUnit = ex.run, "osv2-soak"
		out := sample.New(o).Scan(context.Background())
		require.Equal(t, "journal", out[0].Where)
		require.Equal(t, "tool-journal", out[1].Where)
		return out
	}
	ex := &backlog{left: map[string][]string{"scan.cursor": fill(2*batch + 5), "tool-scan.cursor": fill(batch)}}
	got := run(ex)
	for i, n := range []int{2*batch + 5, batch} {
		require.False(t, got[i].Blind, i)
		require.Equal(t, map[string]int{"secret": 1}, got[i].Kinds, i)
		require.Equal(t, int64(5*(n-1)+len(canary)), got[i].Bytes, i)
	}
	require.Len(t, ex.deadlines, 3+2) // a whole batch may be the last one
	for i := range ex.deadlines[1:] {
		require.True(t, ex.deadlines[i+1].After(ex.deadlines[i]), "each read has a Timeout of its own")
	}

	// A read that fails half way: what came before it was searched, and the
	// rest is the next scan's.
	ex = &backlog{left: map[string][]string{"scan.cursor": append(fill(batch), fill(batch)...)}, fail: 2}
	got = run(ex)
	require.True(t, got[0].Blind)
	require.Equal(t, map[string]int{"secret": 1}, got[0].Kinds)
	got = run(ex)
	require.False(t, got[0].Blind)
	require.Equal(t, map[string]int{"secret": 1}, got[0].Kinds)

	// An entry that cannot be read does not end the search.
	ex = &backlog{left: map[string][]string{"scan.cursor": append([]string{"{\n"}, fill(batch)...)}}
	got = run(ex)
	require.True(t, got[0].Blind)
	require.Equal(t, map[string]int{"secret": 1}, got[0].Kinds)
}

func TestScanCleanServerFindsNothing(t *testing.T) {
	var journal strings.Builder
	for _, u := range []string{
		"rtsp://soak-mtx:" + canary + "@127.0.0.1:28554/soak-rtsp", "srt://127.0.0.1:29000?mode=listener&passphrase=" + canary,
		"rtmp://127.0.0.1:21945/live/soak-push?user=soak-pub&pass=" + canary, "http://127.0.0.1:28080/live/abr-sw/index.m3u8?token=" + canary,
	} {
		journal.WriteString(entry(t, asJSON(t, map[string]string{"level": "WARN", "msg": "input failed", "url": redact.URL(u)}), nil))
	}
	for _, e := range []string{"token: expired", "auth: no credentials", "sessions: kicked"} {
		journal.WriteString(entry(t, asJSON(t, map[string]string{"level": "INFO", "msg": "refused", "error": e}), nil))
	}
	got, _ := scan(t, cleanAPI(), &fakeExec{journals: map[string]string{"scan.cursor": journal.String(), "tool-scan.cursor": journal.String()}})
	for where, sc := range got {
		require.Empty(t, sc.Kinds, where)
		require.False(t, sc.Blind, where)
		require.NotZero(t, sc.Bytes, where)
	}
}

func TestScanMessageOnly(t *testing.T) {
	journal := func(text string) map[string]int {
		got, _ := scan(t, cleanAPI(), &fakeExec{journals: map[string]string{"scan.cursor": text}})
		return got["journal"].Kinds
	}
	require.Equal(t, map[string]int{"secret": 1}, journal(entry(t, "with "+canary, nil)))
	require.Empty(t, journal(entry(t, "without", map[string]any{"_CMDLINE": "openstreamer " + canary})))
}

func TestScanToolJournal(t *testing.T) {
	tool := map[string]any{"_COMM": "ossoak", "_SYSTEMD_USER_UNIT": "osv2-soak.service"}
	started := entry(t, "Started osv2-soak.service - /home/someone/bin/ossoak run -data /home/someone/data.",
		map[string]any{"_TRANSPORT": "journal", "_COMM": "systemd", "_SYSTEMD_USER_UNIT": "init.scope"})
	ex := &fakeExec{journals: map[string]string{"tool-scan.cursor": started + entry(t, "ossoak: "+canary, tool)}}
	got, _ := scan(t, cleanAPI(), ex)
	require.Equal(t, map[string]int{"secret": 1}, got["tool-journal"].Kinds)
	require.Empty(t, got["journal"].Kinds)
	i := slices.IndexFunc(ex.calls("journalctl"), func(c []string) bool { return hasArgs(c, "--user", "-u", "osv2-soak") })
	require.GreaterOrEqual(t, i, 0)
	require.Equal(t, filepath.Join("state", "tool-scan.cursor"), cursorOf(ex.calls("journalctl")[i]))

	got, _ = scan(t, cleanAPI(), &fakeExec{journals: map[string]string{"tool-scan.cursor": started}})
	require.Empty(t, got["tool-journal"].Kinds)
	require.False(t, got["tool-journal"].Blind)
}
