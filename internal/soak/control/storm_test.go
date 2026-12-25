package control

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestStormDropsAndBursts(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	every := slices.Clone(cbStreamNames)
	slices.Sort(every)
	for n := 1; n <= 2; n++ {
		begin := w.clock.Now()
		w.operate(s, "storm")
		drops, bursts := w.called("drop"), w.called("burst")
		require.Len(t, drops, n, "once for each storm")
		require.Len(t, bursts, n)
		// The held player stays: the scheduler has no other way to a player,
		// and Orchestrate's DropAll passes it, as this fake's does.
		require.Equal(t, []string{"out-srt-long"}, soak.HeldRows())
		require.NotContains(t, strings.Fields(drops[n-1].Arg), "out-srt-long")
		require.Contains(t, strings.Fields(drops[n-1].Arg), "out-srt-pass")
		require.Equal(t, cbCall{At: begin, What: "burst", N: 30, D: 2 * time.Second}, bursts[n-1])
		planned := w.events("planned", "")
		require.Len(t, planned, n, "one window")
		window := planned[n-1]
		require.Equal(t, soak.Event{At: begin, Row: "storm", Kind: "planned", Streams: every, Window: 62 * time.Second}, window)
		for _, call := range []cbCall{drops[n-1], bursts[n-1]} {
			require.False(t, call.At.Before(window.At))
			require.True(t, call.At.Before(window.At.Add(window.Window)))
		}
		storms := w.events("storm", "storm")
		require.Len(t, storms, n)
		require.Equal(t, soak.Event{At: begin.Add(2 * time.Second), Row: "storm", Kind: "storm", Value: 210}, storms[n-1])
		require.Equal(t, begin.Add(2*time.Second), w.events("op", "storm")[2*n-1].At)
		require.Equal(t, begin.Add(62*time.Second), w.clock.Now(), "it keeps every stream through its window")
	}
	require.Equal(t, []string{"ok>ok", "ok>ok"}, cbPairs(w.events("edit", "storm")))
	require.Empty(t, w.api.Requests()[3:], "a storm asks nothing of the API")

	// Some sessions of the burst failed: the count says so. None played: the
	// storm showed nothing.
	w.mu.Lock()
	w.burstFailed = 10
	w.mu.Unlock()
	w.operate(s, "storm")
	require.InDelta(t, 200, w.events("storm", "")[2].Value, 0)
	w.mu.Lock()
	w.burstFailed = 210
	w.mu.Unlock()
	w.operate(s, "storm")
	require.InDelta(t, 0, w.events("storm", "")[3].Value, 0)
	require.Equal(t, []string{"ok>ok", "ok>ok", "ok>ok", "ok>failed"}, cbPairs(w.events("edit", "storm")))

	// A speed divides the hold, and nothing else of the window.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(4))
	w.operate(s, "storm")
	require.Equal(t, 500*time.Millisecond, w.called("burst")[0].D)
	require.Equal(t, 60*time.Second+500*time.Millisecond, w.events("planned", "")[0].Window)
}

func TestFlap(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	begin := w.clock.Now()
	w.operate(s, "flap")
	toggles := w.called("toggle")
	require.Len(t, toggles, 1)
	require.Equal(t, cbCall{At: begin, What: "toggle", Name: "src-fo", D: 2 * time.Minute, N: 10000}, toggles[0])
	planned := w.events("planned", "")
	require.Equal(t, []soak.Event{{At: begin, Row: "flap", Kind: "planned", Streams: []string{"s-fo", "s-vod"}, Window: 165 * time.Second}}, planned)
	require.Equal(t, []soak.Event{
		{At: begin.Add(5 * time.Second), Row: "flap", Kind: "active-input", Streams: []string{"s-fo"}, Value: 1},
		{At: begin.Add(130 * time.Second), Row: "flap", Kind: "active-input", Streams: []string{"s-fo"}, Value: 0},
	}, w.events("active-input", ""))
	require.Equal(t, begin.Add(130*time.Second), w.events("op", "flap")[1].At)
	require.Equal(t, begin.Add(165*time.Second), w.clock.Now())
	require.Empty(t, w.events("edit", ""))
	require.Empty(t, w.requests("POST"), "a flap has no manual switch")

	// A stream that stays on its backup is read to the window's end.
	w = cbNewWorld(t)
	w.neverBack = true
	s = w.scheduler(w.options(1))
	begin = w.clock.Now()
	w.operate(s, "flap")
	require.Len(t, w.events("active-input", ""), 1)
	require.Equal(t, begin.Add(165*time.Second), w.events("op", "flap")[1].At)

	// A source that cannot be toggled, and a speed.
	w = cbNewWorld(t)
	w.sourceErr = errors.New("fixture")
	s = w.scheduler(w.options(60))
	begin = w.clock.Now()
	w.operate(s, "flap")
	require.Equal(t, cbCall{At: begin, What: "toggle", Name: "src-fo", D: 2 * time.Second, N: 166}, w.called("toggle")[0])
	require.Equal(t, []string{"ok>error"}, cbPairs(w.events("edit", "flap")))
	require.Equal(t, 47*time.Second, w.events("planned", "")[0].Window)
	require.Empty(t, w.events("active-input", ""))
	require.Equal(t, begin.Add(2*time.Second), w.events("op", "flap")[1].At)
}
