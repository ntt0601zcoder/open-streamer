package soak_test

import (
	"slices"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

func TestSeriesKey(t *testing.T) {
	require.Equal(t, "openstreamer_stream_restarts_total{reason=failure,stream=s-udp}",
		soak.SeriesKey("openstreamer_stream_restarts_total", map[string]string{"stream": "s-udp", "reason": "failure"}))
	require.Equal(t, "go_goroutines", soak.SeriesKey("go_goroutines", nil))
	require.Equal(t, "go_goroutines", soak.SeriesKey("go_goroutines", map[string]string{}))
	series := soak.JudgedSeries()
	families := make([]string, 0, len(series))
	for _, s := range series {
		families = append(families, s.Family)
		require.True(t, slices.IsSorted(s.Labels), s.Family)
		for label := range s.Fixed {
			require.Contains(t, s.Labels, label, s.Family)
		}
	}
	require.Len(t, families, 24)
	require.Contains(t, families, "openstreamer_api_sign_ins")
	require.Contains(t, series, soak.Series{Family: "openstreamer_stream_input_packets_lost_total", Labels: []string{"input", "stream"}})
	require.True(t, slices.IsSorted(families))
	require.Len(t, slices.Compact(slices.Clone(families)), len(families))
}

func TestIncreaseAcrossReset(t *testing.T) {
	require.Equal(t, 8.0, soak.Increase([]float64{5, 9, 2, 4}))
	require.Zero(t, soak.Increase([]float64{5}))
	require.Zero(t, soak.Increase(nil))
}
