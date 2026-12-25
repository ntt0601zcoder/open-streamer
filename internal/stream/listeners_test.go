package stream

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// lisOf is the listeners of the env the rigs start with (served), with the
// edits of tune.
func lisOf(tune ...func(*Listeners)) *Listeners {
	l := &Listeners{
		RTMPPlay: "192.0.2.1:19350", RTMPApp: "play",
		RTSPPlay: "192.0.2.1:15554", SRTPlay: "192.0.2.1:19999",
	}
	for _, f := range tune {
		f(l)
	}
	return l
}

// replaceLis makes specs the set under the listeners lis.
func (r *mrig) replaceLis(lis *Listeners, specs ...spec.Stream) ([]Outcome, error) {
	r.t.Helper()
	return r.m.ReplaceSet(context.Background(), Set{Streams: specs, VOD: r.m.VOD(), Listeners: lis}, r.commit)
}

// The listeners of a set are in force from that edit on: a stream is
// judged against them, in the edit that brings them and in every later
// one, and a set without listeners keeps the ones in force.
func TestManagerListenersOfASet(t *testing.T) {
	r := newMrig(t)
	cam := named("cam")
	r.replace(cam)
	r.waitRunning("cam")
	gen := r.status("cam").Generation

	// The same listeners, written again: nothing is judged anew, and
	// nothing restarts.
	out, err := r.replaceLis(lisOf(), cam)
	require.NoError(t, err)
	assert.Equal(t, outcomes("cam", "unchanged"), out)

	// The SRT listener goes while cam still turns the output on: the edit
	// is refused, naming the stream and the key, and nothing changed.
	before := r.commits.Load()
	noSRT := lisOf(func(l *Listeners) { l.SRTPlay = "" })
	_, err = r.replaceLis(noSRT, cam)
	require.ErrorIs(t, err, ErrInvalid)
	assert.ErrorContains(t, err, `stream "cam": check: outputs.srt: the server's srt listener is off: set server.srt.listen, or turn the output off`)
	assert.Equal(t, before, r.commits.Load(), "a refused edit is not committed")
	two := named("two")
	two.Outputs.SRT = true
	r.replace(cam, two) // the listeners in force are still the old ones
	r.waitRunning("two")

	// The same edit that turns the output off everywhere is accepted, and
	// only the outputs change: no stream is rebuilt for a listener.
	cam.Outputs.SRT, two.Outputs.SRT = false, false
	out, err = r.replaceLis(noSRT, cam, two)
	require.NoError(t, err)
	assert.Equal(t, outcomes("cam", "outputs", "two", "outputs"), out)
	assert.Equal(t, gen, r.status("cam").Generation)

	// From here on the listeners in force have no SRT: an edit without
	// listeners is judged against them.
	cam.Outputs.SRT = true
	err = r.refuse(cam, two)
	require.ErrorIs(t, err, ErrInvalid)
	assert.ErrorContains(t, err, "the server's srt listener is off")
	// And a later set brings it back.
	out, err = r.replaceLis(lisOf(), cam, two)
	require.NoError(t, err)
	assert.Equal(t, outcomes("cam", "outputs", "two", "unchanged"), out)
}

// A listener the server opens must leave alone what the running streams
// listen on, and what the streams of the same edit ask for.
func TestManagerListenersClaims(t *testing.T) {
	r := newMrig(t)
	cam := withInputs(named("cam"), "udp://127.0.0.1:15000")
	r.replace(cam)
	r.waitRunning("cam")

	taken := lisOf(func(l *Listeners) { l.Reserved = []Claim{{UDP: true, Host: "0.0.0.0", Port: 15000}} })
	before := r.commits.Load()
	_, err := r.replaceLis(taken, cam)
	require.ErrorIs(t, err, ErrConflict)
	assert.ErrorContains(t, err, `stream "cam": listen address udp 127.0.0.1:15000 conflicts with udp :15000 of the server`)
	assert.Equal(t, before, r.commits.Load())

	// The stream moves off the address in the same edit: accepted, and the
	// claim is the server's from now on.
	cam = withInputs(cam, "udp://127.0.0.1:15001")
	_, err = r.replaceLis(taken, cam)
	require.NoError(t, err)
	two := withInputs(named("two"), "udp://127.0.0.1:15000")
	err = r.refuse(cam, two)
	require.ErrorIs(t, err, ErrConflict)
	assert.ErrorContains(t, err, "of the server")
}

// An RTMPS listen input must be on the server's RTMPS listener: when the
// listener moves, the stream that stays on the old address refuses the
// edit, and the one that moves with it is edited live.
func TestManagerListenersRTMPS(t *testing.T) {
	const oldAddr, newAddr = "192.0.2.1:19360", "192.0.2.1:19361"
	r := newMrig(t, func(env *Env) { env.RTMPSPlay = oldAddr })
	cam := withInputs(named("cam"), "rtmps://"+oldAddr+"/pub/key?mode=listen")
	r.replace(cam)

	moved := lisOf(func(l *Listeners) { l.RTMPSPlay = newAddr })
	_, err := r.replaceLis(moved, cam)
	require.ErrorIs(t, err, ErrInvalid)
	assert.ErrorContains(t, err, `stream "cam": check: inputs[0]: an rtmps listen input must be on the server's RTMPS listener `+newAddr)

	cam = withInputs(cam, "rtmps://"+newAddr+"/pub/key?mode=listen")
	out, err := r.replaceLis(moved, cam)
	require.NoError(t, err)
	assert.Equal(t, outcomes("cam", "live"), out)
}

// A runtime stream never refuses an edit of the listeners: one whose
// template turns on an output that loses its listener ends.
func TestManagerListenersRuntime(t *testing.T) {
	ends := &endRec{}
	r := newMrig(t, ends.hook)
	ends.m = r.m
	tm := tmplCams()
	tm.Outputs = &spec.Outputs{HLS: true, SRT: true}
	r.withTemplates([]spec.Template{tm}, named("a"))
	require.NoError(t, r.m.StartRuntime("cams-cam1", "cams"))
	r.waitRunning("cams-cam1")
	a := named("a")
	a.Outputs.SRT = false

	out, err := r.m.ReplaceSet(context.Background(), Set{
		Streams: []spec.Stream{a}, VOD: r.m.VOD(), Templates: []spec.Template{tm},
		Listeners: lisOf(func(l *Listeners) { l.SRTPlay = "" }),
	}, r.commit)
	require.NoError(t, err)
	assert.Contains(t, out, Outcome{Name: "cams-cam1", Applied: "deleted"})
	assert.False(t, r.m.IsRuntime("cams-cam1"))
	got, _ := ends.calls()
	assert.Equal(t, []string{"cams-cam1:cams:template_removed"}, got)
}

// Judge says what ReplaceSet would refuse, and changes nothing.
func TestManagerJudge(t *testing.T) {
	r := newMrig(t)
	cam := named("cam")
	r.replace(cam)
	r.waitRunning("cam")
	gen := r.status("cam").Generation
	commits := r.commits.Load()

	require.NoError(t, r.m.Judge(Set{Streams: []spec.Stream{cam}, VOD: r.m.VOD(), Listeners: lisOf()}))
	err := r.m.Judge(Set{Streams: []spec.Stream{cam}, VOD: r.m.VOD(), Listeners: lisOf(func(l *Listeners) { l.SRTPlay = "" })})
	require.ErrorIs(t, err, ErrInvalid)
	assert.ErrorContains(t, err, "the server's srt listener is off")
	// A set that would delete the stream is fine, and deletes nothing.
	require.NoError(t, r.m.Judge(Set{VOD: r.m.VOD()}))
	_, ok := r.m.Get("cam")
	assert.True(t, ok)
	assert.Equal(t, gen, r.status("cam").Generation)
	assert.Equal(t, commits, r.commits.Load())
	// The listeners in force are still the first ones.
	cam.Outputs.DASH = false
	assert.Equal(t, outcomes("cam", "outputs"), r.replace(cam))

	r.stop()
	assert.ErrorIs(t, r.m.Judge(Set{}), ErrClosed)
}
