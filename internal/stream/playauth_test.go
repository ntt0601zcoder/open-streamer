package stream

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// PlayInfo names the stream of every name it serves, from the running
// generation's View only: an unknown name, a stopped stream and a stream
// between two generations are not found, which the sessions sweep takes as
// "ask again" (R-SE11).
func TestPlayInfo(t *testing.T) {
	after := newFakeAfter()
	r := newMrig(t, func(env *Env) {
		fakeChild(t, env)
		env.After = after.After
	})
	cam := ladderSpec("720p")
	stopped := camSpec()
	stopped.Name, stopped.Disabled = "off", true
	r.replace(cam, stopped)
	r.waitRunning("cam")
	served := []string{"cam", "cam_720p"}

	check := func(want bool) {
		t.Helper()
		for _, name := range served {
			stream, playAuth, ok := r.m.PlayInfo(name)
			if !want {
				assert.False(t, ok, name)
				assert.Empty(t, stream, name)
				assert.False(t, playAuth, name)
				continue
			}
			assert.True(t, ok, name)
			assert.Equal(t, "cam", stream, name)
			assert.False(t, playAuth, name)
		}
	}
	check(true)
	for _, name := range []string{"nope", "cam_x", "cam_720", "", "_", "nope_720p", "off", "off_720p"} {
		stream, playAuth, ok := r.m.PlayInfo(name)
		assert.False(t, ok, "PlayInfo %q", name)
		assert.Empty(t, stream, name)
		assert.False(t, playAuth, name)
	}

	// Between two generations: the View is the empty one, so nothing is
	// served until the next generation publishes its own.
	failGen(t, r.sup("cam"), "transcoder")
	call := after.next(t)
	require.Equal(t, "backoff", r.status("cam").State)
	require.Zero(t, r.sup("cam").View().Gen)
	check(false)
	call.c <- time.Time{}
	r.waitRunning("cam")
	check(true)
}

// play_auth is an outputs edit applied in place: no rebuild, the same
// generation, hubs and packagers, and no session refused; PlayInfo has the
// new value as soon as Replace returns.
func TestReattachPlayAuth(t *testing.T) {
	r := newMrig(t, func(env *Env) { fakeChild(t, env) })
	cam := ladderSpec("720p")
	r.replace(cam)
	r.waitRunning("cam")
	v := r.sup("cam").View()
	served := []string{"cam", "cam_720p"}
	taps := make([]*tapper, 0, 4*len(served))
	for _, name := range served {
		h := v.Single[name]
		require.NotNil(t, h, name)
		for _, out := range []string{"httpts ", "rtmp ", "rtsp ", "srt "} {
			taps = append(taps, tap(t, h, out+name))
		}
	}
	subs := map[string][]string{}
	for _, name := range served {
		subs[name] = subscribers(v.Single[name])
	}
	rebuilds := r.status("cam").Rebuilds

	for _, on := range []bool{true, false, true} {
		next := cam.Clone()
		next.Outputs.PlayAuth = on
		require.Equal(t, outcomes("cam", "outputs"), r.replace(next), "play_auth %v", on)
		for _, name := range served {
			stream, playAuth, ok := r.m.PlayInfo(name)
			require.True(t, ok, name)
			assert.Equal(t, "cam", stream, name)
			assert.Equal(t, on, playAuth, "play_auth %v: %s", on, name)
		}
		now := r.sup("cam").View()
		assert.Equal(t, v.Gen, now.Gen, "play_auth %v", on)
		assert.Equal(t, on, now.Outputs.PlayAuth)
		for _, name := range served {
			assert.Same(t, v.Single[name], now.Single[name], name)
			assert.Same(t, v.Packs[name], now.Packs[name], name)
		}
		for _, tp := range taps {
			tp.more(t, 10)
			assert.False(t, tp.closed(), "play_auth %v: a session ended", on)
		}
		for _, name := range served {
			assert.ElementsMatch(t, subs[name], subscribers(v.Single[name]), "play_auth %v: %s", on, name)
		}
	}
	assert.Equal(t, rebuilds, r.status("cam").Rebuilds, "a play_auth edit rebuilt the stream")
	assert.True(t, r.status("cam").Outputs.PlayAuth, "the status shows the field")
}

// The supervisor and the manager leave Sessions nil, for a running and a
// stopped stream alike: only the server fills it. The key is always in the
// document.
func TestStatusSessionsNil(t *testing.T) {
	r := newMrig(t, func(env *Env) { fakeChild(t, env) })
	stopped := camSpec()
	stopped.Name, stopped.Disabled = "off", true
	r.replace(ladderSpec("720p"), stopped)
	r.waitRunning("cam")

	assert.Nil(t, r.sup("cam").Status().Sessions)
	assert.Nil(t, r.status("cam").Sessions)
	assert.Nil(t, r.status("off").Sessions)
	for _, name := range []string{"cam", "off"} {
		b, err := json.Marshal(r.status(name))
		require.NoError(t, err)
		var doc map[string]json.RawMessage
		require.NoError(t, json.Unmarshal(b, &doc))
		assert.Contains(t, doc, "sessions", name)
	}
}
