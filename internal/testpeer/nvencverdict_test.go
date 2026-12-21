package testpeer

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNVENCVerdictScript: nvenc_verdict of scripts/ostranscoder-probes.sh, with which make test-nvenc writes what the
// probe of each codec found into its report. A codec that the GPU has no encoder for is a verdict; any other failure,
// and an answer that is not the probe's, fails the proof.
func TestNVENCVerdictScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("make test-nvenc is POSIX sh")
	}
	for _, tt := range []struct {
		name, codec, status, line string
		want                      string // "" for a failure
	}{
		{"ok", "h264", "0", "nvenc h264: ok, max b-frames 3", "h264: ok, max b-frames 3"},
		{"ok without B-frames", "h265", "0", "nvenc h265: ok, max b-frames 0", "h265: ok, max b-frames 0"},
		{"no encoder", "av1", "4", "nvenc av1: Codec not supported", "av1: not supported by this GPU (exit 4; tests skipped)"},
		{"a failed probe", "h265", "3", "nvenc h265: No capable devices found", ""},
		{"a binary without the probe", "h265", "2", "", ""},
		{"exit 0 without ok", "h265", "0", "nvenc h265: Codec not supported", ""},
		{"exit 0 without a count", "h265", "0", "nvenc h265: ok, max b-frames ", ""},
		{"exit 0 with more after the count", "h265", "0", "nvenc h265: ok, max b-frames 0 or so", ""},
		{"exit 0 for another codec", "h265", "0", "nvenc h264: ok, max b-frames 3", ""},
		{"exit 4 without a reason", "av1", "4", "", ""},
		{"exit 4 for another codec", "av1", "4", "nvenc h265: Codec not supported", ""},
		{"exit 4 with an ok answer", "av1", "4", "nvenc av1: ok, max b-frames 0", ""},
		{"exit 4 with an empty reason", "av1", "4", "nvenc av1: ", ""},
		{"exit 0 with a bare number", "h265", "0", "nvenc h265: 3", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			lib := filepath.Join("..", "..", "scripts", "ostranscoder-probes.sh")
			cmd := exec.CommandContext(t.Context(), "sh", "-euc", `. "$0"; nvenc_verdict "$@"`, lib, tt.codec, tt.status, tt.line)
			out, err := cmd.CombinedOutput()
			if tt.want == "" {
				var exit *exec.ExitError
				require.ErrorAs(t, err, &exit, "%s", out)
				assert.Equal(t, 1, exit.ExitCode())
				assert.Empty(t, string(out))
				return
			}
			require.NoError(t, err, "%s", out)
			assert.Equal(t, tt.want+"\n", string(out))
		})
	}
}
