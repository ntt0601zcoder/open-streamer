package control

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// cbActivations are the manual switches that reached the fake server, each
// as its time after begin and its input.
func (w *cbWorld) activations(begin time.Time) map[time.Duration]string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := map[time.Duration]string{}
	for _, wr := range w.writes {
		if wr.Method == http.MethodPost {
			out[wr.At.Sub(begin)] = wr.Path
		}
	}
	return out
}

// pinned is the input that the fake server has pinned; -1: none.
func (w *cbWorld) pinned() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pin
}

func TestFailoverPolledEverySecond(t *testing.T) {
	w := cbNewWorld(t)
	w.switchAfter = 7400 * time.Millisecond
	s := w.scheduler(w.options(1))
	begin := w.clock.Now()
	w.operate(s, "failover")
	pauses := w.called("pause")
	require.Equal(t, []cbCall{{At: begin, What: "pause", Name: "src-fo", D: 3 * time.Minute}}, pauses)
	events := w.events("active-input", "")
	require.Len(t, events, 2)
	// Within a second of the switch, and of the fail-back.
	require.Equal(t, soak.Event{At: begin.Add(8 * time.Second), Row: "failover", Kind: "active-input", Streams: []string{"s-fo"}, Value: 1}, events[0])
	require.Equal(t, soak.Event{At: begin.Add(190 * time.Second), Row: "failover", Kind: "active-input", Streams: []string{"s-fo"}, Value: 0}, events[1])
	planned := w.events("planned", "")
	require.Equal(t, []soak.Event{{At: begin, Row: "failover", Kind: "planned", Streams: []string{"s-fo", "s-vod"}, Window: 270 * time.Second}}, planned)

	// The status was read once a second from the pause to the fail-back.
	w.mu.Lock()
	reads := slices.Clone(w.foReads)
	w.mu.Unlock()
	require.Greater(t, len(reads), 190)
	for i, at := range reads[:191] {
		require.Equal(t, begin.Add(time.Duration(i)*time.Second), at)
	}
	for _, r := range w.api.Requests() {
		if r.Path == "/api/v1/streams/s-fo/status" {
			require.Equal(t, "soak-viewer", r.User)
		}
	}
}

func TestManualSwitch(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	begin := w.clock.Now()
	w.operate(s, "failover")
	// After the fail-back, the backup is pinned, and 20 s later released.
	require.Equal(t, map[time.Duration]string{
		190 * time.Second: "/api/v1/streams/s-fo/inputs/1/activate",
		210 * time.Second: "/api/v1/streams/s-fo/inputs/0/activate",
	}, w.activations(begin))
	edits := w.events("edit", "failover")
	require.Equal(t, []string{"pinned>pinned", "cleared>cleared"}, cbPairs(edits))
	require.Equal(t, begin.Add(210*time.Second), edits[0].At)
	require.Equal(t, begin.Add(211*time.Second), edits[1].At)
	require.Equal(t, []string{"s-fo"}, edits[0].Streams)
	// No change of the active input is recorded after the fail-back.
	inputs := w.events("active-input", "")
	require.Len(t, inputs, 2)
	require.Equal(t, begin.Add(190*time.Second), inputs[1].At)
	require.Equal(t, begin.Add(211*time.Second), w.events("op", "failover")[1].At)
	require.Equal(t, begin.Add(270*time.Second), w.clock.Now(), "it keeps the streams through its window")
	for _, r := range w.api.Requests() {
		if r.Method == http.MethodPost {
			require.Equal(t, "soak-editor", r.User)
		}
	}

	for name, c := range map[string]struct {
		prepare func(w *cbWorld)
		edits   []string
		posts   []string
		inputs  int
	}{
		"a pin that the server drops after 10 s": {
			func(w *cbWorld) { w.unpinAfter = 10 * time.Second },
			[]string{"pinned>failback", "cleared>cleared"},
			[]string{"1", "0"},
			2,
		},
		"a stream that never fails back": {
			func(w *cbWorld) { w.neverBack = true },
			nil, nil, 1,
		},
		"a fail-back past its cap": {
			func(w *cbWorld) { w.backAfter = 60 * time.Second },
			nil, nil, 2,
		},
		"a stream that never switched": {
			func(w *cbWorld) { w.switchAfter = time.Hour },
			[]string{"pinned>pinned", "cleared>cleared"},
			[]string{"1", "0"},
			0,
		},
		"a source that cannot be paused": {
			func(w *cbWorld) { w.sourceErr = errors.New("fixture") },
			[]string{"ok>error", "pinned>pinned", "cleared>cleared"},
			[]string{"1", "0"},
			0,
		},
		"a pin that is refused": {
			func(w *cbWorld) {
				w.refuse["POST /api/v1/streams/{name}/inputs/{index}/activate"] = http.StatusConflict
			},
			[]string{"pinned>http-4xx", "cleared>cleared"},
			[]string{"1", "0"},
			2,
		},
		"a pin that builds the stream again": {
			func(w *cbWorld) { w.rebuildOnPin = true },
			[]string{"pinned>rebuild", "cleared>rebuild"},
			[]string{"1", "0"},
			2,
		},
		"a pin that the server counts as a rebuild": {
			func(w *cbWorld) { w.countOnPin = true },
			[]string{"pinned>rebuild", "cleared>rebuild"},
			[]string{"1", "0"},
			2,
		},
		"a pin that stays": {
			func(w *cbWorld) { w.stickyPin = true },
			[]string{"pinned>pinned", "cleared>pinned"},
			[]string{"1", "0"},
			2,
		},
		"a status that cannot be read": {
			func(w *cbWorld) {
				w.before["POST /api/v1/streams/{name}/inputs/{index}/activate"] = func() {
					w.mu.Lock()
					defer w.mu.Unlock()
					w.answer["GET /api/v1/streams/{name}/status"] = "{"
				}
			},
			[]string{"pinned>parse", "cleared>parse"},
			[]string{"1", "0"},
			2,
		},
	} {
		w := cbNewWorld(t)
		s := w.scheduler(w.options(1))
		w.mu.Lock()
		c.prepare(w)
		w.mu.Unlock()
		begin := w.clock.Now()
		w.operate(s, "failover")
		require.Equal(t, c.edits, cbPairs(w.events("edit", "failover")), name)
		posts := w.requests(http.MethodPost)
		for i, r := range posts {
			posts[i] = r[len("POST /api/v1/streams/s-fo/inputs/"):][:1]
		}
		require.Equal(t, c.posts, posts, name)
		require.Len(t, w.events("active-input", ""), c.inputs, name)
		require.Equal(t, begin.Add(270*time.Second), w.clock.Now(), name)
	}

	// A release that is refused is asked once more, so that no pin stays.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	w.mu.Lock()
	requests := 0
	w.before["POST /api/v1/streams/{name}/inputs/{index}/activate"] = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if requests++; requests == 2 {
			w.refuse["POST /api/v1/streams/{name}/inputs/{index}/activate"] = http.StatusServiceUnavailable
		}
	}
	w.mu.Unlock()
	w.operate(s, "failover")
	require.Equal(t, []string{"pinned>pinned", "cleared>http-5xx"}, cbPairs(w.events("edit", "failover")))
	require.Equal(t, -1, w.pinned())

	// At speed 60 the pause of 3 s is shorter than the input's timeout, so
	// the stream never leaves its first input. The manual part's time is not
	// the speed's: 20 s, as at speed 1.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(60))
	begin = w.clock.Now()
	w.operate(s, "failover")
	require.Equal(t, map[time.Duration]string{
		3 * time.Second:  "/api/v1/streams/s-fo/inputs/1/activate",
		23 * time.Second: "/api/v1/streams/s-fo/inputs/0/activate",
	}, w.activations(begin))
	require.Empty(t, w.events("active-input", ""))
	require.Equal(t, begin.Add(93*time.Second), w.clock.Now())
	require.Equal(t, []string{"pinned>pinned", "cleared>cleared"}, cbPairs(w.events("edit", "failover")))
	require.True(t, slices.Equal([]string{"s-fo", "s-vod"}, w.events("planned", "")[0].Streams))
}

// TestNoPinLeftBehind: the pin of the manual switch ends with the operation
// however the run ends, and one that a crash left behind is released.
func TestNoPinLeftBehind(t *testing.T) {
	const route = "POST /api/v1/streams/{name}/inputs/{index}/activate"
	// The run ends while the pin stands, and while each request is under way:
	// once the server has done it, or refused it, and before it answers.
	for name, prepare := range map[string]func(w *cbWorld, end func()) (at time.Duration){
		"the pin stands": func(*cbWorld, func()) time.Duration { return 200 * time.Second },
		"it is asked for": func(w *cbWorld, end func()) time.Duration {
			w.after[route] = sync.OnceFunc(end)
			return 0
		},
		"it is released": func(w *cbWorld, end func()) time.Duration {
			n := 0
			w.before[route] = func() {
				w.mu.Lock()
				defer w.mu.Unlock()
				if n++; n == 2 {
					w.refuse[route] = http.StatusServiceUnavailable // it never got there
					w.after[route] = end
				}
			}
			return 0
		},
	} {
		w := cbNewWorld(t)
		s := w.scheduler(w.options(1))
		ctx, end := context.WithCancel(context.Background())
		w.mu.Lock()
		at := prepare(w, end)
		w.mu.Unlock()
		op := w.beginIn(ctx, s, "failover")
		if at > 0 {
			w.advance(s, at, nil)
			require.Equal(t, 1, w.pinned(), name)
			end()
		}
		w.drive(s, op)
		require.Error(t, ctx.Err(), name)
		require.Equal(t, -1, w.pinned(), name)
		posts := w.requests(http.MethodPost)
		require.Equal(t, "POST /api/v1/streams/s-fo/inputs/1/activate", posts[0], name)
		require.Equal(t, "POST /api/v1/streams/s-fo/inputs/0/activate", posts[len(posts)-1], name)
		require.NotContains(t, cbPairs(w.events("edit", "")), "cleared>canceled", name)
		require.Len(t, w.events("op", "failover"), 1, "%s: nothing is recorded after the end", name)
	}

	// A crash left a pin: the next run releases it as it starts.
	w := cbNewWorld(t)
	w.pin = 1
	s := w.start(w.options(1))
	require.Equal(t, -1, w.pinned())
	require.Equal(t, []string{"POST /api/v1/streams/s-fo/inputs/0/activate"}, w.requests(http.MethodPost))
	require.Empty(t, w.events("", ""))
	w.advance(s, 20*time.Minute, nil)
	require.Len(t, w.events("active-input", "failover"), 2)
	require.Len(t, w.events("planned", "failover"), 1)

	// A pin that is there when a failover or a flap is due: it is released in
	// a window of its own, before the primary stops, and is no fail-back.
	for row, edits := range map[string][]string{
		"failover": {"cleared>cleared", "pinned>pinned", "cleared>cleared"},
		"flap":     {"cleared>cleared"},
	} {
		w = cbNewWorld(t)
		s = w.scheduler(w.options(1))
		w.pin = 1
		begin := w.clock.Now()
		w.operate(s, row)
		require.Equal(t, edits, cbPairs(w.events("edit", row)), row)
		planned := w.events("planned", row)
		require.Len(t, planned, 2, row)
		require.Equal(t, soak.Event{At: begin, Row: row, Kind: "planned", Streams: []string{"s-fo"}, Window: 30 * time.Second}, planned[0])
		require.Equal(t, begin.Add(time.Second), planned[1].At, row)
		require.Equal(t, planned[1].At, slices.Concat(w.called("pause"), w.called("toggle"))[0].At, row)
		inputs := w.events("active-input", row)
		require.Len(t, inputs, 2, row)
		require.InDelta(t, 1, inputs[0].Value, 0, row)
		require.Equal(t, -1, w.pinned(), row)
	}
}
