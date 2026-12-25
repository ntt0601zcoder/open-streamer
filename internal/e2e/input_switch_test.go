package e2e

import (
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/server"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/testpeer"
)

// The manual input switch, POST /api/v1/streams/{name}/inputs/{index}/activate:
// an editor makes an input active at its next key, and it stays pinned until
// it fails. The inputs are two UDP listeners, each with a sender of its own,
// so that a scenario stops one and leaves the other.

// switchInputs is a running stream on two live UDP inputs, input 0 active
// and input 1 delivering beside it.
type switchInputs struct {
	stop [2]func() // stops the sender of an input
}

// startSwitch creates sp with two UDP inputs. The first input to deliver a
// frame becomes active, so the sender of input 1 starts once input 0 is.
func startSwitch(t *testing.T, m *harness, sp spec.Stream) switchInputs {
	t.Helper()
	ports := [2]int{freeUDPPort(t), freeUDPPort(t)}
	sp.Inputs = nil
	for _, p := range ports {
		sp.Inputs = append(sp.Inputs, spec.Input{URL: "udp://127.0.0.1:" + strconv.Itoa(p)})
	}
	hookCreate(t, m, sp)
	var in switchInputs
	data := fixtureBytes(t, "h264_aac.ts")
	for i, p := range ports {
		waitBound(t, p)
		in.stop[i] = sendLoop(t, p, data)
		want := "active"
		if i > 0 {
			want = "standby"
		}
		pollUntil(t, serverWait, func() bool {
			return m.status(t, sp.Name).InputStats[i].State == want
		}, "input %d is %s", i, want)
	}
	st := m.running(t, sp.Name)
	require.Equal(t, 0, st.ActiveInput)
	require.Equal(t, -1, st.PinnedInput)
	return in
}

// activate is the switch route as m's user.
func activate(t *testing.T, m *harness, name string, input int) apiResp {
	t.Helper()
	return m.do(t, http.MethodPost, "/api/v1/streams/"+name+"/inputs/"+strconv.Itoa(input)+"/activate", nil)
}

// activated is activate, which must answer with code, and its answer.
func activated(t *testing.T, m *harness, name string, input, code int) stream.Activation {
	t.Helper()
	r := activate(t, m, name, input)
	require.Equal(t, code, r.code, "activate input %d: %s", input, e2eShow(r.body))
	var act stream.Activation
	require.NoError(t, json.Unmarshal(r.body, &act), "%s", e2eShow(r.body))
	return act
}

// onInput waits at most d until cam plays input active with the pin given.
func onInput(t *testing.T, m *harness, active, pinned int, d time.Duration) stream.Status {
	t.Helper()
	var st stream.Status
	pollUntil(t, d, func() bool {
		st = m.status(t, "cam")
		return st.ActiveInput == active && st.PinnedInput == pinned
	}, "cam plays input %d with the pin %d", active, pinned)
	return st
}

// sameGeneration requires that the stream was not rebuilt between two
// statuses.
func sameGeneration(t *testing.T, before, after stream.Status) {
	t.Helper()
	assert.Equal(t, before.Generation, after.Generation, "the generation")
	assert.Equal(t, before.Rebuilds, after.Rebuilds, "rebuilds")
	assert.Equal(t, before.Restarts, after.Restarts, "restarts")
}

// TestInputSwitchManual: an editor's switch to input 1 answers 202, and
// within 10 s input 1 is active and pinned, with input.switched {reason:
// manual}; the stream is not rebuilt, and the HLS playlist goes on. The pin
// holds although input 0 delivers all the time, for longer than the 10 s
// after which a stream goes back to it by itself. Once input 1's sender
// stops, input 0 takes over within 15 s, the pin is gone, and the event says
// failover. A switch to input 0, which is active then, answers 200 and pins
// nothing.
func TestInputSwitchManual(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	cam := spec.Stream{Name: "cam", Outputs: &spec.Outputs{HLS: true}}
	in := startSwitch(t, m, cam)
	m.listed(t, "cam", 2)
	feed := openFeed(t, m, "input.switched")
	player := watchPlaylist(m.url(stream.OutHLS, "cam"))
	t.Cleanup(player.end)
	before := m.status(t, "cam")

	act := activated(t, m, "cam", 1, http.StatusAccepted)
	assert.Equal(t, stream.Activation{Stream: "cam", Input: 1, State: "switching", PinnedInput: 1}, act)
	st := onInput(t, m, 1, 1, 10*time.Second)
	sameGeneration(t, before, st)
	sw := hookOf(t, feed.wait(t, 1)[0])
	assert.Equal(t, []any{0, 1, "manual"}, []any{sw.From, sw.To, sw.Reason})

	// 12 s is past the fail-back's 10 s of clean reading.
	hold := time.Now().Add(12 * time.Second)
	for time.Now().Before(hold) {
		st = m.status(t, "cam")
		require.Equal(t, []int{1, 1}, []int{st.ActiveInput, st.PinnedInput}, "the pinned input stays active")
		time.Sleep(200 * time.Millisecond)
	}

	in.stop[1]()
	st = onInput(t, m, 0, -1, 15*time.Second)
	sameGeneration(t, before, st)
	evs := feed.wait(t, 2)
	require.Len(t, evs, 2)
	sw = hookOf(t, evs[1])
	assert.Equal(t, []any{1, 0, "failover"}, []any{sw.From, sw.To, sw.Reason})

	act = activated(t, m, "cam", 0, http.StatusOK)
	assert.Equal(t, stream.Activation{Stream: "cam", Input: 0, State: "active", PinnedInput: -1}, act)
	assert.Equal(t, -1, m.status(t, "cam").PinnedInput)

	// The player saw one playlist go on, across both switches.
	at := func() int {
		player.mu.Lock()
		defer player.mu.Unlock()
		return len(player.msn)
	}
	n := at()
	pollUntil(t, serverWait, func() bool { return at() > n+20 }, "the player polls on")
	player.end()
	assert.Empty(t, player.errs, "the player's polls that failed")
	for i := 1; i < len(player.msn); i++ {
		require.GreaterOrEqual(t, player.msn[i], player.msn[i-1], "the media sequence at poll %d", i)
	}
	assert.Greater(t, player.msn[len(player.msn)-1], player.msn[n-1], "the media sequence goes on after the switches")
}

// TestInputSwitchKeepsTranscoder is invariant 3 for the manual switch: with
// a rung encoded by the real child, the switch to input 1 and the failover
// back keep the child's process.
func TestInputSwitchKeepsTranscoder(t *testing.T) {
	t.Parallel()
	bin := testpeer.OSTranscoder(t)
	m, _ := serverWithTranscoder(t, bin, false, server.Options{})
	in := startSwitch(t, m, srvLadder("", 180))
	tap := m.tap(t, "cam_180")
	pollUntil(t, serverWait, func() bool { return editVideo(tap) > 0 }, "cam_180 has video")
	before := m.status(t, "cam")
	pid, spawns := editChild(t, before)
	same := func(st stream.Status, what string) {
		t.Helper()
		sameGeneration(t, before, st)
		nowPID, nowSpawns := editChild(t, st)
		assert.Equal(t, pid, nowPID, "%s: the child is the same process", what)
		assert.Equal(t, spawns, nowSpawns, "%s: spawns", what)
		assert.Zero(t, st.Transcoder.Exits, "%s: exits", what)
		// The rung goes on with the new input.
		n := editVideo(tap)
		pollUntil(t, serverWait, func() bool { return editVideo(tap) > n+50 }, "%s: cam_180 has 2 s more of video", what)
	}

	activated(t, m, "cam", 1, http.StatusAccepted)
	same(onInput(t, m, 1, 1, 10*time.Second), "after the manual switch")
	in.stop[1]()
	same(onInput(t, m, 0, -1, 15*time.Second), "after the failover")
	same(m.status(t, "cam"), "at the end")
}

// TestInputSwitchRefusals: a viewer may not switch (403), an input the
// stream does not have is 404, and a disabled stream is 409 not_running.
// None of them pins anything.
func TestInputSwitchRefusals(t *testing.T) {
	t.Parallel()
	m := serverWithStreams(t, "")
	src := spec.Input{URL: fixtureSource(t)}
	two := spec.Stream{Name: "cam", Inputs: []spec.Input{src, src}, Outputs: &spec.Outputs{HLS: true}}
	hookCreate(t, m, two)
	m.running(t, "cam")
	off := two
	off.Name, off.Disabled = "off", true
	hookCreate(t, m, off)

	for _, r := range []struct {
		what   string
		as     *harness
		stream string
		input  int
		status int
		code   string
	}{
		{"a viewer", m.as(viewerUser, viewerPW), "cam", 1, http.StatusForbidden, "forbidden"},
		{"no such input", m, "cam", 2, http.StatusNotFound, "not_found"},
		{"no such stream", m, "none", 0, http.StatusNotFound, "not_found"},
		{"a disabled stream", m, "off", 1, http.StatusConflict, "not_running"},
	} {
		res := activate(t, r.as, r.stream, r.input)
		require.Equal(t, r.status, res.code, "%s: %s", r.what, e2eShow(res.body))
		code, _ := srvError(t, res)
		assert.Equal(t, r.code, code, r.what)
	}
	assert.Equal(t, -1, m.status(t, "cam").PinnedInput, "nothing is pinned")
}
