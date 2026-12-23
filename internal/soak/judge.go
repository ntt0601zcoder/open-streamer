package soak

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"
)

// Judge reads the ledger one record at a time and holds what its machines
// make of it. It is the judgeEnv of its machines, and its JSON is the
// checkpoint. It belongs to Task 11a, which writes the methods that are
// pending here.
type Judge struct {
	plannedRun Plan
	build      func(Plan) []machine // of a fresh run
	pos        Position
	machines   []machine
}

// NewJudge returns a judge that has read nothing.
func NewJudge(p Plan) *Judge { return newJudge(p, newMachines) }

// newJudge is NewJudge with the machines that build makes, now and at each
// run-start.
func newJudge(p Plan, build func(Plan) []machine) *Judge {
	return &Judge{plannedRun: p, build: build, machines: build(p)}
}

// Feed reads the next record, pos being the position after its line, and
// returns the findings that it opened or changed. A run-start mark starts a
// fresh run. A finding record is the judge's own cache, and is skipped.
func (j *Judge) Feed(pos Position, r Record) []Finding {
	j.pos = pos
	if r.Finding != nil {
		return nil
	}
	if r.Mark != nil {
		switch r.Mark.Kind {
		case "run-start":
			j.machines = j.build(j.plannedRun)
		case "clock-start":
			for _, m := range j.machines {
				m.clockStart(j, r.Mark.At)
			}
		}
	}
	for _, m := range j.machines {
		m.feed(j, r)
	}
	return nil // none can be open: file and fileAs are pending
}

// Findings are the findings so far, sorted by ID, with the grades applied.
func (j *Judge) Findings() []Finding { panic(errPending) } // Task 11a

// Clock is the run's clock.
func (j *Judge) Clock() Clock { panic(errPending) } // Task 11a

// Position is the position after the last record fed.
func (j *Judge) Position() Position { return j.pos }

// Recovering reports whether, as of the last record fed, a planned
// restart's window or a pause's recovery window is open.
func (j *Judge) Recovering() bool { panic(errPending) } // Task 11a

// judgeCheckpoint is the judge's JSON.
type judgeCheckpoint struct {
	Position Position
	Machines map[string]json.RawMessage // the states, by the machine's name
}

// MarshalJSON writes the checkpoint, which LoadJudge reads.
func (j *Judge) MarshalJSON() ([]byte, error) {
	c := judgeCheckpoint{Position: j.pos, Machines: map[string]json.RawMessage{}}
	for _, m := range j.machines {
		if _, ok := c.Machines[m.name()]; ok {
			return nil, fmt.Errorf("soak: two machines have the name %s", m.name())
		}
		b, err := json.Marshal(m.state())
		if err != nil {
			return nil, fmt.Errorf("soak: the state of the machine %s: %w", m.name(), err)
		}
		c.Machines[m.name()] = b
	}
	return json.Marshal(c)
}

// LoadJudge returns the judge of a checkpoint written with json.Marshal. A
// checkpoint of other machines than this build's is an error: read the
// ledger again instead.
func LoadJudge(p Plan, b []byte) (*Judge, error) { return loadJudge(p, b, newMachines) }

// loadJudge is LoadJudge with the machines that build makes.
func loadJudge(p Plan, b []byte, build func(Plan) []machine) (*Judge, error) {
	var c judgeCheckpoint
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("soak: read a checkpoint: %w", err)
	}
	j := newJudge(p, build)
	j.pos = c.Position
	if len(c.Machines) != len(j.machines) {
		return nil, errors.New("soak: read a checkpoint: it is of another set of machines")
	}
	for _, m := range j.machines {
		state, ok := c.Machines[m.name()]
		if !ok {
			return nil, fmt.Errorf("soak: read a checkpoint: it has no machine %s", m.name())
		}
		if err := json.Unmarshal(state, m.state()); err != nil {
			return nil, fmt.Errorf("soak: read a checkpoint: the machine %s: %w", m.name(), err)
		}
	}
	return j, nil
}

// Rejudge returns a fresh judge that has read a data directory's ledger from
// its last run-start mark on.
func Rejudge(dir string, p Plan) (*Judge, error) { panic(errPending) } // Task 11a

// grown joins the answers of the machines that are a grower, sorted.
func (j *Judge) grown(boot string, start float64) []string {
	var out []string
	for _, m := range j.machines {
		if g, ok := m.(grower); ok {
			out = append(out, g.grown(boot, start)...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (j *Judge) plan() Plan { panic(errPending) } // Task 11a

func (j *Judge) clock() Clock { panic(errPending) } // Task 11a

func (j *Judge) excused(bound, stream string, at time.Time) bool { panic(errPending) } // Task 11a

func (j *Judge) spanExcused(stream string, from, to time.Time) bool { panic(errPending) } // Task 11a

func (j *Judge) spanOutside(stream string, from, to time.Time) time.Duration { panic(errPending) } // Task 11a

func (j *Judge) restartClosed() (at time.Time, ok bool) { panic(errPending) } // Task 11a

func (j *Judge) file(bound, row string, start time.Time, value float64) *Finding { panic(errPending) } // Task 11a

func (j *Judge) fileAs(bound, row string, start time.Time, value float64, sev Severity) *Finding { // Task 11a
	panic(errPending)
}
