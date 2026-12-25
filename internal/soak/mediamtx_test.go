package soak_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.yaml.in/yaml/v3"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestMediaMTXConfig(t *testing.T) {
	p := allStreamsPlan()
	p.Ports.MTXRTSP, p.Ports.MTXRTMP, p.Ports.MTXHLS = 41001, 41002, 41003
	text, err := soak.MediaMTXConfig(p, itSecrets())
	require.NoError(t, err)
	var got map[string]any
	require.NoError(t, yaml.Unmarshal(text, &got))

	addresses := map[string]any{}
	for key, v := range got {
		if strings.HasSuffix(key, "Address") {
			addresses[key] = v
		}
	}
	require.Equal(t, map[string]any{
		"rtspAddress": "127.0.0.1:41001", "rtmpAddress": "127.0.0.1:41002", "hlsAddress": "127.0.0.1:41003",
	}, addresses)
	require.Equal(t, "warn", got["logLevel"])
	require.Equal(t, []any{"tcp"}, got["rtspTransports"], "UDP would bind ports of its own on every address")
	// Texts, and quoted: a bare no is false to a reader of YAML 1.1.
	require.Equal(t, "no", got["rtspEncryption"])
	require.Equal(t, "no", got["rtmpEncryption"])
	require.Contains(t, string(text), `rtspEncryption: "no"`)
	require.Equal(t, "mpegts", got["hlsVariant"])
	require.Equal(t, true, got["hlsAlwaysRemux"])
	for _, off := range []string{"webrtc", "srt", "api", "metrics", "pprof", "playback", "moq"} {
		require.Equal(t, false, got[off], off)
	}

	may := func(action, path string) map[string]any { return map[string]any{"action": action, "path": path} }
	require.Equal(t, "internal", got["authMethod"])
	require.Equal(t, []any{
		map[string]any{"user": "any", "pass": "", "ips": []any{"127.0.0.1/32"}, "permissions": []any{
			may("publish", "~^soak-(rtsp|fo)$"), may("read", "soak-fo"), may("read", "live/soak-push"),
		}},
		map[string]any{"user": "soak-mtx", "pass": "canary-read", "ips": []any{}, "permissions": []any{may("read", "")}},
		map[string]any{"user": "soak-pub", "pass": "canary-pub", "ips": []any{}, "permissions": []any{may("publish", "live/soak-push")}},
	}, got["authInternalUsers"])
	require.Equal(t, map[string]any{"all_others": map[string]any{}}, got["paths"])
}
