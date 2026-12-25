package load_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/load"
)

// testPlan has every stream.
func testPlan() soak.Plan {
	return soak.Plan{
		APIHost: "127.0.0.1", Ports: soak.DefaultPorts(), Layout: soak.InstallLayout(), Images: soak.PinnedImages(),
		NVENC: true, SourceHeight: 360, VODSeconds: 600,
		Streams: []string{
			"s-rtmp", "s-rtmps", "s-rtsp", "s-hls", "s-srtl", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-vod", "s-fo",
			"abr-sw", "abr-nv", "abr-churn", "s-tpl", "s-churn", "abr-loop", "s-av1",
		},
	}
}

func testSecrets() soak.Secrets {
	return soak.Secrets{
		Editor: soak.User{Name: "soak-editor", Password: "made-editor"}, Viewer: soak.User{Name: "soak-viewer", Password: "made-viewer"},
		TokenSecret: "made-token", PolicySecret: "made-policy", HookSecret: "made-hook", SRTPassphrase: "made-output",
		HookHeader: "made-header", MTXReadPass: "made-read", MTXPubPass: "made-publish", SRTInPassphrase: "made-input", SRTStreamS: "made-id",
	}
}

// byName is the spec of a name, which must be there.
func byName(t *testing.T, specs []load.Spec, name string) load.Spec {
	t.Helper()
	i := slices.IndexFunc(specs, func(s load.Spec) bool { return s.Name == name })
	require.GreaterOrEqual(t, i, 0, "no spec %s", name)
	return specs[i]
}

// after are the values that follow each flag in args.
func after(args []string, flag string) []string {
	var out []string
	for i, a := range args {
		if a == flag && i+1 < len(args) {
			out = append(out, args[i+1])
		}
	}
	return out
}

// fakeDocker is the state of one testdata/fake-docker.sh.
type fakeDocker struct{ dir, bin string }

func newFakeDocker(t *testing.T) fakeDocker {
	t.Helper()
	script, err := filepath.Abs("testdata/fake-docker.sh")
	require.NoError(t, err)
	dir := t.TempDir()
	d := fakeDocker{dir: dir, bin: filepath.Join(dir, "docker")}
	// A link, and no copy: a script that another test's fork still holds open
	// for writing cannot be run.
	require.NoError(t, os.Symlink(script, d.bin))
	require.NoError(t, os.Mkdir(filepath.Join(dir, "c"), 0o755))
	return d
}

func (d fakeDocker) set(t *testing.T, name, text string) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(d.dir, name), []byte(text), 0o600))
}

func (d fakeDocker) unset(t *testing.T, name string) {
	t.Helper()
	require.NoError(t, os.Remove(filepath.Join(d.dir, name)))
}

// there are the names of the containers.
func (d fakeDocker) there(t *testing.T) []string {
	t.Helper()
	es, err := os.ReadDir(filepath.Join(d.dir, "c"))
	require.NoError(t, err)
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

// calls are the arguments of each call of one command.
func (d fakeDocker) calls(t *testing.T, cmd string) [][]string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(d.dir, "log"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	require.NoError(t, err)
	var out [][]string
	for call := range strings.SplitSeq(strings.TrimSuffix(string(b), "--\n"), "--\n") {
		args := strings.Split(strings.TrimSuffix(call, "\n"), "\n")
		if args[0] == cmd {
			out = append(out, args)
		}
	}
	return out
}

// soon waits for cond, at most 10 s.
func soon(t *testing.T, what string, cond func() bool) {
	t.Helper()
	require.Eventually(t, cond, 10*time.Second, 10*time.Millisecond, "%s", what)
}

// step is a start or a stop of a fakeRunner, and when.
type step struct {
	at   time.Duration
	what string
}

// fakeRunner starts nothing, and says when it was asked.
type fakeRunner struct {
	began   time.Time
	adopts  bool
	out     func(s load.Spec) string // what a spec prints
	exits   error                    // how each ends
	lines   int                      // how many each prints on stderr
	runsFor time.Duration            // how long each runs; 0: until it is stopped
	lasts   time.Duration            // how long each runs on after its context
	fails   func() error             // of each start

	mu    sync.Mutex
	steps []step
	specs []load.Spec
	procs map[string]*fakeProc
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{began: time.Now(), procs: map[string]*fakeProc{}}
}

type fakeProc struct {
	r       *fakeRunner
	s       load.Spec
	started time.Time
	done    chan struct{}
	once    sync.Once
	stuck   error // of Stop
}

func (r *fakeRunner) step(what string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.steps = append(r.steps, step{time.Since(r.began), what})
}

func (r *fakeRunner) all() []step {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.steps)
}

func (r *fakeRunner) proc(name string) *fakeProc {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.procs[name]
}

func (r *fakeRunner) Start(ctx context.Context, s load.Spec) (load.Proc, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.fails != nil {
		if err := r.fails(); err != nil {
			r.step("fail " + s.Name)
			return nil, err
		}
	}
	r.step("start " + s.Name)
	p := &fakeProc{r: r, s: s, started: time.Now(), done: make(chan struct{})}
	r.mu.Lock()
	r.specs = append(r.specs, s)
	r.procs[s.Name] = p
	r.mu.Unlock()
	if r.runsFor > 0 {
		time.AfterFunc(r.runsFor, p.end)
	}
	context.AfterFunc(ctx, func() { // as Wait of a real one returns with ctx
		time.Sleep(r.lasts)
		p.end()
	})
	return p, nil
}

// end is an exit by itself.
func (p *fakeProc) end() { p.once.Do(func() { close(p.done) }) }

func (p *fakeProc) Wait() error { <-p.done; return p.r.exits }

func (p *fakeProc) Stop(context.Context) error {
	if p.stuck != nil {
		return p.stuck
	}
	p.r.step("stop " + p.s.Name)
	p.end()
	return nil
}

func (p *fakeProc) StderrLines() int {
	if !p.s.CountStderr {
		return 0
	}
	return p.r.lines
}

func (p *fakeProc) Stdout() []byte {
	if p.r.out == nil || !p.s.KeepStdout {
		return nil
	}
	return []byte(p.r.out(p.s))
}
func (p *fakeProc) StartedAt() time.Time { return p.started }
func (p *fakeProc) Adopted() bool        { return p.r.adopts }

// sourceEvents are the events of a recorder, as "kind got streams".
func sourceEvents(t *testing.T, recs []soak.Record) []string {
	t.Helper()
	out := make([]string, 0, len(recs))
	for _, r := range recs {
		require.Equal(t, "event", r.Kind)
		require.NotNil(t, r.Event)
		_, ok := soak.RowByID(r.Event.Row)
		assert.True(t, ok, "the row %q", r.Event.Row)
		out = append(out, strings.TrimSpace(string(r.Event.Kind)+" "+r.Event.Got)+" "+strings.Join(r.Event.Streams, ","))
	}
	return out
}
