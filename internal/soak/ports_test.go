package soak_test

import (
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestPortsAvoidReserved(t *testing.T) {
	require.ElementsMatch(t, []int{
		554, 1935, 8554, 11935, 15000, 15001, 18000, 18001, 18554, 19000, 19350, 19351, 19352, 19353, 19354, 19355,
		19359, 19361, 19362, 19363, 19364, 19999,
	}, soak.ReservedPorts())
	uses := soak.DefaultPorts().List()
	require.Len(t, uses, reflect.TypeFor[soak.Ports]().NumField(), "every field is listed")
	seen := map[soak.PortUse]bool{}
	for _, u := range uses {
		require.NotEmpty(t, u.Use)
		require.Contains(t, []string{"tcp", "udp"}, u.Proto)
		require.GreaterOrEqual(t, u.Port, 1024)
		require.False(t, u.Port >= 32768 && u.Port <= 60999, "%d is an ephemeral port", u.Port)
		require.NotContains(t, soak.ReservedPorts(), u.Port)
		key := soak.PortUse{Port: u.Port, Proto: u.Proto}
		require.False(t, seen[key], "%d/%s twice", u.Port, u.Proto)
		seen[key] = true
	}
	// The values that the configs and the page are written with.
	require.Equal(t, soak.Ports{
		HTTP: 28080, HTTPS: 28443, API: 28081, APITLS: 28444, RTMP: 21935, RTMPS: 21936, RTSP: 25554, RTSPS: 25555,
		SRT: 29999, RTMPListen: 21937, LadderSRT: 29001, UDP: 25000, RTP: 25002, RTPRTCP: 25003, SRTListener: 29000,
		SRTCallerTarget: 29100, MTXRTSP: 28554, MTXRTMP: 21945, MTXHLS: 28888, Hooks: 28090, Spare: 25556,
	}, soak.DefaultPorts())
}
