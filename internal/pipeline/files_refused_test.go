package pipeline

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
)

// The pipeline's defaults are ingest.Parse and ingest.OpenInput, which refuse a local file (R-V6, R-V7): only a
// harness that sets ingest.ParseDev and ingest.OpenDev reads one.
func TestDefaultsRefuseFiles(t *testing.T) {
	t.Run("parse", func(t *testing.T) {
		h := hub.New(hub.Options{})
		defer h.Close()
		err := New(h, Options{Inputs: []string{"/srv/a.ts"}, Layout: videoOnly}).Run(t.Context())
		require.ErrorIs(t, err, ingest.ErrFileInput)
		assert.EqualError(t, err, "pipeline: parse: ingest: parse /srv/a.ts: a file is read through a VOD mount: "+
			"write <vod_name>://<path in the VOD>")
	})

	t.Run("open", func(t *testing.T) {
		// A Parse that lets the path through: the default open refuses it all the same.
		ev := newEvents()
		h := hub.New(hub.Options{})
		defer h.Close()
		err := New(h, Options{
			Inputs:  []string{"/srv/a.ts"},
			Parse:   func(string) (ingest.Spec, error) { return ingest.Spec{Pace: true}, nil },
			Layout:  videoOnly,
			OnEvent: ev.on,
		}).Run(ev.failCtx(t))
		require.ErrorIs(t, err, context.Canceled)
		f := ev.failuresOf(0)
		require.Len(t, f, 1)
		require.ErrorIs(t, f[0].Err, ingest.ErrFileInput)
	})
}
