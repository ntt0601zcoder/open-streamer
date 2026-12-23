package soak

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// evidenceSources are the streams whose sources a pass condition asks for,
// by the input row that has the condition. The source of s-httpts is
// s-udp's, which it pulls from the server.
var evidenceSources = map[string][]string{
	"in-rtsp":         {"s-rtsp"},
	"in-hls":          {"s-hls"},
	"in-srt-listener": {"abr-sw", "s-srtl"},
	"in-srt-caller":   {"s-srtc"},
	"in-udp":          {"s-udp"},
	"in-rtp":          {"s-rtp"},
	"in-httpts":       {"s-udp"},
}

const (
	// A stream and a player for the conditions on RTMP's 24-bit time, and a
	// player and a stream for the one on SRT's 32-bit time.
	evidenceRTMPInput  = "s-rtmp"
	evidenceRTMPOutput = "out-rtmp"
	evidenceSRTOutput  = "out-srt"
	evidenceSRTInput   = "s-srtl"

	// evidenceRTMPRun is how long a source runs to pass the end of RTMP's
	// 24-bit time, 4.66 h, and evidenceSRTRun a connection to pass a wrap of
	// SRT's 32-bit time, 71.6 min.
	evidenceRTMPRun = 5 * time.Hour
	evidenceSRTRun  = 2 * time.Hour
	evidenceTabRun  = 24 * time.Hour

	// evidenceJumpNear is how near a jump of a row's time spoils a wrap.
	evidenceJumpNear = 10 * time.Minute
	// evidencePolicyGap is above the time between two events of one policy
	// check. It ends one that has no last answer.
	evidencePolicyGap = 10 * time.Minute
)

// evidenceJumpRows are the players that show a jump of src-rtmp's time.
var evidenceJumpRows = []string{"out-hls-ts", "out-httpts"}

// evidenceLongStreams are the streams that need one generation past a wrap.
var evidenceLongStreams = []string{"abr-nv", "abr-sw", "s-fo", "s-rtmp"}

// evidenceLadders are the ladders whose children run all week, and
// evidenceABR all the ladders.
var (
	evidenceLadders = []string{"abr-nv", "abr-sw"}
	evidenceABR     = []string{"abr-churn", "abr-nv", "abr-sw"}
)

// evidencePlaces are the places that each secret-scan reads. The events and
// the webhooks are searched as they come, and give a record only for a hit.
var evidencePlaces = []string{"config", "journal", "metrics", "policies", "sessions", "status", "streams", "tool-journal"}

// evidenceSpan is the longest time that one thing lasted, in heartbeat time.
// A pause adds nothing to it, and ends it only when the thing is another one
// after it.
type evidenceSpan struct {
	ID       string // of what lasts now; "" for nothing
	From     time.Duration
	Longest  time.Duration
	Unusable string // an ID that does not count
}

// see reads what lasts at a heartbeat time; "" ends the span.
func (s *evidenceSpan) see(id string, beat time.Duration) {
	if id == s.Unusable {
		id = ""
	}
	if id != s.ID {
		s.ID, s.From = id, beat
	}
	if id != "" {
		s.Longest = max(s.Longest, beat-s.From)
	}
}

// running is how long the span has lasted.
func (s *evidenceSpan) running(beat time.Duration) time.Duration {
	if s.ID == "" {
		return 0
	}
	return beat - s.From
}

// evidenceHour is what one counted hour showed.
type evidenceHour struct {
	Reads map[string]int  `json:",omitempty"` // of a measure row, the reads that had its fields
	Rose  map[string]bool `json:",omitempty"` // the players whose Units rose
	Seen  map[string]int  `json:",omitempty"` // of a feature or a schedule row, the records that are evidence
	Scans map[string]int  `json:",omitempty"` // by the place, the scans that read it
	// Status: a heartbeat of the hour read the status. Down are the streams
	// that did not run at the last one that did, and that no window excused.
	Status bool     `json:",omitempty"`
	Down   []string `json:",omitempty"`
}

// evidenceDay is what the clock did in one counted day; day 0 is before the
// clock-start.
type evidenceDay struct {
	Counted, Starved, Paused time.Duration
	Pauses                   int
	Pressure                 float64 // the highest of a starved heartbeat
}

// evidenceRow is what a long-lived player reported.
type evidenceRow struct {
	Read                 bool
	Units, Wraps, Jumps  uint64
	WrapIn, SessionAge   float64
	Session              int // the number of its connection
	SessionJumped        bool
	SessionBeyond        bool
	Beyond               bool // a connection that is over passed 24-bit time with no jump
	JumpAt               time.Time
	Recent               []time.Time // the wraps of the last minutes that a jump can still spoil
	WrapsSeen, Spoiled   int
	Passed, Failed, Skip int // its conform-wrap windows
	Days                 map[int]evidenceRises
}

// evidenceRises are a day's rises of a player's counters.
type evidenceRises struct{ Wraps, Jumps uint64 }

// evidenceOp is an operation of the scheduler that has started.
type evidenceOp struct {
	State string // of a toggle row, the state it started from
	Wrong bool   // an answer was not the expected one
}

// evidenceSource is a container that feeds streams.
type evidenceSource struct {
	Streams []string
	Started float64
	Up      bool
}

// evidenceGrade is a grade mark.
type evidenceGrade struct {
	At       time.Time
	Severity Severity
	Reason   string
}

// evidenceState is the state of the evidence machine.
type evidenceState struct {
	// Of the last heartbeat, and of the clock at it.
	At                       time.Time
	Start                    time.Time
	Counted, Starved, Paused time.Duration
	Pauses                   int
	Uptime                   time.Duration
	Beat                     time.Duration // the heartbeat time of the whole run

	Hours []evidenceHour // the counted hours, from the clock-start
	Days  []evidenceDay
	Rows  map[string]*evidenceRow
	Spans map[string]*evidenceSpan // by the condition, "source " and a stream, or what evidenceMachine.sample names

	Boot        string // the last boot ID that was read
	Server      string // the server's process
	Sources     map[string]evidenceSource
	SourceIDs   map[string]string // of a stream's sources, while all of them run into one server process
	Generations map[string]uint64
	Open        map[string]*evidenceOp
	Delivered   float64 // of the webhooks' file target; -1: not read yet
	PolicyAt    time.Time
	PolicyHour  int
	PolicyWrong bool
	TabOK       time.Time

	Starts, NoJournal int // the start marks, and those without the journal
	BoundsHash        string
	Grades            map[string]evidenceGrade
	DVR               []uninstallSample
}

// evidenceMachine keeps the evidence of the rows and the spans of the pass
// conditions, and files nothing.
type evidenceMachine struct {
	s evidenceState
	p Plan
	// players are the active player rows.
	players map[string]bool
	// measure is what FinalVerdict read, for the report beside it. It is no
	// part of the checkpoint: the live judge has none.
	measure *Uninstall
}

// evidenceMachines are the machines of Task 11c: the evidence of the rows
// and the spans of the pass conditions.
func evidenceMachines(p Plan) []machine {
	m := &evidenceMachine{p: p, players: map[string]bool{}, s: evidenceState{
		Rows: map[string]*evidenceRow{}, Spans: map[string]*evidenceSpan{}, Sources: map[string]evidenceSource{},
		SourceIDs: map[string]string{}, Generations: map[string]uint64{}, Open: map[string]*evidenceOp{}, Grades: map[string]evidenceGrade{},
		Delivered: -1,
	}}
	for _, pl := range Players(p) {
		m.players[pl.Row] = true
	}
	return []machine{m}
}

func (m *evidenceMachine) name() string { return "evidence" }

func (m *evidenceMachine) state() any { return &m.s }

// clockStart drops the evidence so far. The generations, the processes and
// the connections go on; a source counts from here, since one that was
// adopted across an upgrade must wrap in front of the new server.
func (m *evidenceMachine) clockStart(e judgeEnv, at time.Time) {
	c := e.clock()
	m.s.Start, m.s.Counted, m.s.Starved, m.s.Paused, m.s.Pauses = at, c.Counted, c.Starved, c.Paused, len(c.Pauses)
	m.s.Hours, m.s.PolicyAt, m.s.TabOK = nil, time.Time{}, time.Time{}
	for key := range m.s.Spans {
		if key == evidenceTab || key == evidenceRTMP || strings.HasPrefix(key, evidenceSourceOf) {
			delete(m.s.Spans, key)
		}
	}
	for _, r := range m.s.Rows {
		r.Beyond, r.Recent, r.WrapsSeen, r.Spoiled, r.Passed, r.Failed, r.Skip = false, nil, 0, 0, 0, 0, 0
	}
}

// The keys of the spans that are no condition of one stream.
const (
	evidenceSourceOf = "source " // and the stream
	evidenceProcess  = "process"
	evidenceTab      = "tab"
	evidenceRTMP     = "rtmp"
	evidenceSession  = "session"
)

func (m *evidenceMachine) feed(e judgeEnv, r Record) {
	switch {
	case r.Sample != nil:
		m.sample(e, r.Sample)
	case r.Snapshot != nil:
		if len(r.Snapshot.Metrics) > 0 {
			m.read("snapshot")
		}
	case r.Progress != nil:
		m.progress(r.Progress)
	case r.Event != nil:
		m.event(r.Event)
	case r.Window != nil:
		m.window(r.Window)
	case r.Scan != nil:
		if !r.Scan.Blind {
			h := m.hour()
			evidenceCount(&h.Scans, r.Scan.Where)
		}
	case r.Console != nil:
		m.console(r.Console)
	case r.Mark != nil:
		m.mark(r.Mark)
	}
}

// evidenceCount counts one more of a key.
func evidenceCount(counts *map[string]int, key string) {
	if *counts == nil {
		*counts = map[string]int{}
	}
	(*counts)[key]++
}

// hour is the counted hour that the last heartbeat fell in.
func (m *evidenceMachine) hour() *evidenceHour {
	n, _ := countedBlock(Clock{Counted: m.s.Counted})
	for len(m.s.Hours) <= n {
		m.s.Hours = append(m.s.Hours, evidenceHour{})
	}
	return &m.s.Hours[n]
}

func (m *evidenceMachine) read(row string) { h := m.hour(); evidenceCount(&h.Reads, row) }

func (m *evidenceMachine) seen(row string) { h := m.hour(); evidenceCount(&h.Seen, row) }

// span is the span of a key, made when it is new.
func (m *evidenceMachine) span(key string) *evidenceSpan {
	s := m.s.Spans[key]
	if s == nil {
		s = &evidenceSpan{}
		m.s.Spans[key] = s
	}
	return s
}

func (m *evidenceMachine) mark(k *Mark) {
	switch k.Kind {
	case "run-start", "resume":
		m.s.Starts++
		if !k.Journal {
			m.s.NoJournal++
		}
		clear(m.s.Open) // what the process before had started, it never ended
	case "clock-start":
		m.s.BoundsHash = k.BoundsHash
	case "grade":
		m.s.Grades[k.Finding] = evidenceGrade{At: k.At, Severity: k.Severity, Reason: k.Reason}
	}
}

func (m *evidenceMachine) sample(e judgeEnv, s *Sample) {
	c := e.clock()
	_, day := countedBlock(c)
	for len(m.s.Days) <= day {
		m.s.Days = append(m.s.Days, evidenceDay{})
	}
	d := &m.s.Days[day]
	counted, starved := max(c.Counted-m.s.Counted, 0), max(c.Starved-m.s.Starved, 0)
	d.Counted += counted
	d.Starved += starved
	d.Paused += c.Paused - m.s.Paused
	d.Pauses += len(c.Pauses) - m.s.Pauses
	m.s.At, m.s.Uptime = s.At, c.LongestUptime
	m.s.Counted, m.s.Starved, m.s.Paused, m.s.Pauses = c.Counted, c.Starved, c.Paused, len(c.Pauses)
	m.s.Beat += counted + starved
	if s.Boot != "" { // unread, it is no other boot
		m.s.Boot = s.Boot
	}

	// The reads are held against the counted time, which a starved heartbeat
	// is no part of.
	if starved > 0 {
		d.Pressure = max(d.Pressure, s.Host.Pressure)
	} else {
		for _, row := range m.fields(s) {
			m.read(row)
		}
	}
	m.features(s)
	m.running(e, s)
	m.spans(s)

	if v, ok := s.Metrics[evidenceDVRKey]; ok && s.MetricsErr == "" {
		m.s.DVR = append(m.s.DVR, uninstallSample{At: s.At, Beat: m.s.Beat, Bytes: v})
	}
	old := 0
	for old < len(m.s.DVR) && m.s.Beat-m.s.DVR[old].Beat >= uninstallKept {
		old++
	}
	m.s.DVR = m.s.DVR[old:]
}

var (
	evidenceDVRKey       = SeriesKey("openstreamer_dvr_bytes", map[string]string{"stream": "s-fo"})
	evidenceDeliveredKey = SeriesKey("openstreamer_webhook_delivered_total", map[string]string{"target": "hookfile"})
)

// fields are the measure rows whose fields a heartbeat read.
func (m *evidenceMachine) fields(s *Sample) []string {
	out := make([]string, 0, 9)
	for _, f := range []struct {
		row  string
		read bool
	}{
		{"heartbeat", s.Healthz && s.JournalErr == ""},
		{"process", s.ProcErr == "" && s.Server.PID > 0},
		{"children", m.childrenRead(s)},
		{"series", s.MetricsErr == "" && s.Series > 0},
		{"disk", s.DiskFree > 0},
		{"host", s.Host.MemAvail > 0},
		{"gpu", s.NVENC >= 0},
		{"clock", s.Host.NTP >= 0},
		{"tool", s.Tool.RSS > 0},
	} {
		if f.read {
			out = append(out, f.row)
		}
	}
	return out
}

// evidenceStatusRead reports whether a heartbeat read the status. One that
// the guard refused is written without its streams and its children, and with
// no error for them.
func evidenceStatusRead(s *Sample) bool { return s.APIErr == "" && len(s.Streams) > 0 }

// childrenRead reports whether every ladder that runs has a child in s.
func (m *evidenceMachine) childrenRead(s *Sample) bool {
	if !evidenceStatusRead(s) { // which ladders run is not known, nor the children's names
		return false
	}
	return !slices.ContainsFunc(s.Streams, func(st StreamState) bool {
		return st.State == "running" && slices.Contains(evidenceABR, st.Name) && slices.Contains(m.p.Streams, st.Name) && evidenceChild(s, st.Name) == nil
	})
}

// evidenceChild is the child of a stream in s, or nil.
func evidenceChild(s *Sample, stream string) *Proc {
	for i := range s.Children {
		if s.Children[i].Name == stream && s.Children[i].PID > 0 {
			return &s.Children[i]
		}
	}
	return nil
}

// features reads what a heartbeat shows of the feature rows.
func (m *evidenceMachine) features(s *Sample) {
	for _, f := range [][2]string{{"abr-x264", "abr-sw"}, {"abr-nvenc", "abr-nv"}, {"abr-churn", "abr-churn"}} {
		if evidenceChild(s, f[1]) != nil {
			m.seen(f[0])
		}
	}
	if s.MetricsErr != "" {
		return
	}
	if s.Sessions != nil {
		m.seen("sessions")
	}
	if v, ok := s.Metrics[evidenceDeliveredKey]; ok {
		// A drop is a new server, whose counter started at 0.
		if m.s.Delivered >= 0 && v != m.s.Delivered && v > 0 {
			m.seen("webhook-file")
		}
		m.s.Delivered = v
	}
}

// running keeps which streams do not run, as of the last heartbeat of the
// hour that read the status.
func (m *evidenceMachine) running(e judgeEnv, s *Sample) {
	if !evidenceStatusRead(s) {
		return
	}
	runs := make(map[string]bool, len(s.Streams))
	for _, st := range s.Streams {
		runs[st.Name] = st.State == "running"
	}
	h := m.hour()
	h.Status, h.Down = true, nil
	for _, stream := range m.p.Streams {
		if !runs[stream] && !e.excused("stream-down", stream, s.At) {
			h.Down = append(h.Down, stream)
		}
	}
}

// spans reads what lasts at a heartbeat. What it could not read says
// nothing, and ends no span.
func (m *evidenceMachine) spans(s *Sample) {
	beat := m.s.Beat
	if s.ProcErr == "" && s.Server.Start > 0 {
		if server := m.s.Boot + "/" + strconv.FormatFloat(s.Server.Start, 'g', -1, 64); server != m.s.Server {
			m.s.Server = server
			m.findSources()
		}
		m.span(evidenceProcess).see(m.s.Server, beat)
		for _, stream := range evidenceLadders {
			m.child(s, m.span("child-span:"+stream), stream)
		}
	}
	for stream, id := range m.s.SourceIDs {
		m.span(evidenceSourceOf+stream).see(id, beat)
	}
	m.span(evidenceRTMP).see(m.s.SourceIDs[evidenceRTMPInput], beat)
	if !evidenceStatusRead(s) {
		return
	}
	for _, stream := range evidenceLongStreams {
		generation, pid := "", ""
		if i := slices.IndexFunc(s.Streams, func(st StreamState) bool { return st.Name == stream }); i >= 0 {
			st := s.Streams[i]
			generation = m.s.Boot + "/" + strconv.FormatUint(st.Generation, 10) + "/" + strconv.FormatInt(st.Since.UnixMilli(), 10)
			m.s.Generations[stream] = st.Generation
			if st.TranscoderPID > 0 {
				pid = m.s.Boot + "/" + strconv.Itoa(st.TranscoderPID)
			}
		}
		m.span("generation-span:"+stream).see(generation, beat)
		if slices.Contains(evidenceLadders, stream) {
			m.span("pid-span:"+stream).see(pid, beat)
		}
	}
}

// child follows the child of a stream. While the API is down a sample names
// it "thumbnailer", so the one that is followed is known by its process. A
// sample with neither streams nor children did not read them.
func (m *evidenceMachine) child(s *Sample, span *evidenceSpan, stream string) {
	if !evidenceStatusRead(s) && len(s.Children) == 0 {
		return
	}
	id := func(p Proc) string {
		return m.s.Boot + "/" + strconv.Itoa(p.PID) + "/" + strconv.FormatFloat(p.Start, 'g', -1, 64)
	}
	if slices.ContainsFunc(s.Children, func(p Proc) bool { return id(p) == span.ID }) {
		span.see(span.ID, m.s.Beat)
		return
	}
	next := ""
	if p := evidenceChild(s, stream); p != nil {
		next = id(*p)
	}
	span.see(next, m.s.Beat)
}

// findSources names, for each stream that a condition asks for, the run of
// its sources into the server's process: "" when one of them does not run.
func (m *evidenceMachine) findSources() {
	m.s.SourceIDs = map[string]string{}
	keys := slices.Sorted(maps.Keys(m.s.Sources))
	streams := []string{evidenceRTMPInput}
	for _, of := range evidenceSources {
		streams = append(streams, of...)
	}
	for _, stream := range streams {
		id, up := "", m.s.Server != ""
		for _, key := range keys {
			if src := m.s.Sources[key]; slices.Contains(src.Streams, stream) {
				id += key + "@" + strconv.FormatFloat(src.Started, 'g', -1, 64) + " "
				up = up && src.Up
			}
		}
		if id != "" && up {
			id += m.s.Server
		} else {
			id = ""
		}
		m.s.SourceIDs[stream] = id
	}
}

func (m *evidenceMachine) progress(p *Progress) {
	r := m.row(p.Row)
	rise := func(before, now uint64) uint64 {
		switch {
		case !r.Read:
			return 0
		case now < before: // a new ossoak, whose counters start at 0
			return now
		}
		return now - before
	}
	if rise(r.Units, p.Units) > 0 {
		h := m.hour()
		if h.Rose == nil {
			h.Rose = map[string]bool{}
		}
		h.Rose[p.Row] = true
	}
	wraps, jumps := rise(r.Wraps, p.Wraps), rise(r.Jumps, p.Jumps)

	if !p.Connected || p.SessionAge < r.SessionAge {
		r.Session++
		r.Beyond = r.Beyond || r.SessionBeyond && !r.SessionJumped
		r.SessionJumped, r.SessionBeyond = false, false
	}
	r.SessionJumped = r.SessionJumped || jumps > 0
	r.SessionBeyond = r.SessionBeyond || p.Beyond24
	if p.Row == evidenceSRTOutput {
		id := ""
		if p.Connected {
			id = strconv.Itoa(r.Session)
		}
		m.span(evidenceSession).see(id, m.s.Beat)
	}

	r.Recent = slices.DeleteFunc(r.Recent, func(at time.Time) bool { return p.At.Sub(at) > evidenceJumpNear })
	if jumps > 0 {
		r.JumpAt = p.At
		r.Spoiled += len(r.Recent)
		r.WrapsSeen -= len(r.Recent)
		r.Recent = nil
		if s := m.span(evidenceRTMP); slices.Contains(evidenceJumpRows, p.Row) && s.ID != "" && s.running(m.s.Beat) < evidenceRTMPRun {
			// The end of the 24-bit time comes once in a source's life, so
			// this one says nothing about it any more. The jump shows on both
			// players, and the second finds the span ended.
			s.Unusable = s.ID
			s.see("", m.s.Beat)
		}
	}
	if wraps > 0 {
		if !r.JumpAt.IsZero() && p.At.Sub(r.JumpAt) <= evidenceJumpNear {
			r.Spoiled++
		} else {
			r.WrapsSeen++
			r.Recent = append(r.Recent, p.At)
		}
	}
	if wraps+jumps > 0 {
		day := max(len(m.s.Days)-1, 0)
		if r.Days == nil {
			r.Days = map[int]evidenceRises{}
		}
		r.Days[day] = evidenceRises{Wraps: r.Days[day].Wraps + wraps, Jumps: r.Days[day].Jumps + jumps}
	}
	r.Read, r.Units, r.Wraps, r.Jumps = true, p.Units, p.Wraps, p.Jumps
	r.WrapIn, r.SessionAge = p.WrapIn, p.SessionAge
}

// row is what a player reported, made when it is new.
func (m *evidenceMachine) row(id string) *evidenceRow {
	r := m.reported(id)
	m.s.Rows[id] = r
	return r
}

// reported is row for a reader: it leaves the state as it is.
func (m *evidenceMachine) reported(id string) *evidenceRow {
	if r := m.s.Rows[id]; r != nil {
		return r
	}
	return &evidenceRow{WrapIn: -1}
}

func (m *evidenceMachine) event(v *Event) {
	answered := v.Got != "" && v.Got == v.Expect
	switch v.Kind {
	case "source-start", "source-exit":
		if v.Row == "runtime-churn" {
			return
		}
		key := v.Row + "/" + strings.Join(v.Streams, ",")
		src := m.s.Sources[key]
		src.Streams, src.Up = v.Streams, v.Kind == "source-start"
		if src.Up {
			src.Started = v.Value
		}
		m.s.Sources[key] = src
		m.findSources()
	case "op":
		m.op(v)
	case "edit":
		if op := m.s.Open[v.Row]; op != nil && !answered {
			op.Wrong = true
		}
	case "webhook":
		if v.Got == "delivered" && v.Value > 0 {
			m.seen(v.Row)
		}
	case "feed":
		if v.Value > 0 {
			m.seen(v.Row)
		}
	case "probe":
		if answered {
			m.seen(v.Row)
		}
	case "check":
		switch v.Row {
		case "policy":
			m.policy(v, answered)
		case "dvr": // its playbacks are windows
		case "watermark": // its rule reads either answer
			m.seen(v.Row)
		default: // thumbnail, auth, play-token, docs and console-read
			if answered {
				m.seen(v.Row)
			}
		}
	}
}

// op reads the start or the end of an operation. The end is evidence when
// every answer in between was the expected one, and when a toggle row left
// the state it started from.
func (m *evidenceMachine) op(v *Event) {
	if v.Row == "conform-wrap" {
		if v.Got == "skipped" && v.Target != "" {
			m.row(v.Target).Skip++
		}
		return
	}
	if v.Got == "skipped" {
		return
	}
	op := m.s.Open[v.Row]
	if op == nil {
		m.s.Open[v.Row] = &evidenceOp{State: v.Expect}
		return
	}
	delete(m.s.Open, v.Row)
	wrong := op.Wrong || v.Expect != "" && v.Got != v.Expect || op.State != "" && (v.Got == "" || v.Got == op.State)
	if !wrong {
		m.seen(v.Row)
	}
}

// policy reads one event of a policy check, which is evidence as a whole:
// it is counted at its first event, and taken back at the first answer that
// was not expected. Its last one says whether the refusals were counted.
func (m *evidenceMachine) policy(v *Event, answered bool) {
	if m.s.PolicyAt.IsZero() || v.At.Sub(m.s.PolicyAt) > evidencePolicyGap {
		m.seen(v.Row)
		m.s.PolicyHour, m.s.PolicyWrong = len(m.s.Hours)-1, false
	}
	m.s.PolicyAt = v.At
	if !answered && !m.s.PolicyWrong {
		m.s.PolicyWrong = true
		m.s.Hours[m.s.PolicyHour].Seen[v.Row]--
	}
	if v.Expect == "counted" {
		m.s.PolicyAt = time.Time{}
	}
}

func (m *evidenceMachine) window(w *Window) {
	passed := w.Err == "" && w.Frames > 0
	if w.Row == "dvr" {
		if passed {
			m.seen("dvr")
		}
		return
	}
	for _, n := range w.Rules {
		passed = passed && n == 0
	}
	kind := "churn-players"
	switch {
	case w.Long:
		kind = "conform-long"
	case w.Wrap:
		kind = "conform-wrap"
		// A window that no wrap fell in shows nothing of one. The player
		// reports it at the next progress.
		r := m.row(w.Row)
		passed = passed && slices.ContainsFunc(r.Recent, func(at time.Time) bool {
			return !at.Before(w.At) && !at.After(w.At.Add(w.Dur+2*SampleEvery))
		})
		if passed {
			r.Passed++
		} else {
			r.Failed++
		}
	}
	if passed {
		m.seen(kind)
	}
}

func (m *evidenceMachine) console(t *ConsoleTab) {
	switch {
	case t.OK:
		m.span(evidenceTab).see(evidenceTab, m.s.Beat)
		m.s.TabOK = t.At
	case t.Err == "stopped": // the next tab begins again
		m.span(evidenceTab).see("", m.s.Beat)
	}
}

// evidenceShare reports whether have of n hours are the 95 % that a row
// needs.
func evidenceShare(have, n int) bool { return 100*have >= 95*n }

// evidenceFound is the evidence of one row.
type evidenceFound struct {
	OK bool
	// Have of Of hours, or of days for a row that is counted by the day.
	Have, Of int
}

// evidenceTotals is the evidence of the run by the report's hours and days:
// a short last hour or day belongs to the one before it.
type evidenceTotals struct {
	hours   []evidenceHour
	days    int
	counted time.Duration
}

// totals folds what the machine keeps into the report's blocks.
func (m *evidenceMachine) totals() evidenceTotals {
	n, _ := countedBlocks(Clock{Counted: m.s.Counted})
	t := evidenceTotals{hours: make([]evidenceHour, n), days: blocks(m.s.Counted, dayLength, lastDayMin), counted: m.s.Counted}
	copy(t.hours, m.s.Hours)
	last := &t.hours[n-1]
	for _, h := range m.s.Hours[min(n, len(m.s.Hours)):] {
		last.Reads, last.Seen, last.Scans = evidenceSum(last.Reads, h.Reads), evidenceSum(last.Seen, h.Seen), evidenceSum(last.Scans, h.Scans)
		rose := maps.Clone(last.Rose)
		if rose == nil {
			rose = map[string]bool{}
		}
		maps.Copy(rose, h.Rose)
		last.Rose = rose
		if h.Status {
			last.Status, last.Down = true, h.Down
		}
	}
	return t
}

// evidenceSum is a new map with the counts of both.
func evidenceSum(a, b map[string]int) map[string]int {
	out := make(map[string]int, len(a))
	maps.Copy(out, a)
	for k, n := range b {
		out[k] += n
	}
	return out
}

// day are the hours of the k-th day, from 1.
func (t evidenceTotals) day(k int) []evidenceHour {
	from := min((k-1)*24, len(t.hours))
	if k >= t.days {
		return t.hours[from:]
	}
	return t.hours[from:min(k*24, len(t.hours))]
}

// only is the k-th day as a run of its own.
func (t evidenceTotals) only(k int) evidenceTotals {
	of := evidenceTotals{hours: t.day(k), days: 1}
	of.counted = time.Duration(len(of.hours)) * time.Hour
	if k >= t.days {
		of.counted = t.counted - time.Duration(k-1)*dayLength
	}
	return of
}

// long is the counted time of the i-th hour.
func (t evidenceTotals) long(i int) time.Duration {
	if i < len(t.hours)-1 {
		return time.Hour
	}
	return t.counted - time.Duration(i)*time.Hour
}

// found is the evidence of a row over the run. A row whose evidence is a
// condition of its own, or that the plan does not run, has it always.
func (m *evidenceMachine) found(r Row, t evidenceTotals) evidenceFound {
	switch r.Kind {
	case RowInput:
		return evidenceHours(t, func(_ int, h evidenceHour) bool {
			return h.Status && !slices.ContainsFunc(r.Streams, func(s string) bool { return slices.Contains(h.Down, s) })
		})
	case RowOutput:
		return evidenceHours(t, func(_ int, h evidenceHour) bool { return h.Rose[r.ID] })
	case RowFeature:
		return evidenceDays(t, func(hours []evidenceHour) bool {
			if r.ID == "play-token" && m.players["out-abr-sw"] {
				rose := 0
				for _, h := range hours {
					if h.Rose["out-abr-sw"] {
						rose++
					}
				}
				if !evidenceShare(rose, len(hours)) {
					return false
				}
			}
			return slices.ContainsFunc(hours, func(h evidenceHour) bool { return h.Seen[r.ID] > 0 })
		})
	case RowSchedule:
		f := evidenceFound{Of: len(t.hours)}
		for _, h := range t.hours {
			if h.Seen[r.ID] > 0 {
				f.Have++
			}
		}
		f.OK = f.Have > 0
		return f
	case RowMeasure:
		if r.ID == "secret-scan" {
			return evidenceScans(t)
		}
		return evidenceHours(t, func(i int, h evidenceHour) bool {
			// The least is 90 % of the cadences that fit, rounded down.
			return h.Reads[r.ID] >= max(int(t.long(i)/r.Every)*9/10, 1)
		})
	}
	return evidenceFound{}
}

// evidenceHours is the evidence of a row that needs 95 % of the hours and
// the last one.
func evidenceHours(t evidenceTotals, has func(i int, h evidenceHour) bool) evidenceFound {
	f, last := evidenceFound{Of: len(t.hours)}, false
	for i, h := range t.hours {
		if last = has(i, h); last {
			f.Have++
		}
	}
	f.OK = last && evidenceShare(f.Have, f.Of)
	return f
}

// evidenceDays is the evidence of a row that needs every day.
func evidenceDays(t evidenceTotals, has func(hours []evidenceHour) bool) evidenceFound {
	f := evidenceFound{Of: t.days}
	for k := range t.days {
		if has(t.day(k + 1)) {
			f.Have++
		}
	}
	f.OK = f.Have == f.Of
	return f
}

// evidenceScans is the evidence of secret-scan. A hold moves a scan by
// minutes, into the next hour, so it is counted by the day: two may be
// missing of each, and none of the last two hours.
func evidenceScans(t evidenceTotals) evidenceFound {
	// The scans of the place that was read least.
	scans := func(hours []evidenceHour) int {
		least := -1
		for _, place := range evidencePlaces {
			n := 0
			for _, h := range hours {
				n += h.Scans[place]
			}
			if least < 0 || n < least {
				least = n
			}
		}
		return least
	}
	f := evidenceDays(t, func(hours []evidenceHour) bool { return scans(hours) >= len(hours)-2 })
	f.OK = f.OK && scans(t.hours[max(len(t.hours)-2, 0):]) > 0
	return f
}
