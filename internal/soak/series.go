package soak

import (
	"maps"
	"slices"
	"strings"
)

// SeriesKey is the key of a series in Sample.Metrics: its name, or
// name{k=v,…} with the labels sorted. The sampler writes with it and the
// judge reads with it; nothing else makes a key.
func SeriesKey(name string, labels map[string]string) string {
	if len(labels) == 0 {
		return name
	}
	var b strings.Builder
	b.WriteString(name)
	sep := byte('{')
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		b.WriteByte(sep)
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(labels[k])
		sep = ','
	}
	b.WriteByte('}')
	return b.String()
}

// Series is one metric family that the judge reads.
type Series struct {
	Family string
	Labels []string          // its label names, sorted
	Fixed  map[string]string // a label value the judge asks for
}

// JudgedSeries are the metric families that the judge reads by name, sorted.
// A counter that stays 0 for a week proves nothing about the name it is read
// by, so a test holds each to the metrics reference and to a running server.
func JudgedSeries() []Series {
	stream := []string{"stream"}
	return []Series{
		{Family: "go_goroutines"},
		{Family: "go_memstats_heap_inuse_bytes"},
		{Family: "openstreamer_api_sign_ins"},
		{Family: "openstreamer_dvr_bytes", Labels: stream},
		{Family: "openstreamer_dvr_dropped_segments_total", Labels: []string{"reason", "stream"}},
		{Family: "openstreamer_event_feed_overflows_total"},
		{Family: "openstreamer_events_dropped_total"},
		{Family: "openstreamer_hub_subscribers", Labels: []string{"name", "stream"}},
		{Family: "openstreamer_output_resyncs_total", Labels: []string{"output"}},
		{Family: "openstreamer_packager_errors_total", Labels: []string{"kind", "name", "stream"}},
		{Family: "openstreamer_packager_rung_gaps_total", Labels: []string{"name", "stream", "track"}},
		{Family: "openstreamer_stream_active_input", Labels: stream},
		{Family: "openstreamer_stream_drift_breaks_total", Labels: stream},
		{Family: "openstreamer_stream_input_packets_lost_total", Labels: []string{"input", "stream"}},
		{Family: "openstreamer_stream_restarts_total", Labels: []string{"reason", "stream"}, Fixed: map[string]string{"reason": "failure"}},
		{Family: "openstreamer_stream_sessions", Labels: []string{"output", "stream"}},
		{Family: "openstreamer_stream_up", Labels: stream},
		{Family: "openstreamer_transcoder_bframes_capped_total", Labels: stream},
		{Family: "openstreamer_transcoder_encoder_fallbacks_total", Labels: stream},
		{Family: "openstreamer_transcoder_encoder_refusals_total", Labels: stream},
		{Family: "openstreamer_transcoder_exits_total", Labels: stream},
		{Family: "openstreamer_webhook_delivered_total", Labels: []string{"target"}},
		{Family: "openstreamer_webhook_dropped_total", Labels: []string{"reason", "target"}},
		{Family: "process_open_fds"},
	}
}

// Increase is how much a counter rose over its readings. A reading below
// the one before is a reset, after which the counter counted from 0.
func Increase(v []float64) float64 {
	sum := 0.0
	for i := 1; i < len(v); i++ {
		if v[i] < v[i-1] {
			sum += v[i]
		} else {
			sum += v[i] - v[i-1]
		}
	}
	return sum
}
