package sample_test

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/sample"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak/soaktest"
)

func TestTakeMetricsParseRefused(t *testing.T) {
	api := soaktest.NewAPI(t, with(cleanAPI(), "GET /metrics", answer(exposition+"go_goroutines one\n")))
	got := sample.New(fixtureOptions(api.URL, 5*time.Second)).Take(context.Background(), time.Now())
	require.Equal(t, "parse", got.MetricsErr)
	require.Nil(t, got.Metrics)
	require.Zero(t, got.Series)
	require.True(t, got.Healthz)
	require.Empty(t, got.APIErr)
	require.Len(t, got.Streams, 9)
	require.Equal(t, 1000, got.Server.PID)
}

// TestTakeMetricsNotFinite keeps a value that JSON has no text for out of the
// record, which could not be written with it.
func TestTakeMetricsNotFinite(t *testing.T) {
	api := soaktest.NewAPI(t, with(cleanAPI(), "GET /metrics", answer(strings.Replace(exposition, "go_goroutines 42", "go_goroutines NaN", 1))))
	got := sample.New(fixtureOptions(api.URL, 5*time.Second)).Take(context.Background(), time.Now())
	require.Empty(t, got.MetricsErr)
	require.Equal(t, 4, got.Series)
	require.Len(t, got.Metrics, 2)
	asJSON(t, got)
}

// TestKeptSeriesEndedSessions: a heartbeat says why sessions of an output
// ended, which a player that was cut off cannot tell.
func TestKeptSeriesEndedSessions(t *testing.T) {
	const ended = "openstreamer_output_sessions_ended_total"
	body := exposition + "# HELP " + ended + " Ended.\n# TYPE " + ended + " counter\n" + ended + "{output=\"srt\",reason=\"stalled\"} 2\n"
	api := soaktest.NewAPI(t, with(cleanAPI(), "GET /metrics", answer(body)))
	got := sample.New(fixtureOptions(api.URL, 5*time.Second)).Take(context.Background(), time.Now())
	require.Equal(t, 2.0, got.Metrics[soak.SeriesKey(ended, map[string]string{"output": "srt", "reason": "stalled"})])
}

func TestKeptSeriesFiltered(t *testing.T) {
	kept := sample.KeptSeries()
	require.True(t, slices.IsSorted(kept))
	require.Len(t, slices.Compact(slices.Clone(kept)), len(kept))
	for _, s := range soak.JudgedSeries() {
		require.Contains(t, kept, s.Family)
	}
	var body strings.Builder
	for _, name := range append(kept, "openstreamer_streams", "go_goroutines_more") {
		typ := "gauge"
		if strings.HasSuffix(name, "_total") {
			typ = "counter"
		}
		body.WriteString("# HELP " + name + " x\n# TYPE " + name + " " + typ + "\n" + name + "{b=\"2\",a=\"1\"} 5\n")
	}
	api := soaktest.NewAPI(t, with(cleanAPI(), "GET /metrics", answer(body.String())))
	got := sample.New(fixtureOptions(api.URL, 5*time.Second)).Take(context.Background(), time.Now())
	require.Empty(t, got.MetricsErr)
	require.Equal(t, len(kept)+2, got.Series)
	require.Len(t, got.Metrics, len(kept))
	for _, name := range kept {
		require.Contains(t, got.Metrics, soak.SeriesKey(name, map[string]string{"a": "1", "b": "2"}))
	}
}
