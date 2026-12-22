package soak_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/soak"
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
	require.Equal(t, 2, secret, "the others are played with no secret, so ffmpeg can probe them")
}

func TestRungFPS(t *testing.T) {
	require.Equal(t, 12.5, soak.RungFPS("abr-sw", "360p"))
	require.Equal(t, 12.5, soak.RungFPS("abr-nv", "240p"))
	require.Equal(t, 25.0, soak.RungFPS("abr-sw", "480p"))
	require.Equal(t, 25.0, soak.RungFPS("abr-nv", "360p"))
	require.Equal(t, 25.0, soak.RungFPS("abr-churn", "240p"))
}

func TestChurnPolicyTable(t *testing.T) {
	want := map[string]soak.ChurnPolicy{
		"play-s-tpl":     {Aligned: true, TimeResets: true},
		"play-abr-churn": {Aligned: true, TimeResets: true},
		"play-s-vod":     {Aligned: true, TimeResets: true, LiveAudioLanguage: true},
		"play-s-fo":      {Aligned: true, TimeResets: true, MaxStartOffset: 36000},
		"play-s-rtsp":    {MaxStartOffset: 36000},
		"play-s-hls":     {},
	}
	for _, id := range []string{"out-hls-ts", "out-hls-cmaf", "out-https", "out-abr-sw", "out-abr-nv", "out-abr-cmaf", "play-s-srtl"} {
		want[id] = soak.ChurnPolicy{Aligned: true}
	}
	for _, id := range []string{"out-dash", "out-httpts", "out-rtmp", "out-rtsp", "out-srt", "out-rtsp-udp", "out-srt-pass", "out-rtmps", "out-rtsps", "play-s-udp", "play-s-httpts"} {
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
	require.Zero(t, soak.ChurnPolicyFor("no-such-row"))
}
