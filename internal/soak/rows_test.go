package soak_test

import (
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
)

func TestRowsTable(t *testing.T) {
	ids := map[string]bool{}
	for _, r := range soak.Rows() {
		require.Regexp(t, `^[a-z0-9]+(-[a-z0-9]+)*$`, r.ID)
		require.False(t, ids[r.ID], r.ID)
		ids[r.ID] = true
		require.NotEmpty(t, r.What, r.ID)
		require.True(t, slices.IsSorted(r.Streams), r.ID)
		require.Subset(t, allStreamsPlan().Streams, r.Streams, r.ID)
	}
	fo, _ := soak.RowByID("failover")
	require.Equal(t, 2*time.Hour, fo.Every)
	for id, every := range map[string]time.Duration{
		"out-rtmp": 10 * time.Second, "reload": 10 * time.Minute, "session-kick": 15 * time.Minute,
		"console-tab": 10 * time.Minute, "sessions": 10 * time.Second, "conform-long": 30 * time.Minute,
		"decode-probe": 15 * time.Minute, "runtime-churn": 15 * time.Minute, "churn-players": time.Minute,
		"gpu": time.Minute, "clock": time.Minute, "snapshot": 5 * time.Minute, "in-rtmp": 0, "conform-wrap": 0,
	} {
		require.Equal(t, every, mustRow(id).Every, id)
	}
	require.Equal(t, []string{"abr-sw"}, mustRow("session-kick").Streams)
	require.Equal(t, []string{"s-fo", "s-vod"}, fo.Streams)
	require.Equal(t, []string{"abr-nv", "abr-sw"}, mustRow("out-abr-cmaf").Streams)
	require.Equal(t, []string{"s-srtl"}, mustRow("edit-outputs").Streams)
	require.Equal(t, []string{"abr-sw"}, mustRow("watermark").Streams)
	require.Equal(t, []string{"abr-sw", "s-srtl"}, mustRow("in-srt-listener").Streams)
	require.Equal(t, []string{"s-fo", "s-vod"}, mustRow("in-copy").Streams)
	require.Equal(t, []string{"s-rtmp", "s-srtc"}, mustRow("policy").Streams)

	require.Len(t, soak.Players(allStreamsPlan()), 25)
	require.Len(t, soak.ConformRows(allStreamsPlan()), 24)
	require.NotContains(t, soak.ConformRows(allStreamsPlan()), "out-push")
	for _, p := range soak.Players(allStreamsPlan()) {
		require.True(t, ids[p.Row], p.Row)
		require.Equal(t, soak.RowOutput, mustRow(p.Row).Kind)
	}
	require.Subset(t, idsOf(soak.Players(allStreamsPlan())), soak.WrapRows())

	noRTSP := without(allStreamsPlan(), "s-rtsp")
	require.False(t, noRTSP.Active(mustRow("out-push")))
	require.False(t, noRTSP.Active(mustRow("in-rtsp")))
	require.NotContains(t, idsOf(soak.Players(noRTSP)), "out-push")
	noNV := without(allStreamsPlan(), "abr-nv") // the soak without NVENC
	for _, id := range []string{"storm", "config-put", "reload"} {
		require.Empty(t, mustRow(id).Streams, id)
		require.True(t, noNV.Active(mustRow(id)), id)
	}
	require.True(t, noNV.Active(mustRow("watermark")))
	for _, r := range soak.Rows() {
		toggles := []string{"edit-outputs", "edit-live", "edit-timeout", "edit-rebuild", "template-rebuild", "asset-refresh"}
		require.Equal(t, slices.Contains(toggles, r.ID), r.Toggle, r.ID)
		if r.Kind == soak.RowMeasure {
			require.Empty(t, r.Streams, r.ID)
		}
	}
	_, ok := soak.RowByID("no-such-row")
	require.False(t, ok)
}

// TestRowsAreCopies: a caller that changes what it got changes no table.
func TestRowsAreCopies(t *testing.T) {
	rows := soak.Rows()
	for i := range rows {
		for j := range rows[i].Streams {
			rows[i].Streams[j] = "x"
		}
	}
	require.Equal(t, []string{"s-fo", "s-vod"}, mustRow("failover").Streams)
	soak.Bounds()[0].S2 = 7
	soak.PlannedExcused()[0] = "x"
	require.NotEqual(t, 7.0, soak.Bounds()[0].S2)
	require.NotEqual(t, "x", soak.PlannedExcused()[0])
}

func TestRowKindString(t *testing.T) {
	for kind, text := range map[soak.RowKind]string{
		soak.RowInput: "input", soak.RowOutput: "output", soak.RowFeature: "feature", soak.RowSchedule: "schedule",
		soak.RowMeasure: "measure", soak.RowKind(9): "RowKind(9)",
	} {
		require.Equal(t, text, kind.String())
	}
}
