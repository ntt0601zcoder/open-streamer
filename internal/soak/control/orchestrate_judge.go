package control

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// orchFinding is what of a finding makes a new line in the ledger: a finding
// that goes on changes with every heartbeat, and its cache need not.
type orchFinding struct {
	severity soak.Severity
	review   bool
}

// orchJudge is the live judge: a judge that follows the ledger, and what it
// tells the rest of the run.
type orchJudge struct {
	o     *orchRun
	j     *soak.Judge
	from  soak.Position // where the next reading starts
	saved bool          // j comes from a checkpoint, and has read nothing since

	mark soak.Mark // this process's start
	own  bool      // the judge has read it
	mono int64     // of the last heartbeat read after it; -1: none

	cached map[string]orchFinding // the findings that the ledger holds, by ID
	status string                 // the text of status.txt
}

// judge follows the ledger until ctx ends, and then writes the checkpoint.
// The ledger is all that the judge is fed with: so it reads the marks that
// ossoak mark and ossoak grade append, and what the process before this one
// wrote last.
func (o *orchRun) judge(ctx context.Context, mark soak.Mark, fresh bool) {
	l := &orchJudge{o: o, mark: mark, mono: -1, cached: map[string]orchFinding{}}
	if !fresh {
		l.load()
	}
	if l.j == nil && !l.renew() {
		return
	}
	checkpoint := time.Now().Add(orchCheckpoint)
	var limited uint64
	for {
		l.tail(ctx)
		if ctx.Err() == nil {
			l.write()
		}
		if ctx.Err() == nil && !time.Now().Before(checkpoint) {
			l.save()
			checkpoint = time.Now().Add(orchCheckpoint)
			// Nothing else tells of a 429 that a second request overcame.
			if n := o.editor.RateLimited() + o.viewer.RateLimited(); n != limited {
				limited = n
				o.log.print("soak: run: the server limited requests of the soak")
			}
		}
		if o.clock.Sleep(ctx, o.every) != nil {
			l.save()
			return
		}
	}
}

func (l *orchJudge) checkpoint() string { return filepath.Join(l.o.dir, orchStateDir, "judge.json") }

// load takes up the judge of the last checkpoint. Without one, or with one of
// another build, the whole run is read again.
func (l *orchJudge) load() {
	b, err := os.ReadFile(l.checkpoint())
	if err != nil {
		return
	}
	j, err := soak.LoadJudge(l.o.plan, b)
	if err != nil {
		l.o.log.print("soak: run: the judge's checkpoint is of no use: the run is judged again from its start")
		return
	}
	l.j, l.from, l.saved = j, j.Position(), true
}

// renew starts a judge at the run's start mark.
func (l *orchJudge) renew() bool {
	_, from, err := soak.LastRunStart(l.o.dir)
	if err != nil { // the start mark is in it
		l.o.log.print(err.Error())
		return false
	}
	l.j, l.from, l.saved = soak.NewJudge(l.o.plan), from, false
	return true
}

// tail feeds the judge what the ledger has gained.
func (l *orchJudge) tail(ctx context.Context) {
	to, err := soak.ScanLedger(l.o.dir, l.from, func(pos soak.Position, r soak.Record) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		l.meet(r)
		for _, f := range l.j.Feed(pos, r) {
			if is := (orchFinding{f.Severity, f.Review}); l.cached[f.ID] != is {
				l.cached[f.ID] = is
				l.o.record(soak.Record{Kind: "finding", Finding: &f})
			}
		}
		l.saved = false
		return nil
	})
	l.from = to
	if err != nil && ctx.Err() == nil {
		l.o.log.print(err.Error())
		if l.saved { // the checkpoint points at no place of this ledger
			l.renew()
		}
	}
	l.o.gate.Judged(l.own, l.mono, l.j.Recovering())
}

// meet notes how far the judge is: at this process's start mark, and at which
// of its heartbeats. The planned windows that the process before this one
// opened may still be open.
func (l *orchJudge) meet(r soak.Record) {
	switch {
	case r.Mark != nil && r.Mark.Kind == l.mark.Kind && r.Mark.At.Equal(l.mark.At):
		l.own, l.mono = true, -1
	case r.Sample != nil && l.own:
		l.mono = r.Sample.Mono
	case r.Event != nil && r.Event.Kind == "planned" && !l.own:
		l.o.mu.Lock()
		defer l.o.mu.Unlock()
		if time.Since(r.Event.At.Add(r.Event.Window)) < orchWindows {
			l.o.windows = append(l.o.windows, *r.Event)
		}
	}
}

// save writes the checkpoint.
func (l *orchJudge) save() {
	b, err := json.Marshal(l.j)
	if err == nil {
		err = orchReplace(l.checkpoint(), b)
	}
	if err != nil {
		l.o.log.print("soak: run: write the judge's checkpoint: " + err.Error())
	}
}

// write replaces status.txt when what it says has changed.
func (l *orchJudge) write() {
	text := l.text()
	if text == l.status {
		return
	}
	if err := orchReplace(filepath.Join(l.o.dir, "status.txt"), []byte(text)); err != nil {
		l.o.log.print("soak: run: write status.txt: " + err.Error())
		return
	}
	l.status = text
}

// text is status.txt: a word and a value a line, numbers and IDs only. The
// counted time is in whole hours, so that a run that only goes on changes
// the file once an hour.
func (l *orchJudge) text() string {
	var b strings.Builder
	line := func(key string, value any) { _, _ = fmt.Fprintln(&b, key, value) }
	v, _ := soak.FinalVerdict(l.j, nil)
	c := v.Clock
	line("version", c.Version)
	switch {
	case c.Start.IsZero():
		line("clock", "not-started")
	case c.Stopped:
		line("clock", "stopped")
	default:
		line("clock", "running")
	}
	if !c.Start.IsZero() {
		line("clock-start", c.Start.UTC().Format(time.RFC3339))
	}
	line("counted-hours", int(c.Counted.Hours()))
	gate, inFlight := "open", 0
	if l.o.gate.Closed() {
		gate = "closed"
	}
	if s := l.o.sched.Load(); s != nil {
		inFlight = s.InFlight()
	}
	line("gate", gate)
	line("in-flight", inFlight)
	for _, id := range c.StoppedBy {
		line("stopped-by", id)
	}
	for _, open := range []struct {
		key  string
		none func(soak.Finding) bool
	}{
		{"S1", func(f soak.Finding) bool { return f.Review || f.Severity != soak.S1 }},
		{"S2", func(f soak.Finding) bool { return f.Review || f.Severity != soak.S2 }},
		{"review", func(f soak.Finding) bool { return !f.Review }},
	} {
		for _, f := range v.Findings {
			if !f.Calibration && !open.none(f) {
				line(open.key, f.ID)
			}
		}
	}
	for _, id := range v.Reasons {
		line("missing", id)
	}
	for _, id := range v.Pending {
		line("pending", id)
	}
	return b.String()
}

// orchLogAgain is how long a line that was printed is not printed again.
const orchLogAgain = 10 * time.Minute

// orchLogRefused stands for a line that the guard refused.
const orchLogRefused = "guard: a log line was refused"

// orchLog is the run's own log. What it prints goes to the journal of the
// user's manager, so each line passes the guard first.
type orchLog struct {
	w      io.Writer
	guard  *soak.Guard
	record func(soak.Record)

	mu   sync.Mutex
	said map[string]time.Time
}

func (l *orchLog) print(text string) {
	now := time.Now()
	l.mu.Lock()
	last, said := l.said[text]
	again := !said || now.Sub(last) >= orchLogAgain
	if again {
		l.said[text] = now
	}
	l.mu.Unlock()
	if again {
		PrintLog(l.w, l.guard, l.record, text)
	}
}

// PrintLog prints one line of ossoak's own log, unless g refuses it: then it
// prints a fixed line in its place, and gives record a guard record.
func PrintLog(w io.Writer, g *soak.Guard, record func(soak.Record), text string) {
	if kinds := g.Find([]byte(text)); len(kinds) > 0 {
		text = orchLogRefused
		record(soak.Record{Kind: "guard", Guard: &soak.GuardHit{At: time.Now().Round(0).UTC(), Record: "log", Kinds: kinds}})
	}
	_, _ = fmt.Fprintln(w, text)
}
