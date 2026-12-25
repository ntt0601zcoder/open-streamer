package soak_test

import (
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// rnPlan is the plan that Init writes for a run, in a data directory of the
// test. With rooted the server runs from a directory of its own, as in the
// rehearsal.
func rnPlan(t *testing.T, run soak.Run, rooted bool) soak.Plan {
	t.Helper()
	o := itOptions(t)
	o.NVENC, o.Without = run.NVENC, run.Without
	want := o.Layout
	if rooted {
		o.LayoutRoot = filepath.Join(o.Dir, "root")
		want = want.Under(o.LayoutRoot)
	}
	p, err := soak.Init(o)
	require.NoError(t, err)
	require.Equal(t, want, p.Layout)
	saved, err := soak.LoadPlan(o.Dir)
	require.NoError(t, err)
	require.Equal(t, p, saved)
	require.Equal(t, p.Streams, itNames(itParse(t, itRead(t, o.Dir, "openstreamer.yaml")).Doc.Streams))
	return p
}

// rnPlans are the plans of the two runs, as Init writes them.
func rnPlans(t *testing.T) (ladders, protocols soak.Plan) {
	t.Helper()
	runs := soak.Runs()
	require.Len(t, runs, 2)
	return rnPlan(t, runs[0], false), rnPlan(t, runs[1], false)
}

// TestRunsTable: the two runs of D26, in their order, and what each leaves
// out.
func TestRunsTable(t *testing.T) {
	runs := soak.Runs()
	require.Len(t, runs, 2)
	ladders, protocols := runs[0], runs[1]

	require.Equal(t, "ladders", ladders.ID)
	require.True(t, ladders.NVENC)
	require.Equal(t, []string{
		"s-rtmps", "s-rtsp", "s-hls", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-fo", "abr-churn", "abr-loop", "s-tpl", "s-churn",
	}, ladders.Without)

	require.Equal(t, "protocols", protocols.ID)
	require.False(t, protocols.NVENC)
	require.Equal(t, []string{"s-srtl", "abr-sw", "s-av1"}, protocols.Without, "abr-nv goes with NVENC")

	for _, r := range runs {
		require.NotEmpty(t, r.What, r.ID)
		got, ok := soak.RunByID(r.ID)
		require.True(t, ok, r.ID)
		require.Equal(t, r, got)
	}
	for _, id := range []string{"", "Ladders", "rehearsal"} {
		got, ok := soak.RunByID(id)
		require.False(t, ok, id)
		require.Zero(t, got, id)
	}

	runs[0].Without[0] = "x" // the caller's own copy
	require.Equal(t, "s-rtmps", soak.Runs()[0].Without[0])
}

// TestRunsCoverEveryRow: no row of the soak is in neither run.
func TestRunsCoverEveryRow(t *testing.T) {
	t.Parallel()
	ladders, protocols := rnPlans(t)
	var first, second, both int
	for _, r := range soak.Rows() {
		inFirst, inSecond := ladders.Active(r), protocols.Active(r)
		require.True(t, inFirst || inSecond, "%s is in no run", r.ID)
		if inFirst {
			first++
		}
		if inSecond {
			second++
		}
		if inFirst && inSecond {
			both++
		}
	}
	require.Equal(t, [4]int{99, 60, 83, 44}, [4]int{len(soak.Rows()), first, second, both})
}

// TestRunsShareTheCore: s-rtmp and its seven players are the same in both
// runs, and each run has the outputs that the windows and the probes take in
// turn.
func TestRunsShareTheCore(t *testing.T) {
	t.Parallel()
	ladders, protocols := rnPlans(t)
	for _, tc := range []struct {
		plan                     soak.Plan
		players, conform, probes int
	}{{ladders, 13, 13, 12}, {protocols, 23, 22, 21}} {
		require.Contains(t, tc.plan.Streams, "s-rtmp")
		require.Len(t, soak.Players(tc.plan), tc.players)
		require.Len(t, soak.ConformRows(tc.plan), tc.conform)
		require.Len(t, soak.ProbeRows(tc.plan), tc.probes)
	}
	core := func(p soak.Plan) []soak.PlayerSpec {
		var out []soak.PlayerSpec
		for _, pl := range soak.Players(p) {
			if pl.Stream == "s-rtmp" {
				out = append(out, pl)
			}
		}
		return out
	}
	require.Len(t, core(ladders), 7)
	require.Equal(t, core(ladders), core(protocols))
}

// TestRunsInit: Init takes each run, for the install and below a root of its
// own, and the plan has the streams that the run does not leave out.
func TestRunsInit(t *testing.T) {
	t.Parallel()
	want := map[string][]string{
		"ladders": {"s-rtmp", "s-srtl", "s-vod", "abr-sw", "abr-nv", "s-av1"},
		"protocols": {
			"s-rtmp", "s-rtmps", "s-rtsp", "s-hls", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-vod", "s-fo",
			"abr-churn", "abr-loop", "s-tpl", "s-churn",
		},
	}
	require.Len(t, soak.Runs(), len(want))
	for _, run := range soak.Runs() {
		for name, rooted := range map[string]bool{"install": false, "root": true} {
			t.Run(run.ID+"/"+name, func(t *testing.T) {
				p := rnPlan(t, run, rooted)
				require.ElementsMatch(t, want[run.ID], p.Streams)
				require.Equal(t, run.NVENC, p.NVENC)
			})
		}
	}
}
