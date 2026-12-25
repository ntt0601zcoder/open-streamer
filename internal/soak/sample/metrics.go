package sample

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"net/http"
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics/metricstest"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/soak"
)

// KeptSeries are the metric families that a heartbeat keeps, sorted: those
// of soak.JudgedSeries, and those that explain a finding. A snapshot keeps
// every one. Each name is written whole, since a test holds the names in the
// code to the metrics reference.
func KeptSeries() []string {
	return []string{
		"go_goroutines",
		"go_memstats_heap_inuse_bytes",
		"openstreamer_api_sign_ins",
		"openstreamer_dvr_bytes",
		"openstreamer_dvr_dropped_segments_total",
		"openstreamer_dvr_recoveries_total",
		"openstreamer_event_feed_overflows_total",
		"openstreamer_event_feed_subscribers",
		"openstreamer_events_dropped_total",
		"openstreamer_hub_subscribers",
		"openstreamer_output_rejected_total",
		"openstreamer_output_resyncs_total",
		"openstreamer_output_sessions",
		"openstreamer_output_sessions_ended_total",
		"openstreamer_packager_errors_total",
		"openstreamer_packager_rung_gaps_total",
		"openstreamer_play_refused_total",
		"openstreamer_policy_refused_total",
		"openstreamer_push_failures_total",
		"openstreamer_push_up",
		"openstreamer_runtime_streams",
		"openstreamer_sessions_revoked_total",
		"openstreamer_stream_active_input",
		"openstreamer_stream_drift_breaks_total",
		"openstreamer_stream_generation",
		"openstreamer_stream_input_eof_total",
		"openstreamer_stream_input_packets_lost_total",
		"openstreamer_stream_restarts_total",
		"openstreamer_stream_sessions",
		"openstreamer_stream_up",
		"openstreamer_transcoder_bframes_capped_total",
		"openstreamer_transcoder_dropped_frames_total",
		"openstreamer_transcoder_encoder_fallbacks_total",
		"openstreamer_transcoder_encoder_refusals_total",
		"openstreamer_transcoder_exits_total",
		"openstreamer_transcoder_frames_in_total",
		"openstreamer_transcoder_frames_out_total",
		"openstreamer_transcoder_losses_total",
		"openstreamer_transcoder_media_errors_total",
		"openstreamer_transcoder_spawns_total",
		"openstreamer_transcoder_thumbnails_total",
		"openstreamer_transcoder_up",
		"openstreamer_webhook_delivered_total",
		"openstreamer_webhook_dropped_total",
		"openstreamer_webhook_failures_total",
		"openstreamer_webhook_queued",
		"process_cpu_seconds_total",
		"process_open_fds",
		"process_resident_memory_bytes",
		"process_start_time_seconds",
	}
}

// takeMetrics fills the fields that /metrics gives.
func (s *Sampler) takeMetrics(ctx context.Context, out *soak.Sample) {
	m, n, err := s.metrics(ctx, s.o.HTTP, KeptSeries())
	out.Metrics, out.Series, out.MetricsErr = m, n, Category(err)
}

// metrics reads /metrics: the series of the families in keep, or of every
// one for nil, by soak.SeriesKey, and the count of all the series.
func (s *Sampler) metrics(ctx context.Context, c *http.Client, keep []string) (map[string]float64, int, error) {
	body, err := s.get(ctx, c, "/metrics", s.o.User, nil)
	if err != nil {
		return nil, 0, err
	}
	series, err := metricstest.Parse(bytes.NewReader(body))
	if err != nil {
		return nil, 0, fmt.Errorf("sample: read the metrics: %w", failParse)
	}
	out := map[string]float64{}
	for _, x := range series {
		if keep != nil && !slices.Contains(keep, x.Name) {
			continue
		}
		// JSON has no text for the others: one would refuse the whole record.
		if !math.IsNaN(x.Value) && !math.IsInf(x.Value, 0) {
			out[soak.SeriesKey(x.Name, x.Labels)] = x.Value
		}
	}
	return out, len(series), nil
}
