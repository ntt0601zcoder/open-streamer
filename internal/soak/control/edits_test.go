package control

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

func TestEditOutcomeRecorded(t *testing.T) {
	// The server's s-srtl differs from the soak's document in a unit that is
	// applied live: the edit of its output answers live, not outputs.
	w := cbNewWorld(t, func(streams []spec.Stream, _ []spec.Policy) {
		for i := range streams {
			if streams[i].Name == "s-srtl" {
				french := "fr"
				streams[i].AudioLanguage = &french
			}
		}
	})
	s := w.scheduler(w.options(1))
	begin := w.clock.Now()
	w.operate(s, "edit-outputs")
	edits := w.events("edit", "edit-outputs")
	require.Equal(t, soak.Event{At: begin, Row: "edit-outputs", Kind: "edit", Streams: []string{"s-srtl"}, Expect: "outputs", Got: "live"}, edits[0])
	require.Equal(t, []string{"outputs>live", "updated>updated", "403>403"}, cbPairs(edits))
	// The server took the document, so the state is what was sent.
	require.Equal(t, "on/b", w.events("op", "edit-outputs")[1].Got)

	// A word that is none of the server's answers to an edit, and a failure.
	require.Equal(t, "other", schedGot("disabled", nil))
	require.Equal(t, "metadata", schedGot("metadata", nil))
	require.Equal(t, "other", schedGot("", nil))
	require.Equal(t, "rebuild", schedGot("rebuild", nil))
	require.Equal(t, "http-4xx", schedGot("live", &APIError{Op: "write a stream", Kind: "http-4xx", Status: 422}))
	require.Equal(t, "timeout", schedGot("", context.DeadlineExceeded))
	require.Equal(t, "other", schedDone(errors.New("fixture")))
	require.Equal(t, "ok", schedDone(nil))

	// A stream that the soak has no document of.
	w = cbNewWorld(t)
	o := w.options(1)
	o.Streams = slices.DeleteFunc(o.Streams, func(d spec.Stream) bool { return d.Name == "s-udp" || d.Name == "s-churn" })
	o.Policies = nil
	s = w.scheduler(o)
	w.operate(s, "edit-timeout")
	w.operate(s, "stream-churn")
	w.operate(s, "edit-outputs")
	require.Equal(t, []string{"live>missing"}, cbPairs(w.events("edit", "edit-timeout")))
	require.Equal(t, []string{"created>missing"}, cbPairs(w.events("edit", "stream-churn")))
	require.Equal(t, []string{"outputs>outputs", "updated>missing"}, cbPairs(w.events("edit", "edit-outputs")))
	require.Equal(t, "10", w.events("op", "edit-timeout")[1].Got)
	require.Equal(t, []string{"PUT /api/v1/streams/s-srtl"}, slices.DeleteFunc(w.requests(""), func(r string) bool { return r[:3] == "GET" }))
}

func TestPolicyEdit(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	w.operate(s, "edit-outputs")
	// The policy sent holds the other agent, and every other rule as it was.
	want := cbPolicies()[0]
	want.DenyUserAgents = []string{"soak-denied-b"}
	require.Equal(t, want, w.policy("soak-rules"))
	require.Equal(t, "soak-denied-b", s.DeniedAgent())
	plays := w.called("play-as")
	require.Len(t, plays, 1)
	require.Equal(t, "s-rtmp", plays[0].Name)
	require.Equal(t, "soak-denied-b", plays[0].Arg, "the agent that is denied now")
	edits := w.events("edit", "edit-outputs")
	require.Equal(t, []string{"outputs>outputs", "updated>updated", "403>403"}, cbPairs(edits))
	require.Equal(t, []string{"s-rtmp"}, edits[2].Streams)
	require.Equal(t, "on/b", w.events("op", "edit-outputs")[1].Got)
	planned := w.events("planned", "edit-outputs")
	require.Len(t, planned, 1)
	require.Equal(t, []string{"s-srtl"}, planned[0].Streams)
	require.Equal(t, 30*time.Second, planned[0].Window)
	// The stream first, then the policy, then the play.
	require.Equal(t, []string{"PUT /api/v1/streams/s-srtl", "PUT /api/v1/policies/soak-rules"}, w.requests(http.MethodPut))

	// A play that the policy lets through.
	w.mu.Lock()
	w.playStatus = http.StatusOK
	w.mu.Unlock()
	w.operate(s, "edit-outputs")
	require.Equal(t, []string{"outputs>outputs", "updated>updated", "403>200"}, cbPairs(w.events("edit", "edit-outputs")[3:]))
	require.Equal(t, "soak-denied-a", w.called("play-as")[1].Arg)
	require.Equal(t, "off/a", w.events("op", "edit-outputs")[3].Got)

	// A play that fails, with a category and without one.
	for _, c := range []struct {
		err  error
		want string
	}{{&APIError{Op: "play", Kind: "timeout"}, "timeout"}, {errors.New("fixture"), "other"}} {
		w = cbNewWorld(t)
		o := w.options(1)
		o.PlayAs = func(context.Context, string, string) (int, error) { return 0, c.err }
		s = w.scheduler(o)
		w.operate(s, "edit-outputs")
		require.Equal(t, []string{"outputs>outputs", "updated>updated", "403>" + c.want}, cbPairs(w.events("edit", "edit-outputs")))
	}

	// A policy that the server refuses: the agent stays, and no play is tried.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	w.mu.Lock()
	w.refuse["PUT /api/v1/policies/{code}"] = http.StatusUnprocessableEntity
	w.mu.Unlock()
	w.operate(s, "edit-outputs")
	require.Equal(t, []string{"outputs>outputs", "updated>http-4xx"}, cbPairs(w.events("edit", "edit-outputs")))
	require.Equal(t, "on/a", w.events("op", "edit-outputs")[1].Got)
	require.Equal(t, "soak-denied-a", s.DeniedAgent())
	require.Empty(t, w.called("play-as"))

	// Nobody to play, or no stream of the policy in the plan: the edits alone.
	for _, without := range []func(*Options){
		func(o *Options) { o.PlayAs = nil },
		func(o *Options) {
			o.Plan.Streams = slices.DeleteFunc(o.Plan.Streams, func(name string) bool { return name == "s-rtmp" })
		},
	} {
		w = cbNewWorld(t)
		o := w.options(1)
		without(&o)
		s = w.scheduler(o)
		w.operate(s, "edit-outputs")
		require.Equal(t, []string{"outputs>outputs", "updated>updated"}, cbPairs(w.events("edit", "edit-outputs")))
		require.Empty(t, w.called("play-as"))
	}
}

func TestStreamChurnFileInput(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	begin := w.clock.Now()
	w.operate(s, "stream-churn")
	require.Equal(t, []string{"deleted>deleted", "created>created", "live>live", "failback>failback", "paced>paced"}, cbPairs(w.events("edit", "stream-churn")))
	writes := slices.DeleteFunc(w.requests(""), func(r string) bool { return r[:3] == "GET" && r != "GET /api/v1/streams/s-churn/status" })
	require.Equal(t, []string{"DELETE /api/v1/streams/s-churn", "PUT /api/v1/streams/s-churn", "PUT /api/v1/streams/s-churn"}, writes[:3])
	require.Len(t, writes, 3+12, "the status once a second until the file took over")
	got := w.stream("s-churn")
	require.Equal(t, []spec.Input{{URL: "soak://short.mp4"}, {URL: "copy://s-vod"}}, got.Inputs)
	planned := w.events("planned", "stream-churn")
	require.Len(t, planned, 1)
	require.Equal(t, soak.Event{At: begin, Row: "stream-churn", Kind: "planned", Streams: []string{"s-churn"}, Window: 52 * time.Second}, planned[0])
	ops := w.events("op", "stream-churn")
	require.Equal(t, begin.Add(12*time.Second), ops[1].At, "the switch comes 12 s after the edit")
	require.Equal(t, begin.Add(52*time.Second), w.clock.Now(), "it keeps the stream through its window")
	for _, e := range w.events("edit", "stream-churn") {
		require.Equal(t, []string{"s-churn"}, e.Streams)
	}

	// The next one deletes the stream with its file, and makes it again.
	w.operate(s, "stream-churn")
	require.Equal(t, []string{"deleted>deleted", "created>created", "live>live", "failback>failback", "paced>paced"}, cbPairs(w.events("edit", "stream-churn")[5:]))

	for name, c := range map[string]struct {
		prepare func(w *cbWorld)
		want    []string
		ends    time.Duration
	}{
		"no switch within 30 s": {
			func(w *cbWorld) { w.fileAfter = 0 },
			[]string{"deleted>deleted", "created>created", "live>live", "failback>timeout", "paced>paced"},
			30 * time.Second,
		},
		"a file read faster than its pace": {
			func(w *cbWorld) { w.fileKbps = 3 * cbShortKbps },
			[]string{"deleted>deleted", "created>created", "live>live", "failback>failback", "paced>failed"},
			12 * time.Second,
		},
		"twice its pace is still paced": {
			func(w *cbWorld) { w.fileKbps = 2 * cbShortKbps },
			[]string{"deleted>deleted", "created>created", "live>live", "failback>failback", "paced>paced"},
			12 * time.Second,
		},
		"a delete that is refused": {
			func(w *cbWorld) { w.refuse["DELETE /api/v1/streams/{name}"] = http.StatusInternalServerError },
			[]string{"deleted>http-5xx"},
			0,
		},
		"a stream that is not made": {
			func(w *cbWorld) { w.refuse["PUT /api/v1/streams/{name}"] = http.StatusUnprocessableEntity },
			[]string{"deleted>deleted", "created>http-4xx"},
			0,
		},
		"a status that cannot be read": {
			func(w *cbWorld) { w.answer["GET /api/v1/streams/{name}/status"] = "{" },
			[]string{"deleted>deleted", "created>created", "live>live", "failback>timeout", "paced>paced"},
			30 * time.Second,
		},
	} {
		w := cbNewWorld(t)
		s := w.scheduler(w.options(1))
		w.mu.Lock()
		c.prepare(w)
		w.mu.Unlock()
		begin := w.clock.Now()
		w.operate(s, "stream-churn")
		require.Equal(t, c.want, cbPairs(w.events("edit", "stream-churn")), name)
		require.Equal(t, begin.Add(c.ends), w.events("op", "stream-churn")[1].At, name)
		require.Equal(t, begin.Add(52*time.Second), w.clock.Now(), name)
	}

	// A stream that was not made is not deleted the next time.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	w.mu.Lock()
	w.refuse["PUT /api/v1/streams/{name}"] = http.StatusUnprocessableEntity
	w.mu.Unlock()
	w.operate(s, "stream-churn")
	w.operate(s, "stream-churn")
	require.Equal(t, []string{"deleted>deleted", "created>http-4xx", "created>created", "live>live", "failback>failback", "paced>paced"}, cbPairs(w.events("edit", "stream-churn")))
}

func TestRuntimeReapRecorded(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	w.clock.Advance(30 * time.Second) // 00:00:30, the row's first slot
	begin := w.clock.Now()
	w.operate(s, "runtime-churn")
	runs := w.called("run")
	require.Len(t, runs, 1)
	require.Equal(t, cbCall{At: begin, What: "run", N: 0, D: 4 * time.Minute}, runs[0])
	ops := w.events("op", "runtime-churn")
	require.Len(t, ops, 2)
	require.Equal(t, soak.Event{At: begin, Row: "runtime-churn", Kind: "op"}, ops[0])
	// Listed until 35 s after its publisher's stop.
	require.Equal(t, soak.Event{At: begin.Add(4*time.Minute + 35*time.Second), Row: "runtime-churn", Kind: "op", Expect: "reaped", Got: "reaped", Value: 35}, ops[1])
	require.Equal(t, []string{"listed>listed"}, cbPairs(w.events("edit", "runtime-churn")))
	require.Empty(t, w.events("planned", ""))
	status := slices.DeleteFunc(w.requests(""), func(r string) bool { return r != "GET /api/v1/status" })
	require.Len(t, status, 36, "at the stop, then once a second")

	// The publishers take turns, by the slot.
	for i, n := range []int{1, 2, 3, 0} {
		w.clock.Advance(begin.Add(time.Duration(i+1) * 15 * time.Minute).Sub(w.clock.Now()))
		w.operate(s, "runtime-churn")
		require.Equal(t, n, w.called("run")[i+1].N)
	}

	// A stream that the server never reaps: the operation ends 300 s after
	// the stop.
	w = cbNewWorld(t)
	w.reapAfter = 0
	s = w.scheduler(w.options(1))
	begin = w.clock.Now()
	w.operate(s, "runtime-churn")
	ops = w.events("op", "runtime-churn")
	require.Equal(t, soak.Event{At: begin.Add(4*time.Minute + 300*time.Second), Row: "runtime-churn", Kind: "op", Expect: "reaped", Got: "listed", Value: 300}, ops[1])

	for name, c := range map[string]struct {
		prepare func(w *cbWorld)
		edits   []string
		end     soak.Event
	}{
		"a publisher that makes no stream": {
			func(w *cbWorld) { w.noRuntime = true },
			[]string{"listed>missing"},
			soak.Event{Expect: "reaped", Got: "reaped", Value: 1},
		},
		"a publisher that fails": {
			func(w *cbWorld) { w.sourceErr = errors.New("fixture") },
			[]string{"ok>error", "listed>missing"},
			soak.Event{Expect: "reaped", Got: "reaped", Value: 1},
		},
		"a status that is refused at the stop": {
			func(w *cbWorld) { w.refuse["GET /api/v1/status"] = http.StatusServiceUnavailable },
			[]string{"listed>http-5xx"},
			soak.Event{Expect: "reaped", Got: "reaped", Value: 35},
		},
		"a status that cannot be read": {
			func(w *cbWorld) { w.answer["GET /api/v1/status"] = "[" },
			[]string{"listed>parse"},
			soak.Event{Expect: "reaped", Got: "listed", Value: 300},
		},
	} {
		w := cbNewWorld(t)
		s := w.scheduler(w.options(1))
		w.mu.Lock()
		c.prepare(w)
		w.mu.Unlock()
		w.operate(s, "runtime-churn")
		require.Equal(t, c.edits, cbPairs(w.events("edit", "runtime-churn")), name)
		end := w.events("op", "runtime-churn")[1]
		require.Equal(t, c.end.Got, end.Got, name)
		require.Equal(t, "reaped", end.Expect, name)
		require.InDelta(t, c.end.Value, end.Value, 0, name)
	}

	// A run that a speed made too short may have made no stream: nothing is
	// asked of it at the stop.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(60))
	w.operate(s, "runtime-churn")
	require.Equal(t, 4*time.Second, w.called("run")[0].D)
	require.Empty(t, w.events("edit", ""))
	require.InDelta(t, 35, w.events("op", "runtime-churn")[1].Value, 0)
}

func TestConfigRows(t *testing.T) {
	w := cbNewWorld(t)
	s := w.scheduler(w.options(1))
	before := string(w.text)
	w.operate(s, "config-put")
	w.operate(s, "reload")
	require.Equal(t, []string{"unchanged>unchanged"}, cbPairs(w.events("edit", "config-put")))
	require.Equal(t, []string{"ok>ok"}, cbPairs(w.events("edit", "reload")))
	require.Equal(t, []string{"GET /api/v1/config", "PUT /api/v1/config", "POST /api/v1/reload"}, w.requests("")[3:])
	// The masks came back as the secrets that the server holds.
	require.Equal(t, before, string(w.text))
	require.Contains(t, before, cbPassphrase)
	require.Empty(t, w.events("planned", ""))

	// A config that changes a stream though nothing was edited, a text that
	// cannot be read, and a reload that fails.
	w.mu.Lock()
	w.answer["PUT /api/v1/config"] = `{"streams":[{"name":"s-vod","applied":"unchanged"},{"name":"s-udp","applied":"live"},{"name":"abr-sw","applied":"rebuild"}]}`
	w.mu.Unlock()
	w.operate(s, "config-put")
	last := w.events("edit", "config-put")[1]
	require.Equal(t, "unchanged", last.Expect)
	require.Equal(t, "rebuild", last.Got, "the first by name")
	require.Equal(t, []string{"abr-sw"}, last.Streams)
	w.mu.Lock()
	w.refuse["GET /api/v1/config"] = http.StatusInternalServerError
	w.refuse["POST /api/v1/reload"] = http.StatusInternalServerError
	puts := len(w.requests(http.MethodPut))
	w.mu.Unlock()
	w.operate(s, "config-put")
	w.operate(s, "reload")
	require.Equal(t, "unchanged>http-5xx", cbPairs(w.events("edit", "config-put"))[2])
	require.Equal(t, "ok>http-5xx", cbPairs(w.events("edit", "reload"))[1])
	require.Len(t, w.requests(http.MethodPut), puts, "nothing is written back")

	// template-rebuild edits the template in the text, and reads the answer
	// of its stream.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	begin := w.clock.Now()
	w.operate(s, "template-rebuild")
	require.Equal(t, 20, w.config().Templates[0].Thumbnail.IntervalSec)
	require.Contains(t, string(w.text), cbPassphrase)
	require.Equal(t, []string{"rebuild>rebuild"}, cbPairs(w.events("edit", "template-rebuild")))
	require.Equal(t, []soak.Event{{At: begin, Row: "template-rebuild", Kind: "planned", Streams: []string{"s-tpl"}, Window: 30 * time.Second}}, w.events("planned", ""))
	for name, c := range map[string]struct {
		prepare func(w *cbWorld)
		want    string
	}{
		"a text that cannot be read":   {func(w *cbWorld) { w.refuse["GET /api/v1/config"] = http.StatusServiceUnavailable }, "http-5xx"},
		"a text without the template":  {func(w *cbWorld) { w.answer["GET /api/v1/config"] = "version: 1\n" }, "parse"},
		"a write that is refused":      {func(w *cbWorld) { w.refuse["PUT /api/v1/config"] = http.StatusPreconditionFailed }, "http-4xx"},
		"an answer without the stream": {func(w *cbWorld) { w.answer["PUT /api/v1/config"] = `{"streams":[]}` }, "other"},
	} {
		w := cbNewWorld(t)
		s := w.scheduler(w.options(1))
		w.mu.Lock()
		c.prepare(w)
		w.mu.Unlock()
		w.operate(s, "template-rebuild")
		require.Equal(t, []string{"rebuild>" + c.want}, cbPairs(w.events("edit", "template-rebuild")), name)
		want := "10" // a failed edit leaves the state it started from
		if c.want == "other" {
			want = "20" // the server took the text
		}
		require.Equal(t, want, w.events("op", "template-rebuild")[1].Got, name)
	}

	// asset-refresh puts the other image, as the editor.
	w = cbNewWorld(t)
	s = w.scheduler(w.options(1))
	w.operate(s, "asset-refresh")
	require.Equal(t, "image-b", w.mark())
	edits := w.events("edit", "asset-refresh")
	require.Equal(t, []string{"ok>ok"}, cbPairs(edits))
	require.Equal(t, []string{"abr-nv"}, edits[0].Streams)
	w.mu.Lock()
	w.refuse["PUT /api/v1/assets/{name}"] = http.StatusInsufficientStorage
	w.mu.Unlock()
	w.operate(s, "asset-refresh")
	require.Equal(t, "image-b", w.mark())
	require.Equal(t, "ok>http-5xx", cbPairs(w.events("edit", "asset-refresh"))[1])
	require.Equal(t, "b", w.events("op", "asset-refresh")[3].Got)
}
