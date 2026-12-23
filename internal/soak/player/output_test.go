package player

import (
	"bytes"
	"context"
	"io"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/internal/pipeline"
)

// The players find nothing wrong with what the server's own packager makes
// of a clip with B-frames: no loss between its segments, no jump, no error.
func TestPlayersOnPackager(t *testing.T) {
	clip, err := os.ReadFile("../../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	// The clip is three segments of 2 s, and ended a moment ago.
	began := time.Now().Add(-6500 * time.Millisecond)
	now := func() time.Time { return began }
	h := hub.New(hub.Options{})
	sub := h.Subscribe("pkg", 1<<16)
	require.NoError(t, pipeline.New(h, pipeline.Options{
		Inputs: []string{"mem"},
		Open: func(context.Context, string) (ingest.Reader, error) {
			return ingest.NewTSReader(io.NopCloser(bytes.NewReader(clip)), now)
		},
		Parse: ingest.ParseDev, EndOnEOF: true, Now: now,
	}).Run(context.Background()))
	h.Close()
	p := live.NewPackager(h, live.Options{Window: 100})
	for d := range sub.C() {
		p.Handle(d)
	}
	p.Flush() // and not End: the stream goes on
	srv := httptest.NewServer(live.Handler(func(name string) (*live.Packager, bool) { return p, name == "s" }))
	t.Cleanup(srv.Close)

	runs := map[*running]uint64{}
	for path, want := range map[string]uint64{
		"cmaf/index.mpd":   4, // 6 s back is in the first segment, or on a slow host in the second
		"hls/index.m3u8":   3,
		"cmaf/master.m3u8": 6, // the pictures and the sound
	} {
		runs[start(t, Target{Row: path, URL: srv.URL + "/live/s/" + path})] = want
	}
	for r, want := range runs {
		got := r.until("the segments", units(want))
		assert.Zero(t, got.Errors, "%s: %s", got.Row, got.Err)
		assert.Zero(t, got.Lost, got.Row)
		assert.Zero(t, got.Jumps, got.Row)
	}
}
