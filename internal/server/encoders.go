package server

import (
	"context"
	"os"
	"os/exec"
	"strings"
	"time"
)

// encodersPrefix starts the line that `<transcoder> -probe encoders`
// prints: the libavcodec names of the rendition encoders it has follow,
// each after a space (cmd/ostranscoder).
const encodersPrefix = "encoders:"

// encodersProbeLimit is how long the encoder probe may run. It is a seam:
// the tests lower it.
var encodersProbeLimit = 10 * time.Second

// probeEncoders runs `<binary> -probe encoders` once, env added to the
// environment, and returns the encoders it lists, for stream.Env.Encoders:
// an empty list when it has none. Any failure (no such binary, a status
// other than 0, the limit, no line of encoders) is nil: unknown. That is
// what an older transcoder, which does not know the probe, or one built
// without libav gives. The cause is not returned, since it may name the
// binary's path.
func probeEncoders(ctx context.Context, binary string, env []string) []string {
	ctx, cancel := context.WithTimeout(ctx, encodersProbeLimit)
	defer cancel()
	out := &cappedBuffer{max: probeStdoutMax}
	cmd := exec.CommandContext(ctx, binary, "-probe", "encoders")
	cmd.Env = append(os.Environ(), env...)
	cmd.Stdout = out // stderr stays nil, the null device
	cmd.WaitDelay = probeWaitDelay
	if err := cmd.Run(); err != nil {
		return nil
	}
	for line := range strings.SplitSeq(string(out.Bytes()), "\n") {
		if names, ok := strings.CutPrefix(line, encodersPrefix); ok {
			return strings.Fields(names)
		}
	}
	return nil
}
