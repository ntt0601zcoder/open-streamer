package control

import (
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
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
	var reads []time.Duration
	for _, r := range w.api.Requests() {
		if r.Path == "/api/v1/streams/s-fo/status" {
			reads = append(reads, r.End.Sub(r.Start))
		}
	}
	require.GreaterOrEqual(t, len(reads), 1+190)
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

	// A release that is refused.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	w.mu.Lock()
	w.before["POST /api/v1/streams/{name}/inputs/{index}/activate"] = func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.pin == 1 { // the second request
			w.refuse["POST /api/v1/streams/{name}/inputs/{index}/activate"] = http.StatusServiceUnavailable
		}
	}
	w.mu.Unlock()
	w.operate(s, "failover")
	require.Equal(t, []string{"pinned>pinned", "cleared>http-5xx"}, cbPairs(w.events("edit", "failover")))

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
