package e2e

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync/avdash"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/conform"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/control"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/player"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/transcode/transcodetest"
	dashmpd "github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

// The soak's own tool against a real server: a short run of every row that
// an in-process server can show, one failure restart, and the measure of
// sound against picture on real ffmpeg.

const (
	// soakStalled is the source that the short soak stops, soakStalledRow the
	// player of its stream, and soakStall how long it stays stopped.
	soakStalled    = "src-rtp"
	soakStalledRow = "out-rtsp-udp"
	soakStall      = 30 * time.Second
	// soakQuiet is how long the run goes on once the stopped source is back.
	soakQuiet = 40 * time.Second
	// soakSetup bounds the wait for the run's setup, and soakFree the wait
	// for a time at which the stall can be planted.
	soakSetup = 3 * time.Minute
	soakFree  = 9 * time.Minute
	// soakSpeed is the speed of the run's cadences.
	soakSpeed = 240
	// soakClear is how long after the stall begins no operation may be due on
	// its stream: the stall, the player's way back, and the judge's finding.
	soakClear = 75 * time.Second
)

// soakHostBounds grade the soak's host and a server process of its own.
// Here the host is a CI runner with a small disk, and the process sampled is
// the whole test binary under the race detector.
var soakHostBounds = []string{"disk-free", "rss", "fds", "cpu"}

// soakShortRows are the rows that the short soak must have a record of,
// written out by hand from the Rows table: a row that drops out of the run
// fails the test.
var soakShortRows = []string{
	"in-rtmp", "in-rtmps", "in-srt-caller", "in-udp", "in-rtp", "in-httpts", "in-vod",

	"out-hls-ts", "out-hls-cmaf", "out-dash", "out-httpts", "out-rtmp", "out-rtsp", "out-srt", "out-rtsp-udp",
	"out-srt-pass", "out-https", "out-rtmps", "out-rtsps", "play-s-srtl", "play-s-vod", "play-s-udp", "play-s-httpts",

	"webhook-http", "webhook-file", "event-feed", "sessions", "auth", "policy",

	"edit-outputs", "edit-timeout", "config-put", "reload", "stream-churn", "runtime-churn", "churn-players",
	"conform-long", "docs", "console-read",

	"heartbeat", "process", "children", "series", "disk", "host", "clock", "tool", "snapshot", "secret-scan",

	// The cases added on 2026-12-23.
	"sign-in", "sign-ins", "sign-in-revoke", "edit-meta", "restart-stream", "player-limit", "listener-move",
	"out-srt-long",
}

// soakShortRowsABR are the rows that need the transcoder.
var soakShortRowsABR = []string{
	"in-srt-listener", "out-abr-sw", "play-abr-churn", "play-s-tpl", "thumbnail", "watermark", "play-token",
	"edit-live", "edit-rebuild", "template-rebuild", "session-kick",

	"abr-loop", "play-abr-loop", "dvr-ladder",
}

// soakShortWords are answers that the short soak must have got, each at
// least once: a row, and the word that an event of it both expected and
// got. They are those of the cases added on 2026-12-23.
//
// player-limit's are in soakShortWordsFill.
var soakShortWords = [][2]string{
	{"sign-in", "admitted"},
	{"sign-in", "signed-out"},
	{"sign-ins", "admitted"},
	{"sign-ins", "unknown"},
	{"sign-ins", "bounded"},
	{"sign-in-revoke", "revoked"},
	{"sign-in-revoke", "admitted"},
	{"edit-meta", "metadata"},
	{"restart-stream", "restarted"},
	{"restart-stream", "running"},
	{"listener-move", "open"},
	{"listener-move", "closed"},
	// No journal is read without a unit, so the two checks of the lines that
	// log-level leaves in it are recorded as skipped. Its edits are made.
	{"log-level", "warn"},
	{"log-level", "info"},
	{"log-level", "skipped"},
}

// soakShortWordsABR are those that need the transcoder: the recording of
// abr-loop holds its first rendition alone, and no more than its span.
var soakShortWordsABR = [][2]string{{"dvr-ladder", "first"}, {"dvr-ladder", "bounded"}}

// soakShortWordsFill are player-limit's: its 48 players of one stream all
// let in, and the next one refused for the limit. They are not asked for
// with the race detector and the transcoder together. The 48 SRT sessions,
// whose server is in the same process, and two ladders beside them are then
// more than a small machine carries: sessions end for want of processor
// time, and the player over the limit finds room. The row runs all the same,
// and leaves its record.
var soakShortWordsFill = [][2]string{{"player-limit", "admitted"}, {"player-limit", "limit"}}

// soakRace reports whether this binary was built with the race detector.
func soakRace() bool {
	info, ok := debug.ReadBuildInfo()
	return ok && slices.ContainsFunc(info.Settings, func(s debug.BuildSetting) bool { return s.Key == "-race" && s.Value == "true" })
}

// soakStacks is where the goroutines of the soak's tool stand, by function
// names alone: what a run that its watchdog ended was waiting in.
func soakStacks() string {
	buf := make([]byte, 8<<20)
	buf = buf[:runtime.Stack(buf, true)]
	counts := map[string]int{}
	for _, g := range strings.Split(string(buf), "\n\n") {
		if !strings.Contains(g, "/internal/soak.") && !strings.Contains(g, "/internal/soak/sample.") && !strings.Contains(g, ".heartbeats(") {
			continue
		}
		var names []string
		for i, line := range strings.Split(g, "\n") {
			if i == 0 || strings.HasPrefix(line, "\t") {
				continue // the goroutine's number and state, or a file's path
			}
			if at := strings.LastIndex(line, "("); at > 0 {
				line = line[:at]
			}
			names = append(names, line)
		}
		counts[strings.Join(names, " < ")]++
	}
	var b strings.Builder
	for _, stack := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(&b, "%d: %s\n", counts[stack], stack)
	}
	return b.String()
}

// soakStopper is the runner of the short soak: the host's ffmpeg, and a
// source that it stops and refuses to start again for a while.
type soakStopper struct {
	load.Runner

	mu      sync.Mutex
	procs   map[string]load.Proc
	refused map[string]time.Time // until when a name is not started
	back    map[string]chan struct{}
}

func newSoakStopper(r load.Runner) *soakStopper {
	return &soakStopper{Runner: r, procs: map[string]load.Proc{}, refused: map[string]time.Time{}, back: map[string]chan struct{}{}}
}

// Start is load.Runner's.
func (s *soakStopper) Start(ctx context.Context, spec load.Spec) (load.Proc, error) {
	s.mu.Lock()
	until, held := s.refused[spec.Name]
	s.mu.Unlock()
	if held && time.Now().Before(until) {
		return nil, errors.New("e2e: the source is held stopped")
	}
	p, err := s.Runner.Start(ctx, spec)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.procs[spec.Name] = p
	if held {
		delete(s.refused, spec.Name)
		close(s.back[spec.Name])
	}
	return p, nil
}

// stall stops the source name and refuses to start it again for d. The
// channel is closed once it was started again.
func (s *soakStopper) stall(ctx context.Context, name string, d time.Duration) (<-chan struct{}, error) {
	s.mu.Lock()
	p := s.procs[name]
	back := make(chan struct{})
	s.refused[name], s.back[name] = time.Now().Add(d), back
	s.mu.Unlock()
	if p == nil {
		return nil, errors.New("e2e: the source never started")
	}
	return back, p.Stop(ctx)
}

// soakAwait waits until a stream runs, for a minute at most: the run goes on
// without it, and shows what it lacked.
func soakAwait(ctx context.Context, m *harness, name string) {
	limit, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for limit.Err() == nil {
		if st, ok := m.srv.Manager().Status(name); ok && st.State == "running" {
			return
		}
		select {
		case <-limit.Done():
		case <-time.After(50 * time.Millisecond):
		}
	}
}

// soakPorts are free ports for every listener of a soak.
func soakPorts(t *testing.T) soak.Ports {
	t.Helper()
	tcp, udp := func() int { return freeTCPPort(t) }, func() int { return freeUDPPort(t) }
	return soak.Ports{
		HTTP: tcp(), HTTPS: tcp(), API: tcp(), APITLS: tcp(), RTMP: tcp(), RTMPS: tcp(), RTSP: tcp(), RTSPS: tcp(),
		SRT: udp(), RTMPListen: tcp(), LadderSRT: udp(), UDP: udp(), RTP: udp(), RTPRTCP: udp(),
		SRTListener: udp(), SRTCallerTarget: udp(), MTXRTSP: tcp(), MTXRTMP: tcp(), MTXHLS: tcp(), Hooks: tcp(), Spare: tcp(),
	}
}

// soakTrusting is a client that trusts the CA of a soak's data directory.
func soakTrusting(t *testing.T, dir string) *http.Client {
	t.Helper()
	ca, err := os.ReadFile(filepath.Join(dir, "tls", "ca.pem"))
	require.NoError(t, e2ePathless(err))
	pool := x509.NewCertPool()
	require.True(t, pool.AppendCertsFromPEM(ca))
	return &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}}
}

// soakTranscoder gives the server of a soak its transcoder: the layout's
// config names a link to the bundle's binary, inside the state directory, so
// that the config holds no path outside the layout.
func soakTranscoder(t *testing.T, p soak.Plan, binary string) {
	t.Helper()
	real, err := filepath.Abs(binary)
	require.NoError(t, e2ePathless(err))
	link := filepath.Join(p.Layout.StateDir, "ostranscoder")
	require.NoError(t, e2ePathless(os.Symlink(real, link)))
	text, err := os.ReadFile(p.Layout.ConfigFile)
	require.NoError(t, e2ePathless(err))
	// The text holds password hashes, so no assertion here prints it.
	const unset = "\n  transcoder:\n    binary: \"\"\n"
	require.Equal(t, 1, strings.Count(string(text), unset), "the config names one transcoder, unset")
	edited := strings.Replace(string(text), unset, "\n  transcoder:\n    binary: "+strconv.Quote(link)+"\n", 1)
	require.NoError(t, e2ePathless(os.WriteFile(p.Layout.ConfigFile, []byte(edited), 0o600)))
}

// soakLedger is every record of a soak's ledger, in the order of its lines.
func soakLedger(t *testing.T, dir string) []soak.Record {
	t.Helper()
	var out []soak.Record
	_, err := soak.ScanLedger(dir, soak.Position{}, func(_ soak.Position, r soak.Record) error {
		out = append(out, r)
		return nil
	})
	require.NoError(t, err)
	return out
}

// soakMark is the time of the first mark of a kind, and false without one.
func soakMark(records []soak.Record, kind soak.MarkKind) (time.Time, bool) {
	for _, r := range records {
		if r.Mark != nil && r.Mark.Kind == kind {
			return r.Mark.At, true
		}
	}
	return time.Time{}, false
}

// soakRunning reports whether a heartbeat shows every one of streams
// running.
func soakRunning(s *soak.Sample, streams []string) bool {
	if s.APIErr != "" || len(streams) == 0 {
		return false
	}
	for _, name := range streams {
		if !slices.ContainsFunc(s.Streams, func(st soak.StreamState) bool { return st.Name == name && st.State == "running" }) {
			return false
		}
	}
	return true
}

// soakSeen counts the records of each row, as the soak's evidence reads
// them: a player's report in which its units have risen, a heartbeat that
// read a measure row's fields or shows an input row's streams running, an
// event or a window of the row, a snapshot, a scan.
func soakSeen(p soak.Plan, records []soak.Record) map[string]int {
	seen := map[string]int{}
	var inputs []soak.Row
	for _, r := range soak.Rows() {
		if r.Kind == soak.RowInput && p.Active(r) {
			inputs = append(inputs, r)
		}
	}
	fileTarget := soak.SeriesKey("openstreamer_webhook_delivered_total", map[string]string{"target": "hookfile"})
	for _, r := range records {
		switch {
		case r.Sample != nil:
			s := r.Sample
			for row, read := range map[string]bool{
				"heartbeat": s.Healthz,
				"process":   s.ProcErr == "" && s.Server.PID > 0,
				"children":  s.APIErr == "" && len(s.Streams) > 0, // every child that the status names was looked for
				"series":    s.MetricsErr == "" && s.Series > 0,
				"disk":      s.DiskFree > 0,
				"host":      s.Host.MemAvail > 0,
				"clock":     s.Mono > 0, // wall time against monotonic time; NTP needs the host's timedatectl
				"tool":      s.Tool.RSS > 0,
				"sessions":  s.MetricsErr == "" && s.Sessions != nil,

				"webhook-file": s.Metrics[fileTarget] > 0,
			} {
				if read {
					seen[row]++
				}
			}
			for _, in := range inputs {
				if soakRunning(s, in.Streams) {
					seen[in.ID]++
				}
			}
			// A ladder's own row is its child.
			if slices.ContainsFunc(s.Children, func(c soak.Proc) bool { return c.Name == "abr-loop" && c.PID > 0 }) {
				seen["abr-loop"]++
			}
		case r.Snapshot != nil:
			if len(r.Snapshot.Metrics) > 0 {
				seen["snapshot"]++
			}
		case r.Scan != nil:
			if !r.Scan.Blind {
				seen["secret-scan"]++
			}
		case r.Progress != nil:
			if r.Progress.Units > 0 {
				seen[r.Progress.Row]++
			}
		case r.Event != nil:
			seen[r.Event.Row]++
		case r.Window != nil:
			// A window is a record of the row that ran it.
			switch w := r.Window; {
			case w.Row == "dvr" || w.Row == "dvr-ladder":
				seen[w.Row]++
			case w.Long:
				seen["conform-long"]++
			case w.Wrap:
				seen["conform-wrap"]++
			default:
				seen["churn-players"]++
			}
		}
	}
	return seen
}

// soakSummary is what a ledger holds, for the log of a failed run: the
// events by row, kind and words, and the windows by row. It holds row IDs,
// fixed words and numbers only.
func soakSummary(records []soak.Record) string {
	counts := map[string]int{}
	for _, r := range records {
		switch {
		case r.Event != nil:
			e := r.Event
			counts[fmt.Sprintf("event %s %s target=%q expect=%q got=%q", e.Row, e.Kind, e.Target, e.Expect, e.Got)]++
		case r.Window != nil:
			w := r.Window
			violations := 0
			for _, n := range w.Rules {
				violations += n
			}
			counts[fmt.Sprintf("window %s long=%t err=%q violations=%t", w.Row, w.Long, w.Err, violations > 0)]++
		case r.Scan != nil:
			counts[fmt.Sprintf("scan %s blind=%t kinds=%d", r.Scan.Where, r.Scan.Blind, len(r.Scan.Kinds))]++
		case r.Guard != nil:
			counts[fmt.Sprintf("guard %s %v", r.Guard.Record, r.Guard.Kinds)]++
		case r.Progress != nil:
			counts[fmt.Sprintf("progress %s connected=%t err=%q", r.Progress.Row, r.Progress.Connected, r.Progress.Err)]++
		}
	}
	lines := make([]string, 0, len(counts))
	for k, n := range counts {
		lines = append(lines, fmt.Sprintf("%4d  %s", n, k))
	}
	sort.Slice(lines, func(i, j int) bool { return lines[i][6:] < lines[j][6:] })
	return strings.Join(lines, "\n")
}

// soakFindings is the judge's findings as lines of fixed words.
func soakFindings(findings []soak.Finding) string {
	var b strings.Builder
	for _, f := range findings {
		fmt.Fprintf(&b, "%s %s value=%.1f count=%d review=%t why=%q calibration=%t text=%q %s to %s\n",
			f.ID, f.Severity, f.Value, f.Count, f.Review, f.Why, f.Calibration, f.Text,
			f.At.Format("15:04:05"), f.End.Format("15:04:05"))
	}
	return b.String()
}

// TestSoakShort runs the soak's own tool for a few minutes against a server
// in this process, with the host's ffmpeg as its sources: every row that
// such a server can show leaves a record, the judge finds the one stall
// that the test plants and no S1, and the ledger holds no secret.
func TestSoakShort(t *testing.T) {
	ffmpeg := testpeer.Require(t, "ffmpeg", "srt", "rtmps")
	transcoder := ""
	if os.Getenv(testpeer.EnvTranscoder) != "" {
		transcoder = testpeer.OSTranscoder(t)
	}

	// There is no MediaMTX here, so nothing that reads it runs; without the
	// transcoder neither a ladder nor s-tpl, whose template has a thumbnail.
	// s-av1 and abr-nv need NVENC, and Init leaves them out by itself.
	without := []string{"s-rtsp", "s-hls", "s-fo"}
	if transcoder == "" {
		without = append(without, "abr-sw", "abr-churn", "abr-loop", "s-tpl")
	}
	dir, root := t.TempDir(), t.TempDir()
	plan, err := soak.Init(soak.InitOptions{
		Dir: dir, Version: "e2e", APIHost: "127.0.0.1", Layout: soak.InstallLayout(), LayoutRoot: root,
		Ports: soakPorts(t), SourceHeight: 240, VODSeconds: 30, Without: without,
	})
	require.NoError(t, err)
	secrets, err := soak.LoadSecrets(dir)
	require.NoError(t, err)
	guard := soak.NewGuard(plan.GuardPaths(), secrets.List()...)
	if transcoder != "" {
		soakTranscoder(t, plan, transcoder)
	}
	srv := startServerWith(t, plan.Layout.ConfigFile, server.Options{RequiredIterations: auth.Iterations})

	runner := newSoakStopper(load.Host(ffmpeg))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	setup := make(chan struct{})
	var once sync.Once
	done := make(chan error, 1)
	go func() {
		done <- control.Orchestrate(ctx, dir, false, control.Deps{
			Runner: runner, HTTP: soakTrusting(t, dir),
			PID:      func(context.Context) (int, error) { return os.Getpid(), nil },
			DiskPath: plan.Layout.StateDir,
			Speed:    soakSpeed, Rehearse: true,
			// The windows of storm and flap cover every stream, or s-fo, for a
			// minute or more, which no short run can hold.
			Skip:        []string{"storm", "flap"},
			SampleEvery: 2 * time.Second,
			OnSetup: func() {
				once.Do(func() {
					// The file of s-vod has only just come, and at this speed
					// player-limit fills the stream within seconds: before it
					// runs, the first players are refused.
					soakAwait(ctx, srv, "s-vod")
					// The findings after it are no calibration findings.
					mark := soak.Mark{At: time.Now().Round(0).UTC(), Kind: "clock-start", BoundsHash: soak.BoundsHash()}
					assert.NoError(t, soak.AppendMark(dir, guard, mark))
					close(setup)
				})
			},
		})
	}()
	ended := false
	end := func() {
		if ended {
			return
		}
		ended = true
		cancel()
		select {
		case err := <-done:
			if errors.Is(err, control.ErrWatchdog) {
				t.Logf("the tool's goroutines:\n%s", soakStacks())
			}
			assert.NoError(t, err, "Orchestrate")
		case <-time.After(time.Minute):
			assert.Fail(t, "Orchestrate did not return", "%s", soakStacks())
		}
	}
	defer end()
	wait := func(d time.Duration, what string) {
		t.Helper()
		select {
		case <-time.After(d):
		case err := <-done:
			done <- err
			require.Fail(t, "the run ended by itself", "%s: %v", what, err)
		}
	}
	select {
	case <-setup:
	case err := <-done:
		done <- err
		require.Fail(t, "the run ended before its setup", "%v", err)
	case <-time.After(soakSetup):
		require.Fail(t, "the run was not set up", "%s", srvLast(srv.logs.String(), 40))
	}
	begin := time.Now()

	// The planted stall: the source of s-rtp stops, and is not started again
	// for 30 s. A planned window of its stream would excuse it, and
	// listener-move opens one of two minutes each time it runs: once in the
	// rehearsal's pass, which the stall waits for, and then at its cadence,
	// every six minutes at this speed. So the stall comes after the pass's
	// window, 30 s after the setup at the earliest, and when the timetable
	// has no operation due on the stream until the finding is filed.
	stream := ""
	for _, pl := range soak.Players(plan) {
		if pl.Row == soakStalledRow {
			stream = pl.Stream
		}
	}
	require.NotEmpty(t, stream, "no player row %s", soakStalledRow)
	windows := func() (n int, last time.Time) {
		for _, r := range soakLedger(t, dir) {
			if e := r.Event; e != nil && e.Kind == "planned" && slices.Contains(e.Streams, stream) {
				n++
				if end := e.At.Add(e.Window); end.After(last) {
					last = end
				}
			}
		}
		return n, last
	}
	for limit := begin.Add(soakFree); ; {
		require.True(t, time.Now().Before(limit), "no time at which the stall could be planted")
		wait(time.Second, "before the stall")
		now := time.Now()
		n, last := windows()
		due, _ := soak.Touched(plan, now.Add(-15*time.Second), now.Add(soakClear), soakSpeed)
		if n > 0 && now.After(last.Add(5*time.Second)) && now.After(begin.Add(soakStall)) && !slices.Contains(due, stream) {
			break
		}
	}
	back, err := runner.stall(ctx, soakStalled, soakStall)
	require.NoError(t, err)
	stalled := time.Now()
	select {
	case <-back:
	case <-time.After(soakStall + time.Minute):
		require.Fail(t, "the stopped source was not started again")
	}
	wait(soakQuiet, "after the stall")
	end()
	srv.stop()

	records := soakLedger(t, dir)
	judge, err := soak.Rejudge(dir, plan)
	require.NoError(t, err)
	findings := judge.Findings()
	t.Logf("the run took %s after its setup; findings:\n%s", time.Since(begin).Round(time.Second), soakFindings(findings))
	if testing.Verbose() {
		t.Logf("the ledger:\n%s", soakSummary(records))
	}
	clockStart, ok := soakMark(records, "clock-start")
	require.True(t, ok, "no clock-start mark")

	// 1. No S1 that counts, but for the bounds that grade the host.
	for _, f := range findings {
		if f.Severity < soak.S1 || f.Calibration || slices.Contains(soakHostBounds, f.Bound) {
			continue
		}
		assert.Fail(t, "an S1 finding", "%s", soakFindings([]soak.Finding{f}))
	}

	// 2. Every row has a record.
	rows := slices.Clone(soakShortRows)
	if transcoder != "" {
		rows = append(rows, soakShortRowsABR...)
	}
	seen := soakSeen(plan, records)
	for _, row := range rows {
		assert.Positive(t, seen[row], "the row %s has no record", row)
	}
	churn, long := 0, 0
	for _, r := range records {
		if w := r.Window; w != nil {
			assert.Zero(t, w.Rules[conform.RuleAudioLanguage], "a window of %s without the audio language in force", w.Row)
		}
		if w := r.Window; w != nil && w.Err == "" && !w.Wrap && w.Row != "dvr" && w.Row != "dvr-ladder" {
			if w.Long {
				long++
			} else {
				churn++
			}
		}
	}
	assert.Positive(t, churn, "no churn window was read to its end")
	assert.Positive(t, long, "no conform-long window was read to its end")

	// The answers of the cases added on 2026-12-23.
	words := slices.Clone(soakShortWords)
	if transcoder != "" {
		words = append(words, soakShortWordsABR...)
	}
	if transcoder == "" || !soakRace() {
		words = append(words, soakShortWordsFill...)
	}
	got := map[[2]string]int{}
	for _, r := range records {
		if e := r.Event; e != nil && e.Expect != "" && e.Got == e.Expect {
			got[[2]string{e.Row, e.Expect}]++
		}
	}
	for _, w := range words {
		assert.Positive(t, got[w], "the row %s never got %q", w[0], w[1])
	}
	soakLeftOut(t, plan, records, seen)

	// 3. The planted stall, and no other.
	for _, r := range records {
		if e := r.Event; e != nil && e.Kind == "planned" && slices.Contains(e.Streams, stream) {
			met := e.At.Before(stalled.Add(soakClear)) && e.At.Add(e.Window).After(stalled.Add(-5*time.Second))
			require.False(t, met, "a planned window of %s, of the row %s, met the planted stall: an operation came off its timetable", stream, e.Row)
		}
	}
	planted := 0
	for _, f := range findings {
		if f.Bound != "stall" || f.Calibration || f.At.Before(clockStart) {
			continue
		}
		if f.Row == soakStalledRow && !f.At.Before(stalled.Add(-10*time.Second)) {
			planted++
			assert.True(t, f.Review, "the planted stall waits for no grade")
			assert.Equal(t, "source-exit", f.Why, "the planted stall")
			continue
		}
		if f.Why != "starved" {
			assert.Fail(t, "a stall that was not planted", "%s", soakFindings([]soak.Finding{f}))
		}
	}
	assert.Equal(t, 1, planted, "the stall findings on %s", soakStalledRow)

	// 4. No line of the ledger holds a secret or a path of the layout.
	files, err := filepath.Glob(filepath.Join(dir, "ledger", "*.jsonl"))
	require.NoError(t, e2ePathless(err))
	require.NotEmpty(t, files)
	for _, name := range files {
		f, err := os.Open(name)
		require.NoError(t, e2ePathless(err))
		sc := bufio.NewScanner(f)
		sc.Buffer(nil, 64<<20)
		for n := 1; sc.Scan(); n++ {
			assert.Empty(t, guard.Find(sc.Bytes()), "line %d of %s", n, filepath.Base(name))
		}
		require.NoError(t, sc.Err())
		require.NoError(t, f.Close())
	}

	// 5. The judge's keys are the server's.
	soakJudgedSeries(t, records, clockStart, transcoder != "")
}

// soakLeftOut asserts what the short soak leaves out, and why, row by row.
func soakLeftOut(t *testing.T, plan soak.Plan, records []soak.Record, seen map[string]int) {
	t.Helper()
	inactive := func(id string) {
		t.Helper()
		row, ok := soak.RowByID(id)
		require.True(t, ok, "no row %s", id)
		assert.False(t, plan.Active(row), "the row %s is in the plan", id)
		assert.Zero(t, seen[id], "the row %s has a record", id)
	}
	// settings reads the pushes of s-rtsp back, which reads MediaMTX: there is
	// none here, so the row is not in the plan, with abr-loop or without.
	inactive("settings")
	// s-av1 copies the AV1 rendition of abr-nv, and there is no NVENC.
	inactive("in-copy-av1")
	inactive("play-s-av1")

	// cli-token asks the release's binary for a token, and Deps names none:
	// each of its operations is recorded as skipped.
	skipped, other := 0, 0
	for _, r := range records {
		if e := r.Event; e != nil && e.Row == "cli-token" {
			switch {
			case e.Kind == "op" && e.Got == "skipped":
				skipped++
			case e.Kind == "check" || e.Kind == "edit":
				other++
			}
		}
	}
	assert.Positive(t, skipped, "no operation of cli-token was skipped")
	assert.Zero(t, other, "cli-token gave an answer")

	// srt-rekey follows the session of out-srt-long across a change of its
	// key, which comes after 22 GB: the session is played, and no key changes.
	assert.Zero(t, seen["srt-rekey"], "an SRT key changed")
	// And nothing here lasts the life of a sign-in, or its idle limit: the
	// check of the standing sign-ins asks for neither before its time, and
	// its "bounded" is in soakShortWords.
}

// soakJudgedSeries asserts that every series that the judge reads by name is
// one that the server has, with the same label names: each is in at least
// one heartbeat after the clock-start, but for those of a part that the
// short soak does not run.
func soakJudgedSeries(t *testing.T, records []soak.Record, clockStart time.Time, transcoder bool) {
	t.Helper()
	// s-fo, the recording of every run, is left out; abr-loop records too,
	// and needs the transcoder.
	absent := []string{}
	if !transcoder {
		absent = append(absent,
			"openstreamer_dvr_bytes", "openstreamer_dvr_dropped_segments_total",
			"openstreamer_transcoder_bframes_capped_total", "openstreamer_transcoder_encoder_fallbacks_total",
			"openstreamer_transcoder_encoder_refusals_total", "openstreamer_transcoder_exits_total",
			"openstreamer_packager_rung_gaps_total",
		)
	}
	keys := map[string]float64{} // the last value of each key
	for _, r := range records {
		if s := r.Sample; s != nil && s.At.After(clockStart) {
			for k, v := range s.Metrics {
				keys[k] = v
			}
		}
	}
	has := func(se soak.Series) bool {
		for key := range keys {
			name, rest, _ := strings.Cut(key, "{")
			if name != se.Family {
				continue
			}
			labels, names := map[string]string{}, []string{}
			for _, pair := range strings.Split(strings.TrimSuffix(rest, "}"), ",") {
				if k, v, ok := strings.Cut(pair, "="); ok {
					labels[k] = v
					names = append(names, k)
				}
			}
			slices.Sort(names)
			if !slices.Equal(names, se.Labels) && (len(names) > 0 || len(se.Labels) > 0) {
				continue
			}
			fixed := true
			for k, v := range se.Fixed {
				fixed = fixed && labels[k] == v
			}
			if fixed && key == soak.SeriesKey(se.Family, labels) {
				return true
			}
		}
		return false
	}
	for _, se := range soak.JudgedSeries() {
		if slices.Contains(absent, se.Family) {
			continue
		}
		assert.True(t, has(se), "no heartbeat has a series of %s with the labels %v", se.Family, se.Labels)
	}
	restarts := soak.SeriesKey("openstreamer_stream_restarts_total", map[string]string{"reason": "failure", "stream": "s-udp"})
	v, ok := keys[restarts]
	assert.True(t, ok, "the failure restarts of s-udp are not sampled")
	assert.Zero(t, v, "the failure restarts of s-udp")
	if transcoder {
		_, ok := keys[soak.SeriesKey("openstreamer_transcoder_exits_total", map[string]string{"stream": "abr-sw"})]
		assert.True(t, ok, "the transcoder exits of abr-sw are not sampled")
	}
}

// TestSoakStreamRestart: a generation that really fails is read as one, which
// no kill from outside can make. The transcoder child announces a wire
// version that the server does not speak, so the thumbnailer of a new stream
// ends at every start, and the judge files the stream's failure restarts,
// with their category, and no exit of a transcoder.
func TestSoakStreamRestart(t *testing.T) {
	self, err := os.Executable()
	require.NoError(t, e2ePathless(err))
	path := filepath.Join(t.TempDir(), "openstreamer.yaml")
	require.NoError(t, os.WriteFile(path, []byte(serverConfig("", self)), 0o600))
	m := startServerWith(t, path, server.Options{TranscoderEnv: []string{
		"OS_TRANSCODE_FAKE=1", "GORACE=atexit_sleep_ms=0", transcodetest.EnvVersion + "=99",
	}})

	const name = "thumbs"
	sampler := sample.New(sample.Options{
		API:  "http://" + m.addrs.API,
		User: soak.User{Name: viewerUser, Password: viewerPW}, Editor: soak.User{Name: editorUser, Password: editorPW},
		PID:   func(context.Context) (int, error) { return os.Getpid(), nil },
		Guard: soak.NewGuard(nil),
	})
	judge := soak.NewJudge(soak.Plan{Version: "e2e", APIHost: "127.0.0.1", Streams: []string{name}})
	start, fed := time.Now(), int64(0)
	feed := func(r soak.Record) {
		fed++
		judge.Feed(soak.Position{File: "19700101.jsonl", Offset: fed}, r)
	}
	beat := func() soak.Sample {
		s := sampler.Take(t.Context(), start)
		feed(soak.Record{Kind: "sample", Sample: &s})
		return s
	}
	first := beat()
	require.Empty(t, first.APIErr+first.MetricsErr+first.ProcErr, "the first heartbeat")
	feed(soak.Record{Kind: "mark", Mark: &soak.Mark{At: time.Now().Round(0).UTC(), Kind: "clock-start", BoundsHash: soak.BoundsHash()}})

	m.createStream(t, spec.Stream{
		Name:      name,
		Inputs:    []spec.Input{{URL: "udp://127.0.0.1:" + strconv.Itoa(freeUDPPort(t))}},
		Thumbnail: &spec.Thumbnail{IntervalSec: 10},
		Outputs:   &spec.Outputs{HLS: true},
	})
	for range 5 {
		time.Sleep(time.Second)
		beat()
	}

	var restarts []soak.Finding
	for _, f := range judge.Findings() {
		assert.NotEqual(t, "transcoder-exit", f.Bound, "%s", soakFindings([]soak.Finding{f}))
		if f.Bound == "stream-restart" {
			restarts = append(restarts, f)
		}
	}
	require.Len(t, restarts, 1, "%s", soakFindings(judge.Findings()))
	f := restarts[0]
	assert.Equal(t, name, f.Row)
	assert.GreaterOrEqual(t, f.Severity, soak.S2)
	assert.GreaterOrEqual(t, f.Value, 1.0)
	assert.Equal(t, "thumbnailer", f.Text)
	assert.False(t, f.Calibration)
}

// TestSoakVODWindow: a window of play-s-vod, read as the soak reads it, is
// clean over a loop of the file, and again after an edit of the audio
// language, which it is told to expect. What it reads is the output that the
// Players table names: the playlist of another, with TS segments, carries no
// language, and every window of it would break the rule.
func TestSoakVODWindow(t *testing.T) {
	const row, name, seconds = "play-s-vod", "s-vod", 10
	runner := load.Host(testpeer.Require(t, "ffmpeg"))
	dir := scratchDir(t)
	soakRun(t.Context(), t, runner, load.VODFile(soak.Plan{VODSeconds: seconds}, dir))
	m := serverWithStreams(t, "")
	vod := spec.Stream{
		Name: name, Inputs: []spec.Input{{URL: scratchInput(dir, "loop.mp4")}},
		AudioLanguage: spec.Lang("en"), Outputs: &spec.Outputs{HLS: true},
	}
	m.createStream(t, vod)
	m.running(t, name)
	m.listed(t, name, 3)

	all := soak.Players(soak.Plan{Streams: []string{name}})
	at := slices.IndexFunc(all, func(pl soak.PlayerSpec) bool { return pl.Row == row })
	require.GreaterOrEqual(t, at, 0, "no player %s", row)
	addresses := map[string]string{"hls-cmaf": m.live(name) + "cmaf/master.m3u8", "hls-ts": m.url(stream.OutHLS, name)}
	address := addresses[all[at].Output]
	require.NotEmpty(t, address, "the output %s", all[at].Output)
	window := func(lang string) {
		t.Helper()
		w := player.Churn(t.Context(), player.Target{Row: row, URL: address}, player.ChurnOptions{
			Duration: (seconds + 5) * time.Second, Policy: soak.ChurnPolicyFor(row), AudioLanguage: lang,
		})
		assert.Empty(t, w.Err, lang)
		assert.Empty(t, w.Rules, lang)
		// Pictures at 25 a second and packets of sound at 48000/1024: more than
		// the file holds, so it began again in the window.
		assert.Greater(t, w.Frames, seconds*(25+47), lang)
	}
	window("en")
	vod.AudioLanguage = spec.Lang("vi")
	code, applied := m.put(t, vod)
	require.Equal(t, http.StatusOK, code)
	require.Equal(t, "live", applied)
	window("vi")
}

// soakRun runs a spec to its end, which must be a good one.
func soakRun(ctx context.Context, t *testing.T, r load.Runner, s load.Spec) load.Proc {
	t.Helper()
	p, err := r.Start(ctx, s)
	require.NoError(t, err, "start %s", s.Name)
	require.NoError(t, p.Wait(), "%s", s.Name)
	return p
}

// soakPaired asserts that a measure paired its marks, and returns its median.
func soakPaired(t *testing.T, what string, av load.AV) float64 {
	t.Helper()
	require.Equal(t, "paired", av.Got, "%s: %d pairs", what, av.Pairs)
	require.GreaterOrEqual(t, av.Pairs, load.MinPairs, what)
	return av.Median
}

// TestSoakAVMeasure runs the soak's measure of sound against picture on real
// ffmpeg: over the file that the soak itself makes, whose offset is zero,
// over the same file with its sound moved 200 ms late, and over the two live
// ways of a probe, an HLS playlist that ffmpeg reads and a DASH presentation
// that the tool fetches itself.
func TestSoakAVMeasure(t *testing.T) {
	ffmpeg := testpeer.Require(t, "ffmpeg")
	runner, plan, guard := load.Host(ffmpeg), soak.Plan{VODSeconds: 30}, soak.NewGuard(nil)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	dir := scratchDir(t)
	soakRun(ctx, t, runner, load.VODFile(plan, dir))
	loop, late := filepath.Join(dir, "loop.mp4"), filepath.Join(dir, "late.mp4")
	probe := func(slot int, u string) load.AV {
		s, err := load.Probe(plan, slot, u, guard)
		require.NoError(t, err)
		p := soakRun(ctx, t, runner, s)
		// The measuring output adds no line to the decode errors.
		assert.Zero(t, p.StderrLines(), "the probe printed on stderr")
		return load.ReadAV(p.Stdout())
	}

	// A source's own offset is zero.
	assert.InDelta(t, 0, soakPaired(t, "the file", probe(0, loop)), 10)

	// The sign and the scale: sound that is 200 ms late reads +200.
	soakRun(ctx, t, runner, load.Spec{Name: "late", Args: []string{
		"-nostats", "-loglevel", "error", "-y", "-i", loop, "-itsoffset", "0.2", "-i", loop,
		"-map", "0:v", "-map", "1:a", "-c", "copy", "-f", "mp4", late,
	}})
	assert.InDelta(t, 200, soakPaired(t, "the file with late sound", probe(0, late)), 10)

	// The two live ways, at the same time, against a server that passes the
	// file through.
	const name = "marks"
	m := serverWithStreams(t, "")
	m.createStream(t, spec.Stream{
		Name:    name,
		Inputs:  []spec.Input{{URL: scratchInput(dir, "loop.mp4")}},
		Outputs: &spec.Outputs{HLS: true, DASH: true},
	})
	m.running(t, name)
	m.listed(t, name, 2)

	mpd := m.url(stream.OutDASH, name)
	fetched := make(chan load.AV, 1)
	go func() {
		limit, cancel := context.WithTimeout(ctx, load.FetchLimit)
		defer cancel()
		pres, err := avdash.Fetch(limit, &http.Client{Transport: &http.Transport{}}, mpd, load.ProbeSpan)
		if err != nil {
			t.Errorf("fetch the DASH presentation: %v", e2eScrubErr(err))
			fetched <- load.AV{Got: "error"}
			return
		}
		fetched <- load.MeasureDASH(ctx, runner, plan, 1, pres, filepath.Join(t.TempDir(), "av-1"))
	}()
	hls := probe(0, m.url(stream.OutHLS, name))
	dash := <-fetched
	assert.Less(t, math.Abs(soakPaired(t, "the HLS playlist", hls)), 45.0)
	assert.Less(t, math.Abs(soakPaired(t, "the DASH presentation", dash)), 45.0)

	// The case that ffmpeg's own reader of a live manifest fails on: an audio
	// segment that starts at no whole number of seconds.
	r := m.mediaGet(t, mpd)
	require.Equal(t, http.StatusOK, r.code)
	doc, err := dashmpd.Parse(r.body)
	require.NoError(t, err)
	odd := false
	for _, pd := range doc.Periods {
		for _, as := range pd.AdaptationSets {
			tm := as.SegmentTemplate
			if as.ContentType != "audio" || tm == nil || tm.Timeline == nil || tm.Timescale == 0 {
				continue
			}
			for _, seg := range tm.Timeline.Resolve() {
				odd = odd || seg.T%uint64(tm.Timescale) != 0
			}
		}
	}
	assert.True(t, odd, "every audio segment of the manifest starts at a whole second")
}
