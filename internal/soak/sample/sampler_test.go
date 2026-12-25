package sample_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

func TestTakeAlwaysReturnsHeartbeat(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer api.Close()
	s := sample.New(fixtureOptions(api.URL, 500*time.Millisecond))
	begin := time.Now()
	got := s.Take(context.Background(), begin.Add(-time.Minute))
	require.Less(t, time.Since(begin), 3*time.Second)
	require.False(t, got.Healthz)
	require.Equal(t, "timeout", got.APIErr)
	require.Equal(t, "timeout", got.MetricsErr)
	require.Nil(t, got.Metrics)
	require.Nil(t, got.Sessions)
	require.Empty(t, got.ProcErr)
	require.NotZero(t, got.Host.MemAvail)
	require.NotZero(t, got.Tool.RSS)
	require.Len(t, got.Boot, 8)
}

// TestTakeProgramHangs holds the heartbeat to its time when a program of the
// host never ends: every read is given a deadline.
func TestTakeProgramHangs(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	o := fixtureOptions(api.URL, 200*time.Millisecond)
	o.Exec = func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		<-ctx.Done()
		return nil, context.Canceled // what killed it does not show
	}
	begin := time.Now()
	got := sample.New(o).Take(context.Background(), begin)
	require.Less(t, time.Since(begin), 3*time.Second)
	require.Equal(t, "timeout", got.ProcErr)
	require.Equal(t, "timeout", got.JournalErr)
	require.Zero(t, got.Server)
	require.Equal(t, -1, got.NVENC)
	require.Equal(t, -1, got.Host.NTP)

	// And so is the way to the PID of a server that has no unit.
	o.Unit, o.PID = "", func(ctx context.Context) (int, error) {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	begin = time.Now()
	got = sample.New(o).Take(context.Background(), begin)
	require.Less(t, time.Since(begin), 3*time.Second)
	require.Equal(t, "timeout", got.ProcErr)
}

func TestTakeReadsEverything(t *testing.T) {
	var status struct {
		Streams []map[string]any `json:"streams"`
	}
	require.NoError(t, json.Unmarshal(soaktest.Body("status.json"), &status))
	status.Streams = append(status.Streams, []map[string]any{
		{"name": "abr-churn", "state": "backoff", "last_error": "transcoder: exited", "active_input": -1, "pinned_input": -1, "transcoder": map[string]any{"pid": 4243}},
		{"name": "x-1", "state": "no_input", "last_error": "input 1: quoted-text", "active_input": -1, "pinned_input": -1},
		{"name": "x-2", "state": "running", "last_error": "quoted-text of no kind", "active_input": 0, "pinned_input": -1},
	}...)
	api := soaktest.NewAPI(t, with(cleanAPI(), "GET /api/v1/status", answer(asJSON(t, status))))
	ex := &fakeExec{journals: map[string]string{"journal.cursor": entry(t, "12345", nil) + entry(t, "678", nil)}}
	o := fixtureOptions(api.URL, 5*time.Second)
	o.Exec = ex.run
	got := sample.New(o).Take(context.Background(), time.Now())

	require.True(t, got.Healthz)
	require.Empty(t, got.APIErr)
	require.Empty(t, got.MetricsErr)
	require.Empty(t, got.ProcErr)
	require.Empty(t, got.JournalErr)
	require.Equal(t, soak.Proc{PID: 1000, RSS: 204800 << 10, Swap: 1024 << 10, Threads: 21, FDs: 7, FDSize: 64, CPU: 20, Start: 123.45}, got.Server)
	require.Equal(t, 2, got.NRestarts)
	require.Equal(t, []soak.Proc{
		{Name: "abr-sw", PID: 4242, RSS: 1 << 30, Swap: 2048 << 10, Threads: 33, FDs: 3, FDSize: 128, CPU: 55, Start: 130},
		{Name: "abr-churn", PID: 4243, RSS: 307200 << 10, Threads: 17, FDs: 3, FDSize: 64, CPU: 7, Start: 140},
		{Name: "thumbnailer", PID: 4244, RSS: 51200 << 10, Swap: 512 << 10, Threads: 9, FDs: -1, FDSize: 256, CPU: 0.25, Start: 150},
	}, got.Children)
	require.Equal(t, 4, got.Series)
	require.Equal(t, map[string]float64{
		"go_goroutines": 42,
		"openstreamer_stream_restarts_total{reason=failure,stream=abr-sw}": 3,
		"openstreamer_stream_restarts_total{reason=edit,stream=abr-sw}":    1,
	}, got.Metrics)
	require.Equal(t, map[string]int{"abr-sw/hls": 1, "s-srtc/srt": 1, "s-rtsp/rtsp": 1}, got.Sessions)
	require.Equal(t, int64(8), got.LogBytes)
	require.Zero(t, got.LogSuppressed)
	require.Equal(t, soak.Host{CPUBusy: 0, Pressure: 3.93, MemAvail: 6 << 30, Load1: 2.25, OnAC: true, NTP: 1}, got.Host)
	require.Equal(t, 2, got.NVENC)
	require.NotZero(t, got.DiskFree)
	require.NotZero(t, got.Tool.Goroutines)
	require.NotZero(t, got.Tool.RSS)
	require.NotEqual(t, sample.ReadTool(o.Proc).RSS, got.Tool.RSS) // of this process, whatever Proc is

	streams := map[string]soak.StreamState{}
	for _, st := range got.Streams {
		streams[st.Name] = st
	}
	require.Len(t, streams, 12)
	require.Equal(t, soak.StreamState{
		Name: "abr-sw", State: "running", Generation: 1, Since: time.Date(2026, 12, 20, 8, 29, 58, 31e6, time.UTC),
		Switches: 1, TranscoderPID: 4242, Transcoder: true, Pinned: -1, InputKbps: 1904,
		Rungs: []soak.Rung{{Label: "480p", FPS: 25, Speed: 1}, {Label: "360p", FPS: 12.5, Speed: -1}},
	}, streams["abr-sw"])
	require.Equal(t, 1, streams["s-fo"].Pinned)
	require.Equal(t, 1, streams["s-fo"].Active)
	require.Equal(t, 1210, streams["s-fo"].InputKbps)
	require.True(t, streams["s-tpl"].Transcoder)
	require.Zero(t, streams["s-tpl"].TranscoderPID)
	require.True(t, streams["soakrt-c1"].Runtime)
	require.False(t, streams["s-vod"].Transcoder)
	require.Equal(t, -1, streams["x-1"].InputKbps)
	for name, word := range map[string]string{"abr-churn": "transcoder", "s-fo": "input", "x-1": "input", "x-2": "other", "s-vod": ""} {
		require.Equal(t, word, streams[name].LastErr, name)
	}
	text := asJSON(t, got)
	for _, part := range []string{"exited", "quoted-text", "refused", "127.0.0.1", "xxxxx"} {
		require.NotContains(t, text, part)
	}
}

// TestTakeNamesNoChildUnread samples the children while the API is down: the
// tree of processes finds them, and none has its stream's name.
func TestTakeNamesNoChildUnread(t *testing.T) {
	api := soaktest.NewAPI(t, with(cleanAPI(), "GET /api/v1/status", nil)) // 501
	got := sample.New(fixtureOptions(api.URL, 5*time.Second)).Take(context.Background(), time.Now())
	require.Equal(t, "http-5xx", got.APIErr)
	require.Nil(t, got.Streams)
	require.Len(t, got.Children, 3)
	for _, c := range got.Children {
		require.Equal(t, "thumbnailer", c.Name)
	}
	require.NotNil(t, got.Sessions)
}

func TestTakeMonoBootSkew(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	s := sample.New(fixtureOptions(api.URL, 5*time.Second))
	start := time.Now().Add(-time.Hour)
	got := s.Take(context.Background(), start)
	require.InDelta(t, time.Hour.Seconds(), time.Duration(got.Mono).Seconds(), 5)
	require.Equal(t, "1a2b3c4d", got.Boot)
	require.InDelta(t, 0, got.Skew, 0.5)
	require.WithinDuration(t, time.Now(), got.At, 5*time.Second)
	require.Equal(t, time.UTC, got.At.Location())

	// A host that slept for an hour: the wall clock went on without the
	// monotonic one.
	o := fixtureOptions(api.URL, 5*time.Second)
	o.Now = func() time.Time { return time.Now().Add(time.Hour).Round(0) }
	require.InDelta(t, 3600, sample.New(o).Take(context.Background(), time.Now()).Skew, 0.5)
}

// lateTripper sends the requests of one path late.
type lateTripper struct {
	http.RoundTripper
	path string
	by   time.Duration
}

func (l *lateTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == l.path {
		time.Sleep(l.by)
	}
	return l.RoundTripper.RoundTrip(r)
}

// TestTakeMetricsFirstAlone holds a Take to one set of connections and to a
// scrape that no other request of its own shares: both show in the server's
// goroutines and FDs.
func TestTakeMetricsFirstAlone(t *testing.T) {
	const takes = 5
	take := func(t *testing.T, api *soaktest.API) {
		// In the first two Takes the sessions are asked for late, when the
		// other answers are in.
		late := &lateTripper{RoundTripper: &http.Transport{MaxIdleConnsPerHost: 8}, path: "/api/v1/sessions"}
		o := fixtureOptions(api.URL, 5*time.Second)
		o.HTTP = &http.Client{Transport: late}
		s := sample.New(o)
		opened := 0
		for i := range takes {
			late.by = 0
			if i < 2 {
				late.by = 100 * time.Millisecond
			}
			n := len(api.Requests())
			got := s.Take(context.Background(), time.Now())
			require.Empty(t, got.APIErr)
			reqs := api.Requests()[n:]
			require.Len(t, reqs, 4)
			require.Equal(t, "/metrics", reqs[0].Path)
			for _, r := range reqs[1:] {
				require.False(t, r.Start.Before(reqs[0].End))
				require.Equal(t, soaktest.Viewer.Name, r.User)
			}
			switch {
			case i == 1:
				opened = api.Opened()
			case i > 1:
				require.Equal(t, opened, api.Opened())
			}
		}
	}
	// The late request must not find the connection that another one gave
	// back, or the pool would grow at a later beat, when none is late.
	t.Run("connections", func(t *testing.T) { take(t, soaktest.NewAPI(t, cleanAPI())) })

	t.Run("overlap", func(t *testing.T) {
		var mu sync.Mutex
		waiting, all := 0, make(chan struct{})
		together := func(h http.HandlerFunc) http.HandlerFunc {
			return func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				here := all
				if waiting++; waiting == 3 {
					close(all)
					waiting, all = 0, make(chan struct{})
				}
				mu.Unlock()
				select {
				case <-here:
					h(w, r)
				case <-r.Context().Done():
				}
			}
		}
		handlers := cleanAPI()
		for _, p := range []string{"GET /healthz", "GET /api/v1/status", "GET /api/v1/sessions"} {
			handlers[p] = together(handlers[p])
		}
		take(t, soaktest.NewAPI(t, handlers))
	})
}

func TestTakeMinuteReads(t *testing.T) {
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	const takes = 360
	run := func(ex *fakeExec, each func(i int, first bool, got soak.Sample)) {
		grid := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
		rng := rand.New(rand.NewPCG(7, 7))
		var now time.Time
		o := fixtureOptions(gone.URL, 5*time.Second)
		o.Exec, o.Now = ex.run, func() time.Time { return now }
		s := sample.New(o)
		for i := range takes {
			jitter := time.Duration(rng.Int64N(int64(400*time.Millisecond)+1)) - 200*time.Millisecond
			now = grid.Add(time.Duration(i)*soak.SampleEvery + jitter)
			each(i, i%6 == 0, s.Take(context.Background(), time.Now()))
		}
	}
	ex := &fakeExec{}
	run(ex, func(i int, first bool, got soak.Sample) {
		nvenc, ntp := -1, -1
		if first {
			nvenc, ntp = 2, 1
		}
		require.Equal(t, nvenc, got.NVENC, i)
		require.Equal(t, ntp, got.Host.NTP, i)
		require.Len(t, ex.calls("nvidia-smi"), i/6+1)
		require.Len(t, ex.calls("timedatectl"), i/6+1)
	})
	failing := &fakeExec{fails: map[string]error{"timedatectl": context.Canceled}}
	run(failing, func(i int, _ bool, got soak.Sample) {
		require.Equal(t, -1, got.Host.NTP)
		require.Len(t, failing.calls("timedatectl"), i/6+1)
	})
	run(&fakeExec{prints: map[string]string{"timedatectl": "no\n"}}, func(i int, first bool, got soak.Sample) {
		if first {
			require.Zero(t, got.Host.NTP, i)
		}
	})
}

func TestNoUnitNoJournal(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	ex := &fakeExec{}
	o := fixtureOptions(api.URL, 5*time.Second)
	o.Unit, o.Exec, o.NVENC = "", ex.run, false
	o.PID = func(context.Context) (int, error) { return 1000, nil }
	s := sample.New(o)
	got := s.Take(context.Background(), time.Now())
	require.Empty(t, got.JournalErr)
	require.Empty(t, got.ProcErr)
	require.Equal(t, 1000, got.Server.PID)
	require.Equal(t, -1, got.NVENC)
	for _, sc := range s.Scan(context.Background()) {
		require.NotContains(t, []string{"journal", "tool-journal"}, sc.Where)
		require.False(t, sc.Blind, sc.Where)
	}
	require.Empty(t, ex.calls("journalctl"))
	require.Empty(t, ex.calls("systemctl"))
	require.Empty(t, ex.calls("nvidia-smi"))
}

func TestSnapshot(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	s := sample.New(fixtureOptions(api.URL, 5*time.Second))
	got, err := s.Snapshot(context.Background())
	require.NoError(t, err)
	require.Len(t, got.Metrics, 4)
	require.InDelta(t, 77, got.Metrics["openstreamer_track_bytes_total{hub=source,kind=video,stream=abr-sw,track=0}"], 0)
	require.WithinDuration(t, time.Now(), got.At, 5*time.Second)

	s.Take(context.Background(), time.Now().Add(-time.Hour))
	got, err = s.Snapshot(context.Background())
	require.NoError(t, err)
	require.InDelta(t, 3600, time.Duration(got.Mono).Seconds(), 5)

	// A snapshot leaves no connection to the server behind, so none shows in
	// the next heartbeat.
	require.Eventually(t, func() bool { return api.OpenConns() == 3 }, 5*time.Second, 10*time.Millisecond)

	bad := soaktest.NewAPI(t, with(cleanAPI(), "GET /metrics", nil))
	_, err = sample.New(fixtureOptions(bad.URL, 5*time.Second)).Snapshot(context.Background())
	require.Equal(t, "http-5xx", sample.Category(err))
	require.NotContains(t, err.Error(), "127.0.0.1")
}

// TestNewDefaults is a sampler of this host: the defaults are its own.
func TestNewDefaults(t *testing.T) {
	api := soaktest.NewAPI(t, cleanAPI())
	s := sample.New(sample.Options{API: api.URL, User: soak.User(soaktest.Viewer), Timeout: 5 * time.Second, DiskPath: filepath.Join("no", "such")})
	got := s.Take(context.Background(), time.Now())
	require.True(t, got.Healthz)
	require.Equal(t, "other", got.ProcErr) // nothing says which process the server is
	require.Zero(t, got.DiskFree)

	// No time given: 3.5 s for a read, so two stages are over within 8 s.
	var mu sync.Mutex
	var given []time.Duration
	s = sample.New(sample.Options{API: api.URL, User: soak.User(soaktest.Viewer), Unit: "openstreamer", Exec: func(ctx context.Context, _ string, _ ...string) ([]byte, error) {
		deadline, _ := ctx.Deadline()
		mu.Lock()
		defer mu.Unlock()
		given = append(given, time.Until(deadline))
		return nil, context.Canceled
	}})
	s.Take(context.Background(), time.Now())
	require.Len(t, given, 3) // the PID, the journal and the clock
	for _, d := range given {
		require.LessOrEqual(t, d, 3500*time.Millisecond)
		require.Greater(t, d, 2500*time.Millisecond)
	}

	// A client with no transport of its own.
	s = sample.New(sample.Options{API: api.URL, User: soak.User(soaktest.Viewer), HTTP: &http.Client{}})
	require.True(t, s.Take(context.Background(), time.Now()).Healthz)
	_, err := s.Snapshot(context.Background())
	require.NoError(t, err)
}
