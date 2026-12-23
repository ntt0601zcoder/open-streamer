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
		require.Subset(t, casesPlan().Streams, r.Streams, r.ID)
	}
	fo, _ := soak.RowByID("failover")
	require.Equal(t, 2*time.Hour, fo.Every)
	for id, every := range map[string]time.Duration{
		"out-rtmp": 10 * time.Second, "reload": 10 * time.Minute, "session-kick": 15 * time.Minute,
		"console-tab": 10 * time.Minute, "sessions": 10 * time.Second, "conform-long": 30 * time.Minute,
		"decode-probe": 15 * time.Minute, "runtime-churn": 15 * time.Minute, "churn-players": time.Minute,
		"gpu": time.Minute, "clock": time.Minute, "snapshot": 5 * time.Minute, "in-rtmp": 0, "conform-wrap": 0,
		// The cases added on 2026-12-23.
		"sign-in": 30 * time.Minute, "sign-ins": time.Hour, "sign-in-revoke": 24 * time.Hour, "edit-meta": time.Hour,
		"restart-stream": time.Hour, "player-limit": 24 * time.Hour, "listener-move": 24 * time.Hour,
		"log-level": 24 * time.Hour, "cli-token": 24 * time.Hour, "settings": time.Hour, "dvr-ladder": time.Hour,
		"abr-loop": 0, "srt-rekey": 0, "in-copy-av1": 0, "out-srt-long": 10 * time.Second,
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

	require.Len(t, soak.Rows(), 99)
	require.Len(t, soak.Players(casesPlan()), 28)
	require.Len(t, soak.ConformRows(casesPlan()), 27)
	require.NotContains(t, soak.ConformRows(casesPlan()), "out-push")
	require.Len(t, soak.ProbeRows(casesPlan()), 25)
	require.Subset(t, soak.ProbeRows(casesPlan()), soak.RelayRows())
	for _, p := range soak.Players(casesPlan()) {
		require.True(t, ids[p.Row], p.Row)
		require.Equal(t, soak.RowOutput, mustRow(p.Row).Kind)
	}
	require.Subset(t, idsOf(soak.Players(casesPlan())), soak.WrapRows())

	noRTSP := without(casesPlan(), "s-rtsp")
	require.False(t, noRTSP.Active(mustRow("out-push")))
	require.False(t, noRTSP.Active(mustRow("in-rtsp")))
	require.NotContains(t, idsOf(soak.Players(noRTSP)), "out-push")
	noNV := without(casesPlan(), "abr-nv") // the soak without NVENC
	for _, id := range []string{"storm", "config-put", "reload", "sign-in", "sign-ins", "sign-in-revoke", "log-level"} {
		require.Empty(t, mustRow(id).Streams, id)
		require.True(t, noNV.Active(mustRow(id)), id)
	}
	require.True(t, noNV.Active(mustRow("watermark")))
	for _, r := range soak.Rows() {
		toggles := []string{"edit-outputs", "edit-live", "edit-timeout", "edit-rebuild", "template-rebuild", "asset-refresh", "edit-meta"}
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
		"in-copy-av1": {"abr-nv", "s-av1"},

		"out-hls-ts": {"s-rtmp"}, "out-hls-cmaf": {"s-rtmp"}, "out-dash": {"s-rtmp"}, "out-httpts": {"s-rtmp"},
		"out-rtmp": {"s-rtmp"}, "out-rtsp": {"s-rtmp"}, "out-srt": {"s-rtmp"}, "out-rtsp-udp": {"s-rtp"},
		"out-srt-pass": {"s-srtc"}, "out-https": {"s-rtmps"}, "out-rtmps": {"s-rtmps"}, "out-rtsps": {"s-rtmps"},
		"out-push": {"s-rtsp"}, "out-abr-sw": {"abr-sw"}, "out-abr-nv": {"abr-nv", "abr-sw"},
		"out-abr-cmaf": {"abr-nv", "abr-sw"}, "play-s-hls": {"s-hls"}, "play-s-rtsp": {"s-rtsp"},
		"play-s-srtl": {"s-srtl"}, "play-s-vod": {"s-vod"}, "play-s-fo": {"s-fo", "s-vod"},
		"play-s-tpl": {"s-tpl", "s-vod"}, "play-abr-churn": {"abr-churn", "s-rtmp"}, "play-s-udp": {"s-udp"},
		"play-s-httpts": {"s-httpts"}, "out-srt-long": {"s-srtc"}, "play-abr-loop": {"abr-loop"},
		"play-s-av1": {"abr-nv", "s-av1"},

		"abr-x264": {"abr-sw"}, "abr-nvenc": {"abr-nv"}, "abr-churn": {"abr-churn"}, "thumbnail": {"abr-sw"},
		"watermark": {"abr-sw"}, "dvr": {"s-fo"}, "play-token": {"abr-sw"}, "policy": {"s-rtmp", "s-srtc"},
		"abr-loop": {"abr-loop"}, "dvr-ladder": {"abr-loop"}, "settings": {"abr-loop", "s-rtsp"},

		"failover": {"s-fo", "s-vod"}, "flap": {"s-fo", "s-vod"}, "edit-outputs": {"s-srtl"},
		"edit-live": {"abr-sw", "s-vod"}, "edit-timeout": {"s-udp"}, "edit-rebuild": {"abr-churn", "s-httpts"},
		"template-rebuild": {"s-tpl"}, "asset-refresh": {"abr-nv"}, "stream-churn": {"s-churn"},
		"session-kick": {"abr-sw"}, "edit-meta": {"s-rtmp"}, "restart-stream": {"s-churn"},
		"player-limit": {"s-vod"}, "cli-token": {"s-srtc"}, "srt-rekey": {"s-srtc"},
		// Each change of the RTSPS listener replaces the RTSP server, so the
		// row names the streams that have an RTSP player.
		"listener-move": {"s-rtmp", "s-rtmps", "s-rtp"},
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

// TestRowsOfTheRuns: which of the rows each of the two runs has (D26), the
// cases added on 2026-12-23 among them (D27).
func TestRowsOfTheRuns(t *testing.T) {
	ladders := without(casesPlan(),
		"s-rtmps", "s-rtsp", "s-hls", "s-srtc", "s-udp", "s-rtp", "s-httpts", "s-fo", "abr-churn", "s-tpl", "s-churn", "abr-loop")
	protocols := without(casesPlan(), "s-srtl", "abr-sw", "abr-nv", "s-av1")
	count := func(p soak.Plan) (n, both int) {
		for _, r := range soak.Rows() {
			if p.Active(r) {
				n++
				if ladders.Active(r) && protocols.Active(r) {
					both++
				}
			}
		}
		return n, both
	}
	nl, both := count(ladders)
	np, _ := count(protocols)
	require.Equal(t, [3]int{60, 83, 44}, [3]int{nl, np, both})
	require.Len(t, soak.Players(ladders), 13)
	require.Len(t, soak.Players(protocols), 23)
	// The plan of the tests of the other lanes has neither stream yet, and
	// every row of the soak as it stood.
	old := allStreamsPlan()
	require.Len(t, soak.Players(old), 26)
	require.Len(t, soak.ProbeRows(old), 23)
	for _, id := range []string{"abr-loop", "play-abr-loop", "dvr-ladder", "settings", "in-copy-av1", "play-s-av1"} {
		require.False(t, old.Active(mustRow(id)), id)
	}

	for id, in := range map[string][2]bool{ // in ladders, in protocols
		"in-copy-av1": {true, false}, "play-s-av1": {true, false},
		"abr-loop": {false, true}, "play-abr-loop": {false, true}, "dvr-ladder": {false, true},
		"settings": {false, true}, "restart-stream": {false, true}, "cli-token": {false, true},
		"out-srt-long": {false, true}, "srt-rekey": {false, true},
		"sign-in": {true, true}, "sign-ins": {true, true}, "sign-in-revoke": {true, true}, "edit-meta": {true, true},
		"player-limit": {true, true}, "listener-move": {false, true}, "log-level": {true, true},
	} {
		require.Equal(t, in, [2]bool{ladders.Active(mustRow(id)), protocols.Active(mustRow(id))}, id)
	}
	for _, r := range soak.Rows() {
		require.True(t, ladders.Active(r) || protocols.Active(r), "%s is in no run", r.ID)
	}
}
