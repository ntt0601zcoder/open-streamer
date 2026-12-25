package soak_test

import (
	"slices"
	"testing"
	"time"

	srt "github.com/datarhei/gosrt"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestSessionOutput(t *testing.T) {
	want := map[string]string{
		"hls-ts": "hls", "hls-cmaf": "hls", "https": "hls", "dash": "dash", "httpts": "httpts", "rtmp": "rtmp",
		"rtmps": "rtmp", "rtsp": "rtsp", "rtsp-udp": "rtsp", "rtsps": "rtsp", "srt": "srt", "push": "",
	}
	seen := map[string]bool{}
	for _, p := range soak.Players(allStreamsPlan()) {
		out, ok := want[p.Output]
		require.True(t, ok, p.Output)
		require.Equal(t, out, p.SessionOutput(), p.Output)
		seen[p.Output] = true
	}
	require.Len(t, seen, len(want), "every output has a player")
}

func TestPlayersTable(t *testing.T) {
	players := map[string]soak.PlayerSpec{}
	for _, p := range soak.Players(allStreamsPlan()) {
		players[p.Row] = p
	}
	require.Equal(t, soak.PlayerSpec{Row: "out-srt-pass", Stream: "s-srtc", Output: "srt", PolicyToken: true, Passphrase: true}, players["out-srt-pass"])
	require.Equal(t, soak.PlayerSpec{Row: "out-abr-sw", Stream: "abr-sw", Output: "hls-ts", Token: true}, players["out-abr-sw"])
	require.Equal(t, soak.PlayerSpec{Row: "out-push", Stream: "soak-push", Output: "push"}, players["out-push"])
	require.Equal(t, soak.PlayerSpec{Row: "out-rtsp-udp", Stream: "s-rtp", Output: "rtsp-udp"}, players["out-rtsp-udp"])
	secret := 0
	for _, p := range players {
		if p.Token || p.PolicyToken || p.Passphrase {
			secret++
		}
	}
	require.Equal(t, 3, secret, "the others are played with no secret, so ffmpeg can probe them")
	require.Equal(t, players["out-srt-pass"].Stream, players["out-srt-long"].Stream)
	require.Equal(t, soak.PlayerSpec{Row: "out-srt-long", Stream: "s-srtc", Output: "srt", PolicyToken: true, Passphrase: true}, players["out-srt-long"])
	require.Equal(t, soak.PlayerSpec{Row: "play-abr-loop", Stream: "abr-loop", Output: "hls-ts"}, players["play-abr-loop"])
	// A TS playlist names no language, and this is the row that edit-live's
	// audio language is seen on.
	require.Equal(t, soak.PlayerSpec{Row: "play-s-vod", Stream: "s-vod", Output: "hls-cmaf"}, players["play-s-vod"])
	require.Equal(t, soak.PlayerSpec{Row: "play-s-av1", Stream: "s-av1", Output: "dash"}, players["play-s-av1"])
}

// TestProbeRows: which outputs a decode probe reads, and what the measure of
// sound against picture on them needs of the contract.
func TestProbeRows(t *testing.T) {
	rows := soak.ProbeRows(allStreamsPlan())
	require.Equal(t, slices.DeleteFunc(idsOf(soak.Players(allStreamsPlan())), func(id string) bool {
		return id == "out-srt-pass" || id == "out-srt-long" || id == "out-abr-sw"
	}), rows)
	require.Len(t, rows, 25)
	require.Contains(t, rows, "out-push")

	noNV := soak.ProbeRows(without(allStreamsPlan(), "abr-nv"))
	require.Len(t, noNV, 22)
	require.NotContains(t, noNV, "out-abr-nv")
	require.NotContains(t, noNV, "out-abr-cmaf")
	require.NotContains(t, noNV, "play-s-av1", "it copies a rendition of abr-nv")
	noRTSP := soak.ProbeRows(without(allStreamsPlan(), "s-rtsp"))
	require.Len(t, noRTSP, 23)
	require.NotContains(t, noRTSP, "out-push")
	require.NotContains(t, noRTSP, "play-s-rtsp")

	require.Equal(t, []string{"play-s-fo", "play-s-hls", "play-s-rtsp"}, soak.RelayRows())
	require.Subset(t, rows, soak.RelayRows())

	require.Subset(t, soak.Words(), []string{"av", "paired", "unpaired", "no-sound", "error"})
	excused := slices.Concat(soak.PlannedExcused(), soak.RecoveryExcused(), soak.PauseExcused(false), soak.PauseExcused(true))
	for _, want := range []soak.Bound{
		{ID: "av-offset", Unit: "ms", S2: 45, S1: 125},
		{ID: "av-offset-relay", Unit: "ms", S2: 440},
		{ID: "av-offset-push", Unit: "ms", S2: 800},
		{ID: "av-creep", Unit: "ms", S2: 20},
		{ID: "av-marks", Unit: "count", S2: 1},
		{ID: "av-silent", Unit: "h", S2: 24},
	} {
		require.Equal(t, want, mustBound(want.ID))
		require.NotContains(t, excused, want.ID)
	}
}

func TestRungFPS(t *testing.T) {
	require.Equal(t, 12.5, soak.RungFPS("abr-sw", "360p"))
	require.Equal(t, 12.5, soak.RungFPS("abr-nv", "240p"))
	require.Equal(t, 25.0, soak.RungFPS("abr-sw", "480p"))
	require.Equal(t, 25.0, soak.RungFPS("abr-nv", "360p"))
	require.Equal(t, 25.0, soak.RungFPS("abr-churn", "240p"))
	require.Equal(t, 25.0, soak.RungFPS("abr-loop", "240p"))
	require.Equal(t, 12.5, soak.RungFPS("abr-loop", "144p"))
}

// TestHeldRows: the one session that lasts long enough for the sender to
// change its SRT key, and what tells that it did.
func TestHeldRows(t *testing.T) {
	require.Equal(t, []string{"out-srt-long"}, soak.HeldRows())
	require.Subset(t, soak.ConformRows(allStreamsPlan()), soak.HeldRows())
	for _, id := range soak.HeldRows() {
		require.NotContains(t, soak.ProbeRows(allStreamsPlan()), id)
		require.NotContains(t, soak.WrapRows(), id)
		require.Subset(t, mustRow("srt-rekey").Streams, mustRow(id).Streams)
	}
	require.Greater(t, soak.HeldTokenLife, 3*soak.ClockLength)
}

// TestSRTKeyPackets holds the count of srt-rekey to the sender's own: the
// server leaves gosrt's defaults as they are.
func TestSRTKeyPackets(t *testing.T) {
	sender := srt.DefaultConfig()
	require.Equal(t, sender.KMRefreshRate, uint64(soak.SRTKeyPackets))
	require.Greater(t, uint64(soak.SRTKeyMargin), sender.KMPreAnnounce, "the next key is announced inside the margin")
	// The server sends each frame's TS in packets of its own, the last one
	// short: 20 s of a 360p source of the soak make 182 packets a second, of
	// 984 bytes in the mean. So a key lasts about 25.7 hours, a run of 168
	// hours holds six changes, and the margin is 6 minutes on each side.
	const perSecond = 182
	hours := float64(soak.SRTKeyPackets) / perSecond / 3600
	require.InDelta(t, 25.6, hours, 0.1)
	require.Equal(t, 6, int(soak.ClockLength.Hours()/hours))
	require.InDelta(t, 6, float64(soak.SRTKeyMargin)/perSecond/60, 0.1)
}

// TestCaseConstants: the figures that the config of the soak and its checks
// share (D27).
func TestCaseConstants(t *testing.T) {
	const burst, own, address = 30, 8, 64 // a storm's sessions, a stream's players and windows, the default of one address
	require.Equal(t, 48, soak.PlayersPerStream)
	require.Greater(t, soak.PlayersPerStream, burst+own)
	require.LessOrEqual(t, soak.PlayersPerStream+1+own, address, "the limit of one stream refuses before that of one address")
	require.Equal(t, 8, soak.SignInsMost)
	require.Equal(t, 65*time.Minute, soak.LadderDVRSpan)
}

// TestHookFilters holds the two webhook filters to the runs: the HTTP target
// leaves out one stream of each run, and the file target takes the stream
// that both runs have.
func TestHookFilters(t *testing.T) {
	require.Equal(t, []string{"s-tpl", "s-srtl"}, soak.HookExceptStreams())
	require.Equal(t, []string{"s-rtmp"}, soak.HookFileStreams())
	for _, p := range []soak.Plan{laddersPlan(), protocolsPlan()} {
		var left int
		for _, name := range soak.HookExceptStreams() {
			if slices.Contains(p.Streams, name) {
				left++
			}
		}
		require.Equal(t, 1, left, "each run has one stream that the HTTP target leaves out")
		require.Subset(t, p.Streams, soak.HookFileStreams())
	}
	// A caller may change what it was given.
	soak.HookExceptStreams()[0] = "x"
	require.Equal(t, "s-tpl", soak.HookExceptStreams()[0])
}

func TestChurnPolicyTable(t *testing.T) {
	want := map[string]soak.ChurnPolicy{
		"play-s-tpl":     {Aligned: true, TimeResets: true},
		"play-abr-churn": {Aligned: true, TimeResets: true},
		"play-abr-loop":  {Aligned: true, TimeResets: true},
		"play-s-av1":     {},
		"play-s-vod":     {Aligned: true, TimeResets: true, LiveAudioLanguage: true},
		"play-s-fo":      {Aligned: true, TimeResets: true, MaxStartOffset: 36000},
		"play-s-rtsp":    {MaxStartOffset: 36000},
		"play-s-hls":     {},
	}
	for _, id := range []string{"out-hls-ts", "out-hls-cmaf", "out-https", "out-abr-sw", "out-abr-nv", "out-abr-cmaf", "play-s-srtl"} {
		want[id] = soak.ChurnPolicy{Aligned: true}
	}
	for _, id := range []string{"out-dash", "out-httpts", "out-rtmp", "out-rtsp", "out-srt", "out-rtsp-udp", "out-srt-pass", "out-srt-long", "out-rtmps", "out-rtsps", "play-s-udp", "play-s-httpts"} {
		want[id] = soak.ChurnPolicy{}
	}
	rows := soak.ConformRows(allStreamsPlan())
	require.Len(t, want, len(rows))
	for _, id := range rows {
		c, ok := want[id]
		require.True(t, ok, id)
		require.Equal(t, c, soak.ChurnPolicyFor(id), id)
	}
	require.Equal(t, soak.ChurnPolicy{TimeResets: true, MaxStartOffset: 36000}, soak.ChurnPolicyFor("dvr"))
	require.Equal(t, soak.ChurnPolicy{TimeResets: true}, soak.ChurnPolicyFor("dvr-ladder"))
	require.Zero(t, soak.ChurnPolicyFor("no-such-row"))
}
