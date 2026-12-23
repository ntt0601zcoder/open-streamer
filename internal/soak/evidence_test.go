package soak

import (
	"encoding/json"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// jvRun feeds a synthetic run to the evidence machine on a fakeEnv: every
// record that a clean run writes for a row, each kind at the least rate that
// is evidence, so that a week takes a second.
type jvRun struct {
	e  *fakeEnv
	m  *evidenceMachine
	at time.Time // of the next heartbeat
	// edit changes a record before it is fed, or drops it with false.
	edit    func(r *Record) bool
	born    time.Time // when the players, the sources and the generations began
	tab     time.Time // when the console's tab began; zero: it does not run
	base    Sample
	players []PlayerSpec
}

// newJvRun is a run whose clock starts at t0 with its first heartbeat.
func newJvRun(p Plan) *jvRun {
	r := &jvRun{e: newFakeEnv(), m: evidenceMachines(p)[0].(*evidenceMachine), at: t0, born: t0, base: heartbeat(t0), players: Players(p)}
	r.e.p = p
	r.base.Metrics = map[string]float64{evidenceDVRKey: 0, evidenceDeliveredKey: 0}
	r.base.Streams = slices.DeleteFunc(r.base.Streams, func(s StreamState) bool { return !slices.Contains(p.Streams, s.Name) })
	r.e.growth = verdictGrowth
	r.m.s.BoundsHash = BoundsHash() // as the mark of that clock-start leaves it
	r.start("run-start")
	return r
}

// start feeds a start mark, and the sources that it adopts.
func (r *jvRun) start(kind MarkKind) {
	r.feed(mark(kind, r.at))
	for _, s := range []struct{ row, streams string }{
		{"in-rtmp", "s-rtmp"},
		{"in-rtmps", "s-rtmps"},
		{"in-rtsp", "s-hls,s-rtsp"},
		{"in-rtsp", "s-fo"},
		{"in-rtsp", "s-fo,s-hls,s-rtsp"},
		{"in-srt-listener", "s-srtl"},
		{"in-srt-listener", "abr-sw"},
		{"in-srt-caller", "s-srtc"},
		{"in-udp", "s-udp"},
		{"in-rtp", "s-rtp"},
	} {
		r.feed(jvSource("source-start", s.row, s.streams, r.at, r.born))
	}
}

func jvSource(kind EventKind, row, streams string, at, started time.Time) Record {
	v := Event{At: at, Row: row, Kind: kind, Streams: strings.Split(streams, ",")}
	if kind == "source-start" {
		v.Got, v.Value = "started", float64(started.Unix())
	}
	return rec(v)
}

func (r *jvRun) feed(records ...Record) {
	for _, x := range records {
		if r.edit == nil || r.edit(&x) {
			r.e.feed(r.m, x)
		}
	}
}

// beats feeds a time d.
func (r *jvRun) beats(d time.Duration) {
	for end := r.at.Add(d); r.at.Before(end); r.at = r.at.Add(SampleEvery) {
		at, up := r.at, r.at.Sub(r.born)
		s := r.base
		s.At, s.Mono, s.NVENC, s.Host.NTP = at, int64(up), -1, -1
		if at.Second() < 10 {
			s.NVENC, s.Host.NTP = 2, 1
		}
		s.Metrics[evidenceDVRKey], s.Metrics[evidenceDeliveredKey] = 600e6, float64(int(up/time.Minute))
		s.Streams, s.Children = slices.Clone(s.Streams), slices.Clone(s.Children)
		r.feed(Record{Kind: "sample", Sample: &s})
		if at.Second() != 0 {
			continue
		}
		for _, p := range r.players {
			r.feed(rec(r.progress(p, at)))
		}
		minute := int(at.Sub(t0) / time.Minute)
		if minute%5 == 0 {
			r.feed(rec(Snapshot{At: at, Metrics: s.Metrics}))
		}
		if minute%10 == 0 && !r.tab.IsZero() && !at.Before(r.tab) {
			r.feed(rec(ConsoleTab{At: at, OK: true, Heap: 40e6, Cards: 4}))
		}
		if minute%60 == 30 {
			r.hourly(at)
		}
		r.wrapWindows(at)
	}
}

// jvWrap is how long 33-bit time lasts.
const jvWrap = time.Duration(1<<33) * time.Second / 90000

func (r *jvRun) progress(p PlayerSpec, at time.Time) Progress {
	up := at.Sub(r.born)
	out := Progress{At: at, Row: p.Row, Connected: true, Units: uint64(up / time.Second), WrapIn: -1, SessionAge: up.Seconds()}
	if slices.Contains(WrapRows(), p.Row) {
		out.Wraps, out.WrapIn = uint64(up/jvWrap), (jvWrap - up%jvWrap).Seconds()
	}
	out.Beyond24 = p.Row == "out-rtmp" && up > evidenceRTMPTime
	return out
}

// wrapWindows feeds the conform-wrap windows of a wrap, a minute after it.
func (r *jvRun) wrapWindows(at time.Time) {
	since := at.Sub(r.born)
	if since < jvWrap || since%jvWrap < time.Minute || since%jvWrap >= 2*time.Minute {
		return
	}
	for _, row := range WrapRows() {
		if r.m.players[row] {
			r.feed(rec(Window{At: at.Add(-2 * time.Minute), Dur: 2 * time.Minute, Row: row, Wrap: true, Frames: 3000, Rules: map[string]int{}}))
		}
	}
}

// hourly feeds one record of every row that has none by the minute.
func (r *jvRun) hourly(at time.Time) {
	check := func(row, expect string) {
		r.feed(rec(Event{At: at, Row: row, Kind: "check", Expect: expect, Got: expect, Value: 5}))
	}
	check("thumbnail", "200")
	check("watermark", "ok")
	check("dvr", "200")
	r.feed(rec(Window{At: at, Dur: 5 * time.Second, Row: "dvr", Frames: 15000, Rules: map[string]int{}}))
	check("auth", "401")
	check("play-token", "403")
	for _, expect := range []string{"403", "403", "200", "counted"} {
		check("policy", expect)
	}
	check("docs", "200")
	check("console-read", "200")
	r.feed(
		rec(Event{At: at, Row: "webhook-http", Kind: "webhook", Expect: "delivered", Got: "delivered", Value: 6}),
		rec(Event{At: at, Row: "event-feed", Kind: "feed", Value: 6}),
		rec(Event{At: at, Row: "decode-probe", Kind: "probe", Target: "out-dash", Expect: "ok", Got: "ok"}),
		rec(Window{At: at, Dur: 15 * time.Second, Row: "out-srt", Frames: 300, Rules: map[string]int{}}),
		rec(Window{At: at, Dur: 2 * time.Minute, Row: "out-dash", Long: true, Frames: 3000, Rules: map[string]int{}}),
	)
	for _, place := range evidencePlaces {
		r.feed(rec(Scan{At: at, Where: place, Kinds: map[string]int{}, Bytes: 4096}))
	}
	for row, op := range map[string]struct{ from, to, edit string }{
		"failover": {edit: "pinned"}, "flap": {}, "storm": {}, "config-put": {}, "reload": {},
		"edit-outputs": {"on/a", "off/b", "outputs"}, "edit-live": {"en", "vi", "live"}, "edit-timeout": {"10", "12", "live"},
		"edit-rebuild": {"both/300", "video/300", "rebuild"}, "template-rebuild": {"10", "20", "rebuild"},
		"asset-refresh": {"a", "b", ""}, "stream-churn": {edit: "live"}, "session-kick": {edit: "403"},
		"runtime-churn": {to: "reaped"},
	} {
		r.feed(rec(Event{At: at, Row: row, Kind: "op", Expect: op.from}))
		if op.edit != "" {
			r.feed(rec(Event{At: at, Row: row, Kind: "edit", Expect: op.edit, Got: op.edit}))
		}
		last := Event{At: at, Row: row, Kind: "op", Got: op.to}
		if row == "runtime-churn" {
			last.Expect = "reaped"
		}
		r.feed(rec(last))
	}
}

// clone is a run that goes on from here, through a checkpoint.
func (r *jvRun) clone(t testing.TB) *jvRun {
	t.Helper()
	b, err := json.Marshal(r.m.state())
	require.NoError(t, err)
	out := *r
	out.m = evidenceMachines(r.e.p)[0].(*evidenceMachine)
	require.NoError(t, json.Unmarshal(b, out.m.state()))
	e := *r.e
	e.filed, e.windows = map[string]*Finding{}, slices.Clone(r.e.windows)
	for id, f := range r.e.filed {
		c := *f
		e.filed[id] = &c
	}
	out.e = &e
	out.base.Metrics = maps.Clone(r.base.Metrics)
	return &out
}

// verdict asks for the verdict, the clock's uptime being the machine's own.
func (r *jvRun) verdict(u *Uninstall) (Verdict, []byte) {
	if s := r.m.s.Spans[evidenceProcess]; s != nil {
		r.e.c.LongestUptime = s.Longest
	}
	r.e.c.LongestBoot, r.e.c.LongestStart = testBoot, testStart
	return verdictOf(r.e, r.m, r.e.findings, u)
}

// jvReasons are the reasons of the verdict that begin with a prefix.
func (r *jvRun) reasons(prefix string) []string {
	v, _ := r.verdict(nil)
	return slices.DeleteFunc(v.Reasons, func(id string) bool { return !strings.HasPrefix(id, prefix) })
}

// evidence is the evidence that the run misses. Until the first wrap that is
// conform-wrap's too, which is left out.
func (r *jvRun) evidence() []string {
	missing := r.reasons("evidence:")
	if r.at.Sub(r.born) < jvWrap {
		missing = slices.DeleteFunc(missing, func(id string) bool { return id == "evidence:conform-wrap" })
	}
	return missing
}

// jvEdited is the evidence that a run of d misses when edit changes its
// records.
func jvEdited(p Plan, d time.Duration, edit func(r *Record) bool) []string {
	r := newJvRun(p)
	r.edit = edit
	r.beats(d)
	return r.evidence()
}

// jvHour is the counted hour of a time.
func jvHour(at time.Time) int { return int(at.Sub(t0) / time.Hour) }

func TestVerdictEvidencePerKind(t *testing.T) {
	const day = 4 * time.Hour // a short run is one day
	require.Empty(t, jvEdited(plan, day, nil), "a clean day")

	event := func(row string, kind EventKind, edit func(v *Event) bool) func(r *Record) bool {
		return func(r *Record) bool {
			if r.Event == nil || r.Event.Row != row || r.Event.Kind != kind {
				return true
			}
			return edit(r.Event)
		}
	}
	sample := func(edit func(s *Sample)) func(r *Record) bool {
		return func(r *Record) bool {
			if r.Sample != nil {
				edit(r.Sample)
			}
			return true
		}
	}
	lasting := func(wrong func(at time.Time) bool, edit func(s *Sample)) func(r *Record) bool {
		return sample(func(s *Sample) {
			if wrong(s.At) {
				edit(s)
			}
		})
	}
	drop := func(*Event) bool { return false }
	other := func(v *Event) bool { v.Got = "error"; return true }

	for name, c := range map[string]struct {
		d    time.Duration
		edit func(r *Record) bool
		want []string
	}{
		"a dead player": {day, func(r *Record) bool {
			if r.Progress != nil && r.Progress.Row == "out-dash" {
				r.Progress.Units = min(r.Progress.Units, uint64(3*3600-60))
			}
			return true
		}, []string{"evidence:out-dash"}},
		"a player whose tool starts again": {day, func(r *Record) bool {
			if r.Progress != nil && jvHour(r.Progress.At) >= 2 {
				r.Progress.Units -= 2 * 3600
			}
			return true
		}, nil},
		"an input down at the end": {day, lasting(func(at time.Time) bool { return at.Sub(t0) >= day-time.Minute }, func(s *Sample) {
			s.Streams[slices.IndexFunc(s.Streams, func(x StreamState) bool { return x.Name == "s-udp" })].State = "no_input"
		}), []string{"evidence:in-udp"}},
		"an input down in every hour but at its end": {day, lasting(func(at time.Time) bool { return at.Sub(t0)%time.Hour < 50*time.Minute }, func(s *Sample) {
			s.Streams[0].State = "backoff"
		}), nil},
		"a stream that is not listed": {day, sample(func(s *Sample) { s.Streams = s.Streams[1:] }), []string{"evidence:in-rtmp"}},

		"no thumbnail":            {day, event("thumbnail", "check", other), []string{"evidence:thumbnail"}},
		"no watermark check":      {day, event("watermark", "check", drop), []string{"evidence:watermark"}},
		"a wrong watermark":       {day, event("watermark", "check", other), nil},
		"no refusal":              {day, event("play-token", "check", other), []string{"evidence:play-token"}},
		"no 401":                  {day, event("auth", "check", other), []string{"evidence:auth"}},
		"no delivery":             {day, event("webhook-http", "webhook", func(v *Event) bool { v.Got = "missing"; return true }), []string{"evidence:webhook-http"}},
		"an empty feed":           {day, event("event-feed", "feed", func(v *Event) bool { v.Value = 0; return true }), []string{"evidence:event-feed"}},
		"one policy answer wrong": {day, event("policy", "check", func(v *Event) bool { return v.Expect != "counted" || other(v) }), []string{"evidence:policy"}},
		"a policy check wrong but one": {day, event("policy", "check", func(v *Event) bool {
			return jvHour(v.At) == 1 || other(v)
		}), nil},
		"no file delivery": {day, sample(func(s *Sample) { s.Metrics[evidenceDeliveredKey] = 9 }), []string{"evidence:webhook-file"}},
		"no session check": {day, sample(func(s *Sample) { s.Sessions = nil }), []string{"evidence:sessions"}},
		"no child":         {day, sample(func(s *Sample) { s.Children = s.Children[1:] }), []string{"evidence:abr-x264", "evidence:children"}},
		"tokens of a dead player": {day, func(r *Record) bool {
			return r.Progress == nil || r.Progress.Row != "out-abr-sw" || jvHour(r.Progress.At) >= 2
		}, []string{"evidence:out-abr-sw", "evidence:play-token"}},
		"playbacks that fail": {day, func(r *Record) bool {
			if r.Window != nil && r.Window.Row == "dvr" {
				if r.Window.Err = "http-4xx"; jvHour(r.Window.At)%2 == 0 {
					r.Window.Err, r.Window.Frames = "", 0
				}
			}
			return true
		}, []string{"evidence:dvr"}},
		"one playback": {day, func(r *Record) bool {
			return r.Window == nil || r.Window.Row != "dvr" || jvHour(r.Window.At) == 3
		}, nil},
		"a feature missing on the second day": {51 * time.Hour, func(r *Record) bool {
			return r.Event == nil || r.Event.Row != "docs" && r.Event.Row != "auth" || jvHour(r.Event.At)/24 != 1
		}, []string{"evidence:auth"}},

		"edits refused":           {day, event("edit-live", "edit", other), []string{"evidence:edit-live"}},
		"edits refused but one":   {day, event("edit-live", "edit", func(v *Event) bool { return jvHour(v.At) == 1 || other(v) }), nil},
		"a toggle that is stuck":  {day, event("asset-refresh", "op", func(v *Event) bool { v.Got = strings.Replace(v.Got, "b", "a", 1); return true }), []string{"evidence:asset-refresh"}},
		"publishers never reaped": {day, event("runtime-churn", "op", func(v *Event) bool { v.Got = strings.Replace(v.Got, "reaped", "listed", 1); return true }), []string{"evidence:runtime-churn"}},
		"operations that wait":    {day, event("reload", "op", func(v *Event) bool { v.Kind, v.Got = "hold", "recovery"; return true }), []string{"evidence:reload"}},
		"operations that are skipped": {day, func(r *Record) bool {
			if r.Window != nil && !r.Window.Long && r.Window.Row != "dvr" {
				*r = rec(Event{At: r.Window.At, Row: "churn-players", Kind: "op", Got: "skipped"})
			}
			return true
		}, []string{"evidence:churn-players"}},
		"windows with a violation": {day, func(r *Record) bool {
			if r.Window != nil && r.Window.Long {
				r.Window.Rules["segment-gap"] = 1
			}
			return true
		}, []string{"evidence:conform-long"}},
		"probes that fail": {day, event("decode-probe", "probe", func(v *Event) bool { v.Got = "exit"; return true }), []string{"evidence:decode-probe"}},

		"no snapshot": {day, func(r *Record) bool { return r.Snapshot == nil }, []string{"evidence:snapshot"}},
		"heartbeats that the guard refused": {day, lasting(func(at time.Time) bool { return at.Minute() < 7 }, func(s *Sample) {
			s.Metrics, s.Streams, s.Children = nil, nil, nil
		}), []string{"evidence:children"}},
		"no health":        {day, sample(func(s *Sample) { s.Healthz = false }), []string{"evidence:heartbeat"}},
		"no journal":       {day, sample(func(s *Sample) { s.JournalErr = "timeout" }), []string{"evidence:heartbeat"}},
		"no process":       {day, sample(func(s *Sample) { s.ProcErr = "unreadable" }), []string{"evidence:process"}},
		"no metrics":       {day, sample(func(s *Sample) { s.MetricsErr = "timeout" }), []string{"evidence:series", "evidence:sessions", "evidence:webhook-file"}},
		"no disk":          {day, sample(func(s *Sample) { s.DiskFree = 0 }), []string{"evidence:disk"}},
		"no host":          {day, sample(func(s *Sample) { s.Host.MemAvail = 0 }), []string{"evidence:host"}},
		"no tool":          {day, sample(func(s *Sample) { s.Tool.RSS = 0 }), []string{"evidence:tool"}},
		"no NTP":           {day, sample(func(s *Sample) { s.Host.NTP = -1 }), []string{"evidence:clock"}},
		"54 of 60 minutes": {day, lasting(func(at time.Time) bool { return at.Minute() < 6 }, func(s *Sample) { s.NVENC, s.Host.NTP = -1, -1 }), nil},
		"53 of 60 minutes": {day, lasting(func(at time.Time) bool { return at.Minute() < 7 }, func(s *Sample) { s.NVENC, s.Host.NTP = -1, -1 }), []string{"evidence:clock", "evidence:gpu"}},
		"324 of 360 beats": {day, lasting(func(at time.Time) bool { return at.Minute() < 6 }, func(s *Sample) { s.DiskFree = 0 }), nil},
		"323 of 360 beats": {day, lasting(func(at time.Time) bool {
			return at.Minute() < 6 || at.Minute() == 6 && at.Second() < 10
		}, func(s *Sample) { s.DiskFree = 0 }), []string{"evidence:disk"}},
		"a ladder that does not run needs no child": {day, sample(func(s *Sample) {
			s.Children = s.Children[1:]
			s.Streams[slices.IndexFunc(s.Streams, func(x StreamState) bool { return x.Name == "abr-sw" })].State = "backoff"
		}), []string{"evidence:abr-x264", "evidence:in-srt-listener"}},
	} {
		t.Run(name, func(t *testing.T) { require.Equal(t, c.want, jvNil(jvEdited(plan, c.d, c.edit))) })
	}
}

// jvNil is s, nil when it is empty.
func jvNil(s []string) []string {
	if len(s) == 0 {
		return nil
	}
	return s
}

// jvDead stops the Units of a player in some hours.
func jvDead(row string, dead func(hour int) bool) func(r *Record) bool {
	units := uint64(0)
	return func(r *Record) bool {
		if r.Progress != nil && r.Progress.Row == row {
			if !dead(jvHour(r.Progress.At)) {
				units++
			}
			r.Progress.Units = units
		}
		return true
	}
}

func TestVerdictEvidenceShare(t *testing.T) {
	// Of 50 hours, 47 are 94 % and 48 are 96 %.
	require.Equal(t, []string{"evidence:out-srt"}, jvEdited(plan, 50*time.Hour, jvDead("out-srt", func(h int) bool { return h >= 10 && h < 13 })))
	require.Empty(t, jvEdited(plan, 50*time.Hour, jvDead("out-srt", func(h int) bool { return h >= 10 && h < 12 })))
	require.Equal(t, []string{"evidence:out-srt"}, jvEdited(plan, 50*time.Hour, jvDead("out-srt", func(h int) bool { return h == 49 })))
}

func TestVerdictEvidenceWindows(t *testing.T) {
	r := newJvRun(plan)
	r.edit = func(x *Record) bool {
		if x.Sample != nil {
			x.Sample.Streams[slices.IndexFunc(x.Sample.Streams, func(s StreamState) bool { return s.Name == "s-udp" })].State = "no_input"
		}
		return true
	}
	r.e.windows = []fakeWindow{{kind: "planned", stream: "s-udp", from: t0, to: t0.Add(time.Hour)}}
	r.beats(time.Hour)
	require.Empty(t, r.evidence(), "a planned window counts as running")
	r.beats(time.Hour)
	require.Equal(t, []string{"evidence:in-udp"}, r.evidence())
	r.e.windows = []fakeWindow{{kind: "pause", from: t0, to: t0.Add(4 * time.Hour)}}
	r.beats(time.Hour)
	require.Equal(t, []string{"evidence:in-udp"}, r.evidence(), "two of three hours")
}

func TestVerdictEvidenceScans(t *testing.T) {
	scans := func(blind func(s *Scan) bool) []string {
		return jvEdited(plan, 24*time.Hour, func(r *Record) bool {
			if r.Scan != nil {
				r.Scan.Blind = blind(r.Scan)
			}
			return true
		})
	}
	require.Empty(t, scans(func(s *Scan) bool { return jvHour(s.At) < 2 }), "22 of a day")
	require.Equal(t, []string{"evidence:secret-scan"}, scans(func(s *Scan) bool { return jvHour(s.At) < 3 }))
	require.Equal(t, []string{"evidence:secret-scan"}, scans(func(s *Scan) bool { return s.Where == "journal" && jvHour(s.At) < 3 }), "each place counts")
	require.Equal(t, []string{"evidence:secret-scan"}, scans(func(s *Scan) bool { return jvHour(s.At) >= 22 }), "one of the last two hours")

	// Two scans in one hour and none in the next are the day's all the same.
	require.Empty(t, jvEdited(plan, 24*time.Hour, func(r *Record) bool {
		if r.Scan != nil && jvHour(r.Scan.At)%2 == 0 {
			r.Scan.At = r.Scan.At.Add(time.Hour)
		}
		return true
	}))
}

func TestVerdictEvidenceShort(t *testing.T) {
	r := newJvRun(plan)
	r.e.c.Start = time.Time{} // no clock-start
	r.beats(50*time.Minute + SampleEvery)
	require.Empty(t, r.evidence())
	totals := r.m.totals()
	require.Len(t, totals.hours, 1)
	require.Equal(t, 1, totals.days)

	disk := func(read int) []string {
		n := 0
		return jvEdited(plan, 50*time.Minute+SampleEvery, func(x *Record) bool {
			if x.Sample != nil {
				if n++; n > read {
					x.Sample.DiskFree = 0
				}
			}
			return true
		})
	}
	require.Empty(t, disk(270))
	require.Equal(t, []string{"evidence:disk"}, disk(269))

	r = newJvRun(plan)
	r.beats(49*time.Hour + SampleEvery)
	require.Empty(t, r.evidence())
	totals = r.m.totals()
	require.Equal(t, 2, totals.days)
	require.Len(t, totals.day(1), 24)
	require.Len(t, totals.day(2), 25)

	// Nothing was fed at all: every row misses its evidence.
	r = newJvRun(plan)
	require.Len(t, r.evidence(), len(Rows())-3)

	// A last hour of 9 minutes is part of the one before it.
	r = newJvRun(plan)
	r.edit = func(x *Record) bool { return x.Progress == nil || jvHour(x.Progress.At) < 5 }
	r.beats(5*time.Hour + 9*time.Minute)
	require.Empty(t, r.evidence())
	r.beats(2 * time.Minute)
	require.Contains(t, r.evidence(), "evidence:out-srt")
}

// TestVerdictEvidenceQuickChecks: with a Speed above 1 the policy checks come
// seconds apart, and each is still one of its own.
func TestVerdictEvidenceQuickChecks(t *testing.T) {
	r := newJvRun(plan)
	r.beats(SampleEvery)
	check := func(last string) {
		for _, a := range [][2]string{{"403", "403"}, {"200", "200"}, {"counted", last}} {
			r.feed(rec(Event{At: r.at, Row: "policy", Kind: "check", Expect: a[0], Got: a[1]}))
		}
		r.beats(SampleEvery)
	}
	check("counted")
	require.Equal(t, 1, r.m.s.Hours[0].Seen["policy"])
	check("uncounted")
	require.Equal(t, 1, r.m.s.Hours[0].Seen["policy"], "the wrong one takes itself back alone")
	check("counted")
	require.Equal(t, 2, r.m.s.Hours[0].Seen["policy"])
}

// TestVerdictEvidenceResumedOperation: an operation that the end of ossoak
// cut has no end, and the next one's start is not it.
func TestVerdictEvidenceResumedOperation(t *testing.T) {
	r := newJvRun(plan)
	r.beats(SampleEvery)
	op := func(expect, got string) {
		r.feed(rec(Event{At: r.at, Row: "edit-live", Kind: "op", Expect: expect, Got: got}))
	}
	op("en", "")
	r.start("resume")
	op("vi", "")
	op("", "en")
	require.Equal(t, 1, r.m.s.Hours[0].Seen["edit-live"])
	require.Empty(t, r.m.s.Open)
}

func TestVerdictEvidenceStarved(t *testing.T) {
	// The reads of a starved hour are none of a counted one.
	r := newJvRun(plan)
	r.beats(30 * time.Minute)
	r.edit = func(x *Record) bool {
		if x.Sample != nil {
			r.e.c.Counted -= SampleEvery
			r.e.c.Starved += SampleEvery
			x.Sample.Host.Pressure = 42
		}
		return true
	}
	r.beats(time.Hour)
	require.Equal(t, 180, r.m.s.Hours[0].Reads["disk"])
	require.Equal(t, 42.0, r.m.s.Days[1].Pressure)
	require.Equal(t, time.Hour, r.m.s.Days[1].Starved)
	require.Equal(t, 90*time.Minute-SampleEvery, r.m.s.Beat, "a span counts starved time")
}

func TestVerdictEvidenceOfPlan(t *testing.T) {
	p := plan
	p.NVENC = false
	p.Streams = slices.DeleteFunc(slices.Clone(p.Streams), func(s string) bool { return s == "abr-nv" || s == "s-fo" })
	r := newJvRun(p)
	r.edit = func(x *Record) bool {
		if x.Sample != nil {
			x.Sample.NVENC = -1
		}
		return true
	}
	r.beats(24 * time.Hour)
	v, _ := r.verdict(nil)
	require.Empty(t, r.evidence(), "a row that is not run is not asked for")
	for _, id := range append(v.Reasons, v.Pending...) {
		require.NotContains(t, id, "abr-nv")
		require.NotContains(t, id, "s-fo")
	}
}

func TestEvidenceCheckpoint(t *testing.T) {
	r := newJvRun(plan)
	r.beats(20 * time.Minute)
	back := r.clone(t)
	r.beats(40 * time.Minute)
	back.beats(40 * time.Minute)
	a, err := json.Marshal(r.m.state())
	require.NoError(t, err)
	b, err := json.Marshal(back.m.state())
	require.NoError(t, err)
	require.JSONEq(t, string(a), string(b))
}

func TestEvidenceSpan(t *testing.T) {
	var s evidenceSpan
	require.Zero(t, s.running(time.Hour))
	s.see("a", time.Hour)
	s.see("a", 3*time.Hour)
	require.Equal(t, 2*time.Hour, s.Longest)
	s.see("b", 4*time.Hour)
	require.Equal(t, 2*time.Hour, s.Longest, "the time between the two is in neither")
	require.Zero(t, s.running(4*time.Hour))
	s.Unusable = "b"
	s.see("b", 9*time.Hour)
	require.Equal(t, 2*time.Hour, s.Longest)
	require.Empty(t, s.ID)
	s.see("c", 10*time.Hour)
	s.see("", 20*time.Hour)
	s.see("c", 21*time.Hour)
	require.Equal(t, 2*time.Hour, s.Longest)
}

// TestEvidenceChildName: a child keeps its span while the API is down and its
// samples have no stream.
func TestEvidenceChildName(t *testing.T) {
	r := newJvRun(plan)
	r.beats(time.Hour)
	r.edit = func(x *Record) bool {
		if x.Sample != nil {
			x.Sample.APIErr = "timeout"
			x.Sample.Streams = nil
			for i := range x.Sample.Children {
				x.Sample.Children[i].Name = "thumbnailer"
			}
		}
		return true
	}
	r.beats(time.Hour)
	require.Equal(t, 2*time.Hour-SampleEvery, r.m.s.Spans["child-span:abr-sw"].Longest)
	require.Equal(t, strconv.Itoa(1001), strings.Split(r.m.s.Spans["child-span:abr-sw"].ID, "/")[1])
	require.Equal(t, time.Hour-SampleEvery, r.m.s.Spans["generation-span:s-fo"].Longest)
	r.edit = nil
	r.beats(time.Hour)
	require.Equal(t, 3*time.Hour-SampleEvery, r.m.s.Spans["generation-span:s-fo"].Longest)
}
