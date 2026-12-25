package control

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/avsync/avdash"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/policy"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/player"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
	"github.com/ntt0601zcoder/open-streamer/v2/pkg/dash"
)

// A whole run is tested in a synctest bubble: its clock moves when every
// goroutine waits, so hours pass at once. Nothing in a bubble may wait on a
// socket, so the API is reached over net.Pipe, and the receiver, the players
// and the containers are fakes.

// coFiles are the data directory of a soak that Init made, by path, with the
// users of the fake API.
var coFiles = sync.OnceValue(func() map[string][]byte {
	dir, err := os.MkdirTemp("", "ossoak-*")
	if err != nil {
		panic(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	// Nothing listens on these ports: what a fake does not take is refused.
	p := soak.Ports{
		HTTP: 2, HTTPS: 3, API: 4, APITLS: 5, RTMP: 6, RTMPS: 8, RTSP: 10, RTSPS: 12, SRT: 14, RTMPListen: 16, LadderSRT: 18,
		UDP: 20, RTP: 24, RTPRTCP: 25, SRTListener: 26, SRTCallerTarget: 27, MTXRTSP: 28, MTXRTMP: 29, MTXHLS: 30, Hooks: 32, Spare: 34,
	}
	if _, err := soak.Init(soak.InitOptions{
		Dir: dir, Version: coVersion, APIHost: "127.0.0.1", NVENC: true, Layout: soak.InstallLayout(), Ports: p, SourceHeight: 360,
	}); err != nil {
		panic(err)
	}
	s, err := soak.LoadSecrets(dir)
	if err != nil {
		panic(err)
	}
	s.Editor, s.Viewer = soak.User(soaktest.Editor), soak.User(soaktest.Viewer)
	files := map[string][]byte{}
	for _, name := range []string{"plan.json", "plan.env", "secrets.json", "openstreamer.yaml", "mediamtx.yml", "tls/ca.pem", "assets/mark-a.png", "assets/mark-b.png"} {
		if files[name], err = os.ReadFile(filepath.Join(dir, name)); err != nil {
			panic(err)
		}
	}
	if files["secrets.json"], err = json.Marshal(s); err != nil {
		panic(err)
	}
	return files
})

const (
	coVersion  = "v2.0.2"
	coRevision = "0123456789ab"
)

// How the fake API answers.
const (
	coUp = iota
	coRefuses
	coHangs
)

// coSoak is a data directory, and fakes of all that a run reaches.
type coSoak struct {
	t       *testing.T
	w       *cbWorld // the API, but for what serve answers itself
	dir     string
	plan    soak.Plan
	secrets soak.Secrets
	runner  *coRunner
	deps    Deps
	parts   orchParts

	mode     atomic.Int32
	version  atomic.Value
	conns    chan net.Conn
	ctx      context.Context // ends with the test
	runs     sync.WaitGroup
	vod      sync.Map     // the files of the server's VOD mount, by name
	feed     chan string  // the frames that the event feed sends next
	filed    atomic.Int64 // the deliveries to the file webhook target
	mintless atomic.Bool  // no play token is minted

	mu       sync.Mutex
	asked    []string // the requests to the API, each with its user
	matcher  *Matcher // that the receiver was given
	logs     bytes.Buffer
	targets  []player.Target // of the long-lived players, in order
	tokens   map[string][]string
	connects map[string]int
	stuck    bool               // no player makes progress
	down     bool               // the streams do not run
	wrapIn   map[string]float64 // by row
	packets  map[string]uint64  // by row
	seldom   time.Duration      // the players report this often; 0: when they are told to
	churned  []coChurn
	bursts   []player.Target
	take     func(ctx context.Context, start time.Time) soak.Sample // of the fake sampler
	taken    int
	scans    int
	snaps    int
}

// coChurn is one capture that a run asked for.
type coChurn struct {
	at   time.Time
	t    player.Target
	o    player.ChurnOptions
	lang string // of s-vod on the server then
}

// coBubble runs f in a bubble with a new data directory, whose clock starts
// at cbT0, with the plan that edit leaves.
func coBubble(t *testing.T, edit func(p *soak.Plan), f func(t *testing.T, x *coSoak)) {
	t.Helper()
	t.Parallel()
	x := &coSoak{
		w: cbNewWorld(t), dir: t.TempDir(), conns: make(chan net.Conn),
		tokens: map[string][]string{}, connects: map[string]int{}, wrapIn: map[string]float64{}, packets: map[string]uint64{},
	}
	for name, b := range coFiles() {
		require.NoError(t, os.MkdirAll(filepath.Join(x.dir, filepath.Dir(name)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(x.dir, name), b, 0o600))
	}
	var err error
	x.plan, err = soak.LoadPlan(x.dir)
	require.NoError(t, err)
	if edit != nil {
		edit(&x.plan)
		require.NoError(t, x.plan.Save(x.dir))
	}
	x.secrets, err = soak.LoadSecrets(x.dir)
	require.NoError(t, err)
	x.version.Store(coVersion)
	x.w.mu.Lock()
	x.w.changed(coFiles()["openstreamer.yaml"])
	x.w.assets = map[string][]byte{"mark.png": coFiles()["assets/mark-a.png"]}
	x.w.mu.Unlock()

	synctest.Test(t, func(t *testing.T) {
		x.t = t
		time.Sleep(time.Until(cbT0))
		x.conns, x.feed = make(chan net.Conn), make(chan string, 16)
		ctx, cancel := context.WithCancel(context.Background())
		x.w.ctx, x.ctx = ctx, ctx
		srv := &http.Server{Handler: http.HandlerFunc(x.serve), BaseContext: func(net.Listener) context.Context { return ctx }}
		served := make(chan struct{})
		go func() {
			defer close(served)
			_ = srv.Serve(coListener{x.conns, ctx.Done()})
		}()
		x.runner = &coRunner{x: x, running: map[string]*coProc{}, mounts: map[string]string{}}
		x.deps = Deps{Runner: x.runner, HTTP: &http.Client{Transport: &http.Transport{DialContext: x.dial}}, Exec: x.exec, PID: func(context.Context) (int, error) { return os.Getpid(), nil }, DiskPath: x.dir}
		x.parts = orchParts{
			stderr: coWriter{x}, revision: func() string { return coRevision }, dial: x.dial,
			sampler: func(sample.Options) orchSampler { return coSampler{x} },
			receiver: func(_, _, _ string, _ *soak.Guard, m *Matcher, _ func(soak.Record)) (io.Closer, error) {
				x.mu.Lock()
				defer x.mu.Unlock()
				x.matcher = m
				return io.NopCloser(nil), nil
			},
			newPlayer: func(t player.Target) (player.Player, error) {
				x.mu.Lock()
				defer x.mu.Unlock()
				x.targets = append(x.targets, t)
				return &coPlayer{x: x, t: t, drop: make(chan struct{}, 1)}, nil
			},
			churn: x.churn, burst: x.burst,
			fetch: func(context.Context, *http.Client, string, time.Duration) (*avdash.Presentation, error) {
				return nil, errors.New("no presentation")
			},
		}
		defer func() { // whatever failed, the bubble ends
			cancel()
			x.runs.Wait()
			_ = srv.Close()
			<-served
			x.runner.reboot()
			synctest.Wait()
		}()
		f(t, x)
	})
}

// drive moves the fake world's clock with the bubble's, every step, for the
// operations that wait on it.
func (x *coSoak) drive(step time.Duration) {
	go func() {
		for {
			select {
			case <-x.ctx.Done():
				return
			case <-time.After(step):
				x.tick()
			}
		}
	}()
}

func (x *coSoak) tick() {
	x.mu.Lock()
	defer x.mu.Unlock()
	if d := time.Until(x.w.clock.Now()); d < 0 {
		x.w.clock.Advance(-d)
	}
}

// coListener gives a server the ends of the pipes.
type coListener struct {
	conns chan net.Conn
	done  <-chan struct{}
}

func (l coListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}
func (coListener) Close() error   { return nil }
func (coListener) Addr() net.Addr { return &net.TCPAddr{} }

func (x *coSoak) dial(ctx context.Context, _, _ string) (net.Conn, error) {
	if x.mode.Load() == coRefuses {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	client, server := net.Pipe()
	select {
	case x.conns <- server:
		return client, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// serve is the API: what the fake of the schedule's tests lacks, then that.
func (x *coSoak) serve(rw http.ResponseWriter, r *http.Request) {
	if x.mode.Load() == coHangs {
		<-r.Context().Done()
		return
	}
	x.tick()
	user, _, _ := r.BasicAuth()
	x.mu.Lock()
	x.asked = append(x.asked, user+" "+r.URL.Path)
	x.mu.Unlock()
	name, vod := strings.CutPrefix(r.URL.Path, "/api/v1/vod/soak/files")
	switch {
	case r.URL.Path == "/healthz":
		cbJSON(rw, 200, map[string]string{"status": "ok"})
	case r.URL.Path == "/api/v1/version":
		cbJSON(rw, 200, map[string]any{"version": x.version.Load()})
	case r.URL.Path == "/metrics":
		_, _ = io.WriteString(rw, "# HELP process_start_time_seconds When the process started.\n# TYPE process_start_time_seconds gauge\nprocess_start_time_seconds 1000\n"+
			"# HELP openstreamer_webhook_delivered_total Events delivered.\n# TYPE openstreamer_webhook_delivered_total counter\n"+
			"openstreamer_webhook_delivered_total{target=\"hookfile\"} "+strconv.FormatInt(x.filed.Load(), 10)+"\n")
		x.w.metrics(rw, r)
	case r.URL.Path == "/api/v1/events":
		rw.Header().Set("Content-Type", "text/event-stream")
		rw.WriteHeader(200)
		_ = http.NewResponseController(rw).Flush()
		for {
			select {
			case <-r.Context().Done():
				return
			case frame := <-x.feed:
				_, _ = io.WriteString(rw, frame)
			case <-time.After(15 * time.Second):
				_, _ = io.WriteString(rw, ": keep-alive\n\n")
			}
			_ = http.NewResponseController(rw).Flush()
		}
	case strings.HasPrefix(r.URL.Path, "/live/"):
		status, _ := x.w.playAs(r.Context(), strings.Split(r.URL.Path, "/")[2], r.UserAgent())
		rw.WriteHeader(status)
	case x.mintless.Load() && strings.HasSuffix(r.URL.Path, "/token"):
		cbJSON(rw, 503, nil)
	case vod && r.Method == http.MethodGet:
		entries := []map[string]any{}
		x.vod.Range(func(name, size any) bool {
			entries = append(entries, map[string]any{"name": name, "size": size})
			return true
		})
		cbJSON(rw, 200, map[string]any{"entries": entries})
	case vod:
		b, _ := io.ReadAll(r.Body)
		x.vod.Store(strings.TrimPrefix(name, "/"), len(b))
		cbJSON(rw, 200, map[string]any{"size": len(b)})
	case r.URL.Path == "/api/v1/assets":
		cbJSON(rw, 200, map[string]any{"assets": []map[string]string{{"name": "mark.png"}}})
	default:
		x.w.api.Config.Handler.ServeHTTP(rw, r)
	}
}

func (x *coSoak) exec(_ context.Context, name string, args ...string) ([]byte, error) {
	switch {
	case name == "journalctl" && slices.Contains(args, "1"):
		return []byte("{}\n"), nil
	case name == "systemctl":
		return []byte("MainPID=" + strconv.Itoa(os.Getpid()) + "\nNRestarts=0\n"), nil
	}
	return nil, nil
}

// coWriter is the run's stderr.
type coWriter struct{ x *coSoak }

func (w coWriter) Write(b []byte) (int, error) {
	w.x.mu.Lock()
	defer w.x.mu.Unlock()
	return w.x.logs.Write(b)
}

func (x *coSoak) printed() string {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.logs.String()
}

// coSampler is a sampler of a sound server, or what take says.
type coSampler struct{ x *coSoak }

func (s coSampler) Take(ctx context.Context, start time.Time) soak.Sample {
	x := s.x
	x.mu.Lock()
	x.taken++
	take := x.take
	x.mu.Unlock()
	if take != nil {
		return take(ctx, start)
	}
	return x.sample(start)
}

// sample is the heartbeat of a sound server now.
func (x *coSoak) sample(start time.Time) soak.Sample {
	x.mu.Lock()
	defer x.mu.Unlock()
	s := soak.Sample{
		At: orchWall(time.Now()), Mono: int64(time.Since(start)), Boot: "0a0b0c0d", Healthz: true, NVENC: -1,
		Server: soak.Proc{PID: 4242, RSS: 100 << 20, Threads: 20, FDs: -1, FDSize: 256, Start: 1000}, Series: 500,
		Metrics: map[string]float64{"process_start_time_seconds": 1000, "go_goroutines": 100, "process_open_fds": 50}, Sessions: map[string]int{},
		Host: soak.Host{MemAvail: 8 << 30, NTP: -1, OnAC: true}, DiskFree: 100 << 30, LogBytes: 600, Tool: soak.ToolStats{RSS: 60 << 20, Goroutines: 100},
	}
	for _, name := range x.plan.Streams {
		st := soak.StreamState{Name: name, State: "running", Generation: 1, Pinned: -1, InputKbps: 900}
		if x.down {
			st.State = "starting"
		}
		s.Streams = append(s.Streams, st)
	}
	return s
}

func (s coSampler) Snapshot(context.Context) (soak.Snapshot, error) {
	s.x.mu.Lock()
	defer s.x.mu.Unlock()
	s.x.snaps++
	return soak.Snapshot{At: orchWall(time.Now()), Metrics: map[string]float64{"go_goroutines": 100}}, nil
}

func (s coSampler) Scan(context.Context) []soak.Scan {
	s.x.mu.Lock()
	defer s.x.mu.Unlock()
	s.x.scans++
	return []soak.Scan{{At: time.Now(), Where: "status", Bytes: 10}}
}

// coPlayer plays an output that never ends.
type coPlayer struct {
	x    *coSoak
	t    player.Target
	drop chan struct{}
}

func (p *coPlayer) Drop() { p.drop <- struct{}{} }

func (p *coPlayer) Run(ctx context.Context, report func(soak.Progress)) error {
	var refused error // the token of the last connection, which is asked for again
	connect := func() time.Time {
		tok := ""
		if p.t.Token != nil {
			tok, _, refused = p.t.Token(ctx)
		}
		p.x.mu.Lock()
		defer p.x.mu.Unlock()
		p.x.connects[p.t.Row]++
		p.x.tokens[p.t.Row] = append(p.x.tokens[p.t.Row], tok)
		return time.Now()
	}
	since, units := connect(), uint64(0)
	tick := time.NewTicker(max(p.t.Every, p.x.seldom))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-p.drop:
			since = connect()
		case <-tick.C:
			if refused != nil {
				since = connect()
			}
			p.x.mu.Lock()
			if !p.x.stuck {
				units++
			}
			in, ok := p.x.wrapIn[p.t.Row]
			packets := p.x.packets[p.t.Row]
			p.x.mu.Unlock()
			if !ok {
				in = -1
			}
			report(soak.Progress{
				At: time.Now(), Row: p.t.Row, Connected: true, Units: units, Bytes: units * 1000, Packets: packets, WrapIn: in, SessionAge: time.Since(since).Seconds(),
			})
		}
	}
}

func (x *coSoak) churn(ctx context.Context, t player.Target, o player.ChurnOptions) soak.Window {
	begin, lang := time.Now(), ""
	if l := x.w.stream("s-vod").AudioLanguage; l != nil {
		lang = *l
	}
	x.mu.Lock()
	x.churned = append(x.churned, coChurn{begin, t, o, lang})
	x.mu.Unlock()
	select {
	case <-ctx.Done():
	case <-time.After(o.Duration):
	}
	return soak.Window{At: begin, Row: t.Row, Dur: time.Since(begin), Frames: 1}
}

// burst is player.Burst: the held session of session-kick, the callers of
// player-limit, and the bursts of a storm.
func (x *coSoak) burst(ctx context.Context, t player.Target, n int, hold time.Duration) (ok, failed int) {
	x.mu.Lock()
	x.bursts = append(x.bursts, t)
	x.mu.Unlock()
	switch {
	case t.Row == "player-limit":
		return x.w.fill(ctx, t.Row, n, hold)
	case n == 1:
		tok, _, _ := t.Token(ctx)
		if (cbPlayers{x.w}).Hold(ctx, t.Row, tok, hold) != nil {
			return 0, 1
		}
		return 1, 0
	}
	select {
	case <-ctx.Done():
	case <-time.After(15*time.Second + hold):
	}
	return n, 0
}

// coRunner is a docker whose containers outlive a run.
type coRunner struct {
	x *coSoak

	mu      sync.Mutex
	starts  []string // the names, in order; those that were adopted are not here
	running map[string]*coProc
	mounts  map[string]string
	probes  []coProbe
	exits   func(s load.Spec) bool // a probe that ends with an error
	lines   func(s load.Spec) int  // what a run prints on stderr
}

// coProbe is one run of a probe's container.
type coProbe struct {
	name     string
	args     []string
	from, to time.Time
	decode   bool // of what was fetched, not of an output
}

type coProc struct {
	r       *coRunner
	s       load.Spec
	hash    string
	started time.Time
	adopted bool
	done    chan struct{}
	err     error
	out     []byte
}

func (r *coRunner) Start(ctx context.Context, s load.Spec) (load.Proc, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	hash, err := s.Hash()
	if err != nil {
		return nil, err
	}
	if old := r.running[s.Name]; old != nil && old.hash == hash && s.Detach {
		again := *old
		again.adopted = true
		return &again, nil
	}
	if old := r.running[s.Name]; old != nil {
		r.endLocked(old, nil) // as docker removes the container of that name
	}
	p := &coProc{r: r, s: s, hash: hash, started: time.Now(), done: make(chan struct{})}
	r.starts = append(r.starts, s.Name)
	r.running[s.Name] = p
	switch {
	case s.Name == "vodfile":
		for name, size := range map[string]int{"loop.mp4": 90000, "short.mp4": cbShortKbps * 1000 / 8 * soak.ShortVODSeconds} {
			if err := os.WriteFile(filepath.Join(s.Mounts[0].Host, name), make([]byte, size), 0o600); err != nil {
				return nil, err
			}
		}
		r.endLocked(p, nil)
	case strings.HasPrefix(s.Name, "probe-"):
		run := coProbe{name: s.Name, args: s.Args, from: time.Now(), decode: len(s.Mounts) > 0}
		lasts := 20 * time.Second
		if run.decode {
			lasts = time.Second
		}
		run.to = run.from.Add(lasts)
		r.probes = append(r.probes, run)
		if r.exits != nil && !run.decode && r.exits(s) {
			err = errors.New("exit status 1")
		}
		if s.KeepStdout {
			p.out = coMeasure()
		}
		time.AfterFunc(lasts, func() { r.end(p, err) })
	case strings.HasPrefix(s.Name, "pub-c"):
		n, _ := strconv.Atoi(strings.TrimPrefix(s.Name, "pub-c"))
		r.x.w.mu.Lock()
		r.x.w.pubs = append(r.x.w.pubs, cbPub{n: n, from: time.Now()})
		r.x.w.mu.Unlock()
	case s.Name == "src-fo":
		r.x.w.mu.Lock()
		r.x.w.foUp = time.Now()
		r.x.w.mu.Unlock()
	}
	if !s.Detach {
		context.AfterFunc(ctx, func() { r.end(p, ctx.Err()) })
	}
	return p, nil
}

func (r *coRunner) end(p *coProc, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.endLocked(p, err)
}

func (r *coRunner) endLocked(p *coProc, err error) {
	select {
	case <-p.done:
		return
	default:
	}
	p.err = err
	close(p.done)
	if cur := r.running[p.s.Name]; cur != nil && cur.done == p.done {
		delete(r.running, p.s.Name)
	}
}

// reboot ends every container.
func (r *coRunner) reboot() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, p := range r.running {
		r.endLocked(p, nil)
	}
}

func (r *coRunner) probed() []coProbe {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.probes)
}

func (r *coRunner) started() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.starts)
}

func (p *coProc) Wait() error {
	<-p.done
	return p.err
}

func (p *coProc) Stop(context.Context) error {
	p.r.x.w.mu.Lock()
	switch {
	case p.s.Name == "src-fo":
		p.r.x.w.foDown = time.Now()
	case strings.HasPrefix(p.s.Name, "pub-c"):
		p.r.x.w.pubs[len(p.r.x.w.pubs)-1].to = time.Now()
	}
	p.r.x.w.mu.Unlock()
	p.r.end(p, nil)
	return nil
}

func (p *coProc) StderrLines() int {
	if p.r.lines == nil || !p.s.CountStderr {
		return 0
	}
	return p.r.lines(p.s)
}
func (p *coProc) Stdout() []byte       { return p.out }
func (p *coProc) StartedAt() time.Time { return p.started }
func (p *coProc) Adopted() bool        { return p.adopted }

// coMeasure is what ffmpeg prints of 20 s whose sound is 5 ms late.
var coMeasure = sync.OnceValue(func() []byte {
	var b strings.Builder
	level := func(at, late time.Duration, on, off, programme float64) float64 {
		for m := load.MarkFirst + late; m < 21*time.Second; m += load.MarkEvery {
			switch {
			case at >= m && at < m+avsync.MarkLength:
				return on
			case at >= m-avsync.Guard && at < m+avsync.MarkLength+avsync.Guard:
				return off
			}
		}
		return programme
	}
	for n := range 500 {
		at := time.Duration(n) * 40 * time.Millisecond
		fmt.Fprintf(&b, "frame:%d    pts:%d  pts_time:0\nlavfi.signalstats.YAVG=%g\n", n, at.Milliseconds()*180, level(at, 0, 235, 16, 122))
	}
	for n := range 4000 {
		at := time.Duration(n) * 5 * time.Millisecond
		v := strconv.FormatFloat(level(at, 5*time.Millisecond, -9, math.Inf(-1), -12), 'g', -1, 64)
		fmt.Fprintf(&b, "frame:%d    pts:%d  pts_time:0\nlavfi.astats.Overall.RMS_level=%s\n", n, at.Milliseconds()*96+1, strings.ToLower(v))
	}
	return []byte(b.String() + "frame=500\nprogress=end\n")
})

// coPresentation is a DASH output of one period, as avdash.Fetch reads it.
// It is made outside the bubble: it takes a socket.
func coPresentation(t *testing.T) *avdash.Presentation {
	t.Helper()
	zero, one := uint64(0), uint64(1)
	set := func(kind string) dash.AdaptationSet {
		return dash.AdaptationSet{
			ContentType: kind, Representations: []dash.Representation{{ID: kind}},
			SegmentTemplate: &dash.SegmentTemplate{
				Timescale: 1000, StartNumber: &one, Initialization: "i.mp4", Media: "$Number$.m4s",
				Timeline: &dash.SegmentTimeline{S: []dash.S{{T: &zero, D: 20000}}},
			},
		}
	}
	doc := dash.MPD{Type: "dynamic", Periods: []dash.Period{{ID: "0", AdaptationSets: []dash.AdaptationSet{set("video"), set("audio")}}}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".mpd") {
			_, _ = w.Write(doc.Encode())
			return
		}
		_, _ = w.Write([]byte("segment"))
	}))
	defer srv.Close()
	p, err := avdash.Fetch(t.Context(), &http.Client{Transport: &http.Transport{}}, srv.URL+"/index.mpd", time.Second)
	require.NoError(t, err)
	return p
}

// coRunning is an Orchestrate that runs.
type coRunning struct {
	x      *coSoak
	cancel context.CancelFunc
	done   chan error
}

// start begins a run.
func (x *coSoak) start(newRun bool) *coRunning {
	ctx, cancel := context.WithCancel(x.ctx)
	r := &coRunning{x, cancel, make(chan error, 1)}
	x.runs.Go(func() { r.done <- orchestrate(ctx, x.dir, newRun, x.deps, x.parts) })
	return r
}

// newRun marks a new run, which ends by itself.
func (x *coSoak) newRun() {
	x.t.Helper()
	r := x.start(true)
	select {
	case err := <-r.done:
		require.NoError(x.t, err)
	case <-time.After(time.Minute):
		r.stop()
		require.Fail(x.t, "-new-run drives a run")
	}
}

// stop ends a run, as SIGTERM does.
func (r *coRunning) stop() {
	r.x.t.Helper()
	r.cancel()
	require.NoError(r.x.t, <-r.done)
}

// records are the ledger's.
func (x *coSoak) records() []soak.Record {
	x.t.Helper()
	var out []soak.Record
	_, err := soak.ScanLedger(x.dir, soak.Position{}, func(_ soak.Position, r soak.Record) error {
		out = append(out, r)
		return nil
	})
	require.NoError(x.t, err)
	return out
}

// coEvents are the events of a row and of a kind.
func coEvents(recs []soak.Record, row string, kind soak.EventKind) []soak.Event {
	var out []soak.Event
	for _, r := range recs {
		if r.Event != nil && r.Event.Row == row && r.Event.Kind == kind {
			out = append(out, *r.Event)
		}
	}
	return out
}

// coGot are the Got of events.
func coGot(events []soak.Event) []string {
	out := make([]string, 0, len(events))
	for _, ev := range events {
		out = append(out, ev.Got)
	}
	return out
}

func coMarks(recs []soak.Record) []soak.Mark {
	var out []soak.Mark
	for _, r := range recs {
		if r.Mark != nil {
			out = append(out, *r.Mark)
		}
	}
	return out
}

func coSamples(recs []soak.Record) []soak.Sample {
	var out []soak.Sample
	for _, r := range recs {
		if r.Sample != nil {
			out = append(out, *r.Sample)
		}
	}
	return out
}

// status are the lines of status.txt.
func (x *coSoak) status() []string {
	b, err := os.ReadFile(filepath.Join(x.dir, "status.txt"))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(b)), "\n")
}

// mark appends a mark as ossoak mark does.
func (x *coSoak) mark(m soak.Mark) {
	x.t.Helper()
	m.At = orchWall(time.Now())
	if m.Kind == "clock-start" {
		m.BoundsHash = soak.BoundsHash()
	}
	require.NoError(x.t, soak.AppendMark(x.dir, soak.NewGuard(x.plan.GuardPaths(), x.secrets.List()...), m))
}

// at sleeps until a time of the first day.
func (x *coSoak) at(d time.Duration) { time.Sleep(time.Until(cbT0.Add(d))) }

func TestOrchestrateWithFakes(t *testing.T) {
	coBubble(t, nil, func(t *testing.T, x *coSoak) {
		x.drive(10 * time.Millisecond)
		x.parts.sampler = func(o sample.Options) orchSampler { return sample.New(o) }
		x.deps.Speed, x.deps.SampleEvery = 3600, 200*time.Millisecond
		setup := 0
		x.deps.OnSetup = func() { setup++ }
		r := x.start(false)
		time.Sleep(5050 * time.Millisecond) // between two heartbeats
		x.mode.Store(coHangs)
		hung := orchWall(time.Now())
		time.Sleep(3 * time.Second)
		r.stop()
		require.Equal(t, 1, setup)

		recs := x.records()
		marks := coMarks(recs)
		require.Len(t, marks, 1)
		require.EqualValues(t, "run-start", marks[0].Kind)
		require.Equal(t, coVersion, marks[0].Version)
		require.Equal(t, coRevision, marks[0].Tool)
		require.Len(t, marks[0].PlanHash, 16)
		require.Equal(t, 360, marks[0].SourceHeight)
		require.False(t, marks[0].Journal, "there is no unit")

		beats := coSamples(recs)
		last := marks[0].At
		failed := 0
		for _, s := range beats {
			require.LessOrEqual(t, s.At.Sub(last), 400*time.Millisecond)
			last = s.At
			if s.At.After(hung) {
				require.Equal(t, "timeout", s.APIErr)
				failed++
			} else {
				require.True(t, s.Healthz)
				require.Equal(t, [3]string{}, [3]string{s.APIErr, s.MetricsErr, s.ProcErr})
			}
		}
		require.GreaterOrEqual(t, failed, 13)

		played, rows := map[string]bool{}, map[string]bool{}
		for _, r := range recs {
			require.Nil(t, r.Guard)
			if r.Progress != nil {
				played[r.Progress.Row] = true
			}
			if ev := r.Event; ev != nil && ev.At.Before(hung) {
				rows[ev.Row] = true
				if row, _ := soak.RowByID(ev.Row); (ev.Kind == "edit" || ev.Kind == "check") && row.Kind == soak.RowSchedule {
					require.Equal(t, ev.Expect, ev.Got, "%+v", *ev)
				}
			}
		}
		require.Len(t, played, len(soak.Players(x.plan)))
		for _, row := range []string{"config-put", "reload", "edit-live", "edit-outputs", "template-rebuild", "thumbnail"} {
			require.True(t, rows[row], row)
		}
		require.FileExists(t, filepath.Join(x.dir, "state", "judge.json"))
		x.clean()

		// Another version is refused, before anything is written.
		x.mode.Store(coUp)
		x.version.Store("v2.0.3")
		require.ErrorIs(t, orchestrate(x.ctx, x.dir, false, x.deps, x.parts), errOrchVersion)
		require.Len(t, x.records(), len(recs))
	})
}

// clean looks for the soak's secrets, and those that the run made, in all
// that it wrote but the files that hold them.
func (x *coSoak) clean() {
	x.t.Helper()
	secrets := x.secrets.List()
	x.mu.Lock()
	for _, tokens := range x.tokens {
		secrets = append(secrets, tokens...)
	}
	x.mu.Unlock()
	texts := map[string]string{"the log": x.printed()}
	for _, pattern := range []string{"ledger/*", "status.txt", "state/*"} {
		names, err := filepath.Glob(filepath.Join(x.dir, pattern))
		require.NoError(x.t, err)
		for _, name := range names {
			b, err := os.ReadFile(name)
			require.NoError(x.t, err)
			texts[filepath.Base(name)] = string(b)
		}
	}
	require.Greater(x.t, len(texts), 3)
	for name, text := range texts {
		require.NotContains(x.t, text, x.dir, name)
		for _, s := range secrets {
			if s != "" {
				require.False(x.t, strings.Contains(text, s), "%s holds a secret", name)
			}
		}
	}
}

func TestOrchestrateHoldsRow(t *testing.T) {
	coBubble(t, func(p *soak.Plan) { p.Streams = []string{"s-rtmp", "s-srtc"} }, func(t *testing.T, x *coSoak) {
		x.at(3*time.Hour + 45*time.Minute)
		r := x.start(false)
		x.at(3*time.Hour + 50*time.Minute) // past the storm of 03:46:30
		r.stop()
		require.Len(t, coEvents(x.records(), "storm", "storm"), 1)
		require.Equal(t, 1, x.connects["out-srt-long"], "the storm leaves it")
		require.Equal(t, 2, x.connects["out-srt-pass"])
		held := x.tokens["out-srt-long"]
		require.Len(t, held, 1)
		until, err := policy.Verify([]byte(x.secrets.PolicySecret), "s-srtc", held[0], time.Now())
		require.NoError(t, err)
		require.WithinDuration(t, time.Now().Add(soak.HeldTokenLife), until, 10*time.Minute)
		require.NotEqual(t, x.tokens["out-srt-pass"][0], x.tokens["out-srt-pass"][1])
		x.clean()

		// A window of the row plays with the token that is signed already.
		o := &orchRun{table: soak.Players(x.plan), secrets: x.secrets, held: map[string]orchToken{}, guard: soak.NewGuard(nil)}
		pl, ok := o.row("out-srt-long")
		require.True(t, ok)
		first, _, _ := o.target(pl).Token(t.Context())
		time.Sleep(time.Hour)
		again, _, _ := o.visitor(pl).Token(t.Context())
		require.Equal(t, first, again)
	})
}
