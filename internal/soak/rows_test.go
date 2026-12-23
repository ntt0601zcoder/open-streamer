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
	require.Len(t, soak.ProbeRows(allStreamsPlan()), 23)
	require.Subset(t, soak.ProbeRows(allStreamsPlan()), soak.RelayRows())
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

// TestRowStreams writes out the streams of every row that names any. The
// scheduler's locks and Touched rest on them: a row of a stream that copies
// another needs both.
func TestRowStreams(t *testing.T) {
	want := map[string][]string{
		"in-rtmp": {"s-rtmp"}, "in-rtmps": {"s-rtmps"}, "in-rtsp": {"s-rtsp"}, "in-hls": {"s-hls"},
		"in-srt-listener": {"abr-sw", "s-srtl"}, "in-srt-caller": {"s-srtc"}, "in-udp": {"s-udp"},
		"in-rtp": {"s-rtp"}, "in-httpts": {"s-httpts"}, "in-vod": {"s-vod"}, "in-copy": {"s-fo", "s-vod"},

		"out-hls-ts": {"s-rtmp"}, "out-hls-cmaf": {"s-rtmp"}, "out-dash": {"s-rtmp"}, "out-httpts": {"s-rtmp"},
		"out-rtmp": {"s-rtmp"}, "out-rtsp": {"s-rtmp"}, "out-srt": {"s-rtmp"}, "out-rtsp-udp": {"s-rtp"},
		"out-srt-pass": {"s-srtc"}, "out-https": {"s-rtmps"}, "out-rtmps": {"s-rtmps"}, "out-rtsps": {"s-rtmps"},
		"out-push": {"s-rtsp"}, "out-abr-sw": {"abr-sw"}, "out-abr-nv": {"abr-nv", "abr-sw"},
		"out-abr-cmaf": {"abr-nv", "abr-sw"}, "play-s-hls": {"s-hls"}, "play-s-rtsp": {"s-rtsp"},
		"play-s-srtl": {"s-srtl"}, "play-s-vod": {"s-vod"}, "play-s-fo": {"s-fo", "s-vod"},
		"play-s-tpl": {"s-tpl", "s-vod"}, "play-abr-churn": {"abr-churn", "s-rtmp"}, "play-s-udp": {"s-udp"},
		"play-s-httpts": {"s-httpts"},

		"abr-x264": {"abr-sw"}, "abr-nvenc": {"abr-nv"}, "abr-churn": {"abr-churn"}, "thumbnail": {"abr-sw"},
		"watermark": {"abr-sw"}, "dvr": {"s-fo"}, "play-token": {"abr-sw"}, "policy": {"s-rtmp", "s-srtc"},

		"failover": {"s-fo", "s-vod"}, "flap": {"s-fo", "s-vod"}, "edit-outputs": {"s-srtl"},
		"edit-live": {"abr-sw", "s-vod"}, "edit-timeout": {"s-udp"}, "edit-rebuild": {"abr-churn", "s-httpts"},
		"template-rebuild": {"s-tpl"}, "asset-refresh": {"abr-nv"}, "stream-churn": {"s-churn"},
		"session-kick": {"abr-sw"},
	}
	got := map[string][]string{}
	for _, r := range soak.Rows() {
		if len(r.Streams) > 0 {
			got[r.ID] = r.Streams
		}
	}
	require.Equal(t, want, got)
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
