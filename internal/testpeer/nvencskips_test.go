package testpeer

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestNVENCSkipsScript: scripts/nvenc-skips.awk, with which make test-nvenc
// reads the go test -v logs of its steps, tolerates a skipped test only when
// the reason is NVENCCodec's for a GPU without the codec, or
// SkipGPUEncodes's for a GPU that has what a test of its lack needs. Every other skip,
// one it cannot read included, is refused, and so fails the proof.
func TestNVENCSkipsScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("make test-nvenc is POSIX sh and awk")
	}
	// The reason as NVENCCodec words it.
	t.Setenv(EnvNVENC, "1")
	t.Setenv(EnvRequireNVENC, "1")
	rec := &recorder{TB: t}
	NVENCCodec(rec, fakeTranscoder(t, `echo 'nvenc av1: Codec not supported'; exit 4`), "av1")
	require.True(t, rec.skipped)
	noAV1 := rec.skipMsg
	rec = &recorder{TB: t}
	SkipGPUEncodes(rec, "h265", "B-frames")
	require.True(t, rec.skipped)
	hasB := rec.skipMsg

	const unset = "OS_TRANSCODER unset and none on PATH"
	for _, tt := range []struct{ name, log, want string }{
		{"none", "=== RUN   TestA\n    a_test.go:1: a log\n--- PASS: TestA (0.00s)\nPASS\nok  \tpkg\t0.1s\n", ""},
		{
			"no codec",
			"=== RUN   TestA\n    a_test.go:9: " + noAV1 + "\n--- SKIP: TestA (0.52s)\n",
			"tolerated TestA: " + noAV1 + "\n",
		},
		{
			"the GPU has what the test is about",
			"=== RUN   TestA\n    a_test.go:9: " + hasB + "\n--- SKIP: TestA (0.52s)\n",
			"tolerated TestA: " + hasB + "\n",
		},
		{
			"another codec word",
			"=== RUN   TestA\n    a_test.go:9: this GPU encodes vp9 on NVENC: x\n--- SKIP: TestA (0.00s)\n",
			"refused TestA: this GPU encodes vp9 on NVENC: x\n",
		},
		{
			"another reason",
			"=== RUN   TestA\n    a_test.go:9: " + unset + "\n--- SKIP: TestA (0.00s)\n",
			"refused TestA: " + unset + "\n",
		},
		{
			"both",
			"=== RUN   TestA\n    a_test.go:9: " + noAV1 + "\n--- SKIP: TestA (0.52s)\n" +
				"=== RUN   TestB\n    a_test.go:10: " + unset + "\n--- SKIP: TestB (0.00s)\n",
			"tolerated TestA: " + noAV1 + "\nrefused TestB: " + unset + "\n",
		},
		{
			"a subtest, beside a parallel one",
			"=== RUN   TestA\n=== RUN   TestA/x\n=== PAUSE TestA/x\n=== RUN   TestA/y\n=== PAUSE TestA/y\n" +
				"=== CONT  TestA/x\n=== CONT  TestA/y\n    a_test.go:9: " + noAV1 + "\n=== NAME  TestA/x\n    a_test.go:3: " + unset + "\n" +
				"--- PASS: TestA (0.00s)\n    --- SKIP: TestA/y (0.00s)\n    --- SKIP: TestA/x (0.00s)\n",
			"tolerated TestA/y: " + noAV1 + "\nrefused TestA/x: " + unset + "\n",
		},
		{
			"a log line that quotes the reason, then another reason",
			"=== RUN   TestA\n    a_test.go:8: " + noAV1 + "\n    a_test.go:9: " + unset + "\n--- SKIP: TestA (0.00s)\n",
			"refused TestA: " + unset + "\n",
		},
		{
			"the reason inside another",
			"=== RUN   TestA\n    a_test.go:9: no peer: " + noAV1 + "\n--- SKIP: TestA (0.00s)\n",
			"refused TestA: no peer: " + noAV1 + "\n",
		},
		{"no reason", "=== RUN   TestA\n--- SKIP: TestA (0.00s)\n", "refused TestA: no reason logged\n"},
		{"after other output", "=== RUN   TestA\nlibav--- SKIP: TestA (0.00s)\n", "refused TestA: no reason logged\n"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), "awk", "-f", filepath.Join("..", "..", "scripts", "nvenc-skips.awk"))
			cmd.Stdin = strings.NewReader(tt.log)
			out, err := cmd.CombinedOutput()
			require.NoError(t, err, "%s", out)
			assert.Equal(t, tt.want, string(out))
		})
	}
}
