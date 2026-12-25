package control

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestSessionKickOwnToken(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	begin := w.clock.Now()
	w.operate(s, "session-kick")
	w.mu.Lock()
	require.Len(t, w.minted, 1)
	token := w.minted[0]
	require.Equal(t, "soak-kick-1", w.tokens[token])
	w.mu.Unlock()
	// The victim plays the row's stream with the token, and it alone is
	// kicked: never a session without a token, never a player's.
	holds := w.called("hold")
	require.Equal(t, []cbCall{
		{At: begin, What: "hold", Name: "out-abr-sw", Arg: token, D: 20 * time.Second},
		{At: begin.Add(1 * time.Second), What: "hold", Name: "out-abr-sw", Arg: token, D: 2 * time.Second},
		{At: begin.Add(56 * time.Second), What: "hold", Name: "out-abr-sw", Arg: token, D: 2 * time.Second},
	}, holds)
	require.Equal(t, []string{"DELETE /api/v1/sessions/victim-1"}, w.requests(http.MethodDelete))
	edits := w.events("edit", "session-kick")
	require.Equal(t, []string{"ok>ok", "refused>refused", "played>played"}, cbPairs(edits))
	require.Equal(t, begin.Add(time.Second), edits[0].At)
	for _, e := range edits {
		require.Equal(t, []string{"abr-sw"}, e.Streams)
	}
	ops := w.events("op", "session-kick")
	require.Equal(t, []soak.Event{{At: begin, Row: "session-kick", Kind: "op"}, {At: begin.Add(56 * time.Second), Row: "session-kick", Kind: "op"}}, ops)
	require.Empty(t, w.events("planned", ""))
	for _, r := range w.api.Requests()[3:] {
		want := "soak-viewer"
		if r.Method != http.MethodGet {
			want = "soak-editor"
		}
		require.Equal(t, want, r.User, r.Path)
	}

	// The next one has a token of its own.
	w.clock.Advance(15 * time.Minute)
	w.operate(s, "session-kick")
	w.mu.Lock()
	require.Equal(t, "soak-kick-2", w.tokens[w.minted[1]])
	w.mu.Unlock()
	require.Equal(t, "DELETE /api/v1/sessions/victim-2", w.requests(http.MethodDelete)[1])

	for name, c := range map[string]struct {
		prepare func(w *cbWorld)
		edits   []string
		kicks   int
		ends    time.Duration
	}{
		"a kick that holds nobody": {
			func(w *cbWorld) { w.sticky = true },
			[]string{"ok>ok", "refused>played", "played>played"},
			1, 58 * time.Second,
		},
		"no player of the stream with a token": {
			func(w *cbWorld) { w.players = false },
			[]string{"ok>ok", "refused>refused", "played>no-session"},
			1, 56 * time.Second,
		},
		"a player that took a new token meanwhile": {
			func(w *cbWorld) { w.swapAt = cbT0.Add(20 * time.Second) },
			[]string{"ok>ok", "refused>refused", "played>played"},
			1, 56 * time.Second,
		},
		"sessions that cannot be read after the kick": {
			func(w *cbWorld) {
				w.before["DELETE /api/v1/sessions/{id}"] = func() {
					w.mu.Lock()
					defer w.mu.Unlock()
					w.answer["GET /api/v1/sessions"] = "{"
				}
			},
			[]string{"ok>ok", "refused>refused", "played>parse"},
			1, 56 * time.Second,
		},
		"a victim that is never listed": {
			func(w *cbWorld) { w.noHold = true },
			[]string{"ok>no-session"},
			0, 10 * time.Second,
		},
		"a token that is not minted": {
			func(w *cbWorld) { w.refuse["POST /api/v1/streams/{name}/token"] = http.StatusForbidden },
			[]string{"ok>http-4xx"},
			0, 0,
		},
		"a kick that is refused": {
			func(w *cbWorld) { w.refuse["DELETE /api/v1/sessions/{id}"] = http.StatusInternalServerError },
			[]string{"ok>http-5xx"},
			1, 20 * time.Second,
		},
		"sessions that cannot be read": {
			func(w *cbWorld) { w.answer["GET /api/v1/sessions"] = "{" },
			[]string{"ok>no-session"},
			0, 20 * time.Second,
		},
	} {
		w := cbNewWorld(t)
		s := w.scheduler(w.options(1))
		w.mu.Lock()
		c.prepare(w)
		w.mu.Unlock()
		begin := w.clock.Now()
		w.operate(s, "session-kick")
		require.Equal(t, c.edits, cbPairs(w.events("edit", "session-kick")), name)
		require.Len(t, w.requests(http.MethodDelete), c.kicks, name)
		require.Equal(t, begin.Add(c.ends), w.events("op", "session-kick")[1].At, name)
	}
}

func TestMintAddsToGuard(t *testing.T) {
	w := cbNewWorld(t)
	o := w.options(1)
	o.Guard = soak.NewGuard(nil)
	s := w.scheduler(o)
	w.operate(s, "session-kick")
	w.operate(s, "session-kick")
	w.mu.Lock()
	minted := slices.Clone(w.minted)
	w.mu.Unlock()
	require.Len(t, minted, 2)
	for _, token := range minted {
		// The guard knows it, with its expiry, which is in the future.
		require.Equal(t, []string{"secret"}, o.Guard.Find([]byte("a line with "+token+" in it")))
	}
	// And nothing that the scheduler recorded holds one.
	for _, r := range w.recorded.All() {
		line, err := json.Marshal(r)
		require.NoError(t, err)
		require.Empty(t, o.Guard.Find(line))
		for _, token := range minted {
			require.NotContains(t, string(line), token)
		}
	}
	require.Len(t, w.recorded.All(), 2*5)

	// Without a guard the token is minted all the same.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	w.operate(s, "session-kick")
	require.Equal(t, []string{"ok>ok", "refused>refused", "played>played"}, cbPairs(w.events("edit", "")))
}
