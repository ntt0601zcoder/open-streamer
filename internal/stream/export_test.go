package stream

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
)

// genIngestEnv returns the ingest.Env that the pipeline of the generation s
// serves opens its inputs with.
func genIngestEnv(t testing.TB, s *Supervisor) ingest.Env {
	t.Helper()
	g := currentGen(s)
	require.NotNil(t, g, "no generation")
	return g.in
}
