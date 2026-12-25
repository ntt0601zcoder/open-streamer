package control

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/auth"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// cbHome and cbSpare are the RTSPS listener's address and the spare one.
const (
	cbHome  = "127.0.0.1:25555"
	cbSpare = "127.0.0.1:25556"
)

// cbCaller is one SRT caller of s-vod.
type cbCaller struct{ from, to time.Time }

// cbCases is what the fake world holds for the operations of cases.go and
// signin.go.
type cbCases struct {
	signIn, signOut http.HandlerFunc // of the two routes, in place of the fake's own
	keepSignIns     bool             // a changed password ends no sign-in
	restartRequired []string         // of every write of the config

	restarts   int
	restartAt  time.Time
	restartFor time.Duration // the stream is away so long after a restart; 0: 3 s
	restartIn  string        // its state meanwhile; "" is starting

	joined    []cbCaller
	noLimit   bool // every caller is let in
	uncounted bool // a refusal is not in the metric
	refused   int

	stuckPort int                       // a port that plays whatever the config says
	portFails string                    // what every play over RTSPS gives; "" is what the port does
	bytes     func(at time.Time) int64  // of the heartbeat at a time; nil: 600 at info, 0 at warn
	unread    func(from time.Time) bool // the journal of that span could not be read
	levels    []cbLevel                 // the levels that were put in force, in order
	signErr   error
	tsFails   string // what the play over HTTP-TS gives
}

// cbLevel is a log level in force from a time on.
type cbLevel struct {
	at    time.Time
	level string
}

func (w *cbWorld) login(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	own := w.cases.signIn
	w.mu.Unlock()
	if own != nil {
		own(rw, r)
		return
	}
	name, password, _ := r.BasicAuth()
	cbJSON(rw, 200, map[string]any{
		"token": w.api.SignIn(soaktest.Login{Name: name, Password: password}), "expires_at": time.Now().Add(auth.SignInLife).UTC(), "idle_sec": soaktest.SignInIdleSec,
	})
}

func (w *cbWorld) logout(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	own := w.cases.signOut
	w.mu.Unlock()
	if own != nil {
		own(rw, r)
		return
	}
	token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	w.api.SignOut(token)
	rw.WriteHeader(204)
}

func (w *cbWorld) restart(rw http.ResponseWriter, r *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, ok := w.config().stream(r.PathValue("name")); !ok {
		cbJSON(rw, 404, nil)
		return
	}
	w.cases.restarts++
	w.cases.restartAt = w.clock.Now()
	cbJSON(rw, 202, map[string]string{"state": "running"})
}

// churnState is the state of s-churn and its generation: as the server's, the
// old one runs on for a second after the restart was asked for. The caller
// holds mu.
func (w *cbWorld) churnState(now time.Time) (state string, generation int) {
	c := &w.cases
	since := now.Sub(c.restartAt)
	away := c.restartFor
	if away == 0 {
		away = 3 * time.Second
	}
	switch {
	case c.restarts == 0:
		return "running", 1
	case since <= time.Second:
		return "running", c.restarts
	case since < away:
		if c.restartIn != "" {
			return c.restartIn, c.restarts + 1
		}
		return "starting", c.restarts + 1
	}
	return "running", c.restarts + 1
}

// callers are the SRT callers of s-vod at a time. The caller holds mu.
func (w *cbWorld) callers(now time.Time) []cbCaller {
	return slices.DeleteFunc(slices.Clone(w.cases.joined), func(c cbCaller) bool { return now.Before(c.from) || !now.Before(c.to) })
}

// fill is player.Burst on the SRT output of s-vod: the n starts are spread
// evenly over 15 s, and the server refuses a caller that finds 48 there.
func (w *cbWorld) fill(ctx context.Context, row string, n int, hold time.Duration) (ok, failed int) {
	now := w.clock.Now()
	w.calls.Record(cbCall{At: now, What: "fill", Name: row, N: n, D: hold})
	w.mu.Lock()
	end := now
	for i := range n {
		at := now.Add(15 * time.Second * time.Duration(i) / time.Duration(n))
		if !w.cases.noLimit && len(w.callers(at)) >= 48 {
			failed++
			if !w.cases.uncounted {
				w.cases.refused++
			}
			continue
		}
		ok++
		end = at.Add(hold)
		w.cases.joined = append(w.cases.joined, cbCaller{at, end})
	}
	w.mu.Unlock()
	_ = w.clock.Sleep(ctx, end.Sub(now))
	return ok, failed
}

func (w *cbWorld) metrics(rw http.ResponseWriter, _ *http.Request) {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, _ = io.WriteString(rw, "# HELP openstreamer_play_refused_total Play requests refused.\n# TYPE openstreamer_play_refused_total counter\n"+
		"openstreamer_play_refused_total{output=\"rtsp\",reason=\"limit\"} 7\n"+
		"openstreamer_play_refused_total{output=\"srt\",reason=\"limit\"} "+strconv.Itoa(5+w.cases.refused)+"\n"+
		"openstreamer_play_refused_total{output=\"srt\",reason=\"policy\"} 9\n")
}

func (w *cbWorld) playRTSPS(_ context.Context, stream string, port int) string {
	w.calls.Record(cbCall{At: w.clock.Now(), What: "play-rtsps", Name: stream, N: port})
	w.mu.Lock()
	defer w.mu.Unlock()
	switch {
	case w.cases.portFails != "":
		return w.cases.portFails
	case port == w.cases.stuckPort, w.config().Server.RTSP.TLSListen == "127.0.0.1:"+strconv.Itoa(port):
		return ""
	}
	return "refused"
}

// logBytes sums the heartbeats of a span, one every 10 s.
func (w *cbWorld) logBytes(from, to time.Time) (sum int64, ok bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.cases.unread != nil && w.cases.unread(from) {
		return 0, false
	}
	for at := from.Truncate(10 * time.Second); !at.After(to); at = at.Add(10 * time.Second) {
		switch {
		case !at.After(from):
		case w.cases.bytes != nil:
			sum += w.cases.bytes(at)
		case w.levelAt(at) != "warn":
			sum += 600
		}
	}
	return sum, true
}

// levelAt is the log level in force at a time. The caller holds mu.
func (w *cbWorld) levelAt(at time.Time) string {
	level := "info"
	for _, l := range w.cases.levels {
		if !l.at.After(at) {
			level = l.level
		}
	}
	return level
}

func (w *cbWorld) signCLI(_ context.Context, stream string, ttl time.Duration) (string, error) {
	w.calls.Record(cbCall{At: w.clock.Now(), What: "sign-cli", Name: stream, D: ttl})
	w.mu.Lock()
	defer w.mu.Unlock()
	return "fixture-cli-token-0123456789", w.cases.signErr
}

func (w *cbWorld) playTS(_ context.Context, stream, token string) string {
	w.calls.Record(cbCall{At: w.clock.Now(), What: "play-ts", Name: stream, Arg: token})
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cases.tsFails
}

// cbWith is a world whose cases set has changed, and a scheduler on it.
func cbWith(t *testing.T, set func(w *cbWorld)) (*cbWorld, *Scheduler) {
	t.Helper()
	w := cbNewWorld(t)
	if set != nil {
		set(w)
	}
	return w, w.scheduler(w.options(1))
}

// section is the server section of the config in force.
func (w *cbWorld) section() cbServer {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.config().Server
}

func TestEditMeta(t *testing.T) {
	w, s := cbWith(t, nil)
	first := w.stream("s-rtmp") // as ossoak init writes it
	require.Equal(t, "soak-meta-a", first.Title)
	require.Equal(t, "The first of the two sets of edit-meta.", first.Description)
	require.Equal(t, []string{"soak", "set-a"}, first.Tags)
	w.operate(s, "edit-meta")
	second := w.stream("s-rtmp")
	require.Equal(t, "soak-meta-b", second.Title)
	require.Equal(t, "The second of the two sets of edit-meta.", second.Description)
	require.Equal(t, []string{"soak", "set-b"}, second.Tags)
	require.Equal(t, spec.ChangeNone, spec.Diff(first, second), "nothing that runs is touched")
	w.operate(s, "edit-meta")
	require.True(t, first.Same(w.stream("s-rtmp")), "the document's own again")
	edits := w.events("edit", "edit-meta")
	require.Equal(t, []string{"metadata>metadata", "metadata>metadata"}, cbPairs(edits))
	require.Equal(t, []string{"s-rtmp"}, edits[0].Streams)
	require.Equal(t, []string{"a>", ">b", "b>", ">a"}, cbPairs(w.events("op", "edit-meta")))
	require.Empty(t, w.events("planned", ""))

	// An edit that touched the stream, and one that failed, which leaves the
	// state it started from.
	w.mu.Lock()
	w.answer["PUT /api/v1/streams/{name}"] = `{"applied":"outputs"}`
	w.mu.Unlock()
	w.operate(s, "edit-meta")
	w.mu.Lock()
	w.refuse["PUT /api/v1/streams/{name}"] = http.StatusServiceUnavailable
	w.mu.Unlock()
	w.operate(s, "edit-meta")
	require.Equal(t, []string{"metadata>outputs", "metadata>http-5xx"}, cbPairs(w.events("edit", "edit-meta"))[2:])
	require.Equal(t, []string{"a>", ">b", "b>", ">b"}, cbPairs(w.events("op", "edit-meta"))[4:])
}

func TestRestartStream(t *testing.T) {
	w, s := cbWith(t, nil)
	begin := w.clock.Now()
	w.operate(s, "restart-stream")
	churn := []string{"s-churn"}
	require.Equal(t, []soak.Event{{At: begin, Row: "restart-stream", Kind: "planned", Streams: churn, Window: 30 * time.Second}}, w.events("planned", ""))
	require.Equal(t, []soak.Event{{At: begin, Row: "restart-stream", Kind: "edit", Streams: churn, Expect: "restarted", Got: "restarted"}}, w.events("edit", ""))
	// The generation that runs on for a moment is not the one that runs again.
	require.Equal(t, []soak.Event{{At: begin.Add(3 * time.Second), Row: "restart-stream", Kind: "check", Streams: churn, Expect: "running", Got: "running"}}, w.events("check", ""))
	require.Equal(t, []string{"POST /api/v1/streams/s-churn/restart"}, w.requests(http.MethodPost))

	for name, c := range map[string]struct {
		set   func(w *cbWorld)
		edit  string
		check []string
	}{
		"a stream that stays away": {func(w *cbWorld) { w.cases.restartFor, w.cases.restartIn = time.Hour, "backoff" }, "restarted", []string{"running>backoff"}},
		"a state of no word":       {func(w *cbWorld) { w.cases.restartFor, w.cases.restartIn = time.Hour, "elsewhere" }, "restarted", []string{"running>other"}},
		"no restart at all":        {func(w *cbWorld) { w.answer["POST /api/v1/streams/{name}/restart"] = "{}" }, "restarted", []string{"running>unchanged"}},
		"a refusal":                {func(w *cbWorld) { w.refuse["POST /api/v1/streams/{name}/restart"] = http.StatusConflict }, "http-4xx", nil},
		"no status": {func(w *cbWorld) {
			w.answer["GET /api/v1/streams/{name}/status"] = "{"
		}, "restarted", []string{"running>parse"}},
	} {
		w, s := cbWith(t, c.set)
		begin := w.clock.Now()
		w.operate(s, "restart-stream")
		require.Equal(t, []string{"restarted>" + c.edit}, cbPairs(w.events("edit", "")), name)
		checks := w.events("check", "")
		require.Equal(t, c.check, cbPairs(checks), name)
		if c.check != nil {
			require.Equal(t, begin.Add(30*time.Second), checks[0].At, name)
		}
	}
}

func TestPlayerLimit(t *testing.T) {
	w, s := cbWith(t, nil)
	begin := w.clock.Now()
	w.operate(s, "player-limit")
	require.Equal(t, []cbCall{
		{At: begin, What: "fill", Name: "player-limit", N: 48, D: 25 * time.Second},
		{At: begin.Add(19 * time.Second), What: "fill", Name: "player-limit", N: 1, D: 2 * time.Second},
	}, w.called("fill"))
	checks := w.events("check", "")
	require.Equal(t, []string{"admitted>admitted", "limit>limit"}, cbPairs(checks))
	require.InDelta(t, 48, checks[0].Value, 0)
	require.Equal(t, []string{"s-vod"}, checks[0].Streams)
	ops := w.events("op", "player-limit")
	require.Less(t, ops[1].At.Sub(ops[0].At), 45*time.Second, "inside its length")
	w.mu.Lock()
	require.Len(t, w.callers(begin.Add(19*time.Second)), 48, "all of them are there when the one more comes")
	require.Len(t, w.callers(begin.Add(5*time.Second)), 17)
	require.Empty(t, w.callers(ops[1].At))
	w.mu.Unlock()

	// One more that came at second 5 would find room.
	w, _ = cbWith(t, nil)
	crowd := make(chan int)
	go func() {
		ok, _ := w.fill(w.ctx, "x", 48, 25*time.Second)
		crowd <- ok
	}()
	w.clock.BlockUntil(t, 1)
	w.clock.Advance(5 * time.Second)
	go func() {
		ok, _ := w.fill(w.ctx, "x", 1, 2*time.Second)
		crowd <- ok
	}()
	w.clock.BlockUntil(t, 2)
	w.clock.Advance(time.Minute)
	require.Equal(t, []int{1, 48}, slices.Sorted(slices.Values([]int{<-crowd, <-crowd})))

	for name, c := range map[string]struct {
		set   func(w *cbWorld)
		want  []string
		value float64
	}{
		"no limit":                    {func(w *cbWorld) { w.cases.noLimit = true }, []string{"admitted>admitted", "limit>admitted"}, 48},
		"a refusal that is not of it": {func(w *cbWorld) { w.cases.uncounted = true }, []string{"admitted>admitted", "limit>refused"}, 48},
		"a place that was taken": {func(w *cbWorld) {
			w.cases.joined = []cbCaller{{cbT0, cbT0.Add(time.Hour)}}
		}, []string{"admitted>refused", "limit>refused"}, 47},
		"no metrics": {func(w *cbWorld) { w.answer["GET /metrics"] = "{" }, []string{"admitted>admitted", "limit>parse"}, 48},
		"metrics refused": {func(w *cbWorld) {
			w.refuse["GET /metrics"] = http.StatusServiceUnavailable
		}, []string{"admitted>admitted", "limit>http-5xx"}, 48},
	} {
		w, s := cbWith(t, c.set)
		w.operate(s, "player-limit")
		checks := w.events("check", "")
		require.Equal(t, c.want, cbPairs(checks), name)
		require.InDelta(t, c.value, checks[0].Value, 0, name)
	}
}

// TestPlayerLimitEnds: a run that ends before the one more comes sends none,
// and records nothing of the ones that it cut.
func TestPlayerLimitEnds(t *testing.T) {
	w, s := cbWith(t, nil)
	ctx, end := context.WithCancel(context.Background())
	task := w.beginIn(ctx, s, "player-limit")
	w.settle(s)
	w.clock.Advance(10 * time.Second)
	end()
	w.drive(s, task)
	require.Len(t, w.called("fill"), 1)
	require.Empty(t, w.events("check", ""))
}

func TestListenerMove(t *testing.T) {
	w, s := cbWith(t, nil)
	begin := w.clock.Now()
	var listened []string // after each edit
	w.after["PUT /api/v1/config"] = func() { listened = append(listened, w.section().RTSP.TLSListen) }
	w.operate(s, "listener-move")
	require.Equal(t, []string{cbSpare, "", cbHome}, listened)
	require.Equal(t, []soak.Event{{
		At: begin, Row: "listener-move", Kind: "planned", Streams: []string{"s-rtmp", "s-rtmps", "s-rtp"}, Window: 2 * time.Minute,
	}}, w.events("planned", ""))
	require.Equal(t, []string{"unchanged>unchanged", "unchanged>unchanged", "unchanged>unchanged"}, cbPairs(w.events("edit", "")))
	checks := w.events("check", "")
	require.Equal(t, []string{"closed>closed", "open>open", "closed>closed", "closed>closed", "open>open", "closed>closed"}, cbPairs(checks))
	plays := w.called("play-rtsps")
	for i, play := range plays {
		require.Equal(t, cbCall{At: begin.Add(time.Duration(i/2) * 30 * time.Second), What: "play-rtsps", Name: "s-rtmp", N: 25555 + i%2}, play)
		require.InDelta(t, play.N, checks[i].Value, 0)
	}
	require.Len(t, plays, 6)
	require.Equal(t, begin.Add(2*time.Minute), w.clock.Now(), "it keeps its streams through the window")
	require.Contains(t, string(w.text), cbHash, "the masks are the server's to resolve")

	same := []string{"unchanged>unchanged", "unchanged>unchanged", "unchanged>unchanged"}
	for name, c := range map[string]struct {
		set    func(w *cbWorld)
		edits  []string
		checks []string
	}{
		"a port that stays open": {
			func(w *cbWorld) { w.cases.stuckPort = 25555 }, same,
			[]string{"closed>open", "open>open", "closed>open", "closed>closed", "open>open", "closed>closed"},
		},
		"ports that answer and play nothing": {
			func(w *cbWorld) { w.cases.portFails = "tls" }, same,
			[]string{"closed>open", "open>closed", "closed>open", "closed>open", "open>closed", "closed>open"},
		},
		"a key that waits for a restart": {
			func(w *cbWorld) { w.cases.restartRequired = []string{"server.rtsp.tls_listen"} },
			[]string{"unchanged>differs", "unchanged>differs", "unchanged>differs"},
			[]string{"closed>closed", "open>open", "closed>closed", "closed>closed", "open>open", "closed>closed"},
		},
		"a first edit that is refused": {
			func(w *cbWorld) { w.refuse["PUT /api/v1/config"] = http.StatusUnprocessableEntity },
			[]string{"unchanged>http-4xx", "unchanged>unchanged", "unchanged>unchanged"},
			[]string{"closed>closed", "closed>closed", "open>open", "closed>closed"},
		},
		"an edit that touches a stream": {
			func(w *cbWorld) {
				w.answer["PUT /api/v1/config"] = `{"streams":[{"name":"s-rtp","applied":"rebuild"},{"name":"s-fo","applied":"unchanged"}]}`
			},
			[]string{"unchanged>rebuild", "unchanged>rebuild", "unchanged>rebuild"},
			[]string{"closed>open", "open>closed", "closed>open", "closed>closed", "open>open", "closed>closed"},
		},
	} {
		w, s := cbWith(t, c.set)
		w.operate(s, "listener-move")
		require.Equal(t, c.edits, cbPairs(w.events("edit", "")), name)
		require.Equal(t, c.checks, cbPairs(w.events("check", "")), name)
		require.Equal(t, cbHome, w.section().RTSP.TLSListen, name)
	}

	// A last edit that is refused is asked for once more.
	w, s = cbWith(t, nil)
	edits := 0
	w.after["PUT /api/v1/config"] = func() {
		if edits++; edits == 2 {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.refuse["PUT /api/v1/config"] = http.StatusServiceUnavailable
		}
	}
	w.operate(s, "listener-move")
	require.Equal(t, "unchanged>http-5xx", cbPairs(w.events("edit", ""))[2])
	require.Equal(t, cbHome, w.section().RTSP.TLSListen)
	require.Equal(t, 4, edits)

	// So it is when the run ends while the listener is away; and an edit of
	// that end that the server is still at is waited for.
	w, s = cbWith(t, nil)
	ctx, end := context.WithCancel(context.Background())
	task := w.beginIn(ctx, s, "listener-move")
	w.settle(s)
	require.Equal(t, cbSpare, w.section().RTSP.TLSListen)
	w.mu.Lock()
	w.refuse["PUT /api/v1/config"] = http.StatusPreconditionFailed
	w.mu.Unlock()
	recorded := len(w.recorded.All())
	end()
	w.drive(s, task)
	require.Equal(t, cbHome, w.section().RTSP.TLSListen)
	require.Len(t, w.recorded.All(), recorded, "nothing is recorded after the end")
}

func TestLogLevel(t *testing.T) {
	w, s := cbWith(t, nil)
	begin := w.clock.Now()
	w.operate(s, "log-level")
	w.mu.Lock()
	require.Equal(t, []cbLevel{{begin, "warn"}, {begin.Add(70 * time.Second), "info"}}, w.cases.levels)
	w.mu.Unlock()
	require.Equal(t, "info", w.section().Log.Level)
	require.Equal(t, []string{"unchanged>unchanged", "ok>ok", "unchanged>unchanged", "ok>ok"}, cbPairs(w.events("edit", "")))
	checks := w.events("check", "")
	require.Equal(t, []string{"warn>warn", "quiet>quiet", "info>info", "lines>lines"}, cbPairs(checks))
	require.InDelta(t, 0, checks[1].Value, 0)
	require.InDelta(t, 3600, checks[3].Value, 0)
	require.Equal(t, begin.Add(140*time.Second), w.events("op", "log-level")[1].At, "inside its 150 s")
	requests := slices.DeleteFunc(w.requests(""), func(r string) bool { return r == "GET /api/v1/streams" || r == "GET /api/v1/assets/mark.png" })
	level := []string{"GET /api/v1/config", "PUT /api/v1/config", "POST /api/v1/reload", "GET /api/v1/config"}
	require.Equal(t, slices.Concat([]string{"GET /api/v1/config"}, level, level), requests)

	at := func(s int) time.Time { return cbT0.Add(time.Duration(s) * time.Second) }
	// minutes are the bytes of a heartbeat in the quiet minute and in the one
	// at info again. Each of the minute before the edit has 600.
	minutes := func(quiet, again int64) func(time.Time) int64 {
		return func(now time.Time) int64 {
			switch {
			case now.After(at(80)):
				return again
			case now.After(at(10)):
				return quiet
			}
			return 600
		}
	}
	for name, c := range map[string]struct {
		set  func(w *cbWorld)
		want []string
	}{
		"one warning in the quiet minute": {func(w *cbWorld) {
			w.cases.bytes = func(now time.Time) int64 {
				switch {
				case now.Equal(at(40)):
					return 899 // under a quarter of the 3600 before
				case now.After(at(10)) && !now.After(at(70)):
					return 0
				}
				return 600
			}
		}, []string{"warn>warn", "quiet>quiet", "info>info", "lines>lines"}},
		"a quarter is not quiet": {func(w *cbWorld) {
			w.cases.bytes = func(now time.Time) int64 {
				if now.After(at(10)) && !now.After(at(70)) {
					return 150
				}
				return 600
			}
		}, []string{"warn>warn", "quiet>lines", "info>info", "lines>lines"}},
		"half is enough lines": {
			func(w *cbWorld) { w.cases.bytes = minutes(100, 300) },
			[]string{"warn>warn", "quiet>quiet", "info>info", "lines>lines"},
		},
		"lines that do not come back": {
			func(w *cbWorld) { w.cases.bytes = minutes(0, 0) },
			[]string{"warn>warn", "quiet>quiet", "info>info", "lines>quiet"},
		},
		"four times the quiet minute is enough lines": {
			func(w *cbWorld) { w.cases.bytes = minutes(50, 200) },
			[]string{"warn>warn", "quiet>quiet", "info>info", "lines>lines"},
		},
		"less than four times the quiet minute": {
			func(w *cbWorld) { w.cases.bytes = minutes(50, 199) },
			[]string{"warn>warn", "quiet>quiet", "info>info", "lines>quiet"},
		},
		"less than half, with no journal in the quiet minute": {func(w *cbWorld) {
			w.cases.bytes = minutes(0, 299)
			w.cases.unread = func(from time.Time) bool { return from.Equal(at(10)) }
		}, []string{"warn>warn", "skipped>skipped", "info>info", "lines>quiet"}},
		"no journal before the edit": {
			func(w *cbWorld) { w.cases.unread = func(from time.Time) bool { return from.Before(cbT0) } },
			[]string{"warn>warn", "skipped>skipped", "info>info", "skipped>skipped"},
		},
		"no journal in the quiet minute": {
			func(w *cbWorld) { w.cases.unread = func(from time.Time) bool { return from.Equal(at(10)) } },
			[]string{"warn>warn", "skipped>skipped", "info>info", "lines>lines"},
		},
		"a journal that was empty": {
			func(w *cbWorld) { w.cases.bytes = func(time.Time) int64 { return 0 } },
			[]string{"warn>warn", "skipped>skipped", "info>info", "skipped>skipped"},
		},
		"an edit that is refused": {
			func(w *cbWorld) { w.refuse["PUT /api/v1/config"] = http.StatusUnprocessableEntity },
			[]string{"info>info"},
		},
		"a reload that fails": {
			func(w *cbWorld) { w.refuse["POST /api/v1/reload"] = http.StatusConflict },
			[]string{"info>info"},
		},
	} {
		w, s := cbWith(t, c.set)
		w.operate(s, "log-level")
		require.Equal(t, c.want, cbPairs(w.events("check", "")), name)
		require.Equal(t, "info", w.section().Log.Level, name)
	}

	// A reload that does not keep the edit.
	w, s = cbWith(t, nil)
	w.after["POST /api/v1/reload"] = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		text, err := schedEdit(w.text, schedSetLevel("error"))
		require.NoError(t, err)
		w.changed(text)
	}
	w.operate(s, "log-level")
	require.Equal(t, []string{"warn>other", "info>other"}, cbPairs(w.events("check", "")))

	// Without a journal nothing is judged by it.
	w = cbNewWorld(t)
	o := w.options(1)
	o.LogBytes = nil
	s = w.scheduler(o)
	w.operate(s, "log-level")
	require.Equal(t, []string{"warn>warn", "skipped>skipped", "info>info", "skipped>skipped"}, cbPairs(w.events("check", "")))

	// A run that ends in the quiet minute leaves info behind.
	w, s = cbWith(t, nil)
	ctx, end := context.WithCancel(context.Background())
	task := w.beginIn(ctx, s, "log-level")
	w.settle(s)
	require.Equal(t, "warn", w.section().Log.Level)
	end()
	w.drive(s, task)
	require.Equal(t, "info", w.section().Log.Level)
}

func TestCLIToken(t *testing.T) {
	w := cbNewWorld(t)
	// The guard forgets by the wall clock: the token's life must not be over
	// by it.
	w.clock.Advance(max(0, time.Since(cbT0)))
	o := w.options(1)
	o.Guard = soak.NewGuard(nil)
	guarded := false
	o.PlayTS = func(ctx context.Context, stream, token string) string {
		guarded = slices.Contains(o.Guard.Find([]byte(token)), "secret")
		return w.playTS(ctx, stream, token)
	}
	s := w.scheduler(o)
	begin := w.clock.Now()
	w.operate(s, "cli-token")
	require.Equal(t, []cbCall{{At: begin, What: "sign-cli", Name: "s-srtc", D: 5 * time.Minute}}, w.called("sign-cli"))
	require.Equal(t, []cbCall{{At: begin, What: "play-ts", Name: "s-srtc", Arg: "fixture-cli-token-0123456789"}}, w.called("play-ts"))
	require.True(t, guarded, "the guard knows the token before it is used")
	require.Equal(t, []soak.Event{
		{At: begin, Row: "cli-token", Kind: "check", Streams: []string{"s-srtc"}, Expect: "admitted", Got: "admitted"},
	}, w.events("check", ""))

	for name, c := range map[string]struct {
		set  func(w *cbWorld)
		want string
	}{
		"a token that is refused": {func(w *cbWorld) { w.cases.tsFails = "http-4xx" }, "admitted>refused"},
		"a play that stalls":      {func(w *cbWorld) { w.cases.tsFails = "timeout" }, "admitted>timeout"},
		"a binary that fails":     {func(w *cbWorld) { w.cases.signErr = errors.New("fixture-cli-token in an error") }, "admitted>error"},
	} {
		w, s := cbWith(t, c.set)
		w.operate(s, "cli-token")
		require.Equal(t, []string{c.want}, cbPairs(w.events("check", "")), name)
	}
}

// TestCasesSkipped: an operation that the run gave no means for does
// nothing, and its record says so.
func TestCasesSkipped(t *testing.T) {
	for _, c := range []struct {
		row   string
		strip func(o *Options)
	}{
		{"player-limit", func(o *Options) { o.Fill = nil }},
		{"listener-move", func(o *Options) { o.PlayRTSPS = nil }},
		{"cli-token", func(o *Options) { o.SignCLI = nil }},
		{"cli-token", func(o *Options) { o.PlayTS = nil }},
	} {
		w := cbNewWorld(t)
		o := w.options(1)
		c.strip(&o)
		s := w.scheduler(o)
		asked := len(w.api.Requests())
		w.operate(s, c.row)
		require.Equal(t, []string{">", ">skipped"}, cbPairs(w.events("", c.row)), c.row)
		require.Len(t, w.api.Requests(), asked, c.row)
		require.Empty(t, w.calls.All(), c.row)
	}
}

// TestRunPutsBackWhatWasLeft: a tool that was killed in listener-move or in
// log-level leaves the server without its listener or its lines, and the
// next one puts them back at its start.
func TestRunPutsBackWhatWasLeft(t *testing.T) {
	leave := func(t *testing.T, port int, level string) *cbWorld {
		w := cbNewWorld(t)
		for _, change := range []func(*cbWorld) ([]byte, error){
			func(w *cbWorld) ([]byte, error) { return schedEdit(w.text, schedSetRTSPS(port)) },
			func(w *cbWorld) ([]byte, error) { return schedEdit(w.text, schedSetLevel(level)) },
		} {
			text, err := change(w)
			require.NoError(t, err)
			w.changed(text)
		}
		return w
	}
	for name, c := range map[string]struct {
		port    int
		level   string
		skip    []string
		puts    int
		planned int
		want    cbServerWant
	}{
		"nothing":            {port: 25555, level: "info", want: cbServerWant{cbHome, "info"}},
		"the spare port":     {port: 25556, level: "info", puts: 1, planned: 1, want: cbServerWant{cbHome, "info"}},
		"no listener":        {port: 0, level: "info", puts: 1, planned: 1, want: cbServerWant{cbHome, "info"}},
		"the level":          {port: 25555, level: "warn", puts: 1, want: cbServerWant{cbHome, "info"}},
		"a level of another": {port: 25555, level: "debug", want: cbServerWant{cbHome, "debug"}},
		"both":               {port: 0, level: "warn", puts: 2, planned: 1, want: cbServerWant{cbHome, "info"}},
		"rows that never run": {
			port: 0, level: "warn", skip: []string{"listener-move", "log-level"}, want: cbServerWant{"", "warn"},
		},
	} {
		w := leave(t, c.port, c.level)
		o := w.options(1)
		o.Skip = c.skip
		w.start(o)
		require.Len(t, w.requests(http.MethodPut), c.puts, name)
		require.Len(t, w.events("planned", "listener-move"), c.planned, name)
		require.Equal(t, c.want, cbServerWant{w.section().RTSP.TLSListen, w.section().Log.Level}, name)
	}

	// A config that has no such section is left as it is.
	w := cbNewWorld(t)
	w.answer["GET /api/v1/config"] = "version: 1\n"
	w.start(w.options(1))
	require.Empty(t, w.requests(http.MethodPut))
}

type cbServerWant struct{ listen, level string }

func TestSchedEdit(t *testing.T) {
	const text = `# the soak's config
server:
  rtsp:
    listen: 127.0.0.1:25554
    tls_listen: 127.0.0.1:25555 # RTSPS
    udp: true
  log:
    level: info
users:
  - name: soak-editor
    password: xxxxx
  - name: soak-viewer
    password: xxxxx
`
	for name, c := range map[string]struct {
		change func() ([]byte, error)
		want   string
	}{
		"another port": {
			func() ([]byte, error) { return schedEdit([]byte(text), schedSetRTSPS(25556)) },
			"tls_listen: 127.0.0.1:25556 # RTSPS",
		},
		"a level":    {func() ([]byte, error) { return schedEdit([]byte(text), schedSetLevel("warn")) }, "level: warn\n"},
		"a password": {func() ([]byte, error) { return schedEdit([]byte(text), schedSetPassword("soak-viewer", cbHash)) }, "soak-viewer\n    password: " + cbHash},
	} {
		out, err := c.change()
		require.NoError(t, err, name)
		require.Contains(t, string(out), c.want, name)
		require.Contains(t, string(out), "# the soak's config", name)
		require.Contains(t, string(out), "soak-editor\n    password: xxxxx", name)
	}
	gone, err := schedEdit([]byte(text), schedSetRTSPS(0))
	require.NoError(t, err)
	require.NotContains(t, string(gone), "tls_listen")
	require.Contains(t, string(gone), "udp: true")
	again, err := schedEdit(gone, schedSetRTSPS(0))
	require.NoError(t, err)
	require.Equal(t, string(gone), string(again))
	back, err := schedEdit(gone, schedSetRTSPS(25555))
	require.NoError(t, err)
	require.Contains(t, string(back), "tls_listen: 127.0.0.1:25555\n")

	for name, change := range map[string]func() ([]byte, error){
		"no server":   func() ([]byte, error) { return schedEdit([]byte("version: 1\n"), schedSetRTSPS(1)) },
		"none at all": func() ([]byte, error) { return schedEdit([]byte("version: 1\n"), schedSetRTSPS(0)) },
		"no log":      func() ([]byte, error) { return schedEdit([]byte("server: {}\n"), schedSetLevel("warn")) },
		"no user":     func() ([]byte, error) { return schedEdit([]byte("users: []\n"), schedSetPassword("x", "y")) },
	} {
		_, err := change()
		require.EqualError(t, err, "control: edit the config: parse", name)
	}
}
