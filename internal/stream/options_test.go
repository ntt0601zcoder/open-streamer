package stream

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/logging"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/spec"
)

// The header value of the option tests, built so the source holds it whole
// only here.
var vHeader = "SECRET" + "VALUE"

// Check reads an input through ingest.ParseInput: program and pids only on
// the MPEG-TS schemes, headers only on http and https, refused with ingest's
// text; an input without options fails as ingest.Parse makes it, text for
// text.
func TestCheckInputOptions(t *testing.T) {
	check := func(in spec.Input) error {
		t.Helper()
		sp := camSpec()
		sp.Inputs = []spec.Input{in}
		require.NoError(t, sp.Validate(), "the row must pass Validate: Check runs after it")
		return Check(sp, served(Env{VOD: mountsOf(t, "m", "/srv/vod/m")}))
	}
	auth := map[string]string{"Authorization": "Bearer " + vHeader}
	const notTS = "program and pids are for MPEG-TS inputs: udp, srt, http, https and a .ts VOD file"
	refused := []struct {
		name string
		in   spec.Input
		why  string
	}{
		{
			"program on rtsp",
			spec.Input{URL: "rtsp://u:" + vPass + "@cam.test/s", Program: 101},
			notTS,
		},
		{
			"pids on copy",
			spec.Input{URL: "copy://other", PIDs: []int{256}},
			notTS,
		},
		{
			"headers on udp",
			spec.Input{URL: "udp://127.0.0.1:5000", Headers: auth},
			"headers are for http and https inputs",
		},
		{
			"program on rtmp",
			spec.Input{URL: "rtmp://ingest.test/live/" + vKey, Program: 2},
			notTS,
		},
		{
			"headers on srt",
			spec.Input{URL: "srt://127.0.0.1:9000", Headers: auth},
			"headers are for http and https inputs",
		},
	}
	for _, row := range refused {
		t.Run(row.name, func(t *testing.T) {
			err := check(row.in)
			require.Error(t, err)
			_, want := ingest.ParseInput(sourcesOf(spec.Stream{Inputs: []spec.Input{row.in}})[0])
			require.Error(t, want)
			// checkErr scrubs URLs as it does for every input error.
			assert.Equal(t, checkErr("inputs[0]", want).Error(), err.Error(), "ingest's text, prefixed")
			assert.True(t, strings.HasPrefix(err.Error(), "stream: check: inputs[0]: ingest: parse "), err.Error())
			assert.True(t, strings.HasSuffix(err.Error(), " "+row.why), err.Error())
			for _, secret := range []string{vPass, vKey, vHeader} {
				assert.NotContains(t, err.Error(), secret)
			}
			assert.Error(t, errors.Unwrap(err), "the cause is kept")
		})
	}
	accepted := []spec.Input{
		{URL: "udp://127.0.0.1:5000", Program: 202, PIDs: []int{256}},
		{URL: "srt://127.0.0.1:9000", Program: 202, PIDs: []int{256}},
		{URL: "http://source.test/cam.ts", Program: 202, PIDs: []int{256}, Headers: auth},
		{URL: "https://source.test/cam.m3u8", Program: 202, PIDs: []int{0, 256}, Headers: auth},
		{URL: "m://mpts.ts", Program: 1},
		{URL: "m://mpts.ts", PIDs: []int{256}},
		{URL: "rtsp://cam.test/s", TimeoutSec: 1},
		{URL: "rtmp://ingest.test/live/cam", TimeoutSec: 300},
		{URL: "copy://other", TimeoutSec: 30},
	}
	for i, in := range accepted {
		t.Run(fmt.Sprintf("accepted %d %s", i, in.URL), func(t *testing.T) {
			assert.NoError(t, check(in))
		})
	}
	// Without options, Check's errors are ingest.Parse's.
	for _, url := range []string{
		"gopher://u:" + vPass + "@h/x",
		"rtmp://u:" + vPass + "@h/onlyapp",
		"udp://",
		"srt://h:9000?mode=bogus",
		"http://%zz",
	} {
		t.Run("bare "+url, func(t *testing.T) {
			_, perr := ingest.Parse(url)
			require.Error(t, perr, "the row must be refused by ingest.Parse")
			sp := camSpec()
			sp.Inputs = []spec.Input{{URL: url}}
			require.NoError(t, sp.Validate(), "the row must pass Validate: Check runs after it")
			err := Check(sp, served(Env{}))
			require.Error(t, err)
			assert.Equal(t, checkErr("inputs[0]", perr).Error(), err.Error())
			_, ierr := ingest.ParseInput(ingest.Input{URL: url})
			assert.Equal(t, perr.Error(), ierr.Error())
			assert.NotContains(t, err.Error(), vPass)
		})
	}
}

// sourcesOf carries every option, the timeout in seconds, and shares no
// slice or map with the spec; nor does the supervisor's own copy of it.
func TestSourcesOf(t *testing.T) {
	sp := camSpec()
	sp.Inputs = []spec.Input{
		{
			URL: "http://source.test/mpts.ts", Program: 202, PIDs: []int{256, 257},
			Headers:    map[string]string{"authorization": "Bearer " + vHeader, "X-Tenant": "a"},
			TimeoutSec: 30,
		},
		{URL: "udp://127.0.0.1:5000"},
	}
	want := []ingest.Input{
		{
			URL: "http://source.test/mpts.ts", Program: 202, PIDs: []int{256, 257},
			Headers: ingest.NewHeaders(map[string]string{"Authorization": "Bearer " + vHeader, "x-tenant": "a"}),
			Timeout: 30 * time.Second,
		},
		{URL: "udp://127.0.0.1:5000"},
	}
	got := sourcesOf(sp)
	require.Len(t, got, 2)
	assert.True(t, slices.EqualFunc(want, got, ingest.Input.Equal), "%v, want %v", got, want)
	assert.Equal(t, 30*time.Second, got[0].Timeout)
	assert.Equal(t, 2, got[0].Headers.Len())
	assert.Equal(t, []int{256, 257}, got[0].PIDs)
	assert.Zero(t, got[1].Timeout)
	assert.Nil(t, got[1].PIDs)
	assert.Zero(t, got[1].Headers.Len())
	assert.Empty(t, sourcesOf(spec.Stream{}))

	s := NewSupervisor(sp, Env{}, nil)
	cloned := cloneSpec(sp)
	// The caller changes its spec afterwards.
	sp.Inputs[0].PIDs[0] = 999
	sp.Inputs[0].Headers["X-Tenant"] = "b"
	sp.Inputs[0].Headers["X-Added"] = "c"
	assert.True(t, slices.EqualFunc(want, got, ingest.Input.Equal), "the result changed with the spec: %v", got)
	assert.Equal(t, []int{256, 257}, got[0].PIDs)
	for name, c := range map[string]spec.Stream{"the supervisor's spec": s.spec, "cloneSpec": cloned} {
		assert.Equal(t, []int{256, 257}, c.Inputs[0].PIDs, name)
		assert.Equal(t, map[string]string{"authorization": "Bearer " + vHeader, "X-Tenant": "a"}, c.Inputs[0].Headers, name)
		assert.True(t, slices.EqualFunc(want, sourcesOf(c), ingest.Input.Equal), name)
		assert.Nil(t, c.Inputs[1].PIDs, "%s: nil stays nil", name)
		assert.Nil(t, c.Inputs[1].Headers, "%s: nil stays nil", name)
	}
	// And a Submit's copy.
	e, ok := func() (edit, bool) {
		c := sp
		c.Inputs = slices.Clone(sp.Inputs)
		_ = s.Submit(c)
		c.Inputs[0].PIDs[0] = 7
		c.Inputs[0].Headers["X-Tenant"] = "d"
		return s.take()
	}()
	require.True(t, ok)
	assert.Equal(t, []int{999, 257}, e.sp.Inputs[0].PIDs)
	assert.Equal(t, "b", e.sp.Inputs[0].Headers["X-Tenant"])
}

// optOpen wraps a script's Open: the reader of a URL that has stats here
// returns them from Stats, as a TS reader with pids reports pids_absent (the
// script's readers see no option).
type optOpen struct {
	sc    *script
	stats map[string]map[string]uint64 // by URL; never changed once set
}

func (o *optOpen) Open(ctx context.Context, url string) (ingest.Reader, error) {
	r, err := o.sc.Open(ctx, url)
	if err != nil {
		return nil, err
	}
	if st, ok := o.stats[url]; ok {
		return statsReader{Reader: r, stats: st}, nil
	}
	return r, nil
}

// statsReader is a reader whose Stats are fixed.
type statsReader struct {
	ingest.Reader
	stats map[string]uint64
}

func (r statsReader) Stats() map[string]uint64 { return maps.Clone(r.stats) }

// withInput is sp with its one input replaced by in; sp is not changed.
func withInput(sp spec.Stream, in spec.Input) spec.Stream {
	sp = cloneSpec(sp)
	sp.Inputs = []spec.Input{in}
	return sp
}

// pipeSources returns the sources of s's running pipeline.
func pipeSources(t testing.TB, s *Supervisor) []ingest.Input {
	t.Helper()
	g := currentGen(s)
	require.NotNil(t, g, "no generation")
	return g.pipe.Sources()
}

// logLines returns the JSON lines of logs whose msg is msg.
func logLines(t testing.TB, logs *syncBuffer, msg string) []map[string]any {
	t.Helper()
	var out []map[string]any
	sc := bufio.NewScanner(strings.NewReader(logs.String()))
	for sc.Scan() {
		var line map[string]any
		require.NoError(t, json.Unmarshal(sc.Bytes(), &line), sc.Text())
		if line["msg"] == msg {
			out = append(out, line)
		}
	}
	require.NoError(t, sc.Err())
	return out
}

// An edit of an input's program, pids or headers is live and reopens that
// input's reader alone; one of timeout_sec is live and reopens nothing
// (R-D13). An edit that changes nothing calls nothing, nil against empty
// included. The pids_absent of a reader that becomes active is said once,
// at debug.
func TestSupervisorOptionEdit(t *testing.T) {
	t.Run("each option", func(t *testing.T) {
		r := newRig(t)
		in := spec.Input{URL: urlA}
		sp := withInput(camSpec(), in)
		s := r.start(sp)
		waitRunning(t, s)
		gen := currentGen(s)
		before := s.Status()

		edits := []struct {
			name   string
			edit   func(*spec.Input)
			reopen bool
		}{
			{"program", func(in *spec.Input) { in.Program = 101 }, true},
			{"pids", func(in *spec.Input) { in.PIDs = []int{256} }, true},
			{"headers", func(in *spec.Input) { in.Headers = map[string]string{"Authorization": "Bearer " + vHeader} }, true},
			{"timeout_sec", func(in *spec.Input) { in.TimeoutSec = 30 }, false},
			{"timeout_sec again", func(in *spec.Input) { in.TimeoutSec = 1 }, false},
			{"headers again", func(in *spec.Input) { in.Headers = map[string]string{"Authorization": "Bearer other"} }, true},
		}
		opens, closes := 1, 0
		for _, e := range edits {
			e.edit(&in)
			next := withInput(sp, in)
			require.Equal(t, spec.ChangeLive, answer(t, s.Submit(next)), e.name)
			want := sourcesOf(next)
			got := pipeSources(t, s)
			assert.True(t, slices.EqualFunc(want, got, ingest.Input.Equal), "%s: Sources() %v, want %v", e.name, got, want)
			if e.reopen {
				opens++
				closes++
			}
			// SetSources returns once a reader that goes is closed.
			assert.Equal(t, closes, r.sc.closes(urlA), e.name)
			require.Eventually(t, func() bool { return r.sc.opened(urlA) == opens }, waitFor, time.Millisecond,
				"%s: %d opens, want %d", e.name, r.sc.opened(urlA), opens)
			waitState(t, s, "running")
			assert.Same(t, gen, currentGen(s), "%s: a rebuild", e.name)
		}
		st := s.Status()
		assert.Equal(t, before.Generation, st.Generation)
		assert.Equal(t, before.Since, st.Since)
		assert.Zero(t, st.Rebuilds)
		assert.Zero(t, st.Restarts)
		assert.Equal(t, []string{urlA}, st.Inputs)
		assert.Empty(t, st.LastError)
		assert.Equal(t, opens, r.sc.opened(urlA), "a reader was opened late")
		assert.Equal(t, 5, opens)
	})

	t.Run("nothing changes, and the seam gets URLs", func(t *testing.T) {
		r := newRig(t)
		var calls atomic.Int64
		var got atomic.Pointer[[]string]
		r.tune = func(s *Supervisor) {
			s.setInputs = func(_ context.Context, urls []string) error {
				calls.Add(1)
				got.Store(&urls)
				return nil
			}
		}
		sp := withInputs(camSpec(), urlA, urlB)
		s := r.start(sp)
		waitRunning(t, s)

		empty := cloneSpec(sp)
		empty.Inputs[0].PIDs, empty.Inputs[0].Headers = []int{}, map[string]string{}
		require.Equal(t, spec.ChangeNone, answer(t, s.Submit(empty)))
		assert.Zero(t, calls.Load(), "an edit that changes nothing called SetSources")
		assert.Equal(t, 1, r.sc.opened(urlA))
		assert.Zero(t, r.sc.closes(urlA))

		opt := cloneSpec(sp)
		opt.Inputs[1].Program = 7
		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(opt)))
		require.Equal(t, int64(1), calls.Load(), "an option-only edit did not call the seam")
		assert.Equal(t, []string{urlA, urlB}, *got.Load(), "the seam is handed the URLs")

		opt.Inputs[1].TimeoutSec = 5
		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(opt)))
		require.Equal(t, int64(2), calls.Load(), "a timeout_sec edit did not call the seam")
		assert.Equal(t, []string{urlA, urlB}, *got.Load())
		assert.Equal(t, uint64(1), s.Status().Generation)
	})

	t.Run("a headers edit leaves the sibling", func(t *testing.T) {
		r := newRig(t)
		sp := withInputs(camSpec(), urlA, urlB)
		s := r.start(sp)
		waitRunning(t, s)
		gen := currentGen(s)
		siblingActive := s.Status().ActiveInput == 0
		next := cloneSpec(sp)
		next.Inputs[1].Headers = map[string]string{"Authorization": "Bearer " + vHeader}
		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(next)))
		want, got := sourcesOf(next), pipeSources(t, s)
		assert.True(t, slices.EqualFunc(want, got, ingest.Input.Equal), "Sources() %v, want %v", got, want)
		assert.Equal(t, 1, got[1].Headers.Len())
		waitState(t, s, "running")
		assert.Equal(t, 1, r.sc.opened(urlA), "input 0 was reopened")
		assert.Zero(t, r.sc.closes(urlA), "input 0 was closed")
		assert.Same(t, gen, currentGen(s), "a rebuild")
		if siblingActive {
			// Either input may win the initial race; only when the sibling
			// was active is its session expected to survive the edit.
			assert.Equal(t, 0, s.Status().ActiveInput, "the sibling lost the active slot")
		}
	})

	t.Run("a timeout_sec edit keeps an input's error", func(t *testing.T) {
		r := newRig(t)
		sp := withInputs(camSpec(), urlA, urlB)
		s := r.start(sp)
		waitRunning(t, s)
		s.fail("input 1: ", errors.New("connection refused"))
		next := cloneSpec(sp)
		next.Inputs[1].TimeoutSec = 30
		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(next)))
		assert.Equal(t, "input 1: connection refused", s.Status().LastError, "nothing reopened, so nothing cleared it")
		next = cloneSpec(next)
		next.Inputs[1].Program = 3
		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(next)))
		assert.Empty(t, s.Status().LastError, "an input that reopens clears it")
	})

	t.Run("pids absent", func(t *testing.T) {
		var logs syncBuffer
		logger, err := logging.New(&logs, "debug", "json")
		require.NoError(t, err)
		r := newRig(t)
		open := &optOpen{sc: r.sc, stats: map[string]map[string]uint64{
			urlA: {"pids_absent": 1},
			urlB: {"pids_absent": 0},
		}}
		r.env.Open, r.env.Logger = open.Open, logger
		const msg = "stream: listed pids absent from the PMT"
		// urlB lists only PIDs its PMT has.
		sp := withInput(camSpec(), spec.Input{URL: urlB, PIDs: []int{256}})
		s := r.start(sp)
		waitRunning(t, s)
		// urlA lists the PAT's PID beside the video's.
		require.Equal(t, spec.ChangeLive, answer(t, s.Submit(withInput(sp, spec.Input{URL: urlA, PIDs: []int{0, 256}}))))
		require.Eventually(t, func() bool { return len(logLines(t, &logs, msg)) > 0 }, waitFor, time.Millisecond,
			"no line for the input with an absent PID")
		waitState(t, s, "running")
		lines := logLines(t, &logs, msg)
		require.Len(t, lines, 1, "urlB's activation, which came first, wrote a line too, or urlA's wrote two")
		line := lines[0]
		assert.Equal(t, "DEBUG", line["level"])
		assert.InDelta(t, 0, line["input"], 0)
		assert.InDelta(t, 1, line["count"], 0)
		assert.Equal(t, "cam", line["stream"])
		for _, k := range []string{"url", "pids"} {
			assert.NotContains(t, line, k)
		}
		assert.NotContains(t, fmt.Sprint(line), "a.test", "the line names the URL")
	})
}

// A header's value shows nowhere: not in the status, its JSON, the log or
// the metrics, while the input fails with the origin's 401.
func TestStatusHidesHeaders(t *testing.T) {
	var seen atomic.Int64 // requests that carried the header
	origin := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if strings.Contains(req.Header.Get("Authorization"), vHeader) {
			seen.Add(1)
		}
		http.Error(w, "no", http.StatusUnauthorized)
	}))
	t.Cleanup(origin.Close)

	var logs syncBuffer
	logger, err := logging.New(&logs, "debug", "text")
	require.NoError(t, err)
	r := newRig(t)
	// The real ingest opens the input: the header travels through the
	// pipeline, the reader and its error.
	r.env.Open, r.env.Logger = nil, logger
	url := origin.URL + "/cam.ts"
	sp := withInput(camSpec(), spec.Input{
		URL: url, Headers: map[string]string{"Authorization": "Bearer " + vHeader}, TimeoutSec: 2,
	})
	s := r.start(sp)
	require.Eventually(t, func() bool { return strings.Contains(s.Status().LastError, "401") }, waitFor, time.Millisecond,
		"last error %q", s.Status().LastError)
	assert.Positive(t, seen.Load(), "the header never reached the origin: the test tested nothing")

	st := s.Status()
	assert.Equal(t, []string{ingest.Redact(url)}, st.Inputs)
	assert.Regexp(t, `^input 0: `, st.LastError)
	body, err := json.Marshal(st)
	require.NoError(t, err)
	_, metricsText := scrape(t, s)
	for name, text := range map[string]string{
		"status JSON": string(body), "status": fmt.Sprintf("%+v", st), "log": logs.String(), "metrics": metricsText,
	} {
		assert.NotContains(t, text, vHeader, name)
		assert.NotContains(t, text, "Bearer", name)
	}
	assert.Contains(t, logs.String(), "stream: input failed", "the failure was not logged: the log assertion tested nothing")
}
