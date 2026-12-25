package player

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/hub"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/ingest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/output/live"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/pipeline"
)

// The players find nothing wrong with what the server's own packager makes
// of a clip with B-frames: no loss between its segments, no jump, no error.
func TestPlayersOnPackager(t *testing.T) {
	clip, err := os.ReadFile("../../../testdata/fixtures/h264_aac.ts")
	require.NoError(t, err)
	const ago = 6500 * time.Millisecond // the clip is three segments of 2 s, and just ended
	began := time.Now().Add(-ago)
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
	output := live.Handler(func(name string) (*live.Packager, bool) { return p, name == "s" })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// In each manifest it just ended, however long the host took to come
		// here, so that a player that joins 6 s back finds its first segment.
		if strings.HasSuffix(r.URL.Path, ".mpd") {
			w = &shifted{ResponseWriter: w, by: time.Since(began) - ago}
		}
		output.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)

	runs := map[*running]uint64{}
	for path, want := range map[string]uint64{
		"cmaf/index.mpd":   4, // the pictures and the sound of the last two
		"hls/index.m3u8":   3,
		"cmaf/master.m3u8": 6,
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

var startTime = regexp.MustCompile(`availabilityStartTime="([^"]+)"`)

// shifted moves the availabilityStartTime of the manifest it passes on.
type shifted struct {
	http.ResponseWriter
	by time.Duration
}

// WriteHeader drops the length, which another time may change.
func (w *shifted) WriteHeader(code int) {
	w.Header().Del("Content-Length")
	w.ResponseWriter.WriteHeader(code)
}

func (w *shifted) Write(b []byte) (int, error) {
	m := startTime.FindSubmatch(b)
	if m == nil {
		return w.ResponseWriter.Write(b)
	}
	at, err := time.Parse(time.RFC3339Nano, string(m[1]))
	if err != nil {
		return 0, err
	}
	_, err = w.ResponseWriter.Write(bytes.Replace(b, m[1], []byte(at.Add(w.by).UTC().Format(time.RFC3339Nano)), 1))
	return len(b), err
}
