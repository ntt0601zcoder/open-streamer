package soak

import (
	"encoding/base64"
	"fmt"
	"net"
	"strconv"

	"go.yaml.in/yaml/v3"
)

// What the soak publishes to MediaMTX: the path that s-rtsp and s-hls pull,
// the primary of s-fo, and where s-rtsp pushes, as the user soak-pub.
const (
	initMTXPull     = "soak-rtsp"
	initMTXFailover = "soak-fo"
	initMTXPush     = "live/" + pushStream
	initMTXPusher   = "soak-pub"
)

// initBasic is the credentials of a Basic Authorization header.
func initBasic(user, password string) string {
	return base64.StdEncoding.EncodeToString([]byte(user + ":" + password))
}

// MediaMTXConfig is the config file of the soak's MediaMTX: RTSP over TCP,
// RTMP and HLS on the loopback, and nothing else. It holds two canaries, the
// passwords of its two named users.
func MediaMTXConfig(p Plan, s Secrets) ([]byte, error) {
	listen := func(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
	allow := func(action, path string) map[string]string {
		return map[string]string{"action": action, "path": path} // an empty path is every path
	}
	b, err := yaml.Marshal(map[string]any{
		"logLevel": "warn",

		"rtspAddress": listen(p.Ports.MTXRTSP), "rtspTransports": []string{"tcp"}, "rtspEncryption": "no",
		"rtmpAddress": listen(p.Ports.MTXRTMP), "rtmpEncryption": "no",
		"hlsAddress": listen(p.Ports.MTXHLS), "hlsVariant": "mpegts", "hlsAlwaysRemux": true,

		"webrtc": false, "srt": false, "moq": false, "playback": false,
		"api": false, "metrics": false, "pprof": false,

		"authMethod": "internal",
		"authInternalUsers": []map[string]any{
			{
				// The sources, and the reads that need no password.
				"user": "any", "pass": "", "ips": []string{"127.0.0.1/32"},
				"permissions": []map[string]string{
					allow("publish", "~^soak-(rtsp|fo)$"),
					allow("read", initMTXFailover),
					allow("read", initMTXPush),
				},
			},
			{
				"user": mtxReader, "pass": s.MTXReadPass, "ips": []string{},
				"permissions": []map[string]string{allow("read", "")},
			},
			{
				"user": initMTXPusher, "pass": s.MTXPubPass, "ips": []string{},
				"permissions": []map[string]string{allow("publish", initMTXPush)},
			},
		},
		"paths": map[string]any{"all_others": map[string]any{}},
	})
	if err != nil {
		return nil, fmt.Errorf("soak: encode the config of MediaMTX: %w", err)
	}
	return b, nil
}
