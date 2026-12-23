package soak

import (
	"bytes"
	"errors"
	"slices"
	"strings"
	"time"
)

// Verdict is what the run came to.
type Verdict struct {
	// Pass: no reason, and nothing pending.
	Pass bool
	// Reasons and Pending are the IDs of the conditions that are missing,
	// sorted. Pending holds only those that the epilogue brings.
	Reasons, Pending []string
	Clock            Clock
	Findings         []Finding
}

// The conditions. One that ends in a colon goes on with a row, a stream or
// the ID of a finding.
const (
	verdictClock       = "clock"
	verdictUptime      = "uptime"
	verdictBoundsHash  = "bounds-hash"
	verdictJournal     = "journal"
	verdictFinding     = "finding:"
	verdictReview      = "review:"
	verdictEvidence    = "evidence:"
	verdictSource      = "source-span:"
	verdictGeneration  = "generation-span:"
	verdictPID         = "pid-span:"
	verdictChild       = "child-span:"
	verdictWrapSeen    = "wrap-seen:"
	verdictWrapWindow  = "wrap-window:"
	verdictRTMPInput   = "rtmp-input"
	verdictRTMPOutput  = "rtmp-output"
	verdictSRT         = "srt-span"
	verdictTabDay      = "tab-day"
	verdictSignIn      = "sign-in-life"
	verdictRestart     = "planned-restart"
	verdictTabRestart  = "tab-after-restart"
	verdictDVRDisk     = "uninstall-dvr-disk"
	verdictWebhookFile = "uninstall-webhook-file"
	verdictSecret      = "uninstall-secret"
)

// Conditions are all that FinalVerdict can name: a whole ID, or one that
// ends in a colon before a row, a stream or the ID of a finding.
func Conditions() []string {
	return append([]string{
		verdictClock, verdictUptime, verdictBoundsHash, verdictJournal, verdictFinding, verdictReview, verdictEvidence,
		verdictSource, verdictGeneration, verdictPID, verdictChild, verdictWrapSeen, verdictWrapWindow,
		verdictRTMPInput, verdictRTMPOutput, verdictSRT, verdictTabDay, verdictSignIn,
	}, EpilogueConditions()...)
}

// EpilogueConditions are the five that no run can meet before its epilogue,
// and the only ones that are ever pending.
func EpilogueConditions() []string {
	return append([]string{verdictRestart, verdictTabRestart}, UninstallConditions()...)
}

// UninstallConditions are the three that the measure brings. The first
// stands for its two lines of the disk, dvr-disk and state-other.
func UninstallConditions() []string {
	return []string{verdictDVRDisk, verdictWebhookFile, verdictSecret}
}

// Stage is what a verdict is asked for: the steps of the epilogue that
// cannot be undone each need an answer before them.
type Stage uint8

// The stages.
const (
	StageFinal Stage = iota
	StageBeforeRestart
	StageBeforeUninstall
)

// ParseStage reads "final", "before-restart" or "before-uninstall". Its
// error does not quote s.
func ParseStage(s string) (Stage, error) {
	switch s {
	case "final":
		return StageFinal, nil
	case "before-restart":
		return StageBeforeRestart, nil
	case "before-uninstall":
		return StageBeforeUninstall, nil
	}
	return StageFinal, errors.New("soak: a stage is one of final, before-restart and before-uninstall")
}

// Go reports whether the run may go on to what follows a stage: after a pass
// the removal, and before the planned restart and before the measure what
// only the epilogue still brings may be missing.
func (v Verdict) Go(s Stage) bool {
	within := func(ids []string) bool {
		return len(v.Reasons) == 0 && !slices.ContainsFunc(v.Pending, func(id string) bool { return !slices.Contains(ids, id) })
	}
	switch s {
	case StageFinal:
		return v.Pass
	case StageBeforeRestart:
		return within(EpilogueConditions())
	case StageBeforeUninstall:
		return within(UninstallConditions())
	}
	return false
}

// verdictMissing is a condition that is not met. A span has how long it
// must be, the longest so far and the one that runs now.
type verdictMissing struct {
	ID                     string
	Need, Longest, Running time.Duration
	Earliest               time.Time // when it can be met; zero: nothing that runs will meet it
}

// pending reports whether the epilogue brings the condition.
func (c verdictMissing) pending() bool { return slices.Contains(EpilogueConditions(), c.ID) }

// FinalVerdict judges the run on the pass conditions. u is the measure: with
// nil, or with one that is stale, its three conditions are pending. A fresh
// one files its findings into j, so with one j is a judge of its own
// (Rejudge), never the live one. The text is PASS or FAIL, the missing
// conditions, one ID a line, and the tables that say why.
func FinalVerdict(j *Judge, u *Uninstall) (Verdict, []byte) {
	return verdictOf(j, evidenceOf(j.machines), j.Findings, u)
}

// evidenceOf is the evidence machine of a judge, which always has one.
func evidenceOf(machines []machine) *evidenceMachine {
	for _, m := range machines {
		if ev, ok := m.(*evidenceMachine); ok {
			return ev
		}
	}
	panic("soak: the judge has no evidence machine")
}

// verdictOf is FinalVerdict on what it reads of a judge. findings is asked
// after the measure has filed its own.
func verdictOf(e judgeEnv, m *evidenceMachine, findings func() []Finding, u *Uninstall) (Verdict, []byte) {
	if u != nil && uninstallStale(*u, m.s.At) {
		u = nil
	}
	if m.measure = u; u != nil {
		uninstallFile(e, *u, m.s.DVR)
	}
	v := Verdict{Clock: e.clock(), Findings: findings()}
	missing := m.missing(e, v.Findings)
	for _, c := range missing {
		if c.pending() {
			v.Pending = append(v.Pending, c.ID)
		} else {
			v.Reasons = append(v.Reasons, c.ID)
		}
	}
	v.Pass = len(missing) == 0
	return v, verdictText(v, m, missing)
}

// verdictWaived is a condition that the run cannot meet, for a reason that is
// no fault, and that the verdict does without.
type verdictWaived struct{ ID, Why string }

// waived are the conditions that are waived.
func (m *evidenceMachine) waived() []verdictWaived {
	if l := m.s.SignIn; !l.Expired && !l.Broken && l.Waived != "" {
		return []verdictWaived{{ID: verdictSignIn, Why: l.Waived}}
	}
	return nil
}

// missingSignIn is the condition that the server refused the sign-in in use
// once its life was over. It says nothing of how long that sign-in has been
// awake, which the tool alone counts.
func (m *evidenceMachine) missingSignIn(e judgeEnv) []verdictMissing {
	if m.s.SignIn.Expired || len(m.waived()) > 0 {
		return nil
	}
	return []verdictMissing{{ID: verdictSignIn, Earliest: m.signInEnds(e.clock())}}
}

// verdictText is the verdict for people.
func verdictText(v Verdict, m *evidenceMachine, missing []verdictMissing) []byte {
	var b bytes.Buffer
	if v.Pass {
		b.WriteString("PASS\n")
	} else {
		b.WriteString("FAIL\n")
	}
	for _, l := range []struct {
		title string
		ids   []string
	}{{"reasons:", v.Reasons}, {"pending:", v.Pending}} {
		if len(l.ids) > 0 {
			b.WriteString(l.title + "\n" + strings.Join(l.ids, "\n") + "\n")
		}
	}
	if waived := m.waived(); len(waived) > 0 {
		b.WriteString("waived:\n")
		for _, w := range waived {
			b.WriteString(w.ID + ": " + w.Why + "\n")
		}
	}
	tables := append(m.tables(v.lastDay()), reportConditions(missing, m.waived()))
	reportWrite(&b, append(tables, m.reportFindings(v.Findings)...))
	return b.Bytes()
}

// lastDay is the counted day that now runs, as the reports count.
func (v Verdict) lastDay() int {
	_, day := countedBlocks(v.Clock)
	return day
}

// missing are the conditions that are not met, sorted by ID.
func (m *evidenceMachine) missing(e judgeEnv, findings []Finding) []verdictMissing {
	out := slices.Concat(m.missingRun(e, findings), m.missingSpans(), m.missingWraps(), m.missingSignIn(e), m.missingEpilogue(e))
	for _, f := range findings {
		switch {
		case f.Calibration || f.Severity < S2:
		case f.Review:
			out = append(out, verdictMissing{ID: verdictReview + f.ID})
		default:
			out = append(out, verdictMissing{ID: verdictFinding + f.ID})
		}
	}
	totals := m.totals()
	for _, r := range Rows() {
		if m.asked(r) && !m.found(r, totals).OK {
			out = append(out, verdictMissing{ID: verdictEvidence + r.ID})
		}
	}
	slices.SortFunc(out, func(a, b verdictMissing) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// asked reports whether the verdict asks for the evidence of a row. Two rows
// have conditions of their own instead.
func (m *evidenceMachine) asked(r Row) bool {
	return r.ID != "planned-restart" && r.ID != "console-tab" && m.runs(r)
}

// after is the time at which something that lasts can have lasted d more.
func (m *evidenceMachine) after(d time.Duration) time.Time {
	if m.s.At.IsZero() {
		return time.Time{}
	}
	return m.s.At.Add(d)
}

// missingRun are the conditions of the whole run: its clock, its uptime, and
// what its marks say.
func (m *evidenceMachine) missingRun(e judgeEnv, findings []Finding) []verdictMissing {
	var out []verdictMissing
	c := e.clock()
	// A finding that stops the clock has a condition of its own. Anything
	// else that does, a stop-clock mark, is the clock's.
	halted := slices.ContainsFunc(c.StoppedBy, func(id string) bool {
		return !slices.ContainsFunc(findings, func(f Finding) bool { return f.ID == id })
	})
	if c.Start.IsZero() || c.Counted < ClockLength || halted {
		missing := verdictMissing{ID: verdictClock, Need: ClockLength}
		if !c.Start.IsZero() {
			missing.Longest, missing.Running = c.Counted, c.Counted
			if !halted {
				missing.Earliest = m.after(max(ClockLength-c.Counted, 0))
			}
		}
		out = append(out, missing)
	}

	grown := e.grown(c.LongestBoot, c.LongestStart)
	judged := !slices.ContainsFunc(verdictGrowth, func(bound string) bool { return !slices.Contains(grown, bound) })
	if c.LongestUptime < MinUptime || !judged {
		missing := verdictMissing{ID: verdictUptime, Need: MinUptime, Longest: c.LongestUptime}
		if s := m.s.Spans[evidenceProcess]; s != nil {
			missing.Running = s.running(m.s.Beat)
			if s.ID != "" && missing.Running < MinUptime {
				missing.Earliest = m.after(MinUptime - missing.Running)
			}
		}
		out = append(out, missing)
	}

	if !c.Start.IsZero() && m.s.BoundsHash != BoundsHash() { // a mark with none proves nothing
		out = append(out, verdictMissing{ID: verdictBoundsHash})
	}
	if m.s.Starts == 0 || m.s.NoJournal > 0 {
		out = append(out, verdictMissing{ID: verdictJournal})
	}
	return out
}

// verdictGrowth are the growth bounds that must have been computed for the
// process of the uptime: a blind one proves nothing.
var verdictGrowth = []string{"rss-growth", "heap-growth", "goroutine-growth", "fd-growth", "thread-growth", "cpu-growth"}

// missingSpans are the conditions on how long something lasted in one piece.
func (m *evidenceMachine) missingSpans() []verdictMissing {
	var out []verdictMissing
	// ask adds a condition unless each of its spans was long enough once.
	// Without a span there is nothing to ask for.
	ask := func(id string, need time.Duration, keys ...string) {
		c := verdictMissing{ID: id, Need: need, Longest: need, Running: need}
		met, never := true, false
		for _, key := range keys {
			s := m.s.Spans[key]
			if s == nil {
				s = &evidenceSpan{}
			}
			running := s.running(m.s.Beat)
			c.Longest, c.Running = min(c.Longest, s.Longest), min(c.Running, running)
			if s.Longest >= need {
				continue
			}
			met = false
			never = never || s.ID == ""
			if at := m.after(need - running); at.After(c.Earliest) {
				c.Earliest = at
			}
		}
		if never {
			c.Earliest = time.Time{}
		}
		if !met {
			out = append(out, c)
		}
	}
	runs := func(stream string) bool { return slices.Contains(m.p.Streams, stream) }

	for _, r := range Rows() {
		if streams, ok := evidenceSources[r.ID]; ok && m.p.Active(r) {
			keys := make([]string, 0, len(streams))
			for _, s := range streams {
				if runs(s) { // s-httpts plays without s-udp, but has no source then
					keys = append(keys, evidenceSourceOf+s)
				}
			}
			ask(verdictSource+r.ID, WrapRun, keys...)
		}
	}
	for _, s := range evidenceLongStreams {
		if runs(s) {
			ask(verdictGeneration+s, WrapRun, verdictGeneration+s)
		}
	}
	for _, s := range evidenceLadders {
		if runs(s) {
			ask(verdictPID+s, WrapRun, verdictPID+s)
		}
	}
	for _, s := range evidenceChildren {
		if runs(s) {
			ask(verdictChild+s, ChildRun, verdictChild+s)
		}
	}
	if runs(evidenceRTMPInput) {
		ask(verdictRTMPInput, evidenceRTMPRun, evidenceRTMP)
	}
	if m.players[evidenceRTMPOutput] {
		r := m.reported(evidenceRTMPOutput)
		if !r.Beyond && (!r.SessionBeyond || r.SessionJumped) {
			c := verdictMissing{ID: verdictRTMPOutput, Need: evidenceRTMPTime, Running: time.Duration(r.SessionAge * float64(time.Second))}
			if r.Read && !r.SessionJumped {
				c.Earliest = m.after(max(c.Need-c.Running, 0))
			}
			c.Longest = c.Running
			out = append(out, c)
		}
	}
	var srt []string
	if m.players[evidenceSRTOutput] {
		srt = append(srt, evidenceSession)
	}
	if runs(evidenceSRTInput) {
		srt = append(srt, evidenceSourceOf+evidenceSRTInput)
	}
	ask(verdictSRT, evidenceSRTRun, srt...)
	ask(verdictTabDay, evidenceTabRun, evidenceTab)
	return out
}

// evidenceRTMPTime is the end of RTMP's 24-bit time.
const evidenceRTMPTime = 0xFFFFFF * time.Millisecond

// missingWraps are the conditions of the rows that each see their time wrap.
func (m *evidenceMachine) missingWraps() []verdictMissing {
	var out []verdictMissing
	for _, id := range WrapRows() {
		if !m.players[id] {
			continue
		}
		r := m.reported(id)
		next := time.Time{}
		if r.WrapIn >= 0 {
			next = m.after(time.Duration(r.WrapIn * float64(time.Second)))
		}
		if r.WrapsSeen == 0 {
			out = append(out, verdictMissing{ID: verdictWrapSeen + id, Earliest: next})
		}
		if r.Passed == 0 {
			out = append(out, verdictMissing{ID: verdictWrapWindow + id, Earliest: next})
		}
	}
	return out
}

// missingEpilogue are the conditions that the epilogue brings.
func (m *evidenceMachine) missingEpilogue(e judgeEnv) []verdictMissing {
	var out []verdictMissing
	closed, ok := e.restartClosed()
	ok = ok && closed.After(e.clock().Start) // one of the calibration is no epilogue
	if !ok {
		out = append(out, verdictMissing{ID: verdictRestart})
	}
	if !ok || !m.s.TabOK.After(closed) {
		out = append(out, verdictMissing{ID: verdictTabRestart})
	}
	if m.measure == nil {
		for _, id := range UninstallConditions() {
			out = append(out, verdictMissing{ID: id})
		}
	}
	return out
}
