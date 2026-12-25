package autopublish

import (
	"maps"
	"slices"

	"github.com/ntt0601zcoder/open-streamer/v2/internal/metrics"
	"github.com/ntt0601zcoder/open-streamer/v2/internal/stream"
)

// endReasons are the reasons a runtime stream ends, in the order of
// openstreamer_runtime_streams_ended_total's series.
var endReasons = [...]string{stream.EndIdle, stream.EndReplaced, stream.EndTemplateRemoved, stream.EndLimit}

// numEnds is len(endReasons).
const numEnds = len(endReasons)

// endIndex is reason's place in endReasons, or -1.
func endIndex(reason string) int {
	for i, r := range endReasons {
		if r == reason {
			return i
		}
	}
	return -1
}

// Collect writes the runtime stream series (R-TP18), by template: every
// template in force that has prefixes, and every one a series named
// before (a removed template's series stay until restart). The publish
// refusals and the publish sessions are the sessions service's series.
// No label holds a path, a refused name, an address or a token.
func (s *Service) Collect(w *metrics.Writer) {
	live := map[string]int{}
	for _, ri := range s.streams.Runtime() {
		live[ri.Template]++
	}
	tmpls := s.streams.Templates()
	s.mu.Lock()
	for name, t := range tmpls {
		if t.AcceptsPublish() {
			s.labels[name] = struct{}{}
		}
	}
	for name := range live {
		s.labels[name] = struct{}{}
	}
	names := slices.Sorted(maps.Keys(s.labels))
	created := maps.Clone(s.created)
	ended := make(map[string][numEnds]uint64, len(s.ended))
	for name, c := range s.ended {
		ended[name] = *c
	}
	s.mu.Unlock()
	for _, name := range names {
		w.Gauge("openstreamer_runtime_streams", "Runtime streams, by template.",
			float64(live[name]), metrics.L("template", name))
	}
	for _, name := range names {
		w.Counter("openstreamer_runtime_streams_created_total", "Runtime streams created, by template.",
			float64(created[name]), metrics.L("template", name))
	}
	for _, name := range names {
		c := ended[name]
		for i, r := range endReasons {
			w.Counter("openstreamer_runtime_streams_ended_total", "Runtime streams ended, by template and reason.",
				float64(c[i]), metrics.L("template", name), metrics.L("reason", r))
		}
	}
}
