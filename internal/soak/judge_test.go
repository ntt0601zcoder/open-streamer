package soak

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

// countMachine counts the records and the clock-starts it sees.
type countMachine struct {
	key string
	s   struct{ Fed, Starts int }
}

func (m *countMachine) name() string { return m.key }

func (m *countMachine) feed(judgeEnv, Record) { m.s.Fed++ }

func (m *countMachine) clockStart(judgeEnv, time.Time) { m.s.Starts++ }

func (m *countMachine) state() any { return &m.s }

func (m *countMachine) tables(int) []Table { return nil }

// growMachine is a countMachine that answers for one process.
type growMachine struct{ countMachine }

func (m *growMachine) grown(boot string, start float64) []string {
	if boot != testBoot || start != testStart {
		return nil
	}
	return []string{"rss-growth", "heap-growth"}
}

func countMachines(Plan) []machine {
	return []machine{&countMachine{key: "count"}, &growMachine{countMachine{key: "grow"}}}
}

func TestJudgeSkeleton(t *testing.T) {
	j := newJudge(plan, countMachines)
	fed := func(j *Judge) int { return j.machines[0].(*countMachine).s.Fed }
	require.Zero(t, j.Position())
	at := func(n int64) Position { return Position{File: "20261215.jsonl", Offset: n} }
	j.Feed(at(1), mark("run-start", t0))
	j.Feed(at(2), mark("clock-start", t0))
	j.Feed(at(3), rec(heartbeat(t0)))
	j.Feed(at(4), rec(Finding{At: t0}))
	require.Equal(t, 3, fed(j), "a finding record is skipped")
	require.Equal(t, 1, j.machines[0].(*countMachine).s.Starts)
	require.Equal(t, at(4), j.Position())

	b, err := json.Marshal(j)
	require.NoError(t, err)
	back, err := loadJudge(plan, b, countMachines)
	require.NoError(t, err)
	require.Equal(t, 3, fed(back))
	require.Equal(t, at(4), back.Position())
	require.Equal(t, []string{"heap-growth", "rss-growth"}, back.grown(testBoot, testStart))
	require.Empty(t, back.grown("ffffffff", testStart))

	back.Feed(at(5), mark("resume", t0))
	require.Equal(t, 4, fed(back), "a resume goes on")
	back.Feed(at(6), mark("run-start", t0))
	require.Equal(t, 1, fed(back), "a second run-start starts afresh")

	require.Empty(t, newJudge(plan, func(Plan) []machine { return countMachines(plan)[:1] }).grown(testBoot, testStart))
	require.Len(t, NewJudge(plan).machines, len(newMachines(plan)))
}

func TestLoadJudgeRefuses(t *testing.T) {
	b, err := json.Marshal(newJudge(plan, countMachines))
	require.NoError(t, err)
	_, err = loadJudge(plan, b, func(Plan) []machine { return countMachines(plan)[:1] })
	require.ErrorContains(t, err, "another set of machines")
	_, err = loadJudge(plan, b, func(Plan) []machine {
		return []machine{&countMachine{key: "count"}, &countMachine{key: "other"}}
	})
	require.ErrorContains(t, err, "no machine other")
	_, err = loadJudge(plan, []byte(`{"Machines":{"count":7,"grow":{}}}`), countMachines)
	require.ErrorContains(t, err, "the machine count")
	_, err = LoadJudge(plan, []byte(`{`))
	require.Error(t, err)

	_, err = json.Marshal(newJudge(plan, func(Plan) []machine {
		return []machine{&countMachine{key: "twice"}, &countMachine{key: "twice"}}
	}))
	require.ErrorContains(t, err, "two machines have the name twice")
	_, err = json.Marshal(newJudge(plan, func(Plan) []machine { return []machine{&badState{}} }))
	require.ErrorContains(t, err, "the state of the machine bad")
}

// badState is a machine whose state is no JSON.
type badState struct{ countMachine }

func (*badState) name() string { return "bad" }

func (*badState) state() any { return func() {} }

func TestJudgePending(t *testing.T) {
	j := NewJudge(plan)
	var e judgeEnv = j
	requirePending(t, map[string]func(){
		"Findings":      func() { j.Findings() },
		"Clock":         func() { j.Clock() },
		"Recovering":    func() { j.Recovering() },
		"Rejudge":       func() { _, _ = Rejudge(t.TempDir(), plan) },
		"plan":          func() { e.plan() },
		"clock":         func() { e.clock() },
		"excused":       func() { e.excused("stall", "s-vod", t0) },
		"spanExcused":   func() { e.spanExcused("s-vod", t0, t0) },
		"spanOutside":   func() { e.spanOutside("s-vod", t0, t0) },
		"restartClosed": func() { e.restartClosed() },
		"file":          func() { e.file("stall", "out-srt", t0, 20) },
		"fileAs":        func() { e.fileAs("stall", "out-srt", t0, 20, S2) },
	})
}
